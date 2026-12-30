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
//    regression on desktop/mobile and unsaved bookmark protection on swipe-down.
// Scroll-first drags and edits in other panels are in mobile-sheet-edits-browser.test.mjs.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { ensureNavDevicesVisible, openDemo, staysAfterUndo, touchSwipe } from "./mobile-sheet-harness.mjs";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));
const WEB_DIR = path.join(ROOT, "web");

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

test("#ha-pop 390px/599px swipe, unclipped 44x44 close hit target, breakpoint crossing (599<->710/1440), and desktop Enter focus", async (t) => {
  // Part A: 390px and 599px (ZH & EN) swipe, backdrop, Escape, close btn, Back, and P2 unclipped 44x44 hit area
  for (const cfg of [
    { width: 390, height: 844, lang: "zh", route: "?ha=update&clean#/" },
    { width: 599, height: 844, lang: "zh", route: "?ha=update&clean#/" },
    { width: 390, height: 844, lang: "en", route: "?ha=update&clean#/" },
    { width: 599, height: 844, lang: "en", route: "?ha=update&clean#/" },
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

  // Part B (P1-2): Crossing 599.98px breakpoint (599->710 foldable unfold & 1440->599 narrow) keeps #ha-pop open!
  {
    const { page } = await openDemo(t, { width: 599, height: 844, mobile: true, lang: "zh" }, "?ha=update&clean#/");
    await ensureNavDevicesVisible(page);
    await page.locator("#nav-devices").tap();
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    assert.equal(await page.evaluate(() => document.getElementById("ha-pop").matches(":modal")), true, "starts modal at 599px");

    await page.setViewportSize({ width: 710, height: 844 });
    await page.waitForTimeout(250);
    const unfolded = await page.evaluate(() => {
      const pop = document.getElementById("ha-pop");
      const scrim = document.getElementById("ha-pop-scrim");
      return { open: pop.open, hidden: pop.hidden, isModal: pop.matches(":modal"), scrimHidden: scrim.hidden };
    });
    assert.deepEqual(unfolded, { open: true, hidden: false, isModal: false, scrimHidden: false },
      "unfolding 599->710 must keep #ha-pop open as non-modal popover");

    await page.setViewportSize({ width: 599, height: 844 });
    await page.waitForTimeout(250);
    const folded = await page.evaluate(() => {
      const pop = document.getElementById("ha-pop");
      const scrim = document.getElementById("ha-pop-scrim");
      return { open: pop.open, hidden: pop.hidden, isModal: pop.matches(":modal"), scrimHidden: scrim.hidden };
    });
    assert.deepEqual(folded, { open: true, hidden: false, isModal: true, scrimHidden: true },
      "folding 710->599 must keep #ha-pop open as modal drawer");
  }

  // Part C (P1-4 & P1-2): Desktop 1440 keyboard Enter on #nav-devices preserves focus & toggles closed,
  // and shrinking 1440->599 keeps #ha-pop open.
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

    // Reopen at 1440 and shrink to 599 -> stays open as modal drawer
    await page.keyboard.press("Enter");
    await page.locator("#ha-pop:not([hidden])").waitFor({ state: "visible" });
    await page.setViewportSize({ width: 599, height: 844 });
    await page.waitForTimeout(250);
    const shrunk = await page.evaluate(() => ({
      open: document.getElementById("ha-pop").open,
      hidden: document.getElementById("ha-pop").hidden,
      isModal: document.getElementById("ha-pop").matches(":modal"),
    }));
    assert.deepEqual(shrunk, { open: true, hidden: false, isModal: true },
      "shrinking desktop 1440->599 must keep #ha-pop open as modal drawer");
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

    // Put the note back: still counts as edited
    await page.locator("#bm-ed-note").fill(origNote);
    await page.waitForTimeout(100);
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("bm-edit-sheet"))), true,
      "putting #bm-ed-note back still counts as edited");
    await touchSwipe(page, cdp, { x: box.x + box.width / 2, fromY: box.y + 18, toY: box.y + 220, steps: 10, pause: 14 });
    await staysAfterUndo(page, "#bm-edit-sheet");

    // Clean #bm-edit-sheet (unedited) closes on swipe-down immediately
    await openRealBookmarkEdit(page, true);
    await page.waitForTimeout(180);
    const cleanBox = await page.locator("#bm-edit-sheet").boundingBox();
    await touchSwipe(page, cdp, { x: cleanBox.x + cleanBox.width / 2, fromY: cleanBox.y + 18, toY: cleanBox.y + 220, steps: 10, pause: 14 });
    await page.waitForFunction(() => !document.getElementById("bm-edit-sheet"), { timeout: 3000 });
  }

  // 3. R2 P1: Real-entry form sheets with JS-populated initial values (#launch, #wb-edit Add & Edit, #task-reminder):
  //    untouched -> swipe closes; edited -> swipe springs back; put back -> still springs back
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

    // Reopen #launch, edit #l-name -> swipe springs back and keeps input; put back -> still springs back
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
    assert.equal(await page.evaluate(() => globalThis.duomuSheetGuard.hasUnsavedSheetEdits(document.getElementById("launch"))), true,
      "putting the #launch name back still counts as edited");
    await touchSwipe(page, cdp, { x: lbox2.x + lbox2.width / 2, fromY: lbox2.y + 18, toY: Math.min(836, lbox2.y + 220), steps: 10, pause: 14 });
    await staysAfterUndo(page, "#launch");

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

    // Edit existing workbench module -> untouched closes; edited springs back, also after putting it back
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
    await staysAfterUndo(wb.page, "#wb-edit");

    // 3c. #task-reminder with JS-populated #task-reminder-at.value (exact app-task-panel.js:616 pattern):
    //     untouched closes; edited springs back; also after putting the value back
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
    await staysAfterUndo(page, "#task-reminder");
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

    const expectedScroll = await page.evaluate(() => {
      const v = document.querySelector("#v-duomu > .viewer");
      if (!v) return 0;
      v.scrollTop = Math.min(80, Math.max(0, v.scrollHeight - v.clientHeight));
      return Math.round(v.scrollTop);
    });
    assert.ok(expectedScroll > 0, `expected scrollable #v-duomu > .viewer, got ${expectedScroll}`);
    const baseIdx = await page.evaluate(() => history.state?.duomuIdx ?? 0);

    const openSheet = async (id, waitAnimations = true) => {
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
      await page.waitForFunction(({ dlgId, waitAnim }) => {
        const d = document.getElementById(dlgId);
        if (!d?.open || d.getBoundingClientRect().height < 40) return false;
        if (!history.state?.overlays?.length) return false;
        return !waitAnim || d.getAnimations().every((a) => a.playState !== "running");
      }, { dlgId: id, waitAnim: waitAnimations }, { timeout: 3000 });
    };

    const swipePoint = (id) => page.evaluate((dlgId) => {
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

    // #share-sheet navigates away via leave() on cancel, so test it after all
    // in-place dialogs that verify #v-duomu scroll preservation on #/collie.
    const inPlaceIds = sheetIds.filter((id) => id !== "ha-pop" && id !== "share-sheet");
    for (const id of inPlaceIds) {
      const scrollBefore = await page.evaluate(() => Math.round(document.querySelector("#v-duomu > .viewer")?.scrollTop || 0));
      assert.equal(scrollBefore, expectedScroll, `pre-open scroll intact before #${id}`);
      await openSheet(id, true);

      const start = await swipePoint(id);
      await touchSwipe(page, cdp, { x: start.x, fromY: start.y, toY: Math.min(840, start.y + 220), steps: 8, pause: 12 });
      const closed = await page.waitForFunction((dlgId) => {
        const d = document.getElementById(dlgId);
        return !d?.open && !d?.classList.contains("sheet-pulling");
      }, id, { timeout: 3000 }).then(() => true).catch(() => false);
      assert.equal(closed, true, `dialog.sheet#${id} failed to close via swipe-down`);
      const scrollAfter = await page.evaluate(() => Math.round(document.querySelector("#v-duomu > .viewer")?.scrollTop || 0));
      assert.equal(scrollAfter, scrollBefore, `scroll preserved after swiping #${id}`);

      // Escape still closes it and settles the overlay history entry before the next sheet opens.
      await openSheet(id, false);
      await page.keyboard.press("Escape");
      await page.waitForFunction(({ dlgId, idx }) => (
        !document.getElementById(dlgId)?.open
        && history.state?.duomuIdx === idx
        && !(history.state?.overlays?.length)
      ), { dlgId: id, idx: baseIdx }, { timeout: 3000 });
    }

    if (sheetIds.includes("share-sheet")) {
      await openSheet("share-sheet", true);
      const start = await swipePoint("share-sheet");
      await touchSwipe(page, cdp, { x: start.x, fromY: start.y, toY: Math.min(840, start.y + 220), steps: 8, pause: 12 });
      const closed = await page.waitForFunction(() => {
        const d = document.getElementById("share-sheet");
        return !d?.open && !d?.classList.contains("sheet-pulling");
      }, null, { timeout: 3000 }).then(() => true).catch(() => false);
      assert.equal(closed, true, "dialog.sheet#share-sheet failed to close via swipe-down");

      await openSheet("share-sheet", false);
      await page.keyboard.press("Escape");
      await page.waitForFunction((idx) => (
        !document.getElementById("share-sheet")?.open
        && history.state?.duomuIdx === idx
        && !(history.state?.overlays?.length)
      ), baseIdx, { timeout: 3000 });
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
