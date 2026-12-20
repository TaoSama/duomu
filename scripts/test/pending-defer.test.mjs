import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeHistoryHarness({ pending = [], pinned = [], entries = [], apiHandler } = {}) {
  const dom = new Map();
  const makeEl = (id) => {
    const classes = new Set();
    const attrs = new Map();
    return {
      id,
      hidden: true,
      innerHTML: "",
      textContent: "",
      dataset: {},
      classList: {
        toggle: (cls, force) => (force === undefined ? (classes.has(cls) ? (classes.delete(cls), false) : (classes.add(cls), true)) : (force ? (classes.add(cls), true) : (classes.delete(cls), false))),
        remove: (...cls) => cls.forEach((c) => classes.delete(c)),
        contains: (cls) => classes.has(cls),
      },
      setAttribute: (k, v) => attrs.set(k, String(v)),
      getAttribute: (k) => attrs.get(k),
      addEventListener() {},
      querySelector() { return null; },
    };
  };
  for (const id of [
    "#pending-wrap", "#pending-bar", "#pending-list",
    "#clear-pending-sheet", "#clear-pending-body", "#clear-pending-confirm",
    "#super-thread", "#super-jump", "#super-unread-count", "#router-model", "#router-apply",
  ]) {
    dom.set(id, makeEl(id));
  }
  const toasts = [];
  const apiCalls = [];
  const autoPickCancelled = [];
  let renderSideCount = 0;
  let renderSuperCount = 0;
  const shared = {
    $: (id) => dom.get(id) || null,
    $$: () => [],
    sup: { hasPending: true, livePending: true, pending: [...pending], pinned: [...pinned], inbox_pending: [], entries: [...entries], workers: [] },
    state: { agents: [] },
    pinnedLocal: new Map(),
    view: "collie",
    superRead: { unread: 0, stage: () => "bottom" },
    readingHistory: false,
    KIND_LABEL: { claude: "Claude", codex: "Codex" },
    title: (a) => a.topic || a.name,
    machineName: (m) => m || "",
    esc: (s) => String(s ?? "").replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;"),
    sepTime: (at) => String(at || ""),
    plainLine: (s) => String(s || "").trim(),
    chatEntries: () => shared.sup.entries,
    superDraft: () => ({ reply: null }),
    setReply() {},
    renderSide: () => { renderSideCount++; },
    renderSuper: () => { renderSuperCount++; },
    markAutoPickCancelledLocal: (id) => { autoPickCancelled.push(id); },
    toast: (msg, kind, opts) => { toasts.push({ msg, kind, opts }); },
    api: async (url, opts) => {
      apiCalls.push({ url, body: opts?.body });
      if (apiHandler) return apiHandler(url, opts?.body);
      return { ok: true, deferred: !!opts?.body?.deferred, pinned: !!opts?.body?.deferred, restored: !opts?.body?.deferred };
    },
  };
  let exportsObj = null;
  const sandbox = {
    console,
    Date,
    Set,
    Map,
    Array,
    Object,
    JSON,
    Math,
    CSS: { escape: (s) => String(s) },
    setTimeout,
    clearTimeout,
    document: { documentElement: { dataset: {} }, addEventListener() {} },
    duomuIcons: { svg: (name) => `<svg data-ico="${name}"></svg>` },
    duomuThreads: { group: () => ({ threads: new Map(), member: new Map(), folded: new Set() }) },
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        exportsObj = gen.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exportsObj));
        gen.next();
      },
    },
  };
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-main-chat-history.js"), sandbox);
  return {
    shared,
    dom,
    toasts,
    apiCalls,
    autoPickCancelled,
    counts: () => ({ renderSideCount, renderSuperCount }),
  };
}

