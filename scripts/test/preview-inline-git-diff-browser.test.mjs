// Real-browser E2E regression tests for in-place Git diff toggling inside the
// file preview drawer (#file-view) and standalone wide reader (#/file -> #v-file),
// across 1440/720/390 viewports, light/dark themes, zh/en live locale switching,
// keyboard accessibility, and strict CSP-safe DOM invariants.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");

let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

const SAMPLE_MODIFIED_BODY = Array.from({ length: 80 }, (_, i) => {
  const n = i + 1;
  if (n === 12) return "func openFileDiff(ctx context.Context, path string) (*fileDiffResult, error) { // " + "longHorizontalSegment_".repeat(12);
  if (n === 13) return "\tif path == \"\" { return nil, errInvalidPath }";
  if (n === 14) return "\treturn computeSafeDiff(ctx, path)";
  return `// line ${n}: preview inline diff verification fixture payload`;
}).join("\n") + "\n";

const SAMPLE_MODIFIED_PATCH = [
  "--- a/internal/duomu/files.go",
  "+++ b/internal/duomu/files.go",
  "@@ -10,6 +10,10 @@ package duomu",
  " // line 10: preview inline diff verification fixture payload",
  " // line 11: preview inline diff verification fixture payload",
  "-func openFileOld(path string) error {",
  "-\treturn nil",
  "+func openFileDiff(ctx context.Context, path string) (*fileDiffResult, error) { // " + "longHorizontalSegment_".repeat(12),
  "+\tif path == \"\" { return nil, errInvalidPath }",
  "+\treturn computeSafeDiff(ctx, path)",
  "+}",
  "+// extra line 1",
  "+// extra line 2",
  " // line 15: preview inline diff verification fixture payload",
  "@@ -50,4 +54,5 @@ package duomu",
  " // line 50: preview inline diff verification fixture payload",
  "-// old footer comment",
  "+// updated footer comment A",
  "+// updated footer comment B",
  " // line 52: preview inline diff verification fixture payload",
  "",
].join("\n");

const SAMPLE_UNTRACKED_BODY = "package duomu\n\nfunc newHelper() string {\n\treturn \"ok\"\n}\n";
const SAMPLE_UNTRACKED_PATCH = [
  "--- /dev/null",
  "+++ b/internal/duomu/new_helper.go",
  "@@ -0,0 +1,5 @@",
  "+package duomu",
  "+",
  "+func newHelper() string {",
  "+\treturn \"ok\"",
  "+}",
  "",
].join("\n");

const SAMPLE_CLEAN_BODY = "package duomu\n\n// clean file with no uncommitted diff\n";
const SAMPLE_PLAIN_BODY = "MIT License\n\nPermission is hereby granted, free of charge.\n";
const SAMPLE_PLAIN_PATCH = [
  "--- a/LICENSE",
  "+++ b/LICENSE",
  "@@ -1,3 +1,3 @@",
  " MIT License",
  " ",
  "-Permission is granted.",
  "+Permission is hereby granted, free of charge.",
  "",
].join("\n");
const SAMPLE_NONGIT_BODY = "plain note outside any git repository\n";
const SAMPLE_MD_BODY = [
  "# Diff Scroll Preservation Guide", // 1
  "", // 2
  "```go", // 3
  "func longMarkdownCodeLine() string { return \"" + "markdownHorizontalPayload_".repeat(12) + "\" }", // 4
  "```", // 5
  "", // 6
  "| Col1 | Col2 | Col3 | Col4 | Col5 | Col6 | Col7 | Col8 |", // 7
  "| --- | --- | --- | --- | --- | --- | --- | --- |", // 8
  "| value_alpha_wide_001 | value_beta_wide_002 | value_gamma_wide_003 | value_delta_wide_004 | value_epsilon_wide_005 | value_zeta_wide_006 | value_eta_wide_007 | value_theta_wide_008 |", // 9
  "",
].join("\n");
const SAMPLE_MD_PATCH = [
  "--- a/docs/guide.md",
  "+++ b/docs/guide.md",
  "@@ -1,5 +1,5 @@",
  " # Diff Scroll Preservation Guide",
  " ",
  " ```go",
  "-func longMarkdownCodeLine() string { return \"old\" }",
  "+func longMarkdownCodeLine() string { return \"" + "markdownHorizontalPayload_".repeat(12) + "\" }",
  " ```",
  "",
].join("\n");

