package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// memMetaEntry caches the lightweight title/preview of a memory file keyed by
// absolute path, invalidated when size or mtime change.
type memMetaEntry struct {
	size        int64
	modUnixNano int64
	title       string
	preview     string
}

var (
	memMdLinkRe    = regexp.MustCompile(`\[([^\]\n]+)\]\((?:[^()\n]|\([^()\n]*\))+\)`)
	memOrderedRe   = regexp.MustCompile(`^\d+[.)]\s+`)
	memTaskCheckRe = regexp.MustCompile(`^\[[ xX]\]\s*`)
	memRuleOnlyRe  = regexp.MustCompile(`^[-*_]{3,}$`)
)

func cleanMemInlineText(s string) string {
	s = memMdLinkRe.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "~~", "")
	return strings.Join(strings.Fields(s), " ")
}

// memPreviewFromText extracts the first substantive line for collapsed cards.
func memPreviewFromText(text string) string {
	text = strings.TrimPrefix(text, "\uFEFF")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	inFence := false
	stubFallback := ""
	for _, raw := range strings.Split(text, "\n") {
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || t == "" || strings.HasPrefix(t, "#") || memRuleOnlyRe.MatchString(t) {
			continue
		}
		t = strings.TrimLeft(t, ">*-+ \t")
		t = memOrderedRe.ReplaceAllString(t, "")
		t = memTaskCheckRe.ReplaceAllString(t, "")
		t = cleanMemInlineText(t)
		if t == "" {
			continue
		}
		if (strings.HasSuffix(t, ":") || strings.HasSuffix(t, "：")) && utf8.RuneCountInString(t) <= 24 {
			if stubFallback == "" {
				stubFallback = t
			}
			continue
		}
		return clip(t, 180)
	}
	if stubFallback != "" {
		return clip(stubFallback, 180)
	}
	return ""
}

func (sp *Super) memMetaFor(path string, fi os.FileInfo) (title, preview string) {
	if fi == nil {
		return "", ""
	}
	modNano := fi.ModTime().UnixNano()
	sp.memMetaMu.Lock()
	if e, ok := sp.memMeta[path]; ok && e.size == fi.Size() && e.modUnixNano == modNano {
		sp.memMetaMu.Unlock()
		return e.title, e.preview
	}
	sp.memMetaMu.Unlock()

	if f, err := os.Open(path); err == nil {
		b, _ := io.ReadAll(io.LimitReader(f, 4096))
		f.Close()
		s := string(b)
		title = memTitleFromText(s)
		preview = memPreviewFromText(s)
	}
	sp.memMetaMu.Lock()
	if sp.memMeta == nil {
		sp.memMeta = map[string]memMetaEntry{}
	}
	sp.memMeta[path] = memMetaEntry{size: fi.Size(), modUnixNano: modNano, title: title, preview: preview}
	sp.memMetaMu.Unlock()
	return title, preview
}

// invalidateMemMeta drops the title/preview cache after writes or deletes.
func (sp *Super) invalidateMemMeta() {
	sp.memMetaMu.Lock()
	sp.memMeta = nil
	sp.memMetaMu.Unlock()
}

// isUpFrontMemPath reports files the memory page needs with full bodies:
// instructions, the notes index, recent messages, and active tasks.
func isUpFrontMemPath(rel string) bool {
	if rel == "instructions.md" || rel == "notes/index.md" || rel == "messages.md" {
		return true
	}
	if strings.HasPrefix(rel, "tasks/") && !strings.HasPrefix(rel, "tasks/done/") {
		return !strings.Contains(strings.TrimPrefix(rel, "tasks/"), "/")
	}
	return false
}

