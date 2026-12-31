package duomu

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestHASlowTransferSurvivesShortControlTimeout(t *testing.T) {
	ctx := t.Context()
	const peerTok = "scale-timeout-tok"
	const controlTimeout = 10 * time.Second
	const transferDelay = 30 * time.Second
	const transferTimeout = time.Minute

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	// Snapshot & failover RPCs take transferDelay, a large DB across a
	// high-latency link. Nothing waits for it: a request whose deadline comes
	// sooner has timed out, and any other goes straight through.
	var slowProbe atomic.Bool
	var finalSeen atomic.Bool
	var pushCount, pullCount atomic.Int32

	slowLink := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		slow := false
		switch r.URL.Path {
		case "/api/ha/sync/snapshot":
			pullCount.Add(1)
			slow = true
		case "/api/ha/sync/push":
			pushCount.Add(1)
			slow = true
		case haLivePath, haLivePreparePath, haLiveFinishPath:
			if sendsLastData(r) {
				finalSeen.Store(true)
			}
			slow = true
		case "/api/ha/promote", "/api/ha/demote":
			slow = true
		case "/api/ha/probe":
			slow = slowProbe.Load()
		}
		if deadline, ok := r.Context().Deadline(); slow && ok && time.Until(deadline) < transferDelay {
			return nil, context.DeadlineExceeded
		}
		return http.DefaultTransport.RoundTrip(r)
	})

	primary.ha.httpClient = &http.Client{Timeout: controlTimeout, Transport: slowLink}
	primary.ha.transferTimeoutOverride = transferTimeout
	standby.ha.httpClient = &http.Client{Timeout: controlTimeout, Transport: slowLink}
	standby.ha.transferTimeoutOverride = transferTimeout

	if err := testKVSet(primary.ha.db, "k_before_add", "v1"); err != nil {
		t.Fatal(err)
	}

	// 1. Control-plane probe MUST still fail fast when /api/ha/probe exceeds controlTimeout.
	slowProbe.Store(true)
	if _, err := primary.ha.ProbeStandby(ctx, standby.ts.URL); err == nil {
		t.Fatal("expected slow control-plane probe to time out")
	}
	slowProbe.Store(false)

	// 2. Initial AddWarmStandby (non-final push) succeeds despite a delay past the control timeout.
	if _, err := primary.ha.AddWarmStandby(ctx, "standby-slow", standby.ts.URL, peerTok, true, false); err != nil {
		t.Fatalf("AddWarmStandby with slow push failed: %v", err)
	}
	if pushCount.Load() < 1 {
		t.Fatalf("expected push to hit standby proxy")
	}

	// 3. Standby periodic pull succeeds despite a delay past the control timeout.
	if err := testKVSet(primary.ha.db, "k_pull", "pulled_v2"); err != nil {
		t.Fatal(err)
	}
	standby.ha.standbyTickOnce(ctx, primary.ts.URL)
	if pullCount.Load() < 1 {
		t.Fatalf("expected pull to hit primary proxy")
	}
	standby.ha.mu.RLock()
	gotSeq := standby.ha.standbySyncSeq
	standby.ha.mu.RUnlock()
	if gotSeq < 2 {
		t.Fatalf("standby pull did not commit newer snapshot: seq=%d", gotSeq)
	}

	// 4. Planned switchover (drill with slow transfers + slow /api/ha/promote) succeeds.
	if err := testKVSet(primary.ha.db, "k_final", "final_v3"); err != nil {
		t.Fatal(err)
	}
	if _, err := primary.ha.TriggerFailover(ctx, "drill"); err != nil {
		t.Fatalf("planned drill failover with slow final push/promote failed: %v", err)
	}
	if !finalSeen.Load() {
		t.Fatal("expected the last data to be sent during planned drill")
	}
	if standby.ha.Role() != "primary" {
		t.Fatalf("standby role after drill = %s, want primary", standby.ha.Role())
	}
	standby.ha.mu.RLock()
	gotFinal := testKVGet(standby.ha.db, "k_final")
	standby.ha.mu.RUnlock()
	if gotFinal != "final_v3" {
		t.Fatalf("standby missing final write: got %q", gotFinal)
	}

	// 5. Write on promoted standby and run failback (slow demote + slow reverse snapshot pull).
	if err := testKVSet(standby.ha.db, "k_failback", "from_standby_v4"); err != nil {
		t.Fatal(err)
	}
	if _, err := primary.ha.TriggerFailover(ctx, "failback"); err != nil {
		t.Fatalf("failback with slow reverse pull failed: %v", err)
	}
	if primary.ha.Role() != "primary" {
		t.Fatalf("primary role after failback = %s, want primary", primary.ha.Role())
	}
	primary.ha.mu.RLock()
	gotFailback := testKVGet(primary.ha.db, "k_failback")
	primary.ha.mu.RUnlock()
	if gotFailback != "from_standby_v4" {
		t.Fatalf("primary missing standby write after failback: got %q", gotFailback)
	}
}

// A peer that takes the request and never answers must not hold up the probe,
// or an outage is noticed late.
func TestHAProbeOfAHungPeerEndsAtItsDeadline(t *testing.T) {
	const peer = "http://127.0.0.1:1"
	const longestProbe = 10 * time.Second
	const longestHealthTick = 4 * time.Second

	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{Standby: true, PrimaryURL: peer, PeerToken: "hung-peer-tok"})
	// Only the transport is replaced: the time limits are the ones in use.
	standby.ha.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	standby.ha.mu.Lock()
	standby.ha.standbySnapPath, standby.ha.standbySnapSHA, standby.ha.standbySnapEpoch = "snapshot.db", "sha", max(1, standby.ha.cfg.Lease.Epoch)
	standby.ha.mu.Unlock()

	synctest.Test(t, func(t *testing.T) {
		limit := standby.ha.httpClient.Timeout
		if limit <= 0 || limit > longestProbe {
			t.Fatalf("control requests may take %s, want at most %s", limit, longestProbe)
		}
		started := time.Now()
		if _, err := standby.ha.ProbeStandby(t.Context(), peer); !errors.Is(err, errHAProbeFailed) {
			t.Fatalf("probe of a hung peer: %v", err)
		}
		if took := time.Since(started); took != limit {
			t.Fatalf("probe of a hung peer took %s, want %s", took, limit)
		}

		started = time.Now()
		standby.ha.standbyHealthTickOnce(t.Context(), peer)
		if took := time.Since(started); took > longestHealthTick {
			t.Fatalf("health check of a hung primary took %s, want at most %s", took, longestHealthTick)
		}
		standby.ha.mu.RLock()
		defer standby.ha.mu.RUnlock()
		if standby.ha.primaryDownSince.IsZero() {
			t.Fatal("a hung primary was not recorded as down")
		}
	})
}

func TestHASnapshotNoChangeSkipsVacuumWith304AndSingleFlight(t *testing.T) {
	ctx := t.Context()
	const peerTok = "scale-304-tok"

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	var mu sync.Mutex
	var statuses []int
	var bodyLens []int
	var pauseFirstPull atomic.Bool
	pullEntered := make(chan struct{}, 4)
	pullRelease := make(chan struct{})

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ha/sync/snapshot" {
			if pauseFirstPull.CompareAndSwap(true, false) {
				pullEntered <- struct{}{}
				<-pullRelease
			}
			rec := httptest.NewRecorder()
			primary.mux.ServeHTTP(rec, r)
			mu.Lock()
			statuses = append(statuses, rec.Code)
			bodyLens = append(bodyLens, rec.Body.Len())
			mu.Unlock()
			for k, vals := range rec.Header() {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		primary.mux.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	if err := testKVSet(primary.ha.db, "seed", "v1"); err != nil {
		t.Fatal(err)
	}

	// First pull: 200 OK, builds snapshot #1.
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	if got := primary.ha.snapshotBuilds.Load(); got != 1 {
		t.Fatalf("after first pull snapshotBuilds=%d, want 1", got)
	}

	// Advance clock by 90s (< haLagThresholdSec): standby still healthy, and
	// next unchanged pull returns 304 Not Modified without running VACUUM INTO,
	// refreshing standbySyncAt so lag returns to 0.
	standby.nowVal = standby.nowVal.Add(90 * time.Second)
	phBefore, _, err := primary.ha.queryConfirmedPeerHealth(ctx, WarmStandby{URL: standby.ts.URL, PeerToken: peerTok})
	if err != nil {
		t.Fatal(err)
	}
	if phBefore.SyncLagSec != 90 {
		t.Fatalf("expected 90s lag before 304 refresh, got %d", phBefore.SyncLagSec)
	}
	if phBefore.SyncLagSec > haLagThresholdSec {
		t.Fatalf("90s lag must stay within haLagThresholdSec=%d", haLagThresholdSec)
	}

	standby.ha.standbyTickOnce(ctx, proxy.URL)
	if got := primary.ha.snapshotBuilds.Load(); got != 1 {
		t.Fatalf("unchanged DB pull ran redundant VACUUM INTO: snapshotBuilds=%d, want 1", got)
	}
	mu.Lock()
	if len(statuses) != 2 || statuses[0] != http.StatusOK || statuses[1] != http.StatusNotModified || bodyLens[1] != 0 {
		t.Fatalf("unexpected pull statuses=%v bodyLens=%v", statuses, bodyLens)
	}
	mu.Unlock()

	phAfter304, _, err := primary.ha.queryConfirmedPeerHealth(ctx, WarmStandby{URL: standby.ts.URL, PeerToken: peerTok})
	if err != nil {
		t.Fatal(err)
	}
	if !phAfter304.Synced || phAfter304.SyncLagSec != 0 {
		t.Fatalf("304 did not refresh standby sync timestamp: synced=%v lag=%d", phAfter304.Synced, phAfter304.SyncLagSec)
	}

	// Write a new DB row -> next pull MUST return 200 OK and build snapshot #2.
	if err := testKVSet(primary.ha.db, "seed", "v2"); err != nil {
		t.Fatal(err)
	}
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	if got := primary.ha.snapshotBuilds.Load(); got != 2 {
		t.Fatalf("after DB write snapshotBuilds=%d, want 2", got)
	}
	mu.Lock()
	if len(statuses) != 3 || statuses[2] != http.StatusOK || bodyLens[2] == 0 {
		t.Fatalf("expected 200 OK after DB write, got statuses=%v bodyLens=%v", statuses, bodyLens)
	}
	mu.Unlock()

	// Next unchanged pull returns 304 again with no additional VACUUM INTO.
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	if got := primary.ha.snapshotBuilds.Load(); got != 2 {
		t.Fatalf("second unchanged pull ran redundant VACUUM INTO: snapshotBuilds=%d, want 2", got)
	}
	mu.Lock()
	if len(statuses) != 4 || statuses[3] != http.StatusNotModified {
		t.Fatalf("expected 304 on 4th pull, got statuses=%v", statuses)
	}
	mu.Unlock()

	// Single-flight guard: overlapping standbyTickOnce calls must NOT run concurrently.
	pauseFirstPull.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		standby.ha.standbyTickOnce(ctx, proxy.URL)
	}()
	<-pullEntered
	// While first tick is in-flight, a second call returns immediately without issuing an HTTP request.
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	close(pullRelease)
	<-done
	mu.Lock()
	gotTotalPulls := len(statuses)
	mu.Unlock()
	if gotTotalPulls != 5 {
		t.Fatalf("single-flight violated: expected 5 total pulls, got %d", gotTotalPulls)
	}
}

