import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const evidence = process.env.DUOMU_ICON_TOOLTIP_EVIDENCE;
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium, or set COLLIE_TEST_PLAYWRIGHT");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

async function installFixture(context) {
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/img/hero-dark.webp", async (route) => {
    const bytes = await readFile(join(demoDir, "icon.svg"));
    await route.fulfill({ contentType: "image/svg+xml", body: bytes });
  });
  await context.route("http://collie-test.local/demo.js", (route) => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const at = new Date().toISOString();
  const entries = [
    { id: "e1", at, role: "user", text: "帮我拆一下这个发布方案，并给一段验证脚本。" },
    { id: "e2", at, role: "collie", text: "已完成方案梳理，请看下面两步与验证命令：\\n\\n\`\`\`sh\\ngit status --short && echo ok\\n\`\`\`\\n\\n<!-- duomu:plan.ready -->" },
  ];
  const patch = (snapshot) => ({
    ...snapshot,
    entries,
    pinned: [],
    earlier: false,
    prompt_buttons: true,
  });
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const path = new URL(input, location.href).pathname;
    if (init?.method === "POST") (window.sent ||= []).push(path);
    if (path === "/api/prompt-buttons") window.buttonConfigLoads = (window.buttonConfigLoads || 0) + 1;
    const res = await fetchDemo(input, init);
    if (path === "/api/prompt-buttons") {
      await window.buttonConfigGate;
      const json = res.json.bind(res);
      res.json = async () => {
        const cfg = await json();
        // The page applies the config before this runs.
        setTimeout(() => dispatchEvent(new CustomEvent("buttonsapplied", { detail: cfg.revision })), 0);
        return cfg;
      };
    }
    return path === "/api/super" ? Response.json(patch(await res.json())) : res;
  };
  // Another device saves the button config, and this page hears of the new revision.
  const streams = [];
  window.EventSource = class extends EventSource {
    constructor(...args) { super(...args); streams.push(this); }
  };
  let appliedRevision = 0;
  addEventListener("buttonsapplied", (ev) => { appliedRevision = ev.detail; });
  window.saveButtonsElsewhere = async (body, notify = (send) => send()) => {
    await fetchDemo("/api/prompt-buttons", { method: "POST", body: JSON.stringify(body) });
    const { revision } = await (await fetchDemo("/api/prompt-buttons")).json();
    const snapshot = await (await fetchDemo("/api/super")).json();
    notify(() => streams.find((s) => s.path === "/api/events" && s.readyState === 1).emit("super", snapshot));
    while (appliedRevision < revision) {
      await new Promise((resolve) => addEventListener("buttonsapplied", resolve, { once: true }));
    }
  };
  const emit = EventSource.prototype.emit;
  EventSource.prototype.emit = function (type, data) {
    return emit.call(this, type, type === "super" ? patch(data) : data);
  };
})();
`,
  }));
}

async function openPage(t, { width = 1440, height = 900, theme = "light", lang = "zh", mobile = false, hash = "#/collie" } = {}) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    serviceWorkers: "block",
  });
  t.after(() => context.close());
  await installFixture(context);
  const page = await context.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on("pageerror", (err) => errors.push(err.message));
  page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });
  await page.addInitScript(({ theme, lang }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
  }, { theme, lang });
  await page.goto("http://collie-test.local/" + hash);
  await page.evaluate(() => document.fonts.ready);
  return { page, errors };
}

async function inspectTip(page) {
  return page.evaluate(() => {
    const el = document.getElementById("icon-hover-tip");
    if (!el || el.hidden) return { visible: false };
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return {
      visible: cs.display !== "none" && r.width > 0 && r.height > 0,
      text: el.textContent.trim(),
      lines: el.querySelectorAll("*").length,
      hasSub: !!el.querySelector(".tip-sub"),
      pointerEvents: cs.pointerEvents,
      left: r.left,
      right: r.right,
      top: r.top,
      bottom: r.bottom,
      width: r.width,
      height: r.height,
      vw: document.documentElement.clientWidth,
      vh: document.documentElement.clientHeight,
      overflowX: document.documentElement.scrollWidth - innerWidth,
    };
  });
}

async function assertTipInsideViewport(tip, expectedText) {
  assert.equal(tip.visible, true, JSON.stringify(tip));
  assert.equal(tip.text, expectedText);
  assert.equal(tip.hasSub, false);
  assert.equal(tip.pointerEvents, "none");
  assert.ok(tip.height <= 36, `expected single-line tooltip height <= 36px, got ${tip.height}`);
  assert.ok(tip.left >= 7 && tip.right <= tip.vw - 7, `horizontal clip: ${JSON.stringify(tip)}`);
  assert.ok(tip.top >= 7 && tip.bottom <= tip.vh - 7, `vertical clip: ${JSON.stringify(tip)}`);
  assert.equal(tip.overflowX, 0);
}

async function selectParagraph(page, paragraph) {
  await page.locator('#super-composer .prompt-buttons-dock [data-prompt-button="plan"]').waitFor();
  const qbar = page.locator(".chat-quote-bar:not([hidden])");
  for (let attempt = 0; attempt < 3; attempt++) {
    await paragraph.evaluate((p) => {
      p.scrollIntoView({ block: "center", behavior: "instant" });
      const range = document.createRange();
      const text = p.firstChild;
      if (text?.nodeType === Node.TEXT_NODE) {
        range.setStart(text, 0);
        range.setEnd(text, text.length);
      } else {
        range.selectNodeContents(p);
      }
      const sel = getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    });
    try {
      await qbar.waitFor({ timeout: 1500 });
      return qbar;
    } catch (err) {
      if (attempt === 2) throw err;
    }
  }
  return qbar;
}

async function capture(page, name) {
  if (!evidence) return;
  await mkdir(evidence, { recursive: true });
  await page.screenshot({
    path: join(evidence, name + ".png"),
    animations: "disabled",
    style: ".demo-badge { visibility: hidden }",
  });
}

for (const cfg of [
  { name: "desktop-1440-light", width: 1440, theme: "light" },
  { name: "desktop-1440-dark", width: 1440, theme: "dark" },
  { name: "compact-960-light", width: 960, theme: "light" },
  { name: "compact-960-dark", width: 960, theme: "dark" },
]) {
  test(`icon hover tooltips: ${cfg.name}`, async (t) => {
    const { page, errors } = await openPage(t, cfg);
    const asst = page.locator('#super-thread .msg[data-id="e2"]');
    await asst.waitFor();

    // 1. Verify zero native title on all pure-icon buttons + ancestor title suppression on containers
    //    + message timestamp .t retains its localized full-time title (P1-3).
    const audit = await page.evaluate(() => {
      const btns = [...document.querySelectorAll(".msg-acts button, [data-prompt-button]")];
      const withNativeTitle = btns.filter((b) => b.hasAttribute("title")).map((b) => b.outerHTML);
      const missingAria = btns.filter((b) => !b.getAttribute("aria-label")).map((b) => b.outerHTML);
      const ancestorTitleLeak = btns.filter((b) => {
        let cur = b;
        while (cur && cur !== document.body) {
          if (cur.hasAttribute("title")) return cur.getAttribute("title") !== "";
          cur = cur.parentElement;
        }
        return false;
      }).map((b) => b.outerHTML);
      const asstMsg = document.querySelector('#super-thread .msg[data-id="e2"]');
      const asstTime = asstMsg?.querySelector(".msg-acts .t");
      const msgTitle = asstMsg?.getAttribute("title") || "";
      const timeEffectiveTitle = asstTime?.closest("[title]")?.getAttribute("title") || "";
      return { count: btns.length, withNativeTitle, missingAria, ancestorTitleLeak, msgTitle, timeEffectiveTitle };
    });
    assert.ok(audit.count >= 14, JSON.stringify(audit));
    assert.deepEqual(audit.withNativeTitle, []);
    assert.deepEqual(audit.missingAria, []);
    assert.deepEqual(audit.ancestorTitleLeak, []);
    assert.ok(audit.msgTitle.length > 0, "message should carry full timestamp title");
    assert.equal(audit.timeEffectiveTitle, audit.msgTitle, ".msg-acts .t must preserve full timestamp title");

    // 2. Composer top-left edge icon ("拆方案"): single-line tooltip, no left clipping.
    //    Also verify P1-2: Escape suppresses re-open when moving within same button (icon -> padding),
    //    and re-opens after leaving and re-entering.
    const planBtn = page.locator('#super-composer .prompt-buttons-dock [data-prompt-button="plan"]');
    await planBtn.waitFor();
    const planBox = await planBtn.boundingBox();
    await page.mouse.move(planBox.x + planBox.width / 2, planBox.y + planBox.height / 2);
    await assertTipInsideViewport(await inspectTip(page), "拆方案");
    if (cfg.name === "desktop-1440-light" || cfg.name === "compact-960-dark") {
      await capture(page, `${cfg.name}-dock-edge`);
    }
    await page.keyboard.press("Escape");
    assert.equal((await inspectTip(page)).visible, false, "Escape must hide tooltip");
    await page.mouse.move(planBox.x + 2, planBox.y + 2);
    assert.equal((await inspectTip(page)).visible, false, "moving inside same button after Escape must not reopen tooltip");
    await page.mouse.move(planBox.x + planBox.width + 40, planBox.y + planBox.height / 2);
    await page.mouse.move(planBox.x + planBox.width / 2, planBox.y + planBox.height / 2);
    await assertTipInsideViewport(await inspectTip(page), "拆方案");

    // 3. Message action bar: hover left actions & right prompt buttons, including rightmost edge button.
    await asst.hover();
    const acts = asst.locator(".msg-acts");
    for (const [sel, expected] of [
      ["[data-copy]", "复制"],
      ["[data-re]", "引用回复"],
      ["[data-pin]", "钉住"],
      ["[data-bm-entry]", "存为书签"],
      ["[data-share-card]", "生成分享图"],
      ["[data-feedback-entry]", "反馈问题"],
      ['[data-prompt-button="plain"]', "大白话重讲"],
      ['[data-prompt-button="translate"]', "翻译"],
      ['[data-prompt-button="compare"]', "对比方案"],
      ['[data-prompt-button="review"]', "挑刺复核"],
      ['[data-prompt-button="start"]', "按此开工"],
    ]) {
      await acts.locator(sel).hover();
      await assertTipInsideViewport(await inspectTip(page), expected);
    }
    await capture(page, `${cfg.name}-msg-acts`);

    // 4. Pin state toggle: click hides tooltip immediately, re-hover shows "取消钉住".
    const pinBtn = acts.locator("[data-pin]");
    await pinBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "钉住");
    await pinBtn.click();
    assert.equal((await inspectTip(page)).visible, false, "tooltip must hide immediately after click");
    await page.mouse.move(10, 10);
    await asst.hover();
    await asst.locator(".msg-acts [data-pin]").hover();
    await assertTipInsideViewport(await inspectTip(page), "取消钉住");
    if (cfg.name === "desktop-1440-light" || cfg.name === "desktop-1440-dark") {
      await capture(page, `${cfg.name}-pin-toggled`);
    }

    // 5. Bookmark state toggle: click saves bookmark -> tooltip updates to "已存书签".
    const bmBtn = asst.locator(".msg-acts [data-bm-entry]");
    await bmBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "存为书签");
    await bmBtn.click();
    assert.equal((await inspectTip(page)).visible, false, "tooltip must hide immediately after bookmark click");
    await page.waitForFunction(() => document.querySelector('#super-thread .msg[data-id="e2"] .bm-btn')?.dataset.bmSaved === "true");
    await page.mouse.move(10, 10);
    await asst.hover();
    await bmBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "已存书签");
    if (cfg.name === "desktop-1440-light" || cfg.name === "desktop-1440-dark") {
      await capture(page, `${cfg.name}-bookmark-toggled`);
    }

    // 6. Code block shortcut button ("查代码与命令风险").
    const codeBtn = asst.locator('.md-code [data-prompt-button="code"]');
    await codeBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "查代码与命令风险");
    if (cfg.name === "desktop-1440-light") {
      await capture(page, `${cfg.name}-code-block`);
    }

    // 7. Selection floating bar ("解释这段" / "只改这一段") + wide desktop text buttons suppress redundant tooltip.
    const qbar = await selectParagraph(page, asst.locator("p").first());
    const qbarNativeTitles = await qbar.locator("button[title]").count();
    assert.equal(qbarNativeTitles, 0, "selection bar buttons must not carry native title");
    await qbar.locator("[data-copy-fragment]").hover();
    assert.equal((await inspectTip(page)).visible, false, "wide selection text button should not show redundant hover tooltip");
    for (const [id, expected] of [["explain", "解释这段"], ["edit", "只改这一段"]]) {
      await qbar.locator(`[data-prompt-button="${id}"]`).hover();
      await assertTipInsideViewport(await inspectTip(page), expected);
    }
    if (cfg.name === "desktop-1440-light" || cfg.name === "compact-960-dark") {
      await capture(page, `${cfg.name}-selection-bar`);
    }
    await page.mouse.click(20, 20);
    assert.equal((await inspectTip(page)).visible, false);

    // 8. Side session (.re-to-main single-line unified tooltip + no .re-dest-tip).
    await page.evaluate(() => { location.hash = "#/x/x1"; });
    const sideRow = page.locator("#x-thread .ext-msg-wrap").first();
    await sideRow.waitFor();
    // Reaching the top brings in the earlier page, which puts a new first row in.
    await sideRow.scrollIntoViewIfNeeded();
    await page.waitForFunction(() => document.querySelectorAll("#x-thread .ext-msg-wrap").length > 20);
    await sideRow.hover();
    const reToMain = sideRow.locator(".re-to-main");
    assert.equal(await reToMain.locator(".re-dest-tip").count(), 0);
    await reToMain.hover();
    await assertTipInsideViewport(await inspectTip(page), "引用到主会话");
    if (cfg.name === "desktop-1440-light") {
      await capture(page, `${cfg.name}-side-session`);
    }

    // 9. Inbox list row actions (Feishu pin/read, GitHub read), compact help, doc-comment settings,
    //    conversation chrome (settings/attach/emoji/reply), and GitHub dock ("提炼结论待办" / "梳理 PR 阻塞").
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.locator('[data-inbox-channel="larkx"]:visible').first().click();

    // Compact help button: hidden text at <=1180px shows unified tooltip; wide desktop hides redundant tooltip.
    const helpBtn = page.locator("[data-inbox-help]:visible").first();
    assert.equal(await helpBtn.getAttribute("title"), null);
    await helpBtn.hover();
    if (cfg.width <= 1180) {
      await assertTipInsideViewport(await inspectTip(page), "收件箱使用说明");
      if (cfg.name === "compact-960-light" || cfg.name === "compact-960-dark") {
        await capture(page, `${cfg.name}-inbox-help`);
      }
    } else {
      assert.equal((await inspectTip(page)).visible, false, "wide help button with visible text should not show redundant tooltip");
    }

    const unreadRow = page.locator('.inbox-row.unread:not([data-conv^="larkx:doc:"]):visible').first();
    await unreadRow.waitFor();
    await unreadRow.hover();
    const pinAct = unreadRow.locator('[data-inbox-row-act="pin"]');
    const readAct = unreadRow.locator('[data-inbox-row-act="read"]');
    assert.equal(await pinAct.getAttribute("title"), null);
    assert.equal(await readAct.getAttribute("title"), null);
    await pinAct.hover();
    await assertTipInsideViewport(await inspectTip(page), await pinAct.getAttribute("aria-label"));
    await readAct.hover();
    await assertTipInsideViewport(await inspectTip(page), "标为已读");
    if (cfg.name === "desktop-1440-light" || cfg.name === "desktop-1440-dark") {
      await capture(page, `${cfg.name}-inbox-list-acts`);
    }

    await unreadRow.locator(".inbox-open").click();
    const cfgBtn = page.locator(".conv-card .conv-cfg-btn");
    await cfgBtn.waitFor();
    assert.equal(await cfgBtn.getAttribute("title"), null);
    await cfgBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "会话设置");
    const attachBtn = page.locator(".conv-card .icon-btn.attach");
    assert.equal(await attachBtn.getAttribute("title"), null);
    await attachBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "添加图片或文件");
    const emojiBtn = page.locator(".conv-card [data-inline-emoji]");
    if (await emojiBtn.count()) {
      assert.equal(await emojiBtn.first().getAttribute("title"), null);
      if (await emojiBtn.first().isEnabled()) {
        await emojiBtn.first().hover();
        await assertTipInsideViewport(await inspectTip(page), "插入表情");
      }
    }

    // Document comment settings icon (web/inbox-history.js).
    const backBeforeDoc = page.locator(".conv-back:visible");
    if (await backBeforeDoc.count()) await backBeforeDoc.first().click();
    await page.locator('[data-inbox-sub="doc"]:visible').first().click();
    const docRow = page.locator(".inbox-row:visible").first();
    await docRow.waitFor();
    await docRow.locator(".inbox-open").click();
    await page.locator(".doc-card .doc-title").waitFor();
    const docCfgBtn = page.locator(".doc-card .conv-cfg-btn");
    await docCfgBtn.waitFor();
    assert.equal(await docCfgBtn.getAttribute("title"), null);
    await docCfgBtn.hover();
    await assertTipInsideViewport(await inspectTip(page), "会话设置");
    if (cfg.name === "compact-960-light" || cfg.name === "compact-960-dark") {
      await capture(page, `${cfg.name}-doc-settings`);
    }

    const backBtn = page.locator(".conv-back:visible");
    if (await backBtn.count()) await backBtn.first().click();
    await page.locator('[data-inbox-channel="github"]:visible').first().click();
    const ghUnreadRow = page.locator(".gh-row.unread:visible").first();
    if (await ghUnreadRow.count()) {
      await ghUnreadRow.hover();
      const ghReadAct = ghUnreadRow.locator('[data-inbox-row-act="read"]');
      assert.equal(await ghReadAct.getAttribute("title"), null);
      await ghReadAct.hover();
      await assertTipInsideViewport(await inspectTip(page), "标为已读");
    }
    await page.locator('[data-gh-item="example/shop-api/pulls/412"]').click();
    await page.locator('[data-gh-mode="collie"]').click();
    for (const [id, expected] of [["tasks", "提炼结论待办"], ["pr", "梳理 PR 阻塞"]]) {
      await page.locator(`.gh-card [data-prompt-button="${id}"]`).hover();
      await assertTipInsideViewport(await inspectTip(page), expected);
    }
    if (cfg.name === "desktop-1440-light" || cfg.name === "desktop-1440-dark") {
      await capture(page, `${cfg.name}-github-dock`);
    }

    // 10. Keyboard focus shows tooltip and Escape / blur dismisses it immediately.
    await page.mouse.move(10, 10);
    assert.equal((await inspectTip(page)).visible, false);
    const prBtn = page.locator('.gh-card [data-prompt-button="pr"]');
    await prBtn.evaluate((el) => el.focus());
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Tab");
    await assertTipInsideViewport(await inspectTip(page), "梳理 PR 阻塞");
    await page.keyboard.press("Escape");
    assert.equal((await inspectTip(page)).visible, false);

    assert.deepEqual(errors, []);
  });
}

for (const cfg of [
  { name: "narrow-mouse-650-light", width: 650, height: 900, theme: "light", mobile: false },
  { name: "narrow-mouse-650-dark", width: 650, height: 900, theme: "dark", mobile: false },
]) {
  test(`icon hover tooltips on narrow mouse selection bar: ${cfg.name}`, async (t) => {
    const { page, errors } = await openPage(t, cfg);
    const asst = page.locator('#super-thread .msg[data-id="e2"]');
    await asst.waitFor();
    const qbar = await selectParagraph(page, asst.locator("p").first());
    assert.equal(await qbar.locator("button[title]").count(), 0);
    for (const [sel, expected] of [
      ["[data-copy-fragment]", "复制"],
      [".q-main", "引用到输入框"],
      ["[data-bm-selection]", "存为书签"],
      ["[data-aside]", "侧边聊天"],
      ['[data-prompt-button="explain"]', "解释这段"],
      ['[data-prompt-button="edit"]', "只改这一段"],
    ]) {
      await qbar.locator(sel).hover();
      await assertTipInsideViewport(await inspectTip(page), expected);
    }
    await qbar.locator("[data-bm-selection]").hover();
    await assertTipInsideViewport(await inspectTip(page), "存为书签");
    await capture(page, `${cfg.name}-selection-bar`);
    assert.deepEqual(errors, []);
  });
}

test("icon hover tooltips: English locale and in-page zh/en switching", async (t) => {
  const { page, errors } = await openPage(t, { width: 1440, theme: "light", lang: "en" });
  const asst = page.locator('#super-thread .msg[data-id="e2"]');
  await asst.waitFor();
  await asst.hover();
  const acts = asst.locator(".msg-acts");
  for (const [sel, expected] of [
    ["[data-copy]", "Copy"],
    ["[data-re]", "Quote reply"],
    ["[data-pin]", "Pin"],
    ["[data-bm-entry]", "Bookmark"],
    ["[data-share-card]", "Export image"],
    ["[data-feedback-entry]", "Report a problem"],
    ['[data-prompt-button="plain"]', "Explain in plain language"],
    ['[data-prompt-button="start"]', "Start from this plan"],
  ]) {
    await acts.locator(sel).hover();
    await assertTipInsideViewport(await inspectTip(page), expected);
  }
  await page.locator('#super-composer .prompt-buttons-dock [data-prompt-button="plan"]').hover();
  await assertTipInsideViewport(await inspectTip(page), "Break down a plan");

  // In-page language switch en -> zh updates tooltips live.
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  await page.mouse.move(10, 10);
  await page.locator('#super-composer .prompt-buttons-dock [data-prompt-button="plan"]').hover();
  await assertTipInsideViewport(await inspectTip(page), "拆方案");
  await asst.hover();
  await acts.locator("[data-share-card]").hover();
  await assertTipInsideViewport(await inspectTip(page), "生成分享图");
  assert.deepEqual(errors, []);
});

test("inbox filter overflow arrows and workbench search rebuild stay clean", async (t) => {
  // 1. Overflowing inbox filter rail arrows at 820x900 (R2 P1-1).
  {
    const { page, errors } = await openPage(t, { width: 820, height: 900, theme: "light" });
    await page.evaluate(() => { location.hash = "#/auto/inbox"; });
    await page.locator('[data-inbox-channel="larkx"]:visible').first().click();
    const rail = page.locator('.inbox-filter-rail[data-overflow]:visible').first();
    await rail.waitFor();
    const leftArrow = rail.locator('[data-inbox-filter-arrow="-1"]');
    const rightArrow = rail.locator('[data-inbox-filter-arrow="1"]');
    assert.equal(await leftArrow.getAttribute("title"), null);
    assert.equal(await rightArrow.getAttribute("title"), null);
    // Disabled left arrow stays silent; enabled right arrow shows unified single-line tooltip.
    assert.equal(await leftArrow.getAttribute("aria-disabled"), "true");
    await leftArrow.hover();
    assert.equal((await inspectTip(page)).visible, false, "disabled filter arrow must not show tooltip");
    assert.equal(await rightArrow.getAttribute("aria-disabled"), "false");
    await rightArrow.hover();
    await assertTipInsideViewport(await inspectTip(page), "向右滚动筛选");
    await capture(page, "inbox-filter-arrow-820-light");
    assert.deepEqual(errors, []);
  }

  // 2. Workbench messages search toggle click rebuilds DOM without re-opening tooltip while stationary (R2 P1-2).
  for (const theme of ["light", "dark"]) {
    const { page, errors } = await openPage(t, { width: 1440, height: 900, theme });
    await page.evaluate(() => { location.hash = "#/wb/_/messages"; });
    await page.locator(".inbox-row:visible").first().waitFor();
    const search = page.locator("[data-wb-inbox-search-toggle]:visible");
    assert.equal(await search.getAttribute("title"), null);
    await search.hover();
    await assertTipInsideViewport(await inspectTip(page), "搜索会话");
    await search.click();
    await page.locator("[data-wb-inbox-search-panel]:visible").waitFor();
    await page.waitForTimeout(500);
    assert.equal((await inspectTip(page)).visible, false, "tooltip must not re-open after click rebuild while pointer is stationary");
    if (theme === "light") await capture(page, "wb-messages-search-clicked-1440-light");

    // Moving pointer away and re-entering restores tooltip.
    await page.mouse.move(10, 10);
    await search.hover();
    await assertTipInsideViewport(await inspectTip(page), "搜索会话");
    assert.deepEqual(errors, []);
  }
});

test("R3 leftovers: composer/shell icons, rich-content title boundary, and native top-layer visibility", async (t) => {
  const { page, errors } = await openPage(t, { width: 1440, height: 900, theme: "light" });
  const tinyPng = Buffer.from(
    "iVBORw0KGgoAAAANSUhEUgAAABAAAAAQCAIAAACQkWg2AAAAG0lEQVR4nGP4z8BAEmIY1TCqYVRDi28YGAAAj9QBAf4zL2MAAAAASUVORK5CYII=",
    "base64",
  );
  await page.route("**/api/inbox/avatar?*", (route) => route.fulfill({ contentType: "image/png", body: tinyPng }));
  await page.evaluate(() => { document.querySelector(".demo-badge")?.remove(); });

  // 1. P1-1: Main composer cancel-quote, attach, send, plus sidebar new/settings icons.
  const asst = page.locator('#super-thread .msg[data-id="e2"]');
  await asst.waitFor();
  await asst.hover();
  await asst.locator(".msg-acts [data-re]").click();
  const cancelQuote = page.locator("#re-draft button");
  await cancelQuote.waitFor();
  assert.equal(await cancelQuote.getAttribute("title"), null);
  await cancelQuote.hover();
  await assertTipInsideViewport(await inspectTip(page), "取消引用");
  await capture(page, "r3-composer-cancel-quote-1440-light");
  await cancelQuote.click();
  await page.locator("#re-draft").waitFor({ state: "hidden" });

  for (const [sel, expected] of [
    ["#super-composer .icon-btn.attach", "添加图片或文件"],
    ["#super-composer button.send", "发送 (Enter)"],
    ["#new-btn", "新建 Agent"],
    ["#nav-prefs", "设置"],
  ]) {
    const el = page.locator(sel);
    assert.equal(await el.getAttribute("title"), null, `${sel} must not carry native title`);
    await el.hover();
    await assertTipInsideViewport(await inspectTip(page), expected);
  }

  // 2. P1-2 (rich-content SVG card): no ancestor message timestamp title leakage on toolbar icons.
  await page.evaluate(() => {
    const msg = document.querySelector('#super-thread .msg[data-id="e2"]');
    const html = window.duomuRichContent.fence(
      "svg Demo",
      '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 80 40"><rect width="80" height="40" rx="6" fill="#2563eb"/></svg>',
      true,
    );
    msg.querySelector(".msg-acts").insertAdjacentHTML("beforebegin", html);
    const card = msg.querySelector('[data-rich-card="svg"]');
    card.querySelectorAll("button").forEach((b) => { b.disabled = false; });
  });
  const expandBtn = page.locator('#super-thread .msg[data-id="e2"] [data-rich-expand]').first();
  await expandBtn.waitFor();
  const expandTitleChain = await expandBtn.evaluate((el) => {
    for (let cur = el; cur; cur = cur.parentElement) {
      if (cur.hasAttribute("title")) return cur.getAttribute("title");
    }
    return null;
  });
  assert.equal(expandTitleChain, "", "rich-content pure-icon button must stop parent message timestamp title inheritance");
  await expandBtn.hover();
  await assertTipInsideViewport(await inspectTip(page), "放大矢量图");

  // 3. P1-3 (native modal <dialog>): tooltip paints in top layer above dialog, verified by stable pixel diff!
  await asst.hover();
  await asst.locator('[data-prompt-button="plain"]').click();
  const previewDialog = page.locator("dialog.prompt-result-sheet[open]");
  const previewClose = previewDialog.locator('.icon-btn[data-preview-action="close"]');
  await previewClose.waitFor();
  // Wait for preview body content & fonts to settle so centered dialog height does not shift during sampling (P2-1).
  await page.waitForFunction(() => {
    const body = document.querySelector("dialog.prompt-result-sheet[open] .sheet-body");
    return Boolean(body && body.textContent.trim().length > 20);
  });
  await page.evaluate(() => document.fonts?.ready?.then?.(() => {}) || Promise.resolve());
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

  await previewClose.hover();
  const modalTip = await inspectTip(page);
  await assertTipInsideViewport(modalTip, "关闭");
  assert.equal(await page.locator("#icon-hover-tip").evaluate((el) => el.matches(":popover-open")), true);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  const modalClip = {
    x: Math.max(0, Math.floor(modalTip.left)),
    y: Math.max(0, Math.floor(modalTip.top)),
    width: Math.ceil(modalTip.width),
    height: Math.ceil(modalTip.height),
  };
  // Decouple pixel-diff sampling from optional evidence capture so DUOMU_ICON_TOOLTIP_EVIDENCE never perturbs frames.
  assert.equal((await inspectTip(page)).visible, true);
  const modalVisiblePng = await page.screenshot({ clip: modalClip });
  await page.mouse.move(10, 10);
  assert.equal((await inspectTip(page)).visible, false);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  const modalHiddenPng = await page.screenshot({ clip: modalClip });
  assert.equal(Buffer.compare(modalVisiblePng, modalHiddenPng) !== 0, true, "tooltip above native modal dialog must visibly change pixels");
  if (evidence) {
    await previewClose.hover();
    assert.equal((await inspectTip(page)).visible, true);
    await capture(page, "r3-modal-dialog-top-layer-1440-light");
  }
  await previewClose.click();

  // 4. P1-2 + P1-3 (Feishu emoji popover): child img omits native title, and tooltip paints visibly above popover!
  await page.evaluate(() => { location.hash = "#/auto/inbox"; });
  await page.locator('[data-inbox-channel="larkx"]:visible').first().click();
  await page.locator('.inbox-row.unread:not([data-conv^="larkx:doc:"]):visible').first().locator(".inbox-open").click();
  await page.locator(".conv-card [data-inline-emoji]").waitFor();
  await page.evaluate(() => {
    const trigger = document.querySelector(".conv-card [data-inline-emoji]");
    const input = document.querySelector(".conv-card textarea");
    trigger.disabled = false;
    const lark = {
      emoji: Array.from({ length: 12 }, (_, i) => ({
        key: `TEST_${i + 1}`,
        label: `测试表情${i + 1}`,
        url: `/api/inbox/avatar?emoji=${i + 1}`,
      })),
      recent_emoji: ["TEST_1", "TEST_7"],
    };
    window.duomuInboxEmoji.click(trigger, lark, input, { preventDefault() {} });
  });
  const emojiBtn = page.locator('.inline-emoji-picker:popover-open button[data-emoji-label="测试表情7"]').last();
  await emojiBtn.waitFor();
  assert.equal(await emojiBtn.getAttribute("title"), null);
  assert.equal(await emojiBtn.locator("img").getAttribute("title"), null, "picker emoji img must omit native title to prevent double bubble");
  await emojiBtn.hover();
  const popTip = await inspectTip(page);
  await assertTipInsideViewport(popTip, "测试表情7");
  assert.equal(await page.locator("#icon-hover-tip").evaluate((el) => el.matches(":popover-open")), true);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  const popClip = {
    x: Math.max(0, Math.floor(popTip.left)),
    y: Math.max(0, Math.floor(popTip.top)),
    width: Math.ceil(popTip.width),
    height: Math.ceil(popTip.height),
  };
  assert.equal((await inspectTip(page)).visible, true);
  const popVisiblePng = await page.screenshot({ clip: popClip });
  await page.mouse.move(10, 10);
  assert.equal((await inspectTip(page)).visible, false);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  const popHiddenPng = await page.screenshot({ clip: popClip });
  assert.equal(Buffer.compare(popVisiblePng, popHiddenPng) !== 0, true, "tooltip above native emoji popover must visibly change pixels");
  if (evidence) {
    await emojiBtn.hover();
    assert.equal((await inspectTip(page)).visible, true);
    await capture(page, "r3-emoji-popover-top-layer-1440-light");
  }

  assert.deepEqual(errors, []);
});

test("leftovers R1: #super-jump stage tooltip sync and non-popover modal dialog fallback", async (t) => {
  const { page, errors } = await openPage(t, { width: 1440, theme: "light" });
  await page.evaluate(() => document.querySelector(".demo-badge")?.remove());
  const asst = page.locator('#super-thread .msg[data-id="e2"]');
  await asst.waitFor();

  // 1. P1-1: #super-jump transitions bottom -> return -> locale switch -> click returns to reading spot.
  // Ensure main thread is tall enough to scroll well above the bottom threshold.
  await page.evaluate(() => {
    const thread = document.getElementById("super-thread");
    for (let i = 0; i < 18; i++) {
      const m = document.createElement("div");
      m.className = "msg say";
      m.dataset.id = `pad-${i}`;
      m.innerHTML = `<div class="body"><p>Padding message ${i} to create scrollback for jump button verification.</p></div>`;
      thread.appendChild(m);
    }
    const sc = thread.parentElement;
    sc.scrollTop = sc.scrollHeight;
    sc.dispatchEvent(new Event("scroll"));
  });
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  await page.evaluate(() => {
    const sc = document.getElementById("super-thread").parentElement;
    sc.scrollTop = 120;
    sc.dispatchEvent(new Event("scroll"));
  });
  const jumpBtn = page.locator("#super-jump");
  await jumpBtn.waitFor({ state: "visible" });
  const initialScroll = await page.evaluate(() => document.getElementById("super-thread").parentElement.scrollTop);
  assert.equal(await jumpBtn.getAttribute("title"), null, "#super-jump must not have native title in bottom stage");
  assert.equal(await jumpBtn.getAttribute("data-stage"), "bottom");
  await jumpBtn.hover();
  await assertTipInsideViewport(await inspectTip(page), "跳到最新消息");

  // Click to jump to bottom -> stage flips to "return"
  await jumpBtn.click();
  await page.waitForFunction(() => document.getElementById("super-jump")?.dataset.stage === "return");
  await page.mouse.move(10, 10);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(r)));
  const effectiveJumpTitle = await jumpBtn.evaluate((el) => {
    for (let cur = el; cur; cur = cur.parentElement) {
      if (cur.hasAttribute("title")) return cur.getAttribute("title");
    }
    return null;
  });
  assert.equal(await jumpBtn.getAttribute("title"), null, "#super-jump must never write back native title in return stage");
  assert.ok(!effectiveJumpTitle, `effective native title must be empty, got ${effectiveJumpTitle}`);
  assert.equal(await jumpBtn.getAttribute("aria-label"), "返回上次阅读位置");
  await jumpBtn.hover();
  await assertTipInsideViewport(await inspectTip(page), "返回上次阅读位置");

  // Locale switch while in return stage updates both data-tip and visible tooltip
  await page.evaluate(() => window.DuomuI18n.setLang("en"));
  const enReturnLabel = await page.evaluate(() => window.DuomuI18n.t("collie.jumpReturn"));
  assert.equal(await jumpBtn.getAttribute("title"), null, "#super-jump must stay free of native title after locale switch");
  assert.equal(await jumpBtn.getAttribute("data-tip"), enReturnLabel);
  await assertTipInsideViewport(await inspectTip(page), enReturnLabel);
  await page.evaluate(() => window.DuomuI18n.setLang("zh"));
  assert.equal(await jumpBtn.getAttribute("data-tip"), "返回上次阅读位置");

  // Clicking in return stage actually scrolls back toward the previous reading position
  const bottomScroll = await page.evaluate(() => document.getElementById("super-thread").parentElement.scrollTop);
  assert.ok(bottomScroll > initialScroll + 200, `expected bottom scroll (${bottomScroll}) > initial (${initialScroll})`);
  await jumpBtn.click();
  await page.waitForFunction((target) => {
    const top = document.getElementById("super-thread").parentElement.scrollTop;
    return Math.abs(top - target) < 80;
  }, initialScroll, { timeout: 5000 });

  // 2. P1-2: Non-Popover API fallback inside modal #feedback-dialog (missing API & throwing API).
  await page.mouse.move(10, 10);
  await page.evaluate(() => {
    delete HTMLElement.prototype.showPopover;
    delete HTMLElement.prototype.hidePopover;
    document.getElementById("icon-hover-tip")?.remove();
  });
  await asst.scrollIntoViewIfNeeded();
  await asst.hover();
  await asst.locator(".msg-acts .feedback-btn").click();
  const fbDialog = page.locator("dialog#feedback-dialog[open]");
  const fbClose = fbDialog.locator("#feedback-close");
  await fbClose.waitFor();
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));

  assert.equal(await fbClose.getAttribute("title"), null, "#feedback-close must not carry native title");
  assert.equal(await fbClose.getAttribute("aria-label"), "关闭");
  await fbClose.hover();
  const fbTip = await inspectTip(page);
  await assertTipInsideViewport(fbTip, "关闭");
  assert.equal(
    await page.locator("#icon-hover-tip").evaluate((el) => el.parentElement?.id === "feedback-dialog"),
    true,
    "without Popover API, tooltip must mount inside the open modal dialog",
  );
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  // Verify BOTH upper and lower halves of tooltip visibly change pixels (not clipped by dialog or occluded by backdrop).
  const halfH = Math.max(4, Math.floor(fbTip.height / 2));
  const upperClip = { x: Math.max(0, Math.floor(fbTip.left)), y: Math.max(0, Math.floor(fbTip.top)), width: Math.ceil(fbTip.width), height: halfH };
  const lowerClip = { x: Math.max(0, Math.floor(fbTip.left)), y: Math.max(0, Math.floor(fbTip.top) + halfH), width: Math.ceil(fbTip.width), height: Math.max(4, Math.ceil(fbTip.height) - halfH) };
  const upperVis = await page.screenshot({ clip: upperClip });
  const lowerVis = await page.screenshot({ clip: lowerClip });
  await page.mouse.move(10, 10);
  assert.equal((await inspectTip(page)).visible, false);
  await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
  const upperHid = await page.screenshot({ clip: upperClip });
  const lowerHid = await page.screenshot({ clip: lowerClip });
  assert.equal(Buffer.compare(upperVis, upperHid) !== 0, true, "upper half of fallback modal tooltip must visibly render");
  assert.equal(Buffer.compare(lowerVis, lowerHid) !== 0, true, "lower half of fallback modal tooltip must not be clipped by dialog");

  if (evidence) {
    await fbClose.hover();
    assert.equal((await inspectTip(page)).visible, true);
    await capture(page, "r3-leftovers-no-popover-feedback-dialog-1440-light");
    await page.mouse.move(10, 10);
  }

  // Keyboard focus inside #feedback-dialog shows fallback tooltip on #feedback-close and hides when focus leaves.
  await page.locator("#feedback-description").focus();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Shift+Tab");
  assert.equal(await page.evaluate(() => document.activeElement?.id), "feedback-close");
  await assertTipInsideViewport(await inspectTip(page), "关闭");
  assert.equal(await page.locator("#icon-hover-tip").evaluate((el) => el.parentElement?.id === "feedback-dialog"), true);
  await page.locator("#feedback-description").focus();
  assert.equal((await inspectTip(page)).visible, false, "focusing textarea must hide modal fallback tooltip");
  assert.equal(await page.locator("#icon-hover-tip").evaluate((el) => el.parentElement === document.body), true);

  // Pressing Escape closes the modal dialog cleanly without leaving any tooltip open or stranded inside dialog.
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Shift+Tab");
  await assertTipInsideViewport(await inspectTip(page), "关闭");
  await page.keyboard.press("Escape");
  await page.waitForFunction(() => !document.getElementById("feedback-dialog")?.open);
  assert.deepEqual(
    await page.locator("#icon-hover-tip").evaluate((el) => ({
      parentTag: el.parentElement?.tagName,
      parentId: el.parentElement?.id || "",
      hidden: el.hidden,
    })),
    { parentTag: "BODY", parentId: "", hidden: true },
    "Escape closing modal dialog must hide tooltip and return tip element to document.body",
  );

  // Also verify throwing showPopover() triggers the same modal fallback cleanly.
  await page.evaluate(() => {
    HTMLElement.prototype.showPopover = () => { throw new Error("simulated showPopover failure"); };
    HTMLElement.prototype.hidePopover = () => {};
    if (!document.getElementById("feedback-dialog")?.open) {
      document.getElementById("feedback-dialog")?.showModal();
    }
  });
  await fbClose.waitFor();
  await fbClose.hover();
  await assertTipInsideViewport(await inspectTip(page), "关闭");
  assert.equal(
    await page.locator("#icon-hover-tip").evaluate((el) => el.parentElement?.id === "feedback-dialog"),
    true,
    "throwing showPopover() must also fall back to mounting inside the open modal dialog",
  );
  await fbClose.click();
  await page.waitForFunction(() => !document.getElementById("feedback-dialog")?.open);
  assert.deepEqual(
    await page.locator("#icon-hover-tip").evaluate((el) => ({
      parentTag: el.parentElement?.tagName,
      parentId: el.parentElement?.id || "",
      hidden: el.hidden,
      text: el.textContent,
    })),
    { parentTag: "BODY", parentId: "", hidden: true, text: "关闭" },
    "closing modal dialog must hide tooltip and move it back to document.body",
  );

  assert.deepEqual(errors, []);
});

const dockButton = (page, id) => page.locator(`#super-composer .prompt-buttons-dock [data-prompt-button="${id}"]`);
const centerOf = async (button) => {
  const box = await button.boundingBox();
  return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
};
const saveElsewhere = (page, body) => page.evaluate((b) => window.saveButtonsElsewhere(b), body);
const recordPromptClicks = (page) => page.evaluate(() => {
  window.promptClicks = [];
  document.addEventListener("click", (ev) => {
    const id = ev.target.closest("[data-prompt-button]")?.dataset.promptButton;
    if (id) window.promptClicks.push(id);
  }, true);
});
const promptClicks = (page) => page.evaluate(() => window.promptClicks);

