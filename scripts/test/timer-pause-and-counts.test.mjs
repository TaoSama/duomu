import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const ROOT = path.resolve(import.meta.dirname, "../..");
const timersSrc = fs.readFileSync(path.join(ROOT, "web/app-timers.js"), "utf8");
const settingsCss = fs.readFileSync(path.join(ROOT, "web/app-settings.css"), "utf8");
const readerCss = fs.readFileSync(path.join(ROOT, "web/app-reader.css"), "utf8");
const inboxSettingsSrc = fs.readFileSync(path.join(ROOT, "web/app-inbox-search-settings.js"), "utf8");
const authStateSrc = fs.readFileSync(path.join(ROOT, "web/app-auth-state.js"), "utf8");
const autoViewsSrc = fs.readFileSync(path.join(ROOT, "web/app-automation-views.js"), "utf8");
const readoutsSrc = fs.readFileSync(path.join(ROOT, "web/workbench-readouts.js"), "utf8");
const snoozeSrc = fs.readFileSync(path.join(ROOT, "web/workbench-snooze.js"), "utf8");
const todayDataSrc = fs.readFileSync(path.join(ROOT, "web/workbench-today-data.js"), "utf8");

function makeTimersHarness() {
  const autoListeners = {};
  const focused = [];
  const formHead = { innerHTML: "" };
  const form = {
    dataset: {},
    closest: () => ({ querySelector: () => formHead, before() {} }),
  };
  let activeElement = null;
  const region = {
    innerHTML: "",
    contains: (el) => !!el && el._inRegion === true,
    querySelector(sel) {
      const m = /^\[data-timer-filter="([^"]+)"\]$/.exec(sel);
      if (m) {
        return {
          _inRegion: true,
          dataset: { timerFilter: m[1] },
          focus(opts) {
            focused.push({ filter: m[1], opts });
            activeElement = this;
          },
        };
      }
      return null;
    },
  };
  let exported = null;
  const shared = {
    $: (sel) => {
      if (sel === "#tm-list-region") return region;
      if (sel === "#timer-form") return form;
      if (sel === "#auto-body") {
        return {
          addEventListener(type, fn) {
            (autoListeners[type] ||= []).push(fn);
          },
        };
      }
      return null;
    },
    $$: () => [],
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    cardTitle: (_ico, title) => `<span>${title}</span>`,
    tx: (_k, zh, vars) => (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => String(vars[k] ?? "")) : zh),
    sepTime: (t) => `T(${t})`,
    fullTime: (t) => `FULL(${t})`,
    convName: (th) => `CH(${th})`,
    syncPick: () => {},
    toast: () => {},
    api: async () => ({}),
    autoData: { inbox: {}, timers: { timers: [] } },
    sup: { workers: [] },
    hist: [],
    KIND_LABEL: {},
    workerHref: () => "",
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
    document: {
      get activeElement() { return activeElement; },
      addEventListener() {},
      querySelector: () => null,
    },
    CSS: { escape: (s) => String(s) },
    setTimeout: () => {},
    Date, Intl, Map, Set, Array, Object, String, Number, Math, Boolean, RegExp, JSON,
    encodeURIComponent, decodeURIComponent,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(timersSrc, sandbox);
  return {
    exported,
    region,
    form,
    formHead,
    focused,
    autoListeners,
    setActiveElement: (el) => { activeElement = el; },
  };
}

