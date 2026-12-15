import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const window = { duomuIcons: { svg: () => "" }, addEventListener() {} };
const context = vm.createContext({
  window, document: { addEventListener() {} }, URL, setTimeout: (fn, delay) => setTimeout(fn, delay).unref(), clearTimeout,
});
for (const file of ["markdown.js", "inbox-emoji.js", "inbox-message.js", "inbox-history.js", "lark-doc-icons.js", "inbox-docs.js"]) {
  vm.runInContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), context);
}

test("document comments and notices share chat mention markup and preserve avatar initials", () => {
  const parts = [
    { text: "@协作者", mention: "person" }, { text: " 请与 " },
    { text: "@本人名字", mention: "self" }, { text: " 核对 " },
    { text: "发布手册", mention: "link", url: "https://docs.example.test/docx/ref" },
    { text: "<脚本>", url: "javascript:alert(1)" },
  ];
  const pic = "/api/inbox/avatar?id=doc&doc=fixture";
  const root = { id: "root", author: "张三", parts, avatar: pic, at_me: true };
  const reply = { id: "reply", author: "李四", text: "纯文本 @李四", avatar: "https://images.example.test/pic" };
  const detail = { conv: { id: "doc:thread", name: "文档" },
    doc: { result: { comments: [{ id: "thread", replies: [root, reply] }] } } };
  const notice = { id: "notice", sender_name: "张三", avatar: pic, at_me: true, doc_notice: { kind: "mention", parts } };
  const noticeDetail = { conv: { id: "doc:notice", name: "文档" }, msgs: [notice],
    doc: { result: { status: "notifications_only" } } };
  const render = window.duomuInboxDocs.render;
  const threadHTML = render(detail);
  for (const html of [threadHTML, render(noticeDetail)]) {
    assert.match(html, /class="conv-ava" aria-hidden="true">张<img class="inbox-pic" src="\/api\/inbox\/avatar\?id=doc&amp;doc=fixture" alt=""/);
    assert.match(html, /class="im-mention">@协作者<\/span>.*class="im-mention" data-self>@你<\/span>/);
    assert.match(html, /href="https:\/\/docs.example.test\/docx\/ref" target="_blank" rel="noopener noreferrer">@发布手册<\/a>/);
    assert.match(html, /&lt;脚本&gt;/);
    assert.doesNotMatch(html, /javascript:|@本人名字/);
  }
  assert.match(threadHTML, /class="conv-ava" aria-hidden="true">李<\/span>/);
  assert.match(threadHTML, /纯文本 @李四/);
  assert.doesNotMatch(threadHTML, /images\.example|class="im-mention">@李四/);
});

test("the shared avatar error handler removes the picture overlay", () => {
  let onError, capture;
  const document = { addEventListener(type, fn, useCapture) {
    if (type === "error") { onError = fn; capture = useCapture; }
  } };
  const shared = { $: () => ({ addEventListener() {} }), bindTabs() {} };
  const duomuApp = { register(init) {
    const module = init(shared);
    while (!module.next().done) {}
  } };
  vm.runInNewContext(readFileSync(new URL("../../web/app-inbox-conversation.js", import.meta.url), "utf8"), {
    document, duomuApp, window: {}, duomuExt: { init() {} },
  });
  const avatar = { initial: "张", image: true };
  onError({ target: {
    classList: { contains: (name) => name === "inbox-pic" },
    remove() { avatar.image = false; },
  } });
  assert.equal(capture, true);
  assert.deepEqual(avatar, { initial: "张", image: false });
});

test("document panel renders bracket emoji in replies and notices and exposes a reply picker", () => {
  const lark = { emoji: [{ key: "FROWN", label: "皱眉", url: "/api/inbox/avatar?id=frown" }] };
  const { render } = window.duomuInboxDocs;
  const conv = { id: "doc:emoji", name: "文档" };
  const m = { id: "r", author: "同事", text: "[皱眉]", parts: [{ text: "[皱眉]" }, { text: "[皱眉]", literal: true }] };
  const html = render({ conv, lark, doc: { result: {
    can_reply: true, comments: [{ id: "thread", replies: [m] }],
  } } });
  assert.equal((html.match(/class="im-emoji"/g) || []).length, 2);
  assert.match(html, /data-doc-thread="thread"[^]*?alt="\[皱眉\]"/);
  assert.match(html, /data-inline-emoji[^>]+aria-expanded="false">/);
  const notice = render({ conv: { ...conv, id: "doc:emoji-notice" }, lark, msgs: [
    { id: "n", text: "[皱眉]", doc_notice: { kind: "comment" } },
    { id: "n2", text: "文字", doc_notice: { kind: "reply" } },
  ] });
  assert.match(notice, /data-doc-notice="n"[^]*?alt="\[皱眉\]"/);
  assert.doesNotMatch(notice, /data-inline-emoji/);
});
