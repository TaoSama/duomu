import { modelEffortHelpers, readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const source = readAppSource();
const values = source.indexOf("  function workerAgentValues(");
const start = source.indexOf("  const showRouterArgs =");
const end = source.indexOf("  function bindAgentSettings(", start);

function fixture({ confirm = true, fail = false, beforeSave, initial = {} } = {}) {
  const saved = { router_kind: "claude", worker_kind: "claude", worker_cwd: "~", ...initial };
  const argsSection = { hidden: false };
  const handlers = {}, actions = [{}, {}], calls = [], messages = [], quickviewUpdates = [];
  const form = {
    querySelector: (selector) => selector === ".set-adv" ? argsSection : null,
    querySelectorAll: () => actions,
    addEventListener: (event, fn) => { handlers[event] = fn; },
    reportValidity: () => true,
  };
  for (const [field, value] of Object.entries({
    ...saved, router_machine: "", router_alias: "", router_args: (saved.router_args || []).join(" "), router_model: "", router_effort: "",
    worker_alias: "", worker_model: "", worker_effort: "", reply_chars: 200, stall_minutes: 20,
    rotate_pct: 60, dream_at: "04:00", notify_webhook: "", notify_level: "quiet", worker_title: "topic",
    auto_archive_hours: 24, auto_pick_seconds: 1800,
  })) form[field] = { value: String(value) };
  for (const field of ["notify_lark", "bypass", "paused", "auto_archive", "quiet_chat", "auto_memory_recall", "notify_stash", "mobile_quickview"]) {
    form[field] = { checked: field === "bypass", addEventListener() {} };
  }
  actions[0].addEventListener = (event, fn) => { handlers[event] = fn; };

  const changeAlias = vm.runInNewContext(source.slice(values, source.indexOf("  const routerMachineField", values)) +
    source.slice(start, end) + "bindSettings(form, saved); () => showRouterArgs(form);", {
    form, saved, bindAgentSettings() {}, renderAliasList: async () => {},
    invalidateSuperSettings() {}, renderTarget() {}, fetchAuto: async () => {},
    applyMobileQuickviewSetting: (value) => quickviewUpdates.push(value),
    ask: async () => { calls.push("confirm"); return confirm; },
    toast: (message) => messages.push(message),
    api: async (path, opts) => {
      if (path.endsWith("restart-with-handover")) { calls.push("restart"); return { handover: true }; }
      if (!opts) return { settings: { ...saved, paused: true } };
      calls.push("save");
      await beforeSave;
      if (fail) throw new Error("保存失败");
      Object.assign(saved, opts.body.settings);
      return { settings: { ...saved } };
    },
  });
  return {
    form, saved, calls, messages, argsSection, changeAlias, quickviewUpdates,
    labels: () => actions.map((button) => button.textContent),
    change: () => handlers.change(),
    clickSecondary: () => handlers.click(),
    submit: async () => {
      handlers.submit({ preventDefault() {} });
      await new Promise((resolve) => setImmediate(resolve));
    },
  };
}

const ordinary = ["重启 Duomu", "保存"];
const launch = ["仅保存", "保存并重启"];

test("all seven launch settings change the actions until reverted", () => {
  const f = fixture();
  for (const [field, key, value] of [
    ["router_kind", "value", "codex"], ["router_machine", "value", "laptop"],
    ["router_alias", "value", "local"], ["router_args", "value", "--example"],
    ["router_model", "value", "sonnet"], ["router_effort", "value", "high"],
    ["bypass", "checked", false],
  ]) {
    const original = f.form[field][key];
    f.form[field][key] = value;
    f.change();
    assert.deepEqual(f.labels(), launch, field);
    f.form[field][key] = original;
    f.change();
    assert.deepEqual(f.labels(), ordinary, field);
  }
  f.form.worker_cwd.value = "~/projects";
  f.change();
  assert.deepEqual(f.labels(), ordinary);
});

test("save only applies launch settings without requesting a restart", async () => {
  const f = fixture();
  f.form.bypass.checked = false;
  f.change();
  await f.clickSecondary();
  assert.equal(f.saved.ask_permissions, true);
  assert.equal(f.saved.paused, true);
  assert.deepEqual(f.calls, ["save"]);
  assert.deepEqual(f.labels(), ordinary);
  assert.match(f.messages[0], /重启 Duomu 后生效/);
});

test("save and restart waits for confirmation and a successful save", async () => {
  for (const [options, calls] of [
    [{}, ["confirm", "save", "restart"]],
    [{ confirm: false }, ["confirm"]],
    [{ fail: true }, ["confirm", "save"]],
  ]) {
    const f = fixture(options);
    f.form.bypass.checked = false;
    f.change();
    await f.submit();
    assert.deepEqual(f.calls, calls);
    if (options.fail) assert.deepEqual(f.messages, ["保存失败"]);
    if (!options.fail && options.confirm !== false) assert.equal(f.saved.paused, true);
  }
});

test("ordinary save skips restart and ordinary restart saves edited values first", async () => {
  const f = fixture();
  f.form.worker_cwd.value = "~/projects";
  await f.submit();
  assert.deepEqual(f.calls, ["save"]);
  assert.equal(f.saved.worker_cwd, "~/projects");
  assert.equal(f.saved.paused, true);

  const g = fixture();
  g.form.worker_cwd.value = "~/projects";
  await g.clickSecondary();
  assert.deepEqual(g.calls, ["confirm", "save", "restart"]);
  assert.equal(g.saved.worker_cwd, "~/projects");
  assert.equal(g.saved.paused, true, "keep the latest value of an unedited field");

  const h = fixture();
  await h.clickSecondary();
  assert.deepEqual(h.calls, ["confirm", "restart"]);
});

test("launch arguments ignore extra whitespace and are cleared when an alias is selected", async () => {
  const f = fixture({ initial: { router_args: ["--mode", "plan"] } });
  f.form.router_args.value = "  --mode   plan  ";
  f.change();
  assert.deepEqual(f.labels(), ordinary);

  f.form.router_alias.value = "local";
  f.changeAlias();
  f.change();
  assert.equal(f.argsSection.hidden, true);
  assert.deepEqual(f.labels(), launch);

  f.form.router_alias.value = "";
  f.changeAlias();
  f.change();
  assert.equal(f.argsSection.hidden, false);
  assert.deepEqual(f.labels(), ordinary);

  f.form.router_alias.value = "local";
  f.changeAlias();
  f.change();
  await f.clickSecondary();
  assert.equal(f.saved.router_alias, "local");
  assert.equal(f.saved.router_args.length, 0);
});

test("repeated actions during confirmation and saving make one request each", async () => {
  let confirm, finishSave;
  const confirmation = new Promise(resolve => { confirm = resolve; });
  const beforeSave = new Promise(resolve => { finishSave = resolve; });
  const f = fixture({ confirm: confirmation, beforeSave });
  f.form.bypass.checked = false;
  f.change();

  const submit = f.submit();
  await f.submit();
  await f.clickSecondary();
  assert.deepEqual(f.calls, ["confirm"]);

  confirm(true);
  await submit;
  await f.submit();
  await f.clickSecondary();
  assert.deepEqual(f.calls, ["confirm", "save"]);

  finishSave();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(f.calls, ["confirm", "save", "restart"]);
  assert.equal(f.saved.paused, true);
});

test("model lists preserve both saved effort values on refresh and clear incompatible manual selections", async () => {
  const loadModels = source.slice(source.indexOf("  async function fillModelPicker("), source.indexOf("  // A model name typed"));
  const fillModels = vm.runInNewContext(modelEffortHelpers(source) + loadModels + "fillModels;", {
    modelsFor: async () => ({ models: [{ id: "first" }, { id: "second", efforts: ["low"] }], efforts: [] }),
    aliasNamed: async () => null,
    setModelRetry() {}, syncPick() {}, followAlias: () => false,
    modelName: (name) => name, esc: (value) => value,
    effortsOf: (info, model) => model?.efforts || info.efforts,
    EFFORT_LABEL: {},
  });
  const form = fixture().form;
  form.id = "settings-form";
  for (const who of ["router", "worker"]) {
    const model = form[who + "_model"];
    const effort = form[who + "_effort"];
    model.dataset = { value: "first" };
    effort.dataset = { value: "high" };
    Object.defineProperty(effort, "innerHTML", {
      set(html) { this.value = html.match(/value="([^"]+)"[^>]* selected>/)?.[1] || ""; },
    });

    await fillModels(form, who);
    assert.equal(effort.value, "high");
    assert.equal(effort.dataset.value, undefined);
    await fillModels(form, who, true);
    assert.equal(effort.value, "high");

    model.value = "second";
    model.onchange();
    assert.equal(effort.value, "");
  }
});


test("auto memory recall defaults off and saves without a router restart", async () => {
  const f = fixture();
  assert.equal(f.form.auto_memory_recall.checked, false);
  for (const checked of [true, false]) {
    f.form.auto_memory_recall.checked = checked;
    await f.submit();
    assert.equal(f.saved.auto_memory_recall, checked);
    assert.deepEqual(f.labels(), ordinary);
  }
  assert.deepEqual(f.calls, ["save", "save"]);
});

test("quiet chat defaults off and can be saved both ways without restarting", async () => {
  const f = fixture();
  assert.equal(f.form.quiet_chat.checked, false);
  for (const checked of [true, false]) {
    f.form.quiet_chat.checked = checked;
    await f.submit();
    assert.equal(f.saved.quiet_chat, checked);
    assert.deepEqual(f.labels(), ordinary);
  }
  assert.deepEqual(f.calls, ["save", "save"]);
});

test("notify stash defaults off and saves both ways without restarting", async () => {
  const f = fixture();
  assert.equal(f.form.notify_stash.checked, false);
  for (const checked of [true, false]) {
    f.form.notify_stash.checked = checked;
    await f.submit();
    assert.equal(f.saved.notify_stash, checked);
    assert.deepEqual(f.labels(), ordinary);
  }
  assert.deepEqual(f.calls, ["save", "save"]);
});

test("mobile quickview defaults off, saves both ways and applies immediately", async () => {
  const f = fixture();
  assert.equal(f.form.mobile_quickview.checked, false);
  for (const checked of [true, false]) {
    f.form.mobile_quickview.checked = checked;
    await f.submit();
    assert.equal(f.saved.mobile_quickview, checked);
  }
  assert.deepEqual(f.quickviewUpdates, [true, false]);
  assert.deepEqual(f.calls, ["save", "save"]);
});

test("experimental settings save through the main settings form actions", async () => {
  const saved = { router_kind: "claude", worker_kind: "claude", worker_cwd: "~" };
  const handlers = {}, actions = [{}, {}], calls = [], messages = [];
  let leaderChecked = "false";
  const limit = { defaultValue: "6", value: "6", get valueAsNumber() { return this.value === "" ? NaN : Number(this.value); } };
  const leaderButton = { dataset: { saved: "false", version: "0" }, getAttribute: () => leaderChecked, setAttribute: (_k, v) => { leaderChecked = v; } };
  const leaderSection = { querySelector: (sel) => ({ "#leader-mode-switch": leaderButton, "#leader-max-children": limit })[sel] || null };
  const form = {
    querySelector: (selector) => ({ "#leader-mode-settings": leaderSection })[selector] || null,
    querySelectorAll: () => actions,
    addEventListener: (event, fn) => { handlers[event] = fn; },
    reportValidity: () => true,
  };
  for (const [field, value] of Object.entries({
    ...saved, router_machine: "", router_alias: "", router_args: "", router_model: "", router_effort: "",
    worker_alias: "", worker_model: "", worker_effort: "", reply_chars: 200, stall_minutes: 20,
    rotate_pct: 60, dream_at: "04:00", notify_webhook: "", notify_level: "quiet", worker_title: "topic",
    auto_archive_hours: 24, auto_pick_seconds: 1800,
  })) form[field] = { value: String(value) };
  for (const field of ["notify_lark", "bypass", "paused", "auto_archive", "quiet_chat", "auto_memory_recall", "notify_stash", "mobile_quickview"]) {
    form[field] = { checked: field === "bypass", addEventListener() {} };
  }
  actions[0].addEventListener = (event, fn) => { handlers[event] = fn; };

  vm.runInNewContext(source.slice(values, source.indexOf("  const routerMachineField", values)) +
    source.slice(start, end) + "bindSettings(form, saved);", {
    form, saved, bindAgentSettings() {}, renderAliasList: async () => {},
    invalidateSuperSettings() {}, renderTarget() {}, fetchAuto: async () => {},
    ask: async () => true,
    toast: (message) => messages.push(message),
    leaderSettingsDraft: () => {
      const enabled = leaderChecked === "true";
      const val = enabled ? limit.valueAsNumber : Number(limit.defaultValue);
      if (enabled && (!Number.isInteger(val) || val < 1 || val > 20)) {
        return { dirty: true, valid: false, error: "单任务并发上限须为 1 至 20 的整数", limit };
      }
      return { dirty: enabled !== (leaderButton.dataset.saved === "true") || (enabled && val !== Number(limit.defaultValue)), valid: true, enabled, value: val, limit };
    },
    saveLeaderSettings: async (_sec, d) => {
      calls.push(["leader", d.enabled, d.value]);
      leaderButton.dataset.saved = String(d.enabled);
      limit.value = limit.defaultValue = String(d.value);
    },
    api: async (path, opts) => {
      if (!opts) return { settings: { ...saved } };
      calls.push(["settings", opts.body.settings]);
      Object.assign(saved, opts.body.settings);
      return { settings: { ...saved } };
    },
  });

  const submit = async () => {
    handlers.submit({ preventDefault() {} });
    await new Promise((resolve) => setImmediate(resolve));
  };

  // Toggle Leader mode on with invalid limit -> rejected and restored, no API call
  leaderChecked = "true";
  limit.value = "0";
  await submit();
  assert.deepEqual(calls, []);
  assert.equal(limit.value, "6");
  assert.equal(messages.at(-1), "单任务并发上限须为 1 至 20 的整数");

  // Save Leader mode only -> calls leader save only, toasts 已保存
  limit.value = "4";
  await submit();
  assert.deepEqual(calls, [["leader", true, 4]]);
  assert.equal(messages.at(-1), "已保存");
});
