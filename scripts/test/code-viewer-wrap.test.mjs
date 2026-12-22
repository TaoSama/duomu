import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const WEB = path.join(ROOT, "web");
const readWeb = (name) => readFileSync(path.join(WEB, name), "utf8");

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
  return {
    id,
    hidden: false,
    dataset: {},
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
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
    addEventListener(type, fn) { listeners.set(type, fn); },
    _listeners: listeners,
    _classes: classes,
  };
}

// Load app-file-preview-rendering.js the way the browser does: the module
// registers a generator; the first next() publishes bindings, the second runs
// its top-level wiring.
function loadRenderingModule({ store = makeStore(), elements = new Map() } = {}) {
  const fvBody = makeElement("fv-body");
  const rvBody = makeElement("rv-body");
  const fvWrap = makeElement("fv-wrap");
  const rvWrap = makeElement("rv-wrap");
  for (const [sel, el] of [
    ["#fv-body", fvBody], ["#rv-body", rvBody], ["#fv-wrap", fvWrap], ["#rv-wrap", rvWrap],
  ]) elements.set(sel, el);
  const $ = (sel) => elements.get(sel) ?? null;
  const shared = { store, $ };
  let generator = null;
  const sandbox = {
    console,
    DuomuI18n: undefined,
    duomuApp: {
      register(fn) { generator = fn(shared); },
    },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-file-preview-rendering.js"), sandbox, { filename: "app-file-preview-rendering.js" });
  assert.ok(generator, "module must register");
  const bindings = generator.next().value;
  generator.next();
  return { bindings, shared, store, elements: { fvBody, rvBody, fvWrap, rvWrap } };
}

test("soft wrap defaults off: no class, aria-pressed false, buttons hidden", () => {
  const { bindings, elements } = loadRenderingModule();
  assert.equal(bindings.wrapPreference(), false);
  assert.equal(elements.fvBody._classes.has("wrap-on"), false);
  assert.equal(elements.rvBody._classes.has("wrap-on"), false);
  assert.equal(elements.fvWrap.getAttribute("aria-pressed"), "false");
  assert.equal(elements.rvWrap.getAttribute("aria-pressed"), "false");
  assert.equal(elements.fvWrap.hidden, true);
  assert.equal(elements.rvWrap.hidden, true);
});

test("enabling persists code-wrap and paints both bodies and buttons", () => {
  const store = makeStore();
  const mod = loadRenderingModule({ store });
  const on = mod.bindings.toggleWrap();
  assert.equal(on, true);
  assert.equal(store.map.get("code-wrap"), true, "preference is stored under code-wrap");
  assert.equal(mod.elements.fvBody._classes.has("wrap-on"), true);
  assert.equal(mod.elements.rvBody._classes.has("wrap-on"), true);
  assert.equal(mod.elements.fvWrap.getAttribute("aria-pressed"), "true");
  assert.equal(mod.elements.rvWrap.getAttribute("aria-pressed"), "true");
  // A fresh module reads the persisted preference back.
  const reloaded = loadRenderingModule({ store, elements: new Map() });
  assert.equal(reloaded.bindings.wrapPreference(), true);
  assert.equal(reloaded.elements.fvBody._classes.has("wrap-on"), true);
  assert.equal(reloaded.elements.fvWrap.getAttribute("aria-pressed"), "true");
});

test("toggle flips back and rewrites the stored value", () => {
  const store = makeStore({ "code-wrap": true });
  const mod = loadRenderingModule({ store });
  assert.equal(mod.bindings.wrapPreference(), true);
  assert.equal(mod.bindings.toggleWrap(), false);
  assert.equal(store.map.get("code-wrap"), false);
  assert.equal(mod.elements.fvBody._classes.has("wrap-on"), false);
  assert.equal(mod.elements.fvWrap.getAttribute("aria-pressed"), "false");
});

test("syncFileBar exposes the toggle only for code views and keeps both in sync", () => {
  const store = makeStore();
  const elements = new Map();
  const mod = loadRenderingModule({ store, elements });
  const stubSelectors = [
    "#fv-lang", "#fv-copy-wrap", "#fv-copy", "#fv-dl", "#fv-wide",
    "#rv-lang", "#rv-copy-wrap", "#rv-copy", "#rv-dl",
  ];
  for (const sel of stubSelectors) elements.set(sel, makeElement(sel));

  // Markdown / image / HTML / note paths call syncFileBar without wrapable.
  mod.bindings.syncFileBar("fv", { langLabel: "Markdown", copyable: true });
  assert.equal(mod.elements.fvWrap.hidden, true, "fv wrap hidden for Markdown");
  assert.equal(mod.elements.rvWrap.hidden, true, "rv wrap stays hidden until its own code view");

  // A code view exposes fv wrap; rv stays independent.
  mod.bindings.syncFileBar("fv", { wrapable: true });
  assert.equal(mod.elements.fvWrap.hidden, false);
  assert.equal(mod.elements.rvWrap.hidden, true);
  assert.equal(mod.elements.fvWrap.getAttribute("aria-pressed"), "false");

  // Turning the preference on paints pressed state on both, even though only
  // fv is currently code-visible.
  mod.bindings.toggleWrap();
  assert.equal(mod.elements.fvWrap.getAttribute("aria-pressed"), "true");
  assert.equal(mod.elements.rvWrap.getAttribute("aria-pressed"), "true");

  // Opening the wide reader code view reveals its button too.
  mod.bindings.syncFileBar("rv", { wrapable: true });
  assert.equal(mod.elements.rvWrap.hidden, false);

  // Leaving the code view hides the button again without changing preference.
  mod.bindings.syncFileBar("fv", { langLabel: "Markdown" });
  assert.equal(mod.elements.fvWrap.hidden, true);
  assert.equal(mod.elements.fvWrap.getAttribute("aria-pressed"), "true");
  assert.equal(mod.bindings.wrapPreference(), true);
});

test("paintWrapClass and paintWrapButton are small reusable pure-ish painters", () => {
  const a = makeElement("a"), b = makeElement("b");
  const { bindings } = loadRenderingModule();
  bindings.paintWrapClass([a, b, null], true);
  assert.equal(a._classes.has("wrap-on"), true);
  assert.equal(b._classes.has("wrap-on"), true);
  bindings.paintWrapClass([a], false);
  assert.equal(a._classes.has("wrap-on"), false);

  const btn = makeElement("btn");
  bindings.paintWrapButton(btn, { on: true, available: true });
  assert.equal(btn.hidden, false);
  assert.equal(btn.getAttribute("aria-pressed"), "true");
  bindings.paintWrapButton(btn, { on: false, available: false });
  assert.equal(btn.hidden, true);
  assert.equal(btn.getAttribute("aria-pressed"), "false");
  // Missing buttons must not throw.
  assert.doesNotThrow(() => bindings.paintWrapButton(null, { on: true, available: true }));
});

test("click handlers are wired to toggleWrap", () => {
  const store = makeStore();
  const mod = loadRenderingModule({ store });
  const fvClick = mod.elements.fvWrap._listeners.get("click");
  const rvClick = mod.elements.rvWrap._listeners.get("click");
  assert.equal(typeof fvClick, "function");
  assert.equal(typeof rvClick, "function");
  fvClick();
  assert.equal(store.map.get("code-wrap"), true);
  rvClick();
  assert.equal(store.map.get("code-wrap"), false);
});

test("markup, icon and i18n wiring exist in the shipped sources", () => {
  const views = readWeb("shell-views.js");
  for (const id of ["fv-wrap", "rv-wrap"]) {
    const m = views.match(new RegExp(`<button\\b[^>]*id="${id}"[^>]*>`));
    assert.ok(m, `${id} button must exist`);
    assert.match(m[0], /aria-pressed="false"/);
    assert.match(m[0], /data-i18n-aria="reader\.wrapToggle"/);
    assert.match(m[0], /data-i18n-tip="reader\.wrapToggle"/);
    assert.doesNotMatch(m[0], /\btitle="/);
    assert.match(m[0], /hidden/);
  }
  assert.match(readWeb("icons.js"), /"wrap-text":/);
  assert.match(readWeb("i18n-reader.js"), /"reader\.wrapToggle": \["软换行", "Soft wrap"\]/);

  // Only the code/diff render paths opt into the toggle.
  const rendering = readWeb("app-file-preview-rendering.js");
  assert.equal((rendering.match(/wrapable: true/g) || []).length, 3, "fv code + diff + inbox code opt in");
  const feedback = readWeb("app-file-reader-feedback.js");
  assert.equal((feedback.match(/wrapable: true/g) || []).length, 1, "wide reader code opts in");

  // Markdown branches must not opt in.
  const mdFv = rendering.match(/langLabel: "Markdown"[^\n]*/)[0];
  assert.doesNotMatch(mdFv, /wrapable/);
  const mdRv = feedback.match(/langLabel: "Markdown"[^\n]*/)[0];
  assert.doesNotMatch(mdRv, /wrapable/);
});
