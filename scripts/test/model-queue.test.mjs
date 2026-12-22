import { modelEffortHelpers } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

function makeSelect(id) {
  const listeners = new Map();
  return {
    id,
    hidden: false,
    disabled: false,
    title: "",
    innerHTML: "",
    value: "",
    dataset: {},
    classList: { toggle() {}, add() {}, remove() {} },
    addEventListener(type, fn) { listeners.set(type, [...(listeners.get(type) || []), fn]); },
    emit(type, ev) { for (const fn of listeners.get(type) || []) fn(ev); },
  };
}

function makeDiv(id) {
  const listeners = new Map();
  const classes = new Set();
  return {
    id,
    hidden: true,
    innerHTML: "",
    classList: {
      toggle(c, on) { if (on) classes.add(c); else classes.delete(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); },
    },
    addEventListener(type, fn) { listeners.set(type, [...(listeners.get(type) || []), fn]); },
    emit(type, ev) { for (const fn of listeners.get(type) || []) fn(ev); },
  };
}

function bootPaneChips(livePane) {
  const els = new Map([
    ["#p-kind", makeDiv("p-kind")],
    ["#p-alias", makeDiv("p-alias")],
    ["#p-model", makeSelect("p-model")],
    ["#p-effort", makeSelect("p-effort")],
    ["#pane-model-queue-bar", makeDiv("pane-model-queue-bar")],
    ["#pane-body", makeDiv("pane-body")],
    ["#d-name", makeDiv("d-name")],
    ["#d-meta", makeDiv("d-meta")],
    ["#pane-tabs", makeDiv("pane-tabs")],
    ["#pane-menu-btn", makeDiv("pane-menu-btn")],
    ["#composer", makeDiv("composer")],
    ["#input", makeDiv("input")],
    ["#term", makeDiv("term")],
    ["#thread", makeDiv("thread")],
  ]);
  const calls = [];
  const toasts = [];
  const modelsCatalog = {
    codex: {
      default: "gpt-5.3",
      default_effort: "medium",
      models: [
        { id: "gpt-5.4", efforts: ["low", "medium", "high", "xhigh"] },
        { id: "gpt-5.3", efforts: ["low", "medium", "high", "xhigh"] },
        { id: "gpt-5.3-mini", efforts: ["low", "medium"] },
      ],
      efforts: ["low", "medium", "high", "xhigh"],
    },
    claude: {
      default: "claude-sonnet-4-6",
      default_effort: "medium",
      models: [{ id: "claude-sonnet-4-6", efforts: ["low", "medium", "high", "xhigh"] }],
      efforts: ["low", "medium", "high", "xhigh"],
    },
  };
  const shared = {
    $: (sel) => els.get(sel) || makeDiv(sel),
    $$: () => [],
    esc,
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    GLYPHS: { codex: "C", claude: "L", agent: "A" },
    KIND_LABEL: { codex: "Codex", claude: "Claude" },
    EFFORT_LABEL: { low: "低", medium: "中", high: "高", xhigh: "很高" },
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    STATUS_LABEL: { working: "运行中", idle: "空闲", blocked: "待确认" },
    modelGen: 1,
    current: livePane.pane_id,
    sup: { workers: [] },
    sysm: new Map([["", { r: { versions: { codex: "0.200.0" } } }]]),
    store: { get: (_, d) => d, set() {} },
    isWorker: () => false,
    isLocalRouter: () => false,
    shortKind: (k) => k,
    hubOf: () => "",
    cmpVer: (a, b) => a.localeCompare(b, undefined, { numeric: true }),
    modelName: (id) => ({ "gpt-5.4": "GPT-5.4", "gpt-5.3": "GPT-5.3", "gpt-5.3-mini": "GPT-5.3 Mini", "claude-sonnet-4-6": "Sonnet 4.6" }[id] || id),
    modelsFor: async (kind) => modelsCatalog[kind] || { models: [], efforts: [] },
    effortsOf: (info, model) => model?.efforts || info?.efforts || [],
    setModelRetry() {},
    syncPick() {},
    find: (id) => (id === livePane.pane_id ? livePane : null),
    paneURL: (id, tail) => `/api/panes/${encodeURIComponent(id)}/${tail}`,
    postPaneChecked: async (pane, url, body) => {
      calls.push({ method: "POST", pane, url, body });
      if (body.queue) {
        return { ok: true, queued: true, pending_switch: { kind: body.kind, model: body.model, effort: body.effort, from: body.from } };
      }
      return { ok: true, effort: body.effort };
    },
    api: async (url, opts) => {
      calls.push({ method: opts?.method || "GET", url, opts });
      return { ok: true, cancelled: true };
    },
    toast: (msg, tone) => toasts.push({ msg, tone }),
    workerAtPane: () => null,
    matchMedia: () => ({ matches: false }),
  };
  const mods = [];
  const ctx = vm.createContext({
    shared,
    console,
    Map, Set, Array, Object, Promise, Date, Math, encodeURIComponent,
    setTimeout, clearTimeout, setInterval: () => 0, clearInterval() {},
    addEventListener() {},
    document: { addEventListener() {}, hidden: false },
    duomuApp: { register(gen) { mods.push(gen(shared)); } },
  });
  const helpers = modelEffortHelpers(readWeb("app-model-pickers.js"));
  vm.runInContext(helpers + "\nObject.assign(shared, { modelOption, defaultEffortOf, observedEffortOf: typeof observedEffortOf === 'function' ? observedEffortOf : defaultEffortOf });", ctx);
  const src = readWeb("app-pane-header-stream.js");
  // Extract only the session chip + lock + switch section so stream plumbing isn't needed.
  const start = src.indexOf("  const CODEX_INLINE_MODEL =");
  const end = src.indexOf("  // ───────────────────────────── one agent: streams");
  assert.ok(start > 0 && end > start);
  const harness = `duomuApp.register(function* (shared) {
    yield {
      get renderSessionChips() { return renderSessionChips; },
      get lockSession() { return lockSession; },
      get switchSession() { return switchSession; },
    };
    ${src.slice(start, end)}
  });`;
  vm.runInContext(harness, ctx);
  for (const m of mods) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of mods) m.next();
  return { shared, els, calls, toasts };
}

