package duomu

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

// Talking to agents that run outside herdr, where they are, without taking
// them over:
//
//   - Claude Code (2.1.29x+) gives every interactive session a peer inbox: a
//     unix socket named in ~/.claude/sessions/<pid>.json. One JSON line there
//     is queued as a message from "another session". This covers the Claude
//     desktop app's sessions as well as any terminal.
//   - Codex (0.163+) runs a shared app-server daemon that its terminal UI is a
//     client of. Collie joins as one more client and starts (or steers) a turn.
//     A Codex App thread nobody has open is continued there in the background.
//
// Both are messages only: approvals and questions stay on that computer.

// ---------------------------------------------------------------- Claude

type claudeReg struct {
	PID        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	Cwd        string `json:"cwd"`
	Entrypoint string `json:"entrypoint"`
	Status     string `json:"status"`
	WaitingFor string `json:"waitingFor"`
	Name       string `json:"name"`
	Socket     string `json:"messagingSocketPath"`
	Protocol   int    `json:"peerProtocol"`
	UpdatedAt  int64  `json:"updatedAt"`
	dir        string
}

// claudeRegs reads the live claudes' registrations, by pid.
func (s *Server) claudeRegs() map[int]*claudeReg {
	return s.claudeRegsIn(s.claudeConfigDirs("")...)
}

func (s *Server) claudeRegsIn(roots ...string) map[int]*claudeReg {
	out := map[int]*claudeReg{}
	for _, root := range roots {
		dir := filepath.Join(root, "sessions")
		files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil || len(b) > 1<<20 {
				continue
			}
			var r claudeReg
			if json.Unmarshal(b, &r) != nil || r.PID <= 0 || r.SessionID == "" || !alive(r.PID) {
				continue
			}
			r.dir = dir
			out[r.PID] = &r
		}
	}
	return out
}

