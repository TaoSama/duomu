// The page's head asks for boot's data while the scripts load (index.html);
// api() hands each answer out once (app-hubs.js). Counts requests, not time.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { after, before, describe, test } from "node:test";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const webRoot = fileURLToPath(new URL("../../web/", import.meta.url));
const origin = "http://duomu-early-test.local";
const MIME = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".woff2": "font/woff2", ".webmanifest": "application/manifest+json" };
const STATE = { ok: true, agents: [], shells: [], machines: [] };
const SUPER = { router: { status: "idle", kind: "claude" }, workers: [], entries: [], pending: [], pinned: [], paused: false };
const OLD_TEXT = "text from before the sign-out";
const SNAP = { v: 1, sup: SUPER, local: STATE, remote: [], ext: [], hist: [], marks: {}, auto: {} };
const BODIES = { "/api/session": { ok: true }, "/api/state": STATE, "/api/super": SUPER, "/api/hubs": { hubs: [] } };
const BOOT_PATHS = Object.keys(BODIES);
BODIES["/api/super/settings"] = { settings: { worker_machine: "", worker_kind: "claude" } };

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await require(playwright).chromium.launch(options);
});
after(async () => { await browser?.close(); });

const STORAGE_FULL = "the test's storage is full";
// answer(path, nth) returns "abort", a status, undefined for a normal answer,
// or a promise: the answer is what it was when asked, sent once that resolves
// (to a status, if not 200).
async function open(t, { hash = "", query = "", snap = null, answer = () => undefined, scriptGate = null, superBody = SUPER, noChannel = false, prepare, account = () => "first" } = {}) {
  const context = await browser.newContext({ serviceWorkers: "block" });
  t.after(() => context.close());
  const calls = [], errors = [];
  const bodyOf = (path) => path === "/api/super" ? (typeof superBody === "function" ? superBody() : superBody)
    : path === "/api/session" ? { ok: true, account: account() } : BODIES[path];
  await context.route("**/*", async (route) => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin !== origin) return route.abort();
    if (url.pathname.startsWith("/api/")) {
      const nth = calls.filter((c) => c.path === url.pathname).length;
      calls.push({ path: url.pathname, url: url.pathname + url.search, method: req.method() });
      if (url.pathname === "/api/events") return; // stays pending: a broken stream makes the page check its session
      const verdict = answer(url.pathname, nth);
      if (verdict === "abort") return route.abort("connectionreset").catch(() => {});
      if (verdict === "hang") return;
      if (verdict?.then) {
        const body = JSON.stringify(bodyOf(url.pathname));
        return route.fulfill({ status: await verdict || 200, contentType: "application/json", body }).catch(() => {});
      }
      const status = verdict || 200;
      const body = status === 401 ? { error: "unauthorized" } : status !== 200 ? { error: "busy" } : bodyOf(url.pathname) ?? { items: [], sessions: [], kinds: [], models: [], aliases: [], machines: [] };
      return route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) }).catch(() => {});
    }
    const file = normalize(join(webRoot, decodeURIComponent(url.pathname.slice(1)) || "index.html"));
    if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) return route.fulfill({ status: 404, body: "" });
    if (scriptGate && url.pathname === "/app-hubs.js") await (typeof scriptGate === "function" ? scriptGate() : scriptGate);
    return route.fulfill({ status: 200, contentType: MIME[extname(file)] || "application/octet-stream", body: readFileSync(file) });
  });
  await context.addInitScript((value) => {
    localStorage.setItem("duomu.lang", '"zh"');
    if (value && !sessionStorage.getItem("seeded")) localStorage.setItem("duomu.snap", JSON.stringify(value));
    sessionStorage.setItem("seeded", "1");
  }, snap);
  await prepare?.(context);
  const page = await context.newPage();
  if (noChannel) await page.addInitScript(() => { delete window.BroadcastChannel; });
  page.on("pageerror", (err) => { if (err.message !== STORAGE_FULL) errors.push(err.message); });
  await page.goto(`${origin}/${query}${hash}`, { waitUntil: "commit" });
  const count = (path) => calls.filter((c) => c.path === path).length;
  return { context, page, calls, errors, count };
}
const appShown = (page) => page.waitForFunction(() => document.querySelector("#app")?.hidden === false && document.querySelector("#login")?.hidden !== false);
const loginShown = (page) => page.waitForFunction(() => document.querySelector("#login")?.hidden === false);