test("working codex session keeps chips interactive, queues switches, adapts unsupported effort, and cancels cleanly", async () => {
  const pane = { pane_id: "w1:p1", name: "codex-1", kind: "codex", status: "working", is_agent: true, machine: "", run: ["gpt-5.3", "high"] };
  const { shared, els, calls, toasts } = bootPaneChips(pane);
  const mSel = els.get("#p-model");
  const eSel = els.get("#p-effort");
  const bar = els.get("#pane-model-queue-bar");

  await shared.renderSessionChips(pane);
  assert.equal(mSel.disabled, false, "model picker stays interactive while working");
  assert.equal(eSel.disabled, false, "effort picker stays interactive while working");
  assert.match(mSel._pickHeader, /会话忙碌中/);
  assert.equal(bar.hidden, true);

  // Switch to gpt-5.3-mini (only supports low/medium): high auto-adapts to medium.
  await shared.switchSession({ model: "gpt-5.3-mini" });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.queue, true);
  assert.equal(calls[0].body.model, "gpt-5.3-mini");
  assert.equal(calls[0].body.effort, "medium");
  assert.equal(mSel._pickQueued, true);
  assert.equal(eSel._pickQueued, true);
  assert.match(mSel._pickDisplayHTML, /GPT-5\.3.*→.*GPT-5\.3 Mini/);
  assert.equal(bar.hidden, false);
  assert.match(bar.innerHTML, /下轮生效/);
  assert.match(bar.innerHTML, /思考强度已自动适配为 中/);

  // Blocked confirmation pauses the queued switch and shows deferred attn styling.
  pane.status = "blocked";
  shared.lockSession();
  assert.equal(mSel.disabled, true);
  assert.equal(bar.classList.contains("attn"), true);
  assert.match(bar.innerHTML, /已顺延/);

  // Unblocked and cancelled via bar button.
  pane.status = "working";
  shared.lockSession();
  bar.emit("click", { target: { closest: (sel) => (sel === "[data-cancel-model-queue]" ? {} : null) } });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(calls.at(-1).method, "DELETE");
  assert.match(calls.at(-1).url, /\/model\/pending$/);
  assert.equal(pane.pending_switch, undefined);
  assert.equal(bar.hidden, true);
  assert.ok(toasts.some((t) => /已取消下轮切换/.test(t.msg)));
});

