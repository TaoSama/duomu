package duomu

import (
	"slices"
	"time"
)

func (d *diskFolder) collect(entry diskEntry, private bool, depth int) {
	switch {
	case d.private || depth >= diskMapDepth:
		d.Bytes += entry.Bytes
	case private:
		d.Bytes += entry.Bytes
		d.privateBytes += entry.Bytes
	default:
		d.add(entry)
	}
}

type diskAggregate struct {
	report   diskReport
	personal diskFolder
	groups   [len(diskCategories)]diskGroup
	active   [diskScanJobs]diskUpdate
}

func (a *diskAggregate) accept(update diskUpdate) {
	if !update.done {
		a.active[update.worker] = update
		return
	}
	if update.worker >= 0 {
		a.active[update.worker] = diskUpdate{}
	}
	a.add(update)
}

func (a *diskAggregate) add(update diskUpdate) {
	a.report.merge(update.counts)
	entry := update.entry
	if update.job.homeChild {
		a.personal.collect(entry, entry.Path == "", 0)
	} else if entry.Bytes > 0 {
		group := &a.groups[update.job.category]
		group.Bytes += entry.Bytes
		group.Children = append(group.Children, entry)
	}
}

func (r *diskReport) merge(counts diskReport) {
	r.Files += counts.Files
	r.Skipped += counts.Skipped
	r.InodeLimit = r.InodeLimit || counts.InodeLimit
	room := diskErrorPaths - len(r.Unreadable)
	r.Unreadable = append(r.Unreadable, counts.Unreadable[:min(room, len(counts.Unreadable))]...)
}

func (a diskAggregate) snapshot(final bool) diskReport {
	a.report.Unreadable = slices.Clone(a.report.Unreadable)
	if !final {
		a.personal.Children = slices.Clone(a.personal.Children)
		for i := range a.groups {
			a.groups[i].Children = slices.Clone(a.groups[i].Children)
		}
		for _, update := range a.active {
			a.add(update)
		}
	}
	out := a.report
	out.Elapsed = time.Since(out.At).Milliseconds()
	out.Groups = make([]diskGroup, 0, len(a.groups))
	personal := a.personal.entry()
	group := &a.groups[0]
	group.Bytes += personal.Bytes
	group.Children = append(group.Children, personal.Children...)
	if sum := diskChildrenBytes(group.Children); sum < group.Bytes {
		group.Children = append(group.Children, diskEntry{Name: "其他", Bytes: group.Bytes - sum})
	}
	for _, group := range a.groups {
		if group.Bytes > 0 {
			slices.SortFunc(group.Children, compareDiskEntries)
			out.Groups = append(out.Groups, group)
		}
	}
	limitDiskEntries(out.Groups)
	return out
}
