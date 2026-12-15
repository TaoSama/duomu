package collie

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestLarkAPIReadsAllowOnlyTheReadersLookups(t *testing.T) {
	id := []string{"--as", "user", "--format", "json"}
	ok := [][]string{
		{"api", "GET", "/open-apis/search/v1/user", "--params", `{"query":"a.b@example.com","page_size":"1"}`},
		{"api", "GET", "/open-apis/im/v1/chats/oc_abc123"},
		{"api", "GET", "/open-apis/im/v1/chats/oc_abc123/members/is_in_chat"},
		{"api", "POST", "/open-apis/drive/v1/metas/batch_query", "--data", `{"request_docs":[{"doc_token":"Doc1","doc_type":"docx"}],"with_url":false}`},
		{"contact", "+search-user", "--user-ids", "ou_1,ou_2", "--lang", "en_us", "--page-size", "30"},
		{"sheets", "+filter-list", "--url", "https://x.feishu.cn/sheets/s", "--sheet-id", "t"},
	}
	for _, args := range ok {
		if !larkReadAllowed(append(slices.Clone(args), id...)) {
			t.Errorf("refused %v", args)
		}
	}
	bad := [][]string{
		{"api", "GET", "/open-apis/search/v1/user", "--params", `{"query":"吴","page_size":"1"}`},
		{"api", "GET", "/open-apis/search/v1/user", "--params", `{"query":"a@b.c","page_size":"50"}`},
		{"api", "GET", "/open-apis/search/v1/user", "--params", `{"query":"a@b.c","page_size":"1","x":"1"}`},
		{"api", "GET", "/open-apis/search/v1/user"},
		{"api", "POST", "/open-apis/im/v1/chats/oc_abc123"},
		{"api", "GET", "/open-apis/im/v1/chats/oc_abc/../../x"},
		{"api", "GET", "/open-apis/im/v1/chats/oc_abc123", "--data", `{}`},
		{"api", "POST", "/open-apis/drive/v1/metas/batch_query", "--data", `{"request_docs":[{"doc_token":"D","doc_type":"docx"}],"with_url":true}`},
		{"api", "POST", "/open-apis/drive/v1/metas/batch_query", "--data", `{"request_docs":[{"doc_token":"D","doc_type":"docx"},{"doc_token":"E","doc_type":"docx"}],"with_url":false}`},
		{"api", "DELETE", "/open-apis/im/v1/chats/oc_abc123"},
		{"api", "GET", "/open-apis/contact/v3/users/ou_1"},
		{"contact", "+search-user", "--user-ids", "ou_1", "--page-size", "20"},
		{"contact", "+search-user", "--user-ids", "ou_1", "--lang", "fr_fr", "--page-size", "30"},
		{"contact", "+search-user", "--user-ids", "ou_1,oc_2", "--lang", "en_us", "--page-size", "30"},
		{"contact", "+search-user", "--user-ids", strings.Repeat("ou_1,", 30) + "ou_1", "--lang", "en_us", "--page-size", "30"},
		{"api", "POST", "/open-apis/drive/v1/metas/batch_query", "--data", `{"request_docs":[{"doc_token":"D","doc_type":"wiki"}],"with_url":false}`},
	}
	for _, args := range bad {
		if larkReadAllowed(append(slices.Clone(args), id...)) {
			t.Errorf("allowed %v", args)
		}
	}
	if larkReadAllowed([]string{"api", "GET", "/open-apis/im/v1/chats/oc_abc123", "--as", "bot", "--format", "json"}) {
		t.Error("allowed the bot identity")
	}
}

