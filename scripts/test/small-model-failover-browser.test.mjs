import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

const demo = "http://collie-test.local/";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Two takeovers and long names, the fullest the card gets.
const FULL = `
  const name = "A provider with an unusually long name <b>&\\"quoted\\"</b>";
  demoSmallModelProviders[0].name = name;
  demoSmallModelProviders[1].name = name + " 2";
  demoSmallModelFailover.takeovers = ["active", "primary_ready"].map((phase, i) => ({
    primary_provider_id: "sm_demo_fast", primary_provider_name: name, primary_model: "gpt-luna-mini-with-a-long-model-name-" + i,
    slot_id: "fb_demo_1", slot_number: 1, backup_provider_id: "sm_demo_alt", backup_provider_name: name + " 2", backup_model: "claude-haiku-fast",
    phase, cooldown_end: new Date(Date.now() + 18 * 60e3).toISOString(),
  }));`;

async function openSmallModel(t, { width, height = 844, mobile = width <= 760, lang = "zh", theme = "light", setup = "", patchDemo = null }) {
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
  await installDemoRoute(context, { separateScripts: !!(setup || patchDemo) });
  if (setup || patchDemo) {
    await context.route("**/demo.js", (route) => {
      let body = readFileSync(path.join(demoDir, "demo.js"), "utf8");
      if (setup) body = body.replace(/^  let demoUsageFocus/m, (line) => setup + "\n" + line);
      if (patchDemo) body = patchDemo(body);
      return route.fulfill({ contentType: "application/javascript", body });
    });
  }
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

async function auditLayout(page, label) {
  const info = await page.evaluate(() => {
    const sec = document.querySelector("#sm-failover-settings");
    const overflowX = Math.max(0, document.documentElement.scrollWidth - window.innerWidth);
    const secR = sec.getBoundingClientRect();
    const listR = sec.querySelector(".fb-list").getBoundingClientRect();
    const title = sec.querySelector(".fb-head .check span")?.textContent.trim() || "";

    const controlHeights = [...sec.querySelectorAll(".pick, .fb-head-actions .btn.small, .fb-bar-actions .btn.small, .fb-bar-actions .icon-btn, .fb-ops .icon-btn")]
      .filter((el) => el.offsetParent !== null)
      .map((el) => ({ cls: el.className, h: el.getBoundingClientRect().height }));

    const rows = [...sec.querySelectorAll(".fb-row")].map((row) => {
      const rr = row.getBoundingClientRect();
      const cells = [...row.querySelectorAll(".fb-cell")].map((cell) => {
        const pick = cell.querySelector(".pick");
        const pr = pick.getBoundingClientRect();
        return {
          field: cell.querySelector("select")?.dataset.smFbField || "",
          l: pr.left, r: pr.right, t: pr.top, b: pr.bottom, w: pr.width,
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
      return { rightClip: rr.right - listR.right, cells, overlaps };
    });

    const policyRows = [...sec.querySelectorAll(".fb-policy .set-row-field")].map((f) => {
      const key = f.querySelector(".set-row-key");
      const pick = f.querySelector(".pick");
      const kr = key.getBoundingClientRect();
      const pr = pick.getBoundingClientRect();
      return {
        keyText: key.textContent.trim(),
        keyLines: Math.round(kr.height / (parseFloat(getComputedStyle(key).lineHeight) || 18)),
        rightClip: pr.right - secR.right,
      };
    });

    return { overflowX, title, controlHeights, rows, policyRows };
  });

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
      const full = await openSmallModel(t, { width, height, mobile, lang, setup: FULL });
      await auditLayout(full, `full ${lang}@${width}`);
      const bars = full.locator("#sm-failover-settings .fb-cooldown:visible");
      assert.equal(await bars.count(), 2);
      const close = bars.first().getByRole("button", { name: lang === "en" ? "Dismiss notice" : "关闭提示" });
      await close.click();
      assert.equal(await bars.count(), 1);
      assert.equal(await bars.locator("[data-sm-fb-primary]").count(), 1);
      const page = await openSmallModel(t, { width, height, mobile, lang });
      const info = await auditLayout(page, `${lang}@${width}`);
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

for (const [width, height] of [[1440, 900], [768, 900], [390, 844]]) {
  test(`small-model truncation connection-test hint follows UI language switch (${width}px)`, async (t) => {
    const mobile = width <= 760;
    const truncErr = "生成未完成（达到长度上限被截断），请重试或缩短输入后继续";
    const page = await openSmallModel(t, {
      width,
      height,
      mobile,
      lang: "zh",
      patchDemo: (body) => body.replace(
        'return json({ ok: true, latency_ms: 164, reply: "OK", model: body.model || "gpt-luna-mini", protocol: body.protocol || "openai_chat" });',
        `return json({ ok: false, latency_ms: 164, error: ${JSON.stringify(truncErr)}, model: body.model || "gpt-luna-mini", protocol: body.protocol || "openai_chat" });`,
      ),
    });

    const testBtn = page.locator("[data-sm-test]");
    await testBtn.scrollIntoViewIfNeeded();
    await testBtn.click();

    const status = page.locator(".mt-test-status.bad");
    await status.waitFor({ state: "visible" });
    assert.equal((await status.textContent()).trim(), `连通失败：${truncErr}`);

    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForFunction(() => {
      const el = document.querySelector(".mt-test-status.bad");
      return el && el.textContent.includes("Connection failed:");
    });
    const enText = (await status.textContent()).trim();
    assert.equal(enText, "Connection failed: Response cut off at output token limit — try again or shorten the input");
    assert.equal(/[\u4e00-\u9fff]/.test(enText), false, `English hint must not keep Chinese text: ${enText}`);
    const overflowX = await page.evaluate(() => Math.max(0, document.documentElement.scrollWidth - window.innerWidth));
    assert.equal(overflowX, 0, `width=${width}: horizontal overflow after language switch`);

    await page.evaluate(() => globalThis.DuomuI18n.setLang("zh"));
    await page.waitForFunction(() => {
      const el = document.querySelector(".mt-test-status.bad");
      return el && el.textContent.includes("连通失败：");
    });
    assert.equal((await status.textContent()).trim(), `连通失败：${truncErr}`);
  });
}
