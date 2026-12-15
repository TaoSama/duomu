package duomu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureWorkerDirWithSymlinkHome(t *testing.T) {
	home := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ home, input, want string }{
		{link, "~/one/nested", filepath.Join(link, "one/nested")},
		{home, filepath.Join(link, "two/nested"), filepath.Join(link, "two/nested")},
		{link, filepath.Join(home, "three/nested"), filepath.Join(home, "three/nested")},
	} {
		for range 2 {
			if got, err := ensureWorkerDir(tc.home, tc.input); err != nil || got != tc.want || !isDir(tc.want) {
				t.Fatalf("ensure directory = %q, %v, want %q", got, err, tc.want)
			}
		}
	}
}

func TestEnsureWorkerDirRejectsInvalidPaths(t *testing.T) {
	home, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "absent"), filepath.Join(home, "dangling")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, message string }{
		{"file", "这不是目录"},
		{"file/subdir", "not a directory"},
		{"escape/subdir", "只能在目标电脑的主目录内"},
		{filepath.Join(outside, "subdir"), "只能在目标电脑的主目录内"},
		{"dangling/subdir", "无法解析路径"},
		{"bad\x00dir", "路径无效"},
	} {
		if dir, err := ensureWorkerDir(home, tc.path); dir != "" || err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("ensure %q = %q, %v, want failure containing %q", tc.path, dir, err, tc.message)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("creation escaped home: %v, %v", entries, err)
	}
}

func TestEnsureWorkerDirPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can create directories despite write permission bits")
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "readonly"), 0o500); err != nil {
		t.Fatal(err)
	}
	if dir, err := ensureWorkerDir(home, "readonly/project"); dir != "" || err == nil ||
		!os.IsPermission(err) && !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("ensure directory = %q, %v, want permission denied", dir, err)
	}
}
