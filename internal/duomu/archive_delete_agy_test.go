package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

const deletedAgyFixtureID = "11111111-1111-1111-1111-111111111111"
const retainedAgyFixtureID = "22222222-2222-2222-2222-222222222222"

func agyDeleteFixture(t *testing.T, root string, archived bool) {
	t.Helper()
	add := agyIndexFixture(t, root)
	add(deletedAgyFixtureID, time.Now(), archived)
	add(retainedAgyFixtureID, time.Now(), false)
	db, err := sql.Open("sqlite", filepath.Join(root, agyDeleteIndex))
	must(t, err)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE conversation_parents (conversation_id TEXT, parent_id TEXT);
		INSERT INTO conversation_parents VALUES (?, ?), (?, ?), (?, ?)`,
		deletedAgyFixtureID, retainedAgyFixtureID, retainedAgyFixtureID, deletedAgyFixtureID,
		retainedAgyFixtureID, retainedAgyFixtureID)
	must(t, err)
}

func agyDeleteWriteFixture(t *testing.T, root, rel string, payload []byte) string {
	t.Helper()
	path := filepath.Join(root, rel)
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(t, os.WriteFile(path, payload, 0o600))
	return path
}

func agyDeleteSnapshotEntry(field uint64, id string) []byte {
	entry := binary.AppendUvarint([]byte{0x0a}, uint64(len(id)))
	entry = append(entry, id...)
	out := binary.AppendUvarint(nil, field<<3|2)
	out = binary.AppendUvarint(out, uint64(len(entry)))
	return append(out, entry...)
}

func TestDeleteArchivedAgyRemovesExactRecords(t *testing.T) {
	home := t.TempDir()
	cli := filepath.Join(home, ".gemini", "antigravity-cli")
	app := filepath.Join(home, ".gemini", "antigravity")
	agyDeleteFixture(t, cli, true)
	// The desktop view can see the same conversation with a stale value.
	agyDeleteFixture(t, app, false)
	id, other := deletedAgyFixtureID, retainedAgyFixtureID
	body := []byte("fixture conversation")
	conversation := agyDeleteWriteFixture(t, cli, "conversations/"+id+".db", body)
	brain := agyDeleteWriteFixture(t, cli, "brain/"+id+"/original.jsonl", body)
	marker := agyDeleteWriteFixture(t, app, "annotations/"+id+".pbtxt", body)
	otherFile := agyDeleteWriteFixture(t, cli, "conversations/"+other+".db", body)
	shared := append(agyDeleteSnapshotEntry(1, other), 0x18, 0x01)
	snapshot := agyDeleteWriteFixture(t, app, "jetbox_summaries_proto.pb",
		append(append(agyDeleteSnapshotEntry(1, id), shared...), agyDeleteSnapshotEntry(2, id)...))
	metadata := agyDeleteWriteFixture(t, app, "cache/conversation_metadata.json",
		[]byte(`{"`+id+`":{"keep":false},"conversations":{"`+id+`":{},"`+other+`":{}}}`))
	last := agyDeleteWriteFixture(t, app, "cache/last_conversations.json",
		[]byte(`{"dead":"`+id+`","live":"`+other+`"}`))

	target := sessionLifecycle{Ended: Ended{Session: id, Kind: "agy"}, NativeAt: time.Now()}
	s := &Server{home: home}
	ctx := context.Background()
	size, err := s.archivedAgySize(ctx, target)
	must(t, err)
	if size != int64(3*len(body)) {
		t.Fatalf("estimated size = %d, want %d", size, 3*len(body))
	}
	must(t, deleteAgyArchive(ctx, home, target, allowAgyDeleteFixture))
	// A node that deleted everything can acknowledge a retry of the same row.
	must(t, deleteAgyArchive(ctx, home, target, allowAgyDeleteFixture))
	for _, path := range []string{conversation, brain, marker, filepath.Dir(brain), filepath.Join(cli, "presence", id+".lock"), filepath.Join(app, "presence", id+".lock")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("target path remains: %s (%v)", path, err)
		}
	}
	for path, want := range map[string][]byte{
		otherFile: body,
		snapshot:  shared,
		metadata:  []byte(`{"conversations":{"` + other + `":{}}}`),
		last:      []byte(`{"live":"` + other + `"}`),
	} {
		now, err := os.ReadFile(path)
		must(t, err)
		if !bytes.Equal(now, want) {
			t.Errorf("%s = %q, want %q", path, now, want)
		}
	}
	for _, root := range []string{cli, app} {
		db, err := sql.Open("sqlite", filepath.Join(root, agyDeleteIndex))
		must(t, err)
		defer db.Close()
		for query, want := range map[string]int{
			"SELECT count(*) FROM conversation_summaries WHERE conversation_id != ?":                    1,
			"SELECT count(*) FROM conversation_summaries WHERE conversation_id = ?":                     0,
			"SELECT count(*) FROM conversations_fts WHERE conversation_id != ?":                         2,
			"SELECT count(*) FROM conversations_fts WHERE conversation_id = ?":                          0,
			"SELECT count(*) FROM conversation_parents WHERE conversation_id = ?1 OR parent_id = ?1":    0,
			"SELECT count(*) FROM conversation_parents WHERE conversation_id != ?1 AND parent_id != ?1": 1,
		} {
			var got int
			must(t, db.QueryRow(query, id).Scan(&got))
			if got != want {
				t.Errorf("%s: got %d, want %d", query, got, want)
			}
		}
	}
}

func allowAgyDeleteFixture(context.Context) error { return nil }

func TestDeleteArchivedAgyRevalidatesDualArchive(t *testing.T) {
	for _, artifact := range []string{"transcript", "cache", "index"} {
		t.Run(artifact, func(t *testing.T) {
			home := t.TempDir()
			cli := filepath.Join(home, ".gemini", "antigravity-cli")
			id := deletedAgyFixtureID
			var path string
			var content []byte
			switch artifact {
			case "transcript":
				content = []byte("transcript")
				path = agyDeleteWriteFixture(t, cli, "conversations/"+id+".db", content)
			case "cache":
				content = agyDeleteSnapshotEntry(1, id)
				path = agyDeleteWriteFixture(t, cli, "jetbox_summaries_proto.pb", content)
			case "index":
				agyDeleteFixture(t, cli, false)
			}
			target := sessionLifecycle{
				Ended: Ended{Session: id, Kind: "agy"}, ArchivedAt: time.Now(), NativeAt: time.Now(),
			}
			err := deleteAgyArchive(context.Background(), home, target, allowAgyDeleteFixture)
			if !errors.Is(err, errArchiveVersion) {
				t.Fatalf("error = %v, want stale archive", err)
			}
			if _, err := os.Lstat(filepath.Join(cli, "presence", id+".lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed validation left a new presence lock: %v", err)
			}
			if path != "" {
				got, err := os.ReadFile(path)
				must(t, err)
				if !bytes.Equal(got, content) {
					t.Fatalf("artifact = %x, want %x", got, content)
				}
			} else {
				db, err := sql.Open("sqlite", filepath.Join(cli, agyDeleteIndex))
				must(t, err)
				defer db.Close()
				var n int
				must(t, db.QueryRow("SELECT count(*) FROM conversations_fts WHERE conversation_id=?", id).Scan(&n))
				if n != 2 {
					t.Fatalf("target index rows = %d, want 2", n)
				}
			}
		})
	}
}

func TestDeleteArchivedAgyRefusesUnsafeMutation(t *testing.T) {
	for _, scenario := range []string{"occupied", "writer", "active-index", "native-restored", "existing-lock", "symlink", "malformed-snapshot", "invalid-id"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			cli := filepath.Join(home, ".gemini", "antigravity-cli")
			agyDeleteFixture(t, cli, scenario != "native-restored" && scenario != "existing-lock")
			id := deletedAgyFixtureID
			path := agyDeleteWriteFixture(t, cli, "conversations/"+id+".db", []byte("keep"))
			outside := agyDeleteWriteFixture(t, t.TempDir(), "outside.db", []byte("outside"))
			lockPath := filepath.Join(cli, "presence", id+".lock")
			target := sessionLifecycle{Ended: Ended{Session: id, Kind: "agy"}, NativeAt: time.Now()}
			checkWriters := allowAgyDeleteFixture
			switch scenario {
			case "occupied":
				lock := agyDeleteWriteFixture(t, cli, "presence/"+id+".lock", nil)
				f, err := os.Open(lock)
				must(t, err)
				defer f.Close()
				must(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
			case "existing-lock":
				agyDeleteWriteFixture(t, cli, "presence/"+id+".lock", []byte("existing"))
			case "writer":
				calls := 0
				checkWriters = func(context.Context) error {
					calls++
					if calls == 2 {
						return errArchiveOccupied
					}
					return nil
				}
			case "active-index":
				db, err := sql.Open("sqlite", filepath.Join(cli, agyDeleteIndex))
				must(t, err)
				defer db.Close()
				_, err = db.Exec("UPDATE conversation_summaries SET not_fully_idle=1 WHERE conversation_id=?", id)
				must(t, err)
			case "symlink":
				must(t, os.Symlink(outside, filepath.Join(cli, "conversation_summaries.db-wal")))
			case "malformed-snapshot":
				agyDeleteWriteFixture(t, cli, "jetbox_summaries_proto.pb", []byte{0x0a, 0xff})
			case "invalid-id":
				target.Session = "../" + id
			}

			err := deleteAgyArchive(context.Background(), home, target, checkWriters)
			if err == nil {
				t.Fatal("unsafe deletion succeeded")
			}
			if want := scenario == "occupied" || scenario == "writer" || scenario == "active-index"; errors.Is(err, errArchiveOccupied) != want {
				t.Fatalf("error = %v, want occupied=%v", err, want)
			}
			switch scenario {
			case "occupied":
				if _, err := os.Lstat(lockPath); err != nil {
					t.Fatalf("occupied lock no longer exists: %v", err)
				}
			case "existing-lock":
				got, err := os.ReadFile(lockPath)
				must(t, err)
				if string(got) != "existing" {
					t.Fatalf("existing lock changed to %q", got)
				}
			default:
				if _, err := os.Lstat(lockPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed deletion left a new presence lock: %v", err)
				}
			}
			for path, want := range map[string]string{path: "keep", outside: "outside"} {
				data, err := os.ReadFile(path)
				must(t, err)
				if string(data) != want {
					t.Fatalf("%s changed to %q", path, data)
				}
			}
		})
	}
}
