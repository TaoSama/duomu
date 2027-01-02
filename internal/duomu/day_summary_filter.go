package duomu

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// What may leave for the small model's service. All of it runs on the whole
// text, before anything is cut to length.

const (
	daySummaryHidden       = "〔已隐去〕"
	daySummaryMailboxSince = 30 * 24 * time.Hour // how far back the main conversation is searched for addresses
)

// daySummarySecrets come on top of larkCredentialType: talk is less regular
// than a message about to be sent, and holding one back costs little.
var daySummarySecrets = []*regexp.Regexp{
	secretPrefixRe,
	regexp.MustCompile(`\b(?:gh[pousr]_\w{12,}|github_pat_\w+|glpat-[\w-]{12,}|xox[abprs]-[\w-]+|(?:AKIA|ASIA)[0-9A-Z]{12,}|AIza[\w-]{20,}|ops_\w{20,}|ark-[0-9a-f]{8}-[\w-]+|[tu]-[\w.-]{24,})`),
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/@:]*:[^\s/@]+@`),
	regexp.MustCompile(`(?i)[?&][\w-]*(?:token|sig|signature|key|secret|password|pair|code|ticket)=[\w%.+/~-]{6,}`),
	regexp.MustCompile("(?i)(?:密码|口令|验证码|配对码|授权码|(?:\\b|_)(?:passwords?|passwd|passcode|pwd))[\"'`]?[\\s\\p{Zs}]*(?:是|为|\\bis\\b|[:：=])[\\s\\p{Zs}]*[\"'`“]?[!-~]{4,}"),
}

// With only a space in between, a password is anything long or with a digit in
// it; losing an ordinary "password management" is fine. A key needs a letter
// and a digit: "token: 1200000" is a count and "bearer 认证" a subject.
var (
	daySummaryPasswordRe = regexp.MustCompile("(?i)(?:密码|口令|验证码|配对码|授权码|(?:\\b|_)(?:passwords?|passwd|passcode|pwd))[\\s\\p{Zs}]+[\"'`“]?([!-~]{4,})")
	daySummaryKeyRe      = regexp.MustCompile("(?i)(?:密钥|令牌|凭证|token|secret|(?:api|access|private|secret)[ _-]?key|authorization|bearer|basic|cookie)[\"'`]?\\s*(?:是|为|\\bis\\b|[:：=]|\\s)\\s*(?:bearer\\s+|basic\\s+)?[\"'`“]?([\\w./+~@%!=-]{8,})")
	daySummarySerialRe   = regexp.MustCompile(`^[a-z]+\d+$`)
	daySummaryRandomRe   = regexp.MustCompile(`[A-Za-z0-9]{24,}`)
)

const daySummaryPasswordMin = 8

func daySummaryKnownSecret(text string) bool {
	if larkCredentialType(text) != "" || slices.ContainsFunc(daySummarySecrets, func(re *regexp.Regexp) bool { return re.MatchString(text) }) {
		return true
	}
	digit := func(s string) bool { return strings.ContainsFunc(s, unicode.IsDigit) }
	mixed := func(s string) bool { return digit(s) && strings.ContainsFunc(s, unicode.IsLetter) }
	for _, m := range daySummaryPasswordRe.FindAllStringSubmatch(text, -1) {
		if len(m[1]) >= daySummaryPasswordMin || digit(m[1]) {
			return true
		}
	}
	for _, m := range daySummaryKeyRe.FindAllStringSubmatch(text, -1) {
		if mixed(m[1]) {
			return true
		}
	}
	return false
}

func daySummarySecret(text string) bool {
	if daySummaryKnownSecret(text) {
		return true
	}
	// A document's address or a machine's number is long too, and no secret.
	return slices.ContainsFunc(daySummaryRandomRe.FindAllString(daySummaryURLRe.ReplaceAllString(text, ""), -1), func(s string) bool {
		return strings.ContainsFunc(s, unicode.IsDigit) && strings.ContainsFunc(s, unicode.IsLetter) && !daySummarySerialRe.MatchString(s)
	})
}

var (
	daySummaryEmailRe = regexp.MustCompile(`([\w.+-]+)@(?:[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+|[\w.-]*(?:…|\.{3}))`)
	daySummaryPhoneRe = regexp.MustCompile(`\+?\b(?:86[- ]?)?1[3-9]\d[- ]?\d{4}[- ]?\d{4}\b|\b\d{15,19}[Xx]?\b`)
	daySummaryWordRe  = regexp.MustCompile(`\w(?:[\w.+-]*\w)?`)
	daySummaryCutRe   = regexp.MustCompile(`([A-Za-z0-9][\w.+-]{3,})(?:…|\.{3})|(?:…|\.{3})([\w.+-]{4,})`)
)

const daySummaryMailboxMin = 6 // shorter names are ordinary words more often than not

