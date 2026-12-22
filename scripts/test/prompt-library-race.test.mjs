import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const coreURL = new URL("../../web/prompt-library.js", import.meta.url);
const moduleURL = new URL("../../web/app-prompt-library.js", import.meta.url);
const indexURL = new URL("../../web/index.html", import.meta.url);
const coreSrc = readFileSync(coreURL, "utf8");
const moduleSrc = readFileSync(moduleURL, "utf8");

function fakeElement(id) {
  const listeners = new Map();
  return {
    id,
    hidden: false,
    open: false,
    innerHTML: "",
    textContent: "",
    disabled: false,
    dataset: {},
    insertAdjacentHTML() {},
    replaceChildren() {},
    addEventListener(type, callback) {
      listeners.set(type, [...(listeners.get(type) || []), callback]);
    },
    emit(type, event) {
      const results = [];
      for (const callback of listeners.get(type) || []) results.push(callback(event));
      return results;
    },
    showModal() { this.open = true; },
    close() { this.open = false; this.emit("close", {}); },
    focus() {},
    setAttribute() {},
    removeAttribute() {},
    querySelector() { return null; },
    querySelectorAll() { return []; },
    classList: { add() {}, remove() {}, toggle() {} },
  };
}

const unescapeAttr = (value) =>
  value.replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">").replace(/&amp;/g, "&");

function boot() {
  const ids = ["#prompt-library", "#prompt-library-tools", "#prompt-library-body", "#prompt-library-note",
    "#prompt-library-foot", "#prompt-library-error", "#prompt-draft-notice", "#super-input", "#super-composer"];
  const elements = new Map(ids.map((id) => [id, fakeElement(id)]));
  const historyItems = ["seed-4", "seed-3", "seed-2", "seed-1"];
  const shared = {
    $: (selector) => {
      if (!elements.has(selector)) elements.set(selector, fakeElement(selector));
      return elements.get(selector);
    },
    $$: () => [],
    api: async () => ({ items: [] }),
    esc: (value) => String(value ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;")
      .replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    busy() {},
    toast() {},
    ask: async () => true,
    trackOverlay() {},
    untrackOverlay() {},
    touchMQ: { matches: false },
    promptHistory: {
      get items() { return historyItems; },
      load: async () => {},
    },
  };
  const sandbox = {
    shared,
    console,
    setTimeout, clearTimeout, Promise, Map, Set, Array, Object, String, Number, JSON, Event,
    DuomuI18n: { t: (key) => key, onChange() {} },
    duomuIcons: { svg: () => "" },
  };
  sandbox.globalThis = sandbox;
  const context = vm.createContext(sandbox);
  let realGenerator;
  sandbox.duomuApp = { register(gen) { realGenerator = gen(shared); } };
  vm.runInContext(coreSrc, context, { filename: "prompt-library.js" });
  vm.runInContext(moduleSrc, context, { filename: "app-prompt-library.js" });
  const { value: api } = realGenerator.next();
  realGenerator.next();
  const dlg = elements.get("#prompt-library");
  const body = elements.get("#prompt-library-body");
  return { api, dlg, body, historyItems, shared, sandbox };
}

test("index.html still ships the prompt library modules", () => {
  const page = readFileSync(indexURL, "utf8");
  for (const asset of ["prompt-library.js", "app-prompt-library.js"]) {
    assert.ok(page.includes(asset), asset);
  }
});

test("recent rows bind the rendered text instead of a live array index", async () => {
  const { api, dlg, body, historyItems } = boot();
  await api.openPromptLibrary({ input: { value: "" }, owner: {}, form: {} });

  dlg.emit("click", { target: { closest: () => ({ dataset: { action: "tab", tab: "recent" } }) } });
  await Promise.resolve();

  assert.ok(body.innerHTML.includes('data-action="recent-use"'), "recent rows render use buttons");
  assert.ok(!body.innerHTML.includes("data-index"), "rows must not carry a stale array index");
  const match = body.innerHTML.match(/data-action="recent-use" data-text="([^"]*)"/);
  assert.ok(match, "use button embeds the rendered prompt text");
  assert.equal(unescapeAttr(match[1]), "seed-4");

  // A late history response prepends a different entry and shifts every index.
  historyItems.unshift("late-history");

  // The already-rendered button still acts on the text it displayed at render.
  const click = (action) => dlg.emit("click", {
    target: { closest: () => ({ dataset: { action, text: unescapeAttr(match[1]) } }) },
  })[0];
  await click("recent-use");
  assert.ok(body.innerHTML.includes("prompt-preview-box"), "preview view opened");
  assert.ok(body.innerHTML.includes("seed-4"), "preview shows the rendered text");
  assert.ok(!body.innerHTML.includes("late-history"), "preview must not follow the shifted index");

  dlg.emit("click", { target: { closest: () => ({ dataset: { action: "tab", tab: "recent" } }) } });
  await Promise.resolve();
  await click("bookmark");
  assert.ok(body.innerHTML.includes(">seed-4</textarea>"), "editor bookmarks the rendered text");
  assert.ok(!body.innerHTML.includes("late-history"), "bookmark must not follow the shifted index");
});

