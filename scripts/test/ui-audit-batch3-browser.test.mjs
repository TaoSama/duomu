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
    await page.waitForFunction(() => {
      const dr = document.querySelector(".th-drawer")?.getBoundingClientRect();
      const rail = document.getElementById("mob-tabbar")?.getBoundingClientRect();
      return dr && rail && Math.abs(dr.left - rail.right) <= 1;
    });
    const m = await page.evaluate(() => {
      const dr = document.querySelector(".th-drawer").getBoundingClientRect();
      const rail = document.getElementById("mob-tabbar").getBoundingClientRect();
      const tr = document.querySelector(".th-title").getBoundingClientRect();
      const cr = document.querySelector(".th-head .icon-btn").getBoundingClientRect();
      return { drL: dr.left, drR: dr.right, railR: rail.right, titleL: tr.left, closeR: cr.right };
    });
    assert.ok(Math.abs(m.drL - m.railR) <= 1 && m.drR >= 843, `timer history drawer clears landscape rail and spans viewport: ${JSON.stringify(m)}`);
    assert.ok(m.titleL >= m.railR && m.titleL <= m.railR + 24, `timer history title clears rail without double left notch (${JSON.stringify(m)})`);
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

const FV_LAND_SAFE = { left: 47, right: 47, bottom: 21 };
const FV_PORT_SAFE = { top: 59, bottom: 34 };
const fvDiffMarkup = () => {
  const longX = "x".repeat(160);
  const longY = "y".repeat(160);
  const longZ = "z".repeat(160);
  return (
    `<div class="fv-code fv-diff fv-ln-d3"><pre class="fv-pre"><code>` +
    `<span class="fv-diff-row is-ctx"><span class="fv-diff-ln old">118</span><span class="fv-diff-ln new">118</span><span class="fv-diff-sign"> </span><span class="fv-diff-text">${longX}</span></span>` +
    `<span class="fv-diff-row is-del"><span class="fv-diff-ln old">119</span><span class="fv-diff-ln new" data-del-ln="119"></span><span class="fv-diff-sign">-</span><span class="fv-diff-text">${longY}</span></span>` +
    `<span class="fv-diff-row is-add"><span class="fv-diff-ln old"></span><span class="fv-diff-ln new">119</span><span class="fv-diff-sign">+</span><span class="fv-diff-text">${longZ}</span></span>` +
    `</code></pre></div>`
  );
};
const FV_LARGE_MARKUP =
  `<pre class="fv-pre fv-large">${"const sampleLine = 'large-file-payload-for-safe-area-check';\n".repeat(4)}</pre>` +
  `<p class="fv-note">只显示前 1 MB</p>`;
const FV_SVG_URI = `data:image/svg+xml,${encodeURIComponent("<svg xmlns='http://www.w3.org/2000/svg' width='1200' height='600'><rect width='1200' height='600' fill='#444'/></svg>")}`;
const FV_IMG_MARKUP =
  `<div class="fv-img"><div class="fv-img-stage" tabindex="0"><img alt="preview" src="${FV_SVG_URI}"></div>` +
  `<button type="button" class="btn small fv-zoom" aria-pressed="false"><span>1x</span></button></div>`;

async function openDrawerCodeFile(page, pattern = /list\.go/) {
  await page.locator("#super-thread a.fpath:not(.img-link)").first().waitFor({ state: "visible" });
  await page.evaluate((src) => {
    const re = new RegExp(src);
    const a = [...document.querySelectorAll("#super-thread a.fpath:not(.img-link)")].find((el) =>
      re.test(el.dataset.path || el.textContent)
    );
    a?.click();
  }, pattern.source);
  await page.locator(".app.has-file #fv-body.is-code .fv-ln").first().waitFor({ state: "visible" });
}

