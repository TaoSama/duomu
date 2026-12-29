// Headless browser regressions for UI audit Batch 6 (R1 + R2 review fixes):
// - P1-1: touch tap outside ANY popup menu (#ctx-pop, #proj-more-pop, #duomu-menu,
//   .prompt-btn-ctx-menu, .bm-pop, .kb-more-menu) closes the menu WITHOUT triggering
//   controls underneath ("允许", "问 Duomu", links, another row, topbar "..."); second tap acts.
// - P1-2: touch tap on Send button (which fires on pointerup in app-mobile-send-tap.js)
//   while a menu is open after typing closes the menu WITHOUT sending; second tap sends.
// - P1-3: desktop mouse (single-click outside acts immediately, right-click switches #ctx-pop,
//   wheel scrolls conversation), keyboard Enter (detail===0), foldable #proj-more-pop scroll,
//   and touch bookmark swipe-scroll all preserve main's behavior unchanged.
// - #34: mobile empty workbench "添加模块" stays 34px (not 44px) on portrait and landscape.
// - #32: pause/resume menu item swaps pause <-> play icon across ZH/EN.
// Supports Chromium (default, CI, real CDP touch events) and WebKit (COLLIE_TEST_BROWSER=webkit).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const engine = process.env.COLLIE_TEST_BROWSER || "chromium";
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const pw = createRequire(import.meta.url)(playwright);
  const options = engine === "webkit"
    ? { executablePath: process.env.COLLIE_TEST_WEBKIT || undefined }
    : { headless: true, args: ["--no-sandbox"], executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined };
  browser = await pw[engine].launch(options);
});

after(async () => {
  await browser?.close();
});

