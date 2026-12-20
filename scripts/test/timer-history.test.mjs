import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const timersSrc = fs.readFileSync(path.join(ROOT, "web/app-timers.js"), "utf8");
const settingsCss = fs.readFileSync(path.join(ROOT, "web/app-settings.css"), "utf8");

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (c) => set.add(c),
    remove: (c) => set.delete(c),
    toggle: (c, force) => (force === undefined ? (set.has(c) ? set.delete(c) : set.add(c)) : (force ? set.add(c) : set.delete(c))),
    contains: (c) => set.has(c),
  };
}

function makeHarness(historyResponses = {}, options = {}) {
  const listeners = { bodyClick: [], docKeydown: [], drawerClick: [] };
  const attrsMap = () => {
    const attrs = {};
    return {
      attrs,
      setAttribute(k, v) { attrs[k] = String(v); },
      getAttribute(k) { return attrs[k] ?? null; },
    };
  };

  let drawerEl = null;
  const subEls = {
    "#th-title": { textContent: "" },
    "#th-spec": { innerHTML: "" },
    "#th-summary-line": { innerHTML: "" },
    "#th-filters": { innerHTML: "", ...attrsMap() },
    "#th-body": { innerHTML: "" },
    "[data-close-history]": { title: "", ...attrsMap() },
  };
  const vAuto = {
    classList: makeClassList(),
    querySelector: (sel) => (sel === "#th-drawer" ? drawerEl : null),
    appendChild(el) { drawerEl = el; return el; },
  };
  const autoBody = {
    addEventListener(type, fn) { if (type === "click") listeners.bodyClick.push(fn); },
  };
  const rows = [];
  const toasts = [];
  const apiCalls = [];
  const locationObj = { hash: "#/auto/timers" };
  const documentObj = {
    createElement(tag) {
      const a = attrsMap();
      return {
        tagName: tag.toUpperCase(),
        id: "",
        className: "",
        hidden: false,
        innerHTML: "",
        classList: makeClassList(),
        ...a,
        querySelector: (sel) => subEls[sel] || null,
        addEventListener(type, fn) { if (type === "click") listeners.drawerClick.push(fn); },
      };
    },
    addEventListener(type, fn) { if (type === "keydown") listeners.docKeydown.push(fn); },
    querySelector: () => null,
  };

  let exported = null;
  const shared = {
    $: (sel) => {
      if (sel === "#v-auto") return vAuto;
      if (sel === "#auto-body") return autoBody;
      if (sel.startsWith("#auto-body li.row[data-timer-id=")) {
        const m = sel.match(/"([^"]+)"/);
        return rows.find((r) => r.dataset.timerId === m?.[1]) || null;
      }
      if (sel.startsWith("#auto-body [data-open-history=")) {
        const m = sel.match(/"([^"]+)"/);
        return rows.find((r) => r.dataset.timerId === m?.[1])?._btn || null;
      }
      return null;
    },
    $$: (sel) => (sel === "#auto-body li.row[data-timer-id]" ? rows : []),
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    cardTitle: (_ico, title) => `<span>${title}</span>`,
    tx: (_k, zh, vars) => (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => String(vars[k] ?? "")) : zh),
    sepTime: (t) => `T(${t})`,
    fullTime: (t) => `FULL(${t})`,
    convName: (th) => `CH(${th})`,
    syncPick: () => {},
    toast: (msg, tone) => toasts.push({ msg, tone }),
    api: async (url) => {
      apiCalls.push(url);
      if (historyResponses[url] instanceof Error) throw historyResponses[url];
      return historyResponses[url];
    },
    autoData: { inbox: {} },
    sup: { workers: options.workers || [] },
    hist: options.hist || [],
    KIND_LABEL: { claude: "Claude" },
    workerHref: (w) => (w?.pane_id ? `#/p/${encodeURIComponent(w.pane_id)}` : ""),
  };

  const sandbox = {
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        exported = it.next().value;
        it.next();
      },
    },
    duomuExt: { timerChannels: () => "" },
    document: documentObj,
    location: locationObj,
    CSS: { escape: (s) => String(s) },
    setTimeout: () => {},
    requestAnimationFrame: (fn) => fn(),
    Date,
    console,
    URLSearchParams,
    Intl,
    Map,
    Set,
    Array,
    Object,
    String,
    Number,
    Math,
    Boolean,
    RegExp,
    JSON,
    encodeURIComponent,
    decodeURIComponent,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(timersSrc, sandbox);

  const registerRows = (timers) => {
    rows.length = 0;
    for (const t of timers) {
      const btn = { classList: makeClassList(), ...attrsMap(), focused: false, focus() { this.focused = true; } };
      rows.push({
        dataset: { timerId: t.id },
        classList: makeClassList(),
        scrolled: false,
        scrollIntoView() { this.scrolled = true; },
        querySelector: (sel) => (sel === "[data-open-history]" ? btn : null),
        _btn: btn,
      });
    }
  };

  return {
    exported,
    vAuto,
    subEls,
    rows,
    toasts,
    apiCalls,
    locationObj,
    getDrawer: () => drawerEl,
    listeners,
    registerRows,
  };
}

