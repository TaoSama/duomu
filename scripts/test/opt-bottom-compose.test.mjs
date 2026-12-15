import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const optComposeSrc = readFileSync(new URL("../../web/app-opt-compose.js", import.meta.url), "utf8");
const searchSrc = readFileSync(new URL("../../web/app-main-chat-search.js", import.meta.url), "utf8");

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
    placeholder: "",
    selectionStart: 0,
    selectionEnd: 0,
    scrollTop: 0,
    scrollHeight: 1200,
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
    blur() { el._blurred = true; },
    setSelectionRange(a, b) { el.selectionStart = a; el.selectionEnd = b; },
    contains(t) { return t === el || (el._children || []).some((c) => c === t || c.contains?.(t)); },
    closest() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    getBoundingClientRect() { return { top: el._rectTop ?? 0, bottom: (el._rectTop ?? 0) + el.clientHeight, height: el.clientHeight }; },
    ...extra,
  };
  return el;
}

function createHarness(opts = {}) {
  const storageMap = new Map(Object.entries(opts.initialStorage || {}));
  const sessionStorage = opts.brokenStorage ? {
    getItem() { throw new Error("blocked"); },
    setItem() { throw new Error("quota"); },
    removeItem() { throw new Error("quota"); },
  } : {
    getItem: (k) => (storageMap.has(k) ? storageMap.get(k) : null),
    setItem: (k, v) => storageMap.set(k, String(v)),
    removeItem: (k) => storageMap.delete(k),
  };

  const docListeners = new Map();
  const document = {
    activeElement: null,
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    dispatch(type, ev = {}) {
      ev.preventDefault ||= () => { ev.defaultPrevented = true; };
      ev.stopPropagation ||= () => { ev.stopped = true; };
      for (const fn of docListeners.get(type) || []) fn(ev);
      return ev;
    },
    querySelector: () => null,
  };

  const normalDraft = { text: "主框正常草稿", reply: { entry: "m0", text: "引用" }, files: [{ name: "a.png" }] };
  const padEl = makeEl("thread-collapse-pad", { style: { height: "0px" } });
  const scroller = makeEl("main-scroller", { scrollTop: 500, scrollHeight: 1100, clientHeight: 600, _rectTop: 44 });
  const writeBtns = new Map([
    ["e1", makeEl("btn-e1")],
    ["e2", makeEl("btn-e2")],
  ]);
  const msgRects = new Map([
    ["e1", { top: 20, bottom: 180, height: 160 }],
    ["e2", { top: 480, bottom: 680, height: 200 }],
  ]);
  const thread = makeEl("super-thread", {
    parentElement: scroller,
    querySelector(sel) {
      const mBtn = sel.match(/data-opt-write="([^"]+)"/);
      if (mBtn) return writeBtns.get(mBtn[1]) || null;
      const mMsg = sel.match(/data-id="([^"]+)"/);
      if (mMsg && msgRects.has(mMsg[1])) {
        const r = msgRects.get(mMsg[1]);
        return {
          querySelector: () => ({ getBoundingClientRect: () => ({ top: r.top, bottom: r.top + 40, height: 40 }) }),
          getBoundingClientRect: () => r,
        };
      }
      const mGrp = sel.match(/reply-opts\[data-entry="([^"]+)"\]/);
      if (mGrp) return makeEl("grp-" + mGrp[1]);
      return null;
    },
  });
  const sendBtn = makeEl("super-send");
  const cbox = makeEl("super-cbox");
  const input = makeEl("super-input", { value: normalDraft.text });
  input.focus = () => { input._focused = true; document.activeElement = input; };
  input.blur = () => { input._blurred = true; if (document.activeElement === input) document.activeElement = null; };
  const bar = makeEl("opt-link-bar", { hidden: true });
  const target = makeEl("opt-link-target");
  const textEl = makeEl("opt-link-text");
  const closeBtn = makeEl("opt-link-close");
  const form = makeEl("super-composer", {
    _children: [cbox, input, bar, target, textEl, closeBtn, sendBtn],
    querySelector(sel) { return sel === ".cbox" ? cbox : sel === ".send" ? sendBtn : null; },
    _selectDraft() {},
    _saveDraft() { normalDraft.text = input.value; },
    _redrawNormalDraft() { input.value = normalDraft.text; },
  });

  const runSend = makeEl("run-send");
  const runCbox = makeEl("run-cbox");
  const runInput = makeEl("run-input", { value: "回复抽屉正常草稿" });
  const runBar = makeEl("run-opt-link-bar", { hidden: true });
  const runTarget = makeEl("run-opt-link-target");
  const runText = makeEl("run-opt-link-text");
  const runClose = makeEl("run-opt-link-close");
  const runScroller = makeEl("run-body", { scrollTop: 0, scrollHeight: 500, clientHeight: 500 });
  const runThread = makeEl("run-thread", {
    parentElement: runScroller,
    querySelector(sel) {
      const mBtn = sel.match(/data-opt-write="([^"]+)"/);
      if (mBtn) return writeBtns.get(mBtn[1]) || null;
      return null;
    },
  });
  const runForm = makeEl("run-composer", {
    _children: [runCbox, runInput, runBar, runTarget, runText, runClose, runSend],
    querySelector(sel) { return sel === ".cbox" ? runCbox : sel === ".send" ? runSend : null; },
    _selectDraft() {},
    _saveDraft() {},
    _redrawNormalDraft() { runInput.value = "回复抽屉正常草稿"; },
  });

  const bySel = {
    "#super-composer": form, "#super-input": input, "#opt-link-bar": bar,
    "#opt-link-target": target, "#opt-link-text": textEl, "#opt-link-close": closeBtn,
    "#super-thread": thread, "#thread-collapse-pad": padEl,
    "#run-composer": runForm, "#run-input": runInput, "#run-opt-link-bar": runBar,
    "#run-opt-link-target": runTarget, "#run-opt-link-text": runText, "#run-opt-link-close": runClose,
    "#run-thread": runThread, "#run-body": runScroller,
  };

  let searchOpen = !!opts.searchOpen;
  let searchQuery = opts.searchQuery || "";
  const searchEvents = [];
  const sends = [];
  const renders = [];
  const draftChangeCbs = [];
  const activeIds = new Set(["e1", "e2"]);

  const shared = {

    ...withMainChatStubs(),
    $: (sel) => bySel[sel] || null,
    optWrite: null,
    pendingOpen: false,
    pendingSays: [],
    superScrollRAF: 0,
    collieRestoreRAF: 0,
    activeCollieRestore: null,
    chatEntries: () => [
      { id: "e1", text: "旧的回滚脚本怎么处理？\n还有两个分支" },
      { id: "e2", text: "发版窗口定什么时候？" },
    ],
    plainLine: (s) => String(s).split("\n")[0],
    activePending: () => [...activeIds].map((id) => ({ id })),
    superDraft: () => normalDraft,
    setReply(v) { normalDraft.reply = v; },
    closeAttach() {},
    grow() {},
    composing: () => false,
    markProgrammaticScroll() {},
    updateSuperJump() {},
    replayClass() {},
    jumpToEntry() {},
    toast(m) { shared._lastToast = m; },
    onDraftChange(cb) { draftChangeCbs.push(cb); },
    renderSuper(o) { renders.push(o); },
    suspendSuperSearch() {
      if (!searchOpen) return null;
      searchOpen = false;
      scroller._rectTop = 44;
      searchEvents.push(["suspend", searchQuery]);
      return { query: searchQuery, panelOpen: true };
    },
    restoreSuperSearch(snap) {
      if (!snap) return;
      searchOpen = true;
      searchQuery = snap.query;
      scroller._rectTop = 88;
      searchEvents.push(["restore", snap.query]);
    },
    async sendSuper(text, quote, ready, restore, flags) {
      sends.push({ text, quote, flags });
      if (opts.failSend === "throw") throw new Error("network down");
      if (opts.failSend === "receipt") {
        shared.pendingSays.push({ re: { entry: quote.entry }, answer: true, text, receipt: { state: "failed" } });
      }
    },
  };

  let selectionText = "";
  const ctx = vm.createContext({
    CSS: { escape: (s) => String(s) },
    document,
    window: { sessionStorage, getSelection: () => ({ toString: () => selectionText }) },
    cancelAnimationFrame() {},
    globalThis: {},
    collieApp: {
      register(gen) {
        const it = gen(shared);
        const exports = it.next().value || {};
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exports));
        it.next();
      },
    },
  });
  vm.runInContext(optComposeSrc, ctx);

  return {
    shared, optCompose: shared.optCompose, form, cbox, input, bar, textEl, closeBtn, sendBtn,
    runForm, runCbox, runInput, runBar, scroller, padEl, writeBtns, document, normalDraft,
    storageMap, searchEvents, sends, renders, draftChangeCbs, activeIds,
    setSelection: (s) => { selectionText = s; },
    isSearchOpen: () => searchOpen,
    getSearchQuery: () => searchQuery,
  };
}

