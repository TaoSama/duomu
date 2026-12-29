package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	routerSyncHeader    = "X-Duomu-Router-Sync"
	routerV2Path        = "/api/router/v2/"
	routerBlobLimit     = 8 << 30
	routerMetadataLimit = 16 << 20
	routerEntryLimit    = 50000
	routerTotalLimit    = 64 << 30
)

func (f routerFile) generatedIndex() bool { return f.Generated || generatedTaskIndex(f.Data) }

func (f routerFile) managedRule() bool {
	return f.Managed || bytes.HasPrefix(f.Data, []byte(geminiRuleHeader))
}

func (f routerFile) legacyHelp(topic string) bool {
	return f.Legacy || isLegacyInlinedHelpFile(topic, f.Data)
}

type routerManifestCache map[string]routerManifestEntry

type routerManifestEntry struct {
	stamp uploadStamp
	meta  routerFile
}

func routerSource(dir, p string) (*os.File, error) {
	parent, err := routerEditParent(dir, p, false)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	f, err := openRouterLeaf(parent, p)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && (!st.Mode().IsRegular() || st.Size() > routerBlobLimit) {
		err = fmt.Errorf("invalid router file %q or exceeds %d bytes", p, routerBlobLimit)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

func routerStamp(f *os.File) (uploadStamp, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return uploadStamp{}, err
	}
	return uploadStamp{dev: uint64(st.Dev), ino: uint64(st.Ino), size: st.Size, mtime: st.Mtim.Nano(), ctime: st.Ctim.Nano()}, nil
}

func (cache routerManifestCache) entry(ctx context.Context, dir, p string, cutoff int64) (routerFile, uploadStamp, error) {
	f, err := routerSource(dir, p)
	if err != nil {
		return routerFile{}, uploadStamp{}, err
	}
	defer f.Close()
	st, err := routerStamp(f)
	if err != nil {
		return routerFile{}, st, err
	}
	if old, ok := cache[p]; ok && old.stamp == st && st.ctime < cutoff {
		return old.meta, st, nil
	}
	meta := routerFile{Size: st.size, Mod: time.Unix(0, st.mtime)}
	meta.SHA, err = xferDigest(ctx, io.NewSectionReader(f, 0, st.size))
	if err != nil {
		return meta, st, err
	}
	if topic, ok := legacyInlinedHelpTopic(p); ok && st.size <= maxRouterFile {
		body, e := io.ReadAll(io.LimitReader(f, st.size))
		if e != nil {
			return meta, st, e
		}
		meta.Legacy = isLegacyInlinedHelpFile(topic, body)
	} else if p == routerTaskIndexPath || isRemoteGeminiRulePath(p) {
		head, e := readRouterHeader(f)
		if e != nil {
			return meta, st, e
		}
		meta.Generated = generatedTaskIndex(head)
		meta.Managed = bytes.HasPrefix(head, []byte(geminiRuleHeader))
	}
	after, err := routerStamp(f)
	if err == nil && after != st {
		err = fmt.Errorf("router file changed while hashing: %q", p)
	}
	return meta, st, err
}

func (cache *routerManifestCache) scan(ctx context.Context, dir string) (map[string]routerFile, error) {
	if _, err := ensureNoSymlinkSubdir(filepath.Dir(dir), filepath.Base(dir)); err != nil {
		return nil, err
	}
	var quota routerQuota
	next := routerManifestCache{}
	out := map[string]routerFile{}
	cutoff := time.Now().Add(-2 * time.Second).UnixNano()
	err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".duomu-archive-") || strings.HasPrefix(d.Name(), ".collie-archive-") {
			return nil
		}
		rel, err := filepath.Rel(dir, full)
		if err != nil {
			return err
		}
		p := filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := quota.add(p, info.Size()); err != nil {
			return err
		}
		meta, stamp, err := cache.entry(ctx, dir, p, cutoff)
		if err != nil {
			return err
		}
		if info.Size() != meta.Size {
			return fmt.Errorf("router file changed during scan: %q", p)
		}
		out[p] = meta
		if stamp.ctime < cutoff {
			next[p] = routerManifestEntry{stamp, meta}
		}
		return nil
	})
	if err == nil {
		*cache = next
	}
	return out, err
}

func routerStage(dir string) (string, error) {
	root, err := ensureNoSymlinkSubdir(filepath.Dir(dir), ".xfer")
	if err != nil {
		return "", err
	}
	stage, err := ensureNoSymlinkSubdir(root, "router")
	if err != nil {
		return "", err
	}
	return stage, nil
}

type routerParts map[string]xferPart

