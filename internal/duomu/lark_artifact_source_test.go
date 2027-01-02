package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func newLarkArtifactReadAPI(t *testing.T) (*Super, *extHost, func(string, string, any) *httptest.ResponseRecorder) {
	t.Helper()
	sp, db, call := newPendingTestEnv(t)
	h := &extHost{cat: map[string]*ExtManifest{larkxID: fakeManifest(larkxID, "receive")},
		sets: map[string]ExtSetting{larkxID: {ID: larkxID, Enabled: true}}, store: newExtStore(db)}
	sp.s.setExt(h)
	return sp, h, call
}

func putLarkArtifactMessage(t *testing.T, sp *Super, conv, id, text string, view *extproto.MessageView) {
	t.Helper()
	added, err := putInboxMsg(sp.db, InboxMsg{Conv: conv, ID: id, Text: text, View: view, At: time.Now()})
	if err != nil || !added {
		t.Fatalf("put message: added=%v err=%v", added, err)
	}
}

func TestLarkArtifactReadAPIValidatesStoredMessageSource(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	const raw = "https://team.feishu.cn/docx/doc1?from=chat#block1"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om1", "请看 "+raw, nil)
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{
		"document": map[string]any{"document_id": "doc1", "content": `<p id="block1">authorized body</p>`}})}}}
	sp.s.larkArtifactRun = cli.run
	body := map[string]any{"conv": "larkx:chat1", "message_id": "om1", "url": raw}
	rec := call("POST", "/api/super/lark-artifact/read", body)
	var got larkArtifactReadResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Content != `<p id="block1">authorized body</p>` ||
		got.URL != raw || got.Location.BlockID != "block1" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("message read = %d %s", rec.Code, rec.Body)
	}
	before := len(cli.allCalls())
	for _, forged := range []map[string]any{
		{"conv": "larkx:chat1", "message_id": "om1", "url": "https://team.feishu.cn/docx/other"},
		{"conv": "larkx:chat2", "message_id": "om1", "url": raw},
		{"conv": "other:chat1", "message_id": "om1", "url": raw},
		{"conv": "larkx:chat1", "message_id": "missing", "url": raw},
	} {
		rec = call("POST", "/api/super/lark-artifact/read", forged)
		if rec.Code != 404 || strings.Contains(rec.Body.String(), "authorized body") || len(cli.allCalls()) != before {
			t.Fatalf("forged source = %d %s; calls=%d", rec.Code, rec.Body, len(cli.allCalls()))
		}
	}
}

func TestLarkArtifactReadVerifiesLocalizedHistoryMessage(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkInbox)
	const chat, message = "123", "456"
	conv, _, err := h.fileIncoming(manifest, incomingMsg{Chat: chat, ID: message, Text: "Source preview", At: time.Now(), Live: true})
	if err != nil {
		t.Fatal(err)
	}
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	const doc = "https://example.feishu.cn/docx/SampleEnglish"
	hub := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "ext", func(_ context.Context, method string, input json.RawMessage) (any, error) {
		var req extproto.InboxLarkActionRequest
		if err := json.Unmarshal(input, &req); err != nil {
			return nil, err
		}
		if method != extproto.MInboxLarkAction || req.Action != "read_message" || req.ChatID != chat || req.Lang != "en" {
			t.Errorf("unexpected message lookup: %s %+v", method, req)
		}
		sourceChat := chat
		if req.MessageID != message {
			sourceChat = "789"
		}
		return extproto.InboxLarkActionResult{Messages: []extproto.Message{{ID: req.MessageID, ChatID: sourceChat,
			Text: "Read " + doc}}}, nil
	}, nil)
	go hub.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: hub, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	var req larkArtifactReadRequest
	if err := json.Unmarshal([]byte(`{"lang":"en"}`), &req); err != nil {
		t.Fatal(err)
	}
	req.Conv, req.MessageID, req.URL = conv.ID, message, doc
	if _, err := sp.s.resolveLarkArtifactSource(t.Context(), req); err != nil {
		t.Errorf("localized native history link rejected: %v", err)
	}
	req.URL = strings.TrimSuffix(doc, "English")
	if _, err := sp.s.resolveLarkArtifactSource(t.Context(), req); err == nil {
		t.Error("accepted a document token that merely prefixes the linked token")
	}
	req.MessageID, req.URL = "999", doc
	if _, err := sp.s.resolveLarkArtifactSource(t.Context(), req); err == nil {
		t.Error("accepted a connector row from another conversation")
	}
	if rows := h.store.msgs(conv.ID, time.Time{}); len(rows) != 0 {
		t.Errorf("reader wrote transient history to the inbox: %d rows", len(rows))
	}
}

