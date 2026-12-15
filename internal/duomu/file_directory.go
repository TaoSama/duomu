package duomu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	fileDirectoryPath   = "/api/file/directory"
	directoryBatch      = 256
	directoryPageSize   = 100
	directoryMaxItems   = 10_000
	directoryMaxCursors = 32 // maximum retained cursors
	directoryTTL        = 2 * time.Minute
	directoryTimeout    = 8 * time.Second
)

type directoryItem struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Size *int64 `json:"size,omitempty"`
	Real string `json:"real,omitempty"`
}

type directorySnapshot struct {
	path, real string
	items      []directoryItem
	offset     int
	expires    time.Time
}

type directoryStore struct {
	mu    sync.Mutex
	pages map[string]directorySnapshot
}

func (d *directoryStore) get(cursor, path string) (directorySnapshot, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	page, ok := d.pages[cursor]
	return page, ok && page.path == path && time.Now().Before(page.expires)
}

func (d *directoryStore) put(page directorySnapshot) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pages == nil {
		d.pages = make(map[string]directorySnapshot)
	}
	now := time.Now()
	var oldest string
	for key, old := range d.pages {
		if !now.Before(old.expires) {
			delete(d.pages, key)
		} else if oldest == "" || old.expires.Before(d.pages[oldest].expires) {
			oldest = key
		}
	}
	if len(d.pages) >= directoryMaxCursors {
		delete(d.pages, oldest)
	}
	key := randomToken()
	d.pages[key] = page
	return key
}

func directoryError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"code": code})
}

var errDirectoryLimit = errors.New("directory item limit exceeded")

func readDirectory(ctx context.Context, p string) (directorySnapshot, error) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return directorySnapshot{}, err
	}
	root, err := os.OpenRoot(real)
	if err != nil {
		return directorySnapshot{}, err
	}
	defer closePreviewRoot(root)
	f, err := root.Open(".")
	if err != nil {
		return directorySnapshot{}, err
	}
	defer closePreviewFile(f)
	page := directorySnapshot{path: p, real: real, items: []directoryItem{}}
	for {
		if err := ctx.Err(); err != nil {
			return directorySnapshot{}, err
		}
		entries, err := f.ReadDir(directoryBatch)
		if err != nil && err != io.EOF {
			return directorySnapshot{}, err
		}
		if len(page.items)+len(entries) > directoryMaxItems {
			return directorySnapshot{}, errDirectoryLimit
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return directorySnapshot{}, err
			}
			item := directoryItem{Name: entry.Name(), Kind: "special"}
			mode := entry.Type()
			if mode&os.ModeSymlink != 0 {
				target, err := filepath.EvalSymlinks(filepath.Join(real, entry.Name()))
				if err != nil {
					item.Kind = "broken"
					page.items = append(page.items, item)
					continue
				}
				info, err := os.Stat(target)
				if err != nil {
					item.Kind = "broken"
					page.items = append(page.items, item)
					continue
				}
				mode = info.Mode()
				if mode.IsDir() {
					item.Real = target
				}
			}
			switch {
			case mode.IsDir():
				item.Kind = "directory"
			case mode.IsRegular():
				item.Kind = "file"
			}
			page.items = append(page.items, item)
		}
		if err == io.EOF {
			break
		}
	}
	slices.SortFunc(page.items, func(a, b directoryItem) int {
		if (a.Kind == "directory") != (b.Kind == "directory") {
			if a.Kind == "directory" {
				return -1
			}
			return 1
		}
		if order := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); order != 0 {
			return order
		}
		return strings.Compare(a.Name, b.Name)
	})
	return page, nil
}

func (s *Server) listFileDirectory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	p := s.expand(q.Get("path"))
	ctx, cancel := context.WithTimeout(r.Context(), directoryTimeout)
	defer cancel()
	var page directorySnapshot
	if cursor := q.Get("cursor"); cursor != "" {
		var ok bool
		page, ok = s.directories.get(cursor, p)
		if !ok {
			directoryError(w, http.StatusGone, "expired")
			return
		}
	} else {
		var err error
		page, err = readDirectory(ctx, p)
		switch {
		case errors.Is(err, errDirectoryLimit):
			directoryError(w, http.StatusRequestEntityTooLarge, "limit")
			return
		case os.IsPermission(err):
			directoryError(w, http.StatusForbidden, "denied")
			return
		case os.IsNotExist(err):
			directoryError(w, http.StatusNotFound, "missing")
			return
		case err != nil:
			directoryError(w, http.StatusBadRequest, "unreadable")
			return
		}
		page.expires = time.Now().Add(directoryTTL)
	}
	end := min(page.offset+directoryPageSize, len(page.items))
	items := slices.Clone(page.items[page.offset:end])
	for i := range items {
		if ctx.Err() != nil {
			directoryError(w, http.StatusServiceUnavailable, "unreadable")
			return
		}
		if items[i].Kind != "file" {
			continue
		}
		if info, err := os.Stat(filepath.Join(page.real, items[i].Name)); err == nil && info.Mode().IsRegular() {
			size := info.Size()
			items[i].Size = &size
		}
	}
	next := ""
	if end < len(page.items) {
		page.offset = end
		next = s.directories.put(page)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": s.tilde(p), "real": page.real, "items": items, "next": next,
	})
}
