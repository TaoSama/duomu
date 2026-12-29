#!/usr/bin/env python3
"""Inspect a standalone, consistent offline KB snapshot. Never pass a live DB.

Use a closed SQLite backup without journal sidecars. The inspector only reads
the database. It never calls a model, creates repair jobs or emits source text.
An offline snapshot cannot prove that a file on another machine is up to date.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import sqlite3
import sys
import time
from collections import Counter, defaultdict
from pathlib import Path

# Keep this estimate aligned with kbJobMaxAttempts and the topic repair budget.
MAX_ATTEMPTS = 5
PER_ROUND = 2
PER_UTC_DAY = 20


def connect_readonly(db_path: Path) -> sqlite3.Connection:
    path = db_path.resolve()
    if not path.is_file():
        raise SystemExit("找不到快照文件。")
    configured_home = os.getenv("DUOMU_HOME")
    if (any(name in path.parts for name in (".duomu", ".collie"))
            or (configured_home and Path(configured_home).expanduser().resolve() in path.parents)):
        raise SystemExit("拒绝读取运行目录，请使用离线副本。")
    # immutable ignores journals entirely. Refuse even empty sidecars, since a
    # concurrent writer could be using the same path.
    for suffix in ("-wal", "-shm", "-journal"):
        if Path(str(path) + suffix).exists():
            raise SystemExit("发现 SQLite 伴随文件，请使用独立的一致性离线副本。")
    conn = sqlite3.connect(path.as_uri() + "?mode=ro&immutable=1", uri=True)
    conn.execute("PRAGMA query_only = ON")
    conn.execute("PRAGMA temp_store = MEMORY")
    return conn


def kb_hash(*parts):
    """Match the truncated, NUL-delimited kbHash used by Go."""
    digest = hashlib.sha256()
    for part in parts:
        digest.update(part.encode() + b"\0")
    return digest.hexdigest()[:32]


def repair_estimate(db, candidates, points, tracked):
    """Count one first attempt per eligible source/version, across all topics."""
    # Read jobs once, in the same order used to select the latest compression.
    # A per-source scan of historical terminal jobs becomes quadratic.
    versions = {}
    compressed = set()
    scheduled = set()
    extracted = set()
    projects = set()
    if candidates:
        logs = dict(db.execute("SELECT project_id,count(*) FROM kb_project_log GROUP BY project_id"))
        for sid, kind, version, receipt in db.execute("""
            SELECT object_id,kind,input_hash,EXISTS(
                SELECT 1 FROM kb_receipts r WHERE r.object_id=o.object_id)
            FROM kb_objects o WHERE kind IN ('chat','doc','project')
        """):
            if sid not in candidates:
                continue
            if kind == "project":
                if logs.get(sid):
                    versions[sid] = f"log:{logs[sid]}"
                    projects.add(sid)  # projects distill directly from their log
            elif version and receipt:
                versions[sid] = version
        for sid, lane, version, status, key in db.execute("""
            SELECT object_id,lane,input_hash,status,dedupe_key FROM kb_jobs
            WHERE lane IN ('topic','compress') ORDER BY rowid
        """):
            if sid not in versions or versions[sid] != version:
                continue
            if lane == "compress":
                if status == "done":
                    compressed.add(sid)
                else:
                    compressed.discard(sid)
            elif status in ("pending", "running") or key == f"repair:{sid}:{version}":
                scheduled.add(sid)
            elif status in ("done", "failed") and not key.startswith("repair:"):
                extracted.add(sid)
    # Previously selected points are absent from candidates. Count their
    # waiting jobs independently, without charging them as new requests.
    queued_waiting, = db.execute("""
        SELECT count(*) FROM kb_jobs j JOIN kb_objects o ON o.object_id=j.object_id
        WHERE j.lane='topic' AND j.status='pending' AND o.kind IN ('chat','doc')
          AND j.input_hash=o.input_hash AND j.dedupe_key='repair:'||j.object_id||':'||j.input_hash
          AND (SELECT c.status FROM kb_jobs c WHERE c.object_id=j.object_id
               AND c.lane='compress' AND c.input_hash=j.input_hash
               ORDER BY c.rowid DESC LIMIT 1) IS NOT 'done'
    """).fetchone()
    eligible = (projects | extracted) - scheduled
    ready = eligible & (compressed | projects)
    waiting = eligible - ready
    no_history = versions.keys() - scheduled - eligible
    calls = len(ready)
    skipped = len(scheduled)
    topics = {tid for sid in ready for tid in candidates[sid]}
    return {
        "calls_by_inspector": 0,
        "points": points,
        "sources": len(candidates),
        "previously_tracked_points": tracked,
        "not_ready": len(candidates) - skipped - calls,
        "normal_scheduler": len(no_history),
        "waiting_for_compression": len(waiting),
        "queued_waiting_for_compression": queued_waiting,
        "ready_now": calls,
        "already_scheduled_or_processed": skipped,
        "initial_calls_if_approved": calls,
        "max_additional_retries": calls * (MAX_ATTEMPTS - 1),
        "merge_calls_if_one_per_topic": len(topics),
        "attempts_per_round": PER_ROUND,
        "attempts_per_utc_day": PER_UTC_DAY,
        "assumptions": (
            "存量补抽默认关闭。仅估算混合点中缺独立证据的可见来源，每个就绪来源版本首次补抽一次。"
            "缺少同版本普通提取终态的聊天和文档由原调度处理。等待压缩的补抽可入队，"
            "未计入当前首轮、重试和合并估算。重试上限按任务计算，含重试的补抽受每轮和 UTC 每日上限限制。"
            "下游合并按每个关联主题一批估算，未计入补抽，可能没有候选、跨主题或分多批。"
            "实际调用随额度、材料、队列及执行结果而变。"
        ),
    }


def parse_json(raw, expected):
    try:
        value = json.loads(raw)
    except (ValueError, TypeError):
        return None
    return value if isinstance(value, expected) else None


def check_search_docs(db, topics, live, issues, review):
    # A hidden point may intentionally survive a clean rebuild. Its presence
    # cannot prove a leak. Check the stored document itself against kbHash.
    orphan_count = 0
    for doc_id, raw, kind, title, body, meta in db.execute("""
        SELECT doc_id, route_json, kind, title, body, meta FROM search_docs
        WHERE doc_id GLOB 'kb:topic:*' OR doc_id GLOB 'kbpub:topic:*'
    """):
        owner = doc_id.split(":", 2)[2]
        route = parse_json(raw, dict) or {}
        target = route.get("id")
        if not isinstance(target, str) or target not in topics:
            if owner in topics:
                issues[owner].add("stale_search_doc")
            else:
                orphan_count += 1
            continue
        output_hash, current_title, private = topics[target]
        public = doc_id.startswith("kbpub:")
        if (target != owner or target not in live or route.get("kind") != "topic"
                or title != current_title or meta):
            issues[target].add("stale_search_doc")
        elif public:
            if kind != "kb_public" or body or private:
                issues[target].add("stale_search_doc")
        elif kind != "kb" or output_hash == "stale":
            issues[target].add("stale_search_doc")
        elif not output_hash:
            review[target].add("unverified_search_doc")
        elif kb_hash(body) != output_hash:
            issues[target].add("stale_search_doc")
    return orphan_count


def inspect_db(db: sqlite3.Connection, now: int) -> dict:
    live = {oid for oid, in db.execute("""
        SELECT object_id FROM kb_objects WHERE status IN ('active','fading')
            AND sensitive=0 AND (expire_at=0 OR expire_at>?)
    """, (now,))}
    topics = {oid: (digest, title, private) for oid, digest, title, private in db.execute("""
        SELECT object_id, output_hash, title, private FROM kb_objects WHERE kind='topic'
    """)}
    excluded = set()
    for a, b in db.execute("SELECT from_id,to_id FROM kb_links WHERE state='excluded'"):
        excluded.update(((a, b), (b, a)))

    def visible(tid, sid):
        return sid in live and (tid, sid) not in excluded

    issues = defaultdict(set)
    review = defaultdict(set)
    candidates = defaultdict(set)
    # A false baseline entry has already passed the selection step. It will not
    # be selected again by enabling backfill, even if no source was ready then.
    stored = db.execute("SELECT v FROM kv WHERE k='kb_topic_repair_baseline'").fetchone()
    baseline = parse_json(stored[0], dict) if stored else {}
    if baseline is None:
        raise SystemExit("补抽记录不可读，需人工核对。")
    points = tracked = 0
    has_points = set()
    active = topics.keys() & live
    for tid, raw in db.execute("SELECT topic_id,sources_json FROM kb_topic_points"):
        if tid not in active:
            continue
        has_points.add(tid)
        refs = parse_json(raw, list)
        if not refs:
            review[tid].add("unknown_point_provenance")
            continue
        hidden = set()
        surviving = set()
        supported = set()
        for ref in refs:
            sid = ref.get("id") if isinstance(ref, dict) else None
            if not isinstance(sid, str) or not sid:
                review[tid].add("unknown_point_provenance")
                continue
            if not visible(tid, sid):
                hidden.add(sid)
                continue
            surviving.add(sid)
            evidence = ref.get("evidence")
            text = evidence.get("text") if isinstance(evidence, dict) else None
            if isinstance(text, str) and text:
                supported.add(sid)
        if not hidden:
            continue
        review[tid].add("mixed_hidden_point" if surviving else "single_hidden_point")
        missing = surviving - supported
        if missing:
            if all(baseline.get(kb_hash(tid, sid)) is False for sid in hidden):
                tracked += 1
                continue
            points += 1
            for sid in missing:
                candidates[sid].add(tid)

    for tid, sid in db.execute("SELECT node_id,source_id FROM kb_generated"):
        if tid in active and not visible(tid, sid):
            review[tid].add("legacy_hidden_generated")

    dirty = set()
    for tid, note, locked_json, is_dirty in db.execute("""
        SELECT object_id,note,locked_fields_json,dirty FROM kb_entity_meta
    """):
        if tid not in active:
            continue
        if is_dirty:
            dirty.add(tid)
        if note and tid in review:
            locked = parse_json(locked_json, list)
            if locked is None or "note" not in locked:
                review[tid].add("unlocked_note_with_hidden_point")

    pending = defaultdict(bool)
    for tid, sid in db.execute("SELECT topic_id,source_id FROM kb_topic_pending"):
        if tid in active:
            pending[tid] |= not sid or visible(tid, sid)
    for tid, has_visible in pending.items():
        if not has_visible:
            review[tid].add("hidden_only_pending")
        elif tid not in dirty:
            review[tid].add("visible_pending_without_dirty_flag")

    for tid in active:
        digest = topics[tid][0]
        if digest == "stale" or (tid in has_points and not digest):
            issues[tid].add("stale_output_hash")

    orphans = check_search_docs(db, topics, live, issues, review)
    counts = Counter(issue for kinds in issues.values() for issue in kinds)
    return {
        "checked_at": now,
        "total_topics": len(topics),
        "affected_topic_count": len(issues),
        "issue_counts": dict(sorted(counts.items())),
        "affected_topics": [{"topic_id": tid, "issues": sorted(issues[tid])}
                            for tid in sorted(issues)],
        "manual_review": {
            "label": "需人工核对",
            "scope": "保留的隐藏点、旧贡献和待处理记录不等于泄露。已删除的引用、说明归属及磁盘文件无法仅凭快照确认。",
            "orphan_search_docs": orphans,
            "topics": [{"topic_id": tid, "reasons": sorted(review[tid])}
                       for tid in sorted(review)],
        },
        "repair_estimate": repair_estimate(db, candidates, points, tracked),
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("snapshot_db", type=Path, help="独立的一致性离线副本")
    parser.add_argument("--now", type=int, default=int(time.time()), help="用于判断过期的 Unix 秒数")
    parser.add_argument("--json", action="store_true", help="输出 JSON")
    args = parser.parse_args()
    try:
        conn = connect_readonly(args.snapshot_db)
        try:
            report = inspect_db(conn, args.now)
        finally:
            conn.close()
    except (OSError, sqlite3.Error):
        raise SystemExit("无法检查离线副本，请确认数据库格式、版本及完整性。") from None
    if args.json:
        print(json.dumps(report, ensure_ascii=False, indent=2))
        return 0
    print(f"主题 {report['total_topics']} 个，确认异常 {report['affected_topic_count']} 个。")
    for row in report["affected_topics"]:
        print(row["topic_id"], ",".join(row["issues"]))
    review = report["manual_review"]
    print(f"{review['label']}，无法对应主题的索引 {review['orphan_search_docs']} 条。{review['scope']}")
    for row in review["topics"]:
        print(row["topic_id"], ",".join(row["reasons"]))
    estimate = report["repair_estimate"]
    print("本次检查调用 0 次。涉及 {points} 个待补点，{sources} 个来源，另有 {previously_tracked_points} 个点已处理过筛选，未就绪 {not_ready} 个，"
          "其中等待压缩 {waiting_for_compression} 个、交原调度 {normal_scheduler} 个。"
          "已安排或已处理 {already_scheduled_or_processed} 个。全库已有 {queued_waiting_for_compression} 个补抽任务在等压缩。"
          "获批后当前预计首次补抽 "
          "{initial_calls_if_approved} 次，额外重试最多 {max_additional_retries} 次，"
          "每轮最多 {attempts_per_round} 次，每日最多 {attempts_per_utc_day} 次。"
          "下游合并估算 {merge_calls_if_one_per_topic} 次。{assumptions}".format(**estimate))
    return 0


if __name__ == "__main__":
    sys.exit(main())