func TestLarkArtifactReadVerifiesNativeReplyQuoteURL(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capLarkInbox)
	const chat, message = "321", "654"
	conv, _, err := h.fileIncoming(manifest, incomingMsg{Chat: chat, ID: message, Text: "同意", At: time.Now(), Live: true})
	if err != nil {
		t.Fatal(err)
	}
	hubConn, extConn := net.Pipe()
	defer hubConn.Close()
	defer extConn.Close()
	const quotedDoc = "https://example.feishu.cn/docx/QuotedDoc123"
	hub := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	remote := extproto.NewPeer(extConn, extConn, "ext", func(_ context.Context, method string, input json.RawMessage) (any, error) {
		var req extproto.InboxLarkActionRequest
		if err := json.Unmarshal(input, &req); err != nil {
			return nil, err
		}
		return extproto.InboxLarkActionResult{Messages: []extproto.Message{{
			ID:     req.MessageID,
			ChatID: chat,
			Text:   "同意",
			LarkMessage: extproto.LarkMessage{
				ReplyQuote: &extproto.LarkReplyQuote{Summary: "请看文档 " + quotedDoc},
			},
		}}}, nil
	}, nil)
	go hub.Serve(t.Context())
	go remote.Serve(t.Context())
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = &extRun{h: h, man: manifest, peer: hub, proc: extProcState{State: extRunning}}
	h.mu.Unlock()

	req := larkArtifactReadRequest{Conv: conv.ID, MessageID: message, URL: quotedDoc}
	if _, err := sp.s.resolveLarkArtifactSource(t.Context(), req); err != nil {
		t.Fatalf("closed conversation reply quote link rejected: %v", err)
	}
	req.URL = "https://example.feishu.cn/docx/QuotedDoc"
	if _, err := sp.s.resolveLarkArtifactSource(t.Context(), req); err == nil {
		t.Fatal("accepted a prefix URL that is not an exact link in ReplyQuote.Summary")
	}
	req.URL = "https://example.feishu.cn/docx/UnrelatedDoc"
	if _, err := sp.s.resolveLarkArtifactSource(t.Context(), req); err == nil {
		t.Fatal("accepted an unrelated URL not present in ReplyQuote.Summary")
	}
	if rows := h.store.msgs(conv.ID, time.Time{}); len(rows) != 0 {
		t.Errorf("reader wrote transient history to the inbox: %d rows", len(rows))
	}
}

