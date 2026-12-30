import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");
const esc = (s) => String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

function loadModule() {
  const modules = [];
  // A persistent #auto-body that retains the production delegated listeners, so
  // tests can drive real toggle events instead of reaching into private flags.
  // Listeners are keyed with their phase: a native <details> toggle has
  // bubbles=false, so descendant toggles only reach ancestor listeners that
  // were registered in the capture phase (see nativeEvent below).
  const autoBodyListeners = new Map();
  const listenerKey = (type, capture) => `${type}:${capture ? "capture" : "bubble"}`;
  const autoBody = {
    innerHTML: "", _memSig: "",
    addEventListener(type, fn, options) {
      const capture = options === true || (typeof options === "object" && options?.capture === true);
      autoBodyListeners.set(listenerKey(type, capture), fn);
    },
    // Fire an event as if it originated on a descendant details node. The DOM
    // delivers non-bubbling events to ancestor capture listeners only; bubble
    // listeners must not run.
    nativeEvent(type, event) { autoBodyListeners.get(listenerKey(type, true))?.(event); },
    // Synthetic event targeted at #auto-body itself: both phases run, as on a
    // real EventTarget listening to its own event.
    dispatch(type, event) {
      autoBodyListeners.get(listenerKey(type, true))?.(event);
      autoBodyListeners.get(listenerKey(type, false))?.(event);
    },
    querySelector() { return null; },
  };
  const shared = {
    ROUTER: "collie",
    KIND_LABEL: { claude: "claude" },
    STATUS_LABEL: { blocked: "等待", idle: "空闲", done: "已完成" },
    esc,
    md: (s) => s,
    ico: () => "",
    cardTitle: (_, t) => t,
    sepTime: () => "10:00",
    wechatThreadName: (s) => s,
    $: () => autoBody,
    _autoBody: autoBody,
    _autoBodyListeners: autoBodyListeners,
    $$: () => [],
    prefs: { notify: () => false },
    store: { get: (_, d) => d, set() {} },
    state: { agents: [], shells: [] },
    sup: { workers: [], entries: [], pending: [] },
    hist: [],
    workerHist: () => null,
    liveWorkerPane: () => null,
    workerStatus: (w) => w.status,
    workerLabel: (w) => w.name,
    shownAutoTab: () => "memory",
    autoData: {},
    apiCalls: [],
    api(path) { this.apiCalls.push(path); return Promise.resolve({}); },
    toast() {},
  };
  const sandbox = {
    console, Date, Set, Map, WeakMap, URLSearchParams,
    CSS: { escape: (s) => s },
    document: { hidden: false, hasFocus: () => true, addEventListener() {} },
    window: {},
    location: { origin: "http://127.0.0.1:7788", hash: "#/auto" },
    navigator: {},
    addEventListener() {},
    setInterval: () => 0,
    setTimeout, clearTimeout, requestAnimationFrame: (fn) => setTimeout(fn, 0),
    duomuApp: { register(gen) { modules.push(gen(shared)); } },
  };
  sandbox.globalThis = sandbox;
  vm.createContext(sandbox);
  vm.runInContext(readWeb("app-memory-events-timers.js"), sandbox);
  for (const m of modules) Object.defineProperties(shared, Object.getOwnPropertyDescriptors(m.next().value));
  for (const m of modules) m.next();
  return shared;
}

// Drive the production delegated toggle handler for a done-group details node
// through the same delivery path a native user toggle takes: the <details>
// toggle event does not bubble, so nativeEvent routes it to the ancestor
// capture listener only. A bubble-only production listener would therefore
// never run here, which is exactly the regression this guards. The closest
// stub is selector-aware: the done box matches only the mem-done selector,
// not the lazy-card one.
function toggleDone(shared, box) {
  const target = typeof box.closest === "function"
    ? box
    : { ...box, closest: (sel) => (String(sel).includes("mem-done") ? box : null) };
  shared._autoBody.nativeEvent("toggle", { target });
}

