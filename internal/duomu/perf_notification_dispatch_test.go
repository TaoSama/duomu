package duomu

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

func TestSuperNotificationDispatchDoesNotWaitForWebhook(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	defer close(release)

	sp := &Super{st: &State{Settings: Settings{NotifyWebhook: webhook.URL}}, notifyBuf: []notice{{text: "notice"}}}
	returned := make(chan struct{})
	go func() {
		sp.sendNotifications()
		close(returned)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("notification never reached Webhook")
	}
	select {
	case <-returned:
	case <-time.After(750 * time.Millisecond):
		t.Fatal("notification dispatch is blocked on Webhook")
	}
}

func TestSuperKeepsDispatchingAndSavingWhileNotificationsStall(t *testing.T) {
	larkStarted := fakeLark(t)
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = auth ]; then echo '{\"identities\":{\"bot\":{\"available\":true},\"user\":{\"openId\":\"ou_test\"}}}'; exit 0; fi\n" +
		"printf started > " + shellQuote(larkStarted) + "\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(larkStarted), "lark-cli"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	webhookStarted := make(chan struct{}, 1)
	release := make(chan struct{})
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case webhookStarted <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	defer close(release)

	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	pane := f.add("router", routerLabel, routerName, "claude", sp.routerDir())
	p := f.panes[pane]
	p.sim = true
	sp.st.Settings.NotifyWebhook, sp.st.Settings.NotifyLark = webhook.URL, true
	sp.notifyBuf = []notice{{text: "notice"}}

	ctx, cancel := context.WithCancel(t.Context())
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		sp.Run(ctx)
	}()
	defer func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(6 * time.Second):
			t.Error("scheduler did not shut down")
		}
	}()
	select {
	case <-webhookStarted:
	case <-time.After(4 * time.Second):
		t.Fatal("Webhook did not start independently of Feishu")
	}
	waitFor(t, "Feishu subprocess to start", func() bool { return isFile(larkStarted) })

	sp.mu.Lock()
	sp.st.Timers = append(sp.st.Timers, &Timer{
		ID: "m1", Spec: "every 1h", Enabled: true, NextRun: time.Now(),
		Thread: mainThread, Text: "scheduled check",
	})
	sp.mu.Unlock()
	req := httptest.NewRequest(http.MethodPost, "/api/super/say", strings.NewReader(`{"text":"incoming task"}`)).WithContext(t.Context())
	rec := httptest.NewRecorder()
	sp.s.superSay(rec, req)
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("say = %d %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(strings.Join(snapshotSaid(f, p), "\n"), "incoming task") {
			var runs int
			if err := sp.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM timer_runs WHERE timer_id = 'm1'").Scan(&runs); err != nil {
				t.Fatal(err)
			}
			if runs == 1 {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Router prompt or timer history did not advance while Feishu and Webhook were blocked")
}

func TestAPNSAlertDoesNotWaitForBrowserPush(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	withPush(t, sp)
	fr := withAPNSRelay(t, sp, "", "")
	sp.apns.regs["ios-1"] = &apnsReg{
		ID: "ios-1", Device: "ios-1", DeviceToken: strings.Repeat("ab", 32),
		Environment: apns.EnvProduction, AlertsEnabled: true,
	}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	sp.push.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})}
	defer func() {
		close(release)
		sp.notifications.stop()
		sp.notifications.wg.Wait()
	}()

	sp.mu.Lock()
	e := sp.addEntryReplyLocked("collie", mainThread, "approve this change", "", "", nil, nil, true)
	sp.mu.Unlock()
	sp.sendNotifications()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("browser push never entered the blocked transport")
	}
	got := fr.wait(1)[0]
	if got.PushType != apns.PushTypeAlert || got.Alert.Hash != "#/d/"+e.ID {
		t.Fatalf("APNs alert = %+v", got)
	}
}

func TestNotificationChannelsFilterDeferredRemindersIndependently(t *testing.T) {
	now := time.Now()
	at := now.Add(-2 * remindAge)
	items := []PendingItem{
		{ID: "e1", At: at, Summary: "deferred reminder"},
		{ID: "e2", At: at, Summary: "active reminder"},
	}
	sp := &Super{st: &State{Deferred: []string{items[0].ID}}}
	batch := []notice{{remind: items[0].ID, text: reminderText(items, false), reminderItems: items, reminderAt: now}}
	for _, toPush := range []bool{false, true} {
		ready := sp.readyNotices(batch, "", toPush)
		if len(ready) != 1 || ready[0].remind != "e2" || ready[0].text != reminderText([]PendingItem{{Summary: "active reminder"}}, false) {
			t.Fatalf("reminder for push=%t = %+v", toPush, ready)
		}
	}
}
