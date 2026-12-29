import contextlib
import io
import json
import tempfile
import threading
import unittest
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
        self.events = []
        self.stage_error = {}  # target -> HTTP status
        self.snapshot_errors = []  # one answer per request, then success
        self.router = {"alive": True, "status": "idle", "pane_id": "p1", "machine": "r"}
        self.queued = 0
        self.standby_role = "standby"
        self.public_body = b"page"

    def get(self, side, path):
        if path == "/api/version":
            if side == "standby":
                return {"version": self.versions["standby"], "machines": []}
            return {"version": self.versions["local"], "machines": [
                {"id": name, "name": name, "local": name == "local", "online": name not in self.offline,
                 "version": self.versions[name]} for name in ("local", "a", "b", "r")]}
        if path == "/api/super":
            return {"queued_router": self.queued, "router": self.router}
        return {"/api/ha/probe": {"role": self.standby_role}, "/api/ha/status": {"cold": {"machine_id": "a"}},
                "/api/state": {"ok": True}}.get(path)

    def post(self, side, path, query):
        target = query.get("machine", ["standby" if side == "standby" else "local"])[0]
        if path == "/api/ha/cold/snapshot":
            self.events.append(("snapshot", ""))
            return (400, {"error": self.snapshot_errors.pop(0)}) if self.snapshot_errors else (200, {})
        action = {"/api/update/stage": "stage", "/api/update": "switch"}[path]
        self.events.append((action, target))
        if action == "stage" and target in self.stage_error:
            return self.stage_error[target], {"error": "no"}
        if action == "switch":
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
                if path.startswith("/api/"):
                    with fleet.lock:
                        self.answer(200, json.dumps(fleet.get(side, path)).encode())
                else:
                    self.answer(200, fleet.public_body if side == "public" else b"page")

            def do_POST(self):
                url = urlsplit(self.path)
                with fleet.lock:
                    status, body = fleet.post(side, url.path, parse_qs(url.query))
                self.answer(status, json.dumps(body).encode())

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
        patch = mock.patch.object(deploy_fleet, "POLL_SECONDS", 0.01)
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

    def test_computers_without_staging_need_an_explicit_choice(self):
        self.fleet.stage_error = {"b": 404}
        code, output = self.deploy("--allow-direct")
        self.assertEqual(code, 0, output)
        self.assertEqual(self.fleet.versions["b"], NEW)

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
        for busy in ({"handover": True}, {"dreaming": True}, {"alive": False}):
            with self.subTest(busy):
                self.fleet.__init__()
                self.fleet.router.update(busy)
                with mock.patch.object(deploy_fleet.Deployment.wait_router, "__defaults__", (0.05,)):
                    code, output = self.deploy()
                self.assertEqual(code, 10, output)
                self.assertEqual(sorted(self.switched()), ["a", "b"])

    def test_a_different_public_page_fails_the_deployment(self):
        self.fleet.public_body = b"old page"
        code, output = self.deploy()
        self.assertEqual(code, 30, output)

    def test_dry_run_and_repeat_write_nothing_more_than_needed(self):
        self.assertEqual(self.deploy("--dry-run")[0], 0)
        self.assertEqual(self.fleet.events, [])
        self.assertEqual(self.deploy()[0], 0)
        self.fleet.events.clear()
        self.assertEqual(self.deploy("--backup-done")[0], 0)
        self.assertEqual(self.switched(), [])


if __name__ == "__main__":
    unittest.main()
