// Extension and settings rows on a phone take the fewest lines their content needs:
// controls that fit beside each other never wrap, and their touch areas never overlap.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { openDemoPage } from "./activity-log-browser-harness.mjs";

// The next step up of the type scale, for readers who enlarge the text.
const LARGE_TEXT = ":root:root{--fs-micro:11.5px;--fs-tiny:12.5px;--fs-small:14px;--fs-meta:15px;--fs-body:16px;--fs-lead:18px;--fs-title:23px;--fs-row-title:16px;--fs-row-desc:14px;--btn-fs:15px;--fs-card-h:15px}";
const SHAPES = [
  { name: "360 en", width: 360, locale: "en-US" },
  { name: "390 zh", width: 390, locale: "zh-CN" },
  { name: "360 en, larger text", width: 360, locale: "en-US", css: LARGE_TEXT },
];
let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

// For the visible boxes matching a selector inside each container: how many lines they stand on,
// whether one reaches past the container, whether text is cut, and which touch areas overlap.
const measure = (page, container, items) => page.locator(container).evaluateAll((boxes, items) => boxes.filter((box) => box.checkVisibility()).map((box) => {
  const outer = box.getBoundingClientRect(), list = [...box.querySelectorAll(items)].filter((el) => el.checkVisibility());
  const lines = [];
  for (const el of list) {
    const { top, bottom } = el.getBoundingClientRect(), middle = (top + bottom) / 2;
    if (!lines.some((line) => middle > line.top && middle < line.bottom)) lines.push({ top, bottom });
  }
  const touch = (el) => {
    const rect = el.getBoundingClientRect(), area = { left: rect.left, top: rect.top, right: rect.right, bottom: rect.bottom };
    for (const pseudo of ["::before", "::after"]) {
      const style = getComputedStyle(el, pseudo);
      if (style.content === "none" || style.position !== "absolute" || !el.matches("button, a, input")) continue;
      // A centered area is moved by half its own size.
      const shift = new DOMMatrix(style.transform === "none" ? "" : style.transform);
      const [left, top, right, bottom] = [["left", shift.e], ["top", shift.f], ["right", -shift.e], ["bottom", -shift.f]].map(([side, by]) => parseFloat(style[side]) + by);
      // Offsets count from inside the border.
      const edgeX = el.clientLeft, edgeY = el.clientTop;
      area.left = Math.min(area.left, rect.left + edgeX + left); area.top = Math.min(area.top, rect.top + edgeY + top);
      area.right = Math.max(area.right, rect.right - edgeX - right); area.bottom = Math.max(area.bottom, rect.bottom - edgeY - bottom);
    }
    return area;
  };
  const shownText = (el) => [...el.childNodes].some((node) => node.textContent.trim() && (node.nodeType === Node.TEXT_NODE || getComputedStyle(node).display !== "none"));
  const controls = list.filter((el) => el.matches("button, a") && !el.matches(".switch")), overlaps = [];
  controls.forEach((a, i) => controls.slice(i + 1).forEach((b) => {
    const p = touch(a), q = touch(b);
    if (Math.min(p.right, q.right) - Math.max(p.left, q.left) > 0.5 && Math.min(p.bottom, q.bottom) - Math.max(p.top, q.top) > 0.5) overlaps.push([a.textContent.trim(), b.textContent.trim()]);
  }));
  return {
    lines: lines.length, overlaps,
    outside: list.some((el) => { const { left, right } = el.getBoundingClientRect(); return left < outer.left - 1 || right > outer.right + 1; }),
    // Transparent touch targets contribute to scrollWidth even on icon-only buttons.
    cut: controls.filter((el) => shownText(el) && el.scrollWidth > el.clientWidth + 1 && !el.matches(".pick")).map((el) => el.textContent.trim()),
    unnamed: controls.filter((el) => !(shownText(el) || el.getAttribute("aria-label") || el.title)).map((el) => el.outerHTML.slice(0, 160)),
    heights: controls.map((el) => Math.round(el.getBoundingClientRect().height)),
  };
}), items);

async function expectLines(page, label, container, items, max) {
  // The page may redraw a row between the wait and the measurement.
  let rows = [];
  for (let tries = 0; !rows.length && tries < 5; tries++) {
    await page.locator(container).first().waitFor({ state: "visible" });
    rows = await measure(page, container, items);
  }
  assert.ok(rows.length, `${label}: nothing to measure`);
  for (const row of rows) {
    assert.ok(row.lines >= 1 && row.lines <= max, `${label}: ${row.lines} lines, at most ${max}`);
    assert.deepEqual({ overlaps: row.overlaps, outside: row.outside, cut: row.cut, unnamed: row.unnamed }, { overlaps: [], outside: false, cut: [], unnamed: [] }, label);
    assert.ok(row.heights.every((height) => height <= 34), `${label}: a control grew to ${Math.max(...row.heights)}px`);
  }
}

