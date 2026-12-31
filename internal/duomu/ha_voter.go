package duomu

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The voter is a paired computer that runs the arbiter, see ha_votes.go. The
// primary reaches it through its tunnel. A standby takes no tunnels, so there
// the voter comes to ask whether its vote is wanted. The primary tells it where,
// and gives it a key that is good for that only.
const (
	nodeHAVotePath     = "/api/node/ha/vote"
	haVoterAskPath     = "/api/ha/voter"
	haVoterKeyHeader   = "X-Duomu-HA-Voter-Key"
	haVoterURLHeader   = "X-Duomu-HA-Standby-URL"
	haVoterStateFile   = "ha_voter.json"
	haVoterAskHold     = 25 * time.Second
	haVoterAnswerLimit = 10 * time.Second
	haVoterRetry       = 5 * time.Second
	haVoterMaxBytes    = 32 << 10
)

func haVoterKey(peerToken string) string {
	mac := hmac.New(sha256.New, []byte(peerToken))
	mac.Write([]byte("duomu-ha-voter-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

// voterCall is a request to the arbiter of the voter, or its answer.
type voterCall struct {
	ID     string `json:"id,omitempty"`
	Path   string `json:"path,omitempty"`
	Status int    `json:"status,omitempty"`
	Body   []byte `json:"body,omitempty"`
}

// ---------------------------------------------------------------- on the hubs

// voterRoute is how this hub reaches the arbiter of the voter.
func (m *haManager) voterRoute() (base string, client *http.Client, header http.Header, err error) {
	if m.Role() == "standby" {
		return "http://voter", &http.Client{Transport: &m.voterLine, Timeout: haVoterAnswerLimit}, http.Header{}, nil
	}
	standby, _ := m.activeWarm()
	id := m.voter()
	if id == "" || m.srv == nil || m.srv.herdr == nil {
		return "", nil, nil, errHAVoterGone
	}
	client, err = m.srv.herdr.Client(id)
	if err != nil {
		return "", nil, nil, errHAVoterGone
	}
	header = http.Header{}
	if standby.URL != "" {
		header.Set(haVoterURLHeader, standby.URL)
		header.Set(haVoterKeyHeader, haVoterKey(m.peerTokenFor(standby)))
	}
	return "http://node" + nodeHAVotePath, client, header, nil
}

// haVoterLine carries requests to a voter that comes for them.
type haVoterLine struct {
	mu     sync.Mutex
	asking int       // how many times the voter is waiting now
	seen   time.Time // and when it last was
	call   *voterRequest
	wake   chan struct{}
}

type voterRequest struct {
	voterCall
	answer chan voterCall
}

// there: the voter is waiting, or between two times.
func (l *haVoterLine) there() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asking > 0 || time.Since(l.seen) <= haVoterAnswerLimit
}

func (l *haVoterLine) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		defer r.Body.Close()
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
	}
	if !l.there() {
		return nil, errHAVoterGone
	}
	l.mu.Lock()
	call := &voterRequest{voterCall{ID: randomToken(), Path: r.URL.Path, Body: body}, make(chan voterCall, 1)}
	l.call = call
	if l.wake != nil {
		close(l.wake)
		l.wake = nil
	}
	l.mu.Unlock()
	select {
	case got := <-call.answer:
		return &http.Response{StatusCode: got.Status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(got.Body)), Request: r}, nil
	case <-r.Context().Done():
		l.mu.Lock()
		if l.call == call {
			l.call = nil
		}
		l.mu.Unlock()
		return nil, r.Context().Err()
	}
}

// next takes the answer to the last request and waits for another one.
func (l *haVoterLine) next(ctx context.Context, last voterCall) *voterCall {
	ctx, cancel := context.WithTimeout(ctx, haVoterAskHold)
	defer cancel()
	l.mu.Lock()
	l.asking++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.asking--
		l.seen = time.Now()
		l.mu.Unlock()
	}()
	for {
		l.mu.Lock()
		if l.call != nil && l.call.ID == last.ID {
			l.call.answer <- last
			l.call = nil
		}
		if l.call != nil {
			call := l.call.voterCall
			l.mu.Unlock()
			return &call
		}
		if l.wake == nil {
			l.wake = make(chan struct{})
		}
		wake := l.wake
		l.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil
		}
	}
}

// haVoterAsks answers the voter, which has the key from the primary.
func (s *Server) haVoterAsks(w http.ResponseWriter, r *http.Request) {
	m := s.ensureHA()
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(haVoterKeyHeader)), []byte(haVoterKey(m.PeerToken()))) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "not the voter of this standby"})
		return
	}
	var last voterCall
	if !decode(w, r, &last) {
		return
	}
	call := m.voterLine.next(r.Context(), last)
	if call == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, call)
}

