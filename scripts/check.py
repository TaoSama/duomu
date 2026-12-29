#!/usr/bin/env python3
"""Run the full repository gate or select checks from files changed since a Git revision."""

import argparse
import concurrent.futures
import glob
import json
import os
import shlex
import subprocess
import sys
import tempfile
import time
from pathlib import Path

from go_test_shards import assign, isolated_test_env, positive_int

ROOT = Path(__file__).resolve().parent.parent
MODULE = (ROOT / "go.mod").read_text(encoding="utf-8").splitlines()[0].split()[1]
INTERNAL_DUOMU = MODULE + "/internal/duomu"
TEST_PROCS = 4
COMPONENTS = ("all", "build", "internal", "other", "frontend", "frontend-unit", "browser")
# Seconds per browser suite, measured in CI. Only used to balance shards.
BROWSER_WEIGHTS = ROOT / "scripts" / "browser_test_weights.json"
DEFAULT_BROWSER_WEIGHT = 20
# Each suite drives its own Chromium. More of them starve a four-core runner.
BROWSER_PROCS = 3
BROWSER_TESTS = (
    "scripts/test/global-search-browser.test.mjs",
    "scripts/test/message-toolbar-browser.test.mjs",
    "scripts/test/side-message-toolbar-browser.test.mjs",
    "scripts/test/inbox-message-hotspots-browser.test.mjs",
    "scripts/test/inbox-urgent-mention-browser.test.mjs",
    "scripts/test/inbox-draft-reply-target-browser.test.mjs",
    "scripts/test/inbox-profile-browser.test.mjs",
    "scripts/test/ext-usage-market-browser.test.mjs",
    "scripts/test/header-status-fresh-timeout-browser.test.mjs",
    "scripts/test/icon-tooltip-browser.test.mjs",
    "scripts/test/router-failover-banner-browser.test.mjs",
    "scripts/test/top-status-alert-banner-browser.test.mjs",
    "scripts/test/top-status-alert-sse-browser.test.mjs",
    "scripts/test/state-patch-browser.test.mjs",
    "scripts/test/dock-badge-browser.test.mjs",
    "scripts/test/conv-retry-browser.test.mjs",
    "scripts/test/mobile-send-first-tap-browser.test.mjs",
    "scripts/test/mobile-topbar-layout-browser.test.mjs",
    "scripts/test/foldable-source-policies-browser.test.mjs",
    "scripts/test/foldable-topbar-responsive-browser.test.mjs",
    "scripts/test/narrow-column-content-browser.test.mjs",
    "scripts/test/fold-sidebar-default-hidden-browser.test.mjs",
    "scripts/test/mobile-5tab-browser.test.mjs",
    "scripts/test/mobile-5tab-regressions-browser.test.mjs",
    "scripts/test/mobile-tab-shell-browser.test.mjs",
    "scripts/test/chat-rendering-browser.test.mjs",
    "scripts/test/chat-press-hold-browser.test.mjs",
    "scripts/test/chat-row-patch-browser.test.mjs",
    "scripts/test/composer-draft-flush-browser.test.mjs",
    "scripts/test/mobile-more-timer-badge-browser.test.mjs",
    "scripts/test/mobile-update-bar-browser.test.mjs",
    "scripts/test/page-state-classes-browser.test.mjs",
    "scripts/test/layout-reads-browser.test.mjs",
    "scripts/test/file-rows-browser.test.mjs",
    "scripts/test/offscreen-rows-browser.test.mjs",
    "scripts/test/hidden-parts-browser.test.mjs",
    "scripts/test/lark-read-body-dedup-browser.test.mjs",
    "scripts/test/inbox-emoji-doc-card-browser.test.mjs",
    "scripts/test/opt-double-click-browser.test.mjs",
    "scripts/test/model-picker-diag-browser.test.mjs",
    "scripts/test/file-reader-rich-markdown-browser.test.mjs",
    "scripts/test/preview-inline-git-diff-browser.test.mjs",
    "scripts/test/multifile-sticky-diff-browser.test.mjs",
    "scripts/test/boot-logo-loader-browser.test.mjs",
    "scripts/test/early-api-browser.test.mjs",
    "scripts/test/dir-quick-create-browser.test.mjs",
    "scripts/test/project-scope-browser.test.mjs",
    "scripts/test/overlay-dismiss-batch1-browser.test.mjs",
    "scripts/test/mobile-back-layers-browser.test.mjs",
    "scripts/test/mobile-tasks-pull-browser.test.mjs",
    "scripts/test/project-menu-launch-browser.test.mjs",
    "scripts/test/workbench-fused-v3-browser.test.mjs",
    "scripts/test/hub-ha-browser.test.mjs",
    "scripts/test/ui-audit-batch3-browser.test.mjs",
    "scripts/test/ui-audit-batch2-browser.test.mjs",
    "scripts/test/conn-popover-update-all-browser.test.mjs",
    "scripts/test/mobile-sheet-swipe-close-browser.test.mjs",
    "scripts/test/mobile-sheet-unsaved-browser.test.mjs",
    "scripts/test/thread-rail-overlap-browser.test.mjs",
    "scripts/test/query-rail-tooltip-browser.test.mjs",
    "scripts/test/ui-audit-batch6-browser.test.mjs",
    "scripts/test/mobile-clipped-text-browser.test.mjs",
    "scripts/test/mobile-load-states-browser.test.mjs",
    "scripts/test/sidebar-compact-leftovers-browser.test.mjs",
    "scripts/test/sidebar-compact-followup-browser.test.mjs",
    "scripts/test/mobile-quickview-browser.test.mjs",
    "scripts/test/sidebar-layout-browser.test.mjs",
    "scripts/test/workbench-messages-foldable-browser.test.mjs",
    "scripts/test/layout-shift-more-wb-browser.test.mjs",
    "scripts/test/today-summary-shift-browser.test.mjs",
    "scripts/test/fold-header-restore-browser.test.mjs",
    "scripts/test/inbox-loading-shift-browser.test.mjs",
    "scripts/test/layout-shift-hooks-browser.test.mjs",
    "scripts/test/layout-shift-devices-browser.test.mjs",
    "scripts/test/conn-row-hit-browser.test.mjs",
)


