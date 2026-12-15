package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const deliveryTranscriptLimit = 8 << 20

type deliveryPush struct {
	Dir, Repo, Branch, Head string
	Destination             string
	Previous                string
	Started, Finished       time.Time
}

type deliveryPushCall struct {
	dir string
	at  time.Time
}

var deliveryPushResult = regexp.MustCompile(`^(?:[[:space:]]*\*[[:space:]]+\[new branch\]|[[:space:]+]*([0-9a-f]{7,64})\.{2,3}([0-9a-f]{7,64}))[[:space:]]+\S+[[:space:]]+->[[:space:]]+(\S+)(?:[[:space:]]+\(forced update\))?[[:space:]]*$`)
var deliveryExitSuccess = regexp.MustCompile(`(?m)^Process exited with code 0\r?$`)

func deliveryPushDir(command, cwd string) string {
	words, err := shellSplit(strings.TrimSpace(command))
	if err != nil || !filepath.IsAbs(cwd) {
		return ""
	}
	var from int
	for i, word := range words {
		if !word.op {
			continue
		}
		part := words[from:i]
		if word.text != "&&" || len(part) < 2 {
			return ""
		}
		switch {
		case len(part) == 2 && part[0].text == "cd":
			cwd = deliveryShellDir(cwd, part[1].text)
			if cwd == "" {
				return ""
			}
		case part[0].text == "git" && (part[1].text == "add" || part[1].text == "commit" || part[1].text == "status"):
			// These commands cannot change the parent shell's directory.
		default:
			return ""
		}
		from = i + 1
	}
	words = words[from:]
	if len(words) < 2 || words[0].text != "git" {
		return ""
	}
	args := words[1:]
	if len(args) >= 3 && args[0].text == "-C" {
		cwd = deliveryShellDir(cwd, args[1].text)
		args = args[2:]
	}
	if cwd == "" || args[0].text != "push" {
		return ""
	}
	for _, arg := range args[1:] {
		if strings.ContainsAny(arg.text, "$`<>") || arg.text == "--dry-run" ||
			strings.HasPrefix(arg.text, "--dry-run=") ||
			strings.HasPrefix(arg.text, "-") && !strings.HasPrefix(arg.text, "--") && strings.Contains(arg.text, "n") {
			return ""
		}
	}
	return filepath.Clean(cwd)
}

