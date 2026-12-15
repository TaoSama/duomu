import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { withMainChatStubs } from "./main-chat-stubs.mjs";

const source = readFileSync(new URL("../../web/app-main-chat-composer.js", import.meta.url), "utf8");

function fixture() {
  const pendingSays = [], sent = [];
  const shared = {
    ...withMainChatStubs(),
    $: () => ({ addEventListener() {}, querySelector: () => null }),
    $$: () => [], sup: {}, view: "other", pendingSays, target: {},
    chatEntries: () => [], targetNow: () => ({}), modelNow: () => ({ model: "", effort: "" }),
    renderSide() {}, renderSuper() {}, markSuperRead() {}, bindComposer() {}, bindComposerLinkPreview() {},
    withQuotePrefix: (text, re) => `> 引用 ${re.who}：${re.text}\n\n${text}`,
    api: async (path, options) => { sent.push(options.body); return { entry: `e${sent.length}` }; },
  };
  let exported;
  vm.runInNewContext(source, {
    window: {}, crypto: { getRandomValues: (array) => array.fill(2) },
    AbortSignal: { timeout: () => undefined }, Date,
    document: { addEventListener() {}, querySelector: () => null },
    duomuApp: { register(fn) { const module = fn(shared); exported = module.next().value; module.next(); } },
  });
  return { exported, pendingSays, sent };
}

test("an external reference without a Duomu entry is included in the sent text once", async () => {
  const f = fixture();
  const reply = { entry: "", who: "外部会话 · Redis 排查", text: "连接泄漏已修复" };
  await f.exported.sendSuper("乐观正文", reply, Promise.resolve("最终正文"));
  assert.equal(f.sent.length, 1);
  assert.equal(f.sent[0].text, "> 引用 外部会话 · Redis 排查：连接泄漏已修复\n\n最终正文");
  assert.equal(f.sent[0].re, "");
  assert.equal(f.pendingSays[0].text, f.sent[0].text);
  assert.equal(f.pendingSays[0].re, null, "the optimistic bubble does not render the same quote twice");
});

test("an internal reply keeps its entry link and does not duplicate its quote in the body", async () => {
  const f = fixture();
  const reply = { entry: "e-source", who: "Duomu", text: "内部原消息" };
  await f.exported.sendSuper("继续处理", reply, "继续处理");
  assert.equal(f.sent[0].text, "继续处理");
  assert.equal(f.sent[0].re, "e-source");
  assert.equal(f.pendingSays[0].re, reply);
});
