// Headless Chromium regression tests preventing layout shifts (CLS),
// cross-login cache leaks, error mislabeling, and desktop summary truncation
// on Today (#/wb) across 390/710/960/1440px.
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

const LONG_SUMMARY_ZH = "每日用电 18.32 kWh · 客厅空调开启 25°C · 卧室湿度 52% · 今日太阳能发电 9.4 kWh · 储能电池剩余 84%";

function makePatch({
  delayMatches = [],
  delayMs = DELAY_MS,
  summaryMode = "normal",
  failMatches = [],
  lang = "zh",
} = {}) {
  return `
;(function(){
  const _origFetch = window.fetch;
  const _json = (obj, status = 200) => Promise.resolve(new Response(JSON.stringify(obj), {
    status, headers: { "Content-Type": "application/json" }
  }));
  window.__lsDelayMatches = ${JSON.stringify(delayMatches)};
  window.__lsDelayMs = ${Number(delayMs)};
  window.__lsSummaryMode = ${JSON.stringify(summaryMode)};
  window.__lsFailMatches = ${JSON.stringify(failMatches)};
  window.__lsLang = ${JSON.stringify(lang)};
  window.__lsCalls = [];
  window.__lsCLS = 0;
  try {
    new PerformanceObserver((list) => {
      for (const e of list.getEntries()) {
        if (!e.hadRecentInput) window.__lsCLS += e.value;
      }
    }).observe({ type: "layout-shift", buffered: true });
  } catch {}
  window.__setLsDelay = function(matches, ms) {
    window.__lsDelayMatches = Array.isArray(matches) ? matches : (matches ? [matches] : []);
    window.__lsDelayMs = Number(ms || 0);
    window.__lsCalls = [];
    window.__lsCLS = 0;
  };
  function extraMock(urlStr) {
    const u = new URL(urlStr, location.href);
    const p = u.pathname.replace(/^.*?\\/api\\//, "/api/");
    const q = u.searchParams;
    if (p === "/api/wb/home-summaries") {
      if (window.__lsSummaryMode === "fail") return _json({ error: "summary fetch failed" }, 500);
      if (window.__lsSummaryMode === "empty") return _json({ summaries: {} });
      if (q.get("source") === "extension") {
        const longMode = window.__lsSummaryMode === "long";
        return _json({
          summaries: {
            "ext-11a0b2c3d4e5f60718293a4b5c6d": { text: longMode ? ${JSON.stringify(LONG_SUMMARY_ZH)} : "每日用电 18.32 kWh" },
            "ext-22b1c3d4e5f60718293a4b5c6d7e": { text: "完成度 68% · 1 待评审" },
            "ext-33c2d4e5f60718293a4b5c6d7e8f": { text: "本周打卡 4 / 5 天" },
          }
        });
      }
      return _json({
        summaries: {
          "books": { text: window.__lsLang === "en" ? "5 notes · 2 archived this week" : "5 条便签 · 近 7 天新增", empty: false },
          "ledger": { text: "共 12 条 · 敏感余额 9988 元", empty: false },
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
    if (window.__lsFailMatches.some((m) => key.includes(m))) {
      return _json({ error: "injected failure" }, 500);
    }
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
  mobile = width <= 720,
  hash = "#/wb",
  delayMatches = [],
  delayMs = DELAY_MS,
  summaryMode = "normal",
  failMatches = [],
  lang = "zh",
  storage = null,
} = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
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
      body = Buffer.concat([body, Buffer.from(makePatch({ delayMatches, delayMs, summaryMode, failMatches, lang }), "utf8")]);
    }
    return route.fulfill({
      status: 200,
      contentType: MIME[path.extname(full)] || "application/octet-stream",
      body,
    });
  });
  await context.addInitScript(({ entries, lg }) => {
    if (lg) localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (entries && !sessionStorage.getItem("__lsSeeded")) {
      sessionStorage.setItem("__lsSeeded", "1");
      for (const [k, v] of entries) {
        try { localStorage.setItem(k, v); } catch {}
      }
    }
  }, { entries: storage, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], `unexpected page errors on ${hash} (${width}px)`));
  await page.goto(`${ORIGIN}/${hash}`, { waitUntil: "domcontentloaded" });
  return page;
}

async function measureTops(page, selectors) {
  return page.evaluate((sels) => {
    const out = {};
    for (const sel of sels) {
      const el = document.querySelector(sel);
      if (!el) { out[sel] = null; continue; }
      const r = el.getBoundingClientRect();
      out[sel] = r.width > 0 && r.height > 0 ? Math.round(r.top * 10) / 10 : null;
    }
    return out;
  }, selectors);
}

test("Today (#/wb) stays steady across 390/710/1440px when summaries, /render, inbox, and timers arrive late", async (t) => {
  const delayMatches = ["/api/wb/home-summaries", "/render", "/api/super/timers", "/api/inbox"];

  for (const vp of [
    { width: 390, height: 844, anchors: ["a.wb-agenda-capture", "#wb-today-activity", "#wb-today-outcomes"] },
    { width: 710, height: 900, anchors: ["a.wb-agenda-capture", "#wb-today-activity", "#wb-today-outcomes"] },
    { width: 1440, height: 900, anchors: ["a.wb-agenda-capture", "#wb-today-activity", "#wb-today-outcomes"] },
  ]) {
    // 1. Cold first open (no localStorage)
    const page = await openDelayedPage(t, { ...vp, hash: "#/wb", delayMatches });
    await page.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await page.waitForTimeout(150);
    const before = await measureTops(page, vp.anchors);
    for (const sel of vp.anchors) {
      assert.notEqual(before[sel], null, `${vp.width}px first-open ${sel} must be visible before delayed APIs resolve`);
    }
    await page.waitForTimeout(DELAY_MS + 350);
    const after = await measureTops(page, vp.anchors);
    const cls = await page.evaluate(() => Math.round((window.__lsCLS || 0) * 1000) / 1000);
    for (const sel of vp.anchors) {
      const dy = Math.abs(after[sel] - before[sel]);
      assert.ok(dy <= 14, `${vp.width}px cold open ${sel} shifted ${dy}px (before=${before[sel]}, after=${after[sel]})`);
    }
    assert.ok(cls <= 0.05, `${vp.width}px cold open CLS ${cls} must be <= 0.05`);

    const storage = await page.evaluate(() => Object.entries(localStorage));

    // 2. Tab switch away and back (#/wb -> #/collie -> #/wb)
    await page.evaluate(() => window.__setLsDelay([], 0));
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.waitForTimeout(140);
    await page.evaluate((m) => window.__setLsDelay(m, 420), delayMatches);
    await page.evaluate(() => { location.hash = "#/wb"; });
    await page.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await page.waitForTimeout(140);
    const tabAnchors = vp.width === 1440 ? [...vp.anchors, ".wb-agenda-glance section:last-child"] : vp.anchors;
    const tabBefore = await measureTops(page, tabAnchors);
    await page.waitForTimeout(DELAY_MS + 300);
    const tabAfter = await measureTops(page, tabAnchors);
    for (const sel of tabAnchors) {
      const dy = Math.abs(tabAfter[sel] - tabBefore[sel]);
      assert.ok(dy <= 4, `${vp.width}px tab-switch ${sel} shifted ${dy}px`);
    }

    // 3. Reopen with cached storage
    const page2 = await openDelayedPage(t, { ...vp, hash: "#/wb", delayMatches, storage });
    await page2.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await page2.waitForTimeout(140);
    const reBefore = await measureTops(page2, tabAnchors);
    await page2.waitForTimeout(DELAY_MS + 300);
    const reAfter = await measureTops(page2, tabAnchors);
    for (const sel of tabAnchors) {
      const dy = Math.abs(reAfter[sel] - reBefore[sel]);
      assert.ok(dy <= 14, `${vp.width}px reopen ${sel} shifted ${dy}px`);
    }
  }
});

test("Long summaries never shift 390/710/1440px and stay untruncated on desktop 960/1440px", async (t) => {
  const delayMatches = ["/api/wb/home-summaries", "/render"];
  for (const vp of [
    { width: 390, height: 844 },
    { width: 710, height: 900 },
    { width: 1440, height: 900 },
  ]) {
    const page = await openDelayedPage(t, { ...vp, hash: "#/wb", delayMatches, summaryMode: "long" });
    await page.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await page.waitForTimeout(150);
    const before = await measureTops(page, ["a.wb-agenda-capture"]);
    await page.waitForTimeout(DELAY_MS + 350);
    const after = await measureTops(page, ["a.wb-agenda-capture"]);
    const cls = await page.evaluate(() => Math.round((window.__lsCLS || 0) * 1000) / 1000);
    assert.ok(Math.abs(after["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]) <= 4,
      `${vp.width}px long summary shifted capture by ${after["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]}px`);
    assert.ok(cls <= 0.02, `${vp.width}px long summary CLS ${cls} must be <= 0.02`);

    if (vp.width === 1440) {
      const desktopSummary = await page.evaluate(() => {
        const el = [...document.querySelectorAll(".wb-agenda-glance .wb-agenda-reading.is-module-summary > :last-child")]
          .find((n) => n.textContent.includes("18.32 kWh"));
        if (!el) return null;
        const cs = getComputedStyle(el);
        return {
          whiteSpace: cs.whiteSpace,
          textOverflow: cs.textOverflow,
          height: Math.round(el.getBoundingClientRect().height),
          overflowX: el.scrollWidth - el.clientWidth,
        };
      });
      assert.ok(desktopSummary, "desktop glance renders long summary");
      assert.notEqual(desktopSummary.whiteSpace, "nowrap", "desktop long summary must wrap instead of truncating");
      assert.ok(desktopSummary.height >= 40, `desktop long summary must show full wrapped text (height=${desktopSummary.height}px)`);
      assert.ok(desktopSummary.overflowX <= 2, `desktop long summary must not clip horizontally (overflow=${desktopSummary.overflowX}px)`);
    }
  }

  // English 960px & 1440px short phrase must not truncate
  for (const width of [960, 1440]) {
    const enPage = await openDelayedPage(t, { width, height: 900, mobile: false, hash: "#/wb", delayMatches: [], lang: "en" });
    await enPage.waitForSelector(".wb-agenda-glance .wb-agenda-reading.is-module-summary", { timeout: 6000 });
    const enCheck = await enPage.evaluate(() => {
      const el = [...document.querySelectorAll(".wb-agenda-glance .wb-agenda-reading.is-module-summary > :last-child")]
        .find((n) => n.textContent.includes("5 notes"));
      if (!el) return null;
      const cs = getComputedStyle(el);
      return { whiteSpace: cs.whiteSpace, overflowX: el.scrollWidth - el.clientWidth, text: el.textContent };
    });
    assert.ok(enCheck, `${width}px EN summary present`);
    assert.notEqual(enCheck.whiteSpace, "nowrap", `${width}px EN summary must not force nowrap`);
    assert.ok(enCheck.overflowX <= 2, `${width}px EN summary "${enCheck.text}" must not clip`);
  }
});

