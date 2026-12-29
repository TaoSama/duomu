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
        opener.addEventListener("click", () => window.duomuLarkReader.openLink({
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

test("Feishu reader: selected text quotes like a file, the browser link sits in the header", { skip: !playwrightPath }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        const e = window.__e2e;
        e.setEntries([e.talkEntry("collie", "收到。", { ago: 1 })]);
        window.duomuLarkReader.openLink({ entry: "e1", url: "https://team.feishu.cn/docx/D1", title: "Doc", kind: "docx" });
      });
      await page.getByText("第一段").waitFor({ timeout: 5000 });
      const wide = page.locator("#fv-wide");
      assert.equal(await wide.isVisible(), true);
      assert.equal(await wide.getAttribute("href"), "https://team.feishu.cn/docx/D1?lk_jump_to_browser=true");
      assert.equal(await wide.getAttribute("data-tip"), "在浏览器中打开");
      assert.equal(await wide.getAttribute("aria-label"), "在浏览器中打开");
      assert.equal(await page.locator(".lk-actions").isVisible(), false, "the Feishu app button is for phones");
      await page.evaluate(() => {
        const p = [...document.querySelectorAll("#lark-artifact-reader p")].find((el) => el.textContent === "第一段");
        const range = document.createRange();
        range.selectNodeContents(p);
        getSelection().removeAllRanges();
        getSelection().addRange(range);
      });
      await page.waitForSelector(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection):not([hidden])", { timeout: 3000 });
      assert.equal(await page.locator(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection) .q-where").textContent(), "「飞书正文」一节");
      await page.locator(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection) .q-main").click();
      await page.waitForSelector("#super-composer .qd-it", { timeout: 3000 });
      assert.match(await page.locator("#super-composer .qd-src").textContent(), /Doc.*「飞书正文」一节 · 飞书文档/);
      assert.equal(await page.locator("#super-composer .qd-q").textContent(), "第一段");
      assert.equal(await page.locator(".qt-row").isVisible(), true, "the send-to row shows as for a file");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

test("Feishu reader: selected sheet cells quote by their sheet rows", { skip: !playwrightPath }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  await withServer(async (origin) => {
    const h = await launch(chromium, { width: 1280, height: 900 });
    const page = h.page;
    try {
      await h.goto(origin);
      await page.evaluate(() => {
        window.__e2e.setEntries([window.__e2e.talkEntry("collie", "收到。", { ago: 1 })]);
        window.duomuLarkReader.openLink({ entry: "e1", url: "https://team.feishu.cn/sheets/S1", title: "排期", kind: "sheet" });
      });
      await page.waitForSelector("#lark-artifact-reader [data-lk-cell='B3']", { timeout: 5000 });
      // The reader slides in; drag only once it has settled.
      await page.evaluate(() => Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {}))));
      const from = await page.locator("[data-lk-cell='A2']").boundingBox(), to = await page.locator("[data-lk-cell='B3']").boundingBox();
      await page.mouse.move(from.x + 4, from.y + from.height / 2);
      await page.mouse.down();
      await page.mouse.move(to.x + to.width - 4, to.y + to.height / 2, { steps: 6 });
      await page.mouse.up();
      await page.waitForSelector(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection):not([hidden])", { timeout: 3000 });
      assert.equal(await page.locator(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection) .q-where").textContent(), "第 2–3 行");
      // Cells still select from the keyboard.
      await page.evaluate(() => getSelection().removeAllRanges());
      await page.locator("[data-lk-cell='B2']").focus();
      await page.keyboard.press("Enter");
      assert.equal(await page.locator("[data-lk-cell='B2']").getAttribute("aria-pressed"), "true");
      assert.equal(await page.locator("[data-lk-current-cell]").textContent(), "B2");
      assert.deepEqual(h.errors, []);
    } finally { await h.close(); }
  });
});

// On a phone, and in a window as narrow, the Feishu app button stays under the
// quote bar and its toast instead of covering or catching their taps.
for (const touch of [true, false]) {
  test(`Feishu reader: the quote bar sits above the Feishu app button, the send-to menu above the bar (${touch ? "phone" : "narrow window"})`, { skip: !playwrightPath }, async () => {
    const { chromium } = createRequire(import.meta.url)(playwrightPath);
    await withServer(async (origin) => {
      const h = await launch(chromium, { width: 390, height: 844 }, touch);
      const page = h.page;
      try {
        await h.goto(origin);
        await page.evaluate(() => {
          window.__e2e.setEntries([window.__e2e.talkEntry("collie", "收到。", { ago: 1 })]);
          window.duomuLarkReader.openLink({ entry: "e1", url: "https://team.feishu.cn/docx/D1", title: "Doc", kind: "docx" });
        });
        await page.getByText("第一段").waitFor({ timeout: 5000 });
        await page.evaluate(() => Promise.all(document.getAnimations().map((a) => a.finished.catch(() => {}))));
        const actions = page.locator(".lk-actions");
        assert.equal(await actions.isVisible(), true);
        await page.evaluate(() => {
          const p = [...document.querySelectorAll("#lark-artifact-reader p")].find((el) => el.textContent === "第一段");
          const range = document.createRange();
          range.selectNodeContents(p);
          getSelection().removeAllRanges();
          getSelection().addRange(range);
        });
        const bar = page.locator(".qbar:not(.chat-quote-bar):not(.prompt-inbox-selection)");
        await bar.waitFor({ state: "visible", timeout: 3000 });
        const top = (await actions.boundingBox()).y;
        const barBox = await bar.boundingBox();
        assert.ok(barBox.y + barBox.height <= top, `quote bar ends at ${barBox.y + barBox.height}, app button starts at ${top}`);
        await bar.locator(".q-main").click({ timeout: 3000 });
        await page.waitForSelector("#super-composer .qd-it", { state: "attached", timeout: 3000 });
        const toast = page.locator(".toasts .for-file").last();
        await toast.waitFor({ state: "visible", timeout: 3000 });
        const toastBox = await toast.boundingBox();
        assert.ok(toastBox.y + toastBox.height <= top, `toast ends at ${toastBox.y + toastBox.height}, app button starts at ${top}`);
        // With text still selected, the send-to menu opens over the quote bar and takes the tap.
        await page.evaluate(() => {
          const p = [...document.querySelectorAll("#lark-artifact-reader p")].find((el) => el.textContent === "第一段");
          const range = document.createRange();
          range.selectNodeContents(p);
          getSelection().removeAllRanges();
          getSelection().addRange(range);
        });
        await bar.waitFor({ state: "visible", timeout: 3000 });
        await page.locator(".qt-row .qt-to").click({ timeout: 3000 });
        const item = page.locator(".qt-menu:not([hidden]) .item").first();
        await item.waitFor({ state: "visible", timeout: 3000 });
        assert.equal(await bar.isVisible(), true, "the quote bar is still up");
        await item.click({ timeout: 3000 });
        await page.waitForSelector(".qt-menu[hidden]", { state: "attached", timeout: 3000 });
        assert.deepEqual(h.errors, []);
      } finally { await h.close(); }
    });
  });
}
