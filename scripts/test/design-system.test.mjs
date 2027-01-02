import assert from "node:assert/strict";
import test from "node:test";
import { readFileSync } from "node:fs";
import {
  findBareViewportHeights,
  findDesktopTouchSizes,
  isTouchMediaQuery,
  withoutBaseline,
} from "../check-design-system.mjs";
import {
  applyControlExemptions,
  findControlSizeViolations,
  findInlineControlHeights,
  findUnsafeSegHitInsets,
  validateExemptions,
} from "../check-design-system-controls.mjs";

const readWebCSS = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");
const narrow = "(max-width: 599.98px), (max-height: 500px) and (pointer: coarse)";

test("rejects every supported desktop control size property", () => {
  const properties = [
    "height",
    "min-height",
    "width",
    "min-width",
    "block-size",
    "min-block-size",
    "inline-size",
    "min-inline-size",
  ];
  const source = properties.map((property) => `.control { ${property}: 44px; }`).join("\n");
  const violations = findDesktopTouchSizes(source);
  assert.deepEqual(violations.map((item) => item.property), properties);
  assert.deepEqual(violations.map((item) => item.line), properties.map((_, index) => index + 1));
});

test("accepts 44px inside narrow and coarse-pointer media blocks", () => {
  const source = `
@media ${narrow} {
  .control { min-height: 44px; min-width: 44px; }
}
@media (pointer: coarse) { .control { height: 44px; width: 44px; } }
@media(max-width: 760px) { .compact { height: 44px; } }
@media (max-width: 600px) { .control { min-block-size: 44px; } }
`;
  assert.deepEqual(findDesktopTouchSizes(source), []);
});

test("does not treat desktop or mixed desktop media queries as touch-only", () => {
  const source = `
@media (min-width: 761px) { .desktop { height: 44px; } }
@media (max-width: 760px), (min-width: 1200px) { .mixed { min-height: 44px; } }
@media not (pointer: coarse) { .fine { width: 44px; } }
@media (min-width: 761px) and (not (pointer: coarse)) { .negated { height: 44px; } }
@media (max-width: 760px) or (min-width: 1200px) { .logical-or { min-width: 44px; } }
`;
  const violations = findDesktopTouchSizes(source);
  assert.deepEqual(violations.map((item) => item.context), [
    "@media (min-width: 761px) > .desktop",
    "@media (max-width: 760px), (min-width: 1200px) > .mixed",
    "@media not (pointer: coarse) > .fine",
    "@media (min-width: 761px) and (not (pointer: coarse)) > .negated",
    "@media (max-width: 760px) or (min-width: 1200px) > .logical-or",
  ]);
  assert.equal(isTouchMediaQuery(narrow), true);
  assert.equal(isTouchMediaQuery("(max-width: 761px)"), false);
});

test("parses multiline declarations, comments, strings, and nested blocks", () => {
  const source = `
/* .commented { height: 44px; } */
.control {
  /* a comment with a brace } and min-height: 44px */
  min-height:
    44px;
  background-image: url("data:image/svg+xml;utf8,<svg>{height:44px}</svg>");
}
@supports (display: grid) {
  @media ${narrow} {
    .mobile { min-width: 44px; }
  }
  .desktop {
    width: 44px; /* real violation */
  }
}
.content { content: "; } height: 44px"; padding: 44px; }
.layout { grid-template-columns: 44px 1fr; width: 144px; }
`;
  const violations = findDesktopTouchSizes(source);
  assert.deepEqual(violations.map(({ property, line }) => ({ property, line })), [
    { property: "min-height", line: 5 },
    { property: "width", line: 14 },
  ]);
  assert.equal(violations[0].value, "44px");
  assert.equal(violations[1].context, "@supports (display: grid) > .desktop");
});

test("keeps the outer touch constraint when media queries are nested", () => {
  const source = `
@media (pointer: coarse) {
  @media (min-width: 1200px) {
    .touch-desktop-width { min-height: 44px; }
  }
}
`;
  assert.deepEqual(findDesktopTouchSizes(source), []);
});

