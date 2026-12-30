// web/sw.js's push handling, run with stand-ins for the service worker's
// globals: node --test scripts/test/*.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function loadSW({ windows = [], maxActions = 2, status = 200, shell, fetchImpl, cacheEntries = {}, putImpl } = {}) {
  const handlers = {}, shown = [], fetched = [], opened = [];
  const store = new Map(Object.entries(cacheEntries));
  const cacheObj = {
    match: async (key) => store.get(key),
    put: async (key, value) => {
      if (putImpl) return putImpl(key, value, store);
      store.set(key, value);
    },
  };
  const self = {
    addEventListener: (type, fn) => { handlers[type] = fn; },
    clients: { matchAll: async () => windows, openWindow: async (url) => opened.push(url) },
    registration: { showNotification: async (title, opts) => { shown.push({ title, ...opts }); } },
    Notification: { maxActions },
  };
  const defaultFetch = async (url, init) => { fetched.push({ url, body: JSON.parse(init.body) }); return { ok: status === 200 }; };
  const ctx = {
    self, Notification: self.Notification, location: { origin: "https://c.example" },
    caches: { open: async () => cacheObj }, URL, Response, crypto, console: { warn() {} },
    fetch: fetchImpl || defaultFetch,
  };
  const context = vm.createContext(ctx);
  context.importScripts = (path) => vm.runInContext(readFileSync(new URL("../../web" + path, import.meta.url), "utf8"), context);
  let src = readFileSync(new URL("../../web/sw.js", import.meta.url), "utf8");
  if (shell) src = src.replace(`["__SHELL__"]`, JSON.stringify(shell));
  vm.runInContext(src, context);
  const push = async (payload) => {
    let done;
    handlers.push({ data: { json: () => payload, text: () => JSON.stringify(payload) }, waitUntil: (p) => { done = p; } });
    await done;
  };
  return { push, shown, fetched, opened, handlers, store, ctx: context };
}

test("installation revalidates the shell before skipping waiting", async () => {
  const shell = ["/", "/app-core.js"];
  const sw = loadSW({ shell });
  const calls = [];
  sw.ctx.Request = (class extends Request {
    constructor(path, options) { super(new URL(path, "https://c.example"), options); }
  });
  sw.ctx.caches.open = async () => ({
    async addAll(requests) {
      const root = new URL(requests[0].url);
      assert.ok(root.searchParams.get("__shell"));
      assert.deepEqual(Array.from(requests, (req) => [new URL(req.url).pathname, req.cache]),
        [["/", "reload"], ["/app-core.js", "no-cache"]]);
      assert.equal(sw.ctx.shellKey({ method: "GET", mode: "navigate", url: "https://c.example/?pair=code" }), root.pathname + root.search);
      calls.push("precached");
    },
  });
  sw.ctx.self.skipWaiting = async () => { calls.push("skipWaiting"); };
  let installed;
  sw.handlers.install({ waitUntil: (pending) => { installed = pending; } });
  await installed;
  assert.deepEqual(calls, ["precached", "skipWaiting"]);
});

test("a skip-waiting message calls self.skipWaiting and extends the message event", async () => {
  const sw = loadSW();
  let skipped = 0;
  let awaited;
  sw.ctx.self.skipWaiting = async () => { skipped += 1; };
  sw.handlers.message({
    data: { type: "skip-waiting" },
    waitUntil: (pending) => { awaited = pending; },
  });
  await awaited;
  assert.equal(skipped, 1);
});

const dialog = { title: "Duomu", body: "readme 需要你选：Yes / No", tag: "w1:p1", hash: "#/d/e7", answer: { id: "e7" }, choices: ["Yes", "No"] };

