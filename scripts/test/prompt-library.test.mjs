import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

const coreURL = new URL("../../web/prompt-library.js", import.meta.url);
const indexURL = new URL("../../web/index.html", import.meta.url);
const context = vm.createContext({ console });
vm.runInContext(readFileSync(coreURL, "utf8"), context);
const core = vm.runInContext("duomuPromptLibrary", context);
const esc = (value) => String(value).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

function bootStore({ get, post } = {}) {
  const calls = [];
  const store = core.createStore(async (path, opts) => {
    calls.push({ path, opts });
    return opts.body ? (post ?? (async () => ({ items: [] })))(path, opts.body) : (get ?? (async () => ({ items: [] })))(path);
  });
  return { store, calls };
}

test("index loads the dictionary, styles and both modules for the offline shell", () => {
  const page = readFileSync(indexURL, "utf8");
  for (const asset of ["app-prompt-library.css", "i18n-prompt-library.js", "prompt-library.js", "app-prompt-library.js"]) {
    assert.ok(page.includes(asset), asset);
  }
  assert.ok(page.indexOf('src="/prompt-library.js"') < page.indexOf('src="/app-prompt-library.js"'));
});

test("field discovery trims and deduplicates names without touching plain variables", () => {
  const found = core.fields("{{? environment }} / {{?environment}} / {{?功能}} / {{variable}} / {{?}} / {{?bad\nname}}");
  assert.deepEqual(Array.from(found), ["environment", "功能"]);
  assert.deepEqual(Array.from(core.fields("{{?" + "x".repeat(49) + "}}")), []);
});

test("field insertion rejects invalid labels and keeps deduplicated names parseable", () => {
  assert.equal(core.uniqueFieldName(" 环境 ", new Set()), "环境");
  for (const invalid of ["", "two\nlines", "bad{name}", "x".repeat(49)]) {
    assert.equal(core.uniqueFieldName(invalid, new Set()), null, JSON.stringify(invalid));
  }
  const base = "界".repeat(48);
  const unique = core.uniqueFieldName(base, new Set([base]));
  assert.notEqual(unique, base);
  assert.equal([...unique].length, 48);
  assert.deepEqual(Array.from(core.fields(`{{?${unique}}}`)), [unique]);
});

test("filled output replaces each field once and never reparses field values", () => {
  const values = new Map([["环境", "staging"], ["值", "{{?环境}} <b>literal</b>"]]);
  const text = "在 {{?环境}} 验证 {{?值}}；再次 {{?环境}}；保留 {{变量}} 与 {{?缺失}}";
  assert.equal(core.fill(text, values), "在 staging 验证 {{?环境}} <b>literal</b>；再次 staging；保留 {{变量}} 与 {{?缺失}}");
  assert.equal(core.fill("原文 {{?环境}}", new Map()), "原文 {{?环境}}");
});

test("preview highlights fields as escaped text, including user-supplied markup", () => {
  const html = core.highlight("<script>{{?字段}}</script>", esc, new Map([["字段", "<img src=x>"]]));
  assert.equal(html, "&lt;script&gt;<mark class=\"prompt-field filled\">&lt;img src=x&gt;</mark>&lt;/script&gt;");
  assert.ok(!html.includes("<script>"));
  const missing = core.highlight("{{?字段}}", esc, new Map());
  assert.equal(missing, '<mark class="prompt-field">字段</mark>');
});

test("append preserves every original character and adds only missing boundary newlines", () => {
  const cases = [
    ["existing draft\n\n", "new prompt", "existing draft\n\nnew prompt"],
    ["existing draft\n", "new prompt", "existing draft\n\nnew prompt"],
    ["existing draft  ", "new prompt", "existing draft  \n\nnew prompt"],
    ["existing draft\t", "new prompt", "existing draft\t\n\nnew prompt"],
    [" \n\t", "new prompt", " \n\t\n\nnew prompt"],
    ["", "new prompt", "new prompt"],
    ["  keep leading", "x", "  keep leading\n\nx"],
  ];
  for (const [before, text, expected] of cases) {
    const actual = core.append(before, text);
    assert.equal(actual, expected, JSON.stringify(before));
    assert.ok(actual.startsWith(before), "the original draft must remain a verbatim prefix");
  }
});

test("display title falls back to the first line with a Unicode-safe cap", () => {
  assert.equal(core.title({ title: "  周报  ", text: "body" }), "周报");
  assert.equal(core.title({ title: "", text: "第一行\n第二行" }), "第一行");
  assert.equal([...core.title({ title: "", text: "界".repeat(30) })].length, 24);
});

test("store creation is silent and every request stays on the current hub", async () => {
  const { store, calls } = bootStore({
    get: async () => ({ items: [{ id: "a", title: "A", text: "hello !otherHub" }] }),
    post: async (_path, body) => ({ items: [{ id: "b", title: body.title, text: body.text }] }),
  });
  assert.equal(calls.length, 0);
  await store.load();
  await store.mutate({ action: "save", title: "B", text: "hello !otherHub" });
  assert.ok(calls.every((call) => call.opts.hub === false));
  assert.equal(calls[1].opts.body.expected[0].text, "hello !otherHub");
  assert.equal(calls[1].opts.body.text, "hello !otherHub");
});

test("save and delete reconcile complete snapshots and clear resets the mirror", async () => {
  let server = [];
  const { store } = bootStore({
    get: async () => ({ items: server }),
    post: async (_path, body) => {
      assert.deepEqual(JSON.parse(JSON.stringify(body.expected)), server);
      server = body.action === "delete" ? [] : [{ id: "new", title: body.title, text: body.text }];
      return { items: server };
    },
  });
  await store.load();
  await store.mutate({ action: "save", title: "A", text: "one" });
  assert.equal(store.items[0].id, "new");
  await store.mutate({ action: "delete", id: "new" });
  assert.equal(store.items.length, 0);
  store.clear();
  assert.equal(store.items.length, 0);
});

test("a stale load cannot overwrite a fresher mutation", async () => {
  let resolveGet;
  const { store } = bootStore({
    get: () => new Promise((resolve) => { resolveGet = () => resolve({ items: [{ id: "old" }] }); }),
    post: async () => ({ items: [{ id: "fresh" }] }),
  });
  const loading = store.load();
  await store.mutate({ action: "save", text: "fresh" });
  resolveGet();
  await loading;
  assert.equal(store.items[0].id, "fresh");
});

