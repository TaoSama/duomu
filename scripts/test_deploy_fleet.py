import concurrent.futures
import contextlib
import io
import json
import sqlite3
import tempfile
import threading
import time
import unittest
import urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest import mock
from urllib.parse import parse_qs, urlsplit

import deploy_fleet

OLD, NEW = "v2026.1212.1", "v2026.1212.2"


class FakeFleet:
    """A primary hub with nodes, and a standby hub, that record every write."""

    def __init__(self):
        self.lock = threading.Lock()
        self.versions = {"local": OLD, "a": OLD, "b": OLD, "r": OLD, "standby": OLD}
        self.offline = set()
        self.agents = []  # (pane, name, machine)
        self.workers = []
        self.events = []
        self.stage_error = {}  # target -> HTTP status
        self.switch_error = {}  # target -> (HTTP status, body)
        self.on_switch = lambda target: None
        self.claim = None  # the run that holds the fleet
        self.claims = True  # False for a hub from before claims
        self.snapshot_errors = []  # one answer per request, then success
        self.router = {"alive": True, "status": "idle", "pane_id": "p1", "machine": "r"}
        self.queued = 0
        self.on_router_read = lambda: None
        self.router_error = False
        self.standby_claim = None  # the standby keeps its own
        self.standby_role = "standby"
        self.public_body = b"page"
        self.public_errors = 0  # requests the public proxy fails before it works
        self.kb = {"machine": "", "epoch": 2, "status": "on", "pending": 0, "failed": 1,
                   "generation": "ready", "generation_pending": 0, "generation_failed": 0}
        self.since = {}
        self.syncs = 0
        self.warm = [{"id": "s", "reachable": True, "synced": True}, {"id": "unused", "reachable": False, "synced": False}]
        self.active_warm = "s"
        self.kb_reads = 0
        self.on_kb_read = lambda count: None

    def get(self, side, path):
        if path == "/api/version":
            if side == "standby":
                return {"version": self.versions["standby"], "machines": []}
            return {"version": self.versions["local"], "machines": [
                {"id": name, "name": name, "local": name == "local", "online": name not in self.offline,
                 "version": self.versions[name]} for name in self.versions if name != "standby"]}
        if path == "/api/super/kb/settings" and self.versions["a"] == NEW:
            self.kb_reads += 1
            self.on_kb_read(self.kb_reads)
        if path == "/api/super":
            self.on_router_read()
            return {"queued_router": self.queued, "router": self.router, "workers": self.workers}
        return {"/api/ha/probe": {"role": self.standby_role}, 
                "/api/ha/status": {"cold": {"machine_id": "a"}, "active_warm_id": self.active_warm,
                                   "warm_standbys": [{**row, "last_sync_at": self.syncs if row["id"] == "s" else 0} for row in self.warm]},
                "/api/state": {"ok": True, "agents": [
                    {"pane_id": pane, "name": name, "machine": machine, "is_router": pane == self.router.get("pane_id")}
                    for pane, name, machine in self.agents], "machines": [
                    {"id": name, "online": name not in self.offline, "version": version, "since": self.since.get(name, "t0")}
                    for name, version in self.versions.items()]},
                "/api/super/kb/settings": {
                    "settings": {"enabled": bool(self.kb["machine"])}, "status": self.kb["status"],
                    "placement": {"machine": self.kb["machine"], "epoch": self.kb["epoch"]},
                    "ingestion": {"pending": self.kb["pending"], "failed": self.kb["failed"]},
                    "generation": {
                        "state": self.kb["generation"],
                        "pending": self.kb["generation_pending"],
                        "failed": self.kb.get("generation_failed", 0),
                        **(self.kb.get("generation_extra") or {}),
                    }}}.get(path)

    def post(self, side, path, query):
        target = query.get("machine", ["standby" if side == "standby" else "local"])[0]
        run = query.get("run", [None])[0]
        if path == "/api/update/run":
            if not self.claims:
                return 404, {}
            if self.claim not in (None, run):
                return 409, {"error": "正在升级", "code": "upgrade_running"}
            self.claim = run
            return 200, {}
        if path == "/api/ha/cold/snapshot":
            self.events.append(("snapshot", ""))
            return (400, {"error": self.snapshot_errors.pop(0)}) if self.snapshot_errors else (200, {})
        if side == "standby" and self.standby_claim not in (None, run):
            return 409, {"error": "正在升级", "code": "upgrade_running"}
        if side == "standby":
            self.standby_claim = run  # and it cannot be released
        action = {"/api/update/stage": "stage", "/api/update": "switch"}[path]
        self.events.append((action, target))
        if action == "stage" and target in self.stage_error:
            return self.stage_error[target], {"error": "no"}
        if action == "switch" and target in self.switch_error:
            return self.switch_error[target]
        if action == "switch":
            self.on_switch(target)
            self.versions[target] = query["tag"][0]
        return 200, {}

    def server(self, side):
        fleet = self

        class Handler(BaseHTTPRequestHandler):
            def answer(self, status, body):
                self.send_response(status)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def do_GET(self):
                path = urlsplit(self.path).path
                if path == "/api/super" and fleet.router_error:
                    self.answer(500, b"{}")
                elif path.startswith("/api/"):
                    with fleet.lock:
                        self.answer(200, json.dumps(fleet.get(side, path)).encode())
                elif side == "public" and fleet.public_errors > 0:
                    with fleet.lock:
                        fleet.public_errors -= 1
                    self.answer(502, b"")
                else:
                    self.answer(200, fleet.public_body if side == "public" else b"page")

            def do_POST(self):
                url = urlsplit(self.path)
                with fleet.lock:
                    status, body = fleet.post(side, url.path, parse_qs(url.query))
                self.answer(status, json.dumps(body).encode())

            def do_DELETE(self):
                with fleet.lock:
                    if fleet.claim == parse_qs(urlsplit(self.path).query)["run"][0]:
                        fleet.claim = None
                self.answer(200, b"{}")

            def log_message(self, *_):
                pass

        return ThreadingHTTPServer(("127.0.0.1", 0), Handler)


