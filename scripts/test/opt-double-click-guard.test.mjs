import { readAppSource } from "./app-source.cjs";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const i18nSource = ["i18n.js", "i18n-chat.js", "i18n-server.js"]
  .map((name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8"))
  .join("\n");
const historySlice = app.slice(app.indexOf("  function answersPending("), app.indexOf("  function clientPinSummary("));
const renderSlice = app.slice(app.indexOf("  function replyOptsIn("), app.indexOf("  function renderSuper(opts)"));
const composerStart = app.indexOf("  async function submitSuperSay(");
const composerEnd = app.indexOf('  $("#super-thread").addEventListener("click", onReplyOpt)');
const composerSlice = app.slice(composerStart, composerEnd);

function createComposerHarness({ apiImpl, sup, entries = [], historyWindow = false, lang } = {}) {
  const pendingSays = [];
  const dismissedLocal = new Set();
  const optSettledLocal = new Map();
  const toasts = [];
  const settled = [];
  const linked = [];
  let seq = 0;
  const storage = new Map();
  if (lang) storage.set("duomu.lang", JSON.stringify(lang));

  const ctx = vm.createContext({
    crypto: {
      getRandomValues: (arr) => {
        seq++;
        arr.fill(seq & 0xff);
        return arr;
      },
    },
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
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
  ctx.window = ctx;
  if (lang) vm.runInContext(i18nSource, ctx);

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

test("manual quoted exact option reply hitting 409 drops duplicate optimistic bubble and settles card", async () => {
  const card = { id: "e77840", role: "collie", text: "如何处理？", options: ["保持现状", "立即重构"] };
  const h = createComposerHarness({
    entries: [card],
    lang: "zh",
    apiImpl: async () => {
      const err = new Error("已经处理过了");
      err.status = 409;
      err.data = {
        error: "已经处理过了",
        decision: {
          id: "e77840",
          status: "done",
          answer: { choice: "保持现状", by: "你", at: "2026-12-23T12:25:00+08:00" },
        },
      };
      throw err;
    },
  });

  // Manual quoted send from composer has pick=false and answer=false, only re.entry + exact option text.
  const sent = await h.sendSuper("保持现状", { entry: "e77840", who: "Duomu", text: "如何处理？" }, "保持现状", null, {});
  assert.equal(sent.receipt.state, "conflict");
  assert.equal(h.pendingSays.length, 0, "manual quoted exact option 409 must not leave a failed optimistic bubble");
  assert.deepEqual(h.settled, ["e77840"]);
  assert.equal(h.activePending().length, 0);
  assert.ok(h.toasts.some(([msg, tone]) => msg === "已经处理过了" && tone === "attn"));
  const html = h.replyOptsIn([card])(card, 0);
  assert.doesNotMatch(html, /class="reply-opts\b/);
  assert.match(html, /data-settled-record="e77840"/);
});

test("409 conflict toast localizes cleanly in zh and en (including language switch)", async () => {
  const card = { id: "e77850", role: "collie", text: "Choose one", options: ["Keep", "Drop"] };
  const conflictApi = async () => {
    const err = new Error("已经处理过了");
    err.status = 409;
    err.data = {
      error: "已经处理过了",
      decision: {
        id: "e77850",
        status: "done",
        answer: { choice: "Keep", by: "you", at: "2026-12-23T12:25:00+08:00" },
      },
    };
    throw err;
  };

  // English mode directly from persisted preference
  const en = createComposerHarness({ entries: [card], lang: "en", apiImpl: conflictApi });
  await en.sendSuper("Keep", { entry: "e77850", who: "Duomu", text: "Choose one" }, "Keep", null, { pick: true });
  assert.equal(en.pendingSays.length, 0);
  assert.equal(en.toasts.length, 1);
  assert.equal(en.toasts[0][1], "attn");
  assert.equal(en.toasts[0][0], "Already resolved");
  assert.doesNotMatch(en.toasts[0][0], /[\u4e00-\u9fff]/, "English 409 toast must not contain Chinese text");

  // Live language switch zh -> en -> zh
  const live = createComposerHarness({ entries: [card], lang: "zh", apiImpl: conflictApi });
  await live.sendSuper("Keep", { entry: "e77850", who: "Duomu", text: "Choose one" }, "Keep", null, { pick: true });
  assert.equal(live.toasts.at(-1)[0], "已经处理过了");

  live.ctx.DuomuI18n.setLang("en");
  await live.sendSuper("Keep", { entry: "e77850", who: "Duomu", text: "Choose one" }, "Keep", null, {});
  assert.equal(live.toasts.at(-1)[0], "Already resolved");
  assert.doesNotMatch(live.toasts.at(-1)[0], /[\u4e00-\u9fff]/);
  assert.equal(live.pendingSays.length, 0);

  live.ctx.DuomuI18n.setLang("zh");
  assert.equal(live.ctx.DuomuI18n.localizeServerText("已经处理过了"), "已经处理过了");
});

test("ordinary non-decision quote hitting generic 409 without decision keeps failed receipt", async () => {
  const plainMsg = { id: "e77809", role: "collie", text: "普通消息，没有选项" };
  const h = createComposerHarness({
    entries: [plainMsg],
    lang: "zh",
    apiImpl: async () => {
      const err = new Error("普通冲突");
      err.status = 409;
      err.data = { error: "普通冲突" };
      throw err;
    },
  });

  const sent = await h.sendSuper("我补充一句", { entry: "e77809", who: "Duomu", text: plainMsg.text }, "我补充一句", null, {});
  assert.equal(sent.receipt.state, "failed");
  assert.equal(sent.receipt.retry, true);
  assert.equal(sent.receipt.reason, "普通冲突");
  assert.equal(h.pendingSays.length, 1, "ordinary non-decision 409 must keep the failed optimistic bubble");
  assert.equal(h.optSettledLocal.has("e77809"), false, "ordinary non-decision message must not be marked settled");
  assert.deepEqual(h.settled, []);

  // Even quoting an option card with an unrelated non-decision 409 (no decision payload and non-settled message)
  // must NOT falsely settle the open option card.
  const openCard = { id: "e77860", role: "collie", text: "待选卡", options: ["方案1", "方案2"] };
  const h2 = createComposerHarness({
    entries: [openCard],
    lang: "zh",
    apiImpl: async () => {
      const err = new Error("Duomu 正在切换或整理记忆，请稍后再试");
      err.status = 409;
      err.data = { error: "Duomu 正在切换或整理记忆，请稍后再试" };
      throw err;
    },
  });
  const sent2 = await h2.sendSuper("先问个背景问题", { entry: "e77860", who: "Duomu", text: openCard.text }, "先问个背景问题", null, {});
  assert.equal(sent2.receipt.state, "failed");
  assert.equal(sent2.receipt.retry, true);
  assert.equal(h2.pendingSays.length, 1);
  assert.equal(h2.optSettledLocal.has("e77860"), false);
});

test("terminal dialog conflict and auto-pick cancel/correct errors localize cleanly in en without Chinese leaks", async () => {
  const storage = new Map([["duomu.lang", JSON.stringify("en")]]);
  const toasts = [];
  const ctx = vm.createContext({
    console,
    Date,
    localStorage: {
      getItem: (k) => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
      removeItem: (k) => storage.delete(k),
    },
    toast: (msg, tone) => toasts.push([msg, tone]),
    renderSuper() {},
    sleep: async () => {},
  });
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInContext(i18nSource, ctx);

  // 1. Direct localizeServerText coverage for all terminal dialog conflict & auto-pick cancel/correct strings
  const serverCases = [
    "已经处理过了",
    "这条确认已经处理",
    "请从卡片上选择一项",
    "没有这个选项",
    "没有这个决策",
    "决策状态暂时读取失败，请稍后重试",
    "对话框已变化",
    "对话框已经变化",
    "对话框已经变化，请重新查看后再选",
    "请刷新对话框后再选",
    "这条命令需要你逐次确认",
    "选择结果未确认，请查看终端（pane exited）",
    "倒计时已结束或不存在",
    "没有可改选的自动选择",
  ];
  for (const raw of serverCases) {
    const en = ctx.DuomuI18n.localizeServerText(raw);
    assert.notEqual(en, raw, `expected English localization for ${raw}`);
    assert.doesNotMatch(en, /[\u4e00-\u9fff]/, `English localization leaked Chinese for ${raw}: ${en}`);
  }

  // 2. Real answerCard() (terminal dialog 409) & sendAutoPickCancel() (auto-pick cancel 409) in English
  const answerStart = app.indexOf("  async function answerCard(");
  const answerEnd = app.indexOf('  document.addEventListener("click", (e) => {', answerStart);
  const cancelStart = app.indexOf("  async function sendAutoPickCancel(");
  const cancelEnd = app.indexOf("  async function cancelAutoPick(", cancelStart);
  assert.ok(answerStart >= 0 && answerEnd > answerStart);
  assert.ok(cancelStart >= 0 && cancelEnd > cancelStart);

  ctx.t = (k, fb) => ctx.DuomuI18n.t(k) || fb;
  ctx.cancelledLocal = new Set();
  ctx.crossedNotified = new Set();

  let nextErr = null;
  ctx.api = async () => { throw nextErr; };
  const { answerCard, sendAutoPickCancel } = vm.runInContext(
    app.slice(answerStart, answerEnd) + "\n" + app.slice(cancelStart, cancelEnd) + "\n({ answerCard, sendAutoPickCancel })",
    ctx,
  );

  for (const raw of ["对话框已经变化，请重新查看后再选", "对话框已经变化", "请刷新对话框后再选", "这条命令需要你逐次确认", "内容没有显示完整，请在终端里确认"]) {
    nextErr = Object.assign(new Error(raw), { status: 409 });
    await answerCard("pane-1", "sig-1", "Yes", async () => {});
    const [msg, tone] = toasts.at(-1);
    assert.equal(tone, "attn");
    assert.doesNotMatch(msg, /[\u4e00-\u9fff]/, `answerCard 409 leaked Chinese for ${raw}: ${msg}`);
  }

  for (const raw of ["倒计时已结束或不存在", "已经处理过了"]) {
    nextErr = Object.assign(new Error(raw), { status: 409 });
    await sendAutoPickCancel("e-auto-1");
    const [msg, tone] = toasts.at(-1);
    assert.equal(tone, "attn");
    assert.doesNotMatch(msg, /[\u4e00-\u9fff]/, `sendAutoPickCancel 409 leaked Chinese for ${raw}: ${msg}`);
  }

  // Switch back to zh: original Chinese preserved
  ctx.DuomuI18n.setLang("zh");
  for (const raw of ["对话框已经变化，请重新查看后再选", "倒计时已结束或不存在", "已经处理过了"]) {
    assert.equal(ctx.DuomuI18n.localizeServerText(raw), raw);
  }
});
