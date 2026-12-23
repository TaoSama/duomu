import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const historySlice = app.slice(app.indexOf("  function answersPending("), app.indexOf("  function clientPinSummary("));
const renderSlice = app.slice(app.indexOf("  function replyOptsIn("), app.indexOf("  function renderSuper(opts)"));
const composerStart = app.indexOf("  async function submitSuperSay(");
const composerEnd = app.indexOf('  $("#super-thread").addEventListener("click", onReplyOpt)');
const composerSlice = app.slice(composerStart, composerEnd);

function createComposerHarness({ apiImpl, sup, entries = [], historyWindow = false } = {}) {
  const pendingSays = [];
  const dismissedLocal = new Set();
  const optSettledLocal = new Map();
  const toasts = [];
  const settled = [];
  const linked = [];
  let seq = 0;

  const ctx = vm.createContext({
    crypto: {
      getRandomValues: (arr) => {
        seq++;
        arr.fill(seq & 0xff);
        return arr;
      },
    },
    AbortSignal: { timeout: () => undefined },
    Date,
    console,
    CSS: { escape: (s) => String(s) },
    sup: sup || { hasPending: true, pending: entries.filter((e) => e.options?.length), pinned: [] },
    pendingSays,
    dismissedLocal,
    optSettledLocal,
    view: "collie",
    viewScroller: () => ({ scrollTop: 0, scrollHeight: 100, clientHeight: 100 }),
    superAtBottom: () => true,
    rememberSuperJumpBack() {},
    superRead: { skippedUnread: null, waterline: () => ({ firstUnread: "", unread: 0 }) },
    jumpSeq: 0,
    flashEntry: { id: "", until: 0 },
    readPlacement: 0,
    targetNow: () => ({}),
    target: null,
    modelNow: () => ({}),
    renderSide() {},
    renderSuper() {},
    markSuperRead() {},
    superDraft: () => ({}),
    setReply() {},
    toast: (msg, tone) => toasts.push([msg, tone]),
    esc: (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
    hhmm: () => "12:25",
    optCompose: {
      link: (id, scope) => linked.push([id, scope]),
      unlinkIfEntry() {},
      onCardSettled: (id) => settled.push(id),
      resetCollapsePad() {},
    },
    chatEntries: () => (historyWindow ? [...entries] : [...entries, ...pendingSays]),
    api: apiImpl,
  });
  ctx.globalThis = ctx;

  const api = vm.runInContext(
    historySlice + renderSlice + composerSlice +
      "({ answersPending, activePending, replyOptsIn, sendSuper, submitSuperSay, onReplyOpt, optBusy: typeof optBusy !== 'undefined' ? optBusy : null })",
    ctx,
  );
  return { ...api, ctx, pendingSays, dismissedLocal, optSettledLocal, toasts, settled, linked };
}

test("per-entry optBusy blocks second click across fresh DOM redraws and cross-surface containers", async () => {
  const posts = [];
  let releaseApi;
  const card = { id: "e77810", role: "collie", text: "怎么处理？", options: ["改脚本根治（推荐）", "暂不处理"] };
  const h = createComposerHarness({
    entries: [card],
    apiImpl: async (path, { body }) => {
      posts.push([path, body]);
      await new Promise((r) => { releaseApi = r; });
      return { entry: "e77811", text: body.text };
    },
  });

  // First DOM group in #super-thread
  const btn1 = { dataset: { opt: "改脚本根治（推荐）" }, disabled: false, closest: (s) => s.includes("reply-opts") ? grp1 : null };
  const grp1 = { dataset: { entry: "e77810" }, isConnected: true, querySelectorAll: () => [btn1] };

  // Simulated re-rendered / sibling DOM group (e.g. SSE redraw or #run-thread topic reader)
  const btn2 = { dataset: { opt: "改脚本根治（推荐）" }, disabled: false, closest: (s) => s.includes("reply-opts") ? grp2 : null };
  const grp2 = { dataset: { entry: "e77810" }, isConnected: true, querySelectorAll: () => [btn2] };

  const p1 = h.onReplyOpt({
    currentTarget: { id: "super-thread" },
    target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn1 : null },
  });

  // While request 1 is still in-flight, clicking a freshly redrawn or sibling DOM node must be blocked.
  const p2 = h.onReplyOpt({
    currentTarget: { id: "run-thread" },
    target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn2 : null },
  });

  // Clicking "自己写" while option pick is in-flight must also be blocked.
  const writeBtn = { dataset: { optWrite: "e77810" } };
  await h.onReplyOpt({
    currentTarget: { id: "super-thread" },
    preventDefault() {},
    target: { closest: (s) => s === "[data-opt-write]" ? writeBtn : null },
  });
  assert.deepEqual(h.linked, []);

  // replyOptsIn must render disabled + data-busy while optBusy holds e77810.
  assert.ok(h.optBusy && h.optBusy.has("e77810"), "optBusy should track in-flight entry id");
  h.ctx.optBusy = h.optBusy;
  const freshHTML = h.replyOptsIn([card])(card, 0);
  // While pendingSays has mine, entryPending is already false; verify disabled markup when forced open:
  const savedPending = h.pendingSays.splice(0, h.pendingSays.length);
  const busyHTML = h.replyOptsIn([card])(card, 0);
  assert.match(busyHTML, /data-entry="e77810"[^>]*data-busy="1"/);
  assert.match(busyHTML, /<button[^>]*class="reply-opt"[^>]*disabled/);
  h.pendingSays.push(...savedPending);

  await Promise.resolve();
  assert.equal(posts.length, 1, "only one /api/super/say request may fire while in-flight");

  releaseApi();
  await Promise.all([p1, p2]);
  assert.equal(posts.length, 1);
  assert.equal(h.pendingSays.length, 1);
  assert.equal(h.pendingSays[0].receipt.state, "queued");
  // Once settled (queued), a still-connected DOM group must NOT re-enable its buttons.
  assert.equal(btn1.disabled, true);
  assert.equal(freshHTML.includes('data-opt="'), false);
});

