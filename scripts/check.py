#!/usr/bin/env python3
"""Run the full repository gate or select checks from files changed since a Git revision."""

import argparse
import concurrent.futures
import glob
import json
import math
import os
import re
import shlex
import subprocess
import sys
import tempfile
import time
from pathlib import Path

from check_larkx import PROXY_KEYS
from go_test_shards import assign, isolated_test_env, positive_int
from run_and_reap import TIMED_OUT

ROOT = Path(__file__).resolve().parent.parent
MODULE = (ROOT / "go.mod").read_text(encoding="utf-8").splitlines()[0].split()[1]
INTERNAL_DUOMU = MODULE + "/internal/duomu"
TEST_PROCS = 4
COMPONENTS = ("all", "build", "comments", "internal", "other", "frontend", "frontend-unit", "browser", "browser-daily", "larkx")
# The Chinese font every computer has to measure the pages with.
CJK_FONT = "Noto Sans CJK"
CJK_FONT_PACKAGE = "fonts-noto-cjk"
# Seconds per browser suite, measured in CI. Only used to balance shards.
BROWSER_WEIGHTS = ROOT / "scripts" / "browser_test_weights.json"
DEFAULT_BROWSER_WEIGHT = 20
RUN_AND_REAP = ROOT / "scripts" / "run_and_reap.py"
# The slowest suite in 1700 runs of CI took 266 seconds. The recorded times are no base for
# a limit: they grow old, and a suite has taken six times its own. One that hangs still
# leaves the others of BROWSER_PROCS enough of the shard's time for the rest.
BROWSER_SUITE_SECONDS = 360
# From the first suite on. It starts within 90 seconds, and the job is canceled, naming
# nothing, after 600. The slowest shard that passed took 442.
BROWSER_SHARD_SECONDS = 480
# Each suite drives its own Chromium. More of them starve a four-core runner.
BROWSER_PROCS = 3
# How far a suite may be from its recorded time, in share and in seconds, before the run says so.
BROWSER_TIME_DRIFT, BROWSER_TIME_DRIFT_SECONDS = 0.25, 15
BROWSER_TESTS = (
    "scripts/test/global-search-browser.test.mjs",
    "scripts/test/main-route-browser.test.mjs",
    "scripts/test/inbox-message-hotspots-browser.test.mjs",
    "scripts/test/inbox-urgent-mention-browser.test.mjs",
    "scripts/test/inbox-draft-reply-target-browser.test.mjs",
    "scripts/test/inbox-send-refresh-input-browser.test.mjs",
    "scripts/test/inbox-pending-input-browser.test.mjs",
    "scripts/test/inbox-profile-browser.test.mjs",
    "scripts/test/ext-usage-market-browser.test.mjs",
    "scripts/test/header-status-fresh-timeout-browser.test.mjs",
    "scripts/test/router-failover-row-browser.test.mjs",
    "scripts/test/small-model-failover-hub-browser.test.mjs",
    "scripts/test/top-status-alert-banner-browser.test.mjs",
    "scripts/test/top-status-alert-sse-browser.test.mjs",
    "scripts/test/state-patch-browser.test.mjs",
    "scripts/test/state-patch-drafts-browser.test.mjs",
    "scripts/test/state-patch-signout-browser.test.mjs",
    "scripts/test/conv-retry-browser.test.mjs",
    "scripts/test/stale-error-state-browser.test.mjs",
    "scripts/test/closed-pane-record-browser.test.mjs",
    "scripts/test/mobile-send-first-tap-browser.test.mjs",
    "scripts/test/mobile-5tab-browser.test.mjs",
    "scripts/test/mobile-5tab-regressions-browser.test.mjs",
    "scripts/test/mobile-tab-shell-browser.test.mjs",
    "scripts/test/mobile-tab-fresh-browser.test.mjs",
    "scripts/test/mobile-tab-press-browser.test.mjs",
    "scripts/test/mobile-inbox-window-browser.test.mjs",
    "scripts/test/chat-rendering-browser.test.mjs",
    "scripts/test/chat-press-hold-browser.test.mjs",
    "scripts/test/chat-row-patch-browser.test.mjs",
    "scripts/test/chat-draft-send-browser.test.mjs",
    "scripts/test/chat-draft-inbox-browser.test.mjs",
    "scripts/test/composer-draft-flush-browser.test.mjs",
    "scripts/test/mobile-inbox-badge-browser.test.mjs",
    "scripts/test/lark-read-body-dedup-browser.test.mjs",
    "scripts/test/inbox-emoji-panel-browser.test.mjs",
    "scripts/test/opt-double-click-browser.test.mjs",
    "scripts/test/model-picker-diag-browser.test.mjs",
    "scripts/test/file-reader-rich-markdown-browser.test.mjs",
    "scripts/test/preview-inline-git-diff-browser.test.mjs",
    "scripts/test/early-api-browser.test.mjs",
    "scripts/test/dir-quick-create-browser.test.mjs",
    "scripts/test/project-scope-browser.test.mjs",
    "scripts/test/overlay-dismiss-batch1-browser.test.mjs",
    "scripts/test/mobile-back-layers-browser.test.mjs",
    "scripts/test/history-owned-layers-browser.test.mjs",
    "scripts/test/mobile-tasks-pull-browser.test.mjs",
    "scripts/test/project-menu-launch-browser.test.mjs",
    "scripts/test/session-archive-browser.test.mjs",
    "scripts/test/workbench-daily-brief-browser.test.mjs",
    "scripts/test/workbench-newtab-browser.test.mjs",
    "scripts/test/hub-ha-browser.test.mjs",
    "scripts/test/hub-ha-drill-browser.test.mjs",
    "scripts/test/hub-ha-fenced-page-browser.test.mjs",
    "scripts/test/mobile-tasks-page-browser.test.mjs",
    "scripts/test/conn-popover-update-all-browser.test.mjs",
    "scripts/test/mobile-sheet-swipe-close-browser.test.mjs",
    "scripts/test/mobile-sheet-edits-browser.test.mjs",
    "scripts/test/mobile-sheet-unsaved-browser.test.mjs",
    "scripts/test/ui-audit-batch6-browser.test.mjs",
    "scripts/test/mobile-load-states-browser.test.mjs",
    "scripts/test/mobile-quickview-browser.test.mjs",
    "scripts/test/workbench-ask-duomu-browser.test.mjs",
    "scripts/test/workbench-triage-answers-browser.test.mjs",
    "scripts/test/workbench-snooze-sync-browser.test.mjs",
    "scripts/test/workbench-shell-browser.test.mjs",
    "scripts/test/workbench-hosted-pages-browser.test.mjs",
    "scripts/test/workbench-today-copy-browser.test.mjs",
    "scripts/test/aside-handover-browser.test.mjs",
    "scripts/test/clipboard-rich-browser.test.mjs",
    "scripts/test/composer-shortcuts-browser.test.mjs",
    "scripts/test/crew-strip-external.test.mjs",
    "scripts/test/ext-other-trigger-ui.test.mjs",
    "scripts/test/ext-working-reaction-ui.test.mjs",
    "scripts/test/ext-footer-color-ui.test.mjs",
    "scripts/test/handover-switch-browser.test.mjs",
    "scripts/test/header-status-recovery-browser.test.mjs",
    "scripts/test/html-multifile.test.mjs",
    "scripts/test/kb-map-topics-browser.test.mjs",
    "scripts/test/kb-placement-browser.test.mjs",
    "scripts/test/kb-group-settings-browser.test.mjs",
    "scripts/test/leader-chat-navigation-browser.test.mjs",
    "scripts/test/mobile-chat-overflow.test.mjs",
    "scripts/test/mobile-dense-chat-browser.test.mjs",
    "scripts/test/mobile-msg-acts-persist-browser.test.mjs",
    "scripts/test/msg-trigger-chat-picker.test.mjs",
    "scripts/test/page-refresh-browser.test.mjs",
    "scripts/test/pending-pin-browser.test.mjs",
    "scripts/test/prompt-buttons-browser.test.mjs",
    "scripts/test/sheet-body-browser.test.mjs",
    "scripts/test/resource-alerts-browser.test.mjs",
    "scripts/test/run-pane-readers-browser.test.mjs",
    "scripts/test/share-external-browser.test.mjs",
    "scripts/test/sidebar-fresh-pin-browser.test.mjs",
    "scripts/test/sidebar-offline-browser.test.mjs",
    "scripts/test/sidebar-search-browser.test.mjs",
    "scripts/test/topic-card-message-actions-browser.test.mjs",
    "scripts/test/xfer-worker-fallback-browser.test.mjs",
    "scripts/test/scroll-e2e/scroll-e2e.test.mjs",
    "scripts/test/scroll-e2e/scroll-yank-browser.test.mjs",
    "scripts/test/activity-logs-browser.test.mjs",
    "scripts/test/cite-jump-e2e/cite-jump-e2e.test.mjs",
    "scripts/test/cite-jump-e2e/lark-reader.test.mjs",
    "scripts/test/cite-jump-e2e/new-tab.test.mjs",
    "scripts/test/feedback-browser.test.mjs",
    "scripts/test/header-status-cache-browser.test.mjs",
    "scripts/test/header-status-cache-r4-browser.test.mjs",
    "scripts/test/html-preview.test.mjs",
    "scripts/test/inbox-filters.test.mjs",
    "scripts/test/inbox-topic-feed.test.mjs",
    "scripts/test/p0-headless-e2e.test.mjs",
    "scripts/test/rich-text.test.mjs",
    "scripts/test/unified-settings-browser.test.mjs",
    "scripts/test/worker-search-ui.test.mjs",
    "scripts/test/worker-startup-ui.test.mjs",
    "scripts/test/inbox-copy-read-browser.test.mjs",
    "scripts/test/inbox-load-failure-browser.test.mjs",
    "scripts/test/inbox-preload-browser.test.mjs",
    "scripts/test/unread-window-browser.test.mjs",
    "scripts/test/conn-device-latency-browser.test.mjs",
    "scripts/test/conn-popover-actions-menu-browser.test.mjs",
    "scripts/test/thread-rail-browser.test.mjs",
    "scripts/test/touch-hit-browser.test.mjs",
    "scripts/test/demo-midnight-browser.test.mjs",
    "scripts/test/paste-cards.test.mjs",
    "scripts/test/topic-selected-first-browser.test.mjs",
    "scripts/test/page-scripts-browser.test.mjs",
    "scripts/test/today-inline-capture-browser.test.mjs",
    "scripts/test/today-capture-loss-browser.test.mjs",
    "scripts/test/today-attachment-reload-browser.test.mjs",
    "scripts/test/dock-badge-browser.test.mjs",
    "scripts/test/icon-tooltip-browser.test.mjs",
    "scripts/test/mobile-inbox-skipped-rows-browser.test.mjs",
    "scripts/test/file-rows-browser.test.mjs",
    "scripts/test/sidebar-first-screen-browser.test.mjs",
    "scripts/test/multifile-sticky-diff-browser.test.mjs",
    "scripts/test/workbench-fused-v3-browser.test.mjs",
    "scripts/test/workbench-pages-layout-browser.test.mjs",
    "scripts/test/mobile-inbox-perf-browser.test.mjs",
    "scripts/test/j-hit-overlap-browser.test.mjs",
    "scripts/test/side-message-toolbar-browser.test.mjs",
    "scripts/test/boot-logo-loader-browser.test.mjs",
    "scripts/test/offscreen-rows-browser.test.mjs",
    "scripts/test/ui-pages-phone-browser.test.mjs",
    "scripts/test/page-state-classes-browser.test.mjs",
    "scripts/test/workbench-messages-foldable-browser.test.mjs",
    "scripts/test/workbench-nav-pair-browser.test.mjs",
    "scripts/test/query-rail-tooltip-browser.test.mjs",
    "scripts/test/mobile-topbar-layout-browser.test.mjs",
    "scripts/test/leader-pin-hit-area.test.mjs",
    "scripts/test/fold-header-restore-browser.test.mjs",
    "scripts/test/chat-focus-read-browser.test.mjs",
)
# Layout, spacing and drawing effort on many screens. A defect here looks wrong but loses
# nothing, so .github/workflows/daily-layout.yml runs them once a day. A push that changes
# one of these files, or a file it imports, still runs it.
DAILY_BROWSER_TESTS = (
    "scripts/test/inbox-emoji-doc-card-browser.test.mjs",
    "scripts/test/small-model-failover-browser.test.mjs",
    "scripts/test/router-failover-banner-browser.test.mjs",
    "scripts/test/mobile-update-bar-browser.test.mjs",
    "scripts/test/message-toolbar-browser.test.mjs",
    "scripts/test/mobile-dense-settings-browser.test.mjs",
    "scripts/test/foldable-source-policies-browser.test.mjs",
    "scripts/test/foldable-topbar-responsive-browser.test.mjs",
    "scripts/test/narrow-column-content-browser.test.mjs",
    "scripts/test/fold-sidebar-default-hidden-browser.test.mjs",
    "scripts/test/fold-sidebar-search-icon-browser.test.mjs",
    "scripts/test/mobile-more-timer-badge-browser.test.mjs",
    "scripts/test/layout-reads-browser.test.mjs",
    "scripts/test/column-slide-place-browser.test.mjs",
    "scripts/test/hidden-parts-browser.test.mjs",
    "scripts/test/workbench-overview-browser.test.mjs",
    "scripts/test/mobile-control-sizes-browser.test.mjs",
    "scripts/test/settings-row-layout-browser.test.mjs",
    "scripts/test/ui-audit-batch3-browser.test.mjs",
    "scripts/test/ui-audit-batch2-browser.test.mjs",
    "scripts/test/thread-rail-overlap-browser.test.mjs",
    "scripts/test/ui-pages-landscape-browser.test.mjs",
    "scripts/test/ui-pages-foldable-browser.test.mjs",
    "scripts/test/ui-pages-desktop-browser.test.mjs",
    "scripts/test/ui-probes-browser.test.mjs",
    "scripts/test/ui-options-browser.test.mjs",
    "scripts/test/ui-menus-phone-browser.test.mjs",
    "scripts/test/ui-menus-foldable-browser.test.mjs",
    "scripts/test/mobile-clipped-text-browser.test.mjs",
    "scripts/test/mobile-dense-lists-browser.test.mjs",
    "scripts/test/sidebar-compact-leftovers-browser.test.mjs",
    "scripts/test/sidebar-compact-followup-browser.test.mjs",
    "scripts/test/fold-sidebar-footer-browser.test.mjs",
    "scripts/test/fold-sidebar-footer-drag-browser.test.mjs",
    "scripts/test/sidebar-layout-browser.test.mjs",
    "scripts/test/sidebar-layout-foldable-browser.test.mjs",
    "scripts/test/memory-cards-browser.test.mjs",
    "scripts/test/layout-shift-more-wb-browser.test.mjs",
    "scripts/test/crew-strip-layout.test.mjs",
    "scripts/test/html-multifile-phone-browser.test.mjs",
    "scripts/test/input-groups.test.mjs",
    "scripts/test/input-groups-phone-browser.test.mjs",
    "scripts/test/share-card-appearance-browser.test.mjs",
    "scripts/test/sidebar-filter-row-browser.test.mjs",
    "scripts/test/sidebar-sent-time-browser.test.mjs",
    "scripts/test/task-panel-header-layout.test.mjs",
    "scripts/test/foldable-layout.test.mjs",
    "scripts/test/today-summary-shift-browser.test.mjs",
    "scripts/test/today-fold-toggle-browser.test.mjs",
    "scripts/test/shared-list-fold-browser.test.mjs",
    "scripts/test/cite-jump-e2e/reader-quote-shift.test.mjs",
    "scripts/test/inbox-loading-shift-browser.test.mjs",
    "scripts/test/layout-shift-hooks-browser.test.mjs",
    "scripts/test/layout-shift-devices-browser.test.mjs",
    "scripts/test/conn-row-hit-browser.test.mjs",
    "scripts/test/conn-popover-fold-browser.test.mjs",
    "scripts/test/conn-sheet-consistency-browser.test.mjs",
    "scripts/test/fold-sidebar-restore-browser.test.mjs",
    "scripts/test/topic-card-ui-overlaps.test.mjs",
    "scripts/test/landscape-topic-pending-browser.test.mjs",
    "scripts/test/landscape-home-indicator-browser.test.mjs",
    "scripts/test/mobile-composer-spacing-browser.test.mjs",
    "scripts/test/mobile-composer-tighter-gaps-browser.test.mjs",
    "scripts/test/selection-bar-touch-dock-browser.test.mjs",
)
# Most daily suites import it, so a change to it alone does not run them.
DAILY_COMMON_HARNESS = "scripts/test/activity-log-browser-harness.mjs"

