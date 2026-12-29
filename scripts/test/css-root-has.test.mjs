import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

// Root-level :has() guard.
//
// A :has() selector attached to a top-level shell element (html, body,
// #v-duomu, #app) makes the browser watch the whole subtree of that shell for
// changes that could affect :has() matching. On a chat view with thousands of
// message rows, focusing one input or appending one message can then mark the
// whole view for style re-evaluation. Keeping :has() on a concrete component or
// on the sibling that owns the state bounds the invalidation set.
//
// The detector is the agreed boundary regex: a root token directly followed by
// :has(. A combinator form such as `#v-duomu > .d-head:has(...)` is not flagged
// because #v-duomu is followed by ` >`, not `:has(`.

const webDir = new URL("../../web/", import.meta.url);

// Root token directly followed by :has(. The leading boundary is start of
// string or one of comma / whitespace / block-open / combinator.
const ROOT_HAS = /(?:^|[,\s{>])(?:html|body|#v-duomu|#app):has\(/;

function cssFiles() {
  return readdirSync(webDir, { withFileTypes: true })
    .filter((e) => e.isFile() && e.name.endsWith(".css"))
    .map((e) => e.name)
    .sort();
}

function normalizeSelector(s) {
  return s.replace(/\s+/g, " ").trim();
}

// Split a selector prelude on top-level commas only: commas inside :has(...)
// or [...] belong to that selector.
function splitSelectorList(prelude) {
  const parts = [];
  let depth = 0;
  let cur = "";
  for (const ch of prelude) {
    if (ch === "(" || ch === "[") depth += 1;
    else if (ch === ")" || ch === "]") depth -= 1;
    if (ch === "," && depth === 0) {
      parts.push(cur);
      cur = "";
    } else {
      cur += ch;
    }
  }
  if (cur.trim()) parts.push(cur);
  return parts.map(normalizeSelector).filter(Boolean);
}

// Return every exact selector (whitespace-normalized) that attaches :has() to
// a root shell element, across all web/*.css. Comments are stripped first so
// prose examples cannot be counted as rules.
function rootHasSelectors() {
  const found = new Map(); // selector -> first file
  for (const name of cssFiles()) {
    const raw = readFileSync(new URL(name, webDir), "utf8");
    const css = raw.replace(/\/\*[\s\S]*?\*\//g, " ");
    // Each `[^{}]+{` match is one rule/at-rule prelude; brace-free runs cannot
    // cross a rule boundary, and nested blocks still yield their own preludes.
    for (const m of css.matchAll(/[^{}]+\{/g)) {
      for (const selector of splitSelectorList(m[0].slice(0, -1))) {
        if (ROOT_HAS.test(selector) && !found.has(selector)) found.set(selector, name);
      }
    }
  }
  return found;
}

// Exact legacy selectors allowed to keep a root-attached :has(). This is a
// closed set: adding a new root-level :has() fails the equality test, and
// narrowing one of these without deleting it here also fails. Each entry's
// trailing comment records why it stays; the set must only shrink.
const BASELINE = [
  "body:has(> #update-bar:not([hidden])) .decided", // update-bar 运行时 append 到 body 直属且位于 #app 之后，.decided 在 #app 子树内，CSS 无「前置兄弟的后代」组合器；定位受 topic-card-ui-overlaps.test.mjs 折叠屏契约约束
  "body:has(> #update-bar:not([hidden])) .main:has(> #v-duomu:not([hidden])) > .decided", // topic-card-ui-overlaps.test.mjs #5 约 179 行正则锁定的双横幅叠加，改动需同步契约并折叠屏复核
  "body:has(> #update-bar:not([hidden])) .main:has(> #v-duomu:not([hidden]) > .d-head .hdr-slots:not([hidden])) > .decided", // 上一条的 .hdr-slots 高头部变体，同一折叠屏契约锁定
  "body:has(> #update-bar:not([hidden])) #v-duomu:not([hidden]) > .d-head", // topic-card-ui-overlaps.test.mjs 约 180 行锁定：update-bar 存在时为 .d-head 预留 margin-bottom
  "body:has(#v-duomu:not([hidden])) #update-bar", // topic-card-ui-overlaps.test.mjs 约 178 行锁定：折叠屏 761-1000px 下 update-bar 顶部偏移取 --duomu-head-h
  "body:has(#v-duomu:not([hidden]) > .d-head .hdr-slots:not([hidden])) #update-bar", // 上一条的 .hdr-slots 高头部变体，同一折叠屏契约锁定
];

test("root-level :has() selectors equal the closed baseline set", () => {
  const found = rootHasSelectors();
  const foundSet = new Set(found.keys());

  const unexpected = [...foundSet].filter((s) => !BASELINE.includes(s));
  assert.deepEqual(
    unexpected,
    [],
    `new root-level :has() selector(s) outside the baseline:\n` +
      unexpected.map((s) => `  ${found.get(s)}: ${s}`).join("\n"),
  );

  const missing = BASELINE.filter((s) => !foundSet.has(s));
  assert.deepEqual(
    missing,
    [],
    `baseline selector no longer exists in CSS; remove it from BASELINE:\n${missing.map((s) => `  ${s}`).join("\n")}`,
  );
});

// Chrome keeps one invalidation set for every :has() in the page. A selector
// that reaches from a :has() anchor to a target without any class, id,
// attribute or tag puts "everything" into that set, and then any :has() change
// on a large container restyles all of its descendants.
function lastCompound(selector) {
  let depth = 0, from = 0;
  for (let i = 0; i < selector.length; i++) {
    if ("([".includes(selector[i])) depth += 1;
    else if (")]".includes(selector[i])) depth -= 1;
    else if (depth === 0 && " >+~".includes(selector[i])) from = i + 1;
  }
  return { anchor: selector.slice(0, from), target: selector.slice(from) };
}

function dropNegations(compound) {
  let out = "", depth = 0;
  for (let i = 0; i < compound.length; i++) {
    if (depth === 0 && /^:(?:not|has|nth-[a-z-]+)\(/.test(compound.slice(i))) {
      i = compound.indexOf("(", i);
      depth = 1;
    } else if (depth > 0) {
      if (compound[i] === "(") depth += 1;
      else if (compound[i] === ")") depth -= 1;
    } else out += compound[i];
  }
  return out;
}

test(":has() rules name their target so one of them cannot restyle the whole page", () => {
  const wide = [];
  for (const name of cssFiles()) {
    const css = readFileSync(new URL(name, webDir), "utf8").replace(/\/\*[\s\S]*?\*\//g, " ");
    for (const m of css.matchAll(/[^{};]+\{/g)) {
      for (const selector of splitSelectorList(m[0].slice(0, -1))) {
        const { anchor, target } = lastCompound(selector);
        if (!anchor.includes(":has(")) continue;
        if (!/[.#[]|^[a-z]|\((?:[a-z])/i.test(dropNegations(target))) wide.push(`${name}: ${selector}`);
      }
    }
  }
  assert.deepEqual(wide, []);
});

test("quote-note focus hides the header through the sibling-scoped selector", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/app-chat-quotes.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes(".d-head:has(~ #super-composer .qd-note:focus)"),
    "d-head must own the :has() and reach the composer via a sibling combinator",
  );
  assert.ok(
    css.includes(".chat-quotes-draft:has(.qd-note:focus) .qd-head"),
    "the draft header must be hidden by the component itself",
  );
});

test("file toast bottom offset uses the sibling selector instead of body:has", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/file-quotes.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes("#app.has-file ~ .toasts:has(.for-file)"),
    "the toasts element must be reached as a sibling of #app.has-file",
  );
});

test("topic bar overlay hides #super-jump through #super-composer instead of body:has", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/app-topics.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes("#super-composer:has(> #ptx-bar > :is(.ptx-bar-panel, .ptx-bar-note)) > #super-jump"),
    "#super-composer must own the :has() selector for #ptx-bar panel/note",
  );
});

test("landscape composer focus hides .d-head through the sibling-scoped selector instead of #v-duomu:has", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/app-responsive.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes("#v-duomu > .d-head:has(~ #super-composer textarea:focus)"),
    "d-head must own the :has() and reach #super-composer via a sibling combinator",
  );
});