function makeRenderHarness({ pending = [], pinned = [], entries = [] } = {}) {
  const history = makeHistoryHarness({ pending, pinned, entries });
  const shared = history.shared;
  shared.hhmm = () => "14:20";
  shared.fullTime = () => "2026-06-01 14:20";
  shared.md = (t) => `<p>${shared.esc(t)}</p>`;
  shared.imagesIn = () => "";
  shared.userText = (t) => shared.esc(t);
  shared.ico = (name) => `<i data-ico="${name}"></i>`;
  shared.IMG_EXT = /\.(png|jpg)$/i;
  shared.store = { get: () => true, set() {} };
  shared.isMobileDevice = () => false;
  shared.runMore = () => "";
  shared.receiptHTML = () => "";

  const sandbox = {
    console,
    Date,
    Set,
    Map,
    Array,
    Object,
    JSON,
    Math,
    CSS: { escape: (s) => String(s) },
    setTimeout,
    clearTimeout,
    addEventListener() {},
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    document: {
      documentElement: { dataset: { theme: "light" } },
      fonts: { ready: Promise.resolve() },
      addEventListener() {},
      querySelector() { return null; },
    },
    window: {},
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        const exp = gen.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exp));
        gen.next();
      },
    },
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);

  // Extract talkHTML from app-file-feedback-message-actions.js via registering it cleanly?
  // Register app-main-chat-render.js requires #crew; provide minimal stub.
  const crewStub = { addEventListener() {}, closest: () => ({ hidden: true }), toggleAttribute() {}, clientWidth: 0, scrollWidth: 0, scrollLeft: 0 };
  const threadStub = { addEventListener() {}, parentElement: { addEventListener() {} } };
  const origQ = shared.$;
  shared.$ = (sel) => {
    if (sel === "#crew") return crewStub;
    if (sel === "#super-thread") return threadStub;
    return origQ(sel);
  };
  shared.mainChatScroll = { start() {}, addFrameListener() {} };

  // Also grab replyOptsIn directly from app-main-chat-render.js for direct invocation.
  const renderSrc = readWeb("app-main-chat-render.js");
  const start = renderSrc.indexOf("  function replyOptsIn(");
  const end = renderSrc.indexOf("  function renderSuper(");
  assert.ok(start > 0 && end > start, "replyOptsIn bounds found");
  const replyOptsIn = vm.runInContext(`(function(shared){ ${renderSrc.slice(start, end)}; return replyOptsIn; })`, sandbox)(shared);

  // Grab talkHTML from app-file-feedback-message-actions.js
  const actionsSrc = readWeb("app-file-feedback-message-actions.js");
  const tStart = actionsSrc.indexOf("  const ICON_COPY =");
  const tEnd = actionsSrc.indexOf("  async function copyText(");
  assert.ok(tStart > 0 && tEnd > tStart, "talkHTML bounds found");
  const talkHTML = vm.runInContext(`(function(shared){ ${actionsSrc.slice(tStart, tEnd)}; return talkHTML; })`, sandbox)(shared);

  // Load topics.js to test non-main topic reader rendering parity.
  vm.runInContext(readWeb("topics.js"), sandbox);
  const topicEntriesHTML = sandbox.window.duomuTopics.topicEntriesHTML;

  return { history, shared, replyOptsIn, talkHTML, topicEntriesHTML };
}

