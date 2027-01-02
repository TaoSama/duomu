package duomu

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// keysRig is a primary and a standby. answer, if set, may answer instead of
// either when they ask each other.
type keysRig struct {
	primary, standby *testHAHub
	answer           func(http.ResponseWriter, *http.Request) bool
}

func noKeys(w http.ResponseWriter, req *http.Request) bool {
	if req.URL.Path != haKeysPath || req.Method != http.MethodGet {
		return false
	}
	http.Error(w, "SECRET", http.StatusInternalServerError)
	return true
}

func newKeysRig(t *testing.T) *keysRig { return newKeysRigWithLease(t, "") }

func newKeysRigWithLease(t *testing.T, leaseURL string) *keysRig {
	t.Helper()
	r := &keysRig{}
	front := func(hub **testHAHub) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if r.answer != nil && r.answer(w, req) {
				return
			}
			(*hub).ts.Config.Handler.ServeHTTP(w, req)
		}))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	r.primary = newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer", LeaseURL: leaseURL})
	r.standby = newTestHAHub(t, "standby", "s-tok", HAOptions{Standby: true, PrimaryURL: front(&r.primary), PeerToken: "peer", LeaseURL: leaseURL})
	if leaseURL != "" {
		r.primary.ha.nowFn, r.standby.ha.nowFn = nil, nil
		must(t, r.primary.ha.ArbitrateLeaseOnce(t.Context()))
	}
	if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{"name": "standby", "url": front(&r.standby), "enable": true}); code != http.StatusOK {
		t.Fatalf("add standby: %d %v", code, body)
	}
	return r
}

func (r *keysRig) sync(t *testing.T) {
	t.Helper()
	if !r.standby.ha.standbyPullOnce(context.Background(), r.standby.ha.opts.PrimaryURL) {
		t.Fatal("the sync failed")
	}
	if r.standby.ha.standbySnapSHA == "" {
		t.Fatal("the standby has no snapshot")
	}
}

func (r *keysRig) failover(t *testing.T, action string) {
	t.Helper()
	if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action}); code != http.StatusOK {
		t.Fatalf("%s: %d %v", action, code, body)
	}
}

func setTestKeys(t *testing.T, h *testHAHub, key string) {
	t.Helper()
	must(t, writePrivate(smallModelKeysFile(h.dir), map[string]string{"prov": key}))
}

// wantKeys checks the key in use and the one put aside. "" is for none, and
// haKeyDeleted for one that is to be deleted.
func wantKeys(t *testing.T, h *testHAHub, used, aside string) {
	t.Helper()
	check := func(what string, b []byte, want string) {
		t.Helper()
		if want != "" && string(b) != `{"prov":"`+want+`"}` || want == "" && b != nil {
			t.Errorf("%s: %s is not %q", h.ha.primaryName(), what, want)
		}
	}
	file := smallModelKeysFile(h.dir)
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Error(err)
	}
	check("the key in use", b, used)
	rec, err := h.ha.readKeyRecord(featureSmallModel)
	if err != nil {
		t.Error(err)
	}
	if rec == nil {
		rec = &haKeyRecord{}
	}
	if aside == haKeyDeleted {
		aside = ""
		if rec.State != haKeyDeleted {
			t.Errorf("%s: the key is not to be deleted", h.ha.primaryName())
		}
	}
	check("the key put aside", rec.Content, aside)
	for _, f := range []string{file, testKeyRecord(h)} {
		if fi, err := os.Stat(f); err == nil && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s can be read by others: %v", f, fi.Mode())
		}
	}
}

func testKeyRecord(h *testHAHub) string {
	return filepath.Join(h.dir, haKeysDir, featureSmallModel+".json")
}

