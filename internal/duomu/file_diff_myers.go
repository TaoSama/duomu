package duomu

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
)

// ------------------------------------------------ in-process bounded Myers diff

type diffOpKind uint8

const (
	diffEqual diffOpKind = iota
	diffDelete
	diffInsert
)

type diffOp struct {
	kind diffOpKind
	text string // without trailing \n
	noNL bool   // true if this was the final line and lacked a trailing \n
}

type splitLine struct {
	text string
	noNL bool
}

func splitDiffLines(b []byte) ([]splitLine, error) {
	if len(b) == 0 {
		return nil, nil
	}
	lines := make([]splitLine, 0, min(bytes.Count(b, []byte{'\n'})+1, fileDiffMaxLines+1))
	for row := range bytes.Lines(b) {
		text, terminated := bytes.CutSuffix(row, []byte{'\n'})
		lines = append(lines, splitLine{text: string(text), noNL: !terminated})
		if len(lines) > fileDiffMaxLines {
			return nil, errFileDiffBudget
		}
	}
	return lines, nil
}

func computeMyersOps(ctx context.Context, a, b []splitLine) ([]diffOp, error) {
	return computeMyersOpsWithLimits(ctx, a, b, fileDiffMaxFrontierSteps, fileDiffMaxTraceInts)
}

func computeMyersOpsWithLimits(ctx context.Context, a, b []splitLine, maxSteps, maxTraceInts int) ([]diffOp, error) {
	// Trim common prefix and suffix first to minimize DP work on real edits.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
		if prefix&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}
	aEnd, bEnd := len(a), len(b)
	for aEnd > prefix && bEnd > prefix && a[aEnd-1] == b[bEnd-1] {
		aEnd--
		bEnd--
		if (len(a)-aEnd)&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
	}

	midA := a[prefix:aEnd]
	midB := b[prefix:bEnd]
	n, m := len(midA), len(midB)

	ops := make([]diffOp, 0, prefix+(len(a)-aEnd)+n+m)
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: diffEqual, text: a[i].text, noNL: a[i].noNL})
	}

	switch {
	case n == 0 && m == 0:
		// identical
	case n == 0 || m == 0:
		lines, kind := midB, diffInsert
		if m == 0 {
			lines, kind = midA, diffDelete
		}
		for i, line := range lines {
			if i&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			ops = append(ops, diffOp{kind: kind, text: line.text, noNL: line.noNL})
		}
	default:
		midOps, err := myersCore(ctx, midA, midB, maxSteps, maxTraceInts)
		if err != nil {
			return nil, err
		}
		ops = append(ops, midOps...)
	}

	for i := aEnd; i < len(a); i++ {
		if (i-aEnd)&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		ops = append(ops, diffOp{kind: diffEqual, text: a[i].text, noNL: a[i].noNL})
	}
	return ops, nil
}

func myersCore(ctx context.Context, a, b []splitLine, maxSteps, maxTraceInts int) ([]diffOp, error) {
	n, m := len(a), len(b)
	maxD := n + m
	offset := maxD
	v := make([]int, 2*maxD+1)
	trace := make([][]int, 0, 64)
	steps := 0
	advance := func() error {
		steps++
		if steps > maxSteps {
			return errFileDiffBudget
		}
		if steps&1023 == 0 {
			return ctx.Err()
		}
		return nil
	}
	traceInts := 0

	foundD := -1
	for d := 0; d <= maxD; d++ {
		width := 2*d + 1
		if traceInts+width > maxTraceInts {
			return nil, errFileDiffBudget
		}
		snap := make([]int, width)
		copy(snap, v[offset-d:offset+d+1])
		trace = append(trace, snap)
		traceInts += width

		for k := -d; k <= d; k += 2 {
			if err := advance(); err != nil {
				return nil, err
			}
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
				if err := advance(); err != nil {
					return nil, err
				}
			}
			v[offset+k] = x
			if x >= n && y >= m {
				foundD = d
				break
			}
		}
		if foundD >= 0 {
			break
		}
	}
	if foundD < 0 {
		return nil, errFileDiffBudget
	}

	// Backtrack using compact snapshots trace[d][k+d].
	rev := make([]diffOp, 0, n+m)
	x, y := n, m
	for d := foundD; d > 0; d-- {
		snap := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && snap[k-1+d] < snap[k+1+d]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := snap[prevK+d]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			x--
			y--
			rev = append(rev, diffOp{kind: diffEqual, text: a[x].text, noNL: a[x].noNL})
			if err := advance(); err != nil {
				return nil, err
			}
		}
		if x == prevX {
			y--
			rev = append(rev, diffOp{kind: diffInsert, text: b[y].text, noNL: b[y].noNL})
		} else {
			x--
			rev = append(rev, diffOp{kind: diffDelete, text: a[x].text, noNL: a[x].noNL})
		}
		steps++
		if steps > maxSteps {
			return nil, errFileDiffBudget
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		rev = append(rev, diffOp{kind: diffEqual, text: a[x].text, noNL: a[x].noNL})
		if err := advance(); err != nil {
			return nil, err
		}
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}

type diffHunk struct {
	oldStart int
	oldCount int
	newStart int
	newCount int
	ops      []diffOp
}

