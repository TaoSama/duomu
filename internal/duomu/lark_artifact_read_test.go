package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type fakeLarkArtifactReply struct {
	raw string
	err error
}

type fakeLarkArtifactCLI struct {
	mu      sync.Mutex
	calls   [][]string
	replies []fakeLarkArtifactReply
	onCall  func(int)
}

func (f *fakeLarkArtifactCLI) run(ctx context.Context, args []string) ([]byte, error) {
	f.mu.Lock()
	i := len(f.calls)
	f.calls = append(f.calls, slices.Clone(args))
	if i >= len(f.replies) {
		f.mu.Unlock()
		return nil, errors.New("unscripted lark-cli call")
	}
	reply := f.replies[i]
	f.mu.Unlock()
	if f.onCall != nil {
		f.onCall(i)
	}
	return []byte(reply.raw), reply.err
}

func (f *fakeLarkArtifactCLI) allCalls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func fakeLarkEnvelope(t *testing.T, identity string, data any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"ok": true, "identity": identity, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func fakeLarkFailure(identity, kind, subtype, secret string) string {
	raw, _ := json.Marshal(map[string]any{"ok": false, "identity": identity,
		"error": map[string]string{"type": kind, "subtype": subtype, "message": secret}})
	return string(raw)
}

func larkFlag(args []string, name string) string {
	for i := range args {
		if args[i] == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestLarkArtifactReadDocumentAnchorsAndRefreshes(t *testing.T) {
	cli := &fakeLarkArtifactCLI{}
	s := &Server{larkArtifactRun: cli.run}
	blockRef, ok := parseLarkArtifact("https://team.feishu.cn/docx/doc1?view=full#block_2")
	if !ok {
		t.Fatal("parse block share")
	}
	cli.replies = []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "revision_id": 8, "content": `<p id="block_2">first</p>`}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "revision_id": 9, "content": `<p id="block_2">second</p>`}})},
	}
	first, err := s.readLarkArtifact(t.Context(), blockRef)
	if err != nil || first.Content != `<p id="block_2">first</p>` || first.RevisionID != 8 || first.Location.BlockID != "block_2" {
		t.Fatalf("first read = %+v, %v", first, err)
	}
	second, err := s.readLarkArtifact(t.Context(), blockRef)
	if err != nil || second.Content != `<p id="block_2">second</p>` || len(cli.allCalls()) != 2 {
		t.Fatalf("fresh read = %+v, %v; calls=%d", second, err, len(cli.allCalls()))
	}
	args := cli.allCalls()[0]
	if got := larkFlag(args, "--doc"); got != "https://team.feishu.cn/docx/doc1?view=full" ||
		larkFlag(args, "--scope") != "section" || larkFlag(args, "--start-block-id") != "block_2" ||
		larkFlag(args, "--as") != "user" || larkFlag(args, "--detail") != "with-ids" {
		t.Fatalf("document arguments = %v", args)
	}

	shareRef, _ := parseLarkArtifact("https://team.feishu.cn/docx/doc1#share-selection-1")
	shareCLI := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
		"document_id": "doc1", "content": `<fragment>shared text</fragment>`}})}}}
	s = &Server{larkArtifactRun: shareCLI.run}
	got, err := s.readLarkArtifact(t.Context(), shareRef)
	if err != nil || got.Location.BlockID != "share-selection-1" {
		t.Fatalf("share read = %+v, %v", got, err)
	}
	args = shareCLI.allCalls()[0]
	if larkFlag(args, "--doc") != shareRef.share.URL || slices.Contains(args, "--scope") {
		t.Fatalf("share anchor was not delegated intact: %v", args)
	}
}

