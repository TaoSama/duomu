"""Durable approval ownership and authoritative observations."""
from contextlib import closing
import hashlib
import os
from pathlib import Path
import sqlite3
import time

import peer

_SCHEMA = """
CREATE TABLE IF NOT EXISTS ticket_approvals (
    approval_key TEXT PRIMARY KEY,
    idempotency_key TEXT NOT NULL,
    account_id TEXT NOT NULL,
    ticket_system TEXT NOT NULL,
    instance_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    action TEXT NOT NULL,
    approver_id TEXT NOT NULL,
    task_version TEXT NOT NULL,
    state TEXT NOT NULL,
    pid INTEGER NOT NULL DEFAULT 0,
    executed_at TEXT NOT NULL DEFAULT '',
    updated_at REAL NOT NULL,
    attempt_id TEXT NOT NULL DEFAULT ''
)
"""

_INSERT = """
INSERT INTO ticket_approvals(
    approval_key, idempotency_key, account_id, ticket_system, instance_id, task_id,
    action, approver_id, task_version, attempt_id, state, executed_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, 'APPROVE', ?, ?, ?, ?, ?, ?)
"""


def business_keys(account, system, instance, task):
    key = f"{account}|{system}|{instance}|{task}|APPROVE"
    return key, hashlib.sha256(key.encode()).hexdigest()[:32]


class ApprovalStore:
    def __init__(self, data_dir):
        if not data_dir:
            raise peer.Error("refused", "缺少扩展数据目录，无法持久化审批幂等状态")
        self.path = Path(data_dir) / "ticket_approvals.sqlite3"

    def __enter__(self):
        os.makedirs(self.path.parent, mode=0o700, exist_ok=True)
        os.close(os.open(self.path, os.O_WRONLY | os.O_CREAT, 0o600))
        os.chmod(self.path, 0o600)
        with closing(sqlite3.connect(self.path)) as init:
            init.execute("PRAGMA secure_delete=ON")
            init.execute("PRAGMA synchronous=FULL")
            # Hold a write reservation across schema discovery and migration.
            with init:
                init.execute("BEGIN IMMEDIATE")
                init.execute(_SCHEMA)
                columns = {row[1] for row in init.execute("PRAGMA table_info(ticket_approvals)")}
                if "attempt_id" not in columns:
                    init.execute("ALTER TABLE ticket_approvals ADD COLUMN attempt_id TEXT NOT NULL DEFAULT ''")
        self.db = sqlite3.connect(self.path)
        try:
            self.db.execute("PRAGMA synchronous=FULL")
        except sqlite3.Error:
            self.db.close()
            raise
        return self

    def __exit__(self, *_):
        self.db.close()

    def get(self, key):
        return self.db.execute(
            "SELECT state, executed_at, attempt_id FROM ticket_approvals WHERE approval_key=?", (key,)
        ).fetchone()

    def claim(self, key, idem, account, system, instance, task, approver, version, attempt):
        with self.db:
            result = self.db.execute(_INSERT + "ON CONFLICT(approval_key) DO NOTHING",
                                     (key, idem, account, system, instance, task, approver, version,
                                      attempt, "in_flight", "", time.time()))
            return result.rowcount == 1

    def release(self, key, attempt):
        with self.db:
            self.db.execute(
                "DELETE FROM ticket_approvals WHERE approval_key=? AND attempt_id=? AND state='in_flight'",
                (key, attempt),
            )

    def finish(self, key, attempt, state):
        with self.db:
            self.db.execute(
                "UPDATE ticket_approvals SET state=?, updated_at=? "
                "WHERE approval_key=? AND attempt_id=? AND state='in_flight'",
                (state, time.time(), key, attempt),
            )

    def confirm(self, key, idem, account, system, instance, task, approver, version, attempt, executed_at):
        with self.db:
            self.db.execute(_INSERT + """
                ON CONFLICT(approval_key) DO UPDATE SET
                    state='approved', attempt_id=excluded.attempt_id, updated_at=excluded.updated_at,
                    executed_at=CASE WHEN ticket_approvals.attempt_id<>'' AND ticket_approvals.executed_at<>''
                                     THEN ticket_approvals.executed_at ELSE excluded.executed_at END
            """, (key, idem, account, system, instance, task, approver, version,
                  attempt, "approved", executed_at, time.time()))
