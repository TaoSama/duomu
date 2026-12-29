// Unit tests for Option A directory quick-create ([+] [···]), prefilled
// launcher directory mode, flat shadowless button styles, and zh/en i18n keys.
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";

const readWeb = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

function loadProjects(storeSeed = {}, rowsSeed = [], extras = {}) {
  const saved = JSON.parse(JSON.stringify(storeSeed));
  const sideFold = JSON.parse(JSON.stringify(storeSeed.sideFold || {}));
  const shared = {
    store: {
      get: (k, d) => (k in saved ? JSON.parse(JSON.stringify(saved[k])) : d),
      set: (k, v) => { saved[k] = JSON.parse(JSON.stringify(v)); },
    },
    $: () => null,
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    reEsc: (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    renderSessions() {},
    toast() {},
    busy() {},
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    shortKind: (k) => (k === "antigravity" ? "agy" : k || ""),
    SIDE_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"], ["term", "终端"]],
    sessionGlyph: (k) => `<i>${k}</i>`,
    repoOf: (p) => String(p || "").replace(/\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/.+$/, ""),
    base: (p) => String(p || "").split("/").filter(Boolean).pop() || "",
    tilde: (p) => String(p || "").replace(/^\/home\/[^/]+/, "~"),
    highlightSide: (s) => String(s ?? ""),
    machineName: (id) => id || "local",
    machineOnline: (id) => id !== "down",
    machineColor: () => "",
    searchFold: {},
    FOLDER_SVG: '<svg class="gico"></svg>',
    sideAllRows: rowsSeed,
    sideVisibleRows: rowsSeed,
    sideFold,
    state: { machines: [{ id: "", name: "local", online: true }, { id: "devbox", name: "devbox", online: true }] },
    launchProjectKey: "",
    ...extras,
  };
  let register;
  const fakeI18n = { t: (_key, _vars, fallback) => fallback };
  vm.runInNewContext(readWeb("app-sidebar-projects.js"), {
    duomuApp: { register: (fn) => { register = fn; } },
    globalThis: { DuomuI18n: fakeI18n },
  });
  const gen = register(shared);
  const api = gen.next().value;
  gen.next();
  shared.projectLabelOf = api.projectLabelOf;
  shared.rowProjectKey = api.rowProjectKey;
  return { api, shared };
}

test("project group renders Option A 2-key [+] and [···] without legacy pin/archive buttons", () => {
  const { api, shared } = loadProjects();
  const group = {
    key: "devbox\n/home/dev/collie",
    machine: "devbox",
    label: "collie",
    rootPath: "/home/dev/collie",
    title: "~/collie",
    pinned: false,
    rows: [{ id: "p1", rank: 1, kind: "claude", cwd: "/home/dev/collie", machine: "devbox", html: "<li>r1</li>" }],
    rootRows: [{ id: "p1", rank: 1, kind: "claude", cwd: "/home/dev/collie", machine: "devbox", html: "<li>r1</li>" }],
    derivedRows: [],
  };
  const ctx = { query: "", rows: group.rows, sideFold: {}, foldOf: (_k, d) => d, endedRank: 5, extAll: false, recentN: 5 };
  const html = api.renderProjectGroup(group, ctx);
  assert.match(html, /data-proj-add="devbox\n\/home\/dev\/collie"/);
  assert.match(html, /data-proj-more="devbox\n\/home\/dev\/collie"/);
  assert.match(html, /aria-haspopup="dialog" aria-expanded="false"/);
  assert.match(html, /aria-haspopup="menu" aria-expanded="false"/);
  assert.doesNotMatch(html, /data-proj-pin=/);
  assert.doesNotMatch(html, /data-proj-archive=/);
  assert.doesNotMatch(html, /class="proj-pin-flag"/);

  // Active launcher highlights [+] and sets aria-expanded="true".
  shared.launchProjectKey = group.key;
  const activeHtml = api.renderProjectGroup({ ...group, pinned: true }, ctx);
  assert.match(activeHtml, /class="proj-pin-flag"/, "pinned project shows inline pin flag without adding a 3rd button");
  assert.match(activeHtml, /class="proj-act-btn on" data-proj-add="devbox\n\/home\/dev\/collie" aria-haspopup="dialog" aria-expanded="true"/);
  const btnMatches = activeHtml.match(/class="proj-act-btn\b/g) || [];
  assert.equal(btnMatches.length, 2, "pinned project keeps exactly 2 action buttons");
});

test("i18n-sessions.js defines all Option A directory quick-create keys in zh and en without CJK leakage in en", () => {
  const src = readWeb("i18n-sessions.js");
  const table = {};
  vm.runInNewContext(src, {
    globalThis: { DuomuI18n: { add: (obj) => { Object.assign(table, obj); } } },
  });
  const requiredKeys = [
    "side.newInProject",
    "side.projectMore",
    "side.projectActions",
    "side.projectPinnedFlag",
    "side.projectPinned",
    "side.projectUnpinned",
    "launch.editDir",
    "launch.lockDir",
    "launch.machineOffline",
  ];
  for (const key of requiredKeys) {
    const pair = table[key];
    assert.ok(Array.isArray(pair) && pair.length === 2, `${key} has [zh, en] entry`);
    assert.ok(typeof pair[0] === "string" && pair[0].length > 0, `zh has ${key}`);
    assert.ok(typeof pair[1] === "string" && pair[1].length > 0, `en has ${key}`);
    assert.equal(/[\u4e00-\u9fff]/.test(pair[1]), false, `en ${key} has zero CJK characters: ${pair[1]}`);
  }
});

test("CSS enforces flat shadowless [+] [···] and sibling icon buttons and hides [+] in status view", () => {
  const projectsCss = readWeb("app-sidebar-projects.css");
  const appCss = readWeb("app.css");
  const readerCss = readWeb("app-reader.css");

  assert.match(projectsCss, /\.side\[data-side-view="status"\] \.proj-act-btn\[data-proj-add\] \{ display: none !important; \}/);
  assert.match(projectsCss, /\.proj-act-btn \{[^}]*background: transparent;[^}]*box-shadow: none;/);
  assert.doesNotMatch(projectsCss, /\.proj-act-btn\[data-proj-add\]::before/, "no grey pill pseudo-element behind [+]");
  assert.doesNotMatch(projectsCss, /\.proj-act-btn\.on\s*\{[^}]*var\(--accent\)/, "no solid black fill on active project action");
  assert.match(appCss, /\.icon-btn \{[^}]*box-shadow: none;[^}]*filter: none;[^}]*text-shadow: none;/);
  assert.match(readerCss, /\.dir \.icon-btn \{[^}]*box-shadow: none;/);
  assert.match(readerCss, /\.locked-dir-bar \{/);
  assert.match(readerCss, /\.toast:not\(\.has-act\) \{ pointer-events: none; \}/);
});

