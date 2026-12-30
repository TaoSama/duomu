package duomu

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Colleagues who ask the group assistant may see digested knowledge-base
// entries. Everything in this file decides what they may not see; any doubt
// withholds the entry.

const (
	kbGroupSettingsKey = "kb_group_search"
	kbGroupBlockMax    = 500
	kbGroupBlockRunes  = 120
	kbGroupMentionMin  = 2 // a single character would withhold nearly everything
	kbGroupDocTokenMin = 10
)

// kbGroupBlock is one line of the owner's list. By default it covers the
// project, topic, document or conversation of exactly that name; with Mention
// it covers every entry that mentions the words anywhere. A line that starts
// with the number of a chat or the link of a document covers that one whatever
// it is called now; the rest of the line is a note.
type kbGroupBlock struct {
	Text    string `json:"text"`
	Mention bool   `json:"mention,omitempty"`
}

type kbGroupSettings struct {
	Enabled bool           `json:"enabled"`
	Version int64          `json:"version"`
	Block   []kbGroupBlock `json:"block"`
}

func (s *kbGroupSettings) normalize() error {
	if len(s.Block) > kbGroupBlockMax {
		return fmt.Errorf("不给的名单最多 %d 行", kbGroupBlockMax)
	}
	block := []kbGroupBlock{}
	for _, b := range s.Block {
		b.Text = strings.TrimSpace(b.Text)
		if b.Text == "" || slices.Contains(block, b) {
			continue
		}
		if len([]rune(b.Text)) > kbGroupBlockRunes {
			return fmt.Errorf("「%s…」太长，每行最多 %d 个字", clip(b.Text, 20), kbGroupBlockRunes)
		}
		key := kbNormName(b.Text)
		if key == "" || b.Mention && len([]rune(key)) < kbGroupMentionMin {
			return fmt.Errorf("「%s」太短，写完整一点", b.Text)
		}
		if b.Mention {
			re, err := regexp.Compile(kbGroupMentionPattern(b.Text))
			if err != nil || !re.MatchString(kbGroupFold(b.Text)) {
				return fmt.Errorf("「%s」没法用来查找，换个写法", b.Text)
			}
		}
		block = append(block, b)
	}
	s.Block = block
	if s.Enabled && len(block) == 0 {
		return errors.New("先填不给的名单，再打开")
	}
	return nil
}

var (
	kbGroupChatLineRe = regexp.MustCompile(`^([1-9][0-9]{14,19})(?:\s|$)`)
	kbGroupDocLineRe  = regexp.MustCompile(`^https?://\S+`)
)

// id returns what the line covers whatever its name: a chat or a document.
func (b kbGroupBlock) id() string {
	if b.Mention {
		return ""
	}
	if m := kbGroupChatLineRe.FindStringSubmatch(b.Text); m != nil {
		return kbGroupChatPrefix + larkxID + "-" + m[1]
	}
	return kbGroupDocKey(kbGroupDocLineRe.FindString(b.Text))
}

// kbGroupDocKey is the token of a document link: the rest of a link varies.
func kbGroupDocKey(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if token := parts[len(parts)-1]; len(parts) > 1 && len(token) >= kbGroupDocTokenMin {
		return "doc " + token
	}
	return ""
}

// kbGroupPolicy is the compiled list.
type kbGroupPolicy struct {
	ids      map[string]string // kbGroupBlock.id -> the line as written
	names    map[string]string // kbNormName of the name -> the line as written
	mentions []kbGroupMention
	words    []string // the mention lines, part of what a model mark was made for
}

type kbGroupMention struct {
	line string
	re   *regexp.Regexp
}

func newKBGroupPolicy(block []kbGroupBlock) (*kbGroupPolicy, error) {
	p := &kbGroupPolicy{ids: map[string]string{}, names: map[string]string{}}
	for _, b := range block {
		if id := b.id(); id != "" {
			p.ids[id] = b.Text
			continue
		}
		if !b.Mention {
			p.names[kbNormName(b.Text)] = b.Text
			continue
		}
		re, err := regexp.Compile(kbGroupMentionPattern(b.Text))
		if err != nil {
			return nil, err
		}
		p.mentions = append(p.mentions, kbGroupMention{b.Text, re})
		p.words = append(p.words, b.Text)
	}
	if len(p.ids)+len(p.names)+len(p.mentions) == 0 {
		return nil, errors.New("the list of withheld names is empty")
	}
	slices.Sort(p.words)
	return p, nil
}

