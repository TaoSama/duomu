package duomu

import (
	"encoding/json"
	"slices"
)

const (
	diskPreviewBytes    = 12 << 10
	diskPreviewRows     = 8
	diskPreviewChildren = 5
)

func diskProgressPreview(report diskReport, includeDirs bool) diskReport {
	groups := report.Groups
	report.Groups = slices.Clone(groups)
	for i := range report.Groups {
		report.Groups[i].Children = nil
	}
	report.Unreadable = nil
	if !includeDirs {
		return report
	}

	base, err := json.Marshal(diskScanFrame{Progress: &report})
	if err != nil || len(base)+1 >= diskPreviewBytes {
		report.Home = ""
		return report
	}
	left := diskPreviewBytes - len(base) - 1 // newline
	for i, group := range groups {
		shown := 0
		for _, node := range group.Children {
			if shown == diskPreviewRows {
				break
			}
			if !node.Dir || node.Path == "" || node.Bytes == 0 {
				continue
			}
			children := node.Children
			node.Children = nil
			if !keepDiskPreviewEntry(node, &left) {
				continue
			}
			for _, child := range children {
				if len(node.Children) == diskPreviewChildren {
					break
				}
				child.Children = nil
				if child.Path != "" && keepDiskPreviewEntry(child, &left) {
					node.Children = append(node.Children, child)
				}
			}
			report.Groups[i].Children = append(report.Groups[i].Children, node)
			shown++
		}
	}
	return report
}

func keepDiskPreviewEntry(entry diskEntry, left *int) bool {
	raw, err := json.Marshal(entry)
	// Leave room for the children key, brackets, and array separators.
	cost := len(raw) + len(`,"children":[]`) + 1
	if err != nil || cost > *left {
		return false
	}
	*left -= cost
	return true
}