test("item 16 / file viewer code: drawer (landscape/portrait, wrap on/off, scroll) and standalone page gutter width", async () => {
  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/collie" }, async (page) => {
    await openDrawerCodeFile(page);
    const code = await page.evaluate(() => {
      const textLeft = (el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        return range.getBoundingClientRect().left;
      };
      const body = document.querySelector("#fv-body.is-code");
      body.classList.remove("wrap-on");
      const codeEl = body.querySelector(".fv-code");
      if (codeEl) codeEl.style.minWidth = "1600px";
      body.scrollLeft = 300;
      const bodyRect = body.getBoundingClientRect();
      const scrollportLeft = bodyRect.left + body.clientLeft;
      const ln = body.querySelector(".fv-ln");
      const lnRect = ln.getBoundingClientRect();
      const bodyCS = getComputedStyle(body);
      const unwrapped = {
        scrollLeft: body.scrollLeft,
        scrollportLeft,
        lnLeft: lnRect.left,
        lnTextLeft: textLeft(ln),
        bodyPadR: parseFloat(bodyCS.paddingRight),
      };
      if (codeEl) codeEl.style.minWidth = "";
      body.scrollLeft = 0;
      body.classList.add("wrap-on");
      const wrappedRect = codeEl.getBoundingClientRect();
      body.classList.remove("wrap-on");
      return { unwrapped, wrappedL: wrappedRect.left, wrappedR: wrappedRect.right };
    });
    assert.ok(code.unwrapped.scrollLeft >= 200, `code scrolled horizontally (${code.unwrapped.scrollLeft})`);
    assert.ok(code.unwrapped.lnTextLeft >= 47, `landscape code line number clears 47px left notch (${code.unwrapped.lnTextLeft})`);
    assert.ok(
      code.unwrapped.lnLeft <= code.unwrapped.scrollportLeft + 0.5,
      `no scrollport gap left of sticky .fv-ln where scrolled code could peek (${JSON.stringify(code.unwrapped)})`
    );
    assert.ok(code.unwrapped.bodyPadR >= 47, `landscape code clears right notch (${code.unwrapped.bodyPadR})`);
    assert.ok(code.wrappedL >= 47 && code.wrappedR <= 797.5, `landscape wrap-on code inside [47, 797]: ${JSON.stringify(code)}`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe: FV_PORT_SAFE, hash: "#/collie" }, async (page) => {
    await openDrawerCodeFile(page);
    const port = await page.evaluate(() => {
      const body = document.querySelector("#fv-body.is-code");
      const codeEl = body.querySelector(".fv-code");
      if (codeEl) codeEl.style.minWidth = "1200px";
      body.scrollLeft = 200;
      const ln = body.querySelector(".fv-ln").getBoundingClientRect();
      const headPadT = parseFloat(getComputedStyle(document.querySelector(".fv-head")).paddingTop);
      return { clientLeft: body.clientLeft, lnLeft: ln.left, lnWidth: ln.width, headPadT };
    });
    assert.equal(port.clientLeft, 0, `portrait code viewer adds no left border (${port.clientLeft})`);
    assert.ok(port.lnLeft <= 0.5 && port.lnWidth <= 45, `portrait code gutter stays compact: ${JSON.stringify(port)}`);
    assert.ok(port.headPadT >= 59, `portrait file viewer header clears top safe area (${port.headPadT})`);
  });

  // Standalone file page (#/file?path=list.go) in iPhone landscape: .fv-ln must stay ~34px (not 81px).
  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/file?path=list.go" }, async (page) => {
    await page.locator("#rv-body .rv-code-card .fv-ln").first().waitFor({ state: "visible" });
    const standalone = await page.evaluate(() => {
      const card = document.querySelector("#rv-body .rv-code-card");
      const codeEl = card.querySelector(".fv-code");
      if (codeEl) codeEl.style.minWidth = "1600px";
      card.scrollLeft = 300;
      const cardRect = card.getBoundingClientRect();
      const lnRect = card.querySelector(".fv-ln").getBoundingClientRect();
      return {
        cardL: cardRect.left,
        cardR: cardRect.right,
        lnW: lnRect.width,
        lnLeft: lnRect.left,
        scrollportLeft: cardRect.left + card.clientLeft,
      };
    });
    assert.ok(standalone.cardL >= 47 && standalone.cardR <= 797.5, `standalone code card clears notches: ${JSON.stringify(standalone)}`);
    assert.ok(standalone.lnW <= 45, `standalone code .fv-ln does not double-add 47px left safe-area (width=${standalone.lnW})`);
    assert.ok(standalone.lnLeft <= standalone.scrollportLeft + 0.5, `standalone code .fv-ln stays flush with card scrollport`);
  });
});

