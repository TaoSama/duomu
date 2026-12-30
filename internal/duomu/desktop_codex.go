package duomu

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// codexStateDB is the newest of the App's state databases (its number goes up with its schema).
func (s *Server) codexStateDB() string {
	paths, _ := filepath.Glob(filepath.Join(s.codexHome(), "state_*.sqlite"))
	return newestCodexStateDB(paths)
}

func newestCodexStateDB(paths []string) string {
	best, bestN := "", -1
	for _, p := range paths {
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "state_"), ".sqlite"))
		if err == nil && n > bestN {
			best, bestN = p, n
		}
	}
	return best
}

func (s *Server) codexAppRows() []desktopRow {
	path := s.codexStateDB()
	if path == "" {
		return nil
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return nil
	}
	defer db.Close()
	automation := map[string]bool{}
	for _, id := range s.codexAutomationThreads() {
		automation[id] = true
	}
	sectionCol := "''"
	var hasSection, hasProject int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE name = 'thread_section_id'),
		count(*) FILTER (WHERE name = 'project_id') FROM pragma_table_info('threads')`).Scan(&hasSection, &hasProject); err == nil && hasSection > 0 {
		sectionCol = "COALESCE(thread_section_id, '')"
	}
	projectCol := "''"
	var rootsByProject map[string][]string
	if hasProject > 0 {
		projectCol = "COALESCE(project_id, '')"
		rootsByProject = codexProjectRoots(db)
	}
	// No LIMIT: Duomu's own workers are told apart in Go below, and they
	// mustn't take the places of the App's threads; nor may the newer
	// threads push out an automation's or a pinned thread.
	q := `SELECT id, COALESCE(NULLIF(name,''), NULLIF(title,''), first_user_message), COALESCE(first_user_message, ''), cwd, rollout_path,
		COALESCE(created_at_ms, created_at*1000), COALESCE(updated_at_ms, updated_at*1000), COALESCE(originator, ''), ` + sectionCol + `, COALESCE(source, ''), ` + projectCol + `
		FROM threads WHERE archived = 0 AND source IN ('vscode', 'cli') ORDER BY updated_at DESC`
	res, err := db.Query(q)
	if err != nil {
		return nil
	}
	defer res.Close()
	var rows []desktopRow
	kept := 0
	for res.Next() {
		var id, title, first, cwd, rollout, originator, sectionID, source, projectID string
		var created, updated int64
		if res.Scan(&id, &title, &first, &cwd, &rollout, &created, &updated, &originator, &sectionID, &source, &projectID) != nil {
			continue
		}
		// A Duomu worker's thread, named by Codex after its task: listed
		// as Duomu's, not as the App's.
		if collieSession(first) || strings.TrimSpace(title) == "" {
			continue
		}
		scheduled := automation[id]
		pinned := sectionID == codexPinnedSectionID
		if !scheduled && !pinned {
			if kept == codexMax {
				continue
			}
			kept++
		}
		app, surface := codexClient(originator, cwd), codexSurface(originator)
		if source == "cli" {
			app, surface = "codex", surfaceCLI
		}
		d := desktopRow{id: "cx-" + id, kind: "codex", app: app, surface: surface, session: id, title: messageTitle(title), cwd: cwd, created: time.UnixMilli(created), updated: time.UnixMilli(updated), scheduled: scheduled, pinned: pinned}
		if roots := rootsByProject[projectID]; projectID != "" && len(roots) > 0 {
			// Keep the working directory's group if it belongs to any root.
			if !slices.ContainsFunc(roots, func(root string) bool {
				rel, err := filepath.Rel(root, cwd)
				return err == nil && filepath.IsLocal(rel)
			}) {
				d.projectDir = roots[0]
			}
		}
		if p := codexRollout(rollout); p != "" {
			d.path, d.format = p, "codex"
			d.running = codexTurnRunning(p)
		}
		rows = append(rows, d)
	}
	return rows
}

func codexProjectRoots(db *sql.DB) map[string][]string {
	var hasRoots int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'project_roots'`).Scan(&hasRoots); err != nil || hasRoots == 0 {
		return nil
	}
	rows, err := db.Query(`SELECT project_id, path FROM project_roots ORDER BY project_id, position`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	roots := map[string][]string{}
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			return nil
		}
		roots[id] = append(roots[id], path)
	}
	if err := rows.Err(); err != nil {
		return nil
	}
	return roots
}

// codexAutomationThreads: the threads the App's active automations write to,
// <CODEX_HOME>/automations/<id>/automation.toml's target_thread_id. However far
// down the list its thread is, it belongs there.
func (s *Server) codexAutomationThreads() []string {
	paths, _ := filepath.Glob(filepath.Join(s.codexHome(), "automations", "*", "automation.toml"))
	var ids []string
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var status, thread string
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "[") {
				break // the top-level keys end at the first table
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "status":
				status = tomlString(v)
			case "target_thread_id":
				thread = tomlString(v)
			}
		}
		if status == "ACTIVE" && thread != "" {
			ids = append(ids, thread)
		}
	}
	return ids
}

