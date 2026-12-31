import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import { test } from "node:test";

const root = new URL("../../", import.meta.url);
const read = (file) => readFileSync(new URL(file, root), "utf8");
function model(lang = "zh") {
  const window = lang === "en" ? { DuomuI18n: { isEn: () => true } } : {};
  runInNewContext(read("web/prompt-buttons-presets.js"), { window });
  runInNewContext(read("web/prompt-buttons.js"), { window });
  return window.duomuPromptButtons;
}

test("shortcut extension defaults on and defines fifteen synced presets without reply", () => {
  assert.equal(JSON.parse(read("extensions/prompt-buttons/duomu-extension.json")).defaults.enabled, true);
  const m = model();
  const icons = Object.values(m.presets).map(({ icon }) => icon);
  assert.equal(icons.length, 15);
  assert.equal(new Set(icons).size, 14);
  assert.equal(m.item("reply"), null);
  assert.equal(m.presets.continue.icon, "play");
  assert.equal(m.modeOf("continue"), "send");
  assert.equal(m.modeOf("summary"), "send");
  assert.equal(m.instruction("continue", "super"), "是的，继续");
  assert.equal(m.modeOf("edit"), "draft");
  assert.equal(m.instruction("edit", "super"), "只改这一段");
  assert.deepEqual(Array.from(m.fieldsOf("edit")), []);
  assert.deepEqual(
    Array.from(m.DEFAULT_PRESETS, (p) => p.rank),
    [10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120, 130, 140, 150],
  );
});

test("English mode has zero Chinese character leaks across all 15 built-in defaults and validation", () => {
  const m = model("en");
  const hanzi = /[\u4e00-\u9fff]/;
  for (const preset of m.DEFAULT_PRESETS) {
    assert.equal(hanzi.test(m.label(preset.id)), false, `label_en leaked hanzi for ${preset.id}: ${m.label(preset.id)}`);
    assert.equal(hanzi.test(m.displayPrompt(preset)), false, `displayPrompt leaked hanzi for ${preset.id}`);
    assert.equal(hanzi.test(m.instruction(preset.id, "super")), false, `instruction(super) leaked hanzi for ${preset.id}`);
    assert.equal(hanzi.test(m.instruction(preset.id, "pane")), false, `instruction(pane) leaked hanzi for ${preset.id}`);
    for (const f of m.fieldsOf(preset.id)) {
      assert.equal(hanzi.test(f.name), false, `field name leaked hanzi for ${preset.id}: ${f.name}`);
    }
  }
  assert.equal(m.instruction("continue", "super"), "Yes, continue");
  assert.equal(m.instruction("edit", "super"), "Edit only this passage");
  assert.equal(hanzi.test(m.validateButton({ label: "", prompt: "x", mode: "draft", mounts: { dock: "top" } })), false);
  assert.equal(hanzi.test(m.validateButton({ label: "x", prompt: "y", mode: "send", mounts: { dock: "none", selection: true } })), false);

  // Stale retired builtin "reply" from an older cache/config is ignored without breaking custom items.
  m.applyConfig({
    revision: 9,
    items: [
      ...m.DEFAULT_PRESETS,
      { id: "reply", builtin_id: "reply", enabled: true, label: "拟回复草稿", prompt: "legacy", icon: "message-square-reply", tone: "language", mode: "preview", mounts: { dock: "none", inbox: "ai" } },
      { id: "custom-1", builtin: false, enabled: true, rank: 1010, label: "My custom", prompt: "Keep custom", icon: "zap", tone: "analysis", mode: "draft", mounts: { dock: "top" } },
    ],
  });
  assert.equal(m.listItems().some((it) => it.id === "reply"), false);
  assert.equal(m.listItems().some((it) => it.id === "custom-1"), true);

  // Verify starter disabled-add button label copy in zh & en.
  const dict = {};
  runInNewContext(read("web/i18n-prompt-buttons.js"), { DuomuI18n: { add: (d) => Object.assign(dict, d) } });
  assert.deepEqual(Array.from(dict["pb.starterAddPaused"]), ["添加但不启用", "Add disabled"]);
  assert.deepEqual(Array.from(dict["pb.starterAddedPausedToast"]), ["已添加「{name}」（未启用）", "Added \"{name}\" (disabled)"]);
  assert.match(dict["pb.resetAllText"][0], /15/);
  assert.match(dict["pb.resetAllText"][1], /15/);

  // Verify all 13 Pro starter templates localize cleanly in English (label, prompt, and parameter fields).
  const starterEntries = Object.entries(m.STARTER_EN);
  assert.equal(starterEntries.length, 13);
  for (const [sid, st] of starterEntries) {
    const addedItem = {
      id: `pb_${sid}`,
      starter_id: sid,
      builtin: false,
      enabled: true,
      label: st.label_zh,
      label_en: st.label_en,
      prompt: st.prompt_zh,
      fields: [],
      mode: "draft",
      mounts: { dock: "top" },
    };
    const enLabel = m.displayLabel(addedItem);
    const enPrompt = m.displayPrompt(addedItem);
    assert.equal(hanzi.test(enLabel), false, `starter ${sid} label leaked hanzi: ${enLabel}`);
    assert.equal(hanzi.test(enPrompt), false, `starter ${sid} prompt leaked hanzi: ${enPrompt}`);
    for (const f of m.displayFields(addedItem)) {
      assert.equal(hanzi.test(f.name), false, `starter ${sid} field name leaked hanzi: ${f.name}`);
      for (const opt of f.options || []) {
        assert.equal(hanzi.test(opt), false, `starter ${sid} option leaked hanzi: ${opt}`);
      }
    }
  }

  // Verify split presets module stays <=500 lines and is wired into index.html & scripts/demo.sh.
  assert.ok(read("web/prompt-buttons-presets.js").split("\n").length <= 500);
  assert.ok(read("web/prompt-buttons.js").split("\n").length <= 500);
  const indexHtml = read("web/index.html");
  assert.ok(indexHtml.includes('<script src="/prompt-buttons-presets.js"></script>'));
  assert.ok(indexHtml.indexOf('/prompt-buttons-presets.js') < indexHtml.indexOf('/prompt-buttons.js'));
  assert.ok(read("scripts/demo.sh").includes("web/prompt-buttons-presets.js"));
});

