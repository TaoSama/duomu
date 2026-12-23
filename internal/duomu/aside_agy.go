package duomu

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

func agyAsideArgs(router routerView) []string {
	// agy runs with an isolated temporary HOME per invocation (see
	// prepareIsolatedAgyHome) carrying only OAuth credentials and settings so
	// --no-server never contends with interactive agy or Antigravity Desktop
	// language_server over ~/.gemini/antigravity-cli/conversations/.
	args := []string{"--no-server", "--sandbox", "--disable-slash-commands",
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--print-timeout", asideTimeout.String()}
	// An empty print flag enables stream input. The one prompt travels on
	// stdin, keeping selected text out of argv and within the same size limit
	// as the other engines.
	return append(append(args, modelArgs(router.Kind, router.Model, router.Effort)...), "-p=")
}

// prepareIsolatedAgyHome builds a per-invocation temporary HOME for `agy --no-server`
// so its embedded language_server writes conversations/ and conversation_summaries.db
// into an isolated directory instead of racing with concurrent agy instances or
// Antigravity Desktop over ~/.gemini/antigravity-cli/ ("its database was initialized
// by another opener" -> "backend returned an empty conversation id").
// OAuth tokens, installation_id, settings.json, gcloud ADC config, and (on macOS)
// Keychains/Preferences symlinks are carried into the isolated HOME.
func prepareIsolatedAgyHome(realHome, dir string) (string, error) {
	isoHome := filepath.Join(dir, "agy-home")
	isoAppDir := filepath.Join(isoHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(isoAppDir, 0o700); err != nil {
		return "", err
	}
	srcHome := cmp.Or(strings.TrimSpace(realHome), strings.TrimSpace(os.Getenv("HOME")))
	if srcHome == "" {
		return isoHome, nil
	}

	srcAppDir := filepath.Join(srcHome, ".gemini", "antigravity-cli")
	allowExact := map[string]bool{
		"antigravity-oauth-token":         true,
		"antigravity-oauth-token-unified": true,
		"auth-tokens.json":                true,
		"auth-tokens-v2.json":             true,
		"auth-state.json":                 true,
		"installation_id":                 true,
		"settings.json":                   true,
	}
	if entries, err := os.ReadDir(srcAppDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			lower := strings.ToLower(name)
			if !allowExact[name] {
				if (!strings.Contains(lower, "oauth") && !strings.Contains(lower, "token")) ||
					strings.HasSuffix(lower, ".db") || strings.HasSuffix(lower, ".db-wal") ||
					strings.HasSuffix(lower, ".db-shm") || strings.HasSuffix(lower, ".log") ||
					strings.HasSuffix(lower, ".pb") {
					continue
				}
			}
			srcPath := filepath.Join(srcAppDir, name)
			info, err := os.Stat(srcPath)
			if err != nil || !info.Mode().IsRegular() || info.Size() > 2*1024*1024 {
				continue
			}
			raw, err := os.ReadFile(srcPath)
			if err != nil {
				continue
			}
			_ = os.WriteFile(filepath.Join(isoAppDir, name), raw, 0o600)
		}
	}

	if gcloudSrc := filepath.Join(srcHome, ".config", "gcloud"); dirExists(gcloudSrc) {
		if os.MkdirAll(filepath.Join(isoHome, ".config"), 0o700) == nil {
			_ = os.Symlink(gcloudSrc, filepath.Join(isoHome, ".config", "gcloud"))
		}
	}

	if runtime.GOOS == "darwin" {
		linkMacKeychainDirs(srcHome, isoHome)
	}
	return isoHome, nil
}

func linkMacKeychainDirs(srcHome, isoHome string) {
	libDst := filepath.Join(isoHome, "Library")
	if os.MkdirAll(libDst, 0o700) != nil {
		return
	}
	for _, sub := range []string{"Keychains", "Preferences"} {
		src := filepath.Join(srcHome, "Library", sub)
		if dirExists(src) {
			_ = os.Symlink(src, filepath.Join(libDst, sub))
		}
	}
	if gcloudApp := filepath.Join(srcHome, "Library", "Application Support", "gcloud"); dirExists(gcloudApp) {
		appSup := filepath.Join(libDst, "Application Support")
		if os.MkdirAll(appSup, 0o700) == nil {
			_ = os.Symlink(gcloudApp, filepath.Join(appSup, "gcloud"))
		}
	}
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// applyIsolatedAgyHome sets HOME=isoHome on the agy process without breaking
// interactive shell startup (~/.zshrc) when asideCommand had to wrap an alias
// referencing shell variables via `shell -ic ...`.
func applyIsolatedAgyHome(cmd *exec.Cmd, isoHome string) {
	if cmd == nil || isoHome == "" {
		return
	}
	if len(cmd.Args) == 3 && cmd.Args[1] == "-ic" {
		cmd.Args[2] = "HOME=" + shellQuote(isoHome) + " " + cmd.Args[2]
		return
	}
	cmd.Env = setEnvKV(cmd.Env, "HOME", isoHome)
}

func isAgyConversationStartRace(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "empty conversation id") ||
		strings.Contains(msg, "initialized by another opener") ||
		strings.Contains(msg, "failed to start conversation")
}

func agyAsideInput(prompt string) (*bytes.Buffer, error) {
	var input bytes.Buffer
	err := json.NewEncoder(&input).Encode(map[string]any{
		"event":   "user",
		"message": map[string]string{"role": "user", "content": prompt},
	})
	return &input, err
}

type agyAsideResult struct {
	Status   string `json:"status"`
	Response string `json:"response"`
	Error    string `json:"error"`
}

var errAgyAsideNoResult = errors.New("agy gave no result")

func agyAsideReply(out []byte, envs ...[]string) (string, error) {
	var result agyAsideResult
	var streamed strings.Builder
	if json.Unmarshal(out, &result) != nil || result.Status == "" {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		for _, line := range lines {
			var frame struct {
				Event      string         `json:"event"`
				Result     agyAsideResult `json:"result"`
				StepUpdate *struct {
					StepType  string `json:"step_type"`
					TextDelta string `json:"text_delta"`
				} `json:"step_update"`
			}
			if json.Unmarshal([]byte(line), &frame) != nil {
				continue
			}
			if frame.Event == "step_update" && frame.StepUpdate != nil && frame.StepUpdate.StepType == "agent_response" && frame.StepUpdate.TextDelta != "" {
				streamed.WriteString(frame.StepUpdate.TextDelta)
			} else if frame.Event == "result" {
				result = frame.Result
			}
		}
	}
	if result.Status == "" {
		return "", errAgyAsideNoResult
	}
	if !strings.EqualFold(result.Status, "SUCCESS") {
		return "", fmt.Errorf("agy: %s", clip(oneLine(redactAgyErrorText(cmp.Or(strings.TrimSpace(result.Error), result.Status), envs...)), 240))
	}
	if reply := strings.TrimSpace(result.Response); reply != "" {
		return reply, nil
	}
	if reply := strings.TrimSpace(streamed.String()); reply != "" {
		return reply, nil
	}
	return "", errAgyAsideNoResult
}

func agyAsideOutput(ctx context.Context, out []byte, stderr string, runErr error, envs ...[]string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	reply, parseErr := agyAsideReply(out, envs...)
	if runErr == nil {
		return reply, parseErr
	}
	var msg string
	if parseErr != nil && !errors.Is(parseErr, errAgyAsideNoResult) {
		msg = parseErr.Error()
	} else {
		msg = strings.TrimSpace(stderr)
		if stdout := strings.TrimSpace(string(out)); msg == "" && !strings.HasPrefix(stdout, "{") && !strings.Contains(stdout, "\n{") {
			msg = stdout
		}
	}
	if msg != "" {
		return "", fmt.Errorf("%w: %s", runErr, clip(oneLine(redactAgyErrorText(msg, envs...)), 240))
	}
	return "", runErr
}

var (
	agyURLCredRe      = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s"'<>]+@`)
	agyTruncURLCredRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/\s"'<>@:\[]+):([^/\s"'<>@]+)$`)
	agyAuthSchemeRe   = regexp.MustCompile(`(?i)\b(bearer|basic)\s+([^\s"',;}{)\]]+)`)
	agyInlineSecretRe = regexp.MustCompile(`(?i)\b([a-z0-9_-]*(?:token|api[_-]?key|secret|pass(?:word|wd)?)|authorization|proxy-authorization)["']?\s*([:=])\s*["']?([^\s"',;}{)\]&]+)["']?`)
)

func redactTruncatedURLCred(s string, envs [][]string) string {
	loc := agyTruncURLCredRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return s
	}
	scheme, head, tail := s[loc[2]:loc[3]], s[loc[4]:loc[5]], s[loc[6]:loc[7]]
	allDigits := true
	for i := 0; i < len(tail); i++ {
		if tail[i] < '0' || tail[i] > '9' {
			allDigits = false
			break
		}
	}
	redact := !allDigits || tail[0] == '0' || len(tail) > 5
	if !redact {
		if port, err := strconv.Atoi(tail); err != nil || port > 65535 {
			redact = true
		}
	}
	for _, env := range envs {
		if redact {
			break
		}
		for _, k := range agyProxyEndpointKeys {
			u, err := url.Parse(strings.TrimSpace(envLookup(env, k)))
			if err != nil || u.User == nil {
				continue
			}
			if u.User.Username() != "" && u.User.Username() == head {
				redact = true
				break
			}
			if pw, ok := u.User.Password(); ok && len(tail) >= 3 && strings.HasPrefix(pw, tail) {
				redact = true
				break
			}
		}
	}
	if !redact {
		return s
	}
	return s[:loc[0]] + scheme + "[REDACTED]"
}

