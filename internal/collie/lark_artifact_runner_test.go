package collie

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// nodeThroughTunnel serves a node's own routes as its hub reaches them.
func nodeThroughTunnel(node http.Handler) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		node.ServeHTTP(w, r)
		return w.Result(), nil
	})}
}

func TestLarkReaderReadsOnTheFeishuExtensionsComputer(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	sp.s.herdr = newHerdr("", "hub", sp.s.home)
	const raw = "https://team.feishu.cn/docx/doc1"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om1", "请看 "+raw, nil)
	body := map[string]any{"conv": "larkx:chat1", "message_id": "om1", "url": raw}
	doc := func(text string) fakeLarkArtifactReply {
		return fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{
			"document": map[string]any{"document_id": "doc1", "content": "<p>" + text + "</p>"}})}
	}
	hub := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{doc("read on the hub")}}
	sp.s.larkArtifactRun = hub.run
	nodeA := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{doc("read on node-a"), {err: errLarkCLIMissing}}}
	sp.s.herdr.attach(&Machine{ID: "node-a", Online: true,
		client: nodeThroughTunnel((&Server{larkArtifactRun: nodeA.run}).NodeRoutes())})
	moveTo := func(machine string) {
		h.mu.Lock()
		h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: machine}
		h.mu.Unlock()
	}
	read := func(want int, text string) {
		t.Helper()
		rec := call("POST", "/api/super/lark-artifact/read", body)
		if rec.Code != want || !strings.Contains(rec.Body.String(), text) {
			t.Fatalf("read = %d %s; want %d with %q", rec.Code, rec.Body, want, text)
		}
	}

	moveTo("node-a")
	read(200, "read on node-a")
	if calls := nodeA.allCalls(); len(calls) != 1 || calls[0][0] != "docs" || larkFlag(calls[0], "--as") != "user" || len(hub.allCalls()) != 0 {
		t.Fatalf("nodeA calls %q, hub calls %q", calls, hub.allCalls())
	}
	read(503, "node-a 尚未安装飞书读取工具 lark-cli")

	// The read follows the extension back to the hub.
	moveTo("")
	read(200, "read on the hub")

	moveTo("node-b") // not connected
	read(503, "node-b 暂时连不上")
	sp.s.herdr.attach(&Machine{ID: "node-b", Online: true, client: nodeThroughTunnel(http.NewServeMux())})
	read(503, "node-b 上的 Collie 版本较旧")
}

func TestNodeRunsOnlyTheReadersLarkCommands(t *testing.T) {
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: `{"ok":false}`, err: context.Canceled}}}
	client := nodeThroughTunnel((&Server{larkArtifactRun: cli.run}).NodeRoutes())
	post := func(args ...string) (*http.Response, nodeLarkRead) {
		t.Helper()
		payload, _ := json.Marshal(map[string][]string{"args": args})
		resp, err := client.Post("http://node"+nodeLarkReadPath, "application/json", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out nodeLarkRead
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}
	read := []string{"sheets", "+csv-get", "--url", "u", "--sheet-id", "s1", "--max-chars", "100", "--as", "user", "--format", "json"}
	with := func(extra ...string) []string { return append(slices.Clone(read), extra...) }
	for _, args := range [][]string{
		{"im", "+messages-send", "--text", "x"}, {"docs"}, {"docs", "+update"}, {},
		// The reader's own commands, stretched past what the reader sends.
		with("--output-path", "/tmp/x"), with("--profile", "other"), with("--jq", "."), with("--max-chars=9"),
		with("extra"), with("--range", "--output-path"),
		{"sheets", "+csv-get", "--url", "u", "--as", "bot", "--format", "json"},
		{"sheets", "+csv-get", "--url", "u", "--url", "v", "--as", "user", "--format", "json"},
		{"sheets", "+csv-get", "--url", "u", "--format", "json"},
		{"docs", "+fetch", "--doc", "u", "--doc-format", "markdown", "--as", "user", "--format", "json"},
	} {
		if resp, _ := post(args...); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%q ran with status %d", args, resp.StatusCode)
		}
	}
	if len(cli.allCalls()) != 0 {
		t.Fatalf("node ran %q", cli.allCalls())
	}
	// A failed command still hands back its output for the hub to classify.
	if resp, out := post(read...); resp.StatusCode != 200 || !out.Failed || out.Stdout != `{"ok":false}` {
		t.Fatalf("failed read = %d %+v", resp.StatusCode, out)
	}
}

func TestNodeRunsEveryReadTheReaderSends(t *testing.T) {
	id := []string{"--as", "user", "--format", "json"}
	for _, args := range [][]string{
		{"docs", "+fetch", "--doc", "https://team.feishu.cn/docx/D1", "--doc-format", "xml", "--detail", "with-ids"},
		{"docs", "+fetch", "--doc", "https://team.feishu.cn/docx/D1", "--doc-format", "xml", "--detail", "with-ids",
			"--scope", "section", "--start-block-id", "blk1"},
		{"wiki", "+node-get", "--node-token", "https://team.feishu.cn/wiki/W1"},
		{"sheets", "+workbook-info", "--url", "https://team.feishu.cn/sheets/S1"},
		{"sheets", "+csv-get", "--url", "https://team.feishu.cn/sheets/S1", "--sheet-id", "s1", "--max-chars", "100000"},
		{"sheets", "+csv-get", "--url", "https://team.feishu.cn/sheets/S1", "--sheet-id", "s1", "--max-chars", "100000", "--range", "A1:C4"},
	} {
		if !larkReadAllowed(append(args, id...)) {
			t.Fatalf("the reader's own read %q is refused", args)
		}
	}
}

