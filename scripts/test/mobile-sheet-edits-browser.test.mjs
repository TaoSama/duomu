// The second half of the mobile bottom-panel gate, in its own file so that CI can
// run the halves on different runners: which drags close a panel, and which leave
// it open to protect edits. The wiring and every panel's real entry are in
// mobile-sheet-swipe-close-browser.test.mjs.
import assert from "node:assert/strict";
import fs from "node:fs";
import { test } from "node:test";
import { openDemo, staysAfterUndo, swipeDialogDown, touchSwipe, waitSettle } from "./mobile-sheet-harness.mjs";

test("Scroll-first vs top-pull, non-misfire exclusions, submitting/dirty guard, reduced-motion, and desktop invariance", async (t) => {
  const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?ha=update&clean#/");
  await page.evaluate(() => {
    const dlg = document.createElement("dialog");
    dlg.id = "swipe-behavior-sheet";
    dlg.className = "sheet";
    dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="sheet-head"><h3>Behavior Sheet</h3></header>
      <div class="sheet-body" id="sb-body" style="max-height:360px;overflow-y:auto;padding:12px;">
        <div id="sb-top-content" style="padding:18px 0;">Top scrollable body content</div>
        <div id="sb-hscroll" style="overflow-x:auto;white-space:nowrap;padding:8px 0;">
          <span style="display:inline-block;width:700px;">Horizontal swipe track item 1 — item 2 — item 3</span>
        </div>
        <input id="sb-input" type="text" value="selectable text here" style="width:100%;margin:8px 0;">
        <input id="sb-range" type="range" min="0" max="100" value="50" style="width:100%;margin:8px 0;">
        <div id="sb-drag" draggable="true" style="padding:12px;border:1px solid var(--line);margin:8px 0;">Reorderable item</div>
        <div style="height:600px;padding-top:20px;">Tall scrollable body content</div>
      </div>`;
    document.body.append(dlg);
    dlg.showModal();
  });
  await page.waitForTimeout(160);

  // Horizontal swipe, text input, range slider, drag-to-reorder do NOT misfire
  const hbox = await page.locator("#sb-hscroll").boundingBox();
  await touchSwipe(page, cdp, { fromX: hbox.x + 240, toX: hbox.x + 40, fromY: hbox.y + 12, toY: hbox.y + 28, steps: 8, pause: 14 });
  await page.waitForTimeout(240);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "horizontal swipe must not dismiss");

  const ibox = await page.locator("#sb-input").boundingBox();
  await touchSwipe(page, cdp, { x: ibox.x + 60, fromY: ibox.y + ibox.height / 2, toY: ibox.y + 200, steps: 8, pause: 14 });
  await page.waitForTimeout(240);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "input drag must not dismiss");

  const rbox = await page.locator("#sb-range").boundingBox();
  await touchSwipe(page, cdp, { x: rbox.x + rbox.width / 2, fromY: rbox.y + rbox.height / 2, toY: rbox.y + 200, steps: 8, pause: 14 });
  await page.waitForTimeout(240);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "range slider must not dismiss");

  const dbox = await page.locator("#sb-drag").boundingBox();
  await touchSwipe(page, cdp, { x: dbox.x + 60, fromY: dbox.y + dbox.height / 2, toY: dbox.y + 220, steps: 8, pause: 14 });
  await page.waitForTimeout(240);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "drag-to-reorder must not dismiss");

  // Scroll-first when scrollTop > 0; handle still closes; top-of-body closes when scrollTop === 0
  await page.evaluate(() => { document.getElementById("sb-body").scrollTop = 180; });
  const bbox = await page.locator("#sb-body").boundingBox();
  await touchSwipe(page, cdp, { x: bbox.x + 180, fromY: bbox.y + 150, toY: bbox.y + 320, steps: 10, pause: 14 });
  await page.waitForTimeout(240);
  assert.equal(await page.evaluate(() => document.getElementById("swipe-behavior-sheet").open), true, "scrolled body pull must scroll, not dismiss");

  await page.evaluate(() => { document.getElementById("sb-body").scrollTop = 180; });
  const sbox = await page.locator("#swipe-behavior-sheet").boundingBox();
  await touchSwipe(page, cdp, { x: sbox.x + sbox.width / 2, fromY: sbox.y + 16, toY: sbox.y + 210, steps: 8, pause: 14 });
  await page.waitForFunction(() => !document.getElementById("swipe-behavior-sheet").open, { timeout: 3000 });

  await page.evaluate(() => {
    document.getElementById("swipe-behavior-sheet").showModal();
    document.getElementById("sb-body").scrollTop = 0;
  });
  await page.waitForTimeout(100);
  const contentBox = await page.locator("#sb-top-content").boundingBox();
  await touchSwipe(page, cdp, { x: contentBox.x + 180, fromY: contentBox.y + 16, toY: Math.min(820, contentBox.y + 220), steps: 8, pause: 14 });
  await page.waitForFunction(() => !document.getElementById("swipe-behavior-sheet").open, { timeout: 3000 });

  // Submitting guard (aria-busy="true") must spring back even without a custom cancel listener
  await page.evaluate(() => {
    const dlg = document.createElement("dialog");
    dlg.id = "busy-sheet";
    dlg.className = "sheet";
    dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="sheet-head"><h3>Submitting</h3></header>
      <div class="sheet-body" style="padding:16px"><button type="submit" aria-busy="true" disabled>保存中</button></div>`;
    document.body.append(dlg);
    dlg.showModal();
  });
  await page.waitForTimeout(100);
  const busyBox = await page.locator("#busy-sheet").boundingBox();
  await touchSwipe(page, cdp, { x: busyBox.x + busyBox.width / 2, fromY: busyBox.y + 16, toY: busyBox.y + 210, steps: 8, pause: 14 });
  await page.waitForTimeout(280);
  assert.equal(await page.evaluate(() => document.getElementById("busy-sheet").open), true, "submitting dialog must stay open on swipe");
  await page.evaluate(() => document.getElementById("busy-sheet").close());

  // prefers-reduced-motion: reduce -> direct close without animation
  const rm = await openDemo(t, { width: 390, height: 844, reducedMotion: "reduce" }, "?ha=update&clean#/");
  await rm.page.locator("#nav-devices").tap();
  await rm.page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const rmBox = await rm.page.locator("#ha-pop").boundingBox();
  await touchSwipe(rm.page, rm.cdp, { x: rmBox.x + rmBox.width / 2, fromY: rmBox.y + 16, toY: rmBox.y + 200, steps: 6, pause: 12 });
  await rm.page.waitForFunction(() => !document.getElementById("ha-pop").open, { timeout: 600 });

  // Desktop 1440 #ha-pop geometry & buttons invariant
  const desk = await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "?ha=update&clean#/collie");
  await desk.page.locator("#nav-devices").click();
  await desk.page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
  const deskMetrics = await desk.page.evaluate(() => {
    const pop = document.getElementById("ha-pop");
    const box = pop.getBoundingClientRect();
    const btns = [...pop.querySelectorAll("button.btn")].map((b) => Math.round(b.getBoundingClientRect().height));
    return {
      isModal: pop.matches(":modal"),
      width: Math.round(box.width),
      left: Math.round(box.left),
      handleHidden: getComputedStyle(pop.querySelector(".sheet-handle")).display === "none",
      headHidden: getComputedStyle(pop.querySelector(".ha-pop-mobile-head")).display === "none",
      btns,
    };
  });
  assert.equal(deskMetrics.isModal, false, "desktop #ha-pop stays non-modal");
  assert.ok(deskMetrics.width >= 300 && deskMetrics.width <= 340, `desktop #ha-pop width ~324px, got ${deskMetrics.width}`);
  assert.ok(deskMetrics.left <= 20, `desktop #ha-pop anchored bottom-left, got ${deskMetrics.left}`);
  assert.equal(deskMetrics.handleHidden, true, "desktop #ha-pop hides mobile handle");
  assert.equal(deskMetrics.headHidden, true, "desktop #ha-pop hides mobile head");
  assert.ok(deskMetrics.btns.every((h) => h >= 30 && h <= 32), `desktop #ha-pop buttons 30-32px, got ${deskMetrics.btns}`);
});

