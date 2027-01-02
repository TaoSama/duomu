package duomu

import (
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

const kbGroupOmitted = "\n[已省略嵌入内容]\n"

var larkLineTags = []string{"title", "p", "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9", "li", "tr", "pre",
	"blockquote", "callout", "checkbox", "figure", "hr", "table", "ul", "ol"}

// Every attribute participates in the policy. Resource identifiers stay local
// and are checked separately from prose, since their random shape is expected.
func (text *kbGroupText) blockAttribute(key, value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	if (key == "src" || key == "id" || key == "token" || strings.HasSuffix(key, "-id") || strings.HasSuffix(key, "-token")) && larkObjectToken.MatchString(value) {
		text.IDs = append(text.IDs, kbGroupDocKeyPrefix+value)
	} else {
		text.Names = append(text.Names, value)
	}
}

func (text *kbGroupText) groupBlockText(doc larkArtifactReadResult, host string) (string, error) {
	var out strings.Builder
	type frame struct {
		required, omit bool
		start          int
	}
	var stack []frame
	var omitted, readable int
	line := func() {
		if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
			out.WriteByte('\n')
		}
	}
	d := xml.NewDecoder(strings.NewReader(doc.Content))
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return strings.TrimSpace(out.String()), nil
		}
		if err != nil {
			return "", err
		}
		switch node := tok.(type) {
		case xml.StartElement:
			name := node.Name.Local
			attrs := make(map[string]string, len(node.Attr))
			for _, a := range node.Attr {
				key := a.Name.Local
				if _, seen := attrs[key]; seen {
					return "", errors.New("ambiguous document attribute")
				}
				attrs[key] = a.Value
				text.blockAttribute(key, a.Value)
			}
			f := frame{start: readable}
			switch name {
			case "html5-block":
				if err := text.checkHTMLBlock(doc.HTMLBlocks[attrs["data-ref"]]); err != nil {
					return "", err
				}
				fallthrough
			case "img", "whiteboard", "source", "file", "bitable", "base_ref", "base-ref":
				f.omit = true
				if omitted == 0 {
					out.WriteString(kbGroupOmitted)
				}
				omitted++
			case "synced-source", "synced_source", "synced-reference", "synced_reference", "readonly-block":
				f.required = true
			case "sheet", "cite":
				if omitted > 0 && (name == "sheet" || attrs["file-type"] == "sheets") {
					return "", errors.New("sheet inside omitted content")
				}
				if name == "cite" {
					break
				}
				if attrs["token"] == "" {
					return "", errors.New("missing embedded sheet token")
				}
			case "a", "button", "bookmark", "chat_card", "br", "span", "b", "strong", "i", "em", "u", "s", "del", "code",
				"grid", "column", "colgroup", "col", "tbody", "thead", "tfoot", "td", "th", "sub-page", "sub-page-list", "task", "time",
				"title", "p", "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9", "li", "tr", "pre",
				"blockquote", "callout", "checkbox", "figure", "hr", "table", "ul", "ol":
			default:
				return "", errors.New("unknown document block")
			}
			stack = append(stack, f)
			if omitted != 0 {
				continue
			}
			switch name {
			case "br":
				out.WriteByte('\n')
			case "cite":
				out.WriteString(orStr(attrs["user-name"], attrs["title"]))
				if token := orStr(attrs["doc-id"], attrs["token"]); token != "" && attrs["type"] != "user" {
					out.WriteString(" https://" + host + "/" + attrs["file-type"] + "/" + token + " ")
				}
			case "bookmark", "chat_card":
				out.WriteString(attrs["name"])
			default:
				if slices.Contains(larkLineTags, name) {
					line()
				}
			}
			if name == "a" || name == "button" || name == "bookmark" {
				if link := orStr(attrs["href"], orStr(attrs["src"], attrs["url"])); link != "" {
					out.WriteString(" " + link + " ")
				}
			}
		case xml.CharData:
			if omitted == 0 {
				out.Write(node)
				if strings.TrimSpace(string(node)) != "" {
					readable++
				}
			} else if value := strings.TrimSpace(string(node)); value != "" {
				text.Names = append(text.Names, value)
			}
		case xml.EndElement:
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if f.omit {
				omitted--
			}
			if f.required && readable == f.start {
				return "", errors.New("missing referenced text")
			}
			if omitted != 0 {
				continue
			}
			name := node.Name.Local
			if name == "td" || name == "th" {
				out.WriteString(" | ")
			} else if slices.Contains(larkLineTags, name) {
				line()
			}
		}
	}
}

// HTML is evidence for the check only. Check both individual text nodes
// and their concatenation so inline markup cannot split a listed phrase.
func (text *kbGroupText) checkHTMLBlock(raw string) error {
	z := html.NewTokenizer(strings.NewReader(raw))
	var body strings.Builder
	for {
		kind := z.Next()
		switch kind {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return err
			}
			value := strings.TrimSpace(body.String())
			if value == "" {
				return errors.New("missing HTML block text")
			}
			text.Names = append(text.Names, value)
			return nil
		case html.StartTagToken, html.SelfClosingTagToken:
			if kind == html.SelfClosingTagToken {
				z.NextIsNotRawText()
			}
			for _, a := range z.Token().Attr {
				text.blockAttribute(a.Key, a.Val)
			}
		case html.TextToken:
			value := string(z.Text())
			body.WriteString(value)
			if v := strings.TrimSpace(value); v != "" {
				text.Names = append(text.Names, v)
			}
		}
	}
}