function installDiffFixtureShim(fixtures) {
  const prevFetch = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const method = (init?.method || (typeof input !== "string" ? input.method : "") || "GET").toUpperCase();
    const p = url.searchParams.get("path") || "";

    if (url.pathname === "/api/file" && Object.prototype.hasOwnProperty.call(fixtures.files, p)) {
      const f = fixtures.files[p];
      if (f.binary) {
        const headers = {
          "Content-Type": "application/octet-stream",
          "X-File-Kind": "binary",
          "X-File-Size": "512",
          "X-File-Path": encodeURIComponent(p),
        };
        return new Response(method === "HEAD" ? null : new Uint8Array(0), { headers });
      }
      const blob = new Blob([f.body]);
      const headers = {
        "Content-Type": "application/octet-stream",
        "X-File-Kind": "text",
        "X-File-Size": String(blob.size),
        "X-File-Path": encodeURIComponent(p),
        ...(f.ver ? { "X-File-Version": f.ver } : {}),
      };
      return new Response(method === "HEAD" ? null : blob, { headers });
    }

    if (url.pathname === "/api/file/diff" && Object.prototype.hasOwnProperty.call(fixtures.diffs, p)) {
      return new Response(JSON.stringify(fixtures.diffs[p]), {
        status: 200,
        headers: {
          "Content-Type": "application/json; charset=utf-8",
          "Cache-Control": "no-store",
        },
      });
    }

    return prevFetch(input, init);
  };
}

const FIXTURES = {
  files: {
    "~/code/shop-api/internal/duomu/files.go": { body: SAMPLE_MODIFIED_BODY, ver: "a1b2c3d" },
    "~/code/shop-api/internal/duomu/truncated.go": { body: SAMPLE_MODIFIED_BODY, ver: "a1b2c3d" },
    "~/code/shop-api/internal/duomu/new_helper.go": { body: SAMPLE_UNTRACKED_BODY },
    "~/code/shop-api/internal/duomu/clean.go": { body: SAMPLE_CLEAN_BODY, ver: "a1b2c3d" },
    "~/code/shop-api/LICENSE": { body: SAMPLE_PLAIN_BODY, ver: "a1b2c3d" },
    "~/code/shop-api/docs/guide.md": { body: SAMPLE_MD_BODY, ver: "a1b2c3d" },
    "~/notes/scratch.txt": { body: SAMPLE_NONGIT_BODY },
    "~/code/shop-api/blob.bin": { binary: true },
  },
  diffs: {
    "~/code/shop-api/internal/duomu/files.go": {
      status: "modified",
      path: "internal/duomu/files.go",
      added: 8,
      removed: 3,
      truncated: false,
      patch: SAMPLE_MODIFIED_PATCH,
    },
    "~/code/shop-api/internal/duomu/truncated.go": {
      status: "modified",
      path: "internal/duomu/truncated.go",
      added: 800,
      removed: 300,
      truncated: true,
      patch: SAMPLE_MODIFIED_PATCH,
    },
    "~/code/shop-api/internal/duomu/new_helper.go": {
      status: "untracked",
      path: "internal/duomu/new_helper.go",
      added: 5,
      removed: 0,
      truncated: false,
      patch: SAMPLE_UNTRACKED_PATCH,
    },
    "~/code/shop-api/internal/duomu/clean.go": {
      status: "clean",
      path: "internal/duomu/clean.go",
      added: 0,
      removed: 0,
      truncated: false,
      patch: "",
    },
    "~/code/shop-api/LICENSE": {
      status: "modified",
      path: "LICENSE",
      added: 1,
      removed: 1,
      truncated: false,
      patch: SAMPLE_PLAIN_PATCH,
    },
    "~/code/shop-api/docs/guide.md": {
      status: "modified",
      path: "docs/guide.md",
      added: 1,
      removed: 1,
      truncated: false,
      patch: SAMPLE_MD_PATCH,
    },
    "~/notes/scratch.txt": { status: "not_repo" },
    "~/code/shop-api/blob.bin": { status: "binary" },
  },
};

async function openFixturePage({ width, height, theme, lang, touch = false, hash = "#/collie" }) {
  const context = await browser.newContext({
    viewport: { width, height },
    isMobile: touch,
    hasTouch: touch,
    deviceScaleFactor: 2,
    serviceWorkers: "block",
    locale: lang === "en" ? "en-US" : "zh-CN",
    reducedMotion: "reduce",
  });
  await installDemoRoute(context);
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/demo.js", (route) => route.fulfill({
    contentType: "application/javascript; charset=utf-8",
    body: demo + `\n;(${installDiffFixtureShim})(${JSON.stringify(FIXTURES)});\n`,
  }));
  await context.addInitScript(({ theme, lang }) => {
    if (window !== window.top) return;
    localStorage.setItem("duomu.theme", JSON.stringify(theme));
    localStorage.setItem("duomu.lang", JSON.stringify(lang));
  }, { theme, lang });
  const page = await context.newPage();
  const pageErrors = [];
  page.on("pageerror", (err) => pageErrors.push(err.message));
  await page.goto(`http://collie-test.local/${hash}`, { waitUntil: "networkidle" });
  return { context, page, pageErrors };
}

async function openSideFile(page, path, line = 0) {
  await page.waitForSelector("#super-thread", { timeout: 15000 });
  await page.evaluate(({ p, lineNo }) => {
    const a = document.createElement("a");
    a.className = "fpath";
    a.href = "#";
    a.dataset.path = p;
    if (lineNo > 0) a.dataset.fileLine = String(lineNo);
    a.textContent = p.split("/").pop();
    document.querySelector("#super-thread").append(a);
    a.click();
  }, { p: path, lineNo: line });
  await page.waitForSelector("#file-view:not([hidden])", { timeout: 10000 });
}

