package duomu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNodeTunnelFencedResponse(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{503, `{"error":"standby","code":"ha_fenced"}`, errHubFenced},
		{503, `{"code":"router_node_unavailable"}`, nil},
		{503, "ha_fenced", nil},
		{503, "", nil},
		{502, `{"code":"ha_fenced"}`, nil},
		{401, `{"error":"unauthorized"}`, errRevoked},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			if _, err := w.Write([]byte(tc.body)); err != nil {
				t.Error(err)
			}
		}))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = openNodeTunnel(req, nodeWebSocketUpgrade)
		server.Close()
		if err == nil || errors.Is(err, errHubFenced) != (tc.want == errHubFenced) || errors.Is(err, errRevoked) != (tc.want == errRevoked) {
			t.Errorf("%d %s: got %v, want sentinel %v", tc.status, tc.body, err, tc.want)
		}
	}
}

func TestNodeReconnectBackoff(t *testing.T) {
	failure := errors.New("connection failed")
	for _, tc := range []struct {
		name    string
		hubs    int
		pattern []error
		seconds []int
	}{
		{"alternating", 2, []error{failure, errHubFenced}, []int{1, 1, 2, 1, 4, 1, 8, 1, 16, 1, 32, 1, 32, 1}},
		{"two standbys", 3, []error{failure, errHubFenced, errHubFenced}, []int{1, 1, 1, 2, 1, 1, 4, 1, 1}},
		{"all fenced", 2, []error{errHubFenced}, []int{1, 1, 1, 2, 1, 4, 1, 8, 1, 16, 1, 32, 1, 32}},
		{"single fenced", 1, []error{errHubFenced}, []int{1, 2, 4, 8, 16, 32, 32}},
		{"ordinary failures", 2, []error{failure}, []int{1, 2, 4, 8, 16, 32, 32}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b nodeReconnectBackoff
			for i, seconds := range tc.seconds {
				if got := b.next(tc.pattern[i%len(tc.pattern)], tc.hubs); got != time.Duration(seconds)*time.Second {
					t.Fatalf("attempt %d: got %s, want %ds", i+1, got, seconds)
				}
			}
			b = nodeReconnectBackoff{}
			if got := b.next(failure, tc.hubs); got != time.Second {
				t.Fatalf("after reset: got %s, want 1s", got)
			}
		})
	}
}