async function withDemo({ hash = "#/collie", width = 884, height = 1104, mobile = true, lang = "zh", theme = "light" }, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.addInitScript(({ lg, th }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.setItem("duomu.theme", JSON.stringify(th));
      localStorage.removeItem("duomu.skin");
      window.__duomuTestES = [];
      let wrappedES = window.EventSource;
      Object.defineProperty(window, "EventSource", {
        configurable: true,
        get() { return wrappedES; },
        set(Ctor) {
          if (typeof Ctor === "function" && Ctor.prototype && typeof Ctor.prototype.emit === "function" && !Ctor.__duomuWrapped) {
            const origEmit = Ctor.prototype.emit;
            Ctor.prototype.emit = function (type, data) {
              if (type === "super") window.__duomuLastSuper = data;
              return origEmit.call(this, type, data);
            };
            const ProxyES = new Proxy(Ctor, {
              construct(target, args, newTarget) {
                const inst = Reflect.construct(target, args, newTarget);
                window.__duomuTestES.push(inst);
                return inst;
              },
            });
            ProxyES.__duomuWrapped = true;
            wrappedES = ProxyES;
          } else {
            wrappedES = Ctor;
          }
        },
      });
    }, { lg: lang, th: theme });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    await page.goto(origin + "/" + hash, { waitUntil: "networkidle" });
    await page.locator("#app").waitFor();
    await run(page, context);
    assert.deepEqual(errors, [], `unexpected page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

async function instrumentActions(page) {
  await page.evaluate(() => {
    window.__decideCalls = [];
    window.__sayCalls = [];
    const origFetch = window.fetch;
    window.fetch = async function (input, init) {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/super/decide")) {
        let body = null;
        try { body = init?.body ? JSON.parse(init.body) : null; } catch {}
        window.__decideCalls.push(body);
      }
      if (url.includes("/api/super/say")) {
        let body = null;
        try { body = init?.body ? JSON.parse(init.body) : null; } catch {}
        window.__sayCalls.push(body);
      }
      return origFetch.apply(this, arguments);
    };
  });
}

async function realTouchLongPress(page, x, y, holdMs = 580) {
  if (engine === "chromium") {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: [{ x: Math.round(x), y: Math.round(y), id: 1, radiusX: 10, radiusY: 10, force: 1 }],
    });
    await page.waitForTimeout(holdMs);
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await cdp.detach();
  } else {
    await page.evaluate(({ cx, cy }) => {
      const el = document.elementFromPoint(cx, cy);
      el?.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, pointerType: "touch", clientX: cx, clientY: cy, isPrimary: true }));
    }, { cx: x, cy: y });
    await page.waitForTimeout(holdMs);
    await page.evaluate(({ cx, cy }) => {
      const el = document.elementFromPoint(cx, cy);
      el?.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, cancelable: true, pointerType: "touch", clientX: cx, clientY: cy, isPrimary: true }));
    }, { cx: x, cy: y });
  }
  await page.waitForTimeout(160);
}

async function realTouchTap(page, x, y) {
  if (engine === "chromium") {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: [{ x: Math.round(x), y: Math.round(y), id: 2, radiusX: 8, radiusY: 8, force: 1 }],
    });
    await page.waitForTimeout(35);
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await cdp.detach();
  } else {
    await page.touchscreen.tap(Math.round(x), Math.round(y));
  }
  await page.waitForTimeout(180);
}

async function realTouchDriftedTap(page, x, y, dx = 12, dy = 0) {
  if (engine === "chromium") {
    const cdp = await page.context().newCDPSession(page);
    const x0 = Math.round(x);
    const y0 = Math.round(y);
    const x1 = Math.round(x + dx);
    const y1 = Math.round(y + dy);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: [{ x: x0, y: y0, id: 4, radiusX: 8, radiusY: 8, force: 1 }],
    });
    await page.waitForTimeout(20);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchMove",
      touchPoints: [{ x: x1, y: y1, id: 4, radiusX: 8, radiusY: 8, force: 1 }],
    });
    await page.waitForTimeout(20);
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await cdp.detach();
  } else {
    await page.evaluate(({ cx, cy, ddx, ddy }) => {
      const el = document.elementFromPoint(cx, cy);
      if (!el) return;
      el.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, pointerType: "touch", pointerId: 4, clientX: cx, clientY: cy, isPrimary: true }));
      el.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, cancelable: true, pointerType: "touch", pointerId: 4, clientX: cx + ddx, clientY: cy + ddy, isPrimary: true }));
      el.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, cancelable: true, pointerType: "touch", pointerId: 4, clientX: cx + ddx, clientY: cy + ddy, isPrimary: true }));
      el.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true, detail: 1, clientX: cx + ddx, clientY: cy + ddy }));
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1, clientX: cx + ddx, clientY: cy + ddy }));
    }, { cx: x, cy: y, ddx: dx, ddy: dy });
  }
  await page.waitForTimeout(180);
}

async function realTouchSwipe(page, x, y0, y1, steps = 8) {
  if (engine === "chromium") {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: [{ x: Math.round(x), y: Math.round(y0), id: 3, radiusX: 8, radiusY: 8, force: 1 }],
    });
    for (let i = 1; i <= steps; i++) {
      const yi = y0 + ((y1 - y0) * i) / steps;
      await cdp.send("Input.dispatchTouchEvent", {
        type: "touchMove",
        touchPoints: [{ x: Math.round(x), y: Math.round(yi), id: 3, radiusX: 8, radiusY: 8, force: 1 }],
      });
      await page.waitForTimeout(15);
    }
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await cdp.detach();
  } else {
    await page.evaluate(({ cx, sy, ey }) => {
      const el = document.elementFromPoint(cx, sy);
      el?.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, pointerType: "touch", pointerId: 3, clientX: cx, clientY: sy, isPrimary: true }));
      el?.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, cancelable: true, pointerType: "touch", pointerId: 3, clientX: cx, clientY: ey, isPrimary: true }));
      el?.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, cancelable: true, pointerType: "touch", pointerId: 3, clientX: cx, clientY: ey, isPrimary: true }));
    }, { cx: x, sy: y0, ey: y1 });
  }
  await page.waitForTimeout(180);
}

async function findAllowButtonPoint(page) {
  const allowBtn = page.locator('#super-thread button:has-text("允许")').first();
  await allowBtn.waitFor({ state: "visible" });
  await allowBtn.evaluate((el) => el.scrollIntoView({ block: "center" }));
  await page.waitForTimeout(80);
  const box = await allowBtn.boundingBox();
  assert.ok(box && box.width > 0 && box.height > 0, "Allow decision button must have a visible bounding box");
  return { x: box.x + box.width / 2, y: box.y + box.height / 2, box };
}

test("P1-1 (#30): unfolded foldable long-press dismiss tap on '允许' only closes menu without dimming; second tap submits", async () => {
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    await page.locator("#v-duomu .sidebar-toggle").tap();
    await page.locator(".side").waitFor({ state: "visible" });
    const row = page.locator("#side-groups .item[data-row]").first();
    await row.waitFor({ state: "visible" });
    await findAllowButtonPoint(page);
    const rowBox = await row.boundingBox();

    await realTouchLongPress(page, rowBox.x + 60, rowBox.y + rowBox.height / 2);

    const openState = await page.evaluate(() => {
      const pop = document.getElementById("ctx-pop");
      const back = document.getElementById("ctx-back");
      const pr = pop.getBoundingClientRect();
      return {
        popOpen: !pop.hidden,
        centered: pop.classList.contains("center"),
        backHidden: back.hidden,
        popLeft: pr.left,
        popRight: pr.right,
      };
    });
    assert.equal(openState.popOpen, true, "long-press must open #ctx-pop and keep it open after finger lift");
    assert.equal(openState.centered, false, "unfolded foldable must not center #ctx-pop");
    assert.equal(openState.backHidden, true, "unfolded foldable must not dim page or block scroll with #ctx-back");
    assert.ok(openState.popLeft >= rowBox.x + rowBox.width - 10, "menu anchors beside the held row");

    const pt = await findAllowButtonPoint(page);
    await realTouchTap(page, pt.x, pt.y);
    const afterFirstTap = await page.evaluate(() => ({
      popHidden: document.getElementById("ctx-pop").hidden,
      calls: window.__decideCalls.slice(),
    }));
    assert.equal(afterFirstTap.popHidden, true, "first outside tap closes #ctx-pop");
    assert.equal(afterFirstTap.calls.length, 0, `first outside tap must NOT submit '允许', got: ${JSON.stringify(afterFirstTap.calls)}`);

    const pt2 = await findAllowButtonPoint(page);
    await realTouchTap(page, pt2.x, pt2.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
    const calls = await page.evaluate(() => window.__decideCalls);
    assert.equal(calls[0]?.choice, "允许");
  });
});

test("P1-1 (#30): unfolded foldable dismiss tap on another session row or topbar '...' never triggers them", async () => {
  await withDemo({ hash: "#/collie", width: 800, height: 680, mobile: true, lang: "zh" }, async (page) => {
    await page.locator("#v-duomu .sidebar-toggle").tap();
    await page.locator(".side").waitFor({ state: "visible" });
    const rows = page.locator("#side-groups .item[data-row]");
    await rows.nth(1).waitFor({ state: "visible" });
    await rows.nth(1).scrollIntoViewIfNeeded();
    await page.waitForTimeout(80);
    const row0Box = await rows.nth(0).boundingBox();
    const row1Box = await rows.nth(1).boundingBox();

    await realTouchLongPress(page, row0Box.x + 50, row0Box.y + row0Box.height / 2);
    assert.equal(await page.evaluate(() => document.getElementById("ctx-pop").hidden), false);

    await realTouchTap(page, row1Box.x + 50, row1Box.y + row1Box.height / 2);
    const afterRowTap = await page.evaluate(() => ({
      popHidden: document.getElementById("ctx-pop").hidden,
      hash: location.hash,
    }));
    assert.equal(afterRowTap.popHidden, true);
    assert.equal(afterRowTap.hash, "#/collie", "tapping another session row to dismiss must NOT navigate");

    await realTouchLongPress(page, row0Box.x + 50, row0Box.y + row0Box.height / 2);
    assert.equal(await page.evaluate(() => document.getElementById("ctx-pop").hidden), false);
    const moreBtnBox = await page.locator('[data-menu="duomu-menu"]').boundingBox();
    await realTouchTap(page, moreBtnBox.x + moreBtnBox.width / 2, moreBtnBox.y + moreBtnBox.height / 2);
    const afterMoreTap = await page.evaluate(() => ({
      popHidden: document.getElementById("ctx-pop").hidden,
      duomuMenuHidden: document.getElementById("duomu-menu").hidden,
    }));
    assert.equal(afterMoreTap.popHidden, true);
    assert.equal(afterMoreTap.duomuMenuHidden, true, "dismiss tap on topbar '...' must NOT open #duomu-menu");
  });
});

test("P1-1 (R2): KB detail '...' menu (.kb-more-menu) touch tap outside on '问 Duomu' only closes menu; second tap triggers", async () => {
  for (const vp of [
    { name: "foldable-884", width: 884, height: 1104 },
    { name: "phone-390", width: 390, height: 844 },
  ]) {
    await withDemo({ hash: "#/auto/kb", ...vp, mobile: true, lang: "zh" }, async (page) => {
      // Open first KB entry to reach detail view with [data-kb-more] and [data-kb-ask].
      const item = page.locator("#v-auto [data-kb-open], #v-auto .kb-row, #v-auto .kb-card").first();
      await item.waitFor({ state: "visible" });
      await item.tap();
      const moreBtn = page.locator("[data-kb-more]").first();
      await moreBtn.waitFor({ state: "visible" });
      const askBtn = page.locator("[data-kb-ask]").first();
      await askBtn.waitFor({ state: "visible" });

      await moreBtn.tap();
      await page.locator(".kb-more-menu").waitFor({ state: "visible" });
      const hashBefore = await page.evaluate(() => location.hash);
      const askBox = await askBtn.boundingBox();
      assert.ok(askBox && askBox.width > 0, `${vp.name}: [data-kb-ask] must be visible`);

      // Tap 1 on "问 Duomu": ONLY closes .kb-more-menu, stays on KB detail!
      await realTouchTap(page, askBox.x + askBox.width / 2, askBox.y + askBox.height / 2);
      const afterFirst = await page.evaluate(() => ({
        menuCount: document.querySelectorAll(".kb-more-menu").length,
        hash: location.hash,
      }));
      assert.equal(afterFirst.menuCount, 0, `${vp.name}: first outside tap closes .kb-more-menu`);
      assert.equal(afterFirst.hash, hashBefore, `${vp.name}: first outside tap must NOT trigger '问 Duomu' navigation`);

      // Tap 2 on "问 Duomu": now navigates to #/collie.
      await realTouchTap(page, askBox.x + askBox.width / 2, askBox.y + askBox.height / 2);
      await page.waitForFunction(() => location.hash === "#/collie");
    });
  }
});

test("P1-2 (R2): touch tap on Send button (pointerup) while prompt-btn, bookmark, or duomu menu is open closes menu WITHOUT sending; second tap sends", async () => {
  // 1) Prompt button context menu at 884x1104 and 390x844
  for (const vp of [
    { name: "foldable-884", width: 884, height: 1104 },
    { name: "phone-390", width: 390, height: 844 },
  ]) {
    await withDemo({ hash: "#/collie", ...vp, mobile: true, lang: "zh" }, async (page) => {
      await instrumentActions(page);
      const input = page.locator("#super-input");
      await input.waitFor({ state: "visible" });
      await input.fill("draft not ready yet");
      await input.focus();

      // Open prompt-button context menu via contextmenu event on a composer prompt button.
      const pb = page.locator("#super-composer [data-prompt-button]").first();
      await pb.waitFor({ state: "visible" });
      await pb.evaluate((el) => {
        const r = el.getBoundingClientRect();
        el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: r.left + 8, clientY: r.top + 8 }));
      });
      await page.locator(".prompt-btn-ctx-menu:not([hidden])").waitFor();

      const sendBox = await page.locator("#super-composer button.send").boundingBox();
      assert.ok(sendBox && sendBox.width > 0, `${vp.name}: send button must be visible`);

      // First touch tap on Send: MUST only close prompt-btn menu, ZERO /api/super/say!
      await realTouchTap(page, sendBox.x + sendBox.width / 2, sendBox.y + sendBox.height / 2);
      const afterFirst = await page.evaluate(() => ({
        menuHidden: document.querySelector(".prompt-btn-ctx-menu")?.hidden,
        sayCount: window.__sayCalls.length,
        draft: document.getElementById("super-input")?.value,
      }));
      assert.equal(afterFirst.menuHidden, true, `${vp.name}: first tap on Send closes .prompt-btn-ctx-menu`);
      assert.equal(afterFirst.sayCount, 0, `${vp.name}: first tap on Send must NOT send message`);
      assert.equal(afterFirst.draft, "draft not ready yet", `${vp.name}: draft must remain untouched`);

      // Second touch tap on Send: sends the message!
      await realTouchTap(page, sendBox.x + sendBox.width / 2, sendBox.y + sendBox.height / 2);
      await page.waitForFunction(() => window.__sayCalls.length === 1);
    });
  }

  // 2) Bookmark popover (.bm-pop) opened immediately after typing at 390x844
  await withDemo({ hash: "#/collie", width: 390, height: 844, mobile: true, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    // e109 is already saved as a bookmark in demo.js; tap its message body (avoiding links) to reveal mobile .msg-acts.
    const msg = page.locator('#super-thread .msg[data-id="e109"], #super-thread [data-id="e109"] .msg').first();
    await msg.waitFor({ state: "visible" });
    await msg.evaluate((node) => node.scrollIntoView({ block: "center" }));
    if (!(await msg.evaluate((node) => node.classList.contains("show-time")))) {
      await msg.tap({ position: { x: 12, y: 12 } });
    }
    const bmBtn = page.locator('#super-thread .bm-btn[data-bm-entry="e109"]').first();
    await bmBtn.waitFor({ state: "visible" });
    const input = page.locator("#super-input");
    await input.fill("bookmark menu draft");
    await input.focus();
    // Immediately open .bm-pop (within 400ms of focus so mobile-send-tap would otherwise fire on pointerup!).
    await bmBtn.tap();
    await page.locator(".menu.bm-pop").waitFor({ state: "visible" });

    const sendBox = await page.locator("#super-composer button.send").boundingBox();
    await realTouchTap(page, sendBox.x + sendBox.width / 2, sendBox.y + sendBox.height / 2);
    const afterFirst = await page.evaluate(() => ({
      bmCount: document.querySelectorAll(".menu.bm-pop").length,
      sayCount: window.__sayCalls.length,
      draft: document.getElementById("super-input")?.value,
    }));
    assert.equal(afterFirst.bmCount, 0, "first tap on Send closes .bm-pop");
    assert.equal(afterFirst.sayCount, 0, "first tap on Send with .bm-pop open must NOT send");
    assert.equal(afterFirst.draft, "bookmark menu draft");

    await realTouchTap(page, sendBox.x + sendBox.width / 2, sendBox.y + sendBox.height / 2);
    await page.waitForFunction(() => window.__sayCalls.length === 1);
  });

  // 3) #duomu-menu open while composer still has focus at 884x1104
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    await page.locator('[data-menu="duomu-menu"]').tap();
    await page.locator("#duomu-menu:not([hidden])").waitFor();
    await page.evaluate(() => {
      const ta = document.getElementById("super-input");
      ta.value = "duomu menu draft";
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      ta.focus();
    });
    const sendBox = await page.locator("#super-composer button.send").boundingBox();
    await realTouchTap(page, sendBox.x + sendBox.width / 2, sendBox.y + sendBox.height / 2);
    const afterFirst = await page.evaluate(() => ({
      menuHidden: document.getElementById("duomu-menu").hidden,
      sayCount: window.__sayCalls.length,
    }));
    assert.equal(afterFirst.menuHidden, true, "first tap on Send closes #duomu-menu");
    assert.equal(afterFirst.sayCount, 0, "first tap on Send with #duomu-menu open must NOT send");
  });
});

test("P1-1 (popup audit): touch tap outside #duomu-menu and #proj-more-pop never clicks through to '允许'", async () => {
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    const allow = await findAllowButtonPoint(page);
    await page.locator('[data-menu="duomu-menu"]').tap();
    await page.locator("#duomu-menu:not([hidden])").waitFor();

    await realTouchTap(page, allow.x, allow.y);
    assert.equal(await page.evaluate(() => document.getElementById("duomu-menu").hidden), true);
    assert.equal(await page.evaluate(() => window.__decideCalls.length), 0);

    // #proj-more-pop on foldable
    await page.locator("#v-duomu .sidebar-toggle").tap();
    await page.locator(".side").waitFor({ state: "visible" });
    const projMore = page.locator("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]").first();
    await projMore.waitFor({ state: "visible" });
    await projMore.tap();
    await page.locator("#proj-more-pop:not([hidden])").waitFor();
    assert.equal(await page.evaluate(() => document.getElementById("proj-more-back").hidden), true,
      "foldable #proj-more-pop must not mount blocking #proj-more-back");

    const allow2 = await findAllowButtonPoint(page);
    await realTouchTap(page, allow2.x, allow2.y);
    assert.equal(await page.evaluate(() => document.getElementById("proj-more-pop").hidden), true);
    assert.equal(await page.evaluate(() => window.__decideCalls.length), 0);

    // Second tap submits
    const allow3 = await findAllowButtonPoint(page);
    await realTouchTap(page, allow3.x, allow3.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
  });
});

test("P1-3 (R2): desktop mouse, right-click switch, wheel scroll, keyboard Enter, foldable scroll, and bookmark swipe preserve main behavior", async () => {
  // 1) Desktop 1440x900 mouse + keyboard parity with main
  await withDemo({ hash: "#/collie", width: 1440, height: 900, mobile: false, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    const rows = page.locator("#side-groups .item[data-row]");
    await rows.nth(1).waitFor({ state: "visible" });

    // Right-click row 0 (near right edge so #ctx-pop opens to the right and doesn't cover row 1's left side)
    // -> right-click row 1 switches #ctx-pop to row 1 (does NOT just close it!).
    await rows.nth(0).click({ button: "right", position: { x: 180, y: 16 } });
    await page.locator("#ctx-pop:not([hidden])").waitFor();
    const head0 = await page.locator("#ctx-pop .ph").textContent();
    await rows.nth(1).click({ button: "right", position: { x: 24, y: 16 } });
    await page.waitForTimeout(80);
    const afterRightSwitch = await page.evaluate(() => ({
      hidden: document.getElementById("ctx-pop").hidden,
      head: document.querySelector("#ctx-pop .ph")?.textContent || "",
    }));
    assert.equal(afterRightSwitch.hidden, false, "desktop right-click on another row must open that row's #ctx-pop");
    assert.notEqual(afterRightSwitch.head, head0, "desktop right-click switch must show the second row's header");

    // Wheel scroll conversation while #ctx-pop is open must actually scroll!
    const wheelRes = await page.evaluate(() => {
      const sc = document.querySelector("#v-duomu .viewer");
      sc.scrollTop = sc.scrollHeight;
      return { before: sc.scrollTop, cx: Math.round(sc.getBoundingClientRect().left + 200), cy: Math.round(sc.getBoundingClientRect().top + 200) };
    });
    await page.mouse.move(wheelRes.cx, wheelRes.cy);
    await page.mouse.wheel(0, -240);
    await page.waitForTimeout(120);
    const scrollAfterWheel = await page.evaluate(() => document.querySelector("#v-duomu .viewer").scrollTop);
    assert.ok(scrollAfterWheel < wheelRes.before, `desktop wheel scroll with #ctx-pop open must scroll (${scrollAfterWheel} < ${wheelRes.before})`);

    // Left-click "允许" while #ctx-pop is open closes #ctx-pop AND submits on FIRST click (same as main)!
    const allow = await findAllowButtonPoint(page);
    await page.mouse.click(allow.x, allow.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
    assert.equal(await page.evaluate(() => document.getElementById("ctx-pop").hidden), true);

    // Desktop keyboard: #duomu-menu open, Tab/focus link outside and press Enter -> navigates immediately!
    await page.locator('[data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu:not([hidden])").waitFor();
    const autoLink = page.locator('.side-nav a[href="#/auto"]').first();
    await autoLink.focus();
    await page.keyboard.press("Enter");
    await page.waitForFunction(() => location.hash.startsWith("#/auto"));
  });

  // 2) Touch 390x844 bookmark popover closes when swiping to scroll conversation
  await withDemo({ hash: "#/collie", width: 390, height: 844, mobile: true, lang: "zh" }, async (page) => {
    const msg = page.locator('#super-thread .msg[data-id="e109"], #super-thread [data-id="e109"] .msg').first();
    await msg.waitFor({ state: "visible" });
    await msg.evaluate((node) => node.scrollIntoView({ block: "center" }));
    if (!(await msg.evaluate((node) => node.classList.contains("show-time")))) {
      await msg.tap({ position: { x: 12, y: 12 } });
    }
    const bmBtn = page.locator('#super-thread .bm-btn[data-bm-entry="e109"]').first();
    await bmBtn.waitFor({ state: "visible" });
    await bmBtn.tap();
    await page.locator(".menu.bm-pop").waitFor({ state: "visible" });

    const viewerBox = await page.locator("#v-duomu .viewer").boundingBox();
    await realTouchSwipe(page, viewerBox.x + 120, viewerBox.y + 300, viewerBox.y + 180);
    const bmCount = await page.evaluate(() => document.querySelectorAll(".menu.bm-pop").length);
    assert.equal(bmCount, 0, "touch swipe to scroll must close .bm-pop");
  });

  // 3) Foldable 884x1104: #proj-more-pop open does NOT block conversation touch scrolling
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await page.locator("#v-duomu .sidebar-toggle").tap();
    await page.locator(".side").waitFor({ state: "visible" });
    const projMore = page.locator("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]").first();
    await projMore.waitFor({ state: "visible" });
    await projMore.tap();
    await page.locator("#proj-more-pop:not([hidden])").waitFor();

    const before = await page.evaluate(() => {
      const sc = document.querySelector("#v-duomu .viewer");
      sc.scrollTop = sc.scrollHeight;
      const r = sc.getBoundingClientRect();
      return { top: sc.scrollTop, x: r.left + r.width / 2, y: r.top + r.height / 2 };
    });
    if (engine === "chromium") {
      await realTouchSwipe(page, before.x, before.y, before.y + 200);
      const afterTop = await page.evaluate(() => document.querySelector("#v-duomu .viewer").scrollTop);
      assert.ok(afterTop < before.top, `foldable swipe with #proj-more-pop open must scroll (${afterTop} < ${before.top})`);
    }
  });
});

