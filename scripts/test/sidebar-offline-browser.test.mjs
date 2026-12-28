// Browser regression for the offline computer cache on a touch screen: a long
// press on a cached row, or a menu opened just before the computer dropped,
// must not reach the hub. Opt-in: set COLLIE_TEST_CHROMIUM.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const executablePath = process.env.COLLIE_TEST_CHROMIUM || "";
const require = createRequire(import.meta.url);
const HOLD_MS = 700;

// Test-side only: takes the demo's "macbook" offline by filtering what its
// fake API hands the page, keeps the switch in sessionStorage so a reload
// stays offline, and logs every write the page sends to /api/marks.
function installOfflineSwitch(context, machine) {
  return context.addInitScript((id) => {
    const KEY = "__sidebarOfflineSim";
    const down = () => sessionStorage.getItem(KEY) === "1";
    const reachable = (r) => (r.machine || "") !== id;
    const strip = (st) => (!down() || !st ? st : {
      ...st,
      agents: (st.agents || []).filter(reachable),
      shells: (st.shells || []).filter(reachable),
      machines: (st.machines || []).map((m) => (m.id === id ? { ...m, online: false } : m)),
    });
    const listeners = new Set();
    let last = null;
    let ES = window.EventSource;
    Object.defineProperty(window, "EventSource", {
      configurable: true,
      get: () => ES,
      set(Base) {
        ES = class extends Base {
          addEventListener(type, fn) {
            if (type !== "state") return super.addEventListener(type, fn);
            const wrapped = (e) => { last = e.data; fn({ ...e, data: JSON.stringify(strip(JSON.parse(e.data))) }); };
            listeners.add(wrapped);
            return super.addEventListener(type, wrapped);
          }
        };
      },
    });
    window.__markWrites = [];
    let realFetch = window.fetch.bind(window);
    Object.defineProperty(window, "fetch", {
      configurable: true,
      get: () => { const inner = realFetch; return async (input, init) => {
        const path = String(input?.url || input).replace(/^.*?\/api\//, "/api/").split(/[?#]/)[0];
        if (path === "/api/marks" && (init?.method || "GET") !== "GET") window.__markWrites.push(String(init?.body || ""));
        const res = await inner(input, init);
        if (!down() || !["/api/state", "/api/external", "/api/history"].includes(path)) return res;
        const body = await res.clone().json();
        const out = path === "/api/state" ? strip(body) : { ...body, sessions: (body.sessions || []).filter(reachable) };
        return new Response(JSON.stringify(out), { status: res.status, headers: { "Content-Type": "application/json" } });
      }; },
      set(v) { realFetch = v; },
    });
    window.__setOffline = (on) => {
      sessionStorage.setItem(KEY, on ? "1" : "");
      if (last) for (const fn of listeners) fn({ type: "state", data: last });
    };
  }, machine);
}

// Holds a finger on the row and reports whether its menu is open before the
// finger lifts (the synthetic tap that ends a CDP touch can land on the backdrop).
async function hold(page, cdp, locator) {
  await locator.scrollIntoViewIfNeeded();
  const box = await locator.boundingBox();
  const point = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [point] });
  await page.waitForTimeout(HOLD_MS);
  const open = await menuOpen(page);
  await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
  await page.waitForTimeout(150);
  // The lift never picks a menu item, so the menu can still be up; close it.
  if (await menuOpen(page)) await page.keyboard.press("Escape");
  return open;
}

const toastText = (page) => page.locator("#toasts").innerText();
const menuOpen = (page) => page.locator(".ctx-menu:not(.attach-menu)").evaluate((el) => !el.hidden);

