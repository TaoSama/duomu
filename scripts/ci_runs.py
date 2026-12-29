#!/usr/bin/env python3
"""Print the newest earlier main commit that passed every check.

Checks on main cover everything that changed since that commit, not only the
last push. So a green run proves the whole commit, even when an earlier push
failed or is still running. Prints nothing when no such commit is found, and the
caller then checks everything.
"""

import argparse
import json
import subprocess
import sys


def output(*command):
    return subprocess.run(command, check=True, text=True, stdout=subprocess.PIPE, timeout=120).stdout.strip()


def main_runs(repo, workflow):
    """The newest pushes to main that started this workflow: commit -> (state, URL)."""
    runs = json.loads(output(
        "gh", "api", f"repos/{repo}/actions/workflows/{workflow}/runs?branch=main&event=push&per_page=100",
    ))["workflow_runs"]
    states = {}
    for run in runs:  # newest first
        state = run["conclusion"] if run["status"] == "completed" else "running"
        states.setdefault(run["head_sha"], (state, run["html_url"]))
    return states


def newest(revision, commits):
    """The newest of commits that revision contains, itself included, or ""."""
    history = output("git", "rev-list", "--topo-order", revision).splitlines()
    return next((commit for commit in history if commit in commits), "")


def proven_base(repo, revision):
    green = {commit for commit, (state, _) in main_runs(repo, "go.yml").items() if state == "success"}
    return newest(revision, green - {revision})


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--revision", required=True, help="full SHA of the main commit to check")
    args = parser.parse_args(argv)
    try:
        print(proven_base(args.repo, args.revision))
    except (OSError, KeyError, ValueError, subprocess.SubprocessError) as error:
        print(f"::warning::Could not look up earlier results, checking everything: {error}", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