test("link isolates normal draft, preserves per-card drafts & cursors across switch and sessionStorage reload", () => {
  const h = createHarness();
  h.optCompose.link("e1", "main");
  assert.equal(h.cbox.classList.contains("linked"), true);
  assert.equal(h.bar.hidden, false);
  assert.equal(h.textEl.textContent, "旧的回滚脚本怎么处理？");
  assert.equal(h.sendBtn.disabled, true);
  assert.equal(h.normalDraft.text, "主框正常草稿");

  // Type into Card 1 and place cursor at index 3.
  h.input.value = "先留档三天";
  h.input.selectionStart = 3;
  h.input.selectionEnd = 3;
  h.input.dispatch("input");
  assert.equal(h.sendBtn.disabled, false);
  assert.equal(h.optCompose.draftOf("e1"), "先留档三天");
  assert.equal(h.normalDraft.text, "主框正常草稿");

  // Switch to Card 2 -> Card 1 draft preserved, Card 2 starts empty.
  h.optCompose.link("e2", "main");
  assert.equal(h.shared.optWrite.entry, "e2");
  assert.equal(h.input.value, "");
  assert.equal(h.optCompose.draftOf("e1"), "先留档三天");
  h.input.value = "周五下班前";
  h.input.dispatch("input");

  // Switch back to Card 1 -> restores text & exact cursor range.
  h.optCompose.link("e1", "main");
  assert.equal(h.input.value, "先留档三天");
  assert.equal(h.input.selectionStart, 3);
  assert.equal(h.input.selectionEnd, 3);

  // Simulate full page reload reading sessionStorage -> both drafts survive, caret at end.
  const persisted = Object.fromEntries(h.storageMap);
  const h2 = createHarness({ initialStorage: persisted });
  assert.equal(h2.optCompose.draftOf("e1"), "先留档三天");
  assert.equal(h2.optCompose.draftOf("e2"), "周五下班前");
  h2.optCompose.link("e1", "main");
  assert.equal(h2.input.value, "先留档三天");
  assert.equal(h2.input.selectionStart, 5);
  assert.equal(h2.input.selectionEnd, 5);
});

