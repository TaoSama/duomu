import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component browser or set COLLIE_TEST_PLAYWRIGHT.");

const ORIGIN = "http://collie-test.local";

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({ headless: true });
});
after(async () => { await browser?.close(); });

// Hovering the rail asks for the older questions, which grow it from 5 to 39
// dots. The answer waits here until the test has read the rail as it was before.
function holdHistoryAnswer() {
  const fetchDemo = window.fetch.bind(window);
  const released = new Promise((resolve) => { window.releaseHistory = resolve; });
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.origin);
    if (url.searchParams.get("queries") === "1") await released;
    return fetchDemo(input, init);
  };
}

async function growRail(page, railSel) {
  await page.evaluate(() => window.releaseHistory());
  await page.waitForFunction((sel) => document.querySelectorAll(`${sel} .tr-dot`).length === 39, railSel);
}

async function openApp(t, { width = 1440, height = 900, hash = "#/duomu", lang = "zh", holdHistory = false } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript((initialLang) => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify(initialLang));
    const installLarkFixture = () => {
      const prev = window.fetch.bind(window);
      if (prev.__larkTooltipFixture) return;
      const wrapped = async (input, init = {}) => {
        const url = new URL(typeof input === "string" ? input : input.url, location.origin);
        if (url.pathname === "/api/super/lark-artifact/read") {
          return new Response(JSON.stringify({
            artifact: "a1",
            share: "s1",
            kind: "docx",
            format: "xml",
            url: "https://team.feishu.cn/docx/DOC1",
            browser_url: "https://team.feishu.cn/docx/DOC1?lk_jump_to_browser=true",
            document_id: "DOC1",
            title: "季度复盘文档",
            content: '<title id="D1">季度复盘文档</title><p id="p1">正文第一段。</p>',
          }), { status: 200, headers: { "Content-Type": "application/json" } });
        }
        if (url.pathname === "/api/super/lark-artifact/lookup") {
          return new Response(JSON.stringify({ users: {}, chats: {} }), {
            status: 200, headers: { "Content-Type": "application/json" },
          });
        }
        return prev(input, init);
      };
      wrapped.__larkTooltipFixture = true;
      window.fetch = wrapped;
    };
    document.addEventListener("DOMContentLoaded", installLarkFixture);
    const origFetch = window.fetch.bind(window);
    const timer = setInterval(() => {
      if (window.fetch !== origFetch && !window.fetch.__larkTooltipFixture) {
        installLarkFixture();
        clearInterval(timer);
      }
    }, 5);
  }, lang);
  await installDemoRoute(context);
  if (holdHistory) {
    const demoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
    await context.route(`${ORIGIN}/demo.js`, (route) => route.fulfill({
      contentType: "application/javascript; charset=utf-8",
      body: `${demoJs}\n;(${holdHistoryAnswer})();`,
    }));
  }
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.goto(`${ORIGIN}/?clean${hash}`, { waitUntil: "domcontentloaded" });
  await page.locator("#app").waitFor({ state: "visible" });
  return { page, errors };
}

