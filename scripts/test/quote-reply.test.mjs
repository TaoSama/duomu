import { test } from "node:test";
import assert from "node:assert/strict";
import { createHarness, makeEl } from "./quote-reply-harness.mjs";

test("long-pressing a Duomu or user message quotes directly into composer and focuses input", () => {
  const { doc, advance, supUI } = createHarness();
  const viewer = makeEl("", { classes: ["viewer"] });
  const superThread = makeEl("super-thread", { parent: viewer });
  const duomuMsg = makeEl("", { classes: ["msg", "assistant"], dataset: { id: "e1" }, text: "方案说明：先出样机再实现", parent: superThread });
  const userMsg = makeEl("", { classes: ["msg", "user"], dataset: { id: "e2" }, text: "好的，按这个来", parent: superThread });

  // Desktop mouse long-press on Duomu message
  doc.emit("pointerdown", { target: duomuMsg, pointerType: "mouse", button: 0, clientX: 120, clientY: 200 });
  advance(479);
  assert.equal(supUI.box.hidden, true);
  advance(1);
  assert.equal(supUI.box.hidden, false);
  assert.equal(supUI.who.textContent, "Duomu");
  assert.equal(supUI.text.textContent, "方案说明：先出样机再实现");
  assert.equal(supUI.input.focused, 1);
  assert.equal(supUI.draft.reply.entry, "e1");
  // No message highlight class is added
  assert.equal(duomuMsg.classList.contains("quote-picking"), false);

  // Trailing click after long-press is suppressed
  doc.emit("pointerup", { target: duomuMsg });
  const clickEv = doc.emit("click", { target: duomuMsg });
  assert.equal(clickEv.defaultPrevented, true);
  assert.equal(clickEv.stopped, true);

  // Cancel quote via × button
  supUI.cancel.emit("click");
  assert.equal(supUI.box.hidden, true);
  assert.equal(supUI.draft.reply, null);

  // Touch long-press on user's own message quotes with "你" and refocuses on touchend
  doc.emit("pointerdown", { target: userMsg, pointerType: "touch", clientX: 150, clientY: 320 });
  advance(480);
  assert.equal(supUI.box.hidden, false);
  assert.equal(supUI.who.textContent, "你");
  assert.equal(supUI.text.textContent, "好的，按这个来");
  assert.equal(supUI.input.focused, 2);
  const touchEndEv = doc.emit("touchend", { target: userMsg });
  assert.equal(touchEndEv.defaultPrevented, true);
  assert.equal(supUI.input.focused, 3);
});

test("main chat leaves touch text to native selection but still holds a clear gap", () => {
  const { doc, advance, supUI, setSelection, setTextHit, getSelectionCleared } = createHarness();
  const thread = makeEl("super-thread");
  const msg = makeEl("", { classes: ["msg", "user"], dataset: { id: "e2" }, parent: thread });
  const press = () => doc.emit("pointerdown", { target: msg, pointerType: "touch" });
  setTextHit(true);
  press();
  advance(480);
  assert.equal(supUI.draft.reply, null);
  setTextHit(false);
  press();
  setSelection("浏览器吸附选中的词");
  advance(480);
  assert.equal(supUI.draft.reply, null);
  assert.equal(getSelectionCleared(), 0);
  setSelection("");
  press();
  advance(480);
  assert.equal(supUI.draft.reply.entry, "e2");
});

test("long-pressing an agent session message quotes into pane composer, and read-only ext ignores it", () => {
  const { doc, advance, paneUI, extUI } = createHarness();
  const thread = makeEl("thread", { classes: ["thread"] });
  const agMsg = makeEl("", { classes: ["msg", "assistant"], text: "已完成测试修复", parent: thread });

  doc.emit("pointerdown", { target: agMsg, pointerType: "mouse", clientX: 80, clientY: 140 });
  advance(480);
  assert.equal(paneUI.box.hidden, false);
  assert.equal(paneUI.who.textContent, "Claude");
  assert.equal(paneUI.text.textContent, "已完成测试修复");
  assert.equal(paneUI.input.focused, 1);

  // Read-only external session (#x-composer hidden) does not trigger
  extUI.form.hidden = true;
  const xThread = makeEl("x-thread");
  const xMsg = makeEl("", { classes: ["msg", "assistant"], text: "只读会话内容", parent: xThread });
  doc.emit("pointerdown", { target: xMsg, pointerType: "touch", clientX: 80, clientY: 140 });
  advance(500);
  assert.equal(extUI.box.hidden, true);

  // Writable external session triggers
  extUI.form.hidden = false;
  doc.emit("pointerdown", { target: xMsg, pointerType: "touch", clientX: 80, clientY: 140 });
  advance(480);
  assert.equal(extUI.box.hidden, false);
  assert.equal(extUI.who.textContent, "Codex");
  assert.equal(extUI.input.focused, 1);
});

