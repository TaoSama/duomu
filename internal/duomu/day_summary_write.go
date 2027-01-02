package duomu

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed templates/day_summary.md
var daySummaryPrompt string

const (
	daySummaryTimeout   = 2 * time.Minute
	daySummaryMaxTokens = 4000 // room for models that think before they answer
)

// daySummaryCallBudget is the internal wall-clock budget for day-summary
// small-model calls (overridable in unit tests).
var daySummaryCallBudget = daySummaryTimeout

const (
	daySummaryInputRunes = 60000 // all the material of one call
	daySummaryItemRunes  = 140

	daySummaryMaxPoints     = 4
	daySummaryMaxDecisions  = 2 // of those, unless there is nothing else
	daySummaryOverviewRunes = 300
	daySummaryTitleRunes    = 40
	daySummaryPointRunes    = 160
)

var (
	errDaySummaryReply = errors.New("小模型返回的内容用不了")
	daySummaryNumber   = regexp.MustCompile(`\d+(?:[.:]\d+)*`)
	daySummarySource   = regexp.MustCompile(`^\[?[a-z]?(\d+)\]?$`)
	daySummarySentence = regexp.MustCompile(`[^。！？!?\n]+?(?:[。！？!?\n]+|\.(?:\s+|$)|$)`)
	daySummaryTitleRef = regexp.MustCompile(`[（(][^（）()]*\bl\d{3,}\b[^（）()]*[）)]`)
	// "规则见 notes/…" at the end of a task's heading is a note to Duomu.
	daySummaryTitleNote = regexp.MustCompile("[^\\s（）()，。；]*(?:(?:见|读)\\s*`?notes\\b|\\s*`?notes/).*$")
)

// daySummaryItem is one record of the day the model may use and cite.
type daySummaryItem struct {
	id    string
	kind  string // done | doing for a task; "" when only the text tells
	label string
	title string
	href  string
	text  string
	at    time.Time
}

func (i daySummaryItem) line() string {
	line := fmt.Sprintf("[%s] %s %s", i.id, i.at.Format("15:04"), i.label)
	if i.kind != "" {
		line += "《" + i.title + "》"
	}
	if i.text != "" {
		line += "：" + i.text
	}
	return line
}

func daySummaryNews(items []daySummaryItem, since time.Time) bool {
	return slices.ContainsFunc(items, func(i daySummaryItem) bool { return i.at.After(since) })
}

// daySummaryNewsAt reports whether anything happened after since and up to the
// fixed hour. That is in the past, so a no is remembered.
func (sp *Super) daySummaryNewsAt(ctx context.Context, day daySummaryDay, since, hour time.Time) (bool, error) {
	d := &sp.daySummary
	d.mu.Lock()
	skipped := d.skipped.Equal(hour)
	d.mu.Unlock()
	if skipped {
		return false, nil
	}
	items, err := sp.daySummaryItems(ctx, day)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(items, func(i daySummaryItem) bool { return i.at.After(since) && !i.at.After(hour) }) {
		return true, nil
	}
	d.mu.Lock()
	d.skipped = hour
	d.mu.Unlock()
	return false, nil
}

// daySummaryTaskTitle is the task's title without the internal notes some
// headings end with.
func daySummaryTaskTitle(path, body string) string {
	for line := range strings.Lines(body) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# ") {
			body = daySummaryTitleRef.ReplaceAllString(daySummaryTitleNote.ReplaceAllString(line, ""), "")
			break
		}
	}
	return completedTaskTitle(path, body)
}

// daySummaryDone is when each task or top-level Leader of the day finished.
func (sp *Super) daySummaryDone(day daySummaryDay) (done []time.Time) {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	for _, task := range sp.st.TaskFollowups {
		if task.Outcome != "abandoned" && day.includes(task.ClosedAt) {
			done = append(done, task.ClosedAt)
		}
	}
	for _, run := range sp.leaders.runs {
		if run.Parent == "" && run.State == "completed" && day.includes(run.FinishedAt) {
			done = append(done, run.FinishedAt)
		}
	}
	return done
}

