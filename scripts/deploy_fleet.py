#!/usr/bin/env python3
"""Upgrade nodes, the standby hub and the primary hub to a published release.

Everything goes through the hubs' HTTP API, and every program restarts itself in
place. All computers download and verify the release at the same time as an
online backup runs. Nothing restarts until every download and the backup are
done. Then nodes switch a few at a time, the Router's node after them, then the
standby, then the primary. With --hubs-first the standby and the primary switch
before the nodes. With --database nothing restarts while an approved /ai action
runs, or a message is on its way out. With --check it also waits for results
written elsewhere, such as a drill, and stops if one failed. After these waits it
looks at every computer again. The Router's node and the primary wait until the
Router is idle. Each batch must stay up for a while and keep its sessions before
the next one starts, so the first batch is the trial. The primary also waits
until the computer that holds the knowledge base has stayed healthy. The primary
hub lets one upgrade run at a time, and a deployment waits for the slot an ended
one left behind.

Exit codes: 0 done, 10 the Router is busy or another upgrade is running, 20 a
computer or the network did not answer, 30 the release, backup or final state is
not acceptable. After any failure a line that starts with "STATE:" says which
computers run the release.
"""

import argparse
import collections
import concurrent.futures
import contextlib
import hashlib
import http.client
import json
import os
import re
import sqlite3
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from pathlib import Path

VERSION = re.compile(r"v\d{4}\.\d{4}\.[1-9]\d*")
STATIC = ("app.js", "app.css", "skins.css", "", "sw.js")
POLL_SECONDS = 0.5
BACKUP_RUNNING = "cold snapshot already running"  # ha_sync.go
STAGE_TIMEOUT = 1800  # a computer gives up by itself once its download stands still
BACKUP_TIMEOUT = 300
SWITCH_TIMEOUT = 330  # a node that lost its hub retries for up to five minutes
HUB_TIMEOUT = 90
# A program that crashes at start comes back every few seconds (RestartSec=5),
# so each group must stay up this long before the next one is touched.
STEADY_SECONDS = 10
MAX_RESTARTS = 3
BATCH_SIZE = 3  # a bad release reaches this many computers at most
PAGE_TIMEOUT = 20  # the public proxy may fail briefly after the primary restarted
SESSION_TIMEOUT = 60  # a computer that is back may list its sessions a little later
CLAIM_PATH = "/api/update/run"
CLAIM_RENEW_SECONDS = 20  # the hub keeps a claim for 90 s after the last request
# Upgrading one computer, or a deployment that was killed, leaves a claim nobody
# renews. This outlasts it. A claim still held after that belongs to a live run.
CLAIM_WAIT_SECONDS = 100
CLAIM_BUSY = "upgrade_running"  # upgrade_run.go
ROUTER_TIMEOUT = 600
WORK_TIMEOUT = 180
CHECK_TIMEOUT = 1800
CHECK_MAX_AGE = 3600  # an older result belongs to an earlier attempt
IDLE = ("idle", "done")
UPDATE_FAILED = "update_failed"  # updates.go: the computer kept its old version
# The computer with the knowledge base may drop again right after it reconnects.
# The window covers its longest cold start (45 s), three ownership leases (20 s
# each) and two standby syncs (30 s apart).
KB_STEADY_SECONDS = 60
KB_POLL_SECONDS = 5
KB_TIMEOUT = 180


class DeployError(RuntimeError):
    def __init__(self, code, message):
        super().__init__(message)
        self.code = code


class KnowledgeBaseUnknown(ValueError):
    """The hub did not say where the knowledge base is or how its computer does."""


def number(version):
    return tuple(int(part) for part in version[1:].split("."))


class Hub:
    def __init__(self, url, token):
        self.url = url.rstrip("/")
        self.token = token
        # The hub address is explicit. A system proxy must not see its token.
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def call(self, path, *, method="GET", timeout=15):
        request = urllib.request.Request(
            self.url + path, method=method, data=b"" if method == "POST" else None,
            headers={"Authorization": f"Bearer {self.token}"},
        )
        with self.opener.open(request, timeout=timeout) as response:
            return response.read()

    def json(self, path, **options):
        return json.loads(self.call(path, **options))

    def version(self):
        return self.json("/api/version")

    def update_path(self, action, version, machine, run):
        query = {"tag": version, "run": run, **({"machine": machine} if machine else {})}
        return f"/api/update{action}?{urllib.parse.urlencode(query)}"


def explain(error):
    if isinstance(error, urllib.error.HTTPError):
        return f"HTTP {error.code}: {error.read(1000).decode(errors='replace').strip()}"
    return str(error)


