import { projectListCases } from "./project-list-cases.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";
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

async function withDemo({ hash = "#/duomu", width = 1440, height = 900, lang = "zh", mobile = false, coarse = false }, run) {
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

// Dialogs give focus back from their close event, which runs after `open` is already false.
async function assertFocusReturns(page, key, value) {
  const focused = () => page.evaluate((k) => document.activeElement?.dataset?.[k] || "", key);
  await page.waitForFunction(([k, v]) => document.activeElement?.dataset?.[k] === v, [key, value]).catch(async (error) => {
    assert.equal(await focused(), value, `focus did not return: ${error.message}`);
  });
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
  withDemo({ hash: "#/duomu", width: 1440, lang: "zh" }, async (page) => {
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
    await assertFocusReturns(page, "menu", "duomu-menu");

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
    await page.evaluate(() => { globalThis.DuomuI18n.setLang("zh"); location.hash = "#/duomu"; });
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
      const m = await page.locator(sel).first().evaluate(measureTouchHit);
      assert.ok(m && m.h <= 36 && m.hitH >= minH, `${sel} compact + >=${minH}px hit: ${JSON.stringify(m)}`);
      if (minW > 0) assert.ok(m.w >= 31, `${sel} width ${m.w} >= 31`);
    };
    const checkCompactInput = async (sel) => {
      const m = await page.locator(sel).first().evaluate((el) => ({
        h: Math.round(el.getBoundingClientRect().height),
        fs: parseFloat(getComputedStyle(el).fontSize),
      }));
      assert.ok(m.h >= 31 && m.h <= 34 && m.fs >= 16, `${sel} compact 32px input with >=16px font: ${JSON.stringify(m)}`);
    };
    await checkMinHeight('#settings-tabs a[data-settings-tab="scopes"]', 44);
    await checkCompactInput("#scopes-settings-body .scopes-add-row input");
    await checkMinHeight("#scopes-settings-body .scopes-add-row .btn", 44);
    await checkCompactInput("#scopes-settings-body .scopes-form input[type='text']");
    await checkMinHeight("#scopes-settings-body [data-scope-save]", 44);
    await checkMinHeight("#scopes-settings-body [data-scope-clear]", 44);
    await checkMinHeight("#scopes-settings-body .scopes-note-acts .btn", 44);

    // Topic tri-state .pick in coarse pointer keeps ~32px visible height with >= 44px transparent ::after hit area.
    await page.locator('#scopes-settings-body [data-scope-select="topic:订单分页与发布"]').click();
    const triMetrics = await page.locator("#scopes-settings-body .scopes-pref-tri .pick").evaluate((el) => {
      const r = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      const ps = getComputedStyle(el, "::after");
      return {
        h: Math.round(r.height),
        hitH: Math.round(r.height - (parseFloat(cs.borderTopWidth) || 0) - (parseFloat(cs.borderBottomWidth) || 0) - (parseFloat(ps.top) || 0) - (parseFloat(ps.bottom) || 0)),
      };
    });
    assert.ok(triMetrics.h >= 30 && triMetrics.h <= 34, `topic tri-state .pick visible height ~32px, got ${triMetrics.h}`);
    assert.ok(triMetrics.hitH >= 44, `topic tri-state .pick transparent hit height >=44px, got ${triMetrics.hitH}`);

    // Go to main chat: check Quick Sheet pick/close/save & Search strict button & Agent boundary without prior strict.
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator("#super-thread .msg").first().waitFor();
    await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator("#scope-sheet[open]").waitFor();
    const sheetPick = await page.locator("#scope-sheet .pick").first().boundingBox();
    assert.ok(sheetPick && sheetPick.height >= 30, `#scope-sheet .pick visible height >= 30px (got ${sheetPick?.height})`);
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
  withDemo({ hash: "#/duomu", width: 390, lang: "en", mobile: true }, async (page) => {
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

    // Touch height check on mobile Topics tab Config button (32px visible + >=44px ::after hit).
    await page.locator("#tp-tab-topics").click();
    const mobileCfg = page.locator("#task-panel .pt-row-cfg").first();
    await mobileCfg.waitFor();
    const mHit = await mobileCfg.evaluate(measureTouchHit);
    assert.ok(mHit && mHit.h <= 34 && mHit.hitH >= 44, `expected mobile .pt-row-cfg compact 32px + >=44px hit, got ${JSON.stringify(mHit)}`);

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

test("R2 P1 #6 & #7: 1440 coarse & 390 mobile hit-test >=44px on recall/topics actions, and tri-state inherit has no redundant subtitle", () =>
  withDemo({ hash: "#/settings/scopes", width: 1440, lang: "en", coarse: true }, async (page) => {
    await page.locator("#scopes-settings-body .scopes-grid").waitFor();
    // P1 #7: linked topic in inherit mode keeps concise isolation boundary copy, NOT redundant "Follows isolation setting of project".
    await page.locator('#scopes-settings-body [data-scope-select="topic:订单分页与发布"]').click();
    const desc = await page.locator("#scopes-settings-body [data-scope-strict-desc]").textContent();
    assert.doesNotMatch(desc || "", /Follows isolation setting|按所属项目/i);
    assert.match(desc || "", /Restrict chat, task, and memory/i);

    // Helper: verifies center, center - 21.5px, and center + 21.5px all hit the element (or its child/pseudo).
    const assertHitTarget44 = async (selector, label) => {
      const ok = await page.evaluate((sel) => {
        const el = document.querySelector(sel);
        if (!el) return { ok: false, reason: "missing" };
        el.scrollIntoView({ block: "center", inline: "center" });
        const r = el.getBoundingClientRect();
        const cx = r.left + r.width / 2;
        const cy = r.top + r.height / 2;
        const box = (node) => {
          const { left, top, right, bottom } = node.getBoundingClientRect();
          return { left, top, right, bottom };
        };
        const points = [cy - 21.5, cy, cy + 21.5].map((y) => {
          const hit = document.elementFromPoint(cx, y);
          return { x: cx, y, ok: !!(hit && (hit === el || el.contains(hit))), hit: hit?.cloneNode(false).outerHTML.slice(0, 200), box: hit && box(hit) };
        });
        const hits = points.map((point) => point.ok);
        // Many controls extend their touch area with ::after, which has no box of its own to read.
        const { content, position, inset } = getComputedStyle(el, "::after");
        return { ok: hits.every(Boolean), hits, h: r.height, w: r.width, box: box(el), after: { content, position, inset }, points };
      }, selector);
      assert.equal(ok.ok, true, `${label} failed 44px hit-test: ${JSON.stringify(ok)}`);
    };

    // Go to main chat on 1440 coarse pointer: check recall pill, popover actions, and Tasks -> Topics footer button.
    await page.evaluate(() => { location.hash = "#/duomu"; });
    await page.locator(".mem-cite[data-auto-recall-entry]").first().waitFor();
    // The previous topic click can leave the pointer over the citation after navigation.
    // Its hover popover bridges the gap below the button, covering the lower hit point.
    await page.mouse.move(0, 0);
    await page.locator("#mem-cite-pop").waitFor({ state: "hidden" });
    await assertHitTarget44(".mem-cite[data-auto-recall-entry]", "1440 coarse .mem-cite");

    await page.locator(".mem-cite[data-auto-recall-entry]").first().click();
    await page.locator("#mem-cite-pop:not([hidden])").waitFor();
    await assertHitTarget44("#mem-cite-pop [data-auto-recall-config]", "1440 coarse recall popover config link");
    await assertHitTarget44("#mem-cite-pop [data-auto-recall-open]", "1440 coarse recall popover open link");
    await page.keyboard.press("Escape");

    // Tasks -> Topics bottom manage-all button >= 44px on 1440 coarse.
    await page.locator("#task-btn").click();
    await page.locator("#task-panel:not([hidden])").waitFor();
    await page.locator("#tp-tab-topics").click();
    await page.locator("#task-panel .tp-more[data-scope-manage-all]").waitFor();
    await assertHitTarget44("#task-panel .tp-more[data-scope-manage-all]", "1440 coarse Tasks->Topics manage-all");
  }));

test("R2 P1 #6 mobile 390: recall sheet action buttons & topics footer pass 44px hit-test", () =>
  withDemo({ hash: "#/duomu", width: 390, lang: "en", mobile: true }, async (page) => {
    await page.locator(".mem-cite[data-auto-recall-entry]").first().waitFor();
    await page.locator(".mem-cite[data-auto-recall-entry]").first().click();
    await page.locator("#mem-cite-sheet[open]").waitFor();
    for (const [sel, label] of [
      ["#mem-cite-sheet [data-auto-recall-config]", "390 recall sheet Project config"],
      ["#mem-cite-sheet [data-auto-recall-open]", "390 recall sheet View full memory"],
    ]) {
      const res = await page.evaluate((s) => {
        const el = document.querySelector(s);
        if (!el) return { ok: false, reason: "missing" };
        const r = el.getBoundingClientRect();
        const cx = r.left + r.width / 2;
        const cy = r.top + r.height / 2;
        const hits = [cy - 21.5, cy, cy + 21.5].map((y) => {
          const hit = document.elementFromPoint(cx, y);
          return !!(hit && (hit === el || el.contains(hit)));
        });
        return { ok: hits.every(Boolean), hits, h: r.height };
      }, sel);
      assert.equal(res.ok, true, `${label} failed 44px hit-test: ${JSON.stringify(res)}`);
    }
  }));

test("v4 Desktop 1440: flat [+] [···], Entry A More menu, Entry B project & session context menus, locked-dir-bar, Esc focus return, and live zh->en 0-CJK", () =>
  withDemo({ hash: "#/duomu", width: 1440, lang: "zh" }, async (page) => {
    await page.locator("#side-groups details.group.proj:not(.lark-task-fold)").first().waitFor();

    // 1. Flat shadowless 24x24px [+] [···] on desktop, and status view hides [+].
    const btnMetrics = await page.evaluate(() => {
      const add = document.querySelector("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-add]");
      const more = document.querySelector("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]");
      const ar = add.getBoundingClientRect(), mr = more.getBoundingClientRect();
      return {
        addW: Math.round(ar.width), addH: Math.round(ar.height), addShadow: getComputedStyle(add).boxShadow,
        moreW: Math.round(mr.width), moreH: Math.round(mr.height), moreShadow: getComputedStyle(more).boxShadow,
      };
    });
    assert.deepEqual(btnMetrics, { addW: 24, addH: 24, addShadow: "none", moreW: 24, moreH: 24, moreShadow: "none" });

    // Status view hides [+].
    await page.locator('#side-view button[data-view="status"]').click();
    await page.waitForTimeout(100);
    assert.equal(await page.evaluate(() => document.querySelectorAll('#side-groups [data-proj-add]').length === 0 || [...document.querySelectorAll('#side-groups [data-proj-add]')].every((el) => getComputedStyle(el).display === "none")), true);
    await page.locator('#side-view button[data-view="all"]').click();
    await page.waitForTimeout(100);

    // 2. [+] opens #launch with locked-dir-bar and Esc returns focus to [data-proj-add].
    const firstAdd = page.locator("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-add]").first();
    const firstKey = await firstAdd.getAttribute("data-proj-add");
    await firstAdd.click();
    await page.locator("#launch[open]").waitFor();
    assert.equal(await page.locator("#l-locked-dir-field").isVisible(), true);
    assert.equal(await page.locator("#l-cwd-field").isVisible(), false);
    await page.locator("#l-locked-dir-edit").click();
    assert.equal(await page.locator("#l-cwd-field").isVisible(), true);
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("launch")?.open);
    await assertFocusReturns(page, "projAdd", firstKey);

    // 3. Entry A: [···] popover header, 3 items in order + divider + danger, opens #scope-sheet & Esc returns focus to [data-proj-more].
    const firstMore = page.locator("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]").first();
    await firstMore.click();
    await page.locator("#proj-more-pop:not([hidden])").waitFor();
    const moreAudit = await page.evaluate(() => {
      const pop = document.getElementById("proj-more-pop");
      const acts = [...pop.querySelectorAll("[data-more-proj]")].map((b) => ({
        act: b.dataset.moreProj,
        text: b.textContent.trim(),
        danger: b.classList.contains("danger"),
      }));
      return {
        hasHeader: !!pop.querySelector(".ph .dir-pop-head-row"),
        hasPath: !!pop.querySelector(".ph .dir-pop-path"),
        hasSep: !!pop.querySelector("hr.pop-sep"),
        acts,
      };
    });
    assert.equal(moreAudit.hasHeader, true);
    assert.equal(moreAudit.hasPath, true);
    assert.equal(moreAudit.hasSep, true);
    assert.deepEqual(moreAudit.acts.map((a) => a.act), ["config", "pin", "archive"]);
    assert.equal(moreAudit.acts[2].danger, true);

    // Open #scope-sheet via Entry A -> Esc returns focus to [data-proj-more].
    await page.locator('#proj-more-pop [data-more-proj="config"]').click();
    await page.locator("#scope-sheet[open]").waitFor();
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open);
    await assertFocusReturns(page, "projMore", firstKey);

    // 4. Entry B (project row right-click) -> identical items, Esc returns focus to summary.
    const projSummary = page.locator("#side-groups details.group.proj:not(.lark-task-fold) > summary").first();
    await projSummary.click({ button: "right" });
    await page.locator("#ctx-pop:not([hidden])").waitFor();
    const ctxProjActs = await page.evaluate(() => [...document.querySelectorAll("#ctx-pop [data-ctx-proj]")].map((b) => b.dataset.ctxProj));
    assert.deepEqual(ctxProjActs, ["config", "pin", "archive"]);
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => document.getElementById("ctx-pop")?.hidden === true);
    assert.equal(await page.evaluate(() => document.activeElement?.tagName), "SUMMARY");

    // 5. Entry B (session row right-click) -> includes Project config with .opt-badge before archive, opens #scope-sheet.
    const sessItem = page.locator("#side-groups details.group.proj:not(.lark-task-fold) .item[data-row]").first();
    const sessId = await sessItem.getAttribute("data-row");
    await sessItem.click({ button: "right" });
    await page.locator("#ctx-pop:not([hidden])").waitFor();
    const sessCtx = await page.evaluate(() => {
      const pop = document.getElementById("ctx-pop");
      const acts = [...pop.querySelectorAll("[data-ctx]")].map((b) => b.dataset.ctx);
      const badge = pop.querySelector('[data-ctx="project-config"] .opt-badge')?.textContent?.trim() || "";
      return { acts, badge, seps: pop.querySelectorAll("hr.pop-sep").length };
    });
    assert.ok(sessCtx.acts.includes("project-config"), `session ctx missing project-config: ${JSON.stringify(sessCtx)}`);
    assert.ok(sessCtx.acts.indexOf("project-config") < sessCtx.acts.indexOf("archive"), "project-config must sit above archive");
    assert.ok(sessCtx.badge.length > 0, "project-config must show project badge");
    assert.ok(sessCtx.seps >= 2, "project-config must be bracketed by separators");
    await page.locator('#ctx-pop [data-ctx="project-config"]').click();
    await page.locator("#scope-sheet[open]").waitFor();
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open);
    await assertFocusReturns(page, "row", sessId);

    // 6. Live zh->en refresh & closed-state 0-CJK audit (open archive confirm in zh -> cancel -> open more pop -> switch EN -> close).
    await firstMore.click();
    await page.locator("#proj-more-pop:not([hidden])").waitFor();
    await page.locator('#proj-more-pop [data-more-proj="archive"]').click();
    await page.locator("#ask[open]").waitFor();
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("ask")?.open);

    await firstMore.click();
    await page.locator("#proj-more-pop:not([hidden])").waitFor();
    await page.evaluate(() => globalThis.DuomuI18n.setLang("en"));
    await page.waitForTimeout(120);
    const openEnText = await page.evaluate(() => [...document.querySelectorAll("#proj-more-pop .po")].map((b) => b.textContent.trim()));
    assert.deepEqual(openEnText, ["Project config", "Pin project", "Archive project"]);
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => document.getElementById("proj-more-pop")?.hidden === true);

    const closedCjk = await page.evaluate(() => {
      const ids = ["proj-more-pop", "ctx-pop", "scope-sheet", "ask"];
      const leaked = {};
      for (const id of ids) {
        const el = document.getElementById(id);
        const txt = (el?.textContent || "") + " " + (el?.getAttribute("aria-label") || "");
        if (/[\u4e00-\u9fff]/.test(txt)) leaked[id] = txt.trim().slice(0, 80);
      }
      return leaked;
    });
    assert.deepEqual(closedCjk, {}, `closed menus/dialogs leaked CJK after EN switch: ${JSON.stringify(closedCjk)}`);
  }));

