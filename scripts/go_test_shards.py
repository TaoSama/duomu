#!/usr/bin/env python3
"""Run a deterministic shard of Go tests and retry only failed tests once.

The package is compiled once per invocation. Its tests are balanced by recorded
duration over shard-count * procs processes, and each shard runs its own procs.
"""

import argparse
import concurrent.futures
import heapq
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
# Seconds per slow test, measured in CI. A stale entry only affects balance:
# every listed test is still assigned to exactly one process.
WEIGHTS = Path(__file__).resolve().parent / "go_test_weights.json"
DEFAULT_WEIGHT = 0.06
TEST_TIMEOUT = "10m"
# Compiling internal/duomu takes a minute, a third of it for inlining its own functions and
# for debugger data. What it imports keeps both: those results come from the build cache.
QUICK_COMPILE = ("-gcflags=-l -dwarf=false", "-ldflags=-w -s")
TEST_NAME = re.compile(r"^(?:Test|Example|Fuzz)\S*$")
PACKAGE_FAILURE = re.compile(
    r"^(?:panic:|fatal error:|test timed out|WARNING: DATA RACE|\[build failed\])"
)

RUNTIME_DUOMU_ENV_SUFFIXES = (
    "HOME",
    "HUB_URL",
    "CALLER_TOKEN",
    "LEADER_CAPABILITY",
    "WORKER_INSTANCE_ID",
    "ADDR",
    "TOKEN",
    "URL",
    "UI",
    "WB_DOMAIN",
    "STANDBY",
    "PRIMARY",
    "ADVERTISE",
    "HA_TOKEN",
    "HA_LEASE_URL",
    "HA_ALLOW_HTTP",
    "EPHEMERAL",
    "NO_AUTO_HERDR",
    "NO_SERVICE_MIGRATE",
    "UPDATED",
    "APNS_RELAY",
    "APNS_RELAY_TOKEN",
    "APNS_RELAY_SECRET",
    "APNS_KEY_PATH",
    "APNS_KEY_PEM",
    "APNS_KEY_ID",
    "APNS_TEAM_ID",
    "APNS_BUNDLE_ID",
    "APNS_ALLOWED_BUNDLE_IDS",
    "EXT_PASS_ENV",
    "EXT_OOM_SCORE_ADJ",
    "EXT_MEM_LIMIT_MB",
    "EXTENSION_ID",
    "EXTENSION_DIR",
    "EXTENSION_DATA",
    "LARKX_FAKE",
    "REVIEW_PAIR_CODE",
    "REVIEW_PAIR_EXPIRES",
    "REVIEW_PAIR_MAX_DEVICES",
    "MEM_WARN_PCT",
    "WORKER_RSS_WARN",
    "MAX_WORKERS_PER_NODE",
    "MEM_SNAP_THRESHOLD_PCT",
    "METRICS_RETENTION_RAW",
    "METRICS_RETENTION_1M",
    "METRICS_RETENTION_10M",
    "UPLOADS_GC_GRACE",
    "UPLOADS_MAX_BYTES",
    "UPLOADS_GC_DISABLED",
    "WORKER_IDLE_GC_MINUTES",
    "GIF_FONT",
)

RUNTIME_EXACT_ENV_KEYS = frozenset(
    {
        *(f"DUOMU_{suffix}" for suffix in RUNTIME_DUOMU_ENV_SUFFIXES),
        *(f"COLLIE_{suffix}" for suffix in RUNTIME_DUOMU_ENV_SUFFIXES),
        "ZDOTDIR",
        "CODEX_HOME",
        "CLAUDE_CONFIG_DIR",
        "CLAUDECODE",
        "LARK_PROFILE",
        "ANTHROPIC_BASE_URL",
        "ANTHROPIC_AUTH_TOKEN",
        "OPENAI_BASE_URL",
        "OPENAI_API_KEY",
        "GH_TOKEN",
        "GITHUB_TOKEN",
        "XPC_SERVICE_NAME",
    }
)

