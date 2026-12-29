#!/usr/bin/env python3
"""Decide whether the tip of the release branch may be published.

Checks do not run again on the release branch, so a green run there proves
nothing. The commit must be on main, must not go back behind the last release,
and must have passed every check on main. Prints "ready" when it may be
published, nothing when a newer release tip replaced it, and fails otherwise.

Run this from a checkout of main, never from the revision it judges.
"""

import argparse
import re
import subprocess
import sys
import time
from pathlib import Path

from ci_runs import main_runs, newest, output

DATE_TAG = re.compile(r"v\d{4}\.\d{4}\.[1-9]\d*")
# Each workflow, and whether only changes to certain paths start it.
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


def check_state(repo, workflow, filtered, revision):
    """The state of the main run that proves revision, and its URL or the reason."""
    runs = main_runs(repo, workflow)
    if not filtered:
        return runs.get(revision, ("missing", "no run found"))
    # Every run checks the whole tree, and only a change to these paths starts one.
    # So the newest run speaks for revision when nothing it covers changed since.
    commit = newest(revision, runs)
    paths = [f":(glob){path}" for path in covered_paths(workflow)]
    if not commit or output("git", "diff", "--name-only", commit, revision, "--", *paths):
        return "missing", "no run covers the latest changes"
    return runs[commit]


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
                raise Refused(f"{workflow} on main is {state} for {revision}: {detail}")
            if time.monotonic() > deadline:
                raise Refused(f"{workflow} on main did not finish in time: {detail}")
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
