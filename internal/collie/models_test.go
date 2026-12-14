package collie

import (
	"slices"
	"testing"
)

func TestAliasLabel(t *testing.T) {
	for id, want := range map[string]string{
		"fable": "Fable", "opus": "Opus", "": "",
		"claude-opus-5-5": "", "opus[1m]": "", "gpt-5.1": "",
	} {
		if got := aliasLabel(id); got != want {
			t.Errorf("aliasLabel(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestUnionEffortsKeepsPersistent(t *testing.T) {
	got := unionEfforts([]ModelOpt{
		{ID: "gpt-6.2-sol", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}},
		{ID: "gpt-6.3-astra", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}},
	})
	want := []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}
	if !slices.Equal(got, want) {
		t.Fatalf("unionEfforts = %v, want %v", got, want)
	}
}

func TestCodexEffortsFollowTheDefaultModel(t *testing.T) {
	models := []ModelOpt{
		{ID: "gpt-6.3-astra", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}},
		{ID: "gpt-6.2-sol", Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}},
	}
	for def, want := range map[string][]string{
		"gpt-6.2-sol":   {"low", "medium", "high", "xhigh", "max", "ultra"},
		"gpt-6.3-astra": {"low", "medium", "high", "xhigh", "max", "ultra", "persistent"},
		"unlisted":      {"low", "medium", "high", "xhigh", "max", "ultra", "persistent"},
	} {
		info := &ModelInfo{Kind: "codex", Models: models, Default: def, Efforts: allEfforts}
		codexEfforts(info)
		if !slices.Equal(info.Efforts, want) {
			t.Errorf("default %s: efforts = %v, want %v", def, info.Efforts, want)
		}
	}
}
