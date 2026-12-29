#!/usr/bin/env python3
"""Upgrade nodes, the standby hub and the primary hub to a published release.

Everything goes through the hubs' HTTP API, and every program restarts itself in
place. All computers download and verify the release at the same time as an
online backup runs. Nothing restarts until every download and the backup are
done. Then nodes switch together, the Router's node after them, then the
standby, then the primary. The primary also waits until the computer that holds
the knowledge base has stayed healthy for a while.

Exit codes: 0 done, 10 the Router is busy, 20 a computer or the network did not
answer, 30 the release, backup or final state is not acceptable.
"""

import argparse
import concurrent.futures
import hashlib
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

VERSION = re.compile(r"v\d{4}\.\d{4}\.[1-9]\d*")
STATIC = ("app.js", "app.css", "skins.css", "", "sw.js")
POLL_SECONDS = 0.5
BACKUP_RUNNING = "cold snapshot already running"  # ha_sync.go
STAGE_TIMEOUT = 300
SWITCH_TIMEOUT = 330  # a node that lost its hub retries for up to five minutes
HUB_TIMEOUT = 90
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

    def update_path(self, action, version, machine):
        query = {"tag": version, **({"machine": machine} if machine else {})}
        return f"/api/update{action}?{urllib.parse.urlencode(query)}"


