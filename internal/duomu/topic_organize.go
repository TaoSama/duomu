package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type topicRow struct {
	id, topic, thread string
	at                time.Time
	inDB              bool
}

type topicInventory struct {
	entries map[string]topicRow
	workers map[string]topicRow
	timers  map[string]topicRow
}

func topicTime(seconds int64) time.Time {
	if seconds == 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
}

func parseTopicTime(raw string) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, raw)
	return at
}

func (sp *Super) readTopicInventoryTx(tx *sql.Tx) (topicInventory, error) {
	inv := topicInventory{
		entries: map[string]topicRow{}, workers: map[string]topicRow{}, timers: map[string]topicRow{},
	}
	rows, err := tx.Query(`SELECT id, COALESCE(data->>'topic',''), COALESCE(thread,''), at
		FROM entries WHERE json_valid(data)`)
	if err != nil {
		return inv, err
	}
	for rows.Next() {
		var row topicRow
		var seconds int64
		if err := rows.Scan(&row.id, &row.topic, &row.thread, &seconds); err != nil {
			rows.Close()
			return inv, err
		}
		row.at, row.inDB = topicTime(seconds), true
		inv.entries[row.id] = row
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return inv, err
	}
	rows.Close()

	rows, err = tx.Query(`SELECT name, COALESCE(data->>'topic',''), COALESCE(data->>'thread',''), created_at
		FROM workers WHERE json_valid(data)`)
	if err != nil {
		return inv, err
	}
	for rows.Next() {
		var row topicRow
		var seconds int64
		if err := rows.Scan(&row.id, &row.topic, &row.thread, &seconds); err != nil {
			rows.Close()
			return inv, err
		}
		row.at, row.inDB = topicTime(seconds), true
		inv.workers[row.id] = row
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return inv, err
	}
	rows.Close()

	rows, err = tx.Query(`SELECT id, COALESCE(data->>'topic',''), COALESCE(data->>'thread',''),
		COALESCE(data->>'last_run','') FROM timers WHERE json_valid(data)`)
	if err != nil {
		return inv, err
	}
	for rows.Next() {
		var row topicRow
		var lastRun string
		if err := rows.Scan(&row.id, &row.topic, &row.thread, &lastRun); err != nil {
			rows.Close()
			return inv, err
		}
		row.at, row.inDB = parseTopicTime(lastRun), true
		inv.timers[row.id] = row
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return inv, err
	}
	rows.Close()

	for _, e := range sp.st.Entries {
		if e == nil || e.ID == "" {
			continue
		}
		row := inv.entries[e.ID]
		row.id, row.topic, row.thread, row.at = e.ID, e.Topic, e.Thread, e.At
		inv.entries[e.ID] = row
	}
	for name, w := range sp.st.Workers {
		if w == nil {
			continue
		}
		row := inv.workers[name]
		row.id, row.topic, row.thread = name, w.Topic, w.Thread
		row.at = w.CreatedAt
		if w.ReportAt.After(row.at) {
			row.at = w.ReportAt
		}
		if w.EndedAt.After(row.at) {
			row.at = w.EndedAt
		}
		inv.workers[name] = row
	}
	for _, timer := range sp.st.Timers {
		if timer == nil {
			continue
		}
		row := inv.timers[timer.ID]
		row.id, row.topic, row.thread = timer.ID, timer.Topic, timer.Thread
		if timer.LastRun != nil {
			row.at = *timer.LastRun
		}
		inv.timers[timer.ID] = row
	}
	return inv, nil
}

type topicPlan struct {
	entries, workers, timers map[string]topicRow
	affected, sources        map[string]bool
	missing                  []string
}

func (p topicPlan) any() bool {
	return len(p.entries)+len(p.workers)+len(p.timers) > 0
}

func (p topicPlan) result(req topicOrganizeRequest) topicOrganizeResult {
	return topicOrganizeResult{From: req.From, To: req.To, DryRun: req.DryRun,
		Entries: len(p.entries), Workers: len(p.workers), Timers: len(p.timers)}
}

func remainingTopicIDs(ids []string) map[string]bool {
	left := make(map[string]bool, len(ids))
	for _, id := range ids {
		left[id] = true
	}
	return left
}

