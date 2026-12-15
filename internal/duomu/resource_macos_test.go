package duomu

import (
	"testing"
	"time"
)

func TestParseDarwinMemoryLevel(t *testing.T) {
	total := 16 * guardGiB
	for _, tc := range []struct {
		name      string
		raw       string
		total     uint64
		want      uint64
		wantValid bool
	}{
		{name: "kernel available percentage", raw: "55\n", total: total, want: total * 55 / 100, wantValid: true},
		{name: "zero is a valid critical reading", raw: "0\n", total: total, wantValid: true},
		{name: "full memory available", raw: "100\n", total: total, want: total, wantValid: true},
		{name: "missing total", raw: "55\n", wantValid: false},
		{name: "empty output", raw: "\n", total: total, wantValid: false},
		{name: "invalid output", raw: "unknown\n", total: total, wantValid: false},
		{name: "out of range", raw: "101\n", total: total, wantValid: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseDarwinMemoryLevel(tc.raw, tc.total)
			if ok != tc.wantValid || got != tc.want {
				t.Fatalf("parseDarwinMemoryLevel(%q, %d) = (%d, %v), want (%d, %v)", tc.raw, tc.total, got, ok, tc.want, tc.wantValid)
			}
		})
	}
}

func TestClassifyDarwinLoadRequiresCPUSaturation(t *testing.T) {
	sample := func(goos string, load, cpu float64) HostResourceSample {
		return HostResourceSample{OS: goos, Load1: load, HasLoad: true, CPU: ptr(cpu), Cores: 12}
	}
	for _, tc := range []struct {
		name   string
		sample HostResourceSample
		want   guardLevel
	}{
		{name: "reported macbook false positive", sample: sample("darwin", 40.72, 61), want: guardLevelNormal},
		{name: "io heavy load with idle cpu", sample: sample("darwin", 176.32, 54), want: guardLevelNormal},
		{name: "saturated cpu corroborates critical", sample: sample("darwin", 40.72, 92), want: guardLevelCritical},
		{name: "saturated cpu corroborates warning", sample: sample("darwin", 19, 90), want: guardLevelWarning},
		{name: "linux keeps load only behavior", sample: sample("linux", 40.72, 0), want: guardLevelCritical},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyLoadCandidate(guardLevelNormal, tc.sample); got != tc.want {
				t.Fatalf("classifyLoadCandidate() = %v, want %v", got, tc.want)
			}
		})
	}

	withoutCPU := sample("darwin", 100, 0)
	withoutCPU.CPU = nil
	if got := classifyLoadCandidate(guardLevelNormal, withoutCPU); got != guardLevelNormal {
		t.Fatalf("Darwin load without CPU = %v, want normal", got)
	}
}

func TestResourceGuardDarwinLoadRecoveryWhenCPUIsIdle(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mk := func(at time.Time, cpu float64) HostResourceSample {
		return HostResourceSample{
			TotalBytes: 36 * guardGiB, AvailableBytes: 20 * guardGiB,
			OS: "darwin", Load1: 40.72, HasLoad: true, CPU: ptr(cpu), Cores: 12,
			SampledAt: at,
		}
	}
	var st machineResourceState
	st.recordSample(mk(now, 92), now, "", guardStaleTTL)
	_, lvl, _ := st.recordSample(mk(now.Add(15*time.Second), 92), now.Add(15*time.Second), "", guardStaleTTL)
	if lvl != guardLevelCritical {
		t.Fatalf("sustained CPU saturation with high load = %v, want critical", lvl)
	}
	st.recordSample(mk(now.Add(30*time.Second), 61), now.Add(30*time.Second), "", guardStaleTTL)
	_, lvl, _ = st.recordSample(mk(now.Add(45*time.Second), 61), now.Add(45*time.Second), "", guardStaleTTL)
	if lvl != guardLevelNormal {
		t.Fatalf("high Darwin load with 61%% CPU did not recover: %v", lvl)
	}
}
