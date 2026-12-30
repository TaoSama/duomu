import contextlib
import hashlib
import io
import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import check
import ci_reuse
import find_candidate


class CandidateTests(unittest.TestCase):
    REPO = "example/project"
    VERSION = "v2026.0102.3"
    REVISION = "c" * 40

    def run_record(self, **changes):
        return {
            "path": ci_reuse.WORKFLOW_PATH, "event": "push", "status": "completed", "conclusion": "success",
            "head_repository": {"full_name": self.REPO}, "head_branch": "main", "head_sha": self.REVISION,
            **changes,
        }

    def artifact(self, number, run, **changes):
        name = find_candidate.artifact_name(self.VERSION, self.REVISION)
        return {"id": number, "name": name, "expired": False, "workflow_run": {"id": run}, **changes}

    def find(self, artifacts, runs, own_run=None, total=None):
        def gh(*args):
            if "/artifacts?" in args[1]:
                self.assertIn(f"name=unsigned-candidate-{self.VERSION}-{self.REVISION}&", args[1])
                return json.dumps({"total_count": len(artifacts) if total is None else total, "artifacts": artifacts})
            run = runs[int(args[1].rsplit("/", 1)[1])]
            if isinstance(run, Exception):
                raise run
            return json.dumps(run)

        with mock.patch.object(ci_reuse, "gh", side_effect=gh), contextlib.redirect_stderr(io.StringIO()):
            return find_candidate.find(self.REPO, self.VERSION, self.REVISION, own_run)

    def test_a_green_push_run_on_a_releasing_branch_is_named_exactly(self):
        for branch in ("main", "release", "ship/example"):
            with self.subTest(branch):
                self.assertEqual(self.find([self.artifact(70, 7)], {7: self.run_record(head_branch=branch)}), (7, 70))

    def test_candidates_of_any_other_origin_are_refused(self):
        for changes in (
            {"head_repository": {"full_name": "someone/fork"}},
            {"head_branch": "feature"},
            {"head_branch": "integration/example"},
            {"head_branch": "fix/ship/example"},
            {"head_branch": "ship/example", "head_sha": "d" * 40},
            {"head_branch": "ship/example", "conclusion": "failure"},
            {"head_branch": "ship/example", "head_repository": {"full_name": "someone/fork"}},
            {"head_sha": "d" * 40},
            {"path": ".github/workflows/release.yml"},
            {"event": "workflow_dispatch"},
            {"event": "pull_request"},
            {"conclusion": "failure"},
            {"conclusion": "cancelled"},
            {"status": "in_progress", "conclusion": None},
        ):
            with self.subTest(changes):
                self.assertIsNone(self.find([self.artifact(70, 7)], {7: self.run_record(**changes)}))
        for changes in ({"expired": True}, {"name": "unsigned-candidate-other"}):
            with self.subTest(changes):
                self.assertIsNone(self.find([self.artifact(70, 7, **changes)], {7: self.run_record()}))

    def test_a_run_with_two_candidates_is_refused(self):
        twice = [self.artifact(70, 7), self.artifact(71, 7)]
        self.assertIsNone(self.find(twice, {7: self.run_record()}))
        self.assertEqual(self.find([*twice, self.artifact(60, 6)], {6: self.run_record()}), (6, 60))
        with self.assertRaises(ValueError):
            self.find([self.artifact(70, 7)], {7: self.run_record()}, total=2)

    def test_a_run_that_cannot_be_checked_does_not_hide_an_earlier_one(self):
        artifacts = [self.artifact(70, 7), self.artifact(60, 6)]
        for bad in (
            self.run_record(head_branch=None), self.run_record(head_repository=None), {},
            subprocess.CalledProcessError(1, "gh"), subprocess.TimeoutExpired("gh", 30),
        ):
            with self.subTest(bad):
                self.assertEqual(self.find(artifacts, {7: bad, 6: self.run_record()}), (6, 60))
                self.assertIsNone(self.find(artifacts[:1], {7: bad}))

    def test_only_the_asking_run_may_see_its_unfinished_candidate(self):
        runs = {7: self.run_record(status="in_progress", conclusion=None)}
        self.assertEqual(self.find([self.artifact(70, 7)], runs, own_run=7), (7, 70))
        self.assertIsNone(self.find([self.artifact(70, 7)], runs, own_run=8))

    def test_lookup_failure_means_building_again(self):
        output, errors = io.StringIO(), io.StringIO()
        with (
            mock.patch.object(ci_reuse, "gh", side_effect=subprocess.TimeoutExpired("gh", 30)),
            contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors),
        ):
            self.assertEqual(find_candidate.main(
                ["--repo", self.REPO, "--version", self.VERSION, "--revision", self.REVISION]), 0)
        self.assertEqual(output.getvalue(), "")
        self.assertIn("building it again", errors.getvalue())

    def test_candidates_are_built_only_where_they_are_accepted(self):
        workflow = (check.ROOT / ".github/workflows/go.yml").read_text(encoding="utf-8")
        job = workflow[workflow.index("\n  candidate:\n"):workflow.index("\n  build:\n")]
        condition = re.search(r"if: >-\n(.*?)\n    \w", job, re.S).group(1)
        self.assertIn("github.event_name == 'push' &&", condition)
        self.assertEqual(re.findall(r"startsWith\(github\.ref_name, '([^']+)'\)", condition), [find_candidate.SHIP_PREFIX])
        self.assertEqual(re.findall(r"github\.ref_name == (\S+?)[ )\n]", condition + "\n"),
                         ["github.event.repository.default_branch", "'release'"])

    def test_macos_jobs_install_go_before_accepting_the_candidate(self):
        for name, start, end in (("publish-release.yml", "  publish:", "  backfill:"), ("release.yml", "  sign:", "  rebuild:")):
            with self.subTest(name):
                workflow = (check.ROOT / ".github/workflows" / name).read_text(encoding="utf-8")
                job = workflow[workflow.index(start):workflow.index(end)]
                accept = job.index("sh scripts/release-candidate.sh")
                self.assertLess(job.index("artifact-ids:"), job.index("actions/setup-go@"))
                self.assertLess(job.index("actions/setup-go@"), accept)

    def test_a_stuck_candidate_ends_as_a_failed_step_not_a_cancelled_run(self):
        workflow = (check.ROOT / ".github/workflows/go.yml").read_text(encoding="utf-8")
        job = workflow[workflow.index("\n  candidate:\n"):workflow.index("\n  build:\n")]
        head, *steps = re.split(r"\n(?=      - )", job)
        self.assertIn("\n    continue-on-error: true\n", head)
        limits = [re.search(r"\n        timeout-minutes: (\d+)\n", step + "\n") for step in steps]
        self.assertTrue(all(limits), "a step has no limit of its own")
        self.assertLess(sum(int(limit.group(1)) for limit in limits), int(re.search(r"\n    timeout-minutes: (\d+)", head).group(1)))

    def test_checks_never_hold_signing_material(self):
        workflow = (check.ROOT / ".github/workflows/go.yml").read_text(encoding="utf-8")
        for forbidden in ("secrets.", "environment:", ": write", "secrets: inherit"):
            self.assertNotIn(forbidden, workflow)
        publish = (check.ROOT / ".github/workflows/publish-release.yml").read_text(encoding="utf-8")
        steps = re.split(r"\n(?=      - )", publish[publish.index("  publish:"):publish.index("  backfill:")])
        self.assertEqual([re.search(r"- name: (.+)", step).group(1) for step in steps if "secrets.DUOMU_MAC" in step],
                         ["Sign and verify Darwin binaries"])

    def test_publishing_builds_for_itself_unless_the_candidate_was_accepted(self):
        workflow = (check.ROOT / ".github/workflows/publish-release.yml").read_text(encoding="utf-8")
        steps = re.split(r"\n(?=      - )", workflow[workflow.index("  publish:"):workflow.index("  backfill:")])
        named = {match.group(1): step for step in steps if (match := re.search(r"- name: (.+)", step))}
        for name in ("Find the candidate built during the checks", "Fetch the candidate"):
            self.assertIn("continue-on-error: true", named[name])
        for step in (named["Build candidate"], next(step for step in steps if "go-version-file:" in step)):
            self.assertIn("if: steps.version.outputs.value != '' && steps.candidate.outputs.ready != 'true'", step)
        accept = named["Verify the candidate"]
        script = re.sub(r"(?m)^ {10}", "", accept[accept.index("run: |\n") + len("run: |\n"):].split("\n      #")[0])
        for status, expected in ((0, "ready=true\n"), (1, "")):
            with self.subTest(status), tempfile.TemporaryDirectory(prefix="accept-test-") as directory:
                root = Path(directory)
                (root / "scripts").mkdir()
                (root / "scripts/release-candidate.sh").write_text(f"exit {status}\n")
                (root / "output").write_text("")
                subprocess.run(["bash", "-c", script], cwd=root, check=True, stdout=subprocess.DEVNULL,
                               env={"PATH": os.environ["PATH"], "VERSION": "v2026.0102.3", "GITHUB_OUTPUT": str(root / "output")})
                self.assertEqual((root / "output").read_text(), expected)


