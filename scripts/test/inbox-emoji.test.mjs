import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

test("emoji picker toggles from its trigger and maintains state across dismissal and insertion", () => {
  const queued = [];
  let shown;
  class Picker extends EventTarget {
    style = {};
    attributes = new Map();
    setAttribute(name, value) { this.attributes.set(name, value); }
    querySelector() { return null; }
    showPopover({ source }) {
      assert.equal(this.attributes.get("popover"), "auto");
      assert.equal(source, trigger);
      this.open = true;
      shown = this;
    }
    hidePopover() {
      this.dispatchEvent(Object.assign(new Event("beforetoggle"), { newState: "closed" }));
      this.open = false;
      queued.push(() => this.dispatchEvent(Object.assign(new Event("toggle"), { newState: "closed" })));
    }
    matches() { return this.open; }
    remove() { this.removed = true; }
    press(label) {
      const target = { closest: () => ({ dataset: { emojiLabel: label } }) };
      const click = new Event("click");
      Object.defineProperty(click, "target", { value: target });
      this.dispatchEvent(click);
    }
  }
  const trigger = {
    expanded: "false",
    hasAttribute: (name) => name === "data-inline-emoji",
    setAttribute(_name, value) { this.expanded = value; },
    after() {},
    getBoundingClientRect: () => ({ left: 24, top: 600, bottom: 632 }),
  };
  const input = {
    value: "前旧后", selectionStart: 1, selectionEnd: 2, inputs: 0,
    setRangeText(token, start, end, mode) {
      assert.equal(mode, "end");
      this.value = this.value.slice(0, start) + token + this.value.slice(end);
      this.selectionStart = this.selectionEnd = start + token.length;
    },
    focus() { this.focused = true; },
    getBoundingClientRect: () => ({ top: 550 }),
    dispatchEvent(event) { assert.equal(event.type, "input"); assert.ok(event.bubbles); this.inputs++; },
  };
  const window = { duomuMarkdown: { esc: String }, addEventListener() {}, innerWidth: 390, innerHeight: 844 };
  const context = vm.createContext({ window, Event, document: {
    createElement: () => new Picker(), addEventListener() {},
  } });
  vm.runInContext(readFileSync(new URL("../../web/inbox-emoji.js", import.meta.url), "utf8"), context);
  const lark = { emoji: [{ key: "FROWN", label: "皱眉" }, { key: "HEART", label: "爱心" }] };
  const { click } = window.duomuInboxEmoji;
  function pressTrigger() {
    // A button associated with the popover is exempt from pointerup light-dismiss.
    if (shown?.open && shown !== trigger.popoverTargetElement) shown.hidePopover();
    const event = new Event("click", { cancelable: true });
    assert.equal(click(trigger, lark, input, event), true);
    assert.equal(event.defaultPrevented, true);
  }
  pressTrigger();
  const first = trigger.popoverTargetElement;
  assert.equal(trigger.expanded, "true");
  assert.equal(first.open, true);
  pressTrigger();
  assert.equal(first.open, false);
  assert.equal(trigger.expanded, "false");
  // The previous popover's queued close event must leave the newly opened one alone.
  pressTrigger();
  const picker = trigger.popoverTargetElement;
  assert.notEqual(picker, first);
  queued.shift()();
  assert.ok(first.removed && picker.open);
  assert.equal(trigger.popoverTargetElement, picker);
  assert.equal(trigger.expanded, "true");
  picker.press("皱眉");
  picker.press("爱心");
  assert.equal(input.value, "前[皱眉][爱心]后");
  assert.equal(input.selectionStart, input.value.length - 1);
  assert.ok(input.focused && picker.open);
  assert.equal(input.inputs, 2);
  // Escape and light dismiss both make the native popover emit this toggle.
  picker.hidePopover();
  assert.equal(trigger.expanded, "false");
  queued.shift()();
  assert.equal(trigger.popoverTargetElement, null);
  assert.ok(picker.removed);
});

test("emoji picker separates fixed recent section from scrollable all-emoji section and clamps within short viewport", () => {
  let created;
  class Picker extends EventTarget {
    style = {};
    offsetWidth = 294;
    offsetHeight = 200;
    setAttribute() {}
    querySelector() { return null; }
    showPopover() { this.open = true; }
    hidePopover() { this.open = false; }
    matches() { return this.open; }
    remove() {}
  }
  const trigger = {
    hasAttribute: (n) => n === "data-inline-emoji",
    setAttribute() {},
    after() {},
    getBoundingClientRect: () => ({ left: 260, top: 280, bottom: 312 }),
  };
  const input = { getBoundingClientRect: () => ({ top: 250 }) };
  const window = { duomuMarkdown: { esc: String }, addEventListener() {}, innerWidth: 390, innerHeight: 844 };
  const document = {
    documentElement: { style: { getPropertyValue: (k) => k === "--vh" ? "340px" : "0px" } },
    createElement: () => (created = new Picker()),
    addEventListener() {},
  };
  const ctx = vm.createContext({ window, Event, document });
  vm.runInContext(readFileSync(new URL("../../web/inbox-emoji.js", import.meta.url), "utf8"), ctx);
  const lark = {
    emoji: Array.from({ length: 40 }, (_, i) => ({ key: `E${i}`, label: `表情${i}` })),
    recent_emoji: ["E0", "E1"],
  };
  window.duomuInboxEmoji.click(trigger, lark, input, new Event("click", { cancelable: true }));
  assert.match(created.innerHTML, /class="inline-emoji-grid inline-emoji-recent"/);
  assert.match(created.innerHTML, /class="inline-emoji-all-wrap"><div class="inline-emoji-all"><div class="inline-emoji-grid">/);
  const top = Number.parseFloat(created.style.top);
  const maxH = Number.parseFloat(created.style.maxHeight);
  assert.ok(top >= 8, `picker top ${top} must stay inside viewport`);
  assert.ok(top + created.offsetHeight <= 340 - 8, `picker bottom must stay within --vh (340px)`);
  assert.ok(maxH <= 340 - 16, `picker maxHeight ${maxH} must stay within --vh`);
});
