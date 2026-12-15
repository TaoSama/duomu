package duomu

import (
	"strings"
	"testing"
	"time"
)

func TestResetTimeTurnBoundAndDelayedNear24h(t *testing.T) {
	const (
		near24h         = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h57m)"
		near24h59       = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h59m)"
		midnightNear24h = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 23:59 UTC (in 23h57m)"
		near24h15m      = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC (in 23h45m)"
		clockOnly0002   = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 00:02 UTC 后重试"
		midday3h15m     = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 11:02 UTC (in 3h15m)"
		weekdayMon      = "You've hit your weekly limit · resets Mon 12:00am"
		weekdayTue3h15m = "You've hit your weekly limit · resets Tue 11:02am UTC (in 3h15m)"
	)
	utc := func(d, h, m, s int) time.Time { return time.Date(2026, 12, d, h, m, s, 0, time.UTC) }

	for _, tc := range []struct {
		name      string
		line      string
		createdAt time.Time
		turnAt    time.Time
		reportAt  time.Time
		stopAt    time.Time
		readAt    time.Time
		wantAt    time.Time
	}{
		{"no anchor 8m past near-24h reset falls back bounded", near24h, time.Time{}, time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 10, 0), utc(8, 0, 11, 0)},
		{"old worker (>24h) 58m past near-24h reset falls back bounded", near24h, utc(6, 23, 0, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 1, 0, 0), utc(8, 1, 1, 0)},
		{"old worker (>24h) midnight-wrapped near-24h 8m past reset falls back bounded", midnightNear24h, utc(7, 22, 0, 0), time.Time{}, time.Time{}, time.Time{}, utc(9, 0, 7, 0), utc(9, 0, 8, 0)},
		{"old worker (>24h) without StopAt 8m past reset falls back bounded", near24h, utc(6, 23, 0, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 10, 0), utc(8, 0, 11, 0)},
		{"worker created at turn start read 24h05m later (8m past reset) falls back bounded", near24h, utc(7, 0, 5, 10), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 10, 0), utc(8, 0, 11, 0)},
		{"fresh fast turn without working tick or StopAt commits to tomorrow", near24h, utc(7, 0, 4, 50), time.Time{}, time.Time{}, time.Time{}, utc(7, 0, 5, 0), utc(8, 0, 3, 0)},
		{"fresh fast turn 15m past clock commits to tomorrow", near24h15m, utc(7, 0, 16, 0), time.Time{}, time.Time{}, time.Time{}, utc(7, 0, 17, 0), utc(8, 0, 3, 0)},
		{"old worker with recent TurnAt commits to tomorrow", near24h, utc(5, 12, 0, 0), utc(7, 0, 4, 50), time.Time{}, time.Time{}, utc(7, 0, 5, 0), utc(8, 0, 3, 0)},
		{"old worker with recent ReportAt commits to tomorrow", near24h, utc(5, 12, 0, 0), time.Time{}, utc(7, 0, 4, 50), time.Time{}, utc(7, 0, 5, 0), utc(8, 0, 3, 0)},
		{"hub outage after persisted StopAt resolves bounded 8m after reset", near24h, utc(6, 20, 0, 0), time.Time{}, time.Time{}, utc(7, 0, 5, 0), utc(8, 0, 10, 0), utc(8, 0, 11, 0)},
		// r4 P1-1: exact clock equality & clock-only must obey turn start bound minAt.
		{"exact clock equality with relDur and recent minAt commits to tomorrow", near24h59, utc(8, 0, 1, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 2, 0), utc(9, 0, 3, 0)},
		{"exact clock equality with relDur and old turn stays today", near24h59, utc(7, 0, 0, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 2, 0), utc(8, 0, 3, 0)},
		{"clock-only reset preceding turn start rolls to tomorrow", clockOnly0002, utc(8, 0, 5, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 6, 0), utc(9, 0, 3, 0)},
		{"clock-only reset inside same turn stays today within grace", clockOnly0002, utc(8, 0, 0, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 6, 0), utc(8, 0, 7, 0)},
		{"weekday reset preceding turn start rolls to next week", weekdayMon, utc(7, 0, 3, 0), time.Time{}, time.Time{}, time.Time{}, utc(7, 0, 4, 0), utc(14, 0, 1, 0)},
		// r4 Pre-existing #1: upper bound on next excludes impossible future emission (paired immediate vs late read).
		{"paired immediate read of midday 3h15m reset commits to today 11:03", midday3h15m, utc(8, 7, 40, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 7, 47, 0), utc(8, 11, 3, 0)},
		{"paired late read 23:30 of midday 3h15m reset excludes tomorrow via upper bound", midday3h15m, utc(8, 7, 40, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 23, 30, 0), utc(8, 23, 31, 0)},
		{"cross-midnight late read 00:30 of midday 3h15m reset excludes today via upper bound", midday3h15m, utc(7, 7, 40, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 0, 30, 0), utc(8, 0, 31, 0)},
		// r5 P1-2: when both prev and next violate [minAt, maxAt], fall back bounded instead of sleeping 14h+.
		{"incompatible later TurnAt and future next emission falls back bounded", midday3h15m, utc(8, 7, 40, 0), utc(8, 20, 30, 0), time.Time{}, time.Time{}, utc(8, 20, 30, 0), utc(8, 20, 31, 0)},
		// r5 Pre-existing #2: weekday reset with relative duration uses [minAt, maxAt] on same-day and same-week delayed reads.
		{"weekday with relDur read late same day excludes next week", weekdayTue3h15m, utc(8, 7, 40, 0), time.Time{}, time.Time{}, time.Time{}, utc(8, 23, 30, 0), utc(8, 23, 31, 0)},
		{"weekday with relDur read 2d later in same week excludes next week", weekdayTue3h15m, utc(8, 7, 40, 0), time.Time{}, time.Time{}, time.Time{}, utc(10, 10, 0, 0), utc(10, 10, 1, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, w := resumeTestSuper()
			w.CreatedAt, w.TurnAt, w.ReportAt = tc.createdAt, tc.turnAt, tc.reportAt
			if !tc.stopAt.IsZero() {
				w.Background = &workerBackgroundWait{Since: tc.stopAt, StopAt: tc.stopAt}
			}
			sp.workerStoppedLocked(w, tc.line, "", tc.readAt)
			if !w.ResumeAt.Equal(tc.wantAt) || w.Resumed != 1 {
				t.Fatalf("plan %v resumed %d, want %v (1)", w.ResumeAt, w.Resumed, tc.wantAt)
			}
			if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
				t.Fatalf("Router heard %q", heard)
			}
		})
	}
}

