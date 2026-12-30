package duomu

import "context"

func (sp *Super) workspaceHasSinglePane(ctx context.Context, workspaceID, paneID string) bool {
	if sp == nil || sp.s == nil || sp.s.herdr == nil || workspaceID == "" {
		return false
	}
	panes, err := sp.s.herdr.Panes(ctx)
	if err != nil {
		return false
	}
	count := 0
	foundTarget := false
	for _, p := range panes {
		if p.WorkspaceID == workspaceID {
			count++
			if p.ID == paneID {
				foundTarget = true
			}
		}
	}
	return count == 1 && foundTarget
}