test("error state is structured, scoped, and cleared by activity", () => {
  const { failed, externalError } = model();
  const error = { role: "event", tone: "error" };
  const recent = [{ role: "user", receipt: { state: "failed" } }];
  assert.equal(failed("super", { entries: recent }), true);
  assert.equal(failed("topic", { entries: [error] }), true);
  assert.equal(failed("topic", { router: { problem: "unreachable" }, entries: [] }), false);
  assert.equal(failed("super", { router: { problem: "unreachable", status: "working" }, entries: [error] }), false);
  assert.equal(failed("super", { entries: [error, { role: "collie", text: "讨论 error failed" }] }), false);
  assert.equal(failed("topic", { entries: [...recent, { role: "user", receipt: { state: "sending" } }] }), false);
  assert.equal(failed("pane", { status: "blocked" }), false);
  assert.equal(failed("pane", { status: "failed" }), true);
  assert.equal(externalError(false, "load-error", { retrying: true }), false);
  assert.equal(externalError(true, "load-error", { retrying: true }), true);
  assert.equal(externalError(false, "run-error"), true);
  assert.equal(externalError(true, "messages"), false);
  assert.equal(externalError(true, "send"), false);
});

test("comparison is available on messages and selection, never the composer", () => {
  const { composerActions, messageActions, selectionActions, instruction } = model();
  assert.equal(composerActions("super", true).includes("compare"), false);
  assert.equal(messageActions("Ordinary message").includes("start"), false);
  assert.equal(messageActions("Plan\n<!-- duomu:plan.ready -->").includes("start"), true);
  assert.equal(messageActions("Plan\n```text\n<!-- duomu:plan.ready -->\n```").includes("start"), false);
  assert.equal(messageActions("Plan").includes("compare"), true);
  assert.equal(selectionActions("file").includes("compare"), true);
  assert.match(instruction("summary", "super"), /`kpi` 代码块放四个数/);
  assert.match(instruction("summary", "topic"), /这个会话里我交代的事/);
  assert.match(instruction("compare"), /<details>/);
});

