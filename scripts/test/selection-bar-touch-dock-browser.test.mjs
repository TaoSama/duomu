// Browser regressions for touch-docked selection toolbar across folded phone,
// phone landscape, unfolded foldable (sidebar closed & open), desktop mouse,
// hybrid touch/mouse, agent session page, text-only focus-read mode, zh/en,
// and keyboard-open emulation.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { isPageError, openDemoPage } from "./activity-log-browser-harness.mjs";

let browser;

before(async () => {
  const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const { chromium } = createRequire(import.meta.url)(playwright);
  browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
});
after(async () => { await browser?.close(); });

async function openPage({ width, height, mobile, hash = "#/duomu", lang = "zh" }) {
  const errors = [];
  const locale = lang === "en" ? "en-US" : "zh-CN";
  const { context, page } = await openDemoPage(browser, { width, height, mobile, hash, locale });
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => { if (isPageError(m)) errors.push(m.text()); });
  page.setDefaultTimeout(8000);
  if (lang === "en") {
    await page.evaluate(() => { globalThis.DuomuI18n?.setPref?.("en"); });
    await page.waitForTimeout(80);
  }
  return { context, page, errors };
}

async function selectVisibleText(page, selector, { pointerType = "" } = {}) {
  await page.evaluate(() => {
    getSelection().removeAllRanges();
    document.dispatchEvent(new Event("selectionchange"));
  });
  await page.waitForSelector(".qbar.chat-quote-bar", { state: "hidden" });

  await page.evaluate(({ sel, pt }) => {
    const bodies = [...document.querySelectorAll(sel)];
    const target = bodies.find((el) => {
      const r = el.getBoundingClientRect();
      return r.height > 12 && r.top >= 80 && r.bottom <= innerHeight - 160;
    }) || bodies.at(-1);
    if (!target) throw new Error(`no selectable element for ${sel}`);
    target.scrollIntoView({ block: "center" });
    const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
    let node = null;
    while ((node = walker.nextNode())) {
      if (node.textContent.trim().length >= 4 && !node.parentElement?.closest("button, summary, input, textarea, select, .md-code-bar, .thumbs, .att")) break;
    }
    if (!node) throw new Error(`no text node inside ${sel}`);
    const start = node.textContent.search(/\S/);
    const range = document.createRange();
    range.setStart(node, start);
    range.setEnd(node, Math.min(start + 8, node.textContent.length));
    const rect = range.getBoundingClientRect();
    if (pt) {
      const hit = node.parentElement || target;
      hit.dispatchEvent(new PointerEvent("pointerdown", {
        bubbles: true, cancelable: true, isPrimary: true, button: 0,
        pointerType: pt, pointerId: 11, clientX: rect.left + 4, clientY: rect.top + 4,
      }));
      hit.dispatchEvent(new PointerEvent("pointerup", {
        bubbles: true, cancelable: true, isPrimary: true, button: 0,
        pointerType: pt, pointerId: 11, clientX: rect.right - 2, clientY: rect.top + 4,
      }));
    }
    const selObj = getSelection();
    selObj.removeAllRanges();
    selObj.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
  }, { sel: selector, pt: pointerType });

  await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
  await page.waitForTimeout(60);
}

async function measureBar(page, formSel = "#super-composer") {
  return page.evaluate((fSel) => {
    const rect = (el) => {
      if (!el) return null;
      const r = el.getBoundingClientRect();
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
    };
    const bar = document.querySelector(".qbar.chat-quote-bar");
    const form = document.querySelector(fSel);
    const cbox = form?.querySelector(".cbox");
    const ptx = document.querySelector("#ptx-bar:not([hidden])");
    const pend = document.querySelector("#pending-wrap:not([hidden])");
    const jump = document.querySelector("#super-jump:not([hidden]), #jump:not([hidden])");
    const restore = document.querySelector("#focus-restore-btn:not([hidden])");
    const btns = [...bar.querySelectorAll("button")].map((b) => {
      const r = b.getBoundingClientRect();
      const span = b.querySelector("span");
      return {
        width: Math.round(r.width),
        height: Math.round(r.height),
        left: r.left,
        right: r.right,
        labelVisible: span ? getComputedStyle(span).display !== "none" : false,
        isMain: b.classList.contains("q-main"),
        bg: getComputedStyle(b).backgroundColor,
      };
    });
    const spanGap = btns.length >= 2 ? btns.at(-1).right - btns[0].left : 0;
    return {
      docked: bar.classList.contains("is-docked"),
      formAbove: !!form?.classList.contains("chat-quote-above"),
      formFocusDock: !!form?.classList.contains("chat-quote-focus-dock"),
      justifyContent: getComputedStyle(bar).justifyContent,
      bar: rect(bar),
      cbox: rect(cbox),
      ptx: rect(ptx),
      pend: rect(pend),
      jump: rect(jump),
      restore: rect(restore),
      btns,
      spanGap,
      overflowX: document.documentElement.scrollWidth > innerWidth,
      selRect: getSelection().rangeCount ? rect(getSelection().getRangeAt(0)) : null,
    };
  }, formSel);
}