func TestNodeReconnectStateShortDisconnectRetriesPrimaryOnce(t *testing.T) {
	const (
		primary = "https://primary.example.com"
		standby = "https://standby.example.com"
	)
	hubs := []string{primary, standby}
	kaErr := errors.New("keepalive timeout")
	now := time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)

	st := nodeReconnectState{jitter: func(span time.Duration) time.Duration { return span / 2 }}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("initial target = %q, want %q", got, primary)
	}

	// Connected for 25s (<1m) then hit keepalive timeout: stay on primary once with fast first delay.
	if delay := st.onDisconnect(now, hubs, primary, kaErr, true, 25*time.Second); delay != 900*time.Millisecond {
		t.Fatalf("first short disconnect delay = %s, want 900ms", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("after first short disconnect target = %q, want %q (must not touch standby)", got, primary)
	}

	// Reconnects and drops again within <1m (elapsed 26s >= 15s ramp): same-hub retry budget (1) is spent so it rotates to standby.
	now = now.Add(26 * time.Second)
	if delay := st.onDisconnect(now, hubs, primary, kaErr, true, 25*time.Second); delay != 2100*time.Millisecond {
		t.Fatalf("second short disconnect delay = %s, want 2.1s", delay)
	}
	if got := st.target(hubs, primary); got != standby {
		t.Fatalf("after exhausted same-hub retries target = %q, want %q", got, standby)
	}

	// Standby answers 503 ha_fenced -> rotates back to primary quickly (0.4-0.8s).
	now = now.Add(2 * time.Second)
	if delay := st.onDisconnect(now, hubs, standby, errHubFenced, false, 100*time.Millisecond); delay != 600*time.Millisecond {
		t.Fatalf("standby fenced delay = %s, want 600ms", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("after standby fenced target = %q, want %q", got, primary)
	}

	// Once a stable (>1m) session occurs, backoff, fast window, and same-hub retry budget reset.
	now = now.Add(2 * time.Minute)
	if delay := st.onDisconnect(now, hubs, primary, kaErr, true, 2*time.Minute); delay != 900*time.Millisecond {
		t.Fatalf("after stable session delay = %s, want 900ms", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("after stable session target = %q, want %q", got, primary)
	}
	// A subsequent short disconnect gets the 1 same-hub retry again.
	now = now.Add(26 * time.Second)
	if delay := st.onDisconnect(now, hubs, primary, kaErr, true, 25*time.Second); delay != 900*time.Millisecond {
		t.Fatalf("short disconnect after stable reset delay = %s, want 900ms", delay)
	}
	if got := st.target(hubs, primary); got != primary {
		t.Fatalf("target after reset short disconnect = %q, want %q", got, primary)
	}
}

func TestNodeReconnectStateFastWindowAndLongOutageBackoff(t *testing.T) {
	const (
		primary = "https://primary.example.com"
		standby = "https://standby.example.com"
	)
	hubs := []string{primary, standby}
	err502 := errors.New("hub answered 502 Bad Gateway")
	t0 := time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)

	t.Run("fast window focuses on primary during standby fenced cooldown then backs off after 45s", func(t *testing.T) {
		st := nodeReconnectState{jitter: func(span time.Duration) time.Duration { return span }} // max of range
		now := t0

		// Stable session disconnects -> fast first retry to primary (1s max).
		d := st.onDisconnect(now, hubs, primary, errors.New("EOF"), true, 5*time.Minute)
		if d != nodeFastFirstDelayMax || st.target(hubs, primary) != primary {
			t.Fatalf("t=0: delay=%s target=%s", d, st.target(hubs, primary))
		}
		now = now.Add(d)

		// Attempt 1 on primary fails -> rotate to standby (2s max).
		d = st.onDisconnect(now, hubs, primary, err502, false, 50*time.Millisecond)
		if d != nodeFastRetryDelayMax || st.target(hubs, primary) != standby {
			t.Fatalf("after primary fail: delay=%s target=%s", d, st.target(hubs, primary))
		}
		now = now.Add(d)

		// Attempt 2 on standby gets 503 ha_fenced -> skip standby for 2s, back to primary (800ms max).
		d = st.onDisconnect(now, hubs, standby, errHubFenced, false, 50*time.Millisecond)
		if d != nodeFastFencedDelayMax || st.target(hubs, primary) != primary {
			t.Fatalf("after standby fenced: delay=%s target=%s", d, st.target(hubs, primary))
		}
		now = now.Add(d)

		// Next retry within 2s cooldown stays on primary without hitting standby immediately.
		d = st.onDisconnect(now, hubs, primary, err502, false, 50*time.Millisecond)
		if d != nodeFastRetryDelayMax || st.target(hubs, primary) != primary {
			t.Fatalf("cooldown retry at +%s: delay=%s target=%s, want 2s primary", now.Sub(t0), d, st.target(hubs, primary))
		}
		now = now.Add(d)

		// Once 2s cooldown expires, standby is probed again promptly (fast 2-6s failover).
		d = st.onDisconnect(now, hubs, primary, err502, false, 50*time.Millisecond)
		if d != nodeFastRetryDelayMax || st.target(hubs, primary) != standby {
			t.Fatalf("after cooldown expired at +%s: delay=%s target=%s, want standby", now.Sub(t0), d, st.target(hubs, primary))
		}

		// Past 15s ramp: retry delay widens to [1.6s, 2.6s] while staying in fast window.
		now = t0.Add(nodeFastRampAfter + time.Second)
		st.hubIdx = 0
		d = st.onDisconnect(now, hubs, primary, err502, false, 50*time.Millisecond)
		if d != nodeFastMidDelayMax {
			t.Fatalf("mid-window delay at +%s: got %s, want %s", now.Sub(t0), d, nodeFastMidDelayMax)
		}

		// Past 45s fast window: transitions smoothly to exponential backoff (4s -> 8s -> 16s -> 32s).
		now = t0.Add(nodeFastReconnectWindow + time.Second)
		wantDelays := []struct {
			hub       string
			err       error
			wantDelay time.Duration
			wantNext  string
		}{
			{primary, err502, 4 * time.Second, standby},
			{standby, errHubFenced, 1 * time.Second, primary},
			{primary, err502, 8 * time.Second, standby},
			{standby, errHubFenced, 1 * time.Second, primary},
			{primary, err502, 16 * time.Second, standby},
			{standby, errHubFenced, 1 * time.Second, primary},
			{primary, err502, 32 * time.Second, standby},
		}
		st.hubIdx = 0
		for i, tc := range wantDelays {
			got := st.onDisconnect(now, hubs, tc.hub, tc.err, false, 50*time.Millisecond)
			if got != tc.wantDelay || st.target(hubs, primary) != tc.wantNext {
				t.Fatalf("post-window step %d: delay=%s next=%s, want %s %s", i+1, got, st.target(hubs, primary), tc.wantDelay, tc.wantNext)
			}
			now = now.Add(got)
		}
	})

	t.Run("all hubs fenced exits fast window and backs off exponentially", func(t *testing.T) {
		st := nodeReconnectState{jitter: func(span time.Duration) time.Duration { return span }}
		now := t0
		_ = st.onDisconnect(now, hubs, primary, errors.New("EOF"), true, 5*time.Minute)
		now = now.Add(time.Second)

		// Primary returns 503 ha_fenced -> fast hop to standby.
		d := st.onDisconnect(now, hubs, primary, errHubFenced, false, 50*time.Millisecond)
		if d != nodeFastFencedDelayMax || st.target(hubs, primary) != standby {
			t.Fatalf("primary fenced: delay=%s next=%s", d, st.target(hubs, primary))
		}
		now = now.Add(d)

		// Standby ALSO returns 503 ha_fenced -> cluster fully fenced, exits fast window into standard backoff.
		d = st.onDisconnect(now, hubs, standby, errHubFenced, false, 50*time.Millisecond)
		if d != time.Second || !st.fastSince.IsZero() {
			t.Fatalf("both fenced: delay=%s fastSince=%v, want 1s and cleared fastSince", d, st.fastSince)
		}
		// Subsequent all-fenced rounds must ramp exponentially up to 32s.
		var maxSeen time.Duration
		for i := 0; i < 12; i++ {
			now = now.Add(d)
			d = st.onDisconnect(now, hubs, st.target(hubs, primary), errHubFenced, false, 50*time.Millisecond)
			if d > maxSeen {
				maxSeen = d
			}
		}
		if maxSeen < 16*time.Second {
			t.Fatalf("expected exponential backoff when all hubs fenced, max delay = %s", maxSeen)
		}
	})

	t.Run("cold boot without prior connection uses standard exponential backoff", func(t *testing.T) {
		st := nodeReconnectState{jitter: func(span time.Duration) time.Duration { return span }}
		now := t0
		want := []time.Duration{1 * time.Second, 1 * time.Second, 2 * time.Second, 1 * time.Second, 4 * time.Second, 1 * time.Second, 8 * time.Second}
		for i, w := range want {
			hub := st.target(hubs, primary)
			err := err502
			if hub == standby {
				err = errHubFenced
			}
			got := st.onDisconnect(now, hubs, hub, err, false, 50*time.Millisecond)
			if got != w {
				t.Fatalf("cold boot step %d (%s): got %s, want %s", i+1, hub, got, w)
			}
			now = now.Add(got)
		}
	})
}

func TestNodeReconnectStateFailoverWhenPrimaryDead(t *testing.T) {
	const (
		primary = "https://primary.example.com"
		standby = "https://standby.example.com"
	)
	hubs := []string{primary, standby}
	dialErr := errors.New("dial tcp: connection refused")
	now := time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)

	t.Run("after short connected session primary dies", func(t *testing.T) {
		st := nodeReconnectState{jitter: func(span time.Duration) time.Duration { return span / 2 }}
		// Connected 25s then dropped: 1 quick same-hub retry.
		if delay := st.onDisconnect(now, hubs, primary, errors.New("EOF"), true, 25*time.Second); delay != 900*time.Millisecond {
			t.Fatalf("delay = %s, want 900ms", delay)
		}
		if got := st.target(hubs, primary); got != primary {
			t.Fatalf("target = %q, want %q", got, primary)
		}
		// That 1 retry fails to connect -> immediately rotate to standby.
		now = now.Add(time.Second)
		if delay := st.onDisconnect(now, hubs, primary, dialErr, false, 200*time.Millisecond); delay != 1600*time.Millisecond {
			t.Fatalf("failed retry delay = %s, want 1.6s", delay)
		}
		if got := st.target(hubs, primary); got != standby {
			t.Fatalf("target after dead primary retry = %q, want %q", got, standby)
		}
	})

	t.Run("after stable session primary dies", func(t *testing.T) {
		st := nodeReconnectState{jitter: func(span time.Duration) time.Duration { return span / 2 }}
		if delay := st.onDisconnect(now, hubs, primary, errors.New("EOF"), true, 5*time.Minute); delay != 900*time.Millisecond {
			t.Fatalf("delay = %s, want 900ms", delay)
		}
		if got := st.target(hubs, primary); got != primary {
			t.Fatalf("target = %q, want %q", got, primary)
		}
		// Single retry fails -> rotate to standby.
		now = now.Add(time.Second)
		if delay := st.onDisconnect(now, hubs, primary, dialErr, false, 200*time.Millisecond); delay != 1600*time.Millisecond {
			t.Fatalf("delay = %s, want 1.6s", delay)
		}
		if got := st.target(hubs, primary); got != standby {
			t.Fatalf("target = %q, want %q", got, standby)
		}
		// Standby connects stably; even if hubs list is not reordered, staying on standby works.
		now = now.Add(5 * time.Minute)
		if delay := st.onDisconnect(now, hubs, standby, errors.New("EOF"), true, 5*time.Minute); delay != 900*time.Millisecond {
			t.Fatalf("standby stable disconnect delay = %s, want 900ms", delay)
		}
		if got := st.target(hubs, primary); got != standby {
			t.Fatalf("target after stable standby disconnect = %q, want %q", got, standby)
		}
		// If hubs list IS reordered to [standby, primary], still tracks standby accurately.
		reordered := []string{standby, primary}
		now = now.Add(5 * time.Minute)
		if delay := st.onDisconnect(now, reordered, standby, errors.New("EOF"), true, 5*time.Minute); delay != 900*time.Millisecond {
			t.Fatalf("reordered delay = %s, want 900ms", delay)
		}
		if got := st.target(reordered, primary); got != standby {
			t.Fatalf("reordered target = %q, want %q", got, standby)
		}
	})
}

