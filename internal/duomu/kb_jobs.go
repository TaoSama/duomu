package duomu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// Job lanes.
const (
	kbLaneCompress = "compress"
	kbLaneItems    = "items"
	kbLaneProject  = "project"
	kbLaneTopic    = "topic"
)

const (
	kbJobPending       = "pending"
	kbJobRunning       = "running"
	kbJobDone          = "done"
	kbJobFailed        = "failed"
	kbJobSkipped       = "skipped"
	kbJobMaxAttempts   = 5
	kbJobInputMaxBytes = 24 << 10
)

const (
	kbJobLeaseSeconds          = 120
	kbProjectJobLeaseSeconds   = 365
	kbJobDeadlineMarginSeconds = 5
)

// Project discovery and candidate rewrites run serially within one job.
// Derive the generation deadline from the lease to leave time to settle.
func kbJobLeaseSecondsForLane(lane string) int64 {
	switch lane {
	case kbLaneProject, kbLaneProjectRefresh:
		return kbProjectJobLeaseSeconds
	case kbLaneTopicMerge:
		return kbTopicMergeLeaseSeconds
	default:
		return kbJobLeaseSeconds
	}
}

// kbJob is one unit of model-driven work with a frozen input fingerprint.
type kbJob struct {
	ID                string
	Lane              string
	ObjectID          string
	DedupeKey         string
	Status            string
	Attempt           int
	NextRunAt         int64
	LeaseUntil        int64
	InputHash         string
	LastError         string
	projectPromptHash string // In-memory only. Recheck visible evidence when committing model output.
}

// Only the newest derived-object job represents the current attempt:
// project_refresh, topic_merge and project->topic distill carry a snapshot
// hash rather than a raw-source o.input_hash.
const kbLatestDerivedJob = `NOT EXISTS (SELECT 1 FROM kb_jobs newer
	WHERE newer.lane=j.lane AND newer.object_id=j.object_id AND newer.rowid>j.rowid)`

// enqueueJob inserts a job unless an identical live job (same lane, object
// and frozen input hash) is already pending or running. Terminal jobs never
// block a new input.
func (in *kbIngest) enqueueJob(lane, objectID, inputHash string) error {
	if !in.engine.isOn() {
		return errKBOff
	}
	now := time.Now().Unix()
	id := lane + "-" + kbSafeID(objectID) + "-" + randomToken()[:8]
	_, err := in.engine.db.Exec(`INSERT OR IGNORE INTO kb_jobs
		(job_id,lane,object_id,dedupe_key,status,attempt,next_run_at,lease_until,input_hash,last_error,created_at,updated_at)
		VALUES(?,?,?,?,?,0,0,0,?,'',?,?)`,
		id, lane, objectID, lane+":"+objectID+":"+inputHash, kbJobPending, inputHash, now, now)
	return err
}

