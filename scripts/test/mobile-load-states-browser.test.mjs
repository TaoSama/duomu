// What a page says while it loads or cannot reach the hub:
// - a lost connection reads in the page's language, not the browser's "Failed to fetch"
// - the knowledge base shows it is loading instead of a blank page
// - an ended session that failed to load can be retried in place
// - the knowledge map opens without a blank side while the other side is cut off
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const PHONE = { width: 390, height: 844, mobile: true };
const FOLDABLE = { width: 710, height: 790, mobile: true };
const LOST = { "zh-CN": "连不上 hub，请检查网络后重试", "en-US": "Can't reach the hub. Check your connection and try again" };
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

// Start on a page that needs nothing, break the API, then open the page under test.
async function withPage(options, hash, mode, run) {
  const { context, page } = await openDemoPage(browser, { ...options, hash: "#/changelog" });
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  try {
    await page.evaluate((state) => {
      const real = window.fetch;
      window.apiMode = state;
      window.fetch = async (...args) => {
        if (!String(args[0]?.url || args[0]).includes("/api/") || window.apiMode === "up") return real(...args);
        if (window.apiMode === "lost") throw new TypeError("Failed to fetch");
        return new Promise(() => {});
      };
    }, mode);
    await page.evaluate((to) => { location.hash = to; }, hash);
    await run(page);
    assert.deepEqual(errors, [], "no page errors");
  } finally { await context.close(); }
}

for (const [locale, text] of Object.entries(LOST)) {
  test(`${locale}: a lost connection reads in the page's language`, () => withPage({ ...PHONE, locale }, "#/auto/kb", "lost", async (page) => {
    await page.locator("#auto-body .kb-empty").getByText(text, { exact: true }).waitFor({ state: "visible" });
    assert.equal(await page.getByText("Failed to fetch").filter({ visible: true }).count(), 0);
  }));
}

test("the knowledge base shows that it is loading", () => withPage(PHONE, "#/auto/kb", "loading", async (page) => {
  await page.locator('#auto-body [role="status"]').first().waitFor({ state: "visible" });
}));

const GONE = "这条记录已经不在了";

// Opens a page whose requests can be lost from the first one on: the list of
// ended sessions is asked for while the page starts.
async function openLossy(page, hash, lost) {
  await page.addInitScript((path) => {
    localStorage.removeItem("duomu.snap"); // it brings the list back
    window.lost = path;
    window.asked = [];
    let real = window.fetch;
    // The demo wraps fetch several times: each read is bound to what is there by then.
    const lossy = (send) => async (...args) => {
      const url = String(args[0]?.url || args[0]);
      if (window.xyz && url.endsWith("/api/hubs")) return Response.json({ hubs: [{ key: "xyz", name: "xyz", url: "https://xyz.test", token: "t" }] });
      if (url.startsWith("https://xyz.test/api/history")) return window.xyz.sessions ? Response.json({ sessions: window.xyz.sessions }) : Response.json({ error: "busy" }, { status: 503 });
      const drop = () => {
        if (!window.lost || !url.includes(window.lost)) return;
        window.failures = (window.failures || 0) + 1;
        throw new TypeError("Failed to fetch");
      };
      drop();
      const res = await send(...args);
      drop(); // the connection also takes the answers still on their way
      if (!/\/api\/(history|external|transcript)(\?|$)/.test(url)) return res;
      window.asked.push(new URL(url, location.href).pathname);
      if (url.includes("/api/transcript")) return Response.json({ messages: [{ role: "user", text: "图片懒加载做好了吗" }], earlier: 0 });
      if (url.includes("/api/history") && window.endedSessions) return Response.json({ sessions: window.endedSessions });
      return url.includes("/api/external") && window.liveSessions ? Response.json({ sessions: window.liveSessions }) : res;
    };
    Object.defineProperty(window, "fetch", { get: () => lossy(real), set: (value) => { real = value; } });
  }, lost);
  await page.evaluate((to) => { location.hash = to; }, hash);
  await page.reload();
}

