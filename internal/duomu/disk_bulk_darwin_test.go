package duomu

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDiskBulkStatParity(t *testing.T) {
	root := t.TempDir()
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer closeDiskDir(dir)
	if !diskCanReadBulk(dir) {
		t.Skip("test directory is not on APFS")
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("allocated data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setxattr(file, "com.apple.ResourceFork", make([]byte, 8192), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(root, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Clonefile(file, filepath.Join(root, "clone"), 0); err != nil {
		t.Fatal(err)
	}
	sparse := filepath.Join(root, strings.Repeat("s", 244))
	if err := os.WriteFile(sparse, []byte("data at the beginning"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(sparse, 1<<24); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(root, "symlink")); err != nil {
		t.Fatal(err)
	}

	seen := make(map[string]bool)
	buf := make([]byte, 512)
	batches := 0
	fd := int(dir.Fd())
	for {
		count, err := readDiskBulk(fd, buf)
		if err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			break
		}
		batches++
		records := buf
		for range count {
			name, got, valid, remaining, err := nextDiskBulk(records)
			if err != nil {
				t.Fatal(err)
			}
			records = remaining
			if seen[name] {
				t.Fatalf("duplicate record %q", name)
			}
			seen[name] = true
			var want unix.Stat_t
			if err := unix.Fstatat(fd, name, &want, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				t.Fatal(err)
			}
			if want.Mode&unix.S_IFMT != unix.S_IFREG {
				if valid {
					t.Fatalf("non-regular record %q returned eligible metadata", name)
				}
				continue
			}
			if !valid || got.Mode != unix.S_IFREG || got.Dev != want.Dev || got.Ino != want.Ino ||
				got.Nlink != want.Nlink || got.Blocks != want.Blocks || got.Mtim.Sec != want.Mtim.Sec {
				t.Fatalf("%s: eligible=%v, bulk=%+v, fstatat=%+v", name, valid, got, want)
			}
		}
	}
	if len(seen) != 6 || batches < 2 {
		t.Fatalf("saw %d of 6 entries across %d batches", len(seen), batches)
	}
}

func TestNextDiskBulkValidatesRecords(t *testing.T) {
	order := binary.NativeEndian
	newRecord := func(name string) []byte {
		record := make([]byte, diskBulkFixedSize+len(name)+1)
		order.PutUint32(record, uint32(len(record)))
		order.PutUint32(record[4:], diskBulkCommon)
		order.PutUint32(record[16:], diskBulkFile)
		order.PutUint32(record[diskBulkNameOffset:], diskBulkFixedSize-diskBulkNameOffset)
		order.PutUint32(record[diskBulkNameOffset+4:], uint32(len(name)+1))
		order.PutUint32(record[diskBulkTypeOffset:], diskBulkVreg)
		order.PutUint64(record[diskBulkInodeOffset:], 4)
		order.PutUint32(record[diskBulkLinksOffset:], 1)
		order.PutUint64(record[diskBulkAllocOffset:], 513)
		copy(record[diskBulkFixedSize:], name)
		return record
	}
	record := newRecord("file")
	name, info, valid, rest, err := nextDiskBulk(record)
	if err != nil || !valid || name != "file" || len(rest) != 0 || info.Blocks != 2 {
		t.Fatalf("valid record: name=%q stat=%+v valid=%v rest=%d err=%v", name, info, valid, len(rest), err)
	}
	for _, name := range []string{"", ".", "..", "a/b", "a\x00b"} {
		if _, _, _, _, err := nextDiskBulk(newRecord(name)); err == nil {
			t.Errorf("accepted unsafe name %q", name)
		}
	}
	if _, _, _, _, err := nextDiskBulk(record[:len(record)-1]); err == nil {
		t.Error("accepted truncated record")
	}
	order.PutUint32(record[diskBulkErrorOffset:], uint32(unix.EACCES))
	if name, _, valid, _, err := nextDiskBulk(record); err != nil || valid || name != "file" {
		t.Fatalf("per-entry error: name=%q valid=%v err=%v", name, valid, err)
	}
	order.PutUint32(record[diskBulkErrorOffset:], 0)
	order.PutUint32(record[16:], diskBulkFile&^unix.ATTR_FILE_ALLOCSIZE)
	if name, _, valid, _, err := nextDiskBulk(record); err != nil || valid || name != "file" {
		t.Fatalf("missing allocation: name=%q valid=%v err=%v", name, valid, err)
	}
}