test("timers view renders segmented counts, light toggles, read-only closed state, and filters cleanly", () => {
  const { exported, region } = makeTimersHarness();
  const timers = [
    { id: "tm1", enabled: true, paused: false, title: "库存监控", spec: "every 30m", text: "巡检 SKU", target: "stock-watcher", next_run: "2026-12-20T19:00:00Z", owner: "you" },
    { id: "tm2", enabled: true, paused: false, title: "晨间汇总", spec: "weekdays 09:00", text: "整理待办", target: "", next_run: "2026-12-21T09:00:00Z", owner: "collie" },
    { id: "tm3", enabled: true, paused: true, paused_at: "2026-12-20T12:00:00Z", title: "多机巡检", spec: "daily 08:30,20:30", text: "检查磁盘", target: "ops-sync", last_run: "2026-12-20T08:30:00Z", owner: "you" },
    { id: "tm4", enabled: false, paused: false, title: "发布核对", spec: "at 2026-12-19 21:00", text: "核对校验和", target: "", last_run: "2026-12-19T21:00:00Z", owner: "you" },
  ];

  const html = exported.timersHTML(timers);
  // Segmented control shows exact pure status counts (4 total = 2 active + 1 paused + 1 closed) and roving tabindex.
  assert.match(html, /data-timer-filter="all" aria-selected="true" tabindex="0">全部<span class="tm-seg-n">4<\/span>/);
  assert.match(html, /data-timer-filter="active" aria-selected="false" tabindex="-1">开启<span class="tm-seg-n">2<\/span>/);
  assert.match(html, /data-timer-filter="paused" aria-selected="false" tabindex="-1">暂停<span class="tm-seg-n">1<\/span>/);
  assert.match(html, /data-timer-filter="closed" aria-selected="false" tabindex="-1">已关<span class="tm-seg-n">1<\/span>/);

  // Active has checked switch; paused has unchecked switch + non-duplicated paused note; closed is read-only.
  assert.match(html, /role="switch" aria-checked="true"[^>]*data-toggle-timer-pause="tm1"/);
  assert.match(html, /role="switch" aria-checked="false"[^>]*data-toggle-timer-pause="tm3"/);
  assert.match(html, /<span class="tm-switch-state">已暂停<\/span>/);
  assert.match(html, /<span class="tm-paused-note">恢复后不补跑<\/span>/);
  assert.match(html, /<span class="tm-closed-label">已关闭<\/span>/);
  assert.doesNotMatch(html, /data-toggle-timer-pause="tm4"/);
  assert.doesNotMatch(html, /data-edit-timer="tm4"/);

  // Legacy owner "collie" is displayed as "Duomu" (zero legacy "collie" copy).
  assert.match(html, /Duomu 设的/);
  assert.doesNotMatch(html, /collie/i);

  // Switching filter to "paused" updates only #tm-list-region and displays only tm3 without closed disclosure.
  exported.setTimerFilter("paused");
  assert.match(region.innerHTML, /data-timer-id="tm3"/);
  assert.doesNotMatch(region.innerHTML, /data-timer-id="tm1"/);
  assert.doesNotMatch(region.innerHTML, /data-timer-id="tm4"/);
  assert.doesNotMatch(region.innerHTML, /data-ended-timers/);

  // Switching filter to "closed" shows tm4 directly in the main list without requiring fold expansion.
  exported.setTimerFilter("closed");
  assert.match(region.innerHTML, /data-timer-id="tm4"/);
  assert.doesNotMatch(region.innerHTML, /data-timer-id="tm1"/);
  assert.doesNotMatch(region.innerHTML, /data-ended-timers/);

  // Static dot rule has zero CSS animation and zero review-draft labels.
  assert.doesNotMatch(settingsCss, /\.tm-dot[^}]*animation/i);
  assert.doesNotMatch(settingsCss, /variant\s*c/i);
});