class Claim:
    """Holds the primary hub's only upgrade slot until the deployment ends."""

    def __init__(self, hub, version, allow_direct):
        self.hub = hub
        self.version = version
        self.allow_direct = allow_direct
        self.run = uuid.uuid4().hex
        self.held = False
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self.keep, daemon=True)

    def request(self, method):
        query = urllib.parse.urlencode({"run": self.run, "tag": self.version})
        self.hub.call(f"{CLAIM_PATH}?{query}", method=method)

    def renew(self):
        try:
            self.request("POST")
        except urllib.error.HTTPError as error:
            problem = explain(error)
            if error.code == 409:
                raise DeployError(10, f"another upgrade is running: {problem}") from error
            raise DeployError(20, f"cannot claim the upgrade: {problem}") from error

    def wait_free(self):
        """Claims the slot, after the last run's claim expired if there is one."""
        deadline = time.monotonic() + CLAIM_WAIT_SECONDS
        waiting = False
        while True:
            try:
                return self.renew()
            except DeployError as error:
                if error.code != 10 or time.monotonic() > deadline:
                    raise
                if not waiting:
                    print(f"{error}; waiting up to {CLAIM_WAIT_SECONDS}s for it to end", flush=True)
                    waiting = True
            time.sleep(POLL_SECONDS)

    def __enter__(self):
        try:
            self.wait_free()
        except DeployError as error:
            if error.__cause__.code not in (404, 405) or not self.allow_direct:
                raise
            print("the primary hub predates upgrade claims, make sure nobody else upgrades now", flush=True)
            return self
        self.held = True
        self.thread.start()
        return self

    def check(self):
        """Raises when another upgrade took over, before anything else restarts."""
        if self.held:
            self.renew()

    def keep(self):
        while not self.stop.wait(CLAIM_RENEW_SECONDS):
            try:
                self.renew()
            except (OSError, DeployError) as error:
                # The hub may be restarting. check() decides before each switch.
                print(f"renewing the upgrade claim: {error}", flush=True)

    def __exit__(self, *_):
        self.stop.set()
        if not self.held:
            return
        self.thread.join()
        try:
            self.request("DELETE")
        except OSError as error:
            print(f"the upgrade claim was not released and expires by itself: {explain(error)}", flush=True)


class Timer:
    def __init__(self):
        self.started = time.monotonic()
        self.steps = {}

    def step(self, name, action, *args):
        started = time.monotonic()
        try:
            return action(*args)
        finally:
            self.steps[name] = round(time.monotonic() - started, 1)
            print(f"{name}: {self.steps[name]}s", flush=True)

    def report(self):
        print(json.dumps({"seconds": self.steps, "total": round(time.monotonic() - self.started, 1)}), flush=True)