test("touch on body text yields to native selection on every surface; gaps still quote the row", () => {
  const h = createHarness();
  const { doc, advance, extUI, paneUI, supUI } = h;
  h.extUI.form.hidden = false;

  // Writable external: a touch landing on real text never starts the whole-row hold.
  const xThread = makeEl("x-thread");
  const xMsg = makeEl("", { classes: ["msg", "assistant"], text: "无障碍问题", parent: xThread });
  h.setTextHit(true);
  doc.emit("pointerdown", { target: xMsg, pointerType: "touch", clientX: 80, clientY: 140 });
  advance(480);
  assert.equal(extUI.box.hidden, true);
  assert.equal(extUI.input.focused, 0);

  // A touch in the gap (no text hit) keeps the whole-message long-press quote.
  h.setTextHit(false);
  doc.emit("pointerdown", { target: xMsg, pointerType: "touch", clientX: 80, clientY: 140 });
  advance(480);
  assert.equal(extUI.box.hidden, false);
  assert.equal(extUI.input.focused, 1);

  // Managed pane body text yields too, instead of filling the pane reply.
  const pThread = makeEl("thread", { classes: ["thread"] });
  const pMsg = makeEl("", { classes: ["msg", "assistant"], text: "跨页不重复", parent: pThread });
  h.setTextHit(true);
  doc.emit("pointerdown", { target: pMsg, pointerType: "touch", clientX: 80, clientY: 140 });
  advance(480);
  assert.equal(paneUI.box.hidden, true);
  assert.equal(paneUI.input.focused, 0);

  // Main chat body text keeps its existing yield-to-selection contract.
  const mThread = makeEl("super-thread");
  const mRow = makeEl("", { classes: ["say"], parent: mThread });
  const mMsg = makeEl("", { classes: ["msg", "assistant"], dataset: { id: "e1" }, parent: mRow });
  doc.emit("pointerdown", { target: mMsg, pointerType: "touch", clientX: 80, clientY: 140 });
  advance(480);
  assert.equal(supUI.draft.reply, null);
});

test("touch quote uses the full chat row and the point between controls", () => {
  const { doc, advance, supUI } = createHarness();
  const thread = makeEl("super-thread");
  const row = makeEl("", { classes: ["say"], parent: thread });
  const msg = makeEl("", { classes: ["msg", "assistant"], dataset: { id: "e1" }, parent: row });
  const avatar = makeEl("", { classes: ["avatar"], parent: row });
  const avatarImage = makeEl("", { tag: "IMG", parent: avatar });
  const thumbs = makeEl("", { classes: ["thumbs"], parent: msg });
  const thumb = makeEl("", { classes: ["thumb"], parent: thumbs });
  const image = makeEl("", { tag: "IMG", parent: msg });
  const opts = makeEl("", { classes: ["reply-opts"], parent: msg });
  const opt = makeEl("", { tag: "BUTTON", classes: ["reply-opt"], parent: opts });
  const mine = makeEl("", { classes: ["mine"], parent: thread });
  makeEl("", { classes: ["msg", "user"], dataset: { id: "e2" }, parent: mine });

  for (const { target, hitTarget, pointerType = "touch", entry } of [
    { target: row, pointerType: "mouse" },
    { target: row, entry: "e1" },
    { target: avatarImage, pointerType: "mouse" },
    { target: avatarImage, entry: "e1" },
    { target: thumb, hitTarget: thumbs, entry: "e1" },
    { target: image },
    { target: opt, hitTarget: opts, entry: "e1" },
    { target: opt },
    { target: mine, pointerType: "mouse" },
    { target: mine, entry: "e2" },
  ]) {
    doc.emit("pointerdown", { target, hitTarget, pointerType });
    advance(480);
    assert.equal(supUI.draft.reply?.entry, entry);
    supUI.cancel.emit("click");
  }
});