test("baseline permits existing counts and removals but rejects additions", () => {
  const existing = findDesktopTouchSizes(".control { min-height: 44px; }", "web/existing.css");
  const baseline = {
    "web/existing.css": [[".control", "min-height", "44px", 1]],
  };
  assert.deepEqual(withoutBaseline(existing, baseline), []);
  assert.deepEqual(withoutBaseline([], baseline), []);

  const duplicated = findDesktopTouchSizes(`
.control { min-height: 44px; }
.other { min-height: 44px; }
`, "web/existing.css");
  const additions = withoutBaseline(duplicated, baseline);
  assert.equal(additions.length, 1);
  assert.equal(additions[0].line, 3);

  const sameRuleTwice = findDesktopTouchSizes(`
.control { min-height: 44px; }
.control { min-height: 44px; }
`, "web/existing.css");
  const repeatedAdditions = withoutBaseline(sameRuleTwice, baseline);
  assert.equal(repeatedAdditions.length, 1);
  assert.equal(repeatedAdditions[0].line, 3);
  assert.deepEqual(withoutBaseline(sameRuleTwice, {
    "web/existing.css": [[".control", "min-height", "44px", 2]],
  }), []);
});

test("baseline is tied to file, selector, property, and value", () => {
  const violation = findDesktopTouchSizes(".control { height: 44px !important; }", "web/new.css");
  const wrongFile = { "web/old.css": [[".control", "height", "44px !important", 1]] };
  const wrongSelector = { "web/new.css": [[".other", "height", "44px !important", 1]] };
  const wrongProperty = { "web/new.css": [[".control", "min-height", "44px !important", 1]] };
  assert.equal(withoutBaseline(violation, wrongFile).length, 1);
  assert.equal(withoutBaseline(violation, wrongSelector).length, 1);
  assert.equal(withoutBaseline(violation, wrongProperty).length, 1);
  assert.deepEqual(withoutBaseline(violation, {
    "web/new.css": [[".control", "height", "44px !important", 1]],
  }), []);
});

test("malformed CSS cannot hide desktop rules", () => {
  assert.throws(
    () => findDesktopTouchSizes(".control { min-height: 44px;"),
    /unclosed block/,
  );
  assert.throws(
    () => findDesktopTouchSizes(")\n.control { min-height: 44px; }"),
    /unmatched closing parenthesis/,
  );
});

