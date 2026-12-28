package duomu

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	nodeColdUploadsPath = "/api/node/ha/cold-uploads"
	coldUploadIndex     = "uploads.json"
	coldUploadCache     = "upload-cache"
)

func coldCacheDir(home string) (string, error) {
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	root, err := ensureNoSymlinkSubdir(home, haColdBackupDirName)
	if err != nil {
		return "", err
	}
	return ensureNoSymlinkSubdir(root, coldUploadCache)
}

func coldCacheEntry(e os.DirEntry) (bool, error) {
	if len(e.Name()) != 64 {
		return false, nil
	}
	if _, err := hex.DecodeString(e.Name()); err != nil {
		return false, nil
	}
	info, err := e.Info()
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

func (s *Server) nodeColdUploads(w http.ResponseWriter, r *http.Request) {
	s.coldCommitMu.Lock()
	defer s.coldCommitMu.Unlock()
	dir, err := coldCacheDir(s.home)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if r.Method == http.MethodGet {
		entries, err := os.ReadDir(dir)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		inv := uploadInventory{}
		for _, e := range entries {
			ok, err := coldCacheEntry(e)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			if !ok {
				continue
			}
			digest, err := hashHAUpload(dir, e.Name())
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			if digest == e.Name() {
				inv[e.Name()] = e.Name()
			}
		}
		writeJSON(w, 200, inv)
		return
	}
	b, err := readBoundedHA(r.Body, haUploadLimit)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	digest := uploadDigest(b)
	if digest != r.URL.Query().Get("sha") {
		http.Error(w, "invalid upload checksum", 400)
		return
	}
	if err := writeAtomicVerifiedFile(dir, digest, b, 0600, nil); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func pushColdUploads(ctx context.Context, client *http.Client, root string, inv uploadInventory) error {
	const endpoint = "http://node" + nodeColdUploadsPath
	have, err := fetchHAInventory(ctx, client, endpoint, "")
	if err != nil {
		return err
	}
	for rel, digest := range inv {
		if have[digest] == digest {
			continue
		}
		b, err := readHAUpload(root, rel)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint+"?sha="+digest, bytes.NewReader(b))
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		body, readErr := readBoundedHA(resp.Body, 4096)
		if err := errors.Join(readErr, resp.Body.Close()); err != nil {
			return err
		}
		if resp.StatusCode != http.StatusNoContent {
			return fmt.Errorf("cold upload %q HTTP %d: %s", rel, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		have[digest] = digest
	}
	return nil
}

// Only verified content is linked into a private generation. Cache updates
// replace inodes, so a retry can never mutate a published generation.
func stageColdUploads(ctx context.Context, home, stage string, content []byte, hashes map[string]string) (uploadInventory, error) {
	var inv uploadInventory
	if err := json.Unmarshal(content, &inv); err != nil {
		return nil, err
	}
	if inv == nil {
		return nil, errors.New("missing cold upload index")
	}
	cache, err := coldCacheDir(home)
	if err != nil {
		return nil, err
	}
	for rel, digest := range inv {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, err := hex.DecodeString(digest); err != nil || len(digest) != 64 || !validUploadRel(rel) {
			return nil, errors.New("invalid cold upload entry")
		}
		got, err := hashHAUpload(cache, digest)
		if err != nil {
			return nil, err
		}
		if got != digest {
			return nil, fmt.Errorf("cold upload checksum mismatch: %q", rel)
		}
		name := "uploads/" + rel
		dst := filepath.Join(stage, filepath.FromSlash(name))
		if err := ensureRealDirChain(stage, filepath.Dir(dst)); err != nil {
			return nil, err
		}
		if err := linkColdUpload(filepath.Join(cache, digest), dst, os.Link); err != nil {
			return nil, err
		}
		hashes[name] = digest
	}
	return inv, nil
}

func linkColdUpload(src, dst string, link func(string, string) error) error {
	err := link(src, dst)
	if errors.Is(err, syscall.EXDEV) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.ENOSYS) {
		return copyFileNoSymlink(src, dst, 0600)
	}
	return err
}

func pruneColdUploads(home string, inv uploadInventory) error {
	cache, err := coldCacheDir(home)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(cache)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, digest := range inv {
		keep[digest] = true
	}
	for _, e := range entries {
		ok, err := coldCacheEntry(e)
		if err != nil {
			return err
		}
		if !ok || keep[e.Name()] {
			continue
		}
		if err := os.Remove(filepath.Join(cache, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// Keep the acknowledgement and persisted HA status independent of file count
// by folding subdirectory trees (router/, uploads/, ext/, etc.) into compact
// per-directory count and byte summaries.
func coldFileSummary(files []string) []string {
	return coldFileSummaryWithSizes(files, nil)
}

func coldFileSummaryWithSizes(files []string, sizes map[string]int64) []string {
	type dirStat struct {
		files int
		bytes int64
	}
	topFiles := map[string]bool{}
	dirs := map[string]*dirStat{}
	for _, name := range files {
		if name == "" {
			continue
		}
		if dir, rest, hasSlash := strings.Cut(name, "/"); hasSlash && dir != "" {
			st := dirs[dir]
			if st == nil {
				st = &dirStat{}
				dirs[dir] = st
			}
			if rest != "" {
				st.files++
				if sizes != nil {
					st.bytes += sizes[name]
				}
			}
			continue
		}
		topFiles[name] = true
	}

	out := make([]string, 0, len(topFiles)+len(dirs))
	for name := range topFiles {
		out = append(out, name)
	}
	for dir, st := range dirs {
		unit := "files"
		if st.files == 1 {
			unit = "file"
		}
		switch {
		case st.files == 0:
			out = append(out, dir+"/")
		case sizes != nil:
			out = append(out, fmt.Sprintf("%s/ (%d %s, %s)", dir, st.files, unit, formatHABytes(st.bytes)))
		default:
			out = append(out, fmt.Sprintf("%s/ (%d %s)", dir, st.files, unit))
		}
	}
	sort.Strings(out)
	return out
}

func formatHABytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
