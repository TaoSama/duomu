import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeSheetHarness({ pending = [], pinned = [], agents = [], inboxPending = [], apiHandler, lang } = {}) {
  const dom = new Map();
  const makeEl = (id) => {
    const listeners = new Map();
    const attrs = new Map();
    const classes = new Set();
    const el = {
      id,
      hidden: true,
      open: false,
      disabled: false,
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
      addEventListener: (ev, fn) => {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      dispatch: (ev, eventObj) => (listeners.get(ev) || []).forEach((fn) => fn(eventObj)),
      showModal() { this.open = true; },
      close() { this.open = false; },
      querySelector(sel) {
        if (sel.startsWith('input[data-clear-group="')) {
          const m = sel.match(/input\[data-clear-group="([^"]+)"\]/);
          if (!m) return null;
          if (!this._groupCbs) this._groupCbs = new Map();
          if (!this._groupCbs.has(m[1])) this._groupCbs.set(m[1], { indeterminate: false });
          return this._groupCbs.get(m[1]);
        }
        return null;
      },
    };
    return el;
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
  let renderSideCount = 0, renderSuperCount = 0;
  const shared = {
    $: (id) => dom.get(id) || null,
    $$: () => [],
    sup: { pending: [...pending], pinned: [...pinned], inbox_pending: [...inboxPending], entries: [], workers: [] },
    state: { agents: agents.map((a) => ({ ...a })) },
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
    superDraft: () => ({ reply: null }),
    setReply() {},
    renderSide: () => { renderSideCount++; },
    renderSuper: () => { renderSuperCount++; },
    trackOverlay() {},
    untrackOverlay() {},
    busy() {},
    toast: (msg, kind, opts) => { toasts.push({ msg, kind, opts }); },
    api: async (url, opts) => {
      apiCalls.push({ url, body: opts?.body });
      if (apiHandler) return apiHandler(url, opts?.body);
      return {
        ok: true,
        cleared: (opts?.body?.pending_ids?.length || 0) + (opts?.body?.mute_asks?.length || 0) + (opts?.body?.inbox_ids?.length || 0),
        dismissed: opts?.body?.pending_ids?.length || 0,
        muted: opts?.body?.mute_asks?.length || 0,
        inbox_read: opts?.body?.inbox_ids?.length || 0,
        skipped_gone: 0,
        skipped_required: 0,
        failed_count: 0,
        sync_warnings: [],
        dismissed_ids: opts?.body?.pending_ids || [],
        muted_panes: (opts?.body?.mute_asks || []).map((m) => m.pane),
        inbox_restorable: (opts?.body?.inbox_ids || []).map((id) => ({ id, unread: 1, read_base: 0 })),
        inbox_cleared_ids: opts?.body?.inbox_ids || [],
      };
    },
  };
  let exportsObj = null;
  const ctxObj = {
    duomuApp: {
      register(genFn) {
        const it = genFn(shared);
        exportsObj = it.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exportsObj));
        it.next();
      },
    },
    duomuThreads: { group: () => ({ folded: new Set() }) },
    duomuIcons: { svg: () => "" },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    document: { activeElement: null, documentElement: { lang: lang || "zh", dataset: {} }, querySelectorAll: () => [] },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN" },
    setTimeout,
    clearTimeout,
  };
  ctxObj.globalThis = ctxObj;
  ctxObj.window = ctxObj;
  if (lang) {
    vm.runInNewContext(readWeb("i18n.js"), ctxObj);
    vm.runInNewContext(readWeb("i18n-chat.js"), ctxObj);
    ctxObj.DuomuI18n.setLang(lang);
  }
  vm.runInNewContext(readWeb("app-main-chat-history.js"), ctxObj);
  return {
    shared, dom, toasts, apiCalls,
    get renderSideCount() { return renderSideCount; },
    get renderSuperCount() { return renderSuperCount; },
  };
}

test("pending bar hides clear-all on pin-only bar and shows it when clearable items exist", () => {
  const pinOnly = makeSheetHarness({
    pinned: [{ id: "e1", summary: "Pinned note", role: "collie", at: "10:00" }],
  });
  pinOnly.shared.renderPendingBar();
  assert.equal(pinOnly.dom.get("#pending-wrap").classList.contains("pin-only"), true);
  assert.doesNotMatch(pinOnly.dom.get("#pending-bar").innerHTML, /data-clear-all/);

  const withItems = makeSheetHarness({
    pending: [{ id: "e2", summary: "Choose release mode", options: ["Canary", "Full"], at: "10:05" }],
    agents: [{ pane_id: "w1:p1", name: "deploy-check", kind: "claude", status: "blocked", ask_sig: "sig1" }],
    inboxPending: [{ id: "larkx:c1", ext: "larkx", source: "飞书", kind: "group", name: "值班群", preview: "@你 核对灰度", unread: 2, at_me: true, at: "10:06" }],
  });
  withItems.shared.renderPendingBar();
  assert.equal(withItems.dom.get("#pending-wrap").classList.contains("pin-only"), false);
  assert.match(withItems.dom.get("#pending-bar").innerHTML, /data-clear-all/);
  assert.match(withItems.dom.get("#pending-bar").innerHTML, /一键清除/);
});

