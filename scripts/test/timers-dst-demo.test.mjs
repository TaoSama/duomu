import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

function loadTimersModule(initialTimers = [], { ask = async () => null } = {}) {
  const source = readFileSync(new URL("../../web/app-timers.js", import.meta.url), "utf8");
  const listeners = new Map();
  const makeClassList = (init = []) => {
    const s = new Set(init);
    return {
      add: (c) => s.add(c),
      remove: (c) => s.delete(c),
      toggle: (c, f) => (f === undefined ? (s.has(c) ? s.delete(c) : s.add(c)) : (f ? s.add(c) : s.delete(c))),
      contains: (c) => s.has(c),
    };
  };
  const makeSelect = (pairs, value = "") => {
    const options = pairs.map(([v, t]) => ({ value: v, textContent: t, dataset: {}, remove() {} }));
    const label = { hidden: false };
    return {
      value,
      options,
      get selectedOptions() { return [options.find((o) => o.value === this.value) || options[0]].filter(Boolean); },
      querySelectorAll: () => [],
      appendChild(o) { options.push(o); },
      closest: (q) => (q === "label" ? label : null),
    };
  };
  const modeButtons = ["daily", "weekdays", "weekly", "every", "once", "custom"].map((m) => ({
    dataset: { mode: m },
    classList: makeClassList(),
    hasAttribute: () => false,
    closest(q) { return q === "#timer-form" ? form : q === "button[type=button]" ? this : null; },
  }));
  let rawText = "";
  const form = {
    dataset: { mode: "weekdays" },
    clock: { value: "09:00" },
    every_n: { value: "2" },
    every_u: makeSelect([["m", "m"], ["h", "h"], ["d", "d"]], "h"),
    at: { value: "2099-01-01T09:00" },
    text: {
      get value() { return rawText; },
      set value(v) { rawText = String(v ?? "").replace(/\r\n?/g, "\n"); },
    },
    target: makeSelect([["", "Duomu"], ["worker-a", "worker-a"]], ""),
    channel: makeSelect([["", "Duomu"], ["ext:chat:1", "Chat 1"]], ""),
    closest: () => null,
    querySelector: (q) => (q === ".tm-sum" ? { textContent: "", classList: makeClassList() } : null),
    querySelectorAll: (q) => (q === ".tm-mode button" ? modeButtons : []),
  };
  const autoBody = {
    addEventListener(type, fn) { listeners.set(type, fn); },
    removeEventListener(type) { listeners.delete(type); },
  };
  const shared = {
    $: (q) => (q === "#auto-body" ? autoBody : q === "#timer-form" ? form : null),
    $$: () => [],
    esc: (s) => String(s ?? ""),
    ico: () => "",
    cardTitle: (_i, t) => t,
    syncPick: () => {},
    convName: (id) => id,
    sepTime: (t) => String(t || ""),
    autoData: { inbox: {} },
    sup: { workers: [] },
    KIND_LABEL: {},
    ask: (opts) => { asked.push(opts); return ask(opts); },
    toast: (msg, _kind, opts) => toasts.push(opts ? { msg, opts } : msg),
    tx: (key, zh, vars) => (vars ? zh.replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh),
  };
  const asked = [], toasts = [];
  let api = null;
  const ctx = vm.createContext({
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        api = it.next().value;
        it.next();
      },
    },
    duomuExt: { timerChannels: () => '<option value="ext:chat:1">Chat 1</option>' },
    document: { createElement: () => ({ value: "", textContent: "", dataset: {}, remove() {} }) },
    Date, Intl, Object, Set, String, Number, Math, setTimeout: () => {}, clearTimeout: () => {},
  });
  vm.runInContext(source, ctx, { filename: "web/app-timers.js" });
  api.timersHTML(initialTimers);
  return { api, form, modeButtons, asked, toasts, click: (target) => listeners.get("click")({ target }) };
}

