// Back closes the layer on top and stays on the page, on a phone and on an unfolded tablet.
// - every opener below: one Back closes it, the page underneath stays
// - closing with the layer's own control leaves no extra step behind
// - a dialog that refuses to close keeps its step, so the next Back asks again
// - a dialog dropped by a redraw takes no extra Back, and a Back racing the redraw stays on the page
// - a page opened while a step back is on its way stays open, with a finger or a mouse
// - after a redraw drops a dialog, the browser's own Back, two quick Backs and a link all go one page at a time
// - with a mouse, dialogs add no history
// - a reload with a layer open leaves no dead step, and later layers still close on one Back
// - prompt editors ask before Back drops what was typed
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const CHAT = "#/duomu";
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
const SEARCH = LAYERS.find(({ name }) => name === "search");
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
const reload = async (page) => {
  await page.reload({ waitUntil: "networkidle" });
  await page.waitForFunction(() => !document.querySelector("#app").hidden);
};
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

const showDialog = (page, id) => page.evaluate(async (name) => {
  const idx = history.state.duomuIdx;
  const dialog = document.createElement("dialog");
  dialog.id = name;
  document.body.append(dialog);
  dialog.showModal();
  while (history.state.duomuIdx === idx) await new Promise((done) => setTimeout(done, 5));
}, id);
const SEEN_MS = 800; // Past the time in which Back still counts as meant for the dropped dialog.

test("dialogs dropped by a redraw take no extra Back", async () => {
  for (const ids of [["one"], ["one", "two"]]) {
    await withPage(PHONE, CHAT, async (page) => {
      for (const id of ids) await showDialog(page, id);
      await page.evaluate((all) => { for (const id of all) document.getElementById(id).remove(); }, ids);
      await page.waitForTimeout(SEEN_MS);
      await atHash(page, CHAT);
      await page.evaluate(() => history.back());
      await page.waitForFunction(() => location.hash === "#/changelog", null, { polling: 20 });
      await page.waitForTimeout(300);
      await atHash(page, "#/changelog");
    });
  }
});

test("a step left by a dropped dialog is used again, and skipped from the next page", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const before = await step(page);
    await showDialog(page, "one");
    await page.evaluate(() => document.getElementById("one").remove());
    await openLayer(page, SEARCH);
    assert.equal(await step(page), before + 1);
    await back(page);
    await gone(page, SEARCH.layer);
    await atHash(page, CHAT);
    await showDialog(page, "two");
    await page.evaluate(() => { document.getElementById("two").remove(); location.hash = "#/devices/machines"; });
    await page.waitForTimeout(SEEN_MS);
    await page.evaluate(() => history.back());
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, before);
    await page.waitForTimeout(300);
    await atHash(page, CHAT);
    await back(page);
    await atHash(page, "#/changelog");
  });
});

// Back lands some time after it is pressed. A redraw may drop the dialog in between, or just before.
// Going back never asks the Navigation API, so these run with it only.
for (const navigationApi of [true]) {
  for (const order of ["Back first", "redraw first"]) {
    test(`${order}, ${navigationApi ? "with" : "without"} the Navigation API: Back and a redraw closing one dialog stay on the page`, async () => {
      for (const delay of [5, 25, 100]) {
        for (const close of ["remove", "close"]) {
          await withPage(PHONE, CHAT, async (page) => {
            const before = await step(page);
            await showDialog(page, "dropped");
            const seen = await page.evaluate(async ([ms, userFirst, how, api]) => {
              if (!api) Object.defineProperty(window, "navigation", { value: undefined, configurable: true });
              const wait = (time) => new Promise((done) => setTimeout(done, time));
              const now = history.back.bind(history), hashes = [];
              history.back = () => { setTimeout(now, ms); };
              addEventListener("popstate", () => hashes.push(location.hash));
              const dialog = document.getElementById("dropped");
              if (userFirst) history.back();
              dialog[how]();
              if (!userFirst) { await wait(4); history.back(); }
              await wait(ms * 2 + 400);
              delete history.back;
              return hashes;
            }, [delay, order === "Back first", close, navigationApi]);
            const label = `${close}, ${delay} ms`;
            assert.deepEqual([...new Set(seen)], [CHAT], `${label}: no other page may show`);
            await atHash(page, CHAT, label);
            assert.equal(await step(page), before, label);
            await back(page);
            await atHash(page, "#/changelog", `${label}: the next Back leaves the page`);
          });
        }
      }
    });
  }
}

