import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";

const ROOT = path.resolve(import.meta.dirname, "../..");
const readWeb = (file) => fs.readFileSync(path.join(ROOT, "web", file), "utf8");

function loadIcons() {
  const ctx = { window: {} };
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("icons.js"), ctx, { filename: "icons.js" });
  return ctx.window.duomuIcons;
}

function makePickersHarness({ isEn = false } = {}) {
  const icons = loadIcons();
  let langEn = isEn;
  let registered = null;
  const makeEl = (tag) => {
    const attrs = new Map();
    const classes = new Set();
    const listeners = new Map();
    const el = {
      tagName: tag.toUpperCase(),
      className: "",
      dataset: {},
      hidden: false,
      disabled: false,
      title: "",
      tabIndex: 0,
      innerHTML: "",
      textContent: "",
      style: {},
      isConnected: true,
      parentNode: null,
      children: [],
      options: [],
      selectedOptions: [],
      selectedIndex: 0,
      offsetWidth: 120,
      offsetHeight: 160,
      _pv: { innerHTML: "" },
      classList: {
        add(...xs) { xs.forEach((x) => classes.add(x)); },
        remove(...xs) { xs.forEach((x) => classes.delete(x)); },
        toggle(x, on) { if (on === undefined) { classes.has(x) ? classes.delete(x) : classes.add(x); } else if (on) classes.add(x); else classes.delete(x); },
        contains(x) { return classes.has(x); },
      },
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      removeAttribute(k) { attrs.delete(k); },
      hasAttribute(k) { return attrs.has(k); },
      addEventListener(type, fn) { listeners.set(type, fn); },
      append(...nodes) { for (const n of nodes) { n.parentNode = el; el.children.push(n); } },
      after() {},
      closest() { return null; },
      focus() {},
      scrollIntoView() {},
      getBoundingClientRect() { return { left: 20, top: 200, bottom: 228, width: 65, height: 28 }; },
      querySelector(sel) { return sel === ".pv" ? el._pv : null; },
      querySelectorAll() { return []; },
    };
    return el;
  };
  const body = makeEl("body");
  const doc = {
    body,
    createElement: (tag) => makeEl(tag),
    addEventListener() {},
  };
  const ctx = {
    document: doc,
    window: null,
    globalThis: null,
    innerWidth: 1280,
    innerHeight: 800,
    addEventListener() {},
    MutationObserver: class { observe() {} },
    Event: class { constructor(type) { this.type = type; } },
    DuomuI18n: {
      isEn: () => langEn,
      t: (k) => k,
    },
    duomuApp: {
      register(fn) { registered = fn; },
    },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(readWeb("app-pickers.js"), ctx, { filename: "app-pickers.js" });
  const shared = {
    GLYPHS: {},
    ico: icons.svg,
    esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])),
    $: () => null,
    $$: () => [],
    narrow: () => false,
    closeAttach() {},
    trackOverlay() {},
    untrackOverlay() {},
  };
  const gen = registered(shared);
  const exports = gen.next().value;
  gen.next();
  return {
    ...exports,
    icons,
    makeSelect({ dataset = {}, title = "", options = [] } = {}) {
      const sel = makeEl("select");
      sel.dataset = { ...dataset };
      sel.title = title;
      sel.options = options.map((o, idx) => ({
        tagName: "OPTION",
        index: idx,
        value: o.value ?? "",
        textContent: o.text ?? "",
        dataset: { ...(o.dataset || {}) },
        selected: idx === 0,
        disabled: !!o.disabled,
        title: o.title || "",
      }));
      sel.children = sel.options;
      sel.selectedOptions = sel.options.length ? [sel.options[0]] : [];
      return sel;
    },
    setLangEn(v) { langEn = v; },
  };
}

test("icons.js registers the Lucide gauge icon", () => {
  const icons = loadIcons();
  const svg = icons.svg("gauge");
  assert.match(svg, /^<svg class="ico" viewBox="0 0 24 24" aria-hidden="true">/);
  assert.match(svg, /d="m12 14 4-4"/);
  assert.match(svg, /d="M3\.34 19a10 10 0 1 1 17\.32 0"/);
});

