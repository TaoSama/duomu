import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
const slice = (start, end, from = 0) => {
  const a = app.indexOf(start, from), b = app.indexOf(end, a);
  assert.ok(a >= 0 && b > a, `missing source section ${start}`);
  return app.slice(a, b);
};
const reminderLink = (overrides = {}) => ({ href: "#/inbox/larkx:g", channel: "larkx", id: "g", topic: "", draft: "e41", ...overrides });

function linkFixture(conv = { id: "larkx:g", ext: "larkx", kind: "group", send_as: "self" }, reminderOverrides = {}) {
  const calls = [], toasts = [], stored = new Map();
  const ctx = {
    window: {}, setTimeout, autoData: { inbox: { convs: [] } }, autoTab: "inbox", inboxChannel: "", inboxSubs: {}, inboxQuery: "",
    inboxMode: "reply", inboxInput: "", inboxDraft: null, inboxCur: "", inboxDetail: null, inboxTopicContext: "",
    store: { get: (key, fallback) => stored.has(key) ? stored.get(key) : fallback, set: (key, value) => stored.set(key, value) },
    inboxList: { present: (data) => data },
    githubInbox: { endLink() {}, prefillLink() {} },
    closeInboxConv() {},
    openInboxConv: async (id) => {
      await new Promise((resolve) => setTimeout(resolve, 0));
      ctx.inboxCur = id;
      ctx.inboxDetail = { conv };
    },
    inboxLark: { openLinkedTopic: async () => { ctx.inboxTopicContext = "topic-thread"; return true; } },
    drawAuto() {}, toast: (...args) => toasts.push(args),
    api: async (path, options) => {
      calls.push({ path, options });
      if (path.startsWith("/api/inbox/reminder")) return { href: ctx.activeTestLink.href, draft: "预填正文", watch_rule_id: "", watch_no_ai_footer: true, ...reminderOverrides };
      throw new Error("unexpected API " + path);
    },
  };
  vm.runInNewContext(readFileSync(new URL("../../web/ext-conv.js", import.meta.url), "utf8"), ctx);
  const code = "let inboxDraftSeq = 0;\n" + slice("  let activeInboxLink = null;", "  function updateWorkbenchInboxHeader") +
    "\nawait openInboxLink(activeTestLink);";
  return { ctx, calls, toasts, stored, run: (link) => vm.runInNewContext("(async () => {\n" + code + "\n})()", Object.assign(ctx, { activeTestLink: link })) };
}

test("reminder links open a parked AI draft without generating and preserve non-AI reply prefill", async () => {
  const ai = linkFixture();
  const link = reminderLink();
  await ai.run(link);
  assert.equal(ai.ctx.inboxMode, "ai");
  assert.equal(ai.ctx.inboxInput, "");
  assert.equal(ai.ctx.inboxDraft.text, "预填正文");
  assert.equal(ai.ctx.inboxDraft.source, "reminder");
  assert.equal(ai.ctx.inboxDraft.reminderId, "e41");
  assert.equal(ai.ctx.inboxDraft.footer, false);
  assert.equal(link.prefilled, true);
  assert.deepEqual(ai.calls.map((call) => call.path), ["/api/inbox/reminder?id=e41"]);

  await ai.run(link);
  assert.deepEqual(ai.toasts, [], "an unchanged reminder can be reopened in place");
  assert.equal(ai.ctx.inboxDraft.text, "预填正文");

  const bot = linkFixture({ id: "larkx:g", ext: "wechat", kind: "dm", owner: true, send_as: "bot" });
  await bot.run(reminderLink({ href: "#/inbox/wechat:g", channel: "wechat" }));
  assert.equal(bot.ctx.inboxMode, "reply");
  assert.equal(bot.ctx.inboxInput, "预填正文");
  assert.equal(bot.ctx.inboxDraft, null);
});

