import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readAppFiles, readAppSource } from "./app-source.cjs";

test("opening a document replaces an in-flight preview with the explicit read request", async () => {
  const { source } = readAppFiles().find(({ name }) => name === "app-inbox-history.js");
  const requests = [], id = "larkx:doc:sample";
  const ctx = {
    autoData: {}, inboxCur: id, inboxDetail: null, inboxPreview: null, inboxOlder: null, inboxDetails: new Map(), inboxPreload: { look() {}, drop() {}, stop() {}, opened() {}, pause() {}, reset() {} }, inboxAccount: () => undefined,
    inboxLark: { async refreshTopic() {} },
    api: (path, opts) => new Promise((resolve) => requests.push({ path, opts, resolve })),
  };
  vm.runInNewContext(source, {
    AbortController, AbortSignal, setTimeout: (fn, ms) => { const timer = setTimeout(fn, ms); if (ms > 60_000) timer.unref(); return timer; }, clearTimeout,
    duomuInboxHistory: { applyReceipts: (rows) => rows },
    duomuApp: { register(module) {
      const bindings = module(ctx);
      Object.defineProperties(ctx, Object.getOwnPropertyDescriptors(bindings.next().value));
      bindings.next();
    } },
  });
  const load = ctx.loadConv;
  const preview = load();
  const opened = load(false, true);
  assert.deepEqual(requests.map(({ path, opts }) => [path.split("?")[0], opts?.method || "GET"]),
    [["/api/inbox/conv", "GET"], ["/api/inbox/conv/open", "POST"]]);
  assert.equal(load(), opened);
  requests[1].resolve({ conv: { id, kind: "doc", unread: 0 } });
  await opened;
  requests[0].resolve({ conv: { id, kind: "doc", unread: 2 } });
  await preview;
  assert.equal(ctx.inboxDetail.conv.unread, 0);
});

for (const settings of [{ docsOnly: false, enabled: true }, { docsOnly: true, enabled: true }, { docsOnly: true, enabled: false }]) {
  test(`全部已读 follows the displayed scope and document setting (${JSON.stringify(settings)})`, async () => {
    const app = readAppSource(), calls = [], confirmations = [];
    const convs = [{ id: "doc", kind: "doc", ext: "larkx", label: "飞书", unread: 2 },
      { id: "chat", kind: "dm", ext: "larkx", label: "飞书", unread: 1 }];
    const inbox = { convs, read_back: {}, doc_read_back: settings.enabled };
    const ctx = {
      autoData: { inbox }, inboxList: { present: (r) => r },
      shownInboxConvs: (r) => settings.docsOnly ? r.convs.filter((c) => c.kind === "doc") : r.convs,
      ask: async (dialog) => { confirmations.push(dialog); return true; },
      api: async (path, { body }) => { calls.push([path, Array.from(body.ids)]); return { read: body.ids.length }; },
      busy() {}, toast() {}, fetchAuto: async () => {}, inboxOpen: () => false,
    };
    const run = vm.runInNewContext(app.slice(app.indexOf("  async function markInboxShownRead("),
      app.indexOf("  function handleInboxToolbar(")) + "\nmarkInboxShownRead", ctx);
    await run({});
    assert.deepEqual(calls, [["/api/inbox/read-all", settings.docsOnly ? ["doc"] : ["doc", "chat"]]]);
    assert.equal(confirmations.length, Number(settings.enabled));
  });
}
