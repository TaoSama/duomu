// Headless Chromium regression test preventing layout shifts on Integrations
// (#/auto/hooks) when /api/ext arrives late across 390/680/1440px.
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
  hash = "#/auto/hooks",
  delayMatches = ["/api/ext"],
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
      for (const [k, v] of entries) {
        try { localStorage.setItem(k, v); } catch {}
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

test("Integrations (#/auto/hooks) keeps Webhook card steady when /api/ext arrives late across 390/680/1440px", async (t) => {
  for (const vp of [
    { width: 390, height: 844 },
    { width: 680, height: 900 },
    { width: 1440, height: 900 },
  ]) {
    const p1 = await openDelayedPage(t, { ...vp, hash: "#/auto/hooks", delayMatches: ["/api/ext"] });
    await p1.waitForSelector("#hooks-wh", { timeout: 6000 });
    await p1.waitForTimeout(140);
    const b1 = await measureTop(p1, "#hooks-wh");
    await p1.waitForTimeout(DELAY_MS + 300);
    const a1 = await measureTop(p1, "#hooks-wh");
    const calls = await p1.evaluate(() => window.__lsCalls.filter((c) => c.delayed).length);
    assert.ok(calls >= 1, `${vp.width}px delayed /api/ext must have fired`);
    assert.ok(Math.abs(a1 - b1) <= 24, `Hooks ${vp.width}px first-open shift ${a1 - b1}px must be <= 24px (was 333px)`);

    const storage = await p1.evaluate(() => Object.entries(localStorage));
    const p2 = await openDelayedPage(t, { ...vp, hash: "#/auto/hooks", delayMatches: ["/api/ext"], storage });
    await p2.waitForSelector("#hooks-wh", { timeout: 6000 });
    await p2.waitForTimeout(140);
    const b2 = await measureTop(p2, "#hooks-wh");
    await p2.waitForTimeout(DELAY_MS + 250);
    const a2 = await measureTop(p2, "#hooks-wh");
    assert.ok(Math.abs(a2 - b2) <= 24, `Hooks ${vp.width}px reopen shift ${a2 - b2}px must be <= 24px`);
  }
});
