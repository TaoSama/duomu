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
import { pinLatinFonts } from "./latin-fonts.mjs";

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

function makePatch({ holdPatterns = [], stuckPatterns = [], failPatterns = [], emptyPatterns = [] } = {}) {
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
  window.__lsStripHeights = [];
  requestAnimationFrame(function sample() {
    const strip = document.querySelector(".mc-tok-summary");
    if (strip) window.__lsStripHeights.push(strip.getBoundingClientRect().height);
    requestAnimationFrame(sample);
  });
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
    if (${JSON.stringify(stuckPatterns)}.some((m) => key.includes(m))) await new Promise(() => {});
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
  stuckPatterns = [],
  failPatterns = [],
  emptyPatterns = [],
  locale = "zh-CN",
  time = null,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  await pinLatinFonts(context);
  if (time) await context.clock.setFixedTime(time);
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
      body = Buffer.concat([body, Buffer.from(makePatch({ holdPatterns, stuckPatterns, failPatterns, emptyPatterns }), "utf8")]);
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
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll("#dev-machines .mc-ver > .skel-line")].filter((el) => el.getAttribute("aria-hidden") !== "true").length), 0, "version placeholder is hidden from screen readers");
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
  // The card says when it was updated: narrow digits, then wide ones.
  for (const { time, ...vp } of SIZES.flatMap((size) => [[11, 11], [20, 8]].map(([h, m]) => ({ ...size, time: new Date(2026, 11, 30, h, m) })))) {
    const { page, close } = await openPage({
      ...vp,
      time,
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
      assert.ok(await page.evaluate(() => [...document.querySelectorAll("#sec-token :is(.tu-stat-big, .tu-sub-totals, .tu-row-btn, .tu-hm-grid)")].every((el) => el.closest("[inert]"))), "placeholder figures are out of reach");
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
        `Stats normal/${vp.width}px at ${time.toTimeString().slice(0, 5)} #sec-attention shifted ${dy}px (before=${before.attTop}, after=${after.attTop})`);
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

// The line under the chart ends with the time of the update. At these widths it
// just fits or just does not, and the figures can be read a minute later or by
// a hub in another time zone.
test("Usage Stats stays still whatever the time of the update is", async () => {
  const at = (time) => new Date(2026, 11, 30, ...time.split(":").map(Number));
  for (const [locale, widths] of [["zh-CN", [710]], ["en-US", [842, 846, 850]]]) for (const width of widths) {
    for (const [from, to] of [["11:19", "11:20"], ["11:11", "20:08"], ["20:08", "11:11"]]) {
      const { page, close } = await openPage({
        width, height: 900, locale, time: at(from),
        hash: "#/devices/stats",
        holdPatterns: ["/api/usage/today", "/api/usage/summary", "/api/super/attention-summary"],
      });
      try {
        await page.waitForSelector("#sec-token.st-loading", { timeout: 10000 });
        const read = () => page.evaluate(async () => {
          await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
          const updated = document.querySelector("#sec-token .tu-chart-foot > span:last-child");
          return { top: document.querySelector("#sec-attention").getBoundingClientRect().top, width: updated.getBoundingClientRect().width, text: updated.textContent };
        });
        const before = await read();
        await page.clock.setFixedTime(at(to));
        await page.evaluate(() => window.__lsRelease());
        await page.waitForFunction(() => window.__lsSettledCount >= 3 && !document.querySelector("#sec-token.st-loading"), { timeout: 10000 });
        const after = await read(), where = `${locale} ${width}px ${from} -> ${to}`;
        assert.ok(after.text.endsWith(to), `${where}: the card shows ${after.text}`);
        assert.ok(Math.abs(after.top - before.top) <= 2, `${where}: #sec-attention shifted ${after.top - before.top}px`);
        assert.equal(after.width, before.width, `${where}: the time takes the same room`);
      } finally {
        await close();
      }
    }
  }
});

test("Usage Stats: every control seen while loading works, and a choice made then is kept", async () => {
  for (const size of [{ width: 390, height: 844 }, { width: 844, height: 390, mobile: true }, { width: 1440, height: 900 }]) {
    const { page, close } = await openPage({ ...size, hash: "#/devices/stats", holdPatterns: ["/api/usage/", "/api/super/attention-summary"] });
    const at = `${size.width}px`;
    try {
      await page.waitForSelector("#sec-token.st-loading");
      await twoFrames(page);
      const dead = await page.evaluate(() => [...document.querySelectorAll("#devices-body :is(button, a[href], select):not(.tu-row-btn, .tu-hm-cell)")].filter((el) => {
        if (el.disabled || !el.checkVisibility({ visibilityProperty: true })) return false;
        el.scrollIntoView({ block: "center" });
        const r = el.getBoundingClientRect();
        return r.width > 2 && r.height > 2 && !el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
      }).map((el) => el.textContent.trim()));
      assert.deepEqual(dead, [], `${at}: seen but out of reach`);
      const choose = (selector) => size.width === 1440 ? page.locator(selector).click() : page.locator(selector).tap();
      await choose('#sec-token [data-tu-range="1d"]');
      await choose('#sec-token [data-tu-dim="models"]');
      const chosen = () => page.locator("#sec-token .seg .on").evaluateAll((els) => els.map((el) => el.dataset.tuDim || el.dataset.tuRange));
      assert.equal(await page.locator("#sec-token.st-loading").count(), 1);
      assert.deepEqual(await chosen(), ["models", "1d"], `${at}: chosen while loading`);
      await page.evaluate(() => window.__lsRelease());
      await page.waitForSelector("#sec-token:not(.st-loading) .m-dot");
      assert.deepEqual(await chosen(), ["models", "1d"], `${at}: kept once loaded`);
    } finally {
      await close();
    }
  }
});

test("Usage Stats: a press the figures arrive in the middle of still counts", async () => {
  for (const { by, input } of [
    { by: "the page's own read", input: "mouse" },
    { by: "the page's own read", input: "touch" },
    { by: "the poll for devices", input: "mouse" }, // one read is still out, so only the poll draws
  ]) {
    const polled = by === "the poll for devices", attention = "/api/super/attention-summary";
    const { page, close } = await openPage({ width: 390, height: 844, hash: "#/devices/stats",
      holdPatterns: polled ? ["/api/usage/"] : ["/api/usage/", attention], stuckPatterns: polled ? [attention] : [] });
    const at = `${by}, ${input}`;
    try {
      await page.waitForSelector("#sec-token.st-loading");
      const button = page.locator('#sec-token [data-tu-dim="models"]');
      await button.evaluate((el) => el.scrollIntoView({ block: "center" }));
      await twoFrames(page);
      const box = await button.boundingBox(), x = box.x + box.width / 2, y = box.y + box.height / 2;
      const cdp = await page.context().newCDPSession(page);
      if (input === "mouse") { await page.mouse.move(x, y); await page.mouse.down(); }
      else await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x, y }] });
      await page.evaluate(() => window.__lsRelease());
      await page.waitForSelector("#sec-token:not(.st-loading)");
      if (input === "mouse") await page.mouse.up();
      else await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await twoFrames(page);
      assert.deepEqual(await page.locator("#sec-token [data-tu-dim].on").evaluateAll((els) => els.map((el) => el.dataset.tuDim)), ["models"], at);
      assert.ok(await page.locator("#sec-token .m-dot").count(), `${at}: shown by model`);
    } finally {
      await close();
    }
  }
});

