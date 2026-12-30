// Every dialog, menu, and drawer that writes its own history.state (or route)
// owns at most one history step on phone and desktop, and closes cleanly via
// close button, backdrop/outside click, Escape, Back, and Forward.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";
import { openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

const PHONE = { name: "phone", width: 390, height: 844, mobile: true };
const DESKTOP = { name: "desktop", width: 1440, height: 900, mobile: false };
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

const step = (page) => page.evaluate(() => history.state?.duomuIdx ?? 0);
const hashOf = (page) => page.evaluate(() => location.hash);
const goHistory = (page, delta) => page.evaluate((d) => new Promise((done) => {
  addEventListener("popstate", () => setTimeout(done, 80), { once: true });
  history.go(d);
}), delta);
const visible = (page, sel) => page.locator(sel).first().waitFor({ state: "visible" });
const gone = (page, sel) => page.waitForFunction((s) => {
  const el = document.querySelector(s);
  return !el || el.hidden || (el.localName === "dialog" && !el.open) || !el.checkVisibility();
}, sel);
const settle = (page, ms = 120) => page.waitForTimeout(ms);

async function openAt(shape, hash, afterLoad) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash: "#/changelog" });
  page.setDefaultTimeout(8000);
  if (afterLoad) await page.evaluate(afterLoad);
  await page.evaluate((h) => { location.hash = h; }, hash);
  await page.waitForFunction((h) => location.hash === h, hash);
  await settle(page);
  return { context, page };
}

async function clickBackdrop(page, selector) {
  await page.evaluate((sel) => {
    const dlg = document.querySelector(sel);
    dlg.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, button: 0, clientX: 2, clientY: 2 }));
    dlg.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, clientX: 2, clientY: 2 }));
  }, selector);
}

// Reusable lifecycle checker: verifies close button, backdrop/outside click,
// Escape, Back, and Forward without duplicate history steps.
async function checkLifecycle(page, {
  layer, expectedDelta, open, closeBtn, backdrop, esc = true,
  backForward = false, forwardRestores = true, stayHash,
  assertOpen,
}) {
  const doOpen = async () => {
    const before = await step(page);
    await open();
    await visible(page, layer);
    await settle(page);
    assert.equal(await step(page), before + expectedDelta, `open delta (${layer})`);
    if (assertOpen) await assertOpen();
    return before;
  };
  if (closeBtn) {
    const before = await doOpen();
    await page.locator(closeBtn).first().click();
    await gone(page, layer);
    await settle(page);
    assert.equal(await step(page), before, `close button restores step (${layer})`);
  }
  if (backdrop) {
    const before = await doOpen();
    await backdrop();
    await gone(page, layer);
    await settle(page);
    assert.equal(await step(page), before, `backdrop restores step (${layer})`);
  }
  if (esc) {
    const before = await doOpen();
    await page.keyboard.press("Escape");
    await gone(page, layer);
    await settle(page);
    assert.equal(await step(page), before, `Escape restores step (${layer})`);
  }
  if (backForward) {
    const before = await doOpen();
    await goHistory(page, -1);
    await gone(page, layer);
    assert.equal(await step(page), before, `Back closes layer (${layer})`);
    if (stayHash) assert.equal(await hashOf(page), stayHash);
    await goHistory(page, 1);
    await settle(page);
    if (forwardRestores) {
      await visible(page, layer);
      assert.equal(await step(page), before + expectedDelta, `Forward restores layer (${layer})`);
      if (assertOpen) await assertOpen();
      await goHistory(page, -1);
      await gone(page, layer);
    } else {
      assert.equal(await page.locator(layer).count(), 0, `Forward skips one-shot layer (${layer})`);
      if (stayHash) assert.equal(await hashOf(page), stayHash);
    }
  }
}

