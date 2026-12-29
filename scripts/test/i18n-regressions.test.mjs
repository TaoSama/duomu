import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const I18N_FILES = [
  "i18n.js",
  "i18n-core.js",
  "i18n-chat.js",
  "i18n-sessions.js",
  "i18n-settings.js",
  "i18n-automation.js",
  "i18n-stats.js",
  "i18n-reader.js",
  "i18n-kb.js",
  "i18n-server.js",
];

function createEnv(stored = {}) {
  const map = new Map(Object.entries(stored));
  const listeners = new Map();
  const doc = {
    documentElement: { lang: "zh-CN", dataset: {} },
    body: {},
    title: "Duomu",
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener() {},
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    navigator: { language: "zh-CN", languages: ["zh-CN"], userAgent: "Chrome/" },
    localStorage: {
      getItem: (k) => (map.has(k) ? map.get(k) : null),
      setItem: (k, v) => map.set(k, String(v)),
      removeItem: (k) => map.delete(k),
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    Intl,
    console,
    Date,
    RegExp,
    Map,
    Set,
    Array,
    Object,
    String,
    Number,
    Boolean,
    JSON,
    Math,
    Promise,
    setTimeout,
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  for (const file of I18N_FILES) {
    vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  }
  return { ctx, I: ctx.DuomuI18n, map, listeners };
}

function registerFile(env, shared, file) {
  env.ctx.duomuApp = {
    register(fn) {
      const g = fn(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
      g.next();
    },
  };
  vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), env.ctx, { filename: file });
}

function makeTextField(state, name, value = "", type = "text") {
  return {
    name,
    tagName: "INPUT",
    type,
    value: type === "checkbox" ? "on" : value,
    checked: type === "checkbox" ? value : false,
    disabled: false,
    scrollTop: 0,
    selectionStart: 0,
    selectionEnd: 0,
    selectionDirection: "none",
    focus() { state.focused = this; },
    setSelectionRange(a, b, dir = "none") {
      this.selectionStart = a;
      this.selectionEnd = b;
      this.selectionDirection = dir;
      state.selection = [a, b, dir];
    },
  };
}

test("notifyListeners isolates failures while logging diagnostics (P2-2)", () => {
  const logged = [];
  const env = createEnv();
  env.ctx.console = { ...console, error: (...args) => logged.push(args) };
  let secondCalled = false;
  env.I.onChange(() => { throw new Error("boom-listener"); });
  env.I.onChange(() => { secondCalled = true; });
  env.I.setLang("en");
  assert.equal(secondCalled, true, "subsequent listeners must still run");
  assert.equal(logged.length, 1, "failed listener must be logged");
  assert.match(String(logged[0][0]), /DuomuI18n listener failed/);
  assert.match(String(logged[0][1]), /boom-listener/);
});

test("cross-tab storage language switch preserves unsaved memory draft, focus and selectionDirection (P1-2)", () => {
  const env = createEnv();
  const st = { focused: null, selection: [0, 0, "none"] };
  let redrawnCount = 0;
  const makeBox = (filePath, text) => {
    const ta = makeTextField(st, "text", text);
    const form = { hidden: true, querySelector: (s) => (s === "textarea" ? ta : null), closest: (s) => (s === "[data-path]" ? box : null) };
    const viewEl = { hidden: false };
    const toolsEl = { hidden: false };
    const box = {
      tagName: "DETAILS",
      open: true,
      dataset: { path: filePath },
      querySelector(s) {
        if (s === ".mem-edit") return form;
        if (s === "[data-view]") return viewEl;
        if (s === ".mem-tools") return toolsEl;
        if (s === "summary") return { textContent: filePath };
        return null;
      },
      _ta: ta, _form: form, _view: viewEl, _tools: toolsEl,
    };
    return box;
  };

  let curBox = makeBox("instructions.md", "unsaved cross-tab draft");
  curBox._form.hidden = false;
  curBox._view.hidden = true;
  curBox._tools.hidden = true;
  curBox._ta.scrollTop = 42;
  curBox._ta.setSelectionRange(7, 19, "backward");
  st.focused = curBox._ta;

  const body = {
    scrollTop: 88,
    _memSig: "zh|sig",
    set innerHTML(_v) {
      redrawnCount++;
      curBox = makeBox("instructions.md", "original server text");
      curBox.open = false;
    },
    querySelectorAll(sel) {
      if (sel === ".mem-edit:not([hidden])") return curBox._form.hidden ? [] : [curBox._form];
      if (sel === "details[open]") return curBox.open ? [curBox] : [];
      if (sel === "details" || sel === "[data-path]") return [curBox];
      return [];
    },
  };
  const shared = {
    $: (sel) => (sel === "#auto-body" ? body : null),
    shownAutoTab: () => "memory",
    autoData: { memory: { files: [{ name: "instructions.md", text: "original server text" }] } },
    memEditing: true,
    memParked: null,
    memSig: () => `${env.I.getLang()}|sig`,
    memHTML: () => `<div>${env.I.t("mem.editHint")}</div>`,
    markProgrammaticScroll() {},
    openAuto() { throw new Error("openAuto must not run while editing memory"); },
  };
  Object.defineProperty(env.ctx.document, "activeElement", { get: () => st.focused });
  registerFile(env, shared, "app-automation-hooks.js");

  // Wire onChange -> refreshAutoForLang (matching app-core.js) and simulate cross-tab storage event
  env.I.onChange(() => shared.refreshAutoForLang());
  env.map.set(env.I.STORAGE_KEY, JSON.stringify("en"));
  for (const fn of env.listeners.get("storage") || []) fn({ key: env.I.STORAGE_KEY });

  assert.equal(env.I.getLang(), "en");
  assert.equal(redrawnCount, 1, "memory view should re-render in new language");
  assert.equal(shared.memEditing, true, "memEditing must stay active");
  assert.equal(curBox.open, true, "details card must stay open");
  assert.equal(curBox._form.hidden, false, "edit form must stay visible");
  assert.equal(curBox._view.hidden, true, "rendered preview must stay hidden");
  assert.equal(curBox._ta.value, "unsaved cross-tab draft", "unsaved draft must be preserved");
  assert.equal(curBox._ta.scrollTop, 42, "textarea scroll must be preserved");
  assert.equal(st.focused, curBox._ta, "textarea focus must be restored");
  assert.deepEqual(st.selection, [7, 19, "backward"], "caret selection and backward direction must be restored");
  assert.equal(body.scrollTop, 88, "container scroll must be preserved");
});

test("login error re-renders when toggling language on login screen (P2-1)", async () => {
  const env = createEnv();
  const errEl = { textContent: "" };
  const tokenEl = { value: "wrong-token", focus() {} };
  let onSubmit = null;
  const formEl = { addEventListener(ev, fn) { if (ev === "submit") onSubmit = fn; } };
  const noopEl = { addEventListener() {}, hidden: false, querySelectorAll: () => [] };
  const shared = {
    $: (sel) => ({ "#login-error": errEl, "#login-token": tokenEl, "#login-form": formEl }[sel] || noopEl),
    boot() {},
    workbench: { close() {} },
    resetTaskPanel() {},
    dropSnap() {},
    sharePicker: { auth() {} },
  };
  env.ctx.duomuChatUnread = { create: () => ({}) };
  env.ctx.fetch = async () => ({ ok: false, json: async () => ({ error: "配对码无效或已过期" }) });
  registerFile(env, shared, "app-auth-state.js");

  await onSubmit({ preventDefault() {} });
  assert.equal(errEl.textContent, "令牌不对");
  env.I.setLang("en");
  assert.equal(errEl.textContent, "Invalid token");

  tokenEl.value = "ABCDEF23";
  await onSubmit({ preventDefault() {} });
  assert.equal(errEl.textContent, "Pairing code is invalid or expired");
  env.I.setLang("zh");
  assert.equal(errEl.textContent, "配对码无效或已过期");
});

test("invalid ?pair= URL error survives subsequent 401 showLogin() and re-renders on lang toggle (P1-3)", async () => {
  const env = createEnv();
  const errEl = { textContent: "" };
  const appEl = { hidden: true };
  const loginEl = { hidden: true };
  const tokenEl = { value: "", focus() {} };
  const noopEl = { addEventListener() {}, hidden: false, querySelectorAll: () => [] };
  const shared = {
    $: (sel) => ({ "#login-error": errEl, "#app": appEl, "#login": loginEl, "#login-token": tokenEl }[sel] || noopEl),
    boot() {},
    workbench: { close() {} },
    resetTaskPanel() {},
    dropSnap() {},
    sharePicker: { auth() {} },
  };
  env.ctx.duomuChatUnread = { create: () => ({}) };
  env.ctx.fetch = async () => ({ ok: false, json: async () => ({ error: "配对码无效或已过期" }) });
  registerFile(env, shared, "app-auth-state.js");

  // Simulate boot() ?pair=INVALID failure followed by /api/session 401 -> showLogin()
  try { await shared.pair("INVALID1"); }
  catch (err) { shared.setLoginError({ kind: "pair", raw: err.message }); }
  shared.showLogin();
  assert.equal(loginEl.hidden, false);
  assert.equal(errEl.textContent, "配对码无效或已过期", "showLogin() must preserve URL pairing failure reason");

  env.I.setLang("en");
  assert.equal(errEl.textContent, "Pairing code is invalid or expired");
  env.I.setLang("zh");
  assert.equal(errEl.textContent, "配对码无效或已过期");

  // Once authenticated (#app visible), a later 401 showLogin() clears stale errors
  appEl.hidden = false;
  shared.showLogin();
  assert.equal(errEl.textContent, "");
});

test("cross-tab storage language switch preserves unsaved timer draft & editing state (P1-1)", () => {
  const env = createEnv();
  const st = { focused: null, selection: [0, 0, "none"] };
  const makeSelect = (name, value = "") => ({
    name, tagName: "SELECT", value,
    options: [{ value: "", textContent: "Duomu" }],
    get selectedOptions() { return [this.options.find((o) => o.value === this.value) || { textContent: "" }]; },
    closest: () => ({ hidden: false }),
  });
  const makeForm = () => {
    const text = makeTextField(st, "text", ""), clock = makeTextField(st, "clock", "09:00");
    const every_n = makeTextField(st, "every_n", "2"), every_u = makeSelect("every_u", "h");
    const at = makeTextField(st, "at", "2026-12-08T09:00"), target = makeSelect("target", ""), channel = makeSelect("channel", "");
    const head = { innerHTML: "" }, cancel = { hidden: true }, submit = { textContent: "添加" };
    return {
      dataset: { mode: "weekdays" }, text, clock, every_n, every_u, at, target, channel,
      contains: (el) => el === text || el === clock,
      closest: () => ({ querySelector: () => head }),
      querySelector: (s) => (s === "[data-cancel-edit]" ? cancel : s === 'button[type="submit"]' ? submit : null),
      querySelectorAll: () => [],
      _head: head, _cancel: cancel, _submit: submit,
    };
  };
  let curForm = makeForm();
  curForm.dataset.mode = "weekly";
  curForm.dataset.editId = "tm-1";
  curForm.dataset.scheduleTouched = "1";
  curForm.text.value = "check weekly release status";
  curForm.text.setSelectionRange(6, 12, "backward");
  st.focused = curForm.text;
  let endedDetails = { open: true };
  let rowItem = { dataset: { timerId: "tm-1" }, editing: false, classList: { toggle(_c, v) { rowItem.editing = v; } } };
  let synced = 0;
  const body = {
    scrollTop: 55,
    set innerHTML(_v) {
      curForm = makeForm();
      endedDetails = { open: false };
      rowItem = { dataset: { timerId: "tm-1" }, editing: false, classList: { toggle(_c, v) { rowItem.editing = v; } } };
    },
    querySelector: (s) => (s === "#timer-form" ? curForm : s === "details[data-ended-timers][open]" ? (endedDetails.open ? endedDetails : null) : s === "details[data-ended-timers]" ? endedDetails : null),
    querySelectorAll: (s) => (s === "li.row[data-timer-id]" ? [rowItem] : []),
  };
  const shared = {
    $: (sel) => (sel === "#auto-body" ? body : null),
    shownAutoTab: () => "timers",
    autoData: { timers: { timers: [{ id: "tm-1", spec: "daily 09:00", text: "old", enabled: true }] } },
    timerEditing: "tm-1",
    timersHTML: () => { shared.timerEditing = ""; return "<form id=timer-form></form>"; },
    setDayButtons() {}, renderCustomClocks() {}, setTimerSelect(sel, val) { if (sel) sel.value = val; },
    syncPick() {}, syncTimerForm() { synced++; }, cardTitle: (_i, title) => title, markProgrammaticScroll() {},
    openAuto() { throw new Error("openAuto must not run for timers language refresh"); },
  };
  Object.defineProperty(env.ctx.document, "activeElement", { get: () => st.focused });
  registerFile(env, shared, "app-automation-hooks.js");

  env.I.onChange(() => shared.refreshAutoForLang());
  env.map.set(env.I.STORAGE_KEY, JSON.stringify("en"));
  for (const fn of env.listeners.get("storage") || []) fn({ key: env.I.STORAGE_KEY });

  assert.equal(env.I.getLang(), "en");
  assert.equal(curForm.text.value, "check weekly release status", "timer message draft must survive language switch");
  assert.equal(curForm.dataset.mode, "weekly");
  assert.equal(curForm.dataset.editId, "tm-1");
  assert.equal(shared.timerEditing, "tm-1");
  assert.equal(curForm._cancel.hidden, false);
  assert.equal(curForm._submit.textContent, "Save");
  assert.equal(curForm._head.innerHTML, "Edit Timer");
  assert.equal(rowItem.editing, true);
  assert.equal(endedDetails.open, true);
  assert.equal(synced, 1);
  assert.equal(st.focused, curForm.text);
  assert.deepEqual(st.selection, [6, 12, "backward"]);
  assert.equal(body.scrollTop, 55);
});

test("cross-tab storage language switch preserves the Duomu settings draft and server baseline", async () => {
  const env = createEnv();
  const st = { focused: null, selection: [0, 0, "none"] };
  const makeSettingsForm = () => {
    const worker_cwd = makeTextField(st, "worker_cwd", "~/code");
    const paused = makeTextField(st, "paused", false, "checkbox");
    const auto_archive = makeTextField(st, "auto_archive", false, "checkbox");
    const auto_archive_hours = { name: "auto_archive_hours", tagName: "SELECT", type: "select-one", value: "24", disabled: true, options: [{ value: "24" }] };
    const router_alias = { name: "router_alias", tagName: "SELECT", type: "select-one", value: "", dataset: {}, options: [{ value: "" }] };
    const adv = { open: false, hidden: false };
    let leaderChecked = "false";
    const leaderBtn = { id: "leader-mode-switch", getAttribute: () => leaderChecked, setAttribute: (_k, v) => { leaderChecked = v; } };
    const leaderRow = { hidden: true }, leaderLimit = { id: "leader-max-children", value: "6", disabled: true };
    const all = [worker_cwd, paused, auto_archive, auto_archive_hours, router_alias];
    return {
      worker_cwd, paused, auto_archive, auto_archive_hours, router_alias,
      contains: (el) => all.includes(el) || el === leaderLimit,
      querySelectorAll: (s) => (s === "[name]" ? all : []),
      querySelector: (s) => ({ ".set-adv": adv, "#leader-mode-switch": leaderBtn, "#leader-limit-row": leaderRow, "#leader-max-children": leaderLimit }[s] || null),
      _adv: adv, _leaderBtn: leaderBtn, _leaderRow: leaderRow, _leaderLimit: leaderLimit,
    };
  };

  let curForm = makeSettingsForm();
  let baselineCwdDuringBind = null, larkText = "";
  const body = {
    hidden: false,
    scrollTop: 120,
    set innerHTML(_v) { curForm = makeSettingsForm(); },
    querySelector: (sel) => sel === "#settings-form" ? curForm : {
      set textContent(value) { larkText = value; },
    },
    prepend() {}, addEventListener() {},
  };
  const settings = { settings: { worker_cwd: "~/code", paused: false, auto_archive: false } };
  const shared = {
    $: () => body,
    view: "settings",
    current: "duomu",
    fetchAuto: async () => settings,
    api: async () => ({ ready: true, who: "Alex" }),
    settingsHTML: () => "<form id=settings-form></form>",
    bindSettings(form, _saved, applyDraft) { baselineCwdDuringBind = form.worker_cwd.value; applyDraft?.(form); },
    focusLeaderSettings() {}, focusRouterFailoverSettings() {}, syncPick() {}, markProgrammaticScroll() {},
  };
  env.ctx.document.createElement = () => ({ setAttribute() {} });
  Object.defineProperty(env.ctx.document, "activeElement", { get: () => st.focused });
  registerFile(env, shared, "app-automation-hooks.js");
  registerFile(env, shared, "app-unified-settings.js");
  await shared.loadDuomuSettings();
  curForm.worker_cwd.value = "~/projects/custom-dir";
  curForm.worker_cwd.setSelectionRange(2, 10, "backward");
  curForm.paused.checked = true;
  curForm.auto_archive.checked = true;
  curForm._adv.open = true;
  curForm._leaderBtn.setAttribute("aria-checked", "true");
  curForm._leaderLimit.value = "12";
  st.focused = curForm.worker_cwd;

  env.I.onChange(() => shared.refreshSettingsForLang());
  env.map.set(env.I.STORAGE_KEY, JSON.stringify("en"));
  for (const fn of env.listeners.get("storage") || []) fn({ key: env.I.STORAGE_KEY });

  assert.equal(env.I.getLang(), "en");
  assert.equal(baselineCwdDuringBind, "~/code", "bindSettings must capture server baseline before draft restore");
  assert.equal(curForm.worker_cwd.value, "~/projects/custom-dir", "unsaved worker_cwd draft must be preserved");
  assert.equal(curForm.paused.checked, true);
  assert.equal(curForm.auto_archive.checked, true);
  assert.equal(curForm.auto_archive_hours.disabled, false);
  assert.equal(curForm._adv.open, true);
  assert.equal(curForm._leaderBtn.getAttribute("aria-checked"), "true");
  assert.equal(curForm._leaderRow.hidden, false);
  assert.equal(curForm._leaderLimit.disabled, false);
  assert.equal(curForm._leaderLimit.value, "12");
  assert.equal(larkText, "Sends to Alex (as bot)");
  assert.equal(st.focused, curForm.worker_cwd);
  assert.deepEqual(st.selection, [2, 10, "backward"]);
  assert.equal(body.scrollTop, 120);
});
