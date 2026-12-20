package duomu

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

const nativeArchivePath = "/api/node/native-archives"
const nodeNativeArchivesHeader = "X-Duomu-Native-Archives"
const nativeArchiveTTL = 20 * time.Second
const nativeArchivePageSize = 200

type nativeArchiveInventory struct {
	sync.Mutex
	at       time.Time
	done     chan struct{}
	revision uint64
}

type nativeArchiveIndex struct {
	sync.Mutex
	at      time.Time
	catalog nativeArchiveCatalog
}

type nativeArchives struct {
	Sessions   []nativeArchive `json:"sessions"`
	Next       int             `json:"next,omitempty"`
	Version    int64           `json:"version"`
	Incomplete []string        `json:"incomplete,omitempty"`
}

type nativeArchive struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Cwd     string `json:"cwd"`
	Surface string `json:"surface,omitempty"`
	At      int64  `json:"at"`
}

func (s *Server) nodeNativeArchives(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	start, stamp := 0, int64(0)
	if q.Get("start") != "" {
		var err error
		start, err = strconv.Atoi(q.Get("start"))
		if err != nil || start < 0 {
			writeJSON(w, 400, map[string]string{"error": "无效的分页位置"})
			return
		}
		stamp, err = strconv.ParseInt(q.Get("version"), 10, 64)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "无效的归档版本"})
			return
		}
	}
	index := &s.nativeIndex
	index.Lock()
	defer index.Unlock()
	if time.Since(index.at) >= nativeArchiveTTL {
		catalog := s.readNativeArchives(r.Context())
		if r.Context().Err() != nil {
			return
		}
		index.catalog, index.at = catalog, time.Now()
	}
	if stamp != 0 && stamp != index.at.UnixNano() || start > len(index.catalog.rows) {
		writeJSON(w, 409, map[string]string{"error": "归档列表已更新"})
		return
	}
	end := min(start+nativeArchivePageSize, len(index.catalog.rows))
	page := nativeArchives{Sessions: index.catalog.rows[start:end], Version: index.at.UnixNano(), Incomplete: index.catalog.incomplete}
	if end < len(index.catalog.rows) {
		page.Next = end
	}
	writeJSON(w, 200, page)
}

type nativeArchiveSnapshot struct {
	machine    string
	rows       []nativeArchive
	incomplete []string
	err        error
}

