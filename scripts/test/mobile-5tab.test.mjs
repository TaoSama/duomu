import { tabShellStub } from "./tab-shell-stub.mjs";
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
const i18nCoreSrc = readFileSync(new URL("../../web/i18n-core.js", import.meta.url), "utf8");
const autoViewsSrc = readFileSync(new URL("../../web/app-automation-views.js", import.meta.url), "utf8");
const browserHarnessSrc = readFileSync(new URL("./mobile-5tab-browser-harness.mjs", import.meta.url), "utf8");
const browserCoreSrc = readFileSync(new URL("./mobile-5tab-browser.test.mjs", import.meta.url), "utf8");
const browserRegSrc = readFileSync(new URL("./mobile-5tab-regressions-browser.test.mjs", import.meta.url), "utf8");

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
    assert.match(css, /@media \(max-width: 599\.98px\)/, `${name}: strictly scoped below 600px`);
    assert.ok(css.split("\n").length <= 500, `${name}: <= 500 lines`);
  }
  for (const [name, src] of [
    ["mobile-5tab-browser-harness.mjs", browserHarnessSrc],
    ["mobile-5tab-browser.test.mjs", browserCoreSrc],
    ["mobile-5tab-regressions-browser.test.mjs", browserRegSrc],
  ]) {
    assert.ok(src.split("\n").length <= 500, `${name}: <= 500 lines (got ${src.split("\n").length})`);
  }
  assert.match(mobile5TabCSS, /color:\s*var\(--on-attn\)/, "attn badge uses semantic --on-attn contrast token");
  assert.match(mobile5TabCSS, /color:\s*var\(--on-info\)/, "info badge uses semantic --on-info contrast token");
  assert.match(mobile5TabCSS, /#mob-badge-inbox\.is-info\s*\{[^}]*background:\s*var\(--fg-3\);[^}]*color:\s*var\(--bg\);/, "ordinary inbox nav badge uses neutral gray tokens without touching other badges");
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

test("timersVersionChanged refreshes More counts when on #/more and ensureMoreCounts refetches after cache invalidation", async () => {
  const moreBody = { innerHTML: "", _html: "", addEventListener() {} };
  const autoData = {};
  const autoInflight = { _ver: {} };
  let fetchCalls = 0;
  let nextTimers = { timers: [{ id: "t1", enabled: true, paused: false }, { id: "t2", enabled: true, paused: false }] };
  let failNext = false;
  let viewsExport = null;
  let autoViewsExport = null;

  const shared = {
    $: (sel) => (sel === "#more-body" ? moreBody : null),
    tx: (_k, fb) => fb,
    esc: (s) => String(s ?? ""),
    ico: () => "",
    taskAuthenticated: true,
    signOutVersion: 0,
    view: "more",
    state: { machines: [] },
    autoData,
    autoInflight,
    shownAutoTab: () => "inbox",
    tabShell: tabShellStub(),
    invalidateAuto(src) {
      autoInflight._ver[src] = (autoInflight._ver[src] || 0) + 1;
      delete autoData[src];
      delete autoInflight[src];
    },
    fetchAuto(src) {
      if (src === "ext") {
        autoData.ext = { extensions: [] };
        return Promise.resolve(autoData.ext);
      }
      if (autoInflight[src]) return autoInflight[src];
      fetchCalls++;
      const p = Promise.resolve().then(() => {
        if (failNext) {
          failNext = false;
          throw new Error("boom");
        }
        autoData.timers = nextTimers;
        return autoData.timers;
      }).finally(() => {
        if (autoInflight[src] === p) delete autoInflight[src];
      });
      autoInflight[src] = p;
      return p;
    },
    ensureMoreCounts: (...args) => viewsExport.ensureMoreCounts(...args),
  };

  const makeCtx = () => {
    const c = vm.createContext({
      duomuApp: { register(gen) { const it = gen(shared); return it.next().value; } },
      document: { addEventListener() {} },
      window: { addEventListener() {} },
      Intl, Date, Promise, Object, Array, Set, Map, Math, JSON, console,
    });
    c.globalThis = c;
    return c;
  };

  const ctx1 = makeCtx();
  ctx1.duomuApp = { register(gen) { const it = gen(shared); viewsExport = it.next().value; it.next(); } };
  vm.runInContext(mobile5TabViewsSrc, ctx1);

  const ctx2 = makeCtx();
  ctx2.duomuApp = { register(gen) { const it = gen(shared); autoViewsExport = it.next().value; it.next(); } };
  vm.runInContext(autoViewsSrc, ctx2);

  // 1. Initial load coalesces duplicate calls into 1 GET and renders count 2
  viewsExport.renderMoreView();
  viewsExport.ensureMoreCounts();
  assert.equal(fetchCalls, 1, "concurrent cold-start calls coalesce into 1 GET");
  await new Promise((r) => setTimeout(r, 0));
  assert.match(moreBody.innerHTML, />2</);

  // 2. Same-page timers-version invalidates cache and triggers immediate refetch -> count 1
  nextTimers = { timers: [{ id: "t1", enabled: true, paused: false }, { id: "t2", enabled: true, paused: true }] };
  autoViewsExport.timersVersionChanged();
  assert.equal(fetchCalls, 2, "timersVersionChanged on #/more immediately refetches");
  await new Promise((r) => setTimeout(r, 0));
  assert.match(moreBody.innerHTML, />1</);

  // 3. Off-page timers-version invalidates cache without fetching, then returning to #/more refetches
  shared.view = "collie";
  nextTimers = { timers: [] };
  autoViewsExport.timersVersionChanged();
  assert.equal(fetchCalls, 2, "timersVersionChanged off #/more does not eagerly fetch");
  shared.view = "more";
  viewsExport.renderMoreView({ retry: true });
  assert.equal(fetchCalls, 3, "re-entering #/more refetches invalidated timers cache");
  await new Promise((r) => setTimeout(r, 0));
  assert.doesNotMatch(moreBody.innerHTML, /mob-row-pill/);

  // 4. Transient error suppresses tight-loop retries on same version until retry:true or version bump
  shared.invalidateAuto("timers");
  failNext = true;
  viewsExport.ensureMoreCounts();
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fetchCalls, 4);
  viewsExport.renderMoreView();
  assert.equal(fetchCalls, 4, "failed version does not tight-loop retry on redraw");
  viewsExport.renderMoreView({ retry: true });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fetchCalls, 5, "explicit re-entry retries after transient error");
});

