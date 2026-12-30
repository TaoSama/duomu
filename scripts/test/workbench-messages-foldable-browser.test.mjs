// Workbench messages where the list and a conversation cannot sit side by side (up to 960px):
// the list fills the page, a conversation covers it with a readable title, Back returns to the list.
// Wider, both columns stay and the first conversation is previewed.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function openMessages(shape) {
  const { context, page } = await openDemoPage(browser, { ...shape, hash: "#/wb/_/messages" });
  page.setDefaultTimeout(8000);
  await page.locator("#wb-messages .inbox-item").first().waitFor({ state: "visible" });
  const width = (selector) => page.locator(selector).first().evaluate((el) => el.getBoundingClientRect().width);
  return { context, page, width };
}

for (const shape of [{ width: 710, height: 790, mobile: true }, { width: 884, height: 780, mobile: true }]) {
  test(`${shape.width}px foldable: one column, and Back returns to the list`, async () => {
    const { context, page, width } = await openMessages(shape);
    try {
      const split = await width("#wb-messages .inbox-split");
      assert.ok(await width("#wb-messages .inbox-col") >= split - 1, "the list fills the page");
      await page.locator("#wb-messages .inbox-item").first().click();
      await page.locator("#inbox-detail .conv-title-name").waitFor({ state: "visible" });
      assert.ok(await width("#inbox-detail") >= split - 1, "the conversation fills the page");
      // A preview card comes first; the title has to fit beside the actions of the real one.
      await page.waitForFunction(() => {
        const title = document.querySelector("#inbox-detail [data-conv-id] .conv-title-name");
        return title?.clientWidth > 0 && title.clientWidth >= title.scrollWidth;
      });
      await page.evaluate(() => history.back());
      await page.locator("#wb-messages .inbox-item").first().waitFor({ state: "visible" });
      assert.equal(await page.evaluate(() => location.hash), "#/wb/_/messages");
    } finally { await context.close(); }
  });
}

test("a conversation switched while unfolded leaves one step after folding again", async () => {
  const folded = { width: 710, height: 790 };
  const { context, page } = await openMessages({ ...folded, mobile: true });
  try {
    const step = () => page.evaluate(() => history.state.duomuIdx);
    const rows = page.locator("#wb-messages .inbox-row");
    const title = page.locator("#inbox-detail .conv-title-name");
    const start = await step();
    await rows.nth(0).click();
    await title.waitFor({ state: "visible" });
    const first = await title.textContent();
    await page.setViewportSize({ width: 1100, height: 800 });
    await rows.nth(1).click();
    await page.waitForFunction((name) => document.querySelector("#inbox-detail .conv-title-name")?.textContent !== name, first);
    await page.setViewportSize(folded);
    await page.locator("#inbox-detail .conv-back").click();
    await rows.first().waitFor({ state: "visible" });
    await page.waitForFunction((idx) => history.state.duomuIdx === idx, start);
    assert.equal(await page.locator("#inbox-detail .conv-title-name").filter({ visible: true }).count(), 0);
  } finally { await context.close(); }
});

test("desktop keeps both columns and previews the first conversation", async () => {
  const { context, page, width } = await openMessages({ width: 1440, height: 900 });
  try {
    await page.locator("#inbox-detail .conv-title-name").waitFor({ state: "visible" });
    assert.equal(await width("#wb-messages .inbox-col"), 372);
    assert.ok(await width("#inbox-detail") > 372);
  } finally { await context.close(); }
});

const FILTER_BUTTON = '[data-menu="wb-messages-filter-menu"]', FILTER_MENU = "#wb-messages-filter-menu";
const rowFilters = (page) => page.locator("#wb-messages-overview .inbox-chips [data-wb-inbox-filter]").evaluateAll((els) => els.map((el) => el.dataset.wbInboxFilter));
const setLang = (page, lang) => page.evaluate((next) => globalThis.DuomuI18n.setLang(next), lang);

for (const locale of ["zh-CN", "en-US"]) {
  for (const shape of [{ width: 360, height: 800 }, { width: 390, height: 844 }, { width: 712, height: 790 }]) {
    test(`${shape.width}px ${locale}: three filters and the menu button all stay in view`, async () => {
      const { context, page } = await openMessages({ ...shape, mobile: true, locale });
      try {
        const inView = () => page.locator("#wb-messages-overview .wb-messages-filters .inbox-chip").evaluateAll((els) => els.map((el) => {
          const box = el.getBoundingClientRect();
          return [0.02, 0.98].every((x) => el.contains(document.elementFromPoint(box.left + box.width * x, box.top + box.height / 2)));
        }));
        assert.deepEqual(await rowFilters(page), ["need", "unread", "all"]);
        assert.deepEqual(await inView(), [true, true, true, true]);
        await page.locator(FILTER_BUTTON).click();
        const menu = await page.locator(FILTER_MENU).boundingBox();
        assert.ok(menu.x >= 0 && menu.x + menu.width <= shape.width, "the menu stays on screen");
        await page.locator(`${FILTER_MENU} [data-wb-inbox-filter="group"]`).click();
        await page.locator(FILTER_MENU).waitFor({ state: "hidden" });
        assert.match(await page.locator(FILTER_BUTTON).textContent(), locale === "zh-CN" ? /^群聊5$/ : /^Groups5$/);
        assert.equal(await page.evaluate(() => document.activeElement.dataset.menu), "wb-messages-filter-menu");
        assert.deepEqual(await inView(), [true, true, true, true]);
      } finally { await context.close(); }
    });
  }
}

