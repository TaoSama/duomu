// Standalone Headless Chromium E2E regressions for the unified top status & alert bar:
// 4-tier severity order (fatal > error > warn > info) without 4-level text pills,
// per-row mute, inline quick-snooze capsule (15m/1h/today/change + cancel),
// localStorage reload persistence, escalation auto-restore, 29px top recall strip
// with single/all restore, English localization, light/dark themes, and 3-viewport layout.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import http from "node:http";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const webRoot = new URL("../../web/", import.meta.url);
const MIME = {
  html: "text/html; charset=utf-8",
  js: "text/javascript; charset=utf-8",
  css: "text/css; charset=utf-8",
  svg: "image/svg+xml",
  png: "image/png",
  json: "application/json",
};

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function open(t, { width, height, mobile = false, lang = "zh", theme = "light", keepStorage = false }, path) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg, keep }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    if (!keep) localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  }, { th: theme, lg: lang, keep: keepStorage });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + path, { waitUntil: "networkidle" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

test("4-tier ordering, visuals without text pills, light/dark themes, and 3 viewports zero overflow", async (t) => {
  for (const vp of [
    { name: "desktop-1440-light", width: 1440, height: 900, mobile: false, theme: "light" },
    { name: "desktop-1440-dark", width: 1440, height: 900, mobile: false, theme: "dark" },
    { name: "half-960-light", width: 960, height: 900, mobile: false, theme: "light" },
    { name: "mobile-390-light", width: 390, height: 844, mobile: true, theme: "light" },
  ]) {
    const page = await open(t, vp, "?failover=active&resource-alert=all#/collie");
    await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });
    const info = await page.evaluate(() => {
      const rows = [...document.querySelectorAll("#resource-alert-bar .ta-row")];
      return {
        overflowX: document.documentElement.scrollWidth > window.innerWidth,
        sevs: rows.map((r) => r.dataset.sev),
        sources: rows.map((r) => r.dataset.alertSource),
        bgs: rows.map((r) => getComputedStyle(r).backgroundColor),
        leftBorders: rows.map((r) => parseFloat(getComputedStyle(r).borderLeftWidth) || 0),
        hasSevTag: !!document.querySelector("#resource-alert-bar .ta-sev-tag"),
        btnHeights: [...document.querySelectorAll("#resource-alert-bar .ta-acts .btn")].map((b) => Math.round(b.getBoundingClientRect().height)),
        mobileAfterHeights: [...document.querySelectorAll("#resource-alert-bar .ta-acts .btn, #resource-alert-bar .ta-acts .icon-btn")].map((b) => parseFloat(getComputedStyle(b, "::after").height) || 0),
      };
    });
    assert.equal(info.overflowX, false, `${vp.name}: zero horizontal overflow`);
    assert.deepEqual(info.sevs, ["fatal", "error", "warn", "info"], `${vp.name}: sorted fatal > error > warn > info`);
    assert.equal(info.sources[3], "failover", `${vp.name}: backup channel sits at bottom as info`);
    assert.equal(info.hasSevTag, false, `${vp.name}: no 4-level text severity pill`);
    assert.equal(info.leftBorders[0], 3, `${vp.name}: fatal keeps 3px left accent bar`);
    assert.equal(info.leftBorders[1], 0, `${vp.name}: error has no 3px left accent bar`);
    assert.equal(new Set(info.bgs).size, 4, `${vp.name}: 4 tiers have distinct background tints (${info.bgs})`);
    if (!vp.mobile) {
      assert.ok(info.btnHeights.every((h) => h === 32), `${vp.name}: desktop small buttons are 32px (${info.btnHeights})`);
    } else {
      assert.ok(info.btnHeights.every((h) => h === 30), `${vp.name}: mobile small buttons are compact 30px (${info.btnHeights})`);
      assert.ok(info.mobileAfterHeights.every((h) => h >= 43.9), `${vp.name}: mobile ::after hit height >=44px (${info.mobileAfterHeights})`);
    }
  }
});

