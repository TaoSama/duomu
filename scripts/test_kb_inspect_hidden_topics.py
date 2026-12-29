"""Exercise the offline inspector against temporary, synthetic snapshots."""

import hashlib
import json
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).with_name("kb-inspect-hidden-topics.py")
SECRET = "synthetic-private-content"


class InspectorTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.snapshot = self.root / "test ?#%.sqlite"
        self.db = sqlite3.connect(self.snapshot, isolation_level=None)
        self.addCleanup(self.db.close)
        self.db.executescript("""
            PRAGMA journal_mode=WAL;
            CREATE TABLE kb_objects(object_id PRIMARY KEY, kind, status DEFAULT 'active',
                sensitive DEFAULT 0, expire_at DEFAULT 0, output_hash DEFAULT '',
                input_hash DEFAULT 'v1', private DEFAULT 0, title DEFAULT 'title');
            CREATE TABLE kv(k PRIMARY KEY,v);
            CREATE TABLE kb_entity_meta(object_id, note, locked_fields_json, dirty);
            CREATE TABLE kb_topic_points(topic_id, sources_json);
            CREATE TABLE kb_links(from_id, to_id, state);
            CREATE TABLE kb_topic_pending(topic_id, source_id);
            CREATE TABLE kb_generated(node_id, source_id);
            CREATE TABLE kb_project_log(project_id);
            CREATE TABLE kb_receipts(object_id);
            CREATE TABLE kb_jobs(object_id, lane, input_hash, status, dedupe_key);
            CREATE TABLE search_docs(doc_id, route_json, body, title DEFAULT 'title',
                kind DEFAULT 'kb', meta DEFAULT '');
            INSERT INTO kb_objects(object_id, kind) VALUES
                ('t','topic'), ('u','topic'), ('chat','chat'), ('doc','doc'),
                ('p','project'), ('hidden','chat'), ('expired','chat');
            UPDATE kb_objects SET sensitive=1 WHERE object_id='hidden';
            UPDATE kb_objects SET expire_at=100 WHERE object_id='expired';
            UPDATE kb_objects SET status='fading' WHERE object_id='chat';
            INSERT INTO kb_receipts VALUES ('chat'), ('doc');
            INSERT INTO kb_jobs VALUES ('chat','compress','v1','done','c'),
                ('doc','compress','v1','done','d'),
                ('chat','topic','v1','done','c1'),
                ('doc','topic','v1','failed','d1');
            INSERT INTO kb_project_log VALUES ('p');
        """)
        self.db.execute("UPDATE kb_objects SET output_hash=? WHERE kind='topic'",
                        (hashlib.sha256(b"clean\x00").hexdigest()[:32],))

    def point(self, topic, *sources):
        refs = [{"id": s} if isinstance(s, str) else s for s in sources]
        self.db.execute("INSERT INTO kb_topic_points VALUES (?,?)", (topic, json.dumps(refs)))

    def inspect(self, *args):
        self.db.close()
        self.assertEqual(list(self.root.iterdir()), [self.snapshot])
        result = self.invoke(self.snapshot, *args)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(SECRET, result.stdout + result.stderr)
        return json.loads(result.stdout)

    def invoke(self, path, *args):
        return subprocess.run([sys.executable, "-B", str(SCRIPT), "--now", "100", "--json",
                               *args, str(path)], text=True, capture_output=True,
                              env={"HOME": str(self.root), "DUOMU_HOME": str(self.root / "custom-home")})

    def test_no_writes_or_sidecars(self):
        self.db.close()
        before = self.snapshot.read_bytes()
        self.inspect()
        self.assertEqual(before, self.snapshot.read_bytes())
        self.assertEqual(list(self.root.iterdir()), [self.snapshot])

    def test_refuse_live_and_uncheckpointed(self):
        self.db.close()
        for suffix in ("-wal", "-shm", "-journal"):
            path = Path(str(self.snapshot) + suffix)
            path.touch()
            self.assertNotEqual(self.invoke(self.snapshot).returncode, 0, suffix)
            path.unlink()
        for name in (".duomu", ".collie", "custom-home"):
            directory = self.root / name
            directory.mkdir()
            path = directory / "kb.sqlite"
            path.write_bytes(self.snapshot.read_bytes())
            alias = self.root / name[1:]
            alias.symlink_to(path)
            self.assertNotEqual(self.invoke(alias).returncode, 0)

    def test_retained_hidden_point_is_not_stale_index(self):
        self.point("t", "hidden", "chat")
        self.db.execute("""INSERT INTO search_docs(doc_id,route_json,body)
                         VALUES ('kb:topic:t','{"id":"t","kind":"topic"}','clean')""")
        report = self.inspect()
        self.assertNotIn("stale_search_doc", report["issue_counts"])
        self.assertEqual(report["affected_topic_count"], 0)
        self.assertIn("需人工核对", json.dumps(report, ensure_ascii=False))

    def test_only_mixed_missing_evidence_needs_repair(self):
        self.point("t", "chat", "doc")  # all live, no evidence required
        self.point("t", "hidden", "expired")
        self.point("t", "hidden", "chat", {"id": "doc", "evidence": {"text": SECRET}})
        self.point("u", "expired", "chat")
        self.point("u", "chat", "p")
        self.db.execute("INSERT INTO kb_links VALUES ('chat','u','excluded')")
        self.point("t", "hidden", {"id": "p", "evidence": {"text": SECRET}})
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["points"], 2)
        self.assertEqual(counts["sources"], 2)
        self.assertEqual(counts["initial_calls_if_approved"], 2)
        self.assertEqual(counts["max_additional_retries"], 8)
        self.assertEqual(counts["calls_by_inspector"], 0)

    def test_skip_duplicate_and_unready_sources(self):
        self.point("t", "chat", "doc", "p", "hidden")
        self.point("u", "chat", "hidden")
        self.db.executescript("""
            DELETE FROM kb_receipts WHERE object_id='doc';
            INSERT INTO kb_jobs VALUES ('chat','topic','v1','running','normal'),
                ('p','topic','log:1','done','repair:p:log:1');
        """)
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["points"], 2)
        self.assertEqual(counts["sources"], 3)
        self.assertEqual(counts["initial_calls_if_approved"], 0)
        self.assertEqual(counts["already_scheduled_or_processed"], 2)
        self.assertEqual(counts["not_ready"], 1)

    def test_deduplicate_across_topics_and_use_last_compression(self):
        self.point("t", "chat", "doc", "hidden")
        self.point("u", "chat", "hidden")
        self.db.execute("INSERT INTO kb_jobs VALUES ('doc','compress','v1','failed','d2')")
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["points"], 2)
        self.assertEqual(counts["sources"], 2)
        self.assertEqual(counts["initial_calls_if_approved"], 1)
        self.assertEqual(counts["merge_calls_if_one_per_topic"], 2)
        self.assertEqual(counts["not_ready"], 1)

    def test_no_topic_history_deferred_to_normal_scheduler(self):
        self.point("t", "chat", "doc", "hidden")
        self.db.executescript("""
            DELETE FROM kb_jobs WHERE lane='topic';
            INSERT INTO kb_jobs VALUES ('chat','topic','v0','done','old'),
                ('doc','topic','v1','done','repair:doc:v1');
        """)
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["initial_calls_if_approved"], 0)
        self.assertEqual(counts["waiting_for_compression"], 0)
        self.assertEqual(counts["already_scheduled_or_processed"], 1)
        self.assertEqual(counts["normal_scheduler"], 1)

    def test_wait_only_when_same_version_has_terminal_topic_job(self):
        self.point("t", "chat", "doc", "hidden")
        self.db.executescript("""
            DELETE FROM kb_jobs WHERE lane='compress';
            DELETE FROM kb_jobs WHERE object_id='chat';
        """)
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["normal_scheduler"], 1)
        self.assertEqual(counts["waiting_for_compression"], 1)
        self.assertEqual(counts["ready_now"], 0)

    def test_already_queued_waiting_is_not_a_new_call(self):
        self.db.executescript("""
            DELETE FROM kb_jobs WHERE lane='compress';
            INSERT INTO kb_jobs VALUES ('doc','topic','v1','pending','repair:doc:v1'),
                ('chat','topic','v0','pending','repair:chat:v0');
        """)
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["queued_waiting_for_compression"], 1)
        self.assertEqual(counts["waiting_for_compression"], 0)
        self.assertEqual(counts["initial_calls_if_approved"], 0)

    def test_public_index_is_title_only(self):
        self.db.execute("""INSERT INTO search_docs(doc_id,route_json,kind,body)
            VALUES ('kbpub:topic:t','{"id":"t","kind":"topic"}','kb_public',''),
                   ('kbpub:topic:u','{"id":"u","kind":"topic"}','kb_public',?)""", (SECRET,))
        self.assertEqual(self.inspect()["affected_topics"],
                         [{"topic_id": "u", "issues": ["stale_search_doc"]}])

    def test_live_old_points_never_count_as_backfill(self):
        self.point("t", "chat", "doc")
        self.db.execute("INSERT INTO kb_entity_meta VALUES ('t',?,'[]',0)", (SECRET,))
        result = self.inspect()
        self.assertEqual(result["affected_topics"], [])
        self.assertEqual(result["manual_review"]["topics"], [])
        self.assertEqual(result["repair_estimate"]["points"], 0)
        self.assertEqual(result["repair_estimate"]["initial_calls_if_approved"], 0)

    def test_unknown_references_and_retained_legacy_data_require_review(self):
        self.point("t")
        self.db.executescript("""
            INSERT INTO kb_generated VALUES ('u','expired');
            INSERT INTO kb_topic_pending VALUES ('u','hidden');
        """)
        self.db.execute("INSERT INTO kb_entity_meta VALUES ('u',?,'[]',0)", (SECRET,))
        result = self.inspect()
        self.assertEqual(result["affected_topics"], [])
        self.assertEqual(result["manual_review"]["topics"], [
            {"topic_id": "t", "reasons": ["unknown_point_provenance"]},
            {"topic_id": "u", "reasons": ["hidden_only_pending", "legacy_hidden_generated",
                                          "unlocked_note_with_hidden_point"]},
        ])

    def test_already_tracked_edges_not_counted_again(self):
        self.point("t", "chat", "hidden")
        self.point("u", "doc", "hidden")
        baseline = {hashlib.sha256(tid + b"\x00hidden\x00").hexdigest()[:32]: held
                    for tid, held in [(b"t", True), (b"u", False)]}
        self.db.execute("INSERT INTO kv VALUES ('kb_topic_repair_baseline',?)",
                        (json.dumps(baseline),))
        counts = self.inspect()["repair_estimate"]
        self.assertEqual(counts["points"], 1)
        self.assertEqual(counts["previously_tracked_points"], 1)
        self.assertEqual(counts["initial_calls_if_approved"], 1)

    def test_detect_drift_repointed_and_invalid_references(self):
        self.db.execute("INSERT INTO kb_topic_points VALUES ('u',?)", (SECRET,))
        self.db.execute("INSERT INTO kb_entity_meta VALUES ('t',?,'[]',0)", (SECRET,))
        self.db.execute("""INSERT INTO search_docs(doc_id,route_json,body)
                         VALUES ('kb:topic:t','{"id":"t","kind":"topic"}',?)""", (SECRET,))
        self.db.execute("""INSERT INTO search_docs(doc_id,route_json,body)
                         VALUES ('kb:topic:old','{"id":"u","kind":"topic"}','clean')""")
        report = self.inspect()
        self.assertEqual(report["issue_counts"]["stale_search_doc"], 2)
        self.assertIn("需人工核对", json.dumps(report, ensure_ascii=False))


if __name__ == "__main__":
    unittest.main()
