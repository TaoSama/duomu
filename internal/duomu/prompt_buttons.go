package duomu

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	promptButtonsConfigVersion   = 1
	promptButtonsDefaultsVersion = 4
	promptButtonsExportFormat    = "duomu-prompt-buttons"
	promptButtonsConfigFilename  = "prompt-buttons.json"
	maxCustomPromptButtons       = 32
	maxPromptButtonLabelRunes    = 60
	maxPromptButtonPromptRunes   = 4000
	maxPromptButtonFields        = 16
	maxPromptButtonFieldOptions  = 20
	maxPromptButtonImportBytes   = 1 << 20 // 1 MiB
	promptPreviewEngineRouter    = ""
	promptPreviewEngineForceRtr  = "router"
	promptPreviewEngineAuto      = "auto"
	promptPreviewEngineSmall     = "small-model"
	promptPreviewMaxTokens       = 2048
	promptPreviewSmallModelTO    = 45 * time.Second
)

// promptButtonsCaller is what alerts call the shortcut buttons.
const promptButtonsCaller = "快捷按钮预览"

// promptPreviewSmallModelBudget is the internal wall-clock budget for small-model
// prompt preview calls (overridable in unit tests to avoid sleeping 45s).
var promptPreviewSmallModelBudget = promptPreviewSmallModelTO

func normalizePreviewEngine(v string) (string, bool) {
	switch strings.TrimSpace(v) {
	case promptPreviewEngineRouter, promptPreviewEngineForceRtr:
		return promptPreviewEngineRouter, true
	case promptPreviewEngineAuto:
		return promptPreviewEngineAuto, true
	case promptPreviewEngineSmall:
		return promptPreviewEngineSmall, true
	default:
		return "", false
	}
}

var (
	promptButtonIconRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	promptButtonIDRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	promptButtonTokenRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
)

// PromptButtonField defines one optional or structured fill-in parameter for a
// prompt button placeholder ({{?Name}}).
type PromptButtonField struct {
	Name     string   `json:"name"`
	Type     string   `json:"type,omitempty"` // text | textarea | select
	Options  []string `json:"options,omitempty"`
	Default  string   `json:"default,omitempty"`
	Optional bool     `json:"optional,omitempty"`
}

// PromptButtonMounts controls every surface where a prompt button appears.
type PromptButtonMounts struct {
	Dock         string   `json:"dock,omitempty"`          // "" | "none" | "top" | "tools" | "left" | "right" | "finder"
	SessionScope string   `json:"session_scope,omitempty"` // "" | "main" | "single" | "dev" | "aside" | "inbox"
	Message      bool     `json:"message,omitempty"`
	Selection    bool     `json:"selection,omitempty"`
	SelectionIn  []string `json:"selection_in,omitempty"` // chat | doc | file | inbox
	Code         bool     `json:"code,omitempty"`
	Inbox        string   `json:"inbox,omitempty"` // "" | "ai" | "duomu" | "github"
}

// PromptButtonConfig is one stored or merged shortcut button definition.
// Built-in overrides carry a non-empty BuiltinID and do not count toward the
// 32-item custom button cap.
type PromptButtonConfig struct {
	ID            string              `json:"id"`
	BuiltinID     string              `json:"builtin_id,omitempty"`
	StarterID     string              `json:"starter_id,omitempty"`
	Enabled       bool                `json:"enabled"`
	Rank          int                 `json:"rank"`
	Label         string              `json:"label"`
	LabelEn       string              `json:"label_en,omitempty"`
	ShowLabel     bool                `json:"show_label,omitempty"`
	Prompt        string              `json:"prompt"`
	PromptSingle  string              `json:"prompt_single,omitempty"`
	Icon          string              `json:"icon"`
	Tone          string              `json:"tone"`                     // analysis | language | review | error
	Mode          string              `json:"mode"`                     // draft | fill | preview | send
	InputSource   string              `json:"input_source,omitempty"`   // "" | "draft" | "latest" (for dock preview)
	InboxMode     string              `json:"inbox_mode,omitempty"`     // "" | "draft" | "preview" (per-surface override for inbox)
	ConfirmTarget string              `json:"confirm_target,omitempty"` // "" | "lark" | "lark-gif"
	Mounts        PromptButtonMounts  `json:"mounts"`
	When          string              `json:"when,omitempty"` // "" | "error" | "hook" | "working" | "done"
	Match         string              `json:"match,omitempty"`
	Follow        string              `json:"follow,omitempty"`
	Fields        []PromptButtonField `json:"fields,omitempty"`
	Modified      bool                `json:"modified,omitempty"`
	Builtin       bool                `json:"builtin,omitempty"`
}

// PromptButtonsConfig is the persisted configuration written atomically to
// disk at ~/.duomu/prompt-buttons.json.
type PromptButtonsConfig struct {
	Version           int                  `json:"version"`
	DefaultsVersion   int                  `json:"defaults_version,omitempty"`
	Revision          uint64               `json:"revision"`
	PreviewEngine     string               `json:"preview_engine,omitempty"`      // "" (router) | "small-model"
	PreviewProviderID string               `json:"preview_provider_id,omitempty"` // optional small-model provider id
	PreviewModel      string               `json:"preview_model,omitempty"`       // optional model name on provider
	DefaultsEnabled   *bool                `json:"defaults_enabled,omitempty"`
	Items             []PromptButtonConfig `json:"items,omitempty"`
}

// promptButtonsImportPayload is the strict schema accepted by action="import".
type promptButtonsImportPayload struct {
	Format            string                `json:"format"`
	Version           int                   `json:"version"`
	DefaultsVersion   int                   `json:"defaults_version,omitempty"`
	PreviewEngine     string                `json:"preview_engine,omitempty"`
	PreviewProviderID string                `json:"preview_provider_id,omitempty"`
	PreviewModel      string                `json:"preview_model,omitempty"`
	DefaultsEnabled   *bool                 `json:"defaults_enabled,omitempty"`
	Items             *[]PromptButtonConfig `json:"items"`
}

type promptButtonsPreviewPrefs struct {
	PreviewEngine     string
	PreviewProviderID string
	PreviewModel      string
}

// PromptButtonStarter describes one second-layer Pro template that users can
// add on demand without cluttering the out-of-the-box defaults.
type PromptButtonStarter struct {
	ID         string             `json:"id"`
	Category   string             `json:"category"`
	CategoryEn string             `json:"category_en"`
	Summary    string             `json:"summary"`
	SummaryEn  string             `json:"summary_en"`
	Added      bool               `json:"added,omitempty"`
	Template   PromptButtonConfig `json:"template"`
}

// PromptPreviewProviderOption is a non-secret summary of a configured
// small-model provider selectable for prompt previews.
type PromptPreviewProviderOption struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	DefaultModel string   `json:"default_model,omitempty"`
	Models       []string `json:"models,omitempty"`
	HasAPIKey    bool     `json:"has_api_key"`
}

// PromptPreviewStatus reports whether small-model preview is ready or will
// safely fall back to the Router model.
type PromptPreviewStatus struct {
	SmallModelEnabled bool                          `json:"small_model_enabled"`
	ActiveEngine      string                        `json:"active_engine"` // "router" | "small-model"
	FallbackReason    string                        `json:"fallback_reason,omitempty"`
	Providers         []PromptPreviewProviderOption `json:"providers"`
}

// PromptButtonsView is the API response for GET/POST /api/prompt-buttons.
type PromptButtonsView struct {
	Version           int                   `json:"version"`
	Revision          uint64                `json:"revision"`
	Enabled           bool                  `json:"enabled"`
	PreviewEngine     string                `json:"preview_engine"`
	PreviewProviderID string                `json:"preview_provider_id,omitempty"`
	PreviewModel      string                `json:"preview_model,omitempty"`
	DefaultsEnabled   bool                  `json:"defaults_enabled"`
	LoadError         string                `json:"load_error,omitempty"`
	Items             []PromptButtonConfig  `json:"items"`
	Defaults          []PromptButtonConfig  `json:"defaults"`
	Starters          []PromptButtonStarter `json:"starters"`
	PreviewStatus     PromptPreviewStatus   `json:"preview_status"`
	CustomCount       int                   `json:"custom_count"`
	CustomLimit       int                   `json:"custom_limit"`
}

type promptButtonsState struct {
	loaded  bool
	loadErr string
	cfg     PromptButtonsConfig
}

const promptPlanMarker = "<!-- duomu:plan.ready -->"

var retiredBuiltinPromptButtons = map[string]bool{
	"reply": true,
}

type legacyBuiltinDefault struct {
	rank int
	mode string
}

var legacyBuiltinDefaults = map[string]legacyBuiltinDefault{
	"continue":  {rank: 5, mode: "draft"},
	"plan":      {rank: 10},
	"summary":   {rank: 20, mode: "draft"},
	"diff":      {rank: 30},
	"debug":     {rank: 40},
	"plain":     {rank: 50},
	"explain":   {rank: 55},
	"translate": {rank: 60},
	"compare":   {rank: 70},
	"review":    {rank: 80},
	"start":     {rank: 90},
	"edit":      {rank: 110, mode: "fill"},
	"code":      {rank: 120},
	"tasks":     {rank: 140},
	"pr":        {rank: 150},
}

const legacyDefaultEditPrompt = "请只针对引用的这一段进行修改，要求：{{?修改要求}}。\n" +
	"注意：\n" +
	"1. 严格保持其余上下文和风格不变，不要顺手重构未提及的部分；\n" +
	"2. 修改后简要说明改了哪里以及为什么这样改。"

// The summary prompts shipped before defaults version 3, and the main chat one
// shipped with version 3.
const (
	legacyDefaultSummaryPrompt = "请仅依据当前主会话已有记录和已验证结果，用 Duomu 富文本块做一次「多件事并行」进展汇报（今天做了什么、进展如何、什么在排队、有什么卡点），不同事项不要混成一段：\n" +
		"1. 顶部用 `kpi` 代码块（每行 `指标名 | 数值 | 简短说明`）列出 4 项核心概览：卡点/待拍板、进行中、排队中、已完成；\n" +
		"2. 若有卡点、异常或待我拍板项，紧接着用 `> [!WARNING]` 高亮块置顶说明需要我决定什么（只放简短行内文字，无卡点则省略）；\n" +
		"3. 用 Markdown 表格按事项（或话题/Worker）分条列出进行中与排队中的事项：事项、状态、最新已验证进展或产物、下一步；\n" +
		"4. 已完成或次要明细收进折叠块（按 Duomu 协议逐行书写：`<details>` 独占一行，紧接下一行写 `<summary>已完成与支撑明细</summary>` 且中间无空行，正文写 Markdown，最后 `</details>` 独占一行），结论与待我动作留在折叠外；\n" +
		"5. 严格只用 Duomu 真实支持的富文本语法（`kpi`、callout、Markdown 表格、`<details>`、`==重点==`），缺少证据的标为「待确认」，保留准确的项目/模块/Worker 名称；只在本会话回复，不要改动文件或对外发送。"
	legacyDefaultSummaryPromptSingle = "请聚焦当前会话这「一件事」，仅依据已有上下文和已验证结果，用 Duomu 富文本块做一次简明收口总结（若当前环境不支持富文本块，自动改用紧凑 Markdown 表格与列表）：\n" +
		"1. 首行一句话对齐当前目标与最新结论（关键结果可用 `==高亮==` 标出）；\n" +
		"2. 用 `kpi` 代码块（2–4 行，格式 `指标名 | 数值 | 说明`）展示核心量化进度（如已完成步骤、改动文件数、验证通过情况、阻塞项）；\n" +
		"3. 用 `timeline` 代码块（每行 `done|running|failed|pending | 步骤说明`）按顺序列出这件事做到哪一步、哪步在跑、哪步卡住；\n" +
		"4. 若有卡点、遗留风险或待我拍板项，用 `> [!WARNING]` 块直给问题与建议选项（无则省略）；\n" +
		"5. 改动文件清单、验证命令输出等细节收进折叠块（按 Duomu 协议逐行书写：`<details>` 独占一行，紧接下一行写 `<summary>验证与改动明细</summary>` 且中间无空行，正文写 Markdown，最后 `</details>` 独占一行），最后用 `- [ ]` 列出紧接着的 1–2 个具体下一步；\n" +
		"6. 缺少证据的内容标为「待确认」，保留准确的代码/模块/命令名；只读回复，不要改动文件。"
	v3DefaultSummaryPrompt = "请告诉我，我交代的事现在都怎么样了。先拿未完成的请求和任务清单，跟最近对话逐条对一遍，再写：\n" +
		"1. 我提过的每件事单独一行，用我当时的叫法；为它做的评审、合入、发版并进这一行，不同的事不要合并。没交付的一件都不能漏。\n" +
		"2. 先写等我的，再写没交付的，最后写近一天刚能用的。等我的分两种：要我定的，只列我还没答的决定，过期没答的也算；要我动手的，写清做什么。都没有就直说没有。我答过、忽略或设了免扰的决定，整份都别再提，忽略和免扰以任务清单的标记为准。\n" +
		"3. 每行先说结果：能用了、做好等上线、在做，还是卡住；再说什么时候能用，没依据就只写「时间未定」，不要估。上线了还没验证的要写明。\n" +
		"4. 我多半在手机上看：用短句列表，不用宽表格，不写会话名、版本号和内部步骤。事情多就把次要的收进折叠，里面照样一件一行，标题写明几件：`<details>` 独占一行，下一行紧接 `<summary>另有 N 件</summary>`，正文之后 `</details>` 独占一行。\n" +
		"只读，只在这里回复，不改文件，不对外发送。"
)

func isLegacyDefaultEditFields(fields []PromptButtonField) bool {
	if len(fields) == 0 {
		return true
	}
	return len(fields) == 1 &&
		fields[0].Name == "修改要求" &&
		(fields[0].Type == "" || fields[0].Type == "text") &&
		!fields[0].Optional &&
		fields[0].Default == "" &&
		len(fields[0].Options) == 0
}

