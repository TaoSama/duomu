package duomu

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	cliRelayConnectTimeout = time.Second
	cliHubConnectTimeout   = 3 * time.Second
	cliHubSwitchTimeout    = 5 * time.Second
	cliWroteBeforeMargin   = 5 * time.Second
)

// The first fallback follows Go's normal proxy decision. On the one permitted
// pre-send retry, try the other route only for the worker's HTTPS hub.
func cliAlternateTransport(hub string) http.RoundTripper {
	u, err := url.Parse(hub)
	if err != nil || u.Scheme != "https" || isLoopbackHost(u.Hostname()) || u.Hostname() == "" {
		return nil
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base.Proxy == nil {
		return nil
	}
	current, err := base.Proxy(&http.Request{URL: u})
	if err != nil {
		return nil
	}
	var alternate *url.URL
	if current == nil {
		alternate, err = parseCodexProxy(cmp.Or(os.Getenv("HTTPS_PROXY"), os.Getenv("https_proxy")))
		if err != nil || alternate == nil {
			return nil
		}
	}
	transport := base.Clone()
	transport.Proxy = http.ProxyURL(alternate)
	transport.DisableKeepAlives = true
	return transport
}

// cliConnect sends the request to the hub, and to the other one after a switch.
// That takes a hub that did not carry it out: it says that it takes no writes, or
// it was never reached. What can be sent twice also moves on from a lost answer.
// When only the gateway of a hub answers, the other hub may know that it did not.
//
// A non-nil dialGuard is checked before every physical dial (local proxy, first
// hub dial and the pre-connection retry); once it reports false the request
// stops without its body ever reaching the wire.
func cliConnect(req *http.Request, hub, local string, dialGuard func() bool) (*http.Response, error) {
	others, sent := cliOtherHubs(hub), sinceBoot()
	resp, unsent, err := cliConnectHub(req, hub, local, len(others) > 0, dialGuard)
	if errors.Is(err, errCLIPairingChanged) || req.Context().Err() != nil {
		return resp, err
	}
	hasBody := req.Body != nil && req.Body != http.NoBody
	repeatable := canRetryLocalUIRead(req) || req.URL.Path == reportV2Path
	lost := err != nil || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout
	unsure := !repeatable && err == nil && resp.StatusCode == http.StatusBadGateway && !fromRelay(resp)
	if !unsent && !notWriting(resp) && !(repeatable && lost) && !unsure {
		return resp, err
	}
	if req.URL.Path == ledgerWritePath || hasBody && req.GetBody == nil { // for this computer only, or gone
		return resp, err
	}
	if others == nil {
		others = cliNamedHub(hub, resp)
	}
	for _, other := range others {
		if unsure && !cliWroteBefore(req.Context(), other, sent, hub) {
			continue
		}
		again := req.Clone(req.Context())
		if hasBody {
			var bodyErr error
			if again.Body, bodyErr = req.GetBody(); bodyErr != nil {
				return resp, errors.Join(err, bodyErr)
			}
		}
		got, unsent, gotErr := cliConnectHub(again, other, localNodeProxy(other), true, dialGuard)
		if gotErr == nil && !notWriting(got) && !fromRelay(got) {
			if resp != nil {
				resp.Body.Close()
			}
			return got, nil
		}
		if got != nil {
			got.Body.Close()
		}
		if !unsent && !repeatable && !notWriting(got) && !errors.Is(gotErr, errCLIPairingChanged) {
			if resp != nil {
				resp.Body.Close()
			}
			return nil, errors.Join(errCLIUnknownResult, gotErr)
		}
	}
	return resp, err
}

// errCLIUnknownResult is on a write that a hub got but did not answer.
var errCLIUnknownResult = errors.New("结果不明：命令可能已经执行，先核对再决定要不要重发")

// fromRelay tells that the answer is not from a hub, but from the relay of this
// computer, which got none.
func fromRelay(resp *http.Response) bool {
	return resp.StatusCode == http.StatusBadGateway && resp.Header.Get(localProxyErrorHeader) == "1"
}

// cliWroteBefore tells that the hub took writes already when the command was sent.
// Then the one that it stands in for cannot have carried it out, unless both are
// addresses of the same hub. Neither side needs the time of day.
func cliWroteBefore(ctx context.Context, hub string, sent time.Duration, insteadOf string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*cliHubSwitchTimeout) // leave some of the time to send it
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/api/ha/probe?instead_of="+url.QueryEscape(insteadOf), nil)
	if err != nil {
		return false
	}
	resp, _, err := cliConnectHub(req, hub, localNodeProxy(hub), true, nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var probe struct {
		WritingMS int64 `json:"writing_ms"` // an older version has none
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&probe) != nil {
		return false
	}
	return time.Duration(probe.WritingMS)*time.Millisecond > sinceBoot()-sent+cliWroteBeforeMargin
}

func notWriting(resp *http.Response) bool {
	return resp != nil && resp.Header.Get(haNotWritingHeader) != ""
}

// cliOtherHubs are those that the paired one has named to this computer.
func cliOtherHubs(hub string) []string {
	c, ok := loadNodeConfigFrom(cliNodeDir())
	hubs := c.hubCandidates()
	if !ok || !slices.Contains(hubs, hub) {
		return nil
	}
	return slices.DeleteFunc(hubs, func(u string) bool { return u == hub })
}

// cliNamedHub is for the computer of a hub, which has no such list: the answer
// says who takes writes. The token of the hub itself is not for others.
func cliNamedHub(hub string, resp *http.Response) []string {
	if _, managed := lookupDuomuEnv("CALLER_TOKEN"); !managed || !notWriting(resp) {
		return nil
	}
	if _, paired := loadNodeConfigFrom(cliNodeDir()); paired {
		return nil
	}
	u, err := normalizeHAURL(resp.Header.Get(haNotWritingHeader))
	if err != nil || u == hub {
		return nil
	}
	return []string{u}
}

// cliConnectHub only retries writes before acquiring a connection. It reports
// whether the hub was never reached. With hasOther there is one to turn to, so it
// does not take all the time to connect.
func cliConnectHub(req *http.Request, hub, local string, hasOther bool, dialGuard func() bool) (_ *http.Response, unsent bool, _ error) {
	dialAllowed := func() bool { return dialGuard == nil || dialGuard() }
	client := &http.Client{}
	isolated := isolatedNodeDir() != "" && (local != "" || strings.HasPrefix(hub, "https://"))
	if isolated {
		// A redirect can replay a POST or send the caller to another service.
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	attempt := func(base string) (*http.Response, bool, error) {
		var connecting, connected atomic.Bool
		ctx := req.Context()
		var deadline *time.Timer
		if isolated || hasOther {
			budget := cliHubSwitchTimeout
			if base == local {
				budget = cliRelayConnectTimeout
			} else if isolated {
				budget = cliHubConnectTimeout
			}
			var cancel context.CancelCauseFunc
			ctx, cancel = context.WithCancelCause(ctx)
			deadline = time.AfterFunc(budget, func() { cancel(context.DeadlineExceeded) })
			defer deadline.Stop()
		}
		trace := &httptrace.ClientTrace{
			GetConn: func(string) { connecting.Store(true) },
			GotConn: func(httptrace.GotConnInfo) {
				connected.Store(true)
				if deadline != nil {
					deadline.Stop()
				}
			},
		}
		r := req.Clone(httptrace.WithClientTrace(ctx, trace))
		u, err := url.Parse(base + req.URL.RequestURI())
		if err != nil {
			return nil, false, err
		}
		r.URL, r.Host = u, u.Host
		if req.Body != nil && req.Body != http.NoBody {
			// The caller owns the reader. A failed dial can close the
			// request body, but cannot consume any of its bytes.
			r.Body = io.NopCloser(req.Body)
		}
		resp, err := client.Do(r)
		return resp, err != nil && connecting.Load() && !connected.Load() && req.Context().Err() == nil, err
	}
	if local != "" {
		if !dialAllowed() {
			return nil, false, errCLIPairingChanged
		}
		resp, retry, err := attempt(local)
		relayFailed := err != nil || fromRelay(resp)
		if !retry && !(isolated && relayFailed && canRetryLocalUIRead(req) && req.Context().Err() == nil) {
			return resp, err == nil && resp.Header.Get(localProxyUnsentHeader) == "1", err
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	if !dialAllowed() {
		return nil, false, errCLIPairingChanged
	}
	resp, retry, err := attempt(hub)
	if !retry {
		return resp, false, err
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, true, req.Context().Err()
	case <-timer.C:
	}
	if !dialAllowed() {
		return nil, false, errCLIPairingChanged
	}
	if isolated {
		client.Transport = cliAlternateTransport(hub)
	}
	return attempt(hub)
}
