// The phone inbox with a long list: what is mounted, redrawn and requested.
// Counts only; timings are left to the benchmarks.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium } from "./mobile-5tab-browser-harness.mjs";
import { covered, openLongInbox, rows, scrollTo, tab, TOTAL } from "./mobile-inbox-browser-harness.mjs";

// Rows differ by a fraction of a pixel, so the estimated length may breathe.
// After a jump the offset is corrected so that the rows in view stay put.
const LENGTH_SLACK = 0.02, PLACE_SLACK = 10;
const MAX_ROWS = 190;

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const watchRows = (page) => page.evaluate(() => {
  const ul = document.querySelector("#inbox-rows");
  window.__kept = ul.querySelector(".inbox-row");
  window.__rowChanges = 0;
  new MutationObserver((list) => { window.__rowChanges += list.length; }).observe(ul, { childList: true, subtree: true });
});

test("a long phone inbox mounts the rows near the screen and scrolls to every one", async (t) => {
  const page = await openLongInbox(browser, t);
  assert.ok(await rows(page) <= MAX_ROWS, "rows at rest");
  const height = await page.locator("#auto-body .inbox-list").evaluate((list) => list.scrollHeight);
  for (const top of [700, 9000, 30000, 4000]) {
    await scrollTo(page, top);
    assert.equal(await covered(page), true, `blank list at ${top}`);
    assert.ok(await rows(page) <= MAX_ROWS, "rows while scrolling");
    const now = await page.locator("#auto-body .inbox-list").evaluate((list) => [list.scrollTop, list.scrollHeight]);
    assert.ok(Math.abs(now[0] - top) <= PLACE_SLACK && Math.abs(now[1] / height - 1) <= LENGTH_SLACK, `list moved: ${now} for ${top}, ${height}`);
  }
  await scrollTo(page, height);
  assert.equal(await page.locator("#inbox-rows .inbox-name").last().textContent(), `示例会话 ${TOTAL - 1}`);
  await page.waitForFunction((n) => document.querySelectorAll("#inbox-rows .inbox-row").length <= n, MAX_ROWS);
  await page.waitForTimeout(450);
  await watchRows(page);
  await page.waitForTimeout(1200);
  assert.equal(await page.evaluate(() => window.__rowChanges), 0, "a list at rest is left alone");
});

test("coming back to an unchanged inbox redraws nothing and keeps the place", async (t) => {
  const page = await openLongInbox(browser, t, { poll: 4000 });
  await scrollTo(page, 6000);
  await page.waitForTimeout(450);
  const top = await page.locator("#auto-body .inbox-list").evaluate((list) => list.scrollTop);
  await watchRows(page);
  const before = await page.evaluate(() => window.__inbox.requests.length);
  for (const other of ["chat", "more", "chat"]) {
    await tab(page, other);
    await page.locator("#v-auto[hidden]").waitFor({ state: "attached" });
    await tab(page, "inbox");
    await page.locator("#inbox-rows").waitFor({ state: "visible" });
  }
  await page.waitForTimeout(300);
  const state = await page.evaluate((n) => ({
    changes: window.__rowChanges, kept: window.__kept === document.querySelector("#inbox-rows .inbox-row"),
    top: document.querySelector("#auto-body .inbox-list").scrollTop, answers: window.__inbox.requests.slice(n),
  }), before);
  assert.equal(state.changes, 0);
  assert.equal(state.kept, true);
  assert.ok(Math.abs(state.top - top) <= 1, `top ${state.top}`);
  assert.ok(state.answers.length <= 4, `one request a visit, plus at most one poll: ${state.answers}`);
  assert.ok(state.answers.every((status) => status === 304), `answers ${state.answers}`);
});

