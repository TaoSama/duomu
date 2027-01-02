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
	ask               bool
}

type topicInventory struct {
	entries map[string]topicRow
	workers map[string]topicRow
	timers  map[string]topicRow
	tasks   map[string]topicRow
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
		entries: map[string]topicRow{}, workers: map[string]topicRow{}, timers: map[string]topicRow{}, tasks: map[string]topicRow{},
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
	inMem := make(map[string]bool, len(sp.st.Entries))
	for _, e := range sp.st.Entries {
		if e == nil || e.ID == "" {
			continue
		}
		inMem[e.ID] = true
		row := inv.entries[e.ID]
		row.id, row.topic, row.thread, row.at, row.ask = e.ID, e.Topic, e.Thread, e.At, askEntry(e)
		inv.entries[e.ID] = row
	}
	if err := sp.readTopicOwnersTx(tx, &inv); err != nil {
		return inv, err
	}
	rows, err = tx.Query(`SELECT path, COALESCE(data->>'topic','') FROM task_followups WHERE json_valid(data)`)
	if err != nil {
		return inv, err
	}
	for rows.Next() {
		var row topicRow
		if err := rows.Scan(&row.id, &row.topic); err != nil {
			rows.Close()
			return inv, err
		}
		row.inDB = true
		inv.tasks[row.id] = row
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return inv, err
	}
	rows.Close()
	for path, task := range sp.st.TaskFollowups {
		if task == nil {
			continue
		}
		row := inv.tasks[path]
		row.id, row.topic = path, task.Topic
		inv.tasks[path] = row
	}
	checkedDecisions := map[string]bool{}
	for _, task := range sp.st.TaskFollowups {
		if task == nil || cleanTopic(task.Topic) != "" || task.Decision == "" {
			continue
		}
		id := task.Decision
		if inMem[id] || checkedDecisions[id] {
			continue
		}
		checkedDecisions[id] = true
		row, ok := inv.entries[id]
		if !ok {
			continue
		}
		if cached, ok := sp.heldCache[id]; ok {
			row.ask = askEntry(cached)
			inv.entries[id] = row
			continue
		}
		if !row.inDB {
			continue
		}
		var raw string
		if err := tx.QueryRow(`SELECT data FROM entries WHERE id = ?`, id).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return inv, err
		}
		var e Entry
		if json.Unmarshal([]byte(raw), &e) == nil {
			row.ask = askEntry(&e)
			inv.entries[id] = row
		}
	}
	return inv, nil
}