func kbGroupFold(s string) string {
	return strings.ToLower(kbCompatFold(s))
}

// kbGroupGap is what may stand between the characters of a mentioned word:
// all that kbNormName leaves out, within a sentence.
const kbGroupGap = `[^\p{L}\p{N}\n。！？；]*`

// kbGroupMentionPattern also accepts a name of a Latin and a Chinese part in
// the other order. A Latin part has to stand on its own: "X 计划" is not in
// "AAX 计划".
func kbGroupMentionPattern(word string) string {
	key := []rune(kbNormName(word))
	forms := [][]rune{key}
	latin := func(r rune) bool { return r < unicode.MaxASCII }
	if cut := slices.IndexFunc(key, func(r rune) bool { return latin(r) != latin(key[0]) }); cut > 0 {
		if !slices.ContainsFunc(key[cut:], func(r rune) bool { return latin(r) == latin(key[0]) }) {
			forms = append(forms, slices.Concat(key[cut:], key[:cut]))
		}
	}
	patterns := make([]string, len(forms))
	for i, form := range forms {
		chars := make([]string, len(form))
		for j, r := range form {
			chars[j] = regexp.QuoteMeta(string(r))
		}
		p := strings.Join(chars, kbGroupGap)
		if latin(form[0]) {
			p = `(?:^|[^a-z0-9])` + p
		}
		if latin(form[len(form)-1]) {
			p += `(?:$|[^a-z0-9])`
		}
		patterns[i] = p
	}
	return strings.Join(patterns, "|")
}

var (
	// Feishu calls a group without a name after its members: "甲某, 乙某等5人".
	kbGroupNamelessRe   = regexp.MustCompile(`^[^,]+, .+等\d+人$|^\p{Han}{2,4}(?:, \p{Han}{2,4})+$`)
	kbGroupSecretChatRe = regexp.MustCompile(`保密|机密`)
	// A line that starts like this was copied out of the conversation.
	kbGroupQuoteRe = regexp.MustCompile(`(?m)^\s*(?:- )?(?:@|\[(?:合并转发|日历|卡片)|【监控报告|\[\d{4}-\d\d-\d\d \d\d:\d\d\] )`)
	// Private addresses, and any with a port: a bare "16.3.0.1" is a version.
	kbGroupAddressRe = regexp.MustCompile(`(?:^|[^\d.])(?:(?:10|127|192\.168|172\.(?:1[6-9]|2\d|3[01]))(?:\.\d{1,3}){2,3}(?:$|[^\d.])|\d{1,3}(?:\.\d{1,3}){3}[:：]\d)|\[[0-9a-fA-F:]+:[0-9a-fA-F:]*\]:\d|(?i:\bssh\s+\S+@)`)
)

// withhold tells why the entry stays hidden, or "".
func (p *kbGroupPolicy) withhold(u *kbGroupUnit) string {
	if u.trouble != "" {
		return u.trouble
	}
	for _, id := range append(slices.Clone(u.ids), kbGroupDocKey(u.URL)) {
		if line, ok := p.ids[id]; ok {
			return "名单：" + line
		}
	}
	for _, name := range u.names {
		if kbGroupSecretChatRe.MatchString(name) {
			return kbGroupSecretName
		}
		if line, ok := p.names[kbNormName(name)]; ok {
			return "名单：" + line
		}
	}
	text := kbGroupFold(strings.Join(append(slices.Clone(u.names), u.Title, u.Text, u.URL), "\n"))
	for _, m := range p.mentions {
		if m.re.MatchString(text) {
			return "提到：" + m.line
		}
	}
	given := strings.Join([]string{u.Title, u.Text, u.URL}, "\n")
	switch {
	case kbGroupQuoteRe.MatchString(u.Text):
		return kbGroupQuoted
	case daySummarySecret(given) || kbGroupAddressRe.MatchString(given):
		return "可能有密钥或登录地址"
	}
	return ""
}
