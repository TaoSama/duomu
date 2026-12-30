package duomu

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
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
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	haColdBundleFormat        = "bundle-v1"
	haColdGenerationsDirName  = "generations"
	haColdCurrentPointerName  = "current.json"
	haColdRetainedGenerations = 2
)

// ColdBackupManifest records the verified files committed in an immutable
// cold backup generation.
type ColdBackupManifest struct {
	Format        string            `json:"format"`
	Generation    string            `json:"generation,omitempty"`
	Primary       string            `json:"primary"`
	CreatedAt     string            `json:"created_at"`
	BundleBytes   int64             `json:"bundle_bytes"`
	BundleSHA     string            `json:"bundle_sha256"`
	Files         []string          `json:"files"`
	FileHashes    map[string]string `json:"file_hashes,omitempty"`
	MirrorWarning string            `json:"mirror_warning,omitempty"`
	fileSizes     map[string]int64
}

// coldCurrentPointer atomically selects the single published generation.
type coldCurrentPointer struct {
	Generation     string `json:"generation"`
	ManifestSHA256 string `json:"manifest_sha256"`
	CreatedAt      string `json:"created_at"`
}

// coldSecretFiles are what the hub keeps secret in ext/<id>/: the config of an
// extension and the API keys of the small models.
var coldSecretFiles = []string{"config-secrets.json", smallModelSecretsFilename}

// buildColdBackupBundle constructs the metadata and DB portion of a tar.gz
// cold backup bundle containing:
//   - herd.db (consistent VACUUM INTO + PRAGMA quick_check)
//   - token (0600, if present)
//   - ha_token (0600, if present)
//   - router/** (handbook, memory/, etc.; regular files only, no symlinks)
//   - the coldSecretFiles of ext/* (0600, regular files only, no symlinks)
func (m *haManager) buildColdBackupBundle(ctx context.Context) ([]byte, []string, error) {
	return m.buildColdBundle(ctx, nil)
}

func (m *haManager) buildColdBundle(ctx context.Context, client *http.Client) ([]byte, []string, error) {
	unlock, err := acquireUploadsGCFileLock(m.dataDir)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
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

	root, inv, err := m.indexHAUploads(ctx)
	if err != nil {
		return nil, nil, err
	}
	if client != nil {
		if err := pushColdUploads(ctx, client, root, inv); err != nil {
			return nil, nil, err
		}
		index, err := json.Marshal(inv)
		if err != nil {
			return nil, nil, err
		}
		entries = append(entries, entry{rel: coldUploadIndex, mode: 0600, data: index})
	} else {
		for rel := range inv {
			b, err := readHAUpload(root, rel)
			if err != nil {
				return nil, nil, err
			}
			entries = append(entries, entry{rel: "uploads/" + rel, mode: 0600, data: b})
		}
	}
	if m.dataDir != "" {
		realDataDir, err := evalExistingOrCreateDir(m.dataDir)
		if err == nil {
			// A backup without a key that there is would pass for a whole one.
			var secretsErr error
			addSingle := func(name string, mode int64) {
				full := filepath.Join(realDataDir, name)
				fi, err := os.Lstat(full)
				if os.IsNotExist(err) || err == nil && !fi.Mode().IsRegular() {
					return
				}
				var b []byte
				if err == nil {
					b, err = os.ReadFile(full)
				}
				if err != nil {
					secretsErr = errors.Join(secretsErr, err)
				} else if len(b) > 0 {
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

			extDir := filepath.Join(realDataDir, "ext")
			if fi, err := os.Lstat(extDir); err == nil && fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
				if dirs, err := os.ReadDir(extDir); err != nil {
					secretsErr = errors.Join(secretsErr, err)
				} else {
					for _, d := range dirs {
						if !d.IsDir() || d.Type()&os.ModeSymlink != 0 {
							continue
						}
						for _, name := range coldSecretFiles {
							addSingle(path.Join("ext", d.Name(), name), 0o600)
						}
					}
				}
			}
			if secretsErr != nil {
				return nil, nil, fmt.Errorf("read keys for the cold backup: %w", secretsErr)
			}
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(entries)+len(inv))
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
		if e.rel != coldUploadIndex {
			names = append(names, e.rel)
		}
	}
	if client != nil {
		for rel := range inv {
			names = append(names, "uploads/"+rel)
		}
	}
	sort.Strings(names)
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
	if !fs.ValidPath(raw) || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("invalid cold backup path %q", raw)
	}
	switch {
	case strings.HasPrefix(raw, "uploads/") && validUploadRel(strings.TrimPrefix(raw, "uploads/")):
		return raw, nil
	case raw == "herd.db", raw == "token", raw == "ha_token":
		return raw, nil
	case strings.HasPrefix(raw, "router/"):
		return raw, nil
	case strings.HasPrefix(raw, "ext/") && slices.Contains(coldSecretFiles, path.Base(raw)):
		parts := strings.Split(raw, "/")
		if len(parts) == 3 && parts[1] != "" && parts[1] != "." && parts[1] != ".." {
			return raw, nil
		}
	}
	return "", fmt.Errorf("disallowed cold backup entry %q", raw)
}

