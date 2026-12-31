import contextlib
import io
import json
import os
import re
import subprocess
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest import mock

import check
import ci_reuse
import ci_selection
import find_candidate

WORKFLOW = (check.ROOT / ".github/workflows/go.yml").read_text(encoding="utf-8")


def job(name):
    return re.search(rf"^  {name}:\n(.*?)(?=^  \S|\Z)", WORKFLOW, re.M | re.S).group(1)


class SelectionTests(unittest.TestCase):
    """What a shard that started beside the plan does with its answer."""

    def outputs(self, answers, wait_seconds=60, attempt=1, lookup=None):
        """Outputs, warnings and seconds waited when each lookup gets the next answer,
        or the one lookup(arguments, seconds) returns."""
        clock = [0]

        def gh(*args):
            if lookup:
                found = lookup(args, clock[0])
                if args[0] == "api":
                    return json.dumps(found)
                answers[:] = [found]
            answer = answers.pop(0) if len(answers) > 1 else answers[0]
            if isinstance(answer, Exception):
                raise answer
            self.assertEqual(args[:5], ("run", "download", "7", "--repo", "example/project"))
            Path(args[args.index("--dir") + 1], ci_selection.SELECTION_FILE).write_text(json.dumps(answer))
            return ""

        output, errors = io.StringIO(), io.StringIO()
        with (
            mock.patch.object(ci_selection.ci_reuse, "gh", side_effect=gh),
            mock.patch.object(ci_selection.time, "monotonic", side_effect=lambda: clock[0]),
            mock.patch.object(ci_selection.time, "sleep", side_effect=lambda seconds: clock.__setitem__(0, clock[0] + seconds)),
            contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors),
        ):
            self.assertEqual(ci_selection.main([
                "--repo", "example/project", "--run-id", "7", "--attempt", str(attempt), "--part", "frontend", "--wait-seconds", str(wait_seconds),
            ]), 0)
        return output.getvalue(), errors.getvalue(), clock[0]

    MISSING = subprocess.CalledProcessError(1, "gh")

    def test_the_answer_of_the_plan_is_passed_on(self):
        for selected in (True, False):
            with self.subTest(selected):
                answer = {"base": "abc", "frontend": selected, "internal_duomu": not selected}
                self.assertEqual(self.outputs([answer]), (f"base=abc\nselected={str(selected).lower()}\n", "", 0))

    def test_a_shard_that_is_ready_first_waits_for_the_plan(self):
        answer = {"base": "abc", "frontend": False}
        output, errors, waited = self.outputs([self.MISSING, self.MISSING, answer])
        self.assertEqual((output, errors), ("base=abc\nselected=false\n", ""))
        self.assertEqual(waited, 2 * ci_selection.POLL_SECONDS)

    def test_without_a_usable_answer_everything_runs(self):
        for answer in (
            self.MISSING, subprocess.TimeoutExpired("gh", 30), {}, [],
            {"base": "abc"}, {"base": None, "frontend": False}, {"base": "abc", "frontend": "false"},
        ):
            with self.subTest(answer):
                output, errors, waited = self.outputs([answer], wait_seconds=20)
                self.assertEqual(output, "base=\nselected=true\n")
                self.assertIn("running every test", errors)
                self.assertLess(waited, 20 + ci_selection.POLL_SECONDS)

    # What the plan of the first attempt left behind, and the later answer.
    OLD = {"base": "old", "frontend": False}
    NEW = {"base": "new", "frontend": True}
    RESTARTED = "2026-12-30T09:00:00Z"

    def repeated(self, plan, artifacts, attempt=2):
        """outputs() in a later attempt. plan(seconds) is that attempt's plan job, and
        artifacts maps an attempt to its answer and the second it appears."""
        def lookup(args, seconds):
            present = {number: answer for number, (answer, at) in artifacts.items() if seconds >= at}
            if args[0] == "run":
                self.assertIn("--name", args)
                number = int(args[args.index("--name") + 1].removeprefix(ci_selection.ARTIFACT))
                return present.get(number, self.MISSING)
            path = args[1].removeprefix("repos/example/project/actions/runs/7/")
            return {
                f"attempts/{attempt}/jobs?per_page=100": {"jobs": [{"name": "browser (0)"}, *plan(seconds)]},
                f"attempts/{attempt}": {"run_started_at": self.RESTARTED},
                "artifacts?per_page=100": {"artifacts": [{"name": "go-plan-abc"}] + [
                    {"name": f"{ci_selection.ARTIFACT}{number}"} for number in present
                ]},
            }[path]

        return self.outputs([None], attempt=attempt, lookup=lookup)

    @staticmethod
    def plan_job(conclusion, completed_at):
        # GitHub gives a job it kept from an earlier attempt the new number as well.
        return [{"name": ci_selection.PLAN_JOB, "run_attempt": 2, "conclusion": conclusion, "completed_at": completed_at}]

    def test_a_repeated_run_never_takes_the_answer_of_an_earlier_attempt(self):
        for name, plan in (
            ("waiting", lambda seconds: self.plan_job(None, None)),
            ("not listed yet", lambda seconds: []),
            # Its answer can show up a little later than its result.
            ("finished", lambda seconds: self.plan_job("success", "2026-12-30T09:00:20Z")),
        ):
            with self.subTest(name):
                output, errors, waited = self.repeated(plan, {1: (self.OLD, 0), 2: (self.NEW, 10)})
                self.assertEqual((output, errors), ("base=new\nselected=true\n", ""))
                self.assertGreaterEqual(waited, 10)
                output, errors, _ = self.repeated(plan, {1: (self.OLD, 0)})
                self.assertEqual(output, "base=\nselected=true\n")
                self.assertIn("running every test", errors)

    def test_repeating_only_failed_jobs_keeps_the_newest_answer_without_waiting(self):
        kept = lambda seconds: self.plan_job("success", "2026-12-30T08:51:07Z")
        self.assertEqual(self.repeated(kept, {1: (self.NEW, 0)}), ("base=new\nselected=true\n", "", 0))
        self.assertEqual(
            self.repeated(kept, {1: (self.OLD, 0), 2: (self.NEW, 0)}, attempt=3), ("base=new\nselected=true\n", "", 0),
        )


