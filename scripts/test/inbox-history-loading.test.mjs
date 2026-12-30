import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";
import { readAppFiles } from "./app-source.cjs";

const prefetchURL = "/api/inbox/conv?id=larkx%3A123&lang=zh&before=m%3A25";

function fixture() {
  const timers = new Set(), requests = [], draws = [];
  let lang = "zh", onLanguage;
  const history = { next: "m:25", pages: [] };
  const shared = {
    inboxCur: "larkx:123", inboxDetail: { conv: { id: "larkx:123", ext: "larkx" }, msgs: [{ id: "latest", at: "2026-11-25" }] }, inboxOlder: history,
    inboxDetails: new Map(), inboxPreload: { look() {}, drop() {}, stop() {}, opened() {}, pause() {}, reset() {} }, inboxAccount: () => undefined, inboxLark: { refreshTopic: async () => {} }, autoData: {},
    drawAuto: () => draws.push(shared.inboxDetail?.msgs[0]?.id), inboxOpen: () => true,
    api(url, { signal } = {}) {
      const params = new URL(url, "https://example.com").searchParams;
      return new Promise((resolve, reject) => {
        requests.push({ before: params.get("before"), lang: params.get("lang"), resolve, reject });
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      });
    },
  };
  const setTimer = (fn) => (timers.add(fn), fn);
  const context = vm.createContext({
    window: {}, AbortController, console,
    DuomuI18n: { getLang: () => lang, t: (_key, _vars, fallback) => fallback, onChange: (listener) => { onLanguage = listener; } }, setTimeout: setTimer, clearTimeout: (timer) => timers.delete(timer),
    AbortController, AbortSignal: { timeout() {
      const controller = new AbortController();
      setTimer(() => controller.abort(new DOMException("Timed out", "TimeoutError")));
      return controller.signal;
    } },
    duomuApp: { register(module) {
      const bindings = module(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(bindings.next().value));
      bindings.next();
    } },
  });
  vm.runInContext(readFileSync(new URL("../../web/inbox-history.js", import.meta.url), "utf8"), context);
  context.duomuInboxHistory = context.window.duomuInboxHistory;
  for (const { name, source } of readAppFiles()) {
    if (name === "app-inbox-history.js" || name === "app-main-chat-pagination.js") vm.runInContext(source, context);
  }
  return { shared, history, requests, draws,
    setLanguage(next) { lang = next; return onLanguage({ lang }); },
    expire() {
      assert.equal(timers.size, 1);
      for (const timer of [...timers]) {
        timers.delete(timer);
        timer();
      }
    },
  };
}

test("an in-flight inbox prefetch keeps its deadline when the reader reaches the top", async () => {
  const f = fixture();
  f.shared.inboxOlderPrefetch.prime(prefetchURL);
  await Promise.resolve();
  const loading = f.shared.loadInboxOlder();
  assert.deepEqual(f.requests.map((r) => r.before), ["m:25"]);
  assert.equal(f.history.loading, true);
  f.expire();

  // An expired prefetch falls back to a bounded foreground read of the same page.
  await new Promise(setImmediate);
  assert.deepEqual(f.requests.map((r) => r.before), ["m:25", "m:25"]);
  f.expire();
  await loading;
  assert.equal(f.history.loading, false);
  assert.equal(f.history.error, "Timed out");
  assert.equal(f.history.next, "m:25");

  const retry = f.shared.loadInboxOlder();
  f.requests[2].resolve({ msgs: [{ id: "older", at: "2026-11-24" }], history: { next: "m:13" } });
  await retry;
  assert.equal(f.history.loading, false);
  assert.equal(f.history.error, "");
  assert.equal(f.history.next, "m:13");
  assert.deepEqual(Array.from(f.history.pages, (m) => m.id), ["older", "latest"]);

  const last = f.shared.loadInboxOlder();
  f.requests[3].resolve({ msgs: [], history: {} });
  await last;
  assert.equal(f.history.loading, false);
  assert.equal(f.history.next, "");
  assert.deepEqual(Array.from(f.history.pages, (m) => m.id), ["older", "latest"]);
});

test("a second older-history read waits for the in-flight page", async () => {
  const f = fixture();
  const first = f.shared.loadInboxOlder();
  let secondDone = false;
  const second = f.shared.loadInboxOlder().then(() => { secondDone = true; });
  assert.equal(f.requests.length, 1);
  await new Promise(setImmediate);
  assert.equal(secondDone, false, "the second caller must not observe an unchanged cursor early");

  f.requests[0].resolve({ msgs: [{ id: "older", at: "2026-11-24" }], history: { next: "" } });
  await Promise.all([first, second]);
  assert.equal(secondDone, true);
  assert.equal(f.history.loading, false);
  assert.equal(f.history.next, "");
  assert.deepEqual(Array.from(f.history.pages, (m) => m.id), ["older", "latest"]);
});