RUNTIME_ENV_PREFIXES = (
    "HERDR_",
    "APNS_",
    "CLAUDE_CODE_",
    "ANTIGRAVITY_",
    "DUOMU_PRESERVED_",
    "COLLIE_PRESERVED_",
)


def isolated_test_env(base_env=None, *, temp_home=None):
    """Return a copy of base_env with live Duomu/Herdr/agent runtime vars removed."""
    source = os.environ if base_env is None else base_env
    env = {
        key: value
        for key, value in source.items()
        if key not in RUNTIME_EXACT_ENV_KEYS and not key.startswith(RUNTIME_ENV_PREFIXES)
    }
    if temp_home is not None:
        env["COLLIE_HOME"] = str(temp_home)
    return env


def positive_int(value):
    number = int(value)
    if number < 1:
        raise argparse.ArgumentTypeError("must be at least 1")
    return number


def load_weights():
    if not WEIGHTS.is_file():
        return {}
    return json.loads(WEIGHTS.read_text(encoding="utf-8"))


def assign(names, bins, weights):
    """Split names into bins, longest first onto the least loaded bin."""
    groups = [[] for _ in range(bins)]
    loads = [(0.0, index) for index in range(bins)]
    for name in sorted(names, key=lambda name: (-weights.get(name, DEFAULT_WEIGHT), name)):
        load, index = heapq.heappop(loads)
        groups[index].append(name)
        heapq.heappush(loads, (load + weights.get(name, DEFAULT_WEIGHT), index))
    return groups


def test_pattern(names):
    return "^(" + "|".join(re.escape(name) for name in names) + ")$"


def parse_test_list(output):
    names = []
    for line in output.splitlines():
        name = line.strip()
        if TEST_NAME.fullmatch(name):
            names.append(name)
    return list(dict.fromkeys(names))


def failed_top_level_tests(events):
    return sorted(
        {
            event["Test"]
            for event in events
            if event.get("Action") == "fail"
            and event.get("Test")
            and "/" not in event["Test"]
        }
    )


def has_package_failure(events, failed):
    failed = set(failed)
    for event in events:
        if event.get("Action") != "output":
            continue
        test = event.get("Test")
        if test and test.split("/", 1)[0] not in failed:
            continue
        if PACKAGE_FAILURE.search(event.get("Output", "")):
            return True
    return False


def output_of(command, *, cwd, env=None):
    print("+ " + " ".join(str(part) for part in command), flush=True)
    result = subprocess.run(
        command, cwd=cwd, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE
    )
    if result.returncode:
        print(result.stdout, end="")
        print(result.stderr, end="", file=sys.stderr)
        raise subprocess.CalledProcessError(result.returncode, command)
    return result.stdout


def build_tests(package, bin_dir, *, env=None):
    """Compile the package's tests once. Returns its directory, import path and binary."""
    listed = output_of(["go", "list", "-f", "{{.Dir}}\t{{.ImportPath}}", package], cwd=ROOT, env=env)
    directory, import_path = listed.strip().split("\t")
    # Every plan that selects Go tests also runs `go vet ./...` in the build component.
    binary = bin_dir / (import_path.rsplit("/", 1)[-1] + ".test")
    output_of(["go", "test", "-c", "-vet=off", *QUICK_COMPILE, "-o", str(binary), package], cwd=ROOT, env=env)
    return directory, import_path, binary


def list_tests(binary, directory, *, env=None):
    return parse_test_list(output_of([str(binary), "-test.list", "."], cwd=directory, env=env))


def run_tests(binary, directory, import_path, names, *, env=None):
    command = [
        "go", "tool", "test2json", "-t", "-p", import_path,
        str(binary),
        "-test.v=test2json",
        "-test.paniconexit0",
        "-test.count=1",
        f"-test.timeout={TEST_TIMEOUT}",
        f"-test.run={test_pattern(names)}",
    ]
    started = time.monotonic()
    result = subprocess.run(
        command, cwd=directory, env=env, text=True, errors="replace",
        stdin=subprocess.DEVNULL,  # as go test does: some tests exercise commands that read stdin
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
    )
    events, output = [], []
    for line in result.stdout.splitlines(keepends=True):
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            output.append(line)
            continue
        events.append(event)
        if event.get("Action") == "output":
            output.append(event.get("Output", ""))
    return result.returncode, events, "".join(output), time.monotonic() - started