// page.goBack() is the browser's own Back: like the system gesture, no page script sees it start.
test("the browser's own Back stays on the page right after a redraw, and leaves it later", async () => {
  for (const [pause, presses] of [[0, 2], [SEEN_MS, 1]]) {
    await withPage(PHONE, CHAT, async (page) => {
      await showDialog(page, "dropped");
      await page.evaluate(() => document.getElementById("dropped").remove());
      await page.waitForTimeout(pause);
      for (let i = 0; i < presses; i++) {
        await atHash(page, CHAT, `${pause} ms, before press ${i + 1}`);
        await page.goBack({ waitUntil: "commit" });
        await page.waitForTimeout(300);
      }
      await atHash(page, "#/changelog", `${pause} ms: ${presses} press(es) leave the page`);
    });
  }
});

test("two quick Backs around a redraw close the dialog and leave one page", async () => {
  for (const at of ["before", "between", "after"]) {
    await withPage(PHONE, CHAT, async (page) => {
      await showDialog(page, "dropped");
      await page.evaluate(async (when) => {
        const drop = () => document.getElementById("dropped").remove();
        if (when === "before") drop();
        history.back();
        if (when === "between") drop();
        await new Promise((done) => setTimeout(done, 15));
        history.back();
        if (when === "after") document.getElementById("dropped")?.remove();
      }, at);
      await page.waitForFunction(() => location.hash === "#/changelog");
      await page.waitForTimeout(400);
      await atHash(page, "#/changelog", `dropped ${at}`);
    });
  }
});

test("a link followed after a redraw drops a dialog opens its page, and one Back returns", async () => {
  for (const pause of [0, SEEN_MS]) {
    await withPage(PHONE, CHAT, async (page) => {
      await page.evaluate(() => {
        const link = Object.assign(document.createElement("a"), { id: "next", href: "#/devices/machines", textContent: "next" });
        link.style.cssText = "position:fixed;inset:200px 40px auto;z-index:9999;height:60px;background:#fff";
        document.body.append(link);
      });
      await showDialog(page, "dropped");
      await page.evaluate(() => document.getElementById("dropped").remove());
      await page.waitForTimeout(pause);
      await page.locator("#next").tap();
      await page.waitForTimeout(400);
      await atHash(page, "#/devices/machines", `${pause} ms: the link opens`);
      await page.goBack({ waitUntil: "commit" });
      await page.waitForTimeout(400);
      await atHash(page, CHAT, `${pause} ms: one Back returns`);
      await page.goBack({ waitUntil: "commit" });
      await page.waitForTimeout(400);
      await atHash(page, "#/changelog", `${pause} ms: the next Back leaves`);
    });
  }
});

