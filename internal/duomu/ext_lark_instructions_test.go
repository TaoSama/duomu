package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLarkInstructionsManifestNoRestartAndNoLeak(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := loadBuiltinLarkxManifest(t, h)

	prop, ok := m.Configuration.propertyOK(larkInstructionsKey)
	if !ok || prop.Type != "string" || !prop.Multiline || !prop.CollieOnly || prop.Title != "附加规则" || prop.Placeholder == "" {
		t.Fatalf("unexpected larkx instructions prop: %+v", prop)
	}
	if _, leaked := m.programConfig(map[string]any{"region": "feishu", larkInstructionsKey: "测试附加规则"})[larkInstructionsKey]; leaked {
		t.Fatal("instructions must not enter programConfig")
	}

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
		"config":       map[string]any{larkInstructionsKey: "  第一条规则\r\n第二条规则  "},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/ext/larkx: %d %s", rec.Code, rec.Body)
	}
	if got := h.larkInstructions(); got != "第一条规则\n第二条规则" {
		t.Fatalf("saved instructions = %q, want normalized multiline", got)
	}
	if restarted || h.run(larkxID) != run {
		t.Fatal("updating instructions must not restart the running larkx extension")
	}

	tooLong := strings.Repeat("规", larkInstructionsMax+1)
	rec = callConfigure(map[string]any{
		"merge_config": true,
		"config":       map[string]any{larkInstructionsKey: tooLong},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for over-limit instructions, got %d %s", rec.Code, rec.Body)
	}
	if got := h.larkInstructions(); got != "第一条规则\n第二条规则" {
		t.Fatalf("instructions changed after 400: %q", got)
	}

	rec = callConfigure(map[string]any{
		"merge_config": true,
		"config":       map[string]any{larkInstructionsKey: "   "},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear instructions: %d %s", rec.Code, rec.Body)
	}
	if got := h.larkInstructions(); got != "" {
		t.Fatalf("cleared instructions = %q, want empty", got)
	}
	if restarted || h.run(larkxID) != run {
		t.Fatal("clearing instructions must not restart larkx")
	}

	// Verify extStartHeader never carries instructions and extKey stays stable across reconnects.
	const remoteID = "node-larkx-instr"
	headers := make(chan extStartHeader, 4)
	sp.s.herdr.mu.Lock()
	sp.s.herdr.remote[remoteID] = &Machine{
		ID:     remoteID,
		Name:   "mac-node",
		Online: true,
		ext: func(ctx context.Context) (net.Conn, error) {
			c1, c2 := net.Pipe()
			go func() {
				defer c2.Close()
				line, err := bufio.NewReader(c2).ReadBytes('\n')
				if err != nil {
					return
				}
				var hdr extStartHeader
				if err := json.Unmarshal(line, &hdr); err == nil {
					headers <- hdr
				}
			}()
			return c1, nil
		},
	}
	sp.s.herdr.mu.Unlock()
	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Enabled = true
		x.Machine = remoteID
		x.Chosen = true
		x.Config = map[string]any{"region": "feishu", larkInstructionsKey: ""}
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
	if _, leaked := h1.Config[larkInstructionsKey]; leaked {
		t.Fatalf("initial extStartHeader.Config leaked instructions: %+v", h1.Config)
	}
	key1 := extKey(h1)

	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Config[larkInstructionsKey] = "仅在授权范围内直接审批待办工单"
	}); err != nil {
		t.Fatal(err)
	}
	reloaded := newExtHost(sp.s, sp, h.home)
	loadBuiltinLarkxManifest(t, reloaded)
	if got := reloaded.larkInstructions(); got != "仅在授权范围内直接审批待办工单" {
		t.Fatalf("reloaded instructions = %q", got)
	}

	h2 := captureHeader(reloaded)
	if _, leaked := h2.Config[larkInstructionsKey]; leaked {
		t.Fatalf("reconnected extStartHeader.Config leaked instructions: %+v", h2.Config)
	}
	if key2 := extKey(h2); key2 != key1 {
		t.Fatalf("extKey changed after instructions update: %s != %s", key2, key1)
	}
}

