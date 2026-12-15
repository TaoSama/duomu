package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Antigravity and Claude Code ask whether you trust a folder the first time
// they run in it, even with --dangerously-skip-permissions: folder trust is
// its own setting. When Collie starts an agy or claude agent with permissions
// bypassed (the human's choice in settings), it trusts the folder first, so a
// new worker doesn't sit on that dialog.

// agySettings is where agy keeps trustedWorkspaces.
func agySettings(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// claudeStateFile is the default location where Claude Code stores per-project
// trust acceptance when CLAUDE_CONFIG_DIR is unset.
func claudeStateFile(home string) string {
	return filepath.Join(home, ".claude.json")
}

func trustPaths(dir string) ([]string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("not an absolute folder: %q", dir)
	}
	want := []string{filepath.Clean(dir)}
	if r, err := filepath.EvalSymlinks(dir); err == nil && r != "" {
		r = filepath.Clean(r)
		if !slices.Contains(want, r) {
			want = append(want, r)
		}
	}
	return want, nil
}

// trustAgyFolder adds dir (and the path it resolves to) to agy's trusted
// workspaces on this computer, keeping every other setting as it is.
func trustAgyFolder(home, dir string) error {
	if home == "" {
		return fmt.Errorf("empty home directory")
	}
	want, err := trustPaths(dir)
	if err != nil {
		return err
	}
	file := agySettings(home)
	return updateTrustJSON(file, func(cfg map[string]json.RawMessage) (bool, error) {
		var trusted []string
		if raw, ok := cfg["trustedWorkspaces"]; ok && !isBlankOrNullJSON(raw) {
			if err := json.Unmarshal(raw, &trusted); err != nil {
				return false, fmt.Errorf("%s: trustedWorkspaces: %w", file, err)
			}
		}
		added := false
		for _, p := range want {
			if !slices.Contains(trusted, p) {
				trusted, added = append(trusted, p), true
			}
		}
		if !added {
			return false, nil
		}
		cfg["trustedWorkspaces"], _ = json.Marshal(trusted)
		return true, nil
	})
}

// trustClaudeFolder ensures dir (and its symlink target when different) is
// trusted in the default ~/.claude.json state file.
func trustClaudeFolder(home, dir string) error {
	if home == "" {
		return fmt.Errorf("empty home directory")
	}
	return trustClaudeFolderAt(claudeStateFile(home), dir)
}

// trustClaudeFolderAt ensures dir (and its symlink target when different) is
// trusted in stateFile without ever overwriting an existing file owned by
// another writer. If stateFile does not exist yet (including a dangling symlink
// target), it is created atomically via os.Link (mode 0600) so a concurrent
// creator never loses its write. If stateFile already exists, it is validated
// read-only: already-trusted folders succeed immediately, while untrusted
// folders defer cleanly to Claude Code's interactive trust confirmation.
func trustClaudeFolderAt(stateFile, dir string) error {
	if stateFile == "" {
		return fmt.Errorf("empty claude state file")
	}
	want, err := trustPaths(dir)
	if err != nil {
		return err
	}
	trustFileMu.Lock()
	defer trustFileMu.Unlock()

	target, err := resolveTrustFileTarget(stateFile)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	unlock, err := acquireTrustLock(target)
	if err != nil {
		return err
	}
	defer unlock()

	curTarget, err := resolveTrustFileTarget(stateFile)
	if err != nil {
		return err
	}
	if curTarget != target {
		return fmt.Errorf("%s: target changed concurrently", stateFile)
	}

	fi, statErr := os.Lstat(target)
	if statErr == nil {
		if fi.IsDir() {
			return fmt.Errorf("%s: is a directory", target)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: refusing to update non-regular file", target)
		}
		b, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		cfg, err := unmarshalJSONObject(target, b)
		if err != nil {
			return err
		}
		if claudeStateAlreadyTrusted(target, cfg, want) {
			return nil
		}
		// Validate projects structure so malformed files report parse errors.
		if raw, ok := cfg["projects"]; ok && !isBlankOrNullJSON(raw) {
			projects, err := unmarshalJSONObject(target+": projects", raw)
			if err != nil {
				return err
			}
			for _, p := range want {
				if prow, ok := projects[p]; ok && !isBlankOrNullJSON(prow) {
					if _, err := unmarshalJSONObject(fmt.Sprintf("%s: projects[%q]", target, p), prow); err != nil {
						return err
					}
				}
			}
		}
		return errClaudeTrustDeferToDialog
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}

	projects := make(map[string]map[string]bool, len(want))
	for _, p := range want {
		projects[p] = map[string]bool{"hasTrustDialogAccepted": true}
	}
	out, err := json.MarshalIndent(map[string]any{"projects": projects}, "", "  ")
	if err != nil {
		return err
	}
	tmpName, err := writeTempFile0600(filepath.Dir(target), append(out, '\n'))
	if err != nil {
		return err
	}
	defer os.Remove(tmpName)
	if err := os.Link(tmpName, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errClaudeTrustDeferToDialog
		}
		return err
	}
	return nil
}

func claudeStateAlreadyTrusted(label string, cfg map[string]json.RawMessage, want []string) bool {
	raw, ok := cfg["projects"]
	if !ok || isBlankOrNullJSON(raw) {
		return false
	}
	projects, err := unmarshalJSONObject(label+": projects", raw)
	if err != nil {
		return false
	}
	for _, p := range want {
		prow, ok := projects[p]
		if !ok || isBlankOrNullJSON(prow) {
			return false
		}
		entry, err := unmarshalJSONObject(fmt.Sprintf("%s: projects[%q]", label, p), prow)
		if err != nil {
			return false
		}
		var accepted bool
		if flag, ok := entry["hasTrustDialogAccepted"]; !ok || json.Unmarshal(flag, &accepted) != nil || !accepted {
			return false
		}
	}
	return true
}

