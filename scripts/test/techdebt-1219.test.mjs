import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { harness as kbHarness } from "./kb-harness.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...cs) => cs.forEach((c) => set.add(c)),
    remove: (...cs) => cs.forEach((c) => set.delete(c)),
    toggle: (c, force) => (force === undefined ? (set.has(c) ? (set.delete(c), false) : (set.add(c), true)) : (force ? (set.add(c), true) : (set.delete(c), false))),
    contains: (c) => set.has(c),
    toArray: () => [...set],
  };
}

// ─── C18-02 + C17-08 + C17-13: Bookmarks from topic reader, inherited topic & #run-thread ───
test("C18-02 + C17-08 + C17-13: createBookmark resolves archived topicReaderEntries, inherited topics, and #run-thread clicks", async () => {
  const posted = [];
  const docListeners = {};
  const shared = {
    esc: (s) => String(s ?? ""),
    reEsc: (s) => String(s ?? "").replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    $: () => null,
    toast() {},
    api: async (path, opts) => {
      posted.push({ path, body: opts?.body });
      return { item: { id: "bm-" + posted.length, ...opts?.body, created_at: Date.now() } };
    },
    chatEntries: () => [
      { id: "e-root", role: "user", topic: "发版排查", at: "2026-12-18T10:00:00Z", text: "为什么卡住了？" },
      { id: "e-child", role: "collie", topic: "", re: { entry: "e-root" }, at: "2026-12-18T10:01:00Z", text: "因为锁没释放" },
    ],
    topicReaderName: "归档话题A",
    topicReaderEntries: [
      { id: "arch-u1", role: "user", topic: "", at: "2026-12-10T08:30:00Z", text: "用户归档提问原话" },
      { id: "arch-a1", role: "collie", topic: "", at: "2026-12-10T08:31:00Z", text: "助手归档回答全文，含关键结论" },
    ],
    narrow: () => false,
    renderTaskPanel() {},
  };

  const ctx = {
    window: {},
    globalThis: null,
    CSS: { escape: (s) => String(s) },
    document: {
      addEventListener: (type, fn) => { (docListeners[type] ||= []).push(fn); },
      querySelectorAll: () => [],
      body: { append() {} },
    },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        const exportsObj = it.next().value || {};
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exportsObj));
        it.next();
      },
    },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(readWeb("topics.js"), ctx);
  vm.runInNewContext(readWeb("bookmarks.js"), ctx);
  vm.runInNewContext(readWeb("app-bookmarks.js"), ctx);

  // C18-02 (user message excerpt in archived topic reader): preserves topic, role="user", real source_at
  await shared.createBookmark({
    entryId: "arch-u1",
    content: "归档提问",
    topic: "归档话题A",
    selectionMode: "excerpt",
    anchor: "归档提问",
  });
  assert.equal(posted[0].body.source_topic, "归档话题A");
  assert.equal(posted[0].body.source_role, "user");
  assert.equal(posted[0].body.source_at, +new Date("2026-12-10T08:30:00Z"));
  assert.equal(posted[0].body.selection_mode, "excerpt");

  // C18-02 (assistant message excerpt in archived topic reader): resolves source_query from topicReaderEntries
  await shared.createBookmark({
    entryId: "arch-a1",
    content: "关键结论",
    topic: "归档话题A",
    selectionMode: "excerpt",
    anchor: "关键结论",
  });
  assert.equal(posted[1].body.source_topic, "归档话题A");
  assert.equal(posted[1].body.source_role, "collie");
  assert.equal(posted[1].body.source_at, +new Date("2026-12-10T08:31:00Z"));
  assert.equal(posted[1].body.source_query, "用户归档提问原话");
  assert.equal(posted[1].body.source_query_entry_id, "arch-u1");

  // C17-08: inherited topic via re.entry resolves through effectiveTopics(list).get(entry)
  await shared.createBookmark({ entryId: "e-child", selectionMode: "full" });
  assert.equal(posted[2].body.source_topic, "发版排查");
  assert.equal(posted[2].body.source_query, "为什么卡住了？");

  // C17-13: clicking .bm-btn inside #run-thread on an archived message saves full bookmark (not dead button)
  const fakeBtn = {
    dataset: { bmEntry: "arch-a1" },
    closest: (sel) => (sel === ".bm-btn[data-bm-entry]" ? fakeBtn : sel === "#run-thread" ? {} : null),
  };
  // Clear previously added bookmark for arch-a1 so click triggers createBookmark directly
  shared.bookmarks.length = 0;
  for (const fn of docListeners.click || []) {
    fn({ target: fakeBtn, detail: 1, preventDefault() {}, stopPropagation() {} });
  }
  await new Promise((r) => setImmediate(r));
  assert.equal(posted.length, 4);
  assert.equal(posted[3].body.source_entry_id, "arch-a1");
  assert.equal(posted[3].body.content, "助手归档回答全文，含关键结论");
  assert.equal(posted[3].body.source_topic, "归档话题A");
  assert.equal(posted[3].body.selection_mode, "full");
});

