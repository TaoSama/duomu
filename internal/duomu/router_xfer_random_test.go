package duomu

import (
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Use real merges, SQLite checkpoints, handlers, and filesystem publication.
// A synchronous transport makes the precise request/response cut reproducible.
func TestRouterV2RandomRestarts(t *testing.T) {
	for _, seed := range []int64{91775, 92099, 122912, 314159} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { testRouterRandomRestarts(t, seed) })
	}
}

func testRouterRandomRestarts(t *testing.T, seed int64) {
	const rounds = 2048
	rng := rand.New(rand.NewSource(seed))
	sp, h, n := remoteRig(t)
	t.Setenv("DUOMU_HOME", filepath.Dir(n))
	machine := sp.s.herdr.remote["mac"]
	node := &Server{node: true}
	cut, step, interrupts, switches := 0, 0, 0, 0
	loseAck := false
	offline := 0
	machine.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		w := httptest.NewRecorder()
		step++
		if step != cut {
			switch {
			case strings.HasPrefix(r.URL.Path, routerV2Path):
				node.routerTransferRequest(w, r)
			case r.Method == "GET":
				node.getRouterFiles(w, r)
			default:
				node.putRouterFiles(w, r)
			}
			step++
		}
		if step == cut || (loseAck && r.URL.Path == routerV2Path+"commit" && w.Code == http.StatusOK) {
			interrupts++
			w = httptest.NewRecorder()
			http.Error(w, "interrupted", http.StatusConflict)
		}
		return w.Result(), nil
	})
	machine.routerV2 = true
	// Start with a real first contact. Lose a request or its response
	// between manifest and publication, then recover using only durable state.
	index := routerTaskIndexPath
	if rng.Intn(2) == 0 {
		index = "memory/tasks/INDEX.md"
	}
	routerCommitFile(t, h+"/"+routerTaskIndexPath, taskIndexHeader)
	routerCommitFile(t, n+"/"+index, "handwritten")
	routerCommitFile(t, h+"/initial", "created")
	cut = 3 + rng.Intn(8) // GET chunk, prepare, PUT chunk or commit
	if err := sp.syncRouter(t.Context()); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("cut=%d err=%v", cut, err)
	}
	sp.rsync = routerSync{}
	node = &Server{node: true}
	cut = 0
	routerCommitOK(t, sp.syncRouter(t.Context()))
	for _, dir := range []string{h, n} {
		routerCommitWant(t, dir+"/"+index, "handwritten")
		routerCommitWant(t, dir+"/initial", "created")
	}
	paths := []string{"/a", "/b", "/c", "/d", "/e"}
	want := map[string]string{}
	for round := range rounds {
		loseAck = round%32 == 1
		v2 := loseAck || rng.Intn(4) != 0
		machine.routerV2 = v2
		edits := 1 + rng.Intn(len(paths))
		for _, i := range rng.Perm(len(paths))[:edits] {
			p := paths[i]
			dir := []string{h, n}[rng.Intn(2)]
			if want[p] != "" && rng.Intn(3) == 0 {
				routerCommitOK(t, os.Remove(dir+p))
				delete(want, p)
				continue
			}
			want[p] = fmt.Sprintf("version %d %s", round, p)
			routerCommitFile(t, dir+p, want[p])
			skew := time.Unix(1700000000+rng.Int63n(63072000), 0)
			routerCommitOK(t, os.Chtimes(dir+p, skew, skew))
		}
		// Inject genuine two-sided conflicts into V2 rounds, including
		// interrupted transfers. V1 only knows the timestamp winner.
		var saved string
		if v2 && round%32 == 0 {
			winner, loser := h, n
			if rng.Intn(2) == 0 {
				winner, loser = n, h
			}
			saved = fmt.Sprintf("skewed edit %d", round)
			want["/a"] = fmt.Sprintf("timestamp winner %d", round)
			routerCommitFile(t, winner+"/a", want["/a"])
			routerCommitFile(t, loser+"/a", saved)
			past := time.Unix(1, 0)
			routerCommitOK(t, os.Chtimes(loser+"/a", past, past))
		}
		step, cut = 0, 1+rng.Intn(2*(edits+3))
		var targets []string
		if loseAck {
			cut = 0
			for _, i := range rng.Perm(len(paths))[:2] {
				p := paths[i]
				targets = append(targets, p)
				want[p] = fmt.Sprintf("published %d %s", round, p)
				routerCommitFile(t, h+p, want[p])
			}
		}
		err := sp.syncRouter(t.Context())
		if err != nil && !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("round %d: %v", round, err)
		}
		// Simulate a restart from persistent state only, sometimes into V1.
		sp.rsync = routerSync{}
		node = &Server{node: true}
		cut = 0
		machine.routerV2 = saved != "" || loseAck || rng.Intn(2) == 0
		if loseAck {
			if err == nil {
				t.Fatal("expected lost commit response")
			}
			loseAck = false
			for _, p := range targets {
				routerCommitWant(t, n+p, want[p])
			}
			// The receiver can edit or delete already published files before
			// reconciliation, even when its clock is behind the sender's.
			edit, remove := targets[0], targets[1]
			want[edit] = fmt.Sprintf("offline %d", round)
			routerCommitFile(t, n+edit, want[edit])
			past := time.Unix(1+rng.Int63n(100000), 0)
			routerCommitOK(t, os.Chtimes(n+edit, past, past))
			routerCommitOK(t, os.Remove(n+remove))
			delete(want, remove)
			offline++
		}
		if machine.routerV2 != v2 {
			switches++
		}
		if err := sp.syncRouter(t.Context()); err != nil {
			t.Fatalf("restart round %d: %v", round, err)
		}
		if saved != "" {
			sha := hashOf(routerFile{Data: []byte(saved)}, true)
			routerCommitWant(t, filepath.Join(filepath.Dir(h), "router-conflicts", sha+".conflict"), saved)
		}
		for _, dir := range []string{h, n} {
			for _, p := range paths {
				b, err := os.ReadFile(dir + p)
				if (want[p] == "" && !os.IsNotExist(err)) || (want[p] != "" && (err != nil || string(b) != want[p])) {
					t.Fatalf("seed %d round %d path %s got %q err=%v want %q", seed, round, dir+p, b, err, want[p])
				}
			}
		}
	}
	t.Logf("seed=%d rounds=%d interruptions=%d switches=%d offline=%d", seed, rounds, interrupts, switches, offline)
}
