// Headless Chromium E2E regressions for the multi-file accordion sticky diff
// drawer across desktop (1440px), foldable unfolded (720px), and mobile (390px),
// covering worker and ordinary managed panes, sticky scroll headers, expand/collapse,
// dynamic selection quoting, and live zh/en language switching.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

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

async function openPane(t, { width, height, mobile = false, lang = "zh", theme = "light", readOnlyExt = false }, hash) {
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
  if (readOnlyExt) {
    await context.route("http://collie-test.local/demo.js", (route) => {
      const src = readFileSync(path.join(demoDir, "demo.js"), "utf8")
        .replace(/(\{\s*id:\s*"cd-2"[^\n]*?)can_send:\s*true/, "$1can_send: false");
      return route.fulfill({ status: 200, contentType: "application/javascript; charset=utf-8", body: src });
    });
  }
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

test("desktop worker pane: 32-34px controls, expand/collapse all, sticky header, focus-preserving i18n, and partial/cross-file selection quotes", async (t) => {
  const { page, errors } = await openPane(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "#/p/w6%3Ap1%40macbook");

  await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");

  // Verify desktop control sizes (32-34px baseline, including sticky file header) and zero horizontal overflow.
  const desktopMetrics = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const close = dlg.querySelector('[data-diff-action="close"]');
    const toggle = dlg.querySelector('[data-diff-action="toggle-all"]');
    const head = dlg.querySelector('[data-diff-toggle="0"]');
    const qbtn = dlg.querySelector('[data-diff-action="quote-snippet"]');
    const pill = dlg.querySelector(".worker-diff-summary-pill")?.textContent?.replace(/\s+/g, " ").trim() || "";
    return {
      closeH: Math.round(close.getBoundingClientRect().height),
      toggleH: Math.round(toggle.getBoundingClientRect().height),
      headH: Math.round(head.getBoundingClientRect().height),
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
  assert.ok(desktopMetrics.closeH >= 32 && desktopMetrics.closeH <= 34, `desktop close height ${desktopMetrics.closeH}`);
  assert.ok(desktopMetrics.toggleH >= 32 && desktopMetrics.toggleH <= 34, `desktop toggle height ${desktopMetrics.toggleH}`);
  assert.ok(desktopMetrics.headH >= 32 && desktopMetrics.headH <= 34, `desktop file head height ${desktopMetrics.headH}`);
  assert.ok(desktopMetrics.qbtnH >= 32 && desktopMetrics.qbtnH <= 34, `desktop quote height ${desktopMetrics.qbtnH}`);
  assert.ok(desktopMetrics.overflowX <= 1, `desktop dialog overflowX=${desktopMetrics.overflowX}`);

  // Expand all -> 4 open, then collapse all -> 0 open, then expand all -> 4 open again.
  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  let toggleState = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    return {
      openCount: dlg.querySelectorAll(".worker-diff-file[data-open='1']").length,
      toggleText: dlg.querySelector('[data-diff-action="toggle-all"]').textContent.trim(),
    };
  });
  assert.equal(toggleState.openCount, 4);
  assert.equal(toggleState.toggleText, "全部收起");

  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  toggleState = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    return {
      openCount: dlg.querySelectorAll(".worker-diff-file[data-open='1']").length,
      toggleText: dlg.querySelector('[data-diff-action="toggle-all"]').textContent.trim(),
    };
  });
  assert.equal(toggleState.openCount, 0);
  assert.equal(toggleState.toggleText, "全部展开");

  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  const sticky = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const acc = dlg.querySelector(".worker-diff-accordion");
    const openCount = dlg.querySelectorAll(".worker-diff-file[data-open='1']").length;
    acc.scrollTop = 260;
    const accTop = acc.getBoundingClientRect().top;
    const headTop = dlg.querySelector('[data-diff-toggle="0"]').getBoundingClientRect().top;
    return { openCount, scrollTop: acc.scrollTop, delta: Math.abs(headTop - accTop) };
  });
  assert.equal(sticky.openCount, 4);
  assert.ok(sticky.scrollTop >= 200, `expected scrollTop >= 200, got ${sticky.scrollTop}`);
  assert.ok(sticky.delta <= 2, `sticky header drifted by ${sticky.delta}px`);

  // Live language switch while keyboard focus is inside a diff code region:
  // focus stays on the same code region, scrollTop is preserved, zero leftover CJK.
  const enState = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const code = dlg.querySelector('.worker-diff-code[data-diff-path="CHANGELOG.md"]');
    code.focus({ preventScroll: true });
    window.DuomuI18n.setLang("en");
    const acc = dlg.querySelector(".worker-diff-accordion");
    return {
      sameFocusNode: document.activeElement === code,
      activeClass: document.activeElement?.className || "",
      text: dlg.innerText,
      scrollTop: acc.scrollTop,
      openCount: dlg.querySelectorAll(".worker-diff-file[data-open='1']").length,
    };
  });
  assert.equal(enState.sameFocusNode, true, `focus lost on lang switch: ${enState.activeClass}`);
  assert.equal(enState.openCount, 4);
  assert.ok(enState.scrollTop >= 200, `scrollTop lost on lang switch: ${enState.scrollTop}`);
  assert.match(enState.text, /Turn file diff/);
  assert.match(enState.text, /Collapse all/);
  assert.match(enState.text, /Quote to composer/);
  assert.doesNotMatch(enState.text, /[\u4e00-\u9fff]/);

  // Pressing Esc after a live language switch still restores focus to the re-rendered trigger button.
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  const restoredTrigger = await page.evaluate(() => ({
    tag: document.activeElement?.tagName || "",
    cls: document.activeElement?.className || "",
    turnFile: document.activeElement?.dataset?.turnFile || "",
    title: document.activeElement?.getAttribute?.("title") || "",
  }));
  assert.equal(restoredTrigger.tag, "BUTTON");
  assert.match(restoredTrigger.cls, /worker-turn-file/);
  assert.equal(restoredTrigger.turnFile, "0");
  assert.equal(restoredTrigger.title, "CHANGELOG.md");

  // Switch back to zh, reopen diff, and test half-line selection quoting (must not expand to whole line).
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");
  await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const line = dlg.querySelector('.worker-diff-code[data-diff-path="CHANGELOG.md"] .worker-diff-line[data-line-no="3"] code');
    const textNode = line.firstChild;
    const range = document.createRange();
    range.setStart(textNode, 1);
    range.setEnd(textNode, 4); // "## " inside "+## v1.4.0"
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  });
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  assert.equal(await page.locator("#input").inputValue(), "> CHANGELOG.md:3\n> ## \n");

  // Reopen, expand all, and test partial start/end multi-line selection inside file #2.
  await page.locator("#input").fill("");
  await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");
  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const lines = dlg.querySelectorAll('.worker-diff-code[data-diff-path="docs/upgrade-v1.4.md"] .worker-diff-line[data-line-no] code');
    const range = document.createRange();
    range.setStart(lines[0].firstChild, 3); // "Upgrading to v1.4"
    range.setEnd(lines[2].firstChild, 10);  // "+## Config"
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  });
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  assert.equal(
    await page.locator("#input").inputValue(),
    "> docs/upgrade-v1.4.md:1-3\n> Upgrading to v1.4\n> +\n> +## Config\n",
  );

  // Reopen, expand all, and test cross-file selection across file #1 and file #2.
  await page.locator("#input").fill("");
  await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");
  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const firstLines = dlg.querySelectorAll('.worker-diff-code[data-diff-path="CHANGELOG.md"] .worker-diff-line[data-line-no] code');
    const secondLines = dlg.querySelectorAll('.worker-diff-code[data-diff-path="docs/upgrade-v1.4.md"] .worker-diff-line[data-line-no] code');
    const lastFirst = firstLines[firstLines.length - 1].firstChild;
    const range = document.createRange();
    range.setStart(lastFirst, 1);
    range.setEnd(secondLines[0].firstChild, 12);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(range);
  });
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  const crossVal = await page.locator("#input").inputValue();
  assert.match(crossVal, /^> CHANGELOG\.md:\d+\n>/);
  assert.match(crossVal, /\n\n> docs\/upgrade-v1\.4\.md:1\n> \+# Upgrading\n$/);

  // Expand all -> collapse file #2 -> drag-select with real mouse across file #1 over collapsed file #2 into file #3:
  // hidden DOM lines from collapsed file #2 must NOT be included in the quoted draft.
  await page.locator("#input").fill("");
  await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");
  await page.locator('dialog.worker-diff [data-diff-action="toggle-all"]').click();
  await page.locator('dialog.worker-diff [data-diff-toggle="1"]').click();
  const dragCoords = await page.evaluate(() => {
    const dlg = document.querySelector("dialog.worker-diff[open]");
    const collapsedBody = dlg.querySelector('[data-diff-file-index="1"] .worker-diff-file-body');
    const hiddenCodePresent = !!collapsedBody?.hidden && !!collapsedBody.querySelector(".worker-diff-code");
    const startCode = dlg.querySelector('.worker-diff-code[data-diff-path="CHANGELOG.md"] .worker-diff-line[data-line-no="33"] code');
    const endLines = dlg.querySelectorAll('.worker-diff-code[data-diff-path="config/defaults.yaml"] .worker-diff-line[data-line-no] code');
    const endCode = endLines[Math.min(3, endLines.length - 1)];
    startCode.scrollIntoView({ block: "center" });
    const sr = startCode.getBoundingClientRect();
    const er = endCode.getBoundingClientRect();
    return {
      hiddenCodePresent,
      startX: sr.left + 8,
      startY: sr.top + sr.height / 2,
      endX: er.left + Math.min(80, Math.max(12, er.width - 4)),
      endY: er.top + er.height / 2,
    };
  });
  assert.equal(dragCoords.hiddenCodePresent, true, "expected collapsed file #2 to retain hidden code node");
  await page.mouse.move(dragCoords.startX, dragCoords.startY);
  await page.mouse.down();
  await page.mouse.move(dragCoords.endX, dragCoords.endY, { steps: 10 });
  await page.mouse.up();
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));
  const skipCollapsedVal = await page.locator("#input").inputValue();
  assert.match(skipCollapsedVal, /^> CHANGELOG\.md:33\n>/);
  assert.match(skipCollapsedVal, /\n\n> config\/defaults\.yaml:\d+(?:-\d+)?\n>/);
  assert.doesNotMatch(skipCollapsedVal, /docs\/upgrade-v1\.4\.md|Upgrading to v1\.4|Configuration/);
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

