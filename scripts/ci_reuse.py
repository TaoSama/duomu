#!/usr/bin/env python3
"""Find an earlier green run of a workflow for exactly the same source tree.

A green run uploads its plan as an artifact named after the Git tree. A workflow
without a plan has one fixed set of checks and records an empty one. A later
push with that tree reuses the result only when the earlier run succeeded as a
whole and had selected every check this push needs. Any difference, missing
record or API error means the checks run again.
"""

import argparse
import json
import subprocess
import sys
import tempfile
from pathlib import Path

WORKFLOWS = {"go": ".github/workflows/go.yml", "web": ".github/workflows/web-e2e.yml"}
PLAN_FILE = "plan.json"


def artifact_name(workflow, tree):
    return f"{workflow}-green-{tree}"


def covers(earlier, needed):
    """Every check selected by needed was also selected by earlier."""
    if not needed:
        return True
    return (
        all(earlier[part] or not needed[part] for part in ("build", "internal_duomu", "frontend"))
        and set(needed["go_packages"]) <= set(earlier["go_packages"])
    )


def green_push_run(run, workflow, repo):
    """A finished, successful run of this repository's workflow for its own push."""
    return (
        run["path"] == WORKFLOWS[workflow]
        and run["event"] == "push"
        and run["status"] == "completed"
        and run["conclusion"] == "success"
        and run["head_repository"]["full_name"] == repo
    )


def gh(*args):
    return subprocess.run(["gh", *args], check=True, text=True, stdout=subprocess.PIPE, timeout=30).stdout


def find(repo, workflow, tree, needed):
    name = artifact_name(workflow, tree)
    listed = json.loads(gh("api", f"repos/{repo}/actions/artifacts?name={name}&per_page=20"))
    for artifact in listed["artifacts"]:
        if artifact["expired"]:
            continue
        run = json.loads(gh("api", f"repos/{repo}/actions/runs/{artifact['workflow_run']['id']}"))
        if not green_push_run(run, workflow, repo) or run["head_commit"]["tree_id"] != tree:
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
    parser.add_argument("--workflow", required=True, choices=sorted(WORKFLOWS))
    parser.add_argument("--tree", required=True, help="full Git tree SHA being checked")
    parser.add_argument("--plan", type=Path, help="plan JSON from scripts/check.py --plan")
    args = parser.parse_args(argv)
    needed = json.loads(args.plan.read_text(encoding="utf-8")) if args.plan else {}
    try:
        url = find(args.repo, args.workflow, args.tree, needed)
    except (OSError, KeyError, TypeError, json.JSONDecodeError, subprocess.SubprocessError) as error:
        print(f"::warning::Could not look up earlier results, running the checks: {error}", file=sys.stderr)
        return 0
    if url:
        print(url)
    return 0


if __name__ == "__main__":
    sys.exit(main())
