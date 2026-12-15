//go:build !linux

package duomu

import "testing"

func TestNonLinuxIsolationDegradesGracefully(t *testing.T) {
	id := captureExtProcIdentity(12345)
	defer id.close()

	applied, note := applyExtOOMScoreAdjWithIdentity(id, 500)
	if applied != 0 || note != "unsupported_platform" {
		t.Fatalf("applyExtOOMScoreAdjWithIdentity = (%d, %q), want (0, unsupported_platform)", applied, note)
	}
	if rss, n := observeExtMemoryWithIdentity(id); rss != 0 || n != 0 {
		t.Fatalf("observeExtMemoryWithIdentity = (%d, %d), want (0, 0)", rss, n)
	}
	if p := extCgroupMemEventsPath(12345); p != "" {
		t.Fatalf("extCgroupMemEventsPath = %q, want empty", p)
	}
	if k, ok := readCgroupOOMKillsFile("/nonexistent"); k != 0 || ok {
		t.Fatalf("readCgroupOOMKillsFile = (%d, %v), want (0, false)", k, ok)
	}
	if used, total := readHostMemSummary(); used != 0 || total != 0 {
		t.Fatalf("readHostMemSummary = (%d, %d), want (0, 0)", used, total)
	}
}
