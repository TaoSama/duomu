// Headless browser regressions for UI audit Batch 6 R1 review fixes:
// - P1-1 (#30 + popup menu audit): real touch tap outside an open context menu,
//   top "..." menu, or project "..." menu closes the menu WITHOUT triggering the
//   "允许" decision button or session row underneath; a second tap submits.
// - P1-2 (#34): mobile empty workbench "添加模块" stays 34px (not 44px) on portrait
//   and landscape viewports.
// - P2-3 (#32): pause/resume menu item swaps pause <-> play icon alongside ZH/EN label.
// Supports Chromium (default, CI, with real CDP touch events) and WebKit (COLLIE_TEST_BROWSER=webkit).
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

async function instrumentDecide(page) {
  await page.evaluate(() => {
    window.__decideCalls = [];
    const origFetch = window.fetch;
    window.fetch = async function (input, init) {
      const url = typeof input === "string" ? input : input?.url || "";
      if (url.includes("/api/super/decide")) {
        let body = null;
        try { body = init?.body ? JSON.parse(init.body) : null; } catch {}
        window.__decideCalls.push(body);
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
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchEnd",
      touchPoints: [],
    });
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
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchEnd",
      touchPoints: [],
    });
    await cdp.detach();
  } else {
    await page.touchscreen.tap(Math.round(x), Math.round(y));
  }
  await page.waitForTimeout(180);
}

async function findAllowButtonPoint(page) {
  const allowBtn = page.locator('#super-thread button:has-text("允许")').first();
  await allowBtn.waitFor({ state: "visible" });
  await allowBtn.scrollIntoViewIfNeeded();
  const box = await allowBtn.boundingBox();
  assert.ok(box && box.width > 0 && box.height > 0, "Allow decision button must have a visible bounding box");
  return { x: box.x + box.width / 2, y: box.y + box.height / 2, box };
}

test("P1-1 (#30): unfolded foldable long-press dismiss tap on '允许' only closes menu; second tap submits", async () => {
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await instrumentDecide(page);
    const row = page.locator("#side-groups .item[data-row]").first();
    await row.waitFor({ state: "visible" });
    const allow = await findAllowButtonPoint(page);
    const rowBox = await row.boundingBox();

    // Long-press a sidebar session row and lift finger.
    await realTouchLongPress(page, rowBox.x + 60, rowBox.y + rowBox.height / 2);

    const openState = await page.evaluate(() => {
      const pop = document.getElementById("ctx-pop");
      const back = document.getElementById("ctx-back");
      const pr = pop.getBoundingClientRect();
      return {
        popOpen: !pop.hidden,
        centered: pop.classList.contains("center"),
        backOpen: !back.hidden,
        backClear: back.classList.contains("clear"),
        backBg: getComputedStyle(back).backgroundColor,
        popLeft: pr.left,
        popRight: pr.right,
      };
    });
    assert.equal(openState.popOpen, true, "long-press must open #ctx-pop and keep it open after finger lift");
    assert.equal(openState.centered, false, "unfolded foldable must not center #ctx-pop");
    assert.equal(openState.backOpen, true, "unfolded foldable must mount #ctx-back to intercept outside taps");
    assert.equal(openState.backClear, true, "unfolded foldable #ctx-back must carry .clear");
    assert.equal(openState.backBg, "rgba(0, 0, 0, 0)", "unfolded foldable #ctx-back must stay transparent (no dimming)");
    assert.ok(openState.popLeft >= rowBox.x + rowBox.width - 10, "menu anchors beside the held row");

    // Verify tap coordinate is outside #ctx-pop and directly over the "允许" button.
    const pt = await findAllowButtonPoint(page);
    assert.ok(pt.x > openState.popRight || pt.y < rowBox.y || pt.y > rowBox.y + 300,
      "Allow button tap target must lie outside #ctx-pop");

    // First real touch tap on "允许": MUST only close #ctx-pop, ZERO decide requests!
    await realTouchTap(page, pt.x, pt.y);
    const afterFirstTap = await page.evaluate(() => ({
      popHidden: document.getElementById("ctx-pop").hidden,
      backHidden: document.getElementById("ctx-back").hidden,
      calls: window.__decideCalls.slice(),
    }));
    assert.equal(afterFirstTap.popHidden, true, "first outside tap closes #ctx-pop");
    assert.equal(afterFirstTap.backHidden, true, "first outside tap hides #ctx-back");
    assert.equal(afterFirstTap.calls.length, 0, `first outside tap must NOT submit '允许', got: ${JSON.stringify(afterFirstTap.calls)}`);

    // Second real touch tap on "允许": MUST now submit the approval!
    const pt2 = await findAllowButtonPoint(page);
    await realTouchTap(page, pt2.x, pt2.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
    const calls = await page.evaluate(() => window.__decideCalls);
    assert.equal(calls.length, 1);
    assert.equal(calls[0]?.choice, "允许");
  });
});

