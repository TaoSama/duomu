package duomu

import (
	"context"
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

func TestTopicUnbindKeepsHistoricalInferenceAcrossFlushAndRefresh(t *testing.T) {
	setupAmbiguousUnbound := func(t *testing.T) (*Super, *Entry) {
		t.Helper()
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

		deleted, err := sp.DeleteProjectScopeConfig("topic:history")
		must(t, err)
		if !deleted {
			t.Fatal("expected topic:history config to be deleted")
		}
		sp.syncPendingSearchDocs()
		return sp, file
	}

	t.Run("flush", func(t *testing.T) {
		sp, file := setupAmbiguousUnbound(t)
		sp.mu.Lock()
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		for _, docID := range []string{"topic:history", "entry:" + file.ID, "file:" + file.Files[0].Path} {
			var project string
			must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&project))
			if project != "" {
				t.Fatalf("flush attributed %s in ambiguous historical topic to %q, want empty", docID, project)
			}
		}
		fileRes, err := sp.SearchScopedWithOptions(mainThread, "scope-history", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if len(fileRes.Results) != 0 {
			t.Fatalf("strict file search leaked unbound historical file after flush: %+v", fileRes.Results)
		}
	})

	t.Run("refresh_entry", func(t *testing.T) {
		sp, file := setupAmbiguousUnbound(t)
		sp.refreshEntrySearchDoc(file.ID)

		var refreshedProject string
		must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, "entry:"+file.ID).Scan(&refreshedProject))
		if refreshedProject != "" {
			t.Fatalf("refreshEntrySearchDoc attributed %s to %q, want empty", file.ID, refreshedProject)
		}
		chatRes, err := sp.SearchScopedWithOptions(mainThread, "Historical report", 10, searchScopeChat, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if len(chatRes.Results) != 0 {
			t.Fatalf("strict chat search leaked unbound historical entry after refresh: %+v", chatRes.Results)
		}
	})

	t.Run("refresh_entry_query_error_does_not_overwrite", func(t *testing.T) {
		sp, file := setupAmbiguousUnbound(t)
		_, err := sp.db.Exec(`ALTER TABLE workers RENAME TO workers_hidden`)
		must(t, err)
		defer func() {
			_, _ = sp.db.Exec(`ALTER TABLE workers_hidden RENAME TO workers`)
		}()

		sp.refreshEntrySearchDoc(file.ID)
		var project string
		must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, "entry:"+file.ID).Scan(&project))
		if project != "" {
			t.Fatalf("refreshEntrySearchDoc overwrote %s project to %q despite query error", file.ID, project)
		}
		if err := saveState(sp.db, sp.st, nil); err == nil {
			t.Fatal("saveState succeeded despite historical project scan failure")
		}
	})
}

