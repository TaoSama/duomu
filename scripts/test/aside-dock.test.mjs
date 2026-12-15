// web/app-chat-aside.js + web/app-task-dock.js: the side chat docks by the
// pinned task panel's measure and switches to a modal sheet as the window
// narrows, without reopening.
// node --test scripts/test/aside-dock.test.mjs
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const tx = (key, zh, vars) => (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh);

// A stand-in element: known fields are real, any other method is a no-op that
// returns another stand-in, and querySelector hands back one per selector.
function fake(init = {}) {
  const cache = new Map(), classes = new Set(), vars = {};
  const el = {
    hidden: false, value: "", textContent: "", classes, vars,
    style: { setProperty: (k, v) => { vars[k] = v; }, removeProperty: (k) => { delete vars[k]; } },
    classList: {
      toggle: (c, on = !classes.has(c)) => { if (on) classes.add(c); else classes.delete(c); },
      add: (c) => classes.add(c), remove: (c) => classes.delete(c), contains: (c) => classes.has(c),
    },
    querySelector(sel) {
      if (!cache.has(sel)) cache.set(sel, fake());
      return cache.get(sel);
    },
    querySelectorAll: () => [],
    ...init,
  };
  return new Proxy(el, { get: (o, k) => (k in o || typeof k === "symbol" ? o[k] : () => fake()) });
}

function loadModule(file, shared, globals) {
  const context = vm.createContext({
    console,
    collieApp: {
      register(fn) {
        const gen = fn(shared);
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
        gen.next();
      },
    },
    ...globals,
  });
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}

test("the side chat docks only while the task dock's measure leaves room, and follows resizes", async () => {
  let narrow = false, width = 1140;
  const view = fake({ getBoundingClientRect: () => ({ width, right: width, top: 0, bottom: 900 }) });
  const shared = { ico: () => "", narrow: () => narrow, narrowMQ: { addEventListener() {} }, view: "collie" };
  shared.store = { get: (key, fallback) => fallback ?? null, set: () => true };
  shared.$ = (sel) => (sel === "#v-collie" ? view : fake());
  loadModule("app-task-dock.js", shared, { innerWidth: 1440, ResizeObserver: class { observe() {} } });

  const listeners = {};
  const dlg = fake({
    open: false, modal: false,
    show() { this.open = true; this.modal = false; },
    showModal() { this.open = true; this.modal = true; },
    // Like a real dialog, the close event comes after close() returns.
    close() { this.open = false; queueMicrotask(() => listeners.close?.()); },
    matches: (sel) => sel === ":modal" && dlg.modal,
    contains: () => false,
    addEventListener: (name, fn) => { listeners[name] = fn; },
  });
  const body = fake();
  let fit;
  Object.assign(shared, {
    tx, esc: (s) => s, md: (s) => s, modelName: (s) => s, sup: { router: { model: "m" } },
    signOutVersion: 0, touchMQ: { matches: true },
  });
  loadModule("app-chat-aside.js", shared, {
    document: {
      body, activeElement: null,
      createElement: () => dlg,
      querySelector: () => view,
      querySelectorAll: (sel) => (sel.includes("#detail") ? [view] : []),
    },
    MutationObserver: class { observe() {} },
    ResizeObserver: class { constructor(cb) { fit = cb; } observe() {} disconnect() {} },
  });

  const resize = async (w, n = false) => {
    width = w;
    narrow = n;
    fit?.();
    await new Promise((resolve) => setTimeout(resolve));
  };
  const state = () => ({
    open: dlg.open, modal: dlg.modal,
    docked: body.classes.has("aside-docked"),
    width: body.classes.has("aside-docked") ? body.vars["--aside-dock-width"] : "",
  });

  shared.openAside({ kind: "super", text: "选中的段落" });
  await resize(1140);
  assert.deepEqual(state(), { open: true, modal: false, docked: true, width: "400px" }, "1440: docked at full width");
  await resize(572);
  assert.deepEqual(state(), { open: true, modal: true, docked: false, width: "" }, "840: the chat keeps its width; the side chat is modal");
  await resize(900);
  assert.deepEqual(state(), { open: true, modal: false, docked: true, width: "316px" }, "a mid window docks a narrower side chat");
  await resize(390, true);
  assert.deepEqual(state(), { open: true, modal: true, docked: false, width: "" }, "390: a modal bottom sheet");
});

test("reopening a docked side chat keeps it docked, and a closed one stays closed on resize", async () => {
  const width = 1140;
  const view = fake({ getBoundingClientRect: () => ({ width, right: width, top: 0, bottom: 900 }) });
  const shared = { ico: () => "", narrow: () => false, narrowMQ: { addEventListener() {} }, view: "collie" };
  shared.store = { get: (key, fallback) => fallback ?? null, set: () => true };
  shared.$ = (sel) => (sel === "#v-collie" ? view : fake());
  loadModule("app-task-dock.js", shared, { innerWidth: 1440, ResizeObserver: class { observe() {} } });

  const dialog = () => {
    const listeners = {};
    const dlg = fake({
      open: false, modal: false,
      show() { this.open = true; this.modal = false; },
      showModal() { this.open = true; this.modal = true; },
      // Like a real dialog, the close event comes after close() returns.
      close() { this.open = false; setTimeout(() => listeners.close?.()); },
      matches: (sel) => sel === ":modal" && dlg.modal,
      contains: () => false,
      addEventListener: (name, fn) => { listeners[name] = fn; },
    });
    return dlg;
  };
  const dialogs = [], fits = [];
  const body = fake();
  Object.assign(shared, {
    tx, esc: (s) => s, md: (s) => s, modelName: (s) => s, sup: { router: { model: "m" } },
    signOutVersion: 0, touchMQ: { matches: true },
  });
  loadModule("app-chat-aside.js", shared, {
    document: {
      body, activeElement: null,
      createElement: () => { const d = dialog(); dialogs.push(d); return d; },
      querySelector: () => view,
      querySelectorAll: (sel) => (sel.includes("#detail") ? [view] : []),
    },
    MutationObserver: class { observe() {} },
    ResizeObserver: class {
      constructor(cb) { this.cb = cb; this.on = true; fits.push(this); }
      observe() {}
      disconnect() { this.on = false; }
    },
  });
  const settle = () => new Promise((resolve) => setTimeout(resolve, 5));
  const resize = () => fits.forEach((f) => f.on && f.cb());

  shared.openAside({ kind: "super", text: "第一段" });
  shared.openAside({ kind: "super", text: "第二段" });
  await settle();
  assert.equal(dialogs.at(-1).open, true);
  assert.equal(body.classes.has("aside-docked"), true, "the old side chat's close left the new one docked");
  assert.equal(body.vars["--aside-dock-width"], "400px");

  dialogs.at(-1).querySelector("[data-aside-close]").onclick();
  resize();
  assert.equal(dialogs.at(-1).open, false, "a resize before the close event reopened a closed side chat");
});
