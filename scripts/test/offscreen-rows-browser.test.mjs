// Accessibility and closed phone drawer invariants (off-screen row skipping reverted).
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
  assert.equal(await page.locator("[data-offscreen]").count(), 0);
  await page.keyboard.press("Escape");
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