test("clicking already-selected mode button or toggling back does not emit schedule or timezone on text-only edit", () => {
  const { api, form, modeButtons, click } = loadTimersModule([
    { id: "tm1", spec: "weekdays 09:00", text: "old", thread: "chat:main", target: "", enabled: true },
  ]);
  api.editTimer("tm1");

  // No-op save yields an empty payload (caller exits edit mode without sending an API request).
  assert.deepEqual({ ...api.timerUpdatePayload(form, api.timerSpec(form)) }, {});

  // Click already-selected "weekdays" button, then edit only text.
  click(modeButtons.find((b) => b.dataset.mode === "weekdays"));
  form.text.value = "edited text";
  const r1 = api.timerSpec(form);
  assert.deepEqual(JSON.parse(JSON.stringify(api.timerUpdatePayload(form, r1))), { text: "edited text", if_match: { text: "old" } });

  // Switch to "daily" and back to "weekdays" without changing clock: still text-only.
  click(modeButtons.find((b) => b.dataset.mode === "daily"));
  click(modeButtons.find((b) => b.dataset.mode === "weekdays"));
  const r2 = api.timerSpec(form);
  assert.deepEqual(JSON.parse(JSON.stringify(api.timerUpdatePayload(form, r2))), { text: "edited text", if_match: { text: "old" } });
});

test("opening a legacy timer with CRLF text and saving unchanged produces an empty patch", () => {
  const { api, form } = loadTimersModule([
    { id: "tm-crlf", spec: "daily 09:00", text: "Review line one\r\nReview line two", thread: "chat:main", target: "", enabled: true },
  ]);
  api.editTimer("tm-crlf");
  assert.equal(form.text.value, "Review line one\nReview line two");
  assert.deepEqual({ ...api.timerUpdatePayload(form, api.timerSpec(form)) }, {});

  // Changing only channel must not rewrite the untouched CRLF text.
  form.channel.value = "ext:chat:1";
  assert.deepEqual(JSON.parse(JSON.stringify(api.timerUpdatePayload(form, api.timerSpec(form)))), { thread: "ext:chat:1", if_match: { thread: "chat:main" } });
});

test("once timer UI rejects nonexistent DST gap time and sends exact RFC3339 instant on overlap", () => {
  const appTimersPath = fileURLToPath(new URL("../../web/app-timers.js", import.meta.url));
  const probe = `
    const fs = require("node:fs");
    const vm = require("node:vm");
    const source = fs.readFileSync(${JSON.stringify(appTimersPath)}, "utf8");
    const form = { dataset: { mode: "once" }, at: { value: process.env.TEST_AT }, clock: { value: "09:00" }, text: { value: "hi" }, target: { value: "" }, channel: { value: "" }, querySelectorAll: () => [] };
    const shared = { $: () => ({ addEventListener() {} }), $$: () => [], esc: String, ico: () => "", cardTitle: (_i, t) => t, syncPick() {}, convName: (x) => x, autoData: { inbox: {} }, sup: { workers: [] }, KIND_LABEL: {} };
    let api;
    vm.runInNewContext(source, { duomuApp: { register(g) { const it = g(shared); api = it.next().value; it.next(); } }, duomuExt: { timerChannels: () => "" }, Date, Intl, Object, Set, String, Number, Math, setTimeout: () => {} });
    process.stdout.write(JSON.stringify(api.timerSpec(form)));
  `;

  // America/New_York 2027-03-14 02:30 does not exist (clocks jump 02:00 -> 03:00).
  const nyOut = execFileSync(process.execPath, ["-e", probe], {
    env: { ...process.env, TZ: "America/New_York", TEST_AT: "2027-03-14T02:30" },
    encoding: "utf8",
  });
  const nyRes = JSON.parse(nyOut);
  assert.ok(nyRes.err, `expected error for NY DST gap, got ${nyOut}`);

  // Europe/Berlin 2027-10-31 02:30 occurs twice; browser resolves to first (+02:00 = 00:30Z).
  const deOut = execFileSync(process.execPath, ["-e", probe], {
    env: { ...process.env, TZ: "Europe/Berlin", TEST_AT: "2027-10-31T02:30" },
    encoding: "utf8",
  });
  const deRes = JSON.parse(deOut);
  assert.equal(deRes.spec, "at 2027-10-31 02:30");
  assert.equal(deRes.at, "2027-10-31T02:30:00+02:00");
  assert.equal(new Date(deRes.at).toISOString(), "2027-10-31T00:30:00.000Z");
});

