package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func init() { builtinExts["crasher"] = crasherExtMain }

// crasherExtMain is a test-only builtin extension that exercises isolation
// settings, abnormal exits, SIGKILL/OOM handling, and adversarial secret hygiene.
func crasherExtMain(args []string) int {
	var (
		behavior   string
		exitCode   = 1
		exitAfter  time.Duration
		secretData string
		peer       *extproto.Peer
	)
	handle := func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInitialize:
			var p extproto.InitializeParams
			_ = json.Unmarshal(raw, &p)
			behavior, _ = p.Config["behavior"].(string)
			if v, ok := p.Config["exit_code"].(float64); ok {
				exitCode = int(v)
			}
			if v, ok := p.Config["exit_ms"].(float64); ok && v > 0 {
				exitAfter = time.Duration(v) * time.Millisecond
			}
			secretData, _ = p.Config["secret_value"].(string)
			fmt.Fprintf(os.Stderr, "crasher init behavior=%s gomemlimit=%s pid=%d\n", behavior, os.Getenv("GOMEMLIMIT"), os.Getpid())
			switch behavior {
			case "init_error_with_secret":
				// Adversarial: RPC error message carries synthetic credential.
				return nil, extproto.Errorf(extproto.ErrInternal, "init failed with Authorization: Bearer %s", secretData)
			case "exit_after_init":
				go func() {
					if exitAfter > 0 {
						time.Sleep(exitAfter)
					}
					if secretData != "" {
						_ = peer.Call(context.Background(), extproto.MSecretsSave, extproto.Secrets{Data: secretData}, nil)
						// Adversarial: raw secret on stderr, broken JSON on stdout, and RPC error frame on stdout.
						fmt.Fprintf(os.Stderr, "stderr leak Authorization: Bearer %s\n", secretData)
						fmt.Fprintf(os.Stdout, "{\"broken\":\"%s\n", secretData)
						fmt.Fprintf(os.Stdout, "{\"id\":\"err1\",\"error\":{\"code\":\"internal\",\"message\":\"secret=%s\"}}\n", secretData)
					}
					fmt.Fprintln(os.Stderr, "fatal error: simulated crash stderr line")
					os.Exit(exitCode)
				}()
			case "oom_log_with_secret":
				go func() {
					if exitAfter > 0 {
						time.Sleep(exitAfter)
					}
					fmt.Fprintf(os.Stderr, "MemoryError: token=%s cannot allocate\n", secretData)
					os.Exit(1)
				}()
			case "self_sigkill":
				go func() {
					if exitAfter > 0 {
						time.Sleep(exitAfter)
					}
					fmt.Fprintln(os.Stderr, "crasher triggering SIGKILL")
					_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				}()
			}
			return extproto.InitializeResult{Protocol: extproto.Protocol, ID: p.Extension.ID, Version: p.Extension.Version}, nil
		case extproto.MPing:
			return struct{}{}, nil
		case extproto.MStatus:
			return extproto.Status{State: extproto.StateOK, Account: "gomemlimit=" + os.Getenv("GOMEMLIMIT")}, nil
		}
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "%s", method)
	}
	peer = extproto.NewPeer(os.Stdin, os.Stdout, "p", handle, nil)
	peer.Serve(context.Background())
	return 0
}

func crasherManifest(id string) *ExtManifest {
	m := &ExtManifest{ManifestVersion: 1, ID: id, Name: id, Version: "1.0.0"}
	m.Engines.CollieProtocol = extproto.Protocol
	m.Runtime.Builtin = "crasher"
	m.Contributes.Connector.ID = id
	m.Contributes.Connector.Capabilities = []string{"status", "receive", "send"}
	m.Configuration = &ExtConfig{
		Type: "object",
		Properties: map[string]ExtConfigProp{
			"behavior":     {Type: "string", Default: "stay"},
			"exit_code":    {Type: "integer", Default: float64(42)},
			"exit_ms":      {Type: "integer", Default: float64(30)},
			"secret_value": {Type: "string", Default: ""},
		},
	}
	return m
}