class CheckError(RuntimeError):
    pass


def command_string(command):
    return "+ " + shlex.join(str(part) for part in command)


def run(command, *, env=None):
    print(command_string(command), flush=True)
    subprocess.run([str(part) for part in command], cwd=ROOT, check=True, env=env)


def capture(command):
    result = subprocess.run(
        command,
        cwd=ROOT,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if result.returncode:
        raise CheckError(
            f"{command_string(command)} failed ({result.returncode})\n"
            f"{result.stdout}{result.stderr}"
        )
    return result.stdout.strip()


def list_go_packages():
    output = capture(["go", "list", "-json", "./..."])
    decoder = json.JSONDecoder()
    packages = []
    while output:
        output = output.lstrip()
        package, end = decoder.raw_decode(output)
        packages.append(package)
        output = output[end:].strip()
    return packages


def changed_files(base):
    merge_base = capture(["git", "merge-base", base, "HEAD"])
    tracked = capture(["git", "diff", "--name-only", merge_base, "--"])
    untracked = capture(["git", "ls-files", "--others", "--exclude-standard"])
    return sorted(set(tracked.splitlines() + untracked.splitlines()))


def empty_plan(changed):
    return {
        "full": False,
        "changed": changed,
        "build": False,
        "internal_duomu": False,
        "go_packages": [],
        "frontend": False,
    }


def full_plan(changed, packages):
    return {
        "full": True,
        "changed": changed,
        "build": True,
        "internal_duomu": True,
        "go_packages": sorted(
            package["ImportPath"]
            for package in packages
            if package["ImportPath"] != INTERNAL_DUOMU
        ),
        "frontend": True,
    }


FRONTEND_PATHS = ("web/", "docs/demo/")


def is_documentation(path):
    if path.startswith(("docs/privacy/", "docs/support/", "docs/demo/")):
        return False
    return (
        path.startswith(("docs/", ".claude/"))
        or ("/" not in path and path.endswith(".md"))
        or path in {".gitignore", ".gitattributes"}
    )


def is_platform_only(path):
    return path.startswith(("android/", "ios/")) or (
        path.startswith(".github/workflows/") and path != ".github/workflows/go.yml"
    )


def make_plan(changed, packages):
    if not changed:
        return empty_plan(changed)
    if all(is_documentation(path) or is_platform_only(path) for path in changed):
        return empty_plan(changed)

    # Scripts, extension assets, and unknown paths can affect more than their directory.
    if any(
        path.startswith(("scripts/", "extensions/"))
        or path in {"go.mod", "go.sum", ".github/workflows/go.yml"}
        or (not is_documentation(path) and not is_platform_only(path)
            and not path.endswith(".go") and not path.startswith(FRONTEND_PATHS))
        for path in changed
    ):
        return full_plan(changed, packages)

    by_directory = {package["Dir"]: package["ImportPath"] for package in packages}
    dependents = {package["ImportPath"]: set() for package in packages}
    for package in packages:
        imports = package.get("Imports", [])
        imports += package.get("TestImports", []) + package.get("XTestImports", [])
        for imported in imports:
            if imported in dependents:
                dependents[imported].add(package["ImportPath"])

    affected = set()
    pending = []
    for path in changed:
        if not path.endswith(".go"):
            continue
        package = by_directory.get(str(ROOT / Path(path).parent))
        if package is None:
            return full_plan(changed, packages)
        pending.append(package)
    while pending:
        package = pending.pop()
        if package in affected:
            continue
        affected.add(package)
        pending.extend(dependents.get(package, ()))

    plan = empty_plan(changed)
    plan["build"] = True
    plan["internal_duomu"] = INTERNAL_DUOMU in affected
    plan["go_packages"] = sorted(affected - {INTERNAL_DUOMU})
    plan["frontend"] = any(path.startswith(FRONTEND_PATHS) for path in changed)
    return plan


def plan_for(base):
    packages = list_go_packages()
    if base:
        return make_plan(changed_files(base), packages)
    return full_plan([], packages)


def demo_i18n_drift():
    """docs/demo ships verbatim copies of the web locale files."""
    names = {Path(path).name for path in glob.glob(str(ROOT / "web" / "i18n*.js"))}
    names |= {Path(path).name for path in glob.glob(str(ROOT / "docs" / "demo" / "i18n*.js"))}
    return sorted(
        name for name in names
        if not (ROOT / "web" / name).is_file()
        or not (ROOT / "docs" / "demo" / name).is_file()
        or (ROOT / "web" / name).read_bytes() != (ROOT / "docs" / "demo" / name).read_bytes()
    )


def run_frontend_unit(*, env=None):
    drift = demo_i18n_drift()
    if drift:
        raise CheckError("docs/demo i18n differs from web/, run sh scripts/demo.sh: " + ", ".join(drift))
    sources = sorted(glob.glob(str(ROOT / "web" / "*.js")))
    if not sources:
        raise CheckError("no web JavaScript sources found")
    for source in sources:
        run(["node", "--check", source], env=env)
    run(["node", "scripts/check-design-system.mjs"], env=env)
    mandatory = {ROOT / name for name in BROWSER_TESTS}
    tests = sorted(path for path in (ROOT / "scripts" / "test").glob("*.test.mjs") if path not in mandatory)
    if not tests:
        raise CheckError("no frontend tests found")
    run(["node", "--test", *tests], env=env)


def playwright_module():
    configured = os.environ.get("COLLIE_TEST_PLAYWRIGHT")
    if configured:
        return configured

    version = (ROOT / "scripts/test/playwright-version").read_text(encoding="utf-8").strip()
    # npm exec reuses its versioned package cache. Playwright owns the browser
    # cache and serializes downloads across concurrent worktrees.
    executable = capture([
        "npm", "exec", "--yes", "--ignore-scripts", "--prefer-offline",
        f"--package=playwright@{version}", "--call", "command -v playwright",
    ])
    cli = Path(executable).resolve(strict=True)
    run(["node", cli, "install", "--only-shell", "--no-remove", "chromium"])
    return str(cli.parent)


def browser_shard(index, count):
    weights = json.loads(BROWSER_WEIGHTS.read_text(encoding="utf-8"))
    weights = {name: weights.get(Path(name).name, DEFAULT_BROWSER_WEIGHT) for name in BROWSER_TESTS}
    return sorted(assign(BROWSER_TESTS, count, weights)[index], key=lambda name: (-weights[name], name))


def run_browser_suites(suites, *, env):
    def run_suite(suite):
        started = time.monotonic()
        result = subprocess.run(
            ["node", "--test", suite], cwd=ROOT, env=env, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        )
        return suite, result, time.monotonic() - started

    failures = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=BROWSER_PROCS) as executor:
        for future in concurrent.futures.as_completed([executor.submit(run_suite, suite) for suite in suites]):
            suite, result, seconds = future.result()
            print(f"--- {suite} ({seconds:.1f}s) ---")
            print(result.stdout, end="", flush=True)
            if result.returncode:
                failures.append(suite)
    if failures:
        raise CheckError(f"browser suite(s) failed: {', '.join(sorted(failures))}")


