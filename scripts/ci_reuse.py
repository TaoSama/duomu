#!/usr/bin/env python3
"""Find an earlier green Go workflow run for exactly the same source tree.

A run uploads what it selected as an artifact named after the Git tree. A
later push with that tree reuses the result only when the earlier run succeeded
as a whole and had selected every check this push needs. Any difference, missing
record or API error means the checks run again.
"""

import argparse
import json
import subprocess
import sys
import tempfile
from pathlib import Path

WORKFLOW_PATH = ".github/workflows/go.yml"
PLAN_FILE = "selected.json"


def artifact_name(tree):
    return f"go-plan-{tree}"


def covers(earlier, needed):
    """Every check selected by needed was also selected by earlier."""
    return (
        all(earlier[part] or not needed[part] for part in ("build", "internal_duomu", "frontend", "larkx"))
        and set(needed["go_packages"]) <= set(earlier["go_packages"])
    )


def green_push(run, repo, path):
    """A push to this repository, not a fork, passed the workflow at path as a whole."""
    return (
        run["path"] == path
        and run["event"] == "push"
        and run["status"] == "completed"
        and run["conclusion"] == "success"
        and run["head_repository"]["full_name"] == repo
    )


def trusted_run(run, tree, repo):
    return green_push(run, repo, WORKFLOW_PATH) and run["head_commit"]["tree_id"] == tree


def gh(*args):
    return subprocess.run(["gh", *args], check=True, text=True, stdout=subprocess.PIPE, timeout=30).stdout


def find(repo, tree, needed):
    name = artifact_name(tree)
    listed = json.loads(gh("api", f"repos/{repo}/actions/artifacts?name={name}&per_page=20"))
    for artifact in listed["artifacts"]:
        if artifact["expired"]:
            continue
        run = json.loads(gh("api", f"repos/{repo}/actions/runs/{artifact['workflow_run']['id']}"))
        if not trusted_run(run, tree, repo):
            continue
        with tempfile.TemporaryDirectory(prefix="duomu-green-plan-") as directory:
            gh("run", "download", str(run["id"]), "--repo", repo, "--name", name, "--dir", directory)
            earlier = json.loads((Path(directory) / PLAN_FILE).read_text(encoding="utf-8"))
        if covers(earlier, needed):
            return run["html_url"]
    return ""


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="owner/name")
    parser.add_argument("--tree", required=True, help="full Git tree SHA being checked")
    parser.add_argument("--plan", required=True, type=Path, help="plan JSON from scripts/check.py --plan")
    args = parser.parse_args(argv)
    needed = json.loads(args.plan.read_text(encoding="utf-8"))
    try:
        url = find(args.repo, args.tree, needed)
    except (OSError, KeyError, TypeError, json.JSONDecodeError, subprocess.SubprocessError) as error:
        print(f"::warning::Could not look up earlier results, running the checks: {error}", file=sys.stderr)
        return 0
    if url:
        print(url)
    return 0


if __name__ == "__main__":
    sys.exit(main())
