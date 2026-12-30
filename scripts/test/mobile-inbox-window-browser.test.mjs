// With only nearby rows mounted, the phone inbox still behaves like a full list.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";
import { change, covered, inView, openLongInbox, rows, scrollTo, settled, tab, TOTAL } from "./mobile-inbox-browser-harness.mjs";

const NUDGE = 1.5; // px a row may move by rounding

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const samePlace = (now, then, what) => {
  assert.equal(now.id, then.id, what);
  assert.ok(Math.abs(now.offset - then.offset) <= NUDGE, `${what}: moved ${now.offset - then.offset}px`);
};
const arrive = (convs, n) => convs.unshift(...Array.from({ length: n }, (_, i) => ({
  ...convs[0], id: `larkx:new-${convs.length}-${i}`, chat: `new-${i}`, name: `新会话 ${i}`, unread: 1, last_at: new Date(Date.now() + 60_000 - i).toISOString(),
})));
const total = (page, n) => page.waitForFunction((count) => document.querySelector('.inbox-chip[data-inbox-sub=""] .inbox-nav-n')?.textContent === String(count), n);

for (const count of [1, 80]) {
  test(`${count} new conversations above leave the view where it is`, async (t) => {
    const page = await openLongInbox(browser, t, { uneven: true });
    await scrollTo(page, 8000);
    await settled(page);
    const here = await inView(page);
    await change(page, arrive, count);
    await total(page, TOTAL + count);
    samePlace(await inView(page), here, "open list");
    await tab(page, "chat");
    await change(page, arrive, count);
    await tab(page, "inbox");
    await total(page, TOTAL + 2 * count);
    await settled(page);
    samePlace(await inView(page), here, "list left and reopened");
    assert.equal(await covered(page), true);
  });
}

test("at the top, a new conversation shows first", async (t) => {
  const page = await openLongInbox(browser, t);
  await change(page, arrive, 1);
  await page.locator("#inbox-rows .inbox-name").first().filter({ hasText: "新会话 0" }).waitFor();
  assert.equal((await inView(page)).top, 0);
});

test("rows of uneven height scroll by exactly the distance asked", async (t) => {
  const page = await openLongInbox(browser, t, { uneven: true });
  // Jump over rows never measured, then read back up through them.
  await scrollTo(page, 15000);
  const jumps = await page.evaluate(async () => {
    const list = document.querySelector("#auto-body .inbox-list"), out = [];
    for (let i = 0; i < 80; i++) {
      const box = list.getBoundingClientRect(), by = i < 60 ? -90 : 90;
      const row = document.elementFromPoint(box.left + 60, box.top + box.height / 2).closest(".inbox-item");
      const y = row.getBoundingClientRect().top;
      list.scrollTop += by;
      await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
      out.push(row.isConnected ? row.getBoundingClientRect().top - y + by : NaN);
    }
    return out;
  });
  assert.ok(jumps.every((by) => Math.abs(by) <= NUDGE), `jumped by ${jumps.filter((by) => !(Math.abs(by) <= NUDGE))}`);
});

test("a row that grows late above the view does not push it", async (t) => {
  const page = await openLongInbox(browser, t);
  await scrollTo(page, 8000);
  await settled(page);
  const here = await inView(page);
  await page.evaluate((id) => {
    const li = document.querySelector(`#inbox-rows [data-conv="${id}"]`).closest("li");
    const img = new Image(20, 40);
    img.style.display = "block";
    li.previousElementSibling.previousElementSibling.querySelector(".inbox-main").append(img);
  }, here.id);
  await settled(page);
  samePlace(await inView(page), here, "after a late image");
});

test("a fling never shows an empty stretch and changes the page only a few times", async (t) => {
  const page = await openLongInbox(browser, t, { uneven: true });
  const { empty: blank, batches } = await page.evaluate(async () => {
    const list = document.querySelector("#auto-body .inbox-list");
    let empty = 0, batches = 0;
    new MutationObserver(() => { batches++; }).observe(document.querySelector("#inbox-rows"), { childList: true });
    for (const by of [...Array(50).fill(400), ...Array(50).fill(-400)]) {
      list.scrollTop += by;
      await new Promise(requestAnimationFrame);
      const box = list.getBoundingClientRect();
      for (const gap of list.querySelectorAll(".inbox-gap")) {
        const g = gap.getBoundingClientRect();
        if (g.bottom > box.top + 1 && g.top < box.bottom - 1) empty++;
      }
    }
    return { empty, batches };
  });
  assert.equal(blank, 0);
  // 100 frames over 47 screens: each batch restyles the page.
  assert.ok(batches <= 25, `${batches} batches`);
});

