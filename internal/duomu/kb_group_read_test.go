package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	kbGroupTestWiki = "https://example.feishu.cn/wiki/WikiTokenExample01"
	kbGroupTestDocx = "https://example.feishu.cn/docx/DocxTokenExample01"
)

// kbGroupReadRig also has a document at both links above, and code.
type kbGroupReadRig struct {
	kbGroupRig
	body  *string // the document
	node  *string // what the wiki tells about it
	reads *[]string
	asked *[]kbModelRequest
	code  map[string]string // by the command's flags
}

func newKBGroupReadRig(t *testing.T, model func(kbGroupCheckItem) (string, bool)) kbGroupReadRig {
	t.Helper()
	t.Setenv(codeCLIEnv, "example-reader")
	t.Setenv(codeWebEnv, "https://code.example.test")
	body, node, asked, reads := "", `{"ok":true,"identity":"user","data":{"node_token":"WikiTokenExample01","obj_token":"DocxTokenExample01","obj_type":"docx"}}`, []kbModelRequest{}, []string{}
	r := kbGroupReadRig{newKBGroupCheckRig(t), &body, &node, &reads, &asked, map[string]string{}}
	r.sp.kb.executor = kbGroupModel(&asked, model)
	var mu sync.Mutex
	r.sp.s.larkArtifactRun = func(_ context.Context, args []string) ([]byte, error) {
		mu.Lock()
		reads = append(reads, strings.Join(args, " "))
		mu.Unlock()
		if args[0] == "wiki" {
			return []byte(node), nil
		}
		return json.Marshal(map[string]any{"ok": true, "identity": "user", "data": map[string]any{
			"document": map[string]any{"document_id": "DocxTokenExample01", "content": body}}})
	}
	r.sp.s.codeReadRun = func(_ context.Context, args []string) ([]byte, error) {
		line := strings.Join(args, " ")
		reads = append(reads, line)
		for name, data := range r.code {
			if slices.Contains(args, name) {
				return []byte(`{"status":"success","data":` + data + `}`), nil
			}
		}
		return []byte(`{"status":"error","error":{"code":"NotFound.Path"}}`), errors.New("exit status 1")
	}
	return r
}

func kbGroupAllows(kbGroupCheckItem) (string, bool) { return "", true }

