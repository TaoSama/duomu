"""Exercise the hub deployment script without SSH, herdr, or a real service."""
import hashlib
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
OLD = "v2026.1212.1"
NEW = "v2026.1212.2"
MOCK = '''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
from urllib.parse import urlsplit, parse_qs

statefile = Path("state.json")
state = json.loads(statefile.read_text())
name = Path(sys.argv[0]).name
args = sys.argv[1:]

def save():
    statefile.write_text(json.dumps(state))

if name == "sleep":
    state["waits"] += 1
    save()
elif name == "uname":
    print("Linux" if args == ["-s"] else "x86_64")
elif name == "readlink":
    print(Path("bin", state.get("executable", "duomu")).resolve())
elif name == "systemctl":
    if "show" in args:
        svc = args[2] if len(args) > 2 else ""
        if svc == state.get("service", "duomu-hub"):
            print(state["pid"])
        else:
            print(0)
    elif "cat" in args:
        sys.exit(0 if state.get("migrating") else 1)
    else:
        svc = state.get("service", "duomu-hub")
        assert args == ["--user", "restart", svc], f"unexpected systemctl args: {args}"
        state["writes"].append("restart:" + svc)
        save()
        if state["fail_restart"] and len(state["writes"]) == 1:
            sys.exit(1)
        state["pid"] += 1
        executable = state.get("executable", "duomu")
        state["machines"][0]["version"] = os.popen(f"./bin/{executable} version").read().strip().split()[-1]
        if state.get("migrating") and state["machines"][0]["version"] == state["target"]:
            state["service"] = "duomu-hub"
            state["executable"] = "duomu"
            state["migrating"] = False
        save()
elif name == "curl":
    url = urlsplit(args[-1] if "-o" not in args else args[args.index("-o")-1])
    if "-o" in args:
        Path(args[args.index("-o")+1]).write_text("asset " + url.path)
    elif url.path == "/api/version":
        if state["reconnect"] > 0:
            state["reconnect"] -= 1
            if state["reconnect"] == 0:
                worker = next(row for row in state["machines"] if row["id"] == "worker")
                worker.update(online=True, version=state["target"])
            save()
        print(json.dumps({"version": state["machines"][0]["version"],
                          "latest": state["target"], "machines": state["machines"]}))
    elif url.path == "/api/state":
        print(json.dumps({"ok": True}))
    elif url.path == "/api/super":
        # The compact response omits both the Router and its queue.
        assert parse_qs(url.query) == {"workers": ["summary"], "startup": ["1"]}
        print(json.dumps({"queued_router": 0, "router": {"status": state["router_status"], "alive": True,
                          "machine": "router", "pane_id": "fixture-router-pane"}}))
    elif url.path == "/api/update":
        query = parse_qs(url.query)
        assert query["tag"] == [state["target"]]
        machine = query["machine"][0]
        state["writes"].append(machine)
        row = next(row for row in state["machines"] if row["id"] == machine)
        if machine == "worker":
            row["online"] = False
            state["reconnect"] = 3
            save()
            sys.exit(52)
        row["version"] = state["target"]
        save()
    else:
        sys.exit("unexpected URL " + url.path)
else:
    sys.exit("unexpected command " + name)
'''


class DeployTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory(prefix="collie-deploy-test-")
        self.addCleanup(self.scratch.cleanup)
        self.path = Path(self.scratch.name)
        for part in ("bin", "fake", "home"):
            (self.path / part).mkdir()
        (self.path / "home/token").write_text("fixture-token")
        for name in ("uname", "readlink", "systemctl", "curl", "sleep"):
            mock = self.path / "fake" / name
            mock.write_text(MOCK)
            mock.chmod(0o755)
        for name, version in (("bin/duomu", OLD), ("duomu-linux-amd64", NEW)):
            binary = self.path / name
            binary.write_text(f'#!/bin/sh\nprintf "duomu {version}\\n"\n')
            binary.chmod(0o755)
        (self.path / "install.sh").write_bytes((ROOT / "docs/install.sh").read_bytes())
        digest = hashlib.sha256(b"asset /app.js").hexdigest()
        (self.path / "static.sha256").write_text(f"{digest}  app.js\n")
        self.statefile = self.path / "state.json"
        self.state = {
            "pid": 123, "target": NEW, "writes": [], "fail_restart": False,
            "service": "duomu-hub", "migrating": False,
            "router_status": "idle", "reconnect": 0, "waits": 0,
            "machines": [
                {"id": name, "local": name == "hub", "online": True, "version": OLD}
                for name in ("hub", "router", "worker")
            ],
        }

    def deploy(self, dry_run=False):
        self.statefile.write_text(json.dumps(self.state))
        clean = {
            k: v for k, v in os.environ.items()
            if not k.startswith(("DUOMU_", "COLLIE_", "HERDR_", "APNS_", "CLAUDE_CODE_", "ANTIGRAVITY_"))
            and k not in ("ZDOTDIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CLAUDECODE", "LARK_PROFILE")
        }
        env = dict(clean, HOME=str(self.path / "home"), DUOMU_HOME=str(self.path / "home"),
                   COLLIE_HOME=str(self.path / "home"),
                   PATH=str(self.path / "fake") + os.pathsep + os.environ["PATH"])
        result = subprocess.run(
            ["bash", str(ROOT / "scripts/deploy-hub.sh"), NEW, "127.0.0.1:17789",
             "https://hub.example.org", str(int(dry_run))],
            cwd=self.path, env=env, capture_output=True, text=True, timeout=15,
        )
        self.state = json.loads(self.statefile.read_text())
        return result

    def test_dry_run_makes_no_changes(self):
        result = self.deploy(dry_run=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state["writes"], [])

    def test_done_router_is_ready(self):
        self.state["router_status"] = "done"
        result = self.deploy(dry_run=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state["waits"], 0)

    def test_restart_once_then_update_router_last_and_resume(self):
        result = self.deploy()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state["writes"], ["restart:duomu-hub", "worker", "router"])
        self.assertIn("checking reconnect", result.stderr)
        self.assertEqual(self.state["waits"], 2)
        self.assertIn("deployment verified", result.stdout)
        self.assertFalse(os.path.lexists(self.path / "bin/collie"))
        self.assertEqual(self.deploy().returncode, 0)
        self.assertEqual(self.state["writes"], ["restart:duomu-hub", "worker", "router"])

    def use_real_legacy_binary(self):
        (self.path / "bin/duomu").rename(self.path / "bin/collie")
        self.state.update(service="collie-hub", executable="collie", migrating=True)

    def test_legacy_collie_hub_transitions_to_duomu_hub(self):
        self.use_real_legacy_binary()
        result = self.deploy()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.state["writes"], ["restart:collie-hub", "worker", "router"])
        self.assertEqual(self.state["service"], "duomu-hub")
        self.assertIn("(duomu-hub)", result.stdout)
        self.assertFalse((self.path / "bin/collie").is_symlink())

    def test_legacy_restart_failure_restores_real_legacy_binary(self):
        self.use_real_legacy_binary()
        self.state["fail_restart"] = True
        result = self.deploy()
        self.assertEqual(result.returncode, 30, result.stderr)
        self.assertIn("restored the previous binary", result.stderr)
        legacy = self.path / "bin/collie"
        self.assertFalse(legacy.is_symlink())
        self.assertIn(OLD, legacy.read_text())
        self.assertEqual(self.state["machines"][0]["version"], OLD)
        self.assertEqual(self.state["service"], "collie-hub")

    def test_existing_legacy_symlink_survives_deploy(self):
        legacy = self.path / "bin/collie"
        legacy.symlink_to("duomu")
        before = legacy.lstat()
        self.state.update(service="collie-hub", executable="collie", migrating=True)
        result = self.deploy()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(legacy.readlink(), Path("duomu"))
        self.assertEqual(legacy.lstat().st_ino, before.st_ino)

    def test_offline_node_blocks_before_mutation(self):
        self.state["machines"][1]["online"] = False
        self.assertEqual(self.deploy().returncode, 30)
        self.assertEqual(self.state["writes"], [])

    def test_start_failure_restores_previous_binary(self):
        self.state["fail_restart"] = True
        result = self.deploy()
        self.assertEqual(result.returncode, 30, result.stderr)
        self.assertIn("restored the previous binary", result.stderr)
        self.assertEqual(self.state["writes"], ["restart:duomu-hub", "restart:duomu-hub"])
        self.assertEqual(self.state["machines"][0]["version"], OLD)


if __name__ == "__main__":
    unittest.main(verbosity=2)