// Where the list starts on a phone with every filter in one scrolling row.
const LIST_TOP = { "zh-CN": 124, "en-US": 146 };
for (const locale of ["zh-CN", "en-US"]) {
  for (const shape of [{ width: 360, height: 800 }, { width: 390, height: 844 }]) {
    test(`${shape.width}px ${locale}: the filters take one row, with search and actions beside the title`, async () => {
      const { context, page } = await openMessages({ ...shape, mobile: true, locale });
      try {
        const layout = () => page.evaluate(() => {
          const box = (selector) => document.querySelector(selector).getBoundingClientRect();
          const middle = (selector) => box(selector).top + box(selector).height / 2;
          const row = document.querySelector("#wb-messages-overview .inbox-chips");
          const chips = [...document.querySelectorAll("#wb-messages-overview .inbox-chip")];
          return {
            rows: new Set(chips.map((el) => el.getBoundingClientRect().top)).size,
            overflow: row.scrollWidth - row.clientWidth,
            spilled: chips.filter((el) => el.lastElementChild.getBoundingClientRect().right > el.getBoundingClientRect().right).length,
            page: document.documentElement.scrollWidth - innerWidth,
            list: box("#wb-messages .inbox-item").top,
            besideTitle: ["[data-wb-inbox-search-toggle]", '[data-menu="wb-messages-menu"]']
              .every((selector) => Math.abs(middle(selector) - middle("#wb-name")) <= 1 && box(selector).left > box("#wb-name .wb-mobile-only").right),
          };
        });
        const check = async (label) => {
          const { list, ...rest } = await layout();
          assert.deepEqual(rest, { rows: 1, overflow: 0, spilled: 0, page: 0, besideTitle: true }, label);
          assert.ok(list <= LIST_TOP[locale], `${label}: the list starts at ${list}`);
        };
        await check("first shown");
        for (const filter of ["group", "alarm"]) {
          await page.locator(FILTER_BUTTON).click();
          await page.locator(`${FILTER_MENU} [data-wb-inbox-filter="${filter}"]`).click();
          await page.locator(FILTER_MENU).waitFor({ state: "hidden" });
          await check(filter);
        }
      } finally { await context.close(); }
    });
  }
}

test("filters too wide for a phone scroll, and the menu button stays in view", async () => {
  const { context, page } = await openMessages({ width: 360, height: 800, mobile: true, locale: "en-US" });
  try {
    await page.addStyleTag({ content: "#wb-messages-overview .inbox-chip { font-size: 20px !important; }" });
    await page.waitForFunction(() => { const row = document.querySelector("#wb-messages-overview .inbox-chips"); return row.scrollWidth > row.clientWidth; });
    const button = await page.locator(FILTER_BUTTON).boundingBox(), first = await page.locator("#wb-messages-overview .inbox-chip").first().boundingBox();
    assert.ok(button.x >= 0 && button.x + button.width <= 360, "the menu button is on screen");
    assert.equal(button.y, first.y, "still one row");
  } finally { await context.close(); }
});

test("one channel's name on the actions button does not cover the title or the search", async () => {
  const { context, page } = await openMessages({ width: 360, height: 800, mobile: true, locale: "en-US" });
  try {
    await page.locator('[data-menu="wb-messages-menu"]').click();
    await page.locator("#wb-messages-menu .inbox-ch", { hasText: "AI-handled" }).click();
    const tools = page.locator('[data-menu="wb-messages-menu"]');
    await page.waitForFunction(() => document.querySelector('[data-menu="wb-messages-menu"] > span'));
    const title = await page.locator("#wb-name .wb-mobile-only").boundingBox(), search = await page.locator("[data-wb-inbox-search-toggle]").boundingBox(), box = await tools.boundingBox();
    assert.ok(title.x + title.width <= search.x && search.x + search.width <= box.x && box.x + box.width <= 360, JSON.stringify({ title, search, box }));
  } finally { await context.close(); }
});

