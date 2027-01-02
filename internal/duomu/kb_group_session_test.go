package duomu

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkKnowledgeRulesNeedTheSwitch(t *testing.T) {
	r := newKBGroupRig(t)
	r.sp.mu.Lock()
	r.sp.st.Settings.ExtOtherTriggerEnabled = true
	r.worker.Restricted, r.worker.ConvTrigger, r.worker.Status = false, "", "idle"
	r.sp.mu.Unlock()
	prompt := func(actor string, other bool) string {
		t.Helper()
		tr := &Trigger{ID: "ask", Source: larkSource, Thread: kbGroupTestChat, Text: "进展如何", Status: "queued", Action: "respond",
			At: time.Now(), WaitForConvWorker: true, Targets: []string{r.worker.Name}, LarkRequest: &larkRequest{Actor: actor, OtherTrigger: other, Sender: "u2"}}
		r.sp.mu.Lock()
		r.sp.st.Triggers = []*Trigger{tr}
		lark, ok := r.sp.larkDeliveryLocked(tr)
		r.sp.mu.Unlock()
		if !ok {
			t.Fatal("not delivered")
		}
		delivery, _, _, ok := r.sp.prepareDelivery(r.worker.Name, r.worker.PaneID, []*Trigger{tr})
		if !ok {
			t.Fatalf("no delivery: %+v", lark)
		}
		r.sp.mu.Lock()
		r.sp.finishDeliveryLocked(r.worker.Name, []*Trigger{tr}, true, "")
		r.sp.mu.Unlock()
		return r.sp.deliveryPrompt(r.worker.Name, "duomu", []*Trigger{tr}, delivery, false, 0)
	}
	if got := prompt(larkMember, true); !strings.Contains(got, larkRestrictedRules+larkKnowledgeRules) {
		t.Errorf("the rules are missing:\n%s", got)
	}
	r.exec(`UPDATE kv SET v=json_set(v,'$.enabled',json('false')) WHERE k=?`, kbGroupSettingsKey)
	if got := prompt(larkMember, true); strings.Contains(got, "kb shared") {
		t.Errorf("switched off, but:\n%s", got)
	}
}

// The rule also holds at delivery, and for a session that is resumed.
func TestKBGroupSharedSessionIsGuardedAtDelivery(t *testing.T) {
	r := newKBGroupRig(t)
	r.sp.mu.Lock()
	defer r.sp.mu.Unlock()
	r.sp.st.Settings.ExtOtherTriggerEnabled = true
	r.worker.Restricted, r.worker.ConvTrigger, r.worker.Status = false, "", "idle"
	r.worker.Session, r.worker.SharedWith = "session-a", "ou_a"
	r.worker.SharedPolicy = groupTestSessionPolicy(t, r.sp)
	for sender, want := range map[string]bool{"ou_a": true, "ou_b": false, "": false} {
		tr := &Trigger{ID: "ask-" + sender, Source: larkSource, Thread: kbGroupTestChat, Text: "进展如何", Status: "queued", Action: "respond", At: time.Now(),
			WaitForConvWorker: true, Targets: []string{r.worker.Name}, LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: true, Sender: sender}}
		r.sp.st.Triggers = []*Trigger{tr}
		r.sp.mu.Unlock()
		_, _, _, ok := r.sp.prepareDelivery(r.worker.Name, r.worker.PaneID, []*Trigger{tr})
		r.sp.mu.Lock()
		if ok != want {
			t.Errorf("delivered for %q = %t, want %t", sender, ok, want)
		}
		if ok {
			r.sp.finishDeliveryLocked(r.worker.Name, []*Trigger{tr}, false, "")
		}
	}
	r.worker.markEnded(time.Now())
	if got, policy := r.sp.sessionSharingLocked("session-a"); got != "ou_a" || policy != r.worker.SharedPolicy {
		t.Errorf("resumed session is shared with %q", got)
	}
}

