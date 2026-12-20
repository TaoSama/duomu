package duomu

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"
)

const defaultAutoArchiveHours = 24
const autoArchiveCheckEvery = time.Minute
const autoArchiveScanSize = 20
const autoArchiveCheckHeader = "X-Duomu-Auto-Archive-Check"
const autoArchiveCheckPath = "/api/node/session-auto-archive-check"

const autoArchiveSchema = `
CREATE TABLE IF NOT EXISTS session_auto_archive (
	key TEXT PRIMARY KEY, stopped INTEGER NOT NULL, verified INTEGER NOT NULL,
	version INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT ''
);
`

func normalizeAutoArchiveHours(hours int) int {
	switch hours {
	case 1, 6, 12, 24, 48, 72, 168:
		return hours
	default:
		return defaultAutoArchiveHours
	}
}

type autoArchiveCandidate struct {
	Key      string
	Machine  string
	Kind     string
	Session  string
	Cwd      string
	Stopped  int64
	Version  int64
	Verified int64
}

type autoArchiveCheck struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Cwd     string `json:"cwd"`
}

type autoArchiveResult struct {
	Safe       bool  `json:"safe"`
	ActivityAt int64 `json:"activity_at"`
	CheckedAt  int64 `json:"checked_at"`
}

func (s *Server) watchAutoArchive(ctx context.Context) {
	tick := time.NewTicker(autoArchiveCheckEvery)
	defer tick.Stop()
	var after string
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if err := s.scanAutoArchives(ctx, &after, now); err != nil && ctx.Err() == nil {
				log.Printf("automatic session archive: %v", err)
			}
		}
	}
}

