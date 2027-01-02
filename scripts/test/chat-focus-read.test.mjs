import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (file) => fs.readFileSync(path.join(ROOT, "web", file), "utf8");

function makeEl(tag, { id = "", className = "", hidden = false } = {}) {
  const attrs = new Map();
  const listeners = new Map();
  const classes = new Set(className.split(/\s+/).filter(Boolean));
  const dataset = new Proxy({}, {
    get(_, k) { return attrs.get("data-" + String(k).replace(/[A-Z]/g, (m) => "-" + m.toLowerCase())); },
    set(_, k, v) { attrs.set("data-" + String(k).replace(/[A-Z]/g, (m) => "-" + m.toLowerCase()), String(v)); return true; },
    deleteProperty(_, k) { attrs.delete("data-" + String(k).replace(/[A-Z]/g, (m) => "-" + m.toLowerCase())); return true; },
  });
  const el = {
    tagName: tag.toUpperCase(),
    id,
    hidden,
    value: "",
    textContent: "",
    innerHTML: "",
    parentElement: null,
    children: [],
    dataset,
    get childElementCount() { return el.children.length; },
    get className() { return [...classes].join(" "); },
    set className(v) { classes.clear(); for (const c of String(v).split(/\s+/).filter(Boolean)) classes.add(c); },
    classList: {
      add: (...cs) => cs.forEach((c) => classes.add(c)),
      remove: (...cs) => cs.forEach((c) => classes.delete(c)),
      toggle: (c, force) => {
        const on = force === undefined ? !classes.has(c) : Boolean(force);
        if (on) classes.add(c); else classes.delete(c);
        return on;
      },
      contains: (c) => classes.has(c),
    },
    setAttribute(k, v) {
      if (k === "id") el.id = String(v);
      else if (k === "class") el.className = String(v);
      else attrs.set(k, String(v));
    },
    getAttribute(k) {
      if (k === "id") return el.id || null;
      if (k === "class") return el.className || null;
      return attrs.has(k) ? attrs.get(k) : null;
    },
    hasAttribute(k) { return attrs.has(k); },
    removeAttribute(k) { attrs.delete(k); },
    append(...nodes) {
      for (const n of nodes) { n.parentElement = el; el.children.push(n); }
    },
    prepend(...nodes) {
      for (const n of nodes.reverse()) { n.parentElement = el; el.children.unshift(n); }
    },
    after(...nodes) {
      if (!el.parentElement) return;
      const list = el.parentElement.children;
      const idx = list.indexOf(el);
      for (const n of nodes) n.parentElement = el.parentElement;
      list.splice(idx + 1, 0, ...nodes);
    },
    contains(target) {
      if (!target) return false;
      for (let cur = target; cur; cur = cur.parentElement) if (cur === el) return true;
      return false;
    },
    querySelector(sel) {
      if (sel === ".cbox") return el.children.find((c) => c.classList.contains("cbox")) || null;
      if (sel === ".composer-editor") return el.children.find((c) => c.classList.contains("composer-editor")) || null;
      if (sel === "#focus-restore-badge") return el._badge || null;
      if (sel.startsWith("#")) return el.children.find((c) => c.id === sel.slice(1)) || null;
      if (sel.startsWith(".")) return el.children.find((c) => c.classList.contains(sel.slice(1))) || null;
      return null;
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatch(type, ev = {}) {
      for (const fn of listeners.get(type) || []) fn(ev);
    },
    focused: false,
    blurred: false,
    focus() { el.focused = true; },
    blur() { el.blurred = true; },
  };
  return el;
}

function createHarness() {
  const byId = new Map();
  const reg = (el) => { if (el.id) byId.set(el.id, el); return el; };

  const app = reg(makeEl("div", { id: "app" }));
  const view = reg(makeEl("section", { id: "v-duomu" }));
  const composer = reg(makeEl("form", { id: "super-composer" }));
  const jump = reg(makeEl("button", { id: "super-jump", hidden: true }));
  const receiptBanner = reg(makeEl("div", { id: "receipt-banner", hidden: true }));
  const cbox = makeEl("div", { className: "cbox" });
  const reDraft = reg(makeEl("div", { id: "re-draft", hidden: true }));
  const optBar = reg(makeEl("div", { id: "opt-link-bar", hidden: true }));
  const files = makeEl("div", { className: "files", hidden: true });
  const pastes = makeEl("div", { className: "pastes", hidden: true });
  const editor = makeEl("div", { className: "composer-editor" });
  const input = reg(makeEl("textarea", { id: "super-input" }));
  const cbar = makeEl("div", { className: "cbar" });
  const search = reg(makeEl("div", { id: "super-search", hidden: true }));
  const taskPanel = reg(makeEl("div", { id: "task-panel", hidden: true }));

  editor.append(input);
  cbox.append(reDraft, optBar, files, pastes, editor, cbar);
  composer.append(jump, receiptBanner, cbox);
  view.append(composer);

  const docListeners = new Map();
  const overlaySelectors = new Set();
  const body = makeEl("body");
  const document = {
    body,
    activeElement: null,
    getElementById: (id) => byId.get(id) || null,
    createElement(tag) {
      const node = makeEl(tag);
      const origSet = node.setAttribute;
      node.setAttribute = (k, v) => {
        origSet(k, v);
        if (k === "id") byId.set(String(v), node);
      };
      Object.defineProperty(node, "id", {
        get() { return node._id || ""; },
        set(v) { node._id = String(v); byId.set(node._id, node); },
      });
      Object.defineProperty(node, "innerHTML", {
        get() { return node._html || ""; },
        set(v) {
          node._html = String(v);
          if (node._html.includes('id="focus-restore-badge"')) {
            node._badge = reg(makeEl("span", { id: "focus-restore-badge", className: "focus-read-badge", hidden: true }));
          }
        },
      });
      return node;
    },
    querySelector(sel) {
      if (overlaySelectors.has(sel)) return makeEl("div");
      if (sel.startsWith("#")) return byId.get(sel.slice(1)) || null;
      return null;
    },
    addEventListener(type, fn, capture = false) {
      const key = `${type}:${capture ? "cap" : "bub"}`;
      if (!docListeners.has(key)) docListeners.set(key, []);
      docListeners.get(key).push(fn);
    },
  };

  let lang = "zh";
  const langListeners = [];
  const dict = {
    "chat.focusReadEnter": ["收起输入区（专注阅读）", "Collapse composer (Focus read)"],
    "chat.focusReadExit": ["展开输入区", "Expand composer"],
    "chat.focusReadFail": ["有发送失败的消息", "failed send"],
    "chat.focusReadWait": ["{n} 项待处理", "{n} waiting"],
    "chat.focusReadNew": ["{n} 条新消息", "{n} new"],
    "chat.focusReadDraft": ["有未发送草稿", "unsent draft"],
    "chat.focusReadAria": ["{action}（{detail}）", "{action} ({detail})"],
  };
  const DuomuI18n = {
    t(k, vars) {
      const pair = dict[k];
      if (!pair) return k;
      let s = lang === "en" ? pair[1] : pair[0];
      if (vars) s = s.replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "");
      return s;
    },
    onChange(fn) { langListeners.push(fn); },
    setLang(next) { lang = next; langListeners.forEach((fn) => fn()); },
  };

  const calls = {
    capture: 0, restore: [], reconcile: 0, backLayer: [],
    closeBar: 0, renderPendingBar: 0, closeHeaderStatus: 0, closeAttach: 0,
    refreshMainRail: 0, updateSuperJump: 0, syncToastPos: 0, chatEntriesReads: 0,
  };
  let backHide = null;
  const entries = [{ id: "e10", role: "user", text: "hi" }, { id: "e11", role: "collie", text: "hello" }];
  const olderEntries = [];
  const state = { pending: [], panePrompts: [], inboxPending: [], offlineReceipts: [], pendingSays: [], unread: 0, historyWindow: null };

  const shared = {
    view: "collie",
    pendingOpen: false,
    hdrStatus: { openId: "", pinnedId: "" },
    taskDock: { pinned: false },
    attachOpen: false,
    pickOpen: false,
    sup: { get entries() { return entries; }, get offline_receipts() { return state.offlineReceipts; } },
    get pendingSays() { return state.pendingSays; },
    superRead: {
      get unread() { return state.unread; },
      waterline: () => ({ unread: state.unread }),
    },
    $: (sel) => document.querySelector(sel),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    chatEntries: () => {
      calls.chatEntriesReads++;
      return state.historyWindow ? state.historyWindow : [...olderEntries, ...entries, ...state.pendingSays];
    },
    activePending: () => state.pending,
    panePrompts: () => state.panePrompts,
    inboxPendingItems: () => state.inboxPending,
    topicRuntime: { closeBar: () => { calls.closeBar++; } },
    renderPendingBar: () => { calls.renderPendingBar++; },
    closeHeaderStatus: () => { calls.closeHeaderStatus++; },
    closeAttach: () => { calls.closeAttach++; },
    refreshMainRail: () => { calls.refreshMainRail++; },
    updateSuperJump: () => { calls.updateSuperJump++; },
    syncToastPos: () => { calls.syncToastPos++; },
    syncBackLayer(key, open, hide) {
      calls.backLayer.push({ key: key?.id, open: Boolean(open) });
      backHide = open ? hide : null;
    },
    mainChatScroll: {
      captureSnapshot: () => { calls.capture++; return { atBottom: false, anchorId: "e2", anchorOffset: 12 }; },
      restoreSnapshot: (snap) => { calls.restore.push(snap); },
      reconcileNow: () => { calls.reconcile++; },
    },
  };

  const ctx = {
    document,
    DuomuI18n,
    duomuIcons: { svg: (name) => `<svg data-ico="${name}"></svg>` },
    duomuApp: {
      register(fn) {
        const g = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value));
        g.next();
      },
    },
    Set, Map, Array, Object, String, Number, Boolean, Math, RegExp, console,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("delivery-receipts.js"), ctx, { filename: "delivery-receipts.js" });
  vm.runInContext(readWeb("app-focus-read.js"), ctx, { filename: "app-focus-read.js" });

  const fireKey = (key, extra = {}) => {
    const ev = { key, defaultPrevented: false, stopped: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; }, ...extra };
    for (const fn of docListeners.get("keydown:cap") || []) fn(ev);
    return ev;
  };
  return {
    shared, view, composer, cbox, editor, input, jump, receiptBanner, reDraft, search, taskPanel,
    entries, olderEntries, state, calls, DuomuI18n, overlaySelectors, fireKey,
    triggerBack: () => backHide?.(),
    collapseBtn: () => byId.get("focus-composer-btn"),
    restoreBtn: () => byId.get("focus-restore-btn"),
    badge: () => byId.get("focus-restore-badge"),
    setActiveElement: (el) => { document.activeElement = el; },
  };
}

