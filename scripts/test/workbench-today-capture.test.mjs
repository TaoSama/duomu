import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { test } from "node:test";

const ROOT = path.resolve(import.meta.dirname, "../..");

function loadCaptureModule() {
  const src = fs.readFileSync(path.join(ROOT, "web/workbench-today-capture.js"), "utf8");
  const ctx = { window: {}, globalThis: {} };
  ctx.globalThis = ctx;
  vm.runInNewContext(src, ctx);
  return ctx.window.duomuWorkbenchTodayCapture;
}

test("matchExchangeReplies matches only replies for the sent message and preserves multi-reply order", () => {
  const { matchExchangeReplies } = loadCaptureModule();
  const entries = [
    { id: "e1", role: "user", text: "other message", at: "2026-12-30T06:00:00Z" },
    { id: "e2", role: "user", text: "my capture", at: "2026-12-30T06:01:00Z" },
    // Unrelated reply quoting e1
    { id: "e3", role: "collie", text: "reply to other", re: { entry: "e1" }, at: "2026-12-30T06:01:05Z" },
    // Unquoted broadcast (must not leak in)
    { id: "e4", role: "collie", text: "scheduled broadcast", at: "2026-12-30T06:01:10Z" },
    // First progress reply to e2
    { id: "e5", role: "collie", text: "正在处理", re: { entry: "e2" }, at: "2026-12-30T06:01:15Z" },
    // Final result reply to e2 with options
    { id: "e6", role: "collie", text: "已经处理好了，要合并吗？", re: { entry: "e2" }, options: ["直接合并", "先看报告"], at: "2026-12-30T06:02:00Z" },
    // Another unrelated reply
    { id: "e7", role: "collie", text: "unrelated", re: { entry: "e999" }, at: "2026-12-30T06:02:05Z" },
  ];

  const { replies, settledMap } = matchExchangeReplies(entries, "e2", [], null);
  assert.deepEqual(Array.from(replies, (r) => r.id), ["e5", "e6"]);
  assert.equal(replies[0].text, "正在处理");
  assert.equal(replies[1].text, "已经处理好了，要合并吗？");
  assert.equal(settledMap.size, 0);
});

test("matchExchangeReplies tracks option choice settlement and chained follow-up reply", () => {
  const { matchExchangeReplies } = loadCaptureModule();
  const entries = [
    { id: "e10", role: "user", text: "检查发布", at: "2026-12-30T06:10:00Z" },
    { id: "e11", role: "collie", text: "要走灰度吗？", re: { entry: "e10" }, options: ["走灰度", "先等等"], at: "2026-12-30T06:10:10Z" },
    { id: "e12", role: "user", text: "走灰度", re: { entry: "e11" }, at: "2026-12-30T06:10:20Z" },
    { id: "e13", role: "collie", text: "好的，已安排 20:00 灰度。", re: { entry: "e12" }, at: "2026-12-30T06:10:25Z" },
  ];

  const { replies, settledMap } = matchExchangeReplies(entries, "e10", [], null);
  assert.deepEqual(Array.from(replies, (r) => r.id), ["e11", "e13"]);
  assert.equal(settledMap.get("e11")?.choice, "走灰度");
});

test("resolveRootEntry links by entryId or client_id across entries and pendingSays", () => {
  const { resolveRootEntry } = loadCaptureModule();
  const pending = [{ id: "", client_id: "cid-1", role: "user", text: "hello", receipt: { state: "failed" } }];
  const entries = [{ id: "e20", client_id: "cid-2", role: "user", text: "confirmed" }];

  const fromPending = resolveRootEntry({ clientId: "cid-1", entryId: "" }, entries, pending);
  assert.equal(fromPending?.pending?.client_id, "cid-1");
  assert.equal(fromPending?.entry?.receipt?.state, "failed");

  const fromConfirmed = resolveRootEntry({ clientId: "cid-2", entryId: "" }, entries, pending);
  assert.equal(fromConfirmed?.entry?.id, "e20");
  assert.equal(fromConfirmed?.pending, null);
});

test("matchExchangeReplies supports turn_reply_to fallback and detects legacy unattributed newer replies", () => {
  const { matchExchangeReplies } = loadCaptureModule();
  const entries = [
    { id: "e100", role: "user", text: "问个问题", at: "2026-12-30T07:00:00Z" },
    // Unquoted reply attributed via backend turn_reply_to
    { id: "e101", role: "collie", text: "这是不带 --re 的本轮回复", turn_reply_to: "e100", at: "2026-12-30T07:00:05Z" },
    // Proactive timer broadcast with neither re nor turn_reply_to -> must NOT match
    { id: "e102", role: "collie", text: "定时提醒播报", at: "2026-12-30T07:00:10Z" },
    // Explicit re pointing elsewhere must NOT match e100 even if turn_reply_to were set
    { id: "e103", role: "collie", text: "回别人", re: { entry: "e1" }, turn_reply_to: "e100", at: "2026-12-30T07:00:15Z" },
  ];
  const res = matchExchangeReplies(entries, "e100", [], null);
  assert.deepEqual(Array.from(res.replies, (r) => r.id), ["e101"]);

  // Legacy hub / old data: newer collie message without re or turn_reply_to after our user entry
  const legacyEntries = [
    { id: "e200", role: "user", text: "旧主站提问", at: "2026-12-30T07:10:00Z" },
    { id: "e201", role: "collie", text: "旧主站没带字段的回复", at: "2026-12-30T07:10:05Z" },
  ];
  const legacy = matchExchangeReplies(legacyEntries, "e200", [], null);
  assert.deepEqual(Array.from(legacy.replies, (r) => r.id), []);
  assert.equal(legacy.hasNewerUnattributedReply, true);
});

test("workbench i18n defines complete zh/en pairs for inline capture keys", () => {
  const src = fs.readFileSync(path.join(ROOT, "web/i18n-workbench.js"), "utf8");
  const required = [
    "wb.captureText", "wb.captureAria", "wb.capFollowPlaceholder",
    "wb.capAttachAria", "wb.capSendAria", "wb.capSending", "wb.capProcessing",
    "wb.capFailed", "wb.capUnknown", "wb.capRetry", "wb.capEdit",
    "wb.capExpand", "wb.capCollapseText", "wb.capOpenChat", "wb.capCollapse",
    "wb.capCustomPlaceholder", "wb.capSettled", "wb.capSettledDone",
  ];
  for (const key of required) {
    const re = new RegExp(`"${key.replace(".", "\\.")}"\\s*:\\s*\\[\\s*"[^"]+"\\s*,\\s*"[^"]+"\\s*\\]`);
    assert.match(src, re, `missing bilingual pair for ${key}`);
  }
});