// fakeLarkLookups answers the reader's lookups like lark-cli and counts calls.
func fakeLarkLookups(t *testing.T) (larkCommandRunner, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	return func(_ context.Context, args []string) ([]byte, error) {
		if !larkReadAllowed(args) {
			t.Errorf("hub issued a read a node refuses: %v", args)
		}
		key := strings.Join(args[:3], " ")
		mu.Lock()
		calls = append(calls, key)
		mu.Unlock()
		var data any
		switch {
		case args[1] == "+search-user":
			var users []map[string]string
			ids := strings.Split(larkFlag(args, "--user-ids"), ",")
			// Like Feishu, one page holds at most --page-size people.
			if size, _ := strconv.Atoi(larkFlag(args, "--page-size")); len(ids) > size {
				ids = ids[:size]
			}
			for _, id := range ids {
				name := map[string]string{"ou_1": "Member One", "ou_2": "Member Two", "ou_9": "Owner Nine"}[id]
				if strings.HasPrefix(id, "ou_m") {
					name = "Mentioned " + id
				}
				if larkFlag(args, "--lang") == "zh_cn" {
					name = "成员" + id
				}
				users = append(users, map[string]string{"open_id": id, "localized_name": name, "email": id + "@example.com"})
			}
			data = map[string]any{"users": users}
		case strings.HasSuffix(args[2], "/search/v1/user"):
			var p map[string]string
			if err := json.Unmarshal([]byte(larkFlag(args, "--params")), &p); err != nil {
				t.Fatal(err)
			}
			id, _, _ := strings.Cut(p["query"], "@")
			data = map[string]any{"users": []any{map[string]any{"open_id": id, "avatar": map[string]string{"avatar_72": "https://s1-imfile.feishucdn.com/" + id + ".png"}}}}
		case strings.HasSuffix(args[2], "/is_in_chat"):
			data = map[string]bool{"is_in_chat": strings.Contains(args[2], "oc_in")}
		case strings.Contains(args[2], "/im/v1/chats/"):
			data = map[string]string{"name": "Group " + args[2][len(args[2])-2:], "avatar": "https://s1-imfile.feishucdn.com/g.png", "user_count": "12"}
		case strings.HasSuffix(args[2], "/metas/batch_query"):
			data = map[string]any{"metas": []any{map[string]string{"owner_id": "ou_9", "latest_modify_user": "ou_1", "latest_modify_time": "1797257501"}}}
		default:
			t.Fatalf("unexpected read %v", args)
		}
		return []byte(fakeLarkEnvelope(t, "user", data)), nil
	}, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(calls) }
}

func TestLarkLookupAnswersOnlyForWhatARecentDocumentNamed(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	run, calls := fakeLarkLookups(t)
	sp.s.larkArtifactRun = run
	lookup := func(body map[string]any) (int, larkLookupResult) {
		rec := call("POST", "/api/super/lark-artifact/lookup", body)
		var out larkLookupResult
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, out
	}

	// Nothing read yet: nothing looked up.
	if code, out := lookup(map[string]any{"users": []string{"ou_1"}, "chats": []string{"oc_in1"}, "doc": "Doc1", "lang": "en"}); code != http.StatusOK ||
		len(out.Users)+len(out.Chats) != 0 || out.Doc != nil || len(calls()) != 0 {
		t.Fatalf("ungranted lookup = %d %+v, calls %v", code, out, calls())
	}

	sp.s.larkMedia.grant(`<cite type="user" user-id="ou_1" user-name="甲"></cite><cite type="user" user-id="ou_2"></cite>` +
		`<chat_card chat-id="oc_in1" name="g"></chat_card><chat_card chat-id="oc_out" name="h"></chat_card>`)
	sp.s.larkMedia.grantKeys("doc:Doc1")
	code, out := lookup(map[string]any{"users": []string{"ou_1", "ou_2", "ou_3"}, "chats": []string{"oc_in1", "oc_out"}, "doc": "Doc1", "lang": "en"})
	if code != http.StatusOK || out.Users["ou_1"].Name != "Member One" || out.Users["ou_9"].Name != "Owner Nine" || out.Users["ou_3"].Name != "" {
		t.Fatalf("lookup = %d %+v", code, out)
	}
	// Names come first, without a search per person.
	if out.Users["ou_1"].Avatar != "" || slices.ContainsFunc(calls(), func(c string) bool { return strings.HasSuffix(c, "/search/v1/user") }) {
		t.Fatalf("names-only lookup searched pictures: %v", calls())
	}
	code, pics := lookup(map[string]any{"users": []string{"ou_1", "ou_2"}, "lang": "en", "pictures": true})
	if code != http.StatusOK || pics.Users["ou_2"].Avatar == "" || pics.Users["ou_2"].Name != "Member Two" {
		t.Fatalf("picture lookup = %d %+v", code, pics)
	}
	pic, err := url.Parse(pics.Users["ou_1"].Avatar)
	if err != nil || pic.Path != "/api/super/lark-artifact/avatar" || pic.Query().Get("u") != "https://s1-imfile.feishucdn.com/ou_1.png" ||
		pic.Query().Get("sig") != sp.s.larkAvatarSig(pic.Query().Get("u")) {
		t.Fatalf("avatar path = %q", pics.Users["ou_1"].Avatar)
	}
	if c := out.Chats["oc_in1"]; !c.Joined || c.Members != 12 || c.Avatar == "" || out.Chats["oc_out"].Joined {
		t.Fatalf("chats = %+v", out.Chats)
	}
	if out.Doc == nil || out.Doc.Owner != "ou_9" || out.Doc.Modifier != "ou_1" || out.Doc.ModifiedAt != 1797257501 {
		t.Fatalf("doc = %+v", out.Doc)
	}

	// A day's cache: the same lookup runs no new reads, even for someone the
	// search did not find, nor for their picture; another language does.
	before := len(calls())
	if code, _ := lookup(map[string]any{"users": []string{"ou_3"}, "lang": "en", "pictures": true}); code != http.StatusOK || len(calls()) != before {
		t.Fatalf("missing person looked up again: %v", calls()[before:])
	}
	if _, again := lookup(map[string]any{"users": []string{"ou_1", "ou_2", "ou_3"}, "chats": []string{"oc_in1"}, "doc": "Doc1", "lang": "en"}); again.Users["ou_1"].Name != "Member One" || len(calls()) != before {
		t.Fatalf("cached lookup ran %v", calls()[before:])
	}
	if _, zh := lookup(map[string]any{"users": []string{"ou_1"}, "lang": "zh"}); zh.Users["ou_1"].Name != "成员ou_1" {
		t.Fatalf("zh lookup = %+v", zh.Users)
	}

	// Over the batch size is refused before any read.
	many := make([]string, maxLarkLookupUsers+1)
	for i := range many {
		many[i] = "ou_1"
	}
	if code, _ := lookup(map[string]any{"users": many}); code != http.StatusBadRequest {
		t.Fatalf("oversized lookup = %d", code)
	}
}