func (r kbGroupReadRig) read(q url.Values) (out kbGroupResponse, body string) {
	r.Helper()
	code, body := r.get(kbGroupReadPath+"?"+q.Encode(), r.token)
	if code != http.StatusOK {
		r.Fatalf("read = %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		r.Fatal(err)
	}
	return out, body
}

func (r kbGroupReadRig) readDoc(link string) (kbGroupResponse, string) {
	r.Helper()
	return r.read(url.Values{"doc": {link}})
}

func docXML(paragraphs ...string) string {
	return "<title>接口说明</title><p>" + strings.Join(paragraphs, "</p><p>") + "</p>"
}

func TestKBGroupReadsADocument(t *testing.T) {
	r := newKBGroupReadRig(t, func(item kbGroupCheckItem) (string, bool) {
		if strings.Contains(item.Text, "能力一般") {
			return "judgment", true
		}
		return "", true
	})
	filler := strings.Repeat("普通内容。", kbGroupPartRunes/5)
	*r.body = docXML("接口超时改为三秒", filler, "某位同事能力一般", filler, "最后一段结论")
	out, body := r.readDoc(kbGroupTestWiki)
	if len(out.Results) != 1 || out.Next != 0 || out.Results[0].Title != "接口说明" {
		t.Fatalf("got %+v", out)
	}
	for _, want := range []string{"接口超时改为三秒", "最后一段结论"} {
		if !strings.Contains(body, want) {
			t.Errorf("%q is missing", want)
		}
	}
	if strings.Contains(body, "能力一般") {
		t.Error("gave a withheld judgment")
	}
	summary, raw := r.lastLog()
	if !strings.Contains(summary, "读文档") || !strings.Contains(raw, kbGroupTestWiki) || !strings.Contains(raw, "对人的评价") || strings.Contains(raw, "能力一般") {
		t.Errorf("log = %q\n%s", summary, raw)
	}
	asked := len(*r.asked)
	if r.readDoc(kbGroupTestDocx); len(*r.asked) == asked {
		t.Error("another link is another text for the model")
	}
	asked = len(*r.asked)
	if r.readDoc(kbGroupTestDocx); len(*r.asked) != asked {
		t.Error("asked the model again about the same text")
	}
}

// What the search withholds can't be read in full either, by any of its links;
// and a document it gives is judged once more by its whole text.
func TestKBGroupReadFollowsTheSearch(t *testing.T) {
	refuse := func(reason, word string) func(kbGroupCheckItem) (string, bool) {
		return func(item kbGroupCheckItem) (string, bool) {
			if strings.Contains(item.Text, word) {
				return reason, true
			}
			return "", true
		}
	}
	filler := strings.Repeat("普通内容。", 400)
	file := func(link, chat string) func(kbGroupReadRig) {
		return func(r kbGroupReadRig) { r.doc("doc", "接口说明", link, "超时的说明", chat) }
	}
	marked := func(reason string) func(kbGroupReadRig) {
		return func(r kbGroupReadRig) { file(kbGroupTestDocx, "open")(r); r.mark(reason) }
	}
	for _, tc := range []struct {
		name   string
		body   string
		model  func(kbGroupCheckItem) (string, bool)
		change func(kbGroupReadRig)
		given  bool
	}{
		{name: "not in the knowledge base", given: true},
		{name: "the entry may be given", change: marked(""), given: true},
		{name: "the entry was refused by the model", change: marked("judgment")},
		{name: "the entry waits for a mark", change: file(kbGroupTestDocx, "open")},
		{name: "from a private chat", change: func(r kbGroupReadRig) { file(kbGroupTestWiki, "dm")(r); r.mark("") }},
		{name: "in the owner's bin", change: func(r kbGroupReadRig) {
			marked("")(r)
			r.exec(`UPDATE kb_objects SET status='trashed' WHERE object_id='doc'`)
		}},
		{name: "hidden by the owner", change: func(r kbGroupReadRig) {
			marked("")(r)
			r.exec(`UPDATE kb_objects SET sensitive=1 WHERE object_id='doc'`)
		}},
		{name: "its token is on the list", change: func(r kbGroupReadRig) { r.list(`,{"text":"https://other.feishu.cn/docx/DocxTokenExample01"}`) }},
		{name: "its title is on the list", change: func(r kbGroupReadRig) { r.list(`,{"text":"接口说明","mention":true}`) }},
		{name: "a listed word far down", body: docXML("开头", strings.Repeat(filler, 20), "配合X计划")},
		{name: "the entry is fine, the text is about something listed", change: marked(""), body: docXML("开头", filler, "代号活动"), model: refuse("blocked", "代号活动")},
		{name: "marked as confidential", change: marked(""), body: docXML("开头", filler, "请勿外传"), model: refuse("confidential", "请勿外传")},
		{name: "the model says nothing", model: func(kbGroupCheckItem) (string, bool) { return "", false }},
		{name: "Feishu refuses", change: func(r kbGroupReadRig) {
			*r.node = `{"ok":false,"identity":"user","error":{"type":"api","code":131006,"message":"permission denied"}}`
		}},
		{name: "another document than asked for", change: func(r kbGroupReadRig) {
			*r.node = `{"ok":true,"identity":"user","data":{"node_token":"other","obj_token":"DocxTokenExample09"}}`
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := tc.model
			if model == nil {
				model = kbGroupAllows
			}
			r := newKBGroupReadRig(t, model)
			*r.body = orStr(tc.body, docXML("开头", "普通内容"))
			if tc.change != nil {
				tc.change(r)
			}
			for _, link := range []string{kbGroupTestWiki, kbGroupTestDocx + "?from=x#part"} {
				_, body := r.readDoc(link)
				if got := strings.Contains(body, "开头"); got != tc.given || !tc.given && !strings.Contains(body, kbGroupNothing) {
					t.Errorf("%s: %s", link, body)
				}
			}
		})
	}
}

// A document outside any wiki has one token.
func TestKBGroupReadsADocumentWithoutAPage(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	*r.body, *r.node = docXML("开头"), `{"ok":false,"identity":"user","error":{"type":"api","code":131014,"message":"document is not in wiki"}}`
	if _, body := r.readDoc(kbGroupTestDocx); !strings.Contains(body, "开头") {
		t.Errorf("got %s", body)
	}
}

// Links to a withheld document are withheld wherever they stand.
func TestKBGroupReadHidesLinksToWithheldDocuments(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.doc("hidden", "别的文档", "https://example.feishu.cn/docx/HiddenTokenExample1", "说明", "dm")
	r.mark("")
	filler := strings.Repeat("普通内容。", 400)
	*r.body = docXML("开头", filler, `见 <cite type="doc" doc-id="HiddenTokenExample1" file-type="docx" title="别的文档"></cite>`, filler)
	if _, body := r.readDoc(kbGroupTestDocx); strings.Contains(body, "开头") || strings.Contains(body, "别的文档") || strings.Contains(body, "HiddenToken") {
		t.Errorf("got %s", body)
	}
}

func TestKBGroupReadGoesOn(t *testing.T) {
	r := newKBGroupReadRig(t, func(item kbGroupCheckItem) (string, bool) {
		if strings.Contains(item.Text, "代号活动") {
			return "blocked", true
		}
		return "", true
	})
	long := func(first string) string {
		lines := []string{first}
		for i := range 40 {
			lines = append(lines, fmt.Sprintf("第%d行", i)+strings.Repeat("字", kbGroupPartRunes-20))
		}
		return docXML(lines...)
	}
	*r.body = long("开头")
	var all strings.Builder
	pages := 0
	for next := 0; pages == 0 || next > 0; pages++ {
		out, _ := r.read(url.Values{"doc": {kbGroupTestDocx}, "from": {fmt.Sprint(next)}})
		if len(out.Results) != 1 || out.Next != 0 && out.Next <= next {
			t.Fatalf("page from %d: %d results, next %d", next, len(out.Results), out.Next)
		}
		next = out.Next
		all.WriteString(out.Results[0].Text)
	}
	if text := all.String(); pages != 3 || strings.Count(text, "第39行") != 1 || strings.Count(text, "字") != 40*(kbGroupPartRunes-20) {
		t.Errorf("%d pages, %d characters", pages, strings.Count(all.String(), "字"))
	}
	*r.body = strings.Replace(long("开头"), "第39行", "代号活动", 1)
	if out, _ := r.readDoc(kbGroupTestDocx); len(out.Results) != 0 || out.Next != 0 {
		t.Fatal("a refusal on the last page must withhold the first")
	}
	// Going straight to a later page doesn't get around what the first one is about.
	*r.body = long("代号活动")
	if out, body := r.read(url.Values{"doc": {kbGroupTestDocx}, "from": {"16"}}); len(out.Results) != 0 || out.Next != 0 {
		t.Errorf("got %s", body[:min(len(body), 200)])
	}
}

// Nothing is opened as the owner before the asker is known to be allowed.
func TestKBGroupReadOnlyForTheAllowed(t *testing.T) {
	for name, change := range map[string]func(kbGroupReadRig){
		"another department": func(r kbGroupReadRig) {
			r.ask(larkRequest{Actor: larkMember, OtherTrigger: true, Sender: "u2"})
		},
		"switched off": func(r kbGroupReadRig) {
			r.exec(`UPDATE kv SET v=json_set(v,'$.enabled',json('false')) WHERE k=?`, kbGroupSettingsKey)
		},
		"nothing to answer":  func(r kbGroupReadRig) { r.worker.ConvTrigger = "" },
		"no departments":     func(r kbGroupReadRig) { r.exec(`DELETE FROM kv WHERE k=?`, askerDepartmentsKey) },
		"not by the command": func(r kbGroupReadRig) { r.ask(larkRequest{Actor: larkMember, Sender: kbGroupTestInsider}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newKBGroupReadRig(t, kbGroupAllows)
			*r.body = docXML("开头")
			change(r)
			for _, q := range []url.Values{{"doc": {kbGroupTestDocx}}, {"repo": {"group/app"}}, {"find": {"timeout"}}, {"repos": {"app"}}} {
				if _, body := r.read(q); !strings.Contains(body, kbGroupNothing) {
					t.Errorf("%v: %s", q, body)
				}
			}
			if len(*r.reads) != 0 {
				t.Errorf("read %q", *r.reads)
			}
			if r.worker.SharedWith != "" {
				t.Error("nothing was shared")
			}
		})
	}
}

func TestKBGroupReadIsVoidWhenTheListChanges(t *testing.T) {
	r := newKBGroupReadRig(t, nil)
	r.sp.kb.executor = kbGroupModel(r.asked, func(kbGroupCheckItem) (string, bool) {
		r.list(`,{"text":"新词语","mention":true}`)
		return "", true
	})
	*r.body = docXML("开头")
	if _, body := r.readDoc(kbGroupTestDocx); strings.Contains(body, "开头") {
		t.Errorf("got %s", body)
	}
}

func TestKBGroupReadsCode(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.code["--path=main.go"] = `{"file":{"Type":"normal_file","Encoding":"base64","Content":"cGFja2FnZSBtYWluCkBPdmVycmlkZQo="}}` // "package main\n@Override\n"
	r.code["--path=key.go"] = `{"file":{"Type":"normal_file","Content":"password = \"abcd1234\"\n"}}`
	r.code["--path=big.go"] = `{"file":{"Type":"normal_file","TooLarge":true}}`
	r.code["--path=src"] = `{"file":{"Type":"directory","DirEntries":[{"Type":"directory","Name":"api"},{"Type":"normal_file","Name":".env"},{"Type":"normal_file","Name":"x计划.md"},{"Type":"normal_file","Name":"a.go"}]}}`
	for _, tc := range []struct {
		repo, path string
		want       string // "" for nothing
		reads      int
	}{
		{"group/app", "main.go", "@Override", 1},
		{"https://code.example.test/group/app", "/main.go", "package main", 1},
		{"group/app", "src", "api/\na.go", 1},
		{"group/app", "key.go", "", 1},
		{"group/app", "big.go", "", 1},
		{"group/app", "gone.go", "", 1},
		{"group/app", "conf/.env.local", "", 0},
		{"group/app", "deploy/server.pem", "", 0},
		{"me/dotfiles", "main.go", "", 0},
		{"group/x计划", "main.go", "", 0},
		{"--help", "main.go", "", 0},
	} {
		*r.reads = nil
		out, body := r.read(url.Values{"repo": {tc.repo}, "path": {tc.path}})
		if len(*r.reads) != tc.reads {
			t.Errorf("%s %s: read %q", tc.repo, tc.path, *r.reads)
		}
		if tc.want == "" {
			if !strings.Contains(body, kbGroupNothing) {
				t.Errorf("%s %s: %s", tc.repo, tc.path, body)
			}
		} else if len(out.Results) != 1 || !strings.Contains(out.Results[0].Text, tc.want) || strings.Contains(body, "计划") || strings.Contains(body, ".env") {
			t.Errorf("%s %s: %s", tc.repo, tc.path, body)
		}
	}

	r.code["--limit=16"] = `{"matches":[
		{"RepoName":"group/app","FilePath":"a.go","Lines":[{"Line":"timeout := 3"}]},
		{"RepoName":"group/app","FilePath":"secrets/a.go","Lines":[{"Line":"timeout := 4"}]},
		{"RepoName":"group/closed","FilePath":"a.go","NotPermitted":true},
		{"RepoName":"group/xplan","FilePath":"a.go","Lines":[{"Line":"// X 计划 timeout"}]}],"hidden_repos":[{"RepoName":"group/unreadable"}]}`

	out, body := r.read(url.Values{"find": {"timeout"}})
	if len(out.Results) != 1 || out.Results[0].Text != "timeout := 3\n" {
		t.Errorf("find: %s", body)
	}
	r.code["--page-size=16"] = `{"Repositories":[{"Path":"group/app","Description":"示例"},{"Path":"me/memory","Description":""}]}`

	if out, body := r.read(url.Values{"repos": {"app"}}); len(out.Results) != 1 || out.Results[0].Title != "group/app" {
		t.Errorf("repos: %s", body)
	}
}

func TestCodeReadRunsOnlyReads(t *testing.T) {
	for _, q := range []codeReadRequest{
		{"repo delete", map[string]string{"--repo": "group/app"}},
		{"repo file", map[string]string{"--repo": "group/app", "--path": "../a"}},
		{"repo file", map[string]string{"--repo": "group/app", "--path": "https://example.com/a"}},
		{"repo file", map[string]string{"--output": "/tmp/a"}},
		{"search code", map[string]string{"--query": "a\nb"}},
	} {
		if args, ok := q.args(); ok {
			t.Errorf("%+v runs %q", q, args)
		}
	}
}

func TestKBGroupPartsLookAcrossTheCut(t *testing.T) {
	policy, err := newKBGroupPolicy([]kbGroupBlock{{Text: "X 计划", Mention: true}})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("字", kbGroupPartRunes-1) + "X计划" + "\n"
	parts := kbGroupTextParts("标题", "", line+"普通")
	if len(parts) != 3 { // a line that is too long is cut anywhere
		t.Fatalf("%d parts", len(parts))
	}
	if got := policy.withholdParts(kbGroupPartsQuery{Parts: parts, Whole: true}); got[0] != kbGroupListed || got[1] != kbGroupListed {
		t.Errorf("reasons = %q", got)
	}
	accounts := kbGroupTextParts("标题", "", "123456789012345 甲\n223456789012345 乙\n323456789012345 丙\n")
	if got := policy.withholdParts(kbGroupPartsQuery{Parts: accounts}); got[0] != kbGroupAccountList {
		t.Errorf("reasons = %q", got)
	}
}

func TestWriteKBShared(t *testing.T) {
	for _, tc := range []struct {
		out  kbGroupResponse
		want string
	}{
		{kbGroupResponse{}, kbGroupNothing},
		{kbGroupResponse{Results: []kbGroupResult{{Title: "标题", Text: "正文", Day: "2026-01-02"}}, Next: 16}, "duomu kb shared-doc x -from 16"},
		{kbGroupResponse{Next: 8}, "duomu kb shared-doc x -from 8"},
		{kbGroupResponse{Results: []kbGroupResult{{Text: "正文"}}, Cut: true}, "too long"},
	} {
		var b strings.Builder
		writeKBShared(&b, tc.out, "shared-doc x")
		if !strings.Contains(b.String(), tc.want) || !strings.Contains(b.String(), "shared-code") {
			t.Errorf("%+v:\n%s", tc.out, b.String())
		}
	}
}

func TestKBGroupReadExpiredAndMixedVotes(t *testing.T) {
	votes := 0
	r := newKBGroupReadRig(t, func(item kbGroupCheckItem) (string, bool) {
		if !strings.Contains(item.Text, "末段") {
			return "", true
		}
		votes++
		switch {
		case votes <= kbGroupCheckVotes:
			return "", true
		case votes == kbGroupCheckVotes+1:
			return "confidential", true
		default:
			return "judgment", true
		}
	})
	*r.body = docXML("开头", strings.Repeat("字", kbGroupPartRunes), "末段")
	if out, _ := r.readDoc(kbGroupTestDocx); len(out.Results) == 0 {
		t.Fatal("first read failed")
	}
	r.exec("UPDATE kb_group_read_marks SET marked_at=1")
	if out, _ := r.readDoc(kbGroupTestDocx); len(out.Results) != 0 || votes != 2*kbGroupCheckVotes {
		t.Fatalf("expired or conflicting verdict, votes=%d", votes)
	}
}

func TestKBGroupReadExactNames(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	r.list(`,{"text":"接口说明"},{"text":"example"}`)
	*r.body = docXML("开头")
	if out, _ := r.readDoc(kbGroupTestDocx); len(out.Results) != 0 {
		t.Fatal("listed title")
	}
	*r.reads = nil
	r.read(url.Values{"repo": {"group/example"}, "path": {"main.go"}})
	if len(*r.reads) != 0 {
		t.Fatal("opened a listed repository")
	}
}

func TestKBGroupConcurrentReadsShareOneVerdict(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	policy, err := newKBGroupPolicy([]kbGroupBlock{{Text: "X 计划", Mention: true}})
	if err != nil {
		t.Fatal(err)
	}
	part := kbGroupResult{Title: "例子", Text: "普通内容"}
	in := kbGroupPartsQuery{Parts: []kbGroupResult{part, part}}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			reasons := make([]string, len(in.Parts))
			done, err := r.sp.kb.kbGroupReadReasons(t.Context(), policy, in, reasons)
			if err != nil || done != 2 || reasons[0] != "" || reasons[1] != "" {
				t.Errorf("done=%d reasons=%q err=%v", done, reasons, err)
			}
		})
	}
	wg.Wait()
	if len(*r.asked) != kbGroupCheckVotes {
		t.Fatalf("calls = %d", len(*r.asked))
	}
	for _, req := range *r.asked {
		var items []kbGroupCheckItem
		if err := json.Unmarshal([]byte(req.User), &items); err != nil || len(items) != 1 {
			t.Fatalf("items=%d err=%v", len(items), err)
		}
	}
}