test("P1-1 (#30): unfolded foldable dismiss tap on another session row or topbar '...' never triggers them", async () => {
  await withDemo({ hash: "#/collie", width: 800, height: 680, mobile: true, lang: "zh" }, async (page) => {
    const rows = page.locator("#side-groups .item[data-row]");
    await rows.nth(1).waitFor({ state: "visible" });
    await rows.nth(1).scrollIntoViewIfNeeded();
    await page.waitForTimeout(80);
    const row0Box = await rows.nth(0).boundingBox();
    const row1Box = await rows.nth(1).boundingBox();
    assert.ok(row0Box.y >= 0 && row0Box.y + row0Box.height <= 680, `row0 must be in viewport: ${JSON.stringify(row0Box)}`);
    assert.ok(row1Box.y >= 0 && row1Box.y + row1Box.height <= 680, `row1 must be in viewport: ${JSON.stringify(row1Box)}`);

    // Long-press row 0, then tap row 1 -> stays on #/collie.
    await realTouchLongPress(page, row0Box.x + 50, row0Box.y + row0Box.height / 2);
    assert.equal(await page.evaluate(() => document.getElementById("ctx-pop").hidden), false);

    await realTouchTap(page, row1Box.x + 50, row1Box.y + row1Box.height / 2);
    const afterRowTap = await page.evaluate(() => ({
      popHidden: document.getElementById("ctx-pop").hidden,
      hash: location.hash,
    }));
    assert.equal(afterRowTap.popHidden, true);
    assert.equal(afterRowTap.hash, "#/collie", "tapping another session row to dismiss must NOT navigate to it");

    // Long-press row 0 again, then tap topbar '...' -> closes ctx-pop without opening #duomu-menu.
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

test("P1-1 (popup audit): '...' menus (#duomu-menu, #proj-more-pop) and desktop right-click #ctx-pop never click through to '允许'", async () => {
  // 1) #duomu-menu open on unfolded foldable -> real touch tap on "允许" only closes #duomu-menu; second tap submits.
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await instrumentDecide(page);
    const allow = await findAllowButtonPoint(page);
    await page.locator('[data-menu="duomu-menu"]').tap();
    await page.locator("#duomu-menu:not([hidden])").waitFor();

    await realTouchTap(page, allow.x, allow.y);
    const afterFirst = await page.evaluate(() => ({
      menuHidden: document.getElementById("duomu-menu").hidden,
      calls: window.__decideCalls.slice(),
    }));
    assert.equal(afterFirst.menuHidden, true, "first outside tap closes #duomu-menu");
    assert.equal(afterFirst.calls.length, 0, "dismissing #duomu-menu must NOT submit '允许'");

    const allow2 = await findAllowButtonPoint(page);
    await realTouchTap(page, allow2.x, allow2.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
  });

  // 2) #proj-more-pop open on unfolded foldable -> real touch tap on "允许" only closes #proj-more-pop; second tap submits.
  await withDemo({ hash: "#/collie", width: 884, height: 1104, mobile: true, lang: "zh" }, async (page) => {
    await instrumentDecide(page);
    const allow = await findAllowButtonPoint(page);
    const projMore = page.locator("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]").first();
    await projMore.waitFor({ state: "visible" });
    await projMore.tap();
    await page.locator("#proj-more-pop:not([hidden])").waitFor();

    await realTouchTap(page, allow.x, allow.y);
    const afterFirst = await page.evaluate(() => ({
      popHidden: document.getElementById("proj-more-pop").hidden,
      calls: window.__decideCalls.slice(),
    }));
    assert.equal(afterFirst.popHidden, true, "first outside tap closes #proj-more-pop");
    assert.equal(afterFirst.calls.length, 0, "dismissing #proj-more-pop must NOT submit '允许'");

    const allow2 = await findAllowButtonPoint(page);
    await realTouchTap(page, allow2.x, allow2.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
  });

  // 3) Desktop right-click #ctx-pop -> left-click on "允许" only closes #ctx-pop; second click submits.
  await withDemo({ hash: "#/collie", width: 1440, height: 900, mobile: false, lang: "zh" }, async (page) => {
    await instrumentDecide(page);
    const allow = await findAllowButtonPoint(page);
    await page.locator("#side-groups .item[data-row]").first().click({ button: "right" });
    await page.locator("#ctx-pop:not([hidden])").waitFor();

    await page.mouse.click(allow.x, allow.y);
    await page.waitForTimeout(150);
    const afterFirst = await page.evaluate(() => ({
      popHidden: document.getElementById("ctx-pop").hidden,
      calls: window.__decideCalls.slice(),
    }));
    assert.equal(afterFirst.popHidden, true, "first outside click closes desktop right-click #ctx-pop");
    assert.equal(afterFirst.calls.length, 0, "dismissing desktop right-click #ctx-pop must NOT submit '允许'");

    await page.mouse.click(allow.x, allow.y);
    await page.waitForFunction(() => window.__decideCalls.length === 1);
  });
});

test("P1-2 (#34): mobile empty workbench '添加模块' button stays 34px (not 44px) on portrait and landscape", async () => {
  for (const vp of [
    { name: "portrait-390x844", width: 390, height: 844 },
    { name: "landscape-844x390", width: 844, height: 390 },
  ]) {
    await withDemo({ hash: "#/collie", ...vp, mobile: true, lang: "zh" }, async (page) => {
      // Force empty workbench state via GET /api/wb before navigating to overview.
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

    // Emit super SSE with paused: true (demo.js keeps paused hardcoded false in its fixture)
    // and verify label becomes 恢复投递 with play (path) icon.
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

    // Switch to English while paused -> label updates to Resume delivery and keeps play icon.
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForFunction(() => document.querySelector('#duomu-menu [data-act="pause"]')?.textContent?.trim() === "Resume delivery");
    const pausedEn = await readPauseBtn();
    assert.equal(pausedEn.text, "Resume delivery");
    assert.equal(pausedEn.hasPath, true, "EN paused state preserves play icon");
    assert.equal(pausedEn.svgCount, 1);

    // Unpause -> label becomes Pause delivery and icon switches back to pause (rect).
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