test("mounts collapse button after .composer-editor and restore button after #super-jump", () => {
  const h = createHarness();
  const cIdx = h.cbox.children.indexOf(h.collapseBtn());
  const eIdx = h.cbox.children.indexOf(h.editor);
  assert.equal(cIdx, eIdx + 1);
  assert.equal(h.composer.children.indexOf(h.restoreBtn()), h.composer.children.indexOf(h.jump) + 1);
  assert.equal(h.restoreBtn().hidden, true);
  assert.equal(h.collapseBtn().getAttribute("aria-pressed"), "false");
});

test("entering hides composer, blurs keyboard focus, closes popovers, preserves scroll, and restores on exit", () => {
  const h = createHarness();
  h.shared.pendingOpen = true;
  h.shared.hdrStatus.openId = "claude";
  h.composer.classList.add("is-writing");
  h.setActiveElement(h.input);

  h.collapseBtn().dispatch("click", { preventDefault() {} });
  assert.equal(h.shared.focusRead.active, true);
  assert.equal(h.view.classList.contains("is-focus-read"), true);
  assert.equal(h.restoreBtn().hidden, false);
  assert.equal(h.input.blurred, true);
  assert.equal(h.composer.classList.contains("is-writing"), false);
  assert.equal(h.calls.closeBar, 1);
  assert.equal(h.calls.renderPendingBar, 1);
  assert.equal(h.calls.closeHeaderStatus, 1);
  assert.equal(h.calls.closeAttach, 1);
  assert.equal(h.calls.capture, 1);
  assert.equal(h.calls.restore.length, 1);
  assert.equal(h.calls.reconcile, 1);
  assert.deepEqual(h.calls.backLayer.at(-1), { key: "focus-restore-btn", open: true });

  h.restoreBtn().dispatch("click", { preventDefault() {} });
  assert.equal(h.shared.focusRead.active, false);
  assert.equal(h.view.classList.contains("is-focus-read"), false);
  assert.equal(h.restoreBtn().hidden, true);
  assert.equal(h.calls.restore.length, 2);
  assert.deepEqual(h.calls.backLayer.at(-1), { key: "focus-restore-btn", open: false });
});