test("P2-2 (R3): touch tap with 12px drift while menu is open closes menu without triggering '允许' or Send; second tap works", async () => {
  // 1) '允许' button with #duomu-menu open at 390x844
  await withDemo({ hash: "#/collie", width: 390, height: 844, mobile: true, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    const allow = await findAllowButtonPoint(page);
    await page.locator('[data-menu="duomu-menu"]').tap();
    await page.locator("#duomu-menu:not([hidden])").waitFor();

    // Tap the left portion of '允许' (guaranteed outside top-right #duomu-menu) with 12px drift.
    const tapX = allow.box.x + 28;
    const tapY = allow.y;
    const hitsAllow = await page.evaluate(({ x, y }) => {
      const el = document.elementFromPoint(x, y);
      return !!el && !el.closest("#duomu-menu") && !!el.closest("button");
    }, { x: tapX, y: tapY });
    assert.equal(hitsAllow, true, "chosen point on '允许' must be outside #duomu-menu");

    await realTouchDriftedTap(page, tapX, tapY, 12, 0);
    const afterDrift = await page.evaluate(() => ({
      menuHidden: document.getElementById("duomu-menu").hidden,
      decideCalls: window.__decideCalls.length,
    }));
    assert.equal(afterDrift.menuHidden, true, "12px drifted tap on '允许' must close #duomu-menu");
    assert.equal(afterDrift.decideCalls, 0, "12px drifted tap on '允许' must NOT submit authorization");

    // Second tap submits normally
    const allow2 = await findAllowButtonPoint(page);
    await realTouchTap(page, allow2.box.x + 28, allow2.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
  });

  // 2) Send button with .prompt-btn-ctx-menu open at 390x844
  await withDemo({ hash: "#/collie", width: 390, height: 844, mobile: true, lang: "zh" }, async (page) => {
    await instrumentActions(page);
    const input = page.locator("#super-input");
    await input.waitFor({ state: "visible" });
    await input.fill("drifted tap draft");
    await input.focus();

    const pb = page.locator("#super-composer [data-prompt-button]").first();
    await pb.waitFor({ state: "visible" });
    await pb.evaluate((el) => {
      const r = el.getBoundingClientRect();
      el.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: r.left + 8, clientY: r.top + 8 }));
    });
    await page.locator(".prompt-btn-ctx-menu:not([hidden])").waitFor();

    const sendBox = await page.locator("#super-composer button.send").boundingBox();
    assert.ok(sendBox && sendBox.width > 0);
    await realTouchDriftedTap(page, sendBox.x + sendBox.width / 2 - 6, sendBox.y + sendBox.height / 2, 12, 0);
    const afterDrift = await page.evaluate(() => ({
      menuHidden: document.querySelector(".prompt-btn-ctx-menu")?.hidden,
      sayCalls: window.__sayCalls.length,
      draft: document.getElementById("super-input")?.value,
    }));
    assert.equal(afterDrift.menuHidden, true, "12px drifted tap on Send must close .prompt-btn-ctx-menu");
    assert.equal(afterDrift.sayCalls, 0, "12px drifted tap on Send must NOT send message");
    assert.equal(afterDrift.draft, "drifted tap draft");

    // Second tap sends normally
    await realTouchTap(page, sendBox.x + sendBox.width / 2, sendBox.y + sendBox.height / 2);
    await page.waitForFunction(() => window.__sayCalls.length === 1);
  });
});

