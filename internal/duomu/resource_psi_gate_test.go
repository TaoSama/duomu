package duomu

import (
	"testing"
	"time"
)

func TestClassifyMemCandidatePSIGatedByMemoryPressure(t *testing.T) {
	th, ok := calcMemThresholds(64*guardGiB, "")
	if !ok {
		t.Fatal("calcMemThresholds failed")
	}
	// WarnExit for 64 GiB is 19% (~12.16 GiB); ample memory sits well above it.
	ample := 40 * guardGiB
	tight := 8 * guardGiB // below WarnEnter (9.6 GiB) but above CritEnter (5.12 GiB)

	// Ample memory + high PSI must never escalate to Critical, from either
	// Normal or Warning.
	for _, cur := range []guardLevel{guardLevelNormal, guardLevelWarning} {
		if got := classifyMemCandidate(cur, ample, 18.0, th); got != guardLevelNormal {
			t.Fatalf("cur=%v ample+PSI18 => %v, want Normal", cur, got)
		}
	}

	// Tight memory + high PSI can push the candidate to Critical.
	if got := classifyMemCandidate(guardLevelWarning, tight, 18.0, th); got != guardLevelCritical {
		t.Fatalf("tight+PSI18 => %v, want Critical", got)
	}

	// The gate line is WarnExit: 10.9 GiB is inside the warning hysteresis band
	// (below WarnExit) so PSI still corroborates Critical there.
	avail109 := 10*guardGiB + 9*guardGiB/10
	if got := classifyMemCandidate(guardLevelWarning, avail109, 18.0, th); got != guardLevelCritical {
		t.Fatalf("10.9GiB+PSI18 => %v, want Critical", got)
	}

	// Critical exit hysteresis is preserved: already Critical, PSI above the
	// lower exit threshold keeps Critical even when memory recovered above the
	// enter gate; below it the candidate can leave Critical.
	if got := classifyMemCandidate(guardLevelCritical, ample, 12.0, th); got != guardLevelCritical {
		t.Fatalf("critical hold at PSI12 => %v, want Critical", got)
	}
	if got := classifyMemCandidate(guardLevelCritical, ample, 9.9, th); got != guardLevelNormal {
		t.Fatalf("critical release at PSI9.9 => %v, want Normal", got)
	}

	// Memory threshold semantics are unchanged on their own.
	if got := classifyMemCandidate(guardLevelNormal, 2*guardGiB, 0, th); got != guardLevelCritical {
		t.Fatalf("avail below CritEnter => %v, want Critical", got)
	}
	if got := classifyMemCandidate(guardLevelNormal, 20*guardGiB, 0, th); got != guardLevelNormal {
		t.Fatalf("ample mem no PSI => %v, want Normal", got)
	}
}

func TestRecordSamplePSISpikeDoesNotConfirmOnAmpleMemory(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	total := 64 * guardGiB
	mk := func(availGiB float64, psi float64, at time.Time) HostResourceSample {
		return HostResourceSample{
			TotalBytes:     total,
			AvailableBytes: uint64(availGiB * float64(guardGiB)),
			Cores:          32,
			PSIFullAvg10:   psi,
			SampledAt:      at,
		}
	}
	var st machineResourceState
	// Two consecutive high-PSI samples with ample memory must stay Normal.
	if _, lvl, changed := st.recordSample(mk(40, 18, now), now, "", guardStaleTTL); lvl != guardLevelNormal || changed {
		t.Fatalf("first ample PSI sample: lvl=%v changed=%v", lvl, changed)
	}
	if _, lvl, changed := st.recordSample(mk(40, 18, now.Add(15*time.Second)), now.Add(15*time.Second), "", guardStaleTTL); lvl != guardLevelNormal || changed {
		t.Fatalf("second ample PSI sample: lvl=%v changed=%v", lvl, changed)
	}

	// Once memory is genuinely tight, two samples confirm Critical.
	if _, lvl, _ := st.recordSample(mk(8, 18, now.Add(30*time.Second)), now.Add(30*time.Second), "", guardStaleTTL); lvl != guardLevelNormal {
		t.Fatalf("first tight PSI sample should stay pending, got %v", lvl)
	}
	if _, lvl, changed := st.recordSample(mk(8, 18, now.Add(45*time.Second)), now.Add(45*time.Second), "", guardStaleTTL); lvl != guardLevelCritical || !changed {
		t.Fatalf("second tight PSI sample: lvl=%v changed=%v, want critical/true", lvl, changed)
	}
}
