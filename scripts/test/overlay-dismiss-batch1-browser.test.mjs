// Headless browser regressions for UI audit Batch 1 (Items 9, 17, 25) and R1/R2 review fixes:
// - Item 17 / R1 P1-1: Quick Scope Sheet pinned footer never covers keyboard-focused controls
//   across 844x390 (landscape mobile & desktop), 823x514 (1440x900 @ 175% zoom), 412x520, and 390x500
// - R2 P1-1: Partially visible buttons & switches activate on the first pointer click without scrolling away
// - R2 P1-2: Virtual keyboard open keeps focused textarea fully visible across landscape, portrait, and foldables
// - Item 9.3 / P2-2: "+" attach menu and pending list dismiss on Back without leaving #/collie
// - P2-1: Pending list Escape restores focus to [data-toggle-pending]
// Supports Chromium (default, CI) and WebKit (COLLIE_TEST_BROWSER=webkit).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const engine = process.env.COLLIE_TEST_BROWSER || "chromium";
const origin = "http://collie-test.local";
let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh to provision Playwright");
  const pw = createRequire(import.meta.url)(playwright);
  const launchOpts = engine === "webkit"
    ? { executablePath: process.env.COLLIE_TEST_WEBKIT || undefined }
    : { executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined };
  browser = await pw[engine].launch(launchOpts);
});

after(async () => {
  await browser?.close();
});