test("side preview drawer toggles Git diff in place, preserves focus/scroll, handles clean/untracked/non-git, and refreshes i18n live", async () => {
  const { context, page, pageErrors } = await openFixturePage({
    width: 1440,
    height: 900,
    theme: "light",
    lang: "zh",
    touch: false,
  });
  try {
    // 1. Modified Git file opened via line link (files.go:12)
    await openSideFile(page, "~/code/shop-api/internal/duomu/files.go", 12);
    const diffBtn = page.locator("#fv-diff");
    await diffBtn.waitFor({ state: "visible", timeout: 10000 });
    assert.equal(await diffBtn.getAttribute("data-dirty"), "true");
    assert.equal(await diffBtn.getAttribute("aria-pressed"), "false");
    assert.equal(await diffBtn.getAttribute("aria-label"), "查看 Git 改动");
    await page.waitForSelector('#fv-body .fv-line[data-source-line="12"][data-located-line]', { timeout: 5000 });

    // Verify desktop button hit target stays in 30-34px range (not mobile 44px), sits left of #fv-dl,
    // and desktop header keeps .fv-x visible while hiding .fv-back.
    const btnGeom = await page.evaluate(() => {
      const d = document.getElementById("fv-diff").getBoundingClientRect();
      const dl = document.getElementById("fv-dl").getBoundingClientRect();
      const xDisp = getComputedStyle(document.querySelector("#file-view .fv-x")).display;
      const backDisp = getComputedStyle(document.querySelector("#file-view .fv-back")).display;
      return { dw: d.width, dh: d.height, leftOfDl: d.right <= dl.left + 1, xDisp, backDisp };
    });
    assert.ok(btnGeom.dw >= 28 && btnGeom.dw <= 34 && btnGeom.dh >= 28 && btnGeom.dh <= 34, `desktop diff button size: ${JSON.stringify(btnGeom)}`);
    assert.equal(btnGeom.leftOfDl, true, "#fv-diff must be positioned left of #fv-dl");
    assert.notEqual(btnGeom.xDisp, "none", "desktop preview drawer keeps .fv-x visible");
    assert.equal(btnGeom.backDisp, "none", "desktop preview drawer keeps .fv-back hidden");

    // Scroll full file both vertically & horizontally before switching to diff (R1 P1 #7)
    await page.evaluate(() => {
      const b = document.getElementById("fv-body");
      b.scrollTop = 240;
      b.scrollLeft = 120;
    });

    // Keyboard Enter activation keeps focus on #fv-diff
    await diffBtn.focus();
    await page.keyboard.press("Enter");
    await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });

    const diffCheck = await page.evaluate(() => {
      const btn = document.getElementById("fv-diff");
      const body = document.getElementById("fv-body");
      const diffEl = document.querySelector("#fv-body .fv-code.fv-diff");
      const meta = document.querySelector("#fv-path .fv-diff-meta-inline");
      const wideHref = document.getElementById("fv-wide").getAttribute("href") || "";
      const hasInlineStyle = diffEl.hasAttribute("style") || !!diffEl.querySelector("[style]");
      const oldColVisible = getComputedStyle(diffEl.querySelector(".fv-diff-ln.old")).display !== "none";
      const docOverflow = document.documentElement.scrollWidth - window.innerWidth;
      return {
        focused: document.activeElement === btn,
        pressed: btn.getAttribute("aria-pressed"),
        label: btn.getAttribute("aria-label"),
        metaText: meta?.textContent?.trim() || "",
        hasDigitClass: /\bfv-ln-d[2-6]\b/.test(diffEl.className),
        hasInlineStyle,
        oldColVisible,
        adds: diffEl.querySelectorAll(".fv-diff-row.is-add").length,
        dels: diffEl.querySelectorAll(".fv-diff-row.is-del").length,
        hunks: diffEl.querySelectorAll(".fv-diff-row.is-hunk").length,
        srAdds: diffEl.querySelectorAll(".fv-diff-row.is-add .sr-only").length,
        wideHref,
        docOverflow,
        diffScrollLeft: body.scrollLeft,
        copyHidden: document.getElementById("fv-copy-wrap").hidden,
      };
    });
    assert.equal(diffCheck.focused, true, "Enter toggle keeps focus on #fv-diff");
    assert.equal(diffCheck.pressed, "true");
    assert.equal(diffCheck.label, "返回全文预览");
    assert.match(diffCheck.metaText, /\+8/);
    assert.match(diffCheck.metaText, /−3/);
    assert.equal(diffCheck.hasDigitClass, true, "CSP-safe fv-ln-d* digit class applied");
    assert.equal(diffCheck.hasInlineStyle, false, "zero inline style attributes inside .fv-diff");
    assert.equal(diffCheck.oldColVisible, true, "dual-column line numbers visible on desktop");
    assert.equal(diffCheck.adds, 8);
    assert.equal(diffCheck.dels, 3);
    assert.equal(diffCheck.hunks, 2);
    assert.equal(diffCheck.srAdds, 8);
    assert.match(diffCheck.wideHref, /diff=1/, "#fv-wide propagates diff=1 while diff mode is active");
    assert.ok(diffCheck.docOverflow <= 1, `no horizontal overflow on desktop (${diffCheck.docOverflow})`);
    assert.equal(diffCheck.diffScrollLeft, 0, "diff mode starts at horizontal scrollLeft=0");
    assert.equal(diffCheck.copyHidden, false, "non-truncated diff keeps copy button visible");

    // Scroll diff horizontally independently before toggling back to full
    await page.evaluate(() => {
      document.getElementById("fv-body").scrollLeft = 64;
    });

    // Live zh -> en switch refreshes diff button labels and sr-only markers without leaving diff mode
    await page.evaluate(() => window.DuomuI18n.setLang("en"));
    const enCheck = await page.evaluate(() => ({
      label: document.getElementById("fv-diff").getAttribute("aria-label"),
      region: document.querySelector('#fv-body .fv-code.fv-diff code[role="region"]')?.getAttribute("aria-label"),
      srText: document.querySelector("#fv-body .fv-diff-row.is-add .sr-only")?.textContent?.trim(),
      diffScrollLeft: document.getElementById("fv-body").scrollLeft,
    }));
    assert.equal(enCheck.label, "Back to full file");
    assert.equal(enCheck.region, "Git diff");
    assert.equal(enCheck.srText, "Added:");
    assert.ok(enCheck.diffScrollLeft >= 50, `live i18n switch preserves diff scrollLeft (got ${enCheck.diffScrollLeft})`);
    await page.evaluate(() => window.DuomuI18n.setLang("zh"));

    // Toggle back to full restores full scrollTop, full scrollLeft, AND line 12 located highlight (R1 P1 #7)
    await diffBtn.click();
    await page.waitForSelector("#fv-body .fv-code:not(.fv-diff)", { timeout: 5000 });
    const restoredFull = await page.evaluate(() => ({
      top: document.getElementById("fv-body").scrollTop,
      left: document.getElementById("fv-body").scrollLeft,
      located12: !!document.querySelector('#fv-body .fv-line[data-source-line="12"][data-located-line]'),
    }));
    assert.ok(restoredFull.top >= 200, `full scrollTop restored (got ${restoredFull.top})`);
    assert.ok(restoredFull.left >= 100, `full scrollLeft restored (got ${restoredFull.left})`);
    assert.equal(restoredFull.located12, true, "line-link highlight restored after toggling back to full file");

    // Toggle back to diff restores diff scrollLeft independently
    await diffBtn.click();
    await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
    const restoredDiffLeft = await page.evaluate(() => document.getElementById("fv-body").scrollLeft);
    assert.ok(restoredDiffLeft >= 50, `diff scrollLeft restored independently (got ${restoredDiffLeft})`);

    // 1b. Truncated diff hides copy button (R1 P1 #6)
    await openSideFile(page, "~/code/shop-api/internal/duomu/truncated.go");
    await page.waitForFunction(() => {
      const btn = document.getElementById("fv-diff");
      return btn && !btn.hidden && btn.dataset.dirty === "true";
    }, { timeout: 10000 });
    await diffBtn.click();
    await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
    assert.equal(await page.locator("#fv-copy-wrap").isHidden(), true, "truncated diff hides copy button");
    assert.match(await page.locator("#fv-body .fv-note").innerText(), /1 MB/);

    // 2. Untracked new file
    await openSideFile(page, "~/code/shop-api/internal/duomu/new_helper.go");
    await page.waitForFunction(() => {
      const btn = document.getElementById("fv-diff");
      return btn && !btn.hidden && btn.dataset.dirty === "true";
    }, { timeout: 10000 });
    await diffBtn.click();
    await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
    const untrackedMeta = await page.locator("#fv-path .fv-diff-meta-inline").innerText();
    assert.match(untrackedMeta, /未跟踪/);
    assert.match(untrackedMeta, /\+5/);

    // 3. Clean file -> quiet empty state + return button restores focus to #fv-diff
    await openSideFile(page, "~/code/shop-api/internal/duomu/clean.go");
    await page.waitForFunction(() => {
      const btn = document.getElementById("fv-diff");
      return btn && !btn.hidden && btn.dataset.dirty === "false";
    }, { timeout: 10000 });
    await diffBtn.click();
    await page.waitForSelector("#fv-body .fv-diff-empty [data-fv-diff-back]", { timeout: 5000 });
    const emptyText = await page.locator("#fv-body .fv-diff-empty").innerText();
    assert.match(emptyText, /没有未提交的改动/);
    await page.locator("#fv-body .fv-diff-empty [data-fv-diff-back]").click();
    await page.waitForSelector("#fv-body .fv-code:not(.fv-diff)", { timeout: 5000 });
    const backFocused = await page.evaluate(() => document.activeElement?.id === "fv-diff");
    assert.equal(backFocused, true, "returning from clean empty state restores focus to #fv-diff");

    // 3b. Plain text file (LICENSE) restores horizontal padding and non-code styling after diff round-trip (C27-02).
    await openSideFile(page, "~/code/shop-api/LICENSE");
    await page.waitForFunction(() => {
      const btn = document.getElementById("fv-diff");
      return btn && !btn.hidden && btn.dataset.dirty === "true";
    }, { timeout: 10000 });
    const plainBefore = await page.evaluate(() => {
      const b = document.getElementById("fv-body");
      const cs = getComputedStyle(b);
      return {
        isCode: b.classList.contains("is-code"),
        padL: parseFloat(cs.paddingLeft),
        padR: parseFloat(cs.paddingRight),
        bg: cs.backgroundColor,
      };
    });
    assert.equal(plainBefore.isCode, false, "plain text initially lacks is-code");
    assert.ok(plainBefore.padL >= 16 && plainBefore.padR >= 16, `plain text initially has horizontal padding (${plainBefore.padL}/${plainBefore.padR})`);

    await diffBtn.click();
    await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
    assert.equal(await page.evaluate(() => document.getElementById("fv-body").classList.contains("is-code")), true);

    await diffBtn.click();
    await page.waitForSelector("#fv-body > pre.fv-pre", { timeout: 5000 });
    const plainAfter = await page.evaluate(() => {
      const b = document.getElementById("fv-body");
      const cs = getComputedStyle(b);
      return {
        isCode: b.classList.contains("is-code"),
        padL: parseFloat(cs.paddingLeft),
        padR: parseFloat(cs.paddingRight),
        bg: cs.backgroundColor,
      };
    });
    assert.equal(plainAfter.isCode, false, "plain text removes is-code when returning to full view");
    assert.equal(plainAfter.padL, plainBefore.padL, "plain text restores left padding");
    assert.equal(plainAfter.padR, plainBefore.padR, "plain text restores right padding");
    assert.equal(plainAfter.bg, plainBefore.bg, "plain text restores initial background");

    // 4. Non-Git & binary files hide #fv-diff
    await openSideFile(page, "~/notes/scratch.txt");
    await page.waitForTimeout(150);
    assert.equal(await diffBtn.isHidden(), true, "non-git file hides #fv-diff");

    await openSideFile(page, "~/code/shop-api/blob.bin");
    await page.waitForTimeout(150);
    assert.equal(await diffBtn.isHidden(), true, "binary file hides #fv-diff");

    assert.deepEqual(pageErrors, [], "zero pageerror on desktop flow");
  } finally {
    await context.close();
  }
});

