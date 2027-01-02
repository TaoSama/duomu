package duomu

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

func TestExtDefaultMarketUpgrade(t *testing.T) {
	const other = "example/tools"
	for _, tc := range []struct {
		name   string
		legacy []ExtMarket
		want   int
	}{
		{name: "empty list", legacy: []ExtMarket{}, want: 1},
		{name: "other source", legacy: []ExtMarket{{Repo: other, Ref: "stable"}}, want: 2},
		{name: "manually configured", legacy: []ExtMarket{
			{Repo: strings.ToLower(defaultMarketRepo), Ref: "custom", Name: "Custom", Commit: "saved", Checked: time.Unix(123, 0)},
			{Repo: other, Ref: "stable"},
		}, want: 2},
		{name: "legacy git suffix", legacy: []ExtMarket{
			{Repo: defaultMarketRepo + ".git", Ref: "custom"},
		}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			db, err := openDB(filepath.Join(dir, "herd.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			store := newExtStore(db)
			legacy := string(mustJSON(tc.legacy))
			if err := store.writeKV(marketsKey, legacy); err != nil {
				t.Fatal(err)
			}
			sp, srv := &Super{db: db, st: &State{}}, &Server{}
			h := newExtHost(srv, sp, dir)
			got := h.markets()
			if len(got) != tc.want || indexOfMarket(got, defaultMarketRepo) < 0 {
				t.Fatalf("markets after upgrade: %+v", got)
			}
			if string(mustJSON(got[:len(tc.legacy)])) != legacy {
				t.Fatalf("legacy markets changed: %+v", got)
			}
			if err := h.removeMarket(defaultMarketRepo); err != nil {
				t.Fatal(err)
			}
			restarted := newExtHost(srv, sp, dir)
			if got := restarted.markets(); indexOfMarket(got, defaultMarketRepo) >= 0 {
				t.Fatalf("removed market was restored: %+v", got)
			}
		})
	}
}

func TestExtDefaultMarketAPI(t *testing.T) {
	sp, h, dir := newExtTestHub(t)
	var commits, indexes atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("default market sent an authorization header")
		}
		var body string
		switch r.URL.RequestURI() {
		case "/repos/" + defaultMarketRepo + "/commits/main":
			commits.Add(1)
			body = "abc123"
		case "/" + defaultMarketRepo + "/abc123/" + marketIndexFile:
			indexes.Add(1)
			body = `{"name":"Duomu 扩展市场","extensions":[{"id":"notes","version":"1.0.0","path":"extensions/notes"}]}`
		default:
			t.Errorf("unexpected GitHub request: %s", r.URL)
			http.NotFound(w, r)
			return
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(gh.Close)
	oldAPI, oldRaw := marketAPI, marketRaw
	marketAPI, marketRaw = gh.URL, gh.URL
	t.Cleanup(func() { marketAPI, marketRaw = oldAPI, oldRaw })

	request := newTestMarketRoutes(t, h)
	call := func(method, path, body string, status int) []marketView {
		t.Helper()
		var response struct{ Markets []marketView }
		if err := json.Unmarshal(request(method, path, body, status), &response); err != nil {
			t.Fatal(err)
		}
		return response.Markets
	}
	reqBody := func(fields string) string {
		return `{"repo":"` + defaultMarketRepo + `"` + fields + `}`
	}
	list := call("GET", "", "", 200)
	if len(list) != 1 || list[0].Repo != defaultMarketRepo || list[0].Ref != "main" ||
		list[0].HasToken || list[0].Error != "" || len(list[0].Index) != 1 {
		t.Fatalf("first visit: %+v", list)
	}
	call("GET", "", "", 200)
	call("POST", "/state", reqBody(""), 400)
	call("POST", "/state", reqBody(`,"disabled":true`), 200)
	h.s.setExt(newExtHost(h.s, sp, dir))
	list = call("GET", "?fresh", "", 200)
	if len(list) != 1 || !list[0].Disabled || len(list[0].Index) != 1 {
		t.Fatalf("disabled after restart: %+v", list)
	}
	call("POST", "/install", reqBody(`,"id":"notes"`), 400)
	if commits.Load() != 1 || indexes.Load() != 1 {
		t.Fatalf("cached or disabled market contacted GitHub: %d commit, %d index requests", commits.Load(), indexes.Load())
	}
	list = call("POST", "/state", reqBody(`,"disabled":false`), 200)
	if len(list) != 1 || list[0].Disabled || commits.Load() != 2 || indexes.Load() != 2 {
		t.Fatalf("re-enabled: %+v, %d commit and %d index requests", list, commits.Load(), indexes.Load())
	}
	list = call("POST", "", `{"repo":"`+strings.ToLower(defaultMarketRepo)+`.GIT","ref":"main"}`, 200)
	if len(list) != 1 || list[0].Repo != defaultMarketRepo {
		t.Fatalf("adding .git alias created another source: %+v", list)
	}
	call("POST", "/remove", reqBody(""), 200)
	h.s.setExt(newExtHost(h.s, sp, dir))
	if list := call("GET", "?fresh", "", 200); len(list) != 0 {
		t.Fatalf("removed market was restored: %+v", list)
	}
}

func newTestMarketRoutes(t *testing.T, h *extHost) func(method, path, body string, status int) []byte {
	t.Helper()
	h.s.token = "market-test"
	h.s.web = web.FS
	mux := http.NewServeMux()
	h.s.extRoutes(mux)
	return func(method, path, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/api/ext-markets"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+h.s.token)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, res.Code, status, res.Body.String())
		}
		return res.Body.Bytes()
	}
}

