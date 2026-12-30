package duomu

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const (
	cliRelayConnectTimeout = time.Second
	cliHubConnectTimeout   = 3 * time.Second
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

// cliConnect only retries writes before acquiring a connection. A
// non-nil dialGuard is checked before every physical dial (local proxy, first
// hub dial and the pre-connection retry); once it reports false the request
// stops without its body ever reaching the wire.
func cliConnect(req *http.Request, hub, local string, dialGuard func() bool) (*http.Response, error) {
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
		if isolated {
			budget := cliHubConnectTimeout
			if base == local {
				budget = cliRelayConnectTimeout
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
			return nil, errCLIPairingChanged
		}
		resp, retry, err := attempt(local)
		relayFailed := err != nil || (resp.StatusCode == http.StatusBadGateway && resp.Header.Get(localProxyErrorHeader) == "1")
		if !retry && !(isolated && relayFailed && canRetryLocalUIRead(req) && req.Context().Err() == nil) {
			return resp, err
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	if !dialAllowed() {
		return nil, errCLIPairingChanged
	}
	resp, retry, err := attempt(hub)
	if !retry {
		return resp, err
	}
	timer := time.NewTimer(200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-timer.C:
	}
	if !dialAllowed() {
		return nil, errCLIPairingChanged
	}
	if isolated {
		client.Transport = cliAlternateTransport(hub)
	}
	resp, _, err = attempt(hub)
	return resp, err
}
