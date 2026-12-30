package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A versioned HA snapshot already supplies the framing, compression and
// authentication. Keep Router bytes raw here, in sorted path order. The first
// line is the SHA-256 of the second line (a canonical JSON manifest).
const haRouterTreeVersion = 1

type haRouterEntry struct {
	SHA  string    `json:"sha256"`
	Size int       `json:"size"`
	Mod  time.Time `json:"mod"`
}

type haRouterManifest struct {
	Version int                          `json:"version"`
	Files   map[string]haRouterEntry     `json:"files"`
	Deleted map[string]string            `json:"deleted,omitempty"`
	Dirs    map[string]routerDirectoryID `json:"dirs,omitempty"`
}

func validHARouterPath(name string) bool {
	_, err := validateColdRelPath("router/" + name)
	return err == nil && !strings.ContainsRune(name, 0)
}

func encodeHARouterManifestBytes(m haRouterManifest, bodySize int) ([]byte, int, error) {
	header, err := json.Marshal(m)
	if err != nil {
		return nil, 0, err
	}
	size := bodySize + len(header) + sha256.Size*2 + 2
	if size > haMaxSnapshotBytes {
		return nil, 0, errors.New("Router tree exceeds HA snapshot limit")
	}
	data := make([]byte, 0, len(header)+sha256.Size*2+2)
	data = append(data, uploadDigest(header)...)
	data = append(data, '\n')
	data = append(data, header...)
	data = append(data, '\n')
	return data, size, nil
}

func encodeHARouterManifest(files map[string]routerFile, deleted map[string]string) ([]byte, int, error) {
	m := haRouterManifest{Version: haRouterTreeVersion, Files: make(map[string]haRouterEntry, len(files)), Deleted: deleted}
	bodySize := 0
	for name, f := range files {
		if !validHARouterPath(name) || f.Big || f.SHA != "" {
			return nil, 0, fmt.Errorf("invalid or incomplete Router file %q", name)
		}
		m.Files[name] = haRouterEntry{SHA: uploadDigest(f.Data), Size: len(f.Data), Mod: f.Mod.UTC()}
		bodySize += len(f.Data)
	}
	return encodeHARouterManifestBytes(m, bodySize)
}

func encodeHARouterTree(files map[string]routerFile, deleted map[string]string) ([]byte, error) {
	data, size, err := encodeHARouterManifest(files, deleted)
	if err != nil {
		return nil, err
	}
	data = slices.Grow(data, size-len(data))
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data = append(data, files[name].Data...)
	}
	return data, nil
}

func readHARouterManifest(data []byte) (haRouterManifest, []byte, error) {
	var m haRouterManifest
	digest, rest, ok := bytes.Cut(data, []byte{'\n'})
	if !ok || len(digest) != sha256.Size*2 || len(data) > haMaxSnapshotBytes {
		return m, nil, errors.New("invalid Router snapshot framing")
	}
	header, body, ok := bytes.Cut(rest, []byte{'\n'})
	if !ok || string(digest) != uploadDigest(header) {
		return m, nil, errors.New("Router manifest checksum mismatch")
	}
	if err := json.Unmarshal(header, &m); err != nil {
		return m, nil, fmt.Errorf("Router manifest: %w", err)
	}
	if m.Version != haRouterTreeVersion || m.Files == nil {
		return m, nil, errors.New("unsupported or incomplete Router manifest")
	}
	// The reverse handover carries this header alone as the merge base.
	// Validate its paths and hashes even when no body is expected.
	for name, f := range m.Files {
		if !validHARouterPath(name) || !validHARouterDigest(f.SHA) || f.Size < 0 || f.Size > haMaxSnapshotBytes {
			return m, nil, fmt.Errorf("invalid Router manifest entry %q", name)
		}
	}
	for name, hash := range m.Deleted {
		_, exists := m.Files[name]
		if exists || !validHARouterPath(name) || !validHARouterDigest(hash) {
			return m, nil, fmt.Errorf("invalid Router deletion record %q", name)
		}
	}
	for name, id := range m.Dirs {
		if (name != "." && !validHARouterPath(name)) || id.Ino == 0 {
			return m, nil, fmt.Errorf("invalid Router directory record %q", name)
		}
	}
	return m, body, nil
}

