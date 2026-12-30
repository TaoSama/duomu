import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-mobile-send-tap.js", import.meta.url), "utf8");

function createHarness() {
  let now = 1000;
  const docListeners = new Map();
  const winListeners = new Map();
  let kbOpen = false;
  let activeElement = null;
  let vvOffsetTop = 0;
  let visibilityState = "visible";
  let nextTimerId = 1;
  const timers = new Map();

  function makeEvent(type, props = {}) {
    return {
      type,
      defaultPrevented: false,
      immediateStopped: false,
      cancelable: true,
      isPrimary: true,
      button: 0,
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
    const attrs = new Map(
      Array.isArray(opts.attrs)
        ? opts.attrs.map((k) => (Array.isArray(k) ? k : [k, ""]))
        : Object.entries(opts.attrs || {}),
    );
    const matchesSet = new Set(opts.matches || []);
    const classes = new Set(opts.classes || []);
    const node = {
      nodeType: 1,
      tagName: tag.toUpperCase(),
      id: opts.id || "",
      name: opts.name || "",
      type: opts.type || "",
      disabled: !!opts.disabled,
      isConnected: opts.isConnected ?? true,
      value: opts.value || "",
      parentElement: opts.parent || null,
      form: opts.form || null,
      children: opts.children || [],
      dataset: opts.dataset ? { ...opts.dataset } : {},
      classList: { contains: (cls) => classes.has(cls) },
      rect: opts.rect || null,
      hasAttribute: (k) => attrs.has(k),
      getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
      getBoundingClientRect() {
        if (node.rect) return node.rect;
        return { left: 320, right: 380, top: 430 + vvOffsetTop, bottom: 490 + vvOffsetTop, width: 60, height: 60 };
      },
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
      dispatchEvent(event) {
        event.target = event.target || node;
        node.dispatch(event.type, event);
        dispatchDoc(event.type, event);
        return !event.defaultPrevented;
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

  function dispatchWin(type, event) {
    event.target = event.target || windowObj;
    for (const fn of [...(winListeners.get(type) || [])]) {
      fn(event);
      if (event.immediateStopped) break;
    }
    return event;
  }

  function runTimersUpTo(targetNow) {
    while (true) {
      let nextId = null;
      let nextEntry = null;
      for (const [id, entry] of timers.entries()) {
        if (entry.at <= targetNow && (!nextEntry || entry.at < nextEntry.at)) {
          nextId = id;
          nextEntry = entry;
        }
      }
      if (!nextEntry) break;
      timers.delete(nextId);
      now = Math.max(now, nextEntry.at);
      nextEntry.fn();
    }
    now = Math.max(now, targetNow);
  }

  const windowObj = {
    get visualViewport() { return { offsetLeft: 0, offsetTop: vvOffsetTop }; },
    addEventListener(type, fn) {
      const list = winListeners.get(type) || [];
      list.push(fn);
      winListeners.set(type, list);
    },
  };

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
    WeakMap,
    Set,
    Map,
    Math,
    performance: { now: () => now },
    setTimeout: (fn, ms = 0) => {
      const id = nextTimerId++;
      timers.set(id, { fn, at: now + Math.max(0, ms) });
      return id;
    },
    clearTimeout: (id) => { timers.delete(id); },
    window: windowObj,
    document: {
      get activeElement() { return activeElement; },
      get visibilityState() { return visibilityState; },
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
    dispatchWin,
    setActive(el) { activeElement = el; },
    getActive() { return activeElement; },
    setKbOpen(v) { kbOpen = v; },
    setVVOffsetTop(v) { vvOffsetTop = v; },
    setVisibility(v) { visibilityState = v; },
    advance(ms) { runTimersUpTo(now + ms); },
    // Time passes while the page is busy, so no timer runs.
    stall(ms) { now += ms; },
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

test("P1-1: second finger, pen secondary button, release outside button, and long press cancel send and suppress native follow-up click", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "draft" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; };
  const btn = h.makeNode("button", {
    type: "submit",
    form,
    parent: form,
    rect: { left: 320, right: 380, top: 430, bottom: 490, width: 60, height: 60 },
    matches: ["form.composer button.send"],
  });
  input.parentElement = form;
  h.setActive(input);

  // 1. Second finger cancels active tap.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 1, isPrimary: true, button: 0, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(), true);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 2, isPrimary: false, button: 0, target: h.makeNode("div"), clientX: 50, clientY: 100 }));
  assert.equal(h.exports.mobileSendTapActive(), false);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 1, isPrimary: true, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 2, isPrimary: false, target: h.makeNode("div"), clientX: 50, clientY: 100 }));
  assert.equal(submits, 0, "second finger must cancel send");

  // 2. Pen secondary button (button: 2) must not send.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "pen", pointerId: 3, isPrimary: true, button: 2, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(), false);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "pen", pointerId: 3, isPrimary: true, button: 2, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(submits, 0, "pen secondary button must not send");

  // 3. Short drag releasing 4px outside button (8px total move, < 14px slop) cancels and suppresses native click.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 4, isPrimary: true, button: 0, target: btn, clientX: 324, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 4, isPrimary: true, target: btn, clientX: 316, clientY: 460 }));
  assert.equal(submits, 0, "release outside button rect must not send");
  const dragClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 4, detail: 1, target: btn, clientX: 316, clientY: 460 }));
  assert.equal(dragClick.defaultPrevented, true, "native click after cancelled drag-off must be suppressed");

  // 4. Long press (>= 500ms) cancels and suppresses native click.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 5, isPrimary: true, button: 0, target: btn, clientX: 350, clientY: 460 }));
  h.advance(600);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 5, isPrimary: true, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(submits, 0, "long press must not send");
  const holdClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 5, detail: 1, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(holdClick.defaultPrevented, true, "native click after cancelled long press must be suppressed");
});

