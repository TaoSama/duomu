package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// B1 rolling compress and project timeline constants.
const (
	kbLaneProjectRefresh = "project_refresh"

	kbCompressFirstLookbackDays = 30
	kbProjectLogRecentLimit     = 40
	kbProjectRecentChatsLimit   = 8
	kbProjectRefreshBatch       = 3
	kbProjectRewriteMaxTokens   = 8000
	kbProjectRefreshTimeout     = 6 * time.Minute
)

func kbProjectLogPath(projectID string) string {
	return "projects/" + kbSafeID(projectID) + "/log.md"
}

type kbStoredOutboxRow struct {
	CreatedAt int64
	EventID   string
	Event     kbEvent
}

// storedKBOutboxRowsForObject returns all stored outbox rows owned by objectID
// in chronological (created_at, event_id) order so rolling compress can slice
// strictly after (covered_ts, covered_event_id).
func storedKBOutboxRowsForObject(q kbQuerier, objectID string) ([]kbStoredOutboxRow, error) {
	receiptRows, err := q.Query(`SELECT source,ref,line_hash FROM kb_receipts WHERE object_id=?`, objectID)
	if err != nil {
		return nil, err
	}
	owned := map[kbReceiptKey]bool{}
	for receiptRows.Next() {
		var k kbReceiptKey
		if err := receiptRows.Scan(&k.Source, &k.Ref, &k.LineHash); err != nil {
			receiptRows.Close()
			return nil, err
		}
		owned[k] = true
	}
	receiptRows.Close()
	if err := receiptRows.Err(); err != nil {
		return nil, err
	}
	rows, err := q.Query(`WITH owned_refs AS (
			SELECT DISTINCT source,ref FROM kb_receipts WHERE object_id=?
		)
		SELECT p.created_at, p.event_id, p.payload_json FROM owned_refs r
		JOIN kb_outbox p ON p.source=r.source AND p.ref=r.ref
		WHERE p.`+storedOutboxClause+` ORDER BY p.created_at, p.event_id`, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbStoredOutboxRow
	for rows.Next() {
		var r kbStoredOutboxRow
		var payload string
		if err := rows.Scan(&r.CreatedAt, &r.EventID, &payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(payload), &r.Event); err != nil {
			continue
		}
		key := kbReceiptKey{Source: r.Event.Source, Ref: r.Event.Ref, LineHash: kbHash(r.Event.Source, r.Event.Ref, r.Event.MsgID, r.Event.Text)}
		if owned[key] {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

type kbCompressBatch struct {
	news        string
	lastTS      int64
	lastEventID string
	lastOffset  int
	hasMore     bool
	singlePass  bool
}

// kbCutUTF8Chunk slices a non-empty valid UTF-8 prefix of s whose byte length
// is at most limit, preferring to break right after a newline in the trailing
// 20% of the window so long documents and logs split cleanly without dropping
// or splitting characters.
func kbCutUTF8Chunk(s string, limit int) string {
	if limit <= 0 || len(s) == 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	if end == 0 {
		_, size := utf8.DecodeRuneInString(s)
		return s[:size]
	}
	minBreak := end - end/5
	if nl := strings.LastIndexByte(s[:end], '\n'); nl >= minBreak && nl+1 > 0 {
		return s[:nl+1]
	}
	return s[:end]
}

// rollingCompressNews returns the bounded incremental message batch since
// (covered_ts, covered_event_id, covered_offset) or the last 30 days on first
// compress. An overlong single event (> kbJobInputMaxBytes) is chunked by byte
// offset across batches so its tail is never skipped.
func (in *kbIngest) rollingCompressNews(q kbRowAndMultiQuerier, obj *kbObject) (kbCompressBatch, error) {
	meta, err := loadKBEntityMeta(q, obj.ID)
	if err != nil {
		return kbCompressBatch{}, err
	}
	rows, err := storedKBOutboxRowsForObject(q, obj.ID)
	if err != nil {
		return kbCompressBatch{}, err
	}
	batch := kbCompressBatch{lastTS: meta.CoveredTS, lastEventID: meta.CoveredEventID, lastOffset: meta.CoveredOffset}
	hasCursor := meta.CoveredTS > 0 || meta.CoveredEventID != ""
	cutoff := in.engine.clock().AddDate(0, 0, -kbCompressFirstLookbackDays)
	var lines []string
	totalBytes := 0
	for i, r := range rows {
		startOffset := 0
		if hasCursor {
			if r.CreatedAt < meta.CoveredTS || (r.CreatedAt == meta.CoveredTS && r.EventID < meta.CoveredEventID) {
				continue
			}
			if r.CreatedAt == meta.CoveredTS && r.EventID == meta.CoveredEventID {
				if meta.CoveredOffset <= 0 {
					continue
				}
				startOffset = meta.CoveredOffset
			}
		} else if !r.Event.At.IsZero() && r.Event.At.Before(cutoff) {
			continue
		}
		fullLine := strings.TrimSpace(kbLineWithFallback(r.Event, r.CreatedAt))
		if fullLine == "" || startOffset >= len(fullLine) {
			continue
		}
		remaining := fullLine[startOffset:]
		if len(lines) > 0 && totalBytes+len(remaining)+1 > kbJobInputMaxBytes {
			batch.hasMore = true
			break
		}
		if len(lines) == 0 && len(remaining) > kbJobInputMaxBytes {
			chunk := kbCutUTF8Chunk(remaining, kbJobInputMaxBytes)
			lines = append(lines, chunk)
			totalBytes = len(chunk)
			batch.lastTS = r.CreatedAt
			batch.lastEventID = r.EventID
			nextOffset := startOffset + len(chunk)
			if nextOffset < len(fullLine) {
				batch.lastOffset = nextOffset
				batch.hasMore = true
			} else {
				batch.lastOffset = 0
				// Check if any subsequent event still remains after this one.
				for _, next := range rows[i+1:] {
					if strings.TrimSpace(kbLineWithFallback(next.Event, next.CreatedAt)) != "" {
						batch.hasMore = true
						break
					}
				}
			}
			break
		}
		if len(lines) > 0 {
			totalBytes++
		}
		lines = append(lines, remaining)
		totalBytes += len(remaining)
		batch.lastTS = r.CreatedAt
		batch.lastEventID = r.EventID
		batch.lastOffset = 0
	}
	if len(lines) == 0 {
		// Fallback when search_docs was updated directly (e.g. unit fixtures)
		// or no messages fall within the incremental slice.
		var body string
		err := q.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:"+obj.Kind+":"+obj.ID).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		batch.news = truncateUTF8Bytes(body, kbJobInputMaxBytes)
		return batch, err
	}
	batch.news = strings.Join(lines, "\n")
	return batch, nil
}

// kbAppendProjectLogTx appends one timeline entry to kb_project_log unless an
// identical (project_id, source_id, input_hash, entry_text) line is already recorded.
func kbAppendProjectLogTx(tx *sql.Tx, projectID, sourceID, sourceName, inputHash, entryText string, at int64) (bool, error) {
	entryText = kbOneLine(entryText)
	if projectID == "" || entryText == "" {
		return false, nil
	}
	var exists int
	err := tx.QueryRow(`SELECT 1 FROM kb_project_log
		WHERE project_id=? AND source_id=? AND input_hash=? AND entry_text=? LIMIT 1`,
		projectID, sourceID, inputHash, entryText).Scan(&exists)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	_, err = tx.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
		VALUES(?,?,?,?,?,?)`, projectID, sourceID, kbOneLine(sourceName), inputHash, entryText, at)
	return err == nil, err
}

type kbProjectLogRow struct {
	LogID      int64
	SourceID   string
	SourceName string
	EntryText  string
	CreatedAt  int64
}

func kbProjectLogRows(q kbQuerier, projectID string) ([]kbProjectLogRow, error) {
	rows, err := q.Query(`SELECT log_id, source_id, source_name, entry_text, created_at
		FROM kb_project_log WHERE project_id=? ORDER BY created_at ASC, log_id ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbProjectLogRow
	for rows.Next() {
		var r kbProjectLogRow
		if err := rows.Scan(&r.LogID, &r.SourceID, &r.SourceName, &r.EntryText, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func formatKBProjectLogLine(r kbProjectLogRow) string {
	ts := time.Unix(r.CreatedAt, 0).Format("2006-01-02 15:04")
	if r.SourceName != "" {
		return fmt.Sprintf("- %s · %s · %s", ts, r.SourceName, r.EntryText)
	}
	return fmt.Sprintf("- %s · %s", ts, r.EntryText)
}

func (in *kbIngest) materializeProjectLog(projectID string) error {
	rows, err := kbProjectLogRows(in.engine.db, projectID)
	if err != nil {
		return err
	}
	path := kbProjectLogPath(projectID)
	if len(rows) == 0 {
		if in.engine.store.exists(path) {
			return in.engine.store.remove(path)
		}
		return nil
	}
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(formatKBProjectLogLine(r))
		b.WriteByte('\n')
	}
	return in.engine.store.writeText(path, b.String())
}

// evolveCompressedProjectsTx applies project mentions returned by compress
// directly to project entities and their timelines, marking dirty projects for
// asynchronous profile rewrite (kbLaneProjectRefresh). When singlePass is true
// and the project's legacy distill watermark was already caught up (or brand
// new), advance the watermark with the appended row so switching back to legacy
// mode will not double-extract facts already distilled directly from raw text.
func (in *kbIngest) evolveCompressedProjectsTx(ctx context.Context, tx *sql.Tx, source *kbObject, inputHash string, payload json.RawMessage, importance string, tags []string, singlePass bool) ([]string, error) {
	var hits []kbCompressedProject
	if json.Unmarshal(payload, &hits) != nil || len(hits) == 0 {
		return nil, nil
	}
	known, err := kbGenerationProjects(tx)
	if err != nil {
		return nil, err
	}
	casual := kbIsCasualChat(importance, tags)
	now := in.engine.clock().Unix()
	var touched []string
	seen := map[string]bool{}
	for _, hit := range hits {
		if len(touched) >= kbProjectCandidateLimit {
			break
		}
		name := kbShownProjectName(hit.Name)
		if !kbShortText(name, 100) || kbProjectNameKey(name) == "" {
			continue
		}
		update := kbOneLine(hit.Update)
		match, exists := known.find(name, hit.Aliases)
		if exists {
			meta, err := loadKBEntityMeta(tx, match.ID)
			if err != nil {
				return nil, err
			}
			if meta.ProjectStatus == "ignored" {
				continue
			}
		} else {
			if casual || kbIsSinglePRorIssueFragment(name) || update == "" {
				continue
			}
		}
		var projectID, title string
		if exists {
			projectID, title = match.ID, match.Title
		} else {
			title = name
			projectID = "auto-project-" + kbHash(kbProjectNameKey(title))
			path, err := kbDerivedObjectPath(kbKindProject, projectID)
			if err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO kb_objects
				(object_id, kind, path, title, private, last_seen_at, updated_at)
				VALUES(?,?,?,?,1,?,?) ON CONFLICT(object_id) DO NOTHING`,
				projectID, kbKindProject, path, title, now, now); err != nil {
				return nil, err
			}
		}
		if seen[projectID] {
			continue
		}
		seen[projectID] = true

		// Respect trashed / sensitive / pinned manual projects.
		var status string
		var pinned, sensitive int
		if err := tx.QueryRowContext(ctx, `SELECT status, pinned, sensitive FROM kb_objects WHERE object_id=?`, projectID).
			Scan(&status, &pinned, &sensitive); err != nil {
			return nil, err
		}
		if status == kbObjectTrashed || sensitive != 0 {
			continue
		}
		active, err := kbInsertGeneratedLink(ctx, tx, projectID, source.ID, update)
		if err != nil {
			return nil, err
		}
		if !active {
			continue
		}
		if !strings.HasPrefix(projectID, "auto-project-") && pinned != 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET last_seen_at=?, updated_at=? WHERE object_id=?`,
			now, now, projectID); err != nil {
			return nil, err
		}
		meta, err := loadKBEntityMeta(tx, projectID)
		if err != nil {
			return nil, err
		}
		if hit.Kind == "long" || (hit.Kind == "short" && meta.ProjectKind == "") {
			meta.ProjectKind = hit.Kind
		}
		if meta.ProjectKind == "" {
			meta.ProjectKind = "short"
		}
		if meta.ProjectStatus == "" {
			meta.ProjectStatus = "active"
		}
		if !meta.isLocked("aliases") {
			incoming := hit.Aliases
			if kbNormName(hit.Name) != kbNormName(title) {
				incoming = append([]string{kbShownProjectName(hit.Name)}, incoming...)
			}
			meta.Aliases = kbAddProjectAliases(meta.Aliases, incoming, title, known.takenNames(projectID))
		}
		if !meta.isLocked("my_role") && strings.TrimSpace(hit.MyRole) != "" {
			meta.MyRole = kbOneLine(hit.MyRole)
		}
		if update != "" {
			var prevLogCount int
			if singlePass {
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM kb_project_log WHERE project_id=?`, projectID).Scan(&prevLogCount); err != nil {
					return nil, err
				}
			}
			appended, err := kbAppendProjectLogTx(tx, projectID, source.ID, source.Title, inputHash, update, now)
			if err != nil {
				return nil, err
			}
			if appended {
				meta.Dirty = true
				if meta.ProjectStatus == "done" && !meta.isLocked("status") {
					meta.ProjectStatus = "active"
				}
				if singlePass {
					prevMark := kbParseProjectDistillMark(meta.DistillMark, false)
					if prevLogCount == 0 || prevMark >= prevLogCount {
						meta.DistillMark = fmt.Sprint(prevLogCount + 1)
						meta.DistillAt = now
					}
				}
			}
		}
		meta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, meta); err != nil {
			return nil, err
		}
		if _, err := kbLinkChatPeopleToProjectTx(ctx, tx, source.ID, projectID, now); err != nil {
			return nil, err
		}
		touched = append(touched, projectID)
	}
	return touched, nil
}

// scheduleProjectRefresh enqueues kbLaneProjectRefresh for up to
// kbProjectRefreshBatch dirty projects, highest relevance first. Any existing
// job (including failed/done) for the same frozen snapshot hash blocks
// re-enqueue until new evidence arrives or the user explicitly retries.
func (in *kbIngest) scheduleProjectRefresh() error {
	ids, err := kbStringColumn(in.engine.db.Query(`SELECT o.object_id FROM kb_objects o
		JOIN kb_entity_meta m ON m.object_id=o.object_id
		WHERE o.kind='project' AND o.status IN ('active','fading') AND o.sensitive=0
			AND m.dirty=1 AND COALESCE(m.project_status,'active') NOT IN ('ignored','merged')
			AND (o.object_id LIKE 'auto-project-%' OR o.pinned=0)
			AND NOT EXISTS (`+kbProjectPartialSummary+` AND l.from_id=o.object_id)
			AND NOT EXISTS (SELECT 1 FROM kb_jobs j WHERE j.object_id=o.object_id
				AND j.lane=? AND j.status IN ('pending','running'))
		ORDER BY m.relevance DESC, o.updated_at DESC, o.object_id
		LIMIT 20`, kbLaneProjectRefresh))
	if err != nil {
		return err
	}
	scheduled := 0
	for _, id := range ids {
		if scheduled >= kbProjectRefreshBatch {
			break
		}
		snap, err := in.projectRefreshSnapshotHash(in.engine.db, id)
		if err != nil {
			return err
		}
		var already int
		if err := in.engine.db.QueryRow(`SELECT count(*) FROM kb_jobs
			WHERE object_id=? AND lane=? AND input_hash=?`, id, kbLaneProjectRefresh, snap).Scan(&already); err != nil {
			return err
		}
		if already > 0 {
			continue
		}
		if err := in.enqueueJob(kbLaneProjectRefresh, id, snap); err != nil {
			return err
		}
		scheduled++
	}
	return nil
}

type kbProjectRefreshPayload struct {
	Input        KBProjectInput
	SnapshotHash string
}

type kbRowAndMultiQuerier interface {
	kbQuerier
	kbRowQuerier
}

func (in *kbIngest) buildProjectRefreshInput(q kbRowAndMultiQuerier, projectID string) (kbProjectRefreshPayload, error) {
	var partial bool
	if err := q.QueryRow(`SELECT EXISTS (`+kbProjectPartialSummary+` AND l.from_id=?)`, projectID).Scan(&partial); err != nil {
		return kbProjectRefreshPayload{}, err
	}
	if partial {
		return kbProjectRefreshPayload{}, errKBProjectCompressPending
	}
	obj, err := scanKBObject(q.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, projectID))
	if err != nil {
		return kbProjectRefreshPayload{}, err
	}
	meta, err := loadKBEntityMeta(q, projectID)
	if err != nil {
		return kbProjectRefreshPayload{}, err
	}
	logRows, err := kbProjectLogRows(q, projectID)
	if err != nil {
		return kbProjectRefreshPayload{}, err
	}
	var lastLogID int64
	if len(logRows) > 0 {
		lastLogID = logRows[len(logRows)-1].LogID
	}
	start := max(0, len(logRows)-kbProjectLogRecentLimit)
	recentLogs := make([]string, 0, len(logRows)-start)
	for _, r := range logRows[start:] {
		recentLogs = append(recentLogs, formatKBProjectLogLine(r))
	}

	// Load up to kbProjectRecentChatsLimit most recently compressed linked chats.
	chatRows, err := q.Query(`SELECT c.object_id, c.kind, c.path, c.title
		FROM kb_links l
		JOIN kb_objects c ON c.object_id=l.to_id
		LEFT JOIN kb_entity_meta cm ON cm.object_id=c.object_id
		WHERE l.from_id=? AND l.relation=? AND l.state=?
			AND c.kind IN ('chat','doc') AND c.status IN ('active','fading') AND c.sensitive=0
			AND (c.expire_at=0 OR c.expire_at>unixepoch())
		ORDER BY COALESCE(cm.compressed_at, c.updated_at) DESC, c.object_id
		LIMIT ?`, projectID, kbDerivedLinkRelation, kbLinkActive, kbProjectRecentChatsLimit)
	if err != nil {
		return kbProjectRefreshPayload{}, err
	}
	var chats []KBChatRef
	for chatRows.Next() {
		var cid, ckind, cpath, ctitle string
		if err := chatRows.Scan(&cid, &ckind, &cpath, &ctitle); err != nil {
			chatRows.Close()
			return kbProjectRefreshPayload{}, err
		}
		summary := ""
		if b, rErr := in.engine.store.readText(summaryPathFor(&kbObject{ID: cid, Kind: ckind, Path: cpath})); rErr == nil {
			summary = truncateUTF8Bytes(strings.TrimSpace(string(b)), 2000)
		}
		if summary != "" {
			label := strings.TrimSpace(ctitle)
			if label == "" {
				label = cid
			}
			chats = append(chats, KBChatRef{ID: label, State: "open", Summary: summary})
		}
	}
	chatRows.Close()
	if err := chatRows.Err(); err != nil {
		return kbProjectRefreshPayload{}, err
	}

	prevSummary := ""
	if b, rErr := in.engine.store.readText(summaryPathFor(obj)); rErr == nil {
		prevSummary = strings.TrimSpace(string(b))
	} else if !errors.Is(rErr, os.ErrNotExist) {
		return kbProjectRefreshPayload{}, rErr
	}
	pinned := ""
	if note, nErr := in.engine.store.readNote(projectID); nErr == nil {
		pinned = strings.TrimSpace(note)
	}
	kind := meta.ProjectKind
	if kind != "short" && kind != "long" {
		kind = "short"
	}
	input := KBProjectInput{
		Language: kbLangChinese,
		Name:     obj.Title,
		Kind:     kind,
		Aliases:  meta.Aliases,
		Tags:     meta.Tags,
		Summary:  prevSummary,
		Pinned:   pinned,
		Log:      recentLogs,
		Chats:    chats,
	}
	rendered, err := RenderKBProjectInput(input)
	if err != nil {
		return kbProjectRefreshPayload{}, err
	}
	snap := kbHash(
		obj.Title, obj.Status, fmt.Sprint(obj.Revision), fmt.Sprint(lastLogID),
		fmt.Sprint(len(logRows)), strings.Join(meta.LockedFields, ","),
		meta.ProjectStatus, rendered,
	)
	return kbProjectRefreshPayload{Input: input, SnapshotHash: snap}, nil
}

func (in *kbIngest) projectRefreshSnapshotHash(q kbRowAndMultiQuerier, projectID string) (string, error) {
	payload, err := in.buildProjectRefreshInput(q, projectID)
	if err != nil {
		return "", err
	}
	return payload.SnapshotHash, nil
}

type kbProjectRefreshResult struct {
	Summary    string   `json:"summary"`
	OneLine    string   `json:"one_line"`
	Goal       string   `json:"goal"`
	Kind       string   `json:"kind"`
	Status     string   `json:"status"`
	Importance string   `json:"importance"`
	Relevance  int      `json:"relevance"`
	Tags       []string `json:"tags"`
	Keywords   []string `json:"keywords"`
}

func (in *kbIngest) generateProjectRefresh(ctx context.Context, proj *kbObject) (json.RawMessage, error) {
	payload, err := in.buildProjectRefreshInput(in.engine.db, proj.ID)
	if err != nil {
		return nil, err
	}
	system, err := RenderKBProjectSystem(kbLangChinese)
	if err != nil {
		return nil, err
	}
	user, err := RenderKBProjectInput(payload.Input)
	if err != nil {
		return nil, err
	}
	raw, err := in.engine.executor.CompleteJSON(ctx, kbModelRequest{
		Lane: kbLaneProjectRefresh, System: system, User: user, MaxTokens: kbProjectRewriteMaxTokens,
		responsesOutput: kbProjectRewriteResponsesOutput,
	})
	if err != nil {
		return nil, err
	}
	var res kbProjectRefreshResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, kbInvalidResult{errKBProjectRefreshFields}
	}
	limit := 1500
	if res.Kind == "long" || payload.Input.Kind == "long" {
		limit = 2500
	}
	res.Summary = strings.TrimSpace(res.Summary)
	if res.Summary == "" {
		return nil, kbInvalidResult{errKBProjectRefreshEmptySummary}
	}
	res.Summary = clipRunesPreserveLines(res.Summary, limit)
	envelope := struct {
		SnapshotHash string                 `json:"snapshot_hash"`
		Result       kbProjectRefreshResult `json:"result"`
	}{SnapshotHash: payload.SnapshotHash, Result: res}
	return json.Marshal(envelope)
}

// applyProjectRefresh commits a rewritten project profile only if the frozen
// input snapshot (meta, timeline, rendered input) is unchanged since generation.
func (in *kbIngest) applyProjectRefresh(ctx context.Context, job kbJob, proj *kbObject, raw json.RawMessage) error {
	var envelope struct {
		SnapshotHash string                 `json:"snapshot_hash"`
		Result       kbProjectRefreshResult `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return kbInvalidResult{errKBProjectRefreshFields}
	}
	tx, err := in.engine.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	fresh, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, proj.ID))
	if err != nil {
		return err
	}
	if fresh.Status == kbObjectTrashed || fresh.Sensitive {
		return errKBGenerationIneligible
	}
	currentSnap, err := in.projectRefreshSnapshotHash(tx, proj.ID)
	if err != nil {
		return err
	}
	if currentSnap != envelope.SnapshotHash {
		// Frozen snapshot check failed: keep dirty=1 so next round rewrites.
		if err := completeKBClaim(tx, job); err != nil {
			return err
		}
		return tx.Commit()
	}
	meta, err := loadKBEntityMeta(tx, proj.ID)
	if err != nil {
		return err
	}
	res := envelope.Result
	if !meta.isLocked("one_line") && strings.TrimSpace(res.OneLine) != "" {
		meta.OneLine = kbOneLine(res.OneLine)
	}
	if !meta.isLocked("goal") && strings.TrimSpace(res.Goal) != "" {
		meta.Goal = kbOneLine(res.Goal)
	}
	if !meta.isLocked("kind") && (res.Kind == "short" || res.Kind == "long") {
		if meta.ProjectKind != "long" || res.Kind == "long" {
			meta.ProjectKind = res.Kind
		}
	}
	if !meta.isLocked("status") && (res.Status == "active" || res.Status == "paused" || res.Status == "done") {
		// Once done, a profile rewrite never reopens the project to active;
		// only new timeline progress does.
		if meta.ProjectStatus != "done" || res.Status == "done" {
			meta.ProjectStatus = res.Status
		}
	}
	if !meta.isLocked("importance") && slices.Contains(kbAllowedImportance, res.Importance) {
		meta.Importance = res.Importance
	}
	if !meta.isLocked("relevance") && res.Relevance >= 0 && res.Relevance <= 100 {
		meta.Relevance = res.Relevance
	}
	if !meta.isLocked("tags") && len(res.Tags) > 0 {
		meta.Tags = kbAddUnique(nil, res.Tags...)
	}
	if !meta.isLocked("keywords") && len(res.Keywords) > 0 {
		meta.Keywords = kbAddUnique(nil, res.Keywords...)
	}
	now := in.engine.clock().Unix()
	meta.Dirty = false
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE kb_objects SET output_hash=?, revision=revision+1, updated_at=? WHERE object_id=?`,
		kbHash(res.Summary), now, proj.ID); err != nil {
		return err
	}
	if !meta.isLocked("summary") {
		doc := searchDoc{
			DocID: "kb:" + kbKindProject + ":" + proj.ID, Kind: searchKindKB,
			Title: fresh.Title, Body: res.Summary, TS: now,
			RouteJSON: kbRouteJSON(fresh, kbEvent{}),
		}.withHash()
		if err := upsertSearchDoc(tx, doc); err != nil {
			return err
		}
	}
	if err := completeKBClaim(tx, job); err != nil {
		return err
	}
	if !meta.isLocked("summary") {
		if err := in.engine.store.writeText(summaryPathFor(fresh), res.Summary); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := in.materializeProjectLog(proj.ID); err != nil {
		log.Printf("knowledge-base: materialize project log %s: %v", proj.ID, err)
	}
	return nil
}