test("a push shows the decision, with buttons that answer it", async () => {
  const sw = loadSW();
  await sw.push(dialog);
  assert.equal(sw.shown.length, 1);
  const n = sw.shown[0];
  assert.equal(n.body, dialog.body);
  assert.equal(n.tag, "w1:p1");
  assert.equal(n.renotify, true);
  assert.deepEqual(n.actions.map((a) => a.title), ["Yes", "No"]);
  assert.equal(n.data.url, "https://c.example/#/d/e7");
  await sw.ctx.notificationClicked(n.data, "1");
  assert.deepEqual(sw.fetched, [{ url: "/api/super/decide", body: { id: "e7", choice: "No" } }]);
});

test("a notification conflict opens the live decision without resending", async () => {
  const sw = loadSW({ status: 409 });
  const answer = { id: "e7", pane: "w1:p1", sig: "previous-sig" };
  await sw.push({ ...dialog, answer });
  const { data } = sw.shown[0];
  await sw.ctx.notificationClicked(data, "0");
  assert.deepEqual(sw.fetched, [{ url: "/api/super/decide", body: { ...answer, choice: "Yes" } }]);
  assert.deepEqual(sw.opened, [data.url]);
});

test("choices that don't all fit open the page instead", async () => {
  const sw = loadSW({ maxActions: 2 });
  await sw.push({ ...dialog, choices: ["A", "B", "C"] });
  assert.equal(sw.shown[0].actions.length, 0);
  assert.equal(sw.shown[0].data.answer, null);
});

test("notification links use the top-level Duomu client, even with a viewer iframe", async () => {
  const events = [];
  const viewer = { url: "https://c.example/html-viewer.html", frameType: "nested",
    postMessage: () => assert.fail("the viewer iframe must not receive notification messages") };
  const app = { url: "https://c.example/", frameType: "top-level",
    postMessage: (message) => events.push(message.url), focus: async () => events.push("focused") };
  const sw = loadSW({ windows: [viewer, app] });
  await sw.ctx.openPage("/#/d/e7");
  assert.deepEqual(events, ["/#/d/e7", "focused"]);
  const onlyViewer = loadSW({ windows: [viewer] });
  await onlyViewer.ctx.openPage("/#/d/e7");
  assert.deepEqual(onlyViewer.opened, ["/#/d/e7"]);
});

test("a page in front of you already shows it", async () => {
  const sw = loadSW({ windows: [{ url: "https://c.example/", visibilityState: "visible", focused: true }] });
  await sw.push(dialog);
  assert.equal(sw.shown.length, 0);
  await sw.push({ ...dialog, tag: "push-test", always: true }); // the settings page's test
  assert.equal(sw.shown.length, 1);
  const bg = loadSW({ windows: [{ url: "https://c.example/", visibilityState: "hidden", focused: false }] });
  await bg.push(dialog);
  assert.equal(bg.shown.length, 1);
});

test("a bad payload still shows something (Chrome wants every push shown)", async () => {
  const sw = loadSW();
  await sw.push({});
  assert.equal(sw.shown.length, 1);
  assert.equal(sw.shown[0].title, "Duomu");
  assert.equal(sw.shown[0].renotify, false);
});

test("dynamic preview URLs stay out of the shell cache", () => {
  const { ctx } = loadSW();
  for (const mode of ["navigate", "cors", "no-cors"]) {
    assert.equal(ctx.shellKey({method: "GET", url: "https://c.example/preview/token/report.html", mode}), null);
  }
});

test("a focused standalone preview does not suppress a notification", async () => {
  const sw = loadSW({
    windows: [{url: "https://c.example/preview/token/report.html", visibilityState: "visible", focused: true}],
  });
  await sw.push(dialog);
  assert.equal(sw.shown.length, 1);
});

