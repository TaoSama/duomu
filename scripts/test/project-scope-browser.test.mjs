import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Chromium");
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({
    executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  });
});

after(async () => {
  await browser?.close();
});

async function withDemo({ hash = "#/collie", width = 1440, height = 900, lang = "zh", mobile = false, coarse = false }, run) {
  const context = await browser.newContext({
    viewport: { width, height: mobile ? 844 : height },
    deviceScaleFactor: 2,
    isMobile: mobile || coarse,
    hasTouch: mobile || coarse,
    locale: lang === "en" ? "en-US" : "zh-CN",
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route("http://collie-test.local/img/**", (route) => route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" }));
    await context.addInitScript((l) => {
      localStorage.setItem("duomu.lang", JSON.stringify(l));
      localStorage.setItem("duomu.theme", JSON.stringify("light"));
    }, lang);
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    page.on("response", (res) => { if (res.status() >= 400) errors.push(`HTTP ${res.status()} ${res.url()}`); });
    page.on("console", (msg) => { if (msg.type() === "error") errors.push(msg.text()); });
    await page.goto(origin + "/?clean" + hash);
    await page.locator("#app").waitFor();
    await run(page);
    assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("Settings -> Projects & Topics deep link, 2-col layout, 2048B validation, no project completion actions, sidebar lock", () =>
  withDemo({ hash: "#/settings/scopes", width: 1440, lang: "zh" }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    // Active tab and deep-link reload persistence.
    assert.equal(await page.locator('#settings-tabs a[data-settings-tab="scopes"]').getAttribute("aria-current"), "page");

    // 2-column layout on 1440px desktop (list col left of editor col).
    const gridBoxes = await page.evaluate(() => {
      const list = document.querySelector("#scopes-settings-body .scopes-list-col").getBoundingClientRect();
      const editor = document.querySelector("#scopes-settings-body .scopes-editor-col").getBoundingClientRect();
      return { listRight: list.right, editorLeft: editor.left, overflow: document.documentElement.scrollWidth - window.innerWidth };
    });
    assert.ok(gridBoxes.editorLeft >= gridBoxes.listRight - 1, `expected 2-column layout: ${JSON.stringify(gridBoxes)}`);
    assert.ok(gridBoxes.overflow <= 1, `horizontal overflow: ${gridBoxes.overflow}`);

    // R2 P2-2: project rows MUST NOT have topic completion buttons (data-pt-close / data-pt-reopen).
    assert.equal(await page.locator("#scopes-settings-body [data-pt-close], #scopes-settings-body [data-pt-reopen]").count(), 0);

    // Active scope item carries is-active & aria-current="true".
    await page.locator("#scopes-settings-body .scopes-item.is-active[aria-current='true']").waitFor();

    // 2048 B UTF-8 validation blocks saving when exceeded.
    const textarea = page.locator("#scopes-settings-body textarea[name='instructions']");
    const saveBtn = page.locator("#scopes-settings-body [data-scope-save]");
    await textarea.fill("a".repeat(2049));
    assert.equal(await saveBtn.isDisabled(), true);
    await page.locator("#scopes-settings-body [data-scope-err]:not([hidden])").waitFor();

    // Valid edit saves cleanly.
    await textarea.fill("Always run go test -race before commit.");
    assert.equal(await saveBtn.isDisabled(), false);
    await saveBtn.click();
    await page.waitForTimeout(150);

    // Reload preserves #/settings/scopes deep link.
    await page.reload();
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    assert.equal(await page.evaluate(() => location.hash), "#/settings/scopes");

    // Sidebar project row shows 11px lock icon on strict project shop-api.
    await page.locator("#session-sidebar .proj-lock-ico").first().waitFor();
  }));

test("Main chat quick scope sheet Esc focus return (R2 P2-1), desktop 32px topic Config btn (R2 P2-3), recall popover & strict search + word <mark>", () =>
  withDemo({ hash: "#/collie", width: 1440, lang: "zh" }, async (page) => {
    await page.locator("#super-thread .msg").first().waitFor();

    // Top bar preserves exact 3 native buttons: Search, Tasks, More.
    const moreBtn = page.locator('#v-duomu [data-menu="duomu-menu"]');
    await moreBtn.click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    const sheet = page.locator("#scope-sheet[open]");
    await sheet.waitFor();
    // Scope selector uses native .pick wrapper (no visible raw select).
    await sheet.locator("button.pick").first().waitFor();

    // R2 P2-1: Esc closes quick scope sheet and restores focus to persistent trigger (NOT document.body).
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open);
    const focusedTag = await page.evaluate(() => ({
      tag: document.activeElement?.tagName,
      menu: document.activeElement?.getAttribute?.("data-menu"),
    }));
    assert.notEqual(focusedTag.tag, "BODY", "focus must not drop to document.body after Esc");
    assert.equal(focusedTag.menu, "duomu-menu");

    // R2 P2-3: Task panel topic row Config button is 32–34px on desktop fine-pointer.
    await page.locator("#task-btn").click();
    const cfgBtn = page.locator("#task-panel .pt-row-cfg").first();
    await cfgBtn.waitFor();
    const cfgBox = await cfgBtn.boundingBox();
    assert.ok(cfgBox && cfgBox.height >= 31 && cfgBox.height <= 35, `expected desktop .pt-row-cfg height 32–34px, got ${cfgBox?.height}`);
    // Close floating panel if not pinned.
    await page.keyboard.press("Escape");

    // Assistant reply auto-recall citation pill opens popover with project config shortcut.
    const citeBtn = page.locator("#super-thread .mem-cite[data-auto-recall-entry]").first();
    await citeBtn.waitFor();
    await citeBtn.click();
    await page.locator("#mem-cite-pop:not([hidden]) [data-auto-recall-config]").waitFor();
    await page.keyboard.press("Escape");

    // Global Search: unfiltered main chat starts non-strict (keeps all projects browsable);
    // toggling strict ON isolates shop-api; Agent sessions disables strict.
    await page.locator("#super-search-btn").click();
    const searchDialog = page.locator("#super-search[open]");
    await searchDialog.waitFor();
    const strictBtn = searchDialog.locator("[data-search-strict]");
    await strictBtn.waitFor();
    assert.equal(await strictBtn.getAttribute("aria-pressed"), "false");

    // Search for "首页" (belongs to shop-web): non-strict finds it; enabling strict shop-api isolates it out!
    await searchDialog.locator("#super-search-input").fill("首页");
    await page.waitForTimeout(300);
    const allCount = await searchDialog.locator("#super-search-list .ss-item.is-chat").count();
    await strictBtn.click();
    assert.equal(await strictBtn.getAttribute("aria-pressed"), "true");
    await page.waitForTimeout(300);
    const strictCount = await searchDialog.locator("#super-search-list .ss-item.is-chat").count();
    assert.ok(allCount > strictCount, `expected fewer hits with strict on: strict=${strictCount}, all=${allCount}`);

    // Switching to Agent sessions tab disables strict toggle and ALWAYS displays visible boundary notice.
    await searchDialog.locator('[data-search-scope="all"]').click();
    assert.equal(await strictBtn.isDisabled(), true);
    const agentCov = searchDialog.locator(".search-coverage:not([hidden])");
    await agentCov.waitFor();
    assert.match(await agentCov.textContent(), /Agent 会话全文检索暂不按项目隔离|Agent session/);

    // Switch back to main chat: enabling strict MUST NOT show redundant active-strict banner in coverage.
    await searchDialog.locator('[data-search-scope="main"]').click();
    assert.equal(await strictBtn.getAttribute("aria-pressed"), "true");
    const mainCovText = await searchDialog.locator(".search-coverage").textContent();
    assert.doesNotMatch(mainCovText || "", /仅显示项目/);

    await searchDialog.locator("#super-search-input").fill("分页");
    const chatHit = searchDialog.locator("#super-search-list .ss-item.is-chat").first();
    await chatHit.waitFor();
    await chatHit.click();
    await page.keyboard.press("Enter");
    await page.waitForFunction(() => !document.getElementById("super-search")?.open);
    await page.locator("#super-thread mark.search-hit-mark").first().waitFor();
  }));

test("R1 P1 #6: Saving topic instructions keeps inherited strict_project_scope unfrozen, and explicit overrides work", () =>
  withDemo({ hash: "#/settings/scopes", width: 1440, lang: "zh" }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();

    // Select topic "订单分页与发布" which inherits strict=true from shop-api.
    await page.locator('#scopes-settings-body [data-scope-select="topic:订单分页与发布"]').click();
    const modeSel = page.locator('#scopes-settings-body select[name="strict_project_scope_mode"]');
    assert.equal(await modeSel.inputValue(), "");
    const inheritBtnTextBefore = await page.locator('#scopes-settings-body .scopes-pref-tri .pick').textContent();
    assert.match(inheritBtnTextBefore || "", /继承项目（当前：开启）/);

    // Edit instructions only and save WITHOUT touching strict selector.
    await page.locator("#scopes-settings-body textarea[name='instructions']").fill("Topic-only pagination check.");
    await page.locator("#scopes-settings-body [data-scope-save]").click();
    await page.waitForTimeout(150);

    // Switch to project shop-api, disable strict, and save.
    await page.locator('#scopes-settings-body [data-scope-select="project:shop-api"]').click();
    const projSwitch = page.locator('#scopes-settings-body input[name="strict_project_scope"]');
    assert.equal(await projSwitch.isChecked(), true);
    await projSwitch.click();
    assert.equal(await projSwitch.isChecked(), false);
    await page.locator("#scopes-settings-body [data-scope-save]").click();
    await page.waitForTimeout(150);

    // Return to topic "订单分页与发布": strict MUST still inherit (now Off), NOT frozen to On!
    await page.locator('#scopes-settings-body [data-scope-select="topic:订单分页与发布"]').click();
    assert.equal(await modeSel.inputValue(), "");
    const inheritBtnTextAfter = await page.locator('#scopes-settings-body .scopes-pref-tri .pick').textContent();
    assert.match(inheritBtnTextAfter || "", /继承项目（当前：关闭）/);

    // Explicit override ON persists even while shop-api is OFF, and reverting to "" restores inherit.
    await page.locator("#scopes-settings-body .scopes-pref-tri .pick").click();
    await page.locator('.pick-pop [role="option"]').filter({ hasText: "开启（覆盖项目）" }).click();
    assert.equal(await modeSel.inputValue(), "on");
    await page.locator("#scopes-settings-body [data-scope-save]").click();
    await page.waitForTimeout(150);
    await page.locator('#scopes-settings-body [data-scope-select="topic:订单分页与发布"]').click();
    assert.equal(await modeSel.inputValue(), "on");
    await page.locator("#scopes-settings-body .scopes-pref-tri .pick").click();
    await page.locator('.pick-pop [role="option"]').filter({ hasText: "继承项目" }).click();
    assert.equal(await modeSel.inputValue(), "");
    await page.locator("#scopes-settings-body [data-scope-save]").click();
    await page.waitForTimeout(150);
    assert.equal(await modeSel.inputValue(), "");
  }));

test("R1 P1 #7: Live i18n zh->en preserves unsaved drafts in Settings & Quick Sheet and updates open auto-recall popover in place", () =>
  withDemo({ hash: "#/settings/scopes", width: 1440, lang: "zh" }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    const textarea = page.locator("#scopes-settings-body textarea[name='instructions']");
    await textarea.fill("unsaved settings draft");
    await textarea.focus();

    // Live switch zh -> en MUST update labels without wiping unsaved textarea draft.
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForTimeout(100);
    assert.equal(await textarea.inputValue(), "unsaved settings draft");
    const labelText = await page.locator("#scopes-settings-body label[for='scope-inst-page']").textContent();
    assert.equal(labelText?.trim(), "Standing instructions");

    // Navigate to main chat (switch back to zh first), test Quick Sheet draft preservation & open recall popover in-place update.
    await page.evaluate(() => { globalThis.DuomuI18n.setLang("zh"); location.hash = "#/collie"; });
    await page.locator("#super-thread .msg").first().waitFor();

    // Quick Scope Sheet draft preservation across zh -> en.
    await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator("#scope-sheet[open]").waitFor();
    const sheetTa = page.locator("#scope-sheet textarea[name='instructions']");
    await sheetTa.fill("unsaved sheet draft");
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForTimeout(100);
    assert.equal(await sheetTa.inputValue(), "unsaved sheet draft");
    assert.equal((await page.locator("#scope-sheet-title").textContent())?.trim(), "Project & topic config");
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open);

    // Open auto-recall popover in zh, switch live to en -> popover stays OPEN and re-renders in English.
    await page.evaluate(() => globalThis.DuomuI18n.setLang("zh"));
    await page.waitForTimeout(100);
    const citeBtn = page.locator("#super-thread .mem-cite[data-auto-recall-entry]").first();
    await citeBtn.waitFor();
    await citeBtn.click();
    const pop = page.locator("#mem-cite-pop:not([hidden])");
    await pop.waitFor();
    assert.match(await pop.textContent(), /项目小档案直注|关键词/);

    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForTimeout(150);
    assert.equal(await page.evaluate(() => document.getElementById("mem-cite-pop")?.hidden), false, "auto-recall popover must stay open on live lang change");
    const enPopHead = await page.locator("#mem-cite-pop .mem-cite-pop-head").textContent();
    assert.match(enPopHead || "", /Direct project note|memory recall/i);
    assert.doesNotMatch(enPopHead || "", /[\u4e00-\u9fff]/);
  }));

