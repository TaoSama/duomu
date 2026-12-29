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
async function open(t, { hash = "", query = "", snap = null, answer = () => undefined, scriptGate = null } = {}) {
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
      const status = verdict || 200;
      const body = status === 401 ? { error: "unauthorized" } : status !== 200 ? { error: "busy" } : BODIES[url.pathname] ?? { items: [], sessions: [], kinds: [], models: [], aliases: [] };
      return route.fulfill({ status, contentType: "application/json", body: JSON.stringify(body) }).catch(() => {});
    }
    const file = normalize(join(webRoot, decodeURIComponent(url.pathname.slice(1)) || "index.html"));
    if (!file.startsWith(webRoot) || !existsSync(file) || !statSync(file).isFile()) return route.fulfill({ status: 404, body: "" });
    if (scriptGate && url.pathname === "/app-hubs.js") await scriptGate;
    return route.fulfill({ status: 200, contentType: MIME[extname(file)] || "application/octet-stream", body: readFileSync(file) });
  });
  await context.addInitScript((value) => {
    localStorage.setItem("duomu.lang", '"zh"');
    if (value && !sessionStorage.getItem("seeded")) localStorage.setItem("duomu.snap", JSON.stringify(value));
    sessionStorage.setItem("seeded", "1");
  }, snap);
  const page = await context.newPage();
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${origin}/${query}${hash}`, { waitUntil: "commit" });
  const count = (path) => calls.filter((c) => c.path === path).length;
  return { page, calls, errors, count };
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
