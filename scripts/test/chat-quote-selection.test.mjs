import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-chat-quotes.js", import.meta.url), "utf8");

function chatSelectionHarness() {
  const events = {};
  const noop = () => {};
  const frames = [];
  const timers = new Map();
  const inside = { closest: () => null };
  const outside = { closest: () => null };
  const selection = {
    isCollapsed: true,
    rangeCount: 0,
    anchorNode: inside, focusNode: inside,
    removeAllRanges() { this.isCollapsed = true; },
  };
  const thread = {
    parentElement: { addEventListener: noop },
    addEventListener: noop,
    contains: (node) => node === inside,
    closest: () => null,
    classList: { toggle: noop },
  };
  const nodes = {
    "#super-thread": thread,
    "#super-composer": { querySelector: noop, classList: { toggle: noop } },
    "#app": {},
  };
  const document = {
    addEventListener: (event, handler) => { events[event] = handler; },
    body: { append: noop },
    createElement: () => ({ setAttribute: noop, addEventListener: noop, classList: { toggle: noop } }),
    querySelector: (selector) => nodes[selector],
  };
  const renders = [];
  let bindings;
  vm.runInNewContext(source, {
    duomuApp: { register(init) {
      const module = init({ ico: () => "", narrow: () => false, view: "collie", renderSuper: (opts) => renders.push(opts), scroller: (el) => el });
      bindings = module.next().value;
      module.next();
    } },
    document, getSelection: () => selection,
    window: { addEventListener: noop },
    MutationObserver: class { observe() {} }, ResizeObserver: class { observe() {} },
    addEventListener: (event, handler) => { events[event] = handler; },
    requestAnimationFrame: (handler) => frames.push(handler),
    setTimeout(handler) {
      const id = Symbol();
      timers.set(id, handler);
      return id;
    },
    clearTimeout: (id) => timers.delete(id),
  });
  return {
    bindings, renders, document, selection, events,
    down(target = inside) { events.pointerdown({ target, isPrimary: true, button: 0, pointerType: "touch", pointerId: 0 }); },
    frame() { for (const render of frames.splice(0)) render(); },
    expire() { for (const alarm of [...timers.values()]) alarm(); },
    outside,
  };
}

test("a lost pointerup does not keep background chat renders suspended", () => {
  const recoveries = [
    (h) => h.events.blur(),
    (h) => { h.document.hidden = true; h.events.visibilitychange(); },
    (h) => { h.down(h.outside); h.frame(); },
    (h) => h.expire(),
  ];
  for (const recover of recoveries) {
    const h = chatSelectionHarness();
    h.down(); // Pointer ID zero is a real active pointer for the hold.
    assert.equal(h.bindings.holdChatQuoteRender({ scrollBottom: true, background: true }), true);
    h.frame();
    assert.equal(h.renders.length, 0);
    recover(h);
    assert.equal(h.renders.length, 1);
    assert.equal(h.renders[0].scrollBottom, true);
    assert.equal(h.bindings.holdChatQuoteRender({}), false);
  }
});

test("forced chat renders discard a deferred update and clear the active selection", () => {
  for (const opts of [true, { force: true }, { scrollBottom: true }]) {
    const h = chatSelectionHarness();
    h.down();
    h.selection.isCollapsed = false;
    assert.equal(h.bindings.holdChatQuoteRender({ preserve: true }), true);
    assert.equal(h.bindings.holdChatQuoteRender(opts), false);
    assert.equal(h.selection.isCollapsed, true);
    h.frame();
    assert.equal(h.renders.length, 0);
    assert.equal(h.bindings.holdChatQuoteRender({}), false);
  }
});