test("a message that came while away shows up without rebuilding the other rows", async (t) => {
  const page = await openLongInbox(browser, t);
  await page.waitForTimeout(450);
  await tab(page, "chat");
  await watchRows(page);
  await page.evaluate(() => {
    const { convs } = window.__inbox;
    Object.assign(convs[4], { preview: "刚到的新消息", unread: 7 });
    window.__inbox.rev++;
  });
  await tab(page, "inbox");
  const row = page.locator('#inbox-rows [data-conv="larkx:sample-4"]');
  await row.locator(".inbox-unread").filter({ hasText: "7" }).waitFor();
  assert.equal(await row.locator(".inbox-prev").textContent(), "刚到的新消息");
  assert.equal(await page.evaluate(() => window.__kept.isConnected), true);
  assert.ok(await page.evaluate(() => window.__rowChanges) <= 8, "only the changed row and the edge of the list are touched");
  assert.equal(await page.locator("#mob-badge-inbox").textContent(), "99+");
  assert.equal(await page.locator('.inbox-chip[data-inbox-sub="unread"] .inbox-nav-n').textContent(), String(TOTAL / 6 + 1));
});

test("swipes far down the list pin and read the row under the finger", async (t) => {
  const page = await openLongInbox(browser, t);
  await scrollTo(page, 12000);
  await page.waitForTimeout(450);
  const id = await page.evaluate(() => {
    const box = document.querySelector("#auto-body .inbox-list").getBoundingClientRect();
    return [...document.querySelectorAll("#inbox-rows .inbox-row.unread")].find((row) => {
      const r = row.getBoundingClientRect();
      return r.top > box.top && r.bottom < box.bottom;
    }).dataset.conv;
  });
  const swipe = (dx) => page.evaluate(([conv, by]) => {
    const row = document.querySelector(`#inbox-rows [data-conv="${conv}"]`), r = row.getBoundingClientRect();
    const send = (type, x) => row.dispatchEvent(new PointerEvent(type, { bubbles: true, cancelable: true, isPrimary: true, pointerId: 1, pointerType: "touch", clientX: x, clientY: r.top + 20 }));
    row.setPointerCapture = () => {};
    const x = innerWidth / 2;
    send("pointerdown", x); send("pointermove", x + by / 2); send("pointermove", x + by); send("pointerup", x + by);
  }, [id, dx]);
  await swipe(-110);
  await page.waitForFunction(() => window.__inbox.posts.length === 1);
  await page.locator(`#inbox-rows [data-conv="${id}"] .inbox-pin`).waitFor();
  await swipe(110);
  await page.locator(`#inbox-rows [data-conv="${id}"]:not(.unread)`).waitFor();
  await page.waitForFunction(() => window.__inbox.posts.length === 2, null, { timeout: 8000 });
  const posts = await page.evaluate(() => window.__inbox.posts.map((p) => [p.path, p.id || p.ids[0]]));
  assert.deepEqual(posts, [["/api/inbox/pin", id], ["/api/inbox/read", id]]);
  assert.equal(await page.locator('.inbox-chip[data-inbox-sub="unread"] .inbox-nav-n').textContent(), String(TOTAL / 6 - 1));
});

test("filters, search and an opened chat work from the shortened list", async (t) => {
  const page = await openLongInbox(browser, t);
  await scrollTo(page, 9000);
  await page.locator('.inbox-chip[data-inbox-sub="unread"]').click();
  await page.locator('.inbox-chip.on[data-inbox-sub="unread"]').waitFor();
  assert.equal(await page.locator("#auto-body .inbox-list").evaluate((list) => list.scrollTop), 0);
  assert.equal(await page.locator("#inbox-rows .inbox-name").first().textContent(), "示例会话 0");
  assert.ok(await rows(page) <= MAX_ROWS);
  await page.locator('.inbox-chip[data-inbox-sub=""]').click();
  await page.locator("[data-inbox-search]").fill(`示例会话 ${TOTAL - 5}`);
  await page.waitForFunction(() => document.querySelectorAll("#inbox-rows .inbox-row").length === 1);
  await page.locator("[data-inbox-search-clear]").first().click();
  await page.waitForFunction(() => document.querySelectorAll("#inbox-rows .inbox-row").length > 1);
  assert.equal(await page.locator(".inbox-gap").count(), 1);
});

test("the desktop inbox still mounts the whole list", async (t) => {
  const page = await openLongInbox(browser, t, { width: 1280, height: 900, mobile: false });
  assert.equal(await rows(page), TOTAL);
  assert.equal(await page.locator(".inbox-gap").count(), 0);
});
