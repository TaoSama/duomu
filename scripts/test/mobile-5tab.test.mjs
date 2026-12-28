import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const indexHTML = readFileSync(new URL("../../web/index.html", import.meta.url), "utf8");
const shellViews = readFileSync(new URL("../../web/shell-views.js", import.meta.url), "utf8");
const inboxListSrc = readFileSync(new URL("../../web/inbox-list.js", import.meta.url), "utf8");
const mobile5TabSrc = readFileSync(new URL("../../web/app-mobile-5tab.js", import.meta.url), "utf8");
const mobile5TabViewsSrc = readFileSync(new URL("../../web/app-mobile-5tab-views.js", import.meta.url), "utf8");
const mobile5TabCSS = readFileSync(new URL("../../web/app-mobile-5tab.css", import.meta.url), "utf8");
const mobile5TabViewsCSS = readFileSync(new URL("../../web/app-mobile-5tab-views.css", import.meta.url), "utf8");

test("mobile 5-tab assets are wired into index.html and shell-views.js in bundle-safe order and within line budget", () => {
  const qv = indexHTML.indexOf('<script src="/app-mobile-quickview.js"></script>');
  const tab = indexHTML.indexOf('<script src="/app-mobile-5tab.js"></script>');
  const views = indexHTML.indexOf('<script src="/app-mobile-5tab-views.js"></script>');
  const app = indexHTML.indexOf('<script src="/app.js"></script>');
  assert.ok(qv >= 0 && tab > qv && views > tab && app > views, "mobile 5-tab scripts load after quickview and before app.js");
  assert.match(indexHTML, /<link rel="stylesheet" href="\/app-mobile-5tab\.css">\s*<link rel="stylesheet" href="\/app-mobile-5tab-views\.css">/);
  for (const [name, src] of [
    ["app-mobile-5tab.js", mobile5TabSrc],
    ["app-mobile-5tab-views.js", mobile5TabViewsSrc],
  ]) {
    assert.match(src, /^(?:\/\/[^\n]*\n)*duomuApp\.register\(/, `${name}: bundle-safe header`);
    assert.doesNotMatch(src, /document\.currentScript/, `${name}: does not split shell bundle`);
    assert.ok(src.split("\n").length <= 500, `${name}: <= 500 lines`);
  }
  for (const [name, css] of [
    ["app-mobile-5tab.css", mobile5TabCSS],
    ["app-mobile-5tab-views.css", mobile5TabViewsCSS],
  ]) {
    assert.match(css, /@media \(max-width: 719\.98px\)/, `${name}: strictly scoped below 720px`);
    assert.ok(css.split("\n").length <= 500, `${name}: <= 500 lines`);
  }
  assert.match(mobile5TabCSS, /color:\s*var\(--on-attn\)/, "attn badge uses semantic --on-attn contrast token");
  assert.match(mobile5TabCSS, /color:\s*var\(--on-info\)/, "info badge uses semantic --on-info contrast token");
  assert.match(mobile5TabViewsSrc, /item\.enabled === true && !item\.paused/, "More timer count uses enabled && !paused semantics");
  assert.match(shellViews, /id="v-tasks"/);
  assert.match(shellViews, /id="v-tasks-host"/);
  assert.match(shellViews, /id="v-more"/);
  assert.match(shellViews, /id="v-today"/);
});

test("inbox-list queueReadAll supports Undo and preserves conversations that receive new messages before commit", async () => {
  const timers = [];
  const toasts = [];
  let draws = 0;
  const commits = [];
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
  list.queueReadAll(raw.convs, async (payload) => { commits.push(payload); }, {
    getText: () => "2 个会话已读",
    onUndo: () => { undoneCount++; },
  });
  const optimistic = list.present(raw);
  assert.deepEqual(optimistic.convs.map((c) => [c.id, c.unread, c.at_me]), [
    ["larkx:1", 0, false],
    ["larkx:2", 0, false],
  ]);
  assert.equal(toasts.length, 1);
  assert.equal(commits.length, 0);

  // 2. Click Undo: unread counts & at_me are restored and commitFn is never called
  toasts[0].opts.action.onClick();
  assert.equal(undoneCount, 1);
  assert.equal(commits.length, 0);
  const restored = list.present(raw);
  assert.deepEqual(restored.convs.map((c) => [c.id, c.unread, c.at_me]), [
    ["larkx:1", 3, true],
    ["larkx:2", 2, false],
  ]);
  assert.equal(timers[0].cleared, true);

  // 3. Trigger again, then simulate a new message arriving in larkx:1 during the 5s Undo window
  list.queueReadAll(raw.convs, async (payload) => { commits.push(payload); });
  assert.equal(list.present(raw).convs.every((c) => c.unread === 0), true);
  raw.convs[0] = { ...raw.convs[0], last_at: "2026-04-01T10:00:03Z", unread: 4, app_unread: 4 };
  const midWindow = list.present(raw);
  assert.equal(midWindow.convs[0].unread, 4, "newly arrived message in larkx:1 immediately surfaces during Undo window");
  assert.equal(midWindow.convs[1].unread, 0, "unchanged larkx:2 stays optimistically read");

  // 4. When timer fires, commitFn receives ONLY unchanged larkx:2 with its click-time if_current_by_id cursor
  timers[1].fn();
  await Promise.resolve();
  assert.equal(commits.length, 1);
  const committed = JSON.parse(JSON.stringify(commits[0]));
  assert.deepEqual(committed.ids, ["larkx:2"]);
  assert.deepEqual(committed.if_current_by_id, {
    "larkx:2": { last_at: "2026-04-01T09:50:00Z", unread: 2, app_unread: 2 },
  });
  assert.ok(draws >= 3);
});