test("per-row mute, inline snooze capsule 4 presets, reload persistence, escalation auto-restore, and 0px full-snooze header recall", async (t) => {
  const page = await open(t, { width: 1440, height: 900, keepStorage: true }, "?failover=active&resource-alert=all#/collie");
  await page.evaluate(() => localStorage.removeItem("duomu.topAlerts.snoozed.v1"));
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false);

  // 1. Per-row mute on error alert
  const errMute = page.locator('.ta-row[data-sev="error"] [data-resource-mute]');
  await errMute.click();
  await page.locator('.ta-row[data-sev="error"] [data-resource-mute][disabled]').waitFor({ state: "visible" });
  await page.locator('.ta-row[data-sev="error"] .ta-muted-badge').waitFor({ state: "visible" });

  // 2. Inline snooze capsule opens in-place (zero modal), buttons are 32px on desktop, supports cancel, and lists 4 presets
  await page.locator('.ta-row[data-sev="info"] [data-ta-snooze-open]').click();
  const capsule = page.locator('.ta-row[data-sev="info"] .ta-inline-snooze');
  await capsule.waitFor({ state: "visible" });
  const durMetrics = await capsule.locator(".ta-dur-btn").evaluateAll((els) => els.map((e) => Math.round(e.getBoundingClientRect().height)));
  assert.ok(durMetrics.every((h) => h === 32), `desktop inline snooze buttons must be 32px (${durMetrics})`);
  const presets = await capsule.locator("[data-ta-pick]").evaluateAll((els) => els.map((e) => e.dataset.taPick));
  assert.deepEqual(presets, ["15m", "1h", "today", "change"]);
  await capsule.locator("[data-ta-snooze-cancel]").click();
  await capsule.waitFor({ state: "hidden" });

  // 3. Snooze backup (info) with "change" and warn with "1h", verify header bell-off badge = 2 (no 29px strip)
  await page.locator('.ta-row[data-sev="info"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="info"] [data-ta-pick="change"]').click();
  await page.locator('.ta-row[data-sev="warn"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="warn"] [data-ta-pick="1h"]').click();
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 2);
  assert.equal(await page.locator("#resource-alert-bar .ta-snoozed-strip").count(), 0);
  await page.locator("#top-alert-recall-btn").waitFor({ state: "visible" });
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // 4. Reload persistence: both snoozed rows stay hidden across page reload
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#top-alert-recall-btn").waitFor({ state: "visible" });
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 2);
  const sevsAfterReload = await page.locator("#resource-alert-bar .ta-row").evaluateAll((els) => els.map((e) => e.dataset.sev));
  assert.deepEqual(sevsAfterReload, ["fatal", "error"]);

  // 5. Severity escalation auto-restores snoozed backup immediately (active info -> exhausted fatal)
  await page.evaluate(() => window.demoFailoverPhase("exhausted"));
  await page.locator('.ta-row[data-alert-source="failover"][data-sev="fatal"]').waitFor({ state: "visible" });
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 3);
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "1");

  // 6. Snooze every remaining row -> top bar collapses completely to 0px (hidden) and header bell-off shows 4
  for (const dur of ["15m", "today", "1h"]) {
    const opener = page.locator("#resource-alert-bar [data-ta-snooze-open]").first();
    if (!(await opener.isVisible())) break;
    await opener.click();
    await page.locator(`#resource-alert-bar [data-ta-pick="${dur}"]`).first().click();
  }
  const barState = await page.evaluate(() => {
    const bar = document.querySelector("#resource-alert-bar");
    return { hidden: bar.hidden, h: bar.getBoundingClientRect().height };
  });
  assert.equal(barState.hidden, true, "all-snoozed top alert bar is hidden");
  assert.equal(barState.h, 0, "all-snoozed top alert bar takes 0px height");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "4");

  // 7. Header recall popover restore button is 32px on desktop, restores one item, then "全部恢复" restores the rest
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop:not([hidden]) .ta-recall-row").first().waitFor({ state: "visible" });
  const recallBtnHeights = await page.locator(".ta-pop .ta-recall-row .btn.small").evaluateAll((els) => els.map((e) => Math.round(e.getBoundingClientRect().height)));
  assert.ok(recallBtnHeights.every((h) => h === 32), `desktop recall restore buttons must be 32px (${recallBtnHeights})`);
  await page.locator('.ta-pop [data-ta-act="restore"]').first().click();
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 1);
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "3");
  await page.locator("#top-alert-recall-btn").click();
  await page.locator('.ta-pop [data-ta-act="restore-all"]').click();
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 4);
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false);
});

