import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  const inboxCardActions = new Set();");
const end = app.indexOf('  $("#auto-body").addEventListener("change"', start);
assert.ok(start >= 0 && end > start);

for (const kind of ["card", "calendar"]) {
  test(`${kind} updates preserve the active reaction strip and restore card focus`, async () => {
    const convId = "larkx:g", msgId = "item", actionId = "respond";
    const document = { activeElement: null };
    const reaction = { pending: true };
    const strip = { children: [reaction] };
    const calls = [], errors = [];
    let respond;

    const bubble = {
      strip,
      set innerHTML(html) {
        this.card = makeCard(html);
        this.strip = null;
      },
      get firstElementChild() { return this.card; },
      contains(node) { return this.card.contains(node) || this.strip?.children.includes(node); },
      querySelector(sel) {
        assert.equal(sel, ":scope > .im-card");
        return this.card;
      },
      querySelectorAll(sel) {
        assert.equal(sel, "[data-im-id]");
        return [this.card.control];
      },
    };
    function makeCard(html) {
      const card = {
        html,
        dataset: { imConv: convId, imMsg: msgId },
        contains(node) { return node === this.control; },
        set outerHTML(next) {
          if (this.contains(document.activeElement)) document.activeElement = null;
          bubble.card = makeCard(next);
        },
      };
      card.control = {
        tagName: kind === "card" ? "BUTTON" : "SELECT",
        dataset: { imId: actionId, imVal: "accept" },
        closest: (sel) => sel === ".im-card" ? card : null,
        focus(options) {
          assert.equal(options.preventScroll, true);
          document.activeElement = this;
        },
      };
      return card;
    }
    bubble.card = makeCard("原内容");
    const ctx = vm.createContext({
      document,
      $: () => bubble,
      inboxCur: convId, inboxLoading: null,
      inboxDetails: new Map(),
      inboxDetail: { msgs: [{ id: msgId, view: { kind, title: "原内容" } }] },
      view: "auto", autoTab: "inbox",
      inboxOpen: () => ctx.view === "auto" && ctx.autoTab === "inbox",
      CSS: { escape: (s) => s },
      busy: (el, value = true) => { el.busy = value; },
      toast: (msg) => errors.push(msg),
      api: (p, opts) => {
        calls.push({ path: p, body: { ...opts.body } });
        return new Promise((resolve) => { respond = resolve; });
      },
      duomuInboxMessage: { render: (view) => view.title },
    });
    vm.runInContext(app.slice(start, end), ctx);
    const opts = { kind, actionId, sig: "sig", value: "accept" };

    for (const index of [1, 2]) {
      ctx.inboxDetails.set(convId, ctx.inboxDetail);
      const control = bubble.card.control;
      document.activeElement = control;
      const pending = ctx.runInboxAction(control, opts);
      assert.equal(kind === "card" ? control.busy : control.disabled, true);
      await ctx.runInboxAction(control, opts);
      assert.equal(calls.length, index, "the same card operation is blocked until its response");
      if (index === 2) document.activeElement = reaction;
      respond({ msg: { id: msgId, view: { kind, title: `已更新 ${index}` } } });
      await pending;

      assert.equal(bubble.card.html, `已更新 ${index}`);
      assert.equal(ctx.inboxDetails.has(convId), false);
      assert.equal(bubble.strip, strip);
      assert.equal(bubble.strip.children[0].pending, true);
      assert.equal(document.activeElement, index === 1 ? bubble.card.control : reaction);
      assert.equal(kind === "card" ? control.busy : control.disabled, false);
    }
    assert.deepEqual(calls, Array.from({ length: 2 }, () => ({
      path: "/api/inbox/action",
      body: { id: convId, message_id: msgId, kind, action_id: actionId, sig: "sig", value: "accept" },
    })));
    assert.deepEqual(errors, []);
  });
}

