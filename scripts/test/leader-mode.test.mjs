import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function panelFixture(leaders) {
  const shared = { sup: { leaders }, esc: String, ico: (name) => `<svg data-icon="${name}"></svg>` };
  let module;
  vm.runInNewContext(readWeb("app-leader-panel.js"), {
    collieApp: { register: (fn) => { module = fn; } },
    document: { addEventListener() {} },
  });
  const leader = module(shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(leader.next().value));
  leader.next();
  return shared;
}

test("Leader history stays out of the active task group and keeps aggregate counts", () => {
  const shared = panelFixture([
    { id: "live", state: "running", title: "active goal", child_counts: { total: 30, completed: 27 } },
    { id: "done", state: "completed", title: "finished goal" },
    { id: "failed", state: "failed", title: "failed goal" },
    { id: "stopped", state: "stopped", title: "stopped goal" },
    { id: "child", parent: "live", state: "completed", title: "child row" },
  ]);
  const active = shared.leaderListHTML();
  assert.match(active, /active goal/);
  assert.match(active, /27 \/ 30 个子会话已完成/);
  assert.doesNotMatch(active, /finished goal|failed goal|stopped goal|child row/);
  const history = shared.leaderListHTML(true);
  assert.match(history, /finished goal/);
  assert.match(history, /failed goal/);
  assert.match(history, /stopped goal/);
  assert.doesNotMatch(history, /active goal|child row/);
});

test("Leader chat cards render structured header, semantic status tones, and localized off notice", () => {
  const shared = panelFixture([
    { id: "r1", state: "ready", primitive: "/goal", machine_name: "sample-host", alias: "sample-agent", title: "inspect leader syntax", pane: "w1:p1" },
    { id: "r2", state: "failed", primitive: "/goal", machine_name: "remote-host", title: "build archive", note: "会话启动失败", evidence: "invalid_agent_argument: unsafe arguments" },
    { id: "r3", state: "completed", primitive: "/ultracode", machine_name: "sample-host", title: "audit alerts", child_counts: { completed: 2, total: 2 } },
    { id: "r4", state: "waiting_human", primitive: "/loop", machine_name: "worker-host", title: "confirm restart", decision: "e-dec", note: "会话正在等待终端确认" },
  ]);
  const ready = shared.leaderCardHTML({ id: "e1", tone: "leader", ref: "r1" });
  assert.match(ready, /data-state="ready"/);
  assert.match(ready, /class="leader-cmd">\/goal<\/span>/);
  assert.match(ready, /class="leader-target" title="sample-host · sample-agent">· sample-host · sample-agent<\/span>/);
  assert.match(ready, /class="leader-title">inspect leader syntax<\/strong>/);
  assert.match(ready, /class="tp-st work"><span class="dot working"><\/span>等待会话就绪<\/span>/);
  assert.match(ready, /href="#\/p\/w1%3Ap1"/);

  const failed = shared.leaderCardHTML({ id: "e2", tone: "leader", ref: "r2" });
  assert.match(failed, /data-state="failed"/);
  assert.match(failed, /class="tp-st fail"><span class="dot error"><\/span>启动失败<\/span>/);
  assert.match(failed, /class="leader-summary bad">会话启动失败 · invalid_agent_argument: unsafe arguments<\/span>/);
  assert.match(failed, /class="leader-evidence bad">会话启动失败<\/p>/);
  assert.match(failed, /class="leader-evidence bad">invalid_agent_argument: unsafe arguments<\/p>/);

  const done = shared.leaderCardHTML({ id: "e3", tone: "leader", ref: "r3" });
  assert.match(done, /class="leader-count">2 \/ 2 个子会话已完成<\/small>/);
  assert.match(done, /class="tp-st done"><span class="dot done"><\/span>已完成<\/span>/);

  const wait = shared.leaderCardHTML({ id: "e4", tone: "leader", ref: "r4" });
  assert.match(wait, /class="tp-st wait"><span class="dot blocked"><\/span>等你<\/span>/);
  assert.match(wait, /class="leader-summary attn">会话正在等待终端确认<\/span>/);
  assert.match(wait, /class="btn small primary" href="#\/collie\?entry=e-dec">去对话确认<\/a>/);

  const off = shared.leaderCardHTML({ id: "e5", tone: "leader-off", ref: "u5", text: "实验性「Leader 模式」未开启。" });
  assert.match(off, /class="leader-off-card"/);
  assert.match(off, /data-leader-guide="u5"/);
  assert.doesNotMatch(off, /data-icon="settings-2"/);
});