test("R1 P1 #8 & P0 #3: 1440px coarse-pointer and 390px mobile meet >=44px touch targets, Agent boundary shows without prior strict, and unknown bookmarks are excluded in strict mode", () =>
  withDemo({ hash: "#/settings/scopes", width: 1440, lang: "zh", coarse: true }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    assert.equal(await page.evaluate(() => matchMedia("(pointer: coarse)").matches), true, "expected coarse pointer media match");

    // Measure every new control in Settings -> Projects & Topics on 1440px coarse pointer.
    const checkMinHeight = async (sel, minH = 44, minW = 0) => {
      const box = await page.locator(sel).first().boundingBox();
      assert.ok(box && box.height >= minH, `${sel} height ${box?.height} < ${minH}`);
      if (minW > 0) assert.ok(box.width >= minW, `${sel} width ${box?.width} < ${minW}`);
    };
    await checkMinHeight('#settings-tabs a[data-settings-tab="scopes"]', 44);
    await checkMinHeight("#scopes-settings-body .scopes-add-row input", 44);
    await checkMinHeight("#scopes-settings-body .scopes-add-row .btn", 44);
    await checkMinHeight("#scopes-settings-body .scopes-form input[type='text']", 44);
    await checkMinHeight("#scopes-settings-body [data-scope-save]", 44);
    await checkMinHeight("#scopes-settings-body [data-scope-clear]", 44);
    await checkMinHeight("#scopes-settings-body .scopes-note-acts .btn", 44);

    // Topic tri-state .pick in coarse pointer >= 44px.
    await page.locator('#scopes-settings-body [data-scope-select="topic:订单分页与发布"]').click();
    await checkMinHeight("#scopes-settings-body .scopes-pref-tri .pick", 44);

    // Go to main chat: check Quick Sheet pick/close/save & Search strict button & Agent boundary without prior strict.
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.locator("#super-thread .msg").first().waitFor();
    await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator("#scope-sheet[open]").waitFor();
    await checkMinHeight("#scope-sheet .pick", 44);
    await checkMinHeight("#scope-sheet [data-scope-save]", 44);
    await checkMinHeight("#scope-sheet .icon-btn", 44, 44);
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open);

    // Open Global Search directly with strict OFF and click Agent sessions -> boundary notice MUST be visible!
    await page.locator("#super-search-btn").click();
    const searchDialog = page.locator("#super-search[open]");
    await searchDialog.waitFor();
    await checkMinHeight("#super-search .search-strict-btn", 44);
    await searchDialog.locator('[data-search-scope="all"]').click();
    const boundaryText = await searchDialog.locator(".search-coverage:not([hidden])").textContent();
    assert.match(boundaryText || "", /Agent 会话全文检索暂不按项目隔离/);

    // P0 #3: Verify unattributed bookmark (bm-3) is excluded in strict shop-api mode,
    // while authoritative shop-api bookmark (bm-1) remains included.
    await searchDialog.locator('[data-search-scope="bookmarks"]').click();
    const strictBtn = searchDialog.locator("[data-search-strict]");
    // Strict OFF: unattributed bm-3 ("压测") is visible.
    await searchDialog.locator("#super-search-input").fill("压测");
    await page.waitForTimeout(300);
    assert.ok((await searchDialog.locator("#super-search-list .ss-item").count()) >= 1, "unattributed bookmark should appear when strict mode is off");
    // Strict ON (shop-api): unattributed bm-3 is excluded.
    await strictBtn.click();
    await page.waitForTimeout(300);
    assert.equal(await searchDialog.locator("#super-search-list .ss-item").count(), 0, "unattributed bookmark must be excluded in strict mode");
    // Strict ON (shop-api): authoritative shop-api bm-1 ("稳定排序") is included.
    await searchDialog.locator("#super-search-input").fill("稳定排序");
    await page.waitForTimeout(300);
    assert.ok((await searchDialog.locator("#super-search-list .ss-item").count()) >= 1, "authoritative shop-api bookmark must appear in strict mode");
  }));

