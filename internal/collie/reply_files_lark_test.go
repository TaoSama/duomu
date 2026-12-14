package collie

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestReplyLinkFileAcceptsFeishuLinks(t *testing.T) {
	const doc = "https://team.feishu.cn/docx/doc1?from=chat#block1"
	for _, tc := range []struct {
		raw  string
		want replyFile
	}{
		{doc, replyFile{URL: doc, Provider: larkProvider, Kind: "docx"}},
		{"  [周报](https://team.feishu.cn/sheets/sht1)  ", replyFile{Name: "周报", URL: "https://team.feishu.cn/sheets/sht1", Provider: larkProvider, Kind: "sheet"}},
		{"https://x.larkoffice.com/base/bas1", replyFile{URL: "https://x.larkoffice.com/base/bas1", Provider: larkProvider, Kind: "bitable"}},
		{"[知识库](https://x.feishu.cn/wiki/wik1)", replyFile{Name: "知识库", URL: "https://x.feishu.cn/wiki/wik1", Provider: larkProvider, Kind: "wiki"}},
	} {
		got, ok, err := replyLinkFile(tc.raw)
		if !ok || err != nil || got != tc.want {
			t.Fatalf("replyLinkFile(%q) = %+v %v %v", tc.raw, got, ok, err)
		}
	}
	for _, path := range []string{"/abs/report.md", "node-1:/work/a.html", "relative.md"} {
		if _, ok, err := replyLinkFile(path); ok || err != nil {
			t.Fatalf("path %q taken as a link: %v %v", path, ok, err)
		}
	}
	// Before link support, a URL split into machine "https" and path "//…".
	for _, bad := range []string{"https://example.com/docx/doc1", "http://team.feishu.cn/docx/doc1",
		"https://team.feishu.cn/docx/doc1/extra", "[t](/abs/report.md)", "[" + strings.Repeat("长", maxReplyLinkTitle+1) + "](" + doc + ")"} {
		if _, ok, err := replyLinkFile(bad); !ok || err == nil {
			t.Fatalf("bad link %q accepted: %v %v", bad, ok, err)
		}
		if err := checkReplyFileArg(bad); err == nil {
			t.Fatalf("CLI accepted bad link %q", bad)
		}
	}

	body, err := parseReply([]string{"--file", doc, "--file", "/abs/report.md", "见附件"}, nil, true)
	if err != nil || !slices.Equal(body["file_paths"].([]string), []string{doc, "/abs/report.md"}) {
		t.Fatalf("chat reply body = %+v, %v", body, err)
	}
	if _, err := parseReply([]string{"--to", "wechat", "--file", doc, "见附件"}, nil, true); err == nil || !strings.Contains(err.Error(), "飞书链接") {
		t.Fatalf("extension reply with a Feishu link: %v", err)
	}
}

