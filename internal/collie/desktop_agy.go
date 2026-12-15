package collie

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

func (s *Server) agyDesktopRows() []desktopRow {
	root := filepath.Join(s.home, ".gemini", "antigravity")
	path := filepath.Join(root, "conversation_summaries.db")
	// The App's index lists the CLI's conversations too. Without the App
	// (Linux), the CLI's own index lists them, all the CLI's.
	cliOnly := false
	if !isFile(path) {
		path, cliOnly = filepath.Join(s.agyCLIHome(), "conversation_summaries.db"), true
		if !isFile(path) {
			return nil
		}
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil
	}
	defer db.Close()
	// not_fully_idle: the turn is over but the agent will be back on its own
	// (it set a timer, or a command runs in the background).
	// source names the client that started a conversation: the app lists the
	// CLI's conversations too. Older indexes may lack the column.
	// No LIMIT: archived conversations (whichever index says so) are left
	// out below, and mustn't take the places of the others.
	// A conversation the app failed to create stays in the index with no
	// steps and a zero last_modified_time (0001-01-01). Older indexes may
	// lack step_count.
	hasColumn := func(name string) bool {
		var n int
		return db.QueryRow(`SELECT count(*) FROM pragma_table_info('conversation_summaries') WHERE name = ?`, name).Scan(&n) == nil && n > 0
	}
	source, steps, rawSummaryCol := "''", "", "NULL"
	if hasColumn("source") {
		source = "source"
	}
	if hasColumn("step_count") {
		steps = " AND step_count > 0"
	}
	if hasColumn("raw_summary") {
		rawSummaryCol = "raw_summary"
	}
	res, err := db.Query(`SELECT conversation_id, title, preview, workspace_uris, status, not_fully_idle, last_modified_time, last_user_input_time, ` + source + `, ` + rawSummaryCol + `
		FROM conversation_summaries WHERE nesting_depth = 0 AND killed = 0 AND last_modified_time > '0001-12-31'` + steps + `
		ORDER BY last_modified_time DESC`)
	if err != nil {
		return nil
	}
	defer res.Close()
	archived := s.archivedIDs()
	var agySched map[string]bool
	if !cliOnly {
		agySched = s.agyScheduledIDs()
	}
	var rows []desktopRow
	for res.Next() {
		var id, title, preview, uris, status, src string
		var notIdle bool
		var mod, input any
		var rawSummary []byte
		if res.Scan(&id, &title, &preview, &uris, &status, &notIdle, &mod, &input, &src, &rawSummary) != nil || archived[id] {
			continue
		}
		if agyRawSummaryPrintMode(rawSummary) && !s.headless.running(id) {
			continue
		}
		if len(rows) == desktopMax {
			break
		}
		if title == "" {
			title = preview
		}
		if collieSession(title) {
			continue
		}
		var ws []string
		json.Unmarshal([]byte(uris), &ws)
		cwd := ""
		if len(ws) > 0 {
			cwd = decodeWorkspaceURI(ws[0])
		}
		app, surface := appAgy, agySurface(src)
		if cliOnly {
			surface = surfaceCLI // the CLI leaves source empty in its own index
		}
		if surface == surfaceCLI {
			app = appAgyCLI
		}
		d := desktopRow{id: "ag-" + id, kind: "agy", app: app, surface: surface, session: id, title: messageTitle(title), cwd: cwd,
			created: sqlTime(input), updated: sqlTime(mod), running: status == "CASCADE_RUN_STATUS_RUNNING"}
		if surface != surfaceCLI {
			d.scheduled = agySched[id]
			d.pinned = agyPinned(root, id)
		}
		d.waiting = !d.running && notIdle
		// A conversation the CLI started keeps its log in the CLI's home.
		for _, r := range slices.Compact([]string{root, s.agyCLIHome()}) {
			if f := filepath.Join(r, "brain", id, agyTranscriptRelPath); isFile(f) {
				d.path, d.format = f, "agy"
				break
			}
		}
		// The CLI's own index can keep a row whose conversation is gone;
		// nothing would open or resume it.
		if cliOnly && d.path == "" {
			continue
		}
		// Antigravity stores an AI-generated summary in title, so inspect the
		// transcript's first user message to skip Collie-dispatched workers
		// before they take desktopMax slots.
		if d.path != "" && collieSession(firstUserLine(d.path, "agy")) {
			continue
		}
		rows = append(rows, d)
	}
	return rows
}