// ─── C18-02: app-chat-quotes.js passes quote.topic to createBookmark ───
test("C18-02: app-chat-quotes.js passes quote.topic on data-bm-selection click", async () => {
  const src = readWeb("app-chat-quotes.js");
  assert.match(src, /const topic = quote\.topic \|\| "";\s*getSelection\(\)\.removeAllRanges\(\);\s*clear\(\);\s*if \(text\) \{\s*void shared\.createBookmark\?\.\(\{ entryId, content: text, topic,/);
});

// ─── C18-04: Sidebar scheduleRouteSidebar & replaceSessionGroups scope to .item[data-row] ───
test("C18-04: scheduleRouteSidebar and replaceSessionGroups scope to .item[data-row], preserve li & .row-act focus, and sync #nav-*", () => {
  const makeNode = (tag, attrs = {}, classes = []) => {
    const node = {
      tagName: tag.toUpperCase(),
      attrs: new Map(Object.entries(attrs)),
      dataset: {},
      classList: makeClassList(classes),
      children: [],
      parentNode: null,
      focused: false,
      getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; },
      hasAttribute(k) { return this.attrs.has(k); },
      setAttribute(k, v) { this.attrs.set(k, String(v)); },
      focus() { this.focused = true; doc.activeElement = this; },
      contains(target) {
        let cur = target;
        while (cur) { if (cur === this) return true; cur = cur.parentNode; }
        return false;
      },
      closest(sel) {
        if (sel === "li") {
          let cur = this;
          while (cur) { if (cur.tagName === "LI") return cur; cur = cur.parentNode; }
        }
        return null;
      },
      replaceWith(other) {
        const p = this.parentNode;
        if (!p) return;
        const idx = p.children.indexOf(this);
        if (idx >= 0) { p.children[idx] = other; other.parentNode = p; }
      },
      isEqualNode(other) {
        return other && this._sig === other._sig;
      },
      appendChild(c) { c.parentNode = this; this.children.push(c); return c; },
    };
    if (attrs["data-row"]) node.dataset.row = attrs["data-row"];
    if (attrs["data-row-act"]) node.dataset.rowAct = attrs["data-row-act"];
    return node;
  };

  function buildTree(rows) {
    const root = makeNode("div");
    for (const r of rows) {
      const li = makeNode("li");
      li._sig = `${r.id}:${r.active ? "1" : "0"}`;
      const item = makeNode("a", { "data-row": r.id }, r.active ? ["item", "active"] : ["item"]);
      const pin = makeNode("button", { "data-row-act": "pin", "data-row": r.id }, ["row-act", "pin-act"]);
      li.appendChild(item);
      li.appendChild(pin);
      root.appendChild(li);
    }
    const queryAll = (sel) => {
      const all = [];
      const walk = (n) => {
        for (const c of n.children) { all.push(c); walk(c); }
      };
      walk(root);
      return all.filter((el) => {
        if (sel === ".item[data-row]") return el.classList.contains("item") && el.hasAttribute("data-row");
        if (sel === ".item[data-row].active") return el.classList.contains("item") && el.hasAttribute("data-row") && el.classList.contains("active");
        const itemRow = sel.match(/^\.item\[data-row="(.+)"\]$/);
        if (itemRow) return el.classList.contains("item") && el.getAttribute("data-row") === itemRow[1];
        const actRow = sel.match(/^\[data-row-act="(.+)"\]\[data-row="(.+)"\]$/);
        if (actRow) return el.getAttribute("data-row-act") === actRow[1] && el.getAttribute("data-row") === actRow[2];
        const anyRow = sel.match(/^\[data-row="(.+)"\]$/);
        if (anyRow) return el.getAttribute("data-row") === anyRow[1];
        return false;
      });
    };
    root.querySelectorAll = queryAll;
    root.querySelector = (sel) => queryAll(sel)[0] || null;
    Object.defineProperty(root, "childElementCount", { get: () => root.children.length });
    root.replaceChildren = (frag) => {
      root.children = [...frag.children];
      for (const c of root.children) c.parentNode = root;
    };
    return root;
  }

  const navEls = {
    "#nav-duomu": { classList: makeClassList(["active"]), addEventListener() {} },
    "#nav-auto": { classList: makeClassList(), addEventListener() {} },
    "#nav-devices": { classList: makeClassList(), addEventListener() {} },
    "#nav-machines": { classList: makeClassList(), addEventListener() {} },
    "#nav-prefs": { classList: makeClassList(), addEventListener() {} },
    "#nav-changelog": { classList: makeClassList(), addEventListener() {} },
    "#nav-wb": { classList: makeClassList(), addEventListener() {} },
  };
  const groupsBox = buildTree([{ id: "p1", active: true }, { id: "p2", active: false }]);
  const doc = {
    activeElement: null,
    documentElement: { style: { setProperty() {}, removeProperty() {} } },
    addEventListener() {},
    createElement(tag) {
      if (tag === "template") {
        let content = buildTree([]);
        return {
          set innerHTML(spec) { content = buildTree(JSON.parse(spec)); },
          get content() { return content; },
        };
      }
      return makeNode(tag);
    },
  };
  groupsBox.ownerDocument = doc;

  const shared = {
    view: "pane",
    devTab: "",
    esc: (s) => String(s ?? ""),
    ico: () => "<svg/>",
    $: (sel) => (sel === "#side-groups" ? groupsBox : navEls[sel] || { classList: makeClassList(), addEventListener() {}, setAttribute() {}, style: {} }),
    store: { get: () => 0, set() {} },
    state: { agents: [], machines: [{ id: "", name: "hub", local: true, online: true }], ok: true },
    sup: { router: {}, workers: [] },
    localState: {},
    initialPaneState: {},
    renderSessions() {},
  };
  const ctx = {
    window: {},
    globalThis: null,
    document: doc,
    innerWidth: 1400,
    addEventListener() {},
    CSS: { escape: (s) => String(s) },
    matchMedia: () => ({ matches: false, addEventListener() {} }),
    requestAnimationFrame: () => 1,
    setTimeout: () => 1,
    duomuMachines: { init() {} },
    duomuIcons: { svg: () => "<svg/>" },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        const exportsObj = it.next().value || {};
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exportsObj));
        it.next();
      },
    },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(readWeb("view-state.js"), ctx);
  vm.runInNewContext(readWeb("app-sidebar.js"), ctx);

  // 1. scheduleRouteSidebar toggles ONLY .item[data-row], never .row-act, and syncs #nav-duomu immediately.
  shared.scheduleRouteSidebar("p2");
  assert.equal(navEls["#nav-duomu"].classList.contains("active"), false);
  const [li1, li2] = groupsBox.children;
  assert.equal(li1.children[0].classList.contains("active"), false);
  assert.equal(li1.children[1].classList.contains("active"), false);
  assert.equal(li2.children[0].classList.contains("active"), true);
  assert.equal(li2.children[1].classList.contains("active"), false, ".row-act must never receive .active");

  // 2. replaceSessionGroups preserves unchanged <li> DOM nodes and restores focus to .row-act button.
  const focusedPinBtn = li1.children[1];
  focusedPinBtn.focus();
  assert.equal(doc.activeElement, focusedPinBtn);

  const originalLi1 = li1;
  // Re-render with p1 active=true (matches li1._sig="p1:1") and p2 active=true (differs from li2._sig="p2:0")
  shared.replaceSessionGroups(groupsBox, JSON.stringify([{ id: "p1", active: true }, { id: "p2", active: true }]));
  assert.equal(groupsBox.children[0], originalLi1, "unchanged <li> must be preserved");
  assert.equal(doc.activeElement, groupsBox.children[0].children[1], "focus must stay on .row-act pin button");
});

