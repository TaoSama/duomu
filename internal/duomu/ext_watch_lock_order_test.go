package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The hub pools SQLite through a single connection. Ingress and semantic
// completion open write transactions while holding sp.mu, so they must not
// wait for extension settings (h.mu), provider state (sm.mu) or conversation
// state (store.mu) while the transaction owns the only connection: the other
// side of each of those locks performs SQLite writes itself.
//
// Both tests park the competing write inside its lock callback, which is a
// stable state (it stays parked until the release channel closes), so the
// "no connection held while waiting" observation is deterministic rather than
// a timing guess. No test closes its database: liveness is proven with the
// production pool intact.

func reviewLockRuleAndHub(t *testing.T) (*Super, *extHost, *ExtManifest, string) {
	t.Helper()
	sp, h, _ := newExtTestHub(t)
	providerID := addTestSmallModelProvider(t, h)
	manifest := fakeManifest(larkxID, "archive")
	rule, _, err := sp.addWatch(watchCreateSpec{
		Kind:    watchKindRule,
		Name:    "Closed DM auto",
		Enabled: boolPtr(true),
		Action:  watchActionSemantic,
		Filter:  WatchFilter{Channel: larkxID, Scopes: []string{watchScopeDM}},
		Semantic: map[string]any{
			"provider_id": providerID, "model": "m1",
			"filter_prompt": "match", "llm_prompt": "reply", "reply_mode": watchReplyModeAuto,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched"}, nil
	})
	return sp, h, manifest, rule.ID
}

func requireSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for %s", label)
	}
}

func requireErr(t *testing.T, ch <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for %s", label)
		return nil
	}
}

// waitParkedWithoutConnection polls until the tracked goroutine is still
// unfinished while the SQLite pool has no connection in use, proving it waits
// on a higher-level mutex instead of holding the transaction's connection.
func waitParkedWithoutConnection(t *testing.T, sp *Super, pending func() bool, label string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if pending() && sp.db.Stats().InUse == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not park without holding a DB connection", label)
}

func requireHealthyDB(t *testing.T, sp *Super) {
	t.Helper()
	if err := sp.db.Ping(); err != nil {
		t.Fatalf("database must stay open and healthy: %v", err)
	}
}

// requireDBQuerySucceeds proves the single SQLite connection is not held by
// the parked goroutine: a reverted implementation that waits inside an open
// transaction would leave this query blocked until the test releases the
// competing lock.
func requireDBQuerySucceeds(t *testing.T, sp *Super, label string) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := sp.db.Exec(`SELECT 1`)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: independent DB query failed: %v", label, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: independent DB query stalled, the parked path holds the only connection", label)
	}
}

// P1-1: a closed-DM auto-rule message must not interlock with extension
// configuration. While configure holds h.mu, ingress parks on the settings
// read without opening a transaction; after release both finish normally.
func TestSemanticIngressVersusExtensionConfigureLockOrder(t *testing.T) {
	sp, h, manifest, ruleID := reviewLockRuleAndHub(t)
	enteredConfigure := make(chan struct{})
	releaseConfigure := make(chan struct{})
	configureDone := make(chan error, 1)
	go func() {
		_, err := h.configure(featureSmallModel, func(*ExtSetting) {
			close(enteredConfigure)
			<-releaseConfigure
		})
		configureDone <- err
	}()
	requireSignal(t, enteredConfigure, "configure callback")

	incomingDone := make(chan error, 1)
	go func() {
		_, _, err := h.fileIncoming(manifest, incomingMsg{
			Chat: "closed-dm-config", ChatKind: watchScopeDM, ID: "closed-config-1",
			Sender: "ou_peer", SenderName: "Peer", Text: "ordinary message", Live: true, At: time.Now(),
		})
		incomingDone <- err
	}()

	waitParkedWithoutConnection(t, sp, func() bool {
		select {
		case <-incomingDone:
			return false
		default:
			return true
		}
	}, "ingress waiting on extension settings")
	requireDBQuerySucceeds(t, sp, "ingress parked behind configure")

	close(releaseConfigure)
	if err := requireErr(t, incomingDone, "fileIncoming"); err != nil {
		t.Fatalf("fileIncoming: %v", err)
	}
	if err := requireErr(t, configureDone, "configure"); err != nil {
		t.Fatalf("configure: %v", err)
	}
	sp.semanticWg.Wait()

	var fired bool
	for _, trig := range extTriggers(sp, watchSource) {
		if trig.WatchRuleID == ruleID {
			fired = true
		}
	}
	if !fired {
		t.Fatal("semantic rule did not fire after the configuration lock released")
	}
	requireHealthyDB(t, sp)
}

