// Real-browser check: ⌘/Ctrl-click or middle-click on what Collie opens in
// place (a quoted file, a Feishu link) opens its original link in a new tab
// and leaves the reader closed; a plain click still opens the reader.
//
// Enable with COLLIE_TEST_PLAYWRIGHT (see cite-jump-e2e.test.mjs).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { launch, withServer } from "./harness-server.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

async function opensTab(h, click) {
  const [tab] = await Promise.all([h.context.waitForEvent("page", { timeout: 5000 }), click()]);
  await tab.waitForLoadState("domcontentloaded").catch(() => {});
  const url = tab.url();
  await tab.close();
  return url;
}

test("new tab: modifier and middle clicks open the original link instead of the reader", { skip: !playwrightPath }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    await h.context.route("https://team.feishu.cn/**", (route) => route.fulfill({ status: 200, contentType: "text/html", body: "<title>feishu</title>" }));
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("match"));
      await page.evaluate(() => {
        const e = window.__e2e;
        e.setEntries([e.talkEntry("user", e.quoteText("hub"), { ago: 3 }),
          e.talkEntry("collie", "文档 https://team.feishu.cn/docx/D1 看下，改在 /tmp/cite-sample.go", { ago: 1 })]);
      });
      const cite = page.locator("#super-thread a[data-cite-path]").first();
      const feishu = page.locator('#super-thread a[href="https://team.feishu.cn/docx/D1"]').first();
      await cite.waitFor({ timeout: 5000 });
      await feishu.waitFor({ timeout: 5000 });
      const pathLink = page.locator("#super-thread a.fpath").first();
      await pathLink.waitFor({ timeout: 5000 });
      const fileTab = /#\/file\?path=%2Ftmp%2Fcite-sample\.go/;
      for (const modifiers of [["Meta"], ["Control"]]) {
        assert.match(await opensTab(h, () => cite.click({ modifiers })), fileTab, modifiers[0]);
        assert.equal(await feishu.evaluate((a) => a.target), "_blank");
        assert.equal(await opensTab(h, () => feishu.click({ modifiers })), "https://team.feishu.cn/docx/D1", modifiers[0]);
      }
      assert.match(await opensTab(h, () => cite.click({ button: "middle" })), fileTab, "middle click");
      assert.match(await opensTab(h, () => pathLink.click({ modifiers: ["Meta"] })), fileTab, "a file path in a message");
      assert.equal(await page.evaluate(() => document.querySelector("#app").classList.contains("has-file")), false, "the reader stays closed");
      assert.equal(await page.evaluate(() => !!document.querySelector("#lark-artifact-reader:not([hidden])")), false, "the Feishu reader stays closed");
      // A plain click is unchanged.
      await cite.click();
      await page.waitForSelector("#app.has-file #fv-body .fv-line", { timeout: 5000 });
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});
