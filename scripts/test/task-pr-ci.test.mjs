import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function loadSidebarGit(sharedOverrides = {}) {
  const shared = {
    esc,
    highlightSide: esc,
    state: {
      machines: [
        { id: "", name: "devbox", os: "linux/amd64", local: true },
        { id: "mac-mini", name: "mac-mini", os: "darwin/arm64" },
      ],
    },
    liveWorkerPane: () => null,
    workerHist: () => null,
    workerStatus: (w) => w.status || "idle",
    ...sharedOverrides,
  };
  const mods = [];
  const ctx = vm.createContext({
    duomuIcons: { svg: (name) => `<svg data-ico="${name}"></svg>` },
    duomuApp: { register(gen) { mods.push(gen(shared)); } },
  });
  vm.runInContext(readWeb("app-sidebar-git.js"), ctx);
  for (const m of mods) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of mods) m.next();
  return shared;
}

test("formatPRCI enforces failure priority and omits zero-check entries", () => {
  const { formatPRCI } = loadSidebarGit();
  assert.deepEqual({ ...formatPRCI({ state: "fail", failed: 2, passed: 1, total: 3 }) }, { state: "fail", label: "CI 2 失败" });
  assert.deepEqual({ ...formatPRCI({ state: "running", passed: 2, total: 4 }) }, { state: "running", label: "CI 2/4" });
  assert.deepEqual({ ...formatPRCI({ state: "ok", passed: 4, total: 4 }) }, { state: "ok", label: "CI 4/4" });
  assert.deepEqual({ ...formatPRCI({ state: "ok", passed: 2, total: 2, stale: true }) }, { state: "ok", stale: true, label: "CI 2/2（未刷新）" });
  assert.deepEqual({ ...formatPRCI({ state: "unknown" }) }, { state: "unknown", label: "CI 未取到" });
  assert.equal(formatPRCI({ state: "ok", passed: 0, total: 0 }), null);
  assert.equal(formatPRCI(null), null);
});

test("sessionGitHTML renders CI dot on single and multi PR badges and diff stats in menu", () => {
  const { sessionGitHTML } = loadSidebarGit();
  const single = sessionGitHTML({
    worktree: "wt-a",
    branch: "fix/a",
    prs: [{
      number: 418,
      url: "https://github.com/example/repo/pull/418",
      state: "open",
      title: "Fix pool",
      ci: { state: "fail", failed: 1, passed: 3, total: 4 },
      additions: 142,
      deletions: 38,
    }],
  });
  assert.match(single, /class="session-pr git-pr-open has-ci-fail"/);
  assert.match(single, /class="pr-ci-dot fail"/);
  assert.match(single, /#418 · open · CI 1 失败 · \+142 -38/);

  const multi = sessionGitHTML({
    worktree: "wt-b",
    branch: "feat/b",
    prs: [
      { number: 416, url: "https://github.com/example/repo/pull/416", state: "merged", title: "Old", ci: { state: "ok", passed: 4, total: 4 }, additions: 10, deletions: 2 },
      { number: 421, url: "https://github.com/example/repo/pull/421", state: "open", title: "New", ci: { state: "running", passed: 2, total: 4 }, additions: 0, deletions: 0 },
    ],
  });
  assert.match(multi, /<summary class="session-pr"[\s\S]*<span class="pr-ci-dot running"/);
  assert.match(multi, /class="pr-list-ci running">CI 2\/4</);
  assert.match(multi, /class="pr-list-diff"><span class="add">\+10<\/span><span class="del">-2<\/span>/);
  assert.doesNotMatch(multi, /\+0<\/span><span class="del">-0/);

  const staleSingle = sessionGitHTML({
    worktree: "wt-s",
    branch: "fix/s",
    prs: [{
      number: 430,
      url: "https://github.com/example/repo/pull/430",
      state: "open",
      title: "Stale ok",
      ci: { state: "ok", passed: 2, total: 2, stale: true },
      additions: 12,
      deletions: 3,
    }],
  });
  assert.match(staleSingle, /class="pr-ci-dot ok is-stale"/);
  assert.match(staleSingle, /CI 2\/2（未刷新）/);
});

test("summarizeTaskEng ranks multi-worker urgency and counts extra parallel workers", () => {
  const panes = new Map([
    ["w-ok", { machine: "mac-mini", git: { prs: [{ number: 419, url: "https://github.com/example/repo/pull/419", state: "open", ci: { state: "ok", passed: 4, total: 4 }, additions: 64, deletions: 11 }] } }],
    ["w-fail", { machine: "", git: { prs: [{ number: 418, url: "https://github.com/example/repo/pull/418", state: "open", ci: { state: "fail", failed: 1, passed: 3, total: 4 }, additions: 142, deletions: 38 }] } }],
    ["w-idle", { machine: "", git: { prs: [] } }],
  ]);
  const { summarizeTaskEng, workerEngMeta } = loadSidebarGit({
    liveWorkerPane: (w) => panes.get(w.name) || null,
  });

  const okMeta = workerEngMeta({ name: "w-ok", status: "idle" });
  assert.equal(okMeta.machine, "mac-mini");
  assert.equal(okMeta.machIcon, "laptop");
  assert.equal(okMeta.pr.number, 419);

  const idleMeta = workerEngMeta({ name: "w-idle", status: "idle" });
  assert.equal(idleMeta.machine, "devbox");
  assert.equal(idleMeta.machIcon, "server");
  assert.equal(idleMeta.pr, null);
  assert.equal(idleMeta.hasDiff, false);

  const summary = summarizeTaskEng([
    { name: "w-ok", status: "idle" },
    { name: "w-fail", status: "working" },
  ]);
  assert.equal(summary.machine, "devbox");
  assert.equal(summary.pr.number, 418);
  assert.equal(summary.ci.state, "fail");
  assert.equal(summary.extra, 1);
});
