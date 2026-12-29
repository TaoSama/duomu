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
    classList: { toggle() {}, add() {}, remove() {} },
    _historyWorker: historyWorker,
    querySelector: () => null,
    openDetails: [],
    panel: {},
  };
  const listeners = new Map();
  const openedStreams = [];
  const noopEl = () => ({ addEventListener() {}, hidden: true, className: "", textContent: "", innerHTML: "", _selectDraft() {}, _slashPrefetch() {} });
  const nodes = {
    "#thread": threadId === "thread" ? el : { querySelector: () => null },
    "#x-thread": threadId === "x-thread" ? el : { querySelector: () => null },
    "#x-working": { hidden: true, textContent: "", className: "", innerHTML: "" },
    "#pane-plan": el.panel,
    "#x-plan": el.panel,
    "#live": { addEventListener() {} },
    "#kbd-toggle": { addEventListener() {} },
    "#x-effort": { addEventListener() {}, hidden: true },
    "#x-chips": { hidden: true },
    "#x-model": { hidden: true },
    "#x-composer": noopEl(),
    "#x-input": noopEl(),
    "#x-tag": noopEl(),
    "#x-forget": noopEl(),
    "#x-stop": noopEl(),
    "#x-takeover": noopEl(),
    "#x-name": noopEl(),
    "#x-kind": noopEl(),
    "#x-status": noopEl(),
    "#x-note": noopEl(),
    "#x-hint": noopEl(),
    ".side-scroll": { addEventListener() {} },
  };

  const shared = {
    ext,
    extCur,
    extStream: null,
    view: threadId === "x-thread" ? "ext" : "pane",
    current: "p1",
    $: (sel) => nodes[sel] || noopEl(),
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
    ago: () => "1 分钟前",
    tilde: (p) => p || "",
    machineName: (m) => m || "",
    paneMachine: () => "",
    hubOf: () => null,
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
    loadExternal: async () => {},
    renderSessionCwd() {},
    renderSessions() {},
    loadVisibleLifecycle() {},
    resetTailView() {},
    resetEarlier(target, url) {
      target._older = null;
      target._olderEarlier = 0;
      target._liveEarlier = 0;
      const earlier = target._earlier = { url, loading: false, failed: false };
      return earlier;
    },
    primeThread() {},
    keepThread() {},
    earlierCursor: () => 0,
    withSending: (_key, msgs) => msgs,
    threadMsgs: (target) => (target._older || []).concat(target._msgs || []),
    applyPatch(target, patch) {
      target._msgs = patch.msgs || [];
      return shared.threadMsgs(target);
    },
    openES(url) {
      const esListeners = new Map();
      const es = {
        url,
        readyState: 1,
        closed: false,
        addEventListener(type, fn) {
          if (!esListeners.has(type)) esListeners.set(type, []);
          esListeners.get(type).push(fn);
        },
        emit(type, data) {
          const payload = typeof data === "string" ? data : JSON.stringify(data);
          for (const fn of esListeners.get(type) || []) fn({ data: payload });
        },
        close() { this.closed = true; this.readyState = 2; },
      };
      openedStreams.push(es);
      return es;
    },
    sideMsgActs: (id, { user = false, at = 0 } = {}) => (
      `<div class="msg-acts" data-for="${id}" data-user="${user ? 1 : 0}">${at ? '<span class="t">22:19</span>' : ""}<button data-copy="${id}"></button><button class="re-btn re-to-main" data-quote-main="${id}"></button></div>`
    ),
  };

  const ctx = vm.createContext({
    EventSource: { CLOSED: 2 },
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

  for (const file of ["app-share-nonmain.js", "app-external-session-actions.js", "app-pane-thread-render.js", "app-external-session-stream.js", "app-external-session-view.js"]) {
    vm.runInContext(readWeb(file), ctx, { filename: file });
  }
  return { shared, el, openedStreams, draw: (msgs) => shared.drawThread(msgs, el) };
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
  assert.match(byText("我会先查安装位置")?.body || "", /\[sb\]/, "intermediate commentary must keep shareBlocks for in-body code actions and marker stripping");
  assert.match(byText("第一轮最终结论")?.body || "", /\[sb\]/, "completed final answer keeps shareBlocks");
  assert.match(h.el.innerHTML, /<div class="msg assistant session-markdown"[^>]*data-id="nm:\d+"[^>]*>\[sb\]我会先查安装位置<\/div>/, "intermediate commentary keeps data-id for block share resolution while omitting .msg-acts");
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

test("external session gone event restores trailing message action bar while still blocking stale SSE writes", async () => {
  const item = { id: "x3", kind: "codex", status: "working", live: true, title: "排查" };
  const h = makeHarness({ threadId: "x-thread", ext: [item], extCur: "x3" });
  await h.shared.openExt("x3");
  const es = h.openedStreams.at(-1);
  assert.ok(es, "expected EventSource to open");
  h.el._older = [{ kind: "user", text: "更早一页问题" }];
  es.emit("patch", {
    msgs: [
      { kind: "user", text: "当前问题" },
      { kind: "assistant", text: "无 turn_done 的尾条回复" },
    ],
  });
  let rows = wrapMatches(h.el.innerHTML);
  assert.equal(rows.find((r) => r.body.includes("无 turn_done 的尾条回复"))?.hasActs, false, "hidden while working");

  // External process exits before external list poll switches away from working.
  es.emit("gone", {});
  assert.equal(es.closed, true, "gone closes the SSE stream");
  rows = wrapMatches(h.el.innerHTML);
  assert.equal(rows.find((r) => r.body.includes("更早一页问题"))?.hasActs, true, "previously loaded earlier page survives gone redraw");
  assert.equal(rows.find((r) => r.body.includes("无 turn_done 的尾条回复"))?.hasActs, true, "trailing reply recovers action bar immediately on gone");

  // Subsequent external list poll updates status to idle and refreshes header: action bar remains visible.
  item.status = "idle";
  h.shared.renderExtHead();
  rows = wrapMatches(h.el.innerHTML);
  assert.equal(rows.find((r) => r.body.includes("无 turn_done 的尾条回复"))?.hasActs, true, "trailing reply keeps action bar after poll returns idle");

  // Stale SSE event on the closed stream must never overwrite the thread.
  es.emit("patch", { msgs: [{ kind: "assistant", text: "旧流脏写入" }] });
  assert.doesNotMatch(h.el.innerHTML, /旧流脏写入/, "closed stream cannot write back into the thread");
});

test("standalone compaction preserves prior finalized replies while mid-turn compaction still suppresses intermediate text", () => {
  const hist = makeHarness({ threadId: "x-thread", ext: [], extCur: "h:h1" });
  hist.draw([
    { kind: "user", text: "第一轮问题" },
    { kind: "assistant", text: "明确 final_answer 的结论", phase: "final_answer" },
    { kind: "compaction", text: "独立压缩摘要一" },
    { kind: "user", text: "第二轮问题" },
    { kind: "assistant", text: "旧格式无标记的最终结论" },
    { kind: "compaction", text: "独立压缩摘要二" },
    { kind: "user", text: "第三轮问题" },
    { kind: "assistant", text: "同回合压缩前中间说明" },
    { kind: "compaction", text: "同回合自动压缩摘要" },
    { kind: "assistant", text: "压缩后继续调研" },
    tool("Read"),
    { kind: "assistant", text: "第三轮最终回答" },
    { kind: "compaction", text: "结尾手动压缩摘要" },
  ]);
  const rows = wrapMatches(hist.el.innerHTML);
  const byText = (s) => rows.find((r) => r.body.includes(s));
  assert.equal(byText("明确 final_answer 的结论")?.hasActs, true, "explicit final_answer before compaction keeps action bar");
  assert.equal(byText("旧格式无标记的最终结论")?.hasActs, true, "legacy final reply before standalone compaction -> user keeps action bar");
  assert.equal(byText("同回合压缩前中间说明")?.hasActs, false, "mid-turn commentary before compaction -> assistant/tool hides action bar");
  assert.equal(byText("压缩后继续调研")?.hasActs, false, "commentary before tool hides action bar");
  assert.equal(byText("第三轮最终回答")?.hasActs, true, "final reply before trailing standalone compaction in history keeps action bar");

  // While a session is still actively working/compacting, trailing assistant -> compaction stays suppressed.
  const active = makeHarness({
    threadId: "x-thread",
    ext: [{ id: "x3", kind: "claude", status: "working", live: true, title: "运行中" }],
    extCur: "x3",
  });
  active.draw([
    { kind: "user", text: "长任务" },
    { kind: "assistant", text: "正在自动压缩准备续跑" },
    { kind: "compaction", text: "自动压缩中摘要" },
  ]);
  assert.equal(wrapMatches(active.el.innerHTML).find((r) => r.body.includes("正在自动压缩准备续跑"))?.hasActs, false);
});
