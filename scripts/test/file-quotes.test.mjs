import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { webcrypto } from "node:crypto";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({ window: {}, crypto: webcrypto, Intl, Date, Uint8Array });
const load = (name) => vm.runInContext(readFileSync(new URL(`../../web/${name}.js`, import.meta.url), "utf8"), context);
load("markdown");
context.duomuMarkdown = context.window.duomuMarkdown;
load("html-selection");
context.duomuHTMLSelection = context.window.duomuHTMLSelection;
load("file-quotes");
const { fileKey, format, renderSent, version } = context.window.duomuFileQuotes;

const { matchHTML } = context.window.duomuHTMLSelection;

test("sent chat quote previews clip lines beyond the two-line clamp", () => {
  const css = readFileSync(new URL("../../web/app-chat-quotes.css", import.meta.url), "utf8");
  const rule = css.match(/\.thread \.msg\.user \.qs \.chat-quote-sent \.q-t\s*\{([^}]*)\}/)?.[1];
  assert.ok(rule, "sent chat quote preview has its own rule");
  assert.match(rule, /-webkit-line-clamp:\s*2;/);
  assert.match(rule, /(?:^|\n)\s*overflow:\s*hidden;/, "extra lines must be clipped before the remark");
});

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
  const chat = { kind: "chat", entry: "e42", who: "Duomu", at: quote.at, text: "第一行\n第二行", note: "请补说明" };
  const encoded = format([quote, chat], "总体意见");
  assert.match(encoded, /\[引用 2\] 聊天消息 e42 · Duomu · \d{2}:\d{2}\n> 第一行\n> 第二行\n意见：请补说明/);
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
  const { bridge } = context.window.duomuHTMLSelection;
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

test("Feishu quotes carry the document title and link, by section or by sheet rows", () => {
  const { where } = context.window.duomuFileQuotes;
  const doc = { kind: "lark", node: "飞书文档", title: "升级指南", url: "https://team.feishu.cn/docx/D1#p2", heading: "背景",
    path: "https://team.feishu.cn/docx/D1", machine: "", a: 3, b: 4, version: "7", text: "第一段\n第二段", at: "2026-12-14T12:00:00Z", note: "补一句" };
  const sheet = { ...doc, node: "飞书电子表格", title: "排期", url: "https://team.feishu.cn/sheets/S1?sheet=a", heading: "", sheet: true, a: 2, b: 5, text: "A\tB", note: "" };
  assert.equal(where(doc), "「背景」一节");
  assert.equal(where({ ...doc, heading: "" }), "正文");
  assert.equal(where(sheet), "第 2–5 行");
  const text = format([doc, sheet, { ...doc, heading: "" }], "看下");
  assert.match(text, /^\[引用 1\] 飞书文档《升级指南》 · 「背景」一节 · https:\/\/team\.feishu\.cn\/docx\/D1#p2（\d\d:\d\d 读取）\n> 第一段\n> 第二段\n意见：补一句/);
  assert.match(text, /\[引用 2\] 飞书电子表格《排期》 · 第 2–5 行 · https:\/\/team\.feishu\.cn\/sheets\/S1\?sheet=a（/);
  assert.match(text, /\[引用 3\] 飞书文档《升级指南》 · 正文 · /);
  assert.doesNotMatch(text, /版本|机器/);
  const rendered = renderSent(text);
  assert.equal(rendered.text, "看下");
  assert.equal((rendered.html.match(/class="re"/g) || []).length, 3);
  assert.match(rendered.html, /<a class="re-who" href="https:\/\/team\.feishu\.cn\/docx\/D1#p2" target="_blank" rel="noopener noreferrer">升级指南 · 「背景」一节<\/a>/);
  assert.match(rendered.html, /排期 · 第 2–5 行/);
  assert.match(rendered.html, /<span class="q-r">补一句<\/span>/);
  assert.doesNotMatch(rendered.html, /data-cite-path/);
});

test("every Feishu type, and titles with 》, come back as quote cards", () => {
  const base = { kind: "lark", title: "升级指南", url: "https://team.feishu.cn/wiki/W1#p2", heading: "", path: "https://team.feishu.cn/wiki/W1",
    machine: "", a: 1, b: 1, version: "1", text: "第一段", at: "2026-12-14T12:00:00Z", note: "" };
  for (const q of [{ ...base, node: "知识库文档" }, { ...base, node: "多维表格", sheet: true, a: 2, b: 3 },
    { ...base, node: "飞书文档", title: "《设计》评审》终稿", heading: "背景" }]) {
    const rendered = renderSent(format([q], "看下"));
    assert.equal(rendered.text, "看下", q.node);
    assert.match(rendered.html, new RegExp(`target="_blank" rel="noopener noreferrer">${q.title} · `), q.node);
  }
  // A file's "<node>:<path>" header is never read as a Feishu one.
  assert.match(renderSent(format([quote], "")).html, /data-cite-path/);
});

test("in English, a Feishu quote names its location and type in English", () => {
  const prev = context.DuomuI18n;
  const en = { "qt.larkBody": "Body", "qt.section": "Section \"{heading}\"" };
  context.DuomuI18n = { isEn: () => true, t: (k, v, zh) => (en[k] ?? zh).replace(/\{(\w+)\}/g, (_, m) => v?.[m] ?? "") };
  try {
    const q = { kind: "lark", node: "飞书文档", label: "Feishu doc", title: "Guide", url: "https://team.feishu.cn/docx/D1", heading: "",
      path: "https://team.feishu.cn/docx/D1", machine: "", a: 1, b: 1, version: "1", text: "x", at: "2026-12-14T12:00:00Z", note: "" };
    assert.equal(context.window.duomuFileQuotes.where(q), "Body");
    const text = format([q], "");
    assert.match(text, /飞书文档《Guide》 · 正文 · /, "the wire stays in Chinese");
    assert.match(renderSent(text).html, />Guide · Body</);
  } finally { context.DuomuI18n = prev; }
});
