// Headless Chromium browser geometry regressions for UI Audit Batch 3:
// - Item 13: iOS mobile inputs/textareas/selects/.composer-link-preview >= 16px
// - Item 16 + P1-1 + P1-3: safe-area insets (landscape code scroll gutter,
//   project scope sheet safe areas & keyboard lift, timer history, wb assistant,
//   file viewer, topic reader composer, tall sheet)
// - Item 23: workbench messages header >= 48px centered on mobile
// - Item 26: 375x667 English settings tabs single-row & horizontally scrollable
// - Item 27: prompt button editor & import sheets 100vw on mobile, compact on desktop
// - Item 28: document comment choice preview capped at exactly 2 lines
// - Item 36 + P1-2: timer weekday buttons single-row on 360/390 portrait,
//   tight gap & inline clock on 844x390 / 800x360 landscape, 32x32 on desktop
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const ORIGIN = "http://collie-test.local";
const UA = {
  ios: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Mobile/15E148 Safari/604.1",
  android: "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Mobile Safari/537.36",
};

let browser;

before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = createRequire(import.meta.url)(playwright);
  const options = { headless: true, args: ["--no-sandbox"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});

after(async () => {
  await browser?.close();
});

async function withDemo({
  width = 390,
  height = 844,
  os = null,
  safe = null,
  lang = "zh",
  theme = "light",
  hash = "#/collie",
} = {}, run) {
  const mobile = Boolean(os);
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: mobile ? 2 : 1,
    isMobile: mobile,
    hasTouch: mobile,
    ...(os ? { userAgent: UA[os] } : {}),
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    reducedMotion: "reduce",
    serviceWorkers: "block",
  });
  const errors = [];
  try {
    await context.route("**/*", (route) => route.abort());
    await installDemoRoute(context);
    await context.route(`${ORIGIN}/img/**`, (route) =>
      route.fulfill({ status: 200, contentType: "image/svg+xml", body: "<svg xmlns='http://www.w3.org/2000/svg'/>" })
    );
    await context.addInitScript(({ lg, th }) => {
      localStorage.setItem("duomu.lang", JSON.stringify(lg));
      localStorage.setItem("duomu.theme", JSON.stringify(th));
      localStorage.removeItem("duomu.skin");
    }, { lg: lang, th: theme });
    const page = await context.newPage();
    page.setDefaultTimeout(8000);
    page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
    page.on("console", (msg) => {
      if (msg.type() === "error" && !/Failed to load resource|ERR_|interactive-widget/.test(msg.text())) {
        errors.push(`console: ${msg.text()}`);
      }
    });
    if (safe) {
      const cdp = await context.newCDPSession(page);
      await cdp.send("Emulation.setSafeAreaInsetsOverride", {
        insets: {
          top: safe.top || 0,
          topMax: safe.top || 0,
          right: safe.right || 0,
          rightMax: safe.right || 0,
          bottom: safe.bottom || 0,
          bottomMax: safe.bottom || 0,
          left: safe.left || 0,
          leftMax: safe.left || 0,
        },
      });
    }
    await page.goto(`${ORIGIN}/?clean${hash}`, { waitUntil: "networkidle" });
    await page.locator("#app").waitFor({ state: "visible" });
    await run(page);
    assert.deepEqual(errors, [], `unexpected browser errors: ${errors.join("; ")}`);
  } finally {
    await context.close();
  }
}

