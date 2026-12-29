// The page's head asks for boot's data while the scripts load (index.html);
// api() hands each answer out once (app-hubs.js). Counts requests, not time.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { extname, join, normalize } from "node:path";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";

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

// answer(path, nth) returns "abort", a status, or undefined for a normal answer.
async function open(t, { hash = "", query = "", snap = null, answer = () => undefined, scriptGate = null, superBody = SUPER, noChannel = false } = {}) {
  const context = await browser.newContext({ serviceWorkers: "block" });
  t.after(() => context.close());
  const calls = [], errors = [];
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
      if (verdict?.then) { await verdict; return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(url.pathname === "/api/super" ? superBody : BODIES[url.pathname]) }).catch(() => {}); }
      const status = verdict || 200;
      const body = status === 401 ? { error: "unauthorized" } : status !== 200 ? { error: "busy" } : url.pathname === "/api/super" ? (typeof superBody === "function" ? superBody() : superBody) : BODIES[url.pathname] ?? { items: [], sessions: [], kinds: [], models: [], aliases: [] };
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
  const page = await context.newPage();
  if (noChannel) await page.addInitScript(() => { delete window.BroadcastChannel; });
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${origin}/${query}${hash}`, { waitUntil: "commit" });
  const count = (path) => calls.filter((c) => c.path === path).length;
  return { context, page, calls, errors, count };
}
const appShown = (page) => page.waitForFunction(() => document.querySelector("#app")?.hidden === false && document.querySelector("#login")?.hidden !== false);
const loginShown = (page) => page.waitForFunction(() => document.querySelector("#login")?.hidden === false);

test("boot reuses every early answer, with or without a snapshot and on any route", async (t) => {
  for (const [hash, snap, startup] of [["", null, true], ["#/collie", null, true], ["#/settings", null, false], ["", SNAP, false]]) {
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
  await loading.goto(`${origin}/#/collie`, { waitUntil: "commit" });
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