func TestLarkArtifactMessageSourceIncludesOptionsAndReplyQuote(t *testing.T) {
	const raw = "https://team.feishu.cn/docx/doc-source#block-source"
	for _, tc := range []struct {
		name string
		msg  InboxMsg
	}{
		{name: "option URL", msg: InboxMsg{View: &extproto.MessageView{Nodes: []extproto.MessageNode{{
			Kind: "actions", Options: []extproto.MessageOption{{Text: "打开分享", URL: raw}},
		}}}}},
		{name: "reply quote", msg: InboxMsg{LarkMessage: extproto.LarkMessage{
			ReplyQuote: &extproto.LarkReplyQuote{Summary: "引用的分享 " + raw},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, _, _ := newLarkArtifactReadAPI(t)
			msg := tc.msg
			msg.Conv, msg.ID, msg.At = "larkx:chat-source", "om-source", time.Now()
			added, err := putInboxMsg(sp.db, msg)
			if err != nil || !added {
				t.Fatalf("put message: added=%v err=%v", added, err)
			}
			if err := sp.s.verifyLarkArtifactMessage(msg.Conv, msg.ID, raw); err != nil {
				t.Fatalf("stored source was rejected: %v", err)
			}
			if err := sp.s.verifyLarkArtifactMessage(msg.Conv, msg.ID, "https://team.feishu.cn/docx/other"); err == nil {
				t.Fatal("unrelated URL was accepted")
			}
		})
	}
}

func TestLarkArtifactReadAPIConsumesRealAdapterFixture(t *testing.T) {
	rawFixture, err := os.ReadFile(filepath.Join("..", "..", "extensions", "larkx", "test", "fixtures", "lark-artifact-redacted.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Conv string                `json:"conv"`
		ID   string                `json:"id"`
		Text string                `json:"text"`
		View *extproto.MessageView `json:"view"`
		URLs []string              `json:"urls"`
	}
	if err := json.Unmarshal(rawFixture, &fixture); err != nil || len(fixture.URLs) != 3 || fixture.View == nil {
		t.Fatalf("real adapter fixture: %v", err)
	}
	for _, raw := range fixture.URLs {
		t.Run(mustLarkRef(t, raw).kind, func(t *testing.T) {
			sp, _, call := newLarkArtifactReadAPI(t)
			putLarkArtifactMessage(t, sp, fixture.Conv, fixture.ID, fixture.Text, fixture.View)
			ref := mustLarkRef(t, raw)
			var replies []fakeLarkArtifactReply
			switch ref.kind {
			case "docx":
				replies = []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
					"document_id": ref.token, "content": `<p id="block-redacted">doc body</p>`}})}}
			case "wiki":
				replies = []fakeLarkArtifactReply{
					{raw: fakeLarkEnvelope(t, "user", map[string]any{"node": map[string]any{
						"node_token": ref.token, "obj_type": "docx", "obj_token": "doc-resolved"}})},
					{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{
						"document_id": "doc-resolved", "content": `<p id="block-wiki">wiki body</p>`}})},
				}
			case "sheet":
				replies = []fakeLarkArtifactReply{
					{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": ref.token, "sheets": []map[string]any{
						{"sheet_id": "tab-redacted", "title": "Data"}}})},
					{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": ref.token, "sheet_id": "tab-redacted",
						"annotated_csv": "[row=2] name,value\n[row=3] alpha,42", "actual_range": "B2:C3",
						"row_indices": []int{2, 3}, "col_indices": []string{"B", "C"}})},
				}
			}
			cli := &fakeLarkArtifactCLI{replies: replies}
			sp.s.larkArtifactRun = cli.run
			rec := call("POST", "/api/super/lark-artifact/read", map[string]any{
				"conv": fixture.Conv, "message_id": fixture.ID, "url": raw})
			var got larkArtifactReadResult
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Content == "" || got.ShareID != ref.share.ID {
				t.Fatalf("real adapter fixture read = %d %s", rec.Code, rec.Body)
			}
			if ref.kind == "sheet" && (got.Location.SheetID != "tab-redacted" || got.Location.RequestedRange != "B2:C4" || got.Location.ActualRange != "B2:C3") {
				t.Fatalf("sheet location = %+v", got.Location)
			}
			if ref.kind != "sheet" && got.Location.BlockID == "" {
				t.Fatalf("document location = %+v", got.Location)
			}
		})
	}
}

func TestLarkArtifactReadAPIDisableUninstallAndMidReadRevocation(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	const raw = "https://team.feishu.cn/docx/doc1"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om1", raw, nil)
	body := map[string]any{"conv": "larkx:chat1", "message_id": "om1", "url": raw}
	started, release := make(chan struct{}), make(chan struct{})
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{
		"document": map[string]any{"document_id": "doc1", "content": "private in-flight body"}})}}}
	cli.onCall = func(int) {
		close(started)
		<-release
	}
	sp.s.larkArtifactRun = cli.run
	type response struct {
		code int
		body string
	}
	done := make(chan response, 1)
	go func() {
		rec := call("POST", "/api/super/lark-artifact/read", body)
		done <- response{rec.Code, rec.Body.String()}
	}()
	<-started
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: false}
	h.mu.Unlock()
	close(release)
	got := <-done
	if got.code != 404 || strings.Contains(got.body, "private in-flight") || strings.Contains(got.body, "doc1") {
		t.Fatalf("mid-read disable = %d %s", got.code, got.body)
	}
	if rec := call("POST", "/api/super/lark-artifact/read", body); rec.Code != 404 || len(cli.allCalls()) != 1 ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("disabled read = %d %s; calls=%d", rec.Code, rec.Body, len(cli.allCalls()))
	}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	delete(h.cat, larkxID)
	h.mu.Unlock()
	if rec := call("POST", "/api/super/lark-artifact/read", body); rec.Code != 404 || len(cli.allCalls()) != 1 {
		t.Fatalf("uninstalled read = %d %s; calls=%d", rec.Code, rec.Body, len(cli.allCalls()))
	}
}