// A Collie-initiated native write supersedes inventory read before it finished.
func (s *Server) recordNativeArchiveChange(ctx context.Context, machine, kind, id string, archived bool) {
	index := &s.nativeIndex
	index.Lock()
	index.at = time.Time{}
	index.Unlock()
	cache := &s.nativeInventory
	cache.Lock()
	defer cache.Unlock()
	cache.revision++
	cache.at = time.Time{}
	if s.sup == nil {
		return
	}
	at := int64(0)
	if archived {
		at = time.Now().UnixMilli()
	}
	key := sessionKey(machine, kind, id)
	tx, err := s.sup.db.BeginTx(ctx, nil)
	if err != nil {
		log.Printf("record native archive change: %v", err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE session_lifecycle SET native=? WHERE key=?`, at, key); err != nil {
		log.Printf("record native archive change: %v", err)
		return
	}
	if archived {
		if err := deleteSessionSearchStateTx(ctx, tx, key); err != nil {
			log.Printf("delete archived session search docs: %v", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("commit native archive change: %v", err)
		return
	}
	s.lifecycleVersion.Add(1)
}

func (s *Server) refreshNativeArchiveInventory(request context.Context) {
	cache := &s.nativeInventory
	cache.Lock()
	if time.Since(cache.at) < nativeArchiveTTL {
		cache.Unlock()
		return
	}
	if cache.done == nil {
		cache.done = make(chan struct{})
		go s.refreshNativeArchives(cache.revision)
	}
	done := cache.done
	cache.Unlock()
	select {
	case <-request.Done():
	case <-done:
	}
}

func (s *Server) refreshNativeArchives(revision uint64) {
	cache := &s.nativeInventory
	defer func() {
		cache.Lock()
		close(cache.done)
		cache.done = nil
		cache.Unlock()
	}()
	var machines []string
	if s.herdr != nil {
		s.herdr.mu.RLock()
		for id, machine := range s.herdr.remote {
			if machine.Online && machine.nativeArchives {
				machines = append(machines, id)
			}
		}
		s.herdr.mu.RUnlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	replies := make(chan nativeArchiveSnapshot, len(machines)+1)
	go func() {
		catalog := s.readNativeArchives(ctx)
		replies <- nativeArchiveSnapshot{rows: catalog.rows, incomplete: catalog.incomplete}
	}()
	for _, machine := range machines {
		go func(machine string) {
			client, err := s.herdr.Client(machine)
			var catalog nativeArchiveCatalog
			if err == nil {
				catalog, err = fetchNodeArchives(ctx, client)
			}
			replies <- nativeArchiveSnapshot{machine: machine, rows: catalog.rows, incomplete: catalog.incomplete, err: err}
		}(machine)
	}
	for range len(machines) + 1 {
		select {
		case <-ctx.Done():
			return
		case snap := <-replies:
			var status *nodeStatusError
			if errors.As(snap.err, &status) && status.Code == http.StatusNotFound {
				continue
			}
			if snap.err != nil {
				log.Printf("read native archives on %q: %v", snap.machine, snap.err)
				continue
			}
			cache.Lock()
			if cache.revision == revision && ctx.Err() == nil {
				save, stop := context.WithTimeout(context.Background(), 2*time.Second)
				if err := s.saveNativeArchiveSnapshot(save, snap); err != nil {
					log.Printf("save native archives on %q: %v", snap.machine, err)
				}
				stop()
			}
			cache.Unlock()
		}
	}
	cache.Lock()
	if cache.revision == revision && ctx.Err() == nil {
		cache.at = time.Now()
	}
	cache.Unlock()
}

func (s *Server) saveNativeArchiveSnapshot(ctx context.Context, snap nativeArchiveSnapshot) error {
	tx, err := s.sup.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	seen := map[string]nativeArchive{}
	rows, err := tx.QueryContext(ctx, `SELECT key,kind,native,title,cwd,surface FROM session_lifecycle WHERE machine=? AND native>0`, snap.machine)
	if err != nil {
		return err
	}
	for rows.Next() {
		var key string
		var previous nativeArchive
		if err := rows.Scan(&key, &previous.Kind, &previous.At, &previous.Title, &previous.Cwd, &previous.Surface); err != nil {
			rows.Close()
			return err
		}
		seen[key] = previous
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	changed := false
	inventory := map[string]nativeArchive{}
	for _, a := range snap.rows {
		key := sessionKey(snap.machine, a.Kind, a.ID)
		if earlier, ok := inventory[key]; !ok || earlier.At < a.At {
			inventory[key] = a
		}
	}
	for key, a := range inventory {
		if !hasOwnArchive(a.Kind) || !validLifecycleSession(a.ID) {
			continue
		}
		previous := seen[key]
		delete(seen, key)
		if previous.At == max(1, a.At) && (a.Title == "" || a.Title == previous.Title) &&
			(a.Cwd == "" || a.Cwd == previous.Cwd) && (a.Surface == "" || a.Surface == previous.Surface) {
			continue
		}
		changed = true
		_, err := tx.ExecContext(ctx, `INSERT INTO session_lifecycle (key,id,machine,kind,session,title,cwd,surface,native)
			VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(key) DO UPDATE SET native=excluded.native,
			title=COALESCE(NULLIF(excluded.title,''),title),cwd=COALESCE(NULLIF(excluded.cwd,''),cwd),
			surface=COALESCE(NULLIF(excluded.surface,''),surface)`,
			key, lifecycleID(key), snap.machine, a.Kind, a.ID, a.Title, a.Cwd, a.Surface, max(1, a.At))
		if err != nil {
			return fmt.Errorf("insert native archive: %w", err)
		}
		if err := deleteSessionSearchStateTx(ctx, tx, key); err != nil {
			return fmt.Errorf("delete native archived search docs: %w", err)
		}
	}
	for key, previous := range seen {
		if !hasOwnArchive(previous.Kind) || slices.Contains(snap.incomplete, previous.Kind) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE session_lifecycle SET native=0 WHERE key=?`, key); err != nil {
			return err
		}
		changed = true
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		s.lifecycleVersion.Add(1)
	}
	return nil
}

func fetchNodeArchives(ctx context.Context, client *http.Client) (nativeArchiveCatalog, error) {
	catalog, err := fetchNativeArchivePages(ctx, client)
	var status *nodeStatusError
	if errors.As(err, &status) && status.Code == http.StatusConflict {
		return fetchNativeArchivePages(ctx, client)
	}
	return catalog, err
}

func fetchNativeArchivePages(ctx context.Context, client *http.Client) (nativeArchiveCatalog, error) {
	var out nativeArchiveCatalog
	path := nativeArchivePath
	for range 100 {
		var page nativeArchives
		if err := nodeJSON(ctx, client, http.MethodGet, path, nil, &page); err != nil {
			return nativeArchiveCatalog{}, err
		}
		out.rows = append(out.rows, page.Sessions...)
		out.incomplete = page.Incomplete
		if page.Next == 0 {
			return out, nil
		}
		if page.Next != len(out.rows) || page.Version <= 0 {
			return nativeArchiveCatalog{}, errors.New("invalid native archive page")
		}
		path = fmt.Sprintf("%s?start=%d&version=%d", nativeArchivePath, page.Next, page.Version)
	}
	return nativeArchiveCatalog{}, errors.New("too many native archive pages")
}
