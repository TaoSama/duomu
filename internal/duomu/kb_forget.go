package duomu

import (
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
		touches := slices.ContainsFunc(manifest.Receipts, func(k kbReceiptKey) bool { return k.Source == source }) ||
			slices.ContainsFunc(manifest.Provenance, func(k kbProvenanceKey) bool { return k.Source == source })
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
	profiles, err := kbForgetProfilesTx(tx, affectedSources, e.clock().Unix())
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
		MergedPath: merged.Path, At: time.Now().Unix(),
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
	// An exclusion is local to the folded topic. Keep both directions of
	// that pair, its pending candidates and its original points together
	// on the shell. Otherwise link collisions can either lose the exclusion
	// or transfer it onto unrelated points already accepted by the primary.
	var excluded map[string]bool
	if primary.Kind == kbKindTopic && merged.Kind == kbKindTopic {
		_, blocked, err := kbSourceSets(tx, []string{mergedID}, nil, now)
		if err != nil {
			return "", err
		}
		excluded = blocked[mergedID]
	}
	excludedJSON := "{}"
	if len(excluded) > 0 {
		b, err := json.Marshal(excluded)
		if err != nil {
			return "", err
		}
		excludedJSON = string(b)
	}
	// Drop the generated links first: only what remains moves and can return.
	if err := kbInvalidateGenerationTx(tx, merged); err != nil {
		return "", err
	}
	linkRows, err := tx.Query(`SELECT from_id,to_id,relation,state,holder,evidence FROM kb_links
		WHERE from_id=? OR to_id=? ORDER BY relation, from_id, to_id`, mergedID, mergedID)
	if err != nil {
		return "", err
	}
	for linkRows.Next() {
		var k kbLinkKey
		if err := linkRows.Scan(&k.FromID, &k.ToID, &k.Relation, &k.State, &k.Holder, &k.Evidence); err != nil {
			linkRows.Close()
			return "", err
		}
		if k.FromID == mergedID && excluded[k.ToID] || k.ToID == mergedID && excluded[k.FromID] {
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

	docRows, err := tx.Query(`SELECT doc_id,route_json FROM search_docs WHERE json_extract(route_json, '$.id')=?`, mergedID)
	manifest.SearchDocs, err = kbCollectRows(docRows, err, func(r *sql.Rows) (kbSearchRoute, error) {
		var d kbSearchRoute
		return d, r.Scan(&d.DocID, &d.RouteJSON)
	})
	if err != nil {
		return "", err
	}
	isTopicMerge := primary.Kind == kbKindTopic || merged.Kind == kbKindTopic
	if isTopicMerge {
		// Topic search_docs are derived from visible points and rebuilt from
		// scratch on merge/unmerge; never record or re-point stale topic docs.
		manifest.SearchDocs = slices.DeleteFunc(manifest.SearchDocs, func(d kbSearchRoute) bool {
			return strings.HasPrefix(d.DocID, "kb:"+kbKindTopic+":") || strings.HasPrefix(d.DocID, "kbpub:"+kbKindTopic+":")
		})
	}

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
	// A self-referential link only moves once: applying both updates would
	// collapse it into a primary-to-primary row that can no longer be reversed.
	// Colliding edges already owned by primary are dropped from merged and
	// flagged in the manifest so unmerge restores merged without taking primary's.
	if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET from_id=? WHERE from_id=? AND to_id<>?
		AND to_id NOT IN (SELECT key FROM json_each(?))`, primaryID, mergedID, mergedID, excludedJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE from_id=? AND to_id<>?
		AND to_id NOT IN (SELECT key FROM json_each(?))`, mergedID, mergedID, excludedJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET to_id=? WHERE to_id=? AND from_id<>?
		AND from_id NOT IN (SELECT key FROM json_each(?))`, primaryID, mergedID, mergedID, excludedJSON); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`DELETE FROM kb_links WHERE to_id=? AND from_id<>?
		AND from_id NOT IN (SELECT key FROM json_each(?))`, mergedID, mergedID, excludedJSON); err != nil {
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
					return excluded[ref.ID]
				})
				if keepOriginal {
					move = kbSurvivingEvidence(original, excluded)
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
				AND source_id NOT IN (SELECT key FROM json_each(?)) RETURNING id`, primaryID, mergedID, excludedJSON)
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
		if err := kbDeleteTopicSearchDocsTx(tx, mergedID); err != nil {
			return "", err
		}
		if primary.Kind == kbKindTopic {
			if err := kbDeleteTopicSearchDocsTx(tx, primaryID); err != nil {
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
	if isTopicMerge {
		if _, err := tx.Exec(`UPDATE search_docs SET route_json=json_set(route_json, '$.id', ?)
			WHERE json_extract(route_json, '$.id')=?
				AND doc_id NOT LIKE 'kb:topic:%' AND doc_id NOT LIKE 'kbpub:topic:%'`, primaryID, mergedID); err != nil {
			return "", err
		}
	} else {
		if _, err := tx.Exec(`UPDATE search_docs SET route_json=json_set(route_json, '$.id', ?)
			WHERE json_extract(route_json, '$.id')=?`, primaryID, mergedID); err != nil {
			return "", err
		}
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
func kbSplitProfilesTx(tx *sql.Tx, primary, merged *kbObject, manifest kbMergeManifest, now int64) (profiles kbForgottenProfiles, err error) {
	if primary.Kind == kbKindPerson || primary.Kind == kbKindProject {
		// Older manifests have no alias list. Learned aliases are dropped then,
		// because nothing tells which of them came from the other archive.
		if _, _, err := profiles.invalidateTx(tx, primary.ID, manifest.PrimaryAliases, now); err != nil {
			return profiles, err
		}
	} else if kbRawKinds[primary.Kind] {
		// The summary, its header fields and the profiles that quoted them all
		// hold the combined conversation. Find those profiles before their
		// generated links are dropped along with the summary.
		if _, err := kbSanitizeStoredMetaTx(tx, primary.ID, now); err != nil {
			return profiles, err
		}
		idsJSON, err := json.Marshal([]string{primary.ID})
		if err != nil {
			return profiles, err
		}
		ids, err := kbProfilesCiting(tx, string(idsJSON))
		if err != nil {
			return profiles, err
		}
		for _, id := range ids {
			if _, _, err := profiles.invalidateTx(tx, id, nil, now); err != nil {
				return profiles, err
			}
		}
		if err := kbInvalidateGenerationTx(tx, primary); err != nil {
			return profiles, err
		}
	}
	if merged.Kind != kbKindPerson && merged.Kind != kbKindProject {
		return profiles, nil
	}
	// The folded cache predates the merge and normally remains exact. If one of
	// its inputs was forgotten meanwhile, no restored link records that loss.
	refs := make([]string, 0, len(manifest.Links))
	for _, l := range manifest.Links {
		refs = append(refs, l.FromID, l.ToID)
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return profiles, err
	}
	logsJSON, err := json.Marshal(manifest.MovedLogIDs)
	if err != nil {
		return profiles, err
	}
	var lost bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM json_each(?) r WHERE NOT EXISTS (SELECT 1 FROM kb_objects WHERE object_id=r.value))
		OR EXISTS (SELECT 1 FROM json_each(?) r WHERE r.value IS NOT NULL AND NOT EXISTS (SELECT 1 FROM kb_project_log WHERE log_id=r.value))`,
		string(refsJSON), string(logsJSON)).Scan(&lost); err != nil {
		return profiles, err
	}
	if lost {
		_, _, err = profiles.invalidateTx(tx, merged.ID, nil, now)
	}
	return profiles, err
}

// unmerge reverses a recorded merge in one idempotent transaction: the
// association rows return to the merged object and the object itself is
// restored to active. Calling it twice is a no-op.
func (e *kbEngine) unmerge(mergeID string) error {
	db := e.db
	var primaryID, manifestPath string
	var split int
	err := db.QueryRow(`SELECT primary_id,manifest_path,split FROM kb_merges WHERE merge_id=?`, mergeID).
		Scan(&primaryID, &manifestPath, &split)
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
	// Load other live (split=0) merge manifests pointing at the same primary so
	// out-of-order unmerge keeps shared links and provenance owned by another
	// still-merged sibling on primary instead of moving them away.
	siblingLinks := map[string]bool{}
	siblingProv := map[string]bool{}
	otherPaths, err := kbStringColumn(db.Query(`SELECT manifest_path FROM kb_merges WHERE primary_id=? AND split=0 AND merge_id<>?`, primaryID, mergeID))
	if err != nil {
		return err
	}
	for _, p := range otherPaths {
		var om kbMergeManifest
		if err := e.store.readJSON(p, &om); err != nil {
			continue
		}
		for _, lk := range om.Links {
			f, t := lk.FromID, lk.ToID
			if f == om.Merged && t == om.Merged {
				continue
			}
			if f == om.Merged {
				f = primaryID
			}
			if t == om.Merged {
				t = primaryID
			}
			siblingLinks[f+"\x00"+t+"\x00"+lk.Relation] = true
		}
		for _, pr := range om.Provenance {
			siblingProv[pr.Source+"\x00"+pr.Ref+"\x00"+pr.Locator] = true
		}
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE kb_merges SET split=1, undone_at=? WHERE merge_id=? AND split=0`,
		time.Now().Unix(), mergeID)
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
	for _, k := range manifest.Receipts {
		// Restore both ownership and the merged object's original
		// materialization path, otherwise the receipt would keep pointing at
		// the primary's file after the split.
		if _, err := tx.Exec(`UPDATE kb_receipts SET object_id=?, path=? WHERE source=? AND ref=? AND line_hash=?`,
			manifest.Merged, manifest.MergedPath, k.Source, k.Ref, k.LineHash); err != nil {
			return err
		}
	}
	now := e.clock().Unix()
	for _, k := range manifest.Provenance {
		firstSeen, lastSeen := k.FirstSeenAt, k.LastSeenAt
		if firstSeen == 0 {
			firstSeen = now
		}
		if lastSeen == 0 {
			lastSeen = now
		}
		if k.Collided || siblingProv[k.Source+"\x00"+k.Ref+"\x00"+k.Locator] {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_provenance(object_id,source,ref,locator,first_seen_at,last_seen_at)
				VALUES(?,?,?,?,?,?)`, manifest.Merged, k.Source, k.Ref, k.Locator, firstSeen, lastSeen); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE OR IGNORE kb_provenance SET object_id=?, first_seen_at=?, last_seen_at=? WHERE object_id=? AND source=? AND ref=? AND locator=?`,
			manifest.Merged, firstSeen, lastSeen, primaryID, k.Source, k.Ref, k.Locator); err != nil {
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
			if _, err := tx.Exec(`DELETE FROM kb_links WHERE from_id=? AND to_id=? AND relation=?`, primaryID, manifest.Merged, k.Relation); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
			VALUES(?,?,?,?,?,?,?)`, k.FromID, k.ToID, k.Relation, k.linkState(), k.linkHolder(), k.Evidence, now); err != nil {
			return err
		}
	}
	// Phase 2: the directional in/out edges, now that no self-link still
	// occupies a potentially colliding key.
	for _, k := range manifest.Links {
		if k.FromID == manifest.Merged && k.ToID == manifest.Merged {
			continue
		}
		mergedFrom, mergedTo := k.FromID, k.ToID
		if mergedFrom == manifest.Merged {
			mergedFrom = primaryID
		}
		if mergedTo == manifest.Merged {
			mergedTo = primaryID
		}
		if k.Collided || siblingLinks[mergedFrom+"\x00"+mergedTo+"\x00"+k.Relation] {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO kb_links(from_id,to_id,relation,state,holder,evidence,updated_at)
				VALUES(?,?,?,?,?,?,?)`, k.FromID, k.ToID, k.Relation, k.linkState(), k.linkHolder(), k.Evidence, now); err != nil {
				return err
			}
			continue
		}
		if k.FromID == manifest.Merged {
			if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET from_id=? WHERE from_id=? AND to_id=? AND relation=?`,
				manifest.Merged, primaryID, k.ToID, k.Relation); err != nil {
				return err
			}
		}
		if k.ToID == manifest.Merged {
			if _, err := tx.Exec(`UPDATE OR IGNORE kb_links SET to_id=? WHERE to_id=? AND from_id=? AND relation=?`,
				manifest.Merged, primaryID, k.FromID, k.Relation); err != nil {
				return err
			}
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
	primary, err := scanKBObject(tx.QueryRow(`SELECT `+kbObjectColumns+` FROM kb_objects WHERE object_id=?`, primaryID))
	if err != nil {
		return err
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
	topicSummaries := map[string]string{}
	profiles, err := kbSplitProfilesTx(tx, primary, merged, manifest, now)
	if err != nil {
		return err
	}
	for _, obj := range []*kbObject{primary, merged} {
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
		if err := e.ingest.rebuildKBAggregateTx(tx, obj); err != nil {
			return err
		}
	}
	if kbRawKinds[primary.Kind] {
		ids, err := kbSplitTopicPointsTx(tx, primary.ID, merged, manifest.At)
		if err != nil {
			return err
		}
		if err := kbInvalidateTopicsTx(tx, ids, now); err != nil {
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
	for _, id := range []string{manifest.Primary, manifest.Merged} {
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