func deliveryShellDir(cwd, path string) string {
	if path == "" || strings.HasPrefix(path, "-") || strings.ContainsAny(path, "$`<>~*?[") {
		return ""
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(cwd, path)
}

func deliveryResultPushes(call deliveryPushCall, finished time.Time, output string) []deliveryPush {
	if finished.Before(call.at) || call.dir == "" {
		return nil
	}
	var pushes []deliveryPush
	var repo, destination string
	var seenRemote bool
	for line := range strings.SplitSeq(output, "\n") {
		if remote, ok := strings.CutPrefix(line, "To "); ok {
			destination = strings.TrimSpace(remote)
			repo, seenRemote = deliveryGitHubRepo(destination), true
		} else if match := deliveryPushResult.FindStringSubmatch(line); seenRemote && match != nil {
			pushes = append(pushes, deliveryPush{Dir: call.dir, Repo: repo, Branch: match[3], Head: match[2],
				Destination: destination, Previous: match[1], Started: call.at, Finished: finished})
		}
	}
	if seenRemote && len(pushes) == 0 {
		return []deliveryPush{{Dir: call.dir}}
	}
	return pushes
}

type deliveryCursor struct {
	Session    string `json:"session"`
	Anchor     string `json:"anchor"`
	Generation string `json:"generation"`
	Offset     int64  `json:"offset"`
	// FromStart is reserved for the first transcript of a fresh worker.
	FromStart bool   `json:"from_start,omitempty"`
	Head      string `json:"head,omitempty"`
}

func (s *Server) deliveryTranscript(req taskDeliveryRequest) (string, string) {
	if req.Session == "" || s.isWorkbenchRouterDir(s.expand(req.Cwd)) || (req.Kind != "claude" && req.Kind != "codex") {
		return "", ""
	}
	return s.findTranscript(req.Kind, "id", req.Session, "", s.expand(req.Cwd))
}

func (s *Server) captureDeliveryCursor(ctx context.Context, req taskDeliveryRequest) *deliveryCursor {
	cwd := s.expand(req.Cwd)
	if req.Cwd == "" || s.isWorkbenchRouterDir(cwd) {
		return nil
	}
	if req.Session == "" {
		head := localDeliveryHead(ctx, cwd)
		if head == "" {
			return nil
		}
		return &deliveryCursor{FromStart: true, Head: head}
	}
	path, _ := s.deliveryTranscript(req)
	if path == "" || compressedCodex(path, req.Kind) {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer closeCodexFile(f)
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	generation, err := promptLogGeneration(path, f, info, "")
	if err != nil {
		log.Printf("delivery cursor generation: %v", err)
		return nil
	}
	anchor := deliveryCursorAnchor(f, info.Size())
	if anchor == "" {
		return nil
	}
	return &deliveryCursor{Session: req.Session, Generation: generation, Anchor: anchor, Offset: info.Size(), Head: localDeliveryHead(ctx, cwd)}
}

func deliveryCursorAnchor(f *os.File, offset int64) string {
	size := min(offset, 256)
	buf := make([]byte, size)
	if _, err := f.ReadAt(buf, offset-size); err != nil {
		return ""
	}
	return sha256Hex(buf)
}

func (s *Server) deliveryPushes(ctx context.Context, req taskDeliveryRequest, cwd string, artifacts *deliveryArtifacts) ([]deliveryPush, bool) {
	calls := map[string]deliveryPushCall{}
	var pushes []deliveryPush
	complete := s.scanDeliveryTranscript(ctx, req, func(row []byte, format string) {
		for _, push := range deliveryPushLine(row, format, cwd, calls) {
			if dir, err := filepath.EvalSymlinks(push.Dir); err == nil {
				push.Dir = dir
			}
			pushes = append(pushes, push)
		}
		if artifacts != nil {
			artifacts.read(row, format, cwd)
		}
	}, func() {
		clear(calls)
		if artifacts != nil {
			clear(artifacts.calls)
		}
	})
	if ctx.Err() != nil {
		return nil, false
	}
	return pushes, complete && len(calls) == 0
}

// scanDeliveryTranscript visits complete records from the verified assignment
// window and drops pending calls at a private Workbench turn.
func (s *Server) scanDeliveryTranscript(ctx context.Context, req taskDeliveryRequest, visit func([]byte, string), reset func()) bool {
	cursor := req.Cursor
	if cursor == nil || cursor.Session != req.Session {
		return false
	}
	path, format := s.deliveryTranscript(req)
	if path == "" || compressedCodex(path, format) {
		return false
	}
	f, release, err := openTranscript(ctx, path, format, nil)
	if err != nil {
		return false
	}
	defer release()
	fi, err := f.Stat()
	if err != nil || cursor.Offset < 0 || cursor.Offset > fi.Size() {
		return false
	}
	if !cursor.FromStart {
		generation, err := transcriptGeneration(path, f, fi)
		if err != nil {
			log.Printf("delivery scan generation: %v", err)
			return false
		}
		if strings.HasPrefix(cursor.Generation, "file:") {
			generation = "file:" + sha256Hex(transcriptFileKey(path, fi))
		}
		if generation != cursor.Generation || deliveryCursorAnchor(f, cursor.Offset) != cursor.Anchor {
			return false
		}
	}
	offset := max(0, fi.Size()-deliveryTranscriptLimit)
	if _, err := f.Seek(offset, 0); err != nil {
		return false
	}

	// Read only the captured file extent. A partial record at EOF is left
	// for the next read, and cannot prove the absence of a push.
	lines := bufio.NewReader(io.LimitReader(f, fi.Size()-offset))
	if offset > 0 {
		row, err := lines.ReadBytes('\n')
		if err != nil {
			return false
		}
		offset += int64(len(row))
	}
	complete := offset <= cursor.Offset
	tr := newTranscript(path, format)
	tr.ordinary = true
	tr.wbTurn = offset > 0
	for ctx.Err() == nil {
		row, err := lines.ReadBytes('\n')
		if err != nil {
			return complete && err == io.EOF && len(row) == 0 && offset == fi.Size()
		}
		start := offset
		offset += int64(len(row))
		if start >= cursor.Offset && !json.Valid(row) {
			complete = false
		}
		tr.line(row)
		if tr.wbTurn {
			reset()
			if start >= cursor.Offset {
				complete = false
			}
		} else if start >= cursor.Offset {
			visit(row, format)
		} else if offset > cursor.Offset {
			complete = false
		}
	}
	return false
}

type deliveryShellArgs struct {
	Command string `json:"command"`
	Cmd     string `json:"cmd"`
	Workdir string `json:"workdir"`
}

func deliveryPushLine(line []byte, format, cwd string, calls map[string]deliveryPushCall) []deliveryPush {
	var entry struct {
		Type      string    `json:"type"`
		At        time.Time `json:"timestamp"`
		Cwd       string    `json:"cwd"`
		Sidechain bool      `json:"isSidechain"`
		Metadata  struct {
			Compaction bool `json:"compaction_output"`
		} `json:"metadata"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Payload struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			ID        string `json:"call_id"`
			Arguments string `json:"arguments"`
			Output    string `json:"output"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &entry) != nil || entry.At.IsZero() || entry.Sidechain || entry.Metadata.Compaction {
		return nil
	}
	if format == "codex" {
		p := entry.Payload
		if entry.Type != "response_item" || p.ID == "" {
			return nil
		}
		if p.Type == "function_call" && p.Name == "exec_command" {
			var args deliveryShellArgs
			if json.Unmarshal([]byte(p.Arguments), &args) == nil {
				if args.Workdir != "" {
					cwd = args.Workdir
				}
				if dir := deliveryPushDir(args.Cmd, cwd); dir != "" {
					calls[p.ID] = deliveryPushCall{dir, entry.At}
				}
			}
		} else if p.Type == "function_call_output" {
			call := calls[p.ID]
			delete(calls, p.ID)
			if deliveryExitSuccess.MatchString(p.Output) {
				return deliveryResultPushes(call, entry.At, p.Output)
			}
		}
		return nil
	}
	if entry.Type != "assistant" && entry.Type != "user" {
		return nil
	}
	var blocks []struct {
		Type    string            `json:"type"`
		ID      string            `json:"id"`
		CallID  string            `json:"tool_use_id"`
		Name    string            `json:"name"`
		Error   bool              `json:"is_error"`
		Input   deliveryShellArgs `json:"input"`
		Content json.RawMessage   `json:"content"`
	}
	if json.Unmarshal(entry.Message.Content, &blocks) != nil {
		return nil
	}
	if entry.Cwd != "" {
		cwd = entry.Cwd
	}
	var pushes []deliveryPush
	for _, block := range blocks {
		switch {
		case entry.Type == "assistant" && block.Type == "tool_use" && block.Name == "Bash" && block.ID != "":
			if dir := deliveryPushDir(block.Input.Command, cwd); dir != "" {
				calls[block.ID] = deliveryPushCall{dir, entry.At}
			}
		case entry.Type == "user" && block.Type == "tool_result":
			call := calls[block.CallID]
			delete(calls, block.CallID)
			if !block.Error && call.dir != "" {
				pushes = append(pushes, deliveryResultPushes(call, entry.At, textOf(block.Content))...)
			}
		}
	}
	return pushes
}