test("topic reminder prefill waits for its linked thread and used reminders are not fetched again", async () => {
  const topic = linkFixture();
  const link = reminderLink({ href: "#/inbox/larkx:g/root", topic: "root" });
  await topic.run(link);
  assert.equal(link.topicThread, "topic-thread");
  assert.equal(topic.ctx.inboxDraft.reminderId, "e41");
  assert.equal(topic.ctx.inboxDraft.text, "预填正文");

  const used = linkFixture();
  used.stored.set("usedInboxReminders", ["e41"]);
  await used.run(reminderLink());
  assert.deepEqual(used.calls, []);
  assert.equal(used.ctx.inboxDraft, null);
});

test("watch reminders preserve their configured default AI footer", async () => {
  for (const [overrides, expected] of [
    [{ watch_rule_id: "rule", watch_no_ai_footer: false }, true],
    [{ watch_rule_id: "rule", watch_no_ai_footer: true }, false],
    [{ watch_rule_id: "", watch_no_ai_footer: false }, false],
  ]) {
    const f = linkFixture(undefined, overrides);
    await f.run(reminderLink());
    assert.equal(f.ctx.inboxDraft.footer, expected);
  }
});

function draftFixture(result) {
  const calls = [], toasts = [];
  const ctx = {
    inboxCur: "larkx:g", inboxDraftSeq: 0, inboxDetail: { conv: { id: "larkx:g" } },
    inboxDraft: { conv: "larkx:g", text: "原始正文", loading: false, footer: false, source: "reminder", reminderId: "e41", via: "Duomu" },
    inboxAiFooter: true, inboxAiFooterManual: false,
    selectInboxFiles: () => ({ files: [] }), inboxFileBox: null, performance: { now: () => 100 },
    setInterval: () => 1, clearInterval() {}, autoData: {}, inboxOpen: () => true, drawAuto() {},
    toast: (...args) => toasts.push(args),
    api: async (path, options) => { calls.push({ path, body: options?.body }); return typeof result === "function" ? result() : result; },
  };
  const code = "let activeInboxLink = this.activeInboxLink || null;\n"
    + slice("  function clearEmptyInboxDraft(", "  function refreshInboxAfterBlur(")
    + slice("  async function generateInboxDraft(", "  // A chat's picture");
  return { ctx, calls, toasts, run: (tone) => vm.runInNewContext("(async () => {\n" + code + `\nawait generateInboxDraft("", ${JSON.stringify(tone)});\n})()`, ctx) };
}

test("regenerate drops current_draft but a failed request restores reminder text and identity", async () => {
  const f = draftFixture(() => { throw new Error("起草失败"); });
  await f.run("regenerate");
  assert.equal(f.calls[0].body.current_draft, "");
  assert.equal(f.calls[0].body.tone, "regenerate");
  assert.equal(f.ctx.inboxDraft.text, "原始正文");
  assert.equal(f.ctx.inboxDraft.source, "reminder");
  assert.equal(f.ctx.inboxDraft.reminderId, "e41");
  assert.equal(f.ctx.inboxDraft.loading, false);
  assert.deepEqual(f.toasts, [["起草失败", "attn"]]);
});

for (const tone of ["shorter", "regenerate"]) {
  test(`${tone} success keeps the originating reminder attached to the new draft`, async () => {
    const f = draftFixture({ status: "done", draft: "改写正文", via: "Duomu" });
    await f.run(tone);
    assert.equal(f.calls[0].body.current_draft, tone === "regenerate" ? "" : "原始正文");
    assert.equal(f.ctx.inboxDraft.text, "改写正文");
    assert.equal(f.ctx.inboxDraft.source, "reminder");
    assert.equal(f.ctx.inboxDraft.reminderId, "e41");
  });
}

