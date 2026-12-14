import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
const FRESH = ["w17:p1", "w16:p1"]; // the demo's just-opened sessions, newest first
const OLD_IDLE = "w9:p1"; // an idle session that was already used
const PINNABLE = "w6:p1@macbook"; // a used session to pin by hand

async function launch() {
  const require = createRequire(import.meta.url);
  const { chromium } = require(playwright);
  return chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM });
}

async function openDemo(browser, { width, height, touch }) {
  const context = await browser.newContext({
    viewport: { width, height }, locale: "zh-CN", hasTouch: touch, isMobile: touch, serviceWorkers: "block",
  });
  await installDemoRoute(context);
  // The demo answers in the page, so its mark writes are logged there.
  await context.addInitScript(() => {
    window.__markWrites = [];
    let inner = window.fetch.bind(window);
    Object.defineProperty(window, "fetch", {
      configurable: true,
      // Each reader gets the fetch current when it read, as the demo wraps it.
      get: () => { const next = inner; return (input, init) => {
        const path = String(input?.url || input).replace(/^.*?\/api\//, "/api/").split(/[?#]/)[0];
        if (path === "/api/marks" && (init?.method || "GET") !== "GET") window.__markWrites.push(String(init?.body || ""));
        return next(input, init);
      }; },
      set(v) { inner = v; },
    });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(origin + "/#/");
  await page.locator(`#side-groups .item[data-row="${FRESH[0]}"]`).waitFor();
  return { context, page, errors };
}

// The rows of 置顶 in order, and the group a row is listed in.
const pinnedRows = (page) => page.evaluate(() => [...document.querySelectorAll('#side-groups details.group[data-fold$=":pinned"] .item[data-row]')].map((el) => el.dataset.row));
const groupOf = (page, id) => page.evaluate((rowId) => document.querySelector(`#side-groups .item[data-row="${CSS.escape(rowId)}"]`)?.closest("details.group")?.dataset.fold || "", id);

// A session nothing was sent in yet sits in 置顶 without being pinned, and
// drops back to its project once its first message is sent.
test("fresh sessions stay on top until their first message", { skip: !playwright }, async (t) => {
  const browser = await launch();
  t.after(() => browser.close());
  for (const size of [
    { width: 1440, height: 900, touch: false },
    { width: 390, height: 844, touch: true },
  ]) {
    await t.test(String(size.width), async (subtest) => {
      const { context, page, errors } = await openDemo(browser, size);
      subtest.after(() => context.close());
      const pinButton = (id) => page.locator(`#side-groups .srow:has(> .item[data-row="${id}"]) [data-row-act="pin"]`);

      for (const view of ["全部", "状态"]) {
        await page.locator("#side-view").getByText(view, { exact: true }).click();
        assert.deepEqual(await pinnedRows(page), FRESH, `${view}: fresh sessions lead 置顶, newest first`);
        assert.doesNotMatch(await groupOf(page, OLD_IDLE), /:pinned$/, `${view}: used sessions keep their place`);
      }
      await page.locator("#side-view").getByText("全部", { exact: true }).click();
      // Their place on top is not a pin: the pin action still offers to pin them.
      for (const id of FRESH) assert.equal(await pinButton(id).getAttribute("aria-pressed"), "false");

      // A hand-pinned session follows the fresh ones and unpins as before.
      await page.evaluate((id) => document.querySelector(`#side-groups [data-row-act="pin"][data-row="${CSS.escape(id)}"]`).click(), PINNABLE);
      await page.waitForFunction((rows) => rows.every((id, i) => document.querySelectorAll('#side-groups details.group[data-fold$=":pinned"] .item[data-row]')[i]?.dataset.row === id), [...FRESH, PINNABLE]);
      await page.evaluate((id) => document.querySelector(`#side-groups [data-row-act="pin"][data-row="${CSS.escape(id)}"]`).click(), PINNABLE);
      await page.waitForFunction((rows) => document.querySelectorAll('#side-groups details.group[data-fold$=":pinned"] .item[data-row]').length === rows.length, FRESH);

      // The page draws them the same way after a reload.
      await page.reload();
      await page.locator(`#side-groups .item[data-row="${FRESH[0]}"]`).waitFor();
      assert.deepEqual(await pinnedRows(page), FRESH);

      await page.evaluate((id) => fetch(`/api/panes/${encodeURIComponent(id)}/submit`, {
        method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ text: "第一条消息" }),
      }), FRESH[0]);
      await page.waitForFunction((id) => {
        const item = document.querySelector(`#side-groups .item[data-row="${CSS.escape(id)}"]`);
        return item && !item.closest("details.group")?.dataset.fold?.endsWith(":pinned");
      }, FRESH[0]);
      assert.deepEqual(await pinnedRows(page), FRESH.slice(1), "the other fresh session stays on top");
      // Once the reply is done it stays in its project rather than coming back.
      await page.waitForTimeout(3800);
      assert.doesNotMatch(await groupOf(page, FRESH[0]), /:pinned$/);
      assert.deepEqual(errors, []);
    });
  }
});

// Holding a row opens its menu; lifting the finger must neither close it nor
// pick the item under the finger, wherever the row sits against the menu.
test("a long-press menu stays open when the finger lifts", { skip: !playwright }, async (t) => {
  const browser = await launch();
  t.after(() => browser.close());
  const { context, page, errors } = await openDemo(browser, { width: 390, height: 844, touch: true });
  t.after(() => context.close());
  await page.evaluate(() => document.querySelector(".demo-badge")?.remove());
  const cdp = await context.newCDPSession(page);
  const writes = () => page.evaluate(() => window.__markWrites);
  const menuOpen = () => page.evaluate(() => { const m = document.querySelector(".ctx-menu:not(.attach-menu)"); return !!m && !m.hidden; });
  for (const id of [FRESH[0], "w10:p1", FRESH[0]]) {
    // The list re-renders under the test, so find the row afresh to measure it.
    const point = await page.evaluate((rowId) => {
      const el = document.querySelector(`#side-groups .item[data-row="${CSS.escape(rowId)}"]`);
      el.scrollIntoView({ block: "center" });
      const r = el.getBoundingClientRect();
      return { x: r.x + r.width / 2, y: r.y + r.height / 2 };
    }, id);
    await page.waitForTimeout(150);
    await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [point] });
    await page.waitForTimeout(650);
    assert.equal(await menuOpen(), true, `${id}: holding opens the menu`);
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await page.waitForTimeout(250);
    assert.equal(await menuOpen(), true, `${id}: lifting the finger leaves the menu open`);
    assert.deepEqual(await writes(), [], `${id}: lifting the finger picks nothing`);
    await page.keyboard.press("Escape");
  }
  // A click with no pointer before it (assistive technology) acts at once.
  // The Claude row keeps its pin in marks (Codex's own app holds Codex pins).
  await page.locator(`#side-groups .item[data-row="${FRESH[1]}"]`).click({ button: "right" });
  await page.evaluate(() => document.querySelector('.ctx-menu [data-ctx="pin"]').click());
  await page.waitForFunction(() => document.querySelector(".ctx-menu:not(.attach-menu)")?.hidden);
  // Every wrapper around the demo's fetch logs the same write.
  assert.deepEqual([...new Set(await writes())].map((w) => JSON.parse(w).pinned), [true], "the first click pins");
  assert.deepEqual(errors, []);
});