test("out-of-order mutation responses apply only the newest snapshot", async () => {
  const pending = [];
  const { store } = bootStore({
    post: () => new Promise((resolve) => pending.push(resolve)),
  });
  const first = store.mutate({ action: "save", title: "first" });
  const second = store.mutate({ action: "save", title: "second" });
  pending[1]({ items: [{ id: "second" }] });
  await second;
  pending[0]({ items: [{ id: "first" }] });
  await first;
  assert.equal(store.items[0].id, "second");
});

test("a conflict rejects without replacing the current snapshot", async () => {
  const { store } = bootStore({
    get: async () => ({ items: [{ id: "current" }] }),
    post: async () => { const error = new Error("conflict"); error.status = 409; throw error; },
  });
  await store.load();
  await assert.rejects(store.mutate({ action: "save", text: "replacement" }), (error) => error.status === 409);
  assert.equal(store.items[0].id, "current");
});

test("malformed successful responses normalize to an empty list without null", async () => {
  const { store } = bootStore({ get: async () => ({}) });
  await store.load();
  assert.equal(Array.isArray(store.items), true);
  assert.equal(store.items.length, 0);
});

test("public demo saved prompt API supports snapshots and CRUD in memory", async () => {
  const docsDemoSrc = readFileSync(new URL("../demo/inbox-docs-demo.js", import.meta.url), "utf8");
  const demoSrc = readFileSync(new URL("../demo/demo.js", import.meta.url), "utf8");
  const storage = new Map();
  const win = {
    location: { href: "http://demo.local/", pathname: "/", search: "", hash: "" },
    localStorage: { getItem: (key) => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, String(value)), removeItem: (key) => storage.delete(key) },
    fetch: async () => new Response("{}", { status: 404 }),
    addEventListener() {}, EventSource: class { close() {} }, WebSocket: class { close() {} },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
  };
  const context = vm.createContext({
    window: win, self: win, globalThis: win,
    addEventListener() {}, location: win.location, localStorage: win.localStorage,
    document: { documentElement: { dataset: {} }, addEventListener() {}, querySelector: () => null, querySelectorAll: () => [] },
    navigator: { serviceWorker: null, clipboard: { writeText: async () => {} } },
    Response, Headers, URL, URLSearchParams, Date, Math, JSON, Map, Set, Array, Object, String, Number, Promise,
    setTimeout: (fn) => { if (typeof fn === "function") queueMicrotask(fn); return 0; },
    clearTimeout() {}, setInterval: () => 0, clearInterval() {}, console,
  });
  vm.runInContext(docsDemoSrc, context, { filename: "scripts/demo/inbox-docs-demo.js" });
  vm.runInContext(demoSrc, context, { filename: "scripts/demo/demo.js" });
  const post = async (body) => {
    const response = await win.fetch("/api/super/saved-prompts", { method: "POST", body: JSON.stringify(body) });
    return { status: response.status, data: await response.json() };
  };
  const empty = await (await win.fetch("/api/super/saved-prompts")).json();
  assert.deepEqual(empty.items, []);
  const first = await post({ action: "save", expected: [], title: "A", text: "one" });
  assert.equal(first.status, 200);
  const firstID = first.data.items[0].id;
  const second = await post({ action: "save", expected: first.data.items, title: "B", text: "two" });
  assert.equal(second.data.items[0].title, "B");
  const updated = await post({ action: "save", expected: second.data.items, id: firstID, title: "A2", text: "changed" });
  assert.equal(updated.data.items[1].id, firstID);
  assert.equal(updated.data.items[1].text, "changed");
  const conflict = await post({ action: "save", expected: [], title: "stale", text: "no" });
  assert.equal(conflict.status, 409);
  assert.equal(conflict.data.items.length, 2);
  const removed = await post({ action: "delete", expected: updated.data.items, id: second.data.items[0].id });
  assert.deepEqual(removed.data.items.map((item) => item.id), [firstID]);
  const cleared = await post({ action: "delete", expected: removed.data.items, id: firstID });
  assert.deepEqual(cleared.data.items, []);
});

test("colonQuery matches leading and post-whitespace ASCII/fullwidth colons without URL/time false triggers", () => {
  assert.deepEqual({ ...core.colonQuery(":", 1) }, { start: 0, end: 1, sig: ":", q: "" });
  assert.deepEqual({ ...core.colonQuery("：", 1) }, { start: 0, end: 1, sig: "：", q: "" });
  assert.deepEqual({ ...core.colonQuery("前文 :定位", 6) }, { start: 3, end: 6, sig: ":", q: "定位" });
  assert.deepEqual({ ...core.colonQuery("前文 ：检查", 6) }, { start: 3, end: 6, sig: "：", q: "检查" });
  // Must NOT trigger inside URLs, timestamps, or double colons.
  assert.equal(core.colonQuery("https://example.com", 8), null);
  assert.equal(core.colonQuery("12:30", 5), null);
  assert.equal(core.colonQuery("foo:bar", 7), null);
  assert.equal(core.colonQuery("::", 2), null);
  assert.equal(core.colonQuery(":a:b", 4), null);
  // Selection range (non-collapsed) must not trigger.
  assert.equal(core.colonQuery(":foo", 1, 4), null);
});

test("fieldSpans, filterItems and replaceColonToken locate placeholders for auto-selection", () => {
  const items = [
    { id: "1", title: "自检并总结改动", text: "跑验证脚本并汇报。" },
    { id: "2", title: "定位报错根因", text: "现象：{{?报错现象}}\n复现：{{?复现步骤}}" },
  ];
  assert.deepEqual(core.filterItems(items, "根因").map((x) => x.id), ["2"]);
  assert.deepEqual(core.filterItems(items, "验证").map((x) => x.id), ["1"]);
  assert.equal(core.filterItems(items, "").length, 2);

  const res = core.replaceColonToken("先看看 :定位 后文", 4, 7, items[1].text);
  assert.equal(res.value, "先看看 现象：{{?报错现象}}\n复现：{{?复现步骤}} 后文");
  const spans = core.fieldSpans(res.value).map((s) => ({ ...s }));
  assert.equal(spans.length, 2);
  assert.equal(spans[0].name, "报错现象");
  assert.equal(res.value.slice(spans[0].start, spans[0].end), "{{?报错现象}}");
  assert.equal(spans[1].name, "复现步骤");
  assert.equal(res.value.slice(spans[1].start, spans[1].end), "{{?复现步骤}}");
});

