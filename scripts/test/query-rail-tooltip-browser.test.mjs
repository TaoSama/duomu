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

async function openApp(t, { width = 1440, height = 900, hash = "#/collie", lang = "zh" } = {}) {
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
  const { page, errors } = await openApp(t, { width: 1440, height: 900, hash: "#/collie", lang: "zh" });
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