# These connect to a running Chromium instead of starting one.
CDP_BROWSER_TESTS = {
    "scripts/test/aside-handover-browser.test.mjs",
    "scripts/test/foldable-layout.test.mjs",
    "scripts/test/handover-switch-browser.test.mjs",
    "scripts/test/html-multifile.test.mjs",
    "scripts/test/html-multifile-phone-browser.test.mjs",
    "scripts/test/leader-pin-hit-area.test.mjs",
    "scripts/test/mobile-chat-overflow.test.mjs",
    "scripts/test/mobile-msg-acts-persist-browser.test.mjs",
    "scripts/test/page-refresh-browser.test.mjs",
    "scripts/test/resource-alerts-browser.test.mjs",
    "scripts/test/share-external-browser.test.mjs",
    "scripts/test/task-panel-header-layout.test.mjs",
    "scripts/test/topic-card-ui-overlaps.test.mjs",
    "scripts/test/activity-logs-browser.test.mjs",
    "scripts/test/html-preview.test.mjs",
    "scripts/test/inbox-filters.test.mjs",
    "scripts/test/inbox-topic-feed.test.mjs",
    "scripts/test/rich-text.test.mjs",
    "scripts/test/worker-search-ui.test.mjs",
    "scripts/test/worker-startup-ui.test.mjs",
}
# Browser suites the gate leaves out on purpose, each with its reason.
WEB_REPLAY = ".github/workflows/web-e2e.yml runs it"
UNREGISTERED_BROWSER_TESTS = {
    "scripts/test/update-toast-browser.test.mjs": WEB_REPLAY,
    "scripts/test/sidebar-git-browser.test.mjs": WEB_REPLAY,
    "scripts/test/lark-artifact-reader-browser.test.mjs": WEB_REPLAY,
}
# Suites that may skip a case here, each with its reason. Any other skip fails the gate.
ALLOWED_BROWSER_SKIPS = {
    "scripts/test/xfer-worker-fallback-browser.test.mjs": "WebKit is not installed for the gate",
}
BROWSER_MARKER = re.compile(r"""COLLIE_TEST_(?:PLAYWRIGHT|CDP|CHROMIUM)\b|["']@?playwright(?:-core|/test)?["']""")
RELATIVE_IMPORT = re.compile(r"""(?:from|import)\s*\(?\s*["'](\.[^"']+\.mjs)["']""")


