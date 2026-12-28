// Headless Chromium E2E regressions for the multi-file accordion sticky diff
// drawer across desktop (1440px), foldable unfolded (720px), and mobile (390px),
// covering worker and ordinary managed panes, sticky scroll headers, expand/collapse,
// dynamic selection quoting, and live zh/en language switching.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const demo = "http://collie-test.local/";

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openPane(t, { width, height, mobile = false, lang = "zh", theme = "light" }, hash) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (route) => route.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
    localStorage.removeItem("duomu.topAlerts.snoozed.v1");
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.on("pageerror", (err) => errors.push(String(err)));
  await page.goto(demo + hash, { waitUntil: "domcontentloaded" });
  const threadSel = hash.startsWith("#/x/") ? "#x-thread" : "#thread";
  await page.waitForSelector(`${threadSel} .worker-turn-receipt .worker-turn-file`, { timeout: 15000 });
  return { page, errors };
}

test("desktop worker pane: multi-file accordion, sticky header, dynamic selection quote, and live zh/en switch", async (t) => {
  const { page, errors } = await openPane(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "#/p/w6%3Ap1%40macbook");

  await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");

  // Verify desktop control sizes (32px, not inflated to 44px) and zero horizontal overflow.
  const desktopMetrics = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const close = dlg.querySelector('[data-diff-action="close"]');
    const toggle = dlg.querySelector('[data-diff-action="toggle-all"]');
    const qbtn = dlg.querySelector('[data-diff-action="quote-snippet"]');
    const pill = dlg.querySelector(".worker-diff-summary-pill")?.textContent?.replace(/\s+/g, " ").trim() || "";
    return {
      closeH: Math.round(close.getBoundingClientRect().height),
      toggleH: Math.round(toggle.getBoundingClientRect().height),
      qbtnH: Math.round(qbtn.getBoundingClientRect().height),
      pill,
      files: dlg.querySelectorAll(".worker-diff-file").length,
      openCount: dlg.querySelectorAll(".worker-diff-file[data-open='1']").length,
      overflowX: dlg.scrollWidth - dlg.clientWidth,
    };
  });
  assert.equal(desktopMetrics.files, 4);
  assert.equal(desktopMetrics.openCount, 1);
  assert.match(desktopMetrics.pill, /\+59.*−6.*4 个文件/);
  assert.ok(desktopMetrics.closeH >= 32 && desktopMetrics.closeH <= 36, `desktop close height ${desktopMetrics.closeH}`);
  assert.ok(desktopMetrics.toggleH >= 32 && desktopMetrics.toggleH <= 36, `desktop toggle height ${desktopMetrics.toggleH}`);
  assert.ok(desktopMetrics.qbtnH >= 32 && desktopMetrics.qbtnH <= 36, `desktop quote height ${desktopMetrics.qbtnH}`);
  assert.ok(desktopMetrics.overflowX <= 1, `desktop dialog overflowX=${desktopMetrics.overflowX}`);

  // Expand all, scroll down inside the first long file, and verify sticky header pins to top of accordion.
  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  const sticky = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const acc = dlg.querySelector(".worker-diff-accordion");
    const openCount = dlg.querySelectorAll(".worker-diff-file[data-open='1']").length;
    const toggleText = dlg.querySelector('[data-diff-action="toggle-all"]').textContent.trim();
    acc.scrollTop = 260;
    const accTop = acc.getBoundingClientRect().top;
    const headTop = dlg.querySelector('[data-diff-toggle="0"]').getBoundingClientRect().top;
    return { openCount, toggleText, scrollTop: acc.scrollTop, delta: Math.abs(headTop - accTop) };
  });
  assert.equal(sticky.openCount, 4);
  assert.equal(sticky.toggleText, "全部收起");
  assert.ok(sticky.scrollTop >= 200, `expected scrollTop >= 200, got ${sticky.scrollTop}`);
  assert.ok(sticky.delta <= 2, `sticky header drifted by ${sticky.delta}px`);

  // Live language switch while dialog is open: zero leftover CJK and scrollTop preserved.
  const enState = await page.evaluate(() => {
    window.DuomuI18n.setLang("en");
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const acc = dlg.querySelector(".worker-diff-accordion");
    return {
      text: dlg.innerText,
      scrollTop: acc.scrollTop,
      openCount: dlg.querySelectorAll(".worker-diff-file[data-open='1']").length,
    };
  });
  assert.equal(enState.openCount, 4);
  assert.ok(enState.scrollTop >= 200, `scrollTop lost on lang switch: ${enState.scrollTop}`);
  assert.match(enState.text, /Turn file diff/);
  assert.match(enState.text, /Collapse all/);
  assert.match(enState.text, /Quote to composer/);
  assert.doesNotMatch(enState.text, /[\u4e00-\u9fff]/);

  // Switch back to zh, select two lines inside file #2, and quote into composer.
  await page.evaluate(() => {
    window.DuomuI18n.setLang("zh");
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const code = dlg.querySelector('.worker-diff-code[data-diff-path="docs/upgrade-v1.4.md"]');
    const lines = code.querySelectorAll(".worker-diff-line[data-line-no]");
    const range = document.createRange();
    range.setStart(lines[0], 0);
    range.setEnd(lines[1], lines[1].childNodes.length);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  });
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  const inputVal = await page.locator("#input").inputValue();
  assert.match(inputVal, /^> docs\/upgrade-v1\.4\.md:1-2\n> \+# Upgrading to v1\.4/);
  assert.deepEqual(errors, []);
});

