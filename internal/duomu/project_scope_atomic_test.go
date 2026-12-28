package duomu

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestTopicRebindAndUnbindRollbackIndexAndGeneration(t *testing.T) {
	sp, file := seedHistoricalScopeFile(t)
	gen := sp.searchDeleteGen
	changes, stop := sp.subscribe()
	defer stop()

	for _, query := range []string{
		`CREATE TRIGGER block_scope_change BEFORE UPDATE OF project ON search_docs
			WHEN OLD.kind='file' BEGIN SELECT RAISE(ABORT, 'scope failure'); END`,
		fmt.Sprintf(`CREATE TRIGGER block_scope_change BEFORE UPDATE OF v ON kv
			WHEN OLD.k='%s' BEGIN SELECT RAISE(ABORT, 'scope failure'); END`, searchDeleteGenKey),
	} {
		_, err := sp.db.Exec(query)
		must(t, err)
		_, err = sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "history", Project: "beta"})
		if err == nil {
			t.Fatal("rebind succeeded despite SQLite failure")
		}
		if deleted, err := sp.DeleteProjectScopeConfig("topic:history"); deleted || err == nil {
			t.Fatalf("unbind with SQLite failure: deleted=%v err=%v", deleted, err)
		}
		assertScopeFileState(t, sp, file, "alpha", gen)
		select {
		case <-changes:
			t.Fatal("failed transaction published a configuration change")
		default:
		}
		_, err = sp.db.Exec(`DROP TRIGGER block_scope_change`)
		must(t, err)
	}

	_, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "history", Project: "beta"})
	must(t, err)
	assertScopeFileState(t, sp, file, "beta", gen+1)
	deleted, err := sp.DeleteProjectScopeConfig("topic:history")
	must(t, err)
	if !deleted {
		t.Fatal("expected topic configuration to be deleted")
	}
	assertScopeFileState(t, sp, file, "", gen+2)
}

func TestTopicRebindSerializesConcurrentChangesAndRejectsStaleIndexSnapshot(t *testing.T) {
	sp, file := seedHistoricalScopeFile(t)
	gen := sp.searchDeleteGen
	stale := searchDocForEntryFile(file, file.Files[0].Path)
	stale.Project = "alpha"
	stale = stale.withHash()

	ready := make(chan struct{})
	results := make(chan error, 2)
	for _, project := range []string{"beta", "gamma"} {
		go func() {
			<-ready
			_, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "history", Project: project})
			results <- err
		}()
	}
	close(ready)
	err1, err2 := <-results, <-results
	must(t, err1)
	must(t, err2)
	if err := indexSearchDocsIfGen(sp.db, gen, []searchDoc{stale}); !errors.Is(err, errSearchStaleSnapshot) {
		t.Fatalf("stale index writer: %v", err)
	}
	cfg, exists := sp.GetProjectScopeConfig("topic:history")
	if !exists || (cfg.Project != "beta" && cfg.Project != "gamma") {
		t.Fatalf("unexpected published configuration: %+v", cfg)
	}
	assertScopeFileState(t, sp, file, cfg.Project, gen+2)
}

func seedHistoricalScopeFile(t *testing.T) (*Super, *Entry) {
	t.Helper()
	sp, _, _ := newPendingTestEnv(t)
	_, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "history", Project: "alpha"})
	must(t, err)
	e := &Entry{ID: "e100", Role: "collie", Thread: mainThread, Topic: "history", Text: "Historical report",
		Files: []replyFile{{Path: "/reports/scope-history.md"}}, At: time.Now().Add(-48 * time.Hour)}
	tx, err := sp.db.Begin()
	must(t, err)
	defer tx.Rollback()
	must(t, writeEntry(tx, e))
	must(t, tx.Commit())
	must(t, sp.runSearchBackfill())
	return sp, e
}

func assertScopeFileState(t *testing.T, sp *Super, file *Entry, project string, gen uint64) {
	t.Helper()
	cfg, exists := sp.GetProjectScopeConfig("topic:history")
	if exists != (project != "") || (exists && cfg.Project != project) {
		t.Fatalf("published configuration = %+v, want project %q", cfg, project)
	}
	var persisted string
	must(t, sp.db.QueryRow(`SELECT COALESCE((SELECT json_extract(value,'$.project') FROM kv, json_each(kv.v)
		WHERE k=? AND json_extract(value,'$.key')='topic:history'), '')`, projectScopeConfigsKVKey).Scan(&persisted))
	if persisted != project {
		t.Fatalf("persisted configuration = %q, want %q", persisted, project)
	}
	for _, id := range []string{"entry:" + file.ID, "topic:history", "file:" + file.Files[0].Path} {
		must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, id).Scan(&persisted))
		if persisted != project {
			t.Fatalf("indexed %s project = %q, want %q", id, persisted, project)
		}
	}
	if diskGen := readSearchDeleteGen(sp.db); diskGen != gen || sp.searchDeleteGen != gen {
		t.Fatalf("search generation: disk=%d memory=%d want=%d", diskGen, sp.searchDeleteGen, gen)
	}
}

func TestTopicUnbindKeepsHistoricalInferenceDuringPendingIndex(t *testing.T) {
	sp, file := seedHistoricalScopeFile(t)
	old := &Entry{ID: "e101", Role: "user", Thread: mainThread, Topic: file.Topic, Cwd: "/work/beta", At: file.At}
	recent := &Entry{ID: "e102", Role: "user", Thread: mainThread, Topic: file.Topic, Cwd: "/work/alpha", At: time.Now()}
	tx, err := sp.db.Begin()
	must(t, err)
	defer tx.Rollback()
	must(t, writeEntry(tx, old))
	must(t, writeEntry(tx, recent))
	must(t, tx.Commit())

	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, file, recent)
	sp.changed()
	sp.mu.Unlock()

	_, err = sp.DeleteProjectScopeConfig("topic:history")
	must(t, err)
	sp.syncPendingSearchDocs()

	var project string
	must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, "file:"+file.Files[0].Path).Scan(&project))
	if project != "" {
		t.Fatalf("incremental index attributed an ambiguous historical file to %q", project)
	}
}
