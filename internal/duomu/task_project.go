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

const taskProjectLookupTime = 1500 * time.Millisecond

const taskOutcomeDone = "done"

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

func (s *Server) collectTaskProjects(ctx context.Context, snapshots []taskProjectSnapshot) {
	ctx, cancel := context.WithTimeout(ctx, taskProjectLookupTime)
	defer cancel()
	var group sync.WaitGroup
	parallel := make(chan struct{}, 8)
	var results sync.Mutex
	for _, snapshot := range snapshots {
		for _, source := range snapshot.sources {
			worker := source.worker
			req := worker.request(source.cursor)
			lookupRoot := source.root == nil && worker.Cwd != ""
			collectEdits := req.Cursor != nil && worker.Session != "" && worker.Cwd != ""
			if !lookupRoot && !collectEdits {
				continue
			}
			group.Go(func() {
				select {
				case parallel <- struct{}{}:
					defer func() { <-parallel }()
				case <-ctx.Done():
					return
				}
				var projects []taskProject
				if collectEdits {
					edits, err := s.taskProjectsOn(ctx, worker.Machine, taskProjectsRequest{
						Cwd: req.Cwd, Session: req.Session, Kind: req.Kind, Cursor: req.Cursor,
					})
					if err == nil {
						projects = edits
					}
				}
				if lookupRoot {
					if project := s.lookupWorkerProject(ctx, worker.Machine, worker.Cwd); project != nil {
						projects = append(projects, *project)
					}
				}
				if len(projects) > 0 {
					results.Lock()
					snapshot.file.Projects = mergeTaskProjects(snapshot.file.Projects, projects)
					results.Unlock()
				}
			})
		}
	}
	group.Wait()
}

func (s *Server) enrichTaskPanelProjects(ctx context.Context, files []*memFile) {
	snapshots := s.sup.taskProjectSnapshots(files)
	if !s.taskProjectScan.TryLock() {
		return
	}
	defer s.taskProjectScan.Unlock()
	s.collectTaskProjects(ctx, snapshots)

	sp := s.sup
	sp.mu.Lock()
	defer sp.mu.Unlock()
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
		if err := sp.saveTaskLocked(&next, nil, nil, nil); err != nil {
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
	s.collectTaskProjects(ctx, snapshots)
	if len(snapshots) != 0 {
		update.projects = file.Projects
		update.projectVersion = snapshots[0].version
	}
}
