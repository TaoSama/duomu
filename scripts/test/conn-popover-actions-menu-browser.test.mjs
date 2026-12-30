// The standby section's actions sit in a text-only "…" menu on its heading.
import assert from "node:assert/strict";
import { after, before, describe, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { DEMO_URL, launchChromium } from "./mobile-5tab-browser-harness.mjs";
import { assertTappable } from "./touch-hit-assert.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const VIEWS = {
  phone: { width: 390, height: 844, touch: true },
  fold: { width: 673, height: 841, touch: true },
  landscape: { width: 740, height: 360, touch: true },
  desktop: { width: 1440, height: 900, touch: false },
};

async function open(t, view, { ha = "", lang = "zh", theme = "light", fastPoll = false } = {}) {
  const { width, height, touch } = VIEWS[view];
  const context = await browser.newContext({
    viewport: { width, height }, hasTouch: touch, isMobile: touch, colorScheme: theme,
    serviceWorkers: "block", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript((lg) => localStorage.setItem("duomu.lang", JSON.stringify(lg)), lang);
  // Redraws from the popover's 15s status poll come sooner.
  if (fastPoll) await context.addInitScript(() => {
    const every = window.setInterval;
    window.setInterval = (fn, ms, ...args) => every(fn, ms === 15_000 ? 500 : ms, ...args);
  });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  t.after(() => assert.deepEqual(errors, [], "page errors"));
  // Start from another page, so a Back too many shows.
  await page.goto(`${DEMO_URL}${ha ? `?ha=${ha}` : ""}#/changelog`, { waitUntil: "networkidle" });
  await page.waitForFunction(() => !document.querySelector("#app").hidden);
  await page.evaluate(() => { location.hash = "#/collie"; });
  await page.waitForFunction(() => location.hash === "#/collie");
  await page.waitForTimeout(100);
  await page.evaluate(() => document.querySelector("#nav-devices").click());
  await page.locator("#ha-pop-sec-standby").waitFor({ state: "visible" });
  await page.waitForTimeout(100);
  return page;
}
const more = (page) => page.locator("#ha-pop-more");
const menu = (page) => page.locator("#ha-pop-menu");
const items = (page) => page.locator("#ha-pop-menu [role=menuitem]").allInnerTexts();
const popOpen = (page) => page.evaluate(() => document.querySelector("#ha-pop").open);
const focusedId = (page) => page.evaluate(() => document.activeElement.id);
const standbyText = (page) => page.locator("#ha-pop-sec-standby").innerText();
// Answers one HA request by hand: page.evaluate(() => window.finish(status, body)).
const hold = (page, path) => page.evaluate((held) => {
  const demoFetch = window.fetch;
  window.fetch = (input, init) => String(input).includes(held)
    ? new Promise((resolve) => { window.finish = (status, body) => resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })); })
    : demoFetch(input, init);
}, path);

