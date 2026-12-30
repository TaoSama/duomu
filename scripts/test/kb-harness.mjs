import { readFileSync } from "node:fs";
import vm from "node:vm";

export const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

export function makeI18n() {
  const zh = new Map(), en = new Map();
  return {
    add(dict) {
      for (const [k, pair] of Object.entries(dict)) {
        zh.set(k, pair[0]); en.set(k, pair[1]);
      }
    },
    t(key, vars, fallback) {
      const v = en.get(key) ?? fallback;
      if (typeof v === "string" && vars) return v.replace(/\{(\w+)\}/g, (_, m) => String(vars[m] ?? ""));
      return v;
    },
    isEn: () => true,
    applyDOM() {},
  };
}

export function makeEl(id) {
  return {
    id, innerHTML: "", hidden: false, textContent: "", dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
    setAttribute(k, v) { this[k] = String(v); },
    getAttribute(k) { return this[k] ?? null; },
    addEventListener() {}, append() {}, remove() {}, replaceWith() {},
    querySelector: () => null, querySelectorAll: () => [], focus() {},
    closest: () => null, contains: () => true, isConnected: true,
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 0, height: 0 }),
    scrollLeft: 0, scrollTop: 0, clientWidth: 0, clientHeight: 0,
  };
}

// Loads every KB module against one shared registry, mirroring app-modules.js.
// opts.timers lets a test inject deterministic fake timers for poll loops.
export function harness(sup = { kb: true, kb_status: "on" }, opts = {}) {
  const calls = [];
  const hosts = new Map();
  const timers = opts.timers || { setTimeout, clearTimeout };
  const shared = {
    sup,
    autoTab: "inbox",
    view: "auto",
    esc: String,
    ico: (name) => `<i data-ico="${name}"></i>`,
    $: (sel) => {
      const id = sel.replace(/[#.]/g, "");
      if (!hosts.has(id)) hosts.set(id, makeEl(id));
      return hosts.get(id);
    },
    $$: () => [],
    store: { get: () => null, set() {} },
    api: async (path, opts) => { calls.push([path, opts]); return {}; },
    toast() {},
    ask: async () => true,
    location: { hash: "#/auto/kb" },
    replaceHash() {},
  };
  const historyBacks = [];
  // Document listeners, so a test can dispatch an event at a stand-in target.
  const listeners = {};
  const dispatch = (type, target, extra = {}) => {
    const ev = { type, target, stopPropagation() {}, preventDefault() {}, ...extra };
    for (const fn of listeners[type] || []) fn(ev);
    return ev;
  };
  const sandbox = {
    duomuApp: { register: (fn) => { modules.push(fn); } },
    addEventListener() {},
    document: {
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      createElement: () => makeEl("dynamic"), querySelectorAll: () => [], body: makeEl("body"),
    },
    globalThis: {},
    history: { state: {}, back() { historyBacks.push(1); } },
    location: shared.location,
    window: {},
    structuredClone: (v) => JSON.parse(JSON.stringify(v)),
    setTimeout: timers.setTimeout, clearTimeout: timers.clearTimeout, URLSearchParams, AbortController,
  };
  const modules = [];
  sandbox.globalThis.DuomuI18n = makeI18n();
  sandbox.window.duomuI18n = sandbox.globalThis.DuomuI18n;
  sandbox.window.duomuIcons = { svg: shared.ico, title: (_icon, label) => label };
  for (const file of ["i18n-kb.js", "machines.js", "ext.js", "kb-map-layout.js"]) vm.runInNewContext(readWeb(file), sandbox);
  for (const file of ["app-kb.js", "app-kb-library.js", "app-kb-detail.js", "app-kb-map.js", "app-kb-map-panel.js", "app-kb-map-topics.js", "app-kb-settings.js", "app-kb-placement.js", "app-kb-group.js", "app-kb-settings-page.js"]) {
    vm.runInNewContext(readWeb(file), sandbox);
  }
  for (const fn of modules) {
    const gen = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  }
  return { shared, calls, hosts, ext: sandbox.window.duomuExt, history: sandbox.history, historyBacks, dispatch, globals: sandbox.globalThis, document: sandbox.document };
}
