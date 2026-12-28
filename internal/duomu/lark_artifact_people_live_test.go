package duomu

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestLarkLookupLive runs the reader's lookups through this computer's real
// lark-cli (user identity). Set COLLIE_TEST_LARK_LIVE to a JSON file of
// {"users":[…],"chats":[…],"doc":"…","sheet_url":"…","sheet_id":"…"}; the
// answers are written next to it as <file>.out.json.
func TestLarkLookupLive(t *testing.T) {
	path := os.Getenv("COLLIE_TEST_LARK_LIVE")
	if path == "" {
		t.Skip("set COLLIE_TEST_LARK_LIVE to run against Feishu")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Users    []string `json:"users"`
		Chats    []string `json:"chats"`
		Doc      string   `json:"doc"`
		SheetURL string   `json:"sheet_url"`
		SheetID  string   `json:"sheet_id"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	s := &Server{token: "live"}
	ctx := t.Context()
	out := map[string]any{}
	for _, locale := range []string{"en_us", "zh_cn"} {
		people := map[string]larkPerson{}
		for from := 0; from < len(in.Users); from += maxLarkLookupUsers {
			named, _ := s.larkPeople(ctx, in.Users[from:min(from+maxLarkLookupUsers, len(in.Users))], locale, locale == "en_us")
			for id, p := range named {
				people[id] = p
			}
		}
		out["users_"+locale] = people
	}
	out["chats"], _ = s.larkChats(ctx, in.Chats)
	out["doc"] = s.larkDocMeta(ctx, in.Doc)
	if in.SheetURL != "" {
		style := s.readLarkSheetStyle(ctx, in.SheetURL, in.SheetID, "A1:U203", 21, nil)
		out["sheet_filter"] = style.Filter
		out["sheet_notes"] = strings.Count(strings.ReplaceAll(string(style.Cells), " ", ""), `"nt":1`)
	}
	data, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".out.json", data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", data)
}
