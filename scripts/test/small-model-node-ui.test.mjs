// Small-model panel UI: operation-scoped machine selection and provider-name
// placeholders. Machine choices follow GET providers' machines/default_machine,
// survive refreshes, and are never persisted into the provider save body.
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function esc(s) {
  return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

function loadEnv(lang = "zh") {
  const ctx = {
    window: {},
    document: {
      documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: { lang } },
      querySelectorAll: () => [],
      addEventListener() {},
    },
    localStorage: { getItem: () => JSON.stringify(lang), setItem() {} },
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    Intl,
    console,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const file of ["i18n.js", "i18n-triggers.js", "machines.js", "ext-small-model.js"]) {
    vm.runInNewContext(readWeb(file), ctx, { filename: file });
  }
  ctx.collieMachines.init({ esc });
  return ctx;
}

const hub = { id: "", name: "hub.example", os: "linux/amd64", agents: ["claude"], local: true, online: true };
const nodeA = { id: "node-a", name: "node-a", os: "linux/amd64", agents: [], local: false, online: true };
const nodeB = { id: "node-b", name: "node-b", os: "darwin/arm64", agents: ["claude"], local: false, online: true };
const machines = [hub, nodeA, nodeB];

const provider = {
  id: "sm_1",
  name: "网关 A",
  protocol: "openai_chat",
  base_url: "https://api.example.invalid/v1",
  proxy_url: "http://127.0.0.1:7890",
  models: ["gpt-luna-mini"],
  default_model: "gpt-luna-mini",
  has_api_key: true,
};

function setup({ defaultMachine = "node-a", machineList = machines, lang = "zh", initialProvider = provider } = {}) {
  const env = loadEnv(lang);
  const calls = [];
  const savedBodies = [];
  const deps = {
    api(url, opts) {
      if (url === "/api/ext/small-model/providers" && !opts?.body) {
        return Promise.resolve({
          enabled: true,
          providers: [initialProvider],
          ref_counts: { sm_1: 0 },
          machines: machineList,
          default_machine: defaultMachine,
        });
      }
      calls.push({ url, body: opts?.body });
      if (url === "/api/ext/small-model/fetch-models") return Promise.resolve({ models: ["gpt-luna-mini"] });
      if (url === "/api/ext/small-model/test") return Promise.resolve({ ok: true, latency_ms: 12, reply: "OK" });
      if (url === "/api/ext/small-model/providers" && opts?.body) {
        savedBodies.push(opts.body);
        if (!String(opts.body.name || "").trim()) return Promise.reject(new Error("提供方名称不能为空"));
        const saved = { ...initialProvider, ...opts.body };
        return Promise.resolve({ provider: saved, providers: [saved], ref_counts: { sm_1: 0 } });
      }
      return Promise.resolve({});
    },
    toast() {},
    busy() {},
    ask: async () => true,
  };

  const listeners = {};
  const host = {
    isConnected: true,
    innerHTML: "",
    addEventListener(type, fn) { listeners[type] = fn; },
    querySelector() { return null; },
  };
  const ctrl = env.collieSmallModel.createController(deps);
  ctrl.bind(host, { skipFetch: true });
  return { env, ctrl, host, listeners, calls, savedBodies };
}

function buttonTarget(attr) {
  const btn = { hasAttribute: (a) => a === attr, dataset: {} };
  return { target: { closest: (s) => (s === "button" ? btn : null) } };
}

async function click(listeners, attr) {
  await listeners.click(buttonTarget(attr));
}

function changeMachine(listeners, value) {
  const sel = { value };
  return listeners.change({ target: { closest: (s) => (s === "[data-sm-machine]" ? sel : null) } });
}

function machineSelectHTML(html) {
  const start = html.indexOf("data-sm-machine");
  assert.notEqual(start, -1, "machine select must render");
  const open = html.lastIndexOf("<select", start);
  const close = html.indexOf("</select>", start);
  return html.slice(open, close);
}

