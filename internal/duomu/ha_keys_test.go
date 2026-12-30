package duomu

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keysRig is a primary and a standby. keysAnswer, if set, answers instead of
// either when they ask each other for keys.
type keysRig struct {
	primary, standby *testHAHub
	keysAnswer       http.HandlerFunc
}

func newKeysRig(t *testing.T) *keysRig {
	t.Helper()
	r := &keysRig{}
	front := func(hub **testHAHub) string {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == haKeysPath && r.keysAnswer != nil {
				r.keysAnswer(w, req)
				return
			}
			(*hub).ts.Config.Handler.ServeHTTP(w, req)
		}))
		t.Cleanup(ts.Close)
		return ts.URL
	}
	r.primary = newTestHAHub(t, "hub-primary", "p-tok", HAOptions{PeerToken: "peer"})
	r.standby = newTestHAHub(t, "standby", "s-tok", HAOptions{Standby: true, PrimaryURL: front(&r.primary), PeerToken: "peer"})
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

// wantKeys checks the key in use and the one put aside ("" for no file).
func wantKeys(t *testing.T, h *testHAHub, used, aside string) {
	t.Helper()
	for file, want := range map[string]string{smallModelKeysFile(h.dir): used, h.ha.standbyKeysFile(featureSmallModel): aside} {
		b, err := os.ReadFile(file)
		if want == "" {
			if !os.IsNotExist(err) {
				t.Errorf("%s: %s is still there (%v)", h.ha.primaryName(), file, err)
			}
			continue
		}
		if err != nil {
			t.Error(err)
			continue
		}
		if string(b) != `{"prov":"`+want+`"}` {
			t.Errorf("%s: %s does not have %s", h.ha.primaryName(), file, want)
		}
		if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s can be read by others: %v %v", file, fi, err)
		}
	}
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
	left := filepath.Join(s.dir, haKeysDir, ".tmp-ha-killed")
	must(t, os.WriteFile(left, []byte("first"), 0o600))
	r.sync(t)
	wantKeys(t, s, "", "second")
	assertFileExists(t, left, false)

	must(t, os.Remove(smallModelKeysFile(p.dir)))
	r.sync(t)
	wantKeys(t, s, "", "")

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
	if err := s.ha.pullKeys(t.Context(), s.ha.opts.PrimaryURL, "peer"); err == nil {
		t.Error("an active hub takes keys")
	}
}

func TestHAKeysWithAnOlderVersion(t *testing.T) {
	r := newKeysRig(t)
	setTestKeys(t, r.primary, "of-primary")
	setTestKeys(t, r.standby, "of-standby")
	r.keysAnswer = http.NotFound
	r.sync(t)
	wantKeys(t, r.standby, "of-standby", "")
	r.failover(t, "drill")
	wantKeys(t, r.standby, "of-standby", "")
	r.failover(t, "failback")
	wantKeys(t, r.primary, "of-primary", "")

	// A newer one may have more.
	r.keysAnswer = func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, haKeys{Files: map[string][]byte{"../../escape": []byte("x"), featureSmallModel: []byte(`{"prov":"new"}`)}})
	}
	r.sync(t)
	wantKeys(t, r.standby, "", "new")
	files, err := os.ReadDir(filepath.Join(r.standby.dir, haKeysDir))
	if err != nil || len(files) != 1 {
		t.Errorf("there are %v %v", files, err)
	}
}

func TestHAKeysFailedSync(t *testing.T) {
	r := newKeysRig(t)
	setTestKeys(t, r.primary, "first")
	r.sync(t)
	setTestKeys(t, r.primary, "second")
	r.keysAnswer = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "SECRET", http.StatusInternalServerError) }
	r.sync(t) // the database still comes
	wantKeys(t, r.standby, "", "first")
	code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/failover", map[string]any{"action": "drill"})
	if code == http.StatusOK || !strings.Contains(strings.ToLower(string(mustMarshalJSON(t, body))), "sync api keys") {
		t.Fatalf("a planned switch with outdated keys: %d %v", code, body)
	}
	if strings.Contains(string(mustMarshalJSON(t, body)), "SECRET") {
		t.Error("the error has the answer")
	}
	r.keysAnswer = nil
	r.failover(t, "drill")
	wantKeys(t, r.standby, "second", "")
}

func TestHAKeysAreNowhereElse(t *testing.T) {
	const secret = "sk-fake-only-for-this-test"
	logs := &syncBuffer{}
	old := log.Writer()
	log.SetOutput(io.MultiWriter(old, logs))
	t.Cleanup(func() { log.SetOutput(old) })

	r := newKeysRig(t)
	setTestKeys(t, r.primary, secret)
	look := func(when string) {
		t.Helper()
		for _, h := range []*testHAHub{r.primary, r.standby} {
			allowed := []string{smallModelKeysFile(h.dir), h.ha.standbyKeysFile(featureSmallModel)}
			must(t, filepath.WalkDir(h.dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil || !d.Type().IsRegular() || p == allowed[0] || p == allowed[1] {
					return err
				}
				b, err := os.ReadFile(p)
				if err == nil && bytes.Contains(b, []byte(secret)) {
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
		if code, body := r.primary.doJSONWithBearer(t, http.MethodGet, haKeysPath, tok, nil); code != http.StatusUnauthorized || body["files"] != nil {
			t.Errorf("token %q gets %d", tok, code)
		}
	}
}