test("switching shared composer drafts resets colon popover, placeholder guide bar, and Tab handling", async () => {
  const makeEl = (tag, id = "") => {
    const listeners = new Map();
    const children = [];
    const el = {
      tagName: tag.toUpperCase(),
      id,
      className: "",
      hidden: false,
      value: "",
      disabled: false,
      readOnly: false,
      selectionStart: 0,
      selectionEnd: 0,
      dataset: {},
      style: {},
      children,
      parentNode: null,
      _html: "",
      get innerHTML() { return this._html; },
      set innerHTML(v) { this._html = String(v); },
      get textContent() { return this._html; },
      set textContent(v) { this._html = String(v); },
      setAttribute(k, v) { this[k] = v; },
      getAttribute(k) { return this[k] ?? null; },
      append(...nodes) { for (const n of nodes) this.appendChild(n); },
      prepend(...nodes) { for (const n of nodes) { n.parentNode = this; children.unshift(n); } },
      appendChild(n) { n.parentNode = this; children.push(n); return n; },
      insertAdjacentHTML() {},
      insertAdjacentElement(pos, n) {
        n.parentNode = this.parentNode || this;
        if (this.parentNode) {
          const i = this.parentNode.children.indexOf(this);
          this.parentNode.children.splice(pos === "beforebegin" ? Math.max(0, i) : i + 1, 0, n);
        }
        return n;
      },
      replaceChildren(...nodes) { children.length = 0; this.append(...nodes); },
      contains(node) {
        if (node === this) return true;
        return children.some((c) => c === node || c.contains?.(node));
      },
      querySelector(sel) {
        const match = (n) => {
          if (sel.startsWith("#")) return n.id === sel.slice(1);
          if (sel.startsWith(".")) return (n.className || "").split(/\s+/).includes(sel.slice(1));
          return false;
        };
        for (const part of sel.split(",").map((s) => s.trim())) {
          const walk = (node) => {
            for (const c of node.children) {
              if (match(c, part) || (part.startsWith(".") && (c.className || "").split(/\s+/).includes(part.slice(1))) || (part.startsWith("#") && c.id === part.slice(1))) return c;
              const hit = walk(c);
              if (hit) return hit;
            }
            return null;
          };
          const found = walk(this);
          if (found) return found;
        }
        return null;
      },
      addEventListener(type, fn) {
        if (!listeners.has(type)) listeners.set(type, []);
        listeners.get(type).push(fn);
      },
      dispatchEvent(ev) {
        ev.target ??= this;
        ev.defaultPrevented ??= false;
        ev.preventDefault ??= () => { ev.defaultPrevented = true; };
        ev.stopImmediatePropagation ??= () => { ev._stopped = true; };
        for (const fn of listeners.get(ev.type) || []) {
          fn(ev);
          if (ev._stopped) break;
        }
        return !ev.defaultPrevented;
      },
      focus() { doc.activeElement = this; },
      setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; },
      close() { this.open = false; },
      showModal() { this.open = true; },
      classList: { add() {}, remove() {}, toggle() {} },
    };
    return el;
  };

  const body = makeEl("body");
  const form = makeEl("form", "composer");
  const cbox = makeEl("div"); cbox.className = "cbox";
  const editor = makeEl("div"); editor.className = "composer-editor";
  const input = makeEl("textarea", "input");
  const send = makeEl("button"); send.className = "send";
  const superForm = makeEl("form", "super-composer");
  const superInput = makeEl("textarea", "super-input");
  const superCbox = makeEl("div"); superCbox.className = "cbox";
  superForm.appendChild(superCbox);
  editor.appendChild(input);
  cbox.appendChild(editor);
  form.appendChild(cbox);
  form.appendChild(send);
  body.appendChild(form);
  body.appendChild(superForm);

  const promptFoot = makeEl("footer", "prompt-library-foot");
  const promptInsertBtn = makeEl("button");
  promptInsertBtn.dataset = { action: "insert" };
  promptFoot.appendChild(promptInsertBtn);
  const origQuerySelector = promptFoot.querySelector.bind(promptFoot);
  promptFoot.querySelector = (sel) => (sel === '[data-action="insert"]' ? promptInsertBtn : origQuerySelector(sel));
  const promptNotice = makeEl("div", "prompt-draft-notice");
  promptNotice.hidden = true;
  cbox.appendChild(promptNotice);
  const byId = new Map([
    ["login", { hidden: true }],
    ["composer", form], ["input", input],
    ["super-composer", superForm], ["super-input", superInput],
    ["prompt-library", makeEl("dialog", "prompt-library")],
    ["prompt-library-title", makeEl("h2", "prompt-library-title")],
    ["prompt-library-note", makeEl("p", "prompt-library-note")],
    ["prompt-library-tools", makeEl("div", "prompt-library-tools")],
    ["prompt-library-body", makeEl("div", "prompt-library-body")],
    ["prompt-library-notice", makeEl("p", "prompt-library-notice")],
    ["prompt-library-error", makeEl("p", "prompt-library-error")],
    ["prompt-library-foot", promptFoot],
    ["prompt-live-preview", makeEl("div", "prompt-live-preview")],
    ["prompt-fill-hint", makeEl("p", "prompt-fill-hint")],
    ["app", body],
    ["prompt-draft-notice", promptNotice],
  ]);
  const doc = {
    body,
    activeElement: null,
    visibilityState: "visible",
    addEventListener() {},
    createElement: (tag) => makeEl(tag),
    querySelector: (sel) => (sel.startsWith("#") ? byId.get(sel.slice(1)) || null : body.querySelector(sel)),
  };

  const toasts = [];
  const i18nListeners = [];
  const modules = [];
  const shared = {
    openDrafts: async () => 1,
    $: (sel, root) => (root ? root.querySelector(sel) : doc.querySelector(sel)),
    esc,
    ico: () => "<svg/>",
    grow: () => {},
    hubOf: () => null,
    notifyDraftChange: () => {},
    onDraftChange: () => {},
    feedbackContext: () => ({}),
    drawFeedback: () => {},
    isSendKey: () => false,
    composing: (e) => !!(e.isComposing || e.keyCode === 229),
    trackOverlay: () => {},
    untrackOverlay: () => {},
    toast: (msg) => toasts.push(msg),
    taskAuthenticated: true,
    current: "pane-a",
    paneDraftMachine: () => "",
    drawPaneReply: () => {},
    touchMQ: { matches: false, addEventListener() {} },
    narrowMQ: { matches: false, addEventListener() {} },
    bindFiles: () => ({ draw() {}, restore() {}, clear() {} }),
    bindSlash: () => {},
    fileQuotes: { bindDraft: () => ({ draw() {}, reveal() {}, focus() {} }) },
    describeFeedback: () => null,
    api: async (path) => {
      if (path === "/api/super/saved-prompts") {
        return {
          items: [
            { id: "p1", title: "排查线上问题", text: "定位 {{?服务名}} 在 {{?时间范围}} 的错误" },
          ],
        };
      }
      return { items: [] };
    },
  };

  const env = vm.createContext({
    console,
    document: doc,
    window: { addEventListener() {} },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {}, length: 0, key: () => null },
    addEventListener() {},
    Event: class { constructor(type) { this.type = type; } },
    setTimeout: () => 0,
    clearTimeout: () => {},
    DuomuI18n: { t: (k) => k, onChange: (fn) => i18nListeners.push(fn) },
    duomuApp: { register: (gen) => modules.push(gen) },
    duomuShareStorage: {
      epoch: async () => 1,
      draftKey: (f, id, node) => `${f}:${node}:${id}`,
      emptyDraft: () => ({ text: "", reply: null, files: [], quotes: [], pastes: [] }),
      getDraft: async () => null,
      writeDraft: async (key, _session, _before, next) => ({ ...next, meta: { key, text: !!next.text } }),
      hasDraft: (r) => !!(r && r.text),
      draftMeta: (r) => r,
      draftFilesDiffer: () => false,
      draftQuotesDiffer: () => false,
      draftPastesDiffer: () => false,
      init: async () => 1,
      listDrafts: async () => [],
      deleteDraft: async () => {},
      clearDrafts: async () => {},
      pruneDrafts: async () => {},
      newID: () => "id1",
    },
    duomuPromptLibrary: core,
  });

  vm.runInContext(readFileSync(new URL("../../web/app-composer-drafts.js", import.meta.url), "utf8"), env);
  vm.runInContext(readFileSync(new URL("../../web/app-prompt-library.js", import.meta.url), "utf8"), env);

  const gens = modules.map((g) => g(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  form._selectDraft();
  await shared.preloadPromptLibrary();

  const pop = cbox.querySelector(".prompt-colon-pop");
  const guideBar = cbox.querySelector(".prompt-placeholder-bar");
  assert.ok(pop && guideBar, "colon popover and placeholder guide bar must mount");

  // 1. In pane-a, type `:` and select parameterized template -> guide bar appears & auto-selects 1st field.
  input.focus();
  input.value = ":";
  input.setSelectionRange(1, 1);
  input.dispatchEvent({ type: "input" });
  assert.equal(pop.hidden, false, "colon popover opens in pane-a");

  const enterEv = { type: "keydown", key: "Enter", shiftKey: false };
  input.dispatchEvent(enterEv);
  assert.equal(enterEv.defaultPrevented, true);
  assert.equal(pop.hidden, true);
  assert.equal(guideBar.hidden, false, "placeholder guide bar visible in pane-a");
  assert.equal(input.value.slice(input.selectionStart, input.selectionEnd), "{{?服务名}}");

  // 2. Also open `:` popover and show #prompt-draft-notice in pane-a to verify switching clears all three.
  promptNotice.hidden = false;
  input.value += " :";
  input.setSelectionRange(input.value.length, input.value.length);
  input.dispatchEvent({ type: "input" });
  assert.equal(pop.hidden, false, "colon popover re-opened in pane-a");

  // 3. Switch shared #composer to empty session pane-b via _selectDraft().
  shared.current = "pane-b";
  form._selectDraft();
  assert.equal(input.value, "", "pane-b starts with empty draft");
  assert.equal(pop.hidden, true, "switching to pane-b must close colon popover");
  assert.equal(guideBar.hidden, true, "switching to pane-b must hide placeholder guide bar");
  assert.equal(promptNotice.hidden, true, "switching to pane-b must hide prompt draft notice");

  // 4. Pressing Tab in pane-b must NOT be hijacked by pane-a's old placeholder guide.
  const tabEv = { type: "keydown", key: "Tab", shiftKey: false };
  input.dispatchEvent(tabEv);
  assert.equal(tabEv.defaultPrevented, false, "Tab in pane-b must not be hijacked after switching sessions");
  assert.equal(toasts.length, 0, "no stale placeholder toast may fire in pane-b");

  // 5. Language change after reset must not resurrect the hidden guide bar.
  for (const fn of i18nListeners) fn();
  assert.equal(guideBar.hidden, true, "i18n change must not reopen reset guide bar");

  // 6. Inserting a template via '+' menu "raw" mode activates the placeholder guide bar,
  //    and dismissing it stays closed across i18n language switches.
  shared.busy = () => {};
  const dlg = byId.get("prompt-library");
  await shared.openPromptLibrary({ form, input, owner: form._selectDraft() });
  const clickAction = (action, id) => {
    const btn = makeEl("button");
    btn.dataset = id ? { action, id } : { action };
    btn.closest = (sel) => (sel === "[data-action]" ? btn : null);
    dlg.dispatchEvent({ type: "click", target: btn });
    return btn;
  };
  clickAction("use", "p1");
  clickAction("raw");
  clickAction("insert");
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(input.value, "定位 {{?服务名}} 在 {{?时间范围}} 的错误", "raw insert fills template verbatim");
  assert.equal(input.value.slice(input.selectionStart, input.selectionEnd), "{{?服务名}}", "raw insert selects first placeholder");
  assert.equal(guideBar.hidden, false, "raw insert via '+' menu must activate placeholder guide bar");

  const closeGuideBtn = makeEl("button");
  closeGuideBtn.closest = (sel) => (sel === "[data-guide-close]" ? closeGuideBtn : null);
  guideBar.dispatchEvent({ type: "click", target: closeGuideBtn });
  assert.equal(guideBar.hidden, true, "manual close hides guide bar");
  for (const fn of i18nListeners) fn();
  assert.equal(guideBar.hidden, true, "i18n change must not resurrect manually closed guide bar");
});