def warning(message):
    if os.environ.get("GITHUB_ACTIONS") == "true":
        print(f"::warning title=Flaky Go tests passed on retry::{message}")
    else:
        print(f"WARNING: flaky Go tests passed on retry: {message}")


def summarize(names):
    shown = ", ".join(names[:10])
    if len(names) > 10:
        shown += f", and {len(names) - 10} more"
    return shown


def run_shard(args, scratch, started):
    def process_env(name):
        home = scratch / name
        home.mkdir()
        return isolated_test_env(temp_home=home)

    env = process_env("list")
    # Tests see their own executable path: keep the directory and file name go test uses.
    bin_dir = scratch / "go-build"
    bin_dir.mkdir()
    directory, import_path, binary = build_tests(args.package, bin_dir, env=env)
    names = list_tests(binary, directory, env=env) if binary.exists() else []
    if not names:
        if not args.allow_empty:
            raise RuntimeError(f"no Go tests, examples, or fuzz targets found in {args.package}")
        print(f"No tests found in {args.package}; nothing to run.")
        return 0
    groups = assign(names, args.shard_count * args.procs, load_weights())
    selected = [group for group in groups[args.shard_index::args.shard_count] if group]
    print(
        f"Shard {args.shard_index + 1}/{args.shard_count}: {sum(map(len, selected))} of {len(names)} test(s) "
        f"in {len(selected)} process(es), ready after {time.monotonic() - started:.1f}s",
        flush=True,
    )
    if not selected:
        print("No tests assigned to this shard; nothing to run.")
        return 0

    failed, broken = [], 0
    with concurrent.futures.ThreadPoolExecutor(max_workers=len(selected)) as executor:
        futures = {
            executor.submit(run_tests, binary, directory, import_path, group, env=process_env(f"run-{index}")): group
            for index, group in enumerate(selected)
        }
        for future in concurrent.futures.as_completed(futures):
            returncode, events, output, seconds = future.result()
            print(output, end="")
            print(f"{len(futures[future])} test(s) finished in {seconds:.1f}s, exit {returncode}", flush=True)
            if returncode:
                names = failed_top_level_tests(events)
                failed += names
                if not names or has_package_failure(events, names):
                    broken = returncode
    if broken:
        print("ERROR: package-level failure or no named failed test; not retrying.", file=sys.stderr)
        return broken
    if failed:
        failed.sort()
        print(f"Retrying {len(failed)} failed test(s) once: {summarize(failed)}")
        returncode, _, output, _ = run_tests(binary, directory, import_path, failed, env=process_env("retry"))
        print(output, end="")
        if returncode:
            print("ERROR: failed test(s) still fail after one retry.", file=sys.stderr)
            return returncode
        warning(f"{args.package}: {summarize(failed)}")
    print(f"Shard completed in {time.monotonic() - started:.1f}s")
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--package", default="./internal/duomu")
    parser.add_argument("--shard-index", type=int, default=0, help="zero-based shard index")
    parser.add_argument("--shard-count", type=positive_int, default=1)
    parser.add_argument("--procs", type=positive_int, default=1, help="test processes to run at once in this shard")
    parser.add_argument("--allow-empty", action="store_true", help="succeed when a package has no tests")
    args = parser.parse_args(argv)
    if not 0 <= args.shard_index < args.shard_count:
        parser.error("--shard-index must be in [0, --shard-count)")

    started = time.monotonic()
    try:
        with tempfile.TemporaryDirectory(prefix="duomu-test-home-") as scratch:
            return run_shard(args, Path(scratch), started)
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"ERROR: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
