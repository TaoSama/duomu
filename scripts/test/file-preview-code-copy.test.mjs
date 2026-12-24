import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const root = new URL("../../", import.meta.url);
const readWeb = (file) => readFileSync(new URL("web/" + file, root), "utf8");

test("modal dialog code-block copy passes enclosing dialog container to copyText", async () => {
  const clickListeners = [];
  const body = { tagName: "BODY" };
  const copyCalls = [];
  const toasts = [];
  const shared = {
    $: () => ({ addEventListener() {}, classList: { contains: () => false, add() {}, remove() {}, toggle() {} }, hidden: false }),
    narrow: () => false,
    dragGrip() {},
    state: { machines: [] },
    copyText: async (text, container) => {
      copyCalls.push({ text, container });
      return true;
    },
    toast: (msg, tone) => toasts.push({ msg, tone }),
  };

  let mod;
  vm.runInNewContext(readWeb("app-file-preview-controls.js"), {
    duomuApp: { register: (fn) => { mod = fn; } },
    duomuHTMLSelection: { bind() {}, clear() {}, bindSwipe() { return { sync() {} }; } },
    document: {
      body,
      addEventListener: (type, fn) => {
        if (type === "click") clickListeners.push(fn);
      },
    },
    window: {},
    addEventListener() {},
    history: { state: {} },
    matchMedia: () => ({ matches: false }),
    globalThis: {},
    setTimeout: () => 1,
    clearTimeout: () => {},
  });
  const gen = mod(shared);
  gen.next();
  gen.next();

  assert.equal(clickListeners.length, 1);

  const makeCopyTarget = (dialog) => {
    const label = { textContent: "复制" };
    const code = { textContent: "echo hello" };
    const copyBtn = {
      closest: (sel) => {
        if (sel === ".md-code") return { querySelector: (q) => (q === "pre > code" ? code : null) };
        if (sel === "dialog") return dialog;
        return null;
      },
      querySelector: (q) => (q === "span" ? label : null),
      toggleAttribute() {},
      removeAttribute() {},
    };
    return {
      target: {
        closest: (sel) => (sel === ".md-code-copy" ? copyBtn : null),
      },
    };
  };

  const modalDialog = { tagName: "DIALOG", open: true };
  clickListeners[0](makeCopyTarget(modalDialog));
  await Promise.resolve();
  assert.equal(copyCalls.length, 1);
  assert.equal(copyCalls[0].text, "echo hello");
  assert.equal(copyCalls[0].container, modalDialog, "inside <dialog>, copyText must receive the modal dialog container");

  clickListeners[0](makeCopyTarget(null));
  await Promise.resolve();
  assert.equal(copyCalls.length, 2);
  assert.equal(copyCalls[1].container, body, "outside <dialog>, copyText must fall back to document.body");
  assert.equal(toasts.length, 2);
});
