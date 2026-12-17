package duomu

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

func (s *Server) validKBReaderLink(req larkArtifactReadRequest, ref larkArtifactRef) bool {
	exp, sig, ok := strings.Cut(req.ArchiveProof, ".")
	expiry, err := strconv.ParseInt(exp, 10, 64)
	if !ok || err != nil || expiry <= time.Now().Unix() || !strings.HasPrefix(req.Conv, larkxID+":") {
		return false
	}
	if s.sup == nil || !hmac.Equal([]byte(sig), []byte(s.kbReaderLinkSig(req.Conv, req.MessageID, ref.canonical, expiry))) {
		return false
	}
	enabled, status, _, _ := s.sup.kbStateView()
	if !enabled || status != kbStatusOn {
		return false
	}
	if p := s.kbPlacement; p != nil && p.view.Load().Machine != "" {
		allowed, err := p.sourcePermitted("ext:"+larkxID, req.Conv, req.MessageID)
		if err != nil {
			log.Printf("knowledge-base: check reader source: %v", err)
		}
		return err == nil && allowed
	}
	return true
}

func (s *Server) kbReaderLinks(conv string, msg *InboxMsg) map[string]string {
	expiry := time.Now().Add(kbReaderLinkLifetime).Unix()
	var links map[string]string
	add := func(raw string) {
		ref, ok := parseLarkArtifact(raw)
		if !ok || !kbReadableLarkDocument(ref) {
			return
		}
		if links == nil {
			links = map[string]string{}
		}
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
	var lookups []kbSourceLookup
	seen := map[string]bool{}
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
		events, err := storedKBEventsForObject(db, link.TargetID)
		if err != nil {
			return nil, err
		}
		for _, ev := range slices.Backward(events) {
			if ev.Source != src || ev.MsgID == "" || !refs[ev.Ref] || seen[ev.Ref] {
				continue
			}
			if !slices.ContainsFunc(kbExtractFeishuItems(ev), func(found kbExtractedItem) bool {
				return found.CanonicalURL == ref.canonical
			}) {
				continue
			}
			seen[ev.Ref] = true
			line := &kbEvent{Source: src, Ref: ev.Ref, MsgID: ev.MsgID, Text: ref.canonical}
			lookups = append(lookups, kbSourceLookup{Source: src, Ref: ev.Ref, Locator: ev.MsgID, Line: line})
			if len(lookups) == kbSourceLookupLimit {
				break
			}
		}
		if len(lookups) == kbSourceLookupLimit {
			break
		}
	}
	if len(lookups) == 0 {
		return nil, nil
	}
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
	return nil, nil
}
