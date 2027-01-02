import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const root = path.resolve(import.meta.dirname, "../..");

function createEnv(lang) {
  let stored = lang;
  const ctx = {
    console,
    Date,
    Intl,
    Math,
    Number,
    String,
    RegExp,
    Object,
    Array,
    Map,
    Set,
    JSON,
    localStorage: {
      getItem: () => stored,
      setItem: (_k, v) => { stored = v; },
    },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN" },
    document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} } },
    duomuIcons: { svg: (name) => `<svg data-ico="${name}"></svg>` },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.createContext(ctx);
  for (const rel of ["web/i18n.js", "web/i18n-core.js", "web/i18n-chat.js", "web/i18n-sessions.js", "web/i18n-server.js", "web/delivery-receipts.js"]) {
    vm.runInContext(fs.readFileSync(path.join(root, rel), "utf8"), ctx, { filename: rel });
  }
  return ctx;
}

const hasChinese = (s) => /[\u4e00-\u9fff]/.test(s);

test("Codex panel and resume errors localize in Chinese and English and follow language switch", () => {
  const ctx = createEnv("zh");
  const zhResume = "Codex 正在会话恢复列表，请先在终端里选择要恢复的会话";
  const zhPanel = "Codex 终端当前被面板挡住且未能自动关闭，请先在终端关闭后再发";
  const zhPanelNamed = "Codex 终端当前被 /diff 面板挡住且未能自动关闭，请先在终端关闭后再发";
  const zhManual = "Codex 终端正打开 /statusline 面板，未自动关闭，请先在终端关闭后再发";
  const zhDraft = "Codex 终端输入框里已有未发送的草稿，已保留草稿未发送，请先在终端处理";

  assert.equal(ctx.DuomuI18n.localizeServerText(zhResume), zhResume);
  assert.equal(ctx.DuomuI18n.localizeServerText(zhPanel), zhPanel);
  assert.equal(ctx.DuomuI18n.localizeServerText(zhPanelNamed), zhPanelNamed);
  assert.equal(ctx.DuomuI18n.localizeServerText(zhManual), zhManual);
  assert.equal(ctx.DuomuI18n.localizeServerText(zhDraft), zhDraft);

  ctx.DuomuI18n.setLang("en");
  const enResume = ctx.DuomuI18n.localizeServerText(zhResume);
  const enPanel = ctx.DuomuI18n.localizeServerText(zhPanel);
  const enPanelNamed = ctx.DuomuI18n.localizeServerText(zhPanelNamed);
  const enManual = ctx.DuomuI18n.localizeServerText(zhManual);
  const enDraft = ctx.DuomuI18n.localizeServerText(zhDraft);
  for (const out of [enResume, enPanel, enPanelNamed, enManual, enDraft]) {
    assert.equal(hasChinese(out), false, `leaked Chinese: ${out}`);
  }
  assert.match(enResume, /resume-session list/i);
  assert.match(enPanel, /panel.*closed/i);
  assert.match(enPanelNamed, /\/diff panel.*close it/i);
  assert.match(enManual, /\/statusline.*close it/i);
  assert.match(enDraft, /unsent draft/i);

  // Also strip raw HerdrError code prefixes from older nodes.
  assert.equal(ctx.DuomuI18n.localizeServerText("codex_resume_picker: " + zhResume), enResume);
  assert.equal(ctx.DuomuI18n.localizeServerText("codex_panel_open: " + zhPanel), enPanel);
  assert.equal(ctx.DuomuI18n.localizeServerText("codex_panel_open: " + zhPanelNamed), enPanelNamed);
  assert.equal(ctx.DuomuI18n.localizeServerText("codex_panel_manual: " + zhManual), enManual);
  assert.equal(ctx.DuomuI18n.localizeServerText("codex_draft_present: " + zhDraft), enDraft);

  // Event summary line from super_delivery / worker_send_summary.
  const evText = `没能把消息送进 worker-1 的终端（#t2）「run tests」：${zhResume}`;
  const evEn = ctx.DuomuI18n.localizeEventText(evText);
  assert.equal(hasChinese(evEn), false, `leaked Chinese in event: ${evEn}`);
  assert.match(evEn, /worker-1.*#t2.*resume-session list/i);

  // Delivery receipt line and detail modal switch cleanly zh <-> en.
  const entry = {
    id: "e1",
    role: "user",
    text: "hello",
    at: "2027-01-02T12:00:00Z",
    receipt: { state: "failed", reason: zhResume, retry: true, finished: "2027-01-02T12:00:01Z" },
  };
  const esc = (s) => String(s ?? "");
  const time = () => "12:00";

  const enLine = ctx.duomuDeliveryReceipts.line(entry, esc, time, "", false);
  assert.equal(hasChinese(enLine), false, `leaked Chinese in receipt line: ${enLine}`);
  assert.ok(enLine.includes(enResume));

  ctx.DuomuI18n.setLang("zh");
  const zhLine = ctx.duomuDeliveryReceipts.line(entry, esc, time, "", false);
  assert.ok(zhLine.includes(zhResume));
});

test("pane composer maps codex_resume_picker and codex_panel_open in both languages", async () => {
  const app = readAppSource();
  const first = '  bindComposer($("#composer")';
  const next = '  // ───────────────────────────── menus';
  const start = app.indexOf(first);
  const end = app.indexOf(next, start + first.length);
  assert.ok(start >= 0 && end > start);
  const slice = app.slice(start, end);

  const env = createEnv("zh");
  let nextErr = null;
  let send;
  vm.runInNewContext(slice, {
    $: (id) => id,
    current: "w1:p1",
    DuomuI18n: env.DuomuI18n,
    bindComposer: (_form, _input, cb) => { send = cb; },
    trackSend: async (_key, _draft, ready, post) => post(await ready),
    paneURL: (id, rest) => `/api/panes/${encodeURIComponent(id)}/${rest}`,
    find: () => undefined,
    paneExpect: () => undefined,
    paneChangedError: () => null,
    api: async () => { throw nextErr; },
  });

  nextErr = Object.assign(new Error("raw"), { code: "codex_resume_picker" });
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /会话恢复列表/);

  env.DuomuI18n.setLang("en");
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /resume-session list/i);

  nextErr = Object.assign(new Error("raw"), { code: "codex_panel_open" });
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /panel.*closed/i);

  nextErr = Object.assign(new Error("Codex 终端当前被 /diff 面板挡住且未能自动关闭，请先在终端关闭后再发"), { code: "codex_panel_open" });
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /\/diff panel/i);

  env.DuomuI18n.setLang("zh");
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /\/diff 面板挡住/);

  nextErr = Object.assign(new Error("raw"), { code: "codex_panel_open" });
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /面板挡住/);

  nextErr = Object.assign(new Error("Codex 终端正打开 /rename 面板，未自动关闭，请先在终端关闭后再发"), { code: "codex_panel_manual" });
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /\/rename.*面板/);

  env.DuomuI18n.setLang("en");
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /\/rename panel open/i);

  nextErr = Object.assign(new Error("raw"), { code: "codex_draft_present" });
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /unsent draft/i);

  env.DuomuI18n.setLang("zh");
  await assert.rejects(() => send("hi", Promise.resolve("hi")), /未发送的草稿/);
});
