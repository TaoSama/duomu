package duomu

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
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

func TestTopicOrganizeReconcilesUnmovedHistoryWhenInferredProjectChanges(t *testing.T) {
	sp, file := seedHistoricalScopeFile(t)
	// Seed a cold alpha cwd row in DB (outside sp.st.Entries) and unbind history
	// so history's attribution is inferred as alpha from historical DB state.
	alphaRow := &Entry{ID: "e101", Role: "user", Thread: mainThread, Topic: file.Topic, Cwd: "/work/alpha", At: file.At}
	incoming := &Entry{ID: "e200", Role: "user", Thread: mainThread, Topic: "incoming", Cwd: "/work/beta", Text: "beta note", At: time.Now()}
	tx, err := sp.db.Begin()
	must(t, err)
	defer tx.Rollback()
	must(t, writeEntry(tx, alphaRow))
	must(t, tx.Commit())

	_, err = sp.DeleteProjectScopeConfig("topic:history")
	must(t, err)
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, incoming)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	for _, docID := range []string{"topic:history", "entry:" + file.ID, "file:" + file.Files[0].Path} {
		var proj string
		must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&proj))
		if proj != "alpha" {
			t.Fatalf("before organize: %s project = %q, want alpha", docID, proj)
		}
	}

	genBefore := sp.searchDeleteGen
	_, err = sp.organizeTopics(context.Background(), topicOrganizeRequest{
		Entries: []string{incoming.ID},
		To:      file.Topic,
	})
	must(t, err)

	if sp.searchDeleteGen <= genBefore {
		t.Fatalf("expected searchDeleteGen to advance after topic project inference change: before=%d after=%d", genBefore, sp.searchDeleteGen)
	}
	for _, docID := range []string{"topic:history", "entry:" + file.ID, "file:" + file.Files[0].Path} {
		var proj string
		must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&proj))
		if proj != "" {
			t.Fatalf("after organize ambiguity: %s project = %q, want empty", docID, proj)
		}
	}
	fileRes, err := sp.SearchScopedWithOptions(mainThread, "scope-history", 10, searchScopeFile, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	must(t, err)
	if len(fileRes.Results) != 0 {
		t.Fatalf("strict file search leaked ambiguous historical file after organize: %+v", fileRes.Results)
	}

	// Moving the conflicting beta entry back out restores unambiguous alpha attribution.
	_, err = sp.organizeTopics(context.Background(), topicOrganizeRequest{
		Entries: []string{incoming.ID},
		To:      "incoming",
	})
	must(t, err)
	for _, docID := range []string{"topic:history", "entry:" + file.ID, "file:" + file.Files[0].Path} {
		var proj string
		must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&proj))
		if proj != "alpha" {
			t.Fatalf("after removing conflict: %s project = %q, want alpha", docID, proj)
		}
	}
	fileRes, err = sp.SearchScopedWithOptions(mainThread, "scope-history", 10, searchScopeFile, "", searchOptions{
		Project:            "alpha",
		StrictProjectScope: true,
	})
	must(t, err)
	if len(fileRes.Results) != 1 || fileRes.Results[0].ID != file.Files[0].Path {
		t.Fatalf("strict file search after restoring alpha = %+v, want %s", fileRes.Results, file.Files[0].Path)
	}
}