func (s *Server) scanAutoArchives(ctx context.Context, after *string, now time.Time) error {
	settings := s.sup.settings()
	if !settings.AutoArchive {
		*after = ""
		return nil
	}
	rows, err := s.sup.db.QueryContext(ctx, `
		SELECT l.key,l.machine,l.kind,l.session,l.cwd,l.stopped,l.version,COALESCE(a.verified,0)
		FROM session_lifecycle l
		LEFT JOIN session_auto_archive a ON a.key=l.key AND a.stopped=l.stopped
		WHERE l.stopped>0 AND l.archived=0 AND l.native=0 AND l.stop_reason='' AND l.key>?
			AND COALESCE(a.version,0)=0 AND COALESCE(a.verified,0)<=?
		ORDER BY l.key LIMIT ?`, *after, now.Add(-time.Duration(normalizeAutoArchiveHours(settings.AutoArchiveHours))*time.Hour).UnixMilli(), autoArchiveScanSize)
	if err != nil {
		return err
	}
	var candidates []autoArchiveCandidate
	for rows.Next() {
		var c autoArchiveCandidate
		if err := rows.Scan(&c.Key, &c.Machine, &c.Kind, &c.Session, &c.Cwd, &c.Stopped, &c.Version, &c.Verified); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(candidates) < autoArchiveScanSize {
		*after = ""
	} else {
		*after = candidates[len(candidates)-1].Key
	}
	for _, c := range candidates {
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		evidence, answered := s.checkAutoArchiveCandidate(probe, c)
		cancel()
		if !answered {
			continue
		}
		if err := s.applyAutoArchiveCheck(ctx, c, evidence, time.Now()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) checkAutoArchiveCandidate(ctx context.Context, c autoArchiveCandidate) (autoArchiveResult, bool) {
	check := autoArchiveCheck{Kind: c.Kind, Session: c.Session, Cwd: c.Cwd}
	if c.Machine == "" {
		result := s.sessionAutoArchiveCheck(ctx, check)
		return result, ctx.Err() == nil
	}
	machine, err := s.herdr.machine(c.Machine)
	if err != nil || !machine.autoArchiveCheck || machine.client == nil {
		return autoArchiveResult{}, false
	}
	var result autoArchiveResult
	if err := nodeJSON(ctx, machine.client, http.MethodPost, autoArchiveCheckPath, check, &result); err != nil {
		var status *nodeStatusError
		if ctx.Err() == nil && (!errors.As(err, &status) || status.Code != http.StatusNotFound) {
			log.Printf("check automatic archive on %q: %v", c.Machine, err)
		}
		return autoArchiveResult{}, false
	}
	return result, true
}

func (r autoArchiveResult) activityOnHub(now time.Time) (int64, bool) {
	if !r.Safe || r.ActivityAt <= 0 || r.CheckedAt < r.ActivityAt {
		return 0, false
	}
	return now.UnixMilli() - (r.CheckedAt - r.ActivityAt), true
}

func (s *Server) applyAutoArchiveCheck(ctx context.Context, c autoArchiveCandidate, evidence autoArchiveResult, now time.Time) error {
	s.marks.Lock()
	defer s.marks.Unlock()
	if err := s.loadMarksLocked(ctx); err != nil {
		return err
	}
	mark := s.marks.m[c.Key]
	protected := mark != nil && (mark.Unread || mark.Pinned)
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if !sp.st.Settings.AutoArchive {
		return nil
	}
	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int64
	err = tx.QueryRowContext(ctx, `SELECT version FROM session_lifecycle
		WHERE key=? AND stopped=? AND archived=0 AND native=0 AND stop_reason=''`, c.Key, c.Stopped).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || err == nil && version != c.Version {
		return nil
	}
	if err != nil {
		return err
	}
	reason, closedAt, safe := sp.autoArchiveTaskLocked(c)
	activity, verifiedIdle := evidence.activityOnHub(now)
	if !verifiedIdle || !safe || protected {
		if _, err := tx.ExecContext(ctx, `DELETE FROM session_auto_archive WHERE key=? AND version=0`, c.Key); err != nil {
			return err
		}
		return tx.Commit()
	}
	verified := max(c.Verified, activity)
	if c.Verified == 0 {
		verified = now.UnixMilli()
	}
	delay := time.Duration(normalizeAutoArchiveHours(sp.st.Settings.AutoArchiveHours)) * time.Hour
	due := !now.Before(time.UnixMilli(max(verified, closedAt, c.Stopped)).Add(delay))
	var archivedVersion int64
	if due {
		if err := writeLocalArchive(ctx, tx, c.Key, nil, now.UnixMilli()); err != nil {
			return err
		}
		if err := deleteSessionSearchStateTx(ctx, tx, c.Key); err != nil {
			return err
		}
		archivedVersion = version + 1
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO session_auto_archive (key,stopped,verified,version,reason)
		VALUES (?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET
		stopped=excluded.stopped, verified=excluded.verified, version=excluded.version, reason=excluded.reason`,
		c.Key, c.Stopped, verified, archivedVersion, reason)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if due {
		s.lifecycleVersion.Add(1)
		log.Printf("automatically archived session %s: %s", lifecycleID(c.Key), reason)
	}
	return nil
}

// Worker name can be recycled, so use the engine session and the worker's
// creation time before using any of its task records.
func (sp *Super) autoArchiveTaskLocked(c autoArchiveCandidate) (reason string, closedAt int64, safe bool) {
	reason = "stopped"
	for _, w := range sp.st.Workers {
		if w.Session != c.Session || w.Machine != c.Machine || externalKinds[w.Kind] != c.Kind {
			continue
		}
		if !w.Ended || w.Background != nil || w.CreatedAt.UnixMilli() >= c.Stopped || w.Conv != "" || w.RuntimeError || w.Status == "failed" {
			return "", 0, false
		}
		if w.PaneID != "" {
			if ask := sp.lastAskLocked(w.PaneID); ask != nil && ask.Ask.Done == nil {
				return "", 0, false
			}
		}
		for _, trigger := range sp.st.Triggers {
			if trigger.Status == "queued" && slices.Contains(trigger.Targets, w.Name) {
				return "", 0, false
			}
		}
		for _, task := range sp.st.TaskFollowups {
			if task.Worker == w.Name && task.WorkerCreated.Equal(w.CreatedAt) {
				if task.ClosedAt.IsZero() {
					return "", 0, false
				}
				reason, closedAt = "task_closed", max(closedAt, task.ClosedAt.UnixMilli())
			}
		}
	}
	return reason, closedAt, true
}
