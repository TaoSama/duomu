package duomu

import (
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// haOwnMSHeader is how long a hub took to make the snapshot that it sends, or to
// check one that it got. The rest of the transfer is the network.
const haOwnMSHeader = "X-Duomu-HA-Own-MS"

func setOwnMS(h http.Header, since time.Time) {
	h.Set(haOwnMSHeader, strconv.FormatInt(time.Since(since).Milliseconds(), 10))
}

func ownStep(name string, h http.Header) HASwitchStep {
	ms, _ := strconv.ParseInt(h.Get(haOwnMSHeader), 10, 64) // an older hub does not say
	return HASwitchStep{Name: name, MS: ms}
}

// haReadClock knows when the last of a body came.
type haReadClock struct {
	io.Reader
	last time.Time
}

func (c *haReadClock) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.last = time.Now()
	return n, err
}

// HASwitchStep is one step of a switch. The steps of the other hub during it are
// its parts, measured there, so the clocks of the two need not agree.
type HASwitchStep struct {
	Name  string         `json:"name"`
	MS    int64          `json:"ms"`
	Parts []HASwitchStep `json:"parts,omitempty"`
}

// HASwitchTiming is how long the last switch of a kind took. StoppedMS is the
// time without a hub that takes writes, up to when this hub knew of the end. It
// is 0 on a standby, which cannot know.
type HASwitchTiming struct {
	StartedAt time.Time      `json:"started_at"`
	TotalMS   int64          `json:"total_ms"`
	StoppedMS int64          `json:"stopped_ms,omitempty"`
	Steps     []HASwitchStep `json:"steps"`
}

// haStopwatch measures one switch at a time on this hub. It ignores what comes
// while there is none.
type haStopwatch struct {
	mu            sync.Mutex
	last, stopped time.Time
	cur           *HASwitchTiming
}

func (w *haStopwatch) start() {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	w.last, w.stopped, w.cur = now, time.Time{}, &HASwitchTiming{StartedAt: now}
}

// lap ends the step that began with the end of the one before.
func (w *haStopwatch) lap(name string, parts ...HASwitchStep) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lapLocked(name, parts...)
}

func (w *haStopwatch) lapLocked(name string, parts ...HASwitchStep) {
	if w.cur == nil {
		return
	}
	now := time.Now()
	w.cur.Steps = append(w.cur.Steps, HASwitchStep{name, now.Sub(w.last).Milliseconds(), parts})
	w.last = now
}

func (w *haStopwatch) writesStop(step string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lapLocked(step)
	w.stopped = w.last
}

func (w *haStopwatch) writesStart(step string, parts ...HASwitchStep) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lapLocked(step, parts...)
	if w.cur != nil && !w.stopped.IsZero() {
		w.cur.StoppedMS = w.last.Sub(w.stopped).Milliseconds()
	}
}

func (w *haStopwatch) end() (t HASwitchTiming, stopped bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cur == nil {
		return t, false
	}
	w.lapLocked("finish")
	t, stopped = *w.cur, !w.stopped.IsZero()
	t.TotalMS = w.last.Sub(t.StartedAt).Milliseconds()
	w.cur = nil
	return t, stopped
}

// keepTiming logs a switch and keeps it for the next one to say how long it will
// take, unless it failed.
func (m *haManager) keepTiming(action string, t HASwitchTiming, err error) {
	log.Printf("ha: %s: %s", action, t)
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	timings := maps.Clone(m.timings) // Status may have given out this one
	if timings == nil {
		timings = map[string]HASwitchTiming{}
	}
	timings[action] = t
	m.timings = timings
	if err := m.saveLocalStateLocked(); err != nil {
		log.Printf("ha: save how long the switch took: %v", err)
	}
}

func (m *haManager) lastSteps(action string) []HASwitchStep {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.timings[action].Steps
}

func (t HASwitchTiming) String() string {
	return fmt.Sprintf("took %s, no writes for %s: %s", haSeconds(t.TotalMS), haSeconds(t.StoppedMS), stepsString(t.Steps))
}

func stepsString(steps []HASwitchStep) string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.Name + " " + haSeconds(s.MS)
		if len(s.Parts) > 0 {
			out[i] += " (" + stepsString(s.Parts) + ")"
		}
	}
	return strings.Join(out, ", ")
}

func haSeconds(ms int64) string { return fmt.Sprintf("%.1fs", float64(ms)/1000) }
