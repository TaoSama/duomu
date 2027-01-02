package duomu

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestManagedGitHubWebhook(t *testing.T) {
	sp, db, _ := newPendingTestEnv(t)
	s := sp.s
	h := &extHost{s: s, sp: sp, home: sp.dir, store: newExtStore(db), cat: map[string]*ExtManifest{}, sets: map[string]ExtSetting{}, runs: map[string]*extRun{}}
	s.setExt(h)
	m := fakeManifest("github", "actions")
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capInboxItems)
	m.Configuration.Properties = map[string]ExtConfigProp{
		"repos": {Type: "string"}, "review": {Type: "boolean", Default: true}, "new_issues": {Type: "boolean"},
	}
	set := ExtSetting{ID: m.ID, Enabled: true, Config: map[string]any{"repos": "Org/Repo, Other/*", "new_issues": true}}
	r := &extRun{h: h, man: m, set: set}
	h.cat[m.ID], h.sets[m.ID], h.runs[m.ID] = m, set, r
	identity := json.RawMessage(`{"login":"me","team_ids":[123],"repos":["Org/Repo","old/repo"]}`)
	if _, err := r.handle(t.Context(), extproto.MWebhookEndpoint, identity); !extproto.IsCode(err, extproto.ErrUnknownMethod) {
		t.Fatalf("undeclared capability: %v", err)
	}
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, extproto.CapManagedWebhook)
	s.publicURLs = []string{"http://hub.example", "https://localhost", "https://10.0.0.2", "https://100.95.0.1", "https://hub.tailnet.ts.net", "https://hub.example/base"}
	if _, err := r.handle(t.Context(), extproto.MWebhookEndpoint, identity); !extproto.IsCode(err, extproto.ErrNotReady) {
		t.Fatalf("missing public HTTPS address: %v", err)
	}
	s.publicURLs = append(s.publicURLs, "https://hub.example/")
	result, err := r.handle(t.Context(), extproto.MWebhookEndpoint, identity)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := result.(extproto.WebhookEndpoint)
	parsed, err := url.Parse(endpoint.URL)
	if err != nil || parsed.Host != "hub.example" || parsed.RawQuery != "" || endpoint.Secret == "" || endpoint.Secret == s.hookKey() {
		t.Fatal("managed webhook should have a separate signature secret and credential-free URL")
	}
	mux := http.NewServeMux()
	s.superRoutes(mux)
	post := func(kind, id, body string, signed bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, parsed.Path, strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", kind)
		req.Header.Set("X-GitHub-Delivery", id)
		if signed {
			mac := hmac.New(sha256.New, []byte(endpoint.Secret))
			mac.Write([]byte(body))
			req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		} else {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	const issue = `{"action":"opened","repository":{"full_name":"org/repo"},"issue":{"number":11,"title":"Example issue","body":"Details"},"sender":{"login":"someone"}}`
	const pull = `{"action":"review_requested","repository":{"full_name":"org/repo"},"pull_request":{"number":22,"title":"Example PR"},"sender":{"login":"someone"},"requested_reviewer":{"login":"ME"}}`
	for _, fixture := range []struct {
		name, kind, id, body string
		signed               bool
		status               int
		response             string
	}{
		{"missing signature", "issues", "issue-1", issue, false, 401, "invalid webhook signature"},
		{"ping", "ping", "ping-1", `{}`, true, 200, `"ok":true`},
		{"issue", "issues", "issue-1", issue, true, 202, `"action":"candidate"`},
		{"replay", "issues", "issue-1", issue, true, 202, `"duplicate":true`},
		{"label", "issues", "issue-2", strings.Replace(issue, `"opened"`, `"labeled"`, 1), true, 202, `"ignored"`},
		{"direct review", "pull_request", "pr-1", pull, true, 202, `"action":"candidate"`},
		{"team review", "pull_request", "pr-2", strings.Replace(pull, `"requested_reviewer":{"login":"ME"}`, `"requested_team":{"id":123}`, 1), true, 202, `"action":"candidate"`},
		{"someone else's PR", "pull_request", "pr-3", strings.Replace(pull, `"ME"`, `"other"`, 1), true, 202, `"ignored"`},
		{"wildcard", "issues", "issue-3", strings.Replace(issue, `"org/repo"`, `"other/repo"`, 1), true, 202, `"ignored"`},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			w := post(fixture.kind, fixture.id, fixture.body, fixture.signed)
			if w.Code != fixture.status || !strings.Contains(w.Body.String(), fixture.response) {
				t.Fatalf("webhook: %d %s", w.Code, w.Body.String())
			}
			if bytes.Contains(w.Body.Bytes(), []byte(endpoint.Secret)) {
				t.Fatal("response exposes the webhook secret")
			}
		})
	}
	got := extTriggers(sp, "webhook:github")
	if len(got) != 3 || got[0].Thread != "github:org/repo#11" || got[1].Thread != "github:org/repo#22" ||
		!strings.Contains(got[0].Text, "https://github.com/org/repo/issues/11") || !strings.Contains(got[1].Text, "https://github.com/org/repo/pull/22") {
		t.Fatalf("unexpected GitHub triggers: %+v", got)
	}
	if err := h.store.writeKV(managedIdentityKey, `{"login":"me","team_ids":[123],"verified_at":"`+time.Now().Add(-time.Hour).Format(time.RFC3339)+`"}`); err != nil {
		t.Fatal(err)
	}
	if w := post("pull_request", "direct-stale", pull, true); w.Code != 202 || !strings.Contains(w.Body.String(), `"action":"candidate"`) {
		t.Fatalf("last verified login must survive a team refresh outage: %d %s", w.Code, w.Body.String())
	}
	if w := post("pull_request", "team-stale", strings.Replace(pull, `"requested_reviewer":{"login":"ME"}`, `"requested_team":{"id":123}`, 1), true); w.Code != 202 || !strings.Contains(w.Body.String(), `"ignored"`) {
		t.Fatalf("stale team memberships must expire: %d %s", w.Code, w.Body.String())
	}
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, extproto.CapGitHubIssueImport)
	if w := post("issues", "import-retry", issue, true); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable inbox importer: %d %s", w.Code, w.Body.String())
	}
	client, server := net.Pipe()
	t.Cleanup(func() { client.Close(); server.Close() })
	r.peer = extproto.NewPeer(client, client, "hub", nil, nil)
	imports := make(chan extproto.GitHubIssueImport, 2)
	remote := extproto.NewPeer(server, server, "github", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var ref extproto.GitHubIssueImport
		if err := json.Unmarshal(raw, &ref); err != nil {
			return nil, err
		}
		if method != extproto.MGitHubIssueImport {
			return nil, extproto.Errorf(extproto.ErrUnknownMethod, "unexpected method: %s", method)
		}
		imports <- ref
		return map[string]bool{"ok": true}, nil
	}, nil)
	go r.peer.Serve(t.Context())
	go remote.Serve(t.Context())
	if w := post("issues", "import-retry", issue, true); w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"duplicate":true`) {
		t.Fatalf("inbox retry repeated the Router trigger: %d %s", w.Code, w.Body.String())
	}
	if got := <-imports; got.Repo != "org/repo" || got.Number != 11 {
		t.Fatalf("signed webhook did not forward the issue ref: %+v", got)
	}
	before := len(extTriggers(sp, "webhook:github"))
	req := httptest.NewRequest(http.MethodPost, "/api/inbox/channel/github/import-issue", strings.NewReader(`{"repo":"org/repo","number":7}`))
	req.Header.Set("Authorization", "Bearer "+s.token)
	s.extRoutes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("inbox import: %d %s", w.Code, w.Body.String())
	}
	if got := <-imports; got.Repo != "org/repo" || got.Number != 7 || len(extTriggers(sp, "webhook:github")) != before {
		t.Fatalf("backfill did not isolate the inbox write: %+v", got)
	}
	// The process is disconnected, and the configured list omits an older hook.
	delete(h.runs, m.ID)
	if down, err := h.configure(m.ID, func(set *ExtSetting) { set.Enabled = false }); err != nil || down.Enabled {
		t.Fatalf("disconnected extension could not be disabled: %+v, %v", down, err)
	}
	cleanup := h.gitHubWebhookFailures(m.ID)
	if len(cleanup) != 2 || cleanup[1].Repo != "org/repo" || cleanup[0].Repo != "old/repo" || !strings.Contains(cleanup[0].DeleteCommand, "repos/old/repo/hooks/<ID>") {
		t.Fatalf("missing repository cleanup instructions: %+v", cleanup)
	}
	m.Market = &ExtMarketRef{}
	if err := h.uninstall(t.Context(), m.ID, false); err != nil || len(h.gitHubWebhookFailures(m.ID)) != 2 {
		t.Fatalf("uninstall did not preserve cleanup instructions: %v", err)
	}
	if w := post("issues", "after-uninstall", issue, true); w.Code != 401 {
		t.Fatalf("old hook after uninstall: %d %s", w.Code, w.Body.String())
	}
	h.githubWebhook = githubWebhookState{}
	h.loadGitHubWebhook()
	h.cat[m.ID] = m
	if _, err := h.configure(m.ID, func(set *ExtSetting) { set.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	if w := post("issues", "after-reenable", issue, true); w.Code != 401 {
		t.Fatalf("old signature became valid after restart and re-enable: %d %s", w.Code, w.Body.String())
	}
}