test("alert priority while hidden: fail > wait > new > draft > calm, with live zh/en switching", () => {
  const h = createHarness();
  h.input.value = "unsent draft";
  h.shared.focusRead.enter();

  assert.equal(h.restoreBtn().dataset.alert, "draft");
  assert.equal(h.badge().classList.contains("is-draft"), true);
  assert.match(h.restoreBtn().getAttribute("aria-label"), /未发送草稿/);

  // New incoming assistant message overrides draft mark
  h.entries.push({ id: "e12", role: "collie", text: "new reply" });
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "new");
  assert.equal(h.badge().textContent, "1");
  assert.match(h.restoreBtn().getAttribute("aria-label"), /1 条新消息/);

  // Waiting item overrides new message mark
  h.state.pending = [{ id: "p1" }];
  h.state.panePrompts = [{ pane: "w1" }];
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "wait");
  assert.equal(h.badge().textContent, "2");
  assert.match(h.restoreBtn().getAttribute("aria-label"), /2 项待处理/);

  // Language switch while hidden updates aria-label and data-tip immediately
  h.DuomuI18n.setLang("en");
  assert.equal(h.restoreBtn().getAttribute("aria-label"), "Expand composer (2 waiting)");
  assert.equal(h.collapseBtn().getAttribute("aria-label"), "Collapse composer (Focus read)");

  // Failed send on a live entry (queued -> failed) overrides waiting mark
  h.entries[0].receipt = { state: "failed", retry: true, trigger_id: "t9" };
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "fail");
  assert.equal(h.badge().classList.contains("is-fail"), true);
  assert.equal(h.restoreBtn().getAttribute("aria-label"), "Expand composer (failed send)");

  // Clearing alerts and draft leaves button completely calm with hidden badge
  delete h.entries[0].receipt;
  h.state.pending = [];
  h.state.panePrompts = [];
  h.entries.pop();
  h.input.value = "";
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, undefined);
  assert.equal(h.badge().hidden, true);
  assert.equal(h.restoreBtn().getAttribute("aria-label"), "Expand composer");
});