test("a config that changes nothing leaves the mounted prompt buttons alone", async (t) => {
  const { page, errors } = await openPage(t);
  await page.locator('#super-thread .msg[data-id="e2"] .msg-acts [data-prompt-button]').first().waitFor({ state: "attached" });
  await dockButton(page, "plan").waitFor();
  await saveElsewhere(page, { action: "set_prefs" });
  await recordPromptClicks(page);
  await page.evaluate(() => { window.mounted = [...document.querySelectorAll("#app [data-prompt-button]")]; });
  const at = await centerOf(dockButton(page, "plan"));
  await page.mouse.move(at.x, at.y);
  await page.mouse.down();
  await saveElsewhere(page, { action: "set_prefs" });
  await page.mouse.up();
  assert.deepEqual(await promptClicks(page), ["plan"]);
  const kept = await page.evaluate(() => ({ all: window.mounted.length, kept: window.mounted.filter((b) => b.isConnected).length }));
  assert.ok(kept.all >= 8, JSON.stringify(kept));
  assert.equal(kept.kept, kept.all, "no button may be rebuilt");
  assert.deepEqual(errors, []);
});

for (const touch of [false, true]) {
  test(`a config change keeps the ${touch ? "tap" : "click"} it arrives under`, async (t) => {
    const { page, errors } = await openPage(t, touch ? { width: 390, height: 844, mobile: true } : {});
    const plan = dockButton(page, "plan"), summary = dockButton(page, "summary");
    await plan.waitFor();
    await saveElsewhere(page, { action: "set_prefs" });
    await recordPromptClicks(page);

    const at = await centerOf(plan);
    if (touch) {
      const cdp = await page.context().newCDPSession(page);
      await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [at] });
      await saveElsewhere(page, { action: "toggle", id: "summary", enabled: false });
      assert.equal(await summary.count(), 1, "the dock waits for the tap to end");
      await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    } else {
      await page.mouse.move(at.x, at.y);
      await page.mouse.down();
      await saveElsewhere(page, { action: "toggle", id: "summary", enabled: false });
      assert.equal(await summary.count(), 1, "the dock waits for the click to end");
      await page.mouse.up();
    }
    await summary.waitFor({ state: "detached" });
    assert.deepEqual(await promptClicks(page), ["plan"]);
    assert.deepEqual(errors, []);
  });
}