func promptButtonMatchesLegacyDefaultContent(ov, def PromptButtonConfig, legacy legacyBuiltinDefault) bool {
	cmpOv := clonePromptButton(ov)
	cmpOv.Enabled = def.Enabled
	cmpOv.Rank = def.Rank
	cmpOv.Prompt = strings.TrimSpace(cmpOv.Prompt)
	cmpOv.PromptSingle = strings.TrimSpace(cmpOv.PromptSingle)
	if cmpOv.PromptSingle == "" && def.PromptSingle != "" {
		cmpOv.PromptSingle = def.PromptSingle
	}
	if cmpOv.Mounts.Inbox == "reply" {
		cmpOv.Mounts.Inbox = "ai"
	}

	want := clonePromptButton(def)
	if legacy.mode != "" {
		want.Mode = legacy.mode
	}
	if def.BuiltinID == "edit" {
		want.Prompt = legacyDefaultEditPrompt
		if isLegacyDefaultEditFields(cmpOv.Fields) {
			cmpOv.Fields = nil
			want.Fields = nil
		}
	}
	return promptButtonsEqualContent(cmpOv, want)
}

// refreshLegacySummaryPrompts replaces stored summary prompts that are still the
// old default. Toggling or reordering a built-in stores its whole definition,
// which would otherwise pin the old text. Edited prompts stay as they are.
func refreshLegacySummaryPrompts(items []PromptButtonConfig, version int) {
	defaults := defaultPromptButtons()
	def := defaults[slices.IndexFunc(defaults, func(d PromptButtonConfig) bool { return d.BuiltinID == "summary" })]
	for i := range items {
		it := &items[i]
		if strings.TrimSpace(it.BuiltinID) != "summary" {
			continue
		}
		prompt := strings.TrimSpace(it.Prompt)
		if version < 4 && prompt == v3DefaultSummaryPrompt || version < 3 && prompt == legacyDefaultSummaryPrompt {
			it.Prompt = def.Prompt
		}
		if version < 3 && strings.TrimSpace(it.PromptSingle) == legacyDefaultSummaryPromptSingle {
			it.PromptSingle = def.PromptSingle
		}
	}
}

// migratePromptButtonsConfig upgrades stored configs once. Configs before
// version 4 get the new default summary prompts; only those before version 2 go
// through the rank and mode migration, so user reorders and explicit mode edits
// (e.g. summary at rank=20 with mode="draft") made since are never altered.
func migratePromptButtonsConfig(cfg PromptButtonsConfig) PromptButtonsConfig {
	out := clonePromptButtonsConfig(cfg)
	refreshLegacySummaryPrompts(out.Items, out.DefaultsVersion)
	if out.DefaultsVersion >= 2 {
		out.DefaultsVersion = max(out.DefaultsVersion, promptButtonsDefaultsVersion)
		if len(out.Items) > 0 {
			out.Items = slices.DeleteFunc(out.Items, func(it PromptButtonConfig) bool {
				return retiredBuiltinPromptButtons[strings.TrimSpace(it.BuiltinID)]
			})
		}
		return out
	}

	defaults := defaultPromptButtons()
	defaultsOn := out.DefaultsEnabled == nil || *out.DefaultsEnabled
	defByID := make(map[string]PromptButtonConfig, len(defaults))
	for _, d := range defaults {
		defByID[d.BuiltinID] = d
	}

	overrideByBuiltin := make(map[string]PromptButtonConfig, len(defaults))
	var custom []PromptButtonConfig
	for _, item := range out.Items {
		bid := strings.TrimSpace(item.BuiltinID)
		if bid != "" {
			if retiredBuiltinPromptButtons[bid] {
				continue
			}
			if _, ok := defByID[bid]; ok {
				overrideByBuiltin[bid] = item
			}
			continue
		}
		custom = append(custom, item)
	}

	// Any non-identity reorder in legacy v0/v1 moves at least one built-in to a
	// rank that matches neither its legacy default rank nor its new v2 default rank.
	hasLegacyReorder := false
	for bid, ov := range overrideByBuiltin {
		def := defByID[bid]
		legacy, ok := legacyBuiltinDefaults[bid]
		if !ok || ov.Rank <= 0 {
			continue
		}
		if ov.Rank != legacy.rank && ov.Rank != def.Rank {
			hasLegacyReorder = true
			break
		}
	}

	// Migrate untouched legacy built-in content/mode (edit, continue, summary).
	for bid, ov := range overrideByBuiltin {
		def := defByID[bid]
		legacy, hasLegacy := legacyBuiltinDefaults[bid]
		if bid == "edit" &&
			strings.TrimSpace(ov.Prompt) == legacyDefaultEditPrompt &&
			ov.Mode == "fill" &&
			isLegacyDefaultEditFields(ov.Fields) {
			ov.Prompt = def.Prompt
			ov.Mode = def.Mode
			ov.Fields = nil
		}
		if hasLegacy && legacy.mode != "" && ov.Mode == legacy.mode &&
			promptButtonMatchesLegacyDefaultContent(ov, def, legacy) {
			ov.Mode = def.Mode
		}
		overrideByBuiltin[bid] = ov
	}

	nextItems := make([]PromptButtonConfig, 0, len(overrideByBuiltin)+len(custom))
	if !hasLegacyReorder {
		for _, def := range defaults {
			ov, ok := overrideByBuiltin[def.BuiltinID]
			if !ok {
				continue
			}
			if legacy, hasLegacy := legacyBuiltinDefaults[def.BuiltinID]; hasLegacy && (ov.Rank == 0 || ov.Rank == legacy.rank) {
				ov.Rank = def.Rank
			}
			nextItems = append(nextItems, ov)
		}
	} else {
		type legacyEntry struct {
			def      PromptButtonConfig
			ov       PromptButtonConfig
			hasOv    bool
			sortRank int
		}
		entries := make([]legacyEntry, 0, len(defaults))
		for _, def := range defaults {
			ov, hasOv := overrideByBuiltin[def.BuiltinID]
			sortRank := def.Rank
			if legacy, ok := legacyBuiltinDefaults[def.BuiltinID]; ok {
				sortRank = legacy.rank
			}
			if hasOv && ov.Rank > 0 {
				sortRank = ov.Rank
			}
			entries = append(entries, legacyEntry{
				def:      def,
				ov:       ov,
				hasOv:    hasOv,
				sortRank: sortRank,
			})
		}
		slices.SortStableFunc(entries, func(a, b legacyEntry) int {
			if a.sortRank != b.sortRank {
				if a.sortRank < b.sortRank {
					return -1
				}
				return 1
			}
			return strings.Compare(a.def.BuiltinID, b.def.BuiltinID)
		})
		for i, e := range entries {
			newRank := (i + 1) * 10
			var item PromptButtonConfig
			if e.hasOv {
				item = e.ov
			} else {
				item = clonePromptButton(e.def)
				if !defaultsOn {
					item.Enabled = false
				}
			}
			item.ID = e.def.BuiltinID
			item.BuiltinID = e.def.BuiltinID
			item.Builtin = true
			item.Rank = newRank
			if !e.hasOv && newRank == e.def.Rank {
				continue
			}
			nextItems = append(nextItems, item)
		}
	}
	nextItems = append(nextItems, custom...)
	out.Items = nextItems
	out.DefaultsVersion = promptButtonsDefaultsVersion
	return out
}

func isComposerDock(dock string) bool {
	switch dock {
	case "top", "tools", "left", "right":
		return true
	default:
		return false
	}
}

func defaultPromptButtons() []PromptButtonConfig {
	out := []PromptButtonConfig{
		{
			ID:      "continue",
			Label:   "是的，继续",
			LabelEn: "Yes, continue",
			Prompt:  "是的，继续",
			Icon:    "play",
			Tone:    "analysis",
			Mode:    "send",
			Mounts:  PromptButtonMounts{Dock: "top"},
		},
		{
			ID:      "plan",
			Label:   "拆方案",
			LabelEn: "Break down a plan",
			Prompt: "请围绕「{{?目标}}」先做只读调研并给出可落地的分步方案：\n" +
				"1. 明确核心目标、边界和关键假设（信息不足先向我确认）；\n" +
				"2. 拆成可独立验收的小步骤，标清先后依赖、风险点和每步的验收标准；\n" +
				"3. 仅给方案，先不要改文件或直接开工，等我确认后再执行。\n" +
				"补充范围或约束（如有）：{{?范围或约束}}\n" +
				"4. 可供我确认开工的完整方案，请在末尾单独一行加上 " + promptPlanMarker + "。",
			Icon:   "layers",
			Tone:   "analysis",
			Mode:   "fill",
			Mounts: PromptButtonMounts{Dock: "top", SessionScope: "main"},
			Follow: "plan.ready",
			Fields: []PromptButtonField{
				{Name: "目标", Type: "text"},
				{Name: "范围或约束", Type: "textarea", Optional: true},
			},
		},
		{
			ID:      "summary",
			Label:   "总结进展",
			LabelEn: "Summarize progress",
			Prompt: "请告诉我，我交代的事现在都怎么样了。先拿未完成的请求和任务清单，跟最近对话逐条对一遍，再在这里回复，手机上一屏左右，篇幅主要留给重点和进展。\n" +
				"开头一句话说结论；真出了故障，或有事今天就到期，也在这句里说。\n" +
				"接着用一个 `kpi` 代码块放四个数，依次是卡点/待拍板、进行中、排队中、已完成，每行严格写成 `名称 | 几件 | 半句说明`。照清单数，一件事只算进一格，没有就写 0 件，数不准的在说明里写明。卡点/待拍板的说明写成「几件等你，几件卡住」。卡住是指要等别人批准、等额度这类外部条件才能往下走，在评审、等上线或到点再看的不算。已完成只算今天做完的，也按事情数，同一件事的几条请求算一件。\n" +
				"再用一个 `timeline` 代码块写进展，三到五行，先写做完的，再写在做的，最后写接下来几点有什么。同类的事并成一行，每行只讲一个重点，说清现在能用上什么或走到哪一步，不要罗列事名。每行严格写成 `状态 | 一句短话`，状态只用 done、running、pending。两个代码块的文字里都不用竖线和 Markdown。\n" +
				"最后用 `> [!WARNING] 等你和卡住的` 提示块，最多两行，不再报数：一行点名等我的，只点急的和要我拍板的，其余用「另有几件」带过；一行点名卡住的、各卡在哪。不写代价、建议和背景。没有的那行不写，都没有就省掉整块。\n" +
				"我答过、忽略或设了免扰的不提，以任务清单的标记为准。用我当时的叫法，不写会话名、版本号和内部步骤，不放链接；没依据的时间不写，上线了没验证的别说成能用了。\n" +
				"只读，不改文件，不对外发送。",
			PromptSingle: "请告诉我，这个会话里我交代的事现在怎么样了。先把我提过的要求逐条对一遍，再写：\n" +
				"1. 第一句先说结果：能用了、做好等上线、在做，还是卡住；再说什么时候能用，没依据就只写「时间未定」，不要估。需要我做什么才写，没验证的要写明。\n" +
				"2. 还没做到的要求每条一行，用我当时的叫法，一条都不能漏；已做到的简短带过。\n" +
				"3. 要我定的只列我还没答、也没忽略的，附上你的建议；没有就直说没有。\n" +
				"4. 我多半在手机上看：用短句和列表，事情简单就几句话说完，不凑数字和表格。文件、命令等细节只留我用得上的，放在最后。\n" +
				"只读，不改文件，不对外发送。",
			Icon:   "layout-list",
			Tone:   "analysis",
			Mode:   "send",
			Mounts: PromptButtonMounts{Dock: "top"},
			Follow: "brief.ready",
		},
		{
			ID:      "diff",
			Label:   "看改动风险",
			LabelEn: "Review change risks",
			Prompt: "请只读检查当前工作区的未提交改动（git status / git diff），输出一份简短审查摘要：\n" +
				"1. 按模块概括核心改动意图；\n" +
				"2. 按严重程度列出潜在 Bug、边界漏处理、破坏性变更或遗漏清理项（附 file:line）；\n" +
				"3. 给出提交前最值得跑的最小验证命令。\n" +
				"严禁修改任何文件、暂存或执行 commit/push。",
			Icon:   "file-diff",
			Tone:   "review",
			Mode:   "draft",
			Mounts: PromptButtonMounts{Dock: "top", SessionScope: "dev"},
		},
		{
			ID:      "debug",
			Label:   "排查失败",
			LabelEn: "Investigate failure",
			Prompt: "请只读分析刚才任务失败的根因：\n" +
				"1. 定位第一条关键报错和直接证据（错误码、状态字段、日志行或命令输出）；\n" +
				"2. 按可能性从高到低列出 1–3 个原因，并给出风险最低的最小验证步骤；\n" +
				"3. 先不要修改文件，也不要自动重试，等我确认排查方向。",
			Icon:   "bug",
			Tone:   "error",
			Mode:   "draft",
			Mounts: PromptButtonMounts{Dock: "top"},
			When:   "error",
		},
		{
			ID:      "plain",
			Label:   "大白话重讲",
			LabelEn: "Explain in plain language",
			Prompt: "请把这条回复用好懂、直接的大白话重新讲一遍：\n" +
				"1. 先用 1–2 句话说清核心结论和对我的直接影响；\n" +
				"2. 去掉官腔套话、自造黑话和冗长日志堆砌，分条讲清来龙去脉；\n" +
				"3. 必须保留并复用产品功能名、界面按钮文案以及代码仓库里真实存在的模块/字段/命令名，不要为了通俗把准确概念改名说歪；遇到生僻机制用「原名词 + 一句话直白解释或类比」说明；\n" +
				"4. 保留关键数字、路径与限制条件，尽量控制在 250 字以内。",
			Icon:   "lightbulb",
			Tone:   "language",
			Mode:   "preview",
			Mounts: PromptButtonMounts{Dock: "none", Message: true},
		},
		{
			ID:      "explain",
			Label:   "解释这段",
			LabelEn: "Explain selection",
			Prompt: "请结合技术或业务语境，用清晰直白的语言解释选中的这段内容：\n" +
				"1. 先说清它核心在表达什么、起什么作用；\n" +
				"2. 保留并复用准确的产品功能名、代码模块/字段/命令名，对生僻概念顺手用一句话解释；\n" +
				"3. 举一个贴近实际的简短例子帮助理解。\n" +
				"只依据选中内容作答，不要延伸改写原文。",
			Icon:   "book-open",
			Tone:   "language",
			Mode:   "preview",
			Mounts: PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "doc", "file", "inbox"}},
		},
		{
			ID:      "translate",
			Label:   "翻译",
			LabelEn: "Translate",
			Prompt: "请直接翻译这段内容（自动判定语言：原文以中文为主则译为自然地道的英文；原文以英文或其他外语为主则译为自然准确的简体中文）：\n" +
				"1. 准确传达原意、语气和原有段落/列表结构，不添油加醋、不擅自省略；\n" +
				"2. 代码块、行内代码、CLI 命令、文件路径、URL、API/字段名、产品功能名与业内通用专有名词一律保留原文，不要硬翻；\n" +
				"3. 只输出可直接使用的译文正文，不要加开场白或额外解释。",
			Icon:   "languages",
			Tone:   "language",
			Mode:   "preview",
			Mounts: PromptButtonMounts{Dock: "none", Message: true, Selection: true, SelectionIn: []string{"chat", "doc", "file", "inbox"}},
		},
		{
			ID:      "compare",
			Label:   "对比方案",
			LabelEn: "Compare options",
			Prompt: "请基于目标消息或选中内容中提到的多个备选方案，在独立预览中整理一份 Duomu 原生 RichText 对比方案（只分析，不要修改文件）：\n" +
				"1. 用标准 Markdown 表格做横向对比：维度（核心思路、适用场景、实现成本、主要风险、可逆性/维护成本）作为行，各方案作为列，结论直给、短句对齐；\n" +
				"2. 紧接着用 `> [!TIP]` 高亮块给出明确推荐结论（说明首选哪个、理由和唯一前提条件）；\n" +
				"3. 若有隐含假设、待确认信息或边界权衡，用折叠块收起细节（按 Duomu 协议逐行书写：`<details>` 独占一行，紧接下一行写 `<summary>假设与权衡明细</summary>` 且中间无空行，正文写 Markdown，最后 `</details>` 独占一行）；\n" +
				"4. 缺少依据的单元格标为「待确认」，不要脑补未提及的数据。",
			Icon:   "arrow-left-right",
			Tone:   "review",
			Mode:   "preview",
			Mounts: PromptButtonMounts{Dock: "none", Message: true, Selection: true, SelectionIn: []string{"chat", "doc", "file", "inbox"}},
		},
		{
			ID:      "review",
			Label:   "挑刺复核",
			LabelEn: "Critique the answer",
			Prompt: "请站在挑刺评审的角度复核刚才这条回复：\n" +
				"1. 找出最可能出错的边界条件、反例或漏考虑的场景；\n" +
				"2. 标出哪些结论缺少直接证据或只是未经验证的假设；\n" +
				"3. 给出按风险排序的最小补充验证项。\n" +
				"只做复核，不要直接修改文件。",
			Icon:   "shield-check",
			Tone:   "review",
			Mode:   "draft",
			Mounts: PromptButtonMounts{Dock: "none", Message: true},
		},
		{
			ID:      "start",
			Label:   "按此开工",
			LabelEn: "Start from this plan",
			Prompt: "确认按这份方案开始执行：\n" +
				"1. 严格按方案步骤推进，涉及未列出的大改动前先向我确认；\n" +
				"2. 每完成一个关键里程碑附上可复现的验证结果；\n" +
				"3. 全部完成后汇总改动清单、验证证据和剩余风险。",
			Icon:   "play",
			Tone:   "analysis",
			Mode:   "draft",
			Mounts: PromptButtonMounts{Dock: "none", Message: true},
			When:   "hook",
			Match:  "plan.ready",
		},
		{
			ID:      "edit",
			Label:   "只改这一段",
			LabelEn: "Edit only this passage",
			Prompt:  "只改这一段",
			Icon:    "pen-line",
			Tone:    "language",
			Mode:    "draft",
			Mounts:  PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "file"}},
		},
		{
			ID:      "code",
			Label:   "查代码与命令风险",
			LabelEn: "Review code and command risks",
			Prompt: "请只读检查这段代码或命令的潜在风险：\n" +
				"1. 若是程序代码：按影响高低列出可能的 Bug、边界/空值/并发漏处理与性能隐患；\n" +
				"2. 若是 Shell / Git / SQL 命令：明确指出执行后会改哪些状态、是否存在不可逆或破坏性副作用（如删除、覆盖、强推、全表改动），以及更安全的只读预检写法；\n" +
				"3. 给出最小修改建议或验证方式，不要直接改文件或执行命令。",
			Icon:   "shield-alert",
			Tone:   "review",
			Mode:   "preview",
			Mounts: PromptButtonMounts{Dock: "none", Code: true},
		},
		{
			ID:      "tasks",
			Label:   "提炼结论待办",
			LabelEn: "Extract decisions and to-dos",
			Prompt: "请仅依据这段外部讨论内容，帮我快速提炼：\n" +
				"1. 一句话核心结论（如尚未达成共识，直接写明分歧点）；\n" +
				"2. 需要我处理的待办事项（列出事项、相关人、截止时间；原文没提的标为「未说明」）；\n" +
				"3. 潜在风险或需要追问的缺口。\n" +
				"不要脑补原文没有的事实，不要代发任何外部消息。",
			Icon:      "list-checks",
			Tone:      "analysis",
			Mode:      "preview",
			InboxMode: "draft",
			Mounts:    PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"doc", "inbox"}, Inbox: "duomu"},
		},
		{
			ID:      "pr",
			Label:   "梳理 PR 阻塞",
			LabelEn: "Identify PR blockers",
			Prompt: "请结合这条 GitHub 事项的上下文、CI 检查和 Review 讨论，帮我梳理：\n" +
				"1. 当前核心改动或问题是什么；\n" +
				"2. 为什么需要我介入（Review 卡点、失败的检查项或待拍板争议）；\n" +
				"3. 建议我下一步怎么回复或处理，并先给一段可直接参考的评论草稿。\n" +
				"只在这里回复我，不要直接评论或改动 GitHub 状态。",
			Icon:   "git-pull-request",
			Tone:   "review",
			Mode:   "draft",
			Mounts: PromptButtonMounts{Dock: "none", Inbox: "github"},
		},
	}
	for i := range out {
		out[i].BuiltinID = out[i].ID
		out[i].Enabled = true
		out[i].Rank = (i + 1) * 10
		out[i].Builtin = true
	}
	return out
}

