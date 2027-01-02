package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// kbGroupModel answers a check with reason(title, text); ok=false leaves the
// entry out of the answer.
func kbGroupModel(calls *[]kbModelRequest, reason func(kbGroupCheckItem) (string, bool)) kbTestCompletion {
	var mu sync.Mutex // the votes of a batch are asked for together
	return func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		*calls = append(*calls, req)
		var items []kbGroupCheckItem
		if err := json.Unmarshal([]byte(req.User), &items); err != nil {
			return nil, err
		}
		out := []map[string]string{}
		for _, item := range items {
			if text, ok := reason(item); ok {
				out = append(out, map[string]string{"id": item.ID, "reason": text})
			}
		}
		return json.Marshal(map[string]any{"items": out})
	}
}

func (r kbGroupRig) check() error {
	r.Helper()
	cfg, err := r.sp.kbGroupSettings()
	if err != nil {
		r.Fatal(err)
	}
	r.sp.kb.group.setBlock(cfg.Block, cfg.revision)
	return r.sp.kb.checkGroupEntries(r.Context())
}

func newKBGroupCheckRig(t *testing.T) kbGroupRig {
	r := newKBGroupRig(t)
	// The test runs the rounds itself.
	r.sp.kb.stop()
	r.sp.kb.mu.Lock()
	r.sp.kb.status = kbStatusOn
	r.sp.kb.mu.Unlock()
	t.Cleanup(func() {
		r.sp.kb.mu.Lock()
		defer r.sp.kb.mu.Unlock()
		r.sp.kb.status = kbStatusOff
	})
	return r
}

func TestKBGroupChecksGateTheSearch(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
	r.project("nick", "压测二", [2]string{kbGroupChatID("open"), "压测的代号活动延期"})
	r.project("private", "压测三", [2]string{kbGroupChatID("dm"), "压测私聊里说的"})
	r.project("listed", "压测四", [2]string{kbGroupChatID("open"), "压测要等 X计划"})
	var calls []kbModelRequest
	r.sp.kb.executor = kbGroupModel(&calls, func(item kbGroupCheckItem) (string, bool) {
		if strings.Contains(item.Text, "代号活动") {
			return "blocked", true
		}
		return "", true
	})
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	if len(calls) != kbGroupCheckVotes || !strings.Contains(calls[0].System, "X 计划") {
		t.Fatalf("calls = %+v", calls)
	}
	for _, secret := range []string{"私聊里说的", "X计划"} {
		if strings.Contains(calls[0].User, secret) {
			t.Errorf("the rules withhold %q, the model need not see it", secret)
		}
	}
	if got := r.search("压测"); !strings.Contains(got, "压测通过") || strings.Contains(got, "代号活动") {
		t.Errorf("search = %s", got)
	}

	if _, raw := r.lastLog(); !strings.Contains(raw, kbGroupModelRefused+"：名单里的事") {
		t.Errorf("log = %s", raw)
	}

	// Nothing changed: no further calls.
	if err := r.check(); err != nil || len(calls) != kbGroupCheckVotes {
		t.Errorf("second round: %v, %d calls", err, len(calls))
	}

	// Another list voids every mark until the model has seen it.
	r.exec(`UPDATE kv SET v=? WHERE k=?`, `{"enabled":true,"version":2,"block":[{"text":"X 计划","mention":true},{"text":"周年庆","mention":true}]}`, kbGroupSettingsKey)
	if got := r.search("压测"); strings.Contains(got, "压测通过") {
		t.Errorf("an old mark still counts: %s", got)
	}
	if err := r.check(); err != nil || len(calls) != 2*kbGroupCheckVotes || !strings.Contains(calls[kbGroupCheckVotes].System, "周年庆") {
		t.Fatalf("after the change: %v, %d calls", err, len(calls))
	}
	if got := r.search("压测"); !strings.Contains(got, "压测通过") {
		t.Errorf("search = %s", got)
	}

	// Marks of entries that are gone go too.
	r.exec(`DELETE FROM kb_project_log WHERE project_id='nick'`)
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	marks, err := kbGroupMarks(t.Context(), r.sp.db)
	if err != nil || len(marks) != 1 {
		t.Errorf("marks = %v, %v", marks, err)
	}
}