func TestNodeReconnectLogSanitizesURLAndToken(t *testing.T) {
	const secret = "tok-super-secret-12345"
	const urlPass = "s3cr3tP@ssword!"
	rawPrimary := "https://admin:pass123@hub.example.com:8443/base/?token=" + secret + "#frag"
	rawStandby := "https://standby.example.com?access_token=" + secret

	if got := sanitizeHubLogURL(rawPrimary); got != "https://hub.example.com:8443/base" {
		t.Fatalf("sanitizeHubLogURL = %q, want https://hub.example.com:8443/base", got)
	}
	if got := sanitizeHubLogURL("https://admin:" + urlPass + "@bad host:443"); got != "(invalid hub url)" {
		t.Fatalf("sanitizeHubLogURL invalid with password = %q", got)
	}

	line1 := formatNodeReconnectLog(rawPrimary, rawPrimary, true, errors.New("keepalive timeout"), secret, 2*time.Second)
	if !strings.Contains(line1, "https://hub.example.com:8443/base") || !strings.Contains(line1, "连接断开") || strings.Contains(line1, secret) || strings.Contains(line1, "pass123") {
		t.Fatalf("unexpected same-hub disconnect log: %q", line1)
	}

	line2 := formatNodeReconnectLog(rawStandby, rawPrimary, false, fmt.Errorf("hub answered 503 ha_fenced (bearer %s)", secret), secret, time.Second)
	if !strings.Contains(line2, "https://standby.example.com") || !strings.Contains(line2, "https://hub.example.com:8443/base") || !strings.Contains(line2, "连接失败") || strings.Contains(line2, secret) || strings.Contains(line2, "pass123") {
		t.Fatalf("unexpected switch-hub failure log: %q", line2)
	}

	line3 := formatNodePausedDisconnectLog(rawPrimary, true, errors.New("EOF"), secret)
	if !strings.Contains(line3, "https://hub.example.com:8443/base") || strings.Contains(line3, secret) {
		t.Fatalf("unexpected paused disconnect log: %q", line3)
	}

	// Malformed URLs with embedded credentials (quotes, spaces, commas, URL encoding,
	// newlines, multi-line concatenation, and "://" inside passwords) must never leak.
	for _, tc := range []struct {
		name   string
		rawErr string
		leaks  []string
	}{
		{"space_in_host", `parse "https://admin:` + urlPass + `@bad host:443/api/node/connect": invalid character " " in host name`, []string{urlPass, "admin:"}},
		{"at_and_space", `parse "https://admin:p@ss word@bad host/api": invalid character " " in host name`, []string{"p@ss word", "admin:"}},
		{"slash_query_hash", `parse "https://admin:p/a?s#s@hub.example.com/api": invalid port`, []string{"p/a?s#s", "admin:"}},
		{"numeric_slash_query_hash", `parse "https://admin:123/a?s#s@hub.example.com/api": failed`, []string{"123/a?s#s", "admin:"}},
		{"at_then_slash", `parse "https://admin:p@ss/foo@hub.example.com/api": failed`, []string{"p@ss/foo", "admin:"}},
		{"proxy_url_space", `proxy setting: invalid proxy URL "http://proxyuser:` + urlPass + `@bad proxy:8118"`, []string{urlPass, "proxyuser:"}},
		{"bad_port", `Get "https://admin:` + urlPass + `@hub.example.com:badport/api": dial error`, []string{urlPass, "admin:"}},
		{"query_token", `Get "https://admin:pass123@hub.example.com:8443/base?token=` + secret + `": dial error`, []string{"pass123", "admin:", secret}},
		{"unquoted_space_comma_quotes", `dial https://admin:my secret,pass'1"2@hub.example.com/api failed`, []string{"my secret", "pass'1", "admin:"}},
		{"unquoted_numeric_space", `dial https://admin:1234 secret@hub.example.com/api failed`, []string{"1234 secret", "1234", "admin:"}},
		{"unquoted_comma", `dial https://admin:comma,secret@hub.example.com/api, retry`, []string{"comma,secret", "comma", "secret", "admin:"}},
		{"quoted_escaped_quote", `Get "https://admin:escaped\"secret, tail@hub.example.com/api": dial error`, []string{"escaped", "secret", "tail", "admin:"}},
		{"quoted_raw_quote", `Get "https://admin:raw"quote, secret@hub.example.com/api": dial error`, []string{"raw\"quote", "quote", "secret", "admin:"}},
		{"single_quoted_raw_quote", `Get 'https://admin:raw'squote, secret@hub.example.com/api': dial error`, []string{"raw'squote", "squote", "secret", "admin:"}},
		{"backtick_quoted_password", "Get `https://admin:bt`secret, tail@hub.example.com/api`: dial error", []string{"bt`secret", "secret", "tail", "admin:"}},
		{"unclosed_quote_with_inner_quote", `Get "https://admin:trunc"secret@hub.example.com/api`, []string{"trunc", "secret", "admin:"}},
		{"mismatched_quotes", `Get 'https://admin:mis'matched@hub.example.com/api"`, []string{"mis", "matched", "admin:"}},
		{"numeric_prefix_unclosed_quote", `Get "https://admin:1234"secret@hub.example.com/api`, []string{"1234", "secret", "admin:"}},
		{"numeric_prefix_quote_space_unclosed", `Get "https://admin:1234" secret@hub.example.com/api`, []string{"1234", "secret", "admin:"}},
		{"two_urls_same_line", `proxy http://puser:p space@proxy.example.com:8080 -> https://admin:a,b@hub.example.com/api`, []string{"puser:", "p space", "admin:", "a,b"}},
		{"two_urls_comma_separated", `hubs: https://admin:p1,x@hub1.example.com,https://admin:p2,y@hub2.example.com`, []string{"p1,x", "p2,y", "admin:"}},
		{"scheme_sep_inside_password_unquoted", `dial https://admin:foo://barsecret@hub.example.com/api failed`, []string{"foo", "barsecret", "admin:"}},
		{"scheme_sep_after_space_in_password", `dial https://admin:sec ret://barsecret@hub.example.com/api failed`, []string{"sec", "ret", "barsecret", "admin:"}},
		{"scheme_sep_inside_quoted_password", `Get "https://admin:foo://barsecret@hub.example.com/api": err`, []string{"foo", "barsecret", "admin:"}},
		{"urlencoded_userinfo_valid", `Get "https://admin:sec%20ret%2C%22%2F%3F%23%40@hub.example.com/api": dial error`, []string{"sec%20ret", "admin:"}},
		{"urlencoded_at_and_colon_host", `dial https://admin%3Aencodedsecret%40hub.example.com/api failed`, []string{"admin", "encodedsecret", "%3A", "%40"}},
		{"urlencoded_colon_no_at", `dial https://admin%3Aencodedsecret/api failed`, []string{"admin", "encodedsecret", "%3A"}},
		{"urlencoded_at_with_space", `dial https://admin:my secret%40hub.example.com/api failed`, []string{"my secret", "secret", "%40", "admin:"}},
		{"urlencoded_invalid_escape", `dial https://admin:bad%ZZsecret@hub.example.com/api failed`, []string{"bad%ZZsecret", "secret", "admin:"}},
		{"newline_in_quoted_password", "parse \"https://admin:line1\nline2secret@hub.example.com/api\": invalid control char", []string{"line1", "line2secret", "admin:"}},
		{"crlf_in_quoted_password", "parse \"https://admin:line1\r\nline2secret@hub.example.com/api\": invalid control char", []string{"line1", "line2secret", "admin:"}},
		{"newline_in_unquoted_password", "dial https://admin:line1\nline2secret@hub.example.com/api failed", []string{"line1", "line2secret", "admin:"}},
		{"crlf_in_unquoted_password", "dial https://admin:line1\r\nline2secret@hub.example.com/api failed", []string{"line1", "line2secret", "admin:"}},
		{"space_and_newline_in_password", "dial https://admin:part1 part2\npart3secret@hub.example.com/api failed", []string{"part1", "part2", "part3secret", "admin:"}},
		{"numeric_slash_and_newline_in_password", "dial https://admin:123/a\npart3secret@hub.example.com/api failed", []string{"123/a", "part3secret", "admin:"}},
		{"unclosed_quote_with_newline", "parse \"https://admin:line1\nline2secret@hub.example.com/api\nnext detail", []string{"line1", "line2secret", "admin:"}},
		{"multiline_two_urls", "attempt 1: https://admin:p1,x@hub1.example.com/api\nattempt 2: https://admin:p2 y@hub2.example.com/api", []string{"p1,x", "p2 y", "admin:"}},
		{"multiline_broken_first_then_second_url", "err1: https://admin:top\nbottomsecret@hub1.example.com/api\nerr2: https://admin:p2secret@hub2.example.com/api", []string{"top", "bottomsecret", "p2secret", "admin:"}},
	} {
		got := sanitizeNodeErrForLog(errors.New(tc.rawErr), secret)
		for _, leaked := range tc.leaks {
			if strings.Contains(got, leaked) {
				t.Fatalf("case %s: sanitizeNodeErrForLog leaked %q from %q -> %q", tc.name, leaked, tc.rawErr, got)
			}
		}
	}
	// Verify trailing unrelated text, second lines, and valid sanitized hosts are preserved.
	if got := sanitizeURLsInText(`dial https://admin:comma,secret@hub.example.com/api, retry`); got != `dial https://hub.example.com/api, retry` {
		t.Fatalf("sanitizeURLsInText comma password = %q, want %q", got, `dial https://hub.example.com/api, retry`)
	}
	if got := sanitizeURLsInText(`Get "https://hub.example.com/api": contact ops@example.com`); got != `Get "https://hub.example.com/api": contact ops@example.com` {
		t.Fatalf("sanitizeURLsInText unrelated email = %q", got)
	}
	if got := sanitizeURLsInText("err1: https://admin:secret@hub1.example.com/api\ninfo: owner@example.com"); got != "err1: https://hub1.example.com/api\ninfo: owner@example.com" {
		t.Fatalf("sanitizeURLsInText multiline unrelated email = %q", got)
	}
	if got := sanitizeURLsInText("parse \"https://admin:line1\nline2secret@hub.example.com/api\nnext detail"); !strings.HasSuffix(got, "\nnext detail") {
		t.Fatalf("sanitizeURLsInText unclosed quote multiline dropped trailing line: %q", got)
	}

	// Real *url.Error from url.Parse when password contains '/', '?', '#' can embed
	// password fragments inside ue.Err (e.g. `invalid port ":p" after host`); must redact completely.
	for _, rawURL := range []string{
		"https://admin:p/a?s#s@hub.example.com/api",
		"https://admin:secret?foo=bar@hub.example.com/api",
		"https://admin:secret#frag@hub.example.com/api",
		"https://admin:123/a?s#s@hub.example.com/api",
	} {
		if got := sanitizeHubLogURL(rawURL); got != "(invalid hub url)" {
			t.Fatalf("sanitizeHubLogURL(%q) = %q, want (invalid hub url)", rawURL, got)
		}
		_, parseErr := url.Parse(rawURL)
		if parseErr != nil {
			got := sanitizeNodeErrForLog(parseErr, secret)
			for _, leaked := range []string{"admin", "secret", ":p", "p/a", "foo=bar", "frag"} {
				if strings.Contains(got, leaked) {
					t.Fatalf("sanitizeNodeErrForLog(url.Parse(%q)) leaked %q -> %q", rawURL, leaked, got)
				}
			}
		}
	}
}