function sendFixture({ confirmDraft, mode, fails = false, reminder = true }) {
  const calls = [], marked = [], toasts = [];
  const text = confirmDraft ? "草稿正文" : "直接发送正文";
  const ctx = {
    inboxCur: "larkx:g", inboxDetail: { conv: { id: "larkx:g", ext: "larkx", label: "飞书" } }, inboxDetails: new Map(),
    inboxDraft: confirmDraft ? { conv: "larkx:g", text, footer: false, ...(reminder ? { source: "reminder", reminderId: "e41" } : {}) } : null,
    inboxInput: confirmDraft ? "" : text, inboxDraftSeq: 0, inboxTopicContext: "", inboxMode: mode, activeInboxLink: null,
    inboxAiFooter: true, inboxAiFooterManual: false,
    inboxEditorRevisions: { reply: 0, aiDraft: 0 },
    inboxLark: { sendOpts: () => ({}), sent() {} },
    $: (selector) => selector.includes(confirmDraft ? "draft-text" : "conv-input") ? { value: text } : { checked: false },
    selectInboxFiles: () => ({ files: [] }), inboxFileBox: null, inboxReferenceOnly: () => true,
    busy() {}, toast: (...args) => toasts.push(args), markInboxReminderUsed: (id) => marked.push(id),
    reminderClaim: async (id) => ({ reminder_entry_id: id, draft_text_rev: 0 }),
    api: async (path, options) => { calls.push({ path, body: options.body }); if (fails) throw new Error("发送失败"); return { state: "sent" }; },
    loadConv() {}, fetchAuto() {}, inboxOpen: () => false, drawAuto() {}, advanceAfterInboxAction() {},
  };
  return { ctx, calls, marked, toasts, text };
}

async function runSend(f) {
  const button = { hasAttribute: () => false, innerHTML: "发送", disabled: false, closest: () => null };
  f.ctx.testButton = button;
  await vm.runInNewContext("(async () => {\n" + slice("  const inboxReplies = new Set();", "  const inboxCardActions = new Set();") + `\nawait sendInboxReply(testButton, ${f.ctx.inboxDraft ? "true" : "false"});\n})()`, f.ctx);
  return button;
}

test("sending a reminder draft marks it used, clears both buffers, and returns to an empty reply", async () => {
  const f = sendFixture({ confirmDraft: true, mode: "ai" });
  await runSend(f);
  assert.equal(f.calls[0].body.reminder_entry_id, "e41");
  assert.deepEqual(f.marked, ["e41"]);
  assert.equal(f.ctx.inboxDraft, null);
  assert.equal(f.ctx.inboxInput, "");
  assert.equal(f.ctx.inboxMode, "reply");
});

test("AI input direct send clears its shared input without generating", async () => {
  const f = sendFixture({ confirmDraft: false, mode: "ai" });
  await runSend(f);
  assert.equal(f.calls[0].path, "/api/inbox/reply");
  assert.equal(f.calls[0].body.ai_footer, false);
  assert.equal(f.ctx.inboxInput, "");
});

test("a send says it was seen unless a file shows only its name", async () => {
  const picture = { path: "/tmp/a.png", name: "a.png", thumb: "blob:a" }, paper = { path: "/tmp/b.pdf", name: "b.pdf" };
  for (const [files, seen] of [[[], true], [[picture], true], [[picture, paper], false]]) {
    const f = sendFixture({ confirmDraft: false });
    f.ctx.selectInboxFiles = () => ({ files });
    f.ctx.inboxFileBox = { ready: async () => {}, release: () => {} };
    await runSend(f);
    assert.equal(f.calls[0].body.seen, seen);
  }
});

test("AI direct send button respects the AI footer checkbox state", async () => {
  for (const checked of [true, false]) {
    const f = sendFixture({ confirmDraft: false, mode: "ai" });
    f.ctx.$ = (selector) => selector.includes("conv-input") ? { value: f.text } : { checked };
    f.ctx.testButton = {
      hasAttribute: (name) => name === "data-conv-ai-direct",
      innerHTML: "直接发送", disabled: false, closest: () => null,
    };
    await vm.runInNewContext("(async () => {\n" + slice("  const inboxReplies = new Set();", "  const inboxCardActions = new Set();") + "\nawait sendInboxReply(testButton, false);\n})()", f.ctx);
    assert.equal(f.calls[0].body.ai_footer, checked);
  }
});