test("English mode shows zero Chinese leakage in real-format small-model reasons, Chinese reset_hint, SSE disconnect, inline snooze, and recall sheet", async (t) => {
  const page = await open(t, { width: 390, height: 844, mobile: true, lang: "en" }, "?failover=active&resource-alert=all#/collie");
  await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });
  for (const resetHint of ["等待配额明天 09:00 重置", "12月24日 09:00", "今日 21:00", "明日 01:08"]) {
    await page.evaluate((hint) => {
      window.demoFailoverResetHint(hint);
      window.demoResourceAlerts([
        {
          id: "resource:real", dismiss_id: "resource:real", machine_id: "hub", machine: "hub", kind: "resource_critical", severity: "danger",
          summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 1.2 GiB / 32.0 GiB (3.8%)，PSI full=12.4；1m 负载 14.50 / 8 核", since: "2026-12-23T07:00:00.000Z",
        },
        {
          id: "small-model:real", dismiss_id: "small-model:real", machine_id: "hub", machine: "hub", kind: "small_model_fail", severity: "danger",
          summary: "小模型调用失败：OpenAI / gpt-4o-mini",
          reason: "连续失败 3 次（累计 5 次，15:18–15:21）；使用方：知识库整理、小模型调用；最近报错：上游返回 HTTP 429（请求限流或额度不足）；建议：到「自动化 → 接入 → 小模型」或「自动化 → 知识库 → 设置」切换模型",
          since: "2026-12-23T07:00:00.000Z",
        },
      ]);
    }, resetHint);
    await page.locator('.ta-row[data-alert-id="small-model:real"]').waitFor({ state: "visible" });
    const barAudit = await page.evaluate(() => {
      const bar = document.querySelector("#resource-alert-bar");
      const attrs = [...bar.querySelectorAll("[title], [aria-label]")].map((el) => `${el.getAttribute("title") || ""} ${el.getAttribute("aria-label") || ""}`).join(" ");
      return { text: bar.innerText, attrs };
    });
    assert.doesNotMatch(barAudit.text, /[\u4e00-\u9fff]/, `English top bar text leaked Chinese (${resetHint}): ${barAudit.text}`);
    assert.doesNotMatch(barAudit.attrs, /[\u4e00-\u9fff]/, `English top bar title/aria leaked Chinese (${resetHint}): ${barAudit.attrs}`);
  }

  await page.locator('.ta-row[data-sev="info"] [data-ta-snooze-open]').click();
  const pillAudit = await page.evaluate(() => {
    const box = document.querySelector(".ta-inline-snooze");
    const btns = [...box.querySelectorAll(".ta-dur-btn")].map((b) => {
      const r = b.getBoundingClientRect();
      return { text: b.innerText.trim() || "x", w: r.width, h: r.height };
    });
    return {
      text: box.innerText,
      btns,
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    };
  });
  assert.doesNotMatch(pillAudit.text, /[\u4e00-\u9fff]/, `English inline snooze leaked Chinese: ${pillAudit.text}`);
  assert.match(pillAudit.text, /15m[\s\S]*1h[\s\S]*Today[\s\S]*Change/);
  assert.equal(pillAudit.overflowX, false, "mobile English inline snooze zero horizontal overflow");
  for (const b of pillAudit.btns) {
    assert.ok(b.w >= 43.9 && b.h >= 43.9, `mobile inline snooze button "${b.text}" hit target must be >=44x44, got ${b.w}x${b.h}`);
  }

  await page.locator('[data-ta-pick="today"]').click();
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop.sheet:not([hidden])").waitFor({ state: "visible" });
  const recallText = await page.locator(".ta-pop.sheet").innerText();
  assert.doesNotMatch(recallText, /[\u4e00-\u9fff]/, `English recall sheet leaked Chinese: ${recallText}`);
  const overflowX = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
  assert.equal(overflowX, false, "mobile English mode zero horizontal overflow");
});