func TestTopicOrganizePreservesColdUnboundSharedFileAttribution(t *testing.T) {
	sp, _, _ := newPendingTestEnv(t)
	_, err := sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "src", Project: "alpha"})
	must(t, err)
	_, err = sp.SetProjectScopeConfig(ProjectScopeConfig{Kind: "topic", Name: "dst", Project: "beta"})
	must(t, err)

	now := time.Now().Truncate(time.Second)
	coldCwd := &Entry{
		ID:     "e301",
		Role:   "user",
		Thread: mainThread,
		Topic:  "cold",
		Cwd:    "/work/gamma",
		Text:   "cold gamma context",
		At:     now.Add(-72 * time.Hour),
	}
	coldFile := &Entry{
		ID:     "e302",
		Role:   "collie",
		Thread: mainThread,
		Topic:  "cold",
		Text:   "Cold shared deliverable",
		Files:  []replyFile{{Path: "/reports/shared-cold.md"}},
		At:     now.Add(-1 * time.Hour),
	}
	tx, err := sp.db.Begin()
	must(t, err)
	defer tx.Rollback()
	must(t, writeEntry(tx, coldCwd))
	must(t, writeEntry(tx, coldFile))
	must(t, tx.Commit())
	must(t, sp.runSearchBackfill())

	var beforeProj string
	must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, "file:/reports/shared-cold.md").Scan(&beforeProj))
	if beforeProj != "gamma" {
		t.Fatalf("before organize: cold shared file project = %q, want gamma", beforeProj)
	}

	moved := &Entry{
		ID:     "e303",
		Role:   "collie",
		Thread: mainThread,
		Topic:  "src",
		Text:   "Older src reference",
		Files:  []replyFile{{Path: "/reports/shared-cold.md"}},
		At:     now.Add(-48 * time.Hour),
	}
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, moved)
	sp.changed()
	sp.mu.Unlock()
	sp.flush()

	_, err = sp.organizeTopics(context.Background(), topicOrganizeRequest{
		Entries: []string{moved.ID},
		To:      "dst",
	})
	must(t, err)

	var afterProj string
	must(t, sp.db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, "file:/reports/shared-cold.md").Scan(&afterProj))
	if afterProj != "gamma" {
		t.Fatalf("after organize between bound topics: cold shared file project = %q, want gamma", afterProj)
	}
	hits, err := sp.SearchScopedWithOptions(mainThread, "shared-cold", 10, searchScopeFile, "", searchOptions{
		Project:            "gamma",
		StrictProjectScope: true,
	})
	must(t, err)
	if len(hits.Results) != 1 || hits.Results[0].ID != "/reports/shared-cold.md" {
		t.Fatalf("strict gamma file search after organize = %+v, want /reports/shared-cold.md", hits.Results)
	}
}

