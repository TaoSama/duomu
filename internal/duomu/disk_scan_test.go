package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDiskScanScopesAndAllocatedBytes(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"Workspaces/project", ".npm", "Library/Caches", "Library/Application Support"} {
		if err := os.MkdirAll(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(home, "Workspaces/project/data")
	if err := os.WriteFile(file, bytes.Repeat([]byte{1}, 32<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(home, "Workspaces/project/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(home, "Workspaces/project/outside")); err != nil {
		t.Fatal(err)
	}
	sparse := filepath.Join(home, ".npm/sparse")
	if err := os.WriteFile(sparse, []byte("cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(sparse, 100<<20); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Library/Application Support/settings"), []byte("app data"), 0o600); err != nil {
		t.Fatal(err)
	}

	roots := diskRoots(home)
	roots = slices.DeleteFunc(roots, func(root diskRoot) bool { return root.path == "/Library/Caches" || root.path == "/var/cache" })
	report, err := scanDisk(t.Context(), home, roots, func(diskReport) {})
	if err != nil {
		t.Fatal(err)
	}
	if report.TimedOut || report.Skipped != 0 || report.At.IsZero() || report.Total == 0 || report.Files != 4 {
		t.Fatalf("unexpected sample: %+v", report)
	}

	byCategory := make(map[string]map[string]diskEntry)
	for _, group := range report.Groups {
		byCategory[group.Category] = make(map[string]diskEntry)
		var visit func(diskEntry)
		visit = func(entry diskEntry) {
			if entry.Path != "" {
				byCategory[group.Category][entry.Path] = entry
			}
			for _, child := range entry.Children {
				visit(child)
			}
		}
		visit(group.diskEntry)
	}
	personal := byCategory["personal"]
	if personal[file].Bytes+personal[filepath.Join(home, "Workspaces/project/link")].Bytes != 32<<10 {
		t.Fatalf("hard links must be counted once: %+v", personal)
	}
	if _, found := personal[filepath.Join(home, "Workspaces/project/outside")]; found {
		t.Fatal("followed a symlink")
	}
	if _, found := personal[sparse]; found {
		t.Fatal("counted cache under personal files as well")
	}
	if entry := byCategory["cache"][sparse]; entry.Name != "sparse" || entry.Bytes >= 100<<20 {
		t.Fatalf("sparse file must use allocated size: %+v", entry)
	}
	if entry := byCategory["appdata"][filepath.Join(home, "Library/Application Support")]; !entry.Dir || entry.Bytes == 0 {
		t.Fatalf("missing application data directory: %+v", entry)
	}
}

func TestDiskScanDeadline(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	report, err := scanDisk(ctx, home, diskRoots(home), func(diskReport) {})
	if err != nil {
		t.Fatal(err)
	}
	if !report.TimedOut || report.At.IsZero() || len(report.Groups) != 0 || report.Total == 0 {
		t.Fatalf("expected a timestamped partial report: %+v", report)
	}
}

func TestDiskScanHubRetainsPrivateSafeReportPerPairing(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".credentials")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sensitive-file"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(home, "projects")
	if err := os.Mkdir(public, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "source"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	node := httptest.NewServer((&Server{home: home, node: true}).NodeRoutes())
	defer node.Close()
	db, err := openDB(filepath.Join(t.TempDir(), "herd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := &Server{auths: newAuth(db, "test"), herdr: newHerdr("", "hub", t.TempDir())}
	device := Device{ID: "test-node", Kind: "machine", Hash: "first", CreatedAt: time.Now()}
	srv.auths.devices[device.Hash] = &device
	path := diskScanPath + "?machine=" + device.ID

	run := func(handler http.HandlerFunc, method string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(method, path, nil))
		if bytes.Contains(response.Body.Bytes(), []byte(".credentials")) || bytes.Contains(response.Body.Bytes(), []byte("sensitive-file")) {
			t.Fatal("disk response includes a credential path")
		}
		return response
	}
	get := func() *httptest.ResponseRecorder { return run(srv.getDiskScan, http.MethodGet) }
	post := func() *httptest.ResponseRecorder { return run(srv.startDiskScan, http.MethodPost) }
	if response := get(); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
		t.Fatalf("empty report: %d %s", response.Code, response.Body)
	}
	srv.herdr.attach(&Machine{ID: device.ID, Online: true, diagnostics: true})
	if response := post(); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "old_node") {
		t.Fatalf("diagnostics-only node: %d %s", response.Code, response.Body)
	}
	client := &http.Client{Transport: diagnosticTestTransport(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(node.URL, "http://")
		return node.Client().Transport.RoundTrip(r)
	})}
	machine := &Machine{ID: device.ID, Online: true, diskScan: true, client: client}
	srv.herdr.attach(machine)
	response := post()
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("scan: %d %s", response.Code, response.Body)
	}
	decoder := json.NewDecoder(response.Body)
	var frame diskScanFrame
	if err := decoder.Decode(&frame); err != nil || frame.Progress == nil {
		t.Fatalf("first progress frame: %+v, %v", frame, err)
	}
	for frame.Report == nil {
		if frame.Progress == nil || hasReportedDiskDir(frame.Progress) {
			t.Fatal("legacy node request received directory previews")
		}
		frame = diskScanFrame{}
		if err := decoder.Decode(&frame); err != nil {
			t.Fatalf("missing final sample: %v", err)
		}
	}
	finished := frame.Report
	if finished.Total == 0 || finished.At.IsZero() || !hasReportedDiskDir(finished) {
		t.Fatalf("incomplete final sample: %+v", finished)
	}
	srv.herdr.detach(device.ID, machine)
	if response := post(); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "offline") {
		t.Fatalf("offline scan: %d %s", response.Code, response.Body)
	}

	// A fresh hub with the same database can read the sample without a node.
	srv = &Server{auths: newAuth(db, "test"), herdr: newHerdr("", "hub", t.TempDir())}
	srv.auths.devices[device.Hash] = &device
	response = get()
	var retained diskReport
	if err := json.Unmarshal(response.Body.Bytes(), &retained); err != nil || !retained.At.Equal(finished.At) || retained.Total != finished.Total {
		t.Fatalf("retained report: %+v, %v", retained, err)
	}
	readKnown := func(known time.Time) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.getDiskScan(w, httptest.NewRequest(http.MethodGet, path+"&known_at="+url.QueryEscape(known.Format(time.RFC3339Nano)), nil))
		return w
	}
	if w := readKnown(retained.At); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"unchanged":true}` {
		t.Fatalf("current disk report did not return the small response: %d %s", w.Code, w.Body)
	} else {
		t.Logf("same disk report: %d bytes for a full response, %d bytes with its known timestamp", response.Body.Len(), w.Body.Len())
	}
	if w := readKnown(retained.At.Add(-time.Second)); !bytes.Equal(w.Body.Bytes(), response.Body.Bytes()) {
		t.Fatalf("changed disk report did not return the full response: %d %s", w.Code, w.Body)
	}

	srv.auths.remove(device.ID)
	replacement := device
	replacement.Hash = "second"
	replacement.CreatedAt = device.CreatedAt.Add(time.Second)
	srv.auths.devices[replacement.Hash] = &replacement
	if response := get(); response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
		t.Fatalf("new pairing inherited a report: %d %s", response.Code, response.Body)
	}
}

func TestDiskScanMapKeepsDirectoriesAlongsideLargeFiles(t *testing.T) {
	var folder diskFolder
	for i := 1; i <= 30; i++ {
		folder.add(diskEntry{Name: "directory", Dir: true, Bytes: uint64(i)})
		folder.add(diskEntry{Name: "file", Bytes: uint64(i + 100)})
	}
	view := folder.entry()
	var dirs int
	for _, entry := range view.Children {
		if entry.Dir {
			dirs++
			if entry.Bytes < 23 {
				t.Fatalf("kept a directory below the largest eight: %+v", entry)
			}
		}
	}
	if dirs != 8 || view.Bytes != diskChildrenBytes(view.Children) {
		t.Fatalf("missing directory candidates or measured bytes: %+v", view)
	}
}

func TestDiskScanProgressDoesNotRepeatDirectoryTree(t *testing.T) {
	report := diskReport{
		At: time.Now(), Total: 800, Used: 400, Files: 1200, Skipped: 1,
		Unreadable: []string{"/private/unreadable"},
		Groups: []diskGroup{{Category: "personal", diskEntry: diskEntry{
			Bytes: 380, Children: []diskEntry{{Name: "projects", Path: "/home/user/projects", Bytes: 380, Dir: true}},
		}}},
	}
	preview := diskProgressPreview(report, false)
	if preview.Total != report.Total || preview.Files != report.Files ||
		preview.Groups[0].Bytes != report.Groups[0].Bytes || preview.Skipped != report.Skipped {
		t.Fatalf("missing progress totals: %+v", preview)
	}
	wire, err := json.Marshal(diskScanFrame{Progress: &preview})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wire, []byte("/home/user/projects")) || bytes.Contains(wire, []byte("/private/unreadable")) ||
		len(preview.Groups[0].Children) != 0 || len(report.Groups[0].Children) != 1 || len(report.Unreadable) != 1 {
		t.Fatalf("progress includes paths or changed the final report: %s", wire)
	}
}
