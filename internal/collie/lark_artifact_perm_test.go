package collie

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLarkArtifactApplyPermFlowAndPersistence(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	const raw = "https://team.feishu.cn/wiki/wikiTok403"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om1", "请看 "+raw, nil)

	var seenArgs [][]string
	readAllowed := false
	sp.s.larkWhoamiRun = func(_ context.Context, _ []string) ([]byte, error) {
		return []byte(`{"identity":"user","available":true,"onBehalfOf":{"userName":"Alice"}}`), nil
	}
	sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		seenArgs = append(seenArgs, slices.Clone(args))
		if len(args) >= 2 && args[0] == "drive" && args[1] == "+apply-permission" {
			return []byte(`{"ok":true,"identity":"user","data":{}}`), nil
		}
		if len(args) >= 2 && args[0] == "wiki" && args[1] == "+node-get" {
			if !readAllowed {
				return nil, &larkCLIExecError{
					err:    errors.New("exit 1"),
					stderr: []byte(`{"ok":false,"identity":"user","error":{"type":"authorization","subtype":"permission_denied","code":131006,"message":"user lacks permission"}}`),
				}
			}
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"node_token": "wikiTok403", "obj_token": "doc1", "obj_type": "docx"})), nil
		}
		if len(args) >= 2 && args[0] == "docs" && args[1] == "+fetch" {
			return []byte(fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{"document_id": "doc1", "content": `<p>ok</p>`}})), nil
		}
		t.Fatalf("unexpected lark-cli args: %v", args)
		return nil, nil
	}

	readBody := map[string]any{"conv": "larkx:chat1", "message_id": "om1", "url": raw}
	rec := call("POST", "/api/super/lark-artifact/read", readBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("initial read = %d %s", rec.Code, rec.Body)
	}
	var errResp struct {
		Error           string             `json:"error"`
		Code            string             `json:"code"`
		PermissionApply *larkPermApplyMeta `json:"permission_apply"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("decode 403: %v", err)
	}
	if errResp.Code != "permission_denied" || errResp.PermissionApply == nil || !errResp.PermissionApply.Supported ||
		errResp.PermissionApply.UserName != "Alice" || errResp.PermissionApply.Applied != nil {
		t.Fatalf("unexpected 403 meta: %+v", errResp)
	}

	// Apply permission with leading-dash remark to verify safe --remark=VALUE encoding.
	applyBody := map[string]any{
		"conv": "larkx:chat1", "message_id": "om1", "url": raw,
		"perm": "edit", "remark": "  -need edit access  ",
	}
	rec = call("POST", "/api/super/lark-artifact/apply-permission", applyBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply-permission = %d %s", rec.Code, rec.Body)
	}
	var applyResp struct {
		OK      bool             `json:"ok"`
		Applied *larkPermApplied `json:"applied"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &applyResp); err != nil || !applyResp.OK ||
		applyResp.Applied == nil || applyResp.Applied.Perm != "edit" || applyResp.Applied.Remark != "-need edit access" || applyResp.Applied.AppliedAt <= 0 {
		t.Fatalf("apply response = %+v, err=%v", applyResp, err)
	}
	wantApply := []string{"drive", "+apply-permission", "--token", "wikiTok403", "--type", "wiki", "--perm", "edit", "--remark=-need edit access", "--as", "user", "--format", "json"}
	if !slices.ContainsFunc(seenArgs, func(a []string) bool { return slices.Equal(a, wantApply) }) {
		t.Fatalf("missing expected apply args %v in %v", wantApply, seenArgs)
	}

	// Subsequent 403 read surfaces the persisted applied state.
	rec = call("POST", "/api/super/lark-artifact/read", readBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("second 403 read = %d %s", rec.Code, rec.Body)
	}
	errResp = struct {
		Error           string             `json:"error"`
		Code            string             `json:"code"`
		PermissionApply *larkPermApplyMeta `json:"permission_apply"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil ||
		errResp.PermissionApply == nil || errResp.PermissionApply.Applied == nil ||
		errResp.PermissionApply.Applied.Perm != "edit" || errResp.PermissionApply.Applied.Remark != "-need edit access" {
		t.Fatalf("second 403 missing persisted applied state: %+v", errResp)
	}

	// Once the owner grants permission and read succeeds, the persisted record is cleared.
	readAllowed = true
	rec = call("POST", "/api/super/lark-artifact/read", readBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("approved read = %d %s", rec.Code, rec.Body)
	}
	if got := sp.s.larkPermApplied("https://team.feishu.cn/wiki/wikiTok403"); got != nil {
		t.Fatalf("persisted applied record should be cleared after successful read, got %+v", got)
	}

	// Records older than 7 days expire and are deleted on lookup.
	expiredAt := time.Now().Add(-8 * 24 * time.Hour).Unix()
	if _, err := sp.db.Exec(
		`INSERT INTO lark_perm_requests(canonical, perm, remark, applied_at) VALUES(?, ?, ?, ?)`,
		"https://team.feishu.cn/wiki/expired1", "view", "old", expiredAt,
	); err != nil {
		t.Fatalf("insert expired row: %v", err)
	}
	if got := sp.s.larkPermApplied("https://team.feishu.cn/wiki/expired1"); got != nil {
		t.Fatalf("expired record returned %+v, want nil", got)
	}
	var remaining int
	if err := sp.db.QueryRow(`SELECT COUNT(*) FROM lark_perm_requests WHERE canonical = ?`, "https://team.feishu.cn/wiki/expired1").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("expired row count = %d, err=%v; want 0", remaining, err)
	}
}

func TestLarkArtifactApplyPermAllTypesAndValidation(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	cases := []struct {
		url      string
		wantType string
		wantTok  string
	}{
		{"https://team.feishu.cn/docx/d1", "docx", "d1"},
		{"https://team.feishu.cn/docs/d2", "doc", "d2"},
		{"https://team.feishu.cn/sheets/s1", "sheet", "s1"},
		{"https://team.feishu.cn/base/b1", "bitable", "b1"},
		{"https://team.feishu.cn/wiki/w1", "wiki", "w1"},
		{"https://team.feishu.cn/slides/sl1", "slides", "sl1"},
		{"https://team.feishu.cn/mindnotes/m1", "mindnote", "m1"},
		{"https://team.feishu.cn/file/f1", "file", "f1"},
	}
	var lastArgs []string
	sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		lastArgs = slices.Clone(args)
		return []byte(`{"ok":true,"identity":"user","data":{}}`), nil
	}
	for _, tc := range cases {
		rec := call("POST", "/api/super/lark-artifact/apply-permission", map[string]any{
			"session": "pane:1", "url": tc.url, "perm": "view",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s -> %d %s", tc.url, rec.Code, rec.Body)
		}
		want := []string{"drive", "+apply-permission", "--token", tc.wantTok, "--type", tc.wantType, "--perm", "view", "--as", "user", "--format", "json"}
		if !slices.Equal(lastArgs, want) {
			t.Fatalf("%s args = %v, want %v", tc.url, lastArgs, want)
		}
	}

	// Validation errors must fail before calling lark-cli.
	lastArgs = nil
	for _, bad := range []map[string]any{
		{"session": "pane:1", "url": "https://team.feishu.cn/docx/d1", "perm": "full_access"},
		{"session": "pane:1", "url": "https://team.feishu.cn/docx/d1", "perm": ""},
		{"session": "pane:1", "url": "https://team.feishu.cn/docx/d1", "perm": "view", "remark": strings.Repeat("a", 201)},
		{"session": "pane:1", "url": "https://team.feishu.cn/docx/d1", "perm": "view", "remark": "line1\nline2"},
	} {
		rec := call("POST", "/api/super/lark-artifact/apply-permission", bad)
		if rec.Code != http.StatusBadRequest || lastArgs != nil {
			t.Fatalf("bad %v -> %d %s, lastArgs=%v", bad, rec.Code, rec.Body, lastArgs)
		}
	}
}

func TestLarkArtifactApplyPermErrorMappingAndDedup(t *testing.T) {
	cases := []struct {
		code   string
		status int
		want   string
	}{
		{"1063006", http.StatusTooManyRequests, "每日最多 5 次"},
		{"1063007", http.StatusUnprocessableEntity, "暂不支持在线申请权限"},
		{"1063002", http.StatusForbidden, "未开放权限申请"},
		{"1063004", http.StatusForbidden, "未开放权限申请"},
		{"1063005", http.StatusNotFound, "不存在或已删除"},
		{"1066001", http.StatusServiceUnavailable, "暂时繁忙"},
		{"99991672", http.StatusConflict, "缺少权限申请范围"},
	}
	for _, tc := range cases {
		stderr := []byte(`{"ok":false,"identity":"user","error":{"type":"api","subtype":"error","code":` + tc.code + `,"message":"err"}}`)
		err := decodeLarkApplyPermEnvelope(nil, &larkCLIExecError{err: errors.New("exit 1"), stderr: stderr})
		var readErr *larkArtifactReadError
		if !errors.As(err, &readErr) || readErr.status != tc.status || !strings.Contains(readErr.text, tc.want) {
			t.Fatalf("code %s -> %v (want %d %q)", tc.code, err, tc.status, tc.want)
		}
	}

	// Concurrent apply on the same canonical URL must be deduplicated with 409.
	sp, _, call := newLarkArtifactReadAPI(t)
	started := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	sp.s.larkArtifactRun = func(_ context.Context, _ []string) ([]byte, error) {
		calls++
		close(started)
		<-release
		return []byte(`{"ok":true,"identity":"user","data":{}}`), nil
	}
	body := map[string]any{"session": "pane:1", "url": "https://team.feishu.cn/docx/dup1", "perm": "view"}
	done := make(chan int, 1)
	go func() {
		done <- call("POST", "/api/super/lark-artifact/apply-permission", body).Code
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first apply did not start")
	}
	dup := call("POST", "/api/super/lark-artifact/apply-permission", body)
	close(release)
	firstCode := <-done
	if firstCode != http.StatusOK || dup.Code != http.StatusConflict || calls != 1 {
		t.Fatalf("first=%d dup=%d calls=%d", firstCode, dup.Code, calls)
	}
}

func TestNodeLarkApplyPermAndWhoamiHandlers(t *testing.T) {
	var seen []string
	s := &Server{
		larkArtifactRun: func(_ context.Context, args []string) ([]byte, error) {
			seen = slices.Clone(args)
			return []byte(`{"ok":true,"identity":"user","data":{}}`), nil
		},
		larkWhoamiRun: func(_ context.Context, _ []string) ([]byte, error) {
			return []byte(`{"identity":"user","available":true,"onBehalfOf":{"userName":"Bob"}}`), nil
		},
	}
	routes := s.NodeRoutes()

	// Reject bad payload on node route.
	badReq := httptest.NewRequest(http.MethodPost, nodeLarkApplyPermPath, bytes.NewBufferString(`{"token":"../bad","type":"docx","perm":"view"}`))
	badRec := httptest.NewRecorder()
	routes.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest || seen != nil {
		t.Fatalf("bad node apply = %d, seen=%v", badRec.Code, seen)
	}

	// Valid apply payload on node route.
	goodReq := httptest.NewRequest(http.MethodPost, nodeLarkApplyPermPath, bytes.NewBufferString(`{"token":"doc123","type":"mindnote","perm":"view","remark":"hello"}`))
	goodRec := httptest.NewRecorder()
	routes.ServeHTTP(goodRec, goodReq)
	if goodRec.Code != http.StatusOK {
		t.Fatalf("good node apply = %d %s", goodRec.Code, goodRec.Body)
	}
	want := []string{"drive", "+apply-permission", "--token", "doc123", "--type", "mindnote", "--perm", "view", "--remark=hello", "--as", "user", "--format", "json"}
	if !slices.Equal(seen, want) {
		t.Fatalf("node apply args = %v, want %v", seen, want)
	}

	// Whoami route returns user_name.
	whoReq := httptest.NewRequest(http.MethodGet, nodeLarkWhoamiPath, nil)
	whoRec := httptest.NewRecorder()
	routes.ServeHTTP(whoRec, whoReq)
	var who nodeLarkWhoamiResp
	if whoRec.Code != http.StatusOK || json.Unmarshal(whoRec.Body.Bytes(), &who) != nil || who.UserName != "Bob" {
		t.Fatalf("node whoami = %d %s (%+v)", whoRec.Code, whoRec.Body, who)
	}
}
