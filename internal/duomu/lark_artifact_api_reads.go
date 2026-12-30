package duomu

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

// The few raw Open API reads the reader makes for what no lark-cli shortcut
// returns: a person's picture, a group's card and whether the user is in it,
// and who owns and last changed a document. Each is a fixed method and path
// with only the body the reader builds; a node runs nothing else.
type larkAPIRead struct {
	method string
	path   *regexp.Regexp
	flag   string // "--params" or "--data"; "" takes neither
	body   func(map[string]json.RawMessage) bool
}

var larkAPIReads = []larkAPIRead{
	{http.MethodGet, regexp.MustCompile(`^/open-apis/search/v1/user$`), "--params", func(b map[string]json.RawMessage) bool {
		var query, size string
		return len(b) == 2 && json.Unmarshal(b["query"], &query) == nil && larkEmail.MatchString(query) &&
			json.Unmarshal(b["page_size"], &size) == nil && size == "1"
	}},
	{http.MethodGet, regexp.MustCompile(`^/open-apis/im/v1/chats/` + larkChatIDPattern + `$`), "", nil},
	{http.MethodGet, regexp.MustCompile(`^/open-apis/im/v1/chats/` + larkChatIDPattern + `/members/is_in_chat$`), "", nil},
	{http.MethodGet, regexp.MustCompile(`^/open-apis/docx/v1/documents/[A-Za-z0-9_-]{1,128}/blocks/[A-Za-z0-9_-]{1,160}$`), "", nil},
	{http.MethodPost, regexp.MustCompile(`^/open-apis/drive/v1/metas/batch_query$`), "--data", func(b map[string]json.RawMessage) bool {
		var docs []map[string]string
		var withURL bool
		if len(b) != 2 || json.Unmarshal(b["request_docs"], &docs) != nil || len(docs) != 1 ||
			json.Unmarshal(b["with_url"], &withURL) != nil || withURL {
			return false
		}
		d := docs[0]
		switch d["doc_type"] {
		case "docx", "doc", "sheet", "bitable", "mindnote", "slides", "file":
			return len(d) == 2 && larkObjectToken.MatchString(d["doc_token"])
		default:
			return false
		}
	}},
}

var larkEmail = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}$`)

// larkAPIReadAllowed checks `api METHOD PATH [flag JSON] --as user --format json`.
func larkAPIReadAllowed(args []string) bool {
	if len(args) < 3 || len(args)%2 != 1 {
		return false
	}
	for _, read := range larkAPIReads {
		if args[1] != read.method || !read.path.MatchString(args[2]) {
			continue
		}
		seen := map[string]bool{}
		for i := 3; i < len(args); i += 2 {
			name, value := args[i], args[i+1]
			if seen[name] || value == "" || strings.HasPrefix(value, "-") {
				return false
			}
			seen[name] = true
			if want, ok := larkReadIdentity[name]; ok {
				if value != want {
					return false
				}
				continue
			}
			var body map[string]json.RawMessage
			if name != read.flag || read.flag == "" || json.Unmarshal([]byte(value), &body) != nil || !read.body(body) {
				return false
			}
		}
		return seen["--as"] && seen["--format"] && (read.flag == "" || seen[read.flag])
	}
	return false
}
