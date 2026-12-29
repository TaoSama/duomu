package duomu

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func writeHARouterSample(t *testing.T, dir, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, "router", rel)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHARouterTreeChangeInvalidatesSnapshot(t *testing.T) {
	h := newTestHAHub(t, "primary", "test", HAOptions{})
	payload := bytes.Repeat([]byte("a"), (1<<20)+3)
	const file = "memory/notes/large.md"
	writeHARouterSample(t, h.dir, file, payload)
	one, _, err := h.ha.buildVersionedDBSnapshotFile(t.Context(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer one.cleanup()
	p := filepath.Join(h.dir, "router", file)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	payload[len(payload)-1] = 'b'
	writeHARouterSample(t, h.dir, file, payload)
	if err := os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	two, unchanged, err := h.ha.buildVersionedDBSnapshotFile(t.Context(), one.sha256, one.epoch)
	if err != nil {
		t.Fatal(err)
	}
	if two.cleanup != nil {
		defer two.cleanup()
	}
	if unchanged || one.sha256 == two.sha256 {
		t.Fatal("same-size, same-mtime Router edit did not change the HA snapshot")
	}
}

func treeCapture(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := captureHARouterTree(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopRouterDeletionWatch(filepath.Join(dir, "router")) })
	return b
}

func treeFile(t *testing.T, dir, name string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, "router", name))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("Router %s: got %d bytes (%v), want %d bytes", name, len(got), err, len(want))
	}
}

