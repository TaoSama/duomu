package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Marks store unread, title and pin preferences. Local archive state lives
// in the lifecycle table and is projected onto older marks clients.
type sessionArchive struct {
	Name    string `json:"name,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
	Surface string `json:"surface,omitempty"`
}

type sessionMark struct {
	Unread         bool            `json:"unread,omitempty"`
	UnreadAt       time.Time       `json:"unread_at,omitzero"`
	Archived       bool            `json:"archived,omitempty"` // legacy Claude archive
	CollieArchived bool            `json:"collie_archived,omitempty"`
	Archive        *sessionArchive `json:"archive,omitempty"`
	ArchiveVersion int64           `json:"archive_version,omitempty"`
	Pinned         bool            `json:"pinned,omitempty"`
	Title          string          `json:"title,omitempty"`
	At             time.Time       `json:"at"`
}

func (m *sessionMark) empty() bool {
	return !m.Unread && !m.Archived && !m.CollieArchived && !m.Pinned && m.Title == ""
}

const maxMarks = 2000

type sessionMarks struct {
	sync.Mutex
	m      map[string]*sessionMark
	loaded bool
	now    func() time.Time
}

func (m *sessionMarks) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (s *Server) loadMarksLocked(ctx context.Context) error {
	curSup := s.currentSuper()
	marks := &s.marks
	if marks.loaded {
		return nil
	}
	next := map[string]*sessionMark{}
	if curSup != nil {
		var raw string
		err := curSup.db.QueryRowContext(ctx, `SELECT v FROM kv WHERE k='session_marks'`).Scan(&raw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if err := json.Unmarshal([]byte(raw), &next); err != nil {
				return err
			}
		}
	}
	ensureMap(&next)
	for key, m := range next {
		if m == nil {
			delete(next, key)
			continue
		}
		m.Archived, m.CollieArchived, m.Archive, m.ArchiveVersion = false, false, nil, 0
		if !m.Unread {
			m.UnreadAt = time.Time{}
		}
		if m.empty() {
			delete(next, key)
		}
	}
	marks.loaded, marks.m = true, next
	return nil
}

var errArchiveVersion = errors.New("归档状态已变化，请刷新后重试")

func (s *Server) saveMarks(ctx context.Context, next map[string]*sessionMark, key string,
	archived *bool, info *sessionArchive, expected *int64) error {
	curSup := s.currentSuper()
	if len(next) > maxMarks {
		keys := make([]string, 0, len(next))
		for key, mark := range next {
			if !mark.Pinned && !mark.CollieArchived && !mark.Archived {
				keys = append(keys, key)
			}
		}
		sort.Slice(keys, func(i, j int) bool { return next[keys[i]].At.Before(next[keys[j]].At) })
		for _, key := range keys[:max(0, len(keys)-maxMarks)] {
			delete(next, key)
		}
	}
	if curSup == nil {
		return nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if archived == nil {
		_, err = curSup.db.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES('session_marks',?)
			ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b))
		return err
	}
	tx, err := curSup.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if expected != nil {
		var version int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM session_lifecycle WHERE key=?`, key).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) || err == nil && version != *expected {
			return errArchiveVersion
		}
		if err != nil {
			return err
		}
	}
	var at int64
	if *archived {
		at = time.Now().UnixMilli()
	}
	if err := writeLocalArchive(ctx, tx, key, info, at); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO kv(k,v) VALUES('session_marks',?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) marksView(ctx context.Context) (map[string]*sessionMark, error) {
	curSup := s.currentSuper()
	next := maps.Clone(s.marks.m)
	if curSup == nil {
		return next, nil
	}
	rows, err := curSup.db.QueryContext(ctx, `SELECT key,title,cwd,surface,archived,version FROM session_lifecycle WHERE archived>0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var info sessionArchive
		var at, version int64
		if err := rows.Scan(&key, &info.Name, &info.Cwd, &info.Surface, &at, &version); err != nil {
			return nil, err
		}
		var mark sessionMark
		if existing := next[key]; existing != nil {
			mark = *existing
		}
		mark.CollieArchived, mark.Archive, mark.ArchiveVersion = true, &info, version
		if t := time.UnixMilli(at); t.After(mark.At) {
			mark.At = t
		}
		next[key] = &mark
	}
	return next, rows.Err()
}

func (s *Server) respondMarks(w http.ResponseWriter, r *http.Request) {
	out, err := s.marksView(r.Context())
	if err != nil {
		writeLifecycleError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"marks": out})
}

func (s *Server) listMarks(w http.ResponseWriter, r *http.Request) {
	s.marks.Lock()
	defer s.marks.Unlock()
	if err := s.loadMarksLocked(r.Context()); err != nil {
		writeLifecycleError(w, err)
		return
	}
	s.respondMarks(w, r)
}

func writeMarksSaveError(w http.ResponseWriter, err error) {
	log.Printf("save session marks: %v", err)
	writeJSON(w, 500, map[string]any{"error": "Duomu 没能保存这次更改，请重试"})
}

func (s *Server) setMark(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key             string          `json:"key"`
		Unread          *bool           `json:"unread"`
		Archived        *bool           `json:"archived"`
		CollieArchived  *bool           `json:"collie_archived"`
		Archive         *sessionArchive `json:"archive"`
		ExpectedVersion *int64          `json:"expected_version"`
		Pinned          *bool           `json:"pinned"`
		Title           *string         `json:"title"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.Key == "" {
		writeJSON(w, 400, map[string]any{"error": "缺少 key"})
		return
	}
	archiveChange := body.CollieArchived
	if archiveChange == nil {
		archiveChange = body.Archived
	}
	if archiveChange != nil {
		if _, _, _, ok := splitSessionKey(body.Key); !ok {
			writeJSON(w, 400, map[string]any{"error": "无法识别这个会话"})
			return
		}
	}
	if archiveChange != nil {
		s.archiveChangeMu.Lock()
		defer s.archiveChangeMu.Unlock()
	}
	s.marks.Lock()
	defer s.marks.Unlock()
	if err := s.loadMarksLocked(r.Context()); err != nil {
		writeMarksSaveError(w, err)
		return
	}
	var mark sessionMark
	if old := s.marks.m[body.Key]; old != nil {
		mark = *old
	}
	now := s.marks.clock()
	if body.Unread != nil {
		wasUnread := mark.Unread
		mark.Unread = *body.Unread
		if *body.Unread {
			if !wasUnread {
				mark.UnreadAt = now
			}
		} else {
			mark.UnreadAt = time.Time{}
		}
	}
	if body.Pinned != nil {
		mark.Pinned = *body.Pinned
	}
	if body.Title != nil {
		mark.Title = *body.Title
	}
	if s.currentSuper() == nil {
		if body.Archived != nil {
			mark.Archived = *body.Archived
		}
		if body.CollieArchived != nil {
			mark.CollieArchived, mark.Archived = *body.CollieArchived, false
			mark.Archive = body.Archive
		}
	}
	mark.At = now
	next := maps.Clone(s.marks.m)
	if mark.empty() {
		delete(next, body.Key)
	} else {
		next[body.Key] = &mark
	}
	if err := s.saveMarks(r.Context(), next, body.Key, archiveChange, body.Archive, body.ExpectedVersion); err != nil {
		if errors.Is(err, errArchiveVersion) {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
		} else {
			log.Printf("save session marks: %v", err)
			writeJSON(w, 500, map[string]string{"error": "Duomu 没能保存这次更改，请重试"})
		}
		return
	}
	s.marks.m = next
	if archiveChange != nil {
		s.lifecycleVersion.Add(1)
	}
	s.respondMarks(w, r)
}
