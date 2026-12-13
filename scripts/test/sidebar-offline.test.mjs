import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";
import { readFileSync } from "node:fs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");
const fakeI18n = { t: (_key, _vars, fallback) => fallback };

function load(file, shared, extra = {}) {
  let register;
  const listeners = [];
  vm.runInNewContext(readWeb(file), {
    collieApp: { register: (fn) => { register = fn; } },
    globalThis: { CollieI18n: fakeI18n },
    document: { addEventListener: (type, fn) => listeners.push(type) },
    ...extra,
  });
  const gen = register(shared);
  const api = gen.next().value;
  Object.defineProperties(shared, Object.getOwnPropertyDescriptors(api));
  gen.next();
  return { api, listeners };
}

const esc = (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
const row = (id, machine) => ({ id, machine, presentation: { name: id }, attrs: ` data-row="${id}"`, html: `<li><a data-row="${id}"></a></li>` });
const render = (r) => `<li><a${r.attrs}></a></li>`;
const memoryStore = (data = {}) => ({
  data,
  get: (k, d) => (k in data ? JSON.parse(JSON.stringify(data[k])) : d),
  set: (k, v) => { data[k] = JSON.parse(JSON.stringify(v)); return true; },
});
const offlineShared = (machines, store = memoryStore()) => ({
  esc, store, state: { ok: true, machines },
  machineName: (id) => machines.find((m) => m.id === (id || ""))?.name || id,
  sessionGlyph: (kind) => `<i>${kind}</i>`,
});

test("an offline computer keeps its last rows, marked read-only, while online ones pass through", () => {
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const shared = offlineShared(machines);
  const { api, listeners } = load("app-sidebar-offline.js", shared);
  assert.deepEqual(listeners.sort(), ["click", "contextmenu"]);

  const first = api.withOfflineCache([row("a", ""), row("b", "mac"), row("c", "mac")], render);
  assert.deepEqual(first.map((r) => r.id), ["a", "b", "c"]);
  assert.ok(first.every((r) => !r.offlineCache));

  // macbook drops off: its agents vanish from the lists, its rows stay.
  machines[1] = { ...machines[1], online: false };
  const second = api.withOfflineCache([row("a", "")], render);
  assert.deepEqual(second.map((r) => r.id), ["a", "b", "c"]);
  const cached = second.filter((r) => r.machine === "mac");
  assert.ok(cached.every((r) => r.offlineCache && !r.active));
  assert.ok(cached.every((r) => r.html.includes('data-offline-cache="macbook"')));
  assert.equal(api.machineOnline("mac"), false);

  // Back online, the live list wins again and nothing stays marked.
  machines[1] = { ...machines[1], online: true };
  const third = api.withOfflineCache([row("a", ""), row("b", "mac")], render);
  assert.deepEqual(third.map((r) => r.id), ["a", "b"]);
  assert.ok(third.every((r) => !r.offlineCache));
});

test("a computer already offline when the page opens keeps the rows the hub still lists", () => {
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: false }];
  const shared = offlineShared(machines);
  const { api } = load("app-sidebar-offline.js", shared);
  const out = api.withOfflineCache([row("a", ""), row("h1", "mac")], render);
  assert.deepEqual(out.map((r) => r.id), ["a", "h1"]);
  assert.equal(out[1].offlineCache, true);
});

