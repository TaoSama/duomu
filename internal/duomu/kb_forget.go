package duomu

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

// kbMergeManifest is the durable record of every association moved during a
// merge plus the merged object's pre-merge lifecycle state, so unmerge can
// reverse the operation exactly instead of guessing active/empty-parent.
type kbMergeManifest struct {
	MergeID    string            `json:"merge_id"`
	Kind       string            `json:"kind"`
	Primary    string            `json:"primary"`
	Merged     string            `json:"merged"`
	MergedPath string            `json:"merged_path"`
	At         int64             `json:"at"`
	Receipts   []kbReceiptKey    `json:"receipts"`
	Provenance []kbProvenanceKey `json:"provenance"`
	Links      []kbLinkKey       `json:"links"`
	SearchDocs []kbSearchRoute   `json:"search_docs,omitempty"`
	Documents  []string          `json:"documents,omitempty"` // found in the merged chat, whose access they follow
	// Project-specific merge deltas recorded for exact reversal.
	AddedAliases          []string `json:"added_aliases,omitempty"`
	PrimaryAliases        []string `json:"primary_aliases,omitempty"`
	MovedLogIDs           []int64  `json:"moved_log_ids,omitempty"`
	MergeLogID            int64    `json:"merge_log_id,omitempty"`
	OriginalProjectStatus string   `json:"original_project_status,omitempty"`
	// Topic-specific merge deltas recorded for exact reversal.
	MovedTopicPoints     []kbMovedTopicPoint `json:"moved_topic_points,omitempty"`
	MovedTopicPendingIDs []int64             `json:"moved_topic_pending_ids,omitempty"`
	TopicSources         []string            `json:"topic_sources,omitempty"`
	// Exact pre-merge object fields for a precise inverse.
	OriginalStatus    string `json:"original_status"`
	OriginalParentID  string `json:"original_parent_id"`
	OriginalDeletedAt int64  `json:"original_deleted_at"`
}

type kbMovedTopicPoint struct {
	OldPointID string `json:"old_point_id"`
	NewPointID string `json:"new_point_id"`
	// A projected copy belongs to the primary only until it acquires
	// independent changes. Its original never left the folded topic.
	ProjectionHash string `json:"projection_hash,omitempty"`
}

type kbSearchRoute struct {
	DocID     string `json:"doc_id"`
	RouteJSON string `json:"route_json"`
}

type kbReceiptKey struct {
	Source   string `json:"source"`
	Ref      string `json:"ref"`
	LineHash string `json:"line_hash"`
}

type kbProvenanceKey struct {
	Source      string `json:"source"`
	Ref         string `json:"ref"`
	Locator     string `json:"locator"`
	FirstSeenAt int64  `json:"first_seen_at,omitempty"`
	LastSeenAt  int64  `json:"last_seen_at,omitempty"`
	Collided    bool   `json:"collided,omitempty"`
}