test("generateInboxDraft inherits inboxAiFooter when starting without a prior draft", async () => {
  for (const [inboxAiFooter, want] of [[false, false], [true, true]]) {
    const f = draftFixture({ status: "done", draft: "新草稿", via: "Duomu" });
    f.ctx.inboxDraft = null;
    f.ctx.inboxAiFooter = inboxAiFooter;
    await f.run("");
    assert.equal(f.ctx.inboxDraft.footer, want);
  }
});

test("generateInboxDraft reads footer toggle after delayed attachment upload resolves", async () => {
  let finishUpload;
  const f = draftFixture({ status: "done", draft: "附件草稿", via: "Duomu" });
  f.ctx.inboxDraft = null;
  f.ctx.inboxAiFooter = true;
  f.ctx.inboxAiFooterManual = false;
  f.ctx.selectInboxFiles = () => ({ files: [{ path: "/tmp/a.png" }] });
  f.ctx.inboxFileBox = { ready: () => new Promise((resolve) => { finishUpload = resolve; }) };
  const pending = f.run("");
  await new Promise((resolve) => setTimeout(resolve, 0));
  // User unchecks the AI footer checkbox while the attachment upload is still pending.
  f.ctx.inboxAiFooter = false;
  f.ctx.inboxAiFooterManual = true;
  finishUpload();
  await pending;
  assert.equal(f.ctx.inboxDraft.footer, false);
  assert.equal(f.ctx.inboxDraft.footerManual, true);
});