test("mobile tap toggles actions across both chat views and protects controls inside a message row", () => {
  const { doc, messages, setSelection, setNoHover, advance, supUI } = createHarness();
  const view = makeEl("v-duomu");
  const thread = makeEl("super-thread", { parent: view });
  const row = makeEl("", { classes: ["say"], parent: thread });
  const avatar = makeEl("", { classes: ["avatar"], parent: row });
  const avatarImage = makeEl("", { tag: "IMG", parent: avatar });
  const msg = makeEl("", { classes: ["msg"], dataset: { id: "e1" }, parent: row });
  const text = makeEl("", { tag: "P", parent: msg });
  const image = makeEl("", { tag: "IMG", parent: msg });
  const link = makeEl("", { tag: "A", parent: msg });
  const button = makeEl("", { tag: "BUTTON", parent: msg });
  const quote = makeEl("", { classes: ["re"], parent: msg });
  const thumb = makeEl("", { classes: ["thumb"], parent: msg });
  const opt = makeEl("", { tag: "BUTTON", classes: ["reply-opt"], parent: msg });
  const run = makeEl("run-view");
  const runThread = makeEl("run-thread", { parent: run });
  const mine = makeEl("", { classes: ["mine"], parent: runThread });
  const userMsg = makeEl("", { classes: ["msg", "user"], parent: mine });
  const actions = makeEl("", { classes: ["msg-acts"], parent: mine });
  const time = makeEl("", { classes: ["t"], parent: actions });
  messages.push(msg, userMsg);

  const tap = (target, hitTarget = target) => doc.emit("click", { target, hitTarget, detail: 1 });
  const shown = () => messages.filter((m) => m.classList.contains("show-time"));
  for (const target of [text, msg, row, avatarImage]) {
    tap(target);
    assert.deepEqual(shown(), [msg]);
    tap(target);
    assert.deepEqual(shown(), []);
  }
  tap(button, row);
  assert.deepEqual(shown(), []);
  tap(text);
  for (const target of [image, link, button, quote, thumb, opt]) {
    tap(target, row);
    assert.deepEqual(shown(), [msg]);
  }

  tap(mine);
  assert.deepEqual(shown(), [userMsg]);
  tap(time);
  assert.deepEqual(shown(), [userMsg]);
  const action = makeEl("", { tag: "BUTTON", parent: actions });
  doc.emit("click", { target: action, hitTarget: runThread, detail: 1, clientX: 0, clientY: 0 });
  assert.deepEqual(shown(), [userMsg]);
  setSelection("selected text");
  tap(mine);
  assert.deepEqual(shown(), [userMsg]);
  setSelection("");
  tap(runThread);
  assert.deepEqual(shown(), []);
  for (const tag of ["TEXTAREA", "BUTTON"]) {
    tap(text);
    assert.deepEqual(shown(), [msg]);
    const control = makeEl("", { tag, parent: view });
    assert.equal(tap(control).defaultPrevented, false);
    assert.deepEqual(shown(), [], `tap outside the message on ${tag} closes its actions`);
  }

  doc.emit("pointerdown", { target: row, pointerType: "touch" });
  advance(480);
  doc.emit("pointerup", { target: row });
  assert.equal(tap(row).stopped, true);
  assert.equal(supUI.draft.reply.entry, "e1");
  assert.deepEqual(shown(), []);

  setNoHover(false);
  tap(text);
  assert.deepEqual(shown(), []);
});

for (const [viewId, threadId, rowClass] of [
  ["v-duomu", "super-thread", "say"],
  ["run-view", "run-thread", "mine"],
]) {
  test(`opening actions in ${viewId} scrolls only when the controls are clipped`, () => {
    const { doc, messages, jump, getScrollMarks } = createHarness();
    const view = makeEl(viewId);
    const viewer = makeEl("", { classes: ["viewer"], parent: view });
    const thread = makeEl(threadId, { parent: viewer });
    const row = makeEl("", { classes: [rowClass], parent: thread });
    const msg = makeEl("", { classes: ["msg"], parent: row });
    const actions = makeEl("", { classes: ["msg-acts"], parent: rowClass === "say" ? msg : row });
    const button = makeEl("", { tag: "BUTTON", parent: actions });
    const time = makeEl("", { classes: ["t"], parent: actions });
    messages.push(msg);
    viewer.getBoundingClientRect = () => ({ top: 50, bottom: 600 });
    jump.getBoundingClientRect = () => ({ left: 150, right: 194, top: 550, bottom: 594, width: 44 });
    let top, bottom, timeRight;
    button.getBoundingClientRect = () => ({ top, bottom, left: 50, right: 76, width: 26, height: 26 });
    time.getBoundingClientRect = () => ({ top: top + 5, bottom: bottom - 5, left: 120, right: timeRight, width: timeRight - 120, height: 16 });
    const tap = () => doc.emit("click", { target: row, detail: 1 });

    for (const scenario of [
      { top: 610, bottom: 636, delta: 44 },
      { top: 574, bottom: 600, delta: 0 },
      { top: 40, bottom: 66, delta: -18 },
      { top: 574, bottom: 600, jump: true, timeRight: 148, delta: 0 },
      { top: 510, bottom: 536, jump: true, delta: 0 },
      { top: 565, bottom: 591, jump: true, delta: viewId === "v-duomu" ? 49 : 0 },
      { top: 610, bottom: 636, jump: true, delta: viewId === "v-duomu" ? 94 : 44 },
    ]) {
      ({ top, bottom, timeRight = 170 } = scenario);
      jump.hidden = !scenario.jump;
      viewer.scrollTop = 100;
      const marks = getScrollMarks();
      tap();
      assert.equal(viewer.scrollTop, 100 + scenario.delta);
      assert.equal(getScrollMarks(), marks + Number(scenario.delta !== 0));
      tap();
      assert.equal(viewer.scrollTop, 100 + scenario.delta);
      assert.equal(getScrollMarks(), marks + Number(scenario.delta !== 0));
    }
  });
}