const withoutNavigation = (page) => page.evaluate(() => {
  Object.defineProperty(window, "navigation", { value: undefined, configurable: true });
});
for (const navigationApi of [true]) {
  const api = `${navigationApi ? "with" : "without"} the Navigation API`;
  const start = async (page) => { if (!navigationApi) await withoutNavigation(page); };

  test(`${api}: Back on the first page never leaves the app after a redraw drops a dialog`, async () => {
    // Not a phone: a phone puts the list below the first page.
    const { context, page } = await openDemoPage(browser, { ...FOLDABLE, hash: CHAT });
    try {
      await start(page);
      assert.equal(await step(page), 0);
      await showDialog(page, "dropped");
      await page.evaluate(() => {
        window.backs = 0;
        const real = history.back.bind(history);
        history.back = () => { window.backs++; real(); };
        document.getElementById("dropped").remove();
      });
      await page.waitForTimeout(SEEN_MS);
      await page.evaluate(() => history.back());
      await page.waitForTimeout(400);
      assert.equal(await page.evaluate(() => window.backs), 1, "only the user's own Back");
      await atHash(page, CHAT);
      assert.equal(await step(page), 0);
    } finally { await context.close(); }
  });

  test(`${api}: a dialog closed by hand under a dropped one is not opened again`, async () => {
    await withPage(PHONE, CHAT, async (page) => {
      await start(page);
      const before = await step(page);
      // A dialog that Forward may open again.
      await page.evaluate(() => document.getElementById("launch").showModal());
      await page.waitForFunction((idx) => history.state.duomuIdx === idx + 1, before);
      await showDialog(page, "dropped");
      await page.evaluate(() => document.getElementById("dropped").remove());
      await page.keyboard.press("Escape");
      await gone(page, "#launch[open]");
      await page.waitForTimeout(SEEN_MS);
      await page.evaluate(() => history.back());
      await page.waitForTimeout(500);
      assert.equal(await page.locator("#launch[open]").count(), 0);
      await atHash(page, "#/changelog");
    });
  });

  test(`${api}: a Back that waited out a frozen page still counts as meant for the dialog`, async () => {
    await withPage(PHONE, CHAT, async (page) => {
      await start(page);
      const before = await step(page);
      await showDialog(page, "dropped");
      await page.evaluate(() => {
        document.getElementById("dropped").remove();
        setTimeout(() => {
          history.back();
          setTimeout(() => { for (const end = performance.now() + 600; performance.now() < end;); }, 0);
        }, 100);
      });
      await page.waitForTimeout(1200);
      await atHash(page, CHAT);
      assert.equal(await step(page), before);
      await back(page);
      await atHash(page, "#/changelog");
    });
  });
}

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

test("a reload leaves no dead step behind", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const before = await step(page);
    await openLayer(page, SEARCH);
    assert.equal(await step(page), before + 1);
    await reload(page);
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, before);
    await atHash(page, CHAT);
    // The next layer is numbered from the start again.
    await openLayer(page, SEARCH);
    await back(page);
    await gone(page, SEARCH.layer);
    await atHash(page, CHAT);
    await back(page);
    await atHash(page, "#/changelog", "one Back leaves the page after a reload");
  });
});

test("a reload under stacked layers returns to the page, and Forward finds nothing dead", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    const before = await step(page);
    await openLayer(page, SEARCH);
    await page.evaluate(() => {
      const dialog = document.createElement("dialog");
      document.body.append(dialog);
      dialog.showModal();
    });
    await page.waitForFunction((idx) => history.state.duomuIdx === idx + 2, before);
    await reload(page);
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, before);
    await page.evaluate(() => history.forward());
    await page.waitForTimeout(400);
    assert.equal(await step(page), before);
    await back(page);
    await atHash(page, "#/changelog");
  });
});

// Back asks, Cancel keeps the text and the step, and confirming drops both.
async function backAsks(page, dialog, field, hash) {
  await page.locator(field).fill("keep me");
  await back(page);
  await shown(page, "#ask[open]");
  await click(page, "#ask [data-ask-cancel]");
  await gone(page, "#ask[open]");
  assert.equal(await page.locator(field).inputValue(), "keep me");
  await page.waitForFunction(() => history.state.overlays?.length === 1);
  await back(page);
  await shown(page, "#ask[open]");
  await click(page, "#ask-ok");
  await gone(page, dialog);
  await atHash(page, hash);
}

test("a new prompt template is not dropped without asking", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    await click(page, "#super-composer .attach");
    await click(page, '[data-attach="prompts"]');
    await shown(page, "#prompt-library[open]");
    await click(page, '#prompt-library [data-action="new"]');
    await backAsks(page, "#prompt-library[open]", "#prompt-text", CHAT);
  });
});