test("share intake accepts top-level system and same-origin navigation only", async () => {
  const sw = loadSW();
  let read = 0;
  const saved = [];
  Object.assign(sw.ctx.duomuShareStorage, {
    epoch: async () => 3,
    prune: async () => {},
    putShare: async (id, record, epoch) => { saved.push({ id, record, epoch }); return true; },
  });
  const form = new FormData();
  form.set("text", "draft material");
  const base = {
    method: "POST", mode: "navigate", url: "https://c.example/share",
    destination: "document", referrer: "", headers: new Headers(),
    formData: async () => { read++; return form; },
  };
  const dispatch = (metadata) => {
    let response;
    sw.handlers.fetch({ request: { ...base, ...metadata }, respondWith: (p) => { response = p; } });
    return response;
  };
  assert.equal(dispatch({ destination: "iframe" }), undefined);
  assert.equal(dispatch({ mode: "cors" }), undefined);
  for (const metadata of [
    { referrer: "https://other.example/" },
    { headers: new Headers({ "Sec-Fetch-Site": "same-site" }) },
  ]) {
    const denied = await dispatch(metadata);
    assert.equal(denied.headers.get("location"), "https://c.example/#/share?error=1");
  }
  assert.equal(read, 0);
  assert.equal(saved.length, 0);

  for (const referrer of ["", "about:client", "https://c.example/"]) {
    const response = await dispatch({ referrer });
    assert.equal(response.status, 303);
    assert.match(response.headers.get("location"), /#\/share\?id=/);
  }
  assert.equal(read, 3);
  assert.ok(saved.every(({ record, epoch }) => epoch === 3 && record.items[0].text === "draft material"));
});

test("a share already reading when sign-out advances the epoch cannot be stored", async () => {
  const { handlers, ctx } = loadSW();
  const form = new FormData();
  form.set("text", "draft");
  Object.assign(ctx.duomuShareStorage, {
    epoch: async () => 1,
    prune: async () => {},
    putShare: async (_key, _record, epoch) => { assert.equal(epoch, 1); return false; },
  });
  let response;
  handlers.fetch({ request: {
    method: "POST", mode: "navigate", destination: "document",
    url: "https://c.example/share", referrer: "", headers: new Headers(), formData: async () => form,
  }, respondWith: (pending) => { response = pending; } });
  assert.equal((await response).headers.get("location"), "https://c.example/#/share?error=1");
});

test("manifest.webmanifest uses network-first and updates cache when online", async () => {
  const stale = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=old00000" }] }), { status: 200 });
  const fresh = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=new11111" }] }), { status: 200 });
  let calls = 0;
  const sw = loadSW({
    shell: ["/", "/manifest.webmanifest", "/icon-512.png"],
    cacheEntries: { "/manifest.webmanifest": stale },
    fetchImpl: async (req) => { calls++; assert.equal(req.url, "https://c.example/manifest.webmanifest"); return fresh; },
  });
  let response;
  sw.handlers.fetch({
    request: { method: "GET", mode: "cors", url: "https://c.example/manifest.webmanifest" },
    respondWith: (pending) => { response = pending; },
  });
  const got = await response;
  assert.equal(calls, 1);
  assert.match(await got.text(), /v=new11111/);
  assert.match(await sw.store.get("/manifest.webmanifest").text(), /v=new11111/);
});

test("manifest.webmanifest falls back to cache when offline or server errors", async () => {
  const cachedOffline = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=cached11" }] }), { status: 200 });
  const offlineSW = loadSW({
    shell: ["/", "/manifest.webmanifest"],
    cacheEntries: { "/manifest.webmanifest": cachedOffline },
    fetchImpl: async () => { throw new TypeError("network unavailable"); },
  });
  let offlineResp;
  offlineSW.handlers.fetch({
    request: { method: "GET", mode: "cors", url: "https://c.example/manifest.webmanifest" },
    respondWith: (pending) => { offlineResp = pending; },
  });
  assert.match(await (await offlineResp).text(), /v=cached11/);

  const cachedErr = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=cached22" }] }), { status: 200 });
  const errSW = loadSW({
    shell: ["/", "/manifest.webmanifest"],
    cacheEntries: { "/manifest.webmanifest": cachedErr },
    fetchImpl: async () => new Response("restarting", { status: 503 }),
  });
  let errResp;
  errSW.handlers.fetch({
    request: { method: "GET", mode: "cors", url: "https://c.example/manifest.webmanifest" },
    respondWith: (pending) => { errResp = pending; },
  });
  assert.match(await (await errResp).text(), /v=cached22/);
  assert.equal(errSW.store.get("/manifest.webmanifest"), cachedErr);
});

test("versioned shell icons keep their query key and fall back to precached pathname offline", async () => {
  const precached = new Response("old-png", { status: 200 });
  const fresh = new Response("new-png", { status: 200 });
  const sw = loadSW({
    shell: ["/", "/icon-512.png", "/manifest.webmanifest"],
    cacheEntries: { "/icon-512.png": precached },
    fetchImpl: async (req) => {
      if (req.url.includes("v=fresh123")) return fresh;
      throw new TypeError("offline");
    },
  });
  assert.equal(sw.ctx.shellKey({ method: "GET", mode: "no-cors", url: "https://c.example/icon-512.png?v=fresh123" }), "/icon-512.png?v=fresh123");
  assert.equal(sw.ctx.shellKey({ method: "GET", mode: "no-cors", url: "https://c.example/app-icon-192.png?v=aa32743c" }), null);

  let onlineResp;
  sw.handlers.fetch({
    request: { method: "GET", mode: "no-cors", url: "https://c.example/icon-512.png?v=fresh123" },
    respondWith: (pending) => { onlineResp = pending; },
  });
  assert.equal(await (await onlineResp).text(), "new-png");
  assert.equal(await sw.store.get("/icon-512.png?v=fresh123").text(), "new-png");

  let offlineResp;
  sw.handlers.fetch({
    request: { method: "GET", mode: "no-cors", url: "https://c.example/icon-512.png?v=offline9" },
    respondWith: (pending) => { offlineResp = pending; },
  });
  assert.equal(await (await offlineResp).text(), "old-png");
});

test("manifest.webmanifest returns fresh 200 even when Cache.put rejects", async () => {
  const stale = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=probe2" }] }), { status: 200 });
  const freshWithCache = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=probe4" }] }), {
    status: 200,
    headers: { Vary: "*" },
  });
  const swWithCache = loadSW({
    shell: ["/", "/manifest.webmanifest"],
    cacheEntries: { "/manifest.webmanifest": stale },
    putImpl: async () => { throw new TypeError("Vary header contains *"); },
    fetchImpl: async () => freshWithCache,
  });
  let respWithCache;
  swWithCache.handlers.fetch({
    request: { method: "GET", mode: "cors", url: "https://c.example/manifest.webmanifest" },
    respondWith: (pending) => { respWithCache = pending; },
  });
  assert.match(await (await respWithCache).text(), /v=probe4/);
  assert.equal(swWithCache.store.get("/manifest.webmanifest"), stale);

  const freshCold = new Response(JSON.stringify({ icons: [{ src: "/app-icon-192.png?v=probe5" }] }), {
    status: 200,
    headers: { Vary: "*" },
  });
  const swCold = loadSW({
    shell: ["/", "/manifest.webmanifest"],
    putImpl: async () => { throw new TypeError("Vary header contains *"); },
    fetchImpl: async () => freshCold,
  });
  let respCold;
  swCold.handlers.fetch({
    request: { method: "GET", mode: "cors", url: "https://c.example/manifest.webmanifest" },
    respondWith: (pending) => { respCold = pending; },
  });
  assert.match(await (await respCold).text(), /v=probe5/);
});