test("memory read errors stay visible alongside readable content", () => {
  const shared = loadModule();
  const html = shared.memHTML({
    dir: "/router",
    files: [{ name: "instructions.md", text: "# 长期指令\n保持简洁。", size: 20, mod: "2026-12-10T00:00:00Z" }],
    read_errors: [{ path: "notes", error: "无法读取 notes 目录，请重试" }],
  });
  assert.match(html, /<p class="ext-warn bad">无法读取 notes 目录，请重试<\/p>/);
  assert.match(html, /data-path="instructions\.md"/);
  assert.match(html, /保持简洁/);
});

test("summary-only memory files render slim lazy cards without bodies", () => {
  const shared = loadModule();
  const html = shared.memHTML({
    dir: "/router",
    done_count: 2,
    dreams: [
      { name: "2026-12-10-0200.md", text: "newest journal body", size: 10, mod: "2026-12-10T02:00:00Z" },
      { name: "2026-12-09-0200.md", title: "前夜做梦", preview: "更早的日记", summary_only: true, size: 8, mod: "2026-12-09T02:00:00Z" },
    ],
    files: [
      { name: "instructions.md", text: "# 长期指令\n保持简洁。", size: 20, mod: "2026-12-10T00:00:00Z" },
      { name: "notes/meeting.md", title: "会议笔记", preview: "第一条实质性内容", summary_only: true, size: 50, mod: "2026-12-09T08:00:00Z" },
    ],
  });

  const lazyCard = html.match(/<details[^>]*data-path="notes\/meeting\.md"[^>]*>[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(lazyCard, /data-lazy="1"/);
  assert.match(lazyCard, /mem-lazy/);
  assert.match(lazyCard, /第一条实质性内容/);
  assert.doesNotMatch(lazyCard, /mem-tools/, "lazy cards must not render edit tools before the body loads");
  assert.doesNotMatch(lazyCard, /<textarea/);

  // Up-front files keep their full-body card.
  const fullCard = html.match(/<details[^>]*data-path="instructions\.md"[^>]*>[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(fullCard, /保持简洁/);
  assert.match(fullCard, /mem-tools/);

  // Older summary-only dreams get a lazy card keyed by the dreams/ path.
  const lazyDream = html.match(/<details[^>]*data-path="dreams\/2026-12-09-0200\.md"[^>]*>[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(lazyDream, /data-lazy="1"/);
  assert.match(lazyDream, /更早的日记/);

  // The newest dream keeps its inline body.
  assert.match(html, /newest journal body/);

  // Done count renders a lazy section because no done files were sent.
  const doneBox = html.match(/<details[^>]*data-done-lazy="1"[\s\S]*?<\/details>/)?.[0] || "";
  assert.match(doneBox, /2/);
});

test("a memory file is named by its heading, with the file name kept for when it is open", () => {
  const mod = "2026-12-09T08:00:00Z";
  const html = loadModule().memHTML({ dir: "/router", files: [
    { name: "tasks/v1.4-release.md", title: "v1.4 发布", text: "# v1.4 发布\n目标：写发布说明", size: 20, mod },
    { name: "notes/meeting.md", title: "会议笔记", preview: "要点", summary_only: true, size: 50, mod },
    { name: "notes/plain.md", text: "没有标题\n```sh\n# restart hub\n```", size: 12, mod },
  ] });
  const names = Array.from(html.matchAll(/<span class="mem-name" title="([^"]*)">([^<]*)</g), (m) => m[2]);
  assert.deepEqual(names, ["v1.4 发布", "会议笔记", "notes/plain.md"]);
  assert.match(html, /<div class="mem-tools">[\s\S]*?<span class="mono" title="tasks\/v1.4-release.md">tasks\/v1\.4-release\.md<\/span>/);
});

test("the lazy loader wires the single-file and full-listing endpoints", () => {
  const shared = loadModule();
  const html = shared.memHTML({
    dir: "/router",
    done_count: 1,
    dreams: [],
    files: [{ name: "notes/meeting.md", title: "t", preview: "p", summary_only: true, size: 5, mod: "2026-12-09T08:00:00Z" }],
  });
  assert.match(html, /mem-lazy/);

  const src = readWeb("app-memory-events-timers.js");
  assert.match(src, /\/api\/super\/memory\?file=" \+ encodeURIComponent\(path\)/);
  assert.match(src, /\/api\/super\/memory\?full=1/);
  assert.match(src, /memInflight/, "loader must dedupe concurrent fetches");
  assert.match(src, /memFullTexts/, "fetched bodies must be cached across polling redraws");
  assert.match(src, /addEventListener\("toggle"/, "lazy expansion must listen to toggle events");
});

test("cached bodies are version-gated and invalidated on save/delete", () => {
  const shared = loadModule();
  const src = readWeb("app-memory-events-timers.js");
  // Cache entries carry a mod+size version and hydration checks it.
  assert.match(src, /memVersion/);
  assert.match(src, /cached\.version !== memVersion/);
  // Explicit invalidation API exists and is exported.
  assert.equal(typeof shared.invalidateMemText, "function");
  // Save/delete call sites invalidate the affected path.
  assert.match(readWeb("app-automation-settings.js"), /invalidateMemText\?\.\(path\)/);
  assert.match(readWeb("app-inbox-search-settings.js"), /invalidateMemText\?\.\(path\)/);
});

test("done files are deduplicated across listing and the lazy full load", () => {
  const shared = loadModule();
  // Same name present in both the summary listing and the done group.
  const html = shared.memHTML({
    dir: "/router",
    done_count: 1,
    dreams: [],
    files: [
      { name: "tasks/done/archived.md", text: "body", size: 10, mod: "2026-12-09T00:00:00Z" },
    ],
  });
  const matches = html.match(/data-path="tasks\/done\/archived\.md"/g) || [];
  assert.equal(matches.length, 1, "done card must render once even if both sources contain it");
  // Source-level dedupe logic is present.
  assert.match(readWeb("app-memory-events-timers.js"), /seenNames/);
});

test("the lazy done placeholder keeps the same data-path as the loaded group", () => {
  // A fresh module has the done latch unloaded, so the summary renders the
  // lazy placeholder. It must carry the same data-path the loaded group uses,
  // otherwise a poll-driven re-arm swaps the node and drawAuto's open-state
  // restore (keyed by data-path) collapses the group instead of reloading it.
  const shared = loadModule();
  const lazyHTML = shared.memHTML({ dir: "/router", done_count: 1, dreams: [], files: [] });
  const lazyBox = lazyHTML.match(/<details[^>]*data-done-lazy="1"[^>]*>/)?.[0] || "";
  assert.match(lazyBox, /class="mem-done"/);
  assert.match(lazyBox, /data-path="tasks\/done\/"/, "lazy placeholder carries the group data-path");

  // Source-level: both render branches hard-code the same group path.
  const src = readWeb("app-memory-events-timers.js");
  const groupPaths = src.match(/data-path="tasks\/done\/"/g) || [];
  assert.ok(groupPaths.length >= 2, "loaded and lazy done details share data-path tasks/done/");
});

test("done search hits route through the lazy full-load entry point", () => {
  const src = readWeb("app-memory-events-timers.js");
  // openMemHit must invoke ensureMemPath for tasks/done targets missing a card.
  assert.match(src, /if \(!target && path\.startsWith\("tasks\/done\/"\)\)/);
  assert.match(src, /await ensureMemPath\(path\)/);
  // The done loader is single-flight.
  assert.match(src, /memDoneInflight/);
});

test("the done group re-arms and reloads when the summary done signature changes", () => {
  const src = readWeb("app-memory-events-timers.js");
  // A signature (hub digest, or count for older hubs) and generation are tracked.
  assert.match(src, /let memDoneSig = null/);
  assert.match(src, /let memDoneGen = 0/);
  // The signature prefers the hub's name+size+mtime digest and falls back to
  // the done_count shape when the digest is absent.
  assert.match(src, /const doneSigOf = \(r\) => \{/);
  assert.match(src, /if \(r\.done_sig != null && r\.done_sig !== ""\) return r\.done_sig/);
  assert.match(src, /return r\.done_count == null \? "" : "count:" \+ r\.done_count/);
  // Re-arm compares the latest summary signature against the reconciled one
  // and resets the latch, generation and in-flight slot when they diverge.
  assert.match(src, /const rearmDoneIfChanged = \(r\) => \{/);
  assert.match(src, /const want = doneSigOf\(r\)/);
  assert.match(src, /if \(!want \|\| want === memDoneSig\) return false/);
  // The four-field reset is shared by re-arm, save/delete and full invalidation.
  assert.match(src, /function resetDoneLatch\(\) \{/);
  assert.match(src, /memDoneLoaded = false;\s*memDoneSig = null;\s*memDoneGen\+\+;\s*memDoneInflight = null;/);
  assert.match(src, /rearmDoneIfChanged[\s\S]*?resetDoneLatch\(\)/);
  // redrawMemBody keeps an expanded done group across the redraw: a re-armed
  // placeholder refetches, an already loaded group is reopened directly.
  assert.match(src, /const doneWasOpen = onMemoryTab && \(memDoneKeepOpen \|\| !!body\.querySelector\("details\.mem-done"\)\?\.open\)/);
  assert.match(src, /if \(!memDoneLoaded\) void ensureDoneFiles\(\);/);
  // A successful load records the same signature shape the summary poll uses.
  assert.match(src, /memDoneSig = doneSigOf\(full\);/);
  assert.doesNotMatch(src, /doneSigOf\(full\) \|\|/, "doneSigOf already falls back to the count shape");
});

test("a same-count swap visible only through done_sig re-arms the done group", async () => {
  const shared = loadModule();
  const fullCalls = [];
  // Both full=1 responses carry the same count (1) but a different digest,
  // mirroring one task being removed while another is archived.
  shared.api = (path) => {
    fullCalls.push(path);
    if (fullCalls.length === 1) {
      return Promise.resolve({
        done_count: 1, done_sig: "digest-a",
        files: [{ name: "tasks/done/old.md", text: "old body", mod: "2026-12-11T01:00:00Z", size: 8 }],
        dreams: [],
      });
    }
    return Promise.resolve({
      done_count: 1, done_sig: "digest-b",
      files: [{ name: "tasks/done/replacement.md", text: "new body", mod: "2026-12-11T03:00:00Z", size: 9 }],
      dreams: [],
    });
  };
  const box = { open: true, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);

  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };
  toggleDone(shared, box); // user expand: sets the intent and starts the first full=1
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1);

  // Same count, different digest: the swap must re-arm and trigger a refetch.
  const swapped = { dir: "/router", done_count: 1, done_sig: "digest-b", files: [], dreams: [] };
  assert.equal(shared.rearmDoneGroup(swapped), true, "same-count digest change re-arms the latch");
  shared.autoData.memory = swapped;
  await shared.reloadOpenDoneGroup(swapped);
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 2, "the swap refetches full=1");
  assert.match(shared.memHTML(shared.autoData.memory), /tasks\/done\/replacement\.md/);

  // An identical digest, count unchanged, must not re-arm or refetch.
  assert.equal(shared.rearmDoneGroup({ done_count: 1, done_sig: "digest-b" }), false);
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 2);
});

test("a late full=1 response cannot overwrite another auto tab the user opened", async () => {
  const shared = loadModule();
  let resolveFull;
  shared.api = (path) => {
    if (path.includes("full=1")) {
      return new Promise((resolve) => { resolveFull = resolve; });
    }
    return Promise.resolve({});
  };
  const timersMarkup = "<div>New Timer</div>";
  const box = { open: true, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);
  shared._autoBody.innerHTML = timersMarkup;

  // The memory tab starts a full=1 load for the expanded done group.
  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };
  toggleDone(shared, box);
  assert.equal(shared.shownAutoTab(), "memory");

  // The user switches to timers while the response is still in flight.
  shared.shownAutoTab = () => "timers";
  resolveFull({
    done_count: 2, done_sig: "digest-b",
    files: [
      { name: "tasks/done/old.md", text: "old", mod: "2026-12-11T01:00:00Z", size: 8 },
      { name: "tasks/done/new.md", text: "new", mod: "2026-12-11T02:00:00Z", size: 9 },
    ],
    dreams: [],
  });
  await new Promise((r) => setTimeout(r, 0));

  // The late response must not touch #auto-body while timers owns it.
  assert.equal(shared._autoBody.innerHTML, timersMarkup, "late memory response does not overwrite the timers tab");
  // The fresh data is still reconciled, so returning to memory renders it.
  assert.equal(shared.autoData.memory.done_sig, "digest-b");
  shared.shownAutoTab = () => "memory";
  assert.match(shared.memHTML(shared.autoData.memory), /tasks\/done\/new\.md/);
});

test("a stale in-flight done load is discarded by generation, and failures do not reject", () => {
  const src = readWeb("app-memory-events-timers.js");
  // Each load takes a generation; responses that lost the race bail out before
  // touching shared state or the done file list.
  assert.match(src, /const gen = \+\+memDoneGen/);
  assert.match(src, /if \(gen !== memDoneGen\) return; \/\/ superseded; a newer load owns the state/);
  assert.match(src, /if \(gen === memDoneGen\) memDoneInflight = null/);
  // The async loader no longer rethrows: fire-and-forget callers must not get
  // an unhandled rejection after the error has already been toasted.
  assert.doesNotMatch(src, /throw err;/);
});

test("cache pruning keeps dream and done bodies that live outside r.files", () => {
  const src = readWeb("app-memory-events-timers.js");
  // The live set fed to pruneMemTextCache must cover all three sources; a
  // listing built only from r.files would evict every dreams/* and done body
  // on each redraw, making expanded journals collapse back to lazy cards.
  assert.match(src, /\.\.\.\(r\.dreams \|\| \[\]\)\.map\(\(d\) => \(\{ name: memDreamKey\(d\.name\), mod: d\.mod, size: d\.size \}\)\)/);
  assert.match(src, /\.\.\.memDoneFiles/);
  // A missing listing entry (no mod) must reuse the cached body, not force a refetch.
  assert.match(src, /const wanted = versionInfo\?\.mod \? memVersion\(versionInfo\) : ""/);
});

test("production poll re-arms and refetches the done group when done_count changes", async () => {
  const shared = loadModule();
  const fullCalls = [];
  // First full=1 has one archived task; the later one (after external archive) has two.
  shared.api = (path) => {
    fullCalls.push(path);
    if (fullCalls.length === 1) {
      return Promise.resolve({
        done_count: 1,
        files: [{ name: "tasks/done/old.md", text: "old body", mod: "2026-12-11T01:00:00Z", size: 8 }],
        dreams: [],
      });
    }
    return Promise.resolve({
      done_count: 2,
      files: [
        { name: "tasks/done/old.md", text: "old body", mod: "2026-12-11T01:00:00Z", size: 8 },
        { name: "tasks/done/newly-archived.md", text: "new body", mod: "2026-12-11T02:00:00Z", size: 9 },
      ],
      dreams: [],
    });
  };
  const box = { open: true, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);

  // Initial summary and first load driven through the real expand entry
  // (latch starts unloaded + the user expands the group).
  shared.autoData.memory = { dir: "/router", done_count: 1, files: [], dreams: [] };
  toggleDone(shared, box);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1, "first expansion issues one full=1");
  assert.equal(shared.autoData.memory.done_count, 1);

  // A production 5s summary poll arrives with done_count 1 -> 2. The poll
  // entry calls rearm before render and reload after render (drawAuto wiring).
  const pollSummary = { dir: "/router", done_count: 2, files: [], dreams: [] };
  const rearmed = shared.rearmDoneGroup(pollSummary);
  assert.equal(rearmed, true, "changed done_count re-arms the latch");
  shared.autoData.memory = pollSummary;
  await shared.reloadOpenDoneGroup(pollSummary);

  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 2, "poll triggers a second full=1 through single-flight");
  assert.equal(shared.autoData.memory.done_count, 2, "new signature reconciled");

  // The rendered memory view now contains the externally archived file.
  const html = shared.memHTML(shared.autoData.memory);
  assert.match(html, /tasks\/done\/newly-archived\.md/, "newly archived task is rendered after poll refresh");
  assert.match(html, /tasks\/done\/old\.md/, "previously loaded task is retained");

  // An identical summary must not re-arm or refetch.
  assert.equal(shared.rearmDoneGroup({ done_count: 2 }), false, "unchanged count does not re-arm");
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 2, "no extra full=1 for an unchanged summary");
});

test("drawAuto wires the done re-arm/reload hooks into the real poll render path", () => {
  const views = readWeb("app-automation-views.js");
  // The production memory branch must invoke both hooks around memHTML.
  assert.match(views, /shared\.rearmDoneGroup\)\?\.\(r\)/);
  assert.match(views, /shared\.reloadOpenDoneGroup\)\?\.\(r\)/);
});

test("redrawMemBody gates only the DOM write, not the cache/park invalidation", () => {
  const src = readWeb("app-memory-events-timers.js");
  // A late lazy-body/full=1 response resolves outside any request ordering
  // guarantee. The invalidation must run on every tab so a parked memory node
  // cannot be restored with a stale "loading" placeholder; only the DOM write
  // is gated on the memory tab still being shown.
  assert.match(src, /const onMemoryTab = \(0, shared\.shownAutoTab\)\(\) === "memory";/);
  assert.match(src, /memDrawn = \{ sig: "", html: "" \};\s*shared\.memParked = null;\s*if \(!onMemoryTab\) return;/);
});

// A lazy card (single summary-only file or a dream journal) loads its body
// through ensureLazyMemCard -> fetchMemFile -> redrawMemBody. When that request
// resolves after the user switched to another auto tab, the response must
// still invalidate the render cache and any parked nodes, without touching the
// other tab's DOM; returning to memory then rebuilds from the cached body.
async function lazyCardCrossTabCase({ path, summary, responseFile }) {
  const shared = loadModule();
  let resolveFile;
  shared.api = (reqPath) => {
    if (reqPath.includes("?file=")) {
      return new Promise((resolve) => { resolveFile = () => resolve({ file: responseFile }); });
    }
    return Promise.resolve({});
  };
  const card = {
    dataset: { path, lazy: "1" }, open: false,
    querySelector: () => ({ textContent: "" }),
    scrollIntoView() {},
  };
  const timersMarkup = "<div>New Timer</div>";
  const body = {
    innerHTML: "lazy-placeholder", _memSig: "sig-1",
    addEventListener() {},
    querySelector(sel) {
      if (typeof sel === "string" && sel.includes(path)) return card;
      return null;
    },
  };
  shared.$ = () => body;
  shared.autoData.memory = { dir: "/router", done_count: 0, ...summary, dreams: summary.dreams || [] };
  // openAuto would park these nodes before rendering another tab.
  shared.memParked = { sig: "sig-1", nodes: [{ stale: true }] };

  const pending = shared.ensureMemPath(path);
  assert.equal(shared.shownAutoTab(), "memory");
  shared.shownAutoTab = () => "timers";
  body.innerHTML = timersMarkup;
  resolveFile();
  await pending;

  assert.equal(shared.memParked, null, "off-tab resolution drops the parked memory nodes");
  assert.equal(body.innerHTML, timersMarkup, "the other tab's DOM is not overwritten");
  // Back on memory, the rebuild hydrates the card from the cached full body.
  shared.shownAutoTab = () => "memory";
  const rebuilt = shared.memHTML(shared.autoData.memory, "sig-2");
  assert.match(rebuilt, new RegExp(responseFile.text));
  const lazyCard = rebuilt.match(new RegExp(`<details[^>]*data-path="${path.replace(/[/.]/g, (c) => c === "/" ? "\\/" : "\\.")}"[^>]*>`))?.[0] || "";
  assert.doesNotMatch(lazyCard, /data-lazy="1"/, "the hydrated card no longer renders as a lazy placeholder");
}

test("a lazy single-file body resolving on another tab rebuilds on return", async () => {
  const mod = "2026-12-11T01:00:00Z";
  await lazyCardCrossTabCase({
    path: "notes/meeting.md",
    summary: {
      files: [{ name: "notes/meeting.md", title: "meeting.md", preview: "Preview", summary_only: true, mod, size: 42 }],
      dreams: [],
    },
    responseFile: { name: "notes/meeting.md", text: "FULL-MEETING-BODY", mod, size: 42 },
  });
});

test("a lazy dream journal body resolving on another tab rebuilds on return", async () => {
  const mod = "2026-12-11T02:00:00Z";
  await lazyCardCrossTabCase({
    path: "dreams/2026-11-18.md",
    summary: {
      files: [],
      dreams: [{ name: "2026-11-18.md", title: "journal", preview: "Preview", summary_only: true, mod, size: 31 }],
    },
    responseFile: { name: "2026-11-18.md", text: "FULL-DREAM-BODY", mod, size: 31 },
  });
});

test("the done group keeps its expanded intent across a tab switch", async () => {
  const shared = loadModule();
  const fullCalls = [];
  shared.api = (path) => {
    fullCalls.push(path);
    return Promise.resolve({
      done_count: 1, done_sig: "digest-a",
      files: [{ name: "tasks/done/old.md", text: "old body", mod: "2026-12-11T01:00:00Z", size: 8 }],
      dreams: [],
    });
  };
  // The user expands the group, completing one full=1 load through the toggle.
  const box = { open: true, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);
  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };
  toggleDone(shared, box);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1);

  // A fresh mount after the tab round-trip renders the group collapsed again.
  box.open = false;
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  assert.equal(box.open, true, "the already loaded group reopens from the tracked expand intent");
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1, "reopening an loaded group issues no new request");
});

