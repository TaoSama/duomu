package duomu

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Independent KV documents keep the knowledge base out of the
// general Settings blob: saving unrelated settings must never reset the KB
// toggle, and the rules document carries its own version so collection rules
// and the on/off switch cannot overwrite each other.
const (
	kbSettingsKey = "kb_settings"
	kbRulesKey    = "kb_rules"
	kbSchemaKey   = "kb_schema_version"
)

// kbSettings is the persisted experiment configuration. A missing row, empty
// JSON or an absent enabled field all mean "off".
type kbSettings struct {
	Enabled              bool   `json:"enabled"`
	Version              int64  `json:"version"`
	AutoFade             bool   `json:"auto_fade"`
	ProviderID           string `json:"provider_id"`
	Model                string `json:"model"`
	Machine              string `json:"machine,omitempty"`
	AutoDedupe           bool   `json:"auto_dedupe,omitempty"`
	BackfillHiddenTopics bool   `json:"backfill_hidden_topics,omitempty"`
	BackfillDistill      bool   `json:"backfill_distill,omitempty"`
	LegacyExtract        bool   `json:"legacy_extract,omitempty"`
}

func (e *kbEngine) singlePassExtract() bool {
	if e == nil {
		return true
	}
	return !e.currentSettings().LegacyExtract
}

func defaultKBSettings() kbSettings {
	return kbSettings{Enabled: false, Version: 0, AutoFade: true}
}

func loadKBSettings(db *sql.DB) (kbSettings, error) {
	cfg := defaultKBSettings()
	raw, err := kbKVString(db, kbSettingsKey)
	if err != nil {
		return cfg, err
	}
	if strings.TrimSpace(raw) == "" {
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return defaultKBSettings(), fmt.Errorf("load knowledge-base settings: %w", err)
	}
	return cfg, nil
}

// kbChatRule is one collection rule for conversations. Days 0 means "keep
// using the global retention default"; IncludeAll and Context only apply to
// the mentions and mine rules respectively.
type kbChatRule struct {
	Enabled    bool `json:"enabled"`
	IncludeAll bool `json:"include_all,omitempty"`
	Context    int  `json:"context,omitempty"`
	Days       int  `json:"days,omitempty"`
}

// kbDocRule is one collection rule for documents; days are only honored when
// explicitly positive.
type kbDocRule struct {
	Enabled bool `json:"enabled"`
	Days    int  `json:"days,omitempty"`
}

// kbOverride is a per-source single-item decision. It always references a
// real source/ref pair, never a display name typed by the user.
type kbOverride struct {
	Source string `json:"source"`
	Ref    string `json:"ref"`
	Mode   string `json:"mode"` // skip | personal | keep
	Days   int    `json:"days,omitempty"`
}

// kbRetention bounds text and attachment lifetimes; attachment days may never
// exceed text days.
type kbRetention struct {
	TextDays       int `json:"text_days"`
	AttachmentDays int `json:"attachment_days"`
}

// kbRules is the independently versioned collection/retention document.
type kbRules struct {
	Version    int64                 `json:"version"`
	ChatLayers [][]string            `json:"chat_layers"`
	DocLayers  [][]string            `json:"doc_layers"`
	ChatRules  map[string]kbChatRule `json:"chat_rules"`
	DocRules   map[string]kbDocRule  `json:"doc_rules"`
	Overrides  []kbOverride          `json:"overrides"`
	Retention  kbRetention           `json:"retention"`
}

const (
	kbRuleMentions        = "mentions"
	kbRuleMine            = "mine"
	kbRuleDM              = "dm"
	kbRuleGroup           = "group"
	kbRuleBot             = "bot"
	kbRuleOfficial        = "official"
	kbRuleMuted           = "muted"
	kbRuleTopicGroup      = "topic_group"
	kbRuleCollapsed       = "collapsed"
	kbRuleDone            = "done"
	kbRuleCommentMentions = "comment_mentions"
	kbRuleAuthored        = "authored"
	kbRuleViewed          = "viewed"
)

