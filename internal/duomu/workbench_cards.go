package duomu

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// Cards are the figures the overview shows for each module. The page gets
// the last ones at once and the hub reads the sources behind it, each on its
// own: a slow or failing source keeps its last figures and holds up nothing
// else. They live in DUOMU_HOME/wb/cards.json (0600), so a restart keeps
// them; a module that is removed, or read from elsewhere, loses its card.

const (
	wbCardTimeout   = 10 * time.Second
	wbCardWorkers   = 3
	wbCardEveryView = time.Minute
	wbCardEveryFeed = 10 * time.Minute
	wbCardRetry     = time.Minute
	wbCardAll       = "all" // refresh every card

	// Trends the source does not give are drawn from what the hub has read.
	wbCardSampleEvery = 30 * time.Minute
	wbCardSampleKeep  = 24 * time.Hour
	wbCardSampleMax   = 48
	wbCardTrendMin    = 6 // fewer points are no trend yet
)

// What a card can say about its source.
const (
	wbCardLoading = "loading" // not read yet
	wbCardReady   = "ready"
	wbCardEmpty   = "empty"  // read, with nothing recorded there yet
	wbCardUnset   = "unset"  // no data source to read
	wbCardSignIn  = "signin" // the source no longer lets the hub in
	wbCardFailed  = "failed"
	// an extension view's own states also occur: offline, disabled, unavailable, incompatible
)

type wbCardMetric struct {
	Key      string    `json:"key,omitempty"`       // a figure Duomu names itself: "records"
	Reading  string    `json:"reading,omitempty"`   // semantic reading kind when declared (e.g. "daily_electricity")
	TimeZone string    `json:"time_zone,omitempty"` // source IANA time zone carried with the reading
	Label    string    `json:"label"`
	Value    string    `json:"value"`
	Tone     string    `json:"tone,omitempty"`
	At       time.Time `json:"at,omitzero"`    // when the source last changed it
	Date     string    `json:"date,omitempty"` // the day it counts, "2006-01-02"; with no Value it is still to come
	Trend    []float64 `json:"trend,omitempty"`
}

type wbCard struct {
	State    string         `json:"state"`
	Metrics  []wbCardMetric `json:"metrics,omitempty"`
	At       time.Time      `json:"at,omitzero"`        // when Metrics were read
	Source   time.Time      `json:"source_at,omitzero"` // when the source says it last changed as a whole
	TimeZone string         `json:"time_zone,omitempty"`
}

type wbCardSample struct {
	At    time.Time `json:"at"`
	Value float64   `json:"v"`
}

// wbCardEntry is a card as the hub keeps it.
type wbCardEntry struct {
	Card    wbCard                    `json:"card"`
	Source  string                    `json:"source"`
	Samples map[string][]wbCardSample `json:"samples,omitempty"`

	tried   time.Time
	reading bool
}

type wbCards struct {
	mu      sync.Mutex // after wb.mu when both are held
	loaded  bool
	entries map[string]*wbCardEntry
	slots   chan struct{}
	writeMu sync.Mutex
}

// wbCardSource is where a module's figures come from: an extension view, a
// feed, or nowhere ("").
// Sharing with agents is another matter: these are the human's own pages.
type wbCardSource struct {
	view, feed string
}

func (s wbCardSource) String() string {
	switch {
	case s.view != "":
		return "view " + s.view
	case s.feed != "": // stored with the card: an address can hold a key
		return fmt.Sprintf("feed %x", sha256.Sum256([]byte(s.feed)))
	}
	return ""
}

func (s wbCardSource) every() time.Duration {
	if s.view != "" {
		return wbCardEveryView
	}
	return wbCardEveryFeed
}

func (wb *workbench) cardsPath() string { return filepath.Join(wb.dir, "cards.json") }

// cardSources returns where each module's figures come from. A web page and
// the extension view confirmed to be of the same site share one read: shared
// is page ID → extension module ID.
func (wb *workbench) cardSources(modules []WBModule) (sources map[string]wbCardSource, shared map[string]string) {
	sources, shared = map[string]wbCardSource{}, wb.companionPages(modules)
	for _, m := range modules {
		switch {
		case m.Kind == wbKindExtension:
			sources[m.ID] = wbCardSource{view: m.Extension}
		case m.Kind != wbKindWeb:
		case m.Feed != "": // its own address goes first
			sources[m.ID] = wbCardSource{feed: m.Feed}
			delete(shared, m.ID)
		case shared[m.ID] == "":
			sources[m.ID] = wbCardSource{}
		}
	}
	return sources, shared
}

// companionPages asks setWBHomeAssistantWeb, as the layout does: a name alone
// does not make two modules one site.
func (wb *workbench) companionPages(modules []WBModule) map[string]string {
	out := map[string]string{}
	if wb.ext == nil {
		return out
	}
	views := make([]wbModuleView, len(modules))
	for i, m := range modules {
		views[i].WBModule = m
		if m.Kind == wbKindExtension {
			target := wb.ext.wbTarget(m.Extension)
			views[i].ExtView = &target.wbExtensionView
		}
	}
	setWBHomeAssistantWeb(views, wb.ext.setting(wbHomeAssistantExtension).Config)
	for _, v := range views {
		if v.OpenWebID != "" {
			out[v.OpenWebID] = v.ID
		}
	}
	return out
}

