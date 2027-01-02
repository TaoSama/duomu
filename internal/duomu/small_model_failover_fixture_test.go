package duomu

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/TaoSama/duomu/web"
)

const smallModelFixtureEnv = "SMALL_MODEL_FIXTURE_HUB"

// smallModelFixtureUpstream stands in for every model provider: each model
// answers with the status and Retry-After a test gave it, 200 by default.
type smallModelFixtureUpstream struct {
	mu      sync.Mutex
	answers map[string]smallModelFixtureAnswer
	calls   map[string]int
}

type smallModelFixtureAnswer struct {
	Status     int    `json:"status"`
	RetryAfter string `json:"retry_after"`
	DelayMs    int    `json:"delay_ms"`
}

func (u *smallModelFixtureUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	u.mu.Lock()
	u.calls[body.Model]++
	answer := u.answers[body.Model]
	u.mu.Unlock()
	time.Sleep(time.Duration(answer.DelayMs) * time.Millisecond)
	w.Header().Set("Content-Type", "application/json")
	if answer.Status == 0 || answer.Status == http.StatusOK {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
		return
	}
	if answer.RetryAfter != "" {
		w.Header().Set("Retry-After", answer.RetryAfter)
	}
	w.WriteHeader(answer.Status)
	fmt.Fprintf(w, `{"error":{"message":"fixture answers %d"}}`, answer.Status)
}

// TestSmallModelFailoverFixtureHub serves the embedded page and the real API to
// scripts/test/small-model-failover-hub-browser.test.mjs until its stdin closes.
// The control address changes what a page cannot: the clock, the providers'
// answers, and calls made by the features that use small models.
func TestSmallModelFailoverFixtureHub(t *testing.T) {
	if os.Getenv(smallModelFixtureEnv) == "" {
		t.Skip("scripts/test/small-model-failover-hub-browser.test.mjs starts this hub")
	}
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	const token = "small-model-fixture-token"
	sp.s.token, sp.s.web = token, web.FS
	sp.s.auths = newAuth(sp.db, token)
	sp.s.setExt(newExtHost(sp.s, sp, sp.dir))
	if _, err := sp.s.currentExt().configure(featureSmallModel, func(x *ExtSetting) { x.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	sm := sp.s.currentExt().smallModel
	var clockMu sync.Mutex
	var ahead time.Duration
	sm.failoverNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return time.Now().Add(ahead)
	}
	upstream := &smallModelFixtureUpstream{}
	provider := httptest.NewServer(upstream)
	defer provider.Close()

	reset := func(providers []SmallModelUpsert) error {
		clockMu.Lock()
		ahead = 0
		clockMu.Unlock()
		upstream.mu.Lock()
		upstream.answers, upstream.calls = map[string]smallModelFixtureAnswer{}, map[string]int{}
		upstream.mu.Unlock()
		for _, p := range sm.listProviders() {
			if _, err := sm.deleteProvider(p.ID); err != nil {
				return err
			}
		}
		sm.mu.Lock()
		sm.failoverPolicy, sm.failoverRuntime = defaultSmallModelFailoverPolicy(), smallModelFailoverRuntime{}
		sm.mu.Unlock()
		for _, p := range providers {
			p.BaseURL = provider.URL + "/v1"
			if _, err := sm.upsertProvider(p); err != nil {
				return err
			}
		}
		return nil
	}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd struct {
			Reset   []SmallModelUpsert                 `json:"reset"`
			Answers map[string]smallModelFixtureAnswer `json:"answers"`
			Ahead   *int                               `json:"ahead_minutes"`
			Call    *SmallModelFallbackSlot            `json:"call"`
		}
		if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if cmd.Reset != nil {
			if err := reset(cmd.Reset); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		if cmd.Ahead != nil {
			clockMu.Lock()
			ahead = time.Duration(*cmd.Ahead) * time.Minute
			clockMu.Unlock()
		}
		if cmd.Answers != nil {
			upstream.mu.Lock()
			upstream.answers = cmd.Answers
			upstream.mu.Unlock()
		}
		out := map[string]any{}
		if cmd.Call != nil {
			p, key, _ := sm.providerWithSecret(cmd.Call.ProviderID)
			_, err := sm.callWithFallback(r.Context(), smallModelFallbackOpts{
				primaryProvider: p, primaryAPIKey: key, primaryModel: cmd.Call.Model,
				userPrompt: "ping", maxTokens: 8, perAttemptTimeout: 5 * time.Second,
				caller: "飞书规则「分流」", observeAlerts: true,
			})
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		upstream.mu.Lock()
		out["calls"] = upstream.calls
		writeJSON(w, http.StatusOK, out)
		upstream.mu.Unlock()
	}))
	defer control.Close()

	hub := httptest.NewServer(sp.s.Routes())
	defer func() {
		hub.CloseClientConnections()
		hub.Close()
	}()
	ready, err := json.Marshal(map[string]string{"origin": hub.URL, "control": control.URL, "cookie": cookieName, "token": token})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("\nfixture-hub %s\n", ready)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