test("boot reuses every early answer, with or without a snapshot and on any route", async (t) => {
  for (const [hash, snap, startup] of [["", null, true], ["#/duomu", null, true], ["#/collie", null, true], ["#/settings", null, false], ["", SNAP, false]]) {
    const run = await open(t, { hash, snap });
    await appShown(run.page);
    await run.page.waitForFunction(() => globalThis.duomuEarlyAPI === null);
    for (const path of BOOT_PATHS) assert.equal(run.count(path), 1, `${path} at "${hash}" snapshot=${!!snap}`);
    assert.equal(run.calls.find((c) => c.path === "/api/super").url, "/api/super?workers=summary" + (startup ? "&startup=1" : ""));
    assert.deepEqual(run.errors, []);
  }
});

test("answers that arrive before the scripts are kept for boot", async (t) => {
  let release;
  const run = await open(t, { scriptGate: new Promise((resolve) => { release = resolve; }) });
  await run.page.waitForFunction(async () => {
    const early = globalThis.duomuEarlyAPI;
    return early?.size === 4 && (await Promise.all([...early.values()].map((e) => e.res))).every((r) => r.ok);
  });
  release();
  await appShown(run.page);
  for (const path of BOOT_PATHS) assert.equal(run.count(path), 1, path);
});

test("a signed-out page goes to the login form without asking twice", async (t) => {
  const run = await open(t, { answer: () => 401 });
  await loginShown(run.page);
  assert.equal(await run.page.evaluate(() => document.querySelector("#app").hidden), true);
  assert.equal(run.count("/api/session"), 1);
  assert.deepEqual(run.errors, []);
});

test("an expired sign-in drops the snapshot it was drawn from", async (t) => {
  const run = await open(t, { snap: SNAP, answer: () => 401 });
  await loginShown(run.page);
  assert.equal(await run.page.evaluate(() => localStorage.getItem("duomu.snap")), null);
  assert.equal(await run.page.evaluate(() => document.querySelector("#app").hidden), true);
  assert.equal(run.count("/api/session"), 1);
});

test("signing in after an early 401 asks again instead of reusing it", async (t) => {
  let signedIn = false;
  const run = await open(t, { answer: (path) => (path === "/api/login" || signedIn ? undefined : 401) });
  await loginShown(run.page);
  signedIn = true;
  await run.page.evaluate(() => { document.querySelector("#login-token").value = "token"; document.querySelector("#login-form").requestSubmit(); });
  await appShown(run.page);
  assert.equal(run.count("/api/session"), 2);
});

test("a dropped early request is sent again at once", async (t) => {
  const run = await open(t, { answer: (path, nth) => (BOOT_PATHS.includes(path) && nth === 0 ? "abort" : undefined) });
  await appShown(run.page);
  for (const path of BOOT_PATHS) assert.equal(run.count(path), 2, path);
  assert.equal(await run.page.evaluate(() => document.querySelector("#boot-screen")?.hidden !== false), true);
});

test("a hub that is restarting still goes through boot's own retry", async (t) => {
  const run = await open(t, { answer: (path, nth) => (path === "/api/session" && nth === 0 ? 503 : undefined) });
  await appShown(run.page);
  assert.equal(run.count("/api/session"), 2);
});

test("a stalled early request is abandoned by boot's timeout", async (t) => {
  const run = await open(t, { answer: (path, nth) => (path === "/api/session" && nth === 0 ? "hang" : undefined) });
  await run.page.waitForFunction(() => globalThis.duomuEarlyAPI === null);
  await appShown(run.page);
  assert.equal(run.count("/api/session"), 2);
});

test("a sign-in link signs in before anything is asked for", async (t) => {
  const run = await open(t, { query: "?t=token" });
  await appShown(run.page);
  assert.equal(run.calls[0].path, "/api/login");
  assert.equal(run.count("/api/session"), 1);
});