// daySummaryRoles are addresses of a role, not of a person.
var daySummaryRoles = []string{"support", "noreply", "no-reply", "contact", "service", "webmaster", "postmaster"}

// daySummaryMask hides addresses, phone and card numbers, and the known
// mailbox names where they stand alone or were already cut off by "…".
type daySummaryMask []string

// newDaySummaryMask learns mailbox names from the addresses in texts.
func newDaySummaryMask(texts []string) daySummaryMask {
	var m daySummaryMask
	for _, text := range texts {
		for _, match := range daySummaryEmailRe.FindAllStringSubmatch(text, -1) {
			if box := strings.ToLower(strings.Trim(match[1], ".+-_")); len(box) >= daySummaryMailboxMin && !slices.Contains(daySummaryRoles, box) {
				m = append(m, box)
			}
		}
	}
	slices.Sort(m)
	return slices.Compact(m)
}

func (m daySummaryMask) hide(text string) string {
	text = daySummaryEmailRe.ReplaceAllString(text, daySummaryHidden)
	text = daySummaryPhoneRe.ReplaceAllString(text, daySummaryHidden)
	text = daySummaryWordRe.ReplaceAllStringFunc(text, func(word string) string {
		if slices.Contains(m, strings.ToLower(word)) {
			return daySummaryHidden
		}
		return word
	})
	return daySummaryCutRe.ReplaceAllStringFunc(text, func(s string) string {
		part := daySummaryCutRe.FindStringSubmatch(s)
		head, tail := strings.ToLower(part[1]), strings.ToLower(part[2])
		if slices.ContainsFunc(m, func(box string) bool {
			return head != "" && strings.HasPrefix(box, head) || tail != "" && strings.HasSuffix(box, tail)
		}) {
			return daySummaryHidden
		}
		return s
	})
}

// daySummaryMailboxes reads the addresses this hub knows: the signed-in
// accounts, and those written out in the main conversation lately.
func (sp *Super) daySummaryMailboxes(ctx context.Context, day daySummaryDay) ([]string, error) {
	texts := sp.s.usageHub().knownEmails()
	email, _, _ := readClaudeMeta(sp.s.home)
	texts = append(texts, email)
	rows, err := sp.db.QueryContext(ctx, `SELECT COALESCE(data->>'text', '') FROM entries
		WHERE thread IN ('', ?) AND at >= ? AND at <= ? AND instr(data, '@') > 0`,
		mainThread, day.from.Add(-daySummaryMailboxSince).Unix(), day.to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		texts = append(texts, text)
	}
	return texts, rows.Err()
}

// knownEmails is what the usage page has seen of signed-in accounts.
func (u *subUsageHub) knownEmails() (emails []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, entry := range u.acctState {
		emails = append(emails, entry.acct.Email)
		if entry.lastGood != nil {
			emails = append(emails, entry.lastGood.Email)
		}
	}
	return emails
}

var (
	daySummaryMediaRe = regexp.MustCompile(`\[(?:image|file):[^\]\n]*\]`)
	daySummaryLinkRe  = regexp.MustCompile(`!?\[([^\]\n]*)\]\(([^()\n]*(?:\([^()\n]*\))?[^()\n]*)\)`)
	// The list under a message has its own line; this is one named in passing.
	daySummaryFileRe = regexp.MustCompile("附件[:：][^\\n]*(?:[/\\\\]|\\.\\w{1,5}\\b)[^\\n]*|`(?:~|\\.{1,2}|[A-Za-z]:)?[/\\\\][^`\\n]*`")
	daySummaryPathRe = regexp.MustCompile("(^|[^\\w\\p{Han}/.~:-])(?:~|\\.{1,2}|[A-Za-z]:)?[/\\\\][^\\s/\\\\，。；：、（）()「」<>\"'`]+[/\\\\][^\\s，。；：、（）()「」<>\"'`]+")
	daySummaryURLRe  = regexp.MustCompile("(?i)\\b[a-z][a-z0-9+.-]*://[^\\s<>\"'`，。；、（）]+")
	daySummaryTagRe  = regexp.MustCompile(`</?[A-Za-z][^>]*(?:>|$)`)
)

// daySummaryPlain leaves the words: no markup, addresses or attachments. A link
// to a file is an attachment, so its name goes as well.
func daySummaryPlain(text string) string {
	text = daySummaryTagRe.ReplaceAllString(text, "")
	text = daySummaryMediaRe.ReplaceAllString(text, "")
	text = daySummaryLinkRe.ReplaceAllStringFunc(text, func(link string) string {
		m := daySummaryLinkRe.FindStringSubmatch(link)
		if strings.HasPrefix(link, "!") || !strings.Contains(m[2], ":") {
			return ""
		}
		return m[1]
	})
	text = daySummaryURLRe.ReplaceAllString(daySummaryFileRe.ReplaceAllString(text, ""), "")
	return oneLine(mdMarks.Replace(daySummaryPathRe.ReplaceAllString(text, "$1")))
}