test("the focused row stays mounted and focused while the list moves on", async (t) => {
  const page = await openLongInbox(browser, t);
  await scrollTo(page, 3000);
  await settled(page);
  const { id } = await inView(page);
  await page.locator(`#inbox-rows [data-conv="${id}"] .inbox-open`).focus({ preventScroll: true });
  const focused = () => page.evaluate(() => document.activeElement.closest(".inbox-row")?.dataset.conv);
  for (const top of [12000, 25000, 0]) {
    await scrollTo(page, top);
    await settled(page);
    assert.equal(await focused(), id, `focus at ${top}`);
    assert.equal(await covered(page), true);
  }
  await change(page, arrive, 1);
  await total(page, TOTAL + 1);
  assert.equal(await focused(), id, "focus after a new conversation");
  const places = await page.evaluate(() => [...document.querySelectorAll("#inbox-rows .inbox-item")].map((li) =>
    [li.querySelector("[data-conv]").dataset.conv, Number(li.getAttribute("aria-posinset")), Number(li.getAttribute("aria-setsize"))]));
  const order = await page.evaluate(() => window.__inbox.convs.map((c) => c.id));
  for (const [conv, at, size] of places) assert.deepEqual([order[at - 1], size], [conv, TOTAL + 1]);
});

test("reads, pins and a removed chat from another device show on return", async (t) => {
  const page = await openLongInbox(browser, t);
  await tab(page, "chat");
  await change(page, (convs) => {
    for (const c of convs) c.unread = 0;
    convs[500].pinned = true;
    convs.splice(1, 1);
  });
  await tab(page, "inbox");
  await total(page, TOTAL - 1);
  assert.equal(await page.locator("#inbox-rows .inbox-row.unread").count(), 0);
  assert.equal(await page.locator('#inbox-rows [data-conv="larkx:sample-1"]').count(), 0);
  assert.equal(await page.locator("#mob-badge-inbox").isVisible(), false);
  assert.equal(await page.locator('.inbox-chip[data-inbox-sub="pinned"] .inbox-nav-n').textContent(), "1");
  await page.locator('.inbox-chip[data-inbox-sub="pinned"]').click();
  await page.locator('#inbox-rows [data-conv="larkx:sample-500"]').waitFor();
  assert.equal(await rows(page), 1);
});

test("marking all read covers rows that are not mounted", async (t) => {
  const page = await openLongInbox(browser, t);
  await page.locator("[data-inbox-read-all]").first().click();
  await page.locator('.inbox-chip[data-inbox-sub="unread"] .inbox-nav-n').filter({ hasText: /^0?$/ }).waitFor({ state: "attached" });
  await scrollTo(page, 20000);
  assert.equal(await page.locator("#inbox-rows .inbox-row.unread").count(), 0);
});

test("another hub's answer replaces the list even when both know the page", async (t) => {
  const page = await openLongInbox(browser, t);
  await tab(page, "chat");
  // A standby takes over: other conversations, and a tag this page never saw.
  await change(page, (convs) => { convs.splice(0, convs.length, { ...convs[0], id: "larkx:other", name: "备机会话", unread: 3 }); });
  await tab(page, "inbox");
  await page.locator('#inbox-rows [data-conv="larkx:other"]').waitFor();
  assert.equal(await rows(page), 1);
  assert.equal(await page.locator("#mob-badge-inbox").textContent(), "1", "unread conversations");
});

test("signing out leaves nothing of the list behind", async (t) => {
  const page = await openLongInbox(browser, t);
  await scrollTo(page, 5000);
  await page.evaluate(() => { window.__inbox.signedOut = true; });
  await page.locator("#login").waitFor({ state: "visible" });
  assert.equal(await page.locator("#inbox-rows").count(), 0);
  assert.doesNotMatch(await page.locator("#auto-body").innerHTML(), /示例会话/);
});

