import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = (path) => readFileSync(new URL("../../" + path, import.meta.url), "utf8");
const manifest = JSON.parse(source("extensions/larkx/duomu-extension.json"));
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

function extContext() {
  const context = { window: {} };
  for (const file of ["icons.js", "machines.js", "ext-conv.js", "ext-inbox.js", "ext.js"]) {
    vm.runInNewContext(source("web/" + file), context);
  }
  context.window.duomuExt.init({ esc, hhmm: String, calendarDate: String, fullTime: String, md: esc, workerHref: () => "" });
  return context;
}

test("document read-back defaults to checked and respects saved false", () => {
  const context = extContext();
  const render = (config) => context.window.duomuExt.extPage({
    manifest,
    setting: { id: manifest.id, enabled: false, config },
  }, { machines: [] });
  const checked = /data-ext-config="doc_read_back" checked/;
  assert.match(render(undefined), checked);
  assert.match(render({}), checked);
  assert.match(render({ doc_read_back: true }), checked);
  assert.match(render({ doc_read_back: false }), /data-ext-config="doc_read_back"/);
  assert.doesNotMatch(render({ doc_read_back: false }), checked);
});

test("saving the unchecked document read-back switch submits false", async () => {
  let click;
  let saved;
  const checkbox = { type: "checkbox", dataset: { extConfig: "doc_read_back" }, checked: false };
  const card = { dataset: { ext: manifest.id }, querySelectorAll: () => [checkbox] };
  const button = {
    dataset: {},
    closest: (selector) => selector === "[data-ext]" ? card : null,
    hasAttribute: (name) => name === "data-ext-save",
    matches: () => false,
  };
  const shared = {
    $: () => ({ addEventListener: (_, handler) => { click = handler; } }),
    autoData: {},
    handleInboxToolbar: () => false,
    inboxLark: { click: () => false },
    busy: () => {},
    extConfigure: (id, body) => { saved = { id, body }; return true; },
  };
  vm.runInNewContext(source("web/app-automation-actions.js"), {
    duomuApp: { register: (module) => { const run = module(shared); run.next(); run.next(); } },
  });
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.equal(saved.id, manifest.id);
  assert.equal(saved.body.config.doc_read_back, false);
});

test("personal_tone renders as multiline textarea with placeholder and saves empty/non-empty values", async () => {
  const context = extContext();
  const render = (config) => context.window.duomuExt.extPage({
    manifest,
    setting: { id: manifest.id, enabled: false, config },
  }, { machines: [] });

  const emptyHTML = render({});
  assert.match(emptyHTML, /个人口吻/);
  assert.match(emptyHTML, /<textarea data-ext-config="personal_tone" rows="3" placeholder="例如：简短直接、少用感叹号、熟人偏口语…"><\/textarea>/);
  assert.doesNotMatch(emptyHTML, /maxlength=/);

  const filledHTML = render({ personal_tone: "简短直接\n少用感叹号 <test>" });
  assert.match(filledHTML, /<textarea data-ext-config="personal_tone"[^>]*>简短直接\n少用感叹号 &lt;test&gt;<\/textarea>/);

  let click;
  let saved;
  let saveResult = true;
  const switchEl = { type: "checkbox", dataset: { extConfig: "self_mention" }, defaultChecked: true, checked: true };
  const textarea = { type: "textarea", dataset: { extConfig: "personal_tone", extDirty: "1" }, defaultValue: "", value: "简短直接\n熟人偏口语" };
  const card = { dataset: { ext: manifest.id }, querySelectorAll: () => [switchEl, textarea] };
  const button = {
    dataset: {},
    closest: (selector) => selector === "[data-ext]" ? card : null,
    hasAttribute: (name) => name === "data-ext-save",
    matches: () => false,
  };
  const shared = {
    $: () => ({ addEventListener: (_, handler) => { click = handler; } }),
    autoData: {},
    handleInboxToolbar: () => false,
    inboxLark: { click: () => false },
    busy: () => {},
    extConfigure: (id, body) => { saved = { id, body }; return saveResult; },
  };
  vm.runInNewContext(source("web/app-automation-actions.js"), {
    duomuApp: { register: (module) => { const run = module(shared); run.next(); run.next(); } },
  });
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.equal(saved.id, manifest.id);
  assert.equal(saved.body.merge_config, true);
  assert.deepEqual({ ...saved.body.config }, { personal_tone: "简短直接\n熟人偏口语" });
  assert.equal(textarea.dataset.extDirty, undefined);

  // Toggling only an unrelated switch must not submit untouched personal_tone.
  switchEl.checked = false;
  switchEl.dataset.extDirty = "1";
  textarea.defaultValue = "";
  textarea.value = "";
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.equal(saved.body.merge_config, true);
  assert.deepEqual({ ...saved.body.config }, { self_mention: false });
  assert.equal(Object.hasOwn(saved.body.config, "personal_tone"), false);

  // Explicitly clearing personal_tone submits "" and retains extDirty if save fails.
  textarea.dataset.extDirty = "1";
  textarea.value = "";
  saveResult = false;
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.deepEqual({ ...saved.body.config }, { personal_tone: "" });
  assert.equal(textarea.dataset.extDirty, "1");
});

