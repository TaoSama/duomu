package duomu

import (
	"net/url"
	"strings"
)

// Feishu's document feed type is distinct from its web comment object type.
var larkDocFeedTypes = map[int]string{
	1: "doc", 2: "sheet", 3: "bitable", 4: "mindnote", 5: "file",
	6: "slides", 7: "wiki", 8: "docx", 11: "slides",
}

func larkDocIconType(c InboxConv) string {
	source := ""
	kind := ""
	if c.Doc != nil {
		source = larkDocURL(c.Doc.URL)
		kind = larkDocFeedTypes[c.Doc.Type]
	} else {
		source = legacyLarkDocURL(c.Preview)
	}
	if source == "" {
		return kind
	}
	u, err := url.Parse(source)
	if err != nil {
		return kind
	}
	prefix, token, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	if token == "" {
		return kind
	}
	switch prefix {
	case "doc", "docs", "docx", "sheet", "sheets", "base", "bitable", "mindnote", "mindnotes", "file", "slides", "board", "pages":
		return prefix
	case "wiki":
		if kind == "" {
			return "wiki"
		}
	}
	return kind
}

func legacyLarkDocURL(preview string) string {
	// Older connectors embedded the source link on the first line.
	line, _, _ := strings.Cut(preview, "\n")
	if idx := strings.Index(line, "https://"); idx >= 0 {
		if raw, _, ok := strings.Cut(line[idx:], "）"); ok {
			return larkDocURL(raw)
		}
	}
	return ""
}
