package duomu

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeCodexHomeFixture creates one Codex root with a dated rollout and an
// optional session_index line. It mirrors the layout codexRoots discovers.
func writeCodexHomeFixture(t *testing.T, root, id, cwd, indexLine string) string {
	t.Helper()
	day := filepath.Join(root, "sessions", "2026", "12", "10")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(day, "rollout-"+id+".jsonl")
	meta := `{"type":"session_meta","payload":{"cwd":"` + cwd + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	if indexLine != "" {
		f, err := os.OpenFile(filepath.Join(root, "session_index.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(indexLine + "\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestCodexRootsPrimaryFirstAndSortedVariants(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	for _, name := range []string{".codex", ".codex-zeta", ".codex-alpha", ".codex-openai"} {
		if err := os.Mkdir(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := codexRoots(home)
	want := []string{
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".codex-alpha"),
		filepath.Join(home, ".codex-openai"),
		filepath.Join(home, ".codex-zeta"),
	}
	if len(got) != len(want) {
		t.Fatalf("codexRoots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("codexRoots[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestCodexRootsSkipsFilesBrokenSymlinksAndDedups(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A regular file matching the prefix is not a config home.
	if err := os.WriteFile(filepath.Join(home, ".codex-regular"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A broken symlink fails Stat and is skipped.
	if err := os.Symlink(filepath.Join(home, "does-not-exist"), filepath.Join(home, ".codex-broken")); err != nil {
		t.Fatal(err)
	}
	// A symlink to a real directory is a valid variant home.
	target := filepath.Join(home, ".codex-real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".codex-link")); err != nil {
		t.Fatal(err)
	}
	got := codexRoots(home)
	found := map[string]bool{}
	for _, r := range got {
		found[r] = true
	}
	if !found[filepath.Join(home, ".codex-real")] || !found[filepath.Join(home, ".codex-link")] {
		t.Fatalf("valid dirs/symlinks missing from %v", got)
	}
	if found[filepath.Join(home, ".codex-regular")] || found[filepath.Join(home, ".codex-broken")] {
		t.Fatalf("file/broken symlink must be skipped: %v", got)
	}

	// CODEX_HOME pointing at a variant home must not list it twice.
	t.Setenv("CODEX_HOME", target)
	got = codexRoots(home)
	if got[0] != filepath.Clean(target) {
		t.Fatalf("custom CODEX_HOME must stay primary, got %v", got)
	}
	count := 0
	for _, r := range got {
		if r == filepath.Clean(target) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("primary target listed %d times in %v", count, got)
	}
}

func TestCodexRootsUnreadableHomeFallsBackToPrimary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission bits")
	}
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	locked := filepath.Join(home, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	got := codexRoots(locked)
	if want := []string{filepath.Join(locked, ".codex")}; len(got) != 1 || got[0] != want[0] {
		t.Fatalf("unreadable home roots = %v, want %v", got, want)
	}
}

func TestCodexMultiHomeTranscriptsAndPriority(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	primary := filepath.Join(home, ".codex")
	extra := filepath.Join(home, ".codex-openai")
	cwdPrimary, cwdExtra := t.TempDir(), t.TempDir()
	const shared = "11111111-1111-1111-1111-111111111111"
	const extraID = "22222222-2222-2222-2222-222222222222"
	primaryPath := writeCodexHomeFixture(t, primary, shared, cwdPrimary, "")
	extraShared := writeCodexHomeFixture(t, extra, shared, cwdExtra, "")
	extraOnly := writeCodexHomeFixture(t, extra, extraID, cwdExtra, "")

	s := &Server{home: home}
	// The same id exists in both homes: primary wins.
	if got := codexSessionLogInRoots(s.codexRoots(), shared); got != primaryPath {
		t.Fatalf("shared id = %q, want primary %q (extra %q)", got, primaryPath, extraShared)
	}
	// An id only in the variant home is still discovered.
	if got := codexSessionLogInRoots(s.codexRoots(), extraID); got != extraOnly {
		t.Fatalf("extra-only id = %q, want %q", got, extraOnly)
	}
	// codexTitleInDir follows the transcript's cwd across homes.
	if !s.codexTitleInDir(extraID, cwdExtra) {
		t.Fatal("codexTitleInDir did not match variant home cwd")
	}
	if s.codexTitleInDir(shared, cwdExtra) {
		t.Fatal("primary transcript cwd must not match the variant cwd")
	}
}

func TestLoadCodexNamesMergesHomesWithPrimaryPriority(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	primary := filepath.Join(home, ".codex")
	extra := filepath.Join(home, ".codex-openai")
	if err := os.MkdirAll(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCodexHomeFixture(t, primary, "p1", t.TempDir(),
		`{"id":"shared","thread_name":"Primary Shared"}`)
	writeCodexHomeFixture(t, primary, "p2", t.TempDir(),
		`{"id":"dup1","thread_name":"Same Title"}`)
	writeCodexHomeFixture(t, extra, "e1", t.TempDir(),
		`{"id":"shared","thread_name":"Extra Shared"}`)
	writeCodexHomeFixture(t, extra, "e2", t.TempDir(),
		`{"id":"dup2","thread_name":"Same Title"}`)
	writeCodexHomeFixture(t, extra, "e3", t.TempDir(),
		`{"id":"extra-only","thread_name":"Extra Only"}`)

	s := &Server{home: home}
	if !s.loadCodexNames() {
		t.Fatal("loadCodexNames failed with indexes in both homes")
	}
	codexNames.Lock()
	got := map[string]string{}
	for k, v := range codexNames.m {
		got[k] = v
	}
	byName := map[string]string{}
	for k, v := range codexNames.byName {
		byName[k] = v
	}
	files := len(codexNames.files)
	codexNames.Unlock()

	if got["shared"] != "Primary Shared" {
		t.Errorf("shared id = %q, want primary name", got["shared"])
	}
	if got["extra-only"] != "Extra Only" {
		t.Errorf("extra-only id = %q, want Extra Only", got["extra-only"])
	}
	if got["dup1"] != "Same Title" || got["dup2"] != "Same Title" {
		t.Errorf("both duplicate ids should merge: %v", got)
	}
	if byName["Same Title"] != "" {
		t.Errorf("duplicate title should map to empty, got %q", byName["Same Title"])
	}
	if byName["Extra Only"] != "extra-only" {
		t.Errorf("unique title map = %q, want extra-only", byName["Extra Only"])
	}
	if files != 2 {
		t.Errorf("cache signature should cover 2 index files, got %d", files)
	}

	// A new line in the primary index changes size and must invalidate.
	f, err := os.OpenFile(filepath.Join(primary, "session_index.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"id":"p3","thread_name":"Brand New"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if !s.loadCodexNames() {
		t.Fatal("reload failed")
	}
	if name := s.codexThreadName("p3"); name != "Brand New" {
		t.Errorf("new index line not picked up, codexThreadName(p3) = %q", name)
	}
}

func TestLoadCodexNamesWithoutVariantHomesUnchanged(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	primary := filepath.Join(home, ".codex")
	writeCodexHomeFixture(t, primary, "only", t.TempDir(),
		`{"id":"only","thread_name":"Only One"}`)
	s := &Server{home: home}
	if !s.loadCodexNames() || s.codexThreadName("only") != "Only One" {
		t.Fatal("primary-only index should load as before")
	}
	if roots := s.codexRoots(); len(roots) != 1 {
		t.Fatalf("no variant dirs should yield one root, got %v", roots)
	}
}

func TestLegacyCodexArchivesAcrossHomesDedupPrimary(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	primary := filepath.Join(home, ".codex")
	extra := filepath.Join(home, ".codex-openai")
	const uuid = "33333333-3333-3333-3333-333333333333"
	const other = "44444444-4444-4444-4444-444444444444"
	primaryArch := filepath.Join(primary, "archived_sessions")
	extraArch := filepath.Join(extra, "archived_sessions")
	if err := os.MkdirAll(primaryArch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(extraArch, 0o700); err != nil {
		t.Fatal(err)
	}
	primaryFile := filepath.Join(primaryArch, "rollout-2026-12-01T00-00-00-"+uuid+".jsonl")
	extraDup := filepath.Join(extraArch, "rollout-2026-12-02T00-00-00-"+uuid+".jsonl")
	extraOnly := filepath.Join(extraArch, "rollout-2026-12-02T00-00-00-"+other+".jsonl")
	for _, p := range []string{primaryFile, extraDup, extraOnly} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	primaryTime := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	extraTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(primaryFile, primaryTime, primaryTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(extraDup, extraTime, extraTime); err != nil {
		t.Fatal(err)
	}
	s := &Server{home: home}
	list, err := s.legacyCodexArchives(context.Background())
	if err != nil {
		t.Fatalf("legacyCodexArchives: %v", err)
	}
	byID := map[string]nativeArchive{}
	for _, a := range list {
		byID[a.ID] = a
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 archives after cross-home dedup, got %d: %+v", len(list), list)
	}
	dup, ok := byID[uuid]
	if !ok {
		t.Fatalf("shared uuid missing from %+v", list)
	}
	if dup.At != primaryTime.UnixMilli() {
		t.Errorf("duplicate uuid should keep primary mtime %d, got %d", primaryTime.UnixMilli(), dup.At)
	}
	if _, ok := byID[other]; !ok {
		t.Errorf("variant-only archive missing: %+v", list)
	}
}

func TestCodexRootsSymlinkedHomeResolvedCodexHomeDedup(t *testing.T) {
	// HOME is a symlink to the physical home while CODEX_HOME spells a
	// variant through that physical target: the two spellings are one
	// directory and must be listed once, with the primary first.
	base := t.TempDir()
	realHome := filepath.Join(base, "realhome")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(base, "homelink")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Skipf("symlink creation unsupported: %v", err)
	}
	resolvedVariant := filepath.Join(realHome, ".codex-openai")
	if err := os.MkdirAll(resolvedVariant, 0o700); err != nil {
		t.Fatal(err)
	}
	otherVariant := filepath.Join(realHome, ".codex-zeta")
	if err := os.MkdirAll(otherVariant, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", resolvedVariant)

	got := codexRoots(linkHome)
	if len(got) == 0 || got[0] != filepath.Clean(resolvedVariant) {
		t.Fatalf("primary must stay first and equal CODEX_HOME, got %v", got)
	}
	physical := map[string]int{}
	for _, root := range got {
		real := realDir(root)
		if real == "" {
			t.Fatalf("realDir(%q) failed for an existing root", root)
		}
		physical[real]++
	}
	if physical[realDir(resolvedVariant)] != 1 {
		t.Fatalf("resolved CODEX_HOME appears more than once physically: %v", got)
	}
	if physical[realDir(otherVariant)] != 1 {
		t.Fatalf("unrelated variant missing or duplicated physically: %v", got)
	}
	for _, root := range got {
		if root == filepath.Join(linkHome, ".codex-openai") {
			t.Fatalf("symlink-prefixed spelling of the primary must be removed: %v", got)
		}
	}

	// An unresolvable primary falls back to the clean string comparison and
	// is kept as the first root instead of being collapsed or dropped.
	missing := filepath.Join(realHome, ".codex-missing")
	t.Setenv("CODEX_HOME", missing)
	got = codexRoots(linkHome)
	if got[0] != filepath.Clean(missing) {
		t.Fatalf("missing CODEX_HOME must remain primary first, got %v", got)
	}
	for _, root := range got[1:] {
		if sameCodexRoot(root, filepath.Clean(missing)) {
			t.Fatalf("distinct existing root wrongly merged with missing primary: %v", got)
		}
	}
}

func TestCodexRootsPlainLayoutUnaffectedByPhysicalDedup(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	for _, name := range []string{".codex", ".codex-alpha", ".codex-beta"} {
		if err := os.Mkdir(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := codexRoots(home)
	want := []string{
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".codex-alpha"),
		filepath.Join(home, ".codex-beta"),
	}
	if len(got) != len(want) {
		t.Fatalf("codexRoots = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("codexRoots[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestLoadCodexNamesSkipsUnreadableVariantKeepsPrimary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permission bits")
	}
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	primary := filepath.Join(home, ".codex")
	badVariant := filepath.Join(home, ".codex-bad")
	if err := os.MkdirAll(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badVariant, 0o700); err != nil {
		t.Fatal(err)
	}
	writeCodexHomeFixture(t, primary, "p1", t.TempDir(),
		`{"id":"primary-ok","thread_name":"Primary Title"}`)
	badIndex := filepath.Join(badVariant, "session_index.jsonl")
	if err := os.WriteFile(badIndex,
		[]byte(`{"id":"variant-id","thread_name":"Variant Title"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(badIndex, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(badIndex, 0o600) })

	s := &Server{home: home}
	if !s.loadCodexNames() {
		t.Fatal("one unreadable variant index must not fail the whole merge")
	}
	if got := s.codexThreadName("primary-ok"); got != "Primary Title" {
		t.Fatalf("primary title = %q, want Primary Title", got)
	}
	if got := s.codexThreadName("variant-id"); got != "" {
		t.Fatalf("unreadable variant title must be absent from the merge, got %q", got)
	}
}

func TestLoadCodexNamesFailsWhenEveryIndexUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permission bits")
	}
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	primary := filepath.Join(home, ".codex")
	if err := os.MkdirAll(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(primary, "session_index.jsonl")
	if err := os.WriteFile(index,
		[]byte(`{"id":"p1","thread_name":"Hidden Title"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(index, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(index, 0o600) })

	s := &Server{home: home}
	if s.loadCodexNames() {
		t.Fatal("loadCodexNames must fail when every candidate index cannot be read")
	}
	if got := s.codexThreadName("p1"); got != "" {
		t.Fatalf("no names should be served after total load failure, got %q", got)
	}
}