const chat = (text) => ({ ...SUPER, entries: [{ id: "e1", role: "collie", thread: "chat:main", text, at: "2026-01-02T03:04:05Z" }] });
const earlyArrived = (page) => page.waitForFunction(async () => {
  const early = globalThis.duomuEarlyAPI;
  return early?.size === 4 && (await Promise.all([...early.values()].map((e) => e.res))).every((r) => r.ok);
});
async function askedAgain(run, path = "/api/session", times = 2) {
  for (const end = Date.now() + 8000; run.count(path) < times; await run.page.waitForTimeout(25)) {
    assert.ok(Date.now() < end, `boot asked for ${path} again`);
  }
}
async function showsNothingOld(page) {
  await page.waitForTimeout(500);
  assert.equal(await page.evaluate(() => document.querySelector("#app").hidden), true);
  assert.equal((await page.evaluate(() => document.body.textContent)).includes(OLD_TEXT), false);
}

// Tabs of an older version only announce the sign-out, once, while this page still loads its scripts.
for (const announce of ["BroadcastChannel", "storage"]) {
  test(`a sign-out in another tab while the scripts load voids the early answers (${announce})`, async (t) => {
    let release, signedOut = false;
    const run = await open(t, {
      noChannel: announce === "storage", superBody: chat(OLD_TEXT),
      scriptGate: new Promise((resolve) => { release = resolve; }),
      answer: () => (signedOut ? "hang" : undefined),
    });
    await earlyArrived(run.page);
    signedOut = true;
    const other = await run.context.newPage();
    await other.goto(`${origin}/icon.svg`);
    await other.evaluate((how) => {
      if (how === "BroadcastChannel") new BroadcastChannel("duomu-drafts").postMessage({ key: null });
      else localStorage.setItem("duomu.compose-change", JSON.stringify({ key: null, id: "1" }));
    }, announce);
    await run.page.waitForTimeout(200);
    release();
    await askedAgain(run);
    await showsNothingOld(run.page);
    for (const path of BOOT_PATHS) assert.equal(run.count(path), 2, path);
  });
}

// The real button, with the message never arriving: the changed sign-in is enough.
test("signing out voids another tab's early answers before the message is sent", async (t) => {
  let release, gated = false, signedOut = false;
  const run = await open(t, {
    superBody: chat(OLD_TEXT),
    scriptGate: () => gated && new Promise((resolve) => { release = resolve; }),
    answer: (path) => { if (path === "/api/logout") signedOut = true; else if (signedOut) return "hang"; },
  });
  await appShown(run.page);
  gated = true;
  const loading = await run.context.newPage();
  await loading.goto(`${origin}/`, { waitUntil: "commit" });
  await earlyArrived(loading);
  await run.page.evaluate(() => {
    BroadcastChannel.prototype.postMessage = () => {};
    document.querySelector("#logout").click();
  });
  await loading.waitForFunction(() => localStorage.getItem("duomu.auth-gen"));
  const before = run.count("/api/session");
  gated = false;
  release();
  await askedAgain(run, "/api/session", before + 1);
  await showsNothingOld(loading);
});

test("an early answer that arrives after a sign-out is not shown", async (t) => {
  let arrive, signedOut = false;
  const late = new Promise((resolve) => { arrive = resolve; });
  const run = await open(t, { superBody: chat(OLD_TEXT), answer: () => (signedOut ? "hang" : late) });
  await run.page.waitForFunction(() => globalThis.duomuEarlyAPI === null); // boot is waiting for them
  signedOut = true;
  await run.page.evaluate(() => localStorage.setItem("duomu.auth-gen", '"other"'));
  arrive();
  await askedAgain(run);
  await showsNothingOld(run.page);
});

