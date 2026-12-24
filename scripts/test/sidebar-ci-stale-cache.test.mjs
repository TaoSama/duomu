import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";
import { createRuntime, iso, readWeb } from "./sidebar-runtime-harness.mjs";

function attachRealGit(rt, lang = "zh") {
  let mod;
  vm.runInNewContext(readWeb("app-sidebar-git.js"), {
    duomuApp: { register: (fn) => { mod = fn; } },
    duomuIcons: { svg: (n) => `<svg data-ico="${n}"></svg>` },
    globalThis: { DuomuI18n: { t: (k, vars) => {
      if (k === "pr.ciStale") return (lang === "en" ? "{label} (stale)" : "{label}（未刷新）").replace("{label}", vars?.label ?? "");
      if (k === "pr.ciOk") return `CI ${vars?.passed}/${vars?.total}`;
      if (k === "pr.ciRunning") return `CI ${vars?.passed}/${vars?.total}`;
      if (k === "pr.ciFail") return `CI ${vars?.n} fail`;
      if (k === "pr.ciUnknown") return "CI unknown";
      return k;
    } } },
  });
  const gen = mod(rt.shared);
  Object.defineProperties(rt.shared, Object.getOwnPropertyDescriptors(gen.next().value));
  gen.next();
}

test("sidebar row cache invalidates when PR ci.stale toggles without numeric CI changes", () => {
  const agent = {
    pane_id: "w1:p1",
    workspace_id: "w1",
    workspace_number: 1,
    name: "feat-ci",
    kind: "codex",
    status: "working",
    human_at: iso(40),
    cwd: "/repo/app",
    is_agent: true,
    machine: "",
    session: "s-ci",
    git: {
      branch: "feat/ci",
      worktree: "app",
      main_worktree: true,
      prs: [{
        number: 42,
        state: "open",
        url: "https://github.com/org/repo/pull/42",
        title: "Add CI stale indicator",
        ci: { state: "ok", passed: 5, total: 5, stale: false },
      }],
    },
  };
  const rt = createRuntime({ agents: [agent] });
  attachRealGit(rt);

  const freshHtml = rt.render();
  assert.match(freshHtml, /class="pr-ci-dot ok"/);
  assert.doesNotMatch(freshHtml, /is-stale/);
  assert.doesNotMatch(freshHtml, /未刷新/);

  // Only ci.stale flips to true while state/passed/total stay identical.
  agent.git = {
    ...agent.git,
    prs: [{ ...agent.git.prs[0], ci: { state: "ok", passed: 5, total: 5, stale: true } }],
  };
  const staleHtml = rt.render();
  assert.match(staleHtml, /class="pr-ci-dot ok is-stale"/);
  assert.match(staleHtml, /未刷新/);

  // Flip back to stale: false -> stale badge must disappear immediately.
  agent.git = {
    ...agent.git,
    prs: [{ ...agent.git.prs[0], ci: { state: "ok", passed: 5, total: 5, stale: false } }],
  };
  const recoveredHtml = rt.render();
  assert.match(recoveredHtml, /class="pr-ci-dot ok"/);
  assert.doesNotMatch(recoveredHtml, /is-stale/);
  assert.doesNotMatch(recoveredHtml, /未刷新/);
});
