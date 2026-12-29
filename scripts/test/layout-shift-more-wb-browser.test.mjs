// Headless Chromium regression tests for Workbench Modules/Extension Views,
// Duomu Settings (#/settings/duomu), and Mobile More (#/more):
// - Workbench extension refresh keeps status inline without pushing view body
// - Workbench hero tile reserves final height on 390/1440px
// - Duomu settings renders multi-row skeleton while /api/super/settings is delayed
// - Zero new localStorage persistence (no duomu.moreSnap.v1)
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
  window.__lsDelayMatches = ${JSON.stringify(delayMatches)};
  window.__lsDelayMs = ${Number(delayMs)};
  window.__lsCalls = [];
  window.__setLsDelay = function(m, ms) {
    window.__lsDelayMatches = Array.isArray(m) ? m : (m ? [m] : []);
    window.__lsDelayMs = Number(ms || 0);
  };
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = window.__lsDelayMs > 0 && window.__lsDelayMatches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, window.__lsDelayMs));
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
  hash = "#/more",
  delayMatches = [],
  delayMs = DELAY_MS,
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
      body = Buffer.concat([body, Buffer.from(makeDelayPatch(delayMatches, delayMs), "utf8")]);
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

test("Workbench extension refresh keeps status inline without pushing view body, and hero tile reserves height", async (t) => {
  const modPage = await openDelayedPage(t, { width: 390, height: 844, hash: "#/wb/_/modules", delayMatches: [] });
  await modPage.waitForSelector(".wb-tile.is-hero", { timeout: 6000 });
  const heroMinH = await modPage.evaluate(() => parseFloat(getComputedStyle(document.querySelector(".wb-tile.is-hero")).minHeight || "0"));
  assert.ok(heroMinH >= 196, `390px .wb-tile.is-hero min-height ${heroMinH}px must be >= 196px`);

  const desktopMod = await openDelayedPage(t, { width: 1440, height: 900, mobile: false, hash: "#/wb/_/modules", delayMatches: [] });
  await desktopMod.waitForSelector(".wb-tile.is-hero", { timeout: 6000 });
  const deskHeroMinH = await desktopMod.evaluate(() => parseFloat(getComputedStyle(document.querySelector(".wb-tile.is-hero")).minHeight || "0"));
  assert.ok(deskHeroMinH >= 204, `1440px .wb-tile.is-hero min-height ${deskHeroMinH}px must be >= 204px`);

  const extPage = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb/ext-11a0b2c3d4e5f60718293a4b5c6d",
    delayMatches: [], delayMs: 0,
  });
  await extPage.waitForSelector(".wb-ext-section", { timeout: 6000 });
  await extPage.evaluate(() => { location.hash = "#/wb/_/modules"; });
  await extPage.waitForSelector(".wb-tile.is-hero", { timeout: 6000 });
  await extPage.evaluate(() => window.__setLsDelay(["/render"], 550));
  await extPage.evaluate(() => { location.hash = "#/wb/ext-11a0b2c3d4e5f60718293a4b5c6d"; });
  await extPage.waitForSelector(".wb-ext-section", { timeout: 6000 });
  await extPage.waitForTimeout(120);
  const during = await extPage.evaluate(() => ({
    top: Math.round(document.querySelector(".wb-ext-section").getBoundingClientRect().top * 10) / 10,
    hasInline: !!document.querySelector(".wb-ext-refreshing"),
    hasBanner: !!document.querySelector(".wb-ext-status"),
  }));
  await extPage.waitForTimeout(600);
  const afterTop = await extPage.evaluate(() => Math.round(document.querySelector(".wb-ext-section").getBoundingClientRect().top * 10) / 10);
  assert.equal(during.hasInline, true, "returning to cached extension view must show inline .wb-ext-refreshing");
  assert.equal(during.hasBanner, false, "returning to cached extension view must not insert top .wb-ext-status");
  assert.ok(Math.abs(afterTop - during.top) <= 2, `extension view body shifted ${afterTop - during.top}px after refresh settled`);
});

test("Duomu Settings (#/settings/duomu) renders multi-row skeleton while /api/super/settings is delayed", async (t) => {
  const page = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/settings/duomu",
    delayMatches: ["/api/super/settings"],
  });
  await page.waitForSelector("#duomu-settings-body .card", { timeout: 6000 });
  await page.waitForTimeout(120);
  const loading = await page.evaluate(() => ({
    skelRows: document.querySelectorAll("#duomu-settings-body .skel-row").length,
    cardH: Math.round(document.querySelector("#duomu-settings-body .card")?.getBoundingClientRect().height || 0),
  }));
  assert.ok(loading.skelRows >= 4, `Duomu settings loading must render >= 4 skeleton rows (got ${loading.skelRows})`);
  assert.ok(loading.cardH >= 220, `Duomu settings loading card height ${loading.cardH}px must be >= 220px`);
  await page.waitForTimeout(DELAY_MS + 250);
  const settledSkel = await page.locator("#duomu-settings-body .skel-row").count();
  assert.equal(settledSkel, 0, "Duomu settings skeleton must settle after /api/super/settings resolves");
});

test("Mobile More (#/more) writes zero localStorage snapshot cache", async (t) => {
  const page = await openDelayedPage(t, { width: 390, height: 844, hash: "#/more", delayMatches: [] });
  await page.waitForSelector("#more-body .mob-row", { timeout: 6000 });
  await page.waitForTimeout(200);
  const moreKeys = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("moreSnap")));
  assert.deepEqual(moreKeys, [], `Mobile More must not persist localStorage snapshot (found ${JSON.stringify(moreKeys)})`);
});
