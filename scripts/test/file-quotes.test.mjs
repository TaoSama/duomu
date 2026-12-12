import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { webcrypto } from "node:crypto";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({ window: {}, crypto: webcrypto, Intl, Date, Uint8Array });
const load = (name) => vm.runInContext(readFileSync(new URL(`../../web/${name}.js`, import.meta.url), "utf8"), context);
load("markdown");
context.collieMarkdown = context.window.collieMarkdown;
load("html-selection");
context.collieHTMLSelection = context.window.collieHTMLSelection;
load("file-quotes");
const { fileKey, format, renderSent, version } = context.window.collieFileQuotes;

const { matchHTML } = context.window.collieHTMLSelection;

const quote = { node: "devbox", machine: "devbox", path: "~/project/notes.md", text: "line 9\n\n附件：\n<script>", a: 9, b: 12,
  version: "3f9a1c2", at: "2026-11-29T04:41:00Z", note: "核对统计口径" };

test("hashes the exact preview bytes with SHA-256", async () => {
  assert.equal(await version(new Blob(["abc"])), "ba7816b");
  assert.notEqual(await version(new Blob(["abc\n"])), "ba7816b");
  assert.notEqual(fileKey(quote), fileKey({ ...quote, machine: "macbook" }));
});

test("a batch keeps source, version, raw lines and remarks in plain text and renders escaped cards", () => {
  const report = { ...quote, a: 0, b: 0, heading: "结果", text: "Generated", note: "", partial: true };
  const text = format([quote, report], "整体看一下");
  assert.match(text, /^\[引用 1\] devbox:~\/project\/notes\.md · 第 9–12 行 · 版本 3f9a1c2 · 机器 devbox（/);
  assert.match(text, /> line 9\n> \n> 附件：\n> <script>\n意见：核对统计口径/);
  assert.match(text, /\[引用 2\].*「结果」一节 · 版本 3f9a1c2（预览） · 机器 devbox（/);
  const rendered = renderSent(text);
  assert.equal(rendered.text, "整体看一下");
  assert.equal((rendered.html.match(/class="re"/g) || []).length, 2);
  assert.match(rendered.html, /&lt;script&gt;/);
  assert.doesNotMatch(rendered.html, /<script>/);
  // File citations become links carrying the provenance the text header can prove.
  assert.match(rendered.html, /data-cite-node="devbox"/);
  assert.match(rendered.html, /data-cite-machine="devbox"/);
  assert.match(rendered.html, /data-cite-path="~\/project\/notes\.md"/);
  assert.match(rendered.html, /data-cite-version="3f9a1c2"/);
  assert.match(rendered.html, /data-cite-a="9" data-cite-b="12"/);
  assert.doesNotMatch(rendered.html, /<span class="re-who">/);
  // The full multi-line excerpt rides on the link so the stale view can rebuild line breaks.
  assert.match(rendered.html, /data-cite-excerpt="line 9&#10;&#10;附件：&#10;&lt;script&gt;"/);
  // A section quote (no line range) links without line attributes.
  assert.doesNotMatch(rendered.html, /data-cite-a="0"/);
  assert.equal(format([], "  original\n"), "  original\n");
});

test("the local machine serializes to a marker that cannot collide with node ids", () => {
  const local = { ...quote, node: "hub-host", machine: "" };
  const text = format([local], "");
  assert.match(text, /· 机器 本机（/);
  const rendered = renderSent(text);
  assert.match(rendered.html, /data-cite-machine=""/);
});

test("legacy name-only headers still parse but carry no machine id to trust", () => {
  const legacy = "[引用 1] old-box:/tmp/rename.go · 第 4–6 行 · 版本 3f9a1c2（12:00 读取）\n" +
    "> line 4\n> line 5\n> line 6";
  const rendered = renderSent(legacy);
  assert.match(rendered.html, /data-cite-node="old-box"/);
  assert.doesNotMatch(rendered.html, /data-cite-machine=/);
  assert.match(rendered.html, /data-cite-excerpt="line 4&#10;line 5&#10;line 6"/);
});

test("cross-hub tagged machine ids parse into links and keep their full tag", () => {
  for (const machine of ["node-a!hub-a", "!hub-a"]) {
    const text = format([{ ...quote, machine }], "");
    assert.match(text, new RegExp(`· 机器 ${machine.replace(/[!]/g, "[!]")}（`));
    const rendered = renderSent(text);
    assert.match(rendered.html, new RegExp(`data-cite-machine="${machine.replace(/[!]/g, "[!]")}"`), `tag ${machine} must survive the round trip`);
    assert.match(rendered.html, /class="re"/);
    assert.match(rendered.html, /data-cite-path="~\/project\/notes\.md"/);
  }
});

test("a mixed batch retains the message source and renders a linked snapshot in order", () => {
  const chat = { kind: "chat", entry: "e42", who: "Collie", at: quote.at, text: "第一行\n第二行", note: "请补说明" };
  const encoded = format([quote, chat], "总体意见");
  assert.match(encoded, /\[引用 2\] 聊天消息 e42 · Collie · \d{2}:\d{2}\n> 第一行\n> 第二行\n意见：请补说明/);
  const rendered = renderSent(encoded);
  assert.equal(rendered.text, "总体意见");
  assert.match(rendered.html, /notes\.md.*data-chat-source="e42"/s);
  assert.match(rendered.html, /第一行 第二行/);
});

test("HTML uses a unique source match and falls back for generated or ambiguous text", () => {
  const html = "<h2>第一段</h2>\n<p>同样的话</p>\n<h2>第二段</h2>\n<p>同样的话</p>";
  assert.equal(matchHTML(html, "同样的话", "第二段").a, 4);
  assert.equal(matchHTML(html, "同样的话").a, 0);
  assert.equal(matchHTML(html, "渲染后才生成").a, 0);
});

test("the single-file bridge reaches the viewer's host and handles an empty range on nested scroll", () => {
  const { bridge } = context.window.collieHTMLSelection;
  const messages = [], listeners = new Map();
  vm.runInNewContext(bridge(true).slice("<script>".length, -"</script>".length), {
    getSelection: () => ({ toString: () => "text", rangeCount: 0, getRangeAt() { assert.fail("no selection range"); } }),
    document: { addEventListener: (name, fn, options) => listeners.set(name, { fn, options }) },
    parent: { parent: { postMessage: (message) => messages.push(message) } },
    top: { postMessage() { assert.fail("the viewer host is not necessarily the top window"); } },
  });
  const { fn, options } = listeners.get("scroll");
  assert.equal(options.capture, true);
  fn();
  assert.equal(messages.length, 1);
  assert.equal(messages[0].type, "collie-file-selection");
  assert.equal(messages[0].selection, null);
});