test("partial list patch preserves drafts, updates switches while editing, and preserves keyboard tab focus", () => {
  const { exported, region, form, formHead, focused, autoListeners } = makeTimersHarness();
  const timers = [
    { id: "tm1", enabled: true, paused: false, title: "库存监控", spec: "every 30m", text: "巡检 SKU", target: "", next_run: "2026-12-20T19:00:00Z", owner: "you" },
    { id: "tm2", enabled: true, paused: false, title: "晨间汇总", spec: "weekdays 09:00", text: "整理待办", target: "", next_run: "2026-12-21T09:00:00Z", owner: "you" },
  ];
  exported.timersHTML(timers);

  // Simulate editing tm1 while toggling tm1 to paused: switch flips and edit header updates without replacing form.
  exported.timerEditing = "tm1";
  form.dataset.editId = "tm1";
  form.draftText = "未提交的草稿";
  assert.equal(exported.applyUpdatedTimer({ ...timers[0], paused: true, paused_at: "2026-12-20T18:00:00Z" }), true);
  assert.equal(form.draftText, "未提交的草稿");
  assert.match(region.innerHTML, /role="switch" aria-checked="false"[^>]*data-toggle-timer-pause="tm1"/);
  assert.match(formHead.innerHTML, /保持已暂停状态/);

  // Keyboard tablist navigation (ArrowRight/ArrowLeft/Home/End) switches filter and restores focus.
  const dispatchKey = (key, fromFilter) => {
    let prevented = false;
    const ev = {
      key,
      preventDefault() { prevented = true; },
      target: { closest: (sel) => (sel === "[data-timer-filter]" ? { dataset: { timerFilter: fromFilter } } : null) },
    };
    for (const fn of autoListeners.keydown || []) fn(ev);
    return prevented;
  };
  assert.equal(dispatchKey("ArrowRight", "all"), true);
  assert.equal(exported.timerFilter, "active");
  assert.equal(focused.at(-1)?.filter, "active");

  assert.equal(dispatchKey("End", "active"), true);
  assert.equal(exported.timerFilter, "closed");
  assert.equal(focused.at(-1)?.filter, "closed");

  assert.equal(dispatchKey("ArrowLeft", "closed"), true);
  assert.equal(exported.timerFilter, "paused");
  assert.equal(focused.at(-1)?.filter, "paused");

  assert.equal(dispatchKey("Home", "paused"), true);
  assert.equal(exported.timerFilter, "all");
  assert.equal(focused.at(-1)?.filter, "all");
});

