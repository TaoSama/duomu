import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const webRoot = new URL("../../web/", import.meta.url);
const readWeb = (name) => readFileSync(new URL(name, webRoot), "utf8");

function makeHarness({ threadId = "x-thread", worker = false, historyWorker = false, ext = [], extCur = "x1", paneStatus = "idle" } = {}) {
  const supportWin = {};
  const supportCtx = vm.createContext({ window: supportWin });
  for (const file of ["markdown.js", "rich-content.js", "icons.js", "worker-turn-files.js", "worker-instructions.js"]) {
    vm.runInContext(readWeb(file), supportCtx, { filename: file });
  }

  const el = {
    id: threadId,
    children: [],
    _historyWorker: historyWorker,
    querySelector: () => null,
    openDetails: [],
    panel: {},
  };
  const listeners = new Map();
  const nodes = {
    "#thread": threadId === "thread" ? el : { querySelector: () => null },
    "#x-thread": threadId === "x-thread" ? el : { querySelector: () => null },
    "#x-working": { hidden: true, textContent: "", className: "", innerHTML: "" },
    "#pane-plan": el.panel,
    "#x-plan": el.panel,
    "#live": { addEventListener() {} },
    "#kbd-toggle": { addEventListener() {} },
    "#x-effort": { addEventListener() {} },
    "#x-composer": {},
    "#x-input": {},
    ".side-scroll": { addEventListener() {} },
  };

  const shared = {
    ext,
    extCur,
    view: threadId === "x-thread" ? "ext" : "pane",
    current: "p1",
    $: (sel) => nodes[sel] || { addEventListener() {}, hidden: true },
    $$: () => el.openDetails,
    find: () => ({ pane_id: "p1", name: "worker-1", status: paneStatus }),
    workerAtPane: () => (worker ? { name: "worker-1", status: paneStatus } : null),
    nearBottom: () => true,
    stick() {},
    selectionWithin: () => false,
    userText: (text) => text,
    md: (text, opts) => `${opts?.shareBlocks ? "[sb]" : ""}${text}`,
    esc: (text) => supportWin.duomuMarkdown.esc(text),
    ico: (name) => `<i data-ico="${name}"></i>`,
    ICON_PIN: "[pin]",
    prefs: { fold: () => true },
    took: () => "12s",
    sepTime: () => "22:19",
    fullTime: (at) => (at ? "2026-12-22 22:19" : ""),
    plainLine: (s) => String(s || "").trim(),
    extName: (row) => row?.title || "",
    markKey: (m, k, s) => `${m}|${k}|${s}`,
    KIND_LABEL: { codex: "codex", claude: "claude", agy: "antigravity" },
    toast() {},
    setReply() {},
    replayClass() {},
    route() {},
    bindComposer() {},
    loadExternal() {},
    renderExtHead() {},
    renderSessions() {},
    loadVisibleLifecycle() {},
    sideMsgActs: (id, { user = false, at = 0 } = {}) => (
      `<div class="msg-acts" data-for="${id}" data-user="${user ? 1 : 0}">${at ? '<span class="t">22:19</span>' : ""}<button data-copy="${id}"></button><button class="re-btn re-to-main" data-quote-main="${id}"></button></div>`
    ),
  };

  const ctx = vm.createContext({
    window: {
      duomuWorkerTurns: { ...supportWin.duomuWorkerTurns, bind() {} },
      duomuWorkerInstructions: supportWin.duomuWorkerInstructions,
      duomuHighlight: { createHighlighter: () => ({}) },
      duomuIcons: supportWin.duomuIcons,
      addEventListener: (t, fn) => listeners.set(t, fn),
    },
    document: { addEventListener: (t, fn) => listeners.set(t, fn) },
    location: { hash: threadId === "x-thread" ? `#/x/${extCur}` : "#/p/p1" },
    matchMedia: () => ({ matches: false }),
    setTimeout: () => 1,
    clearTimeout() {},
    duomuIcons: supportWin.duomuIcons,
    duomuApp: {
      register(init) {
        const mod = init(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(mod.next().value));
        mod.next();
      },
    },
  });

  for (const file of ["app-share-nonmain.js", "app-external-session-actions.js", "app-pane-thread-render.js", "app-external-session-stream.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  return { shared, el, draw: (msgs) => shared.drawThread(msgs, el) };
}

const tool = (name, opts = {}) => ({ kind: "tool", name, input: "cmd", output: "ok", tool_done: true, ...opts });

function wrapMatches(html) {
  return [...html.matchAll(/<div class="ext-msg-wrap([^"]*)"><div class="([^"]+)"[^>]*>([\s\S]*?)<\/div>(<div class="msg-acts"[\s\S]*?<\/div>)?<\/div>/g)]
    .map((m) => ({
      isUser: m[1].includes("is-user"),
      className: m[2],
      body: m[3],
      hasActs: !!m[4],
    }));
}

test("running external session suppresses action bars on interleaved commentary and in-progress messages while keeping completed turns", () => {
  const h = makeHarness({
    threadId: "x-thread",
    ext: [{ id: "x3", kind: "codex", status: "working", live: true, title: "排查" }],
    extCur: "x3",
  });
  h.draw([
    { kind: "user", text: "第一轮提问", at: "2026-12-22T14:10:00Z" },
    { kind: "assistant", text: "第一轮中间思考", at: "2026-12-22T14:10:05Z" },
    tool("exec"),
    { kind: "assistant", text: "第一轮最终结论", turn_ms: 8000, turn_done: true, at: "2026-12-22T14:10:12Z" },
    { kind: "user", text: "第二轮提问", at: "2026-12-22T14:18:00Z" },
    { kind: "assistant", text: "我会先查安装位置", at: "2026-12-22T14:19:00Z" },
    tool("exec"),
    { kind: "compaction", text: "上下文摘要" },
    { kind: "assistant", text: "我已经找到后台和客户端", at: "2026-12-22T14:19:10Z" },
    tool("spawn_agent", { tool_done: false, output: "" }),
  ]);

  const rows = wrapMatches(h.el.innerHTML);
  const byText = (s) => rows.find((r) => r.body.includes(s));
  assert.equal(byText("第一轮提问")?.hasActs, true);
  assert.equal(byText("第一轮中间思考")?.hasActs, false, "folded intermediate commentary must not show action bar");
  assert.equal(byText("第一轮最终结论")?.hasActs, true, "completed turn final answer must keep action bar");
  assert.equal(byText("第二轮提问")?.hasActs, true);
  assert.equal(byText("我会先查安装位置")?.hasActs, false, "interleaved commentary before tool must not show action bar");
  assert.equal(byText("我已经找到后台和客户端")?.hasActs, false, "interleaved commentary after compaction before tool must not show action bar");
  assert.doesNotMatch(byText("我会先查安装位置")?.body || "", /\[sb\]/, "intermediate commentary should not enable shareBlocks");
  assert.match(byText("第一轮最终结论")?.body || "", /\[sb\]/, "completed final answer keeps shareBlocks");
});

test("trailing assistant message hides action bar while session is running and reveals it once idle or turn_done", () => {
  const item = { id: "x3", kind: "codex", status: "working", live: true, title: "排查" };
  const h = makeHarness({ threadId: "x-thread", ext: [item], extCur: "x3" });
  const msgs = [
    { kind: "user", text: "开始排查" },
    { kind: "assistant", text: "正在输出中的文本" },
  ];
  h.draw(msgs);
  assert.equal(wrapMatches(h.el.innerHTML).find((r) => r.body.includes("正在输出中的文本"))?.hasActs, false);

  // Even while session still polls working, explicit turn_done immediately shows action bar.
  h.draw([msgs[0], { ...msgs[1], turn_done: true }]);
  assert.equal(wrapMatches(h.el.innerHTML).find((r) => r.body.includes("正在输出中的文本"))?.hasActs, true);

  // Without turn_done (older node), transitioning external status from working -> idle reveals action bar.
  h.draw(msgs);
  assert.equal(wrapMatches(h.el.innerHTML).find((r) => r.body.includes("正在输出中的文本"))?.hasActs, false);
  let redrawn = 0;
  h.el._redraw = () => { redrawn++; h.draw(msgs); };
  h.shared.extWorking(false, { redraw: false });
  assert.equal(redrawn, 0);
  item.status = "idle";
  h.shared.extWorking(false);
  assert.equal(redrawn, 1, "status change working -> idle triggers thread redraw");
  assert.equal(wrapMatches(h.el.innerHTML).find((r) => r.body.includes("正在输出中的文本"))?.hasActs, true);
});

test("managed worker hides action bars on active and folded intermediate messages while keeping final answers", () => {
  const h = makeHarness({ threadId: "thread", worker: true, paneStatus: "working" });
  h.el._workerStatus = "working";
  h.draw([
    { kind: "user", text: "任务开始" },
    { kind: "assistant", text: "先跑测试复现" },
    tool("Bash"),
    { kind: "assistant", text: "第一轮已完成。", turn_ms: 4000, turn_done: true },
    { kind: "user", text: "继续修第二个" },
    { kind: "assistant", text: "正在定位第二个问题" },
    tool("Read", { tool_done: false, output: "", tool_running: true }),
  ]);
  const rows = wrapMatches(h.el.innerHTML);
  const byText = (s) => rows.find((r) => r.body.includes(s));
  assert.equal(byText("先跑测试复现")?.hasActs, false, "folded worker intermediate message has no action bar");
  assert.equal(byText("第一轮已完成。")?.hasActs, true, "completed worker turn final answer keeps action bar");
  assert.equal(byText("正在定位第二个问题")?.hasActs, false, "active worker intermediate message has no action bar");

  // Also test worker streaming assistant text before any tool is called.
  h.draw([
    { kind: "user", text: "任务开始" },
    { kind: "assistant", text: "我先看一下源码" },
  ]);
  assert.equal(wrapMatches(h.el.innerHTML).find((r) => r.body.includes("我先看一下源码"))?.hasActs, false);
});

test("explicit codex phase=commentary never shows action bar even when idle, while legacy idle final replies and ask-prefixed replies keep it", () => {
  const h = makeHarness({
    threadId: "x-thread",
    ext: [{ id: "x1", kind: "codex", status: "idle", live: true, title: "空闲会话" }],
    extCur: "x1",
  });
  h.draw([
    { kind: "user", text: "第一题" },
    { kind: "assistant", text: "过程说明", phase: "commentary" },
    tool("Read"),
    { kind: "assistant", text: "旧日志无 turn_done 的最终回答" },
    { kind: "user", text: "第二题" },
    { kind: "assistant", text: "工具前说明" },
    tool("Edit"),
    { kind: "retry", text: "自动续跑" },
    { kind: "assistant", text: "核查通过，等待确认" },
    { kind: "ask", name: "wrap_up", text: "下一步？", options: ["继续", "结束"] },
  ]);
  const rows = wrapMatches(h.el.innerHTML);
  const byText = (s) => rows.find((r) => r.body.includes(s));
  assert.equal(byText("过程说明")?.hasActs, false);
  assert.equal(byText("旧日志无 turn_done 的最终回答")?.hasActs, true);
  assert.equal(byText("工具前说明")?.hasActs, false);
  assert.equal(byText("核查通过，等待确认")?.hasActs, true);

  // Trailing commentary message even when idle still stays without action bar.
  h.draw([
    { kind: "user", text: "第三题" },
    { kind: "assistant", text: "仅有一条未完结的 commentary", phase: "commentary" },
  ]);
  assert.equal(wrapMatches(h.el.innerHTML).find((r) => r.body.includes("仅有一条未完结的 commentary"))?.hasActs, false);
});

test("quote-to-main button on touch removes box border and solid fill while keeping ghost active feedback", () => {
  const css = readWeb("app-external-session-actions.css");
  const touchBlock = css.slice(css.indexOf("@media (hover: none)"));
  const ruleMatch = touchBlock.match(/\.msg-acts\s+\.re-to-main:not\(\.done\)\s*\{([^}]*)\}/);
  assert.ok(ruleMatch, "expected .msg-acts .re-to-main:not(.done) rule under @media (hover: none)");
  const body = ruleMatch[1];
  assert.doesNotMatch(body, /solid\s+var\(--line-2\)/, "quote-to-main must not draw a box border");
  assert.doesNotMatch(body, /background\s*:\s*var\(--bg\)/, "quote-to-main must not draw a solid background box");
  assert.match(body, /border\s*:\s*0/, "quote-to-main should explicitly clear border");
  assert.match(body, /background\s*:\s*none/, "quote-to-main should use transparent ghost background");
  assert.match(touchBlock, /\.msg-acts\s+\.re-to-main:not\(\.done\):active\s*\{[^}]*background\s*:\s*var\(--bg-3\)/, "quote-to-main should keep clear active press feedback");
});
