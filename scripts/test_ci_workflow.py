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
                "artifacts?per_page=100": {"artifacts": [{"name": "go-plan"}] + [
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
    def verdict(self, **changes):
        env = {
            "LARKX_RESULT": "success", "LARKX_SELECTED": "true",
            "PLAN_RESULT": "success", "BUILD_RESULT": "success",
            "INTERNAL_RESULTS": "success skipped", "BROWSER_RESULTS": "success skipped",
            "INTERNAL_SELECTED": "true", "BROWSER_SELECTED": "true", **changes,
        }
        step = re.search(r"        env:\n(.*?)        run: \|\n(.*?)^      #", job("verify"), re.M | re.S)
        self.assertEqual(set(re.findall(r"^ +(\w+):", step.group(1), re.M)), set(env))
        script = re.sub(r"^ {10}", "", step.group(2), flags=re.M)
        return subprocess.run(
            ["bash", "-c", script], env={"PATH": os.environ["PATH"], **env}, stdout=subprocess.DEVNULL,
        ).returncode == 0

    def test_verify_accepts_each_way_the_shards_can_run(self):
        self.assertTrue(self.verdict())
        self.assertTrue(self.verdict(INTERNAL_RESULTS="skipped success", BROWSER_RESULTS="skipped success"))
        nothing = {"BUILD_RESULT": "skipped", "INTERNAL_SELECTED": "false", "BROWSER_SELECTED": "false"}
        self.assertTrue(self.verdict(**nothing))
        self.assertTrue(self.verdict(**nothing, INTERNAL_RESULTS="skipped skipped", BROWSER_RESULTS="skipped skipped"))

    def test_larkx_runs_only_when_selected_and_must_then_succeed(self):
        self.assertIn("    needs: plan\n    if: needs.plan.outputs.larkx == 'true'", job("larkx"))
        self.assertIn("python3 scripts/check.py --component larkx", job("larkx"))
        self.assertTrue(self.verdict(LARKX_SELECTED="false", LARKX_RESULT="skipped"))
        for result in ("skipped", "failure", "cancelled"):
            with self.subTest(result=result):
                self.assertFalse(self.verdict(LARKX_RESULT=result))

    def test_verify_refuses_failed_and_missing_shards(self):
        for name in ("PLAN_RESULT", "BUILD_RESULT"):
            for result in ("failure", "cancelled"):
                with self.subTest(name=name, result=result):
                    self.assertFalse(self.verdict(**{name: result}))
        for name in ("INTERNAL_RESULTS", "BROWSER_RESULTS"):
            for results in ("failure skipped", "skipped failure", "cancelled skipped", "success failure", "skipped skipped"):
                with self.subTest(name=name, results=results):
                    self.assertFalse(self.verdict(**{name: results}))

    def test_verify_waits_for_every_job_with_shards(self):
        needed = re.search(r"needs: \[(.+)\]", job("verify")).group(1).split(", ")
        self.assertEqual(needed, ["plan", "build", "internal-duomu", "internal-duomu-main", "browser", "browser-main", "larkx"])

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