func proPromptButtonStarters() []PromptButtonStarter {
	return []PromptButtonStarter{
		{
			ID: "pro-pr-summary", Category: "研发收尾与代码", CategoryEn: "Engineering & Code",
			Summary: "按改了什么/为什么/验证结果/遗留风险整理 PR 说明", SummaryEn: "Summarize changes, rationale, verification, and risks for PRs",
			Template: PromptButtonConfig{
				StarterID: "pro-pr-summary", Enabled: true, Label: "生成 PR 说明", LabelEn: "Generate PR summary",
				Icon: "clipboard-list", Tone: "review", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "top", SessionScope: "dev"},
				Prompt: "请基于当前分支改动和已跑验证，整理一份可直接粘贴的 PR / 提交说明：\n1. 改了什么（按模块分点，保留准确文件名/函数名）；\n2. 为什么改（根因或背景）；\n3. 验证结果（列出实际跑过的命令与结果，未跑的标明）；\n4. 遗留风险或回滚注意事项。\n只输出草稿，不要执行 git commit/push。",
			},
		},
		{
			ID: "pro-unit-tests", Category: "研发收尾与代码", CategoryEn: "Engineering & Code",
			Summary: "针对当前改动或代码块补充缺失的边界单测", SummaryEn: "Suggest and add missing edge-case unit tests",
			Template: PromptButtonConfig{
				StarterID: "pro-unit-tests", Enabled: true, Label: "为代码补单测", LabelEn: "Add unit tests",
				Icon: "file-code", Tone: "review", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "top", SessionScope: "dev", Code: true},
				Prompt: "请针对当前改动或选中代码梳理最值得补齐的单元测试：\n1. 优先覆盖边界条件、异常分支与回归点；\n2. 遵循仓库现有测试框架和命名规范；\n3. 先列出测试用例清单并说明每条测什么，等我确认后再写或直接补齐并运行验证。",
			},
		},
		{
			ID: "pro-log-analyze", Category: "研发收尾与代码", CategoryEn: "Engineering & Code",
			Summary: "独立预览定位长报错栈和日志中的第一故障点", SummaryEn: "Analyze stack traces and logs in an isolated preview",
			Template: PromptButtonConfig{
				StarterID: "pro-log-analyze", Enabled: true, Label: "分析报错日志", LabelEn: "Analyze error log",
				Icon: "terminal", Tone: "error", Mode: "preview",
				Mounts: PromptButtonMounts{Dock: "none", Code: true, Selection: true, SelectionIn: []string{"chat", "file", "doc"}},
				Prompt: "请只读分析这段报错日志或堆栈：\n1. 标出第一条根因错误与触发位置（过滤级联噪音）；\n2. 列出 1–3 个最可能的原因与对应排查命令；\n3. 缺少上下文时明确说明还需补看哪段日志。",
			},
		},
		{
			ID: "pro-repo-scout", Category: "研发收尾与代码", CategoryEn: "Engineering & Code",
			Summary: "只读摸底一个项目或模块的目录、入口与数据流", SummaryEn: "Read-only architecture tour of a repo or module",
			Template: PromptButtonConfig{
				StarterID: "pro-repo-scout", Enabled: true, Label: "只读摸底项目", LabelEn: "Scout codebase",
				Icon: "folder-root", Tone: "analysis", Mode: "fill",
				Mounts: PromptButtonMounts{Dock: "top"},
				Fields: []PromptButtonField{{Name: "目标模块或问题", Type: "text"}},
				Prompt: "请围绕「{{?目标模块或问题}}」对当前仓库做一次只读摸底：\n1. 核心目录、入口文件与关键数据结构（附 file:line）；\n2. 主链路调用顺序与状态持久化位置；\n3. 现有测试与常规验证命令。\n严禁修改任何文件。",
			},
		},
		{
			ID: "pro-multi-translate", Category: "多语种与写作", CategoryEn: "Languages & Writing",
			Summary: "指定目标语言和语气的划词精翻预览", SummaryEn: "Translate selection into a chosen language",
			Template: PromptButtonConfig{
				StarterID: "pro-multi-translate", Enabled: true, Label: "多语种精翻", LabelEn: "Multi-language translate",
				Icon: "globe", Tone: "language", Mode: "preview",
				Mounts: PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "doc", "file", "inbox"}},
				Fields: []PromptButtonField{
					{Name: "目标语言", Type: "select", Options: []string{"英文", "简体中文", "日文", "韩文", "法文", "德文"}, Default: "英文"},
					{Name: "风格", Type: "select", Options: []string{"自然专业", "简明口语", "正式书面"}, Default: "自然专业"},
				},
				Prompt: "请将选中内容翻译为「{{?目标语言}}」（风格：{{?风格}}）：\n1. 保留代码块、命令、路径、URL、API 字段与产品专有名词原文；\n2. 只输出可直接使用的译文正文。",
			},
		},
		{
			ID: "pro-polish-draft", Category: "多语种与写作", CategoryEn: "Languages & Writing",
			Summary: "读取当前输入框草稿，在预览窗润色得更精炼清晰", SummaryEn: "Polish the current composer draft in an isolated preview",
			Template: PromptButtonConfig{
				StarterID: "pro-polish-draft", Enabled: true, Label: "润色当前草稿", LabelEn: "Polish current draft",
				Icon: "pencil", Tone: "language", Mode: "preview", InputSource: "draft",
				Mounts: PromptButtonMounts{Dock: "tools"},
				Prompt: "请润色我输入框里的这段草稿，让表达更清晰、精炼、有条理：\n1. 保持原有立场、事实、数字和专有名词不变；\n2. 去掉重复赘述与模糊修饰；\n3. 直接输出改后版本，无需额外点评。",
			},
		},
		{
			ID: "pro-team-brief", Category: "对外汇报与飞书", CategoryEn: "Reporting & Feishu",
			Summary: "命中进展汇报标记时，转为团队简报并在发送前确认目标群/人", SummaryEn: "Turn a progress brief into a team update with recipient confirmation",
			Template: PromptButtonConfig{
				StarterID: "pro-team-brief", Enabled: true, Label: "转团队简报发飞书", LabelEn: "Team brief to Feishu",
				Icon: "presentation", Tone: "analysis", Mode: "preview", ConfirmTarget: "lark",
				Mounts: PromptButtonMounts{Dock: "none", Message: true},
				When:   "hook", Match: "brief.ready",
				Fields: []PromptButtonField{{Name: "目标群或接收人", Type: "text", Optional: true}},
				Prompt: "请把目标进展汇报改写成一份适合发给飞书（接收对象：{{?目标群或接收人}}）的团队简报草稿：\n1. 顶部一句话结论；\n2. 分「已完成 / 进行中 / 需协同或卡点」三段精简要点；\n3. 去掉内部调试细节和敏感路径；\n4. 仅在预览中展示正文并提醒我二次确认接收群/人后再发，严禁自动代发。",
			},
		},
		{
			ID: "pro-gif-intro", Category: "对外汇报与飞书", CategoryEn: "Reporting & Feishu",
			Summary: "按四幕分镜将核心内容整理为介绍动图脚本，确认目标群/人后再发", SummaryEn: "Draft a 4-scene animated intro storyboard with recipient confirmation",
			Template: PromptButtonConfig{
				StarterID: "pro-gif-intro", Enabled: true, Label: "制作四幕介绍动图发飞书", LabelEn: "4-scene intro GIF for Feishu",
				Icon: "sparkles", Tone: "language", Mode: "preview", ConfirmTarget: "lark-gif",
				Mounts: PromptButtonMounts{Dock: "none", Message: true},
				Fields: []PromptButtonField{{Name: "目标群或接收人", Type: "text", Optional: true}},
				Prompt: "请基于目标消息规划一份面向飞书（接收对象：{{?目标群或接收人}}）的四幕介绍动图（GIF）分镜与文案草案：\n1. 第 1 幕「痛点/背景」、第 2 幕「核心解法」、第 3 幕「关键效果/数据」、第 4 幕「下一步/行动呼吁」，每幕给出画面元素与 ≤18 字大标题；\n2. 列出生成 GIF 所需的尺寸、帧率与配色建议；\n3. 仅在预览输出方案，等我选定接收群/人并二次确认后再制作或外发。",
			},
		},
		{
			ID: "pro-compare-draft", Category: "决策与核查", CategoryEn: "Decisions & Verification",
			Summary: "把对比方案要求写入输入框草稿，适合在主会话内深入讨论", SummaryEn: "Insert a structured option comparison request into the composer",
			Template: PromptButtonConfig{
				StarterID: "pro-compare-draft", Enabled: true, Label: "对比方案（草稿）", LabelEn: "Compare options (draft)",
				Icon: "arrow-left-right", Tone: "review", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "none", Message: true, Selection: true, SelectionIn: []string{"chat", "doc", "file"}},
				Prompt: "请把这里提到的多个备选方案做一次结构化对比：\n1. 用表格对比核心思路、适用场景、改动成本、主要风险与可逆性；\n2. 给出明确推荐项及唯一前提条件；\n3. 只做分析，先不要修改文件。",
			},
		},
		{
			ID: "pro-meeting-notes", Category: "决策与核查", CategoryEn: "Decisions & Verification",
			Summary: "整理长讨论/纪要为结论、分歧与带负责人待办", SummaryEn: "Distill discussions into structured meeting minutes",
			Template: PromptButtonConfig{
				StarterID: "pro-meeting-notes", Enabled: true, Label: "整理会议纪要", LabelEn: "Meeting minutes",
				Icon: "scroll-text", Tone: "analysis", Mode: "preview",
				Mounts: PromptButtonMounts{Dock: "none", Message: true, Selection: true, SelectionIn: []string{"chat", "doc", "inbox"}},
				Prompt: "请将这段讨论整理成结构化会议纪要：\n1. 会议议题与核心结论；\n2. 待决分歧与补充背景；\n3. 行动项表格（事项 | 负责人 | 截止时间，未提及标「待确认」）。\n严格基于原文，不要脑补。",
			},
		},
		{
			ID: "pro-verify-source", Category: "决策与核查", CategoryEn: "Decisions & Verification",
			Summary: "核实选段中的论断是否有代码或文档一手出处", SummaryEn: "Fact-check claims against actual code or docs",
			Template: PromptButtonConfig{
				StarterID: "pro-verify-source", Enabled: true, Label: "核实源码出处", LabelEn: "Verify against source",
				Icon: "text-search", Tone: "review", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "doc", "file"}},
				Prompt: "请只读核实引用内容里的技术论断是否准确：\n1. 到仓库源码或一手文档核对对应实现（附精确 file:line）；\n2. 明确标出哪些一致、哪些有出入、哪些缺少证据；\n3. 不要修改文件。",
			},
		},
		{
			ID: "pro-ask-progress", Category: "任务过程跟进", CategoryEn: "Task Follow-up",
			Summary: "任务运行中时自动出现，不打断工作流快速询问当前阶段状态", SummaryEn: "Appears while working to check stage status concisely",
			Template: PromptButtonConfig{
				StarterID: "pro-ask-progress", Enabled: true, Label: "询问当前进度", LabelEn: "Ask status",
				Icon: "clock", Tone: "analysis", Mode: "draft",
				Mounts: PromptButtonMounts{Dock: "top"},
				When:   "working",
				Prompt: "请用 3–5 句话简短同步当前进度：已完成什么、正在做什么、有无卡点、预计下一步何时可验收。不要展开长日志。",
			},
		},
		{
			ID: "pro-check-delivery", Category: "任务过程跟进", CategoryEn: "Task Follow-up",
			Summary: "任务完成后自动出现，在独立预览中核对交付清单与验证证据", SummaryEn: "Appears when done to inspect delivery checklist in preview",
			Template: PromptButtonConfig{
				StarterID: "pro-check-delivery", Enabled: true, Label: "完成后核对交付", LabelEn: "Verify delivery",
				Icon: "circle-check", Tone: "review", Mode: "preview", InputSource: "latest",
				Mounts: PromptButtonMounts{Dock: "top"},
				When:   "done",
				Prompt: "请按交付验收标准对最新交付结果做一次只读核对：\n1. 对照初始需求逐条核对是否全部闭环；\n2. 检查是否附带实跑过的单测/构建/端到端命令与证据；\n3. 标出缺失项、遗留风险或待确认细节。",
			},
		},
	}
}

