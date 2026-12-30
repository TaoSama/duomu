import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function openSmallModel(t, { width, height = 844, mobile = width <= 760, lang = "zh", theme = "light" }) {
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
  await context.addInitScript(({ th, lg }) => {
    if (sessionStorage.getItem("__sm_fb_seeded__")) return;
    sessionStorage.setItem("__sm_fb_seeded__", "1");
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.removeItem("duomu.text");
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(demo + "#/auto/hooks/ext/small-model", { waitUntil: "networkidle" });
  await page.locator("#sm-failover-settings .fb-row").first().waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  return page;
}

async function auditLayout(page, { mobile, label }) {
  const info = await page.evaluate(({ isMobile }) => {
    const sec = document.querySelector("#sm-failover-settings");
    const overflowX = Math.max(0, document.documentElement.scrollWidth - window.innerWidth);
    const secR = sec.getBoundingClientRect();
    const listR = sec.querySelector(".fb-list").getBoundingClientRect();
    const title = sec.querySelector(".fb-head .check span")?.textContent.trim() || "";

    const controlHeights = [...sec.querySelectorAll(".pick, .fb-head-actions .btn.small, .fb-ops .icon-btn")]
      .filter((el) => el.offsetParent !== null)
      .map((el) => ({ cls: el.className, h: el.getBoundingClientRect().height }));

    const rows = [...sec.querySelectorAll(".fb-row")].map((row) => {
      const rr = row.getBoundingClientRect();
      const cells = [...row.querySelectorAll(".fb-cell")].map((cell) => {
        const pick = cell.querySelector(".pick");
        const pr = pick.getBoundingClientRect();
        return {
          field: cell.querySelector("select")?.dataset.smFbField || "",
          l: pr.left, r: pr.right, t: pr.top, b: pr.bottom, w: pr.width, h: pr.height,
        };
      });
      const overlaps = [];
      for (let i = 0; i < cells.length; i++) {
        for (let j = i + 1; j < cells.length; j++) {
          const a = cells[i], b = cells[j];
          const ox = Math.min(a.r, b.r) - Math.max(a.l, b.l);
          const oy = Math.min(a.b, b.b) - Math.max(a.t, b.t);
          if (ox > 0.5 && oy > 0.5) overlaps.push({ a: a.field, b: b.field, ox, oy });
        }
      }
      return { w: rr.width, rightClip: rr.right - listR.right, cells, overlaps };
    });

    const policyRows = [...sec.querySelectorAll(".fb-policy .set-row-field")].map((f) => {
      const key = f.querySelector(".set-row-key");
      const pick = f.querySelector(".pick");
      const kr = key.getBoundingClientRect();
      const pr = pick.getBoundingClientRect();
      return {
        keyText: key.textContent.trim(),
        keyLines: Math.round(kr.height / (parseFloat(getComputedStyle(key).lineHeight) || 18)),
        pickH: pr.height,
        sameLine: Math.abs(kr.top - pr.top) < 20,
        rightClip: pr.right - secR.right,
      };
    });

    return { overflowX, title, controlHeights, rows, policyRows, isMobile };
  }, { isMobile: mobile });

  assert.equal(info.overflowX, 0, `${label}: horizontal overflow ${info.overflowX}px`);
  for (const ctl of info.controlHeights) {
    assert.ok(Math.abs(ctl.h - 32) <= 1.2, `${label}: control (${ctl.cls}) height=${ctl.h}px, want ~32px`);
  }
  for (const row of info.rows) {
    assert.ok(row.rightClip <= 1.5, `${label}: row right clip ${row.rightClip}px`);
    assert.deepEqual(row.overlaps, [], `${label}: cell overlaps`);
    assert.equal(row.cells.length, 2, `${label}: expected provider + model pickers`);
    for (const c of row.cells) {
      assert.ok(c.w >= 90, `${label}: picker ${c.field} too narrow (${c.w}px)`);
    }
  }
  for (const pr of info.policyRows) {
    assert.ok(pr.keyLines <= 1, `${label}: policy label "${pr.keyText}" wrapped to ${pr.keyLines} lines`);
    assert.ok(pr.rightClip <= 1.5, `${label}: policy picker clipped ${pr.rightClip}px`);
  }
  return info;
}

for (const lang of ["zh", "en"]) {
  for (const [width, height] of [[1440, 900], [768, 900], [390, 844], [360, 780]]) {
    test(`small-model fallback card layout & picker (${lang} @ ${width}px)`, async (t) => {
      const mobile = width <= 760;
      const page = await openSmallModel(t, { width, height, mobile, lang });
      const info = await auditLayout(page, { mobile, label: `${lang}@${width}` });
      assert.equal(info.title, lang === "en" ? "Fallback channels" : "备用通道");

      // Open provider picker via app-pickers.js (.pick -> #pick-pop).
      const firstProvPick = page.locator('#sm-failover-settings .fb-row [data-sm-fb-field="provider_id"] + .pick').first();
      await firstProvPick.scrollIntoViewIfNeeded();
      await page.waitForTimeout(50);
      await firstProvPick.click();
      const pop = page.locator("#pick-pop");
      await pop.waitFor({ state: "visible" });
      const popInfo = await pop.evaluate((el) => ({
        isSheet: el.classList.contains("sheet"),
        hasDot: !!el.querySelector(".dot"),
        hasSub: !!el.querySelector("small"),
        optCount: el.querySelectorAll(".po").length,
      }));
      assert.equal(popInfo.isSheet, mobile, `${lang}@${width}: mobile picker must open as bottom sheet`);
      assert.equal(popInfo.hasDot, true, `${lang}@${width}: provider picker options must carry status dot`);
      assert.equal(popInfo.hasSub, true, `${lang}@${width}: provider picker options must carry protocol subtitle`);
      assert.ok(popInfo.optCount >= 2);
      await page.keyboard.press("Escape");
      await pop.waitFor({ state: "hidden" });
    });
  }
}

test("small-model fallback interactive flows: reorder, probe, add, remove", async (t) => {
  const page = await openSmallModel(t, { width: 1440, height: 900, mobile: false, lang: "zh" });

  // Initial 2 demo slots: #1 备用推理网关 / claude-haiku-fast, #2 轻量网关 / gpt-fast-nano.
  const rows = page.locator("#sm-failover-settings .fb-row");
  assert.equal(await rows.count(), 2);

  // Move row #2 up -> becomes #1.
  await rows.nth(1).locator('[data-sm-fb-action="up"]').click();
  await page.waitForTimeout(100);
  const firstModelAfterUp = await rows.nth(0).locator('[data-sm-fb-field="model"] + .pick').textContent();
  assert.match(firstModelAfterUp, /gpt-fast-nano/);

  // Probe all slots -> healthy pills.
  await page.locator('#sm-failover-settings [data-sm-fb-action="check"]').click();
  await page.locator("#sm-failover-settings .fb-status .pill.ok").first().waitFor({ state: "visible" });

  // Add 3rd slot -> add button becomes disabled (MAX=3).
  await page.locator('#sm-failover-settings [data-sm-fb-action="add"]').click();
  await page.waitForTimeout(100);
  assert.equal(await rows.count(), 3);
  assert.equal(await page.locator('#sm-failover-settings [data-sm-fb-action="add"]').isDisabled(), true);

  // Remove 3rd slot via confirm dialog.
  await rows.nth(2).locator('[data-sm-fb-action="remove"]').click();
  await page.locator("#ask-ok").click();
  await page.waitForTimeout(100);
  assert.equal(await rows.count(), 2);
  assert.equal(await page.locator('#sm-failover-settings [data-sm-fb-action="add"]').isDisabled(), false);
});

test("small-model fallback active takeover bar, quiet top note, probe-primary restore, and 409 conflict refresh", async (t) => {
  const page = await openSmallModel(t, { width: 1440, height: 900, mobile: false, lang: "zh" });

  // Verify HTTP 409 conflict handling in the real UI path: another tab bumps version behind our back,
  // then a UI toggle hits 409, shows the conflict toast, and refreshes to the server's latest policy.
  await page.evaluate(async () => {
    const res = await fetch("/api/ext/small-model/failover");
    const data = await res.json();
    const serverNext = { ...data.failover.policy, base_cooldown_minutes: 30 };
    await fetch("/api/ext/small-model/failover", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ policy: serverNext }),
    });
  });
  // Now toggle enabled in the stale UI -> triggers 409 -> refreshes backoff to 30m and keeps enabled=true.
  await page.locator('#sm-failover-settings [data-sm-fb-enabled]').click();
  await page.waitForTimeout(150);
  const afterConflict = await page.evaluate(() => ({
    enabled: document.querySelector('#sm-failover-settings [data-sm-fb-enabled]')?.checked,
    backoff: document.querySelector('#sm-failover-settings [data-sm-fb-backoff]')?.value,
    toast: document.querySelector("#toasts")?.textContent || "",
  }));
  assert.equal(afterConflict.enabled, true, "409 must revert stale UI toggle to server policy");
  assert.equal(afterConflict.backoff, "30", "409 must refresh UI to latest server backoff");
  assert.match(afterConflict.toast, /其他设备更新|updated on another device/);

  // Wrap demo.js's window.fetch to return an active takeover on the next probe response,
  // then click 「检测」 to hydrate active_takeovers, verify .fb-cooldown + quiet top note,
  // and click 「提前试探」 to restore primary and clear both indicators.
  await page.evaluate(() => {
    const origFetch = window.fetch.bind(window);
    let restored = false;
    window.fetch = async (input, init) => {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/ext/small-model/failover/probe-primary")) {
        restored = true;
      }
      const res = await origFetch(input, init);
      if (!restored && url.includes("/api/ext/small-model/failover/probe") && !url.includes("probe-primary")) {
        const data = await res.json();
        if (data?.failover) {
          data.failover.active_takeovers = [{
            primary_provider_id: "sm_demo_fast",
            primary_provider_name: "轻量网关",
            primary_model: "gpt-luna-mini",
            backup_provider_id: "sm_demo_alt",
            backup_provider_name: "备用推理网关",
            backup_model: "claude-haiku-fast",
            slot_id: "fb_demo_1",
            slot_number: 1,
            cooldown_end: new Date(Date.now() + 18 * 60e3).toISOString(),
            auto_restore: true,
          }];
          if (Array.isArray(data.failover.slots) && data.failover.slots[0]) {
            data.failover.slots[0].status = "active";
          }
        }
        return new Response(JSON.stringify(data), { status: res.status, headers: { "Content-Type": "application/json" } });
      }
      return res;
    };
  });
  await page.locator('#sm-failover-settings [data-sm-fb-action="check"]').click();
  await page.locator("#sm-failover-settings .fb-cooldown").waitFor({ state: "visible" });

  const takeoverState = await page.evaluate(() => ({
    cooldownText: document.querySelector("#sm-failover-settings .fb-bar-text")?.textContent?.trim() || "",
    topNote: document.querySelector(".sm-ext-takeover-note")?.textContent?.trim() || "",
    activePill: document.querySelector("#sm-failover-settings .fb-row .pill.ok")?.textContent?.trim() || "",
    overflowX: Math.max(0, document.documentElement.scrollWidth - window.innerWidth),
  }));
  assert.match(takeoverState.cooldownText, /gpt-luna-mini/);
  assert.match(takeoverState.cooldownText, /claude-haiku-fast/);
  assert.match(takeoverState.topNote, /备用 #1/);
  assert.equal(takeoverState.activePill, "接管中");
  assert.equal(takeoverState.overflowX, 0);

  // Click 「提前试探」 -> restores primary, clears .fb-cooldown and .sm-ext-takeover-note.
  await page.locator("#sm-failover-settings [data-sm-fb-probe-primary]").click();
  await page.locator("#sm-failover-settings .fb-cooldown").waitFor({ state: "detached" });
  const topNoteAfter = await page.locator(".sm-ext-takeover-note").count();
  assert.equal(topNoteAfter, 0, "quiet top note must disappear after primary restore");
});
