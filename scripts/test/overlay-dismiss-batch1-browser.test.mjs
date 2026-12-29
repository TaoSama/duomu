// Headless browser regressions for UI audit Batch 1 (Items 9, 17, 25) and R1 review fixes:
// - Item 17 / P1-1: Quick Scope Sheet pinned footer never covers keyboard-focused controls
//   across 844x390 (landscape mobile & desktop), 823x514 (1440x900 @ 175% zoom), 412x520, and 390x500
// - Item 9.3 / P2-2: "+" attach menu and pending list dismiss on Back without leaving #/collie
// - P2-1: Pending list Escape restores focus to [data-toggle-pending]
// Supports Chromium (default, CI) and WebKit (COLLIE_TEST_BROWSER=webkit).
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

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
    { name: "844x390-mobile", width: 844, height: 390, mobile: true, lang: "zh", theme: "light", minBtnH: 44, maxBtnH: 52 },
    { name: "844x390-desktop", width: 844, height: 390, mobile: false, lang: "zh", theme: "dark", minBtnH: 31, maxBtnH: 35 },
    { name: "823x514-zoom175", width: 823, height: 514, mobile: false, lang: "zh", theme: "light", minBtnH: 31, maxBtnH: 35 },
    { name: "412x520-mobile", width: 412, height: 520, mobile: true, lang: "en", theme: "dark", minBtnH: 44, maxBtnH: 52 },
    { name: "390x500-mobile", width: 390, height: 500, mobile: true, lang: "zh", theme: "light", minBtnH: 44, maxBtnH: 52 },
  ];

  for (const vp of cases) {
    await withDemo({ hash: "#/collie", ...vp }, async (page) => {
      await page.locator('#v-duomu [data-menu="duomu-menu"]').click();
      await page.locator("#duomu-menu [data-scope-sheet-open]").click();
      await page.locator("#scope-sheet[open] .scopes-form-foot").waitFor();

      // Footer is immediately visible without scrolling, opaque, and positioned below the scroll body.
      const init = await page.evaluate(() => {
        const body = document.querySelector("#scope-sheet .scope-sheet-body").getBoundingClientRect();
        const footEl = document.querySelector("#scope-sheet .scopes-form-foot");
        const foot = footEl.getBoundingClientRect();
        const save = footEl.querySelector("[data-scope-save]").getBoundingClientRect();
        return {
          bodyBottom: body.bottom,
          footTop: foot.top,
          footBottom: foot.bottom,
          saveH: save.height,
          footBg: getComputedStyle(footEl).backgroundColor,
          vh: window.innerHeight,
        };
      });
      assert.ok(init.footTop >= 0 && init.footBottom <= init.vh + 1, `${vp.name}: footer must be in view without scrolling (${JSON.stringify(init)})`);
      assert.notEqual(init.footBg, "rgba(0, 0, 0, 0)", `${vp.name}: footer background must be opaque`);
      assert.ok(
        init.saveH >= vp.minBtnH && init.saveH <= vp.maxBtnH,
        `${vp.name}: Save button height expected ${vp.minBtnH}-${vp.maxBtnH}px, got ${init.saveH}`,
      );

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
