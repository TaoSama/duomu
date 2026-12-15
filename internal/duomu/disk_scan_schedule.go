package duomu

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
)

// Dispatch one job per category in rotation. Each direct child of home is
// independent of the named roots, which are excluded during traversal.
func (s *diskScanScope) schedule(ctx context.Context, home string, roots []diskRoot, jobs chan<- diskJob, updates chan<- diskUpdate) {
	var named [len(diskCategories)][]string
	for _, root := range roots {
		if root.path != home && s.mounts.volume(root.path) == s.mounts.homeMount {
			category := slices.Index(diskCategories[:], root.category)
			if category >= 0 {
				named[category] = append(named[category], root.path)
			}
		}
	}
	send := func(job diskJob) bool {
		select {
		case jobs <- job:
			return true
		case <-ctx.Done():
			return false
		}
	}
	// Roots that stalled a walk before, usually on a privacy prompt nobody
	// answered, go last so they hold back only their own results.
	var deferred []diskJob
	dispatch := func(job diskJob) bool {
		if diskPathDeferred(job.path) {
			deferred = append(deferred, job)
			return true
		}
		return send(job)
	}
	defer func() {
		for _, job := range deferred {
			if !send(job) {
				return
			}
		}
	}()
	homePending := s.roots[home]
	var names []string
	for ctx.Err() == nil {
		scheduled := false
		for category, queue := range named {
			if len(queue) > 0 {
				named[category] = queue[1:]
				if !dispatch(diskJob{path: queue[0], category: category}) {
					return
				}
				scheduled = true
			}
		}
		if homePending && len(names) == 0 {
			var err error
			names, err = s.dir.Readdirnames(diskReadBatch)
			if err != nil {
				homePending = false
				if !errors.Is(err, io.EOF) {
					counts := diskReport{}
					counts.skip(home, err, false)
					updates <- diskUpdate{worker: -1, counts: counts, done: true}
				}
			}
		}
		if len(names) > 0 {
			name := names[0]
			names = names[1:]
			path := filepath.Join(home, name)
			if !s.roots[path] && !s.mounts.contains(path) && !dispatch(diskJob{path: path, homeChild: true}) {
				return
			}
		} else if !scheduled && !homePending {
			return
		}
	}
}