// syncCardsLocked matches the entries to the modules' sources. changed: the
// file holds something it no longer should.
func (wb *workbench) syncCardsLocked(sources map[string]wbCardSource) (changed bool) {
	c := &wb.cards
	if !c.loaded {
		c.loaded = true
		c.entries = map[string]*wbCardEntry{}
		c.slots = make(chan struct{}, wbCardWorkers)
		b, err := os.ReadFile(wb.cardsPath())
		if err == nil {
			err = json.Unmarshal(b, &c.entries)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("workbench: cards: %v", err) // a cache: read again below
			c.entries = map[string]*wbCardEntry{}
		}
		changed = err == nil // write it again as it is read here: an older one can hold more
		for _, e := range c.entries {
			if e != nil {
				e.settle()
			}
		}
	}
	for id, e := range c.entries {
		if s, ok := sources[id]; e == nil || !ok || s.String() == "" || s.String() != e.Source {
			delete(c.entries, id)
			changed = true
		}
	}
	for id, s := range sources {
		if c.entries[id] == nil && s.String() != "" {
			c.entries[id] = &wbCardEntry{Source: s.String(), Card: wbCard{State: wbCardLoading}}
		}
	}
	return changed
}

// settle leaves only what a card would take in today.
func (e *wbCardEntry) settle() {
	e.Card.TimeZone = wbCleanTimeZone(e.Card.TimeZone)
	e.Card.Metrics = slices.DeleteFunc(e.Card.Metrics, func(m wbCardMetric) bool { return !m.settle() })
	for i := range e.Card.Metrics {
		e.Card.Metrics[i].TimeZone = wbCleanTimeZone(e.Card.Metrics[i].TimeZone)
	}
	maps.DeleteFunc(e.Samples, func(label string, _ []wbCardSample) bool {
		return !slices.ContainsFunc(e.Card.Metrics, func(m wbCardMetric) bool { return m.Label == label })
	})
}

// pruneCards forgets the figures of modules that are gone or read from
// elsewhere, on disk too.
func (wb *workbench) pruneCards() error {
	sources, _ := wb.cardSources(wb.config().Modules)
	wb.cards.mu.Lock()
	changed := wb.syncCardsLocked(sources)
	wb.cards.mu.Unlock()
	if !changed {
		return nil
	}
	return wb.writeCards()
}

func (wb *workbench) writeCards() error {
	c := &wb.cards
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	b, err := json.Marshal(c.entries)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return writePrivate(wb.cardsPath(), json.RawMessage(b))
}

func (wb *workbench) saveCards() {
	if err := wb.writeCards(); err != nil {
		log.Printf("workbench: cards: %v", err)
	}
}

// staleCard: a new token is worth a read right away.
func (wb *workbench) staleCard(id string) {
	wb.cards.mu.Lock()
	defer wb.cards.mu.Unlock()
	if e := wb.cards.entries[id]; e != nil {
		e.tried = time.Time{}
	}
}

// cardViews returns every module's last card, and starts reading the ones
// that are due, or just what refresh names (a module, or wbCardAll). reading lists
// those under way.
func (wb *workbench) cardViews(now time.Time, refresh string) (cards map[string]wbCard, reading []string) {
	modules := wb.config().Modules
	sources, shared := wb.cardSources(modules)
	if view := shared[refresh]; view != "" {
		refresh = view
	}
	cards, reading = map[string]wbCard{}, []string{}
	type job struct {
		m WBModule
		s wbCardSource
		e *wbCardEntry
	}
	var jobs []job
	wb.cards.mu.Lock()
	changed := wb.syncCardsLocked(sources)
	for _, m := range modules {
		s, ok := sources[m.ID]
		if !ok {
			continue
		}
		e := wb.cards.entries[m.ID]
		if e == nil {
			cards[m.ID] = wbCard{State: wbCardUnset}
			continue
		}
		wait := s.every()
		if e.Card.State != wbCardReady && e.Card.State != wbCardEmpty {
			wait = min(wait, wbCardRetry)
		}
		due := now.Sub(e.tried) >= wait
		if refresh != "" {
			due = refresh == wbCardAll || refresh == m.ID
		}
		if due && !e.reading {
			e.reading, e.tried = true, now
			jobs = append(jobs, job{m, s, e})
		}
		if e.reading {
			reading = append(reading, m.ID)
		}
		cards[m.ID] = e.view(now)
	}
	for page, view := range shared {
		cards[page] = cards[view]
		if slices.Contains(reading, view) {
			reading = append(reading, page)
		}
	}
	wb.cards.mu.Unlock()
	if len(jobs) == 0 && !changed {
		return cards, reading
	}
	go func() {
		if changed { // before the sources, which can take a while
			wb.saveCards()
		}
		if len(jobs) == 0 {
			return
		}
		var wg sync.WaitGroup
		for _, j := range jobs {
			wg.Go(func() {
				wb.cards.slots <- struct{}{}
				defer func() { <-wb.cards.slots }()
				ctx, cancel := context.WithTimeout(context.Background(), wbCardTimeout)
				defer cancel()
				card := wb.readCard(ctx, j.m, j.s)
				wb.cards.mu.Lock()
				defer wb.cards.mu.Unlock()
				j.e.keep(card, time.Now())
			})
		}
		wg.Wait()
		wb.saveCards()
	}()
	return cards, reading
}