test("SSE timers-version wiring and compact desktop/44px mobile touch sizing stay aligned", () => {
  assert.match(authStateSrc, /addEventListener\("timers-version"/);
  assert.match(authStateSrc, /shared\.timersVersionChanged\?\.\(\)/);
  assert.match(autoViewsSrc, /function timersVersionChanged\(\)/);
  assert.match(autoViewsSrc, /shared\.patchTimersList\?\.\(ts\)/);
  assert.match(inboxSettingsSrc, /compact:\s*true/);
  assert.match(readerCss, /\.ask\.ask-compact\s+\.sheet-foot\s+\.btn\s*\{[^}]*height:\s*var\(--btn-h\)/);
  assert.doesNotMatch(settingsCss, /\.seg\.tm-filter-seg\s+button\s*\{[^}]*height:\s*44px/);
});

test("applyUpdatedTimer handles Go omitempty resume response (omitted paused/paused_at) immediately", () => {
  const { exported, region, form, formHead } = makeTimersHarness();
  const pausedTimer = {
    id: "tm1", enabled: true, paused: true, paused_at: "2026-12-21T01:00:00Z",
    title: "库存监控", spec: "weekdays 09:00", text: "巡检 SKU", target: "",
    next_run: "2026-12-21T09:00:00Z", owner: "you",
  };
  exported.timersHTML([pausedTimer]);
  exported.timerEditing = "tm1";
  form.dataset.editId = "tm1";

  // Simulate exact Go JSON response for /resume where paused=false & paused_at=nil are omitted by omitempty.
  const goResumeResp = {
    id: "tm1", enabled: true, title: "库存监控", spec: "weekdays 09:00",
    text: "巡检 SKU", target: "", next_run: "2026-12-22T09:00:00Z", owner: "you",
  };
  assert.equal(exported.applyUpdatedTimer(goResumeResp), true);
  const current = exported.timerById("tm1");
  assert.equal(current.paused, false);
  assert.equal("paused_at" in current, false);
  assert.match(region.innerHTML, /role="switch" aria-checked="true"[^>]*data-toggle-timer-pause="tm1"/);
  assert.doesNotMatch(formHead.innerHTML, /保持已暂停状态/);
});

test("invalidateAuto supersedes in-flight timers GET so newer version is never swallowed by stale response", async () => {
  const convSrc = fs.readFileSync(path.join(ROOT, "web/app-inbox-conversation.js"), "utf8");
  const resolvers = [];
  let apiCalls = 0;
  let exported = null;
  const shared = {
    $: () => ({ addEventListener() {} }),
    api: (url) => {
      if (url === "/api/super/timers") {
        apiCalls++;
        return new Promise((resolve, reject) => resolvers.push({ resolve, reject }));
      }
      return Promise.resolve({});
    },
    signOutVersion: 0,
    view: "auto",
    workbench: { refreshInboxCount() {} },
    registerView() {},
    openAuto() {},
    replaceHash() {},
    store: { set() {} },
    sup: {},
    openTaskFile() {},
    inboxList: { cancelRead() {}, forOpen: (x) => x, present: () => ({ convs: [] }) },
    inboxOpen: () => false,
    shownAutoTab: () => "timers",
    bindTabs() {},
  };
  const ctx = vm.createContext({
    duomuApp: { register(gen) { const it = gen(shared); exported = it.next().value; it.next(); } },
    duomuExt: { learn() {}, init() {} },
    document: { addEventListener() {} },
    window: { addEventListener() {} },
    setTimeout: () => 0,
    Promise, Object, Array, Set, Map, Math, JSON, Date,
  });
  ctx.globalThis = ctx;
  vm.runInContext(convSrc, ctx);

  // Start GET #1 (pre-pause).
  const p1 = exported.fetchAuto("timers");
  assert.equal(apiCalls, 1);

  // Newer timers-version arrives while GET #1 is still in flight.
  exported.invalidateAuto("timers");
  const p2 = exported.fetchAuto("timers");
  assert.equal(apiCalls, 2, "must issue a fresh GET instead of reusing stale in-flight request");

  // Resolve GET #2 (paused=true) BEFORE stale GET #1 (paused=false).
  resolvers[1].resolve({ timers: [{ id: "tm1", enabled: true, paused: true }] });
  const r2 = await p2;
  assert.equal(r2.timers[0].paused, true);

  resolvers[0].resolve({ timers: [{ id: "tm1", enabled: true, paused: false }] });
  const r1 = await p1;
  assert.equal(r1.timers[0].paused, true, "stale GET #1 must not return stale data");
  assert.equal(exported.autoData.timers.timers[0].paused, true, "stale GET #1 must not overwrite autoData.timers");
  assert.equal(apiCalls, 2, "must not fire redundant GET #3 when GET #2 already fulfilled latest version");
});

test("background timers-version GET 503 preserves existing timer form drafts and renders retry in list region", async () => {
  let exported = null;
  const prepended = [];
  const existingForm = { id: "timer-form", draftValue: "编辑中的草稿" };
  let bodyReplaced = false;
  const region = {
    innerHTML: '<ul class="rows"><li data-timer-id="tm1"></li></ul>',
    querySelector: (sel) => (sel === "[data-tm-refresh-err]" ? prepended[0] || null : null),
    prepend(node) { prepended.unshift(node); },
  };
  const body = {
    _sig: "old",
    clientHeight: 600,
    scrollHeight: 600,
    scrollTop: 0,
    get innerHTML() { return ""; },
    set innerHTML(_v) { bodyReplaced = true; },
    querySelector(sel) {
      if (sel === "#timer-form") return existingForm;
      if (sel === "#tm-list-region") return region;
      return null;
    },
  };
  let invalidated = 0;
  const shared = {
    $: (sel) => (sel === "#auto-body" ? body : null),
    esc: (s) => String(s ?? ""),
    ico: () => "",
    view: "auto",
    autoTab: "timers",
    shownAutoTab: () => "timers",
    hooksSub: () => "",
    workbenchInbox: () => false,
    autoSources: () => ["timers"],
    autoData: { timers: { timers: [] } },
    autoErr: {},
    autoInflight: {},
    invalidateAuto: (src) => { if (src === "timers") invalidated++; },
    fetchAuto: (src) => (src === "timers" ? Promise.reject(new Error("HTTP 503")) : Promise.resolve({})),
    updateTimerChannels() {},
    AT_BOTTOM_PX: 40,
  };
  const ctx = vm.createContext({
    duomuApp: { register(gen) { const it = gen(shared); exported = it.next().value; it.next(); } },
    document: {
      addEventListener() {},
      createElement: (tag) => ({ tag, className: "", attrs: {}, innerHTML: "", setAttribute(k, v) { this.attrs[k] = v; } }),
    },
    window: { addEventListener() {} },
    Promise, Object, Array, Set, Map, JSON, Date, console,
  });
  ctx.globalThis = ctx;
  vm.runInContext(autoViewsSrc, ctx);

  exported.timersVersionChanged();
  await new Promise((r) => setTimeout(r, 10));

  assert.equal(invalidated, 1);
  assert.equal(bodyReplaced, false, "background 503 must NOT replace #auto-body and wipe #timer-form");
  assert.equal(existingForm.draftValue, "编辑中的草稿");
  assert.equal(prepended.length, 1);
  assert.match(prepended[0].innerHTML, /HTTP 503/);
  assert.match(prepended[0].innerHTML, /data-auto-retry="timers"/);
});

test("workbench reloadTimers and readouts refreshTimers fetch fresh data on Today, Tomorrow, and Overview", async () => {
  const todaySrc = fs.readFileSync(path.join(ROOT, "web/workbench-today.js"), "utf8");
  const apiCalls = [];
  const todayWin = {
    addEventListener() {},
    removeEventListener() {},
    duomuWorkbenchShell: { messagesPath: "#/wb/messages" },
    duomuWorkbenchText: { title: (s) => String(s || ""), line: (s) => String(s || "") },
    duomuWorkbenchTodayStatus: { render: () => "" },
    duomuWorkbenchTriage: { render: () => "", sync() {} },
  };
  let clickHandler = null;
  const mainEl = {
    innerHTML: "",
    addEventListener(type, fn) { if (type === "click") clickHandler = fn; },
    removeEventListener() {},
    querySelector: () => null,
    querySelectorAll: () => [],
  };
  const todayCtx = vm.createContext({
    window: todayWin,
    globalThis: todayWin,
    document: { hidden: false },
    AbortController,
    URLSearchParams,
    encodeURIComponent,
    Date, Map, Set, Array, Object, String, Number, Promise, console,
    setInterval: () => 1,
    clearInterval() {},
  });
  vm.runInContext(snoozeSrc, todayCtx);
  vm.runInContext(todayDataSrc, todayCtx);
  vm.runInContext(todaySrc, todayCtx);
  const agenda = todayWin.duomuWorkbenchToday.mount({
    api: async (url) => {
      apiCalls.push(url);
      if (url === "/api/super/timers") return { timers: [{ id: "tm1", enabled: true, paused: false, title: "晨检" }] };
      if (url.startsWith("/api/wb/agenda?")) return { rows: [{ title: "明日晨检" }] };
      return { files: [] };
    },
    esc: (s) => String(s ?? ""),
    ico: () => "",
    snapshot: () => ({ entries: [], workers: [], pending: [], triageReview: {} }),
    arrange: () => [],
    href: () => "#/",
    linkAttr: () => "",
  });

  // Open Today (day=0), let initial loads settle, then trigger reloadTimers().
  agenda.show(mainEl, { groups: [], modules: [] });
  await new Promise((r) => setTimeout(r, 10));
  const beforeTodayReload = apiCalls.filter((u) => u === "/api/super/timers").length;
  agenda.reloadTimers();
  await new Promise((r) => setTimeout(r, 10));
  const afterTodayReload = apiCalls.filter((u) => u === "/api/super/timers").length;
  assert.equal(afterTodayReload, beforeTodayReload + 1, "Today view reloadTimers must fetch /api/super/timers");

  // Switch to Tomorrow (day=1), then trigger reloadTimers().
  clickHandler({
    button: 0,
    target: { closest: (sel) => (sel === "[data-wb-agenda-day]" ? { dataset: { wbAgendaDay: "1" } } : null) },
  });
  await new Promise((r) => setTimeout(r, 10));
  const beforeTomorrowAgenda = apiCalls.filter((u) => u.startsWith("/api/wb/agenda?")).length;
  agenda.reloadTimers();
  await new Promise((r) => setTimeout(r, 10));
  const afterTomorrowAgenda = apiCalls.filter((u) => u.startsWith("/api/wb/agenda?")).length;
  assert.equal(afterTomorrowAgenda, beforeTomorrowAgenda + 1, "Tomorrow view reloadTimers must fetch /api/wb/agenda");
  agenda.hide();

  // Workbench readouts refreshTimers fetches fresh timers and invokes onChange.
  let loadCount = 0;
  let changeCount = 0;
  const roWin = { duomuWorkbenchShell: { messagesPath: "#/wb/messages" } };
  const roCtx = vm.createContext({
    window: roWin, globalThis: roWin, document: { hidden: false }, AbortController,
    Date, Map, Set, Array, Object, String, Number, Promise, console,
    setInterval: () => 1, clearInterval() {},
  });
  vm.runInContext(snoozeSrc, roCtx);
  vm.runInContext(readoutsSrc, roCtx);
  const now = new Date();
  const laterToday = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 23, 59, 0).toISOString();
  const ro = roWin.duomuWorkbenchReadouts.mount({
    api: async () => ({}),
    snapshot: () => ({ entries: [], workers: [], pending: [], machines: [] }),
    load: async (name) => {
      if (name !== "timers") return {};
      loadCount++;
      return { timers: loadCount === 1 ? [{ id: "tm1", enabled: true, paused: false, next_run: laterToday }] : [{ id: "tm1", enabled: true, paused: true, next_run: laterToday }] };
    },
    onChange: () => { changeCount++; },
  });
  const cfg = { groups: [{ id: "g1" }], modules: [{ id: "timers", group: "g1", kind: "link", url: "auto:timers" }] };
  ro.open(cfg, true);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(ro.project(cfg).moduleMetrics.timers.value, "1");
  ro.refreshTimers();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(loadCount, 2);
  assert.equal(ro.project(cfg).moduleMetrics.timers.value, "0");
  assert.ok(changeCount >= 2);
  ro.close();
});

