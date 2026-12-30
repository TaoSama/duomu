package duomu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestTopicColorActiveCollisionAvoidanceZeroCollisions(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// 12 concurrent active topics (several collide under naive mod-6 FNV-1a).
	names := []string{
		"订单分页修复",
		"目标配置梳理",
		"通知渠道排查",
		"移动客户端说明",
		"配额边界校验",
		"前端胶囊视觉升级",
		"话题颜色落库",
		"性能压测基线",
		"后台保活通知",
		"发布流水线",
		"记忆梦境整理",
		"多机隧道心跳",
	}
	if len(names) != topicColors {
		t.Fatalf("fixture len=%d want %d", len(names), topicColors)
	}

	sp.mu.Lock()
	sp.st.Entries = nil
	sp.st.Workers = map[string]*Worker{}
	for i, name := range names {
		at := base.Add(time.Duration(i) * time.Minute)
		sp.st.Workers[fmt.Sprintf("w-%02d", i)] = &Worker{
			Name:      fmt.Sprintf("w-%02d", i),
			Status:    "working",
			CreatedAt: at,
			Topic:     name,
		}
		sp.appendEntryLocked(&Entry{
			ID:     sp.st.nextID("e"),
			Role:   "collie",
			Thread: mainThread,
			Text:   "处理 " + name,
			At:     at,
			Topic:  name,
		})
	}
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	if len(views) != topicColors {
		t.Fatalf("got %d views, want %d", len(views), topicColors)
	}
	seen := map[int]string{}
	for _, v := range views {
		if !validTopicColor(v.Color) {
			t.Fatalf("topic %q invalid color %d", v.Name, v.Color)
		}
		if prev, dup := seen[v.Color]; dup {
			t.Fatalf("active topics %q and %q collided on color %d (views=%+v)", prev, v.Name, v.Color, views)
		}
		seen[v.Color] = v.Name
	}
}