test("P1-2: delayed IME compositionend waits for final text; unconfirmed IME times out without sending spelling", () => {
  const h = createHarness();
  const sent = [];
  const input = h.makeNode("textarea", { value: "" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { sent.push(input.value); input.value = ""; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;

  // 1. Delayed compositionend (45ms after blur): waits and sends final text "你好", never "nihao".
  h.setActive(input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: input }));
  input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 10, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 10, target: btn, clientX: 350, clientY: 460 }));
  h.advance(20);
  assert.deepEqual(sent, [], "must not send raw spelling before compositionend");
  assert.equal(h.exports.mobileSendTapActive(form), true, "lock remains active while waiting for IME commit");

  input.value = "你好";
  input.dispatchEvent(h.makeEvent("input", { target: input }));
  input.dispatchEvent(h.makeEvent("compositionend", { target: input, data: "你好" }));
  h.advance(0);
  assert.deepEqual(sent, ["你好"], "must send final committed text once");
  assert.equal(h.exports.mobileSendTapActive(form), false, "lock releases after IME commit");

  // 2. Unconfirmed IME (compositionend never arrives): timeout cancels without sending "pinyin".
  h.setActive(input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: input }));
  input.value = "pinyin";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 11, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 11, target: btn, clientX: 350, clientY: 460 }));
  h.advance(300);
  assert.deepEqual(sent, ["你好"], "unconfirmed IME must not send raw spelling on timeout");
  assert.equal(input.value, "pinyin", "draft preserved for retry");
  assert.equal(h.exports.mobileSendTapActive(form), true, "a redraw would drop the word, so none for now");
  h.advance(700);
  assert.equal(h.exports.mobileSendTapActive(form), false, "without a commit redraws go on");

  // A commit that comes later still sends, with the committed text.
  input.value = "拼音";
  input.dispatchEvent(h.makeEvent("compositionend", { target: input, data: "拼音" }));
  h.advance(0);
  assert.deepEqual(sent, ["你好", "拼音"], "a slow commit still sends once");
  assert.equal(h.exports.mobileSendTapActive(form), false, "no lock after the commit");
});

test("the wait for the IME starts once the keyboard has closed, however long that takes", () => {
  const CLOSING_MS = 120, COMMIT_MS = 175; // together longer than the wait itself
  const h = createHarness();
  const sent = [];
  const input = h.makeNode("textarea", { value: "" });
  const form = h.makeNode("form", { id: "super-composer", queryMap: { ".composer-editor textarea": input } });
  form.requestSubmit = () => { sent.push(input.value); input.value = ""; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;
  const blur = input.blur;
  input.blur = () => { blur(); h.stall(CLOSING_MS); };

  h.setActive(input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: input }));
  input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 10, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 10, target: btn, clientX: 350, clientY: 460 }));
  h.advance(COMMIT_MS);
  input.value = "你好";
  input.dispatchEvent(h.makeEvent("input", { target: input }));
  input.dispatchEvent(h.makeEvent("compositionend", { target: input, data: "你好" }));
  h.advance(0);
  h.advance(1000);
  assert.deepEqual(sent, ["你好"]);
});

