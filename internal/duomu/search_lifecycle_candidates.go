package duomu

import (
	"context"
	"log"
)

func (s *Server) addLifecycleSearchCandidates(ctx context.Context, add func(sessionIndexCandidate, int)) {
	sup := s.currentSuper()
	if sup == nil || sup.db == nil {
		return
	}
	rows, err := sup.db.QueryContext(ctx, `SELECT id, kind, session, name, title, cwd, stopped, archived, native
		FROM session_lifecycle WHERE machine = '' ORDER BY max(stopped, archived, native) DESC`)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("query lifecycle search candidates: %v", err)
		}
		return
	}

	// Release the Hub's single SQLite connection before checking workers:
	// foreground readers can already hold Super.mu while waiting for SQLite.
	type lifecycleRow struct {
		id, kind, session, name, title, cwd string
		stopped, archived, native           int64
	}
	var records []lifecycleRow
	for rows.Next() {
		var r lifecycleRow
		if err := rows.Scan(&r.id, &r.kind, &r.session, &r.name, &r.title, &r.cwd, &r.stopped, &r.archived, &r.native); err != nil {
			log.Printf("scan lifecycle search candidate: %v", err)
			continue
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil && ctx.Err() == nil {
		log.Printf("read lifecycle search candidates: %v", err)
	}
	if err := rows.Close(); err != nil {
		log.Printf("close lifecycle search candidates: %v", err)
	}
	for _, r := range records {
		if ctx.Err() != nil {
			return
		}
		if r.session == "" || r.name == routerName {
			continue
		}
		kind := r.kind
		if canonical := externalKinds[kind]; canonical != "" {
			kind = canonical
		}
		cwd := s.expand(r.cwd)
		if kind == "" || s.isRouterSessionDir(cwd) || s.workerBlockedForSessionIndex(r.name, "", r.session) {
			continue
		}
		path, format := s.findTranscript(kind, "id", r.session, "", cwd)
		if path == "" {
			continue
		}
		add(sessionIndexCandidate{
			SessionKey: sessionKey("", kind, r.session),
			Kind:       kind,
			SessionID:  r.session,
			SourceType: "history",
			HistoryID:  r.id,
			Title:      firstNonEmpty(r.title, r.name),
			Cwd:        cwd,
			Path:       path,
			Format:     format,
			Ordinary:   true,
			Archived:   r.archived > 0 || r.native > 0,
			LastAt:     max(r.stopped, r.archived, r.native),
		}, 2)
	}
}
