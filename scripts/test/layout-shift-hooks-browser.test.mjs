// Headless Chromium regression tests for Integrations (#/auto/hooks):
// - Loading placeholder keeps Webhook card steady for normal extensions across 390/710/1440px
// - Webhook card renders immediately without waiting for /api/ext
// - After load completes (normal/fail/empty/few), loading min-height is removed so layout matches natural content with no leftover whitespace
// - Zero localStorage persistence (no duomu.extCount.v1), scoped .skel-row height, secondary loading status weight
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

function makePatch({ delayMs = 0, holdExt = false, extMode = "normal" } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  const ms = ${Number(delayMs)};
  const holdExt = ${Boolean(holdExt)};
  const extMode = ${JSON.stringify(extMode)};
  window.__lsCalls = [];
  window.__lsSettled = false;
  let releaseFn = null;
  let released = !holdExt;
  const releaseGate = new Promise((r) => {
    releaseFn = () => { released = true; r(); };
  });
  window.__lsReleaseExt = () => { if (releaseFn) releaseFn(); };
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const isExt = u.pathname.endsWith("/api/ext");
    window.__lsCalls.push({ key, delayed: isExt && (ms > 0 || holdExt) });
    if (isExt) {
      if (ms > 0) await new Promise((r) => setTimeout(r, ms));
      if (!released) await releaseGate;
      try {
        if (extMode === "fail") return _json({ error: "ext unavailable" }, 500);
        if (extMode === "empty") return _json({ extensions: [], machines: [] });
        if (extMode === "few") {
          const res = await _origFetch.call(this, input, init);
          const data = await res.json();
          return _json({ ...data, extensions: (data.extensions || []).slice(0, 2) });
        }
        return await _origFetch.call(this, input, init);
      } finally {
        window.__lsSettled = true;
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
  delayMs = 0,
  holdExt = true,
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
      body = Buffer.concat([body, Buffer.from(makePatch({ delayMs, holdExt, extMode }), "utf8")]);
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

async function measureTop(page, selector) {
  return page.evaluate((sel) => {
    const el = document.querySelector(sel);
    if (!el) return null;
    const r = el.getBoundingClientRect();
    return r.width > 0 && r.height > 0 ? Math.round(r.top * 10) / 10 : null;
  }, selector);
}

test("Integrations (#/auto/hooks) shows Webhook card immediately and keeps it steady when /api/ext resolves across 390/710/1440px", async (t) => {
  const viewports = [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }];
  for (const vp of viewports) {
    const { page, close } = await openDelayedPage(t, { ...vp, hash: "#/auto/hooks", delayMs: 0, holdExt: true, extMode: "normal" });
    try {
      await page.waitForSelector('#hooks-top .card[aria-busy="true"]', { timeout: 10000 });
      await page.waitForSelector("#hooks-wh .card", { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const stillPending = await page.evaluate(() => !window.__lsSettled);
      assert.equal(stillPending, true, `Webhook card at ${vp.width}px must render before /api/ext resolves`);
      const before = await measureTop(page, "#hooks-wh");
      await page.evaluate(() => window.__lsReleaseExt());
      await page.waitForFunction(() => window.__lsSettled && !document.querySelector('#hooks-top .card[aria-busy="true"]'), { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const after = await measureTop(page, "#hooks-wh");
      const calls = await page.evaluate(() => window.__lsCalls.filter((c) => c.delayed).length);
      assert.ok(calls >= 1, `${vp.width}px delayed /api/ext must have fired`);
      assert.ok(Math.abs(after - before) <= 12,
        `Hooks normal/${vp.width}px Webhook shifted ${after - before}px (before=${before}, after=${after})`);
    } finally {
      await close();
    }
  }
});

const FRAMES_LIMIT_MS = 10_000;
test("Integrations scrolled down: the Webhook card keeps its place in every frame while the extension list arrives", async (t) => {
  const { page, close } = await openDelayedPage(t, { width: 390, height: 844, holdExt: true });
  try {
    await page.waitForSelector('#hooks-top .card[aria-busy="true"]', { timeout: 10000 });
    await page.waitForSelector("#hooks-wh .card", { timeout: 10000 });
    await page.waitForFunction(() => !/正在读取市场/.test(document.querySelector("#hooks-top").textContent));
    const scrolled = await page.evaluate(() => {
      let sc = document.querySelector("#hooks-wh");
      while (sc && !(sc.scrollHeight > sc.clientHeight && /auto|scroll/.test(getComputedStyle(sc).overflowY))) sc = sc.parentElement;
      sc.scrollTop = 240;
      return sc.scrollTop;
    });
    assert.equal(scrolled, 240, "the page scrolls far enough to show the Webhook card");
    const tops = await page.evaluate(async (limitMs) => {
      const loading = () => !!document.querySelector('#hooks-top .card[aria-busy="true"]');
      const late = new Promise((_, reject) => setTimeout(() => reject(
        new Error(`not settled in ${limitMs} ms: the Webhook card is at ${top()}px, the list is ${loading() ? "still loading" : "loaded"}`)), limitMs));
      const frame = () => Promise.race([new Promise(requestAnimationFrame), late]);
      const top = () => Math.round(document.querySelector("#hooks-wh").getBoundingClientRect().top * 10) / 10;
      // The place it holds for three frames, then the place right after each redraw and in every frame.
      let before = top();
      for (let same = 0; same < 3;) { await frame(); same = top() === before ? same + 1 : 0; before = top(); }
      const seen = [], redraws = new MutationObserver(() => seen.push(["redraw", top()]));
      redraws.observe(document.querySelector("#hooks-top"), { childList: true });
      window.__lsReleaseExt();
      for (let after = 0; after < 20;) {
        await frame();
        seen.push(["frame", top()]);
        if (!loading()) after++;
      }
      redraws.disconnect();
      return { before, seen };
    }, FRAMES_LIMIT_MS);
    assert.ok(tops.seen.some(([when]) => when === "redraw"), "the list redraws when its data arrives");
    const moved = tops.seen.filter(([, top]) => Math.abs(top - tops.before) > 1);
    assert.deepEqual(moved, [], `the Webhook card stays at ${tops.before}px`);
  } finally {
    await close();
  }
});

test("Integrations removes loading min-height once settled so fail, empty, and few states leave no blank space", async (t) => {
  for (const extMode of ["fail", "empty", "few"]) {
    const { page, close } = await openDelayedPage(t, { width: 390, height: 844, hash: "#/auto/hooks", delayMs: 0, holdExt: true, extMode });
    try {
      await page.waitForSelector('#hooks-top .card[aria-busy="true"]', { timeout: 10000 });
      await page.evaluate(() => window.__lsReleaseExt());
      await page.waitForFunction(() => window.__lsSettled && !document.querySelector('#hooks-top .card[aria-busy="true"]'), { timeout: 10000 });
      const state = await page.evaluate(() => {
        const card = document.querySelector("#hooks-top .card");
        const rows = card?.querySelector(".rows");
        return {
          hasLoadingClass: !!document.querySelector(".ext-list-loading"),
          hasBusyAttr: card?.hasAttribute("aria-busy") ?? false,
          rowsMinHeight: rows ? getComputedStyle(rows).minHeight : null,
          rowsHeight: rows ? Math.round(rows.getBoundingClientRect().height) : null,
        };
      });
      assert.equal(state.hasLoadingClass, false, `${extMode}: loading class must be removed after load`);
      assert.equal(state.hasBusyAttr, false, `${extMode}: aria-busy must be removed after load`);
      assert.equal(state.rowsMinHeight, "0px", `${extMode}: rows min-height must revert to natural auto/0px, got ${state.rowsMinHeight}`);
      assert.ok(state.rowsHeight < 260, `${extMode}: settled list must not keep 552px blank void (got ${state.rowsHeight}px)`);
    } finally {
      await close();
    }
  }
});

test("Integrations writes zero localStorage count cache, scopes .skel-row height, and styles loading status as secondary text", async (t) => {
  const { page, close } = await openDelayedPage(t, { width: 390, height: 844, hash: "#/auto/hooks", delayMs: 0, holdExt: true });
  try {
    await page.waitForSelector('#hooks-top .card[aria-busy="true"]', { timeout: 10000 });
    const loadingCheck = await page.evaluate(() => {
      const status = document.querySelector(".card[aria-busy='true'] > .card-h > .ext-detail");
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

    await page.evaluate(() => window.__lsReleaseExt());
    await page.waitForFunction(() => window.__lsSettled && !document.querySelector('#hooks-top .card[aria-busy="true"]'), { timeout: 10000 });
    const extCountKeys = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("extCount")));
    assert.deepEqual(extCountKeys, [], `Integrations must not persist extCount in localStorage (found ${JSON.stringify(extCountKeys)})`);
  } finally {
    await close();
  }
});
