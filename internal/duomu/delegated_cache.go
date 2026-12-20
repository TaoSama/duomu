package duomu

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	delegatedCacheTTL      = 3 * time.Second
	delegatedProcessTTL    = 10 * time.Second
	delegatedScanTimeout   = 4 * time.Second
	delegatedMaxCached     = 128
	delegatedParallelScans = 4
)

type delegatedCache struct {
	mu      sync.Mutex
	rows    map[delegatedScope]*delegatedCacheEntry
	slots   chan struct{}
	process delegatedProcessCache
	claude  delegatedParentCache[map[string]claudeDelegatedState]
	agy     delegatedParentCache[agyDelegatedParent]
	codex   delegatedParentCache[[]delegatedTask]
}

type delegatedCacheEntry struct {
	list            delegatedList
	ready           chan struct{}
	checked, missed time.Time
}

// request shares one refresh per resolved scope. SSE only reads the published
// snapshot. An HTTP reader can wait for the same refresh when it needs it.
func (c *delegatedCache) request(scope delegatedScope, scan func(context.Context, delegatedScope) delegatedList, missing bool) (delegatedList, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	entry := c.rows[scope]
	if entry == nil {
		if c.rows == nil {
			c.rows = make(map[delegatedScope]*delegatedCacheEntry)
			c.slots = make(chan struct{}, delegatedParallelScans)
		}
		if len(c.rows) == delegatedMaxCached {
			var oldest time.Time
			var evict delegatedScope
			for key, candidate := range c.rows {
				if candidate.ready == nil && (oldest.IsZero() || candidate.checked.Before(oldest)) {
					oldest, evict = candidate.checked, key
				}
			}
			if oldest.IsZero() {
				return delegatedList{}, nil
			}
			delete(c.rows, evict)
		}
		entry = &delegatedCacheEntry{}
		c.rows[scope] = entry
	}
	if entry.ready != nil {
		return entry.list, entry.ready
	}
	if now.Sub(entry.checked) < delegatedCacheTTL && (!missing || now.Sub(entry.missed) < delegatedCacheTTL) {
		return entry.list, nil
	}
	if missing {
		entry.missed = now
	}
	ready := make(chan struct{})
	entry.ready = ready
	go c.refresh(scope, entry, scan, ready)
	return entry.list, ready
}

func (c *delegatedCache) refresh(scope delegatedScope, entry *delegatedCacheEntry, scan func(context.Context, delegatedScope) delegatedList, ready chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), delegatedScanTimeout)
	defer cancel()
	var list delegatedList
	select {
	case c.slots <- struct{}{}:
		list = scan(ctx, scope)
		<-c.slots
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() == nil {
		entry.list = list
	}
	entry.checked = time.Now()
	entry.ready = nil
	close(ready)
}

func (s *Server) delegatedSnapshot(ctx context.Context, scope delegatedScope, taskID string) delegatedList {
	list, ready := s.delegated.request(scope, s.discoverDelegated, false)
	if taskID != "" && delegatedTaskAt(list, taskID) != nil {
		return list
	}
	if ready == nil && list.Rev != "" && taskID != "" {
		list, ready = s.delegated.request(scope, s.discoverDelegated, true)
	}
	if ready != nil {
		select {
		case <-ctx.Done():
			return delegatedList{}
		case <-ready:
			list, _ = s.delegated.request(scope, s.discoverDelegated, false)
		}
	}
	return list
}

func delegatedTaskAt(list delegatedList, id string) *delegatedTask {
	for i := range list.Tasks {
		if list.Tasks[i].ID == id {
			return &list.Tasks[i]
		}
	}
	return nil
}

type delegatedProcessCache struct {
	mu        sync.Mutex
	processes map[int]*proc
	scanned   time.Time
}

func (c *delegatedProcessCache) snapshot(ctx context.Context, scan func(context.Context) (map[int]*proc, error)) (map[int]*proc, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if now.Sub(c.scanned) >= delegatedProcessTTL && ctx.Err() == nil {
		c.scanned = now
		result, err := scan(ctx)
		if err != nil {
			c.processes = nil
		} else {
			c.processes = result
		}
	}
	return c.processes, c.scanned
}

// Parent parses are immutable and keyed on the actual file, size and mtime.
type delegatedParentCache[V any] struct {
	mu   sync.Mutex
	data map[string]delegatedParentEntry[V]
}

type delegatedParentEntry[V any] struct {
	info  os.FileInfo
	value V
}

func (c *delegatedParentCache[V]) read(root *os.Root, path string, parse func([]byte, time.Time) V) V {
	var zero V
	info, err := delegatedLstat(root, path)
	if err != nil || !info.Mode().IsRegular() {
		return zero
	}
	key := filepath.Join(root.Name(), path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if cached, ok := c.data[key]; ok && os.SameFile(cached.info, info) &&
		cached.info.Size() == info.Size() && cached.info.ModTime().Equal(info.ModTime()) {
		return cached.value
	}
	f, info, err := openDelegatedFile(root, path)
	if err != nil {
		return zero
	}
	defer f.Close()
	start := max(0, info.Size()-delegatedMetaTail)
	b, err := io.ReadAll(io.NewSectionReader(f, start, info.Size()-start))
	if err != nil {
		return zero
	}
	if start > 0 {
		_, b, _ = bytes.Cut(b, []byte{'\n'})
	}
	value := parse(b, info.ModTime())
	if c.data == nil || len(c.data) >= delegatedMaxCached {
		c.data = make(map[string]delegatedParentEntry[V])
	}
	c.data[key] = delegatedParentEntry[V]{info, value}
	return value
}