// The page refreshes both lists by itself every few seconds; here it does so sooner.
const refreshSooner = (page) => page.addInitScript(() => {
  const every = window.setInterval;
  window.setInterval = (run, ms, ...args) => every(run, ms === 3000 ? 200 : ms, ...args);
});

// The list of ended sessions says which transcript to read, so either one can fail to load.
for (const lost of ["/api/history", "/api/transcript"]) {
  test(`an ended session can be retried in place when ${lost} is lost`, () => withPage(PHONE, "#/changelog", "up", async (page) => {
    await openLossy(page, "#/h/h2", lost);
    const thread = page.locator("#x-thread");
    await thread.locator(".thread-empty").getByText(LOST["zh-CN"], { exact: true }).waitFor({ state: "visible" });
    assert.equal(await page.getByText(GONE).filter({ visible: true }).count(), 0, "not reported as gone");
    const read = () => page.evaluate(() => window.asked.filter((path) => path === "/api/transcript").length);
    assert.equal(await read(), 0, "nothing was read yet");
    await page.evaluate(() => { window.lost = ""; });
    await thread.locator(".thread-empty button").click();
    await thread.getByText("图片懒加载做好了吗").waitFor({ state: "visible" });
    assert.ok(await read() > 0, "the transcript was read again");
    assert.equal(await page.getByText(LOST["zh-CN"]).filter({ visible: true }).count(), 0);
  }));
}

test("a session known to be gone still says so after a later refresh fails", () => withPage(PHONE, "#/changelog", "up", async (page) => {
  await refreshSooner(page);
  await openLossy(page, "#/h/no-such-history", "");
  const gone = page.locator("#x-note").getByText(GONE);
  await gone.waitFor({ state: "visible" });
  // One list fails, then the other one brings something new, which draws the header again.
  await page.evaluate(() => {
    window.lost = "/api/history";
    window.failures = 0;
  });
  await page.waitForFunction(() => window.failures > 0);
  await page.evaluate(() => { window.liveSessions = []; window.asked = []; });
  await page.waitForFunction(() => window.asked.filter((path) => path === "/api/external").length > 1);
  assert.equal(await gone.isVisible(), true, "still reported as gone");
}));

const ENDED = (id) => ({ id, kind: "claude", cwd: "/tmp/" + id, name: id, session: "session-" + id, ended: "2026-12-30T10:00:00Z", machine: "" });

// The connection comes back by itself, and the list says the session is no longer there.
for (const [name, lists] of [
  ["right away", [["b"]]],
  ["after having listed it", [["a", "b"], ["b"]]],
]) {
  test(`a session that could not be loaded is reported gone once the list is back without it, ${name}`, () => withPage(PHONE, "#/changelog", "up", async (page) => {
    await refreshSooner(page);
    await page.addInitScript((b) => { window.endedSessions = [b]; }, ENDED("b"));
    await openLossy(page, "#/h/a", "/api/history");
    const lost = page.locator("#x-thread").getByText(LOST["zh-CN"], { exact: true });
    await lost.waitFor({ state: "visible" });
    // Another session opens fine in between; going back, the list is lost again.
    await page.evaluate(() => { window.lost = ""; location.hash = "#/h/b"; });
    await page.locator("#x-thread").getByText("图片懒加载做好了吗").waitFor({ state: "visible" });
    await page.evaluate(() => { window.lost = "/api/history"; location.hash = "#/h/a"; });
    await lost.waitFor({ state: "visible" });
    assert.equal(await page.getByText(GONE).filter({ visible: true }).count(), 0, "not reported as gone");
    for (const ids of lists) {
      await page.evaluate((rows) => { window.endedSessions = rows; window.lost = ""; }, ids.map(ENDED));
      if (ids.includes("a")) await page.locator("#x-name").getByText("a", { exact: true }).waitFor({ state: "visible" });
    }
    await page.locator("#x-note").getByText(GONE).waitFor({ state: "visible" });
    assert.equal(await lost.count(), 0, "the connection error is gone too");
  }));
}

