#!/usr/bin/env python3
"""Read-only offline inspector for KB topics affected by hidden-source visibility bugs.

Safety guarantees:
- Opens ONLY an offline snapshot copy in SQLite read-only mode (?mode=ro) and
  executes `PRAGMA query_only = ON` immediately after connecting.
- Refuses live default data paths (~/.duomu, ~/.collie) and databases with
  active -wal/-shm sidecars unless you explicitly pass a clean offline copy.
- Prints ONLY topic IDs, issue types and aggregate counts — NEVER titles,
  point texts, reasons, notes, summaries, or source contents.

How to rebuild ONLY the affected topics after deploying the fix:
1. Run this script on an offline read-only snapshot copy (`sqlite3 .backup` or
   closed copy) to obtain the exact list of affected `topic_id`s and issue types.
2. Deploy the patched binary first: read paths (map, search, summary, agent show)
   immediately fail closed on stale/mixed-source topics before rebuild finishes.
3. For `stuck_visible_pending`: no manual action needed — the patched
   `scheduleTopicMerges` picks up visible pending candidates automatically.
4. For `single_hidden_point`, `mixed_hidden_point`, `unlocked_note_with_hidden_point`,
   `stale_output_hash`, and `stale_search_doc`:
   - In a maintenance window (with the KB worker paused/stopped, after taking a
     backup), invalidate ONLY those `topic_id`s:
       * `UPDATE kb_objects SET output_hash='stale' WHERE kind='topic' AND object_id IN (<ids>);`
       * `UPDATE kb_entity_meta SET note='', dirty=1 WHERE object_id IN (<ids>) AND instr(locked_fields_json, '"note"') = 0;`
       * Delete their `kb:topic:<id>`, `kbpub:topic:<id>`, and any re-pointed
         `kb:topic:%` rows in `search_docs` (plus matching `search_fts` rowids),
         and bump `search_delete_gen`.
   - Start the patched binary and trigger normal maintenance (`reconcileMaterializedFiles`
     -> `reconcileDerivedTopics`), which rebuilds `summary.md` and `search_docs`
     strictly from currently visible points ONLY for those stale topics (0 model calls).
5. Optional for `mixed_hidden_point`: if you want the surviving visible sibling
   sources to re-extract pure-visible points immediately, reset `distill_mark=''`,
   `distill_at=0` on `kb_entity_meta` and delete `done`/`failed` `lane='topic'`
   rows in `kb_jobs` ONLY for those surviving visible sibling `source_id`s.
"""

from __future__ import annotations

import argparse
import json
import os
import sqlite3
import sys
import time
from collections import Counter, defaultdict
from pathlib import Path
from urllib.parse import quote


def refuse_live_path(db_path: Path) -> None:
    resolved = db_path.resolve()
    home = Path.home().resolve()
    for live_dir in (home / ".duomu", home / ".collie"):
        try:
            resolved.relative_to(live_dir)
            raise SystemExit(
                f"REFUSED: {resolved} is inside live data directory {live_dir}. "
                "Create an offline snapshot copy in a temporary directory (chmod 600) first."
            )
        except ValueError:
            pass
    for suffix in ("-wal", "-shm"):
        sidecar = Path(str(resolved) + suffix)
        if sidecar.exists() and sidecar.stat().st_size > 0:
            raise SystemExit(
                f"REFUSED: active SQLite sidecar {sidecar.name} detected. "
                "Use a consistent offline snapshot copy (e.g. sqlite3 .backup) instead."
            )


def connect_readonly(db_path: Path) -> sqlite3.Connection:
    uri = f"file:{quote(str(db_path.resolve()))}?mode=ro"
    conn = sqlite3.connect(uri, uri=True)
    conn.execute("PRAGMA query_only = ON")
    conn.execute("PRAGMA temp_store = MEMORY")
    return conn