func TestRoutineDirtyAndNoopFlushSkipUnrelatedProjectHistoryScans(t *testing.T) {
	openCaptured := func(t *testing.T) (*sql.DB, *queryCaptureConnector) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "herd.db")
		setup, err := openDB(path)
		must(t, err)
		must(t, setup.Close())
		counter := &queryCaptureConnector{dsn: "file:" + path}
		db := sql.OpenDB(counter)
		t.Cleanup(func() { _ = db.Close() })
		db.SetMaxOpenConns(1)
		return db, counter
	}

	t.Run("unrelated_dirty_flush_skips_project_history_scans", func(t *testing.T) {
		db, counter := openCaptured(t)
		now := time.Now().Truncate(time.Second)

		// Seed ambiguous historical topic (DB beta + memory alpha) plus an old removed entry.
		oldBeta := &Entry{ID: "e401", Role: "user", Thread: mainThread, Topic: "history", Cwd: "/work/beta", At: now.Add(-48 * time.Hour)}
		tx, err := db.Begin()
		must(t, err)
		defer tx.Rollback()
		must(t, writeEntry(tx, oldBeta))
		must(t, tx.Commit())

		st := defaultState()
		st.Threads[mainThread] = &Thread{ID: mainThread, LastAt: now}
		liveFile := &Entry{
			ID:     "e402",
			Role:   "collie",
			Thread: mainThread,
			Topic:  "history",
			Text:   "Live report",
			Files:  []replyFile{{Path: "/reports/live-history.md"}},
			At:     now.Add(-2 * time.Hour),
		}
		liveAlpha := &Entry{ID: "e403", Role: "user", Thread: mainThread, Topic: "history", Cwd: "/work/alpha", Text: "alpha msg", At: now.Add(-1 * time.Hour)}
		removedOld := &Entry{ID: "e404", Role: "user", Thread: mainThread, Topic: "removed-topic", Text: "gone", Removed: true, At: now.Add(-30 * time.Minute)}
		st.Entries = []*Entry{liveFile, liveAlpha, removedOld}

		sp := &Super{db: db, st: st, searchHashes: map[string]string{}}
		must(t, sp.initStateSaveVersions())

		// Initial flush indexes live entries and resolves history as ambiguous ("").
		sp.mu.Lock()
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		for _, docID := range []string{"topic:history", "entry:e402", "file:/reports/live-history.md"} {
			var proj string
			must(t, db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&proj))
			if proj != "" {
				t.Fatalf("initial flush: %s project = %q, want empty", docID, proj)
			}
		}

		// Trigger an unrelated dirty flush (no topic/entry/worker change).
		counter.reset()
		sp.mu.Lock()
		sp.st.RemindedAt = now
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		if got := counter.projectHistoryScans(); got != 0 {
			t.Fatalf("unrelated dirty flush ran %d project history scans, want 0", got)
		}
		// Ambiguous attribution must remain intact after the skipped flush.
		for _, docID := range []string{"topic:history", "entry:e402", "file:/reports/live-history.md"} {
			var proj string
			must(t, db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&proj))
			if proj != "" {
				t.Fatalf("after unrelated dirty flush: %s project = %q, want empty", docID, proj)
			}
		}
	})

	t.Run("noop_removed_entry_flush_skips_project_history_scans", func(t *testing.T) {
		db, counter := openCaptured(t)
		now := time.Now().Truncate(time.Second)
		st := defaultState()
		st.Threads[mainThread] = &Thread{ID: mainThread, LastAt: now}
		e1 := &Entry{ID: "e501", Role: "user", Thread: mainThread, Text: "see /repo/a.png", Topic: "Alpha", At: now}
		st.Entries = []*Entry{e1}
		must(t, saveStateWithKVAndSearchCache(db, st, nil, nil, map[string]string{}))

		e1.Removed = true
		must(t, saveStateWithKVAndSearchCache(db, st, nil, nil, map[string]string{}))

		counter.reset()
		must(t, saveStateWithKVAndSearchCache(db, st, nil, nil, map[string]string{}))
		if got := counter.entryReconcileScans(); got != 0 {
			t.Fatalf("no-op flush ran %d reconcile scans, want 0", got)
		}
		if got := counter.projectHistoryScans(); got != 0 {
			t.Fatalf("no-op flush ran %d project history scans, want 0", got)
		}
	})

	t.Run("topic_project_lookup_uses_covering_index", func(t *testing.T) {
		db, _ := openCaptured(t)
		checkPlan := func(query string, wantIdx string) {
			t.Helper()
			rows, err := db.Query("EXPLAIN QUERY PLAN "+query, "history")
			must(t, err)
			defer rows.Close()
			var lines []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				must(t, rows.Scan(&id, &parent, &notused, &detail))
				lines = append(lines, detail)
			}
			must(t, rows.Err())
			plan := strings.Join(lines, " | ")
			if !strings.Contains(plan, wantIdx) {
				t.Fatalf("query plan = %q, want covering index %q", plan, wantIdx)
			}
		}
		checkPlan(entriesTopicCwdQuery+` AND `+topicKeySQLExpr+` IN (?)`, "entries_topic_cwd")
		checkPlan(workersTopicCwdQuery+` AND `+topicKeySQLExpr+` IN (?)`, "workers_topic_cwd")
	})
}