async function withDemo({ hash = "#/collie", width = 1440, height = 900, lang = "zh", theme = "light", mobile = false }, run) {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    isMobile: mobile,
    hasTouch: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route("http://collie-test.local/img/**", (route) =>
      route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" }),
    );
    await context.addInitScript(({ l, t }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(l));
      localStorage.setItem("duomu.theme", JSON.stringify(t));
    }, { l: lang, t: theme });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(err.message));
    page.on("response", (res) => { if (res.status() >= 400) errors.push(`HTTP ${res.status()} ${res.url()}`); });
    page.on("console", (msg) => {
      if (msg.type() === "error" && !msg.text().includes('Viewport argument key "interactive-widget"')) errors.push(msg.text());
    });
    await page.goto(origin + "/?clean" + hash);
    await page.locator("#app").waitFor();
    await run(page);
    assert.deepEqual(errors, [], `unexpected console/page errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("Item 17 / P1-1: scope-sheet pinned footer keeps Save visible and never covers Tab-focused controls across compact viewports", async () => {
  const cases = [
    { name: "844x390-mobile", width: 844, height: 390, mobile: true, lang: "zh", theme: "light", minBtnH: 31, maxBtnH: 35, minHitH: 44 },
    { name: "844x390-desktop", width: 844, height: 390, mobile: false, lang: "zh", theme: "dark", minBtnH: 31, maxBtnH: 35, minHitH: 0 },
    { name: "823x514-zoom175", width: 823, height: 514, mobile: false, lang: "zh", theme: "light", minBtnH: 31, maxBtnH: 35, minHitH: 0 },
    { name: "412x520-mobile", width: 412, height: 520, mobile: true, lang: "en", theme: "dark", minBtnH: 31, maxBtnH: 35, minHitH: 44 },
    { name: "390x500-mobile", width: 390, height: 500, mobile: true, lang: "zh", theme: "light", minBtnH: 31, maxBtnH: 35, minHitH: 44 },
  ];

  for (const vp of cases) {
    await withDemo({ hash: "#/collie", ...vp }, async (page) => {
      await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
      await page.locator("#duomu-menu [data-scope-sheet-open]").click();
      await page.locator("#scope-sheet[open] .scopes-form-foot").waitFor();

      // Footer is immediately visible without scrolling, opaque, and positioned below the scroll body.
      const init = await page.evaluate((hitFnSrc) => {
        const measureHit = new Function("el", `return (${hitFnSrc})(el);`);
        const body = document.querySelector("#scope-sheet .scope-sheet-body").getBoundingClientRect();
        const footEl = document.querySelector("#scope-sheet .scopes-form-foot");
        const foot = footEl.getBoundingClientRect();
        const saveEl = footEl.querySelector("[data-scope-save]");
        const save = saveEl.getBoundingClientRect();
        const saveHit = measureHit(saveEl);
        return {
          bodyBottom: body.bottom,
          footTop: foot.top,
          footBottom: foot.bottom,
          saveH: save.height,
          saveHitH: saveHit.hitH,
          footBg: getComputedStyle(footEl).backgroundColor,
          vh: window.innerHeight,
        };
      }, measureTouchHit.toString());
      assert.ok(init.footTop >= 0 && init.footBottom <= init.vh + 1, `${vp.name}: footer must be in view without scrolling (${JSON.stringify(init)})`);
      assert.notEqual(init.footBg, "rgba(0, 0, 0, 0)", `${vp.name}: footer background must be opaque`);
      assert.ok(
        init.saveH >= vp.minBtnH && init.saveH <= vp.maxBtnH,
        `${vp.name}: Save button visible height expected ${vp.minBtnH}-${vp.maxBtnH}px, got ${init.saveH}`,
      );
      if (vp.minHitH) {
        assert.ok(
          init.saveHitH >= vp.minHitH,
          `${vp.name}: Save button real touch hit height expected >=${vp.minHitH}px, got ${init.saveHitH}`,
        );
      }

      // Tab from default working directory through instructions textarea, strict switch, and note action.
      await page.locator('#scope-sheet input[name="cwd"]').focus();
      for (let step = 0; step < 3; step++) {
        await page.keyboard.press("Tab");
        await page.waitForTimeout(120);
        const focusBox = await page.evaluate(() => {
          const bodyEl = document.querySelector("#scope-sheet .scope-sheet-body");
          const body = bodyEl.getBoundingClientRect();
          const foot = document.querySelector("#scope-sheet .scopes-form-foot").getBoundingClientRect();
          const ae = document.activeElement;
          const r = ae.getBoundingClientRect();
          return {
            tag: ae.tagName,
            name: ae.getAttribute("name") || ae.getAttribute("data-scope-open-note") || "",
            inBody: bodyEl.contains(ae),
            top: r.top,
            bottom: r.bottom,
            height: r.height,
            bodyTop: body.top,
            bodyBottom: body.bottom,
            footTop: foot.top,
          };
        });
        assert.equal(focusBox.inBody, true, `${vp.name} Tab #${step + 1}: expected focus inside body, got ${JSON.stringify(focusBox)}`);
        assert.ok(
          focusBox.bottom <= focusBox.footTop + 1,
          `${vp.name} Tab #${step + 1} (${focusBox.tag}:${focusBox.name}): focused control covered by footer (${JSON.stringify(focusBox)})`,
        );
        assert.ok(
          focusBox.top >= focusBox.bodyTop - 1,
          `${vp.name} Tab #${step + 1} (${focusBox.tag}:${focusBox.name}): focused control clipped at top (${JSON.stringify(focusBox)})`,
        );
      }

      // Shift+Tab back up keeps focused controls visible inside the scroll area.
      for (let step = 0; step < 3; step++) {
        await page.keyboard.press("Shift+Tab");
        await page.waitForTimeout(80);
        const focusBox = await page.evaluate(() => {
          const bodyEl = document.querySelector("#scope-sheet .scope-sheet-body");
          const body = bodyEl.getBoundingClientRect();
          const foot = document.querySelector("#scope-sheet .scopes-form-foot").getBoundingClientRect();
          const ae = document.activeElement;
          const r = ae.getBoundingClientRect();
          return { tag: ae.tagName, name: ae.getAttribute("name") || "", inBody: bodyEl.contains(ae), top: r.top, bottom: r.bottom, bodyTop: body.top, footTop: foot.top };
        });
        if (focusBox.inBody) {
          assert.ok(focusBox.top >= focusBox.bodyTop - 1 && focusBox.bottom <= focusBox.footTop + 1, `${vp.name} Shift+Tab #${step + 1}: ${JSON.stringify(focusBox)}`);
        }
      }

      // Scrolling to bottom keeps the last form item cleanly above the footer.
      const scrolled = await page.evaluate(() => {
        const bodyEl = document.querySelector("#scope-sheet .scope-sheet-body");
        bodyEl.scrollTop = bodyEl.scrollHeight;
        const last = bodyEl.querySelector(".scopes-form > :last-child").getBoundingClientRect();
        const foot = document.querySelector("#scope-sheet .scopes-form-foot").getBoundingClientRect();
        return { lastBottom: last.bottom, footTop: foot.top };
      });
      assert.ok(scrolled.lastBottom <= scrolled.footTop + 1, `${vp.name}: last item covered by footer at bottom scroll (${JSON.stringify(scrolled)})`);

      // Byte-limit validation disables the externalized Save button and valid save closes the sheet.
      const ta = page.locator('#scope-sheet textarea[name="instructions"]');
      const saveBtn = page.locator("#scope-sheet [data-scope-save]");
      await ta.fill("a".repeat(2049));
      assert.equal(await saveBtn.isDisabled(), true, `${vp.name}: Save button must disable over 2048 B`);
      await ta.fill("Keep pagination stable.");
      assert.equal(await saveBtn.isDisabled(), false, `${vp.name}: Save button must re-enable under limit`);
      await saveBtn.click();
      await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open);
    });
  }
});