test("the delegated toggle listener is registered in the capture phase", () => {
  const src = readWeb("app-memory-events-timers.js");
  // <details> toggle never bubbles; a bubble listener on #auto-body would miss
  // every native toggle and memDoneKeepOpen would drift from the user's real
  // action, so the next poll redraw could reopen a just-collapsed group.
  assert.match(src, /addEventListener\("toggle",[\s\S]*?\}, true\)/);
});

test("the harness itself models non-bubbling native toggle delivery", () => {
  const shared = loadModule();
  const phases = [];
  shared._autoBody.addEventListener("toggle", () => phases.push("capture"), true);
  shared._autoBody.addEventListener("toggle", () => phases.push("bubble"), false);
  shared._autoBody.nativeEvent("toggle", { target: {} });
  assert.deepEqual(phases, ["capture"], "a descendant native toggle reaches capture listeners only");
  phases.length = 0;
  shared._autoBody.dispatch("toggle", { target: {} });
  assert.deepEqual(phases, ["capture", "bubble"], "a direct-target synthetic event runs both phases");
});

test("a native collapse of the done group stays collapsed through the next poll", async () => {
  const shared = loadModule();
  const fullCalls = [];
  shared.api = (path) => {
    fullCalls.push(path);
    return Promise.resolve({
      done_count: 1, done_sig: "digest-a",
      files: [{ name: "tasks/done/old.md", text: "old body", mod: "2026-12-11T01:00:00Z", size: 8 }],
      dreams: [],
    });
  };
  const box = { open: true, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);
  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };

  // A native user expand loads the group exactly once.
  toggleDone(shared, box);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1);

  // The user then collapses the details natively. The non-bubbling toggle must
  // still reach the capture listener and clear the expand intent.
  box.open = false;
  toggleDone(shared, box);

  // A poll redraw with an unchanged done_sig must not reopen or refetch.
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  assert.equal(box.open, false, "a native collapse survives the poll redraw");
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1, "collapse issues no full=1");

  // A later native expand re-arms the intent; the already loaded group reopens
  // locally without another network request.
  box.open = true;
  toggleDone(shared, box);
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  assert.equal(box.open, true, "a native expand is honored on the next redraw");
  assert.equal(fullCalls.filter((p) => p.includes("full=1")).length, 1, "reopening a loaded group stays local");
});