test("idle composers keep their default shortcut order", () => {
  const { composerActions } = model();
  assert.deepEqual(Array.from(composerActions("super", false)), ["continue", "plan", "summary"]);
  assert.deepEqual(Array.from(composerActions("topic", false)), ["continue", "summary"]);
  assert.deepEqual(Array.from(composerActions("pane", false)), ["continue", "summary", "diff"]);
  assert.deepEqual(Array.from(composerActions("ext", false)), ["continue", "summary"]);
});

test("restored v2 prompts, structured fields, outcome/aside errors, and dynamic config", () => {
  const m = model();
  assert.match(m.instruction("plain"), /保留并复用产品功能名/);
  assert.match(m.instruction("translate"), /保留原文/);
  assert.match(m.instruction("explain"), /保留并复用准确的产品功能名/);
  assert.match(m.instruction("code"), /Shell \/ Git \/ SQL/);
  assert.equal(m.item("reply"), null);
  assert.equal(m.modeOf("edit"), "draft");
  assert.equal(m.instruction("edit"), "只改这一段");
  assert.deepEqual(Array.from(m.fieldsOf("edit")), []);

  assert.equal(m.failed("pane", { status: "idle", outcome: "error" }), true);
  assert.equal(m.failed("pane", { status: "idle", outcome: "blocked" }), true);
  assert.equal(m.failed("pane", { status: "blocked", outcome: "error" }), false);
  assert.equal(m.failed("pane", { status: "blocked", outcome: "blocked" }), false);
  assert.equal(m.failed("pane", { status: "idle", msgs: [{ kind: "user", text: "hi" }, { kind: "tool", error: true }] }), true);
  assert.equal(m.failed("pane", { status: "idle", msgs: [{ kind: "tool", error: true }, { kind: "tool", error: false }] }), false);
  assert.equal(m.failed("aside", { error: true }), true);
  assert.equal(m.failed("aside", { error: false }), false);
  assert.deepEqual(Array.from(m.composerActions("aside", true)), ["debug"]);
  assert.deepEqual(Array.from(m.composerActions("aside", false)), []);

  // P1-7: main-only error button must NOT leak into aside or pane.
  const scopedErr = [...m.DEFAULT_PRESETS, {
    id: "main-only-err", builtin: false, enabled: true, rank: 45,
    label: "主会话排错", prompt: "只查主会话", icon: "bug", tone: "error", mode: "draft",
    when: "error", mounts: { dock: "top", session_scope: "main" },
  }];
  m.applyConfig({ revision: 1, items: scopedErr });
  assert.equal(m.composerActions("super", true).includes("main-only-err"), true);
  assert.equal(m.composerActions("aside", true).includes("main-only-err"), false);
  assert.equal(m.composerActions("pane", true).includes("main-only-err"), false);

  // P1-4: generic follow/match chain & stripAllMarkers.
  const chainItems = [...m.DEFAULT_PRESETS, {
    id: "step-1", builtin: false, enabled: true, rank: 100,
    label: "生成审计", prompt: "做一次审计", icon: "zap", tone: "analysis", mode: "draft",
    follow: "audit.done", mounts: { dock: "top" },
  }, {
    id: "step-2", builtin: false, enabled: true, rank: 105,
    label: "按审计整改", prompt: "开始整改", icon: "play", tone: "review", mode: "draft",
    when: "hook", match: "audit.done", mounts: { dock: "none", message: true },
  }];
  m.applyConfig({ revision: 2, items: chainItems });
  assert.match(m.instruction("step-1", "super"), /<!-- duomu:audit\.done -->/);
  assert.equal(m.messageActions("审计完成\n<!-- duomu:audit.done -->").includes("step-2"), true);
  assert.equal(m.stripAllMarkers("审计完成\n<!-- duomu:audit.done -->"), "审计完成");

  // P1-3: mount/mode/field validation.
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "draft", mounts: { dock: "none" } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "send", mounts: { dock: "none", selection: true } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "send", mounts: { dock: "none", inbox: "duomu" } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "y", mode: "preview", mounts: { dock: "top" } }), "");
  assert.equal(m.validateButton({ label: "x", prompt: "y", mode: "preview", input_source: "draft", mounts: { dock: "tools" } }), "");
  assert.notEqual(m.validateButton({ label: "x", prompt: "{{?语气}}", mode: "fill", mounts: { dock: "top" }, fields: [{ name: "语气", type: "select", options: ["A", "B"], default: "C" }] }), "");

  // P1-6: inbox direct-reply 0 buttons, AI draft has no retired reply chip by default, duomu draft override, extension-off restore.
  assert.deepEqual(Array.from(m.inboxActions("reply")), []);
  assert.equal(m.modeForSurface("tasks", "inbox"), "draft");
  assert.equal(m.modeForSurface("tasks", "selection"), "preview");
  assert.equal(m.inboxChips("ai", true).some((c) => c.promptId), false);
  assert.equal(m.inboxChips("ai", false).some((c) => c.promptId), false);
  assert.equal(m.inboxChips("duomu", true).some((c) => c.promptId === "tasks"), true);
  assert.equal(m.inboxChips("duomu", false).some((c) => c.promptId), false);
  assert.equal(m.inboxChips("duomu", false).some((c) => c.label === "提取待办"), true);

  // P1-2: multi-dock slots and show_label rendering.
  const items = m.DEFAULT_PRESETS.map((p) => (p.id === "plan" ? { ...p, enabled: false } : p));
  items.push({
    id: "custom-recap", builtin: false, enabled: true, rank: 15, show_label: true,
    label: "周报提炼", prompt: "整理周报", icon: "zap", tone: "analysis", mode: "draft",
    mounts: { dock: "top", session_scope: "main" },
  }, {
    id: "custom-tools", builtin: false, enabled: true, rank: 16,
    label: "工具栏草稿", prompt: "润色", icon: "pencil", tone: "language", mode: "preview", input_source: "draft",
    mounts: { dock: "tools" },
  });
  m.applyConfig({ revision: 3, items });
  assert.deepEqual(Array.from(m.composerActions("super", false)), ["continue", "custom-recap", "summary"]);
  assert.deepEqual(Array.from(m.composerActions("super", false, false, { dock: "tools" })), ["custom-tools"]);
  assert.match(m.buttons(["custom-recap"], "dock"), /class="has-label"/);

  const noTasks = items.map((p) => (p.id === "tasks" ? { ...p, enabled: false } : p));
  m.applyConfig({ revision: 4, items: noTasks });
  assert.equal(m.inboxChips("duomu", true).some((c) => c.promptId === "tasks"), false);
});

