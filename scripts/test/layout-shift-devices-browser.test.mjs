// Headless Chromium regression tests for Devices (#/devices/machines, #/devices/stats, #/devices/connect):
// - Machines: online cards render skeleton matching final metric height while /api/metrics/summary & /api/sysmon delay;
//   on empty/fail, settled DOM returns cleanly to main's natural layout (no leftover skeleton, no blank min-height)
// - Stats: loading skeleton reserves normal content height (never taller than normal) across 390/710/1440px;
//   settled fail/empty cards keep natural main height (no leftover 669/997px min-height); zero statsCache localStorage
// - Connect: QR container reserves 208px only while loading ([role="status"]), reverting to natural height on fail/ready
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

function makePatch({ holdPatterns = [], failPatterns = [], emptyPatterns = [] } = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  const holds = ${JSON.stringify(holdPatterns)};
  const fails = ${JSON.stringify(failPatterns)};
  const empties = ${JSON.stringify(emptyPatterns)};
  window.__lsHeldCount = 0;
  window.__lsSettledCount = 0;
  window.__lsErrSeq = 0;
  let releaseFn = null;
  let released = false;
  let gate = new Promise((r) => { releaseFn = () => { released = true; r(); }; });
  window.__lsRelease = () => { if (releaseFn) releaseFn(); };
  window.__lsResetGate = () => {
    released = false;
    gate = new Promise((r) => { releaseFn = () => { released = true; r(); }; });
  };
  window.fetch = async function(input, init) {
    const urlStr = typeof input === "string" ? input : (input && input.url) || "";
    const u = new URL(urlStr, location.href);
    const key = u.pathname + u.search;
    const isHeld = holds.some((m) => key.includes(m));
    if (isHeld) {
      window.__lsHeldCount++;
      if (!released) await gate;
    }
    try {
      if (fails.some((m) => key.includes(m))) return _json({ error: "unavailable #" + (++window.__lsErrSeq) }, 500);
      if (empties.some((m) => key.includes(m))) {
        if (key.includes("/api/metrics/summary")) return _json({ machines: [] });
        if (key.includes("/api/sysmon")) return _json({ samples: [] });
        if (key.includes("/api/usage/today")) return _json({ total: 0, hours: [], usual_hours: [], requests: 0, per_minute: 0, cache_hit: 0, pace: { baseline_days: 0 } });
        if (key.includes("/api/usage/summary")) return _json({ heatmap_7d: [], ranges: { "1d": { total: 0, projects: [], models: [], agents: {} }, "3d": { total: 0, projects: [], models: [], agents: {} }, "7d": { total: 0, projects: [], models: [], agents: {} } } });
        if (key.includes("/api/super/attention-summary")) return _json({ days: 7, collie_handled: 0, collie_dialogs: 0, human_turns: 0, human_dialogs: 0 });
      }
      return await _origFetch.call(this, input, init);
    } finally {
      if (isHeld) window.__lsSettledCount++;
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
  hash = "#/devices/machines",
  holdPatterns = [],
  failPatterns = [],
  emptyPatterns = [],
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
      body = Buffer.concat([body, Buffer.from(makePatch({ holdPatterns, failPatterns, emptyPatterns }), "utf8")]);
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

const SIZES = [390, 710, 960, 1440].map((width) => ({ width, height: width === 390 ? 844 : 900 }));

test("Devices Machines (#/devices/machines) keeps second card steady on normal metrics and clears skeleton cleanly on fail/empty", async () => {
  // Initial /api/devices loading card skeleton bars must have visible non-zero width & height
  {
    const { page, close } = await openPage({
      width: 390,
      height: 844,
      hash: "#/devices/machines",
      holdPatterns: ["/api/devices"],
    });
    try {
      await page.waitForSelector('#devices-body .card[aria-busy="true"] .skel-row', { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const rows = await page.evaluate(() => [...document.querySelectorAll('#devices-body .card[aria-busy="true"] .skel-row .skel-line')].map((el) => {
        const r = el.getBoundingClientRect();
        return { cls: el.className, w: Math.round(r.width), h: Math.round(r.height) };
      }));
      assert.equal(rows.length, 8, `Devices initial loading expected 8 skeleton lines, got ${rows.length}`);
      for (const bar of rows) {
        assert.ok(bar.w >= 40 && bar.h >= 8, `Devices initial loading skeleton bar collapsed: ${JSON.stringify(bar)}`);
      }
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 1 && !!document.querySelector("#dev-machines"), { timeout: 10000 });
    } finally {
      await close();
    }
  }

  for (const vp of SIZES) {
    const { page, close } = await openPage({
      ...vp,
      hash: "#/devices/machines",
      holdPatterns: ["/api/metrics/summary", "/api/sysmon"],
    });
    try {
      await page.waitForSelector("#dev-machines .mc-grid-skel", { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const skelBars = await page.evaluate(() => [...document.querySelectorAll("#dev-machines .mc-grid-skel .skel-line, #dev-machines .mc-disk-skel .skel-line, #dev-machines .mc-spark-skel")].map((el) => {
        const r = el.getBoundingClientRect();
        return { cls: el.className, w: Math.round(r.width), h: Math.round(r.height) };
      }));
      assert.ok(skelBars.length >= 9, `Machines ${vp.width}px expected skeleton bars, got ${skelBars.length}`);
      for (const bar of skelBars) {
        assert.ok(bar.w >= 20 && bar.h >= 8, `Machines ${vp.width}px skeleton bar collapsed: ${JSON.stringify(bar)}`);
      }
      if (vp.width === 390) {
        await page.evaluate(() => document.querySelector("#dev-machines [data-mc]")?.focus());
      }
      const before = await page.evaluate(() => {
        const cards = [...document.querySelectorAll("#dev-machines > section")];
        const idx = cards.length >= 2 ? 1 : 0;
        return Math.round(cards[idx].getBoundingClientRect().top * 10) / 10;
      });
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 1 && !document.querySelector("#dev-machines .mc-grid-skel"), { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      if (vp.width === 390) {
        const focusedAttr = await page.evaluate(() => document.activeElement?.getAttribute?.("data-mc") ?? null);
        assert.notEqual(focusedAttr, null, "Machines 390px: focus on [data-mc] must survive metrics arrival");
      }
      const after = await page.evaluate(() => {
        const cards = [...document.querySelectorAll("#dev-machines > section")];
        const idx = cards.length >= 2 ? 1 : 0;
        return Math.round(cards[idx].getBoundingClientRect().top * 10) / 10;
      });
      assert.ok(Math.abs(after - before) <= 2,
        `Machines normal/${vp.width}px card shifted ${after - before}px (before=${before}, after=${after})`);
    } finally {
      await close();
    }
  }

  for (const mode of ["fail", "empty"]) {
    const { page, close } = await openPage({
      width: 390,
      height: 844,
      hash: "#/devices/machines",
      holdPatterns: ["/api/metrics/summary", "/api/sysmon"],
      failPatterns: mode === "fail" ? ["/api/metrics/summary", "/api/sysmon"] : [],
      emptyPatterns: mode === "empty" ? ["/api/metrics/summary", "/api/sysmon"] : [],
    });
    try {
      await page.waitForSelector("#dev-machines .mc-grid-skel", { timeout: 10000 });
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 1 && !document.querySelector("#dev-machines .mc-grid-skel"), { timeout: 10000 });
      const leftover = await page.evaluate(() => ({
        skel: document.querySelectorAll("#dev-machines .mc-grid-skel").length,
        emptyGrid: document.querySelectorAll("#dev-machines .mc-grid-empty").length,
      }));
      assert.equal(leftover.skel, 0, `Machines ${mode}: skeleton must clear once settled`);
      assert.equal(leftover.emptyGrid, 0, `Machines ${mode}: settled card must not keep custom .mc-grid-empty`);
    } finally {
      await close();
    }
  }
});

test("Usage Stats (#/devices/stats) skeleton holds the place of the real card, clears fail/empty naturally, and writes zero statsCache", async () => {
  for (const vp of SIZES) {
    const { page, close } = await openPage({
      ...vp,
      hash: "#/devices/stats",
      holdPatterns: ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"],
    });
    try {
      await page.waitForSelector("#sec-token.st-loading", { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const skelBars = await page.evaluate(() => [...document.querySelectorAll("#sec-token :is(.tu-stat-big, .tu-stat-proj, .tu-chart-box, .tu-rt-val, .tu-sub-totals b, .tu-sub-agents > span, .tu-row-val), #sec-attention .st-skel-att .skel-line")].map((el) => {
        const r = el.getBoundingClientRect(), style = getComputedStyle(el);
        return { cls: el.className || el.tagName, w: Math.round(r.width), h: Math.round(r.height), bg: style.backgroundColor, color: style.color,
          hidden: el.matches(".skel-line") || style.color === "rgba(0, 0, 0, 0)" || [...el.children].every((child) => getComputedStyle(child).visibility === "hidden") };
      }));
      assert.ok(skelBars.length >= 16, `Stats ${vp.width}px expected skeleton bars, got ${skelBars.length}`);
      for (const bar of skelBars) {
        assert.ok(bar.w >= 20 && bar.h >= 8 && bar.bg !== "rgba(0, 0, 0, 0)", `Stats ${vp.width}px skeleton bar not drawn: ${JSON.stringify(bar)}`);
        assert.ok(bar.hidden, `Stats ${vp.width}px placeholder figure is readable: ${JSON.stringify(bar)}`);
      }
      assert.equal(await page.locator("#sec-token .st-card[inert]").count(), 1, "placeholder figures are out of reach");
      const before = await page.evaluate(() => ({
        attTop: Math.round(document.querySelector("#sec-attention").getBoundingClientRect().top * 10) / 10,
      }));
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 3 && !document.querySelector("#sec-token.st-loading"), { timeout: 10000 });
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      const after = await page.evaluate(() => ({
        attTop: Math.round(document.querySelector("#sec-attention").getBoundingClientRect().top * 10) / 10,
      }));
      const dy = Math.round((after.attTop - before.attTop) * 10) / 10;
      assert.ok(Math.abs(dy) <= 2,
        `Stats normal/${vp.width}px #sec-attention shifted ${dy}px (before=${before.attTop}, after=${after.attTop})`);
      const statsKeys = await page.evaluate(() => Object.keys(localStorage).filter((k) => k.includes("statsCache")));
      assert.deepEqual(statsKeys, [], `Stats must not persist statsCache in localStorage (found ${JSON.stringify(statsKeys)})`);
    } finally {
      await close();
    }
  }

  for (const mode of ["fail", "empty"]) {
    const { page, close } = await openPage({
      width: 390,
      height: 844,
      hash: "#/devices/stats",
      holdPatterns: ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"],
      failPatterns: mode === "fail" ? ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"] : [],
      emptyPatterns: mode === "empty" ? ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"] : [],
    });
    try {
      await page.waitForSelector("#sec-token.st-loading", { timeout: 10000 });
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 3 && !document.querySelector("#sec-token.st-loading"), { timeout: 10000 });
      const card = await page.evaluate(() => {
        const el = document.querySelector("#sec-token .st-card");
        return {
          minH: el ? getComputedStyle(el).minHeight : null,
          h: el ? Math.round(el.getBoundingClientRect().height) : null,
        };
      });
      assert.ok(["0px", "auto"].includes(card.minH), `Stats ${mode}: settled error/empty card must not force min-height (got ${card.minH})`);
      if (mode === "fail") {
        assert.ok(card.h < 300, `Stats fail: error card must not keep blank 669/997px void (got ${card.h}px)`);
        await page.evaluate(() => { document.querySelector("#sec-token [data-stats-retry]").focus(); });
        await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
        const beforeRetryTop = await page.evaluate(() => Math.round(document.querySelector("#sec-attention").getBoundingClientRect().top * 10) / 10);
        await page.evaluate(() => {
          window.__lsResetGate();
          document.querySelector("#sec-token [data-stats-retry]").click();
        });
        await page.waitForFunction(() => window.__lsHeldCount >= 6, { timeout: 10000 });
        const duringRetryTop = await page.evaluate(() => Math.round(document.querySelector("#sec-attention").getBoundingClientRect().top * 10) / 10);
        assert.ok(Math.abs(duringRetryTop - beforeRetryTop) <= 1,
          `Stats retry-fail must not jump while retrying (before=${beforeRetryTop}, during=${duringRetryTop})`);
        await page.evaluate(() => window.__lsRelease());
        await page.waitForFunction(() => window.__lsSettledCount >= 6, { timeout: 10000 });
        await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
        const afterRetry = await page.evaluate(() => ({
          top: Math.round(document.querySelector("#sec-attention").getBoundingClientRect().top * 10) / 10,
          focused: !!document.activeElement?.matches?.("#sec-token [data-stats-retry]"),
        }));
        assert.ok(Math.abs(afterRetry.top - beforeRetryTop) <= 1,
          `Stats retry-fail must not jump after failing again (before=${beforeRetryTop}, after=${afterRetry.top})`);
        assert.equal(afterRetry.focused, true, "Stats retry-fail must preserve focus on [data-stats-retry]");
      }
    } finally {
      await close();
    }
  }
});

test("Devices Connect (#/devices/connect) reserves QR height only while loading and reverts naturally on fail", async () => {
  for (const mode of ["normal", "fail"]) {
    const { page, close } = await openPage({
      width: 390,
      height: 844,
      hash: "#/devices/connect",
      holdPatterns: ["/api/pair/new"],
      failPatterns: mode === "fail" ? ["/api/pair/new"] : [],
    });
    try {
      await page.waitForSelector('.qr-wrap [role="status"]', { timeout: 10000 });
      const loadingH = await page.evaluate(() => Math.round(document.querySelector(".qr-wrap").getBoundingClientRect().height));
      assert.ok(loadingH >= 200, `Connect ${mode}: loading .qr-wrap height ${loadingH}px must reserve >= 200px`);
      const box = await page.locator('.qr-wrap [role="status"]').evaluate((el) => [el.offsetWidth, el.offsetHeight, getComputedStyle(el).backgroundColor]);
      assert.deepEqual(box.slice(0, 2), [196, 196], `Connect ${mode}: placeholder takes the size of the code`);
      assert.notEqual(box[2], "rgba(0, 0, 0, 0)", `Connect ${mode}: placeholder is drawn`);
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 1 && !document.querySelector('.qr-wrap [role="status"]'), { timeout: 10000 });
      const settled = await page.evaluate(() => {
        const w = document.querySelector(".qr-wrap");
        return { minH: getComputedStyle(w).minHeight, h: Math.round(w.getBoundingClientRect().height) };
      });
      assert.ok(["0px", "auto"].includes(settled.minH), `Connect ${mode}: settled .qr-wrap must not keep min-height (got ${settled.minH})`);
      if (mode === "fail") {
        assert.ok(settled.h < 100, `Connect fail: retry button wrap must not keep 208px void (got ${settled.h}px)`);
        await page.evaluate(() => { document.querySelector("#retry-browser-code").focus(); });
        await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
        const beforeRetry = await page.evaluate(() => ({
          top: Math.round(document.querySelector(".pair-hint").getBoundingClientRect().top * 10) / 10,
          h: Math.round(document.querySelector(".qr-wrap").getBoundingClientRect().height * 10) / 10,
        }));
        await page.evaluate(() => {
          window.__lsResetGate();
          document.querySelector("#retry-browser-code").click();
        });
        await page.waitForFunction(() => window.__lsHeldCount >= 2, { timeout: 10000 });
        await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
        const duringRetry = await page.evaluate(() => ({
          top: Math.round(document.querySelector(".pair-hint").getBoundingClientRect().top * 10) / 10,
          h: Math.round(document.querySelector(".qr-wrap").getBoundingClientRect().height * 10) / 10,
        }));
        assert.ok(Math.abs(duringRetry.top - beforeRetry.top) <= 1 && Math.abs(duringRetry.h - beforeRetry.h) <= 1,
          `Connect retry-fail must not bounce .qr-wrap while retrying (before=${JSON.stringify(beforeRetry)}, during=${JSON.stringify(duringRetry)})`);
        await page.evaluate(() => window.__lsRelease());
        await page.waitForFunction(() => window.__lsSettledCount >= 2 && !document.querySelector("#retry-browser-code")?.disabled, { timeout: 10000 });
        await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
        const afterRetry = await page.evaluate(() => ({
          top: Math.round(document.querySelector(".pair-hint").getBoundingClientRect().top * 10) / 10,
          h: Math.round(document.querySelector(".qr-wrap").getBoundingClientRect().height * 10) / 10,
          focusedId: document.activeElement?.id || null,
        }));
        assert.ok(Math.abs(afterRetry.top - beforeRetry.top) <= 1 && Math.abs(afterRetry.h - beforeRetry.h) <= 1,
          `Connect retry-fail must not jump after failing again (before=${JSON.stringify(beforeRetry)}, after=${JSON.stringify(afterRetry)})`);
        assert.equal(afterRetry.focusedId, "retry-browser-code", "Connect retry-fail must preserve focus on #retry-browser-code");
      }
    } finally {
      await close();
    }
  }
});