func TestLarkArtifactReadSheetPreservesRequestedLocation(t *testing.T) {
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "title": "Roadmap", "sheets": []map[string]any{
			{"sheet_id": "tab1", "title": "Overview"}, {"sheet_id": "tab2", "title": "Details"},
		}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "sheet_id": "tab2",
			"annotated_csv": "[row=2] name,value\n[row=3] alpha,42", "actual_range": "B2:C3",
			"row_indices": []int{2, 3}, "col_indices": []string{"B", "C"}, "has_more": true})},
	}}
	s := &Server{larkArtifactRun: cli.run}
	ref, _ := parseLarkArtifact("https://team.feishu.cn/sheets/sht1?sheet=tab2&range=B2:C4")
	got, err := s.readLarkArtifact(t.Context(), ref)
	if err != nil || got.Title != "Roadmap" || got.Location.SheetID != "tab2" || got.Location.SheetTitle != "Details" ||
		got.Location.RequestedRange != "B2:C4" || got.Location.ActualRange != "B2:C3" || !got.Truncated ||
		len(got.RowIndices) != 2 || !slices.Equal(got.ColIndices, []string{"B", "C"}) || !strings.Contains(got.Content, "alpha,42") {
		t.Fatalf("sheet read = %+v, %v", got, err)
	}
	args := cli.allCalls()[1]
	if larkFlag(args, "--sheet-id") != "tab2" || larkFlag(args, "--range") != "B2:C4" || larkFlag(args, "--as") != "user" {
		t.Fatalf("sheet arguments = %v", args)
	}
}

func TestLarkArtifactReadWikiRoutesToResolvedObject(t *testing.T) {
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"node": map[string]any{
			"node_token": "wik1", "obj_type": "docx", "obj_token": "doc9", "title": "Resolved"}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc9", "content": `<h1 id="block9">Body</h1>`}})},
	}}
	s := &Server{larkArtifactRun: cli.run}
	ref, _ := parseLarkArtifact("https://team.feishu.cn/wiki/wik1?from=share#block9")
	got, err := s.readLarkArtifact(t.Context(), ref)
	if err != nil || got.ArtifactID != ref.id || got.ShareID != ref.share.ID || got.Kind != "docx" || got.Content == "" {
		t.Fatalf("wiki read = %+v, %v", got, err)
	}
	args := cli.allCalls()[1]
	if larkFlag(args, "--doc") != "https://team.feishu.cn/docx/doc9?from=share" || larkFlag(args, "--start-block-id") != "block9" {
		t.Fatalf("resolved document arguments = %v", args)
	}
}