test("first load selects backend default_machine (node-a) and both fetch and test carry it", async () => {
  const t = setup();
  await t.ctrl.refresh(true);

  assert.equal(t.ctrl.state.machine, "node-a");
  const sel = machineSelectHTML(t.host.innerHTML);
  assert.match(sel, /data-sm-machine/);
  assert.match(sel, /<option value="node-a"[^>]*selected/);
  // Reuses machines.js: status dot, OS/arch kind and the default mark.
  assert.match(sel, /data-dot="online"/);
  assert.ok(sel.includes("Linux · x86_64"));
  assert.ok(sel.includes("macOS · Apple 芯片"));
  assert.ok(sel.includes("默认"));
  // Copy states the scope and the Feishu source-extension rule.
  assert.ok(t.host.innerHTML.includes("拉取 / 测试机器"));
  assert.ok(t.host.innerHTML.includes("连通测试"));
  assert.ok(t.host.innerHTML.includes("来源扩展已选的运行机器"));

  await click(t.listeners, "data-sm-fetch-models");
  await click(t.listeners, "data-sm-test");

  const fetchCall = t.calls.find((c) => c.url === "/api/ext/small-model/fetch-models");
  const testCall = t.calls.find((c) => c.url === "/api/ext/small-model/test");
  assert.ok(fetchCall, "fetch-models must be called");
  assert.ok(testCall, "test must be called");
  assert.equal(fetchCall.body.machine, "node-a");
  assert.equal(testCall.body.machine, "node-a");
});

test("switching to hub sends machine=\"\" explicitly on both fetch and test", async () => {
  const t = setup();
  await t.ctrl.refresh(true);

  t.ctrl.state.fetchError = "stale error";
  t.ctrl.state.testResult = { ok: true, text: "stale success" };
  await changeMachine(t.listeners, "");
  assert.equal(t.ctrl.state.machine, "");
  assert.equal(t.ctrl.state.fetchError, "", "switching machines clears the previous fetch error");
  assert.equal(t.ctrl.state.testResult, null, "switching machines clears the previous machine's test result");
  const sel = machineSelectHTML(t.host.innerHTML);
  assert.match(sel, /<option value=""[^>]*selected/);

  await click(t.listeners, "data-sm-fetch-models");
  await click(t.listeners, "data-sm-test");

  const fetchCall = t.calls.find((c) => c.url === "/api/ext/small-model/fetch-models");
  const testCall = t.calls.find((c) => c.url === "/api/ext/small-model/test");
  // Strict equality: "" means hub, not undefined or the previous node.
  assert.equal(fetchCall.body.machine, "");
  assert.equal(testCall.body.machine, "");
});

test("switching to another node makes fetch and test send the same node id", async () => {
  const t = setup();
  await t.ctrl.refresh(true);

  await changeMachine(t.listeners, "node-b");
  assert.equal(t.ctrl.state.machine, "node-b");

  await click(t.listeners, "data-sm-fetch-models");
  await click(t.listeners, "data-sm-test");

  const fetchCall = t.calls.find((c) => c.url === "/api/ext/small-model/fetch-models");
  const testCall = t.calls.find((c) => c.url === "/api/ext/small-model/test");
  assert.equal(fetchCall.body.machine, "node-b");
  assert.equal(testCall.body.machine, "node-b");
  assert.equal(fetchCall.body.machine, testCall.body.machine);
});

test("saving the provider never includes machine and keeps the proxy body untouched", async () => {
  const t = setup();
  await t.ctrl.refresh(true);
  await changeMachine(t.listeners, "node-b");

  await click(t.listeners, "data-sm-save");

  assert.equal(t.savedBodies.length, 1);
  assert.equal(Object.prototype.hasOwnProperty.call(t.savedBodies[0], "machine"), false,
    "machine is an action-scoped choice and must not be persisted with the provider");
  assert.equal(t.savedBodies[0].proxy_url, "http://127.0.0.1:7890");
  assert.equal(t.savedBodies[0].base_url, "https://api.example.invalid/v1");
});

test("default_machine is read from the response, never hardcoded to node-a", async () => {
  const alpha = { id: "node-alpha", name: "alpha-builder", os: "linux/arm64", agents: [], local: false, online: true };
  const t = setup({ defaultMachine: "node-alpha", machineList: [hub, alpha] });
  await t.ctrl.refresh(true);

  assert.equal(t.ctrl.state.machine, "node-alpha");
  const sel = machineSelectHTML(t.host.innerHTML);
  assert.match(sel, /<option value="node-alpha"[^>]*selected/);
  assert.ok(sel.includes("alpha-builder"));
  assert.ok(!sel.includes('<option value="node-a"'), "unrelated machines must not be fabricated");
});

test("a refresh keeps the user's current choice; a fresh controller still uses default_machine", async () => {
  const t = setup();
  await t.ctrl.refresh(true);
  assert.equal(t.ctrl.state.machine, "node-a");

  await changeMachine(t.listeners, "node-b");
  await t.ctrl.refresh(true);
  assert.equal(t.ctrl.state.machine, "node-b", "reload must preserve the user's choice");

  const fresh = setup();
  await fresh.ctrl.refresh(true);
  assert.equal(fresh.ctrl.state.machine, "node-a", "first load uses default_machine");
});

