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

func assertImageTokenResolves(t *testing.T, home, tok, wantPrefix string, wantBody []byte) string {
	t.Helper()
	if !strings.HasPrefix(tok, "[image:") || !strings.HasSuffix(tok, "]") {
		t.Fatalf("imageToken = %q, want [image:...]", tok)
	}
	tokPath := strings.TrimSuffix(strings.TrimPrefix(tok, "[image:"), "]")
	if wantPrefix != "" && !strings.HasPrefix(tokPath, wantPrefix) {
		t.Fatalf("imageToken path = %q, want prefix %q", tokPath, wantPrefix)
	}
	resolved := expandIn(home, tokPath)
	got, err := os.ReadFile(resolved)
	if err != nil {
		t.Fatalf("token %q resolved to %q, file missing: %v", tok, resolved, err)
	}
	if string(got) != string(wantBody) {
		t.Fatalf("file %q content = %q, want %q", resolved, got, wantBody)
	}
	return resolved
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

	body := []byte("png-bytes")
	src := imageSource{
		Type:      "base64",
		MediaType: "image/png",
		Data:      base64.StdEncoding.EncodeToString(body),
	}
	tok := imageToken(src)
	assertImageTokenResolves(t, home, tok, "~/.duomu/images/", body)
	if _, err := os.Lstat(filepath.Join(home, ".collie")); !os.IsNotExist(err) {
		t.Fatalf("imageToken unexpectedly created legacy ~/.collie dir (err=%v)", err)
	}

	// Custom DUOMU_HOME outside $HOME must emit an absolute token that resolves to the written file.
	customOut := filepath.Join(t.TempDir(), "custom-home")
	t.Setenv("DUOMU_HOME", customOut)
	tokOut := imageToken(src)
	resolvedOut := assertImageTokenResolves(t, home, tokOut, filepath.ToSlash(filepath.Join(customOut, "images"))+"/", body)
	if !strings.HasPrefix(resolvedOut, customOut) {
		t.Fatalf("resolved outside DUOMU_HOME = %q, want under %q", resolvedOut, customOut)
	}
	if _, err := os.Lstat(filepath.Join(home, ".collie")); !os.IsNotExist(err) {
		t.Fatalf("imageToken with outside DUOMU_HOME created legacy ~/.collie (err=%v)", err)
	}

	// Custom COLLIE_HOME inside $HOME (like dev instance $PWD/.collie-dev) must emit a ~/ token
	// whose expanded path points to the actual file under COLLIE_HOME.
	os.Unsetenv("DUOMU_HOME")
	customIn := filepath.Join(home, "work", ".collie-dev")
	t.Setenv("COLLIE_HOME", customIn)
	tokIn := imageToken(src)
	resolvedIn := assertImageTokenResolves(t, home, tokIn, "~/work/.collie-dev/images/", body)
	if !strings.HasPrefix(resolvedIn, customIn) {
		t.Fatalf("resolved inside COLLIE_HOME = %q, want under %q", resolvedIn, customIn)
	}
	if _, err := os.Lstat(filepath.Join(home, ".collie")); !os.IsNotExist(err) {
		t.Fatalf("imageToken with inside COLLIE_HOME created legacy ~/.collie (err=%v)", err)
	}

	// Legacy home with only ~/.collie keeps writing into ~/.collie without creating ~/.duomu.
	legacyHome := t.TempDir()
	t.Setenv("HOME", legacyHome)
	t.Setenv("DUOMU_HOME", "")
	t.Setenv("COLLIE_HOME", "")
	if err := os.MkdirAll(filepath.Join(legacyHome, ".collie"), 0o700); err != nil {
		t.Fatal(err)
	}
	tok3 := imageToken(src)
	assertImageTokenResolves(t, legacyHome, tok3, "~/.collie/images/", body)
	if _, err := os.Lstat(filepath.Join(legacyHome, ".duomu")); !os.IsNotExist(err) {
		t.Fatalf("legacy imageToken unexpectedly created ~/.duomu (err=%v)", err)
	}
}
