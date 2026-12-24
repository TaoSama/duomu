package duomu

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

func TestRouterQuotaDialogPushResumesAfterFailoverDropsIt(t *testing.T) {
	f := newFakeHerdr(t)
	sp := newRouterTestSuper(t, f)
	ps := withPush(t, sp)
	relay := withAPNSRelay(t, sp, "", "")
	sp.apns.regs["ios-test"] = &apnsReg{
		ID: "ios-test", Device: "ios-test", DeviceToken: strings.Repeat("aa", 32),
		Environment: apns.EnvProduction, AlertsEnabled: true,
	}
	sp.st.Settings.RouterKind = "antigravity"
	sp.st.Settings.RouterFailover = defaultRouterFailoverPolicy()
	sp.st.Settings.RouterFailover.Enabled = true
	sp.st.Settings.Paused = true
	pane := f.add("ws", routerLabel, routerName, "agy", sp.routerCwd(""))
	sp.push.status[pane] = "blocked"
	sp.push.dialogs[pane] = time.Now().Add(-pushSettle)
	f.mu.Lock()
	f.panes[pane].status = "blocked"
	f.panes[pane].screen = agyScreenshotTruncatedQuotaDialog
	f.mu.Unlock()

	// Keep both transports queued until the dialog has been read and failover resumes.
	hold := make(chan struct{})
	t.Cleanup(func() {
		sp.notifications.stop()
		sp.notifications.wg.Wait()
	})
	for _, lane := range []string{"web push", "APNs"} {
		sp.notifications.enqueue(lane, notificationPushWait, func(ctx context.Context) error {
			select {
			case <-hold:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	sp.sendNotificationsNow()
	queued := func() bool {
		sp.notifications.mu.Lock()
		defer sp.notifications.mu.Unlock()
		for _, channel := range []string{"web push", "APNs"} {
			lane := sp.notifications.lanes[channel]
			if len(lane.pending) == 0 || lane.pending[len(lane.pending)-1].timeout != notificationPushWait {
				return false
			}
		}
		sp.push.mu.Lock()
		defer sp.push.mu.Unlock()
		return len(sp.push.pushed) == 1
	}
	for deadline := time.Now().Add(5 * time.Second); !queued(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("dialog notification did not prepare for both transports")
		}
	}
	setPaused := func(paused bool) {
		sp.mu.Lock()
		sp.st.Settings.Paused = paused
		sp.mu.Unlock()
	}
	assertNoPushes := func() {
		t.Helper()
		if got := ps.take(); len(got) != 0 {
			t.Fatalf("unexpected Web Push: %+v", got)
		}
		if got := relay.take(); len(got) != 0 {
			t.Fatalf("unexpected APNs push: %+v", got)
		}
	}
	setPaused(false)
	close(hold)
	sp.notifications.wg.Wait()
	sp.sendNotificationsNow()
	sp.notifications.wg.Wait()
	assertNoPushes()

	// The same dialog stays blocked through both transitions.
	setPaused(true)
	sp.sendNotificationsNow()
	sp.notifications.wg.Wait()
	web, ios := ps.take(), relay.take()
	if len(web) != 1 || web[0].Tag != pane {
		t.Fatalf("expected one Web Push for the quota dialog, got %+v", web)
	}
	if len(ios) != 1 || ios[0].Alert == nil || ios[0].Alert.Tag != pane {
		t.Fatalf("expected one APNs alert for the quota dialog, got %+v", ios)
	}
	setPaused(false)
	sp.sendNotificationsNow()
	setPaused(true)
	sp.sendNotificationsNow()
	sp.notifications.wg.Wait()
	assertNoPushes()
}
