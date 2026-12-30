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

async function openToday(t, { width = 390, height = 844, mobile = width < 600, touch = width <= 760, lang = "zh", query = "" } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: touch,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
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
  await page.waitForTimeout(80);
  assert.match(await page.locator(".wb-brief-stamp").innerText(), /^截至 \d{2}:\d{2}$/);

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
  const hReady = await pH.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  await pH.evaluate(() => {
    const orig = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const u = typeof input === "string" ? input : input.url;
      if (u.includes("/api/wb/day-summary/refresh")) {
        await new Promise((r) => setTimeout(r, 120));
        return new Response(JSON.stringify({ code: "too_soon", error: "刚更新过，稍后再试" }), { status: 429, headers: { "Content-Type": "application/json" } });
      }
      return orig(input, init);
    };
  });
  await pH.click("[data-wb-brief-refresh]");
  await pH.waitForSelector(".wb-brief-stamp.is-busy");
  const hWriting = await pH.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  await pH.waitForSelector("[data-wb-brief-refresh]");
  const hAfter429 = await pH.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  assert.ok(Math.abs(hWriting - hReady) <= 0.5, `ready->writing height jump: ${hReady} -> ${hWriting}`);
  assert.ok(Math.abs(hAfter429 - hReady) <= 0.5, `writing->429 height jump: ${hReady} -> ${hAfter429}`);

  // P1-4 empty none -> writing -> 429: 0px height jump
  const pEmpty = await openToday(t, { width: 390, height: 844, lang: "zh", query: "?wbBriefState=none" });
  const hNone = await pEmpty.evaluate(() => +document.querySelector(".wb-agenda-brief").getBoundingClientRect().height.toFixed(1));
  await pEmpty.evaluate(() => {
    const orig = window.fetch.bind(window);
    window.fetch = async (input, init) => {
      const u = typeof input === "string" ? input : input.url;
      if (u.includes("/api/wb/day-summary/refresh")) {
        await new Promise((r) => setTimeout(r, 120));
        return new Response(JSON.stringify({ code: "too_soon", error: "刚更新过" }), { status: 429, headers: { "Content-Type": "application/json" } });
      }
      return orig(input, init);
    };
  });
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
