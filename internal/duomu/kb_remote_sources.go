package duomu

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const kbSourcesPath = "/api/super/kb-source/"
const kbSourceGrantHeader = "X-Duomu-KB-Source-Grant"
const kbEpochHeader = "X-Duomu-KB-Epoch"
const kbWorkbenchPageSize = 8
const kbRemoteWorkbenchInterval = time.Minute
const kbRemoteWorkbenchRetryDelay = 250 * time.Millisecond

var kbRemoteWorkbenchBackoffs = [...]time.Duration{
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

var errKBSourceReply = errors.New("知识库来源不可用")
var errKBSourceNotFound = fmt.Errorf("%w (HTTP %d)", errKBSourceReply, http.StatusNotFound)
var errKBSourceUnavailable = fmt.Errorf("%w (HTTP %d)", errKBSourceReply, http.StatusServiceUnavailable)

type kbRemoteSources struct {
	node           nodeConfig
	activeHub      atomic.Pointer[string]
	epoch          atomic.Uint64
	grant          atomic.Pointer[string]
	workbenchNext  atomic.Int64
	workbenchFails atomic.Int32
}

func (s *kbRemoteSources) setActiveHub(hub string) {
	if s == nil {
		return
	}
	clean := strings.TrimRight(strings.TrimSpace(hub), "/")
	s.activeHub.Store(&clean)
	kbSourceHTTPClient.CloseIdleConnections()
}

func (s *kbRemoteSources) hubURL() string {
	if s == nil {
		return ""
	}
	if active := s.activeHub.Load(); active != nil && *active != "" {
		return *active
	}
	return strings.TrimRight(strings.TrimSpace(s.node.Hub), "/")
}

func kbRemoteWorkbenchBackoffDelay(failures int32) time.Duration {
	if failures <= 1 {
		return kbRemoteWorkbenchBackoffs[0]
	}
	if int(failures) >= len(kbRemoteWorkbenchBackoffs) {
		return kbRemoteWorkbenchBackoffs[len(kbRemoteWorkbenchBackoffs)-1]
	}
	return kbRemoteWorkbenchBackoffs[failures-1]
}

type kbSourceTransport struct {
	mu      sync.Mutex
	current *http.Transport
	newBase func() *http.Transport
}

func newKBSourceTransport(newBase func() *http.Transport) *kbSourceTransport {
	return &kbSourceTransport{
		current: newBase(),
		newBase: newBase,
	}
}

func (t *kbSourceTransport) transport() *http.Transport {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current == nil {
		t.current = t.newBase()
	}
	return t.current
}

func (t *kbSourceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.transport().RoundTrip(req)
}

func (t *kbSourceTransport) CloseIdleConnections() {
	t.reset(nil)
}

// reset swaps in a fresh Transport before closing idle connections on the old
// one so an HTTP/2 connection whose timed-out stream is still tearing down
// asynchronously can never be reused by the next request.
func (t *kbSourceTransport) reset(failed *http.Transport) {
	t.mu.Lock()
	old := t.current
	if old == nil || (failed != nil && old != failed) {
		t.mu.Unlock()
		return
	}
	t.current = t.newBase()
	t.mu.Unlock()
	old.CloseIdleConnections()
}

func newKBSourceBaseTransport() *http.Transport {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = func(req *http.Request) (*url.URL, error) { return hubProxy(req) }
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: -1,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     15 * time.Second,
			Interval: 5 * time.Second,
			Count:    3,
		},
		Control: setLocalUITCPTimeout(60 * time.Second),
	}
	base.DialContext = dialer.DialContext
	base.ForceAttemptHTTP2 = true
	base.TLSHandshakeTimeout = 10 * time.Second
	base.IdleConnTimeout = 60 * time.Second
	base.HTTP2 = &http.HTTP2Config{
		SendPingTimeout:  5 * time.Second,
		PingTimeout:      15 * time.Second,
		WriteByteTimeout: 60 * time.Second,
	}
	return base
}

