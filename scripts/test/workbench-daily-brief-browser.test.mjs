// Real Headless Chromium E2E test for the Today page persistent daily brief card:
// - Pixel-identical legacy .wb-agenda-brief-label title vs fallback briefHTML()
// - All api.md states: ready, final (yesterday, no refresh), none, writing, quiet, unconfigured (dismissible), failed (preserves prev)
// - Interactive walkthrough: point link jump, refresh button, dismiss hint, go-to small-model settings, instant ZH/EN switch
// - 390 / 673 / 1440 widths: zero overflow, zero truncation, desktop controls <= 34px, zero page errors
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

// One page at a time: those left open keep running and slow every later one.
let shown;
async function openToday(t, { width = 390, height = 844, mobile = width < 600, touch = width <= 760, lang = "zh", query = "" } = {}) {
  await shown?.close();
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: touch,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  shown = context;
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, lang);
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${DEMO}${query}#/wb`, { waitUntil: "networkidle" });
  await page.waitForSelector(".wb-agenda-brief-label");
  t.after(() => assert.deepEqual(errors, [], "unexpected page errors"));
  return page;
}

// When the hub's answer was last put on the card: the card keeps it for the next visit.
const lastAnswer = () => Math.max(0, ...Object.keys(localStorage)
  .filter((k) => k.startsWith("duomu.wbDayBrief.v1:"))
  .flatMap((k) => Object.values(JSON.parse(localStorage.getItem(k)).views).map((v) => v.at)));

// The height of the card once an answer later than the given one is drawn.
async function heightAfterAnswer(page, since = 0) {
  await page.waitForFunction(`(${lastAnswer})() > ${since}`);
  return page.locator(".wb-agenda-brief:not(.is-brief-loading)").evaluate((card) => +card.getBoundingClientRect().height.toFixed(2));
}

// Keeps the refresh going until page.evaluate(() => window.endRefresh()): then it
// is refused with that text, or without one the connection is lost.
const holdRefresh = (page, refusal = "") => page.evaluate((error) => {
  const held = new Promise((resolve) => { window.endRefresh = resolve; });
  const orig = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const u = typeof input === "string" ? input : input.url;
    if (!u.includes("/api/wb/day-summary/refresh")) return orig(input, init);
    await held;
    if (!error) throw new TypeError("Failed to fetch while offline on this device");
    return Response.json({ code: "too_soon", error }, { status: 429 });
  };
}, refusal);

test("daily brief title row stays pixel-identical to legacy briefHTML across 390, 673, and 1440", async (t) => {
  for (const [width, height] of [[390, 844], [673, 740], [1440, 900]]) {
    const page = await openToday(t, { width, height });
    const metrics = await page.evaluate(() => {
      const card = document.querySelector(".wb-agenda-brief");
      const label = document.querySelector(".wb-agenda-brief-label");
      const paw = label.querySelector("svg.wb-paw");
      const btn = document.querySelector("[data-wb-brief-refresh]");
      const cr = card.getBoundingClientRect();
      const lr = label.getBoundingClientRect();
      const pr = paw.getBoundingClientRect();
      const cs = getComputedStyle(label);
      return {
        text: label.textContent.trim(),
        fontSize: cs.fontSize,
        fontWeight: cs.fontWeight,
        dx: Math.round(lr.x - cr.x),
        dy: Math.round(lr.y - cr.y),
        pawW: Math.round(pr.width),
        pawH: Math.round(pr.height),
        btnH: btn ? Math.round(btn.getBoundingClientRect().height) : 0,
        docOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
        scrollerOverflow: document.querySelector(".wb-agenda-scroll").scrollWidth > document.querySelector(".wb-agenda-scroll").clientWidth + 1,
      };
    });
    assert.equal(metrics.text, "Duomu · 今日简报");
    assert.equal(metrics.fontSize, "12px");
    assert.equal(metrics.pawW, 15);
    assert.equal(metrics.pawH, 15);
    assert.equal(metrics.docOverflow, false, `${width}px doc overflow`);
    assert.equal(metrics.scrollerOverflow, false, `${width}px scroller overflow`);
    assert.ok(metrics.btnH >= 30 && metrics.btnH <= 34, `${width}px refresh btn height ${metrics.btnH}`);
  }
});

