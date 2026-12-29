// The knowledge map's topics view in a real browser: double click, arrow keys and focus across redraws, the view
// switch, the panel's width threshold and the phone toggle target, on docs/demo. Opt-in: set COLLIE_TEST_PLAYWRIGHT
// to the playwright package (and COLLIE_TEST_CHROMIUM to a browser binary if needed).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const playwrightPath = process.env.COLLIE_TEST_PLAYWRIGHT;
const cpuThrottle = Number(process.env.COLLIE_TEST_CPU_THROTTLE || 0);

async function withPage(browser, options, fn) {
  const { context, page } = await openDemoPage(browser, { hash: "#/auto/kb/map", ...options });
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  try {
    if (cpuThrottle > 1) {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Emulation.setCPUThrottlingRate", { rate: cpuThrottle });
    }
    await page.waitForSelector("svg[data-map] [data-kbm-node]");
    await fn(page);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
}

const expanded = (page, id) => page.getAttribute(`[data-kbm-node="${id}"]`, "aria-expanded");
const focusedId = (page) => page.evaluate(() => document.activeElement?.getAttribute("data-kbm-node") || document.activeElement?.tagName);

async function closedBySide(page) {
  return page.$$eval('[data-kbm-toggle][aria-label^="展开"]', (els) => {
    const right = [], left = [];
    for (const el of els) {
      const tid = el.dataset.kbmToggle;
      const nd = document.querySelector(`[data-kbm-node="${tid}"] rect`);
      const br = el.querySelector("rect:not(.kbm-toggle-hit)");
      (br.getBoundingClientRect().left > nd.getBoundingClientRect().left ? right : left).push(tid);
    }
    return { right, left };
  });
}

async function tapButtonAt(page, tid, frac) {
  const rect = page.locator(`[data-kbm-toggle="${tid}"] rect:not(.kbm-toggle-hit)`);
  await rect.scrollIntoViewIfNeeded();
  const b = await rect.boundingBox();
  const before = await expanded(page, tid);
  await page.touchscreen.tap(b.x + b.width * frac, b.y + b.height / 2);
  const after = await expanded(page, tid);
  assert.notEqual(after, before, `toggle ${tid} at ${Math.round(frac * 100)}% width should flip from ${before}`);
}

async function assertFastDoubleTap(page, tid, frac, label) {
  const rect = page.locator(`[data-kbm-toggle="${tid}"] rect:not(.kbm-toggle-hit)`);
  await rect.scrollIntoViewIfNeeded();
  const b = await rect.boundingBox();
  const start = await expanded(page, tid);
  await page.evaluate(({ targetId, initial }) => {
    window.__kbmSeq = [initial];
    const host = document.querySelector("#kb-map-inner");
    window.__kbmObs?.disconnect();
    window.__kbmObs = new MutationObserver(() => {
      const cur = document.querySelector(`[data-kbm-node="${targetId}"]`)?.getAttribute("aria-expanded");
      if (cur && cur !== window.__kbmSeq[window.__kbmSeq.length - 1]) window.__kbmSeq.push(cur);
    });
    window.__kbmObs.observe(host, { childList: true });
  }, { targetId: tid, initial: start });
  const x = b.x + b.width * frac, y = b.y + b.height / 2;
  await page.touchscreen.tap(x, y);
  await page.touchscreen.tap(x, y);
  const seq = await page.evaluate(() => { window.__kbmObs?.disconnect(); return window.__kbmSeq; });
  const flipped = start === "true" ? "false" : "true";
  assert.deepEqual(seq, [start, flipped, start], `${label} (${tid} at ${Math.round(frac * 100)}%) should toggle twice`);
}

async function assertMidSlideTap(page, cdp, label) {
  const ids = await page.evaluate(() => {
    const idOf = (name) => document.querySelector(`[data-kbm-node][aria-label="${name}"]`)?.dataset.kbmNode;
    return {
      child1: idOf("状态保存 · 2"),
      child2: idOf("手机 · 2"),
      trigger: idOf("导航折叠 · 4"),
      target: idOf("口径 · 2"),
      neighbor: idOf("刷新 · 1"),
    };
  });
  assert.ok(ids.child1 && ids.child2 && ids.trigger && ids.target && ids.neighbor, `${label}: slide fixtures exist`);
  // Expand children under trigger while reduced-motion is still on so collapsing trigger causes a large slide.
  if (await expanded(page, ids.child1) !== "true") await page.locator(`[data-kbm-node="${ids.child1}"]`).press("ArrowRight");
  if (await expanded(page, ids.child2) !== "true") await page.locator(`[data-kbm-node="${ids.child2}"]`).press("ArrowRight");
  await page.emulateMedia({ reducedMotion: "no-preference" });
  await page.locator(`[data-kbm-toggle="${ids.target}"] rect:not(.kbm-toggle-hit)`).scrollIntoViewIfNeeded();
  // Trigger the 0.32s collapse transition and read target's starting position in the same turn.
  const pt = await page.evaluate(({ trigger, target }) => {
    const tg = document.querySelector(`[data-kbm-toggle="${trigger}"] rect:not(.kbm-toggle-hit)`);
    tg.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 0 }));
    const b = document.querySelector(`[data-kbm-toggle="${target}"] rect:not(.kbm-toggle-hit)`).getBoundingClientRect();
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 };
  }, ids);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: pt.x, y: pt.y, id: 1 }] });
  await page.waitForTimeout(200);
  const underAtRelease = await page.evaluate(([x, y]) => document.elementsFromPoint(x, y)
    .map((e) => e.closest?.("[data-kbm-toggle]")?.dataset.kbmToggle)
    .find(Boolean) || "", [pt.x, pt.y]);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  await page.waitForTimeout(60);
  assert.equal(underAtRelease, ids.neighbor, `${label}: neighbor should slide under the pressed point before release`);
  assert.equal(await expanded(page, ids.target), "true", `${label}: mid-slide tap toggles the node pressed at pointerdown`);
  assert.equal(await expanded(page, ids.neighbor), "false", `${label}: neighbor sliding under the old point is never toggled`);
}