// Another computer's sessions are in the list only while that computer answers: "a!xyz"
// is session a of computer xyz. Without its list nobody knows whether a is gone.
async function addComputer(page) {
  await page.addInitScript(() => {
    window.xyz = { online: true, sessions: [] }; // sessions: null refuses the list
    let Stream = window.EventSource;
    Object.defineProperty(window, "EventSource", {
      set: (value) => { Stream = value; },
      get: () => class extends Stream {
        constructor(url) { super(url); if (String(url).includes("xyz.test")) window.xyz.stream = this; }
        // Streams without a word from it leave the computer offline.
        prime() { if (window.xyz.online || window.xyz.stream !== this) super.prime(); }
      },
    });
    // An offline computer is given a few seconds to come back.
    const later = window.setTimeout;
    window.setTimeout = (run, ms, ...args) => later(run, ms === 8000 ? 200 : ms, ...args);
  });
}

for (const [name, broken, fixed] of [
  ["is offline", { online: false }, { online: true }],
  ["refuses its list", { sessions: null }, { sessions: [] }],
]) {
  test(`a session is not reported gone while its computer ${name}`, () => withPage(PHONE, "#/changelog", "up", async (page) => {
    await refreshSooner(page);
    await addComputer(page);
    await page.addInitScript((state) => Object.assign(window.xyz, state), broken);
    await openLossy(page, "#/h/a!xyz", "/api/history");
    const lost = page.locator("#x-thread").getByText(LOST["zh-CN"], { exact: true }), gone = page.locator("#x-note").getByText(GONE);
    const listed = () => page.evaluate(() => { window.asked = []; }).then(() =>
      page.waitForFunction(() => window.asked.filter((path) => path === "/api/history").length > 1));
    await lost.waitFor({ state: "visible" });
    // This hub is back, the session's own computer is not.
    await page.evaluate(() => { window.lost = ""; });
    await listed();
    assert.equal(await gone.count(), 0, "not reported as gone");
    await page.locator("#x-thread .thread-empty button").click();
    await listed();
    assert.equal(await gone.count(), 0, "not reported as gone after a retry");
    await lost.waitFor({ state: "visible" });
    // Its computer answers, and does not have it.
    await page.evaluate((state) => { Object.assign(window.xyz, state); window.xyz.stream.prime(); }, fixed);
    await gone.waitFor({ state: "visible" });
    assert.equal(await lost.count(), 0, "the connection error is gone too");
  }));
}

test("an open session is not reported gone when its computer goes offline", () => withPage(PHONE, "#/changelog", "up", async (page) => {
  await refreshSooner(page);
  await addComputer(page);
  await page.addInitScript((row) => { window.xyz.sessions = [row]; }, ENDED("a"));
  await openLossy(page, "#/h/a!xyz", "");
  await page.locator("#x-thread").getByText("图片懒加载做好了吗").waitFor({ state: "visible" });
  await page.evaluate(() => { window.xyz.online = false; window.xyz.stream.onerror(); });
  await page.waitForFunction(() => document.querySelector("#x-name").textContent !== "a");
  assert.equal(await page.locator("#x-note").getByText(GONE).count(), 0, "not reported as gone");
  assert.equal(await page.locator("#x-thread").getByText("图片懒加载做好了吗").isVisible(), true, "its messages stay");
}));

for (const shape of [PHONE, FOLDABLE]) {
  test(`${shape.width}px: the knowledge map uses the width it has`, () => withPage(shape, "#/auto/kb/map", "up", async (page) => {
    await page.locator("svg[data-map] .kbm-node").first().waitFor({ state: "visible" });
    await page.waitForTimeout(400);
    const { left, right } = await page.evaluate(() => {
      const host = document.querySelector("#kb-map-canvas").getBoundingClientRect();
      const boxes = [...document.querySelectorAll("svg[data-map] .kbm-node")].map((el) => el.getBoundingClientRect());
      return { left: Math.min(...boxes.map((b) => b.left)) - host.left, right: host.right - Math.max(...boxes.map((b) => b.right)) };
    });
    const blank = 40;
    assert.ok(!(left > blank && right < 0) && !(right > blank && left < 0), JSON.stringify({ left, right }));
  }));
}
