package duomu

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	upgradeDedupToken    = "upgrade_dedup_tok"
	upgradeDedupSession  = "aaaaaaaa-1111-4111-8111-000000000401"
	upgradeDedupSession2 = "aaaaaaaa-1111-4111-8111-000000000402"
)

// writeUpgradeDedupSession writes a conversation whose turns have the given
// texts and the same timestamp.
func writeUpgradeDedupSession(t *testing.T, home, session string, texts ...string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "projects", "-proj-upgrade")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, text := range texts {
		fmt.Fprintf(&b, `{"type":"user","timestamp":"2026-06-05T12:00:00Z","message":{"role":"user","content":"%s %s"}}`+"\n", upgradeDedupToken, text)
	}
	if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// searchDuringUpgrade searches two nodes with the same conversations. One of
// them, named upgrading, still has its rows from before turn fingerprints when
// it returns its hits, and upgrades them before it lists its turn keys. change
// edits its files just before that upgrade.
func searchDuringUpgrade(t *testing.T, upgrading string, write func(home string), change func(home string)) (during, after sessionSearchResponse) {
	t.Helper()
	hubSrv, _, hubHTTP := newR1TestHub(t)
	const steady = "m-upgrade-m"
	tokUp := addR1TestMachine(hubSrv, upgrading, "node-upgrading", "tok-upgrading")
	tokSteady := addR1TestMachine(hubSrv, steady, "node-steady", "tok-steady")
	homeUp, homeSteady := t.TempDir(), t.TempDir()
	write(homeUp)
	write(homeSteady)

	var node *Server
	var upgrade func()
	node, stop := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, upgrading, "node-upgrading", tokUp, homeUp, nil, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nodeSessionSearchPath {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				if bytes.Contains(raw, []byte(`"keys_only":true`)) {
					upgrade()
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	defer stop()
	_, stopSteady := startRealSearchNode(t, hubHTTP.URL, steady, "node-steady", tokSteady, homeSteady, nil)
	defer stopSteady()
	waitMachineSearchReady(t, hubSrv, upgrading)
	waitMachineSearchReady(t, hubSrv, steady)

	// Every index pass takes this lock, also the one a search starts by itself.
	idx := node.getSessionIndexer()
	idx.mu.Lock()
	unlock := sync.OnceFunc(idx.mu.Unlock)
	defer unlock()
	upgraded := false
	upgrade = sync.OnceFunc(func() {
		if change != nil {
			change(homeUp)
			idx.candCacheMu.Lock()
			idx.candCacheAt = time.Time{}
			idx.candCacheMu.Unlock()
		}
		unlock()
		node.runSessionSearchIndexPass(2*time.Second, false)
		upgraded = true
	})
	if _, err := node.sessionSearchDB.Exec(`UPDATE search_docs SET route_json=json_remove(route_json,'$.msg_ts','$.turn_fp'), hash='before-fingerprints-'||doc_id WHERE kind='session_turn'`); err != nil {
		t.Fatal(err)
	}
	if _, err := node.sessionSearchDB.Exec(`UPDATE search_session_state SET turn_id_ver=0`); err != nil {
		t.Fatal(err)
	}
	idx.invalidateStatsCache()

	search := func() sessionSearchResponse {
		t.Helper()
		res, err := hubSrv.SearchSessions(context.Background(), sessionSearchRequest{Query: upgradeDedupToken, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if c := res.Coverage; c.OfflineMachines+c.TimedOutMachines+c.FailedMachines > 0 {
			t.Fatalf("a node did not answer: %+v", res.Coverage)
		}
		return res
	}
	during = search()
	if !upgraded {
		t.Fatal("the search did not ask for turn keys")
	}
	var old int
	if err := node.sessionSearchDB.QueryRow(`SELECT count(*) FROM search_docs WHERE kind='session_turn' AND coalesce(json_extract(route_json,'$.turn_fp'),'')=''`).Scan(&old); err != nil || old != 0 {
		t.Fatalf("%d rows were not upgraded, error %v", old, err)
	}
	return during, search()
}

// upgradingNodes are the names that put the upgrading node before and after the
// steady one, so that its copy is once the one shown and once the one hidden.
var upgradingNodes = []string{"m-upgrade-a", "m-upgrade-z"}

func checkUpgradeDedupHits(t *testing.T, when string, res sessionSearchResponse, want ...string) {
	t.Helper()
	var got []string
	for _, h := range res.Results {
		got = append(got, fmt.Sprintf("%s#%d", h.Session, h.Turn))
	}
	slices.Sort(got)
	if !slices.Equal(got, want) || res.Total != len(want) {
		t.Errorf("%s the upgrade: hits %v, total %d, want %v", when, got, res.Total, want)
	}
}

func TestSearchDuringIndexUpgradeShowsATurnOnce(t *testing.T) {
	for _, upgrading := range upgradingNodes {
		t.Run(upgrading, func(t *testing.T) {
			during, after := searchDuringUpgrade(t, upgrading, func(home string) {
				writeUpgradeDedupSession(t, home, upgradeDedupSession, "one turn")
			}, nil)
			checkUpgradeDedupHits(t, "during", during, upgradeDedupSession+"#1")
			checkUpgradeDedupHits(t, "after", after, upgradeDedupSession+"#1")
		})
	}
}

// The same text at the same time, in two conversations and twice in one of them.
func TestSearchDuringIndexUpgradeKeepsConversationsApart(t *testing.T) {
	want := []string{upgradeDedupSession + "#1", upgradeDedupSession2 + "#1", upgradeDedupSession2 + "#2"}
	for _, upgrading := range upgradingNodes {
		t.Run(upgrading, func(t *testing.T) {
			during, after := searchDuringUpgrade(t, upgrading, func(home string) {
				writeUpgradeDedupSession(t, home, upgradeDedupSession, "same text")
				writeUpgradeDedupSession(t, home, upgradeDedupSession2, "same text", "same text")
			}, nil)
			checkUpgradeDedupHits(t, "during", during, want...)
			checkUpgradeDedupHits(t, "after", after, want...)
		})
	}
}

// A turn that is still being written differs between the two copies. Both
// versions are shown, during the upgrade as after it: neither hides the other.
func TestSearchDuringIndexUpgradeKeepsGrowingTurn(t *testing.T) {
	long := strings.Repeat("x", searchSessionTurnMaxBodyBytes)
	for name, text := range map[string]string{"within the indexed text": "still writing", "past the indexed text": long} {
		for _, upgrading := range upgradingNodes {
			t.Run(name+"/"+upgrading, func(t *testing.T) {
				during, after := searchDuringUpgrade(t, upgrading, func(home string) {
					writeUpgradeDedupSession(t, home, upgradeDedupSession, text)
				}, func(home string) {
					writeUpgradeDedupSession(t, home, upgradeDedupSession, text+" and more")
				})
				for when, res := range map[string]sessionSearchResponse{"during": during, "after": after} {
					checkUpgradeDedupHits(t, when, res, upgradeDedupSession+"#1", upgradeDedupSession+"#1")
					if len(res.Results) == 2 && res.Results[0].Machine == res.Results[1].Machine {
						t.Errorf("%s the upgrade: both hits come from %s", when, res.Results[0].Machine)
					}
				}
			})
		}
	}
}

func TestSourceTurnKeysAnswerKey(t *testing.T) {
	key := func(session, body string, ts int64, full string) string {
		fp := ""
		if full != "" {
			fp = turnContentFingerprint("user", "", "", full)
		}
		return canonicalTurnKey("claude", session, "", TranscriptLoc{}, ts, 1, "user", "", body, fp)
	}
	const ts = 1780660800000
	old, oldTS := key("s1", "text", 0, ""), key("s1", "text", ts, "")
	full, other := key("s1", "text", ts, "text and one end"), key("s1", "text", ts, "text and another end")
	for _, c := range []struct {
		name    string
		answer  []string
		hits    []string
		want    []string
		certain []bool
	}{
		{"old hit, new answer", []string{full}, []string{old}, []string{full}, []bool{true}},
		{"old hit with a time, new answer", []string{full}, []string{oldTS}, []string{full}, []bool{true}},
		{"old hit from another time", []string{key("s1", "text", ts+1, "text")}, []string{oldTS}, []string{oldTS}, []bool{true}},
		{"new hit, old answer", []string{old}, []string{full, full}, []string{old, old}, []bool{true, true}},
		{"listed as it is", []string{old, full}, []string{old, full}, []string{old, full}, []bool{true, true}},
		{"old hit, two turns it could be", []string{full, other}, []string{old}, []string{old}, []bool{false}},
		{"two new hits, one old key", []string{old}, []string{full, other}, []string{old, other}, []bool{true, false}},
		{"two versions of the full text", []string{other}, []string{full}, []string{full}, []bool{true}},
		{"another conversation", []string{key("s2", "text", ts, "text and one end")}, []string{old}, []string{old}, []bool{true}},
		{"the text grew", []string{key("s1", "text and more", ts, "text and more")}, []string{old}, []string{old}, []bool{true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var keys sourceTurnKeys
			for _, a := range c.answer {
				keys.add(parseTurnKey(a))
			}
			for i, h := range c.hits {
				if got, certain := keys.answerKey(h); got != c.want[i] || certain != c.certain[i] {
					t.Errorf("hit %d: key %s certain %v, want %s %v", i, got, certain, c.want[i], c.certain[i])
				}
			}
		})
	}
}

// Two computers hold the same conversation, and its oldest turn was recorded at
// another time on one of them. That one lists its keys from before turn times,
// then upgrades, so only the rest of its hits tell the two turns apart.
func TestSearchUpgradedAfterListingKeysKeepsTurnsOfOtherTimes(t *testing.T) {
	const turns, firstPage, otherTurns = 46, 40, 400
	const upgrading, steady = "m-upgrade-z", "m-upgrade-m"
	oldest := time.Date(2026, 6, 5, 12, 0, 0, 0, time.UTC)
	for _, steadyKeys := range []string{"new", "old with times"} {
		for _, shift := range []time.Duration{0, 5 * time.Millisecond, 5 * time.Second, -5 * time.Minute, 5 * time.Minute} {
			t.Run(steadyKeys+"/"+shift.String(), func(t *testing.T) {
				hubSrv, _, hubHTTP := newR1TestHub(t)
				tokUp := addR1TestMachine(hubSrv, upgrading, "node-upgrading", "tok-upgrading")
				tokSteady := addR1TestMachine(hubSrv, steady, "node-steady", "tok-steady")
				homeUp, homeSteady := t.TempDir(), t.TempDir()
				write := func(home, session, token string, first time.Time, turns int, extra ...string) {
					var b strings.Builder
					line := func(at time.Time, text string) {
						fmt.Fprintf(&b, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"%s %s"}}`+"\n", at.Format("2006-01-02T15:04:05.000Z"), token, text)
					}
					line(first, "turn 01")
					for i := 2; i <= turns; i++ {
						line(oldest.Add(time.Hour+time.Duration(i)*time.Minute), fmt.Sprintf("turn %02d", i))
					}
					for i, text := range extra {
						line(oldest.Add(24*time.Hour+time.Duration(i)*time.Minute), text)
					}
					dir := filepath.Join(home, ".claude", "projects", "-proj-upgrade")
					if err := os.MkdirAll(dir, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, session+".jsonl"), []byte(b.String()), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				// Each side has a turn of its own, or the search leaves out the copy
				// that adds nothing. The steady one has more, so its turns are shown.
				write(homeSteady, upgradeDedupSession, upgradeDedupToken, oldest, turns, "mine", "mine too")
				write(homeUp, upgradeDedupSession, upgradeDedupToken, oldest.Add(shift), turns, "other")
				// The token is rarer here, so these hits score higher. The first page
				// then has to ask this node for more than its first hits.
				write(homeUp, upgradeDedupSession2, "something_else", oldest, otherTurns)

				var node *Server
				unlock := func() {}
				var refills atomic.Int32
				upgrade := sync.OnceFunc(func() {
					unlock()
					node.runSessionSearchIndexPass(2*time.Second, false)
					refills.Store(0)
				})
				node, stop := startRealSearchNodeWithMiddleware(t, hubHTTP.URL, upgrading, "node-upgrading", tokUp, homeUp, nil, func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path != nodeSessionSearchPath {
							next.ServeHTTP(w, r)
							return
						}
						raw, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
						}
						r.Body = io.NopCloser(bytes.NewReader(raw))
						refills.Add(1)
						if !bytes.Contains(raw, []byte(`"keys_only":true`)) {
							next.ServeHTTP(w, r)
							return
						}
						answer := httptest.NewRecorder()
						next.ServeHTTP(answer, r)
						upgrade()
						maps.Copy(w.Header(), answer.Header())
						w.WriteHeader(answer.Code)
						if _, err := w.Write(answer.Body.Bytes()); err != nil {
							t.Error(err)
						}
					})
				})
				defer stop()
				other, stopSteady := startRealSearchNode(t, hubHTTP.URL, steady, "node-steady", tokSteady, homeSteady, nil)
				defer stopSteady()
				waitMachineSearchReady(t, hubSrv, upgrading)
				waitMachineSearchReady(t, hubSrv, steady)

				if steadyKeys != "new" {
					if _, err := other.sessionSearchDB.Exec(`UPDATE search_docs SET route_json=json_remove(route_json,'$.turn_fp') WHERE kind='session_turn'`); err != nil {
						t.Fatal(err)
					}
				}
				// Every index pass takes this lock, also the one a search starts by itself.
				idx := node.getSessionIndexer()
				idx.mu.Lock()
				unlock = sync.OnceFunc(idx.mu.Unlock)
				defer unlock()
				_, err := node.sessionSearchDB.Exec(`UPDATE search_docs SET route_json=json_remove(route_json,'$.msg_ts','$.turn_fp'), hash='before-fingerprints-'||doc_id WHERE kind='session_turn'`)
				if err == nil {
					_, err = node.sessionSearchDB.Exec(`UPDATE search_session_state SET turn_id_ver=0`)
				}
				if err != nil {
					t.Fatal(err)
				}
				idx.invalidateStatsCache()

				got := map[int]int{}
				for cursor, page := "", 1; ; page++ {
					res, err := hubSrv.SearchSessions(t.Context(), sessionSearchRequest{Query: upgradeDedupToken, Limit: firstPage, Cursor: cursor})
					if err != nil {
						t.Fatal(err)
					}
					if c := res.Coverage; c.OfflineMachines+c.TimedOutMachines+c.FailedMachines > 0 || page > 5 {
						t.Fatalf("page %d: %+v", page, c)
					}
					if page == 1 && refills.Load() == 0 {
						t.Fatalf("the first page did not ask the upgraded node for more hits: %+v", res.Coverage)
					}
					for _, h := range res.Results {
						got[h.Turn]++
					}
					if !res.HasMore {
						break
					}
					cursor = res.NextCursor
				}
				for turn := 1; turn <= turns; turn++ {
					want := 1
					if turn == 1 && shift != 0 {
						want = 2
					}
					if got[turn] != want {
						t.Errorf("turn %d is shown %d times, want %d", turn, got[turn], want)
					}
				}
			})
		}
	}
}