function composeAndTap() {
  const h = createHarness();
  const sent = [];
  const input = h.makeNode("textarea", { value: "" });
  const form = h.makeNode("form", { id: "super-composer", queryMap: { ".composer-editor textarea": input } });
  form.requestSubmit = () => { sent.push(input.value); input.value = ""; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;
  h.setActive(input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: input }));
  input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 10, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 10, target: btn, clientX: 350, clientY: 460 }));
  const commit = () => {
    input.value = "你好";
    input.dispatchEvent(h.makeEvent("compositionend", { target: input, data: "你好" }));
    h.advance(0);
  };
  const enter = () => h.dispatchDoc("click", h.makeEvent("click", { pointerId: -1, pointerType: "", detail: 0, target: btn, clientX: 0, clientY: 0 }));
  return { h, sent, input, commit, enter };
}

test("a slow commit does not send once the user has moved on", () => {
  for (const [what, leave] of [
    ["another chat", ({ h }) => h.dispatchWin("hashchange", h.makeEvent("hashchange"))],
    ["back in the box", ({ h, input }) => h.dispatchDoc("focusin", h.makeEvent("focusin", { target: input }))],
    ["sent as shown", ({ enter }) => assert.equal(enter().defaultPrevented, false)],
  ]) {
    const c = composeAndTap();
    c.h.advance(1000);
    leave(c);
    c.commit();
    assert.deepEqual(c.sent, [], what);
  }
});

test("without a commit the button works again after a moment", () => {
  const { h, sent, enter } = composeAndTap();
  h.advance(600);
  assert.equal(enter().defaultPrevented, true, "a quick repeat still waits");
  h.advance(400);
  assert.equal(enter().defaultPrevented, false);
  assert.equal(h.exports.mobileSendTapActive(), false, "and the page may redraw");
  assert.deepEqual(sent, [], "never sent by itself");
});

test("P1-3: keyboard Enter click is never swallowed after touch, and unrelated pointerdown keeps old ghost-click guard alive", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "first" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;

  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 20, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 20, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(submits, 1);

  // Keyboard Enter click on same button within 700ms window must NOT be swallowed.
  h.dispatchDoc("keydown", h.makeEvent("keydown", { key: "Enter", target: btn }));
  const kbClick = h.dispatchDoc("click", h.makeEvent("click", {
    target: btn, detail: 0, pointerId: -1, pointerType: "", clientX: 0, clientY: 0,
  }));
  assert.equal(kbClick.defaultPrevented, false, "keyboard Enter click must not be prevented");
  assert.equal(kbClick.immediateStopped, false, "keyboard Enter click must not be stopped");

  // Unrelated pointerdown elsewhere must NOT wipe previous gesture's delayed ghost-click suppression.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", {
    pointerType: "touch", pointerId: 21, target: h.makeNode("div"), clientX: 40, clientY: 40,
  }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", {
    pointerType: "touch", pointerId: 21, target: h.makeNode("div"), clientX: 40, clientY: 40,
  }));
  const delayedGhost = h.dispatchDoc("click", h.makeEvent("click", {
    target: h.makeNode("div"), detail: 0, clientX: 350, clientY: 460,
  }));
  assert.equal(delayedGhost.defaultPrevented, true, "delayed ghost click at old coords must still be suppressed");
});

