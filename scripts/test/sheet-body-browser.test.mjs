import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

const engines = { Chromium: launchChromium };
if (process.env.COLLIE_TEST_WEBKIT && process.env.COLLIE_TEST_PLAYWRIGHT) {
  const { webkit } = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT);
  engines.WebKit = () => webkit.launch({ executablePath: process.env.COLLIE_TEST_WEBKIT });
}

async function checkBody(body) {
  const { height, basis } = await body.evaluate(el => {
    const style = getComputedStyle(el);
    return {
      height: el.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom),
      basis: style.flexBasis,
    };
  });
  assert.ok(height > 0, "the sheet body collapsed to its padding");
  // Chromium also renders a zero basis, but Safari 18 collapses these auto-height sheets.
  assert.equal(basis, "auto");
}

for (const [name, launch] of Object.entries(engines)) {
  test(`${name}: auto-height sheets leave room for their content`, async (t) => {
    const browser = await launch();
    t.after(() => browser.close());

    await t.test("empty prompt library", async (t) => {
      const { page } = await openMobile5TabDemo(browser, t);
      await page.locator("#super-composer .attach").click();
      await page.locator('.attach-menu [data-attach="prompts"]').click();
      const body = page.locator("#prompt-library-body");
      const add = body.locator('[data-action="new"]');
      await add.waitFor({ state: "attached" });
      await checkBody(body);
      await add.click();
      await page.locator("#prompt-text").waitFor();
    });

    await t.test("connection status", async (t) => {
      const { page } = await openMobile5TabDemo(browser, t);
      await page.locator("#nav-devices").evaluate(el => el.click());
      await page.locator("#ha-pop[open]").waitFor();
      await checkBody(page.locator("#ha-pop-body"));
    });
  });
}
