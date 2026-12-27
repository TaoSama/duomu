package duomu

import (
	"context"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	taskProjectLookupTime = 1500 * time.Millisecond
	taskProjectCacheTTL   = 15 * time.Second
	taskProjectCacheMax   = 256
)

const taskOutcomeDone = "done"

type taskProjectCacheKey struct {
	lookup       string // "edit" or "root"
	machine      string
	cwd          string
	session      string
	agentKind    string
	cursorSess   string
	cursorGen    string
	cursorAnchor string
	cursorHead   string
	cursorOffset int64
	cursorStart  bool
}

type taskProjectCacheEntry struct {
	projects []taskProject
	at       time.Time
	seq      uint64
	valid    bool
}

type taskProjectLookupCache struct {
	mu       sync.Mutex
	nextSeq  uint64
	floorSeq uint64
	entries  map[taskProjectCacheKey]taskProjectCacheEntry
}

func (c *taskProjectLookupCache) pruneLocked(now time.Time) {
	if len(c.entries) < taskProjectCacheMax {
		return
	}
	for k, v := range c.entries {
		if now.Sub(v.at) >= taskProjectCacheTTL {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= taskProjectCacheMax {
		clear(c.entries)
		c.floorSeq = c.nextSeq
	}
}

func (c *taskProjectLookupCache) begin(ctx context.Context, key taskProjectCacheKey, now time.Time) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return 0, false
	}
	if c.entries == nil {
		c.entries = map[taskProjectCacheKey]taskProjectCacheEntry{}
	}
	c.pruneLocked(now)
	c.nextSeq++
	seq := c.nextSeq
	entry := c.entries[key]
	entry.seq = seq
	if !entry.valid {
		entry.at = now
	}
	c.entries[key] = entry
	return seq, true
}

func (c *taskProjectLookupCache) get(key taskProjectCacheKey, now time.Time) ([]taskProject, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, false
	}
	entry, ok := c.entries[key]
	if !ok || !entry.valid {
		return nil, false
	}
	if now.Sub(entry.at) >= taskProjectCacheTTL {
		entry.valid = false
		entry.projects = nil
		c.entries[key] = entry
		return nil, false
	}
	if len(entry.projects) == 0 {
		return nil, true
	}
	out := make([]taskProject, len(entry.projects))
	copy(out, entry.projects)
	return out, true
}

func (c *taskProjectLookupCache) set(ctx context.Context, key taskProjectCacheKey, seq uint64, projects []taskProject, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if seq <= c.floorSeq {
		return false
	}
	if c.entries == nil {
		c.entries = map[taskProjectCacheKey]taskProjectCacheEntry{}
	}
	if cur, ok := c.entries[key]; ok && seq < cur.seq {
		return false
	}
	c.pruneLocked(now)
	if seq <= c.floorSeq {
		return false
	}
	var stored []taskProject
	if len(projects) > 0 {
		stored = make([]taskProject, len(projects))
		copy(stored, projects)
	}
	c.entries[key] = taskProjectCacheEntry{projects: stored, at: now, seq: seq, valid: true}
	return true
}

func taskProjectEditCacheKey(machine string, req taskDeliveryRequest) taskProjectCacheKey {
	key := taskProjectCacheKey{
		lookup:    "edit",
		machine:   machine,
		cwd:       req.Cwd,
		session:   req.Session,
		agentKind: req.Kind,
	}
	if req.Cursor != nil {
		key.cursorSess = req.Cursor.Session
		key.cursorGen = req.Cursor.Generation
		key.cursorAnchor = req.Cursor.Anchor
		key.cursorHead = req.Cursor.Head
		key.cursorOffset = req.Cursor.Offset
		key.cursorStart = req.Cursor.FromStart
	}
	return key
}

func taskProjectRootCacheKey(machine, cwd string) taskProjectCacheKey {
	return taskProjectCacheKey{
		lookup:  "root",
		machine: machine,
		cwd:     cwd,
	}
}

func (s *Server) workerTaskProject(machine, cwd string) *taskProject {
	ctx, cancel := context.WithTimeout(context.Background(), taskProjectLookupTime)
	defer cancel()
	return s.lookupWorkerProject(ctx, machine, cwd)
}

func (s *Server) lookupWorkerProject(ctx context.Context, machine, cwd string) *taskProject {
	if cwd == "" {
		return nil
	}
	projects, err := s.taskProjectsOn(ctx, machine, taskProjectsRequest{Cwd: cwd})
	if err != nil || len(projects) == 0 {
		return nil
	}
	return &projects[0]
}