test("writable external session quotes into external composer", async (t) => {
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
  assert.match(quoted.xInput, /^> src\/store\/useCart\.ts\n/);
  assert.equal(quoted.superInput, "");
  assert.deepEqual(errors, []);
});

test("read-only external session quotes into main composer and toast jump navigates to #/collie with focus", async (t) => {
  const { page, errors } = await openPane(t, { width: 1440, height: 900, mobile: false, lang: "zh", readOnlyExt: true }, "#/x/cd-2");
  const xComposerHidden = await page.evaluate(() => !!document.querySelector("#x-composer")?.hidden);
  assert.equal(xComposerHidden, true);

  await page.locator("#x-thread .worker-turn-receipt .worker-turn-file").first().click();
  await page.waitForSelector("dialog.worker-diff[open]");
  await page.locator('dialog.worker-diff [data-diff-action="quote-snippet"]').click();
  await page.waitForFunction(() => !document.querySelector("dialog.worker-diff[open]"));

  const quoted = await page.evaluate(() => ({
    xInput: document.querySelector("#x-input")?.value || "",
    superInput: document.querySelector("#super-input")?.value || "",
    toastAct: document.querySelector(".toast .toast-act")?.textContent?.trim() || "",
  }));
  assert.equal(quoted.xInput, "");
  assert.match(quoted.superInput, /^> src\/store\/useCart\.ts\n/);
  assert.ok(quoted.toastAct.length > 0, "expected toast jump button (.toast-act)");

  await page.locator(".toast .toast-act").click();
  await page.waitForFunction(() => location.hash === "#/collie");
  const landed = await page.evaluate(() => ({
    hash: location.hash,
    activeId: document.activeElement?.id || "",
    superInput: document.querySelector("#super-input")?.value || "",
  }));
  assert.equal(landed.hash, "#/collie");
  assert.equal(landed.activeId, "super-input");
  assert.match(landed.superInput, /^> src\/store\/useCart\.ts\n/);
  assert.deepEqual(errors, []);
});

