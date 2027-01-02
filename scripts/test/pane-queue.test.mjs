import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const app = readAppSource();
function section(first, next) {
  const start = app.indexOf(first), end = app.indexOf(next, start + first.length);
  assert.ok(start >= 0 && end > start);
  return app.slice(start, end);
}

test("terminal queue shortcuts use the active agent's native keys", async () => {
  const handlers = {}, sent = [];
  const context = vm.createContext({
    current: "w1:p1", kind: "claude", mode: "screen",
    find: () => ({ kind: context.kind }),
    curMode: () => context.mode, screenWheel: false,
    paneURL: (_, type) => type,
    $: () => ({ addEventListener(type, fn) { handlers[type] = fn; } }),
    postPane: (_id, type, body) => sent.push([type, ...body.keys]),
    paneExpect: () => undefined,
    toast: message => assert.fail(message),
  });
  vm.runInContext(
    section("  const SEQ = {", "  function bindComposerLinkPreview") +
    section("  function handleQueueShortcut", "  function ensureTerm") +
    "this.flush = () => sendChain;", context,
  );
  const ctrlEnter = { key: "Enter", ctrlKey: true };
  const optionM = { key: "µ", code: "KeyM", altKey: true };
  for (const [kind, mode, input, expected] of [
    ["claude", "screen", ctrlEnter, ["ctrl+x", "ctrl+s"]],
    ["agy", "screen", ctrlEnter, ["alt+m"]],
    ["agy", "screen", optionM, ["alt+m"]],
    ["antigravity", "screen", { key: "m", altKey: true }, ["alt+m"]],
    ["agy", "screen", { key: "Enter" }],
    ["agy", "screen", { ...optionM, ctrlKey: true }],
    ["agy", "screen", { ...optionM, isComposing: true }],
    ["agy", "screen", { ...optionM, type: "keyup" }],
    ["agy", "chat", optionM],
    ["claude", "screen", optionM],
    ["codex", "screen", ctrlEnter],
    ["", "screen", ctrlEnter],
  ]) {
    context.kind = kind;
    context.mode = mode;
    let prevented = false;
    const pass = context.handleQueueShortcut({
      type: "keydown", ...input, preventDefault() { prevented = true; },
    });
    await context.flush();
    assert.equal(prevented, Boolean(expected), JSON.stringify([kind, mode, input]));
    assert.equal(pass, !expected);
    assert.deepEqual(sent.splice(0), expected ? [["keys", ...expected]] : []);
  }
  context.kind = "agy";
  handlers.click({ target: { closest: () => ({ hasAttribute: name => name === "data-queue-send" }) } });
  await context.flush();
  assert.deepEqual(sent, [["keys", "alt+m"]]);
});

test("one queued preview suppresses one local sending bubble", () => {
  const sendingByKey = new Map(), key = "p:w1:p1";
  const normMsg = text => text.replace(/\s+/g, " ").trim();
  const context = vm.createContext({
    sendingByKey, current: "w1:p1", kind: "agy", normMsg,
    find: () => ({ kind: context.kind }), isAgyKind: k => k === "agy",
    SENDING_STALE_MS: 20000,
    userCount: (msgs, text) => msgs.filter(m => m.kind === "user" && normMsg(m.text) === text).length,
  });
  vm.runInContext(section("  function withSending(", "  const earlierCursor"), context);
  const visible = (pending, queue, msgs = []) => {
    sendingByKey.set(key, pending.map(text => ({ text, base: 0, sent: Date.now() })));
    return Array.from(context.withSending(key, msgs, queue), m => m.text);
  };
  assert.deepEqual(visible(["first\n long message"], ["first ..."]), []);
  assert.deepEqual(visible(["first long message", "first next message"], ["first…"]), ["first next message"]);
  assert.deepEqual(visible(["first long message", "first…"], ["first…"]), ["first long message"]);
  assert.deepEqual(visible(["first long message"], ["..."]), ["first long message"]);
  assert.deepEqual(visible(["different"], ["first…"]), ["different"]);
  assert.deepEqual(visible(["same", "same"], ["same"]), ["same"]);
  assert.deepEqual(visible(["first long message"], [], [{ kind: "user", text: "first long message" }]), ["first long message"]);
  context.kind = "claude";
  assert.deepEqual(visible(["first long message"], ["first…"]), ["first long message"]);
  context.kind = "codex";
  assert.deepEqual(visible(["first long message"], ["first…"]), []);
  assert.deepEqual(visible(["第一行内容\n第二行内容\n第三行内容\n第四行内容\n第五行内容"], ["第一行内容\n第二行内容\n第三行内容\n…"]), []);
  assert.deepEqual(visible(["这是一条很长的中文消息测试"], ["这是一条很长的\n中文消息测试"]), []);
  assert.deepEqual(visible(["这是一条很长的中文消息测试"], ["这是一条很长的\n中文…"]), []);
  assert.deepEqual(visible(["different"], ["first…"]), ["different"]);
});

test("live queue renders existing message and receipt styles and clears on dequeue", () => {
  const box = { querySelector: () => null }, thread = { querySelector: () => null, classList: { toggle() {} } };
  const context = vm.createContext({
    $: sel => sel === "#live" ? box : thread, nearBottom: () => true,
    syncWorkerStep() {}, stick() {}, flashAsk() {},
    userText: text => text.replaceAll("<", "&lt;"),
    window: { duomuDeliveryReceipts: { status: state => '<div class="delivery-receipt">' + state + "</div>" } },
  });
  vm.runInContext(section("  let lastLive = null;", "  // Terminal dialogs"), context);
  context.drawLive({ status: "working", queued: ["<message>"] });
  assert.match(box.innerHTML, /class="msg user sending">&lt;message>/);
  assert.match(box.innerHTML, /class="delivery-receipt">queued/);
  assert.equal(box.hidden, false);
  context.drawLive({ status: "idle" });
  assert.equal(box.innerHTML, "");
  assert.equal(box.hidden, true);
});

test("terminal tail changes update the working row without replacing its DOM", () => {
  const tail = { textContent: "" }, meta = { textContent: "" };
  let rebuilds = 0;
  const box = {
    set innerHTML(_) { rebuilds++; },
    querySelector: (selector) => selector === ".live-working pre" ? tail : selector === ".live-working .meta" ? meta : null,
  };
  const thread = { querySelector: () => null, classList: { toggle() {} } };
  const context = vm.createContext({
    $: sel => sel === "#live" ? box : thread, nearBottom: () => true,
    syncWorkerStep() {}, stick() {}, flashAsk() {},
  });
  vm.runInContext(section("  let lastLive = null;", "  // Terminal dialogs"), context);
  context.drawLive({ status: "working", tail: "Read started", meta: "1s" });
  assert.equal(tail.textContent, "Read started");
  context.drawLive({ status: "working", tail: "", meta: "2s" });
  assert.equal(box.hidden, false);
  assert.equal(tail.textContent, "工作中");
  context.drawLive({ status: "working", tail: "Read finished", meta: "3s" });
  assert.equal(tail.textContent, "Read finished");
  assert.equal(meta.textContent, "3s");
  assert.equal(rebuilds, 1);
});
