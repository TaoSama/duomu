package duomu

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
)

const kbPortraitHistory = 120

type kbPortraitTarget struct {
	id   string
	kind string
}

type kbPortrait struct {
	Avatar  string `json:"avatar,omitempty"`
	Kind    string `json:"chat_kind,omitempty"`
	DocType string `json:"doc_type,omitempty"`
}

// kbPortraits looks up only archives on the current browser surface. A person
// is matched by the hashed sender handle kept in provenance, never by name.
func (s *Server) kbPortraits(ctx context.Context, targets []kbPortraitTarget) map[string]kbPortrait {
	out, err := s.loadKBPortraits(ctx, targets)
	logKBPresentationError("portraits", err)
	return out
}

func logKBPresentationError(part string, err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("knowledge-base: %s: %v", part, err)
	}
}

type kbPortraitSource struct {
	id, ref, locator, itemURL string
}

func (s *Server) loadKBPortraits(ctx context.Context, targets []kbPortraitTarget) (map[string]kbPortrait, error) {
	kinds := map[string]string{}
	var args []any
	for _, target := range targets {
		if target.id == "" || kinds[target.id] != "" ||
			(target.kind != kbKindChat && target.kind != kbKindPerson && target.kind != kbKindDoc) {
			continue
		}
		kinds[target.id] = target.kind
		args = append(args, target.id)
	}
	if len(args) == 0 {
		return nil, nil
	}

	engine := s.kbResourceEngine()
	sources, err := kbPortraitSources(ctx, engine.db, args)
	if err != nil {
		return nil, err
	}
	out := map[string]kbPortrait{}
	history := map[string]map[string]kbEvent{}
	var lookups []kbSourceLookup
	var owners []kbPortraitSource
	for _, src := range sources {
		lookup := kbSourceLookup{Source: "ext:" + larkxID, Ref: src.ref, Locator: src.locator, Portrait: true}
		if kinds[src.id] == kbKindPerson {
			hash, ok := strings.CutPrefix(src.locator, "sender:")
			if !ok {
				continue
			}
			if history[src.ref] == nil {
				history[src.ref], err = engine.kbPortraitHistory(ctx, lookup.Source, src.ref)
				if err != nil {
					return out, err
				}
			}
			ev, ok := history[src.ref][hash]
			if !ok {
				continue
			}
			lookup.Ref, lookup.Locator, lookup.Line = ev.Ref, ev.MsgID, &ev
		}
		if kinds[src.id] == kbKindDoc && src.itemURL != "" {
			if ref, ok := parseLarkArtifact(src.itemURL); ok {
				out[src.id] = kbPortrait{DocType: ref.kind}
			}
			continue
		}
		lookups = append(lookups, lookup)
		owners = append(owners, src)
	}
	for start := 0; start < len(lookups); start += kbSourceLookupLimit {
		end := min(start+kbSourceLookupLimit, len(lookups))
		rows, err := s.lookupKBSources(ctx, lookups[start:end])
		if err != nil {
			return out, err
		}
		for i, row := range rows {
			id := owners[start+i].id
			if out[id].Avatar != "" || row.Conv == nil {
				continue
			}
			if kinds[id] == kbKindPerson {
				if row.Msg != nil && row.Msg.Avatar != "" {
					out[id] = kbPortrait{Avatar: row.Msg.Avatar}
				}
			} else if kinds[id] != kbKindDoc || row.Conv.Kind == "doc" {
				out[id] = kbPortrait{Avatar: row.Conv.Avatar, Kind: row.Conv.Kind, DocType: row.Conv.DocType}
			}
		}
	}
	return out, nil
}

func kbPortraitSources(ctx context.Context, db *sql.DB, ids []any) ([]kbPortraitSource, error) {
	rows, err := db.QueryContext(ctx, `WITH ranked AS (
		SELECT p.object_id, p.ref, p.locator, p.last_seen_at, ROW_NUMBER() OVER (
			PARTITION BY p.object_id, CASE WHEN o.kind='person' THEN p.ref ELSE '' END
			ORDER BY p.last_seen_at DESC, p.ref, p.locator) AS latest
		FROM kb_provenance p JOIN kb_objects o ON o.object_id=p.object_id
		WHERE p.object_id IN (`+placeholders(len(ids))+`) AND p.source='ext:larkx'
			AND o.status IN ('active','fading') AND (o.expire_at=0 OR o.expire_at>unixepoch())
	), recent AS (
		SELECT object_id, ref, locator, ROW_NUMBER() OVER (PARTITION BY object_id ORDER BY last_seen_at DESC, ref) AS n
		FROM ranked WHERE latest=1
	)
	SELECT recent.object_id, ref, locator, COALESCE(i.canonical_url, '')
	FROM recent LEFT JOIN kb_items i ON i.object_id=recent.object_id
	WHERE n<=4 ORDER BY recent.object_id, n`, ids...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []kbPortraitSource
	for rows.Next() {
		var src kbPortraitSource
		if err := rows.Scan(&src.id, &src.ref, &src.locator, &src.itemURL); err != nil {
			return nil, err
		}
		sources = append(sources, src)
	}
	return sources, rows.Err()
}

func (e *kbEngine) kbPortraitHistory(ctx context.Context, source, ref string) (map[string]kbEvent, error) {
	// Compression may store the archive object ID as provenance. Resolve it
	// back to the original conversation before matching the sender.
	rows, err := e.db.QueryContext(ctx, `SELECT ref,
		json_extract(payload_json,'$.MsgID'), json_extract(payload_json,'$.SenderID'),
		COALESCE(json_extract(payload_json,'$.SenderAvatar'),'')
		FROM kb_outbox WHERE source=? AND ref IN (
			SELECT ? UNION SELECT ref FROM kb_provenance WHERE object_id=? AND source=?
		) AND `+storedOutboxClause+` AND json_extract(payload_json,'$.SenderID')<>''
		ORDER BY created_at DESC, event_id DESC LIMIT ?`, source, ref, ref, source, kbPortraitHistory)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]kbEvent{}
	for rows.Next() {
		ev := kbEvent{Source: source}
		if err := rows.Scan(&ev.Ref, &ev.MsgID, &ev.SenderID, &ev.SenderAvatar); err != nil {
			return nil, err
		}
		hash, err := e.store.hashHandle(source, ev.SenderID)
		if err != nil {
			return nil, err
		}
		if prev, ok := out[hash]; !ok || (prev.SenderAvatar == "" && ev.SenderAvatar != "") {
			out[hash] = ev
		}
	}
	return out, rows.Err()
}
