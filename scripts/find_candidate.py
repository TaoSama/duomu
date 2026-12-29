#!/usr/bin/env python3
"""Find the unsigned release candidate a green Go run built for one commit.

Prints the workflow run ID and the artifact ID, or nothing. Publishing signs
what it downloads, so only a finished, green push run of the Go workflow for the
same commit counts, on main, release or a ship/ branch. A run holding two
candidates of the same name is refused because nothing tells which one its
checks belong to.
"""

import argparse
import json
import subprocess
import sys
from collections import defaultdict

import ci_reuse

BRANCHES = ("main", "release")
# Integration branches whose commit is about to become main. go.yml builds a
# candidate for the same branches.
SHIP_PREFIX = "ship/"
PAGE_SIZE = 100


def artifact_name(version, revision):
    return f"unsigned-candidate-{version}-{revision}"


def trusted_run(run, revision, repo):
    return (
        ci_reuse.green_push_run(run, "go", repo)
        and (run["head_branch"] in BRANCHES or run["head_branch"].startswith(SHIP_PREFIX))
        and run["head_sha"] == revision
    )


def find(repo, version, revision, own_run=None):
    """Return (run ID, artifact ID) of the newest usable candidate, or None.

    own_run is the run asking. It is still going, but what it built in an
    earlier attempt must not be built a second time.
    """
    name = artifact_name(version, revision)
    listed = json.loads(ci_reuse.gh("api", f"repos/{repo}/actions/artifacts?name={name}&per_page={PAGE_SIZE}"))
    if listed["total_count"] > len(listed["artifacts"]):
        raise ValueError(f"more than {PAGE_SIZE} artifacts are named {name}")
    by_run = defaultdict(list)
    for artifact in listed["artifacts"]:
        if artifact["name"] == name and not artifact["expired"]:
            by_run[artifact["workflow_run"]["id"]].append(artifact["id"])
    for run_id in sorted(by_run, reverse=True):
        artifacts = by_run[run_id]
        if run_id == own_run:
            return run_id, artifacts[0]
        if len(artifacts) > 1:
            print(f"::warning::Run {run_id} holds {len(artifacts)} artifacts named {name}, ignoring it", file=sys.stderr)
            continue
        if trusted_run(json.loads(ci_reuse.gh("api", f"repos/{repo}/actions/runs/{run_id}")), revision, repo):
            return run_id, artifacts[0]
    return None


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--version", required=True, help="release version the candidate was built for")
    parser.add_argument("--revision", required=True, help="full commit SHA the candidate was built from")
    parser.add_argument("--own-run", type=int, help="ID of the current run, whose own candidate also counts")
    args = parser.parse_args(argv)
    try:
        found = find(args.repo, args.version, args.revision, args.own_run)
    except (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError) as error:
        print(f"::warning::Could not look up the candidate, building it again: {error}", file=sys.stderr)
        return 0
    if found:
        print(*found)
    return 0


if __name__ == "__main__":
    sys.exit(main())