test("a failed done load drops the expand intent so polls do not retry full=1", async () => {
  const shared = loadModule();
  const calls = [];
  shared.api = (path) => {
    calls.push(path);
    return Promise.reject(new Error("network down"));
  };
  // The details node stays mounted and open across the failure, mirroring the
  // production no-arg poll path (ensureDoneFiles receives no doneEl, so the
  // failure cannot close it through the argument).
  const box = { open: true, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);
  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };

  toggleDone(shared, box);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 1, "the first expansion attempts one full=1");
  // The failure handler closes the mounted node even without a doneEl argument.
  assert.equal(box.open, false, "the failed group is closed on the mounted node");

  // Simulate a poll that restores the details open attribute from the previous
  // DOM, as drawAuto's open-state restore does. The intent flag must still win:
  // reload closes it again and issues no new full=1.
  box.open = true;
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  assert.equal(box.open, false, "the failed group stays collapsed across poll rebuilds");
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 1, "no retry without an explicit reopen");
});

test("a user reopen after a failure retries the done load exactly once", async () => {
  const shared = loadModule();
  let fail = true;
  const calls = [];
  shared.api = (path) => {
    calls.push(path);
    if (fail) return Promise.reject(new Error("network down"));
    return Promise.resolve({
      done_count: 1, done_sig: "digest-a",
      files: [{ name: "tasks/done/old.md", text: "body", mod: "2026-12-11T01:00:00Z", size: 8 }],
      dreams: [],
    });
  };
  const box = { open: false, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);
  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };

  // First user expand through the real toggle handler fails and collapses.
  box.open = true;
  toggleDone(shared, box);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 1);
  assert.equal(box.open, false, "failure collapses the group and clears the intent");

  // A poll reload while collapsed must not retry.
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 1);

  // A second real user expand re-arms the intent and retries once.
  fail = false;
  box.open = true;
  toggleDone(shared, box);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 2, "the explicit reopen retries once");
});

