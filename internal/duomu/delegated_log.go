package duomu

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const delegatedMaxTail = 64 << 10
const delegatedMetaTail = 2 << 20
const delegatedMaxSteps = 60

type delegatedStep struct {
	Time string `json:"time,omitempty"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type delegatedLog struct {
	Mode      string          `json:"mode"`
	Text      string          `json:"text"`
	Steps     []delegatedStep `json:"steps"`
	Cursor    int64           `json:"next_cursor"`
	Bookmark  string          `json:"bookmark"`
	Truncated bool            `json:"truncated,omitempty"`
	More      bool            `json:"more,omitempty"`
	Reason    string          `json:"log_reason,omitempty"`
}

func delegatedLstat(root *os.Root, path string) (os.FileInfo, error) {
	if !filepath.IsLocal(path) || path == "." {
		return nil, fmt.Errorf("invalid log path: %w", os.ErrNotExist)
	}
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	for i := range parts {
		info, err := root.Lstat(filepath.Join(parts[:i+1]...))
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("linked log path: %w", os.ErrNotExist)
		}
		if i == len(parts)-1 {
			return info, nil
		}
	}
	return nil, fmt.Errorf("invalid log path: %w", os.ErrNotExist)
}

func openDelegatedFile(root *os.Root, path string) (*os.File, os.FileInfo, error) {
	fi, err := delegatedLstat(root, path)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("unsupported log type: %w", os.ErrNotExist)
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, nil, err
	}
	after, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !os.SameFile(fi, after) {
		f.Close()
		return nil, nil, fmt.Errorf("log changed while opening")
	}
	return f, after, nil
}

func delegatedRead(root *os.Root, path string, limit int64, tail bool) ([]byte, time.Time) {
	f, info, err := openDelegatedFile(root, path)
	if err != nil {
		return nil, time.Time{}
	}
	defer f.Close()
	start := int64(0)
	if tail {
		start = max(0, info.Size()-limit)
	}
	b, err := io.ReadAll(io.NewSectionReader(f, start, limit))
	if err != nil {
		return nil, time.Time{}
	}
	if start > 0 {
		_, b, _ = bytes.Cut(b, []byte{'\n'})
	}
	return b, info.ModTime()
}

func serveDelegatedLog(ctx context.Context, w http.ResponseWriter, q url.Values, t delegatedTask) {
	w.Header().Set("Cache-Control", "no-store")
	out := delegatedLog{Mode: "replace", Steps: []delegatedStep{}, Reason: t.LogReason}
	if t.HasLog {
		var err error
		out, err = readDelegatedLog(ctx, q, t)
		if err != nil {
			status := http.StatusServiceUnavailable
			if errors.Is(err, os.ErrNotExist) {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]string{"error": "log unavailable"})
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func readDelegatedLog(ctx context.Context, q url.Values, t delegatedTask) (delegatedLog, error) {
	out := delegatedLog{Mode: "replace", Steps: []delegatedStep{}}
	root, err := os.OpenRoot(t.root)
	if err != nil {
		return out, err
	}
	defer root.Close()
	f, info, err := openDelegatedFile(root, t.path)
	if err != nil {
		return out, err
	}
	defer f.Close()

	limit, err := strconv.ParseInt(q.Get("tail"), 10, 64)
	if err != nil || limit <= 0 {
		limit = 16 << 10
	}
	limit = min(limit, delegatedMaxTail)
	if compressedCodex(t.path, t.format) {
		return readCompressedDelegated(ctx, f, int(limit))
	}
	generation, err := transcriptGeneration("", f, info)
	if err != nil {
		return out, err
	}
	bookmark := func(offset int64) string {
		return fmt.Sprintf("%s.%x", generation, leaderBookmark(f, offset))
	}
	size := info.Size()
	start := max(0, size-limit)
	if cursor, e := strconv.ParseInt(q.Get("cursor"), 10, 64); e == nil && cursor >= 0 && cursor <= size &&
		q.Get("bookmark") == bookmark(cursor) {
		out.Mode, start, limit = "append", cursor, delegatedMaxTail
	}
	if out.Mode == "replace" && start > 0 {
		out.Truncated = true
	}
	b, err := io.ReadAll(io.NewSectionReader(f, start, min(limit, size-start)))
	if err != nil {
		return out, err
	}
	end := start + int64(len(b))
	if t.format == "text" {
		if out.Mode == "replace" && start > 0 {
			for len(b) > 0 && !utf8.RuneStart(b[0]) {
				b = b[1:]
			}
		}
		for i := len(b) - 1; i >= max(0, len(b)-utf8.UTFMax); i-- {
			if utf8.RuneStart(b[i]) {
				if !utf8.FullRune(b[i:]) && (end < size || t.Status == "running") {
					end -= int64(len(b) - i)
					b = b[:i]
				}
				break
			}
		}
		out.Text = strings.ToValidUTF8(string(b), "")
	} else {
		// Start only at an event boundary, even if a prior read skipped
		// part of an overlong row.
		var previous [1]byte
		atBoundary := start == 0
		if start > 0 {
			_, err := f.ReadAt(previous[:], start-1)
			atBoundary = err == nil && previous[0] == '\n'
		}
		if !atBoundary {
			var found bool
			_, b, found = bytes.Cut(b, []byte{'\n'})
			if !found {
				b = nil
			}
		}
		// Preserve a partial JSON row for the next read. Drop overlong
		// rows and resync at the next newline.
		if len(b) > 0 && (end < size || t.Status == "running") {
			last := bytes.LastIndexByte(b, '\n')
			if last >= 0 || int64(len(b)) < limit {
				end -= int64(len(b) - last - 1)
				b = b[:last+1]
			}
		}
		projectDelegatedLog(&out, t.format, b)
	}
	out.Cursor, out.Bookmark = end, bookmark(end)
	out.More = end < size && end > start && (start+limit <= size)
	return out, nil
}

func readCompressedDelegated(ctx context.Context, f *os.File, limit int) (delegatedLog, error) {
	out := delegatedLog{Mode: "replace", Steps: []delegatedStep{}}
	d, err := openCodexDecoder(f)
	if err != nil {
		return out, err
	}
	defer d.Close()
	tail := make([]byte, 0, 2*limit)
	chunk := make([]byte, limit)
	for total := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		n, readErr := d.Read(chunk)
		total += int64(n)
		if total > codexCacheBudget {
			return out, fmt.Errorf("compressed log exceeds replay budget")
		}
		tail = append(tail, chunk[:n]...)
		if len(tail) > limit {
			copy(tail, tail[len(tail)-limit:])
			tail = tail[:limit]
			out.Truncated = true
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return out, readErr
		}
	}
	if out.Truncated {
		_, tail, _ = bytes.Cut(tail, []byte{'\n'})
	}
	projectDelegatedLog(&out, "codex", tail)
	return out, nil
}

func projectDelegatedLog(out *delegatedLog, format string, b []byte) {
	var raw strings.Builder
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		for _, step := range delegatedSteps(format, line) {
			out.Steps = append(out.Steps, step)
			if step.Time != "" {
				fmt.Fprintf(&raw, "%s ", step.Time)
			}
			fmt.Fprintf(&raw, "[%s] %s\n", step.Kind, step.Text)
		}
	}
	out.Text = strings.ToValidUTF8(raw.String()[:min(raw.Len(), delegatedMaxTail)], "")
	if len(out.Steps) > delegatedMaxSteps {
		out.Steps = out.Steps[len(out.Steps)-delegatedMaxSteps:]
	}
}

type delegatedBlock struct {
	Type, ID, Name, Text string
	Content              json.RawMessage
	IsError              bool `json:"is_error"`
	Input                struct {
		Description, Command string
	} `json:"input"`
}

func delegatedContent(raw json.RawMessage) string {
	if text := delegatedText(raw); text != "" {
		return text
	}
	var blocks []delegatedBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var lines []string
	for _, b := range blocks {
		if b.Type == "text" {
			lines = append(lines, b.Text)
		}
	}
	return strings.Join(lines, "\n")
}

// Only project user-visible runtime events. Raw JSONL also contains prompts,
// internal reasoning, environment metadata and tool schemas.
func delegatedSteps(format string, line []byte) []delegatedStep {
	var row struct {
		Type, Source, Content, Error, Timestamp, Key string
		CreatedAt                                    string `json:"created_at"`
		Message                                      struct {
			Role    string
			Content json.RawMessage
		}
		Payload struct {
			Type, Role, Name, Text, Message, Output string
			Content                                 []delegatedBlock
		}
		ToolCalls []struct{ Name string } `json:"tool_calls"`
	}
	if json.Unmarshal(line, &row) != nil {
		return nil
	}
	var out []delegatedStep
	add := func(kind, text string) {
		if text = delegatedShort(text, 1200); text != "" {
			at := cmp.Or(row.Timestamp, row.CreatedAt)
			if timeVal, err := time.Parse(time.RFC3339Nano, at); err == nil {
				at = timeVal.Format("15:04:05")
			} else {
				at = ""
			}
			out = append(out, delegatedStep{at, kind, text})
		}
	}
	switch format {
	case "claude":
		if row.Type != "assistant" && row.Type != "user" {
			return nil
		}
		var blocks []delegatedBlock
		if json.Unmarshal(row.Message.Content, &blocks) != nil {
			return nil
		}
		for _, b := range blocks {
			switch {
			case b.Type == "text" && row.Type == "assistant":
				add("message", b.Text)
			case b.Type == "tool_use" && row.Type == "assistant":
				add("tool", b.Name+" "+cmp.Or(b.Input.Description, b.Input.Command))
			case b.Type == "tool_result":
				kind := "output"
				if b.IsError {
					kind = "error"
				}
				add(kind, delegatedContent(b.Content))
			}
		}
	case "codex":
		p := row.Payload
		switch {
		case row.Type == "response_item" && p.Type == "function_call":
			add("tool", p.Name)
		case row.Type == "response_item" && p.Type == "function_call_output":
			add("output", p.Output)
		case row.Type == "response_item" && p.Type == "message" && p.Role == "assistant":
			for _, b := range p.Content {
				if b.Type == "output_text" {
					add("message", b.Text)
				}
			}
		case row.Type == "event_msg" && p.Type == "error":
			add("error", p.Message)
		case row.Type == "event_msg" && p.Type == "turn_aborted":
			add("error", cmp.Or(p.Message, "turn_aborted"))
		}
	case "agy":
		switch row.Type {
		case "PLANNER_RESPONSE":
			add("message", row.Content)
			for _, c := range row.ToolCalls {
				add("tool", c.Name)
			}
		case "GENERIC":
			add("output", row.Content)
		case "ERROR_MESSAGE":
			add("error", cmp.Or(row.Error, row.Content))
		}
	case "workflow":
		switch row.Type {
		case "started":
			add("tool", row.Key)
		case "result":
			add("output", row.Key)
		case "failed":
			add("error", row.Key)
		}
	}
	return out
}