func TestExtMarketRemoveTokenFailure(t *testing.T) {
	_, h, dir := newExtTestHub(t)
	const repo = "example/private"
	if err := h.saveMarkets([]ExtMarket{{Repo: repo}}); err != nil {
		t.Fatal(err)
	}
	if err := h.saveMarketTokens(map[string]string{repo: "fixture"}); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(marketDir(dir), "secrets.json.tmp")
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	request := newTestMarketRoutes(t, h)
	body := `{"repo":"example/private"}`
	if response := request("POST", "/remove", body, 500); !strings.Contains(string(response), "删除市场 Token") {
		t.Fatalf("missing actionable error: %s", response)
	}
	if len(h.markets()) != 1 {
		t.Fatal("source must stay so removal can be retried")
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	request("POST", "/remove", body, 200)
	tokens, err := h.marketTokens()
	if err != nil || len(tokens) != 0 || len(h.markets()) != 0 {
		t.Fatalf("retry should remove the source and its token, got %d tokens, %v", len(tokens), err)
	}
}

func TestExtMarketCorruptConfig(t *testing.T) {
	_, h, _ := newExtTestHub(t)
	const corrupt = `[{"repo":`
	if err := h.store.writeKV(marketsKey, corrupt); err != nil {
		t.Fatal(err)
	}
	request := newTestMarketRoutes(t, h)
	for _, path := range []string{"", "?fresh"} {
		resp := request("GET", path, "", 500)
		for _, hint := range []string{"ext_markets", "备份", "herd.db", "JSON 数组"} {
			if !strings.Contains(string(resp), hint) {
				t.Errorf("missing repair hint %q: %s", hint, resp)
			}
		}
	}
	request("POST", "", `{"repo":"example/tools"}`, 400)
	if raw, err := h.store.readKV(marketsKey); err != nil || raw != corrupt {
		t.Fatalf("corrupt value was overwritten: %q, %v", raw, err)
	}
}

func TestExtDefaultMarketSeededMigration(t *testing.T) {
	openSeeded := func(t *testing.T, legacy []ExtMarket, tokens map[string]string) (string, *Super, *Server) {
		t.Helper()
		dir := t.TempDir()
		db, err := openDB(filepath.Join(dir, "herd.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		})
		store := newExtStore(db)
		if err := store.writeKV(defaultMarketSeedKey, "1"); err != nil {
			t.Fatal(err)
		}
		if err := store.writeKV(marketsKey, string(mustJSON(legacy))); err != nil {
			t.Fatal(err)
		}
		if len(tokens) > 0 {
			if err := writePrivate(filepath.Join(marketDir(dir), "secrets.json"), tokens); err != nil {
				t.Fatal(err)
			}
		}
		return dir, &Super{db: db, st: &State{}}, &Server{}
	}

	t.Run("migrates seeded legacy default, preserves tokens, other markets, and installed association", func(t *testing.T) {
		const other = "example/private"
		dir, sp, srv := openSeeded(t, []ExtMarket{
			{Repo: legacyDefaultMarketRepo, Ref: "main", Name: "Collie 扩展市场"},
			{Repo: other, Ref: "stable", Name: "Private"},
		}, map[string]string{
			legacyDefaultMarketRepo: "tok-default",
			other:                   "tok-other",
		})
		pkgDir := filepath.Join(marketPackagesDir(dir), "notes", "1.0.0")
		if err := os.MkdirAll(filepath.Join(pkgDir, "bin"), 0o700); err != nil {
			t.Fatal(err)
		}
		const manifest = `{"manifest_version":1,"id":"notes","name":"Notes","version":"1.0.0","description":"d","engines":{"collie_protocol":1},"runtime":{"command":"bin/run"},"contributes":{"connector":{"id":"notes","capabilities":["status","inbox_items"]}}}`
		if err := os.WriteFile(filepath.Join(pkgDir, "collie-extension.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pkgDir, "bin", "run"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		files, err := hashFiles(pkgDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := writePrivate(filepath.Join(pkgDir, ".market.json"), ExtMarketRef{
			Repo:   legacyDefaultMarketRepo,
			Commit: "oldsha",
			Path:   "extensions/notes",
			Files:  files,
		}); err != nil {
			t.Fatal(err)
		}

		h := newExtHost(srv, sp, dir)
		srv.setExt(h)
		got := h.markets()
		if len(got) != 2 {
			t.Fatalf("markets after migration: %+v", got)
		}
		if got[0].Repo != defaultMarketRepo || got[0].Name != defaultMarketName || got[0].Ref != "main" {
			t.Fatalf("migrated default market: %+v", got[0])
		}
		if got[1].Repo != other || got[1].Ref != "stable" || got[1].Name != "Private" {
			t.Fatalf("other market changed: %+v", got[1])
		}
		if !defaultMarketNeedsIndex(got) {
			t.Fatalf("migrated default market should need initial index refresh: %+v", got[0])
		}
		toks, err := h.marketTokens()
		if err != nil {
			t.Fatal(err)
		}
		if toks[defaultMarketRepo] != "tok-default" || toks[other] != "tok-other" || toks[legacyDefaultMarketRepo] != "" {
			t.Fatalf("migrated tokens: %+v", toks)
		}

		var commits, indexes atomic.Int32
		gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-default" {
				t.Errorf("expected migrated token header, got %q", r.Header.Get("Authorization"))
			}
			switch r.URL.RequestURI() {
			case "/repos/" + defaultMarketRepo + "/commits/main":
				commits.Add(1)
				_, _ = io.WriteString(w, "newsha1")
			case "/repos/" + defaultMarketRepo + "/contents/" + marketIndexFile + "?ref=newsha1":
				indexes.Add(1)
				_, _ = io.WriteString(w, `{"name":"Duomu 扩展市场","extensions":[{"id":"notes","version":"1.0.0","path":"extensions/notes"}]}`)
			default:
				t.Errorf("unexpected GitHub request: %s", r.URL)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(gh.Close)
		oldAPI, oldRaw := marketAPI, marketRaw
		marketAPI, marketRaw = gh.URL, gh.URL
		t.Cleanup(func() { marketAPI, marketRaw = oldAPI, oldRaw })

		request := newTestMarketRoutes(t, h)
		var resp struct{ Markets []marketView }
		if err := json.Unmarshal(request("GET", "", "", 200), &resp); err != nil {
			t.Fatal(err)
		}
		if commits.Load() != 1 || indexes.Load() != 1 {
			t.Fatalf("initial refresh did not target migrated repo: commits=%d indexes=%d", commits.Load(), indexes.Load())
		}
		if len(resp.Markets) != 2 || resp.Markets[0].Repo != defaultMarketRepo ||
			!resp.Markets[0].HasToken || resp.Markets[0].Installed["notes"] != "1.0.0" {
			t.Fatalf("marketViews after migration: %+v", resp.Markets)
		}

		// Second startup is a strict no-op.
		restarted := newExtHost(srv, sp, dir)
		if again := restarted.markets(); len(again) != 2 || again[0].Repo != defaultMarketRepo || again[0].Commit != "newsha1" {
			t.Fatalf("restarted markets drifted: %+v", again)
		}
	})

	t.Run("preserves custom name, ref, disabled state, and cached check time", func(t *testing.T) {
		checked := time.Unix(1700000000, 0).UTC()
		dir, sp, srv := openSeeded(t, []ExtMarket{
			{Repo: strings.ToLower(legacyDefaultMarketRepo) + ".git", Ref: "beta", Name: "自定义名称", Disabled: true, Commit: "abc", Checked: checked},
		}, nil)
		h := newExtHost(srv, sp, dir)
		got := h.markets()
		if len(got) != 1 || got[0].Repo != defaultMarketRepo || got[0].Ref != "beta" ||
			got[0].Name != "自定义名称" || !got[0].Disabled || got[0].Commit != "abc" || !got[0].Checked.Equal(checked) {
			t.Fatalf("unexpected custom legacy migration: %+v", got)
		}
		if defaultMarketNeedsIndex(got) {
			t.Fatalf("disabled/checked market should not trigger initial refresh: %+v", got[0])
		}
	})

	t.Run("does not restore removed default market", func(t *testing.T) {
		dir, sp, srv := openSeeded(t, []ExtMarket{{Repo: "example/tools", Ref: "main"}}, nil)
		h := newExtHost(srv, sp, dir)
		if got := h.markets(); len(got) != 1 || got[0].Repo != "example/tools" {
			t.Fatalf("removed default market was restored: %+v", got)
		}
		if got := newExtHost(srv, sp, dir).markets(); len(got) != 1 || got[0].Repo != "example/tools" {
			t.Fatalf("removed default market was restored on restart: %+v", got)
		}
	})

	t.Run("avoids duplicating when both legacy and new repos exist", func(t *testing.T) {
		dir, sp, srv := openSeeded(t, []ExtMarket{
			{Repo: defaultMarketRepo, Ref: "main", Name: defaultMarketName},
			{Repo: legacyDefaultMarketRepo, Ref: "old", Name: "Collie 扩展市场"},
		}, nil)
		h := newExtHost(srv, sp, dir)
		got := h.markets()
		if len(got) != 2 || got[0].Repo != defaultMarketRepo || got[1].Repo != legacyDefaultMarketRepo {
			t.Fatalf("unexpected dual-entry migration: %+v", got)
		}
	})

	t.Run("rolls back migration on token save failure and retries cleanly", func(t *testing.T) {
		dir, sp, srv := openSeeded(t, []ExtMarket{
			{Repo: legacyDefaultMarketRepo, Ref: "main", Name: "Collie 扩展市场"},
		}, map[string]string{
			legacyDefaultMarketRepo: "tok-retry",
		})
		blocker := filepath.Join(marketDir(dir), "secrets.json.tmp")
		if err := os.Mkdir(blocker, 0o700); err != nil {
			t.Fatal(err)
		}
		h := newExtHost(srv, sp, dir)
		if got := h.markets(); len(got) != 1 || got[0].Repo != legacyDefaultMarketRepo {
			t.Fatalf("DB migrated despite token save failure: %+v", got)
		}
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		h2 := newExtHost(srv, sp, dir)
		if got := h2.markets(); len(got) != 1 || got[0].Repo != defaultMarketRepo || got[0].Name != defaultMarketName {
			t.Fatalf("retry did not migrate default market: %+v", got)
		}
		toks, err := h2.marketTokens()
		if err != nil || toks[defaultMarketRepo] != "tok-retry" || toks[legacyDefaultMarketRepo] != "" {
			t.Fatalf("retry did not migrate token cleanly: %+v, %v", toks, err)
		}
	})
}
