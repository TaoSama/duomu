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

// Metadata belongs to the policy and model, never to the returned text of an
// unread attachment. Keep all links, even when a block has several of them.
func (text *kbGroupText) blockAttribute(key, value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	switch key {
	case "src", "token", "doc-id", "file-token", "document-token", "wiki-token", "app-token":
		// Opaque resource IDs are checked against document identities locally.
		// They are neither prose nor a reason to send a media handle to a model.
		if larkObjectToken.MatchString(value) {
			text.IDs = append(text.IDs, kbGroupDocKeyPrefix+value)
			return
		}
		fallthrough
	case "caption", "alt", "name", "title", "user-name", "file-name", "filename", "href", "url":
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
			case "img", "whiteboard", "source", "file", "bitable", "base_ref", "base-ref":
				f.omit = true
				if omitted == 0 {
					out.WriteString(kbGroupOmitted)
				}
				omitted++
			case "synced-source", "synced_source", "synced-reference", "synced_reference", "readonly-block":
				f.required = true
			case "html5-block":
				body, err := text.groupHTMLText(doc.HTMLBlocks[attrs["data-ref"]])
				if err != nil {
					return "", err
				}
				if omitted == 0 {
					line()
					out.WriteString(body)
					readable++
					line()
				} else {
					text.Names = append(text.Names, body)
				}
			case "sheet":
				if attrs["token"] == "" {
					return "", errors.New("missing embedded sheet token")
				}
			case "a", "button", "bookmark", "chat_card", "cite", "br", "span", "b", "strong", "i", "em", "u", "s", "del", "code",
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

// HTML sidecars can contain ordinary HTML void elements and named entities.
// Never interpret their markup as document XML or return executable content.
func (text *kbGroupText) groupHTMLText(raw string) (string, error) {
	z := html.NewTokenizer(strings.NewReader(raw))
	var out strings.Builder
	var skip string
	readable := false
	for {
		switch z.Next() {
		case html.ErrorToken:
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return "", err
			}
			if !readable {
				return "", errors.New("missing HTML block text")
			}
			return strings.TrimSpace(out.String()), nil
		case html.StartTagToken, html.SelfClosingTagToken:
			tag := z.Token()
			for _, a := range tag.Attr {
				text.blockAttribute(a.Key, a.Val)
			}
			switch tag.Data {
			case "script", "style":
				skip = tag.Data
			case "img", "video", "audio", "iframe", "object", "embed":
				out.WriteString(kbGroupOmitted)
			case "br", "p", "div", "li", "tr":
				out.WriteByte('\n')
			}
		case html.EndTagToken:
			if token := z.Token(); token.Data == skip {
				skip = ""
			}
		case html.TextToken:
			if skip == "" {
				body := string(z.Text())
				readable = readable || strings.TrimSpace(body) != ""
				out.WriteString(body)
			}
		}
	}
}
