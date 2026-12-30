#!/usr/bin/env python3
"""Read what the plan job of this run selected, waiting for it if necessary.

Test shards may start beside the plan and prepare their computer meanwhile. The
plan alone decides what runs. When its answer does not arrive in time the shard
runs everything, so a slow or broken plan costs time and never skips a test.
Prints step outputs: base, the revision to compare with, and selected.
"""

import argparse
import json
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import ci_reuse

ARTIFACT = "go-selection"
SELECTION_FILE = "selected.json"
PARTS = ("internal_duomu", "frontend")
POLL_SECONDS = 4
LOOKUP_ERRORS = (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError)


def read(repo, run_id, part):
    """(base, selected) from the plan's artifact. Raises while there is none."""
    with tempfile.TemporaryDirectory(prefix="duomu-selection-") as directory:
        ci_reuse.gh("run", "download", str(run_id), "--repo", repo, "--name", ARTIFACT, "--dir", directory)
        selection = json.loads((Path(directory) / SELECTION_FILE).read_text(encoding="utf-8"))
    base, selected = selection["base"], selection[part]
    if type(base) is not str or type(selected) is not bool:
        raise ValueError(f"unexpected selection: {selection}")
    return base, selected


def wait(repo, run_id, part, wait_seconds):
    deadline = time.monotonic() + wait_seconds
    while True:
        try:
            return read(repo, run_id, part)
        except LOOKUP_ERRORS as error:
            if time.monotonic() >= deadline:
                print(f"::warning::The plan did not arrive, running every test: {error}", file=sys.stderr)
                return "", True
        time.sleep(POLL_SECONDS)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--run-id", required=True, type=int, help="the current workflow run")
    parser.add_argument("--part", required=True, choices=PARTS, help="the checks this job runs")
    parser.add_argument("--wait-seconds", type=int, default=60, help="how long the plan may take from now")
    args = parser.parse_args(argv)
    base, selected = wait(args.repo, args.run_id, args.part, args.wait_seconds)
    print(f"base={base}\nselected={str(selected).lower()}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