test("item 16 / file viewer diff: drawer & standalone page clear left notch without scroll leak (wrap on/off)", async () => {
  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/collie" }, async (page) => {
    await openDrawerCodeFile(page);
    const diff = await page.evaluate((html) => {
      const textLeft = (el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        return range.getBoundingClientRect().left;
      };
      const body = document.querySelector("#fv-body");
      body.className = "fv-body is-code";
      body.innerHTML = html;
      body.scrollLeft = 300;
      const bodyRect = body.getBoundingClientRect();
      const scrollportLeft = bodyRect.left + body.clientLeft;
      const oldLn = body.querySelector(".fv-diff-ln.old");
      const oldRect = oldLn.getBoundingClientRect();
      const unwrapped = {
        scrollLeft: body.scrollLeft,
        scrollportLeft,
        oldLeft: oldRect.left,
        oldTextLeft: textLeft(oldLn),
      };
      body.scrollLeft = 0;
      body.classList.add("wrap-on");
      const rowRect = body.querySelector(".fv-diff-row").getBoundingClientRect();
      body.classList.remove("wrap-on");
      return { unwrapped, wrappedL: rowRect.left, wrappedR: rowRect.right };
    }, fvDiffMarkup());
    assert.ok(diff.unwrapped.scrollLeft >= 200, `diff scrolled horizontally (${diff.unwrapped.scrollLeft})`);
    assert.ok(diff.unwrapped.oldTextLeft >= 47, `landscape diff old line number clears 47px left notch (${diff.unwrapped.oldTextLeft})`);
    assert.ok(
      diff.unwrapped.oldLeft <= diff.unwrapped.scrollportLeft + 0.5,
      `no scrollport gap left of sticky diff gutter (${JSON.stringify(diff.unwrapped)})`
    );
    assert.ok(diff.wrappedL >= 47 && diff.wrappedR <= 797.5, `landscape wrap-on diff inside [47, 797]: ${JSON.stringify(diff)}`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/file?path=list.go" }, async (page) => {
    await page.locator("#rv-body .rv-code-card").waitFor({ state: "visible" });
    const diffOldTextL = await page.evaluate((html) => {
      const card = document.querySelector("#rv-body .rv-code-card");
      card.innerHTML = html;
      card.scrollLeft = 300;
      const oldLn = card.querySelector(".fv-diff-ln.old");
      const range = document.createRange();
      range.selectNodeContents(oldLn);
      return range.getBoundingClientRect().left;
    }, fvDiffMarkup());
    assert.ok(diffOldTextL >= 47, `standalone diff old line number clears left notch (${diffOldTextL})`);
  });
});

test("item 16 / file viewer large file & notice: drawer & standalone page clear left notch (wrap on/off)", async () => {
  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/collie" }, async (page) => {
    await openDrawerCodeFile(page);
    const large = await page.evaluate((html) => {
      const textLeft = (el) => {
        const range = document.createRange();
        range.selectNodeContents(el);
        return range.getBoundingClientRect().left;
      };
      const body = document.querySelector("#fv-body");
      body.className = "fv-body is-code";
      body.innerHTML = html;
      body.scrollLeft = 0;
      const pre = body.querySelector(".fv-pre.fv-large");
      const note = body.querySelector(".fv-note");
      const unwrappedPreL = textLeft(pre);
      const noteL = textLeft(note);
      body.classList.add("wrap-on");
      const wrappedPre = pre.getBoundingClientRect();
      body.classList.remove("wrap-on");
      return { unwrappedPreL, noteL, wrappedL: wrappedPre.left, wrappedR: wrappedPre.right };
    }, FV_LARGE_MARKUP);
    assert.ok(large.unwrappedPreL >= 47, `landscape large-file text clears 47px left notch (${large.unwrappedPreL})`);
    assert.ok(large.noteL >= 47, `landscape large-file truncation notice clears 47px left notch (${large.noteL})`);
    assert.ok(large.wrappedL >= 47 && large.wrappedR <= 797.5, `landscape wrap-on large file inside [47, 797]: ${JSON.stringify(large)}`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/file?path=list.go" }, async (page) => {
    await page.locator("#rv-body .rv-code-card").waitFor({ state: "visible" });
    const largeTextL = await page.evaluate((html) => {
      const card = document.querySelector("#rv-body .rv-code-card");
      card.innerHTML = html;
      const range = document.createRange();
      range.selectNodeContents(card.querySelector(".fv-pre.fv-large"));
      return range.getBoundingClientRect().left;
    }, FV_LARGE_MARKUP);
    assert.ok(largeTextL >= 47, `standalone large file clears left notch (${largeTextL})`);
  });
});