test("P1-2 (#34): mobile empty workbench '添加模块' button stays 34px (not 44px) on portrait and landscape", async () => {
  for (const vp of [
    { name: "portrait-390x844", width: 390, height: 844 },
    { name: "landscape-844x390", width: 844, height: 390 },
  ]) {
    await withDemo({ hash: "#/collie", ...vp, mobile: true, lang: "zh" }, async (page) => {
      await page.evaluate(() => {
        const origFetch = window.fetch;
        window.fetch = async function (input, init) {
          const url = typeof input === "string" ? input : input?.url || "";
          const res = await origFetch.apply(this, arguments);
          if (/\/api\/wb(?:\?|$)/.test(url) && (!init?.method || init.method === "GET")) {
            const clone = res.clone();
            try {
              const data = await clone.json();
              if (Array.isArray(data.modules)) {
                data.modules = [];
                return new Response(JSON.stringify(data), { status: 200, headers: { "Content-Type": "application/json" } });
              }
            } catch {}
          }
          return res;
        };
        location.hash = "#/wb/_/overview";
      });

      const emptyBtn = page.locator(".wb-empty-box [data-wb-add-module]");
      await emptyBtn.waitFor({ state: "visible" });
      const metrics = await page.evaluate(() => {
        const btn = document.querySelector(".wb-empty-box [data-wb-add-module]");
        const r = btn.getBoundingClientRect();
        const cs = getComputedStyle(btn);
        const expectedBg = (() => {
          const probe = document.createElement("span");
          probe.style.backgroundColor = "var(--wb-accent-ink)";
          document.body.append(probe);
          const c = getComputedStyle(probe).backgroundColor;
          probe.remove();
          return c;
        })();
        return { h: Math.round(r.height), w: Math.round(r.width), bg: cs.backgroundColor, expectedBg };
      });
      assert.equal(metrics.h, 34, `${vp.name}: empty workbench Add Module must be 34px, got ${metrics.h}px`);
      assert.equal(metrics.bg, metrics.expectedBg, `${vp.name}: empty workbench Add Module must use --wb-accent-ink`);
    });
  }
});