type kbLinkKey struct {
	FromID   string `json:"from_id"`
	ToID     string `json:"to_id"`
	Relation string `json:"relation"`
	// Exact link state so unmerge restores excluded/holder/evidence instead
	// of resetting every association to an active user link.
	State    string `json:"state,omitempty"`
	Holder   string `json:"holder,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	// Tells which merges the link can stem from. 0 in older manifests.
	UpdatedAt int64 `json:"updated_at,omitempty"`
	// Collided records that primary already owned the post-merge link key
	// before this merge, so unmerge restores merged's row without taking
	// primary's original link away.
	Collided bool `json:"collided,omitempty"`
}

// kbLinkDefaults fills fields absent from manifests written by older builds.
func (k kbLinkKey) linkState() string {
	if k.State == "" {
		return kbLinkActive
	}
	return k.State
}

func (k kbLinkKey) linkHolder() string {
	if k.Holder == "" {
		return kbWriterPipeline
	}
	return k.Holder
}

// mergeGenerationsForSource finds recorded merges whose folded receipts or
// provenance include source. A merge moves those rows onto the primary, so
// the orphan query can no longer see the merged shell even though its raw
// files still hold the source's text. It returns the shell objects to clean
// up, the primaries whose materialized files must be re-rendered, and the
// merge records (id + manifest path) that become meaningless afterwards.
func (e *kbEngine) mergeGenerationsForSource(source string) (shells []*kbObject, primaries, mergeIDs, manifestPaths []string, err error) {
	// Only live (never reversed) merges keep their shells folded into a
	// primary. A split=1 row is retained history: its merged object was
	// restored to active and owns its own receipts again, so treating it as a
	// shell here would delete a live multi-source object.
	rows, err := e.db.Query(`SELECT merge_id, manifest_path FROM kb_merges WHERE split=0`)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	type mergeRow struct{ id, manifestPath string }
	var mergeRows []mergeRow
	for rows.Next() {
		var m mergeRow
		if err := rows.Scan(&m.id, &m.manifestPath); err != nil {
			rows.Close()
			return nil, nil, nil, nil, err
		}
		mergeRows = append(mergeRows, m)
	}
	rows.Close()
	seenShell := map[string]bool{}
	seenPrimary := map[string]bool{}
	store := &kbObjectStore{db: e.db}
	for _, m := range mergeRows {
		var manifest kbMergeManifest
		if err := e.store.readJSON(m.manifestPath, &manifest); err != nil {
			return nil, nil, nil, nil, err
		}
		// What the manifest lists may have left again, with an archive that was
		// inside the merged one then and has been split off since.
		left, err := e.receiptsOutside(source, manifest.Primary)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		leftRefs := map[string]bool{}
		for k := range left {
			leftRefs[k.Ref] = true
		}
		touches := slices.ContainsFunc(manifest.Receipts, func(k kbReceiptKey) bool { return k.Source == source && !left[k] }) ||
			slices.ContainsFunc(manifest.Provenance, func(k kbProvenanceKey) bool { return k.Source == source && !leftRefs[k.Ref] })
		if !touches {
			continue
		}
		mergeIDs = append(mergeIDs, m.id)
		manifestPaths = append(manifestPaths, m.manifestPath)
		if !seenPrimary[manifest.Primary] {
			seenPrimary[manifest.Primary] = true
			primaries = append(primaries, manifest.Primary)
		}
		if seenShell[manifest.Merged] {
			continue
		}
		seenShell[manifest.Merged] = true
		obj, getErr := store.get(manifest.Merged)
		if errors.Is(getErr, sql.ErrNoRows) {
			continue // already purged in an earlier forget/purge pass
		}
		if getErr != nil {
			return nil, nil, nil, nil, getErr
		}
		shells = append(shells, obj)
	}
	return shells, primaries, mergeIDs, manifestPaths, nil
}

// receiptsOutside lists the lines of source that neither a primary nor the
// archives it has been folded into hold.
func (e *kbEngine) receiptsOutside(source, primary string) (map[kbReceiptKey]bool, error) {
	rows, err := e.db.Query(`WITH RECURSIVE held(id) AS (VALUES(?) UNION SELECT m.primary_id FROM held JOIN kb_merges m ON m.merged_id=held.id AND m.split=0)
		SELECT source,ref,line_hash FROM kb_receipts WHERE source=? AND object_id NOT IN (SELECT id FROM held)`, primary, source)
	keys, err := kbCollectRows(rows, err, func(r *sql.Rows) (k kbReceiptKey, err error) { return k, r.Scan(&k.Source, &k.Ref, &k.LineHash) })
	out := map[kbReceiptKey]bool{}
	for _, k := range keys {
		out[k] = true
	}
	return out, err
}

// forgetSource removes everything the knowledge-base derived from one source.
// It never touches the original inbox, tasks or workbench, and it bumps the
// search delete generation so a stale snapshot cannot resurrect the rows.
func (e *kbEngine) forgetSource(source string) (map[string]int, error) {
	if !e.isOn() {
		return nil, errKBOff
	}
	db := e.db
	report := map[string]int{}

	// Objects whose only provenance is this source lose every supporting fact.
	rows, err := db.Query(`SELECT DISTINCT object_id FROM kb_provenance WHERE source=?
		AND object_id NOT IN (SELECT object_id FROM kb_provenance WHERE source<>?)`, source, source)
	if err != nil {
		return nil, err
	}
	var orphans []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		orphans = append(orphans, id)
	}
	rows.Close()

	// Collect the objects (and all their product paths) before the rows are
	// deleted: reading them after the transaction would always miss.
	var orphanObjs []*kbObject
	for _, id := range orphans {
		obj, err := (&kbObjectStore{db: db}).get(id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		orphanObjs = append(orphanObjs, obj)
	}
	// Merged shells keep their raw files after a merge even though their
	// receipts and provenance moved to the primary. Find the generations that
	// include this source so their files are forgotten as well.
	shells, primaries, mergeIDs, manifestPaths, err := e.mergeGenerationsForSource(source)
	if err != nil {
		return nil, err
	}
	// Receipt ownership is the authoritative set of aggregates that may still
	// contain this source's lines. It includes the merge primary itself: a
	// manifest snapshots only the folded shell's rows, so forgetting the
	// primary source never reaches it through mergeGenerationsForSource.
	receiptObjects, err := kbStringColumn(db.Query(`SELECT DISTINCT object_id FROM kb_receipts WHERE source=?`, source))
	if err != nil {
		return nil, err
	}
	// Every object whose aggregate index or materialized file must be rebuilt
	// after the receipts disappear: current receipt owners plus merge primaries
	// named by manifests touching this source. Objects removed as orphans or
	// shells in the transaction are skipped by the rebuild lookup.
	rebuildSeen := map[string]bool{}
	var rebuildIDs []string
	addRebuildID := func(id string) {
		if id == "" || rebuildSeen[id] {
			return
		}
		rebuildSeen[id] = true
		rebuildIDs = append(rebuildIDs, id)
	}
	for _, id := range receiptObjects {
		addRebuildID(id)
	}
	for _, id := range primaries {
		addRebuildID(id)
	}

	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	removedSourceIDs := append([]string(nil), orphans...)
	for _, shell := range shells {
		removedSourceIDs = append(removedSourceIDs, shell.ID)
	}
	// A surviving merge primary still owns its other receipts. Its old
	// model outputs, however, cannot be attributed to those receipts alone.
	affectedSources := append([]string(nil), rebuildIDs...)
	for _, id := range removedSourceIDs {
		if !rebuildSeen[id] {
			affectedSources = append(affectedSources, id)
		}
	}
	profiles, err := e.kbForgetProfilesTx(tx, affectedSources, e.clock().Unix())
	if err != nil {
		return nil, err
	}
	// Internal and public aggregate doc ids end in ":" + object id, while
	// per-message docs are "<prefix>:<id>:m:<hash>". Both patterns must go;
	// wildcards inside the id itself are escaped.
	for _, id := range orphans {
		if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\' OR doc_id LIKE ? ESCAPE '\')`,
			kbSuffixPattern(id), kbMessagePattern(id)); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\' OR doc_id LIKE ? ESCAPE '\'`,
			kbSuffixPattern(id), kbMessagePattern(id)); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, id); err != nil {
			return nil, err
		}
		report["objects"]++
	}
	// Merge shells are trashed objects whose supporting rows were folded into
	// a primary; their own search docs and object row are removed together
	// with the source generation they still represent on disk.
	for _, shell := range shells {
		if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (SELECT id FROM search_docs WHERE doc_id LIKE ? ESCAPE '\' OR doc_id LIKE ? ESCAPE '\')`,
			kbSuffixPattern(shell.ID), kbMessagePattern(shell.ID)); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM search_docs WHERE doc_id LIKE ? ESCAPE '\' OR doc_id LIKE ? ESCAPE '\'`,
			kbSuffixPattern(shell.ID), kbMessagePattern(shell.ID)); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM kb_objects WHERE object_id=?`, shell.ID); err != nil {
			return nil, err
		}
		report["objects"]++
	}
	for _, mergeID := range mergeIDs {
		if _, err := tx.Exec(`DELETE FROM kb_merges WHERE merge_id=?`, mergeID); err != nil {
			return nil, err
		}
	}
	// Merged source lines can be indexed under the surviving primary's id;
	// their route still identifies the source being forgotten.
	if _, err := tx.Exec(`DELETE FROM search_fts WHERE rowid IN (
		SELECT id FROM search_docs WHERE kind=? AND json_extract(route_json, '$.source')=?)`, searchKindKB, source); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM search_docs WHERE kind=? AND json_extract(route_json, '$.source')=?`, searchKindKB, source); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM kb_receipts WHERE source=?`, source); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM kb_provenance WHERE source=?`, source); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`DELETE FROM kb_outbox WHERE source=?`, source); err != nil {
		return nil, err
	}
	// Rebuild every surviving affected aggregate from the receipts left after
	// source removal. This covers both the merge primaries from manifests and
	// the source's own receipt owners (the primary source itself).
	for _, objectID := range rebuildIDs {
		primary, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, objectID))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := kbInvalidateGenerationTx(tx, primary, e.clock().Unix()); err != nil {
			return nil, err
		}
		if err := e.ingest.rebuildKBAggregateTx(tx, primary); err != nil {
			return nil, err
		}
	}
	rerenderTopics, rerenderProjects, prunedObjs, err := kbForgetSourceDerivedTx(tx, affectedSources, e.clock().Unix(), profiles)
	if err != nil {
		return nil, err
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// File cleanup outside the DB transaction. This covers the raw material
	// and every derived artifact (summaries, notes, pruned topics/projects);
	// paths live strictly under the KB root, so inbox/task/workbench files are
	// unreachable here. Failed paths land in the durable GC log and retry on
	// every maintenance pass, since the orphan rows can no longer be queried.
	fileErrs := e.finalizeForgetDerivedFiles(rerenderTopics, rerenderProjects, prunedObjs)
	fileErrs = append(fileErrs, e.purgeForgottenProfiles(profiles)...)
	allRemovedIDs := append([]string(nil), removedSourceIDs...)
	for _, p := range prunedObjs {
		allRemovedIDs = append(allRemovedIDs, p.ID)
	}
	e.scrubOpsForForgottenSource(allRemovedIDs, slices.Collect(maps.Keys(rerenderTopics))...)
	cleanup := func(obj *kbObject) {
		n, err := e.store.removeObjectProducts(obj)
		if err != nil {
			fileErrs = append(fileErrs, obj.ID+": "+err.Error())
			return
		}
		report["files"] += n
	}
	for _, obj := range orphanObjs {
		cleanup(obj)
	}
	for _, obj := range shells {
		cleanup(obj)
	}
	for _, manifestPath := range manifestPaths {
		if err := e.store.remove(manifestPath); err != nil {
			fileErrs = append(fileErrs, manifestPath+": "+err.Error())
		}
	}
	// Re-render every surviving affected object from its remaining stored
	// generations so forgotten lines cannot linger in a merged materialized
	// file. Vanished objects (orphans/shells removed above) no-op because
	// renderObjectFileForObject finds no path row.
	for _, objectID := range rebuildIDs {
		if err := e.ingest.rebuildObjectFileForObject(objectID); err != nil {
			fileErrs = append(fileErrs, objectID+": "+err.Error())
		}
	}
	op := map[string]any{
		"at": time.Now().Unix(), "action": "forget_source", "source": source,
		"report": report, "file_errors": fileErrs,
	}
	_ = e.store.writeJSON(".ops/forget-"+kbSafeID(source)+"-"+randomToken()[:8]+".json", op)
	e.publishArchiveChange()
	if len(fileErrs) > 0 {
		return report, errors.New("部分 KB 文件删除失败: " + joinStrings(fileErrs, "; "))
	}
	return report, nil
}