func TestNodeSessionMalformedHubURLRedactsPassword(t *testing.T) {
	const pass = "SuperSecretHubPass99"
	for _, badHub := range []string{
		"https://admin:" + pass + "@bad host:443",
		"https://admin:" + pass + "@hub.example.com:notaport",
		"http://admin:" + pass + "@hub.example.com/\x7f",
		"https://admin:p/a?s#s@hub.example.com",
		"https://admin:" + pass + "/x?y#z@hub.example.com",
		"https://admin:" + pass + "?q=1@hub.example.com",
		"https://admin:" + pass + "#frag@hub.example.com",
	} {
		cfg := nodeConfig{Hub: badHub, Token: "tok-123"}
		err := nodeSessionForServer(t.Context(), cfg, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), nil)
		if err == nil {
			t.Fatalf("expected error for malformed hub %q", badHub)
		}
		for _, leaked := range []string{pass, "admin", "p/a", ":p", "q=1", "frag"} {
			if strings.Contains(err.Error(), leaked) {
				t.Fatalf("nodeSessionForServer leaked %q for %q: %v", leaked, badHub, err)
			}
		}
		logged := formatNodeReconnectLog(badHub, badHub, false, err, cfg.Token, time.Second)
		for _, leaked := range []string{pass, "admin", "p/a", ":p", "q=1", "frag"} {
			if strings.Contains(logged, leaked) {
				t.Fatalf("formatNodeReconnectLog leaked %q for %q: %s", leaked, badHub, logged)
			}
		}
	}
}

