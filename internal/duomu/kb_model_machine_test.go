package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestKBOrganizationMachineAndProviderProxy(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		selected, offline        bool
		proxyRequests, nodeCalls int32
	}{
		{name: "legacy hub", proxyRequests: 1},
		{name: "selected computer", selected: true, proxyRequests: 1, nodeCalls: 1},
		{name: "selected computer offline", selected: true, offline: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const providerHost = "organization-provider.invalid"
			const reply = `{"summary":"proxy-backed summary","importance":"P1","relevance":80,"points":[]}`
			var proxyRequests, nodeCalls atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyRequests.Add(1)
				if r.URL.Host != providerHost || r.URL.Path != "/v1/chat/completions" {
					t.Errorf("unexpected proxy target: %s", r.URL)
				}
				if err := json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"message": map[string]string{"content": reply}}},
				}); err != nil {
					t.Errorf("write proxy reply: %v", err)
				}
			}))
			defer proxy.Close()

			node := &Server{node: true, home: t.TempDir()}
			nodeAPI := node.NodeRoutes()
			hub, machine := remoteNode(t, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == smallModelNodeHTTPPath {
					nodeCalls.Add(1)
				}
				nodeAPI.ServeHTTP(w, r)
			}), false)
			sp, call := newKBTestEnv(t)
			sp.s.herdr = hub
			host := newExtHost(sp.s, sp, sp.dir)
			sp.s.setExt(host)
			provider, err := host.smallModel.upsertProvider(SmallModelUpsert{
				Name: "Organization provider", Protocol: smallModelProtoOpenAIChat,
				BaseURL: "http://" + providerHost + "/v1", ProxyURL: proxy.URL, Models: []string{"example"},
			})
			if err != nil {
				t.Fatal(err)
			}

			startKBEngine(t, sp)
			sp.kb.cancel()
			sp.kb.wg.Wait()
			selection := kbModelSelection{ProviderID: provider.ID, Model: "example"}
			if tc.selected {
				selection.Machine = &machine.ID
			}
			if res := call(http.MethodPost, "/api/super/kb/model", selection); res.Code != http.StatusOK {
				t.Fatalf("save model: %d %s", res.Code, res.Body)
			}
			// Both an older model client and the general KB settings form omit the field.
			selection.Version = sp.kb.currentSettings().Version
			selection.Machine = nil
			if res := call(http.MethodPost, "/api/super/kb/model", selection); res.Code != http.StatusOK {
				t.Fatalf("save legacy model selection: %d %s", res.Code, res.Body)
			}
			cfg := sp.kb.currentSettings()
			if res := call(http.MethodPost, "/api/super/kb/settings", kbSettings{
				Version: cfg.Version, Enabled: true, AutoFade: cfg.AutoFade,
			}); res.Code != http.StatusOK {
				t.Fatalf("save general settings: %d %s", res.Code, res.Body)
			}
			persisted, err := loadKBSettings(sp.db)
			if err != nil {
				t.Fatal(err)
			}
			if want := tc.selected; (persisted.Machine == machine.ID) != want || persisted != sp.kb.currentSettings() {
				t.Fatalf("unexpected machine after save and reload: %+v", persisted)
			}
			if tc.offline {
				hub.detach(machine.ID, machine)
			}
			obj := kbJobObject(t, sp)
			if err := sp.kb.ingest.runDueJobs(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			if proxyRequests.Load() != tc.proxyRequests || nodeCalls.Load() != tc.nodeCalls {
				t.Fatalf("proxy requests=%d, node calls=%d; want %d/%d", proxyRequests.Load(), nodeCalls.Load(), tc.proxyRequests, tc.nodeCalls)
			}

			var jobStatus string
			if err := sp.db.QueryRow(`SELECT status FROM kb_jobs WHERE object_id=? AND lane=?`, obj.ID, kbLaneCompress).Scan(&jobStatus); err != nil {
				t.Fatal(err)
			}
			res := call(http.MethodGet, "/api/super/kb/settings", nil)
			var settings struct {
				Generation kbGenerationStatus
			}
			if err := json.NewDecoder(res.Body).Decode(&settings); err != nil {
				t.Fatal(err)
			}
			if tc.offline {
				if jobStatus != kbJobPending || settings.Generation.State != "error" || settings.Generation.Code != "machine_offline" {
					t.Fatalf("offline job status=%q, generation=%+v", jobStatus, settings.Generation)
				}
			} else if jobStatus != kbJobDone || settings.Generation.LastRun == 0 {
				t.Fatalf("job status=%q, generation=%+v", jobStatus, settings.Generation)
			}
		})
	}
}

func TestSmallModelRemoteTransportFailureKeepsItsKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want smallModelCallFailure
	}{
		{name: "dns", err: &net.DNSError{Err: "no such host", Name: "provider.example", IsNotFound: true}, want: smallModelCallNetwork},
		{name: "timeout", err: context.DeadlineExceeded, want: smallModelCallTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nodeModels := &smallModelHost{httpClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, tc.err
			})}}
			hub, machine := remoteNode(t, nil, http.HandlerFunc(nodeModels.serveNodeHTTP), false)
			models := &smallModelHost{h: &extHost{s: &Server{herdr: hub}}}
			req, err := http.NewRequest(http.MethodGet, "https://provider.example/v1/models", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = models.doHTTP(req, "", machine.ID)
			var callErr *smallModelCallError
			if !errors.As(smallModelTransportError(err, "", ""), &callErr) || callErr.failure != tc.want {
				t.Fatalf("remote %s error = %#v, want failure %d", tc.name, err, tc.want)
			}
		})
	}
}
