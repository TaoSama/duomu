package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestKBGroupAttributePolicy(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.list(`,{"text":"listed-name"},{"text":"avoid","mention":true}`)
	for _, attr := range []string{"src", "token", "data", "id", "other"} {
		for _, value := range []string{"listed-name", "please-avoid-this", "ghp_" + strings.Repeat("a", 18), "AKIA" + strings.Repeat("B", 16), "sk-" + strings.Repeat("c", 16), "xoxb-" + strings.Repeat("d", 16)} {
			*r.body = docXML("正文", fmt.Sprintf(`<img %s="%s"/>`, attr, value))
			if out, _ := r.readDoc(kbGroupTestWiki); len(out.Results) != 0 {
				t.Errorf("missed %s (%s)", attr, value[:4])
			}
		}
	}
	if len(*r.asked) != 0 {
		t.Error("blocked metadata reached model")
	}
}

func TestKBGroupHTMLCheckOnly(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	const other = "https://example.feishu.cn/docx/OtherTokenExample01"
	r.list(`,{"text":"内部专用"},{"text":"禁止提及","mention":true},{"text":"` + other + `"}`)
	run := r.sp.s.larkArtifactRun
	var html string
	r.sp.s.larkArtifactRun = func(ctx context.Context, args []string) ([]byte, error) {
		if args[0] != "docs" {
			return run(ctx, args)
		}
		var data larkDocumentPayload
		data.Document.DocumentID = "DocxTokenExample01"
		data.Document.Content = *r.body
		data.Document.References.HTML = map[string]larkHTMLBlockResource{"ref1": {Data: html}}
		return json.Marshal(map[string]any{"ok": true, "identity": "user", "data": data})
	}
	const block = `<html5-block data-ref="ref1">嵌入回退文字</html5-block>`
	*r.body = docXML("正文", block)
	for _, raw := range []string{`<p>文字</p><script/><b>禁止提及</b>`, `<p>文字</p><style/><b>保密</b>`, `<p>文字</p><script>禁止提及</script>`, `<p>文字</p><style>禁止提及</style>`, `<object data="` + other + `">说明</object>`, `<p data-label="内部专用">说明</p>`, `<script/><object data="内部专用">说明</object>`, `<p>禁止<b>提及</b></p>`} {
		html = raw
		if out, _ := r.readDoc(kbGroupTestWiki); len(out.Results) != 0 {
			t.Errorf("missed %s", raw)
		}
	}
	html = "<iframe>嵌入一</iframe><object>嵌入二</object><p>嵌入三</p>"
	if out, body := r.readDoc(kbGroupTestWiki); len(out.Results) != 1 || !strings.Contains(body, "已省略") || strings.Contains(body, "嵌入一") || strings.Contains(body, "嵌入二") || strings.Contains(body, "嵌入三") || strings.Contains(body, "回退文字") {
		t.Errorf("unexpected reply %s", body)
	}
	*r.body = "<title>" + block + "</title><p>可读正文</p>"
	if out, body := r.readDoc(kbGroupTestWiki); len(out.Results) != 1 || strings.Contains(body, "回退文字") {
		t.Errorf("omitted text escaped via title: %s", body)
	}
	*r.body = docXML("正文", "<readonly-block>"+block+"</readonly-block>")
	if out, _ := r.readDoc(kbGroupTestWiki); len(out.Results) != 0 {
		t.Error("HTML counted as readable text")
	}
}

func TestKBGroupAllowedPageOffset(t *testing.T) {
	r := newKBGroupReadRig(t, func(item kbGroupCheckItem) (string, bool) {
		if strings.Contains(item.Text, "略去") {
			return "judgment", true
		}
		return "", true
	})
	for _, gap := range []int{1, 3} {
		var lines []string
		for i := range kbGroupPageParts + gap + 1 {
			label := "正文"
			if i >= kbGroupPageParts && i < kbGroupPageParts+gap {
				label = "略去"
			}
			lines = append(lines, fmt.Sprintf("%s%02d", label, i)+strings.Repeat("字", kbGroupPartRunes-40))
		}
		*r.body = docXML(lines...)
		out, _ := r.readDoc(kbGroupTestDocx)
		if out.Next != kbGroupPageParts || len(out.Results) != 1 || strings.Contains(out.Results[0].Text, "略去") {
			t.Errorf("gap %d: next %d", gap, out.Next)
		}
		page, body := r.read(url.Values{"doc": {kbGroupTestDocx}, "from": {"16"}})
		if len(page.Results) != 1 || page.Next != 0 || !strings.Contains(body, fmt.Sprintf("正文%02d", kbGroupPageParts+gap)) {
			t.Error("wrong continuation")
		}
		_, raw := r.lastLog()
		if !strings.Contains(raw, fmt.Sprintf("第 %d 段起", kbGroupPageParts+gap+1)) {
			t.Error("lost original position")
		}
	}
	if _, ok := newKBGroupReadRequest(url.Values{"doc": {kbGroupTestDocx}, "from": {"1"}}); ok {
		t.Error("accepted a non-page cursor")
	}
}