func TestResolveExtIsolation(t *testing.T) {
	t.Setenv("COLLIE_EXT_OOM_SCORE_ADJ", "")
	t.Setenv("COLLIE_EXT_MEM_LIMIT_MB", "")

	m := &ExtManifest{ID: "larkx"}
	got := resolveExtIsolation(m, 0)
	if !got.OOMScoreAdjEnabled || got.OOMScoreAdj != extDefaultOOMScoreAdj || got.MemLimitMB != extDefaultMemLimitMB {
		t.Fatalf("default isolation = %+v, want oom=+500 mem=512", got)
	}

	t.Setenv("COLLIE_EXT_OOM_SCORE_ADJ", "750")
	t.Setenv("COLLIE_EXT_MEM_LIMIT_MB", "768")
	got = resolveExtIsolation(m, 0)
	if !got.OOMScoreAdjEnabled || got.OOMScoreAdj != 750 || got.MemLimitMB != 768 {
		t.Fatalf("env override = %+v, want oom=750 mem=768", got)
	}

	m.Runtime.MemoryLimitMB = 384
	got = resolveExtIsolation(m, 0)
	if got.MemLimitMB != 384 {
		t.Fatalf("manifest override = %d, want 384", got.MemLimitMB)
	}
	got = resolveExtIsolation(m, 256)
	if got.MemLimitMB != 256 {
		t.Fatalf("setting override = %d, want 256", got.MemLimitMB)
	}
	got = resolveExtIsolation(m, -1)
	if got.MemLimitMB != 0 {
		t.Fatalf("setting disable = %d, want 0", got.MemLimitMB)
	}

	t.Setenv("COLLIE_EXT_OOM_SCORE_ADJ", "off")
	t.Setenv("COLLIE_EXT_MEM_LIMIT_MB", "off")
	m.Runtime.MemoryLimitMB = 0
	got = resolveExtIsolation(m, 0)
	if got.OOMScoreAdjEnabled || got.MemLimitMB != 0 {
		t.Fatalf("off overrides = %+v, want both disabled", got)
	}

	t.Setenv("COLLIE_EXT_OOM_SCORE_ADJ", "5000")
	got = resolveExtIsolation(m, 0)
	if got.OOMScoreAdj != 1000 {
		t.Fatalf("clamped OOMScoreAdj = %d, want 1000", got.OOMScoreAdj)
	}
}

func TestExtApplyMemLimitEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin", "COLLIE_EXTENSION_ID=wechat"}
	env, val := extApplyMemLimitEnv(base, 512)
	if val != "512MiB" {
		t.Fatalf("val = %q, want 512MiB", val)
	}
	found := false
	for _, kv := range env {
		if kv == "GOMEMLIMIT=512MiB" {
			found = true
		}
	}
	if !found {
		t.Fatalf("GOMEMLIMIT=512MiB missing from %v", env)
	}

	explicit := []string{"GOMEMLIMIT=256MiB"}
	env, val = extApplyMemLimitEnv(explicit, 512)
	if val != "256MiB" || len(env) != 1 {
		t.Fatalf("explicit GOMEMLIMIT overwritten: env=%v val=%q", env, val)
	}

	env, val = extApplyMemLimitEnv(base, 0)
	if val != "" || len(env) != len(base) {
		t.Fatalf("disabled limit injected env=%v val=%q", env, val)
	}
}

