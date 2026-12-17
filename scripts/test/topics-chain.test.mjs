// Regression tests for topic quote-chain continuity across topics.js,
// app-topics.js, app-main-chat-render.js, app-main-chat-composer.js,
// app-main-chat-receipts.js, app-reader.css and app-messages.css.
// node --test scripts/test/topics-chain.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);

const pureCtx = { window: {}, TextEncoder, AbortController, AbortSignal, URLSearchParams };
for (const file of ["icons.js", "topics.js", "threads.js"]) vm.runInNewContext(readWeb(file), pureCtx);
const T = pureCtx.window.duomuTopics;
const Threads = pureCtx.window.duomuThreads;

test("effectiveTopics fills untagged option picks and ancestors without crossing explicit topics", () => {
  const e1 = { id: "e1", role: "collie", text: "原问题" };
  const e2 = { id: "e2", role: "user", text: "选A", re: { entry: "e1" }, topic: "开关方案" };
  const e3 = { id: "e3", role: "collie", text: "收到", re: { entry: "e2" } };
  const e4 = { id: "e4", role: "user", text: "另起话题", re: { entry: "e3" }, topic: "别的事" };
  const pending = { id: "", _k: "l1", role: "user", text: "再补一句", re: { entry: "e3" }, pending: true };
  const entries = [e1, e2, e3, e4, pending];

  const eff = T.effectiveTopics(entries);
  assert.equal(eff.get(e1), "开关方案", "untagged ancestor backfills from unambiguous reply");
  assert.equal(eff.get(e2), "开关方案");
  assert.equal(eff.get(e3), "开关方案", "untagged reply inherits from quoted entry");
  assert.equal(eff.get(e4), "别的事", "explicit topic is never overwritten");
  assert.equal(eff.get(pending), "开关方案", "pending entry without id inherits via re.entry");

  const topics = T.buildTopics([], entries);
  assert.deepEqual([...topics.get("开关方案").ids], ["e1", "e2", "e3", "l1"]);
  assert.deepEqual([...topics.get("别的事").ids], ["e4"]);

  // Conflicting child topics do not hijack an untagged parent.
  const c0 = { id: "c0", role: "collie", text: "根" };
  const c1 = { id: "c1", role: "user", text: "甲", re: { entry: "c0" }, topic: "甲" };
  const c2 = { id: "c2", role: "user", text: "乙", re: { entry: "c0" }, topic: "乙" };
  assert.equal(T.effectiveTopics([c0, c1, c2]).get(c0), "");
});

test("chatQuoteEntryIDs and effectiveTopics inherit topic for untagged chat fragment quotes", () => {
  const quoteText = [
    "[引用 1] 聊天消息 e37946 · Duomu · 17:47",
    "> 合规策略（入网检测）｜状态、服务端技术评审",
    "",
    "[引用 2] 聊天消息 e37946 · Duomu · 17:47",
    "> 条件任务 / 自动任务",
    "> ",
    "",
    "就上面的这些加一下，其他的不动",
  ].join("\n");
  assert.deepEqual([...T.chatQuoteEntryIDs(quoteText)], ["e37946"]);

  const mixedFileChat = "[引用 1] devbox:~/notes.md · 第 1–2 行 · 版本 3f9a1c2（17:47 读取）\n> 文本\n意见：改一下\n\n[引用 2] 聊天消息 e37946 · Duomu · 17:47\n> 片段\n\n整体意见";
  assert.deepEqual([...T.chatQuoteEntryIDs(mixedFileChat)], ["e37946"]);
  // The stable machine id field does not break the leading quote-block walk.
  const provenFileChat = mixedFileChat.replace("3f9a1c2（", "3f9a1c2 · 机器 devbox（");
  assert.deepEqual([...T.chatQuoteEntryIDs(provenFileChat)], ["e37946"]);
  // A cross-hub tagged id (including the remote hub's empty-prefix local machine) parses the same way.
  const crossHubFileChat = mixedFileChat.replace("3f9a1c2（", "3f9a1c2 · 机器 node-a!hub-a（");
  assert.deepEqual([...T.chatQuoteEntryIDs(crossHubFileChat)], ["e37946"]);
  const remoteLocalFileChat = mixedFileChat.replace("3f9a1c2（", "3f9a1c2 · 机器 !hub-a（");
  assert.deepEqual([...T.chatQuoteEntryIDs(remoteLocalFileChat)], ["e37946"]);
  assert.deepEqual([...T.chatQuoteEntryIDs("正文里提到\n[引用 1] 聊天消息 e37946 · Duomu · 17:47\n> 非首部引用")], []);

  const root = { id: "e37946", role: "collie", text: "巡检提案", topic: "六方分工表巡检" };
  const other = { id: "e37950", role: "collie", text: "别的话题", topic: "别的话题" };
  const legacyUser = { id: "e38001", role: "user", text: quoteText };
  const followUp = { id: "e38002", role: "collie", text: "收到", re: { entry: "e38001" } };
  const conflictUser = {
    id: "e38003", role: "user",
    text: "[引用 1] 聊天消息 e37946 · Duomu · 17:47\n> A\n\n[引用 2] 聊天消息 e37950 · Duomu · 17:48\n> B\n\n对比",
  };
  const eff = T.effectiveTopics([root, other, legacyUser, followUp, conflictUser]);
  assert.equal(eff.get(legacyUser), "六方分工表巡检", "untagged historical chat fragment quote inherits source entry topic");
  assert.equal(eff.get(followUp), "六方分工表巡检", "follow-up quoting untagged chat fragment quote inherits transitively");
  assert.equal(eff.get(conflictUser), "", "conflicting multi-topic chat fragment quotes stay untagged");
});