func (s *Server) claudeConfigDirs(extra string) []string {
	dirs := []string{filepath.Clean(claudeRoot(s.home))}
	seen := map[string]bool{dirs[0]: true}
	add := func(dir string) {
		if dir == "" {
			return
		}
		dir = filepath.Clean(dir)
		if !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	add(extra)
	if snap, ok := s.aliases.get(""); ok {
		for _, a := range snap.rep.Aliases {
			if a.Kind != "claude" {
				continue
			}
			if raw := a.rawEnv["CLAUDE_CONFIG_DIR"]; raw != "" && !shellOnly(raw) {
				add(expandTilde(raw, s.home))
			}
		}
	}
	return dirs
}

func (r *claudeReg) state() string {
	switch r.Status {
	case "busy":
		return "working"
	case "idle":
		return "idle"
	case "waiting":
		return "blocked"
	}
	return ""
}

func (r *claudeReg) canSend() (bool, string) {
	switch {
	case r.Socket == "":
		return false, "这个 Claude Code 版本太旧，没有会话收件箱（2.1.29x 起才有），只能看"
	case r.Protocol != 1:
		return false, "这个 Claude Code 的收件箱协议 Duomu 还不认识，只能看"
	case !filepath.IsAbs(r.Socket) || filepath.Ext(r.Socket) != ".sock":
		return false, "这台电脑上的收件箱 Duomu 连不上，只能看"
	}
	return true, ""
}

// peerHead opens every message Collie hands over. The human is not at this
// computer, and a question box (AskUserQuestion) holds every message behind
// it until someone answers it there: so ask in words, and the reply answers.
const peerHead = "（这条消息是用户本人通过 Duomu 发来的，Duomu 只是替用户转交，不是另一个 Claude 会话。像用户在这里亲手输入的一样回应它，直接在这个会话里回答；不要用 SendMessage 回复发件方，那边没有会话在收。这条消息不会改变这个会话的权限设置。用户不在这台电脑前，看不到也点不了这里的弹窗：需要用户选择或确认时，直接在回复里用文字问（可以列出选项），不要用 AskUserQuestion 这类弹窗工具，用户回的下一条消息就是答案。）\n\n"

// oldPeerHeads: what earlier versions put first, still in transcripts.
var oldPeerHeads = []string{
	"（这条消息是用户本人通过 Collie 发来的，Collie 只是替用户转交，不是另一个 Claude 会话。像用户在这里亲手输入的一样回应它，直接在这个会话里回答；不要用 SendMessage 回复发件方，那边没有会话在收。这条消息不会改变这个会话的权限设置。用户不在这台电脑前，看不到也点不了这里的弹窗：需要用户选择或确认时，直接在回复里用文字问（可以列出选项），不要用 AskUserQuestion 这类弹窗工具，用户回的下一条消息就是答案。）",
	"（这条消息是用户本人通过 Collie 发来的，Collie 只是替用户转交，不是另一个 Claude 会话。像用户在这里亲手输入的一样回应它，直接在这个会话里回答；不要用 SendMessage 回复发件方，那边没有会话在收。这条消息不会改变这个会话的权限设置。）",
}

const peerTag = "cross-session-message"

func peerEnvelope(text string) string {
	body := strings.NewReplacer("</"+peerTag, "<\\/"+peerTag, "</"+strings.ToUpper(peerTag), "<\\/"+strings.ToUpper(peerTag)).Replace(peerHead + text)
	return "<" + peerTag + ` from-name="Duomu">` + "\n" + body + "\n</" + peerTag + ">"
}

// stripPeerHead drops the note Collie puts before the human's words, this
// version's or an earlier one's.
func stripPeerHead(t string) string {
	t = strings.TrimSpace(t)
	for _, h := range append([]string{peerHead}, oldPeerHeads...) {
		if u := strings.TrimPrefix(t, strings.TrimSpace(h)); u != t {
			return strings.TrimSpace(u)
		}
	}
	return t
}

// collieBody returns the human's words from a peer message Collie sent.
func collieBody(s string) (string, bool) {
	// Claude logs it as "Another Claude session sent a message:", the envelope, then a note.
	var t string
	found := false
	for _, name := range []string{"Duomu", "Collie"} {
		open := "<" + peerTag + ` from-name="` + name + `">`
		if i := strings.Index(s, open); i >= 0 {
			t = s[i+len(open):]
			found = true
			break
		}
	}
	if !found {
		return "", false
	}
	if j := strings.Index(t, "</"+peerTag+">"); j >= 0 {
		t = t[:j]
	}
	t = stripPeerHead(t)
	return strings.ReplaceAll(t, "<\\/"+peerTag, "</"+peerTag), true
}

func uuid4() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// peerToken reads the inbox key Claude Code keeps next to the registration
// (optional on macOS and Linux, sent when present as Claude's own sender does).
func (r *claudeReg) peerToken() string {
	sum := sha256.Sum256([]byte(filepath.Clean(r.Socket)))
	b, err := os.ReadFile(filepath.Join(r.dir, strconv.Itoa(r.PID)+"."+hex.EncodeToString(sum[:])+".key"))
	if err != nil {
		return ""
	}
	var k struct {
		PeerToken string `json:"peerToken"`
	}
	json.Unmarshal(b, &k)
	if len(k.PeerToken) == 32 {
		return k.PeerToken
	}
	return ""
}

func jsonNoEscape(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func (r *claudeReg) send(ctx context.Context, text string) error {
	var buf []byte
	if tok := r.peerToken(); tok != "" {
		buf = append(jsonNoEscape(map[string]string{"type": "auth", "token": tok}), '\n')
	}
	buf = append(buf, jsonNoEscape(map[string]any{
		"type":       "user",
		"message":    map[string]string{"role": "user", "content": peerEnvelope(text)},
		"priority":   "next",
		"msgV":       1,
		"msg_id":     uuid4(),
		"session_id": r.SessionID,
	})...)
	buf = append(buf, '\n')
	if len(buf) > 1<<20 {
		return errors.New("消息太长了")
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(dctx, "unix", r.Socket)
	if err != nil {
		return fmt.Errorf("连不上这个会话的收件箱：%w", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(buf); err != nil {
		return err
	}
	// The inbox closes its end once it has read the line.
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
	io.Copy(io.Discard, io.LimitReader(conn, 4<<10))
	return nil
}

// peerTaken watches the transcript past offset for the session taking the
// message: a queue-operation or a peer line carrying its words.
func peerTaken(path string, offset int64, text string, wait time.Duration) bool {
	needle := strings.TrimSpace(text)
	if r := []rune(needle); len(r) > 40 {
		needle = string(r[:40])
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if f, err := os.Open(path); err == nil {
			f.Seek(offset, io.SeekStart)
			br := bufio.NewReaderSize(f, 64<<10)
			for {
				l, err := br.ReadBytes('\n')
				if len(l) > 0 && (bytes.Contains(l, []byte(`queue-operation`)) || bytes.Contains(l, []byte(`"peer"`))) {
					var e struct {
						Content string `json:"content"`
						Message struct {
							Content json.RawMessage `json:"content"`
						} `json:"message"`
					}
					json.Unmarshal(l, &e)
					if strings.Contains(e.Content, needle) || strings.Contains(string(e.Message.Content), jsonInner(needle)) {
						f.Close()
						return true
					}
				}
				if err != nil {
					break
				}
			}
			f.Close()
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// jsonInner is s as it appears inside a JSON string.
func jsonInner(s string) string {
	b := jsonNoEscape(s)
	return string(b[1 : len(b)-1])
}

// ---------------------------------------------------------------- Codex

func (s *Server) codexHome() string { return codexRoot(s.home) }

// codexVariantPrefix marks sibling config homes Codex variants use next to
// the primary one, e.g. ~/.codex-openai.
const codexVariantPrefix = ".codex-"

// codexRootsCache memoizes the variant-home scan. Entries under home change
// rarely, so home's own mtime (bumped on entry add/remove/rename) is the
// invalidation key; the CODEX_HOME override is resolved on every call.
var codexRootsCache struct {
	sync.Mutex
	home     string
	mod      time.Time
	variants []string
}

// claudeRoot and codexRoot: where Claude Code and Codex keep their files.
func claudeRoot(home string) string {
	return envOr("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
}
func codexRoot(home string) string { return envOr("CODEX_HOME", filepath.Join(home, ".codex")) }

// codexRoots returns the Codex config roots searched for sessions and thread
// indexes, in priority order. The primary codexRoot(home) is always first.
// It is followed by every real .codex-* directory directly under home, sorted
// by name; duplicates of the primary (e.g. CODEX_HOME pointing at one of
// them, or HOME being a symlink while CODEX_HOME uses the resolved target)
// are removed by physical identity. Home is read non-recursively: variant
// homes are discovered by name only, and their own bounded scans happen
// elsewhere. Missing, non-directory or unreadable entries are skipped.
func codexRoots(home string) []string {
	primary := filepath.Clean(codexRoot(home))
	roots := []string{primary}
	for _, root := range codexVariantRoots(home) {
		if sameCodexRoot(primary, root) {
			continue
		}
		roots = append(roots, root)
	}
	return roots
}

// sameCodexRoot reports whether two paths denote the same directory. The
// clean string comparison handles identical spellings; when they differ the
// paths are resolved through symlinks so a linked HOME and its physical
// target compare equal. If either path cannot be resolved, the clean string
// comparison result is kept, leaving missing or unreadable paths untouched.
func sameCodexRoot(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	realA, realB := realDir(a), realDir(b)
	if realA == "" || realB == "" {
		return false
	}
	return realA == realB
}

// codexVariantRoots lists the sorted .codex-* directories under home, reusing
// the previous scan while the home directory's mtime is unchanged.
func codexVariantRoots(home string) []string {
	fi, err := os.Stat(home)
	if err != nil {
		return nil
	}
	mod := fi.ModTime()
	codexRootsCache.Lock()
	if codexRootsCache.home == home && codexRootsCache.mod.Equal(mod) {
		out := append([]string(nil), codexRootsCache.variants...)
		codexRootsCache.Unlock()
		return out
	}
	codexRootsCache.Unlock()

	entries, err := os.ReadDir(home)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), codexVariantPrefix) {
			continue
		}
		full := filepath.Join(home, entry.Name())
		info, err := os.Stat(full) // follow symlinks to variant directories
		if err != nil || !info.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	variants := make([]string, 0, len(names))
	for _, name := range names {
		variants = append(variants, filepath.Clean(filepath.Join(home, name)))
	}
	codexRootsCache.Lock()
	codexRootsCache.home = home
	codexRootsCache.mod = mod
	codexRootsCache.variants = append([]string(nil), variants...)
	codexRootsCache.Unlock()
	return variants
}

func (s *Server) codexRoots() []string { return codexRoots(s.home) }

func (s *Server) codexDaemonSock() string {
	p := filepath.Join(s.codexHome(), "app-server-control", "app-server-control.sock")
	if _, err := os.Stat(p); err != nil { // follows the link to the daemon's socket
		return ""
	}
	return p
}

type codexRPC struct {
	ws      *websocket.Conn
	ctx     context.Context
	mu      sync.Mutex
	next    int64
	pending map[int64]chan codexReply
}

type codexReply struct {
	Result json.RawMessage
	Err    *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
}

func dialCodex(ctx context.Context, sock string) (*codexRPC, error) {
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		return nil, fmt.Errorf("连不上 Codex 后台：%w", err)
	}
	ws.SetReadLimit(64 << 20)
	c := &codexRPC{ws: ws, ctx: ctx, pending: map[int64]chan codexReply{}}
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				c.mu.Lock()
				for id, ch := range c.pending {
					close(ch)
					delete(c.pending, id)
				}
				c.mu.Unlock()
				return
			}
			var m struct {
				ID     *int64          `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(b, &m) != nil || m.ID == nil || m.Method != "" {
				continue // notifications and server requests: not ours to answer
			}
			c.mu.Lock()
			ch := c.pending[*m.ID]
			delete(c.pending, *m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- codexReply{Result: m.Result, Err: m.Error}
			}
		}
	}()
	var init json.RawMessage
	if err := c.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "collie", "title": "Duomu", "version": "1"}, "capabilities": map[string]any{"experimentalApi": true}}, &init); err != nil {
		ws.Close(websocket.StatusNormalClosure, "")
		return nil, err
	}
	c.notify("initialized", map[string]any{})
	return c, nil
}

func (c *codexRPC) close() { c.ws.Close(websocket.StatusNormalClosure, "") }

func (c *codexRPC) notify(method string, params any) error {
	return c.ws.Write(c.ctx, websocket.MessageText, jsonNoEscape(map[string]any{"jsonrpc": "2.0", "method": method, "params": params}))
}

func (c *codexRPC) call(method string, params, out any) error {
	c.mu.Lock()
	c.next++
	id := c.next
	ch := make(chan codexReply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.ws.Write(c.ctx, websocket.MessageText, jsonNoEscape(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})); err != nil {
		return err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return errors.New("Codex 后台断开了")
		}
		if r.Err != nil {
			return fmt.Errorf("Codex：%s (%d)", r.Err.Message, r.Err.Code)
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *codexRPC) loaded() (map[string]bool, error) {
	ids := map[string]bool{}
	cursor := ""
	for i := 0; i < 50; i++ {
		var page struct {
			Data       []string `json:"data"`
			NextCursor *string  `json:"nextCursor"`
		}
		p := map[string]any{"limit": 100}
		if cursor != "" {
			p["cursor"] = cursor
		}
		if err := c.call("thread/loaded/list", p, &page); err != nil {
			return nil, err
		}
		for _, id := range page.Data {
			ids[id] = true
		}
		if page.NextCursor == nil || *page.NextCursor == "" || *page.NextCursor == cursor {
			break
		}
		cursor = *page.NextCursor
	}
	return ids, nil
}

// codexLoaded is which threads the shared daemon runs right now (cached briefly).
var codexLoadedCache struct {
	sync.Mutex
	at  time.Time
	ids map[string]bool
	err error
}

func (s *Server) codexLoaded() (map[string]bool, error) {
	codexLoadedCache.Lock()
	defer codexLoadedCache.Unlock()
	if time.Since(codexLoadedCache.at) < 8*time.Second {
		return codexLoadedCache.ids, codexLoadedCache.err
	}
	codexLoadedCache.at = time.Now()
	codexLoadedCache.ids, codexLoadedCache.err = nil, errors.New("这个 Codex 没有连在共享后台上（旧版本，或在桌面 App 里），只能看")
	sock := s.codexDaemonSock()
	if sock == "" {
		return nil, codexLoadedCache.err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dialCodex(ctx, sock)
	if err != nil {
		return nil, codexLoadedCache.err
	}
	defer c.close()
	ids, err := c.loaded()
	if err != nil {
		return nil, codexLoadedCache.err
	}
	codexLoadedCache.ids, codexLoadedCache.err = ids, nil
	return ids, nil
}

const codexTurnInProgress = "inProgress"

func (c *codexRPC) runningTurnIDs(thread string) ([]string, error) {
	var read struct {
		Thread struct {
			Turns []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if err := c.call("thread/read", map[string]any{"threadId": thread, "includeTurns": true}, &read); err != nil {
		return nil, err
	}
	var ids []string
	for _, turn := range read.Thread.Turns {
		if turn.Status == codexTurnInProgress {
			ids = append(ids, turn.ID)
		}
	}
	return ids, nil
}

func (s *Server) codexSend(ctx context.Context, thread, text string) error {
	sock := s.codexDaemonSock()
	if sock == "" {
		return errors.New("这台电脑上没有运行 Codex 后台")
	}
	c, err := dialCodex(ctx, sock)
	if err != nil {
		return err
	}
	defer c.close()
	ids, err := c.loaded()
	if err != nil {
		return err
	}
	if !ids[thread] {
		return errors.New("这个 Codex 会话没有在共享后台里运行，只能看")
	}
	if err := c.call("thread/resume", map[string]any{"threadId": thread, "excludeTurns": true}, nil); err != nil {
		return err
	}
	turns, err := c.runningTurnIDs(thread)
	if err != nil {
		return err
	}
	input := []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
	if len(turns) > 0 && turns[len(turns)-1] != "" {
		return c.call("turn/steer", map[string]any{"threadId": thread, "input": input, "expectedTurnId": turns[len(turns)-1]}, nil)
	}
	return c.call("turn/start", map[string]any{"threadId": thread, "input": input}, nil)
}

const codexBgNote = "已发出：这一轮在 Codex 后台里跑，Codex App 不会实时显示；跑完后（本机的对话再等一分钟左右）在 Codex 里打开就能看到"

var (
	codexWakeApp = func(ctx context.Context, thread string) error {
		if runtime.GOOS != "darwin" {
			return errors.New("not darwin")
		}
		return exec.CommandContext(ctx, "open", "-g", "codex://threads/wake/"+thread).Run()
	}
	codexWakeWait = 3 * time.Second
)

func (s *Server) codexThreadLocked(thread string) bool {
	f, err := os.Open(filepath.Join(s.codexHome(), "thread-writer-locks", thread+".lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func (c *codexRPC) queueHas(thread, id string) bool {
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.call("thread/queue/list", map[string]any{"threadId": thread}, &page); err != nil {
		return true
	}
	for _, item := range page.Data {
		if item.ID == id {
			return true
		}
	}
	return false
}

// codexQueueSend enqueues a message through the shared daemon so whichever
// app-server holds the thread's writer lock picks it up (immediately when
// idle, or after the active turn finishes) with live UI sync. For an unloaded
// thread, wakeApp=true wakes the Codex desktop App on macOS first; wakeApp=false
// (CLI threads) drains directly through the shared daemon without waking the App.
func (s *Server) codexQueueSend(ctx context.Context, thread, text string, wakeApp bool) (string, error) {
	sock := s.codexDaemonSock()
	if sock == "" {
		return "", errors.New("这台电脑上没有运行 Codex 后台")
	}
	c, err := dialCodex(ctx, sock)
	if err != nil {
		return "", err
	}
	defer c.close()
	var added struct {
		QueuedSubmission struct {
			ID string `json:"id"`
		} `json:"queuedSubmission"`
	}
	input := []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
	if err := c.call("thread/queue/add", map[string]any{
		"threadId":            thread,
		"clientUserMessageId": uuid4(),
		"input":               input,
	}, &added); err != nil {
		return "", err
	}
	if s.codexThreadLocked(thread) {
		forgetDesktopRows()
		return "", nil
	}
	if wakeApp && codexWakeApp(ctx, thread) == nil {
		for deadline := time.Now().Add(codexWakeWait); time.Now().Before(deadline) && ctx.Err() == nil; {
			if s.codexThreadLocked(thread) || (added.QueuedSubmission.ID != "" && !c.queueHas(thread, added.QueuedSubmission.ID)) {
				forgetDesktopRows()
				return "", nil
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	if err := c.call("thread/resume", map[string]any{"threadId": thread, "excludeTurns": true, "approvalPolicy": "never"}, nil); err != nil {
		if strings.Contains(err.Error(), "active writer") || strings.Contains(err.Error(), "live local writer") {
			forgetDesktopRows()
			return "", nil
		}
		return "", err
	}
	if added.QueuedSubmission.ID != "" {
		c.call("thread/queue/start", map[string]any{"threadId": thread, "queuedSubmissionId": added.QueuedSubmission.ID}, nil)
	}
	// Let go, so the daemon closes the thread (and its lock) once it is idle.
	c.call("thread/unsubscribe", map[string]any{"threadId": thread}, nil)
	forgetDesktopRows()
	if !wakeApp {
		return "", nil
	}
	return codexBgNote, nil
}

// codexEffortSend starts a turn on the shared daemon with an explicit
// reasoning effort (does not touch ~/.codex/config.toml). Because
// thread/queue/add and turn/steer do not take effort, an in-progress turn
// returns 409 so the caller knows to wait until it finishes.
func (s *Server) codexEffortSend(ctx context.Context, thread, text, effort string) (int, error) {
	sock := s.codexDaemonSock()
	if sock == "" {
		return 0, errors.New("这台电脑上没有运行 Codex 后台")
	}
	c, err := dialCodex(ctx, sock)
	if err != nil {
		return 0, err
	}
	defer c.close()
	ids, err := c.loaded()
	if err != nil {
		return 0, err
	}
	loaded := ids[thread]
	input := []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
	if loaded {
		if err := c.call("thread/resume", map[string]any{"threadId": thread, "excludeTurns": true}, nil); err != nil {
			return 0, err
		}
		turns, err := c.runningTurnIDs(thread)
		if err != nil {
			return 0, err
		}
		if len(turns) > 0 {
			return 409, errors.New("这个 Codex 会话正在运行，等当前这轮结束后再按指定思考强度发送")
		}
		if err := c.call("turn/start", map[string]any{"threadId": thread, "input": input, "effort": effort}, nil); err != nil {
			return 0, err
		}
		forgetDesktopRows()
		return 0, nil
	}
	if err := c.call("thread/resume", map[string]any{"threadId": thread, "excludeTurns": true, "approvalPolicy": "never"}, nil); err != nil {
		return 0, err
	}
	if err := c.call("turn/start", map[string]any{"threadId": thread, "input": input, "effort": effort}, nil); err != nil {
		c.call("thread/unsubscribe", map[string]any{"threadId": thread}, nil)
		return 0, err
	}
	c.call("thread/unsubscribe", map[string]any{"threadId": thread}, nil)
	forgetDesktopRows()
	return 0, nil
}

// codexInterrupt stops the turn a Codex thread is running in the shared
// daemon. Closing its terminal is not enough: the turn lives in the daemon,
// not in the window, and carries on without it.
func (s *Server) codexInterrupt(ctx context.Context, thread string) error {
	sock := s.codexDaemonSock()
	if sock == "" {
		return nil // no daemon: the turn ran in its terminal and went with it
	}
	c, err := dialCodex(ctx, sock)
	if err != nil {
		return err
	}
	defer c.close()
	if ids, err := c.loaded(); err != nil || !ids[thread] {
		return err
	}
	turns, err := c.runningTurnIDs(thread)
	if err != nil {
		return err
	}
	if len(turns) > 0 {
		return c.call("turn/interrupt", map[string]any{"threadId": thread, "turnId": turns[0]}, nil)
	}
	return nil
}

// interruptCodex: POST /api/codex/interrupt {thread}, on the computer the
// thread runs on.
func (s *Server) interruptCodex(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Thread string `json:"thread"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.codexInterrupt(r.Context(), body.Thread); err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// stopCodexTurn interrupts a Codex thread's turn on whichever computer has it.
func (s *Server) stopCodexTurn(ctx context.Context, machine, thread string) error {
	if machine == "" {
		return s.codexInterrupt(ctx, thread)
	}
	c, err := s.herdr.Client(machine)
	if err != nil {
		return err
	}
	in := map[string]string{"thread": thread}
	return nodeJSONWithStatusError(ctx, c, http.MethodPost, "/api/codex/interrupt", in, nil, func(resp *http.Response) error {
		return fmt.Errorf("interrupt: %s %s", resp.Status, nodeErrorBody(resp, 500))
	})
}

// ---------------------------------------------------------------- HTTP

// heldNote: a Claude in bypass mode holds a message from outside for a
// confirmation only its own terminal shows; a herdr pane's shows here too.
const heldNote = "已送到，但被这个会话扣住了：它开着跳过权限（bypass）模式，Claude 会先扣下外来消息等你确认，过一阵作废。要让它照做，在电脑上直接确认或对它说；也可以点「在 herdr 里接管」，之后切到「屏幕」模式就能在这里确认"

func (s *Server) sendExternal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text   string `json:"text"`
		Effort string `json:"effort"`
	}
	if !decode(w, r, &body) {
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeJSON(w, 400, map[string]any{"error": "空消息"})
		return
	}
	effort := strings.TrimSpace(body.Effort)
	if effort != "" && !modelNameRe.MatchString(effort) {
		writeJSON(w, 400, map[string]any{"error": "思考强度参数不合法"})
		return
	}
	e := s.externalByID(r.PathValue("id"))
	if e == nil {
		writeJSON(w, 404, map[string]any{"error": "这个会话已经结束了"})
		return
	}
	if !e.CanSend {
		writeJSON(w, 409, map[string]any{"error": e.ReadOnly})
		return
	}
	if strings.HasPrefix(text, "/") {
		writeJSON(w, 400, map[string]any{"error": "斜杠命令只能在那台电脑上输入"})
		return
	}
	if e.SendVia == "headless" {
		if status, err := s.sendHeadless(r.Context(), e, text, effort); err != nil {
			if status != 0 {
				writeJSON(w, status, map[string]any{"error": err.Error()})
				return
			}
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	switch e.Kind {
	case "claude":
		if effort != "" {
			writeJSON(w, 409, map[string]any{"error": "这个 Claude 活会话仅通过收件箱接入，请在它的终端切换思考强度"})
			return
		}
		reg := e.reg
		var offset int64
		if fi, err := os.Stat(e.path); err == nil {
			offset = fi.Size()
		}
		if err := reg.send(ctx, text); err != nil {
			fail(w, err)
			return
		}
		if e.path != "" && !peerTaken(e.path, offset, text, 6*time.Second) {
			writeJSON(w, 202, map[string]any{"ok": true, "note": heldNote})
			return
		}
	case "codex":
		if effort != "" {
			if e.SendVia == "app" {
				if err := s.codexAppSend(ctx, e.Session, text, effort); err != nil {
					fail(w, err)
					return
				}
				break
			}
			if status, err := s.codexEffortSend(ctx, e.Session, text, effort); err != nil {
				if status != 0 {
					writeJSON(w, status, map[string]any{"error": err.Error()})
					return
				}
				fail(w, err)
				return
			}
			break
		}
		if e.SendVia == "queue" || e.SendVia == "queue-cli" {
			note, err := s.codexQueueSend(ctx, e.Session, text, e.SendVia == "queue")
			if err != nil {
				fail(w, err)
				return
			}
			if note != "" {
				writeJSON(w, 200, map[string]any{"ok": true, "note": note})
				return
			}
			break
		}
		if e.SendVia == "app" {
			if err := s.codexAppSend(ctx, e.Session, text, ""); err != nil {
				fail(w, err)
				return
			}
			break
		}
		if err := s.codexSend(ctx, e.Session, text); err != nil {
			fail(w, err)
			return
		}
	case "agy":
		if effort != "" {
			writeJSON(w, 409, map[string]any{"error": "Antigravity 桌面版不支持从这里改思考强度"})
			return
		}
		if e.SendVia != "app" {
			writeJSON(w, 409, map[string]any{"error": "这个 Antigravity 会话还不能从这里发消息"})
			return
		}
		if err := s.agyAppSend(ctx, e.Session, text); err != nil {
			fail(w, err)
			return
		}
	default:
		writeJSON(w, 409, map[string]any{"error": "这种 agent 还不能从这里发消息"})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) stopExternal(w http.ResponseWriter, r *http.Request) {
	e := s.viewableByID(r.PathValue("id"))
	if e == nil {
		writeJSON(w, 404, map[string]any{"error": "这个会话已经结束了"})
		return
	}
	stopped := e.Session != "" && s.headless.stop(e.Session)
	if stopped {
		forgetExternal()
	}
	writeJSON(w, 200, map[string]any{"ok": true, "stopped": stopped})
}