// daySummaryItems collects the day: tasks first, then the main conversation in
// order. Of a task only its title and state go to the model's service, never
// what its file or report says; of a message its first words. A record with
// anything like a credential in it is left out whole.
func (sp *Super) daySummaryItems(ctx context.Context, day daySummaryDay) ([]daySummaryItem, error) {
	entries, err := sp.daySummaryEntries(ctx, day)
	if err != nil {
		return nil, err
	}
	var tasks []TaskFollowup
	var items []daySummaryItem
	sp.mu.Lock()
	for _, task := range sp.st.TaskFollowups {
		if !validTaskPath(task.Path) || task.Outcome == "abandoned" {
			continue
		}
		if day.includes(task.ClosedAt) || task.ClosedAt.IsZero() && day.includes(task.LastProgressAt) {
			tasks = append(tasks, *task)
		}
	}
	for _, run := range sp.leaders.runs {
		if run.Parent == "" && run.State == "completed" && day.includes(run.FinishedAt) {
			href := ""
			if entry := cmp.Or(run.Card, run.Decision); entry != "" {
				href = routerEntryHash(entry)
			}
			items = append(items, daySummaryItem{kind: "done", label: "已结案", title: run.Title, href: href, at: run.FinishedAt})
		}
	}
	sp.mu.Unlock()

	if len(tasks) > 0 {
		root := sp.wbAgendaTaskRoot()
		defer closeWBAgendaTaskRoot(root)
		for _, task := range tasks {
			path := taskArchivePath(task.Path)
			body, found := wbAgendaTaskFile(root, path)
			if !found || task.ClosedAt.IsZero() {
				path = task.Path
				body, _ = wbAgendaTaskFile(root, path)
			}
			item := daySummaryItem{kind: "done", label: "已结案", title: daySummaryTaskTitle(task.Path, body),
				href: wbTaskMemoryLink(path), at: task.ClosedAt}
			if task.ClosedAt.IsZero() {
				item.kind, item.label, item.at = "doing", "未结案", task.LastProgressAt
			}
			items = append(items, item)
		}
	}
	slices.SortFunc(items, func(a, b daySummaryItem) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return strings.Compare(a.href, b.href)
	})
	known, err := sp.daySummaryMailboxes(ctx, day)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		known = append(known, entry.Text)
	}
	mask := newDaySummaryMask(known)
	items = slices.DeleteFunc(items, func(i daySummaryItem) bool { return daySummarySecret(i.title) })
	for i := range items {
		items[i].title = clipSearchRunes(mask.hide(daySummaryPlain(items[i].title)), daySummaryItemRunes)
	}
	for _, entry := range entries {
		if daySummarySecret(entry.Text) {
			continue
		}
		label := "Duomu"
		if entry.Role == "user" {
			label = "用户"
		}
		text := strings.TrimSuffix(humanText(entry.Text), "📎")
		if text = mask.hide(daySummaryPlain(text)); text != "" {
			items = append(items, daySummaryItem{label: label, title: clipSearchRunes(text, daySummaryTitleRunes),
				href: routerEntryHash(entry.ID), text: clipSearchRunes(text, daySummaryItemRunes), at: entry.At})
		}
	}
	for i := range items {
		items[i].id = "c" + strconv.Itoa(i+1)
		if items[i].kind != "" {
			items[i].id = "t" + strconv.Itoa(i+1)
		}
	}
	return items, nil
}