test("mobile inbox badge distinguishes mentions from ordinary unread conversations", () => {
  const source = mobile5TabSrc.slice(mobile5TabSrc.indexOf("  function inboxBadge("),
    mobile5TabSrc.indexOf("  function renderMobileChatBadge("));
  const shared = { autoData: {} };
  const badge = vm.runInNewContext(source + "\n inboxBadge", { shared });
  assert.deepEqual({ ...badge() }, { total: 0, mentioned: false });
  const convs = [{ unread: 3 }, { unread: 1, muted: true, at_me: true },
    { unread: 1, hidden: true, at_me: true }, { unread: 0, at_me: true }];
  shared.autoData.inbox = { convs };
  assert.deepEqual({ ...badge() }, { total: 1, mentioned: false });
  convs.push({ unread: 2, at_me: true });
  assert.deepEqual({ ...badge() }, { total: 2, mentioned: true });
  shared.inboxList = { present: () => ({ convs: convs.slice(0, 1) }) };
  assert.deepEqual({ ...badge() }, { total: 1, mentioned: false });
});

test("More Timers row counts only enabled non-paused timers, shares green pill class with Extensions, handles 0, and exposes zh/en aria-label", () => {
  const dict = {};
  const i18nSandbox = {
    DuomuI18n: { add(entries) { Object.assign(dict, entries); } },
  };
  i18nSandbox.globalThis = i18nSandbox;
  vm.runInNewContext(i18nCoreSrc, i18nSandbox);
  assert.deepEqual(Array.from(dict["mob.moreTimersActiveAria"]), ["定时，{n} 个已开启", "Timers, {n} enabled"]);

  let lang = "zh";
  const tx = (key, fb, vars) => {
    const pair = dict[key];
    const tpl = pair ? pair[lang === "en" ? 1 : 0] : fb;
    return vars ? String(tpl).replace(/\{(\w+)\}/g, (_, k) => String(vars[k] ?? "")) : tpl;
  };
  const moreBody = { innerHTML: "", _html: "", addEventListener() {} };
  const autoData = {
    timers: {
      timers: [
        { id: "t1", enabled: true, paused: false },
        { id: "t2", enabled: true, paused: false },
        { id: "t3", enabled: true, paused: true },
        { id: "t4", enabled: false, paused: false }, // executed one-shot / closed
      ],
    },
    ext: {
      extensions: [
        { setting: { enabled: true } },
        { setting: { enabled: false } },
      ],
    },
  };
  const shared = {
    $: (sel) => (sel === "#more-body" ? moreBody : null),
    tx,
    esc: (s) => String(s ?? ""),
    ico: () => "",
    taskAuthenticated: true,
    signOutVersion: 0,
    view: "more",
    state: { machines: [] },
    autoData,
    autoInflight: { _ver: {} },
    tabShell: tabShellStub(),
  };
  let viewsExport = null;
  const ctx = vm.createContext({
    duomuApp: { register(gen) { const it = gen(shared); viewsExport = it.next().value; it.next(); } },
    document: { addEventListener() {} },
    window: { addEventListener() {} },
    Intl, Date, Promise, Object, Array, Set, Map, Math, JSON, console,
  });
  ctx.globalThis = ctx;
  vm.runInContext(mobile5TabViewsSrc, ctx);

  // 1. Mixed timers (2 active + 1 paused + 1 closed): pill shows 2, shares exact class with Extensions, and sets zh aria-label.
  viewsExport.renderMoreView();
  const timersRowZh = moreBody.innerHTML.match(/<a[^>]*data-entry="timers"[\s\S]*?<\/a>/)?.[0] || "";
  const hooksRowZh = moreBody.innerHTML.match(/<a[^>]*data-entry="hooks"[\s\S]*?<\/a>/)?.[0] || "";
  const pillClass = (row) => row.match(/class="(mob-row-pill[^"]*)"/)?.[1] || "";
  assert.equal(pillClass(timersRowZh), "mob-row-pill is-ok");
  assert.equal(pillClass(timersRowZh), pillClass(hooksRowZh), "Timers pill reuses the exact same style class as Extensions pill");
  assert.match(timersRowZh, /<span class="mob-row-pill is-ok">2<\/span>/);
  assert.match(timersRowZh, /aria-label="定时，2 个已开启"/);
  assert.match(mobile5TabViewsCSS, /\.mob-more-body\s+\.mob-row-pill\.is-ok\b[\s\S]*?color:\s*var\(--ok\)/);

  // 2. English switch updates screen-reader name cleanly with zero Han characters.
  lang = "en";
  viewsExport.renderMoreView();
  const timersRowEn = moreBody.innerHTML.match(/<a[^>]*data-entry="timers"[\s\S]*?<\/a>/)?.[0] || "";
  assert.match(timersRowEn, /aria-label="Timers, 2 enabled"/);
  assert.doesNotMatch(timersRowEn, /[\u4e00-\u9fff]/);

  // 3. When 0 enabled timers (only paused & closed remain), pill and aria-label disappear, matching 0 enabled extensions.
  lang = "zh";
  autoData.timers.timers = [
    { id: "t3", enabled: true, paused: true },
    { id: "t4", enabled: false, paused: false },
  ];
  autoData.ext.extensions = [{ setting: { enabled: false } }];
  viewsExport.renderMoreView();
  const timersRowZero = moreBody.innerHTML.match(/<a[^>]*data-entry="timers"[\s\S]*?<\/a>/)?.[0] || "";
  const hooksRowZero = moreBody.innerHTML.match(/<a[^>]*data-entry="hooks"[\s\S]*?<\/a>/)?.[0] || "";
  assert.doesNotMatch(timersRowZero, /mob-row-pill/);
  assert.doesNotMatch(hooksRowZero, /mob-row-pill/);
  assert.doesNotMatch(timersRowZero, /aria-label=/);
});