test("timersHTML renders history button on active and ended timers while preserving danger delete", () => {
  const h = makeHarness();
  const timers = [
    { id: "tm1", enabled: true, title: "库存监控", spec: "every 30m", text: "巡检 SKU", target: "stock-watcher", next_run: "2026-12-20T18:30:00Z" },
    { id: "tm2", enabled: false, title: "发布核对", spec: "at 2026-12-19 21:00", text: "核对校验和", target: "", last_run: "2026-12-19T21:00:00Z" },
  ];
  const html = h.exported.timersHTML(timers);
  assert.match(html, /data-open-history="tm1"/);
  assert.match(html, /data-edit-timer="tm1"/);
  assert.match(html, /class="btn ghost small danger" data-del-timer="tm1"/);
  assert.match(html, /data-open-history="tm2"/);
  assert.doesNotMatch(html, /data-edit-timer="tm2"/);
  assert.match(html, /class="btn ghost small danger" data-del-timer="tm2"/);
});

test("history drawer fetches API, filters statuses, expands ONLY single error_line, and jumps to session", async () => {
  const timers = [
    { id: "tm_ops", enabled: true, title: "多机同步", spec: "daily 08:30", text: "巡检节点", target: "ops-sync", next_run: "2026-12-21T08:30:00Z" },
  ];
  const payload = {
    timer_id: "tm_ops",
    retention: { max_runs: 20, max_days: 30 },
    counts: { total: 2, running: 0, ok: 1, failed: 1 },
    runs: [
      {
        id: 201,
        timer_id: "tm_ops",
        fired_at: "2026-12-20T08:30:00Z",
        duration_ms: 14200,
        status: "failed",
        summary: "同步节点超时。",
        error_line: "ssh node-02: dial tcp 192.0.2.2:22: i/o timeout",
        errorDetail: "should never be rendered",
        worker_or_thread_ref: "worker:ops-sync",
        ref_label: "ops-sync",
      },
      {
        id: 200,
        timer_id: "tm_ops",
        fired_at: "2026-12-19T08:30:00Z",
        duration_ms: 12000,
        status: "ok",
        summary: "所有节点同步完成。",
        error_line: "",
        worker_or_thread_ref: "ext:larkx:oc_standup",
        ref_label: "研发例会群",
      },
    ],
  };
  const h = makeHarness(
    { "/api/super/timers/tm_ops/history": payload },
    { workers: [{ name: "ops-sync", pane_id: "hub:w1:p2", ended: false, created_at: "2026-12-20T00:00:00Z" }] },
  );
  h.exported.timersHTML(timers);
  h.registerRows(timers);

  h.exported.openTimerHistory("tm_ops");
  await new Promise((r) => setImmediate(r));

  assert.deepEqual(h.apiCalls, ["/api/super/timers/tm_ops/history"]);
  assert.equal(h.vAuto.classList.contains("th-drawer-open"), true);
  assert.equal(h.getDrawer().hidden, false);
  assert.equal(h.subEls["#th-title"].textContent, "多机同步");
  assert.match(h.subEls["#th-summary-line"].innerHTML, /近 20 次 · 成功 1 \/ 失败 1/);
  assert.match(h.subEls["#th-body"].innerHTML, /查看报错/);
  assert.doesNotMatch(h.subEls["#th-body"].innerHTML, /th-err-box/);

  // Expand failure error box -> renders ONLY error_line (no errorDetail).
  h.listeners.drawerClick[0]({
    target: { closest: (sel) => (sel === "[data-toggle-error]" ? { dataset: { toggleError: "201" } } : null) },
  });
  assert.match(h.subEls["#th-body"].innerHTML, /th-err-box/);
  assert.match(h.subEls["#th-body"].innerHTML, /ssh node-02: dial tcp 192\.0\.2\.2:22: i\/o timeout/);
  assert.doesNotMatch(h.subEls["#th-body"].innerHTML, /should never be rendered/);
  assert.doesNotMatch(h.subEls["#th-body"].innerHTML, /th-err-detail/);

  // Filter to ok only.
  h.listeners.drawerClick[0]({
    target: { closest: (sel) => (sel === "[data-history-filter]" ? { dataset: { historyFilter: "ok" } } : null) },
  });
  assert.match(h.subEls["#th-body"].innerHTML, /所有节点同步完成/);
  assert.doesNotMatch(h.subEls["#th-body"].innerHTML, /同步节点超时/);

  // Jump to ext channel session -> closes drawer and sets #/inbox/larkx/oc_standup.
  h.listeners.drawerClick[0]({
    target: { closest: (sel) => (sel === "[data-jump-ref]" ? { dataset: { jumpRef: "ext:larkx:oc_standup", jumpLabel: "研发例会群" } } : null) },
  });
  assert.equal(h.locationObj.hash, "#/inbox/larkx/oc_standup");
  assert.equal(h.vAuto.classList.contains("th-drawer-open"), false);

  // Reopen and jump to worker session -> sets #/p/...
  h.exported.openTimerHistory("tm_ops");
  await new Promise((r) => setImmediate(r));
  h.listeners.drawerClick[0]({
    target: { closest: (sel) => (sel === "[data-jump-ref]" ? { dataset: { jumpRef: "worker:ops-sync", jumpLabel: "ops-sync" } } : null) },
  });
  assert.equal(h.locationObj.hash, "#/p/hub%3Aw1%3Ap2");
});

test("Escape closes open history drawer and restores button focus", async () => {
  const timers = [{ id: "tm_empty", enabled: true, title: "周末巡检", spec: "weekly sat 10:00", text: "扫描依赖", target: "" }];
  const h = makeHarness({
    "/api/super/timers/tm_empty/history": {
      timer_id: "tm_empty",
      retention: { max_runs: 20, max_days: 30 },
      counts: { total: 0, running: 0, ok: 0, failed: 0 },
      runs: [],
    },
  });
  h.exported.timersHTML(timers);
  h.registerRows(timers);
  h.exported.openTimerHistory("tm_empty");
  await new Promise((r) => setImmediate(r));

  assert.match(h.subEls["#th-body"].innerHTML, /还没有执行记录/);
  let prevented = false;
  h.listeners.docKeydown[0]({ key: "Escape", preventDefault() { prevented = true; } });
  assert.equal(prevented, true);
  assert.equal(h.vAuto.classList.contains("th-drawer-open"), false);
  assert.equal(h.rows[0]._btn.focused, true);
});

test("app-settings.css excludes prototype-only data-viewport mobile overrides", () => {
  assert.doesNotMatch(settingsCss, /data-viewport/);
});