// memSummaryFiles lists memory files without heavy bodies: up-front files keep
// their text, the rest carry title/preview metadata only. tasks/done is
// skipped by default and counted instead; metaOnly strips every body. The
// done digest covers name+size+mtime so a same-count swap (one task archived
// while another is removed) is visible to summary pollers.
func (sp *Super) memSummaryFiles(metaOnly, includeDone bool) (files []*memFile, doneCount int, doneSig string, readErrors []memReadError, err error) {
	root := sp.memDir()
	doneCount, doneSig, err = doneMemDirDigest(root)
	if err != nil {
		return nil, 0, "", nil, err
	}
	if includeDone {
		doneCount = 0
	}
	files = []*memFile{}
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			failure, fatal := memWalkFailure(root, p, err)
			if fatal != nil {
				return fatal
			}
			readErrors = append(readErrors, failure)
			return filepath.SkipDir
		}
		if d.IsDir() {
			if !includeDone {
				if rel, relErr := filepath.Rel(root, p); relErr == nil && filepath.ToSlash(rel) == "tasks/done" {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(p, ".md") {
			return nil
		}
		relRaw, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(relRaw)
		if strings.HasPrefix(rel, "tasks/done/") {
			doneCount++
		}
		if !metaOnly && isUpFrontMemPath(rel) {
			if f := readMemFile(p); f != nil {
				f.Name = rel
				if !isGeneratedTaskIndex(f.Name, f.Text) {
					files = append(files, f)
				}
			}
			return nil
		}
		if strings.EqualFold(rel, taskIndexPath) && sp.hasGeneratedTaskIndex(rel) {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		title, preview := sp.memMetaFor(p, fi)
		files = append(files, &memFile{
			Name:        rel,
			Title:       title,
			Preview:     preview,
			SummaryOnly: true,
			Size:        fi.Size(),
			Mod:         fi.ModTime(),
		})
		return nil
	})
	if walkErr != nil && !missingMemRoot(root, walkErr) {
		return nil, 0, "", nil, walkErr
	}
	// Legacy single-file memory stays part of the working set: keep its body
	// unless the caller asked for pure metadata.
	for _, name := range []string{"memory.md", "memory-archive.md"} {
		p := filepath.Join(sp.routerDir(), name)
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		if metaOnly {
			title, preview := sp.memMetaFor(p, fi)
			files = append(files, &memFile{
				Name: name, Title: title, Preview: preview, SummaryOnly: true,
				Size: fi.Size(), Mod: fi.ModTime(), Legacy: true,
			})
			continue
		}
		if f := readMemFile(p); f != nil {
			f.Name, f.Legacy = name, true
			files = append(files, f)
		}
	}
	return files, doneCount, doneSig, readErrors, err
}

// doneMemDirDigest reports the completed-task count together with a stable
// digest over every task file's name, size and mtime. The count alone cannot
// reveal a same-count swap; the digest lets a summary poller re-fetch the
// done group when its contents changed even though the number of files did
// not. A missing directory reports zero and an empty digest.
func doneMemDirDigest(root string) (count int, sig string, err error) {
	entries, err := os.ReadDir(filepath.Join(root, "tasks", "done"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, "", nil
		}
		return 0, "", err
	}
	h := sha256.New()
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".md") {
			continue
		}
		count++
		fi, err := de.Info()
		if err != nil {
			return 0, "", err
		}
		fmt.Fprintf(h, "%s|%d|%d\n", de.Name(), fi.Size(), fi.ModTime().UnixNano())
	}
	if count == 0 {
		return 0, "", nil
	}
	return count, hex.EncodeToString(h.Sum(nil)[:16]), nil
}

func (sp *Super) listDreamPaths() []string {
	m, _ := filepath.Glob(filepath.Join(sp.routerDir(), "dreams", "*.md"))
	if len(m) == 0 {
		return nil
	}
	// Newest first: compare without the ".md" suffix so timestamped journals
	// and suffixed names order naturally.
	sort.Slice(m, func(i, j int) bool { return strings.TrimSuffix(m[i], ".md") > strings.TrimSuffix(m[j], ".md") })
	if len(m) > 30 {
		m = m[:30]
	}
	return m
}

// etagOf returns a strong ETag for raw bytes.
func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// weakETagValue strips a weak-validator prefix (W/) and surrounding whitespace
// so tags can be compared per RFC 9110's If-None-Match weak comparison rules.
func weakETagValue(tag string) string {
	t := strings.TrimSpace(tag)
	t = strings.TrimPrefix(t, "W/")
	return strings.TrimSpace(t)
}

func etagMatches(r *http.Request, etag string) bool {
	if r == nil || etag == "" {
		return false
	}
	inm := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if inm == "" {
		return false
	}
	want := weakETagValue(etag)
	// Support both a single tag and comma-separated lists. The gzip layer
	// downgrades strong tags to W/"…", so comparisons must ignore the weak
	// prefix on both the stored and the client-provided validator.
	for _, part := range strings.Split(inm, ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "*" || weakETagValue(candidate) == want {
			return true
		}
	}
	return false
}

// resolveMemoryReadPath validates a relative memory, dream or legacy path and
// returns its absolute location plus a normalized name.
func (sp *Super) resolveMemoryReadPath(rawPath string) (absPath, normName string, ok bool) {
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(rawPath))))
	if cleaned == "" || cleaned == "." || strings.HasPrefix(cleaned, "/") ||
		strings.HasPrefix(cleaned, "../") || cleaned == ".." || !strings.HasSuffix(cleaned, ".md") {
		return "", "", false
	}
	routerRoot := sp.routerDir()
	if strings.HasPrefix(cleaned, "dreams/") {
		base := strings.TrimPrefix(cleaned, "dreams/")
		if base == "" || strings.Contains(base, "/") {
			return "", "", false
		}
		dreamsRoot := filepath.Join(routerRoot, "dreams")
		cand := filepath.Join(dreamsRoot, base)
		if !pathWithinDir(cand, dreamsRoot) {
			return "", "", false
		}
		return cand, cleaned, true
	}
	if cleaned == "memory.md" || cleaned == "memory-archive.md" {
		cand := filepath.Join(routerRoot, cleaned)
		return cand, cleaned, true
	}
	memRoot := sp.memDir()
	cand := filepath.Join(memRoot, filepath.FromSlash(cleaned))
	if !pathWithinDir(cand, memRoot) {
		return "", "", false
	}
	return cand, cleaned, true
}
