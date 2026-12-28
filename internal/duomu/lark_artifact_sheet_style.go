package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// A sheet's look in the reader: column widths, row heights, frozen rows and
// merges (+sheet-info), each cell's fill, ink, weight, alignment, dropdown
// chips, @mentions, links and whether it has a note (+cells-get), and the
// range under the sheet's filter (+filter-list). All are optional: when they
// fail (or an older node refuses them) the reader shows the plain grid.
const (
	// Per-request chunk limits keep each lark-cli +cells-get call comfortably
	// below maxLarkArtifactOutput (pretty JSON) and larkCellsMaxChars (raw JSON).
	maxLarkStyledChunkRows  = 200
	maxLarkStyledChunkCells = 4200
	// Total bounds across chunked +cells-get requests for one sheet so large
	// sheets stay bounded in API calls, latency, and response size.
	maxLarkStyledChunks      = 24
	maxLarkStyledConcurrency = 4
	maxLarkStyledBytes       = 4 << 20
	larkCellsInclude         = "style,data_validation,comment"
	// Caps lark-cli's raw read; the projection below is far smaller, and
	// maxLarkStyledChunkCells keeps each call under maxLarkArtifactOutput.
	larkCellsMaxChars = "2000000"
	// The projections keep the lark-cli envelope and only what the reader draws.
	larkSheetInfoJQ = `{ok, identity, error, data: (.data | if . == null then null else {column_widths, row_heights, frozen_rows, frozen_columns, hidden_columns, hidden_rows, merged_cells} end)}`
	larkCellsJQ     = `{ok, identity, error, data: (.data | if . == null then null else {has_more, ranges: [.ranges[] | {actual_range, row_indices, col_indices, cells: [.cells[] | [.[] | (.cell_styles // {}) as $s | (.data_validation // {}) as $d | { bg: ($s.background_color | if . == "#ffffff" or . == "rgb(255, 255, 255)" then null else . end), fc: ($s.font_color | if . == "#000000" or . == "rgb(0, 0, 0)" then null else . end), b: (if $s.font_weight == "bold" then 1 else null end), it: (if $s.font_style == "italic" then 1 else null end), td: $s.text_decoration, ha: $s.horizontal_alignment, va: $s.vertical_alignment, dv: (if $d.type == "list" then [(.multiple_values // (if .value then [{value: .value}] else [] end))[] | .value as $v | [$v, (if $d.enable_highlight then (($d.items | index($v)) as $i | if $i == null then null else $d.highlight_colors[$i] end) else null end)]] else null end), nt: (if .note then 1 else null end), rt: (if .rich_text then [.rich_text[] | select(.type == "mention" or .type == "link") | [.type, .text, (if .type == "link" then .link else null end)]] else null end) } | with_entries(select(.value != null))]]}]} end)}`
)

type larkSheetStyle struct {
	Layout json.RawMessage `json:"layout,omitempty"`
	Cells  json.RawMessage `json:"cells,omitempty"`
	Filter string          `json:"filter,omitempty"` // A1 range with filter buttons on its first row
}

type larkRowRange struct {
	startCol, endCol string
	startRow, endRow int
}

func (r larkRowRange) String() string {
	return fmt.Sprintf("%s%d:%s%d", r.startCol, r.startRow, r.endCol, r.endRow)
}

type larkStyledCellsRange struct {
	ActualRange string          `json:"actual_range,omitempty"`
	RowIndices  []int           `json:"row_indices,omitempty"`
	ColIndices  []string        `json:"col_indices,omitempty"`
	Cells       json.RawMessage `json:"cells,omitempty"`
}

type larkStyledCellsPayload struct {
	HasMore bool                   `json:"has_more"`
	Ranges  []larkStyledCellsRange `json:"ranges"`
}

type larkStyledChunkResult struct {
	ranges  []larkStyledCellsRange
	hasMore bool
	ok      bool
}

// larkSheetFilter is the range of the sheet's own filter, "" when it has none.
func larkSheetFilter(data json.RawMessage, sheetID string) string {
	var out struct {
		Sheets []struct {
			SheetID string `json:"sheet_id"`
			Filters []struct {
				Details struct {
					Range string `json:"range"`
				} `json:"details"`
			} `json:"filters"`
		} `json:"sheets"`
	}
	if json.Unmarshal(data, &out) != nil {
		return ""
	}
	for _, sheet := range out.Sheets {
		if sheet.SheetID == sheetID && len(sheet.Filters) > 0 {
			if r := sheet.Filters[0].Details.Range; larkA1Range.MatchString(r) {
				return r
			}
		}
	}
	return ""
}