test("public demo timers-demo.js preserves omitted spec, next_run, target and thread on partial edit", async () => {
  const docsDemoSrc = readFileSync(new URL("../demo/inbox-docs-demo.js", import.meta.url), "utf8");
  const demoSrc = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  const patchSrc = readFileSync(new URL("../demo/timers-demo.js", import.meta.url), "utf8");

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
    window: win,
    self: win,
    globalThis: win,
    addEventListener() {},
    location: win.location,
    localStorage: win.localStorage,
    document: { documentElement: { dataset: {} }, addEventListener() {}, querySelector: () => null, querySelectorAll: () => [] },
    navigator: { serviceWorker: null, clipboard: { writeText: async () => {} } },
    Response,
    Headers,
    URL,
    URLSearchParams,
    Date,
    Math,
    JSON,
    Map,
    Set,
    Array,
    Object,
    String,
    Number,
    Promise,
    setTimeout: (fn) => { if (typeof fn === "function") queueMicrotask(fn); return 0; },
    clearTimeout() {},
    setInterval: () => 0,
    clearInterval() {},
    console,
  });
  vm.runInContext(docsDemoSrc, ctx, { filename: "scripts/demo/inbox-docs-demo.js" });
  vm.runInContext(demoSrc, ctx, { filename: "scripts/demo/demo.js" });
  vm.runInContext(patchSrc, ctx, { filename: "scripts/demo/timers-demo.js" });

  const initial = await (await win.fetch("/api/super/timers")).json();
  const tm4 = initial.timers.find((t) => t.id === "tm4");
  assert.ok(tm4 && tm4.spec === "weekly tue,fri 10:10,16:10", "expected tm4 in demo timers");

  // Partial text-only update must preserve spec, next_run, target and thread.
  const updRes = await win.fetch("/api/super/timers/tm4", {
    method: "POST",
    body: JSON.stringify({ text: "edited demo text" }),
  });
  assert.equal(updRes.status, 200);
  const updated = await updRes.json();
  assert.equal(updated.spec, tm4.spec);
  assert.equal(updated.next_run, tm4.next_run);
  assert.equal(updated.target || "", tm4.target || "");
  assert.equal(updated.thread || "", tm4.thread || "");
  assert.equal(updated.text, "edited demo text");

  // Subsequent GET /api/super/timers must also keep the preserved spec and next_run.
  const reloaded = await (await win.fetch("/api/super/timers")).json();
  const tm4After = reloaded.timers.find((t) => t.id === "tm4");
  assert.equal(tm4After.spec, tm4.spec);
  assert.equal(tm4After.next_run, tm4.next_run);
  assert.equal(tm4After.text, "edited demo text");

  // Timer with explicit ext thread and target preserves both across text-only partial update.
  await win.fetch("/api/super/timers", {
    method: "POST",
    body: JSON.stringify({ spec: "daily 10:00", text: "ext timer", target: "worker-a", thread: "ext:larkx:oc_1" }),
  });
  const withExt = await (await win.fetch("/api/super/timers")).json();
  const extTimer = withExt.timers.find((t) => t.text === "ext timer");
  const extUpd = await (await win.fetch(`/api/super/timers/${extTimer.id}`, {
    method: "POST",
    body: JSON.stringify({ text: "ext timer edited" }),
  })).json();
  assert.equal(extUpd.spec, "daily 10:00");
  assert.equal(extUpd.target, "worker-a");
  assert.equal(extUpd.thread, "ext:larkx:oc_1");
  assert.equal(extUpd.next_run, extTimer.next_run);
  assert.equal(extUpd.text, "ext timer edited");

  // Ended timer without next_run (tm3): text-only update must keep enabled=false and no next_run.
  const tm3 = initial.timers.find((t) => t.id === "tm3");
  assert.ok(tm3 && tm3.enabled === false && !("next_run" in tm3), "expected ended tm3 without next_run");
  const tm3Upd = await (await win.fetch("/api/super/timers/tm3", {
    method: "POST",
    body: JSON.stringify({ text: "ended timer note" }),
  })).json();
  assert.equal(tm3Upd.enabled, false);
  assert.equal("next_run" in tm3Upd, false);
  assert.equal(tm3Upd.spec, tm3.spec);
  assert.equal(tm3Upd.text, "ended timer note");

  const afterTm3 = await (await win.fetch("/api/super/timers")).json();
  const tm3Reloaded = afterTm3.timers.find((t) => t.id === "tm3");
  assert.equal(tm3Reloaded.enabled, false);
  assert.equal("next_run" in tm3Reloaded, false);
  assert.equal(tm3Reloaded.text, "ended timer note");

  // Explicitly providing a new spec re-enables tm3 and computes next_run while keeping updated text.
  const tm3Reenabled = await (await win.fetch("/api/super/timers/tm3", {
    method: "POST",
    body: JSON.stringify({ spec: "in 30m" }),
  })).json();
  assert.equal(tm3Reenabled.enabled, true);
  assert.ok(tm3Reenabled.next_run);
  assert.equal(tm3Reenabled.spec, "in 30m");
  assert.equal(tm3Reenabled.text, "ended timer note");

  // Updating schedule explicitly updates spec while preserving text.
  const schedRes = await win.fetch("/api/super/timers/tm4", {
    method: "POST",
    body: JSON.stringify({ spec: "daily 09:30", timezone: "UTC", tz_offset: 0 }),
  });
  const schedUpdated = await schedRes.json();
  assert.equal(schedUpdated.spec, "daily 09:30");
  assert.equal(schedUpdated.text, "edited demo text");
});

