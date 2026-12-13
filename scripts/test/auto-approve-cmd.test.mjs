import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import vm from "node:vm";

const ROOT = join(import.meta.dirname, "../..");
const readWeb = (name) => readFileSync(join(ROOT, "web", name), "utf8");
const source = readAppSource();
const values = source.indexOf("  function workerAgentValues(");
const start = source.indexOf("  const showRouterArgs =");
const end = source.indexOf("  function bindAgentSettings(", start);

function renderSettings(settings = {}, lang = "zh") {
  let i18n = null;
  if (lang) {
    const ctx = { window: {}, document: { documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: { lang, langPref: lang } } }, navigator: { language: lang === "en" ? "en-US" : "zh-CN" }, localStorage: { getItem: (k) => (k === "collie.lang" ? JSON.stringify(lang) : null), setItem() {} } };
    ctx.globalThis = ctx;
    vm.runInNewContext(readWeb("i18n.js") + "\n" + readWeb("i18n-automation.js"), ctx);
    i18n = ctx.CollieI18n;
  }
  let mod;
  const ctx = {
    collieApp: { register: (fn) => { mod = fn; } },
    document: { addEventListener() {} },
    CollieI18n: i18n,
  };
  ctx.globalThis = ctx;
  vm.runInNewContext(readWeb("app-automation-settings.js"), ctx);
  const exports = mod({
    esc: String,
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    tilde: String,
    machineChoices: () => [],
    $: () => ({ addEventListener() {} }),
    EFFORT_LABEL: {},
    leaderSettingsHTML: () => "",
  });
  const { settingsHTML } = exports.next().value;
  exports.next();
  return settingsHTML({ settings, router_dir: "~/.collie/router" });
}

function bindFixture(initial = {}) {
  const saved = { router_kind: "claude", worker_kind: "claude", worker_cwd: "~", auto_approve_command: true, ...initial };
  const hint = { hidden: true, textContent: "" };
  const handlers = {}, actions = [{}, {}], calls = [], messages = [];
  const form = {
    querySelector: (sel) => sel === "#auto-cmd-hint" ? hint : null,
    querySelectorAll: () => actions,
    addEventListener: (ev, fn) => { handlers[ev] = fn; },
    reportValidity: () => true,
  };
  for (const [field, value] of Object.entries({
    ...saved, router_machine: "", router_alias: "", router_args: "", router_model: "", router_effort: "",
    worker_alias: "", worker_model: "", worker_effort: "", reply_chars: 200, stall_minutes: 20,
    rotate_pct: 60, dream_at: "04:00", notify_webhook: "", notify_level: "quiet", worker_title: "topic",
    auto_archive_hours: 24, auto_pick_seconds: 1800,
  })) form[field] = { value: String(value) };
  for (const field of ["notify_lark", "bypass", "auto_approve_command", "paused", "auto_archive", "quiet_chat", "notify_stash", "mobile_quickview"]) {
    form[field] = {
      checked: field === "bypass" ? !saved.ask_permissions : !!saved[field],
      addEventListener() {},
    };
  }
  actions[0].addEventListener = (ev, fn) => { handlers[ev] = fn; };

  vm.runInNewContext(
    source.slice(values, source.indexOf("  const routerMachineField", values)) +
    source.slice(start, end) + "bindSettings(form, saved);",
    {
      form, saved, bindAgentSettings() {}, renderAliasList: async () => {},
      invalidateSuperSettings() {}, renderTarget() {}, fetchAuto: async () => {},
      ask: async () => true,
      toast: (msg) => messages.push(msg),
      api: async (path, opts) => {
        if (path.endsWith("restart-with-handover")) { calls.push("restart"); return { handover: true }; }
        if (!opts) return { settings: { ...saved } };
        calls.push("save");
        Object.assign(saved, opts.body.settings);
        return { settings: { ...saved } };
      },
    },
  );
  return {
    form, saved, hint, calls, messages,
    labels: () => actions.map((b) => b.textContent),
    change: () => handlers.change(),
    submit: async () => {
      handlers.submit({ preventDefault() {} });
      await new Promise((resolve) => setImmediate(resolve));
    },
  };
}