def inspect_db(conn: sqlite3.Connection, now: int) -> dict:
    cur = conn.cursor()

    live_sources: set[str] = set()
    for (oid,) in cur.execute(
        """SELECT object_id FROM kb_objects
           WHERE status IN ('active', 'fading')
             AND sensitive = 0
             AND (expire_at = 0 OR expire_at > ?)""",
        (now,),
    ):
        live_sources.add(oid)

    topics: dict[str, tuple[str, str, int, int]] = {}
    for oid, status, output_hash, sensitive, expire_at in cur.execute(
        """SELECT object_id, status, COALESCE(output_hash, ''), sensitive, expire_at
           FROM kb_objects WHERE kind = 'topic'"""
    ):
        topics[oid] = (status, output_hash, sensitive, expire_at)

    meta_by_topic: dict[str, tuple[bool, bool, bool]] = {}
    for oid, note, locked_json, dirty in cur.execute(
        """SELECT m.object_id, COALESCE(m.note, ''), COALESCE(m.locked_fields_json, '[]'), COALESCE(m.dirty, 0)
           FROM kb_entity_meta m
           JOIN kb_objects o ON o.object_id = m.object_id
           WHERE o.kind = 'topic'"""
    ):
        try:
            locked = json.loads(locked_json)
        except Exception:
            locked = []
        meta_by_topic[oid] = (bool(note.strip()), "note" in locked, bool(dirty))

    excluded_pairs: set[tuple[str, str]] = set()
    for from_id, to_id in cur.execute(
        "SELECT from_id, to_id FROM kb_links WHERE state = 'excluded'"
    ):
        excluded_pairs.add((from_id, to_id))
        excluded_pairs.add((to_id, from_id))

    issues: dict[str, set[str]] = defaultdict(set)
    topic_has_points: set[str] = set()

    for topic_id, sources_json in cur.execute(
        "SELECT topic_id, COALESCE(sources_json, '[]') FROM kb_topic_points"
    ):
        if topic_id not in topics:
            continue
        status, _, sensitive, expire_at = topics[topic_id]
        if status == "trashed" or sensitive != 0 or (expire_at > 0 and expire_at <= now):
            continue
        topic_has_points.add(topic_id)
        try:
            refs = json.loads(sources_json)
        except Exception:
            refs = []
        if not refs:
            continue
        vis_cnt = 0
        hid_cnt = 0
        for ref in refs:
            sid = ref.get("id", "") if isinstance(ref, dict) else ""
            if sid and sid in live_sources and (topic_id, sid) not in excluded_pairs:
                vis_cnt += 1
            else:
                hid_cnt += 1
        if hid_cnt > 0 and vis_cnt > 0:
            issues[topic_id].add("mixed_hidden_point")
        elif hid_cnt > 0:
            issues[topic_id].add("single_hidden_point")

    # Pending candidates: hidden-only starvation & stuck dirty=0 visible pending.
    pend_vis: Counter[str] = Counter()
    pend_hid: Counter[str] = Counter()
    for topic_id, source_id in cur.execute(
        "SELECT topic_id, COALESCE(source_id, '') FROM kb_topic_pending"
    ):
        if topic_id not in topics:
            continue
        status, _, sensitive, expire_at = topics[topic_id]
        if status == "trashed" or sensitive != 0 or (expire_at > 0 and expire_at <= now):
            continue
        if not source_id or (source_id in live_sources and (topic_id, source_id) not in excluded_pairs):
            pend_vis[topic_id] += 1
        else:
            pend_hid[topic_id] += 1

    for tid in set(pend_vis) | set(pend_hid):
        if pend_hid[tid] > 0 and pend_vis[tid] == 0:
            issues[tid].add("hidden_only_pending")
        if pend_vis[tid] > 0:
            _, _, dirty = meta_by_topic.get(tid, (False, False, False))
            if not dirty:
                issues[tid].add("stuck_visible_pending")

    # Legacy kb_generated referencing hidden sources.
    for node_id, source_id in cur.execute(
        """SELECT g.node_id, g.source_id
           FROM kb_generated g
           JOIN kb_objects t ON t.object_id = g.node_id
           WHERE t.kind = 'topic' AND t.status IN ('active', 'fading') AND t.sensitive = 0"""
    ):
        if source_id not in live_sources or (node_id, source_id) in excluded_pairs:
            issues[node_id].add("legacy_hidden_generated")

    # Search docs: stale topic docs or re-pointed merged topic docs.
    topic_search_docs: dict[str, list[str]] = defaultdict(list)
    for doc_id, route_id in cur.execute(
        """SELECT doc_id, COALESCE(json_extract(route_json, '$.id'), '')
           FROM search_docs
           WHERE doc_id LIKE 'kb:topic:%' OR doc_id LIKE 'kbpub:topic:%'"""
    ):
        if route_id:
            topic_search_docs[route_id].append(doc_id)

    for tid, (status, output_hash, sensitive, expire_at) in topics.items():
        if status == "trashed" or sensitive != 0 or (expire_at > 0 and expire_at <= now):
            continue
        t_issues = issues.get(tid, set())
        has_hidden_pt = "mixed_hidden_point" in t_issues or "single_hidden_point" in t_issues
        has_note, note_locked, _ = meta_by_topic.get(tid, (False, False, False))
        if has_hidden_pt and has_note and not note_locked:
            issues[tid].add("unlocked_note_with_hidden_point")
        if output_hash == "stale" or (tid in topic_has_points and not output_hash):
            issues[tid].add("stale_output_hash")
        docs = topic_search_docs.get(tid, [])
        if docs:
            expected_docs = {f"kb:topic:{tid}", f"kbpub:topic:{tid}"}
            repointed = any(d not in expected_docs for d in docs)
            if repointed or has_hidden_pt or output_hash == "stale":
                issues[tid].add("stale_search_doc")

    by_issue: Counter[str] = Counter()
    affected = []
    for tid in sorted(issues):
        kinds = sorted(issues[tid])
        for k in kinds:
            by_issue[k] += 1
        affected.append({"topic_id": tid, "issues": kinds})

    return {
        "checked_at": now,
        "total_topics": len(topics),
        "affected_topic_count": len(affected),
        "issue_counts": dict(sorted(by_issue.items())),
        "affected_topics": affected,
    }


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Read-only offline inspection of KB topics affected by hidden-source visibility bugs (no content output)."
    )
    parser.add_argument("snapshot_db", help="Path to an OFFLINE read-only snapshot copy of kb.sqlite")
    parser.add_argument(
        "--now",
        type=int,
        default=int(time.time()),
        help="Unix timestamp for expiry evaluation (default: current epoch seconds)",
    )
    parser.add_argument("--json", action="store_true", help="Emit JSON output (IDs and issue types only)")
    args = parser.parse_args()

    db_path = Path(args.snapshot_db)
    if not db_path.is_file():
        raise SystemExit(f"ERROR: snapshot file not found: {db_path}")
    refuse_live_path(db_path)

    conn = connect_readonly(db_path)
    try:
        report = inspect_db(conn, args.now)
    finally:
        conn.close()

    if args.json:
        print(json.dumps(report, ensure_ascii=False, indent=2))
    else:
        print(
            f"checked_at={report['checked_at']} total_topics={report['total_topics']} "
            f"affected_topics={report['affected_topic_count']}"
        )
        for issue, cnt in report["issue_counts"].items():
            print(f"  issue={issue}: {cnt}")
        for row in report["affected_topics"]:
            print(f"{row['topic_id']}\t{','.join(row['issues'])}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