class DeployFleetTests(unittest.TestCase):
    def setUp(self):
        self.fleet = FakeFleet()
        self.urls = {}
        for side in ("primary", "standby", "public"):
            server = self.fleet.server(side)
            threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()
            self.addCleanup(server.server_close)
            self.addCleanup(server.shutdown)
            self.urls[side] = f"http://127.0.0.1:{server.server_port}"
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.token = Path(directory.name, "token")
        self.token.write_text("secret\n", encoding="utf-8")
        for name, value in (("POLL_SECONDS", 0.01), ("KB_POLL_SECONDS", 0.02), ("KB_STEADY_SECONDS", 0.3), ("KB_TIMEOUT", 1.5),
                            ("STEADY_SECONDS", 0.05), ("CLAIM_RENEW_SECONDS", 0.05), ("CLAIM_WAIT_SECONDS", 0.3), ("ROUTER_TIMEOUT", 2), ("WORK_TIMEOUT", 2), ("SESSION_TIMEOUT", 0.2), ("PAGE_TIMEOUT", 2), ("SWITCH_TIMEOUT", 2), ("HUB_TIMEOUT", 2)):
            patch = mock.patch.object(deploy_fleet, name, value)
            patch.start()
            self.addCleanup(patch.stop)

    def deploy(self, *extra):
        output = io.StringIO()
        with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            code = deploy_fleet.main([
                NEW, "--hub", self.urls["primary"], "--token-file", str(self.token),
                "--standby", self.urls["standby"], "--standby-token-file", str(self.token),
                "--public-url", self.urls["public"], *extra])
        return code, output.getvalue()

    def later(self, attribute, value):
        timer = threading.Timer(0.2, setattr, (self.fleet, attribute, value))
        timer.start()
        self.addCleanup(timer.cancel)

    def switched(self):
        return [target for action, target in self.fleet.events if action == "switch"]

    def test_everything_is_ready_before_the_first_restart_and_order_holds(self):
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        first = next(i for i, event in enumerate(self.fleet.events) if event[0] == "switch")
        self.assertEqual(sorted(self.fleet.events[:first]),
                         [("snapshot", "")] + [("stage", name) for name in ("a", "b", "local", "r", "standby")])
        self.assertEqual(sorted(self.switched()[:2]), ["a", "b"])
        self.assertEqual(self.switched()[2:], ["r", "standby", "local"])
        self.assertEqual(set(self.fleet.versions.values()), {NEW})

    def test_the_hubs_go_first_when_asked(self):
        self.fleet.kb["machine"] = "a"  # and the standby never syncs again
        code, output = self.deploy("--hubs-first")
        self.assertEqual(code, 0, output)
        first = next(i for i, event in enumerate(self.fleet.events) if event[0] == "switch")
        self.assertEqual(len([event for event in self.fleet.events[:first] if event[0] == "stage"]), 5)
        self.assertEqual(self.switched()[:2], ["standby", "local"])
        self.assertEqual(sorted(self.switched()[2:4]), ["a", "b"])
        self.assertEqual(self.switched()[4:], ["r"])
        self.assertIn("knowledge base settling", output)
        self.fleet.events.clear()
        self.assertEqual(self.deploy("--hubs-first", "--backup-done")[0], 0)
        self.assertEqual(self.switched(), [])

    def test_with_the_hubs_first_a_problem_stops_before_the_next_step(self):
        def fail(target):
            return lambda: self.fleet.switch_error.update({target: (500, {"error": "no"})})

        def after_primary(change):
            return lambda: setattr(self.fleet, "on_switch", lambda target: change() if target == "local" else None)
        for name, prepare, switched, expected in (
            ("standby", fail("standby"), ["standby"], "standby hub: HTTP 500"),
            ("primary", fail("local"), ["standby", "local"], "HTTP 500"),
            ("a node stays away", after_primary(lambda: self.fleet.offline.add("b")), ["standby", "local"], "not back online: b"),
            ("a session is gone", after_primary(lambda: self.fleet.agents.clear()), ["standby", "local"], "sessions are gone: task (p9@b)"),
        ):
            with self.subTest(name):
                self.fleet.__init__()
                self.fleet.agents = [("p9@b", "task", "b")]
                prepare()
                with mock.patch.object(deploy_fleet, "SWITCH_TIMEOUT", 0.3):
                    code, output = self.deploy("--hubs-first")
                self.assertEqual(code, 20, output)
                self.assertIn(expected, output)
                self.assertEqual(self.switched(), switched)
                self.assertIn(f"STATE: on {NEW}: " + {"standby": "none; told to switch, not back on it: standby hub; not touched: a, b, r, primary hub",
                                                      "primary": "standby hub; told to switch, not back on it: primary hub; not touched: a, b, r"}.get(
                                                          name, "primary hub, standby hub; told to switch, not back on it: none"), output)

    def test_with_the_hubs_first_a_knowledge_base_problem_does_not_name_the_primary(self):
        self.fleet.kb["machine"] = "a"
        self.fleet.on_kb_read = lambda count: self.fleet.kb.update(pending=1)
        with mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.6):
            code, output = self.deploy("--hubs-first")
        self.assertEqual(code, 20, output)
        self.assertIn("the knowledge base did not settle: ", output)

    def database(self, *statements):
        path = Path(self.token.parent, "a #1 herd.db")
        path.unlink(missing_ok=True)
        with contextlib.closing(sqlite3.connect(path)) as db:
            for statement in ("CREATE TABLE ext_convs (data)", "CREATE TABLE triggers (status)", "CREATE TABLE inbox_drafts (status)",
                              "CREATE TABLE ext_outbox (state)", "INSERT INTO triggers VALUES ('delivered')",
                              "INSERT INTO ext_outbox VALUES ('sent')", *statements):
                db.execute(statement)
            db.commit()
        return "--database", str(path)

    @staticmethod
    def change(option, statement):
        with contextlib.closing(sqlite3.connect(option[1])) as db:
            db.execute(statement)
            db.commit()

    def test_nothing_restarts_while_work_is_in_progress(self):
        def conv(data):
            return "INSERT INTO ext_convs VALUES ('" + json.dumps(data) + "')"
        done = {"confirm_states": [{"id": "1", "state": "succeeded"}], "confirms": []}
        for statement, worker, expected in (
            (conv(done), {"name": "x", "status": "working"}, ""),
            (conv({"confirms": [{"id": "1"}]}), {}, ""),  # nobody answered it, and it outlives the restart
            (conv({"confirms": [{"id": "1", "approved": True}]}), {}, "1 approved action(s) wait to run"),
            (conv({"topics": {"t": {"confirms": [{"id": "1", "approved": True}]}}}), {}, "1 approved action(s) wait to run"),
            (conv({"confirm_states": [{"id": "1", "state": "claimed"}]}), {}, "1 approved action(s) are running"),
            ("INSERT INTO triggers VALUES ('held')", {}, "1 request(s) are held"),
            ("INSERT INTO inbox_drafts VALUES ('pending')", {}, "1 draft(s) are being written"),
            ("INSERT INTO ext_outbox VALUES ('pending')", {}, "1 message(s) are being sent"),
            (conv(done), {"name": "x", "conv": "c", "status": "working"}, "1 /ai assistant(s) are busy (working)"),
            (conv(done), {"name": "x", "conv": "c", "status": "unknown"}, "1 /ai assistant(s) are busy (unknown)"),
            (conv(done), {"name": "x", "conv": "c", "status": "compacting"}, "1 /ai assistant(s) are busy (compacting)"),
            (conv(done), {"name": "x", "conv": "c"}, "1 /ai assistant(s) are busy (unknown)"),
            (conv(done), {"name": "x", "conv": "c", "status": "gone", "ended": "t"}, ""),
            (conv(done), {"name": "x", "conv": "c", "status": "done"}, ""),
        ):
            with self.subTest(statement=statement, worker=worker), mock.patch.object(deploy_fleet, "WORK_TIMEOUT", 0.05):
                self.fleet.__init__()
                self.fleet.workers = [worker] if worker else []
                code, output = self.deploy(*self.database(statement))
                self.assertEqual(code, 10 if expected else 0, output)
                self.assertIn(expected, output)
                self.assertEqual(len(self.switched()), 0 if expected else 5)

    def test_work_that_ends_or_starts_in_between_is_noticed(self):
        option = self.database("INSERT INTO ext_outbox VALUES ('pending')")
        timer = threading.Timer(0.3, self.change, (option, "UPDATE ext_outbox SET state = 'sent'"))
        timer.start()
        self.addCleanup(timer.join)
        self.fleet.on_switch = lambda target: self.change(option, "INSERT INTO triggers VALUES ('held')") if target == "standby" else None
        with mock.patch.object(deploy_fleet, "WORK_TIMEOUT", 1):
            code, output = self.deploy(*option)
        self.assertEqual(code, 10, output)
        self.assertIn("waiting for the work in progress before restarting any computer: 1 message(s) are being sent", output)
        self.assertIn("1 request(s) are held", output)
        self.assertEqual(self.switched()[-1], "standby")
        self.assertIn(f"STATE: on {NEW}: a, b, r, standby hub; told to switch, not back on it: none; not touched: primary hub; no answer: none", output)

    def test_a_primary_that_does_not_answer_still_leaves_a_full_state(self):
        deployment = deploy_fleet.Deployment(NEW, deploy_fleet.Hub("http://127.0.0.1:1", "x"), None, allow_direct=False, backup_done=True)
        deployment.names, deployment.local_name = {"local": "host", "a": "a", "b": "b"}, "host"
        deployment.asked = {"a", "primary hub"}
        self.assertEqual(deployment.state(), f"on {NEW}: none; told to switch, not back on it: a, primary hub; not touched: none; no answer: b")

    def test_a_computer_that_leaves_while_work_ends_stops_everything(self):
        for extra in ((), ("--hubs-first",)):
            with self.subTest(extra):
                self.fleet.__init__()
                option = self.database("INSERT INTO ext_outbox VALUES ('pending')")

                def leave():
                    self.fleet.offline.add("b")
                    self.change(option, "UPDATE ext_outbox SET state = 'sent'")
                timer = threading.Timer(0.5, leave)
                timer.start()
                code, output = self.deploy("--backup-done", *option, *extra)
                timer.join()
                self.assertEqual(code, 30, output)
                self.assertIn("waiting for the work in progress", output)
                self.assertIn("ERROR: offline: b", output)
                self.assertIn(f"STATE: on {NEW}: none; told to switch, not back on it: none; not touched: ", output)
                self.assertEqual(self.switched(), [])

    def test_work_that_begins_during_the_last_preflight_is_waited_for(self):
        option = self.database()
        preflight = deploy_fleet.Deployment.preflight_again

        def begins(deployment):
            preflight(deployment)
            self.change(option, "INSERT INTO triggers VALUES ('held')")
        with mock.patch.object(deploy_fleet.Deployment, "preflight_again", begins), mock.patch.object(deploy_fleet, "WORK_TIMEOUT", 0.1):
            code, output = self.deploy("--backup-done", *option)
        self.assertEqual(code, 10, output)
        self.assertEqual(self.switched(), [])

    def check(self, name, **result):
        """Writes a result like a check does, at once, and returns its option."""
        path = Path(self.token.parent, name)
        if result:
            part = path.with_suffix(".part")
            part.write_text(json.dumps({"version": NEW, "ok": True, "at": time.time(), **result}), encoding="utf-8")
            part.replace(path)
        return "--check", f"{name}={path}"

    def test_downloads_do_not_wait_for_the_checks_and_restarts_do(self):
        options = [*self.check("backup"), *self.check("drill")]
        seen = []

        def results():
            deadline = time.monotonic() + 5
            while len(self.fleet.events) < 5 and time.monotonic() < deadline:
                time.sleep(0.01)
            seen.append(sorted(self.fleet.events))
            self.check("backup", ok=True)
            time.sleep(0.1)
            seen.append(self.switched())
            self.fleet.offline.add("b")  # and comes back a moment later
            self.check("drill", ok=True)
            time.sleep(0.05)
            self.fleet.offline.clear()
        thread = threading.Thread(target=results)
        thread.start()
        with mock.patch.object(deploy_fleet, "SESSION_TIMEOUT", 2):
            code, output = self.deploy("--backup-done", *options)
        thread.join()
        self.assertEqual(code, 0, output)
        self.assertEqual(seen, [[("stage", name) for name in ("a", "b", "local", "r", "standby")], []])
        self.assertEqual(len(self.switched()), 5)

    def test_any_check_that_does_not_pass_restarts_nothing(self):
        for name, result, expected in (
            ("failed", {"ok": False, "detail": "no"}, "drill did not pass"), ("not a yes", {"ok": "true"}, "drill did not pass"),
            ("another version", {"version": OLD}, "drill did not pass"), ("old", {"at": time.time() - 7200}, "drill did not pass"),
            ("from the future", {"at": time.time() + 7200}, "drill did not pass"), ("no time", {"at": None}, "cannot be read"),
            ("missing", {}, "no result within 0.2s, nothing was restarted: drill"),
        ):
            with self.subTest(name), mock.patch.object(deploy_fleet, "CHECK_TIMEOUT", 0.2):
                self.fleet.__init__()
                Path(self.token.parent, "drill").unlink(missing_ok=True)
                code, output = self.deploy("--backup-done", *self.check("backup", ok=True), *self.check("drill", **result))
                self.assertEqual(code, 30, output)
                self.assertIn(expected, output)
                self.assertEqual(self.switched(), [])

    def test_a_computer_that_left_during_the_checks_stops_everything(self):
        option = self.check("drill")
        timer = threading.Timer(0.3, lambda: (self.fleet.offline.add("b"), self.check("drill", ok=True)))
        timer.start()
        self.addCleanup(timer.join)
        code, output = self.deploy("--backup-done", *option)
        self.assertEqual(code, 30, output)
        self.assertIn("offline: b", output)
        self.assertEqual(self.switched(), [])

    def test_an_unreadable_database_stops_before_anything_changes(self):
        code, output = self.deploy("--dry-run", "--database", str(self.token.parent / "missing.db"))
        self.assertEqual(code, 30, output)
        self.assertIn("missing.db", output)
        self.assertEqual(self.fleet.events, [])

    def add_nodes(self, *names):
        self.fleet.versions.update(dict.fromkeys(names, OLD))

    def test_nodes_restart_in_batches(self):
        for count, extra, sizes in ((6, (), [3, 3]), (4, (), [3, 1]), (2, (), [2]), (5, ("--batch-size", "2"), [2, 2, 1])):
            with self.subTest(count=count, extra=extra):
                self.fleet.__init__()
                names = list("abcdef")[:count]
                self.add_nodes(*names)
                # Whatever restarts at once sees the same computers done before it.
                batches, post = [], self.fleet.post

                def record(side, path, query):
                    if path == "/api/update" and query.get("machine", ["r"])[0] != "r":
                        done = frozenset(name for name in names if self.fleet.since.get(name) == "back")
                        batches.append((done, query["machine"][0]))
                    return post(side, path, query)
                self.fleet.post = record
                states = deploy_fleet.Deployment.lost_sessions

                def settled(deployment, nodes, before):
                    self.fleet.since.update(dict.fromkeys(nodes, "back"))
                    return states(deployment, nodes, before)
                with mock.patch.object(deploy_fleet.Deployment, "lost_sessions", settled):
                    code, output = self.deploy(*extra)
                self.fleet.post = post
                self.assertEqual(code, 0, output)
                groups = {}
                for done, name in batches:
                    groups.setdefault(done, []).append(name)
                self.assertEqual([len(group) for group in groups.values()], sizes)
                self.assertEqual(self.switched()[-3:], ["r", "standby", "local"])
                self.assertEqual(set(self.fleet.versions.values()), {NEW})

        with self.assertRaises(SystemExit):
            self.deploy("--batch-size", "0")

    def test_a_failure_in_a_batch_stops_everything_after_it(self):
        for broken, restarted in (("b", 3), ("e", 6)):
            with self.subTest(broken):
                self.fleet.__init__()
                self.add_nodes(*"cdef")
                self.fleet.switch_error[broken] = (500, {"error": "no"})
                code, output = self.deploy()
                self.assertEqual(code, 20, output)
                self.assertIn(f"{broken}: HTTP 500", output)
                self.assertEqual(sorted(self.switched()), list("abcdef")[:restarted])

                # The same command, at once: the standby still holds the first run.
                self.fleet.switch_error.clear()
                self.fleet.events.clear()
                started = time.monotonic()
                with mock.patch.object(deploy_fleet, "CLAIM_WAIT_SECONDS", 0):
                    code, output = self.deploy()
                self.assertEqual(code, 0, output)
                self.assertEqual(sorted(self.switched()[:-3]), sorted({*"abcdef"} - ({*"abcdef"[:restarted]} - {broken})))
                self.assertLess(time.monotonic() - started, 5)

    def test_the_plan_and_last_node_follow_the_current_router_host(self):
        self.fleet.router["machine"] = "b"
        code, output = self.deploy("--dry-run")
        self.assertEqual(code, 0, output)
        self.assertIn("Router idle on b (last node to update)", output)
        self.assertEqual(self.fleet.events, [])
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertEqual(self.switched()[-3:], ["b", "standby", "local"])

    def test_a_router_move_between_batches_stops_the_next_batch(self):
        self.add_nodes("c")

        def move(target):
            if target == "a":
                self.fleet.router["machine"] = "b"

        self.fleet.on_switch = move
        code, output = self.deploy("--batch-size", "1")
        self.assertEqual(code, 10, output)
        self.assertIn("the Router moved after preflight", output)
        self.assertEqual(self.switched(), ["a"])

    def test_a_router_move_after_the_batch_check_stops_the_update_request(self):
        switch = deploy_fleet.Deployment.switch

        def move_before_request(deployment, hub, machine):
            if machine == "b":
                self.fleet.router["machine"] = "b"
            return switch(deployment, hub, machine)

        with mock.patch.object(deploy_fleet.Deployment, "switch", move_before_request):
            code, output = self.deploy("--batch-size", "1")
        self.assertEqual(code, 10, output)
        self.assertIn("the Router moved after preflight", output)
        self.assertEqual(self.switched(), ["a"])

    def test_a_router_move_during_the_last_node_update_blocks_the_standby(self):
        def move(target):
            if target == "r":
                self.fleet.router["machine"] = "a"

        self.fleet.on_switch = move
        code, output = self.deploy()
        self.assertEqual(code, 10, output)
        self.assertIn("the Router moved after preflight", output)
        self.assertEqual(set(self.switched()[:-1]), {"a", "b"})
        self.assertEqual(self.switched()[-1], "r")

    def test_a_batch_that_loses_a_session_stops_the_deployment(self):
        gone = {"name": "task", "pane_id": "p9@b", "ended": True, "status": "gone"}
        for name, worker, expected in (
            ("a person's session", [], 20), ("a worker that disappeared", [gone], 20),
            ("stopped", [{**gone, "stopped": True}], 0), ("asleep", [{**gone, "pane_id": "", "hibernated": True}], 0),
            ("a worker whose agent died", [{**gone, "pane_id": "", "status": "failed"}], 20),
            ("the same without the field", [{"name": "task", "ended": True, "status": "failed"}], 20),
            ("resumed elsewhere", [{**gone, "pane_id": "p10@b"}], 0),
        ):
            with self.subTest(name):
                self.fleet.__init__()
                self.add_nodes(*"cd")
                self.fleet.agents = [("p8@a", "other", "a"), ("p9@b", "task", "b"), ("p1", "duomu", "r")]
                self.fleet.workers = worker

                def lose(target):
                    if target == "b":
                        self.fleet.agents.pop(1)
                self.fleet.on_switch = lose
                code, output = self.deploy()
                self.assertEqual(code, expected, output)
                if expected:
                    self.assertIn("sessions are gone: task (p9@b)", output)
                    self.assertEqual(sorted(self.switched()), list("abc"))

    def test_a_session_listed_late_is_not_lost(self):
        self.fleet.agents = [("p9@b", "task", "b")]

        def hide(target):
            if target == "b":
                agents, self.fleet.agents = self.fleet.agents, []
                self.later("agents", agents)
        self.fleet.on_switch = hide
        with mock.patch.object(deploy_fleet, "SESSION_TIMEOUT", 2):
            code, output = self.deploy()
        self.assertEqual(code, 0, output)

    def test_the_knowledge_base_settles_while_later_batches_restart(self):
        self.add_nodes(*"cdefg")
        self.fleet.kb["machine"] = "g"

        def read(count):
            self.fleet.syncs = count
        self.fleet.on_kb_read = read
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertIn("g", self.switched()[:3])
        times = json.loads(output.split('{"seconds": ')[1].split("}")[0] + "}")
        self.assertLess(times["knowledge base settling"], 0.25)  # the window is 0.3 s

    def test_a_rerun_still_waits_for_the_knowledge_base(self):
        def broken(count):
            self.fleet.syncs = count
            self.fleet.kb["pending"] = 1
        self.fleet.versions["a"] = NEW  # by the run that failed
        self.fleet.kb["machine"] = "a"
        self.fleet.on_kb_read = broken
        with mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.6):
            code, output = self.deploy("--backup-done")
        self.assertEqual(code, 20, output)
        self.assertIn("the knowledge base did not settle", output)
        self.assertEqual(self.switched(), ["b", "r", "standby"])

        self.fleet.kb["pending"] = 0
        self.fleet.on_kb_read = lambda count: setattr(self.fleet, "syncs", count)
        started = time.monotonic()
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertGreaterEqual(time.monotonic() - started, 0.3)
        self.assertEqual(self.switched()[-1], "local")

    def test_a_failed_download_or_backup_restarts_nothing(self):
        for name, prepare in (
            ("download", lambda fleet: fleet.stage_error.update(b=502)),
            ("no staging", lambda fleet: fleet.stage_error.update(b=404)),
            ("backup", lambda fleet: fleet.snapshot_errors.append("disk full")),
        ):
            with self.subTest(name):
                self.fleet.events.clear()
                self.fleet.stage_error.clear()
                self.fleet.snapshot_errors.clear()
                prepare(self.fleet)
                code, output = self.deploy()
                self.assertEqual(code, 20, output)
                self.assertIn("nothing was restarted", output)
                self.assertEqual(self.switched(), [])

    def test_a_backup_already_running_is_followed_by_a_new_one(self):
        self.fleet.snapshot_errors = [deploy_fleet.BACKUP_RUNNING] * 2
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertEqual(self.fleet.events.count(("snapshot", "")), 3)

    def test_local_backup_default_and_cold_backup_opt_in_with_database(self):
        option = self.database()
        db_path = Path(option[1])
        backup_path = db_path.with_name(f"{db_path.name}.pre-upgrade")
        part_path = db_path.with_name(f"{db_path.name}.pre-upgrade.part")

        code, output = self.deploy(*option)
        self.assertEqual(code, 0, output)
        self.assertNotIn(("snapshot", ""), self.fleet.events)
        self.assertTrue(backup_path.is_file())
        self.assertFalse(part_path.exists())
        self.assertEqual(backup_path.stat().st_mode & 0o777, 0o600)
        self.assertIn("local backup verified:", output)
        with contextlib.closing(sqlite3.connect(backup_path)) as db:
            self.assertEqual(db.execute("PRAGMA integrity_check").fetchall(), [("ok",)])
            self.assertEqual(db.execute("SELECT status FROM triggers").fetchall(), [("delivered",)])

        backup_path.unlink()
        self.fleet.__init__()
        code, output = self.deploy(*option, "--cold-backup")
        self.assertEqual(code, 0, output)
        self.assertIn(("snapshot", ""), self.fleet.events)
        self.assertFalse(backup_path.exists())

    def test_failed_local_backup_restarts_nothing_and_cleans_part(self):
        option = self.database()
        db_path = Path(option[1])
        part_path = db_path.with_name(f"{db_path.name}.pre-upgrade.part")
        orig_connect = deploy_fleet.sqlite3.connect

        class BadCheck:
            def execute(self, sql):
                return self
            def fetchall(self):
                return [("corrupt",)]
            def close(self):
                pass

        def fail_check(target, *args, **kwargs):
            if ".pre-upgrade.part" in str(target) and kwargs.get("uri"):
                return BadCheck()
            return orig_connect(target, *args, **kwargs)

        with mock.patch.object(deploy_fleet.sqlite3, "connect", side_effect=fail_check):
            code, output = self.deploy(*option)
        self.assertEqual(code, 20, output)
        self.assertIn("local backup: integrity_check failed", output)
        self.assertFalse(part_path.exists())
        self.assertEqual(self.switched(), [])

    def test_cold_backup_waits_for_knowledge_base_writes(self):
        self.fleet.kb.update(machine="b", pending=1, generation="running")
        self.fleet.active_warm = ""
        get, post = self.fleet.get, self.fleet.post
        states = iter(((1, "running"), (1, "running"), (0, "running"), (0, "ready")))
        snapshot_state = []

        def settings(side, path):
            if path == "/api/super/kb/settings" and not snapshot_state:
                self.fleet.kb["pending"], self.fleet.kb["generation"] = next(states, (0, "ready"))
            return get(side, path)

        def snapshot(side, path, query):
            if path == "/api/ha/cold/snapshot":
                snapshot_state.append((self.fleet.kb["pending"], self.fleet.kb["generation"]))
            return post(side, path, query)

        self.fleet.get, self.fleet.post = settings, snapshot
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertEqual(snapshot_state, [(0, "ready")])
        self.assertIn("waiting for the knowledge base before taking a backup", output)

    def test_knowledge_base_timeout_prevents_backup_and_upgrade(self):
        self.fleet.kb.update(machine="b", pending=1)
        with mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.05):
            code, output = self.deploy()
        self.assertEqual(code, 20, output)
        self.assertIn("the knowledge base did not settle before backup", output)
        self.assertNotIn(("snapshot", ""), self.fleet.events)
        self.assertEqual(self.switched(), [])

    def test_knowledge_base_ready_response_after_deadline_blocks_backup(self):
        self.fleet.kb["machine"] = "b"
        request = deploy_fleet.Hub.json

        def late_response(hub, path, **options):
            result = request(hub, path, **options)
            if path == "/api/super/kb/settings" and "timeout" in options:
                time.sleep(0.08)  # The response is already in, but handling it misses the deadline.
            return result

        with mock.patch.object(deploy_fleet.Hub, "json", late_response), mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.05):
            code, output = self.deploy()
        self.assertEqual(code, 20, output)
        self.assertIn("the knowledge base did not settle before backup", output)
        self.assertNotIn(("snapshot", ""), self.fleet.events)
        self.assertEqual(self.switched(), [])

    def test_generation_error_or_pending_work_blocks_backup(self):
        for state, pending in (("error", 1), ("error", 0), ("ready", 1)):
            with self.subTest(state=state, pending=pending):
                self.fleet.__init__()
                self.fleet.kb.update(machine="b", generation=state, generation_pending=pending)
                self.fleet.active_warm = ""
                with mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.05):
                    code, output = self.deploy()
                self.assertEqual(code, 20, output)
                self.assertIn("the knowledge base did not settle before backup", output)
                self.assertNotIn(("snapshot", ""), self.fleet.events)
                self.assertEqual(self.switched(), [])

    def test_terminal_failed_kb_jobs_fail_backup_immediately_without_waiting(self):
        self.fleet.kb.update(
            machine="b",
            status="on",
            pending=0,
            generation="error",
            generation_pending=0,
            generation_failed=2,
            generation_extra={"last_error_code": "generation_failed", "last_error_reason": "upstream 503"},
        )
        self.fleet.active_warm = ""
        backup_kb_calls = 0
        request = deploy_fleet.Hub.json

        def count_backup_kb(hub, path, **options):
            nonlocal backup_kb_calls
            if path == "/api/super/kb/settings" and "timeout" in options:
                backup_kb_calls += 1
            return request(hub, path, **options)

        with mock.patch.object(deploy_fleet.Hub, "json", count_backup_kb), \
                mock.patch.object(deploy_fleet, "KB_POLL_SECONDS", 0.01), \
                mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.2):
            code, output = self.deploy()
        self.assertEqual(code, 20, output)
        self.assertEqual(backup_kb_calls, 1, f"expected immediate failure on first check, got {backup_kb_calls} polls:\n{output}")
        self.assertIn("the knowledge base did not settle before backup", output)
        self.assertIn("2 failed generation jobs", output)
        self.assertIn("generation_failed", output)
        self.assertIn("upstream 503", output)
        self.assertNotIn("waiting for the knowledge base before taking a backup", output)
        self.assertNotIn(("snapshot", ""), self.fleet.events)
        self.assertEqual(self.switched(), [])

    def test_pending_or_running_kb_jobs_keep_waiting_even_with_failed_jobs(self):
        for name, state, pending, failed, extra in (
            ("running with old failed", "running", 0, 2, {}),
            ("retrying pending with old failed", "error", 1, 2, {}),
            ("warning_since active", "error", 0, 2, {"warning_since": 1700000000}),
        ):
            with self.subTest(name):
                self.fleet.__init__()
                self.fleet.kb.update(
                    machine="b",
                    status="on",
                    pending=0,
                    generation=state,
                    generation_pending=pending,
                    generation_failed=failed,
                    generation_extra=extra,
                )
                self.fleet.active_warm = ""
                backup_kb_calls = 0
                request = deploy_fleet.Hub.json

                def count_backup_kb(hub, path, **options):
                    nonlocal backup_kb_calls
                    if path == "/api/super/kb/settings" and "timeout" in options:
                        backup_kb_calls += 1
                    return request(hub, path, **options)

                with mock.patch.object(deploy_fleet.Hub, "json", count_backup_kb), \
                        mock.patch.object(deploy_fleet, "KB_POLL_SECONDS", 0.01), \
                        mock.patch.object(deploy_fleet, "KB_TIMEOUT", 0.05):
                    code, output = self.deploy()
                self.assertEqual(code, 20, output)
                self.assertGreater(backup_kb_calls, 1, f"{name} should keep waiting, got {backup_kb_calls} polls:\n{output}")
                self.assertIn("waiting for the knowledge base before taking a backup", output)
                self.assertNotIn(("snapshot", ""), self.fleet.events)
                self.assertEqual(self.switched(), [])

        # Genuinely pending work that finishes within the wait window still succeeds.
        self.fleet.__init__()
        self.fleet.kb.update(machine="b", status="on", pending=0, generation="pending", generation_pending=1, generation_failed=0)
        self.fleet.active_warm = ""
        backup_kb_calls = 0
        request = deploy_fleet.Hub.json

        def settle_on_second_poll(hub, path, **options):
            nonlocal backup_kb_calls
            if path == "/api/super/kb/settings" and "timeout" in options:
                backup_kb_calls += 1
                if backup_kb_calls >= 2:
                    self.fleet.kb.update(generation="ready", generation_pending=0)
            return request(hub, path, **options)

        with mock.patch.object(deploy_fleet.Hub, "json", settle_on_second_poll), \
                mock.patch.object(deploy_fleet, "KB_POLL_SECONDS", 0.01), \
                mock.patch.object(deploy_fleet, "KB_TIMEOUT", 1.0):
            code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertEqual(backup_kb_calls, 2)
        self.assertIn(("snapshot", ""), self.fleet.events)

    def test_computers_without_staging_need_an_explicit_choice(self):
        self.fleet.stage_error = {"b": 404}
        code, output = self.deploy("--allow-direct")
        self.assertEqual(code, 0, output)
        self.assertEqual(self.fleet.versions["b"], NEW)

    def test_the_primary_does_not_pass_a_standby_nobody_named(self):
        def deploy():
            output = io.StringIO()
            with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
                return deploy_fleet.main([NEW, "--hub", self.urls["primary"], "--token-file", str(self.token),
                                          "--public-url", self.urls["public"]]), output.getvalue()
        self.fleet.warm[0].update(name="s1", version=OLD)
        code, output = deploy()
        self.assertEqual(code, 30, output)
        self.assertIn("the standby s1 runs " + OLD, output)
        self.assertEqual(self.fleet.events, [])

        self.fleet.warm[0].update(version=NEW)
        self.assertEqual(deploy()[0], 0)
        self.fleet.__init__()
        self.fleet.active_warm = ""  # none in use
        self.assertEqual(deploy()[0], 0)

    def test_preflight_refuses_an_unfit_fleet(self):
        for name, prepare in (
            ("offline", lambda fleet: fleet.offline.add("b")),
            ("newer", lambda fleet: fleet.versions.update(b="v2026.1213.1")),
            ("development build", lambda fleet: fleet.versions.update(b="dev")),
            ("standby took over", lambda fleet: setattr(fleet, "standby_role", "primary")),
        ):
            with self.subTest(name):
                self.fleet.__init__()
                prepare(self.fleet)
                code, output = self.deploy()
                self.assertEqual(code, 30, output)
                self.assertEqual(self.fleet.events, [])

    def test_a_busy_router_blocks_its_node_and_the_primary(self):
        for busy in ({"handover": True}, {"dreaming": True}, {"alive": False}, {"status": "working"}, {"status": None}):
            with self.subTest(busy):
                self.fleet.__init__()
                self.fleet.router.update(busy)
                with mock.patch.object(deploy_fleet, "ROUTER_TIMEOUT", 0.05):
                    code, output = self.deploy()
                self.assertEqual(code, 10, output)
                self.assertIn("did not become idle within 0.05s, its computer was not restarted", output)
                self.assertEqual(sorted(self.switched()), ["a", "b"])

    def test_the_primary_waits_until_the_router_is_idle(self):
        for idle in deploy_fleet.IDLE:
            with self.subTest(idle):
                self.fleet.__init__()
                reads = []

                def read():
                    if self.fleet.router["status"] == "working":
                        reads.append("local" in self.switched())
                        if len(reads) == 5:
                            self.fleet.router["status"] = idle

                def work(target):
                    if target == "standby":
                        self.fleet.router["status"] = "working"
                self.fleet.on_router_read, self.fleet.on_switch = read, work
                code, output = self.deploy()
                self.assertEqual(code, 0, output)
                self.assertEqual(reads, [False] * 5)
                self.assertIn("waiting for the Router before restarting the primary hub: it is working", output)

    def test_a_router_that_never_rests_keeps_the_primary_running(self):
        def work(target):
            if target == "standby":
                self.fleet.router["status"] = "working"
        self.fleet.on_switch = work
        with mock.patch.object(deploy_fleet, "ROUTER_TIMEOUT", 0.1):
            code, output = self.deploy()
        self.assertEqual(code, 10, output)
        self.assertIn("the primary hub was not restarted: it is working", output)
        self.assertNotIn("local", self.switched())

        # Ignoring its work still protects its queue.
        self.fleet.queued = 1
        with mock.patch.object(deploy_fleet, "ROUTER_TIMEOUT", 0.1):
            code, output = self.deploy("--ignore-busy-router")
        self.assertEqual(code, 10, output)
        self.fleet.queued = 0
        code, output = self.deploy("--ignore-busy-router")
        self.assertEqual(code, 0, output)
        self.assertEqual(self.switched()[-1], "local")

    def test_an_unreadable_router_is_retried_and_never_taken_as_idle(self):
        for recovers in (True, False):
            with self.subTest(recovers=recovers):
                self.fleet.__init__()

                def fail(target):
                    if target == "standby":
                        self.fleet.router_error = True
                        if recovers:
                            self.later("router_error", False)
                self.fleet.on_switch = fail
                with mock.patch.object(deploy_fleet, "ROUTER_TIMEOUT", 2 if recovers else 0.1):
                    code, output = self.deploy()
                self.assertIn("its state is unknown: HTTP 500", output)
                self.assertEqual((code, "local" in self.switched()), (0, True) if recovers else (20, False), output)

    def kb_window(self, on_read, timeout=1.5):
        """Deploys with the knowledge base on node a, and returns the exit code
        and how long the primary waited after a switched."""
        self.fleet.__init__()
        self.fleet.kb["machine"] = "a"
        self.fleet.on_kb_read = on_read
        times = {}
        post = self.fleet.post

        def timed(side, path, query):
            if path == "/api/update":
                times[query.get("machine", [side])[0]] = time.monotonic()
            return post(side, path, query)
        self.fleet.post = timed
        with mock.patch.object(deploy_fleet, "KB_TIMEOUT", timeout):
            code, output = self.deploy()
        return code, times.get("primary", 0) - times["a"], output

    def test_the_primary_waits_for_a_steady_knowledge_base(self):
        def healthy(count):
            self.fleet.syncs = count
        code, waited, output = self.kb_window(healthy)
        self.assertEqual(code, 0, output)
        self.assertGreaterEqual(waited, 0.3)
        self.assertEqual(self.switched()[-3:], ["r", "standby", "local"])

        def reconnects(count):
            self.fleet.syncs = count
            if count == 8:
                self.fleet.since["a"] = "t1"
        code, waited_again, output = self.kb_window(reconnects)
        self.assertEqual(code, 0, output)
        self.assertGreaterEqual(waited_again, 0.3 + 7 * 0.02)

    def test_an_unsteady_knowledge_base_keeps_the_primary_running(self):
        for name, change in (
            ("no standby sync", {}), ("moved", {"epoch": 3}), ("offline", {"status": "offline"}),
            ("backlog", {"pending": 1}), ("new failures", {"failed": 2}), ("unknown queue", {"failed": None}),
        ):
            with self.subTest(name):
                def read(count):
                    self.fleet.syncs = count if change else 0
                    self.fleet.kb.update(change)
                code, _, output = self.kb_window(read, timeout=0.6)
                self.assertEqual(code, 20, output)
                self.assertIn("the primary hub was not restarted", output)
                self.assertNotIn("local", self.switched())

    def test_an_unknown_knowledge_base_stops_before_anything_changes(self):
        get = self.fleet.get

        def without(path, part, key):
            def answer(side, asked):
                state = get(side, asked)
                if asked == path:
                    target = state if part is None else part(state)
                    del target[key]
                return state
            return answer

        def row(state):
            return next(row for row in state["machines"] if row["id"] == "a")
        settings = "/api/super/kb/settings"
        self.fleet.kb["machine"] = "a"
        for name, answer, expected in (
            ("no placement", without(settings, None, "placement"), "which computer holds"),
            ("no machine", without(settings, lambda state: state["placement"], "machine"), "which computer holds"),
            ("no version", without("/api/state", row, "version"), "does not report its version"),
            ("no connection time", without("/api/state", row, "since"), "does not report its since"),
        ):
            with self.subTest(name):
                self.fleet.get = answer
                code, output = self.deploy()
                self.assertEqual(code, 30, output)
                self.assertIn(expected, output)
                self.assertEqual(self.switched(), [])

    def test_only_the_standby_in_use_has_to_sync(self):
        def syncs(count):
            self.fleet.syncs = count
        code, _, output = self.kb_window(syncs)  # "unused" never syncs
        self.assertEqual(code, 0, output)
        for name, broken in (("unreachable", {"reachable": False}), ("out of sync", {"synced": False})):
            with self.subTest(name):
                def read(count):
                    self.fleet.syncs = count
                    self.fleet.warm[0].update(broken)
                code, _, output = self.kb_window(read, timeout=0.6)
                self.assertEqual(code, 20, output)
                self.assertNotIn("local", self.switched())

    def test_a_failed_standby_does_not_wait_for_the_knowledge_base(self):
        self.fleet.kb["machine"] = "a"
        self.fleet.switch_error["standby"] = (500, {"error": "no"})
        with mock.patch.multiple(deploy_fleet, KB_STEADY_SECONDS=8, KB_TIMEOUT=10):
            started = time.monotonic()
            code, output = self.deploy()
        self.assertEqual(code, 20, output)
        self.assertLess(time.monotonic() - started, 5)
        self.assertIn("standby hub: HTTP 500", output)
        self.assertNotIn("local", self.switched())

    def test_a_second_deployment_is_refused_and_changes_nothing(self):
        self.fleet.claim = "someone else"
        code, output = self.deploy()
        self.assertEqual(code, 10, output)
        self.assertIn("another upgrade is running", output)
        self.assertEqual((self.fleet.events, self.fleet.claim), ([], "someone else"))

        self.fleet.claim = None
        self.assertEqual(self.deploy()[0], 0)
        self.assertIsNone(self.fleet.claim)

    def test_a_claim_left_behind_is_waited_for(self):
        for name, attribute in (("primary", "claim"), ("standby", "standby_claim")):
            with self.subTest(name):
                self.fleet.__init__()
                setattr(self.fleet, attribute, "an ended run")
                with mock.patch.object(deploy_fleet, "CLAIM_WAIT_SECONDS", 2):
                    self.later(attribute, None)
                    code, output = self.deploy()
                self.assertEqual(code, 0, output)

        self.fleet.__init__()
        self.fleet.standby_claim = "someone else"
        code, output = self.deploy()
        self.assertEqual((code, self.switched()), (20, []), output)

    def test_a_lost_claim_stops_before_the_next_group(self):
        def lose(target):
            if target == "r":
                self.fleet.claim = "someone else"
        self.fleet.on_switch = lose
        code, output = self.deploy()
        self.assertEqual(code, 10, output)
        self.assertEqual(self.switched()[-1], "r")

    def test_a_hub_without_claims_needs_an_explicit_choice(self):
        self.fleet.claims = False
        self.assertEqual(self.deploy()[0], 20)
        self.assertEqual(self.fleet.events, [])
        code, output = self.deploy("--allow-direct")
        self.assertEqual(code, 0, output)

    def test_a_first_group_that_fails_stops_the_deployment(self):
        def crash_loop(target):
            if target != "b":
                return
            def loop():
                for count in range(100):
                    with self.fleet.lock:
                        self.fleet.since["b"] = f"t{count}"
                    time.sleep(0.03)
            threading.Thread(target=loop, daemon=True).start()

        def stays_down(target):
            if target == "b":
                self.fleet.offline.add("b")

        def refuse(status, body):
            return lambda fleet: fleet.switch_error.update(b=(status, body))
        for name, prepare, expected in (
            ("bad request", refuse(400, {"error": "no"}), "HTTP 400"),
            ("server error", refuse(500, {"error": "no"}), "HTTP 500"),
            ("download failed", refuse(502, {"code": "update_failed", "error": "no"}), "HTTP 502"),
            ("old version", refuse(502, {"error": "answer lost"}), "not back on the expected version: b"),
            ("down", lambda fleet: setattr(fleet, "on_switch", stays_down), "not back on the expected version: b"),
            ("crash loop", lambda fleet: setattr(fleet, "on_switch", crash_loop), "b keeps restarting"),
        ):
            with self.subTest(name):
                self.fleet.__init__()
                prepare(self.fleet)
                code, output = self.deploy()
                self.assertEqual(code, 20, output)
                self.assertIn(expected, output)
                self.assertEqual(sorted(self.switched()), ["a", "b"])

    def test_one_reconnection_per_computer_is_not_a_crash_loop(self):
        deployment = deploy_fleet.Deployment(NEW, None, None, allow_direct=False, backup_done=True)
        deployment.names = {name: name for name in "abc"}
        states = [{"a": 0, "b": 0, "c": 0}, {"a": 1, "b": 0, "c": 0}, {"a": 1, "b": 1, "c": 0}, {"a": 1, "b": 1, "c": 1}]
        deployment.wait("node update", 2, lambda: ("", states.pop(0) if len(states) > 1 else states[0]))

    def test_a_lost_answer_is_settled_by_the_version(self):
        post = self.fleet.post

        def lose_answer(side, path, query):
            status, body = post(side, path, query)
            return (502, {"error": "EOF"}) if path == "/api/update" else (status, body)
        self.fleet.post = lose_answer
        code, output = self.deploy()
        self.assertEqual(code, 0, output)

    def test_a_router_without_a_pane_is_reported(self):
        del self.fleet.router["pane_id"]
        code, output = self.deploy()
        self.assertEqual(code, 10, output)
        self.assertEqual(self.switched(), [])

    def test_a_different_public_page_fails_the_deployment(self):
        self.fleet.public_body = b"old page"
        code, output = self.deploy()
        self.assertEqual(code, 30, output)

    def test_a_public_proxy_may_fail_briefly_but_not_for_good(self):
        self.fleet.public_errors = 8
        code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.fleet.public_errors = 10 ** 6
        with mock.patch.object(deploy_fleet, "PAGE_TIMEOUT", 0.1):
            code, output = self.deploy()
        self.assertEqual(code, 20, output)
        self.assertIn("HTTP 502", output)

    def test_no_watcher_outlives_or_precedes_an_upgrade(self):
        self.fleet.kb["machine"] = "a"
        self.fleet.on_kb_read = lambda count: setattr(self.fleet, "syncs", count)
        pools = []

        class Pool(concurrent.futures.ThreadPoolExecutor):
            def __init__(self, *args, **options):
                super().__init__(*args, **options)
                pools.append(self)
        with mock.patch.object(concurrent.futures, "ThreadPoolExecutor", Pool):
            self.assertEqual(self.deploy("--dry-run")[0], 0)
            self.fleet.claim = "someone else"
            self.assertEqual(self.deploy()[0], 10)
            self.assertEqual(pools, [])
            self.fleet.claim = None
            code, output = self.deploy()
        self.assertEqual(code, 0, output)
        self.assertTrue(pools)
        self.assertTrue(all(pool._shutdown for pool in pools))

    def test_nodes_left_behind_keep_running_and_can_follow_later(self):
        self.fleet.kb["machine"] = "a"
        self.fleet.versions["b"] = "v2026.1211.9"
        get = self.fleet.get

        def synced(side, path):
            state = get(side, path)
            self.fleet.syncs += path == "/api/ha/status"  # the next look at the standby finds a new sync
            return state
        self.fleet.get = synced
        with mock.patch.object(deploy_fleet, "KB_STEADY_SECONDS", 0.05), mock.patch.object(deploy_fleet, "KB_POLL_SECONDS", 0.01):
            code, output = self.deploy("--backup-done", "--leave", "a", "--leave", "b")
            self.assertEqual(code, 0, output)
            self.assertEqual({target for _, target in self.fleet.events}, {"r", "standby", "local"})
            self.assertEqual(self.switched(), ["r", "standby", "local"])
            self.assertEqual(output.count(f"a ({OLD}), b (v2026.1211.9)"), 2, output)
            self.fleet.events.clear()
            code, output = self.deploy("--backup-done")
        self.assertEqual(code, 0, output)
        self.assertCountEqual(self.switched(), ["a", "b"])
        self.assertNotIn("left as they are", output)

    def test_a_node_left_behind_still_has_to_stay_online_on_its_version(self):
        def upgraded(target):
            if target == "local":
                self.fleet.versions["b"] = NEW
        self.fleet.on_switch = upgraded
        with mock.patch.object(deploy_fleet, "SWITCH_TIMEOUT", 0.3):
            code, output = self.deploy("--backup-done", "--leave", "b")
        self.assertEqual(code, 20, output)
        self.assertIn("not back on the expected version: b", output)

    def test_leaving_everything_that_could_be_upgraded_is_an_error(self):
        everyone = ["--leave", "a", "--leave", "b", "--leave", "r"]
        for dry in ([], ["--dry-run"]):
            code, output = self.deploy("--backup-done", *everyone, *dry)
            self.assertEqual(code, 30, output)
            self.assertIn("every node is left behind", output)
        self.fleet.versions.update(local=NEW, standby=NEW, a=NEW, r=NEW)
        code, output = self.deploy("--backup-done", "--leave", "b")
        self.assertEqual(code, 30, output)
        self.assertIn("nothing to upgrade", output)
        self.assertEqual(self.fleet.events, [])

    def test_the_hubs_can_follow_when_other_nodes_already_run_the_version(self):
        self.fleet.versions.update(a=NEW, r=NEW)
        code, output = self.deploy("--backup-done", "--leave", "b")
        self.assertEqual(code, 0, output)
        self.assertEqual(self.switched(), ["standby", "local"])

    def test_a_node_left_behind_may_run_a_development_build_but_must_be_online(self):
        self.fleet.versions["b"] = "dev"
        self.assertEqual(self.deploy("--backup-done")[0], 30)
        self.fleet.offline.add("b")
        code, output = self.deploy("--backup-done", "--leave", "b")
        self.assertEqual(code, 30, output)
        self.assertIn("offline: b", output)
        self.fleet.offline.clear()
        self.fleet.versions["b"] = ""
        self.assertEqual(self.deploy("--backup-done", "--leave", "b")[0], 30)
        self.assertEqual(self.fleet.events, [])
        self.fleet.versions["b"] = "dev"
        code, output = self.deploy("--backup-done", "--leave", "b")
        self.assertEqual(code, 0, output)
        self.assertIn("left as they are: b (dev)", output)
        self.assertEqual(self.fleet.versions["b"], "dev")

    def test_only_known_nodes_can_be_left(self):
        for name in ("local", "standby", "nobody"):
            code, output = self.deploy("--backup-done", "--leave", name)
            self.assertEqual(code, 30, output)
            self.assertIn(f"cannot leave {name}", output)
        self.assertEqual(self.fleet.events, [])

    def test_dry_run_and_repeat_write_nothing_more_than_needed(self):
        self.assertEqual(self.deploy("--dry-run")[0], 0)
        self.assertEqual(self.fleet.events, [])
        self.assertEqual(self.deploy()[0], 0)
        self.fleet.events.clear()
        self.assertEqual(self.deploy("--backup-done")[0], 0)
        self.assertEqual(self.switched(), [])


if __name__ == "__main__":
    unittest.main()