func TestStartLocalUIRedactsHubPasswordInLogs(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const pass1 = "LocalUISecretPass1"
	const pass2 = "Slash/Query?Hash#Pass2"
	local := startLocalUI(ctx, "127.0.0.1:0", "https://admin:"+pass1+"@hub.example.com:8443/base?token=tok-secret", nil, http.NotFoundHandler())
	if local == "" {
		t.Fatal("expected startLocalUI to bind on 127.0.0.1:0")
	}
	_ = startLocalUI(ctx, "127.0.0.1:0", "https://admin:"+pass2+"@bad host:443", nil, http.NotFoundHandler())

	logged := buf.String()
	for _, leaked := range []string{pass1, pass2, "admin:", "tok-secret", "Slash/Query"} {
		if strings.Contains(logged, leaked) {
			t.Fatalf("startLocalUI leaked %q in logs:\n%s", leaked, logged)
		}
	}
	if !strings.Contains(logged, "https://hub.example.com:8443/base") {
		t.Fatalf("expected sanitized hub URL in startLocalUI log:\n%s", logged)
	}
}

func TestNotifyHubPlannedRestartRedactsHubPasswordInLogs(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	const pass = "RestartNotifySecretPass"
	const tok = "restart-notify-bearer-secret"
	srv := &Server{node: true}
	srv.setNodeRestartTarget("http://admin:"+pass+"@"+closedAddr, tok)
	srv.notifyHubPlannedRestart(t.Context(), "upgrade")

	logged := buf.String()
	if !strings.Contains(logged, "node planned restart notify http://"+closedAddr) {
		t.Fatalf("expected sanitized hub URL in restart notify log:\n%s", logged)
	}
	for _, leaked := range []string{pass, "admin:", tok} {
		if strings.Contains(logged, leaked) {
			t.Fatalf("notifyHubPlannedRestart leaked %q in logs:\n%s", leaked, logged)
		}
	}
}

