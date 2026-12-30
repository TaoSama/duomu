package duomu

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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

	// Built-in fixed formats (and legacy action footers) are recognized without
	// guessing from custom templates; arbitrary prose is never mistaken for echo.
	for _, tc := range []struct {
		name     string
		text     string
		wantEcho bool
	}{
		{"new default footer with engine model elapsed", "/ai 正文\n\n🤖 AI 代答，仅供参考 · Codex · GPT-5.4 · 12秒", true},
		{"new default footer in blockquote", "/ai 正文\n\n> 🤖 AI 代答，仅供参考 · Claude Code · Opus 4.6", true},
		{"fallback default head", "/ai 正文\n\n🤖 AI 代答，仅供参考", true},
		{"doc echo marker exact", "/ai 正文\n\n🤖 AI 代答", true},
		{"legacy Duomu action footer", "/ai 正文\n\nAI 代发（Duomu）", true},
		{"legacy Collie action footer", "/ai 正文\n\nAI 代发（Collie）", true},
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
				_, trig, err := h.fileIncoming(h.cat[larkxID], incomingMsg{
					Chat: "group", ChatKind: chatGroup, ID: "om_human_" + uuid.NewString()[:8],
					Mine: true, Topic: "root_1", Text: humanText, At: now, Live: true,
					OtherMention: &no, HumanSender: &yes,
				})
				if err != nil {
					t.Fatal(err)
				}
				if trig == nil {
					t.Fatalf("human question %q was wrongly dropped as echo under %q", humanText, tpl)
				}
			}
		}

		// Verbatim recorded footer in ext_outbox IS recognized on offline backfill,
		// while prose merely ending with a suffix of it is NOT.
		varTpl := "{agent} 为你代答"
		sp.mu.Lock()
		sp.st.Settings.ExtFooter = varTpl
		sp.mu.Unlock()
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_recorded_footer_custom", Conv: conv, Kind: extproto.KindAnswer,
			Text: "旧消息\n\nCodex 为你代答", Footer: "Codex 为你代答", State: extproto.DeliverySent,
			At: now.Add(-time.Minute), DoneAt: now.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if ours, err := h.oursAt(conv, "om_unrecorded_id", "离线回灌\n\nCodex 为你代答", varTpl, now); err != nil || !ours {
			t.Fatalf("oursAt with exact recorded outbox footer = (%v, %v), want (true, nil)", ours, err)
		}
		if ours, err := h.oursAt(conv, "om_human_after_rec", "/ai 翻译下面这句话\n\n我可以为你代答", varTpl, now); err != nil || ours {
			t.Fatalf("oursAt on human prose = (%v, %v), want (false, nil)", ours, err)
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

		// End-to-end docCandidates: non-owner comment and owner questions trigger
		// normally, while confirmed receipt ID and verbatim recorded footer are skipped.
		docConv := InboxConv{
			ID: convID(larkxID, "doc:token_echo"), Ext: larkxID, Chat: "doc:token_echo", Kind: "doc",
			On: true, Anyone: true, Handler: handlerAgent,
			Doc:   &extproto.LarkDocSource{Account: "larkx:u_owner", URL: "https://example.invalid/docx/token_echo"},
			DocAI: &larkDocWatch{Target: extproto.LarkDocTarget{Kind: "docx", Token: "token_echo"}},
		}
		if err := h.store.putOut(&OutboxItem{
			Ref: "ref_doc_receipt", Conv: docConv.ID, Kind: extproto.KindAnswer,
			Text: "机器人回复", Footer: "Codex 为你代答", MessageID: "r_receipt_1",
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
			{comment: "c1", reply: "r_rec_foot"}:  {},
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
					{ID: "r_rec_foot", AuthorID: "u_owner", Author: "本人", Text: "/ai 回灌\n\nCodex 为你代答", At: fresh + 4},
				},
			}},
		}
		cands, err := h.docCandidates(docConv, res, unseen, now.Add(-time.Minute), "")
		if err != nil {
			t.Fatalf("docCandidates: %v", err)
		}
		if len(cands) != 3 {
			t.Fatalf("docCandidates returned %d candidates (%+v), want 3 (2 owner questions + 1 non-owner, excluding receipt & recorded footer)", len(cands), cands)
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
