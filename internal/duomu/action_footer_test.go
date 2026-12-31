package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TaoSama/duomu/internal/extproto"
)

type capturedActionCall struct {
	Name           string         `json:"name"`
	Args           map[string]any `json:"args"`
	Footer         string         `json:"footer"`
	FooterPrefix   string         `json:"footer_prefix"`
	RecordedFooter string         `json:"recorded_footer"`
	RequestID      string         `json:"request_id"`
}

func receiveLarkxMessage(t *testing.T, h *extHost, m extproto.Message) {
	t.Helper()
	r := h.run(larkxID)
	if r == nil {
		t.Fatal("missing larkx run for channel.receive")
	}
	if err := h.received(context.Background(), r, m); err != nil {
		t.Fatalf("h.received(%s): %v", m.ID, err)
	}
}

func receiveLarkxTrigger(t *testing.T, sp *Super, h *extHost, m extproto.Message) *Trigger {
	t.Helper()
	sp.mu.Lock()
	before := len(sp.st.Triggers)
	sp.mu.Unlock()
	receiveLarkxMessage(t, h, m)
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if len(sp.st.Triggers) == before {
		return nil
	}
	return sp.st.Triggers[len(sp.st.Triggers)-1]
}

func newActionFooterFixture(t *testing.T) (*Super, *extHost, *http.ServeMux, *[]capturedActionCall) {
	t.Helper()
	var calls []capturedActionCall
	sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MActionsDo {
			var call capturedActionCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return nil, err
			}
			if call.Name != "file_digests" { // the hub checking the files, not a call the owner asked for
				calls = append(calls, call)
			}
		}
		return extproto.ActionResult{
			Text:  "ok",
			Items: []json.RawMessage{json.RawMessage(`{"message_id":"om_action_receipt_1"}`)},
		}, nil
	})
	for _, chat := range []string{"group", "elsewhere"} {
		putLarkActionConv(t, sp, h, InboxConv{
			ID: convID(larkxID, chat), Ext: larkxID, Chat: chat, Name: chat + "群",
			Kind: chatGroup, On: true, Anyone: true, LarkPublicEpoch: 1,
		})
	}
	return sp, h, mux, &calls
}

func TestConfirmedLarkActionsUseUnifiedFooter(t *testing.T) {
	baseNow := time.Now().Truncate(time.Second)
	confirmAt := baseNow.Add(-12 * time.Second)

	cases := []struct {
		name     string
		action   string
		args     map[string]any
		setting  string
		noFooter bool
		want     string
		wantOff  bool
	}{
		{
			name:   "send_message default footer",
			action: "send_message",
			args:   map[string]any{"chat": "elsewhere", "text": "同步进度"},
			want:   "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
		},
		{
			name:   "send_images default footer",
			action: "send_images",
			args:   map[string]any{"chat": "elsewhere", "paths": "/mock/report.png"},
			want:   "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
		},
		{
			name:   "send_files default footer",
			action: "send_files",
			args:   map[string]any{"chat": "elsewhere", "paths": "/mock/report.pdf"},
			want:   "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
		},
		{
			name:   "reply_doc_comment default footer",
			action: "reply_doc_comment",
			args:   map[string]any{"account": "feishu:u1", "token": "TOK1", "feed_id": "1", "comment": "c1", "text": "已核对"},
			want:   "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
		},
		{
			name:   "edit_message default footer",
			action: "edit_message",
			args:   map[string]any{"chat": "elsewhere", "message_id": "90", "text": "更新文案"},
			want:   "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
		},
		{
			name:    "custom ExtFooter setting",
			action:  "send_message",
			args:    map[string]any{"chat": "elsewhere", "text": "自定义尾标"},
			setting: "✨ 飞书代答 · {agent} · {model} · {by} · {elapsed}",
			want:    "✨ 飞书代答 · Codex · GPT-5.4 · you · 12秒",
		},
		{
			name:    "explicit ai_footer=false omits footer",
			action:  "send_message",
			args:    map[string]any{"chat": "elsewhere", "text": "无尾标", "ai_footer": false},
			want:    "",
			wantOff: true,
		},
		{
			name:     "extension NoFooter suppresses footer",
			action:   "send_message",
			args:     map[string]any{"chat": "elsewhere", "text": "渠道禁尾标"},
			noFooter: true,
			want:     "",
			wantOff:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, h, mux, calls := newActionFooterFixture(t)
			sp.nowFn = func() time.Time { return baseNow }
			sp.mu.Lock()
			sp.st.Settings.ExtFooter = tc.setting
			sp.mu.Unlock()
			h.cat[larkxID].Contributes.Channel.NoFooter = tc.noFooter

			no, yes := false, true
			asked := receiveLarkxTrigger(t, sp, h, extproto.Message{
				ChatID: "group", ChatKind: chatGroup, ID: uuid.NewString(), Owner: &yes,
				SenderName: "示例本人", Thread: "root_1", Text: "/ai 帮我执行这个动作",
				At: confirmAt.Add(-time.Minute).Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
			})
			if asked == nil {
				t.Fatal("receive asked: expected trigger")
			}

			w := Worker{
				Name: "w-confirm", PaneID: "w-confirm:p1", InstanceID: uuid.NewString(),
				Kind: "codex", Model: "gpt-5.4", Thread: confirmThread,
				Conv: "larkx:group#root_1", ConvTrigger: asked.ID, OwnerSession: true,
			}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = &w
			sp.mu.Unlock()
			token := issueWorkerTokenForTest(t, sp, &w)

			asks := maps.Clone(tc.args)
			asks[confirmArg] = confirmAsk
			if rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": tc.action, "args": asks,
			}); rec.Code != http.StatusForbidden {
				t.Fatalf("initial %s = %d %s, want 403 needs_confirm", tc.action, rec.Code, rec.Body)
			}

			o, err := h.sendOut(confirmThread, "请确认", extproto.KindAnswer, runInfo{}, asked.ID)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				cur := h.store.out(o.Ref)
				if cur != nil && cur.State != outPending {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			settled := h.store.out(o.Ref)
			settled.State, settled.DoneAt, settled.MessageID = extproto.DeliverySent, confirmAt.Add(-5*time.Second), "sent_confirm_1"
			if err := h.store.putOut(settled); err != nil {
				t.Fatal(err)
			}
			h.setConfirmShown(settled.Conv, settled.Ref, settled.DoneAt)

			agreed := receiveLarkxTrigger(t, sp, h, extproto.Message{
				ChatID: "group", ChatKind: chatGroup, ID: uuid.NewString(), Owner: &yes,
				SenderName: "示例本人", Thread: "root_1", Text: "/ai 确认",
				At: confirmAt.Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
			})
			if agreed == nil || len(agreed.OwnerApproved) != 1 {
				t.Fatalf("receive agree: trig=%+v", agreed)
			}
			sp.mu.Lock()
			agreed.At = confirmAt
			w.ConvTrigger = agreed.ID
			sp.st.Workers[w.Name] = &w
			sp.mu.Unlock()

			rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": tc.action,
				"args":   map[string]any{confirmArg: agreed.OwnerApproved[0].ID},
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("confirmed %s = %d %s", tc.action, rec.Code, rec.Body)
			}
			if len(*calls) != 1 {
				t.Fatalf("calls = %d, want 1", len(*calls))
			}
			got := (*calls)[0]
			if got.Footer != tc.want {
				t.Fatalf("footer = %q, want %q", got.Footer, tc.want)
			}
			if tc.wantOff && got.Args["ai_footer"] != false {
				t.Fatalf("expected ai_footer=false when disabled, got args=%+v", got.Args)
			}
		})
	}
}

