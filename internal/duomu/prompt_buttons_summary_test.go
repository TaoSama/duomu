package duomu

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestSummaryPromptMigrationKeepsUserEdits(t *testing.T) {
	defs := defaultPromptButtons()
	def := defs[slices.IndexFunc(defs, func(d PromptButtonConfig) bool { return d.ID == "summary" })]
	stored := func(edit func(*PromptButtonConfig)) []PromptButtonConfig {
		it := clonePromptButton(def)
		it.Prompt, it.PromptSingle = legacyDefaultSummaryPrompt, legacyDefaultSummaryPromptSingle
		edit(&it)
		return []PromptButtonConfig{it}
	}
	for _, tc := range []struct {
		name           string
		items          []PromptButtonConfig
		prompt, single string
	}{
		{"untouched", nil, def.Prompt, def.PromptSingle},
		{"reordered", stored(func(it *PromptButtonConfig) { it.Rank = 10 }), def.Prompt, def.PromptSingle},
		{"switched off", stored(func(it *PromptButtonConfig) { it.Enabled = false }), def.Prompt, def.PromptSingle},
		{"both edited", stored(func(it *PromptButtonConfig) { it.Prompt, it.PromptSingle = "mine", "mine too" }), "mine", "mine too"},
		{"one word added", stored(func(it *PromptButtonConfig) { it.Prompt += " extra" }), legacyDefaultSummaryPrompt + " extra", def.PromptSingle},
		{"single edited", stored(func(it *PromptButtonConfig) { it.PromptSingle = "mine" }), def.Prompt, "mine"},
	} {
		for _, version := range []int{0, 2} {
			cfg := PromptButtonsConfig{Version: promptButtonsConfigVersion, DefaultsVersion: version, Items: tc.items}
			merged, _, _ := mergePromptButtons(cfg)
			got := merged[slices.IndexFunc(merged, func(it PromptButtonConfig) bool { return it.ID == "summary" })]
			if got.Prompt != tc.prompt || got.PromptSingle != tc.single {
				t.Errorf("%s from version %d: prompt=%q single=%q", tc.name, version, got.Prompt, got.PromptSingle)
			}
			if len(tc.items) > 0 && version == 2 && (got.Rank != tc.items[0].Rank || got.Enabled != tc.items[0].Enabled) {
				t.Errorf("%s lost its rank or switch: %+v", tc.name, got)
			}
		}
	}

	for _, tc := range []struct {
		name         string
		version      int
		prompt, want string
	}{
		{"version 3 default stored by a reorder", 3, v3DefaultSummaryPrompt, def.Prompt},
		{"version 3 default with an edit", 3, v3DefaultSummaryPrompt + " extra", v3DefaultSummaryPrompt + " extra"},
		{"oldest text put back on version 3", 3, legacyDefaultSummaryPrompt, legacyDefaultSummaryPrompt},
		{"version 3 text put back on version 4", 4, v3DefaultSummaryPrompt, v3DefaultSummaryPrompt},
	} {
		items := stored(func(it *PromptButtonConfig) { it.Rank, it.Prompt, it.PromptSingle = 10, tc.prompt, "mine" })
		got := migratePromptButtonsConfig(PromptButtonsConfig{DefaultsVersion: tc.version, Items: items}).Items[0]
		if got.Prompt != tc.want || got.PromptSingle != "mine" || got.Rank != 10 {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}

	// The page shows English only while the hub's text equals its own default.
	web, err := os.ReadFile("../../web/prompt-buttons-presets.js")
	must(t, err)
	for _, text := range []string{def.Prompt, def.PromptSingle} {
		if !strings.Contains(string(web), "`"+strings.ReplaceAll(text, "`", "\\`")+"`") {
			t.Errorf("web preset differs from the hub default: %q", text)
		}
	}
}