class WorkflowTests(unittest.TestCase):
    # Nothing checks at run time that a selected job ran: GitHub counts a skipped one as
    # passed. So every condition is listed here, and none may be added without a look at
    # whether a selected check could be skipped by it.
    CONDITIONS = {
        "plan": ["if: github.event_name == 'push' && github.ref_name != 'release'"],
        # Only prepares a release. It checks nothing, so it alone may fail.
        "candidate": [
            "if: github.event_name == 'push' && vars.DUOMU_CI_RELEASE_ENABLED == 'true' && "
            "(github.ref_name == github.event.repository.default_branch || github.ref_name == 'release' || startsWith(github.ref_name, 'ship/'))",
            "continue-on-error: true",
            *["if: steps.version.outputs.value != ''"] * 3,
        ],
        "build": [
            "needs: plan", "if: needs.plan.outputs.build == 'true'",
            "if: ${{ !cancelled() && needs.plan.outputs.frontend == 'true' }}",
            "if: ${{ !cancelled() && needs.plan.outputs.go_other == 'true' }}",
        ],
        "internal-duomu": [
            "if: &beside-plan github.ref_name != github.event.repository.default_branch && github.ref_name != 'release'",
            "if: steps.selection.outputs.selected == 'true'",
        ],
        "internal-duomu-main": [
            "needs: plan",
            "if: github.ref_name == github.event.repository.default_branch && needs.plan.outputs.internal_duomu == 'true'",
        ],
        "browser": ["if: *beside-plan", "if: steps.selection.outputs.selected == 'true'"],
        "browser-main": [
            "needs: plan",
            "if: github.ref_name == github.event.repository.default_branch && needs.plan.outputs.frontend == 'true'",
        ],
        "larkx": ["needs: plan", "if: needs.plan.outputs.larkx == 'true'"],
    }

    @staticmethod
    def conditions(workflow):
        """Every line of each job that decides whether it, or a step of it, runs and counts."""
        jobs = re.split(r"^  ([\w-]+):\n", workflow.split("\njobs:\n")[1], flags=re.M)[1:]
        line = re.compile(r"^( *)(?:- )?((?:needs|if|continue-on-error):.*\n(?:\1 +(?! |[\w-]+:\s).*\n)*)", re.M)
        return {
            name: [" ".join(found.replace(">-", "").split()) for _, found in line.findall(body)]
            for name, body in zip(jobs[::2], jobs[1::2])
        }

    def test_no_condition_can_skip_a_selected_check(self):
        self.assertEqual(self.conditions(WORKFLOW), self.CONDITIONS)

    def test_a_changed_condition_is_noticed(self):
        for name, before, after in (
            ("narrower job", "if: needs.plan.outputs.larkx == 'true'", "if: needs.plan.outputs.larkx == 'true' && github.event_name == 'push'"),
            ("wrong part", "if: needs.plan.outputs.build == 'true'", "if: needs.plan.outputs.larkx == 'true'"),
            ("waits for a job that may be skipped", "  larkx:\n    needs: plan\n", "  larkx:\n    needs: [plan, candidate]\n"),
            ("list of needs", "  larkx:\n    needs: plan\n", "  larkx:\n    needs:\n      - plan\n      - candidate\n"),
            ("condition over two lines", "if: needs.plan.outputs.larkx == 'true'", "if: >-\n      needs.plan.outputs.larkx == 'true' &&\n      github.actor != 'x'"),
            ("new condition on a step", "      - name: Test the Lark adapter\n", "      - name: Test the Lark adapter\n        if: false\n"),
            ("condition first in a step", "      - name: Test the Lark adapter\n", "      - if: false\n        name: Test the Lark adapter\n"),
            ("a failure that does not count", "  larkx:\n    needs: plan\n", "  larkx:\n    needs: plan\n    continue-on-error: true\n"),
            ("condition dropped", "    if: *beside-plan\n", ""),
            ("new job", "\njobs:\n", "\njobs:\n  extra:\n    if: false\n"),
            ("job gone", "  larkx:\n", "  lark:\n"),
        ):
            with self.subTest(name):
                self.assertIn(before, WORKFLOW)
                self.assertNotEqual(self.conditions(WORKFLOW.replace(before, after, 1)), self.CONDITIONS)

    def test_nothing_hides_a_failure_or_leaves_out_a_shard(self):
        self.assertNotRegex(WORKFLOW, r"\|\| *(true|:|exit 0)|set \+e|\b(exclude|include):")

    PARTS = ("build", "internal_duomu", "go_other", "frontend", "larkx")

    def plan(self, selected, branch="ship/example", reused=""):
        """The exit code of the plan's own script, and what it hands to the jobs. Only
        the commands that choose the checks and look up earlier runs are stand-ins."""
        script = re.search(r"^      - id: select\n.*?        run: \|\n((?: {10}[^\n]*\n|\n)+)", job("plan"), re.M | re.S).group(1)
        stubs = """
            git() { echo abc; }
            python3() {
              case "$1" in
                scripts/check.py) cat "$RUNNER_TEMP/chosen.json" ;;
                scripts/ci_reuse.py) echo "$REUSED" ;;
                *) echo abc ;;
              esac
            }
        """
        chosen = {part: selected for part in self.PARTS if part != "go_other"} | {"go_packages": ["example.com/x"] if selected else []}
        with tempfile.TemporaryDirectory(prefix="go-plan-test-") as directory:
            Path(directory, "chosen.json").write_text(json.dumps(chosen))
            output = Path(directory, "output")
            code = subprocess.run(["bash", "-c", stubs + script], stdout=subprocess.DEVNULL, env={
                "PATH": os.environ["PATH"], "RUNNER_TEMP": directory, "GITHUB_OUTPUT": str(output),
                "GITHUB_STEP_SUMMARY": str(Path(directory, "summary")), "GITHUB_REPOSITORY": "example/project", "GITHUB_SHA": "abc",
                "GITHUB_REF_NAME": branch, "DEFAULT_BRANCH": "main", "EVENT_NAME": "push", "PR_BASE": "", "REUSED": reused,
            }).returncode
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines()) if output.exists() else {}
            record = json.loads(Path(directory, "selected.json").read_text())
        return code, {part: outputs.get(part) for part in self.PARTS}, record

    def test_the_jobs_get_every_part_the_plan_selected(self):
        for selected in (True, False):
            code, outputs, record = self.plan(selected)
            self.assertEqual((code, outputs), (0, dict.fromkeys(self.PARTS, str(selected).lower())))
            self.assertEqual(record["frontend"], selected)
        for part in self.PARTS:
            self.assertIn(f"      {part}: ${{{{ steps.select.outputs.{part} }}}}\n", job("plan"))
        for name, components in (("build", ("build", "frontend-unit", "other")), ("browser", ("browser",)), ("larkx", ("larkx",))):
            for component in components:
                self.assertRegex(job(name), rf"scripts/check\.py .*--component {component}(\s|$)")

    def test_release_fails_when_it_selects_shards_that_never_start_there(self):
        self.assertNotEqual(self.plan(True, branch="release")[0], 0)
        self.assertEqual(self.plan(False, branch="release")[0], 0)
        self.assertEqual(self.plan(True, branch="main")[0], 0)

    def test_a_record_for_a_tree_says_what_that_run_itself_checked(self):
        code, outputs, record = self.plan(True, reused="https://example.com/runs/7")
        self.assertEqual((code, set(outputs.values())), (0, {"false"}))
        nothing = {"build": False, "internal_duomu": False, "frontend": False, "larkx": False, "go_packages": []}
        self.assertEqual(record, {**nothing, "base": "abc"})
        self.assertRegex(job("plan"), (
            rf"          name: {re.escape(ci_reuse.artifact_name('${{ steps.select.outputs.tree }}'))}\n"
            rf"          path: \$\{{\{{ runner\.temp \}}\}}/{re.escape(ci_reuse.PLAN_FILE)}\n.*\n          overwrite: true\n"
        ))

    def test_both_jobs_of_a_part_run_the_same_shards_and_steps(self):
        for name, anchor in (("internal-duomu", "go"), ("browser", "browser")):
            with self.subTest(name):
                beside, after = job(name), job(f"{name}-main")
                self.assertNotIn("needs:", beside)
                self.assertIn("    needs: plan\n", after)
                for key, alias in (("strategy", f"{anchor}-shards"), ("steps", f"{anchor}-steps"), ("permissions", "shard-permissions")):
                    self.assertRegex(beside, rf"(?m)^    {key}: [&*]{alias}$")
                    self.assertIn(f"    {key}: *{alias}\n", after)

    def test_tests_run_only_on_what_the_plan_selected(self):
        for name, part in (("internal-duomu", "internal_duomu"), ("browser", "frontend")):
            with self.subTest(name):
                self.assertRegex(job(name), rf"--attempt \"\$GITHUB_RUN_ATTEMPT\" --part {part} >> \"\$GITHUB_OUTPUT\"\n      - name: Test .*\n        if: steps\.selection\.outputs\.selected == 'true'\n")
        self.assertIn(f"          name: {ci_selection.ARTIFACT}${{{{ github.run_attempt }}}}\n", job("plan"))
        self.assertNotIn("needs.", job("internal-duomu") + job("browser"))

    def test_only_integration_branches_start_the_checks_by_themselves(self):
        shared = ["main", f"{find_candidate.SHIP_PREFIX}**", "ci/**"]
        for path in sorted((check.ROOT / ".github/workflows").glob("*.yml")):
            triggers = re.search(r"^on:\n(.*?)^\S", path.read_text(encoding="utf-8"), re.M | re.S).group(1)
            self.assertIn("  workflow_dispatch:\n", triggers, path.name)
            pushes = re.search(r"^  push:\n(.*?)(?=^  \S|\Z)", triggers, re.M | re.S)
            if not pushes:
                continue
            if path.name == "go-cache.yml":
                continue  # see the next test
            with self.subTest(path.name):
                branches = re.search(r"^    branches: \[(.+)\]$", pushes.group(1), re.M).group(1)
                self.assertEqual(
                    sorted(name.strip("'") for name in branches.split(", ")),
                    # The Go run on release is what starts the publication.
                    sorted(shared + ["release"] * (path.name == "go.yml")),
                )
        self.assertIn("\n  pull_request:\n", WORKFLOW)

    def test_only_main_writes_the_dependency_cache(self):
        self.assertEqual(WORKFLOW.count("- uses: ./.github/actions/setup-go\n"), 4)
        larkx_job = job("larkx")
        self.assertEqual(larkx_job.count("actions/cache"), 1)
        self.assertIn("path: ${{ runner.temp }}/larkx-upstream\n", larkx_job)
        for saving in ("actions/setup-go@", "cache: true"):
            self.assertNotIn(saving, larkx_job)
        outside = WORKFLOW.replace(job("candidate"), "").replace(larkx_job, "")  # they cache release targets / larkx upstream
        for saving in ("actions/setup-go@", "cache: true", "actions/cache"):
            self.assertNotIn(saving, outside)
        action = (check.ROOT / ".github/actions/setup-go/action.yml").read_text(encoding="utf-8")
        self.assertIn("        cache: false\n", action)
        self.assertNotIn("actions/cache/save", action)
        self.assertNotIn("actions/cache@", action)
        writer = (check.ROOT / ".github/workflows/go-cache.yml").read_text(encoding="utf-8")
        self.assertIn("  push:\n    branches: [main]\n", writer)
        # A manual run can name any branch or tag.
        self.assertIn("    if: github.ref == 'refs/heads/main' ", writer)
        self.assertNotIn("pull_request", writer)

    def test_an_incomplete_restore_of_the_dependencies_is_dropped(self):
        action = (check.ROOT / ".github/actions/setup-go/action.yml").read_text(encoding="utf-8")
        cleanup = re.search(r"(?s)id: restore\n.*?- name: Drop.*?\n      if: (.+?)\n      shell: bash\n      run: (.+?)\n", action)
        self.assertEqual(cleanup.group(1), "steps.restore.outputs.cache-hit != 'true'")
        with tempfile.TemporaryDirectory(prefix="go-restore-test-") as directory:
            root = Path(directory)
            published = root / "proxy/example.com/dep/@v"
            published.mkdir(parents=True)
            (published / "v1.0.0.info").write_text('{"Version": "v1.0.0"}')
            (published / "v1.0.0.mod").write_text("module example.com/dep\n")
            with zipfile.ZipFile(published / "v1.0.0.zip", "w") as archive:
                archive.writestr("example.com/dep@v1.0.0/go.mod", "module example.com/dep\n")
                archive.writestr("example.com/dep@v1.0.0/dep.go", "package dep\n\nfunc Name() string { return `dep` }\n")
            module = root / "module"
            module.mkdir()
            (module / "go.mod").write_text("module example.com/use\n\ngo 1.20\n\nrequire example.com/dep v1.0.0\n")
            (module / "use.go").write_text('package use\n\nimport "example.com/dep"\n\nvar Name = dep.Name()\n')
            env = {
                **os.environ, "GOMODCACHE": str(root / "mod"), "GOCACHE": str(root / "build"), "GOFLAGS": "-mod=mod",
                "GOPROXY": f"file://{root}/proxy", "GOSUMDB": "off", "GOTOOLCHAIN": "local", "GOWORK": "off",
            }

            def go(command):
                return subprocess.run(["bash", "-c", command], cwd=module, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

            try:
                built = go("go build ./...")
                self.assertEqual(built.returncode, 0, built.stdout)
                # Unpacking stopped in the middle of a file.
                source = root / "mod/example.com/dep@v1.0.0/dep.go"
                source.chmod(0o644)
                source.write_text(source.read_text()[:30])
                self.assertNotEqual(go("go build ./...").returncode, 0, "Go noticed the damage itself, so the cleanup is not needed")
                self.assertEqual(go(cleanup.group(2)).returncode, 0)
                built = go("go build ./...")
                self.assertEqual(built.returncode, 0, built.stdout)
            finally:
                go("go clean -modcache")  # its directories are read-only


if __name__ == "__main__":
    unittest.main()
