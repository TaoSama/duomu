package collie

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func initializeKBPlacementWithArchive(t *testing.T, sp *Super, p *kbPlacement) {
	t.Helper()
	ev := kbEvent{Source: "ext:larkx", Ref: "room", MsgID: "stable", ChatKind: "dm", Text: "survives ownership recovery"}
	if err := sp.kb.ingest.enqueue(ev); err != nil {
		t.Fatal(err)
	}
	if err := sp.kb.ingest.drainDue(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	sp.kb.stop()
	stepKBPlacement(t, p)
}

func requestKBMove(t *testing.T, mux http.Handler, target string) {
	t.Helper()
	body, err := json.Marshal(map[string]string{"machine": target})
	if err != nil {
		t.Fatal(err)
	}
	res := callKBPlacement(mux, http.MethodPost, "/api/super/kb/machine", "test-tok", string(body))
	if res.Code != http.StatusOK {
		t.Fatalf("move to %q: %d %s", target, res.Code, res.Body)
	}
}

func assertKBMoveArchivedSearch(t *testing.T, mux http.Handler) {
	t.Helper()
	got := callKBPlacement(mux, http.MethodGet, "/api/kb/search?q=survives", "test-tok", "")
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "survives ownership recovery") {
		t.Fatalf("archive search: %d %s", got.Code, got.Body)
	}
}

func TestKBPlacementRecoversFrozenSourceAfterHubRestart(t *testing.T) {
	sp, p, source, machine, mux := kbTestPlacement(t)
	initializeKBPlacementWithArchive(t, sp, p)
	requestKBMove(t, mux, machine.ID)
	for range 3 {
		stepKBPlacement(t, p)
	}
	requestKBMove(t, mux, "")
	epoch := p.record.Epoch
	// This completed freeze models an interruption after the source disabled
	// writes, before the hub can advance its durable copy phase.
	var emitted bytes.Buffer
	if err := source.export(t.Context(), epoch, &emitted); err != nil {
		t.Fatal(err)
	}
	rec, err := readKBOwnerRecord(source.livePath())
	if err != nil || rec.Epoch != epoch || !rec.Frozen {
		t.Fatalf("source not fenced before restart: %+v %v", rec, err)
	}
	restarted, err := newKBPlacement(sp.s, sp.dir)
	if err != nil {
		t.Fatal(err)
	}
	sp.s.kbPlacement, sp.s.kbResourceHop = restarted, restarted.serveResource
	if restarted.record.Stage != kbPlacementCopy {
		t.Fatalf("copy intent not loaded: %+v", restarted.record)
	}
	sp.s.herdr.detach(machine.ID, machine)
	if err := restarted.step(t.Context()); !errors.Is(err, errKBSourcePreflight) {
		t.Fatalf("preflight before node reconnect: %v", err)
	}
	if restarted.record.Stage != kbPlacementResume || restarted.record.Epoch <= epoch {
		t.Fatalf("restart must resume at a fresh epoch: %+v", restarted.record)
	}

	machine.Online = true
	sp.s.herdr.attach(machine)
	stepKBPlacement(t, restarted)
	if restarted.record.Stage != kbPlacementReady || restarted.record.Machine != machine.ID {
		t.Fatalf("source did not resume: %+v", restarted.record)
	}
	assertKBMoveArchivedSearch(t, mux)
}

func TestKBPlacementStreamsArchiveBetweenNodes(t *testing.T) {
	sp, p, _, first, mux := kbTestPlacement(t)
	initializeKBPlacementWithArchive(t, sp, p)
	requestKBMove(t, mux, first.ID)
	for range 3 {
		stepKBPlacement(t, p)
	}
	secondRuntime := &kbOwnerRuntime{root: t.TempDir()}
	t.Cleanup(func() {
		secondRuntime.mu.Lock()
		defer secondRuntime.mu.Unlock()
		if err := secondRuntime.closeLocked(); err != nil {
			t.Error(err)
		}
	})
	api := kbNodeTunnelHandler((&Server{node: true, kbRuntimeNode: secondRuntime}).NodeRoutes())
	_, second := remoteNode(t, nil, api, false)
	second.ID = "second-node"
	sp.s.herdr.attach(second)

	requestKBMove(t, mux, second.ID)
	stepKBPlacement(t, p)
	if _, err := os.Stat(filepath.Join(secondRuntime.stagePath(), kbRuntimeDBFile)); err != nil {
		t.Fatalf("copy was not staged on the target node: %v", err)
	}
	if _, err := os.Stat(p.local.stagePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("node-to-node copy staged on the hub: %v", err)
	}
	stepKBPlacement(t, p)
	stepKBPlacement(t, p)
	if p.record.Machine != second.ID || p.record.Stage != kbPlacementReady {
		t.Fatalf("target did not take ownership: %+v", p.record)
	}
	assertKBMoveArchivedSearch(t, mux)
}