test("item 16 / file viewer markdown & image: drawer & standalone page clear notches and home bar (landscape/portrait)", async () => {
  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/file?path=perf-audit-v1.4.md" }, async (page) => {
    await page.locator("#rv-body .rv-md").waitFor({ state: "visible" });
    const md = await page.evaluate((svgUri) => {
      const h1 = document.querySelector("#v-file .rv-name-row h1").getBoundingClientRect();
      const acts = document.querySelector("#v-file .rv-actions").getBoundingClientRect();
      const body = document.querySelector("#rv-body .rv-md").getBoundingClientRect();
      const rvBody = document.querySelector("#rv-body");
      rvBody.innerHTML = `<div class="rv-img"><img alt="preview" src="${svgUri}"></div>`;
      const img = rvBody.querySelector(".rv-img img").getBoundingClientRect();
      return { h1L: h1.left, actsR: acts.right, bodyL: body.left, bodyR: body.right, imgL: img.left, imgR: img.right };
    }, FV_SVG_URI);
    assert.ok(md.h1L >= 47 && md.actsR <= 797.5, `standalone markdown header clears notches: ${JSON.stringify(md)}`);
    assert.ok(md.bodyL >= 47 && md.bodyR <= 797.5, `standalone markdown content clears notches: ${JSON.stringify(md)}`);
    assert.ok(md.imgL >= 47 && md.imgR <= 797.5, `standalone image clears notches: ${JSON.stringify(md)}`);
  });

  await withDemo({ width: 844, height: 390, os: "ios", safe: FV_LAND_SAFE, hash: "#/collie" }, async (page) => {
    await openDrawerCodeFile(page);
    const img = await page.evaluate((html) => {
      const body = document.querySelector("#fv-body");
      body.className = "fv-body";
      body.innerHTML = html;
      const pic = body.querySelector(".fv-img-stage img").getBoundingClientRect();
      const zoom = body.querySelector(".fv-zoom").getBoundingClientRect();
      return { picL: pic.left, picR: pic.right, zoomR: zoom.right, zoomB: zoom.bottom };
    }, FV_IMG_MARKUP);
    assert.ok(img.picL >= 47 && img.picR <= 797.5, `landscape drawer image clears notches: ${JSON.stringify(img)}`);
    assert.ok(img.zoomR <= 797.5 && img.zoomB <= 390 - 21 + 0.5, `landscape drawer zoom pill clears notches & home bar: ${JSON.stringify(img)}`);
  });

  await withDemo({ width: 390, height: 844, os: "ios", safe: FV_PORT_SAFE, hash: "#/collie" }, async (page) => {
    await openDrawerCodeFile(page);
    const zoomB = await page.evaluate((html) => {
      const body = document.querySelector("#fv-body");
      body.className = "fv-body";
      body.innerHTML = html;
      return body.querySelector(".fv-zoom").getBoundingClientRect().bottom;
    }, FV_IMG_MARKUP);
    assert.ok(zoomB <= 844 - 34 + 0.5, `portrait drawer image zoom pill clears 34px home bar (${zoomB})`);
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