test("selective clear-pending sheet groups items, defaults all checked, tracks exclusions & indeterminate state, and sends only checked subset", async () => {
  const h = makeSheetHarness({
    pending: [
      { id: "e1", summary: "PR #418 怎么推进？", options: ["先合并", "补真机测试"], at: "10:18" },
      { id: "e2", summary: "夜间构建校验通过", check: true, at: "09:52" },
      { id: "e3", summary: "Leader 拍板项", options: ["A", "B"], require_choice: true, at: "10:20" },
    ],
    agents: [
      { pane_id: "w3:p1", name: "deploy-check", kind: "claude", status: "blocked", ask_sig: "sig-bash" },
    ],
    inboxPending: [
      { id: "larkx:c1", ext: "larkx", source: "飞书", kind: "group", name: "发布值班群", preview: "灰度流量切吗？", unread: 3, at_me: true, at: "10:19" },
      { id: "wechat:u1", ext: "wechat", source: "微信", kind: "dm", name: "客户联系", preview: "周五版本确认", unread: 1, at_me: false, at: "10:15" },
    ],
  });

  h.shared.openClearPendingSheet();
  const dlg = h.dom.get("#clear-pending-sheet");
  const body = h.dom.get("#clear-pending-body");
  const confirmBtn = h.dom.get("#clear-pending-confirm");

  assert.equal(dlg.open, true);
  // 2 clearable pending + 1 approval + 2 inbox = 5 selected; e3 (require_choice) excluded from checkboxes!
  assert.equal(confirmBtn.textContent, "确认清除 (5)");
  assert.equal(confirmBtn.disabled, false);
  assert.doesNotMatch(body.innerHTML, /data-clear-item="p:e3"/);
  assert.match(body.innerHTML, /另有 1 项关键决策/);
  assert.match(body.innerHTML, /仅收起提醒（绝不自动批准）/);
  assert.match(body.innerHTML, /标为已读（不发送回复）/);

  // Uncheck one confirm item (e2) and one reply item (wechat:u1).
  h.shared.toggleClearSheetItem("p:e2", false);
  h.shared.toggleClearSheetItem("i:wechat:u1", false);

  assert.equal(confirmBtn.textContent, "确认清除 (3)");
  assert.equal(body._groupCbs.get("confirm").indeterminate, true);
  assert.equal(body._groupCbs.get("reply").indeterminate, true);
  assert.match(body.innerHTML, /已选 2\/3/);
  assert.match(body.innerHTML, /已选 1\/2/);

  // Uncheck both groups -> 0 selected disables confirm button.
  h.shared.toggleClearSheetGroup("confirm", false);
  h.shared.toggleClearSheetGroup("reply", false);
  assert.equal(confirmBtn.disabled, true);
  assert.equal(confirmBtn.textContent, "请选择要清除的项");

  // Re-select confirm group and exclude e2, plus select larkx:c1.
  h.shared.toggleClearSheetGroup("confirm", true);
  h.shared.toggleClearSheetItem("p:e2", false);
  h.shared.toggleClearSheetItem("i:larkx:c1", true);
  assert.equal(confirmBtn.textContent, "确认清除 (3)");
  assert.equal(confirmBtn.disabled, false);

  await h.shared.confirmClearPending();
  assert.equal(dlg.open, false);
  assert.equal(h.apiCalls.length, 1);
  assert.equal(h.apiCalls[0].url, "/api/super/clear-pending");
  assert.deepEqual(JSON.parse(JSON.stringify(h.apiCalls[0].body)), {
    pending_ids: ["e1"],
    mute_asks: [{ pane: "w3:p1", sig: "sig-bash" }],
    inbox_ids: ["larkx:c1"],
  });
  // Unchecked items remain active locally!
  assert.equal(h.shared.activePending().some((p) => p.id === "e2"), true);
  assert.equal(h.shared.activePending().some((p) => p.id === "e1"), false);
  assert.equal(h.shared.inboxPendingItems().some((c) => c.inboxId === "wechat:u1"), true);
  assert.equal(h.shared.inboxPendingItems().some((c) => c.inboxId === "larkx:c1"), false);
  assert.equal(h.shared.panePrompts().length, 0);
  assert.equal(h.shared.state.agents[0].ask_muted, true);

  // Toast shows accurate count + undo action.
  assert.equal(h.toasts.length, 1);
  assert.match(h.toasts[0].msg, /^已清除 3 项$/);
  assert.equal(h.toasts[0].opts.action.label, "撤销");

  // Trigger undo -> calls /api/super/restore-pending and restores items.
  await h.toasts[0].opts.action.onClick();
  assert.equal(h.apiCalls[1].url, "/api/super/restore-pending");
  assert.equal(h.shared.state.agents[0].ask_muted, false);
  assert.equal(h.shared.panePrompts().length, 1);
});