class CandidateContentTests(unittest.TestCase):
    """The accepting script, with the build metadata reader simulated."""

    VERSION = "v2026.0102.3"
    TARGETS = ("darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64")

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="candidate-test-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name) / "repo"
        (self.root / "scripts").mkdir(parents=True)
        for name in ("release-candidate.sh", "release.sh", "release-verify.sh"):
            (self.root / "scripts" / name).write_bytes((check.ROOT / "scripts" / name).read_bytes())
        (self.root / "LICENSE").write_text("license\n")
        (self.root / ".gitignore").write_text("dist/\n")
        tools = Path(directory.name) / "bin"
        tools.mkdir()
        # Test binaries are text files holding their own build metadata.
        (tools / "go").write_text('#!/bin/sh\ncat "$3"\n')
        (tools / "go").chmod(0o755)
        self.env = {
            "PATH": f"{tools}{os.pathsep}{os.environ['PATH']}", "HOME": directory.name,
            "GIT_CONFIG_GLOBAL": os.devnull, "GIT_CONFIG_NOSYSTEM": "1",
            **{f"GIT_{role}_{field}": "test" for role in ("AUTHOR", "COMMITTER") for field in ("NAME", "EMAIL")},
        }
        self.git("init", "-q")
        self.git("add", ".")
        self.git("commit", "-qm", "first")
        self.revision = self.git("rev-parse", "HEAD")
        self.build()

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, env=self.env, check=True, text=True, stdout=subprocess.PIPE).stdout.strip()

    def build(self, version=VERSION, revision=None, modified="false"):
        revision = revision or self.revision
        dist = self.root / "dist"
        dist.mkdir(exist_ok=True)
        sums = []
        for prefix in ("duomu", "collie"):
            for target in self.TARGETS:
                system, arch = target.split("-")
                content = (
                    f"build\tvcs.revision={revision}\nbuild\tvcs.modified={modified}\n"
                    f"build\tGOOS={system}\nbuild\tGOARCH={arch}\n"
                ).encode()
                if prefix == "duomu":
                    (dist / f"duomu-{target}").write_bytes(content)
                sums.append(f"{hashlib.sha256(content).hexdigest()}  {prefix}-{target}\n")
        (dist / "checksums.txt").write_text("".join(sums))
        (dist / "release.txt").write_text(f"{version}\n{revision}\n")
        (dist / "LICENSE").write_text("license\n")

    def accepted(self):
        return subprocess.run(
            ["sh", "scripts/release-candidate.sh", self.VERSION], cwd=self.root, env=self.env,
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        ).returncode == 0

    def test_the_candidate_of_this_version_and_commit_is_accepted(self):
        self.assertTrue(self.accepted())

    def test_a_candidate_of_another_version_or_commit_is_refused(self):
        self.build(version="v2026.0102.4")
        self.assertFalse(self.accepted())
        self.build(revision="d" * 40)
        self.assertFalse(self.accepted())
        # A forged record does not hide what the binaries were built from.
        (self.root / "dist/release.txt").write_text(f"{self.VERSION}\n{self.revision}\n")
        self.assertFalse(self.accepted())

    def test_a_candidate_built_from_uncommitted_changes_is_refused(self):
        self.build(modified="true")
        self.assertFalse(self.accepted())

    def test_changed_or_missing_files_are_refused(self):
        binary = self.root / "dist/duomu-linux-amd64"
        binary.write_bytes(binary.read_bytes() + b"extra\n")
        self.assertFalse(self.accepted())
        binary.unlink()
        self.assertFalse(self.accepted())

    def test_one_failed_target_fails_the_whole_build(self):
        go = Path(self.env["PATH"].split(os.pathsep)[0]) / "go"
        for broken, succeeds in (("none", True), ("linux-amd64", False), ("darwin-arm64", False)):
            with self.subTest(broken):
                go.write_text(
                    '#!/bin/sh\nwhile [ "$1" != -o ]; do shift; done\necho built > "$2"\n'
                    f'[ "$GOOS-$GOARCH" != {broken} ]  # leaves a partial file behind\n')
                result = subprocess.run(
                    ["sh", "scripts/release.sh", self.VERSION, "--dry"], cwd=self.root, env=self.env,
                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                self.assertEqual(result.returncode == 0, succeeds)
                self.assertEqual((self.root / "dist/checksums.txt").exists(), succeeds)


if __name__ == "__main__":
    unittest.main()
