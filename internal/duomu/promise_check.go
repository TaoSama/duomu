package duomu

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

const (
	promiseCheckSender = "promise-check"
	promiseActionTimer = "timer"
	promiseActionSpawn = "spawn"
	promiseActionTask  = "task"
	promiseActionAsk   = "ask"

	promiseReminderText = "上一轮回复承诺了后续行动，但本轮没有记录待办、任务、跟进或提问卡。请补记承诺的工作，或明确说明不会继续跟进。本提醒不代表安排定时任务或执行操作的授权。不要只重复承诺。"
)

type promiseTurn struct {
	Pane        string
	DeliveredAt time.Time
	Reply       string
}

type promiseActionScope struct {
	Pane      string
	StartedAt time.Time
	Valid     bool
}

type promiseIngestFunc func(source, thread, from, text, key, target, ref string) (*Trigger, error)

func promiseCheckEnabled(settings Settings) bool {
	return settings.PromiseCheck == nil || *settings.PromiseCheck
}

// promiseActionScope binds a command to the turn that accepted it, including
// while a slow spawn is waiting for its launch result.
func (s *Server) promiseActionScope(r *http.Request) promiseActionScope {
	if s == nil || s.sup == nil || r == nil {
		return promiseActionScope{}
	}
	pane := strings.TrimSpace(getDualHeader(r.Header, watchPaneHeader))
	if pane != "" {
		pane = join(pane, s.replyOrigin(r))
	} else {
		pane = s.resolveCodexCallerPane(r)
	}
	if pane == "" {
		return promiseActionScope{}
	}
	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	turn := sp.routerTurn
	if turn == nil || turn.Pane != pane || sp.privateAskPane == pane {
		return promiseActionScope{}
	}
	return promiseActionScope{Pane: pane, StartedAt: turn.StartedAt, Valid: true}
}