// runDueJobs leases and processes due jobs. A nil/unbound executor leaves
// pending jobs untouched so deterministic features are never blocked.
func (in *kbIngest) runDueJobs(ctx context.Context, limit int) error {
	if !in.engine.isOn() {
		return nil
	}
	if in.engine.executor == nil {
		return nil
	}
	if _, production := in.engine.executor.(*kbSmallModelExecutor); production && !in.generationBound() {
		return nil
	}
	if limit <= 0 {
		limit = 10
	}
	now := time.Now().Unix()
	// A worker that died while holding a lease has no one to release it;
	// expire the lease so the job becomes schedulable again.
	if _, err := in.engine.db.Exec(`UPDATE kb_jobs SET status=?, lease_until=0 WHERE status=? AND lease_until>0 AND lease_until<?`,
		kbJobPending, kbJobRunning, now); err != nil {
		return err
	}
	rows, err := in.engine.db.Query(`SELECT job_id,lane,object_id,dedupe_key,status,attempt,next_run_at,lease_until,input_hash,last_error,created_at,updated_at
		FROM kb_jobs WHERE status=? AND next_run_at<=?
			AND (job_id NOT GLOB ? OR job_id IN (
				SELECT j.job_id FROM kb_jobs j JOIN kb_objects o ON o.object_id=j.object_id
                WHERE j.status='pending' AND j.next_run_at<=? AND j.job_id GLOB ?
                    AND (o.kind='project' OR (j.input_hash=o.input_hash AND (
                        SELECT c.status FROM kb_jobs c WHERE c.object_id=j.object_id
                        AND c.lane='compress' AND c.input_hash=j.input_hash
                        ORDER BY c.rowid DESC LIMIT 1)='done'))
				ORDER BY j.created_at, j.job_id LIMIT ?
			))
			AND (lane<>'project_refresh' OR NOT EXISTS (`+kbProjectPartialSummary+` AND l.from_id=kb_jobs.object_id))
		ORDER BY created_at, lane, job_id LIMIT ?`, kbJobPending, now, kbTopicRepairPrefix+"*", now, kbTopicRepairPrefix+"*", kbTopicRepairsPerTick, limit)
	if err != nil {
		return err
	}
	var jobs []kbJob
	for rows.Next() {
		var j kbJob
		var createdAt, updatedAt int64
		if err := rows.Scan(&j.ID, &j.Lane, &j.ObjectID, &j.DedupeKey, &j.Status, &j.Attempt, &j.NextRunAt, &j.LeaseUntil, &j.InputHash, &j.LastError, &createdAt, &updatedAt); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, j := range jobs {
		if in.engine.recoveryBudgetSpent() || in.engine.awaitingRoute() {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Atomic claim: the status guard makes sure only one worker can win,
		// even if two schedulers selected the same row.
		now = time.Now().Unix()
		j.LeaseUntil = now + kbJobLeaseSecondsForLane(j.Lane)
		res, err := in.engine.db.Exec(`UPDATE kb_jobs SET status=?, lease_until=?, updated_at=? WHERE job_id=? AND status=?`,
			kbJobRunning, j.LeaseUntil, now, j.ID, kbJobPending)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			continue
		}
		j.Status = kbJobRunning
		in.processJob(ctx, j)
	}
	return nil
}

// processJob runs one lane with the frozen-commit protocol: a result is only
// applied if the object's input hash is unchanged, so concurrent edits win.
func (in *kbIngest) processJob(ctx context.Context, j kbJob) {
	store := &kbObjectStore{db: in.engine.db}
	obj, err := store.get(j.ObjectID)
	if errors.Is(err, sql.ErrNoRows) {
		in.finishJob(j.ID, kbJobFailed, "object removed", time.Now().Unix())
		return
	}
	if err != nil {
		in.backoffJob(j, kbStorageError{err})
		return
	}
	// Frozen-commit guard for raw-source lanes: the world this job was built for must still match.
	isRawLane := j.Lane == kbLaneCompress || j.Lane == kbLaneProject || (j.Lane == kbLaneTopic && kbRawKinds[obj.Kind])
	if isRawLane && obj.InputHash != "" && j.InputHash != "" && obj.InputHash != j.InputHash {
		in.finishJob(j.ID, kbJobFailed, "stale input", time.Now().Unix())
		return
	}

	e := in.engine
	e.mu.Lock()
	cfg, rules := e.settings, e.rules
	timeout := time.Duration(kbJobLeaseSecondsForLane(j.Lane)-kbJobDeadlineMarginSeconds) * time.Second
	jobCtx, cancel := context.WithTimeout(ctx, timeout)
	e.cancelModel = cancel
	e.mu.Unlock()
	defer func() {
		cancel()
		e.mu.Lock()
		e.cancelModel = nil
		e.mu.Unlock()
	}()

	if obj.Status == kbObjectTrashed {
		in.deferJob(j.ID, kbUnboundBackoff)
		return
	}
	if isRawLane {
		if err := in.generationEligible(obj, rules); err != nil {
			if errors.Is(err, errKBGenerationIneligible) {
				in.skipJob(j.ID, rules.Version)
			} else {
				in.backoffJob(j, kbStorageError{err})
			}
			return
		}
	} else if obj.Sensitive || (obj.ExpireAt > 0 && obj.ExpireAt <= time.Now().Unix()) {
		in.skipJob(j.ID, rules.Version)
		return
	}
	if jobCtx.Err() != nil || !cfg.Enabled {
		in.deferJob(j.ID, 0)
		return
	}
	var raw json.RawMessage
	var batch kbCompressBatch
	repair := strings.HasPrefix(j.ID, kbTopicRepairPrefix)
	// Reconcile queued/retrying legacy kbLaneTopic jobs against current coverage
	// before making any model call so mode switches never double-extract.
	if j.Lane == kbLaneTopic && !repair {
		covered, covErr := in.kbTopicSourceAlreadyCoveredTx(in.engine.db, obj, cfg.BackfillDistill)
		if covErr != nil {
			in.backoffJob(j, kbStorageError{covErr})
			return
		}
		if covered {
			in.finishJob(j.ID, kbJobSkipped, "already covered", time.Now().Unix())
			return
		}
	}
	effectiveSinglePass := !cfg.LegacyExtract
	pinnedMode := false
	if j.Lane == kbLaneCompress {
		if meta, mErr := loadKBEntityMeta(in.engine.db, obj.ID); mErr == nil {
			switch meta.CompressMode {
			case kbCompressModeLegacy:
				effectiveSinglePass = false
				pinnedMode = true
			case kbCompressModeLegacyNeedsDistill:
				// If a new message arrived before the queued legacy topic job
				// ran, run this compress in legacy mode so the merged summary
				// still drains once via kbLaneTopic without losing prior facts.
				if meta.DistillMark != obj.OutputHash {
					effectiveSinglePass = false
					pinnedMode = true
				}
			case kbCompressModeSinglePass:
				effectiveSinglePass = true
				pinnedMode = true
			}
		}
	}
	if repair || (j.Lane == kbLaneTopic && obj.Kind == kbKindProject) {
		system, user, tokens, renderErr := in.renderTopicInput(obj, repair)
		if renderErr != nil {
			in.backoffJob(j, kbStorageError{renderErr})
			return
		}
		if obj.Kind == kbKindProject {
			if user == "" {
				in.skipJob(j.ID, rules.Version)
				return
			}
			j.projectPromptHash = kbHash(user)
		}
		if repair {
			allowed, quotaErr := in.reserveTopicRepair()
			if quotaErr != nil {
				in.backoffJob(j, kbStorageError{quotaErr})
				return
			}
			if !allowed {
				now := in.engine.clock().UTC()
				in.deferJob(j.ID, now.Truncate(24*time.Hour).Add(24*time.Hour).Sub(now))
				return
			}
		}
		raw, err = in.engine.executor.CompleteJSON(jobCtx, kbModelRequest{
			Lane: j.Lane, System: system, User: user, MaxTokens: tokens,
			responsesOutput: kbTopicResponsesOutput,
		})
	} else {
		raw, batch, err = in.generate(jobCtx, j.Lane, obj, effectiveSinglePass)
	}
	if e.retryOnNextChannel(j.ID, err) {
		in.deferJob(j.ID, kbChannelRetryWait)
		return
	}
	if jobCtx.Err() != nil {
		if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
			in.backoffJob(j, jobCtx.Err())
		} else {
			in.deferJob(j.ID, 0)
		}
		return
	}
	if errors.Is(err, errKBProjectCompressPending) {
		in.deferJob(j.ID, 0)
		return
	}
	if errors.Is(err, errKBModelUnbound) {
		in.deferJob(j.ID, kbUnboundBackoff)
		return
	}
	if err != nil {
		in.backoffJob(j, err)
		return
	}

	e.mu.Lock()
	if jobCtx.Err() != nil || !e.canRun() || !e.settings.Enabled || e.status != kbStatusOn ||
		cfg.ProviderID != e.settings.ProviderID || cfg.Model != e.settings.Model || rules.Version != e.rules.Version {
		e.mu.Unlock()
		in.deferJob(j.ID, 0)
		return
	}
	// If mode switched from legacy to single-pass while an unpinned chunk-1
	// legacy compress job was in flight, defer without committing so the next
	// tick re-runs in single-pass mode. Already-pinned multi-chunk legacy
	// generations finish in legacy mode and drain via legacy_needs_distill.
	if j.Lane == kbLaneCompress && !pinnedMode && !batch.singlePass && !e.settings.LegacyExtract {
		e.mu.Unlock()
		in.deferJob(j.ID, 0)
		return
	}
	if _, production := e.executor.(*kbSmallModelExecutor); production &&
		!e.hasModel(cfg) {
		e.mu.Unlock()
		in.deferJob(j.ID, 0)
		return
	}
	switch j.Lane {
	case kbLaneCompress:
		err = in.applyCompressBatch(j, obj, raw, batch)
	case kbLaneProjectRefresh:
		err = in.applyProjectRefresh(jobCtx, j, obj, raw)
	case kbLaneTopicMerge:
		err = in.applyTopicMerge(jobCtx, j, obj, raw)
	default:
		err = in.applyGeneratedWith(jobCtx, j, obj, raw, e.settings.BackfillDistill)
	}
	e.mu.Unlock()
	if errors.Is(err, errKBStaleClaim) {
		return
	}
	if errors.Is(err, errKBProjectCompressPending) {
		in.deferJob(j.ID, 0)
		return
	}
	if errors.Is(err, errKBGenerationIneligible) {
		in.skipJob(j.ID, rules.Version)
		return
	}
	if errors.Is(err, errKBCommitConflict) {
		in.backoffJob(j, err)
		return
	}
	if err != nil {
		in.backoffJob(j, kbStorageError{err})
		return
	}
	if j.LeaseUntil == 0 {
		in.finishJob(j.ID, kbJobDone, "", time.Now().Unix())
	}
	e.observeGeneration(j.ID, "")
	e.mu.Lock()
	delete(e.channelRetries, j.ID)
	e.mu.Unlock()
	e.publishArchiveChange()
}