test("replyOptsIn renders 钉住待看 on pending opt, check, and require_choice cards, and preserves clickable options when deferred", () => {
  const eOpt = { id: "e1", role: "collie", text: "请选择方案", options: ["方案 A", "方案 B"], at: "2026-06-01T14:20:00Z" };
  const eCheck = { id: "e2", role: "collie", text: "请核对清单", check: true, at: "2026-06-01T14:21:00Z" };
  const eLeader = { id: "e3", role: "collie", tone: "leader-decision", text: "必选决策", options: ["继续", "停止"], at: "2026-06-01T14:22:00Z" };
  const entries = [eOpt, eCheck, eLeader];

  const h = makeRenderHarness({
    entries,
    pending: [
      { id: "e1", summary: "请选择方案", options: eOpt.options, at: eOpt.at },
      { id: "e2", summary: "请核对清单", check: true, at: eCheck.at },
      { id: "e3", summary: "必选决策", options: eLeader.options, require_choice: true, at: eLeader.at },
    ],
    pinned: [],
  });

  let replyOpts = h.replyOptsIn(entries);
  const optHtml = replyOpts(eOpt, 0);
  assert.match(optHtml, /class="reply-dismiss"/);
  assert.match(optHtml, /class="reply-defer"[^>]*data-reply-defer="e1"/);
  assert.match(optHtml, /钉住待看/);

  const checkHtml = replyOpts(eCheck, 1);
  assert.match(checkHtml, /class="reply-ack"/);
  assert.match(checkHtml, /class="reply-dismiss"/);
  assert.match(checkHtml, /class="reply-defer"[^>]*data-reply-defer="e2"/);

  const leaderHtml = replyOpts(eLeader, 2);
  assert.doesNotMatch(leaderHtml, /class="reply-dismiss"/, "require_choice hides dismiss");
  assert.match(leaderHtml, /class="reply-defer"[^>]*data-reply-defer="e3"/, "require_choice still allows defer-to-pin");

  // Move e1 into deferred pinned (removed from pending, added to pinned with deferred=true).
  h.shared.sup.pending = h.shared.sup.pending.filter((p) => p.id !== "e1");
  h.shared.sup.pinned = [{ id: "e1", role: "collie", summary: "请选择方案", deferred: true, options: eOpt.options, at: eOpt.at }];
  h.shared.autoPickModel = () => ({ state: "scheduled", id: "e1", choice: "方案 A", remainingMs: 60000 });
  h.shared.autoPickCountdownHTML = () => '<div class="auto-line">countdown</div>';

  replyOpts = h.replyOptsIn(entries);
  const deferredOptHtml = replyOpts(eOpt, 0);
  assert.match(deferredOptHtml, /data-opt="方案 A"/, "preserves clickable option A");
  assert.match(deferredOptHtml, /data-opt="方案 B"/, "preserves clickable option B");
  assert.match(deferredOptHtml, /data-opt-write="e1"/, "preserves write-own button");
  assert.match(deferredOptHtml, /class="reply-defer is-on"[^>]*aria-pressed="true"/, "marks defer button active");
  assert.match(deferredOptHtml, /已钉住待看/);
  assert.doesNotMatch(deferredOptHtml, /class="auto-line"/, "hides countdown when deferred");

  // Card badge and non-main topicEntriesHTML both carry deferred pin indicator.
  const cardHtml = h.talkHTML(eOpt, { pinned: true, deferred: true, opts: deferredOptHtml });
  assert.match(cardHtml, /class="pin-ind is-deferred-pin"/);
  assert.match(cardHtml, /已钉住待看 · 免提醒/);

  const topicHtml = h.topicEntriesHTML([eOpt], {
    esc: h.shared.esc,
    hhmm: h.shared.hhmm,
    quoteLine: () => "",
    talkHTML: h.talkHTML,
    pinIds: new Set(["e1"]),
    deferredIds: new Set(["e1"]),
    replyOpts,
    workerLinks: () => [],
    allEntries: entries,
  });
  assert.match(topicHtml, /class="pin-ind is-deferred-pin"/, "topic reader shows deferred pin badge");
  assert.match(topicHtml, /data-opt="方案 A"/, "topic reader preserves clickable options");
});

test("deferPending updates pending/pinned optimistically, handles AutoPick cancellation, unpins back to pending, and rolls back on failure", async () => {
  const e1 = { id: "e1", role: "collie", text: "方案评审稿", options: ["方案 A", "方案 B"], at: "10:00" };
  let failNext = false;
  const h = makeHistoryHarness({
    entries: [e1],
    pending: [{ id: "e1", summary: "方案评审稿", options: e1.options, at: "10:00" }],
    pinned: [],
    apiHandler: async (url, body) => {
      if (failNext) throw new Error("network boom");
      if (url === "/api/super/defer-pending" && body.deferred) {
        return { ok: true, deferred: true, pinned: true, auto_pick_cancelled: true };
      }
      return { ok: true, deferred: false, pinned: false, restored: true };
    },
  });

  const ok = await h.shared.deferPending("e1", true);
  assert.equal(ok, true);
  assert.equal(h.apiCalls.at(-1).url, "/api/super/defer-pending");
  assert.deepEqual({ ...h.apiCalls.at(-1).body }, { id: "e1", deferred: true });
  assert.equal(h.shared.activePending().length, 0, "removed from activePending");
  assert.equal(h.shared.activePinned().length, 1, "added to activePinned");
  assert.equal(h.shared.activePinned()[0].deferred, true);
  assert.deepEqual(h.autoPickCancelled, ["e1"], "marks local AutoPick cancelled");
  assert.match(h.toasts.at(-1).msg, /倒计时代选已取消/);
  assert.equal(typeof h.toasts.at(-1).opts?.action?.onClick, "function");

  // Unpinning a deferred item via togglePin(id, false) routes through /api/super/defer-pending {deferred:false}.
  await h.shared.togglePin("e1", false);
  assert.equal(h.apiCalls.at(-1).url, "/api/super/defer-pending");
  assert.deepEqual({ ...h.apiCalls.at(-1).body }, { id: "e1", deferred: false });
  assert.equal(h.shared.activePending().length, 1, "restored back to activePending");
  assert.equal(h.shared.activePinned().length, 0, "removed from activePinned");
  assert.match(h.toasts.at(-1).msg, /恢复回待你确认/);

  // Rollback on API failure.
  failNext = true;
  const failed = await h.shared.deferPending("e1", true);
  assert.equal(failed, false);
  assert.equal(h.shared.activePending().length, 1, "rollback restores activePending");
  assert.equal(h.shared.activePinned().length, 0, "rollback removes optimistic pin");
  assert.equal(h.toasts.at(-1).kind, "attn");
});

