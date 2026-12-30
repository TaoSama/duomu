// Rows of list pages that used to spend extra lines on a phone: events, threads, timers,
// computers, statistics, the memory card, integrations and the load failure notice.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

// About one step up from the default text size.
const LARGE_TEXT = ":root:root { --fs-micro: 11.5px; --fs-tiny: 12.5px; --fs-small: 14px; --fs-meta: 15px; --fs-body: 16px; --fs-row-title: 16px; --btn-fs: 15px; }";
const SHAPES = [
  { name: "360 en", width: 360, locale: "en-US" },
  { name: "390 zh", width: 390, locale: "zh-CN" },
  { name: "360 en, large text", width: 360, locale: "en-US", css: LARGE_TEXT },
];
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

function phone(title, hash, ready, run) {
  for (const { name, css, ...shape } of SHAPES) {
    test(`${name}: ${title}`, async () => {
      const { context, page } = await openDemoPage(browser, { ...shape, height: 800, mobile: true, hash });
      page.setDefaultTimeout(8000);
      try {
        if (css) await page.addStyleTag({ content: css });
        await page.locator(ready).first().waitFor({ state: "visible" });
        await page.locator(ready).first().evaluate((el) => el.scrollIntoView({ block: "nearest" }));
        await run(page, Boolean(css));
      } finally { await context.close(); }
    });
  }
}

// Finds and measures the rows in one step. locator.evaluateAll takes two, and a list
// redrawn in between leaves it with rows that are no longer in the page.
const onRows = (page, selector, read, arg) => page.evaluate(`((arg) => (${read})([...document.querySelectorAll(${JSON.stringify(selector)})], arg))(${JSON.stringify(arg)})`);

// Every element matched inside one root sits on the same line as the first.
const oneLine = (page, root, parts) => onRows(page, root, (rows, selector) => rows.filter((row) => row.checkVisibility()).map((row) => {
  const middles = [...row.querySelectorAll(selector)].filter((el) => el.checkVisibility()).map((el) => { const r = el.getBoundingClientRect(); return (r.top + r.bottom) / 2; });
  return middles.length > 1 && Math.max(...middles) - Math.min(...middles) < 8;
}), parts);
const textLines = (page, selector) => onRows(page, selector, (list) => list.filter((el) => el.checkVisibility()).map((el) => {
  el.scrollIntoView({ block: "nearest" });
  const range = document.createRange(); range.selectNodeContents(el);
  const lines = [];
  for (const { top, bottom, width } of range.getClientRects()) {
    if (!width) continue;
    const middle = (top + bottom) / 2;
    if (!lines.some((line) => Math.abs(line - middle) < 8)) lines.push(middle);
  }
  return lines.length;
}));
const all = (list, message) => assert.ok(list.length && list.every(Boolean), `${message}: ${JSON.stringify(list)}`);
const single = (list, message) => all(list.map((lines) => lines === 1), `${message} ${list}`);

phone("an event names its status, source and time on one line, the rest at full width", "#/auto/events", ".evt-row, #auto-body li.row", async (page) => {
  all(await oneLine(page, "#auto-body ul.rows > li.row", ".badge, .meta > b, .meta > .src, .right"), "first line");
  all(await onRows(page, "#auto-body ul.rows > li.row .text", (list) => list.map((el) => el.clientWidth > el.closest("li").clientWidth * .8)), "text width");
});

phone("a thread shows its time beside its route", "#/auto/events/threads", ".thread-row", async (page) => {
  all(await oneLine(page, ".thread-row", ".thread-info > .meta > span, .lark-thread-route, .right"), "second line");
});

phone("the timer form stays inside its card with a long target name", "#/auto/timers", "#timer-form .tm-target .pv", async (page) => {
  const inside = await page.locator("#timer-form").evaluate((form) => {
    for (const value of form.querySelectorAll(".tm-target .pv")) value.textContent = "Antigravity · release-notes-weekly-check · macpro";
    const { right } = form.getBoundingClientRect();
    return [...form.querySelectorAll(".pick, input, textarea, button")].filter((el) => el.checkVisibility()).map((el) => el.getBoundingClientRect().right <= right);
  });
  all(inside, "controls inside the form");
});