func TestHAKeysFollowThePrimary(t *testing.T) {
	r := newKeysRig(t)
	p, s := r.primary, r.standby
	setTestKeys(t, p, "first")
	setTestKeys(t, s, "outdated")
	r.sync(t)
	wantKeys(t, s, "", "first") // not in use
	wantKeys(t, p, "first", "")

	setTestKeys(t, p, "second") // the database is the same as before
	r.sync(t)
	wantKeys(t, s, "", "second")

	must(t, os.Remove(smallModelKeysFile(p.dir)))
	r.sync(t)
	wantKeys(t, s, "", haKeyDeleted)

	setTestKeys(t, p, "last-minute")
	r.failover(t, "drill")
	wantKeys(t, s, "last-minute", "")
	setTestKeys(t, s, "changed-meanwhile")
	r.failover(t, "failback")
	wantKeys(t, p, "changed-meanwhile", "")
	r.sync(t)
	wantKeys(t, s, "", "changed-meanwhile")

	// The primary is gone.
	if _, err := s.ha.PromoteLocal(s.ha.cfg.Lease.Epoch+1, "manual", "", ""); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, s, "changed-meanwhile", "")
	if _, err := s.ha.pullKeys(t.Context(), s.ha.opts.PrimaryURL, "peer"); err == nil {
		t.Error("an active hub takes keys")
	}
}

func TestHAKeysWithAnOlderVersion(t *testing.T) {
	r := newKeysRig(t)
	setTestKeys(t, r.primary, "of-primary")
	setTestKeys(t, r.standby, "of-standby")
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != haKeysPath {
			return false
		}
		code := http.StatusNotFound
		if req.Method != http.MethodGet {
			code = http.StatusMethodNotAllowed // the web files take any GET
		}
		http.Error(w, "", code)
		return true
	}
	r.sync(t)
	wantKeys(t, r.standby, "of-standby", "")
	r.failover(t, "drill")
	wantKeys(t, r.standby, "of-standby", "")
	r.failover(t, "failback")
	wantKeys(t, r.primary, "of-primary", "")

	// A newer one may have more.
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != haKeysPath {
			return false
		}
		writeJSON(w, http.StatusOK, haKeys{Version: "v", Files: map[string]haKeyRecord{
			"../../escape":    {State: haKeyContent, Content: []byte("x")},
			featureSmallModel: {State: haKeyContent, Content: []byte(`{"prov":"new"}`)},
		}})
		return true
	}
	r.sync(t)
	wantKeys(t, r.standby, "", "new")
	files, err := os.ReadDir(filepath.Join(r.standby.dir, haKeysDir))
	if err != nil || len(files) != 1 {
		t.Errorf("there are %v %v", files, err)
	}
}

// wantWritable checks that this hub, and only this one, takes writes.
func (r *keysRig) wantWritable(t *testing.T, want *testHAHub) {
	t.Helper()
	for _, h := range []*testHAHub{r.primary, r.standby} {
		code, _ := h.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "k", "val": "v"})
		if (code == http.StatusOK) != (h == want) {
			t.Errorf("a write to %s gets %d, want only %s to take it", h.ha.primaryName(), code, want.ha.primaryName())
		}
	}
}

func TestHAKeysMissingBeforeASwitch(t *testing.T) {
	r := newKeysRig(t)
	p, s := r.primary, r.standby
	refused := func(action string, stillOn *testHAHub) {
		t.Helper()
		before := p.ha.Status().Failover.State
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if req.Method == http.MethodPut {
				t.Errorf("%s: %s although there are no keys", action, req.URL.Path)
			}
			return noKeys(w, req)
		}
		code, body := p.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action})
		answer := string(mustMarshalJSON(t, body))
		if code == http.StatusOK || !strings.Contains(answer, "not switched") || strings.Contains(answer, "SECRET") {
			t.Fatalf("%s: %d %s", action, code, answer)
		}
		if now := p.ha.Status().Failover; now.State != before || now.Error == "" {
			t.Errorf("%s: the state went from %q to %+v", action, before, now)
		}
		r.wantWritable(t, stillOn)
		r.answer = nil
	}
	setTestKeys(t, p, "first")
	r.sync(t)
	setTestKeys(t, p, "second")
	r.answer = noKeys
	r.sync(t) // the database still comes
	wantKeys(t, s, "", "first")

	refused("drill", p)
	refused("promote", p)
	r.failover(t, "drill")
	wantKeys(t, s, "second", "")
	r.wantWritable(t, s)

	setTestKeys(t, s, "third")
	refused("failback", s)
	wantKeys(t, p, "second", "")
	r.failover(t, "failback")
	wantKeys(t, p, "third", "")
	r.wantWritable(t, p)
}