test("Item 9.3 / P2-2: '+' attach menu Back dismissal preserves draft and restores focus", async () => {
  await withDemo({ hash: "#/more", width: 390, height: 844, mobile: true, lang: "zh" }, async (page) => {
    await page.locator("#v-more").waitFor({ state: "visible" });
    await page.locator('#mob-tabbar [data-mob-tab="chat"]').click();
    await page.locator("#v-duomu").waitFor({ state: "visible" });

    const input = page.locator("#super-input");
    await input.fill("draft kept across attach back");
    const attachBtn = page.locator("#super-composer .attach");
    await attachBtn.click();
    await page.locator(".attach-menu:not([hidden])").waitFor();

    await page.goBack();
    await page.waitForFunction(() => document.querySelector(".attach-menu")?.hidden === true);
    const afterFirstBack = await page.evaluate(() => ({
      hash: location.hash,
      draft: document.getElementById("super-input")?.value,
      focusedAttach: !!document.activeElement?.classList?.contains("attach"),
    }));
    assert.equal(afterFirstBack.hash, "#/collie", "first Back closes attach menu without leaving #/collie");
    assert.equal(afterFirstBack.draft, "draft kept across attach back", "draft preserved after closing attach menu");
    assert.equal(afterFirstBack.focusedAttach, true, "focus returns to '+' attach button");

    await page.goBack();
    await page.waitForFunction(() => location.hash === "#/more");
  });
});

test("P2-1: pending list Escape closes list and restores focus to toggle button", async () => {
  await withDemo({ hash: "#/collie", width: 1440, height: 900, mobile: false, lang: "zh" }, async (page) => {
    const toggle = page.locator("#pending-bar [data-toggle-pending]");
    await toggle.waitFor({ state: "visible" });
    await toggle.focus();
    await page.keyboard.press("Enter");
    await page.locator("#pending-list:not([hidden])").waitFor();

    await page.locator("#pending-list .pending-jump").first().focus();
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => document.getElementById("pending-list")?.hidden === true);

    const focusedAfterEsc = await page.evaluate(() => ({
      isToggle: document.activeElement?.hasAttribute?.("data-toggle-pending") || false,
      tag: document.activeElement?.tagName,
    }));
    assert.equal(focusedAfterEsc.isToggle, true, `Esc on pending list must return focus to [data-toggle-pending], got ${JSON.stringify(focusedAfterEsc)}`);
  });
});

