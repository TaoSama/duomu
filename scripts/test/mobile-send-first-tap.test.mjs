import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-mobile-send-tap.js", import.meta.url), "utf8");

function createHarness() {
  let now = 1000;
  const docListeners = new Map();
  let kbOpen = false;
  let activeElement = null;
  let vvOffsetTop = 0;

  function makeEvent(type, props = {}) {
    return {
      type,
      defaultPrevented: false,
      immediateStopped: false,
      cancelable: true,
      isPrimary: true,
      detail: 1,
      clientX: 0,
      clientY: 0,
      preventDefault() { this.defaultPrevented = true; },
      stopImmediatePropagation() { this.immediateStopped = true; },
      ...props,
    };
  }

  function makeNode(tag, opts = {}) {
    const listeners = new Map();
    const attrs = new Set(opts.attrs || []);
    const matchesSet = new Set(opts.matches || []);
    const node = {
      nodeType: 1,
      tagName: tag.toUpperCase(),
      id: opts.id || "",
      type: opts.type || "",
      disabled: !!opts.disabled,
      isConnected: opts.isConnected ?? true,
      value: opts.value || "",
      parentElement: opts.parent || null,
      form: opts.form || null,
      children: opts.children || [],
      hasAttribute: (k) => attrs.has(k),
      contains(target) {
        for (let cur = target; cur; cur = cur.parentElement) {
          if (cur === node) return true;
        }
        return false;
      },
      closest(selector) {
        const parts = selector.split(",").map((s) => s.trim());
        for (let cur = node; cur; cur = cur.parentElement) {
          if (parts.some((p) => cur._matchesSet?.has(p))) return cur;
        }
        return null;
      },
      querySelector(selector) {
        return opts.queryMap?.[selector] || null;
      },
      blur() {
        node.blurCount = (node.blurCount || 0) + 1;
        if (activeElement === node) activeElement = null;
        node.onBlur?.();
        dispatchDoc("blur", makeEvent("blur", { target: node }));
      },
      addEventListener(type, fn, options) {
        const list = listeners.get(type) || [];
        list.push({ fn, once: !!options?.once });
        listeners.set(type, list);
      },
      removeEventListener(type, fn) {
        const list = listeners.get(type) || [];
        listeners.set(type, list.filter((entry) => entry.fn !== fn));
      },
      dispatch(type, event) {
        const list = [...(listeners.get(type) || [])];
        for (const entry of list) {
          if (entry.once) node.removeEventListener(type, entry.fn);
          entry.fn(event);
        }
      },
      _matchesSet: matchesSet,
    };
    return node;
  }

  function dispatchDoc(type, event) {
    for (const fn of [...(docListeners.get(type) || [])]) {
      fn(event);
      if (event.immediateStopped) break;
    }
    return event;
  }

  let exports = {};
  const context = {
    Event: class FakeEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.bubbles = !!init.bubbles;
        this.cancelable = !!init.cancelable;
      }
    },
    WeakSet,
    Math,
    performance: { now: () => now },
    setTimeout: (fn) => { fn(); return 1; },
    window: {
      get visualViewport() { return { offsetLeft: 0, offsetTop: vvOffsetTop }; },
    },
    document: {
      get activeElement() { return activeElement; },
      documentElement: { classList: { contains: (cls) => cls === "kb-open" && kbOpen } },
      addEventListener(type, fn) {
        const list = docListeners.get(type) || [];
        list.push(fn);
        docListeners.set(type, list);
      },
    },
    duomuApp: {
      register(gen) {
        const it = gen({});
        exports = it.next().value || {};
        it.next();
      },
    },
  };
  vm.runInNewContext(source, context);

  return {
    exports,
    makeNode,
    makeEvent,
    dispatchDoc,
    setActive(el) { activeElement = el; },
    getActive() { return activeElement; },
    setKbOpen(v) { kbOpen = v; },
    setVVOffsetTop(v) { vvOffsetTop = v; },
    advance(ms) { now += ms; },
  };
}

test("form composer touch tap sends once, blurs textarea, and suppresses follow-up click + ghost click", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "hello" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; input.value = ""; };
  const btn = h.makeNode("button", {
    type: "submit",
    form,
    parent: form,
    matches: ["form.composer button.send"],
  });
  input.parentElement = form;

  h.setActive(input);
  h.setKbOpen(true);

  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 7, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(), true);

  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 7, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(), false);
  assert.equal(submits, 1);
  assert.equal(input.blurCount, 1);
  assert.equal(h.getActive(), null);

  // Follow-up touchend is prevented so browser does not emit compatibility mouse/click events.
  const te = h.dispatchDoc("touchend", h.makeEvent("touchend", { target: btn }));
  assert.equal(te.defaultPrevented, true);

  // Even if a synthetic click still arrives on the button (or a shifted thread element at the same visual coords), it is suppressed.
  const clk = h.dispatchDoc("click", h.makeEvent("click", { target: btn, clientX: 350, clientY: 460 }));
  assert.equal(clk.defaultPrevented, true);
  assert.equal(clk.immediateStopped, true);
  assert.equal(submits, 1);
});

test("non-form inbox send button invokes click once without self-suppressing and suppresses browser follow-up click", () => {
  const h = createHarness();
  let clicks = 0;
  const input = h.makeNode("textarea", { value: "回复内容" });
  const box = h.makeNode("div", {
    matches: [".conv-cbox"],
    queryMap: { "[data-conv-input], [data-conv-draft-text], [data-gh-input], [data-doc-input], textarea": input },
  });
  const btn = h.makeNode("button", {
    type: "button",
    parent: box,
    matches: [".conv-cbox [data-conv-send-reply]"],
  });
  input.parentElement = box;
  btn.click = () => {
    const ev = h.dispatchDoc("click", h.makeEvent("click", { target: btn, clientX: 330, clientY: 440 }));
    if (!ev.defaultPrevented) clicks++;
  };

  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 3, target: btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 3, target: btn, clientX: 330, clientY: 440 }));
  assert.equal(clicks, 1);
  assert.equal(input.blurCount, 1);

  // Browser follow-up click is suppressed so clicks remains 1.
  const followUp = h.dispatchDoc("click", h.makeEvent("click", { target: btn, clientX: 330, clientY: 440 }));
  assert.equal(followUp.defaultPrevented, true);
  assert.equal(clicks, 1);
});

test("visualViewport offsetTop jump between pointerdown and pointerup still counts as stationary tap", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "iOS 视口跳变" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;

  h.setActive(input);
  h.setVVOffsetTop(200);
  // Physical screen Y = 460 -> clientY = 660 when offsetTop = 200.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 9, target: btn, clientX: 350, clientY: 660 }));
  // Keyboard closes mid-tap -> offsetTop resets to 0 -> clientY at same physical spot is 460.
  h.setVVOffsetTop(0);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 9, target: h.makeNode("div"), clientX: 350, clientY: 460 }));
  assert.equal(submits, 1);
});

test("desktop mouse pointerdown is ignored and disabled button never sends", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "desktop" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;

  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "mouse", pointerId: 1, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "mouse", pointerId: 1, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(submits, 0, "mouse events should fall through to native click/submit");

  btn.disabled = true;
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 2, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 2, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(submits, 0, "disabled button must not send");
});