for (const shape of [PHONE, FOLDABLE]) {
  test(`${shape.name}: a dialog opened from the task panel stays, and Back returns to the panel`, async () => {
    await withPage(shape, CHAT, async (page) => {
      await click(page, "#task-btn");
      await shown(page, "#task-panel:not([hidden])");
      await page.locator("#task-panel button").filter({ hasText: "书签" }).first().click();
      await click(page, "#task-panel [data-bm-more]");
      await click(page, 'button[data-row-pop="edit"]');
      await shown(page, "#bm-edit-sheet[open]");
      await page.waitForTimeout(300);
      await click(page, "#bm-edit-sheet h3");
      await page.waitForTimeout(100);
      assert.equal(await page.locator("#bm-edit-sheet[open]").count(), 1);
      await back(page);
      await gone(page, "#bm-edit-sheet");
      await shown(page, "#task-panel:not([hidden])");
      await back(page);
      await gone(page, "#task-panel");
      await atHash(page, CHAT);
      await back(page);
      await atHash(page, "#/changelog");
    });
  });
}

test("a prompt button being edited is not dropped without asking", async () => {
  const hash = "#/auto/hooks/ext/prompt-buttons";
  await withPage(PHONE, hash, async (page) => {
    await click(page, "[data-pb-new]");
    await shown(page, ".pb-editor-sheet[open]");
    await backAsks(page, ".pb-editor-sheet[open]", "#pb-ed-label", hash);
    // Choosing an icon redraws every field. That is an edit too, and typed text still counts after it.
    await click(page, "[data-pb-new]");
    await page.locator("[data-pb-ed-icon]:not(.on)").first().click();
    await back(page);
    await click(page, "#ask-ok");
    await gone(page, ".pb-editor-sheet[open]");
    await click(page, "[data-pb-new]");
    await page.locator("#pb-ed-label").fill("keep me");
    await page.locator("[data-pb-ed-icon]:not(.on)").first().click();
    await back(page);
    await shown(page, "#ask[open]");
  });
});

test("an untouched prompt button editor closes on one Back", async () => {
  const hash = "#/auto/hooks/ext/prompt-buttons";
  await withPage(PHONE, hash, async (page) => {
    await click(page, "[data-pb-new]");
    await shown(page, ".pb-editor-sheet[open]");
    await back(page);
    await gone(page, ".pb-editor-sheet[open]");
    assert.equal(await page.locator("#ask[open]").count(), 0);
    await atHash(page, hash);
  });
});

test("a page opened just as a dialog closes is not taken back", async () => {
  await withPage(PHONE, CHAT, async (page) => {
    await openLayer(page, SEARCH);
    await page.evaluate(() => new Promise((done) => {
      const back = history.back.bind(history);
      history.back = () => { back(); location.hash = "#/devices/machines"; setTimeout(done, 400); };
      document.querySelector("#super-search-close").click();
    }));
    await atHash(page, "#/devices/machines");
    await back(page);
    await page.waitForFunction((hash) => location.hash === hash, CHAT);
  });
});

// The press closes the picker and the release follows the link, sometimes before the step back lands.
test("a sidebar link pressed while a picker is open is not taken back", async () => {
  await withPage({ width: 1280, height: 800 }, CHAT, async (page) => {
    await click(page, "#super-composer .cbar .pick:not(#t-router)");
    await shown(page, "#pick-pop:not([hidden])");
    await page.evaluate(() => {
      const back = history.back.bind(history);
      history.back = () => { delete history.back; back(); document.querySelector("#nav-auto").click(); };
    });
    const link = await page.locator("#nav-auto").boundingBox();
    await page.mouse.move(link.x + link.width / 2, link.y + link.height / 2);
    await page.mouse.down();
    await page.waitForTimeout(400);
    assert.match(await page.evaluate(() => location.hash), /^#\/auto/);
    await shown(page, "#v-auto:not([hidden])");
    await back(page);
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