function injectForwardInConv() {
  const orig = window.fetch;
  window.fetch = async function (input) {
    const url = typeof input === "string" ? input : input?.url || "";
    const res = await orig.apply(this, arguments);
    if (!url.includes("/api/inbox/conv")) return res;
    const data = await res.clone().json();
    const list = Array.isArray(data.msgs) ? [...data.msgs] : [];
    if (!list.some((m) => m.id === "fwd-hist-test")) {
      list.push({
        id: "fwd-hist-test",
        text: "[合并转发] 历史步验证",
        at: new Date(Date.UTC(2026, 11, 29, 9, 0)).toISOString(),
        sender_name: "林悦",
        sender: "linyue",
        view: {
          kind: "forward",
          title: "历史步验证转发",
          forward: { type: "messages", count: 1, entries: [{ sender_name: "林悦", text: "确认合并转发只占一步历史" }] },
        },
      });
    }
    return new Response(JSON.stringify({ ...data, msgs: list }), {
      status: res.status, headers: { "Content-Type": "application/json" },
    });
  };
}

async function openInboxConv(page) {
  const item = page.locator("#auto-body .inbox-item").filter({ hasText: "产品周会" }).first();
  await item.waitFor({ state: "visible" });
  await item.click();
  await page.locator('[data-msg-id="fwd-hist-test"]').waitFor({ state: "visible" });
}

// 1. Inbox forward-detail (history.state.inboxMenu on .lark-inbox-menu.im-forward-dialog)
// Fails on old head 5d7cf86a6218 on phone because MutationObserver pushes a second step.
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: inbox forward-detail owns 1 step across close, backdrop, Esc, Back, Forward`, async () => {
    const { context, page } = await openAt(shape, "#/auto/inbox", injectForwardInConv);
    try {
      await openInboxConv(page);
      const layer = "dialog.lark-inbox-menu.im-forward-dialog[open]";
      await checkLifecycle(page, {
        layer, expectedDelta: 1, stayHash: "#/auto/inbox", backForward: true,
        open: () => page.locator('[data-msg-id="fwd-hist-test"] [data-lark-forward-view]').click(),
        closeBtn: `${layer} [data-lark-forward-close]`,
        backdrop: () => clickBackdrop(page, layer),
        assertOpen: async () => {
          assert.equal(await page.evaluate(() => history.state?.inboxMenu?.kind), "forward-detail");
          assert.equal(await page.evaluate(() => history.state?.overlays), undefined);
        },
      });
    } finally { await context.close(); }
  });
}

// 2. Archived forward-detail (same .lark-inbox-menu.im-forward-dialog class, NO inboxMenu)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: archived forward-detail without inboxMenu closes cleanly`, async () => {
    const { context, page } = await openAt(shape, "#/collie");
    try {
      const layer = "dialog.lark-inbox-menu.im-forward-dialog[open]";
      await checkLifecycle(page, {
        layer, expectedDelta: shape.mobile ? 1 : 0, stayHash: "#/collie",
        backForward: shape.mobile, forwardRestores: false,
        open: () => page.evaluate(() => {
          const btn = document.createElement("button");
          const row = document.createElement("div");
          row.dataset.convId = "kb:demo"; row.dataset.msgId = "arch-1";
          row.append(btn); document.body.append(row);
          window.duomuInboxLark.showArchivedForward({
            kind: "forward", title: "归档转发",
            forward: { type: "messages", count: 1, entries: [{ sender_name: "林悦", text: "归档内容" }] },
          }, btn, row);
        }),
        closeBtn: `${layer} [data-lark-forward-close]`,
        backdrop: () => clickBackdrop(page, layer),
      });
    } finally { await context.close(); }
  });
}

