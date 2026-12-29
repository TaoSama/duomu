import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB = path.join(ROOT, "web");
const readWeb = (name) => readFileSync(path.join(WEB, name), "utf8");

// Bindings of a self-contained page module, for a fixture's `shared`.
function pageModule(name, globals = {}) {
  let module;
  vm.runInNewContext(readWeb(name), { ...globals, duomuApp: { register(fn) { module = fn({}); } } }, { filename: name });
  const { value } = module.next();
  module.next();
  return value;
}

function makeStore(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    map,
    get(k, d = null) { return map.has(k) ? map.get(k) : d; },
    set(k, v) { map.set(k, v); return true; },
  };
}

function makeElement(id) {
  const classes = new Set();
  const attrs = new Map();
  const listeners = new Map();
  const children = [];
  const el = {
    id,
    tagName: "DIV",
    className: "",
    hidden: false,
    textContent: "",
    innerHTML: "",
    scrollTop: 0,
    scrollLeft: 0,
    href: "",
    dataset: {},
    children,
    classList: {
      add: (...cs) => cs.forEach((c) => classes.add(c)),
      remove: (...cs) => cs.forEach((c) => classes.delete(c)),
      toggle: (c, force) => {
        const on = force === undefined ? !classes.has(c) : !!force;
        if (on) classes.add(c); else classes.delete(c);
        return on;
      },
      contains: (c) => classes.has(c),
    },
    attrs,
    setAttribute(k, v) { attrs.set(k, String(v)); },
    removeAttribute(k) { attrs.delete(k); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    nextElementSibling: null,
    focused: false,
    focus() { el.focused = true; },
    addEventListener(type, fn) { listeners.set(type, fn); },
    append(...nodes) { children.push(...nodes); },
    remove() { el._removed = true; },
    querySelector(sel) {
      if (sel === ".fv-diff-meta-wrap") {
        return children.find((c) => c && c.className === "fv-diff-meta-wrap" && !c._removed) || null;
      }
      return null;
    },
    _listeners: listeners,
    _classes: classes,
  };
  return el;
}

function makeDocument() {
  return {
    createElement(tag) {
      const node = makeElement("");
      node.tagName = tag.toUpperCase();
      return node;
    },
  };
}

function loadI18n(lang = "zh") {
  const sandbox = { console, window: {}, globalThis: null };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("i18n.js"), sandbox, { filename: "i18n.js" });
  vm.runInContext(readWeb("i18n-reader.js"), sandbox, { filename: "i18n-reader.js" });
  sandbox.DuomuI18n.setLang(lang, { persist: false, notify: false });
  return sandbox.DuomuI18n;
}

