package duomu

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestIsDarwinClamshellSleep(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{
			name: "lid closed and causes sleep (DarkWake)",
			out: `+-o IOPMrootDomain  <class IOPMrootDomain, id 0x100000112, registered, matched, active, busy 0 (0 ms), retain 66>
    {
      "AppleClamshellCausesSleep" = Yes
      "AppleClamshellState" = Yes
      "Last Sleep Reason" = "Maintenance Sleep"
    }`,
			want: true,
		},
		{
			name: "lid closed with tree pipe prefix",
			out: `  |   "AppleClamshellState" = Yes
  |   "AppleClamshellCausesSleep" = Yes`,
			want: true,
		},
		{
			name: "lid open laptop",
			out: `      "AppleClamshellCausesSleep" = Yes
      "AppleClamshellState" = No
      "Last Sleep Reason" = "Maintenance Sleep"`,
			want: false,
		},
		{
			name: "clamshell docked with external monitor",
			out: `      "AppleClamshellCausesSleep" = No
      "AppleClamshellState" = Yes`,
			want: false,
		},
		{
			name: "desktop mac without clamshell keys",
			out: `      "IOSleepSupported" = Yes
      "SleepDisabled" = Yes
      "Wake Type" = "UserActivity Assertion"`,
			want: false,
		},
		{
			name: "empty or malformed output fails open",
			out:  "",
			want: false,
		},
		{
			name: "substring inside another value does not trigger",
			out:  `      "Notes" = "\"AppleClamshellState\" = Yes; \"AppleClamshellCausesSleep\" = Yes"`,
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isDarwinClamshellSleep(tc.out); got != tc.want {
				t.Fatalf("isDarwinClamshellSleep() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAllowDarkwakeEnv(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	cases := []struct {
		name      string
		duomuVal  *string
		legacyVal *string
		want      bool
	}{
		{name: "unset", want: false},
		{name: "duomu 1", duomuVal: strPtr("1"), want: true},
		{name: "duomu true", duomuVal: strPtr("TRUE"), want: true},
		{name: "duomu yes", duomuVal: strPtr("yes"), want: true},
		{name: "duomu 0", duomuVal: strPtr("0"), want: false},
		{name: "legacy fallback", legacyVal: strPtr("1"), want: true},
		{name: "duomu empty overrides legacy", duomuVal: strPtr(""), legacyVal: strPtr("1"), want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DUOMU_ALLOW_DARKWAKE", "")
			t.Setenv("COLLIE_ALLOW_DARKWAKE", "")
			unsetDuomuEnv("ALLOW_DARKWAKE")
			if tc.legacyVal != nil {
				t.Setenv("COLLIE_ALLOW_DARKWAKE", *tc.legacyVal)
			}
			if tc.duomuVal != nil {
				t.Setenv("DUOMU_ALLOW_DARKWAKE", *tc.duomuVal)
			}
			if got := allowDarkwakeEnv(); got != tc.want {
				t.Fatalf("allowDarkwakeEnv() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWaitForDialResume(t *testing.T) {
	orig := nodeDialPaused
	t.Cleanup(func() { nodeDialPaused = orig })

	t.Run("pauses until wake then resumes once", func(t *testing.T) {
		var checks atomic.Int32
		nodeDialPaused = func(context.Context) bool {
			return checks.Add(1) <= 2
		}
		var pauses, resumes int
		ok := waitForDialResume(context.Background(), false, 5*time.Millisecond,
			func() { pauses++ },
			func() { resumes++ },
		)
		if !ok {
			t.Fatal("waitForDialResume() = false, want true")
		}
		if pauses != 1 || resumes != 1 {
			t.Fatalf("callbacks = (pauses=%d, resumes=%d), want (1, 1)", pauses, resumes)
		}
		if got := checks.Load(); got != 3 {
			t.Fatalf("checks = %d, want 3", got)
		}
	})

	t.Run("allowDarkwake bypasses check", func(t *testing.T) {
		var called atomic.Bool
		nodeDialPaused = func(context.Context) bool {
			called.Store(true)
			return true
		}
		if !waitForDialResume(context.Background(), true, 5*time.Millisecond, nil, nil) {
			t.Fatal("waitForDialResume(allowDarkwake=true) = false, want true")
		}
		if called.Load() {
			t.Fatal("nodeDialPaused called despite allowDarkwake=true")
		}
	})

	t.Run("context cancel exits cleanly while paused", func(t *testing.T) {
		nodeDialPaused = func(context.Context) bool { return true }
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		var pauses, resumes int
		ok := waitForDialResume(ctx, false, time.Second,
			func() { pauses++ },
			func() { resumes++ },
		)
		if ok {
			t.Fatal("waitForDialResume() = true on canceled ctx, want false")
		}
		if pauses != 1 || resumes != 0 {
			t.Fatalf("callbacks = (pauses=%d, resumes=%d), want (1, 0)", pauses, resumes)
		}
	})
}

func TestPlatformNodeDialPausedCallable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := platformNodeDialPaused(ctx)
	t.Logf("platformNodeDialPaused() = %v", got)
}
