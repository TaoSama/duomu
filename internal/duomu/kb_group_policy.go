package duomu

import (
	"context"
	"database/sql"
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
	kbGroupBlockRunes  = 300 // a link and the title of its document fit
	kbGroupMentionMin  = 2   // a single character would withhold nearly everything

	kbGroupChatKeyPrefix = "chat "
	kbGroupDocKeyPrefix  = "doc "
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
	revision string // digest of the stored settings, including the version
	Enabled  bool   `json:"enabled"`
	Version  int64  `json:"version"`
	// Takeover is the switch between the main and the standby hub after which
	// the owner last looked at both lists (haManager.takeover).
	Takeover uint64         `json:"takeover,omitempty"`
	Block    []kbGroupBlock `json:"block"`
}

// kbGroupListError tells the page what is wrong and in which line of the list
// it sent. It never repeats the line: errors end up in logs.
type kbGroupListError struct {
	Code string
	Line int // from 1; 0 for the list as a whole
}

func (e *kbGroupListError) Error() string { return "the list of what to withhold: " + e.Code }

const (
	kbGroupListEmpty    = "empty_list"
	kbGroupListTooMany  = "too_many_lines"
	kbGroupListDamaged  = "damaged"
	kbGroupLineLong     = "line_too_long"
	kbGroupLineShort    = "line_too_short"
	kbGroupLineLink     = "line_link" // a link that is no document's, or not at the start
	kbGroupLineChat     = "line_chat" // the same for the number of a chat
	kbGroupLineUnusable = "line_unusable"
)

// errKBGroupList stands for whatever is wrong with a stored list.
var errKBGroupList = &kbGroupListError{Code: kbGroupListDamaged}

var (
	kbGroupChatNumberRe = regexp.MustCompile(`[0-9]{15,}`)
	kbGroupChatLineRe   = regexp.MustCompile(`^([1-9][0-9]{14,19})(?:\s|$)`)
)

// target returns the chat or document the line covers whatever its name. A line
// with a number or link that can't be used so is refused: read as a name it
// would withhold nothing.
func (b kbGroupBlock) target() (id, problem string) {
	text := kbCompatFold(b.Text)
	linked := strings.Contains(text, "://") || slices.ContainsFunc(strings.Fields(text), func(word string) bool {
		host, _, path := strings.Cut(word, "/")
		return path && larkHostAllowed(host)
	})
	if linked {
		if key := kbGroupDocKey(strings.Fields(b.Text)[0]); key != "" && !b.Mention {
			return key, ""
		}
		return "", kbGroupLineLink
	}
	if kbGroupChatNumberRe.MatchString(text) {
		if m := kbGroupChatLineRe.FindStringSubmatch(text); m != nil && !b.Mention {
			return kbGroupChatKey(m[1]), ""
		}
		return "", kbGroupLineChat
	}
	return "", ""
}

// compile checks a line and returns what it withholds: a chat or document by
// id, a mention by pattern, or a name if neither.
func (b kbGroupBlock) compile() (id string, mention *regexp.Regexp, problem string) {
	key := kbNormName(b.Text)
	switch {
	case len([]rune(b.Text)) > kbGroupBlockRunes:
		return "", nil, kbGroupLineLong
	case key == "" || b.Mention && len([]rune(key)) < kbGroupMentionMin:
		return "", nil, kbGroupLineShort
	case b.Text != strings.TrimSpace(b.Text):
		return "", nil, kbGroupLineUnusable
	}
	id, problem = b.target()
	if problem != "" || !b.Mention {
		return id, nil, problem
	}
	mention, err := regexp.Compile(kbGroupMentionPattern(b.Text))
	if err != nil || !mention.MatchString(kbGroupFold(b.Text)) {
		return "", nil, kbGroupLineUnusable
	}
	return "", mention, ""
}

// normalize takes a list as it was typed.
func (s *kbGroupSettings) normalize() error {
	block := []kbGroupBlock{}
	for i, b := range s.Block {
		b.Text = strings.TrimSpace(b.Text)
		if b.Text == "" || slices.Contains(block, b) {
			continue
		}
		if _, _, problem := b.compile(); problem != "" {
			return &kbGroupListError{Code: problem, Line: i + 1}
		}
		block = append(block, b)
	}
	s.Block = block
	return s.checkSize()
}

func (s *kbGroupSettings) checkSize() error {
	switch {
	case s.Enabled && len(s.Block) == 0:
		return &kbGroupListError{Code: kbGroupListEmpty}
	case len(s.Block) > kbGroupBlockMax:
		return &kbGroupListError{Code: kbGroupListTooMany}
	}
	return nil
}

// check tells whether stored settings can be used.
func (s *kbGroupSettings) check() error {
	if len(s.Block) > 0 {
		if _, err := newKBGroupPolicy(s.Block); err != nil {
			return err
		}
	}
	if s.checkSize() != nil {
		return errKBGroupList
	}
	return nil
}

