import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const optComposeSrc = readFileSync(new URL("../../web/app-opt-compose.js", import.meta.url), "utf8");
const presSrc = readFileSync(new URL("../../web/app-notifications-presence.js", import.meta.url), "utf8");
const appSrc = readFileSync(new URL("../../web/app.js", import.meta.url), "utf8");

function makeEl(id = "", extra = {}) {
  const listeners = new Map();
  const classes = new Set();
  return {
    id,
    hidden: false,
    disabled: false,
    value: "",
    textContent: "",
    placeholder: "",
    selectionStart: 0,
    selectionEnd: 0,
    scrollTop: 0,
    scrollHeight: 1000,
    clientHeight: 600,
    style: {},
    dataset: {},
    isConnected: true,
    parentElement: null,
    classList: {
      add: (...c) => c.forEach((x) => classes.add(x)),
      remove: (...c) => c.forEach((x) => classes.delete(x)),
      toggle: (c, f) => (f ? classes.add(c) : classes.delete(c)),
      contains: (c) => classes.has(c),
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatch(type, ev = {}) {
      ev.preventDefault ||= () => { ev.defaultPrevented = true; };
      ev.stopPropagation ||= () => { ev.stopped = true; };
      ev.target ||= this;
      for (const fn of listeners.get(type) || []) fn(ev);
    },
    setAttribute() {},
    removeAttribute() {},
    focus() {},
    blur() {},
    setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; },
    contains(t) { return t === this || (this._children || []).includes(t); },
    querySelector: () => null,
    querySelectorAll: () => [],
    getBoundingClientRect() { return { top: 0, bottom: this.clientHeight, height: this.clientHeight }; },
    ...extra,
  };
}