func TestClassifyExtExitAndSharedCgroupBoundary(t *testing.T) {
	cmd := exec.Command("sh", "-c", "kill -9 $$")
	sigkillErr := cmd.Run()
	if sigkillErr == nil {
		t.Fatal("expected SIGKILL error")
	}

	// Unsolicited SIGKILL -> suspected OOM.
	diag := classifyExtExit(sigkillErr, "", extMemObservation{
		PeakRSSBytes:      460 << 20,
		HostMemUsedBytes:  90 << 30,
		HostMemTotalBytes: 100 << 30,
	}, 512, nil)
	if !diag.SuspectedOOM || diag.OOMReason != "sigkill_unsolicited" || diag.SignalNum != int(syscall.SIGKILL) {
		t.Fatalf("unsolicited SIGKILL diag = %+v", diag)
	}
	if len(diag.Evidence) < 3 {
		t.Fatalf("expected SIGKILL + high RSS + high host mem evidence, got %v", diag.Evidence)
	}

	// P1-1: Shared cgroup oom_kill delta on clean exit 0 MUST NOT mark SuspectedOOM.
	diagCleanCG := classifyExtExit(nil, "", extMemObservation{CgroupOOMKillsDelta: 1}, 512, nil)
	if diagCleanCG.SuspectedOOM || diagCleanCG.OOMReason != "" {
		t.Fatalf("shared cgroup delta on clean exit should not trigger OOM: %+v", diagCleanCG)
	}
	if !strings.Contains(strings.Join(diagCleanCG.Evidence, "\n"), "background only") {
		t.Errorf("expected background-only cgroup evidence, got %v", diagCleanCG.Evidence)
	}

	// P1-1: Supervisor-initiated SIGKILL + shared cgroup delta MUST NOT mark SuspectedOOM.
	diagSup := classifyExtExit(sigkillErr, "ping_timeout", extMemObservation{CgroupOOMKillsDelta: 2}, 512, nil)
	if diagSup.SuspectedOOM || diagSup.ErrorCategory != "ping_timeout" {
		t.Fatalf("supervisor stop should not be flagged OOM: %+v", diagSup)
	}

	// P1-1: Unsolicited SIGKILL corroborated by shared cgroup delta -> sigkill_with_cgroup_oom.
	diagCG := classifyExtExit(sigkillErr, "", extMemObservation{CgroupOOMKillsDelta: 1}, 512, nil)
	if !diagCG.SuspectedOOM || diagCG.OOMReason != "sigkill_with_cgroup_oom" {
		t.Fatalf("SIGKILL + cgroup OOM diag = %+v", diagCG)
	}

	// Exit status 137 -> suspected OOM.
	err137 := exec.Command("sh", "-c", "exit 137").Run()
	diag137 := classifyExtExit(err137, "", extMemObservation{}, 512, nil)
	if !diag137.SuspectedOOM || diag137.OOMReason != "sigkill_unsolicited" || diag137.ExitCode == nil || *diag137.ExitCode != 137 {
		t.Fatalf("exit 137 diag = %+v", diag137)
	}

	// Fixed OOM signature match (never raw log line).
	err1 := exec.Command("sh", "-c", "exit 1").Run()
	diagLog := classifyExtExit(err1, "", extMemObservation{}, 512, []string{"fatal error: runtime: out of memory"})
	if !diagLog.SuspectedOOM || diagLog.OOMReason != "oom_log_signature" || diagLog.OOMSignature != "fatal error: runtime: out of memory" {
		t.Fatalf("log signature diag = %+v", diagLog)
	}

	// Ordinary non-zero exit -> not OOM.
	err2 := exec.Command("sh", "-c", "exit 2").Run()
	diagNorm := classifyExtExit(err2, "", extMemObservation{}, 512, nil)
	if diagNorm.SuspectedOOM || diagNorm.ExitCode == nil || *diagNorm.ExitCode != 2 || diagNorm.ErrorCategory != "exited" {
		t.Fatalf("ordinary exit diag = %+v", diagNorm)
	}
}

func TestExtOOMCircuit(t *testing.T) {
	c := extOOMCircuit{window: 15 * time.Minute, threshold: 3}
	t0 := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)

	if n, tripped := c.record(t0); n != 1 || tripped {
		t.Fatalf("1st OOM: n=%d tripped=%v", n, tripped)
	}
	if n, tripped := c.record(t0.Add(5 * time.Minute)); n != 2 || tripped {
		t.Fatalf("2nd OOM: n=%d tripped=%v", n, tripped)
	}
	if n, tripped := c.record(t0.Add(16 * time.Minute)); n != 2 || tripped {
		t.Fatalf("after expiry: n=%d tripped=%v", n, tripped)
	}
	if n, tripped := c.record(t0.Add(18 * time.Minute)); n != 3 || !tripped {
		t.Fatalf("3rd in window: n=%d tripped=%v, want 3, true", n, tripped)
	}
}

func TestSummarizeExtFrameWhitelistOnly(t *testing.T) {
	reqFrame := extproto.Frame{
		ID:     "p1",
		Method: "connector.secrets.save",
		Params: json.RawMessage(`{"data":"SUPER_SECRET_TOKEN_VALUE"}`),
	}
	got := summarizeExtFrame(reqFrame)
	if strings.Contains(got, "SUPER_SECRET_TOKEN_VALUE") {
		t.Fatalf("secret leaked in frame summary: %q", got)
	}
	if got != "[frame kind=request method=connector.secrets.save]" {
		t.Fatalf("request summary = %q", got)
	}

	errFrame := extproto.Frame{
		ID:    "p2",
		Error: extproto.Errorf(extproto.ErrInternal, "Authorization: Bearer SUPER_SECRET_TOKEN_VALUE"),
	}
	gotErr := summarizeExtFrame(errFrame)
	if strings.Contains(gotErr, "SUPER_SECRET_TOKEN_VALUE") || strings.Contains(gotErr, "Bearer") {
		t.Fatalf("RPC error message leaked in frame summary: %q", gotErr)
	}
	if gotErr != "[frame kind=response err_code=internal]" {
		t.Fatalf("error frame summary = %q", gotErr)
	}
}