// Settle against the same rules snapshot used to decide eligibility. A rules
// save clears older skips under this lock; an in-flight decision must not
// reintroduce one afterwards.
func (in *kbIngest) skipJob(id string, rulesVersion int64) {
	e := in.engine
	e.mu.Lock()
	defer e.mu.Unlock()
	if rulesVersion != e.rules.Version {
		in.deferJob(id, 0)
		return
	}
	in.finishJob(id, kbJobSkipped, "", time.Now().Unix())
}

func (in *kbIngest) generate(ctx context.Context, lane string, obj *kbObject, singlePass bool) (json.RawMessage, kbCompressBatch, error) {
	var raw json.RawMessage
	var batch kbCompressBatch
	var err error
	switch lane {
	case kbLaneProject:
		raw, err = in.generateProjects(ctx, obj)
	case kbLaneProjectRefresh:
		raw, err = in.generateProjectRefresh(ctx, obj)
	case kbLaneTopicMerge:
		raw, err = in.generateTopicMerge(ctx, obj)
	default:
		var system, user string
		var maxTokens int
		var respOut kbResponsesOutput
		system, user, maxTokens, respOut, batch, err = in.renderLane(lane, obj, singlePass)
		if err == nil {
			raw, err = in.engine.executor.CompleteJSON(ctx, kbModelRequest{
				Lane: lane, System: system, User: user, MaxTokens: maxTokens, responsesOutput: respOut,
			})
		}
	}
	return raw, batch, err
}

