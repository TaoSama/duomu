import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const indexHTML = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
const shellViews = readFileSync(new URL("../../web/shell-views.js", import.meta.url), "utf8");
const inboxListSrc = readFileSync(new URL("../../web/inbox-list.js", import.meta.url), "utf8");
const mobile5TabSrc = readFileSync(new URL("../../web/app-mobile-5tab.js", import.meta.url), "utf8");
const mobile5TabCSS = readFileSync(new URL("../../web/app-mobile-5tab.css", import.meta.url), "utf8");

test("mobile 5-tab assets are wired into index.html and shell-views.js in bundle-safe order", () => {
  const qv = indexHTML.indexOf('<script src="/app-mobile-quickview.js"></script>');
  const tab = indexHTML.indexOf('<script src="/app-mobile-5tab.js"></script>');
  const app = indexHTML.indexOf('<script src="/app.js"></script>');
  assert.ok(qv >= 0 && tab > qv && app > tab, "app-mobile-5tab.js loads after quickview and before app.js");
  assert.match(indexHTML, /<link rel="stylesheet" href="\/app-mobile-5tab\.css">/);
  assert.match(mobile5TabSrc, /^duomuApp\.register\(/, "starts with duomuApp.register for shell bundling");
  assert.doesNotMatch(mobile5TabSrc, /document\.currentScript/, "does not split shell bundle");
  assert.match(shellViews, /id="v-tasks"/);
  assert.match(shellViews, /id="v-tasks-host"/);
  assert.match(shellViews, /id="v-more"/);
  assert.match(shellViews, /id="v-today"/);
  assert.match(mobile5TabCSS, /@media \(max-width: 719\.98px\)/, "5-tab layout strictly scoped below 720px");
});

test("inbox-list queueReadAll marks read optimistically and Undo restores exact unread state without committing", async () => {
  const timers = [];
  const toasts = [];
  let draws = 0;
  let commits = 0;
  const listeners = new Map();
  const sandbox = {
    window: {},
    globalThis: {},
    innerWidth: 390,
    setTimeout(fn, ms) {
      const id = timers.length + 1;
      timers.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearTimeout(id) {
      const entry = timers.find((x) => x.id === id);
      if (entry) entry.cleared = true;
    },
    addEventListener(type, fn) {
      listeners.set(type, fn);
    },
    console,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(inboxListSrc, sandbox);
  const root = { addEventListener() {}, querySelector: () => null };
  const raw = {
    convs: [
      { id: "larkx:1", ext: "larkx", label: "飞书", last_at: "2026-04-01T10:00:00Z", unread: 3, at_me: true, app_unread: 3 },
      { id: "larkx:2", ext: "larkx", label: "飞书", last_at: "2026-04-01T09:50:00Z", unread: 2, at_me: false, app_unread: 2 },
    ],
  };
  const list = sandbox.window.duomuInboxList.bind(root, {
    data: () => raw,
    api: async () => ({}),
    draw: () => { draws++; },
    commit: async () => {},
    toast: (msg, kind, opts) => {
      const item = { msg, kind, opts, closed: false };
      toasts.push(item);
      return () => { item.closed = true; };
    },
    active: () => "",
  });

  // 1. Trigger mark-all-read with Undo
  let undoneCount = 0;
  list.queueReadAll(raw.convs, async () => { commits++; }, {
    getText: () => "2 个会话已读",
    onUndo: () => { undoneCount++; },
  });
  const optimistic = list.present(raw);
  assert.deepEqual(optimistic.convs.map((c) => [c.id, c.unread, c.at_me]), [
    ["larkx:1", 0, false],
    ["larkx:2", 0, false],
  ]);
  assert.equal(toasts.length, 1);
  assert.equal(commits, 0);

  // 2. Click Undo: unread counts & at_me are restored and commitFn is never called
  toasts[0].opts.action.onClick();
  assert.equal(undoneCount, 1);
  assert.equal(commits, 0);
  const restored = list.present(raw);
  assert.deepEqual(restored.convs.map((c) => [c.id, c.unread, c.at_me]), [
    ["larkx:1", 3, true],
    ["larkx:2", 2, false],
  ]);
  assert.equal(timers[0].cleared, true);

  // 3. Trigger again and let timer fire: commitFn runs once
  list.queueReadAll(raw.convs, async () => { commits++; });
  assert.equal(list.present(raw).convs.every((c) => c.unread === 0), true);
  timers[1].fn();
  await Promise.resolve();
  assert.equal(commits, 1);
  assert.ok(draws >= 3);
});
