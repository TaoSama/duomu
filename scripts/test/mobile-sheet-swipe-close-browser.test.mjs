// Automated mobile bottom-sheet gate:
// 1. Strictly audits ALL web/ source files for <dialog>, createElement("dialog"),
//    non-dialog .sheet containers, and grab handles (.sheet-handle/.pop-handle/
//    .ha-pop-handle/.sh-grab), failing immediately if any new bottom panel is
//    unwired, lacks a class, or uses classList.add("orphan") without wiring.
//    Includes self-tests asserting all 4 unwired mutation shapes fail the audit.
// 2. Opens #ha-pop + EVERY real mobile bottom panel (390px & 710px) via real UI
//    entries and real CDP touch swipes, verifying dismissal, focus, scroll,
//    breakpoint crossing (710->840 & 1440->710), desktop keyboard Enter toggle,
//    unclipped 44x44 close-button hit target (32x32 visible), zero backdrop-click
//    regression on desktop/mobile, unsaved bookmark/form protection on swipe-down,
//    scroll-first vs top-pull, non-misfire exclusions, and reduced-motion.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { installDemoRoute } from "./activity-log-browser-harness.mjs";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));
const WEB_DIR = path.join(ROOT, "web");
const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const require = createRequire(import.meta.url);
const DEMO = "http://collie-test.local/";

// Dialog classes that are intentionally NOT bottom sheets (fullscreen viewers/editors,
// left-edge side drawer, or small centered confirm modals). Any new <dialog> not in
// this allowlist MUST carry class "sheet" (or be wired in web/app-mobile-sheet.js).
const NON_BOTTOM_DIALOG_CLASSES = new Set([
  "lightbox",
  "imgedit",
  "quickview-dialog",
  "sc-sheet",
  "rich-dialog",
  "lk-launch",
  "doc-review",
]);

function stripJsComments(src) {
  let out = "";
  let i = 0;
  const n = src.length;
  while (i < n) {
    const ch = src[i];
    const next = src[i + 1];
    if (ch === "/" && next === "/") {
      while (i < n && src[i] !== "\n") i++;
      continue;
    }
    if (ch === "/" && next === "*") {
      i += 2;
      while (i < n && !(src[i] === "*" && src[i + 1] === "/")) i++;
      i += 2;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === "`") {
      const quote = ch;
      out += ch;
      i++;
      while (i < n) {
        const c = src[i];
        out += c;
        i++;
        if (c === "\\") {
          if (i < n) { out += src[i]; i++; }
          continue;
        }
        if (c === quote) break;
      }
      continue;
    }
    out += ch;
    i++;
  }
  return out;
}

function extractRegisteredSheetSelectors(sheetJs) {
  const m = sheetJs.match(/const\s+sheets\s*=\s*\[([\s\S]*?)\n\s*\];/);
  if (!m) return [];
  return [...m[1].matchAll(/selector\s*:\s*["']([^"']+)["']/g)].map((x) => x[1]);
}

