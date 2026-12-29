#!/usr/bin/env python3
"""Decide whether the tip of the release branch may be published.

Checks do not run again on the release branch, so a green run there proves
nothing. The commit must be on main, must not go back behind the last release,
and must have passed every check on main. Prints "ready" when it may be
published, nothing when a newer release tip replaced it, and fails otherwise.
"""

import argparse
import json
import re
import subprocess
import sys
import time

DATE_TAG = re.compile(r"v\d{4}\.\d{4}\.[1-9]\d*")
# A push that touches nothing a workflow covers starts no run of it.
CHECKS = (("go.yml", True), ("web-e2e.yml", False))
POLL_SECONDS = 15


class Refused(RuntimeError):
    pass


def output(*command):
    return subprocess.run(command, check=True, text=True, stdout=subprocess.PIPE, timeout=120).stdout.strip()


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


def check_state(repo, workflow, revision):
    runs = json.loads(output(
        "gh", "api",
        f"repos/{repo}/actions/workflows/{workflow}/runs?head_sha={revision}&branch=main&event=push&per_page=1",
    ))["workflow_runs"]
    if not runs:
        return "none", ""
    run = runs[0]
    return (run["conclusion"] if run["status"] == "completed" else "running"), run["html_url"]


def require_green(repo, revision, wait_seconds):
    deadline = time.monotonic() + wait_seconds
    for workflow, required in CHECKS:
        while True:
            state, url = check_state(repo, workflow, revision)
            if state == "success" or (state == "none" and not required):
                print(f"{workflow}: {state} {url}", file=sys.stderr)
                break
            if state != "running":
                raise Refused(f"{workflow} on main is {state} for {revision}: {url or 'no run found'}")
            if time.monotonic() > deadline:
                raise Refused(f"{workflow} on main did not finish in time: {url}")
            time.sleep(POLL_SECONDS)


def decide(repo, revision, wait_seconds):
    output("git", "fetch", "--quiet", "--tags", "origin",
           "+refs/heads/main:refs/remotes/origin/main", "+refs/heads/release:refs/remotes/origin/release")
    if output("git", "rev-parse", "origin/release") != revision:
        print("The release branch moved on. Its new tip has its own run.", file=sys.stderr)
        return False
    if not is_ancestor(revision, "origin/main"):
        raise Refused(f"{revision} is not on main")
    tag = last_release()
    if tag and not is_ancestor(f"{tag}^{{commit}}", revision):
        raise Refused(f"{revision} does not contain the last release {tag}")
    require_green(repo, revision, wait_seconds)
    return True


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--revision", required=True, help="full commit SHA of the release tip")
    parser.add_argument("--wait-seconds", type=int, default=900, help="how long running checks may take")
    args = parser.parse_args(argv)
    try:
        if decide(args.repo, args.revision, args.wait_seconds):
            print("ready")
    except Refused as error:
        print(f"::error::Not published: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