def run_browser_tests(*, base_env=None, shard_index=0, shard_count=1):
    with tempfile.TemporaryDirectory(prefix="duomu-browser-test-") as directory:
        demo = str(Path(directory) / "demo")
        home = Path(directory) / "home"
        home.mkdir()
        env = isolated_test_env(base_env, temp_home=home)
        run(["sh", "scripts/demo.sh"], env={**env, "DUOMU_DEMO_OUTPUT": demo})
        try:
            capture(["diff", "-qr", str(ROOT / "docs" / "demo"), demo])
        except CheckError as error:
            raise CheckError(f"docs/demo differs from the current web source. Run sh scripts/demo.sh.\n{error}") from error
        run_browser_suites(browser_shard(shard_index, shard_count), env={
            **env,
            "COLLIE_TEST_PLAYWRIGHT": playwright_module(),
            "DUOMU_TEST_DEMO_DIR": demo,
        })


def shard_command(package, *extra):
    return [sys.executable, str(ROOT / "scripts" / "go_test_shards.py"), "--package", package, *extra]


def run_internal_tests(*, env=None):
    started = time.monotonic()
    run(shard_command(INTERNAL_DUOMU, "--procs", str(TEST_PROCS)), env=env)
    print(f"internal/duomu wall time: {time.monotonic() - started:.1f}s")