test("Summary errors, cached refresh failures, and /render failures never mislabel as no-records or jump", async (t) => {
  // 1. Cold summary failure shows "暂时无法读取", never "暂无记录", and does not jump
  const failPage = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb",
    delayMatches: ["/api/wb/home-summaries"],
    summaryMode: "fail",
  });
  await failPage.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
  await failPage.waitForTimeout(150);
  const failBefore = await measureTops(failPage, ["a.wb-agenda-capture"]);
  await failPage.waitForTimeout(DELAY_MS + 350);
  const failAfter = await measureTops(failPage, ["a.wb-agenda-capture"]);
  const failTexts = await failPage.evaluate(() =>
    [...document.querySelectorAll(".wb-agenda-mobile-glance .wb-agenda-reading.is-module-summary")].map((el) => el.textContent.trim()));
  assert.ok(Math.abs(failAfter["a.wb-agenda-capture"] - failBefore["a.wb-agenda-capture"]) <= 4,
    `summary failure jumped capture by ${failAfter["a.wb-agenda-capture"] - failBefore["a.wb-agenda-capture"]}px`);
  assert.ok(failTexts.some((txt) => txt.includes("暂时无法读取")), `summary failure must show 暂时无法读取, got ${JSON.stringify(failTexts)}`);
  assert.ok(failTexts.every((txt) => !txt.includes("暂无记录")), `summary failure must never show 暂无记录, got ${JSON.stringify(failTexts)}`);

  // 2. Cached reading preserved when subsequent refresh fails
  const warmPage = await openDelayedPage(t, { width: 390, height: 844, hash: "#/wb", delayMatches: [] });
  await warmPage.waitForFunction(() => document.body.textContent.includes("每日用电 18.32 kWh"));
  const warmStorage = await warmPage.evaluate(() => Object.entries(localStorage));

  const failWarmPage = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb",
    delayMatches: ["/api/wb/home-summaries"],
    summaryMode: "fail",
    storage: warmStorage,
  });
  await failWarmPage.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
  await failWarmPage.waitForTimeout(DELAY_MS + 350);
  const keptText = await failWarmPage.evaluate(() => document.querySelector(".wb-agenda-mobile-glance")?.textContent || "");
  assert.match(keptText, /每日用电 18\.32 kWh/, "cached reading must be preserved when refresh fails");
  assert.doesNotMatch(keptText, /暂无记录/, "refresh failure must never overwrite cached reading with 暂无记录");

  // 3. /render-only failure must not jump upward on 390/710/1440px
  for (const vp of [{ width: 390, height: 844 }, { width: 710, height: 900 }, { width: 1440, height: 900 }]) {
    const rPage = await openDelayedPage(t, {
      ...vp, hash: "#/wb",
      delayMatches: ["/render"],
      failMatches: ["/render"],
    });
    await rPage.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await rPage.waitForTimeout(150);
    const rBefore = await measureTops(rPage, ["a.wb-agenda-capture"]);
    await rPage.waitForTimeout(DELAY_MS + 350);
    const rAfter = await measureTops(rPage, ["a.wb-agenda-capture"]);
    const cls = await rPage.evaluate(() => Math.round((window.__lsCLS || 0) * 1000) / 1000);
    assert.ok(Math.abs(rAfter["a.wb-agenda-capture"] - rBefore["a.wb-agenda-capture"]) <= 4,
      `${vp.width}px /render failure jumped capture by ${rAfter["a.wb-agenda-capture"] - rBefore["a.wb-agenda-capture"]}px`);
    assert.ok(cls <= 0.02, `${vp.width}px /render failure CLS ${cls} must be <= 0.02`);
  }
});