test("P2-1: mobileSendTapActive is scoped to target container and clears on window blur, visibilitychange, or disconnect", () => {
  const h = createHarness();
  const input = h.makeNode("textarea", { value: "inbox" });
  const inboxDetail = h.makeNode("div", { id: "inbox-detail" });
  const otherPanel = h.makeNode("div", { id: "other-panel" });
  const box = h.makeNode("div", {
    parent: inboxDetail,
    matches: [".conv-cbox"],
    queryMap: { "[data-conv-input], [data-conv-draft-text], [data-gh-input], [data-doc-input], textarea": input },
  });
  const btn = h.makeNode("button", { type: "button", parent: box, matches: [".conv-cbox [data-conv-send-reply]"] });
  input.parentElement = box;

  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 30, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(inboxDetail), true, "active inside inboxDetail");
  assert.equal(h.exports.mobileSendTapActive(otherPanel), false, "not active for unrelated scope");
  assert.equal(h.exports.mobileSendTapActive(null), false, "explicit null scope must not lock");

  // Window blur clears active lock even without pointerup/pointercancel.
  h.dispatchWin("blur", h.makeEvent("blur"));
  assert.equal(h.exports.mobileSendTapActive(inboxDetail), false, "window blur must release lock");

  // Visibility hidden also releases lock.
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 31, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(inboxDetail), true);
  h.setVisibility("hidden");
  h.dispatchDoc("visibilitychange", h.makeEvent("visibilitychange"));
  assert.equal(h.exports.mobileSendTapActive(inboxDetail), false, "visibility hidden must release lock");

  // Disconnecting button/container also releases lock.
  h.setVisibility("visible");
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 32, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(h.exports.mobileSendTapActive(inboxDetail), true);
  btn.isConnected = false;
  assert.equal(h.exports.mobileSendTapActive(inboxDetail), false, "disconnected button must release lock");
});

test("R2 P1-1: pending IME coalesces duplicate touch and keyboard Enter/submit, and timeout keeps unconfirmed guard until edit or compositionend", () => {
  const h = createHarness();
  const sent = [];
  const input = h.makeNode("textarea", { value: "" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { sent.push(input.value); input.value = ""; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  input.parentElement = form;

  // 1. Pending IME: duplicate touch tap on same button coalesces without sending spelling.
  h.setActive(input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: input }));
  input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 40, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 40, target: btn, clientX: 350, clientY: 460 }));
  h.advance(60);

  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 41, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 41, target: btn, clientX: 350, clientY: 460 }));
  const dupClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 41, detail: 1, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(dupClick.defaultPrevented, true, "coalesced tap follow-up click must be suppressed");
  assert.deepEqual(sent, [], "duplicate touch during pending IME must not send raw spelling");

  // Keyboard Enter click and form submit during pending IME must also be blocked & merged.
  h.dispatchDoc("keydown", h.makeEvent("keydown", { key: "Enter", target: btn }));
  const kbClick = h.dispatchDoc("click", h.makeEvent("click", { pointerId: -1, pointerType: "", detail: 0, target: btn, clientX: 0, clientY: 0 }));
  assert.equal(kbClick.defaultPrevented, true, "keyboard Enter click during pending IME must be blocked");
  const subEv = h.dispatchDoc("submit", h.makeEvent("submit", { target: form }));
  assert.equal(subEv.defaultPrevented, true, "form submit during pending IME must be blocked");
  assert.deepEqual(sent, []);

  // Final compositionend sends committed text exactly once.
  input.value = "你好";
  input.dispatchEvent(h.makeEvent("input", { target: input }));
  input.dispatchEvent(h.makeEvent("compositionend", { target: input, data: "你好" }));
  h.advance(0);
  assert.deepEqual(sent, ["你好"], "pending IME must send committed text exactly once");

  // 2. Unconfirmed IME timeout keeps unconfirmed guard across 280ms retry until real edit or compositionend.
  h.setActive(input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: input }));
  input.value = "pinyin";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 42, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 42, target: btn, clientX: 350, clientY: 460 }));
  h.advance(280);
  assert.deepEqual(sent, ["你好"]);

  // Retrying tap at 280ms (within RECENT_BLUR_MS) without edit/compositionend must NOT send raw spelling.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 43, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 43, target: btn, clientX: 350, clientY: 460 }));
  assert.deepEqual(sent, ["你好"], "retry after unconfirmed IME timeout must not send raw spelling");
  const retryKb = h.dispatchDoc("click", h.makeEvent("click", { pointerId: -1, pointerType: "", detail: 0, target: btn, clientX: 0, clientY: 0 }));
  assert.equal(retryKb.defaultPrevented, true, "keyboard activation while unconfirmed must stay blocked");

  // New non-composing input confirms the text and re-enables sending.
  h.setActive(input);
  h.dispatchDoc("focusin", h.makeEvent("focusin", { target: input }));
  input.value = "拼音";
  input.dispatchEvent(h.makeEvent("input", { target: input, isComposing: false }));
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 44, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 44, target: btn, clientX: 350, clientY: 460 }));
  assert.deepEqual(sent, ["你好", "拼音"], "confirmed edit must allow sending");
});