test("R2 P1-1: clicking a partially visible button or switch activates on the first click without scrolling away", async () => {
  // 1) 360x800 mobile: without scrolling, "在记忆中编辑" is partially exposed at the bottom of .scope-sheet-body.
  await withDemo({ hash: "#/collie", width: 360, height: 800, mobile: true, lang: "zh" }, async (page) => {
    await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator("#scope-sheet[open] [data-scope-open-note]").waitFor();

    const measureNoteBtn = () => page.evaluate(() => {
      const body = document.querySelector("#scope-sheet .scope-sheet-body").getBoundingClientRect();
      const btn = document.querySelector("#scope-sheet [data-scope-open-note]").getBoundingClientRect();
      const visTop = Math.max(btn.top, body.top);
      const visBottom = Math.min(btn.bottom, body.bottom);
      return {
        btnTop: btn.top,
        btnBottom: btn.bottom,
        bodyBottom: body.bottom,
        visH: visBottom - visTop,
        x: btn.left + btn.width / 2,
        y: (visTop + visBottom) / 2,
      };
    });
    let hit = await measureNoteBtn();
    if (hit.btnBottom <= hit.bodyBottom + 2) {
      // Compact mobile controls fit taller inside 800px; shrink viewport so the sheet body overflows,
      // then scroll so the note button is genuinely half-occluded by the pinned footer.
      await page.setViewportSize({ width: 360, height: 500 });
      await page.waitForTimeout(80);
      await page.evaluate(() => {
        const bodyEl = document.querySelector("#scope-sheet .scope-sheet-body");
        const btnEl = document.querySelector("#scope-sheet [data-scope-open-note]");
        const b = bodyEl.getBoundingClientRect();
        const r = btnEl.getBoundingClientRect();
        bodyEl.scrollTop += Math.round(r.bottom - b.bottom - r.height * 0.5);
      });
      await page.waitForTimeout(40);
      hit = await measureNoteBtn();
    }
    assert.ok(hit.visH >= 8 && hit.btnBottom > hit.bodyBottom, `expected half-visible note button at 360px width, got ${JSON.stringify(hit)}`);

    await page.mouse.click(hit.x, hit.y);
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open, { timeout: 2000 });
  });

  // 2) 823x514 (175% zoom desktop): half-visible switch toggles and half-visible note button activates on first click.
  await withDemo({ hash: "#/collie", width: 823, height: 514, mobile: false, lang: "zh" }, async (page) => {
    await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator('#scope-sheet[open] input[name="strict_project_scope"]').waitFor();

    const swHit = await page.evaluate(() => {
      const bodyEl = document.querySelector("#scope-sheet .scope-sheet-body");
      const swEl = document.querySelector('#scope-sheet input[name="strict_project_scope"]');
      const b0 = bodyEl.getBoundingClientRect();
      const s0 = swEl.getBoundingClientRect();
      // Position switch so only its top half sits inside the scroll area.
      bodyEl.scrollTop += Math.round(s0.bottom - b0.bottom - s0.height * 0.55);
      const b = bodyEl.getBoundingClientRect();
      const s = swEl.getBoundingClientRect();
      const visTop = Math.max(s.top, b.top);
      const visBottom = Math.min(s.bottom, b.bottom);
      return {
        beforeChecked: swEl.checked,
        visH: visBottom - visTop,
        over: s.bottom - b.bottom,
        x: s.left + s.width / 2,
        y: (visTop + visBottom) / 2,
      };
    });
    assert.ok(swHit.visH >= 6 && swHit.over > 2, `expected half-visible switch, got ${JSON.stringify(swHit)}`);
    await page.mouse.click(swHit.x, swHit.y);
    const afterChecked = await page.locator('#scope-sheet input[name="strict_project_scope"]').isChecked();
    assert.equal(afterChecked, !swHit.beforeChecked, "half-visible strict switch must toggle on the first click");

    const btnHit = await page.evaluate(() => {
      const bodyEl = document.querySelector("#scope-sheet .scope-sheet-body");
      const btnEl = document.querySelector("#scope-sheet [data-scope-open-note]");
      const b0 = bodyEl.getBoundingClientRect();
      const r0 = btnEl.getBoundingClientRect();
      bodyEl.scrollTop += Math.round(r0.bottom - b0.bottom - r0.height * 0.5);
      const b = bodyEl.getBoundingClientRect();
      const r = btnEl.getBoundingClientRect();
      const visTop = Math.max(r.top, b.top);
      const visBottom = Math.min(r.bottom, b.bottom);
      return { visH: visBottom - visTop, over: r.bottom - b.bottom, x: r.left + r.width / 2, y: (visTop + visBottom) / 2 };
    });
    assert.ok(btnHit.visH >= 8 && btnHit.over > 2, `expected half-visible note button at 175% zoom, got ${JSON.stringify(btnHit)}`);
    await page.mouse.click(btnHit.x, btnHit.y);
    await page.waitForFunction(() => !document.getElementById("scope-sheet")?.open, { timeout: 2000 });
  });
});