test("holding an offline computer's session on a touch screen never writes to the hub", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
  try {
    const context = await browser.newContext({
      viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2,
      serviceWorkers: "block", locale: "zh-CN", reducedMotion: "reduce",
    });
    await installDemoRoute(context);
    await installOfflineSwitch(context, "macbook");
    const page = await context.newPage();
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    const cdp = await context.newCDPSession(page);
    await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
    await page.waitForSelector("#side-groups .item[data-row]");
    await page.evaluate(() => document.querySelector(".demo-badge")?.remove());

    // A menu opened while macbook was up, then macbook drops: the action is refused.
    const live = page.locator("#side-groups .item[data-row]", { hasText: "首页加暗色模式" }).first();
    assert.equal(await hold(page, cdp, live), true, "holding opens the menu while the computer is up");
    // Open it again for the action; the right-click path shows the same menu and keeps it up.
    await live.click({ button: "right" });
    assert.equal(await menuOpen(page), true);
    await page.evaluate(() => window.__setOffline(true));
    await page.waitForTimeout(300);
    const item = page.locator(".ctx-menu:not(.attach-menu) :is([data-ctx='unread'], [data-ctx='read'])").first();
    await item.evaluate((el) => el.click());
    await page.waitForTimeout(300);
    assert.deepEqual(await page.evaluate(() => window.__markWrites), []);
    assert.match(await toastText(page), /macbook 离线/);

    // After a reload with macbook still down, holding its cached row opens nothing.
    await page.reload({ waitUntil: "networkidle" });
    await page.waitForSelector("#side-groups [data-offline-cache]");
    await page.evaluate(() => document.querySelector(".demo-badge")?.remove());
    const cached = page.locator("#side-groups .item[data-offline-cache]", { hasText: "首页加暗色模式" }).first();
    assert.equal(await hold(page, cdp, cached), false, "holding a cached row opens no menu");
    assert.match(await toastText(page), /macbook 离线/);
    assert.deepEqual(await page.evaluate(() => window.__markWrites), []);
    assert.deepEqual(errors, []);
    await context.close();
  } finally {
    await browser.close();
  }
});

test("an offline computer's project can still be pinned and unpinned; its archive and cached rows stay look-only", { skip: !executablePath }, async () => {
  const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
  const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
  try {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, serviceWorkers: "block", locale: "zh-CN", reducedMotion: "no-preference" });
    await installDemoRoute(context);
    await installOfflineSwitch(context, "macbook");
    const page = await context.newPage();
    await page.goto("http://collie-test.local/#/", { waitUntil: "networkidle" });
    await page.waitForSelector("#side-groups .item[data-row]");
    await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); window.__setOffline(true); });
    await page.waitForSelector('#side-groups .group.proj[data-machine-offline="macbook"]');
    const proj = '#side-groups .group.proj[data-machine-offline="macbook"]';
    const pinKey = await page.locator(`${proj} [data-proj-more]`).first().getAttribute("data-proj-more");
    await page.locator(`${proj} [data-proj-more]`).first().click();
    await page.waitForSelector('#proj-more-pop [data-more-proj="pin"]');
    await page.locator('#proj-more-pop [data-more-proj="pin"]').click();
    await page.waitForTimeout(150);
    assert.doesNotMatch(await toastText(page), /离线/, "pinning is this browser's own setting");
    // Project keys hold a newline, so they go through CSS.escape.
    const pinCount = (scope) => page.evaluate(([scope, key]) => document.querySelectorAll(`${scope} details.group.proj[data-fold="${CSS.escape("p:" + key)}"] .proj-pin-flag`).length, [scope, pinKey]);
    assert.equal(await pinCount('#side-groups > .group[data-fold="status:pinned"]'), 1, "the project moved into 置顶");
    await page.evaluate((key) => document.querySelector(`#side-groups [data-proj-more="${CSS.escape(key)}"]`).click(), pinKey);
    await page.waitForSelector('#proj-more-pop [data-more-proj="pin"]');
    await page.locator('#proj-more-pop [data-more-proj="pin"]').click();
    await page.waitForTimeout(150);
    assert.equal(await pinCount("#side-groups"), 0, "and unpins while offline too");
    // Archive and directory quick-create ask the computer, so they explain instead.
    await page.locator(`${proj} [data-proj-add]`).first().click();
    await page.waitForTimeout(150);
    assert.match(await toastText(page), /macbook 离线/);
    await page.locator(`${proj} [data-proj-more]`).first().click();
    await page.waitForSelector('#proj-more-pop [data-more-proj="archive"]');
    await page.locator('#proj-more-pop [data-more-proj="archive"]').click();
    await page.waitForTimeout(150);
    assert.match(await toastText(page), /macbook 离线/);
    const cached = await page.evaluate(() => {
      const items = [...document.querySelectorAll("#side-groups .item[data-offline-cache]")];
      const spinning = items.map((el) => el.querySelector(".dot.working")).filter(Boolean);
      return { n: items.length, linked: items.filter((el) => el.hasAttribute("href")).length,
        spin: spinning.map((dot) => getComputedStyle(dot, "::after").animationName).filter((name) => name !== "none").length, dots: spinning.length };
    });
    assert.ok(cached.n > 0, "cached rows render");
    assert.equal(cached.linked, 0, "a cached row has no link to open in a new tab");
    assert.ok(cached.dots > 0, "the demo keeps a working session among the cached rows");
    assert.equal(cached.spin, 0, "and its status dot stands still");
    await context.close();
  } finally {
    await browser.close();
  }
});
