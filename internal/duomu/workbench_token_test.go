package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

const wbFakeToken, wbFakeKey = "FAKE-token", "FAKE-key"

// wbFakeWeb stands in for every site: it notes who was sent a token, or an
// address of another site.
type wbFakeWeb struct {
	mu       sync.Mutex
	sent     []string // "origin token"
	referers []string
	redirect map[string]string // path → where it leads
	fail     error
	cut      error // breaks off the body
}

func (f *wbFakeWeb) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, wbOrigin(r.URL.String())+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	f.referers = append(f.referers, r.Header.Get("Referer"))
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/markdown"}}, Body: io.NopCloser(strings.NewReader("- Trips: 3 items")), Request: r}
	if to := f.redirect[r.URL.Path]; to != "" {
		resp.StatusCode = http.StatusFound
		resp.Header.Set("Location", to)
		return resp, nil
	}
	if f.fail != nil {
		return nil, f.fail
	}
	if f.cut != nil {
		resp.Body = io.NopCloser(iotest.ErrReader(f.cut))
	}
	return resp, nil
}

func (f *wbFakeWeb) take() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := strings.Join(f.sent, "|")
	f.sent, f.referers = nil, nil
	return out
}

func wbSaveFeed(t *testing.T, wb *workbench, feed, share string) WBModule {
	t.Helper()
	m := webModule("books", feed, share)
	if err := wb.save(wbConfig{Groups: []WBGroup{{ID: "fav", Title: "收藏"}}, Modules: []WBModule{m}}, nil); err != nil {
		t.Fatal(err)
	}
	return m
}

// upgradedWorkbench holds a token stored by a version that did not keep its site.
func upgradedWorkbench(t *testing.T, feed string) (*workbench, *wbFakeWeb) {
	t.Helper()
	wb := testWorkbench(t)
	wbSaveFeed(t, wb, feed, wbShareOff)
	if err := os.MkdirAll(wb.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wb.secretsPath(), []byte(`{"books":"`+wbFakeToken+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	web := &wbFakeWeb{}
	forgetTokenBinding(t, wb)
	return restartedWorkbench(wb, web), web
}

// forgetTokenBinding: a hub that has only run older versions.
func forgetTokenBinding(t *testing.T, wb *workbench) {
	t.Helper()
	if _, err := wb.db.Exec(`DELETE FROM kv WHERE k=?`, wbTokenKV); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wb.dir, "tokens-bound")); err != nil {
		t.Fatal(err)
	}
}

func restartedWorkbench(wb *workbench, web *wbFakeWeb) *workbench {
	again := newWorkbench(wb.db, filepath.Dir(wb.dir), wb.router)
	again.client = &http.Client{Transport: web, Timeout: time.Second}
	return again
}

func wbHasToken(t *testing.T, wb *workbench) bool {
	t.Helper()
	_, mods, err := wb.views()
	if err != nil {
		t.Fatal(err)
	}
	return mods[0].HasToken
}

func TestWorkbenchTokenStaysWithItsSite(t *testing.T) {
	const from = "https://a.example.com/feed.md"
	readers := map[string]func(*workbench, WBModule){
		"read":    func(wb *workbench, m WBModule) { wb.read(context.Background(), m) },
		"summary": func(wb *workbench, m WBModule) { wb.homeFeedSummaries(context.Background(), []WBModule{m}) },
	}
	for name, read := range readers {
		for _, c := range []struct{ name, to, site, token string }{
			{"unchanged", from, "https://a.example.com:443", wbFakeToken},
			{"path and query", "https://a.example.com/v2/feed.md?days=7", "https://a.example.com:443", wbFakeToken},
			{"port written out", "https://A.example.com:443/feed.md", "https://a.example.com:443", wbFakeToken},
			{"host", "https://b.example.com/feed.md", "https://b.example.com:443", ""},
			{"subdomain", "https://x.a.example.com/feed.md", "https://x.a.example.com:443", ""},
			{"port", "https://a.example.com:8443/feed.md", "https://a.example.com:8443", ""},
			{"scheme", "http://a.example.com/feed.md", "http://a.example.com:80", ""},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				wb, web := upgradedWorkbench(t, from)
				m := wbSaveFeed(t, wb, c.to, wbShareRead)
				read(wb, m)
				if got := web.take(); got != c.site+" "+c.token {
					t.Fatalf("sent %q, want %q", got, c.site+" "+c.token)
				}
				if wbHasToken(t, wb) != (c.token != "") {
					t.Fatal("the page says otherwise about the token")
				}
				if c.token != "" {
					return
				}
				// Going back does not revive it, a new one works.
				read(wb, wbSaveFeed(t, wb, from, wbShareRead))
				if got := web.take(); got != "https://a.example.com:443 " {
					t.Fatalf("back on the first site: sent %q", got)
				}
				m = wbSaveFeed(t, wb, c.to, wbShareRead)
				if err := wb.setToken("books", "renewed"); err != nil {
					t.Fatal(err)
				}
				read(wb, m)
				if got := web.take(); got != c.site+" renewed" {
					t.Fatalf("with a new token: sent %q", got)
				}
			})
		}
	}

	t.Run("a read already under way", func(t *testing.T) {
		wb, web := upgradedWorkbench(t, from)
		old, _ := wb.module("books")
		wbSaveFeed(t, wb, "https://b.example.com/feed.md", wbShareRead)
		if err := wb.setToken("books", "renewed"); err != nil {
			t.Fatal(err)
		}
		if _, err := wb.read(context.Background(), old); err == nil {
			t.Fatal("read an address the module no longer has")
		}
		if got := web.take(); strings.Contains(got, "renewed") {
			t.Fatalf("the old site got the new token: %q", got)
		}
	})

	t.Run("a token set before there is an address", func(t *testing.T) {
		wb, web := upgradedWorkbench(t, "")
		read := wbSaveFeed(t, wb, from, wbShareRead)
		wb.read(context.Background(), read)
		if got := web.take(); got != "https://a.example.com:443 "+wbFakeToken {
			t.Fatalf("sent %q", got)
		}
	})
}