func groupHunks(ops []diffOp, ctxLines int) ([]diffHunk, int, int) {
	added, removed := 0, 0
	for _, op := range ops {
		switch op.kind {
		case diffInsert:
			added++
		case diffDelete:
			removed++
		}
	}
	if added == 0 && removed == 0 {
		return nil, 0, 0
	}

	// Find contiguous ranges of changed ops expanded by ctxLines and merged.
	type span struct{ start, end int }
	var spans []span
	for i, op := range ops {
		if op.kind == diffEqual {
			continue
		}
		s := max(0, i-ctxLines)
		e := min(len(ops), i+ctxLines+1)
		if len(spans) > 0 && s <= spans[len(spans)-1].end {
			spans[len(spans)-1].end = max(spans[len(spans)-1].end, e)
		} else {
			spans = append(spans, span{s, e})
		}
	}

	// Precompute 1-based line numbers before each op index.
	oldPos := make([]int, len(ops)+1)
	newPos := make([]int, len(ops)+1)
	o, nw := 1, 1
	for i, op := range ops {
		oldPos[i], newPos[i] = o, nw
		switch op.kind {
		case diffEqual:
			o++
			nw++
		case diffDelete:
			o++
		case diffInsert:
			nw++
		}
	}
	oldPos[len(ops)], newPos[len(ops)] = o, nw

	hunks := make([]diffHunk, 0, len(spans))
	for _, sp := range spans {
		oc := oldPos[sp.end] - oldPos[sp.start]
		nc := newPos[sp.end] - newPos[sp.start]
		os := oldPos[sp.start]
		ns := newPos[sp.start]
		if oc == 0 {
			os--
		}
		if nc == 0 {
			ns--
		}
		hunks = append(hunks, diffHunk{
			oldStart: os,
			oldCount: oc,
			newStart: ns,
			newCount: nc,
			ops:      ops[sp.start:sp.end],
		})
	}
	return hunks, added, removed
}

func formatHunkRange(start, count int) string {
	if count == 1 {
		return strconv.Itoa(start)
	}
	return fmt.Sprintf("%d,%d", start, count)
}

func renderHunkLines(h diffHunk) []string {
	lines := make([]string, 0, len(h.ops)+2)
	for _, op := range h.ops {
		switch op.kind {
		case diffEqual:
			lines = append(lines, " "+op.text)
		case diffDelete:
			lines = append(lines, "-"+op.text)
		case diffInsert:
			lines = append(lines, "+"+op.text)
		}
		if op.noNL {
			lines = append(lines, `\ No newline at end of file`)
		}
	}
	return lines
}

func buildUnifiedDiff(ctx context.Context, oldHeader, newHeader string, oldBytes, newBytes []byte, patchMax int) (patch string, added, removed int, truncated bool, err error) {
	oldLines, err := splitDiffLines(oldBytes)
	if err != nil {
		return "", 0, 0, false, err
	}
	newLines, err := splitDiffLines(newBytes)
	if err != nil {
		return "", 0, 0, false, err
	}
	ops, err := computeMyersOps(ctx, oldLines, newLines)
	if err != nil {
		return "", 0, 0, false, err
	}
	hunks, added, removed := groupHunks(ops, fileDiffContextLines)
	if len(hunks) == 0 {
		return "", 0, 0, false, nil
	}

	var out strings.Builder
	fileHdr := oldHeader + "\n" + newHeader + "\n"
	if len(fileHdr) > patchMax {
		return trimUTF8(fileHdr, patchMax), added, removed, true, nil
	}
	out.WriteString(fileHdr)

	// Prefer clean complete-hunk truncation when at least one complete hunk fits
	// inside patchMax so copied patches remain cleanly structured.
	for i, h := range hunks {
		if err := ctx.Err(); err != nil {
			return "", 0, 0, false, err
		}
		hdr := fmt.Sprintf("@@ -%s +%s @@\n", formatHunkRange(h.oldStart, h.oldCount), formatHunkRange(h.newStart, h.newCount))
		bodyLines := renderHunkLines(h)
		var hb strings.Builder
		hb.WriteString(hdr)
		for _, ln := range bodyLines {
			hb.WriteString(ln)
			hb.WriteByte('\n')
		}
		hunkText := hb.String()
		if out.Len()+len(hunkText) <= patchMax {
			out.WriteString(hunkText)
			continue
		}
		truncated = true
		if i > 0 {
			// Earlier complete hunks already written: stop on clean hunk boundary.
			break
		}
		// Even the very first hunk exceeds patchMax: emit as many whole lines
		// as fit with a matching truncated hunk header so the snippet stays valid.
		avail := patchMax - out.Len()
		// Reserve space for the hunk header (generous upper bound 48 bytes).
		var kept []diffOp
		used := 48
		oc, nc := 0, 0
		for _, op := range h.ops {
			need := 1 + len(op.text) + 1
			if op.noNL {
				need += len(`\ No newline at end of file`) + 1
			}
			if used+need > avail {
				break
			}
			used += need
			kept = append(kept, op)
			switch op.kind {
			case diffEqual:
				oc++
				nc++
			case diffDelete:
				oc++
			case diffInsert:
				nc++
			}
		}
		if len(kept) > 0 {
			subOldStart := h.oldStart
			subNewStart := h.newStart
			if oc == 0 && h.oldCount > 0 {
				subOldStart--
			}
			if nc == 0 && h.newCount > 0 {
				subNewStart--
			}
			subHunk := diffHunk{
				oldStart: subOldStart,
				oldCount: oc,
				newStart: subNewStart,
				newCount: nc,
				ops:      kept,
			}
			out.WriteString(fmt.Sprintf("@@ -%s +%s @@\n", formatHunkRange(subHunk.oldStart, subHunk.oldCount), formatHunkRange(subHunk.newStart, subHunk.newCount)))
			for _, ln := range renderHunkLines(subHunk) {
				out.WriteString(ln)
				out.WriteByte('\n')
			}
		} else {
			// Single giant line exceeds patchMax: truncate on UTF-8 rune boundary.
			out.WriteString(trimUTF8(hunkText, avail))
		}
		break
	}
	return out.String(), added, removed, truncated, nil
}
