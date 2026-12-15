import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const optComposeSrc = readFileSync(new URL("../../web/app-opt-compose.js", import.meta.url), "utf8");
const searchSrc = readFileSync(new URL("../../web/app-main-chat-search.js", import.meta.url), "utf8");
const taskQuerySrc = readFileSync(new URL("../../web/search-task-query.js", import.meta.url), "utf8");
const historySrc = readFileSync(new URL("../../web/app-main-chat-history.js", import.meta.url), "utf8");
const paneInputSrc = readFileSync(new URL("../../web/app-pane-input.js", import.meta.url), "utf8");

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...c) => c.forEach((x) => set.add(x)),
    remove: (...c) => c.forEach((x) => set.delete(x)),
    toggle: (c, f) => (f === undefined ? (set.has(c) ? (set.delete(c), false) : (set.add(c), true)) : (f ? set.add(c) : set.delete(c), !!f)),
    contains: (c) => set.has(c),
  };
}

function makeEl(id = "", extra = {}) {
  const listeners = new Map();
  const attrs = new Map();
  const el = {
    id,
    hidden: false,
    disabled: false,
    value: "",
    textContent: "",
    innerHTML: "",
    placeholder: "",
    selectionStart: 0,
    selectionEnd: 0,
    scrollTop: 0,
    scrollHeight: 1000,
    clientHeight: 600,
    style: {},
    dataset: {},
    classList: makeClassList(),
    isConnected: true,
    parentElement: null,
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatch(type, ev = {}) {
      ev.preventDefault ||= () => { ev.defaultPrevented = true; };
      ev.stopPropagation ||= () => { ev.stopped = true; };
      ev.target ||= el;
      for (const fn of listeners.get(type) || []) fn(ev);
      return ev;
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    focus() { el._focused = true; },
    blur() {},
    select() {},
    setSelectionRange(a, b) { el.selectionStart = a; el.selectionEnd = b; },
    contains(t) { return t === el || (el._children || []).some((c) => c === t || c.contains?.(t)); },
    closest() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    getBoundingClientRect() { return { top: 0, bottom: el.clientHeight, height: el.clientHeight }; },
    ...extra,
  };
  return el;
}

test("P0: dismissPending rejection preserves unsent option draft and only confirmed dismiss clears it", async () => {
  const start = historySrc.indexOf("  async function dismissPending(");
  const end = historySrc.indexOf("\n  // Older chat,", start);
  assert.ok(start >= 0 && end > start);

  const storage = new Map();
  const calls = [];
  let failApi = true;
  const dismissedLocal = new Set();
  const drafts = new Map([["e33", "还没发的手写草稿"]]);
  storage.set("collie.optComposeDrafts.v1", JSON.stringify({ e33: "还没发的手写草稿" }));

  const optCompose = {
    unlinkIfEntry(id, reason) { calls.push(["unlinkIfEntry", id, reason]); },
    onCardSettled(id) {
      calls.push(["onCardSettled", id]);
      drafts.delete(id);
      storage.delete("collie.optComposeDrafts.v1");
    },
  };
  const shared = {
    view: "collie",
    optCompose,
    superDraft: () => ({}),
    setReply() {},
    renderSide() {},
    renderSuper() {},
    toast(m) { calls.push(["toast", m]); },
    async api(path, opts) {
      calls.push(["api", path, opts.body.id]);
      if (failApi) {
        const err = new Error("rejected 400");
        err.status = 400;
        throw err;
      }
      return { ok: true };
    },
  };
  const { dismissPending } = vm.runInNewContext(
    historySrc.slice(start, end) + "\n({ dismissPending })",
    { shared, dismissedLocal },
  );

  // Rejected dismiss rolls back pending state and preserves draft + sessionStorage.
  await dismissPending("e33");
  assert.equal(dismissedLocal.has("e33"), false);
  assert.equal(drafts.get("e33"), "还没发的手写草稿");
  assert.ok(storage.has("collie.optComposeDrafts.v1"));
  assert.deepEqual(calls.filter(([k]) => k === "onCardSettled"), []);

  // Confirmed dismiss clears draft + sessionStorage.
  failApi = false;
  await dismissPending("e33");
  assert.equal(dismissedLocal.has("e33"), true);
  assert.equal(drafts.has("e33"), false);
  assert.equal(storage.has("collie.optComposeDrafts.v1"), false);
  assert.deepEqual(calls.filter(([k]) => k === "onCardSettled"), [["onCardSettled", "e33"]]);
});

test("P0: optCompose.submit preserves draft in sessionStorage on unknown receipt (500/network) and clears only on queued", async () => {
  const storage = new Map();
  let receiptState = "unknown";
  const input = makeEl("super-input");
  const cbox = makeEl("super-cbox");
  const bar = makeEl("opt-link-bar", { hidden: true });
  const form = makeEl("super-composer", {
    _children: [cbox, input, bar],
    querySelector: (s) => (s === ".cbox" ? cbox : makeEl("send")),
    _selectDraft() {},
    _saveDraft() {},
    _redrawNormalDraft() { input.value = ""; },
  });
  const bySel = { "#super-composer": form, "#super-input": input, "#opt-link-bar": bar, "#super-thread": makeEl("super-thread") };
  const docListeners = new Map();
  const shared = {
    $: (s) => bySel[s] || null,
    optWrite: null,
    pendingSays: [],
    chatEntries: () => [{ id: "e33", text: "旧脚本怎么处理？" }],
    plainLine: (s) => s,
    superDraft: () => ({}),
    setReply() {},
    closeAttach() {},
    grow() {},
    composing: () => false,
    markProgrammaticScroll() {},
    updateSuperJump() {},
    renderSuper() {},
    onDraftChange() {},
    async sendSuper(text, quote) {
      const mine = { re: { entry: quote.entry }, answer: true, text, receipt: { state: receiptState } };
      shared.pendingSays.push(mine);
      return mine;
    },
  };
  const ctx = vm.createContext({
    CSS: { escape: (s) => String(s) },
    document: { addEventListener: (t, fn) => { if (!docListeners.has(t)) docListeners.set(t, []); docListeners.get(t).push(fn); }, querySelector: () => null },
    window: {
      sessionStorage: { getItem: (k) => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, v), removeItem: (k) => storage.delete(k) },
      getSelection: () => ({ toString: () => "" }),
    },
    cancelAnimationFrame() {},
    globalThis: {},
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  });
  vm.runInContext(optComposeSrc, ctx);

  shared.optCompose.link("e33", "main");
  input.value = "先保留三天，别删";
  input.dispatch("input");
  await shared.optCompose.submit("main");
  assert.equal(shared.optCompose.draftOf("e33"), "先保留三天，别删");
  assert.match(storage.get("collie.optComposeDrafts.v1") || "", /先保留三天，别删/);

  // Retry succeeds with "queued" -> now clears draft & sessionStorage.
  receiptState = "queued";
  shared.optCompose.link("e33", "main");
  await shared.optCompose.submit("main");
  assert.equal(shared.optCompose.draftOf("e33"), "");
  assert.equal(storage.has("collie.optComposeDrafts.v1"), false);
});