func TestLarkArtifactReadAPIRejectsMixedSourcesAndMachineTokens(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	calls := 0
	sp.s.larkArtifactRun = func(_ context.Context, _ []string) ([]byte, error) { calls++; return nil, nil }
	for _, body := range []map[string]any{
		{}, {"task": "tasks/a.md", "artifact": "a", "share": "s", "url": "https://team.feishu.cn/docx/doc1"},
		{"task": "tasks/a.md"}, {"conv": "larkx:c", "message_id": "m"},
	} {
		if rec := call("POST", "/api/super/lark-artifact/read", body); rec.Code != 400 || calls != 0 {
			t.Fatalf("mixed source = %d %s; calls=%d", rec.Code, rec.Body, calls)
		}
	}
	sp.s.auths = newAuth(sp.db, sp.s.token)
	code, _ := sp.s.auths.newCode("machine")
	_, token, err := sp.s.auths.redeem(code, "machine", "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/super/lark-artifact/read", strings.NewReader(`{"conv":"larkx:c","message_id":"m","url":"https://team.feishu.cn/docx/doc1"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux := http.NewServeMux()
	sp.s.superRoutes(mux)
	mux.ServeHTTP(rec, req)
	if rec.Code != 403 || calls != 0 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("machine read = %d %s; calls=%d", rec.Code, rec.Body, calls)
	}
}

func TestLarkArtifactReadAPIEmbeddedChildCannotBecomeIndependentSource(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	const raw = "https://team.feishu.cn/docx/doc-parent#embed-one"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om-parent", raw, nil)
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{"document_id": "doc-parent",
			"content": `<sheet id="embed-one" token="embedded-child" sheet-id="tab1" cell="H4"></sheet>`}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded-child", "sheets": []map[string]any{{"sheet_id": "tab1"}}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded-child", "sheet_id": "tab1",
			"annotated_csv": "[row=4] child cell", "actual_range": "H4"})},
	}}
	sp.s.larkArtifactRun = cli.run
	rec := call("POST", "/api/super/lark-artifact/read", map[string]any{"conv": "larkx:chat1", "message_id": "om-parent", "url": raw})
	var got larkArtifactReadResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.EmbeddedSheets) != 1 {
		t.Fatalf("parent embedded read = %d %s", rec.Code, rec.Body)
	}
	child := got.EmbeddedSheets[0]
	before := len(cli.allCalls())
	for _, body := range []map[string]any{
		{"conv": "larkx:chat1", "message_id": "om-parent", "url": child.URL},
		{"task": "tasks/other.md", "artifact": child.ArtifactID, "share": child.ShareID},
	} {
		rec = call("POST", "/api/super/lark-artifact/read", body)
		if rec.Code != 404 || len(cli.allCalls()) != before || strings.Contains(rec.Body.String(), "child cell") {
			t.Fatalf("embedded child source forgery = %d %s; calls=%d", rec.Code, rec.Body, len(cli.allCalls()))
		}
	}
}

func TestLarkArtifactReadAPIEmbeddedMidReadRevocationDropsParentAndChild(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	const raw = "https://team.feishu.cn/docx/doc-parent"
	putLarkArtifactMessage(t, sp, "larkx:chat1", "om-parent", raw, nil)
	started, release := make(chan struct{}), make(chan struct{})
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{"document_id": "doc-parent",
			"content": `<p>private parent body</p><sheet id="embed" token="embedded-child" sheet-id="tab1"></sheet>`}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded-child", "title": "private label",
			"sheets": []map[string]any{{"sheet_id": "tab1"}}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "embedded-child", "sheet_id": "tab1",
			"annotated_csv": "[row=1] private child cell", "actual_range": "A1"})},
	}}
	cli.onCall = func(i int) {
		if i == 2 {
			close(started)
			<-release
		}
	}
	sp.s.larkArtifactRun = cli.run
	type response struct {
		code int
		body string
	}
	done := make(chan response, 1)
	go func() {
		rec := call("POST", "/api/super/lark-artifact/read", map[string]any{"conv": "larkx:chat1", "message_id": "om-parent", "url": raw})
		done <- response{rec.Code, rec.Body.String()}
	}()
	<-started
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: false}
	h.mu.Unlock()
	close(release)
	got := <-done
	if got.code != 404 || strings.Contains(got.body, "private parent") || strings.Contains(got.body, "private child") || strings.Contains(got.body, "private label") {
		t.Fatalf("embedded mid-read revoke = %d %s", got.code, got.body)
	}
}

func TestLarkArtifactReadAPIResolvesOnlyTaskTranscriptShares(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude"))
	const raw = "https://team.feishu.cn/docx/doc-task#block-task"
	ref := mustLarkRef(t, raw)
	makeTask := func(taskPath, worker, session, link string) {
		t.Helper()
		dir := filepath.Join(root, worker)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]any{"type": "assistant", "timestamp": time.Now(),
			"message": map[string]string{"content": "[shared](" + link + ")"}})
		if err != nil {
			t.Fatal(err)
		}
		transcript := filepath.Join(root, "claude/projects", worker, session+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcript, append(row, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(sp.memDir(), taskPath)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sp.memDir(), taskPath), []byte("# task"), 0o600); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		sp.st.Workers[worker] = &Worker{Name: worker, Cwd: dir, Kind: "claude", Session: session, FirstSession: session, CreatedAt: now}
		sp.st.TaskFollowups[taskPath] = &TaskFollowup{Path: taskPath, Worker: worker, WorkerCreated: now,
			DeliveryCursor: &deliveryCursor{Session: session, FromStart: true}}
	}
	makeTask("tasks/one.md", "worker1", "session1", raw)
	makeTask("tasks/two.md", "worker2", "session2", "https://team.feishu.cn/docx/doc-other")
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{{raw: fakeLarkEnvelope(t, "user", map[string]any{
		"document": map[string]any{"document_id": "doc-task", "content": `<p>task body</p>`}})}}}
	sp.s.larkArtifactRun = cli.run
	body := map[string]any{"task": "tasks/one.md", "artifact": ref.id, "share": ref.share.ID}
	rec := call("POST", "/api/super/lark-artifact/read", body)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "task body") {
		t.Fatalf("task read = %d %s", rec.Code, rec.Body)
	}
	body["task"] = "tasks/two.md"
	rec = call("POST", "/api/super/lark-artifact/read", body)
	if rec.Code != 404 || len(cli.allCalls()) != 1 || strings.Contains(rec.Body.String(), "task body") {
		t.Fatalf("cross-task read = %d %s; calls=%d", rec.Code, rec.Body, len(cli.allCalls()))
	}
	body["task"] = "tasks/one.md"
	body["share"] = "shr-forged"
	if rec = call("POST", "/api/super/lark-artifact/read", body); rec.Code != 404 || len(cli.allCalls()) != 1 {
		t.Fatalf("forged share = %d %s", rec.Code, rec.Body)
	}
}

func TestLarkArtifactTaskSourceDistinguishesMissingTaskFromSnapshotFailure(t *testing.T) {
	sp, _, _ := newLarkArtifactReadAPI(t)
	taskPath := filepath.Join(sp.memDir(), "tasks", "source-db-error.md")
	if err := os.MkdirAll(filepath.Dir(taskPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(taskPath, []byte("# source"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.s.resolveTaskLarkArtifact(t.Context(), "tasks/missing.md", "artifact", "share"); larkErrorStatus(err) != 404 {
		t.Fatalf("missing task status = %d, want 404 (%v)", larkErrorStatus(err), err)
	}
	if _, err := sp.s.resolveTaskLarkArtifact(t.Context(), "tasks/source-db-error.md", "artifact", "share"); larkErrorStatus(err) != 404 {
		t.Fatalf("task without worker status = %d, want 404 (%v)", larkErrorStatus(err), err)
	}
	if err := sp.db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := sp.s.resolveTaskLarkArtifact(t.Context(), "tasks/source-db-error.md", "artifact", "share")
	if status := larkErrorStatus(err); status != http.StatusServiceUnavailable {
		t.Fatalf("snapshot DB failure status = %d, want 503 (%v)", status, err)
	}
}

func TestLarkArtifactGateEmitsExplicitEmptyCollection(t *testing.T) {
	h := &extHost{cat: map[string]*ExtManifest{}, sets: map[string]ExtSetting{}}
	s := &Server{}
	s.setExt(h)
	result := taskDelivery{Artifacts: []deliveryArtifact{{Path: "/tmp/ordinary.txt"}}, ExternalArtifacts: []deliveryArtifact{{Name: "private label"}}}
	s.gateLarkArtifacts(&result)
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"external_artifacts":[]`) || strings.Contains(string(raw), "private label") ||
		!strings.Contains(string(raw), `"path":"/tmp/ordinary.txt"`) {
		t.Fatalf("disabled delivery = %s", raw)
	}
	if len(result.ExternalArtifacts) != 0 {
		t.Fatalf("external collection = %+v", result.ExternalArtifacts)
	}
}

// A database that cannot answer is not proof the link is foreign: the
// check says it could not verify, and a missing entry is still a 404.
func TestVerifyLarkArtifactEntryTellsMissingFromUnreadable(t *testing.T) {
	sp, _, _ := newLarkArtifactReadAPI(t)
	ref, ok := parseLarkArtifact("https://team.feishu.cn/docx/doc1")
	if !ok {
		t.Fatal("parse")
	}
	check := func(want int) {
		t.Helper()
		var re *larkArtifactReadError
		if err := sp.s.verifyLarkArtifactEntry("e-old", ref); !errors.As(err, &re) || re.status != want {
			t.Fatalf("verify = %v; want %d", err, want)
		}
	}
	check(http.StatusNotFound)
	sp.db.Close()
	check(http.StatusServiceUnavailable)
}