// What was looked up for one asker stays out of the session that answers the next.
func TestKBGroupSharedSessionIsNotForOthers(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	node := docTurnNode(t, sp, h)
	storeAskerDepartments(t, sp.db, askerDepartmentsKey, "1001")
	if err := kbPutKV(sp.db, kbGroupSettingsKey, kbGroupSettings{Enabled: true, Version: 1, Block: []kbGroupBlock{{Text: "X 计划", Mention: true}}}); err != nil {
		t.Fatal(err)
	}
	granted := groupTestSessionPolicy(t, sp)
	m := fakeManifest(larkxID, "receive")
	m.Defaults.Handler, m.Defaults.Conversations = handlerAgent, "off"
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capLarkInbox)
	h.mu.Lock()
	h.cat[larkxID] = m
	h.sets[larkxID] = ExtSetting{ID: larkxID, Machine: "fixture-node"}
	h.mu.Unlock()
	sp.mu.Lock()
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.st.Settings.WorkerKind = "claude"
	sp.mu.Unlock()
	ask := func(id, sender string) *Trigger {
		t.Helper()
		text := "@我 /aiq 进展如何"
		_, tr, err := h.fileIncoming(m, incomingMsg{Chat: "chat", ChatName: "示例群", ChatKind: chatGroup, ID: id, Sender: sender, SenderName: sender,
			Text: text, At: time.Now(), Live: true, Mentions: []extproto.MessageMention{directedTestMention(t, text, mentionTargetSelf, "@我")}})
		if err != nil || tr == nil {
			t.Fatalf("ask: %+v %v", tr, err)
		}
		sp.mu.Lock()
		defer sp.mu.Unlock()
		tr.LarkRequest.Sender = sender // kept only while there is a list of departments
		return tr
	}
	try := func(tr *Trigger) bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.routeExtensionLocked(tr, node.liveMap(), nil, false)
	}
	route := func(tr *Trigger) *Worker {
		t.Helper()
		waitFor(t, "conversation worker routing", func() bool { return try(tr) })
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.st.Workers[tr.Targets[0]]
	}
	first := route(ask("m1", "ou_a"))
	sp.mu.Lock()
	first.Session, first.ConvTrigger = "first-session", ""
	sp.mu.Unlock()
	if w := route(ask("m2", "ou_b")); w != first {
		t.Fatal("nothing was looked up yet, the session is for everyone")
	}
	sp.mu.Lock()
	first.SharedWith, first.SharedPolicy, first.ConvTrigger = "ou_b", granted, "m2"
	sp.mu.Unlock()
	third := ask("m3", "ou_a")
	if try(third) || first.BotAgentRetiring || first.Ended {
		t.Fatal("the session is still answering")
	}
	sp.mu.Lock()
	first.ConvTrigger = ""
	first.Status = "idle"
	sp.mu.Unlock()
	if w := route(ask("m4", "ou_b")); w != first {
		t.Fatal("the same asker keeps the session")
	}
	second := route(third)
	sp.mu.Lock()
	switched := second != first && second.SharedWith == "" && (first.BotAgentRetiring || first.Ended)
	sp.mu.Unlock()
	if !switched {
		t.Fatal("did not replace a session shared with a different asker")
	}
	if line := node.lastTyped(); slices.Contains(strings.Fields(line), "first-session") || strings.Contains(line, "resume") {
		t.Errorf("launch = %q", line)
	}

	// Only a stopped session can be resumed.
	sp.finishBotAgentRetirements(t.Context(), map[string]bool{"fixture-node": true})
	waitFor(t, "previous worker stopped", func() bool {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return first.Ended && !first.BotAgentRetiring && !first.stopping && !first.launching
	})
	resumed, launched, err := sp.Spawn(SpawnSpec{Task: "继续", Kind: first.Kind, Machine: first.Machine, Resume: "first-session", Conv: "larkx:other"})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-launched; err != nil {
		t.Fatal(err)
	}
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if resumed.SharedWith != "ou_b" || resumed.SharedPolicy != granted {
		t.Fatalf("resumed for %q", resumed.SharedWith)
	}
}

func groupTestSessionPolicy(t *testing.T, sp *Super) string {
	t.Helper()
	settings, err := kbKVString(sp.db, kbGroupSettingsKey)
	if err != nil {
		t.Fatal(err)
	}
	departments, err := kbKVString(sp.db, askerDepartmentsKey)
	if err != nil {
		t.Fatal(err)
	}
	return sharedSessionPolicy(settings, departments, 0)
}