test("EN Task Panel Bookmarks tab (R2 P1): End key & scroll+click keep Bookmarks fully visible in 390 mobile and 1440 desktop, zero Chinese residue", () =>
  withDemo({ hash: "#/collie", width: 390, lang: "en", mobile: true }, async (page) => {
    await page.locator("#task-btn").click();
    await page.locator("#task-panel:not([hidden])").waitFor();

    // Navigate from first tab to Bookmarks via End key.
    const firstTab = page.locator("#task-panel [data-task-tab]").first();
    await firstTab.focus();
    await page.keyboard.press("End");
    await page.waitForTimeout(150);

    const bmTab = page.locator("#tp-tab-bookmarks");
    assert.equal(await bmTab.getAttribute("aria-selected"), "true");

    // Verify Bookmarks tab rect fits completely inside the rail viewport without clipping.
    const geom = await page.evaluate(() => {
      const seg = document.querySelector("#task-panel .bm-tab-rail .seg");
      const btn = document.getElementById("tp-tab-bookmarks");
      const sr = seg.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      return { segRight: sr.right, btnRight: br.right, segLeft: sr.left, btnLeft: br.left, scrollLeft: seg.scrollLeft };
    });
    assert.ok(geom.btnRight <= geom.segRight + 2, `Bookmarks tab clipped on right: ${JSON.stringify(geom)}`);
    assert.ok(geom.btnLeft >= geom.segLeft - 2, `Bookmarks tab clipped on left: ${JSON.stringify(geom)}`);

    // Clicking Bookmarks again does not snap scrollLeft back to 0 when overflowed.
    const beforeScroll = geom.scrollLeft;
    await bmTab.click();
    await page.waitForTimeout(120);
    const afterScroll = await page.evaluate(() => document.querySelector("#task-panel .bm-tab-rail .seg").scrollLeft);
    if (beforeScroll > 0) {
      assert.ok(afterScroll > 0, `scrollLeft reset to 0 on click (before=${beforeScroll}, after=${afterScroll})`);
    }

    // Touch height check on mobile Topics tab Config button (>= 44px).
    await page.locator("#tp-tab-topics").click();
    const mobileCfg = page.locator("#task-panel .pt-row-cfg").first();
    await mobileCfg.waitFor();
    const mBox = await mobileCfg.boundingBox();
    assert.ok(mBox && mBox.height >= 44, `expected mobile .pt-row-cfg >= 44px, got ${mBox?.height}`);

    // Navigate to Settings -> Projects & Topics in EN and verify zero CJK residue in scoped UI & zero horizontal overflow.
    await page.locator("#task-panel [data-scope-manage-all]").click();
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    const enCheck = await page.evaluate(() => {
      const el = document.getElementById("scopes-settings-body");
      const labels = [...el.querySelectorAll(".scopes-group-head, .scopes-field-label, .scopes-pref-copy strong, .scopes-pref-copy span, .scopes-note-status, [data-scope-save], [data-scope-clear]")].map((n) => n.textContent || "");
      const hasCJK = labels.some((s) => /[\u4e00-\u9fff]/.test(s));
      return { hasCJK, overflow: document.documentElement.scrollWidth - window.innerWidth };
    });
    assert.equal(enCheck.hasCJK, false, "EN Settings -> Projects & Topics must not have CJK UI labels");
    assert.ok(enCheck.overflow <= 1, `mobile horizontal overflow: ${enCheck.overflow}`);
  }));

test("Foldable 720px viewport renders Settings -> Projects & Topics without horizontal overflow", () =>
  withDemo({ hash: "#/settings/scopes", width: 720, lang: "zh" }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    assert.ok(overflow <= 1, `720px horizontal overflow: ${overflow}`);
  }));