test("desktop pane and external session query rail tooltips show both question and reply in zh and en", async (t) => {
  for (const [label, hash, railSel] of [
    ["pane", "#/p/w3%3Ap1", "#pane-rail"],
    ["external", "#/x/x1", "#ext-rail"],
  ]) {
    const { page, errors } = await openApp(t, { width: 1440, height: 900, hash, lang: "zh" });
    await page.locator(railSel).waitFor({ state: "visible" });
    const lastDot = page.locator(`${railSel} .tr-dot`).last();
    await lastDot.waitFor({ state: "visible" });
    await lastDot.hover();
    const tip = page.locator(`${railSel} .tr-tip`);
    await tip.waitFor({ state: "visible" });

    // Must render question header (.tr-tip-q) + assistant reply body (.tr-tip-body), NOT solo question.
    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, `${label}: tooltip fell back to solo question without reply`);
    const qText = (await tip.locator(".tr-tip-q").textContent() || "").trim();
    const bodyText = (await tip.locator(".tr-tip-body").textContent() || "").trim();
    assert.ok(qText.length > 0, `${label}: question text missing in tooltip`);
    assert.ok(bodyText.length > 0, `${label}: reply text missing in tooltip`);
    assert.notEqual(bodyText, qText, `${label}: reply text should differ from question text`);

    // Switch to English and re-hover: reply preview still renders cleanly without overflow.
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    await page.mouse.move(10, 10);
    await lastDot.hover();
    await tip.waitFor({ state: "visible" });
    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, `${label} (en): tooltip lost reply after language switch`);
    assert.ok((await tip.locator(".tr-tip-body").textContent() || "").trim().length > 0, `${label} (en): reply text missing`);

    const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
    assert.equal(overflow, false, `${label}: no horizontal overflow`);
    assert.deepEqual(errors, [], `${label}: no page errors`);
  }
});

test("Feishu doc reader #fv-wide tooltip stays 'Open in browser' across zh/en language switches without enlarging button", async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, hash: "#/duomu", lang: "zh" });
  await page.waitForFunction(() => !!window.duomuLarkReader?.openTask);
  await page.evaluate(() => window.duomuLarkReader.openTask({ task: "demo", artifact: "a1", share: "s1" }));

  const wide = page.locator("#fv-wide");
  await wide.waitFor({ state: "visible" });

  // Verify initial Chinese state.
  assert.equal(await wide.getAttribute("data-tip"), "在浏览器中打开");
  assert.equal(await wide.getAttribute("aria-label"), "在浏览器中打开");
  assert.equal(await wide.getAttribute("data-i18n-tip"), "reader.openInBrowser");
  assert.equal(await wide.getAttribute("data-i18n-aria"), "reader.openInBrowser");

  // Desktop button size must stay compact (32px, not enlarged).
  const box = await wide.boundingBox();
  assert.ok(box && Math.round(box.height) <= 32 && Math.round(box.width) <= 32, `desktop #fv-wide must stay <=32px, got ${JSON.stringify(box)}`);

  // Switch zh -> en: must become "Open in browser", NOT "Open wide reader".
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  assert.equal(await wide.getAttribute("data-tip"), "Open in browser");
  assert.equal(await wide.getAttribute("aria-label"), "Open in browser");

  // Switch en -> zh: must become "在浏览器中打开", NOT "宽屏阅读".
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  assert.equal(await wide.getAttribute("data-tip"), "在浏览器中打开");
  assert.equal(await wide.getAttribute("aria-label"), "在浏览器中打开");

  // Also verify normal file preview restores "宽屏阅读" / "Open wide reader" after closing Feishu reader.
  await page.locator("#file-view .fv-x[data-fv-close]").click();
  await page.locator("#file-view").waitFor({ state: "hidden" });
  const fileLink = page.locator("#super-thread a[data-file]").first();
  if (await fileLink.count()) {
    await fileLink.click();
    await wide.waitFor({ state: "visible" });
    assert.equal(await wide.getAttribute("data-tip"), "宽屏阅读");
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    assert.equal(await wide.getAttribute("data-tip"), "Open wide reader");
    await page.evaluate(() => window.DuomuI18n.setLang("zh"));
    assert.equal(await wide.getAttribute("data-tip"), "宽屏阅读");
  }

  assert.deepEqual(errors, []);
});