// codexTurnRunning: the rollout's last turn has started and not ended. A turn
// silent for 20 minutes is taken as over (the App may have died mid-turn).
// A long turn's start can sit megabytes back, so read backwards a chunk at a
// time until a start or an end turns up.
const codexRunningAge = 20 * time.Minute

func codexTurnRunning(path string) bool {
	return codexTurnRunningWithAge(path, codexRunningAge)
}

// A live CLI process keeps an open turn authoritative even when a long tool
// call leaves the rollout untouched past the desktop dead-app age gate.
func codexLiveTurnRunning(path string) bool {
	return codexTurnRunningWithAge(path, 0)
}

func codexTurnRunningWithAge(path string, maxSilent time.Duration) bool {
	if compressedCodex(path, "codex") {
		if maxSilent == 0 {
			return codexSummary(path).turnOpen
		}
		fi, err := os.Stat(path)
		return err == nil && time.Since(fi.ModTime()) <= maxSilent && codexSummary(path).running
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || maxSilent > 0 && time.Since(fi.ModTime()) > maxSilent {
		return false
	}
	return lastTurnOpen(f, fi.Size())
}

const (
	codexTurnStartedMark  = `"type":"task_started"`
	codexTurnCompleteMark = `"type":"task_complete"`
	codexTurnAbortedMark  = `"type":"turn_aborted"`
	codexTurnErrorMark    = `"type":"event_msg","payload":{"type":"error"`
)

func lastTurnOpen(r io.ReaderAt, size int64) bool {
	return lastCodexMark(r, size, codexTurnStartedMark, codexTurnCompleteMark, codexTurnAbortedMark) == codexTurnStartedMark
}

// lastCodexMark returns whichever of marks comes last in a rollout, or "".
func lastCodexMark(r io.ReaderAt, size int64, marks ...string) string {
	const chunk, overlap = 512 << 10, 64
	for end := size; end > 0; end -= chunk - overlap {
		off := max(end-chunk, 0)
		b := make([]byte, end-off)
		if _, err := r.ReadAt(b, off); err != nil && err != io.EOF {
			return ""
		}
		last, at := "", -1
		for _, mark := range marks {
			if i := bytes.LastIndex(b[at+1:], []byte(mark)); i >= 0 {
				last, at = mark, at+1+i
			}
		}
		if last != "" || off == 0 {
			return last
		}
	}
	return ""
}

func codexTurnMarkers(b []byte) (started, ended int) {
	started = bytes.LastIndex(b, []byte(codexTurnStartedMark))
	ended = max(bytes.LastIndex(b, []byte(codexTurnCompleteMark)), bytes.LastIndex(b, []byte(codexTurnAbortedMark)))
	return started, ended
}

// turnState is how the last turn in a log stands, as far as the log says.
type turnState string

const (
	turnUnmarked turnState = "" // finished, or a log that doesn't say
	turnRefused  turnState = "refused"
	turnOpen     turnState = "open"
	turnCut      turnState = "cut" // interrupted, failed, or silent too long: what it said is no answer
)

func codexTurnState(path string) turnState {
	if compressedCodex(path, "codex") {
		return turnUnmarked // archived
	}
	f, err := os.Open(path)
	if err != nil {
		return turnUnmarked
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return turnUnmarked
	}
	switch lastCodexMark(f, fi.Size(), codexTurnCompleteMark, codexTurnStartedMark, codexTurnAbortedMark, codexTurnErrorMark) {
	case codexTurnStartedMark:
		if time.Since(fi.ModTime()) <= codexRunningAge {
			return turnOpen
		}
		return turnCut
	case codexTurnAbortedMark, codexTurnErrorMark:
		return turnCut
	}
	return turnUnmarked
}

// The Codex App's local message bus: its windows ask each other to run a turn
// in a thread one of them owns; Duomu joins as one more client. Frames are a
// 4-byte little-endian length and a JSON object; each request carries the
// version the App expects for its method.
func (s *Server) codexAppSock() string { return filepath.Join(s.codexHome(), "ipc", "ipc.sock") }

func (s *Server) codexAppUp() bool {
	c, err := net.DialTimeout("unix", s.codexAppSock(), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

var codexAppVersions = map[string]int{"thread-owner-discovery": 1, "thread-follower-start-turn": 2, "thread-follower-steer-turn": 1}

type codexAppFrame struct {
	Type            string          `json:"type"`
	RequestID       string          `json:"requestId,omitempty"`
	Method          string          `json:"method,omitempty"`
	ResultType      string          `json:"resultType,omitempty"`
	Error           string          `json:"error,omitempty"`
	HandledByClient string          `json:"handledByClientId,omitempty"`
	Params          any             `json:"params,omitempty"`
	Version         int             `json:"version,omitempty"`
	TargetClientID  string          `json:"targetClientId,omitempty"`
	Response        any             `json:"response,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
}

type codexApp struct{ conn net.Conn }

func (c *codexApp) write(f codexAppFrame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	buf := make([]byte, 4+len(b))
	binary.LittleEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err = c.conn.Write(buf)
	return err
}

func (c *codexApp) read() (codexAppFrame, error) {
	var f codexAppFrame
	var head [4]byte
	if _, err := io.ReadFull(c.conn, head[:]); err != nil {
		return f, err
	}
	n := binary.LittleEndian.Uint32(head[:])
	if n == 0 || n > 64<<20 {
		return f, fmt.Errorf("Codex App 消息格式不对（%d 字节）", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(c.conn, b); err != nil {
		return f, err
	}
	return f, json.Unmarshal(b, &f)
}

// request sends one request and waits for its answer. When the bus asks
// whether Duomu handles someone else's request, it says no at once.
func (c *codexApp) request(method string, params any, target string) (codexAppFrame, error) {
	id := uuid4()
	if err := c.write(codexAppFrame{Type: "request", RequestID: id, Method: method, Params: params, Version: codexAppVersions[method], TargetClientID: target}); err != nil {
		return codexAppFrame{}, err
	}
	for {
		f, err := c.read()
		if err != nil {
			return f, err
		}
		switch f.Type {
		case "client-discovery-request":
			if err := c.write(codexAppFrame{Type: "client-discovery-response", RequestID: f.RequestID, Response: map[string]any{"canHandle": false}}); err != nil {
				return f, err
			}
		case "response":
			if f.RequestID != id {
				continue
			}
			if f.ResultType != "success" {
				return f, fmt.Errorf("Codex App %s: %s", method, f.Error)
			}
			return f, nil
		}
	}
}

var errCodexNotLoaded = errors.New("Codex App 没能打开这个对话：在电脑上的 Codex App 里点开它一次再发")

func (c *codexApp) owner(thread string) (string, error) {
	f, err := c.request("thread-owner-discovery", map[string]any{"hostId": "local", "conversationId": thread}, "")
	if err == nil && f.HandledByClient == "" {
		err = errCodexNotLoaded
	}
	return f.HandledByClient, err
}

// codexAppSend runs a turn in the App window that owns the thread. A thread
// the App has not loaded is opened in it first (the App comes forward).
func (s *Server) codexAppSend(ctx context.Context, thread, text, effort string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.codexAppSock())
	if err != nil {
		return errors.New("连不上电脑上的 Codex App：它可能没有打开")
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	c := &codexApp{conn: conn}
	if _, err := c.request("initialize", map[string]any{"clientType": "collie"}, ""); err != nil {
		return err
	}
	owner, err := c.owner(thread)
	if err != nil && exec.Command("open", "codex://threads/"+thread).Run() == nil {
		for deadline := time.Now().Add(30 * time.Second); err != nil && time.Now().Before(deadline) && ctx.Err() == nil; {
			time.Sleep(time.Second)
			owner, err = c.owner(thread)
		}
	}
	if err != nil {
		return errCodexNotLoaded
	}
	req := map[string]any{"threadId": thread, "clientUserMessageId": uuid4(), "input": []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}}
	if effort != "" {
		req["effort"] = effort
	}
	turn := map[string]any{
		"conversationId": thread,
		"turnStart": map[string]any{
			"request": req,
			"context": map[string]any{},
		},
	}
	_, err = c.request("thread-follower-start-turn", turn, owner)
	forgetDesktopRows()
	return err
}

// codexDaemonHas: Codex's shared background service has the thread loaded.
func (s *Server) codexDaemonHas(thread string) bool {
	ids, err := s.codexLoaded()
	return err == nil && ids[thread]
}

const appCodexRemote = "Codex App（远程）"

func isCodexApp(app string) bool { return app == appCodex || app == appCodexRemote }

// codexClient names what started a "vscode" thread: the Codex App, or another
// program driving Codex's app-server.
func codexClient(originator, cwd string) string {
	switch originator {
	case "", "Codex Desktop", "codex_work_desktop":
		if runtime.GOOS != "darwin" {
			return appCodexRemote // the App on another computer opened it here over SSH
		}
		return appCodex
	case "codex-tui", "codex_cli_rs":
		return "codex" // the CLI: named as herdr's CLI rows are
	}
	return originator + "（Codex）"
}

// codexSurface is the client a thread's originator names: the App (as
// codexClient counts it) or the command line; `codex exec` and other
// programs on the app-server say neither.
func codexSurface(originator string) string {
	switch {
	case isCodexApp(codexClient(originator, "")):
		return surfaceDesktop
	case originator == "codex-tui" || originator == "codex_cli_rs":
		return surfaceCLI
	}
	return ""
}