func TestHASnapshotGzipNegotiationCompatAndIntegrity(t *testing.T) {
	ctx := t.Context()
	const peerTok = "scale-gzip-tok"

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	// Insert repetitive data so SQLite snapshot compresses significantly.
	payload := strings.Repeat("compressible-snapshot-payload-", 4000)
	if err := testKVSet(primary.ha.db, "big_blob", payload); err != nil {
		t.Fatal(err)
	}

	// 1. Server GET /api/ha/sync/snapshot with Accept-Encoding: gzip returns gzipped stream.
	reqGz, err := http.NewRequestWithContext(ctx, http.MethodGet, primary.ts.URL+"/api/ha/sync/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqGz.Header.Set(haPeerTokenHeader, peerTok)
	reqGz.Header.Set(haRouterCapabilityHeader, haRouterCapability)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	respGz, err := http.DefaultClient.Do(reqGz)
	if err != nil {
		t.Fatal(err)
	}
	wireGz, err := io.ReadAll(respGz.Body)
	respGz.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if respGz.StatusCode != http.StatusOK || respGz.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected 200 gzip response, got %d encoding=%q", respGz.StatusCode, respGz.Header.Get("Content-Encoding"))
	}
	gzr, err := gzip.NewReader(bytes.NewReader(wireGz))
	if err != nil {
		t.Fatalf("invalid gzip response: %v", err)
	}
	rawFromGz, err := io.ReadAll(gzr)
	if err != nil {
		t.Fatalf("decompress gzip response: %v", err)
	}
	if err := gzr.Close(); err != nil {
		t.Fatalf("gzip trailer check: %v", err)
	}
	gotSum := sha256.Sum256(rawFromGz)
	wantSHA := respGz.Header.Get("X-Duomu-HA-SHA256")
	if !strings.EqualFold(hex.EncodeToString(gotSum[:]), wantSHA) {
		t.Fatalf("decompressed SHA mismatch: got %x want %s", gotSum, wantSHA)
	}
	if len(wireGz) >= len(rawFromGz) {
		t.Fatalf("expected gzip wire size (%d) < uncompressed size (%d)", len(wireGz), len(rawFromGz))
	}

	// 2. Server GET /api/ha/sync/snapshot with Accept-Encoding: identity returns uncompressed raw bytes.
	reqRaw, err := http.NewRequestWithContext(ctx, http.MethodGet, primary.ts.URL+"/api/ha/sync/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqRaw.Header.Set(haPeerTokenHeader, peerTok)
	reqRaw.Header.Set(haRouterCapabilityHeader, haRouterCapability)
	reqRaw.Header.Set("Accept-Encoding", "identity")
	respRaw, err := http.DefaultClient.Do(reqRaw)
	if err != nil {
		t.Fatal(err)
	}
	wireRaw, err := io.ReadAll(respRaw.Body)
	respRaw.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if respRaw.StatusCode != http.StatusOK || respRaw.Header.Get("Content-Encoding") != "" {
		t.Fatalf("expected uncompressed 200 response, got %d encoding=%q", respRaw.StatusCode, respRaw.Header.Get("Content-Encoding"))
	}
	rawSum := sha256.Sum256(wireRaw)
	if !strings.EqualFold(hex.EncodeToString(rawSum[:]), respRaw.Header.Get("X-Duomu-HA-SHA256")) {
		t.Fatalf("uncompressed SHA mismatch")
	}

	// 3. Client pullSnapshotToFile works with both gzipped AND uncompressed peer responses.
	tmpDir := t.TempDir()
	pulledGz, err := standby.ha.pullSnapshotToFile(ctx, primary.ts.URL, peerTok, "", 0, tmpDir)
	if err != nil {
		t.Fatalf("pullSnapshotToFile (gzip): %v", err)
	}
	defer os.Remove(pulledGz.FilePath)
	if !pulledGz.Compressed || pulledGz.SizeBytes != int64(len(rawFromGz)) {
		t.Fatalf("expected compressed pull matching uncompressed size: %+v", pulledGz)
	}

	// Uncompressed server fallback (ignores Accept-Encoding: gzip)
	uncompressedPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.Header.Del("Accept-Encoding")
		primary.mux.ServeHTTP(w, r2)
	}))
	defer uncompressedPeer.Close()
	pulledRaw, err := standby.ha.pullSnapshotToFile(ctx, uncompressedPeer.URL, peerTok, "", 0, tmpDir)
	if err != nil {
		t.Fatalf("pullSnapshotToFile (uncompressed fallback): %v", err)
	}
	defer os.Remove(pulledRaw.FilePath)
	if pulledRaw.Compressed || pulledRaw.SizeBytes != int64(len(wireRaw)) {
		t.Fatalf("expected uncompressed fallback pull: %+v", pulledRaw)
	}

	// 4. Corrupt gzip stream & checksum mismatch on pull are rejected with no temp leak.
	corruptPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set(haRouterCapabilityHeader, haRouterCapability)
		w.Header().Set("X-Duomu-HA-Epoch", "1")
		w.Header().Set("X-Duomu-HA-Seq", "99")
		w.Header().Set("X-Duomu-HA-SHA256", wantSHA)
		w.WriteHeader(http.StatusOK)
		// Write truncated gzip stream
		_, _ = w.Write(wireGz[:len(wireGz)/2])
	}))
	defer corruptPeer.Close()
	corruptDir := t.TempDir()
	if _, err := standby.ha.pullSnapshotToFile(ctx, corruptPeer.URL, peerTok, "", 0, corruptDir); err == nil {
		t.Fatal("expected corrupt gzip pull to fail")
	}
	if entries, _ := os.ReadDir(corruptDir); len(entries) != 0 {
		t.Fatalf("corrupt pull leaked temp files: %v", entries)
	}

	// Corrupted gzip push to new standby MUST be rejected.
	badPushReq, err := http.NewRequestWithContext(ctx, http.MethodPut, standby.ts.URL+"/api/ha/sync/push", bytes.NewReader(wireGz[:len(wireGz)/2]))
	if err != nil {
		t.Fatal(err)
	}
	badPushReq.Header.Set(haPeerTokenHeader, peerTok)
	badPushReq.Header.Set("Content-Encoding", "gzip")
	badPushReq.Header.Set("X-Duomu-HA-Epoch", respGz.Header.Get("X-Duomu-HA-Epoch"))
	badPushReq.Header.Set("X-Duomu-HA-Seq", respGz.Header.Get("X-Duomu-HA-Seq"))
	badPushReq.Header.Set("X-Duomu-HA-SHA256", wantSHA)
	badPushResp, err := http.DefaultClient.Do(badPushReq)
	if err != nil {
		t.Fatal(err)
	}
	badPushResp.Body.Close()
	if badPushResp.StatusCode == http.StatusOK {
		t.Fatal("expected corrupt gzip push to be rejected")
	}

	// Uncompressed direct push to new standby also succeeds.
	uncompReq, err := http.NewRequestWithContext(ctx, http.MethodPut, standby.ts.URL+"/api/ha/sync/push", bytes.NewReader(wireRaw))
	if err != nil {
		t.Fatal(err)
	}
	uncompReq.Header.Set(haPeerTokenHeader, peerTok)
	uncompReq.Header.Set("X-Duomu-HA-Epoch", respRaw.Header.Get("X-Duomu-HA-Epoch"))
	uncompReq.Header.Set("X-Duomu-HA-Seq", respRaw.Header.Get("X-Duomu-HA-Seq"))
	uncompReq.Header.Set("X-Duomu-HA-SHA256", hex.EncodeToString(rawSum[:]))
	uncompResp, err := http.DefaultClient.Do(uncompReq)
	if err != nil {
		t.Fatal(err)
	}
	uncompResp.Body.Close()
	if uncompResp.StatusCode != http.StatusOK {
		t.Fatalf("uncompressed push returned HTTP %d, want 200", uncompResp.StatusCode)
	}

	// 5. Push uses streaming gzip, accepts uncompressed push directly, and falls back
	// to uncompressed once when talking to a legacy standby without rebuilding snapshot.
	var pushEncodings []string
	var pushMu sync.Mutex
	standbyObs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ha/sync/push" {
			pushMu.Lock()
			pushEncodings = append(pushEncodings, r.Header.Get("Content-Encoding"))
			pushMu.Unlock()
		}
		standby.mux.ServeHTTP(w, r)
	}))
	defer standbyObs.Close()

	if _, _, _, _, err := primary.ha.pushSnapshotToStandby(ctx, WarmStandby{
		ID: "ws-gz", Name: "sb", URL: standbyObs.URL, PeerToken: peerTok,
	}, 1); err != nil {
		t.Fatalf("gzip pushSnapshotToStandby failed: %v", err)
	}
	pushMu.Lock()
	if len(pushEncodings) != 1 || pushEncodings[0] != "gzip" {
		t.Fatalf("expected gzip push encoding, got %v", pushEncodings)
	}
	pushMu.Unlock()

	// Legacy peer without gzip support rejects compressed push with 409 checksum mismatch
	// (without Accept-Encoding: gzip response header) -> client retries uncompressed once
	// using the same snapshot file (only 1 VACUUM INTO).
	var legacyAttempts []string
	var legacyMu sync.Mutex
	legacyStandby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		legacyMu.Lock()
		legacyAttempts = append(legacyAttempts, r.Header.Get("Content-Encoding"))
		legacyMu.Unlock()
		sum := sha256.Sum256(body)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), r.Header.Get("X-Duomu-HA-SHA256")) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "snapshot checksum mismatch"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size_bytes": len(body), "sync_lag_sec": 0})
	}))
	defer legacyStandby.Close()

	buildsBefore := primary.ha.snapshotBuilds.Load()
	if _, _, _, _, err := primary.ha.pushSnapshotToStandby(ctx, WarmStandby{
		ID: "ws-legacy", Name: "legacy", URL: legacyStandby.URL, PeerToken: peerTok,
	}, 1); err != nil {
		t.Fatalf("legacy uncompressed fallback push failed: %v", err)
	}
	if buildsAfter := primary.ha.snapshotBuilds.Load(); buildsAfter != buildsBefore+1 {
		t.Fatalf("legacy fallback ran extra VACUUM INTO: before=%d after=%d", buildsBefore, buildsAfter)
	}
	legacyMu.Lock()
	if len(legacyAttempts) != 2 || legacyAttempts[0] != "gzip" || legacyAttempts[1] != "" {
		t.Fatalf("expected [gzip, ''] fallback sequence, got %v", legacyAttempts)
	}
	legacyMu.Unlock()
}