// ─── C18-05: Lark artifact reader goToSource ignores KB [data-msg-id] outside visible .conv-card ───
test("C18-05: goToSource ignores KB data-msg-id outside .conv-card and hidden .conv-card, falling back to messageLocator", async () => {
  const mkEl = (attrs = {}, { card = null, hiddenAncestor = false } = {}) => ({
    nodeType: 1,
    attrs: new Map(Object.entries(attrs)),
    scrolled: false,
    focused: false,
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; },
    setAttribute(k, v) { this.attrs.set(k, String(v)); },
    removeAttribute(k) { this.attrs.delete(k); },
    closest(sel) {
      if (sel === ".conv-card") return card;
      if (sel === "[hidden]") return hiddenAncestor ? {} : null;
      return null;
    },
    scrollIntoView() { this.scrolled = true; },
    focus() { this.focused = true; },
  });

  // Scenario A: KB card outside .conv-card + hidden inbox .conv-card -> must fall back to messageLocator
  const hiddenCard = mkEl({ "data-conv-id": "larkx:c1" }, { hiddenAncestor: true });
  const hiddenMsg = mkEl({ "data-msg-id": "m1" }, { card: hiddenCard });
  const locatedNode = mkEl({ "data-msg-id": "m1" }, { card: mkEl({ "data-conv-id": "larkx:c1" }) });
  const locatorCalls = [];

  let domConvCardMatches = [hiddenMsg];
  const rootEl = {
    hidden: false,
    className: "",
    id: "",
    innerHTML: "",
    attrs: new Map(),
    listeners: {},
    setAttribute(k, v) { this.attrs.set(k, String(v)); },
    getAttribute(k) { return this.attrs.get(k) ?? null; },
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
    contains: () => true,
    querySelector(sel) {
      if (sel === "[data-lk-body]") return { innerHTML: "", querySelector: () => null, querySelectorAll: () => [], addEventListener() {} };
      if (sel === "[data-lk-tabs]") return { hidden: true, innerHTML: "" };
      if (sel === "[data-lk-scroll]") return { scrollTop: 0, focus() {}, addEventListener() {}, scrollTo() {} };
      if (sel === "[data-lk-source-status]") return { textContent: "" };
      return null;
    },
    querySelectorAll: () => [],
  };
  let rootCreated = false;
  const doc = {
    createElement(tag) {
      if (tag === "section" && !rootCreated) {
        rootCreated = true;
        return rootEl;
      }
      return {
        tagName: String(tag).toUpperCase(),
        innerHTML: "",
        style: {},
        attrs: new Map(),
        setAttribute(k, v) { this.attrs.set(k, String(v)); },
        getAttribute(k) { return this.attrs.get(k) ?? null; },
        addEventListener() {},
        appendChild() {},
        querySelector: () => null,
        querySelectorAll: () => [],
      };
    },
    body: { appendChild() {} },
    addEventListener() {},
    querySelectorAll(sel) {
      if (sel === '.conv-card [data-msg-id="m1"]') return domConvCardMatches;
      return [];
    },
    querySelector(sel) {
      if (String(sel).includes("data-msg-id")) {
        throw new Error("goToSource must not use unscoped document.querySelector('[data-msg-id=...]'); KB nodes would hijack it");
      }
      return null;
    },
  };
  const ctx = {
    window: {},
    globalThis: null,
    document: doc,
    innerWidth: 1400,
    addEventListener() {},
    CSS: { escape: (s) => String(s) },
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    MutationObserver: class { observe() {} disconnect() {} },
    requestAnimationFrame: (fn) => { fn(); return 0; },
    setTimeout,
    clearTimeout,
    URL,
    URLSearchParams,
    AbortController,
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  for (const name of [
    "app-sheet-grid.js",
    "app-lark-artifact-core.js",
    "app-lark-artifact-doc.js",
    "app-lark-artifact-sheet.js",
    "app-lark-artifact-store.js",
    "app-lark-artifact-lookup.js",
    "app-lark-artifact-view.js",
    "app-lark-artifact-launch.js",
    "app-lark-artifact-reader.js",
  ]) {
    vm.runInNewContext(readWeb(name), ctx);
  }

  const reader = ctx.duomuLarkReader;
  reader.configure({
    api: async () => ({
      artifact: "a",
      share: "s",
      kind: "sheet",
      format: "csv",
      url: "https://team.feishu.cn/sheets/s1",
      browser_url: "https://team.feishu.cn/sheets/s1",
      title: "测试表格",
      content: "[row=1] A,B\n[row=2] 1,2",
      row_indices: [1, 2],
      col_indices: ["A", "B"],
      location: { sheet_id: "sh1", sheet_title: "Sheet1", requested_range: "A1:B2", actual_range: "A1:B2" },
    }),
    locateMessage: async (conv, id) => {
      locatorCalls.push([conv, id]);
      return locatedNode;
    },
  });
  reader.applyExtensionState([{ manifest: { id: "larkx" }, setting: { enabled: true } }]);
  await reader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/d1" });
  const goBtn = {
    hasAttribute: (k) => k === "data-lk-source-jump",
    getAttribute: () => null,
    closest(sel) { return sel.includes("data-lk-source-jump") ? goBtn : null; },
  };
  for (const fn of rootEl.listeners.click || []) {
    fn({ target: goBtn, preventDefault() {}, stopPropagation() {} });
  }
  await new Promise((r) => setTimeout(r, 10));
  assert.deepEqual(locatorCalls, [["larkx:c1", "m1"]]);
  assert.equal(locatedNode.scrolled, true);

  // Scenario B: visible .conv-card with matching data-conv-id uses fast path without messageLocator
  const visibleCard = mkEl({ "data-conv-id": "larkx:c1" }, { hiddenAncestor: false });
  const visibleMsg = mkEl({ "data-msg-id": "m1" }, { card: visibleCard });
  domConvCardMatches = [visibleMsg];
  locatorCalls.length = 0;
  await reader.openMessage({ conv: "larkx:c1", messageId: "m1", url: "https://team.feishu.cn/docx/d1" });
  for (const fn of rootEl.listeners.click || []) {
    fn({ target: goBtn, preventDefault() {}, stopPropagation() {} });
  }
  await new Promise((r) => setTimeout(r, 10));
  assert.deepEqual(locatorCalls, []);
  assert.equal(visibleMsg.scrolled, true);
});