func joinStrings(in []string, sep string) string {
	out := ""
	for i, s := range in {
		if i > 0 {
			out += sep
		}
		out += s
	}
	return out
}

var errKBMergeRestoresLink = errors.New("其中一份档案曾被移出关联，另一份仍关联着同一个对象，合并后移除的内容会重新出现。请先统一这些关联再合并")

// kbMergeLostExclusions reports that one of two archives was removed from
// something the other is still linked to. A fold leaves a single link for both,
// so it would either undo the removal or hide the other archive as well. titles
// names what may be shown of it.
func kbMergeLostExclusions(q kbDBQuerier, a, b string) (lost bool, titles []string, err error) {
	ids, err := kbStringColumn(q.Query(`WITH ends(own,twin) AS (VALUES(?1,?2),(?2,?1)),
		gone AS (SELECT own,twin,to_id other FROM ends JOIN kb_links ON from_id=own AND state='excluded'
			UNION SELECT own,twin,from_id FROM ends JOIN kb_links ON to_id=own AND state='excluded')
		SELECT other FROM gone WHERE other<>twin AND other<>own
		AND EXISTS (SELECT 1 FROM kb_links WHERE state='active' AND ((from_id=twin AND to_id=other) OR (from_id=other AND to_id=twin)))
		AND NOT EXISTS (SELECT 1 FROM gone g WHERE g.other=gone.other AND g.own=gone.twin)`, a, b))
	if err != nil {
		return false, nil, err
	}
	for _, id := range ids {
		obj, err := kbVisibleObject(q, id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, nil, err
		}
		titles = append(titles, obj.Title)
	}
	return len(ids) > 0, titles, nil
}

