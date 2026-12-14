// Browser/CDP regressions for the generic "Switch Agent" handover entry.
// Skipped unless COLLIE_TEST_CDP is set; COLLIE_TEST_PLAYWRIGHT locates the
// Playwright install. The page is the built docs/demo tree (rebuilt by the
// maintainer after web/scripts changes); the demo answers /api/handover/switch
// and records attempts on window.__collieHandoverAttempts.
//
// COLLIE_TEST_CDP=http://127.0.0.1:10006 \
// COLLIE_TEST_PLAYWRIGHT=/path/to/node_modules/playwright \
//   node --test scripts/test/handover-switch-browser.test.mjs
import { after, before, test } from "node:test";
import assert from "node:assert/strict";
import { cdpEndpoint, connectBrowser, openDemoPage } from "./activity-log-browser-harness.mjs";

const skip = !cdpEndpoint;
let browser;
before(async () => {
  if (cdpEndpoint) browser = await connectBrowser();
});
after(async () => {
  if (browser) await browser.close();
});

const enc = (id) => encodeURIComponent(id);

async function openPane(page, id, { handover = true } = {}) {
  await page.goto(`http://collie-test.local/?clean#/p/${enc(id)}`, { waitUntil: "networkidle" });
  await page.waitForSelector("#detail:not([hidden])", { timeout: 20000 });
  await page.waitForFunction(
    (visible) => {
      const entry = document.querySelector("#more-menu [data-handover-open]");
      return !!entry && entry.hidden === !visible;
    },
    handover, { timeout: 10000 },
  );
}

async function openHandover(page) {
  await page.click('[data-menu="more-menu"]');
  await page.waitForSelector("#more-menu:not([hidden])");
  await page.click("#more-menu [data-handover-open='pane']");
  await page.waitForSelector("#router-picker[open]");
  await page.waitForSelector("#router-picker-go:not([disabled])", { timeout: 15000 });
}

// Step 1 picks the agent; the first primary click opens the preview step.
async function toPreview(page) {
  await page.click("#router-picker-go");
  await page.waitForSelector("#router-picker[data-handover-step='2'] .handover-brief-body [data-chars]", { timeout: 15000 });
  await page.waitForSelector("#router-picker-go:not([disabled])", { timeout: 15000 });
}

test("mobile: handover sheet keeps the note and footer reachable without overflow", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 390, height: 844, mobile: true, hash: "#/collie" });
  try {
    await openPane(page, "w2:p1@macbook");
    await openHandover(page);
    const step1 = await page.evaluate(() => ({
      note: document.querySelector("#router-picker-note").textContent,
      hint: document.querySelector("[name='router_machine']")?.closest("label")?.querySelector("small")?.textContent || "",
    }));
    assert.match(step1.note, /首轮目标与近期上下文/);
    assert.match(step1.hint, /沿用当前工作目录/);
    await toPreview(page);
    const info = await page.evaluate(() => {
      const dlg = document.querySelector("#router-picker").getBoundingClientRect();
      const ta = document.querySelector("textarea[name='handover_note']").getBoundingClientRect();
      const go = document.querySelector("#router-picker-go").getBoundingClientRect();
      return {
        title: document.querySelector("#router-picker-title").textContent,
        overflow: document.documentElement.scrollWidth - window.innerWidth,
        sheetWidth: dlg.width, sheetHeight: dlg.height,
        textareaVisible: ta.width > 200 && ta.top < window.innerHeight,
        goBottom: go.bottom,
      };
    });
    assert.equal(info.title, "确认交接内容");
    assert.ok(info.overflow <= 1, `horizontal overflow ${info.overflow}`);
    assert.ok(info.sheetWidth <= 391 && info.sheetHeight <= 845);
    assert.ok(info.textareaVisible);
    assert.ok(info.goBottom <= 844, "primary action must stay visible");
  } finally {
    await context.close();
  }
});

test("running source requires the exact interrupt confirm and cancel sends nothing", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/collie" });
  try {
    await openPane(page, "w2:p1@macbook");
    await openHandover(page);
    await toPreview(page);
    await page.fill("textarea[name='handover_note']", "移动端补充说明");
    await page.click("#router-picker-go");
    await page.waitForSelector("#ask[open]");
    const copy = await page.evaluate(() => ({
      title: document.querySelector("#ask-title").textContent,
      text: document.querySelector("#ask-text").textContent,
      ok: document.querySelector("#ask-ok").textContent,
      danger: document.querySelector("#ask-ok").classList.contains("warn"),
    }));
    assert.deepEqual(copy, {
      title: "中断当前轮次并切换？",
      text: "原会话正在运行。切换会中断当前这轮，随后关闭原会话并启动新 Agent。旧对话仍可翻看。",
      ok: "中断并切换",
      danger: true,
    });
    await page.click("[data-ask-cancel]");
    await page.waitForFunction(() => !document.querySelector("#ask").open);
    await page.waitForSelector("#router-picker[open]");
    const attempts = await page.evaluate(() => (window.__collieHandoverAttempts || []).length);
    assert.equal(attempts, 0, "cancel must not request");
    assert.equal(await page.inputValue("textarea[name='handover_note']"), "移动端补充说明");
  } finally {
    await context.close();
  }
});

test("idle source hands over directly and lands on the returned full pane id", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/collie" });
  try {
    await openPane(page, "w8:p1");
    await openHandover(page);
    await toPreview(page);
    await page.click("#router-picker-go");
    await page.waitForFunction(() => /#\/p\/h/.test(location.hash), null, { timeout: 20000 });
    const rec = await page.evaluate(() => window.__collieHandoverCalls.at(-1));
    assert.equal(rec.source_kind, "pane");
    assert.equal(rec.source_id, "w8:p1");
    assert.equal(rec.interrupt_confirmed, false);
    assert.match(new URL(page.url()).hash, /%3A/);
  } finally {
    await context.close();
  }
});

test("shell panes and history/external headers expose the right entry", { skip }, async () => {
  const { context, page } = await openDemoPage(browser, { width: 1440, height: 960, hash: "#/collie" });
  try {
    await openPane(page, "w7:p1", { handover: false });
    assert.equal(await page.evaluate(() => document.querySelector("#more-menu [data-handover-open]").hidden), true);

    await page.goto(`http://collie-test.local/?clean#/x/x3`, { waitUntil: "networkidle" });
    await page.waitForFunction(() => (document.querySelector("#x-thread")?.textContent || "").length > 20);
    assert.equal(await page.locator("#x-more-menu [data-handover-open]").count(), 1);

    await page.goto(`http://collie-test.local/?clean#/h/h1`, { waitUntil: "networkidle" });
    await page.waitForFunction(() => (document.querySelector("#x-name")?.textContent || "").length > 0);
    await page.click('[data-menu="x-more-menu"]');
    await page.waitForSelector("#x-more-menu:not([hidden])");
    await page.click("#x-more-menu [data-handover-open='ext']");
    await page.waitForSelector("#router-picker[open]");
    await page.waitForSelector("#router-picker-go:not([disabled])");
    await toPreview(page);
    await page.click("#router-picker-go");
    await page.waitForFunction(() => /#\/p\/h/.test(location.hash), null, { timeout: 20000 });
    const rec = await page.evaluate(() => window.__collieHandoverCalls.at(-1));
    assert.equal(rec.source_kind, "history");
    assert.equal(rec.source_id, "h1");
  } finally {
    await context.close();
  }
});