test("renderPendingBar shows quick-pin in pending list, separates deferred vs normal pins, and switches to calm pin-only when pending is empty", () => {
  const h = makeHistoryHarness({
    pending: [
      { id: "e1", summary: "压测方案阈值确认", options: ["按默认执行", "降档"], at: "17:45" },
    ],
    pinned: [
      { id: "e2", role: "collie", summary: "离线缓存架构对比稿", deferred: true, options: ["A", "B", "C"], at: "14:20" },
      { id: "e3", role: "user", summary: "本周发版窗口在周二周四", at: "上周" },
    ],
  });

  h.shared.pendingOpen = true;
  h.shared.renderPendingBar();

  const wrap = h.dom.get("#pending-wrap");
  const bar = h.dom.get("#pending-bar");
  const list = h.dom.get("#pending-list");
  assert.equal(wrap.hidden, false);
  assert.equal(wrap.classList.contains("pin-only"), false);
  assert.match(bar.innerHTML, /data-clear-all/, "clear-all shown while pending exists");
  assert.match(list.innerHTML, /data-defer-pending="e1"/, "pending row has quick-pin button");
  assert.match(list.innerHTML, /免提醒 · 点条目回原消息拍板/, "pinned section shows muted hint");
  assert.match(list.innerHTML, /class="pending-tag is-opt">3 个选项</, "deferred pin shows option count tag");
  assert.match(list.innerHTML, /class="pending-tag">普通钉住</, "normal pin clearly distinguished");

  // Defer the last pending item: bar switches to calm pin-only without clear-all.
  h.shared.sup.pending = [];
  h.shared.sup.pinned.unshift({ id: "e1", role: "collie", summary: "压测方案阈值确认", deferred: true, options: ["按默认执行", "降档"], at: "17:45" });
  h.shared.pendingOpen = false;
  h.shared.renderPendingBar();
  assert.equal(wrap.classList.contains("pin-only"), true, "calm pin-only mode when only pinned remain");
  assert.doesNotMatch(bar.innerHTML, /data-clear-all/, "clear-all hidden on pin-only bar");
});