// mergeObjects folds the merged object into the primary, recording a manifest
// so the move can later be reversed exactly. A merged object is trashed, not
// deleted.
func (e *kbEngine) mergeObjects(primaryID, mergedID, kind string) (string, error) {
	if !e.isOn() {
		return "", errKBOff
	}
	if primaryID == mergedID {
		return "", errors.New("cannot merge an object into itself")
	}
	db := e.db
	store := &kbObjectStore{db: db}
	primary, err := store.get(primaryID)
	if err != nil {
		return "", err
	}
	merged, err := store.get(mergedID)
	if err != nil {
		return "", err
	}
	if !primary.readable() || !merged.readable() {
		return "", errors.New("cannot merge a hidden object")
	}
	mergeID := "merge-" + randomToken()[:12]

	// Snapshot every row that is about to move so unmerge can restore it by
	// primary key instead of guessing which primary-owned rows originated here.
	manifest := kbMergeManifest{
		MergeID: mergeID, Kind: kind, Primary: primaryID, Merged: mergedID,
		MergedPath: merged.Path, At: e.clock().Unix(),
		OriginalStatus:    merged.Status,
		OriginalParentID:  merged.ParentID,
		OriginalDeletedAt: merged.DeletedAt,
	}
	receiptRows, err := db.Query(`SELECT source,ref,line_hash FROM kb_receipts WHERE object_id=?`, mergedID)
	if err != nil {
		return "", err
	}
	for receiptRows.Next() {
		var k kbReceiptKey
		if err := receiptRows.Scan(&k.Source, &k.Ref, &k.LineHash); err != nil {
			receiptRows.Close()
			return "", err
		}
		manifest.Receipts = append(manifest.Receipts, k)
	}
	receiptRows.Close()
	provRows, err := db.Query(`SELECT source,ref,locator,first_seen_at,last_seen_at FROM kb_provenance WHERE object_id=?`, mergedID)
	if err != nil {
		return "", err
	}
	for provRows.Next() {
		var k kbProvenanceKey
		if err := provRows.Scan(&k.Source, &k.Ref, &k.Locator, &k.FirstSeenAt, &k.LastSeenAt); err != nil {
			provRows.Close()
			return "", err
		}
		manifest.Provenance = append(manifest.Provenance, k)
	}
	provRows.Close()
	for i := range manifest.Provenance {
		k := &manifest.Provenance[i]
		var exists int
		if err := db.QueryRow(`SELECT 1 FROM kb_provenance WHERE object_id=? AND source=? AND ref=? AND locator=?`,
			primaryID, k.Source, k.Ref, k.Locator).Scan(&exists); err == nil {
			k.Collided = true
		}
	}
	now := e.clock().Unix()
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	for _, obj := range []*kbObject{primary, merged} {
		current, err := kbVisibleObject(tx, obj.ID)
		if err != nil {
			return "", err
		}
		if current.Kind != obj.Kind || current.InputHash != obj.InputHash {
			return "", errKBGenerationIneligible
		}
	}
	if primary.Kind == kbKindProject && merged.Kind == kbKindProject {
		if err := kbCheckDedupePair(tx, primaryID, mergedID); err != nil {
			return "", err
		}
	}
	// stays holds what keeps its link to the folded archive instead of moving.
	// An exclusion is local to the folded topic. Keep both directions of
	// that pair, its pending candidates and its original points together
	// on the shell. Otherwise link collisions can either lose the exclusion
	// or transfer it onto unrelated points already accepted by the primary.
	var stays map[string]bool
	if primary.Kind != kbKindTopic || merged.Kind != kbKindTopic {
		lost, titles, err := kbMergeLostExclusions(tx, primaryID, mergedID)
		if err != nil {
			return "", err
		}
		if len(titles) > 0 {
			return "", fmt.Errorf("%w：%s", errKBMergeRestoresLink, strings.Join(titles, "、"))
		}
		if lost {
			return "", errKBMergeRestoresLink
		}
	} else {
		blocked, err := kbExcludedPairs(tx, []string{mergedID}, nil)
		if err != nil {
			return "", err
		}
		stays = blocked[mergedID]
	}
	// Drop the generated links first: only what remains moves and can return.
	if err := kbRestartGenerationTx(tx, merged); err != nil {
		return "", err
	}
	staysJSON := "{}"
	if len(stays) > 0 {
		b, err := json.Marshal(stays)
		if err != nil {
			return "", err
		}
		staysJSON = string(b)
	}
	linkRows, err := tx.Query(`SELECT from_id,to_id,relation,state,holder,evidence,updated_at FROM kb_links
		WHERE from_id=? OR to_id=? ORDER BY relation, from_id, to_id`, mergedID, mergedID)
	if err != nil {
		return "", err
	}
	for linkRows.Next() {
		var k kbLinkKey
		if err := linkRows.Scan(&k.FromID, &k.ToID, &k.Relation, &k.State, &k.Holder, &k.Evidence, &k.UpdatedAt); err != nil {
			linkRows.Close()
			return "", err
		}
		if k.FromID == mergedID && stays[k.ToID] || k.ToID == mergedID && stays[k.FromID] {
			continue
		}
		manifest.Links = append(manifest.Links, k)
	}
	linkRows.Close()
	if err := linkRows.Err(); err != nil {
		return "", err
	}
	for i := range manifest.Links {
		k := &manifest.Links[i]
		// A self-link (merged, merged) moves to (primary, merged) only after
		// any incoming (primary, merged) has already moved to (primary, primary),
		// so it never collides with an immobile primary-owned row.
		if k.FromID == mergedID && k.ToID == mergedID {
			continue
		}
		newFrom, newTo := k.FromID, k.ToID
		switch {
		case k.FromID == mergedID:
			newFrom = primaryID
		case k.ToID == mergedID:
			newTo = primaryID
		}
		if newFrom == k.FromID && newTo == k.ToID {
			continue
		}
		var exists int
		if err := tx.QueryRow(`SELECT 1 FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`,
			newFrom, newTo, k.Relation).Scan(&exists); err == nil {
			k.Collided = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}

	// Only lines of a conversation or document follow their owner. Generated
	// text stays filed under the archive it describes, which is trashed now.
	if kbRawKinds[merged.Kind] {
		docRows, err := tx.Query(`SELECT doc_id,route_json FROM search_docs WHERE json_extract(route_json, '$.id')=?`, mergedID)
		manifest.SearchDocs, err = kbCollectRows(docRows, err, func(r *sql.Rows) (kbSearchRoute, error) {
			var d kbSearchRoute
			return d, r.Scan(&d.DocID, &d.RouteJSON)
		})
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE search_docs SET route_json=json_set(route_json, '$.id', ?)
			WHERE json_extract(route_json, '$.id')=?`, primaryID, mergedID); err != nil {
			return "", err
		}
	}
	isTopicMerge := primary.Kind == kbKindTopic || merged.Kind == kbKindTopic

	manifestPath := "merges/" + mergeID + ".json"
	// Receipts move to the primary wholesale and take its materialization
	// path. Keeping the merged object's old path on a live receipt would let
	// nightly reconcile rebuild the purged/merged generation back onto disk;
	// after the rewrite every live receipt points at the primary's own path.
	if _, err := tx.Exec(`UPDATE kb_receipts SET object_id=?, path=? WHERE object_id=?`, primaryID, primary.Path, mergedID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE OR IGNORE kb_provenance SET object_id=? WHERE object_id=?`, primaryID, mergedID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM kb_provenance WHERE object_id=?`, mergedID); err != nil {
		return "", err
	}
	if primary.Kind == kbKindChat {
		// See kbPastMergesSchema for what a negated date means.
		if _, err := tx.Exec(`UPDATE kb_links SET updated_at=-updated_at WHERE (from_id=? OR to_id=?) AND holder=? AND state=? AND updated_at>0`,
			mergedID, mergedID, kbWriterPipeline, kbLinkActive); err != nil {
			return "", err
		}
	}
	manifest.Documents, err = kbStringColumn(tx.Query(`UPDATE kb_items SET source_chat_id=? WHERE source_chat_id=? RETURNING object_id`, primaryID, mergedID))
	if err != nil {
		return "", err
	}
	// A self-referential link only moves once: applying both updates would
	// collapse it into a primary-to-primary row that can no longer be reversed.
	// Colliding edges already owned by primary are dropped from merged and
	// flagged in the manifest so unmerge restores merged without taking primary's.
	if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET from_id=? WHERE from_id=? AND to_id<>?
		AND to_id NOT IN (SELECT key FROM json_each(?))`, primaryID, mergedID, mergedID, staysJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE from_id=? AND to_id<>?
		AND to_id NOT IN (SELECT key FROM json_each(?))`, mergedID, mergedID, staysJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET to_id=? WHERE to_id=? AND from_id<>?
		AND from_id NOT IN (SELECT key FROM json_each(?))`, primaryID, mergedID, mergedID, staysJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE to_id=? AND from_id<>?
		AND from_id NOT IN (SELECT key FROM json_each(?))`, mergedID, mergedID, staysJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET from_id=? WHERE from_id=? AND to_id=?`, primaryID, mergedID, mergedID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE from_id=? AND to_id=?`, mergedID, mergedID); err != nil {
		return "", err
	}
	primaryMeta, err := loadKBEntityMeta(tx, primaryID)
	if err != nil {
		return "", err
	}
	manifest.PrimaryAliases = slices.Clone(primaryMeta.Aliases)
	if kind == kbKindProject {
		mergedMeta, err := loadKBEntityMeta(tx, mergedID)
		if err != nil {
			return "", err
		}
		manifest.OriginalProjectStatus = mergedMeta.ProjectStatus
		incoming := append([]string{merged.Title}, mergedMeta.Aliases...)
		before := len(primaryMeta.Aliases)
		primaryMeta.Aliases = kbAddProjectAliases(primaryMeta.Aliases, incoming, primary.Title, nil)
		if len(primaryMeta.Aliases) > before {
			manifest.AddedAliases = slices.Clone(primaryMeta.Aliases[before:])
		}
		primaryMeta.Dirty = true
		primaryMeta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, primaryMeta); err != nil {
			return "", err
		}
		mergedMeta.ProjectStatus = "merged"
		mergedMeta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, mergedMeta); err != nil {
			return "", err
		}
		logRows, err := tx.Query(`SELECT log_id FROM kb_project_log WHERE project_id=? ORDER BY log_id`, mergedID)
		manifest.MovedLogIDs, err = kbCollectRows(logRows, err, func(r *sql.Rows) (int64, error) {
			var id int64
			return id, r.Scan(&id)
		})
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE kb_project_log SET project_id=? WHERE project_id=?`, primaryID, mergedID); err != nil {
			return "", err
		}
		res, err := tx.Exec(`INSERT INTO kb_project_log(project_id,source_id,source_name,input_hash,entry_text,created_at)
			VALUES(?,?,?,?,?,?)`, primaryID, mergeID, "", mergeID, "合并了项目「"+merged.Title+"」", now)
		if err != nil {
			return "", err
		}
		if id, err := res.LastInsertId(); err == nil && id > 0 {
			manifest.MergeLogID = id
		}
	}
	var primaryTopicSummary string
	var primaryTopicWrote bool
	if isTopicMerge {
		if primary.Kind == kbKindTopic && merged.Kind == kbKindTopic {
			if manifest.TopicSources, err = kbTopicLineage(tx, mergedID); err != nil {
				return "", err
			}
			primaryPts, err := loadKBTopicPoints(tx, primaryID)
			if err != nil {
				return "", err
			}
			mergedPts, err := loadKBTopicPoints(tx, mergedID)
			if err != nil {
				return "", err
			}
			nextSeq := primaryMeta.NextPointSeq
			for _, p := range primaryPts {
				var k int
				if _, err := fmt.Sscanf(p.ID, "p%d", &k); err == nil && k >= nextSeq {
					nextSeq = k + 1
				}
			}
			for _, original := range mergedPts {
				move := []kbStoredTopicPoint{original}
				keepOriginal := slices.ContainsFunc(original.Sources, func(ref kbMapSourceRef) bool {
					return stays[ref.ID]
				})
				if keepOriginal {
					move = kbSurvivingEvidence(original, stays)
				}
				for _, pt := range move {
					pt.ID = fmt.Sprintf("p%d", nextSeq)
					nextSeq++
					delta := kbMovedTopicPoint{OldPointID: original.ID, NewPointID: pt.ID}
					if keepOriginal {
						delta.ProjectionHash = kbTopicFingerprint([]kbStoredTopicPoint{pt}, nil)
						if err := insertKBTopicPointTx(context.Background(), tx, primaryID, pt, now); err != nil {
							return "", err
						}
					} else if _, err := tx.Exec(`UPDATE kb_topic_points SET topic_id=?, point_id=?, updated_at=?
						WHERE topic_id=? AND point_id=?`, primaryID, pt.ID, now, mergedID, original.ID); err != nil {
						return "", err
					}
					manifest.MovedTopicPoints = append(manifest.MovedTopicPoints, delta)
				}
			}
			pendRows, err := tx.Query(`UPDATE kb_topic_pending SET topic_id=? WHERE topic_id=?
				AND source_id NOT IN (SELECT key FROM json_each(?)) RETURNING id`, primaryID, mergedID, staysJSON)
			manifest.MovedTopicPendingIDs, err = kbCollectRows(pendRows, err, func(r *sql.Rows) (int64, error) {
				var id int64
				return id, r.Scan(&id)
			})
			if err != nil {
				return "", err
			}
			primaryMeta.NextPointSeq = nextSeq
			primaryMeta.Dirty = true
			if !primaryMeta.isLocked("note") {
				primaryMeta.Note = ""
			}
			primaryMeta.UpdatedAt = now
			if err := saveKBEntityMetaTx(tx, primaryMeta); err != nil {
				return "", err
			}
		}
		if _, err := kbDeleteTopicSearchDocsTx(tx, mergedID); err != nil {
			return "", err
		}
		if primary.Kind == kbKindTopic {
			if _, err := kbDeleteTopicSearchDocsTx(tx, primaryID); err != nil {
				return "", err
			}
			if _, err := tx.Exec(`UPDATE kb_objects SET output_hash=?, updated_at=? WHERE object_id=?`,
				kbSummaryInvalidated, now, primaryID); err != nil {
				return "", err
			}
			primary.OutputHash = kbSummaryInvalidated
		}
	}
	if err := e.store.writeJSON(manifestPath, manifest); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO kb_merges(merge_id,kind,primary_id,merged_id,manifest_path,created_at) VALUES(?,?,?,?,?,?)`,
		mergeID, kind, primaryID, mergedID, manifestPath, now); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE kb_objects SET status=?, parent_id=?, updated_at=? WHERE object_id=?`,
		kbObjectTrashed, primaryID, now, mergedID); err != nil {
		return "", err
	}
	if primary.Kind == kbKindTopic {
		primaryTopicSummary, primaryTopicWrote, err = kbRebuildTopicDerivedTx(context.Background(), tx, primary, now)
		if err != nil {
			return "", err
		}
		if _, err := bumpSearchDeleteGenTx(tx); err != nil {
			return "", err
		}
	} else if err := e.ingest.rebuildKBAggregateTx(tx, primary); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	// Re-materialize the primary file from the folded generation set, so the
	// merged conversation's stored lines become part of its file. A failure
	// here is derived-state drift, not a failed merge: nightly reconcile
	// rebuilds the same content from receipts idempotently.
	if err := e.ingest.rebuildObjectFileForObject(primaryID); err != nil {
		log.Printf("knowledge-base: rebuild primary %s after merge: %v", primaryID, err)
	}
	if primaryTopicWrote {
		if err := e.store.writeText(kbTopicSummaryPath(primaryID), primaryTopicSummary); err != nil {
			log.Printf("knowledge-base: write primary topic summary %s after merge: %v", primaryID, err)
		}
	}
	if merged.Kind == kbKindTopic {
		if err := e.store.remove(kbTopicSummaryPath(mergedID)); err != nil {
			log.Printf("knowledge-base: remove folded topic summary %s: %v", mergedID, err)
		}
	}
	if kind == kbKindProject {
		if err := e.ingest.materializeProjectLog(primaryID); err != nil {
			log.Printf("knowledge-base: materialize project log %s after merge: %v", primaryID, err)
		}
	}
	return mergeID, nil
}