func TestChatReplyFeishuAttachmentOpensInReader(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	const doc = "https://team.feishu.cn/docx/doc1?from=chat"
	const sheet = "https://team.feishu.cn/sheets/sht1"
	const inline = "https://team.feishu.cn/wiki/wik1"
	rec := call("POST", "/api/super/reply", map[string]any{"text": "见附件", "file_paths": []string{doc, "[周报](" + sheet + ")"}})
	if rec.Code != 200 {
		t.Fatalf("reply = %d %s", rec.Code, rec.Body)
	}
	if rec = call("POST", "/api/super/reply", map[string]any{"text": "正文里的 [知识库](" + inline + ")", "thread": "chat:other"}); rec.Code != 200 {
		t.Fatalf("reply = %d %s", rec.Code, rec.Body)
	}
	if rec = call("POST", "/api/super/reply", map[string]any{"text": "坏链接", "file_paths": []string{"https://example.com/docx/doc1"}}); rec.Code != 400 {
		t.Fatalf("non-Feishu link = %d %s", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	attached, linked := *sp.st.Entries[len(sp.st.Entries)-2], *sp.st.Entries[len(sp.st.Entries)-1]
	sp.mu.Unlock()
	want := []replyFile{
		{URL: doc, Provider: larkProvider, Kind: "docx"},
		{Name: "周报", URL: sheet, Provider: larkProvider, Kind: "sheet"},
	}
	if !slices.Equal(attached.Files, want) {
		t.Fatalf("attached files = %+v", attached.Files)
	}
	if paths := entryFilePaths(&attached); len(paths) != 0 {
		t.Fatalf("Feishu links leaked into file search: %v", paths)
	}

	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{"document_id": "doc1", "content": "<p>attached body</p>"}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"node": map[string]any{"node_token": "wik1", "obj_token": "doc2", "obj_type": "docx", "title": "知识库"}})},
		{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{"document_id": "doc2", "content": "<p>linked body</p>"}})},
	}}
	sp.s.larkArtifactRun = cli.run
	read := func(entry, url string) (int, larkArtifactReadResult, string) {
		t.Helper()
		rec := call("POST", "/api/super/lark-artifact/read", map[string]any{"entry": entry, "url": url})
		var got larkArtifactReadResult
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		return rec.Code, got, rec.Body.String()
	}
	if code, got, raw := read(attached.ID, doc); code != 200 || got.Content != "<p>attached body</p>" {
		t.Fatalf("attached read = %d %s", code, raw)
	}
	if code, got, raw := read(linked.ID, inline); code != 200 || got.Content != "<p>linked body</p>" {
		t.Fatalf("linked read = %d %s", code, raw)
	}
	calls := len(cli.allCalls())
	sp.mu.Lock()
	sp.st.Entries = append(sp.st.Entries, &Entry{ID: "user-link", Role: "user", Text: "看看 " + inline})
	sp.mu.Unlock()
	for _, forged := range [][2]string{{attached.ID, inline}, {linked.ID, doc}, {"missing", doc}, {"user-link", inline},
		// A token that only prefixes a linked or attached one is another document.
		{attached.ID, "https://team.feishu.cn/docx/doc"}, {linked.ID, "https://team.feishu.cn/wiki/wik"}} {
		if code, _, raw := read(forged[0], forged[1]); code != 404 || len(cli.allCalls()) != calls {
			t.Fatalf("forged %v = %d %s", forged, code, raw)
		}
	}
	for _, mixed := range []map[string]any{
		{"entry": attached.ID},
		{"entry": attached.ID, "url": doc, "conv": "larkx:c", "message_id": "m"},
		{"entry": attached.ID, "url": doc, "task": "tasks/a.md", "artifact": "a", "share": "s"},
	} {
		if rec := call("POST", "/api/super/lark-artifact/read", mixed); rec.Code != 400 && rec.Code != 422 {
			t.Fatalf("mixed source %v = %d %s", mixed, rec.Code, rec.Body)
		}
	}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID}
	h.mu.Unlock()
	if code, _, raw := read(attached.ID, doc); code != 404 || len(cli.allCalls()) != calls {
		t.Fatalf("disabled larkx read = %d %s", code, raw)
	}
}

func TestLarkTextLinksStopWhereTheWebLinkStops(t *testing.T) {
	const doc = "https://team.feishu.cn/docx/InlineDoc123"
	for _, text := range []string{
		"正文链接：" + doc + "，请确认。", "见 " + doc + "。", "（" + doc + "）", "See " + doc + ".",
		"(" + doc + ")", "[升级指南](" + doc + ")", doc + "、" + doc + "!?", "链接" + doc + "后面紧跟中文",
	} {
		links := larkTextLinks(text)
		if len(links) == 0 || links[0] != doc {
			t.Fatalf("larkTextLinks(%q) = %q", text, links)
		}
	}
	if got := larkTextLinks("https://team.feishu.cn/docx/a?from=chat&b=1."); len(got) != 1 || got[0] != "https://team.feishu.cn/docx/a?from=chat&b=1" {
		t.Fatalf("query link = %q", got)
	}
}

func TestLarkArtifactReadAcceptsPunctuatedAndSessionLinks(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	const doc = "https://team.feishu.cn/docx/InlineDoc123"
	if rec := call("POST", "/api/super/reply", map[string]any{"text": "正文链接：" + doc + "，请确认。"}); rec.Code != 200 {
		t.Fatalf("reply = %d %s", rec.Code, rec.Body)
	}
	sp.mu.Lock()
	entry := sp.st.Entries[len(sp.st.Entries)-1].ID
	sp.mu.Unlock()
	body := func(id string) fakeLarkArtifactReply {
		return fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"document": map[string]any{"document_id": "InlineDoc123", "content": "<p>" + id + "</p>"}})}
	}
	cli := &fakeLarkArtifactCLI{replies: []fakeLarkArtifactReply{body("entry"), body("session")}}
	sp.s.larkArtifactRun = cli.run
	for _, tc := range []struct {
		req  map[string]any
		want int
	}{
		{map[string]any{"entry": entry, "url": doc}, 200},
		{map[string]any{"session": "pane:w1:p2", "url": doc + "?from=chat"}, 200},
		{map[string]any{"session": "pane:w1:p2", "url": "https://example.com/docx/a"}, 422},
		{map[string]any{"session": strings.Repeat("s", maxLarkSessionID+1), "url": doc}, 400},
		{map[string]any{"session": "pane:\n", "url": doc}, 400},
		{map[string]any{"session": "pane:w1", "entry": entry, "url": doc}, 400},
	} {
		if rec := call("POST", "/api/super/lark-artifact/read", tc.req); rec.Code != tc.want {
			t.Fatalf("read %v = %d %s", tc.req, rec.Code, rec.Body)
		}
	}
	if calls := len(cli.allCalls()); calls != 2 {
		t.Fatalf("Feishu reads = %d, want 2", calls)
	}
}