test("signing in to another account in one tab shows only that account in a loading one", async (t) => {
  let release, gated = false, body = chat(OLD_TEXT);
  const run = await open(t, { superBody: () => body, scriptGate: () => gated && new Promise((resolve) => { release = resolve; }) });
  await appShown(run.page);
  gated = true;
  const loading = await run.context.newPage();
  await loading.goto(`${origin}/#/duomu`, { waitUntil: "commit" });
  await earlyArrived(loading);
  await run.page.evaluate(() => dispatchEvent(new Event("pagehide"))); // leaves a snapshot of the first account
  assert.ok(await run.page.evaluate((text) => localStorage.getItem("duomu.snap")?.includes(text), OLD_TEXT));
  // Sign out, then in as the other account, all while that tab still loads.
  const seen = [];
  loading.on("console", (m) => { if (m.text().startsWith("seen-old")) seen.push(m.text()); });
  await loading.evaluate((text) => {
    new MutationObserver(() => { if (document.body?.textContent.includes(text)) console.log("seen-old"); }).observe(document, { childList: true, subtree: true, characterData: true });
  }, OLD_TEXT);
  body = chat("the second account");
  gated = false;
  await Promise.all([run.page.waitForNavigation(), run.page.evaluate(() => document.querySelector("#logout").click())]);
  await appShown(run.page);
  release();
  await loading.locator("#super-thread", { hasText: "the second account" }).waitFor();
  assert.deepEqual(seen, []);
  assert.equal((await run.page.evaluate(() => JSON.stringify({ ...localStorage }))).includes(OLD_TEXT), false);
});

// Another tab signs in with a link, no sign-out first, while this one boots.
async function signInElsewhere(run) {
  const other = await run.context.newPage();
  await other.goto(`${origin}/?t=other#/duomu`);
  await other.locator("#super-thread", { hasText: "the second account" }).waitFor();
  return other;
}
async function watchForOld(context, seen) {
  await context.exposeFunction("sawOld", () => seen.push("old text"));
  await context.addInitScript((text) => {
    new MutationObserver(() => {
      if (document.querySelector("#app")?.hidden === false && document.querySelector("#super-thread")?.textContent.includes(text)) globalThis.sawOld();
    }).observe(document, { childList: true, subtree: true, characterData: true, attributes: true });
  }, OLD_TEXT);
}
for (const status of [401, 200]) {
  test(`a chat that came before another tab signed in is not shown once the session answers ${status}`, async (t) => {
    let settle, body = chat(OLD_TEXT), first = true;
    const session = new Promise((resolve) => { settle = resolve; }), seen = [];
    const run = await open(t, {
      hash: "#/duomu", superBody: () => body, prepare: (context) => watchForOld(context, seen), account: () => (body.entries[0].text === OLD_TEXT ? "first" : "second"),
      answer: (path) => { if (path === "/api/session" && first) { first = false; return session; } },
    });
    await run.page.waitForFunction(() => globalThis.duomuEarlyAPI === null); // boot has the chat and waits for the session
    await run.page.waitForTimeout(200);
    body = chat("the second account");
    await signInElsewhere(run);
    settle(status);
    await run.page.locator("#super-thread", { hasText: "the second account" }).waitFor();
    await run.page.waitForTimeout(500);
    assert.deepEqual(seen, []);
    assert.equal(await run.page.evaluate(() => document.querySelector("#login").hidden), true);
    assert.equal((await run.page.evaluate(() => document.body.textContent + JSON.stringify({ ...localStorage }))).includes(OLD_TEXT), false);
  });
}

test("a chat whose body ends after another tab signed in is not shown", async (t) => {
  let body = chat(OLD_TEXT);
  const seen = [];
  const run = await open(t, { hash: "#/duomu", superBody: () => body, account: () => (body.entries[0].text === OLD_TEXT ? "first" : "second"), prepare: async (context) => {
    await watchForOld(context, seen);
    // The first tab's first chat: headers at once, the body when let go.
    await context.addInitScript(() => {
      if (location.search) sessionStorage.setItem("held", "1"); // the other tab
      if (sessionStorage.getItem("held")) return;
      const json = Response.prototype.json;
      Response.prototype.json = async function () {
        const value = await json.call(this);
        if (new URL(this.url).pathname === "/api/super" && !sessionStorage.getItem("held")) {
          sessionStorage.setItem("held", "1");
          await new Promise((resolve) => { globalThis.endBody = resolve; });
        }
        return value;
      };
    });
  } });
  await run.page.waitForFunction(() => globalThis.endBody);
  body = chat("the second account");
  await signInElsewhere(run);
  await run.page.evaluate(() => globalThis.endBody?.()).catch(() => {}); // it may be loading again already
  await run.page.locator("#super-thread", { hasText: "the second account" }).waitFor();
  await run.page.waitForTimeout(500);
  assert.deepEqual(seen, []);
});

