// On the phone #/tasks is a page, not the popover the chat opens: pulling it
// down, or opening a dialog from it, must never close it and leave a blank view.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// One finger on the real touch input path, so native scrolling takes part too.
async function swipe(page, cdp, { from, to, steps = 12, pause = 16, x = 200 }) {
  const send = (type, y) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints: type === "touchEnd" ? [] : [{ x, y, id: 1 }] });
  await send("touchStart", from);
  for (let i = 1; i <= steps; i++) {
    await page.waitForTimeout(pause);
    await send("touchMove", from + (to - from) * i / steps);
  }
  const pulling = await page.locator("#task-panel").evaluate((el) => el.classList.contains("sheet-pulling"));
  await send("touchEnd", to);
  return pulling;
}
// Past the sheet's 220 ms exit or spring-back animation.
const settle = (page) => page.waitForTimeout(500);
const tasksPage = (page) => page.evaluate(() => {
  const panel = document.getElementById("task-panel"), box = panel.getBoundingClientRect();
  return { hidden: panel.hidden, top: Math.round(box.top), height: Math.round(box.height), translate: panel.style.translate, pulling: panel.classList.contains("sheet-pulling"), rows: panel.querySelectorAll(".pt-row, .tp-item, .pt-empty, .tp-empty").length };
});
async function openTasks(t, options) {
  const { page } = await openMobile5TabDemo(browser, t, options);
  await page.locator('#mob-tabbar [data-mob-tab="tasks"]').tap();
  await page.locator("#v-tasks #task-panel .pt-row").first().waitFor();
  return { page, cdp: await page.context().newCDPSession(page) };
}

for (const [size, options] of Object.entries({ portrait: {}, landscape: { width: 568, height: 390 } })) {
  test(`pulling the Tasks page down never blanks it (${size})`, async (t) => {
    const { page, cdp } = await openTasks(t, options);
    const low = (options.height || 844) - 90;
    for (const tab of ["topics", "active", "done", "goals", "bookmarks"]) {
      await page.locator("#tp-tab-" + tab).tap();
      await settle(page);
      const before = await tasksPage(page);
      assert.equal(before.hidden, false);
      const header = await page.locator("#v-tasks .tp-title").boundingBox();
      for (const [name, gesture] of Object.entries({
        "long pull": { from: 160, to: low },
        "short flick": { from: 160, to: 220, steps: 2, pause: 8 },
        "from the title": { from: header.y + header.height / 2, to: low, x: header.x + 10 },
      })) {
        const pulling = await swipe(page, cdp, gesture);
        await settle(page);
        assert.deepEqual(await tasksPage(page), before, `${tab}: ${name}`);
        assert.equal(pulling, false, "the page must not follow the finger like a sheet");
      }
    }
  });
}

test("a pull from the middle of the Tasks list scrolls it back to the top", async (t) => {
  const { page, cdp } = await openTasks(t);
  await page.locator("#tp-tab-active").tap();
  await settle(page);
  const scrollTop = () => page.evaluate(() => Math.round(document.getElementById("task-panel").scrollTop));
  await swipe(page, cdp, { from: 700, to: 300 });
  await settle(page);
  assert.ok(await scrollTop() > 0, "the list scrolls");
  for (let i = 0; i < 4; i++) { await swipe(page, cdp, { from: 250, to: 700 }); await settle(page); }
  assert.equal(await scrollTop(), 0);
  assert.equal((await tasksPage(page)).hidden, false);
});

test("a topic's settings open over the Tasks page and leave it in place when closed", async (t) => {
  const { page } = await openTasks(t);
  await page.locator('#v-tasks [data-scope-sheet-open^="topic:"]').first().tap();
  const dialog = page.locator("dialog[open]");
  await dialog.waitFor();
  assert.equal((await tasksPage(page)).hidden, false, "behind the dialog");
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "detached" });
  await settle(page);
  const state = await tasksPage(page);
  assert.equal(state.hidden, false, "after closing it");
  assert.ok(state.rows > 0 && state.height > 200, JSON.stringify(state));
});

test("the chat's own task popover still closes with a pull", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  const cdp = await page.context().newCDPSession(page);
  await page.evaluate(() => document.getElementById("task-btn").click());
  await page.waitForFunction(() => !document.getElementById("task-panel").hidden);
  await settle(page);
  const title = await page.locator("#task-panel .tp-title").boundingBox();
  await swipe(page, cdp, { from: title.y + title.height / 2, to: title.y + 250, x: title.x + 10 });
  await page.waitForFunction(() => document.getElementById("task-panel").hidden);
});