func TestNodeReconnectFailoverUpdatesRestartTarget(t *testing.T) {
	primaryHub := testTunnelHub(t)
	standbyHub := testTunnelHub(t)
	var primaryHits, primaryRestartHits, standbyRestartHits atomic.Int32

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeRestartNotifyPath {
			primaryRestartHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		if primaryHits.Add(1) == 1 {
			primaryHub.nodeConnect(w, r)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer primarySrv.Close()

	standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeRestartNotifyPath {
			standbyRestartHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		standbyHub.nodeConnect(w, r)
	}))
	defer standbySrv.Close()

	nodeSrv := &Server{node: true}
	cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var connectedTo []string
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
			hubs:        func() []string { return cfg.hubCandidates() },
			fallbackHub: cfg.Hub,
			token:       cfg.Token,
			jitter:      func(span time.Duration) time.Duration { return span / 2 },
			runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
				return runNodeSessionAttempt(ctx, cfg, hubURL, "test-node-host", t.TempDir(), "", "", nodeSrv, http.NotFoundHandler(), func() {
					mu.Lock()
					connectedTo = append(connectedTo, hubURL)
					mu.Unlock()
					onConnect()
					if hubURL == primarySrv.URL {
						go func() {
							deadline := time.Now().Add(2 * time.Second)
							for time.Now().Before(deadline) {
								primaryHub.herdr.mu.Lock()
								m := primaryHub.herdr.remote["test-node"]
								primaryHub.herdr.mu.Unlock()
								if m != nil && m.close != nil {
									m.close()
									return
								}
								time.Sleep(5 * time.Millisecond)
							}
						}()
					} else {
						// Verify planned restart notification goes to the active standby hub, not dead primary.
						nodeSrv.notifyHubPlannedRestart(ctx, "upgrade")
						cancel()
					}
				})
			},
			sleep: func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
			logf:  func(string, ...any) {},
		})
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("failover restart target test did not finish")
	}

	if got := standbyRestartHits.Load(); got != 1 {
		t.Fatalf("standby restart notification hits = %d, want 1", got)
	}
	if got := primaryRestartHits.Load(); got != 0 {
		t.Fatalf("primary restart notification hits = %d, want 0", got)
	}
}