test("workbench readouts and today agenda exclude paused timers from upcoming counts and schedule", () => {
  const now = new Date(2026, 11, 20, 8, 0, 0);
  const todayNext = new Date(2026, 11, 20, 10, 0, 0).toISOString();
  const todayLast = new Date(2026, 11, 20, 6, 0, 0).toISOString();
  const timers = [
    { id: "tm1", enabled: true, paused: false, title: "活跃任务", text: "active", next_run: todayNext },
    { id: "tm2", enabled: true, paused: true, title: "已暂停任务", text: "paused", next_run: todayNext, last_run: todayLast },
    { id: "tm3", enabled: false, paused: false, title: "已关闭任务", text: "closed", last_run: todayLast },
  ];

  // workbench-today-data.js: paused timer's next_run must NOT produce a future event row, while its past last_run remains done.
  const todayWin = {};
  const todayCtx = vm.createContext({ window: todayWin, globalThis: todayWin, Date, Map, Set, Array, Object, String, Number, encodeURIComponent });
  vm.runInContext(snoozeSrc, todayCtx);
  vm.runInContext(todayDataSrc, todayCtx);
  const { ordered } = todayWin.duomuWorkbenchTodayData.agendaItems(
    { entries: [], workers: [], pending: [], triageReview: {} },
    timers,
    now,
    true,
  );
  const upcoming = ordered.filter((r) => r.kind === "event");
  assert.deepEqual(Array.from(upcoming, (r) => r.title), ["活跃任务"]);
  const done = ordered.filter((r) => r.kind === "done");
  assert.ok(done.some((r) => r.title === "已暂停任务"), "past last_run of paused timer stays in done history");

  // workbench-readouts.js: 今日定时 readout counts only enabled && !paused timers on today.
  const roWin = {
    duomuWorkbenchShell: { messagesPath: "#/wb/messages" },
  };
  const roCtx = vm.createContext({
    window: roWin,
    globalThis: roWin,
    Date, Map, Set, Array, Object, String, Number, console,
    setInterval: () => 0,
    clearInterval() {},
  });
  vm.runInContext(snoozeSrc, roCtx);
  vm.runInContext(readoutsSrc, roCtx);
  const realNow = Date.now;
  Date.now = () => now.getTime();
  try {
    const store = roWin.duomuWorkbenchReadouts.mount({
      api: async () => ({}),
      load: async () => ({}),
      snapshot: () => ({ timers, entries: [], workers: [], pending: [], machines: [] }),
    });
    const out = store.project({
      groups: [{ id: "g1" }],
      modules: [{ id: "timers", group: "g1", kind: "link", url: "auto:timers" }],
    });
    assert.equal(out.moduleMetrics.timers.value, "1");
  } finally {
    Date.now = realNow;
  }
});

