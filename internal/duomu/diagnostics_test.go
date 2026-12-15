package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiagnosticProxyRedaction(t *testing.T) {
	raw, err := url.Parse("https://user:secret@[::1]/private?token=secret#fragment")
	if err != nil {
		t.Fatal(err)
	}
	proxy := diagnosticProxyRoute(raw)
	if got, want := proxy.String(), "https://[::1]:443"; got != want {
		t.Fatalf("proxy = %q, want %q", got, want)
	}
	req, err := http.NewRequest(http.MethodHead, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	state, _, result, _ := probeDiagnosticHTTP(req, proxy, true, time.Second)
	if state != "warn" || strings.Contains(result, "secret") {
		t.Fatalf("authenticated proxy state = %q, result = %q", state, result)
	}
}

func TestDiagnosticHTTPResponses(t *testing.T) {
	handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/unauthorized":
			w.WriteHeader(http.StatusUnauthorized)
		case "/unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/slow":
			<-r.Context().Done()
		default:
			http.Error(w, "sensitive upstream text", http.StatusProxyAuthRequired)
		}
	}))
	defer handler.Close()
	for _, tc := range []struct{ name, wantState, wantEvidence string }{
		{"unauthorized", "ok", "HTTP 401"},
		{"unavailable", "bad", "HTTP 503"},
		{"slow", "bad", "超时"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodHead, handler.URL+"/"+tc.name, nil)
			if err != nil {
				t.Fatal(err)
			}
			state, _, result, _ := probeDiagnosticHTTP(req, nil, false, 80*time.Millisecond)
			if state != tc.wantState || !strings.Contains(result, tc.wantEvidence) {
				t.Fatalf("state = %s, evidence = %s", state, result)
			}
		})
	}

	proxy, err := url.Parse(handler.URL)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodHead, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	state, _, result, cause := probeDiagnosticHTTP(req, proxy, false, time.Second)
	if state != "warn" || cause != "" || !strings.Contains(result, "HTTP 407") || strings.Contains(result, "sensitive") {
		t.Fatalf("proxy state = %s, evidence = %s, cause = %s", state, result, cause)
	}
}