func prepareRouterParts(ctx context.Context, stage, owner string, c routerChanges) (routerParts, map[string]int64, error) {
	if err := validateRouterChanges(c); err != nil {
		return nil, nil, err
	}
	parts, offsets := routerParts{}, map[string]int64{}
	for _, files := range []map[string]routerFile{c.Put, c.Replace} {
		for p, f := range files {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			part, err := newXferPart(stage, owner, p, f.SHA, f.Size, routerBlobLimit)
			if err != nil {
				return nil, nil, err
			}
			off, err := part.offset()
			if err != nil {
				return nil, nil, err
			}
			parts[p], offsets[p] = part, off
		}
	}
	return parts, offsets, nil
}

func (parts routerParts) paths() map[string]string {
	paths := map[string]string{}
	for p, part := range parts {
		paths[p] = part.path
	}
	return paths
}

// Bound the JSON envelope independently of the file payloads. Reading through
// the trailer also rejects a valid prefix followed by an oversized suffix.
func decodeRouterMetadata(r io.Reader, dst any) error {
	limited := &io.LimitedReader{R: r, N: routerMetadataLimit + 1}
	d := json.NewDecoder(limited)
	d.DisallowUnknownFields()
	err := d.Decode(dst)
	if err == nil {
		if _, e := d.Token(); e != io.EOF {
			err = errors.New("invalid trailing router metadata")
		}
	}
	if limited.N == 0 {
		return fmt.Errorf("router metadata exceeds %d bytes", routerMetadataLimit)
	}
	return err
}

func marshalRouterMetadata(v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if len(body) > routerMetadataLimit {
		return nil, fmt.Errorf("router metadata exceeds %d bytes", routerMetadataLimit)
	}
	return body, err
}

type routerQuota struct {
	entries, pathBytes int
	size               int64
}

func validRouterEntryPath(p string) bool {
	return fs.ValidPath(p) && p != "." && !strings.ContainsAny(p, "\\\x00")
}

func (q *routerQuota) add(p string, size int64) error {
	if !validRouterEntryPath(p) {
		return fmt.Errorf("invalid router path %q", p)
	}
	if size < 0 || size > routerBlobLimit {
		return fmt.Errorf("invalid router size %d for %q (limit %d)", size, p, routerBlobLimit)
	}
	q.entries++
	q.pathBytes += len(p)
	q.size += size
	switch {
	case q.entries > routerEntryLimit:
		return fmt.Errorf("router exceeds %d entries", routerEntryLimit)
	case q.size > routerTotalLimit:
		return fmt.Errorf("router exceeds %d total bytes", routerTotalLimit)
	case q.pathBytes > routerMetadataLimit:
		return fmt.Errorf("router paths exceed %d bytes", routerMetadataLimit)
	}
	return nil
}

func validateRouterSnapshot(s routerSnapshot) error {
	if s.ID == "" || s.Dir == "" || s.Files == nil {
		return errors.New("invalid router manifest")
	}
	if p := s.Progress; p != (routerXferProgress{}) && (p.ID == "" || !validRouterEntryPath(p.Through)) {
		return errors.New("invalid router progress")
	}
	return validateRouterChanges(routerChanges{Put: s.Files})
}

func validateRouterChanges(c routerChanges) error {
	if len(c.Put)+len(c.Replace)+len(c.Del)+len(c.DelIfHash) > routerEntryLimit {
		return fmt.Errorf("router exceeds %d entries", routerEntryLimit)
	}
	seen := make(map[string]bool)
	var q routerQuota
	add := func(p string, size int64) error {
		if seen[p] {
			return fmt.Errorf("duplicate router entry %q", p)
		}
		seen[p] = true
		return q.add(p, size)
	}
	for i, files := range []map[string]routerFile{c.Put, c.Replace} {
		for p, f := range files {
			if f.Big || f.Data != nil || !xferHashValid(f.SHA) || (i == 1 || f.Replace != "") && !xferHashValid(f.Replace) {
				return fmt.Errorf("invalid router entry %q", p)
			}
			if err := add(p, f.Size); err != nil {
				return err
			}
		}
	}
	for _, p := range c.Del {
		if err := add(p, 0); err != nil {
			return err
		}
	}
	for p, hash := range c.DelIfHash {
		if !xferHashValid(hash) {
			return fmt.Errorf("invalid router delete condition %q", p)
		}
		if err := add(p, 0); err != nil {
			return err
		}
	}
	return nil
}

// Each input may fit independently while their union exceeds the next
// manifest's limits. Refuse such a merge before publishing any files.
func validateRouterResult(before map[string]routerFile, c routerChanges) error {
	if err := validateRouterChanges(c); err != nil {
		return err
	}
	result := make(map[string]routerFile, len(before))
	for p, f := range before {
		result[p] = f
	}
	for _, p := range c.Del {
		delete(result, p)
	}
	for p := range c.DelIfHash {
		delete(result, p)
	}
	for p, f := range c.Put {
		result[p] = f
	}
	for p, f := range c.Replace {
		result[p] = f
	}
	var q routerQuota
	for p, f := range result {
		if err := q.add(p, f.Size); err != nil {
			return err
		}
	}
	_, err := marshalRouterMetadata(routerSnapshot{Files: result})
	return err
}