test("pending-defer CSS follows design tokens, desktop 32px sizing, and restricts 44px touch sizing to mobile/coarse media queries", () => {
  const msgCss = readWeb("app-messages.css");
  const compCss = readWeb("app-composer.css");
  const readerCss = readWeb("app-reader.css");
  const renderJs = readWeb("app-main-chat-render.js");
  assert.match(msgCss, /\.reply-defer\s*\{[\s\S]*?min-block-size:\s*32px;/);
  assert.match(msgCss, /@media\s*\(pointer:\s*coarse\)[\s\S]*?\.reply-dismiss,\s*\.reply-defer\s*\{\s*min-block-size:\s*44px;/);
  assert.match(compCss, /\.pending-tag\.is-opt\s*\{[\s\S]*?var\(--pin-accent\)/);
  assert.match(compCss, /\.pending-item\s+\.pending-x,\s*\.pending-item\s+\.pending-act\s*\{[\s\S]*?width:\s*32px;\s*height:\s*32px;/);
  assert.match(compCss, /@media\s*\(pointer:\s*coarse\)[\s\S]*?\.pending-item\s*\{\s*min-height:\s*44px;\s*\}[\s\S]*?\.pending-item\s+\.pending-x,\s*\.pending-item\s+\.pending-act\s*\{\s*width:\s*44px;\s*height:\s*44px;\s*margin-right:\s*0;\s*\}/);
  assert.match(compCss, /@media\s*\(max-width:\s*760px\)[\s\S]*?\.pending-item\s*\{\s*min-height:\s*44px;\s*\}[\s\S]*?\.pending-item\s+\.pending-x,\s*\.pending-item\s+\.pending-act\s*\{\s*width:\s*44px;\s*height:\s*44px;\s*margin-right:\s*0;\s*\}/);
  assert.match(readerCss, /\.toast-act\s*\{[\s\S]*?min-width:\s*32px;\s*min-height:\s*32px;/);
  assert.match(readerCss, /@media\s*\(max-width:\s*760px\)[\s\S]*?\.toast-act\s*\{[\s\S]*?min-width:\s*44px;\s*min-height:\s*44px;/);
  assert.doesNotMatch(renderJs, /<path class="pin-body"/, "no duplicated inline pin SVG in app-main-chat-render.js");
});

test("toast positioning lifts above open pending popover and deduplicates repeated defer toasts by key", () => {
  const pickersJs = readWeb("app-pickers.js");
  const historyJs = readWeb("app-main-chat-history.js");
  assert.match(pickersJs, /#pending-list:not\(\[hidden\]\)/, "syncToastPos accounts for open #pending-list");
  assert.match(pickersJs, /dataset\.toastKey/, "toast deduplicates by key");
  assert.match(historyJs, /key:\s*"defer-pending"/, "deferPending toasts share dedup key");
  assert.match(historyJs, /syncToastPos/, "renderPendingBar repositions live toasts when popover toggles");
});

test("managed and external pane ask cards support defer-to-pin, match pane+sig, and link from pinned popover", async () => {
  const asksJs = readWeb("app-main-chat-asks.js");
  const paneJs = readWeb("app-pane-thread-render.js");
  assert.match(asksJs, /data-defer-ask=/, "superAskHTML renders 钉住待看 button");
  assert.match(paneJs, /data-defer-ask=/, "pane view askHTML renders 钉住待看 button");
  assert.match(paneJs, /is-deferred-pin/, "pane view askHTML renders deferred pin badge");
  assert.match(paneJs, /isAskDeferred\(pane,\s*sig\s*\|\|\s*""\)/, "pane view checks pane + sig");

  const h = makeHistoryHarness({
    pending: [],
    pinned: [
      { id: "pane:w9:p1", pane: "w9:p1", sig: "sig-new", role: "pane", summary: "worker-a：允许运行脚本？", deferred: true, options: ["允许", "拒绝"], at: "14:25" },
    ],
  });
  assert.equal(h.shared.isAskDeferred("w9:p1", "sig-new"), true, "matches current sig");
  assert.equal(h.shared.isAskDeferred("w9:p1", "sig-old"), false, "rejects mismatched old sig");
  const staleRes = await h.shared.deferAsk("w9:p1", "sig-old", false);
  assert.equal(staleRes, false, "stale un-defer must not touch current pin");
  assert.equal(h.apiCalls.length, 0, "stale un-defer skips API mutation");

  // Stale global snapshot ask_sig must NOT block deferring a newly rendered card with an explicit sig.
  const hFresh = makeHistoryHarness({ pending: [], pinned: [] });
  hFresh.shared.state = {
    agents: [{ pane_id: "w3:p1", status: "blocked", ask_sig: "previous-approval", name: "worker-orders" }],
  };
  const okFresh = await hFresh.shared.deferAsk("w3:p1", "demo-run-orders-tests", true, {
    summary: "worker-orders：运行订单测试？",
    choices: ["允许一次", "取消"],
  });
  assert.equal(okFresh, true, "deferAsk with explicit fresh card sig succeeds despite stale snapshot ask_sig");
  assert.equal(hFresh.apiCalls.length, 1, "deferAsk sends API request for explicit card sig");
  assert.equal(hFresh.apiCalls[0].url, "/api/super/defer-pending");
  assert.equal(hFresh.apiCalls[0].body.sig, "demo-run-orders-tests");
  assert.equal(hFresh.apiCalls[0].body.deferred, true);

  h.shared.pendingOpen = true;
  h.shared.renderPendingBar();
  const bar = h.dom.get("#pending-bar");
  assert.match(bar.innerHTML, /href="#\/p\/w9%3Ap1"/, "single deferred pane pin links to pane route");
  assert.match(bar.innerHTML, /data-unpin="pane:w9:p1"/);
});

test("demo.js cleans both deferredAsks and mutedAsks on un-defer and approval settlement", () => {
  const demoSrc = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  assert.doesNotMatch(demoSrc, /deferredAsks\.delete\(targetPane\)\s*\|\|\s*mutedAsks\.delete\(targetPane\)/, "must not short-circuit mutedAsks.delete");
  assert.match(demoSrc, /async function answerApproval\(id\)\s*\{[\s\S]*?deferredAsks\.delete\(id\);[\s\S]*?mutedAsks\.delete\(id\);/);
  assert.match(demoSrc, /const active = approvals\[pane\];\s*if \(!active\) continue;/);
});

test("app-opt-compose keeps deferred-pinned cards live when reconciling pending snapshots", () => {
  const src = readWeb("app-opt-compose.js");
  assert.match(src, /liveActionableIdSet/);
  assert.match(src, /p\.deferred/);
  assert.match(src, /\.reply-defer/);
});