// The old token cannot be deleted from its file: it is out of use all the
// same, and goes as soon as the file can be written.
func TestWorkbenchTokenDeletionIsRetried(t *testing.T) {
	const from, to = "https://a.example.com/feed.md", "https://b.example.com/feed.md"
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			wb, web := upgradedWorkbench(t, from)
			again := func() {
				if restart {
					wb = restartedWorkbench(wb, web)
				}
			}
			stored := func() string {
				b, err := os.ReadFile(wb.secretsPath())
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			blocker := wb.secretsPath() + ".tmp" // where the file is written first
			if err := os.Mkdir(blocker, 0o700); err != nil {
				t.Fatal(err)
			}
			wbSaveFeed(t, wb, to, wbShareRead)
			again()
			m := wbSaveFeed(t, wb, from, wbShareRead)
			again()
			if !strings.Contains(stored(), wbFakeToken) {
				t.Fatal("the file could be written after all")
			}
			if wb.read(context.Background(), m); wbHasToken(t, wb) || web.take() != "https://a.example.com:443 " {
				t.Fatal("the old token came back")
			}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
			if restart {
				again()
			} else {
				wbSaveFeed(t, wb, from, wbShareRead)
			}
			if strings.Contains(stored(), wbFakeToken) {
				t.Fatal("the old token is still on disk")
			}
		})
	}

	t.Run("a new token stays", func(t *testing.T) {
		wb, web := upgradedWorkbench(t, from)
		blocker := wb.secretsPath() + ".tmp"
		if err := os.Mkdir(blocker, 0o700); err != nil {
			t.Fatal(err)
		}
		m := wbSaveFeed(t, wb, to, wbShareRead)
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}
		if err := wb.setToken("books", "renewed"); err != nil {
			t.Fatal(err)
		}
		wb = restartedWorkbench(wb, web)
		wbSaveFeed(t, wb, to, wbShareRead)
		if wb.read(context.Background(), m); web.take() != "https://b.example.com:443 renewed" {
			t.Fatal("the new token was deleted with the old one")
		}
	})
}