func TestDeleteAndOrganizePreserveBoundTopicProjectAttribution(t *testing.T) {
	t.Run("flush_remove_entry", func(t *testing.T) {
		sp, file := seedHistoricalScopeFile(t)
		extra := &Entry{
			ID:     "e105",
			Role:   "collie",
			Thread: mainThread,
			Topic:  file.Topic,
			Text:   "Follow-up report",
			Files:  []replyFile{{Path: file.Files[0].Path}},
			At:     time.Now(),
		}
		sp.mu.Lock()
		sp.st.Entries = append(sp.st.Entries, file, extra)
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		sp.mu.Lock()
		extra.Removed = true
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		for _, docID := range []string{"topic:history", "file:" + file.Files[0].Path} {
			var project string
			must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&project))
			if project != "alpha" {
				t.Fatalf("flush reconcile set %s project = %q, want %q", docID, project, "alpha")
			}
		}
		res, err := sp.SearchScopedWithOptions(mainThread, "scope-history", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if len(res.Results) != 1 || res.Results[0].ID != file.Files[0].Path {
			t.Fatalf("strict file search after flush remove = %+v, want %s", res.Results, file.Files[0].Path)
		}
	})

	t.Run("pending_sync_remove_entry", func(t *testing.T) {
		sp, file := seedHistoricalScopeFile(t)
		extra := &Entry{
			ID:     "e106",
			Role:   "collie",
			Thread: mainThread,
			Topic:  file.Topic,
			Text:   "Pending follow-up report",
			Files:  []replyFile{{Path: file.Files[0].Path}},
			At:     time.Now(),
		}
		sp.mu.Lock()
		sp.st.Entries = append(sp.st.Entries, file, extra)
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		// Persist removed=true directly and let syncPendingSearchDocs reconcile.
		sp.mu.Lock()
		extra.Removed = true
		sp.mu.Unlock()
		tx, err := sp.db.Begin()
		must(t, err)
		defer tx.Rollback()
		must(t, writeEntry(tx, extra))
		must(t, tx.Commit())

		sp.syncPendingSearchDocs()

		for _, docID := range []string{"topic:history", "file:" + file.Files[0].Path} {
			var project string
			must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&project))
			if project != "alpha" {
				t.Fatalf("pending sync reconcile set %s project = %q, want %q", docID, project, "alpha")
			}
		}
		res, err := sp.SearchScopedWithOptions(mainThread, "scope-history", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if len(res.Results) != 1 || res.Results[0].ID != file.Files[0].Path {
			t.Fatalf("strict file search after pending remove = %+v, want %s", res.Results, file.Files[0].Path)
		}
	})

	t.Run("thread_delete", func(t *testing.T) {
		sp, file := seedHistoricalScopeFile(t)
		const delThread = "ext:del-bound-topic"
		other := &Entry{
			ID:     "e107",
			Role:   "collie",
			Thread: delThread,
			Topic:  file.Topic,
			Text:   "Thread copy report",
			Files:  []replyFile{{Path: file.Files[0].Path}},
			At:     time.Now(),
		}
		sp.mu.Lock()
		sp.st.Threads[delThread] = &Thread{ID: delThread, Title: "Delete Me"}
		sp.st.Entries = append(sp.st.Entries, file, other)
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		res, err := sp.deleteThreads(context.Background(), []string{delThread}, nil)
		must(t, err)
		if len(res.Deleted) != 1 || res.Deleted[0] != delThread {
			t.Fatalf("deleteThreads result = %+v", res)
		}

		for _, docID := range []string{"topic:history", "file:" + file.Files[0].Path} {
			var project string
			must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&project))
			if project != "alpha" {
				t.Fatalf("thread delete reconcile set %s project = %q, want %q", docID, project, "alpha")
			}
		}
		fileRes, err := sp.SearchScopedWithOptions(mainThread, "scope-history", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if len(fileRes.Results) != 1 || fileRes.Results[0].ID != file.Files[0].Path {
			t.Fatalf("strict file search after thread delete = %+v, want %s", fileRes.Results, file.Files[0].Path)
		}
	})

	t.Run("topic_organize", func(t *testing.T) {
		sp, file := seedHistoricalScopeFile(t)
		_, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "dest", Project: "beta"})
		must(t, err)
		moved := &Entry{
			ID:     "e108",
			Role:   "collie",
			Thread: mainThread,
			Topic:  file.Topic,
			Text:   "Moved note",
			Files:  []replyFile{{Path: "/reports/moved-note.md"}},
			At:     time.Now(),
		}
		sp.mu.Lock()
		sp.st.Entries = append(sp.st.Entries, file, moved)
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		_, err = sp.organizeTopics(context.Background(), topicOrganizeRequest{
			Entries: []string{moved.ID},
			To:      "dest",
		})
		must(t, err)

		for docID, want := range map[string]string{
			"topic:history":               "alpha",
			"topic:dest":                  "beta",
			"entry:" + moved.ID:           "beta",
			"file:/reports/moved-note.md": "beta",
		} {
			var got string
			must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&got))
			if got != want {
				t.Fatalf("topic organize set %s project = %q, want %q", docID, got, want)
			}
		}
	})
}