func TestLarkArtifactReadRejectsIdentityPermissionAndShapeFailures(t *testing.T) {
	ref, _ := parseLarkArtifact("https://team.feishu.cn/docx/doc1")
	for _, tc := range []struct {
		name, raw string
		runErr    error
		want      int
	}{
		{"bot identity", fakeLarkEnvelope(t, "bot", map[string]any{"document": map[string]any{"document_id": "doc1", "content": "secret"}}), nil, 409},
		{"explicit bot identity on failure", fakeLarkFailure("bot", "api", "not_found", "missing"), nil, 409},
		{"missing scope", fakeLarkFailure("user", "auth", "app_scope_not_applied", "secret-scope"), nil, 409},
		{"expired token", fakeLarkFailure("user", "auth", "access_token_expired", "secret-token"), nil, 409},
		{"missing identity auth failure", fakeLarkFailure("", "auth", "unauthorized", "login required"), nil, 409},
		{"auth failure mentioning not found", fakeLarkFailure("", "auth", "token_missing", "refresh token not found in keyring"), nil, 409},
		{"OAuth refresh token missing without auth type", fakeLarkFailure("", "api", "invalid_request", "refresh token not found"), nil, 409},
		{"missing identity forbidden", fakeLarkFailure("", "api", "forbidden", "permission denied"), nil, 403},
		{"missing identity HTTP 403", fakeLarkFailure("", "api", "http_error", "request failed with status 403"), nil, 403},
		{"missing identity HTTP 401", fakeLarkFailure("", "api", "http_error", "request failed with status 401"), nil, 409},
		{"HTTP 401 with missing token wording", fakeLarkFailure("", "api", "http_error", "HTTP 401: access token not found"), nil, 409},
		{"rate limit status wins over secondary 403", fakeLarkFailure("", "api", "rate_limit", "HTTP 429: too many requests for workbook 403"), nil, 503},
		{"missing identity not found", fakeLarkFailure("", "api", "not_found", "document missing"), nil, 404},
		{"missing identity rate limit", fakeLarkFailure("", "api", "rate_limit", "too many requests"), nil, 503},
		{"permission", fakeLarkFailure("user", "api", "permission_denied", "secret-permission"), nil, 403},
		{"permission mentioning token", fakeLarkFailure("user", "api", "permission_denied", "access token does not have permission"), nil, 403},
		{"not found", fakeLarkFailure("user", "api", "not_found", "secret-missing"), nil, 404},
		{"object node token not found", fakeLarkFailure("user", "api", "not_found", "node_token not found (404)"), nil, 404},
		{"object spreadsheet token invalid", fakeLarkFailure("user", "api", "invalid_request", "invalid spreadsheet_token"), nil, 404},
		{"object app token invalid", fakeLarkFailure("user", "api", "invalid_request", "invalid app_token"), nil, 404},
		{"object spreadsheet token invalid suffix", fakeLarkFailure("user", "api", "invalid_request", "spreadsheet_token invalid"), nil, 404},
		{"object node token invalid suffix", fakeLarkFailure("user", "api", "invalid_request", "node_token invalid"), nil, 404},
		{"HTTP 403 ignores incidental 401", fakeLarkFailure("user", "api", "http_error", "HTTP 403: permission denied for workbook 401"), nil, 403},
		{"HTTP 403 ignores incidental 429", fakeLarkFailure("user", "api", "http_error", "HTTP 403: permission denied for workbook 429"), nil, 403},
		{"app access token expired", fakeLarkFailure("", "auth", "invalid_request", "app_access_token expired"), nil, 409},
		{"object token and rate limit", fakeLarkFailure("user", "api", "rate_limit", "too many requests; token bucket exhausted"), nil, 503},
		{"malformed", "not-json", nil, 502},
		{"process failure", "", errors.New("private stderr"), 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{larkArtifactRun: func(context.Context, []string) ([]byte, error) { return []byte(tc.raw), tc.runErr }}
			got, err := s.readLarkArtifact(t.Context(), ref)
			var readErr *larkArtifactReadError
			if !errors.As(err, &readErr) || readErr.status != tc.want || got.Content != "" ||
				strings.Contains(readErr.text, "secret") || strings.Contains(readErr.text, "private stderr") {
				t.Fatalf("result = %+v, error = %+v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestLarkArtifactReadClassifiesStderrErrors(t *testing.T) {
	ref := mustLarkRef(t, "https://team.feishu.cn/docx/doc1")
	execErr := func(stderr string) error {
		return &larkCLIExecError{err: errors.New("exit status 1"), stderr: []byte(stderr)}
	}
	for _, tc := range []struct {
		name     string
		stdout   string
		runErr   error
		wantCode int
		wantText string
	}{
		{
			name:   "stderr permission code 3380004 with empty stdout",
			stdout: "",
			runErr: execErr(`{
  "ok": false,
  "identity": "user",
  "error": {
    "type": "api",
    "subtype": "unknown",
    "code": 3380004,
    "message": "No permission to operate on this document: secret-doc-id",
    "log_id": "secret-log-id",
    "troubleshooter": "https://open.feishu.cn/search?log_id=secret"
  },
  "_notice": {"update": {"command": "lark-cli update"}}
}`),
			wantCode: http.StatusForbidden,
			wantText: "无权读取",
		},
		{
			name:     "stderr docx permission code 1770032 without keyword",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","subtype":"unknown","code":1770032,"message":"blocked"}}`),
			wantCode: http.StatusForbidden,
			wantText: "无权读取",
		},
		{
			name:     "stderr drive/sheet permission codes and access-denied wording",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":"ERR_ACCESS","message":"access denied"}}`),
			wantCode: http.StatusForbidden,
			wantText: "无权读取",
		},
		{
			name:     "stderr drive permission code 1061004",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":1061004,"message":"denied"}}`),
			wantCode: http.StatusForbidden,
			wantText: "无权读取",
		},
		{
			name:     "stderr docx not found code 1770002",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":1770002,"message":"missing"}}`),
			wantCode: http.StatusNotFound,
			wantText: "不存在或已删除",
		},
		{
			name:     "stderr docx not found code 3380002",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","subtype":"unknown","code":3380002,"message":"Invalid document_id or document not found."}}`),
			wantCode: http.StatusNotFound,
			wantText: "不存在或已删除",
		},
		{
			name:   "stderr wiki invalid token code 131013 does not misclassify as auth",
			stdout: "",
			runErr: execErr(`{
  "ok": false,
  "identity": "user",
  "error": {
    "type": "api",
    "subtype": "invalid_parameters",
    "code": 131013,
    "message": "token is invalid",
    "hint": "The resource token is invalid. Do not retry the same token, switch identity, or reauthorize."
  }
}`),
			wantCode: http.StatusNotFound,
			wantText: "不存在或已删除",
		},
		{
			name:     "stderr sheets record not found code 40400",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","subtype":"server_error","code":40400,"message":"record not found"}}`),
			wantCode: http.StatusNotFound,
			wantText: "不存在或已删除",
		},
		{
			name:     "stderr missing scope code 99991672",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":99991672,"message":"missing access"}}`),
			wantCode: http.StatusConflict,
			wantText: "缺少读取范围",
		},
		{
			name:     "stderr expired token code 99991663",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":99991663,"message":"invalid"}}`),
			wantCode: http.StatusConflict,
			wantText: "授权已失效",
		},
		{
			name:     "stderr bot identity",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"bot","error":{"type":"api","code":3380004,"message":"no permission"}}`),
			wantCode: http.StatusConflict,
			wantText: "用户身份授权",
		},
		{
			name:     "stderr rate limit code 99991400",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":99991400,"message":"busy"}}`),
			wantCode: http.StatusServiceUnavailable,
			wantText: "请求较多",
		},
		{
			name:     "stderr config error does not leak profile or misclassify as 404",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"config","subtype":"not_configured","message":"profile \"secret-profile\" not found","hint":"run lark-cli profile list"}}`),
			wantCode: http.StatusServiceUnavailable,
			wantText: "配置异常",
		},
		{
			name:     "stderr network timeout",
			stdout:   "",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"network","message":"dial tcp timeout"}}`),
			wantCode: http.StatusServiceUnavailable,
			wantText: "超时",
		},
		{
			name:     "stderr warning prefix before JSON",
			stdout:   "",
			runErr:   execErr("warning: {not-envelope}\n{\"ok\":false,\"identity\":\"user\",\"error\":{\"type\":\"api\",\"code\":3380004,\"message\":\"No permission\"}}"),
			wantCode: http.StatusForbidden,
			wantText: "无权读取",
		},
		{
			name:     "empty object stdout falls back to stderr error",
			stdout:   "{}",
			runErr:   execErr(`{"ok":false,"identity":"user","error":{"type":"api","code":3380004,"message":"No permission"}}`),
			wantCode: http.StatusForbidden,
			wantText: "无权读取",
		},
		{
			name:     "plain text stderr never leaks internal path or command",
			stdout:   "",
			runErr:   execErr("/home/secret/.local/bin/lark-cli docs +fetch: exit status 1"),
			wantCode: http.StatusBadGateway,
			wantText: "暂时不可用",
		},
		{
			name:     "empty stdout and empty stderr returns 502",
			stdout:   "",
			runErr:   execErr(""),
			wantCode: http.StatusBadGateway,
			wantText: "暂时不可用",
		},
		{
			name:     "ok true payload in stderr on non-zero exit is never accepted as success",
			stdout:   "",
			runErr:   execErr(`{"ok":true,"identity":"user","data":{"document":{"document_id":"doc1","content":"<p>forged</p>"}}}`),
			wantCode: http.StatusBadGateway,
			wantText: "暂时不可用",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{larkArtifactRun: func(context.Context, []string) ([]byte, error) {
				return []byte(tc.stdout), tc.runErr
			}}
			got, err := s.readLarkArtifact(t.Context(), ref)
			var readErr *larkArtifactReadError
			if !errors.As(err, &readErr) || readErr.status != tc.wantCode || !strings.Contains(readErr.text, tc.wantText) || got.Content != "" {
				t.Fatalf("result = %+v, err = %+v; want status %d containing %q", got, err, tc.wantCode, tc.wantText)
			}
			for _, leaked := range []string{"secret", "lark-cli", "/home/", "troubleshooter", "docs +fetch"} {
				if strings.Contains(readErr.text, leaked) {
					t.Fatalf("error text %q leaked internal detail %q", readErr.text, leaked)
				}
			}
		})
	}
}