test("sessionStorage errors fall back gracefully to in-memory drafts", () => {
  const h = createHarness({ brokenStorage: true });
  h.optCompose.link("e1", "main");
  h.input.value = "内存兜底";
  h.input.dispatch("input");
  h.optCompose.unlink("close");
  assert.equal(h.optCompose.draftOf("e1"), "内存兜底");
  assert.equal(h.input.value, "主框正常草稿");
});

test("blank-area click, Esc, close, and toggle unlink with 0px scroll jump, collapse pad, and anti-race guards", () => {
  const h = createHarness();
  h.optCompose.link("e2", "main");
  h.input.value = "草稿内容";
  h.input.dispatch("input");

  // Drag (>10px) must NOT collapse.
  const blank = makeEl("blank");
  h.document.dispatch("pointerdown", { target: blank, clientX: 100, clientY: 100 });
  h.document.dispatch("click", { target: blank, clientX: 120, clientY: 100 });
  assert.equal(h.optCompose.isLinked("main"), true);

  // Active text selection must NOT collapse.
  h.setSelection("选中的正文");
  h.document.dispatch("pointerdown", { target: blank, clientX: 100, clientY: 100 });
  h.document.dispatch("click", { target: blank, clientX: 100, clientY: 100 });
  assert.equal(h.optCompose.isLinked("main"), true);
  h.setSelection("");

  // Short click on blank area collapses and preserves scrollTop via collapse pad when composer shrinks.
  h.scroller.scrollTop = 540;
  h.scroller.scrollHeight = 1100;
  h.scroller.clientHeight = 620; // natural max scroll is 480 < 540 -> needs 60px pad
  h.document.dispatch("pointerdown", { target: blank, clientX: 100, clientY: 100 });
  h.document.dispatch("click", { target: blank, clientX: 102, clientY: 101 });
  assert.equal(h.optCompose.isLinked("main"), false);
  assert.equal(h.optCompose.collapsePad(), 60);
  assert.equal(h.padEl.style.height, "60px");
  assert.equal(h.scroller.scrollTop, 540);
  assert.equal(h.input.value, "主框正常草稿");
  assert.equal(h.optCompose.draftOf("e2"), "草稿内容");

  // Re-link and press Esc -> unlinks and returns focus to card's [data-opt-write].
  h.optCompose.link("e2", "main");
  h.form.dispatch("keydown", { key: "Escape" });
  assert.equal(h.optCompose.isLinked("main"), false);
  assert.equal(h.writeBtns.get("e2")._focused, true);

  // Toggle same card -> links then unlinks.
  h.optCompose.link("e2", "main");
  assert.equal(h.optCompose.isLinked("main"), true);
  h.optCompose.link("e2", "main");
  assert.equal(h.optCompose.isLinked("main"), false);
});

