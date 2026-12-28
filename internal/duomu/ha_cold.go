package duomu

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const haColdBundleFormat = "bundle-v1"

// ColdBackupManifest records the verified files committed in a cold backup set.
type ColdBackupManifest struct {
	Format      string   `json:"format"`
	Primary     string   `json:"primary"`
	CreatedAt   string   `json:"created_at"`
	BundleBytes int64    `json:"bundle_bytes"`
	BundleSHA   string   `json:"bundle_sha256"`
	Files       []string `json:"files"`
}

// buildColdBackupBundle constructs a complete, self-contained, restorable tar.gz
// cold backup bundle containing:
//   - herd.db (consistent VACUUM INTO + PRAGMA quick_check)
//   - token (0600, if present)
//   - ha_token (0600, if present)
//   - router/** (handbook, memory/, etc.; regular files only, no symlinks)
//   - ext/*/config-secrets.json (0600, regular files only, no symlinks)
func (m *haManager) buildColdBackupBundle(ctx context.Context) ([]byte, []string, error) {
	dbBytes, err := m.buildConsistentDBSnapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	type entry struct {
		rel  string
		mode int64
		data []byte
	}
	entries := []entry{
		{rel: "herd.db", mode: 0o600, data: dbBytes},
	}

	if m.dataDir != "" {
		realDataDir, err := evalExistingOrCreateDir(m.dataDir)
		if err == nil {
			addSingle := func(name string, mode int64) {
				full := filepath.Join(realDataDir, name)
				fi, err := os.Lstat(full)
				if err != nil || !fi.Mode().IsRegular() {
					return
				}
				if b, err := os.ReadFile(full); err == nil && len(b) > 0 {
					entries = append(entries, entry{rel: name, mode: mode, data: b})
				}
			}
			addSingle("token", 0o600)
			addSingle("ha_token", 0o600)

			// router/ directory (regular files only, skipping symlinks & sockets)
			routerDir := filepath.Join(realDataDir, "router")
			if fi, err := os.Lstat(routerDir); err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
				_ = filepath.WalkDir(routerDir, func(p string, d fs.DirEntry, werr error) error {
					if werr != nil || d == nil {
						return nil
					}
					if d.Type()&os.ModeSymlink != 0 {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if d.IsDir() || !d.Type().IsRegular() {
						return nil
					}
					rel, err := filepath.Rel(realDataDir, p)
					if err != nil {
						return nil
					}
					norm := filepath.ToSlash(filepath.Clean(rel))
					if strings.HasPrefix(norm, "../") || norm == ".." {
						return nil
					}
					if b, err := os.ReadFile(p); err == nil {
						entries = append(entries, entry{rel: norm, mode: 0o600, data: b})
					}
					return nil
				})
			}

			// ext/*/config-secrets.json
			extDir := filepath.Join(realDataDir, "ext")
			if fi, err := os.Lstat(extDir); err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
				if dirs, err := os.ReadDir(extDir); err == nil {
					for _, d := range dirs {
						if !d.IsDir() || d.Type()&os.ModeSymlink != 0 {
							continue
						}
						secPath := filepath.Join(extDir, d.Name(), "config-secrets.json")
						sfi, err := os.Lstat(secPath)
						if err != nil || !sfi.Mode().IsRegular() {
							continue
						}
						if b, err := os.ReadFile(secPath); err == nil {
							rel := path.Join("ext", d.Name(), "config-secrets.json")
							entries = append(entries, entry{rel: rel, mode: 0o600, data: b})
						}
					}
				}
			}
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(entries))
	now := m.now()
	for _, e := range entries {
		hdr := &tar.Header{
			Name:    e.rel,
			Mode:    e.mode,
			Size:    int64(len(e.data)),
			ModTime: now,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return nil, nil, err
		}
		if _, err := tw.Write(e.data); err != nil {
			_ = tw.Close()
			_ = gz.Close()
			return nil, nil, err
		}
		names = append(names, e.rel)
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return nil, nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), names, nil
}

