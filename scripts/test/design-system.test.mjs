import assert from "node:assert/strict";
import test from "node:test";
import { readFileSync } from "node:fs";
import {
  findDesktopTouchSizes,
  isTouchMediaQuery,
  withoutBaseline,
} from "../check-design-system.mjs";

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

test("chat selection buttons share a 32px desktop token and a touch-only 44px height", () => {
  const app = readWebCSS("app.css");
  const skins = readWebCSS("skins.css");
  const quotes = readWebCSS("app-chat-quotes.css");
  assert.match(app, /--qbar-btn-h:\s*32px;/);
  assert.equal([...app.matchAll(/--qbar-btn-h\s*:/g)].length, 1);
  assert.doesNotMatch(skins, /--qbar-btn-h\s*:/, "Codex, Linear and Kami inherit the base value");
  assert.match(quotes, /\.qbar\.chat-quote-bar button\s*\{\s*height: var\(--qbar-btn-h\)/);
  assert.match(quotes, /@media \(pointer: coarse\)\s*\{\s*\.qbar\.chat-quote-bar button\s*\{\s*height: 44px;\s*\}\s*\}/);
  const mobile = quotes.split(`@media ${narrow}`)[1];
  assert.match(mobile, /\.qbar\.chat-quote-bar button\s*\{\s*height: 44px;/);
  assert.deepEqual(findDesktopTouchSizes(quotes), []);
});

test("the chat selection toolbar uses the full-screen drawer layer at tablet and touch widths", () => {
  const quotes = readWebCSS("app-chat-quotes.css");
  assert.match(quotes, /@media \(max-width: 1000px\), \(max-height: 500px\) and \(pointer: coarse\) \{\s*(?:\/\*[^*]*\*\/\s*)?\.qbar\.chat-quote-bar \{ z-index: 49; \}\s*\}/);
  assert.equal([...quotes.matchAll(/z-index:/g)].length, 1, "desktop inherits the base toolbar layer");
});