test("working claude session keeps model read-only while allowing effort queueing and toast on apply", async () => {
  const pane = { pane_id: "w2:p1", name: "claude-1", kind: "claude", status: "working", is_agent: true, machine: "", run: ["claude-sonnet-4-6", "medium"] };
  const { shared, els, toasts } = bootPaneChips(pane);
  const mSel = els.get("#p-model");
  const eSel = els.get("#p-effort");
  const bar = els.get("#pane-model-queue-bar");

  await shared.renderSessionChips(pane);
  assert.equal(mSel.disabled, true, "Claude model chip stays read-only");
  assert.equal(eSel.disabled, false, "Claude effort chip stays interactive while working");

  await shared.switchSession({ effort: "xhigh" });
  assert.equal(mSel._pickQueued, false);
  assert.equal(eSel._pickQueued, true);
  assert.equal(bar.hidden, false);

  // Server finishes turn and applies queued effort via SSE state update.
  pane.status = "idle";
  delete pane.pending_switch;
  pane.run = ["claude-sonnet-4-6", "xhigh"];
  await shared.renderSessionChips(pane);
  assert.equal(bar.hidden, true);
  assert.equal(eSel._pickQueued, false);
  assert.ok(toasts.some((t) => /已切换至.*很高/.test(t.msg)));
});

test("waiting status (background task wait) allows model/effort queueing without blocked deferral", async () => {
  const pane = { pane_id: "w3:p1", name: "codex-wait", kind: "codex", status: "waiting", is_agent: true, machine: "", run: ["gpt-5.3", "medium"] };
  const { shared, els, calls } = bootPaneChips(pane);
  const mSel = els.get("#p-model");
  const eSel = els.get("#p-effort");
  const bar = els.get("#pane-model-queue-bar");

  await shared.renderSessionChips(pane);
  assert.equal(mSel.disabled, false, "waiting codex model picker must stay interactive");
  assert.equal(eSel.disabled, false, "waiting codex effort picker must stay interactive");
  assert.match(mSel._pickHeader, /会话忙碌中/);
  assert.doesNotMatch(mSel.title, /待确认/);

  await shared.switchSession({ model: "gpt-5.4", effort: "high" });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].body.queue, true);
  assert.equal(bar.hidden, false);
  assert.equal(bar.classList.contains("attn"), false, "waiting status must not render deferred attn styling");
  assert.match(bar.innerHTML, /下轮生效/);
  assert.doesNotMatch(bar.innerHTML, /已顺延/);

  // Only genuine blocked confirmation switches to deferred attn styling and locks pickers.
  pane.status = "blocked";
  shared.lockSession();
  assert.equal(mSel.disabled, true);
  assert.equal(eSel.disabled, true);
  assert.equal(bar.classList.contains("attn"), true);
  assert.match(bar.innerHTML, /已顺延/);

  // Returning to waiting clears blocked deferral.
  pane.status = "waiting";
  shared.lockSession();
  assert.equal(mSel.disabled, false);
  assert.equal(eSel.disabled, false);
  assert.equal(bar.classList.contains("attn"), false);
  assert.match(bar.innerHTML, /下轮生效/);
});