test("failed send uses deliveryReceipts.active (entries + failed_items + pendingSays) and excludes offline waiting", () => {
  const h = createHarness();
  h.shared.focusRead.enter();

  // Offline-waiting receipt + offline_receipts banner must NOT be reported as failed
  h.entries[0].receipt = { state: "offline", trigger_id: "t1" };
  h.state.offlineReceipts = [{ entry_id: "e10", trigger_id: "t1", machine_name: "mac" }];
  h.receiptBanner.hidden = false;
  h.receiptBanner.append(makeEl("span"));
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, undefined, "offline waiting must not mark fail");

  // Same entry transitions to failed -> marks fail even when not in pendingSays
  h.entries[0].receipt = { state: "failed", retry: true, trigger_id: "t1" };
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "fail");

  // Entry with delivered top receipt but actionable failed_items -> marks fail
  h.entries[0].receipt = { state: "delivered", trigger_id: "t1" };
  h.entries[0].failed_items = [{ trigger_id: "t2", receipt: { state: "failed", retry: true } }];
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "fail");

  // Clearing failed_items clears fail; local pendingSays failed still marks fail
  delete h.entries[0].failed_items;
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, undefined);
  h.state.pendingSays.push({ client_id: "c1", role: "user", receipt: { state: "failed" } });
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "fail");
});

test("loading older history pages or switching history window does not count as new messages", () => {
  const h = createHarness();
  h.shared.focusRead.enter();

  // Loading 4 older pages into chatEntries() must NOT produce "4 new"
  h.olderEntries.push(
    { id: "e6", role: "collie", text: "old 1" },
    { id: "e7", role: "collie", text: "old 2" },
    { id: "e8", role: "collie", text: "old 3" },
    { id: "e9", role: "collie", text: "old 4" },
  );
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, undefined, "older pages must not mark new");

  // Switching to a history window must NOT produce false new messages
  h.state.historyWindow = [
    { id: "e2", role: "collie", text: "hist 1" },
    { id: "e3", role: "collie", text: "hist 2" },
  ];
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, undefined, "history window must not mark new");

  // Real tail arrival in sup.entries DOES count as 1 new
  h.entries.push({ id: "e12", role: "collie", text: "live tail" });
  h.shared.focusRead.sync();
  assert.equal(h.restoreBtn().dataset.alert, "new");
  assert.equal(h.badge().textContent, "1");
});