test("colon prompt preload recovers after initial failure once 5s cooldown elapses", async () => {
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const makeEl = (tag, id = "") => {
    const listeners = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      id,
      className: "",
      value: "",
      selectionStart: 0,
      selectionEnd: 0,
      hidden: false,
      disabled: false,
      readOnly: false,
      innerHTML: "",
      textContent: "",
      dataset: {},
      children: [],
      parentNode: null,
      addEventListener(type, fn) {
        if (!listeners.has(type)) listeners.set(type, []);
        listeners.get(type).push(fn);
      },
      dispatchEvent(ev) {
        ev.target = ev.target || el;
        ev.preventDefault = ev.preventDefault || (() => { ev.defaultPrevented = true; });
        ev.stopImmediatePropagation = ev.stopImmediatePropagation || (() => {});
        for (const fn of listeners.get(ev.type) || []) fn(ev);
      },
      append(...nodes) {
        for (const n of nodes) {
          if (typeof n === "object" && n) { n.parentNode = el; el.children.push(n); }
        }
      },
      appendChild(n) { el.append(n); return n; },
      prepend(n) { if (n) { n.parentNode = el; el.children.unshift(n); } },
      replaceChildren(...nodes) { el.children = []; el.append(...nodes); },
      insertAdjacentHTML() {},
      insertAdjacentElement(pos, n) {
        if (pos === "beforebegin" && el.parentNode) {
          const i = el.parentNode.children.indexOf(el);
          n.parentNode = el.parentNode;
          el.parentNode.children.splice(i >= 0 ? i : 0, 0, n);
        }
      },
      contains(node) {
        if (!node) return false;
        let cur = node;
        while (cur) { if (cur === el) return true; cur = cur.parentNode; }
        return false;
      },
      querySelector(sel) {
        if (sel.startsWith(".")) {
          const cls = sel.slice(1);
          const walk = (n) => {
            if (n.className && n.className.split(/\s+/).includes(cls)) return n;
            for (const c of n.children || []) { const r = walk(c); if (r) return r; }
            return null;
          };
          return walk(el);
        }
        return null;
      },
      setSelectionRange(a, b) { el.selectionStart = a; el.selectionEnd = b; },
      focus() { doc.activeElement = el; el.dispatchEvent({ type: "focus" }); },
    };
    return el;
  };

  const body = makeEl("body");
  const form = makeEl("form", "composer");
  const cbox = makeEl("div");
  cbox.className = "cbox";
  const input = makeEl("textarea", "input");
  cbox.appendChild(input);
  form.appendChild(cbox);
  body.appendChild(form);
  const byId = new Map([
    ["composer", form], ["input", input],
    ["super-composer", makeEl("form", "super-composer")],
    ["super-input", makeEl("textarea", "super-input")],
    ["prompt-library", makeEl("dialog", "prompt-library")],
    ["prompt-library-title", makeEl("h2", "prompt-library-title")],
    ["prompt-library-note", makeEl("p", "prompt-library-note")],
    ["prompt-library-tools", makeEl("div", "prompt-library-tools")],
    ["prompt-library-body", makeEl("div", "prompt-library-body")],
    ["prompt-library-error", makeEl("p", "prompt-library-error")],
    ["prompt-library-foot", makeEl("footer", "prompt-library-foot")],
    ["prompt-draft-notice", makeEl("div", "prompt-draft-notice")],
  ]);
  const doc = {
    body,
    activeElement: null,
    createElement: (tag) => makeEl(tag),
    querySelector: (sel) => (sel.startsWith("#") ? byId.get(sel.slice(1)) || null : body.querySelector(sel)),
  };

  let now = 10_000;
  let apiCalls = 0;
  let failApi = true;
  const FakeDate = class extends Date {
    static now() { return now; }
  };

  const modules = [];
  const shared = {
    $: (sel, root) => (root ? root.querySelector(sel) : doc.querySelector(sel)),
    $$: () => [],
    esc,
    busy: () => {},
    toast: () => {},
    trackOverlay: () => {},
    untrackOverlay: () => {},
    touchMQ: { matches: false },
    taskAuthenticated: true,
    api: async (path) => {
      if (path === "/api/super/saved-prompts") {
        apiCalls++;
        if (failApi) throw new Error("502 Bad Gateway");
        return {
          items: [
            { id: "p1", title: "快速排查", text: "检查当前错误日志" },
          ],
        };
      }
      return { items: [] };
    },
  };

  const env = vm.createContext({
    console,
    Date: FakeDate,
    document: doc,
    Event: class { constructor(type) { this.type = type; } },
    setTimeout: () => 0,
    clearTimeout: () => {},
    DuomuI18n: { t: (k) => k, onChange() {} },
    duomuApp: { register: (gen) => modules.push(gen) },
    duomuPromptLibrary: core,
  });

  vm.runInContext(readFileSync(new URL("../../web/app-prompt-library.js", import.meta.url), "utf8"), env);
  const gen = modules[0](shared);
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value || {}));
  gen.next();
  shared.bindPromptColon(form, input);

  const pop = cbox.querySelector(".prompt-colon-pop");
  assert.ok(pop, "colon popover mounted");

  // 1. Initial startup preload fails -> templateState enters error at t=10_000.
  await shared.preloadPromptLibrary();
  assert.equal(apiCalls, 1, "initial preload attempted once");

  // 2. Within 5s cooldown (t=12_000 and t=15_000): focus & typing `:` must NOT spam retries.
  now = 12_000;
  input.focus();
  input.value = ":";
  input.setSelectionRange(1, 1);
  input.dispatchEvent({ type: "input" });
  await Promise.resolve();
  assert.equal(apiCalls, 1, "cooldown suppresses retry at +2s");
  assert.equal(pop.hidden, true, "popover stays closed while in error cooldown");

  now = 15_000; // exactly 5000ms (> 5000 not yet satisfied)
  input.dispatchEvent({ type: "focus" });
  input.dispatchEvent({ type: "input" });
  await Promise.resolve();
  assert.equal(apiCalls, 1, "cooldown suppresses retry at exact +5s boundary");

  // 3. After >5s cooldown (t=15_001), focus triggers one retry while backend is still failing,
  //    which resets cooldown without looping.
  now = 15_001;
  input.dispatchEvent({ type: "focus" });
  await new Promise((r) => setImmediate(r));
  assert.equal(apiCalls, 2, "focus retries once after 5s cooldown elapses");
  assert.equal(pop.hidden, true, "popover remains closed when retry also fails");

  now = 18_000;
  input.dispatchEvent({ type: "focus" });
  input.dispatchEvent({ type: "input" });
  await Promise.resolve();
  assert.equal(apiCalls, 2, "second failure starts a fresh 5s cooldown");

  // 4. Backend recovers and >5s elapses again (t=20_002) -> typing `:` auto-reloads and opens popover.
  failApi = false;
  now = 20_002;
  input.dispatchEvent({ type: "input" });
  await new Promise((r) => setImmediate(r));
  assert.equal(apiCalls, 3, "update() reloads after second cooldown elapses");
  assert.equal(pop.hidden, false, "colon popover opens automatically after recovery");
  assert.ok(pop.innerHTML.includes("快速排查"), "recovered popover renders loaded template");

  // 5. Once ready, further focus/input never refetches.
  now = 40_000;
  input.dispatchEvent({ type: "focus" });
  input.dispatchEvent({ type: "input" });
  await Promise.resolve();
  assert.equal(apiCalls, 3, "ready state does not refetch");
});
test("replaceColonToken guards end >= start when cursor moves before colon", () => {
  const res = core.replaceColonToken("前文 :定位 后文", 3, 1, "模板内容");
  assert.equal(res.value, "前文 模板内容 后文");
  assert.equal(res.insertStart, 3);
  assert.equal(res.insertEnd, 3 + "模板内容".length);
});