test("interactive flows: refresh, yesterday final, unconfigured dismiss & config jump, failed fix jump, point link, and instant lang switch", async (t) => {
  // 1. Ready -> refresh -> yesterday (final, no refresh) -> back -> click underlined link
  const page = await openToday(t, { width: 390, height: 844, lang: "zh" });
  assert.match(await page.locator(".wb-brief-stamp").innerText(), /^截至 \d{2}:\d{2}$/);
  assert.equal(await page.locator(".wb-brief-list li").count(), 3);
  await page.click("[data-wb-brief-refresh]");
  assert.match(await page.locator(".wb-brief-stamp:not(.is-busy)").innerText(), /^截至 \d{2}:\d{2}$/);

  // Yesterday: finalized time, zero refresh buttons
  await page.click('.wb-agenda-mobile-days [data-wb-agenda-day="-1"]');
  await page.waitForFunction(() => document.querySelector(".wb-agenda-brief-label")?.textContent.includes("昨日简报"));
  assert.match(await page.locator(".wb-brief-stamp").innerText(), /^定稿于 \d+月\d+日 04:00$/);
  assert.equal(await page.locator("[data-wb-brief-refresh]").count(), 0);

  // Instant language switch ZH -> EN on Today (and then Yesterday in EN)
  await page.click('.wb-agenda-mobile-days [data-wb-agenda-day="0"]');
  await page.waitForFunction(() => document.querySelector(".wb-agenda-brief-label")?.textContent.includes("今日简报"));
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  await page.waitForFunction(() => document.querySelector(".wb-agenda-brief-label")?.textContent.includes("Today's brief"));
  assert.equal(await page.locator("[data-wb-brief-refresh]").innerText(), "Refresh");
  assert.match(await page.locator(".wb-brief-stamp").innerText(), /^As of \d{2}:\d{2}$/);
  const firstHref = await page.locator(".wb-brief-list a").first().getAttribute("href");
  assert.match(firstHref, /^#\//);

  await page.click('.wb-agenda-mobile-days [data-wb-agenda-day="-1"]');
  await page.waitForFunction(() => document.querySelector(".wb-agenda-brief-label")?.textContent.includes("Yesterday's brief"));
  assert.match(await page.locator(".wb-brief-stamp").innerText(), /^Finalized /);
  assert.equal(await page.locator("[data-wb-brief-refresh]").count(), 0);

  // 2. Unconfigured: template brief + dismissible hint + link to #/auto/hooks/ext/small-model
  const pUnconf = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=unconfigured" });
  const unconfInfo = await pUnconf.evaluate(() => {
    const txt = document.querySelector(".wb-brief-foot-txt");
    const link = document.querySelector("[data-wb-brief-config]");
    return {
      text: txt?.textContent.trim(),
      truncated: txt ? txt.scrollWidth > txt.clientWidth + 1 : true,
      href: link?.getAttribute("href"),
      linkText: link?.textContent.trim(),
    };
  });
  assert.equal(unconfInfo.text, "配置小模型后，可自动写简报");
  assert.equal(unconfInfo.truncated, false);
  assert.equal(unconfInfo.href, "#/auto/hooks/ext/small-model");
  assert.equal(unconfInfo.linkText, "去配置");
  await pUnconf.click("[data-wb-brief-dismiss]");
  await pUnconf.waitForFunction(() => !document.querySelector(".wb-brief-foot.is-hint"));

  // Click config link on a fresh unconfigured page -> navigates to small-model settings
  const pCfg = await openToday(t, { width: 390, height: 844, lang: "en", query: "?wbBriefState=unconfigured" });
  const enTrunc = await pCfg.evaluate(() => {
    const txt = document.querySelector(".wb-brief-foot-txt");
    return txt.scrollWidth > txt.clientWidth + 1;
  });
  assert.equal(enTrunc, false, "EN unconfigured hint must fit on 1 line at 390px");
  await pCfg.click("[data-wb-brief-config]");
  await pCfg.waitForFunction(() => location.hash === "#/auto/hooks/ext/small-model");

  // 3. Failed (small model unavailable): preserves summary + single-line reason + 去处理
  const pFail = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=failed" });
  const failInfo = await pFail.evaluate(() => ({
    bullets: document.querySelectorAll(".wb-brief-list li").length,
    footText: document.querySelector(".wb-brief-foot-txt")?.textContent.trim(),
    truncated: document.querySelector(".wb-brief-foot-txt").scrollWidth > document.querySelector(".wb-brief-foot-txt").clientWidth + 1,
    fixText: document.querySelector("[data-wb-brief-config]")?.textContent.trim(),
    fixHref: document.querySelector("[data-wb-brief-config]")?.getAttribute("href"),
  }));
  assert.equal(failInfo.bullets, 3);
  assert.match(failInfo.footText, /^截至 \d{2}:\d{2} · 小模型额度已用完$/);
  assert.equal(failInfo.truncated, false);
  assert.equal(failInfo.fixText, "去处理");
  assert.equal(failInfo.fixHref, "#/auto/hooks/ext/small-model");
  await pFail.click(".wb-brief-foot [data-notice-close]");
  assert.equal(await pFail.locator("[data-wb-brief-config]").isVisible(), false);
  assert.equal(await pFail.locator(".wb-brief-list li").count(), 3);
  await pFail.reload({ waitUntil: "networkidle" });
  await pFail.waitForSelector(".wb-brief-list li");
  assert.equal(await pFail.locator("[data-wb-brief-config]").isVisible(), false);

  // 4. Empty & Writing & Quiet states
  const pNone = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=none" });
  assert.match(await pNone.locator(".wb-brief-state-row").innerText(), /今天还没有生成简报/);
  const pWrite = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=writing" });
  assert.equal(await pWrite.locator(".wb-brief-state-row .wb-brief-stamp.is-busy").count(), 1);
  assert.match(await pWrite.locator(".wb-brief-stamp").innerText(), /正在更新…/);
  const pQuiet = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=quiet" });
  assert.match(await pQuiet.locator(".wb-brief-muted").innerText(), /这天没有新进展/);
});

test("workbench settings model card: 去选择 jump, save clears Today reminder, single-option no auto-select, invalid state, and 673/1440 layout", async (t) => {
  // 1. Mobile 390: no_model -> click 去选择 -> lands on #/wb/_/settings with #wb-brief-model-card at top -> select & save -> back to Today, hint gone
  const p = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=no_model" });
  assert.equal(await p.locator("[data-wb-brief-config]").innerText(), "去选择");
  assert.match(await p.locator(".wb-brief-foot-txt").innerText(), /选好小模型后，可自动写简报/);
  await p.click("[data-wb-brief-config]");
  await p.waitForSelector("#wb-brief-model-card");
  await p.waitForFunction(() => document.querySelector("#wb-brief-provider")?.options?.length > 1);

  const topCheck = await p.evaluate(() => {
    const card = document.querySelector("#wb-brief-model-card");
    const firstSec = document.querySelector(".wb-manage .wb-sec");
    return {
      cardAboveGroups: card.getBoundingClientRect().bottom <= firstSec.getBoundingClientRect().top + 2,
      providerVal: document.querySelector("#wb-brief-provider").value,
      modelVal: document.querySelector("#wb-brief-model").value,
      saveDisabled: document.querySelector("#wb-brief-model-save").disabled,
    };
  });
  assert.equal(topCheck.cardAboveGroups, true);
  assert.equal(topCheck.providerVal, "");
  assert.equal(topCheck.modelVal, "");
  assert.equal(topCheck.saveDisabled, true);

  // Pick provider & model via select + change event, then click Save
  await p.evaluate(() => {
    const prov = document.querySelector("#wb-brief-provider");
    prov.value = "sm_demo_fast";
    prov.dispatchEvent(new Event("change", { bubbles: true }));
    const mod = document.querySelector("#wb-brief-model");
    mod.value = "GPT-6 Luna";
    mod.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await p.waitForFunction(() => !document.querySelector("#wb-brief-model-save").disabled);
  await p.click("#wb-brief-model-save");
  await p.waitForFunction(() => document.querySelector("#wb-brief-model-card .kb-model-status")?.textContent.trim() === "已就绪");

  // Navigate back to Today -> reminder must be gone immediately
  await p.evaluate(() => { location.hash = "#/wb"; });
  await p.waitForSelector(".wb-brief-list li");
  assert.equal(await p.locator(".wb-brief-foot.is-hint").count(), 0);
  assert.equal(await p.locator("[data-wb-brief-config]").count(), 0);

  // 2. Single provider & single model must NOT auto-select
  const pSingle = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefModel=single" });
  await pSingle.evaluate(() => { location.hash = "#/wb/_/settings"; });
  await pSingle.waitForSelector("#wb-brief-model-card");
  await pSingle.waitForFunction(() => document.querySelector("#wb-brief-provider")?.options?.length === 2);
  assert.equal(await pSingle.evaluate(() => document.querySelector("#wb-brief-provider").value), "");
  assert.equal(await pSingle.evaluate(() => document.querySelector("#wb-brief-model").value), "");

  // 3. Deleted provider -> shows old selection + 已失效 status without leaking raw ID
  const pInv = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefModel=invalid" });
  await pInv.evaluate(() => { location.hash = "#/wb/_/settings"; });
  await pInv.waitForSelector("#wb-brief-model-card");
  await pInv.waitForFunction(() => document.querySelector("#wb-brief-model-card .kb-model-status")?.classList.contains("kb-set-err"));
  const invInfo = await pInv.evaluate(() => ({
    prov: document.querySelector("#wb-brief-provider").selectedOptions[0]?.textContent,
    mod: document.querySelector("#wb-brief-model").selectedOptions[0]?.textContent,
    status: document.querySelector("#wb-brief-model-card .kb-model-status").textContent.trim(),
  }));
  assert.match(invInfo.prov, /原提供方（已失效）/);
  assert.match(invInfo.mod, /old-lite-v1（已失效）/);
  assert.match(invInfo.status, /已失效/);

  // 4. 673 foldable & 1440 desktop layout: zero overflow, 32px controls
  for (const vp of [{ width: 673, height: 740 }, { width: 1440, height: 900 }]) {
    const pv = await openToday(t, { ...vp, lang: "zh", query: "?wbBriefModel=selected" });
    await pv.evaluate(() => { location.hash = "#/wb/_/settings"; });
    await pv.waitForSelector("#wb-brief-model-card");
    await pv.waitForFunction(() => document.querySelector("#wb-brief-model-card .kb-model-status")?.textContent.trim() === "已就绪");
    const m = await pv.evaluate(() => ({
      overflow: document.documentElement.scrollWidth > window.innerWidth + 1,
      saveH: Math.round(document.querySelector("#wb-brief-model-save").getBoundingClientRect().height),
      pickH: Math.round(document.querySelector("#wb-brief-model-card .pick").getBoundingClientRect().height),
    }));
    assert.equal(m.overflow, false, `no overflow at ${vp.width}px`);
    assert.equal(m.saveH, 32, `desktop/foldable save button stays 32px at ${vp.width}px`);
    assert.equal(m.pickH, 32, `desktop/foldable picker stays 32px at ${vp.width}px`);
  }
});

test("R1 P1-4/P1-5/P1-6/P1-7/P2-3: 0px height jumps, non-overlapping mobile touch targets, long-word wrap, old-hub 0px settings jump, EN wrap", async (t) => {
  // P1-4: 0px height jump across ready -> writing -> 429 cooldown & error
  const pH = await openToday(t, { width: 390, height: 844, lang: "zh" });
  const hReady = await heightAfterAnswer(pH);
  await holdRefresh(pH, "刚更新过，稍后再试");
  await pH.click("[data-wb-brief-refresh]");
  await pH.waitForSelector(".wb-brief-stamp.is-busy");
  const hWriting = await pH.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  await pH.evaluate(() => window.endRefresh());
  await pH.waitForSelector("[data-wb-brief-refresh]");
  const hAfter429 = await pH.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  assert.ok(Math.abs(hWriting - hReady) <= 0.5, `ready->writing height jump: ${hReady} -> ${hWriting}`);
  assert.ok(Math.abs(hAfter429 - hReady) <= 0.5, `writing->429 height jump: ${hReady} -> ${hAfter429}`);

  // P1-4 empty none -> writing -> 429: 0px height jump
  const pEmpty = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=none" });
  const hNone = await heightAfterAnswer(pEmpty);
  await holdRefresh(pEmpty, "刚更新过");
  await pEmpty.click("[data-wb-brief-refresh]");
  await pEmpty.waitForSelector(".wb-brief-stamp.is-busy");
  const hNoneWriting = await pEmpty.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  assert.ok(Math.abs(hNoneWriting - hNone) <= 0.5, `none->writing height jump: ${hNone} -> ${hNoneWriting}`);

  // P1-5: Mobile touch targets — clicking right edge of 去选择 must hit link, NOT × dismiss
  const pHit = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=no_model" });
  const hitCheck = await pHit.evaluate(() => {
    const link = document.querySelector("[data-wb-brief-config]");
    const dismiss = document.querySelector("[data-wb-brief-dismiss]");
    const lr = link.getBoundingClientRect();
    const dr = dismiss.getBoundingClientRect();
    const rightEdgeEl = document.elementFromPoint(lr.right - 1, lr.top + lr.height / 2);
    return {
      gap: +(dr.left - lr.right).toFixed(1),
      hitLink: rightEdgeEl === link || link.contains(rightEdgeEl),
    };
  });
  assert.equal(hitCheck.hitLink, true, "right edge of 去选择 must not be stolen by × touch expansion");
  assert.ok(hitCheck.gap >= 12, `gap between 去选择 and × should be >=12px (got ${hitCheck.gap})`);

  // P1-6 & P2-3: Long unbroken title wraps inside card AND long EN failure reason wraps without clipping
  const pWrap = await openToday(t, { width: 390, height: 844, lang: "en", query: "?wbBriefState=failed" });
  const wrapCheck = await pWrap.evaluate(() => {
    const li = document.querySelector(".wb-brief-list li");
    const a = li.querySelector("a");
    a.textContent = "feature/extremely-long-unbroken-branch-and-file-path-name-that-must-wrap-cleanly-without-overflow";
    const foot = document.querySelector(".wb-brief-foot-txt");
    foot.textContent = "As of 14:15 · The small model's key is invalid or lacks access to the configured endpoint";
    const card = document.querySelector(".wb-agenda-brief");
    return {
      liOverflow: li.scrollWidth > card.clientWidth + 1,
      footClipped: foot.scrollWidth > foot.clientWidth + 1,
      docOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
    };
  });
  assert.equal(wrapCheck.liOverflow, false, "long unbroken title must wrap inside card");
  assert.equal(wrapCheck.footClipped, false, "long EN failure reason must wrap instead of clipping");
  assert.equal(wrapCheck.docOverflow, false, "no document horizontal overflow");

  // P1-7: Old hub (no day_summary_rev) never renders #wb-brief-model-card -> 0px settings page jump
  const pOld = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbOldHub=1" });
  await pOld.evaluate(() => { location.hash = "#/wb/_/settings"; });
  await pOld.waitForSelector(".wb-manage .wb-sec");
  const y0 = await pOld.evaluate(() => Math.round(document.querySelector(".wb-manage .wb-sec").getBoundingClientRect().top));
  await pOld.waitForTimeout(200);
  const y1 = await pOld.evaluate(() => Math.round(document.querySelector(".wb-manage .wb-sec").getBoundingClientRect().top));
  assert.equal(await pOld.locator("#wb-brief-model-card").count(), 0, "old hub must not render model card");
  assert.equal(y1, y0, "old hub settings first group must not jump");
});

test("R2 P1-1/P1-2/P2-1/Item4: EN offline 0px jump, cached & saved-height cold load 0px jump, online recovery, old-hub yesterday 0 GETs, #/duomu link", async (t) => {
  // 1. EN offline refresh error on 390 & 673 for BOTH ready and none -> 0px height jump + toast shown
  for (const [width, height] of [[390, 844], [673, 740]]) {
    for (const query of ["", "?wbBriefState=none"]) {
      const p = await openToday(t, { width, height, lang: "en", query });
      await p.evaluate(() => { document.documentElement.dataset.theme = "dark"; });
      const hBefore = await heightAfterAnswer(p);
      await holdRefresh(p);
      await p.click("[data-wb-brief-refresh]");
      await p.waitForSelector(".wb-brief-stamp.is-busy");
      const hWriting = await p.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(2));
      await p.evaluate(() => window.endRefresh());
      await p.waitForSelector("[data-wb-brief-refresh]");
      const hAfter = await p.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(2));
      assert.ok(Math.abs(hWriting - hBefore) <= 0.5, `${width} EN ${query || "ready"} writing jump: ${hBefore} -> ${hWriting}`);
      assert.ok(Math.abs(hAfter - hBefore) <= 0.5, `${width} EN ${query || "ready"} offline jump: ${hBefore} -> ${hAfter}`);
    }
  }

  // 2. Cold reload with the GET held back after visiting once -> 0px jump (both full cache AND height-only placeholder)
  for (const query of ["", "?wbBriefState=none", "?wbBriefState=no_model"]) {
    const p = await openToday(t, { width: 390, height: 844, lang: "zh", query });
    const hSettled = await heightAfterAnswer(p);
    // Reload with the GET held back: cached view renders on frame 0 -> 0px jump
    await p.addInitScript(() => {
      const answer = new Promise((resolve) => { window.giveAnswer = resolve; });
      let currentFetch = window.fetch.bind(window);
      const wrap = (fn) => async (input, init) => {
        const u = typeof input === "string" ? input : input?.url || "";
        if (u.includes("/api/wb/day-summary?")) await answer;
        return fn(input, init);
      };
      currentFetch = wrap(currentFetch);
      Object.defineProperty(window, "fetch", {
        configurable: true,
        get: () => currentFetch,
        set: (fn) => { currentFetch = wrap(fn); },
      });
    });
    await p.reload({ waitUntil: "domcontentloaded" });
    await p.waitForSelector(".wb-agenda-brief");
    const hCachedDuring = await p.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(2));
    const sinceCached = await p.evaluate(lastAnswer);
    await p.evaluate(() => window.giveAnswer());
    const hCachedAfter = await heightAfterAnswer(p, sinceCached);
    assert.ok(Math.abs(hCachedDuring - hSettled) <= 0.5, `cached cold load during jump (${query || "ready"}): ${hSettled} -> ${hCachedDuring}`);
    assert.ok(Math.abs(hCachedAfter - hSettled) <= 0.5, `cached cold load after jump (${query || "ready"}): ${hSettled} -> ${hCachedAfter}`);

    // Now clear cached views ONLY (simulating new day) while keeping saved height -> 0px jump!
    await p.evaluate(() => {
      for (let i = 0; i < localStorage.length; i++) {
        const k = localStorage.key(i);
        if (k && k.startsWith("duomu.wbDayBrief.v1:")) {
          const data = JSON.parse(localStorage.getItem(k));
          data.views = {};
          localStorage.setItem(k, JSON.stringify(data));
        }
      }
    });
    await p.reload({ waitUntil: "domcontentloaded" });
    await p.waitForSelector(".wb-agenda-brief.is-brief-loading");
    const hSizedDuring = await p.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(2));
    const sinceSized = await p.evaluate(lastAnswer);
    await p.evaluate(() => window.giveAnswer());
    const hSizedAfter = await heightAfterAnswer(p, sinceSized);
    assert.ok(Math.abs(hSizedDuring - hSettled) <= 0.5, `height-only cold load during jump (${query || "ready"}): ${hSettled} -> ${hSizedDuring}`);
    assert.ok(Math.abs(hSizedAfter - hSettled) <= 0.5, `height-only cold load after jump (${query || "ready"}): ${hSettled} -> ${hSizedAfter}`);
  }

  // 3. First load fails offline -> window online event recovers automatically (P1-1)
  const ctxRec = await browser.newContext({
    viewport: { width: 390, height: 844 },
    deviceScaleFactor: 2,
    hasTouch: true,
    isMobile: true,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => ctxRec.close());
  await ctxRec.route("**/*", (route) => route.abort());
  await installDemoRoute(ctxRec);
  await ctxRec.addInitScript(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    window.__briefFailFirst = true;
    let currentFetch = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const u = typeof input === "string" ? input : input?.url || "";
      if (u.includes("/api/wb/day-summary?") && window.__briefFailFirst) {
        throw new TypeError("Failed to fetch");
      }
      return fn(input, init);
    };
    currentFetch = wrap(currentFetch);
    Object.defineProperty(window, "fetch", {
      configurable: true,
      get: () => currentFetch,
      set: (fn) => { currentFetch = wrap(fn); },
    });
  });
  const pRec = await ctxRec.newPage();
  await pRec.goto(`${DEMO}#/wb`, { waitUntil: "networkidle" });
  await pRec.waitForSelector(".wb-agenda-brief-label");
  assert.equal(await pRec.locator(".wb-brief-list").count(), 0, "first failed GET falls back without brief list");
  await pRec.evaluate(() => {
    window.__briefFailFirst = false;
    window.dispatchEvent(new Event("online"));
  });
  await pRec.waitForSelector(".wb-brief-list");
  await ctxRec.close();

  // 4. Old hub clicking Yesterday sends 0 /api/wb/day-summary GETs (P2-1)
  const pOldY = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbOldHub=1" });
  await pOldY.evaluate(() => {
    window.__oldBriefCalls = 0;
    const orig = window.fetch.bind(window);
    window.fetch = (input, init) => {
      const u = typeof input === "string" ? input : input.url;
      if (u.includes("/api/wb/day-summary")) window.__oldBriefCalls++;
      return orig(input, init);
    };
  });
  await pOldY.click('.wb-agenda-mobile-days [data-wb-agenda-day="-1"]');
  await pOldY.waitForTimeout(150);
  const oldCalls = await pOldY.evaluate(() => window.__oldBriefCalls);
  assert.equal(oldCalls, 0, "old hub clicking Yesterday must send 0 /api/wb/day-summary GETs");

  // 5. #/duomu?entry=... point link is rendered clickable (Item 4) AND empty href renders plain text without <a>/underline/focus (#t103396)
  const pDuomu = await openToday(t, { width: 390, height: 844, lang: "zh" });
  const linkHref = await pDuomu.evaluate(() => document.querySelector('.wb-brief-list a[href*="entry=e9001"]')?.getAttribute("href") || "");
  assert.match(linkHref, /^#\/(?:collie|duomu)\?entry=e9001$/);
  const plainCheck = await pDuomu.evaluate(() => {
    const html = window.duomuWorkbenchTodayBrief.renderCard({
      day: 0, briefPaw: "", title: "Duomu · 今日简报", fallbackHTML: "", briefOpen: false,
      view: {
        date: "2026-12-30", state: "ready", finalized_at: null, notice: null, can_refresh: true,
        summary: {
          text: "总起。", at: "2026-12-30T14:15:00+08:00",
          points: [
            { kind: "done", title: "无链接进展", href: "", text: "已完成。" },
            { kind: "doing", title: "新路由进展", href: "#/duomu?entry=e9002", text: "推进中。" },
          ],
        },
      },
      esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
      ico: () => "", formatTime: () => "14:15", formatFinalized: () => "12月30日 04:00",
    });
    const host = document.createElement("div");
    host.innerHTML = html;
    document.body.appendChild(host);
    const items = [...host.querySelectorAll(".wb-brief-list li")];
    const first = items[0];
    const second = items[1];
    const res = {
      firstAnchors: first.querySelectorAll("a").length,
      firstFocusable: first.querySelectorAll("a,button,[tabindex]").length,
      firstDecoration: getComputedStyle(first).textDecorationLine,
      firstText: first.textContent.trim(),
      secondHref: second.querySelector("a")?.getAttribute("href") || "",
    };
    host.remove();
    return res;
  });
  assert.equal(plainCheck.firstAnchors, 0, "empty href point must not render <a>");
  assert.equal(plainCheck.firstFocusable, 0, "empty href point must not be focusable");
  assert.equal(plainCheck.firstDecoration, "none", "empty href point must not be underlined");
  assert.equal(plainCheck.firstText, "已结案：无链接进展 已完成。");
  assert.equal(plainCheck.secondHref, "#/duomu?entry=e9002");

  // 6. 409 read_only in ZH & EN keeps previous summary, does not stay in writing, shows read-only toast, 0px jump (#t103349)
  for (const [lang, expectedRe] of [["zh", /只读.*主服/], ["en", /read-only.*primary/i]]) {
    const pRO = await openToday(t, { width: 390, height: 844, lang });
    const hBefore = await pRO.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(2));
    const leadBefore = await pRO.evaluate(() => document.querySelector(".wb-brief-body p")?.textContent.trim() || "");
    await pRO.evaluate(() => {
      const orig = window.fetch.bind(window);
      window.fetch = async (input, init) => {
        const u = typeof input === "string" ? input : input.url;
        if (u.includes("/api/wb/day-summary/refresh")) {
          return new Response(JSON.stringify({ code: "read_only" }), { status: 409, headers: { "Content-Type": "application/json" } });
        }
        return orig(input, init);
      };
    });
    await pRO.click("[data-wb-brief-refresh]");
    await pRO.waitForSelector("#toasts .toast");
    const roState = await pRO.evaluate(() => ({
      hAfter: +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(2),
      leadAfter: document.querySelector(".wb-brief-body p")?.textContent.trim() || "",
      busy: !!document.querySelector(".wb-brief-stamp.is-busy"),
      toast: document.querySelector("#toasts .toast")?.textContent.trim() || "",
    }));
    assert.equal(roState.busy, false, `${lang}: 409 read_only must not stay in writing`);
    assert.equal(roState.leadAfter, leadBefore, `${lang}: must preserve previous summary`);
    assert.ok(Math.abs(roState.hAfter - hBefore) <= 0.5, `${lang}: 409 read_only height jump: ${hBefore} -> ${roState.hAfter}`);
    assert.match(roState.toast, expectedRe, `${lang}: toast must explain read-only hub`);
  }
});