func TestKBGroupChecksRetryInSmallerBatches(t *testing.T) {
	r := newKBGroupCheckRig(t)
	now := time.Now()
	r.sp.kb.clock = func() time.Time { return now }
	const entries = kbGroupCheckBatch + 5
	var lines [][2]string
	for i := range entries {
		lines = append(lines, [2]string{kbGroupChatID("open"), fmt.Sprintf("压测第%d轮", i)})
	}
	r.project("clean", "压测", lines...)

	bad := "压测第3轮"
	var sizes []int
	var mu sync.Mutex
	r.sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		var items []kbGroupCheckItem
		if err := json.Unmarshal([]byte(req.User), &items); err != nil {
			return nil, err
		}
		sizes = append(sizes, len(items))
		out := []map[string]string{}
		for _, item := range items {
			if item.Text == bad {
				return nil, errors.New("refused")
			}
			out = append(out, map[string]string{"id": item.ID, "reason": ""})
		}
		return json.Marshal(map[string]any{"items": out})
	})
	for range 60 {
		_ = r.check() // the bad entry fails its batch
		now = now.Add(kbGroupCheckMaxWait)
	}
	marks, err := kbGroupMarks(t.Context(), r.sp.db)
	if err != nil || len(marks) != entries-1 {
		t.Fatalf("marks = %d of %d, %v; batches %v", len(marks), entries-1, err, sizes)
	}
	if got := *r.sp.kb.group.block.Load().pending.Load(); got != 1 {
		t.Errorf("pending = %d, want the one without an answer", got)
	}
}

func TestKBGroupChecksFailClosed(t *testing.T) {
	for name, answer := range map[string]string{
		"left out":       `{"items":[]}`,
		"no reason":      `{"items":[{"id":"1"}]}`,
		"another id":     `{"items":[{"id":"7","reason":""}]}`,
		"two answers":    `{"items":[{"id":"1","reason":""},{"id":"1","reason":"名单"}]}`,
		"two, other way": `{"items":[{"id":"1","reason":"名单"},{"id":"1","reason":""}]}`,
		"other words":    `{"items":[{"id":"1","reason":"可以"}]}`,
		"other shape":    `["1"]`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupCheckRig(t)
			r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
			r.sp.kb.executor = kbTestCompletion(func(context.Context, kbModelRequest) (json.RawMessage, error) {
				return json.RawMessage(answer), nil
			})
			if err := r.check(); (err != nil) != (name == "other shape") {
				t.Fatal(err)
			}
			if got := r.search("压测"); strings.Contains(got, "通过") {
				t.Errorf("search = %s", got)
			}
		})
	}
}

