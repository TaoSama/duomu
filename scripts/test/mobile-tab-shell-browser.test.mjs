// Root tabs on the phone stay drawn when left: coming back must not rebuild
// them, move their scroll position or disturb the tab on screen.
import assert from "node:assert/strict";
import { after, before, test } from "node:test";
import { launchChromium, openMobile5TabDemo } from "./mobile-5tab-browser-harness.mjs";

let browser;
before(async () => { browser = await launchChromium(); });
after(async () => { await browser?.close(); });

const tap = async (page, tab, wait = 400) => {
  await page.locator(`[data-mob-tab="${tab}"]`).tap();
  await page.waitForTimeout(wait);
};
const parked = (page) => page.evaluate(() => [...document.querySelectorAll("[data-parked]")].map((view) => view.id).sort());
const visible = (page) => page.evaluate(() => [...document.querySelectorAll(".main > .view:not([hidden])")].map((view) => view.id));
const box = (page, sel) => page.evaluate((s) => {
  const r = document.querySelector(s).getBoundingClientRect();
  return { top: Math.round(r.top), height: Math.round(r.height) };
}, sel);
// Counts nodes added under a view, and whole-list rewrites, while fn runs.
async function mutationsDuring(page, sel, fn) {
  await page.evaluate((s) => {
    window.__added = 0;
    window.__mo = new MutationObserver((list) => { for (const m of list) window.__added += m.addedNodes.length; });
    window.__mo.observe(document.querySelector(s), { childList: true, subtree: true });
  }, sel);
  await fn();
  return page.evaluate(() => { window.__mo.disconnect(); return window.__added; });
}

test("tabs are drawn while idle after the start, without touching the page title or the visible tab", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 2);
  assert.deepEqual(await visible(page), ["v-duomu"]);
  assert.ok((await parked(page)).includes("v-more"));
  assert.equal(await page.evaluate(() => document.querySelectorAll("#v-more .mob-row").length > 8), true);
  assert.equal(await page.evaluate(() => /工作台|今天/.test(document.title)), false);
});

test("a parked tab takes no room, no taps and no focus", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  const chat = await box(page, "#v-duomu");
  for (const tab of ["more", "today", "tasks", "inbox"]) {
    await tap(page, tab);
    const [id] = await visible(page);
    assert.deepEqual(await box(page, "#" + id), chat, `${tab} fills the same area as the chat did`);
  }
  await tap(page, "more");
  const hit = await page.evaluate(() => {
    const out = [];
    for (let y = 80; y < innerHeight - 100; y += 40) out.push(document.elementFromPoint(195, y)?.closest(".view")?.id);
    return [...new Set(out)];
  });
  assert.deepEqual(hit, ["v-more"]);
  const focused = await page.evaluate(() => {
    document.querySelector("#super-input").focus();
    return document.activeElement?.id;
  });
  assert.notEqual(focused, "super-input");
});

test("coming back to a tab adds no nodes and keeps its scroll position", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  for (const tab of ["today", "more", "chat"]) await tap(page, tab);
  await page.evaluate(() => { document.querySelector("#super-thread").parentElement.scrollTop -= 300; });
  await page.waitForTimeout(200);
  const top = () => page.evaluate(() => Math.round(document.querySelector("#super-thread").parentElement.scrollTop));
  const before = await top();
  await tap(page, "more");
  assert.equal(await mutationsDuring(page, "#more-body", async () => { await tap(page, "chat"); await tap(page, "more"); }), 0);
  assert.equal(await mutationsDuring(page, "#super-thread", () => tap(page, "chat")), 0);
  assert.equal(await top(), before);
  await tap(page, "more");
  assert.equal(await mutationsDuring(page, "#wb-main, #today-body", () => tap(page, "today")), 0);
});

test("pages that share a view with a parked tab take it over", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await tap(page, "today");
  await tap(page, "more");
  const go = async (hash) => { await page.evaluate((h) => { location.hash = h; }, hash); await page.waitForTimeout(500); };
  await go("#/wb/_/modules");
  assert.deepEqual(await visible(page), ["v-wb"]);
  assert.equal(await page.evaluate(() => !!document.querySelector("#wb-main .wb-agenda")), false);
  await tap(page, "today");
  assert.equal(await page.evaluate(() => !!document.querySelector("#wb-main .wb-agenda, #today-body .mob-card")), true);
  assert.equal(await page.evaluate(() => document.querySelectorAll(".main > .view[data-parked]:not([hidden])").length), 0);
});

test("leaving the phone width drops parked pages, and coming back draws them again", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 2);
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.waitForTimeout(300);
  assert.deepEqual(await parked(page), []);
  assert.equal((await visible(page)).length, 1);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForFunction(() => document.querySelectorAll("[data-parked]").length >= 2);
  await tap(page, "more");
  assert.deepEqual(await visible(page), ["v-more"]);
});

test("a language change reaches parked pages", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  for (const tab of ["today", "more", "chat"]) await tap(page, tab);
  await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
  await page.waitForTimeout(3000);
  await tap(page, "more");
  assert.match(await page.locator("#more-body").innerText(), /Settings/);
  await tap(page, "today");
  assert.equal(await page.evaluate(() => /今日|待处理/.test(document.querySelector(".main > .view:not([hidden]) > .d-head")?.innerText || "")), false);
});

test("drawing tabs ahead of time loads no message pictures until the tab is opened", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t, {}, "#/more");
  await page.waitForFunction(() => document.querySelector("#v-duomu").hasAttribute("data-parked") && document.querySelectorAll("#super-thread .msg").length > 3);
  const loaded = () => page.evaluate(() => document.querySelectorAll("#super-thread .thumb img[data-asked]").length);
  assert.equal(await loaded(), 0);
  await tap(page, "chat");
  assert.ok(await loaded() > 0);
});

test("leaving the chat drops its selection and quote bar; text picked on the new page stays", async (t) => {
  const { page } = await openMobile5TabDemo(browser, t);
  await page.waitForFunction(() => document.querySelector("#v-more").hasAttribute("data-parked"));
  const pick = (sel) => page.evaluate((s) => {
    const nodes = [...document.querySelectorAll(s)].filter((el) => el.textContent.trim() && el.getBoundingClientRect().height);
    getSelection().selectAllChildren(nodes.at(-1));
  }, sel);
  const picked = () => page.evaluate(() => getSelection().toString().trim().length);
  const bar = () => page.evaluate(() => [...document.querySelectorAll(".chat-quote-bar")].some((el) => !el.hidden));
  const body = "#super-thread .msg.assistant .chat-quote-body p";
  // Before the quote bar has reacted, and after.
  for (const wait of [0, 300]) {
    await pick(body);
    await page.waitForTimeout(wait);
    assert.ok(await picked() > 0);
    await tap(page, "more");
    assert.equal(await picked(), 0);
    assert.equal(await bar(), false);
    await tap(page, "chat");
    assert.equal(await picked(), 0);
    assert.equal(await bar(), false);
  }
  // There and back before the check has run: the old selection still goes.
  await pick(body);
  await page.evaluate(async () => { location.hash = "#/more"; await null; location.hash = "#/collie"; });
  await page.waitForTimeout(400);
  assert.equal(await picked(), 0);
  // Picked on the new page before the check has run.
  await page.evaluate(() => {
    addEventListener("hashchange", () => getSelection().selectAllChildren(document.querySelector("#v-more .mob-row-title")), { once: true });
    location.hash = "#/more";
  });
  await page.waitForTimeout(400);
  assert.ok(await picked() > 0);
});