test("ordinary managed pane renders receipt and multi-file sticky diff while quoting into its composer", async (t) => {
  const { page, errors } = await openPane(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "#/p/w3%3Ap1");
  await page.locator("#thread .worker-turn-receipt .worker-turn-file").nth(1).click();
  await page.waitForSelector("dialog.worker-diff[open]");
  const state = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    return {
      files: dlg.querySelectorAll(".worker-diff-file").length,
      secondOpen: dlg.querySelector('[data-diff-file-index="1"]')?.dataset.open === "1",
      firstOpen: dlg.querySelector('[data-diff-file-index="0"]')?.dataset.open === "1",
    };
  });
  assert.equal(state.files, 2);
  assert.equal(state.firstOpen, false);
  assert.equal(state.secondOpen, true);

  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  const inputVal = await page.locator("#input").inputValue();
  assert.match(inputVal, /^> internal\/orders\/list_test\.go\n/);
  assert.deepEqual(errors, []);
});

test("external session renders multi-file receipt and quotes into main composer when read-only", async (t) => {
  const { page, errors } = await openPane(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "#/x/cd-2");
  await page.locator("#x-thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");
  const count = await page.locator("dialog.worker-diff .worker-diff-file").count();
  assert.equal(count, 2);
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  const quoted = await page.evaluate(() => ({
    xInput: document.querySelector("#x-input")?.value || "",
    superInput: document.querySelector("#super-input")?.value || "",
  }));
  assert.match(quoted.xInput || quoted.superInput, /^> src\/store\/useCart\.ts\n/);
  assert.deepEqual(errors, []);
});

test("foldable (720px) and mobile (390px) touch layouts keep 44px targets, sticky headers, and zero horizontal overflow", async (t) => {
  for (const vp of [
    { name: "foldable", width: 720, height: 880, lang: "zh" },
    { name: "mobile-zh", width: 390, height: 844, lang: "zh" },
    { name: "mobile-en", width: 390, height: 844, lang: "en" },
  ]) {
    const { page, errors } = await openPane(t, { width: vp.width, height: vp.height, mobile: true, lang: vp.lang }, "#/p/w6%3Ap1%40macbook");
    await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
    await page.waitForSelector("dialog.worker-diff[open]");

    const check = await page.evaluate(() => {
      const dlg = document.querySelector("dialog.worker-diff[open]");
      const acc = dlg.querySelector(".worker-diff-accordion");
      acc.scrollTop = 220;
      const head = dlg.querySelector('[data-diff-toggle="0"]');
      const close = dlg.querySelector('[data-diff-action="close"]');
      const toggle = dlg.querySelector('[data-diff-action="toggle-all"]');
      const qbtn = dlg.querySelector('[data-diff-action="quote-snippet"]');
      return {
        dlgRect: dlg.getBoundingClientRect().toJSON(),
        docOverflow: document.documentElement.scrollWidth - window.innerWidth,
        dlgOverflow: dlg.scrollWidth - dlg.clientWidth,
        closeH: Math.round(close.getBoundingClientRect().height),
        closeW: Math.round(close.getBoundingClientRect().width),
        toggleH: Math.round(toggle.getBoundingClientRect().height),
        headH: Math.round(head.getBoundingClientRect().height),
        qbtnH: Math.round(qbtn.getBoundingClientRect().height),
        stickyDelta: Math.abs(head.getBoundingClientRect().top - acc.getBoundingClientRect().top),
      };
    });
    assert.ok(check.docOverflow <= 1, `${vp.name} docOverflow=${check.docOverflow}`);
    assert.ok(check.dlgOverflow <= 1, `${vp.name} dlgOverflow=${check.dlgOverflow}`);
    assert.ok(check.closeH >= 44 && check.closeW >= 44, `${vp.name} close=${check.closeW}x${check.closeH}`);
    assert.ok(check.toggleH >= 44, `${vp.name} toggleH=${check.toggleH}`);
    assert.ok(check.headH >= 44, `${vp.name} headH=${check.headH}`);
    assert.ok(check.qbtnH >= 44, `${vp.name} qbtnH=${check.qbtnH}`);
    assert.ok(check.stickyDelta <= 2, `${vp.name} stickyDelta=${check.stickyDelta}`);
    assert.deepEqual(errors, []);
  }
});
