package duomu

import (
	"fmt"
	"strings"
)

// Embedded template path names. They double as text/template names because
// the files are parsed from the same embed.FS paths.
const (
	kbTmplCompress           = "compress.md"
	kbTmplCompressInput      = "compress_input.md"
	kbTmplDedupe             = "dedupe.md"
	kbTmplDedupeInput        = "dedupe_input.md"
	kbTmplDedupeSide         = "dedupe_side.md"
	kbTmplDigest             = "digest.md"
	kbTmplItems              = "items.md"
	kbTmplGroupCheck         = "group_check.md"
	kbTmplItemsInput         = "items_input.md"
	kbTmplKnownProjects      = "known_projects.md"
	kbTmplKnownProjectsLocal = "known_projects_localized.md"
	kbTmplProject            = "project.md"
	kbTmplProjectInput       = "project_input.md"
	kbTmplReadme             = "readme.md"
	kbTmplTopicDistill       = "topic_distill.md"
	kbTmplTopicDistillInput  = "topic_distill_input.md"
	kbTmplTopicMerge         = "topic_merge.md"
	kbTmplTopicMergeInput    = "topic_merge_input.md"
	kbTmplTopicSummary       = "topic_summary.md"
	kbTmplWriteLanguage      = "write_language.md"
	kbTmplSourceSafety       = "source_safety.md"
	kbTmplTools              = "tools.md"
	kbTmplContext            = "context.md"
	kbTmplExternal           = "external.md"
	kbTmplMaintenance        = "maintenance.md"
)

// Allowed Kind enumerations. The render boundary rejects anything else so a
// value outside the chat/document scope can never reach a prompt verbatim.
var (
	kbCompressKinds = map[string]bool{"dm": true, "group": true, "bot": true, "doc": true, "pr": true, "issue": true}
	kbItemKinds     = map[string]bool{"docs": true, "meetings": true}
)

func kbCheckKind(field, kind string, allowed map[string]bool) error {
	if !allowed[kind] {
		return fmt.Errorf("kb prompts: %s %q is not an allowed kind", field, kind)
	}
	return nil
}

// kbAssembleSystem puts the shared safety preamble ahead of every model
// system prompt so no model-facing entry point can run without the
// evidence-not-instructions and credential rules.
func kbAssembleSystem(lang, body string, data any) (string, error) {
	preamble, err := kbRender(kbTmplSourceSafety, KBLanguageInput{Language: lang})
	if err != nil {
		return "", err
	}
	tail, err := kbRender(body, data)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(preamble) + "\n\n" + tail, nil
}

// RenderKBGroupCheckSystem renders the check of what colleagues may be given.
// block holds the words the owner never wants mentioned to them.
func RenderKBGroupCheckSystem(block []string) (string, error) {
	return kbAssembleSystem(kbLangEnglish, kbTmplGroupCheck, struct{ Block []string }{block})
}

// RenderKBCompressSystem renders the chat rolling-compression system prompt
// in the default single-pass extraction mode.
func RenderKBCompressSystem(lang string) (string, error) {
	return RenderKBCompressSystemMode(lang, true)
}

// RenderKBCompressSystemMode renders the compress system prompt for either
// single-pass extraction (inline points) or legacy two-pass compression.
func RenderKBCompressSystemMode(lang string, singlePass bool) (string, error) {
	lang = kbLanguage(lang)
	return kbAssembleSystem(lang, kbTmplCompress, struct {
		Language   string
		SinglePass bool
		MaxPoints  int
	}{Language: lang, SinglePass: singlePass, MaxPoints: kbTopicPointLimit})
}

// RenderKBCompressInput renders its bounded user message.
func RenderKBCompressInput(in KBCompressInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	if err := kbCheckKind("conversation kind", in.Kind, kbCompressKinds); err != nil {
		return "", err
	}
	return kbRender(kbTmplCompressInput, in)
}

// RenderKBDedupeSystem renders the project dedupe system prompt.
func RenderKBDedupeSystem(lang string) (string, error) {
	lang = kbLanguage(lang)
	return kbAssembleSystem(lang, kbTmplDedupe, KBLanguageInput{Language: lang})
}

// RenderKBDedupeInput renders the two-sided dedupe comparison.
func RenderKBDedupeInput(in KBDedupeInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	in.A.Language = in.Language
	in.B.Language = in.Language
	return kbRender(kbTmplDedupeInput, in)
}

// RenderKBDedupeSide renders one dedupe candidate, exposed for partial reuse.
func RenderKBDedupeSide(lang string, side KBDedupeSide) (string, error) {
	side.Language = kbLanguage(lang)
	return kbRender(kbTmplDedupeSide, side)
}

