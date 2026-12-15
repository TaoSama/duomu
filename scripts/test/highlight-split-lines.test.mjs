import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (name) => readFileSync(path.join(ROOT, "web", name), "utf8");

const context = vm.createContext({ window: {} });
vm.runInContext(readWeb("highlight.js"), context, { filename: "highlight.js" });
const { splitHighlightedLines } = context.window.duomuHighlight;
const highlighter = context.window.duomuHighlight.createHighlighter(
  (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]))
);

// Values cross the vm boundary as primitives; spread so array prototypes match.
const split = (html) => [...splitHighlightedLines(html)];
const unescape = (s) => s
  .replace(/&lt;/g, "<").replace(/&gt;/g, ">")
  .replace(/&quot;/g, '"').replace(/&#39;/g, "'")
  .replace(/&amp;/g, "&");
const plainText = (htmlLine) => unescape(htmlLine.replace(/<[^>]*>/g, ""));
const balanced = (line) => {
  const opens = (line.match(/<span\b/g) || []).length;
  const closes = (line.match(/<\/span>/g) || []).length;
  return opens === closes;
};

test("empty input yields exactly one empty line", () => {
  assert.deepEqual(split(""), [""]);
});

test("a single line without newlines stays one element", () => {
  assert.deepEqual(split("const x = 1;"), ["const x = 1;"]);
});

test("plain multiline text keeps every line including blank ones", () => {
  assert.deepEqual(split("alpha\nbeta\n\ndelta"), ["alpha", "beta", "", "delta"]);
});

test("a trailing newline produces one final empty line", () => {
  assert.deepEqual(split("a\nb\n"), ["a", "b", ""]);
});

test("CRLF line breaks are normalized to LF without trailing carriage returns", () => {
  assert.deepEqual(split("a\r\nb\r\n"), ["a", "b", ""]);
  assert.equal(split("a\r\nb")[0], "a");
});

test("line count equals newline count plus one and every line is tag-balanced", () => {
  const source = [
    "package main",
    "",
    'import "fmt"',
    "",
    "func main() {",
    '\tfmt.Println("hello")',
    "}",
  ].join("\n");
  const lines = split(highlighter.highlightCode(source, "go"));
  assert.equal(lines.length, source.split("\n").length);
  for (const line of lines) assert.ok(balanced(line), `unbalanced line: ${line}`);
  assert.equal(lines.map(plainText).join("\n"), source);
});

test("a block-comment span crossing lines is closed and reopened on each line", () => {
  const html = '<span class="hl-c">/* first line\nsecond line\nthird */</span>';
  const lines = split(html);
  assert.deepEqual(lines, [
    '<span class="hl-c">/* first line</span>',
    '<span class="hl-c">second line</span>',
    '<span class="hl-c">third */</span>',
  ]);
  for (const line of lines) assert.ok(balanced(line));
});

test("a real Go raw string spanning lines keeps balanced tags per line", () => {
  const source = "const q = `line one\nline two\nline three`;";
  const lines = split(highlighter.highlightCode(source, "go"));
  assert.equal(lines.length, 3);
  for (const line of lines) {
    assert.ok(balanced(line));
    assert.match(line, /hl-s/);
  }
  assert.ok(lines[1].startsWith('<span class="hl-s">'), lines[1]);
  assert.equal(lines.map(plainText).join("\n"), source);
});

test("a JS template string spanning lines keeps balanced tags per line", () => {
  const source = "const msg = `line one\nline two`;";
  const lines = split(highlighter.highlightCode(source, "js"));
  assert.equal(lines.length, 2);
  for (const line of lines) assert.ok(balanced(line));
  assert.ok(lines[1].startsWith('<span class="hl-s">'));
  assert.equal(lines.map(plainText).join("\n"), source);
});

test("nested spans reopen in stack order and close in reverse", () => {
  const html = '<span class="hl-k">outer <span class="hl-s">inner\nnext</span> tail</span>';
  assert.deepEqual(split(html), [
    '<span class="hl-k">outer <span class="hl-s">inner</span></span>',
    '<span class="hl-k"><span class="hl-s">next</span> tail</span>',
  ]);
});

test("escaped XSS content never creates real tags and round-trips", () => {
  const source = 'const x = "<script>alert(1)</script>";';
  const html = highlighter.highlightCode(source, "js");
  assert.doesNotMatch(html, /<script>/);
  const lines = split(html);
  assert.equal(lines.length, 1);
  assert.ok(balanced(lines[0]));
  assert.equal(plainText(lines[0]), source);
});

test("createHighlighter exposes the same splitter", () => {
  assert.equal(typeof highlighter.splitHighlightedLines, "function");
  assert.deepEqual([...highlighter.splitHighlightedLines("a\nb")], ["a", "b"]);
});