test("standalone wide reader #/file?diff=1 auto-opens in diff mode and toggles cleanly", async () => {
  const { context, page, pageErrors } = await openFixturePage({
    width: 1440,
    height: 900,
    theme: "dark",
    lang: "en",
    hash: "#/file?path=~/code/shop-api/internal/duomu/files.go&diff=1",
  });
  try {
    await page.waitForSelector("#rv-body .fv-code.fv-diff", { timeout: 15000 });
    const state = await page.evaluate(() => ({
      pressed: document.getElementById("rv-diff")?.getAttribute("aria-pressed"),
      label: document.getElementById("rv-diff")?.getAttribute("aria-label"),
      meta: document.querySelector("#rv-path .fv-diff-meta-inline")?.textContent?.trim() || "",
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    }));
    assert.equal(state.pressed, "true");
    assert.equal(state.label, "Back to full file");
    assert.match(state.meta, /\+8/);
    assert.match(state.meta, /−3/);
    assert.ok(state.overflow <= 1);

    await page.locator("#rv-diff").click();
    await page.waitForSelector("#rv-body .fv-code:not(.fv-diff)", { timeout: 5000 });
    assert.equal(await page.locator("#rv-diff").getAttribute("aria-pressed"), "false");
    assert.deepEqual(pageErrors, [], "zero pageerror on standalone wide reader");
  } finally {
    await context.close();
  }
});