func validateColdRelPath(raw string) (string, error) {
	cleaned := path.Clean(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("invalid cold backup path %q", raw)
	}
	switch {
	case cleaned == "herd.db", cleaned == "token", cleaned == "ha_token":
		return cleaned, nil
	case strings.HasPrefix(cleaned, "router/"):
		return cleaned, nil
	case strings.HasPrefix(cleaned, "ext/") && strings.HasSuffix(cleaned, "/config-secrets.json"):
		parts := strings.Split(cleaned, "/")
		if len(parts) == 3 && parts[1] != "" && parts[1] != "." && parts[1] != ".." {
			return cleaned, nil
		}
	}
	return "", fmt.Errorf("disallowed cold backup entry %q", raw)
}

// commitColdBackupOnNode validates, stages into an exclusive temp directory,
// checks herd.db integrity, and atomically commits all files + manifest.json
// inside <realHome>/.duomu-cold-backup/ with strict symlink rejection.
func (s *Server) commitColdBackupOnNode(ctx context.Context, home, format, wantSHA, primaryName string, data []byte) (ColdBackupManifest, string, error) {
	if len(data) == 0 {
		return ColdBackupManifest{}, "", errors.New("empty snapshot body")
	}
	gotSum := sha256.Sum256(data)
	gotHex := hex.EncodeToString(gotSum[:])
	if wantSHA != "" && !strings.EqualFold(gotHex, strings.TrimSpace(wantSHA)) {
		return ColdBackupManifest{}, "", errors.New("snapshot checksum mismatch")
	}

	s.coldCommitMu.Lock()
	defer s.coldCommitMu.Unlock()

	backupRoot, err := ensureNoSymlinkSubdir(home, haColdBackupDirName)
	if err != nil {
		return ColdBackupManifest{}, "", err
	}

	// Backward compatibility: raw SQLite snapshot (legacy format)
	if format != haColdBundleFormat {
		if err := writeAtomicVerifiedFile(backupRoot, "herd.db", data, 0o600, func(tmpPath string) error {
			return verifySQLiteQuickCheck(ctx, tmpPath)
		}); err != nil {
			return ColdBackupManifest{}, "", err
		}
		manifest := ColdBackupManifest{
			Format:      "sqlite-v1",
			Primary:     primaryName,
			CreatedAt:   time.Now().UTC().Format(time.RFC3339),
			BundleBytes: int64(len(data)),
			BundleSHA:   gotHex,
			Files:       []string{"herd.db"},
		}
		mb, _ := json.MarshalIndent(manifest, "", "  ")
		if err := writeAtomicVerifiedFile(backupRoot, "manifest.json", mb, 0o600, nil); err != nil {
			return ColdBackupManifest{}, "", err
		}
		return manifest, filepath.Join(backupRoot, "herd.db"), nil
	}

	// Bundle-v1: extract into an exclusive staging directory inside backupRoot.
	stageDir, err := os.MkdirTemp(backupRoot, ".tmp-cold-stage-*")
	if err != nil {
		return ColdBackupManifest{}, "", err
	}
	defer os.RemoveAll(stageDir)

	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return ColdBackupManifest{}, "", fmt.Errorf("invalid cold bundle gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	var extracted []string
	var hasDB bool
	const maxBundleExtracted = 512 << 20
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ColdBackupManifest{}, "", fmt.Errorf("read cold bundle tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return ColdBackupManifest{}, "", fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
		rel, err := validateColdRelPath(hdr.Name)
		if err != nil {
			return ColdBackupManifest{}, "", err
		}
		totalBytes += hdr.Size
		if totalBytes > maxBundleExtracted {
			return ColdBackupManifest{}, "", errors.New("cold bundle exceeds maximum allowed size")
		}
		content, err := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if err != nil {
			return ColdBackupManifest{}, "", err
		}
		dst := filepath.Join(stageDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return ColdBackupManifest{}, "", err
		}
		if err := os.WriteFile(dst, content, 0o600); err != nil {
			return ColdBackupManifest{}, "", err
		}
		extracted = append(extracted, rel)
		if rel == "herd.db" {
			hasDB = true
		}
	}
	if !hasDB {
		return ColdBackupManifest{}, "", errors.New("cold bundle missing herd.db")
	}

	// Verify SQLite integrity on the staged herd.db before touching live backup files.
	if err := verifySQLiteQuickCheck(ctx, filepath.Join(stageDir, "herd.db")); err != nil {
		return ColdBackupManifest{}, "", err
	}

	sort.Strings(extracted)
	for _, rel := range extracted {
		src := filepath.Join(stageDir, filepath.FromSlash(rel))
		dst := filepath.Join(backupRoot, filepath.FromSlash(rel))
		parentDir := filepath.Dir(dst)
		// Ensure every intermediate directory under backupRoot is a real dir (no symlinks).
		if err := ensureRealDirChain(backupRoot, parentDir); err != nil {
			return ColdBackupManifest{}, "", err
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return ColdBackupManifest{}, "", err
		}
		var verify func(string) error
		if rel == "herd.db" {
			verify = func(p string) error { return verifySQLiteQuickCheck(ctx, p) }
		}
		if err := writeAtomicVerifiedFile(parentDir, filepath.Base(dst), b, 0o600, verify); err != nil {
			return ColdBackupManifest{}, "", err
		}
	}

	manifest := ColdBackupManifest{
		Format:      haColdBundleFormat,
		Primary:     primaryName,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		BundleBytes: int64(len(data)),
		BundleSHA:   gotHex,
		Files:       extracted,
	}
	mb, _ := json.MarshalIndent(manifest, "", "  ")
	if err := writeAtomicVerifiedFile(backupRoot, "manifest.json", mb, 0o600, nil); err != nil {
		return ColdBackupManifest{}, "", err
	}
	return manifest, filepath.Join(backupRoot, "herd.db"), nil
}

func ensureRealDirChain(root, targetDir string) error {
	rel, err := filepath.Rel(root, targetDir)
	if err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	if strings.HasPrefix(rel, "..") {
		return errors.New("target escapes backup root")
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		next, err := ensureNoSymlinkSubdir(cur, seg)
		if err != nil {
			return err
		}
		cur = next
	}
	return nil
}

// RestoreColdBackupDir restores a verified cold backup directory into a fresh
// target DUOMU_HOME without modifying the original backup directory.
func RestoreColdBackupDir(backupDir, targetDataDir string) (ColdBackupManifest, error) {
	realBackup, err := evalExistingOrCreateDir(backupDir)
	if err != nil {
		return ColdBackupManifest{}, err
	}
	realTarget, err := evalExistingOrCreateDir(targetDataDir)
	if err != nil {
		return ColdBackupManifest{}, err
	}
	mb, err := os.ReadFile(filepath.Join(realBackup, "manifest.json"))
	if err != nil {
		return ColdBackupManifest{}, fmt.Errorf("read cold manifest: %w", err)
	}
	var manifest ColdBackupManifest
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return ColdBackupManifest{}, fmt.Errorf("parse cold manifest: %w", err)
	}
	if len(manifest.Files) == 0 {
		return ColdBackupManifest{}, errors.New("cold manifest has no files")
	}
	for _, raw := range manifest.Files {
		rel, err := validateColdRelPath(raw)
		if err != nil {
			return ColdBackupManifest{}, err
		}
		src := filepath.Join(realBackup, filepath.FromSlash(rel))
		dst := filepath.Join(realTarget, filepath.FromSlash(rel))
		if err := ensureRealDirChain(realTarget, filepath.Dir(dst)); err != nil {
			return ColdBackupManifest{}, err
		}
		if err := copyFileNoSymlink(src, dst, 0o600); err != nil {
			return ColdBackupManifest{}, err
		}
	}
	if err := verifySQLiteQuickCheck(context.Background(), filepath.Join(realTarget, "herd.db")); err != nil {
		return ColdBackupManifest{}, err
	}
	return manifest, nil
}
