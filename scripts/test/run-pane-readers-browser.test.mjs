import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;

for (const viewport of [
  { width: 1440, height: 900, mobile: false },
  { width: 390, height: 844, mobile: true },
]) {
  test(`shared readers close and hand over the pane at ${viewport.width}px`,
    { skip: !playwrightPath, timeout: 25000 }, async (t) => {
      const { chromium } = createRequire(import.meta.url)(playwrightPath);
      const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
      try {
        const { page } = await openDemoPage(browser, viewport);
        page.setDefaultTimeout(6000);
        const errors = [];
        page.on("pageerror", (error) => errors.push(error.message));
        const taskButton = page.locator("#task-btn");
        const reader = page.locator("#run-view");
        const close = reader.locator("[data-run-close]:visible");
        const topic = page.locator('#super-thread [data-pt-open="订单分页与发布"]').last();
        const topicAction = reader.locator(".pt-topic-state");
        const bookmark = page.locator("#task-panel [data-bm-open]").first();

        const filtered = "首页性能优化";
        await page.locator("[data-ptx-bar-toggle]").click();
        await page.locator(`.ptx-bar-panel [data-ptx-filter="${filtered}"]`).click();
        const readInPanel = page.locator(`.ptx-bar-note [data-pt-open="${filtered}"]`);
        await readInPanel.click();
        await topicAction.waitFor({ state: "visible" });

        // Emulate a browser whose Back only traverses an iframe. The close
        // must clear the app entry without a top-level popstate.
        const restoreHistory = await page.evaluateHandle(() => {
          const navigation = Object.getOwnPropertyDescriptor(window, "navigation");
          Object.defineProperty(window, "navigation", { configurable: true, value: undefined });
          history.back = () => {};
          return () => {
            delete history.back;
            if (navigation) Object.defineProperty(window, "navigation", navigation);
            else delete window.navigation;
          };
        });
        const closeIndex = await page.evaluate(() => history.state.duomuIdx);
        await close.click();
        await reader.waitFor({ state: "hidden" });
        await page.waitForFunction(() => !history.state?.reader && history.state?.readerStart === undefined);
        assert.equal(await page.evaluate(() => history.state.duomuIdx), closeIndex);
        assert.equal(await readInPanel.isVisible(), true);

        await page.evaluate((restore) => restore(), restoreHistory);
        await restoreHistory.dispose();
        await page.evaluate(() => { location.hash = "#/prefs"; });
        await page.locator("#v-prefs").waitFor({ state: "visible" });
        await page.goBack();
        await readInPanel.waitFor({ state: "visible" });
        assert.equal(await reader.isHidden(), true);

        await readInPanel.click();
        await topicAction.waitFor({ state: "visible" });
        // Add a real child-frame history step while the reader is open.
        const parentIndex = await page.evaluate(async () => {
          const frame = document.createElement("iframe");
          frame.id = "reader-history-fixture";
          frame.hidden = true;
          frame.srcdoc = "<p>History fixture</p>";
          await new Promise((resolve) => {
            frame.addEventListener("load", resolve, { once: true });
            document.body.append(frame);
          });
          const length = history.length;
          frame.contentWindow.history.pushState({ step: 1 }, "");
          if (history.length !== length + 1) throw new Error("Expected a child-frame history step");
          return history.state.duomuIdx - 1;
        });
        await close.click();
        await reader.waitFor({ state: "hidden" });
        await page.waitForFunction((index) => history.state?.duomuIdx === index, parentIndex);
        await page.locator("#reader-history-fixture").evaluate((frame) => frame.remove());
        await page.goForward();
        await topicAction.waitFor({ state: "visible" });
        await close.click();
        await reader.waitFor({ state: "hidden" });
        await page.locator(`.ptx-chip.on[data-ptx-filter="${filtered}"]`).click();

        await topic.click();
        await reader.waitFor({ state: "visible" });
        await topicAction.waitFor({ state: "visible" });
        const heights = [(await close.boundingBox()).height, (await topicAction.boundingBox()).height];
        t.diagnostic(`reader close ${heights[0]}px, topic action ${heights[1]}px`);
        await close.click();
        await reader.waitFor({ state: "hidden" });

        await page.goForward();
        await topicAction.waitFor({ state: "visible" });
        await page.keyboard.press("Escape");
        await reader.waitFor({ state: "hidden" });

        await page.goForward();
        await topicAction.waitFor({ state: "visible" });
        await page.goBack();
        await reader.waitFor({ state: "hidden" });

        await taskButton.click();
        await page.locator("#task-panel [data-task-tab=bookmarks]").click();
        await bookmark.click();
        await reader.locator(".bm-reader").waitFor({ state: "visible" });
        assert.equal(await topicAction.count(), 0);
        assert.equal(await reader.locator("#run-composer").isHidden(), true);
        await page.goBack();
        await reader.waitFor({ state: "hidden" });
        await page.goForward();
        await reader.locator(".bm-reader").waitFor({ state: "visible" });
        // The narrow reader covers the chat, so exercise its delegated
        // transition with a click event on the underlying topic trigger.
        await topic.dispatchEvent("click");
        await topicAction.waitFor({ state: "visible" });
        assert.equal(await reader.locator("#run-composer").isVisible(), true);
        await bookmark.dispatchEvent("click");
        await reader.locator(".bm-reader").waitFor({ state: "visible" });
        await topicAction.waitFor({ state: "detached" });
        assert.equal(await reader.evaluate((el) => el.classList.contains("is-topic")), false);
        await close.click();
        await reader.waitFor({ state: "hidden" });

        // The goal demo has no entries. Exercise its delegated action and
        // switch without waiting for either reader's close animation.
        await topic.click();
        await topicAction.waitFor({ state: "visible" });
        await page.evaluate(() => {
          const goal = document.createElement("button");
          goal.dataset.ptOkr = "1";
          document.body.append(goal);
          goal.click();
          goal.remove();
        });
        await page.waitForFunction(() => document.querySelector("#run-title").textContent === "okr.md");
        await page.keyboard.press("Escape");
        await reader.waitFor({ state: "hidden" });

        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
        assert.deepEqual(errors, []);
      } finally {
        await browser.close();
      }
    });
}
