import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const webDir = path.resolve(import.meta.dirname, "../../web");

function loadDeliveryReceipts() {
  const ctx = {
    window: {},
    globalThis: {},
    duomuIcons: { svg: (name) => `<svg data-icon="${name}"></svg>` },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(fs.readFileSync(path.join(webDir, "delivery-receipts.js"), "utf8"), ctx);
  return ctx.duomuDeliveryReceipts;
}

function makeDialog() {
  const h3 = { innerHTML: "" };
  const body = { innerHTML: "" };
  const foot = { innerHTML: "" };
  return {
    open: false,
    dataset: {},
    showModal() { this.open = true; },
    close() { this.open = false; },
    addEventListener() {},
    querySelector(sel) {
      if (sel === "h3") return h3;
      if (sel === ".sheet-body") return body;
      if (sel === ".sheet-foot") return foot;
      return null;
    },
    h3, body, foot,
  };
}

const esc = (s) => String(s ?? "")
  .replace(/&/g, "&amp;")
  .replace(/</g, "&lt;")
  .replace(/>/g, "&gt;")
  .replace(/"/g, "&quot;");

test("stale summary receipt falls back to remaining actionable failed_item and binds trigger_id", () => {
  const receipts = loadDeliveryReceipts();
  const entry = {
    id: "e10",
    role: "event",
    tone: "error",
    at: "2026-12-08T10:00:00Z",
    trigger_id: "t3",
    text: "没能把消息送进 worker-1 的终端（共 2 条）",
    receipt: {
      trigger_id: "t3",
      entry_id: "e3",
      state: "in_session",
      target: "worker-1",
      machine_name: "hub",
      pane_id: "wA:p1",
      retry: false,
      confirmed: "2026-12-08T10:01:00Z",
    },
    failed_items: [
      {
        entry_id: "e1",
        trigger_id: "t1",
        preview: "较早失败消息",
        reason: "终端里没看到这条消息",
        receipt: {
          trigger_id: "t1",
          entry_id: "e1",
          state: "unknown",
          target: "worker-1",
          machine_name: "hub",
          pane_id: "wA:p1",
          reason: "终端里没看到这条消息",
          retry: true,
          started: "2026-12-08T10:00:00Z",
          finished: "2026-12-08T10:00:15Z",
        },
      },
      {
        entry_id: "e3",
        trigger_id: "t3",
        preview: "最新消息",
        receipt: {
          trigger_id: "t3",
          entry_id: "e3",
          state: "in_session",
          target: "worker-1",
          machine_name: "hub",
          pane_id: "wA:p1",
          retry: false,
        },
      },
    ],
  };

  const lineHtml = receipts.line(entry, esc, () => "10:00", "#/p/wA%3Ap1", false);
  assert.match(lineHtml, /不确定送进去没有/, "summary line must not show 已送进会话 when t1 is still unknown");
  assert.match(lineHtml, /data-receipt-action="detail"/);

  const dialog = makeDialog();
  receipts.detail(dialog, entry, esc, () => "10:00:15", "#/p/wA%3Ap1", false);
  assert.match(dialog.foot.innerHTML, /data-receipt-action="resend"/);
  assert.match(dialog.foot.innerHTML, /data-receipt-id="e10"/);
  assert.match(dialog.foot.innerHTML, /data-receipt-trigger="t1"/);
});

test("multi-item failure summary detail renders per-item resend buttons bound to explicit trigger_id", () => {
  const receipts = loadDeliveryReceipts();
  const entry = {
    id: "e10",
    role: "event",
    tone: "error",
    at: "2026-12-08T10:00:00Z",
    trigger_id: "t3",
    text: "没能把消息送进 worker-1 的终端（共 2 条）",
    receipt: {
      trigger_id: "t3",
      entry_id: "e3",
      state: "unknown",
      target: "worker-1",
      machine_name: "hub",
      pane_id: "wA:p1",
      reason: "终端里没看到这条消息",
      retry: true,
      started: "2026-12-08T10:00:10Z",
      finished: "2026-12-08T10:00:25Z",
    },
    failed_items: [
      {
        entry_id: "e1",
        trigger_id: "t1",
        preview: "较早失败消息",
        receipt: { trigger_id: "t1", state: "unknown", retry: true },
      },
      {
        entry_id: "e3",
        trigger_id: "t3",
        preview: "最新失败消息",
        receipt: { trigger_id: "t3", state: "unknown", retry: true },
      },
    ],
  };

  const dialog = makeDialog();
  receipts.detail(dialog, entry, esc, () => "10:00:25", "#/p/wA%3Ap1", false);
  assert.match(dialog.body.innerHTML, /class="receipt-failed-items"/);
  assert.match(dialog.body.innerHTML, /data-receipt-action="resend" data-receipt-id="e10" data-receipt-trigger="t1"/);
  assert.match(dialog.body.innerHTML, /data-receipt-action="resend" data-receipt-id="e10" data-receipt-trigger="t3"/);
  assert.match(dialog.foot.innerHTML, /data-receipt-trigger="t3"/);
});

test("app-main-chat-receipts forwards data-receipt-trigger as trigger_id in POST /api/super/receipts", async () => {
  const makeEl = () => {
    const handlers = new Map();
    return {
      open: true,
      dataset: {},
      close() { this.open = false; },
      addEventListener(type, fn) { handlers.set(type, [...(handlers.get(type) || []), fn]); },
      handlers,
    };
  };
  const threadEl = makeEl();
  const bannerEl = makeEl();
  const dialogEl = makeEl();
  const draftBtn = { addEventListener() {} };
  const apiCalls = [];
  const summaryEntry = {
    id: "e10",
    trigger_id: "t3",
    receipt: { state: "unknown", retry: true, trigger_id: "t3" },
    failed_items: [
      { entry_id: "e1", trigger_id: "t1", receipt: { state: "unknown", retry: true, trigger_id: "t1" } },
      { entry_id: "e3", trigger_id: "t3", receipt: { state: "unknown", retry: true, trigger_id: "t3" } },
    ],
  };

  let registered = null;
  const ctx = {
    window: {},
    globalThis: {},
    document: { addEventListener() {} },
    location: { hash: "" },
    duomuDeliveryReceipts: loadDeliveryReceipts(),
    duomuApp: { register(gen) { registered = gen; } },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(fs.readFileSync(path.join(webDir, "app-main-chat-receipts.js"), "utf8"), ctx);

  const shared = {
    $(sel) {
      if (sel === "#super-thread") return threadEl;
      if (sel === "#receipt-banner") return bannerEl;
      if (sel === "#receipt-dialog") return dialogEl;
      return draftBtn;
    },
    sup: { quiet_chat: false, offline_receipts: [] },
    ROUTER: "collie",
    chatEntries: () => [summaryEntry],
    esc,
    hhmm: () => "10:00",
    paneOf: () => "wA:p1",
    find: () => ({ pane_id: "wA:p1" }),
    routerHist: () => null,
    workerHist: () => null,
    api: async (url, opts) => {
      apiCalls.push({ url, body: opts.body });
      return { receipts: [{ entry_id: "e1", trigger_id: "t9", state: "sending" }] };
    },
    updateHistoricalEntries() {},
    receiptAttemptIsNewer: () => true,
    renderSuper() {},
    toast(msg) { throw new Error("unexpected toast: " + msg); },
  };
  const iter = registered(shared);
  iter.next();
  iter.next();

  const btn = {
    disabled: false,
    dataset: { receiptAction: "resend", receiptId: "e10", receiptTrigger: "t1" },
    closest(sel) { return sel === "[data-receipt-action]" ? btn : null; },
  };
  const clickHandlers = dialogEl.handlers.get("click") || [];
  // Dispatch to dialog's click listener for onReceiptAction.
  for (const fn of clickHandlers) {
    await fn({ target: btn });
  }

  assert.equal(apiCalls.length, 1);
  assert.equal(apiCalls[0].url, "/api/super/receipts");
  assert.deepEqual(JSON.parse(JSON.stringify(apiCalls[0].body)), { action: "resend", ids: ["e10"], trigger_id: "t1" });
});

function loadHistoryAndReceiptsHarness(initialEntries, detached) {
  const receipts = loadDeliveryReceipts();
  const dialog = makeDialog();
  const sup = { entries: [], quiet_chat: false, offline_receipts: [] };
  const regs = [];
  const ctx = {
    window: {},
    globalThis: {},
    document: { addEventListener() {} },
    location: { hash: "" },
    duomuDeliveryReceipts: receipts,
    duomuChatUnread: { atOrAfter: () => false },
    duomuApp: { register(gen) { regs.push(gen); } },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(fs.readFileSync(path.join(webDir, "app-main-chat-pagination.js"), "utf8"), ctx);
  vm.runInNewContext(fs.readFileSync(path.join(webDir, "app-main-chat-receipts.js"), "utf8"), ctx);

  const noopEl = { addEventListener() {} };
  const shared = {
    $(sel) { return sel === "#receipt-dialog" ? dialog : noopEl; },
    sup,
    pendingSays: [],
    view: "collie",
    readPlacement: "live",
    ROUTER: "collie",
    esc,
    hhmm: () => "10:00",
    paneOf: () => "wA:p1",
    find: () => ({ pane_id: "wA:p1" }),
    routerHist: () => null,
    workerHist: () => null,
    renderSuper() {},
  };
  const iters = [];
  for (const gen of regs) {
    const iter = gen(shared);
    const desc = Object.getOwnPropertyDescriptors(iter.next().value);
    Object.defineProperties(shared, desc);
    iters.push(iter);
  }
  for (const iter of iters) iter.next();
  if (detached) {
    shared.api = async () => ({ entries: initialEntries, more: false, newer: true, before: "e1", after: "e10" });
    return { exports: shared, shared, sup, dialog, receipts, init: () => shared.loadAround(initialEntries[0].id, () => true) };
  }
  shared.older = initialEntries;
  return { exports: shared, shared, sup, dialog, receipts, init: async () => {} };
}

test("historical summary updates via late_summaries, refreshes open detail, and closes when retired", async () => {
  const histSummary = {
    id: "e10",
    role: "event",
    tone: "error",
    at: "2026-12-08T10:00:00Z",
    trigger_id: "t902",
    text: "没能把消息送进 worker-1 的终端（共 2 条）\n- #t901「首条」\n- #t902「次条」",
    receipt: { trigger_id: "t902", entry_id: "e902", state: "unknown", target: "worker-1", pane_id: "wA:p1", retry: true },
    failed_items: [
      { entry_id: "e901", trigger_id: "t901", preview: "首条", receipt: { trigger_id: "t901", state: "unknown", retry: true } },
      { entry_id: "e902", trigger_id: "t902", preview: "次条", receipt: { trigger_id: "t902", state: "unknown", retry: true } },
    ],
  };
  const h = loadHistoryAndReceiptsHarness([histSummary], false);
  await h.init();
  h.receipts.detail(h.dialog, histSummary, esc, () => "10:00:00", "#/p/wA%3Ap1", false);
  h.dialog.dataset.entry = "e10";
  h.dialog.dataset.signature = "initial";
  assert.match(h.dialog.body.innerHTML, /data-receipt-trigger="t902"/);

  // SSE delivers updated summary row in late_summaries after t902 late-confirms.
  h.sup.late_summaries = {
    e10: {
      ...histSummary,
      trigger_id: "t901",
      text: "没能把消息送进 worker-1 的终端（#t901）「首条」",
      receipt: { trigger_id: "t901", entry_id: "e901", state: "unknown", target: "worker-1", pane_id: "wA:p1", retry: true },
      failed_items: [
        { entry_id: "e901", trigger_id: "t901", preview: "首条", receipt: { trigger_id: "t901", state: "unknown", retry: true } },
      ],
    },
  };
  const entries = h.exports.chatEntries();
  h.exports.refreshReceiptDetail(entries);
  assert.doesNotMatch(h.dialog.body.innerHTML, /t902/, "confirmed t902 must be removed from open historical detail");
  assert.match(h.dialog.foot.innerHTML, /data-receipt-trigger="t901"/);

  // SSE retires summary when last item t901 also confirms -> dialog closes cleanly.
  h.sup.late_summaries = {
    e10: { ...histSummary, removed: true, tone: "info", text: "发往 worker-1 的消息已确认送进会话", failed_items: [] },
  };
  h.exports.refreshReceiptDetail(h.exports.chatEntries());
  assert.equal(h.dialog.open, false);
});

test("historical summary also drops confirmed item from open detail when SSE carries only late_receipts", async () => {
  const histSummary = {
    id: "e10",
    role: "event",
    tone: "error",
    at: "2026-12-08T10:00:00Z",
    trigger_id: "t902",
    text: "没能把消息送进 worker-1 的终端（共 2 条）",
    receipt: { trigger_id: "t902", entry_id: "e902", state: "unknown", target: "worker-1", pane_id: "wA:p1", retry: true },
    failed_items: [
      { entry_id: "e901", trigger_id: "t901", preview: "首条", receipt: { trigger_id: "t901", state: "unknown", retry: true } },
      { entry_id: "e902", trigger_id: "t902", preview: "次条", receipt: { trigger_id: "t902", state: "unknown", retry: true } },
    ],
  };
  const h = loadHistoryAndReceiptsHarness([histSummary], false);
  await h.init();
  h.receipts.detail(h.dialog, histSummary, esc, () => "10:00:00", "#/p/wA%3Ap1", false);
  h.dialog.dataset.entry = "e10";
  h.dialog.dataset.signature = "initial";

  // Existing-protocol SSE with only late_receipts (no late_summaries).
  h.sup.late_receipts = {
    e902: { entry_id: "e902", trigger_id: "t902", state: "in_session", target: "worker-1", pane_id: "wA:p1", retry: false },
  };
  const entries = h.exports.chatEntries();
  h.exports.refreshReceiptDetail(entries);
  assert.doesNotMatch(h.dialog.body.innerHTML, /data-receipt-trigger="t902"/);
  assert.match(h.dialog.foot.innerHTML, /data-receipt-trigger="t901"/);
});

test("detail read-back step explains the rejection class", () => {
  const receipts = loadDeliveryReceipts();
  const entry = {
    id: "e20",
    role: "user",
    at: "2026-12-11T03:40:00Z",
    trigger_id: "t-sample",
    text: "示例任务说明",
    receipt: {
      trigger_id: "t-sample",
      entry_id: "e20",
      state: "unknown",
      target: "router",
      machine_name: "sample-host",
      pane_id: "sample-ws:p1",
      reason: "没能确认终端收到了这条消息",
      reject_class: "generation",
      retry: false,
      started: "2026-12-11T03:40:00Z",
      finished: "2026-12-11T03:40:15Z",
    },
    failed_items: [],
  };
  const dialog = makeDialog();
  receipts.detail(dialog, entry, esc, () => "03:40:15", "#/p/sample-ws%3Ap1", false);
  assert.match(dialog.body.innerHTML, /已有新的重试，旧尝试不再确认/, "reject class must be explained in the read-back step");
  assert.match(dialog.body.innerHTML, /没能确认终端收到了这条消息/, "original reason must remain visible");

  // A receipt without a rejection class renders no classification suffix.
  const plain = { ...entry, receipt: { ...entry.receipt, reject_class: "" } };
  const dialog2 = makeDialog();
  receipts.detail(dialog2, plain, esc, () => "03:40:15", "#/p/sample-ws%3Ap1", false);
  assert.doesNotMatch(dialog2.body.innerHTML, /旧尝试不再确认/);

  // An unknown class is ignored rather than echoed raw.
  const weird = { ...entry, receipt: { ...entry.receipt, reject_class: "mystery" } };
  const dialog3 = makeDialog();
  receipts.detail(dialog3, weird, esc, () => "03:40:15", "#/p/sample-ws%3Ap1", false);
  assert.doesNotMatch(dialog3.body.innerHTML, /mystery/);
});

test("screen rejection class does not duplicate the read-back reason", () => {
  const receipts = loadDeliveryReceipts();
  const base = {
    id: "e30",
    role: "user",
    at: "2026-12-11T03:40:00Z",
    trigger_id: "t-screen",
    text: "示例任务",
    receipt: {
      trigger_id: "t-screen",
      entry_id: "e30",
      state: "unknown",
      target: "router",
      machine_name: "sample-host",
      pane_id: "sample-ws:p1",
      reason: "消息停在输入框里，没有提交",
      reject_class: "screen",
      started: "2026-12-11T03:40:00Z",
      finished: "2026-12-11T03:40:15Z",
    },
    failed_items: [],
  };
  const dialog = makeDialog();
  receipts.detail(dialog, base, esc, () => "03:40:15", "#/p/sample-ws%3Ap1", false);
  // The typed-in-box reason stays, but no separate screen classification is appended.
  assert.match(dialog.body.innerHTML, /消息停在输入框里，没有提交/);
  assert.doesNotMatch(dialog.body.innerHTML, /终端里没有看到这条消息/);

  // A distinct-dimension class (network) is still appended.
  const net = { ...base, receipt: { ...base.receipt, reject_class: "network" } };
  const dialog2 = makeDialog();
  receipts.detail(dialog2, net, esc, () => "03:40:15", "#/p/sample-ws%3Ap1", false);
  assert.match(dialog2.body.innerHTML, /网络中断，确认证据未能回传/);
});

test("model refusal stays on the original receipt and follows language changes", () => {
  let lang = 0;
  const ctx = { duomuIcons: { svg: () => "" }, DuomuI18n: {
    add(dict) { this.dict = dict; },
    t(key) { return this.dict[key][lang]; },
  } };
  ctx.window = ctx;
  for (const file of ["i18n-chat.js", "delivery-receipts.js"]) {
    vm.runInNewContext(fs.readFileSync(path.join(webDir, file), "utf8"), ctx);
  }
  const entry = { id: "e1", role: "user", model_refused: true, receipt: { state: "delivered" } };
  const render = () => ctx.duomuDeliveryReceipts.line(entry, esc, () => "12:00");
  assert.match(render(), /delivery-receipt bad.*这次模型没有回答/);
  lang = 1;
  assert.match(render(), /The model did not answer this time/);
  assert.doesNotMatch(render(), /action="retry"/);
});