func TestHAKeysTargetNotWritable(t *testing.T) {
	r := newKeysRig(t)
	p, s := r.primary, r.standby
	setTestKeys(t, p, "first")
	r.sync(t)
	readOnly := func(h *testHAHub) func() {
		dir := filepath.Dir(smallModelKeysFile(h.dir))
		must(t, os.MkdirAll(dir, 0o700))
		must(t, os.Chmod(dir, 0o500))
		if f, err := os.CreateTemp(dir, ""); err == nil {
			must(t, errors.Join(f.Close(), os.Remove(f.Name()), os.Chmod(dir, 0o700)))
			t.Skip("this user can write anywhere")
		}
		return func() { must(t, os.Chmod(dir, 0o700)) }
	}
	refused := func(action string, writing *testHAHub) {
		t.Helper()
		code, body := p.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action})
		if answer := string(mustMarshalJSON(t, body)); code == http.StatusOK || !strings.Contains(answer, "cannot be written") {
			t.Fatalf("%s: %d %s", action, code, answer)
		}
		r.wantWritable(t, writing)
	}
	undo := readOnly(s)
	refused("drill", p)
	undo()
	r.failover(t, "drill")
	setTestKeys(t, s, "second")
	undo = readOnly(p)
	refused("failback", s)
	undo()
	r.failover(t, "failback")
	wantKeys(t, p, "second", "")
}

// Something other than a file is in the place of the keys, seen before a hub
// stops writing or only when they are put there.
func TestHAKeysTargetIsADirectory(t *testing.T) {
	r := newKeysRig(t)
	p, s := r.primary, r.standby
	setTestKeys(t, p, "first")
	r.sync(t)
	block := func(h *testHAHub) {
		must(t, removeIfThere(smallModelKeysFile(h.dir)))
		must(t, os.MkdirAll(filepath.Join(smallModelKeysFile(h.dir), "x"), 0o700))
	}
	for _, c := range []struct {
		action         string
		writing, other *testHAHub
	}{
		{"drill", p, s},
		{"failback", s, p},
	} {
		for _, late := range []bool{false, true} { // after the keys were fetched
			if !late {
				block(c.other)
			}
			when := late
			r.answer = func(_ http.ResponseWriter, req *http.Request) bool {
				if late && sendsLastData(req) {
					late = false
					block(c.other)
				}
				return false
			}
			code, body := r.tryFailover(t, c.action)
			if code == http.StatusOK || !strings.Contains(body, featureSmallModel) {
				t.Fatalf("%s, %v: %d %s", c.action, when, code, body)
			}
			if c.action == "drill" && when {
				// After promote_sent is persisted, primary stays closed (never auto-resumes)
				// so a rolled-back peer cannot cause split-brain; removing the blocking dir
				// and retrying the switch completes cleanly.
				if w := r.writers(t); len(w) != 0 {
					t.Fatalf("after failed promote expected 0 writers (closed), got %q", w)
				}
			} else {
				r.wantWritable(t, c.writing)
			}
			r.answer = nil
			must(t, os.RemoveAll(smallModelKeysFile(c.other.dir)))
			if c.writing == p && p.ha.Role() == "primary" {
				r.sync(t)
				p.ha.pollActiveStandbyOnce(t.Context())
			}
		}
		r.failover(t, c.action)
		wantKeys(t, c.other, "first", "")
	}
}

