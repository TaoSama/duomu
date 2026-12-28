import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const window = {};
const context = vm.createContext({ window });
for (const file of ["markdown.js", "rich-content.js", "icons.js", "worker-turn-files.js", "worker-instructions.js"]) {
  vm.runInContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), context);
}
const turns = window.duomuWorkerTurns;
const user = { kind: "user", text: "Start." };
const answer = { kind: "assistant", text: "Done.", turn_ms: 1000 };
const edit = (path, added, removed) => ({
  kind: "tool", name: "Edit", input: path, tool_done: true, tool_files: [{ path, added, removed, lines: ["@@ -3 +3 @@", "-old", "+new"] }],
});

// Mirrors app-share-nonmain.js: stable virtual ids keyed on message objects.
const nonMainIds = new WeakMap();
let nonMainSeq = 0;
const virtualId = (msg) => {
  let id = nonMainIds.get(msg);
  if (!id) { id = "nm:" + (++nonMainSeq); nonMainIds.set(msg, id); }
  return id;
};

test("files are grouped by completed turn and merge changes to the same path", () => {
  const msgs = [user, edit("src/a.js", 1, 1), edit("src/a.js", 3, 4), answer, user, answer];
  const plan = turns.plan(msgs, "idle");
  const first = plan.receipts.get(3);
  assert.equal(first.files.length, 1);
  assert.equal(first.files[0].parts.length, 2);
  assert.equal(first.files[0].added, 4);
  assert.equal(first.files[0].removed, 5);
  assert.equal(plan.receipts.has(5), false);
  assert.match(turns.receipt(first, 3, false), /本轮改动.*1 个文件.*\+4.*−5/s);
  assert.equal(turns.plan([user, answer], "idle").turns.size, 0);
});

test("running view highlights only the pending step and retains failures", () => {
  const failure = { kind: "tool", name: "Bash", input: "test", tool_done: true, error: true, tool_failure: "退出码 1" };
  const running = { kind: "tool", name: "Bash", input: "test", tool_running: true, output: "halfway" };
  const group = turns.plan([user, failure, running], "working").turns.get(1);
  assert.equal(group.current, 2);
  assert.equal(group.failures[0].index, 1);
  assert.match(turns.failureRows(group)[0], /data-turn-failure="1".*Bash 失败.*退出码 1/s);
  assert.match(turns.live(running, 2, true), /正在运行 Bash.*halfway/s);
  assert.equal(turns.plan([user, running], "blocked").turns.get(1).active, true);
});

test("failure jump expands the original details and both containing folds", () => {
  const make = (parent, tagName = "DETAILS") => ({ tagName, parentElement: parent, open: false });
  let focused = false, scrolled = false;
  const thread = { querySelector(selector) { assert.equal(selector, 'details.tool[data-i="17"]'); return failed; } };
  const turn = make(thread), run = make(turn), failed = make(make(run, "DIV"));
  failed.querySelector = () => ({ focus({ preventScroll }) { focused = preventScroll; } });
  failed.scrollIntoView = ({ block }) => { scrolled = block === "nearest"; };
  turns.reveal(thread, 17);
  assert.ok(turn.open && run.open && failed.open);
  assert.ok(focused && scrolled);
});