test("query rail tooltip skips .compaction summaries both after a reply and before any reply", async (t) => {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    deviceScaleFactor: 2,
    locale: "zh-CN",
    serviceWorkers: "block",
    reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(() => {
    localStorage.setItem("duomu.theme", JSON.stringify("light"));
    localStorage.setItem("duomu.lang", JSON.stringify("zh"));
  });

  const demoJs = await readFile(path.join(demoDir, "demo.js"), "utf8");
  const anchor = '  chats["w3:p1"] = [...railCurrent("w3:p1"), ...chats["w3:p1"]];';
  assert.ok(demoJs.includes(anchor), "demo.js should expose chats['w3:p1'] anchor");
  const patchedDemoJs = demoJs.replace(
    anchor,
    `  chats["w3:p1"] = [
    ...railCurrent("w3:p1"),
    ...chats["w3:p1"],
    { kind: "user", text: "压缩场景一：答完后触发上下文压缩", at: ago(3) },
    { kind: "assistant", text: "压缩场景一的真正回答正文", at: ago(2), turn_done: true },
    { kind: "compaction", text: "上下文压缩摘要甲：不应盖掉真正回答", at: ago(2) },
    { kind: "user", text: "压缩场景二：提问后先压缩还没答", at: ago(1) },
    { kind: "compaction", text: "上下文压缩摘要乙：不应被当成回复", at: ago(1) },
  ];`,
  );

  await installDemoRoute(context);
  await context.route(`${ORIGIN}/demo.js`, (route) => route.fulfill({
    status: 200,
    contentType: "application/javascript; charset=utf-8",
    body: patchedDemoJs,
  }));

  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.goto(`${ORIGIN}/?clean#/p/w3%3Ap1`, { waitUntil: "domcontentloaded" });
  await page.locator("#pane-rail").waitFor({ state: "visible" });
  await page.locator("#thread details.compaction").first().waitFor({ state: "attached" });

  // 1. Answered then compacted: hover must show the real answer, NOT the compaction summary.
  const dotAnswered = page.locator('#pane-rail .tr-dot[aria-label*="压缩场景一"]');
  await dotAnswered.waitFor({ state: "visible" });
  await dotAnswered.hover();
  const tip = page.locator("#pane-rail .tr-tip");
  await tip.waitFor({ state: "visible" });
  assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, "answered-then-compacted should keep reply body");
  const answeredBody = (await tip.locator(".tr-tip-body").textContent() || "").trim();
  assert.match(answeredBody, /压缩场景一的真正回答正文/);
  assert.doesNotMatch(answeredBody, /上下文压缩摘要甲/);

  // 2. Compacted before any reply: hover must stay solo question and NOT treat compaction summary as reply.
  await page.mouse.move(10, 10);
  const dotUnanswered = page.locator('#pane-rail .tr-dot[aria-label*="压缩场景二"]');
  await dotUnanswered.waitFor({ state: "visible" });
  await dotUnanswered.hover();
  await tip.waitFor({ state: "visible" });
  assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 1, "compacted-without-reply should remain solo question");
  assert.equal(await tip.locator(".tr-tip-q").count(), 0, "compacted-without-reply must not render reply header");
  const unansweredTip = (await tip.textContent() || "").trim();
  assert.match(unansweredTip, /压缩场景二：提问后先压缩还没答/);
  assert.doesNotMatch(unansweredTip, /上下文压缩摘要乙/);

  assert.deepEqual(errors, []);
});