// sqlTime reads a datetime column, which the driver may hand back as a time or as text.
func sqlTime(v any) time.Time {
	switch t := v.(type) {
	case time.Time:
		return t
	case string:
		for _, layout := range []string{"2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05"} {
			if p, err := time.Parse(layout, t); err == nil {
				return p
			}
		}
	}
	return time.Time{}
}

// leadingTag is a block of context a tool put before the message itself
// as an XML-style tag.
var leadingTag = regexp.MustCompile(`(?s)^\s*<([A-Za-z][\w:-]*)[^>]*>.*?</([A-Za-z][\w:-]*)>`)

// messageTitle is a conversation's title as one short line, without the context
// blocks some tools put before the message.
var imageMark = regexp.MustCompile(`\[image(:[^\]\s]*)?\]\s*`)

func messageTitle(t string) string {
	t = imageMark.ReplaceAllString(t, "") // a picture says nothing as a title
	for i := 0; i < 4; i++ {
		m := leadingTag.FindStringSubmatchIndex(t)
		if m == nil || t[m[2]:m[3]] != t[m[4]:m[5]] {
			break
		}
		t = t[m[1]:]
	}
	return clip(oneLine(t), 80)
}

// agySurface is the client an Antigravity conversation's source names. Only
// the CLI's is known for sure; the app's own may come under several names.
func agySurface(source string) string {
	if source == "CORTEX_TRAJECTORY_SOURCE_CLI" {
		return surfaceCLI
	}
	return ""
}

// agyRawSummaryPrintMode reports whether an Antigravity conversation summary
// blob marks a non-interactive print-mode (`agy -p`) run: field 17 (trajectory
// metadata submessage) carries field 25 == 2 for print mode (1 for interactive).
func agyRawSummaryPrintMode(raw []byte) bool {
	meta, ok := protoBytesField(raw, 17)
	if !ok {
		return false
	}
	mode, ok := protoVarintField(meta, 25)
	return ok && mode == 2
}

func protoBytesField(b []byte, want uint64) ([]byte, bool) {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, false
		}
		b = b[n:]
		field, wire := tag>>3, tag&7
		if wire == 2 {
			ln, lnN := binary.Uvarint(b)
			if lnN <= 0 || ln > uint64(len(b)-lnN) {
				return nil, false
			}
			chunk := b[lnN : lnN+int(ln)]
			if field == want {
				return chunk, true
			}
			b = b[lnN+int(ln):]
			continue
		}
		rest, ok := skipProtoField(b, wire)
		if !ok {
			return nil, false
		}
		b = rest
	}
	return nil, false
}

func protoVarintField(b []byte, want uint64) (uint64, bool) {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			return 0, false
		}
		b = b[n:]
		field, wire := tag>>3, tag&7
		if wire == 0 {
			v, vn := binary.Uvarint(b)
			if vn <= 0 {
				return 0, false
			}
			if field == want {
				return v, true
			}
			b = b[vn:]
			continue
		}
		rest, ok := skipProtoField(b, wire)
		if !ok {
			return 0, false
		}
		b = rest
	}
	return 0, false
}

func skipProtoField(b []byte, wire uint64) ([]byte, bool) {
	switch wire {
	case 0:
		_, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, false
		}
		return b[n:], true
	case 1:
		if len(b) < 8 {
			return nil, false
		}
		return b[8:], true
	case 2:
		ln, n := binary.Uvarint(b)
		if n <= 0 || ln > uint64(len(b)-n) {
			return nil, false
		}
		return b[n+int(ln):], true
	case 5:
		if len(b) < 4 {
			return nil, false
		}
		return b[4:], true
	default:
		return nil, false
	}
}