test("demo pause and resume endpoints update timer state, summary counts, and survive partial edits", async () => {
  const docsDemoSrc = fs.readFileSync(path.join(ROOT, "scripts/demo/inbox-docs-demo.js"), "utf8");
  const demoSrc = fs.readFileSync(path.join(ROOT, "scripts/demo/demo.js"), "utf8");
  const patchSrc = fs.readFileSync(path.join(ROOT, "scripts/demo/timers-demo.js"), "utf8");

  const storage = new Map();
  const win = {
    location: { href: "http://demo.local/", pathname: "/", search: "", hash: "" },
    localStorage: { getItem: (k) => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, String(v)), removeItem: (k) => storage.delete(k) },
    fetch: async () => new Response("{}", { status: 404 }),
    addEventListener() {},
    EventSource: class { close() {} },
    WebSocket: class { close() {} },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
  };
  const ctx = vm.createContext({
    window: win, self: win, globalThis: win, addEventListener() {},
    location: win.location, localStorage: win.localStorage,
    document: { documentElement: { dataset: {} }, addEventListener() {}, querySelector: () => null, querySelectorAll: () => [] },
    navigator: { serviceWorker: null, clipboard: { writeText: async () => {} } },
    Response, Headers, URL, URLSearchParams, Date, Math, JSON, Map, Set, Array, Object, String, Number, Promise,
    setTimeout: (fn) => { if (typeof fn === "function") queueMicrotask(fn); return 0; },
    clearTimeout() {}, setInterval: () => 0, clearInterval() {}, console,
  });
  vm.runInContext(docsDemoSrc, ctx);
  vm.runInContext(demoSrc, ctx);
  vm.runInContext(patchSrc, ctx);

  const initial = await (await win.fetch("/api/super/timers")).json();
  assert.deepEqual(initial.summary, { total: 5, active: 3, paused: 1, closed: 1 });

  // Pause tm1 -> active 2, paused 2.
  const pauseRes = await win.fetch("/api/super/timers/tm1/pause", { method: "POST" });
  assert.equal(pauseRes.status, 200);
  const paused = await pauseRes.json();
  assert.equal(paused.paused, true);

  const afterPause = await (await win.fetch("/api/super/timers")).json();
  assert.deepEqual(afterPause.summary, { total: 5, active: 2, paused: 2, closed: 1 });

  // Partial edit while paused preserves paused state.
  const editRes = await win.fetch("/api/super/timers/tm1", { method: "POST", body: JSON.stringify({ text: "暂停中编辑" }) });
  const edited = await editRes.json();
  assert.equal(edited.paused, true);
  assert.equal(edited.text, "暂停中编辑");

  // Resume tm1 -> active 3, paused 1.
  const resumeRes = await win.fetch("/api/super/timers/tm1/resume", { method: "POST" });
  assert.equal(resumeRes.status, 200);
  const resumed = await resumeRes.json();
  assert.equal(resumed.paused, false);
  assert.ok(resumed.next_run);

  const afterResume = await (await win.fetch("/api/super/timers")).json();
  assert.deepEqual(afterResume.summary, { total: 5, active: 3, paused: 1, closed: 1 });
});