const pauseSummary = (page) => saveElsewhere(page, { action: "toggle", id: "summary", enabled: false });
async function openDock(t) {
  const { page, errors } = await openPage(t);
  const plan = dockButton(page, "plan"), summary = dockButton(page, "summary");
  await plan.waitFor();
  await saveElsewhere(page, { action: "set_prefs" });
  const at = await centerOf(plan);
  await page.mouse.move(at.x, at.y);
  return { page, errors, summary };
}
// A drag as the page sees one; the browser's own may end without a pointercancel.
const dragPlan = (page, type) => page.evaluate((type) => {
  const button = document.querySelector('#super-composer [data-prompt-button="plan"]');
  button.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
}, type);
const dropZones = (page) => page.locator("#super-composer .pb-drop-zone").count();

for (const [away, leave] of [
  ["in the background", () => {
    Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
    document.dispatchEvent(new Event("visibilitychange"));
  }],
  ["without focus", () => window.dispatchEvent(new Event("blur"))],
]) {
  test(`a page put ${away} during a press or a drag draws the config that arrived`, async (t) => {
    const { page, errors, summary } = await openDock(t);
    await page.mouse.down();
    await pauseSummary(page);
    assert.equal(await summary.count(), 1, "held by the press");
    await page.evaluate(leave);
    await summary.waitFor({ state: "detached" });

    await page.evaluate(() => { delete document.hidden; });
    await dragPlan(page, "dragstart");
    assert.ok(await dropZones(page) > 0);
    await saveElsewhere(page, { action: "toggle", id: "summary", enabled: true });
    assert.equal(await summary.count(), 0, "held by the drag");
    await page.evaluate(leave);
    await summary.waitFor();
    assert.equal(await dropZones(page), 0);
    assert.deepEqual(errors, []);
  });
}