// kbPromptKind maps an archive object kind and stored chat metadata to the
// compress prompt's kind set (dm | group | bot | doc | pr | issue).
func (in *kbIngest) promptKindFor(obj *kbObject) string {
	if obj.Kind != kbKindChat && obj.Kind != kbKindDoc {
		return obj.Kind
	}
	events, err := storedKBEventsForObject(in.engine.db, obj.ID)
	if err == nil {
		for i := len(events) - 1; i >= 0; i-- {
			if obj.Kind == kbKindDoc {
				if events[i].ChatKind == "pr" || events[i].ChatKind == "issue" {
					return events[i].ChatKind
				}
				continue
			}
			switch events[i].ChatKind {
			case "group", "bot", "dm":
				return events[i].ChatKind
			}
		}
	}
	if obj.Kind == kbKindDoc {
		return "doc"
	}
	return "dm"
}

// renderLane builds the bounded prompt pair through the stage-0 templates.
func (in *kbIngest) renderLane(lane string, obj *kbObject, singlePass bool) (system, user string, maxTokens int, respOut kbResponsesOutput, batch kbCompressBatch, err error) {
	switch lane {
	case kbLaneTopic:
		system, user, maxTokens, err = in.renderTopic(obj)
		return system, user, maxTokens, kbTopicResponsesOutput, batch, err
	case kbLaneCompress:
		const language = kbLangChinese
		system, err = RenderKBCompressSystemMode(language, singlePass)
		if err != nil {
			return "", "", 0, respOut, batch, err
		}
		batch, err = in.rollingCompressNews(in.engine.db, obj)
		if err != nil {
			return "", "", 0, respOut, batch, err
		}
		batch.singlePass = singlePass
		prevSummary, err := in.engine.usableSummary(in.engine.db, obj)
		if err != nil {
			return "", "", 0, respOut, batch, err
		}
		knownProjects, err := kbKnownProjects(in.engine.db, in.engine.store)
		if err != nil {
			return "", "", 0, respOut, batch, err
		}
		var knownTopics []KBTopicRef
		if singlePass {
			knownTopics, err = kbKnownTopics(in.engine.db, kbTopicKnownLimit)
			if err != nil {
				return "", "", 0, respOut, batch, err
			}
		}
		tags, err := kbTopTags(in.engine.db, kbTopTagsLimit)
		if err != nil {
			return "", "", 0, respOut, batch, err
		}
		var pinned string
		if note, noteErr := in.engine.store.readNote(obj.ID); noteErr == nil {
			pinned = strings.TrimSpace(note)
		}
		user, err = RenderKBCompressInput(KBCompressInput{
			Language: language,
			Name:     obj.Title,
			Kind:     in.promptKindFor(obj),
			Projects: knownProjects,
			Topics:   knownTopics,
			Tags:     tags,
			Summary:  strings.TrimSpace(prevSummary),
			Pinned:   pinned,
			News:     batch.news,
		})
		if singlePass {
			maxTokens = kbCompressMaxTokens
			respOut = kbResponsesOutput{schema: kbCompressSinglePassResponseFormat, maxTokens: kbResponsesSinglePassMaxTokens}
		} else {
			maxTokens = kbCompressLegacyMaxTokens
			respOut = kbResponsesOutput{schema: kbCompressResponseFormat, maxTokens: kbResponsesSummaryMaxTokens}
		}
		return system, user, maxTokens, respOut, batch, err
	default:
		return "", "", 0, respOut, batch, errors.New("unknown kb lane " + lane)
	}
}

