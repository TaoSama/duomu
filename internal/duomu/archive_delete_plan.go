package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"time"
)

const archivePlanTTL = 10 * time.Minute
const archiveSizeTimeout = 5 * time.Second
const maxArchivePlans = 32

type archivePlanStore struct {
	sync.Mutex
	plans map[string]archivePlan
}

type archivePlan struct {
	owner   string
	at      time.Time
	targets []archiveTarget
}

type archiveTarget struct {
	entry       sessionLifecycle
	machinePair time.Time
	offline     bool
}

type archivePlanItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Machine string `json:"machine"`
	Label   string `json:"label"`
	Bytes   *int64 `json:"bytes,omitempty"`
	Status  string `json:"status,omitempty"`
}

func (s *Server) deletionPlanOwner(r *http.Request) string {
	master, device := s.identity(r)
	if master {
		return "master"
	}
	if device != nil {
		return device.Hash
	}
	return ""
}

func (p *archivePlanStore) save(plan archivePlan) string {
	p.Lock()
	defer p.Unlock()
	if p.plans == nil {
		p.plans = map[string]archivePlan{}
	}
	var oldest string
	for key, plan := range p.plans {
		if time.Since(plan.at) >= archivePlanTTL {
			delete(p.plans, key)
		} else if oldest == "" || plan.at.Before(p.plans[oldest].at) {
			oldest = key
		}
	}
	if len(p.plans) >= maxArchivePlans {
		delete(p.plans, oldest)
	}
	token := randomToken()
	p.plans[token] = plan
	return token
}

func (p *archivePlanStore) take(token, owner string) (archivePlan, bool) {
	p.Lock()
	defer p.Unlock()
	plan, ok := p.plans[token]
	if !ok || plan.owner != owner {
		return archivePlan{}, false
	}
	delete(p.plans, token)
	return plan, time.Since(plan.at) < archivePlanTTL
}

const archivedLifecycleWhere = "(archived>0 OR native>0)"

func (s *Server) planArchiveDeletion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.URL.Query().Get("id")
	s.refreshNativeArchiveInventory(ctx)
	entries, err := s.archivedDeleteEntries(ctx, id)
	if err != nil {
		writeLifecycleError(w, err)
		return
	}
	if len(entries) == 0 && id != "" {
		writeJSON(w, 404, map[string]string{"error": "这个会话已不在归档中"})
		return
	}
	targets := make([]archiveTarget, len(entries))
	items := make([]archivePlanItem, len(entries))
	devices := s.archiveDevices()
	for i, entry := range entries {
		device := devices[entry.Machine]
		items[i] = s.describeArchive(entry, device)
		targets[i] = archiveTarget{entry: entry, machinePair: device.CreatedAt, offline: items[i].Status == "offline"}
	}
	s.measureArchivePlan(ctx, targets, items)
	if ctx.Err() != nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	token := s.archivePlans.save(archivePlan{owner: s.deletionPlanOwner(r), at: time.Now(), targets: targets})
	writeJSON(w, 200, map[string]any{"token": token, "sessions": items})
}

func (s *Server) archivedDeleteEntries(ctx context.Context, id string) ([]sessionLifecycle, error) {
	query := "SELECT " + lifecycleColumns + " FROM session_lifecycle WHERE " + archivedLifecycleWhere
	var args []any
	if id != "" {
		query += " AND id=?"
		args = append(args, id)
	}
	query += " ORDER BY max(archived,native) DESC,id DESC"
	rows, err := s.sup.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []sessionLifecycle
	for rows.Next() {
		entry, err := scanLifecycle(rows)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *Server) archiveDevices() map[string]Device {
	devices := map[string]Device{}
	if s.auths != nil {
		for _, d := range s.auths.list() {
			if d.Kind == "machine" {
				devices[d.ID] = d
			}
		}
	}
	return devices
}

func (s *Server) describeArchive(entry sessionLifecycle, device Device) archivePlanItem {
	title := cmp.Or(entry.Title, entry.Name)
	if title == "" && entry.Cwd != "" {
		title = filepath.Base(entry.Cwd)
	}
	item := archivePlanItem{
		ID: entry.ID, Kind: entry.Kind, Machine: entry.Machine, Title: cmp.Or(title, entry.Session),
		Label: cmp.Or(device.Name, entry.Machine, "本机"),
	}
	if s.herdr == nil {
		return item
	}
	if machine, err := s.herdr.machine(entry.Machine); err == nil {
		item.Label = cmp.Or(machine.Name, item.Label)
	} else {
		item.Status = "offline"
	}
	return item
}

func (s *Server) measureArchivePlan(ctx context.Context, targets []archiveTarget, items []archivePlanItem) {
	ctx, cancel := context.WithTimeout(ctx, archiveSizeTimeout)
	defer cancel()
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(len(targets), 6) {
		workers.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil || items[i].Status == "offline" {
					continue
				}
				entry := targets[i].entry
				var size int64
				var err error
				if entry.Machine == "" {
					size, err = s.archivedEngineSize(ctx, entry)
				} else {
					var client *http.Client
					client, err = s.herdr.Client(entry.Machine)
					if err == nil {
						err = nodeJSON(ctx, client, http.MethodPost, nodeArchiveSizePath, entry, &size)
					}
				}
				if err == nil {
					items[i].Bytes = &size
				}
			}
		})
	}
	for i := range targets {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	workers.Wait()
}

func (s *Server) currentDeleteArchive(ctx context.Context, target sessionLifecycle) error {
	row := s.sup.db.QueryRowContext(ctx, "SELECT "+lifecycleColumns+" FROM session_lifecycle WHERE id=? AND "+archivedLifecycleWhere, target.ID)
	current, err := scanLifecycle(row)
	if errors.Is(err, sql.ErrNoRows) ||
		err == nil && (current.Version != target.Version || current.Session != target.Session ||
			current.Machine != target.Machine || current.Kind != target.Kind ||
			!current.StoppedAt.Equal(target.StoppedAt) ||
			!current.ArchivedAt.Equal(target.ArchivedAt) || !current.NativeAt.Equal(target.NativeAt)) {
		return errArchiveVersion
	}
	return err
}
