package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/TaoSama/duomu/extensions"
)

// Installing a packaged extension (extensions/README.md §9): download each
// file of the package from its pinned address, check its sha256, then move
// the whole package into place. One file off and nothing is left behind.

const extFileMost = 96 << 20 // a program built for one platform fits

func extDir(home, id string) string { return filepath.Join(home, "ext", id) }

type extInstalled struct {
	Version string `json:"version"`
	Source  string `json:"source"` // base and files, hashed: a changed pin reinstalls
	At      string `json:"at"`
}

// extPackageDir is where m's package lives once installed ("" for builtins).
func extPackageDir(home string, m *ExtManifest) string {
	if m.Source == nil && !m.Local && m.Market == nil {
		return ""
	}
	return filepath.Join(extDir(home, m.ID), "pkg", m.Version)
}

// pinned is where m's files come from and their sha256s: its source, or
// the hub's copy of a marketplace package.
func pinned(m *ExtManifest) (base string, files map[string]string) {
	if m.Market != nil {
		return marketSourceHub + m.ID + "/" + m.Version + "/", m.Market.Files
	}
	return m.Source.Base, m.Source.Files
}

// platformPinnedFiles keeps the files this computer needs from a pinned set.
// When runtime.command is a {"GOOS-GOARCH": path} map, the other platforms'
// command binaries are dropped while the current platform binary and every
// common asset stay. A plain string command, an empty command or a map that
// has no entry for this platform returns the whole map: without a definite
// current-platform command there is nothing safe to exclude.
func platformPinnedFiles(m *ExtManifest, files map[string]string, goos, goarch string) map[string]string {
	current, err := m.command(goos, goarch)
	if err != nil {
		return files
	}
	var per map[string]string
	if err := json.Unmarshal(m.Runtime.Command, &per); err != nil || len(per) == 0 {
		return files
	}
	other := map[string]bool{}
	for key, p := range per {
		if key == goos+"-"+goarch {
			continue
		}
		if cp := path.Clean(p); cp != current {
			other[cp] = true
		}
	}
	if len(other) == 0 {
		return files
	}
	out := make(map[string]string, len(files))
	for rel, sum := range files {
		if other[path.Clean(filepath.ToSlash(rel))] {
			continue
		}
		out[rel] = sum
	}
	return out
}

// bundledFiles is what Duomu itself carries of a built-in package
// (extensions/<id>/pkg/): its own code, next to the pinned files.
func bundledFiles(m *ExtManifest) (map[string][]byte, error) {
	if m.Source == nil || m.Market != nil || m.Local {
		return nil, nil
	}
	root := m.ID + "/pkg"
	if _, err := fs.Stat(extensions.Bundled, root); errors.Is(err, fs.ErrNotExist) {
		return nil, nil // nothing bundled
	} else if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	err := fs.WalkDir(extensions.Bundled, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(extensions.Bundled, p)
		out[strings.TrimPrefix(p, root+"/")] = b
		return err
	})
	return out, err
}

