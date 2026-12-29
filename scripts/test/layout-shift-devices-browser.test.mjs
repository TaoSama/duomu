// Headless Chromium regression tests for Devices:
// - Machines (#/devices/machines): reserves online metrics & disk bar across normal/fail/empty (390/710/1440px)
// - Stats (#/devices/stats): reserves KPI/chart skeleton across normal/fail/empty without any localStorage cache
// - Connect (#/devices/connect): reserves QR box height before /api/pair/new arrives
// - Zero new localStorage persistence (no duomu.statsCache.v1)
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

function makePatch({ delayMatches = [], delayMs = DELAY_MS, mode = "normal" } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  const matches = ${JSON.stringify(delayMatches)};
  const ms = ${Number(delayMs)};
  const mode = ${JSON.stringify(mode)};
  window.__lsCalls = [];
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = ms > 0 && matches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, ms));
    if (mode === "fail" && matches.some((m) => key.includes(m))) {
      return _json({ error: "injected failure" }, 500);
    }
    if (mode === "empty" && (key.includes("/api/sysmon") || key.includes("/api/metrics/summary"))) {
      return key.includes("/api/metrics/summary") ? _json({ at: 0, machines: [] }) : _json({ samples: [], disks: [], system: {} });
    }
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
  mode = "normal",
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
    if (rel === "/machine-monitor-demo.js") {
      body = Buffer.concat([body, Buffer.from(makePatch({ delayMatches, delayMs, mode }), "utf8")]);
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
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

test("Machines (#/devices/machines) holds steady for normal, fail, and empty /api/sysmon across 390/710/1440px", async (t) => {
  for (const mode of ["normal", "fail", "empty"]) {
    for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }]) {
      const p = await openDelayedPage(t, { ...vp, hash: "#/devices/machines", delayMatches: ["/api/metrics/summary", "/api/sysmon"], mode });
      await p.waitForSelector(".mc-f", { timeout: 6000 });
      await p.waitForTimeout(150);
      const b = await measureTop(p, ".mc-f");
      await p.waitForTimeout(DELAY_MS + 300);
      const a = await measureTop(p, ".mc-f");
      assert.ok(Math.abs(a - b) <= 24, `Machines ${mode}/${vp.width}px shift ${a - b}px must be <= 24px (was 313px)`);
    }
  }
});

test("Stats (#/devices/stats) holds bounded shift on normal and fail without persisting duomu.statsCache.v1", async (t) => {
  const delayMatches = ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"];
  for (const mode of ["normal", "fail"]) {
    for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }]) {
      const p = await openDelayedPage(t, { ...vp, hash: "#/devices/stats", delayMatches, mode });
      await p.waitForSelector("#sec-attention", { timeout: 6000 });
      await p.waitForTimeout(150);
      const b = await measureTop(p, "#sec-attention");
      await p.waitForTimeout(DELAY_MS + 300);
      const a = await measureTop(p, "#sec-attention");
      const cap = mode === "fail" ? 32 : 140;
      assert.ok(Math.abs(a - b) <= cap, `Stats ${mode}/${vp.width}px shift ${a - b}px must be <= ${cap}px (was 609px)`);
      const statsKeys = await p.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("statsCache")));
      assert.deepEqual(statsKeys, [], `Stats must not persist localStorage cache (found ${JSON.stringify(statsKeys)})`);
    }
  }
});

test("Connect (#/devices/connect) reserves QR box height before /api/pair/new arrives", async (t) => {
  const page = await openDelayedPage(t, { width: 390, height: 844, hash: "#/devices/connect", delayMatches: ["/api/pair/new"] });
  await page.waitForSelector(".qr-wrap", { timeout: 6000 });
  const qrH = await page.evaluate(() => Math.round(document.querySelector(".qr-wrap")?.getBoundingClientRect().height || 0));
  assert.ok(qrH >= 196, `.qr-wrap height ${qrH}px must reserve QR box >= 196px (was 33px)`);
});
