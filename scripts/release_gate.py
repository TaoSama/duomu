#!/usr/bin/env python3
"""Decide whether the tip of the release branch may be published.

Checks do not run again on the release branch, so a green run there proves
nothing. The commit must be on main, must not go back behind the last release,
and must have passed every check, on main or, where a check is the same on every
branch, as the very same commit on the branch it was merged from. Prints "ready" when it may be
published, nothing when a newer release tip replaced it, and fails otherwise.

Run this from a checkout of main, never from the revision it judges.
"""

import argparse
import json
import re
import subprocess
import sys
import time
from pathlib import Path

from ci_reuse import green_push
from ci_runs import main_runs, newest, output

DATE_TAG = re.compile(r"v\d{4}\.\d{4}\.[1-9]\d*")
# Each workflow, and whether only changes to certain paths start it. Such a
# workflow always runs in full. What go.yml checks depends on the branch, so only
# its main run counts; that one reuses a branch's results itself, by source tree.
CHECKS = (("go.yml", False), ("web-e2e.yml", True))
POLL_SECONDS = 15


class Refused(RuntimeError):
    pass


def is_ancestor(older, newer):
    result = subprocess.run(["git", "merge-base", "--is-ancestor", older, newer], timeout=60)
    if result.returncode > 1:
        result.check_returncode()
    return result.returncode == 0


def version_key(tag):
    return tuple(int(part) for part in tag[1:].split("."))


def last_release():
    tags = [tag for tag in output("git", "tag", "--list", "v*").splitlines() if DATE_TAG.fullmatch(tag)]
    return max(tags, key=version_key, default="")


def covered_paths(workflow):
    """The paths whose changes start this workflow on a push, from its one-line filter."""
    text = Path(__file__).resolve().parent.parent.joinpath(".github/workflows", workflow).read_text(encoding="utf-8")
    return re.findall(r"'([^']+)'", re.search(r"^    paths: \[(.+)\]$", text, re.MULTILINE).group(1))


def branch_pass(repo, workflow, commit):
    """The URL of a green push run of exactly this commit on another branch, or "".

    The same commit has the same workflow file and the same tests, so a branch that
    changed either cannot vouch for a main that did not. A merge commit is new.
    Any doubt leaves the answer to main's own run: a run elsewhere that is not
    green, whichever started first since either may be a re-run, or a main run that
    was retried or has already ended.
    """
    listed = json.loads(output(
        "gh", "api", f"repos/{repo}/actions/workflows/{workflow}/runs?head_sha={commit}&per_page=100",
    ))
    runs = listed["workflow_runs"]
    if listed["total_count"] > len(runs):
        return ""
    passed = ""
    for run in runs:
        if run["head_branch"] == "main" and run["event"] == "push":
            if run["run_attempt"] > 1 or run["status"] == "completed":
                return ""
        elif run["status"] != "completed" or run["conclusion"] != "success":
            return ""
        elif run["head_sha"] == commit and green_push(run, repo, f".github/workflows/{workflow}"):
            passed = passed or run["html_url"]
    return passed


def check_state(repo, workflow, filtered, revision):
    """The state of the run that proves revision, and its URL or the reason."""
    runs = main_runs(repo, workflow)
    if not filtered:
        return runs.get(revision, ("missing", "no run found"))
    # Every run checks the whole tree, and only a change to these paths starts one.
    # So the newest run speaks for revision when nothing it covers changed since.
    commit = newest(revision, runs)
    paths = [f":(glob){path}" for path in covered_paths(workflow)]
    state, detail = runs.get(commit, ("missing", ""))
    if not commit or output("git", "diff", "--name-only", commit, revision, "--", *paths):
        commit, state, detail = revision, "missing", "no run covers the latest changes"
    # A main run that failed or was cancelled still stands in the way.
    if state in ("running", "missing"):
        try:
            passed = branch_pass(repo, workflow, commit)
        except (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError) as error:
            print(f"::warning::Could not look up runs on other branches, relying on main: {error}", file=sys.stderr)
            passed = ""
        if passed:
            return "success", passed
    return state, detail


def release_tip():
    return output("git", "ls-remote", "origin", "refs/heads/release").split("\t")[0]


def green(repo, revision, wait_seconds):
    """False when a newer release tip arrived while checks were running."""
    deadline = time.monotonic() + wait_seconds
    for workflow, filtered in CHECKS:
        while True:
            if release_tip() != revision:
                return False
            state, detail = check_state(repo, workflow, filtered, revision)
            if state == "success":
                print(f"{workflow}: {state} {detail}", file=sys.stderr)
                break
            if state != "running":
                raise Refused(f"{workflow} is {state} for {revision}: {detail}")
            if time.monotonic() > deadline:
                raise Refused(f"{workflow} did not finish in time: {detail}")
            time.sleep(POLL_SECONDS)
    return True


def decide(repo, revision, wait_seconds):
    output("git", "fetch", "--quiet", "--tags", "origin",
           "+refs/heads/main:refs/remotes/origin/main", "+refs/heads/release:refs/remotes/origin/release")
    if release_tip() != revision:
        return False
    if not is_ancestor(revision, "origin/main"):
        raise Refused(f"{revision} is not on main")
    tag = last_release()
    if tag and not is_ancestor(f"{tag}^{{commit}}", revision):
        raise Refused(f"{revision} does not contain the last release {tag}")
    return green(repo, revision, wait_seconds)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--revision", required=True, help="full commit SHA of the release tip")
    parser.add_argument("--wait-seconds", type=int, default=900, help="how long running checks may take")
    args = parser.parse_args(argv)
    try:
        if decide(args.repo, args.revision, args.wait_seconds):
            print("ready")
        else:
            print("The release branch moved on. Its new tip has its own run.", file=sys.stderr)
    except Refused as error:
        print(f"::error::Not published: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