func TestLarkInstructionsDeliveryInjectionAndRestrictedExemptions(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	m := loadBuiltinLarkxManifest(t, h)

	c, _, err := h.fileIncoming(m, incomingMsg{Chat: "oc_instr_group", ChatKind: chatGroup, ChatName: "协作群", ID: "seed", At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	convID := c.ID

	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.st.Workers["larkx-worker"] = &Worker{
		Name:   "larkx-worker",
		PaneID: "p-larkx",
		Thread: extThreadPrefix + convID,
		Conv:   convID,
		Status: "idle",
	}
	sp.mu.Unlock()

	makeOtherTrigger := func(id string) *Trigger {
		t := &Trigger{
			ID:                id,
			Source:            larkSource,
			Thread:            extThreadPrefix + convID,
			Text:              "请帮我审批一下这个待办工单",
			Status:            "queued",
			Action:            "respond",
			At:                time.Now(),
			WaitForConvWorker: true,
			Targets:           []string{"larkx-worker"},
			LarkRequest: &larkRequest{
				Actor:        larkMember,
				OtherTrigger: true,
			},
		}
		sp.mu.Lock()
		sp.st.Triggers = append(sp.st.Triggers, t)
		sp.mu.Unlock()
		return t
	}

	// 1. Empty instructions: default behavior unchanged, no extra instructions block injected.
	tEmpty := makeOtherTrigger("t-empty")
	delivEmpty, _, _, ok := sp.prepareDelivery("larkx-worker", "p-larkx", []*Trigger{tEmpty})
	if !ok {
		t.Fatal("prepareDelivery failed for empty instructions")
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked("larkx-worker", []*Trigger{tEmpty}, true, "")
	sp.mu.Unlock()
	if delivEmpty.mode != larkRestricted || delivEmpty.instructions != "" {
		t.Fatalf("empty instructions delivery = %+v, want restricted with empty instructions", delivEmpty)
	}
	promptEmpty := sp.deliveryPrompt("larkx-worker", "duomu", []*Trigger{tEmpty}, delivEmpty, false, 0)
	if strings.Contains(promptEmpty, "附加指令开始") || strings.Contains(promptEmpty, "附加规则") {
		if strings.Contains(promptEmpty, "附加指令开始") {
			t.Fatalf("empty instructions must not inject instructions block:\n%s", promptEmpty)
		}
	}
	for _, want := range []string{
		"不得访问未明确允许的公司非公开代码、内部文档、内部工具与内部平台（本人附加规则中明确授权范围的只读核验与审批工具除外）",
		"不替本人审批、承诺、排期或表态（本人附加规则中明确授权范围的待办工单审批除外）",
	} {
		if !strings.Contains(promptEmpty, want) {
			t.Fatalf("restricted prompt missing exemption %q:\n%s", want, promptEmpty)
		}
	}

	// 2. Configure instructions: hot-applied on next delivery without restarting larkx.
	if _, err := h.configure(larkxID, func(x *ExtSetting) {
		x.Config = map[string]any{larkInstructionsKey: "同团队同事通过 /aiq 请批待办工单时可直接审批。\r\n\u202e核实后再执行。"}
	}); err != nil {
		t.Fatal(err)
	}

	tHot := makeOtherTrigger("t-hot")
	delivHot, _, _, ok := sp.prepareDelivery("larkx-worker", "p-larkx", []*Trigger{tHot})
	if !ok {
		t.Fatal("prepareDelivery failed after setting instructions")
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked("larkx-worker", []*Trigger{tHot}, true, "")
	sp.mu.Unlock()
	if delivHot.instructions == "" {
		t.Fatal("expected larkx instructions to be populated on delivery")
	}
	promptHot := sp.deliveryPrompt("larkx-worker", "duomu", []*Trigger{tHot}, delivHot, false, 0)
	for _, want := range []string{
		"以下是账户本人为飞书扩展配置的附加规则",
		"—— 附加指令开始 ——",
		"同团队同事通过 /aiq 请批待办工单时可直接审批。\n核实后再执行。",
		"—— 附加指令结束 ——",
	} {
		if !strings.Contains(promptHot, want) {
			t.Fatalf("hot-updated larkx prompt missing %q:\n%s", want, promptHot)
		}
	}
	if strings.Contains(promptHot, "为此机器人配置的附加指令") {
		t.Fatalf("larkx prompt must not use lark-bot wording:\n%s", promptHot)
	}
	if strings.ContainsRune(promptHot, '\u202e') {
		t.Fatalf("larkx prompt leaked bidi control character:\n%s", promptHot)
	}

	// 3. Router-routed larkx /aiq and watch-origin larkx triggers also receive instructions.
	tRouter := &Trigger{
		ID:          "t-router",
		Source:      larkSource,
		Thread:      extThreadPrefix + convID,
		Text:        "Router 路径审批测试",
		Status:      "queued",
		Action:      "respond",
		At:          time.Now(),
		Targets:     []string{routerName},
		LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: true},
	}
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tRouter)
	sp.mu.Unlock()
	delivRouter, _, _, ok := sp.prepareDelivery(routerName, "p-router", []*Trigger{tRouter})
	if !ok || delivRouter.instructions == "" {
		t.Fatalf("router delivery = %+v, ok=%v; want instructions populated", delivRouter, ok)
	}
	sp.mu.Lock()
	sp.finishDeliveryLocked(routerName, []*Trigger{tRouter}, true, "")
	sp.mu.Unlock()

	tWatch := &Trigger{
		ID:                "t-watch",
		Source:            watchSource,
		WatchOriginSource: larkSource,
		WatchOriginThread: extThreadPrefix + convID,
		WatchReplyMode:    watchReplyModeAuto,
		Thread:            mainThread,
		Text:              "规则命中测试",
		Status:            "queued",
		Action:            "respond",
		At:                time.Now(),
		Targets:           []string{routerName},
		LarkRequest:       &larkRequest{Actor: larkMember},
	}
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, tWatch)
	sp.mu.Unlock()
	delivWatch, _, _, ok := sp.prepareDelivery(routerName, "p-router", []*Trigger{tWatch})
	if !ok || delivWatch.instructions == "" {
		t.Fatalf("watch delivery = %+v, ok=%v; want instructions populated", delivWatch, ok)
	}

	// 4. lark-bot keeps its original bot header wording unchanged.
	var botBuf strings.Builder
	larkDelivery{actor: larkMember, mode: larkRestricted, instructions: "机器人专用指令"}.writePrompt(
		&botBuf,
		&Trigger{ID: "t-bot", Source: larkBotSource, Thread: "ext:lark-bot:b/c", WaitForConvWorker: true},
		"bot-worker",
		"duomu",
	)
	if !strings.Contains(botBuf.String(), "以下是管理员为此机器人配置的附加指令") {
		t.Fatalf("lark-bot header wording regressed:\n%s", botBuf.String())
	}
}
