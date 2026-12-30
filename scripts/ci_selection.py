#!/usr/bin/env python3
"""Read what the plan job of this run selected, waiting for it if necessary.

Test shards may start beside the plan and prepare their computer meanwhile. The
plan alone decides what runs. When its answer does not arrive in time the shard
runs everything, so a slow or broken plan costs time and never skips a test.
Each attempt of a run has its own answer. An earlier one counts only when the plan
was not run again, as when only failed jobs are.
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
from go_test_shards import positive_int

ARTIFACT = "go-selection-"  # followed by the attempt that made it
PLAN_JOB = "plan"
SELECTION_FILE = "selected.json"
PARTS = ("internal_duomu", "frontend")
POLL_SECONDS = 4
LOOKUP_ERRORS = (OSError, KeyError, TypeError, ValueError, StopIteration, subprocess.SubprocessError)


def api(path):
    return json.loads(ci_reuse.gh("api", path))


def kept_answer(repo, run_id, attempt):
    """The attempt whose answer still holds because this one did not run the plan again."""
    run = f"repos/{repo}/actions/runs/{run_id}"
    jobs = api(f"{run}/attempts/{attempt}/jobs?per_page=100")["jobs"]
    plan = next(job for job in jobs if job["name"] == PLAN_JOB)
    # GitHub lists a job it did not run again under the new attempt too. Only its
    # times, all in the same UTC format, tell that it is an old one.
    if plan["conclusion"] != "success" or plan["completed_at"] >= api(f"{run}/attempts/{attempt}")["run_started_at"]:
        raise ValueError("the plan of this attempt has not answered")
    names = [artifact["name"] for artifact in api(f"{run}/artifacts?per_page=100")["artifacts"]]
    return max(int(name.removeprefix(ARTIFACT)) for name in names if name.startswith(ARTIFACT))


def read(repo, run_id, attempt, part):
    """(base, selected) as the plan of this attempt answered. Raises while there is no answer."""
    try:
        return download(repo, run_id, attempt, part)
    except LOOKUP_ERRORS:
        if attempt == 1:
            raise
    return download(repo, run_id, kept_answer(repo, run_id, attempt), part)


def download(repo, run_id, attempt, part):
    with tempfile.TemporaryDirectory(prefix="duomu-selection-") as directory:
        ci_reuse.gh("run", "download", str(run_id), "--repo", repo, "--name", f"{ARTIFACT}{attempt}", "--dir", directory)
        selection = json.loads((Path(directory) / SELECTION_FILE).read_text(encoding="utf-8"))
    base, selected = selection["base"], selection[part]
    if type(base) is not str or type(selected) is not bool:
        raise ValueError(f"unexpected selection: {selection}")
    return base, selected


def wait(repo, run_id, attempt, part, wait_seconds):
    deadline = time.monotonic() + wait_seconds
    while True:
        try:
            return read(repo, run_id, attempt, part)
        except LOOKUP_ERRORS as error:
            if time.monotonic() >= deadline:
                print(f"::warning::The plan did not arrive, running every test: {error}", file=sys.stderr)
                return "", True
        time.sleep(POLL_SECONDS)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--run-id", required=True, type=int, help="the current workflow run")
    parser.add_argument("--attempt", required=True, type=positive_int, help="which attempt of that run this is")
    parser.add_argument("--part", required=True, choices=PARTS, help="the checks this job runs")
    parser.add_argument("--wait-seconds", type=int, default=60, help="how long the plan may take from now")
    args = parser.parse_args(argv)
    base, selected = wait(args.repo, args.run_id, args.attempt, args.part, args.wait_seconds)
    print(f"base={base}\nselected={str(selected).lower()}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
