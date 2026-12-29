// Text and fields that a small screen used to cut off:
// - a phone on its side still names what each pending item is about
// - the hint of an empty composer stays on one line and ends in an ellipsis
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

for (const [width, height] of [[844, 390], [667, 375]]) {
  test(`${width}x${height}: a phone on its side names each pending item`, () => withPage({ width, height, mobile: true }, "#/collie", async (page) => {
    await page.locator("#pending-bar .pending-main").click();
    const titles = page.locator("#pending-list .pending-sum");
    await titles.first().waitFor({ state: "visible" });
    assert.ok((await titles.evaluateAll((list) => list.map((el) => el.clientWidth))).every((shown) => shown > 100));
    const reachable = await page.locator("#pending-list .pending-x, #pending-list .pending-defer").evaluateAll((list) =>
      list.filter((el) => el.checkVisibility()).map((el) => { const { left, right } = el.getBoundingClientRect(); return left >= 0 && right <= innerWidth; }));
    assert.ok(reachable.length && reachable.every(Boolean));
  }));
}

test("a hint that does not fit an empty composer ends in an ellipsis", () => withPage({ ...PHONE, locale: "en-US" }, "#/x/cd-2", async (page) => {
  const input = page.locator("#x-input");
  await input.waitFor({ state: "visible" });
  const look = () => input.evaluate((el) => {
    const { textOverflow, whiteSpace } = getComputedStyle(el), hint = getComputedStyle(el, "::placeholder").textOverflow;
    return { textOverflow, hint, whiteSpace, wide: el.scrollWidth > el.clientWidth, height: el.scrollHeight };
  });
  await input.evaluate((el) => { el.placeholder = "a long hint that cannot fit in one line of a phone ".repeat(3); });
  const empty = await look();
  assert.equal(empty.textOverflow, "ellipsis");
  assert.equal(empty.hint, "ellipsis");
  await input.evaluate((el) => { el.placeholder = "a"; });
  assert.equal(empty.height, (await look()).height, "the hint stays on one line");
  await input.fill("typed text wraps as before ".repeat(6));
  const typed = await look();
  assert.equal(typed.whiteSpace, "pre-wrap");
  assert.ok(typed.height > empty.height);
}));

test("the GitHub account row wraps", () => withPage(PHONE, "#/auto/hooks/ext/github", async (page) => {
  const note = page.locator('.gh-set-row:has(> [data-gh="connect"]) > .muted');
  await note.waitFor({ state: "visible" });
  const lines = await note.evaluate((el) => el.getClientRects()[0].height / parseFloat(getComputedStyle(el).lineHeight));
  assert.ok(lines < 1.5, `the note takes ${lines} lines`);
}));

// A phone keyboard shrinks the page. An unfolded one covers it: only visualViewport shrinks (app-mobile-keyboard.js).
const keyboards = {
  shrinks: (page, shape, up) => page.setViewportSize({ width: shape.width, height: shape.height - (up ? KEYBOARD : 0) }),
  covers: (page, shape, up) => page.evaluate((height) => {
    Object.defineProperty(visualViewport, "height", { configurable: true, get: () => height });
    visualViewport.dispatchEvent(new Event("resize"));
  }, shape.height - (up ? KEYBOARD : 0)),
};
for (const [shape, keyboard] of [[PHONE, "shrinks"], [{ width: 710, height: 790, mobile: true }, "covers"], [{ width: 884, height: 1104, mobile: true }, "covers"]]) {
  test(`${shape.width}px: a dialog's field and buttons stay above a keyboard that ${keyboard} the page`, () => withPage(shape, "#/auto/hooks/ext/prompt-buttons", async (page) => {
    const mode = await page.locator("meta[name=viewport]").getAttribute("content");
    assert.ok(mode.includes(keyboard === "covers" ? "resizes-visual" : "resizes-content"), mode);
    await page.locator("[data-pb-new]").click();
    const dialog = page.locator(".pb-editor-sheet[open]");
    const place = () => dialog.evaluate((el) => { const { top, bottom } = el.getBoundingClientRect(); return [top, bottom].map(Math.round); });
    await page.locator("#pb-ed-prompt").evaluate((el) => el.focus({ preventScroll: true }));
    const before = await place();
    await keyboards[keyboard](page, shape, true);
    await page.waitForFunction((visible) => {
      const sheet = document.querySelector(".pb-editor-sheet"), box = (el) => el.getBoundingClientRect();
      const field = box(document.querySelector("#pb-ed-prompt")), body = box(sheet.querySelector(".sheet-body"));
      const foot = box(sheet.querySelector("[data-pb-ed-save]"));
      return box(sheet).top >= 0 && field.top >= body.top - 1 && field.bottom <= body.bottom + 1 &&
        field.bottom <= visible && foot.bottom <= visible;
    }, shape.height - KEYBOARD);
    await keyboards[keyboard](page, shape, false);
    await page.waitForFunction(() => !document.documentElement.classList.contains("kb-open"));
    assert.deepEqual(await place(), before, "the dialog returns to its place");
  }));
}