test("confirmClearPending handles concurrent gone items gracefully and unmuteAsk restores blocked pane", async () => {
  const h = makeSheetHarness({
    pending: [{ id: "e10", summary: "待看项", check: true, at: "11:00" }],
    agents: [{ pane_id: "w2:p1", name: "worker-x", kind: "codex", status: "blocked" }],
    apiHandler: async (url) => {
      if (url === "/api/super/clear-pending") {
        return {
          ok: true, cleared: 1, dismissed: 0, muted: 1, inbox_read: 0,
          skipped_gone: 1, skipped_required: 0,
          dismissed_ids: [], muted_panes: ["w2:p1"], inbox_restorable: [],
        };
      }
      return { ok: true, unmuted: true };
    },
  });

  h.shared.openClearPendingSheet();
  await h.shared.confirmClearPending();
  assert.match(h.toasts[0].msg, /^已清除 1 项（1 项已先行处理）$/);
  assert.equal(h.shared.state.agents[0].ask_muted, true);

  await h.shared.unmuteAsk("w2:p1");
  assert.equal(h.apiCalls.at(-1).url, "/api/super/unmute-ask");
  assert.deepEqual(JSON.parse(JSON.stringify(h.apiCalls.at(-1).body)), { pane: "w2:p1" });
  assert.equal(h.shared.state.agents[0].ask_muted, false);
  assert.equal(h.shared.panePrompts().length, 1);
});

test("restoreClearedPending reports partial-skipped and all-skipped feedback in zh and en", async () => {
  const cases = [
    {
      lang: "zh",
      restoreRes: { ok: true, restored: 1, skipped: 1 },
      wantToast: "已恢复 1 项提醒（1 项已同步，无法撤销）",
    },
    {
      lang: "en",
      restoreRes: { ok: true, restored: 1, skipped: 1 },
      wantToast: "Restored 1 reminders (1 already synced)",
      noCJK: true,
    },
    {
      lang: "zh",
      restoreRes: { ok: true, restored: 0, skipped: 2 },
      wantToast: "外部状态已同步，无法撤销",
    },
    {
      lang: "en",
      restoreRes: { ok: true, restored: 0, skipped: 2 },
      wantToast: "Already synced externally — cannot undo",
      noCJK: true,
    },
  ];
  for (const tc of cases) {
    const h = makeSheetHarness({
      lang: tc.lang,
      pending: [{ id: "e1", summary: "Check item", check: true, at: "10:00" }],
      inboxPending: [
        { id: "larkx:c1", ext: "larkx", source: "Feishu", kind: "group", name: "Ops", preview: "Hi", unread: 2, at: "10:01" },
      ],
      apiHandler: async (url) => {
        if (url === "/api/super/clear-pending") {
          return {
            ok: true, cleared: 2, dismissed: 1, muted: 0, inbox_read: 1,
            skipped_gone: 0, skipped_required: 0,
            dismissed_ids: ["e1"], muted_panes: [],
            inbox_restorable: [{ id: "larkx:c1", unread: 2, app_unread: 2, read_base: 0 }],
          };
        }
        if (url === "/api/super/restore-pending") return tc.restoreRes;
        return { ok: true };
      },
    });
    h.shared.openClearPendingSheet();
    await h.shared.confirmClearPending();
    assert.equal(h.toasts.length, 1);
    await h.toasts[0].opts.action.onClick();
    assert.equal(h.toasts.length, 2);
    assert.equal(h.toasts[1].msg, tc.wantToast);
    if (tc.noCJK) {
      assert.doesNotMatch(h.toasts[1].msg, /[\u4e00-\u9fff]/);
    }
  }
});

test("reconcileClearPendingLocal clears optimistic local mute when server reports a newer approval sig", async () => {
  const h = makeSheetHarness({
    agents: [{ pane_id: "w1:p1", name: "ext-a", kind: "claude", status: "blocked", ask_sig: "sig-A" }],
  });
  h.shared.openClearPendingSheet();
  await h.shared.confirmClearPending();
  assert.equal(h.shared.mutedAsksLocal.has("w1:p1"), true);

  // Server pushes a newer approval B with ask_muted=false -> local optimistic mute must clear immediately.
  h.shared.reconcileClearPendingLocal(null, [
    { pane_id: "w1:p1", name: "ext-a", kind: "claude", status: "blocked", ask_muted: false, ask_sig: "sig-B" },
  ]);
  assert.equal(h.shared.mutedAsksLocal.has("w1:p1"), false);
});