test("sendSuper preserves topic from draft.reply.topic even for historical entries outside chatEntries", async () => {
  const pendingSays = [];
  let sup = {};
  const e1 = { id: "e1", role: "collie", text: "选哪项？", topic: "开关方案" };
  const e2 = { id: "e2", role: "user", text: "选A", re: { entry: "e1" } };
  const shared = {
    ...withMainChatStubs(),
    $: () => ({ addEventListener() {}, querySelector() { return null; } }),
    $$: () => [],
    sup,
    view: "other",
    pendingSays,
    chatEntries: () => [e1, e2],
    targetNow: () => ({}),
    target: {},
    modelNow: () => ({ model: "", effort: "" }),
    renderSide() {},
    renderSuper() {},
    markSuperRead() {},
    bindComposer() {},
    bindComposerLinkPreview() {},
    api: async () => ({ entry: "e3", topic: "开关方案" }),
  };
  let exportsObj;
  const ctx = vm.createContext({
    window: { duomuTopics: T },
    duomuTopics: T,
    crypto: { getRandomValues: (a) => a.fill(2) },
    AbortSignal: { timeout: () => undefined },
    Date,
    document: { addEventListener() {}, querySelector: () => null },
    duomuApp: { register(fn) { const g = fn(shared); exportsObj = g.next().value; g.next(); } },
  });
  vm.runInContext(readWeb("app-main-chat-composer.js"), ctx);

  await exportsObj.sendSuper("继续", { entry: "e2", who: "你", text: "选A" }, "继续", null, { pick: true });
  assert.equal(pendingSays[0].topic, "开关方案", "optimistic entry inherits topic through re.entry chain");

  // Historical entry e0 is NOT in chatEntries(); re.topic from Topic Reader keeps optimistic bubble visible,
  // and server ACK topic is also preserved on mine.
  pendingSays.length = 0;
  await exportsObj.sendSuper("追问历史消息", { entry: "e0", who: "Duomu", text: "历史原问", topic: "开关方案" });
  assert.equal(pendingSays[0].topic, "开关方案", "optimistic entry uses re.topic when e0 is outside chatEntries");
  assert.equal(pendingSays[0].id, "e3");
});