test("a save names, for each field it changes, the value the form opened with", () => {
  const { api, form } = loadTimersModule([
    { id: "tm1", spec: "every 24h", text: "原始", thread: "chat:main", target: "worker-a", enabled: true },
  ]);
  api.editTimer("tm1");
  form.text.value = "B版";
  form.target.value = "";
  assert.deepEqual(JSON.parse(JSON.stringify(api.timerUpdatePayload(form, api.timerSpec(form)))),
    { text: "B版", target: "", if_match: { text: "原始", target: "worker-a" } });
});

test("a conflict shows what changed, and either saves over it or keeps the draft with a way to load it", async () => {
  const current = { id: "tm1", spec: "every 24h", text: "A版", thread: "chat:main", target: "", enabled: true };
  const conflict = { code: "timer_changed", fields: ["text"], timer: current };
  const body = { text: "B版", if_match: { text: "原始" } };

  const keep = loadTimersModule([{ ...current, text: "原始" }], { ask: async () => true });
  keep.api.editTimer("tm1");
  const again = await keep.api.resolveTimerConflict(keep.form, conflict, body);
  assert.deepEqual(JSON.parse(JSON.stringify(again)), { text: "B版", if_match: { text: "A版" } });
  assert.match(keep.asked[0].text, /内容：A版/, "the dialog shows the newer value");

  // Cancel or Esc: what was typed stays; loading the newer values is a choice.
  const cancel = loadTimersModule([{ ...current, text: "原始" }]);
  cancel.api.editTimer("tm1");
  cancel.form.text.value = "我写了很久的草稿";
  assert.equal(await cancel.api.resolveTimerConflict(cancel.form, conflict, body), null);
  assert.equal(cancel.form.text.value, "我写了很久的草稿", "the draft is kept");
  assert.equal(cancel.form.dataset.editText, "原始", "so the next save is checked again");
  assert.equal(cancel.toasts.length, 1);
  assert.equal(cancel.toasts[0].msg, "你的修改还在表单里，没有保存");
  assert.equal(cancel.toasts[0].opts.action.label, "载入最新");
  cancel.toasts[0].opts.action.onClick();
  assert.equal(cancel.form.text.value, "A版", "loading shows the newer text");
  assert.equal(cancel.form.dataset.editText, "A版", "and saves against it next time");
  assert.equal(cancel.toasts.at(-1), "已载入最新内容");
});

test("a schedule save also names the zone it was opened in", () => {
  const { api, form } = loadTimersModule([
    { id: "tm1", spec: "daily 09:00", timezone: "Asia/Shanghai", text: "x", thread: "chat:main", target: "", enabled: true },
  ]);
  api.editTimer("tm1");
  form.dataset.scheduleTouched = "1";
  form.clock.value = "10:00";
  const body = JSON.parse(JSON.stringify(api.timerUpdatePayload(form, api.timerSpec(form))));
  assert.equal(body.if_match.spec, "daily 09:00");
  assert.ok(body.timezone, "the browser names its zone");
  assert.equal(body.if_match.timezone, "Asia/Shanghai");
});

test("a conflict over where a timer reports names the main conversation Duomu", async () => {
  const current = { id: "tm1", spec: "every 24h", text: "x", thread: "chat:main", target: "", enabled: true };
  const m = loadTimersModule([{ ...current, thread: "ext:chat:1" }]);
  m.api.editTimer("tm1");
  await m.api.resolveTimerConflict(m.form, { code: "timer_changed", fields: ["thread"], timer: current }, { thread: "ext:chat:1", if_match: { thread: "ext:chat:1" } });
  assert.match(m.asked[0].text, /发到哪里：Duomu/);
});