test("R1 regressions: SSE disconnect/reconnect preserves snoozes, reason-change restores 'change' snooze, open recall live-syncs, and 12 alerts keep composer in viewport", async (t) => {
  // Part A: Desktop 1440 — SSE disconnect banner, snooze survival across disconnect/reconnect, reason-only restore, open recall live-sync
  const page = await open(t, { width: 1440, height: 900, keepStorage: true }, "?failover=active&resource-alert=all#/collie");
  await page.evaluate(() => localStorage.removeItem("duomu.topAlerts.snoozed.v1"));
  await page.reload({ waitUntil: "networkidle" });
  await page.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });

  // Snooze fatal (1h) and error (change)
  await page.locator('.ta-row[data-sev="fatal"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="fatal"] [data-ta-pick="1h"]').click();
  await page.locator('.ta-row[data-sev="error"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="error"] [data-ta-pick="change"]').click();
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // Trigger real SSE disconnect -> sse:disconnected appears in unified bar; snoozed items are NOT pruned
  await page.evaluate(() => window.demoSSEDisconnect());
  await page.locator('.ta-row[data-alert-id="sse:disconnected"][data-sev="error"]').waitFor({ state: "visible" });
  await page.locator('.ta-row[data-alert-id="sse:disconnected"] [data-ta-reconnect]').waitFor({ state: "visible" });

  // Reconnect -> sse:disconnected vanishes AND both previously snoozed alerts stay hidden
  await page.evaluate(() => window.demoSSEReconnect());
  await page.locator('.ta-row[data-alert-id="sse:disconnected"]').waitFor({ state: "hidden" });
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 2, "only warn + info remain visible after SSE reconnect");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2", "both snoozes survive SSE disconnect/reconnect");

  // Empty `{}` super SSE frame must NOT prune "change" or "1h" snoozes
  await page.evaluate(() => window.demoEmptySuperFrame());
  await page.evaluate(() => window.demoSSEReconnect());
  assert.equal(await page.locator("#resource-alert-bar .ta-row").count(), 2, "empty super frame must not clear 1h or change snoozes");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // Reason-only change restores the error alert snoozed with "change" while resource:demo (same since) stays snoozed
  await page.evaluate(() => {
    window.demoResourceAlerts([
      {
        id: "resource:demo", dismiss_id: "resource:demo", machine_id: "hub", machine: "hub", kind: "resource_critical", severity: "danger",
        summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 2.1 GiB / 32.0 GiB (6.6%)", since: "2026-12-23T07:12:00.000Z",
      },
      {
        id: "small-model:gw:mini", dismiss_id: "small-model:gw:mini", machine_id: "hub", machine: "hub", kind: "small_model_fail", severity: "danger",
        summary: "小模型调用失败：gateway-a / fast-mini", reason: "连续失败 6 次（15:18–15:28）", since: "2026-12-23T07:10:00.000Z",
      },
      {
        id: "cache:hub:router", dismiss_id: "cache:hub:router", machine_id: "hub", machine: "hub", kind: "cache_low", severity: "warn",
        summary: "Router 会话提示词缓存命中率 14%，连续 20 次低于 80%", reason: "hub；建议手动检查网关或账号", since: "2026-12-23T07:07:00.000Z",
      },
    ]);
  });
  await page.locator('.ta-row[data-alert-id="small-model:gw:mini"]').waitFor({ state: "visible" });
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "1");

  // Open recall popover with 2 snoozed items, then recover 1 -> open popover live-updates from 2 to 1, then closes on 0
  await page.locator('.ta-row[data-sev="warn"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-sev="warn"] [data-ta-pick="1h"]').click();
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop:not([hidden]) .ta-recall-row").first().waitFor({ state: "visible" });
  assert.equal(await page.locator(".ta-pop .ta-recall-row").count(), 2);

  await page.evaluate(() => {
    window.demoResourceAlerts([
      {
        id: "resource:demo", dismiss_id: "resource:demo", machine_id: "hub", machine: "hub", kind: "resource_critical", severity: "danger",
        summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 2.1 GiB / 32.0 GiB (6.6%)", since: "2026-12-23T07:12:00.000Z",
      },
    ]);
  });
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "1");
  assert.equal(await page.locator(".ta-pop .ta-recall-row").count(), 1, "open recall popover live-syncs to 1 row");

  await page.evaluate(() => window.demoResourceAlerts([]));
  await page.locator(".ta-pop").waitFor({ state: "hidden" });

  // After genuine live recovery, re-triggering the same ID with a NEW since is NOT masked by old unexpired 1h snooze
  await page.evaluate(() => {
    window.demoResourceAlerts([
      {
        id: "resource:demo", dismiss_id: "resource:demo", machine_id: "hub", machine: "hub", kind: "resource_critical", severity: "danger",
        summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 2.1 GiB / 32.0 GiB (6.6%)", since: "2026-12-23T08:45:00.000Z",
      },
    ]);
  });
  await page.locator('.ta-row[data-alert-id="resource:demo"][data-sev="fatal"]').waitFor({ state: "visible" });
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false, "recovered + re-triggered alert is not masked by old 1h snooze");

  // Part B: Mobile 390x844 — 12 alerts + failover keeps composer inside viewport AND 390px inline snooze buttons >=44x44
  const mobile = await open(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?failover=active&resource-alert=all#/collie");
  await mobile.locator("#resource-alert-bar .ta-row").first().waitFor({ state: "visible" });

  // 2 regular alerts trigger zero unnecessary scrollbar
  await mobile.evaluate(() => {
    window.demoResourceAlerts([
      { id: "small-model:1", dismiss_id: "small-model:1", machine_id: "hub", machine: "hub", kind: "small_model_fail", severity: "danger", summary: "小模型调用失败：gw / mini", since: new Date().toISOString() },
    ]);
  });
  const normalScroll = await mobile.evaluate(() => {
    const bar = document.querySelector("#resource-alert-bar");
    return { sh: bar.scrollHeight, ch: bar.clientHeight };
  });
  assert.ok(normalScroll.sh <= normalScroll.ch + 1, `2 regular rows should not scroll (${normalScroll.sh} vs ${normalScroll.ch})`);

  // Inject 12 alerts + active failover -> bar caps height & scrolls internally, composer stays fully in viewport
  await mobile.evaluate(() => {
    const many = Array.from({ length: 12 }, (_, idx) => ({
      id: `bulk:${idx}`, dismiss_id: `bulk:${idx}`, machine_id: `node-${idx}`, machine: `node-${idx}`,
      kind: idx === 0 ? "resource_critical" : idx < 6 ? "small_model_fail" : "cache_low",
      severity: idx < 6 ? "danger" : "warn",
      summary: idx === 0 ? `node-${idx} 资源危险（已暂停新派活）` : idx < 6 ? `小模型调用失败：gw-${idx} / mini` : `Router 会话提示词缓存命中率 15%，连续 20 次低于 80%`,
      since: new Date().toISOString(),
    }));
    window.demoResourceAlerts(many);
  });
  const floodMetrics = await mobile.evaluate(() => {
    const bar = document.querySelector("#resource-alert-bar");
    const composer = document.querySelector("#v-duomu .composer-editor, #v-duomu form");
    const br = bar.getBoundingClientRect();
    const cr = composer.getBoundingClientRect();
    return {
      barH: br.height,
      scrolls: bar.scrollHeight > bar.clientHeight,
      composerTop: cr.top,
      composerBottom: cr.bottom,
      vh: window.innerHeight,
      overflowX: document.documentElement.scrollWidth > window.innerWidth,
    };
  });
  assert.equal(floodMetrics.overflowX, false, "mobile 12-alert stack zero horizontal overflow");
  assert.equal(floodMetrics.scrolls, true, "mobile 12-alert stack scrolls internally");
  assert.ok(floodMetrics.barH <= 370, `mobile alert stack height capped (${floodMetrics.barH}px)`);
  assert.ok(floodMetrics.composerTop < floodMetrics.vh && floodMetrics.composerBottom <= floodMetrics.vh + 1,
    `mobile composer must stay in viewport (top=${floodMetrics.composerTop}, bottom=${floodMetrics.composerBottom}, vh=${floodMetrics.vh})`);

  // 390px Chinese inline snooze capsule buttons (including 1h and cancel x) are all >=44x44
  await mobile.locator('#resource-alert-bar [data-ta-snooze-open]').first().click();
  const zhCapsules = await mobile.locator(".ta-inline-snooze .ta-dur-btn").evaluateAll((els) =>
    els.map((e) => {
      const r = e.getBoundingClientRect();
      return { text: e.innerText.trim() || "x", w: r.width, h: r.height };
    })
  );
  assert.equal(zhCapsules.length, 5);
  for (const b of zhCapsules) {
    assert.ok(b.w >= 43.9 && b.h >= 43.9, `mobile zh inline snooze "${b.text}" must be >=44x44, got ${b.w}x${b.h}`);
  }
});

