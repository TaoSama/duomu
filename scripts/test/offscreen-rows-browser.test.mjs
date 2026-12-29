// Off-screen rows skip rendering only while a dialog or the phone drawer covers
// the page, never while a column moves, and the phone drawer opens without
// laying out its list.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

async function openPage(t, viewport, touch, { motion = false } = {}) {
  const context = await browser.newContext({ viewport, hasTouch: touch, isMobile: touch, serviceWorkers: "block", reducedMotion: motion ? "no-preference" : "reduce" });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  const modules = readFileSync(`${demoDir}/app-modules.js`, "utf8").replace("const state = ", "const state = window.__app = ");
  await context.route("**/app-modules.js*", (route) => route.fulfill({ contentType: "text/javascript", body: modules }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO_URL + "?clean#/collie");
  await page.locator("#super-thread .msg").first().waitFor();
  t.after(() => assert.deepEqual(errors, []));
  return page;
}

const LISTS = "#super-thread, #side-groups";
// Where every row of the long lists is, and which ones are skipped.
const look = (page) => page.evaluate((lists) => [...document.querySelectorAll(lists)].map((list) => {
  const view = list.closest(".viewer, .side-scroll"), rows = [...list.children];
  return {
    height: view.scrollHeight, top: view.scrollTop,
    rows: rows.map((row) => { const box = row.getBoundingClientRect(); return [Math.round(box.top), Math.round(box.height)]; }),
    behind: rows.filter((row) => row.hasAttribute("data-offscreen")).length,
    onScreen: rows.filter((row) => { const box = row.getBoundingClientRect(); return row.hasAttribute("data-offscreen") && box.bottom > 0 && box.top < innerHeight; }).length,
  };
}), LISTS);
const places = (seen) => seen.map(({ height, top, rows }) => ({ height, top, rows }));
const chatWidth = (page) => page.evaluate(() => document.querySelector("#super-thread").parentElement.clientWidth);
// Opens or closes the file column, and waits until it stands still.
async function slide(page, act) {
  const from = await chatWidth(page);
  await act();
  await page.waitForFunction((from) => Math.abs(document.querySelector("#super-thread").parentElement.clientWidth - from) > 20 && !document.getElementById("app").getAnimations().length, from);
  await page.waitForTimeout(100);
}
const restored = (page) => page.waitForFunction(() => !document.querySelector("[data-offscreen]"));

test("off-screen rows are skipped only while a dialog blocks the page, and nothing moves", async (t) => {
  const page = await openPage(t, { width: 1440, height: 420 }, false);
  await page.waitForTimeout(500);
  const before = await look(page);
  assert.deepEqual(before.map((list) => list.behind), [0, 0]);

  await page.locator("#new-btn").click();
  await page.locator("#launch[open]").waitFor();
  const open = await look(page);
  for (const list of open) {
    assert.ok(list.behind > 0, "rows are skipped");
    assert.equal(list.onScreen, 0, "a visible row never is");
  }
  assert.deepEqual(places(open), places(before));
  await page.waitForTimeout(1500);
  assert.ok((await look(page))[0].behind > 0, "they stay skipped while the dialog is open");
  await page.keyboard.press("Escape");
  await restored(page);
  assert.deepEqual(await look(page), before);

  // The browser draws a marked row again once it comes near the screen.
  await page.evaluate((lists) => {
    const style = document.createElement("style");
    style.id = "zz-near";
    style.textContent = "[data-offscreen] { content-visibility: visible !important; contain: layout style paint; }";
    document.head.append(style);
    for (const list of document.querySelectorAll(lists)) for (const row of list.children) row.setAttribute("data-offscreen", "");
  }, LISTS);
  assert.deepEqual(places(await look(page)), places(before), "nor does a row drawn while still marked");
  await page.evaluate(() => { document.querySelector("#zz-near").remove(); document.querySelectorAll("[data-offscreen]").forEach((row) => row.removeAttribute("data-offscreen")); });

  // Taken out of the page while open: no event says so.
  await page.evaluate(() => { const dialog = document.createElement("dialog"); document.body.append(dialog); dialog.showModal(); });
  assert.ok((await look(page))[0].behind > 0);
  await page.evaluate(() => document.querySelector("body > dialog[open]:not([id])").remove());
  await restored(page);

  // A dialog that leaves the page usable.
  await page.evaluate(() => { const dialog = document.createElement("dialog"); dialog.id = "zz"; document.body.append(dialog); dialog.show(); });
  await restored(page);
});

test("a column that slides or is dragged skips no rows, and the message being read stays in place", async (t) => {
  const page = await openPage(t, { width: 1440, height: 420 }, false, { motion: true });
  await page.evaluate(() => {
    const view = document.querySelector("#super-thread").parentElement;
    view.dispatchEvent(new WheelEvent("wheel"));
    view.scrollTop = view.scrollHeight / 2;
  });
  await page.waitForTimeout(600);
  const reading = () => page.evaluate(() => {
    const view = document.querySelector("#super-thread").parentElement.getBoundingClientRect();
    window.__row ||= [...document.querySelectorAll("#super-thread > *")].find((row) => row.getBoundingClientRect().bottom > view.top + 40);
    return { top: Math.round(window.__row.getBoundingClientRect().top), width: Math.round(view.width) };
  });
  await page.evaluate(() => {
    window.__skipped = 0;
    new MutationObserver((changes) => { window.__skipped += changes.length; }).observe(document.body, { subtree: true, attributeFilter: ["data-offscreen"] });
  });
  const before = await reading();
  const path = page.locator("#super-thread .fpath").first();
  await slide(page, () => path.evaluate((link) => link.click()));
  const beside = await reading();
  assert.ok(beside.width < before.width - 100, "the file column takes its room");
  assert.ok(Math.abs(beside.top - before.top) <= 1, `${before.top} -> ${beside.top}`);

  const grip = await page.locator("#fv-grip").boundingBox();
  await page.mouse.move(grip.x + grip.width / 2, 200);
  await page.mouse.down();
  await page.mouse.move(grip.x + 60, 200, { steps: 4 });
  await page.waitForFunction((width) => document.querySelector("#super-thread").parentElement.getBoundingClientRect().width > width + 20, beside.width);
  assert.ok(Math.abs((await reading()).top - before.top) <= 1);
  await page.mouse.up();
  await page.waitForTimeout(100);
  assert.ok(Math.abs((await reading()).top - before.top) <= 1);

  await slide(page, () => page.locator("#file-view [data-fv-close]:visible").click());
  assert.deepEqual(await reading(), before);
  assert.equal(await page.evaluate(() => window.__skipped), 0);
});

test("opening and closing a file again and again leaves the message being read where it was", async (t) => {
  const page = await openPage(t, { width: 1440, height: 420 }, false, { motion: true });
  // Rows have fractional heights and the page scrolls by whole pixels, so what
  // rounding leaves over depends on where the reader is.
  for (const place of [0.36, 0.42, 0.48, 0.54, 0.6]) {
    await page.evaluate((place) => {
      const view = document.querySelector("#super-thread").parentElement;
      view.dispatchEvent(new WheelEvent("wheel"));
      view.scrollTop = view.scrollHeight * place;
    }, place);
    await page.waitForTimeout(600);
    const top = () => page.evaluate(() => {
      const edge = document.querySelector("#super-thread").parentElement.getBoundingClientRect().top + 40;
      window.__row = window.__row?.isConnected && window.__row || [...document.querySelectorAll("#super-thread > *")].find((row) => row.getBoundingClientRect().bottom > edge);
      return Math.round(window.__row.getBoundingClientRect().top * 4) / 4;
    });
    await page.evaluate(() => { window.__row = null; });
    const tops = [await top()];
    for (let round = 0; round < 2; round++) {
      await slide(page, () => page.locator("#super-thread .fpath").first().evaluate((link) => link.click()));
      await slide(page, () => page.locator("#file-view [data-fv-close]:visible").click());
      tops.push(await top());
    }
    assert.deepEqual(tops, [tops[0], tops[0], tops[0]], `at ${place} of the chat`);
  }
});

test("a screen reader reaches every session and message of a page in use", async (t) => {
  const page = await openPage(t, { width: 1440, height: 420 }, false);
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("DOM.enable");
  await cdp.send("Accessibility.enable");
  // Rows in folded groups are not shown to anyone.
  await page.evaluate(() => document.querySelectorAll("#side-groups .item, #super-thread > .msg").forEach((row) => row.toggleAttribute("data-shown", row.checkVisibility())));
  const missing = async () => {
    const { nodes } = await cdp.send("Accessibility.getFullAXTree");
    const exposed = new Set(nodes.filter((node) => !node.ignored).map((node) => node.backendDOMNodeId));
    const { root } = await cdp.send("DOM.getDocument");
    const { nodeIds } = await cdp.send("DOM.querySelectorAll", { nodeId: root.nodeId, selector: "[data-shown]" });
    assert.ok(nodeIds.length > 10);
    let count = 0;
    for (const nodeId of nodeIds) if (!exposed.has((await cdp.send("DOM.describeNode", { nodeId })).node.backendNodeId)) count++;
    return count;
  };
  const before = await missing();
  await page.locator("#new-btn").click();
  await page.locator("#launch[open]").waitFor();
  await page.keyboard.press("Escape");
  await restored(page);
  assert.equal(before, 0);
  assert.equal(await missing(), 0);
});

test("the closed phone drawer is laid out, but cannot be seen, tapped or focused", async (t) => {
  const page = await openPage(t, { width: 390, height: 844 }, true);
  const drawer = () => page.evaluate(() => {
    const side = document.querySelector(".side"), box = side.getBoundingClientRect(), row = side.querySelector("#side-groups .item");
    row.focus();
    return {
      box: Math.round(box.width),
      rows: row.getBoundingClientRect().height > 0,
      seen: row.checkVisibility({ contentVisibilityAuto: true, opacityProperty: true }),
      hit: side.contains(document.elementFromPoint(box.left + box.width / 2, 300)),
      focus: side.contains(document.activeElement),
    };
  });
  assert.deepEqual(await drawer(), { box: 0, rows: true, seen: false, hit: false, focus: false });
  await page.locator("#v-duomu .d-head .back").click();
  await page.waitForFunction(() => document.querySelector(".main").inert);
  assert.deepEqual(await drawer(), { box: 312, rows: true, seen: true, hit: true, focus: true });
  await page.evaluate(() => { document.querySelector(".side-scroll").scrollTop = 120; });
  await page.locator("#mob-drawer-close").click();
  await page.waitForFunction(() => !document.querySelector(".main").inert);
  assert.deepEqual(await drawer(), { box: 0, rows: true, seen: false, hit: false, focus: false });
  assert.equal(await page.evaluate(() => document.querySelector(".side-scroll").scrollTop), 120);
});

test("the phone drawer blocks the page behind it only while it is open", async (t) => {
  const page = await openPage(t, { width: 390, height: 844 }, true);
  const inert = () => page.evaluate(() => document.querySelector(".main").inert);
  const waitInert = (want) => page.waitForFunction((want) => document.querySelector(".main").inert === want, want);
  const opener = page.locator("#v-duomu .d-head .back");

  const during = await page.evaluate(() => {
    document.querySelector("#v-duomu .d-head .back").click();
    return { open: document.body.classList.contains("mob-drawer-open"), scrim: !document.querySelector("#mob-drawer-scrim").hidden, inert: document.querySelector(".main").inert };
  });
  assert.deepEqual(during, { open: true, scrim: true, inert: true });
  await page.locator("#mob-drawer-close").click();
  await waitInert(false);
  await page.waitForFunction(() => document.activeElement === document.querySelector("#v-duomu .d-head .back"));

  // Closing and reopening in one go.
  await page.evaluate(() => { window.__app.openMobileDrawer(); window.__app.closeMobileDrawer(); });
  await page.waitForTimeout(200);
  assert.equal(await inert(), false);
  await opener.click();
  await waitInert(true);
  await page.evaluate(() => { window.__app.closeMobileDrawer(); window.__app.openMobileDrawer(); });
  await page.waitForTimeout(200);
  assert.equal(await inert(), true);
  await page.evaluate(() => { location.hash = "#/tasks"; });
  await waitInert(false);
});

test("a tap on the page right after the phone drawer closes is never lost", async (t) => {
  const page = await openPage(t, { width: 390, height: 844 }, true);
  const search = await page.locator("#super-search-btn").boundingBox();
  const at = { x: search.x + search.width / 2, y: search.y + search.height / 2 };
  for (const close of ["#mob-drawer-close", "#mob-drawer-scrim"]) {
    await page.locator("#v-duomu .d-head .back").click();
    await page.waitForFunction(() => document.querySelector(".main").inert);
    // In the same task as the close: no frame has passed yet.
    const reached = await page.evaluate(({ close, at }) => {
      document.querySelector(close).click();
      return !!document.elementFromPoint(at.x, at.y)?.closest("#super-search-btn");
    }, { close, at });
    assert.ok(reached, `the page takes taps as soon as ${close} is pressed`);
    await page.touchscreen.tap(at.x, at.y);
    await page.locator("#super-search[open]").waitFor();
    await page.keyboard.press("Escape");
    await page.locator("#super-search").waitFor({ state: "hidden" });
  }
});

test("a sidebar that is away takes no room and neither Tab nor a screen reader gets into it", async (t) => {
  for (const viewport of [{ width: 390, height: 844 }, { width: 710, height: 780 }, { width: 844, height: 390 }]) {
    const page = await openPage(t, viewport, true);
    const name = `${viewport.width}x${viewport.height}`;
    assert.equal(await page.evaluate(() => document.querySelector(".side").getBoundingClientRect().width), 0, name);
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("DOM.enable");
    await cdp.send("Accessibility.enable");
    const { result } = await cdp.send("Runtime.evaluate", { expression: 'document.querySelector(".side")' });
    const { node } = await cdp.send("DOM.describeNode", { objectId: result.objectId, depth: -1 });
    const inside = new Set(), add = (part) => { inside.add(part.backendNodeId); part.children?.forEach(add); };
    add(node);
    assert.ok(inside.size > 100);
    const { nodes } = await cdp.send("Accessibility.getFullAXTree");
    assert.deepEqual(nodes.filter((node) => !node.ignored && inside.has(node.backendDOMNodeId)).map((node) => node.name?.value), [], name);
    await page.evaluate(() => document.activeElement?.blur());
    for (let i = 0; i < 25; i++) {
      await page.keyboard.press("Tab");
      assert.equal(await page.evaluate(() => !!document.activeElement.closest(".side")), false, `${name}: Tab ${i + 1}`);
    }
    await page.context().close();
  }
});
