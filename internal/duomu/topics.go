package duomu

import (
	"cmp"
	"errors"
	"hash/fnv"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// Topics and goals (话题与目标) is always on: Duomu files replies and workers
// under short topics and keeps the human's goals in memory/okr.md; the browser
// groups the chat by topic and shows the goals in the task panel.

const (
	// topicMaxRunes caps a topic title; the manual asks for 4–12 characters.
	topicMaxRunes = 24
	// activeTopicsWindow and activeTopicsMax bound the reuse list in messages.md.
	activeTopicsWindow = 24 * time.Hour
	activeTopicsMax    = 12
	// topicColors is how many topic colors the browser has (--topic-1…12).
	topicColors = 12
	// topicReadLimit bounds the messages one topic read returns.
	topicReadLimit = chatHistoryPageSize
)

// Topic states shown in the browser.
const (
	topicPending = "pending" // a message in it waits on the human
	topicDoing   = "doing"   // a worker on it is still running
	topicDone    = "done"
)

func cleanTopic(s string) string {
	s = oneLine(s)
	if r := []rune(s); len(r) > topicMaxRunes {
		s = strings.TrimSpace(string(r[:topicMaxRunes]))
	}
	return s
}

// memEntryLocked finds an entry still in memory (no DB read: callers run
// while the hub is busy and older entries keep the topic they were saved with).
func (sp *Super) memEntryLocked(id string) *Entry {
	for i := len(sp.st.Entries) - 1; i >= 0; i-- {
		if e := sp.st.Entries[i]; e.ID == id {
			return e
		}
	}
	return nil
}

// tagEntryLocked gives a new entry the topic it inherits: a worker's events
// are about that worker's topic.
func (sp *Super) tagEntryLocked(e *Entry) {
	if e == nil || e.Topic != "" {
		return
	}
	if e.Role == "event" && e.Ref != "" {
		if w := sp.st.Workers[e.Ref]; w != nil {
			e.Topic = w.Topic
		}
	}
}

// replyTopicLocked is the topic of Duomu's reply: the one it named, else the
// one of what it answers.
func (sp *Super) replyTopicLocked(topic, reID string) string {
	if topic = cleanTopic(topic); topic != "" {
		return topic
	}
	return sp.topicOfLocked(reID)
}

// sayTopicLocked is the topic of the human's message: an explicit whole-message
// quote's topic wins first, else an unambiguous topic from leading chat fragment
// quotes in text, else an explicit topic.
func (sp *Super) sayTopicLocked(topic, reID, text string) string {
	if reTopic := sp.topicOfLocked(reID); reTopic != "" {
		return reTopic
	}
	if qTopic := sp.chatQuotesTopicLocked(text); qTopic != "" {
		return qTopic
	}
	return cleanTopic(topic)
}

func (sp *Super) chatQuotesTopicLocked(text string) string {
	ids := chatQuoteEntryIDs(text)
	found := ""
	for _, id := range ids {
		t := sp.topicOfLocked(id)
		if t == "" {
			continue
		}
		if found == "" {
			found = t
		} else if found != t {
			return ""
		}
	}
	return found
}

// recentTopicsLocked lists the topics used since `since`, newest first.
func (sp *Super) recentTopicsLocked(since time.Time, max int) []string {
	var out []string
	for i := len(sp.st.Entries) - 1; i >= 0 && len(out) < max; i-- {
		e := sp.st.Entries[i]
		if e.At.Before(since) {
			break
		}
		if e.Topic != "" && !e.Removed && !slices.Contains(out, e.Topic) {
			out = append(out, e.Topic)
		}
	}
	return out
}

// topicView is one topic of the main chat, for the browser's topic bar.
type topicView struct {
	Name                string     `json:"name"`
	Color               int        `json:"color"` // 1…topicColors
	State               string     `json:"state"` // pending | doing | done
	Count               int        `json:"count"`
	Latest              time.Time  `json:"latest,omitzero"`
	LastChatAt          time.Time  `json:"last_chat_at,omitzero"`
	DoneAt              time.Time  `json:"done_at,omitzero"`
	BusySince           time.Time  `json:"busy_since,omitzero"`
	BusySinceFallback   bool       `json:"busy_since_fallback,omitempty"`
	PendingID           string     `json:"pending_id,omitempty"`
	PendingIDs          []string   `json:"pending_ids,omitempty"`
	Worker              string     `json:"worker,omitempty"` // the latest worker on it
	Scheduled           bool       `json:"scheduled,omitempty"`
	HasWaitingTimer     bool       `json:"has_waiting_timer,omitempty"`
	WaitingTimerNextRun *time.Time `json:"waiting_timer_next_run,omitempty"`
	ManualClosed        bool       `json:"manual_closed,omitempty"` // the human marked it done; fresh activity clears the marker
}

func isTopicChatEntry(e *Entry) bool {
	return e != nil && (e.Role == "user" || e.Role == "collie")
}

func topicStateRank(state string) int {
	switch state {
	case topicPending:
		return 0
	case topicDoing:
		return 1
	default:
		return 2
	}
}

func isWaitingTopicTimer(t *Timer) bool {
	return t != nil && t.Enabled && !t.Paused && !t.NextRun.IsZero() && isMainThread(t.Thread) && isOneShotTimerSpec(t.Spec)
}

// topicViewsLocked summarises the topics of the main chat entries in memory.
func (sp *Super) topicViewsLocked(pending []PendingItem) []topicView {
	index := map[string]int{}
	var out []topicView
	ensure := func(name string) int {
		if i, ok := index[name]; ok {
			return i
		}
		i := len(out)
		index[name] = i
		out = append(out, topicView{Name: name, State: topicDone})
		return i
	}
	for _, e := range sp.st.Entries {
		if e.Topic == "" || e.Removed || !isMainThread(e.Thread) {
			continue
		}
		i := ensure(e.Topic)
		out[i].Count++
		if isTopicChatEntry(e) && e.At.After(out[i].LastChatAt) {
			out[i].LastChatAt = e.At
			out[i].Latest = e.At
		}
	}
	for _, id := range sp.st.Deferred {
		e := sp.heldEntryLocked(id)
		if e == nil || e.Topic == "" || !isMainThread(e.Thread) {
			continue
		}
		_, existed := index[e.Topic]
		i := ensure(e.Topic)
		if !existed {
			out[i].Count = 1
		}
		if e.At.After(out[i].LastChatAt) {
			out[i].LastChatAt, out[i].Latest = e.At, e.At
		}
		out[i].State = topicDoing
	}
	for _, p := range pending {
		e := sp.memEntryLocked(p.ID)
		if e == nil {
			e = sp.heldEntryLocked(p.ID)
		}
		if e == nil || e.Topic == "" || e.Removed || !isMainThread(e.Thread) {
			continue
		}
		_, existed := index[e.Topic]
		i := ensure(e.Topic)
		if !existed {
			out[i].Count = 1
		}
		if isTopicChatEntry(e) && e.At.After(out[i].LastChatAt) {
			out[i].LastChatAt = e.At
			out[i].Latest = e.At
		}
		out[i].State = topicPending
		if !slices.Contains(out[i].PendingIDs, p.ID) {
			out[i].PendingIDs = append(out[i].PendingIDs, p.ID)
		}
		out[i].PendingID = p.ID
	}
	for _, t := range sp.st.Timers {
		if t == nil || !isMainThread(t.Thread) {
			continue
		}
		name := cleanTopic(t.Topic)
		if name == "" {
			continue
		}
		if !isOneShotTimerSpec(t.Spec) && !isWatchTimer(t) {
			out[ensure(name)].Scheduled = true
			continue
		}
		if !isWaitingTopicTimer(t) {
			continue
		}
		i := ensure(name)
		out[i].HasWaitingTimer = true
		if out[i].WaitingTimerNextRun == nil || t.NextRun.Before(*out[i].WaitingTimerNextRun) {
			nextRun := t.NextRun
			out[i].WaitingTimerNextRun = &nextRun
		}
		if out[i].State != topicPending {
			out[i].State = topicDoing
		}
	}
	endedAt := map[string]time.Time{} // when the last worker or task of a topic ended
	for _, task := range sp.st.TaskFollowups {
		name := sp.taskTopicLocked(task)
		i, ok := index[name]
		if !ok {
			continue
		}
		if !task.ClosedAt.IsZero() {
			if task.ClosedAt.After(endedAt[name]) {
				endedAt[name] = task.ClosedAt
			}
		} else if out[i].State != topicPending && !sp.taskSetAsideLocked(task) {
			out[i].State = topicDoing
		}
	}
	latestWorker := map[string]*Worker{}
	busySince := map[string]time.Time{}
	busyFallback := map[string]bool{}
	for _, w := range sp.st.Workers {
		if w.Topic == "" {
			continue
		}
		i, ok := index[w.Topic]
		if !ok {
			if !workerRunning(w) {
				continue
			}
			i = ensure(w.Topic)
		}
		if workerRunning(w) && out[i].State != topicPending { // any worker still on it, not only the latest
			out[i].State = topicDoing
		}
		if sp.workerActiveBusyLocked(w) {
			since, fb := w.BusySince, false
			if since.IsZero() {
				since, fb = w.CreatedAt, true
			}
			if !since.IsZero() {
				cur := busySince[w.Topic]
				if cur.IsZero() || since.Before(cur) {
					busySince[w.Topic] = since
					busyFallback[w.Topic] = fb
				} else if since.Equal(cur) && !fb {
					busyFallback[w.Topic] = false
				}
			}
		}
		if !workerRunning(w) && !w.EndedAt.IsZero() && w.EndedAt.After(endedAt[w.Topic]) {
			endedAt[w.Topic] = w.EndedAt
		}
		if l := latestWorker[w.Topic]; l == nil || w.CreatedAt.After(l.CreatedAt) || w.CreatedAt.Equal(l.CreatedAt) && w.Name > l.Name {
			latestWorker[w.Topic] = w
			out[i].Worker = w.Name
		}
	}
	if len(out) == 0 {
		return nil
	}
	for i := range out {
		if at := sp.topicChatAtLocked(out[i].Name, out[i].LastChatAt); !at.IsZero() {
			out[i].LastChatAt = at
			out[i].Latest = at
		}
		if out[i].State == topicDone {
			doneAt := endedAt[out[i].Name]
			if cached := sp.topicDoneAt[out[i].Name]; cached.After(doneAt) {
				doneAt = cached
			}
			if !doneAt.IsZero() {
				out[i].DoneAt = doneAt
				sp.recordTopicDoneAtLocked(out[i].Name, doneAt)
			}
		} else {
			if since := busySince[out[i].Name]; !since.IsZero() {
				out[i].BusySince = since
				out[i].BusySinceFallback = busyFallback[out[i].Name]
			}
			sp.clearTopicDoneAtLocked(out[i].Name)
		}
	}
	// A persisted manual close wins over the live signals above: the topic
	// stays in the done group (and shows the close time) until new activity
	// clears the marker, at which point ordinary derivation takes over.
	sp.applyManualCloseLocked(out)
	slices.SortFunc(out, func(a, b topicView) int {
		if c := cmp.Compare(topicStateRank(a.State), topicStateRank(b.State)); c != 0 {
			return c
		}
		if c := b.LastChatAt.Compare(a.LastChatAt); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	sp.assignTopicViewsColorsLocked(out)
	return out
}

// taskTopicLocked is the topic a task belongs to: its stored topic once bound,
// else (for legacy tasks without a stored topic) its worker's or linked card's
// topic. Stored topics stay fixed across worker rebinds and follow explicit
// topic moves; legacy tasks follow their worker or card.
func (sp *Super) taskTopicLocked(task *TaskFollowup) string {
	if task == nil {
		return ""
	}
	if topic := cleanTopic(task.Topic); topic != "" {
		return topic
	}
	if w := sp.taskTopicWorkerLocked(task); w != nil && w.Topic != "" {
		return w.Topic
	}
	if task.Decision == "" {
		return ""
	}
	if e := sp.heldEntryLocked(task.Decision); e != nil && isMainThread(e.Thread) {
		return e.Topic
	}
	return ""
}

// taskTopicFromInventoryLocked resolves a task's current topic from an already
// loaded organize inventory without issuing a second-connection DB query.
func (sp *Super) taskTopicFromInventoryLocked(task *TaskFollowup, inv topicInventory) string {
	if task == nil {
		return ""
	}
	if topic := cleanTopic(task.Topic); topic != "" {
		return topic
	}
	if w := sp.taskTopicWorkerLocked(task); w != nil && w.Topic != "" {
		return w.Topic
	}
	if task.Decision == "" {
		return ""
	}
	if row, ok := inv.entries[task.Decision]; ok && row.ask && isMainThread(row.thread) {
		return row.topic
	}
	return ""
}

// taskTopicWorkerLocked finds the worker a task is bound to. A resumed worker
// has a new creation time and no first session; it still counts, while a fresh
// worker that only reuses the name does not.
func (sp *Super) taskTopicWorkerLocked(task *TaskFollowup) *Worker {
	if task == nil || task.Worker == "" {
		return nil
	}
	if w := sp.st.Workers[task.Worker]; w != nil &&
		(w.CreatedAt.Equal(task.WorkerCreated) || w.Session != "" && w.FirstSession == "") {
		return w
	}
	return nil
}

type taskTopicChange struct {
	worker   *Worker
	decision *Entry
	organize *taskTopicOrganize
}

type taskTopicOrganize struct {
	req  topicOrganizeRequest
	inv  topicInventory
	plan topicPlan
}

// syncTaskTopicLocked decides a task's topic across every bind, move, set, and
// merge path and stores it on dst when dst is non-nil. It reports whether the
// stored topic changes.
func (sp *Super) syncTaskTopicLocked(dst, current *TaskFollowup, change taskTopicChange) (string, bool) {
	if current == nil {
		return "", false
	}
	stored := cleanTopic(current.Topic)
	var cur string
	if org := change.organize; org != nil {
		cur = sp.taskTopicFromInventoryLocked(current, org.inv)
	} else {
		cur = sp.taskTopicLocked(current)
	}
	next := cur
	if org := change.organize; org != nil {
		next = sp.organizedTaskTopicLocked(current, cur, org.req, org.inv, org.plan)
	} else if next == "" {
		if change.worker != nil {
			next = cleanTopic(change.worker.Topic)
		}
		if next == "" && change.decision != nil && isMainThread(change.decision.Thread) {
			next = cleanTopic(change.decision.Topic)
		}
	}
	next = cleanTopic(next)
	if next == "" {
		return "", false
	}
	changed := next != stored
	if dst != nil {
		dst.Topic = next
	}
	return next, changed
}

func (sp *Super) organizedTaskTopicLocked(task *TaskFollowup, cur string, req topicOrganizeRequest, inv topicInventory, plan topicPlan) string {
	if req.From != "" {
		if cur == req.From {
			return req.To
		}
		return ""
	}
	if w := sp.taskTopicWorkerLocked(task); w != nil {
		if moved, ok := plan.workers[w.Name]; ok && moved.topic == cur {
			return req.To
		}
		if w.Topic != "" && w.Topic == cur {
			return ""
		}
	}
	if task.Decision != "" {
		if moved, ok := plan.entries[task.Decision]; ok && isMainThread(moved.thread) && moved.topic == cur {
			return req.To
		}
		if row, ok := inv.entries[task.Decision]; ok && isMainThread(row.thread) && row.topic != "" && row.topic == cur {
			return ""
		}
	}
	if cur != "" {
		for _, id := range task.PastDecisions {
			if moved, ok := plan.entries[id]; ok && isMainThread(moved.thread) && moved.topic == cur {
				return req.To
			}
		}
	}
	return ""
}

// taskSetAsideLocked reports whether a task waits on a choice the human muted
// or dismissed. A card with no choices is dismissed by being seen, which leaves
// its task open.
func (sp *Super) taskSetAsideLocked(task *TaskFollowup) bool {
	if !task.Waiting {
		return false
	}
	if sp.st.isDeferred(task.Decision) {
		return true
	}
	if !sp.st.Dismissed[task.Decision] {
		return false
	}
	e := sp.heldEntryLocked(task.Decision)
	return e != nil && len(cleanOptions(e.Options)) > 0
}

func isMainThread(thread string) bool { return thread == mainThread || thread == "" }

func workerRunning(w *Worker) bool {
	if w.Ended {
		return false
	}
	if w.Background != nil || w.compacting {
		return true
	}
	switch w.Status {
	case "done", "gone", "failed":
		return false
	}
	return true
}

// workerDisplayStatus reflects active background waits as "waiting" without
// altering persisted Worker.Status state transitions.
func workerDisplayStatus(w *Worker) string {
	if w == nil {
		return ""
	}
	if !w.Ended && (w.Status == "done" || w.Status == "idle") && w.Background.working() {
		return "waiting"
	}
	return w.Status
}

// topicColor maps a topic name directly to one of the 1…topicColors slots so
// its color stays fixed regardless of which other topics are in memory.
func topicColor(name string) int {
	h := fnv.New32a()
	h.Write([]byte(name))
	return int(h.Sum32()%topicColors) + 1
}

// superTopic reads one topic's main-chat messages, oldest first, including
// those no longer in memory.
func (s *Server) superTopic(w http.ResponseWriter, r *http.Request) {
	sp := s.sup
	name := cleanTopic(r.URL.Query().Get("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name is required"})
		return
	}
	before := int64(math.MaxInt64)
	if cursor := r.URL.Query().Get("before"); cursor != "" {
		before = idNum(cursor)
		if before <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid topic cursor"})
			return
		}
	}
	// Memory is newer than the DB: its copy of an entry wins, removed or not.
	sp.mu.Lock()
	mem := map[string]*Entry{}
	for _, e := range sp.st.Entries {
		if isMainThread(e.Thread) {
			c := *e
			mem[e.ID] = &c
		}
	}
	workerTopics := map[string]string{}
	for wName, w := range sp.st.Workers {
		if w != nil && w.Topic != "" {
			workerTopics[wName] = w.Topic
		}
	}
	color := sp.topicColorForReadLocked(name)
	sp.mu.Unlock()
	byID := map[string]*Entry{}
	const batch = topicReadLimit + 1
	for cursor := before; ; {
		var entries []*Entry
		err := loadRows(sp.db, `SELECT data FROM entries WHERE data->>'topic' = ? AND (thread = ? OR thread = '')
			AND n < ? AND COALESCE(data->>'removed', 0) = 0 ORDER BY n DESC LIMIT ?`,
			func(e *Entry) { entries = append(entries, e) }, name, mainThread, cursor, batch)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "无法读取话题"})
			return
		}
		for _, e := range entries {
			if m := mem[e.ID]; m != nil {
				if m.Removed || m.Topic != name {
					continue
				}
				e = m
			}
			byID[e.ID] = e
		}
		if len(entries) < batch || len(byID) >= batch {
			break
		}
		// A complete DB batch can still be short after applying the in-memory
		// changes. Find another visible entry before advertising a last page.
		next := idNum(entries[len(entries)-1].ID)
		if next <= 0 || next >= cursor {
			break
		}
		cursor = next
	}
	for _, m := range mem {
		if m.Topic == name && !m.Removed && idNum(m.ID) < before {
			byID[m.ID] = m
		}
	}
	expandTopicQuoteChain(sp, name, byID, mem, workerTopics)
	entries := make([]*Entry, 0, len(byID))
	for _, e := range byID {
		if idNum(e.ID) < before {
			entries = append(entries, e)
		}
	}
	slices.SortStableFunc(entries, func(a, b *Entry) int { return cmp.Compare(idNum(a.ID), idNum(b.ID)) })
	resp := map[string]any{"name": name, "color": color}
	if len(entries) > topicReadLimit {
		entries = entries[len(entries)-topicReadLimit:]
		resp["before"] = entries[0].ID
	}
	resp["entries"] = entries
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// deliveryTopics: the topic of each event delivered to Duomu, so it can pass
// it on with --topic.
func (sp *Super) deliveryTopics(target string, list []*Trigger) map[string]string {
	if target != routerName {
		return nil
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	out := map[string]string{}
	for _, t := range list {
		if topic := sp.triggerTopicLocked(t); topic != "" {
			out[t.ID] = topic
		}
	}
	return out
}

// Goal files, in memory/: what the task panel's 目标 tab reads.
const (
	goalsFile     = "okr.md"
	goalsDoneFile = "okr-done.md"
	// maxGoalBytes bounds each goal file read, as memory saves are bounded.
	maxGoalBytes = 256 << 10
)

// goalFiles reads the goal files that exist, current goals first. Only
// regular files inside memory/ count; a link or a directory is skipped.
func (sp *Super) goalFiles() (files []*memFile, err error) {
	files = []*memFile{}
	root, err := os.OpenRoot(sp.memDir())
	if errors.Is(err, fs.ErrNotExist) {
		return files, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	for _, name := range []string{goalsFile, goalsDoneFile} {
		info, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		f, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(f, maxGoalBytes))
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
		files = append(files, &memFile{Name: name, Text: strings.ToValidUTF8(string(body), ""), Size: info.Size(), Mod: info.ModTime()})
	}
	return files, nil
}

// topicRenamesLocked returns the persisted old -> current topic rename map so
// goal links in memory/okr.md keep resolving after a topic is renamed or merged
// without rewriting the human's file.
func (sp *Super) topicRenamesLocked() map[string]string {
	if !sp.topicRenamesLoaded {
		loaded := map[string]string{}
		if sp.db != nil {
			rows, err := sp.db.Query(`SELECT old_name, new_name FROM topic_renames`)
			if err == nil {
				for rows.Next() {
					var oldName, newName string
					if rows.Scan(&oldName, &newName) == nil && oldName != "" && newName != "" && oldName != newName {
						loaded[oldName] = newName
					}
				}
				_ = rows.Close()
				sp.topicRenames = loaded
				sp.topicRenamesLoaded = true
			}
		} else {
			sp.topicRenames = loaded
			sp.topicRenamesLoaded = true
		}
	}
	if len(sp.topicRenames) == 0 {
		return nil
	}
	out := make(map[string]string, len(sp.topicRenames))
	for k, v := range sp.topicRenames {
		out[k] = v
	}
	return out
}