test("R3 regressions (native SSE): truncated & bare {} frames keep 1h/change snoozes and recall button, authoritative recovery unmasks new since, and Go retry-suffix hints stay Chinese-free in EN", async (t) => {
  const sseClients = new Set();
  const stubAPI = {
    "/api/session": '{"ok":true}',
    "/api/state": '{"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}',
    "/api/super": '{"router":{"status":"asleep","fallback":null},"entries":[],"workers":[],"pending":[],"pinned":[],"resource_alerts":[],"queued":0,"settings":{},"sources":{},"timers":[]}',
    "/api/super/settings": '{"policies":[],"settings":{}}',
    "/api/super/aliases": '{"machines":[]}',
    "/api/super/tasks": '{"tasks":[],"version":"0"}',
    "/api/models": '{"models":[],"efforts":[]}',
    "/api/ext": '{"extensions":[]}',
    "/api/external": '{"sessions":[]}',
    "/api/hubs": '{"hubs":[]}',
  };
  const server = http.createServer(async (req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    if (u.pathname === "/sw.js") {
      res.writeHead(200, { "Content-Type": MIME.js });
      res.end("self.addEventListener('install',()=>self.skipWaiting());");
      return;
    }
    if (u.pathname === "/api/events") {
      res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" });
      res.write('event: state\ndata: {"ok":true,"agents":[],"shells":[],"machines":[{"id":"hub","name":"hub","local":true,"online":true}]}\n\n');
      sseClients.add(res);
      req.on("close", () => sseClients.delete(res));
      return;
    }
    if (stubAPI[u.pathname]) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end(stubAPI[u.pathname]);
      return;
    }
    if (u.pathname.startsWith("/api/")) {
      res.writeHead(200, { "Content-Type": MIME.json });
      res.end("{}");
      return;
    }
    const rel = u.pathname === "/" ? "index.html" : u.pathname.replace(/^\/+/, "");
    try {
      const data = await readFile(new URL(rel, webRoot));
      res.writeHead(200, { "Content-Type": MIME[rel.split(".").pop()] || "application/octet-stream" });
      res.end(data);
    } catch {
      res.writeHead(404);
      res.end("not found");
    }
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  t.after(async () => {
    for (const c of sseClients) c.end();
    await new Promise((r) => server.close(r));
  });
  const origin = `http://127.0.0.1:${server.address().port}`;
  const emitSuper = (payload) => {
    const frame = `event: super\ndata: ${JSON.stringify(payload)}\n\n`;
    for (const c of sseClients) c.write(frame);
  };

  const context = await browser.newContext({
    viewport: { width: 1280, height: 860 },
    deviceScaleFactor: 2,
    locale: "en-US",
    colorScheme: "light",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", "light");
    localStorage.setItem("duomu.lang", JSON.stringify("en"));
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(`${origin}/#/collie`, { waitUntil: "domcontentloaded" });
  t.after(() => assert.deepEqual(errors, [], "native SSE page errors"));

  // Wait for native EventSource to connect
  const waitDeadline = Date.now() + 5000;
  while (sseClients.size === 0 && Date.now() < waitDeadline) {
    await new Promise((r) => setTimeout(r, 25));
  }
  assert.ok(sseClients.size >= 1, "native EventSource connected");

  const mkAlerts = (since = "2026-12-23T07:00:00.000Z") => [
    {
      id: "resource:live1", dismiss_id: "resource:live1", machine_id: "hub", machine: "hub", kind: "resource_critical", severity: "danger",
      summary: "hub 资源危险（已暂停新派活）", reason: "可用内存 1.2 GiB / 32.0 GiB (3.8%)", since,
    },
    {
      id: "sm:live1", dismiss_id: "sm:live1", machine_id: "hub", machine: "hub", kind: "small_model_fail", severity: "danger",
      summary: "小模型调用失败：gw / mini", reason: "连续失败 3 次（15:18–15:21）；最近报错：上游返回 HTTP 502（上游网关异常）", since,
    },
  ];
  const mkFallback = (resetHint) => ({
    phase: "active", switch_gen: 1,
    primary: { kind: "claude", alias: "ccl5" },
    current: { kind: "agy", alias: "agyn" },
    current_slot_id: "fb_1", current_slot_number: 1,
    primary_cooldown_end: new Date(Date.now() + 3600_000).toISOString(),
    reset_hint: resetHint,
  });

  // 1) Verify Go `可于 ... 后重试` / `... 后重试` reset_hint templates have zero Chinese in EN text, title, aria-label, and recall popover
  for (const hint of [
    "可于 today 23:50 后重试",
    "today 23:50 后重试",
    "03:02 UTC 后重试",
    "可于 12月24日 09:00 后重试",
    "今日 23:50 后重试",
    "明日 01:08 后重试",
    "11:02 UTC (in 3h15m) 后重试。",
  ]) {
    emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: mkAlerts(), router: { status: "idle", fallback: mkFallback(hint) } });
    await page.locator('.ta-row[data-alert-id="router:failover"]').waitFor({ state: "visible" });
    await page.waitForFunction(() => {
      const main = document.querySelector('.ta-row[data-alert-id="router:failover"] .ta-main');
      return main && (main.getAttribute("title") || "").includes("Primary reset hint:");
    });
    const audit = await page.evaluate(() => {
      const bar = document.querySelector("#resource-alert-bar");
      const attrs = [...bar.querySelectorAll("[title], [aria-label]")].map((el) => `${el.getAttribute("title") || ""} ${el.getAttribute("aria-label") || ""}`).join(" ");
      return { text: bar.innerText, attrs };
    });
    assert.doesNotMatch(audit.text, /[\u4e00-\u9fff]/, `EN native SSE text leaked Chinese (${hint}): ${audit.text}`);
    assert.doesNotMatch(audit.attrs, /[\u4e00-\u9fff]/, `EN native SSE title/aria leaked Chinese (${hint}): ${audit.attrs}`);
  }

  // 2) Snooze fatal (1h) and error (change) -> recall button shows 2
  await page.locator('.ta-row[data-alert-id="resource:live1"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-alert-id="resource:live1"] [data-ta-pick="1h"]').click();
  await page.locator('.ta-row[data-alert-id="sm:live1"] [data-ta-snooze-open]').click();
  await page.locator('.ta-row[data-alert-id="sm:live1"] [data-ta-pick="change"]').click();
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // 3) Send truncated super frame `{pending:[], router:{status:"working"}}` -> both snoozes & recall button survive
  emitSuper({ pending: [], router: { status: "working" } });
  await page.waitForTimeout(80);
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), true, "truncated frame keeps recall button visible");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");
  assert.equal(await page.locator('.ta-row[data-alert-id="router:failover"]').isVisible(), true, "truncated frame preserves active failover banner");
  assert.equal(await page.locator('.ta-row[data-alert-id="resource:live1"]').count(), 0);
  assert.equal(await page.locator('.ta-row[data-alert-id="sm:live1"]').count(), 0);

  // 4) Send bare `{}` super frame -> both snoozes & recall button STILL survive
  emitSuper({});
  await page.waitForTimeout(80);
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), true, "bare {} frame keeps recall button visible");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");
  assert.equal(await page.locator('.ta-row[data-alert-id="router:failover"]').isVisible(), true);

  // 5) Replay original alerts -> neither 1h nor change snoozed alert pops up early
  emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: mkAlerts(), router: { status: "idle", fallback: mkFallback("可于 today 23:50 后重试") } });
  await page.waitForTimeout(80);
  assert.equal(await page.locator('.ta-row[data-alert-id="resource:live1"]').count(), 0, "1h snooze stays hidden on replay");
  assert.equal(await page.locator('.ta-row[data-alert-id="sm:live1"]').count(), 0, "change snooze stays hidden on replay");
  assert.equal((await page.locator("#top-alert-recall-btn .ta-recall-badge").innerText()).trim(), "2");

  // Open recall popover and verify zero Chinese in EN
  await page.locator("#top-alert-recall-btn").click();
  await page.locator(".ta-pop:not([hidden]) .ta-recall-row").first().waitFor({ state: "visible" });
  const popText = await page.locator(".ta-pop").innerText();
  assert.doesNotMatch(popText, /[\u4e00-\u9fff]/, `EN recall popover leaked Chinese: ${popText}`);

  // 6) Authoritative recovery frame clears snoozes, then new since alert pops up immediately
  emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: [], router: { status: "idle", fallback: { phase: "" } } });
  await page.locator("#top-alert-recall-btn").waitFor({ state: "hidden" });
  await page.locator("#resource-alert-bar").waitFor({ state: "hidden" });

  emitSuper({ entries: [], workers: [], pending: [], pinned: [], resource_alerts: [mkAlerts("2026-12-23T09:00:00.000Z")[0]], router: { status: "idle", fallback: { phase: "" } } });
  await page.locator('.ta-row[data-alert-id="resource:live1"][data-sev="fatal"]').waitFor({ state: "visible" });
  assert.equal(await page.locator("#top-alert-recall-btn").isVisible(), false);
});
