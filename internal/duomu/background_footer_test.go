package duomu

import "testing"

func TestBackgroundFooterRunningLineAndScanWindow(t *testing.T) {
	agyFooter := "? for shortcuts   auto · Gemini 4 Neon · xhigh · 1 task(s) · /tasks"
	for _, tc := range []struct {
		name   string
		screen string
		want   bool
	}{
		{
			name:   "live running row at the bottom",
			screen: "some transcript above\n● [20:15:03] go test ./... running",
			want:   true,
		},
		{
			name:   "live running row just above the prompt",
			screen: "● [20:15:03] go test ./... running\n❯",
			want:   true,
		},
		{
			name:   "running row too high up is transcript history",
			screen: "● [20:15:03] go test ./... running\nline two\n❯",
			want:   false,
		},
		{
			name:   "running row without timestamp is not matched",
			screen: "● go test ./... running",
			want:   false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasBackground(tc.screen); got != tc.want {
				t.Fatalf("hasBackground = %v, want %v", got, tc.want)
			}
		})
	}

	// A wrapped footer sitting beyond the old four-line window but inside the
	// widened eight-line window must still keep the completion waiting.
	screen := agyFooter
	for i := 0; i < 5; i++ {
		screen += "\npadded transcript line " + string(rune('a'+i))
	}
	if !hasBackground(screen) {
		t.Fatal("a wrapped footer inside the scan window was not detected")
	}
	if got := backgroundFooter(screen); got == "" || got != agyFooter {
		t.Fatalf("footer = %q, want %q", got, agyFooter)
	}
}
