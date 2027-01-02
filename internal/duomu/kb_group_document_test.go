package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestKBGroupReadContentKinds(t *testing.T) {
	for _, tc := range []struct {
		kind        string
		whole, code bool
	}{
		{"docx", true, false}, {"sheet", true, false}, {codeEntryFile, true, true}, {codeEntryDir, false, true}, {kbGroupCodeHit, false, true}, {kbGroupRepository, false, false},
	} {
		text := kbGroupText{kind: tc.kind}
		q, err := text.checkedQuery()
		if err != nil || q.Whole != tc.whole || q.Code != tc.code {
			t.Fatalf("%s: %+v %v", tc.kind, q, err)
		}
		text.cut = true
		if _, err := text.checkedQuery(); err == nil {
			t.Errorf("accepted partial %s", tc.kind)
		}
	}
	for _, kind := range []string{"", "future-content"} {
		if _, err := (kbGroupText{kind: kind}).checkedQuery(); err == nil {
			t.Fatalf("accepted %q", kind)
		}
	}
}

func TestKBGroupReadLocalRefusalCoversWhole(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	*r.body = docXML("第一段可读", strings.Repeat("字", kbGroupPartRunes), "代号活动，请勿外传，密码是 abcd1234")
	if out, _ := r.readDoc(kbGroupTestWiki); len(out.Results) != 0 || len(*r.asked) != 0 {
		t.Fatal("gave part of an unchecked document or sent secrets to the model")
	}
}

func TestKBGroupReadEmbeddedSheets(t *testing.T) {
	const sheetURL = "https://example.feishu.cn/sheets/SheetTokenExample01"
	const sheet = `<sheet token="SheetTokenExample01" sheet-id="tab01"/>`
	const cite = `<cite file-type="sheets" token="SheetTokenExample01" sheet-id="tab01"/>`
	for _, tc := range []struct {
		name, tag, tab, wiki string
		allowed              bool
	}{
		{"hidden exact", sheet, "内部专用", "", false}, {"chart secret", cite, "保密明细", "", false},
		{"direct hidden", sheet, "保密明细", "", false}, {"direct chart", sheet, "内部专用", "", false},
		{"safe hidden", sheet, "不展示的页名", "", true},
		{"complete", sheet, "进度", "", true}, {"citation", cite, "进度", "", true},
		{"blocked", sheet, "进度", "", false}, {"hidden", cite, "进度", "", false}, {"failed", sheet, "进度", "", false},
		{"partial", strings.Replace(cite, "/>", ` range="A1:B2"/>`, 1), "进度", "", false},
		{"truncated", sheet, "进度", "", false}, {"tab", sheet, "内部专用", "", false}, {"secret", cite, "保密表", "", false},
		{"wiki", sheet, "进度", "内部专用", false}, {"wiki secret", sheet, "进度", "保密资料", false},
		{"child wiki", sheet, "进度", "", false}, {"unknown", sheet, "进度", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newKBGroupReadRig(t, kbGroupAllows)
			r.list(`,{"text":"内部专用"}`)
			if tc.name == "blocked" {
				r.list(`,{"text":"` + sheetURL + `"}`)
			}
			if tc.name == "hidden" {
				r.doc("hidden", "隐藏表格", sheetURL, "摘要", "dm")
				r.mark("")
			}
			*r.body = docXML("正文", tc.tag)
			h := r.sp.s.currentExt()
			h.mu.Lock()
			h.cat[larkxID] = fakeManifest(larkxID, "receive")
			cfg := h.sets[larkxID]
			cfg.Enabled = true
			h.sets[larkxID] = cfg
			h.mu.Unlock()
			run := r.sp.s.larkArtifactRun
			r.sp.s.larkArtifactRun = func(ctx context.Context, args []string) ([]byte, error) {
				var data any
				switch {
				case args[0] == "wiki" && strings.Contains(strings.Join(args, " "), "SheetTokenExample01"):
					title := "表格入口"
					if tc.name == "child wiki" {
						title = "内部专用"
					}
					data = map[string]any{"node_token": "OtherWikiExample01", "obj_token": "SheetTokenExample01", "obj_type": "sheet", "title": title}
				case args[0] == "wiki":
					data = map[string]any{"node_token": "WikiTokenExample01", "obj_token": "DocxTokenExample01", "obj_type": "docx", "title": tc.wiki}
				case args[1] == "+workbook-info":
					other := larkWorkbookSheet{SheetID: "tab02", Title: tc.tab, Hidden: strings.Contains(tc.name, "hidden")}
					if strings.Contains(tc.name, "chart") {
						other.ResourceType = "chart"
					}
					tabs := []larkWorkbookSheet{{SheetID: "tab01", Title: "本页"}, other}
					if tc.name == "safe hidden" {
						tabs[0], tabs[1] = tabs[1], tabs[0]
					}
					data = map[string]any{"spreadsheet_token": "SheetTokenExample01", "title": "工作簿", "sheets": tabs}
				case args[1] == "+csv-get":
					if tc.name == "failed" {
						return nil, errors.New("cannot read")
					}
					data = map[string]any{"sheet_id": "tab01", "annotated_csv": "表格内容", "truncated": tc.name == "truncated"}
				case args[0] == "docs":
					return run(ctx, args)
				default:
					return nil, errors.New("style unavailable")
				}
				return json.Marshal(map[string]any{"ok": true, "identity": "user", "data": data})
			}
			if tc.name == "unknown" {
				ref, _ := parseLarkArtifact(sheetURL)
				var text kbGroupText
				if err := r.sp.s.appendGroupArtifact(t.Context(), &text, &strings.Builder{}, ref, larkWikiNode{ObjectType: "sheet", ObjectToken: ref.token}, larkArtifactReadResult{Kind: "sheet", Format: "unknown", URL: sheetURL}); err == nil {
					t.Fatal("unknown format")
				}
				return
			}
			link := kbGroupTestWiki
			if strings.HasPrefix(tc.name, "direct") {
				link = sheetURL
			}
			out, body := r.readDoc(link)
			if tc.name == "safe hidden" && (strings.Contains(body, tc.tab) || !strings.Contains(body, "省略")) {
				t.Fatalf("unread tab: %s", body)
			}
			if (len(out.Results) > 0) != tc.allowed || strings.Contains(body, "表格内容") != tc.allowed {
				t.Fatalf("reply = %s", body)
			}
		})
	}
}
