// On a phone, rows of the main chat and of its dialogs that fit on one line stay on one line:
// the standing actions of a question, the head of a confirmation card and the buttons of an ended session.
// The topic filter note and the search scopes keep their full wording. Also with English and larger text.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

const LARGER_TEXT = ":root:root { --fs-micro: 11.5px; --fs-tiny: 12.5px; --fs-small: 14px; --fs-meta: 15px; --fs-body: 16px; --fs-lead: 18px; --fs-msg-m: 18px; --btn-fs: 15px; }";
const PHONES = [
  { name: "360 en", width: 360, locale: "en-US" },
  { name: "360 en, larger text", width: 360, locale: "en-US", css: LARGER_TEXT },
  { name: "360 zh", width: 360, locale: "zh-CN" },
  { name: "360 zh, larger text", width: 360, locale: "zh-CN", css: LARGER_TEXT },
  { name: "390 en", width: 390, locale: "en-US" },
  { name: "390 zh", width: 390, locale: "zh-CN" },
  { name: "390 zh, larger text", width: 390, locale: "zh-CN", css: LARGER_TEXT },
];
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function withPage({ width, locale, css }, hash, run) {
  const { context, page } = await openDemoPage(browser, { width, height: 800, mobile: true, locale, hash });
  page.setDefaultTimeout(8000);
  try {
    if (css) await page.addStyleTag({ content: css });
    await run(page);
  } finally { await context.close(); }
}

// Boxes of the visible children, and how many lines they take.
const row = (locator) => locator.evaluate((el) => {
  const boxes = [...el.children].filter((child) => child.checkVisibility()).map((child) => child.getBoundingClientRect());
  const lines = [];
  for (const { top, bottom } of boxes) {
    const middle = (top + bottom) / 2;
    if (!lines.some((line) => middle > line.top && middle < line.bottom)) lines.push({ top, bottom });
  }
  const { left, right } = el.getBoundingClientRect();
  return { count: boxes.length, lines: lines.length, inside: boxes.every((box) => box.left >= left - 1 && box.right <= Math.min(right, innerWidth) + 1) };
});
const oneLine = async (locator, what) => {
  const { count, lines, inside } = await row(locator);
  assert.ok(count > 0, `${what} is shown`);
  assert.equal(lines, 1, `${what} takes one line`);
  assert.ok(inside, `${what} is not cut off`);
};

// A fraction of a pixel is enough to bring the ellipsis, so the words are measured unrounded.
const whole = async (locator, what) => {
  const { box, words } = await locator.evaluate((el) => {
    const range = document.createRange(); range.selectNodeContents(el);
    return { box: el.getBoundingClientRect().width, words: range.getBoundingClientRect().width };
  });
  assert.ok(box > 0 && words <= box, `${what} is not shortened: ${words} in ${box}`);
};

