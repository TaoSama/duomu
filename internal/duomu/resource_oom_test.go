package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLinuxProcParsersAndOOMScoreAdjAndNodeHandlers(t *testing.T) {
	memRaw := "MemTotal:       65536000 kB\nMemFree:         2048000 kB\nMemAvailable:   10485760 kB\nSwapTotal:       4194304 kB\nSwapFree:        4194304 kB\n"
	s, ok := parseLinuxMemInfo(memRaw)
	if !ok || s.TotalBytes != 65536000*1024 || s.AvailableBytes != 10485760*1024 {
		t.Fatalf("parseLinuxMemInfo = (%+v, %v)", s, ok)
	}
	if l1, ok := parseLinuxLoad1("12.34 10.00 8.50 4/512 9999\n"); !ok || l1 != 12.34 {
		t.Fatalf("parseLinuxLoad1 = (%v, %v)", l1, ok)
	}
	some10, full10 := parseLinuxPSIMemory("some avg10=12.50 avg60=5.00 avg300=1.00 total=100\nfull avg10=16.25 avg60=4.00 avg300=0.50 total=50\n")
	if some10 != 12.5 || full10 != 16.25 {
		t.Fatalf("parseLinuxPSIMemory = (%v, %v)", some10, full10)
	}

	soft := calcWorkerRSSSoftThreshold(64*guardGiB, "")
	if soft != pctBytes(64*guardGiB, 30.0) {
		t.Fatalf("64G RSS soft threshold = %d", soft)
	}
	if softOff := calcWorkerRSSSoftThreshold(64*guardGiB, "off"); softOff != 0 {
		t.Fatalf("off RSS soft threshold = %d", softOff)
	}
	if softCustom := calcWorkerRSSSoftThreshold(64*guardGiB, "16GiB"); softCustom != 16*guardGiB {
		t.Fatalf("custom RSS soft threshold = %d", softCustom)
	}

	fakeProc := t.TempDir()
	writeProc := func(pid, ppid int, rssKB int, oomAdj int) {
		dir := filepath.Join(fakeProc, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		status := "Name:\tagent\nPPid:\t" + strconv.Itoa(ppid) + "\nVmRSS:\t" + strconv.Itoa(rssKB) + " kB\n"
		if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "oom_score_adj"), []byte(strconv.Itoa(oomAdj)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeProc(1, 0, 100, 0)
	writeProc(200, 1, 1000, 0)
	writeProc(201, 200, 2000, 100)
	writeProc(202, 201, 3000, 600)
	writeProc(999, 200, 500, 0)

	srv := withTestSuper(&Server{}, &Super{superGuard: superGuard{resGuard: resourceGuardState{
		goosOverride:     "linux",
		procRootOverride: fakeProc,
		selfPIDFn:        func() int { return 999 },
		numCPUFn:         func() int { return 32 },
	}}})

	tree := srv.currentSuper().resGuard.readTreeRSS([]int{200})
	if got := tree[200]; got != 6500*1024 {
		t.Fatalf("tree RSS = %d, want %d", got, 6500*1024)
	}

	req := httptest.NewRequest(http.MethodPost, nodeOOMAdjPath, bytes.NewReader([]byte(`{"roots":[{"pid":1},{"pid":200},{"pid":999}]}`)))
	rec := httptest.NewRecorder()
	srv.nodeOOMAdj(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("nodeOOMAdj status = %d: %s", rec.Code, rec.Body.String())
	}
	var adjResp oomAdjResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &adjResp); err != nil {
		t.Fatal(err)
	}
	if adjResp.Bumped != 2 || len(adjResp.OKRoots) != 1 || adjResp.OKRoots[0] != 200 {
		t.Fatalf("adjResp = %+v, want bumped=2 ok_roots=[200]", adjResp)
	}
	readAdj := func(pid int) string {
		b, err := os.ReadFile(filepath.Join(fakeProc, strconv.Itoa(pid), "oom_score_adj"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if readAdj(200) != "500" || readAdj(201) != "500" || readAdj(202) != "600" || readAdj(1) != "0" || readAdj(999) != "0" {
		t.Fatalf("unexpected oom_score_adj values: 200=%s 201=%s 202=%s 1=%s 999=%s",
			readAdj(200), readAdj(201), readAdj(202), readAdj(1), readAdj(999))
	}

	if err := os.WriteFile(filepath.Join(fakeProc, "meminfo"), []byte(memRaw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeProc, "loadavg"), []byte("3.50 2.00 1.50 1/200 1234\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resReq := httptest.NewRequest(http.MethodGet, nodeResourcesPath+"?pids=200", nil)
	resRec := httptest.NewRecorder()
	srv.nodeResources(resRec, resReq)
	if resRec.Code != http.StatusOK {
		t.Fatalf("nodeResources status = %d: %s", resRec.Code, resRec.Body.String())
	}
	var resBody nodeResourcesResponse
	if err := json.Unmarshal(resRec.Body.Bytes(), &resBody); err != nil {
		t.Fatal(err)
	}
	if resBody.TotalBytes != 65536000*1024 || resBody.Load1 != 3.5 || resBody.TreeRSS[200] != 6500*1024 {
		t.Fatalf("unexpected nodeResources response: %+v", resBody)
	}
}

func TestOOMSyncBatchesAndRetriesFailedRoots(t *testing.T) {
	fakeProc := t.TempDir()
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.resGuard.goosOverride = "linux"
	sp.resGuard.procRootOverride = fakeProc
	sp.resGuard.selfPIDFn = func() int { return 999 }

	targets := []rssTarget{{name: "w1", paneID: "p1", managed: true}}
	sp.syncLinuxWorkerOOMAdj(context.Background(), Machine{ID: "", Local: true}, targets, map[string]int{"w1": 500}, nil)
	sp.resGuard.mu.Lock()
	syncedAfterFail := sp.resGuard.entryLocked("").oomAdjSynced[rssWorkerKey("w1", "p1", 500)]
	sp.resGuard.mu.Unlock()
	if syncedAfterFail {
		t.Fatal("failed local oom_score_adj write must not be marked synced")
	}
	if err := os.MkdirAll(filepath.Join(fakeProc, "500"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeProc, "500", "status"), []byte("PPid:\t1\nVmRSS:\t100 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeProc, "500", "oom_score_adj"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sp.syncLinuxWorkerOOMAdj(context.Background(), Machine{ID: "", Local: true}, targets, map[string]int{"w1": 500}, nil)
	sp.resGuard.mu.Lock()
	syncedAfterRetry := sp.resGuard.entryLocked("").oomAdjSynced[rssWorkerKey("w1", "p1", 500)]
	sp.resGuard.mu.Unlock()
	if !syncedAfterRetry {
		t.Fatal("retried local oom_score_adj write should be marked synced")
	}

	var failFirst atomic.Bool
	failFirst.Store(true)
	var batchCount atomic.Int32
	var receivedRoots atomic.Int32
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failFirst.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var body struct {
			Roots []oomAdjRoot `json:"roots"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		batchCount.Add(1)
		receivedRoots.Add(int32(len(body.Roots)))
		okRoots := make([]int, 0, len(body.Roots))
		for _, rt := range body.Roots {
			okRoots = append(okRoots, rt.PID)
		}
		_ = json.NewEncoder(w).Encode(oomAdjResponse{Bumped: len(okRoots), OKRoots: okRoots})
	}))
	defer remoteAPI.Close()

	node := &Machine{
		ID: "linux-node", Name: "linux-node", OS: "linux/amd64", Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	var remTargets []rssTarget
	remPIDs := map[string]int{}
	remExtras := map[string][]int{}
	for i := 0; i < 20; i++ {
		name := "rw-" + strconv.Itoa(i)
		pid := 1000 + i*10
		remTargets = append(remTargets, rssTarget{name: name, paneID: "p" + strconv.Itoa(i) + "@linux-node", managed: true})
		remPIDs[name] = pid
		remExtras[name] = []int{pid + 1, pid + 2}
	}

	sp.syncLinuxWorkerOOMAdj(context.Background(), *node, remTargets, remPIDs, remExtras)
	sp.resGuard.mu.Lock()
	if n := len(sp.resGuard.entryLocked("linux-node").oomAdjSynced); n != 0 {
		sp.resGuard.mu.Unlock()
		t.Fatalf("failed remote sync marked %d roots synced, want 0", n)
	}
	sp.resGuard.mu.Unlock()

	failFirst.Store(false)
	sp.syncLinuxWorkerOOMAdj(context.Background(), *node, remTargets, remPIDs, remExtras)
	if batchCount.Load() != 2 || receivedRoots.Load() != 20 {
		t.Fatalf("remote batching = (%d batches, %d roots), want (2, 20)", batchCount.Load(), receivedRoots.Load())
	}
	sp.resGuard.mu.Lock()
	syncedCount := len(sp.resGuard.entryLocked("linux-node").oomAdjSynced)
	sp.resGuard.mu.Unlock()
	if syncedCount != 20 {
		t.Fatalf("confirmed remote synced roots = %d, want 20", syncedCount)
	}
}

func TestOOMDelayedResponseBodyStillAcknowledgesRoot(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	remoteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		time.Sleep(100 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(oomAdjResponse{Bumped: 1, OKRoots: []int{345}})
	}))
	defer remoteAPI.Close()

	node := &Machine{
		ID: "slow-node", Name: "slow-node", OS: "linux/amd64", Online: true,
		conn:   &herdrConn{dial: newFakeHerdr(t).dial},
		client: &http.Client{Transport: rewriteHost{strings.TrimPrefix(remoteAPI.URL, "http://")}},
	}
	sp.s.herdr.attach(node)

	bumped, confirmed := sp.s.postRemoteNodeOOMAdjRoots(context.Background(), "slow-node", []oomAdjRoot{{PID: 345}})
	if bumped != 1 || !confirmed[345] {
		t.Fatalf("delayed response body lost acknowledgement: bumped=%d confirmed=%v", bumped, confirmed)
	}
}
