package duomu

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	readerCacheTTL     = 24 * time.Hour
	readerCacheBytes   = 64 << 20
	readerCacheEntries = 512
	readerCachedHeader = "X-File-Cached"
)

type readerCacheKey struct {
	device, machine, path, mode string
}

type readerCacheWrite struct {
	key   readerCacheKey
	epoch uint64
}

type readerCacheEntry struct {
	body    []byte
	kind    string
	path    string // escaped X-File-Path
	size    string
	version string
	at      time.Time
}

type readerCache struct {
	mu      sync.Mutex
	entries map[readerCacheKey]readerCacheEntry
	bytes   int
	epoch   uint64
}

// Use the credential hash so a browser that pairs again under a reused ID
// starts with an empty cache.
func readerBrowserKey(device *Device) string { return "browser:" + device.Hash }

func (s *Server) readerDevice(r *http.Request) string {
	if master, device := s.identity(r); master {
		return "master"
	} else if device != nil && device.Kind == "browser" {
		return readerBrowserKey(device)
	}
	return ""
}

func (s *Server) readerCacheWrite(r *http.Request, machine, path, mode string) readerCacheWrite {
	device := s.readerDevice(r)
	if device == "" || machine == "" {
		return readerCacheWrite{}
	}
	c := &s.readerFiles
	c.mu.Lock()
	defer c.mu.Unlock()
	return readerCacheWrite{
		key:   readerCacheKey{device, machine, strings.TrimSpace(path), mode},
		epoch: c.epoch,
	}
}

func (c *readerCache) remove(key readerCacheKey) {
	c.bytes -= len(c.entries[key].body)
	delete(c.entries, key)
}

func (c *readerCache) discard(device, machine string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++ // A preview issued before sign-out must not repopulate the cache.
	for key := range c.entries {
		if key.device == device || key.machine == machine {
			c.remove(key)
		}
	}
}

func (c *readerCache) put(write readerCacheWrite, entry readerCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if write.epoch != c.epoch {
		return
	}
	if c.entries == nil {
		c.entries = make(map[readerCacheKey]readerCacheEntry)
	}
	c.remove(write.key)
	for key, cached := range c.entries {
		if !entry.at.Before(cached.at.Add(readerCacheTTL)) {
			c.remove(key)
		}
	}
	for c.bytes+len(entry.body) > readerCacheBytes || len(c.entries) >= readerCacheEntries {
		var oldest readerCacheKey
		var oldestAt time.Time
		for key, cached := range c.entries {
			if oldestAt.IsZero() || cached.at.Before(oldestAt) {
				oldest, oldestAt = key, cached.at
			}
		}
		c.remove(oldest)
	}
	c.entries[write.key] = entry
	c.bytes += len(entry.body)
}

func (c *readerCache) forget(key readerCacheKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(key)
}

func (c *readerCache) get(key readerCacheKey, now time.Time) (readerCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if ok && !now.Before(entry.at.Add(readerCacheTTL)) {
		c.remove(key)
		return readerCacheEntry{}, false
	}
	return entry, ok
}

func (s *Server) serveCachedReaderFile(w http.ResponseWriter, key readerCacheKey) bool {
	if key.device == "" {
		return false
	}
	file, ok := s.readerFiles.get(key, time.Now())
	if !ok {
		return false
	}
	h := w.Header()
	setFileAttachmentHeaders(h, "attachment")
	h.Set(readerCachedHeader, "1")
	h.Set("X-File-Kind", file.kind)
	h.Set("X-File-Path", file.path)
	h.Set("X-File-Size", file.size)
	h.Set("X-File-Version", file.version)
	h.Set("Content-Length", strconv.Itoa(len(file.body)))
	writePreviewBytes(w, file.body)
	return true
}

func (s *Server) cacheReaderResponse(write readerCacheWrite, resp *http.Response) error {
	h := resp.Header
	kind := h.Get("X-File-Kind")
	var limit int64
	switch kind {
	case "text":
		limit = fileTextMax
	case "html":
		limit = fileHTMLMax
	case "image":
		limit = fileImageMax
	}
	switch resp.StatusCode {
	case http.StatusOK:
		if limit == 0 {
			s.readerFiles.forget(write.key)
			return nil
		}
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge:
		s.readerFiles.forget(write.key)
		return nil
	default:
		return nil
	}
	if resp.ContentLength > limit || h.Get("Content-Encoding") != "" {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		resp.Body = &readerResponseBody{io.MultiReader(bytes.NewReader(body), resp.Body), resp.Body}
		return nil
	}
	closePreviewBody(resp.Body)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	s.readerFiles.put(write, readerCacheEntry{
		body: body, kind: kind, path: h.Get("X-File-Path"), size: h.Get("X-File-Size"),
		version: h.Get("X-File-Version"), at: time.Now(),
	})
	return nil
}

type readerResponseBody struct {
	io.Reader
	io.Closer
}

func (s *Server) cacheReaderHTML(write readerCacheWrite, path string, body []byte) {
	s.readerFiles.put(write, readerCacheEntry{
		body: body, kind: "html", path: url.PathEscape(path), size: strconv.Itoa(len(body)),
		version: filePreviewVersion(body), at: time.Now(),
	})
}