test("topics map keeps nodes, focus and the view across clicks, keys and the view switch", { skip: !playwrightPath, timeout: 120000 }, async () => {
  const { chromium } = createRequire(import.meta.url)(playwrightPath);
  const browser = await chromium.launch({ headless: true, executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  try {
    await withPage(browser, { width: 1440, height: 900 }, async (page) => {
      // Open the first closed subtopic, then a double click on it closes it and another opens it again.
      const toggle = page.locator('[data-kbm-toggle][aria-label^="展开"]').first();
      const id = await toggle.getAttribute("data-kbm-toggle");
      await toggle.click();
      assert.equal(await expanded(page, id), "true");
      // Mouse drag starting on the toggle pans the canvas without toggling.
      const dBtn = await toggle.locator("rect:not(.kbm-toggle-hit)").boundingBox();
      await page.mouse.move(dBtn.x + dBtn.width / 2, dBtn.y + dBtn.height / 2);
      await page.mouse.down();
      await page.mouse.move(dBtn.x + dBtn.width / 2 - 24, dBtn.y + dBtn.height / 2, { steps: 4 });
      await page.mouse.up();
      assert.equal(await expanded(page, id), "true", "mouse drag on desktop must not toggle");
      await page.dblclick(`[data-kbm-node="${id}"]`);
      assert.equal(await expanded(page, id), "false", "a double click on an open subtopic closes it");
      await page.dblclick(`[data-kbm-node="${id}"]`);
      assert.equal(await expanded(page, id), "true");
      assert.equal(await page.getAttribute(`[data-kbm-node="${id}"]`, "aria-pressed"), "true", "and selects it");

      // Left closes, Right opens again, and the focus stays on the node through both redraws.
      await page.focus(`[data-kbm-node="${id}"]`);
      await page.keyboard.press("ArrowLeft");
      assert.equal(await expanded(page, id), "false");
      assert.equal(await focusedId(page), id);
      await page.keyboard.press("ArrowRight");
      assert.equal(await expanded(page, id), "true");
      assert.equal(await focusedId(page), id);

      // Picking the view shown keeps the zoom; leaving and coming back starts with the root selected.
      await page.click("#kb-z-in");
      const zoom = await page.textContent("#kb-zoom-label");
      await page.click('[data-kb-map-mode="topics"]');
      assert.equal(await page.textContent("#kb-zoom-label"), zoom);
      assert.equal(await page.getAttribute(`[data-kbm-node="${id}"]`, "aria-pressed"), "true");
      await page.click('[data-kb-map-mode="tree"]');
      await page.click('[data-kb-map-mode="topics"]');
      await page.waitForSelector("svg[data-map] [data-kbm-node]");
      assert.equal(await page.locator('svg[data-map] [aria-pressed="true"]').count(), 1);
      assert.match(await page.locator('svg[data-map] [aria-pressed="true"]').getAttribute("aria-label"), / · /);
      assert.equal(await page.locator(`[data-kbm-node="${id}"][aria-pressed="true"]`).count(), 0);
    });

    await withPage(browser, { width: 900, height: 800 }, async (page) => {
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector("#kb-map-inspector")).display), "none", "no panel below 1024px");
    });

    await withPage(browser, { width: 390, height: 844, mobile: true }, async (page) => {
      const sizes = await page.$$eval("[data-kbm-toggle] .kbm-toggle-hit", (els) => els.map((e) => { const r = e.getBoundingClientRect(); return [r.width, r.height]; }));
      assert.ok(sizes.length);
      for (const [w, h] of sizes) assert.ok(w >= 43.5 && h >= 43.5, `toggle target ${w}×${h}`);
      // A tap on a toggle's button toggles it; a tap just off the button, on its own node's shape, picks the node.
      const toggle = page.locator('[data-kbm-toggle][aria-label^="展开"]').first();
      const id = await toggle.getAttribute("data-kbm-toggle");
      await toggle.locator("rect:not(.kbm-toggle-hit)").tap();
      assert.equal(await expanded(page, id), "true");
      const node = await page.locator(`[data-kbm-node="${id}"] rect`).first().boundingBox();
      const button = await toggle.locator("rect:not(.kbm-toggle-hit)").boundingBox();
      const onNode = button.x > node.x ? node.x + node.width - 2 : node.x + 2;
      await page.touchscreen.tap(onNode, node.y + node.height / 2);
      assert.equal(await expanded(page, id), "true");
      assert.equal(await page.getAttribute(`[data-kbm-node="${id}"]`, "aria-pressed"), "true");

      // Reset the first toggle to closed, then test left (10%), middle (50%) and right (90%) on right & left branches.
      await page.locator(`[data-kbm-node="${id}"]`).press("ArrowLeft");
      assert.equal(await expanded(page, id), "false");
      const { right, left } = await closedBySide(page);
      assert.ok(right.length >= 2 && left.length >= 1, `expected closed toggles on both sides, got R=${right.length} L=${left.length}`);
      const secondRight = right.find((x) => x !== id);
      assert.ok(secondRight, "expected a second closed toggle on the right side");
      const firstLeft = left[0];
      for (const tid of [id, secondRight, firstLeft]) {
        for (const frac of [0.1, 0.5, 0.9]) {
          await tapButtonAt(page, tid, frac);
          assert.equal(await expanded(page, tid), "true", `expand ${tid} at ${Math.round(frac * 100)}%`);
          await tapButtonAt(page, tid, frac);
          assert.equal(await expanded(page, tid), "false", `collapse ${tid} at ${Math.round(frac * 100)}%`);
        }
      }
      await assertFastDoubleTap(page, id, 0.1, "portrait right fast double tap");
      await assertFastDoubleTap(page, firstLeft, 0.9, "portrait left fast double tap");

      // Drag, pinch zoom, second finger and long press starting on a +N toggle must never toggle it.
      const cdp = await page.context().newCDPSession(page);
      const btnCenter = async (tid) => {
        const rect = page.locator(`[data-kbm-toggle="${tid}"] rect:not(.kbm-toggle-hit)`);
        await rect.scrollIntoViewIfNeeded();
        const b = await rect.boundingBox();
        return { x: b.x + b.width * 0.5, y: b.y + b.height / 2 };
      };
      // 1) Drag (pan) starting on the toggle
      let p = await btnCenter(id);
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y, id: 1 }] });
      for (let i = 1; i <= 5; i++) {
        await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x: p.x - i * 8, y: p.y, id: 1 }] });
      }
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await page.waitForTimeout(60);
      assert.equal(await expanded(page, id), "false", "touch drag on toggle must not expand");

      // 2) Pinch zoom with first finger on the toggle
      p = await btnCenter(id);
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y, id: 1 }] });
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y, id: 1 }, { x: p.x + 50, y: p.y + 50, id: 2 }] });
      await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [{ x: p.x - 15, y: p.y - 15, id: 1 }, { x: p.x + 80, y: p.y + 80, id: 2 }] });
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [{ x: p.x - 15, y: p.y - 15, id: 1 }] });
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await page.waitForTimeout(60);
      assert.equal(await expanded(page, id), "false", "pinch zoom on toggle must not expand");

      // 3) Second finger touching down (both release orders) must not expand
      for (const releaseFirstFirst of [false, true]) {
        p = await btnCenter(id);
        await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y, id: 1 }] });
        await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y, id: 1 }, { x: p.x + 40, y: p.y + 70, id: 2 }] });
        await cdp.send("Input.dispatchTouchEvent", {
          type: "touchEnd",
          touchPoints: [releaseFirstFirst ? { x: p.x + 40, y: p.y + 70, id: 2 } : { x: p.x, y: p.y, id: 1 }],
        });
        await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
        await page.waitForTimeout(60);
        assert.equal(await expanded(page, id), "false", `second finger (releaseFirstFirst=${releaseFirstFirst}) must not expand`);
      }

      // 4) Long press (>= 500ms) on the toggle must not expand
      p = await btnCenter(id);
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: p.x, y: p.y, id: 1 }] });
      await page.waitForTimeout(560);
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await page.waitForTimeout(60);
      assert.equal(await expanded(page, id), "false", "long press on toggle must not expand");

      // A normal tap right after those gestures still expands cleanly.
      await tapButtonAt(page, id, 0.1);
      assert.equal(await expanded(page, id), "true", "normal tap after rejected gestures still expands");

      // 5) Mid-slide animation press (reducedMotion off): pressing a sliding node must never flip its neighbor.
      await assertMidSlideTap(page, cdp, "portrait 390x844");
    });

    await withPage(browser, { width: 844, height: 390, mobile: true }, async (page) => {
      const { right, left } = await closedBySide(page);
      assert.ok(right.length >= 1 && left.length >= 1, `landscape expected toggles on both sides, got R=${right.length} L=${left.length}`);
      for (const tid of [right[0], left[0]]) {
        for (const frac of [0.1, 0.5, 0.9]) {
          await tapButtonAt(page, tid, frac);
          assert.equal(await expanded(page, tid), "true", `landscape expand ${tid} at ${Math.round(frac * 100)}%`);
          await tapButtonAt(page, tid, frac);
          assert.equal(await expanded(page, tid), "false", `landscape collapse ${tid} at ${Math.round(frac * 100)}%`);
        }
      }
      await assertFastDoubleTap(page, right[0], 0.9, "landscape right fast double tap");
      await assertFastDoubleTap(page, left[0], 0.1, "landscape left fast double tap");
      const cdp = await page.context().newCDPSession(page);
      await assertMidSlideTap(page, cdp, "landscape 844x390");
    });
  } finally {
    await browser.close();
  }
});