test("unknown receipt on network drop keeps option card optimistically settled and avoids duplicate buttons", async () => {
  const card = { id: "e77810", role: "collie", text: "怎么处理？", options: ["改脚本根治（推荐）", "暂不处理"] };
  const h = createComposerHarness({
    entries: [card],
    apiImpl: async () => {
      throw new Error("network timeout");
    },
  });

  const btn = { dataset: { opt: "改脚本根治（推荐）" }, disabled: false, closest: (s) => s.includes("reply-opts") ? grp : null };
  const grp = { dataset: { entry: "e77810" }, isConnected: true, querySelectorAll: () => [btn] };

  await h.onReplyOpt({
    currentTarget: { id: "super-thread" },
    target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn : null },
  });

  assert.equal(h.pendingSays.length, 1);
  assert.equal(h.pendingSays[0].receipt.state, "unknown");
  // Card must stay optimistically settled while unknown receipt is pending verification/retry.
  assert.equal(h.activePending().length, 0);
  const html = h.replyOptsIn([card, ...h.pendingSays])(card, 0);
  assert.doesNotMatch(html, /class="reply-opts\b/);
  assert.match(html, /data-settled-record="e77810"/);
  assert.equal(btn.disabled, true);
});

test("409 Conflict from backend drops duplicate optimistic bubble and marks card settled", async () => {
  const card = { id: "e77810", role: "collie", text: "怎么处理？", options: ["改脚本根治（推荐）", "暂不处理"] };
  const h = createComposerHarness({
    entries: [card],
    apiImpl: async () => {
      const err = new Error("已经处理过了");
      err.status = 409;
      err.data = {
        error: "已经处理过了",
        decision: {
          id: "e77810",
          status: "done",
          answer: { choice: "改脚本根治（推荐）", by: "你", at: "2026-12-23T12:25:00+08:00" },
        },
      };
      throw err;
    },
  });

  const btn = { dataset: { opt: "改脚本根治（推荐）" }, disabled: false, closest: (s) => s.includes("reply-opts") ? grp : null };
  const grp = { dataset: { entry: "e77810" }, isConnected: true, querySelectorAll: () => [btn] };

  await h.onReplyOpt({
    currentTarget: { id: "super-thread" },
    target: { closest: (s) => s === ".reply-opt[data-opt]" ? btn : null },
  });

  // Duplicate optimistic bubble must be removed (never left as a failed retryable bubble).
  assert.equal(h.pendingSays.length, 0);
  assert.deepEqual(h.settled, ["e77810"]);
  assert.equal(h.activePending().length, 0);
  assert.equal(btn.disabled, true);
  assert.ok(h.toasts.some(([msg, tone]) => msg.includes("已经处理过了") && tone === "attn"));
  const html = h.replyOptsIn([card])(card, 0);
  assert.doesNotMatch(html, /class="reply-opts\b/);
  assert.match(html, /data-settled-record="e77810"/);
});

test("historyWindow with deferred card still settles immediately via pendingSays and trims option whitespace", () => {
  const card = { id: "e500", role: "collie", text: "旧的钉住卡", options: ["  改脚本根治（推荐）  ", "跳过"] };
  const h = createComposerHarness({
    entries: [card],
    historyWindow: true,
    sup: { hasPending: true, pending: [], pinned: [{ id: "e500", deferred: true }] },
  });

  const mine = { id: "", role: "user", text: "改脚本根治（推荐）", at: "2026-12-23T12:25:00+08:00", pending: true, re: { entry: "e500" }, receipt: { state: "sending" } };
  h.pendingSays.push(mine);

  assert.equal(h.answersPending(mine, "e500", card.options), true);
  // Even though historyWindow omits pendingSays from allEntries, replyOptsIn must still settle e500.
  const html = h.replyOptsIn([card])(card, 0);
  assert.doesNotMatch(html, /class="reply-opts\b/);
  assert.match(html, /data-settled-record="e500"/);
});

test("managed pane #live ask card preserves busy lock across drawLive redraws", async () => {
  const paneStart = app.indexOf("  let lastLive = null;");
  const paneEnd = app.indexOf('  $("#kbd-toggle").addEventListener("click", () => {');
  assert.ok(paneStart >= 0 && paneEnd > paneStart);
  const listeners = new Map();
  const calls = [];
  let releaseAnswer;
  let currentCard = null;
  const makeCard = () => {
    const btn1 = { dataset: { label: "Yes" }, disabled: false, hasAttribute: () => false, closest: (s) => s === "button" ? btn1 : s === ".ask" ? card : null };
    const card = {
      dataset: { sig: "sig-1" },
      style: {},
      classList: { add() {} },
      querySelectorAll: () => [btn1],
      _btn: btn1,
    };
    return card;
  };
  const liveBox = {
    _html: "",
    hidden: true,
    set innerHTML(_v) { currentCard = makeCard(); },
    querySelector: (s) => (s === ".ask" ? currentCard : null),
    addEventListener: (type, fn) => listeners.set(type, fn),
  };
  const threadEl = { classList: { toggle() {} }, querySelector: () => null };
  const ctx = vm.createContext({
    console,
    current: "pane-1",
    view: "pane",
    showRaw: false,
    stream: { es: null },
    $: (s) => (s === "#live" ? liveBox : s === "#thread" ? threadEl : null),
    nearBottom: () => true,
    find: () => ({ title: "worker-1" }),
    title: () => "worker-1",
    esc: (s) => String(s),
    userText: (s) => String(s),
    stick() {},
    flashAsk() {},
    syncApprovalContexts() {},
    syncWorkerStep() {},
    approvalMarkHTML: () => "",
    approvalBlocksHTML: () => "",
    approvalContextHTML: () => "",
    approvalBoundaryHTML: () => "",
    approvalPreviewHTML: () => "",
    approvalChoicesHTML: () => '<div class="choices"><button data-label="Yes">Yes</button></div>',
    window: { duomuDeliveryReceipts: { status: () => "" } },
    toast() {},
    answerCard: async (pane, sig, choice) => {
      calls.push([pane, sig, choice]);
      await new Promise((r) => { releaseAnswer = r; });
    },
  });
  ctx.globalThis = ctx;
  const { drawLive } = vm.runInContext(app.slice(paneStart, paneEnd) + "({ drawLive })", ctx);

  drawLive({ status: "blocked", approval: { question: "Run?", choices: [{ label: "Yes" }] }, approval_sig: "sig-1" });
  const click = listeners.get("click");
  assert.ok(click && currentCard);

  const p1 = click({ target: currentCard._btn });
  assert.equal(currentCard.dataset.busy, "1");
  assert.equal(currentCard._btn.disabled, true);

  // SSE redraw replaces DOM while answerCard is still in-flight.
  drawLive({ status: "blocked", approval: { question: "Run? (updated)", choices: [{ label: "Yes" }] }, approval_sig: "sig-1" });
  assert.equal(currentCard.dataset.busy, "1", "redrawn card must keep busy lock");
  assert.equal(currentCard._btn.disabled, true, "redrawn button must remain disabled");

  // Second click on the redrawn button must be blocked.
  const p2 = click({ target: currentCard._btn });
  assert.equal(calls.length, 1);

  releaseAnswer();
  await Promise.all([p1, p2]);
  assert.equal(calls.length, 1);
  assert.equal(currentCard.dataset.busy, undefined);
  assert.equal(currentCard._btn.disabled, false);
});