func defaultKBRules() kbRules {
	return kbRules{
		Version: 0,
		ChatLayers: [][]string{
			{kbRuleMentions, kbRuleMine}, {kbRuleDM}, {kbRuleGroup}, {kbRuleBot},
			{kbRuleOfficial}, {kbRuleMuted}, {kbRuleTopicGroup}, {kbRuleCollapsed}, {kbRuleDone},
		},
		DocLayers: [][]string{
			{kbRuleMentions, kbRuleCommentMentions}, {kbRuleAuthored}, {kbRuleViewed},
		},
		ChatRules: map[string]kbChatRule{
			kbRuleMentions:   {Enabled: true, IncludeAll: true},
			kbRuleMine:       {Enabled: true, Context: kbMineContextDefault},
			kbRuleDM:         {Enabled: true},
			kbRuleGroup:      {Enabled: false},
			kbRuleBot:        {Enabled: false},
			kbRuleOfficial:   {Enabled: false},
			kbRuleMuted:      {Enabled: false},
			kbRuleTopicGroup: {Enabled: false},
			kbRuleCollapsed:  {Enabled: false},
			kbRuleDone:       {Enabled: false},
		},
		DocRules: map[string]kbDocRule{
			kbRuleMentions:        {Enabled: true},
			kbRuleCommentMentions: {Enabled: true},
			kbRuleAuthored:        {Enabled: true},
			kbRuleViewed:          {Enabled: true},
		},
		Overrides: []kbOverride{},
		Retention: kbRetention{TextDays: kbDefaultTextDays, AttachmentDays: kbDefaultAttachmentDays},
	}
}

func loadKBRules(db *sql.DB) (kbRules, error) {
	rules := defaultKBRules()
	raw, err := kbKVString(db, kbRulesKey)
	if err != nil {
		return rules, err
	}
	if strings.TrimSpace(raw) == "" {
		return rules, nil
	}
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return defaultKBRules(), fmt.Errorf("load knowledge-base rules: %w", err)
	}
	if rules.ChatRules == nil || rules.DocRules == nil || len(rules.ChatLayers) == 0 || len(rules.DocLayers) == 0 {
		return defaultKBRules(), fmt.Errorf("knowledge-base rules are missing layers or rules")
	}
	rules.addTopicGroupRule()
	if rules.Retention.TextDays <= 0 {
		rules.Retention.TextDays = kbDefaultTextDays
	}
	if rules.Retention.AttachmentDays <= 0 {
		rules.Retention.AttachmentDays = kbDefaultAttachmentDays
	}
	return rules, nil
}

// addTopicGroupRule inserts the new layer between the two legacy anchors
// even when their priority was reversed. Existing layers keep their order.
func (r *kbRules) addTopicGroupRule() {
	index := len(r.ChatLayers)
	for i, layer := range r.ChatLayers {
		if slices.Contains(layer, kbRuleTopicGroup) {
			return
		}
		if index == len(r.ChatLayers) && (slices.Contains(layer, kbRuleMuted) || slices.Contains(layer, kbRuleCollapsed)) {
			index = i + 1
		}
	}
	r.ChatLayers = slices.Insert(r.ChatLayers, index, []string{kbRuleTopicGroup})
}

func kbKVString(db *sql.DB, key string) (string, error) {
	var raw string
	switch err := db.QueryRow(`SELECT v FROM kv WHERE k=?`, key).Scan(&raw); err {
	case nil:
		return raw, nil
	case sql.ErrNoRows:
		return "", nil
	default:
		return "", err
	}
}

func kbPutKV(db kbTxExecer, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, key, string(b))
	return err
}

// kbSettingsUpdate is the JSON payload accepted by POST /api/super/kb/settings.
// Optional pipeline switches use *bool so saving settings from a UI form that
// omits them preserves their persisted values instead of resetting them to false.
type kbSettingsUpdate struct {
	Enabled              bool  `json:"enabled"`
	Version              int64 `json:"version"`
	AutoFade             bool  `json:"auto_fade"`
	AutoDedupe           *bool `json:"auto_dedupe"`
	BackfillHiddenTopics *bool `json:"backfill_hidden_topics"`
	BackfillDistill      *bool `json:"backfill_distill"`
	LegacyExtract        *bool `json:"legacy_extract"`
}