test("Usage Stats shows bars, not made-up zeros, in the day and hour pickers while loading", async () => {
  const usage = ["/api/usage/today", "/api/usage/summary"];
  const picks = (page) => page.evaluate(() => [...document.querySelectorAll("#sec-token .tu-hm-pick-row")].map((row) => {
    const text = row.querySelector(".pt"), box = text.getBoundingClientRect(), style = getComputedStyle(text), pick = row.querySelector(".pick").getBoundingClientRect();
    return { place: [pick.top, pick.width, pick.height].map(Math.round), bar: [box.width >= 20, box.height >= 8], color: style.color, bg: style.backgroundColor };
  }));
  const clear = "rgba(0, 0, 0, 0)";
  for (const locale of ["zh-CN", "en-US"]) {
    for (const size of [{ width: 390, height: 844 }, { width: 960, height: 900, mobile: true }]) {
      const { page, close } = await openPage({ ...size, locale, hash: "#/devices/stats", holdPatterns: usage });
      try {
        await page.waitForSelector("#sec-token.st-loading .tu-hm-pick-row .pt");
        await twoFrames(page);
        const loading = await picks(page);
        assert.equal(loading.length, 2);
        for (const { bar, color, bg } of loading) {
          assert.deepEqual([color, bg === clear, ...bar], [clear, false, true, true], `${locale}/${size.width}px: placeholder value is readable or not drawn as a bar`);
        }
        await page.evaluate(() => window.__lsRelease());
        await page.waitForSelector("#sec-token:not(.st-loading) .tu-hm-pick-row .pt");
        await twoFrames(page);
        const done = await picks(page);
        assert.deepEqual(done.map(({ place }) => place), loading.map(({ place }) => place), `${locale}/${size.width}px: pickers moved`);
        for (const { color, bg } of done) assert.ok(color !== clear && bg === clear, `${locale}/${size.width}px: loaded value looks like a bar`);
      } finally {
        await close();
      }
    }
  }
});

test("Usage Stats hides the model colour dots while loading by model", async () => {
  const { page, close } = await openPage({ width: 1440, height: 900, hash: "#/devices/stats" });
  try {
    await page.locator('#sec-token [data-tu-dim="models"]').click();
    await page.waitForSelector("#sec-token:not(.st-loading) .m-dot");
    const dots = () => page.locator("#sec-token .m-dot").evaluateAll((els) => els.map((el) => getComputedStyle(el).visibility));
    assert.ok((await dots()).every((v) => v === "visible"));
    await page.locator("#sec-token").evaluate((el) => el.classList.add("st-loading"));
    assert.ok((await dots()).every((v) => v === "hidden"));
  } finally {
    await close();
  }
});

