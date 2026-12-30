package duomu

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkLinkStatesOnlyReportsFeishu(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.s.herdr.attach(&Machine{ID: "node-a", Name: "Test computer", Online: true})
	id := larkxID
	set := ExtSetting{ID: id, Enabled: true, Machine: "node-a"}
	run := &extRun{h: h, man: fakeManifest(id, "receive"), set: set, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat[id], h.runs[id], h.sets[id] = run.man, run, set
	h.mu.Unlock()

	// Both Feishu connectors are always present; lark-bot is disabled (off).
	if got := h.larkLinkStates(time.Now()); got[id] != channelPending || got[larkBotID] != channelOff {
		t.Fatalf("fresh run = %v, want %s=%s and %s=%s", got, id, channelPending, larkBotID, channelOff)
	}

	run.rememberStatus(extproto.Status{State: extproto.StateOK}, time.Now())
	got := h.larkLinkStates(time.Now())
	if got[id] != channelHealthy {
		t.Fatalf("lark link state = %v, want %s=%s", got, id, channelHealthy)
	}

	// A disconnected real-time channel is what the folder header surfaces.
	run.rememberStatus(extproto.Status{State: extproto.StateOK, SyncState: extproto.SyncDisconnected}, time.Now().Add(time.Second))
	if got := h.larkLinkStates(time.Now()); got[id] != channelError {
		t.Fatalf("disconnected link = %v, want %s", got, channelError)
	}

	var nilHost *extHost
	if got := nilHost.larkLinkStates(time.Now()); got != nil {
		t.Fatalf("nil host should yield nil, got %v", got)
	}
}

func TestLarkLinkStatesIncludesLarkBot(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.s.herdr.attach(&Machine{ID: "node-a", Name: "Test computer", Online: true})
	set := ExtSetting{ID: larkBotID, Enabled: true, Machine: "node-a"}
	run := &extRun{h: h, man: fakeManifest(larkBotID, "receive"), set: set, proc: extProcState{State: extRunning}}
	h.mu.Lock()
	h.cat[larkBotID], h.runs[larkBotID], h.sets[larkBotID] = run.man, run, set
	h.mu.Unlock()

	if got := h.larkLinkStates(time.Now()); got[larkBotID] != channelPending {
		t.Fatalf("lark-bot before first sample = %v, want %s", got, channelPending)
	}
	run.rememberStatus(extproto.Status{State: extproto.StateOK}, time.Now())
	if got := h.larkLinkStates(time.Now()); got[larkBotID] != channelHealthy {
		t.Fatalf("lark-bot healthy = %v, want %s", got, channelHealthy)
	}
	// The built-in bot reports outage through its own error state too.
	run.rememberStatus(extproto.Status{State: extproto.StateError}, time.Now().Add(time.Second))
	if got := h.larkLinkStates(time.Now()); got[larkBotID] != channelError {
		t.Fatalf("lark-bot error = %v, want %s", got, channelError)
	}
}

func TestExtConvNames(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	convA := convID(larkxID, "oc_a")
	convB := convID(larkBotID, "oc_b")
	seed := func(id, name string) {
		c := &InboxConv{ID: id, Name: name}
		h.store.mu.Lock()
		h.store.convs[id] = c
		h.store.mu.Unlock()
	}
	seed(convA, "运营周报群")
	seed(convB, "数据对接")
	seed("larkx:oc_empty", "")

	got := h.convNames([]string{convA, convB, "larkx:missing", ""})
	if len(got) != 2 || got[convA] != "运营周报群" || got[convB] != "数据对接" {
		t.Fatalf("conv names = %v", got)
	}
	if h.convNames(nil) != nil {
		t.Fatalf("no ids should yield nil")
	}
	var nilHost *extHost
	if nilHost.convNames([]string{convA}) != nil {
		t.Fatalf("nil host should yield nil")
	}
}

func TestExtConvNamesResolvesTopicKey(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	base := convID(larkxID, "oc_topic")
	topicKey := base + "#" + "子话题"
	c := &InboxConv{ID: base, Ext: larkxID, Chat: "oc_topic", Name: "话题群"}
	h.store.mu.Lock()
	h.store.convs[base] = c
	h.store.mu.Unlock()

	// Only the base conversation is stored; the topic key must resolve to its
	// name while keeping the full Worker.Conv value as the result key.
	got := h.convNames([]string{topicKey})
	if len(got) != 1 || got[topicKey] != "话题群" {
		t.Fatalf("topic conv name = %v, want %q under full key", got, "话题群")
	}
}

func TestLarkTaskTitle(t *testing.T) {
	// Non-Feishu workers never get a curated title.
	if got := larkTaskTitle(&Worker{Name: "plain", Conv: "chat:main", Task: "do thing"}); got != "" {
		t.Fatalf("non-lark title = %q, want empty", got)
	}
	// Topic wins over the task body and is rune-capped.
	longTopic := strings.Repeat("话", larkTaskTitleCap+5)
	topic := larkTaskTitle(&Worker{Name: "w", Conv: "larkx:oc", Topic: longTopic, Task: "ignored"})
	if r := []rune(topic); len(r) != larkTaskTitleCap+1 || topic[len(topic)-3:] != "…" {
		t.Fatalf("topic cap = %q (%d runes), want %d runes + ellipsis", topic, len([]rune(topic)), larkTaskTitleCap)
	}
	// Without a topic, the first non-empty task line is used (leading blanks skipped).
	if got := larkTaskTitle(&Worker{Name: "w", Conv: "lark-bot:oc", Task: "\n\n  生成发布会海报文案 \n第二行不参与"}); got != "生成发布会海报文案" {
		t.Fatalf("task-line title = %q, want first non-empty line", got)
	}
	// No topic and no task body falls back to the worker name.
	if got := larkTaskTitle(&Worker{Name: "fallback-name", Conv: "larkx:oc"}); got != "fallback-name" {
		t.Fatalf("name fallback = %q, want worker name", got)
	}
}

func TestLarkTaskTitlePrefersRealRequestOverRoleBrief(t *testing.T) {
	// The real dispatch path stores the role brief in Task and the extracted
	// user request in SummaryTitle; the sidebar must show the request, never the
	// role description ("You are the dedicated assistant…").
	brief := convBrief(larkxID, InboxConv{Ext: larkxID, Name: "市场对接群"})
	w := &Worker{
		Name: "larkx-poster", Conv: "larkx:oc_poster#发布会",
		Task: brief, SummaryTitle: "生成发布会海报文案",
	}
	got := larkTaskTitle(w)
	if got != "生成发布会海报文案" {
		t.Fatalf("title = %q, want the real request title", got)
	}
	if strings.Contains(got, "You are the dedicated assistant") || strings.Contains(got, convBriefStart) {
		t.Fatalf("title leaks the role brief: %q", got)
	}
	// Without SummaryTitle the brief's first line would otherwise win; the
	// captured title also has to survive a long request via the cap.
	long := strings.Repeat("请", larkTaskTitleCap+8)
	capped := larkTaskTitle(&Worker{Name: "w", Conv: "larkx:oc", Task: brief, SummaryTitle: long})
	if r := []rune(capped); len(r) != larkTaskTitleCap+1 || !strings.HasSuffix(capped, "…") {
		t.Fatalf("long summary title cap = %d runes, want %d + ellipsis", len([]rune(capped)), larkTaskTitleCap)
	}
}

// TestLarkConvBriefSummaryEndToEnd mirrors startConvWorker: Task is the role
// brief while SummaryTitle is derived from the real trigger request, then the
// browser-facing summary is built. It locks the production data shape the r2
// review probed (title present, full task/role brief absent from the summary).
func TestLarkConvBriefSummaryEndToEnd(t *testing.T) {
	conv := InboxConv{Ext: larkxID, ID: "larkx:oc_poster", Name: "市场对接群"}
	brief := convBrief(larkxID, conv)
	request := larkThreadText(&Trigger{LarkText: "生成发布会海报文案，突出新品卖点"})
	if request == "" {
		t.Fatal("larkThreadText should return the real request")
	}
	w := &Worker{
		Name: "larkx-poster", Kind: "claude", Status: "done", Ended: true,
		EndedAt: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC),
		Conv:    "larkx:oc_poster#发布会", Task: brief,
		SummaryTitle: capRunes(request, larkTaskTitleCap),
	}
	summaries := summarizeWorkers([]*Worker{w}, map[string]string{w.Conv: "市场对接群"})
	if len(summaries) != 1 {
		t.Fatalf("got %d summaries", len(summaries))
	}
	if got := summaries[0].Title; got != "生成发布会海报文案，突出新品卖点" {
		t.Fatalf("summary title = %q, want the real request", got)
	}
	payload, err := json.Marshal(summaries[0])
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	js := string(payload)
	if strings.Contains(js, "You are the dedicated assistant") || strings.Contains(js, convBriefStart) || strings.Contains(js, "专属助手") {
		t.Fatalf("browser summary leaks the role brief: %s", js)
	}
	if strings.Contains(js, "\"task\"") {
		t.Fatalf("browser summary must not carry the full task field: %s", js)
	}
}