for (const locale of ["zh-CN", "en-US"]) {
  for (const width of [600, 640, 712]) {
    test(`${width}px ${locale}: every item of the filter menu can be tapped, wherever its button wraps to`, async () => {
      const { context, page } = await openMessages({ width, height: 790, mobile: true, locale });
      try {
        const check = async (label) => {
          await page.locator(FILTER_BUTTON).click();
          await page.locator(FILTER_MENU).waitFor({ state: "visible" });
          const found = await page.evaluate((selector) => {
            const menu = document.querySelector(selector), box = menu.getBoundingClientRect();
            const main = document.querySelector("#wb-messages").getBoundingClientRect();
            const hidden = [...menu.querySelectorAll("button")].filter((el) => {
              const item = el.getBoundingClientRect();
              return ![0.02, 0.5, 0.98].every((x) => el.contains(document.elementFromPoint(item.left + item.width * x, item.top + item.height / 2)));
            }).map((el) => el.textContent);
            return { inside: box.left >= main.left && box.right <= main.right && box.bottom <= main.bottom, hidden };
          }, FILTER_MENU);
          assert.deepEqual(found, { inside: true, hidden: [] }, label);
        };
        await check("all channels");
        await page.locator(`${FILTER_MENU} [data-wb-inbox-filter="group"]`).tap();
        await check("a filter chosen");
        await page.keyboard.press("Escape");
        // The channel's name on the actions button takes room from the filters.
        await page.locator('[data-menu="wb-messages-menu"]').click();
        await page.locator("#wb-messages-menu .inbox-ch", { hasText: locale === "zh-CN" ? "已交给 AI" : "AI-handled" }).click();
        await page.waitForFunction(() => document.querySelector('[data-menu="wb-messages-menu"] > span'));
        await check("AI-handled only");
        await page.keyboard.press("Escape");
        // A chip's tap area is its ::after, placed from inside the border; rows may touch but not overlap.
        const overlap = await page.locator("#wb-messages-overview .inbox-chip").evaluateAll((els) => {
          const areas = els.map((el) => {
            const box = el.getBoundingClientRect(), after = getComputedStyle(el, "::after"), border = parseFloat(getComputedStyle(el).borderTopWidth);
            return { row: box.top, top: box.top + border + parseFloat(after.top), bottom: box.bottom - border - parseFloat(after.bottom) };
          });
          return areas.some((a) => areas.some((b) => b.row > a.row && b.top < a.bottom - 0.01) || a.bottom - a.top < 43.9);
        });
        assert.equal(overlap, false);
      } finally { await context.close(); }
    });
  }
}

test("the filter menu works from the keyboard and closes on Escape or a tap outside", async () => {
  const { context, page } = await openMessages({ width: 390, height: 844, mobile: true });
  try {
    const button = page.locator(FILTER_BUTTON), menu = page.locator(FILTER_MENU);
    const focused = () => page.evaluate(() => document.activeElement.dataset.wbInboxFilter || document.activeElement.dataset.menu);
    await button.focus();
    await page.keyboard.press("Enter");
    await menu.waitFor({ state: "visible" });
    assert.equal(await button.getAttribute("aria-expanded"), "true");
    for (const [key, expected] of [["ArrowDown", "at"], ["ArrowUp", "alarm"], ["Home", "at"], ["End", "alarm"]]) {
      await page.keyboard.press(key);
      assert.equal(await focused(), expected);
    }
    await page.keyboard.press("Escape");
    await menu.waitFor({ state: "hidden" });
    assert.equal(await focused(), "wb-messages-filter-menu");
    await button.click();
    await menu.waitFor({ state: "visible" });
    await page.locator("#wb-name").click();
    await menu.waitFor({ state: "hidden" });
    await button.click();
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    await page.waitForFunction(() => document.querySelector('[data-menu="wb-messages-filter-menu"]').textContent.startsWith("线上告警"));
  } finally { await context.close(); }
});

test("a chosen filter survives a language switch, rotation and unfolding, even with the search open", async () => {
  const { context, page } = await openMessages({ width: 390, height: 844, mobile: true });
  try {
    const chosen = () => page.locator('#wb-messages-overview [data-wb-inbox-filter="group"]').getAttribute("aria-current");
    await page.locator(FILTER_BUTTON).click();
    await page.locator(`${FILTER_MENU} [data-wb-inbox-filter="group"]`).click();
    await setLang(page, "en");
    await page.waitForFunction((button) => document.querySelector(button)?.textContent === "Groups5", FILTER_BUTTON);
    await page.setViewportSize({ width: 844, height: 390 });
    assert.equal(await page.locator(FILTER_BUTTON).textContent(), "Groups5");
    await page.locator("[data-wb-inbox-search-toggle]").click();
    await page.locator("#wb-messages-overview [data-inbox-search]").fill("a");
    await page.setViewportSize({ width: 1100, height: 800 });
    await page.locator(FILTER_BUTTON).waitFor({ state: "detached" });
    assert.deepEqual(await rowFilters(page), ["need", "all", "unread", "at", "dm", "group", "doc", "alarm"]);
    assert.equal(await chosen(), "true");
    assert.equal(await page.locator("#wb-messages-overview [data-inbox-search]").evaluate((el) => el === document.activeElement && el.value), "a");
    await page.setViewportSize({ width: 712, height: 790 });
    await page.locator(FILTER_BUTTON).waitFor({ state: "visible" });
    assert.equal(await page.locator(FILTER_BUTTON).textContent(), "Groups5");
    assert.equal(await chosen(), "true");
  } finally { await context.close(); }
});

test("a narrow desktop window keeps every filter in the row", async () => {
  const { context, page } = await openMessages({ width: 823, height: 700 });
  try {
    assert.deepEqual(await rowFilters(page), ["need", "all", "unread", "at", "dm", "group", "doc", "alarm"]);
    assert.equal(await page.locator(FILTER_BUTTON).count(), 0);
  } finally { await context.close(); }
});