func newKBSourceClient(newBase func() *http.Transport) *http.Client {
	return &http.Client{
		Transport: newKBSourceTransport(newBase),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var kbSourceHTTPClient = newKBSourceClient(newKBSourceBaseTransport)

func resetKBSourceClient(client *http.Client, failed *http.Transport) {
	if tr, ok := client.Transport.(*kbSourceTransport); ok {
		tr.reset(failed)
		return
	}
	client.CloseIdleConnections()
}

func (p *kbPlacement) sourceGrant(machine string, epoch uint64) string {
	h := hmac.New(sha256.New, []byte(p.sourceSecret))
	fmt.Fprintf(h, "%q/%d", machine, epoch)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *kbRemoteSources) post(ctx context.Context, action string, in, out any) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.hubURL()+kbSourcesPath+action, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.node.Token)
	setDualHeader(req.Header, kbEpochHeader, strconv.FormatUint(s.epoch.Load(), 10))
	grant := s.grant.Load()
	if grant == nil || *grant == "" {
		return errKBSourceReply
	}
	setDualHeader(req.Header, kbSourceGrantHeader, *grant)
	client := kbSourceHTTPClient
	var usedBase *http.Transport
	if pool, ok := client.Transport.(*kbSourceTransport); ok {
		usedBase = pool.transport()
	}
	resp, err := client.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			resetKBSourceClient(client, usedBase)
		}
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return errKBSourceNotFound
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		if resp.StatusCode >= http.StatusInternalServerError {
			resetKBSourceClient(client, usedBase)
		}
		if resp.StatusCode == http.StatusServiceUnavailable {
			return errKBSourceUnavailable
		}
		return fmt.Errorf("%w (HTTP %d)", errKBSourceReply, resp.StatusCode)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
	resp.Body.Close()
	if err != nil && !errors.Is(err, context.Canceled) {
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) {
			resetKBSourceClient(client, usedBase)
		}
	}
	return err
}

type kbOriginalRequest struct {
	Ref     string `json:"ref"`
	Locator string `json:"locator"`
}

type kbWorkbenchPage struct {
	Events []kbEvent `json:"events"`
	Next   string    `json:"next,omitempty"`
}