test("codex queued switch keeps new model chip stable, shows success toast, and reflects next-turn fallback", async () => {
  const pane = { pane_id: "w4:p1", name: "codex-2", kind: "codex", status: "working", is_agent: true, machine: "", run: ["gpt-5.3", "medium"] };
  const { shared, els, toasts } = bootPaneChips(pane);
  const mSel = els.get("#p-model");
  const eSel = els.get("#p-effort");
  const bar = els.get("#pane-model-queue-bar");

  await shared.renderSessionChips(pane);
  await shared.switchSession({ model: "gpt-5.4", effort: "high" });
  assert.equal(bar.hidden, false);
  assert.equal(mSel._pickQueued, true);

  // Turn finishes and server reports switched run before next turn starts.
  pane.status = "idle";
  delete pane.pending_switch;
  pane.run = ["gpt-5.4", "high"];
  await shared.renderSessionChips(pane);
  assert.equal(bar.hidden, true);
  assert.equal(mSel._pickQueued, false);
  assert.equal(mSel.value, "gpt-5.4");
  assert.equal(eSel.value, "high");
  assert.ok(toasts.some((t) => /已切换至.*GPT-5\.4.*高/.test(t.msg)), `expected success toast, got ${JSON.stringify(toasts)}`);

  // Next turn starts and falls back to gpt-5.3/low: chip updates accurately without re-toasting.
  const toastCountBeforeFallback = toasts.length;
  pane.run = ["gpt-5.3", "low"];
  await shared.renderSessionChips(pane);
  assert.equal(mSel.value, "gpt-5.3");
  assert.equal(eSel.value, "low");
  assert.equal(toasts.length, toastCountBeforeFallback);
});

test("a rejected Claude effort switch shows its reason once and clears the queue", async () => {
  const pane = {
    pane_id: "w1:p2", name: "claude-1", kind: "claude", status: "working", is_agent: true,
    machine: "", run: ["claude-sonnet-4-6", "medium"],
  };
  const { shared, els, toasts } = bootPaneChips(pane);
  await shared.renderSessionChips(pane);
  await shared.switchSession({ effort: "xhigh" });
  const bar = els.get("#pane-model-queue-bar");
  assert.equal(bar.hidden, false);

  pane.status = "idle";
  delete pane.pending_switch;
  pane.switch_failure = { generation: 1, reason: "当前模型不提供这个思考强度" };
  await shared.renderSessionChips(pane);
  await shared.renderSessionChips(pane);

  assert.equal(bar.hidden, true);
  assert.deepEqual(toasts.filter((toast) => toast.tone === "attn"), [
    { msg: "未能切换思考强度：当前模型不提供这个思考强度", tone: "attn" },
  ]);
});

test("a model switch adapts to medium instead of a low catalog default", async () => {
  const pane = { pane_id: "w1:p1", name: "codex-1", kind: "codex", status: "working", is_agent: true, machine: "", run: ["gpt-6.3-astra", "persistent"] };
  const { shared, els, calls } = bootPaneChips(pane);
  shared.modelsFor = async () => ({
    kind: "codex", default: "gpt-6.3-astra", default_effort: "persistent", efforts: ["persistent"],
    models: [{ id: "gpt-6.2-sol", efforts: ["low", "medium", "high"], default_effort: "low" }],
  });
  await shared.renderSessionChips(pane);
  await shared.switchSession({ model: "gpt-6.2-sol" });
  assert.equal(calls[0].body.effort, "medium");
  await shared.renderSessionChips(pane);
  const options = els.get("#p-effort").innerHTML;
  assert.doesNotMatch(options, /value="persistent"/);
  assert.match(options, /value="medium"/);
});

test("existing session with unobserved effort does not display new launch medium policy or mutated machine config", async () => {
  const pane = { pane_id: "w1:p3", name: "codex-old", kind: "codex", status: "idle", is_agent: true, machine: "", run: ["gpt-6.1-sol", ""] };
  const { shared, els } = bootPaneChips(pane);
  let machineDefault = "";
  shared.modelsFor = async () => ({
    kind: "codex", default: "gpt-6.1-sol", default_effort: machineDefault,
    models: [{ id: "gpt-6.1-sol", efforts: ["low", "medium", "high"], default_effort: "low" }],
  });
  await shared.renderSessionChips(pane);
  assert.equal(els.get("#p-effort").value, "");

  // Changing machine config default_effort to high must not relabel the historical pane.
  machineDefault = "high";
  await shared.renderSessionChips(pane, true);
  assert.equal(els.get("#p-effort").value, "");
});
