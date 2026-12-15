package duomu

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type planStep struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

// A plan scan resumes with the privacy state of the last complete record.
type transcriptPlanState struct {
	plan         []planStep
	planBoundary bool // the user boundary of the latest plan was parsed
	wbTurn       bool // a private Workbench turn or leading rows without a user boundary
	wbBoundary   bool // the start of the current turn was parsed
	wbSeen       bool // this log has included a private Workbench turn
}

func (t *transcript) recordPlan(name string, raw json.RawMessage) {
	if !isPlanToolName(name) {
		return
	}
	// Codex wraps its arguments in a JSON string. Some step tools similarly
	// wrap their list.
	raw = unwrapPlanJSON(raw)
	var args struct{ Plan, Todos, Steps json.RawMessage }
	if json.Unmarshal(raw, &args) != nil {
		return
	}
	var steps []struct{ Step, Content, Title, ActiveForm, Status string }
	if json.Unmarshal(unwrapPlanJSON([]byte(cmp.Or(string(args.Plan), string(args.Todos), string(args.Steps)))), &steps) != nil || steps == nil {
		return
	}
	plan := make([]planStep, 0, len(steps))
	for _, step := range steps {
		text := clip(cmp.Or(step.Step, step.Content, step.Title, step.ActiveForm), maxInput)
		if text == "" {
			continue
		}
		status := "pending"
		switch strings.ToLower(step.Status) {
		case "completed", "done":
			status = "completed"
		case "in_progress", "running", "active":
			status = "in_progress"
		case "skipped", "cancelled", "canceled":
			status = "skipped"
		case "failed", "error":
			status = "failed"
		}
		plan = append(plan, planStep{Text: text, Status: status})
	}
	if len(steps) == 0 || len(plan) > 0 {
		t.plan, t.planBoundary = plan, t.wbBoundary
	}
}

func unwrapPlanJSON(raw []byte) []byte {
	var inner string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &inner) == nil {
		return []byte(inner)
	}
	return raw
}

const (
	maxPlanScans       = 64
	maxCachedPlanSteps = 256
	planScanAnchorSize = 256
)

type planScanKey struct {
	generation string
	format     string
	ordinary   bool
}

type planScanCheckpoint struct {
	key    planScanKey
	state  transcriptPlanState
	offset int64
	size   int64
	mtime  time.Time
	anchor [2 * planScanAnchorSize]byte
}

var transcriptPlanScans struct {
	sync.Mutex
	entries []planScanCheckpoint
}

func cachedPlanScan(key planScanKey) planScanCheckpoint {
	transcriptPlanScans.Lock()
	defer transcriptPlanScans.Unlock()
	for _, checkpoint := range transcriptPlanScans.entries {
		if checkpoint.key == key {
			return checkpoint
		}
	}
	return planScanCheckpoint{}
}

func cachePlanScan(checkpoint planScanCheckpoint) {
	if checkpoint.key.generation == "" || len(checkpoint.state.plan) > maxCachedPlanSteps {
		return
	}
	// Own just the clipped text and results, without retaining parser buffers.
	checkpoint.state.plan = slices.Clone(checkpoint.state.plan)
	for i := range checkpoint.state.plan {
		step := &checkpoint.state.plan[i]
		step.Text = strings.Clone(step.Text)
	}
	transcriptPlanScans.Lock()
	defer transcriptPlanScans.Unlock()
	entries := transcriptPlanScans.entries
	for i := range entries {
		if entries[i].key == checkpoint.key {
			entries[i] = checkpoint
			return
		}
	}
	if len(entries) == maxPlanScans {
		copy(entries, entries[1:])
		entries = entries[:len(entries)-1]
	}
	transcriptPlanScans.entries = append(entries, checkpoint)
}

func readPlanScanAnchor(f io.ReaderAt, offset int64) ([2 * planScanAnchorSize]byte, error) {
	var anchor [2 * planScanAnchorSize]byte
	if offset <= int64(len(anchor)) {
		_, err := f.ReadAt(anchor[:offset], 0)
		return anchor, err
	}
	if _, err := f.ReadAt(anchor[:planScanAnchorSize], 0); err != nil {
		return anchor, err
	}
	_, err := f.ReadAt(anchor[planScanAnchorSize:], offset-planScanAnchorSize)
	return anchor, err
}

func (c planScanCheckpoint) matches(f io.ReaderAt, size int64, mtime time.Time) bool {
	if size <= c.size {
		return size == c.size && mtime.Equal(c.mtime)
	}
	// A growing log should retain the leading bytes and the old scan boundary.
	anchor, err := readPlanScanAnchor(f, c.offset)
	return err == nil && anchor == c.anchor
}

// The cold tail may start after the last plan, or inside its turn. Scan
// plan and user records so the normal parser enforces turn privacy. Resume
// from the last complete line when another viewer opens the same log.
func (t *transcript) recoverPlan(ctx context.Context, f io.ReaderAt, fi os.FileInfo, generation string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := planScanKey{generation: generation, format: t.format, ordinary: t.ordinary}
	mtime := fi.ModTime()
	if compressedCodex(t.path, t.format) {
		// Opening an immutable replay touches its modification time.
		mtime = time.Time{}
	}
	cached := cachedPlanScan(key)
	if cached.offset == 0 || cached.offset > t.offset || !cached.matches(f, fi.Size(), mtime) {
		cached = planScanCheckpoint{}
	}
	if cached.offset == t.offset {
		t.plan, t.planBoundary = cached.state.plan, cached.state.planBoundary
		return nil
	}

	scan := newTranscript(t.path, t.format)
	scan.ordinary = t.ordinary
	scan.transcriptPlanState = cached.state
	offset := cached.offset
	r := bufio.NewReaderSize(io.NewSectionReader(f, offset, t.offset-offset), 1<<20)
	for offset < t.offset {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			prefix := bytes.Clone(line)
			line, err = r.ReadBytes('\n')
			line = append(prefix, line...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		offset += int64(len(line))
		if !mayAffectPlan(line) {
			continue
		}
		scan.line(line)
		scan.msgs, scan.pending = nil, nil
		scan.clearTurnTools()
		clear(scan.tools)
	}
	if offset == t.offset {
		if anchor, err := readPlanScanAnchor(f, offset); err == nil {
			cachePlanScan(planScanCheckpoint{
				key: key, state: scan.transcriptPlanState, offset: offset, size: fi.Size(), mtime: mtime, anchor: anchor,
			})
		}
	}
	t.plan, t.planBoundary = scan.plan, scan.planBoundary
	return nil
}

func mayAffectPlan(line []byte) bool {
	for _, marker := range []string{`"user"`, `"queued_command"`, `"USER_INPUT"`, "update_plan", "TodoWrite", "todowrite", "todo_write", "update_steps"} {
		if bytes.Contains(line, []byte(marker)) {
			return true
		}
	}
	return false
}