// daySummaryEntries is what the human and Duomu said that day in the main
// conversation. Outside conversations, private questions and the cards the hub
// posts (they quote other chats) stay out.
func (sp *Super) daySummaryEntries(ctx context.Context, day daySummaryDay) ([]*Entry, error) {
	rows, err := sp.db.QueryContext(ctx, `SELECT data FROM entries WHERE at >= ? AND at <= ? AND thread IN ('', ?) ORDER BY n`,
		day.from.Unix(), day.to.Unix(), mainThread)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []*Entry
	index := map[string]int{}
	add := func(e *Entry) {
		if i, ok := index[e.ID]; ok {
			entries[i] = e
			return
		}
		index[e.ID] = len(entries)
		entries = append(entries, e)
	}
	for rows.Next() {
		var raw string
		var entry Entry
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return nil, fmt.Errorf("decode day summary entry: %w", err)
		}
		add(&entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sp.mu.Lock()
	for _, entry := range sp.st.Entries { // not all of it is in the database yet
		if isMainThread(entry.Thread) && day.includes(entry.At) {
			cp := *entry
			add(&cp)
		}
	}
	sp.mu.Unlock()
	return slices.DeleteFunc(entries, func(e *Entry) bool {
		card := e.Role == "collie" && (e.Tone != "" || e.Ref != "" || e.InboxReminder != nil)
		return card || e.Removed || e.SilentAck || e.Role != "user" && e.Role != "collie" || !day.includes(e.At)
	}), nil
}

// daySummaryInput is the material as the model reads it. Over the budget the
// oldest talk goes first; tasks stay.
func daySummaryInput(items []daySummaryItem, done int, day daySummaryDay, at time.Time) (string, map[string]daySummaryItem) {
	until := at.Format("15:04")
	if at.Equal(day.to) {
		until = "这一天结束"
	}
	head := fmt.Sprintf("日期：%s，记录到 %s\n已结案：%d 件\n", day.date, until, done)
	left := daySummaryInputRunes - len([]rune(head))
	given := map[string]daySummaryItem{}
	lines := make([]string, len(items))
	take := func(i int) bool {
		line := items[i].line()
		if left -= len([]rune(line)) + 1; left < 0 {
			return false
		}
		lines[i], given[items[i].id] = line, items[i]
		return true
	}
	for _, task := range []bool{true, false} {
		for i := len(items) - 1; i >= 0; i-- {
			if (items[i].kind != "") == task && !take(i) {
				break
			}
		}
	}
	lines = slices.DeleteFunc(lines, func(line string) bool { return line == "" })
	return head + strings.Join(lines, "\n"), given
}

func (sp *Super) composeDaySummary(ctx context.Context, job *daySummaryJob) (*daySummaryText, error) {
	at := sp.now()
	if at.After(job.day.to) {
		at = job.day.to
	}
	items, err := sp.daySummaryItems(ctx, job.day)
	if err != nil {
		return nil, err
	}
	input, given := daySummaryInput(items, len(sp.daySummaryDone(job.day)), job.day, at)
	language := "中文"
	if job.lang == "en" {
		language = "英文（English）"
	}
	system := strings.NewReplacer("{{DATE}}", job.row.Date, "{{MAX}}", strconv.Itoa(daySummaryMaxPoints), "{{LANG}}", language).Replace(daySummaryPrompt)
	totalTO := daySummaryCallBudget
	if totalTO <= 0 {
		totalTO = daySummaryTimeout
	}
	sm := sp.extHost().smallModel
	var summary *daySummaryText
	var perAttempt time.Duration
	hasConfigured := sm.hasConfiguredBackup(job.model.provider.ID, job.model.model)
	if sm.hasEligibleBackup(job.model.provider.ID, job.model.model) {
		perAttempt = max(totalTO/2, 20*time.Millisecond)
	}
	_, err = sm.callWithFallback(ctx, smallModelFallbackOpts{
		primaryProvider:      job.model.provider,
		primaryAPIKey:        job.model.key,
		primaryModel:         job.model.model,
		machine:              sm.defaultMachine(),
		caller:               "今日总结",
		sysPrompt:            strings.TrimSpace(system),
		userPrompt:           input,
		maxTokens:            daySummaryMaxTokens,
		perAttemptTimeout:    perAttempt,
		backupAttemptTimeout: perAttempt,
		totalBudget:          totalTO,
		validateReply: func(reply string) error {
			var verr error
			summary, verr = daySummaryFromReply(reply, input, given)
			return verr
		},
		alertOnAllFailed: hasConfigured,
	})
	if err != nil {
		return nil, err
	}
	summary.Lang, summary.At = job.lang, at
	return summary, nil
}

// daySummaryFromReply keeps only what the material backs: a point must cite a
// record it was given, and a number must appear in the record it cites.
func daySummaryFromReply(reply, input string, given map[string]daySummaryItem) (*daySummaryText, error) {
	var out struct {
		Overview string `json:"overview"`
		Points   []struct {
			Source string `json:"source"`
			Kind   string `json:"kind"`
			Title  string `json:"title"`
			Text   string `json:"text"`
		} `json:"points"`
	}
	if err := json.Unmarshal(extractJSONPayload(reply), &out); err != nil {
		return nil, fmt.Errorf("%w: %v", errDaySummaryReply, err)
	}
	summary := &daySummaryText{}
	known := daySummaryNumbers(input)
	for _, sentence := range daySummarySentence.FindAllString(daySummaryPlain(out.Overview), -1) {
		if known.back(sentence) {
			summary.Text += sentence
		}
	}
	if summary.Text = clipSearchRunes(summary.Text, daySummaryOverviewRunes); summary.Text == "" {
		return nil, fmt.Errorf("%w: no usable overview", errDaySummaryReply)
	}
	used := map[string]bool{}
	for _, p := range out.Points {
		item, ok := daySummaryCited(given, p.Source)
		if !ok || used[item.id] {
			continue
		}
		used[item.id] = true
		known := daySummaryNumbers(item.line())
		point := daySummaryPoint{Kind: p.Kind, Title: clipSearchRunes(daySummaryPlain(p.Title), daySummaryTitleRunes),
			Href: item.href, Text: clipSearchRunes(daySummaryPlain(p.Text), daySummaryPointRunes)}
		if item.kind != "" { // a task is called what it is called, and is closed or not
			point.Title = clipSearchRunes(item.title, daySummaryTitleRunes)
			if item.kind == "done" || point.Kind != "blocked" {
				point.Kind = item.kind
			}
		}
		if point.Title == "" || !known.back(point.Title) {
			point.Title = item.title
		}
		if !known.back(point.Text) {
			point.Text = ""
		}
		if point.Kind == "done" || point.Kind == "doing" || point.Kind == "blocked" {
			summary.Points = append(summary.Points, point)
		}
	}
	summary.Points = daySummaryPick(summary.Points, daySummaryMaxPoints)
	return summary, nil
}

// daySummaryCited finds the record a point cites. Models mix up the letter
// (t169 for c169), so the number decides, as long as it names one record.
func daySummaryCited(given map[string]daySummaryItem, source string) (daySummaryItem, bool) {
	m := daySummarySource.FindStringSubmatch(strings.ToLower(strings.TrimSpace(source)))
	if m == nil {
		return daySummaryItem{}, false
	}
	task, isTask := given["t"+m[1]]
	talk, isTalk := given["c"+m[1]]
	if isTask == isTalk { // neither, or no telling which
		return daySummaryItem{}, false
	}
	if isTask {
		return task, true
	}
	return talk, true
}

// daySummaryPick keeps the n most important points, in the order they are shown.
// Trouble comes first, but never so much of it that nothing finished is left.
func daySummaryPick(points []daySummaryPoint, n int) []daySummaryPoint {
	points = slices.Clone(points)
	sortBy := func(kinds ...string) {
		slices.SortStableFunc(points, func(a, b daySummaryPoint) int {
			return slices.Index(kinds, a.Kind) - slices.Index(kinds, b.Kind)
		})
	}
	sortBy("blocked", "done", "doing")
	if i := slices.IndexFunc(points, func(p daySummaryPoint) bool { return p.Kind == "done" }); i > 0 {
		first := points[i]
		points = slices.Insert(slices.Delete(points, i, i+1), 0, first)
	}
	points = points[:min(len(points), n)]
	sortBy("done", "doing", "blocked")
	return points
}

// withDecisions adds what waits on the human, the longest wait first. It
// leaves room for the day itself, and the overview counts what did not fit.
func (t daySummaryText) withDecisions(decisions []daySummaryPoint) *daySummaryText {
	room := daySummaryMaxDecisions
	if len(t.Points) == 0 {
		room = daySummaryMaxPoints
	}
	listed := decisions[:min(len(decisions), room)]
	t.Points = slices.Concat([]daySummaryPoint{}, daySummaryPick(t.Points, daySummaryMaxPoints-len(listed)), listed)
	if n := len(decisions); n > len(listed) {
		waiting := fmt.Sprintf("还有 %d 件等你定。", n)
		if t.Lang == "en" {
			waiting = fmt.Sprintf(" %d things are waiting for your decision.", n)
		}
		t.Text += waiting
	}
	return &t
}

// daySummaryDecisions is what still waits on the human, oldest first. It comes
// from the hub's own list, never from the model. The title is that list's
// summary as it is: the page shortens both with the same function.
func (sp *Super) daySummaryDecisions(day daySummaryDay) (points []daySummaryPoint) {
	sp.mu.Lock()
	pending := sp.pendingLocked(sp.now())
	sp.mu.Unlock()
	slices.SortStableFunc(pending, func(a, b PendingItem) int { return a.At.Compare(b.At) })
	for _, p := range pending {
		if p.At.Before(day.to) {
			points = append(points, daySummaryPoint{Kind: "decide", Title: p.Summary,
				Href: "#/d/" + url.PathEscape(p.ID)})
		}
	}
	return points
}

type daySummaryNumberSet map[string]bool

func daySummaryNumbers(text string) daySummaryNumberSet {
	set := daySummaryNumberSet{}
	for _, n := range daySummaryNumber.FindAllString(text, -1) {
		set[n] = true
		for _, part := range strings.FieldsFunc(n, func(r rune) bool { return r == '.' || r == ':' }) {
			set[part] = true
		}
	}
	return set
}

// back reports whether every number in text is in the set.
func (s daySummaryNumberSet) back(text string) bool {
	return !slices.ContainsFunc(daySummaryNumber.FindAllString(text, -1), func(n string) bool { return !s[n] })
}