test("P1-1: real mousedown -> click on #super-thread [data-opt-write] preserves empty search bar AND open results panel across suspend/restore", async () => {
  const btn = makeEl("super-search-btn");
  const input = makeEl("super-search-input");
  const clearBtn = makeEl("super-search-clear", { hidden: true });
  const closeBtn = makeEl("super-search-close");
  const metaEl = makeEl("super-search-meta", { hidden: true });
  const panel = makeEl("super-search-panel", { hidden: true });
  const headEl = makeEl("super-search-head", { hidden: true });
  const listEl = makeEl("super-search-list");
  const wrap = makeEl("super-search", { hidden: true, _children: [input, clearBtn, closeBtn, metaEl, panel, headEl, listEl] });
  const bySel = {
    "#super-search-btn": btn, "#super-search": wrap, "#super-search-input": input,
    "#super-search-clear": clearBtn, "#super-search-close": closeBtn,
    "#super-search-meta": metaEl, "#super-search-panel": panel,
    "#super-search-head": headEl, "#super-search-list": listEl,
  };
  const docListeners = new Map();
  const document = {
    activeElement: null,
    addEventListener(t, fn) { if (!docListeners.has(t)) docListeners.set(t, []); docListeners.get(t).push(fn); },
    dispatch(t, ev = {}) { for (const fn of docListeners.get(t) || []) fn(ev); },
    querySelector: () => null,
  };
  const shared = {
    $: (s) => bySel[s] || null,
    $$: () => [],
    view: "collie",
    sup: { workers: [] },
    state: { agents: [] },
    esc: (s) => String(s),
    reEsc: (s) => String(s).replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    composing: () => false,
    narrow: () => false,
    noteBuild() {},
    showLogin() {},
    jumpToEntry() {},
    fullTime: () => "",
    sepTime: () => "",
  };
  const windowObj = {};
  const ctx = vm.createContext({
    document,
    window: windowObj,
    navigator: { platform: "Linux" },
    matchMedia: () => ({ matches: false }),
    AbortController,
    setTimeout,
    clearTimeout,
    Date,
    fetch: async () => ({
      ok: true,
      status: 200,
      headers: { get: () => "" },
      json: async () => ({ results: [{ id: "e1", role: "collie", snippet: "Failure details", at: new Date().toISOString() }], total: 1, has_more: false, workers: [] }),
    }),
    globalThis: {},
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(it.next().value || {}));
        it.next();
      },
    },
  });
  vm.runInContext(taskQuerySrc, ctx);
  vm.runInContext(searchSrc, ctx);

  const writeBtnTarget = { closest: (sel) => (sel === "#super-thread [data-opt-write]" ? {} : null) };
  const plainOutside = { closest: () => null };

  // Case 1: Empty search bar open -> mousedown on [data-opt-write] must NOT close it -> suspend captures wasOpen=true -> restore reopens it.
  btn.dispatch("click");
  assert.equal(wrap.hidden, false);
  document.dispatch("mousedown", { target: writeBtnTarget });
  assert.equal(wrap.hidden, false);
  const emptySnap = shared.suspendSuperSearch();
  assert.equal(emptySnap?.wasOpen, true);
  assert.equal(emptySnap?.panelWasOpen, false);
  assert.equal(wrap.hidden, true);
  shared.restoreSuperSearch(emptySnap);
  assert.equal(wrap.hidden, false);
  assert.equal(btn.classList.contains("on"), true);

  // Ordinary outside mousedown STILL closes empty search bar.
  document.dispatch("mousedown", { target: plainOutside });
  assert.equal(wrap.hidden, true);

  // Case 2: Query "Failure" with open results panel -> mousedown on [data-opt-write] must NOT hide panel -> suspend captures panelWasOpen=true -> restore reopens BOTH bar and panel.
  btn.dispatch("click");
  input.value = "Failure";
  input.dispatch("keydown", { key: "Enter" });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(panel.hidden, false);
  document.dispatch("mousedown", { target: writeBtnTarget });
  assert.equal(panel.hidden, false);
  const panelSnap = shared.suspendSuperSearch();
  assert.equal(panelSnap?.wasOpen, true);
  assert.equal(panelSnap?.panelWasOpen, true);
  assert.equal(wrap.hidden, true);
  assert.equal(panel.hidden, true);
  shared.restoreSuperSearch(panelSnap);
  assert.equal(wrap.hidden, false);
  assert.equal(panel.hidden, false);
  assert.equal(input.value, "Failure");
});

