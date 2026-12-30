// Opening a conversation: its messages stand still from the first frame, and on the
// way back the list is where the reader left it, however far down that was.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";
import { change, inView, openLongInbox, scrollTo, settled } from "./mobile-inbox-browser-harness.mjs";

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
    assert.equal(await row.isVisible(), false, "the list is gone while the conversation has the page");

    await page.locator("#inbox-detail [data-conv-close]").tap();
    await row.waitFor({ state: "visible" });
    assert.equal(await page.locator(".inbox-list").evaluate((el) => el.scrollTop), top);
    assert.deepEqual(await placeOf(), at);
  });
}

// Answers the made-up conversations with the messages of a demo one, and takes their read marks.
function readable() {
  const before = window.fetch;
  window.fetch = async (input, init = {}) => {
    const url = new URL(String(input?.url || input), location.href), body = init.method === "POST" ? JSON.parse(init.body) : null;
    const conv = url.pathname === "/api/inbox/conv" && window.__inbox.convs.find((c) => c.id === (body || Object.fromEntries(url.searchParams)).id);
    if (!conv) return before(input, init);
    if (body?.seen) {
      conv.unread = 0;
      window.__inbox.rev++;
      return new Response(JSON.stringify({ conv }), { headers: { "Content-Type": "application/json" } });
    }
    url.searchParams.set("id", "larkx:oc_1");
    const detail = await (await before(url.href, init)).json();
    return new Response(JSON.stringify({ ...detail, history: {}, conv: { ...detail.conv, ...conv } }), { headers: { "Content-Type": "application/json" } });
  };
}
const DEEP = 4600;
const arrive = (convs) => convs.unshift({ ...convs[0], id: "larkx:new", chat: "new", name: "新会话", unread: 1, last_at: new Date(Date.now() + 60_000).toISOString() });
const unread = (convs, i) => { convs.find((c) => c.id === `larkx:sample-${i}`).unread = 1; };
const polled = (page) => page.evaluate(async () => {
  const seen = window.__inbox.requests.length;
  while (window.__inbox.requests.length < seen + 3) await new Promise((done) => setTimeout(done, 50));
});
for (const [name, opts] of [
  ["phone", { width: 390, height: 844 }], ["phone held sideways", { width: 844, height: 390 }],
  ["foldable", { width: 768, height: 1024 }], ["desktop", { width: 1280, height: 800, mobile: false }],
]) {
  test(`${name}: far down the list, back from an unread conversation opened for the first time`, async (t) => {
    const page = await openLongInbox(browser, t, opts);
    await page.evaluate(readable);
    const windowed = await page.locator(".inbox-list.windowed").count() > 0;
    const messages = page.locator("#inbox-detail .conv-msgs [data-msg-id]").first();
    for (const [what, meanwhile] of [["at once", null], ["after some polls", polled], ["with a new message on top", (p) => change(p, arrive).then(() => polled(p))]]) {
      await scrollTo(page, DEEP);
      await settled(page);
      const i = Number((await inView(page)).id.split("-")[1]) + 2; // whole on the screen: tapping it does not scroll
      await change(page, unread, i);
      const row = page.locator(`#inbox-rows .inbox-row[data-conv="larkx:sample-${i}"]`);
      await row.locator(".inbox-unread").first().waitFor();
      const at = await inView(page);
      await row.locator(".inbox-open").click();
      await messages.waitFor({ state: "visible" });
      await page.waitForFunction((n) => window.__inbox.convs.find((c) => c.id === `larkx:sample-${n}`).unread === 0, i);
      await meanwhile?.(page);
      const back = page.locator("#inbox-detail [data-conv-close]");
      if (await back.isVisible()) await back.click(); // side by side, there is nothing to go back from
      await settled(page);
      const now = await inView(page);
      // A full list hidden on one column keeps its distance from the top, not its first row.
      if (!windowed && meanwhile && meanwhile !== polled) {
        assert.ok(now.top >= at.top, `${what}: ${at.top} → ${now.top}`);
        continue;
      }
      assert.equal(now.id, at.id, what);
      assert.ok(Math.abs(now.offset - at.offset) <= 1.5, `${what}: moved ${now.offset - at.offset}px`);
    }
  });
}