test("the done toggle selector cannot match the timers Ended group", () => {
  const src = readWeb("app-memory-events-timers.js");
  // Both completed-task branches carry this group path; the timers Ended group
  // reuses the mem-done class with data-ended-timers and must be excluded.
  assert.match(src, /e\.target\.closest\?\.\('details\.mem-done\[data-path="tasks\/done\/"\]'\)/);
  assert.match(src, /\(0, shared\.\$\)\('#auto-body details\.mem-done\[data-path="tasks\/done\/"\]'\)/);
  assert.doesNotMatch(src, /closest\?\.\("details\.mem-done"\)/);
});

test("a timers Ended-group toggle never touches the memory done intent", async () => {
  const shared = loadModule();
  const calls = [];
  shared.api = (path) => { calls.push(path); return Promise.resolve({}); };
  // The timers Ended details reuses the mem-done class but carries
  // data-ended-timers and no tasks/done data-path, so its closest must miss the
  // memory selector.
  const timersEnded = {
    open: true,
    // A timer group element matches neither the memory lazy-card selector nor
    // the scoped memory done-group selector (it has no tasks/done data-path).
    closest: () => null,
  };
  shared.autoData.memory = { dir: "/router", done_count: 1, done_sig: "digest-a", files: [], dreams: [] };
  shared._autoBody.nativeEvent("toggle", { target: timersEnded });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 0, "timer toggles issue no memory full=1");

  // The memory group stays collapsed: a subsequent reload does not fetch or open.
  const box = { open: false, hasAttribute: () => true, querySelector: () => ({ textContent: "" }) };
  shared._autoBody.querySelector = (sel) => (typeof sel === "string" && sel.includes("mem-done") ? box : null);
  await shared.reloadOpenDoneGroup(shared.autoData.memory);
  assert.equal(box.open, false, "the memory done group is not opened by a timer toggle");
  assert.equal(calls.filter((p) => p.includes("full=1")).length, 0);
});