const PLAN_FIRST = { action: "reorder", ids: ["plan", "continue", "summary"] };
for (const { name, press, change, under } of [
  { name: "moved away", press: "plan", change: PLAN_FIRST, under: "continue" },
  { name: "paused", press: "continue", change: { action: "toggle", id: "continue", enabled: false }, under: "plan" },
  { name: "deleted", press: "custom", change: { action: "delete" }, under: "plan" },
  { name: "redrawn in place", press: "plan", change: "tone", under: "plan" },
  { name: "left alone", press: "plan", change: { action: "set_prefs" }, under: "plan" },
]) {
  test(`a long touch on a prompt button that is ${name} meanwhile presses that button or none`, async (t) => {
    const { page, errors } = await openPage(t, { width: 390, height: 844, mobile: true });
    await dockButton(page, "plan").waitFor();
    await saveElsewhere(page, { action: "set_prefs" });
    if (press === "custom") {
      await saveElsewhere(page, { action: "save", item: {
        enabled: true, label: "临时", prompt: "临时", icon: "zap", tone: "analysis", mode: "send", rank: 15, mounts: { dock: "top" },
      } });
    }
    const id = press !== "custom" ? press : await page.evaluate(() => window.duomuPromptButtons.listItems().find((it) => it.label === "临时").id);
    const button = dockButton(page, id);
    await button.waitFor();
    const at = await centerOf(button);
    const idUnder = () => page.evaluate(({ x, y }) => document.elementFromPoint(x, y)?.closest("[data-prompt-button]")?.dataset.promptButton, at);
    const did = () => page.evaluate(() => ({
      sent: (window.sent || []).filter((path) => !path.endsWith("/read")),
      open: [...document.querySelectorAll("dialog[open]")].map((d) => d.className),
    }));
    const quiet = await did();
    assert.deepEqual(quiet.open, []);
    const cdp = await page.context().newCDPSession(page);
    const touch = (type, touchPoints) => cdp.send("Input.dispatchTouchEvent", { type, touchPoints });

    await touch("touchStart", [at]);
    await page.evaluate(({ change, id }) => {
      const item = window.duomuPromptButtons.item(id);
      return window.saveButtonsElsewhere(change === "tone" ? { action: "save", item: { ...item, tone: "review" } } : { id, ...change });
    }, { change, id });
    await page.waitForTimeout(1250); // longer than a press holds redraws
    assert.equal(await idUnder(), under);
    await recordPromptClicks(page);
    await touch("touchEnd", []);
    await page.evaluate(() => new Promise((r) => setTimeout(r, 300)));
    if (under === id) {
      assert.deepEqual(await promptClicks(page), [id]);
      assert.equal((await did()).open.length, 1);
      await page.keyboard.press("Escape");
      await page.waitForFunction(() => !document.querySelector("dialog[open]"));
    } else {
      assert.deepEqual(await did(), quiet, "nothing may be sent or opened");
    }

    const next = await centerOf(dockButton(page, under));
    await page.touchscreen.tap(next.x, next.y);
    if (under === "plan") await page.locator("dialog[open]").waitFor();
    else await page.waitForFunction(() => window.sent?.includes("/api/super/say"));
    assert.deepEqual(errors, []);
  });
}