test("non-icon precached shell and vendor assets keep pathname key even with ?v=", async () => {
  let networkCalls = 0;
  const sw = loadSW({
    shell: ["/", "/app.css", "/icon-512.png", "/manifest.webmanifest"],
    cacheEntries: {
      "/app.css": new Response("body{}", { status: 200 }),
      "/vendor/xterm.js": new Response("xterm()", { status: 200 }),
      "/icon-512.png": new Response("cached-icon", { status: 200 }),
    },
    fetchImpl: async () => { networkCalls++; return new Response("unavailable", { status: 503 }); },
  });

  for (const [url, wantKey, wantBody] of [
    ["https://c.example/app.css?v=review", "/app.css", "body{}"],
    ["https://c.example/vendor/xterm.js?v=review", "/vendor/xterm.js", "xterm()"],
  ]) {
    assert.equal(sw.ctx.shellKey({ method: "GET", mode: "no-cors", url }), wantKey);
    let resp;
    sw.handlers.fetch({
      request: { method: "GET", mode: "no-cors", url },
      respondWith: (pending) => { resp = pending; },
    });
    const got = await resp;
    assert.equal(got.status, 200);
    assert.equal(await got.text(), wantBody);
  }
  assert.equal(networkCalls, 0);

  // A versioned index icon hitting 503 falls back to its precached pathname entry.
  let iconResp;
  sw.handlers.fetch({
    request: { method: "GET", mode: "no-cors", url: "https://c.example/icon-512.png?v=restarting" },
    respondWith: (pending) => { iconResp = pending; },
  });
  const gotIcon = await iconResp;
  assert.equal(gotIcon.status, 200);
  assert.equal(await gotIcon.text(), "cached-icon");
  assert.equal(networkCalls, 1);
});