func TestDirectLarkActionsUseUnifiedFooter(t *testing.T) {
	baseNow := time.Now().Truncate(time.Second)
	turnAt := baseNow.Add(-25 * time.Second)

	actions := []struct {
		name string
		args map[string]any
	}{
		{"send_message", map[string]any{"chat": "elsewhere", "text": "直发消息"}},
		{"send_images", map[string]any{"chat": "elsewhere", "paths": "/mock/img.png"}},
		{"send_files", map[string]any{"chat": "elsewhere", "paths": "/mock/doc.pdf"}},
		{"reply_doc_comment", map[string]any{"account": "feishu:u1", "token": "TOK1", "feed_id": "1", "comment": "c1", "text": "评论回复"}},
		{"edit_message", map[string]any{"chat": "elsewhere", "message_id": "91", "text": "修改后的消息"}},
	}

	for _, act := range actions {
		t.Run("worker/"+act.name, func(t *testing.T) {
			sp, _, mux, calls := newActionFooterFixture(t)
			sp.nowFn = func() time.Time { return baseNow }
			w := Worker{
				Name: "w-main", PaneID: "w-main:p1", InstanceID: uuid.NewString(),
				Kind: "claude", Model: "claude-opus-4-6", Thread: mainThread,
			}
			sp.mu.Lock()
			sp.st.Workers[w.Name] = &w
			sp.mu.Unlock()
			token := issueWorkerTokenForTest(t, sp, &w)

			rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": act.name, "args": act.args,
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("direct %s = %d %s", act.name, rec.Code, rec.Body)
			}
			want := "🤖 AI 代答，仅供参考 · Claude Code · Opus 4.6"
			if len(*calls) != 1 || (*calls)[0].Footer != want {
				t.Fatalf("footer = %q, want %q (calls=%+v)", (*calls)[0].Footer, want, *calls)
			}
		})
	}

	t.Run("router direct with custom ExtFooter and elapsed", func(t *testing.T) {
		sp, _, mux, calls := newActionFooterFixture(t)
		sp.nowFn = func() time.Time { return baseNow }
		sp.mu.Lock()
		sp.st.Settings.RouterKind = "codex"
		sp.st.Settings.RouterModel = "gpt-5.4"
		sp.routerRun = &[2]string{"gpt-5.4", ""}
		sp.st.Settings.ExtFooter = "AI 规则尾标 · {agent} · {model} · {elapsed}"
		sp.routerTurn = &routerTurn{Pane: "router:p1", StartedAt: turnAt}
		sp.mu.Unlock()

		token := issueRouterTokenForTest(t, sp)
		rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
			"action": "send_message",
			"args":   map[string]any{"chat": "elsewhere", "text": "Router 直发"},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("router direct send = %d %s", rec.Code, rec.Body)
		}
		want := "AI 规则尾标 · Codex · GPT-5.4 · 25秒"
		if len(*calls) != 1 || (*calls)[0].Footer != want {
			t.Fatalf("router footer = %q, want %q", (*calls)[0].Footer, want)
		}

		// Subsequent edit_message on the sent message_id carries recorded_footer from ext_outbox.
		rec = scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
			"action": "edit_message",
			"args":   map[string]any{"chat": "elsewhere", "message_id": "om_action_receipt_1", "text": "编辑后的内容"},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("router edit_message = %d %s", rec.Code, rec.Body)
		}
		if len(*calls) != 2 || (*calls)[1].RecordedFooter != want {
			t.Fatalf("edit_message missing recorded_footer: %+v", (*calls)[1])
		}
	})

	t.Run("direct explicit ai_footer=false omits footer", func(t *testing.T) {
		sp, _, mux, calls := newActionFooterFixture(t)
		sp.nowFn = func() time.Time { return baseNow }
		token := issueRouterTokenForTest(t, sp)
		rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
			"action": "send_message",
			"args":   map[string]any{"chat": "elsewhere", "text": "本人授权无尾标", "ai_footer": false},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("direct no-footer send = %d %s", rec.Code, rec.Body)
		}
		if len(*calls) != 1 || (*calls)[0].Footer != "" || (*calls)[0].Args["ai_footer"] != false {
			t.Fatalf("unexpected call when ai_footer=false: %+v", *calls)
		}
	})

	t.Run("watch WatchNoAIFooter suppresses footer on all 5 actions (confirmed and direct)", func(t *testing.T) {
		for _, act := range actions {
			t.Run("confirmed/"+act.name, func(t *testing.T) {
				sp, h, mux, calls := newActionFooterFixture(t)
				sp.nowFn = func() time.Time { return baseNow }
				no, yes := false, true
				asked := receiveLarkxTrigger(t, sp, h, extproto.Message{
					ChatID: "group", ChatKind: chatGroup, ID: uuid.NewString(), Owner: &yes,
					SenderName: "示例本人", Thread: "root_1", Text: "/ai 按规则执行",
					At: baseNow.Add(-time.Minute).Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
				})
				if asked == nil {
					t.Fatal("receive asked: expected trigger")
				}
				sp.mu.Lock()
				asked.WatchNoAIFooter = true
				if err := sp.flushLocked(); err != nil {
					sp.mu.Unlock()
					t.Fatal(err)
				}
				w := Worker{
					Name: "w-watch-confirm", PaneID: "w-watch-confirm:p1", InstanceID: uuid.NewString(),
					Kind: "codex", Model: "gpt-5.4", Thread: confirmThread,
					Conv: "larkx:group#root_1", ConvTrigger: asked.ID, OwnerSession: true,
				}
				sp.st.Workers[w.Name] = &w
				sp.mu.Unlock()
				token := issueWorkerTokenForTest(t, sp, &w)

				asks := maps.Clone(act.args)
				asks[confirmArg] = confirmAsk
				if rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
					"action": act.name, "args": asks,
				}); rec.Code != http.StatusForbidden {
					t.Fatalf("initial %s = %d %s, want 403", act.name, rec.Code, rec.Body)
				}
				o, err := h.sendOut(confirmThread, "请确认", extproto.KindAnswer, runInfo{}, asked.ID)
				if err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(2 * time.Second)
				for time.Now().Before(deadline) {
					if cur := h.store.out(o.Ref); cur != nil && cur.State != outPending {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				settled := h.store.out(o.Ref)
				settled.State, settled.DoneAt, settled.MessageID = extproto.DeliverySent, baseNow.Add(-15*time.Second), "sent_watch_1"
				if err := h.store.putOut(settled); err != nil {
					t.Fatal(err)
				}
				h.setConfirmShown(settled.Conv, settled.Ref, settled.DoneAt)
				agreed := receiveLarkxTrigger(t, sp, h, extproto.Message{
					ChatID: "group", ChatKind: chatGroup, ID: uuid.NewString(), Owner: &yes,
					SenderName: "示例本人", Thread: "root_1", Text: "/ai 确认",
					At: baseNow.Add(-10 * time.Second).Format(time.RFC3339), OtherMention: &no, HumanSender: &yes,
				})
				if agreed == nil || len(agreed.OwnerApproved) != 1 {
					t.Fatalf("receive agree: trig=%+v", agreed)
				}
				sp.mu.Lock()
				w.ConvTrigger = agreed.ID
				sp.st.Workers[w.Name] = &w
				sp.mu.Unlock()

				rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
					"action": act.name,
					"args":   map[string]any{confirmArg: agreed.OwnerApproved[0].ID},
				})
				if rec.Code != http.StatusOK {
					t.Fatalf("confirmed %s = %d %s", act.name, rec.Code, rec.Body)
				}
				if len(*calls) != 1 || (*calls)[0].Footer != "" || (*calls)[0].Args["ai_footer"] != false {
					t.Fatalf("confirmed %s with WatchNoAIFooter=true must suppress footer and set ai_footer=false: %+v", act.name, *calls)
				}
			})

			t.Run("direct/"+act.name, func(t *testing.T) {
				sp, _, mux, calls := newActionFooterFixture(t)
				sp.nowFn = func() time.Time { return baseNow }
				sp.mu.Lock()
				trig, th := sp.prepareTriggerLocked("watch", mainThread, "watch", "规则触发", "", "", "")
				trig.WatchNoAIFooter = true
				sp.publishTriggerLocked(trig, th)
				sp.routerTurn = &routerTurn{Pane: "router:p1", StartedAt: turnAt, Triggers: []string{trig.ID}}
				sp.mu.Unlock()
				token := issueRouterTokenForTest(t, sp)

				rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
					"action": act.name, "args": act.args,
				})
				if rec.Code != http.StatusOK {
					t.Fatalf("direct %s = %d %s", act.name, rec.Code, rec.Body)
				}
				if len(*calls) != 1 || (*calls)[0].Footer != "" || (*calls)[0].Args["ai_footer"] != false {
					t.Fatalf("direct %s with WatchNoAIFooter=true must suppress footer and set ai_footer=false: %+v", act.name, *calls)
				}
			})
		}
	})
}