test("a right button press on a prompt button holds nothing", async (t) => {
  const { page, errors, summary } = await openDock(t);
  await page.mouse.down({ button: "right" }); // a native menu takes the release
  await pauseSummary(page);
  assert.equal(await summary.count(), 0);
  assert.deepEqual(errors, []);
});

test("a press whose release never reaches the page ends by itself", async (t) => {
  const { page, errors, summary } = await openDock(t);
  await page.mouse.down();
  await pauseSummary(page);
  assert.equal(await summary.count(), 1, "held by the press");
  await summary.waitFor({ state: "detached" });
  assert.deepEqual(errors, []);
});

test("a drag that ends without a pointercancel draws the config that arrived", async (t) => {
  const { page, errors, summary } = await openDock(t);
  await page.mouse.down();
  await dragPlan(page, "dragstart");
  await pauseSummary(page);
  assert.equal(await summary.count(), 1, "held by the drag");
  await dragPlan(page, "dragend");
  await summary.waitFor({ state: "detached" });
  assert.equal(await dropZones(page), 0);
  assert.deepEqual(errors, []);
});

test("dragging a prompt button to another dock survives a config that arrives meanwhile", async (t) => {
  const { page, errors, summary } = await openDock(t);
  const at = await centerOf(dockButton(page, "plan"));
  await page.mouse.down();
  await page.mouse.move(at.x + 5, at.y + 5, { steps: 3 });
  const zone = page.locator("#super-composer .pb-drop-zone.pb-drop-tools");
  await zone.waitFor();
  await pauseSummary(page);
  assert.equal(await summary.count(), 1, "held by the drag");
  const to = await centerOf(zone);
  await page.mouse.move(to.x, to.y, { steps: 4 });
  await page.mouse.up();
  await page.locator('#super-composer .prompt-buttons-tools [data-prompt-button="plan"]').waitFor();
  await summary.waitFor({ state: "detached" });
  assert.equal(await dropZones(page), 0);
  assert.deepEqual(errors, []);
});