func TestSharedFileFlushKeepsNewerOtherTopicSource(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	must(t, sp.initStateSaveVersions())
	now := time.Now().Truncate(time.Second)
	mk := func(id, topic string, at time.Time) *Entry {
		return &Entry{
			ID:     id,
			Topic:  topic,
			Thread: mainThread,
			Role:   "collie",
			Text:   "deliverable",
			Cwd:    "/work/" + topic,
			At:     at,
			Files:  []replyFile{{Path: "/reports/independent.md"}},
		}
	}
	olderAlpha := mk("e10", "alpha", now.Add(-time.Hour))
	newerBeta := mk("e11", "beta", now)
	alphaTextOnly := mk("e12", "alpha", now)
	alphaTextOnly.Files = nil

	sp.mu.Lock()
	sp.st.Entries = []*Entry{olderAlpha, newerBeta, alphaTextOnly}
	sp.mu.Unlock()

	for i := 0; i < 2; i++ {
		sp.mu.Lock()
		if i == 1 {
			alphaTextOnly.Text = "edited"
		}
		sp.changed()
		err := sp.flushLocked()
		sp.mu.Unlock()
		must(t, err)

		var proj, route string
		must(t, db.QueryRow(`SELECT project, route_json FROM search_docs WHERE doc_id='file:/reports/independent.md'`).Scan(&proj, &route))
		hits, err := sp.SearchScopedWithOptions(mainThread, "independent", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if proj != "beta" || !strings.Contains(route, `"e11"`) || len(hits.Results) != 0 {
			t.Fatalf("flush %d: shared file regressed to proj=%q route=%s alphaHits=%d (want beta / e11 / 0)", i, proj, route, len(hits.Results))
		}
	}
}

func TestUnicodeTopicHistoryResolvesColdEntriesWorkersAndMigration(t *testing.T) {
	t.Run("cold_entry_conflict", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		now := time.Now().Truncate(time.Second)
		tx, err := db.Begin()
		must(t, err)
		defer tx.Rollback()
		must(t, writeEntry(tx, &Entry{
			ID:     "e90",
			Topic:  "Équipe",
			Role:   "user",
			Thread: mainThread,
			Cwd:    "/work/beta",
			At:     now.Add(-time.Hour),
		}))
		must(t, tx.Commit())

		sp.mu.Lock()
		sp.st.Entries = []*Entry{
			{ID: "e91", Topic: "Équipe", Role: "user", Thread: mainThread, Cwd: "/work/alpha", At: now},
			{ID: "e92", Topic: "Équipe", Role: "collie", Thread: mainThread, At: now, Files: []replyFile{{Path: "/reports/unicode-entry.md"}}},
		}
		sp.changed()
		err = sp.flushLocked()
		sp.mu.Unlock()
		must(t, err)

		var proj string
		must(t, db.QueryRow(`SELECT project FROM search_docs WHERE doc_id='file:/reports/unicode-entry.md'`).Scan(&proj))
		hits, err := sp.SearchScopedWithOptions(mainThread, "unicode-entry", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if proj != "" || len(hits.Results) != 0 {
			t.Fatalf("unicode cold entry conflict leaked: proj=%q alphaHits=%d, want empty / 0", proj, len(hits.Results))
		}
	})

	t.Run("cold_worker_conflict", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		now := time.Now().Truncate(time.Second)
		tx, err := db.Begin()
		must(t, err)
		defer tx.Rollback()
		must(t, writeWorker(tx, &Worker{
			Name:      "w-unicode-beta",
			Topic:     "Équipe",
			Thread:    mainThread,
			Cwd:       "/work/beta",
			Status:    "done",
			CreatedAt: now.Add(-time.Hour),
		}))
		must(t, tx.Commit())

		sp.mu.Lock()
		sp.st.Entries = []*Entry{
			{ID: "e93", Topic: "équipe", Role: "user", Thread: mainThread, Cwd: "/work/alpha", At: now},
			{ID: "e94", Topic: "Équipe", Role: "collie", Thread: mainThread, At: now, Files: []replyFile{{Path: "/reports/unicode-worker.md"}}},
		}
		sp.changed()
		err = sp.flushLocked()
		sp.mu.Unlock()
		must(t, err)

		var proj string
		must(t, db.QueryRow(`SELECT project FROM search_docs WHERE doc_id='file:/reports/unicode-worker.md'`).Scan(&proj))
		hits, err := sp.SearchScopedWithOptions(mainThread, "unicode-worker", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if proj != "" || len(hits.Results) != 0 {
			t.Fatalf("unicode cold worker conflict leaked: proj=%q alphaHits=%d, want empty / 0", proj, len(hits.Results))
		}
	})

	t.Run("legacy_db_upgrade_migrates_unicode_topic_key", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "legacy-unicode.db")
		rawDB, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
		must(t, err)
		// Create legacy entries & workers tables without topic_key column.
		_, err = rawDB.Exec(`
			CREATE TABLE kv (k TEXT PRIMARY KEY, v TEXT NOT NULL);
			CREATE TABLE workers (name TEXT PRIMARY KEY, created_at INTEGER NOT NULL, data TEXT NOT NULL);
			CREATE TABLE entries (id TEXT PRIMARY KEY, n INTEGER NOT NULL, at INTEGER NOT NULL, thread TEXT NOT NULL, data TEXT NOT NULL);
			INSERT INTO entries(id,n,at,thread,data) VALUES('e-leg',1,100,'chat:main','{"id":"e-leg","role":"user","thread":"chat:main","topic":"Équipe","cwd":"/work/beta"}');
			INSERT INTO workers(name,created_at,data) VALUES('w-leg',100,'{"name":"w-leg","thread":"chat:main","topic":"Übung","cwd":"/work/beta"}');
		`)
		must(t, err)
		must(t, rawDB.Close())

		db, err := openDB(path)
		must(t, err)
		defer db.Close()

		var eKey, wKey string
		must(t, db.QueryRow(`SELECT topic_key FROM entries WHERE id='e-leg'`).Scan(&eKey))
		must(t, db.QueryRow(`SELECT topic_key FROM workers WHERE name='w-leg'`).Scan(&wKey))
		if eKey != "équipe" || wKey != "übung" {
			t.Fatalf("migrated topic_key = (%q, %q), want (\"équipe\", \"übung\")", eKey, wKey)
		}
	})

	t.Run("unicode_topic_rebind_and_organize_reconciles_cold_history", func(t *testing.T) {
		sp, db, _ := newPendingTestEnv(t)
		now := time.Now().Truncate(time.Second)
		tx, err := db.Begin()
		must(t, err)
		defer tx.Rollback()
		must(t, writeEntry(tx, &Entry{
			ID:     "e95",
			Topic:  "Équipe",
			Role:   "user",
			Thread: mainThread,
			Cwd:    "/work/alpha",
			At:     now.Add(-2 * time.Hour),
		}))
		must(t, writeEntry(tx, &Entry{
			ID:     "e96",
			Topic:  "Équipe",
			Role:   "collie",
			Thread: mainThread,
			Text:   "Unicode report",
			Files:  []replyFile{{Path: "/reports/unicode-org.md"}},
			At:     now.Add(-2 * time.Hour),
		}))
		must(t, writeWorker(tx, &Worker{
			Name:      "w-unicode-cold",
			Topic:     "Équipe",
			Thread:    mainThread,
			Status:    "done",
			CreatedAt: now.Add(-2 * time.Hour),
		}))
		must(t, tx.Commit())
		must(t, sp.runSearchBackfill())

		for _, docID := range []string{"topic:équipe", "entry:e96", "worker:w-unicode-cold", "file:/reports/unicode-org.md"} {
			var p string
			must(t, db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&p))
			if p != "alpha" {
				t.Fatalf("before organize: %s project = %q, want alpha", docID, p)
			}
		}

		// Move a beta entry into lowercase "équipe"; cold "Équipe" docs must reconcile to "".
		incoming := &Entry{ID: "e97", Topic: "other", Role: "user", Thread: mainThread, Cwd: "/work/beta", Text: "beta", At: now}
		sp.mu.Lock()
		sp.st.Entries = append(sp.st.Entries, incoming)
		sp.changed()
		sp.mu.Unlock()
		sp.flush()

		_, err = sp.organizeTopics(context.Background(), topicOrganizeRequest{
			Entries: []string{incoming.ID},
			To:      "équipe",
		})
		must(t, err)

		for _, docID := range []string{"topic:équipe", "entry:e96", "worker:w-unicode-cold", "file:/reports/unicode-org.md"} {
			var p string
			must(t, db.QueryRow(`SELECT project FROM search_docs WHERE doc_id=?`, docID).Scan(&p))
			if p != "" {
				t.Fatalf("after unicode organize conflict: %s project = %q, want empty", docID, p)
			}
		}
		hits, err := sp.SearchScopedWithOptions(mainThread, "unicode-org", 10, searchScopeFile, "", searchOptions{
			Project:            "alpha",
			StrictProjectScope: true,
		})
		must(t, err)
		if len(hits.Results) != 0 {
			t.Fatalf("strict alpha search leaked unicode file after organize: %+v", hits.Results)
		}
	})
}
