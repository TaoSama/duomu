package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func loadBuiltinLarkxManifest(t *testing.T, h *extHost) *ExtManifest {
	t.Helper()
	cat, err := extCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range cat {
		if m.ID == larkxID {
			h.mu.Lock()
			h.cat[m.ID] = m
			h.mu.Unlock()
			return m
		}
	}
	t.Fatal("missing built-in larkx manifest")
	return nil
}

// enableLarkxWithoutProgram turns larkx on, placed on a computer that is not
// connected. On this computer the real extension would be downloaded and started
// in the background, still writing when the temporary directory is removed.
func enableLarkxWithoutProgram(t *testing.T, h *extHost) {
	t.Helper()
	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Enabled, x.Machine, x.Chosen = true, "offline-node", true
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLarkPersonalToneManifestAndNoRestart(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := loadBuiltinLarkxManifest(t, h)

	prop, ok := m.Configuration.propertyOK(larkPersonalToneKey)
	if !ok || prop.Type != "string" || !prop.Multiline || prop.Title != "个人口吻" || prop.Placeholder == "" {
		t.Fatalf("unexpected larkx personal_tone prop: %+v", prop)
	}
	getAct := m.action(larkActionGetTone)
	if getAct == nil || !getAct.Readonly {
		t.Fatalf("get_personal_tone must be readonly: %+v", getAct)
	}
	setAct := m.action(larkActionSetTone)
	if setAct == nil || setAct.Readonly || setAct.Destructive == nil || *setAct.Destructive || setAct.OpenWorld {
		t.Fatalf("set_personal_tone must be a local non-destructive write: %+v", setAct)
	}
	if _, leaked := m.programConfig(map[string]any{"region": "feishu", larkPersonalToneKey: "简短直接"})[larkPersonalToneKey]; leaked {
		t.Fatal("personal_tone must not enter programConfig")
	}

	for _, tc := range []struct {
		name string
		prop ExtConfigProp
	}{
		{"multiline boolean", ExtConfigProp{Type: "boolean", Title: "x", Multiline: true}},
		{"multiline enum", ExtConfigProp{Type: "string", Title: "x", Enum: []string{"a"}, Multiline: true}},
		{"multiline secret", ExtConfigProp{Type: "string", Title: "x", Secret: true, Multiline: true}},
		{"placeholder integer", ExtConfigProp{Type: "integer", Title: "x", Placeholder: "123"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := fakeManifest("bad", "receive")
			bad.Configuration = &ExtConfig{Type: "object", Properties: map[string]ExtConfigProp{"f": tc.prop}}
			if err := bad.validate(); err == nil {
				t.Fatalf("expected manifest validation error for %s", tc.name)
			}
		})
	}

	// Simulate an active larkx run and ensure saving personal_tone never restarts it.
	restarted := false
	run := &extRun{h: h, man: m, set: ExtSetting{ID: larkxID, Enabled: true}, cancel: func() { restarted = true }}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: m.configWithDefaults(map[string]any{"region": "feishu"})}
	h.runs[larkxID] = run
	h.mu.Unlock()

	callConfigure := func(body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/ext/larkx", bytes.NewReader(raw))
		req.SetPathValue("id", larkxID)
		rec := httptest.NewRecorder()
		sp.s.extConfigure(rec, req)
		return rec
	}

	rec := callConfigure(map[string]any{
		"merge_config": true,
		"config":       map[string]any{larkPersonalToneKey: "  简短直接\r\n少用感叹号  "},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ext/larkx: %d %s", rec.Code, rec.Body)
	}
	if got := h.larkPersonalTone(); got != "简短直接\n少用感叹号" {
		t.Fatalf("saved tone = %q, want normalized multiline", got)
	}
	if restarted || h.run(larkxID) != run {
		t.Fatal("updating personal_tone must not restart the running larkx extension")
	}

	// Over-limit input is rejected with 400 and preserves previous value.
	tooLong := strings.Repeat("口", larkPersonalToneMax+1)
	rec = callConfigure(map[string]any{
		"merge_config": true,
		"config":       map[string]any{larkPersonalToneKey: tooLong},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for over-limit tone, got %d %s", rec.Code, rec.Body)
	}
	if got := h.larkPersonalTone(); got != "简短直接\n少用感叹号" {
		t.Fatalf("tone changed after 400: %q", got)
	}

	// Clearing saves empty string without restarting.
	rec = callConfigure(map[string]any{
		"merge_config": true,
		"config":       map[string]any{larkPersonalToneKey: "   "},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear personal_tone: %d %s", rec.Code, rec.Body)
	}
	if got := h.larkPersonalTone(); got != "" {
		t.Fatalf("cleared tone = %q, want empty", got)
	}
	if restarted || h.run(larkxID) != run {
		t.Fatal("clearing personal_tone must not restart larkx")
	}
}

func TestLarkPersonalToneDraftPromptInjection(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	loadBuiltinLarkxManifest(t, h)
	msgs := []InboxMsg{{ID: "m1", SenderName: "同事", At: time.Now(), Text: "明天下午评审能参加吗？"}}

	// Empty tone: prompt stays unchanged (no personal tone section).
	emptyPrompt := sp.s.buildDraftPrompt(InboxConv{Ext: larkxID, Chat: "c1", Name: "项目群"}, msgs, "", "", "", nil)
	if strings.Contains(emptyPrompt, "个人口吻参考") {
		t.Fatalf("empty personal_tone must not inject tone block:\n%s", emptyPrompt)
	}

	// Set non-empty tone.
	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Config = map[string]any{larkPersonalToneKey: "简短直接、少用感叹号、熟人偏口语"}
	}); err != nil {
		t.Fatal(err)
	}

	// Feishu (larkx) gets personal tone injected alongside per-turn tone guidance.
	larkPrompt := sp.s.buildDraftPrompt(InboxConv{Ext: larkxID, Chat: "c1", Name: "项目群"}, msgs, "回复我可以参加", "formal", "", nil)
	for _, want := range []string{"更正式严谨", "个人口吻参考", "简短直接、少用感叹号、熟人偏口语", "以本次要求为准"} {
		if !strings.Contains(larkPrompt, want) {
			t.Fatalf("larkx draft prompt missing %q:\n%s", want, larkPrompt)
		}
	}

	// lark-bot sharing buildDraftPrompt also receives the same personal tone.
	botPrompt := sp.s.buildDraftPrompt(InboxConv{Ext: larkBotID, Chat: "b1/c1", Name: "项目群"}, msgs, "", "", "", nil)
	if !strings.Contains(botPrompt, "简短直接、少用感叹号、熟人偏口语") {
		t.Fatalf("lark-bot draft prompt missing personal tone:\n%s", botPrompt)
	}

	// Non-Feishu extensions do not receive Feishu personal tone.
	otherPrompt := sp.s.buildDraftPrompt(InboxConv{Ext: "fake", Chat: "g1", Name: "其他"}, msgs, "", "", "", nil)
	if strings.Contains(otherPrompt, "个人口吻参考") {
		t.Fatalf("non-Feishu draft prompt must not include Feishu personal tone:\n%s", otherPrompt)
	}
}

func TestLarkPersonalToneActionsAndPermissions(t *testing.T) {
	sp, h, f := newExtActionCLITest(t)
	loadBuiltinLarkxManifest(t, h)

	// Disabled larkx refuses both read and write actions.
	if err := cliExt([]string{"do", larkxID, larkActionGetTone}); err == nil || !strings.Contains(err.Error(), "is off") {
		t.Fatalf("disabled get_personal_tone: %v", err)
	}
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone=简短"}); err == nil || !strings.Contains(err.Error(), "is off") {
		t.Fatalf("disabled set_personal_tone: %v", err)
	}

	// Enable larkx (hub action works even without a live subprocess).
	enableLarkxWithoutProgram(t, h)

	var listOut bytes.Buffer
	if err := cliExtList(&listOut); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"larkx —", larkActionGetTone, larkActionSetTone + " [writes]"} {
		if !strings.Contains(listOut.String(), want) {
			t.Fatalf("collie ext list missing %q:\n%s", want, listOut.String())
		}
	}

	// Read unset -> structured item has empty personal_tone.
	out, err := h.doAs(t.Context(), larkxID, larkActionGetTone, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "未设置") || len(out.Items) != 1 || string(out.Items[0]) != `{"personal_tone":""}` {
		t.Fatalf("unexpected empty get_personal_tone output: %+v", out)
	}

	// Replace, append, dedupe identical single value, empty append error, over-limit error, clear.
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone=简短直接、少用感叹号"}); err != nil {
		t.Fatalf("set replace: %v", err)
	}
	if got := h.larkPersonalTone(); got != "简短直接、少用感叹号" {
		t.Fatalf("tone = %q", got)
	}
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "mode=append", "--arg", "tone=熟人偏口语"}); err != nil {
		t.Fatalf("set append: %v", err)
	}
	if got := h.larkPersonalTone(); got != "简短直接、少用感叹号\n熟人偏口语" {
		t.Fatalf("appended tone = %q", got)
	}
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "mode=append", "--arg", "tone=   "}); err == nil {
		t.Fatal("expected error for blank append")
	}
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "mode=append", "--arg", "tone=" + strings.Repeat("字", larkPersonalToneMax)}); err == nil {
		t.Fatal("expected error for over-limit append")
	}
	if got := h.larkPersonalTone(); got != "简短直接、少用感叹号\n熟人偏口语" {
		t.Fatalf("tone mutated after failed append: %q", got)
	}

	// Verify caller permission boundaries (ext: external conversations read-only, owner writable).
	router := f.add("router", "Router", sp.routerAgent(), "claude", sp.routerCwd(""))
	const (
		outsideThread = "ext:larkx:public-group"
		ownerThread   = "ext:larkx:owner-chat"
		workerPane    = "worker:p1"
		outsidePane   = "outside:p1"
		ownerPane     = "owner:p1"
		subPane       = "subscribed:p1"
	)
	now := time.Now()
	sp.st.Workers["worker"] = &Worker{Name: "worker", PaneID: workerPane, Thread: mainThread}
	sp.st.Workers["outside"] = &Worker{Name: "outside", PaneID: outsidePane, Thread: outsideThread, Conv: "larkx:public-group", ConvTrigger: "t-ext"}
	sp.st.Workers["owner-lark"] = &Worker{Name: "owner-lark", PaneID: ownerPane, Thread: ownerThread, Conv: "larkx:owner-chat", ConvTrigger: "t-owner"}
	sp.st.Workers["subscribed"] = &Worker{Name: "subscribed", PaneID: subPane, Thread: mainThread}
	sp.st.Threads[outsideThread] = &Thread{ID: outsideThread, Subscribers: []string{"subscribed"}}
	h.store.mu.Lock()
	h.store.convs["larkx:public-group"] = &InboxConv{ID: "larkx:public-group", Ext: larkxID, Chat: "public-group", Kind: chatGroup, On: true, Anyone: true}
	h.store.convs["larkx:owner-chat"] = &InboxConv{ID: "larkx:owner-chat", Ext: larkxID, Chat: "owner-chat", Kind: "dm", On: true}
	h.store.mu.Unlock()

	base, _, err := cliTarget()
	if err != nil {
		t.Fatal(err)
	}
	code, _ := sp.s.auths.newCode("machine")
	device, token, err := sp.s.auths.redeem(code, "machine", "runner", "linux")
	if err != nil {
		t.Fatal(err)
	}
	nodeJSON, err := json.Marshal(nodeConfig{Hub: base, ID: device.ID, Token: token})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, pane, routerThread, routerSource, routerActor, wantWriteErr string
		noWrites, machine                                                 bool
	}{
		{name: "local shell"},
		{name: "main chat Router", pane: router, routerThread: mainThread, routerSource: "chat"},
		{name: "ordinary worker", pane: workerPane},
		{name: "Feishu owner worker", pane: ownerPane},
		{name: "Router serving Feishu owner request", pane: router, routerThread: ownerThread, routerSource: larkSource, routerActor: larkOwner},
		{name: "external group worker", pane: outsidePane, wantWriteErr: "外部会话"},
		{name: "subscribed external worker", pane: subPane, wantWriteErr: "外部会话"},
		{name: "Router serving external thread", pane: router, routerThread: outsideThread, routerSource: larkSource, routerActor: larkMember, wantWriteErr: "外部会话"},
		{name: "machine token without pane", machine: true, wantWriteErr: "forbidden"},
		{name: "NoWrites enabled", pane: router, routerThread: mainThread, routerSource: "chat", noWrites: true, wantWriteErr: "turned off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HERDR_PANE_ID", tc.pane)
			if tc.machine {
				t.Setenv("COLLIE_HOME", t.TempDir())
				if err := os.WriteFile(nodeConfigPath(), nodeJSON, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var routerLark *larkRequest
			if tc.routerActor != "" {
				routerLark = &larkRequest{Actor: tc.routerActor}
			}
			sp.mu.Lock()
			sp.routerTurn = &routerTurn{Pane: router, StartedAt: now, Triggers: []string{"t-router"}}
			sp.st.Triggers = []*Trigger{
				{ID: "t-ext", Source: larkSource, Thread: outsideThread, From: "colleague", LarkRequest: &larkRequest{Actor: larkMember}, Status: "delivered", At: now.Add(-2 * time.Minute)},
				{ID: "t-owner", Source: larkSource, Thread: ownerThread, From: "you", LarkRequest: &larkRequest{Actor: larkOwner}, Status: "delivered", At: now.Add(-1 * time.Minute)},
				{ID: "t-router", Source: tc.routerSource, Thread: tc.routerThread, From: "colleague", LarkRequest: routerLark, Status: "delivered", At: now,
					Deliveries: map[string]deliveryAttempt{routerName: {Pane: router}}},
			}
			sp.mu.Unlock()
			if _, err := h.configure(larkxID, func(x *ExtSetting) {
				x.Enabled = true
				x.NoWrites = tc.noWrites
				x.Config = map[string]any{larkPersonalToneKey: "初始口吻"}
			}); err != nil {
				t.Fatal(err)
			}

			readErr := cliExt([]string{"do", larkxID, larkActionGetTone})
			if tc.machine {
				if readErr == nil || readErr.Error() != "forbidden" {
					t.Fatalf("get_personal_tone with machine credential: %v", readErr)
				}
			} else if readErr != nil {
				t.Fatalf("get_personal_tone failed for %s: %v", tc.name, readErr)
			}

			// Only owner callers with writes enabled can write.
			err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone=新口吻"})
			if tc.wantWriteErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantWriteErr) {
					t.Fatalf("set_personal_tone err = %v, want %q", err, tc.wantWriteErr)
				}
				if got := h.larkPersonalTone(); got != "初始口吻" {
					t.Fatalf("stored tone changed on refused write: %q", got)
				}
			} else {
				if err != nil {
					t.Fatalf("set_personal_tone failed for %s: %v", tc.name, err)
				}
				if got := h.larkPersonalTone(); got != "新口吻" {
					t.Fatalf("stored tone = %q, want 新口吻", got)
				}
			}
		})
	}

	// Clearing via replace "" succeeds for owner.
	t.Setenv("HERDR_PANE_ID", "")
	if _, err := h.configure(larkxID, func(x *ExtSetting) { x.NoWrites = false }); err != nil {
		t.Fatal(err)
	}
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone="}); err != nil {
		t.Fatalf("clear tone via action: %v", err)
	}
	if got := h.larkPersonalTone(); got != "" {
		t.Fatalf("cleared tone = %q, want empty", got)
	}
}