test("a sign-in that finds the storage full still voids another tab's early answers", async (t) => {
  let release, gated = false, body = chat(OLD_TEXT);
  const run = await open(t, {
    superBody: () => body, account: () => (body.entries[0].text === OLD_TEXT ? "first" : "second"),
    scriptGate: () => gated && new Promise((resolve) => { release = resolve; }),
    // The snapshot takes all the room there is.
    prepare: (context) => context.addInitScript((message) => {
      const { setItem } = Storage.prototype;
      Storage.prototype.setItem = function (key, value) {
        if (key === "duomu.auth-gen" && this.getItem("duomu.snap")) throw new DOMException(message, "QuotaExceededError");
        return setItem.call(this, key, value);
      };
    }, STORAGE_FULL),
  });
  await appShown(run.page);
  gated = true;
  const loading = await run.context.newPage();
  await loading.goto(`${origin}/#/duomu`, { waitUntil: "commit" });
  await earlyArrived(loading);
  await run.page.evaluate(() => dispatchEvent(new Event("pagehide"))); // leaves a snapshot
  assert.ok(await run.page.evaluate(() => localStorage.getItem("duomu.snap")));
  body = chat("the second account");
  gated = false;
  await run.page.evaluate(() => { document.querySelector("#login-token").value = "token"; document.querySelector("#login-form").requestSubmit(); });
  await run.page.waitForFunction(() => !localStorage.getItem("duomu.snap"), null, { timeout: 8000 });
  assert.equal(await loading.evaluate(() => globalThis.duomuEarlyAPI.stale()), true);
  release();
  await loading.locator("#super-thread", { hasText: "the second account" }).waitFor({ timeout: 8000 });
});

test("a snapshot on screen goes away when another tab signs in before boot is done", async (t) => {
  let body = chat("the second account");
  const old = { ...SNAP, sup: chat(OLD_TEXT) };
  const run = await open(t, { hash: "#/duomu", snap: old, superBody: () => body, answer: (path, nth) => (path === "/api/session" && nth === 0 ? "hang" : undefined) });
  await run.page.locator("#super-thread", { hasText: OLD_TEXT }).waitFor();
  await run.page.evaluate(() => sessionStorage.setItem("stays", "1"));
  const other = await run.context.newPage();
  await other.addInitScript(() => sessionStorage.setItem("seeded", "1"));
  await other.goto(`${origin}/?t=other#/duomu`);
  await run.page.locator("#super-thread", { hasText: "the second account" }).waitFor();
  assert.equal((await run.page.evaluate(() => document.body.textContent + JSON.stringify({ ...localStorage }))).includes(OLD_TEXT), false);
});

test("a page still showing the previous account leaves no snapshot for the next one", async (t) => {
  let body = chat(OLD_TEXT);
  const run = await open(t, { hash: "#/duomu", superBody: () => body });
  await run.page.locator("#super-thread", { hasText: OLD_TEXT }).waitFor();
  await run.page.evaluate(() => dispatchEvent(new Event("pagehide")));
  assert.ok(await run.page.evaluate((text) => localStorage.getItem("duomu.snap")?.includes(text), OLD_TEXT));
  body = chat("the second account");
  await signInElsewhere(run);
  await run.page.evaluate(() => dispatchEvent(new Event("pagehide")));
  assert.equal(await run.page.evaluate((text) => !!localStorage.getItem("duomu.snap")?.includes(text), OLD_TEXT), false);
});