// ─── C17-07: Bookmark search preserves #bm-panel-q input during IME composition and updates results in-place ───
test("C17-07: bookmark search ignores input/periodic render during IME composition and patches results in place", () => {
  const panelListeners = {};
  const resultsEl = { innerHTML: "" };
  const clearBtnEl = { hidden: true };
  const inputEl = { id: "bm-panel-q", value: "", focus() {}, setSelectionRange() {} };
  let innerHTMLWrites = 0;
  let panelHTML = "";

  const doc = {
    activeElement: inputEl,
    addEventListener() {},
    querySelectorAll: () => [],
    createElement() {
      let raw = "";
      return {
        set innerHTML(v) { raw = v; },
        get innerHTML() { return raw; },
        querySelector(sel) {
          if (sel === "[data-bm-results]") {
            const m = raw.match(/data-bm-results>([\s\S]*)<\/div>$/);
            return m ? { innerHTML: m[1] } : null;
          }
          return null;
        },
      };
    },
  };
  const taskPanel = {
    hidden: false,
    _html: "",
    ownerDocument: doc,
    get innerHTML() { return panelHTML; },
    set innerHTML(v) { innerHTMLWrites++; panelHTML = v; },
    addEventListener(type, fn) { (panelListeners[type] ||= []).push(fn); },
    querySelector(sel) {
      if (sel === "[data-bm-results]") return resultsEl;
      if (sel === "#bm-panel-q") return inputEl;
      if (sel === "[data-bm-q-clear]") return clearBtnEl;
      return null;
    },
  };

  let renderCount = 0;
  const shared = {
    esc: (s) => String(s ?? ""),
    reEsc: (s) => String(s ?? "").replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    $: (sel) => (sel === "#task-panel" ? taskPanel : null),
    toast() {},
    api: async () => ({ items: [] }),
    chatEntries: () => [],
    narrow: () => false,
    taskAuthenticated: false,
    renderTaskPanel() {
      renderCount++;
      if (doc.activeElement?.id === "bm-panel-q" && shared.bmInputComposing) return;
      const html = shared.taskBookmarks().html;
      if (taskPanel._html !== html) {
        if (doc.activeElement?.id === "bm-panel-q" && shared.patchBookmarkPanel(taskPanel)) {
          taskPanel._html = html;
        } else {
          taskPanel.innerHTML = taskPanel._html = html;
        }
      }
    },
  };

  const ctx = {
    window: {},
    globalThis: null,
    document: doc,
    innerWidth: 1400,
    addEventListener() {},
    CSS: { escape: (s) => String(s) },
    duomuApp: {
      register(gen) {
        const it = gen(shared);
        const exportsObj = it.next().value || {};
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(exportsObj));
        it.next();
      },
    },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(readWeb("bookmarks.js"), ctx);
  vm.runInNewContext(readWeb("app-bookmarks.js"), ctx);

  // Seed two bookmarks directly into local store
  shared.bookmarks.push(
    { id: "b1", title: "中文书签标题", content: "正文甲", tags: [], source_entry_id: "e-1", created_at: 100 },
    { id: "b2", title: "English Note", content: "正文乙", tags: [], source_entry_id: "e-2", created_at: 200 },
  );
  taskPanel._html = shared.taskBookmarks().html;
  resultsEl.innerHTML = "initial";

  // 1. Start IME composition -> input events with isComposing must NOT trigger render or rewrite innerHTML
  for (const fn of panelListeners.compositionstart || []) fn({ target: inputEl });
  assert.equal(shared.bmInputComposing, true);
  inputEl.value = "zhong'wen";
  for (const fn of panelListeners.input || []) fn({ target: inputEl, isComposing: true });
  assert.equal(renderCount, 0, "input during composition must not re-render");
  // Simulated 10s periodic refresh while composing must also skip innerHTML rewrite
  shared.renderTaskPanel();
  assert.equal(innerHTMLWrites, 0, "periodic render during composition must not rewrite taskPanel.innerHTML");

  // 2. End composition with committed Chinese text -> patches [data-bm-results] in-place, 0 full innerHTML rewrites
  inputEl.value = "中文";
  for (const fn of panelListeners.compositionend || []) fn({ target: inputEl });
  assert.equal(shared.bmInputComposing, false);
  assert.equal(innerHTMLWrites, 0, "in-place patch must never destroy #bm-panel-q via taskPanel.innerHTML");
  assert.match(resultsEl.innerHTML, /<mark>中文<\/mark>书签标题/);
  assert.doesNotMatch(resultsEl.innerHTML, /English Note/);
  assert.equal(clearBtnEl.hidden, false);

  // 3. P1-2 regression: clicking [data-bm-q-clear] while #bm-panel-q stays focused (Safari/WebKit)
  //    clears bmComposing and syncs inputEl.value back to "" in place.
  for (const fn of panelListeners.compositionstart || []) fn({ target: inputEl });
  assert.equal(shared.bmInputComposing, true);
  const clearTarget = { closest: (sel) => (sel === "[data-bm-q-clear]" ? clearBtnEl : null) };
  for (const fn of panelListeners.click || []) fn({ target: clearTarget, stopPropagation() {} });
  assert.equal(shared.bmInputComposing, false);
  assert.equal(inputEl.value, "", "clear button must sync focused #bm-panel-q input.value to empty");
  assert.equal(clearBtnEl.hidden, true);
  assert.equal(innerHTMLWrites, 0);
  assert.match(resultsEl.innerHTML, /English Note/);

  // 4. P1-2 regression: external openBookmarksPanel({ entryFilter }) while #bm-panel-q stays focused
  //    resets bmFilter.q and syncs inputEl.value to "" via patchBookmarkPanel.
  inputEl.value = "中文";
  for (const fn of panelListeners.input || []) fn({ target: inputEl, isComposing: false });
  assert.equal(clearBtnEl.hidden, false);
  shared.openBookmarksPanel({ entryFilter: "e-2" });
  assert.equal(inputEl.value, "", "openBookmarksPanel({ entryFilter }) must clear stale text from focused #bm-panel-q");
  assert.equal(clearBtnEl.hidden, true);
  assert.equal(innerHTMLWrites, 0);
  assert.match(resultsEl.innerHTML, /English Note/);
  assert.doesNotMatch(resultsEl.innerHTML, /中文书签标题/);
});

