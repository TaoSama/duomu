// Headless Chromium regression test preventing layout shifts across Devices:
// Machines (#/devices/machines), Stats (#/devices/stats), and Connect QR (#/devices/connect).
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-test.local";
const DELAY_MS = 450;

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".woff2": "font/woff2",
  ".json": "application/json",
};

function makeDelayPatch(delayMatches, delayMs) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const matches = ${JSON.stringify(delayMatches)};
  const ms = ${Number(delayMs)};
  window.__lsCalls = [];
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = ms > 0 && matches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, ms));
    return await _origFetch.call(this, input, init);
  };
})();
`;
}

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openDelayedPage(t, {
  width = 390,
  height = 844,
  mobile = width <= 600,
  hash = "#/devices/machines",
  delayMatches = [],
  delayMs = DELAY_MS,
  storage = null,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await context.route(`${ORIGIN}/**`, (route) => {
    const url = new URL(route.request().url());
    const rel = url.pathname === "/" ? "/index.html" : url.pathname;
    const full = path.join(demoDir, rel);
    if (!full.startsWith(demoDir) || !existsSync(full) || statSync(full).isDirectory()) {
      return route.fulfill({ status: 404, body: "not found" });
    }
    let body = readFileSync(full);
    if (rel === "/demo.js") {
      body = Buffer.concat([body, Buffer.from(makeDelayPatch(delayMatches, delayMs), "utf8")]);
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
  if (storage) {
    await context.addInitScript((entries) => {
      if (!sessionStorage.getItem("__lsSeeded")) {
        sessionStorage.setItem("__lsSeeded", "1");
        for (const [k, v] of entries) {
          try { localStorage.setItem(k, v); } catch {}
        }
      }
    }, storage);
  }
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `unexpected page errors on ${hash} (${width}px)`));
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
  return page;
}

async function measureTop(page, selector) {
  return page.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0 ? Math.round(r.top * 10) / 10 : null;
  }, selector);
}

test("Machines (#/devices/machines) reserves online metrics grid & disk bar and reopens with 0px shift", async (t) => {
  for (const vp of [{ width: 390, height: 844 }, { width: 1440, height: 900 }]) {
    const p1 = await openDelayedPage(t, { ...vp, hash: "#/devices/machines", delayMatches: ["/api/sysmon"] });
    await p1.waitForSelector(".mc-f", { timeout: 6000 });
    await p1.waitForTimeout(150);
    const b1 = await measureTop(p1, ".mc-f");
    await p1.waitForTimeout(DELAY_MS + 300);
    const a1 = await measureTop(p1, ".mc-f");
    assert.ok(Math.abs(a1 - b1) <= 24, `Machines ${vp.width}px first-open shift ${a1 - b1}px must be <= 24px (was 313px)`);

    const storage = await p1.evaluate(() => Object.entries(localStorage));
    const p2 = await openDelayedPage(t, { ...vp, hash: "#/devices/machines", delayMatches: ["/api/sysmon"], storage });
    await p2.waitForSelector(".mc-f", { timeout: 6000 });
    await p2.waitForTimeout(150);
    const b2 = await measureTop(p2, ".mc-f");
    await p2.waitForTimeout(DELAY_MS + 250);
    const a2 = await measureTop(p2, ".mc-f");
    assert.ok(Math.abs(a2 - b2) <= 2, `Machines ${vp.width}px reopen shift ${a2 - b2}px must be <= 2px`);
  }
});

test("Stats (#/devices/stats) reserves KPI/chart skeleton on first open and reopens with 0px shift via SWR cache", async (t) => {
  const delayMatches = ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"];
  const p1 = await openDelayedPage(t, { width: 1440, height: 900, hash: "#/devices/stats", delayMatches });
  await p1.waitForSelector("#sec-attention", { timeout: 6000 });
  await p1.waitForTimeout(150);
  const b1 = await measureTop(p1, "#sec-attention");
  await p1.waitForTimeout(DELAY_MS + 300);
  const a1 = await measureTop(p1, "#sec-attention");
  assert.ok(Math.abs(a1 - b1) <= 120, `Stats 1440px first-open shift ${a1 - b1}px must stay bounded <= 120px (was 609px)`);

  const storage = await p1.evaluate(() => Object.entries(localStorage));
  const p2 = await openDelayedPage(t, { width: 1440, height: 900, hash: "#/devices/stats", delayMatches, storage });
  await p2.waitForSelector("#sec-attention", { timeout: 6000 });
  await p2.waitForTimeout(150);
  const b2 = await measureTop(p2, "#sec-attention");
  await p2.waitForTimeout(DELAY_MS + 250);
  const a2 = await measureTop(p2, "#sec-attention");
  assert.ok(Math.abs(a2 - b2) <= 2, `Stats 1440px reopen shift ${a2 - b2}px must be <= 2px`);
});

test("Connect (#/devices/connect) reserves QR box height before /api/pair/new arrives", async (t) => {
  const page = await openDelayedPage(t, { width: 390, height: 844, hash: "#/devices/connect", delayMatches: ["/api/pair/new"] });
  await page.waitForSelector(".qr-wrap", { timeout: 6000 });
  const qrH = await page.evaluate(() => Math.round(document.querySelector(".qr-wrap")?.getBoundingClientRect().height || 0));
  assert.ok(qrH >= 196, `.qr-wrap height ${qrH}px must reserve QR box >= 196px (was 33px)`);
});

test("Stats SWR cache binds to duomu.header-status-auth-gen and clears on logout or auth switch", async (t) => {
  const delayMatches = ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"];
  const p1 = await openDelayedPage(t, {
    width: 1440, height: 900, hash: "#/devices/stats", delayMatches: [],
    storage: [["duomu.header-status-auth-gen", JSON.stringify("gen-stats-A")]],
  });
  await p1.waitForSelector("#sec-attention", { timeout: 6000 });
  await p1.waitForTimeout(200);
  const raw = await p1.evaluate(() => localStorage.getItem("duomu.statsCache.v1"));
  assert.ok(raw && raw.includes("gen-stats-A"), `statsCache must bind to duomu.header-status-auth-gen (got ${raw})`);

  // Auth-gen mismatch evicts stale account A stats cache
  const p2 = await openDelayedPage(t, {
    width: 1440, height: 900, hash: "#/devices/stats", delayMatches, delayMs: 2500,
    storage: [
      ["duomu.statsCache.v1", raw],
      ["duomu.header-status-auth-gen", JSON.stringify("gen-stats-B")],
    ],
  });
  await p2.waitForSelector("#sec-attention", { timeout: 6000 });
  await p2.waitForTimeout(150);
  const afterSwitch = await p2.evaluate(() => localStorage.getItem("duomu.statsCache.v1"));
  assert.ok(!afterSwitch || !afterSwitch.includes("gen-stats-A"), `stale account A statsCache must be evicted (got ${afterSwitch})`);

  // Logout clears duomu.statsCache.v1
  const p3 = await openDelayedPage(t, {
    width: 1440, height: 900, hash: "#/collie", delayMatches: [],
    storage: [
      ["duomu.statsCache.v1", raw],
      ["duomu.header-status-auth-gen", JSON.stringify("gen-stats-A")],
    ],
  });
  await p3.waitForSelector("#logout", { state: "attached", timeout: 6000 });
  await p3.evaluate(() => document.querySelector("#logout").click());
  await p3.waitForFunction(() => !localStorage.getItem("duomu.statsCache.v1"), { timeout: 6000 });
});