describe("standby actions menu", { concurrency: 3 }, () => {
  for (const view of Object.keys(VIEWS)) {
    test(`${view}: the button lines up, the menu fits and holds only text`, async (t) => {
      const page = await open(t, view, { theme: view === "fold" ? "dark" : "light" });
      assert.equal(await page.locator("#ha-pop-body .btn").count(), 0, "no framed button is left in the body");
      if (VIEWS[view].touch) {
        const tap = await assertTappable(more(page), view); // before the menu opens: it scrolls the body
        assert.ok(tap.hitW >= 43, `touch area ${JSON.stringify(tap)}`);
        await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))); // its scroll event would close the menu
      }
      await more(page).click();
      await menu(page).waitFor({ state: "visible" });
      assert.deepEqual(await items(page), ["健康检查", "演练切主"]);
      const m = await page.evaluate(() => {
        const box = (sel) => document.querySelector(sel).getBoundingClientRect();
        const pop = box("#ha-pop"), btn = box("#ha-pop-more"), list = box("#ha-pop-menu");
        const texts = [...document.querySelectorAll("#ha-pop-menu button")].map((el) => {
          const range = document.createRange();
          range.selectNodeContents(el);
          return range.getBoundingClientRect().left - el.getBoundingClientRect().left - parseFloat(getComputedStyle(el).paddingLeft);
        });
        return {
          size: [btn.width, btn.height], offRight: Math.abs(box("#ha-pop-more svg").right - box(".ha-pop-hub-r").right),
          sideways: document.querySelector("#ha-pop-body").scrollWidth > document.querySelector("#ha-pop-body").clientWidth,
          inPop: list.left >= pop.left && list.right <= pop.right && list.top >= pop.top && list.bottom <= pop.bottom,
          inScreen: pop.top >= 0 && pop.bottom <= innerHeight, icons: document.querySelectorAll("#ha-pop-menu svg").length,
          texts,
          expanded: document.querySelector("#ha-pop-more").getAttribute("aria-expanded"),
        };
      });
      assert.deepEqual(m.size, [28, 28]);
      assert.ok(m.offRight < 1, `icon ends ${m.offRight}px off the numbers`);
      assert.equal(m.sideways, false, "the touch area does not make the body scroll sideways");
      assert.equal(m.inPop && m.inScreen, true, "the menu stays inside the popover and the screen");
      assert.equal(m.icons, 0);
      assert.ok(m.texts.every((gap) => Math.abs(gap) < 1), `text starts where the item does: ${m.texts}`);
      assert.equal(m.expanded, "true");
    });
  }

  test("a click outside and Escape close the menu first, then the popover", async (t) => {
    const page = await open(t, "desktop");
    for (const close of [() => page.mouse.click(1200, 300), () => page.keyboard.press("Escape")]) {
      if (!await popOpen(page)) await page.locator("#nav-devices").click();
      await more(page).click();
      await menu(page).waitFor({ state: "visible" });
      await close();
      await menu(page).waitFor({ state: "hidden" });
      assert.equal(await popOpen(page), true);
      await close();
      await page.locator("#ha-pop").waitFor({ state: "hidden" });
    }
  });

  test("on a phone, tapping beside the sheet and Back close the menu first", async (t) => {
    const page = await open(t, "phone");
    await more(page).tap();
    await menu(page).waitFor({ state: "visible" });
    await page.touchscreen.tap(195, 60);
    await menu(page).waitFor({ state: "hidden" });
    assert.equal(await popOpen(page), true);
    await page.waitForTimeout(400);

    await more(page).tap();
    await menu(page).waitFor({ state: "visible" });
    await page.waitForTimeout(400);
    await page.evaluate(() => history.back());
    await menu(page).waitFor({ state: "hidden" });
    assert.equal(await popOpen(page), true);
    await page.waitForTimeout(400);
    await page.evaluate(() => history.back());
    await page.locator("#ha-pop").waitFor({ state: "hidden" });
    assert.equal(await page.evaluate(() => location.hash), "#/collie");
    await page.waitForTimeout(400);
    for (let i = 0; i < 2; i++) { await page.evaluate(() => history.forward()); await page.waitForTimeout(200); }
    assert.equal(await page.evaluate(() => document.querySelector("#ha-pop-menu").hidden), true, "Forward does not bring back a menu without its popover");
  });

  test("a refused drill says why on the phone sheet", async (t) => {
    const page = await open(t, "phone", { ha: "lagging", fastPoll: true });
    await more(page).tap();
    await page.locator('#ha-pop-menu [data-ha-act="ask-drill"]').tap();
    await page.locator("#ha-pop-sec-standby .ha-pop-m-err").waitFor({ state: "visible" });
    assert.equal(await page.evaluate(() => document.querySelector("#ask").open), false);
    await page.evaluate(() => { window.__duomuDemoHA.warm_standbys[0].sync_lag_sec = 2; });
    await page.locator("#ha-pop-sec-standby .ha-pop-m-err").waitFor({ state: "detached" });
  });

  test("the keyboard opens the menu, moves through it and returns to the button", async (t) => {
    const page = await open(t, "desktop");
    const act = () => page.evaluate(() => document.activeElement.dataset.haAct);
    await more(page).focus();
    await page.keyboard.press("Enter");
    await menu(page).waitFor({ state: "visible" });
    await page.keyboard.press("ArrowDown");
    assert.equal(await act(), "health-check");
    await page.keyboard.press("ArrowDown");
    assert.equal(await act(), "ask-drill");
    await page.keyboard.press("ArrowDown");
    assert.equal(await act(), "health-check");
    await page.keyboard.press("End");
    assert.equal(await act(), "ask-drill");
    await page.keyboard.press("Escape");
    assert.equal(await focusedId(page), "ha-pop-more");
    assert.equal(await popOpen(page), true);
  });

  test("a redraw keeps the menu open and in place", async (t) => {
    const page = await open(t, "desktop", { fastPoll: true });
    await more(page).click();
    const place = () => page.evaluate(() => { const r = document.querySelector("#ha-pop-menu").getBoundingClientRect(); return [r.left, r.top]; });
    const at = await place();
    const redraw = async (cause) => {
      await page.evaluate(() => { for (const el of document.querySelectorAll("#ha-pop-more, #ha-pop-menu button")) el.old = true; });
      await page.evaluate(cause);
      await page.waitForFunction(() => !document.querySelector("#ha-pop-more").old);
    };
    await redraw(() => {});
    assert.equal(await page.evaluate(() => document.querySelector("#ha-pop-menu button").old), true, "an unchanged item survives, so a press on it still counts");
    await redraw(() => globalThis.DuomuI18n.setLang("en", { persist: false }));
    assert.equal(await menu(page).isVisible(), true);
    assert.equal(await more(page).getAttribute("aria-expanded"), "true");
    assert.deepEqual(await items(page), ["Health check", "Drill failover"]);
    assert.ok((await place()).every((v, i) => Math.abs(v - at[i]) < 2));
  });

  test("the drill still asks first, and cancelling returns to the button", async (t) => {
    const page = await open(t, "phone", { fastPoll: true });
    await more(page).tap();
    await page.locator('#ha-pop-menu [data-ha-act="ask-drill"]').tap();
    await page.locator("#ask[open]").waitFor({ state: "visible" });
    assert.equal(await menu(page).isVisible(), false);
    assert.equal(await page.evaluate(() => window.__duomuDemoHA.lease.holder_id), "primary", "nothing switched yet");
    await page.waitForTimeout(800); // long enough for a redraw under the dialog
    await page.evaluate(() => history.back());
    await page.waitForFunction(() => !document.querySelector("#ask").open);
    assert.equal(await popOpen(page), true);
    await page.waitForFunction(() => document.activeElement.id === "ha-pop-more");
  });

  test("progress and a failure stay visible once the menu has closed", async (t) => {
    const page = await open(t, "phone");
    await hold(page, "/api/ha/health-check");
    await more(page).tap();
    await page.locator('#ha-pop-menu [data-ha-act="health-check"]').tap();
    await menu(page).waitFor({ state: "hidden" });
    assert.match(await standbyText(page), /检查中…/);
    await page.evaluate(() => window.finish(502, { error: "probe refused" }));
    await page.locator("#ha-pop-sec-standby .ha-pop-m-err").waitFor({ state: "visible" });
    assert.match(await standbyText(page), /probe refused/);
    assert.doesNotMatch(await standbyText(page), /检查中…/);
  });

  test("with only a cold backup the menu offers the snapshot", async (t) => {
    const page = await open(t, "desktop");
    await page.evaluate(() => { window.__duomuDemoHA.active_warm_id = ""; });
    await page.keyboard.press("Escape");
    await page.locator("#nav-devices").click();
    await page.waitForFunction(() => document.querySelector("#ha-pop-menu").textContent === "立即快照");
    await hold(page, "/api/ha/cold/snapshot");
    await more(page).click();
    await page.locator('#ha-pop-menu [data-ha-act="cold-snap"]').click();
    assert.match(await standbyText(page), /快照中|正在/);
    await page.evaluate(() => window.finish(500, { error: "disk full" }));
    await page.locator("#ha-pop-sec-standby .ha-pop-m-err").waitFor({ state: "visible" });
    assert.match(await standbyText(page), /disk full/);
  });

  test("after a switch the menu offers the way back", async (t) => {
    const page = await open(t, "phone", { ha: "standby" });
    await more(page).tap();
    assert.deepEqual(await items(page), ["健康检查", "切回主服"]);
    await page.locator('#ha-pop-menu [data-ha-act="ask-failback"]').tap();
    await page.locator("#ask[open]").waitFor({ state: "visible" });
  });
});
