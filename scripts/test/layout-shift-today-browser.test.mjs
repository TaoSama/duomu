// Headless Chromium regression tests for Today (#/wb):
// - Zero layout shifts across 390/710/1440px (data, empty inbox, failed inbox,
//   isolated /render delay, isolated long-summary delay, tab switch)
// - Full untruncated summaries on mobile 390/710px AND desktop 960/1440px
// - Error handling: never mislabel as "暂无记录", preserve in-memory values,
//   and show stale-refresh warning when timer refresh fails after initial load
// - Auth isolation: zero localStorage persistence, in-flight auth-gen mismatch
//   discarded, and 401 -> re-login cleans memory and reloads cleanly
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
  inboxMode = "normal",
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
  window.__lsInboxMode = ${JSON.stringify(inboxMode)};
  window.__lsFailMatches = ${JSON.stringify(failMatches)};
  window.__lsLang = ${JSON.stringify(lang)};
  window.__lsCalls = [];
  window.__lsCLS = 0;
  window.__lsIntervals = [];
  const _origSetInterval = window.setInterval;
  window.setInterval = function(fn, ms) {
    if (typeof fn === "function" && Number(ms) >= 30000) window.__lsIntervals.push(fn);
    return _origSetInterval.apply(this, arguments);
  };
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
  window.__setLsFail = function(matches) {
    window.__lsFailMatches = Array.isArray(matches) ? matches : [];
  };
  window.__setLsSummaryMode = function(mode) {
    window.__lsSummaryMode = mode;
  };
  function extraMock(urlStr) {
    const u = new URL(urlStr, location.href);
    const p = u.pathname.replace(/^.*?\\/api\\//, "/api/");
    const q = u.searchParams;
    if (p === "/api/login" || p === "/api/pair") {
      return _json({ ok: true });
    }
    if (p === "/api/inbox") {
      if (window.__lsInboxMode === "empty") return _json({ convs: [], unread: 0, channels: [] });
      if (window.__lsInboxMode === "fail") return _json({ error: "inbox unavailable" }, 500);
    }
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
  inboxMode = "normal",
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
    if (rel === "/machine-monitor-demo.js") {
      body = Buffer.concat([body, Buffer.from(makePatch({ delayMatches, delayMs, summaryMode, inboxMode, failMatches, lang }), "utf8")]);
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

test("Today (#/wb) holds steady across 390/710/1440px for normal, empty, and failed inbox as well as isolated /render and summary delays", async (t) => {
  const allDelayed = ["/api/wb/home-summaries", "/render", "/api/super/timers", "/api/inbox"];

  // 1. 390 & 710: normal inbox, empty inbox, and failed inbox all stay within <= 4px & CLS <= 0.02
  for (const width of [390, 710]) {
    for (const inboxMode of ["normal", "empty", "fail"]) {
      const page = await openDelayedPage(t, {
        width, height: width === 390 ? 844 : 900, hash: "#/wb",
        delayMatches: allDelayed, inboxMode,
      });
      await page.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
      await page.waitForTimeout(150);
      const before = await measureTops(page, ["a.wb-agenda-capture", "#wb-today-attention"]);
      assert.notEqual(before["a.wb-agenda-capture"], null, `${width}px (${inboxMode}) capture visible immediately`);
      await page.waitForTimeout(DELAY_MS + 350);
      await page.waitForSelector("#wb-today-activity", { timeout: 6000 });
      const after = await measureTops(page, ["a.wb-agenda-capture", "#wb-today-attention", "#wb-today-activity", "#wb-today-outcomes"]);
      const cls = await page.evaluate(() => Math.round((window.__lsCLS || 0) * 1000) / 1000);
      assert.ok(Math.abs(after["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]) <= 4,
        `${width}px (${inboxMode}) capture shifted ${after["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]}px`);
      assert.ok(Math.abs(after["#wb-today-attention"] - before["#wb-today-attention"]) <= 4,
        `${width}px (${inboxMode}) attention shifted ${after["#wb-today-attention"] - before["#wb-today-attention"]}px`);
      assert.notEqual(after["#wb-today-activity"], null, `${width}px (${inboxMode}) activity renders once inbox settles`);
      assert.notEqual(after["#wb-today-outcomes"], null, `${width}px (${inboxMode}) outcomes renders once inbox settles`);
      assert.ok(cls <= 0.02, `${width}px (${inboxMode}) CLS ${cls} must be <= 0.02`);
    }
  }

  // 2. 1440px desktop: isolated /render delay (multi-row) and isolated long-summary delay produce 0 CLS
  for (const scenario of [
    { name: "render-only", delayMatches: ["/render"], summaryMode: "normal" },
    { name: "long-summary-only", delayMatches: ["/api/wb/home-summaries"], summaryMode: "long" },
    { name: "all-delayed", delayMatches: allDelayed, summaryMode: "long" },
  ]) {
    const page = await openDelayedPage(t, {
      width: 1440, height: 900, mobile: false, hash: "#/wb",
      delayMatches: scenario.delayMatches, summaryMode: scenario.summaryMode,
    });
    await page.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await page.waitForTimeout(150);
    const during = await page.evaluate(() => ({
      hasSkel: !!document.querySelector(".wb-agenda-glance .wb-glance-skel"),
      sectionCount: document.querySelectorAll(".wb-agenda-glance section").length,
    }));
    assert.equal(during.hasSkel, true, `1440px (${scenario.name}) right rail must hold skeleton until all async sources settle`);
    assert.equal(during.sectionCount, 0, `1440px (${scenario.name}) right rail must not prematurely paint shifting sections`);
    const before = await measureTops(page, ["a.wb-agenda-capture", "#wb-today-attention"]);
    await page.waitForTimeout(DELAY_MS + 350);
    await page.waitForSelector(".wb-agenda-glance section:last-child", { timeout: 6000 });
    const settled = await measureTops(page, ["a.wb-agenda-capture", "#wb-today-attention", ".wb-agenda-glance section:nth-child(2)", ".wb-agenda-glance section:last-child"]);
    await page.waitForTimeout(250);
    const stable = await measureTops(page, [".wb-agenda-glance section:nth-child(2)", ".wb-agenda-glance section:last-child"]);
    const cls = await page.evaluate(() => Math.round((window.__lsCLS || 0) * 1000) / 1000);
    assert.ok(Math.abs(settled["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]) <= 4,
      `1440px (${scenario.name}) capture shifted ${settled["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]}px`);
    assert.ok(Math.abs(stable[".wb-agenda-glance section:nth-child(2)"] - settled[".wb-agenda-glance section:nth-child(2)"]) <= 1,
      `1440px (${scenario.name}) right rail Life section shifted after settle`);
    assert.ok(Math.abs(stable[".wb-agenda-glance section:last-child"] - settled[".wb-agenda-glance section:last-child"]) <= 1,
      `1440px (${scenario.name}) right rail Work section shifted after settle`);
    assert.ok(cls <= 0.01, `1440px (${scenario.name}) CLS ${cls} must be <= 0.01 (right rail must not jump)`);
  }
});

test("Long summaries show full untruncated text on mobile 390/710px AND desktop 960/1440px without shifting", async (t) => {
  const delayMatches = ["/api/wb/home-summaries", "/render"];
  for (const vp of [
    { width: 390, height: 844, sel: ".wb-agenda-mobile-glance .wb-agenda-reading.is-module-summary > :last-child" },
    { width: 710, height: 900, sel: ".wb-agenda-mobile-glance .wb-agenda-reading.is-module-summary > :last-child" },
    { width: 1440, height: 900, sel: ".wb-agenda-glance .wb-agenda-reading.is-module-summary > :last-child" },
  ]) {
    const page = await openDelayedPage(t, { ...vp, hash: "#/wb", delayMatches, summaryMode: "long" });
    await page.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
    await page.waitForTimeout(150);
    const before = await measureTops(page, ["a.wb-agenda-capture"]);
    await page.waitForTimeout(DELAY_MS + 350);
    const after = await measureTops(page, ["a.wb-agenda-capture"]);
    const cls = await page.evaluate(() => Math.round((window.__lsCLS || 0) * 1000) / 1000);
    assert.ok(Math.abs(after["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]) <= 6,
      `${vp.width}px long summary shifted capture by ${after["a.wb-agenda-capture"] - before["a.wb-agenda-capture"]}px`);
    assert.ok(cls <= 0.02, `${vp.width}px long summary CLS ${cls} must be <= 0.02`);

    const summaryInfo = await page.evaluate((sel) => {
      const el = [...document.querySelectorAll(sel)].find((n) => n.textContent.includes("18.32 kWh"));
      if (!el) return null;
      const cs = getComputedStyle(el);
      return {
        whiteSpace: cs.whiteSpace,
        textOverflow: cs.textOverflow,
        overflowX: el.scrollWidth - el.clientWidth,
        text: el.textContent,
        height: Math.round(el.getBoundingClientRect().height),
      };
    }, vp.sel);
    assert.ok(summaryInfo, `${vp.width}px long summary must render`);
    assert.notEqual(summaryInfo.whiteSpace, "nowrap", `${vp.width}px long summary must wrap (never truncate)`);
    assert.ok(summaryInfo.overflowX <= 2, `${vp.width}px long summary must not clip horizontally (overflow=${summaryInfo.overflowX}px)`);
    assert.match(summaryInfo.text, /储能电池剩余 84%/, `${vp.width}px long summary must render full text`);
  }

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

test("Errors never mislabel as no-records, /render failure does not jump, and timer refresh failure shows notice with prior timers", async (t) => {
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

  // 2. /render-only failure must not jump on 390/710/1440px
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

  // 3. Subsequent timer refresh failure keeps prior timers AND displays stale-refresh warning
  const timerPage = await openDelayedPage(t, { width: 1440, height: 900, mobile: false, hash: "#/wb", delayMatches: [] });
  await timerPage.waitForFunction(() => document.querySelector(".wb-agenda-brief p")?.textContent?.includes("项定时"));
  await timerPage.evaluate(() => {
    window.__setLsFail(["/api/super/timers"]);
    for (const fn of (window.__lsIntervals || [])) {
      try { fn(); } catch {}
    }
  });
  await timerPage.waitForTimeout(250);
  const briefAfterFail = await timerPage.textContent(".wb-agenda-brief p");
  assert.ok(briefAfterFail && briefAfterFail.includes("定时"), `prior timers must remain visible, got ${briefAfterFail}`);
  assert.ok(briefAfterFail && briefAfterFail.includes("暂时无法刷新"), `timer refresh failure must show stale notice, got ${briefAfterFail}`);
});

test("Auth isolation: zero localStorage persistence, late response after auth-gen switch discarded, and 401 re-login clears memory and reloads", async (t) => {
  // 1. Today persists ZERO workbench data to localStorage (no config/readouts/inbox/today caches)
  const pageA = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb", delayMatches: [],
    storage: [["duomu.header-status-auth-gen", JSON.stringify("gen-account-A")]],
  });
  await pageA.waitForFunction(() => document.body.textContent.includes("每日用电 18.32 kWh"));
  const wbKeys = await pageA.evaluate(() =>
    Object.keys(localStorage).filter((k) => k.startsWith("duomu.wbCache.") || ["duomu.wbConfig.v1", "duomu.wbReadouts.v1", "duomu.wbTodayCache.v1", "duomu.wbInboxSnap.v1"].includes(k)));
  assert.deepEqual(wbKeys, [], `Today must not persist cross-reload caches in localStorage (found ${JSON.stringify(wbKeys)})`);

  // 2. P1-2: Late summary response arriving after another tab switches auth-gen must be discarded
  const racePage = await openDelayedPage(t, {
    width: 390, height: 844, hash: "#/wb",
    delayMatches: ["/api/wb/home-summaries"],
    delayMs: 500,
    storage: [["duomu.header-status-auth-gen", JSON.stringify("gen-account-A")]],
  });
  await racePage.waitForSelector("a.wb-agenda-capture", { timeout: 6000 });
  await racePage.waitForTimeout(120);
  // Simulate another tab logging in as account B while account A's summary request is in flight
  await racePage.evaluate(() => {
    localStorage.setItem("duomu.header-status-auth-gen", JSON.stringify("gen-account-B"));
  });
  await racePage.waitForTimeout(600);
  const raceResult = await racePage.evaluate(() => ({
    body: document.body.textContent || "",
    wbKeys: Object.keys(localStorage).filter((k) => k.startsWith("duomu.wbCache.") || k.startsWith("duomu.wbReadouts")),
  }));
  assert.doesNotMatch(raceResult.body, /每日用电 18\.32 kWh/, "late response from prior auth-gen must not render into new account");
  assert.deepEqual(raceResult.wbKeys, [], "late response from prior auth-gen must not write any cache key");

  // 3. P1-1: 401 session expiry -> re-login without manual refresh clears memory and reloads page
  const reloginPage = await openDelayedPage(t, {
    width: 1440, height: 900, mobile: false, hash: "#/wb", delayMatches: [],
    storage: [["duomu.header-status-auth-gen", JSON.stringify("gen-account-A")]],
  });
  await reloginPage.waitForSelector("#wb-today-attention .wb-today-item", { timeout: 6000 });
  // Trigger a 401 on an authenticated API call to transition cleanly into #login
  await reloginPage.evaluate(async () => {
    window.__preReloginMarker = "account-A-memory";
    window.__origFetchFor401 = window.fetch;
    window.fetch = async (input, init) => {
      const u = typeof input === "string" ? input : input?.url || "";
      if (u.includes("/api/super/timers") || u.includes("/api/wb")) {
        return new Response(JSON.stringify({ error: "unauthorized" }), { status: 401, headers: { "Content-Type": "application/json" } });
      }
      return window.__origFetchFor401(input, init);
    };
    // Trigger authenticated API call that hits 401 -> showLogin()
    document.querySelector('[data-wb-agenda-day="-1"]')?.click();
  });
  await reloginPage.waitForSelector("#login:not([hidden])", { timeout: 6000 });
  // Submit login form as account B -> must trigger a full page reload (clearing window.__preReloginMarker)
  await reloginPage.fill("#login-token", "new-account-token");
  const reloaded = reloginPage.waitForEvent("load", { timeout: 6000 });
  await reloginPage.click('#login-form button[type="submit"]');
  await reloaded;
  const markerAfter = await reloginPage.evaluate(() => window.__preReloginMarker ?? null);
  assert.equal(markerAfter, null, "re-authenticating after a prior session must reload the page to wipe all in-memory state");
});