test("a project row shows its computer with a status dot and its sessions led by agent marks", () => {
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: false }];
  const shared = {
    esc, state: { ok: true, machines },
    store: { get: (_k, d) => d, set() {} },
    $: () => null,
    ico: (n) => `<svg data-ico="${n}"></svg>`,
    highlightSide: (s) => s,
    machineName: (id) => machines.find((m) => m.id === (id || ""))?.name || id,
    machineOnline: (id) => { const m = machines.find((x) => x.id === (id || "")); return !m || (m.local ? true : !!m.online); },
    machineColor: (id) => (id === "mac" ? "var(--topic-2)" : ""),
    shortKind: (k) => k || "",
    SIDE_KINDS: [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"], ["term", "终端"]],
    sessionGlyph: (k) => `<i>${k}</i>`,
    FOLDER_SVG: '<svg class="gico"></svg>',
    renderSessions() {},
  };
  const { api } = load("app-sidebar-projects.js", shared);
  const rows = [
    { id: "1", kind: "codex", rank: 1, html: "" }, { id: "2", kind: "codex", rank: 1, html: "" },
    { id: "3", kind: "claude", rank: 1, html: "" }, { id: "4", bucket: "term", term: "logs", rank: 1, html: "" },
  ];
  const g = { key: "mac\nshop", machine: "mac", label: "shop", rows, rootRows: rows, derivedRows: [], pinned: false };
  const html = api.renderProjectGroup(g, { query: "", rows, sideFold: {}, foldOf: (_fk, saved) => saved, endedRank: 9, extAll: false, recentN: 8 });
  assert.match(html, /<span class="proj-machine offline"[^>]*><span class="dot offline"><\/span><span class="pm-name">macbook<\/span><\/span>/);
  // The tag carries the computer's own color (grey while it is offline, from the CSS).
  assert.match(html, /<span class="proj-machine offline" style="--mc: var\(--topic-2\)"/);
  assert.doesNotMatch(html, /proj-pin-mark/);
  assert.match(html, /<span class="pa-marks" aria-hidden="true"><span class="pa-mark"><i>codex<\/i><\/span><span class="pa-mark"><i>claude<\/i><\/span><span class="pa-mark"><i>shell<\/i><\/span><\/span><span class="pa-n">4<\/span>/);
  assert.match(html, /title="4 个会话：Codex 2 · Claude 1 · 终端 1"/);
});

test("a reload while a computer is down still shows its last rows, and online again the hub wins", () => {
  const store = memoryStore();
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const live = (id) => ({ ...row(id, "mac"), kind: "codex", surface: "cli", cwd: "/w/shop", t: new Date(Date.UTC(2026, 11, 13)), href: "#/p/" + id, mark: { unread: true },
    presentation: { name: id, sub: "codex · shop · 3 分钟前", glyph: "<svg>big</svg>", dot: '<span class="dot working"></span>' } });
  const first = offlineShared(machines, store);
  load("app-sidebar-offline.js", first).api.withOfflineCache([row("a", ""), live("b"), live("c")], render);
  const snap = store.data.sideOfflineCache.mac;
  assert.deepEqual(snap.rows.map((r) => r.id), ["b", "c"]);
  // Only display fields are kept: no link, mark, HTML or drawn glyph.
  for (const r of snap.rows) {
    assert.deepEqual(Object.keys(r).filter((k) => ["href", "mark", "html", "attrs"].includes(k)), []);
    assert.equal(r.presentation.glyph, undefined);
    assert.equal(typeof r.t, "number");
  }

  // The page reloads while macbook is down: the hub no longer lists its panes.
  const down = machines.map((m) => (m.id === "mac" ? { ...m, online: false } : m));
  const second = offlineShared(down, store);
  const shown = load("app-sidebar-offline.js", second).api.withOfflineCache([row("a", "")], render);
  const cached = shown.filter((r) => r.machine === "mac");
  assert.deepEqual(cached.map((r) => r.id), ["b", "c"]);
  assert.ok(cached.every((r) => r.offlineCache && r.html.includes('data-offline-cache="macbook"')));
  assert.equal(cached[0].presentation.glyph, "<i>codex</i>");
  assert.equal(cached[0].presentation.sub, "codex · shop · 3 分钟前");

  // Back online after the reload: the hub's list replaces the cache, saved too.
  second.state.machines = machines;
  const back = second.withOfflineCache([row("a", ""), live("d")], render);
  assert.deepEqual(back.map((r) => r.id), ["a", "d"]);
  assert.ok(back.every((r) => !r.offlineCache));
  assert.deepEqual(store.data.sideOfflineCache.mac.rows.map((r) => r.id), ["d"]);
});

const DAY = 24 * 3600 * 1000;
// A Date whose now() the test moves, for a page left open across days.
const clock = (start = Date.now()) => {
  const c = { now: start };
  c.Date = class extends Date { static now() { return c.now; } };
  return c;
};
const down = (machines, id) => machines.map((m) => (m.id === id ? { ...m, online: false } : m));