func TestDiagnosticsKeepsLastCompleteReportWhenNodeGoesOffline(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{auths: newAuth(db, "test"), herdr: newHerdr("", "hub", t.TempDir())}
	id := "test-node"
	s.auths.devices[id] = &Device{ID: id, Kind: "machine", Hash: id, CreatedAt: time.Now()}
	path := diagnosticsPath + "?machine=" + id

	get := func() *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		s.getDiagnostics(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	if w := get(); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "null" {
		t.Fatalf("initial report: %d %s", w.Code, w.Body)
	}

	var mode atomic.Int32
	const (
		complete = iota
		broken
		mixedVersion
	)
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != nodeDiagnosticsPath {
			http.NotFound(w, r)
			return
		}
		send, err := machineReportFrames(w)
		if err != nil {
			t.Error(err)
			return
		}
		switch mode.Load() {
		case complete:
			for _, id := range diagnosticProbeIDs {
				if err := send(diagnosticCheck{ID: id, State: "ok"}); err != nil {
					t.Error(err)
					return
				}
			}
		case broken:
			if _, err := w.Write([]byte("invalid\n")); err != nil {
				t.Error(err)
			}
		case mixedVersion:
			for _, check := range []diagnosticCheck{
				{ID: "disk", State: "ok", Value: "47%"},
				{ID: "new-probe", State: "ok"},
				{ID: "disk", State: "bad", Value: "duplicate"},
				{ID: "proxy", State: "warn", Value: "超时"},
			} {
				if err := send(check); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}))
	defer node.Close()
	client := &http.Client{Transport: diagnosticTestTransport(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(node.URL, "http://")
		return node.Client().Transport.RoundTrip(r)
	})}
	m := &Machine{ID: id, Version: "v0.2.41", Online: true, client: client}
	s.herdr.attach(m)
	post := func(ctx context.Context) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		s.runDiagnostics(w, httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx))
		return w
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := httptest.NewRecorder()
	writer := cancelDiagnosticWriter{w, cancel, []byte(`"id":"` + diagnosticProbeIDs[len(diagnosticProbeIDs)-1] + `"`)}
	s.runDiagnostics(writer, httptest.NewRequest(http.MethodPost, path, nil).WithContext(ctx))
	if w.Code != 200 {
		t.Fatalf("run report: %d %s", w.Code, w.Body)
	}
	dec := json.NewDecoder(w.Body)
	for i := range len(diagnosticProbeIDs) + 2 {
		var f struct{ Progress *diagnosticCheck }
		if err := dec.Decode(&f); err != nil || f.Progress == nil {
			t.Fatalf("progress %d: %+v, %v", i, f.Progress, err)
		}
	}
	var finished diagnosticReport
	if err := dec.Decode(&finished); err != nil || len(finished.Checks) != len(diagnosticProbeIDs)+2 {
		t.Fatalf("complete report: %+v, %v", finished, err)
	}

	mode.Store(broken)
	w = post(context.Background())
	if !strings.Contains(w.Body.String(), "节点自检中断") {
		t.Fatalf("interrupted report: %s", w.Body)
	}
	s.herdr.detach(id, m)
	if w = post(context.Background()); w.Code != 409 || !strings.Contains(w.Body.String(), "offline") {
		t.Fatalf("offline run: %d %s", w.Code, w.Body)
	}
	w = get()
	var cached diagnosticReport
	if err := json.NewDecoder(w.Body).Decode(&cached); err != nil || !reflect.DeepEqual(cached, finished) {
		t.Fatalf("offline report: %+v, %v", cached, err)
	}
	s.herdr.attach(&Machine{ID: id, Version: "v0.2.41", Online: true, client: client})
	mode.Store(mixedVersion)
	w = post(context.Background())
	if w.Code != 200 || strings.Contains(w.Body.String(), "new-probe") || strings.Contains(w.Body.String(), "duplicate") {
		t.Fatalf("mixed-version stream: %d %s", w.Code, w.Body)
	}
	w = get()
	if err := json.NewDecoder(w.Body).Decode(&cached); err != nil || len(cached.Checks) != len(diagnosticProbeIDs)+2 {
		t.Fatalf("mixed-version report: %+v, %v", cached, err)
	}
	for _, check := range cached.Checks {
		switch check.ID {
		case "disk":
			if check.State != "ok" || check.Value != "47%" {
				t.Errorf("completed check: %+v", check)
			}
		case "proxy":
			if check.State != "warn" || check.Value != "超时" {
				t.Errorf("timed-out check: %+v", check)
			}
		case "claude-api":
			if check.State != "skip" || check.Value != "节点未上报" {
				t.Errorf("missing check: %+v", check)
			}
		}
	}
	removed := s.auths.remove(id)
	newPair := &Device{ID: id, Kind: "machine", Hash: "new-pair", CreatedAt: removed.CreatedAt.Add(time.Second)}
	s.auths.devices[newPair.Hash] = newPair
	if err := s.saveDiagnosticReport(context.Background(), *removed, finished); err == nil {
		t.Fatal("removed pairing could still write a report")
	}
	if w = get(); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "null" {
		t.Fatalf("new pairing inherited old report: %d %s", w.Code, w.Body)
	}
}

// Cancel the browser request as soon as the last progress frame is sent.
type cancelDiagnosticWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
	last   []byte
}

func (w cancelDiagnosticWriter) Write(b []byte) (int, error) {
	if bytes.Contains(b, w.last) {
		w.cancel()
	}
	return w.ResponseRecorder.Write(b)
}

type diagnosticTestTransport func(*http.Request) (*http.Response, error)