test("only the four composer/launcher effort pickers opt into the gauge icon and carry titles", () => {
  const dialogs = readWeb("shell-dialogs.js");
  const views = readWeb("shell-views.js");
  const settings = readWeb("app-automation-settings.js");
  const header = readWeb("app-main-chat-history.js");

  for (const [src, id, i18nKey, staticTitle] of [
    [dialogs, "t-effort", "collie.pickEffort", true],
    [dialogs, "l-effort", "set.effort", true],
    [views, "p-effort", "pane.effortTitle", false],
    [views, "x-effort", "ext.effortTitle", false],
  ]) {
    const m = src.match(new RegExp(`<select id="${id}"[^>]*>`));
    assert.ok(m, `missing <select id="${id}">`);
    const tag = m[0];
    assert.match(tag, /data-icon="gauge"/, `${id} should set data-icon="gauge"`);
    assert.match(tag, new RegExp(`data-i18n-pick-title="${i18nKey}"`), `${id} should set data-i18n-pick-title`);
    assert.match(tag, /data-title="[^"]+"/, `${id} should set data-title`);
    if (staticTitle) {
      assert.match(tag, new RegExp(`data-i18n-title="${i18nKey}"`), `${id} should set data-i18n-title`);
      assert.match(tag, /title="[^"]+"/, `${id} should set title`);
    } else {
      assert.doesNotMatch(tag, /data-i18n-title=/, `${id} manages title dynamically in JS`);
    }
  }

  // Labeled form selectors and read-only header status stay text-only.
  assert.doesNotMatch(settings, /data-icon="gauge"/);
  assert.doesNotMatch(header, /gauge/);
});

test("pane.effortShort is removed and all four effort pickers drop the text prefix", () => {
  assert.doesNotMatch(readWeb("i18n-sessions.js"), /"pane\.effortShort"/);
  for (const file of [
    "app-model-pickers.js",
    "app-pane-header-stream.js",
    "app-external-session-stream.js",
    "app-launcher.js",
  ]) {
    const src = readWeb(file);
    assert.doesNotMatch(src, /pane\.effortShort/, `${file} should not reference pane.effortShort`);
    assert.doesNotMatch(src, /思考 · /, `${file} should not keep the text prefix fallback`);
  }
});

test("syncPick renders data-icon on the trigger button with localized aria-label and omits it from dropdown rows", () => {
  const h = makePickersHarness({ isEn: false });
  const sel = h.makeSelect({
    dataset: { pick: "chip", icon: "gauge", title: "思考强度" },
    title: "思考强度",
    options: [
      { value: "high", text: "高", dataset: { short: "高", sub: "high" } },
      { value: "medium", text: "中", dataset: { short: "中", sub: "medium" } },
    ],
  });

  h.enhance(sel);
  assert.ok(sel._pick, "enhance should attach picker button");
  assert.match(sel._pick._pv.innerHTML, /<span class="pi"><svg class="ico"[^>]*><path d="m12 14 4-4"/);
  assert.match(sel._pick._pv.innerHTML, /<span class="pt">高<\/span>/);
  assert.equal(sel._pick.title, "思考强度");
  assert.equal(sel._pick.getAttribute("aria-label"), "思考强度：高");

  // Switching to disabled with an explanatory tooltip keeps the concise aria-label.
  sel.disabled = true;
  sel.title = "agent 正在忙，停下来再换";
  h.syncPick(sel);
  assert.equal(sel._pick.title, "agent 正在忙，停下来再换");
  assert.equal(sel._pick.getAttribute("aria-label"), "思考强度：高");

  // Switching to English updates the separator and reads localized title/label.
  h.setLangEn(true);
  sel.disabled = false;
  sel.dataset.title = "Reasoning effort";
  sel.title = "Reasoning effort";
  sel.options[0].dataset.short = "High";
  h.syncPick(sel);
  assert.equal(sel._pick.getAttribute("aria-label"), "Reasoning effort: High");

  // Dropdown rows must not repeat the select-level gauge icon.
  h.openPick(sel);
  assert.doesNotMatch(h.pickPop.innerHTML, /m12 14 4-4/);
  assert.doesNotMatch(h.pickPop.innerHTML, /<span class="pi">/);
  h.closePick();
});

test("selects without data-icon keep existing text-only button rendering and unknown icons skip empty slot", () => {
  const h = makePickersHarness();
  const plain = h.makeSelect({
    dataset: { pick: "compact" },
    options: [{ value: "", text: "默认" }],
  });
  h.enhance(plain);
  assert.equal(plain._pick._pv.innerHTML, '<span class="pt">默认</span>');
  assert.equal(plain._pick.getAttribute("aria-label"), null);

  const unknown = h.makeSelect({
    dataset: { pick: "chip", icon: "does-not-exist", title: "思考强度" },
    options: [{ value: "low", text: "低" }],
  });
  h.enhance(unknown);
  assert.equal(unknown._pick._pv.innerHTML, '<span class="pt">低</span>');
  assert.equal(unknown._pick.getAttribute("aria-label"), "思考强度：低");
});