// 3. Inbox message action menu + emoji picker (history.state.inboxMenu)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: inbox action menu owns 1 step across close, backdrop, Esc, Back, Forward`, async () => {
    const { context, page } = await openAt(shape, "#/auto/inbox", injectForwardInConv);
    try {
      await openInboxConv(page);
      const layer = "dialog.lark-inbox-menu[open]";
      await checkLifecycle(page, {
        layer, expectedDelta: 1, stayHash: "#/auto/inbox", backForward: true,
        open: async () => {
          await page.locator('[data-msg-id="fwd-hist-test"] .conv-bubble').first()
            .dispatchEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 160, clientY: 260 });
          await visible(page, layer);
          await page.locator(`${layer} [data-lark-more]`).click();
        },
        closeBtn: `${layer} [data-lark-menu-close]`,
        backdrop: () => clickBackdrop(page, layer),
        assertOpen: async () => {
          assert.equal(await page.evaluate(() => history.state?.inboxMenu?.kind), "emoji");
          assert.equal(await page.evaluate(() => history.state?.overlays), undefined);
        },
      });
    } finally { await context.close(); }
  });
}

// 4. Mobile quickview drawer (#quickview-dialog, history.state.quickView)
test("phone: quickview dialog owns 1 step across close, backdrop, Esc, Back, Forward", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, { width: 390, height: 844, mobile: true, quickview: true }, "#/changelog");
  page.setDefaultTimeout(8000);
  await page.evaluate(() => { location.hash = "#/collie"; });
  await page.waitForFunction(() => location.hash === "#/collie");
  await settle(page);
  // Open the sidebar drawer once so quickview is measured in isolation.
  await page.locator("#v-duomu > .d-head > .back").click();
  await page.locator("#quickview-btn").waitFor({ state: "visible" });
  await settle(page);
  const overlaysBefore = await page.evaluate(() => history.state?.overlays || []);
  const layer = "#quickview-dialog[open]";
  await checkLifecycle(page, {
    layer, expectedDelta: 1, stayHash: "#/collie", backForward: true,
    open: () => page.locator("#quickview-btn").click(),
    closeBtn: "#qv-close",
    backdrop: () => clickBackdrop(page, layer),
    assertOpen: async () => {
      assert.ok(await page.evaluate(() => !!history.state?.quickView));
      assert.deepEqual(await page.evaluate(() => history.state?.overlays || []), overlaysBefore);
    },
  });
});

// 5. Share target sheet (#share-sheet, #/share?id=...)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: share-sheet owns its #/share? route across close, backdrop, Esc, Back`, async () => {
    const { context, page } = await openAt(shape, "#/collie");
    try {
      const layer = "#share-sheet[open]";
      const openShare = async (id) => {
        await page.evaluate(async (shareId) => {
          const s = window.duomuShareStorage;
          await s.putShare(shareId, { expires: Date.now() + 60000, items: [{ kind: "text", text: "分享测试" }] }, await s.epoch());
          location.hash = `#/share?id=${shareId}`;
        }, id);
        await visible(page, layer);
        await settle(page);
        assert.equal(await page.evaluate(() => history.state?.overlays), undefined);
      };
      const notShare = async () => assert.ok(!(await hashOf(page)).startsWith("#/share?"));

      await openShare("s-close");
      await page.locator('#share-sheet [data-share="cancel"]').first().click();
      await gone(page, layer); await settle(page); await notShare();

      await openShare("s-backdrop");
      await clickBackdrop(page, layer);
      await gone(page, layer); await settle(page); await notShare();

      await openShare("s-esc");
      await page.keyboard.press("Escape");
      await gone(page, layer); await settle(page); await notShare();

      await openShare("s-back");
      await goHistory(page, -1);
      await gone(page, layer); await notShare();
    } finally { await context.close(); }
  });
}

// 6. Header status panel (history.state.hs on phone; non-history on desktop)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: header status panel closes cleanly`, async () => {
    const { context, page } = await openAt(shape, "#/collie");
    try {
      const layer = "#duomu-hdr-slots .hs-panel:not([hidden])";
      await checkLifecycle(page, {
        layer, expectedDelta: shape.mobile ? 1 : 0, stayHash: "#/collie", backForward: shape.mobile,
        open: () => page.locator("#duomu-hdr-slots .hs-trigger").first().click(),
        closeBtn: `${layer} [data-hs-close]`,
        // The blank edge of the scroller. A click on the thread itself first scrolls the
        // chat to its top, which moves the strip of tasks above, sometimes under the click.
        backdrop: () => page.locator("#v-duomu > .viewer").click({ position: { x: 4, y: 10 }, force: true }),
      });
    } finally { await context.close(); }
  });
}

