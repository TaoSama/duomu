import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeI18n(lang) {
  const messages = new Map();
  const listeners = [];
  return {
    add(dict) { for (const [k, pair] of Object.entries(dict)) messages.set(k, pair); },
    onChange(fn) { listeners.push(fn); },
    setLang(next) { lang = next; for (const fn of listeners) fn({ lang }); },
    t(key, vars, fallback) {
      const v = messages.get(key)?.[lang === "en" ? 1 : 0] ?? fallback;
      if (typeof v === "string" && vars) return v.replace(/\{(\w+)\}/g, (_, m) => String(vars[m] ?? ""));
      return v;
    },
    isEn: () => lang === "en",
    applyDOM() {},
  };
}

export function makeEl(id) {
  return {
    id, innerHTML: "", hidden: false, value: "", dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = String(v); },
    getAttribute(k) { return this.attrs[k] ?? null; },
    addEventListener() {}, append() {}, remove() {}, replaceWith() {},
    querySelector: () => null, querySelectorAll: () => [], focus() {}, closest: () => null,
    contains: () => true, isConnected: true,
  };
}

export function rulesFixture({ schedule = () => 0, lang = "en" } = {}) {
  const calls = [];
  const hosts = new Map();
  const ruleDays = [];
  const listeners = { click: [], change: [], keydown: [] };
  const shared = {
    sup: { kb: true, kb_status: "on" },
    autoTab: "hooks",
    view: "auto",
    esc: String,
    ico: (name) => `<i data-ico="${name}"></i>`,
    $: (sel) => {
      const id = sel.replace(/[#.]/g, "");
      if (!hosts.has(id)) hosts.set(id, makeEl(id));
      return hosts.get(id);
    },
    $$: (sel) => sel === "[data-kb-rule-days]" ? ruleDays : [],
    store: { get: () => null, set() {} },
    toast() {},
    ask: async () => true,
    location: { hash: "#/auto/hooks/ext/kb" },
    replaceHash() {},
  };
  const history = { state: {}, back() {} };
  const sandbox = {
    duomuApp: { register: (fn) => { modules.push(fn); } },
    addEventListener() {},
    document: {
      addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
      createElement: () => makeEl("dynamic"), body: makeEl("body"),
    },
    globalThis: {},
    history,
    location: shared.location,
    window: {},
    structuredClone: (v) => JSON.parse(JSON.stringify(v)),
    setTimeout: schedule, clearTimeout, URLSearchParams,
  };
  const modules = [];
  sandbox.globalThis.DuomuI18n = makeI18n(lang);
  sandbox.window.duomuI18n = sandbox.globalThis.DuomuI18n;
  sandbox.window.duomuIcons = { svg: shared.ico };
  for (const file of ["i18n-kb.js", "machines.js", "ext.js", "kb-map-layout.js"]) vm.runInNewContext(readWeb(file), sandbox);
  for (const file of ["app-kb.js", "app-kb-library.js", "app-kb-detail.js", "app-kb-map.js", "app-kb-map-panel.js", "app-kb-map-topics.js", "app-kb-settings.js", "app-kb-placement.js", "app-kb-group.js", "app-kb-settings-page.js"]) {
    vm.runInNewContext(readWeb(file), sandbox);
  }
  for (const fn of modules) {
    const gen = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  }
  shared.api = async (path, opts) => {
    calls.push([path, opts]);
    if (path === "/api/super/kb/rules") {
      if (opts?.body) return { kb_rules: { ...opts.body.kb_rules, version: opts.body.version + 1 } };
      return { kb_rules: {
        version: 2,
        chat_layers: [["mentions", "mine"], ["dm"], ["group"], ["bot"], ["official"], ["muted"], ["topic_group"], ["collapsed"], ["done"]],
        doc_layers: [["mentions", "comment_mentions"], ["authored"], ["viewed"]],
        chat_rules: {
          mentions: { enabled: true, include_all: true }, mine: { enabled: true, context: 50 },
          dm: { enabled: true }, group: { enabled: false }, bot: { enabled: false },
          official: { enabled: false }, muted: { enabled: false }, topic_group: { enabled: false },
          collapsed: { enabled: false }, done: { enabled: false },
        },
        doc_rules: { mentions: { enabled: true }, comment_mentions: { enabled: true }, authored: { enabled: true }, viewed: { enabled: true } },
        overrides: [{ source: "ext:larkx", ref: "sample-chat", mode: "keep", days: 0 }],
        retention: { text_days: 365, attachment_days: 30 },
      } };
    }
    if (path === "/api/super/kb/group") return { enabled: false, version: 0, block: [] };
    if (path === "/api/super/kb/settings") {
      return { settings: { enabled: true, version: 1, auto_fade: true, provider_id: "", model: "" }, status: "on" };
    }
    return {};
  };
  const click = (button) => {
    const b = { setAttribute() {}, getAttribute: () => null, dataset: {}, ...button };
    const ev = { target: { closest: (sel) => (sel === "button" ? b : null) } };
    for (const fn of listeners.click) fn(ev);
    return b;
  };
  const change = (target) => {
    for (const fn of listeners.change) fn({ target });
  };
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  const panel = shared.$("#kb-panel-mount");
  panel.querySelector = (selector) => shared.$(selector);
  for (const selector of ["#kb-model-card", "#kb-placement", "#kb-group-card"]) {
    shared.$(selector).querySelector = (child) => shared.$(child);
  }
  return { shared, i18n: sandbox.globalThis.DuomuI18n, calls, hosts, history, click, change, ruleDays, settle, panel };
}