// objectBody loads the conversation aggregate as the bounded lane input. A
// database error surfaces instead of being swallowed, and the body is capped
// so the prompt size is always bounded.
func (in *kbIngest) objectBody(obj *kbObject) (string, error) {
	current, err := kbVisibleObject(in.engine.db, obj.ID)
	if err != nil {
		return "", err
	}
	if current.Kind == kbKindDoc {
		content, _, err := in.renderItemSummary(in.engine.db, current)
		if !errors.Is(err, sql.ErrNoRows) {
			return truncateUTF8Bytes(content, kbJobInputMaxBytes), err
		}
	}
	var body string
	err = in.engine.db.QueryRow(`SELECT body FROM search_docs WHERE doc_id=?`, "kb:"+current.Kind+":"+current.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return truncateUTF8Bytes(body, kbJobInputMaxBytes), nil
}

// kbCompressResult matches the three-language compress prompt contract:
// importance is a P0–P3 label and relevance is a 0–100 integer.
// Points is a pointer so single-pass mode distinguishes an explicit empty array
// ("points": []) from a missing "points" field.
type kbCompressResult struct {
	Summary    string               `json:"summary"`
	OneLine    string               `json:"one_line"`
	Importance string               `json:"importance"`
	Relevance  int                  `json:"relevance"`
	Tags       []string             `json:"tags"`
	Projects   json.RawMessage      `json:"projects"`
	People     []kbCompressedPerson `json:"people"`
	Points     *[]kbTopicPoint      `json:"points"`
}

var kbAllowedImportance = []string{"P0", "P1", "P2", "P3"}

func parseKBCompressResult(raw json.RawMessage, singlePass bool) (kbCompressResult, kbPointsParseReport, error) {
	var result kbCompressResult
	var ptReport kbPointsParseReport
	if err := json.Unmarshal(raw, &result); err != nil {
		return result, ptReport, kbInvalidResult{err}
	}
	if strings.TrimSpace(result.Summary) == "" {
		return result, ptReport, kbInvalidResult{errors.New("compress result missing summary")}
	}
	if !slices.Contains(kbAllowedImportance, result.Importance) {
		return result, ptReport, kbInvalidResult{errors.New("importance must be one of P0, P1, P2, P3")}
	}
	if result.Relevance < 0 || result.Relevance > 100 {
		return result, ptReport, kbInvalidResult{errors.New("relevance must be between 0 and 100")}
	}
	if singlePass {
		if result.Points == nil {
			return result, ptReport, kbInvalidResult{errors.New("compress result missing points")}
		}
		ptReport = kbValidateAndExpandTopicPoints(*result.Points)
	}
	return result, ptReport, nil
}

func (in *kbIngest) applyCompressBatch(j kbJob, obj *kbObject, raw json.RawMessage, batch kbCompressBatch) error {
	result, ptReport, err := parseKBCompressResult(raw, batch.singlePass)
	if err != nil {
		return err
	}
	// Lock the archive generation before writing its materialization. A
	// concurrent trash or forget either wins first or removes this result
	// afterwards, including the summary file.
	tx, err := in.engine.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := in.engine.clock().Unix()
	// Fields the model leaves out keep their value, so it must be a usable one:
	// the update below declares all of them current again.
	meta, err := kbReadMeta(tx, obj)
	if err != nil {
		return err
	}
	fallbackDay := ""
	if batch.lastTS > 0 {
		fallbackDay = time.Unix(batch.lastTS, 0).Format(time.DateOnly)
	}
	batchHash := kbHash(obj.ID, j.InputHash, fmt.Sprint(batch.lastTS), batch.lastEventID, fmt.Sprint(batch.lastOffset))

	// On partial point validation failure in single-pass mode, idempotently
	// persist accepted points and record anonymous rejection counts/reasons,
	// without advancing the compress cursor or completing the claim, so retry
	// recovers the unaccepted points without duplicating accepted ones.
	if batch.singlePass && ptReport.RejectedCount > 0 {
		var eligible int
		if err := tx.QueryRow(`SELECT count(*) FROM kb_objects AS o
			WHERE o.object_id=? AND o.input_hash=? AND `+kbLiveLinkTarget+` AND `+kbDocumentOriginVisible,
			obj.ID, j.InputHash).Scan(&eligible); err != nil {
			return err
		}
		if eligible == 0 {
			return fmt.Errorf("object changed before lane commit: %w", errKBCommitConflict)
		}
		var partialRerender map[string]string
		if len(ptReport.Accepted) > 0 {
			partialRerender, err = in.fileTopicPointListTx(context.Background(), tx, obj, ptReport.Accepted, fallbackDay, false, false)
			if err != nil {
				return err
			}
		}
		if err := kbRecordPointRejectionsTx(tx, batchHash, obj.ID, kbLaneCompress, len(ptReport.Accepted), ptReport.RejectedCount, ptReport.Reasons, now); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		in.flushTopicSummaries(partialRerender)
		return kbInvalidResult{fmt.Errorf("compress batch %s rejected %d point(s)", batchHash, ptReport.RejectedCount)}
	}

	newOutputHash := kbHash(string(raw))
	res, err := tx.Exec(`UPDATE kb_objects AS o SET output_hash=?, revision=revision+1, updated_at=?
		WHERE object_id=? AND input_hash=? AND `+kbLiveLinkTarget+` AND `+kbDocumentOriginVisible,
		newOutputHash, now, obj.ID, j.InputHash)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("object changed before lane commit: %w", errKBCommitConflict)
	}
	if !meta.isLocked("one_line") && strings.TrimSpace(result.OneLine) != "" {
		meta.OneLine = kbOneLine(result.OneLine)
	}
	if !meta.isLocked("importance") {
		meta.Importance = result.Importance
	}
	if !meta.isLocked("relevance") {
		meta.Relevance = result.Relevance
	}
	if !meta.isLocked("tags") && len(result.Tags) > 0 {
		meta.Tags = kbAddUnique(nil, result.Tags...)
	}
	meta.CompressedAt = now
	meta.CoveredTS = batch.lastTS
	meta.CoveredEventID = batch.lastEventID
	meta.CoveredOffset = batch.lastOffset
	if batch.hasMore {
		if batch.singlePass {
			meta.CompressMode = kbCompressModeSinglePass
		} else {
			meta.CompressMode = kbCompressModeLegacy
		}
	} else {
		if batch.singlePass {
			meta.CompressMode = ""
			meta.DistillMark = newOutputHash
			meta.DistillAt = now
		} else {
			meta.CompressMode = kbCompressModeLegacyNeedsDistill
		}
	}
	meta.UpdatedAt = now
	if err := saveKBEntityMetaTx(tx, meta); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE kb_entity_meta SET compress_partial=? WHERE object_id=?`, batch.hasMore, obj.ID); err != nil {
		return err
	}
	if err := storeKBCompressedProjects(tx, obj, j.InputHash, result.Projects); err != nil {
		return err
	}
	handleWrites, err := in.applyKBCompressPeopleTx(context.Background(), tx, obj, j.InputHash, result.People)
	if err != nil {
		return err
	}
	touchedProjects, err := in.evolveCompressedProjectsTx(context.Background(), tx, obj, j.InputHash, result.Projects, result.Importance, result.Tags, batch.singlePass)
	if err != nil {
		return err
	}
	syncedPeople, err := in.syncChatPeopleScoresTx(context.Background(), tx, obj, meta, now)
	if err != nil {
		return err
	}
	var rerenderTopics map[string]string
	if batch.singlePass && len(ptReport.Accepted) > 0 {
		rerenderTopics, err = in.fileTopicPointListTx(context.Background(), tx, obj, ptReport.Accepted, fallbackDay, false, false)
		if err != nil {
			return err
		}
	}
	status := kbJobDone
	if batch.hasMore {
		status = kbJobPending
	}
	if err := settleKBClaim(tx, j, status); err != nil {
		return err
	}
	if err := in.engine.store.writeText(summaryPathFor(obj), result.Summary); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	in.flushTopicSummaries(rerenderTopics)
	touchedPeople := map[string]bool{}
	for _, hw := range handleWrites {
		touchedPeople[hw.personID] = true
		if err := in.engine.store.recordPersonHandle(hw.personID, hw.source, hw.handleHash); err != nil {
			log.Printf("knowledge-base: record person handle %s: %v", hw.personID, err)
		}
	}
	for _, pid := range syncedPeople {
		touchedPeople[pid] = true
	}
	for pid := range touchedPeople {
		if err := in.writePersonSummary(pid); err != nil {
			log.Printf("knowledge-base: write person summary %s: %v", pid, err)
		}
	}
	for _, pid := range touchedProjects {
		if err := in.materializeProjectLog(pid); err != nil {
			log.Printf("knowledge-base: materialize project log %s: %v", pid, err)
		}
	}
	return nil
}

// summaryPathFor keeps the generation output next to its source material
// instead of forcing every kind under projects/.
func summaryPathFor(obj *kbObject) string {
	switch obj.Kind {
	case kbKindChat, kbKindDoc:
		if strings.HasSuffix(obj.Path, "/summary.md") {
			return obj.Path
		}
		if strings.HasSuffix(obj.Path, "/messages.md") {
			return strings.TrimSuffix(obj.Path, "messages.md") + "summary.md"
		}
		return strings.TrimSuffix(obj.Path, ".md") + "-summary.md"
	case kbKindTopic:
		return kbTopicSummaryPath(obj.ID)
	case kbKindPerson:
		return "people/" + kbSafeID(obj.ID) + "/summary.md"
	default:
		return "projects/" + kbSafeID(obj.ID) + "/summary.md"
	}
}

func (in *kbIngest) finishJob(id, status, lastError string, at int64) {
	if _, err := in.engine.db.Exec(`UPDATE kb_jobs SET status=?, last_error=?, lease_until=0, updated_at=? WHERE job_id=?`,
		status, lastError, at, id); err != nil {
		log.Printf("knowledge-base: finish job %s: %v", id, err)
	}
}

// kbUnboundBackoff spaces out re-claims while no model is configured.
const kbUnboundBackoff = 60 * time.Second

// deferJob parks a running job back into the pending queue with a cooldown.
func (in *kbIngest) deferJob(id string, d time.Duration) {
	next := time.Now().Add(d).Unix()
	if _, err := in.engine.db.Exec(`UPDATE kb_jobs SET status=?, lease_until=0, next_run_at=? WHERE job_id=?`,
		kbJobPending, next, id); err != nil {
		log.Printf("knowledge-base: defer job %s: %v", id, err)
	}
}

// backoffJob applies exponential backoff and gives up after the attempt cap,
// or immediately for non-retryable local storage/schema errors.
func (in *kbIngest) backoffJob(j kbJob, cause error) {
	failure := kbJobFailure(cause, time.Now().Unix())
	if failure.Reason != "" {
		log.Printf("knowledge-base: %s job failed: %s (upstream status %d): %s", j.Lane, failure.Code, failure.HTTPStatus, failure.Reason)
	} else {
		log.Printf("knowledge-base: %s job failed: %s (upstream status %d)", j.Lane, failure.Code, failure.HTTPStatus)
	}
	status, attempt, next := j.Status, j.Attempt, j.NextRunAt
	if attempt+1 >= kbJobMaxAttempts || (failure.Code == kbJobErrorStorage && isKBNonRetryableStorageError(cause)) {
		status = kbJobFailed
	} else {
		status, attempt = kbJobPending, attempt+1
		delay := time.Duration(1<<min(attempt, 6)) * 30 * time.Second
		next = failure.At + int64(delay.Seconds())
	}
	stored := failure.encode()
	failure.Response = nil
	// The archive may be forgotten or invalidated while a model call is in
	// flight. Write its response excerpt only if the same input still exists
	// (derived objects use snapshot hashes rather than o.input_hash).
	if _, err := in.engine.db.Exec(`UPDATE kb_jobs
		SET status=?, attempt=?, next_run_at=?, lease_until=0, updated_at=?,
		last_error=CASE WHEN EXISTS(SELECT 1 FROM kb_objects o
			WHERE o.object_id=kb_jobs.object_id
			AND (o.kind NOT IN ('chat','doc') OR o.input_hash=kb_jobs.input_hash)
			AND o.status IN ('active','fading') AND o.sensitive=0
			AND (o.expire_at=0 OR o.expire_at>?))
		THEN ? ELSE ? END WHERE job_id=?`,
		status, attempt, next, failure.At, failure.At, stored, failure.encode(), j.ID); err != nil {
		log.Printf("knowledge-base: backoff job %s: %v", j.ID, err)
		return
	}
	if !errors.Is(cause, errKBCommitConflict) && !errors.Is(cause, context.Canceled) {
		in.engine.observeGeneration(j.ID, failure.Code)
	}
}

var (
	errKBStaleClaim     = errors.New("knowledge-base task claim has expired")
	errKBCommitConflict = errors.New("knowledge-base object changed before commit")
)

func completeKBClaim(tx *sql.Tx, j kbJob) error {
	return settleKBClaim(tx, j, kbJobDone)
}

// Settle a partial compress as pending in the same transaction as its cursor.
// The same job is leased again on the next tick, with a fresh attempt budget.
func settleKBClaim(tx *sql.Tx, j kbJob, status string) error {
	if j.LeaseUntil == 0 {
		return nil
	}
	now := time.Now().Unix()
	res, err := tx.Exec(`UPDATE kb_jobs SET status=?, attempt=CASE WHEN ?='pending' THEN 0 ELSE attempt END,
		next_run_at=CASE WHEN ?='pending' THEN 0 ELSE next_run_at END, last_error='', lease_until=0, updated_at=?
		WHERE job_id=? AND input_hash=? AND status=? AND lease_until=? AND lease_until>?`,
		status, status, status, now, j.ID, j.InputHash, kbJobRunning, j.LeaseUntil, now)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errKBStaleClaim
	}
	return nil
}
