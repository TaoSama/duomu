package duomu

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Point COLLIE_DISK_BENCH_HOME at a disposable fixture containing many files.
// The same fixture can be reused when comparing revisions.
func BenchmarkDiskScanStream(b *testing.B) {
	home := os.Getenv("COLLIE_DISK_BENCH_HOME")
	if home == "" {
		b.Skip("set COLLIE_DISK_BENCH_HOME to a disk fixture")
	}
	if !filepath.IsAbs(home) {
		b.Fatal("fixture path must be absolute")
	}
	server := httptest.NewServer((&Server{home: home, node: true}).NodeRoutes())
	defer server.Close()
	var firstDirTotal, finalTotal time.Duration
	var previews, maxFrame, maxProgress, files int
	for b.Loop() {
		start := time.Now()
		resp, err := server.Client().Post(server.URL+"/api/node/disk-scan?preview=1", "application/json", nil)
		if err != nil {
			b.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("scan status %s", resp.Status)
		}
		reader := bufio.NewReader(resp.Body)
		var first, final time.Duration
		var progressBytes int
		for final == 0 {
			raw, err := reader.ReadBytes('\n')
			elapsed := time.Since(start)
			if err != nil {
				b.Fatal(err)
			}
			var frame diskScanFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				b.Fatal(err)
			}
			if frame.Error != "" {
				b.Fatal(frame.Error)
			}
			if report := frame.Progress; report != nil {
				progressBytes += len(raw)
				maxFrame = max(maxFrame, len(raw))
				if first == 0 && hasReportedDiskDir(report) {
					first = elapsed
					previews++
				}
			}
			if report := frame.Report; report != nil {
				if report.TimedOut || report.Files == 0 {
					b.Fatalf("scan did not finish, files=%d timeout=%v", report.Files, report.TimedOut)
				}
				final = elapsed
				files += report.Files
				if first == 0 && hasReportedDiskDir(report) {
					first = elapsed
				}
			}
		}
		if err := resp.Body.Close(); err != nil {
			b.Fatal(err)
		}
		if first == 0 {
			b.Fatal("no clickable directory in the stream")
		}
		firstDirTotal += first
		finalTotal += final
		maxProgress = max(maxProgress, progressBytes)
	}
	b.ReportMetric(float64(firstDirTotal.Microseconds())/float64(b.N)/1000, "first-dir-ms")
	b.ReportMetric(float64(finalTotal.Microseconds())/float64(b.N)/1000, "final-ms")
	b.ReportMetric(float64(previews)/float64(b.N), "early-dir/op")
	b.ReportMetric(float64(files)/float64(b.N), "files/op")
	b.ReportMetric(float64(maxFrame), "max-frame-B")
	b.ReportMetric(float64(maxProgress), "max-progress-B")
}

func hasReportedDiskDir(report *diskReport) bool {
	for _, group := range report.Groups {
		for _, entry := range group.Children {
			if entry.Dir && entry.Path != "" {
				return true
			}
		}
	}
	return false
}