test("failed inbox items stay visible and only hub-confirmed ids are optimistically hidden", async () => {
  const h = makeSheetHarness({
    inboxPending: [
      { id: "larkx:ok1", ext: "larkx", source: "飞书", kind: "dm", name: "同事甲", preview: "看一下", unread: 1, at_me: false, at: "10:01" },
      { id: "larkx:fail1", ext: "larkx", source: "飞书", kind: "group", name: "值班群", preview: "@你", unread: 2, at_me: true, at: "10:02" },
    ],
    apiHandler: async (url) => {
      if (url === "/api/super/clear-pending") {
        return {
          ok: true, cleared: 1, dismissed: 0, muted: 0, inbox_read: 1,
          skipped_gone: 0, skipped_required: 0, failed_count: 1, sync_warnings: [],
          dismissed_ids: [], muted_panes: [], inbox_restorable: [],
          inbox_cleared_ids: ["larkx:ok1"],
        };
      }
      return { ok: true };
    },
  });

  h.shared.openClearPendingSheet();
  await h.shared.confirmClearPending();

  // Only the confirmed id enters the optimistic hide set; the failed one stays in the bar.
  assert.equal(h.shared.inboxClearedLocal.has("larkx:ok1"), true);
  assert.equal(h.shared.inboxClearedLocal.has("larkx:fail1"), false);
  assert.equal(h.shared.inboxPendingItems().some((c) => c.inboxId === "larkx:fail1"), true);
  assert.equal(h.shared.inboxPendingItems().some((c) => c.inboxId === "larkx:ok1"), false);
  assert.match(h.toasts.at(-1).msg, /已清除 1 项，1 项失败请重试/);
  assert.equal(h.toasts.at(-1).kind, "attn");
});

test("sync warnings surface read-back uncertainty while keeping the local clear", async () => {
  const h = makeSheetHarness({
    inboxPending: [
      { id: "larkx:doc1", ext: "larkx", source: "飞书", kind: "doc", name: "评审文档", preview: "新评论", unread: 1, at_me: false, at: "10:03" },
    ],
    apiHandler: async (url) => {
      if (url === "/api/super/clear-pending") {
        return {
          ok: true, cleared: 1, dismissed: 0, muted: 0, inbox_read: 1,
          skipped_gone: 0, skipped_required: 0, failed_count: 0,
          sync_warnings: ["larkx:doc1"],
          dismissed_ids: [], muted_panes: [], inbox_restorable: [],
          inbox_cleared_ids: ["larkx:doc1"],
        };
      }
      return { ok: true };
    },
  });

  h.shared.openClearPendingSheet();
  await h.shared.confirmClearPending();
  assert.equal(h.shared.inboxClearedLocal.has("larkx:doc1"), true);
  assert.match(h.toasts.at(-1).msg, /1 项本地已标读、飞书已读尚未确认/);
});

test("all-failed response reports failure without a success toast", async () => {
  const h = makeSheetHarness({
    inboxPending: [
      { id: "larkx:g1", ext: "larkx", source: "飞书", kind: "group", name: "普通群", preview: "消息", unread: 1, at_me: false, at: "10:04" },
    ],
    apiHandler: async (url) => {
      if (url === "/api/super/clear-pending") {
        return {
          ok: true, cleared: 0, dismissed: 0, muted: 0, inbox_read: 0,
          skipped_gone: 0, skipped_required: 0, failed_count: 1, sync_warnings: [],
          dismissed_ids: [], muted_panes: [], inbox_restorable: [], inbox_cleared_ids: [],
        };
      }
      return { ok: true };
    },
  });

  h.shared.openClearPendingSheet();
  await h.shared.confirmClearPending();
  assert.equal(h.shared.inboxClearedLocal.size, 0);
  assert.match(h.toasts.at(-1).msg, /1 项处理失败，请重试/);
  assert.equal(h.toasts.at(-1).kind, "attn");
});

test("clear-pending CSS uses design tokens without hardcoded colors and follows mobile breakpoint rule", () => {
  const composerCSS = readWeb("app-composer.css");
  const dialogsCSS = readWeb("app-dialogs.css");
  const sheetBlock = dialogsCSS.slice(dialogsCSS.indexOf("/* ─── clear pending sheet"));
  assert.match(sheetBlock, /@media \(max-width: 599\.98px\), \(max-height: 500px\) and \(pointer: coarse\)/);
  assert.doesNotMatch(sheetBlock, /#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(/);
  const clearAllBlock = composerCSS.slice(composerCSS.indexOf(".pending-clear-all"), composerCSS.indexOf(".pending-list"));
  assert.doesNotMatch(clearAllBlock, /#[0-9a-fA-F]{3,8}\b|rgb\(|rgba\(/);
});