test("Diff viewer escapes source, maps hunk line numbers and renders accordion multi-file and tool scope", () => {
  let lines = turns.diffLines(["@@ -8,2 +10,2 @@", "-<script>", "+</script>", " context", "@@", "+no line number"]);
  assert.match(lines, /del" data-line-no="8">.*>8<.*&lt;script&gt;/);
  assert.match(lines, /add" data-line-no="10">.*>10<.*&lt;\/script&gt;/);
  assert.match(lines, /data-line-no="11">.*>11<.* context/);
  assert.match(lines, /aria-hidden="true"><\/span><code>\+no line number/);
  const files = [edit("src/a.js", 1, 1).tool_files[0], { path: "src/b<.js", added: 2, removed: 0, partial: true, unknown: true }];
  const first = turns.dialogHTML(files, 0, false);
  const second = turns.dialogHTML(files, 1, false);
  const allOpen = turns.dialogHTML(files, 0, false, { openFiles: new Set([0, 1]) });
  assert.match(first, /worker-diff-summary-pill.*\+3.*−1.*2 个文件/s);
  assert.match(first, /data-diff-action="toggle-all">全部展开<\/button>/);
  assert.match(first, /data-diff-file-index="0" data-open="1".*data-diff-toggle="0" aria-expanded="true".*<strong>a\.js<\/strong><small>src\/<\/small>/s);
  assert.match(first, /data-diff-file-index="1">.*data-diff-toggle="1" aria-expanded="false".*worker-diff-file-body" hidden>/s);
  assert.match(first, /data-diff-action="quote-snippet".*引用到输入框/s);
  assert.match(second, /data-diff-file-index="1" data-open="1".*<strong>b&lt;\.js<\/strong><small>src\/<\/small>.*补丁节选/s);
  assert.match(second, /部分变更行数未知/);
  assert.match(allOpen, /data-diff-action="toggle-all">全部收起<\/button>/);
  assert.doesNotMatch(first, /<select/);
  const singleTool = turns.dialogHTML(files.slice(0, 1), 0, true);
  assert.match(singleTool, /工具 Diff/);
  assert.doesNotMatch(singleTool, /data-diff-action="toggle-all"/);
});

test("extractQuote reads partial-line, multi-line, and cross-file selections accurately and falls back to first open file", () => {
  const files = [
    { path: "src/first.go", added: 2, removed: 1, lines: ["@@ -10,3 +10,4 @@", " ctx", "-old", "+new1", "+new2"] },
    { path: "src/second.go", added: 3, removed: 0, lines: ["@@ -20,2 +20,5 @@", "+alpha", "+beta", "+gamma", "+delta"] },
  ];
  // Fallback with no selection uses the first currently open file (index 1, not hardcoded 0).
  const fallback = turns.extractQuote(null, files, new Set([1]));
  assert.equal(fallback.path, "src/second.go");
  assert.equal(fallback.formatted, "> src/second.go\n> +alpha\n> +beta\n> +gamma\n");

  const makeRow = (lineNo, text) => {
    const textNode = { textContent: text };
    const code = { textContent: text, firstChild: textNode };
    return { dataset: { lineNo: String(lineNo) }, querySelector: () => code, textNode, code };
  };
  const firstRows = [makeRow(10, " ctx"), makeRow(11, "+new1"), makeRow(12, "+new2")];
  const secondRows = [makeRow(20, "+alpha"), makeRow(21, "+beta"), makeRow(22, "+gamma")];
  const firstCode = { dataset: { diffPath: "src/first.go" }, querySelectorAll: (sel) => sel === ".worker-diff-line" ? firstRows : [] };
  const secondCode = { dataset: { diffPath: "src/second.go" }, querySelectorAll: (sel) => sel === ".worker-diff-line" ? secondRows : [] };
  const dialog = {
    contains: (node) => node === firstCode || node === secondCode,
    querySelectorAll: (sel) => sel === ".worker-diff-code" ? [firstCode, secondCode] : [],
  };

  const prevGetSel = context.getSelection;
  try {
    // Half-line selection: keeps only the selected substring, not the full line.
    const partialRange = {
      startContainer: secondRows[1].textNode,
      startOffset: 1,
      endContainer: secondRows[1].textNode,
      endOffset: 4,
      intersectsNode: (node) => node === secondCode || node === secondRows[1],
    };
    context.getSelection = () => ({ isCollapsed: false, rangeCount: 1, anchorNode: secondRows[1].textNode, getRangeAt: () => partialRange });
    const partial = turns.extractQuote(dialog, files, new Set([0, 1]));
    assert.equal(partial.path, "src/second.go");
    assert.equal(partial.formatted, "> src/second.go:21\n> bet\n");

    // Multi-line selection with partial start and end offsets.
    const multiRange = {
      startContainer: secondRows[1].textNode,
      startOffset: 2,
      endContainer: secondRows[2].textNode,
      endOffset: 4,
      intersectsNode: (node) => node === secondCode || node === secondRows[1] || node === secondRows[2],
    };
    context.getSelection = () => ({ isCollapsed: false, rangeCount: 1, anchorNode: secondRows[1].textNode, getRangeAt: () => multiRange });
    const multi = turns.extractQuote(dialog, files, new Set([0, 1]));
    assert.equal(multi.path, "src/second.go");
    assert.equal(multi.formatted, "> src/second.go:21-22\n> eta\n> +gam\n");

    // Cross-file selection preserves both files with their respective paths and line numbers.
    const crossRange = {
      startContainer: firstRows[2].textNode,
      startOffset: 1,
      endContainer: secondRows[0].textNode,
      endOffset: 4,
      intersectsNode: (node) => node === firstCode || node === secondCode || node === firstRows[2] || node === secondRows[0],
    };
    context.getSelection = () => ({ isCollapsed: false, rangeCount: 1, anchorNode: firstRows[2].textNode, getRangeAt: () => crossRange });
    const cross = turns.extractQuote(dialog, files, new Set([0, 1]));
    assert.equal(cross.path, "src/first.go, src/second.go");
    assert.equal(cross.formatted, "> src/first.go:12\n> new2\n\n> src/second.go:20\n> +alp\n");

    // Cross-file selection spanning a collapsed middle file skips its hidden code DOM.
    const thirdRows = [makeRow(30, "+thirdLine")];
    const collapsedBody = { hidden: true };
    const collapsedSection = { dataset: {} };
    const collapsedMiddle = {
      dataset: { diffPath: "src/second.go" },
      closest: (sel) => sel === ".worker-diff-file-body" ? collapsedBody
        : sel === ".worker-diff-file" ? collapsedSection
        : sel === "[hidden]" ? collapsedBody : null,
      querySelectorAll: (sel) => sel === ".worker-diff-line" ? secondRows : [],
    };
    const thirdCode = { dataset: { diffPath: "src/third.go" }, querySelectorAll: (sel) => sel === ".worker-diff-line" ? thirdRows : [] };
    const threeDialog = {
      contains: (node) => node === firstCode || node === collapsedMiddle || node === thirdCode,
      querySelectorAll: (sel) => sel === ".worker-diff-code" ? [firstCode, collapsedMiddle, thirdCode] : [],
    };
    const skipCollapsedRange = {
      startContainer: firstRows[2].textNode,
      startOffset: 1,
      endContainer: thirdRows[0].textNode,
      endOffset: 6,
      intersectsNode: (node) => node === firstCode || node === collapsedMiddle || node === thirdCode
        || node === firstRows[2] || secondRows.includes(node) || node === thirdRows[0],
    };
    context.getSelection = () => ({ isCollapsed: false, rangeCount: 1, anchorNode: firstRows[2].textNode, getRangeAt: () => skipCollapsedRange });
    const skipped = turns.extractQuote(threeDialog, [...files, { path: "src/third.go", added: 1, removed: 0, lines: ["@@ -30 +30 @@", "+thirdLine"] }], new Set([0, 2]));
    assert.equal(skipped.path, "src/first.go, src/third.go");
    assert.equal(skipped.formatted, "> src/first.go:12\n> new2\n\n> src/third.go:30\n> +third\n");
    assert.doesNotMatch(skipped.formatted, /second\.go|alpha|beta|gamma/);
  } finally {
    context.getSelection = prevGetSel;
  }
});

test("file list folds excess rows and avoids rendering path labels as markup", () => {
  const msgs = [user, ...Array.from({ length: 8 }, (_, i) => edit(`src/<${i}>.js`, 1, 1)), answer];
  const receipt = turns.plan(msgs, "idle").receipts.get(9);
  const html = turns.receipt(receipt, 9, false);
  assert.match(html, /其余 3 个文件/);
  assert.match(html, /&lt;7&gt;\.js/);
  assert.doesNotMatch(html, /<7>/);
});

test("paged turns use the summary until their beginning is loaded", () => {
  const change = edit("src/a.js", 1, 1);
  const summaryFile = { path: "src/a.js", added: 1, removed: 1, parts: [{ step: 1, partial: true, lines: ["-old"] }] };
  const final = { ...answer, turn_files: { files: [summaryFile], partial: true } };
  const paged = turns.plan([change, final], "idle").receipts.get(1);
  assert.equal(paged.partial, true);
  assert.equal(paged.files[0], summaryFile);
  for (const boundary of [user, answer]) {
    const full = turns.plan([boundary, change, final], "idle").receipts.get(2);
    assert.equal(full.partial, undefined);
    assert.deepEqual(full.files[0].parts[0].lines, change.tool_files[0].lines);
  }
});

function threadRenderer(id, worker = false, en = false) {
  const el = { id, children: [], _historyWorker: false, querySelector: () => null, openDetails: [], panel: {} };
  el.fold = true;
  const registration = { addEventListener() {} };
  const shared = {
    $: (selector) => selector.endsWith("-plan") ? el.panel : registration, $$: () => el.openDetails,
    find: () => ({ name: "sample" }), workerAtPane: () => worker, nearBottom: () => true, stick() {},
    selectionWithin: () => false,
    userText: (text) => text, md: (text) => text, esc: (text) => window.duomuMarkdown.esc(text),
    prefs: { fold: () => el.fold }, took: () => "1s",
    nonMainShare: { virtualId, shareActHTML: () => "" },
  };
  const renderContext = vm.createContext({
    window: {
      duomuWorkerTurns: { ...turns, bind() {} },
      duomuWorkerInstructions: window.duomuWorkerInstructions,
      duomuHighlight: { createHighlighter: () => ({}) },
      duomuIcons: window.duomuIcons,
    },
    DuomuI18n: en ? { t: (key) => ({
      "pane.retryResume": "Auto-resumed after a temporary model interruption",
      "pane.retryWatchdog": "Auto-resumed after an inactivity interrupt",
    })[key] } : undefined,
    duomuIcons: window.duomuIcons,
    duomuApp: { register(init) {
      const generator = init(shared);
      const renderer = generator.next().value;
      el.draw = shared.drawThread = renderer.drawThread;
      shared.drawWorkerPlan = renderer.drawWorkerPlan;
      generator.next();
    } },
  });
  vm.runInContext(readFileSync(new URL("../../web/app-pane-thread-render.js", import.meta.url), "utf8"), renderContext);
  const direct = readFileSync(new URL("../../web/app-direct-machines.js", import.meta.url), "utf8");
  const start = direct.indexOf("  function primeThread(");
  const end = direct.indexOf("  function setThreadProgress(", start);
  el.openCached = vm.runInNewContext(direct.slice(start, end) + `
    ((el, key, msgs, plan) => {
      threadCache.set(key, { msgs, plan });
      primeThread(el, key);
    })
  `, { shared, threadCache: new Map() });
  return el;
}

test("ordinary pane and read-only external conversations render the legacy blocks", () => {
  for (const id of ["thread", "x-thread"]) {
    const el = threadRenderer(id);
    el.draw([user, { kind: "tool", name: "Read", input: "sample.txt", output: "read this" }, answer], el);
    assert.equal(el._blocks.length, 3);
    assert.match(el._blocks[0], /msg user.*Start/);
    assert.match(el._blocks[1], /class="turn".*已工作 1s.*<pre>read this<\/pre>/s);
    assert.match(el._blocks[2], /msg assistant.*Done/);
    assert.doesNotMatch(el.innerHTML, /worker-turn/);
  }
});

test("automatic retries render as quiet standalone notes in every transcript view", () => {
  const text = "[collie] 继续 (resume-test)：你上一轮被模型 API 的错误打断了（不是任务本身的问题），接着做没做完的事。";
  const watchdog = "[collie] Your last turn stopped: nothing on your screen changed for 12 min, so Duomu interrupted it. Carry on with what you were doing; the events you had are still yours to handle. A command that hangs is a job for a worker: hand it over.";
  const history = threadRenderer("x-thread");
  history._historyWorker = true;
  for (const el of [threadRenderer("thread", true), history, threadRenderer("x-thread")]) {
    el.draw([user, { kind: "retry", text }, answer], el);
    assert.match(el._blocks[1], /^<div class="retry-note" role="note" title="\[collie\] 继续/);
    assert.match(el._blocks[1], /模型临时中断，已自动续跑/);
    assert.doesNotMatch(el._blocks[1], /msg user|<details/);
    el.draw([user, { kind: "user", text }, answer], el);
    assert.match(el._blocks[1], /retry-note/);
    assert.doesNotMatch(el._blocks[1], /msg user/);
    el.draw([user, { kind: "retry", text: watchdog }, answer], el);
    assert.match(el._blocks[1], /长时间无响应，已自动打断并续跑/);
  }
  const classified = threadRenderer("thread", true);
  classified.draw([user, { kind: "retry", text: "resumed without a stored prefix" }, answer], classified);
  assert.match(classified._blocks[1], /retry-note/);
  assert.match(classified._blocks[1], /模型临时中断，已自动续跑/);

  const human = { kind: "user", text: "请解释：" + text };
  const el = threadRenderer("thread", true);
  el.draw([human, answer], el);
  assert.match(el._blocks[0], /msg user/);
  assert.doesNotMatch(el._blocks[0], /retry-note/);

  const en = threadRenderer("thread", true, true);
  en.draw([{ kind: "retry", text }, { kind: "retry", text: watchdog }], en);
  assert.match(en.innerHTML, /Auto-resumed after a temporary model interruption/);
  assert.match(en.innerHTML, /Auto-resumed after an inactivity interrupt/);
});

test("retry notice tooltips escape the original prompt", () => {
  const text = "[collie] 继续 (resume-test)：你上一轮被模型 API 的错误打断了（不是任务本身的问题），接着做没做完的事。";
  const el = threadRenderer("thread", true);
  el.draw([{ kind: "retry", text: text + "\n<unsafe>" }], el);
  // Backend classification is authoritative; even an unknown retry payload is escaped.
  assert.match(el.innerHTML, /&lt;unsafe&gt;/);
  assert.doesNotMatch(el.innerHTML, /<unsafe>/);
});

test("machine instructions fold only in worker threads and preserve manual expansion", () => {
  const task = "[collie] 1 new event\n\n#t42 · chat:main · system\n  You are worker \"demo\", managed by Duomu (thread chat:main). Your task:\n\n  Ship the fix\n\n  How this works:\n  Report back.\n";
  const quote = { kind: "user", text: "[引用 1] 聊天消息 e42 · 你 · 05:20\n> 保留这条人工引用" };
  const messages = [{ kind: "user", text: task }, quote];
  const history = threadRenderer("x-thread");
  history._historyWorker = true;
  for (const el of [threadRenderer("thread", true), history]) {
    el.draw(messages, el);
    assert.match(el._blocks[0], /machine-instruction.*任务背景.*Ship the fix/s);
    assert.doesNotMatch(el._blocks[0], /How this works|You are worker/);
    assert.match(el._blocks[1], /msg user.*引用 1/s);
    el.openDetails = [{ dataset: { i: "instruction0" } }];
    el.draw(messages, el);
    assert.match(el._blocks[0], /data-i="instruction0" open/);
  }
  const ordinary = threadRenderer("x-thread");
  ordinary.draw(messages, ordinary);
  assert.doesNotMatch(ordinary.innerHTML, /machine-instruction/);
  assert.match(ordinary.innerHTML, /msg user.*You are worker/s);
});

test("compaction stays in its own closed details row in ordinary and worker conversations", () => {
  const history = threadRenderer("x-thread");
  history._historyWorker = true;
  const summary = { kind: "compaction", text: "Summary body" };
  const steps = edit("after.js", 1, 1);
  for (const el of [threadRenderer("thread", true), history, threadRenderer("x-thread")]) {
    el.draw([user, summary, steps, answer], el);
    assert.match(el._blocks[0], /msg user.*Start/);
    assert.match(el._blocks[1], /^<details class="turn compaction" data-i="compact1"\s*>.*<summary>上下文已压缩 · 查看摘要.*Summary body/s);
    assert.match(el._blocks[2], /已工作/);
    assert.match(el._blocks[3], /msg assistant.*Done/);
    el.openDetails = [{ dataset: { i: "compact1" } }];
    el.draw([user, summary, steps, answer], el);
    assert.match(el._blocks[1], /data-i="compact1" open/);
  }
});

test("prepending history keeps the same ordinary transcript summary open", () => {
  const summary = { kind: "compaction", text: "Current summary" };
  const older = { kind: "compaction", text: "Earlier summary" };
  for (const id of ["thread", "x-thread"]) {
    const el = threadRenderer(id);
    el.draw([user, summary, answer], el);
    el.openDetails = [{ dataset: { i: "compact1" } }];
    el.draw([{ ...user }, older, user, summary, answer], el);
    assert.doesNotMatch(el._blocks[1], /data-i="compact1" open/);
    assert.match(el._blocks[3], /data-i="compact3" open.*Current summary/s);
  }
});

test("continuous tools honor the fold preference in live, historical and ordinary conversations", () => {
  const tools = Array.from({ length: 4 }, (_, i) => edit(`step-${i + 1}.js`, 1, 1));
  const history = threadRenderer("x-thread");
  history._historyWorker = true;
  for (const el of [threadRenderer("thread", true), history, threadRenderer("x-thread")]) {
    el.draw([user, ...tools.slice(0, 3), answer], el);
    assert.doesNotMatch(el.innerHTML, /class="toolrun"/);
    el.draw([user, ...tools, answer], el);
    assert.match(el.innerHTML, /class="toolrun"[^>]*>\s*<summary><span class="n">4 个步骤/);
    assert.match(el.innerHTML, /<\/details><details class="tool " data-i="4"/);
    el.fold = false;
    el.draw([user, ...tools, answer], el);
    assert.doesNotMatch(el.innerHTML, /class="toolrun"/);
    assert.equal((el.innerHTML.match(/<details class="tool "/g) || []).length, 4);
  }
});

test("a running fourth tool counts toward the fold and stays visible in the live card", () => {
  const el = threadRenderer("thread", true);
  el._workerStatus = "working";
  const tools = [edit("first.js", 1, 1), edit("second.js", 1, 1), edit("third.js", 1, 1)];
  const running = { kind: "tool", name: "Bash", input: "running", tool_running: true };
  el.draw([user, ...tools.slice(0, 2), running], el);
  assert.doesNotMatch(el.innerHTML, /class="toolrun"/);
  assert.equal((el.innerHTML.match(/<details class="tool "/g) || []).length, 2);
  assert.match(el.innerHTML, /正在运行 Bash/);

  el.draw([user, ...tools, running], el);
  assert.match(el.innerHTML, /class="toolrun"[^>]*>\s*<summary><span class="n">4 个步骤/);
  assert.match(el.innerHTML, /class="worker-turn-live"[^>]*>.*正在运行 Bash/s);
  assert.equal((el.innerHTML.match(/<details class="tool "/g) || []).length, 3);
  el.fold = false;
  el.draw([user, ...tools, running], el);
  assert.doesNotMatch(el.innerHTML, /class="toolrun"/);
  assert.match(el.innerHTML, /正在运行 Bash/);
});

test("opening an ordinary external transcript clears the worker plan and shows messages", () => {
  const el = threadRenderer("x-thread");
  el.panel.open = true;
  el.openCached(el, "x:external", [user, answer], [{ text: "Hidden", status: "in_progress" }]);
  assert.equal(el.panel.hidden, true);
  assert.equal(el.panel.open, false);
  assert.match(el.innerHTML, /msg assistant.*Done/);
});

test("first running tool keeps its explanation and restores the cached tail on redraw", () => {
  const el = threadRenderer("thread", true);
  el._workerStatus = "working";
  el._workerLive = { status: "working", tail: "live command output" };
  const tail = { hidden: true, textContent: "" };
  el.querySelector = (selector) => selector === ".worker-turn-live"
    ? { querySelector: (child) => child === "[data-turn-tail]" ? tail : null }
    : null;
  el.draw([user, { kind: "assistant", text: "Checking the file." }, { kind: "tool", name: "Read" }], el);
  assert.match(el.innerHTML, /worker-turn-active.*Checking the file\./s);
  assert.doesNotMatch(el.innerHTML, /<details class="turn worker-turn"/);
  assert.equal(tail.textContent, "live command output");
  assert.equal(tail.hidden, false);
});

test("a completed turn renders one closed process row and preserves a manually opened row", () => {
  const el = threadRenderer("thread", true);
  const messages = [user, { kind: "assistant", text: "Checking." }, edit("src/a.js", 1, 2),
    edit("src/b.js", 1, 1), { kind: "assistant", text: "Running tests." }, answer];
  el.draw(messages, el);
  assert.equal(el._blocks.length, 4);
  assert.match(el._blocks[1], /^<details class="turn worker-turn" data-i="turn5" ><summary>.*2 个步骤.*<\/summary>/);
  assert.match(el._blocks[1], /Checking\..*工具 Diff.*Running tests\./s);
  assert.match(el._blocks[2], /worker-turn-answer.*Done/);
  assert.match(el._blocks[3], /本轮改动.*2 个文件/s);
  el.openDetails = [{ dataset: { i: "turn5" } }];
  el.draw([{ kind: "assistant", text: "Earlier." }, ...messages], el);
  assert.match(el._blocks[2], /data-i="turn6" open/);
  el.openDetails = [];
  el.draw([{ kind: "assistant", text: "Earlier." }, ...messages], el);
  assert.doesNotMatch(el._blocks[2], /data-i="turn6" open/);
});

test("waiting keeps steps and the decision expanded while completed turns stay folded", () => {
  const el = threadRenderer("thread", true);
  el._workerStatus = "blocked";
  el.draw([user, edit("previous.js", 1, 1), answer, user, edit("current.js", 2, 1),
    { kind: "ask", name: "AskUserQuestion", text: "Proceed?", options: ["Yes"], turn_done: true }], el);
  assert.equal(el._blocks.filter((block) => block.startsWith('<details class="turn worker-turn"')).length, 1);
  assert.match(el.innerHTML, /worker-turn-active.*current\.js.*ask-card open.*Proceed\?/s);
});

test("the plan panel reads the supplied snapshot even with no plan calls in the window", () => {
  const el = threadRenderer("x-thread");
  el._historyWorker = true;
  el._plan = [{ text: "Read logs", status: "completed" }, { text: "Check results", status: "in_progress" }];
  el.draw([user, answer], el);
  assert.equal(el.panel.hidden, false);
  assert.equal(el.panel.open, true);
  assert.match(el.panel.innerHTML, /1 \/ 2.*Read logs.*Check results/s);
  el.panel.open = false;
  el.draw([user, answer], el);
  assert.equal(el.panel.open, false);
  el._plan = [];
  el.draw([user, answer], el);
  assert.equal(el.panel.hidden, true);
  assert.equal(el.panel.innerHTML, "");
});

test("completed tool-only turns from older logs still get a fold and file receipt", () => {
  const el = threadRenderer("x-thread");
  el._historyWorker = true;
  el.draw([user, edit("old.js", 1, 1)], el);
  assert.match(el._blocks[1], /<details class="turn worker-turn"[^>]*><summary>.*1 个步骤/s);
  assert.match(el._blocks[2], /本轮改动.*old\.js/s);
});

test("opening cached worker history resets the panel even when two plans have identical content", () => {
  const el = threadRenderer("x-thread");
  el._historyWorker = true;
  const active = [{ text: "Verify", status: "in_progress" }];
  const done = [{ text: "Verify", status: "completed" }];
  el.openCached(el, "one", [user, answer], active);
  assert.equal(el.panel.open, true);
  el.panel.open = false;
  el.openCached(el, "two", [user, answer], active);
  assert.equal(el.panel.open, true);
  el.openCached(el, "three", [user, answer], done);
  assert.equal(el.panel.open, false);
});

test("ordinary managed panes and external sessions render turn file receipts and tool diff links while keeping legacy turn folds", () => {
  for (const id of ["thread", "x-thread"]) {
    const bound = [];
    const el = { id, children: [], _historyWorker: false, querySelector: () => null, openDetails: [], panel: {} };
    el.fold = true;
    const forms = {
      "#composer": { hidden: false, saved: 0, _saveDraft() { this.saved++; } },
      "#input": { value: "", disabled: false, focused: false, focus() { this.focused = true; } },
      "#x-composer": { hidden: id === "x-thread", saved: 0, _saveDraft() { this.saved++; } },
      "#x-input": { value: "", disabled: false, focused: false, focus() { this.focused = true; } },
      "#super-composer": { hidden: true, saved: 0, _saveDraft() { this.saved++; } },
      "#super-input": { value: "", disabled: false, focused: false, focus() { this.focused = true; } },
    };
    const toasts = [];
    const shared = {
      $: (selector) => selector.endsWith("-plan") ? el.panel : (forms[selector] || { addEventListener() {} }),
      $$: () => el.openDetails,
      find: () => ({ name: "sample" }), workerAtPane: () => false, nearBottom: () => true, stick() {},
      selectionWithin: () => false, grow() {}, toast: (msg, tone, opts) => toasts.push({ msg, tone, opts }),
      gotoDuomu() {},
      userText: (text) => text, md: (text) => text, esc: (text) => window.duomuMarkdown.esc(text),
      prefs: { fold: () => el.fold }, took: () => "1s",
      nonMainShare: { virtualId, shareActHTML: () => "" },
    };
    const renderContext = vm.createContext({
      window: {
        duomuWorkerTurns: { ...turns, bind(target, msgs, receipts, opts) { bound.push({ target, msgs, receipts, opts }); } },
        duomuWorkerInstructions: window.duomuWorkerInstructions,
        duomuHighlight: { createHighlighter: () => ({}) },
        duomuIcons: window.duomuIcons,
      },
      duomuIcons: window.duomuIcons,
      duomuApp: { register(init) {
        const generator = init(shared);
        el.draw = shared.drawThread = generator.next().value.drawThread;
        generator.next();
      } },
    });
    vm.runInContext(readFileSync(new URL("../../web/app-pane-thread-render.js", import.meta.url), "utf8"), renderContext);
    el.draw([user, edit("src/a.js", 2, 1), edit("src/b.js", 3, 0), answer], el);
    assert.match(el.innerHTML, /class="turn"[^>]*>.*已工作 1s/s);
    assert.doesNotMatch(el.innerHTML, /class="turn worker-turn"/);
    assert.match(el.innerHTML, /worker-turn-tool-link.*工具 Diff/s);
    assert.match(el.innerHTML, /worker-turn-receipt.*本轮改动.*2 个文件.*\+5.*−1/s);
    assert.equal(bound.length, 1);
    bound[0].opts.onQuote({ path: "src/a.js", formatted: "> src/a.js:3\n> +new\n" });
    if (id === "thread") {
      assert.equal(forms["#input"].value, "> src/a.js:3\n> +new\n");
      assert.equal(forms["#input"].focused, true);
      assert.equal(forms["#composer"].saved, 1);
      assert.match(toasts[0].msg, /已引用 src\/a\.js 到输入框/);
    } else {
      // Read-only external session (#x-composer hidden) carries quote into main composer.
      assert.equal(forms["#super-input"].value, "> src/a.js:3\n> +new\n");
      assert.equal(forms["#super-composer"].saved, 1);
      assert.match(toasts[0].msg, /已引用 src\/a\.js 到主会话输入框/);
      assert.equal(typeof toasts[0].opts?.action?.onClick, "function");
    }
  }
});