// One refusal among the votes decides, and a vote that is missing allows nothing.
func TestKBGroupChecksAskSeveralTimes(t *testing.T) {
	for name, answer := range map[string]string{
		"refused once":    `{"items":[{"id":"1","reason":"judgment"}]}`,
		"left out once":   `{"items":[]}`,
		"unreadable once": `[`,
		"allowed always":  `{"items":[{"id":"1","reason":""}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupCheckRig(t)
			r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
			var asked atomic.Int64
			r.sp.kb.executor = kbTestCompletion(func(context.Context, kbModelRequest) (json.RawMessage, error) {
				if asked.Add(1) == kbGroupCheckVotes {
					return json.RawMessage(answer), nil
				}
				return json.RawMessage(`{"items":[{"id":"1","reason":""}]}`), nil
			})
			if err := r.check(); (err != nil) != (name == "unreadable once") {
				t.Fatal(err)
			}
			if got := r.search("压测"); strings.Contains(got, "通过") != (name == "allowed always") {
				t.Errorf("search = %s", got)
			}
			if asked.Load() != kbGroupCheckVotes {
				t.Errorf("asked %d times", asked.Load())
			}
		})
	}
}

// The votes don't crowd out other use of the model, and a model that fails is
// not asked again and again.
func TestKBGroupChecksGoEasyOnTheModel(t *testing.T) {
	r := newKBGroupCheckRig(t)
	lines := [][2]string{}
	for i := range 3 * kbGroupCheckBatch {
		lines = append(lines, [2]string{kbGroupChatID("open"), fmt.Sprintf("压测第%d轮", i)})
	}
	r.project("clean", "压测", lines...)
	var running, most, asked atomic.Int64
	fail := atomic.Bool{}
	r.sp.kb.executor = kbTestCompletion(func(_ context.Context, req kbModelRequest) (json.RawMessage, error) {
		asked.Add(1)
		now := running.Add(1)
		defer running.Add(-1)
		for old := most.Load(); now > old && !most.CompareAndSwap(old, now); old = most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		if fail.Load() {
			return nil, errors.New("too many requests")
		}
		var items []kbGroupCheckItem
		if err := json.Unmarshal([]byte(req.User), &items); err != nil {
			return nil, err
		}
		out := []map[string]string{}
		for _, item := range items {
			out = append(out, map[string]string{"id": item.ID, "reason": ""})
		}
		return json.Marshal(map[string]any{"items": out})
	})
	fail.Store(true)
	if err := r.check(); err == nil || asked.Load() > kbGroupCheckParallel {
		t.Errorf("a failing model was asked %d times: %v", asked.Load(), err)
	}
	fail.Store(false)
	r.sp.kb.clock = func() time.Time { return time.Now().Add(kbGroupCheckMaxWait) }
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	if most.Load() > kbGroupCheckParallel {
		t.Errorf("%d calls at a time", most.Load())
	}
	if left := *r.sp.kb.group.block.Load().pending.Load(); left != 0 {
		t.Errorf("%d left", left)
	}
}

// What a person said and the model put in quotation marks is still what they said.
func TestKBGroupWithholdsQuotedWords(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测时同事甲说“这事我先说两句”"}, [2]string{kbGroupChatID("open"), "压测覆盖“登录”场景"})
	r.mark("")
	if got := r.results("压测"); len(got) != 1 || got["压测覆盖“登录”场景"].Text == "" {
		t.Errorf("given %v", got)
	}
}

// Whether the name of a project may be given can change without the entry
// changing, so the marks don't depend on it.
func TestKBGroupMarksOutliveTheTitle(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("p", "海豚", [2]string{kbGroupChatID("open"), "压测通过"})
	var calls []kbModelRequest
	r.sp.kb.executor = kbGroupModel(&calls, func(kbGroupCheckItem) (string, bool) { return "", true })
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	if got := r.results("压测"); got["压测通过"].Title != "海豚" {
		t.Errorf("given %v", got)
	}
	r.link("p", kbGroupChatID("dm"), "derived_from")
	if got := r.results("压测"); len(got) != 1 || got["压测通过"].Title != "" {
		t.Errorf("after a direct chat went into the project: %v", got)
	}
}

// Every category the model may answer with has a name in the owner's log.
func TestKBGroupCategoriesMatchThePrompt(t *testing.T) {
	system, err := RenderKBGroupCheckSystem([]string{"X 计划"})
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(system, "or if you are unsure.")
	listed := 0
	for line := range strings.Lines(list) {
		if name, _, ok := strings.Cut(strings.TrimPrefix(line, "- "), ": "); ok && strings.HasPrefix(line, "- ") {
			listed++
			if kbGroupCategories[name] == "" {
				t.Errorf("%q has no name", name)
			}
		}
	}
	if listed != len(kbGroupCategories) {
		t.Errorf("the prompt lists %d categories, the log knows %d", listed, len(kbGroupCategories))
	}
}

// A model that answers but leaves entries out costs a limited number of calls:
// each entry is asked for in three batches at most, and then stays withheld.
func TestKBGroupChecksGiveUpOnMissingAnswers(t *testing.T) {
	r := newKBGroupCheckRig(t)
	start := time.Now()
	now := start
	r.sp.kb.clock = func() time.Time { return now }
	var lines [][2]string
	for i := range 300 {
		lines = append(lines, [2]string{kbGroupChatID("open"), fmt.Sprintf("压测第%d轮", i)})
	}
	r.project("clean", "压测", lines...)
	var calls []kbModelRequest
	answers := false
	r.sp.kb.executor = kbGroupModel(&calls, func(kbGroupCheckItem) (string, bool) { return "", answers })
	var logged strings.Builder
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)
	for now.Sub(start) < 3*24*time.Hour {
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if now.Sub(start) < 2*time.Hour {
			now = now.Add(kbGroupCheckEvery)
		} else {
			now = now.Add(kbGroupCheckMaxWait)
		}
	}
	// Batches of 40, 20 and 10.
	if want := (8 + 15 + 30) * kbGroupCheckVotes; len(calls) != want {
		t.Errorf("%d calls in three days, want %d", len(calls), want)
	}
	if got := strings.Count(logged.String(), "the model left out 300 of 300"); got != kbGroupCheckMisses {
		t.Errorf("logged %d times:\n%s", got, logged.String())
	}
	if left := *r.sp.kb.group.block.Load().pending.Load(); left != 0 {
		t.Errorf("%d left", left)
	}
	if got := r.search("压测"); strings.Contains(got, "第3轮") {
		t.Errorf("search = %s", got)
	}
	if _, raw := r.lastLog(); !strings.Contains(raw, kbGroupNoAnswer) {
		t.Errorf("log = %s", raw)
	}

	// A changed text or list is a new question.
	answers, calls = true, nil
	r.exec(`UPDATE kb_project_log SET entry_text='压测改过了' WHERE entry_text='压测第3轮'`)
	if err := r.check(); err != nil || len(calls) != kbGroupCheckVotes {
		t.Fatalf("%v, %d calls", err, len(calls))
	}
	if got := r.search("压测"); !strings.Contains(got, "压测改过了") {
		t.Errorf("search = %s", got)
	}
	r.list(`,{"text":"新词语","mention":true}`)
	if err := r.check(); err != nil || len(calls) != (1+8)*kbGroupCheckVotes {
		t.Errorf("%v, %d calls after a new list", err, len(calls))
	}
}

func TestKBGroupCountsTrackAllowedBlockedPending(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
	r.project("refused", "压测二", [2]string{kbGroupChatID("open"), "压测含评价"})
	r.project("private", "压测三", [2]string{kbGroupChatID("dm"), "私聊不给"})
	var calls []kbModelRequest
	r.sp.kb.executor = kbGroupModel(&calls, func(item kbGroupCheckItem) (string, bool) {
		if strings.Contains(item.Text, "含评价") {
			return "judgment", true
		}
		return "", true
	})
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	list := r.sp.kb.group.block.Load()
	if a, b, p := list.allowed.Load(), list.blocked.Load(), list.pending.Load(); a == nil || b == nil || p == nil || *a != 1 || *b != 2 || *p != 0 {
		t.Fatalf("counts = allowed:%v blocked:%v pending:%v, want 1/2/0", a, b, p)
	}
	call := kbGroupOwnerCall(r)
	code, view := call(http.MethodGet, nil)
	if code != http.StatusOK || view["allowed"] != float64(1) || view["blocked"] != float64(2) || view["pending"] != float64(0) {
		t.Errorf("GET settings view = %d %v", code, view)
	}
}

func TestKBGroupByNameAdditionMatchesInspectWithoutRemarking(t *testing.T) {
	r := newKBGroupCheckRig(t)
	r.project("clean", "示例允许项目", [2]string{kbGroupChatID("open"), "常规进展"})
	var calls []kbModelRequest
	r.sp.kb.executor = kbGroupModel(&calls, func(kbGroupCheckItem) (string, bool) { return "", true })
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	if len(calls) != kbGroupCheckVotes {
		t.Fatalf("initial model calls = %d, want %d", len(calls), kbGroupCheckVotes)
	}

	// Add the entry's exact title as a by-name rule (no mention word changed).
	r.list(`,{"text":"示例允许项目"}`)
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	if len(calls) != kbGroupCheckVotes {
		t.Fatalf("by-name rule triggered extra model calls: %d, want %d", len(calls), kbGroupCheckVotes)
	}
	call := kbGroupOwnerCall(r)
	code, view := call(http.MethodGet, nil)
	if code != http.StatusOK || view["allowed"] != float64(0) || view["blocked"] != float64(1) || view["pending"] != float64(0) {
		t.Fatalf("GET settings after by-name block = %d %v, want 0/1/0", code, view)
	}
	ic, body := r.get("/api/super/kb/group/inspect", r.sp.s.token)
	if ic != http.StatusOK {
		t.Fatalf("inspect = %d %s", ic, body)
	}
	var rep kbGroupInspectReply
	if err := json.Unmarshal([]byte(body), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Allowed != 0 || rep.Blocked != 1 || rep.Pending != 0 {
		t.Fatalf("inspect counts = %+v, want 0/1/0", rep)
	}
}

func TestKBGroupUnreadableSourceRetriesAndRecovers(t *testing.T) {
	assertCounts := func(t *testing.T, r kbGroupRig, wantA, wantB, wantP int) {
		t.Helper()
		call := kbGroupOwnerCall(r)
		code, view := call(http.MethodGet, nil)
		if code != http.StatusOK || view["allowed"] != float64(wantA) || view["blocked"] != float64(wantB) || view["pending"] != float64(wantP) {
			t.Fatalf("GET settings counts = %d %v, want %d/%d/%d", code, view, wantA, wantB, wantP)
		}
		ic, body := r.get("/api/super/kb/group/inspect", r.sp.s.token)
		if ic != http.StatusOK {
			t.Fatalf("inspect = %d %s", ic, body)
		}
		var rep kbGroupInspectReply
		if err := json.Unmarshal([]byte(body), &rep); err != nil {
			t.Fatal(err)
		}
		if rep.Allowed != wantA || rep.Blocked != wantB || rep.Pending != wantP {
			t.Fatalf("inspect counts = %+v, want %d/%d/%d", rep, wantA, wantB, wantP)
		}
	}

	t.Run("without existing mark", func(t *testing.T) {
		r := newKBGroupCheckRig(t)
		openID := kbGroupChatID("open")
		r.project("clean", "示例未判项目", [2]string{openID, "常规进展"})
		var origPath string
		if err := r.sp.db.QueryRow(`SELECT path FROM kb_objects WHERE object_id=?`, openID).Scan(&origPath); err != nil {
			t.Fatal(err)
		}
		var calls []kbModelRequest
		r.sp.kb.executor = kbGroupModel(&calls, func(kbGroupCheckItem) (string, bool) { return "", true })

		// Source temporarily unreadable before first judgment: no model call, stays pending=1 (never 0).
		r.exec(`UPDATE kb_objects SET path='missing/archive.md' WHERE object_id=?`, openID)
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 0 {
			t.Fatalf("unreadable source triggered %d model calls, want 0", len(calls))
		}
		assertCounts(t, r, 0, 0, 1)

		// Source becomes readable again: next round asks the model and converges to 1/0/0.
		r.exec(`UPDATE kb_objects SET path=? WHERE object_id=?`, origPath, openID)
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if len(calls) != kbGroupCheckVotes {
			t.Fatalf("after restore model calls = %d, want %d", len(calls), kbGroupCheckVotes)
		}
		assertCounts(t, r, 1, 0, 0)

		// Subsequent round stays 1/0/0 with no extra calls.
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if len(calls) != kbGroupCheckVotes {
			t.Fatalf("steady state model calls = %d, want %d", len(calls), kbGroupCheckVotes)
		}
		assertCounts(t, r, 1, 0, 0)
	})

	t.Run("with existing mark", func(t *testing.T) {
		r := newKBGroupCheckRig(t)
		openID := kbGroupChatID("open")
		r.project("clean", "示例已判项目", [2]string{openID, "常规进展"})
		var origPath string
		if err := r.sp.db.QueryRow(`SELECT path FROM kb_objects WHERE object_id=?`, openID).Scan(&origPath); err != nil {
			t.Fatal(err)
		}
		var calls []kbModelRequest
		r.sp.kb.executor = kbGroupModel(&calls, func(kbGroupCheckItem) (string, bool) { return "", true })

		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if len(calls) != kbGroupCheckVotes {
			t.Fatalf("initial calls = %d, want %d", len(calls), kbGroupCheckVotes)
		}
		assertCounts(t, r, 1, 0, 0)

		// Temporarily unreadable source with existing mark: withheld (0/1/0), NOT cached as quoted.
		r.exec(`UPDATE kb_objects SET path='missing/archive.md' WHERE object_id=?`, openID)
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if len(calls) != kbGroupCheckVotes {
			t.Fatalf("unreadable with mark calls = %d, want %d", len(calls), kbGroupCheckVotes)
		}
		assertCounts(t, r, 0, 1, 0)

		// Restored source recovers back to 1/0/0 on the next round without extra model calls.
		r.exec(`UPDATE kb_objects SET path=? WHERE object_id=?`, origPath, openID)
		if err := r.check(); err != nil {
			t.Fatal(err)
		}
		if len(calls) != kbGroupCheckVotes {
			t.Fatalf("restored with mark calls = %d, want %d", len(calls), kbGroupCheckVotes)
		}
		assertCounts(t, r, 1, 0, 0)
	})
}