func TestLarkArtifactReadRejectsUnsupportedInvalidAndOversizedInput(t *testing.T) {
	calls := 0
	s := &Server{larkArtifactRun: func(context.Context, []string) ([]byte, error) {
		calls++
		return nil, nil
	}}
	fileRef, _ := parseLarkArtifact("https://team.feishu.cn/file/file1")
	if _, err := s.readLarkArtifact(t.Context(), fileRef); larkErrorStatus(err) != 422 || calls != 0 {
		t.Fatalf("unsupported read: status=%d calls=%d", larkErrorStatus(err), calls)
	}
	badRange, _ := parseLarkArtifact("https://team.feishu.cn/sheets/sht1?sheet=tab1&range=tab1!A1:B2")
	if _, err := s.readLarkArtifact(t.Context(), badRange); larkErrorStatus(err) != 422 || calls != 0 {
		t.Fatalf("invalid range: status=%d calls=%d", larkErrorStatus(err), calls)
	}
	huge := `{"ok":true,"identity":"user","data":{"padding":"` + strings.Repeat("x", maxLarkArtifactOutput) + `"}}`
	s.larkArtifactRun = func(context.Context, []string) ([]byte, error) { return []byte(huge), nil }
	if _, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1")); larkErrorStatus(err) != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized output status = %d, %v", larkErrorStatus(err), err)
	}
}

