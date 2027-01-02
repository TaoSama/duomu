package duomu

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// readCards waits for the reads that refresh starts, and their file.
func readCards(t *testing.T, wb *workbench, refresh string) map[string]wbCard {
	t.Helper()
	wb.cardViews(time.Now(), refresh)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if cards, reading := wb.cardViews(time.Now(), ""); len(reading) == 0 {
			return cards
		}
		if time.Now().After(deadline) {
			t.Fatal("still reading")
		}
	}
}

func storedCards(t *testing.T, wb *workbench, ok func(string) bool) string {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		b, err := os.ReadFile(wb.cardsPath())
		if err == nil && ok(string(b)) {
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("stored %s %v", b, err)
		}
	}
}

func fakeView(id, title string) *ExtManifest {
	manifest := fakeManifest(id, "actions")
	manifest.Name = title
	manifest.Contributes.Workbench = []json.RawMessage{json.RawMessage(`{"id":"overview","title":"` + title + `","capabilities":["render"]}`)}
	return manifest
}

func extensionModule(id string) WBModule {
	return WBModule{ID: wbExtensionID(id + ":overview"), Group: "fav", Kind: wbKindExtension, Extension: id + ":overview", Share: wbShareOff}
}

func cardsHub(t *testing.T) (*workbench, *extHost) {
	t.Helper()
	sp, host, dir := newExtTestHub(t)
	turnOnWorkbench(t, host)
	wb := newWorkbench(sp.db, dir, filepath.Join(dir, "router"))
	wb.ext = host
	return wb, host
}

func saveModules(t *testing.T, wb *workbench, modules ...WBModule) {
	t.Helper()
	if err := wb.save(wbConfig{Groups: []WBGroup{{ID: "fav", Title: "收藏"}}, Modules: modules}, nil); err != nil {
		t.Fatal(err)
	}
}

// A failed read leaves neither the address nor an extension's own words in
// the log, the answer or the file.
func TestWorkbenchCardFailuresKeepSecretsOut(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	wb, host := cardsHub(t)
	web := &wbFakeWeb{fail: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}}
	wb.client = &http.Client{Transport: web}
	runFakeView(t, host, fakeView("meter", "Meter"), func() (any, error) {
		return nil, errors.New("GET https://meter.example.com/?key=" + wbFakeKey)
	})
	meter := extensionModule("meter")
	saveModules(t, wb, webModule("books", "https://a.example.com/feed.md?key="+wbFakeKey, wbShareOff), meter)
	cards := readCards(t, wb, "")
	if cards["books"].State != wbCardFailed || cards[meter.ID].State != wbCardFailed {
		t.Fatalf("cards %+v", cards)
	}
	answer, _ := json.Marshal(cards)
	for what, got := range map[string]string{
		"log": logged.String(), "answer": string(answer), "file": storedCards(t, wb, func(s string) bool { return strings.Contains(s, wbCardFailed) }),
	} {
		if strings.Contains(got, wbFakeKey) || strings.Contains(got, "feed.md") {
			t.Errorf("%s: %s", what, got)
		}
	}
	if !strings.Contains(logged.String(), "https://a.example.com 连不上") {
		t.Errorf("the log does not say what failed: %s", logged.String())
	}
}