func TestWorkerSummaryLarkFields(t *testing.T) {
	endedAt := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	conv := convID(larkxID, "oc_folder")
	workers := summarizeWorkers([]*Worker{
		{Name: "lark-folder", Status: "done", Ended: true, EndedAt: endedAt, Conv: conv},
	}, map[string]string{conv: "运营周报群"})
	if len(workers) != 1 {
		t.Fatalf("got %d summaries", len(workers))
	}
	w := workers[0]
	if !w.Ended || !w.EndedAt.Equal(endedAt) || w.Conv != conv || w.ConvName != "运营周报群" {
		t.Fatalf("lark summary fields = %+v", w)
	}

	// A worker without a known conversation still carries its raw conv.
	plain := summarizeWorkers([]*Worker{{Name: "plain", Conv: "larkx:oc_unknown"}}, nil)
	if plain[0].Conv != "larkx:oc_unknown" || plain[0].ConvName != "" {
		t.Fatalf("unknown conv summary = %+v", plain[0])
	}
}

func TestEndedWorkerIndexKeepsLarkFolderMetadata(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	workers := make([]*Worker, 0, endedWorkerSnapshotCap+1)
	for i := 0; i < endedWorkerSnapshotCap; i++ {
		workers = append(workers, &Worker{
			Name: endedWorkerName(i), Ended: true,
			EndedAt: now.Add(-time.Duration(i) * time.Minute),
		})
	}
	workers = append(workers, &Worker{
		Name: "lark-pinned", Ended: true, EndedAt: now.Add(-time.Hour),
		Conv:         "larkx:oc_folder",
		SummaryTitle: "生成发布会海报文案", Task: "专属助手角色说明",
	})
	kept, index, total, omitted := splitSnapshotWorkers(workers, false)
	if len(kept) != endedWorkerSnapshotCap || total != endedWorkerSnapshotCap+1 || omitted != 1 || len(index) != 1 {
		t.Fatalf("split kept=%d total=%d omitted=%d index=%d", len(kept), total, omitted, len(index))
	}
	entry := index[0]
	if entry.Name != "lark-pinned" || entry.Conv != "larkx:oc_folder" || entry.Title != "生成发布会海报文案" {
		t.Fatalf("compact index lost Feishu folder metadata: %+v", entry)
	}
	srv := &Server{}
	_, h, _ := newExtTestHubOn(t, srv)
	h.store.mu.Lock()
	h.store.convs[entry.Conv] = &InboxConv{ID: entry.Conv, Name: "运营周报群"}
	h.store.mu.Unlock()
	srv.enrichEndedWorkerIndex(index)
	if index[0].ConvName != "运营周报群" {
		t.Fatalf("compact index conversation name = %q", index[0].ConvName)
	}
}