test("topic reader CSS exposes .re-btn only for .is-topic and reveals .msg-acts on :focus-within", () => {
  const readerCss = readWeb("app-reader.css");
  const msgCss = readWeb("app-messages.css");
  assert.match(readerCss, /#run-view:not\(\.is-topic\)\s+\.re-btn\s*\{\s*display:\s*none;/);
  assert.doesNotMatch(readerCss, /#run-view\s+\.re-btn\s*\{\s*display:\s*none;/);
  assert.match(msgCss, /:is\(#v-duomu,\s*#run-view\)\s+\.say:is\(:hover,\s*:focus-within\)\s+\.msg-acts/);
  assert.match(msgCss, /:is\(#v-duomu,\s*#run-view\)\s+\.mine:is\(:hover,\s*:focus-within\)\s+\.msg-acts/);
});

test("topic reader quote button persists topic across close, dismisses on narrow screen, and keeps optimistic bubble visible", async () => {
  const listeners = new Map();
  const makeClassList = () => {
    const set = new Set();
    return {
      add(...cs) { cs.forEach((c) => c && set.add(c)); },
      remove(...cs) { cs.forEach((c) => set.delete(c)); },
      toggle(c, f) { const on = f === undefined ? !set.has(c) : !!f; on ? set.add(c) : set.delete(c); return on; },
      contains(c) { return set.has(c); },
    };
  };
  class El {
    constructor(tag = "div") {
      this.tagName = tag.toUpperCase();
      this.id = ""; this.dataset = {}; this.attrs = new Map(); this.children = []; this.parentElement = null;
      this.hidden = false; this.offsetTop = 0; this.offsetHeight = 40; this.clientWidth = 700; this.clientHeight = 500;
      this.scrollHeight = 500; this.scrollTop = 0; this._innerHTML = ""; this.value = "";
      this.classList = makeClassList();
      this.style = { _p: new Map(), setProperty(k, v) { this._p.set(k, String(v)); }, getPropertyValue(k) { return this._p.get(k) || ""; } };
    }
    set className(v) { this.classList = makeClassList(); for (const c of String(v || "").split(/\s+/).filter(Boolean)) this.classList.add(c); }
    get isConnected() { for (let c = this; c; c = c.parentElement) if (c === body) return true; return false; }
    get offsetParent() { return this.isConnected && !this.hidden && !this.classList.contains("pt-hide") ? (this.parentElement || body) : null; }
    get previousElementSibling() { const p = this.parentElement, i = p ? p.children.indexOf(this) : -1; return i > 0 ? p.children[i - 1] : null; }
    set innerHTML(v) { this._innerHTML = String(v); }
    get innerHTML() { return this._innerHTML; }
    setAttribute(k, v) { this.attrs.set(k, String(v)); }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    removeAttribute(k) { if (k === "data-pt-topic") delete this.dataset.ptTopic; this.attrs.delete(k); }
    append(...ns) { for (const n of ns) { if (n.parentElement) n.remove(); n.parentElement = this; this.children.push(n); } }
    insertBefore(n, r) { if (n.parentElement) n.remove(); n.parentElement = this; const i = r ? this.children.indexOf(r) : -1; if (i >= 0) this.children.splice(i, 0, n); else this.children.push(n); }
    before(n) { this.parentElement?.insertBefore(n, this); }
    remove() { const p = this.parentElement; if (!p) return; const i = p.children.indexOf(this); if (i >= 0) p.children.splice(i, 1); this.parentElement = null; }
    replaceChildren(...ns) { for (const c of [...this.children]) c.remove(); this.append(...ns); }
    getBoundingClientRect() { return { top: this.offsetTop, left: 0, bottom: this.offsetTop + this.offsetHeight, right: this.clientWidth, width: this.clientWidth, height: this.offsetHeight }; }
    querySelector(s) {
      if (s === ".msg[data-id]") return this._msg || null;
      if (s === ".re-who") return this._reWho || (this._reWho = new El("span"));
      if (s === ".re-t") return this._reT || (this._reT = new El("span"));
      if (s === "button") return this._btn || (this._btn = new El("button"));
      if (s.startsWith('.msg[data-id="')) {
        const m = s.match(/data-id="([^"]+)"/);
        return m && this._innerHTML.includes(`data-id="${m[1]}"`) ? { id: m[1], dataset: { id: m[1] } } : null;
      }
      return null;
    }
    focus() { this._focused = true; }
    setSelectionRange() {}
    addEventListener() {}
  }

  const body = new El("body"), app = new El("div"), vDuomu = new El("section"), viewer = new El("div");
  const thread = new El("div"), composer = new El("form"), pendingWrap = new El("div"), superInput = new El("textarea");
  const reDraft = new El("div"), paneReDraft = new El("div"), xReDraft = new El("div"), runReDraft = new El("div");
  const receiptDialog = new El("dialog"), receiptBanner = new El("div");
  const runView = new El("aside"), runThread = new El("div"), runBody = new El("div"), runTitle = new El("div"), runComposer = new El("form"), runInput = new El("textarea"), taskPanel = new El("div");
  app.id = "app"; vDuomu.id = "v-duomu"; thread.id = "super-thread"; pendingWrap.id = "pending-wrap";
  composer.id = "super-composer"; runView.id = "run-view"; runView.hidden = true; runThread.id = "run-thread"; taskPanel.hidden = true;
  const draftState = { reply: null }, runDraftState = { reply: null };
  composer._selectDraft = () => draftState;
  composer._saveDraft = () => {};
  runComposer._selectDraft = () => runDraftState;
  runComposer._saveDraft = () => {};
  viewer.append(thread); composer.append(pendingWrap); vDuomu.append(viewer, composer);
  body.append(app, vDuomu, runView, taskPanel);

  const ids = {
    "#app": app, "#v-duomu": vDuomu, "#super-thread": thread, "#pending-wrap": pendingWrap,
    "#super-composer": composer, "#super-input": superInput, "#re-draft": reDraft,
    "#pane-re-draft": paneReDraft, "#x-re-draft": xReDraft, "#run-re-draft": runReDraft,
    "#receipt-dialog": receiptDialog, "#receipt-banner": receiptBanner,
    "#run-view": runView, "#run-thread": runThread, "#run-body": runBody, "#run-title": runTitle, "#run-composer": runComposer, "#run-input": runInput, "#task-panel": taskPanel,
  };
  const allEntries = [
    { id: "e1", role: "collie", text: "选哪项？", options: ["方案A", "方案B"], topic: "开关方案", at: "2026-12-08T01:00:00Z" },
    { id: "e2", role: "user", text: "方案B", re: { entry: "e1", who: "Duomu", text: "选哪项？" }, topic: "开关方案", at: "2026-12-08T01:01:00Z" },
    { id: "e3", role: "event", text: "派出 worker-1", tone: "spawn", topic: "开关方案", at: "2026-12-08T01:02:00Z" },
    { id: "e4", role: "collie", text: "收到，已派工", re: { entry: "e2", who: "你", text: "方案B" }, topic: "开关方案", at: "2026-12-08T01:03:00Z" },
    { id: "e5", role: "collie", text: "另一个话题", topic: "别的话题", at: "2026-12-08T01:05:00Z" },
  ];
  const topicApiEntries = [
    { id: "e0", role: "collie", text: "历史原问", at: "2026-12-07T23:00:00Z" },
    { id: "e1", role: "collie", text: "选哪项？", re: { entry: "e0", who: "Duomu", text: "历史原问" }, topic: "开关方案", at: "2026-12-08T01:00:00Z" },
    { id: "e2", role: "user", text: "方案B", re: { entry: "e1", who: "Duomu", text: "选哪项？" }, topic: "开关方案", at: "2026-12-08T01:01:00Z" },
    { id: "e3", role: "event", text: "派出 worker-1", tone: "spawn", topic: "开关方案", at: "2026-12-08T01:02:00Z" },
    { id: "e4", role: "collie", text: "收到，已派工", re: { entry: "e2", who: "你", text: "方案B" }, topic: "开关方案", at: "2026-12-08T01:03:00Z" },
  ];

  const keyOf = (e) => e.id || e._k;
  let flashed = null, dismissed = 0, narrow = false;
  let lenderApi = null;
  const talkCalls = [];
  const mods = [];
  const readerLender = {
    yieldRun() {},
    setWidth() {},
    isBorrowed: () => false,
    stepReader(reader) { win.history.state = { reader }; },
  };
  const shared = {
    ...withMainChatStubs(),
    $: (s, el) => (el ? el.querySelector(s) : s.includes(" ") ? ids[s.split(" ")[0]]?.querySelector(s.split(" ")[1]) : ids[s]) || null,
    $$: (s, el) => {
      const sc = el || body;
      if (s === ":scope > .pt-seg") return sc.children.filter((c) => c.classList.contains("pt-seg"));
      if (s === "#super-thread > [data-pt-topic]") return thread.children.filter((c) => c.dataset.ptTopic);
      return [];
    },
    esc,
    plainLine: (t) => String(t || "").trim(),
    view: "collie",
    AT_BOTTOM_PX: 40,
    navCur: 1,
    runOpen: null,
    pendingSays: [],
    store: { get: (_, d) => d, set() {} },
    roomFor: () => true,
    closeFilePane() {},
    toggleTaskPanel() {},
    lendRunPane(api) { lenderApi = api; return readerLender; },
    dismissRun() { dismissed++; lenderApi?.close?.(); },
    renderTaskPanel() {},
    markProgrammaticScroll() {},
    hhmm: () => "01:02",
    quoteLine: (q, attr = "") => `<${attr ? "a" : "div"} class="re" ${attr}>${esc(q.who)}:${esc(q.text)}</${attr ? "a" : "div"}>`,
    talkHTML: (e, opts = {}) => { talkCalls.push({ id: e.id, selectable: !!opts.selectable }); return `<div class="msg" data-id="${esc(e.id)}">${opts.quote || ""}<span>${esc(e.text)}</span></div>`; },
    centerTop: () => 123,
    replayClass: (el, cls) => { flashed = [el.id, cls]; },
    chatEntries: () => [...allEntries, ...shared.pendingSays],
    sup: {
      topics: [
        { name: "开关方案", color: 2, state: "doing", count: 4, latest: "2026-12-08T01:03:00Z" },
        { name: "别的话题", color: 3, state: "done", count: 1, latest: "2026-12-08T01:05:00Z" },
      ],
      entries: allEntries,
    },
    drawn: { get allEntries() { return [...allEntries, ...shared.pendingSays]; } },
    api: async (url) => url.startsWith("/api/super/topic") ? { entries: topicApiEntries } : { files: [] },
    renderSuper() { drawThread(); shared.paintTopics(); },
  };

  function drawThread() {
    const entries = [...allEntries, ...shared.pendingSays];
    const runs = Threads.group(entries, keyOf);
    if (shared.topicFilter) {
      const eff = T.effectiveTopics(entries);
      for (const e of entries) if (eff.get(e) === shared.topicFilter) runs.folded.delete(keyOf(e));
    }
    thread.replaceChildren();
    const eff = T.effectiveTopics(entries);
    for (const e of entries) {
      if (runs.folded.has(keyOf(e))) continue;
      const row = new El("div");
      row.className = e.role === "user" ? "mine" : e.role === "collie" ? "say" : "event";
      if (e.role === "event") row.dataset.id = e.id;
      else row._msg = { dataset: { id: e.id } };
      // The unified renderer stamps topic attributes while producing keyed rows.
      if (eff.get(e)) row.dataset.ptTopic = eff.get(e);
      thread.append(row);
    }
  }

  const doc = {
    body,
    createElement: (tag) => new El(tag),
    addEventListener(type, fn, capture = false) {
      const k = `${type}:${!!capture}`;
      if (!listeners.has(k)) listeners.set(k, []);
      listeners.get(k).push(fn);
    },
  };
  const win = {
    duomuTopics: T,
    duomuIcons: pureCtx.window.duomuIcons,
    duomuRichText: { replaceThread(el, html) { el.innerHTML = html; } },
    duomuApp: { register(fn) { mods.push(fn); } },
    document: doc,
    matchMedia: () => ({ get matches() { return narrow; }, addEventListener() {} }),
    history: { state: {}, replaceState(s) { this.state = s; }, back() {} },
    getComputedStyle: () => ({ paddingLeft: "20px", paddingRight: "20px" }),
    CSS: { escape: (s) => String(s) },
    requestAnimationFrame: (cb) => { cb(); return 1; },
    cancelAnimationFrame() {},
    AbortSignal,
    setTimeout, clearTimeout,
  };
  win.window = win;
  vm.runInNewContext(readWeb("app-topics.js"), win);
  vm.runInNewContext(readWeb("app-topic-reader.js"), win);
  vm.runInNewContext(readWeb("app-main-chat-receipts.js"), win);
  const gens = mods.map((fn) => fn(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  // 1. Filter by "开关方案", then toggle active chip again to verify dbfd03a6 clear behavior.
  drawThread();
  shared.paintTopics();
  const bar = composer.children.find((c) => c.id === "ptx-bar");
  const filterChip = { dataset: { ptxFilter: "开关方案" }, closest: (s) => s === "#ptx-bar" ? bar : s === "[data-ptx-filter]" ? filterChip : null };
  const fireClick = (target, capture = false) => {
    const ev = { target, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {} };
    for (const fn of listeners.get(`click:${capture}`) || []) fn(ev);
    return ev;
  };
  fireClick(filterChip, false);
  assert.equal(shared.topicFilter, "开关方案");
  const visibleIds = () => thread.children.filter((c) => !c.classList.contains("pt-seg") && !c.classList.contains("pt-hide"))
    .map((c) => c.dataset.id || c._msg?.dataset.id || "(pending)");
  assert.deepEqual(visibleIds(), ["e1", "e2", "e3", "e4"]);
  fireClick(filterChip, false);
  assert.equal(shared.topicFilter, "", "clicking active chip again clears filter");
  fireClick(filterChip, false);
  assert.equal(shared.topicFilter, "开关方案");

  // 2. Open topic reader: toggles .is-topic, passes selectable:true, exposes e0 & topicReaderName.
  const openBtn = { dataset: { ptOpen: "开关方案" }, closest: (s) => s === "[data-pt-open]" ? openBtn : null };
  fireClick(openBtn, true);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(runView.classList.contains("is-topic"), true);
  assert.equal(shared.topicReaderName, "开关方案");
  assert.equal(shared.topicReaderEntries.length, 5);
  assert.equal(talkCalls.every((c) => c.selectable), true, "user and Duomu messages both render selectable quote buttons");
  assert.doesNotMatch(runThread.innerHTML, /data-id="e2"><a class="re"/, "adjacent e2 suppresses redundant quote of e1");
  assert.match(runThread.innerHTML, /data-id="e4"><a class="re" href="#" data-goto="e2">/, "non-adjacent e4 links back to e2");

  // 3. Click data-goto inside topic reader -> scrolls/flashes inside runBody without kicking out.
  const gotoLink = { dataset: { goto: "e2" }, closest: (s) => s === "#run-thread a.re[data-goto]" ? gotoLink : null };
  const goEv = fireClick(gotoLink, true);
  assert.equal(goEv.defaultPrevented, true);
  assert.equal(runBody.scrollTop, 123);
  assert.deepEqual(flashed, ["e2", "flash"]);

  // 4. On narrow screen, clicking .re-btn for history-only e0 stays inside topic reader (#run-composer visible) and keeps runDraft.reply.topic!
  narrow = true;
  assert.equal(runComposer.hidden, false, "topic reader keeps #run-composer visible for direct replies");
  const reBtn = {
    dataset: { re: "e0" },
    closest: (s) => s === ".re-btn[data-re]" ? reBtn : s === "#run-thread" ? runThread : null,
  };
  fireClick(reBtn, false);
  assert.equal(dismissed, 0, "clicking quote inside topic reader stays in panel without dismissing");
  assert.equal(runView.classList.contains("is-topic"), true);
  assert.equal(shared.topicReaderEntries.length, 5);
  assert.equal(runDraftState.reply?.entry, "e0");
  assert.equal(runDraftState.reply?.topic, "开关方案");
  assert.equal(runReDraft.hidden, false);

  // 5. Sending with that reply keeps optimistic .mine visible under topic filter AND live-syncs into #run-thread,
  // and replacing it with the confirmed server entry (same client_id, topic from Hub) stays visible in both.
  shared.pendingSays.push({ id: "", _k: "l9", client_id: "cid-1", role: "user", text: "追问历史", re: runDraftState.reply, topic: runDraftState.reply.topic, pending: true });
  shared.renderSuper();
  assert.deepEqual(visibleIds(), ["e1", "e2", "e3", "e4", "(pending)"], "optimistic bubble quoting historical e0 stays visible under single-topic filter");
  assert.match(runThread.innerHTML, /追问历史/, "topic reader live-syncs optimistic reply");

  // Simulate SSE confirmation frame removing pendingSays entry and inserting Hub-persisted e99.
  shared.pendingSays.length = 0;
  allEntries.push({ id: "e99", client_id: "cid-1", role: "user", text: "追问历史", re: { entry: "e0", who: "Duomu", text: "历史原问" }, topic: "开关方案", at: "2026-12-08T01:06:00Z" });
  shared.renderSuper();
  assert.deepEqual(visibleIds(), ["e1", "e2", "e3", "e4", "e99"], "confirmed server entry stays visible under single-topic filter after replacing optimistic bubble");
  assert.match(runThread.innerHTML, /data-id="e99"/, "topic reader replaces optimistic bubble with confirmed entry");
});
