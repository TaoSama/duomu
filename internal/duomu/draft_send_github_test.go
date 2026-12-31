package duomu

import (
	"encoding/json"
	"testing"
	"time"
)

func TestGitHubDraftsShareOneSnapshotPerBatch(t *testing.T) {
	x := newDraftEnv(t)
	x.attachGitHub()
	first := x.draft(pullRequest, "First")
	second := x.draft("#/inbox/github/n2", "Second")
	publish := func(raw string) {
		x.h.mu.Lock()
		defer x.h.mu.Unlock()
		snap := x.h.inboxItemSnapshotLocked(managedGitHubID, x.h.settingLocked(managedGitHubID).Config)
		snap.at = time.Now()
		snap.loadedAt = snap.at
		snap.view = json.RawMessage(raw)
	}
	publish(`{"items":[{"id":"n1","repo":"owner/repo","number":42},{"id":"n2","repo":"owner/repo","number":43}]}`)
	var batch gitHubDraftItems
	if v, ok := x.sp.s.draftViewWithGitHub(first, &batch); !ok || v.Conv != "n1" {
		t.Fatalf("first draft = %+v", v)
	}
	publish(`{"items":[]}`)
	if v, ok := x.sp.s.draftViewWithGitHub(second, &batch); !ok || v.Conv != "n2" {
		t.Fatalf("second draft lost its snapshot: %+v", v)
	}
	if v := x.view(second); v.Conv != "" || v.Sendable {
		t.Fatalf("next request reused the previous snapshot: %+v", v)
	}
}
