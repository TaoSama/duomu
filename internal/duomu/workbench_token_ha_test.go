package duomu

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// herd.db reaches the standby, secrets.json does not. The tokens both hubs
// already had keep working after a switch and back; what changed on the
// primary alone does not make the standby use an older one.
func TestWorkbenchTokensAfterFailover(t *testing.T) {
	feed := func(id string) string { return "https://" + id + ".example.com/feed.md" }
	ids := []string{"one", "two", "three"}
	usable := func(t *testing.T, wb *workbench) string {
		t.Helper()
		web := &wbFakeWeb{}
		wb.client = &http.Client{Transport: web, Timeout: time.Second}
		for _, m := range wb.config().Modules {
			if _, err := wb.read(context.Background(), m); err != nil {
				t.Fatal(err)
			}
		}
		return web.take()
	}
	const all = "https://one.example.com:443 FAKE-one|https://two.example.com:443 FAKE-two|https://three.example.com:443 FAKE-three"

	for _, c := range []struct {
		name string
		late bool // the standby is upgraded with the switch, after the snapshot
		edit func(*testing.T, *workbench)
		want string
	}{
		{name: "both upgraded", want: all},
		{name: "standby upgraded last", late: true, want: all},
		{name: "changed on the primary", edit: func(t *testing.T, wb *workbench) {
			if err := wb.setToken("one", "renewed"); err != nil {
				t.Fatal(err)
			}
			c := wb.config()
			c.Modules = slices.Clone(c.Modules)
			c.Modules[1].Feed = "https://elsewhere.example.com/feed.md"
			if err := wb.save(c, nil); err != nil {
				t.Fatal(err)
			}
		}, want: "https://one.example.com:443 |https://elsewhere.example.com:443 |https://three.example.com:443 FAKE-three"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newHARouterRig(t)
			layout := wbConfig{Groups: []WBGroup{{ID: "fav", Title: "收藏"}}}
			secrets := map[string]string{}
			for _, id := range ids {
				layout.Modules = append(layout.Modules, webModule(id, feed(id), wbShareRead))
				secrets[id] = "FAKE-" + id
			}
			upgrade := func(h *testHAHub) *workbench {
				sp := h.srv.currentSuper()
				sp.wb = newWorkbench(sp.db, sp.dir, sp.routerDir())
				return sp.wb
			}
			for _, h := range []*testHAHub{r.primary, r.standby} { // as an older version left them
				if err := putWBKV(h.ha.db, wbKV, layout); err != nil {
					t.Fatal(err)
				}
				if err := writePrivate(filepath.Join(h.dir, "wb", "secrets.json"), secrets); err != nil {
					t.Fatal(err)
				}
			}
			primary := upgrade(r.primary)
			if !c.late {
				if got := usable(t, upgrade(r.standby)); got != all {
					t.Fatalf("standby after its upgrade: %q", got)
				}
			}
			if c.edit != nil {
				c.edit(t, primary)
			}
			before := usable(t, primary)
			r.pair(t)
			if got := usable(t, r.switchTo(t, r.standby, true).wb); got != c.want {
				t.Fatalf("after the switch: %q, want %q", got, c.want)
			}
			if got := usable(t, r.switchTo(t, r.primary, true).wb); got != before {
				t.Fatalf("after switching back: %q, want %q", got, before)
			}
		})
	}

	// A standby on the new version gets the database of a primary that is not.
	t.Run("primary not upgraded", func(t *testing.T) {
		wb, web := upgradedWorkbench(t, feed("one"))
		for _, c := range []struct{ to, want string }{
			{feed("one"), "https://one.example.com:443 " + wbFakeToken},
			{feed("two"), "https://two.example.com:443 "},
		} {
			layout := wb.config()
			layout.Modules[0].Feed = c.to
			if err := putWBKV(wb.db, wbKV, layout); err != nil {
				t.Fatal(err)
			}
			if _, err := wb.db.Exec(`DELETE FROM kv WHERE k=?`, wbTokenKV); err != nil {
				t.Fatal(err)
			}
			again := restartedWorkbench(wb, web)
			m, _ := again.module("books")
			if _, err := again.read(context.Background(), m); err != nil {
				t.Fatal(err)
			}
			if got := web.take(); got != c.want {
				t.Fatalf("sent %q, want %q", got, c.want)
			}
		}
	})
}