test("an unpaired computer is forgotten, on screen and in the saved copy", () => {
  const store = memoryStore({ sideOfflineCache: { gone: { at: Date.now(), rows: [{ id: "g", machine: "gone", presentation: {} }] } } });
  const machines = [{ id: "", name: "devbox", local: true }];
  const out = load("app-sidebar-offline.js", offlineShared(machines, store)).api.withOfflineCache([row("a", "")], render);
  assert.deepEqual(out.map((r) => r.id), ["a"]);
  assert.deepEqual(Object.keys(store.data.sideOfflineCache), [""]);
});

test("a snapshot older than the limit is dropped on reload even when nothing else changed", () => {
  const old = Date.now() - 31 * DAY;
  const rows = [{ id: "s", machine: "stale", presentation: {} }];
  const store = memoryStore({ sideOfflineCache: { stale: { at: old, rows } } });
  // Only the stale computer is known, and it is down: no other write would happen.
  const machines = [{ id: "stale", name: "stale", online: false }];
  const out = load("app-sidebar-offline.js", offlineShared(machines, store)).api.withOfflineCache([], render);
  assert.deepEqual(out, []);
  assert.deepEqual(store.data.sideOfflineCache, {});
});

test("a page left open drops a computer's rows once it has been down past the limit", () => {
  const store = memoryStore();
  const c = clock();
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const shared = offlineShared(machines, store);
  const { api } = load("app-sidebar-offline.js", shared, { Date: c.Date });
  api.withOfflineCache([row("b", "mac")], render);
  shared.state.machines = down(machines, "mac");
  c.now += 29 * DAY;
  assert.deepEqual(api.withOfflineCache([], render).map((r) => r.id), ["b"]);
  c.now += 2 * DAY;
  assert.deepEqual(api.withOfflineCache([], render), []);
  assert.equal(store.data.sideOfflineCache.mac, undefined);
});

test("an online computer's saved age is refreshed while its rows stay the same", () => {
  const store = memoryStore();
  const c = clock();
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const shared = offlineShared(machines, store);
  const { api } = load("app-sidebar-offline.js", shared, { Date: c.Date });
  for (let d = 0; d < 40; d++) { api.withOfflineCache([row("b", "mac")], render); c.now += DAY; }
  shared.state.machines = down(machines, "mac");
  assert.deepEqual(api.withOfflineCache([], render).map((r) => r.id), ["b"]);
  assert.ok(c.now - store.data.sideOfflineCache.mac.at <= 2 * DAY);
});

test("at most 200 rows per computer are kept, saved and shown", () => {
  const store = memoryStore();
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const shared = offlineShared(machines, store);
  const { api } = load("app-sidebar-offline.js", shared);
  const many = Array.from({ length: 201 }, (_, i) => row("r" + i, "mac"));
  api.withOfflineCache(many, render);
  assert.equal(store.data.sideOfflineCache.mac.rows.length, 200);
  shared.state.machines = down(machines, "mac");
  // Same page, the hub lists nothing for it any more.
  assert.equal(api.withOfflineCache([], render).length, 200);
  // After a reload too.
  assert.equal(load("app-sidebar-offline.js", offlineShared(down(machines, "mac"), store)).api.withOfflineCache([], render).length, 200);
});

test("a reload keeps a cached session in the status section it was in, and its manual unread", () => {
  const store = memoryStore();
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const running = { ...row("x", "mac"), src: "ext", kind: "codex", live: true, status: "working", rawStatus: "working", bucket: "going", t: 5 };
  const flagged = { ...row("h", "mac"), src: "hist", kind: "claude", bucket: "recent", mark: { unread: true, pinned: true, title: "secret" }, t: 4 };
  load("app-sidebar-offline.js", offlineShared(machines, store)).api.withOfflineCache([running, flagged], render);
  const saved = store.data.sideOfflineCache.mac.rows;
  assert.equal(saved.some((r) => "mark" in r), false);
  const shown = load("app-sidebar-offline.js", offlineShared(down(machines, "mac"), store)).api.withOfflineCache([], render);
  const byId = Object.fromEntries(shown.map((r) => [r.id, r]));
  for (const k of ["src", "live", "status", "rawStatus", "bucket", "t"]) assert.equal(byId.x[k], running[k], k);
  assert.equal(JSON.stringify(byId.h.mark), JSON.stringify({ unread: true }));

  // The real status grouping puts them where they were before the reload.
  let status;
  vm.runInNewContext(readWeb("app-sidebar-status.js"), {
    collieApp: { register: (fn) => { const g = fn({}); status = g.next().value; g.next(); } },
    globalThis: { CollieI18n: fakeI18n },
  });
  assert.equal(status.statusBucket(byId.x), status.statusBucket(running));
  assert.equal(status.statusBucket(byId.x), "going");
  assert.equal(status.statusSubKind(byId.h), "unread");
});

