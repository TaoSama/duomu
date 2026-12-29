#!/usr/bin/env python3
"""Run a deterministic shard of Go tests and retry only failed tests once."""

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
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


def shard_for(name, shard_count):
    digest = hashlib.sha256(name.encode("utf-8")).digest()
    return int.from_bytes(digest[:8], "big") % shard_count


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


def list_tests(package, *, env=None):
    command = ["go", "test", package, "-list", "."]
    print("+ " + " ".join(command), flush=True)
    result = subprocess.run(
        command, cwd=ROOT, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE
    )
    if result.returncode:
        if result.stdout:
            print(result.stdout, end="")
        if result.stderr:
            print(result.stderr, end="", file=sys.stderr)
        raise subprocess.CalledProcessError(result.returncode, command)
    return parse_test_list(result.stdout)


def run_go_test(package, names, *, env=None):
    command = [
        "go",
        "test",
        "-json",
        package,
        "-run",
        test_pattern(names),
        "-count=1",
    ]
    print(f"+ go test {package}: {len(names)} selected test(s)", flush=True)
    process = subprocess.Popen(
        command,
        cwd=ROOT,
        env=env,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        bufsize=1,
    )
    events = []
    for line in process.stdout:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            print(line, end="")
            continue
        events.append(event)
        if event.get("Action") == "output":
            print(event.get("Output", ""), end="")
    return process.wait(), events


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


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--package", default="./internal/duomu")
    parser.add_argument("--shard-index", type=int, default=0, help="zero-based shard index")
    parser.add_argument("--shard-count", type=positive_int, default=1)
    parser.add_argument("--allow-empty", action="store_true", help="succeed when a package has no tests")
    args = parser.parse_args(argv)
    if not 0 <= args.shard_index < args.shard_count:
        parser.error("--shard-index must be in [0, --shard-count)")

    started = time.monotonic()
    try:
        with tempfile.TemporaryDirectory(prefix="duomu-test-home-") as temp_home:
            env = isolated_test_env(temp_home=temp_home)
            names = list_tests(args.package, env=env)
            if not names:
                if not args.allow_empty:
                    raise RuntimeError(f"no Go tests, examples, or fuzz targets found in {args.package}")
                print(f"No tests found in {args.package}; nothing to run.")
                return 0
            selected = [
                name
                for name in names
                if shard_for(name, args.shard_count) == args.shard_index
            ]
            print(
                f"Shard {args.shard_index + 1}/{args.shard_count}: "
                f"{len(selected)} of {len(names)} test(s)",
                flush=True,
            )
            if not selected:
                print("No tests assigned to this shard; nothing to run.")
                return 0

            returncode, events = run_go_test(args.package, selected, env=env)
            if returncode:
                failed = failed_top_level_tests(events)
                if not failed or has_package_failure(events, failed):
                    print(
                        "ERROR: package-level failure or no named failed test; not retrying.",
                        file=sys.stderr,
                    )
                    return returncode
                print(f"Retrying {len(failed)} failed test(s) once: {summarize(failed)}")
                retrycode, _ = run_go_test(args.package, failed, env=env)
                if retrycode:
                    print("ERROR: failed test(s) still fail after one retry.", file=sys.stderr)
                    return retrycode
                warning(f"{args.package}: {summarize(failed)}")
    except (OSError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"ERROR: {error}", file=sys.stderr)
        return 1

    print(f"Shard completed in {time.monotonic() - started:.1f}s")
    return 0


if __name__ == "__main__":
    sys.exit(main())