test("R3 P1+P2: button-mutated edits, non-submit save buttons, draft-keeping sheets & dismissDialog export", async (t) => {
  // 0. Source export contract for fix/mobile-back-dismiss
  const mobileSheetSrc = fs.readFileSync(new URL("../../web/app-mobile-sheet.js", import.meta.url), "utf8");
  assert.match(mobileSheetSrc, /get\s+dismissDialog\s*\(\)/, "web/app-mobile-sheet.js must yield dismissDialog on shared");
  assert.match(mobileSheetSrc, /get\s+sheetKeepsEdits\s*\(\)/, "web/app-mobile-sheet.js must yield sheetKeepsEdits on shared");
  assert.match(mobileSheetSrc, /get\s+hasUnsavedSheetEdits\s*\(\)/, "web/app-mobile-sheet.js must yield hasUnsavedSheetEdits on shared");


  // 1. R3 P1-A: #bm-edit-sheet real .tap() on tag chip -> springs back, also after tapping it again
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/collie");
    await page.locator("#task-btn").tap();
    await page.locator("#task-panel:not([hidden])").waitFor({ state: "visible" });
    await page.locator("#task-panel [data-tp-tab='bookmarks'], #task-panel button").filter({ hasText: /书签|Bookmarks/ }).first().tap();
    await page.locator("#task-panel [data-bm-more]").first().tap();
    await page.locator("button[data-row-pop='edit']").first().tap();
    await page.locator("#bm-edit-sheet[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(160);

    const origTags = await page.locator("#bm-ed-tags").inputValue();
    const unselectedChip = page.locator('#bm-edit-sheet [data-pick-tag][aria-pressed="false"]').first();
    await unselectedChip.waitFor({ state: "visible" });
    const pickedTag = await unselectedChip.getAttribute("data-pick-tag");
    await unselectedChip.tap();
    const changedTags = await page.locator("#bm-ed-tags").inputValue();
    assert.notEqual(changedTags, origTags, "tapping bookmark tag chip must change #bm-ed-tags value");

    // Swipe down immediately after real .tap() -> MUST spring back and keep the newly picked tag!
    await swipeDialogDown(page, cdp, "#bm-edit-sheet[open]");
    await waitSettle(page, "#bm-edit-sheet");
    assert.equal(await page.evaluate(() => document.getElementById("bm-edit-sheet")?.open), true,
      "R3 P1: #bm-edit-sheet after tapping tag chip must spring back on swipe-down");
    assert.equal(await page.locator("#bm-ed-tags").inputValue(), changedTags,
      "R3 P1: #bm-edit-sheet must preserve tag chip edit after spring-back");

    // Tap the same tag chip again: still counts as edited
    await page.locator(`#bm-edit-sheet [data-pick-tag="${pickedTag}"]`).tap();
    assert.equal(await page.locator("#bm-ed-tags").inputValue(), origTags, "tapping tag chip again reverts #bm-ed-tags");
    await swipeDialogDown(page, cdp, "#bm-edit-sheet[open]");
    await staysAfterUndo(page, "#bm-edit-sheet");
  }

  // 2. R3 P1-B: #launch real .tap() on directory item -> springs back, also after #dir-up
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/");
    await page.locator("#new-btn").tap();
    await page.locator("#launch[open]").waitFor({ state: "visible" });
    const firstDir = page.locator("#dirs li[data-d]").first();
    await firstDir.waitFor({ state: "visible" });
    await page.waitForTimeout(160);

    const origCwd = await page.locator("#l-cwd").inputValue();
    await firstDir.tap();
    const changedCwd = await page.locator("#l-cwd").inputValue();
    assert.notEqual(changedCwd, origCwd, "tapping #dirs item must change #l-cwd");

    // Swipe down -> MUST spring back and keep the selected directory!
    await swipeDialogDown(page, cdp, "#launch[open]");
    await waitSettle(page, "#launch");
    assert.equal(await page.evaluate(() => document.getElementById("launch")?.open), true,
      "R3 P1: #launch after tapping directory must spring back on swipe-down");
    assert.equal(await page.locator("#l-cwd").inputValue(), changedCwd,
      "R3 P1: #launch must preserve directory selection after spring-back");

    // Tap #dir-up to return to original cwd: still counts as edited
    await page.locator("#dir-up").tap();
    assert.equal(await page.locator("#l-cwd").inputValue(), origCwd, "#dir-up reverts #l-cwd back to initial");
    await swipeDialogDown(page, cdp, "#launch[open]");
    await staysAfterUndo(page, "#launch");
  }

  // 3. R3 P1-C: Prompt button editor (dialog.pb-editor-sheet, non-submit save button + innerHTML re-render)
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/auto/hooks/ext/prompt-buttons");
    const editBtn = page.locator("[data-pb-edit]").first();
    await editBtn.waitFor({ state: "visible" });
    // 3a. Untouched -> closes
    await editBtn.tap();
    await page.locator("dialog.pb-editor-sheet[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(180);
    await swipeDialogDown(page, cdp, "dialog.pb-editor-sheet[open]");
    await page.waitForFunction(() => !document.querySelector("dialog.pb-editor-sheet[open]"), { timeout: 3000 });

    // 3b. Typed text in #pb-ed-label -> springs back, also after putting it back
    await editBtn.tap();
    await page.locator("dialog.pb-editor-sheet[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(160);
    const labelInput = page.locator("#pb-ed-label");
    const origLabel = await labelInput.inputValue();
    await labelInput.fill(origLabel + " X");
    await swipeDialogDown(page, cdp, "dialog.pb-editor-sheet[open]");
    await waitSettle(page, "dialog.pb-editor-sheet");
    assert.equal(await page.evaluate(() => Boolean(document.querySelector("dialog.pb-editor-sheet[open]"))), true,
      "R3 P1: pb-editor-sheet with typed label must spring back on swipe-down");
    assert.equal(await labelInput.inputValue(), origLabel + " X");

    await labelInput.fill(origLabel);
    await swipeDialogDown(page, cdp, "dialog.pb-editor-sheet[open]");
    await staysAfterUndo(page, "dialog.pb-editor-sheet");

    // 3c. Tapping a different mode button (re-renders editorDlg.innerHTML!) -> springs back, also in the original mode
    await editBtn.tap();
    await page.locator("dialog.pb-editor-sheet[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(160);
    const origMode = await page.locator("dialog.pb-editor-sheet [data-pb-ed-mode].on").getAttribute("data-pb-ed-mode");
    const altModeBtn = page.locator(`dialog.pb-editor-sheet [data-pb-ed-mode]:not(.on):not([disabled])`).first();
    await altModeBtn.tap();
    await swipeDialogDown(page, cdp, "dialog.pb-editor-sheet[open]");
    await waitSettle(page, "dialog.pb-editor-sheet");
    assert.equal(await page.evaluate(() => Boolean(document.querySelector("dialog.pb-editor-sheet[open]"))), true,
      "R3 P1: pb-editor-sheet after mode toggle (full innerHTML re-render) must spring back");
    await page.locator(`dialog.pb-editor-sheet [data-pb-ed-mode="${origMode}"]`).tap();
    await swipeDialogDown(page, cdp, "dialog.pb-editor-sheet[open]");
    await staysAfterUndo(page, "dialog.pb-editor-sheet");
  }

  // 4. R3 P1-D: #wb-edit segmented button toggle, #prompt-library list->editor, #scope-sheet, #github-settings & uncertain fallback
  {
    // 4a. #wb-edit [data-seg="share"] toggle -> springs back, also after undoing
    const wb = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/wb/_/modules");
    await wb.page.locator("#wb-acts [data-wb-add-module]").first().tap();
    await wb.page.locator("#wb-edit[open]").waitFor({ state: "visible" });
    await wb.page.waitForTimeout(160);
    await wb.page.locator('#wb-edit [data-seg="share"] button[data-v="read"]').tap();
    await swipeDialogDown(wb.page, wb.cdp, "#wb-edit[open]");
    await waitSettle(wb.page, "#wb-edit");
    assert.equal(await wb.page.evaluate(() => document.getElementById("wb-edit")?.open), true,
      "#wb-edit after tapping share segmented button must spring back");
    await wb.page.locator('#wb-edit [data-seg="share"] button[data-v="off"]').tap();
    await swipeDialogDown(wb.page, wb.cdp, "#wb-edit[open]");
    await staysAfterUndo(wb.page, "#wb-edit");

    // 4b. #prompt-library (list -> editor): untouched closes, typed springs back, also after clearing
    const pl = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/collie");
    await pl.page.locator("#super-composer .attach").tap();
    const promptMenuBtn = pl.page.locator("[data-act='prompts'], button").filter({ hasText: /常用提示词|Prompt/ }).first();
    await promptMenuBtn.waitFor({ state: "visible" });
    await promptMenuBtn.tap();
    await pl.page.locator("#prompt-library[open]").waitFor({ state: "visible" });
    await pl.page.locator('#prompt-library [data-action="new"]').waitFor({ state: "visible" });
    await pl.page.locator('#prompt-library [data-action="new"]').tap();
    await pl.page.locator("#prompt-text").waitFor({ state: "visible" });
    await pl.page.waitForTimeout(140);
    // Untouched new-template editor closes
    await swipeDialogDown(pl.page, pl.cdp, "#prompt-library[open]");
    await pl.page.waitForFunction(() => !document.getElementById("prompt-library").open, { timeout: 3000 });

    // Reopen, enter editor, type -> springs back, also after clearing
    await pl.page.locator("#super-composer .attach").tap();
    await promptMenuBtn.tap();
    await pl.page.locator("#prompt-library[open]").waitFor({ state: "visible" });
    await pl.page.locator('#prompt-library [data-action="new"]').tap();
    await pl.page.locator("#prompt-text").waitFor({ state: "visible" });
    await pl.page.locator("#prompt-text").fill("Review this PR carefully");
    await swipeDialogDown(pl.page, pl.cdp, "#prompt-library[open]");
    await waitSettle(pl.page, "#prompt-library");
    assert.equal(await pl.page.evaluate(() => document.getElementById("prompt-library")?.open), true,
      "#prompt-library editor with typed text must spring back");
    await pl.page.locator("#prompt-text").fill("");
    await swipeDialogDown(pl.page, pl.cdp, "#prompt-library[open]");
    await staysAfterUndo(pl.page, "#prompt-library");

    // 4c. #scope-sheet: untouched closes; edited instructions spring back, also after undoing
    await pl.page.locator('[data-menu="duomu-menu"]').tap();
    const scopeMenuBtn = pl.page.locator("#duomu-menu [data-act='scopes'], #duomu-menu button").filter({ hasText: /项目与话题|项目配置|Scopes|Project/ }).first();
    await scopeMenuBtn.waitFor({ state: "visible" });
    await scopeMenuBtn.tap();
    await pl.page.locator("#scope-sheet[open]").waitFor({ state: "visible" });
    await pl.page.locator('#scope-sheet textarea[name="instructions"]').waitFor({ state: "visible" });
    await pl.page.waitForTimeout(180);
    const origInst = await pl.page.locator('#scope-sheet textarea[name="instructions"]').inputValue();
    await swipeDialogDown(pl.page, pl.cdp, "#scope-sheet[open]");
    await pl.page.waitForFunction(() => !document.getElementById("scope-sheet").open, { timeout: 3000 });

    await pl.page.locator('[data-menu="duomu-menu"]').tap();
    await scopeMenuBtn.tap();
    await pl.page.locator('#scope-sheet textarea[name="instructions"]').waitFor({ state: "visible" });
    await pl.page.waitForTimeout(160);
    await pl.page.locator('#scope-sheet textarea[name="instructions"]').fill(origInst + "\nkeep draft");
    await swipeDialogDown(pl.page, pl.cdp, "#scope-sheet[open]");
    await waitSettle(pl.page, "#scope-sheet");
    assert.equal(await pl.page.evaluate(() => document.getElementById("scope-sheet")?.open), true,
      "#scope-sheet with edited instructions must spring back");
    await pl.page.locator('#scope-sheet textarea[name="instructions"]').fill(origInst);
    await swipeDialogDown(pl.page, pl.cdp, "#scope-sheet[open]");
    await staysAfterUndo(pl.page, "#scope-sheet");

    // 4d. #github-settings: repo chip add/remove springs back
    const gh = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/auto/inbox");
    const ghTab = gh.page.locator('button[data-inbox-channel="github"]').first();
    await ghTab.waitFor({ state: "visible" });
    await ghTab.tap();
    const ghSetBtn = gh.page.locator('button[data-gh="settings"]').first();
    await ghSetBtn.waitFor({ state: "visible" });
    await ghSetBtn.tap();
    await gh.page.locator("#github-settings[open]").waitFor({ state: "visible" });
    await gh.page.waitForTimeout(180);
    await swipeDialogDown(gh.page, gh.cdp, "#github-settings[open]");
    await gh.page.waitForFunction(() => !document.getElementById("github-settings").open, { timeout: 3000 });

    await ghSetBtn.tap();
    await gh.page.locator("#github-settings[open]").waitFor({ state: "visible" });
    await gh.page.waitForTimeout(160);
    await gh.page.locator('#github-settings input[name="repo"]').fill("acme/demo-repo");
    await gh.page.locator("#github-settings [data-gh-add]").tap();
    assert.equal(await gh.page.locator('#github-settings input[name="repo"]').inputValue(), "",
      "adding repo clears text input into chip list");
    await swipeDialogDown(gh.page, gh.cdp, "#github-settings[open]");
    await waitSettle(gh.page, "#github-settings");
    assert.equal(await gh.page.evaluate(() => document.getElementById("github-settings")?.open), true,
      "#github-settings after adding repo chip must spring back");
    await gh.page.locator('#github-settings [data-gh-repositories] button[data-remove]').last().tap();
    await swipeDialogDown(gh.page, gh.cdp, "#github-settings[open]");
    await staysAfterUndo(gh.page, "#github-settings");

    // 4e. Uncertain save-button fallback: future custom dialog with plain non-primary type="button" + textarea
    //     untouched closes; typed text springs back (never silently drops text!)
    await pl.page.evaluate(() => {
      const dlg = document.createElement("dialog");
      dlg.id = "future-custom-editor";
      dlg.className = "sheet";
      dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
        <header class="sheet-head"><h3>Custom Editor</h3></header>
        <div class="sheet-body" style="padding:16px"><textarea id="future-ta" rows="3"></textarea></div>
        <footer class="sheet-foot"><button type="button" class="btn">完成</button></footer>`;
      document.body.append(dlg);
      dlg.showModal();
    });
    await pl.page.waitForTimeout(140);
    await swipeDialogDown(pl.page, pl.cdp, "#future-custom-editor[open]");
    await pl.page.waitForFunction(() => !document.getElementById("future-custom-editor").open, { timeout: 3000 });
    await pl.page.evaluate(() => document.getElementById("future-custom-editor").showModal());
    await pl.page.waitForTimeout(140);
    await pl.page.locator("#future-ta").fill("important custom text");
    await swipeDialogDown(pl.page, pl.cdp, "#future-custom-editor[open]");
    await waitSettle(pl.page, "#future-custom-editor");
    assert.equal(await pl.page.evaluate(() => document.getElementById("future-custom-editor").open), true,
      "future custom dialog with typed textarea must spring back even without standard save button");
    await pl.page.evaluate(() => document.getElementById("future-custom-editor").remove());
  }

  // 5. R3 P2-1 & P2-2: #feedback-dialog keeps draft on swipe-down (closes cleanly), blocks while submitting,
  //    and exported duomuSheetGuard.dismissDialog + sheetKeepsEdits work cleanly.
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/");
    const openFeedbackReal = async () => {
      await page.locator("#foot-more").tap();
      const fbBtn = page.locator("#feedback-side");
      await fbBtn.waitFor({ state: "visible" });
      await fbBtn.tap();
      await page.locator("#feedback-dialog[open]").waitFor({ state: "visible" });
    };
    await openFeedbackReal();
    await page.locator("#feedback-description").fill("feedback draft survives swipe");
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("feedback-dialog"))), false,
      "#feedback-dialog matches sheetKeepsEdits so hasUnsavedSheetEdits is false");

    await swipeDialogDown(page, cdp, "#feedback-dialog[open]");
    await page.waitForFunction(() => !document.getElementById("feedback-dialog").open, { timeout: 3000 });

    // Reopen #feedback-dialog -> draft is preserved!
    await openFeedbackReal();
    assert.equal(await page.locator("#feedback-description").inputValue(), "feedback draft survives swipe",
      "#feedback-dialog preserves typed draft after swipe-down close");

    // Submitting state still guards #feedback-dialog on swipe-down
    await page.evaluate(() => document.getElementById("feedback-submit").setAttribute("aria-busy", "true"));
    await swipeDialogDown(page, cdp, "#feedback-dialog[open]");
    await waitSettle(page, "#feedback-dialog");
    assert.equal(await page.evaluate(() => document.getElementById("feedback-dialog").open), true,
      "#feedback-dialog must spring back while submitting");
    await page.evaluate(() => document.getElementById("feedback-submit").removeAttribute("aria-busy"));

    // Verify exported dismissDialog & sheetKeepsEdits contract
    const apiCheck = await page.evaluate(() => {
      const g = globalThis.duomuSheetGuard;
      const dlg = document.getElementById("feedback-dialog");
      let canceled = false;
      const onCancel = () => { canceled = true; };
      dlg.addEventListener("cancel", onCancel, { once: true });
      const closed = g.dismissDialog(dlg);
      return {
        hasDismissDialog: typeof g.dismissDialog === "function",
        keepsEdits: g.sheetKeepsEdits,
        matchesFeedback: dlg.matches(g.sheetKeepsEdits),
        closed,
        stillOpen: dlg.open,
        canceled,
      };
    });
    assert.equal(apiCheck.hasDismissDialog, true, "duomuSheetGuard exports dismissDialog");
    assert.match(apiCheck.keepsEdits, /#feedback-dialog/, "sheetKeepsEdits includes #feedback-dialog");
    assert.match(apiCheck.keepsEdits, /\.aside-sheet/, "sheetKeepsEdits includes .aside-sheet");
    assert.match(apiCheck.keepsEdits, /\.global-search/, "sheetKeepsEdits includes .global-search");
    assert.doesNotMatch(apiCheck.keepsEdits, /#ask\b/, "sheetKeepsEdits must NOT include #ask");
    assert.equal(apiCheck.matchesFeedback, true);
    assert.equal(apiCheck.closed, true, "dismissDialog returns true when closed");
    assert.equal(apiCheck.stillOpen, false, "dismissDialog closes the open dialog");
    assert.equal(apiCheck.canceled, true, "dismissDialog dispatches cancel event");
  }
});

test("R4 P1: dialog redraw replacement, #ask with input, sheetKeepsEdits real draft proof & universal redraw sweep", async (t) => {

  // 1. R4 P1-1: Real Lark Bot Wizard (#/auto/hooks/ext/lark-bot -> 新增机器人):
  //    - untouched closes
  //    - typed -> blur -> real parent redraw replacing <dialog> -> swipe springs back & keeps text
  //    - switch login method (replaces <dialog> & hides signup_name) -> swipe springs back
  //    - switch back to create -> still keeps text & springs back -> cleared -> still springs back, cancel closes
  //    - untouched switch method & switch back -> closes
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/auto/hooks/ext/lark-bot");
    const addBotBtn = page.locator("[data-bot-add]").first();
    await addBotBtn.waitFor({ state: "visible" });

    // 1a. Untouched wizard closes on swipe-down
    await addBotBtn.tap();
    await page.locator("dialog.lark-bot-wizard[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(160);
    await swipeDialogDown(page, cdp, "dialog.lark-bot-wizard[open]");
    await page.waitForFunction(() => !document.querySelector("dialog.lark-bot-wizard[open]"), null, { timeout: 3000 });

    // 1b. Typed -> blur -> real background redraw (replaces dialog DOM node!) -> swipe springs back & preserves text
    await addBotBtn.tap();
    await page.locator("dialog.lark-bot-wizard[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(160);
    const nameInput = page.locator('dialog.lark-bot-wizard input[name="signup_name"]');
    await nameInput.waitFor({ state: "visible" });
    await nameInput.fill("MyLarkBot");
    await nameInput.evaluate((el) => el.blur());
    // Tag old dialog node and trigger a real parent innerHTML redraw (same path as 7s background poll)
    await page.evaluate(() => {
      const oldDlg = document.querySelector("dialog.lark-bot-wizard[open]");
      if (oldDlg) oldDlg.dataset.r4Old = "1";
      const body = document.getElementById("auto-body");
      if (body) body._sig = "";
      window.dispatchEvent(new Event("duomu:lang"));
    });
    await page.waitForFunction(() => {
      const d = document.querySelector("dialog.lark-bot-wizard[open]");
      return Boolean(d && d.dataset.r4Old !== "1");
    }, null, { timeout: 3000 });
    assert.equal(await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').inputValue(), "MyLarkBot",
      "wizard input value survives real parent redraw");
    await swipeDialogDown(page, cdp, "dialog.lark-bot-wizard[open]");
    await waitSettle(page, "dialog.lark-bot-wizard");
    assert.equal(await page.evaluate(() => Boolean(document.querySelector("dialog.lark-bot-wizard[open]"))), true,
      "R4 P1-1: lark-bot-wizard after typing + parent redraw must spring back on swipe-down");
    assert.equal(await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').inputValue(), "MyLarkBot");

    // 1c. Switch login method (create -> manual replaces <dialog> & hides signup_name) -> MUST still spring back!
    await page.evaluate(() => {
      const d = document.querySelector("dialog.lark-bot-wizard[open]");
      if (d) d.dataset.r4BeforeSwitch = "1";
    });
    await page.locator('dialog.lark-bot-wizard [data-bot-method="manual"]').tap();
    await page.waitForFunction(() => {
      const d = document.querySelector("dialog.lark-bot-wizard[open]");
      return Boolean(d && d.dataset.r4BeforeSwitch !== "1" && d.querySelector('input[name="app_id"]'));
    }, null, { timeout: 3000 });
    await swipeDialogDown(page, cdp, "dialog.lark-bot-wizard[open]");
    await waitSettle(page, "dialog.lark-bot-wizard");
    assert.equal(await page.evaluate(() => Boolean(document.querySelector("dialog.lark-bot-wizard[open]"))), true,
      "R4 P1-1: lark-bot-wizard after typing + switching login method must spring back on swipe-down");

    // 1d. Switch back to create -> signup_name still MyLarkBot -> springs back; cleared -> still springs back
    await page.locator('dialog.lark-bot-wizard [data-bot-method="create"]').tap();
    await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').waitFor({ state: "visible" });
    assert.equal(await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').inputValue(), "MyLarkBot");
    await swipeDialogDown(page, cdp, "dialog.lark-bot-wizard[open]");
    await waitSettle(page, "dialog.lark-bot-wizard");
    assert.equal(await page.evaluate(() => Boolean(document.querySelector("dialog.lark-bot-wizard[open]"))), true,
      "R4 P1-1: switching back to create still protects non-empty signup_name");

    await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').fill("");
    await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').evaluate((el) => el.blur());
    await swipeDialogDown(page, cdp, "dialog.lark-bot-wizard[open]");
    await staysAfterUndo(page, "dialog.lark-bot-wizard", "[data-ext-login-cancel]");

    // 1e. Untouched switch method -> switch back -> closes cleanly!
    await addBotBtn.tap();
    await page.locator("dialog.lark-bot-wizard[open]").waitFor({ state: "visible" });
    await page.locator('dialog.lark-bot-wizard [data-bot-method="manual"]').tap();
    await page.locator('dialog.lark-bot-wizard input[name="app_id"]').waitFor({ state: "visible" });
    await page.locator('dialog.lark-bot-wizard [data-bot-method="create"]').tap();
    await page.locator('dialog.lark-bot-wizard input[name="signup_name"]').waitFor({ state: "visible" });
    await swipeDialogDown(page, cdp, "dialog.lark-bot-wizard[open]");
    await page.waitForFunction(() => !document.querySelector("dialog.lark-bot-wizard[open]"), null, { timeout: 3000 });
  }

  // 2. R4 P1-2: Real #ask with visible input (Workbench Settings -> 新建分组) & confirm-only #ask
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/wb/_/settings");
    const newGroupBtn = page.locator("[data-wb-newgroup]").first();
    await newGroupBtn.waitFor({ state: "visible" });

    // Untouched #ask prompt closes
    await newGroupBtn.tap();
    await page.locator("#ask[open]").waitFor({ state: "visible" });
    await page.locator("#ask-input").waitFor({ state: "visible" });
    await page.waitForTimeout(140);
    await swipeDialogDown(page, cdp, "#ask[open]");
    await page.waitForFunction(() => !document.getElementById("ask").open, null, { timeout: 3000 });

    // Edited #ask prompt springs back & keeps text, also after clearing
    await newGroupBtn.tap();
    await page.locator("#ask[open]").waitFor({ state: "visible" });
    await page.locator("#ask-input").fill("待办看板分组");
    await swipeDialogDown(page, cdp, "#ask[open]");
    await waitSettle(page, "#ask");
    assert.equal(await page.evaluate(() => document.getElementById("ask")?.open), true,
      "R4 P1-2: #ask with typed group name must spring back on swipe-down");
    assert.equal(await page.locator("#ask-input").inputValue(), "待办看板分组");

    await page.locator("#ask-input").fill("");
    await swipeDialogDown(page, cdp, "#ask[open]");
    await staysAfterUndo(page, "#ask");
    await page.waitForTimeout(120);

    // Confirm-only #ask (#ask-field hidden) still swipes closed cleanly
    await page.evaluate(() => {
      document.getElementById("ask-field").hidden = true;
      document.getElementById("ask-input").value = "stale-hidden-value";
      document.getElementById("ask-title").textContent = "确认操作？";
      document.getElementById("ask").showModal();
    });
    await page.waitForTimeout(140);
    await swipeDialogDown(page, cdp, "#ask[open]");
    await page.waitForFunction(() => !document.getElementById("ask").open, null, { timeout: 3000 });
  }

  // 3. Dynamic proof gate: EVERY entry in duomuSheetGuard.sheetKeepsEdits MUST prove close -> reopen preserves typed draft!
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?clean#/collie");
    const entries = await page.evaluate(() =>
      String(globalThis.duomuSheetGuard?.sheetKeepsEdits || "")
        .split(",").map((s) => s.trim()).filter(Boolean));
    assert.ok(entries.length > 0, "sheetKeepsEdits must be non-empty");

    const proofs = {
      "#feedback-dialog": async () => {
        const openFb = async () => {
          await page.evaluate(() => { location.hash = "#/"; });
          await page.locator("#foot-more").waitFor({ state: "visible" });
          await page.locator("#foot-more").tap();
          await page.locator("#feedback-side").waitFor({ state: "visible" });
          await page.locator("#feedback-side").tap();
          await page.locator("#feedback-dialog[open]").waitFor({ state: "visible" });
        };
        await openFb();
        await page.locator("#feedback-description").fill("r4 feedback proof");
        await swipeDialogDown(page, cdp, "#feedback-dialog[open]");
        await page.waitForFunction(() => !document.getElementById("feedback-dialog").open, null, { timeout: 3000 });
        await openFb();
        assert.equal(await page.locator("#feedback-description").inputValue(), "r4 feedback proof",
          "sheetKeepsEdits proof: #feedback-dialog preserves draft across swipe close & reopen");
        await page.locator("#feedback-close").tap();
        await page.waitForFunction(() => !document.getElementById("feedback-dialog").open, null, { timeout: 3000 });
      },
      ".aside-sheet": async () => {
        await page.evaluate(() => { location.hash = "#/collie"; });
        await page.locator("#super-thread .msg.assistant .chat-quote-body").last().waitFor({ state: "visible" });
        // Select a text node inside the visible bottom assistant message's .chat-quote-body
        await page.evaluate(() => {
          const bodies = [...document.querySelectorAll("#super-thread .msg.assistant .chat-quote-body")];
          const body = bodies.at(-1);
          body.scrollIntoView({ block: "center" });
          const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
          let textNode = null;
          while ((textNode = walker.nextNode())) {
            if (textNode.nodeValue && textNode.nodeValue.trim().length >= 3) break;
          }
          const range = document.createRange();
          if (textNode) range.setStart(textNode, 0), range.setEnd(textNode, Math.min(textNode.nodeValue.length, 8));
          else range.selectNodeContents(body);
          const sel = window.getSelection();
          sel.removeAllRanges();
          sel.addRange(range);
          document.dispatchEvent(new Event("selectionchange"));
        });
        const asideBtn = page.locator("[data-aside]").first();
        await asideBtn.waitFor({ state: "visible" });
        await asideBtn.tap();
        await page.locator("dialog.aside-sheet[open]").waitFor({ state: "visible" });
        await page.locator("dialog.aside-sheet textarea").fill("r4 aside proof");
        await swipeDialogDown(page, cdp, "dialog.aside-sheet[open]");
        await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet[open]"), null, { timeout: 3000 });
        await page.waitForTimeout(120);
        // Reopen via real conversation header [data-aside-resume] button
        const resumeBtn = page.locator("#v-duomu [data-aside-resume]").first();
        await resumeBtn.waitFor({ state: "visible" });
        await resumeBtn.tap();
        await page.locator("dialog.aside-sheet[open]").waitFor({ state: "visible" });
        assert.equal(await page.locator("dialog.aside-sheet textarea").inputValue(), "r4 aside proof",
          "sheetKeepsEdits proof: .aside-sheet preserves draft across swipe close & reopen");
        await page.locator("dialog.aside-sheet [data-aside-close]").tap();
        await page.waitForFunction(() => !document.querySelector("dialog.aside-sheet[open]"), null, { timeout: 3000 });
      },
      ".global-search": async () => {
        await page.evaluate(() => { location.hash = "#/collie"; });
        await page.locator("#v-duomu:not([hidden])").waitFor({ state: "visible" });
        const openSearch = async () => {
          const btn = page.locator('#v-duomu [aria-controls="super-search"], #super-search-btn').first();
          if (await btn.isVisible().catch(() => false)) await btn.tap();
          else await page.keyboard.press("Control+k");
          await page.locator("#super-search[open]").waitFor({ state: "visible" });
        };
        await openSearch();
        await page.locator("#super-search-input").fill("r4 search proof");
        // Drag down from the results area at scrollTop=0 (top of #super-search is occupied by the search input)
        await swipeDialogDown(page, cdp, "#super-search[open] .search-results");
        await page.waitForFunction(() => !document.getElementById("super-search").open, null, { timeout: 3000 });
        await page.waitForTimeout(120);
        await openSearch();
        assert.equal(await page.locator("#super-search-input").inputValue(), "r4 search proof",
          "sheetKeepsEdits proof: .global-search preserves query across swipe close & reopen");
        await page.keyboard.press("Escape");
        await page.waitForFunction(() => !document.getElementById("super-search").open, null, { timeout: 3000 });
      },
    };

    for (const sel of entries) {
      assert.ok(Object.hasOwn(proofs, sel),
        `sheetKeepsEdits entry "${sel}" has no real close-and-reopen draft proof — prove it or remove it!`);
      await proofs[sel]();
    }
  }

  // 4. Universal gate: EVERY input-bearing <dialog class="sheet"> outside sheetKeepsEdits must stay open on swipe
  //    after typing + parent DOM redraw replacing the <dialog> node, also after putting the value back
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?clean#/collie");
    // Ensure #ask prompt field is unhidden so #ask is included in the universal input-bearing sweep!
    const inputDialogs = await page.evaluate(() => {
      const askField = document.getElementById("ask-field");
      if (askField) askField.hidden = false;
      const keeps = globalThis.duomuSheetGuard?.sheetKeepsEdits || "";
      const out = [];
      for (const dlg of document.querySelectorAll("dialog.sheet[id]")) {
        if (keeps && dlg.matches(keeps)) continue;
        const field = [...dlg.querySelectorAll('input:not([type="hidden"]):not([type="search"]):not([type="checkbox"]):not([type="radio"]):not([type="file"]):not([role="combobox"]), textarea')]
          .find((f) => !f.disabled && !f.readOnly && !f.closest("[hidden]"));
        if (!field) continue;
        out.push({ id: dlg.id, fieldType: field.type || field.tagName.toLowerCase() });
      }
      return out;
    });
    assert.ok(inputDialogs.length >= 5, `expected >= 5 mounted input-bearing dialog.sheet elements, got ${inputDialogs.length}: ${inputDialogs.map((d) => d.id).join(", ")}`);

    for (const { id, fieldType } of inputDialogs) {
      const sentinel = fieldType === "datetime-local" ? "2026-12-31T16:45"
        : fieldType === "url" ? "https://redraw-guard.example.com"
        : fieldType === "number" ? "42"
        : "r4-redraw-guard";
      const origVal = await page.evaluate((dlgId) => {
        const dlg = document.getElementById(dlgId);
        dlg.hidden = false;
        if (dlgId === "ask") document.getElementById("ask-field").hidden = false;
        if (!dlg.open) dlg.showModal();
        const field = [...dlg.querySelectorAll('input:not([type="hidden"]):not([type="search"]):not([type="checkbox"]):not([type="radio"]):not([type="file"]):not([role="combobox"]), textarea')]
          .find((f) => !f.disabled && !f.readOnly && !f.closest("[hidden]"));
        field.dataset.r4SweepTarget = "1";
        return field.value;
      }, id);
      await page.waitForTimeout(120);

      // Type/fill into the field
      await page.locator(`#${id} [data-r4-sweep-target="1"]`).fill(sentinel);

      // Simulate parent redraw replacing the <dialog> DOM node while open and calling showModal()!
      await page.evaluate(({ dlgId, val }) => {
        const oldDlg = document.getElementById(dlgId);
        const clone = oldDlg.cloneNode(true);
        clone.removeAttribute("open");
        const cloneField = clone.querySelector('[data-r4-sweep-target="1"]');
        if (cloneField) cloneField.value = val;
        oldDlg._r4BackupParent = oldDlg.parentNode;
        oldDlg.replaceWith(clone);
        window.__r4OrigDlg = oldDlg;
        clone.showModal();
      }, { dlgId: id, val: sentinel });
      await page.waitForTimeout(120);

      // Swipe down -> MUST spring back and preserve typed text!
      await swipeDialogDown(page, cdp, `#${id}[open]`);
      await waitSettle(page, `#${id}`);
      const afterSwipe = await page.evaluate((dlgId) => {
        const d = document.getElementById(dlgId);
        const f = d?.querySelector('[data-r4-sweep-target="1"]');
        return { open: Boolean(d?.open), val: f?.value ?? "" };
      }, id);
      assert.equal(afterSwipe.open, true, `universal redraw sweep: #${id} must spring back after edit + DOM replacement`);
      assert.equal(afterSwipe.val, sentinel, `universal redraw sweep: #${id} must keep typed value after spring-back`);

      // Putting the value back still counts as edited
      await page.locator(`#${id} [data-r4-sweep-target="1"]`).fill(origVal);
      await swipeDialogDown(page, cdp, `#${id}[open]`);
      await staysAfterUndo(page, `#${id}`);

      // Restore original DOM node
      await page.evaluate((dlgId) => {
        const clone = document.getElementById(dlgId);
        const orig = window.__r4OrigDlg;
        if (clone && orig) {
          orig.removeAttribute("open");
          orig.querySelector('[data-r4-sweep-target="1"]')?.removeAttribute("data-r4-sweep-target");
          clone.replaceWith(orig);
        }
        window.__r4OrigDlg = null;
      }, id);
      await page.waitForTimeout(150);
    }
  }
});

test("Edits survive hidden steps, a cancelled confirmation and a picked avatar", async (t) => {
  const isOpen = (page, sel) => page.evaluate((q) => Boolean(document.querySelector(q)?.open), sel);
  const swipeKeeps = async (page, cdp, sel, message) => {
    await swipeDialogDown(page, cdp, `${sel}[open]`);
    await waitSettle(page, sel);
    await page.waitForTimeout(300);
    assert.equal(await isOpen(page, sel), true, message);
  };
  const swipeCloses = async (page, cdp, sel) => {
    await swipeDialogDown(page, cdp, `${sel}[open]`);
    await page.waitForFunction((q) => !document.querySelector(q)?.open, sel, { timeout: 3000 });
  };
  const toPreview = async (page, pane) => {
    await page.evaluate((id) => { location.hash = `#/p/${encodeURIComponent(id)}`; }, pane);
    await page.waitForFunction(() => document.querySelector("#more-menu [data-handover-open]")?.hidden === false);
    await page.locator('[data-menu="more-menu"]').tap();
    await page.locator('#more-menu [data-handover-open="pane"]').tap();
    await page.locator("#router-picker-go:not([disabled])").waitFor();
    await page.locator("#router-picker-go").tap();
    await page.locator('#router-picker[data-handover-step="2"] [data-chars]').waitFor();
    await page.locator("#router-picker-go:not([disabled])").waitFor();
  };
  const note = "[name=handover_note]";

  // Back on step 1 the note is hidden, not gone.
  {
    const { page, cdp } = await openDemo(t, {}, "?clean#/collie");
    await toPreview(page, "w8:p1");
    await page.locator(note).fill("keep this");
    await page.locator("[data-handover-back]").tap();
    await swipeKeeps(page, cdp, "#router-picker", "a note on the hidden step must survive");
    await page.locator("#router-picker-go").tap();
    assert.equal(await page.locator(note).inputValue(), "keep this");
    await page.locator(note).fill("");
    await swipeDialogDown(page, cdp, "#router-picker[open]");
    await staysAfterUndo(page, "#router-picker");
  }
  // The sheet closes for the interrupt question and comes back when it is cancelled.
  {
    const { page, cdp } = await openDemo(t, {}, "?clean#/collie");
    await toPreview(page, "w2:p1@macbook");
    for (const text of ["", "keep this too"]) {
      if (!await isOpen(page, "#router-picker")) await toPreview(page, "w2:p1@macbook");
      if (text) await page.locator(note).fill(text);
      await page.locator("#router-picker-go").tap();
      await page.locator("#ask[open]").waitFor();
      await page.locator("[data-ask-cancel]").tap();
      await page.locator("#router-picker[open]").waitFor();
      if (text) await swipeKeeps(page, cdp, "#router-picker", "a note must survive a cancelled interrupt");
      else await swipeCloses(page, cdp, "#router-picker");
    }
    assert.equal(await page.locator(note).inputValue(), "keep this too");
  }
  // A picked avatar lives outside any field.
  {
    const { page, cdp } = await openDemo(t, {}, "?clean#/auto/hooks/ext/lark-bot");
    const wizard = "dialog.lark-bot-wizard";
    await page.locator("[data-bot-add]").first().tap();
    await page.locator(`${wizard}[open]`).waitFor();
    const png = await page.evaluate(() => {
      const c = document.createElement("canvas");
      c.width = c.height = 200;
      return c.toDataURL("image/png").split(",")[1];
    });
    await page.locator(`${wizard} [data-signup-avatar-input]`).setInputFiles({ name: "a.png", mimeType: "image/png", buffer: Buffer.from(png, "base64") });
    await page.locator('#imgedit [data-ie="done"]').tap();
    await page.locator(`${wizard} [data-signup-avatar-clear]`).waitFor({ state: "visible" });
    await swipeKeeps(page, cdp, wizard, "a picked avatar must survive");
    await page.locator(`${wizard} [data-signup-avatar-clear]`).tap();
    await swipeDialogDown(page, cdp, `${wizard}[open]`);
    await staysAfterUndo(page, wizard, "[data-ext-login-cancel]");
  }
  // Text behind another session type; then a dialog whose switch applies at once.
  {
    const { page, cdp } = await openDemo(t, {}, "?clean#/");
    await page.evaluate(() => localStorage.setItem("duomu.kind", '"shell"'));
    await page.reload({ waitUntil: "networkidle" });
    await page.locator("#new-btn").tap();
    await page.locator("#launch[open]").waitFor();
    await page.locator(".kind-card:has(input[value=claude])").tap();
    await page.locator("#l-prompt").fill("long prompt");
    await page.locator(".kind-card:has(input[value=shell])").tap();
    await swipeKeeps(page, cdp, "#launch", "a prompt hidden by the session type must survive");
    await page.evaluate(() => {
      document.getElementById("launch").close();
      document.body.insertAdjacentHTML("beforeend", `<dialog class="sheet" id="instant-sheet"><header class="sheet-head"><h3>Instant</h3></header>
        <div class="sheet-body"><label><input type="checkbox"> On</label><button type="button" role="switch" aria-checked="false">Switch</button></div></dialog>`);
      const dlg = document.getElementById("instant-sheet");
      dlg.querySelector("button").onclick = (e) => e.target.setAttribute("aria-checked", "true");
      dlg.showModal();
    });
    await page.locator("#instant-sheet input").tap();
    await page.locator("#instant-sheet [role=switch]").tap();
    await swipeCloses(page, cdp, "#instant-sheet");
  }
});