func (f diagnosticTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDiagnosticVersionAndResource(t *testing.T) {
	if check := diagnosticVersion("v2026.1129.1", "v2026.1130.1"); check.State != "warn" {
		t.Fatalf("outdated release: %+v", check)
	}
	for _, tc := range []struct {
		used, total uint64
		state       string
	}{{79, 100, "ok"}, {80, 100, "warn"}, {90, 100, "bad"}, {0, 0, "warn"}} {
		check := diagnosticResource("disk", tc.used, tc.total, nil)
		if check.State != tc.state || (tc.total > 0 && (check.Free == nil || *check.Free != tc.total-tc.used)) {
			t.Errorf("diagnosticResource(%d, %d) = %+v", tc.used, tc.total, check)
		}
	}
}

func TestDiagnosticCLILookupFailureIsNotReportedAsMissing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check := diagnosticCLI(ctx, t.TempDir(), "collie-diagnostic-cli-fixture")
	if check.State != "warn" {
		t.Fatalf("unavailable login shell: %+v", check)
	}
}

func TestDiagnosticResultsKeepQueuedChecksOnDeadline(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	results := make(chan diagnosticCheck, 1)
	results <- diagnosticCheck{ID: "disk", State: "ok", Value: "47%"}
	var seen = make(map[string]diagnosticCheck)
	for check := range diagnosticResults(ctx, results) {
		if _, duplicate := seen[check.ID]; duplicate {
			t.Fatalf("duplicate result: %+v", check)
		}
		seen[check.ID] = check
	}
	if len(seen) != len(diagnosticProbeIDs) || seen["disk"].Value != "47%" {
		t.Fatalf("completed results: %+v", seen)
	}
	for _, id := range diagnosticProbeIDs {
		if id != "disk" && (seen[id].State != "warn" || seen[id].Value != "超时") {
			t.Errorf("pending check %s: %+v", id, seen[id])
		}
	}
}

func TestDiagnosticResultsDoNotFillChecksOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for check := range diagnosticResults(ctx, make(chan diagnosticCheck)) {
		t.Fatalf("canceled run emitted a placeholder: %+v", check)
	}
}

