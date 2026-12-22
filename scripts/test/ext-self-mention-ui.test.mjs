import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const I18N_FILES = [
  "i18n.js", "i18n-core.js", "i18n-chat.js", "i18n-sessions.js", "i18n-settings.js",
  "i18n-automation.js", "i18n-reader.js", "i18n-ext.js", "i18n-triggers.js",
  "i18n-inbox.js", "i18n-inbox-ext.js", "i18n-workbench.js", "i18n-kb.js", "i18n-server.js",
];

function createEnv(lang = "zh") {
  const store = new Map([["duomu.lang", JSON.stringify(lang)]]);
  const doc = {
    documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} },
    body: {},
    title: "Duomu",
    createTextNode: (v) => ({ nodeType: 3, nodeValue: v }),
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener() {},
    removeEventListener() {},
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k) },
    location: { hash: "#/auto", replace() {} },
    Intl, URL, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, console,
    AbortController,
    CSS: { escape: (s) => String(s) },
    addEventListener() {},
    removeEventListener() {},
    setTimeout: () => 0,
    clearTimeout() {},
    setInterval: () => 0,
    clearInterval() {},
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  const run = (file) => vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  for (const file of I18N_FILES) run(file);
  run("icons.js");
  run("ext.js");
  return ctx;
}

const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
const larkxManifest = JSON.parse(fs.readFileSync(path.join(ROOT, "extensions/larkx/duomu-extension.json"), "utf8"));

function extResp(config) {
  return {
    trigger: "/ai",
    default_trigger: "/ai",
    default_other_trigger: "/aiq",
    footer: "",
    default_footer: "{agent}",
    machines: [{ id: "", name: "hub", local: true, online: true }],
    extensions: [
      { manifest: larkxManifest, setting: { id: "larkx", enabled: true, config: config || {} }, status: { state: "ok" } },
    ],
  };
}

test("reply page hosts the @自己唤起 switch with the manifest wording and default-on state", () => {
  const ctx = createEnv("zh");
  ctx.duomuExt.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });

  const onPage = ctx.duomuExt.replyPage(extResp({ self_mention: true }));
  assert.match(onPage, /name="self_mention"/);
  assert.match(onPage, /@自己唤起/);
  assert.match(onPage, /你在消息里 @ 自己，也算唤起 agent。/);
  assert.match(onPage, /name="self_mention"[^>]*checked/);
  // The shared trigger/footer form still holds the other fields.
  assert.match(onPage, /name="other_trigger_enabled"/);
  assert.match(onPage, /name="other_approve_depts"/);
  assert.match(onPage, /name="trigger"/);

  // No explicit stored value means the manifest default (on) applies.
  const defaultPage = ctx.duomuExt.replyPage(extResp({}));
  assert.match(defaultPage, /name="self_mention"[^>]*checked/);

  const offPage = ctx.duomuExt.replyPage(extResp({ self_mention: false }));
  assert.doesNotMatch(offPage, /name="self_mention"[^>]*checked/);
});

test("reply page without a larkx extension does not render the switch", () => {
  const ctx = createEnv("zh");
  ctx.duomuExt.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });
  const page = ctx.duomuExt.replyPage({ trigger: "/ai", default_trigger: "/ai", extensions: [] });
  assert.doesNotMatch(page, /self_mention/);
  assert.match(page, /name="trigger"/);
});

test("English reply page localizes the switch without Chinese glyphs", () => {
  const ctx = createEnv("en");
  ctx.duomuExt.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });
  const page = ctx.duomuExt.replyPage(extResp({ self_mention: false }));
  assert.match(page, /Trigger on @self/);
  assert.match(page, /Mentioning yourself in a message also triggers the agent/);
  assert.doesNotMatch(page, /[一-鿿]/);
});

test("generic extension settings form hides self_mention while keeping other config fields", () => {
  const ctx = createEnv("zh");
  ctx.duomuExt.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });
  ctx.duomuMachines = {
    choices: (ms) => (ms || []).map((m) => ({ value: m.id, label: m.name })),
    options: (opts) => (opts || []).map((o) => `<option value="${o.value}">${o.label}</option>`).join(""),
  };
  const view = { manifest: larkxManifest, setting: { id: "larkx", enabled: true, config: {} } };
  const html = ctx.duomuExt.extPage(view, extResp({}), null, { convs: [] });
  // The generic settings card must no longer render the moved switch.
  assert.doesNotMatch(html, /data-ext-config="self_mention"/);
  // Neighboring config stays in the generic form.
  assert.match(html, /data-ext-config="group_topics"/);
  assert.match(html, /data-ext-config="read_back"/);
});

test("manifest keeps self_mention stored and shipped, only flagged x-ui-hidden", () => {
  const prop = larkxManifest.configuration.properties.self_mention;
  assert.equal(prop["x-ui-hidden"], true);
  assert.equal(prop.default, true);
  assert.equal(prop.title, "@自己唤起");
  // A neighboring property must not inherit the marker.
  assert.notEqual(larkxManifest.configuration.properties.group_topics["x-ui-hidden"], true);
});
