// On a phone, rows of the main chat and of its dialogs that fit on one line stay on one line:
// the standing actions of a question, the head of a confirmation card and the buttons of an ended session.
// The topic filter note and the search scopes keep their full wording. Also with English and larger text.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { measureSettled, openDemoPage } from "./activity-log-browser-harness.mjs";

const LARGER_TEXT = ":root:root { --fs-micro: 11.5px; --fs-tiny: 12.5px; --fs-small: 14px; --fs-meta: 15px; --fs-body: 16px; --fs-lead: 18px; --fs-msg-m: 18px; --btn-fs: 15px; }";
const PHONES = [
  { name: "360 en", width: 360, locale: "en-US" },
  { name: "360 en, larger text", width: 360, locale: "en-US", css: LARGER_TEXT },
  { name: "360 zh", width: 360, locale: "zh-CN" },
  { name: "360 zh, larger text", width: 360, locale: "zh-CN", css: LARGER_TEXT },
  { name: "384 zh", width: 384, locale: "zh-CN" },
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

// A tap just above or below either end of a button still goes to it.
const reached = (button) => button.evaluate((el) => {
  const { left, right, top, bottom } = el.getBoundingClientRect();
  return [left + 3, right - 3].every((x) => [top - 5, bottom + 5].every((y) => el.contains(document.elementFromPoint(x, y))));
});
const wordsOf = async (locator) => (await locator.locator("button").allInnerTexts()).map((text) => text.trim());

for (const phone of PHONES) {
  const zh = phone.locale === "zh-CN", pinName = zh ? "钉住免扰" : "Pin & mute", shortPin = zh ? "免扰" : "Mute";
  const actionWords = (pin) => [...(zh ? ["自己写", "给 Duomu", "忽略"] : ["Reply", "To Duomu", "Dismiss"]), pin];
  // Larger text may take a second line and makes the buttons a little taller.
  const checkButtons = async (locator, what, words) => {
    await locator.evaluate((el) => el.scrollIntoView({ block: "center" }));
    if (!phone.css) await oneLine(locator, what);
    assert.deepEqual(await wordsOf(locator), words);
    await locator.getByRole("button", { name: pinName, exact: true }).waitFor({ state: "visible" });
    for (const button of await locator.locator("button").all()) {
      const { height } = await button.boundingBox();
      if (phone.css) assert.ok(height < 34, `${height}`); else assert.equal(Math.round(height), 32);
      assert.ok(await button.evaluate((el) => el.scrollWidth <= el.clientWidth), "the words are not cut");
      assert.ok(await reached(button), "a tap at either end goes to the button");
    }
  };

  test(`${phone.name}: the standing actions of a question share one line and keep their words`, () => withPage(phone, "#/duomu", async (page) => {
    await checkButtons(page.locator("#super-thread .reply-more").first(), "the actions", actionWords(phone.width <= 380 || !zh ? shortPin : pinName));
    await checkButtons(page.locator("#super-thread .reply-check:not(.has-retry)").first(), "the acknowledgement", [...(zh ? ["已看", "忽略"] : ["Got it", "Dismiss"]), !zh && phone.width <= 380 ? shortPin : pinName]);
  }));

  test(`${phone.name}: a kept draft leaves the standing actions on one line`, () => withPage(phone, "#/duomu", async (page) => {
    await page.locator("#super-thread .reply-more [data-opt-write]").first().click();
    await page.locator("#super-input").fill("Tomorrow at ten");
    await page.keyboard.press("Escape");
    const actions = page.locator("#super-thread .reply-more:has(> .has-draft)").first();
    await actions.locator(".draft-dot").waitFor({ state: "visible" });
    await checkButtons(actions, "the actions", actionWords(phone.width <= 380 || !zh ? shortPin : pinName));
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
    // #x-takeover is there from the start; #x-forget comes with the record of the session.
    await page.locator("#x-forget").waitFor({ state: "visible" });
    const tops = await measureSettled(page, ".ext-bar > .btn", (list) => list.filter((el) => el.checkVisibility()).map((el) => Math.round(el.getBoundingClientRect().top)));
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

  test(`${phone.name}: the prompt tabs share a line with the shortcut link, and the search keeps its reach`, () => withPage(phone, "#/duomu", async (page) => {
    await page.evaluate(async () => {
      const endpoint = "/api/super/saved-prompts";
      let { items } = await (await fetch(endpoint)).json();
      for (const title of ["Weekly", "Release", "Review", "Meeting", "Cleanup"]) {
        ({ items } = await (await fetch(endpoint, { method: "POST", body: JSON.stringify({ action: "save", title, text: title, expected: items }) })).json());
      }
    });
    await page.locator("#super-composer .attach").first().click();
    await page.locator('.attach-menu [data-attach="prompts"]').click();
    const tools = page.locator("#prompt-library-tools"), search = tools.locator("[data-prompt-search]");
    await search.waitFor({ state: "visible" });
    const boxes = await Promise.all([".prompt-tabs", ".prompt-pb-link"].map((selector) => tools.locator(selector).boundingBox()));
    assert.ok(Math.abs(boxes[0].y + boxes[0].height / 2 - boxes[1].y - boxes[1].height / 2) < 4, "the tabs and the link share a line");
    assert.ok(boxes[1].x >= boxes[0].x + boxes[0].width);
    // Wherever a finger lands across the field, 44 points of height lead to it.
    const reach = await search.evaluate((input) => {
      const { left, right, top, bottom } = input.getBoundingClientRect();
      return [.1, .5, .9].map((part) => {
        const x = left + (right - left) * part; let hits = 0;
        for (let y = top - 10; y < bottom + 10; y += .5) if (document.elementFromPoint(x, y) === input) hits += .5;
        return hits;
      });
    });
    assert.ok(reach.every((height) => height >= 44), `reach ${reach}`);
  }));

  test(`${phone.name}: the title of the feedback form is one line`, () => withPage(phone, "#/", async (page) => {
    await page.evaluate(() => document.querySelector("#feedback-dialog").showModal());
    await oneLine(page.locator(".feedback-title"), "the title");
  }));
}