func clonePromptButton(b PromptButtonConfig) PromptButtonConfig {
	cp := b
	if b.Mounts.SelectionIn != nil {
		cp.Mounts.SelectionIn = slices.Clone(b.Mounts.SelectionIn)
	}
	if b.Fields != nil {
		cp.Fields = make([]PromptButtonField, len(b.Fields))
		for i, f := range b.Fields {
			cp.Fields[i] = f
			if f.Options != nil {
				cp.Fields[i].Options = slices.Clone(f.Options)
			}
		}
	}
	return cp
}

func clonePromptButtonsConfig(cfg PromptButtonsConfig) PromptButtonsConfig {
	cp := cfg
	if cfg.DefaultsEnabled != nil {
		v := *cfg.DefaultsEnabled
		cp.DefaultsEnabled = &v
	}
	if cfg.Items != nil {
		cp.Items = make([]PromptButtonConfig, len(cfg.Items))
		for i, item := range cfg.Items {
			cp.Items[i] = clonePromptButton(item)
		}
	}
	return cp
}

func promptButtonsEqualContent(a, b PromptButtonConfig) bool {
	if a.Enabled != b.Enabled || a.Rank != b.Rank || a.Label != b.Label ||
		a.ShowLabel != b.ShowLabel || a.Prompt != b.Prompt || a.PromptSingle != b.PromptSingle ||
		a.Icon != b.Icon || a.Tone != b.Tone || a.Mode != b.Mode ||
		a.InputSource != b.InputSource || a.InboxMode != b.InboxMode || a.ConfirmTarget != b.ConfirmTarget ||
		a.When != b.When || a.Match != b.Match || a.Follow != b.Follow ||
		a.Mounts.Dock != b.Mounts.Dock || a.Mounts.SessionScope != b.Mounts.SessionScope ||
		a.Mounts.Message != b.Mounts.Message || a.Mounts.Selection != b.Mounts.Selection ||
		a.Mounts.Code != b.Mounts.Code || a.Mounts.Inbox != b.Mounts.Inbox {
		return false
	}
	if !slices.Equal(a.Mounts.SelectionIn, b.Mounts.SelectionIn) {
		return false
	}
	if len(a.Fields) != len(b.Fields) {
		return false
	}
	for i := range a.Fields {
		fa, fb := a.Fields[i], b.Fields[i]
		if fa.Name != fb.Name || fa.Type != fb.Type || fa.Default != fb.Default || fa.Optional != fb.Optional || !slices.Equal(fa.Options, fb.Options) {
			return false
		}
	}
	return true
}

func normalizePromptButton(in PromptButtonConfig, isBuiltin bool) (PromptButtonConfig, error) {
	out := clonePromptButton(in)
	out.ID = strings.TrimSpace(out.ID)
	out.BuiltinID = strings.TrimSpace(out.BuiltinID)
	out.StarterID = strings.TrimSpace(out.StarterID)
	out.Label = strings.TrimSpace(out.Label)
	out.LabelEn = strings.TrimSpace(out.LabelEn)
	out.Prompt = strings.TrimSpace(out.Prompt)
	out.PromptSingle = strings.TrimSpace(out.PromptSingle)
	out.Icon = strings.TrimSpace(out.Icon)
	out.Tone = strings.TrimSpace(out.Tone)
	out.Mode = strings.TrimSpace(out.Mode)
	out.InputSource = strings.TrimSpace(out.InputSource)
	out.InboxMode = strings.TrimSpace(out.InboxMode)
	out.ConfirmTarget = strings.TrimSpace(out.ConfirmTarget)
	out.When = strings.TrimSpace(out.When)
	out.Match = strings.TrimSpace(out.Match)
	out.Follow = strings.TrimSpace(out.Follow)

	if out.Label == "" {
		return PromptButtonConfig{}, errors.New("按钮名称不能为空")
	}
	if len([]rune(out.Label)) > maxPromptButtonLabelRunes {
		return PromptButtonConfig{}, fmt.Errorf("按钮名称最多 %d 个字符", maxPromptButtonLabelRunes)
	}
	if out.Prompt == "" {
		return PromptButtonConfig{}, errors.New("提示词内容不能为空")
	}
	if len([]rune(out.Prompt)) > maxPromptButtonPromptRunes {
		return PromptButtonConfig{}, fmt.Errorf("提示词内容最多 %d 个字符", maxPromptButtonPromptRunes)
	}
	if len([]rune(out.PromptSingle)) > maxPromptButtonPromptRunes {
		return PromptButtonConfig{}, fmt.Errorf("单会话提示词最多 %d 个字符", maxPromptButtonPromptRunes)
	}
	if out.Icon == "" {
		out.Icon = "sparkles"
	}
	if !promptButtonIconRe.MatchString(out.Icon) {
		return PromptButtonConfig{}, errors.New("图标标识不合法")
	}
	switch out.Tone {
	case "analysis", "language", "review", "error":
	case "":
		out.Tone = "analysis"
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的语义色系 %q", out.Tone)
	}
	switch out.Mode {
	case "draft", "fill", "preview", "send":
	case "":
		out.Mode = "draft"
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的动作模式 %q", out.Mode)
	}
	switch out.InputSource {
	case "", "draft", "latest":
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的预览输入来源 %q", out.InputSource)
	}
	switch out.InboxMode {
	case "", "draft", "preview":
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的收件箱动作模式 %q", out.InboxMode)
	}
	switch out.ConfirmTarget {
	case "", "lark", "lark-gif":
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的确认目标 %q", out.ConfirmTarget)
	}
	switch out.Mounts.Dock {
	case "":
		out.Mounts.Dock = "none"
	case "none", "top", "tools", "left", "right", "finder":
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的输入框挂载位 %q", out.Mounts.Dock)
	}
	switch out.Mounts.SessionScope {
	case "", "main", "single", "dev", "aside", "inbox":
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的会话范围 %q", out.Mounts.SessionScope)
	}
	switch out.Mounts.Inbox {
	case "", "ai", "duomu", "github":
	case "reply":
		// Migrate legacy "reply" mount to "ai" so direct-reply stays 0-button safe.
		out.Mounts.Inbox = "ai"
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的收件箱挂载位 %q", out.Mounts.Inbox)
	}
	if out.Mounts.Selection {
		seen := map[string]bool{}
		var cleanSel []string
		for _, surf := range out.Mounts.SelectionIn {
			surf = strings.TrimSpace(surf)
			switch surf {
			case "chat", "doc", "file", "inbox":
				if !seen[surf] {
					seen[surf] = true
					cleanSel = append(cleanSel, surf)
				}
			default:
				return PromptButtonConfig{}, fmt.Errorf("不支持的划词范围 %q", surf)
			}
		}
		if len(cleanSel) == 0 {
			cleanSel = []string{"chat", "doc", "file"}
		}
		out.Mounts.SelectionIn = cleanSel
	} else {
		out.Mounts.SelectionIn = nil
	}
	switch out.When {
	case "", "error", "hook", "working", "done":
	default:
		return PromptButtonConfig{}, fmt.Errorf("不支持的显示时机 %q", out.When)
	}
	if out.Match != "" && !promptButtonTokenRe.MatchString(out.Match) {
		return PromptButtonConfig{}, errors.New("结果标记格式不合法（仅允许小写字母、数字、点、横线和下划线）")
	}
	if out.Follow != "" && !promptButtonTokenRe.MatchString(out.Follow) {
		return PromptButtonConfig{}, errors.New("输出标记格式不合法（仅允许小写字母、数字、点、横线和下划线）")
	}
	if out.When == "hook" {
		if out.Match == "" {
			return PromptButtonConfig{}, errors.New("按结果标记显示时必须填写匹配标记")
		}
		if !out.Mounts.Message {
			return PromptButtonConfig{}, errors.New("按结果标记显示仅支持挂载在「AI 消息底栏」")
		}
	}
	if (out.When == "error" || out.When == "working" || out.When == "done") && !isComposerDock(out.Mounts.Dock) {
		return PromptButtonConfig{}, errors.New("按会话状态（出错/运行中/完成）显示时必须挂载到输入框停靠位")
	}

	hasAnyMount := out.Mounts.Dock != "none" || out.Mounts.Message || out.Mounts.Selection || out.Mounts.Code || out.Mounts.Inbox != ""
	if !hasAnyMount {
		return PromptButtonConfig{}, errors.New("至少需要选择一个挂载位置（或选择「仅快捷面板」）")
	}
	if out.Mode == "send" && (out.Mounts.Selection || out.Mounts.Inbox != "") {
		return PromptButtonConfig{}, errors.New("划词与外部收件箱不支持「直接发送」，请改为写入草稿或独立预览")
	}
	hasContextMount := out.Mounts.Message || out.Mounts.Selection || out.Mounts.Code || out.Mounts.Inbox != ""
	if out.Mode == "preview" && isComposerDock(out.Mounts.Dock) && !hasContextMount && out.InputSource == "" {
		return PromptButtonConfig{}, errors.New("输入框按钮使用「独立预览」时，必须指定预览输入来源（当前草稿或最新回复）")
	}
	if !isComposerDock(out.Mounts.Dock) && out.Mounts.Dock != "finder" {
		out.Mounts.SessionScope = ""
	}

	if len(out.Fields) > maxPromptButtonFields {
		return PromptButtonConfig{}, fmt.Errorf("填空参数最多 %d 项", maxPromptButtonFields)
	}
	var cleanFields []PromptButtonField
	seenField := map[string]bool{}
	for _, f := range out.Fields {
		f.Name = strings.TrimSpace(f.Name)
		if f.Name == "" || seenField[f.Name] {
			continue
		}
		if len([]rune(f.Name)) > 48 || strings.ContainsAny(f.Name, "{}\r\n") {
			return PromptButtonConfig{}, errors.New("填空字段名不能含换行或花括号且最多 48 字")
		}
		seenField[f.Name] = true
		f.Default = strings.TrimSpace(f.Default)
		switch f.Type {
		case "", "text":
			f.Type = "text"
			f.Options = nil
		case "textarea":
			f.Options = nil
		case "select":
			var opts []string
			seenOpt := map[string]bool{}
			for _, o := range f.Options {
				o = strings.TrimSpace(o)
				if o != "" && !seenOpt[o] && len(opts) < maxPromptButtonFieldOptions {
					seenOpt[o] = true
					opts = append(opts, o)
				}
			}
			if len(opts) == 0 {
				return PromptButtonConfig{}, fmt.Errorf("下拉字段「%s」至少需要一个选项", f.Name)
			}
			if f.Default != "" && !slices.Contains(opts, f.Default) {
				return PromptButtonConfig{}, fmt.Errorf("下拉字段「%s」的默认值「%s」不在选项列表中", f.Name, f.Default)
			}
			if f.Default == "" {
				f.Default = opts[0]
			}
			f.Options = opts
		default:
			return PromptButtonConfig{}, fmt.Errorf("填空字段「%s」类型 %q 不受支持", f.Name, f.Type)
		}
		cleanFields = append(cleanFields, f)
	}
	out.Fields = cleanFields
	if isBuiltin {
		out.Builtin = true
		if out.BuiltinID == "" {
			out.BuiltinID = out.ID
		}
		out.ID = out.BuiltinID
	} else {
		out.Builtin = false
		out.BuiltinID = ""
		if out.ID != "" && !promptButtonIDRe.MatchString(out.ID) {
			return PromptButtonConfig{}, errors.New("按钮 ID 格式不合法")
		}
	}
	return out, nil
}

