// Phone inbox rows off the screen are skipped by the browser and stand at a
// guessed height. None of that may show.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";
import { covered, inView, openLongInbox, scrollTo, settled, tab, TOTAL } from "./mobile-inbox-browser-harness.mjs";

const NUDGE = 1.5; // px a row may move by rounding
// Rows differ by half a pixel; uneven ones not seen yet are guessed.
const LENGTH_SLACK = 0.005, UNEVEN_SLACK = 0.03;

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const samePlace = (now, then, what) => {
  assert.equal(now.id, then.id, what);
  assert.ok(Math.abs(now.offset - then.offset) <= NUDGE, `${what}: moved ${now.offset - then.offset}px`);
};
const twoFrames = (page) => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));

for (const uneven of [false, true]) {
  test(`the scroll bar keeps its length and never runs backwards (${uneven ? "uneven" : "even"} rows)`, async (t) => {
    const page = await openLongInbox(browser, t, { uneven });
    await settled(page);
    const { lengths, back } = await page.evaluate(async () => {
      const list = document.querySelector("#auto-body .inbox-list"), lengths = [];
      let back = 0, last = list.scrollTop;
      for (let i = 0; i < 150; i++) {
        list.scrollTop += 150;
        await new Promise(requestAnimationFrame);
        if (list.scrollTop < last) back++;
        last = list.scrollTop;
        lengths.push(list.scrollHeight);
      }
      return { lengths, back };
    });
    assert.equal(back, 0);
    const spread = (Math.max(...lengths) - Math.min(...lengths)) / lengths[0];
    assert.ok(spread <= (uneven ? UNEVEN_SLACK : LENGTH_SLACK), `length varied by ${(spread * 100).toFixed(2)}%`);
  });
}

test("returning to the inbox stops at the same row, again and again", async (t) => {
  const page = await openLongInbox(browser, t, { uneven: true });
  for (const top of [3000, 17000, 11000]) {
    await scrollTo(page, top);
    await tab(page, "chat"); // before the list has settled
    await settled(page);
    await tab(page, "inbox");
    await twoFrames(page);
    const here = await inView(page);
    for (const other of ["more", "chat"]) {
      await tab(page, other);
      await settled(page);
      await tab(page, "inbox");
      await twoFrames(page);
      samePlace(await inView(page), here, `from ${other} at ${top}`);
    }
  }
});

test("a notification opens its conversation from a parked inbox, and the list is where it was", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, {}, "#/auto/inbox");
  const id = await page.locator('#inbox-rows .inbox-row[data-conv^="larkx:"]:not([data-conv^="larkx:doc:"])').first().getAttribute("data-conv");
  await tab(page, "chat");
  await settled(page);
  await page.evaluate((conv) => { location.hash = "#/inbox/larkx/" + encodeURIComponent(conv.slice("larkx:".length)); }, id);
  await page.locator("#v-auto.inbox-detail-open").waitFor();
  await page.locator("#inbox-detail .conv-msgs [data-msg-id]").first().waitFor();
  assert.equal(await page.locator(".inbox-row.sel").getAttribute("data-conv"), id);
  await page.evaluate(() => document.querySelector('#mob-tabbar [data-mob-tab="inbox"]').click());
  await page.locator("#v-auto:not(.inbox-detail-open)").waitFor();
  assert.equal(await covered(page) || (await page.locator("#inbox-rows .inbox-row").first().isVisible()), true);
});

test("search finds rows anywhere, and find in page finds skipped ones", async (t) => {
  const page = await openLongInbox(browser, t);
  await settled(page);
  const skipped = await page.evaluate(() => {
    const li = [...document.querySelectorAll("#inbox-rows .inbox-item")].at(-3);
    return { name: li.querySelector(".inbox-name").textContent, skipped: !li.querySelector(".inbox-name").checkVisibility({ contentVisibilityAuto: true }) };
  });
  assert.equal(skipped.skipped, true);
  assert.equal(await page.evaluate((name) => window.find(name), skipped.name), true);
  await twoFrames(page);
  assert.equal(await covered(page), true);
  await page.locator("[data-inbox-search]").fill(`示例会话 ${TOTAL - 2}`);
  await page.waitForFunction(() => document.querySelectorAll("#inbox-rows .inbox-row").length === 1);
  assert.equal(await page.locator("#inbox-rows .inbox-name").textContent(), `示例会话 ${TOTAL - 2}`);
});

test("screen readers get every drawn row, and its place in the whole list", async (t) => {
  const page = await openLongInbox(browser, t);
  await scrollTo(page, 9000);
  await settled(page);
  const cdp = await page.context().newCDPSession(page);
  const { nodes } = await cdp.send("Accessibility.getFullAXTree");
  const names = new Set(nodes.filter((n) => !n.ignored && n.role?.value === "button").map((n) => n.name?.value));
  const mounted = await page.evaluate(() => [...document.querySelectorAll("#inbox-rows .inbox-item")].map((li) => ({
    name: li.querySelector(".inbox-open").textContent, at: Number(li.getAttribute("aria-posinset")), of: Number(li.getAttribute("aria-setsize")),
    skipped: !li.querySelector(".inbox-name").checkVisibility({ contentVisibilityAuto: true }),
  })));
  assert.ok(mounted.filter((row) => !row.skipped).length > 10);
  for (const row of mounted) {
    // Chromium leaves skipped rows out until they come near.
    if (!row.skipped) assert.ok(names.has(row.name), `${row.name} is read`);
    assert.deepEqual([row.name, row.of], [`示例会话 ${row.at - 1}`, TOTAL]);
  }
});

test("the row in view stays put when rows get taller, narrower or change language", async (t) => {
  const page = await openLongInbox(browser, t, { uneven: true });
  await scrollTo(page, 12000);
  await settled(page);
  let here = await inView(page);
  const changes = {
    "previews wrap": () => page.addStyleTag({ content: "#inbox-rows .inbox-item:nth-child(3n) .inbox-prev { white-space: normal; min-height: 60px; }" }),
    "larger text": () => page.addStyleTag({ content: "#inbox-rows .inbox-name { font-size: 22px !important; line-height: 30px !important; }" }),
    "narrower screen": () => page.setViewportSize({ width: 344, height: 844 }),
    "another language": () => page.evaluate(() => globalThis.DuomuI18n.setLang("en")),
  };
  for (const [what, change] of Object.entries(changes)) {
    await change();
    await settled(page);
    samePlace(await inView(page), here, what);
    await tab(page, "chat");
    await settled(page);
    await tab(page, "inbox");
    await settled(page);
    here = await inView(page);
    assert.equal(await covered(page), true, what);
  }
});