test("Markdown drawer and standalone wide reader preserve inner code-block and table horizontal scroll across diff toggle (R2 P1 #4)", async () => {
  // 1. Side drawer at 960x900 opened via line link (guide.md:4)
  {
    const { context, page, pageErrors } = await openFixturePage({
      width: 960,
      height: 900,
      theme: "light",
      lang: "zh",
      hash: "#/collie",
    });
    try {
      await openSideFile(page, "~/code/shop-api/docs/guide.md", 4);
      await page.waitForSelector('#fv-diff:not([hidden])[data-dirty="true"]', { timeout: 10000 });
      await page.waitForSelector("#fv-body .msg pre", { timeout: 5000 });
      await page.waitForSelector("#fv-body .md-table", { timeout: 5000 });

      const preSet = await page.evaluate(() => {
        const pre = document.querySelector("#fv-body .msg pre");
        const tbl = document.querySelector("#fv-body .md-table");
        pre.scrollLeft = 170;
        tbl.scrollLeft = 110;
        return { preLeft: pre.scrollLeft, tblLeft: tbl.scrollLeft };
      });
      assert.ok(preSet.preLeft >= 100, `drawer markdown pre scrollable (got ${preSet.preLeft})`);
      assert.ok(preSet.tblLeft >= 50, `drawer markdown table scrollable (got ${preSet.tblLeft})`);

      await page.locator("#fv-diff").click();
      await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
      await page.locator("#fv-diff").click();
      await page.waitForSelector("#fv-body .msg pre", { timeout: 5000 });

      const restored = await page.evaluate(() => ({
        preLeft: document.querySelector("#fv-body .msg pre")?.scrollLeft || 0,
        tblLeft: document.querySelector("#fv-body .md-table")?.scrollLeft || 0,
        hasLocated: !!document.querySelector("#fv-body [data-located-line]"),
      }));
      assert.equal(restored.preLeft, preSet.preLeft, "drawer markdown .msg pre scrollLeft restored");
      assert.equal(restored.tblLeft, preSet.tblLeft, "drawer markdown .md-table scrollLeft restored");
      assert.equal(restored.hasLocated, true, "drawer markdown located line highlight restored");
      assert.deepEqual(pageErrors, [], "zero pageerror on drawer markdown toggle");
    } finally {
      await context.close();
    }
  }

  // 2. Standalone wide reader at 960x900
  {
    const { context, page, pageErrors } = await openFixturePage({
      width: 960,
      height: 900,
      theme: "light",
      lang: "zh",
      hash: "#/file?path=~/code/shop-api/docs/guide.md",
    });
    try {
      await page.waitForSelector('#rv-diff:not([hidden])[data-dirty="true"]', { timeout: 10000 });
      await page.waitForSelector("#rv-body .msg pre", { timeout: 5000 });
      await page.waitForSelector("#rv-body .md-table", { timeout: 5000 });

      const preSet = await page.evaluate(() => {
        const pre = document.querySelector("#rv-body .msg pre");
        const tbl = document.querySelector("#rv-body .md-table");
        pre.scrollLeft = 170;
        tbl.scrollLeft = 110;
        return { preLeft: pre.scrollLeft, tblLeft: tbl.scrollLeft };
      });
      assert.ok(preSet.preLeft >= 100, `wide markdown pre scrollable (got ${preSet.preLeft})`);
      assert.ok(preSet.tblLeft >= 50, `wide markdown table scrollable (got ${preSet.tblLeft})`);

      await page.locator("#rv-diff").click();
      await page.waitForSelector("#rv-body .fv-code.fv-diff", { timeout: 5000 });
      await page.locator("#rv-diff").click();
      await page.waitForSelector("#rv-body .msg pre", { timeout: 5000 });

      const restored = await page.evaluate(() => ({
        preLeft: document.querySelector("#rv-body .msg pre")?.scrollLeft || 0,
        tblLeft: document.querySelector("#rv-body .md-table")?.scrollLeft || 0,
      }));
      assert.equal(restored.preLeft, preSet.preLeft, "wide markdown .msg pre scrollLeft restored");
      assert.equal(restored.tblLeft, preSet.tblLeft, "wide markdown .md-table scrollLeft restored");
      assert.deepEqual(pageErrors, [], "zero pageerror on wide markdown toggle");
    } finally {
      await context.close();
    }
  }
});