test("R2 P1-2: cancelled gesture suppresses tail touch/click across mouse interleave, window blur, contextmenu, and nearby legacy clicks", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "draft" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  const otherCtrl = h.makeNode("button", { id: "foot-more", type: "button" });
  input.parentElement = form;

  // 1. Touch hold + interleaved mouse click + touch release after 500ms: lock clears on mouse down,
  //    tail touchend and redirected click(pointerId=50, target=#foot-more) are both suppressed.
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 50, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "mouse", pointerId: 1, target: otherCtrl, clientX: 30, clientY: 35 }));
  assert.equal(h.exports.mobileSendTapActive(), false, "mouse interleave releases lock immediately");
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "mouse", pointerId: 1, target: otherCtrl, clientX: 30, clientY: 35 }));
  h.advance(550);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 50, target: btn, clientX: 350, clientY: 460 }));
  const te1 = h.dispatchDoc("touchend", h.makeEvent("touchend", { target: btn }));
  assert.equal(te1.defaultPrevented, true, "tail touchend of mouse-cancelled touch must be prevented");
  const redirectedClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 50, detail: 1, target: otherCtrl, clientX: 30, clientY: 35 }));
  assert.equal(redirectedClick.defaultPrevented, true, "tail click of cancelled pointerId on another control must be suppressed");
  assert.equal(submits, 0);

  // 2. Touch down + window blur + real pointerup 540ms later: tail touchend and click(pointerId=51) are suppressed.
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 51, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchWin("blur", h.makeEvent("blur"));
  assert.equal(h.exports.mobileSendTapActive(), false, "window blur releases lock immediately");
  h.advance(540);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 51, target: btn, clientX: 350, clientY: 460 }));
  const te2 = h.dispatchDoc("touchend", h.makeEvent("touchend", { target: btn }));
  assert.equal(te2.defaultPrevented, true, "tail touchend after window blur must be prevented");
  const blurClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 51, detail: 1, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(blurClick.defaultPrevented, true, "tail click after window blur must be suppressed");
  assert.equal(submits, 0);

  // 3. contextmenu -> pointerup -> legacy MouseEvent(click) without pointerId must stay suppressed.
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 52, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("contextmenu", h.makeEvent("contextmenu", { target: btn }));
  assert.equal(h.exports.mobileSendTapActive(), false);
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 52, target: btn, clientX: 350, clientY: 460 }));
  const ctxLegacyClick = h.dispatchDoc("click", h.makeEvent("click", { target: btn, detail: 1, clientX: 350, clientY: 460 }));
  assert.equal(ctxLegacyClick.defaultPrevented, true, "legacy click after contextmenu+pointerup must be suppressed");
  assert.equal(submits, 0);

  // 4. Completed gesture + nearby touch pointerup + delayed legacy MouseEvent(click) must stay suppressed.
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 53, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 53, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(submits, 1);
  h.advance(30);
  const underneath = h.makeNode("div");
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 54, target: underneath, clientX: 354, clientY: 462 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 54, target: underneath, clientX: 354, clientY: 462 }));
  const nearbyLegacyGhost = h.dispatchDoc("click", h.makeEvent("click", { target: underneath, detail: 0, clientX: 350, clientY: 460 }));
  assert.equal(nearbyLegacyGhost.defaultPrevented, true, "delayed legacy ghost click must not be bypassed by nearby touch pointerup");
});