// plan selects objects before any write. Explicit IDs must exist; a from move
// simply matches every row with that exact topic.
func (inv topicInventory) plan(req topicOrganizeRequest) topicPlan {
	p := topicPlan{
		entries: map[string]topicRow{}, workers: map[string]topicRow{}, timers: map[string]topicRow{},
		affected: map[string]bool{strings.ToLower(req.To): true}, sources: map[string]bool{},
	}
	entryIDs, workerIDs, timerIDs := remainingTopicIDs(req.Entries), remainingTopicIDs(req.Workers), remainingTopicIDs(req.Timers)
	planGroup := func(rows map[string]topicRow, left map[string]bool, changes map[string]topicRow, kind string) {
		for id, row := range rows {
			explicit := left[id]
			if explicit {
				delete(left, id)
			}
			selected := explicit || (req.From != "" && row.topic == req.From)
			if !selected || row.topic == req.To {
				continue
			}
			changes[id] = row
			p.affected[strings.ToLower(row.topic)] = true
			p.sources[row.topic] = true
		}
		var absent []string
		for id := range left {
			absent = append(absent, strconv.Quote(id))
		}
		if len(absent) > 0 {
			sort.Strings(absent)
			p.missing = append(p.missing, kind+" "+strings.Join(absent, ", "))
		}
	}
	planGroup(inv.entries, entryIDs, p.entries, "entry")
	planGroup(inv.workers, workerIDs, p.workers, "worker")
	planGroup(inv.timers, timerIDs, p.timers, "timer")
	return p
}

func (sp *Super) organizeTopics(ctx context.Context, req topicOrganizeRequest) (result topicOrganizeResult, err error) {
	result = topicOrganizeResult{From: req.From, To: req.To, DryRun: req.DryRun}
	if req.From != "" && req.From == req.To {
		return result, nil
	}
	if sp == nil || sp.db == nil {
		return result, errors.New("topic store is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, topicOrganizeTimeout)
	defer cancel()
	refreshMessages := false
	defer func() {
		if refreshMessages {
			sp.writeMessages()
		}
	}()
	// Let the startup index finish before taking the search lock; otherwise a
	// stale backfill snapshot could publish the old topic after this commit.
	if done := sp.searchBackfillDone; done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return result, ctx.Err()
		}
	}
	sp.dbMaintMu.Lock()
	defer sp.dbMaintMu.Unlock()
	sp.searchSyncMu.Lock()
	defer sp.searchSyncMu.Unlock()
	sp.mu.Lock()
	defer sp.mu.Unlock()

	tx, err := sp.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	inv, err := sp.readTopicInventoryTx(tx)
	if err != nil {
		return result, err
	}
	plan := inv.plan(req)
	result = plan.result(req)
	if len(plan.missing) > 0 {
		return result, fmt.Errorf("%w: %s", errTopicTargetNotFound, strings.Join(plan.missing, "; "))
	}
	if !plan.any() || req.DryRun {
		return result, nil
	}

	revision := sp.st.ChatRevision + 1
	nextEntries, err := sp.writeTopicChangesTx(tx, req.To, plan, revision)
	if err != nil {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}

	for i, e := range sp.st.Entries {
		if e != nil {
			if next := nextEntries[e.ID]; next != nil {
				sp.st.Entries[i] = next
			}
		}
	}
	for name, change := range plan.workers {
		if w := sp.st.Workers[name]; w != nil {
			w.Topic = req.To
			// Only new rows went through writeWorker, which persists these keys.
			if !change.inDB && workerInherentlySearchExcluded(w) {
				sp.publishExcludedSessionKeysLocked(workerSearchSessionKeys(w))
			}
		}
	}
	for _, timer := range sp.st.Timers {
		if timer != nil {
			if _, ok := plan.timers[timer.ID]; ok {
				timer.Topic = req.To
			}
		}
	}
	for id := range plan.entries {
		delete(sp.pinnedCache, id)
		delete(sp.heldCache, id)
		delete(sp.searchHashes, "entry:"+id)
		if next := nextEntries[id]; next != nil {
			for _, p := range entryFilePaths(next) {
				delete(sp.searchHashes, "file:"+p)
			}
		}
	}
	for name := range plan.workers {
		delete(sp.searchHashes, "worker:"+name)
	}
	for id := range plan.timers {
		delete(sp.searchHashes, "timer:"+id)
	}
	for key := range plan.affected {
		delete(sp.searchHashes, "topic:"+key)
	}
	for source := range plan.sources {
		if source != "" {
			sp.invalidateTopicChatAtLocked(source)
		}
	}
	sp.invalidateTopicChatAtLocked(req.To)
	sp.st.ChatRevision = revision
	// Rows and search docs are already committed. Do not mark the whole state
	// dirty: a later unrelated flush must not rewrite cold rows from memory.
	sp.notifySubscribersLocked()
	refreshMessages = len(plan.entries)+len(plan.workers) > 0
	return result, nil
}