for (const viewport of [
  { width: 1440, height: 900 },
  { width: 390, height: 844, mobile: true },
]) {
  test(`topics map retries a partial portrait response at ${viewport.width}px`,
    { skip: !playwrightPath, timeout: 20000 }, async (t) => {
      const { chromium } = createRequire(import.meta.url)(playwrightPath);
      const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
      try {
        const { page } = await openDemoPage(browser, viewport);
        page.setDefaultTimeout(3500);
        const errors = [];
        page.on("pageerror", (error) => errors.push(error.message));
        page.on("console", (event) => { if (event.type() === "error") errors.push(event.text()); });
        const portraitPath = "/icon-512.png?portrait-fixture";
        await page.evaluate((avatarURL) => {
          const fetchDemo = window.fetch;
          let reads = 0;
          window.fetch = async (input, options) => {
            const response = await fetchDemo(input, options);
            if (new URL(input, location.href).pathname !== "/api/kb/map") return response;
            const data = await response.json();
            document.body.dataset.mapFixtureReads = String(++reads);
            const source = data.topics[0].links[0];
            source.portrait = reads === 1 ? {} : { avatar: avatarURL, chat_kind: "group" };
            return new Response(JSON.stringify({ ...data, ...(reads === 1 ? { partial: true } : {}) }), {
              status: 200, headers: { "Content-Type": "application/json" },
            });
          };
          location.hash = "#/auto/kb/map";
        }, portraitPath);

        const selectPoint = async () => {
          const group = page.locator('[data-kbm-node][aria-label="判定 · 2"]');
          await group.press("ArrowRight");
          const point = page.locator('[data-kbm-node][aria-label$="：置顶档案不淡出"], [data-kbm-node][aria-label$=": 置顶档案不淡出"]');
          await point.press("Enter");
          await point.waitFor({ state: "visible" });
          assert.equal(await point.getAttribute("aria-pressed"), "true");
          await page.locator(".kbm-point-h").getByText("置顶档案不淡出", { exact: true }).waitFor({ state: "attached" });
          assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
        };
        const switchMode = (mode) => page.locator(`[data-kb-map-mode="${mode}"]`).click();
        const avatarSelector = `.kbm-sources .inbox-ava img[src="${portraitPath}"]`;
        const avatar = page.locator(avatarSelector);
        await selectPoint();
        assert.equal(await avatar.count(), 0);
        await switchMode("tree");
        await switchMode("topics");
        await selectPoint();
        if (viewport.mobile) {
          await page.locator("#kb-map-inspector").waitFor({ state: "hidden" });
          await avatar.waitFor({ state: "attached" });
        } else {
          await avatar.waitFor({ state: "visible" });
          await page.waitForFunction((selector) => document.querySelector(selector)?.naturalWidth > 0, avatarSelector);
        }
        await switchMode("tree");
        await switchMode("topics");
        await selectPoint();
        assert.equal(await page.locator("body").getAttribute("data-map-fixture-reads"), "2");
        assert.equal(await avatar.count(), 1);
        assert.deepEqual(errors, []);
        t.diagnostic(`visible knowledge point, ${viewport.mobile ? "restored avatar markup in the hidden inspector" : "visible decoded avatar"}, two requests, 0 errors and 0 overflow`);
      } finally {
        await browser.close();
      }
    });
}
