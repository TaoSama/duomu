package duomu

import (
	"encoding/json"
	"os"
	"testing"
)

// The page shows matches from messages it already holds before the hub answers
// (web/app-search-instant.js). Both sides check this file, so a row keeps its
// text when the hub's answer replaces it.
func TestSearchSnippetSharedCases(t *testing.T) {
	raw, err := os.ReadFile("../../scripts/test/search-snippet-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ Name, Role, Text, Query, Snippet string }
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no shared cases")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got := entrySearchSnippet(&Entry{Role: c.Role, Text: c.Text}, searchQueryTerms(c.Query))
			if got != c.Snippet {
				t.Fatalf("snippet = %q, want %q", got, c.Snippet)
			}
		})
	}
}
