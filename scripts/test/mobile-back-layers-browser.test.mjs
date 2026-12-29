// Back closes the layer on top and stays on the page, on a phone and on an unfolded tablet.
// - every opener below: one Back closes it, the page underneath stays
// - closing with the layer's own control leaves no extra step behind
// - a dialog that refuses to close keeps its step, so the next Back asks again
// - a dialog dropped by a redraw gives its step back
// - with a mouse, dialogs add no history
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const CHAT = "#/collie";
const MENU = '#v-duomu [data-menu="duomu-menu"]';
const PHONE = { name: "phone 360x800", width: 360, height: 800, mobile: true };
const FOLDABLE = { name: "foldable 710x790", width: 710, height: 790, mobile: true };
const PAGES_AT_ONCE = 3;
const LAYERS = [
  { name: "feedback", hash: CHAT, open: [MENU, "#feedback-menu"], layer: "#feedback-dialog[open]" },
  { name: "scope sheet", hash: CHAT, open: [MENU, "#duomu-menu [data-scope-sheet-open]"], layer: "#scope-sheet[open]" },
  { name: "clear pending", hash: CHAT, open: ["#pending-bar .pending-clear-all"], layer: "#clear-pending-sheet[open]" },
  { name: "search", hash: CHAT, open: ["#super-search-btn"], layer: "#super-search[open]" },
  { name: "topic list", hash: CHAT, open: ["#ptx-bar [data-ptx-bar-toggle]"], layer: "#ptx-bar .ptx-bar-panel" },
  { name: "tasks", hash: CHAT, open: ["#task-btn"], layer: "#task-panel:not([hidden])" },
  { name: "header status", hash: CHAT, open: ["#duomu-hdr-slots .hs-trigger"], layer: "#duomu-hdr-slots .hs-panel:not([hidden])" },
  { name: "archive trash", hash: "#/auto/kb", open: ["#kb-open-trash"], layer: "dialog[open]" },
  { name: "timer history", hash: "#/auto/timers", open: ["#auto-body [data-open-history]"], layer: "#th-drawer:not([hidden])" },
];
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

// Arrive from another page, so leaving by mistake is visible in the address.
async function withPage(shape, hash, run) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash: "#/changelog" });
  try {
    page.setDefaultTimeout(8000);
    await page.evaluate((h) => { location.hash = h; }, hash);
    await page.waitForFunction((h) => location.hash === h, hash);
    await run(page);
  } finally { await context.close(); }
}
const click = (page, selector) => page.locator(selector).filter({ visible: true }).first().click();
const shown = (page, selector) => page.locator(selector).first().waitFor({ state: "visible" });
const gone = (page, selector) => page.waitForFunction((s) => !document.querySelector(s)?.checkVisibility(), selector);
const step = (page) => page.evaluate(() => history.state.duomuIdx);
const back = (page) => page.evaluate(() => new Promise((done) => {
  addEventListener("popstate", () => setTimeout(done, 50), { once: true });
  history.back();
}));
const atHash = async (page, hash, message) => assert.equal(await page.evaluate(() => location.hash), hash, message);

async function openLayer(page, { open, layer }) {
  for (const selector of open) await click(page, selector);
  await shown(page, layer);
}

for (const shape of [PHONE, FOLDABLE]) {
  test(`${shape.name}: one Back closes each layer and stays on the page`, async () => {
    const queue = [...LAYERS];
    await Promise.all(Array.from({ length: PAGES_AT_ONCE }, async () => {
      for (let item; (item = queue.shift());) {
        await withPage(shape, item.hash, async (page) => {
          await openLayer(page, item);
          await back(page);
          await gone(page, item.layer);
          await atHash(page, item.hash, `${item.name}: Back must not leave the page`);
          await back(page);
          await atHash(page, "#/changelog", `${item.name}: the next Back leaves the page`);
        });
      }
    }));
  });
}

test("closing with the button leaves no extra step", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const before = await step(page);
    await openLayer(page, LAYERS[0]);
    assert.equal(await step(page), before + 1);
    await click(page, "#feedback-dialog .sheet-head button");
    await gone(page, LAYERS[0].layer);
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, before);
    await back(page);
    await atHash(page, "#/changelog");
  });
});

test("a dialog that refuses to close keeps its step", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    await page.evaluate(() => {
      const dialog = document.createElement("dialog");
      dialog.id = "guarded";
      dialog.textContent = "guarded";
      dialog.addEventListener("cancel", (event) => { if (dialog.dataset.busy) event.preventDefault(); });
      dialog.dataset.busy = "1";
      document.body.append(dialog);
      dialog.showModal();
    });
    for (let i = 0; i < 2; i++) {
      await back(page);
      assert.equal(await page.locator("#guarded[open]").count(), 1);
      await atHash(page, CHAT);
    }
    await page.evaluate(() => { delete document.querySelector("#guarded").dataset.busy; });
    await back(page);
    assert.equal(await page.locator("#guarded[open]").count(), 0);
    await atHash(page, CHAT);
  });
});

test("an open dialog dropped by a redraw gives its step back", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const before = await step(page);
    await page.evaluate(() => {
      const dialog = document.createElement("dialog");
      dialog.id = "dropped";
      document.body.append(dialog);
      dialog.showModal();
    });
    await page.waitForFunction((idx) => history.state.duomuIdx === idx + 1, before);
    await page.evaluate(() => document.querySelector("#dropped").remove());
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, before);
    await back(page);
    await atHash(page, "#/changelog");
  });
});

test("typed content is not dropped without asking", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const before = await step(page);
    await openLayer(page, LAYERS[1]);
    const text = page.locator('#scope-sheet textarea').first();
    await text.fill("keep me");
    await back(page);
    await shown(page, "#ask[open]");
    await click(page, "#ask [data-ask-cancel]");
    await gone(page, "#ask[open]");
    assert.equal(await text.inputValue(), "keep me");
    await page.waitForFunction((idx) => history.state.duomuIdx === idx + 1, before);
    await back(page);
    await shown(page, "#ask[open]");
    await click(page, "#ask-ok");
    await gone(page, "#scope-sheet[open]");
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, before);
    await atHash(page, CHAT);
    await back(page);
    await atHash(page, "#/changelog");
  });
});

test("a dialog opened right after another closes stays open", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const open = await page.evaluate(async () => {
      const dialog = document.createElement("dialog");
      document.body.append(dialog);
      const wait = (ms) => new Promise((done) => setTimeout(done, ms));
      const seen = [];
      for (const gap of [0, 1, 4, 10]) {
        dialog.showModal();
        await wait(100);
        dialog.close();
        await wait(gap);
        dialog.showModal();
        await wait(200);
        seen.push(dialog.open && history.state.overlays?.length === 1);
        dialog.close();
        await wait(200);
      }
      return seen;
    });
    assert.deepEqual(open, [true, true, true, true]);
    await atHash(page, CHAT);
  });
});

test("with a mouse, dialogs and panels add no history", async () => {
  await withPage({ width: 1440, height: 900 }, CHAT, async (page) => {
    // The header menu has always kept a step of its own, so only direct openers count here.
    for (const item of LAYERS.filter(({ hash, name, open }) => hash === CHAT && open.length === 1 && name !== "header status")) {
      const length = await page.evaluate(() => history.length);
      await openLayer(page, item);
      await page.waitForTimeout(50);
      assert.equal(await page.evaluate(() => history.length), length, item.name);
      await page.keyboard.press("Escape");
      await gone(page, item.layer);
    }
  });
});
