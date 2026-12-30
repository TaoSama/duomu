// Browser/CDP regressions for the resource alert bar: appearance, mute,
// automatic recovery disappearance, the logs deep link, and task-dock top
// relayout when the bar inserts/removes. Opt-in via COLLIE_TEST_CDP.
// COLLIE_TEST_CDP=http://127.0.0.1:10006 \
// COLLIE_TEST_PLAYWRIGHT=/path/to/playwright node --test scripts/test/resource-alerts-browser.test.mjs
import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import { cdpEndpoint, connectBrowser, openDemoPage } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const skip = !cdpEndpoint;
let browser;
before(async () => {
  if (cdpEndpoint) browser = await connectBrowser();
});
after(async () => {
  await browser?.close().catch(() => {});
});

async function alertPage(options = {}) {
  return openDemoPage(browser, {
    width: 1280, height: 900, mobile: false,
    query: "resource-alert=1", hash: "#/collie", ...options,
  });
}

test("alert bar renders the incident, links to alert logs, and mutes into the disabled state", { skip }, async () => {
  const { context, page } = await alertPage();
  try {
    const bar = page.locator("#resource-alert-bar");
    await bar.waitFor({ state: "visible", timeout: 20000 });
    const text = await bar.textContent();
    assert.match(text, /资源危险/);
    assert.match(text, /内存 2\.1 GiB/);

    const link = bar.locator('a[href="#/auto/events/logs?cat=alert"]');
    await link.waitFor();
    assert.equal(await link.innerText(), "查看日志");

    const mute = bar.locator("[data-resource-mute]").first();
    const sizing = await bar.evaluate((element) => ({
      bar: element.getBoundingClientRect().height,
      actions: [...element.querySelectorAll(".ta-acts .btn")].map((button) => button.getBoundingClientRect().height),
    }));
    assert.ok(sizing.bar <= 40, `desktop alert bar ${sizing.bar}px`);
    assert.ok(sizing.actions.every((height) => height === 32), `desktop action heights: ${sizing.actions}`);
    assert.equal(await mute.isDisabled(), false);
    await mute.click();
    await page.waitForSelector("#resource-alert-bar [data-resource-mute][disabled]", { timeout: 10000 });
    await page.waitForSelector("#resource-alert-bar .ta-muted-badge", { timeout: 10000 });

    // The deep link lands on the alert category with the three alert facts.
    await link.click();
    await page.waitForFunction(() => document.querySelector(".log-chip.on")?.dataset.logCat === "alert"
      && document.querySelectorAll(".log-row").length === 3, null, { timeout: 15000 });
    assert.match(page.url(), /#\/auto\/events\/logs\?cat=alert$/);
  } finally {
    await context.close();
  }
});

test("automatic recovery clears the bar and children without a reload", { skip }, async () => {
  const { context, page } = await alertPage();
  try {
    await page.waitForSelector("#resource-alert-bar:not([hidden])", { timeout: 20000 });
    await page.evaluate(() => window.demoResourceAlerts(false));
    await page.waitForFunction(() => document.querySelector("#resource-alert-bar")?.hidden === true, null, { timeout: 10000 });
    const state = await page.evaluate(() => {
      const bar = document.querySelector("#resource-alert-bar");
      return { hidden: bar.hidden, children: bar.childElementCount };
    });
    assert.equal(state.hidden, true);
    assert.equal(state.children, 0);
  } finally {
    await context.close();
  }
});

test("mobile alert actions stay compact with >=44px ::after hit targets", { skip }, async () => {
  const { context, page } = await alertPage({ width: 390, height: 844, mobile: true });
  try {
    await page.waitForSelector("#resource-alert-bar:not([hidden])", { timeout: 20000 });
    const metrics = await page.locator("#resource-alert-bar .ta-acts .btn, #resource-alert-bar .ta-acts .icon-btn").evaluateAll((buttons, fnSrc) => {
      const measure = eval("(" + fnSrc + ")");
      return buttons.map((button) => measure(button));
    }, measureTouchHit.toString());
    assert.ok(metrics.length >= 2);
    assert.ok(metrics.every((m) => m.h === 32 && m.hitH >= 43.5 && !m.clipped), `mobile action metrics: ${JSON.stringify(metrics)}`);
  } finally {
    await context.close();
  }
});

test("task dock top tracks the chat top while the alert bar appears and recovers", { skip }, async () => {
  const { context, page } = await alertPage();
  try {
    await page.waitForSelector("#resource-alert-bar:not([hidden])", { timeout: 20000 });
    await page.click("#task-btn");
    await page.waitForSelector("#task-panel:not([hidden])");
    const pin = page.locator("[data-task-control=pin]");
    await pin.waitFor();
    await pin.click();
    await page.waitForFunction(() => document.querySelector("#v-duomu")?.hasAttribute("data-task-docked"));

    const metrics = () => page.evaluate(() => {
      const chatTop = document.querySelector("#v-duomu > .chatbg").getBoundingClientRect().top;
      const dockTop = parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-dock-top"));
      const barH = document.querySelector("#resource-alert-bar").getBoundingClientRect().height;
      return { chatTop, dockTop, barH };
    });
    const withAlert = await metrics();
    assert.ok(withAlert.barH >= 34, `alert bar height ${withAlert.barH}`);
    assert.ok(Math.abs(withAlert.dockTop - (withAlert.chatTop + 12)) < 0.6,
      `dock top ${withAlert.dockTop} should be chat top ${withAlert.chatTop} + 12`);

    await page.evaluate(() => window.demoResourceAlerts(false));
    await page.waitForFunction(() => document.querySelector("#resource-alert-bar")?.hidden === true, null, { timeout: 10000 });
    await page.waitForFunction((before) => {
      const chatTop = document.querySelector("#v-duomu > .chatbg").getBoundingClientRect().top;
      const dockTop = parseFloat(getComputedStyle(document.querySelector("#v-duomu")).getPropertyValue("--task-dock-top"));
      return chatTop < before.chatTop - 1 && Math.abs(dockTop - (chatTop + 12)) < 0.6;
    }, { chatTop: withAlert.chatTop }, { timeout: 10000 });

    const recovered = await metrics();
    assert.ok(recovered.chatTop < withAlert.chatTop, "chat moves up after recovery");
    assert.ok(Math.abs(recovered.dockTop - (recovered.chatTop + 12)) < 0.6,
      `recovered dock top ${recovered.dockTop} vs chat ${recovered.chatTop}`);
    assert.notEqual(recovered.dockTop, withAlert.dockTop, "dock top must adjust");
  } finally {
    await context.close();
  }
});