// The standby takes writes, but its health check fails. That is no reason to go
// on without its keys, or without looking whether they changed.
func TestHAKeysWithoutAHealthCheck(t *testing.T) {
	r := newKeysRig(t)
	p, s := r.primary, r.standby
	setTestKeys(t, p, "first")
	r.sync(t)
	r.failover(t, "drill")
	for _, during := range []func(http.ResponseWriter, *http.Request) bool{noKeys, func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != haKeysPath {
			return false
		}
		s.ts.Config.Handler.ServeHTTP(w, req)
		must(t, removeIfThere(smallModelKeysFile(s.dir)))
		return true
	}} {
		for _, older := range []bool{true, false} {
			setTestKeys(t, s, "second")
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				if req.URL.Path == "/api/ha/health" {
					http.Error(w, "", http.StatusBadGateway)
					return true
				}
				return during(w, req) || older && isOlderHub(w, req)
			}
			if code, body := r.tryFailover(t, "failback"); code == http.StatusOK || !strings.Contains(body, "not switched") {
				t.Fatalf("%d %s", code, body)
			}
			r.wantWritable(t, s)
		}
	}
	r.answer = nil
	r.failover(t, "failback")
	wantKeys(t, p, "", "")
}

func TestHAKeysUnfinishedFilesGoAtTheStart(t *testing.T) {
	r := newKeysRig(t)
	h := r.standby
	elsewhere := t.TempDir()
	var gone, stay []string
	for _, dir := range []string{filepath.Join(h.dir, haKeysDir), filepath.Dir(smallModelKeysFile(h.dir))} {
		must(t, os.MkdirAll(dir, 0o700))
		gone = append(gone, filepath.Join(dir, haAtomicTempPrefix+"123"))
		stay = append(stay, filepath.Join(dir, haAtomicTempPrefix+"mine"), filepath.Join(dir, "notes.txt"))
	}
	stay = append(stay, filepath.Join(elsewhere, haAtomicTempPrefix+"123"))
	for _, f := range slices.Concat(gone, stay) {
		must(t, os.WriteFile(f, []byte("x"), 0o600))
	}
	newHAManager(h.srv, h.ha.db, h.dir, h.ha.opts)
	for _, f := range gone {
		assertFileExists(t, f, false)
	}
	must(t, os.RemoveAll(filepath.Join(h.dir, haKeysDir)))
	must(t, os.Symlink(elsewhere, filepath.Join(h.dir, haKeysDir)))
	newHAManager(h.srv, h.ha.db, h.dir, h.ha.opts)
	for _, f := range stay[2:] {
		assertFileExists(t, f, true)
	}
}

func TestHAColdBackupNeedsEveryKey(t *testing.T) {
	h := newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer"})
	setTestKeys(t, h, "first")
	file := smallModelKeysFile(h.dir)
	must(t, os.Chmod(file, 0))
	if _, err := os.ReadFile(file); err == nil {
		t.Skip("this user can read anything")
	}
	if _, _, err := h.ha.buildColdBackupBundle(t.Context()); err == nil || !strings.Contains(err.Error(), "provider-secrets.json") {
		t.Errorf("a backup without the keys: %v", err)
	}
	must(t, os.Chmod(file, 0o600))
	_, files, err := h.ha.buildColdBackupBundle(t.Context())
	if err != nil || !slices.Contains(files, "ext/small-model/provider-secrets.json") {
		t.Errorf("%q %v", files, err)
	}
}

func TestHAKeysOnlyOnTheStandby(t *testing.T) {
	r := newKeysRig(t)
	setTestKeys(t, r.standby, "its-own")
	for range 2 {
		r.sync(t)
		wantKeys(t, r.standby, "its-own", "")
	}
	r.failover(t, "drill")
	wantKeys(t, r.standby, "its-own", "")
	r.failover(t, "failback")
	wantKeys(t, r.primary, "its-own", "")
}

func TestHAKeysDeletedOnTheStandby(t *testing.T) {
	r := newKeysRig(t)
	setTestKeys(t, r.primary, "first")
	r.sync(t)
	r.failover(t, "drill")
	must(t, os.Remove(smallModelKeysFile(r.standby.dir)))
	r.failover(t, "failback")
	wantKeys(t, r.primary, "", "")
	r.sync(t)
	r.failover(t, "drill")
	wantKeys(t, r.standby, "", "")
}