function loadRendering({ i18n = loadI18n("zh"), fetchFileDiff = async () => null } = {}) {
  const elements = new Map();
  for (const sel of [
    "#fv-body", "#rv-body", "#rv-scroller", "#fv-wrap", "#rv-wrap",
    "#fv-diff", "#rv-diff", "#fv-path", "#rv-path",
    "#fv-lang", "#rv-lang", "#fv-copy-wrap", "#rv-copy-wrap",
    "#fv-copy", "#rv-copy", "#fv-dl", "#rv-dl", "#fv-wide",
  ]) {
    elements.set(sel, makeElement(sel.slice(1)));
  }
  const shared = {
    store: makeStore(),
    $: (sel) => elements.get(sel) ?? null,
    esc: (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    fmtSize: (n) => `${n} B`,
    detectCodeLang: () => ({ id: "go", label: "Go" }),
    ...pageModule("app-file-rows.js"),
    HL_MAX_BYTES: 1 << 20,
    HL_MAX_LINES: 5000,
    highlightCode: (s) => s,
    splitHighlightedLines: (s) => s.split("\n"),
    md: (s) => `<p>${s}</p>`,
    HTML_EXT: /\.html?$/i,
    MD_EXT: /\.(md|markdown|mdx)$/i,
    quoteSelection: { clear() { shared._quoteCleared = (shared._quoteCleared || 0) + 1; } },
    bindQuoteRoot(cur, prefix) { shared._boundQuotes = (shared._boundQuotes || 0) + 1; cur.root = elements.get("#" + prefix + "-body"); },
    feedbackFileLink(p, m, same, diff) {
      return bindings.wideFileHash(p, m, null, same, false, diff);
    },
    fetchFileDiff,
    view: "collie",
  };
  let generator = null;
  const sandbox = {
    console,
    URLSearchParams,
    AbortController,
    document: makeDocument(),
    DuomuI18n: i18n,
    duomuApp: { register(fn) { generator = fn(shared); } },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-file-preview-rendering.js"), sandbox, { filename: "app-file-preview-rendering.js" });
  const bindings = generator.next().value;
  generator.next();
  return { bindings, shared, elements, i18n };
}

test("parseUnifiedPatch parses hunks, line numbers, additions, deletions and no-newline meta", () => {
  const { bindings } = loadRendering();
  const patch = [
    "--- a/internal/duomu/files.go",
    "+++ b/internal/duomu/files.go",
    "@@ -10,4 +10,5 @@ func f() {",
    " ctx1",
    "-del1",
    "+add1",
    "+add2",
    " ctx2",
    "\\ No newline at end of file",
    "",
  ].join("\n");
  const parsed = bindings.parseUnifiedPatch(patch);
  assert.equal(parsed.maxLine, 13);
  assert.deepEqual(
    Array.from(parsed.rows, (r) => [r.kind, r.old ?? null, r.nw ?? null, r.text]),
    [
      ["hunk", null, null, "@@ -10,4 +10,5 @@ func f() {"],
      ["ctx", 10, 10, "ctx1"],
      ["del", 11, null, "del1"],
      ["add", null, 11, "add1"],
      ["add", null, 12, "add2"],
      ["ctx", 12, 13, "ctx2"],
      ["meta", null, null, "\\ No newline at end of file"],
    ],
  );
});

test("renderInlineDiffBody uses CSP-safe digit classes without inline style, sr-only prefixes, and clean empty state", () => {
  const { bindings, elements, i18n } = loadRendering({ i18n: loadI18n("zh") });
  const body = elements.get("#fv-body");

  bindings.renderInlineDiffBody(body, {
    status: "modified",
    base: "HEAD",
    added: 1,
    removed: 1,
    truncated: true,
    patch: "--- a/a.go\n+++ b/a.go\n@@ -120,2 +120,2 @@\n-old\n+new\n ctx\n",
  }, "fv-code-src", false);

  assert.equal(body._classes.has("is-code"), true);
  assert.match(body.innerHTML, /class="fv-code fv-diff fv-ln-d3"/, "3-digit line numbers use fv-ln-d3");
  assert.doesNotMatch(body.innerHTML, /\bstyle=/, "strict CSP: zero inline style attributes in diff markup");
  assert.match(body.innerHTML, /id="fv-code-src" role="region" aria-label="Git 改动内容"/);
  assert.match(body.innerHTML, /data-del-ln="120"/, "deleted rows carry data-del-ln for narrow single-column gutter");
  assert.match(body.innerHTML, /<span class="sr-only">新增行：<\/span>/);
  assert.match(body.innerHTML, /<span class="sr-only">删除行：<\/span>/);
  assert.match(body.innerHTML, /改动较长，仅显示前 1 MB。/);

  // Switch to English and test clean empty state.
  i18n.setLang("en", { persist: false, notify: false });
  bindings.renderInlineDiffBody(body, { status: "clean", base: "HEAD" }, "fv-code-src", false);
  assert.equal(body._classes.has("is-code"), false);
  assert.match(body.innerHTML, /No uncommitted changes/);
  assert.match(body.innerHTML, /data-fv-diff-back>Back to full file<\/button>/);
  assert.doesNotMatch(body.innerHTML, /<svg/, "quiet empty state omits redundant decorative icons");
});

test("toggleFileDiff switches in place, tracks per-mode scroll, updates #fv-wide &diff=1, and refreshes i18n live", async () => {
  const i18n = loadI18n("zh");
  const mod = loadRendering({
    i18n,
    fetchFileDiff: async () => ({
      status: "untracked",
      base: "",
      rel_path: "new.go",
      added: 2,
      removed: 0,
      truncated: false,
      patch: "--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+package p\n+var x = 1\n",
    }),
  });
  const cur = {
    reqPath: "/repo/new.go",
    path: "/repo/new.go",
    machine: "",
    rawText: "package p\nvar x = 1\n",
    truncated: false,
    size: 20,
    canDl: true,
    sameMachine: false,
    isMarkdown: false,
    langLabel: "Go",
  };
  mod.bindings.fvCur = cur;
  mod.bindings.fileSeq = 7;

  mod.bindings.probeFileDiff("fv", cur, 7);
  await new Promise((r) => setTimeout(r, 0));

  const diffBtn = mod.elements.get("#fv-diff");
  assert.equal(diffBtn.hidden, false);
  assert.equal(diffBtn.getAttribute("aria-pressed"), "false");
  assert.equal(diffBtn.dataset.dirty, "true");
  assert.equal(diffBtn.dataset.tip, "查看 Git 改动");

  // Scroll full text (both vertical & horizontal), toggle into Diff -> starts at (0, 0), #fv-wide gets diff=1.
  const body = mod.elements.get("#fv-body");
  body.scrollTop = 175;
  body.scrollLeft = 88;
  mod.bindings.toggleFileDiff("fv");
  assert.equal(cur.diffOn, true);
  assert.equal(diffBtn.getAttribute("aria-pressed"), "true");
  assert.equal(diffBtn.dataset.tip, "返回全文预览");
  assert.equal(body.scrollTop, 0);
  assert.equal(body.scrollLeft, 0);
  assert.match(mod.elements.get("#fv-wide").href, /diff=1/);
  assert.equal(mod.elements.get("#fv-copy").dataset.tip, "复制改动");
  assert.equal(mod.elements.get("#fv-copy-wrap").hidden, false);

  // Check path inline stat (untracked) & online zh -> en switch while preserving diff scrollTop & scrollLeft.
  body.scrollTop = 42;
  body.scrollLeft = 140;
  const pathEl = mod.elements.get("#fv-path");
  assert.equal(pathEl._classes.has("fv-has-diff-meta"), true);
  assert.equal(pathEl.querySelector(".fv-diff-meta-wrap").children[1].children[0].textContent, "未跟踪");

  i18n.setLang("en", { persist: false, notify: true });
  assert.equal(diffBtn.dataset.tip, "Back to full file");
  assert.equal(pathEl.querySelector(".fv-diff-meta-wrap").children[1].children[0].textContent, "Untracked");
  assert.equal(body.scrollTop, 42, "live language switch preserves diff scrollTop");
  assert.equal(body.scrollLeft, 140, "live language switch preserves diff scrollLeft");

  // Toggle back to full text -> restores (175, 88) scroll & removes diff=1 & clears path stat.
  mod.bindings.toggleFileDiff("fv");
  assert.equal(cur.diffOn, false);
  assert.equal(body.scrollTop, 175);
  assert.equal(body.scrollLeft, 88);
  assert.doesNotMatch(mod.elements.get("#fv-wide").href, /diff=1/);
  assert.equal(pathEl._classes.has("fv-has-diff-meta"), false);

  // Toggle back to diff -> restores diff (42, 140) independently.
  mod.bindings.toggleFileDiff("fv");
  assert.equal(body.scrollTop, 42);
  assert.equal(body.scrollLeft, 140);

  // Truncated diff hides copy button (#fv-copy-wrap) to avoid copying partial patches (R1 P1 #6).
  cur.diffState = { ...cur.diffState, truncated: true };
  mod.bindings.refreshFileDiffI18n();
  assert.equal(mod.elements.get("#fv-copy-wrap").hidden, true, "truncated diff must hide copy button");
});

test("plain text file removes is-code and restores cur.code=false when toggling back from Git diff", async () => {
  const mod = loadRendering({
    fetchFileDiff: async () => ({
      status: "modified",
      base: "HEAD",
      rel_path: "LICENSE",
      added: 1,
      removed: 1,
      truncated: false,
      patch: "--- a/LICENSE\n+++ b/LICENSE\n@@ -1 +1 @@\n-old\n+new\n",
    }),
  });
  mod.shared.detectCodeLang = () => null;
  mod.shared.bindQuoteRoot = (cur, prefix) => {
    const body = mod.elements.get("#" + prefix + "-body");
    cur.root = body;
    cur.code = body.classList.contains("is-code");
  };
  const body = mod.elements.get("#fv-body");
  const cur = {
    reqPath: "/repo/LICENSE",
    path: "/repo/LICENSE",
    machine: "",
    rawText: "MIT License\nCopyright\n",
    truncated: false,
    size: 22,
    canDl: true,
    sameMachine: false,
    isMarkdown: false,
    langLabel: "",
  };
  mod.bindings.fvCur = cur;
  mod.bindings.fileSeq = 9;

  // Initial plain-text render must not set is-code.
  mod.bindings.renderCodeBody(body, cur.reqPath, cur.rawText, "", "fv-code-src", false);
  mod.shared.bindQuoteRoot(cur, "fv");
  assert.equal(body.classList.contains("is-code"), false);
  assert.equal(cur.code, false);

  mod.bindings.probeFileDiff("fv", cur, 9);
  await new Promise((r) => setTimeout(r, 0));

  // Toggle into diff -> sets is-code.
  mod.bindings.toggleFileDiff("fv");
  assert.equal(cur.diffOn, true);
  assert.equal(body.classList.contains("is-code"), true);

  // Toggle back to full plain text -> clears is-code and restores cur.code=false.
  mod.bindings.toggleFileDiff("fv");
  assert.equal(cur.diffOn, false);
  assert.equal(body.classList.contains("is-code"), false, "plain text must remove is-code when leaving diff");
  assert.equal(cur.code, false, "plain text must restore cur.code=false when leaving diff");
});

test("invokeCopy refuses to copy truncated diff patches and copies complete patches cleanly", async () => {
  const copied = [];
  const commandListeners = [];
  const copyBtn = makeElement("fv-copy");
  const copyTip = makeElement("fv-copy-tip");
  copyBtn.nextElementSibling = copyTip;
  const srcTarget = makeElement("fv-code-src");

  const cur = {
    diffOn: true,
    diffState: {
      status: "modified",
      truncated: true,
      patch: "--- a/big.go\n+++ b/big.go\n@@ -1 +1 @@\n-a\n+b\n",
    },
    rawText: "full text",
  };
  const shared = {
    fvCur: cur,
    rvCur: null,
    FILE_COPY_MAX: 20 << 20,
    toast: () => {},
    $: () => null,
    $$: () => [],
  };
  let gen = null;
  const sandbox = {
    console,
    setTimeout: (fn) => { return 0; },
    clearTimeout: () => {},
    setInterval: () => 0,
    clearInterval: () => {},
    requestAnimationFrame: (fn) => fn(),
    addEventListener: () => {},
    removeEventListener: () => {},
    getSelection: () => null,
    MutationObserver: class { observe() {} disconnect() {} },
    isSecureContext: true,
    navigator: {
      clipboard: {
        writeText: async (text) => { copied.push(text); },
      },
    },
    window: { CommandEvent: function CommandEvent() {}, addEventListener: () => {}, isSecureContext: true },
    document: {
      body: {},
      addEventListener(ev, fn) {
        if (ev === "command") commandListeners.push(fn);
      },
    },
    duomuApp: { register(fn) { gen = fn(shared); } },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-file-feedback-message-actions.js"), sandbox, { filename: "app-file-feedback-message-actions.js" });
  gen.next();
  gen.next();

  assert.equal(commandListeners.length, 1);
  // 1. Truncated diff -> must NOT write partial patch to clipboard and marks data-failed.
  commandListeners[0]({ command: "--copy", source: copyBtn, target: srcTarget });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(copied.length, 0, "truncated diff must never write partial patch to clipboard");
  assert.equal(copyBtn.getAttribute("data-failed"), "");

  // 2. Complete diff -> writes exact patch to clipboard.
  cur.diffState.truncated = false;
  commandListeners[0]({ command: "--copy", source: copyBtn, target: srcTarget });
  await new Promise((r) => setTimeout(r, 0));
  assert.deepEqual(copied, [cur.diffState.patch]);
  assert.equal(copyBtn.getAttribute("data-copied"), "");
});

test("fetchFileDiff reuses cross-hub auth/untag and silently returns null on legacy 404 or 503", async () => {
  const calls = [];
  let nextResp = {
    ok: true,
    status: 200,
    headers: { get: (k) => (k === "Content-Type" ? "application/json" : null) },
    json: async () => ({ status: "modified", base: "HEAD", added: 1, removed: 0, patch: "--- a/x\n+++ b/x\n" }),
  };
  const shared = {
    hubOf: (m) => (m.includes("!h2") ? { id: "h2", url: "https://h2.example", token: "tok123" } : null),
    untag: (m) => m.replace(/!h2$/, ""),
    state: { machines: [] },
    esc: (s) => s,
    routeReq: (u) => ({ url: u, hub: null }),
    IMG_FIXED: /^$/,
  };
  let gen = null;
  const sandbox = {
    console,
    URLSearchParams,
    AbortController,
    AbortSignal,
    window: {},
    fetch: async (url, init) => {
      calls.push({ url, init });
      return nextResp;
    },
    duomuApp: { register(fn) { gen = fn(shared); } },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-file-fetch.js"), sandbox, { filename: "app-file-fetch.js" });
  const bindings = gen.next().value;
  gen.next();

  const ok = await bindings.fetchFileDiff("/repo/a.go", "dev1!h2", new AbortController().signal);
  assert.equal(ok.status, "modified");
  assert.equal(calls[0].url, "https://h2.example/api/file/diff?path=%2Frepo%2Fa.go&machine=dev1");
  assert.equal(calls[0].init.headers.Authorization, "Bearer tok123");
  assert.equal(calls[0].init.credentials, "omit");

  // Legacy node plain-text 404 -> silent null.
  nextResp = {
    ok: false,
    status: 404,
    headers: { get: () => "text/plain; charset=utf-8" },
    body: { cancel: async () => {} },
  };
  assert.equal(await bindings.fetchFileDiff("/repo/a.go", "old-node"), null);

  // Offline node 503 -> silent null.
  nextResp = {
    ok: false,
    status: 503,
    headers: { get: () => "application/json" },
    body: { cancel: async () => {} },
  };
  assert.equal(await bindings.fetchFileDiff("/repo/a.go", "offline-node"), null);
});

test("shipped shell markup, i18n dictionary, and CSS wiring match specification", () => {
  const views = readWeb("shell-views.js");
  // #fv-diff placed immediately left of #fv-dl, #rv-diff left of #rv-dl.
  assert.match(views, /id="fv-diff"[\s\S]{0,600}id="fv-dl"/);
  assert.match(views, /id="rv-diff"[\s\S]{0,600}id="rv-dl"/);

  const i18n = readWeb("i18n-reader.js");
  for (const key of [
    "reader.viewDiff",
    "reader.backFull",
    "reader.backFullBtn",
    "reader.noUncommitted",
    "reader.untrackedBadge",
    "reader.diffRegion",
    "reader.diffAddedSr",
    "reader.diffRemovedSr",
  ]) {
    assert.ok(i18n.includes(`"${key}"`), `missing i18n key ${key}`);
  }
});