func TestActionFooterAntiEchoRecognizesNewAndLegacy(t *testing.T) {
	sp, h, _, _ := newActionFooterFixture(t)
	sp.mu.Lock()
	sp.st.Settings.ExtFooter = "✨ 自定义尾标 · {agent} · {model} · {elapsed}"
	sp.mu.Unlock()
	conv := convID(larkxID, "group")
	now := time.Now()
	footerTpl := h.footer()

	// Built-in fixed formats (and legacy action footers) are recognized without
	// guessing from custom templates; arbitrary prose is never mistaken for echo.
	for _, tc := range []struct {
		name     string
		text     string
		wantEcho bool
	}{
		{"new default footer with engine model elapsed", "/ai 正文\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", true},
		{"new default footer with engine and model", "/ai 正文\n\n🤖 AI 代答，仅供参考 · Claude Code · Opus 4.6", true},
		{"fallback default head", "/ai 正文\n\n🤖 AI 代答，仅供参考", true},
		{"doc echo marker exact", "/ai 正文\n\n🤖 AI 代答", true},
		{"legacy Duomu action footer", "/ai 正文\n\nAI 代发（Duomu）", true},
		{"legacy Collie action footer", "/ai 正文\n\nAI 代发（Collie）", true},
		{"quoted full footer must not be treated as echo", "/ai 引用示例\n\n> 🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", false},
		{"fenced code block footer must not be treated as echo", "/ai 代码示例\n```\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒\n```", false},
		{"model name followed by Chinese prose must not match", "/ai 请翻译下列文字\n🤖 AI 代答，仅供参考 · GPT-5 下周上线", false},
		{"model name followed by English prose must not match", "/ai 请翻译下列文字\n🤖 AI 代答，仅供参考 · GPT-5 migration plan", false},
		{"duplicate elapsed segments must not match", "/ai 计时说明\n\n🤖 AI 代答，仅供参考 · 12秒 · 12秒", false},
		{"prose starting with built-in prefix", "变更说明\n🤖 AI 代答功能下周上线", false},
		{"built-in head followed by prose segment", "/ai 说明\n\n🤖 AI 代答，仅供参考 · 周五前提交预算", false},
		{"ordinary human message", "/ai 帮我看一下今天安排", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ours, err := h.oursAt(conv, "om_"+uuid.NewString()[:8], tc.text, footerTpl, now)
			if err != nil {
				t.Fatal(err)
			}
			if ours != tc.wantEcho {
				t.Fatalf("oursAt(%q) = %v, want %v", tc.text, ours, tc.wantEcho)
			}
			docEcho := docAIEcho("c1", extproto.LarkDocReply{ID: "r1", Text: tc.text}, true, nil, footerTpl)
			if docEcho != tc.wantEcho {
				t.Fatalf("docAIEcho(%q) = %v, want %v", tc.text, docEcho, tc.wantEcho)
			}
			if strings.HasPrefix(tc.text, "/ai ") {
				no, yes := false, true
				trig := receiveLarkxTrigger(t, sp, h, extproto.Message{
					ChatID: "group", ChatKind: chatGroup, ID: "om_" + uuid.NewString()[:8],
					Owner: &yes, Thread: "root_1", Text: tc.text, At: now.Format(time.RFC3339),
					OtherMention: &no, HumanSender: &yes,
				})
				if tc.wantEcho && trig != nil {
					t.Fatalf("echo %q triggered new request %+v", tc.text, trig)
				}
				if !tc.wantEcho && trig == nil {
					t.Fatalf("human message %q should trigger a request", tc.text)
				}
			}
		})
	}

	t.Run("custom and pure-variable templates never guess echoes; only receipt ID or verbatim recorded footer matches", func(t *testing.T) {
		no, yes := false, true

		// Real human questions under custom / pure-variable templates MUST always trigger.
		for _, tpl := range []string{"{agent} 为你代答", "{agent} · {model}", "备注 · {agent}"} {
			sp.mu.Lock()
			sp.st.Settings.ExtFooter = tpl
			sp.mu.Unlock()
			for _, humanText := range []string{
				"/ai 请告诉我谁会为你代答",
				"/ai 翻译下面这句话\n\n我可以为你代答",
				"/ai 会议纪要\n周五前提交预算",
				"/ai 周五前提交预算",
				"/ai 安排\n\n备注：周五前提交预算",
				"/ai 安排\n\n备注 · 周五前提交预算",
				"/ai 变更说明\n🤖 AI 代答功能下周上线",
			} {
				if endsInAIFooter(humanText, tpl) {
					t.Fatalf("endsInAIFooter(%q, %q) = true, want false", humanText, tpl)
				}
				trig := receiveLarkxTrigger(t, sp, h, extproto.Message{
					ChatID: "group", ChatKind: chatGroup, ID: "om_human_" + uuid.NewString()[:8],
					Owner: &yes, Thread: "root_1", Text: humanText, At: now.Format(time.RFC3339),
					OtherMention: &no, HumanSender: &yes,
				})
				if trig == nil {
					t.Fatalf("human question %q was wrongly dropped as echo under %q", humanText, tpl)
				}
			}
		}

		// P1-1: Never match by last-line footer alone!
		// Even if an unrelated sent message in the same chat had Footer="Codex"
		// (template "{agent}"), a user message "/ai 推荐哪个\nCodex" with a
		// different message_id MUST trigger normally.
		sp.mu.Lock()
		sp.st.Settings.ExtFooter = "{agent}"
		sp.mu.Unlock()
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_unrelated_codex", Conv: conv, Kind: extproto.KindAnswer,
			Text: "旧消息\n\nCodex", Footer: "Codex", MessageID: "om_old_codex",
			State: extproto.DeliverySent, At: now.Add(-time.Minute), DoneAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if ours, err := h.oursAt(conv, "om_new_question", "/ai 推荐哪个\nCodex", "{agent}", now); err != nil || ours {
			t.Fatalf("unrelated outbox footer swallowed new question: (%v, %v)", ours, err)
		}
		trigCodex := receiveLarkxTrigger(t, sp, h, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_new_question",
			Owner: &yes, Thread: "root_1", Text: "/ai 推荐哪个\nCodex", At: now.Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})
		if trigCodex == nil {
			t.Fatal("/ai 推荐哪个\\nCodex must trigger")
		}

		// When BOTH incoming message and outbox row have non-empty DIFFERENT IDs,
		// release immediately even if text+built-in footer is identical.
		sameBuiltin := "/ai 重复发送测试\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒"
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_same_builtin_id", Conv: conv, Kind: extproto.KindAnswer,
			Text: sameBuiltin, Footer: "🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒",
			MessageID: "om_sent_builtin_1", State: extproto.DeliverySent,
			At: now.Add(-30 * time.Second), DoneAt: now.Add(-30 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if ours, err := h.oursAt(conv, "om_sent_builtin_1", sameBuiltin, defaultFooter, now); err != nil || !ours {
			t.Fatalf("matching message_id must be recognized as ours: (%v, %v)", ours, err)
		}
		if ours, err := h.oursAt(conv, "om_different_id_2", sameBuiltin, defaultFooter, now); err != nil || ours {
			t.Fatalf("different message_id must NOT be swallowed even with identical text: (%v, %v)", ours, err)
		}

		// When outbox row has NO message_id yet, ONLY whole-message verbatim match
		// (body + footer) matches — never a different body sharing the same last line.
		varTpl := "{agent} 为你代答"
		sp.mu.Lock()
		sp.st.Settings.ExtFooter = varTpl
		sp.mu.Unlock()
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_no_id_whole_msg", Conv: conv, Kind: extproto.KindAnswer,
			Text: "旧消息\n\nCodex 为你代答", Footer: "Codex 为你代答", State: extproto.DeliverySent,
			At: now.Add(-time.Minute), DoneAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if ours, err := h.oursAt(conv, "om_unrecorded_id", "旧消息\nCodex 为你代答", varTpl, now); err != nil || !ours {
			t.Fatalf("oursAt with whole-message verbatim match (no outbox ID) = (%v, %v), want (true, nil)", ours, err)
		}
		if ours, err := h.oursAt(conv, "om_diff_body_same_last", "完全不同的正文\n\nCodex 为你代答", varTpl, now); err != nil || ours {
			t.Fatalf("oursAt must NOT match different body sharing only last line: (%v, %v)", ours, err)
		}

		// Non-owner doc comments must NEVER be filtered out as our own echo, and
		// owner doc comments with real questions must also trigger.
		for _, tc := range []struct {
			name  string
			owner bool
			text  string
			want  bool
		}{
			{"other person prose ending in phrase", false, "/ai 翻译下面这句话\n\n我可以为你代答", false},
			{"other person quoting custom footer", false, "/ai 请核对这段\n\nCodex 为你代答", false},
			{"other person quoting built-in footer", false, "/ai 请核对这段\n\n🤖 AI 代答，仅供参考 · Codex", false},
			{"owner question asking who replies", true, "/ai 请告诉我谁会为你代答", false},
			{"owner translation ending in phrase", true, "/ai 翻译下面这句话\n\n我可以为你代答", false},
			{"owner built-in echo", true, "已处理\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", true},
		} {
			if got := docAIEcho("c1", extproto.LarkDocReply{ID: "r_" + tc.name, Text: tc.text}, tc.owner, nil, varTpl); got != tc.want {
				t.Fatalf("docAIEcho(%s) = %v, want %v", tc.name, got, tc.want)
			}
		}

		// End-to-end docCandidates: non-owner comment, owner questions, and
		// different-ID reply sharing only last line trigger normally; confirmed
		// receipt ID and whole-message no-ID match are skipped.
		docConv := InboxConv{
			ID: convID(larkxID, "doc:token_echo"), Ext: larkxID, Chat: "doc:token_echo", Kind: "doc",
			On: true, Anyone: true, Handler: handlerAgent,
			Doc:   &extproto.LarkDocSource{Account: "larkx:u_owner", URL: "https://example.invalid/docx/token_echo"},
			DocAI: &larkDocWatch{Target: extproto.LarkDocTarget{Kind: "docx", Token: "token_echo"}},
		}
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_doc_receipt", Conv: docConv.ID, Kind: extproto.KindAnswer,
			Text: "机器人回复\n\nCodex 为你代答", Footer: "Codex 为你代答", MessageID: "r_receipt_1",
			DocReply: &larkDocReplyRoute{Comment: "c1"}, State: extproto.DeliverySent,
			At: now.Add(-time.Minute), DoneAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_doc_no_id", Conv: docConv.ID, Kind: extproto.KindAnswer,
			Text: "/ai 回灌整条\n\nCodex 为你代答", Footer: "Codex 为你代答",
			DocReply: &larkDocReplyRoute{Comment: "c1"}, State: extproto.DeliverySent,
			At: now.Add(-time.Minute), DoneAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		fresh := now.Unix()
		unseen := map[docFloorKey]struct{}{
			{comment: "c1", reply: "r_other_1"}:   {},
			{comment: "c1", reply: "r_owner_q1"}:  {},
			{comment: "c1", reply: "r_owner_q2"}:  {},
			{comment: "c1", reply: "r_receipt_1"}: {},
			{comment: "c1", reply: "r_whole_msg"}: {},
			{comment: "c1", reply: "r_last_only"}: {},
		}
		res := extproto.LarkDocResult{
			Target: &docConv.DocAI.Target,
			Comments: []extproto.LarkDocComment{{
				ID: "c1",
				Replies: []extproto.LarkDocReply{
					{ID: "r_other_1", AuthorID: "u_other", Author: "同事", Text: "/ai 翻译下面这句话\n\n我可以为你代答", At: fresh},
					{ID: "r_owner_q1", AuthorID: "u_owner", Author: "本人", Text: "/ai 请告诉我谁会为你代答", At: fresh + 1},
					{ID: "r_owner_q2", AuthorID: "u_owner", Author: "本人", Text: "/ai 翻译下面这句话\n\n我可以为你代答", At: fresh + 2},
					{ID: "r_receipt_1", AuthorID: "u_owner", Author: "本人", Text: "/ai 任意内容", At: fresh + 3},
					{ID: "r_whole_msg", AuthorID: "u_owner", Author: "本人", Text: "/ai 回灌整条\n\nCodex 为你代答", At: fresh + 4},
					{ID: "r_last_only", AuthorID: "u_owner", Author: "本人", Text: "/ai 新问题\n\nCodex 为你代答", At: fresh + 5},
				},
			}},
		}
		cands, _, err := h.docCandidates(docConv, res, unseen, now.Add(-time.Minute), "")
		if err != nil {
			t.Fatalf("docCandidates: %v", err)
		}
		if len(cands) != 4 {
			t.Fatalf("docCandidates returned %d candidates (%+v), want 4 (3 questions + last-line-only, excluding receipt & whole-msg match)", len(cands), cands)
		}
	})

	t.Run("action receipt message_id prevents self-reply even with no footer or placeholder-only template", func(t *testing.T) {
		sp2, h2, mux2, _ := newActionFooterFixture(t)
		sp2.mu.Lock()
		sp2.st.Settings.ExtFooter = "{agent}"
		sp2.mu.Unlock()
		token := issueRouterTokenForTest(t, sp2)
		rec := scopedCall(mux2, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
			"action": "send_message",
			"args":   map[string]any{"chat": "group", "text": "/ai hello", "ai_footer": false},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("send_message = %d %s", rec.Code, rec.Body)
		}
		no, yes := false, true
		trig := receiveLarkxTrigger(t, sp2, h2, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_action_receipt_1",
			Owner: &yes, Thread: "root_1", Text: "/ai hello", At: time.Now().Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})
		if trig != nil {
			t.Fatalf("backfilled action receipt message_id wrongly triggered self-reply: %+v", trig)
		}
	})
}