test("R3 P1-1: unconfirmed IME draft stays blocked across inbox DOM rebuild until edited or compositionend", () => {
  const h = createHarness();
  let clicks = 0;

  function buildInboxEditor(value) {
    const card = h.makeNode("div", {
      matches: ["[data-conv-id]"],
    });
    card.dataset = { convId: "larkx:oc_2" };
    const box = h.makeNode("div", {
      parent: card,
      matches: [".conv-cbox"],
    });
    const input = h.makeNode("textarea", {
      value,
      parent: box,
      attrs: ["data-conv-input"],
    });
    box.querySelector = (sel) => (sel.includes("[data-conv-input]") ? input : null);
    const btn = h.makeNode("button", {
      type: "button",
      parent: box,
      matches: [".conv-cbox [data-conv-send-reply]"],
    });
    btn.click = () => {
      const ev = h.dispatchDoc("click", h.makeEvent("click", { target: btn, clientX: 330, clientY: 440 }));
      if (!ev.defaultPrevented) clicks++;
    };
    return { card, box, input, btn };
  }

  // 1. IME composing "nihao" -> tap send -> timeout without compositionend.
  const ed1 = buildInboxEditor("");
  h.setActive(ed1.input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: ed1.input }));
  ed1.input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 60, target: ed1.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 60, target: ed1.btn, clientX: 330, clientY: 440 }));
  h.advance(300);
  assert.equal(clicks, 0);

  // 2. Poll redraw replaces DOM nodes with fresh textarea carrying same unconfirmed "nihao".
  ed1.input.isConnected = false;
  ed1.btn.isConnected = false;
  const ed2 = buildInboxEditor("nihao");

  // Touch retry and native click on rebuilt button without editing must stay blocked.
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 61, target: ed2.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 61, target: ed2.btn, clientX: 330, clientY: 440 }));
  const nativeClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 61, detail: 1, target: ed2.btn, clientX: 330, clientY: 440 }));
  assert.equal(nativeClick.defaultPrevented, true, "rebuilt inbox node must keep unconfirmed IME blocked");
  assert.equal(clicks, 0);

  // 3. Editing the rebuilt textarea confirms the draft and allows sending.
  h.setActive(ed2.input);
  ed2.input.value = "你好";
  ed2.input.dispatchEvent(h.makeEvent("input", { target: ed2.input, isComposing: false }));
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 62, target: ed2.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 62, target: ed2.btn, clientX: 330, clientY: 440 }));
  assert.equal(clicks, 1, "editing rebuilt inbox textarea must clear unconfirmed state and allow send");
});

test("R3 P1-2: cancelled pen contact with reused pointerId does not swallow the next independent pen click", () => {
  const h = createHarness();
  let submits = 0;
  const input = h.makeNode("textarea", { value: "draft" });
  const form = h.makeNode("form", {
    id: "super-composer",
    queryMap: { ".composer-editor textarea": input },
  });
  form.requestSubmit = () => { submits++; };
  const btn = h.makeNode("button", { type: "submit", form, parent: form, matches: ["form.composer button.send"] });
  const otherBtn = h.makeNode("button", { id: "other-btn", type: "button" });
  input.parentElement = form;

  // Contact 1 (pen, pointerId: 2): pressed on send button, cancelled via contextmenu, released -> click on sendBtn suppressed.
  h.setActive(input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "pen", pointerId: 2, target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("contextmenu", h.makeEvent("contextmenu", { target: btn, clientX: 350, clientY: 460 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "pen", pointerId: 2, target: btn, clientX: 350, clientY: 460 }));
  const firstClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "pen", pointerId: 2, detail: 1, target: btn, clientX: 350, clientY: 460 }));
  assert.equal(firstClick.defaultPrevented, true, "cancelled contact 1 click must be suppressed");
  assert.equal(submits, 0);

  // Contact 2 (SAME pen pointerId: 2): immediately clicks independent button >28px away -> must NOT be swallowed.
  h.advance(20);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "pen", pointerId: 2, target: otherBtn, clientX: 80, clientY: 120 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "pen", pointerId: 2, target: otherBtn, clientX: 80, clientY: 120 }));
  const secondClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "pen", pointerId: 2, detail: 1, target: otherBtn, clientX: 80, clientY: 120 }));
  assert.equal(secondClick.defaultPrevented, false, "independent pen contact reusing pointerId must not be swallowed");
  assert.equal(secondClick.immediateStopped, false);
});