test("snapshots of one revision ask for the prompt button config once", async (t) => {
  const { page, errors } = await openPage(t);
  await dockButton(page, "plan").waitFor();
  await saveElsewhere(page, { action: "set_prefs" });
  const loads = await page.evaluate(async () => {
    const before = window.buttonConfigLoads;
    let answer;
    window.buttonConfigGate = new Promise((resolve) => { answer = resolve; });
    // The second snapshot comes while the first one's request is under way.
    await window.saveButtonsElsewhere({ action: "set_prefs" }, (send) => { send(); send(); answer(); });
    return window.buttonConfigLoads - before;
  });
  assert.equal(loads, 1);
  assert.deepEqual(errors, []);
});

test("a config change keeps the focus on the same button or field", async (t) => {
  const { page, errors } = await openPage(t);
  const plan = dockButton(page, "plan"), summary = dockButton(page, "summary");
  await plan.waitFor();
  await saveElsewhere(page, { action: "set_prefs" });
  await plan.focus();
  await saveElsewhere(page, { action: "toggle", id: "summary", enabled: false });
  await summary.waitFor({ state: "detached" });
  assert.equal(await page.evaluate(() => document.activeElement?.dataset.promptButton), "plan");

  // A button beside the input wraps the field, which must stay focused too.
  const input = page.locator("#super-input");
  await input.fill("写到一半的草稿");
  await input.evaluate((el) => { el.focus(); el.setSelectionRange(2, 4); });
  await page.evaluate(async () => {
    const item = window.duomuPromptButtons.item("summary");
    await window.saveButtonsElsewhere({ action: "save", item: { ...item, enabled: true, mounts: { ...item.mounts, dock: "left" } } });
  });
  await page.locator('#super-composer .prompt-buttons-left [data-prompt-button="summary"]').waitFor();
  assert.deepEqual(await input.evaluate((el) => [document.activeElement === el, el.value, el.selectionStart, el.selectionEnd]),
    [true, "写到一半的草稿", 2, 4]);
  assert.deepEqual(errors, []);
});