test("shell cache miss validates build via SHELL_PAGE and does not cache new HTML on 409", async () => {
  // Same build (200): fetches SHELL_PAGE with cache=reload and populates cache.
  const sameCalls = [];
  const sameSW = loadSW({
    shell: ["/", "/app-core.js"],
    fetchImpl: async (input, init) => {
      sameCalls.push([input, init]);
      return new Response("<html>same-build</html>", { status: 200 });
    },
  });
  let sameResp;
  sameSW.handlers.fetch({
    request: { method: "GET", mode: "navigate", url: "https://c.example/?pair=abc" },
    respondWith: (pending) => { sameResp = pending; },
  });
  assert.equal(await (await sameResp).text(), "<html>same-build</html>");
  assert.equal(sameCalls.length, 1);
  assert.equal(sameCalls[0][0], "/?__shell=__BUILD__");
  assert.deepEqual({ ...sameCalls[0][1] }, { cache: "reload" });
  assert.equal(await sameSW.store.get("/?__shell=__BUILD__").text(), "<html>same-build</html>");

  // Cross-version upgrade (409 on SHELL_PAGE): falls back to live req without poisoning cache.
  const upgradeCalls = [];
  const navReq = { method: "GET", mode: "navigate", url: "https://c.example/" };
  const upgradeSW = loadSW({
    shell: ["/", "/app-core.js"],
    fetchImpl: async (input, init) => {
      upgradeCalls.push([input, init]);
      if (input === "/?__shell=__BUILD__") return new Response("web build changed", { status: 409 });
      return new Response("<html>newer-build</html>", { status: 200 });
    },
  });
  let upgradeResp;
  upgradeSW.handlers.fetch({
    request: navReq,
    respondWith: (pending) => { upgradeResp = pending; },
  });
  assert.equal(await (await upgradeResp).text(), "<html>newer-build</html>");
  assert.equal(upgradeCalls.length, 2);
  assert.equal(upgradeCalls[0][0], "/?__shell=__BUILD__");
  assert.equal(upgradeCalls[1][0], navReq);
  assert.equal(upgradeSW.store.has("/?__shell=__BUILD__"), false, "old SW cache must not store newer-build HTML");

  // Non-409 error (503): returns server response directly without caching or retrying req.
  const errCalls = [];
  const errSW = loadSW({
    shell: ["/", "/app-core.js"],
    fetchImpl: async (input) => {
      errCalls.push(input);
      return new Response("restarting", { status: 503 });
    },
  });
  let errResp;
  errSW.handlers.fetch({
    request: navReq,
    respondWith: (pending) => { errResp = pending; },
  });
  assert.equal((await errResp).status, 503);
  assert.equal(errCalls.length, 1);
  assert.equal(errSW.store.has("/?__shell=__BUILD__"), false);
});