test("foldable (720px) stays floating sheet while mobile (390px) uses bottom sheet, both with 44px targets and sticky headers", async (t) => {
  for (const vp of [
    { name: "foldable", width: 720, height: 880, lang: "zh", bottomSheet: false },
    { name: "mobile-zh", width: 390, height: 844, lang: "zh", bottomSheet: true },
    { name: "mobile-en", width: 390, height: 844, lang: "en", bottomSheet: true },
  ]) {
    const { page, errors } = await openPane(t, { width: vp.width, height: vp.height, mobile: true, lang: vp.lang }, "#/p/w6%3Ap1%40macbook");
    await page.locator("#thread .worker-turn-receipt .worker-turn-file").first().click();
    await page.waitForSelector("dialog.worker-diff[open]");

    const check = await page.evaluate(() => {
      const hitOf = (el) => {
        const r = el.getBoundingClientRect();
        const af = getComputedStyle(el, "::after");
        const hasAf = af.content && af.content !== "none" && af.position === "absolute";
        return {
          w: Math.round(r.width), h: Math.round(r.height),
          hitW: Math.round(Math.max(r.width, hasAf ? (parseFloat(af.width) || 0) : 0)),
          hitH: Math.round(Math.max(r.height, hasAf ? (parseFloat(af.height) || 0) : 0)),
        };
      };
      const dlg = document.querySelector("dialog.worker-diff[open]");
      const acc = dlg.querySelector(".worker-diff-accordion");
      acc.scrollTop = 220;
      const head = dlg.querySelector('[data-diff-toggle="0"]');
      const close = hitOf(dlg.querySelector('[data-diff-action="close"]'));
      const toggle = hitOf(dlg.querySelector('[data-diff-action="toggle-all"]'));
      const qbtn = hitOf(dlg.querySelector('[data-diff-action="quote-snippet"]'));
      return {
        dlgRect: dlg.getBoundingClientRect().toJSON(),
        docOverflow: document.documentElement.scrollWidth - window.innerWidth,
        dlgOverflow: dlg.scrollWidth - dlg.clientWidth,
        closeH: close.h, closeW: close.w, closeHitW: close.hitW, closeHitH: close.hitH,
        toggleH: toggle.h, toggleHitH: toggle.hitH,
        headH: Math.round(head.getBoundingClientRect().height),
        qbtnH: qbtn.h, qbtnHitH: qbtn.hitH,
        stickyDelta: Math.abs(head.getBoundingClientRect().top - acc.getBoundingClientRect().top),
      };
    });
    assert.ok(check.docOverflow <= 1, `${vp.name} docOverflow=${check.docOverflow}`);
    assert.ok(check.dlgOverflow <= 1, `${vp.name} dlgOverflow=${check.dlgOverflow}`);
    assert.ok(check.closeH <= 34 && check.closeW <= 34 && check.closeHitH >= 44 && check.closeHitW >= 44,
      `${vp.name} close=${check.closeW}x${check.closeH} hit=${check.closeHitW}x${check.closeHitH}`);
    assert.ok(check.toggleH <= 34 && check.toggleHitH >= 44, `${vp.name} toggleH=${check.toggleH}/${check.toggleHitH}`);
    assert.ok(check.headH >= 44, `${vp.name} headH=${check.headH}`);
    assert.ok(check.qbtnH <= 34 && check.qbtnHitH >= 44, `${vp.name} qbtnH=${check.qbtnH}/${check.qbtnHitH}`);
    assert.ok(check.stickyDelta <= 2, `${vp.name} stickyDelta=${check.stickyDelta}`);
    if (vp.bottomSheet) {
      assert.ok(Math.abs(check.dlgRect.width - vp.width) <= 2, `${vp.name} expected full-width sheet, got ${check.dlgRect.width}`);
      assert.ok(Math.abs(vp.height - check.dlgRect.bottom) <= 2, `${vp.name} expected bottom-pinned sheet, bottom gap=${vp.height - check.dlgRect.bottom}`);
    } else {
      // Foldable 720px keeps a floating sheet with right margin and non-zero bottom clearance.
      assert.ok(check.dlgRect.width < vp.width - 16, `${vp.name} expected inset width, got ${check.dlgRect.width}`);
      assert.ok(Math.round(vp.width - check.dlgRect.right) >= 12, `${vp.name} expected right margin, got ${vp.width - check.dlgRect.right}`);
      assert.ok(Math.round(vp.height - check.dlgRect.bottom) >= 20, `${vp.name} expected non-bottom-pinned float, bottom gap=${vp.height - check.dlgRect.bottom}`);
    }
    assert.deepEqual(errors, []);
  }
});