test("P2-3 (#32): pause/resume delivery button swaps pause <-> play icon and updates label across ZH/EN", async () => {
  await withDemo({ hash: "#/collie", width: 1440, height: 900, mobile: false, lang: "zh" }, async (page) => {
    await page.locator('[data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu:not([hidden])").waitFor();

    const readPauseBtn = () => page.evaluate(() => {
      const btn = document.querySelector('#duomu-menu [data-act="pause"]');
      const svg = btn?.querySelector("svg.ico");
      return {
        text: btn?.textContent?.trim() || "",
        hasRect: !!svg?.querySelector("rect"),
        hasPath: !!svg?.querySelector("path"),
        svgCount: btn?.querySelectorAll("svg").length || 0,
      };
    });

    const activeState = await readPauseBtn();
    assert.equal(activeState.text, "暂停投递");
    assert.equal(activeState.hasRect, true, "unpaused state uses pause (rect) icon");
    assert.equal(activeState.svgCount, 1);

    await page.evaluate(() => {
      const next = { ...(window.__duomuLastSuper || {}), paused: true };
      for (const es of window.__duomuTestES || []) es.emit("super", next);
    });
    await page.waitForFunction(() => document.querySelector('#duomu-menu [data-act="pause"]')?.textContent?.trim() === "恢复投递");
    const pausedZh = await readPauseBtn();
    assert.equal(pausedZh.text, "恢复投递");
    assert.equal(pausedZh.hasPath, true, "paused state must switch to play (path) icon");
    assert.equal(pausedZh.hasRect, false, "paused state must not keep pause (rect) icon");
    assert.equal(pausedZh.svgCount, 1);

    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForFunction(() => document.querySelector('#duomu-menu [data-act="pause"]')?.textContent?.trim() === "Resume delivery");
    const pausedEn = await readPauseBtn();
    assert.equal(pausedEn.text, "Resume delivery");
    assert.equal(pausedEn.hasPath, true, "EN paused state preserves play icon");
    assert.equal(pausedEn.svgCount, 1);

    await page.evaluate(() => {
      const next = { ...(window.__duomuLastSuper || {}), paused: false };
      for (const es of window.__duomuTestES || []) es.emit("super", next);
    });
    await page.waitForFunction(() => document.querySelector('#duomu-menu [data-act="pause"]')?.textContent?.trim() === "Pause delivery");
    const resumedEn = await readPauseBtn();
    assert.equal(resumedEn.text, "Pause delivery");
    assert.equal(resumedEn.hasRect, true, "unpaused state switches icon back to pause (rect)");
    assert.equal(resumedEn.svgCount, 1);
  });
});
