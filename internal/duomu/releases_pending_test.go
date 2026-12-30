package duomu

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReleasesWithUnfinishedNotesAreCachedBriefly(t *testing.T) {
	const pending = releasePendingMarker + "\\n- a commit title"
	for _, tc := range []struct {
		name, body string
		want       int32
	}{
		{"unfinished", pending, 2},
		{"finished", "notes that mention " + releasePendingMarker, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetReleaseCache(t)
			setReleaseVar(t, &releasesPendingTTL, 20*time.Millisecond)
			var hits atomic.Int32
			ts := serveReleases(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				fmt.Fprintf(w, `[{"tag_name":"v2026.1212.4","body":"done"},{"tag_name":"v2026.1212.3","body":"%s"}]`, tc.body)
			})
			useReleaseRepo(t, ts.URL)
			for range 2 {
				rec := httptest.NewRecorder()
				(&Server{}).getReleases(rec, releaseReq("1"))
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d", rec.Code)
				}
				time.Sleep(45 * time.Millisecond)
			}
			if got := hits.Load(); got != tc.want {
				t.Fatalf("upstream hits = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestPendingReleaseMarkerMatchesTheScript(t *testing.T) {
	script, err := os.ReadFile("../../scripts/release-copy.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), `PENDING_MARKER = "`+releasePendingMarker+`"`) {
		t.Fatal("scripts/release-copy.mjs marks unfinished notes differently")
	}
}