func (s *Server) promptButtonsFilePath() string {
	if s == nil || s.home == "" {
		return ""
	}
	return filepath.Join(s.home, promptButtonsConfigFilename)
}

func (s *Server) ensurePromptButtonsLoadedLocked() *promptButtonsState {
	if s.promptButtonsCache != nil && s.promptButtonsCache.loaded {
		return s.promptButtonsCache
	}
	st := &promptButtonsState{
		loaded: true,
		cfg: PromptButtonsConfig{
			Version:         promptButtonsConfigVersion,
			DefaultsVersion: promptButtonsDefaultsVersion,
		},
	}
	if p := s.promptButtonsFilePath(); p != "" {
		data, err := os.ReadFile(p)
		if err == nil {
			var parsed PromptButtonsConfig
			if jerr := json.Unmarshal(data, &parsed); jerr == nil {
				if parsed.Version == 0 {
					parsed.Version = promptButtonsConfigVersion
				}
				st.cfg = migratePromptButtonsConfig(parsed)
			} else {
				log.Printf("prompt-buttons: parse %s: %v", p, jerr)
				st.loadErr = "本地配置文件格式损坏，已按默认配置运行；请先导入备份或还原默认后再修改"
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("prompt-buttons: read %s: %v", p, err)
			st.loadErr = "读取本地配置文件失败，已按默认配置运行"
		}
	}
	s.promptButtonsCache = st
	return st
}

func (s *Server) loadPromptButtonsLocked() PromptButtonsConfig {
	return clonePromptButtonsConfig(s.ensurePromptButtonsLoadedLocked().cfg)
}

func (s *Server) savePromptButtonsLocked(cfg PromptButtonsConfig) error {
	cfg.Version = promptButtonsConfigVersion
	cfg.DefaultsVersion = promptButtonsDefaultsVersion
	cfg.Revision++
	if cfg.Items == nil {
		cfg.Items = []PromptButtonConfig{}
	} else {
		cfg.Items = slices.DeleteFunc(slices.Clone(cfg.Items), func(it PromptButtonConfig) bool {
			return retiredBuiltinPromptButtons[strings.TrimSpace(it.BuiltinID)]
		})
	}
	if p := s.promptButtonsFilePath(); p != "" {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		if err := writeAtomicFile(p, raw, 0o600, os.Rename); err != nil {
			return err
		}
	}
	if s.promptButtonsCache == nil {
		s.promptButtonsCache = &promptButtonsState{}
	}
	s.promptButtonsCache.cfg = clonePromptButtonsConfig(cfg)
	s.promptButtonsCache.loadErr = ""
	s.promptButtonsCache.loaded = true
	return nil
}

// promptButtonsRevision returns the current monotonic revision without cloning
// the full button list (called on every workspace SSE snapshot).
func (s *Server) promptButtonsRevision() uint64 {
	if s == nil {
		return 0
	}
	s.promptButtonsMu.Lock()
	defer s.promptButtonsMu.Unlock()
	return s.ensurePromptButtonsLoadedLocked().cfg.Revision
}

func (s *Server) promptButtonsPreviewPrefs() promptButtonsPreviewPrefs {
	if s == nil {
		return promptButtonsPreviewPrefs{}
	}
	s.promptButtonsMu.Lock()
	defer s.promptButtonsMu.Unlock()
	cfg := &s.ensurePromptButtonsLoadedLocked().cfg
	if norm, ok := normalizePreviewEngine(cfg.PreviewEngine); ok {
		cfg.PreviewEngine = norm
	} else {
		cfg.PreviewEngine = promptPreviewEngineRouter
	}
	return promptButtonsPreviewPrefs{
		PreviewEngine:     cfg.PreviewEngine,
		PreviewProviderID: cfg.PreviewProviderID,
		PreviewModel:      cfg.PreviewModel,
	}
}

func mergePromptButtons(cfg PromptButtonsConfig) (merged []PromptButtonConfig, defaults []PromptButtonConfig, customCount int) {
	cfg = migratePromptButtonsConfig(cfg)
	defaults = defaultPromptButtons()
	defaultsOn := cfg.DefaultsEnabled == nil || *cfg.DefaultsEnabled

	overrideByBuiltin := make(map[string]PromptButtonConfig, len(defaults))
	var custom []PromptButtonConfig
	for _, item := range cfg.Items {
		if item.BuiltinID != "" {
			overrideByBuiltin[item.BuiltinID] = clonePromptButton(item)
		} else {
			c := clonePromptButton(item)
			c.Builtin = false
			custom = append(custom, c)
		}
	}

	merged = make([]PromptButtonConfig, 0, len(defaults)+len(custom))
	for _, def := range defaults {
		if ov, ok := overrideByBuiltin[def.BuiltinID]; ok {
			ov.ID = def.BuiltinID
			ov.BuiltinID = def.BuiltinID
			ov.Builtin = true
			if ov.LabelEn == "" {
				ov.LabelEn = def.LabelEn
			}
			if ov.PromptSingle == "" && def.PromptSingle != "" {
				ov.PromptSingle = def.PromptSingle
			}
			if ov.Mounts.Inbox == "reply" {
				ov.Mounts.Inbox = "ai"
			}
			ov.Modified = !promptButtonsEqualContent(ov, def)
			merged = append(merged, ov)
		} else {
			item := clonePromptButton(def)
			if !defaultsOn {
				item.Enabled = false
			}
			item.Modified = false
			merged = append(merged, item)
		}
	}
	for i := range custom {
		if custom[i].Rank == 0 {
			custom[i].Rank = 1000 + (i+1)*10
		}
		merged = append(merged, custom[i])
	}
	slices.SortStableFunc(merged, func(a, b PromptButtonConfig) int {
		if a.Rank != b.Rank {
			if a.Rank < b.Rank {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return merged, defaults, len(custom)
}

func (s *Server) buildPreviewStatus(prefs promptButtonsPreviewPrefs) PromptPreviewStatus {
	return s.buildPreviewStatusWithExt(s.currentExt(), prefs)
}

func (s *Server) buildPreviewStatusWithExt(ext *extHost, prefs promptButtonsPreviewPrefs) PromptPreviewStatus {
	status := PromptPreviewStatus{
		ActiveEngine: "router",
		Providers:    []PromptPreviewProviderOption{},
	}
	if s == nil || ext == nil {
		return status
	}
	status.SmallModelEnabled = ext.featureOn(featureSmallModel)
	if ext.smallModel != nil {
		for _, p := range ext.smallModel.listProviders() {
			status.Providers = append(status.Providers, PromptPreviewProviderOption{
				ID:           p.ID,
				Name:         p.Name,
				DefaultModel: p.DefaultModel,
				Models:       slices.Clone(p.Models),
				HasAPIKey:    p.HasAPIKey,
			})
		}
	}
	if prefs.PreviewEngine == promptPreviewEngineSmall || prefs.PreviewEngine == promptPreviewEngineAuto {
		if _, _, _, ok := resolveSmallModelPreviewTargetWithExt(ext, prefs); ok {
			status.ActiveEngine = "small-model"
		} else if !status.SmallModelEnabled {
			status.FallbackReason = "small_model_disabled"
		} else {
			status.FallbackReason = "small_model_unconfigured"
		}
	}
	return status
}

func (s *Server) buildPromptButtonsViewLocked(cfg PromptButtonsConfig) PromptButtonsView {
	ext := s.currentExt()
	merged, defaults, customCount := mergePromptButtons(cfg)
	starters := proPromptButtonStarters()
	addedStarters := map[string]bool{}
	for _, it := range merged {
		if it.StarterID != "" {
			addedStarters[it.StarterID] = true
		}
	}
	for i := range starters {
		starters[i].Added = addedStarters[starters[i].ID]
	}
	enabled := true
	if ext != nil {
		enabled = ext.featureOn(featurePromptButtons)
	}
	defaultsOn := cfg.DefaultsEnabled == nil || *cfg.DefaultsEnabled
	loadErr := ""
	if s.promptButtonsCache != nil {
		loadErr = s.promptButtonsCache.loadErr
	}
	engine, _ := normalizePreviewEngine(cfg.PreviewEngine)
	return PromptButtonsView{
		Version:           promptButtonsConfigVersion,
		Revision:          cfg.Revision,
		Enabled:           enabled,
		PreviewEngine:     engine,
		PreviewProviderID: cfg.PreviewProviderID,
		PreviewModel:      cfg.PreviewModel,
		DefaultsEnabled:   defaultsOn,
		LoadError:         loadErr,
		Items:             merged,
		Defaults:          defaults,
		Starters:          starters,
		PreviewStatus: s.buildPreviewStatusWithExt(ext, promptButtonsPreviewPrefs{
			PreviewEngine:     engine,
			PreviewProviderID: cfg.PreviewProviderID,
			PreviewModel:      cfg.PreviewModel,
		}),
		CustomCount: customCount,
		CustomLimit: maxCustomPromptButtons,
	}
}

func (s *Server) superPromptButtonsGet(w http.ResponseWriter, r *http.Request) {
	s.promptButtonsMu.Lock()
	cfg := s.loadPromptButtonsLocked()
	view := s.buildPromptButtonsViewLocked(cfg)
	s.promptButtonsMu.Unlock()

	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("export") == "1" {
		items := make([]PromptButtonConfig, 0, len(cfg.Items))
		for _, it := range cfg.Items {
			if retiredBuiltinPromptButtons[strings.TrimSpace(it.BuiltinID)] {
				continue
			}
			items = append(items, it)
		}
		exportPayload := map[string]any{
			"format":              promptButtonsExportFormat,
			"version":             promptButtonsConfigVersion,
			"defaults_version":    promptButtonsDefaultsVersion,
			"exported_at":         time.Now().UTC().Format(time.RFC3339),
			"preview_engine":      cfg.PreviewEngine,
			"preview_provider_id": cfg.PreviewProviderID,
			"preview_model":       cfg.PreviewModel,
			"defaults_enabled":    view.DefaultsEnabled,
			"items":               items,
		}
		writeJSON(w, http.StatusOK, exportPayload)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func suggestPromptButtonLocally(desc string) PromptButtonConfig {
	d := strings.TrimSpace(desc)
	lower := strings.ToLower(d)
	out := PromptButtonConfig{
		Enabled: true,
		Icon:    "sparkles",
		Tone:    "analysis",
		Mode:    "draft",
		Mounts:  PromptButtonMounts{Dock: "top"},
	}

	// Infer mount
	switch {
	case strings.Contains(d, "代码块") || strings.Contains(lower, "sql") || strings.Contains(lower, "code block"):
		out.Mounts = PromptButtonMounts{Dock: "none", Code: true}
		out.Icon = "file-code"
	case strings.Contains(d, "划词") || strings.Contains(d, "选中") || strings.Contains(lower, "selection"):
		out.Mounts = PromptButtonMounts{Dock: "none", Selection: true, SelectionIn: []string{"chat", "doc", "file"}}
		out.Icon = "book-open"
	case strings.Contains(d, "消息") || strings.Contains(d, "回复底栏"):
		out.Mounts = PromptButtonMounts{Dock: "none", Message: true}
		out.Icon = "lightbulb"
	case strings.Contains(d, "收件箱") || strings.Contains(d, "飞书") || strings.Contains(d, "微信"):
		out.Mounts = PromptButtonMounts{Dock: "none", Inbox: "duomu"}
		out.Icon = "message-square-reply"
	case strings.Contains(d, "工具栏"):
		out.Mounts = PromptButtonMounts{Dock: "tools"}
	case strings.Contains(d, "仅面板") || strings.Contains(lower, "finder"):
		out.Mounts = PromptButtonMounts{Dock: "finder"}
	}

	// Infer tone & icon
	switch {
	case strings.Contains(d, "报错") || strings.Contains(d, "错误") || strings.Contains(d, "失败") || strings.Contains(lower, "error") || strings.Contains(lower, "bug"):
		out.Tone = "error"
		out.Icon = "bug"
	case strings.Contains(d, "翻译") || strings.Contains(d, "润色") || strings.Contains(d, "改写") || strings.Contains(d, "解释") || strings.Contains(lower, "translate"):
		out.Tone = "language"
		if strings.Contains(d, "翻译") || strings.Contains(lower, "translate") {
			out.Icon = "languages"
		} else {
			out.Icon = "pencil"
		}
	case strings.Contains(d, "风险") || strings.Contains(d, "复核") || strings.Contains(d, "审查") || strings.Contains(d, "单测") || strings.Contains(lower, "review") || strings.Contains(lower, "test"):
		out.Tone = "review"
		out.Icon = "shield-check"
	}

	// Infer mode & input_source
	switch {
	case strings.Contains(d, "预览") || strings.Contains(lower, "preview"):
		out.Mode = "preview"
		if isComposerDock(out.Mounts.Dock) && !out.Mounts.Message && !out.Mounts.Selection && !out.Mounts.Code && out.Mounts.Inbox == "" {
			out.InputSource = "draft"
		}
	case strings.Contains(d, "填空") || strings.Contains(d, "参数"):
		out.Mode = "fill"
	case strings.Contains(d, "直发") || strings.Contains(d, "直接发送"):
		if !out.Mounts.Selection && out.Mounts.Inbox == "" {
			out.Mode = "send"
		}
	default:
		if out.Mounts.Code || out.Mounts.Selection || out.Mounts.Message {
			out.Mode = "preview"
		}
	}

	// Infer label & prompt
	cleanLabel := d
	for _, prefix := range []string{"帮我加一个", "新增一个", "添加一个", "创建一个", "加一个", "做一个", "在代码块顶栏", "在输入框", "在划词浮条", "在消息底栏"} {
		cleanLabel = strings.TrimPrefix(cleanLabel, prefix)
	}
	cleanLabel = strings.TrimSpace(cleanLabel)
	runes := []rune(cleanLabel)
	if len(runes) > 12 {
		cleanLabel = string(runes[:12])
	}
	if cleanLabel == "" {
		cleanLabel = "自定义快捷按钮"
	}
	out.Label = cleanLabel
	if out.Mode == "fill" {
		out.Prompt = fmt.Sprintf("请根据以下需求处理「{{?目标}}」：%s\n1. 先给出清晰结论与关键依据；\n2. 保持原有代码/专有名词准确，不要擅自改动无关内容。", d)
		out.Fields = []PromptButtonField{{Name: "目标", Type: "text"}}
	} else {
		out.Prompt = fmt.Sprintf("请按以下要求执行：%s\n1. 给出清晰、结构化的结论与具体依据；\n2. 只聚焦当前上下文，不要脑补缺失信息或擅自改动未提及内容。", d)
	}
	return out
}

func (s *Server) superPromptButtonsPost(w http.ResponseWriter, r *http.Request) {
	curSup := s.currentSuper()
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxPromptButtonImportBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "读取请求失败"})
		return
	}
	if len(rawBody) > maxPromptButtonImportBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "配置体积不能超过 1 MB"})
		return
	}
	var req struct {
		Action            string                      `json:"action"`
		ExpectedRevision  *uint64                     `json:"expected_revision,omitempty"`
		ID                string                      `json:"id,omitempty"`
		Enabled           *bool                       `json:"enabled,omitempty"`
		Scope             string                      `json:"scope,omitempty"`
		Item              *PromptButtonConfig         `json:"item,omitempty"`
		IDs               []string                    `json:"ids,omitempty"`
		StarterID         string                      `json:"starter_id,omitempty"`
		PreviewEngine     *string                     `json:"preview_engine,omitempty"`
		PreviewProviderID *string                     `json:"preview_provider_id,omitempty"`
		PreviewModel      *string                     `json:"preview_model,omitempty"`
		DefaultsEnabled   *bool                       `json:"defaults_enabled,omitempty"`
		Config            *promptButtonsImportPayload `json:"config,omitempty"`
		PauseImported     bool                        `json:"pause_imported,omitempty"`
		Description       string                      `json:"description,omitempty"`
		UseAI             bool                        `json:"use_ai,omitempty"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "JSON 格式无效"})
		return
	}

	action := strings.TrimSpace(req.Action)
	if action == "suggest" {
		desc := strings.TrimSpace(req.Description)
		if desc == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请先输入你想配置的快捷按钮描述"})
			return
		}
		if len([]rune(desc)) > 600 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "描述最多 600 个字符"})
			return
		}
		suggested := suggestPromptButtonLocally(desc)
		source := "local"
		if req.UseAI {
			if aiItem, ok := s.refinePromptButtonSuggestionWithAI(r.Context(), desc, suggested); ok {
				suggested = aiItem
				source = "ai"
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"item": suggested, "source": source})
		return
	}

	defaultList := defaultPromptButtons()
	defaultMap := make(map[string]PromptButtonConfig, len(defaultList))
	for _, d := range defaultList {
		defaultMap[d.BuiltinID] = d
	}

	s.promptButtonsMu.Lock()
	st := s.ensurePromptButtonsLoadedLocked()
	if st.loadErr != "" && action != "reset" && action != "import" {
		s.promptButtonsMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]string{"error": st.loadErr})
		return
	}
	cfg := clonePromptButtonsConfig(st.cfg)
	if req.ExpectedRevision != nil && *req.ExpectedRevision != cfg.Revision {
		view := s.buildPromptButtonsViewLocked(cfg)
		s.promptButtonsMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "配置已在其他设备更新，已加载最新配置",
			"view":  view,
		})
		return
	}

	upsertItem := func(item PromptButtonConfig) {
		idx := slices.IndexFunc(cfg.Items, func(cur PromptButtonConfig) bool {
			if item.BuiltinID != "" {
				return cur.BuiltinID == item.BuiltinID
			}
			return cur.BuiltinID == "" && cur.ID == item.ID
		})
		if item.BuiltinID != "" {
			if def, ok := defaultMap[item.BuiltinID]; ok && promptButtonsEqualContent(item, def) && (cfg.DefaultsEnabled == nil || *cfg.DefaultsEnabled) {
				if idx >= 0 {
					cfg.Items = slices.Delete(cfg.Items, idx, idx+1)
				}
				return
			}
		}
		if idx >= 0 {
			cfg.Items[idx] = item
		} else {
			cfg.Items = append(cfg.Items, item)
		}
	}

	countCustom := func() int {
		n := 0
		for _, it := range cfg.Items {
			if it.BuiltinID == "" {
				n++
			}
		}
		return n
	}

	var mutErr error
	mutStatus := http.StatusBadRequest

	switch action {
	case "toggle":
		id := strings.TrimSpace(req.ID)
		if id == "" || req.Enabled == nil {
			mutErr = errors.New("缺少 id 或 enabled")
			break
		}
		if def, ok := defaultMap[id]; ok {
			merged, _, _ := mergePromptButtons(cfg)
			idx := slices.IndexFunc(merged, func(it PromptButtonConfig) bool { return it.ID == id })
			cur := def
			if idx >= 0 {
				cur = merged[idx]
			}
			cur.Enabled = *req.Enabled
			cur.BuiltinID = id
			cur.ID = id
			upsertItem(cur)
		} else {
			idx := slices.IndexFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID == "" && it.ID == id })
			if idx < 0 {
				mutStatus = http.StatusNotFound
				mutErr = errors.New("未找到该快捷按钮")
				break
			}
			cfg.Items[idx].Enabled = *req.Enabled
		}

	case "batch_toggle":
		if req.Enabled == nil {
			mutErr = errors.New("缺少 enabled")
			break
		}
		switch strings.TrimSpace(req.Scope) {
		case "custom":
			for i := range cfg.Items {
				if cfg.Items[i].BuiltinID == "" {
					cfg.Items[i].Enabled = *req.Enabled
				}
			}
		case "builtin":
			v := *req.Enabled
			cfg.DefaultsEnabled = &v
			for i := range cfg.Items {
				if cfg.Items[i].BuiltinID != "" {
					cfg.Items[i].Enabled = v
				}
			}
		default:
			mutErr = errors.New("不支持的批量操作范围")
		}

	case "save":
		if req.Item == nil {
			mutErr = errors.New("缺少按钮配置")
			break
		}
		in := *req.Item
		builtinID := strings.TrimSpace(in.BuiltinID)
		if builtinID == "" {
			if _, ok := defaultMap[strings.TrimSpace(in.ID)]; ok {
				builtinID = strings.TrimSpace(in.ID)
			}
		}
		isBuiltin := false
		if builtinID != "" {
			def, ok := defaultMap[builtinID]
			if !ok {
				mutErr = errors.New("未知的内置预设 ID")
				break
			}
			isBuiltin = true
			in.BuiltinID = builtinID
			in.ID = builtinID
			if in.Rank == 0 {
				if idx := slices.IndexFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID == builtinID }); idx >= 0 && cfg.Items[idx].Rank > 0 {
					in.Rank = cfg.Items[idx].Rank
				} else {
					in.Rank = def.Rank
				}
			}
			if in.LabelEn == "" {
				in.LabelEn = def.LabelEn
			}
			if in.PromptSingle == "" && def.PromptSingle != "" {
				in.PromptSingle = def.PromptSingle
			}
		}
		norm, err := normalizePromptButton(in, isBuiltin)
		if err != nil {
			mutErr = err
			break
		}
		if !isBuiltin {
			if norm.ID == "" {
				if countCustom() >= maxCustomPromptButtons {
					mutErr = fmt.Errorf("自定义快捷按钮最多 %d 个", maxCustomPromptButtons)
					break
				}
				norm.ID = "pb_" + randomToken()[:10]
				if norm.Rank == 0 {
					norm.Rank = 1000 + (countCustom()+1)*10
				}
			} else {
				idx := slices.IndexFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID == "" && it.ID == norm.ID })
				if idx < 0 {
					if countCustom() >= maxCustomPromptButtons {
						mutErr = fmt.Errorf("自定义快捷按钮最多 %d 个", maxCustomPromptButtons)
						break
					}
					if norm.Rank == 0 {
						norm.Rank = 1000 + (countCustom()+1)*10
					}
				} else {
					if norm.Rank == 0 {
						norm.Rank = cfg.Items[idx].Rank
					}
					if norm.StarterID == "" && cfg.Items[idx].StarterID != "" {
						norm.StarterID = cfg.Items[idx].StarterID
					}
				}
			}
		}
		upsertItem(norm)

	case "delete":
		id := strings.TrimSpace(req.ID)
		if id == "" {
			mutErr = errors.New("缺少 id")
			break
		}
		if _, ok := defaultMap[id]; ok {
			mutErr = errors.New("内置预设不可删除，请使用开关停用或还原默认")
			break
		}
		idx := slices.IndexFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID == "" && it.ID == id })
		if idx < 0 {
			mutStatus = http.StatusNotFound
			mutErr = errors.New("未找到该自定义快捷按钮")
			break
		}
		cfg.Items = slices.Delete(cfg.Items, idx, idx+1)

	case "reorder":
		if len(req.IDs) == 0 {
			mutErr = errors.New("缺少排序列表")
			break
		}
		merged, _, _ := mergePromptButtons(cfg)
		byID := make(map[string]PromptButtonConfig, len(merged))
		for _, it := range merged {
			byID[it.ID] = it
		}
		rank := 10
		seen := map[string]bool{}
		for _, id := range req.IDs {
			id = strings.TrimSpace(id)
			it, ok := byID[id]
			if !ok || seen[id] {
				continue
			}
			seen[id] = true
			it.Rank = rank
			rank += 10
			upsertItem(it)
		}
		for _, it := range merged {
			if seen[it.ID] {
				continue
			}
			it.Rank = rank
			rank += 10
			upsertItem(it)
		}

	case "reset":
		id := strings.TrimSpace(req.ID)
		if id != "" {
			if _, ok := defaultMap[id]; !ok {
				mutStatus = http.StatusNotFound
				mutErr = errors.New("未找到该内置预设")
				break
			}
			cfg.Items = slices.DeleteFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID == id })
		} else {
			cfg.Items = slices.DeleteFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID != "" })
			cfg.DefaultsEnabled = nil
		}

	case "add_starter":
		sid := strings.TrimSpace(req.StarterID)
		starters := proPromptButtonStarters()
		idx := slices.IndexFunc(starters, func(st PromptButtonStarter) bool { return st.ID == sid })
		if idx < 0 {
			mutStatus = http.StatusNotFound
			mutErr = errors.New("未找到该场景模板")
			break
		}
		if slices.ContainsFunc(cfg.Items, func(it PromptButtonConfig) bool { return it.BuiltinID == "" && it.StarterID == sid }) {
			mutStatus = http.StatusConflict
			mutErr = errors.New("该场景模板已添加，可在自定义快捷按钮中编辑")
			break
		}
		if countCustom() >= maxCustomPromptButtons {
			mutErr = fmt.Errorf("自定义快捷按钮最多 %d 个", maxCustomPromptButtons)
			break
		}
		tpl := clonePromptButton(starters[idx].Template)
		tpl.ID = "pb_" + randomToken()[:10]
		tpl.StarterID = sid
		tpl.BuiltinID = ""
		tpl.Builtin = false
		if req.Enabled != nil {
			tpl.Enabled = *req.Enabled
		}
		tpl.Rank = 1000 + (countCustom()+1)*10
		norm, err := normalizePromptButton(tpl, false)
		if err != nil {
			mutErr = err
			break
		}
		upsertItem(norm)

	case "set_prefs":
		if req.PreviewEngine != nil {
			engine, ok := normalizePreviewEngine(*req.PreviewEngine)
			if !ok {
				mutErr = fmt.Errorf("不支持的预览引擎 %q", strings.TrimSpace(*req.PreviewEngine))
				break
			}
			cfg.PreviewEngine = engine
		}
		if req.PreviewProviderID != nil {
			cfg.PreviewProviderID = strings.TrimSpace(*req.PreviewProviderID)
		}
		if req.PreviewModel != nil {
			cfg.PreviewModel = strings.TrimSpace(*req.PreviewModel)
		}
		if req.DefaultsEnabled != nil {
			v := *req.DefaultsEnabled
			cfg.DefaultsEnabled = &v
		}

	case "import":
		if req.Config == nil {
			mutErr = errors.New("缺少导入配置")
			break
		}
		inCfg := *req.Config
		if strings.TrimSpace(inCfg.Format) != promptButtonsExportFormat {
			mutErr = fmt.Errorf("不支持的导入格式 %q（需要 %q）", inCfg.Format, promptButtonsExportFormat)
			break
		}
		if inCfg.Version != promptButtonsConfigVersion {
			mutErr = fmt.Errorf("不支持的配置版本 %d（当前支持版本 %d）", inCfg.Version, promptButtonsConfigVersion)
			break
		}
		if inCfg.Items == nil {
			mutErr = errors.New("导入配置缺少 items 数组")
			break
		}
		normEngine, okEngine := normalizePreviewEngine(inCfg.PreviewEngine)
		if !okEngine {
			mutErr = fmt.Errorf("不支持的预览引擎 %q", inCfg.PreviewEngine)
			break
		}
		inCfg.PreviewEngine = normEngine
		nextItems := make([]PromptButtonConfig, 0, len(*inCfg.Items))
		customN := 0
		seenBuiltin := map[string]bool{}
		seenCustom := map[string]bool{}
		for i, rawItem := range *inCfg.Items {
			rawItem.BuiltinID = strings.TrimSpace(rawItem.BuiltinID)
			rawItem.ID = strings.TrimSpace(rawItem.ID)
			isBuiltin := rawItem.BuiltinID != ""
			if isBuiltin {
				if retiredBuiltinPromptButtons[rawItem.BuiltinID] {
					continue
				}
				if _, ok := defaultMap[rawItem.BuiltinID]; !ok {
					mutErr = fmt.Errorf("第 %d 项引用了未知的内置预设 ID %q", i+1, rawItem.BuiltinID)
					break
				}
				if seenBuiltin[rawItem.BuiltinID] {
					mutErr = fmt.Errorf("导入配置包含重复的内置预设 ID %q", rawItem.BuiltinID)
					break
				}
				if rawItem.ID != "" && rawItem.ID != rawItem.BuiltinID {
					mutErr = fmt.Errorf("内置预设「%s」的 id 与 builtin_id 不一致", rawItem.BuiltinID)
					break
				}
				seenBuiltin[rawItem.BuiltinID] = true
			} else {
				if customN >= maxCustomPromptButtons {
					mutErr = fmt.Errorf("导入的自定义快捷按钮超过 %d 个上限", maxCustomPromptButtons)
					break
				}
				if rawItem.ID != "" {
					if _, reserved := defaultMap[rawItem.ID]; reserved {
						mutErr = fmt.Errorf("自定义按钮不能使用保留的内置预设 ID %q", rawItem.ID)
						break
					}
					if !promptButtonIDRe.MatchString(rawItem.ID) {
						mutErr = fmt.Errorf("第 %d 项按钮 ID %q 格式不合法", i+1, rawItem.ID)
						break
					}
					if seenCustom[rawItem.ID] {
						mutErr = fmt.Errorf("导入配置包含重复的按钮 ID %q", rawItem.ID)
						break
					}
				} else {
					rawItem.ID = "pb_" + randomToken()[:10]
				}
				seenCustom[rawItem.ID] = true
				customN++
			}
			if req.PauseImported && !isBuiltin {
				rawItem.Enabled = false
			}
			norm, err := normalizePromptButton(rawItem, isBuiltin)
			if err != nil {
				mutErr = fmt.Errorf("按钮「%s」配置无效：%w", rawItem.Label, err)
				break
			}
			nextItems = append(nextItems, norm)
		}
		if mutErr != nil {
			break
		}
		if inCfg.DefaultsVersion < promptButtonsDefaultsVersion {
			migrated := migratePromptButtonsConfig(PromptButtonsConfig{
				Version:         inCfg.Version,
				DefaultsVersion: inCfg.DefaultsVersion,
				DefaultsEnabled: inCfg.DefaultsEnabled,
				Items:           nextItems,
			})
			nextItems = migrated.Items
		}
		cfg.PreviewEngine = inCfg.PreviewEngine
		cfg.PreviewProviderID = strings.TrimSpace(inCfg.PreviewProviderID)
		cfg.PreviewModel = strings.TrimSpace(inCfg.PreviewModel)
		cfg.DefaultsEnabled = inCfg.DefaultsEnabled
		cfg.Items = nextItems

	default:
		mutErr = fmt.Errorf("不支持的操作 %q", action)
	}

	if mutErr != nil {
		s.promptButtonsMu.Unlock()
		writeJSON(w, mutStatus, map[string]string{"error": mutErr.Error()})
		return
	}

	if err := s.savePromptButtonsLocked(cfg); err != nil {
		s.promptButtonsMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存配置失败：" + err.Error()})
		return
	}
	cfg = s.loadPromptButtonsLocked()
	view := s.buildPromptButtonsViewLocked(cfg)
	s.promptButtonsMu.Unlock()

	if curSup != nil {
		curSup.changed()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) refinePromptButtonSuggestionWithAI(ctx context.Context, desc string, base PromptButtonConfig) (PromptButtonConfig, bool) {
	ext := s.currentExt()
	prefs := s.promptButtonsPreviewPrefs()
	p, apiKey, chosenModel, ready := resolveSmallModelPreviewTargetWithExt(ext, prefs)
	if !ready {
		return base, false
	}
	const budget = 12 * time.Second
	sys := "You configure a Duomu shortcut button. Return ONLY valid JSON with keys: label (<=16 chars), icon (lucide kebab-case), tone (analysis|language|review|error), mode (draft|fill|preview), input_source (\"\"|draft|latest), mounts ({dock: none|top|tools|left|right|finder, session_scope: \"\"|main|single|dev, message: bool, selection: bool, selection_in: [chat|doc|file|inbox], code: bool, inbox: \"\"|ai|duomu|github}), prompt (concise Chinese instruction)."
	sm := ext.smallModel
	var perAttempt time.Duration
	if sm.hasEligibleBackup(p.ID, chosenModel) {
		perAttempt = budget / 2
	}
	var parsed PromptButtonConfig
	_, err := sm.callWithFallback(ctx, smallModelFallbackOpts{
		primaryProvider:      p,
		primaryAPIKey:        apiKey,
		primaryModel:         chosenModel,
		machine:              sm.defaultMachine(),
		caller:               promptButtonsCaller,
		sysPrompt:            sys,
		userPrompt:           desc,
		maxTokens:            smallModelDefaultMaxTokens,
		perAttemptTimeout:    perAttempt,
		backupAttemptTimeout: perAttempt,
		totalBudget:          budget,
		alertOnAllFailed:     sm.hasConfiguredBackup(p.ID, chosenModel),
		validateReply: func(reply string) error {
			raw := strings.TrimSpace(reply)
			if start, end := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}'); start >= 0 && end > start {
				raw = raw[start : end+1]
			}
			parsed = PromptButtonConfig{}
			return json.Unmarshal([]byte(raw), &parsed)
		},
	})
	if err != nil {
		return base, false
	}
	parsed.Enabled = true
	norm, err := normalizePromptButton(parsed, false)
	if err != nil {
		return base, false
	}
	return norm, true
}

func (s *Server) resolveSmallModelPreviewTarget(prefs promptButtonsPreviewPrefs) (SmallModelProvider, string, string, bool) {
	return resolveSmallModelPreviewTargetWithExt(s.currentExt(), prefs)
}

func resolveSmallModelPreviewTargetWithExt(ext *extHost, prefs promptButtonsPreviewPrefs) (SmallModelProvider, string, string, bool) {
	if ext == nil || ext.smallModel == nil || !ext.featureOn(featureSmallModel) {
		return SmallModelProvider{}, "", "", false
	}
	sm := ext.smallModel
	pickModel := func(p SmallModelProvider, preferred string) string {
		preferred = strings.TrimSpace(preferred)
		if preferred != "" && (len(p.Models) == 0 || slices.Contains(p.Models, preferred)) {
			return preferred
		}
		if strings.TrimSpace(p.DefaultModel) != "" {
			return strings.TrimSpace(p.DefaultModel)
		}
		if len(p.Models) > 0 {
			return strings.TrimSpace(p.Models[0])
		}
		return ""
	}
	if pid := strings.TrimSpace(prefs.PreviewProviderID); pid != "" {
		if p, key, ok := sm.providerWithSecret(pid); ok && strings.TrimSpace(key) != "" {
			if m := pickModel(p, prefs.PreviewModel); m != "" {
				return p, key, m, true
			}
		}
	}
	for _, p := range sm.listProviders() {
		full, key, ok := sm.providerWithSecret(p.ID)
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		if m := pickModel(full, ""); m != "" {
			return full, key, m, true
		}
	}
	return SmallModelProvider{}, "", "", false
}

func (s *Server) runSmallModelPreview(ctx context.Context, quote, question string, prefs promptButtonsPreviewPrefs) (reply, model string, ok bool, err error) {
	ext := s.currentExt()
	p, apiKey, chosenModel, ready := resolveSmallModelPreviewTargetWithExt(ext, prefs)
	if !ready {
		return "", "", false, nil
	}
	payload, merr := json.Marshal(map[string]any{"quote": quote, "question": question})
	if merr != nil {
		return "", "", true, merr
	}
	totalTO := promptPreviewSmallModelBudget
	if totalTO <= 0 {
		totalTO = promptPreviewSmallModelTO
	}
	sm := ext.smallModel
	machine := sm.defaultMachine()
	var perAttempt, backupAttempt time.Duration
	hasConfigured := sm.hasConfiguredBackup(p.ID, chosenModel)
	if sm.hasEligibleBackup(p.ID, chosenModel) {
		perAttempt = min(20*time.Second, max(totalTO*4/9, 20*time.Millisecond))
		backupAttempt = max(totalTO-perAttempt, 20*time.Millisecond)
	}
	res, callErr := sm.callWithFallback(ctx, smallModelFallbackOpts{
		primaryProvider:      p,
		primaryAPIKey:        apiKey,
		primaryModel:         chosenModel,
		machine:              machine,
		caller:               promptButtonsCaller,
		sysPrompt:            asidePreamble,
		userPrompt:           string(payload),
		maxTokens:            promptPreviewMaxTokens,
		perAttemptTimeout:    perAttempt,
		backupAttemptTimeout: backupAttempt,
		totalBudget:          totalTO,
		alertOnAllFailed:     hasConfigured,
	})
	if callErr != nil {
		return "", chosenModel, true, callErr
	}
	return strings.TrimSpace(res.Reply), res.Model, true, nil
}

func (s *Server) runSmallModelPreviewStream(ctx context.Context, quote, question string, prefs promptButtonsPreviewPrefs, onStart func(model string) error, onDelta func(string) error) (reply, model string, tried bool, emitted bool, err error) {
	ext := s.currentExt()
	p, apiKey, chosenModel, ready := resolveSmallModelPreviewTargetWithExt(ext, prefs)
	if !ready {
		return "", "", false, false, nil
	}
	payload, merr := json.Marshal(map[string]any{"quote": quote, "question": question})
	if merr != nil {
		return "", chosenModel, true, false, merr
	}
	totalTO := promptPreviewSmallModelBudget
	if totalTO <= 0 {
		totalTO = promptPreviewSmallModelTO
	}
	sm := ext.smallModel
	machine := sm.defaultMachine()
	var perAttempt, backupAttempt time.Duration
	hasConfigured := sm.hasConfiguredBackup(p.ID, chosenModel)
	if sm.hasEligibleBackup(p.ID, chosenModel) {
		perAttempt = min(20*time.Second, max(totalTO*4/9, 20*time.Millisecond))
		backupAttempt = max(totalTO-perAttempt, 20*time.Millisecond)
	}
	res, streamEmitted, callErr := sm.callStreamWithFallback(ctx, smallModelFallbackOpts{
		primaryProvider:      p,
		primaryAPIKey:        apiKey,
		primaryModel:         chosenModel,
		machine:              machine,
		caller:               promptButtonsCaller,
		sysPrompt:            asidePreamble,
		userPrompt:           string(payload),
		maxTokens:            promptPreviewMaxTokens,
		perAttemptTimeout:    perAttempt,
		backupAttemptTimeout: backupAttempt,
		totalBudget:          totalTO,
		alertOnAllFailed:     hasConfigured,
	}, onStart, onDelta)
	if callErr != nil {
		return strings.TrimSpace(res.Reply), res.Model, true, streamEmitted, callErr
	}
	return strings.TrimSpace(res.Reply), res.Model, true, streamEmitted, nil
}

// superPromptPreview is a dedicated read-only preview endpoint for prompt
// buttons. It honors the configured preview engine (small-model with automatic
// safe fallback to Router) and streams chunks incrementally when requested.
func (s *Server) superPromptPreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Quote    string `json:"quote"`
		Question string `json:"question"`
		Stream   bool   `json:"stream,omitempty"`
	}
	if !decode(w, r, &body) {
		return
	}
	if ext := s.currentExt(); ext != nil && !ext.featureOn(featurePromptButtons) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "快捷按钮已关闭"})
		return
	}
	a := asideRequest{Quote: body.Quote, Question: body.Question, Preview: true}
	prompt := a.prompt()
	if prompt == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请检查选文和问题长度"})
		return
	}

	wantStream := body.Stream || strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	if wantStream {
		s.streamPromptPreview(r.Context(), w, a, prompt)
		return
	}

	s.writePromptPreviewJSON(r.Context(), w, a, prompt)
}

func (s *Server) writePromptPreviewJSON(ctx context.Context, w http.ResponseWriter, a asideRequest, prompt string) {
	reply, model, engine, fallback, statusCode, errCode, errMsg := s.executePromptPreview(ctx, a, prompt)
	if errMsg != "" {
		resp := map[string]string{"error": errMsg}
		if errCode != "" {
			resp["code"] = errCode
		}
		writeJSON(w, statusCode, resp)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	out := map[string]any{"reply": reply, "model": model, "engine": engine}
	if fallback {
		out["fallback"] = true
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) streamPromptPreview(ctx context.Context, w http.ResponseWriter, a asideRequest, prompt string) {
	ctx, cancel := context.WithTimeout(ctx, asideTimeout)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)

	writeEvent := func(event string, data any) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		buf.WriteString("event: ")
		buf.WriteString(event)
		buf.WriteString("\ndata: ")
		buf.Write(raw)
		buf.WriteString("\n\n")
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	prefs := s.promptButtonsPreviewPrefs()
	fallback := false
	trySmall := prefs.PreviewEngine == promptPreviewEngineSmall || prefs.PreviewEngine == promptPreviewEngineAuto
	autoSmall := prefs.PreviewEngine == promptPreviewEngineAuto
	if trySmall {
		var writeErr error
		metaSent := false
		sentModel := ""
		if _, _, chosenModel, ready := s.resolveSmallModelPreviewTarget(prefs); ready {
			writeErr = writeEvent("meta", map[string]any{"model": chosenModel, "engine": promptPreviewEngineSmall, "fallback": false})
			if writeErr != nil || ctx.Err() != nil {
				return
			}
			metaSent = true
			sentModel = chosenModel
		}
		smReply, smModel, tried, emitted, smErr := s.runSmallModelPreviewStream(
			ctx, a.Quote, a.Question, prefs,
			func(model string) error {
				if metaSent && model == sentModel {
					return nil
				}
				metaSent = true
				sentModel = model
				writeErr = writeEvent("meta", map[string]any{"model": model, "engine": promptPreviewEngineSmall, "fallback": false})
				return writeErr
			},
			func(delta string) error {
				writeErr = writeEvent("chunk", map[string]string{"delta": delta})
				return writeErr
			},
		)
		if writeErr != nil || ctx.Err() != nil {
			return
		}
		if tried && smErr == nil && smReply != "" {
			_ = writeEvent("done", map[string]any{"reply": smReply, "model": smModel, "engine": promptPreviewEngineSmall, "fallback": false})
			return
		}
		if errors.Is(smErr, errSmallModelTruncated) {
			_ = writeEvent("error", map[string]any{"error": smErr.Error(), "code": "truncated", "truncated": true})
			return
		}
		if emitted {
			// Stream already emitted partial small-model chunks; report stream interruption rather than mixing engines.
			msg := "流式预览中断，请重试"
			if smErr != nil {
				if safe := summarizeSmallModelErrorForNotice(smErr, "", ""); safe != "" {
					msg = safe
				}
			}
			_ = writeEvent("error", map[string]string{"error": msg})
			return
		}
		if tried && smErr != nil {
			log.Printf("prompt-preview stream: small-model failed (%s), falling back to router", summarizeSmallModelErrorForNotice(smErr, "", ""))
		}
		if !autoSmall || tried {
			fallback = true
		}
	}

	var rWriteErr error
	rReply, rModel, _, _, errCode, errMsg := s.runRouterPreviewStream(
		ctx, prompt,
		func(model string) error {
			rWriteErr = writeEvent("meta", map[string]any{"model": model, "engine": "router", "fallback": fallback})
			return rWriteErr
		},
		func(delta string) error {
			rWriteErr = writeEvent("chunk", map[string]string{"delta": delta})
			return rWriteErr
		},
	)
	if rWriteErr != nil || ctx.Err() != nil {
		return
	}
	if errMsg != "" {
		payload := map[string]any{"error": errMsg, "code": errCode}
		if errCode == "truncated" {
			payload["truncated"] = true
		}
		_ = writeEvent("error", payload)
		return
	}
	_ = writeEvent("done", map[string]any{"reply": rReply, "model": rModel, "engine": "router", "fallback": fallback})
}

// fastPreviewEffort caps Router preview reasoning effort to "low" on Codex,
// Claude, and effort-capable Antigravity models so one-shot previews stream
// their first token quickly instead of spending 10-30s on deep reasoning.
func fastPreviewEffort(router routerView) string {
	bin := kinds[router.Kind]
	switch bin {
	case "codex", "claude":
	case "agy":
		if _, lvl := agySplit(router.Model); lvl != "" || !agyTakesEffort(router.Model) {
			return router.Effort
		}
	default:
		return router.Effort
	}
	switch strings.ToLower(strings.TrimSpace(router.Effort)) {
	case "", "medium", "high", "xhigh", "max":
		return "low"
	default:
		return router.Effort
	}
}

func previewRouterErrorMessage(err error, emitted bool) string {
	if errors.Is(err, errSmallModelTruncated) {
		return strings.TrimPrefix(err.Error(), errSmallModelTruncated.Error()+": ")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "预览生成超时，请点击重试，或在「接入 → 快捷按钮」切换更快的轻量小模型"
	}
	if emitted {
		if err != nil && strings.TrimSpace(err.Error()) != "" {
			return "流式预览未完成：" + clip(oneLine(err.Error()), 140)
		}
		return "调度模型流式预览中断，请重试"
	}
	if err != nil && strings.TrimSpace(err.Error()) != "" {
		return "调度模型返回异常：" + clip(oneLine(err.Error()), 140)
	}
	return "调度模型没有回答，请稍后重试"
}

func (s *Server) runRouterPreviewStream(ctx context.Context, prompt string, onStart func(model string) error, onDelta func(string) error) (reply, model string, emitted bool, status int, code, errMsg string) {
	router := s.superState(ctx).Router
	if !asideSupports(kinds[router.Kind]) {
		return "", "", false, http.StatusConflict, "aside_unsupported_engine", "侧边聊天只支持 Codex、Claude 或 Antigravity 调度"
	}
	select {
	case asideSlots <- struct{}{}:
		defer func() { <-asideSlots }()
	default:
		return "", "", false, http.StatusTooManyRequests, "", "侧边聊天正在忙，请稍后重试"
	}
	started := false
	ensureStarted := func() error {
		if started {
			return nil
		}
		started = true
		if onStart != nil {
			return onStart(router.Model)
		}
		return nil
	}
	// Emit meta immediately so the browser shows which model is generating right away.
	if err := ensureStarted(); err != nil {
		return "", router.Model, false, http.StatusOK, "", ""
	}
	run := asideRun{Kind: router.Kind, Alias: router.Alias, Model: router.Model, Effort: fastPreviewEffort(router), Prompt: prompt, Preview: true}
	rReply, err := s.asideStreamOn(ctx, router.Machine, run, func(delta string) error {
		if delta == "" {
			return nil
		}
		if err := ensureStarted(); err != nil {
			return err
		}
		emitted = true
		if onDelta != nil {
			return onDelta(delta)
		}
		return nil
	})
	if err != nil || strings.TrimSpace(rReply) == "" {
		log.Printf("aside stream on %q: %v", router.Machine, err)
		errCode := ""
		if errors.Is(err, errSmallModelTruncated) {
			errCode = "truncated"
		}
		return strings.TrimSpace(rReply), router.Model, emitted, http.StatusBadGateway, errCode, previewRouterErrorMessage(err, emitted)
	}
	return strings.TrimSpace(rReply), router.Model, emitted, http.StatusOK, "", ""
}

func (s *Server) runRouterPreview(ctx context.Context, prompt string) (reply, model string, status int, code, errMsg string) {
	router := s.superState(ctx).Router
	if !asideSupports(kinds[router.Kind]) {
		return "", "", http.StatusConflict, "aside_unsupported_engine", "侧边聊天只支持 Codex、Claude 或 Antigravity 调度"
	}
	select {
	case asideSlots <- struct{}{}:
		defer func() { <-asideSlots }()
	default:
		return "", "", http.StatusTooManyRequests, "", "侧边聊天正在忙，请稍后重试"
	}
	run := asideRun{Kind: router.Kind, Alias: router.Alias, Model: router.Model, Effort: fastPreviewEffort(router), Prompt: prompt, Preview: true}
	rReply, err := s.asideOn(ctx, router.Machine, run)
	if err != nil || strings.TrimSpace(rReply) == "" {
		log.Printf("aside on %q: %v", router.Machine, err)
		return "", "", http.StatusBadGateway, "", previewRouterErrorMessage(err, false)
	}
	return strings.TrimSpace(rReply), router.Model, http.StatusOK, "", ""
}

func (s *Server) executePromptPreview(ctx context.Context, a asideRequest, prompt string) (reply, model, engine string, fallback bool, status int, code, errMsg string) {
	ctx, cancel := context.WithTimeout(ctx, asideTimeout)
	defer cancel()

	prefs := s.promptButtonsPreviewPrefs()
	trySmall := prefs.PreviewEngine == promptPreviewEngineSmall || prefs.PreviewEngine == promptPreviewEngineAuto
	autoSmall := prefs.PreviewEngine == promptPreviewEngineAuto
	if trySmall {
		smReply, smModel, tried, smErr := s.runSmallModelPreview(ctx, a.Quote, a.Question, prefs)
		if tried && smErr == nil && smReply != "" {
			return smReply, smModel, promptPreviewEngineSmall, false, http.StatusOK, "", ""
		}
		if tried && smErr != nil {
			log.Printf("prompt-preview: small-model failed (%s), falling back to router", summarizeSmallModelErrorForNotice(smErr, "", ""))
		}
		if !autoSmall || tried {
			fallback = true
		}
	}

	rReply, rModel, st, errCode, errMsg := s.runRouterPreview(ctx, prompt)
	if errMsg != "" {
		return "", "", "router", fallback, st, errCode, errMsg
	}
	return rReply, rModel, "router", fallback, http.StatusOK, "", ""
}

// transcriptLastTurnToolError reports whether the latest turn in msgs ended
// with a failed tool call (e.g. non-zero exit code or is_error: true) without
// a subsequent passing tool call.
func transcriptLastTurnToolError(msgs []*Message) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil {
			continue
		}
		if m.Kind == "user" {
			break
		}
		if m.Kind == "tool" {
			return m.Error || m.ToolFailure != ""
		}
	}
	return false
}

// detectTranscriptLastTurnError inspects a local agent JSONL log and reports
// whether the most recent turn ended with a failed tool call.
func detectTranscriptLastTurnError(logPath, kind string) bool {
	if logPath == "" {
		return false
	}
	f, err := os.Open(logPath)
	if err != nil {
		return false
	}
	defer f.Close()
	tr := &transcript{format: kinds[kind], tools: make(map[string]*Message)}
	if tr.format == "" {
		tr.format = kind
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		tr.line(sc.Bytes())
	}
	return transcriptLastTurnToolError(tr.view())
}

func (sp *Super) workerRemoteTurnToolError(ctx context.Context, machine, pane, session string) (bool, string) {
	c, err := sp.s.herdr.Client(machine)
	if err != nil {
		return false, ""
	}
	q := url.Values{}
	q.Set("screen", "0")
	q.Set("outcome", "1")
	if session != "" {
		q.Set("session", session)
	}
	u := "http://node/api/panes/" + url.PathEscape(pane) + "/last?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, ""
	}
	resp, err := c.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, ""
	}
	var out struct {
		LastTurnToolError bool   `json:"last_turn_tool_error"`
		Session           string `json:"session"`
		Pane              string `json:"pane"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) != nil {
		return false, ""
	}
	usedSession := strings.TrimSpace(out.Session)
	if session != "" && usedSession != session {
		return false, ""
	}
	if out.Pane != "" && out.Pane != pane {
		return false, ""
	}
	return out.LastTurnToolError, usedSession
}

func (sp *Super) workerLocalTurnToolError(ctx context.Context, kind, paneID, cwd, session string) (bool, string) {
	normKind := kinds[kind]
	if normKind == "" {
		normKind = kind
	}
	var info struct {
		Agent agentDetail `json:"agent"`
	}
	hasAgent := false
	actualSession := ""
	if paneID != "" && sp.s.herdr != nil && sp.s.herdr.Call(ctx, "agent.get", map[string]any{"target": paneID}, &info) == nil {
		hasAgent = true
		if info.Agent.Session != nil {
			actualSession = strings.TrimSpace(info.Agent.Session.Value)
		}
		if session != "" && actualSession != "" && actualSession != session {
			return false, ""
		}
	}
	usedSession := actualSession
	var tr *transcript
	if session != "" {
		usedSession = session
		if path, format := sp.s.findTranscript(normKind, "id", session, paneID, cwd); path != "" {
			tr = newTranscript(path, format)
		}
		if tr == nil && hasAgent {
			if info.Agent.Session == nil {
				info.Agent.Session = &agentSession{Kind: "id", Value: session}
			}
			tr = sp.s.transcriptFor("outcome:"+paneID, paneID, info.Agent, map[string]*transcript{})
		}
	} else if hasAgent {
		tr = sp.s.transcriptFor("outcome:"+paneID, paneID, info.Agent, map[string]*transcript{})
	}
	if tr == nil {
		return false, ""
	}
	if err := tr.load(ctx, nil, false); err != nil {
		return false, ""
	}
	page, _ := tr.publicPage()
	return transcriptLastTurnToolError(page.Messages), usedSession
}

func (sp *Super) inspectWorkerTurnOutcome(ctx context.Context, w *Worker) {
	if sp == nil || sp.s == nil || w == nil || ctx.Err() != nil {
		return
	}
	sp.mu.Lock()
	cur := sp.st.Workers[w.Name]
	if cur == nil || cur != w || cur.Background != nil || cur.LastTurnOutcome != "" || cur.Status == "working" {
		sp.mu.Unlock()
		return
	}
	kind, cwd, session, paneID := cur.Kind, cur.Cwd, cur.Session, cur.PaneID
	gen, compSeq, turnAt := workerGeneration(cur), cur.CompletionSeq, cur.TurnAt
	sp.mu.Unlock()

	if session == "" && paneID == "" {
		return
	}
	var failed bool
	var usedSession string
	if pane, machine := split(paneID); machine != "" {
		failed, usedSession = sp.workerRemoteTurnToolError(ctx, machine, pane, session)
	} else {
		failed, usedSession = sp.workerLocalTurnToolError(ctx, kind, paneID, cwd, session)
	}
	if !failed {
		return
	}
	if session != "" && usedSession != "" && usedSession != session {
		return
	}

	sp.mu.Lock()
	cur = sp.st.Workers[w.Name]
	if cur != nil && workerGeneration(cur) == gen && cur.PaneID == paneID && cur.Status != "working" &&
		cur.LastTurnOutcome == "" && cur.CompletionSeq == compSeq && cur.TurnAt.Equal(turnAt) &&
		(session == "" || cur.Session == session) &&
		(usedSession == "" || cur.Session == "" || cur.Session == usedSession) {
		cur.LastTurnOutcome = "error"
		sp.changed()
	}
	sp.mu.Unlock()
}
