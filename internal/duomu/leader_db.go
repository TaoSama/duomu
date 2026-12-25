package duomu

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

const (
	leaderDefaultMaxChildren = 6
	leaderMinChildren        = 1
	leaderMaxChildren        = 20
)

const leaderSchema = `
CREATE TABLE IF NOT EXISTS leader_runs (id TEXT PRIMARY KEY, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS leader_ops (
    actor_instance TEXT NOT NULL, request_id TEXT NOT NULL, data TEXT NOT NULL,
    PRIMARY KEY (actor_instance, request_id)
);
CREATE INDEX IF NOT EXISTS leader_ops_waiting ON leader_ops(json_extract(data,'$.state'))
    WHERE json_extract(data,'$.target') <> '';
`

type leaderSettings struct {
	Enabled     bool  `json:"experimental_leader_mode"`
	MaxChildren int   `json:"experimental_leader_max_children"`
	Version     int64 `json:"version"`
}

type leaderOp struct {
	Actor   string  `json:"actor"`
	Request string  `json:"request"`
	Action  string  `json:"action"`
	State   string  `json:"state"`
	Receipt string  `json:"receipt,omitempty"`
	Answer  *Answer `json:"answer,omitempty"`
	Digest  string  `json:"digest,omitempty"`
	Target  string  `json:"target,omitempty"`
	Text    string  `json:"text,omitempty"`
}

type leaderRun struct {
	RootID         string    `json:"root_run_id"`
	MaxChildren    int       `json:"max_children,omitempty"`
	Parent         string    `json:"parent_instance,omitempty"`
	Role           string    `json:"role"`
	Label          string    `json:"label,omitempty"`
	CapabilityHash string    `json:"capability_hash,omitempty"`
	Deadline       time.Time `json:"deadline"`
	Decision       string    `json:"decision,omitempty"`
	DecisionType   string    `json:"decision_type,omitempty"`
	DecisionFrom   string    `json:"decision_from,omitempty"`
	Report         string    `json:"report,omitempty"`
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Title          string    `json:"title"`
	Primitive      string    `json:"primitive"`
	Kind           string    `json:"kind"`
	Alias          string    `json:"alias,omitempty"`
	Machine        string    `json:"machine"`
	MachineName    string    `json:"machine_name"`
	Pane           string    `json:"pane,omitempty"`
	State          string    `json:"state"`
	Note           string    `json:"note,omitempty"`
	Evidence       string    `json:"evidence,omitempty"`
	Card           string    `json:"card,omitempty"`
	Created        time.Time `json:"created"`
	FinishedAt     time.Time `json:"finished_at,omitzero"`

	LaunchAt       time.Time      `json:"launch_at,omitzero"`
	CancelSent     bool           `json:"cancel_sent,omitempty"`
	CancelStarted  time.Time      `json:"cancel_started,omitzero"`
	CancelAttempt  time.Time      `json:"cancel_attempt,omitzero"`
	ReadyAt        time.Time      `json:"ready_at,omitzero"`
	SentAt         time.Time      `json:"sent_at,omitempty"`
	Progress       leaderProgress `json:"progress,omitzero"`
	NativeSession  string         `json:"native_session,omitempty"`
	NativeEvidence int            `json:"native_evidence,omitempty"`
	Native         string         `json:"native"`
	Workspace      string         `json:"workspace,omitempty"`
	Cwd            string         `json:"cwd"`
	Model          string         `json:"model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	Ask            bool           `json:"ask"`
}

type leaderBook struct {
	settings  leaderSettings
	runs      map[string]leaderRun
	busy      map[string]bool
	recheckAt map[string]time.Time
	observeAt time.Time
	observing map[string]bool

	rev          uint64
	viewsValid   bool
	viewsRev     uint64
	viewsMapPtr  uintptr
	viewsRunLen  int
	viewsPinAuto uint64
	viewsCache   []leaderView
	countsValid  bool
	countsRev    uint64
	countsMapPtr uintptr
	countsRunLen int
	countsCache  map[string]leaderChildCounts
}

func loadLeaderBook(db *sql.DB) (leaderBook, error) {
	b := leaderBook{runs: map[string]leaderRun{}, busy: map[string]bool{}, recheckAt: map[string]time.Time{}, observing: map[string]bool{}}
	var data string
	switch err := db.QueryRow(`SELECT v FROM kv WHERE k = 'experimental_leader_mode'`).Scan(&data); err {
	case nil:
		if err := json.Unmarshal([]byte(data), &b.settings); err != nil {
			return b, fmt.Errorf("load Leader setting: %w", err)
		}
	case sql.ErrNoRows:
	default:
		return b, err
	}
	b.settings.MaxChildren = cmp.Or(b.settings.MaxChildren, leaderDefaultMaxChildren)
	err := loadRows(db, `SELECT data FROM leader_runs`, func(run *leaderRun) {
		if run.RootID == "" {
			run.RootID, run.Role, run.Deadline = run.ID, "leader", run.Created.Add(leaderReviewWindow)
		}
		b.runs[run.ID] = *run
	})
	return b, err
}

func writeLeaderJSON(tx *sql.Tx, object any, query string, keys ...any) error {
	data, err := json.Marshal(object)
	if err != nil {
		return err
	}
	_, err = tx.Exec(query, append(keys, string(data))...)
	return err
}

func (sp *Super) saveLeaderLocked(run *leaderRun, op *leaderOp, entries ...*Entry) error {
	var nextDeferred []string
	var clearedDeferredID string
	if run != nil {
		previous := sp.leaders.runs[run.ID]
		if previous.Decision != run.Decision || run.State != "waiting_human" {
			nextDeferred = sp.st.withoutDeferred(func(id string) bool { return id == previous.Decision })
			if nextDeferred != nil {
				clearedDeferredID = previous.Decision
			}
		}
	}
	tx, err := sp.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if run != nil {
		if leaderTerminal(run.State) && (!leaderTerminal(sp.leaders.runs[run.ID].State) || run.FinishedAt.IsZero()) {
			run.FinishedAt = time.Now()
		}
		if err := writeLeaderJSON(tx, run, `INSERT INTO leader_runs VALUES (?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data`, run.ID); err != nil {
			return err
		}
	}
	if op != nil {
		if err := writeLeaderJSON(tx, op, `INSERT INTO leader_ops VALUES (?,?,?) ON CONFLICT(actor_instance,request_id) DO UPDATE SET data=excluded.data`, op.Actor, op.Request); err != nil {
			return err
		}
	}
	if len(entries) != 0 {
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return err
		}
		for _, e := range entries {
			if err := writeEntry(tx, e); err != nil {
				return err
			}
		}
	}
	if err := writeDeferredTx(tx, nextDeferred); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	sp.applyDeferredLocked(nextDeferred)
	if run != nil {
		previous := sp.leaders.runs[run.ID]
		sp.leaders.runs[run.ID] = *run
		sp.leaders.rev++
		if run.State != "uncertain" {
			delete(sp.leaders.recheckAt, run.ID)
		} else if previous.State != "uncertain" && leaderHasScreenReceipt(run.Primitive) && !run.SentAt.IsZero() {
			if sp.leaders.recheckAt == nil {
				sp.leaders.recheckAt = map[string]time.Time{}
			}
			sp.leaders.recheckAt[run.ID] = time.Now().Add(leaderUncertainRecheckEvery)
		}
	}
	for _, e := range entries {
		sp.appendEntryLocked(e)
	}
	if clearedDeferredID != "" {
		sp.refreshTaskIndexForDecisionLocked(clearedDeferredID, sp.now())
	}
	sp.notifySubscribersLocked()
	return nil
}