test("watch reminder keeps rule default on draft without poisoning conversation AI footer across send, discard, and clear", async () => {
  // 1. Opening a disabled-footer watch reminder sets draft footer=false without poisoning conversation inboxAiFooter.
  const linkCtx = linkFixture(undefined, { watch_rule_id: "w1", watch_no_ai_footer: true });
  const link = reminderLink();
  await linkCtx.run(link);
  assert.equal(linkCtx.ctx.inboxDraft.footer, false);
  assert.equal(linkCtx.ctx.inboxDraft.footerManual, false);
  assert.equal(linkCtx.ctx.inboxAiFooter, true);
  assert.equal(linkCtx.ctx.inboxAiFooterManual, false);

  // 2. Confirming an untouched reminder draft omits ai_footer, clears prefilled link, and resets AI footer to default true.
  const untouchedConfirm = sendFixture({ confirmDraft: true, mode: "ai", reminder: true });
  untouchedConfirm.ctx.activeInboxLink = { ...link, prefilled: true };
  untouchedConfirm.ctx.inboxDraft.footerManual = false;
  untouchedConfirm.ctx.inboxAiFooter = false;
  untouchedConfirm.ctx.inboxAiFooterManual = false;
  await runSend(untouchedConfirm);
  assert.equal(untouchedConfirm.calls[0].body.reminder_entry_id, "e41");
  assert.equal(Object.hasOwn(untouchedConfirm.calls[0].body, "ai_footer"), false);
  assert.equal(untouchedConfirm.ctx.activeInboxLink.prefilled, false);
  assert.equal(untouchedConfirm.ctx.inboxAiFooter, true);
  assert.equal(untouchedConfirm.ctx.inboxAiFooterManual, false);

  // A subsequent AI direct send in the same conversation uses default ai_footer: true and no stale reminder_entry_id.
  untouchedConfirm.ctx.inboxMode = "ai";
  untouchedConfirm.ctx.inboxInput = "同会话下一条 AI 直发";
  untouchedConfirm.ctx.$ = (selector) => selector.includes("conv-input") ? { value: untouchedConfirm.ctx.inboxInput } : { checked: untouchedConfirm.ctx.inboxAiFooter };
  untouchedConfirm.ctx.testButton = {
    hasAttribute: (name) => name === "data-conv-ai-direct",
    innerHTML: "直接发送", disabled: false, closest: () => null,
  };
  await vm.runInNewContext("(async () => {\n" + slice("  const inboxReplies = new Set();", "  const inboxCardActions = new Set();") + "\nawait sendInboxReply(testButton, false);\n})()", untouchedConfirm.ctx);
  assert.equal(Object.hasOwn(untouchedConfirm.calls[1].body, "reminder_entry_id"), false);
  assert.equal(untouchedConfirm.calls[1].body.ai_footer, true);

  // 3. Manually toggling the checkbox on a reminder draft sends explicit ai_footer and resets afterward.
  const manualConfirm = sendFixture({ confirmDraft: true, mode: "ai", reminder: true });
  manualConfirm.ctx.activeInboxLink = { ...link, prefilled: true };
  manualConfirm.ctx.inboxDraft.footer = true;
  manualConfirm.ctx.inboxDraft.footerManual = true;
  manualConfirm.ctx.$ = (selector) => selector.includes("draft-text") ? { value: manualConfirm.text } : { checked: true };
  await runSend(manualConfirm);
  assert.equal(manualConfirm.calls[0].body.reminder_entry_id, "e41");
  assert.equal(manualConfirm.calls[0].body.ai_footer, true);
  assert.equal(manualConfirm.ctx.activeInboxLink.prefilled, false);
  assert.equal(manualConfirm.ctx.inboxAiFooter, true);
  assert.equal(manualConfirm.ctx.inboxAiFooterManual, false);

  // 4. Discarding (data-conv-draft-cancel) a reminder draft resets AI footer to default true and detaches the prefilled link.
  const cancelCode = slice('    if (b.hasAttribute("data-conv-draft-cancel")) {', '    if (b.hasAttribute("data-conv-draft-send")');
  const cancelCtx = {
    inboxCur: "larkx:g",
    inboxDraftSeq: 0,
    inboxDraft: { conv: "larkx:g", text: "预填正文", footer: false, footerManual: false, source: "reminder", reminderId: "e41" },
    inboxAiFooter: false,
    inboxAiFooterManual: false,
    activeInboxLink: { ...link, prefilled: true },
    autoData: { inbox: {} },
    drawAuto() {},
    b: { hasAttribute: (name) => name === "data-conv-draft-cancel" },
  };
  vm.runInNewContext("(() => {\n" + cancelCode + "\n})()", cancelCtx);
  assert.equal(cancelCtx.inboxDraft, null);
  assert.equal(cancelCtx.inboxAiFooter, true);
  assert.equal(cancelCtx.inboxAiFooterManual, false);
  assert.equal(cancelCtx.activeInboxLink.prefilled, false);

  // 5. Canceling a normal (non-reminder) AI draft preserves the user's manual toggle for this turn.
  const normalCancelCtx = {
    inboxCur: "larkx:g",
    inboxDraftSeq: 0,
    inboxDraft: { conv: "larkx:g", text: "普通 AI 草稿", footer: false, footerManual: true },
    inboxAiFooter: false,
    inboxAiFooterManual: true,
    activeInboxLink: null,
    autoData: { inbox: {} },
    drawAuto() {},
    b: { hasAttribute: (name) => name === "data-conv-draft-cancel" },
  };
  vm.runInNewContext("(() => {\n" + cancelCode + "\n})()", normalCancelCtx);
  assert.equal(normalCancelCtx.inboxDraft, null);
  assert.equal(normalCancelCtx.inboxAiFooter, false);
  assert.equal(normalCancelCtx.inboxAiFooterManual, true);

  // 6. Toggling the checkbox on a reminder draft updates only the draft, not conversation inboxAiFooter.
  const footerChangeCode = slice('    if (e.target.matches("[data-conv-draft-footer]")) {', '    const cfgChanged = e.target.closest("[data-ext-config]");');
  const toggleCtx = {
    inboxAiFooter: true,
    inboxAiFooterManual: false,
    inboxDraft: { conv: "larkx:g", text: "预填正文", footer: false, footerManual: false, source: "reminder", reminderId: "e41" },
    e: {
      target: {
        checked: false,
        matches: (sel) => sel === "[data-conv-draft-footer]",
        closest: () => null,
      },
    },
  };
  vm.runInNewContext("(() => {\n" + footerChangeCode + "\n})()", toggleCtx);
  assert.equal(toggleCtx.inboxDraft.footer, false);
  assert.equal(toggleCtx.inboxDraft.footerManual, true);
  assert.equal(toggleCtx.inboxAiFooter, true);
  assert.equal(toggleCtx.inboxAiFooterManual, false);

  // 7. Clearing a reminder draft's text to empty and blurring resets AI footer and detaches prefilled link.
  const blurCode = slice("  function clearEmptyInboxDraft(", '  $("#auto-body").addEventListener("focusout", refreshInboxAfterBlur);');
  const blurCtx = {
    inboxCur: "larkx:g",
    inboxDraft: { conv: "larkx:g", text: "", loading: false, footer: false, footerManual: false, source: "reminder", reminderId: "e41" },
    inboxAiFooter: false,
    inboxAiFooterManual: false,
    activeInboxLink: { ...link, prefilled: true },
    autoData: { inbox: {} },
    inboxOpen: () => true,
    drawAuto() {},
    requestAnimationFrame: (fn) => fn(),
    event: { target: { closest: () => ({ contains: () => false }) }, relatedTarget: null },
  };
  vm.runInNewContext("let activeInboxLink = this.activeInboxLink;\n" + blurCode + "\nrefreshInboxAfterBlur(event);", blurCtx);
  assert.equal(blurCtx.inboxDraft, null);
  assert.equal(blurCtx.inboxAiFooter, true);
  assert.equal(blurCtx.inboxAiFooterManual, false);
  assert.equal(blurCtx.activeInboxLink.prefilled, false);
});