func TestTickNear24hDelayed8mFastTurnDeliveryAndCarryOnIdleToIdle(t *testing.T) {
	t.Run("old worker delayed 8m past near-24h reset falls back bounded", func(t *testing.T) {
		_, sp, p := simAgent(t)
		sp.st.Settings.Paused = false
		clock := time.Now().UTC().Truncate(time.Minute).Add(-8 * time.Minute).Format("15:04")
		w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "working", PaneID: "wA:p1", CreatedAt: time.Now().Add(-25 * time.Hour)}
		sp.st.Workers[w.Name] = w
		p.sim, p.status, p.detection = false, "idle", "working"
		p.screen = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h57m)\n❯"

		sp.tick(t.Context())
		w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		sp.tick(t.Context())

		wait := time.Until(w.ResumeAt)
		if wait < 30*time.Second || wait > 2*time.Minute || w.Resumed != 1 {
			t.Fatalf("delayed 8m first observation planned %v (in %v, resumed=%d), want bounded ~1m fallback", w.ResumeAt, wait, w.Resumed)
		}
	})

	t.Run("fresh fast turn without working tick commits to tomorrow", func(t *testing.T) {
		_, sp, p := simAgent(t)
		sp.st.Settings.Paused = false
		clock := time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Minute).Format("15:04")
		w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "working", PaneID: "wA:p1", CreatedAt: time.Now().Add(-10 * time.Second)}
		sp.st.Workers[w.Name] = w
		p.sim, p.status, p.detection = false, "idle", "working"
		p.screen = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h57m)\n❯"

		sp.tick(t.Context())
		w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		sp.tick(t.Context())

		wait := time.Until(w.ResumeAt)
		if wait < 23*time.Hour || wait > 24*time.Hour+2*time.Minute || w.Resumed != 1 {
			t.Fatalf("fresh fast turn planned %v (in %v, resumed=%d), want tomorrow (~23h58m)", w.ResumeAt, wait, w.Resumed)
		}
	})

	t.Run("successful delivery records TurnAt on old worker so immediate near-24h 429 commits to tomorrow", func(t *testing.T) {
		_, sp, p := simAgent(t)
		sp.st.Settings.Paused = false
		clock := time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Minute).Format("15:04")
		w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", CreatedAt: time.Now().Add(-48 * time.Hour), CompletionSeq: 1}
		sp.st.Workers[w.Name] = w
		p.status, p.completionSeq, p.detection = "idle", 1, "working"
		trig := sp.Ingest("system", w.Thread, routerName, "follow up", "", w.Name, w.Name)

		sp.tick(t.Context())
		if trig.Status != "delivered" || w.TurnAt.IsZero() {
			t.Fatalf("delivery status=%q turnAt=%v, want delivered with non-zero TurnAt", trig.Status, w.TurnAt)
		}
		p.sim, p.status, p.completionSeq = false, "idle", 2
		p.screen = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h57m)\n❯"
		sp.tick(t.Context())
		if w.Background == nil {
			t.Fatalf("tick did not start settlement wait after delivered turn hit 429")
		}
		w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		sp.tick(t.Context())

		wait := time.Until(w.ResumeAt)
		if wait < 23*time.Hour || wait > 24*time.Hour+2*time.Minute || w.Resumed != 1 {
			t.Fatalf("post-delivery fast 429 planned %v (in %v, resumed=%d), want tomorrow (~23h58m)", w.ResumeAt, wait, w.Resumed)
		}
	})

	t.Run("real tick carry-on with idle->idle CompletionSeq advance replans second 429 to tomorrow", func(t *testing.T) {
		_, sp, p := simAgent(t)
		sp.st.Settings.Paused = false
		clock := time.Now().UTC().Truncate(time.Minute).Add(-8 * time.Minute).Format("15:04")
		w := &Worker{
			Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1",
			CreatedAt:     time.Now().Add(-25 * time.Hour),
			CompletionSeq: 1,
			ResumeAt:      time.Now().Add(-time.Second),
			Resumed:       1,
		}
		sp.st.Workers[w.Name] = w
		p.sim, p.status, p.completionSeq, p.detection = false, "idle", 1, "working"
		p.onPrompt = func(s string) {
			// Instant carry-on failure: pane remains idle and advances CompletionSeq 1 -> 2.
			p.screen = "❯ " + s + "\n∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h51m)\n❯"
			p.completionSeq = 2
		}

		// Tick 1 dispatches due carry-on and records TurnAt.
		sp.tick(t.Context())
		if !w.ResumeAt.IsZero() || w.TurnAt.IsZero() || w.Resumed != 1 {
			t.Fatalf("tick 1 carry-on state: resumeAt=%v turnAt=%v resumed=%d", w.ResumeAt, w.TurnAt, w.Resumed)
		}

		// Tick 2 observes idle->idle CompletionSeq 1->2 and starts settlement wait.
		sp.tick(t.Context())
		if w.Background == nil {
			t.Fatalf("tick 2 missed idle->idle carry-on completion (CompletionSeq 1->2)")
		}
		w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		sp.tick(t.Context())

		wait := time.Until(w.ResumeAt)
		if wait < 23*time.Hour || wait > 24*time.Hour+2*time.Minute || w.Resumed != 2 {
			t.Fatalf("tick 3 replan got %v (in %v, resumed=%d), want tomorrow (~23h53m, resumed=2)", w.ResumeAt, wait, w.Resumed)
		}
	})

	t.Run("first ordinary delivery 0->1 fast turn settles while historical 0->1 without TurnAt deduplicates", func(t *testing.T) {
		_, sp, p := simAgent(t)
		sp.st.Settings.Paused = false
		clock := time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Minute).Format("15:04")
		w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", CreatedAt: time.Now().Add(-48 * time.Hour), CompletionSeq: 0}
		sp.st.Workers[w.Name] = w
		p.status, p.completionSeq, p.detection = "idle", 0, "working"
		trig := sp.Ingest("system", w.Thread, routerName, "first delivery", "", w.Name, w.Name)

		sp.tick(t.Context())
		if trig.Status != "delivered" || w.TurnAt.IsZero() {
			t.Fatalf("delivery status=%q turnAt=%v", trig.Status, w.TurnAt)
		}
		p.sim, p.status, p.completionSeq = false, "idle", 1
		p.screen = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h57m)\n❯"
		sp.tick(t.Context())
		if w.Background == nil {
			t.Fatalf("first delivery 0->1 fast turn missed settlement wait")
		}
		w.Background.clearAt = time.Now().Add(-backgroundFooterGrace)
		sp.tick(t.Context())
		if wait := time.Until(w.ResumeAt); wait < 23*time.Hour || wait > 24*time.Hour+2*time.Minute || w.Resumed != 1 {
			t.Fatalf("0->1 fast turn planned %v (in %v, resumed=%d), want tomorrow", w.ResumeAt, wait, w.Resumed)
		}

		// Control: historical CompletionSeq 0->1 with no TurnAt/Resumed deduplicates cleanly.
		_, sp2, p2 := simAgent(t)
		sp2.st.Settings.Paused = false
		w2 := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", CreatedAt: time.Now().Add(-48 * time.Hour), CompletionSeq: 0}
		sp2.st.Workers[w2.Name] = w2
		p2.sim, p2.status, p2.completionSeq, p2.detection = false, "idle", 1, "working"
		p2.screen = "∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 " + clock + " UTC (in 23h57m)\n❯"
		sp2.tick(t.Context())
		if w2.CompletionSeq != 1 || w2.Background != nil || !w2.ResumeAt.IsZero() {
			t.Fatalf("historical 0->1 without TurnAt should dedup: seq=%d bg=%v resumeAt=%v", w2.CompletionSeq, w2.Background, w2.ResumeAt)
		}
	})

	t.Run("recoverDeliveries preserves persisted attempt timestamp instead of confirmation time", func(t *testing.T) {
		_, sp, p := simAgent(t)
		utc := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
		attemptAt, confirmAt := utc(8, 7, 40), utc(8, 20, 30)
		sp.nowFn = func() time.Time { return confirmAt }
		w := &Worker{Name: "worker-1", Kind: "claude", Thread: mainThread, Status: "idle", PaneID: "wA:p1", CreatedAt: utc(7, 10, 0)}
		sp.st.Workers[w.Name] = w
		trig := &Trigger{
			ID: "t-rec", Source: "system", Thread: mainThread, Status: "queued",
			Targets:    []string{w.Name},
			Text:       "original task",
			Deliveries: map[string]deliveryAttempt{w.Name: {Pane: w.PaneID, At: attemptAt}},
		}
		sp.st.Triggers = append(sp.st.Triggers, trig)
		p.sim, p.status = false, "idle"
		p.screen = "❯ [collie] 1 new event\n#t-rec · original task\n∷ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于 11:02 UTC (in 3h15m)\n❯"

		sp.recoverDeliveries(t.Context(), nil, map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}})
		if !w.TurnAt.Equal(attemptAt) {
			t.Fatalf("recoverDeliveries set TurnAt=%v, want persisted attemptAt=%v", w.TurnAt, attemptAt)
		}
		msg := agentStopLine(p.screen, "")
		sp.workerStoppedLocked(w, msg, "", confirmAt)
		if want := utc(8, 20, 31); !w.ResumeAt.Equal(want) || w.Resumed != 1 {
			t.Fatalf("post-recovery late read planned %v (resumed=%d), want %v", w.ResumeAt, w.Resumed, want)
		}

		// Control: recovering an older attempt does not rewind a newer trusted TurnAt.
		newerTurn := utc(8, 8, 0)
		w.TurnAt = newerTurn
		older := &Trigger{
			ID: "t-rec-old", Source: "system", Thread: mainThread, Status: "queued",
			Targets:    []string{w.Name},
			Text:       "older task",
			Deliveries: map[string]deliveryAttempt{w.Name: {Pane: w.PaneID, At: attemptAt}},
		}
		sp.st.Triggers = append(sp.st.Triggers, older)
		p.screen = "❯ [collie] 1 new event\n#t-rec-old · older task\n❯"
		sp.recoverDeliveries(t.Context(), nil, map[string]liveAgent{w.Name: {Pane: w.PaneID, Kind: "claude", Status: "idle"}})
		if !w.TurnAt.Equal(newerTurn) {
			t.Fatalf("recoverDeliveries rewound TurnAt=%v, want %v", w.TurnAt, newerTurn)
		}
	})
}

func TestBareStatusAndFourSpaceContinuationPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 8, 7, 47, 0, 0, time.UTC)
	want1103 := time.Date(2026, 12, 8, 11, 3, 0, 0, time.UTC)

	t.Run("non-retryable heads never join continuations into quota waits", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			screen   string
			wantKind agentStop
		}{
			{"bare 403 with 4-space reset", "■ 403\n    Try again in 2 hours\n❯", stopHandOff},
			{"bare 403 with 2-space reset", "■ 403\n  Try again in 2 hours\n❯", stopHandOff},
			{"claude indented bare 403 with 5-space reset", "  ⎿  403\n     Try again in 2 hours\n❯", stopHandOff},
			{"bare 401 with 4-space clock", "■ 401\n    可于 11:02 UTC (in 3h15m)\n❯", stopHandOff},
			{"Error 403 with 4-space reset", "■ Error: 403\n    Try again in 2 hours\n❯", stopHandOff},
			{"API Error 409 with 4-space reset", "■ API Error: 409 当前请求与会话绑定账号不一致\n    Try again in 2 hours\n❯", stopHandOff},
			{"HTTP 413 with 4-space reset", "■ HTTP 413 Payload Too Large\n    Try again in 2 hours\n❯", stopPayload},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := agentStopLine(tc.screen, "")
				if msg == "" {
					t.Fatalf("agentStopLine returned empty for %q", tc.screen)
				}
				if got := classifyStop(msg); got != tc.wantKind {
					t.Fatalf("classifyStop(%q) = %v, want %v", msg, got, tc.wantKind)
				}
				sp, w := resumeTestSuper()
				sp.workerStoppedLocked(w, msg, "", now)
				if !w.RuntimeError || !w.ResumeAt.IsZero() || w.Resumed != 0 {
					t.Fatalf("expected immediate handoff for %q: runtime=%v resumeAt=%v resumed=%d", msg, w.RuntimeError, w.ResumeAt, w.Resumed)
				}
				if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "stopped on an error from its agent") {
					t.Fatalf("Router heard %q", heard)
				}
			})
		}
	})

	t.Run("bare 429 and quota heads join single and split indented reset clauses", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			screen string
			wantAt time.Time
		}{
			{"bare 429 with 4-space UTC clock", "■ 429\n    可于 11:02 UTC (in 3h15m)\n❯", want1103},
			{"bare 429 with 2-space UTC clock", "■ 429\n  可于 11:02 UTC (in 3h15m)\n❯", want1103},
			{"colon marker bare 429 with 4-space UTC clock", "∷ 429\n    可于 11:02 UTC (in 3h15m)\n❯", want1103},
			{"claude indented bare 429 with 5-space UTC clock", "  ⎿  429\n     可于 11:02 UTC (in 3h15m)\n❯", want1103},
			{"claude indented 429 with 5-space UTC clock", "  ⎿  API Error: Request rejected (429) · 该会话绑定的账号当前额度不足\n     可于 11:02 UTC (in 3h15m)\n❯", want1103},
			{"bare 429 with 4-space relative wait", "■ 429\n    Try again in 2 hours\n❯", now.Add(2*time.Hour + time.Minute)},
			{"split clock clause across 4-space wrap", "■ API Error: Request rejected (429) · 该会话绑定的账号当前额度不足，可于\n    11:02 UTC 后重试\n❯", want1103},
			// r4 Pre-existing #2: standalone 4/5-space reset prefix line followed by time line.
			{"bare 429 with standalone 4-space prefix and clock line", "■ 429\n    可于\n    11:02 UTC 后重试\n❯", want1103},
			{"claude bare 429 with standalone 5-space resets-at prefix and clock line", "  ⎿  429\n     resets at\n     11:02 UTC\n❯", want1103},
			{"bare 429 with standalone 4-space try-again-in prefix and duration line", "■ 429\n    try again in\n    2 hours\n❯", now.Add(2*time.Hour + time.Minute)},
			// r5 P1-1: paired single-line vs 5/4-space wrapped timezone and duration suffixes.
			{"claude resets 7pm Asia/Shanghai single line", "  ⎿  You've hit your limit · resets 7pm (Asia/Shanghai)\n❯", time.Date(2026, 12, 8, 11, 1, 0, 0, time.UTC)},
			{"claude resets 7pm with 5-space Asia/Shanghai suffix", "  ⎿  You've hit your limit · resets 7pm\n     (Asia/Shanghai)\n❯", time.Date(2026, 12, 8, 11, 1, 0, 0, time.UTC)},
			{"claude try again 2h15m single line", "  ⎿  You've hit your usage limit. Try again in 2 hours 15 minutes\n❯", time.Date(2026, 12, 8, 10, 3, 0, 0, time.UTC)},
			{"claude try again 2h with 5-space 15 minutes suffix", "  ⎿  You've hit your usage limit. Try again in 2 hours\n     15 minutes\n❯", time.Date(2026, 12, 8, 10, 3, 0, 0, time.UTC)},
			{"claude try again 2h with 5-space and 15 minutes suffix", "  ⎿  You've hit your usage limit. Try again in 2 hours\n     and 15 minutes.\n❯", time.Date(2026, 12, 8, 10, 3, 0, 0, time.UTC)},
			{"top-level 429 clock with 4-space UTC rel suffix", "■ API Error: Request rejected (429) · 可于 11:02\n    UTC (in 3h15m)\n❯", want1103},
			{"claude dangling resets prefix followed by 5-space clock", "  ⎿  You've hit your usage limit, resets\n     11:02 UTC (in 3h15m)\n❯", want1103},
			{"top-level dangling resets prefix followed by 2-space clock", "■ You've hit your usage limit, resets\n  11:02 UTC (in 3h15m)\n❯", want1103},
			{"top-level dangling resets followed by 2-space weekday and clock", "■ You've hit your usage limit, resets\n  Tue 11:02am UTC (in 3h15m)\n❯", want1103},
			{"top-level dangling resets followed by 4-space weekday and clock", "■ You've hit your usage limit, resets\n    Tuesday 11:02 UTC (in 3h15m)\n❯", want1103},
			{"claude dangling resets followed by 5-space weekday and clock", "  ⎿  You've hit your usage limit, resets\n     Tue 11:02am UTC (in 3h15m)\n❯", want1103},
			{"top-level dangling resets followed by 2-space explicit date and clock", "■ You've hit your usage limit, try again at\n  8 Dec 2026, 11:02 UTC\n❯", want1103},
			{"top-level dangling resets followed by split weekday paren duration", "■ You've hit your usage limit, resets\n  Tue 11:02am UTC (in 3h\n  15m)\n❯", want1103},
			{"bare 429 with split CJK prefix and compact clock suffix", "■ 429\n    可于\n    11:02 UTC后重试\n❯", want1103},
			// Adversarial prose controls: unrelated prose with minutes/parentheses must NOT alter parsed wait.
			{"claude try again 2h ignores 5-space unrelated prose mentioning 15 minutes", "  ⎿  You've hit your usage limit. Try again in 2 hours\n     step failed after 15 minutes\n❯", time.Date(2026, 12, 8, 9, 48, 0, 0, time.UTC)},
			{"claude try again 2h ignores 5-space unrelated prose with parenthesized duration", "  ⎿  You've hit your usage limit. Try again in 2 hours\n     The next build starts (in 15 minutes).\n❯", time.Date(2026, 12, 8, 9, 48, 0, 0, time.UTC)},
			{"top-level try again 2h ignores 2-space unrelated prose with parenthesized duration", "■ You've hit your usage limit. Try again in 2 hours\n  The next build starts (in 15 minutes).\n❯", time.Date(2026, 12, 8, 9, 48, 0, 0, time.UTC)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := agentStopLine(tc.screen, "")
				if got := classifyStop(msg); got != stopQuota {
					t.Fatalf("classifyStop(%q) = %v, want stopQuota", msg, got)
				}
				sp, w := resumeTestSuper()
				sp.workerStoppedLocked(w, msg, "", now)
				if !w.ResumeAt.Equal(tc.wantAt) || w.Resumed != 1 {
					t.Fatalf("msg=%q plan=%v resumed=%d, want %v (1)", msg, w.ResumeAt, w.Resumed, tc.wantAt)
				}
				if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
					t.Fatalf("Router heard %q", heard)
				}
			})
		}
	})

	t.Run("split parenthesized relative duration across 5-space lines matches single-line date resolution", func(t *testing.T) {
		utc := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
		for _, tc := range []struct {
			name    string
			single  string
			wrapped string
			turnAt  time.Time
			readAt  time.Time
			wantAt  time.Time
		}{
			{
				name:    "near-24h reset split into two 5-space paren lines commits to tomorrow",
				single:  "  ⎿  You've hit your limit · resets 00:02 UTC (in 23h 59m)\n❯",
				wrapped: "  ⎿  You've hit your limit · resets 00:02 UTC\n     (in 23h\n     59m)\n❯",
				turnAt:  utc(8, 0, 3),
				readAt:  utc(8, 0, 4),
				wantAt:  utc(9, 0, 3),
			},
			{
				name:    "near-24h reset with opener on line 1 and close on 5-space line 2 commits to tomorrow",
				single:  "  ⎿  You've hit your limit · resets 00:02 UTC (in 23h 59m)\n❯",
				wrapped: "  ⎿  You've hit your limit · resets 00:02 UTC (in 23h\n     59m)\n❯",
				turnAt:  utc(8, 0, 3),
				readAt:  utc(8, 0, 4),
				wantAt:  utc(9, 0, 3),
			},
			{
				name:    "late read of midday reset split into two 5-space paren lines falls back bounded",
				single:  "  ⎿  You've hit your limit · resets 11:02am UTC (in 3h 15m)\n❯",
				wrapped: "  ⎿  You've hit your limit · resets 11:02am UTC\n     (in 3h\n     15m)\n❯",
				turnAt:  utc(8, 7, 40),
				readAt:  utc(8, 23, 30),
				wantAt:  utc(8, 23, 31),
			},
			{
				name:    "late read of zone and split paren duration on 2-space wrap matches single line",
				single:  "  ⎿  You've hit your limit · resets 7:02pm (Asia/Shanghai) (in 3h 15m)\n❯",
				wrapped: "  ⎿  You've hit your limit · resets 7:02pm\n  (Asia/Shanghai) (in 3h\n  15m)\n❯",
				turnAt:  utc(8, 7, 40),
				readAt:  utc(8, 23, 30),
				wantAt:  utc(8, 23, 31),
			},
			{
				name:    "late read of zone and split paren duration on 4-space wrap matches single line",
				single:  "■ You've hit your limit · resets 7:02pm (Asia/Shanghai) (in 3h 15m)\n❯",
				wrapped: "■ You've hit your limit · resets 7:02pm\n    (Asia/Shanghai) (in 3h\n    15m)\n❯",
				turnAt:  utc(8, 7, 40),
				readAt:  utc(8, 23, 30),
				wantAt:  utc(8, 23, 31),
			},
			{
				name:    "late read of zone and split paren duration on 5-space wrap matches single line",
				single:  "  ⎿  You've hit your limit · resets 7:02pm (Asia/Shanghai) (in 3h 15m)\n❯",
				wrapped: "  ⎿  You've hit your limit · resets 7:02pm\n     (Asia/Shanghai) (in 3h\n     15m)\n❯",
				turnAt:  utc(8, 7, 40),
				readAt:  utc(8, 23, 30),
				wantAt:  utc(8, 23, 31),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, variant := range []struct {
					label, screen string
				}{{"single", tc.single}, {"wrapped", tc.wrapped}} {
					msg := agentStopLine(variant.screen, "")
					if got := classifyStop(msg); got != stopQuota {
						t.Fatalf("%s: classifyStop(%q) = %v, want stopQuota", variant.label, msg, got)
					}
					sp, w := resumeTestSuper()
					w.CreatedAt = tc.turnAt
					sp.workerStoppedLocked(w, msg, "", tc.readAt)
					if !w.ResumeAt.Equal(tc.wantAt) || w.Resumed != 1 {
						t.Fatalf("%s: msg=%q plan=%v resumed=%d, want %v (1)", variant.label, msg, w.ResumeAt, w.Resumed, tc.wantAt)
					}
					if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
						t.Fatalf("%s: Router heard %q", variant.label, heard)
					}
				}
			})
		}
	})

	t.Run("continuations never reclassify transient blips or hijack 429 with foreign HTTP status", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			screen   string
			wantKind agentStop
		}{
			// r4 P1-2: Claude indented transient error + 5-space continuation keeps stopBlip 20s backoff.
			{"claude overloaded with 5-space Try again in 2 hours", "  ⎿  API Error: Overloaded\n     Try again in 2 hours\n❯", stopBlip},
			{"top-level overloaded with 2-space Try again in 2 hours", "■ API Error: Overloaded\n  Try again in 2 hours\n❯", stopBlip},
			{"claude connection dropped with 5-space login prompt", "  ⎿  API Error: Connection dropped\n     Please run /login\n❯", stopBlip},
			{"503 followed by 4-space Try again in 2 hours", "■ API Error: 503 Service Unavailable\n    Try again in 2 hours\n❯", stopBlip},
			{"bare 429 followed by 4-space 409 marker", "■ 429\n    ■ API Error: 409 当前请求与会话绑定账号不一致\n❯", stopQuota},
			{"bare 429 followed by 4-space HTTP 409 with clock", "■ 429\n    HTTP 409 Conflict; resets 11:02 UTC\n❯", stopQuota},
			{"bare 429 followed by 2-space prose with parenthesized duration", "■ 429\n  The next build starts (in 15 minutes).\n❯", stopQuota},
			{"bare 429 followed by 4-space prose with parenthesized duration", "■ 429\n    The next build starts (in 15 minutes).\n❯", stopQuota},
			{"bare 429 followed by 5-space prose with parenthesized duration", "  ⎿  429\n     The next build starts (in 15 minutes).\n❯", stopQuota},
			{"bare 429 followed by split resets and parenthesized prose", "■ 429\n  resets\n  The next build starts (in 15 minutes).\n❯", stopQuota},
			{"bare 429 followed by resets-prose with parenthesized duration", "■ 429\n    resets the build cache (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by 2-space parenthesized prose", "■ You've hit your usage limit, resets\n  The next build starts (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by 4-space parenthesized prose", "■ You've hit your usage limit, resets\n    The next build starts (in 15 minutes).\n❯", stopQuota},
			{"claude dangling resets followed by 5-space parenthesized prose", "  ⎿  You've hit your usage limit, resets\n     The next build starts (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by 2-space weekday prose with clock", "■ You've hit your usage limit, resets\n  Monday deploy starts at 11:02 UTC (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by 4-space weekday prose with clock", "■ You've hit your usage limit, resets\n    Monday deploy starts at 11:02 UTC (in 15 minutes).\n❯", stopQuota},
			{"claude dangling resets followed by 5-space weekday prose with clock", "  ⎿  You've hit your usage limit, resets\n     Monday deploy starts at 11:02 UTC (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by 2-space date prose with clock", "■ You've hit your usage limit, resets\n  Apr 13 deploy starts at 11:02 UTC (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by 4-space clock-leading prose", "■ You've hit your usage limit, resets\n    11:02 UTC is when the deploy starts (in 15 minutes).\n❯", stopQuota},
			{"dangling resets followed by invalid 25:99 clock", "■ You've hit your usage limit, resets\n  25:99 UTC\n❯", stopQuota},
			{"bare 429 followed by split prefix and HTTP 409", "■ 429\n    可于\n    HTTP 409 Conflict; 11:02 UTC\n❯", stopQuota},
			{"429 followed by 2-space HTTP 409", "■ API Error: Request rejected (429) · rate limit\n  HTTP 409 Conflict\n❯", stopQuota},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg := agentStopLine(tc.screen, "")
				if got := classifyStop(msg); got != tc.wantKind {
					t.Fatalf("classifyStop(%q) = %v, want %v", msg, got, tc.wantKind)
				}
				sp, w := resumeTestSuper()
				sp.workerStoppedLocked(w, msg, "", now)
				wantAt := now.Add(routerRetryWait[0])
				if !w.ResumeAt.Equal(wantAt) || w.Resumed != 1 {
					t.Fatalf("msg=%q plan=%v resumed=%d, want 20s retry %v", msg, w.ResumeAt, w.Resumed, wantAt)
				}
				if heard := routerHeard(sp); len(heard) != 0 {
					t.Fatalf("expected 0 Router notices for %q, got %q", msg, heard)
				}
			})
		}
	})

	t.Run("r9 12-combo 429 continuations with split paren duration across 2/4/5 spaces and adversarial controls", func(t *testing.T) {
		utc := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
		turnAt, readAt, want1103 := utc(8, 7, 40), utc(8, 7, 47), utc(8, 11, 3)
		indents := []struct {
			label, pad string
			claude     bool
		}{
			{"2sp", "  ", false},
			{"4sp", "    ", false},
			{"5sp-claude", "     ", true},
		}
		for _, layout := range []struct {
			name   string
			head   string
			claude string
			single string
			lines  []string
		}{
			{"bare 429 CJK clause split paren", "■ 429", "  ⎿  429", "可于 11:02 UTC (in 3h 15m)", []string{"可于 11:02 UTC (in 3h", "15m)"}},
			{"bare 429 English weekday clause split paren", "■ 429", "  ⎿  429", "resets Tue 11:02am UTC (in 3h 15m)", []string{"resets Tue 11:02am UTC (in 3h", "15m)"}},
			{"explicit 429 CJK clause split paren", "■ API Error: Request rejected (429) · usage limit reached", "  ⎿  API Error: Request rejected (429) · usage limit reached", "可于 11:02 UTC (in 3h 15m)", []string{"可于 11:02 UTC (in 3h", "15m)"}},
			{"bare 429 standalone prefix + clock + split paren", "■ 429", "  ⎿  429", "可于 11:02 UTC (in 3h 15m)", []string{"可于", "11:02 UTC (in 3h", "15m)"}},
		} {
			for _, ind := range indents {
				head := layout.head
				if ind.claude {
					head = layout.claude
				}
				wrapped := head
				for _, l := range layout.lines {
					wrapped += "\n" + ind.pad + l
				}
				wrapped += "\n❯"
				single := head + "\n" + ind.pad + layout.single + "\n❯"
				t.Run(layout.name+"/"+ind.label, func(t *testing.T) {
					for _, v := range []struct{ tag, scr string }{{"single", single}, {"wrapped", wrapped}} {
						msg := agentStopLine(v.scr, "")
						if got := classifyStop(msg); got != stopQuota {
							t.Fatalf("%s: classifyStop(%q) = %v, want stopQuota", v.tag, msg, got)
						}
						sp, w := resumeTestSuper()
						w.CreatedAt = turnAt
						sp.workerStoppedLocked(w, msg, "", readAt)
						if !w.ResumeAt.Equal(want1103) || w.Resumed != 1 {
							t.Fatalf("%s: msg=%q plan=%v resumed=%d, want %v (1)", v.tag, msg, w.ResumeAt, w.Resumed, want1103)
						}
						if heard := routerHeard(sp); len(heard) != 1 || !strings.Contains(heard[0], "after the limit resets") {
							t.Fatalf("%s: Router heard %q", v.tag, heard)
						}
					}
				})
			}
		}
		// Adversarial split-paren prose controls across 2/4/5 spaces must stay 20s backoff with 0 notices.
		for _, ind := range indents {
			head := "■ You've hit your usage limit, resets"
			if ind.claude {
				head = "  ⎿  You've hit your usage limit, resets"
			}
			for _, bad := range []string{
				head + "\n" + ind.pad + "Monday deploy starts at 11:02 UTC (in 15\n" + ind.pad + "minutes).\n❯",
				"■ 429\n" + ind.pad + "resets\n" + ind.pad + "Monday deploy starts at 11:02 UTC (in 15\n" + ind.pad + "minutes).\n❯",
			} {
				msg := agentStopLine(bad, "")
				sp, w := resumeTestSuper()
				w.CreatedAt = utc(7, 10, 40)
				sp.workerStoppedLocked(w, msg, "", utc(7, 10, 47))
				if want := utc(7, 10, 47).Add(routerRetryWait[0]); !w.ResumeAt.Equal(want) || w.Resumed != 1 || len(routerHeard(sp)) != 0 {
					t.Fatalf("bad prose (%s) altered plan: msg=%q resumeAt=%v heard=%q", ind.label, msg, w.ResumeAt, routerHeard(sp))
				}
			}
		}
	})

	t.Run("incidental 403/429 numbers still do not match bare status", func(t *testing.T) {
		for _, msg := range []string{"403 ms elapsed", "429 items processed", "step failed after 403 ms"} {
			if code, ok := extractExplicitHTTPStatus(msg); ok {
				t.Fatalf("extractExplicitHTTPStatus(%q) = %d, want false", msg, code)
			}
		}
	})
}
