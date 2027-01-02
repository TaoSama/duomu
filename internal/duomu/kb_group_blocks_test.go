package duomu

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestKBGroupBlockPolicy(t *testing.T) {
	const other = "https://example.feishu.cn/docx/OtherTokenExample01"
	const htmlBlock = `<html5-block data-ref="html5_1"/>`
	for _, tc := range []struct{ name, xml, html, want string }{
		{"opaque image ID", `<img src="ExampleOpaqueMediaIdentifier01234"/>`, "", "省略"},
		{"empty link in reference", `<synced-reference><a href="https://example.org"/></synced-reference>`, "", ""},
		{"unknown", "<future-block>正文</future-block>", "", ""},
		{"empty synced", "<synced-reference/>", "", ""},
		{"empty underscore", "<synced_reference>  </synced_reference>", "", ""},
		{"empty readonly", "<readonly-block><p/></readonly-block>", "", ""},
		{"synced text", "<synced-reference>同步内容</synced-reference>", "", "同步内容"},
		{"html missing", htmlBlock, "", ""},
		{"html empty", htmlBlock, "<style>body{}</style>", ""},
		{"html text", htmlBlock, "<div>附加&amp;说明</div>", "附加&说明"},
		{"html blocked", htmlBlock, "<div>禁止提及</div>", ""},
		{"html link", htmlBlock, `<a href="` + other + `">外部链接</a>`, ""},
		{"html caption", htmlBlock, `<p>可以读<img alt="内部专用"></p>`, ""},
		{"links", `<a href="https://example.org" src="ok" url="` + other + `">资料</a>`, "", ""},
		{"token", `<base-ref token="OtherTokenExample01"/>`, "", ""},
		{"truncated", "<p>开头</p>", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKBGroupReadRig(t, kbGroupAllows)
			r.list(`,{"text":"内部专用"},{"text":"` + other + `"},{"text":"禁止提及","mention":true}`)
			run := r.sp.s.larkArtifactRun
			r.sp.s.larkArtifactRun = func(ctx context.Context, args []string) ([]byte, error) {
				if args[0] != "docs" {
					return run(ctx, args)
				}
				return json.Marshal(map[string]any{"ok": true, "identity": "user", "data": map[string]any{"document": map[string]any{"document_id": "DocxTokenExample01", "content": docXML("公开正文", tc.xml), "truncated": tc.name == "truncated", "reference_map": map[string]any{"html5-block": map[string]any{"html5_1": map[string]string{"data": tc.html}}}}}})
			}
			out, body := r.readDoc(kbGroupTestWiki)
			if tc.want == "" {
				if len(out.Results) != 0 {
					t.Errorf("unexpected result %s", body)
				}
			} else if len(out.Results) != 1 || !strings.Contains(out.Results[0].Text, tc.want) {
				t.Errorf("missing %s in %s", tc.want, body)
			}
		})
	}
}

func TestKBGroupMediaGrant(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.list(`,{"text":"接口说明"}`)
	*r.body = docXML(`<img src="IMG1"/><whiteboard token="WB1"/>`)
	if out, _ := r.readDoc(kbGroupTestWiki); len(out.Results) != 0 {
		t.Fatal("blocked document returned")
	}
	g := &r.sp.s.larkMedia
	if g.allowed("image", "IMG1") || g.allowed("whiteboard", "WB1") || g.allowed("doc", "DocxTokenExample01") {
		t.Fatal("group read granted access")
	}
}

func TestKBGroupBlockTypes(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.list(`,{"text":"内部专用"}`)
	for _, name := range strings.Fields("img bitable base_ref base-ref whiteboard source file") {
		t.Run(name, func(t *testing.T) {
			for _, attr := range []string{"caption", "alt", "title", "name"} {
				*r.body = docXML("正文", "<"+name+" "+attr+`="内部专用"/>`)
				if out, _ := r.readDoc(kbGroupTestWiki); len(out.Results) != 0 {
					t.Errorf("%s ignored", attr)
				}
			}
			*r.body = docXML("正文", "<"+name+` token="PrivateMediaID" caption="不公开的附件名"/>`)
			if out, body := r.readDoc(kbGroupTestWiki); len(out.Results) != 1 || !strings.Contains(body, "省略") || strings.Contains(body, "PrivateMediaID") || strings.Contains(body, "不公开的附件名") {
				t.Errorf("unexpected %s", body)
			}
		})
	}
	// Keep the complete block vocabulary together, including the failure case.
	for _, tc := range []struct {
		tags, content, want string
		reject              bool
	}{
		{"title p h1 h2 h3 h4 h5 h6 h7 h8 h9 li tr pre blockquote callout checkbox figure hr table ul ol a button bookmark readonly-block br cite chat_card td th span b strong i em u s del code grid column colgroup col tbody thead tfoot sub-page sub-page-list task time synced-source synced_source synced-reference synced_reference", "文字", "文字", false},
		{"img bitable base_ref base-ref whiteboard source file", "附件", "省略", false},
		{"html5-block", "", "侧车正文", false},
		{"sheet", "", "", false},
		{"future-block", "文字", "", true},
	} {
		for _, name := range strings.Fields(tc.tags) {
			t.Run("extract-"+name, func(t *testing.T) {
				doc := larkArtifactReadResult{Content: "<" + name + ` token="Sample01" data-ref="html5_1">` + tc.content + "</" + name + ">", HTMLBlocks: map[string]string{"html5_1": "<p>侧车正文</p>"}}
				var text kbGroupText
				body, err := text.groupBlockText(doc, "example.feishu.cn")
				if (err != nil) != tc.reject || !strings.Contains(body, tc.want) || strings.Contains(body, "附件") {
					t.Fatalf("body %q err %v", body, err)
				}
			})
		}
	}
}