test("C27-08: clearing a no-AI-footer reminder draft then switching mode, topic, or regenerating keeps AI footer consistent", async () => {
  const link = reminderLink();
  const clearHelper = slice("  function clearEmptyInboxDraft(", "  function refreshInboxAfterBlur(");

  // 1. Mode switch inside .conv-dock (reply -> ai) without external blur clears empty reminder draft & prefilled link.
  const modeCode = slice("    if (b.dataset.convMode) {", "    if (b.dataset.convAiQuick) {");
  const modeCtx = {
    inboxCur: "larkx:g",
    inboxMode: "ai",
    inboxModePicked: false,
    inboxDraft: { conv: "larkx:g", text: "", loading: false, footer: false, footerManual: false, source: "reminder", reminderId: "e41" },
    inboxAiFooter: false,
    inboxAiFooterManual: false,
    activeInboxLink: { ...link, prefilled: true },
    autoData: { inbox: {} },
    drawAuto() {},
    narrow: () => true,
    $: () => null,
    b: { dataset: { convMode: "reply" } },
  };
  vm.runInNewContext("let activeInboxLink = this.activeInboxLink;\n" + clearHelper + "\n(() => {\n" + modeCode + "\n})();", modeCtx);
  assert.equal(modeCtx.inboxDraft, null);
  assert.equal(modeCtx.inboxAiFooter, true);
  assert.equal(modeCtx.inboxAiFooterManual, false);
  assert.equal(modeCtx.activeInboxLink.prefilled, false);

  // Subsequent AI direct send in the same conversation sends ai_footer: true with no stale reminder_entry_id.
  const directSend = sendFixture({ confirmDraft: false, mode: "ai" });
  directSend.ctx.activeInboxLink = modeCtx.activeInboxLink;
  directSend.ctx.inboxAiFooter = modeCtx.inboxAiFooter;
  directSend.ctx.inboxAiFooterManual = modeCtx.inboxAiFooterManual;
  directSend.ctx.$ = (selector) => selector.includes("conv-input") ? { value: directSend.text } : { checked: true };
  directSend.ctx.testButton = {
    hasAttribute: (name) => name === "data-conv-ai-direct",
    innerHTML: "直接发送", disabled: false, closest: () => null,
  };
  await vm.runInNewContext("(async () => {\n" + slice("  const inboxReplies = new Set();", "  const inboxCardActions = new Set();") + "\nawait sendInboxReply(testButton, false);\n})()", directSend.ctx);
  assert.equal(Object.hasOwn(directSend.calls[0].body, "reminder_entry_id"), false);
  assert.equal(directSend.calls[0].body.ai_footer, true);

  // 2. Switching topic before blur rAF runs clears empty reminder draft before snapshotting inboxTopicDrafts.
  const topicCode = slice("  function switchInboxTopic(", "  // 收件箱's channel");
  const topicCtx = {
    inboxCur: "larkx:g",
    inboxTopicContext: "",
    inboxInput: "",
    inboxDraft: { conv: "larkx:g", text: "", loading: false, footer: false, footerManual: false, source: "reminder", reminderId: "e41" },
    inboxAiFooter: false,
    inboxAiFooterManual: false,
    inboxDraftSeq: 0,
    inboxEditorRevision: 0,
    inboxEditorRevisions: { reply: 0, aiDraft: 0 },
    inboxTopicDrafts: new Map(),
    inboxJumpBack: null,
    activeInboxLink: { ...link, prefilled: true },
  };
  vm.runInNewContext(
    "let activeInboxLink = this.activeInboxLink;\n" + clearHelper + "\n" + topicCode + "\nswitchInboxTopic('t_other');\nswitchInboxTopic('');",
    topicCtx,
  );
  assert.equal(topicCtx.inboxDraft, null, "returning to original topic must not resurrect empty reminder draft");
  assert.equal(topicCtx.inboxAiFooter, true);
  assert.equal(topicCtx.inboxAiFooterManual, false);
  assert.equal(topicCtx.activeInboxLink.prefilled, false);

  // 3. Starting a fresh generateInboxDraft("", "") while an empty reminder draft lingers detaches reminder metadata & keeps footer=true.
  const gen = draftFixture({ status: "done", draft: "新生成回复", via: "Duomu" });
  gen.ctx.inboxDraft = { conv: "larkx:g", text: "", loading: false, footer: false, footerManual: false, source: "reminder", reminderId: "e41" };
  gen.ctx.inboxAiFooter = true;
  gen.ctx.inboxAiFooterManual = false;
  gen.ctx.activeInboxLink = { ...link, prefilled: true };
  await gen.run("");
  assert.equal(gen.ctx.activeInboxLink.prefilled, false);
  assert.equal(gen.ctx.inboxDraft.source, undefined, "fresh draft must not inherit cleared reminder source");
  assert.equal(gen.ctx.inboxDraft.reminderId, undefined, "fresh draft must not inherit cleared reminderId");
  assert.equal(gen.ctx.inboxDraft.footer, true, "fresh draft must honor checked AI footer default");
});