test("r3 P1-3: unlink with restored search shifts the anchor offset by the container dTop", () => {
  const h = createHarness({ searchOpen: true, searchQuery: "rollback-v1" });
  h.optCompose.link("e2", "main"); // suspends search, scroller top moves 88 -> 44
  h.input.value = "草稿内容";
  h.input.dispatch("input");
  h.scroller.scrollTop = 300;
  h.scroller.scrollHeight = 900;
  h.scroller.clientHeight = 620;
  assert.equal(h.scroller._rectTop, 44);
  const snap = { atBottom: false, anchorId: "e2", anchorOffset: 120 };
  h.shared.mainChatScroll.captureSnapshot = () => snap;

  h.optCompose.unlink("close"); // restores search: top 44 -> 88, dTop = 44

  const restore = h.shared.mainChatScroll.calls.filter((c) => c[0] === "restoreSnapshot").at(-1);
  assert.ok(restore, "the anchored snapshot is restored");
  assert.equal(restore[1].anchorId, "e2");
  assert.equal(restore[1].anchorOffset, 76, "120 - dTop(44) keeps the card at the same viewport Y");
  // targetTop = prevTop 300 + dTop 44 = 344; naturalMax = 900 - 620 = 280.
  assert.equal(h.optCompose.collapsePad(), 64, "pad is computed from the dTop-adjusted target");
});

test("r3 P1-3: without a snapshot unlink adjusts by targetTop minus current scrollTop", () => {
  const h = createHarness({ searchOpen: true, searchQuery: "rollback-v1" });
  h.optCompose.link("e2", "main");
  h.scroller.scrollTop = 300;
  h.scroller.scrollHeight = 900;
  h.scroller.clientHeight = 620;
  h.shared.mainChatScroll.captureSnapshot = () => null;

  h.optCompose.unlink("close");

  assert.deepEqual(h.shared.mainChatScroll.calls.find((c) => c[0] === "adjustBy"),
    ["adjustBy", 44], "scrollTop advances by the +44px container edge shift");
  assert.equal(h.optCompose.collapsePad(), 64);
});

test("r3 P1-3: preserveScroll:false still compensates the search-restore dTop", () => {
  const h = createHarness({ searchOpen: true, searchQuery: "rollback-v1" });
  h.optCompose.link("e2", "main");
  h.scroller.scrollTop = 200;
  h.optCompose.unlink("close", { preserveScroll: false });

  assert.equal(h.isSearchOpen(), true);
  assert.deepEqual(h.shared.mainChatScroll.calls.find((c) => c[0] === "adjustBy"),
    ["adjustBy", 44], "the edge shift is compensated even without a scroll lock");
  assert.ok(h.shared.mainChatScroll.calls.some((c) => c[0] === "settle"));
});