// keep takes in a read. One that failed leaves the last figures standing.
func (e *wbCardEntry) keep(card wbCard, now time.Time) {
	e.reading = false
	if card.State == "disabled" { // turned off by the human: its figures go too
		e.Card, e.Samples = card, nil
		return
	}
	if card.State != wbCardReady && card.State != wbCardEmpty {
		e.Card.State = card.State
		return
	}
	card.At = now
	e.Card = card
	kept := map[string][]wbCardSample{}
	for _, m := range card.Metrics {
		if m.Date != "" {
			continue // a day's total: reading it again draws no line
		}
		points := e.Samples[m.Label]
		for len(points) > 0 && now.Sub(points[0].At) > wbCardSampleKeep {
			points = points[1:]
		}
		figure, ok := parseWBFigure(m.Value)
		if ok && (len(points) == 0 || now.Sub(points[len(points)-1].At) >= wbCardSampleEvery) {
			points = append(points, wbCardSample{now, figure.number})
			points = points[max(0, len(points)-wbCardSampleMax):]
		}
		if len(points) > 0 {
			kept[m.Label] = points
		}
	}
	e.Samples = kept
}

// view is the card with the trends the hub can draw itself.
func (e *wbCardEntry) view(now time.Time) wbCard {
	card := e.Card
	card.Metrics = append([]wbCardMetric(nil), card.Metrics...)
	for i := range card.Metrics {
		m := &card.Metrics[i]
		if len(m.Trend) > 0 {
			continue
		}
		var trend []float64
		for _, p := range e.Samples[m.Label] {
			if now.Sub(p.At) <= wbCardSampleKeep {
				trend = append(trend, p.Value)
			}
		}
		if len(trend) >= wbCardTrendMin {
			m.Trend = trend
		}
	}
	return card
}

func (wb *workbench) readCard(ctx context.Context, m WBModule, s wbCardSource) wbCard {
	if s.view != "" {
		return wbReadViewCard(ctx, wb.ext.wbTarget(s.view))
	}
	token, err := wb.token(m)
	if err != nil {
		log.Printf("workbench: card %s: %v", m.ID, err)
		return wbCard{State: wbCardFailed}
	}
	body, isJSON, err := fetchFeedBody(ctx, wb.client, s.feed, token)
	if err != nil {
		log.Printf("workbench: card %s: %v", m.ID, err)
		var status wbHTTPError
		if errors.As(err, &status) && status.denied() {
			return wbCard{State: wbCardSignIn}
		}
		return wbCard{State: wbCardFailed}
	}
	return wbFeedCard(body, isJSON)
}

// wbCallErrorKind leaves out the extension's own words, which can quote an
// address or what it read.
func wbCallErrorKind(err error) string {
	var answer *extproto.Error
	if errors.As(err, &answer) && answer.Code != "" {
		return answer.Code
	}
	return "error"
}

func wbReadViewCard(ctx context.Context, t wbExtensionTarget) wbCard {
	if t.State != "ready" || !t.supports(wbCapRender) {
		return wbCard{State: t.State}
	}
	var view extproto.WorkbenchView
	if err := t.call(ctx, extproto.MWorkbenchRender, t.request(), &view, extproto.WorkbenchMaxView); err != nil {
		log.Printf("workbench: card %s: no view (%s)", t.Key, wbCallErrorKind(err))
		return wbCard{State: wbCardFailed}
	}
	if view.Version != extproto.WorkbenchVersion {
		return wbCard{State: "incompatible"}
	}
	if err := validateWBView(&view, false); err != nil {
		log.Printf("workbench: card %s: invalid view", t.Key)
		return wbCard{State: wbCardFailed}
	}
	return wbViewCard(view)
}

// wbCards answers the overview. It never waits for a source: the page asks
// again while some are being read. ?refresh= names a module, or "all".
func (s *Server) wbCards(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cards, reading := s.sup.wb.cardViews(time.Now(), r.URL.Query().Get("refresh"))
	writeJSON(w, http.StatusOK, map[string]any{"cards": cards, "reading": reading})
}

// sampleCards keeps the trends going while nobody has the overview open.
func (wb *workbench) sampleCards(now time.Time) {
	if wb == nil || wb.ext == nil || !wb.ext.featureOn(featureWorkbench) {
		return
	}
	if now.Sub(wb.sampledAt) < wbCardSampleEvery {
		return
	}
	wb.sampledAt = now
	wb.cardViews(now, "")
}