func (s *kbRemoteSources) workbenchDocs(ctx context.Context, consume func(kbEvent) error) (scanErr error) {
	if time.Now().Before(time.Unix(0, s.workbenchNext.Load())) {
		return nil
	}
	defer func() {
		if scanErr != nil && !errors.Is(scanErr, context.Canceled) {
			fails := s.workbenchFails.Add(1)
			s.workbenchNext.Store(time.Now().Add(kbRemoteWorkbenchBackoffDelay(fails)).UnixNano())
		}
	}()
	retried := false
	for after := ""; ; {
		var page kbWorkbenchPage
		input := map[string]string{"after": after}
		err := s.post(ctx, "workbench", input, &page)
		if (errors.Is(err, errKBSourceNotFound) || errors.Is(err, errKBSourceUnavailable)) && !retried {
			// The owner can start scanning before the hub receives its activation reply.
			retried = true
			timer := time.NewTimer(kbRemoteWorkbenchRetryDelay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
			err = s.post(ctx, "workbench", input, &page)
		}
		if err != nil {
			return err
		}
		for _, event := range page.Events {
			if err := consume(event); err != nil {
				return err
			}
		}
		if page.Next == "" {
			s.workbenchFails.Store(0)
			s.workbenchNext.Store(time.Now().Add(kbRemoteWorkbenchInterval).UnixNano())
			return nil
		}
		if page.Next <= after {
			return errKBSourceReply
		}
		after = page.Next
	}
}

func (p *kbPlacement) registerSources(mux *http.ServeMux) {
	mux.HandleFunc("POST "+kbSourcesPath+"{action}", p.serveSource)
}

func (v *kbPlacementView) hasSourceLease() bool {
	return v.Stage == kbPlacementReady && (v.Status == kbStatusOn || v.Status == kbStatusStarting) &&
		time.Now().Before(v.LeaseUntil)
}

func (p *kbPlacement) serveSource(w http.ResponseWriter, r *http.Request) {
	_, device := p.host.identity(r)
	epoch, err := strconv.ParseUint(getDualHeader(r.Header, kbEpochHeader), 10, 64)
	state := p.view.Load()
	if err != nil || !p.host.currentSuper().kb.currentSettings().Enabled || device == nil || device.Kind != "machine" ||
		state == nil || device.ID != state.Machine || epoch != state.Epoch ||
		!hmac.Equal([]byte(getDualHeader(r.Header, kbSourceGrantHeader)), []byte(p.sourceGrant(state.Machine, epoch))) {
		http.NotFound(w, r)
		return
	}
	if !state.hasSourceLease() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库来源节点尚未就绪"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	w.Header().Set("Cache-Control", "no-store")
	var out any
	switch r.PathValue("action") {
	case "describe":
		var input []kbSourceLookup
		if !decode(w, r, &input) {
			return
		}
		if len(input) > kbSourceLookupLimit {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "来源查询超出批量上限"})
			return
		}
		allowed := make([]bool, len(input))
		for i := range input {
			allowed[i] = strings.HasPrefix(input[i].Source, kbWorkbenchSourcePrefix)
			if !allowed[i] {
				if allowed[i], err = p.sourcePermitted(input[i].Source, input[i].Ref, input[i].Locator); err != nil {
					kbRuntimeError(w, err)
					return
				}
			}
			if !allowed[i] {
				input[i].Line = nil
			}
		}
		enriched, describeErr := p.host.describeKBSourceViews(input)
		if describeErr == nil {
			for i, row := range enriched {
				if !allowed[i] {
					enriched[i] = kbSourceView{Source: row.Source, Ref: row.Ref, Locator: row.Locator}
				}
			}
		}
		out, err = enriched, describeErr
	case "original":
		var input kbOriginalRequest
		if !decode(w, r, &input) {
			return
		}
		permitted, permitErr := p.sourcePermitted("ext:"+larkxID, input.Ref, input.Locator)
		if permitErr != nil {
			kbRuntimeError(w, permitErr)
			return
		}
		if !permitted {
			http.NotFound(w, r)
			return
		}
		out, err = p.host.readKBSourceOriginal(r.Context(), input.Ref, input.Locator)
		if err == nil {
			// The permit can expire while the original is read.
			if permitted, err = p.sourcePermitted("ext:"+larkxID, input.Ref, input.Locator); err == nil && !permitted {
				http.NotFound(w, r)
				return
			}
		}
	case "workbench":
		var input struct{ After string }
		if !decode(w, r, &input) {
			return
		}
		out, err = p.host.currentSuper().readKBWorkbenchPage(r.Context(), input.After)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		kbRuntimeError(w, err)
		return
	}
	current := p.view.Load()
	if current == nil || current.Machine != device.ID || current.Epoch != epoch || !p.host.currentSuper().kb.currentSettings().Enabled {
		http.NotFound(w, r)
		return
	}
	if !current.hasSourceLease() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "知识库来源节点尚未就绪"})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (sp *Super) readKBWorkbenchPage(ctx context.Context, after string) (kbWorkbenchPage, error) {
	page := kbWorkbenchPage{}
	wb := sp.wb
	if wb == nil {
		return page, nil
	}
	modules := slices.Clone(wb.config().Modules)
	slices.SortFunc(modules, func(a, b WBModule) int { return strings.Compare(a.ID, b.ID) })
	for _, m := range modules {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		if m.ID <= after || m.Share != wbShareKeep || m.Sensitive {
			continue
		}
		if len(page.Events) == kbWorkbenchPageSize {
			page.Next = page.Events[len(page.Events)-1].Ref
			break
		}
		ev, ok := kbWorkbenchEvent(wb, m)
		if ok {
			page.Events = append(page.Events, ev)
		}
	}
	return page, nil
}