class Deployment:
    def __init__(self, version, hub, standby, *, allow_direct, backup_done, cold_backup=False, ignore_busy=False, batch_size=BATCH_SIZE, leave=(), hubs_first=False,
                 database="", checks=()):
        self.version = version
        self.hub = hub
        self.standby = standby
        self.allow_direct = allow_direct
        self.backup_done = backup_done
        self.cold_backup = cold_backup
        self.ignore_busy = ignore_busy
        self.batch_size = batch_size
        self.leave = set(leave)
        self.hubs_first = hubs_first
        self.database = database
        self.checks = dict(checks)
        self.left = {}  # version of each computer that is left as it is
        self.nodes = []
        self.primary_outdated = False
        self.names = {}
        self.local_name = ""
        self.router_machine = self.router_pane = ""
        self.kb = None
        self.asked = set()  # computers told to switch
        self.claim = Claim(hub, version, allow_direct)
        self.watcher = self.kb_watch = None  # run kb_steady during an upgrade
        self.kb_node_back = threading.Event()
        self.stopping = threading.Event()

    def router(self):
        state = self.hub.json("/api/super?workers=summary&startup=1")
        return state["queued_router"], state["router"]

    def router_problem(self):
        """Restarting now would drop queued Router events, cut a handover or
        dream, or fail the commands of a working Router."""
        queued, router = self.router()
        if not router["alive"]:
            return "it is not running"
        self.check_router_location(router)
        if queued:
            return f"{queued} event(s) are queued"
        if router.get("handover") or router.get("dreaming"):
            return "it is handing over or dreaming"
        if router.get("status") not in IDLE and not self.ignore_busy:
            return f"it is {router.get('status') or 'in an unknown state'}"
        return ""

    def work_problem(self):
        """A restart would cut an approved /ai action and a message on its way out.
        An action the owner has not answered is stored and can be approved after
        the restart. Only counts and states are printed."""
        if not self.database:
            return ""
        with contextlib.closing(sqlite3.connect(f"{Path(self.database).absolute().as_uri()}?mode=ro", uri=True, timeout=5)) as db:
            def count(query):
                return db.execute(query).fetchone()[0]
            convs = [json.loads(data) for data, in db.execute("SELECT data FROM ext_convs WHERE instr(data, '\"confirm') > 0")]
            asks = [ask for conv in convs for ask in (conv, *(conv.get("topics") or {}).values())]
            found = {
                "approved action(s) wait to run": sum(bool(confirm.get("approved")) for ask in asks for confirm in ask.get("confirms") or []),
                "approved action(s) are running": sum(state["state"] == "claimed" for ask in asks for state in ask.get("confirm_states") or []),
                "request(s) are held": count("SELECT count(*) FROM triggers WHERE status = 'held'"),
                "draft(s) are being written": count("SELECT count(*) FROM inbox_drafts WHERE status = 'pending'"),
                "message(s) are being sent": count("SELECT count(*) FROM ext_outbox WHERE state = 'pending'"),
            }
        workers = self.hub.json("/api/super?workers=summary&entries=0")["workers"]
        ended = ("ended", "stopped", "hibernated")
        states = [row.get("status") or "unknown" for row in workers if row.get("conv") and not any(map(row.get, ended))]
        busy = [state for state in states if state not in IDLE]  # an unknown state may hide work
        found[f"/ai assistant(s) are busy ({', '.join(sorted(set(busy)))})"] = len(busy)
        return ", ".join(f"{number} {what}" for what, number in found.items() if number)

    def wait_router(self, what):
        """Returns once the Router and the work around it can be interrupted. It
        never goes on without that."""
        self.wait_idle(what, {}, (("the Router", ROUTER_TIMEOUT, self.router_problem), self.work()))

    def work(self):
        return "the work in progress", WORK_TIMEOUT, self.work_problem

    @staticmethod
    def wait_idle(what, begun, checks):
        """Waits until all checks report no problem in one pass. Each has its own
        limit. begun keeps when each first had to wait, over several calls too."""
        waited = False
        while True:
            for who, seconds, check in checks:
                code = 10
                try:
                    problem = check()
                except (OSError, KeyError, ValueError, sqlite3.Error) as error:
                    code, problem = 20, f"its state is unknown: {explain(error)}"
                if problem:
                    break
            else:
                return waited
            waited = True
            if who not in begun:
                begun[who] = time.monotonic()
                print(f"waiting for {who} before restarting {what}: {problem}", flush=True)
            if time.monotonic() - begun[who] > seconds:
                raise DeployError(code, f"{who} did not become idle within {seconds}s, {what} was not restarted: {problem}")
            time.sleep(POLL_SECONDS)

    def wait_ready(self):
        """The last look before the first restart. A computer may drop off while
        work ends, and work may begin while the computers are looked at."""
        begun = {}
        self.wait_idle("any computer", begun, (self.work(),))
        while True:
            self.preflight_again()
            if not self.wait_idle("any computer", begun, (self.work(),)):
                return

    def wait_checks(self):
        """Returns once every check from outside passed. One that failed, does not
        belong to this version or is too old stops the deployment at once."""
        deadline = time.monotonic() + CHECK_TIMEOUT
        waiting = dict(self.checks)
        while waiting:
            for name, path in list(waiting.items()):
                try:
                    result = json.loads(Path(path).read_text(encoding="utf-8"))
                    passed = result["ok"] is True and result["version"] == self.version and 0 <= time.time() - result["at"] + 60 <= CHECK_MAX_AGE
                except FileNotFoundError:
                    continue
                except (OSError, KeyError, TypeError, ValueError) as error:
                    raise DeployError(30, f"the result of {name} cannot be read, nothing was restarted: {explain(error)}") from error
                if not passed:
                    raise DeployError(30, f"{name} did not pass for {self.version}, nothing was restarted: {json.dumps(result, ensure_ascii=False)}")
                print(f"{name} passed", flush=True)
                del waiting[name]
            if waiting and time.monotonic() > deadline:
                raise DeployError(30, f"no result within {CHECK_TIMEOUT}s, nothing was restarted: {', '.join(waiting)}")
            time.sleep(POLL_SECONDS)

    def preflight_again(self):
        """The waits take minutes. A computer that dropped off for a moment may come back."""
        deadline = time.monotonic() + SESSION_TIMEOUT
        while True:
            try:
                return self.preflight()
            except DeployError:
                if time.monotonic() > deadline:
                    raise
            time.sleep(POLL_SECONDS)

    def preflight(self):
        self.check_computers()
        self.check_router_and_kb()

    def check_computers(self):
        state = self.hub.version()
        machines = state["machines"]
        self.names = {row["id"]: row["name"] for row in machines}
        self.local_name = next((row["name"] for row in machines if row["local"]), "")
        offline = [row["name"] for row in machines if not row["online"]]
        if offline:
            raise DeployError(30, f"offline: {', '.join(offline)}")
        nodes = {row["id"]: row for row in machines if not row["local"]}
        unknown = sorted(self.leave - nodes.keys())
        if unknown:
            raise DeployError(30, f"cannot leave {', '.join(unknown)}, the nodes are {', '.join(sorted(nodes))}")
        # a node that stays may run a development build, it only has to say which
        versions = {row["name"]: row.get("version", "") for row in machines if row["id"] not in self.leave or not row.get("version")}
        if self.standby:
            role = self.standby.json("/api/ha/probe")["role"]
            if role != "standby":
                raise DeployError(30, f"the standby hub reports role {role}")
            versions["standby hub"] = self.standby.version()["version"]
        for name, current in versions.items():
            if not VERSION.fullmatch(current) or number(current) > number(self.version):
                raise DeployError(30, f"{name} runs {current or 'an unknown version'}, cannot go to {self.version}")
        before, self.left = self.left, {node: nodes[node]["version"] for node in self.leave if nodes[node]["version"] != self.version}
        if self.left != before:
            print(f"left as they are: {self.describe_left()}", flush=True)
        outdated = [row for row in machines if row["version"] != self.version and row["id"] not in self.left]
        self.nodes = [row["id"] for row in outdated if not row["local"]]
        self.primary_outdated = any(row["local"] for row in outdated)
        if self.left and not self.nodes:
            if len(self.left) == len(nodes):
                raise DeployError(30, "every node is left behind, the hubs do not go first")
            if not self.primary_outdated and versions.get("standby hub", self.version) == self.version:
                raise DeployError(30, "nothing to upgrade, everything else already runs this version")
        standby = None if self.standby or not self.primary_outdated else self.active_standby()
        if standby and standby.get("version") != self.version:
            raise DeployError(30, f"the standby {standby['name']} runs {standby.get('version') or 'an unknown version'} and goes "
                                  "before the primary: pass --standby and --standby-token-file, or disable it first")

    def describe_left(self):
        return ", ".join(f"{self.names[node]} ({self.left[node]})" for node in sorted(self.left))

    def wanted_version(self, node):
        return self.left.get(node, self.version)

    def check_router_and_kb(self):
        _, router = self.router()
        self.router_pane, self.router_machine = router.get("pane_id", ""), router.get("machine", "")
        if not self.router_pane:
            raise DeployError(10, "the Router is not running in any pane")
        try:
            self.kb = self.knowledge_base()
        except KnowledgeBaseUnknown as error:
            raise DeployError(30, str(error)) from error
        if self.kb and self.kb["status"] != "on":
            raise DeployError(30, f"the knowledge base is {self.kb['status']}")
        try:
            self.work_problem()
        except (sqlite3.Error, KeyError, ValueError) as error:
            raise DeployError(30, f"cannot read {self.database}: {explain(error)}") from error
        name = self.names.get(self.router_machine, self.router_machine) or "primary hub"
        order = "last node to update" if self.router_machine in self.nodes else "outside the node batches"
        print(f"{len(self.names) - 1} node(s), {len(self.nodes)} to update, Router {router['status']} on {name} ({order})", flush=True)

    def check_router_location(self, router):
        if router.get("machine", "") != self.router_machine:
            raise DeployError(10, "the Router moved after preflight, rerun to resolve the node order")

    def knowledge_base(self):
        """The knowledge base's owner and state, or None when no node holds it."""
        state = self.hub.json("/api/super/kb/settings")
        if not state["settings"]["enabled"]:
            return None
        placement = state.get("placement") or {}
        if "machine" not in placement or "epoch" not in placement:
            raise KnowledgeBaseUnknown("the primary hub does not say which computer holds the knowledge base")
        machine = placement["machine"]
        if not machine:
            return None
        row = next((row for row in self.hub.json("/api/state")["machines"] if row["id"] == machine), {})
        missing = [key for key in ("online", "version", "since") if key not in row]
        if missing:
            name = self.names.get(machine, machine)
            raise KnowledgeBaseUnknown(f"{name} holds the knowledge base, but the hub does not report its {', '.join(missing)}")
        ingestion = state["ingestion"] or {}
        return {"machine": machine, "epoch": placement["epoch"], "status": state["status"],
                "pending": ingestion.get("pending"), "failed": ingestion.get("failed"),
                "online": row["online"], "since": row["since"], "version": row["version"]}

    def active_standby(self):
        """The standby that would take over, or None when none is enabled."""
        state = self.hub.json("/api/ha/status")
        active = state["active_warm_id"]
        return next(row for row in state["warm_standbys"] if row["id"] == active) if active else None

    def kb_problem(self, now):
        before = self.kb
        if not now or (now["machine"], now["epoch"]) != (before["machine"], before["epoch"]):
            return "its owner changed"
        if not now["online"] or now["version"] != self.wanted_version(now["machine"]):
            return "its computer is not back on the expected version"
        if now["status"] != "on":
            return f"it is {now['status']}"
        if now["pending"] != 0:
            return f"{now['pending']} item(s) wait to be stored"
        if now["failed"] is None or now["failed"] > (before["failed"] or 0):
            return "new items failed"
        return ""

    def standby_problem(self, standby, first_sync):
        """The standby restarts inside the window, so this only has to hold at its end."""
        if not standby:
            return ""
        if not standby["reachable"]:
            return "the standby is not reachable"
        if not standby["synced"]:
            return "the standby is not in sync"
        # Only a primary restart waits for a new sync, and with the hubs first it is over.
        return "the standby has not synced since" if not self.hubs_first and standby.get("last_sync_at") == first_sync else ""

    def kb_steady(self):
        """Passes once every check succeeded for the whole window. Any failure or
        reconnection starts the window again."""
        deadline = started = first = None
        problem = "not checked yet"
        while deadline is None or time.monotonic() < deadline:
            if deadline is None and self.kb_node_back.is_set():
                deadline = time.monotonic() + KB_TIMEOUT
            try:
                now = self.knowledge_base()
                problem = self.kb_problem(now)
                if not problem:
                    standby = self.active_standby()
                    current = (now["since"], standby and standby["id"])
                    if started is None or current != first:
                        started, first = time.monotonic(), current
                        first_sync = standby and standby.get("last_sync_at")
                    problem = self.standby_problem(standby, first_sync)
                    if time.monotonic() - started >= KB_STEADY_SECONDS and not problem:
                        return
                    problem = problem or "the window is not over"
                else:
                    started = None
            except (OSError, KeyError, StopIteration, ValueError) as error:
                started, problem = None, explain(error)
            if self.stopping.wait(KB_POLL_SECONDS):
                return  # another step failed, and its error is the one to report
        kept = "" if self.hubs_first else ", the primary hub was not restarted"
        raise DeployError(20, f"the knowledge base did not settle{kept}: {problem}")

    def run_id(self, hub):
        """The standby cannot release a claim, but lets the same run in again. All
        deployments of a version share one there, so a failed one can be repeated
        at once. The claim on the primary still keeps them apart."""
        return f"deploy:{self.version}" if hub is self.standby else self.claim.run

    def label(self, hub, machine):
        return self.names.get(machine, machine) if machine else ("primary hub" if hub is self.hub else "standby hub")

    def stage(self, hub, machine):
        """Returns an error, or "" when the computer holds the verified release."""
        deadline = time.monotonic() + CLAIM_WAIT_SECONDS
        while True:
            try:
                hub.call(hub.update_path("/stage", self.version, machine, self.run_id(hub)), method="POST", timeout=STAGE_TIMEOUT)
                return ""
            except urllib.error.HTTPError as error:
                if error.code in (404, 405) and self.allow_direct:
                    print(f"{self.label(hub, machine)} predates staging and will download while switching", flush=True)
                    return ""
                problem = explain(error)
                # Something else upgraded the standby, which has its own claim.
                if hub is not self.standby or CLAIM_BUSY not in problem or time.monotonic() > deadline:
                    return f"{self.label(hub, machine)}: {problem}"
            except OSError as error:
                return f"{self.label(hub, machine)}: {error}"
            time.sleep(POLL_SECONDS)

    def backup(self):
        if self.backup_done:
            return ""
        if self.database and not self.cold_backup:
            return self.local_backup()
        try:
            cold = self.hub.json("/api/ha/status")["cold"]
            if not cold["machine_id"]:
                return "backup: cold backup is off. Turn it on, or pass --backup-done after verifying a built-in cold backup"
            kb_deadline = time.monotonic() + KB_TIMEOUT
            self.wait_backup_kb(kb_deadline)
            deadline = time.monotonic() + BACKUP_TIMEOUT
            while True:
                try:
                    # Answers after the backup node verified the files and the database.
                    self.hub.call("/api/ha/cold/snapshot", method="POST", timeout=BACKUP_TIMEOUT)
                    return ""
                except urllib.error.HTTPError as error:
                    problem = explain(error)
                    # A scheduled backup may be running. It started before this
                    # deployment, so take a new one when it ends.
                    if BACKUP_RUNNING not in problem or time.monotonic() > deadline:
                        return f"backup: {problem}"
                time.sleep(POLL_SECONDS)
                self.wait_backup_kb(kb_deadline)
        except (OSError, KeyError, ValueError) as error:
            return f"backup: {explain(error)}"

    def local_backup(self):
        src_path = Path(self.database).absolute()
        dst = src_path.with_name(f"{src_path.name}.pre-upgrade")
        part = src_path.with_name(f"{src_path.name}.pre-upgrade.part")
        try:
            part.unlink(missing_ok=True)
            os.close(os.open(part, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
            with contextlib.closing(sqlite3.connect(f"{src_path.as_uri()}?mode=ro", uri=True, timeout=15)) as src, \
                    contextlib.closing(sqlite3.connect(part, timeout=15)) as out:
                src.backup(out)
            with contextlib.closing(sqlite3.connect(f"{part.as_uri()}?mode=ro", uri=True, timeout=15)) as check:
                rows = check.execute("PRAGMA integrity_check").fetchall()
            if rows != [("ok",)] or part.stat().st_size == 0:
                raise ValueError(f"integrity_check failed: {rows[:3]}")
            os.replace(part, dst)
            print(f"local backup verified: {dst} ({dst.stat().st_size} bytes)", flush=True)
            return ""
        except (OSError, sqlite3.Error, ValueError) as error:
            part.unlink(missing_ok=True)
            return f"local backup: {error}"

    def wait_backup_kb(self, deadline):
        """Let current KB writes drain before asking for the built-in snapshot."""
        waiting = False
        while (remaining := deadline - time.monotonic()) > 0:
            kb = self.hub.json("/api/super/kb/settings", timeout=min(15, remaining))
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            if not kb["settings"]["enabled"]:
                return
            ingestion = kb.get("ingestion") or {}
            generation = kb.get("generation") or {}
            if (kb["status"] == "on" and ingestion.get("pending") == 0
                    and generation.get("pending") == 0 and generation.get("state") in ("ready", "unbound")):
                return
            failed = generation.get("failed") or 0
            if (kb["status"] == "on" and ingestion.get("pending") == 0
                    and generation.get("pending") == 0 and generation.get("state") == "error"
                    and failed > 0 and not generation.get("warning_since")):
                noun = "job" if failed == 1 else "jobs"
                details = [part for part in (
                    generation.get("last_error_code"),
                    f"HTTP {generation['last_error_http_status']}" if generation.get("last_error_http_status") else "",
                    generation.get("last_error_reason"),
                ) if part]
                suffix = f" ({'; '.join(details)})" if details else ""
                raise ValueError(
                    f"the knowledge base did not settle before backup: "
                    f"{failed} failed generation {noun} with no pending or running work{suffix}; "
                    f"inspect/retry KB generation or pass --backup-done after verifying a built-in cold backup"
                )
            if not waiting:
                print("waiting for the knowledge base before taking a backup", flush=True)
                waiting = True
            time.sleep(min(KB_POLL_SECONDS, remaining))
        raise ValueError(f"the knowledge base did not settle before backup within {KB_TIMEOUT}s")

    def prepare(self):
        targets = [(self.hub, node) for node in self.nodes]
        targets += [(hub, "") for hub in (self.standby, self.hub) if hub]
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(targets) + 2) as executor:
            # Downloading changes nothing, so it need not wait for these checks.
            checks = executor.submit(self.check_router_and_kb)
            jobs = [executor.submit(self.stage, *target) for target in targets] + [executor.submit(self.backup)]
            problems = [job.result() for job in jobs if job.result()]
        checks.result()
        if problems:
            raise DeployError(20, "nothing was restarted. " + "; ".join(problems))

    def switch(self, hub, machine=""):
        """Returns an error when the computer refused, or "" when its version decides."""
        label = self.label(hub, machine)
        if machine or hub is self.standby:
            self.check_router_location(self.router()[1])
        self.asked.add(label)
        try:
            hub.call(hub.update_path("", self.version, machine, self.run_id(hub)), method="POST", timeout=SWITCH_TIMEOUT)
        except urllib.error.HTTPError as error:
            problem = f"{label}: {explain(error)}"
            # The hub answers 502 to 504 when a node restarted before replying.
            if error.code not in (502, 503, 504) or UPDATE_FAILED in problem:
                return problem
            print(f"{problem}; checking its version", flush=True)
        except OSError as error:
            # The program may restart before its answer arrives.
            print(f"{label}: {error}; checking its version", flush=True)
        return ""

    def node_states(self, nodes, any_version=False):
        """Returns what is wrong with the nodes, and when each one connected."""
        rows = {row["id"]: row for row in self.hub.json("/api/state")["machines"]}
        late, since = [], {}
        for node in nodes:
            row = rows.get(node)
            if row and row["online"] and (any_version or row.get("version") == self.wanted_version(node)):
                since[node] = row["since"]
            else:
                late.append(self.names[node])
        return f"not back {'online' if any_version else 'on the expected version'}: " + ", ".join(late) if late else "", since

    def wait(self, what, seconds, check, steady=None):
        """Waits until check() reports no problem for long enough. It returns the
        problem, and when each node connected."""
        deadline = time.monotonic() + seconds
        steady = STEADY_SECONDS if steady is None else steady
        started, last, restarts = None, {}, collections.Counter()
        problem = "not checked yet"
        while time.monotonic() < deadline:
            try:
                problem, since = check()
            except (OSError, KeyError, ValueError) as error:
                problem = explain(error)
            if problem:
                started = None
            else:
                restarts.update(node for node in last if since[node] != last[node])
                looping = [self.names[node] for node, count in restarts.items() if count >= MAX_RESTARTS]
                if looping:
                    raise DeployError(20, f"{what} failed: {', '.join(looping)} keeps restarting")
                if started is None or since != last:
                    started, last = time.monotonic(), since
                if time.monotonic() - started >= steady:
                    return
                problem = "it did not stay up long enough"
            time.sleep(POLL_SECONDS)
        raise DeployError(20, f"{what} did not finish: {problem}")

    def batches(self):
        """The knowledge base's computer goes first, because the primary waits for
        it longest. The Router's computer is not in any batch."""
        nodes = [node for node in self.nodes if node != self.router_machine]
        nodes.sort(key=lambda node: not self.kb or node != self.kb["machine"])
        return [nodes[start:start + self.batch_size] for start in range(0, len(nodes), self.batch_size)]

    def sessions(self, nodes):
        """The panes with a running agent on these computers, and their names. The
        Router is left out: it may move, and hub_problem() checks it."""
        state = self.hub.json("/api/state")
        if state.get("ok") is not True:
            raise ValueError("the hub cannot list the sessions")
        return {row["pane_id"]: row["name"] for row in state["agents"] if row["machine"] in nodes and not row["is_router"]}

    def lost_sessions(self, nodes, before):
        """Names the sessions that are gone, except those somebody stopped, that
        went to sleep or that moved. The hub clears the pane of a worker whose
        agent died, so a row without a pane explains nothing by itself."""
        now = self.sessions(nodes)
        gone = {pane: name for pane, name in before.items() if pane not in now}
        if not gone:
            return ""
        workers = {row["name"]: row for row in self.hub.json("/api/super?workers=all&startup=1")["workers"]}

        def ended(pane, name):
            row = workers.get(name)
            return row and (row.get("stopped") or row.get("hibernated") or row.get("pane_id") not in (None, "", pane))
        lost = [f"{name} ({pane})" for pane, name in gone.items() if not ended(pane, name)]
        return "sessions are gone: " + ", ".join(lost) if lost else ""

    def switch_nodes(self, nodes):
        self.claim.check()
        sessions = self.sessions(nodes)
        self.check_router_location(self.router()[1])
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(nodes)) as executor:
            problems = [problem for problem in executor.map(lambda node: self.switch(self.hub, node), nodes) if problem]
        if problems:
            raise DeployError(20, "node update failed. " + "; ".join(problems))
        holds_kb = self.kb and self.kb["machine"] in nodes
        if holds_kb:
            self.kb_watch = self.watcher.submit(self.kb_steady)
        self.wait("node update", SWITCH_TIMEOUT, lambda: self.node_states(nodes))
        if holds_kb:
            self.kb_node_back.set()
        self.wait_sessions(nodes, sessions)

    def wait_sessions(self, nodes, before):
        self.wait("session check", SESSION_TIMEOUT, lambda: (self.lost_sessions(nodes, before), {}), steady=0)

    def switch_hub(self, hub):
        self.claim.check()
        problem = self.switch(hub)
        if problem:
            raise DeployError(20, f"hub update failed. {problem}")

    def switch_router_node(self):
        self.wait_router("its computer")
        self.switch_nodes([self.router_machine])

    def switch_standby(self):
        if self.standby.version()["version"] != self.version:
            self.switch_hub(self.standby)

        def check():
            if self.standby.version()["version"] != self.version:
                return "still on the old version", {}
            role = self.standby.json("/api/ha/probe")["role"]
            return "" if role == "standby" else f"role is {role}", {}
        self.wait("standby hub update", HUB_TIMEOUT, check)

    def switch_primary(self):
        if self.hub.version()["version"] != self.version:
            self.wait_router("the primary hub")
            self.switch_hub(self.hub)
        # verify() checks that it stays up, together with the nodes.
        self.wait("primary hub update", HUB_TIMEOUT, lambda: (self.hub_problem(), {}), steady=0)

    def switch_hubs_first(self, timer):
        """The nodes come back to the new primary on their old version, with
        every session they had, before any of them restarts."""
        sessions = self.sessions(self.nodes)
        if self.standby:
            timer.step("standby hub", self.switch_standby)
        timer.step("primary hub", self.switch_primary)
        timer.step("nodes back on the new primary", self.nodes_reconnected, sessions)

    def nodes_reconnected(self, sessions):
        self.wait("reconnection", SWITCH_TIMEOUT, lambda: self.node_states(self.nodes, any_version=True))
        self.wait_sessions(self.nodes, sessions)

    def hub_problem(self):
        if self.hub.version()["version"] != self.version:
            return "the primary hub is still on the old version"
        if self.hub.json("/api/state").get("ok") is not True:
            return "the hub cannot reach its terminals"
        _, router = self.router()
        if not router["alive"] or router.get("pane_id") != self.router_pane or router.get("machine", "") != self.router_machine:
            return "the Router is not back in its pane"
        return ""

    def state(self):
        """Which computers run the release now, for whoever goes on after a failure."""
        found = dict.fromkeys(self.names.values())  # None: no answer
        found.pop(self.local_name, None)  # the primary goes by its label, like in switch()
        for hub in filter(None, (self.hub, self.standby)):
            found[self.label(hub, "")] = None
            with contextlib.suppress(OSError, KeyError, ValueError):
                state = hub.version()
                found[self.label(hub, "")] = state["version"] == self.version
                if hub is self.hub:
                    found.update({row["name"]: row["version"] == self.version and row["online"] for row in state["machines"] if not row["local"]})
        on, asked, untouched, silent = f"on {self.version}", "told to switch, not back on it", "not touched", "no answer"
        groups = {on: [], asked: [], untouched: [], silent: []}
        for name, done in found.items():
            groups[on if done else asked if name in self.asked else silent if done is None else untouched].append(name)
        return "; ".join(f"{what}: {', '.join(names) or 'none'}" for what, names in groups.items())

    def verify(self, public_url):
        def check():
            rows = self.hub.version()["machines"]
            if {row["id"] for row in rows} != set(self.names):
                return "the list of computers changed", {}
            problem, since = self.node_states([row["id"] for row in rows if not row["local"]])
            return problem or self.hub_problem(), since
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(STATIC)) as executor:
            pages = [executor.submit(self.compare_page, public_url, name) for name in STATIC if public_url]
            # One window covers the primary hub and every node that reconnects to it.
            self.wait("fleet check", SWITCH_TIMEOUT, check)
            for page in pages:
                page.result()

    @staticmethod
    def public_page(url):
        deadline = time.monotonic() + PAGE_TIMEOUT
        while True:
            try:
                with urllib.request.urlopen(url, timeout=30) as response:
                    return response.read()
            except (OSError, http.client.HTTPException) as error:
                if time.monotonic() > deadline:
                    raise DeployError(20, f"{url}: {explain(error)}") from error
            time.sleep(POLL_SECONDS)

    def compare_page(self, public_url, name):
        public = hashlib.sha256(self.public_page(f"{public_url.rstrip('/')}/{name}")).digest()
        if public != hashlib.sha256(self.hub.call("/" + name, timeout=30)).digest():
            raise DeployError(30, f"the public address serves a different /{name}")

    def run(self, public_url, dry_run, timer):
        if dry_run:
            timer.step("preflight", self.preflight)
            return
        with self.claim:
            self.upgrade(public_url, timer)

    def upgrade(self, public_url, timer):
        timer.step("preflight", self.check_computers)
        timer.step("download, backup and checks", self.prepare)
        if self.checks:
            timer.step("checks", self.wait_checks)
        timer.step("work in progress and preflight again", self.wait_ready)
        with concurrent.futures.ThreadPoolExecutor(max_workers=1) as self.watcher:
            try:
                if self.hubs_first:
                    self.switch_hubs_first(timer)
                elif self.kb and self.kb["machine"] not in self.nodes and self.primary_outdated:
                    # A deployment that failed may have restarted it moments ago.
                    self.kb_node_back.set()
                    self.kb_watch = self.watcher.submit(self.kb_steady)
                for batch in self.batches():
                    timer.step("nodes " + ", ".join(self.names[node] for node in batch), self.switch_nodes, batch)
                if self.router_machine in self.nodes:
                    timer.step("Router node", self.switch_router_node)
                if self.standby and not self.hubs_first:
                    timer.step("standby hub", self.switch_standby)
                if self.kb_watch:
                    timer.step("knowledge base settling", self.kb_watch.result)
            finally:
                self.stopping.set()
        if not self.hubs_first:
            timer.step("primary hub", self.switch_primary)
        timer.step("verification", self.verify, public_url)


