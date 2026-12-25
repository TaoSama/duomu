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
