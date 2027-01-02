import contextlib
import hashlib
import io
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest import mock

import check
import check_larkx
import ci_reuse
import ci_runs
import go_test_shards as shards
import release_gate


def package(import_path, *imports):
    relative = import_path.removeprefix(check.MODULE).lstrip("/")
    return {
        "Dir": str(check.ROOT / relative),
        "ImportPath": import_path,
        "Imports": list(imports),
    }


class LarkxGateTests(unittest.TestCase):
    def test_proxy_is_available_only_until_upstream_is_ready(self):
        proxies = {key: key for key in ("HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
                                        "http_proxy", "https_proxy", "no_proxy")}
        with tempfile.TemporaryDirectory() as home, mock.patch.object(check, "run") as run:
            check.run_larkx({"PATH": os.environ["PATH"], **proxies}, home, "all")
            child = run.call_args.kwargs["env"]
            with mock.patch.dict(os.environ, child, clear=True), mock.patch.object(sys, "argv", ["check_larkx.py"]), \
                    mock.patch.object(check_larkx, "prepare_upstream") as prepare, \
                    mock.patch.object(unittest.defaultTestLoader, "discover") as discover:
                prepare.side_effect = lambda *_: self.assertLessEqual(proxies.items(), os.environ.items())
                discover.side_effect = lambda *_: self.assertFalse(proxies.keys() & os.environ.keys())
                with mock.patch.object(unittest.TextTestRunner, "run", return_value=mock.Mock(skipped=[], testsRun=1)):
                    self.assertEqual(check_larkx.main(), 0)
                discover.assert_called_once()

    def test_rejects_missing_upstream_skipped_modules_and_bad_cache(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            script = root / "scripts/check_larkx.py"
            script.parent.mkdir()
            script.write_bytes((check.ROOT / "scripts/check_larkx.py").read_bytes())
            extension = root / "extensions/larkx"
            tests = extension / "test"
            tests.mkdir(parents=True)
            upstream = root / "cache"
            upstream.mkdir()
            source = {"files": {"adapter.py": hashlib.sha256(b"").hexdigest()}}
            (extension / "duomu-extension.json").write_text(json.dumps({"source": source}))
            (upstream / "adapter.py").write_bytes(b"")
            (tests / "test_example.py").write_text(
                "import unittest\nclass Example(unittest.TestCase):\n    def test_ok(self): pass\n"
            )

            def run(**env):
                return subprocess.run([sys.executable, script], env=env, capture_output=True, text=True)

            self.assertNotEqual(run().returncode, 0)
            self.assertEqual(run(LARKX_UPSTREAM=str(upstream)).returncode, 0)
            (tests / "test_skip.py").write_text("import unittest\nraise unittest.SkipTest('missing source')\n")
            skipped = run(LARKX_UPSTREAM=str(upstream))
            self.assertNotEqual(skipped.returncode, 0)
            self.assertIn("skipped 1", skipped.stderr)
            (upstream / "adapter.py").write_bytes(b"changed")
            corrupt = run(LARKX_UPSTREAM=str(upstream))
            self.assertNotEqual(corrupt.returncode, 0)
            self.assertIn("SHA-256 mismatch", corrupt.stderr)


class PlanTests(unittest.TestCase):
    def setUp(self):
        self.packages = [
            package(check.MODULE, check.INTERNAL_DUOMU),
            package(check.INTERNAL_DUOMU, check.MODULE + "/internal/apns", check.MODULE + "/web"),
            package(check.MODULE + "/internal/apns"),
            package(check.MODULE + "/internal/extproto"),
            package(check.MODULE + "/web"),
        ]

    def test_larkx_selection_is_independent_of_go_and_browser_fallbacks(self):
        self.assertTrue(check.full_plan([], self.packages)["larkx"])
        for path in ("extensions/larkx/pkg/adapter/lark.py", "internal/extproto/peer.go",
                     "scripts/check_larkx.py", ".github/workflows/go.yml"):
            with self.subTest(path=path):
                self.assertTrue(check.make_plan([path], self.packages)["larkx"])
        for paths in ([], ["docs/a.md"], ["web/app.js"], ["internal/duomu/chat.go"],
                      ["extensions/wechat/main.py"], ["scripts/demo.sh"]):
            with self.subTest(paths=paths), mock.patch.object(check, "run") as run:
                plan = check.make_plan(paths, self.packages)
                self.assertFalse(plan["larkx"])
                check.execute(plan, "larkx")
                run.assert_not_called()

    def test_web_only_runs_frontend_and_build_without_go_tests(self):
        plan = check.make_plan(["web/app.js"], self.packages)
        self.assertTrue(plan["build"])
        self.assertTrue(plan["frontend"])
        self.assertFalse(plan["internal_duomu"])
        self.assertEqual(plan["go_packages"], [])

    def test_shared_go_change_runs_reverse_dependencies(self):
        plan = check.make_plan(["internal/apns/apns.go"], self.packages)
        self.assertTrue(plan["internal_duomu"])
        self.assertEqual(
            plan["go_packages"],
            [check.MODULE, check.MODULE + "/internal/apns"],
        )

    def test_duomu_change_does_not_run_unrelated_packages(self):
        plan = check.make_plan(["internal/duomu/chat.go"], self.packages)
        self.assertTrue(plan["internal_duomu"])
        self.assertEqual(plan["go_packages"], [check.MODULE])

    def test_test_only_import_adds_reverse_dependency(self):
        relay = package(check.MODULE + "/cmd/apns-relay")
        relay["TestImports"] = [check.MODULE + "/internal/apns"]
        self.packages.append(relay)
        plan = check.make_plan(["internal/apns/apns.go"], self.packages)
        self.assertIn(check.MODULE + "/cmd/apns-relay", plan["go_packages"])

    def test_changed_files_discard_empty_output(self):
        with mock.patch.object(check, "capture", side_effect=["base-sha", "", "new.go"]):
            self.assertEqual(check.changed_files("origin/main"), ["new.go"])
        with mock.patch.object(check, "capture", side_effect=["base-sha", "", ""]):
            self.assertEqual(check.changed_files("origin/main"), [])

    def test_embedded_web_go_file_runs_frontend_and_dependents(self):
        plan = check.make_plan(["web/embed.go"], self.packages)
        self.assertTrue(plan["frontend"])
        self.assertTrue(plan["internal_duomu"])

    def test_embedded_markdown_template_is_not_documentation(self):
        plan = check.make_plan(["internal/duomu/templates/router.md"], self.packages)
        self.assertTrue(plan["full"])
        self.assertTrue(plan["internal_duomu"])

    def test_documentation_and_platform_changes_skip_this_gate(self):
        for changed in (["docs/architecture.md"], ["README.md"], ["android/app/build.gradle"]):
            with self.subTest(changed=changed):
                plan = check.make_plan(changed, self.packages)
                self.assertFalse(plan["build"])
                self.assertFalse(plan["frontend"])
        for changed, want_comments in (
            (["docs/architecture.md"], False),
            (["android/app/src/Foo.kt"], True),
            (["ios/Duomu/App.swift"], True),
        ):
            with self.subTest(comments=changed):
                plan = check.make_plan(changed, self.packages)
                self.assertEqual(plan["comments"], want_comments)
                self.assertFalse(plan["build"])
                with mock.patch.object(check, "run") as run:
                    check.execute(plan, "all")
                commands = [call.args[0] for call in run.call_args_list]
                if want_comments:
                    self.assertEqual(commands, [["node", "scripts/check-public-comments.mjs"]])
                else:
                    self.assertEqual(commands, [])

    def test_demo_change_runs_frontend(self):
        plan = check.make_plan(["docs/demo/app.js"], self.packages)
        self.assertTrue(plan["frontend"])

    def test_demo_i18n_must_match_web(self):
        with tempfile.TemporaryDirectory() as root:
            (Path(root) / "web").mkdir()
            (Path(root) / "docs" / "demo").mkdir(parents=True)
            for directory in ("web", "docs/demo"):
                (Path(root) / directory / "i18n.js").write_text("same", encoding="utf-8")
            (Path(root) / "web" / "i18n-en.js").write_text("new", encoding="utf-8")
            (Path(root) / "docs" / "demo" / "i18n-en.js").write_text("old", encoding="utf-8")
            with mock.patch.object(check, "ROOT", Path(root)):
                with self.assertRaisesRegex(check.CheckError, "i18n-en.js"):
                    check.run_frontend_unit()

    def test_gate_script_change_forces_full_validation(self):
        plan = check.make_plan(["scripts/check.py"], self.packages)
        self.assertTrue(plan["full"])
        self.assertTrue(plan["internal_duomu"])
        self.assertTrue(plan["frontend"])

    def test_unknown_asset_fails_closed_to_full_validation(self):
        plan = check.make_plan(["new-assets/config.json"], self.packages)
        self.assertTrue(plan["full"])


class BrowserGateTests(unittest.TestCase):
    def test_browser_suites_use_fresh_demo_and_explicit_playwright(self):
        with (
            mock.patch.object(check, "run") as run,
            mock.patch.object(check, "run_browser_suites") as run_suites,
            mock.patch.object(check, "capture", return_value="Noto Sans CJK SC") as capture,
            mock.patch.object(check, "playwright_module", return_value="/installed/playwright"),
            contextlib.redirect_stdout(io.StringIO()),
        ):
            check.run_browser_tests(check.BROWSER_TESTS)

        (build,), (test,) = run.call_args_list, run_suites.call_args_list
        demo = build.kwargs["env"]["DUOMU_DEMO_OUTPUT"]
        self.assertEqual(build.args[0], ["sh", "scripts/demo.sh"])
        self.assertEqual(sorted(test.args[0]), sorted(check.BROWSER_TESTS))
        self.assertEqual(test.kwargs["env"]["DUOMU_TEST_DEMO_DIR"], demo)
        self.assertEqual(test.kwargs["env"]["COLLIE_TEST_PLAYWRIGHT"], "/installed/playwright")
        self.assertEqual(capture.call_args_list[0].args[0], ["diff", "-qr", str(check.ROOT / "docs" / "demo"), demo])
        self.assertFalse(Path(demo).parent.exists())

    def test_browser_and_shard_env_strip_live_hub_variables(self):
        polluted = {
            "PATH": os.environ.get("PATH", ""),
            "DUOMU_HUB_URL": "http://127.0.0.1:7788",
            "DUOMU_CALLER_TOKEN": "live-token",
            "COLLIE_HUB_URL": "http://127.0.0.1:7788",
            "COLLIE_CALLER_TOKEN": "live-legacy-token",
            "DUOMU_LEADER_CAPABILITY": "run1.secret",
            "COLLIE_LEADER_CAPABILITY": "run1.secret",
            "DUOMU_WORKER_INSTANCE_ID": "live-instance",
            "COLLIE_WORKER_INSTANCE_ID": "live-instance",
            "DUOMU_HOME": "/live/.duomu",
            "COLLIE_HOME": "/live/.collie",
            "HERDR_PANE_ID": "w1:p1",
            "HERDR_SOCKET_PATH": "/tmp/live-herdr.sock",
            "ZDOTDIR": "/live/zsh",
            "CODEX_HOME": "/live/.codex",
            "CLAUDE_CONFIG_DIR": "/live/.claude",
            "APNS_RELAY_AUTH_TOKEN": "live-apns-token",
            "COLLIE_TEST_PLAYWRIGHT": "/installed/playwright",
            "GITHUB_ACTIONS": "true",
        }
        cleaned = shards.isolated_test_env(polluted, temp_home="/tmp/isolated-home")
        for forbidden in (
            "DUOMU_HUB_URL",
            "DUOMU_CALLER_TOKEN",
            "COLLIE_HUB_URL",
            "COLLIE_CALLER_TOKEN",
            "DUOMU_LEADER_CAPABILITY",
            "COLLIE_LEADER_CAPABILITY",
            "DUOMU_WORKER_INSTANCE_ID",
            "COLLIE_WORKER_INSTANCE_ID",
            "DUOMU_HOME",
            "HERDR_PANE_ID",
            "HERDR_SOCKET_PATH",
            "ZDOTDIR",
            "CODEX_HOME",
            "CLAUDE_CONFIG_DIR",
            "APNS_RELAY_AUTH_TOKEN",
        ):
            self.assertNotIn(forbidden, cleaned)
        self.assertEqual(cleaned["COLLIE_HOME"], "/tmp/isolated-home")
        self.assertEqual(cleaned["COLLIE_TEST_PLAYWRIGHT"], "/installed/playwright")
        self.assertEqual(cleaned["GITHUB_ACTIONS"], "true")

        with (
            mock.patch.dict(os.environ, polluted, clear=True),
            mock.patch.object(check, "run") as run,
            mock.patch.object(check, "run_browser_suites") as run_suites,
            mock.patch.object(check, "capture", return_value="Noto Sans CJK SC"),
            mock.patch.object(check, "playwright_module", return_value="/installed/playwright"),
            contextlib.redirect_stdout(io.StringIO()),
        ):
            check.run_browser_tests(check.BROWSER_TESTS)
        for call in [*run.call_args_list, *run_suites.call_args_list]:
            env = call.kwargs["env"]
            self.assertNotIn("DUOMU_HUB_URL", env)
            self.assertNotIn("DUOMU_CALLER_TOKEN", env)
            self.assertNotIn("DUOMU_HOME", env)
            self.assertNotIn("HERDR_PANE_ID", env)
            self.assertNotIn("APNS_RELAY_AUTH_TOKEN", env)
            self.assertNotEqual(env.get("COLLIE_HOME"), "/live/.collie")

        with (
            mock.patch.dict(os.environ, polluted, clear=True),
            mock.patch.object(check, "run") as run,
        ):
            check.execute({"build": True, "internal_duomu": False, "go_packages": [], "frontend": False}, "build")
        commands = [call.args[0] for call in run.call_args_list]
        self.assertIn(["go", "test", "-count=1", "./internal/testenv"], commands)
        self.assertIn(["node", "scripts/check-public-comments.mjs"], commands)

    def test_another_chinese_font_is_named_locally_and_fails_in_ci(self):
        with (
            mock.patch.object(check, "capture", return_value="Droid Sans Fallback"),
            contextlib.redirect_stderr(io.StringIO()) as warned,
        ):
            self.assertIn("Droid Sans Fallback", check.check_cjk_font({}))
            self.assertIn("Droid Sans Fallback", warned.getvalue())
            with self.assertRaisesRegex(check.CheckError, "Droid Sans Fallback"):
                check.check_cjk_font({"GITHUB_ACTIONS": "true"})

    def test_a_browser_failure_repeats_that_the_font_differs(self):
        with (
            mock.patch.object(check, "run"),
            mock.patch.object(check, "capture", return_value="PingFang SC"),
            mock.patch.object(check, "playwright_module", return_value="/installed/playwright"),
            mock.patch.object(check, "run_browser_suites", side_effect=check.CheckError("bad.mjs failed")),
            contextlib.redirect_stderr(io.StringIO()),
            self.assertRaisesRegex(check.CheckError, "(?s)bad.mjs failed.*PingFang SC"),
        ):
            check.run_browser_tests(check.BROWSER_TESTS, base_env={"PATH": os.environ.get("PATH", "")})

    def test_stale_demo_fails_without_starting_browser(self):
        with (
            mock.patch.object(check, "run") as run,
            mock.patch.object(check, "capture", side_effect=check.CheckError("app-messages.css")),
            mock.patch.object(check, "playwright_module") as playwright,
        ):
            with self.assertRaisesRegex(check.CheckError, "Run sh scripts/demo.sh"):
                check.run_browser_tests(check.BROWSER_TESTS)
        playwright.assert_not_called()
        run.assert_called_once()


class ShardTests(unittest.TestCase):
    def test_shards_are_stable_disjoint_and_complete(self):
        names = [f"TestExample{index}" for index in range(1000)]
        weights = {"TestExample3": 20, "TestExample7": 10, "TestRemoved": 99}
        groups = shards.assign(names, 16, weights)
        self.assertEqual(sorted(name for group in groups for name in group), sorted(names))
        self.assertTrue(all(groups))
        self.assertEqual(shards.assign(list(reversed(names)), 16, weights), groups)

    def test_slow_tests_are_spread_and_shards_cover_every_process(self):
        names = [f"TestSlow{index}" for index in range(8)] + [f"TestFast{index}" for index in range(8)]
        weights = {name: 10 for name in names[:8]}
        groups = shards.assign(names, 8, weights)
        self.assertEqual([sum(name in weights for name in group) for group in groups], [1] * 8)
        covered = [group for index in range(4) for group in groups[index::4]]
        self.assertEqual(sorted(map(tuple, covered)), sorted(map(tuple, groups)))

    def test_recorded_weights_are_positive_seconds(self):
        self.assertTrue(all(value > 0 for value in shards.load_weights().values()))
        browser = json.loads(check.BROWSER_WEIGHTS.read_text())
        self.assertLessEqual(set(browser), {Path(name).name for name in (*check.BROWSER_TESTS, *check.DAILY_BROWSER_TESTS)})

    def test_browser_shards_cover_every_suite_once(self):
        for count in (1, 3, 4):
            selected = [name for index in range(count) for name in check.browser_shard(check.BROWSER_TESTS, index, count)]
            self.assertEqual(sorted(selected), sorted(check.BROWSER_TESTS))

    def test_a_changed_daily_suite_runs_with_the_push(self):
        daily, other = check.DAILY_BROWSER_TESTS[:2]
        self.assertEqual(check.merge_browser_tests([daily, "web/index.html"]), (*check.BROWSER_TESTS, daily))
        self.assertNotIn(other, check.merge_browser_tests([daily]))
        self.assertEqual(
            set(check.merge_browser_tests(["scripts/test/input-groups-suite.mjs"])) - set(check.BROWSER_TESTS),
            {"scripts/test/input-groups.test.mjs", "scripts/test/input-groups-phone-browser.test.mjs"},
        )
        self.assertEqual(check.merge_browser_tests([check.DAILY_COMMON_HARNESS]), check.BROWSER_TESTS)

    def test_checks_without_a_browser_leave_out_every_registered_suite(self):
        with mock.patch.object(check, "run") as run:
            check.run_frontend_unit()
        ran = {str(Path(name).relative_to(check.ROOT)) for name in run.call_args.args[0][2:]}
        self.assertTrue(ran)
        self.assertEqual(ran & {*check.BROWSER_TESTS, *check.DAILY_BROWSER_TESTS}, set())

    def with_browser_times(self, times):
        directory = tempfile.TemporaryDirectory(prefix="browser-times-")
        self.addCleanup(directory.cleanup)
        recorded = Path(directory.name) / "times.json"
        recorded.write_text(json.dumps(times))
        return mock.patch.multiple(
            check, BROWSER_WEIGHTS=recorded, ROOT=Path(directory.name),
            BROWSER_TESTS=tuple(f"scripts/test/{name}" for name in ("long.mjs", "mid.mjs", "new.mjs", "short.mjs")),
        )

    def test_the_longest_browser_suite_starts_first(self):
        with self.with_browser_times({"long.mjs": 200, "mid.mjs": 90, "new.mjs": 5, "short.mjs": 10}):
            self.assertEqual([Path(name).stem for name in check.browser_shard(check.BROWSER_TESTS, 0, 1)], ["long", "mid", "short", "new"])

    def run_suite_file(self, body, limit):
        with tempfile.TemporaryDirectory(prefix="browser-suite-") as directory:
            suite = Path(directory, "some.test.mjs")
            suite.write_text(f'import {{ createServer }} from "node:http";\nimport {{ describe, test }} from "node:test";\n'
                             f'const sleep = (ms) => new Promise((done) => setTimeout(done, ms));\n{body}\n')
            return check.run_browser_suite(str(suite), limit, env=os.environ)

    def test_a_stuck_browser_test_fails_by_name(self):
        result = self.run_suite_file('''
            test("before", () => {});
            describe("group", { concurrency: 2 }, () => {
              test("beside", () => {});
              test("never answers", () => new Promise(() => createServer().listen(0)));
            });
            test("not begun", () => {});''', 4)
        self.assertEqual(result.returncode, 1)
        self.assertIn("not over after 4s; still running: group, never answers\n", result.stdout)
        self.assertRegex(result.stdout, "✔ before")

    def test_a_browser_suite_that_leaves_something_behind_fails(self):
        for body, code, reason in (
            ('test("passes", () => new Promise((done) => createServer().listen(0, done)));', 1, "no test was running"),
            ('test("fails", async () => { createServer().listen(0); throw new Error("no page"); });', 1, "no page"),
            ('test("passes", () => { setTimeout(() => { throw new Error("too late"); }, 200); });', 1, "too late"),
        ):
            with self.subTest(reason):
                result = self.run_suite_file(body, 4)
                self.assertEqual(result.returncode, code, result.stdout)
                self.assertIn(reason, result.stdout)

    def test_a_browser_suite_stuck_before_its_first_test_says_so(self):
        result = self.run_suite_file('await new Promise(() => createServer().listen(0));\ntest("never begun", () => {});', 3)
        self.assertEqual(result.returncode, 1)
        self.assertIn("not over after 3s; it had not begun its first test\n", result.stdout)

    def test_a_stopped_browser_suite_leaves_no_process_behind(self):
        # As a browser does: one leads its own group, the other's parent is gone as well.
        sleeper = [sys.executable, "-c", "import time; time.sleep(120)"]
        with tempfile.TemporaryDirectory(prefix="browser-pids-") as directory, subprocess.Popen(sleeper) as other:
            pids = Path(directory, "pids")
            orphan = ("import os, subprocess, sys; child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(120)'], "
                      f"start_new_session=True); open({str(pids)!r}, 'a').write(f'{{child.pid}}\\n')")
            result = self.run_suite_file(f'''
                import {{ spawn }} from "node:child_process";
                import {{ appendFileSync }} from "node:fs";
                test("stuck", async () => {{
                  const own = spawn({json.dumps(sys.executable)}, {json.dumps(sleeper[1:])}, {{ detached: true, stdio: "ignore" }});
                  appendFileSync({json.dumps(str(pids))}, `${{own.pid}}\\n`);
                  await new Promise((done) => spawn({json.dumps(sys.executable)}, ["-c", {json.dumps(orphan)}], {{ stdio: "ignore" }}).on("exit", done));
                  await new Promise(() => createServer().listen(0));
                }});''', 5)
            started = [int(pid) for pid in pids.read_text().split()]
            left = [pid for pid in started if self.runs(pid)]
            for pid in left:
                os.kill(pid, signal.SIGKILL)
            beside = other.poll()
            other.kill()
        self.assertIn("still running: stuck", result.stdout)
        self.assertEqual(len(started), 2)
        # Only Linux tells whose child an orphan was.
        self.assertEqual([pid for pid in left if sys.platform == "linux" or pid == started[0]], [])
        self.assertIsNone(beside, "a process the suite did not start was stopped")

    # Starts one process in its own group and one whose parent is gone, as a browser does.
    LEAVES_TWO = """
import os, subprocess, sys, time
sleeper = [sys.executable, "-c", "import time; time.sleep(120)"]
apart = dict(stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
own = subprocess.Popen(sleeper, **apart)
orphan = subprocess.run([sys.executable, "-c", f"import subprocess; print(subprocess.Popen({sleeper!r}, **{apart!r}).pid)"],
                        stdout=subprocess.PIPE, text=True).stdout.strip()
print(own.pid, orphan, flush=True)
"""

    def end_all(self, pids):
        for pid in pids:
            if self.runs(pid):
                os.kill(pid, signal.SIGKILL)

    @unittest.skipUnless(sys.platform == "linux", "only Linux tells whose child an orphan was")
    def test_a_signal_stops_the_processes_of_the_command_first(self):
        for number, code in ((signal.SIGTERM, 143), (signal.SIGINT, 130)):
            with self.subTest(number.name), subprocess.Popen([sys.executable, "-c", "import time; time.sleep(120)"]) as other:
                keeper = subprocess.Popen([sys.executable, str(check.RUN_AND_REAP), "--limit", "60", "--", sys.executable, "-c",
                                           self.LEAVES_TWO + "time.sleep(120)"], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
                pids = [int(pid) for pid in keeper.stdout.readline().split()]
                keeper.send_signal(number)
                time.sleep(0.02)
                keeper.send_signal(number)  # one more does not cut the cleanup short
                returned = keeper.wait(30)
                left = [pid for pid in pids if self.runs(pid)]
                self.end_all(left)
                keeper.stdout.close()
                beside = other.poll()
                other.kill()
                self.assertEqual(len(pids), 2)
                self.assertEqual(left, [])
                self.assertEqual(returned, code)
                self.assertIsNone(beside, "a process the command did not start was stopped")

    @unittest.skipUnless(sys.platform == "linux", "only Linux tells whose child an orphan was")
    def test_a_process_that_cannot_be_stopped_fails_the_command(self):
        # Nothing here survives SIGKILL, so none is sent.
        keeper = ("import sys; import run_and_reap as keeper; keeper.REAP_SECONDS = 0.2; "
                  "keeper.os.kill = lambda *_: None; sys.exit(keeper.main())")
        for ends, code in ((0, 1), (3, 3)):
            with self.subTest(ends):
                result = subprocess.run([sys.executable, "-c", keeper, "--limit", "60", "--", sys.executable, "-c",
                                         self.LEAVES_TWO + f"sys.exit({ends})"], cwd=check.RUN_AND_REAP.parent, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
                pids = result.stdout.split()
                self.end_all(int(pid) for pid in pids)
                self.assertEqual(len(pids), 2)
                self.assertEqual(result.returncode, code, result.stderr)
                for pid in pids:
                    self.assertRegex(result.stderr, rf"still there after SIGKILL: .*\b{pid} python")

    @unittest.skipUnless(sys.platform == "linux", "only Linux passes an orphan on")
    def test_a_stopped_command_leaves_no_ended_process_to_wait_for(self):
        parent = """
import os, subprocess, sys
import run_and_reap
run_and_reap.adopt_orphans()
code = subprocess.run([sys.executable, run_and_reap.__file__, "--limit", "2", "--", *sys.argv[1:]], stdout=subprocess.DEVNULL).returncode
passed_on = 0
try:
    while os.waitpid(-1, 0)[0]:
        passed_on += 1
except ChildProcessError:
    print(code, passed_on)
"""
        result = subprocess.run([sys.executable, "-c", parent, sys.executable, "-c", self.LEAVES_TWO + "time.sleep(120)"],
                                cwd=check.RUN_AND_REAP.parent, stdout=subprocess.PIPE, text=True, timeout=60)
        self.assertEqual(result.stdout, f"{check.TIMED_OUT} 0\n")

    @staticmethod
    def runs(pid):
        state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], stdout=subprocess.PIPE, text=True).stdout.strip()
        return bool(state) and not state.startswith("Z")

    def test_a_browser_suite_has_no_limit_per_test(self):
        result = self.run_suite_file('''
            test("one", () => sleep(700));
            test("two", () => sleep(700));
            test("own limit", { timeout: 9000 }, () => sleep(1500));''', 30)
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(check.idle_browser_suite("some.test.mjs", result.stdout), "")

    def test_the_browser_launcher_passes_its_options_on(self):
        suite = next(iter(check.CDP_BROWSER_TESTS))
        command = check.browser_command(suite, "/tmp/running")
        self.assertEqual(command[:4], ["node", "scripts/test/with-cdp-browser.mjs", suite, "--"])
        self.assertEqual(command[4:], check.browser_command("other.mjs", "/tmp/running")[2:-1])

    def test_a_browser_suite_gets_the_same_time_whatever_is_recorded(self):
        limits = {}
        def run(suite, limit, *, env):
            limits[suite] = limit
            return subprocess.CompletedProcess([], 0, stdout="# pass 1\n# skipped 0\n")

        with self.with_browser_times({"long.mjs": 900, "mid.mjs": 10}), mock.patch.object(check, "run_browser_suite", side_effect=run):
            for env, shard, longest in (({}, 200, 360), ({"GITHUB_ACTIONS": "true"}, 480, 360), ({"GITHUB_ACTIONS": "true"}, 200, 200)):
                limits.clear()
                with mock.patch.object(check, "BROWSER_SHARD_SECONDS", shard), contextlib.redirect_stdout(io.StringIO()):
                    check.run_browser_suites(check.BROWSER_TESTS, env=env)
                self.assertEqual(len(limits), 4)
                for limit in limits.values():
                    self.assertAlmostEqual(limit, longest, delta=5)

    def test_a_shard_out_of_time_starts_nothing_more(self):
        limits = {}
        def run(suite, limit, *, env):
            limits[suite] = limit
            time.sleep(limit)
            return subprocess.CompletedProcess([], 0, stdout="# pass 1\n# skipped 0\n")

        first, *others = (f"scripts/test/{name}.mjs" for name in ("long", "mid", "new", "short"))
        output = io.StringIO()
        with (
            self.with_browser_times({"long.mjs": 200, "mid.mjs": 90, "new.mjs": 5}),
            mock.patch.multiple(check, BROWSER_PROCS=1, BROWSER_SHARD_SECONDS=0.3, run_browser_suite=run),
            contextlib.redirect_stdout(output),
            self.assertRaises(check.CheckError) as failure,
        ):
            check.run_browser_suites([first, *others], env={"GITHUB_ACTIONS": "true"})
        self.assertEqual(list(limits), [first])
        self.assertLessEqual(limits[first], 0.3)
        for suite in others:
            self.assertIn(f"{suite} was not started", output.getvalue())
            self.assertIn(suite, str(failure.exception))
        self.assertNotIn("(-", output.getvalue())

    def test_a_browser_suite_without_a_time_starts_first_and_is_reported(self):
        result = subprocess.CompletedProcess([], 0, stdout="# pass 1\n# skipped 0\n")
        with self.with_browser_times({"long.mjs": 200, "mid.mjs": 90, "short.mjs": 10}):
            self.assertEqual([Path(name).stem for name in check.browser_shard(check.BROWSER_TESTS, 0, 1)], ["new", "long", "mid", "short"])
            # It takes the longest suite's place, so the two never share a runner.
            self.assertEqual([len(check.browser_shard(check.BROWSER_TESTS, index, 2)) for index in range(2)], [2, 2])
            for env, prefix in (({"GITHUB_ACTIONS": "true"}, "::warning "), ({}, "WARNING: ")):
                output = io.StringIO()
                with mock.patch.object(check, "run_browser_suite", return_value=result), contextlib.redirect_stdout(output):
                    check.run_browser_suites(check.BROWSER_TESTS, env=env)
                notices = [line for line in output.getvalue().splitlines() if line.startswith(prefix)]
                self.assertEqual(len(notices), 1, output.getvalue())
                self.assertIn("scripts/test/new.mjs took 1s", notices[0])

    def test_browser_times_far_from_the_recorded_ones_are_listed_worst_first(self):
        recorded = {"steady": 200, "short": 4, "slower": 40, "faster": 100}
        took = {"steady": 249, "short": 18, "slower": 160, "faster": 60}
        self.assertEqual(check.drifted_browser_times(took, recorded), [
            "  slower: recorded 40s, took 160s",
            "  faster: recorded 100s, took 60s",
        ])

    def test_a_far_browser_time_is_a_hint_and_no_failure(self):
        result = subprocess.CompletedProcess([], 0, stdout="# pass 1\n# skipped 0\n")
        output = io.StringIO()
        with (
            self.with_browser_times({"long.mjs": 200, "mid.mjs": 1, "new.mjs": None, "short.mjs": 1}),
            mock.patch.object(check, "run_browser_suite", return_value=result),
            contextlib.redirect_stdout(output),
        ):
            check.run_browser_suites(check.BROWSER_TESTS, env={})
        self.assertRegex(output.getvalue(), r"Far from the time in .*\n  scripts/test/long\.mjs: recorded 200s, took 0s\n$")

    def test_a_browser_time_that_is_no_positive_number_counts_as_missing(self):
        # json reads NaN and Infinity too.
        for value in (None, "90", True, False, 0, -5, float("nan"), float("inf"), [90]):
            with self.subTest(value=value), self.with_browser_times({"long.mjs": 200, "mid.mjs": 90, "new.mjs": value, "short.mjs": 10}):
                weights, unrecorded = check.browser_weights(check.BROWSER_TESTS)
                self.assertEqual([weights[name] for name in check.BROWSER_TESTS], [200, 90, 200, 10])
                self.assertEqual(unrecorded, {"scripts/test/new.mjs"})
            with self.subTest(removed_suite=value), self.with_browser_times({"long.mjs": 200, "removed.mjs": value}):
                self.assertEqual(set(check.browser_weights(check.BROWSER_TESTS)[0].values()), {200})
        with self.with_browser_times({"mid.mjs": 90, "removed.mjs": 999}):
            self.assertEqual(set(check.browser_weights(check.BROWSER_TESTS)[0].values()), {90})

    def test_browser_suites_run_without_any_recorded_time(self):
        with self.with_browser_times({}):
            for state in ("empty", "missing"):
                with self.subTest(state):
                    self.assertEqual(set(check.browser_weights(check.BROWSER_TESTS)[0].values()), {check.DEFAULT_BROWSER_WEIGHT})
                    self.assertEqual(sorted(check.browser_shard(check.BROWSER_TESTS, 0, 2) + check.browser_shard(check.BROWSER_TESTS, 1, 2)), sorted(check.BROWSER_TESTS))
                check.BROWSER_WEIGHTS.unlink(missing_ok=True)

    def test_ci_matrix_covers_every_shard(self):
        workflow = (check.ROOT / ".github/workflows/go.yml").read_text() + (check.ROOT / ".github/workflows/daily-layout.yml").read_text()
        matrices = re.findall(r"shard: \[([\d, ]+)\].*?--shard-count (\d+)", workflow, re.S)
        self.assertEqual(len(matrices), 3)
        for indexes, count in matrices:
            self.assertEqual([int(index) for index in indexes.split(",")], list(range(int(count))))
        self.assertEqual([count for _, count in matrices], ["4", "10", "4"], "more runners make a release wait for a free one")

    def test_the_short_checks_share_the_build_runner(self):
        workflow = (check.ROOT / ".github/workflows/go.yml").read_text(encoding="utf-8")
        job = re.search(r"^  build:\n(.*?)^  [a-z-]+:\n", workflow, re.M | re.S).group(1)
        for component, output in (("frontend-unit", "frontend"), ("other", "go_other")):
            self.assertRegex(
                job,
                rf"if: \$\{{\{{ !cancelled\(\) && needs\.plan\.outputs\.{output} == 'true' \}}\}}\n"
                rf"(?:(?!      - ).*\n)*? +python3 scripts/check\.py --base \"\$CHECK_BASE\" --component {component}\n",
            )
        # Their job must run whenever one of them is selected.
        packages = [{"Dir": str(check.ROOT / "web"), "ImportPath": "example.com/web"}]
        for changed in (["web/app.js"], ["web/embed.go"], ["scripts/check.py"]):
            plan = check.make_plan(changed, packages)
            self.assertTrue(plan["frontend"] or plan["go_packages"])
            self.assertTrue(plan["build"])

    def test_run_pattern_is_anchored_and_escaped(self):
        self.assertEqual(shards.test_pattern(["TestA", "Test.B"]), "^(TestA|Test\\.B)$")

    def test_test_list_excludes_benchmarks_and_package_summary(self):
        output = "Test\nExample\nFuzz\nTestOne\nExampleOne\nFuzzOne\nBenchmarkOne\nok\texample.com/mod\t0.1s\n"
        self.assertEqual(
            shards.parse_test_list(output),
            ["Test", "Example", "Fuzz", "TestOne", "ExampleOne", "FuzzOne"],
        )

    def test_only_failed_top_level_tests_are_retried(self):
        events = [
            {"Action": "fail", "Test": "TestOne/subtest"},
            {"Action": "fail", "Test": "TestOne"},
            {"Action": "pass", "Test": "TestTwo"},
            {"Action": "fail", "Package": "example.com/mod"},
        ]
        failed = shards.failed_top_level_tests(events)
        self.assertEqual(failed, ["TestOne"])
        self.assertFalse(shards.has_package_failure(events, failed))

    def test_panic_is_a_package_failure_even_when_attributed_to_a_test(self):
        for test in ("TestPanic", "TestPanic/subtest", ""):
            with self.subTest(test=test):
                events = [{"Action": "output", "Test": test, "Output": "panic: broken\n"}]
                self.assertTrue(shards.has_package_failure(events, ["TestPanic"]))

    def test_simulated_output_from_a_passing_test_is_not_a_package_failure(self):
        for output in (
            "2026/12/11 10:33:58 ext test: fatal error: simulated crash\n",
            "panic: simulated crash\n",
        ):
            with self.subTest(output=output):
                events = [{"Action": "output", "Test": "TestPassing", "Output": output}]
                self.assertFalse(shards.has_package_failure(events, ["TestActualFailure"]))

    def test_timestamped_simulated_fatal_log_is_not_a_runtime_failure(self):
        events = [{
            "Action": "output",
            "Test": "TestExtensionCrash",
            "Output": "2026/12/11 10:33:58 ext test: fatal error: simulated crash\n",
        }]
        self.assertFalse(shards.has_package_failure(events, ["TestExtensionCrash"]))


class ParallelTests(unittest.TestCase):
    def test_other_packages_share_the_retry_runner_and_all_failures_are_reported(self):
        def run(command, **kwargs):
            self.assertIn("--allow-empty", command)
            package = command[command.index("--package") + 1]
            return subprocess.CompletedProcess(command, int(package != "example.com/ok"), stdout="")

        with mock.patch.object(check.subprocess, "run", side_effect=run), contextlib.redirect_stdout(io.StringIO()):
            check.run_other_packages(["example.com/ok"])
            with self.assertRaisesRegex(check.CheckError, "example.com/one, example.com/two"):
                check.run_other_packages(["example.com/two", "example.com/ok", "example.com/one"])

    def test_failed_browser_suite_fails_the_gate_after_the_others_ran(self):
        def run(suite, limit, *, env):
            return subprocess.CompletedProcess([], int(suite == "bad.mjs"), stdout="# pass 1\n# skipped 0\n")

        with (
            mock.patch.object(check, "run_browser_suite", side_effect=run) as started,
            contextlib.redirect_stdout(io.StringIO()),
            self.assertRaisesRegex(check.CheckError, "bad.mjs"),
        ):
            check.run_browser_suites(["bad.mjs", "good.mjs"], env={})
        self.assertEqual(started.call_count, 2)

    def test_a_suite_that_skipped_itself_fails_the_gate(self):
        for output, reason in (("", "ran no test"), ("# pass 0\n# skipped 3\n", "ran no test"), ("ℹ pass 1\nℹ skipped 2\n", "skipped 2")):
            with (
                self.subTest(output),
                mock.patch.object(check, "run_browser_suite", return_value=subprocess.CompletedProcess([], 0, stdout=output)),
                contextlib.redirect_stdout(io.StringIO()),
                self.assertRaisesRegex(check.CheckError, f"idle.mjs {reason}"),
            ):
                check.run_browser_suites(["idle.mjs"], env={})
        allowed = next(iter(check.ALLOWED_BROWSER_SKIPS))
        self.assertEqual(check.idle_browser_suite(allowed, "# pass 1\n# skipped 1\n"), "")

    def test_an_unregistered_browser_suite_fails_the_gate(self):
        with tempfile.TemporaryDirectory() as root:
            tests = Path(root) / "scripts" / "test" / "nested"
            tests.mkdir(parents=True)
            (tests / "helper.mjs").write_text("process.env.COLLIE_TEST_PLAYWRIGHT;\n")
            (tests / "plain.test.mjs").write_text('import "node:test";\n')
            with mock.patch.object(check, "ROOT", Path(root)):
                check.check_browser_registration()
                for source in ('import { chromium } from "playwright";', 'require("playwright-core")', "await import('@playwright/test')"):
                    with self.subTest(source):
                        direct = tests / "direct.test.mjs"
                        direct.write_text(source + "\n")
                        with self.assertRaisesRegex(check.CheckError, "scripts/test/nested/direct.test.mjs"):
                            check.check_browser_registration()
                        direct.unlink()
                (tests / "panel.test.mjs").write_text('import { open } from "./helper.mjs";\n')
                with self.assertRaisesRegex(check.CheckError, "scripts/test/nested/panel.test.mjs"):
                    check.check_browser_registration()
                with mock.patch.dict(check.UNREGISTERED_BROWSER_TESTS, {"scripts/test/nested/panel.test.mjs": "reason"}):
                    check.check_browser_registration()

    def test_every_browser_suite_is_registered_once_and_exists(self):
        check.check_browser_registration()
        registered = (*check.BROWSER_TESTS, *check.DAILY_BROWSER_TESTS, *check.UNREGISTERED_BROWSER_TESTS)
        self.assertEqual(len(set(registered)), len(registered))
        for name in registered:
            self.assertTrue((check.ROOT / name).is_file(), name)
        self.assertLessEqual(check.CDP_BROWSER_TESTS | set(check.ALLOWED_BROWSER_SKIPS), set(registered))
        self.assertTrue(all(check.UNREGISTERED_BROWSER_TESTS.values()))


class ReuseTests(unittest.TestCase):
    TREE = "a" * 40
    REPO = "example/project"

    def plan(self, **changes):
        return {**check.full_plan([], [package("example.com/other")]), **changes}

    def green_run(self, **changes):
        return {
            "id": 7, "html_url": "https://example.com/runs/7", "path": ci_reuse.WORKFLOW_PATH,
            "event": "push", "status": "completed", "conclusion": "success",
            "head_repository": {"full_name": self.REPO}, "head_commit": {"tree_id": self.TREE},
            **changes,
        }

    def find(self, run, earlier, needed=None, expired=False):
        def gh(*args):
            if args[0] == "run":
                Path(args[args.index("--dir") + 1], ci_reuse.PLAN_FILE).write_text(json.dumps(earlier))
                return ""
            if "/artifacts?" in args[1]:
                self.assertIn(ci_reuse.artifact_name(self.TREE), args[1])
                return json.dumps({"artifacts": [{"expired": expired, "workflow_run": {"id": 7}}]})
            return json.dumps(run)

        with mock.patch.object(ci_reuse, "gh", side_effect=gh):
            return ci_reuse.find(self.REPO, self.TREE, needed or self.plan())

    def test_green_run_of_the_same_tree_is_reused(self):
        self.assertEqual(self.find(self.green_run(), self.plan()), "https://example.com/runs/7")

    def test_only_a_whole_green_push_run_of_this_tree_counts(self):
        for changes in (
            {"conclusion": "failure"},
            {"conclusion": "cancelled"},
            {"status": "in_progress", "conclusion": None},
            {"event": "workflow_dispatch"},
            {"path": ".github/workflows/other.yml"},
            {"head_repository": {"full_name": "someone/fork"}},
            {"head_commit": {"tree_id": "b" * 40}},
        ):
            with self.subTest(changes):
                self.assertEqual(self.find(self.green_run(**changes), self.plan()), "")
        self.assertEqual(self.find(self.green_run(), self.plan(), expired=True), "")

    def test_a_narrower_earlier_plan_is_not_reused(self):
        for changes in ({"build": False}, {"internal_duomu": False}, {"frontend": False}, {"larkx": False}, {"go_packages": []}):
            with self.subTest(changes):
                self.assertEqual(self.find(self.green_run(), self.plan(**changes)), "")
        needed = self.plan(frontend=False, go_packages=[])
        self.assertTrue(self.find(self.green_run(), self.plan(frontend=False), needed))

    def test_lookup_failure_runs_the_checks(self):
        output, errors = io.StringIO(), io.StringIO()
        with tempfile.TemporaryDirectory(prefix="go-reuse-test-") as directory:
            plan = Path(directory) / "plan.json"
            plan.write_text(json.dumps(self.plan()))
            with (
                mock.patch.object(ci_reuse, "gh", side_effect=subprocess.TimeoutExpired("gh", 30)),
                contextlib.redirect_stdout(output), contextlib.redirect_stderr(errors),
            ):
                self.assertEqual(ci_reuse.main(["--repo", self.REPO, "--tree", self.TREE, "--plan", str(plan)]), 0)
        self.assertEqual(output.getvalue(), "")
        self.assertIn("running the checks", errors.getvalue())


class ReleaseGateTests(unittest.TestCase):
    """Real repositories; only the GitHub answers are simulated."""

    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="release-gate-test-")
        self.addCleanup(scratch.cleanup)
        self.origin, self.work = Path(scratch.name, "origin"), Path(scratch.name, "work")
        self.git("init", "--quiet", "--bare", "--initial-branch=main", str(self.origin), cwd=scratch.name)
        self.git("clone", "--quiet", str(self.origin), str(self.work), cwd=scratch.name)
        self.commits = [self.commit(f"change {index}") for index in range(4)]
        self.git("push", "--quiet", "origin", "HEAD:refs/heads/main")
        self.states = {"go.yml": ["success"], "web-e2e.yml": ["success"]}
        self.asked = []
        self.branch_green = set()  # commits a push to some other branch passed
        self.on_wait = lambda seconds: None

    def change(self, path):
        target = self.work / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(target.name + str(len(list(self.work.rglob("*")))), encoding="utf-8")
        self.git("add", "-A")
        commit = self.commit(f"change {path}")
        self.git("push", "--quiet", "origin", "HEAD:refs/heads/main")
        return commit

    def git(self, *args, cwd=None):
        identity = ("-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
                    "-c", "tag.gpgsign=false", "-c", "core.hooksPath=/dev/null")
        return subprocess.run(["git", *identity, *args], cwd=cwd or self.work, check=True, text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE).stdout.strip()

    def commit(self, message):
        self.git("commit", "--quiet", "--allow-empty", "-m", message)
        return self.git("rev-parse", "HEAD")

    def release(self, revision):
        self.git("push", "--quiet", "origin", f"{revision}:refs/heads/release")

    def tag(self, name, revision):
        self.git("tag", "-a", name, revision, "-m", name)
        self.git("push", "--quiet", "origin", f"refs/tags/{name}")

    def decide(self, revision, wait_seconds=0):
        def runs(repo, workflow):
            self.asked.append(workflow)
            answers = self.states[workflow]
            answer = answers.pop(0) if len(answers) > 1 else answers[0]
            if isinstance(answer, str):
                answer = {revision: answer}
            return {commit: (state, "https://example.com/run") for commit, state in answer.items()}

        def branch_pass(repo, workflow, commit):
            self.assertEqual(workflow, "web-e2e.yml")
            return "https://example.com/branch" if commit in self.branch_green else ""

        previous = os.getcwd()
        os.chdir(self.work)
        try:
            with (
                mock.patch.object(release_gate, "main_runs", side_effect=runs),
                mock.patch.object(release_gate, "branch_pass", side_effect=branch_pass),
                mock.patch.object(release_gate, "time", mock.Mock(monotonic=time.monotonic, sleep=self.on_wait)),
                contextlib.redirect_stderr(io.StringIO()),
            ):
                return release_gate.decide("example/project", revision, wait_seconds)
        finally:
            os.chdir(previous)

    def test_an_older_green_main_commit_can_be_released_while_main_moves_on(self):
        self.tag("v2026.0101.9", self.commits[0])
        self.tag("v2026.0101.10", self.commits[1])
        self.release(self.commits[2])
        self.assertTrue(self.decide(self.commits[2]))
        self.assertEqual(self.asked, ["go.yml", "web-e2e.yml"])

    def test_a_replaced_tip_is_left_to_the_newer_run(self):
        self.release(self.commits[2])
        self.release(self.commits[3])
        self.assertFalse(self.decide(self.commits[2]))
        self.assertEqual(self.asked, [])

    def test_commits_outside_main_are_refused(self):
        outside = self.commit("never merged")
        self.release(outside)
        with self.assertRaisesRegex(release_gate.Refused, "not on main"):
            self.decide(outside)

    def test_going_back_behind_the_last_release_is_refused(self):
        self.tag("v2026.0101.9", self.commits[0])
        self.tag("v2026.0101.10", self.commits[2])
        self.release(self.commits[1])
        with self.assertRaisesRegex(release_gate.Refused, "v2026.0101.10"):
            self.decide(self.commits[1])

    def test_an_interrupted_release_of_the_same_commit_can_resume(self):
        self.tag("v2026.0101.1", self.commits[2])
        self.release(self.commits[2])
        self.assertTrue(self.decide(self.commits[2]))

    def test_every_check_must_be_green_on_main(self):
        self.release(self.commits[2])
        for workflow, state in (
            ("go.yml", "failure"), ("go.yml", "cancelled"), ("go.yml", {}), ("go.yml", "running"),
            ("web-e2e.yml", "failure"), ("web-e2e.yml", "cancelled"), ("web-e2e.yml", {}), ("web-e2e.yml", "running"),
        ):
            with self.subTest(workflow=workflow, state=state):
                self.states = {"go.yml": ["success"], "web-e2e.yml": ["success"], workflow: [state]}
                with self.assertRaisesRegex(release_gate.Refused, workflow):
                    self.decide(self.commits[2], wait_seconds=-1)

    def test_a_later_documentation_commit_does_not_vouch_for_unfinished_code(self):
        code = self.change("web/app.js")
        docs = self.change("docs/guide.md")
        self.release(docs)
        for state, accepted in (("failure", False), ("running", False), ("success", True)):
            with self.subTest(state):
                self.states = {"go.yml": [{docs: "success"}], "web-e2e.yml": [{code: state}]}
                if accepted:
                    self.assertTrue(self.decide(docs, wait_seconds=-1))
                else:
                    with self.assertRaisesRegex(release_gate.Refused, "web-e2e.yml"):
                        self.decide(docs, wait_seconds=-1)
        # The code changed again, but nothing replayed it.
        latest = self.change("web/app.js")
        self.release(latest)
        self.states = {"go.yml": ["success"], "web-e2e.yml": [{code: "success"}]}
        with self.assertRaisesRegex(release_gate.Refused, "no run covers the latest changes"):
            self.decide(latest)

    def test_the_same_commit_need_not_replay_again_on_main(self):
        code = self.change("web/app.js")
        self.release(code)
        self.branch_green = {code}
        # Still running, not started yet, and not started with an older run on record.
        for runs in ({code: "running"}, {}, {self.commits[3]: "success"}):
            with self.subTest(runs):
                self.states["web-e2e.yml"] = [runs]
                self.assertTrue(self.decide(code, wait_seconds=-1))
        docs = self.change("docs/guide.md")
        self.release(docs)
        self.states["web-e2e.yml"] = [{code: "running"}]
        self.assertTrue(self.decide(docs, wait_seconds=-1))

    def test_a_branch_run_does_not_outweigh_main_or_speak_for_a_merge(self):
        code = self.change("web/app.js")
        self.release(code)
        self.branch_green = {code}
        for runs in ({code: "failure"}, {code: "timed_out"}, {code: "cancelled"}):
            with self.subTest(runs):
                self.states["web-e2e.yml"] = [runs]
                with self.assertRaisesRegex(release_gate.Refused, "web-e2e.yml"):
                    self.decide(code, wait_seconds=-1)
        # The branch was green, main had moved on, and the merge has both changes.
        self.git("checkout", "--quiet", "-b", "side", self.commits[3])
        (self.work / "web").mkdir(exist_ok=True)
        (self.work / "web/side.js").write_text("side", encoding="utf-8")
        self.git("add", "-A")
        side = self.commit("side change")
        self.git("checkout", "--quiet", "main")
        self.git("merge", "--quiet", "--no-ff", "--no-edit", side)
        merged = self.git("rev-parse", "HEAD")
        self.git("push", "--quiet", "origin", "main")
        self.release(merged)
        self.branch_green = {code, side}
        self.states["web-e2e.yml"] = [{code: "success"}]
        with self.assertRaisesRegex(release_gate.Refused, "no run covers the latest changes"):
            self.decide(merged, wait_seconds=-1)

    def test_only_a_go_run_on_main_counts(self):
        self.release(self.commits[2])
        self.branch_green = {self.commits[2]}
        self.states["go.yml"] = ["running"]
        with self.assertRaisesRegex(release_gate.Refused, "go.yml"):
            self.decide(self.commits[2], wait_seconds=-1)

    def replay(self, **changes):
        return {
            "html_url": "https://example.com/branch", "path": ".github/workflows/web-e2e.yml", "head_branch": "topic",
            "event": "push", "status": "completed", "conclusion": "success", "run_attempt": 1,
            "head_sha": "abc", "head_repository": {"full_name": "example/project"}, **changes,
        }

    def branch_pass(self, *runs, total=None):
        answer = json.dumps({"total_count": len(runs) if total is None else total, "workflow_runs": runs})
        with mock.patch.object(release_gate, "output", return_value=answer) as asked:
            url = release_gate.branch_pass("example/project", "web-e2e.yml", "abc")
        path, query = asked.call_args.args[-1].split("?")
        self.assertEqual(path, "repos/example/project/actions/workflows/web-e2e.yml/runs")
        # A filter by result or branch would hide the runs that speak against the commit.
        self.assertEqual(set(query.split("&")), {"head_sha=abc", "per_page=100"})
        return url

    def test_a_green_branch_run_counts_beside_the_first_main_run(self):
        main = self.replay(head_branch="main", status="in_progress", conclusion=None)
        for runs in ([self.replay()], [main, self.replay()], [self.replay(event="pull_request"), self.replay()]):
            self.assertEqual(self.branch_pass(*runs), "https://example.com/branch")

    def test_only_a_green_push_of_this_commit_and_workflow_counts(self):
        self.assertEqual(self.branch_pass(), "")
        for changes in (
            {"path": ".github/workflows/go.yml"}, {"event": "pull_request"}, {"event": "workflow_dispatch"},
            {"head_sha": "def"}, {"head_repository": {"full_name": "someone/fork"}},
            {"conclusion": "failure"}, {"conclusion": "timed_out"}, {"conclusion": "cancelled"},
            {"conclusion": "skipped"}, {"status": "in_progress", "conclusion": None},
        ):
            with self.subTest(changes):
                self.assertEqual(self.branch_pass(self.replay(**changes)), "")

    def test_any_other_run_that_is_not_green_leaves_it_to_main(self):
        green = self.replay()
        for changes in (
            {"conclusion": "failure"}, {"conclusion": "timed_out"}, {"conclusion": "cancelled"},
            {"status": "in_progress", "conclusion": None, "run_attempt": 2},
            {"event": "pull_request", "conclusion": "failure"},
        ):
            other = self.replay(head_branch="second", **changes)
            with self.subTest(changes):
                self.assertEqual(self.branch_pass(other, green), "")
                # Listed by first start, so a failed re-run may come after a newer green run.
                self.assertEqual(self.branch_pass(green, other), "")
        self.assertEqual(self.branch_pass(green, total=101), "")

    def test_a_retried_or_finished_main_run_is_not_bypassed(self):
        for changes in (
            {"status": "in_progress", "conclusion": None, "run_attempt": 2},
            {"status": "queued", "conclusion": None, "run_attempt": 2},
            {"conclusion": "failure"}, {"conclusion": "timed_out"},
        ):
            with self.subTest(changes):
                self.assertEqual(self.branch_pass(self.replay(head_branch="main", **changes), self.replay()), "")

    def test_a_failed_branch_lookup_waits_for_main(self):
        def check(state):
            errors = io.StringIO()
            with (
                mock.patch.object(release_gate, "main_runs", return_value={self.commits[2]: (state, "main run")}),
                mock.patch.object(release_gate, "newest", return_value=self.commits[2]),
                mock.patch.object(release_gate, "output", side_effect=answers),
                contextlib.redirect_stderr(errors),
            ):
                result = release_gate.check_state("example/project", "web-e2e.yml", True, self.commits[2])
            self.assertIn("relying on main", errors.getvalue())
            return result

        for lookup in (
            subprocess.CalledProcessError(1, "gh"), subprocess.TimeoutExpired("gh", 120), "not json", "{}",
            json.dumps({"total_count": 1, "workflow_runs": [self.replay(head_sha=self.commits[2], head_repository=None)]}),
        ):
            with self.subTest(lookup):
                answers = ["", lookup]  # nothing changed since that run, then the lookup
                self.assertEqual(check("running"), ("running", "main run"))

    def test_checks_accepted_from_a_branch_do_the_same_on_every_branch(self):
        for workflow, filtered in release_gate.CHECKS:
            if filtered:
                text = (check.ROOT / ".github/workflows" / workflow).read_text(encoding="utf-8")
                jobs = text[text.index("\njobs:"):]
                for condition in ("if:", "github.", "continue-on-error", "GITHUB_"):
                    self.assertNotIn(condition, jobs)

    def test_waiting_ends_when_a_newer_tip_arrives(self):
        self.release(self.commits[2])
        self.states["go.yml"] = ["running"]
        self.on_wait = lambda seconds: self.release(self.commits[3])
        self.assertFalse(self.decide(self.commits[2], wait_seconds=60))
        self.assertEqual(self.asked, ["go.yml"])

    def test_main_checks_start_from_the_newest_green_commit(self):
        first, broken, docs = self.change("a.go"), self.change("b.go"), self.change("docs/c.md")
        # Main was fast-forwarded to a merge that has the old tip as its second parent.
        self.git("checkout", "--quiet", "-b", "side", self.commits[0])
        self.git("merge", "--quiet", "--no-ff", "--no-edit", docs)
        merged = self.git("rev-parse", "HEAD")
        previous = os.getcwd()
        os.chdir(self.work)
        self.addCleanup(os.chdir, previous)
        states = {first: "success", broken: "failure", docs: "running", merged: "success"}
        for revision, expected in ((merged, first), (docs, first), (first, "")):
            with mock.patch.object(ci_runs, "main_runs", return_value={c: (s, "") for c, s in states.items()}):
                self.assertEqual(ci_runs.proven_base("example/project", revision), expected)
        states[docs] = "success"
        with mock.patch.object(ci_runs, "main_runs", return_value={c: (s, "") for c, s in states.items()}):
            self.assertEqual(ci_runs.proven_base("example/project", merged), docs)

    def test_the_signing_job_runs_nothing_before_the_gate(self):
        workflow = (check.ROOT / ".github/workflows/publish-release.yml").read_text(encoding="utf-8")
        gate = workflow[workflow.index("  gate:"):workflow.index("  publish:")]
        publish = workflow[workflow.index("  publish:"):workflow.index("  backfill:")]
        for forbidden in ("secrets.", "environment:", ": write", "ref: ${{ github.event.workflow_run.head_sha }}"):
            self.assertNotIn(forbidden, gate)
        self.assertIn("ref: ${{ github.event.repository.default_branch }}", gate)
        self.assertIn("    needs: gate\n    if: needs.gate.outputs.state == 'ready'\n", publish)
        self.assertIn("internal/duomu/**", release_gate.covered_paths("web-e2e.yml"))

    def test_a_release_that_waited_its_turn_checks_that_it_is_still_the_newest(self):
        workflow = (check.ROOT / ".github/workflows/publish-release.yml").read_text(encoding="utf-8")
        step = workflow[workflow.index("      - name: Select next version for the release tip"):]
        script = re.sub(r"(?m)^ {10}", "", step[step.index("run: |\n") + len("run: |\n"):].split("\n      - ")[0])
        tools = self.work.parent / "bin"
        tools.mkdir()
        (tools / "node").write_text("#!/bin/sh\necho v2026.0101.5\n", encoding="utf-8")
        (tools / "node").chmod(0o755)
        output = self.work.parent / "output"
        self.git("checkout", "--quiet", self.commits[2])
        for tip, expected in ((self.commits[2], "value=v2026.0101.5\n"), (self.commits[3], "")):
            self.release(tip)
            output.write_text("", encoding="utf-8")
            subprocess.run(["bash", "-c", script], cwd=self.work, check=True, stdout=subprocess.DEVNULL, env={
                **os.environ, "PATH": f"{tools}{os.pathsep}{os.environ['PATH']}", "GITHUB_OUTPUT": str(output)})
            self.assertEqual(output.read_text(encoding="utf-8"), expected)

    def test_notes_never_share_the_queue_of_releases_and_nothing_queued_is_dropped(self):
        workflow = (check.ROOT / ".github/workflows/publish-release.yml").read_text(encoding="utf-8")
        self.assertNotRegex(workflow, r"(?m)^concurrency:")
        jobs = dict(re.findall(r"(?ms)^  (\w+):\n(.*?)(?=^  \w+:\n|\Z)", workflow[workflow.index("\njobs:\n") + 7:]))
        groups = {}
        for name in ("publish", "notes", "backfill"):
            setting = re.search(r"\n    concurrency:\n((?:      .*\n)+)", jobs[name]).group(1)
            self.assertIn("      cancel-in-progress: false\n      queue: max\n", setting)
            groups[name] = re.search(r"group: (.+)", setting).group(1)
        self.assertEqual(groups["notes"], groups["backfill"])
        self.assertNotEqual(groups["notes"], groups["publish"])
        self.assertNotIn("concurrency:", jobs["gate"])

    def test_running_checks_are_awaited(self):
        self.release(self.commits[2])
        self.states = {"go.yml": ["running", "running", "success"], "web-e2e.yml": ["running", "success"]}
        self.assertTrue(self.decide(self.commits[2], wait_seconds=60))