func TestKBPlacementPreflightChecksSpaceOnBothMachines(t *testing.T) {
	for _, tc := range []struct {
		name               string
		source, targetFree uint64
		want               error
	}{
		{"source cannot write SQLite snapshot", 16 << 20, 1 << 30, errKBSourceSpace},
		{"target cannot fit rounded files", 1 << 30, 30 << 20, errKBTargetSpace},
		{"both can complete the copy", 1 << 30, 1 << 30, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const epoch = 11
			space := func(measure bool, wantEpoch uint64, reply kbOwnerDiskSpace) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || (r.URL.Query().Get("measure") == "1") != measure ||
						r.Header.Get(kbEpochHeader) != strconv.FormatUint(wantEpoch, 10) {
						t.Errorf("space query: %s %s epoch=%q", r.Method, r.URL, r.Header.Get(kbEpochHeader))
					}
					writeJSON(w, http.StatusOK, reply)
				}
			}
			herdr, source := remoteNode(t, nil, space(true, epoch, kbOwnerDiskSpace{
				Available: tc.source, Bytes: 2 << 20, DatabaseBytes: 1 << 20, Entries: 4096,
			}), false)
			_, target := remoteNode(t, nil, space(false, epoch+1, kbOwnerDiskSpace{
				Available: tc.targetFree, BlockSize: 4096,
			}), false)
			target.ID = "target"
			herdr.attach(target)
			p := &kbPlacement{host: &Server{herdr: herdr}}
			if err := p.preflightTransfer(t.Context(), source.ID, target.ID, epoch); !errors.Is(err, tc.want) {
				t.Fatalf("space preflight = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestKBPlacementCleansAbandonedStageAfterReceiverLosesAck(t *testing.T) {
	sp, p, target, _, mux := kbTestPlacement(t)
	initializeKBPlacementWithArchive(t, sp, p)
	api := kbNodeTunnelHandler((&Server{node: true, kbRuntimeNode: target}).NodeRoutes())
	herdr, remote := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == kbOwnerPath+"import" {
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Errorf("fixture did not finish importing: %d %s", rec.Code, rec.Body)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		api.ServeHTTP(w, r)
	}), false)
	sp.s.herdr = herdr
	requestKBMove(t, mux, remote.ID)
	if err := p.step(t.Context()); err == nil || p.record.Stage != kbPlacementResume {
		t.Fatalf("lost acknowledgement did not leave source for resume: %+v %v", p.record, err)
	}
	if _, err := os.Stat(target.stagePath()); err != nil {
		t.Fatalf("lost acknowledgement fixture left no target stage: %v", err)
	}
	stepKBPlacement(t, p)
	if _, err := os.Stat(target.stagePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("abandoned stage still on destination: %v", err)
	}
	assertKBMoveArchivedSearch(t, mux)
}

func TestKBPlacementCleanupSkipsOfflineHeadAndProtectsNewEpoch(t *testing.T) {
	_, p, _, _, _ := kbTestPlacement(t)
	owner := p.local
	makeArchive := func(path string, epoch uint64, frozen bool) {
		t.Helper()
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeKBOwnerRecord(path, kbOwnerRecord{Epoch: epoch, Frozen: frozen}); err != nil {
			t.Fatal(err)
		}
	}
	makeArchive(owner.livePath(), 6, false)
	retired := filepath.Join(owner.root, "retired-6")
	makeArchive(retired, 2, true)
	undeletable := filepath.Join(owner.root, "retired-8")
	makeArchive(undeletable, 7, true)
	p.record.PendingClean = []kbOldOwner{{Machine: "offline", Epoch: 1}, {Epoch: 2}}
	if err := p.cleanPrevious(t.Context()); err == nil {
		t.Fatal("fixture's offline machine unexpectedly answered")
	}
	if len(p.record.PendingClean) != 1 || p.record.PendingClean[0].Machine != "offline" {
		t.Fatalf("offline head blocked other cleanup: %+v", p.record.PendingClean)
	}
	if _, err := os.Stat(retired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired old ownership was not reclaimed: %v", err)
	}
	for _, path := range []string{owner.livePath(), undeletable} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("newer ownership disappeared: %s %v", path, err)
		}
	}

	if err := owner.prepareStageLocked(8); err != nil {
		t.Fatal(err)
	}
	// Emulate a crash during transfer, before the complete snapshot writes its
	// marker. The preceding durable intent identifies the partial directory.
	if err := os.Mkdir(owner.stagePath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := owner.discardStage(7); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(owner.stagePath()); err != nil {
		t.Fatalf("an earlier cleanup removed the new stage: %v", err)
	}
	if err := owner.discardStage(8); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(owner.stagePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial stage not reclaimed: %v", err)
	}
}

func TestKBRuntimeSnapshotRecoversDatabaseAfterWriterExit(t *testing.T) {
	const childDir = "COLLIE_KB_TEST_UNCLEAN_DB"
	const uncleanExit = 77
	if dir := os.Getenv(childDir); dir != "" {
		db := openTestKBRuntimeDB(t, dir)
		if _, err := db.Exec("INSERT INTO kv(k,v) VALUES('committed_test','survives-wal-recovery')"); err != nil {
			t.Fatal(err)
		}
		// Exit without SQLite closing or checkpointing committed WAL pages.
		os.Exit(uncleanExit)
	}
	dir := t.TempDir()
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestKBRuntimeSnapshotRecoversDatabaseAfterWriterExit$")
	child.Env = append(os.Environ(), childDir+"="+dir)
	output, err := child.CombinedOutput()
	var stopped *exec.ExitError
	if !errors.As(err, &stopped) || stopped.ExitCode() != uncleanExit {
		t.Fatalf("unclean database fixture: %v %s", err, output)
	}
	path := filepath.Join(dir, kbRuntimeDBFile)
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("fixture did not leave a committed WAL: %v", err)
	}
	if err := os.Remove(path + "-shm"); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "snapshot.sqlite")
	if err := vacuumKBInto(t.Context(), path, dst); err != nil {
		t.Fatalf("could not recover and export the WAL: %v", err)
	}
	db, err := openKBRuntimeDB(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err := db.QueryRow("SELECT v FROM kv WHERE k='committed_test'").Scan(&value); err != nil || value != "survives-wal-recovery" {
		t.Fatalf("snapshot lost committed WAL pages: %q %v", value, err)
	}
}