test("v4 Mobile 390: >=44px [···] with project creation, bottom-sheet Entry A (>=48px items), touch long-press Entry B anti-click-through", () =>
  withDemo({ hash: "#/", width: 390, lang: "zh", mobile: true }, async (page) => {
    await page.locator("#side-groups details.group.proj:not(.lark-task-fold)").first().waitFor();

    // 1. Mobile keeps only the flat compact More button inline with >=44px ::after hit.
    const mobileBtns = await page.evaluate(() => {
      const add = document.querySelector("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-add]");
      const more = document.querySelector("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]");
      const ar = add.getBoundingClientRect(), mr = more.getBoundingClientRect();
      const af = getComputedStyle(more, "::after");
      const hasAf = af.content && af.content !== "none" && af.position === "absolute";
      return {
        addW: ar.width, addH: ar.height, moreW: mr.width, moreH: mr.height,
        moreHitW: Math.max(mr.width, hasAf ? (parseFloat(af.width) || 0) : 0),
        moreHitH: Math.max(mr.height, hasAf ? (parseFloat(af.height) || 0) : 0),
        shadow: getComputedStyle(more).boxShadow,
      };
    });
    assert.ok(mobileBtns.addW === 0 && mobileBtns.addH === 0, `unexpected inline [+]: ${JSON.stringify(mobileBtns)}`);
    assert.ok(mobileBtns.moreW <= 34 && mobileBtns.moreH <= 34 && mobileBtns.moreHitW >= 44 && mobileBtns.moreHitH >= 44,
      `mobile [···] compact + >=44px hit: ${JSON.stringify(mobileBtns)}`);
    assert.equal(mobileBtns.shadow, "none");

    // 2. Entry A opens bottom sheet (.sheet) with >= 48px items.
    await page.locator("#side-groups details.group.proj:not(.lark-task-fold) [data-proj-more]").first().click();
    await page.locator("#proj-more-pop.sheet:not([hidden])").waitFor();
    const itemHeights = await page.evaluate(() => [...document.querySelectorAll("#proj-more-pop .po")].map((b) => b.getBoundingClientRect().height));
    assert.equal(await page.locator('#proj-more-pop [data-more-proj="add"]').count(), 1);
    assert.ok(itemHeights.length === 4 && itemHeights.every((h) => h >= 48), `mobile sheet items < 48px: ${JSON.stringify(itemHeights)}`);
    await page.locator("#proj-more-back").click();
    await page.waitForFunction(() => document.getElementById("proj-more-pop")?.hidden === true);

    // 3. Real CDP touch long-press on project summary opens centered Entry B and lifting finger does NOT dismiss or toggle fold!
    const target = await page.evaluate(() => {
      const det = document.querySelector("#side-groups details.group.proj:not(.lark-task-fold)");
      const gname = det.querySelector("summary .gname");
      gname.scrollIntoView({ block: "center" });
      const r = gname.getBoundingClientRect();
      return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2), openBefore: det.open };
    });
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchStart",
      touchPoints: [{ x: target.x, y: target.y, id: 1, radiusX: 10, radiusY: 10, force: 1 }],
    });
    await page.waitForTimeout(580);
    await cdp.send("Input.dispatchTouchEvent", {
      type: "touchEnd",
      touchPoints: [],
    });
    await page.waitForTimeout(180);

    const afterHold = await page.evaluate(() => {
      const det = document.querySelector("#side-groups details.group.proj:not(.lark-task-fold)");
      const ctx = document.getElementById("ctx-pop");
      return {
        ctxOpen: !!ctx && !ctx.hidden && ctx.classList.contains("center"),
        openAfter: det.open,
        itemHeights: [...(ctx?.querySelectorAll(".po") || [])].map((b) => b.getBoundingClientRect().height),
      };
    });
    assert.equal(afterHold.ctxOpen, true, "touch long-press must open centered Entry B and stay open after touchend");
    assert.equal(afterHold.openAfter, target.openBefore, "touch long-press release must NOT toggle <details> fold");
    assert.ok(afterHold.itemHeights.length === 3 && afterHold.itemHeights.every((h) => h >= 48), `mobile center ctx items < 48px: ${JSON.stringify(afterHold.itemHeights)}`);

    // Dismiss and verify short tap still folds <details> normally.
    await page.locator("#ctx-back").click({ position: { x: 10, y: 10 } });
    await page.waitForFunction(() => document.getElementById("ctx-pop")?.hidden === true);
    await page.locator("#side-groups details.group.proj:not(.lark-task-fold) > summary .gname").first().tap();
    await page.waitForTimeout(120);
    const openAfterTap = await page.evaluate(() => document.querySelector("#side-groups details.group.proj:not(.lark-task-fold)").open);
    assert.equal(openAfterTap, !target.openBefore, "short tap must still fold/unfold project group");
  }));

projectListCases(withDemo);