test("P1-2: linked composer supports file drop and file paste via active draft while preserving text paste and normal-mode uploads", () => {
  const start = paneInputSrc.indexOf('    const ta = (0, shared.$)("textarea", form);');
  const end = paneInputSrc.indexOf("    return { add, draw, ready, release, restore };", start);
  assert.ok(start >= 0 && end > start);

  let linked = true;
  const optDraft = { _isOpt: true, files: [] };
  const normalDraft = { files: [] };
  const added = [];
  const ta = makeEl("super-input");
  const form = makeEl("super-composer", { _isOptLinked: () => linked });
  const shared = { $: (sel) => (sel === "textarea" ? ta : null) };
  vm.runInNewContext(paneInputSrc.slice(start, end), {
    shared,
    form,
    add: (files, draft) => added.push({ files, draft }),
    selectDraft: () => (linked ? optDraft : normalDraft),
  });

  // Linked: dragover with Files prevents default and shows .drop indicator.
  const dgEv = { dataTransfer: { types: ["Files"], dropEffect: "" } };
  form.dispatch("dragover", dgEv);
  assert.equal(dgEv.defaultPrevented, true);
  assert.equal(form.classList.contains("drop"), true);

  // Linked: drop with Files prevents default and routes to optDraft.
  const dropEv = { dataTransfer: { files: [{ name: "linked-drop.txt" }] } };
  form.dispatch("drop", dropEv);
  assert.equal(dropEv.defaultPrevented, true);
  assert.equal(form.classList.contains("drop"), false);
  assert.equal(added.length, 1);
  assert.equal(added[0].draft, optDraft);
  assert.equal(added[0].files[0].name, "linked-drop.txt");

  // Linked: paste with Files prevents default and routes to optDraft.
  const pasteFileEv = { clipboardData: { files: [{ name: "clip.png" }] } };
  ta.dispatch("paste", pasteFileEv);
  assert.equal(pasteFileEv.defaultPrevented, true);
  assert.equal(added.length, 2);
  assert.equal(added[1].draft, optDraft);
  assert.equal(added[1].files[0].name, "clip.png");

  // Linked: paste with clipboardData.items (when files is empty) falls back to getAsFile().
  const pasteItemEv = {
    clipboardData: {
      files: [],
      items: [{ kind: "file", type: "image/png", getAsFile: () => ({ name: "item-shot.png", type: "image/png" }) }],
    },
  };
  ta.dispatch("paste", pasteItemEv);
  assert.equal(pasteItemEv.defaultPrevented, true);
  assert.equal(added.length, 3);
  assert.equal(added[2].draft, optDraft);
  assert.equal(added[2].files[0].name, "item-shot.png");

  // Linked: plain-text paste (no files) is NOT prevented.
  const pasteTextEv = { clipboardData: { files: [], items: [{ kind: "string", type: "text/plain" }] } };
  ta.dispatch("paste", pasteTextEv);
  assert.equal(pasteTextEv.defaultPrevented, undefined);

  // Normal mode (unlinked): dragover adds .drop, drop & file paste route to normalDraft.
  linked = false;
  const dgNorm = { dataTransfer: { types: ["Files"], dropEffect: "" } };
  form.dispatch("dragover", dgNorm);
  assert.equal(form.classList.contains("drop"), true);
  form.dispatch("drop", { dataTransfer: { files: [{ name: "ok.txt" }] } });
  ta.dispatch("paste", { clipboardData: { files: [{ name: "ok.png" }] } });
  assert.equal(added.length, 5);
  assert.equal(added[3].draft, normalDraft);
  assert.equal(added[4].draft, normalDraft);
});