func newColdGenerationID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("gen-%s-%s", time.Now().UTC().Format("20060102T150405.000000000Z"), hex.EncodeToString(b[:]))
}

func writeSyncedFile(fullPath string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) {
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
}

// commitColdBackupOnNode validates, stages an entire new generation into an
// isolated directory under <realHome>/.duomu-cold-backup/generations/, verifies
// herd.db integrity and per-file hashes, publishes the generation directory, and
// switches current.json atomically. A failed commit NEVER modifies or mixes
// files from any previously committed generation.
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
	gensDir, err := ensureNoSymlinkSubdir(backupRoot, haColdGenerationsDirName)
	if err != nil {
		return ColdBackupManifest{}, "", err
	}

	stageDir, err := os.MkdirTemp(gensDir, ".tmp-gen-*")
	if err != nil {
		return ColdBackupManifest{}, "", err
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	genID := newColdGenerationID()
	fileHashes := map[string]string{}
	fileSizes := map[string]int64{}
	var extracted []string
	var uploads uploadInventory

	if format != haColdBundleFormat {
		// Backward compatibility: raw SQLite snapshot committed into its own isolated generation.
		dbStage := filepath.Join(stageDir, "herd.db")
		if err := writeSyncedFile(dbStage, data, 0o600); err != nil {
			return ColdBackupManifest{}, "", err
		}
		if err := verifySQLiteQuickCheck(ctx, dbStage); err != nil {
			return ColdBackupManifest{}, "", err
		}
		extracted = []string{"herd.db"}
		fileHashes["herd.db"] = gotHex
		fileSizes["herd.db"] = int64(len(data))
		format = "sqlite-v1"
	} else {
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return ColdBackupManifest{}, "", fmt.Errorf("invalid cold bundle gzip: %w", err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)

		const maxBundleExtracted = 512 << 20
		var totalBytes int64
		var hasDB bool
		seen := map[string]bool{}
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
			if hdr.Name == coldUploadIndex {
				if uploads != nil {
					return ColdBackupManifest{}, "", errors.New("duplicate cold upload index")
				}
				content, err := readBoundedHA(tr, haInventoryLimit)
				if err != nil {
					return ColdBackupManifest{}, "", err
				}
				uploads, err = stageColdUploads(ctx, home, stageDir, content, fileHashes)
				if err != nil {
					return ColdBackupManifest{}, "", err
				}
				for rel := range uploads {
					name := "uploads/" + rel
					extracted = append(extracted, name)
					if fi, err := os.Stat(filepath.Join(stageDir, filepath.FromSlash(name))); err == nil {
						fileSizes[name] = fi.Size()
					}
				}
				continue
			}
			rel, err := validateColdRelPath(hdr.Name)
			if err != nil {
				return ColdBackupManifest{}, "", err
			}
			if seen[rel] {
				return ColdBackupManifest{}, "", fmt.Errorf("duplicate cold bundle entry %q", rel)
			}
			seen[rel] = true
			totalBytes += hdr.Size
			if totalBytes > maxBundleExtracted {
				return ColdBackupManifest{}, "", errors.New("cold bundle exceeds maximum allowed size")
			}
			content, err := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
			if err != nil {
				return ColdBackupManifest{}, "", err
			}
			dst := filepath.Join(stageDir, filepath.FromSlash(rel))
			if err := ensureRealDirChain(stageDir, filepath.Dir(dst)); err != nil {
				return ColdBackupManifest{}, "", err
			}
			if err := writeSyncedFile(dst, content, 0o600); err != nil {
				return ColdBackupManifest{}, "", err
			}
			fsum := sha256.Sum256(content)
			fileHashes[rel] = hex.EncodeToString(fsum[:])
			fileSizes[rel] = int64(len(content))
			extracted = append(extracted, rel)
			if rel == "herd.db" {
				hasDB = true
			}
		}
		if !hasDB {
			return ColdBackupManifest{}, "", errors.New("cold bundle missing herd.db")
		}
		if err := verifySQLiteQuickCheck(ctx, filepath.Join(stageDir, "herd.db")); err != nil {
			return ColdBackupManifest{}, "", err
		}
	}

	sort.Strings(extracted)
	createdAt := time.Now().UTC().Format(time.RFC3339)
	manifest := ColdBackupManifest{
		Format:      format,
		Generation:  genID,
		Primary:     primaryName,
		CreatedAt:   createdAt,
		BundleBytes: int64(len(data)),
		BundleSHA:   gotHex,
		Files:       extracted,
		FileHashes:  fileHashes,
		fileSizes:   fileSizes,
	}
	mb, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ColdBackupManifest{}, "", err
	}
	if err := writeSyncedFile(filepath.Join(stageDir, "manifest.json"), mb, 0o600); err != nil {
		return ColdBackupManifest{}, "", err
	}
	syncDir(stageDir)

	// Publish immutable generation directory without touching any prior generation.
	genDir := filepath.Join(gensDir, genID)
	if err := os.Rename(stageDir, genDir); err != nil {
		return ColdBackupManifest{}, "", err
	}
	cleanupStage = false
	syncDir(gensDir)

	// Atomically switch the single active pointer (current.json).
	// This pointer write is the SOLE commit point for the generation.
	mSum := sha256.Sum256(mb)
	ptr := coldCurrentPointer{
		Generation:     genID,
		ManifestSHA256: hex.EncodeToString(mSum[:]),
		CreatedAt:      createdAt,
	}
	ptrBytes, err := json.MarshalIndent(ptr, "", "  ")
	if err != nil {
		_ = os.RemoveAll(genDir)
		return ColdBackupManifest{}, "", err
	}
	if err := writeAtomicVerifiedFile(backupRoot, haColdCurrentPointerName, ptrBytes, 0o600, nil); err != nil {
		_ = os.RemoveAll(genDir)
		return ColdBackupManifest{}, "", err
	}
	syncDir(backupRoot)

	// Best-effort derived mirror of top-level manifest.json for operator inspection.
	// Because current.json is already committed, a mirror write error is recorded as
	// MirrorWarning rather than failing an already-committed generation.
	if err := writeAtomicVerifiedFile(backupRoot, "manifest.json", mb, 0o600, nil); err != nil {
		manifest.MirrorWarning = err.Error()
	} else {
		syncDir(backupRoot)
	}

	pruneOldColdGenerations(gensDir, genID, haColdRetainedGenerations)
	if uploads != nil {
		if err := pruneColdUploads(home, uploads); err != nil {
			manifest.MirrorWarning += fmt.Sprintf(" cache cleanup: %v", err)
		}
	}
	return manifest, filepath.Join(genDir, "herd.db"), nil
}