func (sp *Super) recordPromiseAction(scope promiseActionScope, action string) {
	if !scope.Valid {
		return
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	turn := sp.routerTurn
	if turn == nil || turn.Pane != scope.Pane || !turn.StartedAt.Equal(scope.StartedAt) ||
		sp.privateAskPane == scope.Pane || slices.Contains(turn.PromiseActions, action) {
		return
	}
	next := *turn
	next.PromiseActions = append(slices.Clone(turn.PromiseActions), action)
	if !sp.saveRouterProgressLocked(&next, sp.routerFresh) {
		log.Printf("record Router follow-up action %q: save failed", action)
	}
}

// promiseSnapshotLocked captures only replies actually posted to the main chat.
// Failed may describe an earlier retry; the caller has already verified that
// the current attempt settled without a provider error.
func (sp *Super) promiseSnapshotLocked(turn *routerTurn) (*promiseTurn, error) {
	if turn == nil || hasPromiseAction(turn.PromiseActions) || !promiseCheckEnabled(sp.st.Settings) {
		return nil, nil
	}
	reminder := false
	for _, id := range turn.Triggers {
		t, err := sp.deliveryTriggerLocked(id)
		if err != nil {
			return nil, err
		}
		if t == nil || t.From != promiseCheckSender {
			reminder = false
			break
		}
		reminder = true
	}
	if reminder {
		return nil, nil
	}
	var replies []string
	for _, e := range sp.st.Entries {
		if e.At.After(turn.StartedAt) && e.Role == routerName && e.Thread == mainThread && !e.Removed {
			replies = append(replies, e.Text)
		}
	}
	if len(replies) == 0 {
		return nil, nil
	}
	latestDelivery := turn.LastAt
	for _, trigger := range sp.st.Triggers {
		if at := trigger.Deliveries[routerName].At; at.After(latestDelivery) {
			latestDelivery = at
		}
	}
	return &promiseTurn{
		Pane: turn.Pane, DeliveredAt: latestDelivery, Reply: strings.Join(replies, "\n"),
	}, nil
}

func (sp *Super) startPromiseCheck(turn *promiseTurn) {
	if turn == nil {
		return
	}
	if check := sp.promiseCheckFn; check != nil {
		check(turn)
		return
	}
	go sp.checkPromise(turn, sp.ingestDurableLocked)
}

func (sp *Super) checkPromise(turn *promiseTurn, ingest promiseIngestFunc) {
	if err := sp.runPromiseCheck(turn, ingest); err != nil {
		log.Printf("check Router follow-up promise: %v", err)
	}
}

func (sp *Super) runPromiseCheck(turn *promiseTurn, ingest promiseIngestFunc) error {
	if turn == nil {
		return nil
	}
	matches := promiseMatches(turn.Reply)
	if len(matches) == 0 || !promiseCheckEnabled(sp.settings()) {
		return nil
	}

	sp.promiseMu.Lock()
	defer sp.promiseMu.Unlock()
	prefix := promiseReceiptKey(mainThread) + ":"
	fingerprints := make([]string, 0, len(matches))
	for _, match := range matches {
		fingerprints = append(fingerprints, promiseFingerprint(match))
	}
	slices.Sort(fingerprints)
	fingerprints = slices.Compact(fingerprints)
	known, err := loadPromiseFingerprints(sp.db, prefix, fingerprints)
	if err != nil {
		return err
	}
	var fresh []string
	for _, fingerprint := range fingerprints {
		if !known[fingerprint] {
			fresh = append(fresh, fingerprint)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	if err := writePromiseFingerprints(sp.db, prefix, fresh); err != nil {
		return err
	}
	rollback := func() error {
		return deletePromiseFingerprints(sp.db, prefix, fresh)
	}

	sp.mu.Lock()
	if !promiseCheckEnabled(sp.st.Settings) || !sp.promiseTurnCurrentLocked(turn) {
		sp.mu.Unlock()
		return rollback()
	}
	reminderKey := promiseReminderKey(fresh)
	queued, err := ingest("system", mainThread, promiseCheckSender, promiseReminderText, reminderKey, routerName, "")
	sp.mu.Unlock()
	if err != nil {
		if rollbackErr := rollback(); rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("roll back promise receipt: %w", rollbackErr))
		}
		return err
	}
	if queued != nil {
		sp.wakeRouterLoop()
	}
	return nil
}

// promiseTurnCurrentLocked rejects a reminder when another turn has started or
// already completed since the sampled turn settled.
func (sp *Super) promiseTurnCurrentLocked(turn *promiseTurn) bool {
	if sp.routerTurn != nil || sp.routerLaunching || sp.routerRestarting || sp.routerSwitch != nil ||
		sp.handover != nil || sp.privateAskPane == turn.Pane || sp.routerBusySendingLocked() {
		return false
	}
	for _, trigger := range sp.st.Triggers {
		if trigger.Deliveries[routerName].At.After(turn.DeliveredAt) {
			return false
		}
	}
	return true
}

func hasPromiseAction(actions []string) bool {
	for _, action := range actions {
		switch action {
		case promiseActionTimer, promiseActionSpawn, promiseActionTask, promiseActionAsk:
			return true
		}
	}
	return false
}

func promiseTaskCommitted(action string, task *TaskFollowup) bool {
	if task == nil || action == "close" || !task.ClosedAt.IsZero() {
		return false
	}
	switch action {
	case "start", "progress", "review", "wait", "resolve", "remind":
		return !task.NextAt.IsZero() || task.Decision != ""
	default:
		return false
	}
}

func promiseFingerprint(text string) string {
	return sha256Hex([]byte(normalizePromiseClause(text)))
}

func promiseReceiptKey(thread string) string {
	return "promise-check:" + sha256Hex([]byte(thread))
}

func promiseReminderKey(fingerprints []string) string {
	return "promise-check:" + sha256Hex([]byte(strings.Join(fingerprints, "\n")))
}

func promiseFingerprintKeys(prefix string, fingerprints []string) []string {
	keys := make([]string, len(fingerprints))
	for i, fingerprint := range fingerprints {
		keys[i] = prefix + fingerprint
	}
	return keys
}

func loadPromiseFingerprints(db *sql.DB, prefix string, fingerprints []string) (map[string]bool, error) {
	known := map[string]bool{}
	if len(fingerprints) == 0 {
		return known, nil
	}
	keys := promiseFingerprintKeys(prefix, fingerprints)
	rows, err := db.Query(`SELECT k FROM kv WHERE k IN (?`+strings.Repeat(",?", len(keys)-1)+`)`, toAny(keys)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		known[strings.TrimPrefix(key, prefix)] = true
	}
	return known, rows.Err()
}

func writePromiseFingerprints(db *sql.DB, prefix string, fingerprints []string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, key := range promiseFingerprintKeys(prefix, fingerprints) {
		if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES(?, '1')`, key); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func deletePromiseFingerprints(db *sql.DB, prefix string, fingerprints []string) error {
	if len(fingerprints) == 0 {
		return nil
	}
	keys := promiseFingerprintKeys(prefix, fingerprints)
	_, err := db.Exec(`DELETE FROM kv WHERE k IN (?`+strings.Repeat(",?", len(keys)-1)+`)`, toAny(keys)...)
	return err
}
