package duomu

const (
	turnSummaryTools = 240
	turnSummaryFiles = 120
	turnSummaryBytes = 24 << 10
	turnSummaryParts = 240
)

type turnFilePart struct {
	Step    int      `json:"step"`
	Name    string   `json:"name"`
	Lines   []string `json:"lines,omitempty"`
	Partial bool     `json:"partial,omitempty"`
}

type turnFileSummary struct {
	Path    string         `json:"path"`
	Added   int            `json:"added"`
	Removed int            `json:"removed"`
	Unknown bool           `json:"unknown,omitempty"`
	Parts   []turnFilePart `json:"parts"`
}

type turnSummary struct {
	Files   []*turnFileSummary `json:"files,omitempty"`
	Partial bool               `json:"partial,omitempty"`
}

func (t *transcript) rememberTurnTool(m *Message) {
	t.turnStep++
	m.ToolStep = t.turnStep
	if len(t.turnTools) < turnSummaryTools {
		t.turnTools = append(t.turnTools, m)
	}
}

func (t *transcript) clearTurnTools() {
	t.turnStep = 0
	clear(t.turnTools)
	t.turnTools = t.turnTools[:0]
}

// Retain a bounded receipt alongside the answer so a long turn keeps its
// recorded edits even when some tool rows are on earlier transcript pages.
func (t *transcript) completedTurnFiles() *turnSummary {
	defer t.clearTurnTools()
	var summary turnSummary
	index := make(map[string]*turnFileSummary)
	bytes := 0
	parts := 0
	for _, tool := range t.turnTools {
		for _, edit := range tool.ToolFiles {
			file := index[edit.Path]
			if file == nil {
				if len(index) >= turnSummaryFiles {
					summary.Partial = true
					continue
				}
				file = &turnFileSummary{Path: edit.Path}
				index[edit.Path] = file
				summary.Files = append(summary.Files, file)
			}
			file.Added += edit.Added
			file.Removed += edit.Removed
			file.Unknown = file.Unknown || edit.Unknown
			if parts >= turnSummaryParts {
				summary.Partial = true
				continue
			}
			part := turnFilePart{Step: tool.ToolStep, Name: tool.Name, Partial: edit.Partial}
			for i, line := range edit.Lines {
				if bytes+len(line)+1 > turnSummaryBytes {
					part.Partial = true
					break
				}
				bytes += len(line) + 1
				part.Lines = edit.Lines[: i+1 : i+1]
			}
			file.Parts = append(file.Parts, part)
			parts++
		}
	}
	if len(summary.Files) == 0 {
		return nil
	}
	summary.Partial = summary.Partial || t.turnStep > len(t.turnTools) || (t.began > 0 && !t.wbBoundary)
	return &summary
}