func TestDiagnosticShellCopyUsesDuomu(t *testing.T) {
	proxyCheck := diagnosticProxyCheck(context.Background(), nil)
	if proxyCheck.Sub != "Duomu 进程的代理环境" {
		t.Fatalf("proxy check sub = %q, want Duomu 进程的代理环境", proxyCheck.Sub)
	}

	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{auths: newAuth(db, "test"), herdr: newHerdr("", "hub", t.TempDir())}
	id := "duomu-copy-node"
	s.auths.devices[id] = &Device{ID: id, Kind: "machine", Hash: id, CreatedAt: time.Now()}
	path := diagnosticsPath + "?machine=" + id

	var oldNode atomic.Bool
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oldNode.Load() {
			http.NotFound(w, r)
			return
		}
		send, err := machineReportFrames(w)
		if err != nil {
			t.Error(err)
			return
		}
		for _, probeID := range diagnosticProbeIDs {
			if err := send(diagnosticCheck{ID: probeID, State: "ok"}); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer node.Close()
	client := &http.Client{Transport: diagnosticTestTransport(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(node.URL, "http://")
		return node.Client().Transport.RoundTrip(r)
	})}
	s.herdr.attach(&Machine{ID: id, Version: "v2026.1208.17", Online: true, client: client})

	w := httptest.NewRecorder()
	s.runDiagnostics(w, httptest.NewRequest(http.MethodPost, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("runDiagnostics status = %d, body = %s", w.Code, w.Body)
	}
	var first struct{ Progress *diagnosticCheck }
	if err := json.NewDecoder(w.Body).Decode(&first); err != nil || first.Progress == nil {
		t.Fatalf("decode first progress: %+v, %v", first.Progress, err)
	}
	if first.Progress.ID != "heartbeat" || len(first.Progress.Evidence) == 0 || first.Progress.Evidence[0] != [2]string{"方式", "Duomu 隧道往返"} {
		t.Fatalf("heartbeat check = %+v, want Duomu 隧道往返 evidence", first.Progress)
	}

	oldNode.Store(true)
	w = httptest.NewRecorder()
	s.runDiagnostics(w, httptest.NewRequest(http.MethodPost, path, nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("old node status = %d, want 409 (body=%s)", w.Code, w.Body)
	}
	if body := w.Body.String(); !strings.Contains(body, "这台电脑的 Duomu 还不会自检") || strings.Contains(body, "Collie") {
		t.Fatalf("old node body = %s, want Duomu message without Collie", body)
	}
}

func TestDiagnosticsNormalizesLegacySavedReportAndOldNodeFrames(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := &Server{auths: newAuth(db, "test"), herdr: newHerdr("", "hub", t.TempDir())}
	id := "legacy-node"
	dev := &Device{ID: id, Kind: "machine", Hash: id, CreatedAt: time.Now()}
	s.auths.devices[id] = dev
	path := diagnosticsPath + "?machine=" + id

	legacy := diagnosticReport{
		At: time.Now().UTC().Truncate(time.Second),
		MS: 1200,
		Checks: []diagnosticCheck{
			{ID: "heartbeat", State: "ok", Value: "32 ms", Evidence: [][2]string{{"方式", "Collie 隧道往返"}, {"最近一次", "2026-12-08T00:00:00Z"}}},
			{ID: "proxy", State: "skip", Value: "直连", Sub: "Collie 进程的代理环境"},
			{ID: "claude", State: "ok", Value: "2.1.0", Evidence: [][2]string{{"路径", "/opt/Collie/bin/claude"}}},
		},
	}
	if err := s.saveDiagnosticReport(context.Background(), *dev, legacy); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	s.getDiagnostics(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("getDiagnostics status = %d, body = %s", w.Code, w.Body)
	}
	var got diagnosticReport
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatalf("decode saved report: %v", err)
	}
	byID := map[string]diagnosticCheck{}
	for _, c := range got.Checks {
		byID[c.ID] = c
	}
	if byID["heartbeat"].Evidence[0] != [2]string{"方式", "Duomu 隧道往返"} {
		t.Fatalf("saved heartbeat evidence = %+v, want Duomu 隧道往返", byID["heartbeat"].Evidence)
	}
	if byID["proxy"].Sub != "Duomu 进程的代理环境" {
		t.Fatalf("saved proxy sub = %q, want Duomu 进程的代理环境", byID["proxy"].Sub)
	}
	if byID["claude"].Evidence[0] != [2]string{"路径", "/opt/Collie/bin/claude"} {
		t.Fatalf("unrelated claude path mutated: %+v", byID["claude"].Evidence)
	}

	// Simulate an older node that still supports diagnostics and streams the legacy proxy subtitle.
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send, err := machineReportFrames(w)
		if err != nil {
			t.Error(err)
			return
		}
		for _, probeID := range diagnosticProbeIDs {
			check := diagnosticCheck{ID: probeID, State: "ok"}
			if probeID == "proxy" {
				check.Sub = "Collie 进程的代理环境"
			}
			if err := send(check); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer node.Close()
	client := &http.Client{Transport: diagnosticTestTransport(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(node.URL, "http://")
		return node.Client().Transport.RoundTrip(r)
	})}
	s.herdr.attach(&Machine{ID: id, Version: "v2026.1208.16", Online: true, client: client})

	w = httptest.NewRecorder()
	s.runDiagnostics(w, httptest.NewRequest(http.MethodPost, path, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("runDiagnostics status = %d, body = %s", w.Code, w.Body)
	}
	raw := w.Body.String()
	if strings.Contains(raw, "Collie 进程的代理环境") || strings.Contains(raw, "Collie 隧道往返") {
		t.Fatalf("streamed response still contained legacy copy: %s", raw)
	}
	if !strings.Contains(raw, "Duomu 进程的代理环境") || !strings.Contains(raw, "Duomu 隧道往返") {
		t.Fatalf("streamed response missing normalized Duomu copy: %s", raw)
	}

	// Confirm the newly persisted report from the mixed-version run is also normalized.
	w = httptest.NewRecorder()
	s.getDiagnostics(w, httptest.NewRequest(http.MethodGet, path, nil))
	if body := w.Body.String(); strings.Contains(body, "Collie 进程的代理环境") || !strings.Contains(body, "Duomu 进程的代理环境") {
		t.Fatalf("persisted mixed-version report = %s", body)
	}
}