// Where drafts cannot be stored, the page holds the only copy.
const storages = {
  "drafts stored": undefined,
  "no IndexedDB": (context) => context.addInitScript(() => Object.defineProperty(window, "indexedDB", { value: undefined })),
  "storage full": (context) => context.addInitScript((message) => {
    const put = IDBObjectStore.prototype.put;
    IDBObjectStore.prototype.put = function (...args) {
      if (this.name.startsWith("draft")) throw new DOMException(message, "QuotaExceededError");
      return put.apply(this, args);
    };
  }, STORAGE_FULL),
};
// A page drawn from its snapshot takes text while its session is still on the way.
async function typeWhileStarting(t, prepare) {
  const now = { account: "first", body: chat("the first account's chat"), hold: null };
  const run = await open(t, { hash: "#/duomu", prepare, superBody: () => now.body, account: () => now.account, answer: (path) => (path === "/api/session" && now.hold) || undefined });
  await run.page.locator("#super-thread", { hasText: "the first account's chat" }).waitFor();
  await run.page.waitForTimeout(300);
  await run.page.evaluate(() => dispatchEvent(new Event("pagehide")));
  let settle;
  now.hold = new Promise((resolve) => { settle = resolve; });
  await run.page.reload({ waitUntil: "commit" });
  await run.page.locator("#super-thread", { hasText: "the first account's chat" }).waitFor();
  await run.page.evaluate(() => { globalThis.samePage = true; });
  await run.page.locator("#super-input").fill("not sent yet");
  await run.page.waitForTimeout(600); // past the draft's save delay
  now.hold = null;
  return { ...run, now, settle };
}
const signInWithLink = async (run, text) => {
  const other = await run.context.newPage();
  await other.goto(`${origin}/?t=token#/duomu`);
  await other.locator("#super-thread", { hasText: text }).waitFor();
  return other;
};
for (const [storage, prepare] of Object.entries(storages)) {
  test(`the same account signing in elsewhere during a start keeps the page and its unsent text (${storage})`, async (t) => {
    const run = await typeWhileStarting(t, prepare);
    run.now.body = chat("new since");
    await signInWithLink(run, "new since");
    run.settle();
    await run.page.locator("#super-thread", { hasText: "new since" }).waitFor();
    await run.page.waitForTimeout(500);
    assert.equal(await run.page.evaluate(() => globalThis.samePage), true);
    assert.equal(await run.page.locator("#super-input").inputValue(), "not sent yet");
    assert.deepEqual(run.errors, []);
  });

  test(`another account signing in elsewhere during a start does not get the unsent text (${storage})`, async (t) => {
    const run = await typeWhileStarting(t, prepare);
    run.now.account = "second";
    run.now.body = chat("the second account");
    const other = await signInWithLink(run, "the second account");
    run.settle();
    await run.page.locator("#super-thread", { hasText: "the second account" }).waitFor();
    await run.page.waitForTimeout(500);
    assert.equal(await run.page.evaluate(() => globalThis.samePage), undefined);
    for (const page of [run.page, other]) {
      await page.reload();
      await page.locator("#super-thread", { hasText: "the second account" }).waitFor();
      await page.waitForTimeout(300);
      assert.equal(await page.locator("#super-input").inputValue(), "");
      assert.equal((await page.evaluate(() => document.body.textContent + JSON.stringify({ ...localStorage }))).includes("the first account"), false);
    }
  });
}

