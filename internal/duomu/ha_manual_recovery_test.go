package duomu

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runbookJQ changes the state of the hub with a command from
// docs/runbook/ha-router.md, as it is there, and restarts it.
func runbookJQ(t *testing.T, h *testHAHub, start string) {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("needs jq")
	}
	doc, err := os.ReadFile("../../docs/runbook/ha-router.md")
	must(t, err)
	_, filter, ok := strings.Cut(string(doc), "jq '"+start)
	filter, _, end := strings.Cut(filter, "' \"$STATE\"")
	if !ok || !end {
		t.Fatalf("the runbook has no command with %q", start)
	}
	state := h.ha.localStatePath()
	out, err := exec.Command(jq, start+filter, state).Output()
	must(t, err)
	must(t, os.WriteFile(state, out, 0o600))
	must(t, h.ha.db.Close())
	reopenTestHub(t, h)
}

// reopenTestHub restarts the hub with the files as they are now.
func reopenTestHub(t *testing.T, h *testHAHub) {
	t.Helper()
	db, err := openDB(filepath.Join(h.dir, "herd.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	h.ha.db = db
	restartTestHub(h)
	must(t, h.ha.ArbitrateLeaseOnce(t.Context()))
}

func TestHAStandbyGoneForGood(t *testing.T) {
	for _, c := range []struct {
		name, action, fail string
		fetch              bool // the data from the standby
	}{
		{"before it took over", "drill", "/api/ha/sync/push", false},
		{"after it took over", "", "", true},
		{"after it took over, disk lost", "", "", false},
		{"while the primary was off", "restart", "", false},
		{"during the failback", "failback", "/api/ha/sync/snapshot", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeysRig(t)
			writeTestFile(t, r.primary.dir, "router/memory/note.md", []byte("before"))
			r.sync(t)
			gone := false
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				gone = gone || c.fail != "" && req.URL.Path == c.fail
				if gone {
					http.Error(w, "", http.StatusBadGateway)
				}
				return gone
			}
			if c.action != "drill" && c.action != "restart" {
				failed := c.fail
				c.fail = ""
				r.failover(t, "drill")
				if code, _ := r.standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "later", "val": "on the standby"}); code != http.StatusOK {
					t.Fatal(code)
				}
				c.fail = failed
			}
			if c.action == "restart" {
				gone = true
				restartTestHub(r.primary)
				if err := r.primary.ha.ArbitrateLeaseOnce(t.Context()); err == nil {
					t.Fatal("started without the standby")
				}
			} else if c.action != "" {
				if code, body := r.tryFailover(t, c.action); code == http.StatusOK {
					t.Fatalf("went through: %s", body)
				}
			}
			gone = true
			last := r.standby.ha.cfg.Lease.Epoch
			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatal("the primary takes writes without the standby")
			}

			if c.fetch {
				must(t, r.primary.ha.db.Close())
				for _, name := range []string{"herd.db", "herd.db-wal", "herd.db-shm", "router", "uploads", haRouterBaseName, haRouterPublishedName, haRouterIntentName} {
					from, to := filepath.Join(r.standby.dir, name), filepath.Join(r.primary.dir, name)
					must(t, os.RemoveAll(to))
					if _, err := os.Stat(from); err == nil {
						must(t, exec.Command("cp", "-R", from, to).Run())
					}
				}
			}
			runbookJQ(t, r.primary, "\n  .active_warm_id")

			p := r.primary.ha
			if st := p.Status(); !p.AcceptsBusinessWrites() || p.cfg.Lease.Epoch <= last || len(p.cfg.WarmStandbys) > 0 || st.Failover.State != "idle" || st.Router.ReadOnly {
				t.Fatalf("takes writes: %v, epoch %d after %d, %+v", p.AcceptsBusinessWrites(), p.cfg.Lease.Epoch, last, st)
			}
			if !takesWrites(t, r.primary) {
				t.Fatal("a write is refused")
			}
			var later string
			_ = p.db.QueryRow("SELECT v FROM kv WHERE k='later'").Scan(&later)
			if (later != "") != c.fetch {
				t.Fatalf("written on the standby: %q", later)
			}
		})
	}
}
