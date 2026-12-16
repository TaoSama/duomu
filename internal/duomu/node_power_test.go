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
			name: "lid closed and causes sleep",
			out: `+-o IOPMrootDomain  <class IOPMrootDomain, id 0x100000112, registered, matched, active, busy 0 (0 ms), retain 66>
    {
      "AppleClamshellCausesSleep" = Yes
      "AppleClamshellState" = Yes
      "SleepDisabled" = No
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
			name: "lid closed but SleepDisabled=Yes (pmset disablesleep 1)",
			out: `      "AppleClamshellCausesSleep" = Yes
      "AppleClamshellState" = Yes
      "SleepDisabled" = Yes`,
			want: false,
		},
		{
			name: "lid open laptop",
			out: `      "AppleClamshellCausesSleep" = Yes
      "AppleClamshellState" = No
      "SleepDisabled" = No
      "Last Sleep Reason" = "Maintenance Sleep"`,
			want: false,
		},
		{
			name: "clamshell docked with external monitor",
			out: `      "AppleClamshellCausesSleep" = No
      "AppleClamshellState" = Yes
      "SleepDisabled" = No`,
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

func TestIsDarwinDarkWakeState(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{
			name: "darkwake CPU and Network without Graphics",
			out: `Current System Capabilities are: CPU Network
Current Power State: 3`,
			want: true,
		},
		{
			name: "darkwake CPU only",
			out: `Current System Capabilities are: CPU
Current Power State: 3`,
			want: true,
		},
		{
			name: "full wake with Graphics",
			out: `Current System Capabilities are: CPU Graphics Audio Network 
Current Power State: 4`,
			want: false,
		},
		{
			name: "empty output fails open",
			out:  "",
			want: false,
		},
		{
			name: "unexpected output fails open",
			out:  "Current Power State: 4",
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isDarwinDarkWakeState(tc.out); got != tc.want {
				t.Fatalf("isDarwinDarkWakeState() = %v, want %v", got, tc.want)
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
		ok := waitForDialResume(context.Background(), 5*time.Millisecond,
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

	t.Run("context cancel exits cleanly while paused", func(t *testing.T) {
		nodeDialPaused = func(context.Context) bool { return true }
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		var pauses, resumes int
		ok := waitForDialResume(ctx, time.Second,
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