test("app-launcher directory mode locks directory bar, toggles edit/collapse, handles shell switch and i18n change", () => {
  function mkEl(tag = "div", extras = {}) {
    const attrs = new Map();
    const listeners = {};
    const cls = new Set();
    return {
      tagName: tag.toUpperCase(),
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      innerHTML: "",
      title: "",
      open: false,
      checked: false,
      dataset: {},
      style: { setProperty() {}, removeProperty() {} },
      classList: {
        add: (...a) => a.forEach((x) => cls.add(x)),
        remove: (...a) => a.forEach((x) => cls.delete(x)),
        toggle: (x, on) => (on === undefined ? (cls.has(x) ? cls.delete(x) : cls.add(x)) : (on ? cls.add(x) : cls.delete(x))),
        contains: (x) => cls.has(x),
      },
      setAttribute: (k, v) => attrs.set(k, String(v)),
      getAttribute: (k) => attrs.get(k) ?? null,
      addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); },
      dispatch: (type, ev = {}) => { for (const fn of listeners[type] || []) fn(ev); },
      focus() {},
      closest: () => null,
      querySelector: () => null,
      scrollIntoView() {},
      ...extras,
    };
  }

  let lang = "zh";
  const dict = {
    zh: { "launch.editDir": "修改", "launch.lockDir": "收起", "launch.open": "打开", "menu.start": "启动", "pane.defaultModel": "默认模型", "mach.default": "默认", "pane.agentOwn": "agent 自己的设置", "pane.agentDecides": "agent 自己定" },
    en: { "launch.editDir": "Edit", "launch.lockDir": "Collapse", "launch.open": "Open", "menu.start": "Start", "pane.defaultModel": "Default model", "mach.default": "Default", "pane.agentOwn": "Agent default", "pane.agentDecides": "Agent decides" },
  };
  const onChangeHandlers = [];
  const fakeI18n = {
    getLang: () => lang,
    t: (k, _v, fb) => dict[lang]?.[k] ?? fb ?? k,
    onChange: (fn) => onChangeHandlers.push(fn),
  };

  const agentCard = mkEl("label", { querySelector: () => mkEl("small", { textContent: "claude" }) });
  const shellCard = mkEl("label", { querySelector: () => mkEl("small", { textContent: "shell" }) });
  const claudeRadio = mkEl("input", { value: "claude", checked: true, closest: () => agentCard });
  const shellRadio = mkEl("input", { value: "shell", checked: false, closest: () => shellCard });
  const agentField = mkEl("div");
  const els = {
    "#launch": mkEl("dialog", {
      showModal() { this.open = true; },
      close() { this.open = false; this.dispatch("close"); },
    }),
    "#launch-form": mkEl("form"),
    "#launch-note": mkEl("p"),
    "#l-locked-dir-field": mkEl("div"),
    "#l-locked-dir-name": mkEl("span"),
    "#l-locked-dir-machine": mkEl("span"),
    "#l-locked-dir-path": mkEl("span"),
    "#l-locked-dir-edit": mkEl("button"),
    "#l-machine-field": mkEl("div"),
    "#l-machine": mkEl("select"),
    "#l-cwd-field": mkEl("div"),
    "#l-cwd": mkEl("input"),
    "#l-name": mkEl("input"),
    "#l-prompt": mkEl("textarea"),
    "#l-model": mkEl("select"),
    "#l-effort": mkEl("select"),
    "#l-alias": mkEl("select"),
    "#launch-go": mkEl("button"),
    "#launch-error": mkEl("p"),
    "#new-btn": mkEl("button"),
    "#recent": mkEl("div"),
    "#dirs": mkEl("ul"),
    "#dir-up": mkEl("button"),
  };

  let renderCalls = 0;
  const storeData = {};
  const shared = {
    $: (sel) => {
      if (sel === "input[name=kind]:checked") return [claudeRadio, shellRadio].find((r) => r.checked) || null;
      if (sel.startsWith("input[name=kind][value=")) return sel.includes("shell") ? shellRadio : claudeRadio;
      return els[sel] || null;
    },
    $$: (sel) => {
      if (sel === "input[name=kind]") return [claudeRadio, shellRadio];
      if (sel === "#launch .agent-only") return [agentField];
      return [];
    },
    store: {
      get: (k, d) => (k in storeData ? storeData[k] : d),
      set: (k, v) => { storeData[k] = v; },
    },
    esc: (s) => String(s ?? ""),
    base: (p) => String(p || "").split("/").filter(Boolean).pop() || "",
    tilde: (p) => String(p || "").replace(/^\/home\/dev/, "~"),
    machineChoices: () => [{ id: "", name: "local" }, { id: "devbox", name: "devbox" }],
    machineOptions: () => "<option value='devbox'>devbox</option>",
    machineOnline: () => true,
    machineName: (id) => id || "local",
    machineColor: () => "#2563eb",
    shortKind: (k) => k,
    AGENT_LABEL: { claude: "Claude" },
    EFFORT_LABEL: {},
    modelsFor: async () => ({ models: [], default: "" }),
    aliasesOn: async () => [],
    aliasesOfKind: () => [],
    keptAlias: () => "",
    aliasOpts: () => "",
    followAlias: () => false,
    setModelRetry() {},
    syncPick() {},
    modelOption: () => null,
    effortsOf: () => [],
    defaultEffortOf: () => "",
    aliasUsesOtherCodexConfig: () => false,
    api: async () => ({ dirs: [] }),
    prefs: { notify: () => false },
    state: { machines: [{ id: "", name: "local", online: true }, { id: "devbox", name: "devbox", online: true }] },
    renderSessions: () => { renderCalls++; },
    closeProjMore() {},
    closeCtx() {},
    closePick() {},
  };

  let register;
  vm.runInNewContext(readWeb("app-launcher.js"), {
    duomuApp: { register: (fn) => { register = fn; } },
    globalThis: { DuomuI18n: fakeI18n },
    window: {},
    document: { querySelector: () => null },
    setTimeout,
    clearTimeout,
    Event: class { constructor(t) { this.type = t; } },
  });
  const gen = register(shared);
  const api = gen.next().value;
  gen.next();

  // Open in directory mode.
  api.openLauncher({
    machine: "devbox",
    cwd: "/home/dev/collie",
    projectKey: "devbox\n/home/dev/collie",
    projectLabel: "collie",
  });
  assert.equal(els["#launch"].open, true);
  assert.equal(api.launchProjectKey, "devbox\n/home/dev/collie");
  assert.equal(els["#launch-note"].hidden, true);
  assert.equal(els["#l-locked-dir-field"].hidden, false);
  assert.equal(els["#l-cwd-field"].hidden, true);
  assert.equal(els["#l-machine-field"].hidden, true);
  assert.equal(els["#l-locked-dir-name"].textContent, "collie");
  assert.equal(els["#l-locked-dir-path"].textContent, "~/collie");
  assert.equal(els["#l-locked-dir-edit"].textContent, "修改");
  assert.equal(els["#l-locked-dir-edit"].getAttribute("aria-expanded"), "false");
  assert.equal(els["#launch-go"].textContent, "启动");
  assert.equal(agentField.hidden, false);
  assert.ok(renderCalls >= 1);

  // Toggle edit/collapse.
  els["#l-locked-dir-edit"].dispatch("click");
  assert.equal(els["#l-cwd-field"].hidden, false);
  assert.equal(els["#l-machine-field"].hidden, false);
  assert.equal(els["#l-locked-dir-edit"].textContent, "收起");
  assert.equal(els["#l-locked-dir-edit"].getAttribute("aria-expanded"), "true");

  // Switch to shell hides agent-only fields and changes button to 打开.
  claudeRadio.checked = false;
  shellRadio.checked = true;
  shellRadio.dispatch("change");
  assert.equal(agentField.hidden, true);
  assert.equal(els["#launch-go"].textContent, "打开");

  // Switch language to EN while open refreshes dynamic labels immediately.
  lang = "en";
  for (const fn of onChangeHandlers) fn("en");
  assert.equal(els["#l-locked-dir-edit"].textContent, "Collapse");
  assert.equal(els["#launch-go"].textContent, "Open");

  // Closing clears active project key.
  els["#launch"].close();
  assert.equal(api.launchProjectKey, "");
});