phone("a timer keeps its three actions beside its schedule", "#/auto/timers", ".tm-card", async (page) => {
  const cards = await onRows(page, ".tm-card", (list) => list.filter((el) => el.checkVisibility()).map((card) => {
    const meta = card.querySelector(".tm-card-meta").getBoundingClientRect(), acts = card.querySelector(".tm-row-acts").getBoundingClientRect();
    const buttons = [...card.querySelectorAll(".tm-row-acts button")].map((button) => {
      const { left, right, top, bottom, height } = button.getBoundingClientRect(), hit = getComputedStyle(button, "::after");
      return { name: button.getAttribute("aria-label"), tip: button.hasAttribute("data-tip-icon-only") && button.dataset.tip, height, left: left + parseFloat(hit.left), right: right - parseFloat(hit.right), tall: bottom - parseFloat(hit.bottom) - top - parseFloat(hit.top) };
    });
    return { beside: acts.left >= meta.right && acts.top < meta.bottom, buttons };
  }));
  all(cards.map((card) => card.beside), "beside");
  for (const { buttons } of cards) {
    for (const button of buttons) {
      assert.ok(button.name);
      assert.equal(button.tip, button.name);
      assert.equal(button.height, 32);
      assert.ok(button.tall >= 43.5, `hit height ${button.tall}`);
    }
    buttons.slice(1).forEach((button, i) => assert.ok(button.left >= buttons[i].right - .5, "hit areas overlap"));
  }
});

phone("the token summary and versions take one line each, and the page subtitle is whole", "#/devices/machines", ".mc-ver > span", async (page) => {
  await page.locator(".mc-tok-pill:not(.mc-tok-ph)").waitFor();
  all(await oneLine(page, ".mc-tok-summary", ".mc-tok-lbl, .mc-tok-val"), "token line");
  single(await textLines(page, ".mc-tok-sub"), "token details");
  single(await textLines(page, ".mc-ver"), "versions");
});

phone("the subtitle is never cut beside the way back to the chat", "#/devices/stats", "#v-devices .d-meta", async (page) => {
  await page.locator("#stats-return-chat").evaluate((el) => { el.hidden = false; });
  const cut = await page.locator("#v-devices .d-meta").evaluate((el) => {
    const range = document.createRange(); range.selectNodeContents(el);
    const words = range.getBoundingClientRect(), box = el.getBoundingClientRect();
    return words.right > box.right + .5 || words.bottom > box.bottom + 1;
  });
  assert.equal(cut, false);
});

phone("captions of the statistics share their last line", "#/devices/stats", "#sec-token:not(.st-loading) .tu-pace-pill", async (page, large) => {
  if (!large && await page.evaluate(() => document.documentElement.lang !== "en")) {
    assert.ok(await page.locator(".tu-hero-kpi").evaluate((el) => el.querySelector(".tu-pace-pill").getBoundingClientRect().top < el.querySelector(".tu-hero-nums").getBoundingClientRect().bottom), "today");
  }
  assert.ok((await textLines(page, ".tu-chart-foot"))[0] <= (large ? 3 : 2));
  assert.ok((await textLines(page, ".att-foot"))[0] <= (large ? 3 : 2));
});

phone("the last dream runs beside its button, then under it", "#/auto/memory", ".mem-dream", async (page, large) => {
  assert.ok((await textLines(page, ".mem-dream > .grow"))[0] <= (large ? 4 : 3));
});

phone("an integration keeps its name on one line", "#/auto/hooks", ".ext-row", async (page) => {
  single(await textLines(page, ".ext-row .meta b"), "name");
});

phone("a failed page puts Retry beside the reason in a single box", "#/changelog", "#v-changelog", async (page) => {
  await page.evaluate(() => {
    window.fetch = async () => Response.json({ error: "dial tcp 192.0.2.1:16688: connect: connection refused" }, { status: 500 });
    location.hash = "#/auto/events";
  });
  await page.locator("#auto-body .skel-err").waitFor();
  const notice = await page.locator("#auto-body .skel-err").evaluate((el) => {
    const text = el.querySelector(".ext-warn"), a = text.getBoundingClientRect(), b = el.querySelector("button").getBoundingClientRect();
    return { beside: b.left >= a.right && b.top < a.bottom, background: getComputedStyle(text).backgroundColor };
  });
  assert.ok(notice.beside);
  assert.equal(notice.background, "rgba(0, 0, 0, 0)");
});

phone("statistics start at the figures, without repeating the tab as a title", "#/devices/stats", "#sec-attention, .st-section", async (page) => {
  assert.equal(await page.locator(".st-page-head").isVisible(), false);
});
