package duomu

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDuomuPrivatePathsAndWorkdirExclusion(t *testing.T) {
	for _, p := range []string{
		".duomu/token",
		".duomu/ext/larkx/secrets.json",
		".duomu/wb/secrets.json",
		".collie/token",
	} {
		if !turnPrivatePath(p) {
			t.Errorf("turnPrivatePath(%q) = false, want true", p)
		}
	}

	home := t.TempDir()
	s := &Server{home: home}
	collector := newTaskEditCollector(s, home)
	if !collector.privatePath(filepath.Join(home, ".duomu", "token")) {
		t.Error("taskEditCollector.privatePath missed ~/.duomu/token")
	}

	artifacts := newDeliveryArtifacts(s)
	duomuDir := filepath.Join(home, ".duomu")
	if !artifacts.privatePath(filepath.Join(duomuDir, "secrets.json")) {
		t.Error("deliveryArtifacts.privatePath missed ~/.duomu/secrets.json")
	}

	if !excludedWorkDir(filepath.Join(home, ".duomu", "router"), home, "") {
		t.Error("excludedWorkDir missed ~/.duomu/router")
	}
}

func TestImageTokenUsesDuomuDirWithoutCreatingLegacyCollieDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DUOMU_HOME", "")
	t.Setenv("COLLIE_HOME", "")

	duomuDir := filepath.Join(home, ".duomu")
	if err := os.MkdirAll(duomuDir, 0o700); err != nil {
		t.Fatal(err)
	}

	src := imageSource{
		Type:      "base64",
		MediaType: "image/png",
		Data:      base64.StdEncoding.EncodeToString([]byte("png-bytes")),
	}
	tok := imageToken(src)
	if !strings.HasPrefix(tok, "[image:~/.duomu/images/") || !strings.HasSuffix(tok, ".png]") {
		t.Fatalf("imageToken = %q, want [image:~/.duomu/images/*.png]", tok)
	}
	if _, err := os.Lstat(filepath.Join(home, ".collie")); !os.IsNotExist(err) {
		t.Fatalf("imageToken unexpectedly created legacy ~/.collie dir (err=%v)", err)
	}
	rel := strings.TrimSuffix(strings.TrimPrefix(tok, "[image:~/.duomu/"), "]")
	if _, err := os.Stat(filepath.Join(duomuDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("image file missing under ~/.duomu: %v", err)
	}

	// Custom DUOMU_HOME must also be respected without creating ~/.collie.
	custom := filepath.Join(t.TempDir(), "custom-home")
	t.Setenv("DUOMU_HOME", custom)
	tok2 := imageToken(src)
	if !strings.HasPrefix(tok2, "[image:~/.duomu/images/") {
		t.Fatalf("imageToken with DUOMU_HOME = %q, want ~/.duomu/images/...", tok2)
	}
	if _, err := os.Stat(filepath.Join(custom, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("image file missing under DUOMU_HOME: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".collie")); !os.IsNotExist(err) {
		t.Fatalf("imageToken with DUOMU_HOME created legacy ~/.collie (err=%v)", err)
	}

	// Legacy home with only ~/.collie keeps writing into ~/.collie without creating ~/.duomu.
	legacyHome := t.TempDir()
	t.Setenv("HOME", legacyHome)
	t.Setenv("DUOMU_HOME", "")
	if err := os.MkdirAll(filepath.Join(legacyHome, ".collie"), 0o700); err != nil {
		t.Fatal(err)
	}
	tok3 := imageToken(src)
	if !strings.HasPrefix(tok3, "[image:~/.collie/images/") {
		t.Fatalf("legacy imageToken = %q, want ~/.collie/images/...", tok3)
	}
	if _, err := os.Lstat(filepath.Join(legacyHome, ".duomu")); !os.IsNotExist(err) {
		t.Fatalf("legacy imageToken unexpectedly created ~/.duomu (err=%v)", err)
	}
}
