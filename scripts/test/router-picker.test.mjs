import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
const source = app.slice(app.indexOf("  function routerPickerSelection("), app.indexOf("  async function openRouterPicker("));
const { routerPickerSelection, routerPickerLabel } = vm.runInNewContext(source + "\n({ routerPickerSelection, routerPickerLabel })", {
  shortKind: (kind) => kind === "antigravity" ? "agy" : kind,
});

test("the switch action compares all five launch selections", () => {
  const router = { alive: true, kind: "agy", machine: "laptop", launch_model: "model", launch_effort: "medium" };
  const form = { elements: {
    router_kind: { value: "antigravity" },
    router_machine: { value: "laptop" },
    router_alias: { value: "" },
    router_model: { value: "model", disabled: false },
    router_effort: { value: "medium", disabled: false },
  } };
  const label = () => routerPickerLabel(router, "switch", routerPickerSelection(form));
  assert.equal(label(), "交接并换新会话");
  for (const [field, replacement] of [
    ["router_kind", "codex"], ["router_machine", ""], ["router_alias", "local"],
    ["router_model", "new-model"], ["router_effort", "high"],
  ]) {
    const original = form.elements[field].value;
    form.elements[field].value = replacement;
    assert.equal(label(), "交接并切换", field);
    form.elements[field].value = original;
    assert.equal(label(), "交接并换新会话", field);
  }
  assert.equal(routerPickerLabel({ ...router, alive: false }, "recovery", routerPickerSelection(form)), "重试启动");
  assert.equal(routerPickerLabel({ ...router, alive: false }, "start", routerPickerSelection(form)), "启动");
});

test("an alias owns the model field used for both the label and submission", () => {
  const router = { alive: true, kind: "claude", alias: "pinned" };
  const form = { elements: {
    router_kind: { value: "claude" },
    router_machine: { value: "" },
    router_alias: { value: "pinned" },
    router_model: { value: "model-from-alias", disabled: true },
    router_effort: { value: "default", disabled: true },
  } };
  const selection = routerPickerSelection(form);
  assert.equal(selection.model, "");
  assert.equal(selection.effort, "");
  assert.equal(routerPickerLabel(router, "switch", selection), "交接并换新会话");
});

test("only the chat menu shows the force restart label and warning", async () => {
  const html = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
  const menu = html.match(/<div class="menu" id="duomu-menu" hidden>([\s\S]*?)<\/div>/)?.[1];
  assert.match(menu, /<button data-act="router-restart"><span data-menu-icon="refresh-cw"><\/span><span data-menu-label>强制重启 Duomu<\/span><\/button>/);

  const start = app.indexOf('      if (act === "router-restart" ||');
  const restart = vm.runInNewContext(`(async (act, e, ask, api, toast) => {${app.slice(start, app.indexOf('      if (act === "pause")', start))}})`);
  const cases = [
    { act: "router-restart", menu: true, title: "强制重启 Duomu？", ok: "强制重启", warn: true, text: /不会让当前会话交接记忆.*排队消息不会丢/, path: "restart" },
    { act: "router-restart", menu: false, title: "重启 Duomu？", ok: "重启", warn: false, text: /读自己的记忆/, path: "restart" },
    { act: "router-restart-with-handover", menu: false, title: "重启 Duomu？", ok: "重启", warn: false, text: /先整理记忆/, path: "restart-with-handover" },
  ];
  for (const tc of cases) {
    const e = { target: { closest: (selector) => tc.menu && selector === "#duomu-menu" } };
    const prompts = [], calls = [];
    for (const confirm of [false, true]) {
      await restart(tc.act, e, (opts) => { prompts.push(opts); return confirm; },
        (path, opts) => { calls.push([path, opts.method]); return {}; }, () => {});
      assert.equal(prompts.at(-1)?.title, tc.title);
      assert.equal(prompts.at(-1)?.ok, tc.ok);
      assert.equal(prompts.at(-1)?.warn, tc.warn);
      assert.match(prompts.at(-1)?.text, tc.text);
      assert.deepEqual(calls, confirm ? [["/api/super/router/" + tc.path, "POST"]] : []);
    }
  }
});

