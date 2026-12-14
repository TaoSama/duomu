package collie

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
)

// A sheet's look in the reader: column widths, row heights, frozen rows and
// merges (+sheet-info), and each cell's fill, ink, weight, alignment,
// dropdown chips, @mentions and links (+cells-get). Both are optional: when
// they fail (or an older node refuses them) the reader shows the plain grid.
const (
	maxLarkStyledRows  = 200
	maxLarkStyledCells = 4200
	larkCellsInclude   = "style,data_validation"
	// Caps lark-cli's raw read; the projection below is far smaller, and
	// maxLarkStyledCells keeps it under maxLarkArtifactOutput.
	larkCellsMaxChars = "2000000"
	// The projections keep the lark-cli envelope and only what the reader draws.
	larkSheetInfoJQ = `{ok, identity, error, data: (.data | if . == null then null else {column_widths, row_heights, frozen_rows, frozen_columns, hidden_columns, hidden_rows, merged_cells} end)}`
	larkCellsJQ     = `{ok, identity, error, data: (.data | if . == null then null else {has_more, ranges: [.ranges[] | {actual_range, row_indices, col_indices, cells: [.cells[] | [.[] | (.cell_styles // {}) as $s | (.data_validation // {}) as $d | { bg: ($s.background_color | if . == "#ffffff" or . == "rgb(255, 255, 255)" then null else . end), fc: ($s.font_color | if . == "#000000" or . == "rgb(0, 0, 0)" then null else . end), b: (if $s.font_weight == "bold" then 1 else null end), it: (if $s.font_style == "italic" then 1 else null end), td: $s.text_decoration, ha: $s.horizontal_alignment, va: $s.vertical_alignment, dv: (if $d.type == "list" then [(.multiple_values // (if .value then [{value: .value}] else [] end))[] | .value as $v | [$v, (if $d.enable_highlight then (($d.items | index($v)) as $i | if $i == null then null else $d.highlight_colors[$i] end) else null end)]] else null end), rt: (if .rich_text then [.rich_text[] | select(.type == "mention" or .type == "link") | [.type, .text, (if .type == "link" then .link else null end)]] else null end) } | with_entries(select(.value != null))]]}]} end)}`
)

type larkSheetStyle struct {
	Layout json.RawMessage `json:"layout,omitempty"`
	Cells  json.RawMessage `json:"cells,omitempty"`
}

// styledRange is the first rows of the range the CSV covered, capped so the
// styled read stays small.
func styledRange(actual string, colCount int) string {
	from, to, ok := strings.Cut(actual, ":")
	if !ok {
		return ""
	}
	startCol, startRow := splitA1(from)
	endCol, endRow := splitA1(to)
	if startCol == "" || endCol == "" || startRow == 0 || endRow < startRow {
		return ""
	}
	rows := maxLarkStyledRows
	if colCount > 0 && maxLarkStyledCells/colCount < rows {
		rows = max(1, maxLarkStyledCells/colCount)
	}
	endRow = min(endRow, startRow+rows-1)
	return fmt.Sprintf("%s%d:%s%d", startCol, startRow, endCol, endRow)
}

func splitA1(cell string) (string, int) {
	i := 0
	for i < len(cell) && (cell[i] >= 'A' && cell[i] <= 'Z' || cell[i] >= 'a' && cell[i] <= 'z') {
		i++
	}
	n := 0
	for _, ch := range cell[i:] {
		if ch < '0' || ch > '9' {
			return "", 0
		}
		n = n*10 + int(ch-'0')
	}
	return strings.ToUpper(cell[:i]), n
}

// readLarkSheetStyle reads the layout and the cell look side by side.
func (s *Server) readLarkSheetStyle(ctx context.Context, sheetURL, sheetID, actualRange string, colCount int) *larkSheetStyle {
	style := &larkSheetStyle{}
	var wg sync.WaitGroup
	read := func(dst *json.RawMessage, what string, args ...string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, err := s.larkArtifactCommand(ctx, args...)
			if err != nil {
				log.Printf("lark reader: sheet %s: %v", what, err)
				return
			}
			*dst = data
		}()
	}
	read(&style.Layout, "layout", "sheets", "+sheet-info", "--url", sheetURL, "--sheet-id", sheetID, "--jq", larkSheetInfoJQ)
	if cellRange := styledRange(actualRange, colCount); cellRange != "" {
		read(&style.Cells, "cell styles", "sheets", "+cells-get", "--url", sheetURL, "--sheet-id", sheetID,
			"--range", cellRange, "--include", larkCellsInclude, "--max-chars", larkCellsMaxChars, "--jq", larkCellsJQ)
	}
	wg.Wait()
	if style.Layout == nil && style.Cells == nil {
		return nil
	}
	return style
}

// addLarkSheetStyle adds the look of a sheet the reader opened directly.
// Sheets embedded in a document keep the plain grid so reading a document
// stays a handful of calls.
func (s *Server) addLarkSheetStyle(ctx context.Context, sheetURL string, result larkArtifactReadResult, err error) (larkArtifactReadResult, error) {
	if err == nil {
		result.SheetStyle = s.readLarkSheetStyle(ctx, sheetURL, result.Location.SheetID, result.Location.ActualRange, len(result.ColIndices))
	}
	return result, err
}
