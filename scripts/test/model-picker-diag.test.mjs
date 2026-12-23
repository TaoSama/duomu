import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function loadAppModules({ lang = "zh" } = {}) {
  const registered = [];
  const storage = new Map([["duomu.lang", JSON.stringify(lang)]]);
  const pickPop = {
    className: "pick-pop",
    hidden: true,
    innerHTML: "",
    style: { cssText: "" },
    children: [],
    classList: { toggle() {} },
    setAttribute() {},
    querySelector() { return null; },
    querySelectorAll() { return []; },
    addEventListener() {},
    closest() { return null; },
  };
  const pickBack = { className: "pick-back", hidden: true, addEventListener() {} };
  const doc = {
    documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} },
    body: { append() {} },
    activeElement: null,
    createElement(tag) {
      if (tag === "div" && !doc._popMade) { doc._popMade = true; return pickPop; }
      if (tag === "div" && !doc._backMade) { doc._backMade = true; return pickBack; }
      return { className: "", hidden: true, style: {}, setAttribute() {}, addEventListener() {}, querySelector() { return null; } };
    },
    addEventListener() {},
  };
  const stubEl = () => ({ addEventListener() {}, focus() {}, scrollIntoView() {} });
  const shared = {
    $: (sel) => (sel === "#t-machine" || sel === "#t-kind" || sel === "#t-effort" ? stubEl() : null),
    $$: () => [],
    esc: (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c])),
    narrow: () => false,
    trackOverlay() {},
    untrackOverlay() {},
    closeAttach() {},
    syncPick() {},
    shortKind: (k) => (k === "antigravity" ? "agy" : k),
    AGENT_KINDS: [["claude", "Claude Code"], ["codex", "Codex"], ["agy", "Antigravity"]],
    KIND_LABEL: { claude: "claude", codex: "codex", agy: "antigravity" },
    AGENT_LABEL: { claude: "Claude Code", codex: "Codex", agy: "Antigravity" },
    autoInflight: {},
    api: async () => ({ kind: "agy", models: [], efforts: [], stale: true }),
    openPick: (...args) => shared._openPick(...args),
  };
  const ctx = vm.createContext({
    console,
    setTimeout,
    clearTimeout,
    URLSearchParams,
    Map,
    Set,
    Promise,
    Date,
    Math,
    JSON,
    Object,
    Array,
    RegExp,
    Proxy,
    requestAnimationFrame: (fn) => fn(),
    localStorage: {
      getItem: (k) => storage.get(k) ?? null,
      setItem: (k, v) => storage.set(k, String(v)),
    },
    window: { innerWidth: 1280, innerHeight: 800, addEventListener() {} },
    innerWidth: 1280,
    innerHeight: 800,
    addEventListener() {},
    MutationObserver: class { observe() {} disconnect() {} },
    document: doc,
    duomuIcons: { svg: () => "" },
    duomuApp: {
      register(genFn) {
        registered.push(genFn);
      },
    },
  });
  ctx.globalThis = ctx;

  for (const rel of ["web/i18n.js", "web/i18n-core.js", "web/app-pickers.js", "web/app-model-pickers.js"]) {
    const code = readFileSync(new URL("../../" + rel, import.meta.url), "utf8");
    vm.runInContext(code, ctx, { filename: rel });
  }
  for (const genFn of registered) {
    const g = genFn(shared);
    const first = g.next();
    if (first.value) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(first.value));
    g.next();
  }
  shared._openPick = shared.openPick;
  return { ctx, shared, pickPop };
}

function makeSelect() {
  return {
    isConnected: true,
    children: [],
    options: [],
    selectedOptions: [],
    dataset: {},
    disabled: false,
    hidden: false,
    _pick: {
      setAttribute() {},
      getBoundingClientRect: () => ({ left: 20, top: 20, bottom: 52, width: 140 }),
    },
    closest() { return null; },
  };
}

test("app-pickers shows specific ZH and EN diagnostics for model probe error codes", () => {
  const cjk = /[\u4e00-\u9fff]/;
  for (const lang of ["zh", "en"]) {
    const { shared, pickPop } = loadAppModules({ lang });
    const sel = makeSelect();

    for (const [code, zhExpect, enExpect] of [
      ["auth_required", "未登录", "Not signed in"],
      ["network_error", "代理", "proxy"],
      ["not_installed", "Agent CLI", "Agent CLI"],
      ["command_failed", "探测命令", "probe command"],
    ]) {
      shared.setModelRetry(sel, { stale: true, cached: false, error_code: code }, () => {});
      shared.openPick(sel);
      assert.match(pickPop.innerHTML, /data-model-retry/);
      if (lang === "zh") {
        assert.ok(pickPop.innerHTML.includes(zhExpect), `zh ${code}: ${pickPop.innerHTML}`);
      } else {
        assert.ok(pickPop.innerHTML.toLowerCase().includes(enExpect.toLowerCase()), `en ${code}: ${pickPop.innerHTML}`);
        assert.equal(cjk.test(pickPop.innerHTML), false, `Chinese leaked into EN picker for ${code}: ${pickPop.innerHTML}`);
      }
    }

    // Cached + error_code shows both diagnosis and cached note without CJK leak in EN.
    shared.setModelRetry(sel, { stale: true, cached: true, error_code: "network_error" }, () => {});
    shared.openPick(sel);
    if (lang === "zh") {
      assert.ok(pickPop.innerHTML.includes("正显示上次可用的模型"), pickPop.innerHTML);
      assert.ok(pickPop.innerHTML.includes("代理"), pickPop.innerHTML);
    } else {
      assert.ok(pickPop.innerHTML.includes("Showing last available models"), pickPop.innerHTML);
      assert.ok(pickPop.innerHTML.toLowerCase().includes("proxy"), pickPop.innerHTML);
      assert.equal(cjk.test(pickPop.innerHTML), false, `Chinese leaked into EN cached picker: ${pickPop.innerHTML}`);
    }

    // Without error_code preserves existing generic retry subtitle.
    shared.setModelRetry(sel, { stale: true, cached: false }, () => {});
    shared.openPick(sel);
    if (lang === "zh") {
      assert.ok(pickPop.innerHTML.includes("没读到模型列表"), pickPop.innerHTML);
    } else {
      assert.ok(pickPop.innerHTML.includes("Could not load model list"), pickPop.innerHTML);
      assert.equal(cjk.test(pickPop.innerHTML), false);
    }
  }
});
