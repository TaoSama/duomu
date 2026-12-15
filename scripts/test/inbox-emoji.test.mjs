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