test("a tooltip follows its button through a redraw and goes when it is removed", async (t) => {
  const { page, errors } = await openPage(t);
  await dockButton(page, "plan").waitFor();
  await saveElsewhere(page, { action: "set_prefs" });
  // The last one, so that no other button moves under the pointer.
  const id = await page.locator("#super-composer .prompt-buttons-dock [data-prompt-button]").last().getAttribute("data-prompt-button");
  const last = dockButton(page, id);
  const at = await centerOf(last);
  await page.mouse.move(at.x, at.y);
  await assertTipInsideViewport(await inspectTip(page), await last.getAttribute("data-tip"));
  const followed = await page.evaluate(async (id) => {
    const old = document.querySelector(`#super-composer .prompt-buttons-dock [data-prompt-button="${id}"]`);
    const item = window.duomuPromptButtons.item(id);
    await window.saveButtonsElsewhere({ action: "save", item: { ...item, tone: item.tone === "review" ? "analysis" : "review" } });
    return { replaced: !old.isConnected, hidden: document.getElementById("icon-hover-tip").hidden };
  }, id);
  assert.deepEqual(followed, { replaced: true, hidden: false }, "the tooltip moves on to the button that took its own's place");
  await saveElsewhere(page, { action: "toggle", id, enabled: false });
  await last.waitFor({ state: "detached" });
  assert.equal((await inspectTip(page)).visible, false);
  await page.mouse.move(at.x + 200, at.y);
  assert.equal((await inspectTip(page)).visible, false);
  assert.deepEqual(errors, []);
});

