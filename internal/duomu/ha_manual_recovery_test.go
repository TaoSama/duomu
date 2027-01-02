package duomu

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	h.ha.releaseLiveFile()
	db, err := openDB(filepath.Join(h.dir, "herd.db"))
	must(t, err)
	t.Cleanup(func() { _ = db.Close() })
	h.ha.db = db
	restartTestHub(h)
	must(t, h.ha.ArbitrateLeaseOnce(t.Context()))
}

// runbookShell runs the commands of the runbook from start to the end of
// their block, with KEEP for the copies and DATA for the primary.
func runbookShell(t *testing.T, keep, data, start string) string {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	doc, err := os.ReadFile("../../docs/runbook/ha-router.md")
	must(t, err)
	_, rest, ok := strings.Cut(string(doc), "\n"+start)
	rest, _, end := strings.Cut(rest, "\n```")
	if !ok || !end {
		t.Fatalf("the runbook has no commands from %q", start)
	}
	cmd := exec.Command("bash", "-c", start+rest)
	cmd.Env = append(os.Environ(), "KEEP="+keep, "DATA="+data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func TestHAStandbyGoneForGood(t *testing.T) {
	const (
		promote = "/api/ha/promote"
		demote  = "/api/ha/demote"
		data    = "the last data"
	)
	for _, c := range []struct {
		name, action, fail string
		arrives            bool   // the failing request has been done
		data               string // which is newer
	}{
		{"before it took over", "drill", data, false, "主服"},
		{"promotion lost", "drill", promote, false, "主服"},
		{"promotion broken off", "drill", promote + " unsaved", false, "主服"},
		{"promotion done, answer lost", "drill", promote, true, "备站"},
		{"after it took over", "", "", false, "备站"},
		{"after it took over, state lost", "", "", false, "备站"},
		{"after it took over, disk lost", "", "", false, ""},
		{"while the primary was off", "restart", "", false, "主服"},
		{"took over while the primary was off", "takeover", "", false, "备站"},
		{"failback, demotion lost", "failback", demote, false, "备站"},
		{"failback, demoted and not fetched", "failback", demote, true, "备站"},
		{"failback, half fetched", "failback", data, false, "备站"},
		{"failback, installed", "failback", "installed", false, "主服"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeysRig(t)
			writeTestFile(t, r.primary.dir, "router/memory/note.md", []byte("before"))
			says := func(h *testHAHub, id string, at int) {
				_, err := h.ha.db.Exec("INSERT INTO entries(id,n,at,thread,data) VALUES(?,?,?,'main','{}')", id, at, at)
				must(t, err)
			}
			writeTestFile(t, r.primary.dir, "router/memory/old.md", []byte("deleted before"))
			writeTestFile(t, r.primary.dir, "router/memory/done.md", []byte("deleted on the standby"))
			says(r.primary, "e1", 1000)
			r.sync(t)
			must(t, os.Remove(filepath.Join(r.primary.dir, "router/memory/old.md")))
			r.sync(t)
			later := func() { // the standby writes
				if code, _ := r.standby.doJSON(t, http.MethodPost, "/api/test/biz-write", map[string]any{"key": "later", "val": "on the standby"}); code != http.StatusOK {
					t.Fatal(code)
				}
				says(r.standby, "e2", 2000)
				must(t, os.Remove(filepath.Join(r.standby.dir, "router/memory/done.md")))
			}
			gone, broken := false, ""
			r.answer = func(w http.ResponseWriter, req *http.Request) bool {
				if fail, unsaved := strings.CutSuffix(broken, " unsaved"); !gone && fail != "" && (req.URL.Path == fail || fail == data && sendsLastData(req)) {
					gone = true
					held := holdRequest(t, req)
					if unsaved {
						path := r.standby.ha.localStatePath()
						must(t, os.Rename(path, path+".aside"))
						must(t, os.Mkdir(path, 0o700))
						held.deliver(r.standby)
						must(t, os.Remove(path))
						must(t, os.Rename(path+".aside", path))
					} else if c.arrives {
						held.deliver(r.standby)
					}
				}
				if gone {
					http.Error(w, "", http.StatusBadGateway)
				}
				return gone
			}
			if c.action == "failback" || c.action == "" {
				r.failover(t, "drill")
				later()
			}
			broken = c.fail
			switch c.action {
			case "":
			case "takeover":
				gone = true
				passTime(r.standby, haClaimQuiet+time.Second)
				if code, body := r.takeOver(t); code != http.StatusOK {
					t.Fatalf("%d %v", code, body)
				}
				later()
				fallthrough
			case "restart":
				gone = true
				restartTestHub(r.primary)
				if err := r.primary.ha.ArbitrateLeaseOnce(t.Context()); err == nil {
					t.Fatal("started without the standby")
				}
			default:
				if c.fail == "installed" { // the primary stops right after it has saved that
					r.failover(t, "failback")
					editState(t, r.primary, func(state map[string]any) {
						state["role"] = "fenced"
						state["pending"] = map[string]any{"action": "failback", "stage": "failback_installed", "epoch": 3}
					})
					break
				}
				if code, body := r.tryFailover(t, c.action); code == http.StatusOK {
					t.Fatalf("went through: %s", body)
				}
				if c.action == "drill" && c.data == "备站" {
					later()
				}
			}
			gone = true
			last := r.standby.ha.cfg.Lease.Epoch
			if r.primary.ha.AcceptsBusinessWrites() {
				t.Fatal("the primary takes writes without the standby")
			}

			must(t, r.primary.ha.db.Close())
			keep := t.TempDir()
			must(t, exec.Command("cp", "-a", r.primary.dir, filepath.Join(keep, "primary")).Run())
			if c.data == "" {
				must(t, os.Mkdir(filepath.Join(keep, "standby"), 0o700))
			} else {
				must(t, exec.Command("cp", "-a", r.standby.dir, filepath.Join(keep, "standby")).Run())
			}
			if c.data != "" {
				if strings.Contains(c.name, "state lost") {
					must(t, os.WriteFile(r.primary.ha.localStatePath(), []byte(`{"version": 2}`), 0o600))
				} else if got := runbookShell(t, keep, "", "jq -n -r --slurpfile p"); !strings.Contains(got, "\n用"+c.data+"的数据") {
					t.Fatalf("want the data of %s: %s", c.data, got)
				}
				entries := strings.Split(runbookShell(t, keep, "", "python3 - "), "\n")
				if !strings.Contains(entries[0], "/primary ok ") || !strings.Contains(entries[1], "/standby ok ") {
					t.Fatalf("%q", entries)
				}
				if c.data == "备站" && (!strings.Contains(entries[0], "ok 1 条") || !strings.Contains(entries[1], "ok 2 条")) {
					t.Fatalf("%q", entries)
				}
			}
			if c.data == "备站" {
				runbookShell(t, keep, r.primary.dir, `mkdir "$KEEP/primary-replaced"`)
			}
			runbookShell(t, keep, r.primary.dir, `STATE="$DATA/`)
			reopenTestHub(t, r.primary)

			p := r.primary.ha
			if st := p.Status(); !p.AcceptsBusinessWrites() || p.cfg.Lease.Epoch <= last || len(p.cfg.WarmStandbys) > 0 || st.Failover.State != "idle" || st.Router.ReadOnly {
				t.Fatalf("takes writes: %v, epoch %d after %d, %+v", p.AcceptsBusinessWrites(), p.cfg.Lease.Epoch, last, st)
			}
			if !takesWrites(t, r.primary) {
				t.Fatal("a write is refused")
			}
			var kept int
			must(t, p.db.QueryRow("SELECT count(*) FROM entries").Scan(&kept))
			want := 1
			if c.data == "备站" || c.fail == "installed" {
				want = 2
			}
			if kept != want {
				t.Fatalf("%d entries, want %d", kept, want)
			}

			// With another standby it goes on as usual.
			r.answer = nil
			next := newTestHAHub(t, "standby-b", "b-tok", HAOptions{Standby: true, PrimaryURL: r.primary.ts.URL, PeerToken: "peer"})
			if code, body := r.primary.doJSON(t, http.MethodPost, "/api/ha/warm", map[string]any{"name": "standby-b", "url": next.ts.URL, "enable": true}); code != http.StatusOK {
				t.Fatalf("%d %v", code, body)
			}
			r.failover(t, "drill")
			r.failover(t, "failback")
			if _, err := os.Stat(filepath.Join(r.primary.dir, "router/memory/done.md")); (err == nil) != (want == 1) {
				t.Fatalf("the file deleted on the standby: %v", err)
			}
		})
	}
}