// The keys change after the other hub got them, before this one stops writing.
func TestHAKeysChangeDuringASwitch(t *testing.T) {
	r := newKeysRig(t)
	p, s := r.primary, r.standby
	setTestKeys(t, p, "first")
	r.sync(t)
	switchWhileChanging := func(action string, writing *testHAHub) {
		t.Helper()
		r.answer = func(w http.ResponseWriter, req *http.Request) bool {
			if req.URL.Path != haKeysPath || req.Method != http.MethodGet {
				return false
			}
			writing.ts.Config.Handler.ServeHTTP(w, req)
			setTestKeys(t, writing, "changed")
			return true
		}
		code, body := p.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": action})
		if code == http.StatusOK || !strings.Contains(string(mustMarshalJSON(t, body)), errHAKeysChanged.Error()) {
			t.Fatalf("%s with outdated keys: %d %v", action, code, body)
		}
		r.wantWritable(t, writing)
		r.answer = nil
	}
	switchWhileChanging("drill", p)
	r.failover(t, "drill")
	wantKeys(t, s, "changed", "")
	setTestKeys(t, s, "again")
	switchWhileChanging("failback", s)
	r.failover(t, "failback")
	wantKeys(t, p, "changed", "")
	r.wantWritable(t, p)
}

// A switch that broke off left no hub writing. Keys must not be in the way.
func TestHAKeysMissingWithNoHubWriting(t *testing.T) {
	r := newKeysRig(t)
	setTestKeys(t, r.primary, "first")
	r.sync(t)
	r.answer = func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != "/api/ha/promote" && !(req.URL.Path == haSwitchPath && r.primary.ha.Role() == "fenced") {
			return false
		}
		http.Error(w, "", http.StatusBadGateway)
		return true
	}
	if code, _ := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"}); code == http.StatusOK {
		t.Fatal("the drill went through")
	}
	if r.primary.ha.Role() != "fenced" || r.standby.ha.Role() != "standby" {
		t.Fatalf("roles %s and %s", r.primary.ha.Role(), r.standby.ha.Role())
	}
	r.answer = noKeys
	r.failover(t, "drill")
	r.wantWritable(t, r.standby)
	wantKeys(t, r.standby, "first", "")
}

func TestHAKeysAreNowhereElse(t *testing.T) {
	const secret = "sk-fake-only-for-this-test"
	encoded := base64.StdEncoding.EncodeToString([]byte(`{"prov":"` + secret + `"}`))
	logs := &syncBuffer{}
	old := log.Writer()
	log.SetOutput(io.MultiWriter(old, logs))
	t.Cleanup(func() { log.SetOutput(old) })

	r := newKeysRig(t)
	setTestKeys(t, r.primary, secret)
	look := func(when string) {
		t.Helper()
		for _, h := range []*testHAHub{r.primary, r.standby} {
			allowed := []string{smallModelKeysFile(h.dir), testKeyRecord(h)}
			must(t, filepath.WalkDir(h.dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() || p == allowed[0] || p == allowed[1] {
					return err
				}
				b, err := os.ReadFile(p)
				if err == nil && (bytes.Contains(b, []byte(secret)) || bytes.Contains(b, []byte(encoded))) {
					t.Errorf("%s: the key is in %s", when, p)
				}
				return err
			}))
			for _, path := range []string{"/api/ha/status", "/api/ha/health"} {
				tok := h.token
				if path == "/api/ha/health" {
					tok = "peer"
				}
				code, body := h.doJSONWithBearer(t, http.MethodGet, path, tok, nil)
				if code != http.StatusOK || strings.Contains(string(mustMarshalJSON(t, body)), secret) {
					t.Errorf("%s: %s answers %d or has the key", when, path, code)
				}
			}
		}
	}
	r.sync(t)
	look("after a sync")
	r.failover(t, "drill")
	look("after the drill")
	r.failover(t, "failback")
	look("after the failback")
	if strings.Contains(logs.String(), secret) {
		t.Error("the key is in the log")
	}

	for _, tok := range []string{"", "p-tok", "wrong"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if code, body := r.primary.doJSONWithBearer(t, method, haKeysPath, tok, nil); code != http.StatusUnauthorized || body["files"] != nil {
				t.Errorf("%s with the token %q gets %d", method, tok, code)
			}
		}
	}
}
