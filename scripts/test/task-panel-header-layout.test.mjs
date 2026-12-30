// Browser/CDP regressions for the task panel header tally geometry.
// Skipped unless COLLIE_TEST_CDP is set; COLLIE_TEST_PLAYWRIGHT locates Playwright.
// COLLIE_TEST_CDP=http://127.0.0.1:10006 \
// COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright \
//   node --test scripts/test/task-panel-header-layout.test.mjs
import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { cdpEndpoint, installDemoRoute } from "./activity-log-browser-harness.mjs";

const skip = !cdpEndpoint;
let browser;
before(async () => {
  if (cdpEndpoint) {
    const require = createRequire(import.meta.url);
    const { chromium } = require(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
    browser = await chromium.connectOverCDP(cdpEndpoint, { noDefaults: true });
  }
});
after(async () => {
  await browser?.close().catch(() => {});
});

const PIN_INIT = "localStorage.setItem('collie.taskDockPinned', JSON.stringify(true));"
  + "localStorage.setItem('collie.taskDockWidth', JSON.stringify(314));";
// Force all four tally states so the English labels wrap at 314px.
const FOUR_STATES_INIT = `
  const probe = setInterval(() => {
    const box = document.querySelector('.tp-tally');
    if (!box || box.querySelector('.work')) return;
    const work = document.createElement('span');
    work.className = 'work';
    work.textContent = '1 Working';
    const ship = box.querySelector('.ship');
    if (ship) box.insertBefore(work, ship); else box.appendChild(work);
  }, 50);
`;

async function openPanel({ width = 1440, height = 1000, mobile = false, locale = "en-US", pinned = false, fourStates = false } = {}) {
  const context = await browser.newContext({
    viewport: { width, height }, isMobile: mobile, hasTouch: mobile,
    deviceScaleFactor: mobile ? 2 : 1, serviceWorkers: "block",
    reducedMotion: "reduce", locale,
  });
  const init = (pinned ? PIN_INIT : "") + (fourStates ? FOUR_STATES_INIT : "");
  if (init) await context.addInitScript(init);
  await installDemoRoute(context);
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  await page.goto("http://collie-test.local/#/duomu", { waitUntil: "networkidle" });
  await page.click("#task-btn");
  await page.waitForSelector("#task-panel:not([hidden]) .tp-h");
  if (fourStates) await page.waitForFunction(() => document.querySelectorAll(".tp-tally > span").length >= 4);
  else await page.waitForTimeout(400);
  return { context, page, errors };
}

const geometryOf = () => {
  const panel = document.querySelector("#task-panel");
  const head = panel.querySelector(".tp-h");
  const title = panel.querySelector(".tp-title");
  const controls = panel.querySelector(".tp-controls");
  const close = panel.querySelector('[data-task-control="close"]');
  const tally = panel.querySelector(".tp-tally");
  const spans = [...tally.querySelectorAll(":scope > span")];
  const rows = new Map();
  for (const span of spans) {
    const rect = span.getBoundingClientRect();
    const key = Math.round(rect.top / 4) * 4;
    if (!rows.has(key)) rows.set(key, []);
    rows.get(key).push(Math.round(rect.left));
  }
  const controlsHidden = !controls || getComputedStyle(controls).display === "none";
  const overlap = (a, b) => !(a.bottom <= b.top || b.bottom <= a.top);
  return {
    headHeight: Math.round(head.getBoundingClientRect().height),
    closeOnTitleLine: controlsHidden ? null : overlap(close.getBoundingClientRect(), title.getBoundingClientRect()),
    controlsHidden,
    pinned: panel.hasAttribute("data-pinned"),
    rowCount: rows.size,
    lineStarts: [...rows.values()].map((line) => line[0]),
    noLeadingPseudo: spans.every((span) => ["none", "normal"].includes(getComputedStyle(span, "::before").content)),
    trailingDots: spans.slice(0, -1).every((span) => getComputedStyle(span, "::after").content.includes("·")),
    noTrailingDot: ["none", "normal"].includes(getComputedStyle(spans[spans.length - 1], "::after").content),
    docOverflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
    panelOverflow: panel.scrollWidth - panel.clientWidth,
  };
};

test("English floating 400px panel keeps the close button on the header's first line", { skip }, async () => {
  const { context, page, errors } = await openPanel({ locale: "en-US" });
  try {
    const geometry = await page.evaluate(geometryOf);
    assert.equal(geometry.pinned, false);
    assert.equal(geometry.closeOnTitleLine, true, "close button stays on the title row");
    assert.ok(geometry.headHeight <= 60, `header stays one line tall, got ${geometry.headHeight}px`);
    assert.equal(geometry.docOverflow, 0);
    assert.equal(geometry.panelOverflow, 0);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
});

test("Chinese floating 400px panel renders the tally without overflow or orphan separators", { skip }, async () => {
  const { context, page, errors } = await openPanel({ locale: "zh-CN" });
  try {
    const geometry = await page.evaluate(geometryOf);
    assert.equal(geometry.closeOnTitleLine, true);
    assert.equal(geometry.noLeadingPseudo, true);
    assert.equal(geometry.trailingDots, true);
    assert.equal(geometry.noTrailingDot, true);
    assert.equal(geometry.docOverflow, 0);
    assert.equal(geometry.panelOverflow, 0);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
});

test("Pinned 314px English panel wraps four tally states without a line-leading separator", { skip }, async () => {
  const { context, page, errors } = await openPanel({ locale: "en-US", pinned: true, fourStates: true });
  try {
    const geometry = await page.evaluate(geometryOf);
    assert.equal(geometry.pinned, true);
    assert.ok(geometry.rowCount >= 2, "four English states wrap onto multiple lines");
    assert.equal(geometry.noLeadingPseudo, true, "no item carries a leading ::before separator");
    assert.equal(geometry.trailingDots, true, "separators trail the previous item instead");
    assert.equal(geometry.noTrailingDot, true);
    assert.equal(new Set(geometry.lineStarts).size, 1, "wrapped lines share one left edge, no orphan dot");
    assert.equal(geometry.docOverflow, 0);
    assert.equal(geometry.panelOverflow, 0);
    assert.deepEqual(errors, []);
  } finally {
    await context.close();
  }
});

test("Phone panels hide header controls and wrap the tally without horizontal overflow", { skip }, async () => {
  for (const [locale, width] of [["en-US", 390], ["zh-CN", 320]]) {
    const { context, page, errors } = await openPanel({ width, height: 844, mobile: true, locale, fourStates: locale === "en-US" });
    try {
      const geometry = await page.evaluate(geometryOf);
      assert.equal(geometry.controlsHidden, true);
      assert.equal(geometry.noLeadingPseudo, true);
      assert.equal(geometry.trailingDots, true);
      assert.equal(geometry.docOverflow, 0);
      assert.equal(geometry.panelOverflow, 0);
      assert.deepEqual(errors, []);
    } finally {
      await context.close();
    }
  }
});