func TestLarkPersonalToneMergeSaveAndEmojiLimitParity(t *testing.T) {
	sp, h, _ := newExtActionCLITest(t)
	loadBuiltinLarkxManifest(t, h)
	enableLarkxWithoutProgram(t, h)
	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Config = map[string]any{"region": "feishu", "self_mention": true, larkPersonalToneKey: ""}
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate CLI appending personal_tone while the web settings page is open with an edited switch.
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "mode=append", "--arg", "tone=并发写入口吻"}); err != nil {
		t.Fatalf("CLI append tone: %v", err)
	}

	// Web saves only the changed switch with merge_config=true.
	body, _ := json.Marshal(map[string]any{
		"merge_config": true,
		"config":       map[string]any{"self_mention": false},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/ext/larkx", bytes.NewReader(body))
	req.SetPathValue("id", larkxID)
	rec := httptest.NewRecorder()
	sp.s.extConfigure(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("merge save unrelated switch: %d %s", rec.Code, rec.Body)
	}
	if got := h.setting(larkxID).Config["self_mention"]; got != false {
		t.Fatalf("self_mention = %v, want false", got)
	}
	if got := h.larkPersonalTone(); got != "并发写入口吻" {
		t.Fatalf("personal_tone overwritten by unrelated save: got %q, want 并发写入口吻", got)
	}

	// Unicode rune limit parity: 1500 supplementary-plane emoji (3000 UTF-16 units) are accepted
	// by both Web API and CLI; 2001 emoji are rejected by both.
	emoji1500 := strings.Repeat("🙂", 1500)
	emoji2001 := strings.Repeat("🙂", larkPersonalToneMax+1)

	webOK, _ := json.Marshal(map[string]any{"merge_config": true, "config": map[string]any{larkPersonalToneKey: emoji1500}})
	req = httptest.NewRequest(http.MethodPost, "/api/ext/larkx", bytes.NewReader(webOK))
	req.SetPathValue("id", larkxID)
	rec = httptest.NewRecorder()
	sp.s.extConfigure(rec, req)
	if rec.Code != http.StatusOK || h.larkPersonalTone() != emoji1500 {
		t.Fatalf("web save 1500 emoji failed: %d len=%d", rec.Code, len([]rune(h.larkPersonalTone())))
	}

	webTooLong, _ := json.Marshal(map[string]any{"merge_config": true, "config": map[string]any{larkPersonalToneKey: emoji2001}})
	req = httptest.NewRequest(http.MethodPost, "/api/ext/larkx", bytes.NewReader(webTooLong))
	req.SetPathValue("id", larkxID)
	rec = httptest.NewRecorder()
	sp.s.extConfigure(rec, req)
	if rec.Code != http.StatusBadRequest || h.larkPersonalTone() != emoji1500 {
		t.Fatalf("web 2001 emoji: code=%d, preserved=%v", rec.Code, h.larkPersonalTone() == emoji1500)
	}

	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone=" + emoji1500}); err != nil {
		t.Fatalf("CLI save 1500 emoji: %v", err)
	}
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone=" + emoji2001}); err == nil {
		t.Fatal("CLI 2001 emoji should fail")
	}
}