func TestInboxAIFooterUsesUnifiedRenderer(t *testing.T) {
	sp, h, _, _ := newActionFooterFixture(t)
	conv := InboxConv{ID: convID(larkxID, "group"), Ext: larkxID, Chat: "group"}

	gotDefault := h.inboxAIFooter(conv, runInfo{Agent: "Codex", Model: "GPT-5.4"})
	wantDefault := "🤖 AI 代答，仅供参考 · Codex · GPT-5.4"
	if gotDefault != wantDefault {
		t.Fatalf("inboxAIFooter default = %q, want %q", gotDefault, wantDefault)
	}

	gotUnknown := h.inboxAIFooter(conv, runInfo{})
	wantUnknown := "🤖 AI 代答，仅供参考"
	if gotUnknown != wantUnknown {
		t.Fatalf("inboxAIFooter unknown = %q, want %q", gotUnknown, wantUnknown)
	}

	sp.mu.Lock()
	sp.st.Settings.ExtFooter = "AI 定制 · {agent} · {model} · {by}"
	sp.mu.Unlock()
	gotCustom := h.inboxAIFooter(conv, runInfo{Agent: "Claude Code"})
	if gotCustom != "AI 定制 · Claude Code · 你" {
		t.Fatalf("inboxAIFooter custom = %q", gotCustom)
	}

	// Preserve exact custom separator spacing ("{agent}|{model}" -> "Codex|GPT-5.4",
	// not "Codex | GPT-5.4") and drop only the separator adjacent to missing values.
	sp.mu.Lock()
	sp.st.Settings.ExtFooter = "{agent}|{model}"
	sp.mu.Unlock()
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex", Model: "GPT-5.4"}); got != "Codex|GPT-5.4" {
		t.Fatalf("inboxAIFooter pipe = %q, want %q", got, "Codex|GPT-5.4")
	}
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex"}); got != "Codex" {
		t.Fatalf("inboxAIFooter pipe missing model = %q, want %q", got, "Codex")
	}
	if got := h.inboxAIFooter(conv, runInfo{Model: "GPT-5.4"}); got != "GPT-5.4" {
		t.Fatalf("inboxAIFooter pipe missing agent = %q, want %q", got, "GPT-5.4")
	}

	// Mixed separators ("{agent}|{effort} · {model}") must drop only the separator
	// adjacent to the omitted segment without leaving "Codex| · GPT".
	sp.mu.Lock()
	sp.st.Settings.ExtFooter = "{agent}|{effort} · {model}"
	sp.mu.Unlock()
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex", Model: "GPT"}); got != "Codex · GPT" {
		t.Fatalf("inboxAIFooter mixed sep missing effort = %q, want %q", got, "Codex · GPT")
	}
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex", Effort: "high", Model: "GPT"}); got != "Codex|high · GPT" {
		t.Fatalf("inboxAIFooter mixed sep all present = %q, want %q", got, "Codex|high · GPT")
	}
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex", Effort: "high"}); got != "Codex|high" {
		t.Fatalf("inboxAIFooter mixed sep missing model = %q, want %q", got, "Codex|high")
	}
	if got := h.inboxAIFooter(conv, runInfo{Effort: "high", Model: "GPT"}); got != "high · GPT" {
		t.Fatalf("inboxAIFooter mixed sep missing agent = %q, want %q", got, "high · GPT")
	}

	// Preserve intentional double spaces inside user templates verbatim.
	sp.mu.Lock()
	sp.st.Settings.ExtFooter = "AI  定制  {agent}  {model}"
	sp.mu.Unlock()
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex", Model: "GPT-5.4"}); got != "AI  定制  Codex  GPT-5.4" {
		t.Fatalf("inboxAIFooter double space = %q, want %q", got, "AI  定制  Codex  GPT-5.4")
	}
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex"}); got != "AI  定制  Codex" {
		t.Fatalf("inboxAIFooter double space missing tail = %q, want %q", got, "AI  定制  Codex")
	}

	h.cat[larkxID].Contributes.Channel.NoFooter = true
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex"}); got != "" {
		t.Fatalf("inboxAIFooter with NoFooter = %q, want empty", got)
	}
}

