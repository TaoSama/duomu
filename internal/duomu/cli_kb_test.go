package duomu

import "testing"

// parseKBCLIArgsForTest exercises the same flag sets the production CLI uses,
// so the router manual contract test can prove every documented flag parses.
func parseKBCLIArgsForTest(sub string, argv []string) error {
	switch sub {
	case "list":
		_, err := parseKBListArgs(argv)
		return err
	case "search":
		_, err := parseKBSearchArgs(argv)
		return err
	case "note":
		_, err := parseKBNoteArgs(argv)
		return err
	default:
		return errKBUnknownField
	}
}

func TestKBCLIParseHelpers(t *testing.T) {
	list, err := parseKBListArgs([]string{"--kind", "chat", "--limit", "7"})
	if err != nil || list.Kind != "chat" || list.Limit != 7 {
		t.Fatalf("list params = %+v err=%v", list, err)
	}
	search, err := parseKBSearchArgs([]string{"--kind", "doc", "--json", "alpha", "beta"})
	if err != nil || search.Kind != "doc" || !search.JSON || search.Query != "alpha beta" {
		t.Fatalf("search params = %+v err=%v", search, err)
	}
	if _, err := parseKBSearchArgs(nil); err == nil {
		t.Fatal("search without a query must fail")
	}
	note, err := parseKBNoteArgs([]string{"-id", "obj-1", "hello", "world"})
	if err != nil || note.ObjectID != "obj-1" || note.Text != "hello world" {
		t.Fatalf("note params = %+v err=%v", note, err)
	}
	if _, err := parseKBNoteArgs([]string{"orphan text"}); err == nil {
		t.Fatal("note without -id must fail")
	}
}