function extractDialogClassesFromWindow(windowSrc) {
  const tokens = new Set();
  for (const m of windowSrc.matchAll(/\.className\s*=\s*["']([^"']+)["']/g)) {
    for (const c of m[1].split(/\s+/)) if (c) tokens.add(c);
  }
  for (const m of windowSrc.matchAll(/className\s*:\s*["']([^"']+)["']/g)) {
    for (const c of m[1].split(/\s+/)) if (c) tokens.add(c);
  }
  for (const m of windowSrc.matchAll(/\.classList\.(?:add|toggle)\(([^)]+)\)/g)) {
    for (const s of m[1].matchAll(/["']([^"']+)["']/g)) {
      for (const c of s[1].split(/\s+/)) if (c) tokens.add(c);
    }
  }
  for (const m of windowSrc.matchAll(/\.setAttribute\(\s*["']class["']\s*,\s*["']([^"']+)["']\s*\)/g)) {
    for (const c of m[1].split(/\s+/)) if (c) tokens.add(c);
  }
  return [...tokens];
}

function isDialogClassListCovered(classes, sheetSelectors) {
  if (!classes.length) return false;
  if (classes.includes("sheet")) return true;
  if (classes.some((c) => NON_BOTTOM_DIALOG_CLASSES.has(c))) return true;
  return sheetSelectors.some((sel) => sel.includes("dialog") && classes.some((c) => sel.includes(`.${c}`)));
}

function isNonDialogContainerCovered(classes, id, sheetSelectors) {
  return sheetSelectors.some((sel) => {
    if (sel.startsWith("dialog")) return false;
    if (id && sel.includes(`#${id}`)) return true;
    return classes.some((c) => c !== "sheet" && c !== "pick-pop" && sel.includes(`.${c}`));
  });
}

function findEnclosingOpenTag(htmlBefore) {
  const stack = [];
  const voidTags = new Set(["area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr"]);
  for (const m of htmlBefore.matchAll(/<(\/?)([a-z][a-z0-9-]*)\b([^>]*)>/gi)) {
    const isClose = m[1] === "/";
    const tag = m[2].toLowerCase();
    const attrs = m[3];
    const selfClose = /\/\s*$/.test(attrs) || voidTags.has(tag);
    if (isClose) {
      for (let i = stack.length - 1; i >= 0; i--) {
        if (stack[i].tag === tag) { stack.splice(i); break; }
      }
    } else if (!selfClose) {
      stack.push({ tag, attrs });
    }
  }
  return stack.length ? stack[stack.length - 1] : null;
}

function isVariableDialog(src, varName) {
  if (new RegExp(`\\b${varName}\\s*=\\s*[^;]*createElement\\(\\s*["']dialog["']`).test(src)) return true;
  if (new RegExp(`\\bconst\\s+${varName}\\s*=\\s*[^;]*#(?:ha-pop|scope-sheet|clear-pending-sheet|shortcuts-dialog|task-reminder|receipt-dialog|ask|router-picker|launch|share-sheet|task-delivery|wb-switcher|wb-extensions|wb-confirm|wb-snooze|wb-edit|github-settings|feedback-dialog|prompt-library|mem-cite-sheet|bm-edit-sheet|super-search)`).test(src)) return true;
  // Helper returning a created <dialog> (e.g. const dlg = ensureDescribeDialog())
  for (const m of src.matchAll(new RegExp(`\\b${varName}\\s*=\\s*(\\w+)\\s*\\(`, "g"))) {
    const fn = m[1];
    const fnIdx = src.indexOf(`function ${fn}(`);
    if (fnIdx >= 0 && /createElement\(\s*["']dialog["']/.test(src.slice(fnIdx, fnIdx + 1200))) return true;
  }
  return false;
}

function auditSheetWiring(fileMap, sheetJs) {
  const sheetSelectors = extractRegisteredSheetSelectors(sheetJs);
  const unwired = [];
  const discoveredDialogs = [];
  const discoveredNonDialogSheets = [];
  const handleRe = /\b(sheet-handle|pop-handle|ha-pop-handle|sh-grab)\b/;
  const sheetTokRe = /(?:^|\s)sheet(?:\s|$)/;

  for (const [name, rawSrc] of Object.entries(fileMap)) {
    if (!name.endsWith(".html") && !name.endsWith(".js")) continue;
    const src = name.endsWith(".js") ? stripJsComments(rawSrc) : rawSrc;
    if (name === "app-mobile-sheet.js") continue;

    // 1. Every <dialog> in HTML / JS template strings MUST have resolvable classes and be wired.
    for (const m of src.matchAll(/<dialog\b([^>]*)>/g)) {
      const attrs = m[1];
      const clsMatch = attrs.match(/\bclass\s*=\s*["']([^"']+)["']/);
      const id = attrs.match(/\bid\s*=\s*["']([^"']+)["']/)?.[1] || "";
      if (!clsMatch) {
        unwired.push(`${name}: <dialog${id ? ` id="${id}"` : ""}> missing class attribute`);
        continue;
      }
      const classes = clsMatch[1].replace(/\$\{[^}]*\}/g, " ").split(/\s+/).filter(Boolean);
      discoveredDialogs.push({ file: name, id, classes });
      if (!isDialogClassListCovered(classes, sheetSelectors)) {
        unwired.push(`${name}: <dialog class="${classes.join(" ")}"${id ? ` id="${id}"` : ""}>`);
      }
    }

    // 2. Every createElement("dialog") MUST declare resolvable classes (className / classList.add / setAttribute) and be wired.
    for (const m of src.matchAll(/createElement\(\s*["']dialog["']\s*\)/g)) {
      const win = src.slice(m.index, m.index + 380);
      const classes = extractDialogClassesFromWindow(win);
      if (!classes.length) {
        unwired.push(`${name}: createElement("dialog") has no resolvable class`);
        continue;
      }
      discoveredDialogs.push({ file: name, id: "", classes });
      if (!isDialogClassListCovered(classes, sheetSelectors)) {
        unwired.push(`${name}: createElement("dialog") class="${classes.join(" ")}"`);
      }
    }

    // 3. Non-<dialog> HTML tags with standalone class "sheet" (e.g. <div class="foo-pop sheet">)
    //    MUST match an explicit selector in app-mobile-sheet.js sheets[].
    for (const m of src.matchAll(/<(?!dialog\b)([a-z][a-z0-9-]*)\b([^>]*)>/gi)) {
      const tag = m[1].toLowerCase();
      const attrs = m[2];
      const clsMatch = attrs.match(/\bclass\s*=\s*["']([^"']+)["']/);
      if (!clsMatch) continue;
      const clsRaw = clsMatch[1].replace(/\$\{[^}]*\}/g, " ");
      if (!sheetTokRe.test(clsRaw)) continue;
      const classes = clsRaw.split(/\s+/).filter(Boolean);
      const id = attrs.match(/\bid\s*=\s*["']([^"']+)["']/)?.[1] || "";
      discoveredNonDialogSheets.push({ file: name, tag, id, classes });
      if (!isNonDialogContainerCovered(classes, id, sheetSelectors)) {
        unwired.push(`${name}: non-dialog <${tag} class="${classes.join(" ")}"${id ? ` id="${id}"` : ""}> not in app-mobile-sheet.js`);
      }
    }

    // 4a. Non-dialog JS classList.toggle/add("sheet", ...) MUST belong to an element covered in sheets[].
    for (const m of src.matchAll(/(\w+)\.classList\.(?:add|toggle)\(\s*["']sheet["']/g)) {
      const varName = m[1];
      if (isVariableDialog(src, varName)) continue;
      const idMatch = src.match(new RegExp(`\\b${varName}\\.id\\s*=\\s*["']([^"']+)["']`))
        || src.match(new RegExp(`\\b${varName}\\s*=\\s*[^;]*#([\\w-]+)`));
      const clsMatches = [...src.matchAll(new RegExp(`\\b${varName}\\.className\\s*=\\s*["']([^"']+)["']`, "g"))]
        .flatMap((x) => x[1].split(/\s+/))
        .concat([...src.matchAll(new RegExp(`\\b${varName}\\s*=\\s*[^;]*querySelector[^;]*\\.([\\w-]+)`, "g"))].map((x) => x[1]));
      const id = idMatch?.[1] || "";
      discoveredNonDialogSheets.push({ file: name, tag: "js", id, classes: clsMatches });
      if (!isNonDialogContainerCovered(clsMatches, id, sheetSelectors)) {
        unwired.push(`${name}: ${varName}.classList.add/toggle("sheet") not matched in app-mobile-sheet.js`);
      }
    }

    // 4b. Non-dialog JS `.className = "... sheet ..."` MUST belong to an element covered in sheets[].
    for (const m of src.matchAll(/(\w+)\.className\s*=\s*["']([^"']+)["']/g)) {
      const varName = m[1];
      const clsRaw = m[2];
      if (!sheetTokRe.test(clsRaw)) continue;
      if (isVariableDialog(src, varName)) continue;
      const classes = clsRaw.split(/\s+/).filter(Boolean);
      const idMatch = src.match(new RegExp(`\\b${varName}\\.id\\s*=\\s*["']([^"']+)["']`))
        || src.match(new RegExp(`\\b${varName}\\s*=\\s*[^;]*#([\\w-]+)`));
      const id = idMatch?.[1] || "";
      discoveredNonDialogSheets.push({ file: name, tag: "js-className", id, classes });
      if (!isNonDialogContainerCovered(classes, id, sheetSelectors)) {
        unwired.push(`${name}: ${varName}.className = "${clsRaw}" not matched in app-mobile-sheet.js`);
      }
    }

    // 5. Every grab handle (.sheet-handle, .pop-handle, .ha-pop-handle, .sh-grab)
    //    is verified against its OWN enclosing container (NOT the whole file!).
    for (const m of src.matchAll(/<([a-z][a-z0-9-]*)\b[^>]*\bclass\s*=\s*["']([^"']+)["'][^>]*>/gi)) {
      if (!handleRe.test(m[2])) continue;
      const before = src.slice(Math.max(0, m.index - 2400), m.index);
      // Slice back to the opening delimiter (` or ') of the enclosing template/string literal (NOT " inside HTML attrs!)
      const litOffset = name.endsWith(".html") ? -1 : Math.max(before.lastIndexOf("`"), before.lastIndexOf("'"));
      const snippet = litOffset >= 0 ? before.slice(litOffset + 1) : before;
      const enclosing = findEnclosingOpenTag(snippet);
      if (enclosing) {
        const clsMatch = enclosing.attrs.match(/\bclass\s*=\s*["']([^"']+)["']/);
        const id = enclosing.attrs.match(/\bid\s*=\s*["']([^"']+)["']/)?.[1] || "";
        const classes = clsMatch ? clsMatch[1].replace(/\$\{[^}]*\}/g, " ").split(/\s+/).filter(Boolean) : [];
        if (enclosing.tag === "dialog") {
          if (!isDialogClassListCovered(classes, sheetSelectors)) {
            unwired.push(`${name}: grab handle "${m[2]}" inside unwired <dialog class="${classes.join(" ")}">`);
          }
        } else if (!isNonDialogContainerCovered(classes, id, sheetSelectors)) {
          unwired.push(`${name}: grab handle "${m[2]}" inside unwired <${enclosing.tag} class="${classes.join(" ")}"${id ? ` id="${id}"` : ""}>`);
        }
        continue;
      }

      // Handle sits at root of a template/string literal: inspect the assignment target or helper caller.
      const litAbs = litOffset >= 0 ? Math.max(0, m.index - 2400) + litOffset : m.index;
      const beforeLit = src.slice(Math.max(0, litAbs - 120), litAbs);
      const assignTarget = beforeLit.match(/(\w+)\.innerHTML\s*=\s*$/)?.[1]
        || beforeLit.match(/(\w+)\.insertAdjacentHTML\(\s*["'][^"']+["']\s*,\s*$/)?.[1];
      if (assignTarget) {
        if (isVariableDialog(src, assignTarget)) continue;
        const idMatch = src.match(new RegExp(`\\b${assignTarget}\\.id\\s*=\\s*["']([^"']+)["']`));
        const clsMatches = [...src.matchAll(new RegExp(`\\b${assignTarget}\\.className\\s*=\\s*["']([^"']+)["']`, "g"))]
          .flatMap((x) => x[1].split(/\s+/));
        if (!isNonDialogContainerCovered(clsMatches, idMatch?.[1] || "", sheetSelectors)) {
          unwired.push(`${name}: grab handle "${m[2]}" assigned to unwired container ${assignTarget}`);
        }
        continue;
      }

      // Helper function returning HTML snippet (e.g. renderRuleSheet / renderEditorHtml / buildProjectMenuHTML)
      const fnSearch = src.slice(Math.max(0, litAbs - 12000), litAbs);
      const fnMatches = [...fnSearch.matchAll(/function\s+(\w+)\s*\(/g)];
      const fnName = fnMatches.length ? fnMatches[fnMatches.length - 1][1] : "";
      let helperWired = false;
      if (fnName) {
        for (const call of src.matchAll(new RegExp(`\\b${fnName}\\s*\\(`, "g"))) {
          if (call.index <= m.index && call.index >= Math.max(0, litAbs - 12000) && src.slice(call.index - 10, call.index).includes("function")) continue;
          const callBefore = src.slice(Math.max(0, call.index - 400), call.index);
          const callTarget = callBefore.match(/(\w+)\.innerHTML\s*=\s*$/)?.[1];
          if (callTarget) {
            if (isVariableDialog(src, callTarget)) { helperWired = true; break; }
            const idMatch = src.match(new RegExp(`\\b${callTarget}\\.id\\s*=\\s*["']([^"']+)["']`));
            const clsMatches = [...src.matchAll(new RegExp(`\\b${callTarget}\\.className\\s*=\\s*["']([^"']+)["']`, "g"))]
              .flatMap((x) => x[1].split(/\s+/));
            if (isNonDialogContainerCovered(clsMatches, idMatch?.[1] || "", sheetSelectors)) { helperWired = true; break; }
          }
          const callTag = findEnclosingOpenTag(callBefore.slice(callBefore.lastIndexOf("`") + 1));
          if (callTag?.tag === "dialog") {
            const clsMatch = callTag.attrs.match(/\bclass\s*=\s*["']([^"']+)["']/);
            const classes = clsMatch ? clsMatch[1].replace(/\$\{[^}]*\}/g, " ").split(/\s+/).filter(Boolean) : [];
            if (isDialogClassListCovered(classes, sheetSelectors)) { helperWired = true; break; }
          }
        }
      }
      if (!helperWired) {
        unwired.push(`${name}: grab handle "${m[2]}" without verified wired container`);
      }
    }
  }

  return { unwired, discoveredDialogs, discoveredNonDialogSheets, sheetSelectors };
}

let browser;
before(async () => {
  assert.ok(playwright, "Run scripts/check.sh or set COLLIE_TEST_PLAYWRIGHT");
  const { chromium } = require(playwright);
  const options = { headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] };
  if (process.env.COLLIE_TEST_CHROMIUM) options.executablePath = process.env.COLLIE_TEST_CHROMIUM;
  browser = await chromium.launch(options);
});
after(async () => { await browser?.close(); });

async function openDemo(t, {
  width = 390,
  height = 844,
  mobile = true,
  lang = "zh",
  theme = "light",
  reducedMotion = "no-preference",
} = {}, route = "?ha=update&clean#/") {
  const context = await browser.newContext({
    viewport: { width, height },
    deviceScaleFactor: 2,
    hasTouch: mobile,
    isMobile: mobile,
    locale: lang === "en" ? "en-US" : "zh-CN",
    colorScheme: theme,
    serviceWorkers: "block",
    reducedMotion,
  });
  t.after(() => context.close());
  const errors = [];
  await context.route("**/*", (r) => r.abort());
  await installDemoRoute(context);
  await context.addInitScript(({ th, lg }) => {
    localStorage.setItem("duomu.theme", JSON.stringify(th));
    localStorage.removeItem("duomu.skin");
    localStorage.setItem("duomu.lang", JSON.stringify(lg));
  }, { th: theme, lg: lang });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on("pageerror", (err) => errors.push(err.message));
  await page.goto(DEMO + route, { waitUntil: "networkidle" });
  await page.locator("#app").waitFor({ state: "visible" });
  t.after(() => assert.deepEqual(errors, [], "zero pageerror"));
  const cdp = await context.newCDPSession(page);
  return { context, page, cdp };
}

async function touchSwipe(page, cdp, { x, fromY, toY, fromX = x, toX = x, steps = 10, pause = 14 }) {
  const send = (type, px, py) => cdp.send("Input.dispatchTouchEvent", {
    type,
    touchPoints: type === "touchEnd" ? [] : [{ x: Math.round(px), y: Math.round(py), id: 1 }],
  });
  await send("touchStart", fromX, fromY);
  for (let i = 1; i <= steps; i++) {
    await page.waitForTimeout(pause);
    await send("touchMove", fromX + (toX - fromX) * i / steps, fromY + (toY - fromY) * i / steps);
  }
  await send("touchEnd", toX, toY);
}

const swipeDialogDown = async (page, cdp, selector) => {
  // Read in one step: a page redraw can replace the dialog between finding and measuring it.
  const box = await (await page.waitForFunction((sel) => {
    const r = document.querySelector(sel)?.getBoundingClientRect();
    return r && r.height > 20 && { x: r.x, y: r.y, width: r.width, height: r.height };
  }, selector)).jsonValue();
  await touchSwipe(page, cdp, {
    x: box.x + box.width / 2,
    fromY: box.y + Math.min(20, box.height / 4),
    toY: Math.min(838, box.y + 230),
    steps: 10,
    pause: 14,
  });
};
const waitSettle = (page, selector) =>
  page.waitForFunction((sel) => !document.querySelector(sel)?.classList.contains("sheet-pulling"), selector, { timeout: 3000 });

async function ensureNavDevicesVisible(page) {
  const nav = page.locator("#nav-devices");
  if (await nav.isVisible()) return;
  const toggle = page.locator("#v-duomu .sidebar-toggle, .view:not([hidden]) .sidebar-toggle, .sidebar-toggle").first();
  await toggle.waitFor({ state: "visible" });
  await toggle.tap();
  await nav.waitFor({ state: "visible" });
}

test("Source audit: every <dialog>, non-dialog .sheet, and grab handle is wired (plus 7 mutation self-checks)", () => {
  const sheetJs = fs.readFileSync(path.join(WEB_DIR, "app-mobile-sheet.js"), "utf8");
  const fileMap = {};
  for (const name of fs.readdirSync(WEB_DIR).sort()) {
    if (name.endsWith(".html") || name.endsWith(".js")) {
      fileMap[name] = fs.readFileSync(path.join(WEB_DIR, name), "utf8");
    }
  }

  const res = auditSheetWiring(fileMap, sheetJs);
  assert.match(fileMap["shell-views.js"], /<dialog\b[^>]*class="[^"]*\bsheet\b[^"]*\bha-pop\b[^"]*"[^>]*id="ha-pop"/,
    "#ha-pop must reuse <dialog class=\"sheet ha-pop\">");
  assert.ok(sheetJs.includes("max-width: 760px"), "app-mobile-sheet.js must cover foldable widths up to 760px");
  assert.ok(res.discoveredDialogs.length >= 25, `expected >= 25 discovered dialogs, got ${res.discoveredDialogs.length}`);
  assert.ok(res.discoveredNonDialogSheets.length >= 3, `expected >= 3 non-dialog sheets, got ${res.discoveredNonDialogSheets.length}`);
  assert.deepEqual(res.unwired, [], `unwired mobile bottom-sheet panels found:\n${res.unwired.join("\n")}`);

  // Mutation self-checks: adding ANY unwired bottom panel MUST fail auditSheetWiring (R1 + R2 all 7 shapes)
  const mutations = [
    ["non-dialog .sheet + .pop-handle", { "fake-pop.js": `el.innerHTML = '<div class="foo-pop sheet"><div class="pop-handle"></div></div>';` }],
    ["bare <dialog> without class", { "bare-dlg.js": `el.innerHTML = '<dialog id="bare">bare</dialog>';` }],
    ["createElement(dialog) + classList.add", { "cl-dlg.js": `const d = document.createElement("dialog"); d.classList.add("orphan-panel");` }],
    ["createElement(dialog) without class", { "nocls-dlg.js": `const d = document.createElement("dialog"); document.body.append(d);` }],
    ["JS className = 'foo-pop sheet' without handle", { "js-sheet.js": `const div = document.createElement("div"); div.className = "foo-pop sheet";` }],
    ["unwired <section class='foo-drawer'><div class='sheet-handle'> inside existing wired file", {
      "shell-views.js": fileMap["shell-views.js"] + `\nconst bad = '<section class="foo-drawer"><div class="sheet-handle"></div></section>';`,
    }],
    ["JS foo.className = 'foo-pop sheet' + handle inside app-pickers.js", {
      "app-pickers.js": fileMap["app-pickers.js"] + `\nconst foo = document.createElement("div"); foo.className = "foo-pop sheet"; foo.innerHTML = '<div class="pop-handle"></div>';`,
    }],
  ];
  for (const [label, extra] of mutations) {
    const mutated = auditSheetWiring({ ...fileMap, ...extra }, sheetJs);
    assert.ok(mutated.unwired.length > 0, `source audit MUST reject mutation: ${label}`);
  }
});

test("#ha-pop 390px/710px swipe, unclipped 44x44 close hit target, breakpoint crossing (710<->840/1440), and desktop Enter focus", async (t) => {
  // Part A: 390px and 710px (ZH & EN) swipe, backdrop, Escape, close btn, Back, and P2 unclipped 44x44 hit area
  for (const cfg of [
    { width: 390, height: 844, lang: "zh", route: "?ha=update&clean#/" },
    { width: 710, height: 844, lang: "zh", route: "?ha=update&clean#/collie" },
    { width: 390, height: 844, lang: "en", route: "?ha=update&clean#/" },
    { width: 710, height: 844, lang: "en", route: "?ha=update&clean#/collie" },
  ]) {
    const { page, cdp } = await openDemo(t, cfg, cfg.route);
    await ensureNavDevicesVisible(page);
    const scrollBefore = await page.evaluate(() => {
      const s = document.querySelector(".side-scroll");
      if (s && s.scrollHeight > s.clientHeight) s.scrollTop = 24;
      return Math.round(s?.scrollTop || 0);
    });

    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(220);

    const openAudit = await page.evaluate(({ lang }) => {
      const pop = document.getElementById("ha-pop");
      const closeBtn = document.getElementById("ha-pop-close");
      const cr = closeBtn.getBoundingClientRect();
      const cs = getComputedStyle(closeBtn);
      const after = getComputedStyle(closeBtn, "::after");
      const inset = parseFloat(after.top) || 0;
      const hitLeft = Math.max(0, cr.left + inset);
      const hitRight = Math.min(window.innerWidth, cr.right - inset);
      const hitTop = Math.max(0, cr.top + inset);
      const hitBottom = Math.min(window.innerHeight, cr.bottom - inset);
      const box = pop.getBoundingClientRect();
      return {
        tag: pop.tagName,
        isSheet: pop.classList.contains("sheet"),
        isModal: pop.matches(":modal"),
        handleVisible: pop.querySelector(".sheet-handle")?.offsetHeight > 0,
        closeW: Math.round(cr.width),
        closeH: Math.round(cr.height),
        marginRight: cs.marginRight,
        hitW: Math.round(hitRight - hitLeft),
        hitH: Math.round(hitBottom - hitTop),
        bottomAnchored: Math.abs(window.innerHeight - box.bottom) <= 2,
        cjk: lang === "en" ? /[\u4e00-\u9fff]/.test(pop.textContent || "") : false,
      };
    }, { lang: cfg.lang });
    assert.equal(openAudit.tag, "DIALOG", `#ha-pop tag at ${cfg.width}px`);
    assert.equal(openAudit.isSheet, true, `#ha-pop reuses .sheet at ${cfg.width}px`);
    assert.equal(openAudit.isModal, true, `#ha-pop opens modal on mobile ${cfg.width}px`);
    assert.equal(openAudit.handleVisible, true, `#ha-pop shows drag handle at ${cfg.width}px`);
    assert.equal(openAudit.bottomAnchored, true, `#ha-pop anchored to bottom at ${cfg.width}px`);
    assert.equal(openAudit.closeW, 32, `#ha-pop-close visible width stays 32px at ${cfg.width}px`);
    assert.equal(openAudit.closeH, 32, `#ha-pop-close visible height stays 32px at ${cfg.width}px`);
    assert.equal(openAudit.marginRight, "0px", `#ha-pop-close must zero .sheet-head negative margin-right at ${cfg.width}px`);
    assert.ok(openAudit.hitW >= 44 && openAudit.hitH >= 44, `#ha-pop-close unclipped hit target must be >=44x44, got ${openAudit.hitW}x${openAudit.hitH}`);
    assert.equal(openAudit.cjk, false, `zero CJK in EN #ha-pop at ${cfg.width}px`);

    const box = await page.locator("#ha-pop").boundingBox();
    // Short pull snaps back
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 42, steps: 6, pause: 25 });
    await page.waitForFunction(() => !document.getElementById("ha-pop").classList.contains("sheet-pulling"), { timeout: 3000 });
    assert.equal(await page.evaluate(() => document.getElementById("ha-pop").open), true, `short pull snaps back (${cfg.width}px)`);

    // Full pull closes + restores focus & scroll
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 210, steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    const afterSwipe = await page.evaluate(() => ({
      activeId: document.activeElement?.id || "",
      scrollTop: Math.round(document.querySelector(".side-scroll")?.scrollTop || 0),
    }));
    assert.equal(afterSwipe.activeId, "nav-devices", `focus returns to trigger after swipe (${cfg.width}px)`);
    assert.equal(afterSwipe.scrollTop, scrollBefore, `background scroll unchanged (${cfg.width}px)`);

    // Backdrop tap, Escape, Close button, History Back
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(180);
    await page.mouse.click(box.x + box.width / 2, 24);
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);

    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.keyboard.press("Escape");
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);

    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.locator("#ha-pop-close").tap();
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);

    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.goBack();
    await page.waitForFunction(() => !document.getElementById("ha-pop").open);
  }

  // Part B (P1-2): Crossing 760px breakpoint (710->840 foldable unfold & 1440->710 narrow) keeps #ha-pop open!
  {
    const { page } = await openDemo(t, { width: 710, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/collie");
    await ensureNavDevicesVisible(page);
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    assert.equal(await page.evaluate(() => document.getElementById("ha-pop").matches(":modal")), true, "starts modal at 710px");

    await page.setViewportSize({ width: 840, height: 844 });
    await page.waitForTimeout(250);
    const unfolded = await page.evaluate(() => {
      const pop = document.getElementById("ha-pop");
      const scrim = document.getElementById("ha-pop-scrim");
      return { open: pop.open, hidden: pop.hidden, isModal: pop.matches(":modal"), scrimHidden: scrim.hidden };
    });
    assert.deepEqual(unfolded, { open: true, hidden: false, isModal: false, scrimHidden: false },
      "unfolding 710->840 must keep #ha-pop open as non-modal popover");

    await page.setViewportSize({ width: 710, height: 844 });
    await page.waitForTimeout(250);
    const folded = await page.evaluate(() => {
      const pop = document.getElementById("ha-pop");
      const scrim = document.getElementById("ha-pop-scrim");
      return { open: pop.open, hidden: pop.hidden, isModal: pop.matches(":modal"), scrimHidden: scrim.hidden };
    });
    assert.deepEqual(folded, { open: true, hidden: false, isModal: true, scrimHidden: true },
      "folding 840->710 must keep #ha-pop open as modal drawer");
  }

  // Part C (P1-4 & P1-2): Desktop 1440 keyboard Enter on #nav-devices preserves focus & toggles closed,
  // and shrinking 1440->710 keeps #ha-pop open.
  {
    const { page } = await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "?ha=update&clean#/collie");
    await page.locator("#nav-devices").focus();
    await page.keyboard.press("Enter");
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(120);
    const afterOpen = await page.evaluate(() => ({
      open: document.getElementById("ha-pop").open,
      isModal: document.getElementById("ha-pop").matches(":modal"),
      activeId: document.activeElement?.id || "",
    }));
    assert.deepEqual(afterOpen, { open: true, isModal: false, activeId: "nav-devices" },
      "desktop Enter open must keep focus on #nav-devices (matching main)");

    await page.keyboard.press("Enter");
    await page.waitForFunction(() => !document.getElementById("ha-pop").open && document.getElementById("ha-pop").hidden);
    await page.waitForTimeout(180);

    // Reopen at 1440 and shrink to 710 -> stays open
    await page.keyboard.press("Enter");
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.setViewportSize({ width: 710, height: 844 });
    await page.waitForTimeout(250);
    const shrunk = await page.evaluate(() => ({
      open: document.getElementById("ha-pop").open,
      hidden: document.getElementById("ha-pop").hidden,
      isModal: document.getElementById("ha-pop").matches(":modal"),
    }));
    assert.deepEqual(shrunk, { open: true, hidden: false, isModal: true },
      "shrinking desktop 1440->710 must keep #ha-pop open as modal drawer");
  }
});

test("P1-1: zero backdrop-click regression on desktop/mobile dialogs & unsaved bookmark edits protected on swipe", async (t) => {
  // Helper to open real #bm-edit-sheet from the bookmark panel in #/collie
  async function openRealBookmarkEdit(page, mobile = false) {
    if (await page.locator("#task-panel:not([hidden])").count() === 0) {
      await page.locator("#task-btn").click();
      await page.locator("#task-panel:not([hidden])").waitFor({ state: "visible" });
    }
    const bmTab = page.locator("#task-panel [data-tp-tab='bookmarks'], #task-panel button").filter({ hasText: /书签|Bookmarks/ }).first();
    await bmTab.waitFor({ state: "visible" });
    await bmTab.click();
    if (mobile) {
      const moreBtn = page.locator("#task-panel [data-bm-more]").first();
      await moreBtn.waitFor({ state: "visible" });
      await moreBtn.tap();
      const editOpt = page.locator("button[data-row-pop='edit']").first();
      await editOpt.waitFor({ state: "visible" });
      await editOpt.tap();
    } else {
      const bmRow = page.locator("#task-panel [data-bm-open]").first();
      await bmRow.waitFor({ state: "visible" });
      await bmRow.click();
      const editBtn = page.locator("[data-bm-r-edit]").first();
      await editBtn.waitFor({ state: "visible" });
      await editBtn.click();
    }
    await page.locator("#bm-edit-sheet[open]").waitFor({ state: "visible" });
  }

  // 1. Desktop 1440: unsaved bookmark note survives outside click AND drag-select release outside;
  //    5 desktop dialogs (#task-reminder, #wb-confirm, #wb-snooze, #router-picker, #github-settings)
  //    do NOT close on outside click (matching main).
  {
    const { page } = await openDemo(t, { width: 1440, height: 900, mobile: false, lang: "zh" }, "?ha=update&clean#/collie");
    await openRealBookmarkEdit(page);
    await page.locator("#bm-ed-note").fill("unsaved desktop note");
    const box = await page.locator("#bm-edit-sheet").boundingBox();
    // Click outside
    await page.mouse.click(Math.max(10, box.x - 40), Math.max(10, box.y - 20));
    await page.waitForTimeout(120);
    assert.equal(await page.evaluate(() => document.getElementById("bm-edit-sheet")?.open), true, "1440 outside click must not close #bm-edit-sheet");
    assert.equal(await page.locator("#bm-ed-note").inputValue(), "unsaved desktop note");

    // Drag-select inside #bm-ed-note and release outside dialog
    const noteBox = await page.locator("#bm-ed-note").boundingBox();
    await page.mouse.move(noteBox.x + 12, noteBox.y + 12);
    await page.mouse.down();
    await page.mouse.move(Math.max(8, box.x - 60), Math.max(8, box.y - 20), { steps: 6 });
    await page.mouse.up();
    await page.waitForTimeout(120);
    assert.equal(await page.evaluate(() => document.getElementById("bm-edit-sheet")?.open), true, "1440 drag-select releasing outside must not close #bm-edit-sheet");
    assert.equal(await page.locator("#bm-ed-note").inputValue(), "unsaved desktop note");
    await page.locator("#bm-edit-sheet [data-bm-edit-cancel]").first().click();
    await page.waitForFunction(() => !document.getElementById("bm-edit-sheet"));

    // 5 desktop dialogs must NOT close on backdrop click (matching main)
    for (const id of ["task-reminder", "wb-confirm", "wb-snooze", "router-picker", "github-settings"]) {
      await page.evaluate((dlgId) => {
        const d = document.getElementById(dlgId);
        d.hidden = false;
        if (!d.open) d.showModal();
      }, id);
      await page.waitForTimeout(60);
      await page.mouse.click(12, 12);
      await page.waitForTimeout(100);
      assert.equal(await page.evaluate((dlgId) => document.getElementById(dlgId).open, id), true,
        `desktop #${id} must NOT close on backdrop click (matching main)`);
      await page.evaluate((dlgId) => document.getElementById(dlgId).close(), id);
      await page.waitForTimeout(150);
    }
  }

  // 2. Mobile 390px: #bm-edit-sheet with unsaved note stays open on outside tap AND springs back on swipe-down;
  //    clean #bm-edit-sheet (unedited) closes on swipe-down!
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/collie");
    await openRealBookmarkEdit(page, true);
    const origNote = await page.locator("#bm-ed-note").inputValue();
    await page.locator("#bm-ed-note").fill("unsaved mobile note");
    await page.waitForTimeout(120);
    const box = await page.locator("#bm-edit-sheet").boundingBox();
    // Outside tap must NOT close (matching main)
    await page.mouse.click(box.x + box.width / 2, Math.max(8, box.y / 2));
    await page.waitForTimeout(120);
    assert.equal(await page.evaluate(() => document.getElementById("bm-edit-sheet")?.open), true, "390 outside tap must not close #bm-edit-sheet");
    assert.equal(await page.locator("#bm-ed-note").inputValue(), "unsaved mobile note");

    // Swipe-down with unsaved edits must spring back and keep content!
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 220, steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("bm-edit-sheet")?.classList.contains("sheet-pulling"), { timeout: 3000 });
    assert.equal(await page.evaluate(() => document.getElementById("bm-edit-sheet")?.open), true, "390 swipe-down with unsaved note must not drop content");
    assert.equal(await page.locator("#bm-ed-note").inputValue(), "unsaved mobile note");

    // Revert unsaved note back to initial value -> swipe-down MUST close cleanly!
    await page.locator("#bm-ed-note").fill(origNote);
    await page.waitForTimeout(100);
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("bm-edit-sheet"))), false,
      "reverting #bm-ed-note back to initial snapshot clears dirty state");
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 220, steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("bm-edit-sheet"), { timeout: 3000 });

    // Clean #bm-edit-sheet (unedited) closes on swipe-down immediately
    await openRealBookmarkEdit(page, true);
    await page.waitForTimeout(180);
    const cleanBox = await page.locator("#bm-edit-sheet").boundingBox();
    await touchSwipe(page, cdp, { x: cleanBox.x + cleanBox.width / 2, fromY: cleanBox.y + 18, toY: cleanBox.y + 220, steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("bm-edit-sheet"), { timeout: 3000 });
  }

  // 3. R2 P1: Real-entry form sheets with JS-populated initial values (#launch, #wb-edit Add & Edit, #task-reminder):
  //    untouched -> swipe closes; edited -> swipe springs back; reverted back to initial -> swipe closes!
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/");

    // 3a. Real #launch ("新建会话") via #new-btn
    const newBtn = page.locator("#new-btn");
    await newBtn.waitFor({ state: "visible" });
    await newBtn.tap();
    await page.locator("#launch[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(220);
    // Focus input without editing -> must STILL be clean and swipe closed!
    const launchName = page.locator("#l-name");
    const origName = await launchName.inputValue();
    await launchName.focus();
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("launch"))), false,
      "#launch untouched (even after focus) must not be treated as dirty");
    const lbox1 = await page.locator("#launch[open]").boundingBox();
    await touchSwipe(page, cdp, { x: lbox1.x + lbox1.width / 2, fromY: lbox1.y + 18, toY: Math.min(836, lbox1.y + 220), steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("launch").open, { timeout: 3000 });

    // Reopen #launch, edit #l-name -> swipe springs back and keeps input; revert -> swipe closes!
    await newBtn.tap();
    await page.locator("#launch[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(160);
    await launchName.fill("draft-worker");
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("launch"))), true,
      "#launch with edited name must be guarded");
    const lbox2 = await page.locator("#launch[open]").boundingBox();
    await touchSwipe(page, cdp, { x: lbox2.x + lbox2.width / 2, fromY: lbox2.y + 18, toY: Math.min(836, lbox2.y + 220), steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("launch").classList.contains("sheet-pulling"), { timeout: 3000 });
    assert.equal(await page.evaluate(() => document.getElementById("launch").open), true, "#launch edited must stay open on swipe");
    assert.equal(await launchName.inputValue(), "draft-worker");
    await launchName.fill(origName);
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("launch"))), false,
      "#launch reverted back to initial name must clear dirty state");
    await touchSwipe(page, cdp, { x: lbox2.x + lbox2.width / 2, fromY: lbox2.y + 18, toY: Math.min(836, lbox2.y + 220), steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("launch").open, { timeout: 3000 });

    // 3b. Real #wb-edit Add module AND Edit module on #/wb/_/modules & #/wb/_/settings (without ?clean so workbench is enabled)
    const wb = await openDemo(t, { width: 390, height: 844, mobile: true, lang: "zh" }, "#/wb/_/modules");
    const addModBtn = wb.page.locator("#wb-acts [data-wb-add-module]").first();
    await addModBtn.waitFor({ state: "visible" });
    await addModBtn.tap();
    await wb.page.locator("#wb-edit[open]").waitFor({ state: "visible" });
    await wb.page.waitForTimeout(200);
    const wbBox1 = await wb.page.locator("#wb-edit[open]").boundingBox();
    await touchSwipe(wb.page, wb.cdp, { x: wbBox1.x + wbBox1.width / 2, fromY: wbBox1.y + 18, toY: Math.min(836, wbBox1.y + 220), steps: 10, pause: 14 });
    await wb.page.waitForFunction(() => !document.getElementById("wb-edit").open, { timeout: 3000 });

    // Edit existing workbench module -> untouched closes; edited springs back; reverted closes!
    await wb.page.evaluate(() => { location.hash = "#/wb/_/settings"; });
    const editModBtn = wb.page.locator("#v-wb [data-wb-edit] >> visible=true").first();
    await editModBtn.waitFor({ state: "visible" });
    await editModBtn.tap();
    await wb.page.locator("#wb-edit[open]").waitFor({ state: "visible" });
    await wb.page.waitForTimeout(200);
    const wbTitle = wb.page.locator("#wb-title");
    await wbTitle.waitFor({ state: "visible" });
    const origWbTitle = await wbTitle.inputValue();
    const wbBox2 = await wb.page.locator("#wb-edit[open]").boundingBox();
    await touchSwipe(wb.page, wb.cdp, { x: wbBox2.x + wbBox2.width / 2, fromY: wbBox2.y + 18, toY: Math.min(836, wbBox2.y + 220), steps: 10, pause: 14 });
    await wb.page.waitForFunction(() => !document.getElementById("wb-edit").open, { timeout: 3000 });

    await editModBtn.tap();
    await wb.page.locator("#wb-edit[open]").waitFor({ state: "visible" });
    await wb.page.waitForTimeout(160);
    await wbTitle.fill(origWbTitle + " (draft)");
    const wbBox3 = await wb.page.locator("#wb-edit[open]").boundingBox();
    await touchSwipe(wb.page, wb.cdp, { x: wbBox3.x + wbBox3.width / 2, fromY: wbBox3.y + 18, toY: Math.min(836, wbBox3.y + 220), steps: 10, pause: 14 });
    await wb.page.waitForFunction(() => !document.getElementById("wb-edit").classList.contains("sheet-pulling"), { timeout: 3000 });
    assert.equal(await wb.page.evaluate(() => document.getElementById("wb-edit").open), true, "#wb-edit edited must stay open on swipe");
    await wbTitle.fill(origWbTitle);
    await touchSwipe(wb.page, wb.cdp, { x: wbBox3.x + wbBox3.width / 2, fromY: wbBox3.y + 18, toY: Math.min(836, wbBox3.y + 220), steps: 10, pause: 14 });
    await wb.page.waitForFunction(() => !document.getElementById("wb-edit").open, { timeout: 3000 });

    // 3c. #task-reminder with JS-populated #task-reminder-at.value (exact app-task-panel.js:616 pattern):
    //     untouched closes; edited springs back; reverted back to JS-populated value closes!
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.locator("#v-duomu:not([hidden])").waitFor({ state: "visible" });
    await page.evaluate(() => {
      const dlg = document.getElementById("task-reminder");
      const inp = document.getElementById("task-reminder-at");
      inp.value = "2026-12-31T10:30";
      dlg.showModal();
    });
    await page.waitForTimeout(180);
    const trBox1 = await page.locator("#task-reminder[open]").boundingBox();
    await touchSwipe(page, cdp, { x: trBox1.x + trBox1.width / 2, fromY: trBox1.y + 18, toY: Math.min(836, trBox1.y + 220), steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("task-reminder").open, { timeout: 3000 });
    await page.waitForTimeout(180);

    await page.evaluate(() => {
      const dlg = document.getElementById("task-reminder");
      const inp = document.getElementById("task-reminder-at");
      inp.value = "2026-12-31T10:30";
      dlg.showModal();
    });
    await page.waitForTimeout(160);
    await page.locator("#task-reminder-at").fill("2026-12-31T15:45");
    const trBox2 = await page.locator("#task-reminder[open]").boundingBox();
    await touchSwipe(page, cdp, { x: trBox2.x + trBox2.width / 2, fromY: trBox2.y + 18, toY: Math.min(836, trBox2.y + 220), steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("task-reminder").classList.contains("sheet-pulling"), { timeout: 3000 });
    assert.equal(await page.evaluate(() => document.getElementById("task-reminder").open), true, "#task-reminder edited must stay open on swipe");
    await page.locator("#task-reminder-at").fill("2026-12-31T10:30");
    await touchSwipe(page, cdp, { x: trBox2.x + trBox2.width / 2, fromY: trBox2.y + 18, toY: Math.min(836, trBox2.y + 220), steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("task-reminder").open, { timeout: 3000 });
  }
});

test("Real-entry E2E: EVERY mobile bottom panel opens and closes via real touch swipe (390px + 710px)", async (t) => {
  // 1. All static mounted <dialog class="sheet"> + brand-new synthetic <dialog class="sheet"> at 390px
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?ha=update&clean#/collie");
    const sheetIds = await page.evaluate(() =>
      [...document.querySelectorAll("dialog.sheet")].map((d) => d.id).filter(Boolean));
    assert.ok(sheetIds.length >= 12, `expected >= 12 mounted dialog.sheet elements, got ${sheetIds.length}`);

    await page.evaluate(() => {
      const dlg = document.createElement("dialog");
      dlg.id = "synthetic-future-sheet";
      dlg.className = "sheet";
      dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
        <header class="sheet-head"><h3>Future Sheet</h3></header>
        <div class="sheet-body" style="padding:16px">Auto swipe works without extra code</div>`;
      document.body.append(dlg);
    });
    sheetIds.push("synthetic-future-sheet");

    await page.evaluate(() => {
      const v = document.querySelector("#v-duomu > .viewer");
      if (v) v.scrollTop = Math.min(80, Math.max(0, v.scrollHeight - v.clientHeight));
    });

    for (const id of sheetIds) {
      if (id === "ha-pop") continue;
      const scrollBefore = await page.evaluate(() => Math.round(document.querySelector("#v-duomu > .viewer")?.scrollTop || 0));
      const opened = await page.evaluate((dlgId) => {
        const d = document.getElementById(dlgId);
        if (!d) return false;
        d.hidden = false;
        if (!d.open) d.showModal();
        const body = d.querySelector(".sheet-body, .wb-command-results, .sh-list, .scope-sheet-body");
        if (body && body.offsetHeight < 40) body.style.minHeight = "120px";
        if (d.getBoundingClientRect().height < 60) d.style.minHeight = "160px";
        return d.open && d.getBoundingClientRect().height >= 40;
      }, id);
      assert.equal(opened, true, `could not open dialog.sheet#${id}`);
      await page.waitForTimeout(160);

      const start = await page.evaluate((dlgId) => {
        const d = document.getElementById(dlgId);
        const r = d.getBoundingClientRect();
        const handle = d.querySelector(".sheet-handle, .sh-grab, .sheet-head h3, .sheet-head");
        const hr = handle?.getBoundingClientRect();
        if (hr && hr.width > 0 && hr.height > 0 && !handle.matches("input, textarea, select")) {
          return {
            x: Math.min(r.right - 12, Math.max(r.left + 12, hr.left + Math.min(40, hr.width / 2))),
            y: Math.min(r.bottom - 8, Math.max(r.top + 8, hr.top + hr.height / 2)),
          };
        }
        const nonInput = d.querySelector(".wb-command-results, .sheet-body");
        if (nonInput && nonInput.getBoundingClientRect().height >= 24) {
          const nr = nonInput.getBoundingClientRect();
          return { x: nr.left + nr.width / 2, y: nr.top + 14 };
        }
        return { x: r.left + 10, y: r.top + 10 };
      }, id);
      await touchSwipe(page, cdp, { x: start.x, fromY: start.y, toY: Math.min(840, start.y + 220), steps: 8, pause: 12 });
      const closed = await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 })
        .then(() => true).catch(() => false);
      assert.equal(closed, true, `dialog.sheet#${id} failed to close via swipe-down`);
      if (id !== "share-sheet") {
        const scrollAfter = await page.evaluate(() => Math.round(document.querySelector("#v-duomu > .viewer")?.scrollTop || 0));
        assert.equal(scrollAfter, scrollBefore, `scroll preserved after swiping #${id}`);
      }

      // Escape still closes it
      await page.evaluate((dlgId) => { const d = document.getElementById(dlgId); if (d && !d.open) d.showModal(); }, id);
      await page.waitForTimeout(50);
      await page.keyboard.press("Escape");
      await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 });
    }

    // 2. Real #pick-pop.sheet (390px)
    await page.evaluate(() => { location.hash = "#/collie"; });
    const pickBtn = page.locator("#v-duomu .composer #t-machine + button.pick");
    await pickBtn.waitFor({ state: "visible" });
    await pickBtn.tap();
    await page.locator("#pick-pop.sheet:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(180);
    const pbox = await page.locator("#pick-pop.sheet").boundingBox();
    await touchSwipe(page, cdp, { x: pbox.x + pbox.width / 2, fromY: pbox.y + 18, toY: pbox.y + 200, steps: 8, pause: 14 });
    await page.waitForFunction(() => document.getElementById("pick-pop").hidden, { timeout: 3000 });

    // 3. Real .proj-more-pop.sheet (390px — MUST open, never skip!)
    await page.locator("#v-duomu > .d-head > .back").tap();
    await page.locator("body.mob-drawer-open").waitFor({ state: "attached" });
    const moreBtn = page.locator("[data-proj-more]").first();
    await moreBtn.waitFor({ state: "visible" });
    await moreBtn.tap();
    await page.locator(".proj-more-pop.sheet:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    const mbox = await page.locator(".proj-more-pop.sheet").boundingBox();
    await touchSwipe(page, cdp, { x: mbox.x + mbox.width / 2, fromY: mbox.y + 16, toY: mbox.y + 200, steps: 8, pause: 14 });
    await page.waitForFunction(() => document.querySelector(".proj-more-pop")?.hidden, { timeout: 3000 });
  }

  // 4. Real .kb-map-inspector.mobile-open at BOTH 390px AND 710px!
  for (const width of [390, 710]) {
    const { page, cdp } = await openDemo(t, { width, height: 844, lang: "zh" }, "?clean#/auto/kb/map");
    const treeTab = page.locator(".kb-map-bar [data-kb-map-mode='tree']");
    await treeTab.waitFor({ state: "visible" });
    await treeTab.tap();
    const node = page.locator("#kb-map-canvas [data-kb-map-select]").first();
    await node.waitFor({ state: "visible" });
    await node.tap();
    await page.locator(".kb-map-inspector.mobile-open:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    const kbox = await page.locator(".kb-map-inspector.mobile-open").boundingBox();
    await touchSwipe(page, cdp, { x: kbox.x + kbox.width / 2, fromY: kbox.y + 18, toY: Math.min(836, kbox.y + 220), steps: 8, pause: 14 });
    await page.waitForFunction(() => !document.querySelector(".kb-map-inspector.mobile-open"), { timeout: 3000 });
  }

  // 5. Real dialog.sheet.mt-sheet at BOTH 390px AND 710px (clean swipe closes; dirty swipe triggers discard guard!)
  for (const width of [390, 710]) {
    const { page, cdp } = await openDemo(t, { width, height: 844, lang: "zh" }, "?clean#/auto/hooks/ext/larkx");
    const editTriggerBtn = page.locator("[data-mt-open], [data-mt-add]").first();
    await editTriggerBtn.waitFor({ state: "visible" });
    await editTriggerBtn.tap();
    await page.locator("dialog.mt-sheet[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(220);
    const mtBox = await page.locator("dialog.mt-sheet[open]").boundingBox();
    await touchSwipe(page, cdp, { x: mtBox.x + mtBox.width / 2, fromY: mtBox.y + 18, toY: Math.min(836, mtBox.y + 220), steps: 8, pause: 14 });
    await page.waitForFunction(() => !document.querySelector("dialog.mt-sheet[open]"), { timeout: 3000 });

    if (width === 390) {
      // Dirty .mt-sheet swipe must trigger its existing discard confirm rather than dropping edits
      await editTriggerBtn.tap();
      await page.locator("dialog.mt-sheet[open]").waitFor({ state: "visible" });
      const nameInput = page.locator("dialog.mt-sheet [data-mt-field='name']").first();
      await nameInput.waitFor({ state: "visible" });
      await nameInput.fill("dirty trigger title");
      await page.locator("dialog.mt-sheet [data-mt-dirty-note]:not([hidden])").waitFor({ state: "visible" });
      const dirtyBox = await page.locator("dialog.mt-sheet[open]").boundingBox();
      await touchSwipe(page, cdp, { x: dirtyBox.x + dirtyBox.width / 2, fromY: dirtyBox.y + 18, toY: Math.min(836, dirtyBox.y + 220), steps: 8, pause: 14 });
      await page.waitForTimeout(300);
      assert.equal(await page.evaluate(() => Boolean(document.querySelector("dialog.mt-sheet[open]"))), true,
        "dirty .mt-sheet must stay open / prompt discard on swipe-down");
    }
  }

  // 6. Real .ta-pop.sheet (top alert snooze recall sheet) at 390px
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?resource-alert=all&clean#/collie");
    const snoozeBtn = page.locator("#resource-alert-bar [data-ta-snooze-open]").first();
    await snoozeBtn.waitFor({ state: "visible" });
    await snoozeBtn.tap();
    const pickDur = page.locator("#resource-alert-bar [data-ta-pick]").first();
    await pickDur.waitFor({ state: "visible" });
    await pickDur.tap();
    const recallBtn = page.locator("#top-alert-recall-btn");
    await recallBtn.waitFor({ state: "visible" });
    await recallBtn.tap();
    await page.locator(".ta-pop.sheet:not([hidden])").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    const tbox = await page.locator(".ta-pop.sheet:not([hidden])").boundingBox();
    await touchSwipe(page, cdp, { x: tbox.x + tbox.width / 2, fromY: tbox.y + 16, toY: Math.min(836, tbox.y + 200), steps: 8, pause: 14 });
    await page.waitForFunction(() => !document.querySelector(".ta-pop.sheet:not([hidden])"), { timeout: 3000 });
  }

  // 7. Real dialog.lark-inbox-menu (Feishu group receipt sheet) at 390px
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?clean#/auto/inbox");
    const groupRow = page.locator("button, a, .conv-row, .inbox-conv").filter({ hasText: /发布值班群/ }).first();
    await groupRow.waitFor({ state: "visible" });
    await groupRow.tap();
    const receiptBtn = page.locator("[data-lark-readers]").first();
    await receiptBtn.waitFor({ state: "visible" });
    await receiptBtn.tap();
    await page.locator("dialog.lark-inbox-menu[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(220);
    const lbox = await page.locator("dialog.lark-inbox-menu[open]").boundingBox();
    await touchSwipe(page, cdp, { x: lbox.x + lbox.width / 2, fromY: lbox.y + 16, toY: Math.min(836, lbox.y + 220), steps: 8, pause: 14 });
    await page.waitForFunction(() => !document.querySelector("dialog.lark-inbox-menu[open]"), { timeout: 3000 });
  }

  // 8. Real dialog.sheet.mem-cite-sheet at 390px (at 710px app-memory-cite uses floating #mem-cite-pop)
  {
    const { page, cdp } = await openDemo(t, { width: 390, height: 844, lang: "zh" }, "?clean#/collie");
    const citeBtn = page.locator(".mem-cite").first();
    await citeBtn.waitFor({ state: "visible" });
    await citeBtn.tap();
    await page.locator("#mem-cite-sheet[open]").waitFor({ state: "visible" });
    await page.waitForTimeout(200);
    const cbox = await page.locator("#mem-cite-sheet[open]").boundingBox();
    await touchSwipe(page, cdp, { x: cbox.x + cbox.width / 2, fromY: cbox.y + 16, toY: Math.min(836, cbox.y + 220), steps: 8, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("mem-cite-sheet")?.open, { timeout: 3000 });
  }
});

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


  // 1. R3 P1-A: #bm-edit-sheet real .tap() on tag chip -> springs back; tap same chip again -> closes!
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

    // Tap the same tag chip again to revert -> swipe-down MUST close cleanly!
    await page.locator(`#bm-edit-sheet [data-pick-tag="${pickedTag}"]`).tap();
    assert.equal(await page.locator("#bm-ed-tags").inputValue(), origTags, "tapping tag chip again reverts #bm-ed-tags");
    await swipeDialogDown(page, cdp, "#bm-edit-sheet[open]");
    await page.waitForFunction(() => !document.getElementById("bm-edit-sheet"), { timeout: 3000 });
  }

  // 2. R3 P1-B: #launch real .tap() on directory item -> springs back; tap #dir-up back to initial -> closes!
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

    // Tap #dir-up to return to original cwd -> swipe-down MUST close cleanly!
    await page.locator("#dir-up").tap();
    assert.equal(await page.locator("#l-cwd").inputValue(), origCwd, "#dir-up reverts #l-cwd back to initial");
    await swipeDialogDown(page, cdp, "#launch[open]");
    await page.waitForFunction(() => !document.getElementById("launch").open, { timeout: 3000 });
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

    // 3b. Typed text in #pb-ed-label -> springs back; reverted -> closes!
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
    await page.waitForFunction(() => !document.querySelector("dialog.pb-editor-sheet[open]"), { timeout: 3000 });

    // 3c. Tapping a different mode button (re-renders editorDlg.innerHTML!) -> springs back; tapping original mode -> closes!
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
    await page.waitForFunction(() => !document.querySelector("dialog.pb-editor-sheet[open]"), { timeout: 3000 });
  }

  // 4. R3 P1-D: #wb-edit segmented button toggle, #prompt-library list->editor, #scope-sheet, #github-settings & uncertain fallback
  {
    // 4a. #wb-edit [data-seg="share"] toggle -> springs back; revert -> closes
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
    await wb.page.waitForFunction(() => !document.getElementById("wb-edit").open, { timeout: 3000 });

    // 4b. #prompt-library (list -> editor): untouched closes, typed springs back, cleared closes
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

    // Reopen, enter editor, type -> springs back; clear -> closes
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
    await pl.page.waitForFunction(() => !document.getElementById("prompt-library").open, { timeout: 3000 });

    // 4c. #scope-sheet: untouched closes; edited instructions springs back; reverted closes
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
    await pl.page.waitForFunction(() => !document.getElementById("scope-sheet").open, { timeout: 3000 });

    // 4d. #github-settings: repo chip add/remove springs back; revert closes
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
    await gh.page.waitForFunction(() => !document.getElementById("github-settings").open, { timeout: 3000 });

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
  //    - switch back to create -> still keeps text & springs back -> clear to "" -> closes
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

    // 1d. Switch back to create -> signup_name still MyLarkBot -> springs back; clear back to "" -> closes cleanly!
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
    await page.waitForFunction(() => !document.querySelector("dialog.lark-bot-wizard[open]"), null, { timeout: 3000 });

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

    // Edited #ask prompt springs back & keeps text; cleared closes!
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
    await page.waitForFunction(() => !document.getElementById("ask").open, null, { timeout: 3000 });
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
  //    after typing + parent DOM redraw replacing the <dialog> node, and close cleanly once reverted!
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

      // Revert value -> swipe down MUST close cleanly!
      await page.locator(`#${id} [data-r4-sweep-target="1"]`).fill(origVal);
      await swipeDialogDown(page, cdp, `#${id}[open]`);
      await page.waitForFunction((dlgId) => !document.getElementById(dlgId)?.open, id, { timeout: 3000 });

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
    await swipeCloses(page, cdp, "#router-picker");
  }
  // The sheet closes for the interrupt question and comes back when it is cancelled.
  {
    const { page, cdp } = await openDemo(t, {}, "?clean#/collie");
    await toPreview(page, "w2:p1@macbook");
    for (const text of ["", "keep this too"]) {
      if (!await isOpen(page, "#router-picker")) await toPreview(page, "w2:p1@macbook");
      await page.locator(note).fill(text);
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
    await swipeCloses(page, cdp, wizard);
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