test("AI direct send locks the whole composer until the in-flight request settles", async () => {
  const f = sendFixture({ confirmDraft: false, mode: "ai" });
  let finish;
  f.ctx.api = () => new Promise((resolve) => { finish = () => resolve({ state: "sent" }); });
  const input = { disabled: false }, generate = { disabled: false }, quick = { disabled: false };
  const panel = { querySelectorAll: () => [input, generate, quick, button] };
  const button = {
    hasAttribute: (name) => name === "data-conv-ai-direct", innerHTML: "直接发送", disabled: false,
    closest: (selector) => selector === ".conv-dock" ? panel : null,
  };
  f.ctx.testButton = button;
  const pending = vm.runInNewContext("(async () => {\n" + slice("  const inboxReplies = new Set();", "  const inboxCardActions = new Set();") + "\nawait sendInboxReply(testButton, false);\n})()", f.ctx);
  assert.ok(input.disabled && generate.disabled && quick.disabled && button.disabled);
  finish();
  await pending;
  assert.ok(!input.disabled && !generate.disabled && !quick.disabled && !button.disabled);
});

test("failed sends preserve text and do not mark the reminder used", async () => {
  const f = sendFixture({ confirmDraft: true, mode: "ai", fails: true });
  await runSend(f);
  assert.equal(f.ctx.inboxDraft.text, f.text);
  assert.deepEqual(f.marked, []);
  assert.deepEqual(f.toasts, [["发送失败", "attn"]]);
});