// styledRanges splits the range covered by CSV into bounded row chunks so each
// +cells-get call stays under maxLarkArtifactOutput while still covering sheets
// beyond 200 rows. When rowIndices is populated, empty gaps between sparse rows
// are skipped instead of wasting calls. The second return value reports whether
// the sheet exceeded maxLarkStyledChunks.
func styledRanges(actual string, colCount int, rowIndices []int) ([]larkRowRange, bool) {
	from, to, ok := strings.Cut(actual, ":")
	if !ok {
		return nil, false
	}
	startCol, startRow := splitA1(from)
	endCol, endRow := splitA1(to)
	startColNum, endColNum := larkColToNum(startCol), larkColToNum(endCol)
	if startColNum == 0 || endColNum < startColNum || startRow == 0 || endRow < startRow {
		return nil, false
	}
	cols := max(colCount, endColNum-startColNum+1)
	chunkRows := maxLarkStyledChunkRows
	if cols > 0 && maxLarkStyledChunkCells/cols < chunkRows {
		chunkRows = max(1, maxLarkStyledChunkCells/cols)
	}
	var rows []int
	for _, row := range rowIndices {
		if row >= startRow && row <= endRow {
			rows = append(rows, row)
		}
	}
	if len(rows) > 0 {
		slices.Sort(rows)
		rows = slices.Compact(rows)
		var spans []larkRowRange
		spanStart, spanEnd := rows[0], rows[0]
		for _, row := range rows[1:] {
			if row-spanStart+1 <= chunkRows {
				spanEnd = row
				continue
			}
			spans = append(spans, larkRowRange{startCol, endCol, spanStart, spanEnd})
			if len(spans) >= maxLarkStyledChunks {
				return spans, true
			}
			spanStart, spanEnd = row, row
		}
		spans = append(spans, larkRowRange{startCol, endCol, spanStart, spanEnd})
		return spans, false
	}
	var spans []larkRowRange
	for r := startRow; r <= endRow; r += chunkRows {
		if len(spans) >= maxLarkStyledChunks {
			return spans, true
		}
		spans = append(spans, larkRowRange{startCol, endCol, r, min(endRow, r+chunkRows-1)})
	}
	return spans, false
}

var larkA1Range = regexp.MustCompile(`^[A-Z]{1,3}[0-9]{1,7}:[A-Z]{1,3}[0-9]{1,7}$`)

func larkColToNum(col string) int {
	n := 0
	for i := 0; i < len(col); i++ {
		ch := col[i]
		if ch >= 'a' && ch <= 'z' {
			ch -= 'a' - 'A'
		}
		if ch < 'A' || ch > 'Z' {
			return 0
		}
		n = n*26 + int(ch-'A'+1)
	}
	return n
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

func compactJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(raw) / 2)
	if json.Compact(&buf, raw) != nil {
		return raw
	}
	return buf.Bytes()
}

func lastStyledRow(ranges []larkStyledCellsRange) int {
	last := 0
	for _, r := range ranges {
		for _, row := range r.RowIndices {
			if row > last {
				last = row
			}
		}
		if r.ActualRange != "" {
			cell := r.ActualRange
			if _, to, ok := strings.Cut(cell, ":"); ok {
				cell = to
			}
			if _, endRow := splitA1(cell); endRow > last {
				last = endRow
			}
		}
	}
	return last
}

func (s *Server) readLarkSheetCellsChunk(ctx context.Context, sheetURL, sheetID string, span larkRowRange, takeBudget func() bool) larkStyledChunkResult {
	var res larkStyledChunkResult
	pending := []larkRowRange{span}
	for len(pending) > 0 {
		if ctx.Err() != nil {
			res.hasMore = true
			break
		}
		cur := pending[0]
		pending = pending[1:]
		if !takeBudget() {
			res.hasMore = true
			break
		}
		data, err := s.larkArtifactCommand(ctx, "sheets", "+cells-get", "--url", sheetURL, "--sheet-id", sheetID,
			"--range", cur.String(), "--include", larkCellsInclude, "--max-chars", larkCellsMaxChars, "--jq", larkCellsJQ)
		if err != nil {
			var readErr *larkArtifactReadError
			if errors.As(err, &readErr) && readErr.status == http.StatusRequestEntityTooLarge && cur.endRow > cur.startRow {
				mid := cur.startRow + (cur.endRow-cur.startRow)/2
				left := larkRowRange{cur.startCol, cur.endCol, cur.startRow, mid}
				right := larkRowRange{cur.startCol, cur.endCol, mid + 1, cur.endRow}
				pending = append([]larkRowRange{left, right}, pending...)
				continue
			}
			log.Printf("lark reader: sheet cell styles (%s): %v", cur.String(), err)
			res.hasMore = true
			continue
		}
		var payload larkStyledCellsPayload
		if err := json.Unmarshal(data, &payload); err != nil {
			log.Printf("lark reader: sheet cell styles (%s): %v", cur.String(), err)
			res.hasMore = true
			continue
		}
		res.ok = true
		for i := range payload.Ranges {
			payload.Ranges[i].Cells = compactJSON(payload.Ranges[i].Cells)
		}
		res.ranges = append(res.ranges, payload.Ranges...)
		if payload.HasMore {
			if last := lastStyledRow(payload.Ranges); last >= cur.startRow && last < cur.endRow {
				next := larkRowRange{cur.startCol, cur.endCol, last + 1, cur.endRow}
				pending = append([]larkRowRange{next}, pending...)
			} else {
				res.hasMore = true
			}
		}
	}
	return res
}