def explain(error):
    if isinstance(error, urllib.error.HTTPError):
        return f"HTTP {error.code}: {error.read(300).decode(errors='replace').strip()}"
    return str(error)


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
    def __init__(self, version, hub, standby, *, allow_direct, backup_done):
        self.version = version
        self.hub = hub
        self.standby = standby
        self.allow_direct = allow_direct
        self.backup_done = backup_done
        self.nodes = []
        self.names = {}
        self.router_machine = self.router_pane = ""
        self.kb = None

    def router(self):
        state = self.hub.json("/api/super?workers=summary&startup=1")
        return state["queued_router"], state["router"]

    def router_ready(self):
        """Restarting now would drop queued Router events or cut a handover or dream."""
        queued, router = self.router()
        return router["alive"] and not (queued or router.get("handover") or router.get("dreaming"))

    def wait_router(self, seconds=600):
        deadline = time.monotonic() + seconds
        while not self.router_ready():
            if time.monotonic() > deadline:
                raise DeployError(10, "the Router stayed busy")
            time.sleep(POLL_SECONDS)

    def preflight(self):
        state = self.hub.version()
        machines = state["machines"]
        self.names = {row["id"]: row["name"] for row in machines}
        offline = [row["name"] for row in machines if not row["online"]]
        if offline:
            raise DeployError(30, f"offline: {', '.join(offline)}")
        versions = {row["name"]: row.get("version", "") for row in machines}
        if self.standby:
            role = self.standby.json("/api/ha/probe")["role"]
            if role != "standby":
                raise DeployError(30, f"the standby hub reports role {role}")
            versions["standby hub"] = self.standby.version()["version"]
        for name, current in versions.items():
            if not VERSION.fullmatch(current) or number(current) > number(self.version):
                raise DeployError(30, f"{name} runs {current or 'an unknown version'}, cannot go to {self.version}")
        self.nodes = [row["id"] for row in machines if not row["local"] and row["version"] != self.version]
        _, router = self.router()
        self.router_pane, self.router_machine = router["pane_id"], router.get("machine", "")
        self.kb = self.knowledge_base()
        if self.kb and self.kb["status"] != "on":
            raise DeployError(30, f"the knowledge base is {self.kb['status']}")
        print(f"{len(machines) - 1} node(s), {len(self.nodes)} to update, Router {router['status']}", flush=True)

    def knowledge_base(self):
        """The knowledge base's owner and state, or None when no node holds it."""
        state = self.hub.json("/api/super/kb/settings")
        machine = state["placement"]["machine"] if state["settings"]["enabled"] else ""
        if not machine:
            return None
        row = next(row for row in self.hub.json("/api/state")["machines"] if row["id"] == machine)
        ingestion = state["ingestion"] or {}
        return {"machine": machine, "epoch": state["placement"]["epoch"], "status": state["status"],
                "pending": ingestion.get("pending"), "failed": ingestion.get("failed"),
                "online": row["online"], "since": row["since"], "version": row["version"]}

    def standby_syncs(self):
        """When each warm standby last finished a sync."""
        return {row["id"]: row.get("last_sync_at") for row in self.hub.json("/api/ha/status")["warm_standbys"] or []}

    def kb_problem(self, now):
        before = self.kb
        if not now or (now["machine"], now["epoch"]) != (before["machine"], before["epoch"]):
            return "its owner changed"
        if not now["online"] or now["version"] != self.version:
            return "its computer is not back on the new version"
        if now["status"] != "on":
            return f"it is {now['status']}"
        if now["pending"] != 0:
            return f"{now['pending']} item(s) wait to be stored"
        if now["failed"] is None or now["failed"] > (before["failed"] or 0):
            return "new items failed"
        return ""

    def kb_steady(self):
        """Passes once every check succeeded for the whole window. Any failure or
        reconnection starts the window again."""
        deadline = time.monotonic() + KB_TIMEOUT
        started = since = None
        problem = "not checked yet"
        while time.monotonic() < deadline:
            try:
                now = self.knowledge_base()
                problem = self.kb_problem(now)
                if not problem:
                    syncs = self.standby_syncs()
                    if started is None or now["since"] != since:
                        started, since, first_syncs = time.monotonic(), now["since"], syncs
                    unsynced = [name for name, at in syncs.items() if at == first_syncs.get(name)]
                    if time.monotonic() - started >= KB_STEADY_SECONDS and not unsynced:
                        return
                    problem = "the standby has not synced since" if unsynced else "the window is not over"
                else:
                    started = None
            except (OSError, KeyError, StopIteration, ValueError) as error:
                started, problem = None, explain(error)
            time.sleep(KB_POLL_SECONDS)
        raise DeployError(20, f"the knowledge base did not settle, the primary hub was not restarted: {problem}")

    def label(self, hub, machine):
        return self.names.get(machine, machine) if machine else ("primary hub" if hub is self.hub else "standby hub")

    def stage(self, hub, machine):
        """Returns an error, or "" when the computer holds the verified release."""
        try:
            hub.call(hub.update_path("/stage", self.version, machine), method="POST", timeout=STAGE_TIMEOUT)
            return ""
        except urllib.error.HTTPError as error:
            if error.code in (404, 405) and self.allow_direct:
                print(f"{self.label(hub, machine)} predates staging and will download while switching", flush=True)
                return ""
            return f"{self.label(hub, machine)}: {explain(error)}"
        except OSError as error:
            return f"{self.label(hub, machine)}: {error}"

    def backup(self):
        if self.backup_done:
            return ""
        try:
            cold = self.hub.json("/api/ha/status")["cold"]
            if not cold["machine_id"]:
                return "backup: cold backup is off. Turn it on, or pass --backup-done after making one"
            deadline = time.monotonic() + STAGE_TIMEOUT
            while True:
                try:
                    # Answers after the backup node verified the files and the database.
                    self.hub.call("/api/ha/cold/snapshot", method="POST", timeout=STAGE_TIMEOUT)
                    return ""
                except urllib.error.HTTPError as error:
                    problem = explain(error)
                    # A scheduled backup may be running. It started before this
                    # deployment, so take a new one when it ends.
                    if BACKUP_RUNNING not in problem or time.monotonic() > deadline:
                        return f"backup: {problem}"
                time.sleep(POLL_SECONDS)
        except (OSError, KeyError, ValueError) as error:
            return f"backup: {explain(error)}"

    def prepare(self):
        targets = [(self.hub, node) for node in self.nodes]
        targets += [(hub, "") for hub in (self.standby, self.hub) if hub]
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(targets) + 1) as executor:
            jobs = [executor.submit(self.stage, *target) for target in targets] + [executor.submit(self.backup)]
            problems = [job.result() for job in jobs if job.result()]
        if problems:
            raise DeployError(20, "nothing was restarted. " + "; ".join(problems))

    def switch(self, hub, machine=""):
        try:
            hub.call(hub.update_path("", self.version, machine), method="POST", timeout=SWITCH_TIMEOUT)
        except (OSError, ValueError) as error:
            # The program may restart before its answer arrives. The version decides.
            print(f"{self.label(hub, machine)}: {explain(error)}; checking its version", flush=True)

    def pending(self, nodes):
        rows = {row["id"]: row for row in self.hub.version()["machines"]}
        return [node for node in nodes if not (rows[node]["online"] and rows[node]["version"] == self.version)]

    def wait(self, what, seconds, done):
        deadline = time.monotonic() + seconds
        problem = ""
        while time.monotonic() < deadline:
            try:
                problem = done()
                if not problem:
                    return
            except (OSError, KeyError, ValueError) as error:
                problem = explain(error)
            time.sleep(POLL_SECONDS)
        raise DeployError(20, f"{what} did not finish: {problem}")

    def switch_nodes(self, nodes):
        if not nodes:
            return
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(nodes)) as executor:
            list(executor.map(lambda node: self.switch(self.hub, node), nodes))
        self.wait("node update", SWITCH_TIMEOUT, lambda: ", ".join(self.names[node] for node in self.pending(nodes)))

    def switch_router_node(self):
        self.wait_router()
        self.switch_nodes([self.router_machine])

    def switch_standby(self):
        if self.standby.version()["version"] != self.version:
            self.switch(self.standby)

        def problem():
            if self.standby.version()["version"] != self.version:
                return "still on the old version"
            role = self.standby.json("/api/ha/probe")["role"]
            return "" if role == "standby" else f"role is {role}"
        self.wait("standby hub update", HUB_TIMEOUT, problem)

    def switch_primary(self):
        if self.hub.version()["version"] != self.version:
            self.wait_router()
            self.switch(self.hub)
        self.wait("primary hub update", HUB_TIMEOUT, self.hub_problem)

    def hub_problem(self):
        if self.hub.version()["version"] != self.version:
            return "still on the old version"
        if self.hub.json("/api/state").get("ok") is not True:
            return "the hub cannot reach its terminals"
        _, router = self.router()
        if not router["alive"] or router["pane_id"] != self.router_pane or router.get("machine", "") != self.router_machine:
            return "the Router is not back in its pane"
        return ""

    def verify(self, public_url):
        def fleet_problem():
            rows = self.hub.version()["machines"]
            if {row["id"] for row in rows} != set(self.names):
                return "the list of computers changed"
            late = [row["name"] for row in rows if not row["online"] or row["version"] != self.version]
            return "not back: " + ", ".join(late) if late else self.hub_problem()
        self.wait("fleet check", SWITCH_TIMEOUT, fleet_problem)
        if not public_url:
            return
        for name in STATIC:
            with urllib.request.urlopen(f"{public_url.rstrip('/')}/{name}", timeout=30) as response:
                public = hashlib.sha256(response.read()).digest()
            if public != hashlib.sha256(self.hub.call("/" + name, timeout=30)).digest():
                raise DeployError(30, f"the public address serves a different /{name}")

    def run(self, public_url, dry_run, timer):
        timer.step("preflight", self.preflight)
        if dry_run:
            return
        timer.step("download and backup", self.prepare)
        timer.step("nodes", self.switch_nodes, [node for node in self.nodes if node != self.router_machine])
        with concurrent.futures.ThreadPoolExecutor(max_workers=1) as executor:
            # The window overlaps the next two steps, unless the Router's own
            # node holds the knowledge base and has yet to restart.
            watch = lambda: executor.submit(self.kb_steady) if self.kb and self.kb["machine"] in self.nodes else None
            on_router_node = self.kb and self.kb["machine"] == self.router_machine
            steady = None if on_router_node else watch()
            if self.router_machine in self.nodes:
                timer.step("Router node", self.switch_router_node)
            steady = steady or watch()
            if self.standby:
                timer.step("standby hub", self.switch_standby)
            if steady:
                timer.step("knowledge base settling", steady.result)
        timer.step("primary hub", self.switch_primary)
        timer.step("verification", self.verify, public_url)