func TestLarkAvatarServesOnlySignedAddresses(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	raw := "https://s1-imfile.feishucdn.com/x.png"
	if rec := call("GET", "/api/super/lark-artifact/avatar?u="+url.QueryEscape(raw)+"&sig=forged", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("forged signature = %d", rec.Code)
	}
	// A signed address outside the extension's hosts is still refused.
	evil := "https://evil.example.com/x.png"
	if rec := call("GET", sp.s.larkAvatarPath(evil), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host = %d", rec.Code)
	}
}

func TestLarkSheetFilterPicksTheOpenSheetsRange(t *testing.T) {
	data := json.RawMessage(`{"sheets":[{"sheet_id":"a","filters":[{"details":{"range":"A1:C9"}}]},{"sheet_id":"b","filters":[{"details":{"range":"B1:U70"}}]},{"sheet_id":"c","filters":[{"details":{"range":"x;y"}}]}]}`)
	for sheet, want := range map[string]string{"b": "B1:U70", "a": "A1:C9", "c": "", "z": ""} {
		if got := larkSheetFilter(data, sheet); got != want {
			t.Errorf("filter of %s = %q, want %q", sheet, got, want)
		}
	}
	if !strings.Contains(larkCellsJQ, `nt: (if .note then 1 else null end)`) || !strings.Contains(larkCellsInclude, "comment") {
		t.Error("cell reads no longer carry notes")
	}
}

// What Feishu could not answer comes back as retry and is not remembered:
// a membership answer that does not parse is not "not joined" for a day.
func TestLarkLookupMarksWhatToRetryAndCachesOnlyAnswers(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	run, _ := fakeLarkLookups(t)
	var mu sync.Mutex
	failing := true
	sp.s.larkArtifactRun = func(ctx context.Context, args []string) ([]byte, error) {
		mu.Lock()
		fail := failing
		mu.Unlock()
		switch {
		case fail && args[1] == "+search-user":
			return nil, errLarkReadTimeout
		case fail && strings.HasSuffix(args[2], "/is_in_chat"):
			return []byte(fakeLarkEnvelope(t, "user", map[string]string{"is_in_chat": "yes"})), nil
		case fail && strings.HasSuffix(args[2], "/metas/batch_query"):
			return nil, errLarkReadTimeout
		}
		return run(ctx, args)
	}
	sp.s.larkMedia.grant(`<cite type="user" user-id="ou_1"></cite><chat_card chat-id="oc_in1" name="g"></chat_card>`)
	sp.s.larkMedia.grantKeys("doc:Doc1")
	lookup := func() larkLookupResult {
		t.Helper()
		rec := call("POST", "/api/super/lark-artifact/lookup", map[string]any{"users": []string{"ou_1"}, "chats": []string{"oc_in1"}, "doc": "Doc1", "lang": "en"})
		var out larkLookupResult
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("lookup = %d %s", rec.Code, rec.Body)
		}
		return out
	}

	out := lookup()
	if !slices.Equal(out.Retry.Users, []string{"ou_1"}) || !slices.Equal(out.Retry.Chats, []string{"oc_in1"}) || !out.Retry.Doc ||
		len(out.Users)+len(out.Chats) != 0 {
		t.Fatalf("failed lookup = %+v; want everything marked for retry", out)
	}
	mu.Lock()
	failing = false
	mu.Unlock()
	out = lookup()
	if out.Users["ou_1"].Name != "Member One" || !out.Chats["oc_in1"].Joined || out.Doc == nil ||
		len(out.Retry.Users)+len(out.Retry.Chats) != 0 || out.Retry.Doc {
		t.Fatalf("retried lookup = %+v; want the answers", out)
	}
}
