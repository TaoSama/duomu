package duomu

import (
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
)

var (
	larkLineTags = []string{"title", "p", "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9", "li", "tr", "pre",
		"blockquote", "callout", "checkbox", "figure", "hr", "table", "ul", "ol"}
	larkLinkTags = []string{"a", "button", "bookmark", "readonly-block"}
)

// larkPlainText is the text of a document, one line per block, without the
// block ids. A mentioned person is only a name, a link keeps its address, and a
// mentioned document gets one on host.
func larkPlainText(content, host string) (string, error) {
	var out strings.Builder
	line := func() {
		if s := out.String(); s != "" && !strings.HasSuffix(s, "\n") {
			out.WriteByte('\n')
		}
	}
	var links []string
	d := xml.NewDecoder(strings.NewReader(content))
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			return strings.TrimSpace(out.String()), nil
		}
		if err != nil {
			return "", err
		}
		switch node := token.(type) {
		case xml.StartElement:
			name, attrs := node.Name.Local, map[string]string{}
			for _, a := range node.Attr {
				attrs[a.Name.Local] = a.Value
			}
			switch {
			case name == "br":
				out.WriteByte('\n')
			case name == "cite":
				out.WriteString(orStr(attrs["user-name"], attrs["title"]))
				if token := orStr(attrs["doc-id"], attrs["token"]); token != "" && attrs["type"] != "user" {
					out.WriteString(" https://" + host + "/" + attrs["file-type"] + "/" + token + " ")
				}
			case name == "bookmark" || name == "chat_card":
				out.WriteString(attrs["name"])
			case slices.Contains(larkLineTags, name):
				line()
			}
			if slices.Contains(larkLinkTags, name) {
				links = append(links, orStr(attrs["href"], attrs["src"]))
			}
		case xml.EndElement:
			name := node.Name.Local
			if slices.Contains(larkLinkTags, name) && len(links) > 0 {
				link := links[len(links)-1]
				links = links[:len(links)-1]
				if link != "" && !strings.HasSuffix(out.String(), link) {
					out.WriteString(" " + link + " ")
				}
			}
			switch {
			case name == "td" || name == "th":
				out.WriteString(" | ")
			case slices.Contains(larkLineTags, name):
				line()
			}
		case xml.CharData:
			out.Write(node)
		}
	}
}
