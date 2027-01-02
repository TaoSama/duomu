// Real browser coverage for the Plan A colleague-search settings card and sheets.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

test("colleague search summary card and editor sheets work across phone, foldable, desktop, EN and dark", { skip: !playwrightPath, timeout: 90000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    const viewports = [
      { name: "desktop-1440", width: 1440, height: 900, mobile: false },
      { name: "foldable-710", width: 710, height: 844, mobile: true },
      { name: "phone-390", width: 390, height: 844, mobile: true },
    ];
    for (const vp of viewports) {
      const { context, page } = await openDemoPage(browser, { hash: "#/auto/hooks/ext/kb", width: vp.width, height: vp.height, mobile: vp.mobile });
      const errors = [];
      page.on("pageerror", (err) => errors.push(err.message));
      try {
        const card = page.locator("#kb-group-card");
        await card.waitFor({ state: "visible" });
        await page.locator("#kb-group-open-depts").waitFor({ state: "visible" });

        // Neighboring KB settings cards remain untouched.
        assert.equal(await page.locator("#kb-sets-general").isVisible(), true);
        assert.equal(await page.locator("#kb-model-card").isVisible(), true);
        assert.equal(await page.locator("#kb-rules-mount").count(), 1);

        // Switch defaults off and card fits without horizontal overflow.
        const sw = page.locator("#kb-group-enabled");
        assert.equal(await sw.getAttribute("aria-checked"), "false");
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), vp.width, `${vp.name}: no page overflow`);

        // Compact phone height check + visible control height check.
        const inspectBtn = page.locator("#kb-group-inspect");
        const box = await inspectBtn.boundingBox();
        assert.ok(box && box.height >= 31 && box.height <= 34.5, `${vp.name}: inspect btn height ${box?.height}`);
        if (vp.mobile) await assertTappable(inspectBtn, `${vp.name} inspect`);

        // Open 116-department sheet: search, bulk paste, remove, save.
        await page.locator("#kb-group-open-depts").click();
        const dlg = page.locator("#kb-grp-sheet");
        await dlg.waitFor({ state: "visible" });
        assert.match(await dlg.locator("#kb-grp-dept-count").textContent(), /116/);
        assert.equal(await dlg.locator("#kb-grp-dept-save").isDisabled(), true);

        await dlg.locator("#kb-grp-dept-search").fill("内核与驱动");
        assert.match(await dlg.locator("#kb-grp-dept-list").textContent(), /内核与驱动组/);
        await dlg.locator("#kb-grp-dept-search").fill("");

        await dlg.locator("#kb-grp-dept-paste-toggle").click();
        await dlg.locator("#kb-grp-dept-paste").fill("示例组织 / 新增一部门\n示例组织 / 新增二部门");
        await dlg.locator("#kb-grp-dept-paste-apply").click();
        assert.match(await dlg.locator("#kb-grp-dept-count").textContent(), /118/);
        await dlg.locator('[data-kb-grp-rm-dept="0"]').click();
        assert.match(await dlg.locator("#kb-grp-dept-count").textContent(), /117/);

        // No horizontal overflow inside sheet.
        const sheetOv = await dlg.evaluate((el) => el.scrollWidth - el.clientWidth);
        assert.ok(sheetOv <= 1, `${vp.name}: dept sheet overflow ${sheetOv}`);

        await dlg.locator("#kb-grp-dept-save").click();
        await dlg.waitFor({ state: "hidden" });
        assert.match(await page.locator("#kb-group-open-depts").textContent(), /117 个/);

        // Enable search first (pending is real 0), then edit withheld list while ON:
        // sheet warns saving turns search off, and one Save tap turns off then saves.
        await sw.click();
        await page.waitForFunction(() => document.querySelector("#kb-group-enabled")?.getAttribute("aria-checked") === "true");

        // Open withheld content sheet: pre-save turns-off + paid-model note, bulk paste, conflict draft preservation, save -> uncounted -> checking progress.
        await page.locator("#kb-group-open-block").click();
        await dlg.waitFor({ state: "visible" });
        assert.match(await dlg.locator("#kb-grp-recheck-note").textContent(), /先关闭搜索.*付费小模型重判全库/);
        assert.equal(await dlg.locator("#kb-grp-block-save").isDisabled(), true);

        await dlg.locator("#kb-grp-block-paste-toggle").click();
        await dlg.locator("#kb-grp-block-paste").fill("示例屏蔽词-新");
        await dlg.locator("#kb-grp-block-paste-apply").click();
        await dlg.locator("#kb-grp-block-paste-toggle").click();
        await dlg.locator("#kb-grp-block-paste").fill("保留中的草稿行");

        // Inject a 409 conflict on step 2 (the block-list save after turn-off): search stays OFF, sheet stays open and keeps edits + paste draft.
        await page.evaluate(() => {
          const prev = window.fetch;
          let postN = 0;
          window.fetch = async (input, init) => {
            const url = typeof input === "string" ? input : input.url;
            if (init?.method === "POST" && url.includes("/api/super/kb/group")) {
              postN++;
              if (postN === 2) {
                return new Response(JSON.stringify({ error: "changed", code: "changed" }), { status: 409, headers: { "Content-Type": "application/json" } });
              }
            }
            return prev(input, init);
          };
        });
        await dlg.locator("#kb-grp-block-save").click();
        await dlg.locator(".kb-grp-alert").waitFor({ state: "visible" });
        assert.equal(await dlg.isVisible(), true);
        assert.equal(await page.locator("#kb-group-enabled").getAttribute("aria-checked"), "false", `${vp.name}: stayed off after step 2 failure`);
        assert.equal(await dlg.locator("#kb-grp-block-paste").inputValue(), "保留中的草稿行");
        assert.match(await dlg.locator("#kb-grp-block-list").textContent(), /示例屏蔽词-新/);

        // Retry succeeds: stays off, pending is "not counted yet" (never 0) and the switch is unavailable.
        await dlg.locator("#kb-grp-block-save").click();
        await dlg.waitFor({ state: "hidden" });
        await card.locator(".kb-grp-prog").waitFor({ state: "visible" });
        assert.equal(await page.locator("#kb-group-enabled").getAttribute("aria-checked"), "false", `${vp.name}: never turned back on automatically`);
        assert.match(await card.locator(".kb-grp-prog").textContent(), /未统计/);
        assert.match(await card.locator(".kb-grp-stats").textContent(), /未统计/);
        assert.doesNotMatch(await card.locator(".kb-grp-stats").textContent(), /待判\s*0/);
        assert.equal(await page.locator("#kb-group-enabled").isDisabled(), true, `${vp.name}: switch unavailable while uncounted`);

        // Wait for next poll (~3s) or trigger inspect; once pending > 0 arrives, switch stays unavailable.
        await page.waitForFunction(() => /未判完的 340 条暂不给/.test(document.querySelector("#kb-group-card .kb-grp-prog")?.textContent || ""), null, { timeout: 6000 });
        assert.equal(await page.locator("#kb-group-enabled").isDisabled(), true, `${vp.name}: switch unavailable while pending > 0`);

        // Inspect ("查原因") sheet opens and filters.
        await inspectBtn.click();
        await dlg.waitFor({ state: "visible" });
        await dlg.locator(".kb-grp-hit-row").first().waitFor({ state: "visible" });
        await dlg.locator('[data-kb-grp-act="close"]').first().click();
        await dlg.waitFor({ state: "hidden" });

        // Dark mode + English check on desktop & phone.
        if (vp.name !== "foldable-710") {
          await page.evaluate(() => {
            document.documentElement.setAttribute("data-theme", "dark");
            globalThis.DuomuI18n?.setLang("en");
          });
          assert.match(await card.textContent(), /Colleague search/);
          assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), vp.width, `${vp.name} EN dark: no overflow`);
        }

        assert.deepEqual(errors, [], `${vp.name}: page errors`);
      } finally {
        await context.close();
      }
    }
  } finally {
    await browser.close();
  }
});