class CheckError(RuntimeError):
    pass


def command_string(command):
    return "+ " + shlex.join(str(part) for part in command)


def run(command, *, env=None):
    print(command_string(command), flush=True)
    subprocess.run([str(part) for part in command], cwd=ROOT, check=True, env=env)


def capture(command, *, env=None):
    result = subprocess.run(
        command,
        cwd=ROOT,
        env=env,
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


def selects_larkx(changed):
    return any(
        path.startswith(("extensions/larkx/", "internal/extproto/"))
        or path in {"extensions/embed.go", ".github/workflows/go.yml", "scripts/check.py",
                    "scripts/check_larkx.py", "scripts/ci_reuse.py", "scripts/go_test_shards.py"}
        for path in changed
    )


def empty_plan(changed):
    return {
        "full": False,
        "changed": changed,
        "build": False,
        "comments": False,
        "internal_duomu": False,
        "go_packages": [],
        "frontend": False,
        "larkx": False,
    }


def full_plan(changed, packages):
    return {
        "full": True,
        "changed": changed,
        "build": True,
        "comments": True,
        "internal_duomu": True,
        "go_packages": sorted(
            package["ImportPath"]
            for package in packages
            if package["ImportPath"] != INTERNAL_DUOMU
        ),
        "frontend": True,
        "larkx": not changed or selects_larkx(changed),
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
        plan = empty_plan(changed)
        plan["comments"] = any(path.startswith(("android/", "ios/")) for path in changed)
        return plan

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
    plan["larkx"] = selects_larkx(changed)
    plan["build"] = True
    plan["comments"] = True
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


def uses_browser(path, seen=None):
    """Whether a test, or a helper it imports, asks for the gate's browser."""
    seen = set() if seen is None else seen
    seen.add(path)
    source = path.read_text(encoding="utf-8")
    if BROWSER_MARKER.search(source):
        return True
    helpers = ((path.parent / name).resolve() for name in RELATIVE_IMPORT.findall(source))
    return any(uses_browser(helper, seen) for helper in helpers if helper not in seen and helper.is_file())


def check_browser_registration():
    found = {
        path.relative_to(ROOT).as_posix()
        for path in (ROOT / "scripts" / "test").rglob("*.test.mjs")
        if path.name.endswith("-browser.test.mjs") or uses_browser(path)
    }
    missing = sorted(found - set(BROWSER_TESTS) - set(DAILY_BROWSER_TESTS) - set(UNREGISTERED_BROWSER_TESTS))
    if missing:
        raise CheckError(
            "browser suites CI would never run. Add each to BROWSER_TESTS or DAILY_BROWSER_TESTS in scripts/check.py, "
            "or to UNREGISTERED_BROWSER_TESTS with a reason: " + ", ".join(missing)
        )


def run_frontend_unit(*, env=None):
    check_browser_registration()
    drift = demo_i18n_drift()
    if drift:
        raise CheckError("docs/demo i18n differs from web/, run sh scripts/demo.sh: " + ", ".join(drift))
    sources = sorted(glob.glob(str(ROOT / "web" / "*.js")))
    if not sources:
        raise CheckError("no web JavaScript sources found")
    for source in sources:
        run(["node", "--check", source], env=env)
    run(["node", "scripts/check-design-system.mjs"], env=env)
    run(["node", "scripts/check-web-tolocale.mjs"], env=env)
    run(["node", "scripts/check-browser-test-patterns.mjs"], env=env)
    mandatory = {ROOT / name for name in (*BROWSER_TESTS, *DAILY_BROWSER_TESTS)}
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


def browser_weights(suites):
    """Seconds per suite, and the suites with no record. Those count as the longest
    one: a long suite that starts last keeps a whole runner waiting for it alone."""
    times = json.loads(BROWSER_WEIGHTS.read_text(encoding="utf-8")) if BROWSER_WEIGHTS.is_file() else {}
    recorded = {
        name: times[Path(name).name] for name in suites
        if type(times.get(Path(name).name)) in (int, float) and 0 < times[Path(name).name] < math.inf
    }
    longest = max(recorded.values(), default=DEFAULT_BROWSER_WEIGHT)
    return {name: recorded.get(name, longest) for name in suites}, set(suites) - set(recorded)


def merge_browser_tests(changed):
    changed = set(changed) - {DAILY_COMMON_HARNESS}

    def is_affected(name):
        imports = re.findall(r"""from\s+["'](\.[^"']+)""", (ROOT / name).read_text(encoding="utf-8"))
        return not changed.isdisjoint([name, *(os.path.normpath(os.path.join(os.path.dirname(name), path)) for path in imports)])

    return (*BROWSER_TESTS, *filter(is_affected, DAILY_BROWSER_TESTS))


def browser_shard(suites, index, count):
    weights, unrecorded = browser_weights(suites)
    return sorted(
        assign(suites, count, weights)[index],
        key=lambda name: (name not in unrecorded, -weights[name], name),
    )


def browser_command(suite, running):
    """Runs a suite and keeps what it is doing at the moment in the file running."""
    reporters = [
        "--test-reporter=spec", "--test-reporter-destination=stdout",
        "--test-reporter=./scripts/test/running-tests-reporter.mjs", f"--test-reporter-destination={running}",
    ]
    if suite in CDP_BROWSER_TESTS:
        return ["node", "scripts/test/with-cdp-browser.mjs", suite, "--", *reporters]
    return ["node", "--test", *reporters, suite]


def run_browser_suite(suite, limit, *, env):
    """Runs a suite to its own end, so that nothing it leaves behind goes unseen. One that
    is not over after limit seconds has failed; the output then says what it was doing."""
    with tempfile.TemporaryDirectory(prefix="duomu-browser-suite-") as directory:
        running, output = Path(directory) / "running", Path(directory) / "output"
        command = [sys.executable, str(RUN_AND_REAP), "--limit", str(limit), "--", *browser_command(suite, running)]
        with output.open("wb") as sink:
            code = subprocess.run(command, cwd=ROOT, env=env, stdout=sink, stderr=subprocess.STDOUT).returncode
        text = output.read_text(encoding="utf-8", errors="replace")
        if code != TIMED_OUT:
            return subprocess.CompletedProcess(command, code, text)
        lines = running.read_text(encoding="utf-8").splitlines() if running.is_file() else []
        states = [json.loads(line) for line in lines]
        # The file itself counts as a test around the others.
        tests = [[name for name in state["running"] if name != suite] for state in states]
        if not any(tests):
            doing = "it had not begun its first test"
        elif tests[-1]:
            doing = f"still running: {', '.join(tests[-1])}"
        else:
            doing = "no test was running, so it left a server, timer or process behind"
        failed = states[-1]["failed"] if states else []
        notice = "\n".join([*failed, f"{suite} was not over after {round(limit)}s; {doing}"])
        return subprocess.CompletedProcess(command, 1, f"{text}{notice}\n")


def idle_browser_suite(suite, output):
    """A suite that skipped itself proves nothing, even though node exits with 0."""
    counts = {name: int(count) for name, count in re.findall(r"^(?:#|ℹ) (pass|skipped) (\d+)$", output, re.M)}
    if not counts.get("pass"):
        return "ran no test"
    if counts.get("skipped") and suite not in ALLOWED_BROWSER_SKIPS:
        return f"skipped {counts['skipped']} test(s)"
    return ""


def check_cjk_font(env):
    """Says which Chinese font the pages are measured with. CI must have the shared one."""
    font = capture(["node", "scripts/test/cjk-font.mjs"], env=env).strip()
    if font.startswith(CJK_FONT):
        print(f"Chinese font: {font}")
        return ""
    notice = (
        f"Chinese text is drawn with {font or 'no font'}, not {CJK_FONT}: sizes differ from CI, so a pass or a failure here may not repeat there. "
        f"On Debian or Ubuntu, install {CJK_FONT_PACKAGE}."
    )
    if env.get("GITHUB_ACTIONS"):
        raise CheckError(notice)
    print(f"WARNING: {notice}", file=sys.stderr, flush=True)
    return notice


def drifted_browser_times(took, recorded):
    """One line per suite that took far more or less than its recorded time, worst first."""
    far = [
        (abs(seconds - recorded[suite]), suite, seconds) for suite, seconds in took.items()
        if abs(seconds - recorded[suite]) >= max(BROWSER_TIME_DRIFT_SECONDS, BROWSER_TIME_DRIFT * recorded[suite])
    ]
    return [f"  {suite}: recorded {recorded[suite]}s, took {seconds:.0f}s" for _, suite, seconds in sorted(far, reverse=True)]


def run_browser_suites(suites, *, env):
    weights, unrecorded = browser_weights(suites)
    end = time.monotonic() + (BROWSER_SHARD_SECONDS if env.get("GITHUB_ACTIONS") else math.inf)

    def run_suite(suite):
        started = time.monotonic()
        if started >= end:
            notice = f"{suite} was not started: the {BROWSER_SHARD_SECONDS}s of this shard were over\n"
            return suite, subprocess.CompletedProcess([], 1, notice), None
        result = run_browser_suite(suite, min(BROWSER_SUITE_SECONDS, end - started), env=env)
        return suite, result, time.monotonic() - started

    failures, took = [], {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=BROWSER_PROCS) as executor:
        for future in concurrent.futures.as_completed([executor.submit(run_suite, suite) for suite in suites]):
            suite, result, seconds = future.result()
            print(f"--- {suite} ({'not started' if seconds is None else f'{seconds:.1f}s'}) ---")
            print(result.stdout, end="", flush=True)
            if suite in unrecorded and seconds is not None:
                prefix = "::warning title=Browser suite without a recorded time::" if env.get("GITHUB_ACTIONS") else "WARNING: "
                print(f"{prefix}{suite} took {max(1, round(seconds))}s and has no time in {BROWSER_WEIGHTS.relative_to(ROOT)}. Record it to balance the shards.")
            idle = idle_browser_suite(suite, result.stdout)
            if result.returncode:
                failures.append(suite)
            elif idle:
                failures.append(f"{suite} {idle}")
            elif suite in weights and suite not in unrecorded:
                took[suite] = seconds
    if drifted := drifted_browser_times(took, weights):
        print(f"Far from the time in {BROWSER_WEIGHTS.relative_to(ROOT)}; if several runs agree, update it:")
        print("\n".join(drifted), flush=True)
    if failures:
        raise CheckError(f"browser suite(s) failed: {', '.join(sorted(failures))}")


def run_browser_tests(suites, *, base_env=None, shard_index=0, shard_count=1):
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
        env = {**env, "COLLIE_TEST_PLAYWRIGHT": playwright_module(), "DUOMU_TEST_DEMO_DIR": demo}
        other_font = check_cjk_font(env)
        try:
            run_browser_suites(browser_shard(suites, shard_index, shard_count), env=env)
        except CheckError as error:
            raise CheckError(f"{error}\n{other_font}" if other_font else str(error)) from error
        if other_font:
            print(f"WARNING: {other_font}", file=sys.stderr, flush=True)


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


def run_larkx(env, temp_home, component):
    upstream = env.get("LARKX_UPSTREAM")
    if component == "all" and not upstream:
        upstream = str(Path(temp_home) / "upstream")
    if not upstream:
        raise CheckError("LARKX_UPSTREAM is required")
    deps = Path(temp_home) / "deps"
    run([sys.executable, "-m", "pip", "install", "--target", deps,
         "-r", "extensions/larkx/requirements.in"], env=env)
    run([sys.executable, "scripts/check_larkx.py"], env={
        "PATH": env["PATH"], "HOME": temp_home, "TMPDIR": temp_home,
        "PYTHONPATH": str(deps), "PYTHONDONTWRITEBYTECODE": "1",
        "LARKX_UPSTREAM": upstream,
        **{key: env[key] for key in PROXY_KEYS if key in env},
    })


def execute(plan, component, *, shard_index=0, shard_count=1):
    with tempfile.TemporaryDirectory(prefix="duomu-check-home-") as temp_home:
        env = isolated_test_env(temp_home=temp_home)
        if component in ("all", "build") and plan["build"]:
            run([sys.executable, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_go_ci.py"], env=env)
            run([sys.executable, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_find_candidate.py"], env=env)
            run([sys.executable, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_ci_workflow.py"], env=env)
            run(["go", "build", "./..."], env=env)
            run(["go", "vet", "./..."], env=env)
            run(["go", "test", "-count=1", "./internal/testenv"], env=env)
            run(["node", "scripts/check-public-comments.mjs"], env=env)
            run([sys.executable, "-m", "unittest", "discover", "-s", "scripts", "-p", "test_deploy_fleet.py"], env=env)
        elif component in ("all", "comments") and plan.get("comments"):
            run(["node", "scripts/check-public-comments.mjs"], env=env)
        if component in ("all", "internal") and plan["internal_duomu"]:
            run_internal_tests(env=env)
        if component in ("all", "other") and plan["go_packages"]:
            run_other_packages(plan["go_packages"], env=env)
        if component in ("all", "frontend", "frontend-unit") and plan["frontend"]:
            run_frontend_unit(env=env)
        if component in ("all", "frontend", "browser") and plan["frontend"]:
            run_browser_tests(merge_browser_tests(plan["changed"]), base_env=env, shard_index=shard_index, shard_count=shard_count)
        if component == "browser-daily":
            run_browser_tests(DAILY_BROWSER_TESTS, base_env=env, shard_index=shard_index, shard_count=shard_count)
        if component in ("all", "larkx") and plan["larkx"]:
            run_larkx(env, temp_home, component)
        if component == "all" and not any(
            (plan["build"], plan.get("comments"), plan["internal_duomu"], plan["go_packages"], plan["frontend"], plan["larkx"])
        ):
            print("No changed files require this gate; nothing to run.")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="", help="Git revision to compare with; empty means full")
    parser.add_argument("--component", choices=COMPONENTS, default="all")
    parser.add_argument("--plan", action="store_true", help="print the selected checks as JSON")
    parser.add_argument("--shard-index", type=int, default=0, help="zero-based shard of the browser components")
    parser.add_argument("--shard-count", type=positive_int, default=1)
    args = parser.parse_args(argv)
    if not 0 <= args.shard_index < args.shard_count:
        parser.error("--shard-index must be in [0, --shard-count)")
    if args.shard_count > 1 and not args.component.startswith("browser"):
        parser.error("--shard-count applies to --component browser and browser-daily")

    try:
        # The standalone adapter job needs neither Go nor Git history.
        plan = (full_plan([], []) if args.component == "larkx" and not args.base and not args.plan
                else plan_for(args.base))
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