test("Escape keeps a tooltip away from the button that replaces its own", async (t) => {
  const { page, errors } = await openPage(t);
  const plan = dockButton(page, "plan");
  await plan.waitFor();
  await saveElsewhere(page, { action: "set_prefs" });
  const at = await centerOf(plan);
  await page.mouse.move(at.x, at.y);
  await assertTipInsideViewport(await inspectTip(page), "拆方案");
  await page.keyboard.press("Escape");
  assert.equal((await inspectTip(page)).visible, false);
  const moved = await page.evaluate(async ({ x, y }) => {
    const mounted = () => document.querySelector('#super-composer .prompt-buttons-dock [data-prompt-button="plan"]');
    const old = mounted();
    // The pointer moves on before the browser notices what is under it now.
    const move = new Promise((resolve) => new MutationObserver((_, observer) => {
      const button = mounted();
      if (!button || button === old) return;
      observer.disconnect();
      for (const type of ["pointerover", "pointermove"]) {
        button.dispatchEvent(new PointerEvent(type, { bubbles: true, pointerType: "mouse", clientX: x + 6, clientY: y + 4 }));
      }
      resolve(document.elementFromPoint(x + 6, y + 4)?.closest("[data-prompt-button]") === button);
    }).observe(document.querySelector("#super-composer"), { childList: true, subtree: true }));
    const item = window.duomuPromptButtons.item("plan");
    await window.saveButtonsElsewhere({ action: "save", item: { ...item, tone: item.tone === "review" ? "analysis" : "review" } });
    return move;
  }, at);
  assert.equal(moved, true, "the replacement stands where the old button did");
  assert.equal((await inspectTip(page)).visible, false, "moving on within the button must not bring the tooltip back");
  await page.mouse.move(at.x, at.y - 200);
  await page.mouse.move(at.x, at.y);
  await assertTipInsideViewport(await inspectTip(page), "拆方案");
  assert.deepEqual(errors, []);
});

for (const cfg of [
  { name: "mobile-390-light", width: 390, height: 844, theme: "light", mobile: true },
  { name: "mobile-390-dark", width: 390, height: 844, theme: "dark", mobile: true },
]) {
  test(`icon hover tooltips stay hidden on touch: ${cfg.name}`, async (t) => {
    const { page, errors } = await openPage(t, cfg);
    const asst = page.locator('#super-thread .msg[data-id="e2"]');
    await asst.waitFor();
    await asst.locator("p").first().tap();
    const acts = asst.locator(".msg-acts");
    await acts.waitFor();
    await acts.locator("[data-pin]").tap();
    assert.equal((await inspectTip(page)).visible, false);
    await page.locator('#super-composer .prompt-buttons-dock [data-prompt-button="summary"]').tap();
    assert.equal((await inspectTip(page)).visible, false);
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert.equal(overflow, 0);
    await capture(page, cfg.name);
    assert.deepEqual(errors, []);
  });
}
