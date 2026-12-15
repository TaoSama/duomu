import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

test("workbench shortcuts share the palette and pass the query to the question editor", () => {
  let active = false, editing = false, anotherDialog = false;
  const questions = [], clicks = [], commands = [];
  const element = () => ({
    events: new Map(), hidden: false,
    addEventListener(type, handler) { this.events.set(type, handler); },
    classList: new Set(),
    focus() { this.focused = true; },
    scrollIntoView() {},
  });
  const row = (text) => {
    const el = element();
    el.classList.remove = el.classList.delete;
    el.dataset = { wbSearchResult: text };
    el.click = () => clicks.push(text);
    return el;
  };
  const results = [row("问 Duomu 助手"), row("工作台首页 今天"), row("路由代理 收藏")];
  const empty = element(), group = element(), input = element(), body = element(), dialog = element(), document = element();
  group.querySelector = () => results.find((result) => !result.hidden);
  body.querySelectorAll = () => results;
  body.querySelector = () => empty;
  dialog.querySelector = (selector) => selector === "#wb-module-query" ? input : body;
  dialog.querySelectorAll = () => [group];
  dialog.showModal = () => { dialog.open = true; };
  dialog.close = () => { dialog.open = false; };
  document.querySelector = () => dialog.open || anotherDialog;
  document.activeElement = { closest() { return editing; } };
  const ctx = { window: {}, document };
  vm.runInNewContext(readFileSync(new URL("../../web/workbench-tools.js", import.meta.url), "utf8"), ctx);
  const palette = ctx.window.duomuWorkbenchTools.bindSearch(dialog, {
    enabled: () => active, open: () => palette.open("contents"), ask: (text) => questions.push(text),
    command: (row, query) => commands.push([row.dataset.wbSearchResult, query]),
  });
  function key(target, key, modifiers = {}) {
    const event = { key, ...modifiers, preventDefault() { this.defaultPrevented = true; } };
    target.events.get("keydown")(event);
    return !!event.defaultPrevented;
  }
  const change = (value) => {
    input.value = value;
    input.events.get("input")();
  };

  assert.equal(key(document, "/"), false);
  assert.equal(key(document, "k", { ctrlKey: true }), false);
  active = editing = true;
  assert.equal(key(document, "/"), false);
  editing = false;
  anotherDialog = true;
  assert.equal(key(document, "/"), false);
  anotherDialog = false;
  assert.equal(key(document, "/", { isComposing: true }), false);
  assert.equal(key(document, "/"), true);
  assert.equal(input.focused, true);
  assert.equal(group.hidden, false);
  assert.equal(results[0].classList.has("is-current"), true);
  assert.equal(key(input, "ArrowDown"), true);
  assert.equal(key(input, "Enter"), true);
  assert.deepEqual(clicks, ["工作台首页 今天"]);

  change("收藏");
  assert.deepEqual(results.map((result) => result.hidden), [true, true, false]);
  assert.equal(key(input, "Enter"), true);
  assert.deepEqual(clicks, ["工作台首页 今天", "路由代理 收藏"]);
  change("  一个问题  ");
  assert.equal(group.hidden, true);
  assert.equal(empty.hidden, false);
  assert.equal(key(input, "Enter", { isComposing: true }), false);
  assert.deepEqual(questions, []);
  assert.equal(key(input, "Enter"), true);
  assert.deepEqual(questions, ["一个问题"]);
  assert.equal(dialog.open, false);
  assert.equal(key(document, "k", { metaKey: true }), true);
  assert.equal(dialog.open, true);
  assert.equal(input.value, "");
  const askRow = results[0];
  askRow.hasAttribute = (name) => name === "data-wb-command";
  askRow.closest = (selector) => selector === "[data-wb-search-result]" ? askRow : null;
  askRow.click = () => dialog.events.get("click")({ target: askRow, button: 0 });
  change("  DuOMu  ");
  assert.equal(key(input, "Enter"), true);
  assert.deepEqual(commands, [["问 Duomu 助手", "DuOMu"]]);
  assert.equal(dialog.open, false);
  assert.equal(key(document, "k", { ctrlKey: true }), true);
  assert.equal(key(document, "k", { ctrlKey: true }), true);
  assert.equal(dialog.open, false);
});