test("an offline default machine stays in the picker as the kept selection", async () => {
  const offlineNode = { ...nodeA, online: false };
  const t = setup({ defaultMachine: "node-a", machineList: [hub, offlineNode, nodeB] });
  await t.ctrl.refresh(true);

  assert.equal(t.ctrl.state.machine, "node-a");
  const sel = machineSelectHTML(t.host.innerHTML);
  assert.match(sel, /<option value="node-a"[^>]*data-dot="offline"[^>]*>/);
  assert.ok(sel.includes("离线"));
});

test("English copy explains the fetch/test scope and source-extension routing", async () => {
  const t = setup({ lang: "en" });
  await t.ctrl.refresh(true);

  assert.ok(t.host.innerHTML.includes("Fetch / test machine"));
  assert.ok(t.host.innerHTML.includes("Only decides which computer runs Fetch models and Test connection."));
  // The apostrophe is escaped by the panel's esc() helper.
  assert.ok(t.host.innerHTML.includes("follow the source extension&#39;s selected machine."));
});

test("renderPanel without machines still renders a hub-only picker and requests send empty machine", () => {
  const { collieSmallModel } = loadEnv("zh");
  const draft = collieSmallModel.makeDraftProvider(provider);
  const html = collieSmallModel.renderPanel({ providers: [draft], draft, machines: [] });
  const sel = machineSelectHTML(html);
  assert.match(sel, /<option value=""[^>]*selected/);
  assert.ok(sel.includes("hub"));
});

test("a new provider uses the generic label only as a placeholder and submits an empty name", async () => {
  const t = setup();
  await t.ctrl.refresh(true);
  await click(t.listeners, "data-sm-new");

  const nameInput = t.host.innerHTML.match(/<input data-sm-field="name"[^>]*>/)?.[0] || "";
  assert.equal(t.ctrl.state.draft.name, "");
  assert.ok(nameInput.includes('value=""'), nameInput);
  assert.ok(nameInput.includes('placeholder="自定义提供方"'), nameInput);

  await click(t.listeners, "data-sm-save");
  assert.equal(t.savedBodies.length, 1);
  assert.equal(t.savedBodies[0].name, "", "the placeholder must never become a submitted name");
  assert.equal(t.ctrl.state.draft.isNew, true, "the required-name API error must not be mocked as a success");
});

test("saved placeholder labels load as empty names in either language and submit empty names", async () => {
  for (const lang of ["zh", "en"]) {
    const { collieSmallModel } = loadEnv(lang);
    const placeholder = lang === "en" ? "Custom provider" : "自定义提供方";
    for (const storedName of ["自定义提供方", "Custom provider", " 自定义提供方 "]) {
      const legacy = { ...provider, name: storedName };
      const draft = collieSmallModel.makeDraftProvider(legacy);
      const html = collieSmallModel.renderPanel({ providers: [legacy], draft });
      const nameInput = html.match(/<input data-sm-field="name"[^>]*>/)?.[0] || "";
      assert.equal(draft.name, "", `${lang}: ${storedName}`);
      assert.ok(nameInput.includes('value=""'), nameInput);
      assert.ok(nameInput.includes(`placeholder="${placeholder}"`), nameInput);
      assert.ok(html.includes('<span class="mt-si-title">sm_1</span>'), "an empty display name falls back to the provider id");
    }
  }

  const { collieSmallModel } = loadEnv("zh");
  for (const realName of ["网关 A", "自定义提供方 A", "Custom provider 2"]) {
    assert.equal(collieSmallModel.makeDraftProvider({ ...provider, name: realName }).name, realName);
    assert.equal(collieSmallModel.providerDisplayName({ ...provider, name: realName }), realName);
  }

  const t = setup({ initialProvider: { ...provider, name: "自定义提供方" } });
  await t.ctrl.refresh(true);
  await click(t.listeners, "data-sm-save");
  assert.equal(t.savedBodies.length, 1);
  assert.equal(t.savedBodies[0].name, "", "a legacy placeholder must stay empty on submit");
});

test("open model picker is not clipped by the card's overflow", () => {
  const css = readWeb("app-msg-triggers.css") + readWeb("app-automation.css");
  assert.match(css, /\.card\s*\{[^}]*overflow:\s*hidden/, "card still clips by default");
  assert.match(css, /\.card:has\(\.mt-msel-pop:not\(\[hidden\]\)\)\s*\{\s*overflow:\s*visible;?\s*\}/,
    "card holding an open model list must let the list overflow");
});
