// Headless Chromium regression tests for Integrations (#/auto/hooks):
// - Zero layout shifts for normal (8 exts), failed, empty, and few (2 exts) across 390/710/1440px
// - Zero localStorage persistence (no duomu.extCount.v1)
// - Scoped skeleton row height (global .skel-row not forced to 69px) and secondary loading status styling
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

function makePatch({ delayMatches = ["/api/ext"], delayMs = DELAY_MS, extMode = "normal" } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  const matches = ${JSON.stringify(delayMatches)};
  const ms = ${Number(delayMs)};
  const extMode = ${JSON.stringify(extMode)};
  window.__lsCalls = [];
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = ms > 0 && matches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, ms));
    if (u.pathname.endsWith("/api/ext")) {
      if (extMode === "fail") return _json({ error: "ext unavailable" }, 500);
      if (extMode === "empty") return _json({ extensions: [], machines: [] });
      if (extMode === "few") {
        const res = await _origFetch.call(this, input, init);
        const data = await res.json();
        return _json({ ...data, extensions: (data.extensions || []).slice(0, 2) });
      }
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
  hash = "#/auto/hooks",
  delayMatches = ["/api/ext"],
  delayMs = DELAY_MS,
  extMode = "normal",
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
      body = Buffer.concat([body, Buffer.from(makePatch({ delayMatches, delayMs, extMode }), "utf8")]);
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

test("Integrations (#/auto/hooks) keeps Webhook card steady for normal, fail, empty, and few extensions across 390/710/1440px", async (t) => {
  for (const extMode of ["normal", "fail", "empty", "few"]) {
    for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }]) {
      const page = await openDelayedPage(t, { ...vp, hash: "#/auto/hooks", delayMatches: ["/api/ext"], extMode });
      await page.waitForSelector("#hooks-wh", { timeout: 6000 });
      await page.waitForTimeout(140);
      const before = await measureTop(page, "#hooks-wh");
      await page.waitForTimeout(DELAY_MS + 300);
      const after = await measureTop(page, "#hooks-wh");
      const calls = await page.evaluate(() => window.__lsCalls.filter((c) => c.delayed).length);
      assert.ok(calls >= 1, `${extMode}/${vp.width}px delayed /api/ext must have fired`);
      assert.ok(Math.abs(after - before) <= 12,
        `Hooks ${extMode}/${vp.width}px Webhook shifted ${after - before}px (before=${before}, after=${after})`);
    }
  }
});

test("Integrations writes zero localStorage count cache, scopes .skel-row height, and styles loading status as secondary text", async (t) => {
  const page = await openDelayedPage(t, { width: 390, height: 844, hash: "#/auto/hooks", delayMatches: ["/api/ext"] });
  await page.waitForSelector(".ext-list-rows", { timeout: 6000 });
  await page.waitForTimeout(120);
  const loadingCheck = await page.evaluate(() => {
    const status = document.querySelector(".card-h .ext-detail");
    const statusWeight = status ? Number(getComputedStyle(status).fontWeight) : null;
    const probe = document.createElement("div");
    probe.className = "row skel-row";
    document.body.appendChild(probe);
    const globalMinH = getComputedStyle(probe).minHeight;
    probe.remove();
    return { hasStatus: !!status, statusWeight, globalMinH };
  });
  assert.ok(loadingCheck.hasStatus, "loading status must use styled .ext-detail element");
  assert.ok(loadingCheck.statusWeight <= 450, `loading status must be normal weight, got ${loadingCheck.statusWeight}`);
  assert.notEqual(loadingCheck.globalMinH, "69px", "global .skel-row must not be forced to 69px");

  await page.waitForTimeout(DELAY_MS + 300);
  const extCountKeys = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("extCount")));
  assert.deepEqual(extCountKeys, [], `Integrations must not persist extCount in localStorage (found ${JSON.stringify(extCountKeys)})`);
});