class RetryIntegrationTests(unittest.TestCase):
    def run_shards(self, root, extra_args=None):
        output = io.StringIO()
        args = ["--package", ".", *(extra_args or [])]
        with mock.patch.object(shards, "ROOT", root):
            with mock.patch.dict(os.environ, {"GITHUB_ACTIONS": "false"}):
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
                    returncode = shards.main(args)
        return returncode, output.getvalue()

    def test_failed_test_recovers_without_rerunning_passing_test(self):
        source = r'''package shardtest

import (
    "errors"
    "os"
    "testing"
)

func TestFlaky(t *testing.T) {
    data, err := os.ReadFile("attempt")
    if err != nil && !errors.Is(err, os.ErrNotExist) {
        t.Fatal(err)
    }
    if len(data) == 0 {
        if err := os.WriteFile("attempt", []byte("failed"), 0o600); err != nil {
            t.Fatal(err)
        }
        t.Fatal("first attempt fails")
    }
}

func TestStable(t *testing.T) {
    file, err := os.OpenFile("stable.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
    if err != nil {
        t.Fatal(err)
    }
    if _, err := file.WriteString("ran\n"); err != nil {
        t.Fatal(err)
    }
    if err := file.Close(); err != nil {
        t.Fatal(err)
    }
}
'''
        # Keep the temporary module alive long enough to inspect its counter files.
        with tempfile.TemporaryDirectory(prefix="go-shard-test-") as directory:
            root = Path(directory)
            (root / "go.mod").write_text("module example.com/shardtest\n\ngo 1.25.0\n")
            (root / "shard_test.go").write_text(source)
            returncode, output = self.run_shards(root)
            self.assertEqual(returncode, 0, output)
            self.assertIn("Retrying 1 failed test(s) once: TestFlaky", output)
            self.assertIn("flaky Go tests passed on retry", output)
            self.assertNotIn("::warning", output)
            self.assertEqual((root / "stable.log").read_text(), "ran\n")

    def test_all_processes_of_a_shard_run_and_failures_are_retried_together(self):
        source = "package shardtest\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n" + "".join(f"""
func TestFlaky{index}(t *testing.T) {{
\tif _, err := os.Stat("attempt{index}"); err != nil {{
\t\tos.WriteFile("attempt{index}", nil, 0o600)
\t\tt.Fatal("first attempt fails")
\t}}
}}
""" for index in range(3))
        with tempfile.TemporaryDirectory(prefix="go-shard-test-") as directory:
            root = Path(directory)
            (root / "go.mod").write_text("module example.com/shardtest\n\ngo 1.25.0\n")
            (root / "shard_test.go").write_text(source)
            returncode, output = self.run_shards(root, ["--procs", "3"])
            self.assertEqual(returncode, 0, output)
            self.assertIn("3 of 3 test(s) in 3 process(es)", output)
            self.assertIn("Retrying 3 failed test(s) once: TestFlaky0, TestFlaky1, TestFlaky2", output)

    def test_panic_in_one_process_is_not_retried(self):
        source = """package shardtest

import "testing"

func TestPanics(t *testing.T) { panic("boom") }
func TestStable(t *testing.T) {}
"""
        with tempfile.TemporaryDirectory(prefix="go-shard-test-") as directory:
            root = Path(directory)
            (root / "go.mod").write_text("module example.com/shardtest\n\ngo 1.25.0\n")
            (root / "shard_test.go").write_text(source)
            returncode, output = self.run_shards(root, ["--procs", "2"])
            self.assertNotEqual(returncode, 0)
            self.assertIn("not retrying", output)

    def test_parallel_processes_keep_retry_state_and_output_isolated(self):
        source = r'''package shardtest

import (
    "os"
    "testing"
)

func TestFlaky__NAME__(t *testing.T) {
    if _, err := os.Stat("attempt"); err == nil {
        return
    } else if !os.IsNotExist(err) {
        t.Fatal(err)
    }
    if err := os.WriteFile("attempt", []byte("__NAME__"), 0o600); err != nil {
        t.Fatal(err)
    }
    t.Fatal("first attempt fails")
}
'''
        with tempfile.TemporaryDirectory(prefix="go-shard-parallel-") as directory:
            cases = []
            for name in ("One", "Two"):
                root = Path(directory) / name
                scripts = root / "scripts"
                scripts.mkdir(parents=True)
                (scripts / "go_test_shards.py").write_text(Path(shards.__file__).read_text())
                (root / "go.mod").write_text(f"module example.com/shard{name}\n\ngo 1.25.0\n")
                (root / "shard_test.go").write_text(source.replace("__NAME__", name))
                cases.append((name, root))

            def invoke(case):
                _, root = case
                env = dict(os.environ, GITHUB_ACTIONS="false")
                return subprocess.run(
                    [sys.executable, str(root / "scripts" / "go_test_shards.py"), "--package", "."],
                    cwd=root,
                    env=env,
                    text=True,
                    stdout=subprocess.PIPE,
                    stderr=subprocess.STDOUT,
                    timeout=60,
                )

            with ThreadPoolExecutor(max_workers=2) as pool:
                results = list(pool.map(invoke, cases))

            for index, ((name, root), result) in enumerate(zip(cases, results)):
                other = cases[1 - index][0]
                self.assertEqual(result.returncode, 0, result.stdout)
                self.assertIn(f"Retrying 1 failed test(s) once: TestFlaky{name}", result.stdout)
                self.assertNotIn(f"TestFlaky{other}", result.stdout)
                self.assertEqual((root / "attempt").read_text(), name)

    def test_persistent_failure_still_fails_after_one_retry(self):
        source = '''package shardtest

import "testing"

func TestPersistent(t *testing.T) {
    t.Fatal("still broken")
}
'''
        with tempfile.TemporaryDirectory(prefix="go-shard-test-") as directory:
            root = Path(directory)
            (root / "go.mod").write_text("module example.com/shardtest\n\ngo 1.25.0\n")
            (root / "shard_test.go").write_text(source)
            returncode, output = self.run_shards(root)
            self.assertNotEqual(returncode, 0)
            self.assertEqual(output.count("Retrying 1 failed test(s) once"), 1)
            self.assertIn("still fail after one retry", output)

    def test_empty_package_requires_explicit_opt_in(self):
        with tempfile.TemporaryDirectory(prefix="go-shard-test-") as directory:
            root = Path(directory)
            (root / "go.mod").write_text("module example.com/shardtest\n\ngo 1.25.0\n")
            (root / "doc.go").write_text("package shardtest\n")
            returncode, output = self.run_shards(root)
            self.assertEqual(returncode, 1)
            self.assertIn("no Go tests", output)
            returncode, output = self.run_shards(root, ["--allow-empty"])
            self.assertEqual(returncode, 0, output)
            self.assertIn("No tests found", output)


if __name__ == "__main__":
    unittest.main()
