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
const nativeArchiveFetchTimeout = 3 * time.Second
const nativeArchiveScanTimeout = 10 * time.Second
const nativeArchivePageSize = 200

type nativeArchiveInventory struct {
	sync.Mutex
	at       time.Time
	retryAt  time.Time
	done     chan struct{}
	revision uint64
}

type nativeArchiveIndex struct {
	sync.Mutex
	at       time.Time
	catalog  nativeArchiveCatalog
	done     chan struct{}
	revision uint64
}

func (index *nativeArchiveIndex) invalidate() {
	index.Lock()
	index.at = time.Time{}
	index.revision++
	index.Unlock()
}

// A caller waits only as long as its request allows. The shared local scan has
// its own budget so a short request cannot repeatedly interrupt cache warmup.
func (index *nativeArchiveIndex) snapshot(ctx context.Context, scan func(context.Context) nativeArchiveCatalog) (nativeArchiveCatalog, time.Time, error) {
	for {
		index.Lock()
		if time.Since(index.at) < nativeArchiveTTL {
			catalog, at := index.catalog, index.at
			index.Unlock()
			return catalog, at, ctx.Err()
		}
		if index.done == nil {
			index.done = make(chan struct{})
			go index.refresh(index.revision, scan)
		}
		done := index.done
		index.Unlock()
		select {
		case <-ctx.Done():
			return nativeArchiveCatalog{}, time.Time{}, ctx.Err()
		case <-done:
			if err := ctx.Err(); err != nil {
				return nativeArchiveCatalog{}, time.Time{}, err
			}
		}
	}
}

func (index *nativeArchiveIndex) refresh(revision uint64, scan func(context.Context) nativeArchiveCatalog) {
	ctx, cancel := context.WithTimeout(context.Background(), nativeArchiveScanTimeout)
	defer cancel()
	catalog := scan(ctx)
	index.Lock()
	defer index.Unlock()
	if index.revision == revision {
		index.catalog, index.at = catalog, time.Now()
	}
	close(index.done)
	index.done = nil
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
	catalog, at, err := s.nativeIndex.snapshot(r.Context(), s.readNativeArchives)
	if err != nil {
		return
	}
	if stamp != 0 && stamp != at.UnixNano() || start > len(catalog.rows) {
		writeJSON(w, 409, map[string]string{"error": "归档列表已更新"})
		return
	}
	end := min(start+nativeArchivePageSize, len(catalog.rows))
	page := nativeArchives{Sessions: catalog.rows[start:end], Version: at.UnixNano(), Incomplete: catalog.incomplete}
	if end < len(catalog.rows) {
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
	s.nativeIndex.invalidate()
	cache := &s.nativeInventory
	cache.Lock()
	defer cache.Unlock()
	cache.revision++
	cache.at, cache.retryAt = time.Time{}, time.Time{}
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
	if time.Since(cache.at) < nativeArchiveTTL || time.Now().Before(cache.retryAt) {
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
	ctx, cancel := context.WithTimeout(context.Background(), nativeArchiveFetchTimeout)
	defer cancel()
	defer func() {
		cache.Lock()
		if cache.revision == revision {
			if ctx.Err() == nil {
				cache.at = time.Now()
			} else {
				// Let the nodes finish warming their indexes before polling the fleet again.
				cache.retryAt = time.Now().Add(nativeArchiveScanTimeout)
			}
		}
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
	replies := make(chan nativeArchiveSnapshot, len(machines)+1)
	go func() {
		catalog, _, err := s.nativeIndex.snapshot(ctx, s.readNativeArchives)
		replies <- nativeArchiveSnapshot{rows: catalog.rows, incomplete: catalog.incomplete, err: err}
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
			if ctx.Err() != nil {
				return
			}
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