// readTopicOwnersTx reads the workers and timers, which have few rows.
func (sp *Super) readTopicOwnersTx(tx *sql.Tx, inv *topicInventory) error {
	rows, err := tx.Query(`SELECT name, COALESCE(data->>'topic',''), COALESCE(data->>'thread',''), created_at
		FROM workers WHERE json_valid(data)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var row topicRow
		var seconds int64
		if err := rows.Scan(&row.id, &row.topic, &row.thread, &seconds); err != nil {
			rows.Close()
			return err
		}
		row.at, row.inDB = topicTime(seconds), true
		inv.workers[row.id] = row
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	rows, err = tx.Query(`SELECT id, COALESCE(data->>'topic',''), COALESCE(data->>'thread',''),
		COALESCE(data->>'last_run','') FROM timers WHERE json_valid(data)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var row topicRow
		var lastRun string
		if err := rows.Scan(&row.id, &row.topic, &row.thread, &lastRun); err != nil {
			rows.Close()
			return err
		}
		row.at, row.inDB = parseTopicTime(lastRun), true
		inv.timers[row.id] = row
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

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
	return nil
}

type topicPlan struct {
	entries, workers, timers, tasks map[string]topicRow
	affected, sources               map[string]bool
	missing                         []string
}

func (p topicPlan) any() bool {
	return len(p.entries)+len(p.workers)+len(p.timers)+len(p.tasks) > 0
}

func (p topicPlan) result(req topicOrganizeRequest) topicOrganizeResult {
	return topicOrganizeResult{From: req.From, To: req.To, DryRun: req.DryRun,
		Entries: len(p.entries), Workers: len(p.workers), Timers: len(p.timers), Tasks: len(p.tasks)}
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

// planTaskMovesLocked selects tasks whose stored topic changes during this
// topic rename, merge, or explicit set.
func (sp *Super) planTaskMovesLocked(inv topicInventory, req topicOrganizeRequest, p *topicPlan) {
	p.tasks = map[string]topicRow{}
	org := &taskTopicOrganize{req: req, inv: inv, plan: *p}
	for path, task := range sp.st.TaskFollowups {
		if task == nil {
			continue
		}
		if _, changed := sp.syncTaskTopicLocked(nil, task, taskTopicChange{organize: org}); !changed {
			continue
		}
		row := inv.tasks[path]
		row.id = path
		p.tasks[path] = row
	}
	if req.From != "" {
		for path, row := range inv.tasks {
			if sp.st.TaskFollowups[path] == nil && row.topic == req.From && row.topic != req.To {
				p.tasks[path] = row
			}
		}
	}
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
	if done, _ := sp.searchBackfillChans(); done != nil {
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
	sp.planTaskMovesLocked(inv, req, &plan)
	result = plan.result(req)
	if len(plan.missing) > 0 {
		return result, fmt.Errorf("%w: %s", errTopicTargetNotFound, strings.Join(plan.missing, "; "))
	}
	if !plan.any() || req.DryRun {
		return result, nil
	}

	revision := sp.st.ChatRevision + 1
	txRes, err := sp.writeTopicChangesTx(tx, req.From, req.To, plan, revision)
	if err != nil {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	if req.From != "" && req.To != "" && req.From != req.To {
		sp.topicRenamesLoaded = false
	}
	nextEntries := txRes.nextEntries

	org := &taskTopicOrganize{req: req, inv: inv, plan: plan}
	for path := range plan.tasks {
		if task := sp.st.TaskFollowups[path]; task != nil {
			sp.syncTaskTopicLocked(task, task, taskTopicChange{organize: org})
		}
	}
	if len(plan.tasks) > 0 && sp.s != nil {
		sp.s.tasksVersion.Add(1)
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
	if txRes.topicProjectChanged {
		sp.searchDeleteGen = txRes.nextSearchDeleteGen
		sp.searchHashesInit = false
		sp.searchHashes = nil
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

type topicOrganizeTxResult struct {
	nextEntries         map[string]*Entry
	topicProjectChanged bool
	nextSearchDeleteGen uint64
}

func (sp *Super) writeTopicChangesTx(tx *sql.Tx, from, to string, plan topicPlan, revision int) (topicOrganizeTxResult, error) {
	var res topicOrganizeTxResult
	beforeResolver, err := loadSearchProjectResolverTopicsTx(tx, sp.st, plan.affected)
	if err != nil {
		return res, err
	}
	beforeProjects := make(map[string]string, len(plan.affected))
	for key := range plan.affected {
		if key != "" {
			beforeProjects[key] = beforeResolver.forTopic(key)
		}
	}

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
			if _, err := tx.Exec(`UPDATE entries SET data=json_set(data,'$.topic',?), topic_key=? WHERE id=?`, to, topicKey(to), id); err != nil {
				return res, err
			}
			if next == nil {
				var raw string
				if err := tx.QueryRow(`SELECT data FROM entries WHERE id=?`, id).Scan(&raw); err != nil {
					return res, err
				}
				next = new(Entry)
				if err := json.Unmarshal([]byte(raw), next); err != nil {
					return res, err
				}
			}
		} else {
			if next == nil {
				return res, fmt.Errorf("missing live entry %s", id)
			}
			if err := writeEntry(tx, next); err != nil {
				return res, err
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
				return res, err
			}
			if err := json.Unmarshal([]byte(raw), next); err != nil {
				return res, err
			}
		} else {
			return res, fmt.Errorf("missing live worker %s", name)
		}
		next.Topic = to
		if change.inDB {
			if _, err := tx.Exec(`UPDATE workers SET data=json_set(data,'$.topic',?), topic_key=? WHERE name=?`, to, topicKey(to), name); err != nil {
				return res, err
			}
		} else {
			if err := writeWorker(tx, next); err != nil {
				return res, err
			}
			newRow = true
		}
		nextWorkers[name] = next
	}

	for id, change := range plan.timers {
		if change.inDB {
			if _, err := tx.Exec(`UPDATE timers SET data=json_set(data,'$.topic',?) WHERE id=?`, to, id); err != nil {
				return res, err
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
			return res, fmt.Errorf("missing live timer %s", id)
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(`INSERT INTO timers(id,data) VALUES(?,?)`, id, string(raw)); err != nil {
			return res, err
		}
		newRow = true
	}

	taskTo := cleanTopic(to)
	for path, change := range plan.tasks {
		if change.inDB {
			if _, err := tx.Exec(`UPDATE task_followups SET data=json_set(data,'$.topic',?) WHERE path=?`, taskTo, path); err != nil {
				return res, err
			}
			continue
		}
		cur := sp.st.TaskFollowups[path]
		if cur == nil {
			return res, fmt.Errorf("missing live task %s", path)
		}
		cp := *cur
		cp.Topic = taskTo
		cp.DecisionDeferred, cp.DecisionDismissed = false, false
		raw, err := json.Marshal(&cp)
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(`INSERT INTO task_followups(path,data) VALUES(?,?)`, path, string(raw)); err != nil {
			return res, err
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
	projResolver, err := loadSearchProjectResolverTopicsTx(tx, postState, plan.affected)
	if err != nil {
		return res, err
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
					return res, err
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
				return res, err
			}
		}
	}

	var changedTopics []string
	changedSet := map[string]bool{}
	for key := range plan.affected {
		if key == "" {
			continue
		}
		if beforeProjects[key] != projResolver.forTopic(key) {
			changedTopics = append(changedTopics, key)
			changedSet[key] = true
		}
	}
	sort.Strings(changedTopics)
	for _, key := range changedTopics {
		if err := reconcileTopicSearchDocsProjectTx(tx, key, projResolver); err != nil {
			return res, err
		}
	}
	if len(changedSet) > 0 {
		// Also reconcile any un-flushed in-memory entries/workers in changed topics
		// whose search_docs rows may already exist from pending indexing.
		for _, e := range postState.Entries {
			if e == nil || e.ID == "" || e.Removed {
				continue
			}
			if !changedSet[strings.ToLower(cleanTopic(e.Topic))] {
				continue
			}
			proj := projResolver.forEntry(e)
			if _, err := tx.Exec(`UPDATE search_docs SET project=?, hash='' WHERE doc_id=? AND project != ?`, proj, "entry:"+e.ID, proj); err != nil {
				return res, err
			}
			for _, p := range entryFilePaths(e) {
				affectedFiles[p] = true
			}
		}
		for _, w := range postState.Workers {
			if w == nil || w.Name == "" {
				continue
			}
			if !changedSet[strings.ToLower(cleanTopic(w.Topic))] {
				continue
			}
			proj := projResolver.forWorker(w)
			if _, err := tx.Exec(`UPDATE search_docs SET project=?, hash='' WHERE doc_id=? AND project != ?`, proj, "worker:"+w.Name, proj); err != nil {
				return res, err
			}
		}
		nextGen, err := bumpSearchDeleteGenTx(tx)
		if err != nil {
			return res, err
		}
		res.topicProjectChanged = true
		res.nextSearchDeleteGen = nextGen
	}

	if newRow {
		if err := writeStateSeq(tx, sp.st.Seq); err != nil {
			return res, err
		}
	}
	if from != "" && to != "" && from != to {
		now := time.Now().Unix()
		if _, err := tx.Exec(`INSERT INTO topic_renames(old_name, new_name, updated_at) VALUES(?, ?, ?)
			ON CONFLICT(old_name) DO UPDATE SET new_name=excluded.new_name, updated_at=excluded.updated_at`, from, to, now); err != nil {
			return res, err
		}
		if _, err := tx.Exec(`UPDATE topic_renames SET new_name=?, updated_at=? WHERE new_name=?`, to, now, from); err != nil {
			return res, err
		}
		if _, err := tx.Exec(`DELETE FROM topic_renames WHERE old_name = new_name`); err != nil {
			return res, err
		}
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('chat_revision',?)
		ON CONFLICT(k) DO UPDATE SET v=excluded.v`, strconv.Itoa(revision)); err != nil {
		return res, err
	}
	if _, err := reconcileDeletedSearchDocsTx(tx, plan.affected, affectedFiles, nil, &projResolver); err != nil {
		return res, err
	}
	res.nextEntries = nextEntries
	return res, nil
}
