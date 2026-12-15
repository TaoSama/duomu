package duomu

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestOptReplySayAnswerSettlesLiveAndHeldPending(t *testing.T) {
	sp, db, call := newPendingTestEnv(t)

	opt, _ := sp.Reply(mainThread, "旧回滚脚本怎么处理？", "", []string{"移到 archive 留档", "直接删掉"})

	// A plain quoted follow-up without answer=true keeps the option card open.
	if rec := call("POST", "/api/super/say", map[string]any{
		"text": "这 3 个脚本有被 CI 引用吗？",
		"re":   opt.ID,
	}); rec.Code != http.StatusOK {
		t.Fatalf("quoted follow-up status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{opt.ID}) {
		t.Fatalf("pending after quoted follow-up = %v, want [%s]", got, opt.ID)
	}

	// answer=true without re never sets Entry.Answer.
	if rec := call("POST", "/api/super/say", map[string]any{
		"text":   "顺便看下日志",
		"answer": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("unquoted answer status = %d: %s", rec.Code, rec.Body.String())
	}
	if last := sp.st.Entries[len(sp.st.Entries)-1]; last.Answer {
		t.Fatalf("unquoted entry unexpectedly marked Answer=true: %+v", last)
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{opt.ID}) {
		t.Fatalf("pending after unquoted answer = %v, want [%s]", got, opt.ID)
	}

	// Free-text reply with answer=true settles the option card and persists through reload.
	rec := call("POST", "/api/super/say", map[string]any{
		"text":      "先别删，挪到 archive 之前帮我看下有没有被 CI 引用",
		"re":        opt.ID,
		"answer":    true,
		"client_id": "opt-write-1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("say answer status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("pending after say answer = %v, want empty", got)
	}
	d := decisionOf(t, sp, "id="+opt.ID)
	if d.Status != decisionDone || d.Answer == nil || d.Answer.Choice != "先别删，挪到 archive 之前帮我看下有没有被 CI 引用" {
		t.Fatalf("decision after say answer = %+v", d)
	}

	// Duplicate client_id is idempotent.
	dup := call("POST", "/api/super/say", map[string]any{
		"text":      "先别删，挪到 archive 之前帮我看下有没有被 CI 引用",
		"re":        opt.ID,
		"answer":    true,
		"client_id": "opt-write-1",
	})
	if dup.Code != http.StatusOK {
		t.Fatalf("duplicate say answer status = %d: %s", dup.Code, dup.Body.String())
	}

	// Persisted Answer flag survives DB reload.
	reloaded, err := loadState(db)
	if err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	sp.st = reloaded
	sp.heldCache = nil
	pendingAfterReload := sp.pendingLocked(time.Now())
	sp.mu.Unlock()
	if len(pendingAfterReload) != 0 {
		t.Fatalf("pending after DB reload = %+v, want empty", pendingAfterReload)
	}

	// Held (trimmed out of memory) --opt card is also settled by answer=true ("交给 Collie").
	held, _ := sp.Reply(mainThread, "发布说明写好了，要我直接开 PR 吗？", "", []string{"直接开 PR", "先不用"})
	chatter(sp, keepEntries+50)
	sp.flush()
	if got := pendingIDs(t, call); !slices.Equal(got, []string{held.ID}) {
		t.Fatalf("held pending before delegate = %v, want [%s]", got, held.ID)
	}
	if rec := call("POST", "/api/super/say", map[string]any{
		"text":   "交给 Collie",
		"re":     held.ID,
		"answer": true,
	}); rec.Code != http.StatusOK {
		t.Fatalf("delegate held status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("held pending after delegate = %v, want empty", got)
	}
	hd := decisionOf(t, sp, "id="+held.ID)
	if hd.Status != decisionDone || hd.Answer == nil || hd.Answer.Choice != "交给 Collie" {
		t.Fatalf("held decision after delegate = %+v", hd)
	}
}

func TestOptReplyDecideReplyAndRequireChoiceGuards(t *testing.T) {
	sp, _, call := newPendingTestEnv(t)
	reviewLeaderSetup(t, sp)

	// Normal option card: whitespace reply without valid choice stays 400.
	opt, _ := sp.Reply(mainThread, "旧回滚脚本怎么处理？", "", []string{"移到 archive 留档", "直接删掉"})
	if rec := call("POST", "/api/super/decide", map[string]any{
		"id":    opt.ID,
		"reply": "   ",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank reply status = %d, want 400: %s", rec.Code, rec.Body.String())
	}

	// GET /api/super/decision omits require_choice for normal option cards.
	dOpen := decisionOf(t, sp, "id="+opt.ID)
	if dOpen.RequireChoice || dOpen.Status != decisionOpen {
		t.Fatalf("normal option decision = %+v", dOpen)
	}

	// POST /api/super/decide with multi-line reply settles the card and records Answer=true.
	replyText := "先别删\n先检查 CI 引用"
	rec := call("POST", "/api/super/decide", map[string]any{
		"id":    opt.ID,
		"reply": replyText,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("decide reply status = %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true || out["replied"] != replyText {
		t.Fatalf("decide reply response = %+v", out)
	}
	if last := sp.st.Entries[len(sp.st.Entries)-1]; !last.Answer || last.Text != replyText || last.Re == nil || last.Re.Entry != opt.ID {
		t.Fatalf("recorded reply entry = %+v", last)
	}
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("pending after decide reply = %v, want empty", got)
	}

	// Second decide on the settled card returns 409.
	if again := call("POST", "/api/super/decide", map[string]any{
		"id":    opt.ID,
		"reply": "交给 Collie",
	}); again.Code != http.StatusConflict {
		t.Fatalf("second decide reply status = %d, want 409: %s", again.Code, again.Body.String())
	}

	// Delegate via /api/super/decide reply settles a second option card.
	opt2, _ := sp.Reply(mainThread, "发布说明写好了，要我直接开 PR 吗？", "", []string{"直接开 PR", "我先看看"})
	if rec := call("POST", "/api/super/decide", map[string]any{
		"id":    opt2.ID,
		"reply": "交给 Collie",
	}); rec.Code != http.StatusOK {
		t.Fatalf("decide delegate status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); len(got) != 0 {
		t.Fatalf("pending after decide delegate = %v, want empty", got)
	}

	// Leader decision (require_choice=true): GET reports require_choice=true;
	// both /api/super/say (answer=true) and /api/super/decide (reply) return 422.
	root := addLeaderTreeRun(t, sp, "root", "")
	if err := sp.newLeaderDecisionLocked(root, nil, "blocked", "确认后续操作", leaderProceed); err != nil {
		t.Fatal(err)
	}
	leaderID := sp.leaders.runs[root.ID].Decision
	ld := decisionOf(t, sp, "id="+leaderID)
	if !ld.RequireChoice || ld.Status != decisionOpen {
		t.Fatalf("leader decision = %+v, want require_choice=true & open", ld)
	}
	if rec := call("POST", "/api/super/say", map[string]any{
		"text":   "交给 Collie",
		"re":     leaderID,
		"answer": true,
	}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("say answer on require_choice status = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if rec := call("POST", "/api/super/decide", map[string]any{
		"id":    leaderID,
		"reply": "自己写的理由",
	}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("decide reply on require_choice status = %d, want 422: %s", rec.Code, rec.Body.String())
	}
	if got := pendingIDs(t, call); !slices.Equal(got, []string{leaderID}) {
		t.Fatalf("leader decision should stay pending, got %v", got)
	}
}

func TestOptReplySayAnswerStartingWithLeaderCommandSettlesOptionCard(t *testing.T) {
	for _, leaderEnabled := range []bool{false, true} {
		name := "leader_off"
		if leaderEnabled {
			name = "leader_on"
		}
		t.Run(name, func(t *testing.T) {
			sp, _, call := newPendingTestEnv(t)
			h := newHerdr("", "test", sp.dir)
			h.local.conn.dial = newFakeHerdr(t).dial
			sp.s.herdr = h
			reviewLeaderSetup(t, sp)
			sp.mu.Lock()
			sp.leaders.settings.Enabled = leaderEnabled
			sp.mu.Unlock()

			for _, replyText := range []string{
				"/goal 这段作为回复",
				"/loop 先按这个步骤查一下",
				"/ultracode 保留在 archive 里",
			} {
				opt, _ := sp.Reply(mainThread, "旧回滚脚本怎么处理？", "", []string{"移到 archive 留档", "直接删掉"})
				rec := call("POST", "/api/super/say", map[string]any{
					"text":   replyText,
					"re":     opt.ID,
					"answer": true,
				})
				if rec.Code != http.StatusOK {
					t.Fatalf("say %q status = %d: %s", replyText, rec.Code, rec.Body.String())
				}
				if got := pendingIDs(t, call); len(got) != 0 {
					t.Fatalf("pending after %q = %v, want empty", replyText, got)
				}
				sp.mu.Lock()
				last := sp.st.Entries[len(sp.st.Entries)-1]
				runs := len(sp.leaders.runs)
				sp.mu.Unlock()
				if last.Tone == "leader-off" || last.Tone == "leader" || !last.Answer || last.Text != replyText || last.Re == nil || last.Re.Entry != opt.ID {
					t.Fatalf("unexpected entry for %q: %+v", replyText, last)
				}
				if runs != 0 {
					t.Fatalf("answer=true unexpectedly created %d leader runs for %q", runs, replyText)
				}
			}

			// Ordinary chat without answer=true still routes /goal to leader handling.
			plain := call("POST", "/api/super/say", map[string]any{
				"text": "/goal 普通聊天里的命令",
			})
			if plain.Code != http.StatusOK {
				t.Fatalf("plain /goal status = %d: %s", plain.Code, plain.Body.String())
			}
			sp.mu.Lock()
			sawLeader := false
			for _, e := range sp.st.Entries {
				if e.Tone == "leader-off" || e.Tone == "leader" {
					sawLeader = true
					break
				}
			}
			runs := len(sp.leaders.runs)
			sp.mu.Unlock()
			if !sawLeader && runs == 0 {
				t.Fatalf("ordinary /goal chat message did not route to leader handling")
			}
		})
	}
}