test("P1-8: prompt-buttons config requests stay on local hub even when prompt text contains remote hub tags", () => {
  const shared = {};
  const ctx = {
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        const exports = gen.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exports));
        gen.next();
      },
    },
    globalThis: {},
  };
  runInNewContext(read("web/app-hubs.js"), ctx);
  shared.hubs = [{ key: "remote1", name: "Remote", url: "http://remote.invalid", token: "tok" }];
  const body = { action: "save", item: { label: "引用远端", prompt: "排查 pane-9!remote1 的日志" } };
  // Without hub:false it would misroute to remote1 and strip !remote1.
  const pinned = shared.routeReq("/api/prompt-buttons", body, false);
  assert.equal(pinned.hub, null);
  assert.equal(pinned.url, "/api/prompt-buttons");
  assert.match(pinned.body, /pane-9!remote1/);
});

test("prompt-buttons Feishu preview renders AI footer toggle for self-send chats and hides for bot/no_footer", () => {
  const src = read("web/app-prompt-buttons.js");
  const start = src.indexOf("  function larkConvNoFooter(");
  const end = src.indexOf("  async function loadLarkPreviewTargets(");
  assert.ok(start >= 0 && end > start, "missing lark footer helpers");
  const footerCb = { checked: false, disabled: false };
  const footerWrap = { hidden: true, querySelector: (s) => s === "[data-pb-lark-footer]" ? footerCb : null };
  const sendBtn = { disabled: true };
  const ctx = {
    tx: (zh) => zh,
    larkPanel: { querySelector: (s) => s === "[data-pb-lark-footer-wrap]" ? footerWrap : null },
    footer: { querySelector: (s) => s === '[data-preview-action="lark-confirm"]' ? sendBtn : null },
    larkConvSupportsGif: () => true,
  };
  runInNewContext(src.slice(start, end) + "\nObject.assign(this, { larkConvNoFooter, syncLarkFooterRow, syncLarkSendButton });", ctx);

  const selfConv = { id: "larkx:dm1", ext: "larkx", send_as: "self", no_footer: false };
  const botConv = { id: "lark-bot:dm2", ext: "lark-bot", send_as: "bot", no_footer: false };
  const noFooterConv = { id: "larkx:dm3", ext: "larkx", send_as: "self", no_footer: true };
  assert.equal(ctx.larkConvNoFooter(selfConv), false);
  assert.equal(ctx.larkConvNoFooter(botConv), true);
  assert.equal(ctx.larkConvNoFooter(noFooterConv), true);

  const run = { larkConvs: [selfConv, botConv, noFooterConv], larkConvId: "", larkAiFooter: true, larkSending: false, larkUncertain: "" };
  ctx.syncLarkSendButton(run, "lark");
  assert.equal(footerWrap.hidden, false, "visible when at least one self-send chat exists");
  assert.equal(footerCb.checked, true);

  run.larkConvId = botConv.id;
  ctx.syncLarkSendButton(run, "lark");
  assert.equal(footerWrap.hidden, true, "hidden when bot recipient is selected");

  run.larkConvId = noFooterConv.id;
  ctx.syncLarkSendButton(run, "lark");
  assert.equal(footerWrap.hidden, true, "hidden when no_footer recipient is selected");

  run.larkConvId = selfConv.id;
  run.larkAiFooter = false;
  ctx.syncLarkSendButton(run, "lark");
  assert.equal(footerWrap.hidden, false);
  assert.equal(footerCb.checked, false);

  assert.match(src, /const includeFooter = !larkConvNoFooter\(conv\) && run\.larkAiFooter !== false;/);
  assert.match(src, /const payload = \{ id: conv\.id, text: run\.reply, ai_footer: includeFooter \};/);
});

