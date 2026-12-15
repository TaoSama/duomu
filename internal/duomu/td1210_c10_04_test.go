package duomu

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// td104RuleLine is a long enough rule to be recognized by ruleRe (12+ box
// drawing horizontal runes).
const td104RuleLine = "──────────────────────────────────────────────────────────────────────────────"

// td104TrustScreen is a cursor trust menu with a "Yes, I trust this folder"
// choice and the footer that makes visibleApproval accept it as live.
const td104TrustScreen = "Do you trust this folder?\n" +
	"❯ No, exit\n" +
	"  Yes, I trust this folder\n" +
	"Enter to confirm · Esc to cancel"

// td104SendCountConn counts pane.send_keys writes across fresh connections.
// The wrapped failSendKeysConn supplies the ambiguous transport failure.
type td104SendCountConn struct {
	net.Conn
	sends *atomic.Int32
}

func (c *td104SendCountConn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(`"pane.send_keys"`)) {
		c.sends.Add(1)
	}
	return c.Conn.Write(p)
}

// td104InstallSendFailure wraps the fake herdr dialer so send_keys fails. It
// returns a counter of send attempts shared across fresh connections.
func td104InstallSendFailure(t *testing.T, sp *Super) *atomic.Int32 {
	t.Helper()
	var sends atomic.Int32
	base := sp.s.herdr.local.conn.dial
	sp.s.herdr.local.conn.dial = func(ctx context.Context) (net.Conn, error) {
		c, err := base(ctx)
		if err != nil {
			return nil, err
		}
		return &td104SendCountConn{Conn: failSendKeysConn{Conn: c}, sends: &sends}, nil
	}
	return &sends
}

func TestC1004ApprovalQuestionSkipsTitlelessEdgeAboveOptions(t *testing.T) {
	t.Parallel()

	t.Run("bare horizontal rule immediately above options keeps question above", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Working on the deployment now.",
			"Do you want to allow this command?",
			td104RuleLine,
			"❯ 1. Yes, proceed",
			"  2. No, cancel",
			"Enter to confirm · Esc to cancel",
		}, "\n")
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want 2", a.Choices)
		}
		for _, want := range []string{
			"Working on the deployment now.",
			"Do you want to allow this command?",
		} {
			if !strings.Contains(a.Question, want) {
				t.Fatalf("question %q missing %q", a.Question, want)
			}
		}
		if strings.TrimSpace(a.Question) == "" {
			t.Fatal("question was cleared by the titleless rule")
		}
	})

	t.Run("box bottom edge immediately above options keeps boxed question", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"╭" + strings.Repeat("─", 76) + "╮",
			"│ Do you want to allow the deployment command?                    │",
			"│ kubectl apply -f deploy.yaml                                    │",
			"╰" + strings.Repeat("─", 76) + "╯",
			"❯ 1. Yes, proceed",
			"  2. No, cancel",
			"Enter to confirm · Esc to cancel",
		}, "\n")
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want 2", a.Choices)
		}
		for _, want := range []string{
			"Do you want to allow the deployment command?",
			"kubectl apply -f deploy.yaml",
		} {
			if !strings.Contains(a.Question, want) {
				t.Fatalf("question %q missing %q", a.Question, want)
			}
		}
		if strings.TrimSpace(a.Question) == "" {
			t.Fatal("question was cleared by the box bottom edge")
		}
	})
}

func TestC1004ApprovalQuestionKeepsNormalBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("titled rule stays the boundary and supplies its heading", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"● Stop Task (task-1)",
			"  ⎿  Stopped task-1",
			"╭─ Confirm deployment " + strings.Repeat("─", 40) + "╮",
			"│ Target: staging",
			"│ ❯ 1. Yes",
			"│   2. No",
			"╰" + strings.Repeat("─", 70) + "╯",
		}, "\n")
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want 2", a.Choices)
		}
		if want := " Confirm deployment\n\n Target: staging"; a.Question != want {
			t.Fatalf("question = %q, want %q", a.Question, want)
		}
		if strings.Contains(a.Question, "Stop Task") {
			t.Fatalf("prior tool output leaked into titled boundary: %q", a.Question)
		}
	})

	t.Run("titleless rule with prose below it stays the boundary", func(t *testing.T) {
		t.Parallel()
		screen := strings.Join([]string{
			"Old tool output that must not appear.",
			td104RuleLine,
			"Do you want to proceed with the migration?",
			"",
			"❯ 1. Yes",
			"  2. No",
			"Enter to confirm · Esc to cancel",
		}, "\n")
		a := parseApproval(screen)
		if len(a.Choices) != 2 {
			t.Fatalf("choices = %+v, want 2", a.Choices)
		}
		if want := "Do you want to proceed with the migration?"; a.Question != want {
			t.Fatalf("question = %q, want %q", a.Question, want)
		}
		if strings.Contains(a.Question, "Old tool output") {
			t.Fatalf("rule with body below leaked prior output: %q", a.Question)
		}
	})
}