// ---------------------------------------------------------------- on the voter

// haVoter is where the voter goes to ask, saved for after a restart.
type haVoter struct {
	mu      sync.Mutex
	dir     string
	arbiter http.Handler
	state   haVoterState
	stop    context.CancelFunc // while it asks
	client  *http.Client
}

type haVoterState struct {
	URL string `json:"url"`
	Key string `json:"key"`
}

func newHAVoter(dir string) *haVoter {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = func(req *http.Request) (*url.URL, error) { return hubProxy(req) }
	v := &haVoter{dir: dir, arbiter: NewHALeaseArbiterHandler("", nil, dir), client: &http.Client{Transport: base, Timeout: haVoterAskHold + haVoterAnswerLimit}}
	b, err := os.ReadFile(filepath.Join(dir, haVoterStateFile))
	if err == nil {
		err = json.Unmarshal(b, &v.state)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("ha voter: read its state: %v", err) // the primary sends it again
	}
	v.mu.Lock()
	v.askLocked()
	v.mu.Unlock()
	return v
}

// ServeHTTP is for the primary, through the tunnel.
func (v *haVoter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	http.StripPrefix(nodeHAVotePath, v.arbiter).ServeHTTP(w, r)
	next := haVoterState{r.Header.Get(haVoterURLHeader), r.Header.Get(haVoterKeyHeader)}
	v.mu.Lock()
	defer v.mu.Unlock()
	if next.URL != "" && next != v.state {
		v.stopLocked()
		v.state = next
		b, err := json.Marshal(next)
		if err == nil {
			err = writeAtomicVerifiedFile(v.dir, haVoterStateFile, b, 0o600, nil)
		}
		if err != nil {
			log.Printf("ha voter: save its state: %v", err)
		}
	}
	v.askLocked()
}

// askLocked keeps the voter asking while the primary allows a takeover.
func (v *haVoter) askLocked() {
	if !v.allowed() {
		v.stopLocked()
		return
	}
	if v.stop != nil || v.state.URL == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	v.stop = cancel
	go v.askStandby(ctx, v.state)
}

func (v *haVoter) stopLocked() {
	if v.stop != nil {
		v.stop()
		v.stop = nil
	}
}

func (v *haVoter) allowed() bool {
	var grant HALeaseGrant
	got := v.call(voterCall{Path: "/status"})
	return got.Status == http.StatusOK && json.Unmarshal(got.Body, &grant) == nil && grant.AutoPolicy != nil && grant.AutoPolicy.Enabled
}

func (v *haVoter) askStandby(ctx context.Context, to haVoterState) {
	var last voterCall
	for ctx.Err() == nil {
		call, err := v.askOnce(ctx, to, last)
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(haVoterRetry):
			}
			continue
		}
		last = voterCall{}
		if call.ID != "" {
			last = v.call(call)
		}
	}
}

func (v *haVoter) askOnce(ctx context.Context, to haVoterState, last voterCall) (call voterCall, err error) {
	b, err := json.Marshal(last)
	if err != nil {
		return call, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, to.URL+haVoterAskPath, bytes.NewReader(b))
	if err != nil {
		return call, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(haVoterKeyHeader, to.Key)
	resp, err := v.client.Do(req)
	if err != nil {
		return call, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return call, nil
	case http.StatusOK:
		return call, json.NewDecoder(io.LimitReader(resp.Body, haVoterMaxBytes)).Decode(&call)
	}
	return call, fmt.Errorf("the standby answered %d", resp.StatusCode)
}

// call has the arbiter answer here. A standby may only ask for the vote.
func (v *haVoter) call(c voterCall) voterCall {
	method := http.MethodGet
	if c.Path != "/status" {
		method = http.MethodPost
		var ask struct{ Reason string }
		if c.Path != "/acquire" || json.Unmarshal(c.Body, &ask) != nil || ask.Reason != "auto_failover" {
			return voterCall{ID: c.ID, Status: http.StatusForbidden}
		}
	}
	req, err := http.NewRequest(method, c.Path, bytes.NewReader(c.Body))
	if err != nil {
		return voterCall{ID: c.ID, Status: http.StatusBadRequest}
	}
	w := &voterAnswer{status: http.StatusOK, header: http.Header{}}
	v.arbiter.ServeHTTP(w, req)
	return voterCall{ID: c.ID, Status: w.status, Body: w.body.Bytes()}
}

type voterAnswer struct {
	status int
	header http.Header
	body   bytes.Buffer
}

func (w *voterAnswer) Header() http.Header         { return w.header }
func (w *voterAnswer) WriteHeader(status int)      { w.status = status }
func (w *voterAnswer) Write(b []byte) (int, error) { return w.body.Write(b) }