for (const shape of SHAPES) {
  const at = (hash, run) => async () => {
    const { context, page } = await openDemoPage(browser, { width: shape.width, height: 780, mobile: true, locale: shape.locale, hash });
    page.setDefaultTimeout(8000);
    try {
      if (shape.css) await page.addStyleTag({ content: shape.css });
      await run(page);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0, "the page does not scroll sideways");
    } finally { await context.close(); }
  };

  test(`${shape.name}: shortcut buttons keep their actions beside the prompt`, at("#/auto/hooks/ext/prompt-buttons", async (page) => {
    await expectLines(page, "button row", ".pb-row[data-pb-item]", ".pb-row-name, .pb-row-snippet, .pb-row-acts button, .pb-row-acts .switch", 2);
    const tags = await page.locator(".pb-row[data-pb-item] .pb-row-top").evaluateAll((rows) => rows.map((row) => [...row.children].filter((el) => el.checkVisibility()).every((el) => el.getBoundingClientRect().width >= 24 && el.getBoundingClientRect().right <= row.getBoundingClientRect().right + 1)));
    assert.ok(tags.length && tags.every(Boolean), "the name and every tag stay on screen");
    await expectLines(page, "defaults head", "[data-pb-defaults-card] > .card-h .pb-h-acts", "button", 1);
    // A changed default adds one more action to its row.
    await page.locator("[data-pb-item] [data-pb-toggle]").first().click();
    await page.locator("[data-pb-reset-one]").first().waitFor({ state: "visible" });
    await expectLines(page, "changed button row", ".pb-row[data-pb-item]:has([data-pb-reset-one])", ".pb-row-name, .pb-row-snippet, .pb-row-acts button, .pb-row-acts .switch", 2);
    await expectLines(page, "defaults head with reset", "[data-pb-defaults-card] > .card-h .pb-h-acts", "button", 1);
  }));

  test(`${shape.name}: an extension update sits beside its button`, at("#/auto/hooks/ext/github", async (page) => {
    await expectLines(page, "update strip", ".ext-update-bar", ".ext-update-bar-t, button", 1);
    assert.match(await page.locator(".ext-update-bar-t").innerText(), /0\.1\.0 → 0\.1\.1/);
  }));

  test(`${shape.name}: marketplace heads and entries`, at("#/auto/hooks/markets", async (page) => {
    await expectLines(page, "marketplace actions", ".market-h-acts", ".pill, button", 1);
    await expectLines(page, "marketplace name", ".card.market[data-market] > .market-h", ".market-t b, :scope > .pill", 1);
    await expectLines(page, "entry actions", ".market-act", ".pill, button", 1);
  }));

  test(`${shape.name}: a source policy takes two lines`, at("#/auto/hooks", (page) =>
    expectLines(page, "policy", ".policy", ".input-hit, .pick, .icon-btn", 2)));

  test(`${shape.name}: message reply rules`, at("#/auto/hooks/ext/larkx", async (page) => {
    await expectLines(page, "rules head", ".mt-root .card-h", ".h-t, .seg, .btn", shape.locale === "zh-CN" ? 2 : 3);
    await expectLines(page, "rule actions", ".mt-rule-row", ".mt-row-metrics, .mt-row-ops > *", 1);
    await page.locator("[data-mt-new]").first().click();
    await expectLines(page, "new rule head", ".mt-sheet-head", "h3, button", 1);
    await expectLines(page, "match types", ".mt-sheet .seg:has([data-mt-filter-mode])", "button", shape.locale === "zh-CN" ? 1 : 2);
    assert.equal(await page.locator(".mt-sheet-title h3").evaluate((el) => el.scrollWidth > el.clientWidth), false);
  }));

  test(`${shape.name}: small models`, at("#/auto/hooks/ext/small-model", async (page) => {
    await expectLines(page, "providers head", ".mt-root .card-h", ".h-t, button", 1);
    await expectLines(page, "provider actions", ".mt-actions", "button", 1);
  }));

  test(`${shape.name}: a saved message keeps its locate button inside the card`, at("#/auto/kb", async (page) => {
    await page.locator("#kb-list-scroll .kb-row, #kb-list-scroll [data-kb], #kb-list-scroll li, #kb-list-scroll button").first().click();
    await page.locator(".kb-src-more > summary").first().click();
    const button = page.locator(".kb-material-msgs [data-kb-locate-message]:not([data-kb-topic-root])");
    await button.first().waitFor({ state: "visible" });
    const inside = await button.evaluateAll((list) => list.map((el) => el.getBoundingClientRect().right <= el.closest(".kb-material-msgs").getBoundingClientRect().right));
    assert.ok(inside.every(Boolean), JSON.stringify(inside));
    assert.equal(await button.first().getAttribute("aria-label"), shape.locale === "zh-CN" ? "在会话中定位来源消息" : "Locate the source message in the conversation");
  }));

  test(`${shape.name}: an extension page has one way back, to Integrations`, at("#/auto/hooks", async (page) => {
    await page.evaluate(() => { location.hash = "#/auto/hooks/ext/larkx"; });
    await page.locator(".sub-head h3").first().waitFor({ state: "visible" });
    assert.equal(await page.locator(".sub-back").isVisible(), false);
    await page.locator("#v-auto > .d-head .back").tap();
    await page.waitForFunction(() => location.hash === "#/auto/hooks");
  }));

  test(`${shape.name}: an extension opened from a link goes back to Integrations`, at("#/auto/hooks/ext/larkx", async (page) => {
    const back = page.locator("#v-auto > .d-head .back");
    await page.locator(".sub-head h3").first().waitFor({ state: "visible" });
    await back.tap();
    await page.waitForFunction(() => location.hash === "#/auto/hooks");
    // The system gesture and a reload walk the same steps.
    await page.goForward();
    await page.waitForFunction(() => location.hash === "#/auto/hooks/ext/larkx");
    await page.reload();
    await page.locator(".sub-head h3").first().waitFor({ state: "visible" });
    await page.goBack();
    await page.waitForFunction(() => location.hash === "#/auto/hooks");
    await page.locator(".ext-row").first().waitFor({ state: "visible" });
    await page.goBack();
    await page.waitForFunction(() => !location.hash.startsWith("#/auto"));
  }));

  test(`${shape.name}: a shortcut with many places and a change keeps its name`, at("#/auto/hooks/ext/prompt-buttons", async (page) => {
    await page.locator("[data-pb-item] [data-pb-toggle]").first().click();
    await page.locator("[data-pb-reset-one]").first().waitFor({ state: "visible" });
    // The tightest row: several places and a change at once.
    await page.evaluate(() => {
      const changed = document.querySelector(".pb-row[data-pb-item] .pb-row-top > .pill.info"), top = document.querySelector(".pb-row-top:has(.pb-mount-count)");
      if (!top.contains(changed)) top.append(changed.cloneNode(true));
    });
    for (const width of [360, 390]) {
      await page.setViewportSize({ width, height: 780 });
      const rows = await page.locator(".pb-row[data-pb-item]").evaluateAll((list) => list.map((row) => {
        const name = row.querySelector(".pb-row-name"), top = row.querySelector(".pb-row-top"), right = top.getBoundingClientRect().right;
        const range = document.createRange(); range.selectNodeContents(name);
        const words = range.getBoundingClientRect().width, box = name.getBoundingClientRect().width;
        return {
          name: box >= Math.min(words, 60) - .5, gap: box <= words + 1,
          whole: [...top.querySelectorAll(".pill:not(.pb-mount)")].filter((el) => el.checkVisibility()).every((el) => el.scrollWidth <= el.clientWidth),
          inside: [...top.children].filter((el) => el.checkVisibility()).every((el) => el.getBoundingClientRect().right <= right + 1),
          places: top.querySelectorAll(".pb-mount-rest").length, count: top.querySelector(".pb-mount-count")?.textContent,
        };
      }));
      assert.ok(rows.some((row) => row.places > 0), "one shortcut shows up in several places");
      for (const row of rows) assert.deepEqual([row.name, row.gap, row.whole, row.inside, row.count], [true, true, true, true, row.places ? `+${row.places}` : undefined], `${width} ${JSON.stringify(row)}`);
    }
  }));

  test(`${shape.name}: the starter library keeps its names on screen`, at("#/auto/hooks/ext/prompt-buttons", async (page) => {
    await page.locator("[data-pb-starters-fold] > summary").click();
    await page.locator(".pb-row[data-pb-starter]").first().waitFor({ state: "visible" });
    for (const width of [360, 390]) {
      await page.setViewportSize({ width, height: 780 });
      const rows = await page.locator(".pb-row[data-pb-starter]").evaluateAll((list) => list.map((row) => {
        const name = row.querySelector(".pb-row-name"), { left, right } = row.getBoundingClientRect();
        return {
          id: row.dataset.pbStarter, name: name.clientWidth > 0 && name.scrollWidth <= name.clientWidth,
          inside: [...row.querySelectorAll(".pb-row-top > *, .pb-row-acts > *")].every((el) => el.getBoundingClientRect().left >= left - 1 && el.getBoundingClientRect().right <= right + 1),
        };
      }));
      assert.ok(rows.length > 0);
      assert.deepEqual(rows.filter((row) => !row.name || !row.inside), [], `${width}`);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 0);
    }
  }));

  test(`${shape.name}: knowledge base rules and map`, at("#/auto/hooks/ext/kb", async (page) => {
    await expectLines(page, "rules footer", ".kb-set-actions", ".muted, button", 1);
    await page.evaluate(() => { location.hash = "#/auto/kb/map"; });
    await expectLines(page, "map bar", ".kb-map-bar", "#kb-map-back, h2, .seg", 1);
    assert.equal(await page.locator("#kb-map-back").getAttribute("aria-label"), shape.locale === "zh-CN" ? "返回档案库" : "Back to library");
  }));
}
