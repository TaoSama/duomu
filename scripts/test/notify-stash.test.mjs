import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

function fixture(initial = []) {
  const source = readFileSync(new URL("../../web/app-notify-stash.js", import.meta.url), "utf8");
  const nodes = new Map();
  const handlers = {};
  const node = (id) => {
    if (nodes.has(id)) return nodes.get(id);
    const classes = new Set();
    const el = {
      id, hidden: false, innerHTML: "",
      classList: {
        add: (...names) => names.forEach((name) => classes.add(name)),
        toggle: (name, force) => { if (force) classes.add(name); else classes.delete(name); },
        contains: (name) => classes.has(name),
      },
      addEventListener: (event, fn) => { handlers[id + ":" + event] = fn; },
    };
    nodes.set(id, el);
    return el;
  };
  const shared = {
    sup: { stashed: initial },
    $: (selector) => node(selector.slice(1)),
    esc: (value) => String(value).replaceAll("&", "&amp;").replaceAll("<", "&lt;").replaceAll(">", "&gt;").replaceAll('"', "&quot;"),
    ico: (name) => name === "chevron-right" ? '<svg class="ico" viewBox="0 0 24 24" aria-hidden="true"><path d="m9 18 6-6-6-6"/></svg>' : "",
    hhmm: () => "14:02",
    updateSuperJump() {},
  };
  let api;
  const document = {
    addEventListener: (event, fn) => { handlers["document:" + event] = fn; },
    querySelector: () => null,
  };
  vm.runInNewContext(source, {
    duomuApp: { register: (fn) => { const it = fn(shared); api = it.next().value; } },
    document, Set, JSON, String, Array,
  });
  return {
    api, nodes, handlers, shared,
    clickBar: () => handlers["notify-stash-wrap:click"]({
      preventDefault() {},
      target: { closest: (selector) => selector === "[data-toggle-notify-stash]" ? {} : null },
    }),
  };
}

test("stash stays hidden and has no filtered entry IDs when empty", () => {
  const f = fixture();
  f.api.renderNotifyStash();
  assert.equal(f.nodes.get("notify-stash-wrap").hidden, true);
  assert.equal(f.api.notifyStashEntryIDs().size, 0);
});

test("stash renders existing notices, filters their original rows, and expands on demand", () => {
  const f = fixture([
    { id: "t1", entry: "e1", text: "sync 完成", at: "2026-12-10T14:02:00Z" },
    { id: "t2", entry: "e2", text: "子任务跑完", at: "2026-12-10T14:03:00Z" },
  ]);
  f.api.renderNotifyStash();
  const wrap = f.nodes.get("notify-stash-wrap"), bar = f.nodes.get("notify-stash-bar"), list = f.nodes.get("notify-stash-list");
  assert.equal(wrap.hidden, false);
  assert.equal(wrap.classList.contains("multi-bucket"), false, "expanded rows must not inherit the compact bar's hidden summaries");
  assert.match(bar.innerHTML, /后台通知 \(2\)/);
  assert.match(bar.innerHTML, /下次发消息时一起带入/);
  assert.match(bar.innerHTML, /aria-expanded="false"/);
  assert.equal(list.hidden, true);
  assert.deepEqual([...f.api.notifyStashEntryIDs()].sort(), ["e1", "e2"]);

  f.clickBar();
  assert.equal(list.hidden, false);
  assert.match(bar.innerHTML, /aria-expanded="true"/);
  assert.match(list.innerHTML, /sync 完成/);
  assert.match(list.innerHTML, /子任务跑完/);

  f.shared.sup.stashed = [];
  f.api.renderNotifyStash();
  assert.equal(wrap.hidden, true);
  assert.equal(list.innerHTML, "");
  assert.equal(f.api.notifyStashEntryIDs().size, 0);
});

test("stash text is escaped in both collapsed and expanded views", () => {
  const f = fixture([{ id: "t1", entry: "e1", text: '<img src=x onerror="boom">', at: "2026-12-10T14:02:00Z" }]);
  f.api.renderNotifyStash();
  f.clickBar();
  const html = f.nodes.get("notify-stash-bar").innerHTML + f.nodes.get("notify-stash-list").innerHTML;
  assert.doesNotMatch(html, /<img src=x/);
  assert.match(html, /&lt;img src=x onerror=&quot;boom&quot;&gt;/);
});

test("released notices render as escaped context attached to their human message", () => {
  const f = fixture();
  const entries = [
    { id: "u1", role: "user", text: "继续", at: "2026-12-10T14:06:00Z" },
    { id: "e1", role: "event", text: "同步完成", at: "2026-12-10T14:02:00Z", stashed_with: "u1" },
    { id: "e2", role: "event", text: '<img src=x onerror="boom">', at: "2026-12-10T14:03:00Z", stashed_with: "u1" },
    { id: "e3", role: "event", text: "其他消息的背景", stashed_with: "u2" },
  ];
  const html = f.api.notifyStashContextHTML(entries[0], entries.filter((entry) => entry.stashed_with === entries[0].id));
  assert.match(html, /<details class="rich-details notify-stash-context" open>/);
  assert.match(html, /随这条消息带入 · 2 条后台通知/);
  assert.match(html, /同步完成/);
  assert.doesNotMatch(html, /其他消息的背景/);
  assert.doesNotMatch(html, /<img src=x/);
  assert.match(html, /&lt;img src=x onerror=&quot;boom&quot;&gt;/);
  assert.equal(f.api.notifyStashContextHTML(entries[1], []), "");
});

test("topic lift rules leave the stash popup anchored to its own bar", () => {
  const css = readFileSync(new URL("../../web/app-composer.css", import.meta.url), "utf8");
  assert.ok(css.includes("#super-composer:has(#ptx-bar:not([hidden])) #pending-list"));
  assert.ok(css.includes("#super-composer:has(#ptx-bar:not([hidden]) .ptx-bar-note) #pending-list"));
  assert.ok(!css.includes("#super-composer:has(#ptx-bar:not([hidden])) .pending-list"));
  assert.ok(!css.includes("#super-composer:has(#ptx-bar:not([hidden]) .ptx-bar-note) .pending-list"));
});