test("colon popover syncs cursor on keyup/click/compositionend, resets IME on blur/reset, skips promptHistoryRecall, and filters modifiers", async () => {
  const makeEl = (tag, id = "") => {
    const listeners = new Map();
    const children = [];
    return {
      tagName: tag.toUpperCase(),
      id,
      className: "",
      hidden: false,
      value: "",
      disabled: false,
      readOnly: false,
      selectionStart: 0,
      selectionEnd: 0,
      dataset: {},
      style: {},
      children,
      parentNode: null,
      _html: "",
      get innerHTML() { return this._html; },
      set innerHTML(v) { this._html = String(v); },
      get textContent() { return this._html; },
      set textContent(v) { this._html = String(v); },
      setAttribute(k, v) { this[k] = v; },
      getAttribute(k) { return this[k] ?? null; },
      append(...nodes) { for (const n of nodes) this.appendChild(n); },
      prepend(...nodes) { for (const n of nodes) { n.parentNode = this; children.unshift(n); } },
      appendChild(n) { n.parentNode = this; children.push(n); return n; },
      insertAdjacentHTML() {},
      insertAdjacentElement(pos, n) {
        n.parentNode = this.parentNode || this;
        if (this.parentNode) {
          const i = this.parentNode.children.indexOf(this);
          this.parentNode.children.splice(pos === "beforebegin" ? Math.max(0, i) : i + 1, 0, n);
        }
        return n;
      },
      replaceChildren(...nodes) { children.length = 0; this.append(...nodes); },
      contains(node) { return node === this || children.some((c) => c === node || c.contains?.(node)); },
      querySelector(sel) {
        for (const part of sel.split(",").map((s) => s.trim())) {
          const walk = (node) => {
            for (const c of node.children) {
              if ((part.startsWith(".") && (c.className || "").split(/\s+/).includes(part.slice(1))) || (part.startsWith("#") && c.id === part.slice(1))) return c;
              const hit = walk(c);
              if (hit) return hit;
            }
            return null;
          };
          const found = walk(this);
          if (found) return found;
        }
        return null;
      },
      addEventListener(type, fn) {
        if (!listeners.has(type)) listeners.set(type, []);
        listeners.get(type).push(fn);
      },
      dispatchEvent(ev) {
        ev.target ??= this;
        ev.defaultPrevented ??= false;
        ev.preventDefault ??= () => { ev.defaultPrevented = true; };
        ev.stopImmediatePropagation ??= () => { ev._stopped = true; };
        for (const fn of listeners.get(ev.type) || []) {
          fn(ev);
          if (ev._stopped) break;
        }
        return !ev.defaultPrevented;
      },
      focus() { doc.activeElement = this; },
      setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; },
      close() { this.open = false; },
      showModal() { this.open = true; },
      classList: { add() {}, remove() {}, toggle() {} },
    };
  };

  const body = makeEl("body");
  const form = makeEl("form", "composer");
  const cbox = makeEl("div"); cbox.className = "cbox";
  const editor = makeEl("div"); editor.className = "composer-editor";
  const input = makeEl("textarea", "input");
  editor.appendChild(input);
  cbox.appendChild(editor);
  form.appendChild(cbox);
  body.appendChild(form);

  const byId = new Map([
    ["login", { hidden: true }],
    ["composer", form], ["input", input],
    ["prompt-library", makeEl("dialog", "prompt-library")],
    ["prompt-library-title", makeEl("h2", "prompt-library-title")],
    ["prompt-library-note", makeEl("p", "prompt-library-note")],
    ["prompt-library-tools", makeEl("div", "prompt-library-tools")],
    ["prompt-library-body", makeEl("div", "prompt-library-body")],
    ["prompt-library-notice", makeEl("p", "prompt-library-notice")],
    ["prompt-library-error", makeEl("p", "prompt-library-error")],
    ["prompt-library-foot", makeEl("footer", "prompt-library-foot")],
    ["prompt-live-preview", makeEl("div", "prompt-live-preview")],
    ["prompt-fill-hint", makeEl("p", "prompt-fill-hint")],
    ["prompt-draft-notice", makeEl("div", "prompt-draft-notice")],
  ]);
  const doc = {
    body,
    activeElement: null,
    visibilityState: "visible",
    addEventListener() {},
    createElement: (tag) => makeEl(tag),
    querySelector: (sel) => (sel.startsWith("#") ? byId.get(sel.slice(1)) || null : body.querySelector(sel)),
  };

  const timers = new Map();
  let nextTimerId = 1;
  const modules = [];
  const shared = {
    $: (sel, root) => (root ? root.querySelector(sel) : doc.querySelector(sel)),
    esc,
    ico: () => "<svg/>",
    composing: (e) => !!(e.isComposing || e.keyCode === 229),
    trackOverlay: () => {},
    untrackOverlay: () => {},
    toast: () => {},
    taskAuthenticated: true,
    api: async () => ({
      items: [{ id: "p1", title: "定位问题", text: "检查 {{?模块}} 和 {{?日志}}" }],
    }),
  };

  const env = vm.createContext({
    console,
    document: doc,
    window: { addEventListener() {} },
    addEventListener() {},
    Event: class { constructor(type) { this.type = type; } },
    setTimeout: (fn) => { const id = nextTimerId++; timers.set(id, fn); return id; },
    clearTimeout: (id) => { timers.delete(id); },
    DuomuI18n: { t: (k, vars) => (vars ? `${k}:${JSON.stringify(vars)}` : k), onChange: () => {} },
    duomuApp: { register: (gen) => modules.push(gen) },
    duomuPromptLibrary: core,
  });

  vm.runInContext(readFileSync(new URL("../../web/app-prompt-library.js", import.meta.url), "utf8"), env);
  const gens = modules.map((g) => g(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  shared.bindPromptColon(form, input, () => null);
  await shared.preloadPromptLibrary();

  const pop = cbox.querySelector(".prompt-colon-pop");
  const guideBar = cbox.querySelector(".prompt-placeholder-bar");

  // 1. Move cursor left before ":" via keyup -> popover closes and Enter does not insert/corrupt draft.
  input.focus();
  input.value = "前文 :定位";
  input.setSelectionRange(6, 6);
  input.dispatchEvent({ type: "input" });
  assert.equal(pop.hidden, false);

  input.setSelectionRange(2, 2);
  input.dispatchEvent({ type: "keyup", key: "ArrowLeft" });
  assert.equal(pop.hidden, true, "moving cursor away from colon token must close popover on keyup");
  const plainEnter = { type: "keydown", key: "Enter", shiftKey: false };
  input.dispatchEvent(plainEnter);
  assert.equal(plainEnter.defaultPrevented, false);
  assert.equal(input.value, "前文 :定位");

  // 2. Modifier keys (Shift+Tab, Cmd+Enter, Ctrl+Enter, Alt+Enter) must not trigger pick.
  input.setSelectionRange(6, 6);
  input.dispatchEvent({ type: "keyup", key: "ArrowRight" });
  assert.equal(pop.hidden, false);
  for (const mod of [
    { key: "Tab", shiftKey: true },
    { key: "Enter", metaKey: true },
    { key: "Enter", ctrlKey: true },
    { key: "Enter", altKey: true },
    { key: "Tab", ctrlKey: true },
  ]) {
    const ev = { type: "keydown", ...mod };
    input.dispatchEvent(ev);
    assert.equal(ev.defaultPrevented, false, `modifier ${JSON.stringify(mod)} must not be intercepted`);
    assert.equal(pop.hidden, false);
  }

  // 3. Blur during IME composition resets imeComposing; blur timer respects re-focus via activeElement check.
  input.dispatchEvent({ type: "compositionstart" });
  doc.activeElement = null;
  input.dispatchEvent({ type: "blur" });
  // Re-focus before the 120ms timer fires -> popover stays open when timer runs.
  input.focus();
  for (const fn of [...timers.values()]) fn();
  timers.clear();
  assert.equal(pop.hidden, false, "blur timer must not close popover if input regained focus");

  // Because blur reset imeComposing, typing and Enter work immediately without a stuck IME flag.
  const pickEv = { type: "keydown", key: "Enter", shiftKey: false };
  input.dispatchEvent(pickEv);
  assert.equal(pickEv.defaultPrevented, true);
  assert.equal(guideBar.hidden, false);
  assert.match(guideBar.innerHTML, /&quot;index&quot;:1,&quot;total&quot;:2/);

  // 4. click & compositionend & keyup sync placeholder guide to 2nd field; Shift+Tab is not hijacked.
  const secondIdx = input.value.indexOf("{{?日志}}");
  input.setSelectionRange(secondIdx + 2, secondIdx + 2);
  input.dispatchEvent({ type: "click" });
  assert.match(guideBar.innerHTML, /&quot;index&quot;:2,&quot;total&quot;:2.*&quot;name&quot;:&quot;日志&quot;/);

  input.setSelectionRange(input.value.indexOf("{{?模块}}") + 1, input.value.indexOf("{{?模块}}") + 1);
  input.dispatchEvent({ type: "compositionstart" });
  input.dispatchEvent({ type: "compositionend" });
  assert.match(guideBar.innerHTML, /&quot;index&quot;:1,&quot;total&quot;:2.*&quot;name&quot;:&quot;模块&quot;/);

  const shiftTabGuide = { type: "keydown", key: "Tab", shiftKey: true };
  input.dispatchEvent(shiftTabGuide);
  assert.equal(shiftTabGuide.defaultPrevented, false);

  // 5. resetColon resets stuck imeComposing and clears pending blur timer.
  input.dispatchEvent({ type: "compositionstart" });
  form._resetPromptColon();
  input.value = ":";
  input.setSelectionRange(1, 1);
  input.dispatchEvent({ type: "input" });
  assert.equal(pop.hidden, false, "resetColon must clear imeComposing so colon expansion works again");

  // 6. input with event.promptHistoryRecall skips opening popover (and ArrowUp keyup must not reopen it).
  input.value = "历史记录 :";
  input.setSelectionRange(input.value.length, input.value.length);
  input.dispatchEvent({ type: "input", promptHistoryRecall: true });
  assert.equal(pop.hidden, true, "promptHistoryRecall input must not open colon popover");
  input.dispatchEvent({ type: "keyup", key: "ArrowUp" });
  assert.equal(pop.hidden, true, "ArrowUp keyup after prompt history recall must not open colon popover");
});

test("openPromptLibrary resolves #super-composer fallback when ctx is omitted and hooks pass composer context", async () => {
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const makeEl = (tag, id = "") => {
    const listeners = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      id,
      className: "",
      value: "",
      hidden: false,
      disabled: false,
      open: false,
      dataset: {},
      textContent: "",
      innerHTML: "",
      selectionStart: 0,
      selectionEnd: 0,
      style: {},
      children: [],
      addEventListener(type, fn) {
        if (!listeners.has(type)) listeners.set(type, []);
        listeners.get(type).push(fn);
      },
      dispatchEvent(ev) {
        for (const fn of listeners.get(ev.type) || []) fn(ev);
      },
      focus() {},
      setSelectionRange(s, e) { el.selectionStart = s; el.selectionEnd = e; },
      showModal() { el.open = true; },
      close() { el.open = false; el.dispatchEvent({ type: "close" }); },
      replaceChildren() { el.innerHTML = ""; },
      querySelector(sel) {
        if (sel === "textarea") return superInput;
        if (sel === ".cbox") return cbox;
        return null;
      },
      querySelectorAll() { return []; },
      insertAdjacentHTML() {},
      insertAdjacentElement() {},
      closest() { return null; },
    };
    return el;
  };

  const cbox = makeEl("div");
  const superForm = makeEl("form", "super-composer");
  const superInput = makeEl("textarea", "super-input");
  superInput.value = "当前主对话草稿";
  const draftOwner = { loading: Promise.resolve(), writing: Promise.resolve() };
  superForm._selectDraft = () => draftOwner;

  const dlg = makeEl("dialog", "prompt-library");
  const titleEl = makeEl("h3", "prompt-library-title");
  const tools = makeEl("div", "prompt-library-tools");
  const body = makeEl("div", "prompt-library-body");
  const note = makeEl("p", "prompt-library-note");
  const foot = makeEl("footer", "prompt-library-foot");
  const errorEl = makeEl("p", "prompt-library-error");
  const notice = makeEl("div", "prompt-draft-notice");
  const byId = new Map([
    ["#super-composer", superForm],
    ["#super-input", superInput],
    ["#super-composer .cbox", cbox],
    ["#prompt-library", dlg],
    ["#prompt-library-title", titleEl],
    ["#prompt-library-tools", tools],
    ["#prompt-library-body", body],
    ["#prompt-library-note", note],
    ["#prompt-library-foot", foot],
    ["#prompt-library-error", errorEl],
    ["#prompt-draft-notice", notice],
    ["#v-duomu", makeEl("div", "v-duomu")],
  ]);

  const templates = [{ id: "tpl-1", title: "复盘模板", text: "请按结论、依据、下一步复盘" }];
  const modules = [];
  const shared = {
    $: (sel) => byId.get(sel) || null,
    $$: () => [],
    esc,
    api: async () => ({ items: templates }),
    busy: () => {},
    toast: () => {},
    ask: async () => true,
    trackOverlay: () => {},
    untrackOverlay: () => {},
    touchMQ: { matches: false },
  };
  const env = vm.createContext({
    console,
    document: { body: makeEl("body") },
    Event: class { constructor(type) { this.type = type; } },
    setTimeout,
    clearTimeout,
    DuomuI18n: { t: (k) => k, onChange: () => {} },
    duomuApp: { register: (gen) => modules.push(gen) },
    duomuPromptLibrary: core,
  });
  vm.runInContext(readFileSync(new URL("../../web/app-prompt-library.js", import.meta.url), "utf8"), env);
  const gens = modules.map((g) => g(shared));
  for (const g of gens) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of gens) g.next();

  // 1. Calling openPromptLibrary() without ctx resolves #super-composer/#super-input and renders loaded items.
  await shared.openPromptLibrary();
  assert.equal(dlg.open, true);
  assert.doesNotMatch(body.innerHTML, /common\.loading/, "dialog must finish loading instead of sticking on common.loading");
  assert.match(body.innerHTML, /复盘模板/, "loaded templates must render when opened without explicit ctx");

  // 2. Clicking 'new' must not throw TypeError and populates editor from #super-input.
  const newBtn = makeEl("button");
  newBtn.dataset = { action: "new" };
  newBtn.closest = (sel) => (sel === "[data-action]" ? newBtn : null);
  dlg.dispatchEvent({ type: "click", target: newBtn });
  assert.match(body.innerHTML, /当前主对话草稿/);

  // 3. Cancel back to list and click 'use' to append template into #super-input without TypeError.
  const cancelBtn = makeEl("button");
  cancelBtn.dataset = { action: "cancel" };
  cancelBtn.closest = (sel) => (sel === "[data-action]" ? cancelBtn : null);
  dlg.dispatchEvent({ type: "click", target: cancelBtn });

  const useBtn = makeEl("button");
  useBtn.dataset = { action: "use", id: "tpl-1" };
  useBtn.closest = (sel) => (sel === "[data-action]" ? useBtn : null);
  dlg.dispatchEvent({ type: "click", target: useBtn });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(dlg.open, false);
  assert.match(superInput.value, /当前主对话草稿/);
  assert.match(superInput.value, /请按结论、依据、下一步复盘/);

  // 4. Verify app-automation-hooks.js passes { form, input, owner } after routing to #/duomu.
  const hookModules = [];
  let pbOpts = null;
  let routed = 0;
  let openedCtx = null;
  const scheduled = [];
  const hookShared = {
    $: (sel) => byId.get(sel) || null,
    api: async () => ({}),
    toast: () => {},
    busy: () => {},
    ask: async () => true,
    route: () => { routed++; },
    openPromptLibrary: (ctx) => { openedCtx = ctx; },
  };
  const hookEnv = vm.createContext({
    console,
    location: { hash: "#/auto/hooks/ext/prompt-buttons" },
    window: {
      duomuPromptButtonsSettings: {
        createController: (opts) => {
          pbOpts = opts;
          return { state: {}, openEditor() {}, syncFromShared() {} };
        },
      },
    },
    setTimeout: (fn) => { scheduled.push(fn); return scheduled.length; },
    duomuApp: { register: (gen) => hookModules.push(gen) },
  });
  vm.runInContext(readFileSync(new URL("../../web/app-automation-hooks.js", import.meta.url), "utf8"), hookEnv);
  const hGens = hookModules.map((g) => g(hookShared));
  for (const g of hGens) Object.defineProperties(hookShared, Object.getOwnPropertyDescriptors(g.next().value || {}));
  for (const g of hGens) g.next();
  hookShared.openPromptButtonEditor("nonexistent");
  assert.ok(pbOpts && typeof pbOpts.openPromptLibrary === "function");
  pbOpts.openPromptLibrary();
  assert.equal(hookEnv.location.hash, "#/duomu");
  assert.equal(routed, 1);
  assert.equal(scheduled.length, 1);
  scheduled[0]();
  assert.equal(openedCtx?.form, superForm);
  assert.equal(openedCtx?.input, superInput);
  assert.equal(openedCtx?.owner, draftOwner);
});