const stripState = (page) => page.evaluate(() => {
  const strip = document.querySelector(".mc-tok-summary");
  return {
    height: Math.round(strip.getBoundingClientRect().height * 10) / 10,
    listTop: Math.round(document.querySelector("#dev-machines").getBoundingClientRect().top * 10) / 10,
    text: strip.innerText,
    bars: [...strip.querySelectorAll(".mc-tok-ph")].filter((el) => el.getClientRects().length).map((el) => {
      const r = el.getBoundingClientRect(), style = getComputedStyle(el);
      return { w: Math.round(r.width), h: Math.round(r.height), bg: style.backgroundColor, color: style.color, aria: el.getAttribute("aria-hidden") };
    }),
  };
});
const twoFrames = (page) => page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

test("Today Token strip on Computers holds its height while the figures are read and leaves nothing behind", async () => {
  for (const vp of SIZES) {
    const { page, close } = await openPage({ ...vp, holdPatterns: ["/api/usage/today"] });
    try {
      await page.waitForSelector("#dev-machines > section");
      await page.waitForFunction(() => window.__lsHeldCount >= 1);
      await twoFrames(page);
      const loading = await stripState(page);
      if (vp.width <= 760) {
        assert.ok(loading.bars.length >= 2, `${vp.width}px: placeholder bars are drawn, got ${loading.bars.length}`);
        for (const bar of loading.bars) {
          assert.ok(bar.w >= 20 && bar.h >= 8 && bar.bg !== "rgba(0, 0, 0, 0)" && bar.color === "rgba(0, 0, 0, 0)" && bar.aria === "true",
            `${vp.width}px: placeholder bar ${JSON.stringify(bar)}`);
        }
      } else {
        assert.equal(loading.bars.length, 0, `${vp.width}px keeps the one-line reading text`);
        assert.match(loading.text, /正在读取今日用量汇总/);
      }
      await page.evaluate(() => window.__lsRelease());
      await page.waitForSelector(".mc-tok-summary .mc-tok-pill:not(.mc-tok-ph)");
      await twoFrames(page);
      const done = await stripState(page);
      assert.equal(done.bars.length, 0);
      const heights = await page.evaluate(() => window.__lsStripHeights);
      assert.ok(heights.length >= 2 && Math.max(...heights) - Math.min(...heights) <= 2,
        `${vp.width}px: strip height changed between its first frame and the end (${[...new Set(heights)].join(", ")})`);
      assert.ok(Math.abs(done.height - loading.height) <= 2 && Math.abs(done.listTop - loading.listTop) <= 2,
        `${vp.width}px: strip moved the list (loading ${loading.height}/${loading.listTop}, done ${done.height}/${done.listTop})`);
    } finally {
      await close();
    }
  }

  for (const mode of ["fail", "empty"]) {
    const { page, close } = await openPage({
      holdPatterns: ["/api/usage/today"],
      failPatterns: mode === "fail" ? ["/api/usage/today"] : [],
      emptyPatterns: mode === "empty" ? ["/api/usage/today"] : [],
    });
    try {
      await page.waitForSelector("#dev-machines > section");
      await page.waitForFunction(() => window.__lsHeldCount >= 1);
      await page.evaluate(() => window.__lsRelease());
      await page.waitForFunction(() => window.__lsSettledCount >= 1 && !document.querySelector(".mc-tok-ph"));
      await twoFrames(page);
      const settled = await stripState(page);
      const natural = await page.evaluate(() => {
        const strip = document.querySelector(".mc-tok-summary"), style = getComputedStyle(strip);
        return Math.max(parseFloat(style.minHeight), document.querySelector(".mc-tok-copy").offsetHeight + parseFloat(style.paddingTop) + parseFloat(style.paddingBottom) + 2);
      });
      assert.ok(settled.height <= natural + 1, `${mode}: strip keeps a blank line (${settled.height} > ${natural})`);
      if (mode === "fail") {
        // Reading again after a failure must not bring the placeholder back.
        await page.evaluate(() => { window.__lsResetGate(); location.hash = "#/devices/connect"; });
        await page.waitForSelector(".qr-wrap");
        await page.evaluate(() => { location.hash = "#/devices/machines"; });
        await page.waitForSelector("#dev-machines > section");
        await page.waitForFunction(() => window.__lsHeldCount >= 2);
        await twoFrames(page);
        assert.equal((await stripState(page)).height, settled.height, "reading again after a failure keeps the strip as it was");
        await page.evaluate(() => window.__lsRelease());
        await page.waitForFunction(() => window.__lsSettledCount >= 2);
        await twoFrames(page);
        assert.equal((await stripState(page)).height, settled.height, "failing again keeps the strip as it was");
      }
    } finally {
      await close();
    }
  }
});