// P1-2: semantic completion must not interlock with conversation writes.
// While changeConv holds store.mu, the finish path parks on the pre-transaction
// conversation snapshot without a connection; a real inboxPin HTTP request,
// which routes through the same changeConv write, then completes with 200.
func TestSemanticFinishVersusConversationWriteAndPinLockOrder(t *testing.T) {
	sp, h, manifest, ruleID := reviewLockRuleAndHub(t)
	hookEntered := make(chan struct{})
	allowHookReturn := make(chan struct{})
	sp.SetIngressSemanticHook(func(_ context.Context, _ ExtWatchRule, _ IngressEvent) (IngressSemanticResult, error) {
		close(hookEntered)
		<-allowHookReturn
		return IngressSemanticResult{Verdict: watchActionWake, Summary: "matched"}, nil
	})

	conv := convID(larkxID, "closed-dm-pin")
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "closed-dm-pin", ChatKind: watchScopeDM, ID: "closed-pin-1",
		Sender: "ou_peer", SenderName: "Peer", Text: "ordinary message", Live: true, At: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	requireSignal(t, hookEntered, "semantic hook")

	enteredChange := make(chan struct{})
	releaseChange := make(chan struct{})
	changeDone := make(chan error, 1)
	go func() {
		_, _, err := h.store.changeConv(conv, func(c *InboxConv) error {
			c.Pinned = false
			close(enteredChange)
			<-releaseChange
			return nil
		})
		changeDone <- err
	}()
	requireSignal(t, enteredChange, "conversation change callback")

	finishDone := make(chan struct{})
	go func() {
		sp.semanticWg.Wait()
		close(finishDone)
	}()

	// The real production pin handler queues behind the same store.mu owner.
	pinDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/inbox/pin",
			strings.NewReader(`{"id":"`+conv+`","pinned":true}`))
		h.s.inboxPin(rec, req)
		pinDone <- rec.Code
	}()

	close(allowHookReturn)
	waitParkedWithoutConnection(t, sp, func() bool {
		select {
		case <-finishDone:
			return false
		default:
			return true
		}
	}, "semantic finish waiting on conversation state")
	requireDBQuerySucceeds(t, sp, "semantic finish parked behind conversation write")

	close(releaseChange)
	requireSignal(t, finishDone, "semantic finish")
	if err := requireErr(t, changeDone, "conversation change"); err != nil {
		t.Fatalf("changeConv: %v", err)
	}
	if status := requireCode(t, pinDone, "inbox pin"); status != http.StatusOK {
		t.Fatalf("inboxPin status = %d, want 200", status)
	}

	c, ok := h.store.conv(conv)
	if !ok || !c.Pinned {
		t.Fatalf("pinned conversation state not persisted: %+v ok=%t", c, ok)
	}
	var fired bool
	for _, trig := range extTriggers(sp, watchSource) {
		if trig.WatchRuleID == ruleID {
			fired = true
		}
	}
	if !fired {
		t.Fatal("semantic rule trigger missing after concurrent conversation write")
	}
	requireHealthyDB(t, sp)
}

func requireCode(t *testing.T, ch <-chan int, label string) int {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for %s", label)
		return 0
	}
}