test("item 13: iOS mobile fields and .composer-link-preview compute >= 16px while desktop stays unchanged", async () => {
  const safe = { top: 47, bottom: 34 };
  await withDemo({ width: 390, height: 844, os: "ios", safe, hash: "#/more" }, async (page) => {
    await page.locator(".mob-row", { hasText: "反馈" }).first().click();
    await page.locator("#feedback-description").waitFor({ state: "visible" });
    const res = await page.evaluate(() => ({
      platform: document.documentElement.dataset.mobilePlatform,
      fs: parseFloat(getComputedStyle(document.querySelector("#feedback-description")).fontSize),
    }));
    assert.equal(res.platform, "ios");
    assert.ok(res.fs >= 16, `iOS feedback textarea font-size >= 16px (got ${res.fs})`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe, hash: "#/auto/inbox" }, async (page) => {
    await page.locator(".inbox-open").first().click();
    await page.locator("#inbox-detail textarea").waitFor({ state: "visible" });
    const replyFs = await page.evaluate(() =>
      parseFloat(getComputedStyle(document.querySelector("#inbox-detail textarea")).fontSize)
    );
    assert.ok(replyFs >= 16, `iOS inbox reply textarea font-size >= 16px (got ${replyFs})`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe, hash: "#/auto/inbox" }, async (page) => {
    await page.locator(".inbox-open", { hasText: "灰度发布与回滚方案" }).first().click();
    await page.locator(".doc-editor textarea").waitFor({ state: "visible" });
    const doc = await page.evaluate(() => ({
      ta: parseFloat(getComputedStyle(document.querySelector(".doc-editor textarea")).fontSize),
      sel: parseFloat(getComputedStyle(document.querySelector("select.doc-thread-filter")).fontSize),
    }));
    assert.ok(doc.ta >= 16, `iOS doc comment textarea >= 16px (got ${doc.ta})`);
    assert.ok(doc.sel >= 16, `iOS doc thread filter select >= 16px (got ${doc.sel})`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe, hash: "#/collie" }, async (page) => {
    await page.locator("#super-input").waitFor({ state: "visible" });
    const main = await page.evaluate(() => {
      const ids = ["t-machine", "t-kind", "t-effort", "super-input"];
      const out = {};
      for (const id of ids) {
        const el = document.getElementById(id);
        out[id] = el ? parseFloat(getComputedStyle(el).fontSize) : null;
      }
      const ta = document.getElementById("super-input");
      const lp = document.querySelector("#super-composer .composer-link-preview");
      out.linkPreviewFs = lp ? parseFloat(getComputedStyle(lp).fontSize) : null;
      out.taLh = ta ? getComputedStyle(ta).lineHeight : null;
      out.lpLh = lp ? getComputedStyle(lp).lineHeight : null;
      return out;
    });
    for (const key of ["t-machine", "t-kind", "t-effort", "super-input", "linkPreviewFs"]) {
      assert.ok(main[key] >= 16, `iOS ${key} font-size >= 16px (got ${main[key]})`);
    }
    assert.equal(main.linkPreviewFs, main["super-input"], ".composer-link-preview font-size matches textarea");
    assert.equal(main.lpLh, main.taLh, ".composer-link-preview line-height matches textarea");
  });

  // Desktop must NOT be forced to 16px by the iOS rule.
  await withDemo({ width: 1440, height: 900, hash: "#/auto/inbox" }, async (page) => {
    await page.locator(".inbox-open", { hasText: "灰度发布与回滚方案" }).first().click();
    await page.locator("select.doc-thread-filter").waitFor({ state: "visible" });
    const selFs = await page.evaluate(() =>
      parseFloat(getComputedStyle(document.querySelector("select.doc-thread-filter")).fontSize)
    );
    assert.ok(selFs < 16, `desktop select.doc-thread-filter stays compact (<16px, got ${selFs})`);
  });
});

test("item 16: landscape safe areas for timer history, wb assistant, markdown file viewer, topic composer, and tall sheets", async () => {
  const landSafe = { left: 47, right: 47, bottom: 21 };

  await withDemo({ width: 844, height: 390, os: "ios", safe: landSafe, hash: "#/auto/timers" }, async (page) => {
    await page.locator("button", { hasText: "历史" }).first().click();
    await page.locator(".th-drawer .th-title").waitFor({ state: "visible" });
    await page.waitForFunction(() => Math.abs(document.querySelector(".th-drawer")?.getBoundingClientRect().left ?? 999) < 1);
    const m = await page.evaluate(() => {
      const dr = document.querySelector(".th-drawer").getBoundingClientRect();
      const tr = document.querySelector(".th-title").getBoundingClientRect();
      const cr = document.querySelector(".th-head .icon-btn").getBoundingClientRect();
      return { drL: dr.left, drR: dr.right, titleL: tr.left, closeR: cr.right };
    });
    assert.ok(m.drL <= 1 && m.drR >= 843, `timer history drawer covers viewport: ${JSON.stringify(m)}`);
    assert.ok(m.titleL >= 47, `timer history title clears left notch (${m.titleL})`);
    assert.ok(m.closeR <= 797, `timer history close button clears right notch (${m.closeR})`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", safe: landSafe, hash: "#/wb/_/modules" }, async (page) => {
    await page.locator("[data-wb-collage-ask]").first().click();
    await page.locator(".wb-assistant[open] .wb-assistant-title h3").waitFor({ state: "visible" });
    const m = await page.evaluate(() => {
      const dlg = document.querySelector(".wb-assistant[open]");
      const dr = dlg.getBoundingClientRect();
      const tr = dlg.querySelector(".wb-assistant-title h3").getBoundingClientRect();
      const cr = dlg.querySelector(".wb-assistant-head .icon-btn").getBoundingClientRect();
      const tar = dlg.querySelector("textarea").getBoundingClientRect();
      return { drL: dr.left, drR: dr.right, titleL: tr.left, closeR: cr.right, taL: tar.left };
    });
    assert.ok(m.drL <= 1 && m.drR >= 843, `wb assistant covers viewport: ${JSON.stringify(m)}`);
    assert.ok(m.titleL >= 47 && m.taL >= 47, `wb assistant content clears left notch: ${JSON.stringify(m)}`);
    assert.ok(m.closeR <= 797, `wb assistant close button clears right notch: ${JSON.stringify(m)}`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", safe: landSafe, hash: "#/collie" }, async (page) => {
    await page.locator("#super-thread a.fpath:not(.img-link)").first().waitFor({ state: "visible" });
    await page.evaluate(() => {
      const a = [...document.querySelectorAll("#super-thread a.fpath:not(.img-link)")].find((el) =>
        /perf-audit/.test(el.dataset.path || el.textContent)
      );
      a?.click();
    });
    await page.locator(".app.has-file #fv-body > *").first().waitFor({ state: "visible" });
    const m = await page.evaluate(() => {
      const pathCS = getComputedStyle(document.querySelector("#fv-path"));
      const bodyCS = getComputedStyle(document.querySelector("#fv-body"));
      const first = document.querySelector("#fv-body > *").getBoundingClientRect();
      return {
        pathPadL: parseFloat(pathCS.paddingLeft),
        pathPadR: parseFloat(pathCS.paddingRight),
        bodyPadL: parseFloat(bodyCS.paddingLeft),
        bodyPadR: parseFloat(bodyCS.paddingRight),
        firstL: first.left,
        firstR: first.right,
      };
    });
    assert.ok(m.pathPadL >= 47 && m.pathPadR >= 47, `file viewer path bar clears notches: ${JSON.stringify(m)}`);
    assert.ok(m.bodyPadL >= 47 && m.bodyPadR >= 47, `file viewer body clears notches: ${JSON.stringify(m)}`);
    assert.ok(m.firstL >= 47 && m.firstR <= 797.5, `markdown content inside safe area: ${JSON.stringify(m)}`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", safe: landSafe, hash: "#/collie" }, async (page) => {
    await page.locator(".pt-badge").first().click();
    await page.locator(".runpane .composer .cbox").waitFor({ state: "visible" });
    const cbox = await page.evaluate(() => {
      const r = document.querySelector(".runpane .composer .cbox").getBoundingClientRect();
      return { l: r.left, r: r.right, b: r.bottom };
    });
    assert.ok(cbox.l >= 47 && cbox.r <= 797.5, `landscape topic composer clears side notches: ${JSON.stringify(cbox)}`);
    assert.ok(cbox.b <= 390 - 21 + 0.5, `landscape topic composer clears bottom bar: ${JSON.stringify(cbox)}`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe: { top: 59, bottom: 34 }, hash: "#/collie" }, async (page) => {
    await page.locator(".pt-badge").first().click();
    await page.locator(".runpane .composer .cbox").waitFor({ state: "visible" });
    const cboxB = await page.evaluate(() => document.querySelector(".runpane .composer .cbox").getBoundingClientRect().bottom);
    assert.ok(cboxB <= 844 - 34 + 0.5, `portrait topic composer sits above home bar (bottom=${cboxB} <= 810)`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe: { top: 59, bottom: 34 }, hash: "#/auto/hooks" }, async (page) => {
    await page.locator(".ext-row", { hasText: "快捷按钮" }).first().click();
    await page.locator("[data-pb-new]").first().click();
    await page.locator("dialog.pb-editor-sheet[open]").waitFor({ state: "visible" });
    const sheetTop = await page.evaluate(() => {
      document.documentElement.style.setProperty("--vh", "600px");
      const top = document.querySelector("dialog.pb-editor-sheet[open]").getBoundingClientRect().top;
      document.documentElement.style.removeProperty("--vh");
      return top;
    });
    assert.ok(sheetTop >= 59 - 0.5, `tall mobile .sheet deducts top safe area (top=${sheetTop} >= 59)`);
  });
});

test("item 16 / P1-1: landscape code horizontal scroll covers left safe area behind sticky line numbers without leaking code", async () => {
  const landSafe = { left: 47, right: 47, bottom: 21 };
  await withDemo({ width: 844, height: 390, os: "ios", safe: landSafe, hash: "#/collie" }, async (page) => {
    await page.locator("#super-thread a.fpath:not(.img-link)").first().waitFor({ state: "visible" });
    await page.evaluate(() => {
      const a = [...document.querySelectorAll("#super-thread a.fpath:not(.img-link)")].find((el) =>
        /list\.go/.test(el.dataset.path || el.textContent)
      );
      a?.click();
    });
    await page.locator(".app.has-file #fv-body.is-code .fv-ln").first().waitFor({ state: "visible" });

    // Ensure soft-wrap is off, force a long code line, and scroll horizontally.
    const m = await page.evaluate(() => {
      const body = document.querySelector("#fv-body.is-code");
      body.classList.remove("wrap-on");
      const code = body.querySelector(".fv-code");
      if (code) code.style.minWidth = "1600px";
      body.scrollLeft = 300;
      const bodyCS = getComputedStyle(body);
      const ln = body.querySelector(".fv-ln");
      const lnRect = ln.getBoundingClientRect();
      const lnCS = getComputedStyle(ln);
      const lineText = body.querySelector(".fv-code-text");
      const textRect = lineText.getBoundingClientRect();
      return {
        scrollLeft: body.scrollLeft,
        bodyPadL: parseFloat(bodyCS.paddingLeft),
        bodyPadR: parseFloat(bodyCS.paddingRight),
        lnLeft: lnRect.left,
        lnRight: lnRect.right,
        lnPadL: parseFloat(lnCS.paddingLeft),
        lnBg: lnCS.backgroundColor,
        textLeft: textRect.left,
      };
    });

    assert.ok(m.scrollLeft >= 200, `code body scrolled horizontally (scrollLeft=${m.scrollLeft})`);
    assert.equal(m.bodyPadL, 0, `.fv-body.is-code left padding must be 0 so scrolled code cannot show left of sticky .fv-ln (got ${m.bodyPadL})`);
    assert.ok(m.bodyPadR >= 47, `.fv-body.is-code right padding clears right safe area (got ${m.bodyPadR})`);
    assert.ok(m.lnLeft <= 0.5, `sticky .fv-ln covers x=0..47 so no code peeks left of gutter (lnLeft=${m.lnLeft})`);
    assert.ok(m.lnPadL >= 55, `.fv-ln left padding shifts line numbers past 47px left safe area (lnPadL=${m.lnPadL})`);
    assert.ok(m.textLeft < m.lnRight, `scrolled code slides underneath sticky .fv-ln (${JSON.stringify(m)})`);
  });
});

test("item 16 / P1-3: project scope dialog respects landscape & portrait safe areas and drops bottom safe-area when keyboard opens", async () => {
  // Landscape 844x390 with L/R=47px, bottom=21px.
  await withDemo({ width: 844, height: 390, os: "ios", safe: { left: 47, right: 47, bottom: 21 }, hash: "#/collie" }, async (page) => {
    await page.locator('[data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator("dialog.scope-sheet[open] [data-scope-save]").waitFor({ state: "visible" });

    const land = await page.evaluate(() => {
      const dlg = document.querySelector("dialog.scope-sheet[open]");
      const body = dlg.querySelector(".scope-sheet-body");
      body.scrollTop = body.scrollHeight;
      const title = dlg.querySelector(".scope-sheet-head h3").getBoundingClientRect();
      const closeBtn = dlg.querySelector(".scope-sheet-head .icon-btn").getBoundingClientRect();
      const field = dlg.querySelector(".scope-sheet-body .pick, .scope-sheet-body input, .scope-sheet-body textarea").getBoundingClientRect();
      const save = dlg.querySelector("[data-scope-save]").getBoundingClientRect();
      const foot = dlg.querySelector(".scopes-form-foot");
      return {
        titleL: title.left,
        closeR: closeBtn.right,
        fieldL: field.left,
        fieldR: field.right,
        saveL: save.left,
        saveR: save.right,
        saveB: save.bottom,
        dlgPadB: parseFloat(getComputedStyle(dlg).paddingBottom),
        footPadB: foot ? parseFloat(getComputedStyle(foot).paddingBottom) : 0,
      };
    });
    assert.ok(land.titleL >= 47, `landscape scope title clears left notch (${land.titleL})`);
    assert.ok(land.closeR <= 797.5, `landscape scope close button clears right notch (${land.closeR})`);
    assert.ok(land.fieldL >= 47 && land.fieldR <= 797.5, `landscape scope field clears notches (${JSON.stringify(land)})`);
    assert.ok(land.saveL >= 47 && land.saveR <= 797.5, `landscape scope Save button clears notches (${JSON.stringify(land)})`);
    assert.ok(land.saveB <= 390 - 21 + 0.5, `landscape scope Save button clears home bar (saveB=${land.saveB} <= 369)`);
    assert.ok(390 - land.saveB <= 42, `landscape scope Save button avoids double bottom safe-area (${390 - land.saveB}px)`);

    // Keyboard open: dialog lifts above keyboard and drops bottom safe-area padding.
    const landKb = await page.evaluate(() => {
      document.documentElement.style.setProperty("--vh", "181px");
      document.documentElement.style.setProperty("--vtop", "0px");
      document.documentElement.classList.add("kb-open");
      const dlg = document.querySelector("dialog.scope-sheet[open]");
      const body = dlg.querySelector(".scope-sheet-body");
      const foot = dlg.querySelector(".scopes-form-foot");
      return {
        bottom: dlg.getBoundingClientRect().bottom,
        dlgPadB: parseFloat(getComputedStyle(dlg).paddingBottom),
        bodyPadB: body ? parseFloat(getComputedStyle(body).paddingBottom) : 0,
        footPadB: foot ? parseFloat(getComputedStyle(foot).paddingBottom) : 0,
      };
    });
    assert.ok(landKb.bottom <= 182, `landscape scope dialog lifts above keyboard (bottom=${landKb.bottom})`);
    assert.equal(landKb.dlgPadB, 0, `landscape .kb-open dialog has no bottom safe-area gap (dlgPadB=${landKb.dlgPadB})`);
    assert.ok(landKb.bodyPadB <= 16, `landscape .kb-open body drops bottom safe-area gap (bodyPadB=${landKb.bodyPadB})`);
    assert.ok(landKb.footPadB <= 12, `landscape .kb-open footer drops bottom safe-area gap (footPadB=${landKb.footPadB})`);
  });

  // Portrait 390x844 with top=59px, bottom=34px.
  await withDemo({ width: 390, height: 844, os: "ios", safe: { top: 59, bottom: 34 }, hash: "#/collie" }, async (page) => {
    await page.locator('[data-menu="duomu-menu"]').click();
    await page.locator("#duomu-menu [data-scope-sheet-open]").click();
    await page.locator("dialog.scope-sheet[open] [data-scope-save]").waitFor({ state: "visible" });

    const port = await page.evaluate(() => {
      const dlg = document.querySelector("dialog.scope-sheet[open]");
      const body = dlg.querySelector(".scope-sheet-body");
      body.scrollTop = body.scrollHeight;
      const save = dlg.querySelector("[data-scope-save]").getBoundingClientRect();
      return {
        dlgTop: dlg.getBoundingClientRect().top,
        saveB: save.bottom,
      };
    });
    assert.ok(port.dlgTop >= 59 - 0.5, `portrait scope dialog stays below status bar (top=${port.dlgTop})`);
    assert.ok(port.saveB <= 844 - 34 + 0.5, `portrait scope Save button sits above home bar (saveB=${port.saveB} <= 810)`);
    assert.ok(844 - port.saveB <= 55, `portrait scope Save button avoids double bottom safe-area (${844 - port.saveB}px)`);

    const portKb = await page.evaluate(() => {
      document.documentElement.style.setProperty("--vh", "378px");
      document.documentElement.style.setProperty("--vtop", "0px");
      document.documentElement.classList.add("kb-open");
      const dlg = document.querySelector("dialog.scope-sheet[open]");
      const body = dlg.querySelector(".scope-sheet-body");
      const foot = dlg.querySelector(".scopes-form-foot");
      const r = dlg.getBoundingClientRect();
      return {
        top: r.top,
        bottom: r.bottom,
        dlgPadB: parseFloat(getComputedStyle(dlg).paddingBottom),
        bodyPadB: body ? parseFloat(getComputedStyle(body).paddingBottom) : 0,
        footPadB: foot ? parseFloat(getComputedStyle(foot).paddingBottom) : 0,
      };
    });
    assert.ok(portKb.top >= 59 - 0.5, `portrait keyboard-lifted scope dialog clears top safe area (top=${portKb.top})`);
    assert.ok(portKb.bottom <= 379, `portrait keyboard-lifted scope dialog sits above keyboard (bottom=${portKb.bottom})`);
    assert.equal(portKb.dlgPadB, 0, `portrait .kb-open dialog has no bottom safe-area gap (dlgPadB=${portKb.dlgPadB})`);
    assert.ok(portKb.bodyPadB <= 16, `portrait .kb-open body drops bottom safe-area gap (bodyPadB=${portKb.bodyPadB})`);
    assert.ok(portKb.footPadB <= 12, `portrait .kb-open footer drops bottom safe-area gap (footPadB=${portKb.footPadB})`);
  });
});

test("item 23: workbench messages header is >= 48px and vertically centered on mobile", async () => {
  for (const cfg of [
    { width: 360, height: 800, os: "android", lang: "zh" },
    { width: 390, height: 844, os: "ios", safe: { top: 47, bottom: 34 }, lang: "en", theme: "dark" },
  ]) {
    await withDemo({ ...cfg, hash: "#/wb/_/messages" }, async (page) => {
      await page.locator("#v-wb.wb-messages-open .wb-head #wb-name").waitFor({ state: "visible" });
      const m = await page.evaluate(() => {
        const hr = document.querySelector("#v-wb .wb-head").getBoundingClientRect();
        const nr = document.querySelector("#wb-name").getBoundingClientRect();
        return { h: hr.height, topGap: nr.top - hr.top, botGap: hr.bottom - nr.bottom };
      });
      assert.ok(m.h >= 47.5, `wb messages header >= 48px on ${cfg.width}x${cfg.height} (got ${m.h})`);
      assert.ok(Math.abs(m.topGap - m.botGap) <= 2, `wb messages title vertically centered: ${JSON.stringify(m)}`);
    });
  }
});

test("item 26: 375x667 English settings tabs stay single-row and scroll horizontally to Shortcuts", async () => {
  await withDemo({ width: 375, height: 667, os: "ios", lang: "en", hash: "#/settings/general" }, async (page) => {
    await page.locator("#settings-tabs a").first().waitFor({ state: "visible" });
    const m = await page.evaluate(() => {
      const nav = document.querySelector("#settings-tabs");
      const links = [...nav.querySelectorAll("a")].map((a) => {
        const r = a.getBoundingClientRect();
        const range = document.createRange();
        range.selectNodeContents(a);
        const lines = new Set([...range.getClientRects()].map((cr) => Math.round(cr.top))).size;
        return { text: a.textContent.trim(), top: r.top, lines };
      });
      nav.scrollLeft = nav.scrollWidth;
      const scrolled = nav.scrollLeft;
      const shortcuts = [...nav.querySelectorAll("a")].find((a) => /Shortcuts/i.test(a.textContent));
      const sr = shortcuts?.getBoundingClientRect();
      const nr = nav.getBoundingClientRect();
      return {
        links,
        canScroll: scrolled > 0,
        shortcutsVisible: Boolean(sr && sr.left >= nr.left - 1 && sr.right <= nr.right + 1),
      };
    });
    assert.ok(m.links.length >= 4, "settings tabs rendered");
    const tops = m.links.map((l) => l.top);
    assert.ok(Math.max(...tops) - Math.min(...tops) <= 1, `all tabs on one row: ${JSON.stringify(m.links)}`);
    for (const l of m.links) {
      assert.equal(l.lines, 1, `tab "${l.text}" does not wrap onto 2 lines`);
    }
    assert.equal(m.canScroll, true, "settings tabs scroll horizontally on 375px English");
    assert.equal(m.shortcutsVisible, true, "scrolling reaches Shortcuts tab");
  });
});

test("item 27: prompt button editor and import sheets span 100vw on mobile while staying compact on desktop", async () => {
  await withDemo({ width: 390, height: 844, os: "ios", safe: { top: 47, bottom: 34 }, hash: "#/auto/hooks" }, async (page) => {
    await page.locator(".ext-row", { hasText: "快捷按钮" }).first().click();
    await page.locator("[data-pb-new]").first().click();
    await page.locator("dialog.pb-editor-sheet[open]").waitFor({ state: "visible" });
    const ed = await page.evaluate(() => {
      const r = document.querySelector("dialog.pb-editor-sheet[open]").getBoundingClientRect();
      return { l: r.left, w: r.width };
    });
    assert.ok(ed.l <= 1 && ed.w >= 389, `mobile pb-editor-sheet is 100vw: ${JSON.stringify(ed)}`);

    await page.keyboard.press("Escape");
    await page.locator("[data-pb-import-open]").first().click();
    await page.locator("dialog.pb-import-sheet[open]").waitFor({ state: "visible" });
    const imp = await page.evaluate(() => {
      const r = document.querySelector("dialog.pb-import-sheet[open]").getBoundingClientRect();
      return { l: r.left, w: r.width };
    });
    assert.ok(imp.l <= 1 && imp.w >= 389, `mobile pb-import-sheet is 100vw: ${JSON.stringify(imp)}`);
  });

  await withDemo({ width: 1440, height: 900, hash: "#/auto/hooks" }, async (page) => {
    await page.locator(".ext-row", { hasText: "快捷按钮" }).first().click();
    await page.locator("[data-pb-new]").first().click();
    await page.locator("dialog.pb-editor-sheet[open]").waitFor({ state: "visible" });
    const w = await page.evaluate(() => document.querySelector("dialog.pb-editor-sheet[open]").getBoundingClientRect().width);
    assert.ok(w <= 685, `desktop pb-editor-sheet stays compact (got ${w})`);
  });
});

test("item 28: document comment choice preview caps height to exactly two lines", async () => {
  await withDemo({ width: 390, height: 844, os: "ios", safe: { top: 47, bottom: 34 }, hash: "#/auto/inbox" }, async (page) => {
    await page.locator(".inbox-open", { hasText: "灰度发布与回滚方案" }).first().click();
    await page.locator(".doc-choice > span").first().waitFor({ state: "visible" });
    const spans = await page.evaluate(() => {
      const first = document.querySelector(".doc-choice > span");
      if (first) {
        first.textContent = "这是一段非常长的评论预览文字用于验证最多只显示完整两行而不会露出第三行的上半截边缘内容溢出截断效果检查";
      }
      return [...document.querySelectorAll(".doc-choice > span")].map((sp) => {
        const cs = getComputedStyle(sp);
        const lh = parseFloat(cs.lineHeight);
        return {
          h: sp.getBoundingClientRect().height,
          maxH: parseFloat(cs.maxHeight),
          twoLines: lh * 2,
        };
      });
    });
    assert.ok(spans.length > 0, "document choice previews rendered");
    for (const sp of spans) {
      assert.ok(Number.isFinite(sp.maxH), `.doc-choice > span sets explicit max-height (got ${sp.maxH})`);
      assert.ok(sp.h <= sp.twoLines + 1, `choice preview height ${sp.h} <= two lines ${sp.twoLines}`);
    }
  });
});

test("item 36 / P1-2: timer weekday buttons stay single-row on portrait, keep tight gap & inline clock on landscape, and stay 32px on desktop", async () => {
  // Portrait 360x800 and 390x844: 7 buttons in 1 row, no horizontal overflow.
  for (const cfg of [
    { width: 360, height: 800, os: "android" },
    { width: 390, height: 844, os: "ios" },
  ]) {
    await withDemo({ ...cfg, hash: "#/auto/timers" }, async (page) => {
      await page.locator(".tm-mode button").nth(2).click();
      await page.locator('.tm-days[data-days="weekly"] button').first().waitFor({ state: "visible" });
      const m = await page.evaluate(() => {
        const btns = [...document.querySelectorAll('.tm-days[data-days="weekly"] button')].map((b) => {
          const r = b.getBoundingClientRect();
          return { top: r.top, w: r.width, h: r.height };
        });
        return {
          btns,
          overflowX: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        };
      });
      assert.equal(m.btns.length, 7);
      const tops = m.btns.map((b) => b.top);
      assert.ok(Math.max(...tops) - Math.min(...tops) <= 1, `portrait ${cfg.width}px weekdays in 1 row: ${JSON.stringify(m.btns)}`);
      assert.ok(m.overflowX <= 1, `portrait ${cfg.width}px no horizontal overflow (${m.overflowX})`);
      for (const b of m.btns) {
        assert.ok(b.w >= 30 && b.w <= 45, `portrait ${cfg.width}px weekday width reasonable (${b.w})`);
      }
    });
  }

  // Landscape 844x390 (iOS) and 800x360 (Android): tight 4px gap (not stretched), clock stays on same row.
  for (const cfg of [
    { width: 844, height: 390, os: "ios", safe: { left: 47, right: 47, bottom: 21 } },
    { width: 800, height: 360, os: "android" },
  ]) {
    await withDemo({ ...cfg, hash: "#/auto/timers" }, async (page) => {
      await page.locator(".tm-mode button").nth(2).click();
      await page.locator('.tm-days[data-days="weekly"] button').first().waitFor({ state: "visible" });
      const weekly = await page.evaluate(() => {
        const btns = [...document.querySelectorAll('.tm-days[data-days="weekly"] button')].map((b) => {
          const r = b.getBoundingClientRect();
          return { left: r.left, right: r.right, top: r.top, w: r.width, h: r.height };
        });
        const gaps = [];
        for (let i = 1; i < btns.length; i++) gaps.push(btns[i].left - btns[i - 1].right);
        const clock = document.querySelector('#timer-form input[name="clock"]')?.getBoundingClientRect();
        return {
          btns,
          maxGap: Math.max(...gaps),
          clockTop: clock?.top ?? null,
          day0Top: btns[0]?.top ?? null,
        };
      });
      assert.equal(weekly.btns.length, 7);
      assert.ok(weekly.maxGap <= 8, `landscape ${cfg.width}x${cfg.height} weekday gap <= 8px (got ${weekly.maxGap})`);
      assert.ok(
        weekly.clockTop !== null && Math.abs(weekly.clockTop - weekly.day0Top) <= 10,
        `landscape ${cfg.width}x${cfg.height} clock stays on same row as weekdays (${JSON.stringify({ clockTop: weekly.clockTop, day0Top: weekly.day0Top })})`
      );

      // Custom mode also keeps tight gap (not stretched across viewport).
      await page.locator(".tm-mode button").nth(5).click();
      await page.locator('.tm-days[data-days="custom"] button').first().waitFor({ state: "visible" });
      const customMaxGap = await page.evaluate(() => {
        const btns = [...document.querySelectorAll('.tm-days[data-days="custom"] button')].map((b) => b.getBoundingClientRect());
        let max = 0;
        for (let i = 1; i < btns.length; i++) max = Math.max(max, btns[i].left - btns[i - 1].right);
        return max;
      });
      assert.ok(customMaxGap <= 8, `landscape ${cfg.width}x${cfg.height} custom weekday gap <= 8px (got ${customMaxGap})`);
    });
  }

  // Desktop 1440x900: weekday buttons stay compact 32x32px.
  await withDemo({ width: 1440, height: 900, hash: "#/auto/timers" }, async (page) => {
    await page.locator(".tm-mode button").nth(2).click();
    await page.locator('.tm-days[data-days="weekly"] button').first().waitFor({ state: "visible" });
    const r = await page.evaluate(() => {
      const b = document.querySelector('.tm-days[data-days="weekly"] button').getBoundingClientRect();
      return { w: Math.round(b.width), h: Math.round(b.height) };
    });
    assert.ok(r.w <= 34 && r.h <= 34, `desktop weekday buttons stay 32x32px (got ${r.w}x${r.h})`);
  });
});