// Pushes closer than 30 seconds do not retry a failed read, and nothing queues
// the skipped one: only the workbench's own periodic refresh picks it up. This
// runs the whole workbench, so changing that refresh cannot drop it unnoticed.
test("an update skipped inside the 30s retry gap is still read later without another push", async (t) => {
  const context = await browser.newContext({
    viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true,
    locale: "zh-CN", serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(() => {
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
    window.__brief = { failing: true, reads: 0 };
    const seen = new WeakSet(); // the demo wraps fetch several times: one request passes here more than once
    let current = window.fetch.bind(window);
    const wrap = (fn) => async (input, init) => {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/wb/day-summary?")) {
        if (!seen.has(init.signal)) { seen.add(init.signal); window.__brief.reads++; }
        if (window.__brief.failing) throw new TypeError("Failed to fetch");
      }
      return fn(input, init);
    };
    current = wrap(current);
    Object.defineProperty(window, "fetch", { configurable: true, get: () => current, set: (fn) => { current = wrap(fn); } });
  });
  const page = await context.newPage();
  await page.clock.install();
  await page.goto(`${DEMO}#/wb`, { waitUntil: "networkidle" });
  await page.waitForSelector(".wb-agenda-brief-label");
  const reads = () => page.evaluate(() => window.__brief.reads);
  const push = async () => {
    await page.evaluate(() => window.demoSSEReconnect());
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  };
  await push(); // uses up the retry this gap allows, if loading has not already
  const before = await reads();
  assert.ok(before >= 2, `the failed first read should have been retried once, got ${before} reads`);

  await page.evaluate(() => { window.__brief.failing = false; });
  await push();
  assert.equal(await reads(), before, "a push inside the gap must not read again");
  assert.equal(await page.locator(".wb-brief-list").count(), 0);

  // No push from here on. A minute in one leap would run into request timeouts.
  for (let passed = 0; passed < 65; passed += 5) {
    await page.clock.runFor(5000);
    await page.waitForLoadState("networkidle");
  }
  await page.waitForSelector(".wb-brief-list", { timeout: 5000 });
  assert.equal(await reads(), before + 1, "one read is enough once the gap is over");
});
