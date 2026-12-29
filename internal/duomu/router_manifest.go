package duomu

import (
	"bytes"
	"context"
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
	routerSyncHeader = "X-Duomu-Router-Sync"
	routerV2Path     = "/api/router/v2/"
	routerBlobLimit  = 8 << 30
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
	if err := recoverRouterBatch(dir); err != nil {
		return nil, err
	}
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
		meta, stamp, err := cache.entry(ctx, dir, p, cutoff)
		if err != nil {
			return err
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
	return stage, cleanXferParts(stage, time.Now())
}

type routerParts map[string]xferPart

func prepareRouterParts(ctx context.Context, stage, owner string, c routerChanges) (routerParts, map[string]int64, error) {
	parts, offsets := routerParts{}, map[string]int64{}
	for _, files := range []map[string]routerFile{c.Put, c.Replace} {
		for p, f := range files {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			if _, err := routerPath(stage, p); err != nil {
				return nil, nil, err
			}
			if !fs.ValidPath(p) || strings.ContainsAny(p, "\\\x00") || f.Big || f.Data != nil || parts[p].path != "" {
				return nil, nil, fmt.Errorf("invalid router entry %q", p)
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
