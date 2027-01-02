import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB_DIR = path.join(ROOT, "web");
const I18N_FILES = [
  "i18n.js",
  "i18n-core.js",
  "i18n-chat.js",
  "i18n-sessions.js",
  "i18n-settings.js",
  "i18n-automation.js",
  "i18n-stats.js",
  "i18n-reader.js",
  "i18n-ext.js",
  "i18n-prompt-buttons.js",
  "i18n-triggers.js",
  "i18n-inbox.js",
  "i18n-inbox-ext.js",
  "i18n-workbench.js",
  "i18n-kb.js",
  "i18n-server.js",
];

function createEnv(lang = "zh") {
  const store = new Map([["collie.lang", JSON.stringify(lang)]]);
  const storage = {
    getItem: (k) => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  };
  const doc = {
    documentElement: { lang: lang === "en" ? "en" : "zh-CN", dataset: {} },
    body: {},
    title: "Duomu",
    createTextNode: (v) => ({ nodeType: 3, nodeValue: v }),
    querySelectorAll: () => [],
    querySelector: () => null,
    addEventListener() {},
    removeEventListener() {},
  };
  const ctx = {
    window: null,
    globalThis: null,
    document: doc,
    navigator: { language: lang === "en" ? "en-US" : "zh-CN", languages: [lang === "en" ? "en-US" : "zh-CN"] },
    localStorage: storage,
    location: { hash: "#/wb", replace() {} },
    Intl, URL, Date, RegExp, Map, Set, Array, Object, String, Number, Boolean, JSON, Math, Promise, console,
    AbortController,
    CSS: { escape: (s) => String(s) },
    addEventListener() {},
    removeEventListener() {},
    setTimeout: () => 0,
    clearTimeout() {},
    setInterval: () => 0,
    clearInterval() {},
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  const run = (file) => vm.runInContext(fs.readFileSync(path.join(WEB_DIR, file), "utf8"), ctx, { filename: file });
  for (const file of I18N_FILES) run(file);
  return { ctx, I: ctx.DuomuI18n, run };
}

const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

test("Phase 3: workbench triage keeps default Chinese agent handoff draft in en", () => {
  const { ctx, I, run } = createEnv("en");
  for (const f of ["icons.js", "workbench-text.js", "workbench-triage.js"]) run(f);

  const withChoices = ctx.duomuWorkbenchTriage.render({
    esc, ico: () => "",
    item: {
      id: "t1", title: "Deploy check", source: "Duomu", at: "2026-12-08T01:00:00Z",
      body: "Pick one", href: "#/d/t1", options: ["Ship now", "Wait"], context: [],
    },
  });
  assert.match(withChoices, /Draft to hand off to Duomu/);
  assert.match(withChoices, /Duomu's assessment/);
  assert.match(withChoices, /<textarea id="wb-triage-draft"[^>]*>请帮我比较这 2 个选项，说明你的建议和依据，等我确认。<\/textarea>/);

  const withoutChoices = ctx.duomuWorkbenchTriage.render({
    esc, ico: () => "",
    item: {
      id: "t2", title: "Review note", source: "Duomu", at: "2026-12-08T01:00:00Z",
      body: "Check details", href: "#/d/t2", options: [], context: [],
    },
  });
  assert.match(withoutChoices, /<textarea id="wb-triage-draft"[^>]*>请帮我核对这项待确认的内容，整理关键信息，等我确认。<\/textarea>/);
  assert.equal(I.getLang(), "en");
});

test("Phase 3: default workbench groups localize in settings and pinning shortcut in en persists canonical title", async () => {
  const { ctx, I, run } = createEnv("en");
  for (const f of ["icons.js", "workbench-views.js", "workbench-shell.js", "workbench-add.js", "workbench.js"]) run(f);

  let clickHandler = null;
  let saved = null;
  const dialog = {
    open: false,
    showModal() { this.open = true; },
    close() { this.open = false; },
    querySelectorAll: () => [],
    addEventListener(ev, fn) { if (ev === "click") clickHandler = fn; },
  };
  const group = { innerHTML: "", value: "collie", dispatchEvent() {} };
  const body = { innerHTML: "" };
  const cfg = {
    groups: [{ id: "fav", title: "收藏" }, { id: "collie", title: "工作" }],
    modules: [
      { id: "timers", kind: "link", url: "auto:timers", title: "定时", group: "collie", share: "off" },
      { id: "memory", kind: "link", url: "auto:memory", title: "记忆", group: "collie", share: "off" },
      { id: "machines", kind: "link", url: "devices:machines", title: "电脑", group: "collie", share: "off" },
    ],
    extensions: [],
  };

  const navNode = { addEventListener() {} };
  const layout = ctx.duomuWorkbenchShell.shell({
    $: (sel) => (sel === "#wb-nav" ? navNode : null),
    esc, ico: () => "", icon: () => "", href: (m) => "#/wb/" + m.id, linkAttr: () => "",
    host: () => "", arrange: ctx.duomuWorkbench.arrange,
    share: ctx.duomuWorkbench.SHARE, links: ctx.duomuWorkbench.LINKS,
    states: {}, canRead: () => false, readable: () => false,
  });
  const settingsHtml = layout.pageHTML(cfg, "_/settings");
  assert.match(settingsHtml, /<h2>Favorites<\/h2>/);
  assert.match(settingsHtml, /<h2>Work<\/h2>/);
  assert.match(settingsHtml, />Timers</);
  assert.match(settingsHtml, />Memory</);
  assert.match(settingsHtml, />Computers</);
  assert.doesNotMatch(settingsHtml, /[\u4e00-\u9fff]/);

  const add = ctx.duomuWorkbenchAdd.mount({
    $: (sel) => ({ "#wb-extensions": dialog, "#wb-add-group": group, "#wb-extension-list": body }[sel]),
    esc, ico: () => "", links: ctx.duomuWorkbench.LINKS,
    config: () => cfg,
    clone: () => ({ groups: cfg.groups.map((g) => ({ ...g })), modules: cfg.modules.map((m) => ({ ...m })) }),
    save: async (next) => { saved = next; },
    editWeb() {},
    freeId: ctx.duomuWorkbench.freeId,
    href: (m) => "#/wb/" + m.id,
    toast() {},
  });
  ctx.Event = class Event { constructor(t) { this.type = t; } };
  add.open("collie", "link");
  assert.match(group.innerHTML, />Favorites</);
  assert.match(group.innerHTML, />Work</);
  assert.match(body.innerHTML, />Events</);

  const btn = { dataset: { wbPinLink: "auto:events" }, disabled: false, closest: () => btn };
  clickHandler({ target: btn });
  await new Promise((r) => setImmediate(r));
  const added = saved.modules.find((m) => m.url === "auto:events");
  assert.equal(added.title, "事件");
  assert.equal(I.localizeWbModuleTitle(added), "Events");
  I.setLang("zh");
  assert.equal(I.localizeWbModuleTitle(added), "事件");
});

test("Phase 3: hooks lang switch preserves avatar file input, proxy apply visibility, and unsaved policies", () => {
  const { ctx, I, run } = createEnv("zh");
  const registered = [];
  ctx.duomuApp = { register(fn) { registered.push(fn); } };
  run("app-automation-hooks.js");

  const mkClasses = (...init) => {
    const s = new Set(init);
    return { add: (c) => s.add(c), remove: (c) => s.delete(c), toggle: (c, f) => (f ? s.add(c) : s.delete(c)), contains: (c) => s.has(c) };
  };
  const mkFileInput = (name, files) => {
    const node = {
      tagName: "INPUT", type: "file", name, files, disabled: false, dataset: {},
      hasAttribute: () => false, closest: (sel) => (sel.includes("data-bot-profile") ? profileForm : null),
      replaceWith(other) { this._replacedBy = other; },
    };
    Object.defineProperty(node, "value", {
      get: () => (node.files.length ? `C:\\fakepath\\${node.files[0].name}` : ""),
      set(v) { if (v) throw new Error("InvalidStateError: Failed to set value on file input"); },
    });
    return node;
  };

  let profileForm, runtimeSec, proxyAction, proxyInput, fileInput, policiesBox, policyRows;
  const buildBotDOM = () => {
    profileForm = { id: "", classList: mkClasses(), hasAttribute: (a) => a === "data-bot-profile" };
    proxyAction = { hidden: true };
    runtimeSec = { classList: mkClasses(), querySelector: (sel) => (sel === "[data-ext-proxy-action]" ? proxyAction : null) };
    proxyInput = {
      tagName: "INPUT", type: "text", name: "", value: "", defaultValue: "", dataset: {},
      hasAttribute: (a) => a === "data-ext-proxy" || a === "data-ext-proxy-manual",
      closest: (sel) => (sel === ".lark-bot-runtime" ? runtimeSec : null),
    };
    fileInput = mkFileInput("avatar", []);
  };
  const body = {
    scrollTop: 0, _sub: "ext/lark-bot/b1",
    querySelectorAll(sel) {
      if (sel === "input, textarea, select") return [fileInput, proxyInput];
      if (sel === "[data-ext-proxy-manual]") return [proxyInput];
      if (sel === "#policies .policy") return policyRows || [];
      return [];
    },
    querySelector(sel) {
      if (sel === "[data-bot-profile].dirty") return profileForm.classList.contains("dirty") ? profileForm : null;
      if (sel === ".lark-bot-runtime.dirty") return runtimeSec.classList.contains("dirty") ? runtimeSec : null;
      if (sel === "[data-bot-profile]") return profileForm;
      if (sel === ".lark-bot-runtime") return runtimeSec;
      if (sel === "#policies") return policiesBox;
      return null;
    },
  };

  buildBotDOM();
  const originalFileInput = fileInput = mkFileInput("avatar", [{ name: "avatar.png" }]);
  profileForm.classList.add("dirty");
  proxyInput.value = "http://127.0.0.1:7890";
  runtimeSec.classList.add("dirty");
  proxyAction.hidden = false;

  const shared = {
    $: (sel) => (sel === "#auto-body" ? body : null),
    shownAutoTab: () => "hooks",
    hooksSub: () => "ext/lark-bot/b1",
    autoData: { settings: { policies: [{ source: "webhook:gh", action: "respond", allow: [] }] }, ext: { extensions: [] }, inbox: null, markets: null },
    autoErr: {},
    botPersonal: new Map(),
    botAgents: new Map(),
    narrow: () => false,
    esc,
    markProgrammaticScroll() {},
    policyRow(p) {
      return `ROW:${p.source}:${p.action}:${I.t("hook.act." + p.action)}`;
    },
  };
  ctx.duomuExt = { extPage: () => { buildBotDOM(); return ""; } };
  const gen = registered[0](shared);
  const { refreshAutoForLang } = gen.next().value;

  I.setLang("en");
  assert.doesNotThrow(() => refreshAutoForLang());
  assert.equal(fileInput._replacedBy, originalFileInput, "selected file input node must be reused");
  assert.equal(proxyInput.value, "http://127.0.0.1:7890");
  assert.equal(runtimeSec.classList.contains("dirty"), true);
  assert.equal(proxyAction.hidden, false, "Apply proxy submit container must remain visible");

  const mkPolicyRow = (source, action, allow) => {
    const s = {
      tagName: "INPUT", type: "text", value: source, selectionStart: 8, selectionEnd: 14, selectionDirection: "forward",
      focus() { ctx.document.activeElement = this; },
      setSelectionRange(a, b, d) { this.selectionStart = a; this.selectionEnd = b; this.selectionDirection = d; },
    };
    const a = { tagName: "SELECT", type: "select-one", value: action };
    const l = { tagName: "INPUT", type: "text", value: allow };
    return { querySelector: (q) => ({ '[data-f="source"]': s, '[data-f="action"]': a, '[data-f="allow"]': l }[q]) };
  };
  policyRows = [mkPolicyRow("webhook:gh", "respond", ""), mkPolicyRow("webhook:custom", "candidate", "alice, ")];
  ctx.document.activeElement = policyRows[1].querySelector('[data-f="source"]');
  let renderedPolicyHtml = "";
  policiesBox = {
    querySelectorAll: (sel) => (sel === ".policy" ? policyRows : []),
    set innerHTML(v) {
      renderedPolicyHtml = v;
      policyRows = v.split("ROW:").filter(Boolean).map(() => mkPolicyRow("", "candidate", ""));
    },
  };
  body._sub = "webhooks";
  shared.hooksSub = () => "webhooks";
  ctx.duomuExt.pageHead = () => "";
  shared.hooksHTML = () => "";
  body.querySelectorAll = (sel) => (sel === "#policies .policy" ? policyRows : []);
  refreshAutoForLang();
  assert.equal(policyRows.length, 2, "unsaved added policy row must not be dropped");
  assert.match(renderedPolicyHtml, /Candidate \(Duomu decides\)/);
  assert.equal(policyRows[1].querySelector('[data-f="source"]').value, "webhook:custom");
  assert.equal(policyRows[1].querySelector('[data-f="allow"]').value, "alice, ");
  assert.equal(ctx.document.activeElement, policyRows[1].querySelector('[data-f="source"]'));
  assert.equal(ctx.document.activeElement.selectionStart, 8);
  assert.equal(ctx.document.activeElement.selectionEnd, 14);
});

test("Phase 3: image-only pending item keeps canonical fallback title in delegate POST under en", async () => {
  const { ctx, run } = createEnv("en");
  for (const f of ["icons.js", "workbench-text.js", "workbench-snooze.js", "workbench-today-data.js", "workbench-triage.js", "workbench-tools.js"]) run(f);

  const now = new Date("2026-12-08T03:00:00Z");
  const snapshot = {
    entries: [
      { id: "p-img", text: "[image:review.png]", at: "2026-12-08T02:30:00Z" },
      { id: "p-lit", text: "Awaiting confirmation", at: "2026-12-08T02:35:00Z" },
    ],
    workers: [],
    pending: [
      { id: "p-img", summary: "[image:review.png]", at: "2026-12-08T02:30:00Z", options: [] },
      { id: "p-lit", summary: "Awaiting confirmation", at: "2026-12-08T02:35:00Z", options: [] },
    ],
  };
  const { pending } = ctx.duomuWorkbenchTodayData.agendaItems(snapshot, [], now, true);
  const imgItem = pending.get("p-img");
  assert.equal(imgItem.title, "Awaiting confirmation");
  assert.equal(imgItem.canonicalTitle, "等待确认");
  const litItem = pending.get("p-lit");
  assert.equal(litItem.title, "Awaiting confirmation");
  assert.equal(litItem.canonicalTitle, "Awaiting confirmation");

  const triageHtml = ctx.duomuWorkbenchTriage.render({ esc, ico: () => "", item: imgItem });
  assert.match(triageHtml, /<h2 id="wb-triage-title">Awaiting confirmation<\/h2>/);
  const draftMatch = triageHtml.match(/<textarea id="wb-triage-draft"[^>]*>([\s\S]*?)<\/textarea>/);
  assert.ok(draftMatch);

  const asked = [];
  const posted = [];
  const noopEl = () => ({ open: false, hidden: true, addEventListener() {}, querySelector: () => null, querySelectorAll: () => [], close() {} });
  const draftEl = { value: draftMatch[1], focus() {} };
  const els = {
    "#wb-triage-draft": draftEl,
    "#wb-snooze": noopEl(),
    "#wb-assistant": noopEl(),
    "#wb-assistant-close": noopEl(),
    "#wb-assistant-question": noopEl(),
    "#wb-assistant-suggestions": noopEl(),
    "#wb-assistant-retry": noopEl(),
    "#v-wb": noopEl(),
  };
  const tools = ctx.duomuWorkbenchTools.mount({
    api: async () => ({}),
    handOffOnce: async (from, content, compose) => { posted.push({ from, text: compose() }); return true; },
    $: (sel) => els[sel] || noopEl(),
    esc, ico: () => "", toast() {},
    ask: async (opts) => { asked.push(opts); return true; },
    busy() {}, share: {},
    viewport: { matches: false, addEventListener() {} },
    storage: { read: () => ({}), write() {} },
    item: (id) => pending.get(id),
    module: () => null, readable: () => false, route: () => "_/item/p-img",
    read: async () => ({}), send: async () => {}, confirm: async () => true,
    active: () => true, goHome() {}, refresh() {},
  });

  await tools.handleReview({ dataset: { wbItem: "p-img", wbTriageAction: "delegate" } });
  const expectedImg = "请接手工作台事项「等待确认」（待确认 p-img）。\n\n请帮我核对这项待确认的内容，整理关键信息，等我确认。";
  assert.equal(asked[0].title, "Hand off to Duomu?");
  assert.equal(asked[0].text, expectedImg);
  assert.deepEqual(posted, [{ from: "workbench p-img", text: expectedImg }]);

  await tools.handleReview({ dataset: { wbItem: "p-lit", wbTriageAction: "delegate" } });
  assert.equal(posted[1].text, "请接手工作台事项「Awaiting confirmation」（待确认 p-lit）。\n\n请帮我核对这项待确认的内容，整理关键信息，等我确认。");
});

test("Phase 3: GitHub settings lang refresh updates labels and aria-labels in-place without losing focus", () => {
  const { ctx, I, run } = createEnv("zh");
  ctx.matchMedia = () => ({ matches: false });
  ctx.duomuExt = { logo: () => "" };
  for (const f of ["icons.js", "markdown.js", "rich-content.js", "inbox-list.js", "inbox-github-read.js", "inbox-github.js"]) run(f);

  let repoRenders = 0;
  let optionRenders = 0;
  let repoButtons = [];
  let optionRows = [];
  const accountEl = { innerHTML: "" };
  const repoInput = { name: "repo", value: "" };
  const addBtn = { onclick: null };
  const accountLink = { onclick: null };
  const form = { onsubmit: null };

  const listEl = {
    onclick: null,
    set innerHTML(html) {
      repoRenders++;
      repoButtons = [...html.matchAll(/<button[^>]*data-remove="(\d+)"[^>]*aria-label="([^"]*)"[^>]*>/g)].map(([, idx, aria]) => {
        const attrs = new Map([["aria-label", aria]]);
        return {
          tagName: "BUTTON",
          dataset: { remove: idx },
          getAttribute: (k) => attrs.get(k) ?? null,
          setAttribute: (k, v) => attrs.set(k, String(v)),
          focus() { ctx.document.activeElement = this; },
        };
      });
    },
    querySelectorAll: (sel) => (sel === "button[data-remove]" ? repoButtons : []),
  };
  const typesEl = {
    set innerHTML(html) {
      optionRenders++;
      optionRows = [...html.matchAll(/<label class="gh-set-row"><input[^>]*name="([^"]+)"([^>]*)><span>([^<]*)<\/span><\/label>/g)].map(([, name, rest, text]) => {
        const input = {
          tagName: "INPUT",
          name,
          checked: /\bchecked\b/.test(rest),
          focus() { ctx.document.activeElement = this; },
        };
        const span = { tagName: "SPAN", textContent: text };
        return {
          querySelector: (sel) => (sel === "input[name]" ? input : sel === "span" ? span : null),
          input,
          span,
        };
      });
    },
    querySelectorAll: (sel) => (sel === "label.gh-set-row" ? optionRows : sel === "input[name]" ? optionRows.map((r) => r.input) : []),
  };
  const dialog = {
    open: false,
    showModal() { this.open = true; },
    close() { this.open = false; },
    querySelector: (sel) => ({
      "[data-gh-repositories]": listEl,
      "[data-gh-options]": typesEl,
      "[data-gh-account]": accountEl,
      "[name=repo]": repoInput,
      "[data-gh-add]": addBtn,
      "[data-gh-account-link]": accountLink,
      form,
    }[sel] || null),
  };
  ctx.document.querySelector = (sel) => (sel === "#github-settings" ? dialog : null);

  let clickHandler = null;
  const root = {
    addEventListener(ev, fn) { if (ev === "click") clickHandler = fn; },
    querySelector: () => null,
    contains: () => false,
  };
  const inbox = ctx.duomuGitHubInbox.bind(root, {
    api: async () => ({}),
    esc, shortTime: () => "", toast() {}, busy() {}, active: () => true,
    redraw() {}, refresh: async () => {}, refreshRead: async () => {},
    ask: async () => true, leaveLink() {}, useDraft() {},
  });
  inbox.draw({
    on: true,
    view: {
      at: "2026-12-08T02:00:00Z", login: "octo", source: "gh",
      settings: { repos: "octo/app, octo/docs", review: true, assign: true, ci: false, mention: true, team: false, new_issues: false },
      items: [],
    },
  }, { help: "", nav: "" });

  const settingsBtn = { dataset: { gh: "settings" }, closest: (sel) => (sel === "button" ? settingsBtn : null) };
  clickHandler({ target: settingsBtn });
  assert.equal(dialog.open, true);
  assert.equal(repoRenders, 1);
  assert.equal(optionRenders, 1);

  const reviewRow = optionRows.find((r) => r.input.name === "review");
  const reviewInput = reviewRow.input;
  const firstRepoBtn = repoButtons[0];
  reviewInput.focus();
  reviewInput.checked = false;
  repoInput.value = "octo/draft";

  I.setLang("en");
  inbox.refreshSettingsLang();

  assert.equal(optionRenders, 1, "language refresh must update option labels in-place");
  assert.equal(repoRenders, 1, "language refresh must update repo chips in-place");
  assert.equal(ctx.document.activeElement, reviewInput, "focused switch must keep focus across lang switch");
  assert.equal(reviewInput.checked, false, "toggled switch state must be preserved");
  assert.equal(reviewRow.span.textContent, "PRs requesting your review");
  assert.equal(firstRepoBtn.getAttribute("aria-label"), "Remove octo/app");
  assert.match(accountEl.innerHTML, /Connected/);
  assert.match(accountEl.innerHTML, /octo · hub gh/);
  assert.equal(repoInput.value, "octo/draft");

  firstRepoBtn.focus();
  I.setLang("zh");
  inbox.refreshSettingsLang();

  assert.equal(repoRenders, 1);
  assert.equal(optionRenders, 1);
  assert.equal(ctx.document.activeElement, firstRepoBtn, "focused repo chip must keep focus across lang switch");
  assert.equal(firstRepoBtn.getAttribute("aria-label"), "移除 octo/app");
  assert.equal(reviewRow.span.textContent, "请你 review 的 PR");
  assert.match(accountEl.innerHTML, /已连接/);
});
