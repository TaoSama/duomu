package duomu

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAgyR3P0RedactionCoverageAndRedactBeforeClip(t *testing.T) {
	t.Run("redacts token=, Basic, and short Bearer in stderr across aside, stream, and headless", func(t *testing.T) {
		binDir := t.TempDir()
		bin := filepath.Join(binDir, "agy")
		oldBin, hadBin := binCache.Swap("agy", bin)
		t.Cleanup(func() {
			if hadBin {
				binCache.Store("agy", oldBin)
			} else {
				binCache.Delete("agy")
			}
			resetShellProxyCache()
		})
		for _, k := range append(append([]string{}, agyProxyEnvKeys...),
			"DISPLAY", "WAYLAND_DISPLAY", "SSH_CONNECTION", "SSH_CLIENT") {
			t.Setenv(k, "")
		}

		home := t.TempDir()
		script := "#!/bin/sh\n" +
			"cat >/dev/null\n" +
			"echo 'auth fail: token=short1 Basic dXNlcjpwYXNzMTIz Bearer abc12 Authorization: Basic YWRtaW46czNjcjN0' >&2\n" +
			"exit 1\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}

		assertScrubbed := func(t *testing.T, label, text string) {
			t.Helper()
			for _, secret := range []string{"short1", "dXNlcjpwYXNzMTIz", "abc12", "YWRtaW46czNjcjN0"} {
				if strings.Contains(text, secret) {
					t.Fatalf("%s leaked %q in: %s", label, secret, text)
				}
			}
		}

		s := &Server{home: home}

		if _, err := s.runAside(t.Context(), asideRun{Kind: "agy", Prompt: "hi"}); err == nil {
			t.Fatal("runAside: expected error")
		} else {
			assertScrubbed(t, "runAside", err.Error())
		}

		body, _ := json.Marshal(asideRun{Kind: "agy", Prompt: "hi"})
		rec := httptest.NewRecorder()
		s.nodeAsideStream(rec, httptest.NewRequest(http.MethodPost, nodeAsideStreamPath, bytes.NewReader(body)))
		assertScrubbed(t, "nodeAsideStream", rec.Body.String())

		if err := s.runHeadlessTurn(t.Context(), headlessReq{
			kind: "agy", bin: bin, cwd: home, session: "sess-r3-1", text: "hi",
		}); err == nil {
			t.Fatal("runHeadlessTurn: expected error")
		} else {
			assertScrubbed(t, "runHeadlessTurn", err.Error())
		}
	})

	t.Run("redacts full URL credentials before 240-char clip across JSON error paths", func(t *testing.T) {
		pad := strings.Repeat("x", 214)
		longErr := pad + " proxy=http://user3:r3longsecret@127.0.0.1:8118 failed"

		assertNoHalfCred := func(t *testing.T, label, text string) {
			t.Helper()
			for _, bad := range []string{"user3", "r3lo", "r3longsecret"} {
				if strings.Contains(text, bad) {
					t.Fatalf("%s leaked truncated credential fragment %q in: %s", label, bad, text)
				}
			}
		}

		// external_headless.go parseHeadlessStreamErr
		evJSON, _ := json.Marshal(map[string]any{
			"type": "result", "status": "ERROR", "error": longErr,
		})
		if msg := parseHeadlessStreamErr("agy", evJSON); msg == "" {
			t.Fatal("parseHeadlessStreamErr: expected error message")
		} else {
			assertNoHalfCred(t, "parseHeadlessStreamErr", msg)
		}

		// aside_agy.go agyAsideReply
		asideJSON, _ := json.Marshal(map[string]any{
			"event": "result", "result": map[string]any{"status": "ERROR", "error": longErr},
		})
		if _, err := agyAsideReply(asideJSON); err == nil {
			t.Fatal("agyAsideReply: expected error")
		} else {
			assertNoHalfCred(t, "agyAsideReply", err.Error())
		}

		// aside_stream.go parseAgyStreamLine
		if _, _, _, err := parseAgyStreamLine(asideJSON); err == nil {
			t.Fatal("parseAgyStreamLine: expected error")
		} else {
			assertNoHalfCred(t, "parseAgyStreamLine", err.Error())
		}

		// End-to-end runHeadlessTurn with fake agy emitting long JSON error line
		binDir := t.TempDir()
		bin := filepath.Join(binDir, "agy")
		home := t.TempDir()
		script := "#!/bin/sh\nprintf '%s\\n' " + shellQuote(string(evJSON)) + "\nexit 1\n"
		if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		s := &Server{home: home}
		if err := s.runHeadlessTurn(t.Context(), headlessReq{
			kind: "agy", bin: bin, cwd: home, session: "sess-r3-2", text: "hi",
		}); err == nil {
			t.Fatal("runHeadlessTurn long JSON: expected error")
		} else {
			assertNoHalfCred(t, "runHeadlessTurn(long JSON)", err.Error())
		}
	})
}