test("a reordered summary button follows the page language, an edited one keeps the user's text", () => {
  for (const [lang, main, single] of [["zh", "prompt", "prompt_single"], ["en", "prompt_en", "prompt_single_en"]]) {
    const m = model(lang);
    const { prompt_en, prompt_single_en, ...stored } = m.DEFAULT_PRESETS.find((p) => p.id === "summary");
    const def = m.DEFAULT_PRESETS.find((p) => p.id === "summary");
    m.applyConfig({ revision: 1, items: [{ ...stored, rank: 5 }] });
    assert.ok(m.instruction("summary", "super").startsWith(def[main]));
    assert.match(m.instruction("summary", "super"), /<!-- duomu:brief\.ready -->/);
    assert.equal(m.instruction("summary", "pane"), def[single]);
    m.applyConfig({ revision: 2, items: [{ ...stored, prompt: "我的写法", prompt_single: "我的单会话写法" }] });
    assert.ok(m.instruction("summary", "super").startsWith("我的写法"));
    assert.equal(m.instruction("summary", "pane"), "我的单会话写法");
  }
});

test("displayFields preserves saved user parameter edits in English and across zh/en switches", () => {
  const win = { DuomuI18n: { isEn: () => true } };
  runInNewContext(read("web/prompt-buttons-presets.js"), { window: win });
  runInNewContext(read("web/prompt-buttons.js"), { window: win });
  const m = win.duomuPromptButtons;

  // 1. Built-in "plan": user sets custom default, converts field 0 to select, and unchecks optional on field 1
  //    (Go omitempty drops optional:false on wire).
  const planDef = m.DEFAULT_PRESETS.find((p) => p.id === "plan");
  m.applyConfig({
    revision: 11,
    items: [
      {
        ...planDef,
        fields: [
          { name: "目标", type: "select", options: ["Auth", "Billing"], default: "Billing", optional: true },
          { name: "范围或约束", type: "textarea", default: "No breaking changes" },
        ],
      },
      {
        id: "pb_multi_1",
        starter_id: "pro-multi-translate",
        builtin: false,
        enabled: true,
        rank: 1010,
        label: "多语种精翻",
        label_en: "Multi-language translate",
        icon: "globe",
        tone: "language",
        mode: "preview",
        mounts: { dock: "none", selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
        prompt: m.STARTER_EN["pro-multi-translate"].prompt_zh,
        fields: [
          { name: "目标语言", type: "select", options: ["英文", "简体中文", "日文", "韩文", "法文", "德文"], default: "日文" },
          { name: "风格", type: "select", options: ["自然专业", "简明口语", "正式书面"], default: "正式书面", optional: true },
        ],
      },
      {
        id: "pb_multi_custom",
        starter_id: "pro-multi-translate",
        builtin: false,
        enabled: true,
        rank: 1020,
        label: "多语种精翻",
        label_en: "Multi-language translate",
        icon: "globe",
        tone: "language",
        mode: "preview",
        mounts: { dock: "none", selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
        prompt: m.STARTER_EN["pro-multi-translate"].prompt_zh,
        fields: [
          { name: "目标语言", type: "select", options: ["English", "Spanish", "German"], default: "Spanish" },
          { name: "风格", type: "text", default: "Academic" },
        ],
      },
    ],
  });

  // In EN: localized field names + preserved user type/options/default/optional.
  const enPlanFields = JSON.parse(JSON.stringify(m.fieldsOf("plan")));
  assert.deepEqual(enPlanFields, [
    { name: "Goal", type: "select", options: ["Auth", "Billing"], default: "Billing", optional: true },
    { name: "Scope or constraints", type: "textarea", default: "No breaking changes", optional: false },
  ]);

  // Starter with default Chinese options + user-changed defaults/optional localizes options and maps selected defaults.
  const enMultiFields = JSON.parse(JSON.stringify(m.fieldsOf("pb_multi_1")));
  assert.deepEqual(enMultiFields, [
    { name: "Target language", type: "select", options: ["English", "Simplified Chinese", "Japanese", "Korean", "French", "German"], default: "Japanese", optional: false },
    { name: "Style", type: "select", options: ["Natural & professional", "Concise & conversational", "Formal written"], default: "Formal written", optional: true },
  ]);

  // Starter with customized options and changed field type keeps exact custom options/type/default while localizing names.
  const enMultiCustomFields = JSON.parse(JSON.stringify(m.fieldsOf("pb_multi_custom")));
  assert.deepEqual(enMultiCustomFields, [
    { name: "Target language", type: "select", options: ["English", "Spanish", "German"], default: "Spanish", optional: false },
    { name: "Style", type: "text", default: "Academic", optional: false },
  ]);

  // Switch to ZH: raw persisted fields remain intact with Chinese names.
  win.DuomuI18n.isEn = () => false;
  assert.deepEqual(Array.from(m.fieldsOf("plan"), (f) => [f.name, f.type, f.default, Boolean(f.optional)]), [
    ["目标", "select", "Billing", true],
    ["范围或约束", "textarea", "No breaking changes", false],
  ]);
  assert.equal(m.fieldsOf("pb_multi_1")[0].default, "日文");
  assert.equal(m.fieldsOf("pb_multi_1")[1].default, "正式书面");
  assert.equal(m.fieldsOf("pb_multi_1")[1].optional, true);
  assert.deepEqual(Array.from(m.fieldsOf("pb_multi_custom")[0].options), ["English", "Spanish", "German"]);
  assert.equal(m.fieldsOf("pb_multi_custom")[1].type, "text");
  assert.equal(m.fieldsOf("pb_multi_custom")[1].default, "Academic");

  // Switch back to EN: still preserved.
  win.DuomuI18n.isEn = () => true;
  assert.equal(m.fieldsOf("plan")[1].optional, false);
  assert.equal(m.fieldsOf("plan")[1].default, "No breaking changes");
  assert.equal(m.fieldsOf("pb_multi_1")[0].default, "Japanese");
});

test("prompt-buttons undo success toast evaluates copy in the active language after locale switch", async () => {
  const src = read("web/app-prompt-buttons.js");
  const startDock = src.indexOf("  const DOCK_ORDER =");
  const endDock = src.indexOf("  // Direct drag-and-drop re-docking");
  const startCtx = src.indexOf('  ctxMenu.addEventListener("click", async (event) => {');
  const endCtx = src.indexOf("  // ───────────────────────────── Monotonic revision config store");
  assert.ok(startDock >= 0 && endDock > startDock, "missing dock/undo helpers");
  assert.ok(startCtx >= 0 && endCtx > startCtx, "missing ctxMenu click handler");

  let isEn = false;
  const win = { DuomuI18n: { isEn: () => isEn } };
  runInNewContext(read("web/prompt-buttons-presets.js"), { window: win });
  runInNewContext(read("web/prompt-buttons.js"), { window: win });
  const m = win.duomuPromptButtons;
  m.applyConfig({
    revision: 1,
    items: m.DEFAULT_PRESETS.map((p) => (p.id === "plan" ? { ...p, mounts: { ...(p.mounts || {}), dock: "left" } } : p)),
  });

  const toasts = [];
  let ctxClick = null;
  let onPostHook = null;
  const ctx = {
    window: win,
    model: m,
    ctxTargetId: "plan",
    tx: (zh, en) => (isEn ? en : zh),
    esc: (s) => String(s ?? ""),
    location: { hash: "" },
    setTimeout,
    ctxMenu: {
      hidden: false,
      addEventListener(type, fn) {
        if (type === "click") ctxClick = fn;
      },
    },
    shared: {
      ico: () => "",
      toast(msg, tone = "", opts) {
        toasts.push({ msg, tone, opts });
      },
    },
    async postPromptButtons(payload) {
      if (onPostHook) await onPostHook(payload);
    },
  };
  runInNewContext(
    `${src.slice(startDock, endDock)}\n${src.slice(startCtx, endCtx)}\nObject.assign(this, { moveButtonDock, toastWithUndo });`,
    ctx,
  );

  // 1. Move dock in ZH, switch locale to EN before clicking Undo -> undo toast must be full EN.
  await ctx.moveButtonDock("plan", "right");
  assert.equal(toasts.at(-1).msg, "已将「拆方案」移到输入右侧");
  isEn = true;
  await toasts.at(-1).opts.action.onClick();
  assert.equal(toasts.at(-1).msg, 'Restored "Break down a plan" to Left of input');

  // 2. Pause button in EN, switch locale to ZH while undo request is in flight -> undo toast must be full ZH.
  ctx.ctxTargetId = "plan";
  await ctxClick({
    target: {
      closest(sel) {
        return sel === "[data-pb-ctx]" ? { dataset: { pbCtx: "pause" } } : null;
      },
    },
  });
  assert.equal(toasts.at(-1).msg, 'Paused "Break down a plan"');
  onPostHook = async (payload) => {
    if (payload.action === "toggle" && payload.enabled === true) isEn = false;
  };
  await toasts.at(-1).opts.action.onClick();
  assert.equal(toasts.at(-1).msg, "已恢复「拆方案」");
});

test("prompt-button context menu icons all resolve in web/icons.js and menu items align as flex rows", () => {
  const iconCtx = { window: {} };
  runInNewContext(read("web/icons.js"), iconCtx);
  const svg = iconCtx.window.duomuIcons.svg;
  const src = read("web/app-prompt-buttons.js");
  const start = src.indexOf("function openCtxMenu(");
  const end = src.indexOf("ctxMenu.hidden = false;", start);
  assert.ok(start >= 0 && end > start);
  const names = [...src.slice(start, end).matchAll(/shared\.ico\("([a-z0-9-]+)"\)/g)].map((m) => m[1]);
  assert.deepEqual(names, ["arrow-left-right", "pencil", "type", "pause"]);
  for (const name of names) {
    assert.match(svg(name), /^<svg\b[^>]*viewBox="0 0 24 24"/, `missing icon ${name} in web/icons.js`);
  }
  const css = read("web/app-prompt-buttons.css");
  assert.match(css, /\.prompt-btn-ctx-menu\s*\{[^}]*right:\s*auto;/);
  assert.match(css, /\.prompt-btn-ctx-menu \.menu-item\s*\{[^}]*display:\s*flex;[^}]*align-items:\s*center;/);
  assert.match(css, /@media \(pointer: coarse\)[\s\S]*?\.prompt-btn-ctx-menu \.menu-item\s*\{\s*min-height:\s*44px;\s*\}/);
});