// What an earlier build stored is cut down to what a card holds today, on
// disk too.
func TestWorkbenchOldCardsAreCleanedUp(t *testing.T) {
	wb, _ := cardsHub(t)
	wb.client = &http.Client{Transport: &wbFakeWeb{fail: errors.New("down")}}
	feed := webModule("books", "https://a.example.com/feed.md?key="+wbFakeKey, wbShareOff)
	other := webModule("notes", "https://b.example.com/feed.md", wbShareOff)
	saveModules(t, wb, feed, other)
	const at = "2026-12-30T08:00:00Z"
	old := `{"books":{"card":{"state":"ready","metrics":[{"label":"Trips","value":"3"}],"at":"` + at + `"},"source":"feed ` + feed.Feed + `"},
		"notes":{"card":{"state":"ready","note":"1 Example Street","metrics":[{"label":"Door","value":"open"},{"label":"Home","value":"12 Elm Street"},{"label":"Flat","value":"3号楼 502 室"},{"label":"Gate","value":"221B"},{"label":"Rows","value":"7"}],"at":"` + at + `"},
		"source":"` + wbCardSource{feed: other.Feed}.String() + `","samples":{"Door":[{"at":"` + at + `","v":1}]}}}`
	if err := os.MkdirAll(wb.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wb.cardsPath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	again := newWorkbench(wb.db, filepath.Dir(wb.dir), wb.router)
	again.ext, again.client = wb.ext, wb.client
	cards := readCards(t, again, "")
	if cardFigures(cards["notes"]) != "Rows=7" || len(cards["books"].Metrics) != 0 {
		t.Fatalf("cards %+v", cards)
	}
	storedCards(t, again, func(s string) bool {
		for _, gone := range []string{wbFakeKey, "https://", "Example Street", "Door", "open", "Elm", "502", "221B"} {
			if strings.Contains(s, gone) {
				return false
			}
		}
		return strings.Contains(s, "Rows")
	})
}

// A page and an extension are one site when the hub can tell from the
// extension's address, never by name.
func TestWorkbenchCardOfAPageAndItsExtension(t *testing.T) {
	wb, host := cardsHub(t)
	wb.client = &http.Client{Transport: &wbFakeWeb{}}
	var renders atomic.Int32
	updated := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	runFakeView(t, host, fakeView(wbHomeAssistantExtension, "Meter"), func() (any, error) {
		renders.Add(1)
		return extproto.WorkbenchView{Version: 1, UpdatedAt: updated, Sections: []extproto.WorkbenchSection{{Rows: []extproto.WorkbenchRow{{Kind: "metric", Label: "Power", Value: "8 kWh"}}}}}, nil
	})
	view := extensionModule(wbHomeAssistantExtension)
	page := webModule("page", "", wbShareOff)
	page.Title, page.URL = "Meter", "https://meter.example.com/lovelace"
	saveModules(t, wb, page, view)

	cards := readCards(t, wb, "")
	if cards["page"].State != wbCardUnset || cardFigures(cards[view.ID]) != "Power=8 kWh" {
		t.Fatalf("the same name alone gave the page figures: %+v", cards)
	}
	if !cards[view.ID].Source.Equal(updated) {
		t.Fatalf("source time %v", cards[view.ID].Source)
	}

	host.mu.Lock()
	set := host.sets[wbHomeAssistantExtension]
	set.Config = map[string]any{"base_url": "https://meter.example.com"}
	host.sets[wbHomeAssistantExtension] = set
	host.mu.Unlock()
	renders.Store(0)
	cards = readCards(t, wb, "page") // asking for the page reads the view
	if cardFigures(cards["page"]) != "Power=8 kWh" || renders.Load() != 1 {
		t.Fatalf("%d reads, cards %+v", renders.Load(), cards)
	}

	page.Feed = "https://data.example.com/feed.md"
	saveModules(t, wb, page, view)
	cards = readCards(t, wb, "")
	if cardFigures(cards["page"]) != "Trips=3" || cardFigures(cards[view.ID]) != "Power=8 kWh" {
		t.Fatalf("the page's own address was passed over: %+v", cards)
	}
}

func TestWorkbenchCardRefreshOne(t *testing.T) {
	wb, _ := cardsHub(t)
	web := &wbFakeWeb{}
	wb.client = &http.Client{Transport: web}
	saveModules(t, wb, webModule("one", "https://one.example.com/f", wbShareOff), webModule("two", "https://two.example.com/f", wbShareOff))
	readCards(t, wb, "")
	web.take()
	// one is due as well: it waits for the next plain ask.
	wb.cards.mu.Lock()
	wb.cards.entries["one"].tried = time.Now().Add(-time.Hour)
	wb.cards.mu.Unlock()
	wb.cardViews(time.Now(), "two")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, reading := wb.cardViews(time.Now(), "nothing"); len(reading) == 0 {
			break
		} else if slices.Contains(reading, "one") || time.Now().After(deadline) {
			t.Fatalf("reading %v", reading)
		}
	}
	if got := web.take(); got != "https://two.example.com:443 " {
		t.Fatalf("with one due, read %q", got)
	}
	readCards(t, wb, "")
	if got := web.take(); got != "https://one.example.com:443 " {
		t.Fatalf("the next ask read %q", got)
	}
	ask := func(query string) string {
		w := httptest.NewRecorder()
		(withTestSuper(&Server{}, &Super{wb: wb})).wbCards(w, httptest.NewRequest(http.MethodGet, "/api/wb/cards"+query, nil))
		readCards(t, wb, "")
		return web.take()
	}
	if got := ask("?refresh=two"); got != "https://two.example.com:443 " {
		t.Fatalf("one card read %q", got)
	}
	if got := ask("?refresh=all"); strings.Count(got, "443") != 2 {
		t.Fatalf("all cards read %q", got)
	}
}