func TestExtCrashSnapshotSameSecondOrderingAndFailureAtomicity(t *testing.T) {
	home := t.TempDir()
	sameTS := "2026-12-08T20:00:00Z"

	// P1-2: Same second, reverse PID (9000 then 8000), keepPerExt=1 -> newer PID 8000 MUST survive.
	pOld, err := saveExtCrashSnapshotWithLimits(home, &extCrashSnapshot{
		Timestamp: sameTS, ExtensionID: "ext-a", HostOS: runtime.GOOS, HostArch: runtime.GOARCH, PID: 9000,
	}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	pNew, err := saveExtCrashSnapshotWithLimits(home, &extCrashSnapshot{
		Timestamp: sameTS, ExtensionID: "ext-a", HostOS: runtime.GOOS, HostArch: runtime.GOARCH, PID: 8000,
	}, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pNew); err != nil {
		t.Fatalf("newly saved PID 8000 snapshot missing: %v", err)
	}
	if _, err := os.Stat(pOld); !os.IsNotExist(err) {
		t.Fatalf("older PID 9000 snapshot should have been pruned")
	}

	// P1-2: Same second, reverse extension ID (ext-z then ext-a), keepTotal=1 -> newer ext-a MUST survive.
	home2 := t.TempDir()
	pZ, err := saveExtCrashSnapshotWithLimits(home2, &extCrashSnapshot{
		Timestamp: sameTS, ExtensionID: "ext-z", HostOS: runtime.GOOS, HostArch: runtime.GOARCH, PID: 5000,
	}, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	pA, err := saveExtCrashSnapshotWithLimits(home2, &extCrashSnapshot{
		Timestamp: sameTS, ExtensionID: "ext-a", HostOS: runtime.GOOS, HostArch: runtime.GOARCH, PID: 1000,
	}, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pA); err != nil {
		t.Fatalf("newly saved ext-a snapshot missing: %v", err)
	}
	if _, err := os.Stat(pZ); !os.IsNotExist(err) {
		t.Fatalf("older ext-z snapshot should have been pruned")
	}

	// P2-1: Write failure MUST NOT populate snap.SnapshotPath.
	blockedHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(blockedHome, "diagnostics"), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap := &extCrashSnapshot{ExtensionID: "ext-fail", HostOS: runtime.GOOS, HostArch: runtime.GOARCH, PID: 123}
	if p, err := saveExtCrashSnapshotWithLimits(blockedHome, snap, 10, 30); err == nil || p != "" {
		t.Fatalf("expected save failure, got p=%q err=%v", p, err)
	}
	if snap.SnapshotPath != "" {
		t.Fatalf("failed save left non-empty SnapshotPath: %q", snap.SnapshotPath)
	}
	if errText := formatExtCrashError(snap, extOOMWindow); strings.Contains(errText, "snapshot:") {
		t.Fatalf("failed save error text should not reference snapshot path: %q", errText)
	}
}

func TestExtCrashSnapshotConcurrencyPreservesUnrelatedFiles(t *testing.T) {
	home := t.TempDir()
	dir := extCrashDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := []string{"0000-unrelated.json", "ext-crash-manual.json", "notes.txt"}
	for _, name := range unrelated {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// P0-2: 60 concurrent snapshot writes with keepPerExt=10, keepTotal=30.
	const totalWrites = 60
	var wg sync.WaitGroup
	errs := make(chan error, totalWrites)
	for i := 0; i < totalWrites; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			extID := fmt.Sprintf("ext-%d", idx%4)
			snap := &extCrashSnapshot{
				Timestamp:   time.Now().UTC().Format(time.RFC3339Nano),
				ExtensionID: extID,
				HostOS:      runtime.GOOS,
				HostArch:    runtime.GOARCH,
				PID:         3000 + idx,
			}
			if _, err := saveExtCrashSnapshotWithLimits(home, snap, 10, 30); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent snapshot write failed: %v", err)
	}

	// Every unrelated file MUST remain untouched.
	for _, name := range unrelated {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(b) != "keep-me" {
			t.Fatalf("unrelated file %s damaged or deleted: %q (%v)", name, string(b), err)
		}
	}

	// Count strictly managed files == 30 and check 0600 permissions.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	managed := 0
	for _, e := range entries {
		if extCrashFileRe.MatchString(e.Name()) {
			managed++
			info, err := e.Info()
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("managed snapshot %s perm = %o (%v), want 0600", e.Name(), info.Mode().Perm(), err)
			}
		}
	}
	if managed != 30 {
		t.Fatalf("managed crash snapshots = %d, want 30", managed)
	}
}

func TestExtCrashSnapshotAdversarialZeroSecretPersistence(t *testing.T) {
	const synthSecret = "SYNTH_SECRET_TOKEN_NEVER_PERSIST_987654"

	cases := []struct {
		name         string
		behavior     string
		wantCode     *int
		wantCat      string
		wantOOM      bool
		wantOOMSig   string
		wantNonJSON  bool
		wantErrFrame bool
	}{
		{
			name:         "nonzero_stderr_broken_stdout_rpc_error",
			behavior:     "exit_after_init",
			wantCode:     intPtr(42),
			wantCat:      "exited",
			wantNonJSON:  true,
			wantErrFrame: true,
		},
		{
			name:       "oom_signature_with_secret_on_stderr",
			behavior:   "oom_log_with_secret",
			wantCode:   intPtr(1),
			wantCat:    "exited",
			wantOOM:    true,
			wantOOMSig: "memoryerror",
		},
		{
			name:     "init_rpc_error_with_secret",
			behavior: "init_error_with_secret",
			wantCat:  "init_error",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			man := crasherManifest("adv-" + strings.ReplaceAll(tc.name[:8], "_", "-"))
			hdr := extStartHeader{
				ID:          man.ID,
				Manifest:    man,
				HostVersion: "test",
				Config: map[string]any{
					"behavior":     tc.behavior,
					"exit_code":    float64(42),
					"exit_ms":      float64(30),
					"secret_value": synthSecret,
				},
			}

			ps := &extProcs{byID: map[string]*extProc{}}
			p := &extProc{
				home:           home,
				id:             man.ID,
				key:            extKey(hdr),
				hdr:            hdr,
				inflight:       map[string]struct{}{},
				own:            map[string]chan extproto.Frame{},
				quit:           make(chan struct{}),
				done:           make(chan struct{}),
				backoffFirst:   5 * time.Second,
				memSampleEvery: 20 * time.Millisecond,
			}
			ps.byID[man.ID] = p
			go p.run(ps)
			t.Cleanup(func() { p.shutdown() })

			waitFor(t, "crash state with snapshot", func() bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return p.state.State == extFailed && p.lastCrash != nil && p.lastCrash.Path != ""
			})

			p.mu.Lock()
			st := p.stateLocked()
			p.mu.Unlock()

			// Synthetic secret must NEVER appear in state Error or LastCrash.
			if strings.Contains(st.Error, synthSecret) || strings.Contains(st.LastCrash.Summary, synthSecret) {
				t.Fatalf("synthetic secret leaked into extProcState: error=%q summary=%q", st.Error, st.LastCrash.Summary)
			}
			if !strings.Contains(st.Error, st.LastCrash.Path) {
				t.Errorf("state Error %q should reference snapshot path %q", st.Error, st.LastCrash.Path)
			}

			raw, err := os.ReadFile(st.LastCrash.Path)
			if err != nil {
				t.Fatalf("read crash snapshot: %v", err)
			}
			if strings.Contains(string(raw), synthSecret) {
				t.Fatalf("P0-1 violation: synthetic secret persisted to crash snapshot:\n%s", raw)
			}

			var snap extCrashSnapshot
			if err := json.Unmarshal(raw, &snap); err != nil {
				t.Fatalf("parse crash snapshot: %v", err)
			}
			if snap.ErrorCategory != tc.wantCat {
				t.Errorf("ErrorCategory = %q, want %q", snap.ErrorCategory, tc.wantCat)
			}
			if tc.wantCode != nil && (snap.ExitCode == nil || *snap.ExitCode != *tc.wantCode) {
				t.Errorf("ExitCode = %v, want %d", snap.ExitCode, *tc.wantCode)
			}
			if snap.SuspectedOOM != tc.wantOOM {
				t.Errorf("SuspectedOOM = %v, want %v", snap.SuspectedOOM, tc.wantOOM)
			}
			if tc.wantOOMSig != "" && snap.OOMSignature != tc.wantOOMSig {
				t.Errorf("OOMSignature = %q, want %q", snap.OOMSignature, tc.wantOOMSig)
			}
			if tc.wantNonJSON && snap.StdoutNonJSONCount == 0 {
				t.Errorf("expected StdoutNonJSONCount > 0, got 0")
			}
			if tc.wantErrFrame {
				joined := strings.Join(snap.StdoutFrameSummary, "\n")
				if !strings.Contains(joined, "err_code=internal") {
					t.Errorf("expected safe err_code=internal in StdoutFrameSummary, got %v", snap.StdoutFrameSummary)
				}
				if !strings.Contains(joined, "method=connector.secrets.save") {
					t.Errorf("expected method=connector.secrets.save in StdoutFrameSummary, got %v", snap.StdoutFrameSummary)
				}
			}
		})
	}
}