func pruneOldColdGenerations(gensDir, currentGen string, keep int) {
	if keep < 1 {
		keep = 1
	}
	entries, err := os.ReadDir(gensDir)
	if err != nil {
		return
	}
	var gens []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !strings.HasPrefix(name, "gen-") {
			continue
		}
		gens = append(gens, name)
	}
	sort.Strings(gens)
	if len(gens) <= keep {
		return
	}
	for _, old := range gens[:len(gens)-keep] {
		if old == currentGen {
			continue
		}
		_ = os.RemoveAll(filepath.Join(gensDir, old))
	}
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

func validateColdGenID(gen string) error {
	if !strings.HasPrefix(gen, "gen-") || strings.ContainsAny(gen, `/\`) || strings.Contains(gen, "..") {
		return fmt.Errorf("invalid cold backup generation %q", gen)
	}
	return nil
}

// RestoreColdBackupDir restores the single atomically-pointed cold backup
// generation into a fresh target DUOMU_HOME, verifying manifest hash, every
// file's SHA-256 checksum, and SQLite quick_check without modifying the backup.
func RestoreColdBackupDir(backupDir, targetDataDir string) (ColdBackupManifest, error) {
	realBackup, err := evalExistingOrCreateDir(backupDir)
	if err != nil {
		return ColdBackupManifest{}, err
	}
	realTarget, err := evalExistingOrCreateDir(targetDataDir)
	if err != nil {
		return ColdBackupManifest{}, err
	}

	sourceDir := realBackup
	var wantManifestSHA string
	if ptrBytes, err := os.ReadFile(filepath.Join(realBackup, haColdCurrentPointerName)); err == nil && len(ptrBytes) > 0 {
		var ptr coldCurrentPointer
		if err := json.Unmarshal(ptrBytes, &ptr); err != nil {
			return ColdBackupManifest{}, fmt.Errorf("parse cold pointer: %w", err)
		}
		if err := validateColdGenID(ptr.Generation); err != nil {
			return ColdBackupManifest{}, err
		}
		gensDir, err := ensureNoSymlinkSubdir(realBackup, haColdGenerationsDirName)
		if err != nil {
			return ColdBackupManifest{}, err
		}
		genDir, err := ensureNoSymlinkSubdir(gensDir, ptr.Generation)
		if err != nil {
			return ColdBackupManifest{}, err
		}
		sourceDir = genDir
		wantManifestSHA = strings.TrimSpace(ptr.ManifestSHA256)
	}

	mb, err := os.ReadFile(filepath.Join(sourceDir, "manifest.json"))
	if err != nil {
		return ColdBackupManifest{}, fmt.Errorf("read cold manifest: %w", err)
	}
	if wantManifestSHA != "" {
		gotMSum := sha256.Sum256(mb)
		if !strings.EqualFold(hex.EncodeToString(gotMSum[:]), wantManifestSHA) {
			return ColdBackupManifest{}, errors.New("cold generation manifest checksum mismatch")
		}
	}
	var manifest ColdBackupManifest
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return ColdBackupManifest{}, fmt.Errorf("parse cold manifest: %w", err)
	}
	if len(manifest.Files) == 0 {
		return ColdBackupManifest{}, errors.New("cold manifest has no files")
	}

	// Stage restoration atomically before finalizing files in targetDataDir.
	for _, raw := range manifest.Files {
		rel, err := validateColdRelPath(raw)
		if err != nil {
			return ColdBackupManifest{}, err
		}
		src := filepath.Join(sourceDir, filepath.FromSlash(rel))
		if fi, err := os.Lstat(src); err != nil || !fi.Mode().IsRegular() {
			return ColdBackupManifest{}, fmt.Errorf("cold backup source %q invalid or missing", rel)
		}
		if strings.HasPrefix(rel, "uploads/") {
			real, err := filepath.EvalSymlinks(src)
			if err != nil || real != src || manifest.FileHashes[rel] == "" {
				return ColdBackupManifest{}, fmt.Errorf("invalid cold upload source %q", rel)
			}
		}
		content, err := os.ReadFile(src)
		if err != nil {
			return ColdBackupManifest{}, err
		}
		if wantHash, ok := manifest.FileHashes[rel]; ok && wantHash != "" {
			gotHash := sha256.Sum256(content)
			if !strings.EqualFold(hex.EncodeToString(gotHash[:]), wantHash) {
				return ColdBackupManifest{}, fmt.Errorf("cold backup file %q checksum mismatch", rel)
			}
		}
		dst := filepath.Join(realTarget, filepath.FromSlash(rel))
		if err := ensureRealDirChain(realTarget, filepath.Dir(dst)); err != nil {
			return ColdBackupManifest{}, err
		}
		if err := writeAtomicVerifiedFile(filepath.Dir(dst), filepath.Base(dst), content, 0o600, nil); err != nil {
			return ColdBackupManifest{}, err
		}
	}
	if err := verifySQLiteQuickCheck(context.Background(), filepath.Join(realTarget, "herd.db")); err != nil {
		return ColdBackupManifest{}, err
	}
	return manifest, nil
}
