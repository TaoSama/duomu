package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A browser reading archived evidence may follow its document links after the
// inbox window evicts the original message. Keep the proof scoped to the exact
// document, message and conversation, and short-lived like the archive view.
const kbReaderLinkLifetime = time.Hour

func (s *Server) kbReaderLinkSig(conv, message, canonical string, expiry int64) string {
	mac := hmac.New(sha256.New, []byte("duomu-kb-reader\n"+s.token))
	fmt.Fprintf(mac, "%q %q %q %d", conv, message, canonical, expiry)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validKBReaderLink(ctx context.Context, req larkArtifactReadRequest, ref larkArtifactRef) bool {
	curSup := s.currentSuper()
	exp, sig, ok := strings.Cut(req.ArchiveProof, ".")
	expiry, err := strconv.ParseInt(exp, 10, 64)
	if !ok || err != nil || expiry <= time.Now().Unix() || !strings.HasPrefix(req.Conv, larkxID+":") {
		return false
	}
	if curSup == nil || !hmac.Equal([]byte(sig), []byte(s.kbReaderLinkSig(req.Conv, req.MessageID, ref.canonical, expiry))) {
		return false
	}
	enabled, status, _, _ := curSup.kbStateView()
	if !enabled || status != kbStatusOn {
		return false
	}
	source := kbReaderSource{Source: "ext:" + larkxID, Ref: req.Conv, Locator: req.MessageID, URL: ref.canonical}
	allowed, err := s.kbReaderSourceVisible(ctx, source)
	if err != nil {
		log.Printf("knowledge-base: check reader source: %v", err)
	}
	return err == nil && allowed
}

// kbReaderSource is the message a reader link was issued for and its document.
type kbReaderSource struct {
	Source  string `json:"source"`
	Ref     string `json:"ref"`
	Locator string `json:"locator"`
	URL     string `json:"url"`
}

const kbReaderCheckTimeout = 5 * time.Second

// The signature outlives a source that is hidden, excluded or forgotten
// meanwhile, so the archive is asked again on every use. Only its owner knows:
// the hub's permits merely record what was collected.
func (s *Server) kbReaderSourceVisible(ctx context.Context, source kbReaderSource) (bool, error) {
	p := s.kbPlacement
	if p == nil {
		return s.currentSuper().kb.readerSourceVisible(source)
	}
	view := p.view.Load()
	if view.Machine == "" {
		return p.local.readerSource(view.Epoch, source)
	}
	if allowed, err := p.sourcePermitted(source.Source, source.Ref, source.Locator); err != nil || !allowed {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, kbReaderCheckTimeout)
	defer cancel()
	var visible bool
	err := p.nodeControl(ctx, view.Machine, "reader-source", view.Epoch, source, &visible)
	return err == nil && visible, err
}

func (o *kbOwnerRuntime) readerSource(epoch uint64, source kbReaderSource) (bool, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	_, live := o.liveLease()
	if o.epoch != epoch || o.engine == nil || !live || !o.engine.isOn() {
		return false, errKBOwnerOffline
	}
	return o.engine.readerSourceVisible(source)
}

// readerSourceVisible requires every archive holding the message to be readable
// and, once the document has an entry of its own, that entry and its link to
// the conversation too.
func (e *kbEngine) readerSourceVisible(s kbReaderSource) (bool, error) {
	if e == nil {
		return false, nil
	}
	var visible bool
	err := e.db.QueryRow(`WITH held AS MATERIALIZED (SELECT o.object_id id,`+kbReadableArchive+` readable FROM kb_provenance p
			JOIN kb_objects o ON o.object_id=p.object_id AND o.kind IN ('chat','doc') WHERE p.source=? AND p.ref=? AND p.locator=?)
		SELECT COALESCE((SELECT MIN(readable) FROM held),0) AND NOT EXISTS (
			SELECT 1 FROM kb_items it JOIN kb_objects o ON o.object_id=it.object_id WHERE it.canonical_url=? AND (NOT (`+kbReadableArchive+`)
				OR EXISTS (SELECT 1 FROM kb_links x JOIN held ON x.state='excluded'
					AND ((x.from_id=o.object_id AND x.to_id=held.id) OR (x.from_id=held.id AND x.to_id=o.object_id)))))`,
		s.Source, s.Ref, s.Locator, s.URL).Scan(&visible)
	return visible, err
}

func (s *Server) kbReaderLinks(conv string, msg *InboxMsg) map[string]string {
	expiry := time.Now().Add(kbReaderLinkLifetime).Unix()
	var links map[string]string
	add := func(raw string) {
		ref, ok := parseLarkArtifact(raw)
		if !ok || !kbReadableLarkDocument(ref) {
			return
		}
		ensureMap(&links)
		links[ref.canonical] = strconv.FormatInt(expiry, 10) + "." + s.kbReaderLinkSig(conv, msg.ID, ref.canonical, expiry)
	}
	var walkNodes func([]extproto.MessageNode)
	walkNodes = func(nodes []extproto.MessageNode) {
		for _, n := range nodes {
			add(n.URL)
			for _, url := range larkTextLinks(n.Text) {
				add(url)
			}
			walkNodes(n.Children)
		}
	}
	var walkView func(*extproto.MessageView)
	walkView = func(view *extproto.MessageView) {
		if view == nil {
			return
		}
		add(view.URL)
		walkNodes(view.Nodes)
		walkView(view.Original)
		if view.Forward != nil {
			for _, entry := range view.Forward.Entries {
				for _, url := range larkTextLinks(entry.Text) {
					add(url)
				}
				walkView(entry.View)
			}
		}
	}
	for _, url := range larkTextLinks(msg.Text) {
		add(url)
	}
	walkView(msg.View)
	return links
}

func kbReadableLarkDocument(ref larkArtifactRef) bool {
	return ref.kind == "docx" || ref.kind == "sheet" || ref.kind == "wiki"
}

type kbDocumentReaderSource struct {
	Conv      string            `json:"conv"`
	MessageID string            `json:"message_id"`
	Links     map[string]string `json:"reader_links"`
}

// An extracted document has URL-level provenance. Resolve a real message
// through active source links and owned archive generations. Pass only the
// verified canonical link to the hub's usual message-scoped signer.
func (s *Server) kbDocumentReader(ctx context.Context, obj *kbObject, item *kbItemView, provenance []kbSourceView, links []kbLinkView) (*kbDocumentReaderSource, error) {
	ref, ok := parseLarkArtifact(item.CanonicalURL)
	if !ok || !kbReadableLarkDocument(ref) || !obj.readable() || obj.Sensitive {
		return nil, nil
	}
	db := s.kbResourceEngine().db
	src := "ext:" + larkxID
	refs := map[string]bool{}
	locator := "url:" + kbHash(ref.canonical)[:16]
	for _, row := range provenance {
		if row.Source == src && row.Locator == locator {
			refs[row.Ref] = true
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	budget := kbSourceLookupLimit
	for _, link := range links {
		if link.Kind != kbKindChat || link.From != obj.ID || link.Relation != kbDerivedLinkRelation || link.State != kbLinkActive {
			continue
		}
		chat, err := (&kbObjectStore{db: db}).get(link.TargetID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (!chat.readable() || chat.Sensitive)) {
			continue
		}
		if err != nil {
			return nil, err
		}
		lookups, err := kbDocumentReaderCandidates(ctx, db, link.TargetID, src, refs, seen, ref, budget)
		if err != nil {
			return nil, err
		}
		if len(lookups) == 0 {
			continue
		}
		budget -= len(lookups)
		rows, err := s.lookupKBSources(ctx, lookups)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if proof := row.ReaderLinks[ref.canonical]; row.Conv != nil && proof != "" {
				return &kbDocumentReaderSource{Conv: row.Conv.ID, MessageID: row.Locator,
					Links: map[string]string{ref.canonical: proof}}, nil
			}
		}
		if budget <= 0 {
			break
		}
	}
	return nil, nil
}

func kbDocumentReaderCandidates(ctx context.Context, db *sql.DB, objectID, src string, refs, seen map[string]bool, ref larkArtifactRef, limit int) ([]kbSourceLookup, error) {
	if limit <= 0 {
		return nil, nil
	}
	refRows, err := db.QueryContext(ctx, `SELECT DISTINCT ref FROM kb_receipts WHERE object_id=? AND source=?`, objectID, src)
	if err != nil {
		return nil, err
	}
	var chatRefs []string
	for refRows.Next() {
		var r string
		if err := refRows.Scan(&r); err != nil {
			refRows.Close()
			return nil, err
		}
		if refs[r] && !seen[r] {
			chatRefs = append(chatRefs, r)
		}
	}
	if err := refRows.Err(); err != nil {
		refRows.Close()
		return nil, err
	}
	refRows.Close()
	if len(chatRefs) == 0 {
		return nil, nil
	}

	args := append([]any{src}, idsToAny(chatRefs, ref.token)...)
	rows, err := db.QueryContext(ctx, `SELECT payload_json FROM kb_outbox
		WHERE source=? AND ref IN (`+placeholders(len(chatRefs))+`)
			AND `+storedOutboxClause+` AND instr(payload_json, ?)>0
		ORDER BY created_at DESC, event_id DESC`, args...)
	if err != nil {
		return nil, err
	}
	var payloads []string
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			rows.Close()
			return nil, err
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	var lookups []kbSourceLookup
	remainingRefs := len(chatRefs)
	for _, payload := range payloads {
		var ev kbEvent
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		if ev.Source != src || ev.MsgID == "" || !refs[ev.Ref] || seen[ev.Ref] {
			continue
		}
		if !slices.ContainsFunc(kbExtractFeishuItems(ev), func(found kbExtractedItem) bool {
			return found.CanonicalURL == ref.canonical
		}) {
			continue
		}
		var owned int
		err := db.QueryRowContext(ctx, `SELECT 1 FROM kb_receipts WHERE source=? AND ref=? AND line_hash=? AND object_id=?`,
			ev.Source, ev.Ref, kbHash(ev.Source, ev.Ref, ev.MsgID, ev.Text), objectID).Scan(&owned)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		seen[ev.Ref] = true
		remainingRefs--
		line := &kbEvent{Source: src, Ref: ev.Ref, MsgID: ev.MsgID, Text: ref.canonical}
		lookups = append(lookups, kbSourceLookup{Source: src, Ref: ev.Ref, Locator: ev.MsgID, Line: line})
		if len(lookups) == limit || remainingRefs == 0 {
			break
		}
	}
	return lookups, nil
}