// 7. Task panel (history.state.taskPanel) & task-delivery (#task-delivery, history.state.delivery)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: task panel and task-delivery close cleanly`, async () => {
    const { context, page } = await openAt(shape, "#/collie");
    try {
      const panel = "#task-panel:not([hidden])";
      await checkLifecycle(page, {
        layer: panel, expectedDelta: shape.mobile ? 1 : 0, stayHash: "#/collie", backForward: shape.mobile,
        open: () => page.locator("#task-btn").click(),
        closeBtn: shape.mobile ? "#task-btn" : '#task-panel [data-task-control="close"]',
      });

      await page.locator("#task-btn").click();
      await visible(page, panel);
      const delivBtn = page.locator("#task-panel [data-task-delivery]").first();
      if (await delivBtn.count()) {
        const dlg = "#task-delivery[open]";
        await checkLifecycle(page, {
          layer: dlg, expectedDelta: shape.mobile ? 1 : 0, stayHash: "#/collie", backForward: shape.mobile,
          open: () => delivBtn.click(),
          closeBtn: "#task-delivery .td-close, #task-delivery [data-close], #task-delivery header button",
          backdrop: () => clickBackdrop(page, dlg),
          assertOpen: async () => assert.equal(await page.evaluate(() => history.state?.overlays), undefined),
        });
      }
    } finally { await context.close(); }
  });
}

// 8. Machine detail (history.state.machine)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: machine detail owns 1 step across close, Back, Forward`, async () => {
    const { context, page } = await openAt(shape, "#/devices/machines");
    try {
      const btn = page.locator("[data-machine-detail]").first();
      await btn.waitFor({ state: "visible" });
      const backSel = "[data-machine-back], .md-back";
      await checkLifecycle(page, {
        layer: backSel, expectedDelta: 1, stayHash: "#/devices/machines",
        esc: false, backForward: true,
        open: () => btn.click(),
        closeBtn: backSel,
        assertOpen: async () => assert.ok(await page.evaluate(() => !!history.state?.machine)),
      });
    } finally { await context.close(); }
  });
}

// 9. Inbox conversation (history.state.inboxConv on phone)
test("phone: inbox conversation owns 1 step across close, Back, Forward", async () => {
  const { context, page } = await openAt(PHONE, "#/auto/inbox");
  try {
    const backSel = '#auto-body button[aria-label="返回会话列表"]';
    await checkLifecycle(page, {
      layer: backSel, expectedDelta: 1, stayHash: "#/auto/inbox",
      esc: false, backForward: true,
      open: () => page.locator("#auto-body .inbox-item").first().click(),
      closeBtn: backSel,
      assertOpen: async () => assert.ok(await page.evaluate(() => !!history.state?.file || !!history.state?.inboxConv)),
    });
  } finally { await context.close(); }
});

// 10. File viewer drawer (history.state.file)
for (const shape of [PHONE, DESKTOP]) {
  test(`${shape.name}: file drawer owns 1 step across close, Esc, Back, Forward`, async () => {
    const { context, page } = await openAt(shape, "#/collie");
    try {
      const link = page.locator("#super-thread .fpath").first();
      await link.waitFor({ state: "visible" });
      await checkLifecycle(page, {
        layer: "#app.has-file #file-view", expectedDelta: 1, stayHash: "#/collie",
        backForward: true,
        open: () => link.evaluate((el) => el.click()),
        closeBtn: "#file-view [data-fv-close]:visible",
        assertOpen: async () => assert.ok(await page.evaluate(() => !!history.state?.file)),
      });
    } finally { await context.close(); }
  });
}