func TestKBGroupSharedSessionDurableBeforeReply(t *testing.T) {
	r := newKBGroupRig(t)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
	r.mark("")
	// Force the owner of the first lookup to be saved synchronously.
	r.exec(`CREATE TRIGGER refuse_binding BEFORE INSERT ON workers
		WHEN json_extract(NEW.data,'$.shared_with') IS NOT NULL
		BEGIN SELECT RAISE(ABORT,'worker save failed'); END`)
	if got := r.search("压测"); strings.Contains(got, "压测通过") {
		t.Fatalf("gave material despite save error: %s", got)
	}
	r.sp.mu.Lock()
	bound := r.worker.SharedWith
	r.sp.mu.Unlock()
	if bound != "" {
		t.Fatalf("published uncommitted binding %q", bound)
	}
	r.exec("DROP TRIGGER refuse_binding")
	if got := r.search("压测"); !strings.Contains(got, "压测通过") {
		t.Fatalf("search: %s", got)
	}
	// Read through the normal startup path without flushing the live hub.
	st, err := loadState(r.sp.db)
	if err != nil {
		t.Fatal(err)
	}
	w := st.Workers[r.worker.Name]
	if w == nil || w.SharedWith != kbGroupTestInsider || w.SharedPolicy != groupTestSessionPolicy(t, r.sp) {
		t.Fatal("session boundary not durable when the answer was returned")
	}
}

func TestKBGroupSharedSessionExpiresWhenPolicyChanges(t *testing.T) {
	for name, change := range map[string]func(kbGroupRig){
		"switch off": func(r kbGroupRig) {
			r.exec(`UPDATE kv SET v=json_set(v,'$.enabled',json('false')) WHERE k=?`, kbGroupSettingsKey)
		},
		"block list":    func(r kbGroupRig) { r.list(`,{"text":"新增项目"}`) },
		"departments":   func(r kbGroupRig) { storeAskerDepartments(r.T, r.sp.db, askerDepartmentsKey, "1002") },
		"switch cycled": func(r kbGroupRig) { r.exec(`UPDATE kv SET v=json_set(v,'$.version',3) WHERE k=?`, kbGroupSettingsKey) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupRig(t)
			r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
			r.mark("")
			if got := r.search("压测"); !strings.Contains(got, "压测通过") {
				t.Fatalf("search: %s", got)
			}
			tr := &Trigger{ID: "next", Source: larkSource, Thread: kbGroupTestChat, Text: "再讲讲", At: time.Now(), Status: "queued", Action: "respond", WaitForConvWorker: true, Targets: []string{r.worker.Name},
				LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: true, Sender: kbGroupTestInsider}}
			r.sp.mu.Lock()
			r.sp.st.Settings.ExtOtherTriggerEnabled = true
			r.worker.Restricted, r.worker.ConvTrigger, r.worker.Status = false, "", "idle"
			r.sp.st.Triggers = []*Trigger{tr}
			before := r.sp.sharedSessionMismatch(r.worker, tr, 0)
			r.sp.mu.Unlock()
			if before {
				t.Fatal("unchanged grant rejected")
			}
			change(r)
			if !r.sp.sharedSessionMismatch(r.worker, tr, 0) {
				t.Fatal("old session still reusable")
			}
			if _, _, _, ok := r.sp.prepareDelivery(r.worker.Name, r.worker.PaneID, []*Trigger{tr}); ok {
				t.Fatal("delivered a follow-up under a different policy")
			}
		})
	}
}

func TestKBGroupSharedSessionExpiresAfterTakeover(t *testing.T) {
	r := newKBGroupRig(t)
	r.sp.s.ha = &haManager{role: "primary", cfg: HAConfig{LastTransition: &HATransition{Epoch: 3}}}
	r.exec(`UPDATE kv SET v=json_set(v,'$.takeover',3) WHERE k=?`, kbGroupSettingsKey)
	r.project("clean", "压测", [2]string{kbGroupChatID("open"), "压测通过"})
	r.mark("")
	if got := r.search("压测"); !strings.Contains(got, "压测通过") {
		t.Fatalf("search: %s", got)
	}
	tr := &Trigger{ID: "next", Source: larkSource, Thread: kbGroupTestChat, Text: "再讲讲", At: time.Now(), Status: "queued", Action: "respond", WaitForConvWorker: true, Targets: []string{r.worker.Name},
		LarkRequest: &larkRequest{Actor: larkMember, OtherTrigger: true, Sender: kbGroupTestInsider}}
	r.sp.mu.Lock()
	r.sp.st.Settings.ExtOtherTriggerEnabled = true
	r.worker.Restricted, r.worker.ConvTrigger, r.worker.Status = false, "", "idle"
	r.sp.st.Triggers = []*Trigger{tr}
	r.sp.mu.Unlock()
	// The new primary may have exactly the same settings and lists.
	ha := r.sp.s.ha
	ha.mu.Lock()
	ha.cfg.LastTransition.Epoch++
	ha.mu.Unlock()
	if _, _, _, ok := r.sp.prepareDelivery(r.worker.Name, r.worker.PaneID, []*Trigger{tr}); ok {
		t.Fatal("delivered a follow-up after takeover under the old grant")
	}
}