func (sp *Super) writeTopicChangesTx(tx *sql.Tx, to string, plan topicPlan, revision int) (map[string]*Entry, error) {
	pinned := sp.pinnedSetLocked()
	nextEntries := make(map[string]*Entry, len(plan.entries))
	nextWorkers := make(map[string]*Worker, len(plan.workers))
	affectedFiles := map[string]bool{}
	newRow := false

	for id, change := range plan.entries {
		var next *Entry
		if cur := sp.memEntryLocked(id); cur != nil {
			cp := *cur
			cp.Topic = to
			next = &cp
		}
		if change.inDB {
			if _, err := tx.Exec(`UPDATE entries SET data=json_set(data,'$.topic',?) WHERE id=?`, to, id); err != nil {
				return nil, err
			}
			if next == nil {
				var raw string
				if err := tx.QueryRow(`SELECT data FROM entries WHERE id=?`, id).Scan(&raw); err != nil {
					return nil, err
				}
				next = new(Entry)
				if err := json.Unmarshal([]byte(raw), next); err != nil {
					return nil, err
				}
			}
		} else {
			if next == nil {
				return nil, fmt.Errorf("missing live entry %s", id)
			}
			if err := writeEntry(tx, next); err != nil {
				return nil, err
			}
			newRow = true
		}
		nextEntries[id] = next
		for _, p := range entryFilePaths(next) {
			affectedFiles[p] = true
		}
	}

	for name, change := range plan.workers {
		next := new(Worker)
		if cur := sp.st.Workers[name]; cur != nil {
			cp := *cur
			next = &cp
		} else if change.inDB {
			var raw string
			if err := tx.QueryRow(`SELECT data FROM workers WHERE name=?`, name).Scan(&raw); err != nil {
				return nil, err
			}
			if err := json.Unmarshal([]byte(raw), next); err != nil {
				return nil, err
			}
		} else {
			return nil, fmt.Errorf("missing live worker %s", name)
		}
		next.Topic = to
		if change.inDB {
			if _, err := tx.Exec(`UPDATE workers SET data=json_set(data,'$.topic',?) WHERE name=?`, to, name); err != nil {
				return nil, err
			}
		} else {
			if err := writeWorker(tx, next); err != nil {
				return nil, err
			}
			newRow = true
		}
		nextWorkers[name] = next
	}

	for id, change := range plan.timers {
		if change.inDB {
			if _, err := tx.Exec(`UPDATE timers SET data=json_set(data,'$.topic',?) WHERE id=?`, to, id); err != nil {
				return nil, err
			}
			continue
		}
		var next *Timer
		for _, timer := range sp.st.Timers {
			if timer != nil && timer.ID == id {
				cp := *timer
				cp.Topic = to
				next = &cp
				break
			}
		}
		if next == nil {
			return nil, fmt.Errorf("missing live timer %s", id)
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`INSERT INTO timers(id,data) VALUES(?,?)`, id, string(raw)); err != nil {
			return nil, err
		}
		newRow = true
	}

	postState := &State{
		Entries: make([]*Entry, 0, len(sp.st.Entries)),
		Workers: make(map[string]*Worker, len(sp.st.Workers)),
	}
	for _, e := range sp.st.Entries {
		if e == nil {
			continue
		}
		if next := nextEntries[e.ID]; next != nil {
			postState.Entries = append(postState.Entries, next)
		} else {
			postState.Entries = append(postState.Entries, e)
		}
	}
	for name, w := range sp.st.Workers {
		if w == nil {
			continue
		}
		if next := nextWorkers[name]; next != nil {
			postState.Workers[name] = next
		} else {
			postState.Workers[name] = w
		}
	}
	projResolver, err := loadSearchProjectResolverTx(tx, postState, plan.affected)
	if err != nil {
		return nil, err
	}
	for _, next := range nextEntries {
		if searchEntryIndexable(next) {
			doc := searchDocForEntry(next, pinned)
			if doc.DocID != "" {
				if proj := projResolver.forEntry(next); doc.Project != proj {
					doc.Project = proj
					doc = doc.withHash()
				}
				if err := upsertSearchDoc(tx, doc); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, next := range nextWorkers {
		doc := searchDocForWorker(next)
		if doc.DocID != "" {
			if proj := projResolver.forWorker(next); doc.Project != proj {
				doc.Project = proj
				doc = doc.withHash()
			}
			if err := upsertSearchDoc(tx, doc); err != nil {
				return nil, err
			}
		}
	}

	if newRow {
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('chat_revision',?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`, strconv.Itoa(revision)); err != nil {
		return nil, err
	}
	if _, err := reconcileDeletedSearchDocsTx(tx, plan.affected, affectedFiles, nil, &projResolver); err != nil {
		return nil, err
	}
	return nextEntries, nil
}