test("R4 P1: GitHub PR comment and dispatch slots isolate unconfirmed IME drafts (same-text no false block, diff-text no false clear, rebuild preserves guard)", () => {
  const h = createHarness();
  const sent = [];

  function buildGitHubEditor({ itemId, mode, value, withExplicitAttr = true }) {
    const card = h.makeNode("div", {
      matches: ["[data-gh-current]"],
      dataset: { ghCurrent: itemId },
    });
    const activeTab = h.makeNode("button", {
      type: "button",
      dataset: { ghMode: mode },
      attrs: [["data-gh-mode", mode], ["aria-selected", "true"]],
      classes: ["conv-mode", "on"],
    });
    const dock = h.makeNode("div", {
      parent: card,
      matches: [".conv-dock"],
    });
    activeTab.parentElement = dock;
    const queryActiveTab = (sel) => (sel.includes("data-gh-mode") ? activeTab : null);
    dock.querySelector = queryActiveTab;
    card.querySelector = queryActiveTab;

    const box = h.makeNode("div", {
      parent: dock,
      matches: [".conv-cbox"],
    });
    const input = h.makeNode("textarea", {
      value,
      parent: box,
      attrs: withExplicitAttr ? [["data-gh-input", ""], ["data-gh-draft", mode]] : [["data-gh-input", ""]],
      dataset: withExplicitAttr ? { ghDraft: mode } : {},
    });
    box.querySelector = (sel) => (sel.includes("[data-gh-input]") ? input : null);
    const btn = h.makeNode("button", {
      type: "button",
      parent: box,
      matches: ['.conv-cbox [data-gh="send"]'],
    });
    btn.click = () => {
      const ev = h.dispatchDoc("click", h.makeEvent("click", { target: btn, clientX: 330, clientY: 440 }));
      if (!ev.defaultPrevented) sent.push({ mode, text: input.value });
    };
    return { card, dock, box, input, btn };
  }

  // Case A: same-text draft ("nihao") in comment (unconfirmed IME timeout) must NOT block confirmed dispatch ("nihao").
  const commentA = buildGitHubEditor({ itemId: "example/shop-api/pulls/412", mode: "comment", value: "" });
  h.setActive(commentA.input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: commentA.input }));
  commentA.input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 70, target: commentA.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 70, target: commentA.btn, clientX: 330, clientY: 440 }));
  h.advance(300);
  assert.deepEqual(sent, [], "timed-out unconfirmed comment must not send");

  // Switch to dispatch ("collie") with identical confirmed draft "nihao" (even without explicit data-gh-draft attr, tab role must separate).
  commentA.input.isConnected = false;
  commentA.btn.isConnected = false;
  const dispatchA = buildGitHubEditor({ itemId: "example/shop-api/pulls/412", mode: "collie", value: "nihao", withExplicitAttr: false });
  h.setActive(dispatchA.input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 71, target: dispatchA.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 71, target: dispatchA.btn, clientX: 330, clientY: 440 }));
  assert.deepEqual(sent, [{ mode: "collie", text: "nihao" }], "legitimate dispatch with same text must not be blocked by unconfirmed comment");

  // Case B: sending dispatch with different text ("confirmed task") must NOT clear comment's unconfirmed protection.
  const dispatchB = buildGitHubEditor({ itemId: "example/shop-api/pulls/412", mode: "collie", value: "confirmed task" });
  h.setActive(dispatchB.input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 72, target: dispatchB.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 72, target: dispatchB.btn, clientX: 330, clientY: 440 }));
  assert.deepEqual(sent, [
    { mode: "collie", text: "nihao" },
    { mode: "collie", text: "confirmed task" },
  ]);

  // Switch back to comment (fresh DOM node, same unconfirmed "nihao"): must STILL be blocked across mode switch and poll rebuild.
  dispatchB.input.isConnected = false;
  dispatchB.btn.isConnected = false;
  const commentRebuilt = buildGitHubEditor({ itemId: "example/shop-api/pulls/412", mode: "comment", value: "nihao" });
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 73, target: commentRebuilt.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 73, target: commentRebuilt.btn, clientX: 330, clientY: 440 }));
  const nativeClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 73, detail: 1, target: commentRebuilt.btn, clientX: 330, clientY: 440 }));
  assert.equal(nativeClick.defaultPrevented, true, "rebuilt comment slot must preserve unconfirmed IME guard after dispatch send");
  assert.equal(sent.length, 2, "unconfirmed comment must remain blocked");

  // Confirmed edit in comment slot clears only comment's guard and allows sending.
  h.setActive(commentRebuilt.input);
  commentRebuilt.input.value = "你好";
  commentRebuilt.input.dispatchEvent(h.makeEvent("input", { target: commentRebuilt.input, isComposing: false }));
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 74, target: commentRebuilt.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 74, target: commentRebuilt.btn, clientX: 330, clientY: 440 }));
  assert.deepEqual(sent, [
    { mode: "collie", text: "nihao" },
    { mode: "collie", text: "confirmed task" },
    { mode: "comment", text: "你好" },
  ]);
});