func TestNodeReconnectLoopEndToEnd(t *testing.T) {
	t.Run("short disconnect reconnects to primary without touching standby", func(t *testing.T) {
		primaryHub := testTunnelHub(t)
		var primaryHits, standbyHits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			primaryHub.nodeConnect(w, r)
		}))
		defer primarySrv.Close()

		standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			standbyHits.Add(1)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"code": "ha_fenced", "error": "standby"})
		}))
		defer standbySrv.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			mu       sync.Mutex
			logs     []string
			delays   []time.Duration
			connects atomic.Int32
		)
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
				hubs:        func() []string { return cfg.hubCandidates() },
				fallbackHub: cfg.Hub,
				token:       cfg.Token,
				jitter:      func(span time.Duration) time.Duration { return span / 2 },
				runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
					c := cfg
					c.Hub = hubURL
					return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), onConnect)
				},
				onConnect: func() {
					n := connects.Add(1)
					if n == 1 {
						go func() {
							deadline := time.Now().Add(2 * time.Second)
							for time.Now().Before(deadline) {
								primaryHub.herdr.mu.Lock()
								m := primaryHub.herdr.remote["test-node"]
								primaryHub.herdr.mu.Unlock()
								if m != nil && m.close != nil {
									m.close()
									return
								}
								time.Sleep(5 * time.Millisecond)
							}
						}()
					} else if n == 2 {
						cancel()
					}
				},
				sleep: func(ctx context.Context, d time.Duration) bool {
					mu.Lock()
					delays = append(delays, d)
					mu.Unlock()
					return ctx.Err() == nil
				},
				logf: func(format string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					mu.Unlock()
				},
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("reconnect loop did not finish")
		}

		if got := connects.Load(); got != 2 {
			t.Fatalf("connects = %d, want 2", got)
		}
		if got := standbyHits.Load(); got != 0 {
			t.Fatalf("standbyHits = %d, want 0 (must retry primary first)", got)
		}
		if got := primaryHits.Load(); got != 2 {
			t.Fatalf("primaryHits = %d, want 2", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(delays) != 1 || delays[0] != 900*time.Millisecond {
			t.Fatalf("delays = %v, want [900ms]", delays)
		}
		if len(logs) == 0 || !strings.Contains(logs[0], primarySrv.URL) || strings.Contains(logs[0], tunnelTestToken) {
			t.Fatalf("disconnect log missing primary URL or leaked token: %v", logs)
		}
	})

	t.Run("dead primary fails over to standby after at most one retry", func(t *testing.T) {
		primaryHub := testTunnelHub(t)
		standbyHub := testTunnelHub(t)
		var primaryHits, standbyHits atomic.Int32

		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if primaryHits.Add(1) == 1 {
				primaryHub.nodeConnect(w, r)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer primarySrv.Close()

		standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			standbyHits.Add(1)
			standbyHub.nodeConnect(w, r)
		}))
		defer standbySrv.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			mu          sync.Mutex
			logs        []string
			connectedTo []string
		)
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
				hubs:        func() []string { return cfg.hubCandidates() },
				fallbackHub: cfg.Hub,
				token:       cfg.Token,
				jitter:      func(span time.Duration) time.Duration { return span / 2 },
				runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
					c := cfg
					c.Hub = hubURL
					return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), func() {
						mu.Lock()
						connectedTo = append(connectedTo, hubURL)
						mu.Unlock()
						onConnect()
						if hubURL == primarySrv.URL {
							go func() {
								deadline := time.Now().Add(2 * time.Second)
								for time.Now().Before(deadline) {
									primaryHub.herdr.mu.Lock()
									m := primaryHub.herdr.remote["test-node"]
									primaryHub.herdr.mu.Unlock()
									if m != nil && m.close != nil {
										m.close()
										return
									}
									time.Sleep(5 * time.Millisecond)
								}
							}()
						} else {
							cancel()
						}
					})
				},
				sleep: func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
				logf: func(format string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					mu.Unlock()
				},
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("failover loop did not finish")
		}

		if got := primaryHits.Load(); got != 2 {
			t.Fatalf("primaryHits = %d, want 2 (initial connect + 1 retry)", got)
		}
		if got := standbyHits.Load(); got != 1 {
			t.Fatalf("standbyHits = %d, want 1", got)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(connectedTo) != 2 || connectedTo[0] != primarySrv.URL || connectedTo[1] != standbySrv.URL {
			t.Fatalf("connectedTo = %v, want [%s %s]", connectedTo, primarySrv.URL, standbySrv.URL)
		}
		if len(logs) < 2 || !strings.Contains(logs[1], primarySrv.URL) || !strings.Contains(logs[1], standbySrv.URL) {
			t.Fatalf("expected failover log to include both primary and standby URLs: %v", logs)
		}
	})

	t.Run("cold boot outage preserves exponential backoff and logs standby url on 503", func(t *testing.T) {
		var primaryHits, standbyHits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			primaryHits.Add(1)
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer primarySrv.Close()

		standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			standbyHits.Add(1)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"code": "ha_fenced", "error": "standby"})
		}))
		defer standbySrv.Close()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var (
			mu     sync.Mutex
			delays []time.Duration
			logs   []string
		)
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL, standbySrv.URL}, Token: tunnelTestToken}
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNodeReconnectLoop(ctx, nodeReconnectLoopOptions{
				hubs:        func() []string { return cfg.hubCandidates() },
				fallbackHub: cfg.Hub,
				token:       cfg.Token,
				jitter:      func(span time.Duration) time.Duration { return span },
				runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
					c := cfg
					c.Hub = hubURL
					return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), onConnect)
				},
				sleep: func(ctx context.Context, d time.Duration) bool {
					mu.Lock()
					delays = append(delays, d)
					count := len(delays)
					mu.Unlock()
					if count >= 6 {
						cancel()
						return false
					}
					return ctx.Err() == nil
				},
				logf: func(format string, args ...any) {
					mu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					mu.Unlock()
				},
			})
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("backoff loop did not finish")
		}

		mu.Lock()
		defer mu.Unlock()
		want := []time.Duration{1 * time.Second, 1 * time.Second, 2 * time.Second, 1 * time.Second, 4 * time.Second, 1 * time.Second}
		if len(delays) != len(want) {
			t.Fatalf("delays = %v, want %v", delays, want)
		}
		for i := range want {
			if delays[i] != want[i] {
				t.Fatalf("delay[%d] = %s, want %s (all: %v)", i, delays[i], want[i], delays)
			}
		}
		sawStandbyFenced := false
		for _, line := range logs {
			if strings.Contains(line, tunnelTestToken) {
				t.Fatalf("log leaked token: %q", line)
			}
			if strings.Contains(line, standbySrv.URL) && strings.Contains(line, "503 ha_fenced") {
				sawStandbyFenced = true
			}
		}
		if !sawStandbyFenced {
			t.Fatalf("expected standby URL alongside 503 ha_fenced in logs, got %v", logs)
		}
	})

	t.Run("401 unauthorized exits immediately via onRevoked", func(t *testing.T) {
		var hits atomic.Int32
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		}))
		defer primarySrv.Close()

		var revokedHub string
		cfg := nodeConfig{Hub: primarySrv.URL, Hubs: []string{primarySrv.URL}, Token: tunnelTestToken}
		runNodeReconnectLoop(t.Context(), nodeReconnectLoopOptions{
			hubs:        func() []string { return cfg.hubCandidates() },
			fallbackHub: cfg.Hub,
			token:       cfg.Token,
			runSession: func(ctx context.Context, hubURL string, onConnect func()) error {
				c := cfg
				c.Hub = hubURL
				return nodeSessionForServer(ctx, c, "test-node-host", t.TempDir(), "", "", nil, http.NotFoundHandler(), onConnect)
			},
			onRevoked: func(hubURL string) {
				revokedHub = hubURL
			},
		})
		if hits.Load() != 1 {
			t.Fatalf("401 hits = %d, want 1", hits.Load())
		}
		if revokedHub != primarySrv.URL {
			t.Fatalf("revokedHub = %q, want %q", revokedHub, primarySrv.URL)
		}
	})
}