const overlap = (a, b, pad = 0) => !!(a && b
  && a.left < b.right + pad && a.right + pad > b.left
  && a.top < b.bottom + pad && a.bottom + pad > b.top);

test("unfolded foldable (710, sidebar closed & open) and landscape (844) match folded (390) docked toolbar without covering topic/pinned/composer/jump", async () => {
  // Baseline: folded phone 390x844
  let folded;
  {
    const { context, page, errors } = await openPage({ width: 390, height: 844, mobile: true });
    try {
      await page.waitForSelector("#super-composer .cbox", { state: "visible" });
      await selectVisibleText(page, "#super-thread .chat-quote-body");
      folded = await measureBar(page);
      assert.equal(folded.docked, true);
      assert.equal(folded.formAbove, true);
      assert.equal(folded.overflowX, false);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }

  for (const cfg of [
    { name: "foldable 710 sidebar closed", width: 710, height: 840, mobile: true, openSidebar: false, lang: "zh" },
    { name: "foldable 710 sidebar open", width: 710, height: 840, mobile: true, openSidebar: true, lang: "zh" },
    { name: "foldable 710 EN", width: 710, height: 840, mobile: true, openSidebar: false, lang: "en" },
    { name: "landscape 844x390", width: 844, height: 390, mobile: true, openSidebar: false, lang: "zh" },
  ]) {
    const { context, page, errors } = await openPage(cfg);
    try {
      await page.waitForSelector("#super-composer .cbox", { state: "visible" });
      if (cfg.openSidebar) {
        const toggle = page.locator("#v-duomu .sidebar-toggle").first();
        if (await toggle.isVisible()) await toggle.click();
        await page.waitForTimeout(160);
      }
      // Scroll up slightly so #super-jump is visible, and ensure pinned/pending bar is visible if present.
      await page.evaluate(() => {
        const sc = document.querySelector("#super-thread")?.parentElement;
        if (sc) { sc.scrollTop = Math.max(0, sc.scrollHeight - sc.clientHeight - 400); sc.dispatchEvent(new Event("scroll")); }
      });
      await page.waitForTimeout(120);
      await selectVisibleText(page, "#super-thread .chat-quote-body");
      const m = await measureBar(page);
      assert.equal(m.docked, true, `${cfg.name}: must be docked`);
      assert.equal(m.formAbove, true, `${cfg.name}: form must use chat-quote-above`);
      assert.equal(m.overflowX, false, `${cfg.name}: no horizontal overflow`);
      // Width follows .cbox closely.
      assert.ok(Math.abs(m.bar.left - m.cbox.left) <= 1, `${cfg.name}: bar.left (${m.bar.left}) must match cbox.left (${m.cbox.left})`);
      assert.ok(Math.abs(m.bar.width - m.cbox.width) <= 1, `${cfg.name}: bar.width (${m.bar.width}) must match cbox.width (${m.cbox.width})`);
      // Exact folded layout: same button count, order, size, compact cluster (not stretched apart).
      assert.equal(m.btns.length, folded.btns.length, `${cfg.name}: same button count as folded`);
      assert.ok(Math.abs(m.spanGap - folded.spanGap) <= 2, `${cfg.name}: buttons must not stretch apart (${m.spanGap} vs folded ${folded.spanGap})`);
      assert.equal(m.btns.every((b) => b.height === 32 && b.width === 32 && !b.labelVisible), true, `${cfg.name}: buttons must match folded 32x32 icon-only`);
      assert.equal(m.btns.find((b) => b.isMain).bg, folded.btns.find((b) => b.isMain).bg, `${cfg.name}: main quote button keeps accent fill`);
      // Must not cover .cbox, topic row (#ptx-bar), pinned/pending bar (#pending-wrap), or #super-jump.
      assert.ok(m.bar.bottom <= m.cbox.top + 0.5, `${cfg.name}: bar must sit above cbox`);
      if (m.ptx && m.ptx.height > 0) assert.equal(overlap(m.bar, m.ptx), false, `${cfg.name}: bar must not cover topic row`);
      if (m.pend && m.pend.height > 0) assert.equal(overlap(m.bar, m.pend), false, `${cfg.name}: bar must not cover pinned/pending bar`);
      if (m.jump && m.jump.height > 0) {
        assert.equal(overlap(m.bar, m.jump), false, `${cfg.name}: bar must not cover jump button`);
        const hit = await page.evaluate(() => {
          const j = document.querySelector("#super-jump:not([hidden])");
          const r = j.getBoundingClientRect();
          const el = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
          return !!el && j.contains(el);
        });
        assert.equal(hit, true, `${cfg.name}: #super-jump must stay clickable`);
      }
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }
});

test("desktop mouse keeps floating toolbar unchanged, and hybrid mouse vs touch switches cleanly", async () => {
  // Pure desktop 1440 with mouse
  {
    const { context, page, errors } = await openPage({ width: 1440, height: 900, mobile: false });
    try {
      await page.waitForSelector("#super-composer .cbox", { state: "visible" });
      await selectVisibleText(page, "#super-thread .chat-quote-body", { pointerType: "mouse" });
      const m = await measureBar(page);
      assert.equal(m.docked, false, "desktop mouse must float");
      assert.equal(m.formAbove, false);
      assert.ok(m.bar.width < m.cbox.width - 50, "floating toolbar must not stretch to composer width");
      assert.equal(m.btns.some((b) => b.labelVisible), true, "desktop floating toolbar keeps text labels");
      assert.ok(Math.abs(m.bar.bottom - m.selRect.top) < 40 || Math.abs(m.bar.top - m.selRect.bottom) < 40, "desktop toolbar floats near selection");
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }

  // Hybrid device (710 touch-capable): mouse selection floats, touch selection docks
  {
    const { context, page, errors } = await openPage({ width: 710, height: 840, mobile: true });
    try {
      await page.waitForSelector("#super-composer .cbox", { state: "visible" });
      await selectVisibleText(page, "#super-thread .chat-quote-body", { pointerType: "mouse" });
      const asMouse = await measureBar(page);
      assert.equal(asMouse.docked, false, "hybrid mouse selection must float");
      assert.equal(asMouse.formAbove, false);
      assert.ok(asMouse.bar.width < asMouse.cbox.width - 50, "hybrid mouse selection must float compactly near selection");
      assert.ok(Math.abs(asMouse.bar.bottom - asMouse.selRect.top) < 40 || Math.abs(asMouse.bar.top - asMouse.selRect.bottom) < 40, "hybrid mouse selection floats near selection");

      await selectVisibleText(page, "#super-thread .chat-quote-body", { pointerType: "touch" });
      const asTouch = await measureBar(page);
      assert.equal(asTouch.docked, true, "hybrid touch selection must dock");
      assert.equal(asTouch.formAbove, true);
      assert.ok(Math.abs(asTouch.bar.width - asTouch.cbox.width) <= 1);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }
});

test("agent session page and text-only focus-read mode dock cleanly on unfolded foldable without covering exit or jump buttons", async () => {
  // Agent session page on unfolded foldable 710
  {
    const { context, page, errors } = await openPage({ width: 710, height: 840, mobile: true, hash: "#/p/w3%3Ap1" });
    try {
      await page.waitForSelector("#composer .cbox", { state: "visible" });
      await page.waitForSelector("#thread .msg", { state: "visible" });
      await selectVisibleText(page, "#thread .msg");
      const m = await measureBar(page, "#composer");
      assert.equal(m.docked, true, "agent session page must dock on unfolded foldable");
      assert.equal(m.formAbove, true);
      assert.ok(Math.abs(m.bar.left - m.cbox.left) <= 1);
      assert.ok(Math.abs(m.bar.width - m.cbox.width) <= 1);
      assert.ok(m.bar.bottom <= m.cbox.top + 0.5);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }

  // Text-only focus-read mode on folded 390 and unfolded 710
  for (const shape of [
    { name: "focus-read 390", width: 390, height: 844, mobile: true },
    { name: "focus-read 710", width: 710, height: 840, mobile: true },
  ]) {
    const { context, page, errors } = await openPage(shape);
    try {
      await page.waitForSelector("#focus-composer-btn", { state: "visible" });
      await page.locator("#focus-composer-btn").click();
      await page.waitForSelector("#focus-restore-btn", { state: "visible" });
      await page.evaluate(() => {
        const sc = document.querySelector("#super-thread")?.parentElement;
        if (sc) { sc.scrollTop = Math.max(0, sc.scrollHeight - sc.clientHeight - 400); sc.dispatchEvent(new Event("scroll")); }
      });
      await page.waitForTimeout(120);
      await selectVisibleText(page, "#super-thread .chat-quote-body");
      const m = await measureBar(page, "#super-composer");
      assert.equal(m.docked, true, `${shape.name}: must dock`);
      assert.equal(m.formFocusDock, true, `${shape.name}: must use focus-bottom dock`);
      assert.ok(m.bar.bottom > shape.height - 100, `${shape.name}: must dock near bottom`);
      assert.ok(m.bar.right <= m.restore.left - 8, `${shape.name}: bar right (${m.bar.right}) must clear exit button (${m.restore.left})`);
      assert.equal(overlap(m.bar, m.restore, 6), false, `${shape.name}: bar must clear exit button touch hit area`);
      if (m.jump && m.jump.height > 0) {
        assert.equal(overlap(m.bar, m.jump), false, `${shape.name}: bar must not cover #super-jump in focus-read`);
        assert.ok(m.jump.bottom <= m.bar.top - 4, `${shape.name}: #super-jump must sit above docked bar`);
      }
      const exitHit = await page.evaluate(() => {
        const b = document.querySelector("#focus-restore-btn");
        const r = b.getBoundingClientRect();
        const el = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return !!el && b.contains(el);
      });
      assert.equal(exitHit, true, `${shape.name}: round exit button must stay clickable`);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }
});

test("keyboard-open emulation keeps toolbar docked above composer without overlapping selection or composer", async () => {
  for (const cfg of [
    { name: "phone 390 kb-open", width: 390, height: 844, kbHeight: 460, resizesVisual: false },
    { name: "foldable 710 kb-open", width: 710, height: 840, kbHeight: 470, resizesVisual: true },
    { name: "landscape 844 kb-open", width: 844, height: 390, kbHeight: 220, resizesVisual: false },
  ]) {
    const { context, page, errors } = await openPage({ width: cfg.width, height: cfg.height, mobile: true });
    try {
      await page.waitForSelector("#super-composer .cbox", { state: "visible" });
      if (!cfg.resizesVisual) await page.setViewportSize({ width: cfg.width, height: cfg.kbHeight });
      await page.evaluate(({ h, rv }) => {
        document.documentElement.style.setProperty("--vh", h + "px");
        document.documentElement.classList.add("kb-open");
        if (rv) document.documentElement.classList.add("split-typing");
        window.dispatchEvent(new Event("resize"));
      }, { h: cfg.kbHeight, rv: cfg.resizesVisual });
      await page.waitForTimeout(100);
      await selectVisibleText(page, "#super-thread .chat-quote-body");
      const m = await measureBar(page);
      assert.equal(m.docked, true, `${cfg.name}: must stay docked with keyboard open`);
      assert.equal(m.formAbove, true, `${cfg.name}: must stay above composer with keyboard open`);
      assert.ok(m.bar.top >= 0 && m.bar.bottom <= cfg.kbHeight + 1, `${cfg.name}: bar must remain in visible viewport above keyboard`);
      assert.ok(m.bar.bottom <= m.cbox.top + 0.5, `${cfg.name}: bar must clear .cbox`);
      assert.equal(m.overflowX, false, `${cfg.name}: no horizontal overflow`);
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }
});

async function disablePromptButtons(page) {
  await page.evaluate(() => { location.hash = "#/auto/hooks/ext/prompt-buttons"; });
  await page.locator("[data-ext-disable]").waitFor({ state: "visible" });
  await page.locator("[data-ext-disable]").click();
  await page.locator("#ask-ok").click();
  await page.locator(".ext-danger [data-ext-enable]").waitFor({ state: "visible" });
  await page.evaluate(() => { location.hash = "#/duomu"; });
  await page.waitForSelector("#super-composer .cbox", { state: "visible" });
  await page.waitForTimeout(120);
}

async function selectNearReadingBottom(page, offsetFromBottom = 22) {
  await page.evaluate(() => {
    getSelection().removeAllRanges();
    document.dispatchEvent(new Event("selectionchange"));
  });
  await page.waitForSelector(".qbar.chat-quote-bar", { state: "hidden" });

  return page.evaluate((offset) => {
    const excluded = "button, summary, input, textarea, select, .reply-write, .settled-block, .rich-card, .md-code-bar, .md-code-fold, .md-table-tools, .thumbs, .att";
    const thread = document.querySelector("#super-thread");
    const scroller = thread.parentElement;
    // Scroll up into history so we are not pinned to scroll bottom.
    scroller.scrollTop = Math.max(0, Math.round((scroller.scrollHeight - scroller.clientHeight) * 0.45));
    const clip = scroller.getBoundingClientRect();
    let best = null;
    for (const body of thread.querySelectorAll(".chat-quote-body")) {
      const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
      let node = null;
      while ((node = walker.nextNode())) {
        if (node.textContent.trim().length < 4 || node.parentElement?.closest(excluded)) continue;
        const start = node.textContent.search(/\S/);
        const r = document.createRange();
        r.setStart(node, start);
        r.setEnd(node, Math.min(start + 6, node.textContent.length));
        const rect = r.getBoundingClientRect();
        if (rect.height > 8 && rect.height < 40) {
          const absTop = rect.top - clip.top + scroller.scrollTop;
          const desiredScroll = absTop - (clip.height - offset - rect.height);
          if (desiredScroll > 60 && desiredScroll < scroller.scrollHeight - scroller.clientHeight - 60) {
            best = { node, start, desiredScroll };
            break;
          }
        }
      }
      if (best) break;
    }
    if (!best) throw new Error("could not find history text node to place near reading bottom");
    scroller.scrollTop = Math.round(best.desiredScroll);
    const beforeScrollTop = scroller.scrollTop;
    const beforeClipBottom = scroller.getBoundingClientRect().bottom;
    const range = document.createRange();
    range.setStart(best.node, best.start);
    range.setEnd(best.node, Math.min(best.start + 6, best.node.textContent.length));
    const selRect = range.getBoundingClientRect();
    const hit = best.node.parentElement;
    hit.dispatchEvent(new PointerEvent("pointerdown", {
      bubbles: true, cancelable: true, isPrimary: true, button: 0,
      pointerType: "touch", pointerId: 21, clientX: selRect.left + 4, clientY: selRect.top + 4,
    }));
    hit.dispatchEvent(new PointerEvent("pointerup", {
      bubbles: true, cancelable: true, isPrimary: true, button: 0,
      pointerType: "touch", pointerId: 21, clientX: selRect.right - 2, clientY: selRect.top + 4,
    }));
    const selObj = getSelection();
    selObj.removeAllRanges();
    selObj.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    return {
      beforeScrollTop,
      beforeClipBottom,
      selTop: selRect.top,
      selBottom: selRect.bottom,
      text: range.toString(),
    };
  }, offsetFromBottom);
}

test("near-bottom history selection stays docked and clickable without scroll jump at 390, 844, 710 with quick buttons on and off", async () => {
  const cases = [
    { name: "390", width: 390, height: 844 },
    { name: "844", width: 844, height: 390 },
    { name: "710", width: 710, height: 840 },
  ];
  for (const quickOn of [true, false]) {
    for (const cfg of cases) {
      const tag = `${cfg.name} quick=${quickOn ? "on" : "off"}`;
      const { context, page, errors } = await openPage({ width: cfg.width, height: cfg.height, mobile: true });
      try {
        await page.waitForSelector("#super-composer .cbox", { state: "visible" });
        if (!quickOn) await disablePromptButtons(page);
        const picked = await selectNearReadingBottom(page, 22);
        assert.ok(picked.beforeClipBottom - picked.selTop <= 45, `${tag}: selection must sit near reading bottom`);

        await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
        // Wait across multiple layout/ResizeObserver turns (>126ms regression window).
        await page.waitForTimeout(350);

        const state = await page.evaluate(() => {
          const bar = document.querySelector(".qbar.chat-quote-bar");
          const form = document.querySelector("#super-composer");
          const cbox = form.querySelector(".cbox");
          const scroller = document.querySelector("#super-thread").parentElement;
          const copyBtn = bar.querySelector("[data-copy-fragment]");
          const cr = copyBtn?.getBoundingClientRect();
          const hit = cr ? document.elementFromPoint(cr.left + cr.width / 2, cr.top + cr.height / 2) : null;
          const br = bar.getBoundingClientRect();
          const cboxR = cbox.getBoundingClientRect();
          return {
            hidden: bar.hidden,
            docked: bar.classList.contains("is-docked"),
            above: form.classList.contains("chat-quote-above"),
            dock: form.classList.contains("chat-quote-dock"),
            cboxVis: getComputedStyle(cbox).visibility,
            scrollTop: scroller.scrollTop,
            barTop: br.top,
            barBottom: br.bottom,
            cboxTop: cboxR.top,
            copyHit: !!(hit && copyBtn.contains(hit)),
          };
        });
        assert.equal(state.hidden, false, `${tag}: toolbar must stay visible after layout settles`);
        assert.equal(state.docked, true, `${tag}: toolbar must remain docked`);
        assert.equal(state.above, true, `${tag}: form must keep chat-quote-above`);
        assert.equal(state.dock, false, `${tag}: form must not use chat-quote-dock`);
        assert.equal(state.cboxVis, "visible", `${tag}: message box must stay visible`);
        assert.ok(state.barBottom <= state.cboxTop + 0.5, `${tag}: bar must sit above message box (not jump to top)`);
        assert.ok(state.cboxTop - state.barBottom <= 20, `${tag}: bar must stay docked directly above message box`);
        assert.ok(Math.abs(state.scrollTop - picked.beforeScrollTop) <= 1, `${tag}: reading area must not jump (${state.scrollTop} vs ${picked.beforeScrollTop})`);
        assert.equal(state.copyHit, true, `${tag}: copy button must remain clickable`);

        // Actively scrolling the selection genuinely past the pre-dock bottom hides the bar
        // AND clears chat-quote-above (no blank gap), and scrolling it back re-shows it.
        await page.evaluate(() => {
          const sc = document.querySelector("#super-thread").parentElement;
          sc.scrollTop = Math.max(0, sc.scrollTop - 160);
          sc.dispatchEvent(new Event("scroll"));
        });
        await page.waitForTimeout(160);
        const outState = await page.evaluate(() => {
          const bar = document.querySelector(".qbar.chat-quote-bar");
          const form = document.querySelector("#super-composer");
          const cbox = form.querySelector(".cbox");
          return {
            hidden: bar.hidden,
            above: form.classList.contains("chat-quote-above"),
            space: form.style.getPropertyValue("--prompt-quote-space"),
            marginTop: parseFloat(getComputedStyle(cbox).marginTop) || 0,
          };
        });
        assert.equal(outState.hidden, true, `${tag}: scrolling selection past pre-dock bottom must hide bar`);
        assert.equal(outState.above, false, `${tag}: hiding bar must clear chat-quote-above`);
        assert.equal(outState.space, "", `${tag}: hiding bar must clear --prompt-quote-space`);
        assert.equal(outState.marginTop, 0, `${tag}: hiding bar must leave zero gap above .cbox`);

        await page.evaluate((top) => {
          const sc = document.querySelector("#super-thread").parentElement;
          sc.scrollTop = top;
          sc.dispatchEvent(new Event("scroll"));
        }, picked.beforeScrollTop);
        await page.waitForTimeout(120);
        const backState = await page.evaluate(() => {
          const bar = document.querySelector(".qbar.chat-quote-bar");
          const form = document.querySelector("#super-composer");
          return { hidden: bar.hidden, above: form.classList.contains("chat-quote-above") };
        });
        assert.equal(backState.hidden, false, `${tag}: scrolling selection back must re-show bar`);
        assert.equal(backState.above, true, `${tag}: scrolling selection back must re-dock above composer`);
        assert.deepEqual(errors, []);
      } finally { await context.close(); }
    }
  }
});

test("scrolling selection out of view or keyboard-pushed out clears chat-quote-above gap without edge flicker, and restores on return", async () => {
  for (const cfg of [
    { name: "390 main", width: 390, height: 844, hash: "#/duomu", threadSel: "#super-thread", formSel: "#super-composer", bodySel: "#super-thread .chat-quote-body" },
    { name: "710 main", width: 710, height: 840, hash: "#/duomu", threadSel: "#super-thread", formSel: "#super-composer", bodySel: "#super-thread .chat-quote-body" },
    { name: "844 land main", width: 844, height: 390, hash: "#/duomu", threadSel: "#super-thread", formSel: "#super-composer", bodySel: "#super-thread .chat-quote-body" },
    { name: "710 agent", width: 710, height: 840, hash: "#/p/w3%3Ap1", threadSel: "#thread", formSel: "#composer", bodySel: "#thread .msg" },
  ]) {
    const { context, page, errors } = await openPage({ width: cfg.width, height: cfg.height, mobile: true, hash: cfg.hash });
    try {
      await page.waitForSelector(`${cfg.formSel} .cbox`, { state: "visible" });
      await page.waitForSelector(cfg.bodySel, { state: "visible" });
      // Pick an earlier history message so scrolling down to bottom pushes it cleanly off the top.
      await page.evaluate(({ tSel, bSel }) => {
        const excluded = "button, summary, input, textarea, select, .reply-write, .settled-block, .rich-card, .md-code-bar, .md-code-fold, .md-table-tools, .thumbs, .att";
        const thread = document.querySelector(tSel);
        const scroller = tSel === "#thread" ? thread : thread.parentElement;
        scroller.scrollTop = 0;
        const bodies = [...document.querySelectorAll(bSel)];
        const target = bodies[0];
        const walker = document.createTreeWalker(target, NodeFilter.SHOW_TEXT);
        let node = null;
        while ((node = walker.nextNode())) {
          if (node.textContent.trim().length >= 4 && !node.parentElement?.closest(excluded)) break;
        }
        const start = node.textContent.search(/\S/);
        const range = document.createRange();
        range.setStart(node, start);
        range.setEnd(node, Math.min(start + 6, node.textContent.length));
        const sel = getSelection();
        sel.removeAllRanges();
        sel.addRange(range);
        document.dispatchEvent(new Event("selectionchange"));
      }, { tSel: cfg.threadSel, bSel: cfg.bodySel });

      await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
      await page.waitForTimeout(120);

      // Scroll to bottom so the selected text goes off the top of the reading area.
      const scrollCheck = await page.evaluate(({ tSel, fSel }) => new Promise((resolve) => {
        const thread = document.querySelector(tSel);
        const scroller = tSel === "#thread" ? thread : thread.parentElement;
        const form = document.querySelector(fSel);
        const cbox = form.querySelector(".cbox");
        const bar = document.querySelector(".qbar.chat-quote-bar");
        scroller.scrollTop = scroller.scrollHeight;
        scroller.dispatchEvent(new Event("scroll"));
        const samples = [];
        let n = 0;
        const step = () => {
          samples.push({
            hidden: bar.hidden,
            above: form.classList.contains("chat-quote-above"),
            marginTop: parseFloat(getComputedStyle(cbox).marginTop) || 0,
            scrollTop: scroller.scrollTop,
          });
          if (++n < 12) requestAnimationFrame(step);
          else resolve(samples);
        };
        requestAnimationFrame(step);
      }), { tSel: cfg.threadSel, fSel: cfg.formSel });

      const settled = scrollCheck.at(-1);
      assert.equal(settled.hidden, true, `${cfg.name}: bar must hide when scrolled off top`);
      assert.equal(settled.above, false, `${cfg.name}: chat-quote-above must clear when scrolled off top`);
      assert.equal(settled.marginTop, 0, `${cfg.name}: .cbox margin-top must return to 0 (got ${settled.marginTop})`);
      // No flicker across frames after hiding.
      const toggles = scrollCheck.slice(2).filter((s) => !s.hidden || s.above).length;
      assert.equal(toggles, 0, `${cfg.name}: must not flicker back on after hiding (${JSON.stringify(scrollCheck)})`);

      // Scroll back to top: bar returns cleanly in docked position.
      await page.evaluate((tSel) => {
        const thread = document.querySelector(tSel);
        const scroller = tSel === "#thread" ? thread : thread.parentElement;
        scroller.scrollTop = 0;
        scroller.dispatchEvent(new Event("scroll"));
      }, cfg.threadSel);
      await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
      await page.waitForTimeout(100);
      const returned = await measureBar(page, cfg.formSel);
      assert.equal(returned.docked, true, `${cfg.name}: bar must re-dock on scroll back`);
      assert.equal(returned.formAbove, true, `${cfg.name}: form must restore chat-quote-above on scroll back`);
      assert.ok(returned.bar.bottom <= returned.cbox.top + 0.5, `${cfg.name}: returned bar sits above cbox`);

      // Edge test at top boundary (just 2px off top, then 4px back in): no flicker or scroll jump.
      const edge = await page.evaluate(({ tSel, fSel }) => new Promise((resolve) => {
        const thread = document.querySelector(tSel);
        const scroller = tSel === "#thread" ? thread : thread.parentElement;
        const form = document.querySelector(fSel);
        const bar = document.querySelector(".qbar.chat-quote-bar");
        const r = getSelection().getRangeAt(0).getBoundingClientRect();
        const clip = scroller.getBoundingClientRect();
        const targetOut = Math.round(scroller.scrollTop + (r.bottom - clip.top) + 2);
        scroller.scrollTop = targetOut;
        scroller.dispatchEvent(new Event("scroll"));
        const frames = [];
        let i = 0;
        const tick = () => {
          frames.push({ hidden: bar.hidden, above: form.classList.contains("chat-quote-above"), scrollTop: scroller.scrollTop });
          if (++i < 10) requestAnimationFrame(tick);
          else resolve({ targetOut, frames });
        };
        requestAnimationFrame(tick);
      }), { tSel: cfg.threadSel, fSel: cfg.formSel });
      assert.equal(edge.frames.at(-1).hidden, true, `${cfg.name} top-edge: must hide 2px past top`);
      assert.equal(edge.frames.at(-1).above, false, `${cfg.name} top-edge: must clear gap 2px past top`);
      assert.ok(Math.abs(edge.frames.at(-1).scrollTop - edge.targetOut) <= 1, `${cfg.name} top-edge: no scroll jump`);
      assert.equal(edge.frames.slice(2).filter((f) => !f.hidden || f.above).length, 0, `${cfg.name} top-edge: no flicker`);

      // Keyboard open at 844x390 landscape pushing selection out of view must also clear the gap.
      if (cfg.name === "844 land main") {
        await page.evaluate(() => {
          const sc = document.querySelector("#super-thread").parentElement;
          sc.scrollTop = 0;
          sc.dispatchEvent(new Event("scroll"));
        });
        await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
        // Scroll the selected line near the lower half so shrinking viewport to 220 pushes it below clip.bottom.
        await page.evaluate(() => {
          const sc = document.querySelector("#super-thread").parentElement;
          const r = getSelection().getRangeAt(0).getBoundingClientRect();
          const clip = sc.getBoundingClientRect();
          sc.scrollTop = Math.max(0, sc.scrollTop - Math.max(0, (clip.bottom - 30) - r.bottom));
          sc.dispatchEvent(new Event("scroll"));
        });
        await page.setViewportSize({ width: 844, height: 180 });
        await page.evaluate(() => {
          document.documentElement.style.setProperty("--vh", "180px");
          document.documentElement.classList.add("kb-open");
          window.dispatchEvent(new Event("resize"));
        });
        await page.waitForTimeout(160);
        const kbState = await page.evaluate(() => {
          const bar = document.querySelector(".qbar.chat-quote-bar");
          const form = document.querySelector("#super-composer");
          const cbox = form.querySelector(".cbox");
          return {
            hidden: bar.hidden,
            above: form.classList.contains("chat-quote-above"),
            marginTop: parseFloat(getComputedStyle(cbox).marginTop) || 0,
          };
        });
        assert.equal(kbState.hidden, true, "844 land kb-open: bar hides when keyboard pushes selection out");
        assert.equal(kbState.above, false, "844 land kb-open: chat-quote-above clears when keyboard pushes selection out");
        assert.equal(kbState.marginTop, 0, "844 land kb-open: zero blank gap above composer");
      }
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }
});

test("quick buttons off keeps identical above-composer dock (visible message box, no top jump) at 390, 844, 710 while mouse still floats", async () => {
  for (const cfg of [
    { name: "390", width: 390, height: 844 },
    { name: "844", width: 844, height: 390 },
    { name: "710", width: 710, height: 840 },
  ]) {
    const { context, page, errors } = await openPage({ width: cfg.width, height: cfg.height, mobile: true });
    try {
      await page.waitForSelector("#super-composer .cbox", { state: "visible" });
      await selectVisibleText(page, "#super-thread .chat-quote-body", { pointerType: "touch" });
      const withOn = await measureBar(page);

      await disablePromptButtons(page);

      // Middle selection with quick buttons off: same above-composer dock, message box stays visible.
      await selectVisibleText(page, "#super-thread .chat-quote-body", { pointerType: "touch" });
      const midOff = await measureBar(page);
      const midState = await page.evaluate(() => {
        const form = document.querySelector("#super-composer");
        const cbox = form.querySelector(".cbox");
        return {
          dock: form.classList.contains("chat-quote-dock"),
          above: form.classList.contains("chat-quote-above"),
          cboxVis: getComputedStyle(cbox).visibility,
        };
      });
      assert.equal(midOff.docked, true, `${cfg.name} mid quick=off: must be docked`);
      assert.equal(midState.above, true, `${cfg.name} mid quick=off: must use chat-quote-above`);
      assert.equal(midState.dock, false, `${cfg.name} mid quick=off: must not hide composer with chat-quote-dock`);
      assert.equal(midState.cboxVis, "visible", `${cfg.name} mid quick=off: message box must remain visible`);
      assert.ok(Math.abs(midOff.bar.left - midOff.cbox.left) <= 1, `${cfg.name} mid quick=off: bar left matches cbox`);
      assert.ok(Math.abs(midOff.bar.width - midOff.cbox.width) <= 1, `${cfg.name} mid quick=off: bar width matches cbox`);
      assert.ok(Math.abs(midOff.bar.width - withOn.bar.width) <= 1, `${cfg.name} mid quick=off: same dock width as quick=on`);
      assert.ok(midOff.bar.bottom <= midOff.cbox.top + 0.5 && midOff.cbox.top - midOff.bar.bottom <= 20,
        `${cfg.name} mid quick=off: bar sits directly above cbox`);

      // Bottom selection with quick buttons off: still docks above cbox, never jumps to top.
      await selectNearReadingBottom(page, 22);
      await page.locator(".qbar.chat-quote-bar:not([hidden])").waitFor({ state: "visible" });
      await page.waitForTimeout(350);
      const lowOff = await measureBar(page);
      const lowVis = await page.evaluate(() => getComputedStyle(document.querySelector("#super-composer .cbox")).visibility);
      assert.equal(lowOff.docked, true, `${cfg.name} low quick=off: must stay docked`);
      assert.equal(lowOff.formAbove, true, `${cfg.name} low quick=off: must stay in chat-quote-above`);
      assert.equal(lowVis, "visible", `${cfg.name} low quick=off: message box must stay visible`);
      assert.ok(lowOff.bar.bottom <= lowOff.cbox.top + 0.5 && lowOff.cbox.top - lowOff.bar.bottom <= 20,
        `${cfg.name} low quick=off: must stay above cbox instead of jumping to top (bar.top=${lowOff.bar.top}, cbox.top=${lowOff.cbox.top})`);

      // Mouse selection with quick buttons off keeps floating behavior unchanged.
      if (cfg.width >= 710) {
        await selectVisibleText(page, "#super-thread .chat-quote-body", { pointerType: "mouse" });
        const mouseOff = await measureBar(page);
        assert.equal(mouseOff.docked, false, `${cfg.name} mouse quick=off: mouse selection must keep floating`);
        assert.equal(mouseOff.formAbove, false);
        assert.ok(mouseOff.bar.width < mouseOff.cbox.width - 50, `${cfg.name} mouse quick=off: floating bar stays compact`);
      }
      assert.deepEqual(errors, []);
    } finally { await context.close(); }
  }
});