// ─── C17-12: KB refreshEntries discards stale filter/load-more responses via monotonic entriesSeq ───
test("C17-12: rapid KB kind filter switch and load-more discard stale slow responses", async () => {
  const { shared, dispatch, globals, ext } = kbHarness();
  globals.duomuExt = ext;
  const deferred = [];
  const detailCalls = [];
  const toasts = [];
  shared.toast = (msg) => toasts.push(msg);
  Object.defineProperty(shared, "renderKBDetail", { value: (id) => { detailCalls.push(id); }, configurable: true });
  // Initial render binds delegated click listeners.
  shared.api = async () => ({ entries: [], total: 0, has_more: false, counts: { all: 0 } });
  await shared.renderKBLibrary();
  detailCalls.length = 0;

  shared.api = (path) => new Promise((resolve) => {
    deferred.push({ path, resolve });
  });

  // 1. Click "project" filter (req 0, slow), then immediately click "topic" filter (req 1, fast).
  dispatch("click", { closest: (sel) => (sel === "button" ? { dataset: { kbKind: "project" } } : null) });
  dispatch("click", { closest: (sel) => (sel === "button" ? { dataset: { kbKind: "topic" } } : null) });
  assert.equal(deferred.length, 2);

  // Resolve newer "topic" first.
  deferred[1].resolve({
    entries: [{ object_id: "topic-1", kind: "topic", title: "主题1", status: "active", updated_at: 20 }],
    total: 5,
    has_more: true,
    counts: { all: 5, topic: 5 },
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.deepEqual(toasts, []);
  assert.deepEqual(shared.kbHelpers.state.entries.map((e) => e.object_id), ["topic-1"]);
  assert.deepEqual(detailCalls, ["topic-1"]);

  // Now resolve stale "project" late -> must be discarded completely!
  deferred[0].resolve({
    entries: [{ object_id: "proj-stale", kind: "project", title: "旧项目", status: "active", updated_at: 10 }],
    total: 1,
    has_more: false,
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.deepEqual(shared.kbHelpers.state.entries.map((e) => e.object_id), ["topic-1"]);
  assert.deepEqual(detailCalls, ["topic-1"]);

  // 2. Click "load more" (req 2, slow), then switch filter to "project" (req 3, fast).
  dispatch("click", { closest: (sel) => (sel === "button" ? { dataset: { kbLoadMore: "" } } : null) });
  assert.equal(shared.kbHelpers.state.entriesLoadingMore, true);
  dispatch("click", { closest: (sel) => (sel === "button" ? { dataset: { kbKind: "project" } } : null) });
  assert.equal(shared.kbHelpers.state.entriesLoadingMore, false);
  assert.equal(deferred.length, 4);

  deferred[3].resolve({
    entries: [{ object_id: "proj-1", kind: "project", title: "项目1", status: "active", updated_at: 30 }],
    total: 2,
    has_more: true,
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.deepEqual(shared.kbHelpers.state.entries.map((e) => e.object_id), ["proj-1"]);

  // Late load-more from "topic" must NOT append into "project" entries!
  deferred[2].resolve({
    entries: [{ object_id: "topic-2", kind: "topic", title: "主题2", status: "active", updated_at: 15 }],
    total: 5,
    has_more: false,
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.deepEqual(shared.kbHelpers.state.entries.map((e) => e.object_id), ["proj-1"]);

  // 3. P1-1 regression: in-flight load-more preempted by a non-filter !append refreshKBEntries()
  //    (e.g. SSE kb_rev or detail mutation) must reset entriesLoadingMore so load-more stays clickable.
  dispatch("click", { closest: (sel) => (sel === "button" ? { dataset: { kbLoadMore: "" } } : null) });
  assert.equal(shared.kbHelpers.state.entriesLoadingMore, true);
  assert.equal(deferred.length, 5);

  const bgRefresh = shared.refreshKBEntries({ preserveSelection: true });
  assert.equal(shared.kbHelpers.state.entriesLoadingMore, false, "non-append refreshEntries must clear entriesLoadingMore");
  assert.equal(deferred.length, 6);

  // Resolve the preempting !append refresh first, then the stale load-more late.
  deferred[5].resolve({
    entries: [{ object_id: "proj-1-fresh", kind: "project", title: "项目1新", status: "active", updated_at: 40 }],
    total: 3,
    has_more: true,
  });
  await bgRefresh;
  shared.patchKBListBody();
  assert.doesNotMatch(shared.$("#kb-list-scroll").innerHTML, /data-kb-load-more[^>]*disabled/);

  deferred[4].resolve({
    entries: [{ object_id: "proj-stale-page", kind: "project", title: "过期分页", status: "active", updated_at: 12 }],
    total: 2,
    has_more: false,
  });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(shared.kbHelpers.state.entriesLoadingMore, false);
  assert.deepEqual(shared.kbHelpers.state.entries.map((e) => e.object_id), ["proj-1-fresh"]);

  // Clicking load-more again must work and dispatch a fresh append request.
  dispatch("click", { closest: (sel) => (sel === "button" ? { dataset: { kbLoadMore: "" } } : null) });
  assert.equal(shared.kbHelpers.state.entriesLoadingMore, true);
  assert.equal(deferred.length, 7);
});
