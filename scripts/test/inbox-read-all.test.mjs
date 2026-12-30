import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { readAppSource } from "./app-source.cjs";

function loadI18n(lang) {
  const root = join(import.meta.dirname, "../../web");
  const sandbox = {
    globalThis: {},
    localStorage: { getItem: () => lang, setItem() {} },
    navigator: { language: lang },
    document: { documentElement: { lang: "", dataset: {} }, querySelectorAll: () => [] },
    window: {},
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(readFileSync(join(root, "i18n.js"), "utf8"), sandbox);
  vm.runInNewContext(readFileSync(join(root, "i18n-inbox.js"), "utf8"), sandbox);
  sandbox.DuomuI18n.setLang(lang);
  return sandbox.DuomuI18n;
}

function makeMarkAllHarness({ apiImpl, lang = "zh", inboxOpen = true, cur = "" } = {}) {
  const app = readAppSource();
  const i18n = loadI18n(lang);
  const fetchCalls = [];
  const toasts = [];
  const draws = [];
  const convs = [
    { id: "larkx:1", kind: "dm", ext: "larkx", label: "飞书", unread: 2 },
    { id: "larkx:2", kind: "group", ext: "larkx", label: "飞书", unread: 1 },
  ];
  const inbox = { convs, read_back: { larkx: true }, doc_read_back: true };
  const ctx = {
    globalThis: { DuomuI18n: i18n },
    autoData: { inbox },
    inboxCur: cur,
    inboxDetail: cur ? { conv: { id: cur, unread: 2, at_me: true }, msgs: [] } : null,
    inboxList: { present: (r) => r },
    shownInboxConvs: (r) => r.convs,
    ask: async () => true,
    api: apiImpl,
    busy() {},
    toast: (msg, tone) => toasts.push({ msg, tone: tone || "" }),
    fetchAuto: async (src, opts) => {
      fetchCalls.push({ src, force: Boolean(opts?.force) });
      ctx.autoData.inbox = {
        ...inbox,
        convs: convs.map((c) => ({ ...c, unread: 0, at_me: false })),
      };
      return ctx.autoData.inbox;
    },
    inboxOpen: () => inboxOpen,
    drawAuto: (r) => draws.push(r),
  };
  const fn = vm.runInNewContext(
    app.slice(
      app.indexOf("  async function markInboxShownRead("),
      app.indexOf("  function handleInboxToolbar("),
    ) + "\nmarkInboxShownRead",
    ctx,
  );
  return { run: () => fn({}), fetchCalls, toasts, draws, ctx };
}

test("markInboxShownRead forces a fresh inbox fetch instead of reusing an in-flight poll", async () => {
  const h = makeMarkAllHarness({
    cur: "larkx:1",
    apiImpl: async () => ({ read: 2, synced: 2, local_only: 0 }),
  });
  await h.run();
  assert.deepEqual(h.fetchCalls, [{ src: "inbox", force: true }]);
  assert.equal(h.draws.length, 1);
  assert.equal(h.ctx.inboxDetail.conv.unread, 0);
  assert.equal(h.ctx.inboxDetail.conv.at_me, false);
  assert.deepEqual(h.toasts, [{ msg: "2 个会话已读", tone: "" }]);
});

for (const [lang, wantLocal, wantPartial, wantPartialLocal] of [
  [
    "zh",
    "2 个会话已读（其中 1 个仅在 Duomu 已读）",
    "2 个会话已在 Duomu 已读，1 个未能同步",
    "3 个会话已在 Duomu 已读，1 个同步失败，1 个仅在 Duomu 已读",
  ],
  [
    "en",
    "2 chats marked read (1 in Duomu only)",
    "2 marked read in Duomu; 1 failed to sync",
    "3 marked read in Duomu; 1 failed to sync, 1 in Duomu only",
  ],
]) {
  test(`markInboxShownRead renders localized partial and local-only feedback (${lang})`, async () => {
    const localOnly = makeMarkAllHarness({
      lang,
      apiImpl: async () => ({ read: 2, synced: 1, local_only: 1 }),
    });
    await localOnly.run();
    assert.deepEqual(localOnly.toasts, [{ msg: wantLocal, tone: "" }]);

    const partial = makeMarkAllHarness({
      lang,
      apiImpl: async () => {
        throw Object.assign(new Error("server error"), {
          status: 502,
          data: { read: 2, synced: 1, sync_failed: 1, local_only: 0 },
        });
      },
    });
    await partial.run();
    assert.deepEqual(partial.toasts, [{ msg: wantPartial, tone: "attn" }]);
    assert.deepEqual(partial.fetchCalls, [{ src: "inbox", force: true }]);

    const partialLocal = makeMarkAllHarness({
      lang,
      apiImpl: async () => {
        throw Object.assign(new Error("server error"), {
          status: 502,
          data: { read: 3, synced: 1, sync_failed: 1, local_only: 1 },
        });
      },
    });
    await partialLocal.run();
    assert.deepEqual(partialLocal.toasts, [{ msg: wantPartialLocal, tone: "attn" }]);
  });
}

test("markInboxShownRead clears open detail inboxUnread anchor, mention jump, read tracker, and cached details", async () => {
  const app = readAppSource();
  const i18n = loadI18n("zh");
  const cur = "larkx:1";
  const convs = [
    {
      id: "larkx:1",
      kind: "group",
      ext: "larkx",
      label: "飞书",
      unread: 2,
      at_me: true,
      app_unread: 2,
      read_base: 0,
      read_source: { account: "u1", stream: "m", position: 10, badge: 10, last_badge: 12 },
    },
    { id: "larkx:2", kind: "dm", ext: "larkx", label: "飞书", unread: 1 },
  ];
  const latestConvs = [
    {
      id: "larkx:1",
      kind: "group",
      ext: "larkx",
      label: "飞书",
      unread: 0,
      at_me: false,
      app_unread: 2,
      read_base: 2,
      read_source: { account: "u1", stream: "m", position: 10, badge: 10, last_badge: 12 },
      read_through: { stream: "m", position: 12, badge: 12 },
    },
    { id: "larkx:2", kind: "dm", ext: "larkx", label: "飞书", unread: 0, at_me: false },
  ];
  const inbox = { convs, read_back: { larkx: true }, doc_read_back: true };
  let resetCalls = 0;
  let syncJumpCalls = 0;
  const cancelledReads = [];
  const inboxDetails = new Map([
    ["larkx:1", { detail: { conv: convs[0] } }],
    ["larkx:2", { detail: { conv: convs[1] } }],
    ["larkx:other", { detail: { conv: { id: "larkx:other" } } }],
  ]);
  const ctx = {
    globalThis: { DuomuI18n: i18n },
    autoData: { inbox },
    inboxCur: cur,
    inboxCfgOpen: false,
    inboxPreview: null,
    inboxOlder: null,
    inboxMode: "reply",
    inboxDraft: null,
    inboxAiFooter: null,
    inboxInput: "",
    activeInboxLink: null,
    inboxTopicContext: "",
    inboxSentBanner: "",
    store: { get: () => "" },
    sendShortcut: () => "enter",
    waitingDraftHref: () => "",
    workbenchInbox: () => false,
    inboxLark: { opts: () => ({ topicFilter: "all" }) },
    inboxDetails,
    inboxDetail: { conv: { ...convs[0] }, msgs: [{ id: "m1" }, { id: "m2" }] },
    inboxUnread: {
      conv: cur,
      anchorId: "m1",
      count: 2,
      exact: true,
      jump: true,
      mentionId: "m1",
      mentionMore: false,
      atMe: true,
    },
    inboxList: { present: (r) => r, cancelRead: (id) => cancelledReads.push(id) },
    shownInboxConvs: (r) => r.convs,
    ask: async () => true,
    api: async () => ({ read: 2, synced: 2, local_only: 0 }),
    busy() {},
    toast() {},
    fetchAuto: async () => {
      ctx.autoData.inbox = { ...inbox, convs: latestConvs };
      return ctx.autoData.inbox;
    },
    resetInboxReads: () => { resetCalls++; },
    syncConvJumps: () => { syncJumpCalls++; },
    inboxOpen: () => true,
    drawAuto() {},
  };
  const markFn = vm.runInNewContext(
    app.slice(
      app.indexOf("  async function markInboxShownRead("),
      app.indexOf("  function handleInboxToolbar("),
    ) + "\nmarkInboxShownRead",
    ctx,
  );
  const optsFn = vm.runInNewContext(
    app.slice(
      app.indexOf("  function inboxDetailOpts("),
      app.indexOf("  const inboxBottomDistance ="),
    ) + "\ninboxDetailOpts",
    ctx,
  );

  // Before mark-all: detail opts show 2 unread and @ jump.
  const before = optsFn();
  assert.equal(before.unreadAnchor, "m1");
  assert.equal(before.unreadCount, 2);
  assert.equal(before.mentionJump, true);

  await markFn({});

  // After mark-all: detail read progress, unread anchor, mention jump, and cache are cleared.
  assert.equal(ctx.inboxUnread, null);
  assert.equal(ctx.inboxDetail.conv.unread, 0);
  assert.equal(ctx.inboxDetail.conv.at_me, false);
  assert.equal(ctx.inboxDetail.conv.read_base, 2);
  assert.equal(ctx.inboxDetail.conv.read_through?.badge, 12);
  assert.equal(inboxDetails.has("larkx:1"), false);
  assert.equal(inboxDetails.has("larkx:2"), false);
  assert.equal(inboxDetails.has("larkx:other"), true);
  assert.equal(resetCalls, 1);
  assert.ok(syncJumpCalls >= 1);
  assert.deepEqual(cancelledReads, ["larkx:1", "larkx:2"]);

  const after = optsFn();
  assert.equal(after.unreadAnchor, "");
  assert.equal(after.unreadCount, 0);
  assert.equal(after.mentionJump, false);
});

test("markInboxShownRead advances open detail inboxUnread when a newer message remains unread", async () => {
  const app = readAppSource();
  const i18n = loadI18n("zh");
  const cur = "larkx:1";
  const convs = [
    {
      id: "larkx:1",
      kind: "group",
      ext: "larkx",
      label: "飞书",
      unread: 2,
      at_me: true,
      app_unread: 2,
      read_base: 0,
      read_source: { account: "u1", stream: "m", position: 10, badge: 10, last_badge: 12 },
    },
  ];
  const latestConvs = [
    {
      id: "larkx:1",
      kind: "group",
      ext: "larkx",
      label: "飞书",
      unread: 1,
      at_me: false,
      app_unread: 3,
      read_base: 2,
      read_source: { account: "u1", stream: "m", position: 10, badge: 10, last_badge: 13 },
      read_through: { stream: "m", position: 12, badge: 12 },
    },
  ];
  const inbox = { convs, read_back: { larkx: true }, doc_read_back: true };
  let resolved = 0;
  const ctx = {
    globalThis: { DuomuI18n: i18n },
    autoData: { inbox },
    inboxCur: cur,
    inboxDetail: { conv: { ...convs[0] }, msgs: [{ id: "m1" }, { id: "m2" }, { id: "m3" }] },
    inboxUnread: {
      conv: cur,
      anchorId: "m1",
      count: 2,
      exact: true,
      jump: true,
      mentionId: "m1",
      mentionMore: false,
      atMe: true,
    },
    inboxList: { present: (r) => r },
    shownInboxConvs: (r) => r.convs,
    ask: async () => true,
    api: async () => ({ read: 1, synced: 1, local_only: 0 }),
    busy() {},
    toast() {},
    fetchAuto: async () => {
      ctx.autoData.inbox = { ...inbox, convs: latestConvs };
      return ctx.autoData.inbox;
    },
    resolveInboxUnread: (detail) => {
      resolved++;
      ctx.inboxUnread.anchorId = "m3";
      ctx.inboxUnread.mentionId = "";
      ctx.inboxUnread.mentionMore = false;
      ctx.inboxUnread.exact = true;
    },
    resetInboxReads() {},
    syncConvJumps() {},
    inboxOpen: () => true,
    drawAuto() {},
  };
  const markFn = vm.runInNewContext(
    app.slice(
      app.indexOf("  async function markInboxShownRead("),
      app.indexOf("  function handleInboxToolbar("),
    ) + "\nmarkInboxShownRead",
    ctx,
  );
  await markFn({});
  assert.equal(resolved, 1);
  assert.equal(ctx.inboxDetail.conv.unread, 1);
  assert.equal(ctx.inboxDetail.conv.at_me, false);
  assert.equal(ctx.inboxUnread.count, 1);
  assert.equal(ctx.inboxUnread.anchorId, "m3");
  assert.equal(ctx.inboxUnread.mentionId, "");
  assert.equal(ctx.inboxUnread.atMe, false);
});

test("markInboxShownRead treats omitted zero JSON fields as 0 and clears open detail unread and app_unread", async () => {
  const app = readAppSource();
  const i18n = loadI18n("zh");
  const cur = "larkx:1";
  const convs = [
    {
      id: "larkx:1",
      kind: "dm",
      ext: "larkx",
      label: "飞书",
      unread: 2,
      at_me: true,
      app_unread: 2,
      read_base: 0,
      read_source: { account: "u1", stream: "m", position: 10, badge: 10, last_badge: 12 },
    },
  ];
  // Go json:"...,omitempty" omits unread, app_unread, read_base, and at_me when they are 0/false.
  const latestOmittedZeros = [
    {
      id: "larkx:1",
      kind: "dm",
      ext: "larkx",
      label: "飞书",
      read_source: { account: "u1", stream: "m", position: 12, badge: 12, last_badge: 12 },
      read_through: { stream: "m", position: 12, badge: 12 },
    },
  ];
  const inbox = { convs, read_back: { larkx: true }, doc_read_back: true };
  const ctx = {
    globalThis: { DuomuI18n: i18n },
    autoData: { inbox },
    inboxCur: cur,
    inboxDetail: { conv: { ...convs[0] }, msgs: [{ id: "m1" }, { id: "m2" }] },
    inboxUnread: { conv: cur, anchorId: "m1", count: 2, exact: true, jump: true, mentionId: "m1", atMe: true },
    inboxList: { present: (r) => r },
    shownInboxConvs: (r) => r.convs,
    ask: async () => true,
    api: async () => ({ read: 1, synced: 1, local_only: 0 }),
    busy() {},
    toast() {},
    fetchAuto: async () => {
      ctx.autoData.inbox = { ...inbox, convs: latestOmittedZeros };
      return ctx.autoData.inbox;
    },
    resetInboxReads() {},
    syncConvJumps() {},
    inboxOpen: () => true,
    drawAuto() {},
  };
  const markFn = vm.runInNewContext(
    app.slice(
      app.indexOf("  async function markInboxShownRead("),
      app.indexOf("  function handleInboxToolbar("),
    ) + "\nmarkInboxShownRead",
    ctx,
  );
  await markFn({});
  assert.equal(ctx.inboxDetail.conv.unread, 0);
  assert.equal(ctx.inboxDetail.conv.app_unread, 0);
  assert.equal(ctx.inboxDetail.conv.read_base, 0);
  assert.equal(ctx.inboxDetail.conv.at_me, false);
  assert.equal(ctx.inboxUnread, null);
});

test("late pre-read-all GET /api/inbox/conv response is discarded and never overwrites cleared detail or cache", async () => {
  const { readAppFiles } = await import("./app-source.cjs");
  const app = readAppSource();
  const i18n = loadI18n("zh");
  const cur = "larkx:1";
  const convs = [
    {
      id: "larkx:1",
      kind: "dm",
      ext: "larkx",
      label: "飞书",
      unread: 2,
      at_me: true,
      app_unread: 2,
      read_base: 0,
    },
  ];
  const latestOmittedZeros = [
    { id: "larkx:1", kind: "dm", ext: "larkx", label: "飞书" },
  ];
  const inbox = { convs, read_back: { larkx: true }, doc_read_back: true };
  const pendingGets = [];
  const ctx = {
    globalThis: { DuomuI18n: i18n },
    autoData: { inbox },
    inboxCur: cur,
    inboxDetail: { conv: { ...convs[0] }, msgs: [{ id: "m1" }, { id: "m2" }] },
    inboxPreview: null,
    inboxOlder: null,
    inboxOlderPrefetch: { cancel() {} },
    inboxPreload: { look() {}, drop() {}, stop() {}, reset() {} }, inboxAccount: () => undefined,
    inboxDetails: new Map(),
    inboxNeedBottom: false,
    inboxUnread: { conv: cur, anchorId: "m1", count: 2, exact: true, jump: true, mentionId: "m1", atMe: true },
    inboxLark: { async refreshTopic() {}, async refreshReply() {}, reset() {} },
    inboxList: { present: (r) => r },
    shownInboxConvs: (r) => r.convs,
    ask: async () => true,
    api: (path, opts) => {
      if (path === "/api/inbox/read-all") return Promise.resolve({ read: 1, synced: 1, local_only: 0 });
      return new Promise((resolve) => pendingGets.push({ path, opts, resolve }));
    },
    busy() {},
    toast() {},
    fetchAuto: async () => {
      ctx.autoData.inbox = { ...inbox, convs: latestOmittedZeros };
      return ctx.autoData.inbox;
    },
    resetInboxReads() {},
    syncConvJumps() {},
    inboxOpen: () => true,
    drawAuto() {},
  };
  const historySource = readAppFiles().find(({ name }) => name === "app-inbox-history.js").source;
  vm.runInNewContext(historySource, {
    globalThis: ctx.globalThis,
    AbortController, AbortSignal, setTimeout: (fn, ms) => { const timer = setTimeout(fn, ms); if (ms > 60_000) timer.unref(); return timer; }, clearTimeout,
    duomuInboxHistory: {
      applyReceipts: (rows) => rows,
      firstUnread: () => "",
      unreadMention: () => ({ id: "", more: false }),
    },
    duomuInboxLark: { isRoot: () => true },
    duomuApp: {
      register(module) {
        const bindings = module(ctx);
        Object.defineProperties(ctx, Object.getOwnPropertyDescriptors(bindings.next().value));
        bindings.next();
      },
    },
  });
  const markFn = vm.runInNewContext(
    app.slice(
      app.indexOf("  async function markInboxShownRead("),
      app.indexOf("  function handleInboxToolbar("),
    ) + "\nmarkInboxShownRead",
    ctx,
  );

  // Start a slow detail GET before clicking mark-all.
  const slowLoad = ctx.loadConv(false, false);
  assert.equal(pendingGets.length, 1);

  // User clicks mark-all; mark-all completes before the slow GET returns.
  await markFn({});
  assert.equal(ctx.inboxDetail.conv.unread, 0);
  assert.equal(ctx.inboxDetail.conv.app_unread, 0);
  assert.equal(ctx.inboxUnread, null);

  // Now the stale pre-read-all GET resolves with unread=2!
  pendingGets[0].resolve({
    conv: { id: cur, kind: "dm", ext: "larkx", unread: 2, app_unread: 2, at_me: true },
    msgs: [{ id: "m1" }, { id: "m2" }],
  });
  await slowLoad;

  // Stale GET must be discarded: detail and cache must NOT revert to unread=2.
  assert.equal(ctx.inboxDetail.conv.unread, 0);
  assert.equal(ctx.inboxDetail.conv.app_unread, 0);
  assert.equal(ctx.inboxUnread, null);
  assert.equal(ctx.inboxDetails.get(cur)?.detail?.conv?.unread ?? 0, 0);
});