// Mostly waiting, each in a context of its own: four at a time.
describe("stored drafts", { concurrency: 4 }, () => {
  // Stored drafts must not come back once somebody else signed in, whatever goes
  // wrong on the way.
  const failing = (context) => context.addInitScript((message) => {
    const { clear } = IDBObjectStore.prototype, { setItem } = Storage.prototype;
    IDBObjectStore.prototype.clear = function () {
      const request = clear.call(this);
      if (localStorage.getItem("test.fail-clearing")) request.addEventListener("success", () => this.transaction.abort(), { once: true });
      return request;
    };
    Storage.prototype.setItem = function (key, value) {
      if (key === "duomu.account" && localStorage.getItem("test.fail-account")) throw new DOMException(message, "QuotaExceededError");
      return setItem.call(this, key, value);
    };
  }, STORAGE_FULL);
  for (const [name, account, flags] of [
    ["nothing fails", "second", []],
    ["clearing them is cut short", "second", ["test.fail-clearing"]],
    ["this browser lost the old id and cannot store the new one", "second", ["test.fail-account"]],
    ["the hub does not say who it is", null, []],
    ["the hub does not say and clearing is cut short", null, ["test.fail-clearing"]],
  ]) {
    test(`somebody else signing in by a link does not get stored drafts: ${name}`, async (t) => {
      const now = { account: "first", body: chat("the first account's chat") };
      const { page, errors } = await open(t, { hash: "#/duomu", prepare: failing, superBody: () => now.body, account: () => now.account });
      const see = (text) => page.locator("#super-thread", { hasText: text }).waitFor();
      await see("the first account's chat");
      await page.waitForTimeout(300);
      await page.locator("#super-input").fill("not sent yet");
      await page.waitForTimeout(600); // past the draft's save delay
      await page.reload();
      await page.waitForFunction(() => document.querySelector("#super-input")?.value === "not sent yet");
      await page.evaluate((flags) => {
        for (const flag of flags) localStorage.setItem(flag, "1");
        if (flags.includes("test.fail-account")) localStorage.removeItem("duomu.account");
      }, flags);
      Object.assign(now, { account, body: chat("the second account") });
      await page.goto(`${origin}/?t=token#/duomu`);
      for (let load = 0; load < 3; load++) {
        await see("the second account");
        await page.waitForTimeout(700);
        assert.equal(await page.locator("#super-input").inputValue(), "", `load ${load}`);
        await page.reload();
      }
      assert.deepEqual(errors, []);
    });
  }

  test("an older build's draft stays with the signed-in account and is cleared for the next one", async (t) => {
    const now = { account: "first", body: chat("the first account's chat") };
    const { page, errors } = await open(t, { hash: "#/duomu", superBody: () => now.body, account: () => now.account });
    await page.locator("#super-thread", { hasText: now.body.entries[0].text }).waitFor();
    await page.waitForTimeout(300);
    await page.locator("#super-input").fill("from the older build");
    await page.waitForTimeout(600); // past the draft's save delay
    await page.evaluate(() => new Promise((resolve, reject) => {
      for (const key of ["duomu.account", "duomu.drafts-adopter"]) localStorage.removeItem(key);
      const request = indexedDB.open("collie-compose");
      request.onerror = () => reject(request.error);
      request.onsuccess = () => {
        const tx = request.result.transaction("composeSession", "readwrite");
        tx.objectStore("composeSession").delete("owner");
        tx.oncomplete = () => { request.result.close(); resolve(); };
      };
    }));
    for (let load = 0; load < 2; load++) {
      await page.reload();
      await page.waitForFunction(() => document.querySelector("#super-input")?.value === "from the older build");
    }
    Object.assign(now, { account: "second", body: chat("the second account") });
    await page.goto(`${origin}/?t=token#/duomu`);
    await page.locator("#super-thread", { hasText: "the second account" }).waitFor();
    await page.waitForTimeout(700);
    assert.equal(await page.locator("#super-input").inputValue(), "");
    assert.deepEqual(errors, []);
  });
});

test("the account changing twice during a start shows only the last one", async (t) => {
  const run = await typeWhileStarting(t);
  const bare = await run.context.newPage();
  await bare.goto(`${origin}/icon.svg`);
  const settles = [run.settle];
  for (const name of ["second", "third"]) {
    run.now.account = name;
    run.now.body = chat(`the ${name} account`);
    run.now.hold = name === "second" ? new Promise((resolve) => { settles.push(resolve); }) : null;
    const asked = run.count("/api/session");
    await bare.evaluate((gen) => localStorage.setItem("duomu.auth-gen", JSON.stringify(gen)), name); // as signing in does
    await askedAgain(run, "/api/session", asked + 1);
  }
  for (const settle of settles) settle();
  await run.page.locator("#super-thread", { hasText: "the third account" }).waitFor();
  await run.page.waitForTimeout(500);
  assert.equal((await run.page.evaluate(() => document.body.textContent)).match(/the (first|second) account/), null);
  assert.equal(await run.page.locator("#super-input").inputValue(), "");
});