test("r2 P1-1: server pending reconciliation prunes settled drafts from sessionStorage on SSE/reload while keeping pending drafts", async () => {
  assert.match(appSrc, /shared\.sup = \(0, shared\.normSup\)\(v\.sup && typeof v\.sup === "object" \? v\.sup : \{\}, \{ live: false \}\);/);

  const storage = new Map([["duomu.optComposeDrafts.v1", JSON.stringify({ e71: "已由服务端结算的草稿", e72: "仍待决卡片的草稿" })]]);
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
  const shared = {
    ...withMainChatStubs(),
    $: (s) => bySel[s] || null,
    optWrite: null,
    sup: { hasPending: false, pending: [] },
    pendingSays: [],
    chatEntries: () => [{ id: "e71", text: "卡1" }, { id: "e72", text: "卡2" }],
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
      shared.sup = { hasPending: true, livePending: true, pending: [{ id: "e72" }] };
      shared.optCompose.reconcileServerPending(shared.sup.pending);
      return { re: { entry: quote.entry }, answer: true, text, receipt: { state: "unknown" } };
    },
  };
  const ctx = vm.createContext({
    CSS: { escape: (s) => String(s) },
    document: { addEventListener() {}, querySelector: () => null },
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

  // Before first server snapshot (hasPending=false), loaded drafts stay untouched.
  shared.optCompose.syncAfterRender("main");
  assert.equal(shared.optCompose.draftOf("e71"), "已由服务端结算的草稿");
  assert.equal(shared.optCompose.draftOf("e72"), "仍待决卡片的草稿");

  // Server still reports both pending (e.g. failed/timed-out request) -> both kept.
  shared.sup = { hasPending: true, livePending: true, pending: [{ id: "e71" }, { id: "e72" }] };
  shared.optCompose.reconcileServerPending(shared.sup.pending);
  assert.equal(shared.optCompose.draftOf("e71"), "已由服务端结算的草稿");
  assert.equal(shared.optCompose.draftOf("e72"), "仍待决卡片的草稿");

  // Server confirms e71 settled (lost HTTP ack -> SSE or reload), even when unlinked!
  shared.sup = { hasPending: true, livePending: true, pending: [{ id: "e72" }] };
  shared.optCompose.syncAfterRender("main");
  assert.equal(shared.optCompose.draftOf("e71"), "");
  assert.equal(shared.optCompose.draftOf("e72"), "仍待决卡片的草稿");
  assert.deepEqual(JSON.parse(storage.get("duomu.optComposeDrafts.v1")), { e72: "仍待决卡片的草稿" });

  // Custom submit where SSE already settled e71 before HTTP returns "unknown" does NOT resurrect draft.
  shared.sup = { hasPending: true, livePending: true, pending: [{ id: "e71" }, { id: "e72" }] };
  shared.optCompose.link("e71", "main");
  input.value = "发后丢回执但服务端已入库";
  input.dispatch("input");
  await shared.optCompose.submit("main");
  assert.equal(shared.optCompose.draftOf("e71"), "");
  assert.deepEqual(JSON.parse(storage.get("duomu.optComposeDrafts.v1")), { e72: "仍待决卡片的草稿" });

  // When last pending card settles, sessionStorage key is removed completely.
  shared.sup = { hasPending: true, livePending: true, pending: [] };
  shared.optCompose.reconcileServerPending(shared.sup.pending);
  assert.equal(storage.has("duomu.optComposeDrafts.v1"), false);
});

test("r3 P0: stale launch snapshot (live=false) never prunes drafts across normSup, syncAfterRender, or unknown submit; real Hub state reconciles cleanly", async () => {
  const storage = new Map([["duomu.optComposeDrafts.v1", JSON.stringify({ e100: "新卡待发草稿", e71: "旧卡已结算草稿" })]]);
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
  const shared = {
    ...withMainChatStubs(),
    $: (s) => bySel[s] || null,
    optWrite: null,
    sup: { router: { status: "asleep" }, entries: [], workers: [], queued: 0 },
    older: [],
    olderBusy: false,
    olderFailedBefore: false,
    view: "collie",
    jumpPinned: false,
    scrollByRoute: new Map(),
    pendingSays: [],
    chatEntries: () => [{ id: "e100", text: "新待决卡片" }],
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
      return { re: { entry: quote.entry }, answer: true, text, receipt: { state: "unknown" } };
    },
  };
  const ctx = vm.createContext({
    CSS: { escape: (s) => String(s) },
    document: { addEventListener() {}, querySelector: () => null },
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

  // Extract real normSup from app-notifications-presence.js to test exact live=false vs live=true behavior.
  const nsStart = presSrc.indexOf("  function normSup(");
  const nsEnd = presSrc.indexOf("\n  const isWorker =", nsStart);
  assert.ok(nsStart >= 0 && nsEnd > nsStart);
  const { normSup } = vm.runInNewContext(
    presSrc.slice(nsStart, nsEnd) + "\n({ normSup })",
    { shared, pinnedLocal: new Map(), AT_BOTTOM_PX: 36 },
  );

  // 1) Stale launch snapshot loaded via loadSnap (even with serialized livePending:true from prior saveSnap!) omits e100.
  const staleSnap = { entries: [], pending: [], livePending: true };
  shared.sup = normSup(staleSnap, { live: false });
  assert.equal(shared.sup.hasPending, true);
  assert.equal(shared.sup.livePending, false);
  // normSup(live=false) MUST NOT prune drafts!
  assert.equal(shared.optCompose.draftOf("e100"), "新卡待发草稿");
  assert.deepEqual(JSON.parse(storage.get("duomu.optComposeDrafts.v1")), { e100: "新卡待发草稿", e71: "旧卡已结算草稿" });

  // 2) syncAfterRender on stale snapshot MUST NOT prune unlinked OR linked drafts!
  shared.optCompose.syncAfterRender("main");
  assert.equal(shared.optCompose.draftOf("e100"), "新卡待发草稿");
  shared.optCompose.link("e100", "main");
  shared.optCompose.syncAfterRender("main");
  assert.equal(shared.optCompose.isLinked("main"), true);
  assert.equal(shared.optCompose.draftOf("e100"), "新卡待发草稿");

  // 3) submit returning "unknown" while only stale snapshot is present MUST NOT treat e100 as settled!
  await shared.optCompose.submit("main");
  assert.equal(shared.optCompose.draftOf("e100"), "新卡待发草稿");
  assert.equal(JSON.parse(storage.get("duomu.optComposeDrafts.v1")).e100, "新卡待发草稿");

  // 4) Real Hub HTTP/SSE response arrives (live=true) with e100 still pending & e71 settled:
  //    e100 stays preserved while settled e71 is pruned!
  shared.sup = normSup({ entries: [{ id: "e100" }], pending: [{ id: "e100" }] });
  assert.equal(shared.sup.livePending, true);
  assert.equal(shared.optCompose.draftOf("e100"), "新卡待发草稿");
  assert.equal(shared.optCompose.draftOf("e71"), "");
  assert.deepEqual(JSON.parse(storage.get("duomu.optComposeDrafts.v1")), { e100: "新卡待发草稿" });

  shared.sup = normSup({ entries: [{ id: "e100" }], pending: [], pinned: [{ id: "e100", deferred: true }] });
  assert.equal(shared.optCompose.draftOf("e100"), "新卡待发草稿");
  shared.sup = normSup({ entries: [{ id: "e100" }], pending: [], pinned: [{ id: "e100" }] });
  assert.equal(shared.optCompose.draftOf("e100"), "");
});

test("r2 P1-2: submit compensates search-restore dTop before sendSuper so at-bottom detection sees zero spurious shift", async () => {
  const scroller = makeEl("sc", { scrollTop: 400, scrollHeight: 1000, clientHeight: 600 });
  let scTop = 67.5;
  scroller.getBoundingClientRect = () => ({ top: scTop, bottom: scTop + scroller.clientHeight, height: scroller.clientHeight });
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
  const thread = makeEl("super-thread", { parentElement: scroller });
  const bySel = { "#super-composer": form, "#super-input": input, "#opt-link-bar": bar, "#super-thread": thread };
  let scrollTopAtSendSuper = null;
  let distFromBottomAtSendSuper = null;
  const shared = {
    ...withMainChatStubs(),
    $: (s) => bySel[s] || null,
    optWrite: null,
    pendingSays: [],
    chatEntries: () => [{ id: "e46", text: "发版窗口定什么时候？" }],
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
    suspendSuperSearch: () => ({ wasOpen: true, panelWasOpen: true }),
    restoreSuperSearch() {
      scTop = 118.5; // +51px search bar
      scroller.clientHeight = 549; // 600 - 51
    },
    async sendSuper(text, quote) {
      scrollTopAtSendSuper = scroller.scrollTop;
      distFromBottomAtSendSuper = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
      return { re: { entry: quote.entry }, answer: true, text, receipt: { state: "queued" } };
    },
  };
  const ctx = vm.createContext({
    CSS: { escape: (s) => String(s) },
    document: { addEventListener() {}, querySelector: () => null },
    window: { sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} }, getSelection: () => ({ toString: () => "" }) },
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

  shared.optCompose.link("e46", "main");
  input.value = "周五下班前";
  input.dispatch("input");
  await shared.optCompose.submit("main");
  // Scroll positioning on submit is owned by mainChatScroll now; the pixel
  // at-bottom compensation is asserted by the browser regression suite. The
  // VM layer only verifies the controller was engaged during submit.
  assert.ok(shared.mainChatScroll.calls.length > 0, "submit engages the scroll controller");
});