const (
	larkStyledCellsPrefixFalse = `{"has_more":false,"ranges":[`
	larkStyledCellsPrefixTrue  = `{"has_more":true,"ranges":[`
	larkStyledCellsSuffix      = `]}`
)

func mergeLarkStyledCells(results []larkStyledChunkResult, capped bool, maxBytes int) json.RawMessage {
	anyOK := false
	hasMore := capped
	for _, res := range results {
		if res.ok {
			anyOK = true
		}
		if res.hasMore {
			hasMore = true
		}
	}
	if !anyOK {
		return nil
	}
	encoded := make([][]byte, 0, len(results))
	itemsBytes := 0
merge:
	for _, res := range results {
		for _, r := range res.ranges {
			item, err := json.Marshal(r)
			if err != nil {
				log.Printf("lark reader: marshal sheet cell styles: %v", err)
				hasMore = true
				continue
			}
			sep := 0
			if len(encoded) > 0 {
				sep = 1
			}
			wrapperLen := len(larkStyledCellsPrefixFalse) + len(larkStyledCellsSuffix)
			if hasMore {
				wrapperLen = len(larkStyledCellsPrefixTrue) + len(larkStyledCellsSuffix)
			}
			if maxBytes > 0 && wrapperLen+itemsBytes+sep+len(item) > maxBytes {
				hasMore = true
				break merge
			}
			encoded = append(encoded, item)
			itemsBytes += sep + len(item)
		}
	}
	prefix := larkStyledCellsPrefixFalse
	if hasMore {
		prefix = larkStyledCellsPrefixTrue
	}
	totalLen := len(prefix) + itemsBytes + len(larkStyledCellsSuffix)
	if maxBytes > 0 && totalLen > maxBytes {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(totalLen)
	buf.WriteString(prefix)
	for i, item := range encoded {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(item)
	}
	buf.WriteString(larkStyledCellsSuffix)
	return buf.Bytes()
}

func (s *Server) readLarkSheetCells(ctx context.Context, sheetURL, sheetID, actualRange string, colCount int, rowIndices []int) json.RawMessage {
	spans, capped := styledRanges(actualRange, colCount, rowIndices)
	if len(spans) == 0 {
		return nil
	}
	results := make([]larkStyledChunkResult, len(spans))
	var calls atomic.Int32
	takeBudget := func() bool {
		for {
			cur := calls.Load()
			if cur >= maxLarkStyledChunks {
				return false
			}
			if calls.CompareAndSwap(cur, cur+1) {
				return true
			}
		}
	}
	jobs := make(chan int, len(spans))
	for i := range spans {
		jobs <- i
	}
	close(jobs)
	workers := min(len(spans), maxLarkStyledConcurrency)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = s.readLarkSheetCellsChunk(ctx, sheetURL, sheetID, spans[i], takeBudget)
			}
		}()
	}
	wg.Wait()
	return mergeLarkStyledCells(results, capped, maxLarkStyledBytes)
}

// readLarkSheetStyle reads the layout and the cell look side by side.
func (s *Server) readLarkSheetStyle(ctx context.Context, sheetURL, sheetID, actualRange string, colCount int, rowIndices []int) *larkSheetStyle {
	style := &larkSheetStyle{}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		data, err := s.larkArtifactCommand(ctx, "sheets", "+filter-list", "--url", sheetURL, "--sheet-id", sheetID)
		if err != nil {
			log.Printf("lark reader: sheet filter: %v", err)
			return
		}
		style.Filter = larkSheetFilter(data, sheetID)
	}()
	go func() {
		defer wg.Done()
		data, err := s.larkArtifactCommand(ctx, "sheets", "+sheet-info", "--url", sheetURL, "--sheet-id", sheetID, "--jq", larkSheetInfoJQ)
		if err != nil {
			log.Printf("lark reader: sheet layout: %v", err)
			return
		}
		style.Layout = data
	}()
	go func() {
		defer wg.Done()
		style.Cells = s.readLarkSheetCells(ctx, sheetURL, sheetID, actualRange, colCount, rowIndices)
	}()
	wg.Wait()
	if style.Layout == nil && style.Cells == nil && style.Filter == "" {
		return nil
	}
	return style
}

// addLarkSheetStyle keeps the plain grid if optional formatting is unavailable.
func (s *Server) addLarkSheetStyle(ctx context.Context, sheetURL string, result larkArtifactReadResult, err error) (larkArtifactReadResult, error) {
	if err == nil {
		result.SheetStyle = s.readLarkSheetStyle(ctx, sheetURL, result.Location.SheetID, result.Location.ActualRange, len(result.ColIndices), result.RowIndices)
	}
	return result, err
}