test("r3 P1 search mutual exclusion: linking suspends and restores search, and opening search unlinks cleanly", () => {
  // Direction 1: Search open -> link card -> search suspended -> unlink -> search & query restored with dTop scroll lock.
  const h = createHarness({ searchOpen: true, searchQuery: "rollback-v1" });
  h.scroller.scrollTop = 400;
  h.scroller._rectTop = 88;
  h.optCompose.link("e2", "main");
  assert.equal(h.isSearchOpen(), false);
  assert.deepEqual(h.searchEvents, [["suspend", "rollback-v1"]]);

  h.scroller.scrollTop = 400;
  h.scroller._rectTop = 44;
  h.optCompose.unlink("close");
  assert.equal(h.isSearchOpen(), true);
  assert.equal(h.getSearchQuery(), "rollback-v1");
  assert.deepEqual(h.searchEvents, [["suspend", "rollback-v1"], ["restore", "rollback-v1"]]);
  // The dTop compensation when the search bar returns is now the controller's
  // job (viewport-absolute anchor, pixel-asserted in the browser regression
  // suite); the VM layer verifies the lock-and-restore flow is delegated to it.
  const scrollCalls = h.shared.mainChatScroll.calls.map((c) => c[0]);
  assert.ok(scrollCalls.includes("captureSnapshot"),
    "unlink captures an anchored snapshot through the controller");

  // Direction 2: Linked -> search opened (real app-main-chat-search.js check).
  assert.match(searchSrc, /if \(typeof shared\.optCompose !== "undefined" && shared\.optCompose\?\.isLinked\?\.\("main"\)\)\s*\{\s*shared\.optCompose\.unlink\("search",\s*\{\s*restoreSearch:\s*false\s*\}\);/);
  h.optCompose.link("e1", "main");
  h.input.value = "切搜索前草稿";
  h.input.dispatch("input");
  h.optCompose.unlink("search", { restoreSearch: false });
  assert.equal(h.optCompose.isLinked("main"), false);
  assert.equal(h.optCompose.draftOf("e1"), "切搜索前草稿");
  assert.equal(h.isSearchOpen(), false);
});

test("submit sends answer=true pick=true, clears only that card draft, and rolls back on failure", async () => {
  const h = createHarness();
  h.optCompose.link("e1", "main");
  h.input.value = "第一张草稿";
  h.input.dispatch("input");
  h.optCompose.link("e2", "main");
  h.input.value = "  周三上午发  ";
  h.input.dispatch("input");

  const ok = await h.optCompose.submit("main");
  assert.equal(ok, true);
  assert.equal(h.sends.length, 1);
  assert.equal(h.sends[0].text, "周三上午发");
  assert.equal(h.sends[0].quote.entry, "e2");
  assert.equal(h.sends[0].flags.answer, true);
  assert.equal(h.sends[0].flags.pick, true);
  assert.equal(h.optCompose.isLinked("main"), false);
  assert.equal(h.optCompose.draftOf("e2"), "");
  assert.equal(h.optCompose.draftOf("e1"), "第一张草稿");
  assert.equal(h.input.value, "主框正常草稿");

  // Receipt-level failure (4xx/queue_write_failed) restores draft and re-links.
  const hFail = createHarness({ failSend: "receipt" });
  hFail.optCompose.link("e2", "main");
  hFail.input.value = "失败要回滚";
  hFail.input.dispatch("input");
  await hFail.optCompose.submit("main");
  assert.equal(hFail.optCompose.isLinked("main"), true);
  assert.equal(hFail.shared.optWrite.entry, "e2");
  assert.equal(hFail.input.value, "失败要回滚");
  assert.equal(hFail.optCompose.draftOf("e2"), "失败要回滚");

  // Thrown error also restores draft and shows toast.
  const hErr = createHarness({ failSend: "throw" });
  hErr.optCompose.link("e1", "main");
  hErr.input.value = "网络异常草稿";
  hErr.input.dispatch("input");
  await hErr.optCompose.submit("main");
  assert.equal(hErr.optCompose.isLinked("main"), true);
  assert.equal(hErr.input.value, "网络异常草稿");
  assert.equal(hErr.shared._lastToast, "network down");
});

test("settlement, signout, and run-composer scoping clean up drafts and linked state", () => {
  const h = createHarness();
  h.optCompose.link("e1", "run");
  assert.equal(h.optCompose.isLinked("run"), true);
  assert.equal(h.runCbox.classList.contains("linked"), true);
  assert.equal(h.runBar.hidden, false);
  h.runInput.value = "抽屉草稿";
  h.runInput.dispatch("input");
  h.optCompose.onCloseRun();
  assert.equal(h.optCompose.isLinked("run"), false);
  assert.equal(h.optCompose.draftOf("e1"), "抽屉草稿");
  assert.equal(h.runInput.value, "回复抽屉正常草稿");

  // Remote settlement unlinks and clears draft.
  h.optCompose.link("e1", "main");
  h.activeIds.delete("e1");
  h.writeBtns.delete("e1");
  h.optCompose.syncAfterRender("main");
  assert.equal(h.optCompose.isLinked("main"), false);
  assert.equal(h.optCompose.draftOf("e1"), "");

  // Sign-out wipes all drafts.
  h.optCompose.link("e2", "main");
  h.input.value = "未发草稿";
  h.input.dispatch("input");
  h.draftChangeCbs.forEach((cb) => cb({ key: null }));
  assert.equal(h.optCompose.isLinked("main"), false);
  assert.equal(h.optCompose.draftOf("e2"), "");
});