func TestHARouterTreeIntegrity(t *testing.T) {
	const large = "memory/笔记/超大.md"
	source := t.TempDir()
	body := bytes.Repeat([]byte("abc\x00"), (1<<18)+1)
	writeHARouterSample(t, source, large, body)
	writeHARouterSample(t, source, "memory/tasks/.keep", nil)
	writeHARouterSample(t, source, ".agents/rules/rules.md", []byte("rules"))
	first := treeCapture(t, source)
	if !bytes.Equal(first, treeCapture(t, source)) || haRouterTreeCount(first) != 3 {
		t.Fatal("tree is nondeterministic or incomplete")
	}
	staged := t.TempDir()
	if err := materializeHARouterTree(t.Context(), staged, first); err != nil {
		t.Fatal(err)
	}
	poll, err := newHARouterPoll(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := poll.check(t.Context(), staged, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staged, large), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := poll.check(t.Context(), staged, false); err == nil {
		t.Fatal("accepted altered tree")
	}
	altered := bytes.Clone(first)
	altered[len(altered)-1] ^= 1
	header := bytes.Clone(first)
	header[0] ^= 1
	for _, data := range [][]byte{first[:len(first)-1], altered, header, nil, append(bytes.Clone(first), 1)} {
		if err := validateHARouterTree(data); err == nil {
			t.Fatal("accepted incorrect tree")
		}
		dir := t.TempDir()
		if err := installHARouterTree(t.Context(), dir, data, nil); err == nil {
			t.Fatal("installed incorrect tree")
		}
		if _, err := os.Lstat(filepath.Join(dir, "router")); !os.IsNotExist(err) {
			t.Fatalf("created target before verification: %v", err)
		}
	}
}

func TestHARouterTreeRejectsLinksAndMissingRoot(t *testing.T) {
	a := t.TempDir()
	writeHARouterSample(t, a, "memory/test.md", []byte("local"))
	if err := checkpointHARouterTree(a, treeCapture(t, a)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(a, "router", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := captureHARouterTree(t.Context(), a); err == nil {
		t.Fatal("symlink tree accepted")
	}
	if err := os.Rename(filepath.Join(a, "router"), filepath.Join(a, "old")); err != nil {
		t.Fatal(err)
	}
	if _, err := captureHARouterTree(t.Context(), a); err == nil {
		t.Fatal("missing root accepted")
	}
	if _, err := encodeHARouterTree(map[string]routerFile{"../escape": {}}, nil); err == nil {
		t.Fatal("traversal accepted")
	}
}

func TestHARouterTreeMergeAndRestart(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	const note = "memory/notes/joint.md"
	const edited = "memory/notes/passive.md"
	const deleted = "memory/tasks/drop.md"
	const absent = "memory/notes/missing.md"
	for _, p := range []string{note, edited, deleted, absent} {
		writeHARouterSample(t, a, p, []byte("base"))
	}
	base := treeCapture(t, a)
	if err := checkpointHARouterTree(a, base); err != nil {
		t.Fatal(err)
	}
	if err := installHARouterTree(t.Context(), b, base, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopRouterDeletionWatch(filepath.Join(b, "router")) })
	writeHARouterSample(t, a, note, []byte("A"))
	writeHARouterSample(t, a, edited, []byte("A-only"))
	writeHARouterSample(t, b, note, []byte("B"))
	writeHARouterSample(t, b, "memory/added.md", []byte("added"))
	// The tested generation carries one witnessed removal. A second path
	// is simply absent, which must not be interpreted as another removal.
	files, _, err := decodeHARouterTree(treeCapture(t, b))
	if err != nil {
		t.Fatal(err)
	}
	delete(files, deleted)
	delete(files, absent)
	target, err := encodeHARouterTree(files, map[string]string{deleted: uploadDigest([]byte("base"))})
	if err != nil {
		t.Fatal(err)
	}
	if err := saveHARouterState(a, haRouterIntentName, target); err != nil {
		t.Fatal(err)
	}
	// Model a crash between publishing an addition and the remaining files.
	writeHARouterSample(t, a, "memory/added.md", []byte("added"))
	stopRouterDeletionWatch(filepath.Join(a, "router"))
	if _, err := captureHARouterTree(t.Context(), a); err == nil {
		t.Fatal("published a partially installed generation")
	}
	if err := installHARouterTree(t.Context(), a, target, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		treeFile(t, a, note, []byte("B"))
		treeFile(t, a, routerConflictPath(note, uploadDigest([]byte("A"))), []byte("A"))
		treeFile(t, a, edited, []byte("A-only"))
		treeFile(t, a, "memory/added.md", []byte("added"))
		treeFile(t, a, absent, []byte("base"))
		if _, err := os.Stat(filepath.Join(a, "router", deleted)); !os.IsNotExist(err) {
			t.Fatalf("explicit deletion not applied: %v", err)
		}
		if _, err := os.Stat(filepath.Join(a, haRouterIntentName)); !os.IsNotExist(err) {
			t.Fatalf("install journal retained: %v", err)
		}
		if err := installHARouterTree(t.Context(), a, target, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHARouterTreeRejectsConcurrentEdits(t *testing.T) {
	dir := t.TempDir()
	writeHARouterSample(t, dir, "note.md", []byte("old"))
	root := filepath.Join(dir, "router")
	local, err := scanHARouterTree(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	writeHARouterSample(t, dir, "note.md", []byte("new"))
	for _, changes := range []map[string]routerFile{{}, {"note.md": {Data: []byte("bad")}}} {
		if err := applyHARouterInstall(t.Context(), root, local, changes); err == nil {
			t.Fatal("stale update applied")
		}
		treeFile(t, dir, "note.md", []byte("new"))
	}
}

func TestHARouterTreeDeletionNeedsSharedPreimage(t *testing.T) {
	const name = "memory/task.md"
	old, edited := uploadDigest([]byte("old")), uploadDigest([]byte("edited"))
	for _, tc := range []struct {
		label, common, live, deleted string
		want                         bool
	}{
		{"unchanged", old, "old", old, false},
		{"edit-then-remove", old, "old", edited, false},
		{"concurrent-edit", old, "edited", old, true},
		{"same-content-recreation", "", "old", old, true},
		{"no-evidence", old, "old", "", true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			for _, reverse := range []bool{false, true} {
				a, b := map[string]routerFile{name: {Data: []byte(tc.live)}}, map[string]routerFile{}
				da, db := map[string]string{}, map[string]string{}
				if tc.deleted != "" {
					db[name] = tc.deleted
				}
				if reverse {
					a, b = b, a
					da, db = db, da
				}
				got, deleted, err := mergeHARouterTree(map[string]string{name: tc.common}, a, b, da, db)
				if err != nil {
					t.Fatal(err)
				}
				if tc.label == "concurrent-edit" {
					marker, body := routerDeleteConflict(name, tc.deleted)
					if !bytes.Equal(got[marker].Data, body.Data) {
						t.Fatalf("missing delete conflict record for %q", name)
					}
				}
				if f, ok := got[name]; ok != tc.want || ok && string(f.Data) != tc.live || ok != (deleted[name] == "") {
					t.Fatalf("reverse=%v got %v, deleted %v", reverse, got, deleted)
				}
			}
		})
	}
}

func TestHARouterTreeRejectsUnexplainedLoss(t *testing.T) {
	for _, tc := range []struct {
		name string
		save func(string, []byte) error
	}{{"handover", checkpointHARouterTree}, {"last-publication", recordHARouterPublication}} {
		t.Run(tc.name, func(t *testing.T) {
			a := t.TempDir()
			const note = "memory/notes/one.md"
			const other = "memory/notes/two.md"
			writeHARouterSample(t, a, note, []byte("one"))
			writeHARouterSample(t, a, other, []byte("two"))
			writeHARouterSample(t, a, "memory/.duomu-archive-example", []byte("temp"))
			data := treeCapture(t, a)
			if err := tc.save(a, data); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(a, "router")
			stopRouterDeletionWatch(root)
			for _, rel := range []string{note, "memory/.duomu-archive-example"} {
				if err := os.Remove(filepath.Join(root, rel)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := captureHARouterTree(t.Context(), a); err == nil {
				t.Fatal("accepted missing file without deletion evidence")
			}
			if err := recordRouterDeletion(root, note, uploadDigest([]byte("new before removal"))); err != nil {
				t.Fatal(err)
			}
			if got := haRouterTreeCount(treeCapture(t, a)); got != 1 {
				t.Fatalf("file count %d", got)
			}
			stopRouterDeletionWatch(root)
			if err := os.Rename(root, filepath.Join(a, "old")); err != nil {
				t.Fatal(err)
			}
			if _, err := captureHARouterTree(t.Context(), a); err == nil {
				t.Fatal("accepted missing root")
			}
		})
	}
}

func TestHARouterTreeUninitialized(t *testing.T) {
	dir := t.TempDir()
	data := treeCapture(t, dir)
	if err := recordHARouterPublication(dir, data); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(treeCapture(t, dir), data) {
		t.Fatal("empty initial image changed")
	}
}

func TestHARouterTreePublicationIsNotMergeBase(t *testing.T) {
	a := t.TempDir()
	const note = "memory/joint.md"
	const removed = "memory/removed.md"
	writeHARouterSample(t, a, note, []byte("shared"))
	writeHARouterSample(t, a, removed, []byte("old"))
	delivered := treeCapture(t, a)
	if err := checkpointHARouterTree(a, delivered); err != nil {
		t.Fatal(err)
	}
	// This revision was sealed by A but never reached B.
	writeHARouterSample(t, a, note, []byte("not yet sent"))
	if err := recordHARouterPublication(a, treeCapture(t, a)); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(a, "router")
	if err := os.Remove(filepath.Join(root, removed)); err != nil {
		t.Fatal(err)
	}
	if err := recordRouterDeletion(root, removed, uploadDigest([]byte("old"))); err != nil {
		t.Fatal(err)
	}
	stopRouterDeletionWatch(root)
	for i := 0; i < 2; i++ {
		if err := installHARouterTree(t.Context(), a, delivered, nil); err != nil {
			t.Fatal(err)
		}
		treeFile(t, a, note, []byte("not yet sent"))
		hashes, deleted, err := haRouterTreeIndex(treeCapture(t, a))
		if err != nil {
			t.Fatal(err)
		}
		if len(hashes) != 1 || deleted[removed] == "" {
			t.Fatalf("passive changes lost: files %v deletions %v", hashes, deleted)
		}
		stopRouterDeletionWatch(root)
	}
}

func haRouterTreeCount(data []byte) int {
	m, _, err := readHARouterManifest(data)
	if err != nil {
		return 0
	}
	return len(m.Files)
}
