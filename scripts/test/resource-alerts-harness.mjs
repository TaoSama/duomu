// Shared VM harness for web/app-resource-alerts.js unit tests.
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

export const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const modelSource = readWeb("top-alert-model.js");
const recoverySource = readWeb("router-recovery.js");
const alertsSource = readWeb("app-resource-alerts.js");
const esc = (value) => String(value ?? "").replace(/[&<>"']/g, (c) => ({
  "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
}[c]));

export function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

export function loadAlerts(options = {}) {
  const dockSyncs = [];
  const toasts = [];
  const busyCalls = [];
  const apiCalls = [];
  const storage = options.storage ?? makeStorage();
  const bar = {
    hidden: true,
    htmlSets: 0,
    _html: "",
    children: 0,
    listeners: {},
    get innerHTML() { return this._html; },
    set innerHTML(value) { this._html = value; this.htmlSets++; },
    replaceChildren() { this.children++; this._html = ""; },
    addEventListener(type, fn) { this.listeners[type] = fn; },
    querySelector() { return null; },
  };
  const recallBtn = {
    hidden: true,
    innerHTML: "",
    classes: new Set(),
    attrs: new Map(),
    classList: {
      toggle(c, on) { if (on) recallBtn.classes.add(c); else recallBtn.classes.delete(c); },
      remove(...cs) { cs.forEach((c) => recallBtn.classes.delete(c)); },
    },
    setAttribute(k, v) { this.attrs.set(k, v); },
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    replaceChildren() { this.innerHTML = ""; },
    addEventListener() {},
  };
  const i18nSource = readWeb("i18n.js");
  const i18nServerSource = readWeb("i18n-server.js");
  let connectCalls = 0;
  const shared = {
    $: (selector) => (selector === "#resource-alert-bar" ? bar : selector === "#top-alert-recall-btn" ? recallBtn : null),
    esc,
    ico: (name) => `<svg class="ico" data-ico="${name}"></svg>`,
    tx: (key, zh, vars) => String(zh).replace(/\{(\w+)\}/g, (_, name) => vars?.[name] ?? ""),
    AGENT_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]],
    aliasKind: (k) => (k === "agy" ? "antigravity" : k),
    sseDisconnected: Boolean(options.sseDisconnected),
    connect: () => { connectCalls++; },
    sup: {
      live: options.live !== undefined ? options.live : true,
      resource_alerts: options.alerts ?? [],
      router: options.router ?? {},
    },
    taskDock: { syncPanel: () => dockSyncs.push(Date.now()) },
    api: async (url, opts) => {
      apiCalls.push({ url, opts });
      if (options.apiError) throw options.apiError;
      return { ok: true, muted_until: options.mutedUntil ?? new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString() };
    },
    busy: (button, on) => {
      busyCalls.push({ button, on });
      if (on) button.setAttribute?.("aria-busy", "true");
      else button.removeAttribute?.("aria-busy");
    },
    toast: (message) => toasts.push(message),
  };
  let iterator;
  const sandbox = {
    window: {},
    console,
    Date,
    Promise,
    performance: { timeOrigin: options.timeOrigin ?? Date.now() },
    setTimeout,
    clearTimeout,
    localStorage: storage,
    DuomuI18n: {
      getLang: () => options.lang ?? "zh",
      isEn: () => (options.lang ?? "zh") === "en",
      t: (key, vars) => [key, vars && Object.values(vars).join(",")].filter(Boolean).join(" "),
      localizeAlertText: (s) => s,
    },
    duomuApp: { register: (gen) => { iterator = gen(shared); } },
  };
  sandbox.globalThis = sandbox;
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  if (options.realI18n) {
    storage.setItem("duomu.lang", JSON.stringify(options.lang ?? "zh"));
    vm.runInContext(i18nSource, sandbox);
    vm.runInContext(readWeb("i18n-chat.js"), sandbox);
    vm.runInContext(readWeb("i18n-automation.js"), sandbox);
    vm.runInContext(readWeb("i18n-ext.js"), sandbox);
    vm.runInContext(i18nServerSource, sandbox);
    shared.tx = (key, zh, vars) => sandbox.DuomuI18n.t(key, vars) ?? String(zh);
  }
  vm.runInContext(recoverySource, sandbox);
  vm.runInContext(modelSource, sandbox);
  vm.runInContext(alertsSource, sandbox);
  const exported = iterator.next().value;
  iterator.next();

  const clickTarget = async (selectorMatch, dataset = {}, props = {}) => {
    const button = {
      disabled: false,
      dataset,
      attrs: new Map(),
      setAttribute(k, v) { this.attrs.set(k, v); },
      removeAttribute(k) { this.attrs.delete(k); },
      getAttribute(k) { return this.attrs.get(k) ?? null; },
      ...props,
    };
    const event = {
      stopPropagation() {},
      target: {
        closest: (selector) => (selector.split(",").map((s) => s.trim()).includes(selectorMatch) ? button : null),
      },
    };
    await bar.listeners.click(event);
    return button;
  };
  return {
    exported, shared, bar, recallBtn, storage, dockSyncs, toasts, busyCalls, apiCalls,
    model: sandbox.window.duomuTopAlerts,
    i18n: sandbox.DuomuI18n,
    get connectCalls() { return connectCalls; },
    clickMute: (id) => clickTarget("[data-resource-mute]", { resourceMute: id }),
    clickDismiss: (id) => clickTarget("[data-resource-dismiss]", { resourceDismiss: id, taDismiss: id }),
    clickReconnect: () => clickTarget("[data-ta-reconnect]", {}),
    clickSnoozeOpen: (id) => clickTarget("[data-ta-snooze-open]", { taSnoozeOpen: id }),
    clickSnoozeCancel: () => clickTarget("[data-ta-snooze-cancel]"),
    clickSnoozePick: (id, dur) => clickTarget("[data-ta-pick]", { itemId: id, taPick: dur }),
  };
}

export const alert = (over = {}) => ({
  id: "ra-1", dismiss_id: "ra-1", machine_id: "hub", kind: "resource_critical", severity: "danger",
  summary: "hub 资源危险（已暂停新派活）", reason: "内存 6%", ...over,
});