// kbSplitProfilesTx retires text generated from the combined inputs of a merge.
// Moving the links back removes the only evidence that the primary's cache
// still quotes the other archive, so the read-time check alone would trust it.
func kbSplitProfilesTx(tx *sql.Tx, profiles *kbForgottenProfiles, primary, merged *kbObject, manifest kbMergeManifest, now int64) error {
	if primary.Kind == kbKindPerson || primary.Kind == kbKindProject {
		// Older manifests have no alias list. Learned aliases are dropped then,
		// because nothing tells which of them came from the other archive.
		var keep []string
		if primary.ID == manifest.Primary {
			keep = manifest.PrimaryAliases
		}
		if _, _, err := profiles.invalidateTx(tx, primary.ID, keep, now); err != nil {
			return err
		}
	} else if kbRawKinds[primary.Kind] {
		// The summary and its header fields hold the combined conversation. The
		// profiles that quoted them were retired by unmerge.
		if err := kbInvalidateGenerationTx(tx, primary, now); err != nil {
			return err
		}
	}
	if merged.Kind != kbKindPerson && merged.Kind != kbKindProject {
		return nil
	}
	// The folded cache predates the merge and normally remains exact. If one of
	// its inputs was forgotten meanwhile, no restored link records that loss.
	refs := make([]string, 0, len(manifest.Links))
	for _, l := range manifest.Links {
		refs = append(refs, l.FromID, l.ToID)
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	logsJSON, err := json.Marshal(manifest.MovedLogIDs)
	if err != nil {
		return err
	}
	var lost bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM json_each(?) r WHERE NOT EXISTS (SELECT 1 FROM kb_objects WHERE object_id=r.value))
		OR EXISTS (SELECT 1 FROM json_each(?) r WHERE r.value IS NOT NULL AND NOT EXISTS (SELECT 1 FROM kb_project_log WHERE log_id=r.value))`,
		string(refsJSON), string(logsJSON)).Scan(&lost); err != nil {
		return err
	}
	if lost {
		_, _, err = profiles.invalidateTx(tx, merged.ID, nil, now)
	}
	return err
}

// kbReturnedLinkDate is the date of a link that leaves the chat it was folded
// into. ?1 is the date it came with. Only if it is no longer negated has the
// primary dated it anew, from lines of its own that prove nothing for this chat.
const kbReturnedLinkDate = `CASE WHEN updated_at>=0 AND ?1<>0 THEN ?1 WHEN ?1<0 THEN updated_at ELSE abs(updated_at) END`

// unmerge reverses a recorded merge in one idempotent transaction: the
// association rows return to the merged object and the object itself is
// restored to active. Calling it twice is a no-op.
func (e *kbEngine) unmerge(mergeID string) error {
	db := e.db
	var primaryID, manifestPath string
	var split int
	var mergedAt int64
	err := db.QueryRow(`SELECT primary_id,manifest_path,split,created_at FROM kb_merges WHERE merge_id=?`, mergeID).
		Scan(&primaryID, &manifestPath, &split, &mergedAt)
	if err != nil {
		return err
	}
	if split != 0 {
		return nil
	}
	var manifest kbMergeManifest
	if err := e.store.readJSON(manifestPath, &manifest); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := e.clock().Unix()
	undoneAt := max(now, mergedAt) // The clock may have been set back meanwhile.
	res, err := tx.Exec(`UPDATE kb_merges SET split=1, undone_at=?, merged_id=? WHERE merge_id=? AND split=0`, undoneAt, manifest.Merged, mergeID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// Already reversed: make the idempotent call succeed without touching
		// anything, so a retried request cannot double-migrate the rows.
		return tx.Rollback()
	}
	holders, err := kbMergeHolders(tx, primaryID)
	if err != nil {
		return err
	}
	// The primary may have been folded into others since: its rows are there.
	holderID := holders[len(holders)-1].ID
	holderIDs := make([]string, len(holders))
	for i, holder := range holders {
		holderIDs[i] = holder.ID
	}
	var profiles kbForgottenProfiles
	if kbRawKinds[holders[0].Kind] {
		// Whoever is mentioned in the combined lines may quote the summary made of
		// them. Find them now: their links return with the lines that name them.
		idsJSON, err := json.Marshal(holderIDs)
		if err != nil {
			return err
		}
		ids, err := kbProfilesCiting(tx, string(idsJSON))
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, _, err := profiles.invalidateTx(tx, id, nil, now); err != nil {
				return err
			}
		}
	}
	shared, err := e.kbSharedMergeRows(tx, holderIDs, mergeID)
	if err != nil {
		return err
	}
	if err := e.kbDropDepartedRows(tx, &manifest, mergedAt); err != nil {
		return err
	}
	for _, k := range manifest.Receipts {
		// Restore both ownership and the merged object's original
		// materialization path, otherwise the receipt would keep pointing at
		// the primary's file after the split.
		// A line that has gone back to another archive since is not touched.
		if _, err := tx.Exec(`UPDATE kb_receipts SET object_id=?, path=? WHERE source=? AND ref=? AND line_hash=? AND object_id=?`,
			manifest.Merged, manifest.MergedPath, k.Source, k.Ref, k.LineHash, holderID); err != nil {
			return err
		}
	}
	for _, k := range manifest.Provenance {
		firstSeen, lastSeen := k.FirstSeenAt, k.LastSeenAt
		if firstSeen == 0 {
			firstSeen = now
		}
		if lastSeen == 0 {
			lastSeen = now
		}
		if k.Collided || shared[k.rowKey()] {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
				VALUES(?,?,?,?,?,?)`, manifest.Merged, k.Source, k.Ref, k.Locator, firstSeen, lastSeen); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE OR IGNORE kb_provenance SET object_id=?, first_seen_at=?, last_seen_at=? WHERE object_id=? AND source=? AND ref=? AND locator=?`,
			manifest.Merged, firstSeen, lastSeen, holderID, k.Source, k.Ref, k.Locator); err != nil {
			return err
		}
	}
	// Phase 1: restore every self-referential link first. Its merged form is
	// primary→merged, which can share its full primary key with an incoming
	// link that merged into primary→primary. Doing the directional updates
	// first would try to re-create that primary→merged row and collide on the
	// (from_id,to_id,relation) primary key, failing the whole split.
	for _, k := range manifest.Links {
		if k.FromID != manifest.Merged || k.ToID != manifest.Merged {
			continue
		}
		if !k.Collided {
			if _, err := tx.Exec(`DELETE FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`, holderID, manifest.Merged, k.Relation); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES(?,?,?,?,?,?,?)`, k.FromID, k.ToID, k.Relation, k.linkState(), k.linkHolder(), k.Evidence, cmp.Or(k.UpdatedAt, now)); err != nil {
			return err
		}
	}
	// Phase 2: the directional in/out edges, now that no self-link still
	// occupies a potentially colliding key.
	for _, k := range manifest.Links {
		if k.FromID == manifest.Merged && k.ToID == manifest.Merged {
			continue
		}
		if k.Collided || shared[k.movedTo(manifest.Merged, holderID).rowKey()] {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
				VALUES(?,?,?,?,?,?,?)`, k.FromID, k.ToID, k.Relation, k.linkState(), k.linkHolder(), k.Evidence, cmp.Or(k.UpdatedAt, now)); err != nil {
				return err
			}
			continue
		}
		if k.FromID == manifest.Merged {
			if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET from_id=?2,updated_at=`+kbReturnedLinkDate+` WHERE from_id=?3 AND to_id=?4 AND relation=?5`,
				k.UpdatedAt, manifest.Merged, holderID, k.ToID, k.Relation); err != nil {
				return err
			}
		}
		if k.ToID == manifest.Merged {
			if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET to_id=?2,updated_at=`+kbReturnedLinkDate+` WHERE to_id=?3 AND from_id=?4 AND relation=?5`,
				k.UpdatedAt, manifest.Merged, holderID, k.FromID, k.Relation); err != nil {
				return err
			}
		}
	}
	for _, id := range manifest.Documents {
		if _, err := tx.Exec(`UPDATE kb_items SET source_chat_id=? WHERE object_id=? AND source_chat_id=?`, manifest.Merged, id, holderID); err != nil {
			return err
		}
	}
	if manifest.Kind == kbKindProject {
		for _, logID := range manifest.MovedLogIDs {
			if _, err := tx.Exec(`UPDATE kb_project_log SET project_id=? WHERE log_id=?`, manifest.Merged, logID); err != nil {
				return err
			}
		}
		if manifest.MergeLogID > 0 {
			if _, err := tx.Exec(`DELETE FROM kb_project_log WHERE log_id=?`, manifest.MergeLogID); err != nil {
				return err
			}
		}
		primaryMeta, err := loadKBEntityMeta(tx, primaryID)
		if err != nil {
			return err
		}
		if len(manifest.AddedAliases) > 0 {
			dropSet := make(map[string]bool, len(manifest.AddedAliases))
			for _, a := range manifest.AddedAliases {
				dropSet[strings.TrimSpace(a)] = true
			}
			var kept []string
			for _, a := range primaryMeta.Aliases {
				if !dropSet[strings.TrimSpace(a)] {
					kept = append(kept, a)
				}
			}
			primaryMeta.Aliases = kept
		}
		primaryMeta.Dirty = true
		primaryMeta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, primaryMeta); err != nil {
			return err
		}
		mergedMeta, err := loadKBEntityMeta(tx, manifest.Merged)
		if err != nil {
			return err
		}
		if manifest.OriginalProjectStatus != "" {
			mergedMeta.ProjectStatus = manifest.OriginalProjectStatus
		} else {
			mergedMeta.ProjectStatus = "active"
		}
		mergedMeta.Dirty = true
		mergedMeta.UpdatedAt = now
		if err := saveKBEntityMetaTx(tx, mergedMeta); err != nil {
			return err
		}
		pairKey := kbDedupePairKey(manifest.Primary, manifest.Merged)
		if _, err := tx.Exec(`INSERT INTO kb_dedupe_verdicts(pair_key,same,split,reason,judged_at)
			VALUES(?,0,1,'user unmerged',?)
			ON CONFLICT(pair_key) DO UPDATE SET same=0, split=1, reason=excluded.reason, judged_at=excluded.judged_at`,
			pairKey, now); err != nil {
			return err
		}
	}
	var current map[string]string
	for _, mp := range manifest.MovedTopicPoints {
		if mp.ProjectionHash != "" {
			if current == nil {
				pts, err := loadKBTopicPoints(tx, primaryID)
				if err != nil {
					return err
				}
				current = make(map[string]string, len(pts))
				for _, pt := range pts {
					current[pt.ID] = kbTopicFingerprint([]kbStoredTopicPoint{pt}, nil)
				}
			}
			if current[mp.NewPointID] == mp.ProjectionHash {
				if _, err := tx.Exec(`DELETE FROM kb_topic_points WHERE topic_id=? AND point_id=?`, primaryID, mp.NewPointID); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE kb_topic_points SET topic_id=?, point_id=?, updated_at=?
			WHERE topic_id=? AND point_id=?`,
			manifest.Merged, mp.OldPointID, now, primaryID, mp.NewPointID); err != nil {
			return err
		}
	}
	for _, pid := range manifest.MovedTopicPendingIDs {
		if _, err := tx.Exec(`UPDATE kb_topic_pending SET topic_id=? WHERE id=? AND topic_id=?`,
			manifest.Merged, pid, primaryID); err != nil {
			return err
		}
	}
	// Restore the exact pre-merge lifecycle and tree placement.
	if _, err := tx.Exec(`UPDATE kb_objects SET status=?, parent_id=?, deleted_at=?, updated_at=? WHERE object_id=?`,
		manifest.OriginalStatus, manifest.OriginalParentID, manifest.OriginalDeletedAt, now, manifest.Merged); err != nil {
		return err
	}
	for _, d := range manifest.SearchDocs {
		if _, err := tx.Exec(`UPDATE search_docs SET route_json=? WHERE doc_id=?`, d.RouteJSON, d.DocID); err != nil {
			return err
		}
	}
	merged, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, manifest.Merged))
	if err != nil {
		return err
	}
	if merged.Kind == kbKindTopic {
		if err := kbRestoreTopicLineageTx(tx, merged, manifest, now); err != nil {
			return err
		}
	}
	if err := e.ingest.kbReturnArrivalsTx(tx, holders, merged, mergedAt, undoneAt); err != nil {
		return err
	}
	topicSummaries := map[string]string{}
	for _, holder := range holders {
		if err := kbSplitProfilesTx(tx, &profiles, holder, merged, manifest, now); err != nil {
			return err
		}
	}
	for _, obj := range append(slices.Clone(holders), merged) {
		if obj.Kind == kbKindTopic {
			obj.OutputHash = kbSummaryInvalidated
			rendered, wrote, err := kbRebuildTopicDerivedTx(context.Background(), tx, obj, now)
			if err != nil {
				return err
			}
			if wrote {
				topicSummaries[obj.ID] = rendered
			}
			continue
		}
		// The folded archive's own summary predates the merge. The holders were
		// retired above and stay so.
		if err := e.ingest.rebuildKBAggregateTx(tx, obj); err != nil {
			return err
		}
	}
	if holders[0].Kind != kbKindTopic {
		ids, err := kbTopicsCiting(tx, append(holderIDs, merged.ID))
		if err != nil {
			return err
		}
		if topicSummaries, err = kbRebuildTopicsTx(tx, ids, now); err != nil {
			return err
		}
	}
	if _, err := bumpSearchDeleteGenTx(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, failure := range e.purgeForgottenProfiles(profiles) {
		log.Printf("knowledge-base: rebuild profile after unmerge: %s", failure)
	}
	// Re-derive both materialized files from the restored receipt sets so the
	// split generations converge immediately instead of waiting for nightly
	// reconcile.
	for _, id := range append(holderIDs, manifest.Merged) {
		if err := e.ingest.rebuildObjectFileForObject(id); err != nil {
			log.Printf("knowledge-base: rebuild %s after unmerge: %v", id, err)
		}
		if manifest.Kind == kbKindProject {
			if err := e.ingest.materializeProjectLog(id); err != nil {
				log.Printf("knowledge-base: materialize project log %s after unmerge: %v", id, err)
			}
		}
	}
	e.writeTopicSummaries(topicSummaries)
	return nil
}