test("R2 P1-2 & safe-area: virtual keyboard keeps focused instructions textarea fully visible across landscape, portrait, and foldables", async () => {
  const kbCases = [
    { name: "844x390-landscape", width: 844, height: 390, kbHeight: 190, expectHeadHidden: true },
    { name: "360x800-portrait", width: 360, height: 800, kbHeight: 500, expectHeadHidden: false },
    { name: "712x790-foldable", width: 712, height: 790, kbHeight: 490, expectHeadHidden: true },
    { name: "800x680-foldable", width: 800, height: 680, kbHeight: 380, expectHeadHidden: true },
  ];

  for (const c of kbCases) {
    await withDemo({ hash: "#/collie", width: c.width, height: c.height, mobile: true, lang: "zh" }, async (page) => {
      await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
      await page.locator("#duomu-menu [data-scope-sheet-open]").click();
      await page.locator('#scope-sheet[open] textarea[name="instructions"]').waitFor();

      // Safe-area contract: dialog itself never adds bottom padding (footer owns the single bottom safe-area inset).
      const sheetPadBot = await page.evaluate(() => getComputedStyle(document.getElementById("scope-sheet")).paddingBottom);
      assert.equal(sheetPadBot, "0px", `${c.name}: dialog.scope-sheet must keep padding-bottom: 0px to avoid double safe-area`);

      // 1) Focus instructions textarea first, then pop up keyboard (Android layout height shrink).
      await page.locator('#scope-sheet textarea[name="instructions"]').focus();
      await page.setViewportSize({ width: c.width, height: c.kbHeight });
      await page.waitForTimeout(200);

      const kbState = await page.evaluate(() => {
        const head = document.querySelector("#scope-sheet .scope-sheet-head");
        const body = document.querySelector("#scope-sheet .scope-sheet-body").getBoundingClientRect();
        const foot = document.querySelector("#scope-sheet .scopes-form-foot").getBoundingClientRect();
        const ta = document.querySelector('#scope-sheet textarea[name="instructions"]').getBoundingClientRect();
        const vis = Math.min(ta.bottom, body.bottom, foot.top) - Math.max(ta.top, body.top);
        return {
          kbOpen: document.documentElement.classList.contains("kb-open"),
          headDisplay: getComputedStyle(head).display,
          bodyH: Math.round(body.height),
          taH: Math.round(ta.height),
          vis: Math.round(vis),
          taTop: Math.round(ta.top),
          taBottom: Math.round(ta.bottom),
          bodyTop: Math.round(body.top),
          footTop: Math.round(foot.top),
          footBottom: Math.round(foot.bottom),
          vh: window.innerHeight,
        };
      });
      assert.equal(kbState.kbOpen, true, `${c.name}: html.kb-open should activate on keyboard shrink (${JSON.stringify(kbState)})`);
      assert.equal(
        kbState.headDisplay === "none",
        c.expectHeadHidden,
        `${c.name}: head visibility mismatch (${JSON.stringify(kbState)})`,
      );
      assert.ok(kbState.vis >= kbState.taH - 1, `${c.name}: focused textarea must stay fully visible after keyboard opens (${JSON.stringify(kbState)})`);
      assert.ok(kbState.footBottom <= kbState.vh + 1, `${c.name}: footer must remain inside viewport above keyboard (${JSON.stringify(kbState)})`);

      // 2) On 844x390 landscape, also verify focusing textarea while keyboard is ALREADY open reveals it fully,
      //    and closing the keyboard restores the header.
      if (c.name === "844x390-landscape") {
        await page.locator('#scope-sheet input[name="cwd"]').focus();
        await page.waitForTimeout(80);
        await page.locator('#scope-sheet textarea[name="instructions"]').focus();
        await page.waitForTimeout(120);
        const refocus = await page.evaluate(() => {
          const body = document.querySelector("#scope-sheet .scope-sheet-body").getBoundingClientRect();
          const foot = document.querySelector("#scope-sheet .scopes-form-foot").getBoundingClientRect();
          const ta = document.querySelector('#scope-sheet textarea[name="instructions"]').getBoundingClientRect();
          return { taH: Math.round(ta.height), vis: Math.round(Math.min(ta.bottom, body.bottom, foot.top) - Math.max(ta.top, body.top)) };
        });
        assert.ok(refocus.vis >= refocus.taH - 1, `landscape keyboard-already-open textarea must be fully visible (${JSON.stringify(refocus)})`);

        await page.setViewportSize({ width: c.width, height: c.height });
        await page.waitForTimeout(200);
        const restored = await page.evaluate(() => ({
          kbOpen: document.documentElement.classList.contains("kb-open"),
          headDisplay: getComputedStyle(document.querySelector("#scope-sheet .scope-sheet-head")).display,
        }));
        assert.equal(restored.kbOpen, false, "kb-open clears after keyboard closes");
        assert.notEqual(restored.headDisplay, "none", "sheet header restores after keyboard closes");
      }
    });
  }
});