// RenderKBDigest renders the bounded main-conversation snapshot.
func RenderKBDigest(in KBDigestInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	return kbRender(kbTmplDigest, in)
}

// RenderKBItemsSystem renders the document/meeting tagging system prompt.
func RenderKBItemsSystem(lang string) (string, error) {
	lang = kbLanguage(lang)
	return kbAssembleSystem(lang, kbTmplItems, KBLanguageInput{Language: lang})
}

// RenderKBItemsInput renders the bounded tagging batch.
func RenderKBItemsInput(in KBItemsInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	for _, row := range in.Items {
		if err := kbCheckKind("item kind", row.Kind, kbItemKinds); err != nil {
			return "", err
		}
	}
	return kbRender(kbTmplItemsInput, in)
}

// RenderKBKnownProjects renders the Chinese shared known-project list.
func RenderKBKnownProjects(projects []KBKnownProject) (string, error) {
	return kbRender(kbTmplKnownProjects, projects)
}

// RenderKBKnownProjectsLocalized renders the multilingual variant.
func RenderKBKnownProjectsLocalized(lang string, projects []KBKnownProject) (string, error) {
	return kbRender(kbTmplKnownProjectsLocal, struct {
		Language string
		Projects []KBKnownProject
	}{Language: kbLanguage(lang), Projects: projects})
}

// RenderKBProjectSystem renders the project record rewrite system prompt.
func RenderKBProjectSystem(lang string) (string, error) {
	lang = kbLanguage(lang)
	return kbAssembleSystem(lang, kbTmplProject, KBLanguageInput{Language: lang})
}

// RenderKBProjectInput renders the bounded project rewrite evidence bundle.
func RenderKBProjectInput(in KBProjectInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	return kbRender(kbTmplProjectInput, in)
}

// RenderKBTopicDistillSystem renders the knowledge-point extraction prompt.
func RenderKBTopicDistillSystem(lang string, maxPoints int) (string, error) {
	lang = kbLanguage(lang)
	return kbAssembleSystem(lang, kbTmplTopicDistill, struct {
		Language  string
		MaxPoints int
	}{Language: lang, MaxPoints: maxPoints})
}

// RenderKBTopicDistillInput renders either a timeline segment or a chat
// summary together with the existing topics.
func RenderKBTopicDistillInput(in KBDistillInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	return kbRender(kbTmplTopicDistillInput, in)
}

// RenderKBTopicMergeSystem renders the incremental topic merge prompt.
func RenderKBTopicMergeSystem(lang string, maxPoints int) (string, error) {
	lang = kbLanguage(lang)
	return kbAssembleSystem(lang, kbTmplTopicMerge, struct {
		Language  string
		MaxPoints int
	}{Language: lang, MaxPoints: maxPoints})
}

// RenderKBTopicMergeInput renders existing points plus new candidates.
func RenderKBTopicMergeInput(in KBMergeInput) (string, error) {
	in.Language = kbLanguage(in.Language)
	return kbRender(kbTmplTopicMergeInput, in)
}

// RenderKBTopicSummary deterministically renders points.json into summary.md.
func RenderKBTopicSummary(in KBSummaryInput) (string, error) {
	return kbRender(kbTmplTopicSummary, in)
}

// RenderKBReadme renders the generated knowledge-base directory README with
// the default retention values.
func RenderKBReadme() (string, error) {
	return kbRender(kbTmplReadme, KBReadmeConfig{
		TextDays:       kbDefaultTextDays,
		AttachmentDays: kbDefaultAttachmentDays,
	})
}

// RenderKBWriteLanguage renders the shared output-language partial.
func RenderKBWriteLanguage(lang string) (string, error) {
	return kbRender(kbTmplWriteLanguage, KBLanguageInput{Language: kbLanguage(lang)})
}

// RenderKBSourceSafety renders the shared safety preamble.
func RenderKBSourceSafety(lang string) (string, error) {
	return kbRender(kbTmplSourceSafety, KBLanguageInput{Language: kbLanguage(lang)})
}

// RenderKBToolsDoc renders the duomu kb tool contract document.
func RenderKBToolsDoc() (string, error) { return kbRender(kbTmplTools, nil) }

// RenderKBContextDoc renders the bounded injection rules.
func RenderKBContextDoc() (string, error) { return kbRender(kbTmplContext, nil) }

// RenderKBExternalDoc renders the external-conversation minimization rules.
func RenderKBExternalDoc() (string, error) { return kbRender(kbTmplExternal, nil) }

// RenderKBMaintenanceDoc renders the night maintenance scope document.
func RenderKBMaintenanceDoc() (string, error) { return kbRender(kbTmplMaintenance, nil) }