// saveSettingsUpdate validates, merges omitted optional switches from the
// current settings document, persists and publishes the result inside one
// engine-lock critical section.
func (e *kbEngine) saveSettingsUpdate(enabled bool, in *kbSettingsUpdate, toggleBlocked error, persist func(kbSettings) error) (kbSettings, bool, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	current := e.settings
	if in != nil && in.Version != current.Version {
		return current, false, false, errKBSettingsConflict
	}
	toggled := current.Enabled != enabled
	if toggled && toggleBlocked != nil {
		return current, false, false, toggleBlocked
	}
	if !toggled && in == nil {
		return current, false, false, nil
	}
	next := current
	next.Enabled = enabled
	next.Version++
	if in != nil {
		next.AutoFade = in.AutoFade
		if in.AutoDedupe != nil {
			next.AutoDedupe = *in.AutoDedupe
		}
		if in.BackfillHiddenTopics != nil {
			next.BackfillHiddenTopics = *in.BackfillHiddenTopics
		}
		if in.BackfillDistill != nil {
			next.BackfillDistill = *in.BackfillDistill
		}
		if in.LegacyExtract != nil {
			next.LegacyExtract = *in.LegacyExtract
		}
	}
	if !toggled {
		persist = nil
	}
	return e.commitSettingsLocked(next, persist)
}

// saveSettings validates, persists and publishes one settings document inside
// a single engine-lock critical section. Holding the lock across the version
// check, DB write and memory publish means two requests carrying the same
// version can never both succeed, and the in-memory document can never diverge
// from the database. The DB write is a local SQLite statement with no network
// or model call, so keeping the lock is cheap. The model selection is owned by
// the dedicated model card and is merged from the current document instead of
// being silently cleared.
func (e *kbEngine) saveSettings(in kbSettings) (saved kbSettings, turningOn, turningOff bool, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	current := e.settings
	if in.Version != current.Version {
		return current, false, false, errKBSettingsConflict
	}
	next := in
	next.Version = current.Version + 1
	next.ProviderID = current.ProviderID
	next.Model = current.Model
	next.Machine = current.Machine
	return e.commitSettingsLocked(next, nil)
}

func (e *kbEngine) commitSettingsLocked(next kbSettings, persist func(kbSettings) error) (saved kbSettings, turningOn, turningOff bool, err error) {
	current := e.settings
	if persist != nil {
		err = persist(next)
	} else {
		err = kbPutKV(e.db, kbSettingsKey, next)
	}
	if err != nil {
		return current, false, false, err
	}
	turningOn = next.Enabled && !e.settings.Enabled
	turningOff = !next.Enabled && e.settings.Enabled
	e.settings = next
	if turningOff && e.cancelModel != nil {
		e.cancelModel()
	}
	return next, turningOn, turningOff, nil
}

// saveRules validates, persists and publishes one rules document inside one
// engine-lock critical section, so same-version concurrent saves cannot both
// win.
func (e *kbEngine) saveRules(next kbRules) (kbRules, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if next.Version != e.rules.Version {
		return e.rules, errKBRulesConflict
	}
	next.Version = e.rules.Version + 1
	tx, err := e.db.Begin()
	if err != nil {
		return kbRules{}, err
	}
	defer tx.Rollback()
	if err := kbPutKV(tx, kbRulesKey, next); err != nil {
		return kbRules{}, err
	}
	// A closed install has no job table. A previously enabled install must
	// reconsider eligibility on the next run, even if rules changed while off.
	var jobsExist bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='kb_jobs')`).Scan(&jobsExist); err != nil {
		return kbRules{}, err
	}
	if jobsExist {
		if _, err := tx.Exec(`DELETE FROM kb_jobs WHERE status=?`, kbJobSkipped); err != nil {
			return kbRules{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return kbRules{}, err
	}
	e.rules = next
	if e.cancelModel != nil {
		e.cancelModel()
	}
	return next, nil
}