func TestAgyR3P0AsideNoPlaintextProxyInArgvAndP1ProfileNoProxyMerge(t *testing.T) {
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "agy")
	oldBin, hadBin := binCache.Swap("agy", bin)
	t.Cleanup(func() {
		if hadBin {
			binCache.Store("agy", oldBin)
		} else {
			binCache.Delete("agy")
		}
		resetShellProxyCache()
	})

	for _, k := range agyProxyEnvKeys {
		t.Setenv(k, "")
	}
	t.Setenv("ALL_PROXY", "socks5://argvuser:argvsecretpass@127.0.0.1:1080")
	t.Setenv("NO_PROXY", "127.0.0.1,proc.internal")

	home := t.TempDir()
	profile := "export NO_PROXY=profile.internal\n"
	for _, f := range []string{".zprofile", ".bash_profile"} {
		if err := os.WriteFile(filepath.Join(home, f), []byte(profile), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rc := "export ALL_PROXY=http://rcuser:rcpass@127.0.0.1:19999\n" +
		"export https_proxy=http://rcuser:rcpass@127.0.0.1:19999\n" +
		"export DYN_NP=.alias.local\nexport DYN_TAG=r3ok\n"
	for _, f := range []string{".bashrc", ".zshrc"} {
		if err := os.WriteFile(filepath.Join(home, f), []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	resetShellProxyCache()

	envDump := filepath.Join(home, "aside-r3-env.txt")
	script := "#!/bin/sh\n" +
		"cat >/dev/null\n" +
		"printf 'ALL_PROXY=%s\\nall_proxy=%s\\nhttps_proxy=%s\\nNO_PROXY=%s\\nCUSTOM_TAG=%s\\nPIN_ALL=%s\\nPIN_NP=%s\\n' " +
		"\"$ALL_PROXY\" \"$all_proxy\" \"$https_proxy\" \"$NO_PROXY\" \"$CUSTOM_TAG\" \"$DUOMU_PRESERVED_ALL_PROXY\" \"$DUOMU_PRESERVED_NO_PROXY\" > " + shellQuote(envDump) + "\n" +
		"printf '%s\\n' '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"response\":\"r3-ok\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	al, ok := parseLauncher("agyr3", `NO_PROXY=$DYN_NP CUSTOM_TAG=$DYN_TAG agy`)
	if !ok {
		t.Fatal("parseLauncher failed")
	}
	s := &Server{home: home}
	s.aliases.put("", aliasReport{Aliases: []LauncherAlias{al}}, nil)

	// Direct argv inspection: no proxy URL, user, password, or NO_PROXY value in cmd.Args.
	baseEnv := s.agyBackgroundEnv(t.Context(), asideEnv(os.Environ()), al.rawEnv)
	cmd, err := s.asideCommand(t.Context(), bin, []string{"--no-server"}, al.rawEnv, al.Via, baseEnv, nil)
	if err != nil {
		t.Fatalf("asideCommand: %v", err)
	}
	argvLine := strings.Join(cmd.Args, " ")
	for _, leaked := range []string{"argvuser", "argvsecretpass", "socks5://", "127.0.0.1:1080", "proc.internal", "profile.internal"} {
		if strings.Contains(argvLine, leaked) {
			t.Fatalf("asideCommand placed plaintext proxy/NO_PROXY %q into shell argv: %s", leaked, argvLine)
		}
	}

	// End-to-end execution via runAside.
	reply, err := s.runAside(t.Context(), asideRun{Kind: "agy", Alias: "agyr3", Prompt: "hello"})
	if err != nil || reply != "r3-ok" {
		t.Fatalf("runAside = %q, %v", reply, err)
	}
	raw, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "ALL_PROXY=socks5://argvuser:argvsecretpass@127.0.0.1:1080\n") {
		t.Fatalf("process ALL_PROXY not preserved:\n%s", got)
	}
	if strings.Contains(got, "19999") {
		t.Fatalf("rc proxy shadowed process ALL_PROXY:\n%s", got)
	}
	for _, wantNP := range []string{"proc.internal", "profile.internal", ".alias.local"} {
		if !strings.Contains(got, wantNP) {
			t.Fatalf("expected 3-way merged NO_PROXY containing %q:\n%s", wantNP, got)
		}
	}
	if !strings.Contains(got, "PIN_ALL=\n") || !strings.Contains(got, "PIN_NP=\n") {
		t.Fatalf("internal DUOMU_PRESERVED_* leaked to child process:\n%s", got)
	}
}

func TestAgyR3P1StaticParserSkipsHeredocBodies(t *testing.T) {
	for _, k := range agyProxyEnvKeys {
		t.Setenv(k, "")
	}
	resetShellProxyCache()
	home := t.TempDir()
	rc := strings.Join([]string{
		"cat <<EOF >/dev/null",
		"export http_proxy=http://127.0.0.1:19991",
		"export NO_PROXY=heredoc1.bad",
		"EOF",
		"cat <<-'END_DOC' >/dev/null",
		"\texport HTTPS_PROXY=http://127.0.0.1:19992",
		"\t\tEND_DOC",
		`cat <<"QUOTED" >/dev/null`,
		"export ALL_PROXY=http://127.0.0.1:19993",
		"QUOTED",
		"grep -q foo <<< \"bar\"",
		"use_proxy() {",
		"  cat <<INNER >/dev/null",
		"  export http_proxy=http://127.0.0.1:19994",
		"INNER",
		"  export https_proxy=http://127.0.0.1:17898",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	got := readShellProxyEnv(t.Context(), home)
	if got["https_proxy"] != "http://127.0.0.1:17898" {
		t.Fatalf("readShellProxyEnv = %v, want https_proxy=http://127.0.0.1:17898", got)
	}
	for k, v := range got {
		for _, bad := range []string{"19991", "19992", "19993", "19994", "heredoc1.bad"} {
			if strings.Contains(v, bad) {
				t.Fatalf("readShellProxyEnv parsed heredoc body %s=%q (contains %q)", k, v, bad)
			}
		}
	}
}

func TestLinuxInstallerR3DropInQuotingResetAndOptionalEnvFile(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd is Linux-only")
	}

	setupInstall := func(t *testing.T) (home, bin, config, binary string) {
		t.Helper()
		home = t.TempDir()
		bin = filepath.Join(home, "bin")
		config = filepath.Join(home, "config")
		for _, dir := range []string{bin, filepath.Join(home, ".duomu")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(home, ".duomu", "node.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		binary = writeHerdrTestCommand(t, home, "duomu-build", "printf 'duomu test\\n'\n")
		writeHerdrTestCommand(t, bin, "herdr", "printf 'status: running\\n'\n")
		writeHerdrTestCommand(t, bin, "loginctl", "printf 'Linger=yes\\n'\n")
		writeHerdrTestCommand(t, bin, "systemctl", "exit 0\n")
		return home, bin, config, binary
	}

	runInstall := func(t *testing.T, home, bin, config, binary string, extraEnv []string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "../../docs/install.sh", "node")
		env := []string{
			"HOME=" + home,
			"PATH=" + bin + ":/usr/bin:/bin",
			"TMPDIR=" + home,
			"XDG_CONFIG_HOME=" + config,
			"DUOMU_BINARY=" + binary,
			"DUOMU_BIN_DIR=" + bin,
			"DUOMU_NO_HERDR=1",
			"DUOMU_NO_OPEN=1",
			"DUOMU_DRY_SERVICE=",
		}
		for _, kv := range extraEnv {
			if k, v, ok := strings.Cut(kv, "="); ok {
				env = setEnvKV(env, k, v)
			}
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install node failed: %v\n%s", err, out)
		}
	}

	t.Run("migrates single-quoted legacy authenticated proxy Environment= to 0600 EnvironmentFile=", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		oldDropDir := filepath.Join(config, "systemd", "user", "collie-node.service.d")
		if err := os.MkdirAll(oldDropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		oldConf := "[Service]\nEnvironment='HTTPS_PROXY=http://sq:sqsecret@127.0.0.1:8118'\n"
		if err := os.WriteFile(filepath.Join(oldDropDir, "10-proxy.conf"), []byte(oldConf), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, nil)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		confPath := filepath.Join(dropDir, "10-proxy.conf")
		envPath := filepath.Join(dropDir, "10-proxy.env")

		for _, p := range []string{confPath, envPath} {
			info, err := os.Stat(p)
			if err != nil {
				t.Fatalf("expected %s: %v", filepath.Base(p), err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %o, want 0600", filepath.Base(p), info.Mode().Perm())
			}
		}
		confRaw, _ := os.ReadFile(confPath)
		if strings.Contains(string(confRaw), "Environment=") || strings.Contains(string(confRaw), "sqsecret") {
			t.Fatalf("10-proxy.conf kept plaintext Environment=:\n%s", confRaw)
		}
		envRaw, _ := os.ReadFile(envPath)
		if !strings.Contains(string(envRaw), `HTTPS_PROXY="http://sq:sqsecret@127.0.0.1:8118"`) {
			t.Fatalf("10-proxy.env missing migrated single-quoted proxy:\n%s", envRaw)
		}
	})

	t.Run("honors systemd empty Environment= reset semantics during migration", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		oldDropDir := filepath.Join(config, "systemd", "user", "collie-node.service.d")
		if err := os.MkdirAll(oldDropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		oldConf := "[Service]\n" +
			"Environment=\"STALE_VAR=oldval\"\n" +
			"Environment=\"HTTPS_PROXY=http://old:oldsecret@127.0.0.1:1111\"\n" +
			"Environment=\n" +
			"Environment='HTTPS_PROXY=http://fresh:freshsecret@127.0.0.1:8118'\n"
		if err := os.WriteFile(filepath.Join(oldDropDir, "10-proxy.conf"), []byte(oldConf), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, nil)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		confRaw, err := os.ReadFile(filepath.Join(dropDir, "10-proxy.conf"))
		if err != nil {
			t.Fatal(err)
		}
		envRaw, err := os.ReadFile(filepath.Join(dropDir, "10-proxy.env"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(confRaw), "Environment=") || strings.Contains(string(confRaw), "oldsecret") || strings.Contains(string(confRaw), "freshsecret") {
			t.Fatalf("10-proxy.conf leaked Environment= or secret:\n%s", confRaw)
		}
		envText := string(envRaw)
		if !strings.Contains(envText, `HTTPS_PROXY="http://fresh:freshsecret@127.0.0.1:8118"`) {
			t.Fatalf("10-proxy.env missing post-reset proxy:\n%s", envText)
		}
		for _, stale := range []string{"STALE_VAR", "oldval", "oldsecret", "1111"} {
			if strings.Contains(envText, stale) {
				t.Fatalf("10-proxy.env resurrected pre-reset %q:\n%s", stale, envText)
			}
		}
	})

	t.Run("missing optional EnvironmentFile=- does not suppress 10-proxy creation", func(t *testing.T) {
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		missingEnv := filepath.Join(home, "missing-optional-proxy.env")
		custom := "[Service]\nEnvironmentFile=-" + missingEnv + "\n"
		if err := os.WriteFile(filepath.Join(dropDir, "custom.conf"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		envPath := filepath.Join(dropDir, "10-proxy.env")
		raw, err := os.ReadFile(envPath)
		if err != nil {
			t.Fatalf("expected 10-proxy.env to be created despite missing optional EnvironmentFile=-: %v", err)
		}
		if !strings.Contains(string(raw), `HTTPS_PROXY="http://127.0.0.1:7890"`) {
			t.Fatalf("10-proxy.env missing HTTPS_PROXY:\n%s", raw)
		}
	})

	t.Run("existing unreadable EnvironmentFile still conservatively skips 10-proxy creation", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can read 0000 files")
		}
		home, bin, config, binary := setupInstall(t)
		dropDir := filepath.Join(config, "systemd", "user", "duomu-node.service.d")
		if err := os.MkdirAll(dropDir, 0o700); err != nil {
			t.Fatal(err)
		}
		lockedEnv := filepath.Join(home, "locked.env")
		if err := os.WriteFile(lockedEnv, []byte("HTTPS_PROXY=http://127.0.0.1:12345\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedEnv, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedEnv, 0o600) })
		custom := "[Service]\nEnvironmentFile=-" + lockedEnv + "\n"
		if err := os.WriteFile(filepath.Join(dropDir, "custom.conf"), []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		runInstall(t, home, bin, config, binary, []string{
			"HTTPS_PROXY=http://127.0.0.1:7890",
		})
		if _, err := os.Lstat(filepath.Join(dropDir, "10-proxy.conf")); !os.IsNotExist(err) {
			t.Fatalf("expected 10-proxy.conf not to be created alongside unreadable existing EnvironmentFile, err=%v", err)
		}
	})
}