func TestHAColdBackup2000RouterFilesFoldedACKAndLimit(t *testing.T) {
	ctx := t.Context()
	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: "cold-scale-tok"})

	if err := os.WriteFile(filepath.Join(primary.dir, "token"), []byte("p-master\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(primary.dir, "ha_token"), []byte("cold-scale-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testKVSet(primary.ha.db, "cold_scale_key", "ok-2000"); err != nil {
		t.Fatal(err)
	}

	// Populate 2,050 files across router/ subdirectories, 10 uploads, and 4 ext secrets.
	const routerCount = 2050
	for i := range routerCount {
		sub := fmt.Sprintf("bucket-%02d", i%20)
		dir := filepath.Join(primary.dir, "router", "memory", sub)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("note-%04d-long-descriptive-filename.md", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(fmt.Sprintf("content-%d\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const uploadCount = 10
	for i := range uploadCount {
		writeTimedUpload(t, primary.dir, "20261229", fmt.Sprintf("file-%02d.png", i), 32, time.Now())
	}
	const extCount = 4
	for i := range extCount {
		dir := filepath.Join(primary.dir, "ext", fmt.Sprintf("ext-%d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config-secrets.json"), []byte(`{"secret":"ok"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	node := &Server{home: t.TempDir()}
	var ackBytes []byte
	var snapshotPosts atomic.Int32
	nodeTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeHAColdSnapshotPath {
			snapshotPosts.Add(1)
			rec := httptest.NewRecorder()
			node.NodeRoutes().ServeHTTP(rec, r)
			ackBytes = append([]byte(nil), rec.Body.Bytes()...)
			for k, vals := range rec.Header() {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(ackBytes)
			return
		}
		node.NodeRoutes().ServeHTTP(w, r)
	}))
	defer nodeTS.Close()

	nodeClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		u, err := url.Parse(nodeTS.URL + req.URL.RequestURI())
		if err != nil {
			return nil, err
		}
		clone.URL = u
		clone.RequestURI = ""
		return http.DefaultTransport.RoundTrip(clone)
	})}

	primary.addWorkingMachine("cold-mac", "cold-mac", "darwin/arm64", true, nodeClient)
	primary.ha.mu.Lock()
	primary.ha.cfg.ColdMachineID = "cold-mac"
	primary.ha.cfg.ColdSchedule = "daily"
	primary.ha.mu.Unlock()

	st, err := primary.ha.TriggerColdSnapshot(ctx)
	if err != nil {
		t.Fatalf("TriggerColdSnapshot with 2050 router files failed: %v", err)
	}
	if snapshotPosts.Load() != 1 {
		t.Fatalf("expected 1 cold snapshot POST, got %d", snapshotPosts.Load())
	}
	if len(ackBytes) == 0 || len(ackBytes) > 2048 {
		t.Fatalf("expected compact cold ACK < 2 KiB, got %d bytes: %s", len(ackBytes), string(ackBytes))
	}
	if st.Cold.LastOKAt == nil || st.Cold.Overdue {
		t.Fatalf("Hub failed to record cold LastOKAt: %+v", st.Cold)
	}
	rec := st.Cold.History["cold-mac"]
	wantTotalFiles := routerCount + uploadCount + extCount + 3 // herd.db, token, ha_token
	if rec.FileCount != wantTotalFiles {
		t.Fatalf("ColdRecord.FileCount=%d, want %d", rec.FileCount, wantTotalFiles)
	}
	if len(rec.Files) != 6 {
		t.Fatalf("expected 6 folded summary entries (ext/, ha_token, herd.db, router/, token, uploads/), got %d: %v", len(rec.Files), rec.Files)
	}
	joined := strings.Join(rec.Files, "\n")
	for _, wantSub := range []string{
		fmt.Sprintf("router/ (%d files,", routerCount),
		fmt.Sprintf("uploads/ (%d files,", uploadCount),
		fmt.Sprintf("ext/ (%d files,", extCount),
		"herd.db",
		"token",
		"ha_token",
	} {
		if !strings.Contains(joined, wantSub) {
			t.Fatalf("cold file summary missing %q; got %v", wantSub, rec.Files)
		}
	}

	// Verify Run() scheduler condition will NOT re-trigger cold backup once LastOKAt is recorded.
	if rec.LastOKAt.IsZero() || isColdRecordOverdue(rec, "daily", primary.ha.now()) {
		t.Fatalf("cold backup would re-trigger unexpectedly: %+v", rec)
	}

	// Verify on-disk manifest still contains all 2,067 individual files and restores cleanly.
	backupDir := filepath.Join(node.home, haColdBackupDirName)
	restoreDir := t.TempDir()
	restoredManifest, err := RestoreColdBackupDir(backupDir, restoreDir)
	if err != nil {
		t.Fatalf("RestoreColdBackupDir: %v", err)
	}
	if len(restoredManifest.Files) != wantTotalFiles {
		t.Fatalf("restored manifest file count=%d, want %d", len(restoredManifest.Files), wantTotalFiles)
	}
	samplePath := filepath.Join(restoreDir, "router", "memory", "bucket-00", "note-2040-long-descriptive-filename.md")
	if b, err := os.ReadFile(samplePath); err != nil || string(b) != "content-2040\n" {
		t.Fatalf("restored sample router file mismatch: err=%v val=%q", err, string(b))
	}

	// Defense-in-depth: Hub also accepts a ~110 KiB legacy unfolded ACK (> old 32 KiB limit,
	// < new 256 KiB limit), records LastOKAt, and folds ColdRecord.Files on the Hub side.
	t.Run("legacy-110kib-ack-accepted-and-folded", func(t *testing.T) {
		legacyHub := newTestHAHub(t, "hub-legacy-ack", "p-master", HAOptions{PeerToken: "legacy-ack-tok"})
		unfolded := make([]string, 0, 2000)
		unfolded = append(unfolded, "herd.db", "token", "ha_token")
		for i := range 1990 {
			unfolded = append(unfolded, fmt.Sprintf("router/memory/nested/entry-%04d-long-filename.md", i))
		}
		ackJSON, err := json.Marshal(map[string]any{
			"ok":         true,
			"generation": "gen-legacy",
			"path":       "/tmp/gen-legacy/herd.db",
			"size_bytes": 12345,
			"files":      unfolded,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(ackJSON) <= 32<<10 || len(ackJSON) >= haColdAckLimit {
			t.Fatalf("expected legacy ACK between 32 KiB and 256 KiB, got %d bytes", len(ackJSON))
		}
		fakeClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if req.URL.Path == nodeColdUploadsPath {
				writeJSON(w, http.StatusOK, uploadInventory{})
			} else {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(ackJSON)
			}
			return w.Result(), nil
		})}
		legacyHub.addWorkingMachine("old-node", "old-node", "darwin/arm64", true, fakeClient)
		legacyHub.ha.mu.Lock()
		legacyHub.ha.cfg.ColdMachineID = "old-node"
		legacyHub.ha.mu.Unlock()

		st, err := legacyHub.ha.TriggerColdSnapshot(ctx)
		if err != nil {
			t.Fatalf("TriggerColdSnapshot rejected 110 KiB legacy ACK: %v", err)
		}
		if st.Cold.LastOKAt == nil {
			t.Fatal("LastOKAt not recorded for legacy 110 KiB ACK")
		}
		gotRec := st.Cold.History["old-node"]
		if gotRec.FileCount != len(unfolded) {
			t.Fatalf("legacy FileCount=%d, want %d", gotRec.FileCount, len(unfolded))
		}
		if len(gotRec.Files) != 4 {
			t.Fatalf("Hub did not fold legacy unfolded ACK files: got %d entries (%v)", len(gotRec.Files), gotRec.Files)
		}
	})

	// Oversized ACK (> 256 KiB) is bounded and rejected cleanly.
	t.Run("oversized-ack-rejected", func(t *testing.T) {
		overHub := newTestHAHub(t, "hub-over-ack", "p-master", HAOptions{PeerToken: "over-ack-tok"})
		huge := bytes.Repeat([]byte("a"), haColdAckLimit+1024)
		fakeClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if req.URL.Path == nodeColdUploadsPath {
				writeJSON(w, http.StatusOK, uploadInventory{})
			} else {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(huge)
			}
			return w.Result(), nil
		})}
		overHub.addWorkingMachine("huge-node", "huge-node", "linux/amd64", true, fakeClient)
		overHub.ha.mu.Lock()
		overHub.ha.cfg.ColdMachineID = "huge-node"
		overHub.ha.mu.Unlock()

		if _, err := overHub.ha.TriggerColdSnapshot(ctx); err == nil {
			t.Fatal("expected >256 KiB ACK to be rejected")
		}
	})
}

// haTestClock is the time hubs and the arbiter share. It moves only when the
// test says so: a stalled test machine must not use up a sub-second lease.
type haTestClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *haTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *haTestClock) advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

// requireWritableAcrossRenewals advances the clock in steps shorter than the
// lease. After each step the hub's own loop must renew from the new time, and
// business writes must be accepted before and after that renewal.
func requireWritableAcrossRenewals(t *testing.T, hub *testHAHub, clock *haTestClock, key string, steps int, step time.Duration) {
	t.Helper()
	write := func(i int, when string) {
		t.Helper()
		code, body := hub.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{
			"key": fmt.Sprintf("%s_%d_%s", key, i, when),
			"val": "ok",
		})
		if code != http.StatusOK {
			t.Fatalf("promoted standby lost its lease at step %d (%s renewal): HTTP %d %v", i, when, code, body)
		}
	}
	for i := range steps {
		now := clock.advance(step)
		write(i, "before")
		ttl := hub.ha.effectiveLeaseTTL(0)
		renewed := now.Add(ttl - leaseGuardMargin(ttl))
		waitFor(t, "lease renewal", func() bool {
			hub.ha.mu.RLock()
			defer hub.ha.mu.RUnlock()
			return !hub.ha.leaseExpiresAt.Before(renewed)
		})
		write(i, "after")
	}
}

func TestHAPromotedStandbyManualModeRenewsLeaseAcrossTTLsAndCancelsBlockedPull(t *testing.T) {
	t.Run("manual-mode-sustains-writes-across-two-ttls", func(t *testing.T) {
		const peerTok = "r1-p0-manual-lease"
		clock := &haTestClock{at: time.Now()}
		arbiter := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, clock.now, t.TempDir()))
		defer arbiter.Close()

		primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok, LeaseURL: arbiter.URL})
		primary.ha.nowFn = clock.now
		if err := primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatalf("primary acquire lease: %v", err)
		}

		standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
			Standby:      true,
			PrimaryURL:   primary.ts.URL,
			AdvertiseURL: "",
			PeerToken:    peerTok,
			LeaseURL:     arbiter.URL,
		})
		standby.ha.nowFn = clock.now
		standby.ha.opts.AdvertiseURL = standby.ts.URL
		standby.ha.leaseTTLOverride = 600 * time.Millisecond
		// Keep snapshot pull cadence at the full 30s (50x longer than the 600ms TTL!)
		// to prove promoted lease renewal is completely decoupled from snapshot pulls.
		standby.ha.standbySyncIntervalOverride = 30 * time.Second

		if _, err := primary.ha.AddWarmStandby(t.Context(), "standby-manual", standby.ts.URL, peerTok, true, false); err != nil {
			t.Fatalf("AddWarmStandby: %v", err)
		}
		// Manual cutover mode (grace_min = 0)
		if err := primary.ha.SetGraceMin(0); err != nil {
			t.Fatalf("SetGraceMin(0): %v", err)
		}

		runCtx, runCancel := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			standby.ha.Run(runCtx)
		}()
		defer func() {
			runCancel()
			<-runDone
		}()

		if _, err := primary.ha.TriggerFailover(t.Context(), "drill"); err != nil {
			t.Fatalf("drill failover: %v", err)
		}
		if standby.ha.Role() != "primary" {
			t.Fatalf("expected standby promoted to primary, got %s", standby.ha.Role())
		}

		// Span >2.5 full lease TTLs (600ms each = 1.5s) verifying continuous writability.
		requireWritableAcrossRenewals(t, standby, clock, "manual_write", 6, 280*time.Millisecond)
	})

	t.Run("promotion-cancels-blocked-pull-and-renews-lease", func(t *testing.T) {
		const peerTok = "r1-p0-blocked-pull"
		clock := &haTestClock{at: time.Now()}
		arbiter := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, clock.now, t.TempDir()))
		defer arbiter.Close()

		primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok, LeaseURL: arbiter.URL})
		primary.ha.nowFn = clock.now
		if err := primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatalf("primary acquire lease: %v", err)
		}

		pullStarted := make(chan struct{}, 4)
		pullCanceled := make(chan struct{}, 4)
		var blockPull atomic.Bool
		primaryProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/ha/sync/snapshot" && blockPull.Load() {
				select {
				case pullStarted <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				select {
				case pullCanceled <- struct{}{}:
				default:
				}
				return
			}
			primary.mux.ServeHTTP(w, r)
		}))
		defer primaryProxy.Close()

		standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
			Standby:    true,
			PrimaryURL: primaryProxy.URL,
			PeerToken:  peerTok,
			LeaseURL:   arbiter.URL,
		})
		standby.ha.nowFn = clock.now
		standby.ha.opts.AdvertiseURL = standby.ts.URL
		standby.ha.leaseTTLOverride = 600 * time.Millisecond
		standby.ha.standbySyncIntervalOverride = 30 * time.Second

		if _, err := primary.ha.AddWarmStandby(t.Context(), "standby-blocked", standby.ts.URL, peerTok, true, false); err != nil {
			t.Fatalf("AddWarmStandby: %v", err)
		}
		if err := primary.ha.SetGraceMin(0); err != nil {
			t.Fatalf("SetGraceMin(0): %v", err)
		}

		// Block the standby's pull stream before starting Run().
		blockPull.Store(true)
		runCtx, runCancel := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			standby.ha.Run(runCtx)
		}()
		defer func() {
			runCancel()
			<-runDone
		}()

		select {
		case <-pullStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("standby never entered blocked snapshot pull")
		}

		// Promote standby while its snapshot pull is blocked mid-flight.
		if _, err := primary.ha.TriggerFailover(t.Context(), "drill"); err != nil {
			t.Fatalf("drill during blocked pull failed: %v", err)
		}

		select {
		case <-pullCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("promotion did not cancel in-flight blocked snapshot pull")
		}

		// Must stay writable across >2 lease TTLs after promotion.
		requireWritableAcrossRenewals(t, standby, clock, "after_cancel", 5, 300*time.Millisecond)
	})
}

func TestHAStandbyHealthProbeDecoupledFromHungAndSlowStreams(t *testing.T) {
	t.Run("hung-body-with-failing-probe-auto-promotes-without-15m-wait", func(t *testing.T) {
		const peerTok = "r1-p1-hung-stream"
		var clockMu sync.Mutex
		sharedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return sharedNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			sharedNow = sharedNow.Add(d)
			clockMu.Unlock()
		}

		arbiter := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
		defer arbiter.Close()

		primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok, LeaseURL: arbiter.URL})
		primary.ha.nowFn = getNow
		if err := primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatalf("primary acquire lease: %v", err)
		}

		var hangSnap, failProbe atomic.Bool
		hungEntered := make(chan struct{}, 4)
		hungCanceled := make(chan struct{}, 4)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/ha/probe" && failProbe.Load() {
				http.Error(w, "primary dead", http.StatusServiceUnavailable)
				return
			}
			if r.URL.Path == "/api/ha/sync/snapshot" && hangSnap.Load() {
				// Simulate half-open connection: headers sent, body stalls indefinitely.
				w.Header().Set("Content-Type", "application/octet-stream")
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				select {
				case hungEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				select {
				case hungCanceled <- struct{}{}:
				default:
				}
				return
			}
			primary.mux.ServeHTTP(w, r)
		}))
		defer proxy.Close()

		standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
			Standby:    true,
			PrimaryURL: proxy.URL,
			PeerToken:  peerTok,
			LeaseURL:   arbiter.URL,
		})
		standby.ha.nowFn = getNow
		standby.ha.opts.AdvertiseURL = standby.ts.URL
		standby.ha.standbyHealthIntervalOverride = 40 * time.Millisecond
		standby.ha.standbySyncIntervalOverride = 30 * time.Second

		if _, err := primary.ha.AddWarmStandby(t.Context(), "standby-hung", standby.ts.URL, peerTok, true, false); err != nil {
			t.Fatalf("AddWarmStandby: %v", err)
		}
		if err := primary.ha.SetGraceMin(5); err != nil {
			t.Fatalf("SetGraceMin(5): %v", err)
		}

		// Hang future snapshot bodies and fail /api/ha/probe (half-open outage).
		hangSnap.Store(true)
		failProbe.Store(true)

		runCtx, runCancel := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			standby.ha.Run(runCtx)
		}()
		defer func() {
			runCancel()
			<-runDone
		}()

		select {
		case <-hungEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("standby pull never entered hung snapshot stream")
		}

		// Wait until health loop records primaryDownSince while pull is still hung.
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			standby.ha.mu.RLock()
			down := !standby.ha.primaryDownSince.IsZero()
			standby.ha.mu.RUnlock()
			if down {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		standby.ha.mu.RLock()
		downRecorded := !standby.ha.primaryDownSince.IsZero()
		standby.ha.mu.RUnlock()
		if !downRecorded {
			t.Fatal("health probe loop failed to record outage while snapshot stream was hung")
		}

		// Advance clock past grace_min=5 (and primary's 2.5m lease TTL).
		advance(6 * time.Minute)

		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && standby.ha.Role() != "primary" {
			time.Sleep(25 * time.Millisecond)
		}
		if standby.ha.Role() != "primary" {
			t.Fatalf("standby did not auto-promote while snapshot stream was hung: role=%s", standby.ha.Role())
		}
		select {
		case <-hungCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("auto-promotion did not cancel hung snapshot stream")
		}
	})

	t.Run("slow-stream-with-healthy-probe-never-false-promotes", func(t *testing.T) {
		const peerTok = "r1-p1-slow-healthy"
		var clockMu sync.Mutex
		sharedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return sharedNow
		}
		advance := func(d time.Duration) {
			clockMu.Lock()
			sharedNow = sharedNow.Add(d)
			clockMu.Unlock()
		}

		arbiter := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, getNow, t.TempDir()))
		defer arbiter.Close()

		primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok, LeaseURL: arbiter.URL})
		primary.ha.nowFn = getNow
		if err := primary.ha.ArbitrateLeaseOnce(t.Context()); err != nil {
			t.Fatalf("primary acquire lease: %v", err)
		}

		var holdSnap atomic.Bool
		var probeHits atomic.Int32
		snapEntered := make(chan struct{}, 4)
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/ha/probe" {
				probeHits.Add(1)
			}
			if r.URL.Path == "/api/ha/sync/snapshot" && holdSnap.Load() {
				select {
				case snapEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			primary.mux.ServeHTTP(w, r)
		}))
		defer proxy.Close()

		standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
			Standby:    true,
			PrimaryURL: proxy.URL,
			PeerToken:  peerTok,
			LeaseURL:   arbiter.URL,
		})
		standby.ha.nowFn = getNow
		standby.ha.opts.AdvertiseURL = standby.ts.URL
		standby.ha.standbyHealthIntervalOverride = 40 * time.Millisecond
		standby.ha.standbySyncIntervalOverride = 30 * time.Second

		if _, err := primary.ha.AddWarmStandby(t.Context(), "standby-healthy", standby.ts.URL, peerTok, true, false); err != nil {
			t.Fatalf("AddWarmStandby: %v", err)
		}
		if err := primary.ha.SetGraceMin(5); err != nil {
			t.Fatalf("SetGraceMin(5): %v", err)
		}

		holdSnap.Store(true)
		runCtx, runCancel := context.WithCancel(t.Context())
		runDone := make(chan struct{})
		go func() {
			defer close(runDone)
			standby.ha.Run(runCtx)
		}()
		defer func() {
			runCancel()
			<-runDone
		}()

		select {
		case <-snapEntered:
		case <-time.After(3 * time.Second):
			t.Fatal("standby never entered slow snapshot pull")
		}

		// Even past grace_min, healthy probes keep primaryDownSince cleared and prevent false promotion.
		advance(10 * time.Minute)
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && probeHits.Load() < 3 {
			time.Sleep(25 * time.Millisecond)
		}
		if probeHits.Load() < 3 {
			t.Fatalf("expected >=3 independent health probes during slow pull, got %d", probeHits.Load())
		}
		standby.ha.mu.RLock()
		down := standby.ha.primaryDownSince
		role := standby.ha.role
		standby.ha.mu.RUnlock()
		if !down.IsZero() || role != "standby" {
			t.Fatalf("slow transfer with healthy primary falsely triggered outage/promotion: down=%v role=%s", down, role)
		}
	})
}

func TestHA304DetectsTruncatedSwappedSymlinkedAndRestartedSnapshot(t *testing.T) {
	ctx := t.Context()
	const peerTok = "r1-p1-304-verify"

	// Helper to build a DIFFERENT valid SQLite DB with the exact same byte size
	// as origBytes by adjusting a KV value length (both 1-2 page SQLite files).
	buildSameSizeDifferentDB := func(t *testing.T, targetSize int, key, val string) []byte {
		t.Helper()
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "other.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := testKVSet(db, key, val); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(dir, "vac.db")
		if _, err := db.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", strings.ReplaceAll(outPath, "'", "''"))); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) != targetSize {
			t.Fatalf("expected same SQLite page size %d, got %d", targetSize, len(b))
		}
		return b
	}

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{PeerToken: peerTok})
	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
	})

	if err := testKVSet(primary.ha.db, "truth", "real_v1"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var reqStatuses []int
	var sawIfNoneMatch []bool
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ha/sync/snapshot" {
			rec := httptest.NewRecorder()
			primary.mux.ServeHTTP(rec, r)
			mu.Lock()
			reqStatuses = append(reqStatuses, rec.Code)
			sawIfNoneMatch = append(sawIfNoneMatch, r.Header.Get("If-None-Match") != "")
			mu.Unlock()
			for k, vals := range rec.Header() {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		primary.mux.ServeHTTP(w, r)
	}))
	defer proxy.Close()

	// Initial valid pull.
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	standby.ha.mu.RLock()
	snapPath := standby.ha.standbySnapPath
	snapSHA := standby.ha.standbySnapSHA
	standby.ha.mu.RUnlock()
	origBytes, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	origStat, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Truncated file: must NOT send If-None-Match (no 304) and must repair via 200 OK.
	if err := os.Truncate(snapPath, 16); err != nil {
		t.Fatal(err)
	}
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	mu.Lock()
	idx := len(reqStatuses) - 1
	if sawIfNoneMatch[idx] || reqStatuses[idx] != http.StatusOK {
		t.Fatalf("truncated snapshot reused 304: ifNoneMatch=%v status=%d", sawIfNoneMatch[idx], reqStatuses[idx])
	}
	mu.Unlock()
	if repaired, err := os.ReadFile(snapPath); err != nil || len(repaired) != len(origBytes) {
		t.Fatalf("truncated snapshot was not repaired: err=%v len=%d want=%d", err, len(repaired), len(origBytes))
	}

	// 2. Same-size replacement with a DIFFERENT valid SQLite DB (even with preserved mtime!):
	//    - PromoteLocalWithExpect MUST reject it (errHASnapMismatch)!
	//    - Next standbyTickOnce MUST detect mismatch, skip 304, and repair via 200 OK!
	evilDB := buildSameSizeDifferentDB(t, len(origBytes), "truth", "evil_v1")
	if err := os.WriteFile(snapPath, evilDB, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(snapPath, origStat.ModTime(), origStat.ModTime())
	if _, err := standby.ha.PromoteLocal(2, "drill", "hub-standby", standby.ts.URL); !errors.Is(err, errHASnapMismatch) {
		t.Fatalf("expected PromoteLocal to reject tampered same-size SQLite snapshot with errHASnapMismatch, got %v", err)
	}
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	mu.Lock()
	idx = len(reqStatuses) - 1
	if sawIfNoneMatch[idx] || reqStatuses[idx] != http.StatusOK {
		t.Fatalf("same-size swapped DB reused 304: ifNoneMatch=%v status=%d", sawIfNoneMatch[idx], reqStatuses[idx])
	}
	mu.Unlock()
	// Each full pull seals a new generation inside the DB. Check the source's
	// newly issued digest and the actual restored value, not the previous seal.
	repaired, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	primary.ha.mu.RLock()
	issued := primary.ha.lastSnapSHA
	primary.ha.mu.RUnlock()
	if issued == snapSHA || uploadDigest(repaired) != issued || standby.ha.standbySnapSHA != issued {
		t.Fatalf("repair did not install the new primary generation")
	}
	db, err := sql.Open("sqlite", snapPath)
	if err != nil {
		t.Fatal(err)
	}
	truth := testKVGet(db, "truth")
	if err := db.Close(); err != nil || truth != "real_v1" {
		t.Fatalf("repaired snapshot truth=%q err=%v", truth, err)
	}

	// 3. Symlink swap: PromoteLocal rejects, and standbyTickOnce refuses 304 & does not trust symlink.
	outside := filepath.Join(t.TempDir(), "outside.db")
	if err := os.WriteFile(outside, origBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(snapPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, snapPath); err != nil {
		t.Fatal(err)
	}
	if _, err := standby.ha.PromoteLocal(2, "drill", "hub-standby", standby.ts.URL); !errors.Is(err, errHASnapMismatch) {
		t.Fatalf("expected PromoteLocal to reject symlinked snapshot, got %v", err)
	}
	standby.ha.standbyTickOnce(ctx, proxy.URL)
	mu.Lock()
	idx = len(reqStatuses) - 1
	if sawIfNoneMatch[idx] {
		t.Fatalf("symlinked snapshot must not send If-None-Match")
	}
	mu.Unlock()
	// Remove symlink and restore clean file for restart test.
	_ = os.Remove(snapPath)
	standby.ha.standbyTickOnce(ctx, proxy.URL)

	// 4. Standby restart with on-disk file swapped to another valid same-size SQLite DB:
	//    Restarted haManager MUST re-hash disk file, detect tamper, refuse 304, and repair via 200 OK.
	if err := os.WriteFile(snapPath, evilDB, 0o600); err != nil {
		t.Fatal(err)
	}
	standby.ha.mu.RLock()
	sbDB := standby.ha.db
	standby.ha.mu.RUnlock()
	restarted := newHAManager(standby.srv, sbDB, standby.dir, HAOptions{
		Standby:    true,
		PrimaryURL: proxy.URL,
		PeerToken:  peerTok,
	})
	standby.srv.ha = restarted
	restarted.nowFn = func() time.Time { return standby.nowVal }
	restarted.standbyTickOnce(ctx, proxy.URL)
	mu.Lock()
	idx = len(reqStatuses) - 1
	if sawIfNoneMatch[idx] || reqStatuses[idx] != http.StatusOK {
		t.Fatalf("restarted standby with tampered snapshot reused 304: ifNoneMatch=%v status=%d", sawIfNoneMatch[idx], reqStatuses[idx])
	}
	mu.Unlock()
	if _, err := restarted.PromoteLocal(2, "drill", "hub-standby", standby.ts.URL); err != nil {
		t.Fatalf("restarted standby promote after repair failed: %v", err)
	}
	restarted.mu.RLock()
	gotTruth := testKVGet(restarted.db, "truth")
	restarted.mu.RUnlock()
	if gotTruth != "real_v1" {
		t.Fatalf("promoted restarted standby read %q, want real_v1", gotTruth)
	}
}

func TestHAColdBackupLegacyACKUploadCountsAndEmptyFallback(t *testing.T) {
	ctx := t.Context()

	t.Run("legacy-folded-uploads-marker-uses-real-upload-count", func(t *testing.T) {
		hub := newTestHAHub(t, "hub-legacy-up", "p-master", HAOptions{PeerToken: "legacy-up-tok"})
		if err := os.WriteFile(filepath.Join(hub.dir, "token"), []byte("p-master\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(hub.dir, "ha_token"), []byte("legacy-up-tok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		const uploadCount = 12
		for i := range uploadCount {
			writeTimedUpload(t, hub.dir, "20261229", fmt.Sprintf("img-%02d.png", i), 24, time.Now())
		}
		const routerCount = 5
		routerDir := filepath.Join(hub.dir, "router", "memory")
		if err := os.MkdirAll(routerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		legacyFiles := []string{"ha_token", "herd.db", "token", "uploads/"}
		for i := range routerCount {
			name := fmt.Sprintf("m-%02d.md", i)
			if err := os.WriteFile(filepath.Join(routerDir, name), []byte("note\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			legacyFiles = append(legacyFiles, "router/memory/"+name)
		}

		fakeClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch {
			case req.URL.Path == nodeColdUploadsPath && req.Method == http.MethodGet:
				writeJSON(w, http.StatusOK, uploadInventory{})
			case req.URL.Path == nodeColdUploadsPath && req.Method == http.MethodPut:
				w.WriteHeader(http.StatusNoContent)
			default:
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":         true,
					"generation": "gen-old",
					"path":       "/tmp/gen-old/herd.db",
					"size_bytes": 4096,
					"files":      legacyFiles,
				})
			}
			return w.Result(), nil
		})}
		hub.addWorkingMachine("old-node", "old-node", "darwin/arm64", true, fakeClient)
		hub.ha.mu.Lock()
		hub.ha.cfg.ColdMachineID = "old-node"
		hub.ha.mu.Unlock()

		st, err := hub.ha.TriggerColdSnapshot(ctx)
		if err != nil {
			t.Fatalf("TriggerColdSnapshot legacy uploads/: %v", err)
		}
		rec := st.Cold.History["old-node"]
		wantCount := 3 + routerCount + uploadCount // herd.db, token, ha_token + router + 12 uploads = 20
		if rec.FileCount != wantCount {
			t.Fatalf("legacy uploads/ counted wrongly: FileCount=%d, want %d (files=%v)", rec.FileCount, wantCount, rec.Files)
		}
		joined := strings.Join(rec.Files, "\n")
		if !strings.Contains(joined, fmt.Sprintf("uploads/ (%d files)", uploadCount)) || !strings.Contains(joined, fmt.Sprintf("router/ (%d files)", routerCount)) {
			t.Fatalf("expected accurate folded counts in summary, got %v", rec.Files)
		}
	})

	t.Run("empty-ack-files-excludes-uploads-json-and-counts-real-uploads", func(t *testing.T) {
		hub := newTestHAHub(t, "hub-empty-ack", "p-master", HAOptions{PeerToken: "empty-ack-tok"})
		for i := range 4 {
			writeTimedUpload(t, hub.dir, "20261229", fmt.Sprintf("u-%02d.png", i), 16, time.Now())
		}
		fakeClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			switch {
			case req.URL.Path == nodeColdUploadsPath && req.Method == http.MethodGet:
				writeJSON(w, http.StatusOK, uploadInventory{})
			case req.URL.Path == nodeColdUploadsPath && req.Method == http.MethodPut:
				w.WriteHeader(http.StatusNoContent)
			default:
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":         true,
					"generation": "gen-min",
					"path":       "/tmp/gen-min/herd.db",
					"size_bytes": 2048,
				})
			}
			return w.Result(), nil
		})}
		hub.addWorkingMachine("min-node", "min-node", "linux/amd64", true, fakeClient)
		hub.ha.mu.Lock()
		hub.ha.cfg.ColdMachineID = "min-node"
		hub.ha.mu.Unlock()

		st, err := hub.ha.TriggerColdSnapshot(ctx)
		if err != nil {
			t.Fatalf("TriggerColdSnapshot empty files fallback: %v", err)
		}
		rec := st.Cold.History["min-node"]
		// herd.db + ha_token (created by newHAManager) + 4 uploads = 6; must NOT include uploads.json.
		joined := strings.Join(rec.Files, "\n")
		if strings.Contains(joined, coldUploadIndex) {
			t.Fatalf("empty ACK fallback leaked transport index %q into ColdRecord.Files: %v", coldUploadIndex, rec.Files)
		}
		if !strings.Contains(joined, "uploads/ (4 files)") {
			t.Fatalf("empty ACK fallback missing real uploads count: %v", rec.Files)
		}
		if rec.FileCount < 5 {
			t.Fatalf("expected FileCount to include all 4 real uploads + herd.db, got %d (%v)", rec.FileCount, rec.Files)
		}
	})

	t.Run("unresolved-directory-marker-omits-unknown-file-count", func(t *testing.T) {
		count, summary := resolveColdAckSummary([]string{"herd.db"}, 0, []string{"herd.db", "uploads/"})
		if count != 0 {
			t.Fatalf("expected unknown count 0 when uploads/ cannot be resolved from packed files, got %d (summary=%v)", count, summary)
		}
	})
}

func TestHAFailbackDemotionBlocksRePromoteAcrossHealthTicksAndFullGrace(t *testing.T) {
	ctx := t.Context()
	peerTok := "r2-failback-repromote-tok"

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	arbDir := t.TempDir()
	arbTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, nowFn, arbDir))
	t.Cleanup(arbTS.Close)

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  arbTS.URL,
	})
	primary.ha.nowFn = nowFn

	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbTS.URL,
	})
	standby.ha.nowFn = nowFn
	standby.ha.opts.AdvertiseURL = standby.ts.URL

	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("primary boot arbitration: %v", err)
	}
	if _, err := primary.ha.AddWarmStandby(ctx, "hub-standby", standby.ts.URL, peerTok, true, false); err != nil {
		t.Fatalf("AddWarmStandby: %v", err)
	}
	if err := primary.ha.SetGraceMin(5); err != nil {
		t.Fatalf("SetGraceMin(5): %v", err)
	}
	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("primary renew after SetGraceMin(5): %v", err)
	}
	standby.ha.standbyTickOnce(ctx, primary.ts.URL)

	// 1. Primary lease expires and self-fences.
	advance(3 * time.Minute)
	primary.ha.fenceIfLeaseExpired()
	if primary.ha.Role() != "fenced" {
		t.Fatalf("expected primary fenced after lease expiry, got %s", primary.ha.Role())
	}

	// 2. Standby probes fenced primary across >5m grace and auto-promotes to epoch 2.
	standby.ha.standbyHealthTickOnce(ctx, primary.ts.URL)
	advance(6 * time.Minute)
	standby.ha.standbyHealthTickOnce(ctx, primary.ts.URL)
	if standby.ha.Role() != "primary" {
		t.Fatalf("expected standby auto-promoted to primary, got %s", standby.ha.Role())
	}
	standby.ha.mu.RLock()
	downAfterPromote := standby.ha.primaryDownSince
	promotedEpoch := standby.ha.cfg.Lease.Epoch
	standby.ha.mu.RUnlock()
	if !downAfterPromote.IsZero() {
		t.Fatalf("expected primaryDownSince reset on promote, got %v", downAfterPromote)
	}
	if promotedEpoch < 2 {
		t.Fatalf("expected promoted epoch >= 2, got %d", promotedEpoch)
	}

	// Write confirmed data during standby's primary term.
	standby.ha.mu.RLock()
	err := testKVSet(standby.ha.db, "confirmed_key", "confirmed")
	gotBefore := testKVGet(standby.ha.db, "confirmed_key")
	standby.ha.mu.RUnlock()
	if err != nil || gotBefore != "confirmed" {
		t.Fatalf("write confirmed data on promoted standby failed: err=%v got=%q", err, gotBefore)
	}

	// 3. Failback step 1: demote standby while primary is still fenced (reverse sync in progress).
	demoteEpoch := promotedEpoch + 1
	if _, err := standby.ha.DemoteLocal(demoteEpoch, "failback", primary.ha.primaryName()); err != nil {
		t.Fatalf("DemoteLocal: %v", err)
	}
	if standby.ha.Role() != "standby" {
		t.Fatalf("expected standby role after DemoteLocal, got %s", standby.ha.Role())
	}
	standby.ha.mu.RLock()
	downAfterDemote := standby.ha.primaryDownSince
	snapSHAAfterDemote := standby.ha.standbySnapSHA
	snapEpochAfterDemote := standby.ha.standbySnapEpoch
	standby.ha.mu.RUnlock()
	if !downAfterDemote.IsZero() {
		t.Fatalf("expected primaryDownSince reset on demote, got %v", downAfterDemote)
	}
	if snapSHAAfterDemote != "" || snapEpochAfterDemote != 0 {
		t.Fatalf("expected pre-demotion snapshot invalidated, got sha=%q epoch=%d", snapSHAAfterDemote, snapEpochAfterDemote)
	}

	// 4. Advance 5s (one health probe interval) while primary is still fenced: MUST NOT re-promote!
	advance(5 * time.Second)
	standby.ha.standbyHealthTickOnce(ctx, primary.ts.URL)
	if standby.ha.Role() != "standby" {
		t.Fatalf("demoted standby re-promoted after 5s health probe: role=%s", standby.ha.Role())
	}
	standby.ha.mu.RLock()
	gotAfter5s := testKVGet(standby.ha.db, "confirmed_key")
	standby.ha.mu.RUnlock()
	if gotAfter5s != "confirmed" {
		t.Fatalf("demoted standby lost confirmed write after 5s probe: got %q", gotAfter5s)
	}

	// 5. Advance past the entire 5m grace period while reverse transfer is still running: MUST still NOT re-promote!
	for range 4 {
		advance(2 * time.Minute)
		standby.ha.standbyHealthTickOnce(ctx, primary.ts.URL)
		if standby.ha.Role() != "standby" {
			t.Fatalf("demoted standby re-promoted across full grace period before receiving new-epoch snapshot: role=%s", standby.ha.Role())
		}
	}
	// Direct PromoteLocalWithExpect at entry point (holding syncCommitMu) MUST also reject stale/missing post-demote snapshot.
	if _, err := standby.ha.PromoteLocalWithExpect(demoteEpoch+1, "auto-promote", standby.ha.primaryName(), standby.ts.URL, "", 0); !errors.Is(err, errHANoVerifiedSnap) {
		t.Fatalf("expected direct auto-promote after demote to fail with errHANoVerifiedSnap, got %v", err)
	}
	standby.ha.mu.RLock()
	gotAfterGrace := testKVGet(standby.ha.db, "confirmed_key")
	standby.ha.mu.RUnlock()
	if gotAfterGrace != "confirmed" {
		t.Fatalf("demoted standby lost confirmed write across full grace window: got %q", gotAfterGrace)
	}

	// 6. Complete failback on primary: confirmed write survives and standby can sync the new epoch cleanly.
	if _, err := primary.ha.TriggerFailover(ctx, "failback"); err != nil {
		t.Fatalf("TriggerFailover(failback): %v", err)
	}
	if primary.ha.Role() != "primary" {
		t.Fatalf("expected primary restored to primary after failback, got %s", primary.ha.Role())
	}
	primary.ha.mu.RLock()
	gotPrimary := testKVGet(primary.ha.db, "confirmed_key")
	primaryEpoch := primary.ha.cfg.Lease.Epoch
	primary.ha.mu.RUnlock()
	if gotPrimary != "confirmed" {
		t.Fatalf("primary missing standby-term confirmed write after failback: got %q", gotPrimary)
	}
	standby.ha.standbyTickOnce(ctx, primary.ts.URL)
	standby.ha.mu.RLock()
	newSnapEpoch := standby.ha.standbySnapEpoch
	newSnapSHA := standby.ha.standbySnapSHA
	standby.ha.mu.RUnlock()
	if newSnapSHA == "" || newSnapEpoch < primaryEpoch {
		t.Fatalf("expected standby to sync new primary epoch %d, got epoch=%d sha=%q", primaryEpoch, newSnapEpoch, newSnapSHA)
	}
}

func TestHAPrimaryLeaseRenewSerializedAndCannotExtendPastArbiterAfterGraceShrink(t *testing.T) {
	ctx := t.Context()
	peerTok := "r2-renew-race-tok"

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	arbDir := t.TempDir()
	arbHandler := NewHALeaseArbiterHandler(peerTok, nowFn, arbDir)
	arbTS := httptest.NewServer(arbHandler)
	t.Cleanup(arbTS.Close)

	var (
		proxyMu          sync.Mutex
		holdFirstRenew   bool
		firstHeld        bool
		blockAll         bool
		inFlightRenews   int
		maxInFlightRenew int
		renewCount       int
	)
	firstRenewProcessed := make(chan struct{}, 1)
	releaseFirstRenew := make(chan struct{})

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		blocked := blockAll
		isRenew := r.URL.Path == "/renew"
		shouldHold := false
		if isRenew {
			renewCount++
			inFlightRenews++
			if inFlightRenews > maxInFlightRenew {
				maxInFlightRenew = inFlightRenews
			}
			if holdFirstRenew && !firstHeld {
				firstHeld = true
				shouldHold = true
			}
		}
		proxyMu.Unlock()
		if isRenew {
			defer func() {
				proxyMu.Lock()
				inFlightRenews--
				proxyMu.Unlock()
			}()
		}
		if blocked {
			http.Error(w, "network partitioned", http.StatusServiceUnavailable)
			return
		}
		bodyBytes, _ := io.ReadAll(r.Body)
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, arbTS.URL+r.URL.RequestURI(), bytes.NewReader(bodyBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		respBytes, _ := io.ReadAll(resp.Body)

		if shouldHold {
			select {
			case firstRenewProcessed <- struct{}{}:
			default:
			}
			<-releaseFirstRenew
		}
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBytes)
	}))
	t.Cleanup(proxy.Close)

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  proxy.URL,
	})
	primary.ha.nowFn = nowFn

	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("initial boot arbitration: %v", err)
	}
	if err := primary.ha.SetGraceMin(15); err != nil {
		t.Fatalf("SetGraceMin(15): %v", err)
	}

	// Arm proxy to hold the first 15m (450s TTL) renew reply AFTER arbiter processes it.
	proxyMu.Lock()
	holdFirstRenew = true
	proxyMu.Unlock()

	errCh1 := make(chan error, 1)
	go func() {
		errCh1 <- primary.ha.ArbitrateLeaseOnce(ctx)
	}()
	select {
	case <-firstRenewProcessed:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first renew to reach arbiter")
	}

	// Shrink grace_min from 15 -> 5 (TTL 450s -> 150s) while first renew reply is still delayed.
	if err := primary.ha.SetGraceMin(5); err != nil {
		t.Fatalf("SetGraceMin(5): %v", err)
	}

	// Concurrently invoke a second ArbitrateLeaseOnce; serialization must prevent overlapping /renew calls.
	errCh2 := make(chan error, 1)
	go func() {
		errCh2 <- primary.ha.ArbitrateLeaseOnce(ctx)
	}()
	time.Sleep(80 * time.Millisecond)
	proxyMu.Lock()
	gotMaxInFlight := maxInFlightRenew
	proxyMu.Unlock()
	if gotMaxInFlight != 1 {
		t.Fatalf("concurrent ArbitrateLeaseOnce overlapped at arbiter: maxInFlightRenew=%d, want 1", gotMaxInFlight)
	}

	// Release first delayed reply and wait for both calls to finish cleanly in serial order.
	close(releaseFirstRenew)
	if err := <-errCh1; err != nil {
		t.Fatalf("first ArbitrateLeaseOnce failed: %v", err)
	}
	if err := <-errCh2; err != nil {
		t.Fatalf("second ArbitrateLeaseOnce failed: %v", err)
	}

	// Query real arbiter status directly and assert local write deadline is strictly earlier than arbiter expiry.
	statusReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, arbTS.URL+"/status", nil)
	statusReq.Header.Set(haPeerTokenHeader, peerTok)
	statusResp, err := http.DefaultClient.Do(statusReq)
	if err != nil {
		t.Fatalf("arbiter /status: %v", err)
	}
	var arbGrant HALeaseGrant
	_ = json.NewDecoder(statusResp.Body).Decode(&arbGrant)
	statusResp.Body.Close()

	primary.ha.mu.RLock()
	localDeadline := primary.ha.leaseExpiresAt
	primary.ha.mu.RUnlock()
	if !localDeadline.Before(arbGrant.ExpiresAt) {
		t.Fatalf("local write deadline %v >= arbiter expiry %v", localDeadline, arbGrant.ExpiresAt)
	}
	if localDeadline.Sub(nowFn()) > 150*time.Second {
		t.Fatalf("local write deadline %s exceeded shortened 150s TTL", localDeadline.Sub(nowFn()))
	}

	// Simulate network partition (no further renewals possible) and advance clock 301s.
	proxyMu.Lock()
	blockAll = true
	proxyMu.Unlock()
	advance(301 * time.Second)

	statusReq2, _ := http.NewRequestWithContext(ctx, http.MethodGet, arbTS.URL+"/status", nil)
	statusReq2.Header.Set(haPeerTokenHeader, peerTok)
	statusResp2, err := http.DefaultClient.Do(statusReq2)
	if err != nil {
		t.Fatalf("arbiter /status after advance: %v", err)
	}
	var arbGrant2 HALeaseGrant
	_ = json.NewDecoder(statusResp2.Body).Decode(&arbGrant2)
	statusResp2.Body.Close()

	if !arbGrant2.Expired {
		t.Fatalf("expected arbiter lease expired after +301s, got %+v", arbGrant2)
	}
	if primary.ha.AcceptsBusinessWrites() {
		t.Fatalf("SPLIT-BRAIN: arbiter expired but primary still accepts business writes (localDeadline=%v now=%v)", localDeadline, nowFn())
	}
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "split_brain", "val": "forbidden"}); code == http.StatusOK {
		t.Fatalf("SPLIT-BRAIN: business write HTTP handler succeeded after arbiter expiry")
	}
}

func TestHAShrinkTTLLostRenewReplyPreventsSplitBrainDoubleWrite(t *testing.T) {
	ctx := t.Context()
	peerTok := "r3-lost-short-renew-tok"

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	arbDir := t.TempDir()
	arbTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, nowFn, arbDir))
	t.Cleanup(arbTS.Close)

	var (
		proxyMu         sync.Mutex
		dropNextRenewOK bool
		blockPrimary    bool
	)
	primaryArbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		blocked := blockPrimary
		dropReply := dropNextRenewOK && r.URL.Path == "/renew"
		if dropReply {
			dropNextRenewOK = false
		}
		proxyMu.Unlock()
		if blocked {
			http.Error(w, "partitioned", http.StatusServiceUnavailable)
			return
		}
		bodyBytes, _ := io.ReadAll(r.Body)
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, arbTS.URL+r.URL.RequestURI(), bytes.NewReader(bodyBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		respBytes, _ := io.ReadAll(resp.Body)
		if dropReply {
			// Arbiter already persisted the shorter 150s TTL, but the reply is lost (502).
			http.Error(w, "simulated lost renew reply", http.StatusBadGateway)
			return
		}
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBytes)
	}))
	t.Cleanup(primaryArbProxy.Close)

	var primaryProbeBlocked atomic.Bool
	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  primaryArbProxy.URL,
	})
	primary.ha.nowFn = nowFn

	primaryPeerProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if primaryProbeBlocked.Load() {
			http.Error(w, "primary unreachable", http.StatusServiceUnavailable)
			return
		}
		bodyBytes, _ := io.ReadAll(r.Body)
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, primary.ts.URL+r.URL.RequestURI(), bytes.NewReader(bodyBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(primaryPeerProxy.Close)

	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primaryPeerProxy.URL,
		PeerToken:  peerTok,
		LeaseURL:   arbTS.URL,
	})
	standby.ha.nowFn = nowFn
	standby.ha.opts.AdvertiseURL = standby.ts.URL

	// 1. Primary boots with 15m grace (450s TTL) and renews to establish a 448s local deadline.
	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("boot arbitration: %v", err)
	}
	if _, err := primary.ha.AddWarmStandby(ctx, "hub-standby", standby.ts.URL, peerTok, true, false); err != nil {
		t.Fatalf("AddWarmStandby: %v", err)
	}
	if err := primary.ha.SetGraceMin(15); err != nil {
		t.Fatalf("SetGraceMin(15): %v", err)
	}
	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("15m renew: %v", err)
	}

	// 2. Shrink to 5m grace (150s TTL), propagate to standby, and drop the 150s renew reply AFTER arbiter applies it.
	if err := primary.ha.SetGraceMin(5); err != nil {
		t.Fatalf("SetGraceMin(5): %v", err)
	}
	standby.ha.standbyTickOnce(ctx, primaryPeerProxy.URL)

	proxyMu.Lock()
	dropNextRenewOK = true
	proxyMu.Unlock()
	if err := primary.ha.ArbitrateLeaseOnce(ctx); err == nil {
		t.Fatal("expected simulated 502 error on dropped short-TTL renew reply")
	}

	// Verify local deadline was conservatively tightened BEFORE sending so it is strictly < arbiter expiry.
	statusReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, arbTS.URL+"/status", nil)
	statusReq.Header.Set(haPeerTokenHeader, peerTok)
	statusResp, err := http.DefaultClient.Do(statusReq)
	if err != nil {
		t.Fatalf("arbiter /status: %v", err)
	}
	var arbGrant HALeaseGrant
	_ = json.NewDecoder(statusResp.Body).Decode(&arbGrant)
	statusResp.Body.Close()

	primary.ha.mu.RLock()
	localExp := primary.ha.leaseExpiresAt
	primary.ha.mu.RUnlock()
	if !localExp.Before(arbGrant.ExpiresAt) {
		t.Fatalf("local deadline %v not strictly before arbiter expiry %v after lost short-TTL renew reply", localExp, arbGrant.ExpiresAt)
	}

	// 3. Partition primary completely, advance 301s, let standby auto-promote, and verify NO split-brain double write.
	proxyMu.Lock()
	blockPrimary = true
	proxyMu.Unlock()
	primaryProbeBlocked.Store(true)

	standby.ha.standbyHealthTickOnce(ctx, primaryPeerProxy.URL)
	advance(301 * time.Second)
	standby.ha.standbyHealthTickOnce(ctx, primaryPeerProxy.URL)
	if standby.ha.Role() != "primary" {
		t.Fatalf("expected standby auto-promoted after +301s, got %s", standby.ha.Role())
	}

	if primary.ha.AcceptsBusinessWrites() {
		t.Fatalf("SPLIT-BRAIN: primary still accepts business writes after +301s (localExp=%v now=%v)", localExp, nowFn())
	}
	if code, _ := primary.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "conflict_key", "val": "primary"}); code == http.StatusOK {
		t.Fatalf("SPLIT-BRAIN: old primary business HTTP write succeeded while standby is active primary")
	}
	if code, body := standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "conflict_key", "val": "warm"}); code != http.StatusOK {
		t.Fatalf("promoted standby business HTTP write failed: %d (%v)", code, body)
	}
	standby.ha.mu.RLock()
	gotWarm := testKVGet(standby.ha.db, "conflict_key")
	standby.ha.mu.RUnlock()
	if gotWarm != "warm" {
		t.Fatalf("promoted standby read %q, want warm", gotWarm)
	}
}

func TestHAStaleRenew409AfterDemoteKeepsStandbyRoleAndSyncing(t *testing.T) {
	ctx := t.Context()
	peerTok := "r3-stale-409-after-demote-tok"

	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	arbDir := t.TempDir()
	arbTS := httptest.NewServer(NewHALeaseArbiterHandler(peerTok, nowFn, arbDir))
	t.Cleanup(arbTS.Close)

	var (
		proxyMu          sync.Mutex
		interceptNextRen bool
	)
	renewIntercepted := make(chan struct{}, 1)
	releaseRenew := make(chan struct{})

	standbyArbProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyMu.Lock()
		shouldHold := interceptNextRen && r.URL.Path == "/renew"
		if shouldHold {
			interceptNextRen = false
		}
		proxyMu.Unlock()
		if shouldHold {
			select {
			case renewIntercepted <- struct{}{}:
			default:
			}
			<-releaseRenew
		}
		bodyBytes, _ := io.ReadAll(r.Body)
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, arbTS.URL+r.URL.RequestURI(), bytes.NewReader(bodyBytes))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		upReq.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(upReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vv := range resp.Header {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(standbyArbProxy.Close)

	primary := newTestHAHub(t, "hub-primary", "p-master", HAOptions{
		PeerToken: peerTok,
		LeaseURL:  arbTS.URL,
	})
	primary.ha.nowFn = nowFn

	standby := newTestHAHub(t, "hub-standby", "s-master", HAOptions{
		Standby:    true,
		PrimaryURL: primary.ts.URL,
		PeerToken:  peerTok,
		LeaseURL:   standbyArbProxy.URL,
	})
	standby.ha.nowFn = nowFn
	standby.ha.opts.AdvertiseURL = standby.ts.URL

	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("primary boot arbitration: %v", err)
	}
	if _, err := primary.ha.AddWarmStandby(ctx, "hub-standby", standby.ts.URL, peerTok, true, false); err != nil {
		t.Fatalf("AddWarmStandby: %v", err)
	}
	if err := primary.ha.SetGraceMin(5); err != nil {
		t.Fatalf("SetGraceMin(5): %v", err)
	}
	if err := primary.ha.ArbitrateLeaseOnce(ctx); err != nil {
		t.Fatalf("primary renew after SetGraceMin(5): %v", err)
	}
	standby.ha.standbyTickOnce(ctx, primary.ts.URL)

	// 1. Primary lease expires; standby auto-promotes to primary (epoch 2) and accepts a write.
	advance(3 * time.Minute)
	primary.ha.fenceIfLeaseExpired()
	standby.ha.standbyHealthTickOnce(ctx, primary.ts.URL)
	advance(6 * time.Minute)
	standby.ha.standbyHealthTickOnce(ctx, primary.ts.URL)
	if standby.ha.Role() != "primary" {
		t.Fatalf("expected standby promoted to primary, got %s", standby.ha.Role())
	}
	standby.ha.mu.RLock()
	err := testKVSet(standby.ha.db, "before_demote", "confirmed")
	promotedEpoch := standby.ha.cfg.Lease.Epoch
	standby.ha.mu.RUnlock()
	if err != nil {
		t.Fatalf("write before_demote: %v", err)
	}

	// 2. Intercept standby's primary /renew request BEFORE it reaches arbiter.
	proxyMu.Lock()
	interceptNextRen = true
	proxyMu.Unlock()
	renewDone := make(chan error, 1)
	go func() {
		renewDone <- standby.ha.ArbitrateLeaseOnce(ctx)
	}()
	select {
	case <-renewIntercepted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for standby /renew to be intercepted")
	}

	// 3. Demote standby (epoch 3, releases epoch 2 lease on arbiter), THEN release the stale epoch 2 /renew -> 409!
	if _, err := standby.ha.DemoteLocal(promotedEpoch+1, "failback", primary.ha.primaryName()); err != nil {
		t.Fatalf("DemoteLocal: %v", err)
	}
	close(releaseRenew)
	if err := <-renewDone; err != nil {
		t.Fatalf("stale renew after demote returned unexpected error: %v", err)
	}

	// 4. Demoted standby MUST remain role="standby" (NOT fenced!) and keep its confirmed write.
	if got := standby.ha.Role(); got != "standby" {
		t.Fatalf("stale 409 clobbered demoted standby into %q, want standby", got)
	}
	standby.ha.mu.RLock()
	gotConfirmed := testKVGet(standby.ha.db, "before_demote")
	standby.ha.mu.RUnlock()
	if gotConfirmed != "confirmed" {
		t.Fatalf("demoted standby lost before_demote write: got %q", gotConfirmed)
	}

	// 5. Complete failback on primary, write a new epoch-3 value, and confirm standby continues syncing cleanly.
	if _, err := primary.ha.TriggerFailover(ctx, "failback"); err != nil {
		t.Fatalf("TriggerFailover(failback): %v", err)
	}
	primary.ha.mu.RLock()
	err = testKVSet(primary.ha.db, "after_failback", "epoch3_ok")
	primaryEpoch := primary.ha.cfg.Lease.Epoch
	primary.ha.mu.RUnlock()
	if err != nil {
		t.Fatalf("write after_failback: %v", err)
	}
	standby.ha.standbyTickOnce(ctx, primary.ts.URL)
	standby.ha.mu.RLock()
	newSnapEpoch := standby.ha.standbySnapEpoch
	newSnapSHA := standby.ha.standbySnapSHA
	standby.ha.mu.RUnlock()
	if standby.ha.Role() != "standby" || newSnapSHA == "" || newSnapEpoch < primaryEpoch {
		t.Fatalf("standby failed to continue syncing after stale 409: role=%s snapEpoch=%d primaryEpoch=%d sha=%q", standby.ha.Role(), newSnapEpoch, primaryEpoch, newSnapSHA)
	}
}