test("Auth isolation: sensitive modules never persist, logout clears all caches, and new auth-gen never shows prior account data", async (t) => {
  // 1. Seed account A auth-gen and load Today
  const pageA = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb", delayMatches: [],
    storage: [["duomu.header-status-auth-gen", JSON.stringify("gen-account-A")]],
  });
  await pageA.waitForFunction(() => document.body.textContent.includes("每日用电 18.32 kWh"));
  const snapA = await pageA.evaluate(() => {
    const out = {};
    for (const k of Object.keys(localStorage)) {
      if (k.startsWith("duomu.wb")) out[k] = localStorage.getItem(k);
    }
    return out;
  });

  // Sensitive module ("ledger") summary and inbox message content must never persist in localStorage
  const allPersistedText = JSON.stringify(snapA);
  assert.doesNotMatch(allPersistedText, /敏感余额 9988/, "sensitive module summary must never be persisted to localStorage");
  assert.equal(snapA["duomu.wbInboxSnap.v1"], undefined, "inbox messages/contacts must never be persisted to localStorage");
  assert.equal(snapA["duomu.wbTodayCache.v1"], undefined, "wbTodayCache must not be persisted");
  assert.ok(snapA["duomu.wbCache.readouts"]?.includes("gen-account-A"), "readouts cache must bind to duomu.header-status-auth-gen");

  // 2. Switch auth generation to account B while delaying APIs -> account A data must never render
  const storageB = [
    ...Object.entries(snapA),
    ["duomu.header-status-auth-gen", JSON.stringify("gen-account-B")],
  ];
    const pageB = await openDelayedPage(t, {
      width: 390, height: 844, hash: "#/wb",
      delayMatches: ["/api/wb/home-summaries", "/render", "/api/inbox"],
      delayMs: 4000,
      storage: storageB,
    });
    await pageB.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await pageB.waitForTimeout(150);
    const leaked = await pageB.evaluate(() => ({
      bodyText: document.body.textContent || "",
      remainingReadouts: localStorage.getItem("duomu.wbCache.readouts"),
      remainingConfig: localStorage.getItem("duomu.wbCache.config"),
    }));
    assert.doesNotMatch(leaked.bodyText, /每日用电 18\.32 kWh/, "account B must never see account A cached summary");
    assert.ok(
      leaked.remainingReadouts === null || !leaked.remainingReadouts.includes("gen-account-A"),
      `stale account A readouts cache must be evicted on auth-gen mismatch, got ${leaked.remainingReadouts}`,
    );

  // 3. Clicking logout clears all workbench caches (including any legacy keys)
  const logoutPage = await openDelayedPage(t, {
    width: 1440, height: 900, mobile: false, hash: "#/collie", delayMatches: [],
    storage: [
      ...Object.entries(snapA),
      ["duomu.header-status-auth-gen", JSON.stringify("gen-account-A")],
      ["duomu.wbConfig.v1", '{"legacy":true}'],
      ["duomu.wbReadouts.v1", '{"legacy":true}'],
      ["duomu.wbTodayCache.v1", '{"legacy":true}'],
      ["duomu.wbInboxSnap.v1", '{"legacy":true}'],
    ],
  });
  await logoutPage.waitForSelector("#logout", { state: "attached", timeout: 6000 });
  await logoutPage.evaluate(() => { document.querySelector("#logout").click(); });
  await logoutPage.waitForFunction(() =>
    !localStorage.getItem("duomu.wbCache.config") &&
    !localStorage.getItem("duomu.wbCache.readouts") &&
    !localStorage.getItem("duomu.wbConfig.v1") &&
    !localStorage.getItem("duomu.wbReadouts.v1") &&
    !localStorage.getItem("duomu.wbTodayCache.v1") &&
    !localStorage.getItem("duomu.wbInboxSnap.v1"),
  { timeout: 6000 });
});