def read_token(path):
    return Path(path).expanduser().read_text(encoding="utf-8").strip()


def positive(text):
    value = int(text)
    if value < 1:
        raise argparse.ArgumentTypeError("expected at least 1")
    return value


def named_file(text):
    name, _, path = text.partition("=")
    if not (name and path):
        raise argparse.ArgumentTypeError("expected NAME=FILE")
    return name, path


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("version")
    parser.add_argument("--hub", default=os.getenv("DUOMU_DEPLOY_HUB"), help="primary hub URL ($DUOMU_DEPLOY_HUB)")
    parser.add_argument("--token-file", default=os.getenv("DUOMU_DEPLOY_TOKEN_FILE"),
                        help="file with the primary hub's token ($DUOMU_DEPLOY_TOKEN_FILE)")
    parser.add_argument("--standby", default=os.getenv("DUOMU_DEPLOY_STANDBY"),
                        help="standby hub URL, if there is one ($DUOMU_DEPLOY_STANDBY)")
    parser.add_argument("--standby-token-file", default=os.getenv("DUOMU_DEPLOY_STANDBY_TOKEN_FILE"),
                        help="file with the standby hub's token ($DUOMU_DEPLOY_STANDBY_TOKEN_FILE)")
    parser.add_argument("--public-url", default=os.getenv("DUOMU_DEPLOY_URL"),
                        help="public address to compare with the hub afterwards ($DUOMU_DEPLOY_URL)")
    parser.add_argument("--backup-done", action="store_true",
                        help="a verified backup (local, or built-in cold backup for database changes) already exists for this run")
    parser.add_argument("--cold-backup", action="store_true",
                        help="take the off-site cold backup instead of a local primary backup (required when the release changes the database)")
    parser.add_argument("--allow-direct", action="store_true",
                        help="let computers without /api/update/stage download while they switch, and go on "
                             "without a claim when the primary hub has no /api/update/run")
    parser.add_argument("--ignore-busy-router", action="store_true",
                        help="restart the Router's computer and the primary hub even while the Router works")
    parser.add_argument("--database", default="", metavar="FILE",
                        help="the primary hub's herd.db, read only: also wait until no approved /ai action runs "
                             "and no message is on its way out")
    parser.add_argument("--check", action="append", default=[], type=named_file, metavar="NAME=FILE",
                        help='wait for this result before the first restart, repeat for more. The file appears once the check ended: '
                             '{"version": "v2026.1212.1", "ok": true, "at": UNIX_SECONDS}')
    parser.add_argument("--batch-size", type=positive, default=BATCH_SIZE,
                        help="how many computers restart together (default %(default)s)")
    parser.add_argument("--leave", action="append", default=[], metavar="ID",
                        help="leave this node on its version, repeat for more. Run again without it to upgrade the node later")
    parser.add_argument("--hubs-first", action="store_true",
                        help="switch the standby and the primary before the nodes, for a release that changes how they sync")
    parser.add_argument("--dry-run", action="store_true", help="only check that the fleet is ready")
    args = parser.parse_args(argv)
    if not VERSION.fullmatch(args.version):
        parser.error("expected a version like v2026.1212.1")
    if not (args.hub and args.token_file):
        parser.error("set the hub URL and its token file")
    if bool(args.standby) != bool(args.standby_token_file):
        parser.error("--standby and --standby-token-file go together")

    timer = Timer()
    deployment = None
    try:
        hub = Hub(args.hub, read_token(args.token_file))
        standby = Hub(args.standby, read_token(args.standby_token_file)) if args.standby else None
        deployment = Deployment(args.version, hub, standby,
                                allow_direct=args.allow_direct, backup_done=args.backup_done,
                                cold_backup=args.cold_backup,
                                ignore_busy=args.ignore_busy_router, batch_size=args.batch_size, leave=args.leave,
                                hubs_first=args.hubs_first, database=args.database, checks=args.check)
        deployment.run(args.public_url, args.dry_run, timer)
    except (DeployError, OSError, KeyError, ValueError) as error:
        print(f"ERROR: {explain(error)}", file=sys.stderr)
        if deployment and not args.dry_run:
            print(f"STATE: {deployment.state()}", flush=True)
        return error.code if isinstance(error, DeployError) else 20
    finally:
        timer.report()
    done = "the fleet is ready" if args.dry_run else f"every computer runs {args.version}"
    if deployment.left:
        done += f", except those left as they are: {deployment.describe_left()}"
    print(done)
    return 0


if __name__ == "__main__":
    sys.exit(main())