test("query rail tooltip stays on original item across history reflow until pointer actually moves", async (t) => {
  for (const [label, hash, railSel] of [
    ["pane", "#/p/w3%3Ap1", "#pane-rail"],
    ["external", "#/x/x1", "#ext-rail"],
  ]) {
    const { page, errors } = await openApp(t, { width: 1440, height: 900, hash, lang: "zh", holdHistory: true });
    await page.locator(railSel).waitFor({ state: "visible" });
    const dots = page.locator(`${railSel} .tr-dot`);
    assert.equal(await dots.count(), 5, `${label}: expected 5 initial dots before prefetch`);

    const lastDotBox = await dots.last().boundingBox();
    assert.ok(lastDotBox, `${label}: last dot must have a bounding box`);
    const cx = lastDotBox.x + lastDotBox.width / 2;
    const cy = lastDotBox.y + lastDotBox.height / 2;
    await page.mouse.move(cx, cy);

    const tip = page.locator(`${railSel} .tr-tip`);
    await tip.waitFor({ state: "visible" });
    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, `${label}: initial hover must show reply`);
    const beforeQ = (await tip.locator(".tr-tip-q").textContent() || "").trim();
    const beforeBody = (await tip.locator(".tr-tip-body").textContent() || "").trim();
    const beforeTipBox = await tip.boundingBox();
    assert.ok(beforeQ && beforeBody && beforeTipBox, `${label}: initial tooltip content and box required`);

    // Wait for lazy history prefetch to expand 5 -> 39 dots under the stationary pointer,
    // plus enough time for Chromium's synthetic hover-update pointerover (~65-100ms).
    await growRail(page, railSel);
    await page.waitForTimeout(250);

    // Without moving the pointer, tooltip must stay on the original hovered item and not jump vertically.
    assert.equal(await tip.isVisible(), true, `${label}: tooltip must stay visible after reflow`);
    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, `${label}: tooltip jumped to earlier item without mouse movement`);
    assert.equal((await tip.locator(".tr-tip-q").textContent() || "").trim(), beforeQ, `${label}: tooltip question changed on reflow`);
    assert.equal((await tip.locator(".tr-tip-body").textContent() || "").trim(), beforeBody, `${label}: tooltip reply changed on reflow`);
    const afterTipBox = await tip.boundingBox();
    assert.ok(afterTipBox, `${label}: tooltip bounding box missing after reflow`);
    const beforeMidY = beforeTipBox.y + beforeTipBox.height / 2;
    const afterMidY = afterTipBox.y + afterTipBox.height / 2;
    assert.ok(Math.abs(afterMidY - beforeMidY) <= 4, `${label}: tooltip jumped vertically (${beforeMidY} -> ${afterMidY})`);

    // Moving the pointer slightly within the dot now underneath must immediately switch the tooltip.
    const underIdx = await page.evaluate(({ x, y }) => {
      const btn = document.elementFromPoint(x, y)?.closest?.("[data-query-idx]");
      return btn ? Number(btn.dataset.queryIdx) : -1;
    }, { x: cx - 2, y: cy });
    assert.ok(underIdx >= 0 && underIdx < 34, `${label}: expected an earlier dot under stationary cursor, got ${underIdx}`);
    await page.mouse.move(cx - 2, cy);
    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 1, `${label}: real pointer movement must switch to earlier dot under cursor`);
    assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), `${underIdx + 1}/39`, `${label}: switched tooltip index mismatch`);

    // Moving to the new last dot switches normally to 39/39 with reply.
    await dots.last().hover();
    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, `${label}: hovering 39th dot should show reply`);
    assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), "39/39", `${label}: hovering 39th dot should show 39/39`);

    // Keyboard focus still shows the focused dot after leaving with the mouse.
    await page.mouse.move(10, 10);
    await dots.first().focus();
    await tip.waitFor({ state: "visible" });
    assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), "1/39", `${label}: keyboard focus must show first dot`);

    assert.deepEqual(errors, [], `${label}: no page errors`);
  }
});