func TestLarkPersonalToneStartHeaderAndReconnectReuse(t *testing.T) {
	sp, h, f := newExtActionCLITest(t)
	m := loadBuiltinLarkxManifest(t, h)

	const remoteID = "node-lark"
	headers := make(chan extStartHeader, 4)
	sp.s.herdr.mu.Lock()
	sp.s.herdr.remote[remoteID] = &Machine{
		ID:     remoteID,
		Name:   "mac-node",
		Online: true,
		conn:   &herdrConn{dial: f.dial},
		ext: func(ctx context.Context) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				line, err := bufio.NewReader(server).ReadBytes('\n')
				if err != nil {
					return
				}
				var hdr extStartHeader
				if json.Unmarshal(line, &hdr) == nil {
					headers <- hdr
				}
			}()
			return client, nil
		},
	}
	sp.s.herdr.mu.Unlock()

	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Enabled = true
		x.Machine = remoteID
		x.Chosen = true
		x.Config = map[string]any{"region": "feishu", larkPersonalToneKey: ""}
	}); err != nil {
		t.Fatal(err)
	}

	captureHeader := func(host *extHost) extStartHeader {
		t.Helper()
		r := &extRun{h: host, man: m, set: host.setting(larkxID)}
		_ = r.session(t.Context())
		select {
		case hdr := <-headers:
			return hdr
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for extStartHeader")
			return extStartHeader{}
		}
	}

	h1 := captureHeader(h)
	if _, leaked := h1.Config[larkPersonalToneKey]; leaked {
		t.Fatalf("initial extStartHeader.Config leaked personal_tone: %+v", h1.Config)
	}
	key1 := extKey(h1)

	// Update personal_tone via CLI and simulate Hub restart reloading settings from SQLite.
	if err := cliExt([]string{"do", larkxID, larkActionSetTone, "--arg", "tone=简短直接、少用感叹号"}); err != nil {
		t.Fatalf("CLI set tone: %v", err)
	}
	reloaded := newExtHost(sp.s, sp, h.home)
	loadBuiltinLarkxManifest(t, reloaded)
	if got := reloaded.larkPersonalTone(); got != "简短直接、少用感叹号" {
		t.Fatalf("reloaded tone = %q", got)
	}

	h2 := captureHeader(reloaded)
	if _, leaked := h2.Config[larkPersonalToneKey]; leaked {
		t.Fatalf("reconnected extStartHeader.Config leaked personal_tone: %+v", h2.Config)
	}
	key2 := extKey(h2)
	if key2 != key1 {
		t.Fatalf("extKey changed across Hub reconnect after personal_tone update: %s != %s", key2, key1)
	}

	// Verify node-side extProcs.attach reuses the existing running process without shutting it down.
	ps := &extProcs{byID: map[string]*extProc{}}
	existing := &extProc{
		id:       larkxID,
		key:      key1,
		hdr:      h1,
		inflight: map[string]struct{}{},
		own:      map[string]chan extproto.Frame{},
		quit:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	ps.byID[larkxID] = existing
	got := ps.attach(t.TempDir(), h2, &lineWriter{w: &bytes.Buffer{}})
	if got != existing {
		t.Fatal("extProcs.attach replaced existing larkx process after personal_tone update")
	}
	select {
	case <-existing.quit:
		t.Fatal("existing larkx process was shut down on reconnect")
	default:
	}
}