// An older version changes the layout and drops the keys it does not know
// from secrets.json. Only the first upgrade takes a token on trust.
func TestWorkbenchTokenAfterAnOlderVersion(t *testing.T) {
	const from, to = "https://a.example.com/feed.md", "https://b.example.com/feed.md"
	older := func(wb *workbench, feed, token string) {
		t.Helper()
		c := wb.config()
		c.Modules[0].Feed = feed
		if err := putWBKV(wb.db, wbKV, c); err != nil {
			t.Fatal(err)
		}
		if err := wb.writeSecrets(map[string]string{"books": token}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ name, feed, token string }{
		{"other site", to, wbFakeToken},
		{"other site and token", to, "older-token"},
		{"same site", from, wbFakeToken},
	} {
		t.Run(c.name, func(t *testing.T) {
			wb, web := upgradedWorkbench(t, from)
			older(wb, c.feed, c.token)
			wb = restartedWorkbench(wb, web)
			m, _ := wb.module("books")
			if wb.read(context.Background(), m); wbHasToken(t, wb) || strings.Contains(web.take(), c.token) {
				t.Fatal("bound a token on trust again")
			}
			if secrets, err := wb.secrets(); err != nil || secrets["books"] != c.token {
				t.Fatalf("the token itself is gone: %v", err)
			}
			if err := wb.setToken("books", "renewed"); err != nil {
				t.Fatal(err)
			}
			if wb.read(context.Background(), m); !strings.HasSuffix(web.take(), " renewed") {
				t.Fatal("a new token does not work")
			}
		})
	}
	t.Run("nothing changed", func(t *testing.T) {
		wb, web := upgradedWorkbench(t, from)
		if !wbHasToken(t, restartedWorkbench(wb, web)) {
			t.Fatal("a restart lost the token")
		}
	})
}

func TestWorkbenchTokenNotCarriedByRedirects(t *testing.T) {
	for _, c := range []struct{ name, to, token string }{
		{"same site", "/moved", wbFakeToken},
		{"host", "https://b.example.com/moved", ""},
		{"subdomain", "https://x.a.example.com/moved", ""},
		{"port", "https://a.example.com:8443/moved", ""},
		{"scheme", "http://a.example.com/moved", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			wb, web := upgradedWorkbench(t, "https://a.example.com/feed.md?key="+wbFakeKey)
			web.redirect = map[string]string{"/feed.md": c.to}
			m, _ := wb.module("books")
			if _, err := wb.read(context.Background(), m); err != nil {
				t.Fatal(err)
			}
			if len(web.sent) != 2 || !strings.HasSuffix(web.sent[1], " "+c.token) {
				t.Fatalf("sent %q", web.sent)
			}
			if c.token == "" && web.referers[1] != "" {
				t.Fatal("the other site was told the address")
			}
		})
	}
}

// Failures name the site and what went wrong, never the rest of the address.
func TestWorkbenchErrorsLeaveOutTheAddress(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	cut := errors.New("unexpected EOF")
	const at, next = "https://a.example.com", "https://b.example.com:8443"
	for _, c := range []struct {
		name     string
		redirect string
		fail     error
		cut      error
		want     string
	}{
		{"refused", "", refused, nil, at + " 连不上"},
		{"dns", "", &net.DNSError{Err: "no such host", Name: "a.example.com", IsNotFound: true}, nil, at + " 找不到这个网站"},
		{"timeout", "", context.DeadlineExceeded, nil, at + " 连接超时"},
		{"after a redirect", "https://user:" + wbFakeKey + "@b.example.com:8443/x?key=" + wbFakeKey, refused, nil, next + " 连不上"},
		{"cut off after a redirect", "https://b.example.com:8443/x?key=" + wbFakeKey, nil, cut, next + " 连不上"},
		{"redirect loop", "/feed.md?key=" + wbFakeKey, nil, nil, at + " 跳转次数太多"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged bytes.Buffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			address := at + "/feed.md?key=" + wbFakeKey
			wb := testWorkbench(t)
			wb.client = &http.Client{Transport: &wbFakeWeb{redirect: map[string]string{"/feed.md": c.redirect}, fail: c.fail, cut: c.cut}}
			wbSaveFeed(t, wb, address, wbShareKeep)
			s := withTestSuper(&Server{}, &Super{wb: wb})
			check := func(what, got string) {
				t.Helper()
				if strings.Contains(got, wbFakeKey) || strings.Contains(got, "feed.md") || !strings.Contains(got, c.want) {
					t.Errorf("%s: %s", what, got)
				}
			}

			wb.snapshotDue()
			for deadline := time.Now().Add(5 * time.Second); wb.snapping.Load(); time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the snapshot did not end")
				}
			}
			check("log", logged.String())
			_, mods, err := wb.views()
			if err != nil {
				t.Fatal(err)
			}
			check("snap_err", mods[0].SnapErr)

			r := httptest.NewRequest(http.MethodGet, "/api/super/wb/read/books?human=1", nil)
			r.SetPathValue("id", "books")
			w := httptest.NewRecorder()
			s.wbReadModule(w, r)
			check("wb read", w.Body.String())

			if c.cut != nil {
				return // the probe only needs the headers
			}
			w = httptest.NewRecorder()
			s.wbProbeURL(w, httptest.NewRequest(http.MethodPost, "/api/wb/probe", strings.NewReader(`{"url":"`+address+`"}`)))
			check("probe", w.Body.String())
		})
	}
}