def read_token(path):
    return Path(path).expanduser().read_text(encoding="utf-8").strip()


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
    parser.add_argument("--backup-done", action="store_true", help="a verified backup of this hub already exists")
    parser.add_argument("--allow-direct", action="store_true",
                        help="let computers without /api/update/stage download while they switch")
    parser.add_argument("--dry-run", action="store_true", help="only check that the fleet is ready")
    args = parser.parse_args(argv)
    if not VERSION.fullmatch(args.version):
        parser.error("expected a version like v2026.1212.1")
    if not (args.hub and args.token_file):
        parser.error("set the hub URL and its token file")
    if bool(args.standby) != bool(args.standby_token_file):
        parser.error("--standby and --standby-token-file go together")

    timer = Timer()
    try:
        hub = Hub(args.hub, read_token(args.token_file))
        standby = Hub(args.standby, read_token(args.standby_token_file)) if args.standby else None
        deployment = Deployment(args.version, hub, standby,
                                allow_direct=args.allow_direct, backup_done=args.backup_done)
        deployment.run(args.public_url, args.dry_run, timer)
    except DeployError as error:
        print(f"ERROR: {error}", file=sys.stderr)
        return error.code
    except (OSError, KeyError, ValueError) as error:
        print(f"ERROR: {explain(error)}", file=sys.stderr)
        return 20
    finally:
        timer.report()
    print("the fleet is ready" if args.dry_run else f"every computer runs {args.version}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