test("confirmation cancels without submission and retains the last accepted value", async () => {
  const listeners = {}, calls = [], dialogs = [], urls = [], errors = [];
  const card = { dataset: { imConv: "larkx:g", imMsg: "item" } };
  const ctx = vm.createContext({
    $: (sel) => sel === "#auto-body" ? { addEventListener: (event, fn) => { listeners[event] = fn; } } : null,
    inboxCur: "larkx:g", inboxLoading: null, inboxDetail: { msgs: [] }, inboxDetails: new Map(),
    view: "auto", autoTab: "inbox", CSS: { escape: (s) => s },
    inboxOpen: () => ctx.view === "auto" && ctx.autoTab === "inbox",
    syncPick: (el) => { el.visibleIndex = el.selectedIndex; },
    loadConv: async () => {},
    api: async (path, { body }) => { calls.push({ path, ...body }); return { ok: true }; },
    ask: (options) => new Promise((resolve) => { dialogs.push({ ...options, resolve }); }),
    toast: (message) => errors.push(message),
    window: { open: (url) => { urls.push(url); } },
  });
  const changeEnd = app.indexOf('  $("#auto-body").addEventListener("submit"', end);
  vm.runInContext(app.slice(start, changeEnd), ctx);
  function control(fields, selector) {
    const control = { ...fields, isConnected: true,
      dataset: { imAct: "card", imId: "action", imSig: "sig", imConfirmTitle: "确认操作" },
      closest: (query) => query === selector ? control : query === ".im-card" ? card : null,
    };
    return control;
  }
  let el = control({
    tagName: "SELECT", selectedIndex: 1, value: "next",
    options: [{ defaultSelected: true }, { defaultSelected: false }, { defaultSelected: false }],
  }, "select[data-im-act], input[data-im-act]");
  let change = listeners.change({ target: el });
  assert.equal(el.visibleIndex, 0);
  assert.equal(calls.length, 0);
  dialogs.at(-1).resolve(null);
  await change;
  assert.equal(calls.length, 0);
  assert.equal(el.disabled, false);

  el.selectedIndex = 1;
  change = listeners.change({ target: el });
  dialogs.at(-1).resolve(true);
  await change;
  assert.equal(calls.at(-1).path, "/api/inbox/action");
  assert.equal(calls.at(-1).value, "next");
  assert.equal(el.visibleIndex, 1);
  assert.equal(el.options[1].defaultSelected, true);
  el.selectedIndex = 2;
  change = listeners.change({ target: el });
  dialogs.at(-1).resolve(null);
  await change;
  assert.equal(el.visibleIndex, 1);
  assert.equal(calls.length, 1);

  el = control({ tagName: "INPUT", type: "datetime-local", defaultValue: "", value: "2026-11-29T19:30" },
    "select[data-im-act], input[data-im-act]");
  change = listeners.change({ target: el });
  assert.equal(el.value, "");
  dialogs.at(-1).resolve(true);
  await change;
  assert.equal(calls.at(-1).value, "2026-11-29 19:30");
  assert.equal(el.defaultValue, "2026-11-29T19:30");

  el = control({
    tagName: "SELECT", selectedIndex: 1, selectedOptions: [{ dataset: { imId: "menu", imSig: "sig", imVal: "30" } }],
  }, "select.im-overflow");
  change = listeners.change({ target: el });
  assert.equal(el.visibleIndex, 0);
  assert.equal(calls.length, 2);
  dialogs.at(-1).resolve(null);
  await change;
  assert.equal(calls.length, 2);
  change = listeners.change({ target: el });
  dialogs.at(-1).resolve(true);
  await change;
  assert.equal(calls.at(-1).action_id, "menu");
  assert.equal(calls.at(-1).value, "30");

  el.selectedOptions = [{ dataset: { url: "https://example.org/destination" } }];
  change = listeners.change({ target: el });
  dialogs.at(-1).resolve(null);
  await change;
  assert.deepEqual(urls, []);

  ctx.ask = async () => { throw new Error("确认框不可用"); };
  await listeners.change({ target: el });
  assert.deepEqual(errors, ["确认框不可用"]);
  assert.deepEqual(urls, []);
  assert.equal(calls.length, 3);
});