// A node's answer is classified by what went wrong: a broken answer is not an
// offline computer, an older node's 400 asks for an upgrade, and a reader
// that closed the request is not a timeout.
func TestCallLarkNodeClassifiesFailures(t *testing.T) {
	s := &Server{herdr: newHerdr("", "hub", t.TempDir())}
	node := func(h http.HandlerFunc) {
		s.herdr.attach(&Machine{ID: "node-a", Online: true, client: nodeThroughTunnel(h)})
	}
	call := func(ctx context.Context) error {
		var out nodeLarkRead
		return s.callLarkNode(ctx, "node-a", nodeLarkReadPath, map[string][]string{"args": {"docs"}}, &out, &out.nodeLarkOutcome, "读取")
	}
	status := func(err error) (int, string) {
		var re *larkArtifactReadError
		if !errors.As(err, &re) {
			t.Fatalf("err %v is not a reader error", err)
		}
		return re.status, re.text
	}

	node(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"stdout":"{\"data`)) })
	if code, msg := status(call(t.Context())); code != http.StatusBadGateway {
		t.Fatalf("truncated answer = %d %s; want 502", code, msg)
	}
	node(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "not a reader read", http.StatusBadRequest) })
	if code, msg := status(call(t.Context())); code != http.StatusServiceUnavailable || !strings.Contains(msg, "版本较旧") {
		t.Fatalf("older node's 400 = %d %s; want an upgrade hint", code, msg)
	}
	ctx, cancel := context.WithCancel(t.Context())
	node(func(w http.ResponseWriter, _ *http.Request) { cancel(); w.Write([]byte(`{`)) })
	if err := call(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read = %v; want context.Canceled", err)
	}
}

func TestRunLarkCLIBinCapturesStderrOnNonZeroExit(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-lark-cli")
	body := `#!/bin/sh
case "$1" in
  forbidden)
    printf '%s\n' '{"ok":false,"identity":"user","error":{"type":"api","subtype":"unknown","code":3380004,"message":"No permission to operate on this document"}}' >&2
    exit 1
    ;;
  plain)
    printf '%s\n' '/internal/bin/lark-cli docs +fetch: failed' >&2
    exit 2
    ;;
  ok-with-warn)
    printf '%s\n' 'warning: update available' >&2
    printf '%s\n' '{"ok":true,"identity":"user","data":{"document":{"document_id":"doc1","content":"<p>ok</p>"}}}'
    exit 0
    ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	raw, err := runLarkCLIBin(t.Context(), script, []string{"forbidden"})
	if len(raw) != 0 || err == nil {
		t.Fatalf("forbidden: stdout=%q err=%v", raw, err)
	}
	if _, decErr := decodeLarkEnvelope(raw, err); larkErrorStatus(decErr) != http.StatusForbidden {
		t.Fatalf("forbidden decoded = %v (status %d); want 403", decErr, larkErrorStatus(decErr))
	}

	raw, err = runLarkCLIBin(t.Context(), script, []string{"plain"})
	_, decErr := decodeLarkEnvelope(raw, err)
	var readErr *larkArtifactReadError
	if !errors.As(decErr, &readErr) || readErr.status != http.StatusBadGateway || strings.Contains(readErr.text, "/internal/") || strings.Contains(readErr.text, "lark-cli") {
		t.Fatalf("plain stderr decoded = %+v; want sanitized 502", decErr)
	}

	raw, err = runLarkCLIBin(t.Context(), script, []string{"ok-with-warn"})
	if err != nil {
		t.Fatalf("ok-with-warn err = %v", err)
	}
	data, decErr := decodeLarkEnvelope(raw, err)
	if decErr != nil || !strings.Contains(string(data), `"document_id":"doc1"`) {
		t.Fatalf("ok-with-warn decoded = %s, %v", data, decErr)
	}
}

func TestNodeForwardsStderrErrorToHub(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	sp.s.herdr = newHerdr("", "hub", sp.s.home)
	const rawURL = "https://team.feishu.cn/docx/doc1"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om1", "请看 "+rawURL, nil)
	reqBody := map[string]any{"conv": "larkx:chat1", "message_id": "om1", "url": rawURL}

	nodeCLI := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: "", err: &larkCLIExecError{
			err:    errors.New("exit status 1"),
			stderr: []byte(`{"ok":false,"identity":"user","error":{"type":"api","subtype":"unknown","code":3380004,"message":"No permission"}}`),
		}},
		{raw: "", err: &larkCLIExecError{
			err:    errors.New("exit status 1"),
			stderr: []byte(`{"ok":false,"identity":"user","error":{"type":"api","subtype":"unknown","code":3380002,"message":"Invalid document_id or document not found"}}`),
		}},
		{raw: "", err: &larkCLIExecError{
			err:    errors.New("exit status 1"),
			stderr: []byte(`/private/bin/lark-cli crashed`),
		}},
	}}
	sp.s.herdr.attach(&Machine{ID: "node-a", Online: true,
		client: nodeThroughTunnel((&Server{larkArtifactRun: nodeCLI.run}).NodeRoutes())})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-a"}
	h.mu.Unlock()

	for _, tc := range []struct {
		want int
		text string
	}{
		{http.StatusForbidden, "当前飞书用户无权读取此内容"},
		{http.StatusNotFound, "飞书内容不存在或已删除"},
		{http.StatusBadGateway, "飞书内容读取暂时不可用"},
	} {
		rec := call("POST", "/api/super/lark-artifact/read", reqBody)
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.text) || strings.Contains(rec.Body.String(), "/private/") {
			t.Fatalf("read = %d %s; want %d with %q", rec.Code, rec.Body, tc.want, tc.text)
		}
	}
}
