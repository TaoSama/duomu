package collie

import (
	"archive/tar"
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKBRuntimeLegacyImportKeepsOnlyKnowledgeBaseData(t *testing.T) {
	legacyDir := t.TempDir()
	legacyPath := filepath.Join(legacyDir, "herd.db")
	legacy, err := openDB(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := legacy.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := ensureKBSchema(legacy, newKBStore(legacyDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`
		INSERT INTO kb_objects(object_id,kind,path,title,private,updated_at,input_hash)
			VALUES('old','topic','topics/old.md','Archive title',1,42,'keep_hash');
		INSERT INTO kb_note_owners(object_id) VALUES('old');
		INSERT INTO kv(k,v) VALUES
			('auth','sharedsecret'),('kb_proposed_secret','anothersecret'),
			('kb_settings','{"enabled":true,"model":"example"}'),
			('kb_history_state','{"status":"paused"}');
		INSERT INTO ext_msgs(conv,id,at,data) VALUES('im','a',12,'{"text":"outside"}');
		INSERT INTO search_docs(doc_id,kind,title) VALUES
			('kb:old','kb','privateterm'),
			('kbpublic:old','kb_public','publicterm'),
			('outside','thread','unrelatedterm');
	`); err != nil {
		t.Fatal(err)
	}

	dst := openTestKBRuntimeDB(t, filepath.Join(t.TempDir(), "path with #? and 字"))
	if err := importLegacyKBData(t.Context(), dst, legacyPath); err != nil {
		t.Fatal(err)
	}
	if err := importLegacyKBData(t.Context(), dst, legacyPath); err != nil {
		t.Fatalf("replaying a completed import: %v", err)
	}

	var label string
	if err := dst.QueryRow("SELECT input_hash FROM kb_objects WHERE object_id='old' AND private=1").Scan(&label); err != nil || label != "keep_hash" {
		t.Fatalf("legacy object: %q, %v", label, err)
	}
	if err := dst.QueryRow("SELECT object_id FROM kb_note_owners").Scan(&label); err != nil || label != "old" {
		t.Fatalf("legacy note owner: %q, %v", label, err)
	}
	for _, expectation := range []struct {
		query string
		want  int
	}{
		{"SELECT count(*) FROM kv WHERE k IN ('auth','kb_proposed_secret')", 0},
		{"SELECT count(*) FROM kv WHERE k IN ('kb_settings','kb_history_state')", 2},
		{"SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='ext_msgs'", 0},
		{"SELECT count(*) FROM search_docs WHERE kind IN ('kb','kb_public')", 2},
		{"SELECT count(*) FROM search_docs WHERE doc_id='outside'", 0},
		{"SELECT count(*) FROM search_fts WHERE search_fts MATCH 'privateterm'", 1},
		{"SELECT count(*) FROM search_fts WHERE search_fts MATCH 'publicterm'", 1},
	} {
		var got int
		if err := dst.QueryRow(expectation.query).Scan(&got); err != nil || got != expectation.want {
			t.Errorf("%s = %d, want %d (%v)", expectation.query, got, expectation.want, err)
		}
	}
	if _, err := legacy.Exec(`INSERT INTO search_fts(rowid,doc_id,kind,title,meta,body)
		SELECT id,doc_id,kind,title,meta,body FROM search_docs`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := clearLegacyKBData(legacy); err != nil {
			t.Fatalf("clear migrated archived data: %v", err)
		}
	}
	for _, expectation := range []struct {
		query string
		want  int
	}{
		{"SELECT count(*) FROM kv WHERE k IN ('auth','kb_proposed_secret','kb_settings')", 3},
		{"SELECT count(*) FROM kv WHERE k='kb_history_state'", 0},
		{"SELECT count(*) FROM ext_msgs WHERE conv='im'", 1},
		{"SELECT count(*) FROM kb_objects", 0},
		{"SELECT count(*) FROM kb_note_owners", 0},
		{"SELECT count(*) FROM search_docs WHERE kind IN ('kb','kb_public')", 0},
		{"SELECT count(*) FROM search_fts WHERE search_fts MATCH 'privateterm OR publicterm'", 0},
		{"SELECT count(*) FROM search_fts WHERE search_fts MATCH 'unrelatedterm'", 1},
	} {
		var got int
		if err := legacy.QueryRow(expectation.query).Scan(&got); err != nil || got != expectation.want {
			t.Errorf("%s = %d, want %d (%v)", expectation.query, got, expectation.want, err)
		}
	}
}

func TestKBRuntimeLegacyArchiveCopy(t *testing.T) {
	legacy := newKBStore(t.TempDir())
	if err := legacy.writeText("projects/example/notes.md", "legacy note"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.writeText(".handles-key", "legacy secret"); err != nil {
		t.Fatal(err)
	}
	stage := newKBStore(t.TempDir())
	if err := copyLegacyKBArchive(t.Context(), legacy.root, stage.root); err != nil {
		t.Fatal(err)
	}
	contents, err := stage.readText("projects/example/notes.md")
	if err != nil || string(contents) != "legacy note" || stage.exists(".handles-key") {
		t.Fatalf("legacy archive copy: %q, %v", contents, err)
	}
	missing := newKBStore(t.TempDir())
	empty := newKBStore(t.TempDir())
	if err := copyLegacyKBArchive(t.Context(), missing.root, empty.root); err != nil || !empty.exists(".") {
		t.Fatalf("install with no prior archive: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(legacy.root, "outside")); err != nil {
		t.Fatal(err)
	}
	rejected := newKBStore(t.TempDir())
	if err := copyLegacyKBArchive(t.Context(), legacy.root, rejected.root); err == nil || rejected.exists(".") {
		t.Fatalf("invalid archive copied or left staged: %v", err)
	}
}

func TestKBRuntimeSnapshotMovesWALAndArchive(t *testing.T) {
	dir := t.TempDir()
	db := openTestKBRuntimeDB(t, dir)
	store := newKBStore(dir)
	for _, file := range []struct{ path, content string }{
		{"chats/c/chat.jsonl", "archivedtext"},
		{kbPendingDeletePath, `["topics/old.md"]`},
		{".handles-key", "hostsecret"},
		{"chats/c/chat.jsonl.tmp-123456789abc", "obsolete"},
	} {
		if err := store.writeText(file.path, file.content); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("INSERT INTO kv(k,v) VALUES('kb_source_cursor','42')"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, kbRuntimeDBFile+"-wal")); err != nil {
		t.Fatalf("fixture must exercise a live WAL: %v", err)
	}

	var buf bytes.Buffer
	if err := exportKBRuntimeSnapshot(t.Context(), &buf, filepath.Join(dir, kbRuntimeDBFile), store.root); err != nil {
		t.Fatal(err)
	}
	snapshot := buf.Bytes()
	stage := filepath.Join(t.TempDir(), "stage")
	if err := importKBRuntimeSnapshot(t.Context(), bytes.NewReader(snapshot), stage); err != nil {
		t.Fatal(err)
	}
	importedDB := openTestKBRuntimeDB(t, stage)
	var cursor string
	if err := importedDB.QueryRow("SELECT v FROM kv WHERE k='kb_source_cursor'").Scan(&cursor); err != nil || cursor != "42" {
		t.Fatalf("copied cursor: %q, %v", cursor, err)
	}
	imported := newKBStore(stage)
	if data, err := imported.readText("chats/c/chat.jsonl"); err != nil || string(data) != "archivedtext" {
		t.Fatalf("copied archive: %q, %v", data, err)
	}
	if !imported.exists(kbPendingDeletePath) || imported.exists(".handles-key") || imported.exists("chats/c/chat.jsonl.tmp-123456789abc") {
		t.Fatal("snapshot omitted pending deletes or copied host key/temporary data")
	}

	corrupt := bytes.Clone(snapshot)
	corrupt[bytes.Index(corrupt, []byte("archivedtext"))] ^= 1
	for _, tt := range []struct {
		name  string
		blob  []byte
		error string
	}{
		{"truncated", snapshot[:len(snapshot)-1], "incomplete"},
		{"corrupt", corrupt, "checksum mismatch"},
		{"appended", append(bytes.Clone(snapshot), 1), "unexpected data"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			broken := filepath.Join(t.TempDir(), "broken")
			err := importKBRuntimeSnapshot(t.Context(), bytes.NewReader(tt.blob), broken)
			if err == nil || !strings.Contains(err.Error(), tt.error) {
				t.Fatalf("import returned %v, want %q", err, tt.error)
			}
			if _, err := os.Stat(broken); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed import left its staging directory: %v", err)
			}
		})
	}
}

func TestKBRuntimeSnapshotRejectsArchiveEscape(t *testing.T) {
	for _, tt := range []struct {
		name, path string
		flag       byte
	}{
		{"outside", "kb/../other", tar.TypeReg},
		{"symlink", "kb/link", tar.TypeSymlink},
		{"unrelated", "herd.db", tar.TypeReg},
		{"host key", "kb/.handles-key", tar.TypeReg},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			w := tar.NewWriter(&buf)
			if err := w.WriteHeader(&tar.Header{Name: tt.path, Typeflag: tt.flag}); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(t.TempDir(), "stage")
			err := importKBRuntimeSnapshot(t.Context(), &buf, stage)
			if err == nil || !strings.Contains(err.Error(), "invalid knowledge-base snapshot path or file type") && !errors.Is(err, tar.ErrInsecurePath) {
				t.Fatalf("import returned %v", err)
			}
		})
	}
}

func openTestKBRuntimeDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := openKBRuntimeDB(filepath.Join(dir, kbRuntimeDBFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}