test("a reload keeps cached sessions in the order the status view gave them", () => {
  const store = memoryStore();
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const ago = (min) => new Date(Date.UTC(2026, 11, 13, 12, 0) - min * 60000).toISOString();
  // Id order is the reverse of activity order, so a lost time would flip them.
  const run = (id, min) => ({ ...row(id, "mac"), src: "ext", kind: "claude", live: true, status: "working", rawStatus: "working", bucket: "going", humanAt: ago(min), startedAt: ago(min + 5), t: 1 });
  const unread = (id, min) => ({ ...row(id, "mac"), src: "hist", kind: "claude", bucket: "recent", endedAt: ago(90), mark: { unread: true, unread_at: ago(min), title: "secret" }, t: 1 });
  const before = [run("rvA", 50), run("rvZ", 1), unread("rvB", 30), unread("rvU", 2)];
  load("app-sidebar-offline.js", offlineShared(machines, store)).api.withOfflineCache(before, render);
  assert.equal(JSON.stringify(store.data.sideOfflineCache.mac.rows.find((r) => r.id === "rvU").unreadAt), JSON.stringify(ago(2)));
  const after = load("app-sidebar-offline.js", offlineShared(down(machines, "mac"), store)).api.withOfflineCache([], render);

  let status;
  vm.runInNewContext(readWeb("app-sidebar-status.js"), {
    collieApp: { register: (fn) => { const g = fn({}); status = g.next().value; g.next(); } },
    globalThis: { CollieI18n: fakeI18n },
  });
  const order = (rows) => [...rows].sort(status.compareStatusRows).map((r) => r.id);
  assert.deepEqual(order(before), ["rvU", "rvB", "rvZ", "rvA"]);
  assert.deepEqual(order(after), order(before));
  for (const r of after) assert.ok(status.resolveStatusSortTime(r) > 0, r.id);
});

test("signing out forgets the saved rows", () => {
  const store = memoryStore();
  store.del = (k) => { delete store.data[k]; };
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const shared = offlineShared(machines, store);
  const { api } = load("app-sidebar-offline.js", shared);
  api.withOfflineCache([row("b", "mac")], render);
  assert.ok(store.data.sideOfflineCache.mac);
  api.clearOfflineCache();
  assert.equal(store.data.sideOfflineCache, undefined);
  shared.state.machines = machines.map((m) => (m.id === "mac" ? { ...m, online: false } : m));
  assert.deepEqual(api.withOfflineCache([], render), []);
});

test("a cached row links nowhere, so it cannot be opened in a new tab either", () => {
  const machines = [{ id: "", name: "devbox", local: true }, { id: "mac", name: "macbook", online: true }];
  const shared = offlineShared(machines);
  const { api } = load("app-sidebar-offline.js", shared);
  const linked = (r) => `<li><a class="item"${r.attrs} href="#/p/${r.id}" title="x">t</a></li>`;
  api.withOfflineCache([row("b", "mac")], linked);
  machines[1] = { ...machines[1], online: false };
  const [cached] = api.withOfflineCache([], linked);
  assert.equal(cached.offlineCache, true);
  assert.doesNotMatch(cached.html, /href=/);
  assert.match(cached.html, /<a class="item" data-row="b" data-offline-cache="macbook" title="x">/);
  // Rows that bring their own HTML lose the link the same way.
  const [own] = api.markOffline([{ id: "o", machine: "mac", html: '<li><a class="item" data-row="o" href="#/x/o">t</a></li>' }]);
  assert.doesNotMatch(own.html, /href=/);
  const css = readWeb("app-sidebar-select.css");
  assert.match(css, /\.item\[data-offline-cache\] \.dot, \.item\[data-offline-cache\] \.dot::after \{ animation: none; \}/);
});