test("auto-approve uses native checkbox rows in Other and defaults on for old snapshots", () => {
  const html = renderSettings({ ask_permissions: false }, "zh");
  assert.doesNotMatch(html, /sec-permissions|perm-card|perm-row|perm-note|pill-auto-cmd|sw-auto-cmd|sw-bypass/);
  assert.doesNotMatch(readWeb("app-automation-settings.js"), /syncPermCard|permState/);
  assert.doesNotMatch(readWeb("app-settings.css"), /perm-card|perm-row|perm-note/);

  const otherIdx = html.indexOf("其他</h4>");
  const card = html.slice(otherIdx, html.indexOf("</section>", otherIdx));
  const bypassIdx = card.indexOf('name="bypass"');
  const autoIdx = card.indexOf('name="auto_approve_command"');
  const quietIdx = card.indexOf('name="quiet_chat"');
  assert.ok(bypassIdx > 0 && autoIdx > bypassIdx && quietIdx > autoIdx, "checkbox order");
  assert.match(card, /<label class="check"><input type="checkbox" name="bypass" checked>/);
  assert.match(card, /<label class="check"><input type="checkbox" name="auto_approve_command" checked>/);
  assert.match(card, /自动同意权限申请（Yes and always allow）/);
  assert.match(card, /普通提问选择题和登录弹窗仍留给你确认/);
  assert.match(card, /id="auto-cmd-hint" hidden><\/small>/);
});

test("notify stash reuses the existing native checkbox rows and defaults off", () => {
  const html = renderSettings({ notify_stash: false }, "zh");
  const otherIdx = html.indexOf("其他</h4>");
  const card = html.slice(otherIdx, html.indexOf("</section>", otherIdx));
  const quietIdx = card.indexOf('name="quiet_chat"');
  const stashIdx = card.indexOf('name="notify_stash"');
  const pausedIdx = card.indexOf('name="paused"');
  assert.ok(quietIdx > 0 && stashIdx > quietIdx && pausedIdx > stashIdx, "native checkbox order");
  assert.match(card, /<label class="check"><input type="checkbox" name="notify_stash" > 后台通知暂存：/);
  assert.doesNotMatch(card, /notify-stash-switch|class="switch"/);
  assert.match(renderSettings({ notify_stash: true }, "zh"), /<input type="checkbox" name="notify_stash" checked>/);
});

test("explicitly disabled auto-approve renders unchecked with an inline hint", () => {
  const html = renderSettings({ ask_permissions: true, auto_approve_command: false }, "zh");
  assert.match(html, /<input type="checkbox" name="bypass"\s*>/);
  assert.match(html, /<input type="checkbox" name="auto_approve_command"\s*>/);
  assert.match(html, /id="auto-cmd-hint" > · 已关闭，命令与权限申请将停下来等你确认<\/small>/);
});

test("auto-approve saves without restart and shows off or paused hints", async () => {
  const f = bindFixture();
  assert.equal(f.hint.hidden, true);
  assert.deepEqual(f.labels(), ["重启 Collie", "保存"]);

  f.form.auto_approve_command.checked = false;
  f.change();
  assert.equal(f.hint.hidden, false);
  assert.match(f.hint.textContent, /已关闭/);
  assert.deepEqual(f.labels(), ["重启 Collie", "保存"]);

  await f.submit();
  assert.equal(f.saved.auto_approve_command, false);
  assert.deepEqual(f.calls, ["save"]);

  f.form.paused.checked = true;
  f.change();
  assert.match(f.hint.textContent, /已关闭/);
  f.form.auto_approve_command.checked = true;
  f.change();
  assert.match(f.hint.textContent, /暂停投递/);

  f.form.paused.checked = false;
  f.change();
  assert.equal(f.hint.hidden, true);
  f.form.bypass.checked = false;
  f.change();
  assert.deepEqual(f.labels(), ["仅保存", "保存并重启"]);
});

test("Other card localizes auto-approve cleanly to English", () => {
  const html = renderSettings({ ask_permissions: false, auto_approve_command: true }, "en");
  const otherIdx = html.indexOf("Other</h4>");
  const card = html.slice(otherIdx, html.indexOf("</section>", otherIdx));
  assert.match(card, /Auto-approve permissions \(Yes and always allow\)/);
  assert.match(card, /auto-skip CLI update prompts/);
  assert.match(card, /normal questions and login prompts still wait for you/);
  assert.doesNotMatch(card, /restricted external sessions/);
  assert.doesNotMatch(card, /[一-鿿]/, "English card must not contain CJK");
});