func intPtr(v int) *int { return &v }

func TestExtSIGKILLAndOOMCircuitBreakerPausesRestart(t *testing.T) {
	home := t.TempDir()
	man := crasherManifest("crash-oom")
	hdr := extStartHeader{
		ID:          man.ID,
		Manifest:    man,
		HostVersion: "test",
		Config: map[string]any{
			"behavior": "self_sigkill",
			"exit_ms":  float64(20),
		},
	}

	ps := &extProcs{byID: map[string]*extProc{}}
	p := &extProc{
		home:           home,
		id:             man.ID,
		key:            extKey(hdr),
		hdr:            hdr,
		inflight:       map[string]struct{}{},
		own:            map[string]chan extproto.Frame{},
		quit:           make(chan struct{}),
		done:           make(chan struct{}),
		backoffFirst:   20 * time.Millisecond,
		backoffMost:    50 * time.Millisecond,
		recoveredAfter: time.Millisecond,
		memSampleEvery: 10 * time.Millisecond,
		oomCircuit:     extOOMCircuit{window: 15 * time.Minute, threshold: 3},
	}
	ps.byID[man.ID] = p
	go p.run(ps)
	t.Cleanup(func() { p.shutdown() })

	waitFor(t, "OOM circuit breaker pause after 3 SIGKILL exits", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.state.State == extFailed && p.state.Paused
	})

	time.Sleep(150 * time.Millisecond)

	p.mu.Lock()
	st := p.stateLocked()
	p.mu.Unlock()

	if !st.Paused || st.State != extFailed {
		t.Fatalf("expected paused error state, got %+v", st)
	}
	if st.LastCrash == nil || !st.LastCrash.SuspectedOOM || !st.LastCrash.CircuitTripped {
		t.Fatalf("expected suspected OOM + circuit tripped in LastCrash, got %+v", st.LastCrash)
	}
	if !strings.Contains(st.Error, "paused auto-restart") || !strings.Contains(st.Error, st.LastCrash.Path) {
		t.Errorf("error text should mention pause and snapshot path, got %q", st.Error)
	}

	entries, err := os.ReadDir(extCrashDir(home))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected exactly 3 crash snapshots before pausing, got %d", len(entries))
	}
	raw, err := os.ReadFile(st.LastCrash.Path)
	if err != nil {
		t.Fatal(err)
	}
	var snap extCrashSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if !snap.SuspectedOOM || snap.OOMReason != "sigkill_unsolicited" || snap.OOMRecentCount != 3 || !snap.CircuitTripped {
		t.Fatalf("unexpected final OOM snapshot: %+v", snap)
	}
	if snap.SignalNum != int(syscall.SIGKILL) {
		t.Errorf("expected SIGKILL signal num %d, got %d (%q)", syscall.SIGKILL, snap.SignalNum, snap.Signal)
	}
}

