// Real browser coverage for the whole-library machine control on the generated demo.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

test("knowledge base computer selection and migration fit desktop and mobile", { skip: !playwrightPath, timeout: 60000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    for (const size of [{ width: 1440, height: 900 }, { width: 390, height: 844, mobile: true }]) {
      const { context, page } = await openDemoPage(browser, { hash: "#/auto/kb/settings", ...size });
      const errors = [];
      page.on("pageerror", (err) => errors.push(err.message));
      try {
        const general = page.locator("#kb-sets-general");
        const select = general.locator("#kb-machine");
        const picker = general.getByRole("button", { name: "运行机器 hub", exact: true });
        const move = general.getByRole("button", { name: "迁移知识库", exact: true });
        await picker.waitFor({ state: "visible" });
        const bottomGap = await page.locator(".kb-set-actions").evaluate(async (bar) => {
          const scroller = bar.closest(".auto-body");
          const rules = bar.parentElement.getBoundingClientRect();
          const viewport = scroller.getBoundingClientRect();
          scroller.scrollTop += rules.top - viewport.top;
          await new Promise(requestAnimationFrame);
          const gap = scroller.getBoundingClientRect().bottom - bar.getBoundingClientRect().bottom;
          scroller.scrollTop = 0;
          return gap;
        });
        assert.ok(Math.abs(bottomGap) <= 1, `the sticky action bar reaches the scroll viewport's bottom (gap: ${bottomGap}px)`);
        assert.equal(await select.inputValue(), "");
        assert.equal(await move.isDisabled(), true);
        assert.equal(await page.locator("#kb-model-card #kb-machine").count(), 0);
        for (const control of [picker, move]) {
          const metrics = await control.evaluate((el) => {
            const r = el.getBoundingClientRect();
            const cs = getComputedStyle(el);
            const ps = getComputedStyle(el, "::after");
            const hitH = ps.content && ps.content !== "none"
              ? r.height - (parseFloat(cs.borderTopWidth) || 0) - (parseFloat(cs.borderBottomWidth) || 0) - (parseFloat(ps.top) || 0) - (parseFloat(ps.bottom) || 0)
              : r.height;
            return { h: Math.round(r.height), hitH: Math.round(hitH) };
          });
          assert.equal(metrics.h, 32);
          if (size.mobile) assert.ok(metrics.hitH >= 44, `mobile transparent hit area >=44px (got ${metrics.hitH})`);
        }

        await picker.click();
        await page.getByRole("option", { name: /mac-mini/ }).click();
        assert.equal(await select.inputValue(), "mini");
        assert.equal(await general.locator("#kb-placement-status").textContent(), "当前运行在 hub");
        await move.click();
        await general.locator("#kb-placement-status").waitFor({ state: "hidden" });
        assert.equal(await select.inputValue(), "mini");
        assert.equal(await move.isDisabled(), true);
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), size.width);

        await page.evaluate(() => { location.hash = "#/auto/kb"; });
        await page.waitForSelector("#kb-shell");
        await page.evaluate(() => {
          duomuApp.register(function* (shared) {
            yield;
            shared.sup.kb = false;
            shared.sup.kb_status = "offline";
            shared.applyKB();
          });
          duomuApp.start();
        });
        const offline = page.locator(".kb-empty[role=status]");
        await offline.waitFor({ state: "visible" });
        assert.match(await offline.textContent(), /知识库所在电脑离线/);
        const unavailableSettings = offline.getByRole("button", { name: "设置", exact: true });
        if (size.mobile) await assertTappable(unavailableSettings, "settings");
        else assert.equal((await unavailableSettings.boundingBox()).height, 32);
        await unavailableSettings.click();
        await general.waitFor({ state: "visible" });
        assert.equal(new URL(page.url()).hash, "#/auto/hooks/ext/kb");
        assert.deepEqual(errors, []);
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
});
