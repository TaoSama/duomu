import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "./page-vm.mjs";

const readWeb = (file) => readFileSync(new URL("../../web/" + file, import.meta.url), "utf8");

function makeI18n() {
  const zh = new Map(), en = new Map();
  return {
    add(dict) {
      for (const [k, pair] of Object.entries(dict)) { zh.set(k, pair[0]); en.set(k, pair[1]); }
    },
    t(key, vars, fallback) {
      const v = en.get(key) ?? fallback;
      if (typeof v === "string" && vars) return v.replace(/\{(\w+)\}/g, (_, m) => String(vars[m] ?? ""));
      return v;
    },
    isEn: () => true,
    applyDOM() {},
  };
}

function makeEl(id) {
  const el = {
    id, innerHTML: "", hidden: false, textContent: "", value: "", dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = String(v); },
    getAttribute(k) { return this.attrs[k] ?? null; },
    addEventListener() {}, append(c) { this._last = c; }, remove() {}, replaceWith() {},
    querySelector: () => null, querySelectorAll: () => [], focus() {}, closest: () => null,
  };
  return el;
}

function harness(sup = { kb: true, kb_status: "on" }) {
  const calls = [];
  const clickHandlers = [];
  const hosts = new Map();
  const shared = {
    sup,
    autoTab: "inbox",
    view: "auto",
    esc: String,
    ico: (name) => `<i data-ico="${name}"></i>`,
    $: (sel) => {
      const id = sel.replace(/[#.]/g, "");
      if (!hosts.has(id)) hosts.set(id, makeEl(id));
      return hosts.get(id);
    },
    $$: () => [],
    store: { get: () => null, set() {} },
    toast() {},
    ask: async () => true,
    location: { hash: "#/auto/kb" },
    replaceHash() {},
  };
  const sandbox = {
    duomuApp: { register: (fn) => { modules.push(fn); } },
    addEventListener() {},
    document: {
      addEventListener(type, fn) { if (type === "click") clickHandlers.push(fn); },
      createElement: () => makeEl("dynamic"),
      body: makeEl("body"),
    },
    globalThis: {},
    location: shared.location,
    window: {},
    innerHeight: 800, innerWidth: 1280,
    structuredClone: (v) => JSON.parse(JSON.stringify(v)),
    setTimeout, clearTimeout, URLSearchParams, URL, AbortController,
    // Inbox renderers are exercised by their own tests; these stubs only
    // mark which shared piece drew each part of the archive.
    duomuExt: {
      avatar: (c, title) => `<span class="inbox-ava" data-ext="${c.ext}" data-kind="${c.kind}"${c.doc_type ? ` data-doc-type="${c.doc_type}"` : ""} title="${title}"></span>`,
      shortTime: (at) => `short(${at})`,
      dayLabel: (at) => String(at).slice(0, 10),
      archivedMessagesHTML: (c, msgs) => msgs.map((m) => `<li data-ext="${c.ext}" data-mine="${!!m.mine}">${m.view ? m.view.kind : `plain(${m.text})`}</li>`).join(""),
    },
    duomuInboxMessage: { render: (view) => `<a class="im-link-card" data-tone="${view.nodes[0].tone}" href="${view.nodes[0].url}">${view.nodes[0].text}</a>` },
    duomuInboxLarkRender: { summary: (m) => `lark(${m.text.replace(/\s+/g, " ")})` },
    duomuWorkbench: { moduleIcon: (m) => `[${m.icon}]`, moduleHref: (m) => `#/wb/${m.id}` },
  };
  shared.fullTime = (at) => `full(${at})`;
  shared.hhmm = (at) => `hhmm(${at})`;
  shared.normMsg = (t) => String(t || "").replace(/\s+/g, " ").trim();
  shared.inboxPendingHref = (c) => `#/inbox/${c.ext}/${c.id.slice(c.ext.length + 1)}`;
  const modules = [];
  sandbox.globalThis.DuomuI18n = makeI18n();
  sandbox.window.duomuI18n = sandbox.globalThis.DuomuI18n;
  vm.runInNewContext(readWeb("i18n-kb.js"), sandbox);
  vm.runInNewContext(readWeb("kb-map-layout.js"), sandbox);
  vm.runInNewContext(readWeb("app-lark-artifact-core.js"), sandbox);
  for (const file of ["app-kb.js", "app-kb-library.js", "app-kb-detail.js", "app-kb-map.js", "app-kb-map-panel.js", "app-kb-map-topics.js", "app-kb-settings.js", "app-kb-placement.js", "app-kb-group.js", "app-kb-settings-page.js"]) {
    vm.runInNewContext(readWeb(file), sandbox);
  }
  for (const fn of modules) {
    const gen = fn(shared);
    Object.defineProperties(shared, Object.getOwnPropertyDescriptors(gen.next().value));
    gen.next();
  }
  shared.api = async (path, opts) => { calls.push([path, opts]); return routes[path]?.(path, opts) ?? {}; };
  const routes = {};
  return {
    shared, calls, hosts, routes, document: sandbox.document,
    async click(target) {
      for (const fn of clickHandlers) await fn({ target });
    },
  };
}

const sampleEntries = [
  { object_id: "proj-1", kind: "project", title: "Atlas", status: "active", pinned: true, private: false, updated_at: 100 },
  { object_id: "chat-1", kind: "chat", title: "Weekly chat", status: "active", private: true, updated_at: 90 },
  { object_id: "person-old", kind: "person", title: "Old contact", status: "fading", private: false, updated_at: 80 },
];

test("the library renders pinned, active and stale groups without internal ids", async () => {
  const { shared, hosts, routes } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  routes["/api/kb/entries/proj-1"] = () => ({ entry: sampleEntries[0], provenance: [], links: [] });
  routes["/api/kb/entries/proj-1/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  const html = hosts.get("kb-list-scroll").innerHTML;
  assert.match(html, /Pinned/);
  assert.match(html, /Stale/);
  assert.match(html, /data-kb-open="proj-1"/);
  // Public derived archives carry the Public badge (private default is quiet in the list), and no raw object_id leaks as a label.
  assert.match(html, /Public/);
  assert.doesNotMatch(html, /Private/);
  assert.doesNotMatch(html, /chat-1</);
});

test("the library places Map next to the heading and keeps settings before trash", async () => {
  const { shared, hosts } = harness();
  await shared.renderKBLibrary();
  const header = hosts.get("auto-body").innerHTML.match(/class="kb-list-head">([\s\S]*?)<\/div>\s*<\/div>/)?.[1];
  assert.match(header, /<h2>Knowledge base<\/h2>\s*<button[^>]*id="kb-open-map" title="Map"/);
  assert.match(header, /class="kb-list-acts">\s*<button[^>]*id="kb-open-rules"[^>]*>[\s\S]*?<\/button>\s*<button[^>]*id="kb-open-trash"/);
});

test("search uses the browser endpoint with scope and renders grouped hits", async () => {
  const { shared, hosts, calls, routes } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  routes["/api/kb/entries/proj-1"] = () => ({ entry: sampleEntries[0], provenance: [], links: [] });
  routes["/api/kb/entries/proj-1/summary"] = () => ({ summary: "" });
  routes["/api/kb/search?q=atlas&scope=public"] = () => ({
    results: [{ id: "proj-1", kind: "project", title: "Atlas", snippet: "atlas body", updated_at: 100 }],
  });
  await shared.renderKBLibrary();
  shared.kbState.query = "atlas";
  shared.kbState.scope = "public";
  const data = await shared.kbAPI.search("atlas", "all", "public");
  assert.equal(data.results[0].id, "proj-1");
  assert.ok(calls.some(([p]) => p === "/api/kb/search?q=atlas&scope=public"));
});

test("a raw entry exposes promotion but no visibility switch", async () => {
  const { shared, hosts, routes } = harness();
  const raw = { object_id: "doc-1", kind: "doc", title: "Spec", status: "active", private: true, updated_at: 1 };
  routes["/api/kb/entries"] = () => ({ entries: [raw] });
  routes["/api/kb/entries/doc-1"] = () => ({ entry: raw, provenance: [{ source: "ext:larkx", ref: "conv", locator: "" }], links: [] });
  routes["/api/kb/entries/doc-1/summary"] = () => ({ summary: "raw text" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("doc-1");
  const col = hosts.get("kb-detail-col").innerHTML;
  assert.match(col, /data-kb-promote="doc-1"/);
  assert.doesNotMatch(col, /data-kb-visibility/);
  assert.match(col, /raw text/); // materialized summary is shown
});

test("a derived entry exposes the visibility switch but no promotion", async () => {
  const { shared, hosts, routes } = harness();
  const topic = { object_id: "topic-1", kind: "topic", title: "T", status: "active", private: true, updated_at: 1 };
  routes["/api/kb/entries"] = () => ({ entries: [topic] });
  routes["/api/kb/entries/topic-1"] = () => ({ entry: topic, provenance: [], links: [] });
  routes["/api/kb/entries/topic-1/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("topic-1");
  const col = hosts.get("kb-detail-col").innerHTML;
  assert.match(col, /data-kb-visibility="topic-1"/);
  assert.doesNotMatch(col, /data-kb-promote/);
});

test("a stale detail response cannot overwrite the newest selected entry", async () => {
  const { shared, hosts, routes } = harness();
  const stale = { object_id: "stale-a", kind: "topic", title: "Stale A", status: "active", private: false, updated_at: 1 };
  const latest = { object_id: "latest-b", kind: "topic", title: "Latest B", status: "active", private: false, updated_at: 2 };
  let resolveStale;
  routes["/api/kb/entries/stale-a"] = () => new Promise((resolve) => { resolveStale = resolve; });
  routes["/api/kb/entries/stale-a/summary"] = () => ({ summary: "" });
  routes["/api/kb/entries/latest-b"] = () => ({ entry: latest, provenance: [], links: [] });
  routes["/api/kb/entries/latest-b/summary"] = () => ({ summary: "" });

  const first = shared.renderKBDetail(stale.object_id);
  await Promise.resolve();
  assert.equal(typeof resolveStale, "function");
  await shared.renderKBDetail(latest.object_id);
  assert.match(hosts.get("kb-detail-col").innerHTML, /Latest B/);
  resolveStale({ entry: stale, provenance: [], links: [] });
  await first;
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /Latest B/);
  assert.doesNotMatch(html, /Stale A/);
  assert.equal(shared.kbState.detail.has(stale.object_id), false, "an older detail request cannot repopulate the cache");
});

function kbArchiveSwitchHarness() {
  const ctx = harness();
  const a = { object_id: "a", kind: "topic", title: "A", status: "active", private: false, updated_at: 1 };
  const b = { object_id: "b", kind: "topic", title: "B", status: "active", private: false, updated_at: 2 };
  const c = { object_id: "c", kind: "topic", title: "C", status: "active", private: false, updated_at: 3 };
  const d = { object_id: "d", kind: "topic", title: "D", status: "active", private: false, updated_at: 4 };
  ctx.routes["/api/kb/entries/a"] = () => ({
    entry: a, provenance: [], links: [
      { to: "c", relation: "related", state: "active" },
      { to: "d", relation: "related", state: "excluded" },
    ],
  });
  ctx.routes["/api/kb/entries/a/summary"] = () => ({ summary: "" });
  ctx.routes["/api/kb/entries/b"] = () => ({ entry: b, provenance: [], links: [] });
  ctx.routes["/api/kb/entries/b/summary"] = () => ({ summary: "" });
  ctx.shared.kbState.entries = [a, b, c, d];
  ctx.shared.kbState.selectedId = "a";
  return {
    ...ctx,
    async renderA() { await ctx.shared.renderKBDetail("a"); },
    renderB() { return ctx.shared.renderKBDetail("b"); },
  };
}

test("unlink and reallow stay bound to the rendered archive after selection moves", async () => {
  const ctx = kbArchiveSwitchHarness();
  await ctx.renderA();
  const col = ctx.hosts.get("kb-detail-col");
  const panelA = col.innerHTML;
  const oldUnlink = {
    disabled: false,
    dataset: { kbUnlink: "c", kbFrom: "a", relation: "related" },
    closest(selector) { return selector === "button" ? oldUnlink : null; },
  };
  const oldReallow = {
    disabled: false,
    dataset: { kbReallow: "d", kbFrom: "a", relation: "related" },
    closest(selector) { return selector === "button" ? oldReallow : null; },
  };
  const renderingB = ctx.renderB();
  ctx.shared.kbState.selectedId = "b";
  await renderingB;
  const { detail } = ctx.shared.kbState;
  detail.set("c", { links: [] });
  detail.set("d", { links: [] });
  await ctx.click(oldUnlink);
  await ctx.click(oldReallow);
  assert.equal(detail.has("a"), false, "both corrections evict the rendered endpoint");
  assert.equal(detail.has("c"), false, "unlink evicts the opposite endpoint");
  assert.equal(detail.has("d"), false, "reallow evicts the opposite endpoint");
  assert.equal(detail.has("b"), true, "a different selected archive keeps its cache");

  const exclude = ctx.calls.find(([path]) => path === "/api/kb/links/exclude");
  assert.ok(exclude, "unlink request was sent");
  assert.equal(exclude[1].body.from_id, "a");
  assert.equal(exclude[1].body.to_id, "c");
  assert.equal(exclude[1].body.relation, "related");
  const reallow = ctx.calls.find(([path]) => path === "/api/kb/links/reallow");
  assert.ok(reallow, "reallow request was sent");
  assert.equal(reallow[1].body.from_id, "a");
  assert.equal(reallow[1].body.to_id, "d");
  assert.equal(reallow[1].body.relation, "related");
  assert.match(panelA, /data-kb-unlink="c" data-kb-from="a"/);
  assert.match(panelA, /data-kb-reallow="d" data-kb-from="a"/);
  assert.equal(ctx.calls.filter(([path]) => path === "/api/kb/entries/b").length, 1,
    "acting on A does not refresh the newly selected B");
});

test("loading the next archive disables old entry actions but leaves back navigation enabled", async () => {
  const ctx = kbArchiveSwitchHarness();
  await ctx.renderA();
  const col = ctx.hosts.get("kb-detail-col");
  const oldMore = { disabled: false, dataset: { kbMore: "" } };
  const oldBack = { disabled: false, dataset: { kbBack: "" } };
  const oldTimeline = { disabled: false, dataset: { kbTlToggle: "" } };
  const oldPeople = { disabled: false, dataset: { kbPeopleToggle: "" } };
  col.querySelectorAll = (selector) => {
    const attrs = [...selector.matchAll(/data-([a-z-]+)/g)]
      .map((match) => match[1].replace(/-([a-z])/g, (_, ch) => ch.toUpperCase()));
    return [oldMore, oldBack, oldTimeline, oldPeople].filter((el) => attrs.some((attr) => Object.hasOwn(el.dataset, attr)));
  };
  const renderingB = ctx.renderB();
  try {
    assert.equal(oldMore.disabled, true);
    assert.equal(oldTimeline.disabled, true);
    assert.equal(oldPeople.disabled, true);
    assert.equal(oldBack.disabled, false);
  } finally {
    await renderingB;
  }
  assert.match(col.innerHTML, /kb-d-title">B</);
});

test("a first failed detail load keeps a working back-to-list control", async () => {
  const ctx = kbArchiveSwitchHarness();
  ctx.routes["/api/kb/entries/b"] = () => { throw new Error("offline"); };
  ctx.shared.kbState.mobileDetail = true;
  await ctx.shared.renderKBDetail("b");
  const html = ctx.hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /data-kb-back/);
  assert.match(html, /offline/);

  const back = { dataset: { kbBack: "" }, closest: (selector) => selector === "button" ? back : null };
  await ctx.click(back);
  assert.equal(ctx.shared.kbState.mobileDetail, false);
});

test("moving to trash posts the new soft-delete route and restore reverses it", async () => {
  const { shared, calls } = harness();
  await shared.kbAPI.moveToTrash("proj-1");
  assert.ok(calls.some(([p, o]) => p === "/api/kb/trash" && o.body.object_id === "proj-1"));
  await shared.kbAPI.restore("proj-1");
  assert.ok(calls.some(([p, o]) => p === "/api/kb/trash/restore" && o.body.object_id === "proj-1"));
});

test("the map layout keeps orphan nodes as roots and honors collapsing", () => {
  const { shared } = harness();
  const nodes = [
    { id: "a", kind: "project", title: "A", parent_id: "" },
    { id: "b", kind: "project", title: "B", parent_id: "gone" },
    { id: "c", kind: "project", title: "C", parent_id: "a" },
    { id: "t1", kind: "topic", title: "T", parent_id: "" },
  ];
  const adjacency = { a: ["c"] };
  const treeMode = shared.kbComputeLayout(nodes, adjacency, new Set(), "tree");
  assert.ok(treeMode.roots.includes("a"));
  assert.ok(treeMode.roots.includes("b"), "a node whose parent is absent stays a root");
  assert.ok(!treeMode.roots.includes("c"));
  assert.ok(treeMode.edges.some((e) => e.from === "a" && e.to === "c"));
  // A collapsed parent keeps the root's hub edge but drops its child edges.
  const collapsed = shared.kbComputeLayout(nodes, adjacency, new Set(["a"]), "tree");
  assert.equal(collapsed.edges.filter((e) => !e.hub).length, 0);
  assert.ok(collapsed.edges.some((e) => e.hub && e.to === "a"));
  // Topic mode filters projects out.
  const topics = shared.kbComputeLayout(nodes, adjacency, new Set(), "topics");
  assert.deepEqual(topics.roots, ["t1"]);
});

test("promotion posts kind and title and returns the derived entry", async () => {
  const { shared, calls } = harness();
  shared.api = async (path, opts) => {
    calls.push([path, opts]);
    return { ok: true, entry: { object_id: "derived-1", kind: "topic" } };
  };
  const data = await shared.kbAPI.promote("doc-1", "topic", "New topic");
  assert.equal(data.entry.object_id, "derived-1");
  assert.equal(calls[0][1].body.object_id, "doc-1");
  assert.equal(calls[0][1].body.kind, "topic");
  assert.equal(calls[0][1].body.title, "New topic");
});

test("collapsing a parent keeps its children in the per-mode id set so the toggle can return", () => {
  const { shared } = harness();
  const nodes = [
    { id: "a", kind: "project", title: "A", parent_id: "" },
    { id: "c", kind: "project", title: "C", parent_id: "a" },
    { id: "d", kind: "project", title: "D", parent_id: "c" },
  ];
  const adjacency = { a: ["c"], c: ["d"] };
  const layout = shared.kbComputeLayout(nodes, adjacency, new Set(["a"]), "tree");
  assert.equal(layout.nodes.size, 1, "the collapsed subtree leaves the placed set");
  assert.ok(layout.ids.has("c"), "the direct child stays in the un-collapsed per-mode id set");
  const toggleKids = (adjacency.a || []).filter((c) => layout.ids.has(c)).length;
  assert.equal(toggleKids, 1, "the +N toggle still has a child to render after collapsing");
});

test("refreshing entries and patching the list removes trashed rows", async () => {
  const { shared, hosts, routes } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  routes["/api/kb/entries/proj-1"] = () => ({ entry: sampleEntries[0], provenance: [], links: [] });
  routes["/api/kb/entries/proj-1/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  assert.match(hosts.get("kb-list-scroll").innerHTML, /data-kb-open="proj-1"/);
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries.slice(1) });
  shared.kbState.entriesLoaded = false;
  await shared.refreshKBEntries();
  shared.patchKBListBody();
  assert.doesNotMatch(hosts.get("kb-list-scroll").innerHTML, /data-kb-open="proj-1"/);
});

test("an explicit map jump keeps the chosen id and mobile drill-in even outside the entry pool", async () => {
  const { shared, routes } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  routes["/api/kb/entries/ghost-1"] = () => ({ entry: { object_id: "ghost-1", kind: "topic", title: "Ghost" }, provenance: [], links: [] });
  routes["/api/kb/entries/ghost-1/summary"] = () => ({ summary: "" });
  shared.kbState.explicitSelect = "ghost-1";
  shared.kbState.selectedId = "ghost-1";
  shared.kbState.mobileDetail = true;
  await shared.renderKBLibrary();
  assert.equal(shared.kbState.selectedId, "ghost-1");
  assert.equal(shared.kbState.mobileDetail, true, "the phone drill-in survives the library redraw");
  assert.equal(shared.kbState.explicitSelect, "", "the marker is consumed after one render");
});

test("detail sources map ext channel ids to readable names without leaking protocol strings", async () => {
  const { shared, hosts, routes } = harness();
  const raw = { object_id: "doc-1", kind: "doc", title: "Spec", status: "active", private: true, updated_at: 1 };
  routes["/api/kb/entries"] = () => ({ entries: [raw] });
  routes["/api/kb/entries/doc-1"] = () => ({ entry: raw, provenance: [{ source: "ext:larkx", ref: "conv-1", locator: "" }], links: [] });
  routes["/api/kb/entries/doc-1/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("doc-1");
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /Lark/);
  assert.doesNotMatch(html, /ext:larkx/);
});

test("detail sources draw each original message with its conversation avatar and link", async () => {
  const { shared, hosts, routes } = harness();
  const raw = { object_id: "chat-9", kind: "chat", title: "Release group", status: "active", private: true, updated_at: 1 };
  const conv = { id: "larkx:g1", ext: "larkx", chat: "g1", kind: "group", name: "Release group" };
  routes["/api/kb/entries"] = () => ({ entries: [raw] });
  routes["/api/kb/entries/chat-9"] = () => ({ entry: raw, links: [], provenance: [
    { source: "ext:larkx", ref: "larkx:g1", locator: "m1", at: "2026-12-11T10:00:00Z", conv: { ...conv },
      msg: { id: "m1", at: "2026-12-11T10:00:00Z", sender_name: "Lin", text: "cut the branch\n- step one", view: { kind: "post" } } },
    { source: "ext:larkx", ref: "larkx:g1", locator: "m2", at: "2026-12-11T10:05:00Z", conv: { ...conv },
      msg: { id: "m2", at: "2026-12-11T10:05:00Z", mine: true, text: "ack" } },
  ] });
  routes["/api/kb/entries/chat-9/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("chat-9");
  const html = hosts.get("kb-detail-col").innerHTML;
  const rows = html.match(/<a class="kb-src-row" href="#\/inbox\/larkx\/g1">/g) || [];
  assert.equal(rows.length, 1, "multiple messages from one conversation fold into one conversation header");
  assert.match(html, /2 messages/);
  assert.match(html, /<span class="inbox-ava" data-ext="larkx" data-kind="group" title="Lark"><\/span>/);
  assert.match(html, /<details class="kb-src-more">[\s\S]*<li data-ext="larkx" data-mine="false">post<\/li>/, "the grouped details reuse the rich message renderer");
  assert.match(html, /short\(2026-12-11T10:05:00Z\)/);
  assert.doesNotMatch(html, /data-ico="link"/, "the generic link icon is gone");
  // The excerpt is drawn by the inbox thread renderer, one conversation run.
  assert.match(html, /<ul class="conv-msgs kb-material-msgs"><li data-ext="larkx" data-mine="false">post<\/li><li data-ext="larkx" data-mine="true">plain\(ack\)<\/li><\/ul>/);
  assert.match(html, /<details class="kb-material" data-loaded="true">/, "no plain-text fetch replaces the bubbles");
});

test("a source without a stored conversation keeps its channel and stays unlinked", async () => {
  const { shared, hosts, routes } = harness();
  const raw = { object_id: "chat-8", kind: "chat", title: "Old chat", status: "active", private: true, updated_at: 1 };
  routes["/api/kb/entries"] = () => ({ entries: [raw] });
  routes["/api/kb/entries/chat-8"] = () => ({ entry: raw, links: [], provenance: [
    { source: "ext:wechat", ref: "wechat:x", locator: "m1", at: "2026-12-11T10:00:00Z",
      msg: { id: "m1", at: "2026-12-11T10:00:00Z", sender_name: "Zhou", text: "hello" } },
  ] });
  routes["/api/kb/entries/chat-8/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("chat-8");
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /<div class="kb-src-row">/);
  assert.doesNotMatch(html, /href="#\/inbox/);
  assert.match(html, /data-ext="wechat"/);
  assert.match(html, /Zhou：hello/);
  assert.doesNotMatch(html, /wechat:x/, "the protocol ref never reaches the page");
});

test("search hits map bare protocol titles and meta to readable labels", () => {
  const { shared } = harness();
  const h = shared.kbHelpers;
  // Legacy shape: the indexed title is still the protocol ref and meta is
  // the raw "source · ref" string.
  const legacy = h.searchHitDisplay({
    id: "ext-larkx-mock-conv", kind: "chat", title: "mock-conv",
    source: "ext:larkx · mock-conv", snippet: "x", updated_at: 1,
  });
  assert.doesNotMatch(legacy.title, /mock-conv/);
  assert.match(legacy.title, /Lark/);
  assert.match(legacy.title, /Chats|聊天/);
  assert.equal(legacy.source, "Lark", "the source line keeps only the channel");
  assert.doesNotMatch(legacy.source, /ext:|mock-conv/);

  // Fresh shape: ChatName healed the title, but the indexed meta still carries
  // the protocol pair — the title passes through and the ref is dropped.
  const fresh = h.searchHitDisplay({
    id: "ext-larkx-mock-conv", kind: "chat", title: "前端平台周会",
    source: "ext:larkx · mock-conv", snippet: "x", updated_at: 1,
  });
  assert.equal(fresh.title, "前端平台周会");
  assert.equal(fresh.source, "Lark");
  assert.doesNotMatch(fresh.source, /mock-conv/);

  // Derived archives have no channel meta and keep their title/kind fallback.
  const derived = h.searchHitDisplay({ id: "t1", kind: "topic", title: "T", source: "", snippet: "" });
  assert.equal(derived.title, "T");
  assert.equal(derived.source, h.kindLabel("topic"));
});

test("selecting an existing archive after an engine revision keeps the displayed list", async () => {
  const { shared, routes, hosts } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  await shared.renderKBLibrary();
  const list = hosts.get("kb-list-scroll");
  assert.match(list.innerHTML, /data-kb-open="proj-1"/);
  shared.kbState.entriesLoaded = false;
  shared.patchKBListBody();
  assert.match(list.innerHTML, /data-kb-open="proj-1"/);
});

test("refreshEntries keeps a filter-outside selection only when preservation is requested", async () => {
  const { shared, routes } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  shared.kbState.selectedId = "ghost-outside-pool";
  await shared.refreshKBEntries({ preserveSelection: true });
  assert.equal(shared.kbState.selectedId, "ghost-outside-pool", "a mutation refresh must not rebind the open archive");
  shared.kbState.selectedId = "ghost-outside-pool";
  await shared.refreshKBEntries();
  assert.equal(shared.kbState.selectedId, sampleEntries[0].object_id, "a normal refresh still settles on a valid neighbor");
});

test("a post-mutation refresh re-runs the active search instead of keeping stale rows", async () => {
  const { shared, routes, calls } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  routes["/api/kb/search?q=atlas"] = () => ({ results: [{ id: "proj-1", kind: "project", title: "Atlas" }] });
  await shared.renderKBLibrary();
  shared.kbState.query = "atlas";
  const before = calls.filter(([p]) => String(p).startsWith("/api/kb/search")).length;
  await shared.refreshKBListAfterMutation();
  const after = calls.filter(([p]) => String(p).startsWith("/api/kb/search")).length;
  assert.ok(after > before, "the active search is re-issued after a list mutation");
  shared.kbState.query = "";
  const patched = calls.length;
  await shared.refreshKBListAfterMutation();
  assert.equal(calls.length, patched, "without a query the list only repaints, no search request");
});

test("the library delegates settings navigation to the knowledge base extension route", () => {
  const { shared } = harness();
  assert.equal(shared.kbGoSettings, undefined, "the unused shared export is removed");
  const src = readWeb("app-kb-library.js");
  assert.match(src, /function goSettings\(\)/);
  assert.match(src, /shared\.openKBSettings\(\)/);
  assert.doesNotMatch(src, /get kbGoSettings/);
});

test("raw entries with a bare protocol title render a readable label", () => {
  const { shared } = harness();
  const h = shared.kbHelpers;
  const bare = { object_id: "ext-larkx-mock-conv", kind: "chat", title: "mock-conv", path: "chats/ext-larkx/mock-conv/messages.md" };
  assert.equal(h.entryDisplayTitle(bare), h.kindLabel("chat"), "fallback is the kind label without provenance");
  const withSource = h.entryDisplayTitle(bare, [{ source: "ext:larkx", ref: "mock-conv" }]);
  assert.match(withSource, /Lark/);
  assert.doesNotMatch(withSource, /mock-conv/, "the protocol ref never reaches the title");
  const healed = { ...bare, title: "Weekly sync" };
  assert.equal(h.entryDisplayTitle(healed, [{ source: "ext:larkx", ref: "mock-conv" }]), "Weekly sync", "a real conversation name passes through");
  const derived = { object_id: "t1", kind: "topic", title: "T", path: "topics/t1/profile.md" };
  assert.equal(h.entryDisplayTitle(derived), "T", "derived archives are never rewritten");
});

test("ask Duomu routes to the main chat and prefills the archive summary", async () => {
  const { shared } = harness();
  const appended = [];
  let routed = false;
  let hashed = "";
  const toasts = [];
  shared.route = () => { routed = true; };
  shared.loadTargetDefault = async () => {};
  shared.replaceHash = (hash) => { hashed = hash; };
  shared.toast = (msg) => toasts.push(msg);
  shared.mainChatTarget = () => ({
    node: "",
    form: { _appendShare: async (text) => { appended.push(text); return { undo: async () => true }; } },
  });
  shared.kbState.detail.set("proj-1", { entry: sampleEntries[0], summary: "archive body", provenance: [], links: [] });
  shared.kbState.selectedId = "proj-1";
  await shared.kbAskDuomu(shared.kbState.detail.get("proj-1"));
  assert.equal(hashed, "#/duomu");
  assert.ok(routed);
  assert.match(appended[0], /Atlas/);
  assert.match(appended[0], /archive body/);
  assert.match(toasts[0], /Atlas/);
});

test("the library header shows the settings entry before the trash", async () => {
  const { shared, hosts, routes } = harness();
  routes["/api/kb/entries"] = () => ({ entries: sampleEntries });
  await shared.renderKBLibrary();
  const html = [...hosts.values()].map((el) => el.innerHTML).join("");
  const map = html.indexOf('id="kb-open-map"'), rules = html.indexOf('id="kb-open-rules"'), trash = html.indexOf('id="kb-open-trash"');
  assert.ok(map >= 0 && map < rules && rules < trash, `order map=${map} rules=${rules} trash=${trash}`);
});

test("a workbench snapshot source shows its module and links to it, a removed module stays readable", async () => {
  const { shared, hosts, routes } = harness();
  const raw = { object_id: "doc-7", kind: "doc", title: "Reading list", status: "active", private: true, updated_at: 1 };
  routes["/api/kb/entries"] = () => ({ entries: [raw] });
  routes["/api/kb/entries/doc-7"] = () => ({ entry: raw, links: [], provenance: [
    { source: "wb:books", ref: "books", locator: "snap-1", module: { id: "books", title: "Books", icon: "B", kind: "web" } },
    { source: "wb:gone", ref: "gone", locator: "snap-2" },
  ] });
  routes["/api/kb/entries/doc-7/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("doc-7");
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /<a class="kb-src-row" href="#\/wb\/books">\s*<span class="inbox-ava wb-ico wb-module-icon">\[B\]<\/span>/);
  assert.match(html, /kb-src-name">Books</);
  assert.match(html, /<div class="kb-src-row">[\s\S]*kb-src-name">Workbench</, "a module no longer configured keeps a readable, unlinked label");
  assert.doesNotMatch(html, /wb:gone|wb:books/, "workbench protocol ids never reach the page");
});

test("a line archived without its send time shows no time, and a promoted entry lists its raw lines", async () => {
  const { shared, hosts, routes } = harness();
  const topic = { object_id: "topic-5", kind: "topic", title: "Derived", status: "active", private: true, updated_at: 1 };
  const conv = { id: "larkx:g1", ext: "larkx", chat: "g1", kind: "group", name: "Release group" };
  routes["/api/kb/entries"] = () => ({ entries: [topic] });
  routes["/api/kb/entries/topic-5"] = () => ({ entry: topic, links: [], provenance: [
    { source: "ext:larkx", ref: "larkx:g1", locator: "m1", conv, msg: { id: "m1", at: "0001-01-01T00:00:00Z", sender_name: "Lin", text: "legacy line" } },
  ] });
  routes["/api/kb/entries/topic-5/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("topic-5");
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /<a class="kb-src-row" href="#\/inbox\/larkx\/g1">/);
  assert.match(html, /Lin：lark\(legacy line\)/);
  assert.doesNotMatch(html, /<time/, "no archive time is passed off as the send time");
  assert.match(html, /class="kb-src-group">[\s\S]*kb-src-more[\s\S]*kb-material-msgs[\s\S]*plain\(legacy line\)/, "derived entries draw the archived source as a message");
  assert.doesNotMatch(html, /<details class="kb-material"/, "derived entries have no raw excerpt of their own");
});

test("opening the excerpt reads back text-only Feishu lines once and redraws them", async () => {
  const { shared, hosts, routes, calls } = harness();
  const raw = { object_id: "chat-6", kind: "chat", title: "Group", status: "active", private: true, updated_at: 1 };
  const conv = { id: "larkx:g1", ext: "larkx", chat: "g1", kind: "group", name: "Release group" };
  const textOnly = { source: "ext:larkx", ref: "larkx:g1", locator: "m1", conv, recoverable: true, msg: { id: "m1", sender_name: "Lin", text: "flat" } };
  routes["/api/kb/entries"] = () => ({ entries: [raw] });
  routes["/api/kb/entries/chat-6"] = () => ({ entry: raw, links: [], provenance: [textOnly] });
  routes["/api/kb/entries/chat-6/summary"] = () => ({ summary: "" });
  // The first batch recovers nothing and hands back a cursor; the second
  // batch, resumed after it, recovers the line.
  routes["/api/kb/entries/chat-6/sources/recover"] = (path, opts) => opts.body.after === ""
    ? { recovered: 0, next: "larkx:g1\u0000m0", provenance: [textOnly] }
    : { recovered: 1, next: "", provenance: [
      { ...textOnly, recoverable: false, msg: { ...textOnly.msg, at: "2026-12-11T10:00:00Z", view: { kind: "post" } } },
    ] };
  const list = { outerHTML: "" }, card = { innerHTML: "" };
  let onToggle;
  const material = {
    open: true, dataset: { loaded: "true" },
    addEventListener(type, fn) { if (type === "toggle") onToggle = fn; },
    querySelector: (sel) => sel === ".kb-material-msgs" ? list : null,
  };
  const col = hosts.get("kb-detail-col") ?? shared.$("#kb-detail-col");
  col.querySelector = (sel) => sel === "details.kb-material" ? material : sel === "[data-kb-sources]" ? card : null;
  await shared.renderKBLibrary();
  await shared.renderKBDetail("chat-6");
  await onToggle();
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.deepEqual(calls.filter(([p]) => p === "/api/kb/entries/chat-6/sources/recover").map(([, o]) => o.body.after), ["", "larkx:g1\u0000m0"]);
  assert.match(list.outerHTML, /data-ext="larkx" data-mine="false">post</, "the recovered original replaces the flat text");
  assert.match(card.innerHTML, /short\(2026-12-11T10:00:00Z\)/, "the source row gains the real send time");
  await onToggle();
  assert.equal(calls.filter(([p]) => p === "/api/kb/entries/chat-6/sources/recover").length, 2, "read back only once");
});

test("library reuses inbox filter rail with real counts and paginates via load-more", async () => {
  const { shared, hosts, routes, calls } = harness();
  const page1 = [{ object_id: "p1", kind: "project", title: "Alpha", one_line: "Ship v2", project_status: "active", importance: "P0", tags: ["core"], status: "active", private: false, updated_at: 100 }];
  const page2 = [{ object_id: "p2", kind: "project", title: "Beta", status: "active", private: false, updated_at: 90 }];
  routes["/api/kb/entries"] = () => ({ entries: page1, total: 2, has_more: true, counts: { all: 12, project: 5, topic: 2, chat: 3, doc: 1, person: 1 } });
  routes["/api/kb/entries?offset=1"] = () => ({ entries: page2, total: 2, has_more: false, counts: { all: 12, project: 5, topic: 2, chat: 3, doc: 1, person: 1 } });
  routes["/api/kb/entries/p1"] = () => ({ entry: page1[0], meta: { one_line: "Ship v2", goal: "Cut latency", my_role: "Lead", project_status: "active", importance: "P0", tags: ["core"] }, provenance: [], links: [] });
  routes["/api/kb/entries/p1/summary"] = () => ({ summary: "## Goal\nCut latency\n\n## Risks\nNone" });
  routes["/api/kb/entries/p1/timeline"] = () => ({ entries: [{ log_id: 1, created_at: 100, source_name: "Sync chat", entry_text: "Landed phase 1" }] });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("p1");
  const shellHTML = hosts.get("auto-body").innerHTML;
  assert.match(shellHTML, /class="inbox-filter-rail kb-filter-rail"/);
  assert.match(shellHTML, /class="inbox-chip on" data-kb-kind="all" data-inbox-sub="all"/);
  assert.match(shellHTML, /class="inbox-nav-n">12</);
  const listHTML = hosts.get("kb-list-scroll").innerHTML;
  assert.match(listHTML, /kb-tile t-p0/);
  assert.match(listHTML, /kb-entry-sum">Ship v2</);
  assert.match(listHTML, /data-kb-load-more/);
  const detailHTML = hosts.get("kb-detail-col").innerHTML;
  assert.match(detailHTML, /kb-facts/);
  assert.match(detailHTML, /Cut latency/);
  assert.match(detailHTML, /kb-tl-row/);
  assert.match(detailHTML, /Landed phase 1/);
  assert.match(detailHTML, /kb-folded">Not mentioned: Risks</);
  await shared.refreshKBEntries({ append: true, preserveSelection: true });
  shared.patchKBListBody();
  assert.match(hosts.get("kb-list-scroll").innerHTML, /data-kb-open="p2"/);
  assert.ok(calls.some(([p]) => p === "/api/kb/entries?offset=1"));
});

test("detail renders typed links grouped by kind without topic fallback and structured topic points", async () => {
  const { shared, hosts, routes } = harness();
  const topic = { object_id: "t-1", kind: "topic", title: "Storage", status: "active", private: false, updated_at: 200 };
  const peopleLinks = Array.from({ length: 14 }, (_, i) => ({
    from: "t-1", to: `u-${i}`, target_id: `u-${i}`, direction: "out", relation: "member", state: "active",
    kind: "person", title: `Person ${i}`,
  }));
  routes["/api/kb/entries"] = () => ({ entries: [topic] });
  routes["/api/kb/entries/t-1"] = () => ({
    entry: topic, meta: { one_line: "WAL & backup practices" }, provenance: [],
    links: [
      { from: "t-1", to: "c-1", target_id: "c-1", direction: "out", relation: "derived_from", state: "active", kind: "chat", title: "Infra Chat", one_line: "Daily ops", source: "ext:larkx", chat_kind: "group" },
      ...peopleLinks,
    ],
    topic: {
      id: "t-1", name: "Storage", links: [{ kind: "chat", id: "c-1", name: "Infra Chat" }],
      points: [
        { id: "pt1", path: ["SQLite"], kind: "pitfall", text: "Never edit live WAL directly", why: "Risks corruption", when: "2026-12-16", sources: [{ kind: "chat", id: "c-1" }] },
      ],
    },
  });
  routes["/api/kb/entries/t-1/summary"] = () => ({ summary: "" });
  await shared.renderKBLibrary();
  await shared.renderKBDetail("t-1");
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /kb-pts/);
  assert.match(html, /kb-badge p1">Pitfall</);
  assert.match(html, /Never edit live WAL directly/);
  assert.match(html, /Related chats/);
  assert.match(html, /Infra Chat/);
  assert.match(html, /Related people/);
  assert.match(html, /View all 14 people/, "large people group folds at 12");
});

test("project detail retries transient summary and timeline errors and caches 404 as empty", async () => {
  for (const resource of ["summary", "timeline"]) {
    const { shared, hosts, routes, click } = harness();
    const id = "proj-1";
    const base = "/api/kb/entries/" + id;
    shared.kbState.selectedId = id;
    routes[base] = () => ({ entry: sampleEntries[0], provenance: [], links: [] });
    let attempts = 0;
    routes[base + "/" + resource] = () => {
      attempts++;
      if (attempts === 1) {
        const err = new Error("temporarily unavailable");
        if (resource === "summary") err.status = 503;
        throw err;
      }
      if (resource === "summary") return { summary: "Recovered summary" };
      throw Object.assign(new Error("not found"), { status: 404 });
    };
    await shared.renderKBDetail(id, "");
    const col = hosts.get("kb-detail-col");
    assert.match(col.innerHTML, /temporarily unavailable/);
    assert.match(col.innerHTML, /data-kb-detail-retry/);
    assert.equal(shared.kbState.detail.has(id), false);

    await click({ closest: () => ({ dataset: { kbDetailRetry: "" } }) });
    assert.equal(shared.kbState.detail.has(id), true);
    assert.doesNotMatch(col.innerHTML, /temporarily unavailable|data-kb-detail-retry/);
    assert.match(col.innerHTML, /Atlas/);
    if (resource === "summary") assert.equal(shared.kbState.detail.get(id).summary, "Recovered summary");
    else assert.equal(shared.kbState.detail.get(id).timeline.length, 0);
    await shared.renderKBDetail(id, "");
    assert.equal(attempts, 2);
  }
});

test("document cards use the resolved message proof even with URL-only provenance", async () => {
  const { shared, hosts, routes } = harness();
  const url = "https://team.feishu.cn/docx/release";
  const entry = { object_id: "doc-from-chat", kind: "doc", title: "Review notes" };
  const evidence = { source: "ext:larkx", ref: "larkx:chat", locator: "url:0123456789012345" };
  routes["/api/kb/entries/doc-from-chat"] = () => ({
    entry, item: { canonical_url: url }, provenance: [evidence],
    document_source: { conv: "larkx:chat", message_id: "m1", reader_links: { [url]: "proof" } },
  });
  await shared.renderKBDetail(entry.object_id);
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /class="kb-document-card" data-conv-id="larkx:chat" data-msg-id="m1" data-kb-reader-links=/);
  assert.match(html, /data-tone="docx"/);
  assert.doesNotMatch(html, /data-msg-id="url:/);
});

test("a partial project keeps timeline and people controls working during a detail outage", async () => {
  const { shared, hosts, routes, click } = harness();
  const entry = { object_id: "partial-project", kind: "project", title: "Partial project" };
  const path = "/api/kb/entries/partial-project";
  const links = Array.from({ length: 13 }, (_, i) => ({ to: `person-${i}`, kind: "person", title: `Person ${i + 1}` }));
  const timeline = Array.from({ length: 5 }, (_, i) => ({ entry_text: `Milestone ${i + 1}` }));
  let requests = 0;
  routes[path] = () => {
    requests++;
    if (requests === 2) throw new Error("detail unavailable");
    return { entry, links, partial: requests === 1 };
  };
  routes[path + "/timeline"] = () => ({ entries: timeline });
  shared.kbState.selectedId = entry.object_id;
  const html = () => hosts.get("kb-detail-col").innerHTML;
  const toggle = async (key) => {
    const button = { dataset: { [key]: "" }, closest: (sel) => sel === "button" ? button : null };
    await click(button);
  };

  await shared.renderKBDetail(entry.object_id);
  assert.match(html(), /data-kb-tl-toggle/);
  assert.match(html(), /data-kb-people-toggle/);
  assert.doesNotMatch(html(), /Milestone 5|Person 13/);
  await toggle("kbTlToggle");
  await toggle("kbPeopleToggle");
  assert.match(html(), /Milestone 5/);
  assert.match(html(), /Person 13/);
  assert.equal(requests, 1, "local controls keep working without fetching details");

  await shared.renderKBDetail(entry.object_id);
  assert.match(html(), /detail unavailable/);
  await shared.renderKBDetail(entry.object_id);
  assert.match(html(), /Milestone 5/);
  assert.match(html(), /Person 13/);
  await shared.renderKBDetail(entry.object_id);
  assert.equal(requests, 3, "only the complete response satisfies subsequent opens");
});

test("a partial document keeps promote, ask, and more actions wired to the displayed archive", async () => {
  const { shared, hosts, routes, document, click } = harness();
  const entry = { object_id: "partial-document", kind: "doc", title: "Document notes" };
  const path = "/api/kb/entries/partial-document";
  routes[path] = () => ({ entry, partial: true });
  routes[path + "/summary"] = () => ({ summary: "The archive summary." });
  shared.kbState.selectedId = entry.object_id;
  const prompts = [];
  shared.mainChatTarget = () => ({
    form: { _appendShare: async (text) => prompts.push(text) },
  });
  let promotion;
  shared.kbHelpers.openSheet = (id, html) => {
    promotion = { id, html };
    return { querySelectorAll: () => [], querySelector: () => ({ addEventListener() {} }) };
  };
  const menu = {
    style: {},
    addEventListener() {},
    querySelector: () => ({ addEventListener() {} }),
  };
  document.createElement = () => menu;
  const press = async (dataset) => {
    const button = {
      dataset,
      closest: (sel) => sel === "button" ? button : null,
      getBoundingClientRect: () => ({ bottom: 50, left: 80 }),
    };
    await click(button);
  };

  await shared.renderKBDetail(entry.object_id);
  assert.match(hosts.get("kb-detail-col").innerHTML, /data-kb-promote="partial-document"/);
  await press({ kbPromote: entry.object_id });
  assert.equal(promotion?.id, "kb-promote-dialog");
  assert.match(promotion.html, /Document notes/);
  await press({ kbMore: "" });
  assert.equal(document.body._last, menu);
  assert.match(menu.innerHTML, /data-kb-menu-map/);
  assert.match(menu.innerHTML, /data-kb-menu-delete/);
  await press({ kbAsk: "" });
  assert.match(prompts[0], /Document notes/);
  assert.match(prompts[0], /The archive summary/);
});

test("reopening a partial document fetches the reader proof and caches the complete detail", async () => {
  const { shared, hosts, routes } = harness();
  const url = "https://team.feishu.cn/docx/release";
  const entry = { object_id: "doc-recovery", kind: "doc", title: "Review notes" };
  let requests = 0;
  routes["/api/kb/entries/doc-recovery"] = () => {
    const detail = { entry, item: { canonical_url: url } };
    if (++requests === 1) return { ...detail, partial: true };
    return { ...detail, document_source: { conv: "larkx:chat", message_id: "m1", reader_links: { [url]: "proof" } } };
  };
  const html = () => hosts.get("kb-detail-col").innerHTML;
  await shared.renderKBDetail(entry.object_id);
  assert.match(html(), /Review notes/);
  assert.doesNotMatch(html(), /data-kb-reader-links=/);
  await shared.renderKBDetail(entry.object_id);
  assert.match(html(), /data-msg-id="m1" data-kb-reader-links=/);
  await shared.renderKBDetail(entry.object_id);
  assert.equal(requests, 2);
});

test("Base items use the Bitable icon and keep the document card as an external link", async () => {
  const { shared, hosts, routes } = harness();
  const url = "https://team.feishu.cn/base/checklist";
  const entry = { object_id: "doc-base", kind: "doc", title: "Checklist", item_url: url };
  routes["/api/kb/entries/doc-base"] = () => ({ entry, item: { canonical_url: url } });
  await shared.renderKBDetail(entry.object_id);
  const html = hosts.get("kb-detail-col").innerHTML;
  assert.match(html, /class="kb-document-card"><a class="im-link-card" data-tone="bitable"/);
  assert.match(html, /data-ext="larkx" data-kind="doc" data-doc-type="bitable"/);
  assert.doesNotMatch(html, /data-kb-reader-links=/);
});

test("citation pills wrap source names for ellipsis truncation and size avatars without clipping", async () => {
  const { shared, hosts, routes } = harness();
  const project = { object_id: "proj-cite", kind: "project", title: "Cite project" };
  routes["/api/kb/entries/proj-cite"] = () => ({ entry: project, provenance: [], links: [] });
  routes["/api/kb/entries/proj-cite/timeline"] = () => ({
    entries: [
      { created_at: 1700000000, entry_text: "Shipped", source_id: "chat-1", source_kind: "chat", source_name: "Very Long Group Name That Should Truncate Cleanly", source_ext: "larkx", portrait: { chat_kind: "group" } },
      { created_at: 1700000100, entry_text: "Noted", source_name: "Unlinked Long Source Name" },
    ],
  });
  await shared.renderKBDetail("proj-cite");
  const projHTML = hosts.get("kb-detail-col").innerHTML;
  assert.match(projHTML, /<button type="button" class="kb-cite" data-kb-open-link="chat-1">[\s\S]*?<span class="kb-cite-name">Very Long Group Name That Should Truncate Cleanly<\/span><\/button>/);
  assert.match(projHTML, /<span class="kb-cite"><span class="kb-cite-name">Unlinked Long Source Name<\/span><\/span>/);

  const topic = { object_id: "topic-cite", kind: "topic", title: "Cite topic" };
  routes["/api/kb/entries/topic-cite"] = () => ({
    entry: topic,
    topic: {
      id: "topic-cite",
      links: [{ id: "chat-1", kind: "chat", name: "Long Topic Source Name", portrait: { chat_kind: "group" } }],
      points: [{ id: "p1", path: [], kind: "fact", text: "Key fact", sources: [{ id: "chat-1", kind: "chat" }] }],
    },
  });
  await shared.renderKBDetail("topic-cite");
  const topicHTML = hosts.get("kb-detail-col").innerHTML;
  assert.match(topicHTML, /<button type="button" class="kb-cite" data-kb-open-link="chat-1">[\s\S]*?<span class="kb-cite-name">Long Topic Source Name<\/span><\/button>/);

  const css = readWeb("app-kb.css");
  assert.match(css, /\.kb-cite-name\s*\{[^}]*min-width:\s*0;[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;/);
  assert.match(css, /\.kb-cite\s+\.kb-ava-wrap\.sm\s+\.inbox-ava\s*\{[^}]*width:\s*18px;[^}]*height:\s*18px;/);
  assert.match(css, /\.kb-cite\s+\.kb-ava-wrap\.sm\s+\.inbox-ava\s*>\s*\.src-logo\s*\{\s*display:\s*none;\s*\}/);
});