test("R4 P1: document comment card isolates drafts across modes and threads", () => {
  const h = createHarness();
  const sent = [];

  function buildDocEditor({ docId, threadId, mode, value }) {
    const card = h.makeNode("article", {
      matches: ["[data-doc-card]"],
      dataset: { docCard: docId },
    });
    const dock = h.makeNode("div", {
      parent: card,
      matches: [".conv-dock"],
      dataset: { mode },
    });
    const input = h.makeNode("textarea", {
      value,
      parent: dock,
      attrs: [["data-doc-input", ""], ["data-doc-draft", `${threadId}:${mode}`]],
      dataset: { docDraft: `${threadId}:${mode}` },
    });
    dock.querySelector = (sel) => (sel.includes("[data-doc-input]") ? input : null);
    const btnSel = mode === "collie" ? '.conv-dock [data-doc-action="handoff"]' : '.conv-dock [data-doc-action="review"]';
    const btn = h.makeNode("button", {
      type: "button",
      parent: dock,
      matches: [btnSel],
    });
    btn.click = () => {
      const ev = h.dispatchDoc("click", h.makeEvent("click", { target: btn, clientX: 330, clientY: 440 }));
      if (!ev.defaultPrevented) sent.push({ threadId, mode, text: input.value });
    };
    return { card, dock, input, btn };
  }

  // Unconfirmed IME "nihao" in thread-1 direct mode times out.
  const ed1 = buildDocEditor({ docId: "larkx:doc_1", threadId: "t1", mode: "direct", value: "" });
  h.setActive(ed1.input);
  h.dispatchDoc("compositionstart", h.makeEvent("compositionstart", { target: ed1.input }));
  ed1.input.value = "nihao";
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 80, target: ed1.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 80, target: ed1.btn, clientX: 330, clientY: 440 }));
  h.advance(300);
  assert.deepEqual(sent, []);

  // Switching to collie handoff with same text "nihao" must send immediately.
  const ed2 = buildDocEditor({ docId: "larkx:doc_1", threadId: "t1", mode: "collie", value: "nihao" });
  h.setActive(ed2.input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 81, target: ed2.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 81, target: ed2.btn, clientX: 330, clientY: 440 }));
  assert.deepEqual(sent, [{ threadId: "t1", mode: "collie", text: "nihao" }]);

  // Switching to another thread t2 direct mode with different text sends without clearing t1 direct guard.
  const ed3 = buildDocEditor({ docId: "larkx:doc_1", threadId: "t2", mode: "direct", value: "ok" });
  h.setActive(ed3.input);
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 82, target: ed3.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 82, target: ed3.btn, clientX: 330, clientY: 440 }));
  assert.deepEqual(sent, [
    { threadId: "t1", mode: "collie", text: "nihao" },
    { threadId: "t2", mode: "direct", text: "ok" },
  ]);

  // Returning to t1 direct mode with "nihao" must STILL block unconfirmed IME draft.
  const ed1Again = buildDocEditor({ docId: "larkx:doc_1", threadId: "t1", mode: "direct", value: "nihao" });
  h.dispatchDoc("pointerdown", h.makeEvent("pointerdown", { pointerType: "touch", pointerId: 83, target: ed1Again.btn, clientX: 330, clientY: 440 }));
  h.dispatchDoc("pointerup", h.makeEvent("pointerup", { pointerType: "touch", pointerId: 83, target: ed1Again.btn, clientX: 330, clientY: 440 }));
  const blockedClick = h.dispatchDoc("click", h.makeEvent("click", { pointerType: "touch", pointerId: 83, detail: 1, target: ed1Again.btn, clientX: 330, clientY: 440 }));
  assert.equal(blockedClick.defaultPrevented, true);
  assert.equal(sent.length, 2);
});