for (const destination of ["another conversation", "closed", "reopened"]) {
  test(`an expired prefetch does not start a fallback after the conversation is ${destination}`, async () => {
    const f = fixture();
    f.shared.inboxOlderPrefetch.prime(prefetchURL);
    await Promise.resolve();
    const loading = f.shared.loadInboxOlder();
    f.shared.inboxCur = { "another conversation": "larkx:456", closed: "", reopened: "larkx:123" }[destination];
    f.shared.inboxOlder = destination === "closed" ? null : { next: "m:30", pages: [] };
    const current = f.shared.inboxOlder;
    f.shared.inboxOlderPrefetch.cancel();
    f.expire();
    await new Promise(setImmediate);
    assert.deepEqual(f.requests.map((r) => r.before), ["m:25"]);
    await loading;
    assert.equal(f.history.loading, false);
    assert.equal(f.shared.inboxOlder, current);
  });
}

test("a gateway error without a message pauses automatic loading and leaves the cursor retryable", async () => {
  const f = fixture();
  const loading = f.shared.loadInboxOlder();
  f.requests[0].reject(Object.assign(new Error(""), { status: 502 }));
  await loading;
  assert.equal(f.history.loading, false);
  assert.equal(f.history.error, "暂时无法加载更早的消息");
  assert.equal(f.history.next, "m:25");
  f.shared.maybeLoadInboxOlder({ scrollTop: 0, querySelector: () => ({}) });
  assert.equal(f.requests.length, 1);
});

test("history completion updates the busy row while a card is focused", () => {
  const row = {}, id = "larkx:123";
  const body = {
    _conv: id,
    querySelector(selector) {
      assert.equal(selector, ".conv-msgs [data-inbox-older][aria-busy=true]");
      return { parentElement: row, closest: () => null };
    },
  };
  const older = { next: "m:25", error: "暂时无法加载更早的消息" };
  const shared = {
    inboxCur: id, $: (selector) => {
      assert.equal(selector, "#auto-body", "the locked detail is left mounted");
      return body;
    },
    shownAutoTab: () => "inbox", inboxOpen: () => true, workbenchInbox: () => false,
    selectedInboxChannel() {}, selectedInboxFilter() {}, showGitHubInbox: () => false,
    inboxList: { present: (r) => r }, syncInboxChrome() {},
    selectInboxFiles: () => ({ files: [] }), inboxLark: { interacting: () => false },
    inboxDetailOpts: () => ({ older }),
  };
  const context = vm.createContext({
    window: { duomuIcons: {} },
    document: { activeElement: { closest: (selector) => selector === ".im-card" }, addEventListener() {} },
    duomuApp: { register(module) {
      const bindings = module(shared);
      Object.defineProperties(shared, Object.getOwnPropertyDescriptors(bindings.next().value));
      bindings.next();
    } },
  });
  vm.runInContext(readFileSync(new URL("../../web/ext-conv.js", import.meta.url), "utf8"), context);
  vm.runInContext(readFileSync(new URL("../../web/ext-inbox.js", import.meta.url), "utf8"), context);
  vm.runInContext(readFileSync(new URL("../../web/ext.js", import.meta.url), "utf8"), context);
  context.duomuExt = context.window.duomuExt;
  vm.runInContext(readAppFiles().find(({ name }) => name === "app-automation-views.js").source, context);
  shared.drawAuto({}, null, true, false, true);
  assert.match(row.outerHTML, /重试加载更早消息/);
  assert.doesNotMatch(row.outerHTML, /aria-busy/);

  Object.assign(older, { next: "", error: "" });
  shared.drawAuto({}, null, true, false, true);
  assert.equal(row.outerHTML, "");
});

test("switching language reloads the open Lark chat and ignores older responses", async () => {
  const f = fixture();
  const conv = f.shared.inboxDetail.conv;
  f.shared.inboxDetails.set("larkx:other", { detail: { conv } });
  const older = f.shared.loadInboxOlder();
  const recent = f.shared.loadConv();
  assert.deepEqual(f.requests.map(({ before, lang }) => [before, lang]), [["m:25", "zh"], [null, "zh"]]);

  const refresh = f.setLanguage("en");
  assert.equal(f.shared.inboxDetail.msgs[0].id, "latest", "keep the active conversation mounted while refreshing");
  assert.deepEqual(f.requests.map(({ lang }) => lang), ["zh", "zh", "en"]);
  assert.equal(f.shared.inboxDetails.has("larkx:other"), false);
  f.requests[2].resolve({ conv, msgs: [{ id: "English" }], history: { next: "m:25" } });
  await refresh;

  f.requests[0].resolve({ msgs: [{ id: "old-zh-page" }], history: {} });
  f.requests[1].resolve({ conv, msgs: [{ id: "old-zh-recent" }], history: {} });
  await Promise.all([older, recent]);
  assert.deepEqual(Array.from(f.shared.inboxDetail.msgs, (m) => m.id), ["English"]);
  assert.equal(f.draws.at(-1), "English");
  assert.equal(f.shared.inboxOlder.next, "m:25");
});