func TestExtIntentionalStopWritesNoCrashSnapshot(t *testing.T) {
	home := t.TempDir()
	man := crasherManifest("clean-stop")
	hdr := extStartHeader{
		ID:          man.ID,
		Manifest:    man,
		HostVersion: "test",
		Config:      map[string]any{"behavior": "stay"},
	}

	ps := &extProcs{byID: map[string]*extProc{}}
	p := &extProc{
		home:     home,
		id:       man.ID,
		key:      extKey(hdr),
		hdr:      hdr,
		inflight: map[string]struct{}{},
		own:      map[string]chan extproto.Frame{},
		quit:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	ps.byID[man.ID] = p
	go p.run(ps)

	waitFor(t, "clean-stop running", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.state.State == extRunning && p.state.PID > 0
	})
	p.shutdown()

	if entries, err := os.ReadDir(extCrashDir(home)); err == nil && len(entries) > 0 {
		t.Fatalf("intentional shutdown should not write crash snapshots, found %d", len(entries))
	}
}

func TestExtMemoryLimitOverrideViaAPI(t *testing.T) {
	srv := &Server{token: "tok"}
	_, h, _ := newExtTestHubOn(t, srv)
	h.mu.Lock()
	h.cat["crasher"] = crasherManifest("crasher")
	h.mu.Unlock()
	t.Cleanup(func() {
		_, _ = h.configure("crasher", func(x *ExtSetting) { x.Enabled = false })
	})

	routes := srv.Routes()
	doPost := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/ext/crasher", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		routes.ServeHTTP(rr, req)
		return rr
	}

	if rr := doPost(`{"memory_limit_mb":-2}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid memory_limit_mb status = %d, want 400", rr.Code)
	}
	if rr := doPost(`{"memory_limit_mb":999999}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("too large memory_limit_mb status = %d, want 400", rr.Code)
	}

	if rr := doPost(`{"enabled":true,"memory_limit_mb":256,"config":{"behavior":"stay"}}`); rr.Code != http.StatusOK {
		t.Fatalf("enable with memory limit status = %d body=%s", rr.Code, rr.Body.String())
	}
	waitFor(t, "crasher running with 256MiB GOMEMLIMIT", func() bool {
		v := h.view("crasher")
		return v.Proc != nil && v.Proc.State == extRunning &&
			v.Proc.Isolation != nil && v.Proc.Isolation.GoMemLimit == "256MiB" &&
			v.Status != nil && v.Status.Account == "gomemlimit=256MiB"
	})
	firstPID := h.view("crasher").Proc.PID

	if rr := doPost(`{"memory_limit_mb":384}`); rr.Code != http.StatusOK {
		t.Fatalf("update memory limit status = %d body=%s", rr.Code, rr.Body.String())
	}
	waitFor(t, "crasher restarted with 384MiB GOMEMLIMIT", func() bool {
		v := h.view("crasher")
		return v.Proc != nil && v.Proc.State == extRunning && v.Proc.PID != firstPID &&
			v.Proc.Isolation != nil && v.Proc.Isolation.GoMemLimit == "384MiB" &&
			v.Status != nil && v.Status.Account == "gomemlimit=384MiB"
	})
}