test("clicking a held query rail tooltip jumps to the shown item, then cursor item after real move", async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, hash: "#/p/w3%3Ap1", lang: "zh", holdHistory: true });
  await page.locator("#pane-rail").waitFor({ state: "visible" });
  const dots = page.locator("#pane-rail .tr-dot");
  assert.equal(await dots.count(), 5);

  const lastDotBox = await dots.last().boundingBox();
  const cx = lastDotBox.x + lastDotBox.width / 2;
  const cy = lastDotBox.y + lastDotBox.height / 2;
  await page.mouse.move(cx, cy);

  const tip = page.locator("#pane-rail .tr-tip");
  await tip.waitFor({ state: "visible" });
  const beforeQ = (await tip.locator(".tr-tip-q").textContent() || "").trim();
  await growRail(page, "#pane-rail");
  await page.waitForTimeout(250);

  // Clicking without moving must jump to the original shown item (last mounted message), not the earlier dot under cursor.
  await page.mouse.click(cx, cy);
  await page.waitForTimeout(200);
  const jumpedWhileHeld = await page.evaluate(() => document.querySelector("#thread .msg.user.flash")?.textContent?.trim() || "");
  assert.ok(jumpedWhileHeld.includes(beforeQ.slice(0, 16)), `expected click while held to jump to "${beforeQ}", got "${jumpedWhileHeld}"`);
  assert.doesNotMatch(jumpedWhileHeld, /历史提问/, "click while held must not jump to an earlier item under cursor");

  // After genuinely moving the mouse, clicking jumps to the dot now under the cursor.
  const underIdx = await page.evaluate(({ x, y }) => {
    const btn = document.elementFromPoint(x, y)?.closest?.("[data-query-idx]");
    return btn ? Number(btn.dataset.queryIdx) : -1;
  }, { x: cx - 2, y: cy });
  assert.ok(underIdx >= 0 && underIdx < 34);
  await page.mouse.move(cx - 2, cy);
  await page.mouse.click(cx - 2, cy);
  await page.waitForFunction((n) => {
    const el = document.querySelector("#thread .msg.user.flash");
    return !!el && el.textContent.includes(`历史提问 ${n}：`);
  }, underIdx + 1);

  assert.deepEqual(errors, []);
});

test("wheel scrolling a dense query rail releases the held tooltip in a short viewport", async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 420, hash: "#/p/w3%3Ap1", lang: "zh", holdHistory: true });
  await page.locator("#pane-rail").waitFor({ state: "visible" });
  const dots = page.locator("#pane-rail .tr-dot");
  assert.equal(await dots.count(), 5);

  const lastDotBox = await dots.last().boundingBox();
  const cx = lastDotBox.x + lastDotBox.width / 2;
  const cy = lastDotBox.y + lastDotBox.height / 2;
  await page.mouse.move(cx, cy);

  const tip = page.locator("#pane-rail .tr-tip");
  await tip.waitFor({ state: "visible" });
  const beforeQ = (await tip.locator(".tr-tip-q").textContent() || "").trim();
  await growRail(page, "#pane-rail");
  await page.waitForTimeout(250);

  const scrollable = await page.evaluate(() => {
    const d = document.querySelector("#pane-rail .tr-dots");
    return d.scrollHeight > d.clientHeight;
  });
  assert.equal(scrollable, true, "short viewport must make .tr-dots scrollable");
  assert.equal((await tip.locator(".tr-tip-q").textContent() || "").trim(), beforeQ);

  // Wheel scroll over .tr-dots without moving the mouse must release the held tooltip and update it.
  await page.mouse.wheel(0, 120);
  await page.waitForFunction(() => document.querySelector("#pane-rail .tr-dots").scrollTop > 0);
  await page.waitForTimeout(250);

  const underIdx = await page.evaluate(({ x, y }) => {
    const btn = document.elementFromPoint(x, y)?.closest?.("[data-query-idx]");
    return btn ? Number(btn.dataset.queryIdx) : -1;
  }, { x: cx, y: cy });
  assert.ok(underIdx >= 0, "a dot should sit under cursor after wheel scroll");
  assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), `${underIdx + 1}/39`, "wheel scroll must update tooltip to dot under cursor");

  assert.deepEqual(errors, []);
});

