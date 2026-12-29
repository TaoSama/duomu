// Reading a size in the middle of a view switch makes the browser lay out the
// half-built page. These checks count such reads during common actions; they do
// not time anything.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

// Count reads made by scripts. Reads inside a ResizeObserver callback are free:
// layout is already done there.
function countReads() {
  let observing = 0;
  const Native = window.ResizeObserver;
  window.ResizeObserver = class extends Native {
    constructor(fn) { super((...args) => { observing++; try { fn(...args); } finally { observing--; } }); }
  };
  window.__reads = [];
  const native = Element.prototype.getBoundingClientRect;
  Element.prototype.getBoundingClientRect = function () {
    if (!observing) window.__reads.push(this.id || this.className);
    return native.call(this);
  };
}

// Reads made right after adding `id` to the page. Observers of <body> run before
// the first await resumes, so a chat still drawing in the background is not counted.
const readsOnAdding = (page, tag, id) => page.evaluate(async ([tag, id]) => {
  window.__reads.length = 0;
  const el = Object.assign(document.createElement(tag), { id });
  document.body.append(el);
  await null;
  const reads = [...window.__reads];
  el.remove();
  return reads;
}, [tag, id]);

async function readsDuring(page, run, arg) {
  await page.evaluate(() => { window.__reads.length = 0; });
  await page.evaluate(run, arg);
  await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
  return page.evaluate(() => [...window.__reads]);
}

for (const viewport of [{ width: 390, height: 844, mobile: true }, { width: 1440, height: 900, mobile: false }]) {
  test(`${viewport.width}px: menus and view switches do not measure unrelated parts`, async (t) => {
    const counted = { newContext: async (options) => {
      const context = await browser.newContext(options);
      await context.addInitScript(countReads);
      return context;
    } };
    const { page } = await openMobile5TabDemo(counted, t, viewport);
    await page.locator("#super-thread .msg").first().waitFor();

    assert.deepEqual(await readsOnAdding(page, "div", "zz-menu"), [], "adding a menu to the page measures nothing");
    assert.ok((await readsOnAdding(page, "button", "update-bar")).includes("update-bar"), "the update bar is still measured when it appears");

    for (const hash of ["#/settings/general", "#/collie"]) {
      const reads = await readsDuring(page, (h) => { location.hash = h; }, hash);
      assert.deepEqual(reads.filter((name) => String(name).split(" ").includes("cbox")), [], `${hash} reuses the input box width`);
    }
  });
}

test("column widths reach the columns without being inherited by the page", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, { width: 1440, height: 900, mobile: false });
  await page.locator("#super-thread .msg").first().waitFor();
  const inherited = () => page.evaluate(() => {
    const style = getComputedStyle(document.querySelector("#super-thread"));
    return ["--side-set", "--file-w", "--run-w", "--file-col", "--run-col"].filter((name) => style.getPropertyValue(name));
  });
  const width = (selector) => page.locator(selector).evaluate((el) => Math.round(el.getBoundingClientRect().width));

  const drag = async (selector, dx) => {
    const box = await page.locator(selector).boundingBox();
    await page.mouse.move(box.x + box.width / 2, 400);
    await page.mouse.down();
    await page.mouse.move(box.x + box.width / 2 + dx, 400);
    await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
    await page.mouse.up();
  };
  const side = await width(".side");
  await drag("#side-grip", 80);
  const wide = await width(".side");
  assert.ok(Math.abs(wide - side - 80) <= 4, `the sidebar follows the pointer: ${side} -> ${wide}`);

  await page.locator("#super-thread .fpath").first().click();
  await page.waitForFunction(() => { // the column has grown open
    const pane = document.querySelector("#file-view");
    return pane.offsetWidth > 1 && Math.abs(pane.offsetWidth - pane.querySelector(".fv-inner").offsetWidth) <= 1;
  });
  const file = await width("#file-view .fv-inner");
  await drag("#fv-grip", 60);
  assert.ok(Math.abs(file - await width("#file-view .fv-inner") - 60) <= 4, "the file column follows the pointer");
  assert.deepEqual(await inherited(), []);

  // Collapsing overrides a dragged width, and expanding brings it back.
  await page.locator(".sidebar-toggle:visible").first().click();
  assert.equal(await page.locator(".side").isVisible(), false);
  await page.locator(".sidebar-toggle:visible").first().click();
  await page.waitForFunction((w) => Math.abs(document.querySelector(".side").offsetWidth - w) <= 1, wide);
});