for (const tc of [
  { name: "fold-720-light-zh", width: 720, height: 860, theme: "light", lang: "zh", singleCol: false },
  { name: "phone-390-dark-zh", width: 390, height: 844, theme: "dark", lang: "zh", singleCol: true },
  { name: "phone-390-light-en", width: 390, height: 844, theme: "light", lang: "en", singleCol: true },
  { name: "phone-844x390-landscape-zh", width: 844, height: 390, theme: "dark", lang: "zh", singleCol: false },
]) {
  test(`responsive touch layout (${tc.name}) enforces 44x44px hit targets, column adaptation, and zero overflow`, async () => {
    const { context, page, pageErrors } = await openFixturePage({
      width: tc.width,
      height: tc.height,
      theme: tc.theme,
      lang: tc.lang,
      touch: true,
    });
    try {
      await openSideFile(page, "~/code/shop-api/internal/duomu/files.go");
      const diffBtn = page.locator("#fv-diff");
      await diffBtn.waitFor({ state: "visible", timeout: 10000 });
      await diffBtn.click();
      await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });

      const metrics = await page.evaluate(() => {
        const hitH = (el) => {
          let hh = el.getBoundingClientRect().height;
          for (const p of ["::before", "::after"]) {
            const ps = getComputedStyle(el, p);
            if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
              hh = Math.max(hh, parseFloat(ps.height) || 0);
            }
          }
          return hh;
        };
        const diffEl = document.getElementById("fv-diff");
        const d = diffEl.getBoundingClientRect();
        const pane = document.getElementById("file-view");
        const backEl = pane.querySelector(".fv-back");
        const closeEl = pane.querySelector(".fv-x");
        const nameEl = document.getElementById("fv-name");
        const actsEl = pane.querySelector(".fv-actions");
        const backRect = backEl.getBoundingClientRect();
        const nameRect = nameEl.getBoundingClientRect();
        const actsRect = actsEl.getBoundingClientRect();
        const closeDispSingle = getComputedStyle(closeEl).display;
        pane.classList.add("has-file-back");
        const closeDispHistory = getComputedStyle(closeEl).display;
        pane.classList.remove("has-file-back");
        pane.classList.add("has-directory-history");
        const closeDispDirRoot = getComputedStyle(closeEl).display;
        pane.classList.remove("has-directory-history");
        const oldDisp = getComputedStyle(document.querySelector("#fv-body .fv-diff-ln.old")).display;
        const newDisp = getComputedStyle(document.querySelector("#fv-body .fv-diff-ln.new")).display;
        const docOverflow = document.documentElement.scrollWidth - window.innerWidth;
        return {
          w: d.width,
          h: d.height,
          hitH: hitH(diffEl),
          backW: backRect.width,
          backH: backRect.height,
          backHitH: hitH(backEl),
          backLabel: backEl.getAttribute("aria-label") || "",
          backRight: backRect.right,
          nameW: nameRect.width,
          nameLeft: nameRect.left,
          nameRight: nameRect.right,
          actsLeft: actsRect.left,
          closeDispSingle,
          closeDispHistory,
          closeDispDirRoot,
          oldDisp,
          newDisp,
          docOverflow,
        };
      });
      assert.ok(metrics.w <= 34 && metrics.h <= 34 && metrics.hitH >= 43.5, `${tc.name} diff button compact + >=44px hit (got ${metrics.w}x${metrics.h}, hitH=${metrics.hitH})`);
      assert.ok(metrics.backW <= 34 && metrics.backH <= 34 && metrics.backHitH >= 43.5, `${tc.name} .fv-back compact + >=44px hit (got ${metrics.backW}x${metrics.backH}, hitH=${metrics.backHitH})`);
      assert.equal(metrics.backLabel, tc.lang === "en" ? "Back" : "返回", `${tc.name} .fv-back localized aria-label`);
      assert.equal(metrics.closeDispSingle, "none", `${tc.name} hides duplicate .fv-x without multi-level history`);
      assert.notEqual(metrics.closeDispHistory, "none", `${tc.name} keeps .fv-x when multi-level history (.has-file-back) is active`);
      assert.notEqual(metrics.closeDispDirRoot, "none", `${tc.name} keeps .fv-x on directory root (.has-directory-history) where .fv-back is hidden`);
      assert.ok(metrics.nameW >= 105, `${tc.name} filename area widened by removing duplicate close button (got ${metrics.nameW}px)`);
      assert.ok(metrics.backRight <= metrics.nameLeft + 0.5, `${tc.name} .fv-back must not overlap #fv-name`);
      assert.ok(metrics.nameRight <= metrics.actsLeft + 0.5, `${tc.name} #fv-name must not overlap .fv-actions`);
      assert.equal(metrics.oldDisp === "none", tc.singleCol, `${tc.name} old column hidden=${tc.singleCol}`);
      assert.notEqual(metrics.newDisp, "none", `${tc.name} new column visible`);
      assert.ok(metrics.docOverflow <= 1, `${tc.name} zero doc overflow (got ${metrics.docOverflow})`);

      // Markdown full-text preview must keep .fv-x visible on mobile, hide it only in diff mode (when #fv-wrap appears),
      // and restore .fv-x when returning to full-text Markdown.
      await openSideFile(page, "~/code/shop-api/docs/guide.md");
      await page.waitForSelector("#fv-body .fv-md", { timeout: 5000 });
      await page.waitForSelector('#fv-diff:not([hidden])[data-dirty="true"]', { timeout: 10000 });
      const mdFull = await page.evaluate(() => {
        const pane = document.getElementById("file-view");
        const closeEl = pane.querySelector(".fv-x");
        const wrapEl = document.getElementById("fv-wrap");
        const closeRect = closeEl.getBoundingClientRect();
        let closeHitH = closeRect.height;
        for (const p of ["::before", "::after"]) {
          const ps = getComputedStyle(closeEl, p);
          if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
            closeHitH = Math.max(closeHitH, parseFloat(ps.height) || 0);
          }
        }
        const nameRect = document.getElementById("fv-name").getBoundingClientRect();
        const actsRect = pane.querySelector(".fv-actions").getBoundingClientRect();
        return {
          wrapHidden: wrapEl.hidden,
          closeDisp: getComputedStyle(closeEl).display,
          closeW: closeRect.width,
          closeH: closeRect.height,
          closeHitH,
          nameW: nameRect.width,
          nameRight: nameRect.right,
          actsLeft: actsRect.left,
          docOverflow: document.documentElement.scrollWidth - window.innerWidth,
        };
      });
      assert.equal(mdFull.wrapHidden, true, `${tc.name} markdown full view hides #fv-wrap`);
      assert.notEqual(mdFull.closeDisp, "none", `${tc.name} markdown full view keeps .fv-x visible`);
      assert.ok(mdFull.closeW <= 34 && mdFull.closeH <= 34 && mdFull.closeHitH >= 43.5,
        `${tc.name} markdown full view .fv-x compact + >=44px hit (got ${mdFull.closeW}x${mdFull.closeH}, hitH=${mdFull.closeHitH})`);
      assert.ok(mdFull.nameW >= 105, `${tc.name} markdown full view keeps readable filename width (got ${mdFull.nameW}px)`);
      assert.ok(mdFull.nameRight <= mdFull.actsLeft + 0.5, `${tc.name} markdown full view #fv-name does not overlap .fv-actions`);
      assert.ok(mdFull.docOverflow <= 1, `${tc.name} markdown full view zero doc overflow`);

      await diffBtn.click();
      await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
      assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector("#file-view .fv-x")).display), "none", `${tc.name} markdown diff mode hides duplicate .fv-x`);
      await diffBtn.click();
      await page.waitForSelector("#fv-body .fv-md", { timeout: 5000 });
      assert.notEqual(await page.evaluate(() => getComputedStyle(document.querySelector("#file-view .fv-x")).display), "none", `${tc.name} returning to markdown full view restores .fv-x`);

      // Plain text file (LICENSE) must keep .fv-x visible on initial full view AND after Diff -> full round-trip,
      // while hiding duplicate .fv-x in Diff mode (where #fv-body.is-code is active).
      await openSideFile(page, "~/code/shop-api/LICENSE");
      await page.waitForSelector("#fv-body > pre.fv-pre", { timeout: 5000 });
      await page.waitForSelector('#fv-diff:not([hidden])[data-dirty="true"]', { timeout: 10000 });
      const plainInit = await page.evaluate(() => {
        const body = document.getElementById("fv-body");
        const closeEl = document.querySelector("#file-view .fv-x");
        const closeRect = closeEl.getBoundingClientRect();
        let closeHitH = closeRect.height;
        for (const p of ["::before", "::after"]) {
          const ps = getComputedStyle(closeEl, p);
          if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
            closeHitH = Math.max(closeHitH, parseFloat(ps.height) || 0);
          }
        }
        return {
          isCode: body.classList.contains("is-code"),
          closeDisp: getComputedStyle(closeEl).display,
          closeW: closeRect.width,
          closeH: closeRect.height,
          closeHitH,
          docOverflow: document.documentElement.scrollWidth - window.innerWidth,
        };
      });
      assert.equal(plainInit.isCode, false, `${tc.name} plain text initial full view lacks is-code`);
      assert.notEqual(plainInit.closeDisp, "none", `${tc.name} plain text initial full view keeps .fv-x visible`);
      assert.ok(plainInit.closeW <= 34 && plainInit.closeH <= 34 && plainInit.closeHitH >= 43.5,
        `${tc.name} plain text initial .fv-x compact + >=44px hit (got ${plainInit.closeW}x${plainInit.closeH}, hitH=${plainInit.closeHitH})`);
      assert.ok(plainInit.docOverflow <= 1, `${tc.name} plain text initial full view zero doc overflow`);

      await diffBtn.click();
      await page.waitForSelector("#fv-body .fv-code.fv-diff", { timeout: 5000 });
      const plainDiff = await page.evaluate(() => ({
        isCode: document.getElementById("fv-body").classList.contains("is-code"),
        closeDisp: getComputedStyle(document.querySelector("#file-view .fv-x")).display,
        nameW: document.getElementById("fv-name").getBoundingClientRect().width,
      }));
      assert.equal(plainDiff.isCode, true, `${tc.name} plain text diff mode sets is-code`);
      assert.equal(plainDiff.closeDisp, "none", `${tc.name} plain text diff mode hides duplicate .fv-x`);
      assert.ok(plainDiff.nameW >= 105, `${tc.name} plain text diff mode keeps widened filename width (got ${plainDiff.nameW}px)`);

      await diffBtn.click();
      await page.waitForSelector("#fv-body > pre.fv-pre", { timeout: 5000 });
      const plainBack = await page.evaluate(() => {
        const body = document.getElementById("fv-body");
        const closeEl = document.querySelector("#file-view .fv-x");
        const closeRect = closeEl.getBoundingClientRect();
        let closeHitH = closeRect.height;
        for (const p of ["::before", "::after"]) {
          const ps = getComputedStyle(closeEl, p);
          if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
            closeHitH = Math.max(closeHitH, parseFloat(ps.height) || 0);
          }
        }
        return {
          isCode: body.classList.contains("is-code"),
          closeDisp: getComputedStyle(closeEl).display,
          closeW: closeRect.width,
          closeH: closeRect.height,
          closeHitH,
          docOverflow: document.documentElement.scrollWidth - window.innerWidth,
        };
      });
      assert.equal(plainBack.isCode, false, `${tc.name} plain text diff->full removes is-code`);
      assert.notEqual(plainBack.closeDisp, "none", `${tc.name} plain text diff->full restores .fv-x`);
      assert.ok(plainBack.closeW <= 34 && plainBack.closeH <= 34 && plainBack.closeHitH >= 43.5,
        `${tc.name} plain text diff->full .fv-x compact + >=44px hit (got ${plainBack.closeW}x${plainBack.closeH}, hitH=${plainBack.closeHitH})`);
      assert.ok(plainBack.docOverflow <= 1, `${tc.name} plain text diff->full zero doc overflow`);

      assert.deepEqual(pageErrors, [], `${tc.name} zero pageerror`);
    } finally {
      await context.close();
    }
  });
}
