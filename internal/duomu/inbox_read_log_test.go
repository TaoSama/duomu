package duomu

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestInboxReadOutcome(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithTimeout(t.Context(), 0)
	defer stop()
	// The peer reports both ends of a context as its own timeout.
	timeout := extproto.Errorf(extproto.ErrTimeout, "inbox: context done")
	for want, got := range map[string]string{
		"ok":                    inboxReadOutcome(t.Context(), nil),
		"browser_left":          inboxReadOutcome(canceled, timeout),
		"deadline":              inboxReadOutcome(expired, timeout),
		extproto.ErrNotSignedIn: inboxReadOutcome(t.Context(), extproto.Errorf(extproto.ErrNotSignedIn, "no")),
		"error":                 inboxReadOutcome(t.Context(), context.Canceled),
	} {
		if got != want {
			t.Errorf("outcome = %q, want %q", got, want)
		}
	}
}

func TestLogInboxReadSaysWhereTheTimeWent(t *testing.T) {
	var out bytes.Buffer
	before := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(before)

	logInboxRead(larkxID, false, 200*time.Millisecond, inboxRecentResult{connector: 150 * time.Millisecond}, "ok")
	if out.Len() != 0 {
		t.Fatalf("a quick read was logged: %s", out.String())
	}
	logInboxRead(larkxID, true, 3*time.Second, inboxRecentResult{connector: 2900 * time.Millisecond, extension: 400 * time.Millisecond}, "ok")
	if want := "ext=larkx page=older outcome=ok total_ms=3000 connector_ms=2900 extension_ms=400 relay_ms=2500 hub_ms=100"; !strings.Contains(out.String(), want) {
		t.Fatalf("log = %q, want %q", out.String(), want)
	}
	out.Reset()
	logInboxRead(larkxID, false, 8*time.Second, inboxRecentResult{connector: 8 * time.Second}, "deadline")
	if want := "outcome=deadline total_ms=8000 connector_ms=8000 extension_ms=unknown relay_ms=unknown"; !strings.Contains(out.String(), want) {
		t.Fatalf("log = %q, want %q", out.String(), want)
	}
}
