package duomu

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestKBGroupNextNeedsAnotherAllowedPart(t *testing.T) {
	r := newKBGroupReadRig(t, func(item kbGroupCheckItem) (string, bool) {
		if strings.Contains(item.Text, "可读") {
			return "", true
		}
		return "judgment", true
	})
	for _, tc := range []struct {
		name        string
		allowed     int
		wantResults int
		wantNext    int
	}{
		{"nothing", -1, 0, 0},
		{"only the first", 0, 1, 0},
		{"only the last", kbGroupPageParts + 1, 0, kbGroupPageParts + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []string
			for i := range kbGroupPageParts + 2 {
				label := "普通"
				if i == tc.allowed {
					label = "可读"
				}
				lines = append(lines, fmt.Sprintf("%s第%d行", label, i)+strings.Repeat("字", kbGroupPartRunes-40))
			}
			*r.body = docXML(lines...)
			out, raw := r.readDoc(kbGroupTestDocx)
			if len(out.Results) != tc.wantResults || out.Next != tc.wantNext {
				t.Fatalf("results=%d next=%d, want %d and %d", len(out.Results), out.Next, tc.wantResults, tc.wantNext)
			}
			if tc.allowed < 0 && (strings.Contains(raw, `"next"`) || !strings.Contains(raw, kbGroupNothing)) {
				t.Errorf("revealed a withheld document: %s", raw)
			}
			if tc.wantNext != 0 {
				page, _ := r.read(url.Values{"doc": {kbGroupTestDocx}, "from": {fmt.Sprint(out.Next)}})
				if len(page.Results) != 1 || !strings.Contains(page.Results[0].Text, "可读") || page.Next != 0 {
					t.Errorf("last page: %d results, next=%d", len(page.Results), page.Next)
				}
			}
		})
	}
}

func TestKBGroupLongParagraphKeepsBoundaries(t *testing.T) {
	for _, boundary := range []string{"。", "！", "?", " ", "\t"} {
		first := strings.Repeat("甲", kbGroupPartRunes-10) + boundary
		text := first + strings.Repeat("乙", kbGroupPartRunes+1) + "\n尾行"
		parts := kbGroupPieces(text)
		if parts[0] != first || strings.Join(parts, "") != text {
			t.Errorf("boundary %q: first part has %d runes, want %d, or text was lost", boundary, utf8.RuneCountInString(parts[0]), utf8.RuneCountInString(first))
		}
		for _, part := range parts {
			if len(part) == 0 || utf8.RuneCountInString(part) > kbGroupPartRunes {
				t.Errorf("bad part size %d", utf8.RuneCountInString(part))
			}
		}
	}
}

func TestKBGroupNoTruncationHint(t *testing.T) {
	var reply kbGroupReply
	if err := json.Unmarshal([]byte(`{"results":[{"text":"正文"}],"cut":true}`), &reply); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	writeKBGroupReply(rec, reply)
	if strings.Contains(rec.Body.String(), `"cut"`) {
		t.Errorf("obsolete hint returned: %s", rec.Body.String())
	}
}