func TestActionInFlightEchoHoldAndReconcile(t *testing.T) {
	no, yes := false, true
	triggerCount := func(sp *Super) int {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return len(sp.st.Triggers)
	}
	waitTriggers := func(t *testing.T, sp *Super, want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if triggerCount(sp) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("trigger count = %d, want %d", triggerCount(sp), want)
	}

	// 1: Full 3x2 matrix through the REAL channel.receive (h.received with Owner=&yes,
	// never Mine=true) using real Feishu POST "> " quoted footer formatting:
	//   (default_footer / custom_footer / footer_disabled) x (receipt_first / echo_first)
	// Also verifies human hand-typed identical POST (different ID -> triggers) and
	// human hand-typed different message while RPC is in flight (immediate trigger, 0 hold).
	for _, mode := range []struct {
		name      string
		extFooter string
		noFooter  bool
	}{
		{name: "default_footer", extFooter: defaultFooter},
		{name: "custom_footer", extFooter: "{agent} 为你代答"},
		{name: "footer_disabled", extFooter: defaultFooter, noFooter: true},
	} {
		for _, order := range []string{"receipt_first", "echo_first"} {
			t.Run(mode.name+"/"+order, func(t *testing.T) {
				rpcStarted := make(chan struct{}, 1)
				rpcRelease := make(chan struct{})
				var capturedFooter string
				var capturedMu sync.Mutex
				sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					if method == extproto.MActionsDo {
						var call extproto.ActionsDo
						if err := json.Unmarshal(raw, &call); err != nil {
							return nil, err
						}
						capturedMu.Lock()
						capturedFooter = call.Footer
						capturedMu.Unlock()
						rpcStarted <- struct{}{}
						if order == "echo_first" {
							<-rpcRelease
						}
						return extproto.ActionResult{
							Text:  "已发送",
							Items: []json.RawMessage{json.RawMessage(`{"message_id":"om_real_recv_1"}`)},
						}, nil
					}
					return extproto.ActionResult{}, nil
				})
				sp.mu.Lock()
				sp.st.Settings.ExtFooter = mode.extFooter
				sp.st.Settings.RouterKind = "codex"
				sp.mu.Unlock()
				token := issueRouterTokenForTest(t, sp)

				bodyText := "/ai 真实入口验证"
				args := map[string]any{"chat": "group", "text": bodyText}
				if mode.noFooter {
					args["ai_footer"] = false
				}

				done := make(chan int, 1)
				go func() {
					rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
						"action": "send_message", "args": args,
					})
					done <- rec.Code
				}()
				<-rpcStarted

				capturedMu.Lock()
				f := capturedFooter
				capturedMu.Unlock()
				if mode.noFooter && f != "" {
					t.Fatalf("footer_disabled rendered non-empty footer %q", f)
				}
				if !mode.noFooter && f == "" {
					t.Fatalf("%s rendered empty footer", mode.name)
				}
				// Real Feishu POST read-back puts "> " before each footer line.
				postEchoText := bodyText
				if f != "" {
					postEchoText = bodyText + "\n> " + f
				}

				if order == "receipt_first" {
					if code := <-done; code != http.StatusOK {
						t.Fatalf("send_message status = %d", code)
					}
					// Bot echo via real channel.receive (Owner=&yes, Mine=false) -> 0 triggers!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_real_recv_1", Owner: &yes,
						Thread: "root_1", Text: postEchoText, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 0 {
						t.Fatalf("%s/%s: bot echo via channel.receive triggered %d time(s)", mode.name, order, got)
					}
					// Human hand-typed exact same text with different message_id -> MUST trigger!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_human_same_after", Owner: &yes,
						Thread: "root_1", Text: postEchoText, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 1 {
						t.Fatalf("%s/%s: human identical message triggers = %d, want 1", mode.name, order, got)
					}
				} else {
					// While RPC is in flight:
					// (a) Human hand-typed DIFFERENT message -> triggers IMMEDIATELY without waiting!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_human_diff", Owner: &yes,
						Thread: "root_1", Text: "/ai 本人手打不同内容", At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 1 {
						t.Fatalf("%s/%s: human different message was wrongly held (triggers=%d, want 1)", mode.name, order, got)
					}

					// (b) Bot's own POST echo (with "> " footer) arrives BEFORE receipt -> held!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_real_recv_1", Owner: &yes,
						Thread: "root_1", Text: postEchoText, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 1 {
						t.Fatalf("%s/%s: early bot echo should be held, got %d triggers", mode.name, order, got)
					}

					// (c) Human hand-typed EXACT SAME POST text (different ID) arrives while in flight -> held briefly!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_human_same_inflight", Owner: &yes,
						Thread: "root_1", Text: postEchoText, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 1 {
						t.Fatalf("%s/%s: identical message should be held until receipt, got %d triggers", mode.name, order, got)
					}

					// Receipt returns om_real_recv_1 -> om_real_recv_1 suppressed, om_human_same_inflight released!
					close(rpcRelease)
					if code := <-done; code != http.StatusOK {
						t.Fatalf("send_message status = %d", code)
					}
					waitTriggers(t, sp, 2)
					sp.mu.Lock()
					refs := []string{sp.st.Triggers[0].Ref, sp.st.Triggers[1].Ref}
					sp.mu.Unlock()
					if refs[0] != "om_human_diff" || refs[1] != "om_human_same_inflight" {
						t.Fatalf("%s/%s: trigger refs = %v, want [om_human_diff om_human_same_inflight]", mode.name, order, refs)
					}
				}
			})
		}
	}

	// 2: Two concurrent identical sends — echoes arrive out-of-order via channel.receive before receipts;
	// first receipt reconciles its own ID while second echo stays held until second receipt.
	t.Run("two_concurrent_sends", func(t *testing.T) {
		var mu sync.Mutex
		callIdx := 0
		started := []chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)}
		release := []chan struct{}{make(chan struct{}), make(chan struct{})}
		mids := []string{"om_conc_1", "om_conc_2"}

		sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == extproto.MActionsDo {
				mu.Lock()
				idx := callIdx
				callIdx++
				mu.Unlock()
				started[idx] <- struct{}{}
				<-release[idx]
				return extproto.ActionResult{
					Text:  "已发送",
					Items: []json.RawMessage{json.RawMessage(`{"message_id":"` + mids[idx] + `"}`)},
				}, nil
			}
			return extproto.ActionResult{}, nil
		})
		token := issueRouterTokenForTest(t, sp)

		done := make(chan int, 2)
		for range 2 {
			go func() {
				rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
					"action": "send_message",
					"args":   map[string]any{"chat": "group", "text": "/ai 并发同文", "ai_footer": false},
				})
				done <- rec.Code
			}()
		}
		<-started[0]
		<-started[1]

		// Both echoes arrive out of order while both RPCs are in flight.
		for _, mid := range []string{"om_conc_2", "om_conc_1"} {
			receiveLarkxMessage(t, h, extproto.Message{
				ChatID: "group", ChatKind: chatGroup, ID: mid, Owner: &yes,
				Thread: "root_1", Text: "/ai 并发同文", At: time.Now().Format(time.RFC3339),
				OtherMention: &no, HumanSender: &yes,
			})
		}
		if got := triggerCount(sp); got != 0 {
			t.Fatalf("both echoes should be held, got %d triggers", got)
		}

		// First RPC returns om_conc_1 -> om_conc_1 reconciled, om_conc_2 MUST stay held!
		close(release[0])
		if code := <-done; code != http.StatusOK {
			t.Fatalf("first send status = %d", code)
		}
		if got := triggerCount(sp); got != 0 {
			t.Fatalf("second echo released prematurely while second send still in flight: %d triggers", got)
		}

		// Second RPC returns om_conc_2 -> om_conc_2 reconciled -> still 0 triggers!
		close(release[1])
		if code := <-done; code != http.StatusOK {
			t.Fatalf("second send status = %d", code)
		}
		if got := triggerCount(sp); got != 0 {
			t.Fatalf("both concurrent sends reconciled should produce 0 triggers, got %d", got)
		}
	})

	// 3: Receipt lost (RPC returns ok without message_id or fails) -> held message released immediately!
	for _, tc := range []struct {
		name string
		res  extproto.ActionResult
		err  error
	}{
		{"receipt_missing_message_id", extproto.ActionResult{Text: "已发送"}, nil},
		{"receipt_rpc_error", extproto.ActionResult{}, errors.New("network lost")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpcStarted := make(chan struct{}, 1)
			rpcRelease := make(chan struct{})
			sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method == extproto.MActionsDo {
					rpcStarted <- struct{}{}
					<-rpcRelease
					return tc.res, tc.err
				}
				return extproto.ActionResult{}, nil
			})
			token := issueRouterTokenForTest(t, sp)

			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
					"action": "send_message",
					"args":   map[string]any{"chat": "group", "text": "/ai 回执丢失", "ai_footer": false},
				})
			}()
			<-rpcStarted

			receiveLarkxMessage(t, h, extproto.Message{
				ChatID: "group", ChatKind: chatGroup, ID: "om_lost_1", Owner: &yes,
				Thread: "root_1", Text: "/ai 回执丢失", At: time.Now().Format(time.RFC3339),
				OtherMention: &no, HumanSender: &yes,
			})
			if got := triggerCount(sp); got != 0 {
				t.Fatalf("expected hold before receipt settles, got %d triggers", got)
			}
			close(rpcRelease)
			<-done
			waitTriggers(t, sp, 1)
		})
	}

	// 4: Receipt timeout (stalled RPC exceeds bounded hold duration) -> released automatically, never lost!
	t.Run("receipt_timeout_releases_held_message", func(t *testing.T) {
		rpcStarted := make(chan struct{}, 1)
		rpcRelease := make(chan struct{})
		defer close(rpcRelease)
		sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == extproto.MActionsDo {
				rpcStarted <- struct{}{}
				<-rpcRelease
				return extproto.ActionResult{
					Text:  "已发送",
					Items: []json.RawMessage{json.RawMessage(`{"message_id":"om_late_receipt"}`)},
				}, nil
			}
			return extproto.ActionResult{}, nil
		})
		h.actionHoldTimeout = 120 * time.Millisecond
		token := issueRouterTokenForTest(t, sp)

		go func() {
			_ = scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": "send_message",
				"args":   map[string]any{"chat": "group", "text": "/ai 回执超时", "ai_footer": false},
			})
		}()
		<-rpcStarted

		receiveLarkxMessage(t, h, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_timeout_1", Owner: &yes,
			Thread: "root_1", Text: "/ai 回执超时", At: time.Now().Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})
		if got := triggerCount(sp); got != 0 {
			t.Fatalf("expected hold before timeout, got %d triggers", got)
		}
		waitTriggers(t, sp, 1)
	})

	// 4b: Duplicate delivery of the same message_id must NOT reset the hold timer.
	t.Run("duplicate_delivery_does_not_extend_hold_timer", func(t *testing.T) {
		rpcStarted := make(chan struct{}, 1)
		rpcRelease := make(chan struct{})
		defer close(rpcRelease)
		sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == extproto.MActionsDo {
				rpcStarted <- struct{}{}
				<-rpcRelease
				return extproto.ActionResult{Text: "已发送"}, nil
			}
			return extproto.ActionResult{}, nil
		})
		h.actionHoldTimeout = 250 * time.Millisecond
		token := issueRouterTokenForTest(t, sp)

		go func() {
			_ = scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": "send_message",
				"args":   map[string]any{"chat": "group", "text": "/ai 重复投递不延期", "ai_footer": false},
			})
		}()
		<-rpcStarted

		firstAt := time.Now()
		receiveLarkxMessage(t, h, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_dup_timer", Owner: &yes,
			Thread: "root_1", Text: "/ai 重复投递不延期", At: firstAt.Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})
		holdKey := convID(larkxID, "group") + ":om_dup_timer"
		h.actionEchoMu.Lock()
		firstHeld := h.heldActionEchoes[holdKey]
		h.actionEchoMu.Unlock()
		if firstHeld == nil {
			t.Fatal("expected initial hold entry")
		}
		firstHeldAt := firstHeld.heldAt
		firstTimer := firstHeld.timer

		for range 3 {
			time.Sleep(25 * time.Millisecond)
			receiveLarkxMessage(t, h, extproto.Message{
				ChatID: "group", ChatKind: chatGroup, ID: "om_dup_timer", Owner: &yes,
				Thread: "root_1", Text: "/ai 重复投递不延期", At: firstAt.Format(time.RFC3339),
				OtherMention: &no, HumanSender: &yes,
			})
			h.actionEchoMu.Lock()
			cur := h.heldActionEchoes[holdKey]
			h.actionEchoMu.Unlock()
			if cur != nil && (cur != firstHeld || cur.timer != firstTimer || !cur.heldAt.Equal(firstHeldAt)) {
				t.Fatalf("duplicate delivery replaced hold timer/heldAt: cur=%p first=%p", cur, firstHeld)
			}
		}
		waitTriggers(t, sp, 1)
	})

	// 4c: If replay fails to commit to SQLite, keep the hold row so retry/recovery never drops the message.
	t.Run("replay_failure_preserves_hold_for_retry", func(t *testing.T) {
		rpcStarted := make(chan struct{}, 1)
		rpcRelease := make(chan struct{})
		sp, h, _, mux, _ := newContextAPITestEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == extproto.MActionsDo {
				rpcStarted <- struct{}{}
				<-rpcRelease
				return extproto.ActionResult{}, errors.New("network lost")
			}
			return extproto.ActionResult{}, nil
		})
		token := issueRouterTokenForTest(t, sp)

		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": "send_message",
				"args":   map[string]any{"chat": "group", "text": "/ai 回放失败保留重试", "ai_footer": false},
			})
		}()
		<-rpcStarted

		receiveLarkxMessage(t, h, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_replay_fail_1", Owner: &yes,
			Thread: "root_1", Text: "/ai 回放失败保留重试", At: time.Now().Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})

		// Inject a transient DB write failure during trigger insertion before receipt settles.
		if _, err := sp.db.Exec(`CREATE TRIGGER fail_replay_trigger BEFORE INSERT ON triggers BEGIN SELECT RAISE(ABORT, 'transient write failure'); END`); err != nil {
			t.Fatal(err)
		}
		close(rpcRelease)
		<-done

		if got := triggerCount(sp); got != 0 {
			t.Fatalf("failed replay should not publish trigger, got %d", got)
		}
		var kept int
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_action_echo_holds`).Scan(&kept); err != nil || kept != 1 {
			t.Fatalf("hold row must be preserved on replay failure: count=%d err=%v", kept, err)
		}

		// Clear transient failure and retry via recoverActionEchoHolds -> succeeds and deletes hold row.
		if _, err := sp.db.Exec(`DROP TRIGGER fail_replay_trigger`); err != nil {
			t.Fatal(err)
		}
		h.recoverActionEchoHolds()
		if got := triggerCount(sp); got != 1 {
			t.Fatalf("retried recovery trigger count = %d, want 1", got)
		}
		if err := sp.db.QueryRow(`SELECT COUNT(*) FROM ext_action_echo_holds`).Scan(&kept); err != nil || kept != 0 {
			t.Fatalf("hold row should be deleted after successful retry: count=%d err=%v", kept, err)
		}
	})

	// 5: Process restart while message is held in SQLite -> recovered on startup and never lost!
	t.Run("restart_recovers_persisted_hold", func(t *testing.T) {
		home := t.TempDir()

		// Process 1: holds two incoming messages via channel.receive (Owner=&yes) while
		// send is in flight, persists receipt for om_restart_echo only, then "crashes".
		sp1, err := newSuper(nil, home)
		if err != nil {
			t.Fatal(err)
		}
		h1 := newExtHost(nil, sp1, home)
		man1 := h1.cat[larkxID]
		r1 := &extRun{h: h1, man: man1, proc: extProcState{State: extRunning}}
		h1.mu.Lock()
		h1.runs[larkxID] = r1
		h1.mu.Unlock()

		if h1.beginActionSend(larkxID, "send_message", "ref_crash_1", map[string]any{
			"chat": "group", "text": "/ai 重启恢复测试",
		}, "") == nil {
			t.Fatal("expected in-flight send registration")
		}
		receiveLarkxMessage(t, h1, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_restart_1", Owner: &yes,
			Thread: "root_1", Text: "/ai 重启恢复测试", At: time.Now().Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})
		receiveLarkxMessage(t, h1, extproto.Message{
			ChatID: "group", ChatKind: chatGroup, ID: "om_restart_echo", Owner: &yes,
			Thread: "root_1", Text: "/ai 重启恢复测试", At: time.Now().Format(time.RFC3339),
			OtherMention: &no, HumanSender: &yes,
		})
		// Simulate receipt persisted for om_restart_echo right before crash.
		if err := h1.store.putOut(&OutboxItem{
			Ref: "ref_crash_echo", Conv: convID(larkxID, "group"), Kind: extproto.KindPush,
			Text: "/ai 重启恢复测试", MessageID: "om_restart_echo", State: extproto.DeliverySent,
			At: time.Now(), DoneAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if got := triggerCount(sp1); got != 0 {
			t.Fatalf("process 1 should still hold messages, got %d triggers", got)
		}
		// Simulate abrupt exit: stop timers without clearing persisted SQLite holds.
		h1.stopActionEchoTimers()
		_ = sp1.db.Close()

		// Process 2: opens the same SQLite DB -> recoverActionEchoHolds replays both:
		// om_restart_echo reconciles by MessageID (0 triggers), om_restart_1 triggers!
		sp2, err := newSuper(nil, home)
		if err != nil {
			t.Fatal(err)
		}
		defer sp2.db.Close()
		h2 := newExtHost(nil, sp2, home)
		defer h2.stopActionEchoTimers()

		if got := triggerCount(sp2); got != 1 {
			t.Fatalf("restarted process recovered %d triggers, want 1", got)
		}
		if sp2.st.Triggers[0].Ref != "om_restart_1" {
			t.Fatalf("recovered trigger ref = %q, want om_restart_1", sp2.st.Triggers[0].Ref)
		}
		var remaining int
		if err := sp2.db.QueryRow(`SELECT COUNT(*) FROM ext_action_echo_holds`).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("remaining holds after recovery = %d (err=%v), want 0", remaining, err)
		}
	})
}

func TestDocCommentActionReceiptAndInFlightEcho(t *testing.T) {
	triggerCount := func(sp *Super) int {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return len(sp.st.Triggers)
	}
	waitTriggers := func(t *testing.T, sp *Super, want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if triggerCount(sp) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("trigger count = %d, want %d", triggerCount(sp), want)
	}
	setupDocEnv := func(t *testing.T, handler func(context.Context, string, json.RawMessage) (any, error)) (*Super, *extHost, *http.ServeMux, InboxConv, time.Time) {
		t.Helper()
		sp, h, _, mux, _ := newContextAPITestEnv(t, handler)
		r := h.run(larkxID)
		if r == nil {
			t.Fatal("missing larkx run")
		}
		man := r.man
		if !man.has(capLarkDoc) {
			man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capLarkDoc)
		}
		if !man.has(capLarkDocAI) {
			man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capLarkDocAI)
		}
		baseAt := time.Now().Add(-2 * time.Minute)
		notice := fixtureLarkDoc(baseAt)
		if err := h.receiveLarkDocNotice(notice); err != nil {
			t.Fatal(err)
		}
		c, ok := h.store.conv(convID(larkxID, notice.ChatID))
		if !ok || c.Doc == nil {
			t.Fatal("missing fixture doc conv")
		}
		r.mu.Lock()
		r.status.AccountID = c.Doc.Account
		r.mu.Unlock()

		// Enable DocAI in full-comment mode (DocAIAll=true) so ANY owner reply
		// without echo suppression would self-trigger.
		allOn := true
		on := true
		snap := fixtureSnapshot()
		snap.Comments = []extproto.LarkDocComment{{
			ID:    "comment_1",
			Quote: "批注原文",
			Replies: []extproto.LarkDocReply{
				docFloor("r_base", "1001", "历史楼层", baseAt),
			},
		}}
		if err := h.fileDocSnapshotWithSettings(c, snap, baseAt, "", true, &docAISettings{On: &on, All: &allOn}); err != nil {
			t.Fatal(err)
		}
		c, _ = h.store.conv(c.ID)
		if c.DocAI == nil || !c.DocAIAll {
			t.Fatalf("expected DocAIAll enabled, got %+v", c)
		}
		return sp, h, mux, c, baseAt
	}

	footerModes := []struct {
		name      string
		customTpl string
		noFooter  bool
	}{
		{name: "default_footer"},
		{name: "custom_footer", customTpl: "{agent} 为你代答"},
		{name: "footer_disabled", noFooter: true},
	}

	for _, mode := range footerModes {
		for _, order := range []string{"receipt_first", "echo_first"} {
			t.Run(mode.name+"/"+order, func(t *testing.T) {
				rpcStarted := make(chan struct{}, 1)
				rpcRelease := make(chan struct{})
				var capturedFooter string
				var capturedMu sync.Mutex

				sp, h, mux, c, baseAt := setupDocEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
					if method == extproto.MActionsDo {
						var call extproto.ActionsDo
						if err := json.Unmarshal(raw, &call); err != nil {
							return nil, err
						}
						capturedMu.Lock()
						capturedFooter = call.Footer
						capturedMu.Unlock()
						rpcStarted <- struct{}{}
						if order == "echo_first" {
							<-rpcRelease
						}
						replyText := "好的，已记录结论"
						if call.Footer != "" {
							replyText += "\n\n" + call.Footer
						}
						item, _ := json.Marshal(map[string]any{
							"status": "ok",
							"reply": map[string]any{
								"id":     "r_bot_sent",
								"text":   replyText,
								"author": "示例成员",
								"mine":   true,
							},
						})
						return extproto.ActionResult{
							Text:  "已回复文档评论 comment_1",
							Items: []json.RawMessage{item},
						}, nil
					}
					return extproto.ActionResult{}, nil
				})
				if mode.customTpl != "" {
					sp.mu.Lock()
					sp.st.Settings.ExtFooter = mode.customTpl
					sp.mu.Unlock()
				}
				token := issueRouterTokenForTest(t, sp)

				args := map[string]any{
					"account": c.Doc.Account,
					"token":   c.Doc.Token,
					"feed_id": c.Doc.FeedID,
					"comment": "comment_1",
					"text":    "好的，已记录结论",
				}
				if mode.noFooter {
					args["ai_footer"] = false
				}

				type httpRes struct {
					code int
					body string
				}
				done := make(chan httpRes, 1)
				go func() {
					rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
						"action": "reply_doc_comment",
						"args":   args,
					})
					done <- httpRes{code: rec.Code, body: rec.Body.String()}
				}()
				select {
				case <-rpcStarted:
				case res := <-done:
					t.Fatalf("reply_doc_comment exited before RPC: status=%d body=%s", res.code, res.body)
				}

				capturedMu.Lock()
				sentText := "好的，已记录结论"
				if capturedFooter != "" {
					sentText += "\n\n" + capturedFooter
				}
				capturedMu.Unlock()
				if mode.noFooter && capturedFooter != "" {
					t.Fatalf("footer_disabled should not pass footer, got %q", capturedFooter)
				}
				if !mode.noFooter && capturedFooter == "" {
					t.Fatalf("%s should render non-empty footer", mode.name)
				}

				fresh := time.Now().Add(2 * time.Second)
				makeSnap := func(replies ...extproto.LarkDocReply) extproto.LarkDocResult {
					s := fixtureSnapshot()
					all := append([]extproto.LarkDocReply{docFloor("r_base", "1001", "历史楼层", baseAt)}, replies...)
					s.Comments = []extproto.LarkDocComment{{ID: "comment_1", Quote: "批注原文", Replies: all}}
					return s
				}

				if order == "receipt_first" {
					if res := <-done; res.code != http.StatusOK {
						t.Fatalf("reply_doc_comment status = %d body = %s", res.code, res.body)
					}
					// Snapshot containing our own reply arrives AFTER receipt -> must NOT self-trigger!
					if err := h.fileDocSnapshot(c, makeSnap(docFloor("r_bot_sent", "1001", sentText, fresh)), baseAt, "", false); err != nil {
						t.Fatal(err)
					}
					if got := triggerCount(sp); got != 0 {
						t.Fatalf("%s/%s: own doc reply self-triggered (%d triggers)", mode.name, order, got)
					}
					// A human reply with the exact same text and a DIFFERENT reply.id MUST trigger!
					if err := h.fileDocSnapshot(c, makeSnap(
						docFloor("r_bot_sent", "1001", sentText, fresh),
						docFloor("r_human_same", "1001", sentText, fresh.Add(time.Second)),
					), baseAt, "", false); err != nil {
						t.Fatal(err)
					}
					if got := triggerCount(sp); got != 1 {
						t.Fatalf("%s/%s: human reply with different ID triggers = %d, want 1", mode.name, order, got)
					}
					sp.mu.Lock()
					gotRef := sp.st.Triggers[0].Ref
					sp.mu.Unlock()
					if gotRef != "r_human_same" {
						t.Fatalf("trigger ref = %q, want r_human_same", gotRef)
					}
				} else {
					// Snapshot arrives BEFORE receipt with both our echo and a concurrent identical user reply!
					if err := h.fileDocSnapshot(c, makeSnap(
						docFloor("r_bot_sent", "1001", sentText, fresh),
						docFloor("r_human_same", "1001", sentText, fresh.Add(time.Second)),
					), baseAt, "", false); err != nil {
						t.Fatal(err)
					}
					if got := triggerCount(sp); got != 0 {
						t.Fatalf("%s/%s: replies should be held before receipt, got %d triggers", mode.name, order, got)
					}
					// Receipt arrives with reply.id = r_bot_sent -> r_bot_sent suppressed, r_human_same released!
					close(rpcRelease)
					if res := <-done; res.code != http.StatusOK {
						t.Fatalf("reply_doc_comment status = %d body = %s", res.code, res.body)
					}
					waitTriggers(t, sp, 1)
					sp.mu.Lock()
					gotRef := sp.st.Triggers[0].Ref
					sp.mu.Unlock()
					if gotRef != "r_human_same" {
						t.Fatalf("%s/%s: released trigger ref = %q, want r_human_same", mode.name, order, gotRef)
					}
					var seenBot int
					if err := h.store.db.QueryRow(
						`SELECT count(*) FROM lark_doc_floors WHERE comment='comment_1' AND reply='r_bot_sent'`,
					).Scan(&seenBot); err != nil || seenBot != 1 {
						t.Fatalf("%s/%s: r_bot_sent should be recorded in lark_doc_floors (count=%d, err=%v)", mode.name, order, seenBot, err)
					}
				}
			})
		}
	}

	t.Run("hold_timeout_releases_doc_comment", func(t *testing.T) {
		rpcStarted := make(chan struct{}, 1)
		rpcRelease := make(chan struct{})
		defer close(rpcRelease)
		sp, h, mux, c, baseAt := setupDocEnv(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			if method == extproto.MActionsDo {
				rpcStarted <- struct{}{}
				<-rpcRelease
				return extproto.ActionResult{}, nil
			}
			return extproto.ActionResult{}, nil
		})
		h.actionHoldTimeout = 60 * time.Millisecond
		token := issueRouterTokenForTest(t, sp)

		type httpRes struct {
			code int
			body string
		}
		done := make(chan httpRes, 1)
		go func() {
			rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": "reply_doc_comment",
				"args": map[string]any{
					"account":   c.Doc.Account,
					"token":     c.Doc.Token,
					"feed_id":   c.Doc.FeedID,
					"comment":   "comment_1",
					"text":      "超时释放验证",
					"ai_footer": false,
				},
			})
			done <- httpRes{code: rec.Code, body: rec.Body.String()}
		}()
		select {
		case <-rpcStarted:
		case res := <-done:
			t.Fatalf("reply_doc_comment exited before RPC: status=%d body=%s", res.code, res.body)
		}

		fresh := time.Now().Add(2 * time.Second)
		snap := fixtureSnapshot()
		snap.Comments = []extproto.LarkDocComment{{
			ID:    "comment_1",
			Quote: "批注原文",
			Replies: []extproto.LarkDocReply{
				docFloor("r_base", "1001", "历史楼层", baseAt),
				docFloor("r_timeout_doc", "1001", "超时释放验证", fresh),
			},
		}}
		if err := h.fileDocSnapshot(c, snap, baseAt, "", false); err != nil {
			t.Fatal(err)
		}
		if got := triggerCount(sp); got != 0 {
			t.Fatalf("should be held before timeout, got %d triggers", got)
		}
		waitTriggers(t, sp, 1)
		sp.mu.Lock()
		gotRef := sp.st.Triggers[0].Ref
		sp.mu.Unlock()
		if gotRef != "r_timeout_doc" {
			t.Fatalf("timeout trigger ref = %q, want r_timeout_doc", gotRef)
		}
	})

	t.Run("restart_recovers_held_doc_comment", func(t *testing.T) {
		home := t.TempDir()
		sp1, err := newSuper(nil, home)
		if err != nil {
			t.Fatal(err)
		}
		h1 := newExtHost(nil, sp1, home)
		baseAt := time.Now().Add(-2 * time.Minute)
		notice := fixtureLarkDoc(baseAt)
		if err := h1.receiveLarkDocNotice(notice); err != nil {
			t.Fatal(err)
		}
		c, _ := h1.store.conv(convID(larkxID, notice.ChatID))
		man := fakeManifest(larkxID, "receive")
		man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capLarkDoc, capLarkDocAI)
		r1 := &extRun{h: h1, man: man, proc: extProcState{State: extRunning},
			status: extproto.Status{State: extproto.StateOK, AccountID: c.Doc.Account}}
		h1.mu.Lock()
		h1.cat[larkxID], h1.runs[larkxID] = man, r1
		h1.mu.Unlock()

		on, allOn := true, true
		snap := fixtureSnapshot()
		snap.Comments = []extproto.LarkDocComment{{
			ID:      "comment_1",
			Quote:   "批注原文",
			Replies: []extproto.LarkDocReply{docFloor("r_base", "1001", "历史楼层", baseAt)},
		}}
		if err := h1.fileDocSnapshotWithSettings(c, snap, baseAt, "", true, &docAISettings{On: &on, All: &allOn}); err != nil {
			t.Fatal(err)
		}
		c, _ = h1.store.conv(c.ID)

		// Register in-flight reply_doc_comment and hold two floors before simulated crash.
		inFlight := h1.beginActionSend(larkxID, "reply_doc_comment", "ref_doc_restart", map[string]any{
			"account":   c.Doc.Account,
			"token":     c.Doc.Token,
			"feed_id":   c.Doc.FeedID,
			"comment":   "comment_1",
			"text":      "文档重启恢复测试",
			"ai_footer": false,
		}, "")
		if inFlight == nil {
			t.Fatal("expected in-flight doc send")
		}
		fresh := time.Now().Add(2 * time.Second)
		snap.Comments[0].Replies = append(snap.Comments[0].Replies,
			docFloor("r_doc_human", "1001", "文档重启恢复测试", fresh),
			docFloor("r_doc_echo", "1001", "文档重启恢复测试", fresh.Add(time.Second)),
		)
		if err := h1.fileDocSnapshot(c, snap, baseAt, "", false); err != nil {
			t.Fatal(err)
		}
		// Persist receipt for r_doc_echo right before crash.
		if err := h1.store.putOut(&OutboxItem{
			Ref: "ref_doc_restart", Conv: larkDocActionConv(c.Doc.Account, c.Doc.Token),
			Kind: extproto.KindPush, Text: "文档重启恢复测试", MessageID: "r_doc_echo",
			ReplyTo: "comment_1", DocReply: &larkDocReplyRoute{Source: *c.Doc, Comment: "comment_1"},
			State: extproto.DeliverySent, At: time.Now(), DoneAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if got := triggerCount(sp1); got != 0 {
			t.Fatalf("process 1 should still hold doc floors, got %d triggers", got)
		}
		h1.stopActionEchoTimers()
		_ = sp1.db.Close()

		// Process 2 reopens the DB -> r_doc_echo reconciled, r_doc_human recovered!
		sp2, err := newSuper(nil, home)
		if err != nil {
			t.Fatal(err)
		}
		defer sp2.db.Close()
		h2 := newExtHost(nil, sp2, home)
		defer h2.stopActionEchoTimers()

		if got := triggerCount(sp2); got != 1 {
			t.Fatalf("restarted process recovered %d doc triggers, want 1", got)
		}
		if sp2.st.Triggers[0].Ref != "r_doc_human" {
			t.Fatalf("recovered doc trigger ref = %q, want r_doc_human", sp2.st.Triggers[0].Ref)
		}
		var remaining int
		if err := sp2.db.QueryRow(`SELECT COUNT(*) FROM ext_action_echo_holds`).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("remaining doc holds after recovery = %d (err=%v), want 0", remaining, err)
		}
	})
}

func TestActionInFlightMarkdownRenderedEcho(t *testing.T) {
	no, yes := false, true
	triggerCount := func(sp *Super) int {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return len(sp.st.Triggers)
	}
	waitTriggers := func(t *testing.T, sp *Super, want int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if triggerCount(sp) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("trigger count = %d, want %d", triggerCount(sp), want)
	}

	// Exact rendered outputs produced by larkx richtext.build -> richtext.to_text
	// with custom footer "Codex 为你代答" across all 5 Markdown kinds.
	cases := []struct {
		name         string
		markdown     string
		renderedEcho string
	}{
		{
			name:         "bold",
			markdown:     "/ai **请核对预算**",
			renderedEcho: "/ai 请核对预算\n> Codex 为你代答",
		},
		{
			name:         "link",
			markdown:     "/ai 查看[https://example.com/budget](https://example.com/budget)",
			renderedEcho: "/ai 查看https://example.com/budget\n> Codex 为你代答",
		},
		{
			name:         "list",
			markdown:     "/ai 待办：\n- 第一项\n- [x] 第二项",
			renderedEcho: "/ai 待办：\n• 第一项\n☑ 第二项\n> Codex 为你代答",
		},
		{
			name:         "code",
			markdown:     "/ai 检查 `go test`：\n```go\nfmt.Println(1)\n```",
			renderedEcho: "/ai 检查 `go test`：\n```\nfmt.Println(1)\n```\n> Codex 为你代答",
		},
		{
			name:         "quote",
			markdown:     "/ai 处理一下：\n> 原始需求说明\n补充结论",
			renderedEcho: "/ai 处理一下：\n> 原始需求说明\n补充结论\n> Codex 为你代答",
		},
	}

	for _, tc := range cases {
		for _, order := range []string{"echo_first", "receipt_first"} {
			t.Run(tc.name+"/"+order, func(t *testing.T) {
				announced := make(chan struct{}, 1)
				rpcRelease := make(chan struct{})
				var hostRef *extHost
				sp, h, _, mux, _ := newContextAPITestEnv(t, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
					if method == extproto.MActionsDo {
						var call extproto.ActionsDo
						if err := json.Unmarshal(raw, &call); err != nil {
							return nil, err
						}
						// Simulate larkx sending channel.sending with its exact
						// richtext.rendered_text output strictly BEFORE submitting to Feishu.
						payload, _ := json.Marshal(extproto.ChannelSending{
							Contribution: larkxID,
							Ref:          call.RequestID,
							ChatID:       "group",
							Text:         tc.renderedEcho,
						})
						if _, err := hostRef.run(larkxID).handle(ctx, extproto.MChannelSending, payload); err != nil {
							return nil, err
						}
						announced <- struct{}{}
						if order == "echo_first" {
							<-rpcRelease
						}
						return extproto.ActionResult{
							Text:  "已发送",
							Items: []json.RawMessage{json.RawMessage(`{"message_id":"om_md_bot"}`)},
						}, nil
					}
					return extproto.ActionResult{}, nil
				})
				hostRef = h
				sp.mu.Lock()
				sp.st.Settings.ExtFooter = "{agent} 为你代答"
				sp.st.Settings.RouterKind = "codex"
				sp.mu.Unlock()
				token := issueRouterTokenForTest(t, sp)

				done := make(chan int, 1)
				go func() {
					rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
						"action": "send_message",
						"args":   map[string]any{"chat": "group", "text": tc.markdown},
					})
					done <- rec.Code
				}()
				<-announced

				if order == "echo_first" {
					// Bot's rendered Markdown echo arrives BEFORE receipt via real channel.receive -> held!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_md_bot", Owner: &yes,
						Thread: "root_1", Text: tc.renderedEcho, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					// User hand-types the EXACT same rendered text (different ID) while RPC is in flight.
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_md_human", Owner: &yes,
						Thread: "root_1", Text: tc.renderedEcho, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 0 {
						t.Fatalf("%s/%s: messages should be held before receipt, got %d triggers", tc.name, order, got)
					}

					// Receipt returns om_md_bot -> bot echo suppressed (0), human identical text released (1)!
					close(rpcRelease)
					if code := <-done; code != http.StatusOK {
						t.Fatalf("send_message status = %d", code)
					}
					waitTriggers(t, sp, 1)
					sp.mu.Lock()
					gotRef := sp.st.Triggers[0].Ref
					sp.mu.Unlock()
					if gotRef != "om_md_human" {
						t.Fatalf("%s/%s: trigger ref = %q, want om_md_human", tc.name, order, gotRef)
					}
				} else {
					if code := <-done; code != http.StatusOK {
						t.Fatalf("send_message status = %d", code)
					}
					// Bot's rendered Markdown echo arrives AFTER receipt -> 0 triggers!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_md_bot", Owner: &yes,
						Thread: "root_1", Text: tc.renderedEcho, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 0 {
						t.Fatalf("%s/%s: bot echo triggered %d time(s), want 0", tc.name, order, got)
					}
					// User hand-types the EXACT same rendered text (different ID) -> 1 trigger!
					receiveLarkxMessage(t, h, extproto.Message{
						ChatID: "group", ChatKind: chatGroup, ID: "om_md_human", Owner: &yes,
						Thread: "root_1", Text: tc.renderedEcho, At: time.Now().Format(time.RFC3339),
						OtherMention: &no, HumanSender: &yes,
					})
					if got := triggerCount(sp); got != 1 {
						t.Fatalf("%s/%s: human identical text triggers = %d, want 1", tc.name, order, got)
					}
					sp.mu.Lock()
					gotRef := sp.st.Triggers[0].Ref
					sp.mu.Unlock()
					if gotRef != "om_md_human" {
						t.Fatalf("%s/%s: trigger ref = %q, want om_md_human", tc.name, order, gotRef)
					}
				}
			})
		}
	}
}
