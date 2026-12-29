// Headless Chromium regression tests for Workbench Extension Views,
// Duomu Settings (#/settings/duomu), and Mobile More (#/more):
// - Workbench extension cached refresh keeps status inline without pushing view body across 390/710/1440px
// - Duomu settings renders multi-row skeleton while /api/super/settings is delayed, then clears loading state cleanly on normal and fail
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

function makePatch({ holdPattern = "", failPattern = "" } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  window.__lsHoldPattern = ${JSON.stringify(holdPattern)};
  window.__lsFailPattern = ${JSON.stringify(failPattern)};
  window.__lsSettled = false;
  let releaseFn = null;
  let gate = null;
  function resetGate() {
    window.__lsSettled = false;
    gate = new Promise((r) => { releaseFn = r; });
  }
  resetGate();
  window.__lsArm = (holdPat, failPat = "") => {
    window.__lsHoldPattern = holdPat || "";
    window.__lsFailPattern = failPat || "";
    resetGate();
  };
  window.__lsRelease = () => { if (releaseFn) releaseFn(); };
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const held = window.__lsHoldPattern && key.includes(window.__lsHoldPattern);
    if (held) await gate;
    try {
      if (window.__lsFailPattern && key.includes(window.__lsFailPattern)) {
        return _json({ error: "unavailable" }, 500);
      }
      return await _origFetch.call(this, input, init);
    } finally {
      if (held) window.__lsSettled = true;
    }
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

async function openPage({
  width = 390,
  height = 844,
  mobile = width <= 600,
  hash = "#/more",
  holdPattern = "",
  failPattern = "",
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
      body = Buffer.concat([body, Buffer.from(makePatch({ holdPattern, failPattern }), "utf8")]);
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
  return {
    page,
    close: async () => {
      await context.close();
      assert.deepEqual(errors, [], `unexpected page errors on ${hash} (${width}px)`);
    },
  };
}

test("Workbench extension cached refresh keeps status inline without pushing view body across 390/710/1440px", async () => {
  for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }]) {
    const { page, close } = await openPage({
      ...vp,
      hash: "#/wb/ext-11a0b2c3d4e5f60718293a4b5c6d",
    });
    try {
      await page.waitForSelector(".wb-ext-section", { timeout: 10000 });
      await page.evaluate(() => { location.hash = "#/wb/_/modules"; });
      await page.waitForSelector(".wb-tile.is-hero", { timeout: 10000 });
      await page.evaluate(() => window.__lsArm("/render"));
      await page.evaluate(() => { location.hash = "#/wb/ext-11a0b2c3d4e5f60718293a4b5c6d"; });
      await page.waitForSelector(".wb-ext-section", { timeout: 10000 });
      await page.waitForSelector('.wb-ext[data-state="loading"]', { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const during = await page.evaluate(() => ({
        top: Math.round(document.querySelector(".wb-ext-section").getBoundingClientRect().top * 10) / 10,
        hasInline: !!document.querySelector(".wb-ext-refreshing"),
        hasBanner: !!document.querySelector(".wb-ext-status"),
      }));
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettled && document.querySelector('.wb-ext[data-state="ready"]'), { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const after = await page.evaluate(() => ({
        top: Math.round(document.querySelector(".wb-ext-section").getBoundingClientRect().top * 10) / 10,
        hasInline: !!document.querySelector(".wb-ext-refreshing"),
      }));
      assert.equal(during.hasInline, true, `${vp.width}px: cached refresh must show inline .wb-ext-refreshing`);
      assert.equal(during.hasBanner, false, `${vp.width}px: cached refresh must not insert top .wb-ext-status`);
      assert.equal(after.hasInline, false, `${vp.width}px: inline spinner must disappear after refresh`);
      assert.ok(Math.abs(after.top - during.top) <= 2, `${vp.width}px: extension view body shifted ${after.top - during.top}px`);
    } finally {
      await close();
    }
  }
});

test("Duomu Settings (#/settings/duomu) renders multi-row skeleton while delayed and clears cleanly on success and failure", async () => {
  for (const mode of ["normal", "fail"]) {
    const { page, close } = await openPage({
      width: 390,
      height: 844,
      hash: "#/settings/duomu",
      holdPattern: "/api/super/settings",
      failPattern: mode === "fail" ? "/api/super/settings" : "",
    });
    try {
      await page.waitForSelector('#duomu-settings-body .card[aria-busy="true"]', { timeout: 10000 });
      const loading = await page.evaluate(() => ({
        skelRows: document.querySelectorAll("#duomu-settings-body .skel-row").length,
        cardH: Math.round(document.querySelector("#duomu-settings-body .card")?.getBoundingClientRect().height || 0),
      }));
      assert.ok(loading.skelRows >= 4, `${mode}: loading must render >= 4 skeleton rows (got ${loading.skelRows})`);
      assert.ok(loading.cardH >= 220, `${mode}: loading card height ${loading.cardH}px must be >= 220px`);
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettled && !document.querySelector('#duomu-settings-body .card[aria-busy="true"]'), { timeout: 10000 });
      const settled = await page.evaluate(() => ({
        skelRows: document.querySelectorAll("#duomu-settings-body .skel-row").length,
        hasErr: !!document.querySelector("#duomu-settings-body .skel-err"),
      }));
      assert.equal(settled.skelRows, 0, `${mode}: skeleton must settle`);
      if (mode === "fail") assert.equal(settled.hasErr, true, "fail mode must render .skel-err");
    } finally {
      await close();
    }
  }
});

test("Mobile More (#/more) writes zero localStorage snapshot cache", async () => {
  const { page, close } = await openPage({ width: 390, height: 844, hash: "#/more" });
  try {
    await page.waitForSelector("#more-body .mob-row", { timeout: 10000 });
    await page.waitForTimeout(150);
    const moreKeys = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("moreSnap")));
    assert.deepEqual(moreKeys, [], `Mobile More must not persist localStorage snapshot (found ${JSON.stringify(moreKeys)})`);
  } finally {
    await close();
  }
});