test("conflict guards: drag selection, scroll, interactive elements, active selection, and inbox do not trigger", () => {
  const { doc, advance, supUI, setSelection } = createHarness();
  const viewer = makeEl("", { classes: ["viewer"] });
  const superThread = makeEl("super-thread", { parent: viewer });
  const msg = makeEl("", { classes: ["msg", "assistant"], dataset: { id: "e1" }, text: "正文消息", parent: superThread });
  const thumb = makeEl("", { classes: ["thumb"], parent: msg });
  const link = makeEl("", { tag: "A", parent: msg });
  const inbox = makeEl("inbox-detail");
  const inboxMsg = makeEl("", { classes: ["msg", "assistant"], text: "飞书消息", parent: inbox });

  // 1) Mouse drag > 6px cancels long-press (preserves text selection)
  doc.emit("pointerdown", { target: msg, pointerType: "mouse", clientX: 100, clientY: 100 });
  doc.emit("pointermove", { target: msg, pointerType: "mouse", clientX: 112, clientY: 100 });
  advance(500);
  assert.equal(supUI.box.hidden, true);

  // 2) Thread scroll > 8px cancels long-press; <= 8px jitter does not
  viewer.scrollTop = 100;
  doc.emit("pointerdown", { target: msg, pointerType: "touch", clientX: 100, clientY: 100 });
  viewer.scrollTop = 120;
  doc.emit("scroll", { target: viewer });
  advance(500);
  assert.equal(supUI.box.hidden, true);

  // 3) Interactive / media elements are ignored
  for (const target of [thumb, link, inboxMsg]) {
    doc.emit("pointerdown", { target, pointerType: "touch", clientX: 100, clientY: 100 });
    advance(500);
    assert.equal(supUI.box.hidden, true);
  }

  // 4) Pre-existing text selection prevents triggering
  setSelection("selected text");
  doc.emit("pointerdown", { target: msg, pointerType: "mouse", clientX: 100, clientY: 100 });
  advance(500);
  assert.equal(supUI.box.hidden, true);
  setSelection("");

  // 5) Existing hover .re-btn button still works alongside long-press
  const reBtn = makeEl("", { classes: ["re-btn"], dataset: { re: "e1" }, tag: "BUTTON", parent: msg });
  doc.emit("click", { target: reBtn });
  assert.equal(supUI.box.hidden, false);
  assert.equal(supUI.draft.reply.entry, "e1");
});

test("agent quote prefix formats cleanly and userText renders it as a quote block", () => {
  const { ctx } = createHarness();
  const { withQuotePrefix, userText } = ctx.exports;
  const longText = "第一行 **加粗** " + "字".repeat(200);
  const formatted = withQuotePrefix("按这个改动实现", { who: "Claude", text: longText });
  assert.match(formatted, /^> 引用 Claude：第一行 加粗 字+…\n\n按这个改动实现$/);

  const html = userText(formatted);
  assert.match(html, /^<div class="re"\s+title="[^"]+"><span class="re-who">Claude<\/span>第一行 加粗 /);
  assert.ok(html.endsWith("按这个改动实现"));
  assert.doesNotMatch(html, /&gt; 引用/);
});

test("mention echo is limited to the explicit main-chat scope", () => {
  const { ctx } = createHarness();
  const raw = "普通消息里的 @worker-a";
  assert.doesNotMatch(ctx.exports.userText(raw), /mention-echo/);
  assert.match(ctx.exports.userText(raw, false, true), /mention-echo/);
});

test("user messages link bare web URLs while retaining plain text and file links", () => {
  const { ctx } = createHarness();
  const url = "https://example.test/docs/a.md?x=1&amp;y=2";
  const html = ctx.exports.userText(`**见** (https://example.test/docs/a.md?x=1&y=2)。\n<b> /tmp/docs/a.md`);
  assert.equal(html, `**见** (<a class="url" href="${url}" target="_blank" rel="noopener noreferrer" title="${url}">${url}</a>)。\n&lt;b&gt; <a data-path="/tmp/docs/a.md">/tmp/docs/a.md</a>`);
});