test("held query rail tooltip updates its index badge from 5/5 to 39/39 after reflow", async (t) => {
  for (const [label, hash, railSel] of [
    ["pane", "#/p/w3%3Ap1", "#pane-rail"],
    ["external", "#/x/x1", "#ext-rail"],
  ]) {
    const { page, errors } = await openApp(t, { width: 1440, height: 900, hash, lang: "zh", holdHistory: true });
    await page.locator(railSel).waitFor({ state: "visible" });
    const dots = page.locator(`${railSel} .tr-dot`);
    assert.equal(await dots.count(), 5);

    const lastDotBox = await dots.last().boundingBox();
    await page.mouse.move(lastDotBox.x + lastDotBox.width / 2, lastDotBox.y + lastDotBox.height / 2);
    const tip = page.locator(`${railSel} .tr-tip`);
    await tip.waitFor({ state: "visible" });
    assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), "5/5", `${label}: initial badge must be 5/5`);

    await growRail(page, railSel);
    await page.waitForTimeout(250);

    assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 0, `${label}: held tooltip must keep reply`);
    assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), "39/39", `${label}: held tooltip badge must update to 39/39`);
    assert.deepEqual(errors, [], `${label}: no page errors`);
  }
});

test("wheel on a non-scrolling held query rail syncs tooltip with the dot under cursor or hides on gap", async (t) => {
  const { page, errors } = await openApp(t, { width: 1440, height: 900, hash: "#/p/w3%3Ap1", lang: "zh", holdHistory: true });
  await page.locator("#pane-rail").waitFor({ state: "visible" });
  const dots = page.locator("#pane-rail .tr-dot");
  assert.equal(await dots.count(), 5);

  const lastDotBox = await dots.last().boundingBox();
  const cx = lastDotBox.x + lastDotBox.width / 2;
  const cy = lastDotBox.y + lastDotBox.height / 2;
  await page.mouse.move(cx, cy);

  const tip = page.locator("#pane-rail .tr-tip");
  await tip.waitFor({ state: "visible" });
  await growRail(page, "#pane-rail");
  await page.waitForTimeout(250);

  const scrollable = await page.evaluate(() => {
    const d = document.querySelector("#pane-rail .tr-dots");
    return d.scrollHeight > d.clientHeight;
  });
  assert.equal(scrollable, false, "1440x900 rail must not be scrollable");
  assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), "39/39");

  const underIdx = await page.evaluate(({ x, y }) => {
    const btn = document.elementFromPoint(x, y)?.closest?.("[data-query-idx]");
    return btn ? Number(btn.dataset.queryIdx) : -1;
  }, { x: cx, y: cy });
  assert.ok(underIdx >= 0 && underIdx < 34);

  // Wheel without moving mouse: even though .tr-dots does not scroll, tooltip must switch to the dot under cursor.
  await page.mouse.wheel(0, 60);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  assert.equal(await tip.locator(".tr-tip-h.is-solo").count(), 1, "wheel on held rail must update tooltip to earlier dot under cursor");
  assert.equal((await tip.locator(".tr-tip-idx").textContent() || "").trim(), `${underIdx + 1}/39`);

  // Clicking now jumps to that exact earlier dot shown in the tooltip.
  await page.mouse.click(cx, cy);
  await page.waitForFunction((n) => {
    const el = document.querySelector("#thread .msg.user.flash");
    return !!el && el.textContent.includes(`历史提问 ${n}：`);
  }, underIdx + 1);

  // Wheel over a non-dot gap inside .tr-dots while held must hide the tooltip.
  const { page: page2, errors: errors2 } = await openApp(t, { width: 1440, height: 900, hash: "#/x/x1", lang: "zh", holdHistory: true });
  await page2.locator("#ext-rail").waitFor({ state: "visible" });
  const extLastBox = await page2.locator("#ext-rail .tr-dot").last().boundingBox();
  await page2.mouse.move(extLastBox.x + extLastBox.width / 2, extLastBox.y + extLastBox.height / 2);
  const extTip = page2.locator("#ext-rail .tr-tip");
  await extTip.waitFor({ state: "visible" });
  await growRail(page2, "#ext-rail");
  await page2.waitForTimeout(250);
  await page2.evaluate(() => {
    document.querySelector("#ext-rail .tr-sep-hist").dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 60 }));
  });
  assert.equal(await extTip.isVisible(), false, "wheel on non-dot gap while held must hide tooltip");

  assert.deepEqual(errors, []);
  assert.deepEqual(errors2, []);
});
