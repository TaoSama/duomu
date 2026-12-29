// Text and fields that a small screen used to cut off:
// - a phone on its side still names what each pending item is about
// - the hint of an empty composer stays on one line
// - the GitHub account row wraps instead of squeezing its note into a column
// - a field in a dialog stays above the keyboard
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const PHONE = { width: 360, height: 800, mobile: true };
const KEYBOARD = 300;
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function withPage(shape, hash, run) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash });
  page.setDefaultTimeout(8000);
  try { await run(page); } finally { await context.close(); }
}

test("a phone on its side names each pending item", () => withPage({ width: 844, height: 390, mobile: true }, "#/collie", async (page) => {
  await page.locator("#pending-bar .pending-main").click();
  const titles = page.locator("#pending-list .pending-sum");
  await titles.first().waitFor({ state: "visible" });
  assert.ok((await titles.evaluateAll((list) => list.map((el) => el.clientWidth))).every((width) => width > 100));
}));

test("the hint of an empty composer stays on one line", () => withPage(PHONE, "#/collie", async (page) => {
  const heights = await page.evaluate(() => {
    const input = document.querySelector("#super-input");
    const measure = (text) => { input.placeholder = text; return input.scrollHeight; };
    return [measure("a"), measure("a long hint that cannot fit in one line of a phone ".repeat(3))];
  });
  assert.equal(heights[1], heights[0]);
}));

test("the GitHub account row wraps", () => withPage(PHONE, "#/auto/hooks/ext/github", async (page) => {
  const note = page.locator('.gh-set-row:has(> [data-gh="connect"]) > .muted');
  await note.waitFor({ state: "visible" });
  const lines = await note.evaluate((el) => el.getClientRects()[0].height / parseFloat(getComputedStyle(el).lineHeight));
  assert.ok(lines < 1.5, `the note takes ${lines} lines`);
}));

for (const shape of [PHONE, { width: 710, height: 790, mobile: true }]) {
  test(`${shape.width}px: a field in a dialog stays above the keyboard`, () => withPage(shape, "#/collie", async (page) => {
    await page.evaluate(() => {
      const dialog = document.createElement("dialog");
      dialog.className = "sheet";
      dialog.innerHTML = '<div class="sheet-head"><h3>Edit</h3></div><div class="sheet-body"><div style="height:420px"></div><textarea rows="4"></textarea></div><div class="sheet-foot"><button class="btn">Save</button></div>';
      document.body.append(dialog);
      dialog.showModal();
      dialog.querySelector("textarea").focus({ preventScroll: true });
    });
    await page.setViewportSize({ width: shape.width, height: shape.height - KEYBOARD });
    await page.waitForFunction(() => {
      const field = document.activeElement.getBoundingClientRect();
      const body = document.activeElement.closest(".sheet-body").getBoundingClientRect();
      return field.top >= body.top - 1 && field.bottom <= body.bottom + 1;
    });
  }));
}
