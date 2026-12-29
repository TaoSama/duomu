// On a wide screen the chat stays drawn while another page is open: coming back
// rebuilds nothing, and never shows or answers from old data.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const DESKTOP = { width: 1440, height: 900, mobile: false };
const go = async (page, hash, wait = 400) => {
  await page.evaluate((h) => { location.hash = h; }, hash);
  await page.waitForTimeout(wait);
};
const chat = (page) => page.evaluate(() => {
  const view = document.querySelector("#v-duomu"), scroller = document.querySelector("#super-thread").parentElement;
  return { parked: view.hasAttribute("data-parked"), hidden: view.hidden, top: Math.round(scroller.scrollTop), height: scroller.scrollHeight };
});

test("the chat is kept while another page is open, and takes no room, clicks or focus there", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, DESKTOP);
  await page.evaluate(() => { document.querySelector("#super-thread").parentElement.scrollTop -= 600; });
  await page.waitForTimeout(300);
  const before = await chat(page);
  await page.evaluate(() => {
    window.__added = 0;
    new MutationObserver((list) => { for (const m of list) window.__added += m.addedNodes.length; }).observe(document.querySelector("#super-thread"), { childList: true, subtree: true });
  });
  for (const hash of ["#/settings/general", "#/auto/inbox", "#/wb", "#/devices", "#/changelog"]) {
    await go(page, hash);
    const seen = await page.evaluate(() => {
      const main = document.querySelector(".main").getBoundingClientRect(), view = document.querySelector(".main > .view:not([hidden])"), box = view.getBoundingClientRect();
      const under = new Set();
      for (let y = main.top + 20; y < main.bottom; y += 60) under.add(document.elementFromPoint(main.left + main.width / 2, y)?.closest(".view")?.id);
      document.querySelector("#super-input").focus();
      return { fills: Math.round(box.width) === Math.round(main.width) && Math.round(box.bottom) === Math.round(main.bottom), under: [...under].join() === view.id, focus: document.activeElement?.id };
    });
    assert.equal(seen.fills && seen.under, true, `${hash}: ${JSON.stringify(seen)}`);
    assert.notEqual(seen.focus, "super-input");
    assert.equal((await chat(page)).parked, true);
    await go(page, "#/collie");
    assert.deepEqual(await chat(page), before, `back from ${hash}`);
    assert.equal(await page.evaluate(() => document.activeElement?.id), "super-input");
  }
  assert.equal(await page.evaluate(() => window.__added), 0, "no message was drawn again");
});

test("off-screen messages wait until after the first frame, what is on screen stays put, and none stay skipped", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, { ...DESKTOP, height: 420 });
  await page.evaluate(() => { document.querySelector("#super-thread").parentElement.scrollTop -= 400; });
  await page.waitForTimeout(300);
  const back = () => page.evaluate(() => new Promise((done) => {
    const thread = document.querySelector("#super-thread"), rows = [...thread.children], skipped = () => document.querySelectorAll("[data-offscreen]").length;
    const tops = () => rows.map((row) => Math.round(row.getBoundingClientRect().top));
    addEventListener("hashchange", () => requestAnimationFrame(async () => {
      const box = thread.parentElement.getBoundingClientRect(), first = tops(), waiting = skipped();
      const seen = rows.flatMap((row, i) => (first[i] < box.bottom && row.getBoundingClientRect().bottom > box.top ? [i] : []));
      const drift = (all) => { const now = tops(); return Math.max(...all.map((i) => Math.abs(now[i] - first[i]))); };
      let shown = 0;
      while (skipped()) { await new Promise(requestAnimationFrame); shown = Math.max(shown, drift(seen)); }
      done({ waiting, shown, all: drift(rows.map((_, i) => i)) });
    }), { once: true });
    location.hash = "#/collie";
  }));
  await go(page, "#/settings/general");
  const same = await back();
  assert.ok(same.waiting > 0);
  assert.ok(same.all <= 1, `sizes are remembered: ${same.all}px off`);
  // Larger text makes every message another height.
  await go(page, "#/settings/general");
  await page.evaluate(() => { document.documentElement.dataset.text = "large"; });
  const larger = await back();
  assert.ok(larger.waiting > 0 && larger.all > 1);
  assert.ok(larger.shown <= 1, `the messages on screen moved ${larger.shown}px`);
});

test("a page opened first gets the chat ready while idle", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, DESKTOP, "#/settings/general");
  await page.waitForFunction(() => document.querySelector("#v-duomu").hasAttribute("data-parked") && document.querySelector("#super-thread .msg"));
  assert.equal(await page.evaluate(() => document.querySelectorAll("[data-parked]").length), 1, "only the chat");
  await go(page, "#/collie");
  const { top, height } = await chat(page);
  assert.ok(top > 0 && height > 900, "it opens at its newest messages");
});

test("a reply list open beside the chat is back in its first frame", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, DESKTOP);
  const root = await page.evaluate(async () => {
    const say = async (text, re) => (await (await fetch("/api/super/say", { method: "POST", body: JSON.stringify({ text, re }) })).json()).entry;
    const first = await say("a question");
    await say("one reply", first);
    await say("another reply", first);
    return first;
  });
  await page.locator(`#super-thread [data-run="${root}"]`).click();
  await page.locator(".has-run #run-view").waitFor();
  await go(page, "#/settings/general");
  assert.equal(await page.evaluate(() => document.querySelector("#app").classList.contains("has-run")), false);
  const first = await page.evaluate(() => new Promise((done) => {
    addEventListener("popstate", () => requestAnimationFrame(() => done([document.querySelector("#v-duomu").hidden, document.querySelector("#app").classList.contains("has-run"), !!document.querySelector("#run-thread .msg")])), { once: true });
    history.back();
  }));
  assert.deepEqual(first, [false, true, true]);
});

test("a message and a settled decision that came meanwhile are there in the first frame", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, DESKTOP);
  await page.waitForFunction(() => window.__testEventsES?.readyState === 1);
  await page.waitForTimeout(500);
  const open = '#super-thread [data-opt="直接开 PR"]:not(:disabled)';
  assert.equal(await page.locator(open).count(), 1, "the decision waits for an answer");
  await go(page, "#/settings/general");
  const first = await page.evaluate(async (open) => {
    const sup = await (await fetch("/api/super")).json(), at = new Date().toISOString();
    window.__testEventsES.emit("super", { ...sup, pending: sup.pending.filter((item) => item.id !== "e109"),
      entries: [...sup.entries, { id: "e99900", role: "user", thread: "chat:main", text: "直接开 PR", reply_to: "e109", at }, { id: "e99901", role: "collie", thread: "chat:main", text: "came while away", at }] });
    return new Promise((done) => {
      addEventListener("hashchange", () => requestAnimationFrame(() => done({ message: document.querySelector("#super-thread").textContent.includes("came while away"), old: document.querySelectorAll(open).length })), { once: true });
      location.hash = "#/collie";
    });
  }, open);
  assert.deepEqual(first, { message: true, old: 0 });
});

test("a window made narrow or wide again starts from a fresh chat", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, DESKTOP);
  await go(page, "#/settings/general");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(600);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.waitForTimeout(300);
  await go(page, "#/collie");
  const { parked, hidden, top, height } = await chat(page);
  assert.deepEqual({ parked, hidden }, { parked: false, hidden: false });
  assert.ok(height - top <= 901);
});