test("the inbox is read before the first tap: its rows stand in place from the first frame, the rest follow, and coming back adds none", async (t) => {
  const page = await (await openMobile5TabDemo(browser, t)).page;
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked")); // the last tab made ready
  assert.equal(await page.locator("#inbox-rows .inbox-item").count(), 0);
  const tops = await page.evaluate(() => new Promise((done) => {
    const top = () => [...document.querySelectorAll("#inbox-rows .inbox-item")].slice(0, 6).map((li) => li.querySelector("[data-conv]").dataset.conv + "@" + Math.round(li.getBoundingClientRect().top));
    // Every frame from the one that first shows the rows: a jump may last only one.
    new MutationObserver((_, observer) => {
      if (!top().length) return;
      observer.disconnect();
      const seen = [], end = performance.now() + 1500;
      requestAnimationFrame(function next() {
        seen.push(top());
        if (performance.now() < end) requestAnimationFrame(next);
        else done(seen);
      });
    }).observe(document.querySelector("#auto-body"), { childList: true, subtree: true });
    document.querySelector('#mob-tabbar [data-mob-tab="inbox"]').click();
  }));
  assert.equal(tops[0].length, 6);
  for (const [frame, at] of tops.entries()) assert.deepEqual(at, tops.at(-1), `frame ${frame}`);
  await tab(page, "chat");
  const added = await page.evaluate(async () => {
    let count = 0;
    new MutationObserver((list) => { for (const m of list) count += m.addedNodes.length; }).observe(document.querySelector("#auto-body"), { childList: true, subtree: true });
    document.querySelector('#mob-tabbar [data-mob-tab="inbox"]').click();
    await new Promise((done) => setTimeout(done, 800));
    return count;
  });
  assert.equal(added, 0);
  assert.equal(await page.locator("#inbox-rows").isVisible(), true);
  assert.equal(await covered(page), true);
});

test("a parked inbox does not poll, and picks up its poll again when shown", async (t) => {
  const page = await openLongInbox(browser, t);
  await tab(page, "chat");
  await settled(page);
  const asked = () => page.evaluate(() => window.__inbox.requests.length);
  const before = await asked();
  await page.waitForTimeout(1500); // five polls, were it still asking
  assert.equal(await asked(), before);
  await tab(page, "inbox");
  await page.waitForFunction((n) => window.__inbox.requests.length >= n + 2, before);
});

test("other pages of the same view and the inbox take turns", async (t) => {
  const page = await openLongInbox(browser, t);
  await tab(page, "more");
  await page.evaluate(() => { location.hash = "#/auto/timers"; });
  await page.locator("#auto-body #timer-form, #auto-body [data-tm-new]").first().waitFor({ state: "attached" }).catch(() => {});
  assert.equal(await page.locator("#inbox-rows").count(), 0);
  await tab(page, "inbox");
  await page.locator("#inbox-rows .inbox-row").first().waitFor();
  assert.equal(await covered(page), true);
});

test("an open conversation is not parked, and its tab goes back to the list", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, {}, "#/auto/inbox");
  await page.locator("#inbox-rows .inbox-row").nth(2).click();
  await page.locator("#v-auto.inbox-detail-open").waitFor();
  await page.evaluate(() => { location.hash = "#/more"; });
  await page.locator("#v-more").waitFor({ state: "visible" });
  // Warming up may look at the view, but leaves it alone.
  await page.locator("#v-auto:not([data-parked])").waitFor({ state: "attached" });
  await settled(page);
  assert.equal(await page.locator("#v-auto").getAttribute("data-parked"), null);
  await page.evaluate(() => document.querySelector('#mob-tabbar [data-mob-tab="inbox"]').click());
  await page.locator("#v-auto:not(.inbox-detail-open)").waitFor({ state: "visible" });
  await page.locator("#inbox-rows .inbox-row").first().waitFor({ state: "visible" });
});

test("a language change while parked never shows the old language", async (t) => {
  const page = await openLongInbox(browser, t);
  await tab(page, "chat");
  const label = await page.evaluate(async () => {
    globalThis.DuomuI18n.setLang("en");
    document.querySelector('#mob-tabbar [data-mob-tab="inbox"]').click();
    await new Promise(requestAnimationFrame);
    return document.querySelector("[data-inbox-search]").placeholder;
  });
  assert.doesNotMatch(label, /搜索/);
});

test("rows on the screen are drawn, not skipped, in the first frame of a return", async (t) => {
  const page = await openLongInbox(browser, t, { uneven: true });
  await scrollTo(page, 9000);
  await settled(page);
  for (let i = 0; i < 3; i++) {
    await tab(page, "chat");
    await settled(page);
    const [seen, missing] = await page.evaluate(async () => {
      document.querySelector('#mob-tabbar [data-mob-tab="inbox"]').click();
      await new Promise((done) => { const { port1, port2 } = new MessageChannel(); port1.onmessage = done; requestAnimationFrame(() => port2.postMessage(0)); });
      const box = document.querySelector("#auto-body .inbox-list").getBoundingClientRect();
      const inView = [...document.querySelectorAll("#inbox-rows .inbox-item")].filter((li) => {
        const r = li.getBoundingClientRect();
        return r.bottom > box.top + 1 && r.top < box.bottom - 1;
      });
      return [inView.length, inView.filter((li) => !li.querySelector(".inbox-name").checkVisibility({ contentVisibilityAuto: true })).length];
    });
    assert.ok(seen >= 8, `rows in view ${seen}`);
    assert.equal(missing, 0);
  }
});