func validHARouterDigest(hash string) bool {
	if len(hash) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// File slices alias data. The whole image must validate before any path is
// published, including paths that would be skipped during a three-way merge.
func decodeHARouterTree(data []byte) (map[string]routerFile, map[string]string, error) {
	m, body, err := readHARouterManifest(data)
	if err != nil {
		return nil, nil, err
	}
	files := make(map[string]routerFile, len(m.Files))
	for _, name := range slices.Sorted(maps.Keys(m.Files)) {
		f := m.Files[name]
		if f.Size > len(body) || uploadDigest(body[:f.Size]) != f.SHA {
			return nil, nil, fmt.Errorf("invalid Router snapshot entry %q", name)
		}
		files[name] = routerFile{Data: body[:f.Size:f.Size], Mod: f.Mod}
		body = body[f.Size:]
	}
	if len(body) != 0 {
		return nil, nil, errors.New("unexpected trailing Router snapshot bytes")
	}
	return files, m.Deleted, nil
}

func validateHARouterTree(data []byte) error {
	_, _, err := decodeHARouterTree(data)
	return err
}

func haRouterTreeIndex(data []byte) (map[string]string, map[string]string, error) {
	m, _, err := readHARouterManifest(data)
	if err != nil {
		return nil, nil, err
	}
	hashes := make(map[string]string, len(m.Files))
	for name, f := range m.Files {
		hashes[name] = f.SHA
	}
	return hashes, m.Deleted, nil
}

func captureHARouterTree(ctx context.Context, dataDir string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(dataDir, haRouterIntentName)); !errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Join(errors.New("Router handover not finished"), err)
	}
	dir := filepath.Join(dataDir, "router")
	var files map[string]routerFile
	var deleted map[string]string
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		files, err = scanHARouterTree(ctx, dir)
		if err != nil {
			return nil, err
		}
		deleted, err = routerDeletionSnapshot(dir, files)
		if err != nil {
			return nil, err
		}
	}
	// A Hub may have never run Router. A missing root is only safe if
	// neither prior publications nor a handover relied on it.
	if err := checkHARouterHistory(dataDir, files, deleted); err != nil {
		return nil, err
	}
	return encodeHARouterTree(files, deleted)
}

// A missing file or a directory replaced mid-walk invalidates the complete
// generation. Never turn partial traversal into an empty file or a deletion.
func scanHARouterTree(ctx context.Context, dir string) (map[string]routerFile, error) {
	return walkHARouterTree(ctx, dir, nil)
}

func walkHARouterTree(ctx context.Context, dir string, poll *haRouterPoll) (files map[string]routerFile, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("not a Router directory: %s", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	files = map[string]routerFile{}
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type().IsRegular() && (strings.HasPrefix(d.Name(), ".duomu-archive-") || strings.HasPrefix(d.Name(), ".collie-archive-")) {
			return nil
		}
		if !validHARouterPath(name) || !d.Type().IsRegular() {
			return fmt.Errorf("unsupported Router path %q", name)
		}
		before, err := d.Info()
		if err != nil {
			return err
		}
		total += before.Size()
		if total > haMaxSnapshotBytes {
			return errors.New("Router files exceed HA snapshot limit")
		}
		if poll != nil {
			f, err := poll.checkFile(root, name, before)
			if err != nil {
				return err
			}
			files[name] = f
			return nil
		}
		b, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		after, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) || int64(len(b)) != before.Size() || before.Size() != after.Size() {
			return fmt.Errorf("Router file changed during scan: %q", name)
		}
		files[name] = routerFile{Data: b, Mod: before.ModTime()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	end, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, end) {
		return nil, errors.New("Router directory replaced during scan")
	}
	return files, nil
}

// The caller owns a fresh staging directory. Never publish into an existing
// tree here, even when one file matches.
func materializeHARouterTree(ctx context.Context, dir string, data []byte) error {
	files, _, err := decodeHARouterTree(data)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New("Router staging root is not a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return errors.New("Router staging directory must be empty")
	}
	return applyHARouterInstall(ctx, dir, nil, files)
}

func verifyHARouterFiles(ctx context.Context, dir string, want map[string]routerFile) error {
	got, err := scanHARouterTree(ctx, dir)
	if err != nil {
		return err
	}
	if len(got) != len(want) {
		return fmt.Errorf("Router tree has %d files, expected %d", len(got), len(want))
	}
	for name, f := range want {
		cur, ok := got[name]
		if !ok || !bytes.Equal(cur.Data, f.Data) {
			return fmt.Errorf("Router verification failed for %q", name)
		}
	}
	return nil
}