test("ordinary AI drafts do not inherit reminder metadata", async () => {
  const f = sendFixture({ confirmDraft: true, mode: "ai", reminder: false });
  await runSend(f);
  assert.equal(Object.hasOwn(f.calls[0].body, "reminder_entry_id"), false);
  assert.deepEqual(f.marked, []);
});

test("draft projection carries the reminder source into the renderer", () => {
  const shared = {
    inboxCur: "larkx:g", inboxDraft: { conv: "larkx:g", text: "正文", source: "reminder" },
    inboxLark: { opts: () => ({}) }, workbenchInbox: () => false, sendShortcut: () => "", store: { get: () => null },
  };
  const module = vm.runInNewContext(readFileSync(new URL("../../web/app-inbox-message-position.js", import.meta.url), "utf8"), {
    duomuApp: { register: (fn) => fn(shared) },
  });
  const opts = module.next().value.inboxDetailOpts();
  assert.equal(opts.draft.source, "reminder");
});

test("files for Duomu from the inbox go to the Router's computer", () => {
  const ctx = {
    inboxMode: "collie", inboxCur: "c1", inboxTopicContext: "", inboxDetail: null,
    sup: { router: { machine: "router-box" } }, targetNow: () => ({ machine: "worker-box" }), hubOf: () => null,
  };
  const { selectInboxFiles } = vm.runInNewContext(`const inboxFileDrafts = new Map();
${slice("  function inboxReferenceOnly()", "  function selectInboxFiles()")}
${slice("  function selectInboxFiles()", "    return d;\n  }")}    return d;
  }
({ selectInboxFiles })`, ctx);
  assert.equal(selectInboxFiles().machine, "router-box");
  ctx.inboxMode = "reply";
  assert.equal(selectInboxFiles().machine, "");
});

test("direct reply captures read snapshot at click time before attachment upload finishes", async () => {
  const f = sendFixture({ confirmDraft: false, mode: "reply", reminder: false });
  const file = { path: "/uploads/a.png", name: "a.png", file: { type: "image/png" } };
  const fileDraft = { files: [file] };
  let visibleIds = ["111"];
  let finishUpload;
  f.ctx.inboxReferenceOnly = () => false;
  f.ctx.selectInboxFiles = () => fileDraft;
  f.ctx.inboxFileBox = {
    ready: () => new Promise((resolve) => {
      finishUpload = () => {
        // User switched tabs and a new message 112 arrived during upload.
        visibleIds = ["111", "112"];
        resolve();
      };
    }),
    release() {},
  };
  f.ctx.inboxReadSnapshot = () => ({ message: null, seenIds: [...visibleIds] });
  const pending = runSend(f);
  assert.ok(finishUpload, "upload should be awaiting");
  finishUpload();
  await pending;
  assert.deepEqual([...f.calls[0].body.read_seen_ids], ["111"]);
});
