// Real-browser check: a Feishu document opens in the file reader, and closing
// it returns focus to what opened it, also right after a local file.
//
// Enable with COLLIE_TEST_PLAYWRIGHT (see cite-jump-e2e.test.mjs).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { launch, withServer } from "./harness-server.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

test("Feishu reader: opens in the file reader and gives focus back on close", { skip: !playwrightPath }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => window.__e2e.setFileScenario("match"));
      await page.evaluate(() => {
        const e = window.__e2e;
        e.setEntries([e.talkEntry("user", e.quoteText("hub"), { ago: 2 }), e.talkEntry("collie", "收到。", { ago: 1 })]);
      });
      const fileLink = page.locator("#super-thread a[data-cite-path]").first();
      await fileLink.click();
      await page.waitForSelector("#app.has-file #fv-body .fv-line", { timeout: 5000 });
      // A chat card opens the Feishu document the way the chat does.
      await page.evaluate(() => {
        const opener = Object.assign(document.createElement("button"), { id: "lk-opener", textContent: "Doc" });
        opener.addEventListener("click", () => window.collieLarkReader.openLink({
          entry: "e1", url: "https://team.feishu.cn/docx/D1", title: "Doc", kind: "docx", opener }));
        document.querySelector("#super-thread").append(opener);
      });
      await page.locator("#lk-opener").click();
      await page.waitForSelector("#file-view #fv-body > #lark-artifact-reader:not([hidden])", { timeout: 5000 });
      await page.getByText("第一段").waitFor({ timeout: 5000 });
      assert.equal(await page.locator("#fv-name").textContent(), "Doc");
      await page.locator("#file-view .fv-x").click();
      await page.waitForFunction(() => !document.querySelector("#app.has-file"), null, { timeout: 3000 });
      assert.equal(await page.evaluate(() => document.activeElement?.id), "lk-opener");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});