test("chat selection buttons keep desktop 32px token and expand touch hit area via transparent ::after", () => {
  const app = readWebCSS("app.css");
  const skins = readWebCSS("skins.css");
  const quotes = readWebCSS("app-chat-quotes.css");
  assert.match(app, /--qbar-btn-h:\s*32px;/);
  assert.equal([...app.matchAll(/--qbar-btn-h\s*:/g)].length, 1);
  assert.doesNotMatch(skins, /--qbar-btn-h\s*:/, "Codex, Linear and Kami inherit the base value");
  assert.match(quotes, /\.qbar\.chat-quote-bar button\s*\{\s*height: var\(--qbar-btn-h\)/);
  assert.match(quotes, /@media \(pointer: coarse\)\s*\{[\s\S]*\.qbar\.chat-quote-bar button::after\s*\{/);
  const mobile = quotes.split(`@media ${narrow}`)[1];
  assert.doesNotMatch(mobile, /\.qbar\.chat-quote-bar button\s*\{\s*height:\s*44px;/);
  assert.deepEqual(findDesktopTouchSizes(quotes), []);
});

test("the chat selection toolbar uses the full-screen drawer layer at tablet and touch widths", () => {
  const quotes = readWebCSS("app-chat-quotes.css");
  assert.match(quotes, /@media \(max-width: 1000px\), \(max-height: 500px\) and \(pointer: coarse\) \{\s*(?:\/\*[^*]*\*\/\s*)?\.qbar\.chat-quote-bar \{ z-index: 49; \}\s*\}/);
  assert.equal([...quotes.matchAll(/z-index:/g)].length, 1, "desktop inherits the base toolbar layer");
});

test("blocks visible 44px or >=36px control heights in any media query with file:line and token hint", () => {
  const css = `
@media (pointer: coarse) {
  .my-bar .btn { min-height: 44px; }
  .my-bar .icon-btn { height: 44px; }
  .my-bar .chip { min-block-size: 38px; }
  .my-bar .pick { height: 40px; }
  .my-bar .seg { height: 44px; }
  .my-bar .seg button { min-height: 40px; }
  .my-bar input { height: 44px; }
}
@media (max-width: 760px) {
  .card .btn { height: 42px; }
}
`;
  const hits = findControlSizeViolations(css, "web/demo-bad.css");
  assert.equal(hits.length, 8);
  assert.ok(hits.every((h) => h.rule === "no-touch-visual-bloat"));
  assert.match(hits[0].message, /web\/demo-bad\.css:3:.*var\(--ctl-h\)/);
  assert.match(hits[1].message, /web\/demo-bad\.css:4:.*var\(--icon-btn-h\)/);
  assert.match(hits[2].message, /web\/demo-bad\.css:5:.*var\(--chip-h\)/);
  assert.match(hits[3].message, /web\/demo-bad\.css:6:.*var\(--input-h\)/);
  assert.match(hits[4].message, /web\/demo-bad\.css:7:.*var\(--seg-h\)/);
  assert.match(hits[5].message, /web\/demo-bad\.css:8:.*var\(--seg-item-h\)/);
  assert.match(hits[6].message, /web\/demo-bad\.css:9:.*var\(--input-h\)/);
  assert.match(hits[7].message, /web\/demo-bad\.css:12:.*var\(--ctl-h\)/);
});

test("blocks hardcoded pixel control heights bypassing shared tokens in base and media CSS", () => {
  const css = `
.custom .btn { height: 32px; }
.custom .icon-btn { min-height: 30px; }
.custom .switch { width: 42px; height: 24px; }
.custom .pill { height: 22px; }
.custom select { height: 34px; }
`;
  const hits = findControlSizeViolations(css, "web/hardcoded.css");
  assert.equal(hits.length, 6);
  assert.ok(hits.every((h) => h.rule === "no-hardcoded-control-height"));
  assert.match(hits[0].message, /web\/hardcoded\.css:2:.*var\(--ctl-h\)/);
  assert.match(hits[1].message, /web\/hardcoded\.css:3:.*var\(--icon-btn-h\)/);
  assert.match(hits[2].message, /web\/hardcoded\.css:4:.*var\(--switch-w\)/);
  assert.match(hits[3].message, /web\/hardcoded\.css:4:.*var\(--switch-h\)/);
  assert.match(hits[4].message, /web\/hardcoded\.css:5:.*var\(--pill-h\)/);
  assert.match(hits[5].message, /web\/hardcoded\.css:6:.*var\(--input-h\)/);
});

test("blocks inline control pixel heights in JS and HTML without false positives on dynamic layout", () => {
  const badJs = `
const html1 = '<button class="btn" style="min-height: 44px">Save</button>';
const html2 = '<div class="chip" style="height: 36px">Filter</div>';
saveBtn.style.minHeight = "44px";
chipEl.style.setProperty("height", "40px");
el.style.height = "44px";
`;
  const hits = findInlineControlHeights(badJs, "web/bad-inline.js");
  assert.equal(hits.length, 5);
  assert.match(hits[0].message, /web\/bad-inline\.js:2:/);
  assert.match(hits[1].message, /web\/bad-inline\.js:3:.*var\(--chip-h\)/);
  assert.match(hits[2].message, /web\/bad-inline\.js:4:/);
  assert.match(hits[3].message, /web\/bad-inline\.js:5:/);
  assert.match(hits[4].message, /web\/bad-inline\.js:6:/);

  const validJs = `
textarea.style.height = textarea.scrollHeight + "px";
chartSvg.style.height = "240px";
rowEl.style.minHeight = "48px";
const cb = '<input type="checkbox" style="height: 16px">';
`;
  assert.deepEqual(findInlineControlHeights(validJs, "web/valid.js"), []);
});

test("blocks negative horizontal hit expansion on .seg buttons and allows vertical-only expansion", () => {
  const bad = `
@media (pointer: coarse) {
  .seg button::after { content: ""; position: absolute; inset: -6px; }
  .seg > button::after { content: ""; position: absolute; inset: -6px -4px; }
  .seg button::before { content: ""; position: absolute; left: -3px; }
}
`;
  const hits = findUnsafeSegHitInsets(bad, "web/bad-seg.css");
  assert.equal(hits.length, 3);
  assert.match(hits[0].message, /web\/bad-seg\.css:3:.*safe-seg-hit-inset/);

  const good = `
@media (pointer: coarse) {
  .seg button::after { content: ""; position: absolute; inset: calc((var(--seg-item-h) - var(--hit-min)) / 2) 0; }
}
`;
  assert.deepEqual(findUnsafeSegHitInsets(good, "web/good-seg.css"), []);
});

test("allows shared CSS tokens, ::after transparent hit expansion, and list rows without false positives", () => {
  const validCss = `
.toolbar .btn { height: var(--ctl-h); }
.toolbar .icon-btn { width: var(--icon-btn-h); height: var(--icon-btn-h); }
.toolbar .seg { height: var(--seg-h); }
.toolbar .seg > button { height: var(--seg-item-h); }
.toolbar .chip { height: var(--chip-h); }
.toolbar .pick { height: var(--input-h); }
.toolbar .switch { width: var(--switch-w); height: var(--switch-h); }
.toolbar .pill { height: var(--pill-h); }
@media (pointer: coarse) {
  .toolbar .btn::after { content: ""; position: absolute; inset: -6px 0; height: 44px; }
  .menu button { min-height: 44px; }
  details > summary { min-height: 44px; }
  textarea { min-height: 44px; }
  input[type="checkbox"] { width: 18px; height: 18px; }
}
`;
  assert.deepEqual(findControlSizeViolations(validCss, "web/valid.css"), []);
});

test("rejects whole-file or undocumented control-size exemptions", () => {
  assert.throws(
    () => validateExemptions([{ file: "web/a.css", context: "*", property: "height", value: "44px", reason: "nope" }]),
    /whole-file exemptions are forbidden/,
  );
  assert.throws(
    () => validateExemptions([{ file: "web/a.css", context: ".btn", property: "height", value: "44px", reason: "" }]),
    /missing required non-empty "reason"/,
  );
  const v = findControlSizeViolations(".x .btn { height: 36px; }", "web/a.css");
  assert.equal(applyControlExemptions(v, [{
    file: "web/a.css",
    context: ".x .btn",
    property: "height",
    value: "36px",
    reason: "explicit single-selector exemption",
  }]).length, 0);
  // Stale exemptions must fail instead of silently rotting.
  const stale = applyControlExemptions([], [{
    file: "web/a.css",
    context: ".unused .btn",
    property: "height",
    value: "36px",
    reason: "dead exemption",
  }]);
  assert.equal(stale.length, 1);
  assert.equal(stale[0].rule, "stale-exemption");
});

test("blocks R1 bypass vectors: .pt-row-cfg, new classes, calc/rem/em/var(--hit-min), token overrides, nesting, JS cssText/setAttribute/Object.assign", () => {
  const bypassCss = `
@media (pointer: coarse) {
  .pt-row-cfg { min-height: 44px; }
  .foo-action { height: 44px; }
  .foo-button { height: 2.75rem; }
  #go-now { min-height: 44px; }
  [role="button"] { height: 44px; }
  a.btn { height: calc(22px * 2); }
  div.seg { height: max(44px, 2rem); }
  .card.btn { min-height: var(--hit-min); }
  .icon-btn.has-update-pill { height: 40px; }
}
.pt-row-cfg {
  @media (pointer: coarse) { min-height: 44px; }
}
.local-hack { --ctl-h: 44px; }
`;
  const cssHits = findControlSizeViolations(bypassCss, "web/zz-review.css");
  assert.equal(cssHits.length, 11, `expected all 11 CSS bypasses caught, got: ${cssHits.map((h) => h.message).join("\n")}`);
  // Verify P2-5: `.icon-btn.has-update-pill` recommends --icon-btn-h, not --pill-h.
  const iconPillHit = cssHits.find((h) => h.context.includes("has-update-pill"));
  assert.ok(iconPillHit, "must flag .icon-btn.has-update-pill");
  assert.match(iconPillHit.message, /var\(--icon-btn-h\)/);
  // Verify skins.css is NOT exempted from touch bloat or touch token override.
  const skinBypass = `@media (pointer: coarse) { :root[data-skin="linear"] { --ctl-h: 44px; } .btn { height: 44px; } }`;
  assert.equal(findControlSizeViolations(skinBypass, "web/skins.css").length, 2);

  const bypassJs = `
el.style.cssText = "min-height: 44px; padding: 0 8px;";
el.setAttribute("style", "height: 2.75rem");
Object.assign(btn.style, { minHeight: "44px" });
const s = "<style>.x { min-height: 44px; }</style>";
`;
  const jsHits = findInlineControlHeights(bypassJs, "web/zz-review.js");
  assert.equal(jsHits.length, 4, `expected all 4 JS bypasses caught, got: ${jsHits.map((h) => h.message).join("\n")}`);
});

test("rejects bare 100vh/100dvh in CSS height, flex, grid, and custom properties while allowing --vh definitions", () => {
  const bad = `
.pop { max-height: calc(100vh - 24px); }
.menu { max-height: calc(100dvh - 16px); }
.drawer { height: 100vh; min-block-size: 100dvh; }
.mixed { max-height: min(100vh, calc(100dvh - var(--vh))); }
.flex-pane { flex: 0 0 100vh; flex-basis: calc(100dvh - 48px); }
.grid-shell { grid-template-rows: 48px calc(100dvh - 48px); grid-auto-rows: 100vh; }
:root { --sheet-max-h: calc(100vh - 24px); }
`;
  const hits = findBareViewportHeights(bad, "web/sample.css");
  assert.deepEqual(
    hits.map(({ line, property }) => ({ line, property })),
    [
      { line: 2, property: "max-height" },
      { line: 3, property: "max-height" },
      { line: 4, property: "height" },
      { line: 4, property: "min-block-size" },
      { line: 5, property: "max-height" },
      { line: 6, property: "flex" },
      { line: 6, property: "flex-basis" },
      { line: 7, property: "grid-template-rows" },
      { line: 7, property: "grid-auto-rows" },
      { line: 8, property: "--sheet-max-h" },
    ],
  );

  const valid = `
/* max-height: calc(100vh - 24px); */
:root { --vh: 100dvh; --sheet-max-h: calc(var(--vh, 100dvh) - 24px); --kbd-lift: calc(100dvh - var(--vh)); }
.pop { max-height: calc(var(--vh, 100dvh) - 24px); }
.sheet { height: var(--vh, 100vh); min-height: var(--vh); }
.kbd-lift { bottom: calc(100dvh - var(--vh) - var(--vtop)); max-height: calc(100dvh - var(--vh)); }
.flex-ok { flex: 0 0 var(--vh, 100dvh); flex-basis: 100vw; }
.grid-ok { grid-template-rows: 48px calc(var(--vh, 100dvh) - 48px); }
.half { height: 50vh; }
.str { content: "height: 100vh"; }
`;
  assert.deepEqual(findBareViewportHeights(valid, "web/sample.css"), []);
});