func sourceKey(m *ExtManifest, bundled map[string][]byte) string {
	base, files := pinned(m)
	files = platformPinnedFiles(m, files, runtime.GOOS, runtime.GOARCH)
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	h := sha256.New()
	io.WriteString(h, base+"\n")
	for _, p := range names {
		io.WriteString(h, files[p]+"  "+p+"\n")
	}
	names = names[:0]
	for p := range bundled {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		io.WriteString(h, sha256Hex(bundled[p])+"  bundled/"+p+"\n")
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ensureInstalled installs m on this computer unless that version is there.
func ensureInstalled(ctx context.Context, home string, m *ExtManifest) error {
	if m.Source == nil && m.Market == nil {
		return nil
	}
	bundled, err := bundledFiles(m)
	if err != nil {
		return fmt.Errorf("its bundled files: %v", err)
	}
	dir, key := extPackageDir(home, m), sourceKey(m, bundled)
	var have extInstalled
	if b, err := os.ReadFile(filepath.Join(extDir(home, m.ID), "install.json")); err == nil && json.Unmarshal(b, &have) == nil &&
		have.Version == m.Version && have.Source == key {
		if _, err := os.Stat(dir); err == nil {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Join(extDir(home, m.ID), "pkg"), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Join(extDir(home, m.ID), "pkg"), ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	base, files := pinned(m)
	files = platformPinnedFiles(m, files, runtime.GOOS, runtime.GOARCH)
	var parts []string // kept until all are installed: another attempt needs them again
	for rel, want := range files {
		part, err := fetchPinned(ctx, home, base+rel, want, filepath.Join(tmp, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("%s: %v", rel, err)
		}
		if part != "" {
			parts = append(parts, part)
		}
	}
	for rel, b := range bundled {
		if _, dup := files[rel]; dup {
			return fmt.Errorf("%s is both pinned and bundled", rel)
		}
		if err := writePkgFile(filepath.Join(tmp, filepath.FromSlash(rel)), bytes.NewReader(b)); err != nil {
			return err
		}
	}
	if cmd, err := m.command(runtime.GOOS, runtime.GOARCH); err == nil {
		if err := os.Chmod(filepath.Join(tmp, filepath.FromSlash(cmd)), 0o755); err != nil {
			return fmt.Errorf("the package has no %s", cmd)
		}
	}
	backup := ""
	if _, err := os.Stat(dir); err == nil {
		backup, err = os.MkdirTemp(filepath.Dir(dir), ".replace-")
		if err == nil {
			err = os.Remove(backup)
		}
		if err == nil {
			err = os.Rename(dir, backup)
		}
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		if backup != "" {
			if restoreErr := os.Rename(backup, dir); restoreErr != nil {
				return errors.Join(err, restoreErr)
			}
		}
		return err
	}
	b, _ := json.Marshal(extInstalled{Version: m.Version, Source: key, At: time.Now().Format(time.RFC3339)})
	if err := os.WriteFile(filepath.Join(extDir(home, m.ID), "install.json"), b, 0o600); err != nil {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			return errors.Join(err, removeErr)
		}
		if backup != "" {
			if restoreErr := os.Rename(backup, dir); restoreErr != nil {
				return errors.Join(err, restoreErr)
			}
		}
		return err
	}
	for _, part := range parts {
		dropXferPull(part)
	}
	if backup != "" {
		if err := os.RemoveAll(backup); err != nil {
			return fmt.Errorf("remove replaced package: %v", err)
		}
	}
	return nil
}

// fetchPinned downloads url into dst when its sha256 is want, and returns the
// staged download, if any. A collie-hub: url is a marketplace package: read
// from the hub's copy when this is the hub, otherwise downloaded from the hub
// with this node's token.
func fetchPinned(ctx context.Context, home, url, want, dst string) (part string, err error) {
	if rest, ok := strings.CutPrefix(url, marketSourceHub); ok {
		local := filepath.Join(marketPackagesDir(home), filepath.FromSlash(rest))
		if f, err := os.Open(local); err == nil {
			defer f.Close()
			return "", writePinned(f, want, dst)
		}
		cfg, ok := loadNodeConfig()
		if !ok {
			return "", fmt.Errorf("not the hub, and not joined to one")
		}
		url = strings.TrimRight(cfg.Hub, "/") + "/api/super/ext-pkg/" + rest
		return fetchURL(ctx, home, xferPullSource{url: url, sha: want, header: http.Header{"Authorization": {"Bearer " + cfg.Token}}}, dst)
	}
	return fetchURL(ctx, home, xferPullSource{url: url, sha: want}, dst)
}

func fetchURL(ctx context.Context, home string, src xferPullSource, dst string) (string, error) {
	part, _, release, err := pullPackage(ctx, home, src, extFileMost)
	if errors.Is(err, errXferPullVerifyRetry) {
		return "", errPinnedDigest
	}
	if err != nil {
		return "", fmt.Errorf("download: %v", err)
	}
	defer release()
	f, err := os.Open(part)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return part, writePkgFile(dst, f)
}

var errPinnedDigest = errors.New("does not match its pinned sha256")

func writePinned(r io.Reader, want, dst string) error {
	h := sha256.New()
	if err := writePkgFile(dst, io.TeeReader(r, h)); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(want) {
		return errPinnedDigest
	}
	return nil
}

func writePkgFile(dst string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

// findRequires looks for the commands m needs, where an agent's would be
// looked for too (a service's PATH is short): the folders they are in, and
// the ones not found.
func findRequires(m *ExtManifest) (dirs, missing []string) {
	home, _ := os.UserHomeDir()
	for _, c := range m.Requires {
		if p := findBin(c, home); p != "" {
			dirs = append(dirs, filepath.Dir(p))
		} else {
			missing = append(missing, c)
		}
	}
	return dirs, missing
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
