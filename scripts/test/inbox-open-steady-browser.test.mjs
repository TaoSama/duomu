// Opening a conversation on a phone: its messages stand still from the first frame,
// and the list under it keeps its rows and its place without being laid out again.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";

const ORIGIN = "http://collie-test.local";
let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

for (const [name, viewport] of [["390x844", { width: 390, height: 844 }], ["844x390", { width: 844, height: 390 }], ["768x1024", { width: 768, height: 1024 }]]) {
  test(`${name}: messages do not move after they show, and the list is where it was`, async (t) => {
    const context = await browser.newContext({ viewport, isMobile: true, hasTouch: true, serviceWorkers: "block", locale: "zh-CN" });
    t.after(() => context.close());
    await installDemoRoute(context, { separateScripts: true });
    const page = await context.newPage();
    page.setDefaultTimeout(10000);
    await page.goto(`${ORIGIN}/#/auto/inbox`);
    await page.addStyleTag({ content: ".demo-badge { display: none; }" });
    const row = page.locator('#inbox-rows .inbox-row[data-conv="larkx:oc_1"]');
    await row.waitFor({ state: "visible" });
    await row.tap(); // the first time reads it; the second shows the kept copy
    await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor({ state: "visible" });
    await page.locator("#inbox-detail [data-conv-close]").tap();
    await page.locator("#inbox-rows .inbox-row").first().waitFor({ state: "visible" });
    const top = await page.locator(".inbox-list").evaluate((el) => { el.scrollTop = 60; return el.scrollTop; });
    await page.waitForTimeout(600);
    const placeOf = () => row.evaluate((el) => { const { x, y, width } = el.getBoundingClientRect(); return [x, y, width].map(Math.round); });
    const at = await placeOf();

    await page.evaluate(() => {
      window.frames = [];
      const read = () => {
        const list = document.querySelector("#inbox-detail .conv-msgs"), last = list && [...list.querySelectorAll("[data-msg-id]")].at(-1);
        if (last) { const { x, y, width, height } = last.getBoundingClientRect(); window.frames.push([x, y, width, height].map(Math.round).join()); }
        if (window.frames.length < 30) requestAnimationFrame(read);
      };
      requestAnimationFrame(read);
    });
    await row.tap();
    await page.waitForFunction(() => window.frames.length >= 30);
    const places = await page.evaluate(() => [...new Set(window.frames)]);
    assert.equal(places.length, 1, `the last message moved: ${places.join(" → ")}`);
    assert.equal(await page.locator("#inbox-detail .inbox-row").count(), 0);
    assert.equal(await row.isVisible(), false, "the list cannot be seen, reached or read out under the conversation");
    assert.equal(await page.locator("#inbox-rows .inbox-open").first().evaluate((el) => { el.focus(); return document.activeElement === el; }), false);

    await page.locator("#inbox-detail [data-conv-close]").tap();
    await row.waitFor({ state: "visible" });
    assert.equal(await page.locator(".inbox-list").evaluate((el) => el.scrollTop), top);
    assert.deepEqual(await placeOf(), at);
  });
}