func TestTopicColorPersistsNoDriftAcrossMutationsAndRestart(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)

	initial := []string{"话题甲", "话题乙", "话题丙", "话题丁", "话题戊", "话题己"}
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.st.Workers = map[string]*Worker{}
	for i, name := range initial {
		at := base.Add(time.Duration(i) * time.Minute)
		sp.st.Workers[fmt.Sprintf("w-%d", i)] = &Worker{
			Name: fmt.Sprintf("w-%d", i), Status: "working", CreatedAt: at, Topic: name,
		}
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: name, At: at, Topic: name,
		})
	}
	before := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	sp.flush()

	want := map[string]int{}
	for _, v := range before {
		want[v.Name] = v.Color
	}

	// End two topics, add 4 new active topics, evict oldest entries from memory.
	sp.mu.Lock()
	sp.st.Workers["w-0"].Status = "done"
	sp.st.Workers["w-0"].Ended = true
	sp.st.Workers["w-1"].Status = "done"
	sp.st.Workers["w-1"].Ended = true
	for i, name := range []string{"新话题A", "新话题B", "新话题C", "新话题D"} {
		at := base.Add(time.Duration(20+i) * time.Minute)
		sp.st.Workers[fmt.Sprintf("wn-%d", i)] = &Worker{
			Name: fmt.Sprintf("wn-%d", i), Status: "working", CreatedAt: at, Topic: name,
		}
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: name, At: at, Topic: name,
		})
	}
	sp.st.Entries = sp.st.Entries[2:] // evict 话题甲 and 话题乙 from memory
	afterMut := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	sp.flush()

	// All remaining initial topics must keep their exact original colors.
	for _, v := range afterMut {
		if orig, ok := want[v.Name]; ok && v.Color != orig {
			t.Fatalf("topic %q color drifted after mutations: got %d want %d", v.Name, v.Color, orig)
		}
		want[v.Name] = v.Color
	}
	// All currently active topics (4 remaining + 4 new = 8) must have 0 collisions.
	activeSeen := map[int]string{}
	for _, v := range afterMut {
		if v.State == topicDone {
			continue
		}
		if prev, dup := activeSeen[v.Color]; dup {
			t.Fatalf("active topics %q and %q collided on color %d after churn", prev, v.Name, v.Color)
		}
		activeSeen[v.Color] = v.Name
	}

	// Simulate full hub restart from herd.db.
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()

	restarted.mu.Lock()
	afterRestart := restarted.topicViewsLocked(nil)
	for name, orig := range want {
		if got := restarted.topicColorForReadLocked(name); got != orig {
			restarted.mu.Unlock()
			t.Fatalf("after restart topicColorForReadLocked(%q)=%d want %d", name, got, orig)
		}
	}
	restarted.mu.Unlock()

	for _, v := range afterRestart {
		if orig, ok := want[v.Name]; ok && v.Color != orig {
			t.Fatalf("after restart topic %q color=%d want %d", v.Name, v.Color, orig)
		}
	}

	// API checks: GET /api/super/topic returns persisted color and does not pollute DB on unknown topic;
	// GET /api/super/earlier returns topic_colors for persisted historical entries.
	call := topicsAPI(t, restarted)
	res := call("GET", "/api/super/topic?name=话题甲", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("superTopic: %d %s", res.Code, res.Body)
	}
	var topicResp struct {
		Name    string  `json:"name"`
		Color   int     `json:"color"`
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &topicResp); err != nil {
		t.Fatal(err)
	}
	if topicResp.Color != want["话题甲"] {
		t.Fatalf("superTopic color=%d want %d", topicResp.Color, want["话题甲"])
	}

	// Reading a non-existent topic must not insert a row into topic_colors.
	res = call("GET", "/api/super/topic?name=不存在的随机话题", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("unknown superTopic: %d %s", res.Code, res.Body)
	}
	var count int
	if err := restarted.db.QueryRow(`SELECT COUNT(*) FROM topic_colors WHERE topic = ?`, "不存在的随机话题").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("read-only superTopic polluted topic_colors table (count=%d)", count)
	}

	// /api/super/earlier returns persisted topic_colors for older entries.
	res = call("GET", "/api/super/earlier?before=e99999", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("superEarlier: %d %s", res.Code, res.Body)
	}
	var earlierResp struct {
		Entries     []Entry        `json:"entries"`
		TopicColors map[string]int `json:"topic_colors"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &earlierResp); err != nil {
		t.Fatal(err)
	}
	if earlierResp.TopicColors["话题甲"] != want["话题甲"] {
		t.Fatalf("superEarlier topic_colors[话题甲]=%d want %d (all=%+v)", earlierResp.TopicColors["话题甲"], want["话题甲"], earlierResp.TopicColors)
	}
}

func TestTopicColorGracefulWrapAroundBeyondPalette(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)

	const total = topicColors + 6 // 18 concurrent active topics
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.st.Workers = map[string]*Worker{}
	for i := range total {
		name := fmt.Sprintf("活跃话题-%02d", i+1)
		at := base.Add(time.Duration(i) * time.Minute)
		sp.st.Workers[fmt.Sprintf("w-%02d", i)] = &Worker{
			Name: fmt.Sprintf("w-%02d", i), Status: "working", CreatedAt: at, Topic: name,
		}
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: name, At: at, Topic: name,
		})
	}
	views := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	if len(views) != total {
		t.Fatalf("got %d views, want %d", len(views), total)
	}
	counts := map[int]int{}
	for _, v := range views {
		if !validTopicColor(v.Color) {
			t.Fatalf("topic %q invalid color %d", v.Name, v.Color)
		}
		counts[v.Color]++
	}
	// All 12 palette slots must be used at least once, and none more than twice for 18 topics.
	if len(counts) != topicColors {
		t.Fatalf("expected all %d slots used, got %d (%+v)", topicColors, len(counts), counts)
	}
	for c, n := range counts {
		if n < 1 || n > 2 {
			t.Fatalf("unbalanced wrap-around: color %d used %d times (counts=%+v)", c, n, counts)
		}
	}
	// No two adjacent active topics in display order should share the same color.
	for i := 1; i < len(views); i++ {
		if views[i].Color == views[i-1].Color {
			t.Fatalf("adjacent active topics %q and %q share color %d", views[i-1].Name, views[i].Name, views[i].Color)
		}
	}
}

func TestTopicColorRetriesPersistAfterTransientDBError(t *testing.T) {
	sp := topicsTestSuper(t)
	sp.mu.Lock()
	origDB := sp.db
	badDB, err := openDB(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		sp.mu.Unlock()
		t.Fatal(err)
	}
	badDB.Close()
	sp.db = badDB
	assigned := sp.ensureTopicColorLocked("断库恢复话题", true)
	pending := sp.topicColorsPending["断库恢复话题"]
	sp.db = origDB
	sp.mu.Unlock()

	if !validTopicColor(assigned) || pending != assigned {
		t.Fatalf("expected pending retry for color %d, got pending=%d", assigned, pending)
	}

	sp.flush()

	sp.mu.Lock()
	remaining := len(sp.topicColorsPending)
	sp.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected pending topic colors flushed, remaining=%d", remaining)
	}

	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	got := restarted.topicColors["断库恢复话题"]
	restarted.mu.Unlock()
	if got != assigned {
		t.Fatalf("after recovery restart color=%d want %d", got, assigned)
	}
}

func TestTopicColorReopenAfterSlotReuseResolvesActiveCollision(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)

	// 1. Fill all 12 slots with 12 active topics.
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.st.Workers = map[string]*Worker{}
	for i := 1; i <= topicColors; i++ {
		name := fmt.Sprintf("topic-%02d", i)
		at := base.Add(time.Duration(i) * time.Minute)
		sp.st.Workers[fmt.Sprintf("w-%02d", i)] = &Worker{
			Name: fmt.Sprintf("w-%02d", i), Status: "working", CreatedAt: at, Topic: name,
		}
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: name, At: at, Topic: name,
		})
	}
	initialViews := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	topic01Orig := 0
	for _, v := range initialViews {
		if v.Name == "topic-01" {
			topic01Orig = v.Color
		}
	}
	if !validTopicColor(topic01Orig) {
		t.Fatalf("missing initial color for topic-01: %+v", initialViews)
	}

	// 2. End topic-01, start new-topic so new-topic reuses topic-01's slot.
	sp.mu.Lock()
	sp.st.Workers["w-01"].Status = "done"
	sp.st.Workers["w-01"].Ended = true
	newAt := base.Add(20 * time.Minute)
	sp.st.Workers["w-new"] = &Worker{
		Name: "w-new", Status: "working", CreatedAt: newAt, Topic: "new-topic",
	}
	sp.appendEntryLocked(&Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "new-topic", At: newAt, Topic: "new-topic",
	})
	afterReuse := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	newTopicColor := 0
	for _, v := range afterReuse {
		if v.Name == "new-topic" {
			newTopicColor = v.Color
		}
	}
	if newTopicColor != topic01Orig {
		t.Fatalf("expected new-topic to reuse sole free slot %d, got %d", topic01Orig, newTopicColor)
	}

	// 3. End topic-02..12, then reopen topic-01 so only new-topic and topic-01 are active.
	sp.mu.Lock()
	for i := 2; i <= topicColors; i++ {
		w := sp.st.Workers[fmt.Sprintf("w-%02d", i)]
		w.Status = "done"
		w.Ended = true
	}
	reopenAt := base.Add(30 * time.Minute)
	sp.st.Workers["w-01-reopen"] = &Worker{
		Name: "w-01-reopen", Status: "working", CreatedAt: reopenAt, Topic: "topic-01",
	}
	sp.appendEntryLocked(&Entry{
		ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: "reopen topic-01", At: reopenAt, Topic: "topic-01",
	})
	reopenedViews := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	sp.flush()

	activeColors := map[string]int{}
	for _, v := range reopenedViews {
		if v.State != topicDone {
			activeColors[v.Name] = v.Color
		}
	}
	if len(activeColors) != 2 {
		t.Fatalf("expected 2 active topics, got %+v", activeColors)
	}
	if activeColors["new-topic"] != newTopicColor {
		t.Fatalf("established active new-topic drifted from %d to %d", newTopicColor, activeColors["new-topic"])
	}
	if activeColors["topic-01"] == activeColors["new-topic"] {
		t.Fatalf("reopened topic-01 collided with active new-topic on slot %d", activeColors["new-topic"])
	}
	topic01Reassigned := activeColors["topic-01"]

	// 4. Reassigned color persists across hub restart and never drifts back.
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	afterRestart := restarted.topicViewsLocked(nil)
	restarted.mu.Unlock()
	for _, v := range afterRestart {
		if v.Name == "new-topic" && v.Color != newTopicColor {
			t.Fatalf("after restart new-topic=%d want %d", v.Color, newTopicColor)
		}
		if v.Name == "topic-01" && v.Color != topic01Reassigned {
			t.Fatalf("after restart topic-01=%d want %d", v.Color, topic01Reassigned)
		}
	}
}

func TestTopicColorActiveDropFromOver12ResolvesCollision(t *testing.T) {
	sp := topicsTestSuper(t)
	base := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)

	// Start 14 concurrent active topics (2 collisions unavoidable while >12).
	const total = topicColors + 2
	sp.mu.Lock()
	sp.st.Entries = nil
	sp.st.Workers = map[string]*Worker{}
	for i := 1; i <= total; i++ {
		name := fmt.Sprintf("drop-topic-%02d", i)
		at := base.Add(time.Duration(i) * time.Minute)
		sp.st.Workers[fmt.Sprintf("wd-%02d", i)] = &Worker{
			Name: fmt.Sprintf("wd-%02d", i), Status: "working", CreatedAt: at, Topic: name,
		}
		sp.appendEntryLocked(&Entry{
			ID: sp.st.nextID("e"), Role: "collie", Thread: mainThread, Text: name, At: at, Topic: name,
		})
	}
	over1 := sp.topicViewsLocked(nil)
	over2 := sp.topicViewsLocked(nil)
	sp.mu.Unlock()

	// While all 12 slots are occupied (>12 active), repeated snapshots must not jitter.
	colorCount := map[int]int{}
	for i := range over1 {
		if over1[i].Name != over2[i].Name || over1[i].Color != over2[i].Color {
			t.Fatalf("colors drifted while >12 active: %+v vs %+v", over1[i], over2[i])
		}
		colorCount[over1[i].Color]++
	}

	// End 2 topics whose colors are currently unique (freeing 2 slots) so active drops to 12.
	ended := 0
	sp.mu.Lock()
	for _, v := range over1 {
		if colorCount[v.Color] == 1 {
			for _, w := range sp.st.Workers {
				if w.Topic == v.Name {
					w.Status = "done"
					w.Ended = true
				}
			}
			ended++
			if ended == 2 {
				break
			}
		}
	}
	afterDrop := sp.topicViewsLocked(nil)
	sp.mu.Unlock()
	sp.flush()

	seen := map[int]string{}
	activeTotal := 0
	for _, v := range afterDrop {
		if v.State == topicDone {
			continue
		}
		activeTotal++
		if prev, dup := seen[v.Color]; dup {
			t.Fatalf("after active dropped to 12, %q and %q still collided on slot %d", prev, v.Name, v.Color)
		}
		seen[v.Color] = v.Name
	}
	if activeTotal != topicColors || len(seen) != topicColors {
		t.Fatalf("active=%d uniqueColors=%d, want %d/%d", activeTotal, len(seen), topicColors, topicColors)
	}

	// Persist across restart without drift.
	restarted, err := openTestSuper(t, sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.db.Close()
	restarted.mu.Lock()
	afterRestart := restarted.topicViewsLocked(nil)
	restarted.mu.Unlock()
	for _, v := range afterRestart {
		if v.State != topicDone && seen[v.Color] != v.Name {
			t.Fatalf("after restart topic %q color=%d drifted (want owner %q)", v.Name, v.Color, seen[v.Color])
		}
	}
}

func TestTopicColorConcurrentAccessRace(t *testing.T) {
	sp := topicsTestSuper(t)
	call := topicsAPI(t, sp)

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				name := fmt.Sprintf("并发话题-%d-%d", id, i%8)
				_, _, err := sp.reply("", fmt.Sprintf("msg %d-%d", id, i), "", nil, false, nil, nil, "", "", name)
				if err != nil {
					t.Errorf("reply: %v", err)
					return
				}
				sp.mu.Lock()
				views := sp.topicViewsLocked(nil)
				sp.mu.Unlock()
				for _, v := range views {
					if !validTopicColor(v.Color) {
						t.Errorf("invalid color %d for %q", v.Color, v.Name)
						return
					}
				}
				if i%3 == 0 {
					res := call("GET", "/api/super/topic?name="+name, nil)
					if res.Code != http.StatusOK {
						t.Errorf("superTopic status=%d", res.Code)
						return
					}
				}
				if i%5 == 0 {
					sp.flush()
				}
			}
		}(g)
	}
	wg.Wait()
}