// redactAgyErrorText scrubs proxy URL credentials, Bearer/Basic/API tokens,
// inline secret assignments, and any exact proxy password substrings in envs.
func redactAgyErrorText(s string, envs ...[]string) string {
	if s == "" {
		return ""
	}
	for _, env := range envs {
		for _, k := range agyProxyEndpointKeys {
			u, err := url.Parse(strings.TrimSpace(envLookup(env, k)))
			if err != nil || u.User == nil {
				continue
			}
			if ui := u.User.String(); len(ui) >= 4 {
				s = strings.ReplaceAll(s, ui, "[REDACTED]")
			}
			if pw, ok := u.User.Password(); ok && len(pw) >= 4 {
				s = strings.ReplaceAll(s, pw, "[REDACTED]")
				if dec, derr := url.QueryUnescape(pw); derr == nil && len(dec) >= 4 && dec != pw {
					s = strings.ReplaceAll(s, dec, "[REDACTED]")
				}
			}
		}
	}
	s = agyURLCredRe.ReplaceAllString(s, "$1[REDACTED]@")
	s = redactTruncatedURLCred(s, envs)
	s = agyAuthSchemeRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = secretBearerRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = secretPrefixRe.ReplaceAllString(s, "[REDACTED]")
	s = agyInlineSecretRe.ReplaceAllString(s, "$1$2[REDACTED]")
	return smallModelInlineSecretRe.ReplaceAllString(s, "$1=[REDACTED]")
}

type redactedError struct {
	msg string
	err error
}

func (e redactedError) Error() string { return e.msg }
func (e redactedError) Unwrap() error { return e.err }

func redactAgyError(err error, envs ...[]string) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	raw := err.Error()
	if redacted := redactAgyErrorText(raw, envs...); redacted != raw {
		return redactedError{msg: redacted, err: err}
	}
	return err
}