// TestExtSampleGateSkipsWhenReapedOrExited verifies P1-6: once reaping starts
// or exited closes simultaneously with a sampling tick, no procfs write runs.
func TestExtSampleGateSkipsWhenReapedOrExited(t *testing.T) {
	var gate extSampleGate
	exited := make(chan struct{})
	called := 0
	if ok := gate.runIfAlive(exited, func() { called++ }); !ok || called != 1 {
		t.Fatalf("alive gate: ok=%v called=%d, want true, 1", ok, called)
	}

	// Mark reaped before exited closes (simulating Wait starting while tick fires).
	gate.markReaped()
	if ok := gate.runIfAlive(exited, func() { called++ }); ok || called != 1 {
		t.Fatalf("reaped gate should skip sampling: ok=%v called=%d", ok, called)
	}

	// Closed exited channel also skips even on a fresh gate.
	var gate2 extSampleGate
	close(exited)
	if ok := gate2.runIfAlive(exited, func() { called++ }); ok || called != 1 {
		t.Fatalf("exited gate should skip sampling: ok=%v called=%d", ok, called)
	}
}

// BenchmarkExtStdoutFrameSingleDecode8MiB verifies P1-5: stdout frame handling
// decodes each 8 MiB JSON frame exactly once and summarizes from the already
// decoded envelope without a second unmarshal.
func BenchmarkExtStdoutFrameSingleDecode8MiB(b *testing.B) {
	payload := strings.Repeat("a", 8<<20)
	line, err := json.Marshal(extproto.Frame{
		ID:     "h1",
		Result: json.RawMessage(`{"blob":"` + payload + `"}`),
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var f extproto.Frame
		if err := json.Unmarshal(line, &f); err != nil {
			b.Fatal(err)
		}
		if sum := summarizeExtFrame(f); sum == "" {
			b.Fatal("empty summary")
		}
	}
}
