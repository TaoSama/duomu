package duomu

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSubUsageAgyThreeSegmentUserAgentReceivesGeminiWeekly(t *testing.T) {
	now := time.Date(2026, 12, 8, 6, 40, 0, 0, time.UTC)
	home := t.TempDir()
	writeTestAgyOAuthToken(t, home, now)

	wantUA := fmt.Sprintf("antigravity/hub/3.0.0 %s/%s", runtime.GOOS, runtime.GOARCH)
	gem5hReset := now.Add(4*time.Hour + 20*time.Minute).Format(time.RFC3339)
	gem7dReset := now.Add(4*24*time.Hour + 15*time.Hour).Format(time.RFC3339)
	partner5hReset := now.Add(5 * time.Hour).Format(time.RFC3339)

	var (
		mu      sync.Mutex
		seenUAs = map[string]string{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua := r.Header.Get("User-Agent")
		mu.Lock()
		seenUAs[r.URL.Path] = ua
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"},"cloudaicompanionProject":"proj-ua"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			if strings.HasPrefix(ua, "antigravity/hub/3.0.0 ") {
				fmt.Fprintf(w, `{"groups":[
					{"displayName":"Gemini Models","buckets":[
						{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.60,"resetTime":%q},
						{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.89,"resetTime":%q}
					]},
					{"displayName":"Claude and GPT models","buckets":[
						{"bucketId":"3p-weekly","window":"weekly","remainingFraction":1},
						{"bucketId":"3p-5h","window":"5h","remainingFraction":1}
					]}
				]}`, gem7dReset, gem5hReset)
				return
			}
			// Simulate upstream UA gate omitting Gemini Models for legacy 2-segment UAs.
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":1},{"bucketId":"3p-5h","window":"5h","remainingFraction":1}]}]}`))
		case "/v1internal:fetchAvailableModels":
			fmt.Fprintf(w, `{"models":{
				"gemini-3-flash":{"quotaInfo":{"remainingFraction":0.89,"resetTime":%q}},
				"claude-opus-5-5-high":{"quotaInfo":{"remainingFraction":1,"resetTime":%q}}
			}}`, gem5hReset, partner5hReset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := newSubUsageCollector(home, nil)
	c.client = srv.Client()
	c.now = func() time.Time { return now }
	c.agyURLs = []string{srv.URL}

	res := c.probeOne(context.Background(), "antigravity", "", "")
	if res.Account == nil || res.Account.Status != "ok" {
		t.Fatalf("probeOne = %+v, want status ok", res)
	}

	mu.Lock()
	for _, path := range []string{"/v1internal:loadCodeAssist", "/v1internal:retrieveUserQuotaSummary"} {
		if got := seenUAs[path]; got != wantUA {
			mu.Unlock()
			t.Fatalf("%s User-Agent = %q, want %q", path, got, wantUA)
		}
	}
	if got, ok := seenUAs["/v1internal:fetchAvailableModels"]; ok && got != wantUA {
		mu.Unlock()
		t.Fatalf("/v1internal:fetchAvailableModels User-Agent = %q, want %q", got, wantUA)
	}
	mu.Unlock()

	if len(res.Account.Windows) != 4 {
		t.Fatalf("windows len = %d, want 4: %+v", len(res.Account.Windows), res.Account.Windows)
	}
	ws := res.Account.Windows
	if ws[0].Kind != "gemini_five_hour" || ws[0].Label != "5H" || ws[0].ResetsAt != gem5hReset ||
		ws[1].Kind != "gemini_weekly" || ws[1].Label != "7D" || ws[1].ResetsAt != gem7dReset ||
		ws[2].Kind != "partner_five_hour" || ws[2].Label != "Partner 5H" ||
		ws[3].Kind != "partner_weekly" || ws[3].Label != "Partner 7D" {
		t.Fatalf("windows mismatch: %+v", ws)
	}
}