test("pending settings hide the fresh-session label and recovery describes its actual action", () => {
  const router = { alive: true, kind: "claude", pending: true, launch_model: "sonnet" };
  const selected = { kind: "claude", machine: "", alias: "", model: "sonnet", effort: "" };
  assert.equal(routerPickerLabel(router, "switch", selected), "交接并切换");
  assert.equal(routerPickerLabel({ ...router, problem: "unconfirmed" }, "recovery", selected), "换会话重试");
  assert.equal(routerPickerLabel({ ...router, problem: "" }, "recovery", selected), "交接并切换");
});

test("router switch submit shows queued toast, handles errors, and never leaves submit button stuck", async () => {
  const submitStart = app.indexOf('  routerPickerForm.addEventListener("submit",');
  const submitEnd = app.indexOf('  document.addEventListener("click",', submitStart);
  const submitBlock = app.slice(submitStart, submitEnd);

  let submitHandler;
  const routerPickerGo = { disabled: false };
  const errorEl = { hidden: true, textContent: "" };
  let closed = 0;
  let onchangeCalls = 0;
  const toasts = [];
  let nextApi = async () => ({ handover: true, waiting: true });
  const routerPickerForm = {
    addEventListener(event, fn) { if (event === "submit") submitHandler = fn; },
    onchange() { onchangeCalls++; routerPickerGo.disabled = false; },
  };
  vm.runInNewContext(`let routerPickerSubmitting = false;\n${submitBlock}`, {
    routerPickerForm,
    routerPickerGo,
    routerPicker: { close() { closed++; } },
    routerPickerSelection: () => ({ kind: "codex", machine: "", alias: "", model: "", effort: "" }),
    api: (path, opts) => nextApi(path, opts),
    busy() {},
    toast: (msg) => toasts.push(msg),
    $: (sel) => sel === "#router-picker-error" ? errorEl : null,
  });

  for (const [resp, wantToast] of [
    [{ handover: true, waiting: true }, "当前轮次完成后会自动交接并切换"],
    [{ handover: true, waiting: false }, "已请求交接，完成后切换"],
    [{ handover: false, waiting: false }, "正在启动 Duomu"],
  ]) {
    nextApi = async () => resp;
    await submitHandler({ preventDefault() {} });
    assert.equal(toasts.at(-1), wantToast);
    assert.equal(routerPickerGo.disabled, false);
    assert.equal(errorEl.hidden, true);
  }
  assert.equal(closed, 3);
  assert.equal(onchangeCalls, 3);

  nextApi = async () => { throw new Error("Duomu 正在启动、交接或已暂停，请恢复或稍后再试"); };
  await submitHandler({ preventDefault() {} });
  assert.equal(closed, 3);
  assert.equal(errorEl.hidden, false);
  assert.match(errorEl.textContent, /正在启动、交接或已暂停/);
  assert.equal(routerPickerGo.disabled, false);
});

test("restart-with-handover shows waiting toast and switch menu only disables during active handover", async () => {
  const start = app.indexOf('      if (act === "router-restart" ||');
  const restart = vm.runInNewContext(`(async (act, e, ask, api, toast) => {${app.slice(start, app.indexOf('      if (act === "pause")', start))}})`);
  const toasts = [];
  await restart("router-restart-with-handover", { target: { closest: () => false } }, async () => true,
    async () => ({ handover: true, waiting: true }), (msg) => toasts.push(msg));
  assert.deepEqual(toasts, ["当前轮次完成后会自动交接并重启"]);

  const renderSource = readFileSync(new URL("../../web/app-main-chat-render.js", import.meta.url), "utf8");
  // Every switch entry (the "···" menu and the composer chip) disables together.
  assert.match(renderSource, /\$\$\)\('\[data-router-picker="switch"\]'\)\.forEach\(\(b\) => \{ b\.disabled = !!r\.handover; \}\);/);
});
