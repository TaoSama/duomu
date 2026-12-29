package duomu

import (
	"testing"
	"time"
)

func TestPendingSearchSharedFileKeepsLatestSourceAfterRebind(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	now := time.Now()
	// The newer topic's only project hint is outside the working set.
	tx, err := db.Begin()
	must(t, err)
	defer tx.Rollback()
	must(t, writeEntry(tx, &Entry{ID: "e0", Role: "user", Thread: mainThread, Topic: "newer", Cwd: "/work/beta", At: now.Add(-time.Hour)}))
	must(t, tx.Commit())

	sp.mu.Lock()
	sp.st.Entries = []*Entry{
		{ID: "e1", Role: "collie", Thread: mainThread, Topic: "older", Text: "see /reports/shared.md", At: now},
		{ID: "e2", Role: "collie", Thread: mainThread, Topic: "newer", Files: []replyFile{{Path: "/reports/shared.md"}}, At: now.Add(time.Second)},
	}
	sp.changed()
	err = sp.flushLocked()
	sp.mu.Unlock()
	must(t, err)

	_, err = sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "older", Project: "gamma"})
	must(t, err)
	sp.syncPendingSearchDocs()

	var project, source string
	must(t, db.QueryRow(`SELECT project, json_extract(route_json,'$.entry') FROM search_docs WHERE doc_id='file:/reports/shared.md'`).Scan(&project, &source))
	if project != "beta" || source != "e2" {
		t.Fatalf("shared file points to %s/%s, want beta/e2", project, source)
	}
}
