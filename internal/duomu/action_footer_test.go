package duomu

import (
	"context"
	"encoding/json"
	"net/http"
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
	FooterTemplate string         `json:"footer_template"`
	RecordedFooter string         `json:"recorded_footer"`
	RequestID      string         `json:"request_id"`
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
			calls = append(calls, call)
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
			askedIn := incomingMsg{
				Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: true,
				SenderName: "示例本人", Topic: "root_1", Text: "/ai 帮我执行这个动作",
				At: confirmAt.Add(-time.Minute), Live: true, OtherMention: &no, HumanSender: &yes,
			}
			_, asked, err := h.fileIncoming(h.cat[larkxID], askedIn)
			if err != nil || asked == nil {
				t.Fatalf("file asked: trig=%v err=%v", asked, err)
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

			if rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
				"action": tc.action, "args": tc.args,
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

			agreeIn := incomingMsg{
				Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: true,
				SenderName: "示例本人", Topic: "root_1", Text: "/ai 确认",
				At: confirmAt, Live: true, OtherMention: &no, HumanSender: &yes,
			}
			_, agreed, err := h.fileIncoming(h.cat[larkxID], agreeIn)
			if err != nil || agreed == nil || len(agreed.OwnerApproved) != 1 {
				t.Fatalf("file agree: trig=%+v err=%v", agreed, err)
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
		if len(*calls) != 1 || (*calls)[0].Footer != want || (*calls)[0].FooterTemplate != "AI 规则尾标 · {agent} · {model} · {elapsed}" {
			t.Fatalf("router footer = %q tpl=%q, want %q", (*calls)[0].Footer, (*calls)[0].FooterTemplate, want)
		}

		// Subsequent edit_message on the sent message_id carries recorded_footer from ext_outbox.
		rec = scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
			"action": "edit_message",
			"args":   map[string]any{"chat": "elsewhere", "message_id": "om_action_receipt_1", "text": "编辑后的内容"},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("router edit_message = %d %s", rec.Code, rec.Body)
		}
		if len(*calls) != 2 || (*calls)[1].RecordedFooter != want || (*calls)[1].FooterTemplate != "AI 规则尾标 · {agent} · {model} · {elapsed}" {
			t.Fatalf("edit_message missing recorded_footer/template: %+v", (*calls)[1])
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
				_, asked, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
					Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: true,
					SenderName: "示例本人", Topic: "root_1", Text: "/ai 按规则执行",
					At: baseNow.Add(-time.Minute), Live: true, OtherMention: &no, HumanSender: &yes,
				})
				if err != nil || asked == nil {
					t.Fatalf("file asked: trig=%v err=%v", asked, err)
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

				if rec := scopedCall(mux, http.MethodPost, "/api/super/ext/larkx/do", token, map[string]any{
					"action": act.name, "args": act.args,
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
				_, agreed, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
					Chat: "group", ChatKind: chatGroup, ID: uuid.NewString(), Mine: true,
					SenderName: "示例本人", Topic: "root_1", Text: "/ai 确认",
					At: baseNow.Add(-10 * time.Second), Live: true, OtherMention: &no, HumanSender: &yes,
				})
				if err != nil || agreed == nil || len(agreed.OwnerApproved) != 1 {
					t.Fatalf("file agree: trig=%+v err=%v", agreed, err)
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

	for _, tc := range []struct {
		name     string
		text     string
		wantEcho bool
	}{
		{"custom configured footer", "/ai 正文\n\n✨ 自定义尾标 · Codex · GPT-5.4 · 12秒", true},
		{"custom footer with all vars omitted (no trailing dot)", "/ai 正文\n\n✨ 自定义尾标", true},
		{"custom footer in blockquote", "/ai 正文\n\n> ✨ 自定义尾标 · Codex", true},
		{"new default footer after template changed", "/ai 正文\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", true},
		{"fallback default prefix", "/ai 正文\n\n🤖 AI 代答，仅供参考", true},
		{"legacy Duomu action footer", "/ai 正文\n\nAI 代发（Duomu）", true},
		{"legacy Collie action footer", "/ai 正文\n\nAI 代发（Collie）", true},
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
			docEcho := docAIEcho("c1", extproto.LarkDocReply{ID: "r1", Text: tc.text}, nil, footerTpl)
			if docEcho != tc.wantEcho {
				t.Fatalf("docAIEcho(%q) = %v, want %v", tc.text, docEcho, tc.wantEcho)
			}

			// End-to-end ingest check: self-sent messages with new or legacy AI footers
			// must never create a new trigger.
			no, yes := false, true
			_, trig, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
				Chat: "group", ChatKind: chatGroup, ID: "om_" + uuid.NewString()[:8],
				Mine: true, Topic: "root_1", Text: tc.text, At: now, Live: true,
				OtherMention: &no, HumanSender: &yes,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantEcho && trig != nil {
				t.Fatalf("echo %q triggered new request %+v", tc.text, trig)
			}
			if !tc.wantEcho && trig == nil {
				t.Fatalf("human message %q should trigger a request", tc.text)
			}
		})
	}
	t.Run("custom template starting with placeholder still recognized on offline backfill", func(t *testing.T) {
		varTpl := "{agent} 为你代答"
		sp.mu.Lock()
		sp.st.Settings.ExtFooter = varTpl
		sp.mu.Unlock()
		msg := "/ai hello\n\nCodex 为你代答"
		if !endsInAIFooter(msg, varTpl) {
			t.Fatalf("endsInAIFooter(%q, %q) = false, want true", msg, varTpl)
		}
		if !endsInAIFooter("/ai hello\n\n为你代答", varTpl) {
			t.Fatalf("endsInAIFooter omitted-var fallback = false, want true")
		}
		if endsInAIFooter("/ai 聊聊为你代答这件事", varTpl) {
			t.Fatalf("human sentence mentioning phrase mid-line wrongly matched varTpl")
		}
		no, yes := false, true
		_, trig, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
			Chat: "group", ChatKind: chatGroup, ID: "om_offline_var_tpl",
			Mine: true, Topic: "root_1", Text: msg, At: now, Live: true,
			OtherMention: &no, HumanSender: &yes,
		})
		if err != nil {
			t.Fatal(err)
		}
		if trig != nil {
			t.Fatalf("offline backfill with placeholder-leading custom footer triggered self-reply: %+v", trig)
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
		_, trig, err := h2.fileIncoming(h2.cat[larkxID], incomingMsg{
			Chat: "group", ChatKind: chatGroup, ID: "om_action_receipt_1",
			Mine: true, Topic: "root_1", Text: "/ai hello", At: time.Now(), Live: true,
			OtherMention: &no, HumanSender: &yes,
		})
		if err != nil {
			t.Fatal(err)
		}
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

	h.cat[larkxID].Contributes.Channel.NoFooter = true
	if got := h.inboxAIFooter(conv, runInfo{Agent: "Codex"}); got != "" {
		t.Fatalf("inboxAIFooter with NoFooter = %q, want empty", got)
	}
}