for (const phone of PHONES) {
  test(`${phone.name}: the standing actions of a question share one line`, () => withPage(phone, "#/duomu", async (page) => {
    const actions = page.locator("#super-thread .reply-more").first();
    await actions.scrollIntoViewIfNeeded();
    await oneLine(actions, "the actions");
    for (const button of await actions.locator("button").all()) {
      assert.ok(await button.evaluate((el) => el.getAttribute("aria-label") || el.innerText.trim()), "an action has a name");
      assert.equal(Math.round((await button.boundingBox()).height), 32);
    }
    await whole(actions.locator(".reply-opt-delegate .narrow-only"), "leave to Duomu");
    const check = page.locator("#super-thread .reply-check").first();
    await oneLine(check, "the acknowledgement");
    assert.ok((await check.locator(".reply-ack").innerText()).trim(), "the acknowledgement keeps its words");
    // A tap just above or below an icon still goes to it.
    const reach = await check.locator(".reply-dismiss").evaluateAll((list) => list.map((el) => {
      el.scrollIntoView({ block: "center" });
      const { left, top, width, height } = el.getBoundingClientRect();
      return [-5, height + 5].every((dy) => el.contains(document.elementFromPoint(left + width / 2, top + dy)));
    }));
    assert.deepEqual(reach, [true, true]);
  }));

  test(`${phone.name}: the topic filter note keeps its full wording`, () => withPage(phone, "#/duomu", async (page) => {
    await page.locator("[data-ptx-filter]").first().click();
    const note = page.locator(".ptx-bar-note"), zh = phone.locale === "zh-CN";
    await note.waitFor({ state: "visible" });
    assert.match(await note.locator(".ptx-bar-note-t").innerText(), zh ? /^只看「.+」· \d+ 条$/ : /^Showing ".+" · \d+$/);
    assert.match(await note.locator(".ptx-bar-note-acts").innerText(), zh ? /在面板里读[^]*标记已完成/ : /Read in panel[^]*Mark done/);
    await oneLine(note.locator(".ptx-bar-note-acts"), "its actions");
  }));

  test(`${phone.name}: the search scopes keep their full names`, () => withPage(phone, "#/duomu", async (page) => {
    await page.locator("#super-search-btn").click();
    const scopes = page.locator(".search-scopes");
    await scopes.waitFor({ state: "visible" });
    assert.match(await scopes.innerText(), phone.locale === "zh-CN" ? /对话与任务[^]*Agent 会话/ : /Chat & tasks[^]*Agent sessions/);
    await whole(page.locator("[data-search-strict-label]"), "the project switch");
  }));

  test(`${phone.name}: the head of a confirmation card keeps its link inside`, () => withPage(phone, "#/p/w3%3Ap1", async (page) => {
    const head = page.locator("#live .ask-head").first();
    await head.waitFor({ state: "visible" });
    await head.locator(".who b, .who").first().evaluate((el) => { el.lastChild.textContent = "release-notes-weekly-check"; });
    await oneLine(head, "the head");
  }));

  test(`${phone.name}: the buttons of an ended session share one line`, () => withPage(phone, "#/h/h2", async (page) => {
    await page.locator("#x-takeover").waitFor({ state: "visible" });
    const tops = await page.locator(".ext-bar > .btn").evaluateAll((list) => list.filter((el) => el.checkVisibility()).map((el) => Math.round(el.getBoundingClientRect().top)));
    assert.ok(tops.length > 1);
    assert.equal(new Set(tops).size, 1);
  }));

  test(`${phone.name}: the model of a new session shares its line with the alias and the effort`, () => withPage(phone, "#/", async (page) => {
    await page.evaluate(() => [...document.querySelectorAll(".side-head button")].find((el) => el.checkVisibility() && /新|New/.test(el.getAttribute("aria-label") || el.dataset.tip || "")).click());
    await page.waitForFunction(() => [...document.querySelectorAll(".model-row .pick .pt")].filter((name) => name.textContent).length === 3);
    await page.evaluate(() => {
      document.querySelector(".model-row .pick").hidden = false;
      const names = ["claude-work", "claude-sonnet-4-6", document.documentElement.lang === "en" ? "Extra high" : "超高"];
      document.querySelectorAll(".model-row .pick .pt").forEach((name, i) => { name.textContent = names[i]; });
    });
    assert.match(await page.locator(".model-row").innerText(), /claude-work[^]*claude-sonnet-4-6[^]*(Extra high|超高)/);
    await oneLine(page.locator(".model-row"), "the model row");
    for (const pick of await page.locator(".model-row .pick").all()) if (await pick.isVisible()) assert.ok((await pick.boundingBox()).width >= 60);
  }));

  test(`${phone.name}: the title of the feedback form is one line`, () => withPage(phone, "#/", async (page) => {
    await page.evaluate(() => document.querySelector("#feedback-dialog").showModal());
    await oneLine(page.locator(".feedback-title"), "the title");
  }));
}
