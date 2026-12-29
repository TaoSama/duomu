// Headless Chromium regression test preventing layout shifts (CLS) when
// primary APIs arrive late across Today (#/wb), Integrations (#/auto/hooks),
// Machines (#/devices/machines), Stats (#/devices/stats), and unsized media.
import assert from "node:assert/strict";
import { existsSync, readFileSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const ORIGIN = "http://collie-test.local";
const DELAY_MS = 420;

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

// Appended to demo.js inside Playwright route to inject realistic
// /api/wb/home-summaries responses and configurable per-endpoint latency.
function makeDelayPatch(delayMatches, delayMs, { emptySummaries = false } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  window.__lsDelayMatches = ${JSON.stringify(delayMatches)};
  window.__lsDelayMs = ${Number(delayMs)};
  window.__lsEmptySummaries = ${JSON.stringify(!!emptySummaries)};
  window.__lsCalls = [];
  window.__setLsDelay = function(matches, ms) {
    window.__lsDelayMatches = Array.isArray(matches) ? matches : (matches ? [matches] : []);
    window.__lsDelayMs = Number(ms || 0);
    window.__lsCalls = [];
  };
  function extraMock(urlStr) {
    const u = new URL(urlStr, location.href);
    const p = u.pathname.replace(/^.*?\\/api\\//, "/api/");
    const q = u.searchParams;
    if (p === "/api/wb/home-summaries") {
      if (window.__lsEmptySummaries) return _json({ summaries: {} });
      if (q.get("source") === "extension") {
        return _json({
          summaries: {
            "ext-11a0b2c3d4e5f60718293a4b5c6d": { text: "每日用电 18.32 kWh" },
            "ext-22b1c3d4e5f60718293a4b5c6d7e": { text: "完成度 68% · 1 待评审" },
            "ext-33c2d4e5f60718293a4b5c6d7e8f": { text: "本周打卡 4 / 5 天" },
          }
        });
      }
      return _json({
        summaries: {
          "books": { text: "暂无记录", empty: true },
          "ledger": { text: "共 12 条 · 更新于 12-29", empty: false },
        }
      });
    }
    return null;
  }
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const delayed = window.__lsDelayMs > 0 && window.__lsDelayMatches.some((m) => key.includes(m));
    window.__lsCalls.push({ key, delayed });
    if (delayed) await new Promise((r) => setTimeout(r, window.__lsDelayMs));
    const extra = extraMock(urlStr);
    return extra ? await extra : await _origFetch.call(this, input, init);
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
  hash = "#/wb",
  delayMatches = [],
  delayMs = DELAY_MS,
  emptySummaries = false,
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
      body = Buffer.concat([body, Buffer.from(makeDelayPatch(delayMatches, delayMs, { emptySummaries }), "utf8")]);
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

test("Today (#/wb) holds main content steady across 390/680/1440px on first open, reopen, tab switch, and empty summaries", async (t) => {
  const delayMatches = ["/api/wb/home-summaries", "/render", "/api/super/timers"];

  for (const vp of [
    { width: 390, height: 844, anchor: "a.wb-agenda-capture", coldMatches: delayMatches, coldMax: 6 },
    { width: 680, height: 900, anchor: "a.wb-agenda-capture", coldMatches: delayMatches, coldMax: 6 },
    // On desktop cold open, /api/wb/home-summaries + /api/super/timers are known-count and must not shift (<= 6px);
    // dynamic multi-row /render views still shift 0px on reopen & tab switch via SWR cache.
    { width: 1440, height: 900, anchor: ".wb-agenda-glance section:last-child", coldMatches: ["/api/wb/home-summaries", "/api/super/timers"], coldMax: 6 },
  ]) {
    // 1. First open (cold, no localStorage)
    const page = await openDelayedPage(t, { ...vp, hash: "#/wb", delayMatches: vp.coldMatches });
    await page.waitForSelector(vp.anchor, { timeout: 6000 });
    await page.waitForTimeout(160);
    const beforeTop = await measureTop(page, vp.anchor);
    assert.notEqual(beforeTop, null, `${vp.width}px first-open anchor visible before delayed APIs resolve`);
    await page.waitForTimeout(DELAY_MS + 300);
    const afterTop = await measureTop(page, vp.anchor);
    const calls = await page.evaluate(() => window.__lsCalls.filter((c) => c.delayed).length);
    assert.ok(calls >= 1, `${vp.width}px delayed APIs actually fired (${calls})`);
    const firstDy = Math.abs(afterTop - beforeTop);
    assert.ok(firstDy <= vp.coldMax, `${vp.width}px Today first-open shift ${firstDy}px (before=${beforeTop}, after=${afterTop}) must be <= ${vp.coldMax}px`);

    const storage = await page.evaluate(() => Object.entries(localStorage));

    // 2. Tab switch away and back (#/wb -> #/collie -> #/wb)
    await page.evaluate(() => window.__setLsDelay([], 0));
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.waitForTimeout(160);
    await page.evaluate((m) => window.__setLsDelay(m, 420), delayMatches);
    await page.evaluate(() => { location.hash = "#/wb"; });
    await page.waitForSelector(vp.anchor, { timeout: 6000 });
    await page.waitForTimeout(140);
    const tabBefore = await measureTop(page, vp.anchor);
    await page.waitForTimeout(DELAY_MS + 250);
    const tabAfter = await measureTop(page, vp.anchor);
    const tabDy = Math.abs(tabAfter - tabBefore);
    assert.ok(tabDy <= 2, `${vp.width}px Today tab-switch shift ${tabDy}px must be <= 2px`);

    // 3. Reopen (fresh context with persisted SWR cache)
    const page2 = await openDelayedPage(t, { ...vp, hash: "#/wb", delayMatches, storage });
    await page2.waitForSelector(vp.anchor, { timeout: 6000 });
    await page2.waitForTimeout(140);
    const reBefore = await measureTop(page2, vp.anchor);
    await page2.waitForTimeout(DELAY_MS + 250);
    const reAfter = await measureTop(page2, vp.anchor);
    const reDy = Math.abs(reAfter - reBefore);
    assert.ok(reDy <= 2, `${vp.width}px Today reopen shift ${reDy}px must be <= 2px`);
  }

  // 4. Empty / failed home summaries resolve skeletons cleanly without upward jump
  const emptyPage = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb",
    delayMatches: ["/api/wb/home-summaries"],
    emptySummaries: true,
  });
  await emptyPage.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
  await emptyPage.waitForTimeout(150);
  const emptyBefore = await measureTop(emptyPage, "a.wb-agenda-capture");
  await emptyPage.waitForTimeout(DELAY_MS + 300);
  const emptyAfter = await measureTop(emptyPage, "a.wb-agenda-capture");
  const stillLoading = await emptyPage.locator(".wb-agenda-reading.is-loading").count();
  assert.equal(stillLoading, 0, "empty summaries must settle all loading placeholders");
  assert.ok(Math.abs(emptyAfter - emptyBefore) <= 4, `empty summary settlement must not collapse upward (dy=${emptyAfter - emptyBefore}px)`);
});

test("Machines (#/devices/machines), Stats (#/devices/stats), and Integrations (#/auto/hooks) stay steady across delayed APIs", async (t) => {
  // 1. Machines: delayed /api/sysmon
  {
    const p1 = await openDelayedPage(t, { width: 390, height: 844, hash: "#/devices/machines", delayMatches: ["/api/sysmon"] });
    await p1.waitForSelector(".mc-f", { timeout: 6000 });
    await p1.waitForTimeout(150);
    const b1 = await measureTop(p1, ".mc-f");
    await p1.waitForTimeout(DELAY_MS + 300);
    const a1 = await measureTop(p1, ".mc-f");
    assert.ok(Math.abs(a1 - b1) <= 24, `Machines 390px first-open shift ${a1 - b1}px must be <= 24px`);

    const storage = await p1.evaluate(() => Object.entries(localStorage));
    const p2 = await openDelayedPage(t, { width: 390, height: 844, hash: "#/devices/machines", delayMatches: ["/api/sysmon"], storage });
    await p2.waitForSelector(".mc-f", { timeout: 6000 });
    await p2.waitForTimeout(150);
    const b2 = await measureTop(p2, ".mc-f");
    await p2.waitForTimeout(DELAY_MS + 250);
    const a2 = await measureTop(p2, ".mc-f");
    assert.ok(Math.abs(a2 - b2) <= 2, `Machines 390px reopen shift ${a2 - b2}px must be <= 2px`);
  }

  // 2. Stats: delayed /api/usage/*
  {
    const p1 = await openDelayedPage(t, {
      width: 1440, height: 900, hash: "#/devices/stats",
      delayMatches: ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"],
    });
    await p1.waitForSelector("#sec-attention", { timeout: 6000 });
    await p1.waitForTimeout(150);
    const b1 = await measureTop(p1, "#sec-attention");
    await p1.waitForTimeout(DELAY_MS + 300);
    const a1 = await measureTop(p1, "#sec-attention");
    assert.ok(Math.abs(a1 - b1) <= 120, `Stats 1440px first-open shift ${a1 - b1}px must stay bounded <= 120px (was 609px)`);

    const storage = await p1.evaluate(() => Object.entries(localStorage));
    const p2 = await openDelayedPage(t, {
      width: 1440, height: 900, hash: "#/devices/stats",
      delayMatches: ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"],
      storage,
    });
    await p2.waitForSelector("#sec-attention", { timeout: 6000 });
    await p2.waitForTimeout(150);
    const b2 = await measureTop(p2, "#sec-attention");
    await p2.waitForTimeout(DELAY_MS + 250);
    const a2 = await measureTop(p2, "#sec-attention");
    assert.ok(Math.abs(a2 - b2) <= 2, `Stats 1440px reopen shift ${a2 - b2}px must be <= 2px`);
  }

  // 3. Integrations: delayed /api/ext
  {
    const p1 = await openDelayedPage(t, { width: 390, height: 844, hash: "#/auto/hooks", delayMatches: ["/api/ext"] });
    await p1.waitForSelector("#hooks-wh", { timeout: 6000 });
    await p1.waitForTimeout(150);
    const b1 = await measureTop(p1, "#hooks-wh");
    await p1.waitForTimeout(DELAY_MS + 300);
    const a1 = await measureTop(p1, "#hooks-wh");
    assert.ok(Math.abs(a1 - b1) <= 120, `Hooks 390px first-open shift ${a1 - b1}px must stay bounded <= 120px (was 333px)`);

    const storage = await p1.evaluate(() => Object.entries(localStorage));
    const p2 = await openDelayedPage(t, { width: 390, height: 844, hash: "#/auto/hooks", delayMatches: ["/api/ext"], storage });
    await p2.waitForSelector("#hooks-wh", { timeout: 6000 });
    await p2.waitForTimeout(150);
    const b2 = await measureTop(p2, "#hooks-wh");
    await p2.waitForTimeout(DELAY_MS + 250);
    const a2 = await measureTop(p2, "#hooks-wh");
    assert.ok(Math.abs(a2 - b2) <= 24, `Hooks 390px reopen shift ${a2 - b2}px must be <= 24px`);
  }
});

test("Connect QR container and unsized inbox/markdown images reserve layout space before load", async (t) => {
  const page = await openDelayedPage(t, { width: 390, height: 844, hash: "#/devices/connect", delayMatches: ["/api/pair/new"] });
  await page.waitForSelector(".qr-wrap", { timeout: 6000 });
  const metrics = await page.evaluate(() => {
    const qrH = document.querySelector(".qr-wrap")?.getBoundingClientRect().height || 0;
    const probe = document.createElement("div");
    probe.style.width = "320px";
    probe.innerHTML = `<figure class="im-figure"><img class="im-image" alt=""></figure>
      <figure class="im-figure"><img class="im-image im-sticker" alt=""></figure>
      <button class="md-img-btn"><img class="md-img" alt=""></button>`;
    document.body.appendChild(probe);
    const imH = probe.querySelector(".im-image:not(.im-sticker)").getBoundingClientRect().height;
    const stH = probe.querySelector(".im-image.im-sticker").getBoundingClientRect().height;
    const mdH = probe.querySelector(".md-img").getBoundingClientRect().height;
    probe.remove();
    return { qrH: Math.round(qrH), imH: Math.round(imH), stH: Math.round(stH), mdH: Math.round(mdH) };
  });
  assert.ok(metrics.qrH >= 196, `.qr-wrap height ${metrics.qrH}px must reserve QR box >= 196px`);
  assert.ok(metrics.imH >= 100, `.im-image height ${metrics.imH}px must reserve aspect-ratio box before decode`);
  assert.ok(metrics.stH >= 100, `.im-sticker height ${metrics.stH}px must reserve square box before decode`);
  assert.ok(metrics.mdH >= 100, `.md-img height ${metrics.mdH}px must reserve aspect-ratio box before decode`);
});