test("Leader detail hides stop for terminal states and keeps it for active or blocked work", () => {
  const states = ["failed", "completed", "stopped", "stopping", "cleanup", "running", "uncertain", "waiting_human"];
  const shared = panelFixture(states.map((state) => ({ id: state, state, title: state, card: `card-${state}` })));
  for (const state of states) {
    shared.setLeaderDetail(state);
    const html = shared.leaderDetailHTML("", "");
    const stopped = html.includes(`data-leader-stop="${state}"`);
    assert.equal(stopped, !["failed", "completed", "stopped", "stopping", "cleanup"].includes(state), state);
  }
});

test("Leader attention and container styles follow status and responsive design tokens", () => {
  const css = readWeb("app-task-panel.css");
  assert.match(css, /\.leader-summary\.bad,\s*\.leader-evidence\.bad\s*\{\s*color:\s*var\(--danger\)/);
  assert.match(css, /\.leader-summary\.attn,\s*\.leader-evidence\.attn\s*\{\s*color:\s*var\(--attn\)/);
  assert.match(css, /\.leader-progress\[open\]\s*>\s*summary\s*\.leader-summary\s*\{\s*display:\s*none/);
  assert.match(css, /\.leader-cmd\s*\{[^}]*font:\s*var\(--fw-medium\)\s*var\(--fs-small\)\/var\(--lh-ui\)\s*var\(--mono\)/);
  assert.doesNotMatch(css, /\.leader-progress\[open\]\s*>\s*summary\s*\.leader-cmd/);
  assert.match(css, /\.leader-steps\s*\{\s*margin:\s*0;\s*border-top:/);
  assert.match(css, /\.leader-step\s*\{[^}]*min-height:\s*34px/);
  assert.match(css, /\.leader-off-card\s*\{[^}]*background:\s*var\(--bg\);[^}]*box-shadow:\s*var\(--shadow-sm\)/);
  assert.doesNotMatch(css, /\.leader-off-copy\s*>\s*svg/);
  assert.doesNotMatch(css, /\.leader-detail-controls,\s*\.leader-detail-heading\s*\{\s*display:\s*contents/);
  assert.match(css, /\.leader-detail-heading\s*\{\s*display:\s*flex;\s*flex-direction:\s*column/);
  assert.match(css, /\.tp-st\s*\{[^}]*height:\s*22px/);
});

function settingsFixture(shared = {}) {
  let module;
  const events = {};
  vm.runInNewContext(readWeb("app-automation-views.js"), {
    collieApp: { register: (fn) => { module = fn; } },
    document: { addEventListener(type, handler) { events[type] = handler; } },
  });
  const views = module({ ico: () => "", ...shared });
  const exports = views.next().value;
  views.next();
  return {
    render: exports.leaderSettingsHTML,
    draft: exports.leaderSettingsDraft,
    save: exports.saveLeaderSettings,
    events,
  };
}

test("Leader settings give runnable syntax and reveal the current concurrency limit when enabled", () => {
  const { render } = settingsFixture();
  const html = render();
  assert.match(html, /role="switch"[\s\S]+aria-checked="false"/);
  assert.match(html, /id="leader-limit-row" hidden/);
  assert.match(html, /<code>\/goal 在 laptop 执行构建检查<\/code>/);
  assert.match(html, /<div class="leader-syntax-row"><code>\/goal 任务<\/code><span>围绕目标持续推进，按需派子会话直到验收<\/span><\/div>/);
  assert.match(html, /<div class="leader-syntax-row"><code>\/loop 任务<\/code><span>按周期自动重复执行/);
  assert.match(html, /<div class="leader-syntax-row"><code>\/ultracode 任务<\/code><span>调用 Claude 原生工作流并行编排<\/span><\/div>/);
  assert.equal((html.match(/class="leader-syntax-row"/g) || []).length, 3);
  assert.doesNotMatch(html, /ccx|\/goal alias|\[alias\]|不要|无需/);
  const css = readWeb("app-task-panel.css");
  assert.match(css, /#leader-syntax\s*\{[^}]*grid-template-columns:\s*max-content minmax\(0, 1fr\)/);
  assert.match(css, /#leader-syntax\s*>\s*p\s*\{\s*grid-column:\s*1 \/ -1;\s*margin:\s*0;/);
  assert.match(css, /\.leader-syntax-row\s*\{\s*display:\s*contents;\s*\}/);
  const enabled = render({ experimental_leader_mode: true, experimental_leader_max_children: 10 });
  assert.doesNotMatch(enabled, /id="leader-limit-row" hidden/);
  assert.match(enabled, /单任务并发上限/);
  assert.match(enabled, /type="number" min="1" max="20" step="1"[\s\S]+value="10"/);
  assert.match(render({ experimental_leader_mode: true }), /value="6"/);
});

test("Experimental settings sit inside the settings form above actions and only launcher aliases stay at the bottom", () => {
  let module;
  vm.runInNewContext(readWeb("app-automation-settings.js"), {
    collieApp: { register: (fn) => { module = fn; } },
    document: { addEventListener() {} },
  });
  const { render: leaderSettingsHTML } = settingsFixture();
  const settings = module({
    esc: String, ico: () => "", tilde: String, machineChoices: () => [],
    $: () => ({ addEventListener() {} }), EFFORT_LABEL: {}, leaderSettingsHTML,
  });
  const { settingsHTML } = settings.next().value;
  settings.next();
  const [form, afterForm] = settingsHTML({ settings: {} }).split("</form>");
  assert.match(form, /id="settings-form"[\s\S]*id="leader-mode-settings"[\s\S]*class="set-actions"/);
  assert.doesNotMatch(form, /id="alias-list"/);
  assert.doesNotMatch(afterForm, /id="leader-mode-settings"/);
  assert.match(afterForm, /id="alias-list"/);
});

test("Experimental switches stage changes locally and Leader settings save with revision and validation", async () => {
  const calls = [], autoData = { settings: {} };
  const { events, draft, save } = settingsFixture({
    autoData, invalidateSuperSettings() {},
    api: async (path, { body }) => {
      calls.push([path, { ...body }]);
      return { ...body, version: body.version + 1 };
    },
  });
  const row = { hidden: true };
  const section = {
    querySelector: (selector) => ({ "#leader-mode-switch": button, "#leader-max-children": input, "#leader-limit-row": row })[selector],
    classList: { remove() {} },
  };
  let checked = "false";
  const button = {
    id: "leader-mode-switch", dataset: { saved: "false", version: "3" },
    closest: (selector) => selector === "section" ? section : button,
    getAttribute: () => checked, setAttribute: (_name, value) => { checked = value; },
  };
  const input = {
    id: "leader-max-children", defaultValue: "6", value: "6", disabled: true, closest: () => section,
    get valueAsNumber() { return this.value === "" ? NaN : Number(this.value); },
  };

  assert.equal(draft(section).dirty, false);
  events.click({ target: button });
  assert.equal(checked, "true");
  assert.equal(row.hidden, false);
  assert.equal(input.disabled, false);
  assert.equal(calls.length, 0);

  input.value = "2";
  await save(section);
  assert.deepEqual(calls[0], ["/api/super/leader-mode", {
    experimental_leader_mode: true, experimental_leader_max_children: 2, version: 3,
  }]);
  assert.equal(autoData.settings.leader_mode.version, 4);
  assert.equal(button.dataset.saved, "true");
  assert.equal(draft(section).dirty, false);

  for (const invalid of ["0", "21", "3.5", ""]) {
    input.value = invalid;
    const state = draft(section);
    assert.equal(state.valid, false);
    assert.equal(state.error, "单任务并发上限须为 1 至 20 的整数");
  }
  assert.equal(calls.length, 1);

  input.value = "2";
  events.click({ target: button });
  assert.equal(row.hidden, true);
  assert.equal(input.disabled, true);
  await save(section);
  assert.deepEqual(calls[1], ["/api/super/leader-mode", {
    experimental_leader_mode: false, experimental_leader_max_children: 2, version: 4,
  }]);
});

test("Leader sidebar tree leaves row actions and the toggle inside the parent row", () => {
  const source = readWeb("app-sidebar.js");
  const start = source.indexOf("  function sideSessionHTML(");
  const end = source.indexOf("  function panePresentation(", start);
  assert.ok(start >= 0 && end > start);
  const render = vm.runInNewContext(source.slice(start, end) + "\nsideSessionHTML", {
    rowActsHTML: () => '<span class="row-acts">actions</span>',
    sessionRowHTML: () => '<a class="item">title</a>',
    shared: { sideQuery: "", highlightSide: (s) => String(s ?? "") },
  });
  const html = render({}, { id: "root", tree: {
    toggle: '<button class="leader-tree-toggle">toggle</button>',
    list: '<ul class="leader-tree"><li>child</li></ul>',
  } });
  assert.match(html, /<div class="srow leader-parent-line">.*row-acts.*leader-tree-toggle.*<\/div><ul class="leader-tree">/);
});
