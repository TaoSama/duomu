package duomu

import (
	"embed"
	"strings"
	"text/template"
)

// Knowledge-base prompt templates live under templates/kb and are rendered
// only while the knowledge-base experiment is enabled. The experiment switch
// itself lands in a later stage; until then nothing here is wired into a
// model call, and router manuals are generated without the KB section.

//go:embed templates/kb
var kbTemplateFS embed.FS

//go:embed templates/router_kb.md
var routerKBDoc string

// Supported output languages. An empty or unknown value falls back to Chinese.
const (
	kbLangChinese  = "zh-Hans"
	kbLangEnglish  = "en"
	kbLangJapanese = "ja"
)

func kbLanguage(lang string) string {
	switch lang {
	case kbLangEnglish, kbLangJapanese:
		return lang
	default:
		return kbLangChinese
	}
}

var kbTemplates = template.Must(template.New("kb").Funcs(template.FuncMap{
	"join":  strings.Join,
	"blank": func(s string) bool { return strings.TrimSpace(s) == "" },
}).ParseFS(kbTemplateFS, "templates/kb/*.md"))

// kbRender executes one embedded template and normalizes the surrounding
// whitespace so golden snapshots stay stable.
func kbRender(name string, data any) (string, error) {
	var b strings.Builder
	if err := kbTemplates.ExecuteTemplate(&b, name, data); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()) + "\n", nil
}

// routerKBSection is the seam for the router manual's knowledge-base
// help topic. Passing false omits the enabled instructions. The topic's {{BIN}}
// placeholders are expanded here: the outer Replacer never re-scans a
// replacement value, so a nested placeholder would survive to the manual.
func routerKBSection(enabled bool, bin string) string {
	if !enabled {
		return ""
	}
	return strings.ReplaceAll(routerKBDoc, "{{BIN}}", bin)
}

// KBLanguageInput carries only the output language for standalone system
// prompts whose wording branches on it.
type KBLanguageInput struct {
	Language string
}

// KBKnownProject is one row of the shared known-project list.
type KBKnownProject struct {
	Name    string
	Aliases []string
	OneLine string
	Pinned  string
}

// KBPinnedPerson is a read-only confirmed fact about a person.
type KBPinnedPerson struct {
	Name   string
	Pinned string
}

// KBCompressInput feeds the chat rolling-compression user template.
type KBCompressInput struct {
	Language  string
	Name      string
	Kind      string // dm | group | bot | doc | pr | issue
	Automated bool
	Projects  []KBKnownProject
	Topics    []KBTopicRef
	Tags      []string
	Summary   string
	Pinned    string
	People    []KBPinnedPerson
	News      string
}

// KBDedupeSide describes one candidate project in a dedupe comparison.
// Language is filled by the render entry points so the shared partial can
// branch on it when invoked through {{template "dedupe_side.md" .A}}.
type KBDedupeSide struct {
	Language string
	Key      string
	Name     string
	Aliases  []string
	OneLine  string
	Goal     string
	Chats    []string
	People   int
	Summary  string
}

// KBDedupeInput feeds the project dedupe user template.
type KBDedupeInput struct {
	Language string
	A        KBDedupeSide
	B        KBDedupeSide
	Shared   int
}

// KBDigestEntry is one bounded snapshot row.
type KBDigestEntry struct {
	ID         string
	Name       string
	OneLine    string
	Importance string
	Relevance  int
}

// KBDigestInput feeds the bounded main-conversation snapshot template.
type KBDigestInput struct {
	Language string
	Projects []KBDigestEntry
	Chats    []KBDigestEntry
}

// KBItemRow is one document or meeting material awaiting tags.
type KBItemRow struct {
	Key    string
	Kind   string // docs | meetings
	Title  string
	At     string // preformatted YYYY-MM-DD HH:MM, empty when unknown
	Where  string
	Pinned string
}

// KBItemsInput feeds the batch tagging user template.
type KBItemsInput struct {
	Language string
	Projects []KBKnownProject
	Tags     []string
	Items    []KBItemRow
}

// KBMemoryLine is one bounded direction-memory record.
type KBMemoryLine struct {
	ID           string
	Text         string
	Links        []string
	When         string
	Verification string
	Unaccepted   bool
}

// KBDecisionLine keeps an effective decision with its full provenance.
type KBDecisionLine struct {
	ID           string
	Question     string
	Choice       string
	Reason       string
	Result       string
	When         string
	Verification string
	Unaccepted   bool
}

// KBProjectMemory groups the bounded direction memory of a project.
type KBProjectMemory struct {
	Outcomes  []KBMemoryLine
	Decisions []KBDecisionLine
	Pitfalls  []KBMemoryLine
}

// KBChatRef is a related conversation with its source-recorded state.
type KBChatRef struct {
	ID      string
	State   string // merged | closed | open
	StateAt string
	Summary string
}

// KBProjectInput feeds the project rewrite user template.
type KBProjectInput struct {
	Language string
	Name     string
	Kind     string
	Aliases  []string
	Tags     []string
	Summary  string
	Pinned   string
	Log      []string
	Memory   *KBProjectMemory
	Chats    []KBChatRef
}

// KBTopicRef is an existing knowledge topic shown as context.
type KBTopicRef struct {
	Name    string
	Aliases []string
	Note    string
}

// KBDistillInput feeds the knowledge-point extraction user template.
type KBDistillInput struct {
	Language  string
	Project   bool
	Name      string
	Goal      string
	From      int
	To        int
	Total     int
	Lines     []string
	Summary   string
	Topics    []KBTopicRef
	MaxPoints int
}

// KBPoint is a knowledge point in either existing or candidate form.
type KBPoint struct {
	ID   string   `json:"id,omitempty"`
	Path []string `json:"path,omitempty"`
	Kind string   `json:"kind"`
	Text string   `json:"text"`
	Why  string   `json:"why,omitempty"`
	When string   `json:"when,omitempty"`
}

// KBMergeInput feeds the incremental topic-merge user template.
type KBMergeInput struct {
	Language   string
	Name       string
	Aliases    []string
	Note       string
	Pinned     string
	Points     []KBPoint
	Candidates []KBPoint
	MaxPoints  int
}

// KBSummaryGroup is one rendered group of the deterministic topic summary.
type KBSummaryGroup struct {
	Heading string
	Points  []KBPoint
}

// KBSummaryInput feeds the deterministic topic summary template.
type KBSummaryInput struct {
	Name   string
	Note   string
	Groups []KBSummaryGroup
}

// KBReadmeConfig carries the retention values rendered into the generated
// directory README.
type KBReadmeConfig struct {
	TextDays       int
	AttachmentDays int
}