func TestC1004SubmitTrustGuardedFuzzyErrorSubmitsOnce(t *testing.T) {
	sp, f, w, _ := decisionTestSuper(t)
	a, ok := visibleApproval(td104TrustScreen)
	if !ok {
		t.Fatalf("trust screen not visible: %+v", parseApproval(td104TrustScreen))
	}
	f.mu.Lock()
	f.panes[w.PaneID].screen = td104TrustScreen
	f.mu.Unlock()
	sends := td104InstallSendFailure(t, sp)

	if sp.submitTrustGuarded(context.Background(), w.PaneID, a, "/tmp/proj", nil) {
		t.Fatal("fuzzy send error must return false")
	}
	if got := sends.Load(); got != 1 {
		t.Fatalf("send attempts = %d, want exactly 1", got)
	}
	if reads := f.count("pane.read"); reads != 1 {
		t.Fatalf("pane.read calls = %d, want 1", reads)
	}

	// The next tick must be deduped by the recorded signature.
	if sp.submitTrustGuarded(context.Background(), w.PaneID, a, "/tmp/proj", nil) {
		t.Fatal("same-signature retry after fuzzy error must be suppressed")
	}
	if got := sends.Load(); got != 1 {
		t.Fatalf("send attempts after retry = %d, want still 1", got)
	}
	if reads := f.count("pane.read"); reads != 1 {
		t.Fatalf("pane.read calls after retry = %d, want still 1", reads)
	}

	sp.mu.Lock()
	gotSig := sp.lastTrust[w.PaneID]
	sp.mu.Unlock()
	if want := askSig(a); gotSig != want {
		t.Fatalf("lastTrust = %q, want %q", gotSig, want)
	}
}

func TestC1004SubmitTrustGuardedFuzzyErrorLastAnswerByPaneKind(t *testing.T) {
	fixed := time.Date(2026, 12, 10, 1, 2, 3, 0, time.UTC)

	t.Run("worker pane records trust but leaves lastAnswer untouched", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		sp.nowFn = func() time.Time { return fixed }
		a, ok := visibleApproval(td104TrustScreen)
		if !ok {
			t.Fatal("trust screen not visible")
		}
		f.mu.Lock()
		f.panes[w.PaneID].screen = td104TrustScreen
		f.mu.Unlock()
		marker := fixed.Add(-time.Minute)
		sp.mu.Lock()
		sp.lastAnswer = map[string]time.Time{w.PaneID: marker}
		sp.mu.Unlock()
		td104InstallSendFailure(t, sp)

		if sp.submitTrustGuarded(context.Background(), w.PaneID, a, "/tmp/proj", nil) {
			t.Fatal("fuzzy send error must return false")
		}
		sp.mu.Lock()
		ans := sp.lastAnswer[w.PaneID]
		sp.mu.Unlock()
		if !ans.Equal(marker) {
			t.Fatalf("worker lastAnswer = %v, want unchanged %v", ans, marker)
		}
	})

	t.Run("non-worker pane records trust and updates lastAnswer", func(t *testing.T) {
		sp, f, _, _ := decisionTestSuper(t)
		sp.nowFn = func() time.Time { return fixed }
		other := f.add("w9", "router-label", "router-agent", "claude", "/")
		a, ok := visibleApproval(td104TrustScreen)
		if !ok {
			t.Fatal("trust screen not visible")
		}
		f.mu.Lock()
		f.panes[other].screen = td104TrustScreen
		f.mu.Unlock()
		if name := sp.workerByPaneLocked(other); name != "" {
			t.Fatalf("fixture pane %s unexpectedly maps to worker %q", other, name)
		}
		td104InstallSendFailure(t, sp)

		if sp.submitTrustGuarded(context.Background(), other, a, "/tmp/proj", nil) {
			t.Fatal("fuzzy send error must return false")
		}
		sp.mu.Lock()
		ans := sp.lastAnswer[other]
		sig := sp.lastTrust[other]
		sp.mu.Unlock()
		if !ans.Equal(fixed) {
			t.Fatalf("non-worker lastAnswer = %v, want %v", ans, fixed)
		}
		if want := askSig(a); sig != want {
			t.Fatalf("lastTrust = %q, want %q", sig, want)
		}
	})
}

func TestC1004SubmitTrustGuardedExcludedErrorsKeepSemantics(t *testing.T) {
	t.Run("errNotAsking returns true and records nothing", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		a, ok := visibleApproval(td104TrustScreen)
		if !ok {
			t.Fatal("trust screen not visible")
		}
		f.mu.Lock()
		f.panes[w.PaneID].screen = td104TrustScreen
		f.mu.Unlock()

		got := sp.submitTrustGuarded(context.Background(), w.PaneID, a, "/tmp/proj",
			func() error { return errNotAsking })
		if !got {
			t.Fatal("errNotAsking must keep returning true")
		}
		sp.mu.Lock()
		_, hasTrust := sp.lastTrust[w.PaneID]
		_, hasAnswer := sp.lastAnswer[w.PaneID]
		sp.mu.Unlock()
		if hasTrust {
			t.Fatal("errNotAsking must not record lastTrust")
		}
		if hasAnswer {
			t.Fatal("errNotAsking must not record lastAnswer")
		}
	})

	t.Run("errAutoApproveStopped returns false and records nothing", func(t *testing.T) {
		sp, f, w, _ := decisionTestSuper(t)
		a, ok := visibleApproval(td104TrustScreen)
		if !ok {
			t.Fatal("trust screen not visible")
		}
		f.mu.Lock()
		f.panes[w.PaneID].screen = td104TrustScreen
		f.mu.Unlock()

		got := sp.submitTrustGuarded(context.Background(), w.PaneID, a, "/tmp/proj",
			func() error { return errAutoApproveStopped })
		if got {
			t.Fatal("errAutoApproveStopped must keep returning false")
		}
		sp.mu.Lock()
		_, hasTrust := sp.lastTrust[w.PaneID]
		_, hasAnswer := sp.lastAnswer[w.PaneID]
		sp.mu.Unlock()
		if hasTrust {
			t.Fatal("errAutoApproveStopped must not record lastTrust")
		}
		if hasAnswer {
			t.Fatal("errAutoApproveStopped must not record lastAnswer")
		}
	})
}
