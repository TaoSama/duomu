package duomu

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkingReactionDefaultAndInvalidFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stored string
		want   string
	}{
		{name: "empty uses default", want: defaultWorkingReaction},
		{name: "blank uses default", stored: "   ", want: defaultWorkingReaction},
		{name: "legacy OnIt", stored: "OnIt", want: "OnIt"},
		{name: "custom key", stored: "DONE", want: "DONE"},
		{name: "surrounding space is trimmed", stored: " THUMBSUP ", want: "THUMBSUP"},
		{name: "longest key", stored: strings.Repeat("A", 64), want: strings.Repeat("A", 64)},
		{name: "hyphen", stored: "tenant-custom", want: defaultWorkingReaction},
		{name: "dot", stored: "bad.key", want: defaultWorkingReaction},
		{name: "space inside", stored: "DONE KEY", want: defaultWorkingReaction},
		{name: "non ascii", stored: "在做了", want: defaultWorkingReaction},
		{name: "too long", stored: strings.Repeat("A", 65), want: defaultWorkingReaction},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := Settings{ExtWorkingReaction: tc.stored}
			if got := set.workingReaction(); got != tc.want {
				t.Fatalf("workingReaction() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtWorkingReactionSettingsValidateAndPersist(t *testing.T) {
	srv := &Server{}
	sp, _, _ := newExtTestHubOn(t, srv)
	post := func(body string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/ext/settings", strings.NewReader(body))
		srv.extSaveSettings(w, r)
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response %q: %v", w.Body.String(), err)
		}
		return w.Code, got
	}

	code, got := post(`{"working_reaction":" DONE "}`)
	if code != http.StatusOK || got["working_reaction"] != "DONE" {
		t.Fatalf("save working reaction = %d %+v", code, got)
	}
	sp.flush()
	loaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Settings.ExtWorkingReaction != "DONE" {
		t.Fatalf("working reaction did not survive reload: %+v", loaded.Settings)
	}

	for _, body := range []string{
		`{"working_reaction":"bad-key"}`,
		`{"working_reaction":"bad.key"}`,
		`{"working_reaction":"DONE KEY"}`,
		`{"working_reaction":"在做了"}`,
		`{"working_reaction":"` + strings.Repeat("A", 65) + `"}`,
	} {
		if code, got := post(body); code != http.StatusBadRequest || got["error"] == "" {
			t.Errorf("invalid working reaction %s = %d %+v", body, code, got)
		}
	}
	if sp.st.Settings.ExtWorkingReaction != "DONE" {
		t.Fatalf("a rejected update changed the working reaction: %+v", sp.st.Settings)
	}

	if code, got := post(`{"working_reaction":""}`); code != http.StatusOK || got["working_reaction"] != "" {
		t.Fatalf("clear working reaction = %d %+v", code, got)
	}
	if got := sp.st.Settings.workingReaction(); got != defaultWorkingReaction {
		t.Fatalf("cleared setting resolves to %q, want %q", got, defaultWorkingReaction)
	}
}