test("instructions renders as multiline textarea with placeholder and saves empty/non-empty values", async () => {
  const context = extContext();
  const render = (config) => context.window.duomuExt.extPage({
    manifest,
    setting: { id: manifest.id, enabled: false, config },
  }, { machines: [] });

  assert.equal(manifest.configuration.properties.instructions["x-collie-only"], true);
  assert.equal(manifest.configuration.properties.instructions["x-multiline"], true);

  const emptyHTML = render({});
  assert.match(emptyHTML, /附加规则/);
  assert.match(emptyHTML, /随飞书请求送入目标助手及对应会话记录/);
  assert.doesNotMatch(emptyHTML, /只保存在本地/);
  assert.match(emptyHTML, /<textarea data-ext-config="instructions" rows="3" placeholder="例如：允许自动处理的范围、答复约定…"><\/textarea>/);

  const filledHTML = render({ instructions: "第一条\n第二条 <tag>" });
  assert.match(filledHTML, /<textarea data-ext-config="instructions"[^>]*>第一条\n第二条 &lt;tag&gt;<\/textarea>/);

  let click;
  let saved;
  const switchEl = { type: "checkbox", dataset: { extConfig: "self_mention" }, defaultChecked: true, checked: true };
  const textarea = { type: "textarea", dataset: { extConfig: "instructions", extDirty: "1" }, defaultValue: "", value: "授权范围内的常规请求直接处理" };
  const card = { dataset: { ext: manifest.id }, querySelectorAll: () => [switchEl, textarea] };
  const button = {
    dataset: {},
    closest: (selector) => selector === "[data-ext]" ? card : null,
    hasAttribute: (name) => name === "data-ext-save",
    matches: () => false,
  };
  const shared = {
    $: () => ({ addEventListener: (_, handler) => { click = handler; } }),
    autoData: {},
    handleInboxToolbar: () => false,
    inboxLark: { click: () => false },
    busy: () => {},
    extConfigure: (id, body) => { saved = { id, body }; return true; },
  };
  vm.runInNewContext(source("web/app-automation-actions.js"), {
    duomuApp: { register: (module) => { const run = module(shared); run.next(); run.next(); } },
  });
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.equal(saved.id, manifest.id);
  assert.equal(saved.body.merge_config, true);
  assert.deepEqual({ ...saved.body.config }, { instructions: "授权范围内的常规请求直接处理" });

  textarea.dataset.extDirty = "1";
  textarea.value = "";
  await click({ target: { closest: (selector) => selector === "button" ? button : null } });
  assert.deepEqual({ ...saved.body.config }, { instructions: "" });
});

test("larkx renders every action with safety tags and the write switch", () => {
  const context = extContext();
  const render = (noWrites) => context.window.duomuExt.extPage({
    manifest,
    setting: { id: manifest.id, enabled: true, no_writes: noWrites, config: {} },
  }, { machines: [] });
  const html = render(false);
  for (const action of manifest.contributes.connector.actions) {
    assert.ok(html.includes(`<code>${action.name}</code>`), `missing action ${action.name}`);
  }
  const row = (name) => html.split("<li>").find((part) => part.startsWith(`<code>${name}</code>`));
  assert.match(row("send_message"), /会改动/);
  assert.match(row("send_message"), /触达他人/);
  assert.doesNotMatch(row("send_message"), /可能破坏/);
  assert.match(row("recall_message"), /破坏性/);
  assert.match(row("card_action"), /可能破坏/);
  assert.match(row("read_messages"), /第三方内容/);
  assert.doesNotMatch(row("read_messages"), /会改动/);
  assert.match(row("send_files"), /慢/);
  assert.match(html, /aria-checked="true" aria-label="允许会改动的动作" data-ext-writes/);
  assert.match(render(true), /aria-checked="false" aria-label="允许会改动的动作" data-ext-writes/);
});