test("R1 P1-1 & P1-3: offline remote stays locked on lang switch (0 fallback POST), model/effort and submitting label survive lang switch", async (t) => {
  function mkEl(tag = "div", extras = {}) {
    const attrs = new Map();
    const listeners = {};
    const cls = new Set();
    return {
      tagName: tag.toUpperCase(),
      hidden: false,
      disabled: false,
      value: "",
      textContent: "",
      innerHTML: "",
      className: "",
      title: "",
      open: false,
      checked: false,
      dataset: {},
      style: { setProperty() {}, removeProperty() {} },
      classList: {
        add: (...a) => a.forEach((x) => cls.add(x)),
        remove: (...a) => a.forEach((x) => cls.delete(x)),
        toggle: (x, on) => (on === undefined ? (cls.has(x) ? cls.delete(x) : cls.add(x)) : (on ? cls.add(x) : cls.delete(x))),
        contains: (x) => cls.has(x),
      },
      setAttribute: (k, v) => attrs.set(k, String(v)),
      getAttribute: (k) => attrs.get(k) ?? null,
      addEventListener: (type, fn) => { (listeners[type] ||= []).push(fn); },
      dispatch: (type, ev = {}) => { for (const fn of listeners[type] || []) fn(ev); },
      focus() {},
      closest: () => null,
      querySelector: () => null,
      scrollIntoView() {},
      ...extras,
    };
  }

  let lang = "zh";
  const dict = {
    zh: {
      "launch.editDir": "修改", "launch.lockDir": "收起", "launch.open": "打开", "menu.start": "启动",
      "launch.opening": "打开中…", "launch.starting": "启动中…",
      "launch.machineOffline": "{name} 当前离线，请等待上线或点「修改」切换电脑",
      "launch.defaultWith": "默认（{v}）", "launch.nowIs": "现在是 {id}",
      "pane.defaultModel": "默认模型", "mach.default": "默认", "pane.agentOwn": "agent 自己的设置", "pane.agentDecides": "agent 自己定",
      "effort.medium": "中", "effort.high": "高",
    },
    en: {
      "launch.editDir": "Edit", "launch.lockDir": "Done", "launch.open": "Open", "menu.start": "Start",
      "launch.opening": "Opening…", "launch.starting": "Starting…",
      "launch.machineOffline": "{name} is currently offline. Wait for it to reconnect or click Edit to switch computers",
      "launch.defaultWith": "Default ({v})", "launch.nowIs": "Currently {id}",
      "pane.defaultModel": "Default model", "mach.default": "Default", "pane.agentOwn": "Agent default", "pane.agentDecides": "Agent decides",
      "effort.medium": "Medium", "effort.high": "High",
    },
  };
  const onChangeHandlers = [];
  const fakeI18n = {
    getLang: () => lang,
    t: (k, v, fb) => {
      let s = dict[lang]?.[k] ?? fb ?? k;
      if (v) s = s.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "");
      return s;
    },
    onChange: (fn) => onChangeHandlers.push(fn),
  };

  const radios = ["claude", "codex", "shell"].map((value) => {
    const small = mkEl("small", { textContent: value });
    const card = mkEl("label", { querySelector: () => small });
    return mkEl("input", {
      value, checked: value === "claude", closest: () => card,
      dispatchEvent(event) {
        if (this.checked) for (const radio of radios) radio.checked = radio === this;
        this.dispatch(event.type, event);
      },
    });
  });
  const [claudeRadio, codexRadio, shellRadio] = radios;
  const agentField = mkEl("div");
  const els = {
    "#launch": mkEl("dialog", {
      showModal() { this.open = true; },
      close() { this.open = false; this.dispatch("close"); },
    }),
    "#launch-form": mkEl("form"),
    "#launch-note": mkEl("p"),
    "#l-locked-dir-field": mkEl("div"),
    "#l-locked-dir-name": mkEl("span"),
    "#l-locked-dir-machine": mkEl("span"),
    "#l-locked-dir-path": mkEl("span"),
    "#l-locked-dir-edit": mkEl("button"),
    "#l-machine-field": mkEl("div"),
    "#l-machine": mkEl("select"),
    "#l-cwd-field": mkEl("div"),
    "#l-cwd": mkEl("input"),
    "#l-name": mkEl("input"),
    "#l-prompt": mkEl("textarea"),
    "#l-model": mkEl("select"),
    "#l-effort": mkEl("select"),
    "#l-alias": mkEl("select"),
    "#launch-go": mkEl("button"),
    "#launch-error": mkEl("p"),
    "#new-btn": mkEl("button"),
    "#recent": mkEl("div"),
    "#dirs": mkEl("ul"),
    "#dir-up": mkEl("button"),
  };

  const machines = [
    { id: "", name: "hub", local: true, online: true },
    { id: "devbox", name: "devbox", online: true },
  ];
  const keepSeen = [];
  const apiCalls = [];
  let pendingPost = null;
  let holdNextPost = false;
  const storeData = {};
  const shared = {
    busy() {},
    $: (sel) => {
      if (sel === "input[name=kind]:checked") return radios.find((r) => r.checked) || null;
      if (sel.startsWith("input[name=kind][value=")) return radios.find((r) => sel.includes(`"${r.value}"`));
      return els[sel] || null;
    },
    $$: (sel) => {
      if (sel === "input[name=kind]") return radios;
      if (sel === "#launch .agent-only") return [agentField];
      return [];
    },
    store: {
      get: (k, d) => (k in storeData ? storeData[k] : d),
      set: (k, v) => { storeData[k] = v; },
    },
    esc: (s) => String(s ?? ""),
    base: (p) => String(p || "").split("/").filter(Boolean).pop() || "",
    tilde: (p) => String(p || "").replace(/^\/home\/dev/, "~"),
    machineChoices: (keep) => {
      keepSeen.push(keep);
      return machines.filter((m) => m.online || m.id === keep);
    },
    machineOptions: (ms) => ms.map((m) => `<option value="${m.id}">${m.name}</option>`).join(""),
    machineUp: (m) => (m.local ? true : !!m.online),
    machineOnline: (id) => {
      const m = machines.find((x) => x.id === (id || ""));
      return !m || !!m.online;
    },
    machineName: (id) => id || "hub",
    machineColor: () => "#2563eb",
    shortKind: (k) => k,
    AGENT_LABEL: { claude: "Claude", codex: "Codex" },
    EFFORT_LABEL: new Proxy({ medium: "中", high: "高" }, {
      get: (target, prop) => (typeof prop === "string" && prop in target ? fakeI18n.t("effort." + prop, null, target[prop]) : target[prop]),
    }),
    modelName: (id) => id,
    modelsFor: async () => ({
      default: "sonnet",
      models: [{ id: "sonnet", efforts: ["medium", "high"] }, { id: "opus", efforts: ["medium", "high"] }],
    }),
    aliasesOn: async () => [],
    aliasesOfKind: () => [],
    keptAlias: () => "",
    aliasOpts: () => "",
    followAlias: () => false,
    setModelRetry() {},
    syncPick() {},
    modelOption: (info, id) => (info.models || []).find((m) => m.id === id) || null,
    effortsOf: (_info, cur) => cur?.efforts || ["medium", "high"],
    defaultEffortOf: () => "medium",
    aliasUsesOtherCodexConfig: () => false,
    hubOf: () => "",
    api: (url, opts) => {
      apiCalls.push({ url, body: opts?.body });
      if (url === "/api/agents" && holdNextPost) {
        holdNextPost = false;
        return new Promise((resolve, reject) => { pendingPost = { resolve, reject }; });
      }
      return Promise.resolve({ pane_id: "w99:p1", dirs: [] });
    },
    prefs: { notify: () => false },
    state: { machines },
    renderSessions() {},
    closeProjMore() {},
    closeCtx() {},
    closePick() {},
  };

  let register;
  vm.runInNewContext(readWeb("app-launcher.js"), {
    duomuApp: { register: (fn) => { register = fn; } },
    globalThis: { DuomuI18n: fakeI18n },
    window: {},
    location: { hash: "" },
    document: { querySelector: () => null },
    setTimeout,
    clearTimeout,
    Event: class { constructor(t) { this.type = t; } },
  });
  const gen = register(shared);
  const api = gen.next().value;
  gen.next();

  // P1-3: pick model="opus" and effort="high", switch lang ZH -> EN, verify preserved.
  api.openLauncher({
    machine: "devbox",
    cwd: "/home/dev/collie",
    projectKey: "devbox\n/home/dev/collie",
    projectLabel: "collie",
  });
  await new Promise((r) => setTimeout(r, 0));
  els["#l-model"].value = "opus";
  els["#l-model"].dispatch("change");
  els["#l-effort"].value = "high";
  lang = "en";
  for (const fn of onChangeHandlers) fn("en");
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(els["#l-model"].value, "opus", "model selection survives language switch");
  assert.equal(els["#l-effort"].value, "high", "effort selection survives language switch");

  // P1-1: remote devbox goes offline, switch lang EN -> ZH -> EN, verify pickMachine stays devbox & submit is blocked.
  machines[1].online = false;
  lang = "zh";
  for (const fn of onChangeHandlers) fn("zh");
  assert.equal(keepSeen[keepSeen.length - 1], "devbox", "machineChoices keeps locked remote machine");
  assert.equal(els["#l-machine"].value, "devbox", "machine select does not fall back to local");
  assert.match(els["#l-locked-dir-machine"].className, /\boffline\b/, "locked-dir bar reflects offline state");
  apiCalls.length = 0;
  els["#launch-form"].dispatch("submit", { submitter: { value: "go" }, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(apiCalls.length, 0, "offline remote machine must not submit to local fallback");
  assert.match(els["#launch-error"].textContent, /devbox.*离线/);
  // Language switch updates offline error text cleanly to EN.
  lang = "en";
  for (const fn of onChangeHandlers) fn("en");
  assert.match(els["#launch-error"].textContent, /devbox is currently offline/);
  assert.equal(/[\u4e00-\u9fff]/.test(els["#launch-error"].textContent), false);

  // R2 P1-2: Pending Claude submit + ZH -> EN immediately localizes model & effort options
  // (0 CJK) while preserving values, and stays localized after HTTP 500 failure.
  machines[1].online = true;
  lang = "zh";
  for (const fn of onChangeHandlers) fn("zh");
  await new Promise((r) => setTimeout(r, 0));
  els["#l-model"].value = "opus";
  els["#l-effort"].value = "high";
  holdNextPost = true;
  els["#launch-form"].dispatch("submit", { submitter: { value: "go" }, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(els["#launch-go"].disabled, true);
  assert.equal(els["#launch-go"].textContent, "启动中…");
  lang = "en";
  els["#launch-go"].textContent = "Start";
  for (const fn of onChangeHandlers) fn("en");
  assert.equal(els["#launch-go"].textContent, "Starting…");
  assert.equal(els["#l-model"].value, "opus", "pending Claude submit keeps model value on lang switch");
  assert.equal(els["#l-effort"].value, "high", "pending Claude submit keeps effort value on lang switch");
  assert.match(els["#l-model"].innerHTML, /Default model/, "pending Claude submit localizes model options");
  assert.match(els["#l-effort"].innerHTML, /Medium/, "pending Claude submit localizes effort options");
  assert.equal(/[\u4e00-\u9fff]/.test(els["#l-model"].innerHTML + els["#l-effort"].innerHTML), false, "zero CJK in pending model/effort options");
  pendingPost.reject(new Error("HTTP 500"));
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(els["#launch-go"].disabled, false);
  assert.equal(els["#launch-go"].textContent, "Start");
  assert.equal(els["#l-model"].value, "opus");
  assert.equal(els["#l-effort"].value, "high");
  assert.equal(/[\u4e00-\u9fff]/.test(els["#l-model"].innerHTML + els["#l-effort"].innerHTML), false, "zero CJK after failure recovery");

  // R2 P1-3: Pending Shell submit keeps 打开中… / Opening… even when clicking Claude tab,
  // and recovers to idle Start (matching Claude) after failure.
  lang = "zh";
  for (const fn of onChangeHandlers) fn("zh");
  claudeRadio.checked = false;
  shellRadio.checked = true;
  shellRadio.dispatch("change");
  holdNextPost = true;
  els["#launch-form"].dispatch("submit", { submitter: { value: "go" }, preventDefault() {} });
  assert.equal(els["#launch-go"].disabled, true);
  assert.equal(els["#launch-go"].textContent, "打开中…");
  // Switch radio to Claude while Shell POST is still pending -> must stay 打开中….
  shellRadio.checked = false;
  claudeRadio.checked = true;
  claudeRadio.dispatch("change");
  assert.equal(els["#launch-go"].textContent, "打开中…", "switching to Claude during pending Shell submit keeps 打开中…");
  // Switch lang to EN while Shell POST is pending -> must become Opening… (not Starting…).
  lang = "en";
  els["#launch-go"].textContent = "Start";
  for (const fn of onChangeHandlers) fn("en");
  assert.equal(els["#launch-go"].textContent, "Opening…", "EN switch during pending Shell submit stays Opening… even with Claude selected");
  // Fail Shell POST -> idle button switches to Start (current Claude selection).
  pendingPost.reject(new Error("HTTP 500"));
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(els["#launch-go"].disabled, false);
  assert.equal(els["#launch-go"].textContent, "Start", "idle button after Shell failure follows current Claude selection");

  // R3 P1: Global top [+] launcher (non-dir mode) targeting remote Shell -> remote goes offline
  // while POST is pending + lang switch + HTTP 500 -> retry must NOT fall back to local hub (0 new POST).
  els["#launch"].close();
  machines[1].online = true;
  lang = "zh";
  for (const fn of onChangeHandlers) fn("zh");
  api.openLauncher({ returnTarget: { kind: "global" } });
  els["#l-machine"].value = "devbox";
  els["#l-machine"].dispatch("change", { target: els["#l-machine"] });
  claudeRadio.checked = false;
  shellRadio.checked = true;
  shellRadio.dispatch("change");
  els["#l-cwd"].value = "/home/dev/collie";
  apiCalls.length = 0;
  holdNextPost = true;
  els["#launch-form"].dispatch("submit", { submitter: { value: "go" }, preventDefault() {} });
  assert.equal(apiCalls.length, 1);
  assert.equal(apiCalls[0].body.machine, "devbox");
  assert.equal(apiCalls[0].body.kind, "shell");
  assert.equal(apiCalls[0].body.cwd, "/home/dev/collie");

  // Remote drops offline during pending POST and user switches to EN, then POST returns HTTP 500.
  machines[1].online = false;
  lang = "en";
  for (const fn of onChangeHandlers) fn("en");
  assert.equal(els["#l-machine"].value, "devbox");
  assert.equal(els["#l-machine-field"].hidden, false);
  pendingPost.reject(new Error("HTTP 500"));
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(els["#l-machine"].value, "devbox", "global launcher keeps offline remote target after 500 failure");
  assert.equal(els["#l-machine-field"].hidden, false, "machine selector remains visible after 500 failure");
  assert.equal(els["#l-cwd"].value, "/home/dev/collie", "cwd remains unchanged");
  assert.equal(els["#launch-go"].textContent, "Open");

  // Clicking retry must be blocked by offline guard (0 new POST to local hub).
  els["#launch-form"].dispatch("submit", { submitter: { value: "go" }, preventDefault() {} });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(apiCalls.length, 1, "retrying offline remote from global launcher sends 0 additional POST");
  assert.match(els["#launch-error"].textContent, /devbox is currently offline/);
  assert.equal(/[\u4e00-\u9fff]/.test(els["#launch-error"].textContent), false);

  // Subsequent idle lang switch EN -> ZH also keeps offline remote target intact.
  lang = "zh";
  for (const fn of onChangeHandlers) fn("zh");
  assert.equal(els["#l-machine"].value, "devbox", "idle lang switch keeps offline remote target");
  assert.match(els["#launch-error"].textContent, /devbox.*离线/);

  await t.test("failed launch reselects an available agent only after the pending POST settles", async () => {
    els["#launch"].close();
    machines[1].online = true;
    machines[1].agents = ["claude", "codex"];
    shellRadio.checked = false;
    api.openLauncher({ machine: "devbox", cwd: "/home/dev/collie" });
    const submit = async () => {
      holdNextPost = true;
      els["#launch-form"].dispatch("submit", { submitter: { value: "go" }, preventDefault() {} });
      await new Promise((resolve) => setImmediate(resolve));
    };
    apiCalls.length = 0;
    await submit();
    assert.equal(apiCalls[0].body.kind, "claude");
    machines[1].agents = ["codex"];
    lang = "en";
    for (const fn of onChangeHandlers) fn(lang);
    assert.equal(claudeRadio.disabled, true);
    assert.equal(claudeRadio.checked, true);
    pendingPost.reject(new Error("HTTP 500"));
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(codexRadio.checked, true);
    assert.equal(codexRadio.disabled, false);
    await submit();
    assert.deepEqual(apiCalls.map(({ body }) => [body.machine, body.kind]), [["devbox", "claude"], ["devbox", "codex"]]);
    pendingPost.reject(new Error("HTTP 500"));
    await new Promise((resolve) => setImmediate(resolve));
  });
});