test("recent rows keep quoting-safe text intact through the data attribute", async () => {
  const { api, dlg, body, shared, historyItems } = boot();
  historyItems.length = 0;
  historyItems.push('含 "引号" 与 <标签>\n第二行');
  await api.openPromptLibrary({ input: { value: "" }, owner: {}, form: {} });
  dlg.emit("click", { target: { closest: () => ({ dataset: { action: "tab", tab: "recent" } }) } });
  await Promise.resolve();

  const match = body.innerHTML.match(/data-action="recent-use" data-text="([^"]*)"/);
  assert.ok(match);
  const restored = unescapeAttr(match[1]);
  assert.equal(restored, historyItems[0]);
  assert.equal(shared.esc(restored), match[1]);
});

test("template guide reflects the actual selection after filling the first of two placeholders", async () => {
  const { api, sandbox, shared } = boot();
  const template = { id: "template", title: "Review", text: "Review {{?goal}} within {{?scope}}" };
  shared.api = async () => ({ items: [template] });
  await api.preloadPromptLibrary();

  const input = fakeElement("input");
  input.value = ":Review";
  input.setSelectionRange = (start, end) => Object.assign(input, { selectionStart: start, selectionEnd: end });
  input.dispatchEvent = (event) => input.emit(event.type, event);
  input.setSelectionRange(input.value.length, input.value.length);
  sandbox.document = { activeElement: input, createElement: () => fakeElement("") };
  const children = [];
  const box = { querySelector: () => null, append: (node) => children.push(node), prepend: (node) => children.unshift(node) };
  const form = fakeElement("composer");
  form.contains = () => false;
  form.querySelector = () => box;
  api.bindPromptColon(form, input);
  const guide = children.find((node) => node.className === "prompt-placeholder-bar");
  const press = (key) => input.emit("keydown", { key, preventDefault() {}, stopImmediatePropagation() {} });
  input.emit("input", {});
  press("Enter");
  assert.match(guide.innerHTML, /prompt.guideSelected/);
  assert.equal(input.value.slice(input.selectionStart, input.selectionEnd), "{{?goal}}");

  input.value = input.value.replace("{{?goal}}", "the release");
  const caret = input.value.indexOf(" within");
  input.setSelectionRange(caret, caret);
  input.emit("input", {});
  assert.match(guide.innerHTML, /prompt.guideUnselected/);
  assert.doesNotMatch(guide.innerHTML, /prompt.guideSelected/);

  press("Tab");
  assert.equal(input.value.slice(input.selectionStart, input.selectionEnd), "{{?scope}}");
  assert.match(guide.innerHTML, /prompt.guideSelected/);
});