func mergeTaskProjects(sets ...[]taskProject) []taskProject {
	byID := map[string]taskProject{}
	for _, set := range sets {
		for _, project := range set {
			if project.ID != "" && project.Name != "" {
				byID[project.ID] = project
			}
		}
	}
	var result []taskProject
	for _, project := range byID {
		result = append(result, project)
	}
	slices.SortFunc(result, func(a, b taskProject) int { return strings.Compare(a.ID, b.ID) })
	return result
}

var taskWorkerWords = regexp.MustCompile(`[\w-]+`)

type taskProjectSource struct {
	worker deliveryWorker
	root   *taskProject
	cursor *deliveryCursor
}

type taskProjectSnapshot struct {
	file    *memFile
	version uint64
	sources []taskProjectSource
}

func (sp *Super) taskProjectSnapshots(files []*memFile) []taskProjectSnapshot {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.st == nil {
		return nil
	}
	snapshots := make([]taskProjectSnapshot, 0, len(files))
	for _, file := range files {
		snapshot := taskProjectSnapshot{file: file}
		task := sp.st.TaskFollowups[file.Name]
		names := map[string]*Worker{}
		var bound *Worker
		if task != nil {
			snapshot.version = task.Version
			file.Projects = mergeTaskProjects(task.Projects)
			bound = sp.taskWorkerLocked(task)
			if bound != nil {
				names[bound.Name] = bound
			}
		}
		// Prefer the bound worker and persisted projects so mentioning another
		// worker in Markdown notes cannot move the task across project groups.
		if bound == nil && len(file.Projects) == 0 {
			for _, name := range taskWorkerWords.FindAllString(file.Text, -1) {
				if worker := sp.st.Workers[name]; worker != nil {
					names[name] = worker
				}
			}
			if task != nil && task.Worker != "" {
				delete(names, task.Worker) // the name now belongs to another launch
			}
		}
		for _, worker := range names {
			identity := workerDeliveryIdentity(worker)
			if identity == nil {
				continue
			}
			source := taskProjectSource{worker: *identity, root: worker.Project}
			if worker.CwdFallback != "" {
				source.worker.Cwd = ""
			}
			if worker == bound {
				source.cursor = task.DeliveryCursor
			}
			snapshot.sources = append(snapshot.sources, source)
			if source.root != nil {
				file.Projects = mergeTaskProjects(file.Projects, []taskProject{*source.root})
			}
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots
}

func (s *Server) applyCachedTaskProjects(snapshots []taskProjectSnapshot) {
	now := time.Now()
	for _, snapshot := range snapshots {
		for _, source := range snapshot.sources {
			worker := source.worker
			req := worker.request(source.cursor)
			if req.Cursor != nil && worker.Session != "" && worker.Cwd != "" {
				if projects, ok := s.taskProjectCache.get(taskProjectEditCacheKey(worker.Machine, req), now); ok && len(projects) > 0 {
					snapshot.file.Projects = mergeTaskProjects(snapshot.file.Projects, projects)
				}
			}
			if source.root == nil && worker.Cwd != "" {
				if projects, ok := s.taskProjectCache.get(taskProjectRootCacheKey(worker.Machine, worker.Cwd), now); ok && len(projects) > 0 {
					snapshot.file.Projects = mergeTaskProjects(snapshot.file.Projects, projects)
				}
			}
		}
	}
}

func (s *Server) collectTaskProjects(ctx context.Context, snapshots []taskProjectSnapshot, bypassCache bool) {
	if ctx.Err() != nil {
		return
	}
	type projectJob struct {
		key     taskProjectCacheKey
		machine string
		req     taskProjectsRequest
		root    bool
		targets []*memFile
	}
	jobs := map[taskProjectCacheKey]*projectJob{}
	addJob := func(key taskProjectCacheKey, machine string, req taskProjectsRequest, root bool, file *memFile) {
		job := jobs[key]
		if job == nil {
			job = &projectJob{key: key, machine: machine, req: req, root: root}
			jobs[key] = job
		}
		if !slices.Contains(job.targets, file) {
			job.targets = append(job.targets, file)
		}
	}
	for _, snapshot := range snapshots {
		for _, source := range snapshot.sources {
			worker := source.worker
			req := worker.request(source.cursor)
			if req.Cursor != nil && worker.Session != "" && worker.Cwd != "" {
				key := taskProjectEditCacheKey(worker.Machine, req)
				addJob(key, worker.Machine, taskProjectsRequest{
					Cwd: req.Cwd, Session: req.Session, Kind: req.Kind, Cursor: req.Cursor,
				}, false, snapshot.file)
			}
			if source.root == nil && worker.Cwd != "" {
				key := taskProjectRootCacheKey(worker.Machine, worker.Cwd)
				addJob(key, worker.Machine, taskProjectsRequest{Cwd: worker.Cwd}, true, snapshot.file)
			}
		}
	}
	if len(jobs) == 0 {
		return
	}

	now := time.Now()
	var pending []*projectJob
	for _, job := range jobs {
		if !bypassCache {
			if cached, ok := s.taskProjectCache.get(job.key, now); ok {
				if len(cached) > 0 {
					for _, file := range job.targets {
						file.Projects = mergeTaskProjects(file.Projects, cached)
					}
				}
				continue
			}
		}
		pending = append(pending, job)
	}
	if len(pending) == 0 {
		return
	}

	lookupCtx, cancel := context.WithTimeout(ctx, taskProjectLookupTime)
	defer cancel()
	var group sync.WaitGroup
	parallel := make(chan struct{}, 8)
	var results sync.Mutex
	for _, job := range pending {
		group.Go(func() {
			select {
			case parallel <- struct{}{}:
				defer func() { <-parallel }()
			case <-lookupCtx.Done():
				return
			}
			if lookupCtx.Err() != nil {
				return
			}
			seq, ok := s.taskProjectCache.begin(lookupCtx, job.key, time.Now())
			if !ok {
				return
			}
			projects, err := s.taskProjectsOn(lookupCtx, job.machine, job.req)
			if err != nil || lookupCtx.Err() != nil {
				return
			}
			if job.root && len(projects) > 1 {
				projects = projects[:1]
			}
			now := time.Now()
			if !s.taskProjectCache.set(lookupCtx, job.key, seq, projects, now) {
				if lookupCtx.Err() != nil {
					return
				}
				if fresher, ok := s.taskProjectCache.get(job.key, now); ok {
					projects = fresher
				}
			}
			if lookupCtx.Err() != nil {
				return
			}
			if len(projects) > 0 {
				results.Lock()
				for _, file := range job.targets {
					file.Projects = mergeTaskProjects(file.Projects, projects)
				}
				results.Unlock()
			}
		})
	}
	group.Wait()
}

func (s *Server) enrichTaskPanelProjects(ctx context.Context, files []*memFile) {
	if ctx.Err() != nil {
		return
	}
	snapshots := s.sup.taskProjectSnapshots(files)
	if !s.taskProjectScan.TryLock() {
		s.applyCachedTaskProjects(snapshots)
		return
	}
	defer s.taskProjectScan.Unlock()
	s.collectTaskProjects(ctx, snapshots, false)
	if ctx.Err() != nil {
		return
	}

	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
	var toPersist []*TaskFollowup
	for _, snapshot := range snapshots {
		task := sp.st.TaskFollowups[snapshot.file.Name]
		if task == nil || !task.ClosedAt.IsZero() {
			continue
		}
		merged := mergeTaskProjects(task.Projects, snapshot.file.Projects)
		snapshot.file.Projects = merged
		if task.Version != snapshot.version || slices.Equal(task.Projects, merged) {
			continue
		}
		next := *task
		next.Projects = merged
		toPersist = append(toPersist, &next)
	}
	if len(toPersist) > 0 {
		if err := sp.persistTaskFollowupsSilentLocked(toPersist); err != nil {
			log.Printf("persist task project metadata: %v", err)
		}
	}
}

func (s *Server) captureClosingTaskProjects(ctx context.Context, update *TaskUpdate) {
	if update.Action != "close" || !validTaskPath(update.Path) {
		return
	}
	sp := s.sup
	file := readMemFile(filepath.Join(sp.memDir(), update.Path))
	if file == nil {
		file = readMemFile(filepath.Join(sp.memDir(), taskArchivePath(update.Path)))
	}
	if file == nil {
		file = &memFile{}
	}
	file.Name = update.Path
	snapshots := sp.taskProjectSnapshots([]*memFile{file})
	s.collectTaskProjects(ctx, snapshots, true)
	if len(snapshots) != 0 {
		update.projects = file.Projects
		update.projectVersion = snapshots[0].version
	}
}