func mustLarkRef(t *testing.T, raw string) larkArtifactRef {
	t.Helper()
	ref, ok := parseLarkArtifact(raw)
	if !ok {
		t.Fatalf("invalid fixture %q", raw)
	}
	return ref
}

func larkErrorStatus(err error) int {
	var readErr *larkArtifactReadError
	if errors.As(err, &readErr) {
		return readErr.status
	}
	return 0
}

func TestLarkArtifactReadDocumentPopulatesTitleFromXMLAndWikiFallback(t *testing.T) {
	// 1. Direct docx read extracts and unescapes <title>.
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc1", "content": `<title id="doc1">语音 &amp; 交互设计</title><p id="p1">正文</p>`}})},
	}}
	s := &Server{larkArtifactRun: cli.run}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if err != nil || got.Title != "语音 & 交互设计" {
		t.Fatalf("docx title = %q, err=%v", got.Title, err)
	}

	// 2. Wiki section read (no <title> in fragment) falls back to wiki node title.
	wikiCLI := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"node": map[string]any{
			"node_token": "wik9", "obj_type": "docx", "obj_token": "doc9", "title": "知识库文档标题"}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
			"document_id": "doc9", "content": `<fragment><p id="blk1">片段正文</p></fragment>`}})},
	}}
	s = &Server{larkArtifactRun: wikiCLI.run}
	got, err = s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/wiki/wik9#blk1"))
	if err != nil || got.Title != "知识库文档标题" {
		t.Fatalf("wiki fallback title = %q, err=%v", got.Title, err)
	}
}