func kbGroupChatKey(number string) string { return kbGroupChatKeyPrefix + number }

// kbGroupDocKey is the token of a document link, read as when the document was
// filed: the host and the rest of a link vary.
func kbGroupDocKey(link string) string {
	canonical, _, _, ok := kbClassifyFeishuItemURL(link)
	if !ok {
		return ""
	}
	return kbGroupDocKeyPrefix + canonical[strings.LastIndexByte(canonical, '/')+1:]
}

// kbGroupPolicy is the compiled list.
type kbGroupPolicy struct {
	ids      map[string]bool // by kbGroupBlock.target
	tokens   []string        // the same without their kind, as they occur in a text
	names    map[string]bool // by kbNormName
	mentions []*regexp.Regexp
	words    []string // the mention lines, part of what a model mark was made for
}

// newKBGroupPolicy takes the whole list or none of it.
func newKBGroupPolicy(block []kbGroupBlock) (*kbGroupPolicy, error) {
	if len(block) == 0 || len(block) > kbGroupBlockMax {
		return nil, errKBGroupList
	}
	p := &kbGroupPolicy{ids: map[string]bool{}, names: map[string]bool{}}
	for _, b := range block {
		id, mention, problem := b.compile()
		switch {
		case problem != "":
			return nil, errKBGroupList
		case id != "":
			p.ids[id] = true
			_, token, _ := strings.Cut(id, " ")
			p.tokens = append(p.tokens, token)
		case mention != nil:
			p.mentions = append(p.mentions, mention)
			p.words = append(p.words, b.Text)
		default:
			p.names[kbNormName(b.Text)] = true
		}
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

// addDocuments has the policy withhold every text with a link to a document
// that verdict refuses or that isn't shown to the owner any more. That can rule
// out further documents. A document filed under several hosts has one token, so
// refusing one of them refuses all.
func (p *kbGroupPolicy) addDocuments(ctx context.Context, db *sql.DB, units []kbGroupUnit, verdict func(*kbGroupUnit) string) error {
	documents := map[string]*kbGroupUnit{} // by link, those not refused so far
	for i := range units {
		if units[i].URL != "" {
			documents[units[i].URL] = &units[i]
		}
	}
	var refused []string // tokens, since the last look at the documents left
	refuse := func(link string) {
		delete(documents, link)
		if token, ok := strings.CutPrefix(kbGroupDocKey(link), kbGroupDocKeyPrefix); ok {
			refused = append(refused, token)
		}
	}
	err := kbGroupRows(ctx, db, `SELECT canonical_url FROM kb_items`, func(scan func(...any) error) error {
		var link string
		if err := scan(&link); err != nil {
			return err
		}
		if documents[link] == nil {
			refuse(link)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for link, u := range documents {
		if err := ctx.Err(); err != nil {
			return err
		}
		if verdict(u) != "" {
			refuse(link)
		}
	}
	for len(refused) > 0 {
		tokens := refused
		p.tokens, refused = append(p.tokens, tokens...), nil
		for link, u := range documents {
			if u.linksTo(tokens) {
				refuse(link)
			}
		}
	}
	return nil
}

// all is everything the entry says, also what isn't given of it.
func (u *kbGroupUnit) all() string {
	return strings.Join([]string{u.Title, u.heading, u.Text, u.URL}, "\n")
}

func (u *kbGroupUnit) linksTo(tokens []string) bool {
	all := u.all()
	return slices.ContainsFunc(tokens, func(token string) bool { return strings.Contains(all, token) })
}

// withhold tells why the entry stays hidden, or "".
func (p *kbGroupPolicy) withhold(u *kbGroupUnit) string {
	if u.trouble != "" {
		return u.trouble
	}
	for _, id := range append(slices.Clone(u.ids), kbGroupDocKey(u.URL)) {
		if p.ids[id] {
			return kbGroupListed
		}
	}
	names := slices.Concat(u.names, u.current)
	for _, name := range names {
		key := kbNormName(name) // "保 密" says the same
		if kbGroupSecretChatRe.MatchString(name) || kbGroupSecretChatRe.MatchString(key) {
			return kbGroupSecretName
		}
		if p.names[key] {
			return kbGroupListed
		}
	}
	if u.linksTo(p.tokens) {
		return kbGroupListed
	}
	all := u.all()
	text := kbGroupFold(strings.Join(names, "\n") + "\n" + all)
	for _, re := range p.mentions {
		if re.MatchString(text) {
			return kbGroupListed
		}
	}
	switch {
	case kbGroupQuoteRe.MatchString(u.Text):
		return kbGroupQuoted
	case daySummarySecret(all) || kbGroupAddressRe.MatchString(all):
		return kbGroupSecret
	}
	return ""
}
