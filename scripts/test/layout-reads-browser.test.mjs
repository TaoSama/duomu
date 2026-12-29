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

    const menu = await readsDuring(page, () => {
      const el = document.createElement("div");
      el.id = "zz-menu";
      document.body.append(el);
      el.remove();
    });
    assert.deepEqual(menu, [], "adding a menu to the page measures nothing");

    const bar = await readsDuring(page, () => {
      const el = document.createElement("button");
      el.id = "update-bar";
      document.body.append(el);
    });
    assert.ok(bar.includes("update-bar"), "the update bar is still measured when it appears");
    await page.evaluate(() => document.querySelector("#update-bar").remove());

    for (const hash of ["#/settings/general", "#/collie"]) {
      const reads = await readsDuring(page, (h) => { location.hash = h; }, hash);
      assert.deepEqual(reads.filter((name) => String(name).split(" ").includes("cbox")), [], `${hash} reuses the input box width`);
    }
  });
}