func TestLarkArtifactReadDocumentTableMetaAsyncAndCachedByRevision(t *testing.T) {
	// 1. larkAPIReadAllowed permits reading a docx block and rejects traversal.
	if !larkAPIReadAllowed([]string{"api", "GET", "/open-apis/docx/v1/documents/doc1/blocks/tbl1", "--as", "user", "--format", "json"}) {
		t.Fatal("docx block read should be allowed")
	}
	if larkAPIReadAllowed([]string{"api", "GET", "/open-apis/docx/v1/documents/doc1/blocks/../secret", "--as", "user", "--format", "json"}) {
		t.Fatal("path traversal must be rejected")
	}

	// 2. Opening a doc with tables MUST NOT block on per-table API calls; only docs +fetch runs.
	var fetchCalls, blockCalls atomic.Int32
	sp, _, call := newLarkArtifactReadAPI(t)
	sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		switch {
		case len(args) >= 2 && args[0] == "docs" && args[1] == "+fetch":
			fetchCalls.Add(1)
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
				"document_id": "doc1",
				"revision_id": 5,
				"content": `<title id="doc1">信息表测试</title>` +
					`<table id="tbl1"><tbody><tr><td><p>PRD</p></td><td><p>值</p></td></tr></tbody></table>` +
					`<table id="tbl2"><tbody><tr><td><p>普通</p></td><td><p>值</p></td></tr></tbody></table>` +
					`<table id="tblFail"><tbody><tr><td><p>失败</p></td></tr></tbody></table>`,
			}})), nil
		case len(args) >= 3 && args[0] == "api" && args[2] == "/open-apis/docx/v1/documents/doc1/blocks/tbl1":
			blockCalls.Add(1)
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"block": map[string]any{
				"block_id": "tbl1",
				"table":    map[string]any{"property": map[string]any{"header_column": true, "header_row": false}},
			}})), nil
		case len(args) >= 3 && args[0] == "api" && args[2] == "/open-apis/docx/v1/documents/doc1/blocks/tbl2":
			blockCalls.Add(1)
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"block": map[string]any{
				"block_id": "tbl2",
				"table":    map[string]any{"property": map[string]any{"header_column": false, "header_row": false}},
			}})), nil
		case len(args) >= 3 && args[0] == "api" && args[2] == "/open-apis/docx/v1/documents/doc1/blocks/tblFail":
			blockCalls.Add(1)
			return []byte(fakeLarkFailure("user", "api", "forbidden", "unsupported")), nil
		case len(args) >= 3 && args[0] == "api" && args[2] == "/open-apis/drive/v1/metas/batch_query":
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"metas": []map[string]any{{}}})), nil
		default:
			t.Fatalf("unexpected lark-cli call: %v", args)
			return nil, nil
		}
	}
	got, err := sp.s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/docx/doc1"))
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if fetchCalls.Load() != 1 || blockCalls.Load() != 0 || len(got.TableMeta) != 0 {
		t.Fatalf("read must not block on table metadata: fetch=%d blocks=%d meta=%+v", fetchCalls.Load(), blockCalls.Load(), got.TableMeta)
	}

	// 3. Dedicated async tables_only /lookup fetches granted table metadata without touching doc/user APIs,
	// caches results by (doc, revision), and reports failed tables in retry.
	rec := call("POST", "/api/super/lark-artifact/lookup", map[string]any{
		"doc": "doc1", "doc_rev": 5, "tables": []string{"tbl1", "tbl2", "tblFail", "tblUngranted"}, "tables_only": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("lookup = %d %s", rec.Code, rec.Body.String())
	}
	var out larkLookupResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Doc != nil {
		t.Fatalf("tables_only lookup must not fetch doc meta: %+v", out.Doc)
	}
	if !out.Tables["tbl1"].HeaderColumn || out.Tables["tbl1"].HeaderRow {
		t.Fatalf("tbl1 meta = %+v", out.Tables)
	}
	if _, exists := out.Tables["tbl2"]; exists {
		t.Fatalf("plain tbl2 should not emit header meta: %+v", out.Tables)
	}
	if !slices.Equal(out.Retry.Tables, []string{"tblFail"}) {
		t.Fatalf("retry.tables = %v, want [tblFail]", out.Retry.Tables)
	}
	if blockCalls.Load() != 3 {
		t.Fatalf("blockCalls = %d, want 3 (ungranted table must be ignored)", blockCalls.Load())
	}

	// 4. Same revision hits cache for both tbl1 and plain tbl2 (0 extra API calls).
	rec = call("POST", "/api/super/lark-artifact/lookup", map[string]any{
		"doc": "doc1", "doc_rev": 5, "tables": []string{"tbl1", "tbl2"}, "tables_only": true,
	})
	if rec.Code != http.StatusOK || blockCalls.Load() != 3 {
		t.Fatalf("cached lookup = %d blockCalls=%d", rec.Code, blockCalls.Load())
	}
	var cachedOut larkLookupResult
	if err := json.Unmarshal(rec.Body.Bytes(), &cachedOut); err != nil || !cachedOut.Tables["tbl1"].HeaderColumn {
		t.Fatalf("cached tables = %+v, err=%v", cachedOut.Tables, err)
	}

	// 5. New document revision invalidates cache and refreshes from Feishu.
	rec = call("POST", "/api/super/lark-artifact/lookup", map[string]any{
		"doc": "doc1", "doc_rev": 6, "tables": []string{"tbl1"}, "tables_only": true,
	})
	if rec.Code != http.StatusOK || blockCalls.Load() != 4 {
		t.Fatalf("new revision lookup = %d blockCalls=%d (want 4)", rec.Code, blockCalls.Load())
	}
}