def run_other_packages(packages, *, env=None):
    def run_package(package):
        return package, subprocess.run(
            shard_command(package, "--allow-empty"), cwd=ROOT, env=env, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        )

    failures = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=TEST_PROCS) as executor:
        for future in concurrent.futures.as_completed([executor.submit(run_package, name) for name in packages]):
            package, result = future.result()
            print(f"--- {package} ---")
            print(result.stdout, end="", flush=True)
            if result.returncode:
                failures.append(package)
    if failures:
        raise CheckError(f"Go test package(s) failed: {', '.join(sorted(failures))}")


def execute(plan, component, *, shard_index=0, shard_count=1):
    with tempfile.TemporaryDirectory(prefix="duomu-check-home-") as temp_home:
        env = isolated_test_env(temp_home=temp_home)
        if component in ("all", "build") and plan["build"]:
            run([sys.executable, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_go_ci.py"], env=env)
            run(["go", "build", "./..."], env=env)
            run(["go", "vet", "./..."], env=env)
            run(["go", "test", "-count=1", "./internal/testenv"], env=env)
        if component in ("all", "internal") and plan["internal_duomu"]:
            run_internal_tests(env=env)
        if component in ("all", "other") and plan["go_packages"]:
            run_other_packages(plan["go_packages"], env=env)
        if component in ("all", "frontend", "frontend-unit") and plan["frontend"]:
            run_frontend_unit(env=env)
        if component in ("all", "frontend", "browser") and plan["frontend"]:
            run_browser_tests(base_env=env, shard_index=shard_index, shard_count=shard_count)
        if component == "all" and not any(
            (plan["build"], plan["internal_duomu"], plan["go_packages"], plan["frontend"])
        ):
            print("No changed files require this gate; nothing to run.")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="", help="Git revision to compare with; empty means full")
    parser.add_argument("--component", choices=COMPONENTS, default="all")
    parser.add_argument("--plan", action="store_true", help="print the selected checks as JSON")
    parser.add_argument("--shard-index", type=int, default=0, help="zero-based shard of --component browser")
    parser.add_argument("--shard-count", type=positive_int, default=1)
    args = parser.parse_args(argv)
    if not 0 <= args.shard_index < args.shard_count:
        parser.error("--shard-index must be in [0, --shard-count)")
    if args.shard_count > 1 and args.component != "browser":
        parser.error("--shard-count applies to --component browser")

    try:
        plan = plan_for(args.base)
        if args.plan:
            print(json.dumps(plan, indent=2, sort_keys=True))
            return 0
        execute(plan, args.component, shard_index=args.shard_index, shard_count=args.shard_count)
    except (CheckError, OSError, json.JSONDecodeError, subprocess.CalledProcessError) as error:
        print(f"ERROR: {error}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("ERROR: interrupted", file=sys.stderr)
        return 130
    return 0


if __name__ == "__main__":
    sys.exit(main())
