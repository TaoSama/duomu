import { readAppSource } from "./app-source.cjs";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const app = readAppSource();
const api = app.slice(app.indexOf("  async function api("), app.indexOf("  // EventSource can't set headers"));
const component = readWeb("archive-delete.js");
const requestPlan = "/api/session-lifecycle/deletion-plan";
const requestDelete = "/api/session-lifecycle/delete";

function element(textContent = "") {
  return {
    textContent, disabled: false, hidden: false, isConnected: true,
    attributes: new Map(),
    classList: { add() {}, remove() {} },
    addEventListener() {},
    focus() {},
    replaceChildren() { this.innerHTML = ""; },
  };
}

function fixture({ plan, remove }) {
  const title = element();
  const details = element();
  const trigger = element("删除全部归档");
  const confirm = element();
  const fields = new Map([
    ["#ask-title", title], ["#archive-delete-details", details],
    ["#archive-delete-status", element()], ["#ask-ok", confirm],
    ["[data-ask-cancel]", element()], ["#ask-form", element()],
  ]);
  const requests = [];
  const deleted = [];
  const warnings = [];
  let loginCalls = 0;
  let answer;
  const opening = [];
  const listeners = [];
  const dialog = {
    ...element(), open: false,
    querySelector: (selector) => fields.get(selector),
    close(result = "") { this.open = false; answer(result === "ok" ? true : null); },
  };
  const context = {
    window: {},
    document: { querySelector: () => dialog },
    routeReq: (url, body) => ({ url, body: JSON.stringify(body), hub: null }),
    noteBuild() {},
    showLogin: () => { loginCalls++; },
    console: { warn: (...args) => warnings.push(args) },
    TextDecoderStream,
    fetch(path, { method }) {
      requests.push([path, method]);
      return path === requestPlan ? plan() : remove();
    },
  };
  vm.runInNewContext(api + component, context);
  const action = context.window.duomuArchiveDelete({
    api: context.api,
    busy(el, on = true, label) {
      if (on) el.attributes.set("aria-busy", "true");
      else el.attributes.delete("aria-busy");
      if (label) el.textContent = label;
    },
    ask(options) {
      dialog.open = true;
      title.textContent = options.title;
      confirm.textContent = options.ok;
      const opened = { answer: (accept) => dialog.close(accept ? "ok" : "") };
      const waiting = listeners.shift();
      if (waiting) waiting(opened);
      else opening.push(opened);
      return new Promise((resolve) => { answer = resolve; });
    },
    esc: (text) => String(text).replaceAll("<", "&lt;").replaceAll(">", "&gt;"),
    machineName: (id) => id,
    kindLabels: { codex: "Codex" },
    deleted: (outcome) => deleted.push(outcome),
    remaining() {},
    focus() {},
  });
  return {
    action, dialog, title, details, trigger, confirm, requests, warnings, deleted,
    loginCalls: () => loginCalls,
    opened: () => Promise.resolve(opening.shift() ?? new Promise((resolve) => listeners.push(resolve))),
  };
}

const json = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const sessions = [
  { id: "archive-a", title: "Archived session A", machine: "node", kind: "codex", bytes: 1200 },
  { id: "archive-b", title: "Archived session B", machine: "node", kind: "codex", bytes: 1800 },
];
const plan = () => json({ token: "plan", sessions });
const settled = () => new Promise(setImmediate);

test("bulk plan shows loading, blocks a duplicate click, restores the button and still allows cancellation", async () => {
  const pending = Promise.withResolvers();
  const f = fixture({ plan: () => pending.promise, remove: () => assert.fail("deletion was never confirmed") });
  const operation = f.action(null, f.trigger);
  assert.equal(f.trigger.disabled, true);
  assert.equal(f.trigger.attributes.get("aria-busy"), "true");
  assert.equal(f.trigger.textContent, "正在读取…");
  await f.action(null, f.trigger);
  assert.deepEqual(f.requests, [[requestPlan, "GET"]]);
  pending.resolve(plan());
  const confirmation = await f.opened();
  assert.equal(f.trigger.disabled, false);
  assert.equal(f.trigger.attributes.has("aria-busy"), false);
  assert.equal(f.trigger.textContent, "删除全部归档");
  confirmation.answer(false);
  await operation;
});

test("a failed plan restores the trigger and leaves confirmation closed", async () => {
  const f = fixture({ plan: () => json({ error: "归档列表不可用" }, 409), remove: () => assert.fail("deletion was never confirmed") });
  await assert.rejects(f.action(null, f.trigger), { status: 409, message: "归档列表不可用" });
  assert.equal(f.trigger.disabled, false);
  assert.equal(f.trigger.attributes.has("aria-busy"), false);
  assert.equal(f.trigger.textContent, "删除全部归档");
  assert.equal(f.dialog.open, false);
});

test("expired deletion plan shows the rejection before any item is processed", async () => {
  const f = fixture({ plan, remove: () => json({ error: "删除清单已失效，请重新确认 <提示>" }, 409) });
  const operation = f.action(null, f.trigger);
  (await f.opened()).answer(true);
  const progress = await f.opened();
  await settled();
  assert.equal(f.title.textContent, "未开始删除归档");
  assert.match(f.details.innerHTML, /删除清单已失效，请重新确认 &lt;提示&gt;/);
  assert.doesNotMatch(f.details.innerHTML, /待核实|未删除 \d 条/);
  assert.equal(f.confirm.textContent, "完成");
  assert.deepEqual(f.deleted, []);
  assert.deepEqual(f.warnings, []);
  progress.answer(true);
  await operation;
});

test("unauthorized deletion closes the top-layer dialog after the API switches to login", async () => {
  const f = fixture({ plan, remove: () => json({ error: "unauthorized" }, 401) });
  const operation = f.action(null, f.trigger);
  (await f.opened()).answer(true);
  await f.opened();
  await operation;
  assert.equal(f.loginCalls(), 1);
  assert.equal(f.dialog.open, false);
  assert.equal(f.details.hidden, true);
  assert.equal(f.confirm.disabled, false);
  assert.deepEqual(f.warnings, []);
  assert.deepEqual(f.deleted, []);
});

test("loss of the deletion stream preserves a confirmed success and flags only the unknown outcome", async () => {
  const item = { id: "archive-a", session: "engine-id", kind: "codex", machine: "node", status: "deleted", bytes: 1200 };
  const f = fixture({
    plan,
    remove: () => new Response(JSON.stringify({ progress: item }) + "\n", { headers: { "Content-Type": "application/x-ndjson" } }),
  });
  const operation = f.action(null, f.trigger);
  (await f.opened()).answer(true);
  const progress = await f.opened();
  await settled();
  assert.equal(f.title.textContent, "删除结果待核实");
  assert.match(f.details.innerHTML, /待核实 1 条/);
  assert.match(f.details.innerHTML, /Archived session B/);
  assert.doesNotMatch(f.details.innerHTML, /Archived session A/);
  assert.deepEqual(f.deleted.map(({ id, session, machine }) => ({ id, session, machine })), [
    { id: item.id, session: item.session, machine: item.machine },
  ]);
  progress.answer(true);
  await operation;
});