func isPreTrustKind(kind string) bool {
	return kind == "agy" || kind == "claude"
}

func (s *Server) resolveClaudeStateFile(ctx context.Context, aliasName string, localAlias *LauncherAlias, explicitConfigDir string) (string, error) {
	if s.home == "" {
		return "", fmt.Errorf("empty home directory")
	}
	resolveConfigDir := func(raw string) (string, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" || shellOnly(raw) {
			return "", fmt.Errorf("unconfirmed CLAUDE_CONFIG_DIR %q", raw)
		}
		cfgDir := expandTilde(raw, s.home)
		if !filepath.IsAbs(cfgDir) {
			return "", fmt.Errorf("non-absolute CLAUDE_CONFIG_DIR %q", raw)
		}
		return filepath.Join(filepath.Clean(cfgDir), ".claude.json"), nil
	}
	if localAlias == nil && aliasName != "" {
		a, err := s.aliasOn(ctx, "", aliasName, "claude")
		if err != nil {
			return "", fmt.Errorf("resolve alias %q: %w", aliasName, err)
		}
		localAlias = a
	}
	if localAlias != nil {
		raw, hasRaw := localAlias.rawEnv["CLAUDE_CONFIG_DIR"]
		hasEnv := slices.Contains(localAlias.Env, "CLAUDE_CONFIG_DIR")
		if hasEnv && !hasRaw && localAlias.Name != "" {
			if a, err := s.aliasOn(ctx, "", localAlias.Name, "claude"); err == nil {
				localAlias = a
				raw, hasRaw = localAlias.rawEnv["CLAUDE_CONFIG_DIR"]
			}
		}
		if hasRaw || hasEnv {
			if !hasRaw {
				return "", fmt.Errorf("alias %q sets CLAUDE_CONFIG_DIR without a local value", localAlias.Name)
			}
			return resolveConfigDir(raw)
		}
	}
	if strings.TrimSpace(explicitConfigDir) != "" {
		return resolveConfigDir(explicitConfigDir)
	}
	if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" {
		return resolveConfigDir(envDir)
	}
	return claudeStateFile(s.home), nil
}

func (s *Server) trustLocalForStart(ctx context.Context, kind, dir, aliasName string, localAlias *LauncherAlias, explicitConfigDir string) error {
	switch kind {
	case "agy":
		return trustAgyFolder(s.home, dir)
	case "claude":
		stateFile, err := s.resolveClaudeStateFile(ctx, aliasName, localAlias, explicitConfigDir)
		if err != nil {
			return err
		}
		return trustClaudeFolderAt(stateFile, dir)
	default:
		return fmt.Errorf("unsupported trust kind: %q", kind)
	}
}

// trustForStart trusts cwd for an agy or claude agent about to start with
// bypassed permissions, on the machine it runs on. Strictly gated on
// --dangerously-skip-permissions so AskPermissions mode never pre-writes trust.
// Failures only get logged: the worst case is the dialog Collie already shows
// as "needs you" (or auto-confirms via answerTrust when bypassing permissions).
func (s *Server) trustForStart(ctx context.Context, machine, herdrKind, cwd string, alias *LauncherAlias, env map[string]string, args []string) {
	if !isPreTrustKind(herdrKind) || !slices.Contains(args, "--dangerously-skip-permissions") {
		return
	}
	aliasName := ""
	if alias != nil {
		aliasName = alias.Name
	}
	configDir := ""
	if env != nil {
		configDir = env["CLAUDE_CONFIG_DIR"]
	}
	var err error
	if mc, e := s.herdr.machine(machine); e != nil {
		err = e
	} else if mc.Local {
		err = s.trustLocalForStart(ctx, herdrKind, s.expand(cwd), aliasName, alias, configDir)
	} else {
		err = s.trustRemote(ctx, machine, herdrKind, cwd, aliasName, configDir)
	}
	if err != nil && !errors.Is(err, errClaudeTrustDeferToDialog) {
		log.Printf("%s 目录信任没写上（%s %s）：%v", herdrKind, machine, cwd, err)
	}
}

func (s *Server) trustRemote(ctx context.Context, machine, kind, cwd, aliasName, configDir string) error {
	client, err := s.herdr.Client(machine)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	in := map[string]string{"kind": kind, "dir": cwd}
	if aliasName != "" {
		in["alias"] = aliasName
	}
	if configDir != "" {
		in["config_dir"] = configDir
	}
	return nodeJSONWithStatusError(ctx, client, http.MethodPost, "/api/trust", in, nil, func(resp *http.Response) error {
		return fmt.Errorf("node: %s", resp.Status) // an older node: 404 or 400
	})
}

// trustFolder is the node side of trustRemote.
func (s *Server) trustFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind      string `json:"kind"`
		Dir       string `json:"dir"`
		Alias     string `json:"alias"`
		ConfigDir string `json:"config_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !isPreTrustKind(body.Kind) {
		writeJSON(w, 400, map[string]any{"error": "want {kind: agy|claude, dir}"})
		return
	}
	if err := s.trustLocalForStart(r.Context(), body.Kind, s.expand(body.Dir), body.Alias, nil, body.ConfigDir); err != nil {
		if errors.Is(err, errClaudeTrustDeferToDialog) {
			writeJSON(w, 200, map[string]any{"ok": true, "deferred": true})
			return
		}
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