test("scroll-frame syncUnread updates badge without scanning full history", () => {
  const h = createHarness();
  h.shared.focusRead.enter();
  const readsBefore = h.calls.chatEntriesReads;
  assert.equal(typeof h.shared.focusRead.syncUnread, "function");
  h.shared.focusRead.syncUnread(0);
  h.shared.focusRead.syncUnread(3);
  assert.equal(h.calls.chatEntriesReads, readsBefore, "syncUnread must not scan chatEntries");
  assert.equal(h.restoreBtn().dataset.alert, "new");
  assert.equal(h.badge().textContent, "3");
  h.shared.focusRead.syncUnread(0);
  assert.equal(h.calls.chatEntriesReads, readsBefore);
  assert.equal(h.restoreBtn().dataset.alert, undefined);
});

test("Escape exits focus-read first when no higher overlay is open, and yields to dialogs/menus/search", () => {
  const h = createHarness();
  h.shared.focusRead.enter();

  // Open dialog takes Escape priority
  h.overlaySelectors.add("dialog[open]");
  let ev = h.fireKey("Escape");
  assert.equal(ev.defaultPrevented, false);
  assert.equal(h.shared.focusRead.active, true);
  h.overlaySelectors.delete("dialog[open]");

  // Open search dialog takes Escape priority
  h.search.open = true;
  ev = h.fireKey("Escape");
  assert.equal(ev.defaultPrevented, false);
  assert.equal(h.shared.focusRead.active, true);
  h.search.open = false;

  // Visible text-selection quote bar takes Escape priority before leaving focus-read
  h.overlaySelectors.add(".chat-quote-bar:not([hidden])");
  ev = h.fireKey("Escape");
  assert.equal(ev.defaultPrevented, false);
  assert.equal(h.shared.focusRead.active, true);
  h.overlaySelectors.delete(".chat-quote-bar:not([hidden])");

  // Docked task panel does NOT block Escape from leaving focus-read
  h.taskPanel.hidden = false;
  h.shared.taskDock.pinned = true;
  ev = h.fireKey("Escape");
  assert.equal(ev.defaultPrevented, true);
  assert.equal(h.shared.focusRead.active, false);
  assert.equal(h.collapseBtn().focused, true);
});

test("Back history layer exits focus-read without issuing an extra untrack step", () => {
  const h = createHarness();
  h.shared.focusRead.enter();
  const countBefore = h.calls.backLayer.length;
  h.triggerBack();
  assert.equal(h.shared.focusRead.active, false);
  assert.equal(h.calls.backLayer.length, countBefore);
});

test("CSS keeps docked task panel reserve and restricts 44px touch expansion to coarse pointer", () => {
  const css = readWeb("app-focus-read.css");
  assert.doesNotMatch(css, /#super-composer\s*\{[^}]*\bmargin\s*:\s*0\b/);
  assert.match(css, /margin-block:\s*0/);
  assert.match(css, /@media\s*\(pointer:\s*coarse\)\s*\{[\s\S]*#focus-restore-btn::after/);
  assert.match(css, /padding-bottom:\s*56px/);
});

test("CSS hides enter button for non-empty top bars and icons use scan-text / shrink", () => {
  const css = readWeb("app-focus-read.css");
  const hideRule = css.match(/#super-composer\s*>\s*\.cbox:has\([^)]*:is\(([^)]+)\):not\(\[hidden\],\s*:empty\)\)\s*>\s*#focus-composer-btn\s*\{[^}]*display:\s*none/);
  assert.ok(hideRule, "must hide #focus-composer-btn with a single :has(> :is(...):not([hidden], :empty)) condition");
  for (const sel of [".topic-draft", ".re-draft", ".opt-link-bar", ".qd", ".files", ".pastes", ".composer-queue-bar", ".prompt-placeholder-bar"]) {
    assert.ok(hideRule[1].includes(sel), `hide condition must cover ${sel}`);
  }
  assert.doesNotMatch(css, /#super-topic-draft:not\(\[hidden\]\)\s*\{[^}]*padding-inline-end/);
  const icons = readWeb("icons.js");
  assert.match(icons, /"scan-text":/);
  assert.match(icons, /"shrink":/);
  assert.doesNotMatch(icons, /"panel-bottom-(?:close|open)":/);
  const h = createHarness();
  assert.match(h.collapseBtn().innerHTML, /scan-text/);
  assert.match(h.restoreBtn().innerHTML, /shrink/);
});
