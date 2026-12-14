import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
const FRESH = "w16:p1"; // the demo's just-opened Claude session
const OLD_IDLE = "w9:p1"; // an idle session that was already used

// A session nothing was sent in yet sits in 置顶 without being pinned, and
// drops back to its project once its first message is sent.
test("fresh sessions stay on top until their first message", { skip: !playwright }, async (t) => {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwright);
  const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
  t.after(() => browser.close());
  for (const { width, height, touch } of [
    { width: 1440, height: 900, touch: false },
    { width: 390, height: 844, touch: true },
  ]) {
    await t.test(String(width), async (subtest) => {
      const context = await browser.newContext({
        viewport: { width, height }, locale: "zh-CN", hasTouch: touch, isMobile: touch, serviceWorkers: "block",
      });
      subtest.after(() => context.close());
      await installDemoRoute(context);
      const page = await context.newPage();
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto(origin + "/#/");
      const groupOf = (id) => page.evaluate((rowId) => {
        const item = document.querySelector(`#side-groups .item[data-row="${CSS.escape(rowId)}"]`);
        const group = item?.closest("details.group");
        return group ? { fold: group.dataset.fold, first: group.querySelector(".item[data-row]") === item } : null;
      }, id);
      const pinButton = page.locator(`#side-groups .srow:has(> .item[data-row="${FRESH}"]) [data-row-act="pin"]`);
      await page.locator(`#side-groups .item[data-row="${FRESH}"]`).waitFor();

      for (const view of ["全部", "状态"]) {
        await page.locator("#side-view").getByText(view, { exact: true }).click();
        const fresh = await groupOf(FRESH);
        assert.match(fresh?.fold || "", /:pinned$/, `${view}: fresh session is listed in 置顶`);
        assert.equal(fresh.first, true, `${view}: fresh session leads 置顶`);
        assert.doesNotMatch((await groupOf(OLD_IDLE))?.fold || "", /:pinned$/, `${view}: used sessions keep their place`);
      }
      // Its place on top is not a pin: the pin action still offers to pin it.
      assert.equal(await pinButton.getAttribute("aria-pressed"), "false");

      await page.locator("#side-view").getByText("全部", { exact: true }).click();
      await page.evaluate((id) => fetch(`/api/panes/${encodeURIComponent(id)}/submit`, {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ text: "第一条消息" }),
      }), FRESH);
      await page.waitForFunction((id) => {
        const item = document.querySelector(`#side-groups .item[data-row="${CSS.escape(id)}"]`);
        return item && !item.closest("details.group")?.dataset.fold?.endsWith(":pinned");
      }, FRESH);
      // Once the reply is done it stays in its project rather than coming back.
      await page.waitForTimeout(3800);
      assert.doesNotMatch((await groupOf(FRESH))?.fold || "", /:pinned$/);
      assert.deepEqual(errors, []);
    });
  }
});
