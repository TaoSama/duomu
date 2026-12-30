import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const historyModule = readFileSync(new URL("../../web/inbox-history.js", import.meta.url), "utf8");
const app = readAppSource();
const section = (a, b) => app.slice(app.indexOf(a), app.indexOf(b, app.indexOf(a)));

function fixture(ids = ["one", "two"]) {
  const convs = ids.map((id) => ({ id, ext: "larkx", on: true, last_at: "now", preview: "latest" }));
  const reads = [], previews = [], draws = [], seen = [], writes = [], frames = [], canceled = [], merges = [], progress = [];
  const previewDelays = [], slowTimers = [], dropped = [], stops = { n: 0 };
  const returns = [], page = { hidden: false, addEventListener: (type, fn) => { if (type === "visibilitychange") returns.push(fn); } };
  let messages = null;
  const makeButton = () => {
    const classes = new Set();
    const attrs = new Map();
    return { dataset: {}, attrs, setAttribute(name, value) { attrs.set(name, value); }, removeAttribute(name) { attrs.delete(name); }, classList: {
      toggle: (name, enabled) => enabled ? classes.add(name) : classes.delete(name),
      contains: (name) => classes.has(name),
    } };
  };
  const unreadButton = makeButton(), bottomButton = makeButton(), mentionButton = makeButton();
  let hasMention = false, holdScroll = false, finishScroll;
  const context = {
    window: {}, page, Date, AbortController, AbortSignal, document: page, history: {},
    onMerge: (...args) => merges.push(args),
    CSS: { escape: (id) => id },
    autoData: { inbox: { convs } },
    view: "auto",
    inboxPreload: { look() {}, drop: (id) => dropped.push(id), recheck: () => { stops.rechecked = (stops.rechecked || 0) + 1; }, stop: () => { stops.n++; }, reset() {} },
    activeInboxLink: null,
    autoTab: "inbox",
    workbenchInbox: () => false,
    inboxOpen: () => context.view === "auto" && context.autoTab === "inbox",
    inboxList: { cancelRead: (id) => canceled.push(id), present: (data) => data, forOpen: (c) => c, seen: (id) => seen.push(id) },
    inboxLark: { reset() {}, close() {}, refreshTopic: () => Promise.resolve() },
    resetInboxReads() {},
    scheduleInboxReads: () => progress.push(true),
    duomuInboxLark: { isRoot: () => true },
    api: (path, options) => {
      if (options?.body) return new Promise((resolve) => writes.push(resolve));
      const requests = path.endsWith("&preview=1") ? previews : reads;
      return new Promise((resolve, reject) => requests.push({ path, options, resolve, reject }));
    },
    autoTimer: null, wbInboxSelectFirst: false, inboxSearchRequest: null,
    inboxSearchTimer: null, clearInterval() {}, clearTimeout() {}, setTimeout: (fn, ms) => slowTimers.push({ fn, ms }),
    $: (selector) => {
      if (selector === "#inbox-detail .lark-topic-feed") return messages?.classList.contains("lark-topic-feed") ? messages : null;
      if (selector === "#inbox-detail .conv-msgs") return messages;
      if (selector === "#inbox-detail [data-conv-jump-unread]") return unreadButton;
      if (selector === "#inbox-detail [data-conv-jump-bottom]") return bottomButton;
      if (selector === "#inbox-detail [data-conv-jump-mention]") return hasMention ? mentionButton : null;
      if (selector === "#auto-body") return { addEventListener() {}, replaceChildren() {} };
      if (selector === "#v-auto") return { append() {} };
      if (selector === "#v-wb") return { classList: { remove() {} } };
      if (selector === "#wb-messages" || selector === "#wb-main") return {};
      return null;
    },
    fetchAuto: async () => {},
    sleep: () => new Promise((resolve) => previewDelays.push(resolve)),
    requestAnimationFrame: (fn) => frames.push(fn),
    narrow: () => false,
    matchMedia: () => ({ matches: false }),
    async scrollToAsync(msgs, top) {
      msgs.scrollTop = top;
      if (holdScroll) await new Promise((resolve) => { finishScroll = resolve; });
    },
    syncInboxChrome() {},
    toast() {},
    currentDetail: (id, detail, top, bottom, fromPoll, preview) => draws.push({ id, detail, top, bottom, fromPoll, preview }),
  };
  const run = vm.runInNewContext([
    historyModule,
    `const { duomuInboxHistory } = window;
     const merge = duomuInboxHistory.merge;
     duomuInboxHistory.merge = (...args) => { onMerge(...args); return merge(...args); };`,
    section("  const HISTORY_PREFETCH_MS", "  const historyURL"),
    section("  let inboxCur =", "  function switchInboxTopic"),
    "let inboxDraftSeq = 0;",
    section("  function switchInboxTopic(", "  // 收件箱's channel"),
    "const topicHooks = {",
    section("    topicChanged: (", "    topicBack:"),
    "};",
    section("  const inboxBottomDistance =", "  function bindConvMsgs("),
    section("  function engageInboxPreview(", "  const showGitHubInbox"),
    "let inboxDocAccount;",
    "function drawAuto(_r, _restore, fromPoll) { currentDetail(inboxCur, inboxDetail, inboxNeedTop, inboxNeedBottom, fromPoll, inboxPreview); if (!page.typing) noteInboxShown(inboxDetail); }",
    section("  let inboxOpenSeq", "  function syncInboxConv("),
    section("  function closeWorkbenchInbox(", "  // Warm the other tabs"),
    section("  function resolveInboxUnread(", "  async function extConfigure("),
    section("  function clearInboxDetails(", "  // The 接入 page open:"),
    "({ redraw: () => drawAuto(), openInboxConv, engageInboxPreview, closeInboxConv, closeWorkbenchInbox, retryInboxConv, setConv, forgetInboxExtension, refreshInboxAfterBlur, captureInboxMessagePosition, placeInboxMessages, syncConvJumps, jumpInboxBottom, setMention: (id) => { inboxUnread.mentionId = id; }, setUnread: (attrs) => Object.assign(inboxUnread, attrs), topicChanged: topicHooks.topicChanged, loadInboxOlder, loadConv, history: () => inboxOlder, detailNow: () => inboxDetail, preloadInboxConv, forgetClosedInboxConvs, forgetInboxAccount, kept: () => inboxDetails, loadErrorNow: () => inboxLoadError, loadSlowNow: () => inboxLoadSlow, loaded: () => inboxLoading?.promise })",
  ].join("\n"), context);
  const detail = (index, text, topic = false) => ({
    conv: { ...convs[index] }, msgs: [{ id: "msg", text }], lark: { topic_mode: topic },
  });
  return { ...run, page, dropped, stops, setAccount: (key) => { context.autoData.inbox.channel_sync = { larkx: { account_key: key } }; }, comeBack: () => { page.hidden = false; for (const fn of returns.splice(0)) fn(); }, convs, draws, detail, reads, previews, seen, writes, frames, canceled, merges, progress, unreadButton, mentionButton, bottomButton, previewDelays, slowTimers,
    showMention: (id) => { hasMention = true; run.setMention(id); },
    delayScroll: () => { holdScroll = true; },
    finishScroll: () => { holdScroll = false; finishScroll(); },
    showMessages: (element) => { messages = element; },
  };
}

test("opening a conversation cancels its delayed inbox read", async () => {
  const f = fixture();
  f.openInboxConv("one");
  assert.deepEqual(f.canceled, ["one"]);
  f.reads[0].resolve(f.detail(0, "history"));
  await f.loaded();
  assert.deepEqual(f.seen, ["one"]);
});

test("an inbox preview never marks messages read and is replaced by full history", async () => {
  const f = fixture();
  f.convs[0].unread = 1;
  const opening = f.openInboxConv("one");
  assert.equal(f.draws.at(-1).preview.conv.preview, "latest");
  f.previews[0].resolve({ local_preview: true, ...f.detail(0, "stored locally") });
  await Promise.resolve();
  assert.equal(f.draws.at(-1).preview.msgs[0].text, "stored locally");
  assert.deepEqual(f.seen, []);
  f.reads[0].resolve(f.detail(0, "complete history", true));
  await opening;
  assert.equal(f.draws.at(-1).preview, null);
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "complete history");
  assert.equal(f.draws.at(-1).bottom, true);
  assert.deepEqual(f.seen, ["one"]);
});

test("a local preview that arrives after a route switch or full history is discarded", async () => {
  const f = fixture();
  f.openInboxConv("one");
  const opening = f.openInboxConv("two");
  f.previews[0].resolve({ local_preview: true, ...f.detail(0, "wrong conversation") });
  await Promise.resolve();
  assert.equal(f.draws.at(-1).preview.conv.id, "two");
  assert.equal(f.draws.at(-1).preview.msgs, undefined);
  f.reads[1].resolve(f.detail(1, "complete"));
  await opening;
  f.previews[1].resolve({ local_preview: true, ...f.detail(1, "late local preview") });
  await Promise.resolve();
  assert.equal(f.draws.at(-1).preview, null);
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "complete");
});

test("reopening uses cached topic history before the refresh completes", async () => {
  const f = fixture();
  f.openInboxConv("one");
  assert.equal(f.draws.at(-1).detail, null);
  f.reads[0].resolve(f.detail(0, "old", true));
  await f.loaded();

  f.openInboxConv("two");
  f.openInboxConv("one");
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "old");
  assert.equal(f.draws.at(-1).bottom, true);
  assert.deepEqual(f.seen, ["one"]);
  const refresh = f.loaded();
  f.reads[2].resolve(f.detail(0, "new", true));
  await refresh;
  f.reads[1].resolve(f.detail(1, "late"));
  await Promise.resolve();
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "new");
});

test("a conversation whose handling changed skips the cached context", async () => {
  const f = fixture();
  f.openInboxConv("one");
  f.reads[0].resolve(f.detail(0, "saved context"));
  await f.loaded();
  f.openInboxConv("two");
  f.convs[0].on = false;
  f.openInboxConv("one");
  assert.equal(f.draws.at(-1).detail, null);
  assert.equal(f.draws.at(-1).bottom, true);
});

test("cached messages use current list settings including omitted fields", async () => {
  const f = fixture();
  f.openInboxConv("one");
  const cached = f.detail(0, "saved context");
  Object.assign(cached.conv, { anyone: true, allow_dangerous: true, no_footer: true, name: "old name" });
  f.reads[0].resolve(cached);
  await f.loaded();
  f.openInboxConv("two");
  Object.assign(f.convs[0], { name: "new name", handler: "agent", send_as: "bot", send_media: "none" });
  f.openInboxConv("one");
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "saved context");
  assert.deepEqual(f.draws.at(-1).detail.conv, f.convs[0]);
  assert.ok(!Object.hasOwn(f.draws.at(-1).detail.conv, "allow_dangerous"));
});

for (const [name, change] of Object.entries({
  owner: { owner: true }, handling: { on: false },
})) {
  test(`a changed ${name} prevents the cached first frame`, async () => {
    const f = fixture();
    f.openInboxConv("one");
    f.reads[0].resolve(f.detail(0, "old"));
    await f.loaded();
    f.openInboxConv("two");
    Object.assign(f.convs[0], change);
    f.openInboxConv("one");
    assert.equal(f.draws.at(-1).detail, null);
    f.reads[2].resolve(f.detail(0, "new"));
    await f.loaded();
    assert.equal(f.draws.at(-1).detail.msgs[0].text, "new");
  });
}

for (const selector of [".conv-dock", ".im-card"]) {
  test(`leaving ${selector} retries a pending draw on the next frame`, async () => {
    const f = fixture();
    f.openInboxConv("one");
    const before = f.draws.length;
    const nextControl = {};
    const control = { contains: (el) => el === nextControl };
    const ev = { target: { closest: (query) => query.split(", ").includes(selector) ? control : null },
      relatedTarget: nextControl };
    f.refreshInboxAfterBlur(ev);
    assert.equal(f.frames.length, 0, "moving focus among controls in the same container does not redraw");
    ev.relatedTarget = null;
    f.refreshInboxAfterBlur(ev);
    assert.equal(f.draws.length, before);
    f.frames.shift()();
    assert.equal(f.draws.length, before + 1);
    assert.equal(f.draws.at(-1).fromPoll, true);
    f.refreshInboxAfterBlur(ev);
    f.openInboxConv("two");
    const switched = f.draws.length;
    f.frames.shift()();
    assert.equal(f.draws.length, switched);
  });
}

for (const destination of ["closed", "two"]) {
  test(`settings completion leaves a ${destination} conversation alone`, async () => {
    const f = fixture();
    f.openInboxConv("one");
    const saving = f.setConv({ on: false });
    if (destination === "closed") f.closeInboxConv(true);
    else f.openInboxConv(destination);
    const request = f.loaded();
    const count = f.reads.length;
    f.writes[0]();
    await saving;
    assert.equal(f.reads.length, count);
    assert.equal(f.loaded(), request);
    assert.equal(f.draws.at(-1).id, destination === "closed" ? "" : destination);
  });
}

test("forgetting an extension drops its selected detail and ignores a late reply", async () => {
  const f = fixture(["larkx:one", "larkx:two"]);
  f.openInboxConv("larkx:one");
  f.reads[0].resolve(f.detail(0, "old account"));
  await f.loaded();
  f.openInboxConv("larkx:two");
  const late = f.loaded();
  f.forgetInboxExtension("larkx");
  assert.equal(f.loaded(), undefined);
  assert.equal(f.draws.at(-1).detail, null);
  f.reads[1].resolve(f.detail(1, "late"));
  await late;
  assert.equal(f.draws.at(-1).id, "");
  f.openInboxConv("larkx:one");
  assert.equal(f.draws.at(-1).detail, null);
});


function messageList({ topic = false, top = 0, anchorTop = 2400, mentionTop = 3500, height = 4000, hasAnchor = true } = {}) {
  const viewport = 600;
  const scroller = {
    scrollHeight: height,
    clientHeight: viewport,
    style: { getPropertyValue: () => "", removeProperty() {} },
    offsetTop: 0,
    get scrollTop() { return top; },
    set scrollTop(value) { top = Math.max(0, Math.min(value, height - viewport)); },
    classList: { contains: (name) => topic && name === "lark-topic-feed" },
    getBoundingClientRect: () => ({ top: 0, bottom: viewport }),
  };
  const anchor = {
    dataset: { msgId: "sample" },
    offsetTop: anchorTop,
    getBoundingClientRect: () => ({ top: anchorTop - top, bottom: anchorTop - top + 100 }),
  };
  scroller.children = [anchor];
  const mention = { getBoundingClientRect: () => ({ top: mentionTop - top, bottom: mentionTop - top + 100 }) };
  scroller.querySelector = (selector) => {
    if (selector === '[data-msg-id="mention"]') return mention;
    if (selector === '[data-msg-id="sample"]') return hasAnchor ? anchor : null;
    if (!topic && selector === "[data-unread-anchor]") return anchor;
    return null;
  };
  return scroller;
}

test("opening an unread ordinary conversation shows the latest message and the unread jump button", async () => {
  const f = fixture();
  f.convs[0].unread = 1;
  f.openInboxConv("one");
  const loaded = f.loaded();
  f.reads[0].resolve(f.detail(0, "history"));
  await loaded;

  const msgs = messageList();
  f.showMessages(msgs);
  f.placeInboxMessages(msgs, {}, { top: 0 });
  f.syncConvJumps();
  assert.equal(msgs.scrollTop, msgs.scrollHeight - msgs.clientHeight);
  assert.equal(f.unreadButton.hidden, false);
});

test("a visible mention falls back to the unread jump and offscreen mentions retain priority", async () => {
  const f = fixture();
  f.convs[0].unread = 4;
  f.openInboxConv("one");
  const loaded = f.loaded();
  f.reads[0].resolve(f.detail(0, "history"));
  await loaded;

  const msgs = messageList({ top: 3400 });
  f.showMessages(msgs);
  f.showMention("mention");
  f.syncConvJumps();
  assert.equal(f.mentionButton.hidden, true);
  assert.equal(f.unreadButton.hidden, false);
  assert.equal(f.unreadButton.classList.contains("below"), false);

  msgs.scrollTop = 2000;
  f.syncConvJumps();
  assert.equal(f.unreadButton.hidden, true);
  assert.equal(f.mentionButton.hidden, false);
  assert.equal(f.mentionButton.classList.contains("below"), true);
});

test("jumping to latest stores an anchored return position scoped to the conversation", async () => {
  const f = fixture(["larkx:one", "larkx:two"]);
  f.openInboxConv("larkx:one");
  const msgs = messageList({ top: 2450 });
  f.showMessages(msgs);
  f.syncConvJumps();
  f.delayScroll();
  const pending = f.jumpInboxBottom(f.bottomButton);
  f.syncConvJumps();
  assert.equal(f.bottomButton.classList.contains("points-up"), false);
  f.finishScroll();
  await pending;
  assert.equal(msgs.scrollTop, 3400);
  assert.equal(f.bottomButton.hidden, false);
  assert.equal(f.bottomButton.classList.contains("points-up"), true);
  assert.equal(f.bottomButton.dataset.tip, "返回上次阅读位置");
  assert.equal(f.bottomButton.attrs.get("aria-label"), "返回上次阅读位置");
  assert.equal(f.bottomButton.title, undefined);

  const refreshed = messageList({ top: 3400, anchorTop: 2550 });
  f.showMessages(refreshed);
  await f.jumpInboxBottom(f.bottomButton);
  assert.equal(refreshed.scrollTop, 2600);
  assert.equal(f.bottomButton.classList.contains("points-up"), false);
  await f.jumpInboxBottom(f.bottomButton);
  assert.equal(refreshed.scrollTop, 3400);

  f.openInboxConv("larkx:two");
  f.syncConvJumps();
  assert.equal(f.bottomButton.hidden, true);
});

test("inbox does not jump to a missing anchor or keep a return in a one-screen conversation", async () => {
  const f = fixture(["larkx:one"]);
  f.openInboxConv("larkx:one");
  f.showMessages(messageList({ top: 2360 }));
  await f.jumpInboxBottom(f.bottomButton);
  assert.equal(f.bottomButton.classList.contains("points-up"), true);

  const shorter = messageList({ anchorTop: 4, height: 600 });
  f.showMessages(shorter);
  f.syncConvJumps();
  assert.equal(f.bottomButton.hidden, true);

  const missing = messageList({ top: 3400, hasAnchor: false });
  f.showMessages(messageList({ top: 3400 }));
  f.syncConvJumps();
  assert.equal(f.bottomButton.classList.contains("points-up"), true);
  f.showMessages(missing);
  await f.jumpInboxBottom(f.bottomButton); // The DOM changed before visibility was refreshed.
  assert.equal(missing.scrollTop, 3400);
  assert.equal(f.bottomButton.hidden, true);
  missing.scrollTop = 3340;
  f.syncConvJumps();
  assert.equal(f.bottomButton.hidden, true);
});

test("inbox suppresses unread targets from stale DOM and clears returns when leaving workbench", async () => {
  const f = fixture(["larkx:one"]);
  f.convs[0].unread = 3;
  f.openInboxConv("larkx:one");
  const msgs = messageList({ top: 2450, mentionTop: 1500 });
  f.showMessages(msgs);
  await f.jumpInboxBottom(f.bottomButton);
  f.showMention("mention");
  f.syncConvJumps();
  assert.equal(f.mentionButton.hidden, false);
  f.setUnread({ count: 0 });
  f.syncConvJumps();
  assert.equal(f.mentionButton.hidden, true);
  assert.equal(f.unreadButton.hidden, true);
  f.setUnread({ count: 3, conv: "larkx:other" });
  f.syncConvJumps();
  assert.equal(f.mentionButton.hidden, true);
  assert.equal(f.unreadButton.hidden, true);

  assert.equal(f.bottomButton.classList.contains("points-up"), true);
  f.closeWorkbenchInbox();
  f.syncConvJumps();
  assert.equal(f.bottomButton.hidden, true);
});

test("returning to a read topic feed restores its anchor through a parent redraw", async () => {
  const f = fixture();
  f.openInboxConv("one");
  const loaded = f.loaded();
  f.reads[0].resolve(f.detail(0, "history", true));
  await loaded;

  f.showMessages(messageList({ topic: true, top: 2350 }));
  f.topicChanged("thread", false);
  const detail = messageList();
  f.showMessages(detail);
  f.placeInboxMessages(detail, { topicRoot: true }, { top: 2350 });
  assert.equal(detail.scrollTop, 0);

  f.topicChanged("", true);
  const parent = messageList({ topic: true });
  f.showMessages(parent);
  f.placeInboxMessages(parent, {}, { atBottom: true, top: 0 });
  assert.equal(parent.scrollTop, 2350);

  const previous = f.captureInboxMessagePosition(parent);
  const refreshed = messageList({ topic: true, anchorTop: 2560 });
  f.placeInboxMessages(refreshed, {}, { position: previous });
  assert.equal(refreshed.scrollTop, 2510);
});

test("pending and confirmed outbox records collapse into the same message after paging", async () => {
  const f = fixture();
  const at = (n) => new Date(n * 1000).toISOString();
  const pending = { id: "out:example", ref: "example", at: at(50) };
  const confirmed = { ...pending, source_id: "native-example" };
  const native = { id: confirmed.source_id, at: at(50) };
  f.openInboxConv("one");
  f.reads[0].resolve({ ...f.detail(0, ""), msgs: [pending], history: { next: "m:48" } });
  await f.loaded();
  const previous = f.loadInboxOlder();
  f.reads[1].resolve({ msgs: [], history: {} });
  await previous;

  let poll = f.loadConv();
  f.reads[2].resolve({ ...f.detail(0, ""), msgs: [confirmed], history: {} });
  await poll;
  poll = f.loadConv();
  f.reads[3].resolve({ ...f.detail(0, ""), msgs: [pending], history: {} });
  await poll;
  poll = f.loadConv();
  f.reads[4].resolve({ ...f.detail(0, ""), msgs: [native], history: {} });
  await poll;
  const rows = Array.from(f.history().pages);
  assert.equal(rows.length, 1);
  assert.equal(rows[0].id, confirmed.id);
  assert.equal(rows[0].source_id, confirmed.source_id);
});

test("a pending history page keeps every recent window that rolls by", async () => {
  const f = fixture();
  const row = (i) => ({ id: "example-" + i, at: new Date(i * 1000).toISOString() });
  const detail = (offset) => ({ ...f.detail(0, ""), msgs: Array.from({ length: 3 }, (_, i) => row(offset + i)),
    history: { next: "m:" + offset } });
  f.openInboxConv("one");
  f.reads[0].resolve(detail(3));
  await f.loaded();
  const previous = f.loadInboxOlder();
  assert.match(f.reads[1].path, /before=m%3A3/);
  const counts = [];
  for (const [index, offset] of [[2, 4], [3, 5]]) {
    f.merges.length = 0;
    const poll = f.loadConv();
    f.reads[index].resolve(detail(offset));
    await poll;
    counts.push(f.merges.length);
  }
  f.reads[1].resolve({ msgs: [row(1), row(2)], history: {} });
  await previous;
  assert.deepEqual(Array.from(f.history().pages, (m) => m.id), Array.from({ length: 7 }, (_, i) => "example-" + (i + 1)));
  assert.deepEqual(counts, [2, 1]); // The second poll already shares the merged array.
});

test("a retired cursor remains unavailable across a newer poll", async () => {
  const f = fixture();
  f.openInboxConv("one");
  const detail = { ...f.detail(0, ""), history: { next: "m:48" } };
  f.reads[0].resolve(detail);
  await f.loaded();
  const previous = f.loadInboxOlder();
  f.reads[1].reject(Object.assign(new Error("请重新打开会话"), { status: 409, code: "history_cursor" }));
  await previous;
  const poll = f.loadConv();
  f.reads[2].resolve({ ...detail, history: { next: "m:49" } });
  await poll;
  await f.loadInboxOlder();
  assert.equal(f.reads.length, 3);
  assert.equal(f.history().next, "");
  assert.equal(f.history().error, "请重新打开会话");
});

test("Feishu history without an authoritative read boundary keeps opening-as-read compatibility", async () => {
  const f = fixture();
  f.openInboxConv("one");
  f.reads[0].resolve({ ...f.detail(0, "history"), history: { next: "m:10" } });
  await f.loaded();
  assert.deepEqual(f.seen, ["one"]);
});

test("engaging the workbench preview resumes positional reading without marking the whole conversation read", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one", false, true);
  const detail = f.detail(0, "history");
  detail.conv.read_source = { stream: "chat" };
  detail.history = { read: true };
  f.reads[0].resolve(detail);
  await opening;
  assert.deepEqual(f.seen, []);
  assert.deepEqual(f.progress, []);
  f.engageInboxPreview();
  f.engageInboxPreview();
  assert.deepEqual(f.seen, []);
  assert.deepEqual(f.progress, [true]);
});

test("engaging the workbench preview before legacy history loads marks it read once available", async () => {
  const f = fixture();
  f.convs[0].ext = "wechat";
  const opening = f.openInboxConv("one", false, true);
  f.engageInboxPreview();
  assert.deepEqual(f.seen, []);
  f.reads[0].resolve(f.detail(0, "history"));
  await opening;
  assert.deepEqual(f.seen, ["one"]);
});

test("existing detail refresh updates a peer receipt on a paginated outbox row", async () => {
  const f = fixture();
  const open = f.openInboxConv("one");
  f.reads[0].resolve({ ...f.detail(0, "最近消息"), history: { next: "m:10" } });
  await open;
  const older = f.loadInboxOlder();
  const sent = { id: "out:older", source_id: "82", at: "2026-11-27T13:00:00Z", mine: true };
  f.reads[1].resolve({ msgs: [sent], history: { peer_reads: { "82": false } } });
  await older;
  assert.equal(f.draws.at(-1).detail.msgs.find((m) => m.id === sent.id).peer_read, false);

  const refresh = f.loadConv();
  f.reads[2].resolve({ ...f.detail(0, "最近消息"), history: { peer_reads: { "82": true } } });
  await refresh;
  const updated = f.history().pages.find((m) => m.id === sent.id);
  assert.equal(updated.peer_read, true);

  const missing = f.loadConv();
  f.reads[3].resolve({ ...f.detail(0, "最近消息"), history: { peer_reads: { "82": null } } });
  await missing;
  assert.equal(f.history().pages.find((m) => m.id === sent.id).peer_read, undefined);
});


test("group receipts refresh and clear a paginated message by its source ID", async () => {
  const f = fixture();
  const open = f.openInboxConv("one");
  f.reads[0].resolve({ ...f.detail(0, "最近消息"), history: { next: "m:10" } });
  await open;
  const older = f.loadInboxOlder();
  const sent = { id: "out:older", source_id: "82", at: "2026-11-27T13:00:00Z", mine: true, human: true };
  f.reads[1].resolve({ msgs: [sent], history: { group_reads: { "82": { read: 6, unread: 9 } } } });
  await older;
  const row = () => f.history().pages.find((m) => m.id === sent.id);
  assert.equal(row().group_read.read, 6);

  for (const receipt of [{ read: 15, unread: 0 }, null]) {
    const refresh = f.loadConv();
    f.reads.at(-1).resolve({ ...f.detail(0, "最近消息"), history: { group_reads: { "82": receipt } } });
    await refresh;
    assert.equal(row().group_read, receipt ?? undefined);
  }
});

test("older link previews resolve before and after a peer receipt changes", async () => {
  const f = fixture();
  const open = f.openInboxConv("one");
  f.reads[0].resolve({ ...f.detail(0, "最新消息"), history: { next: "m:10" } });
  await open;
  const sent = { id: "82", at: "2026-11-27T13:00:00Z", mine: true, view: { kind: "post", nodes: [] } };
  const older = f.loadInboxOlder();
  f.reads[1].resolve({ msgs: [sent], history: { preview_pending: true, peer_reads: { "82": false } } });
  await older;

  const row = () => f.history().pages.find((m) => m.id === sent.id);
  const resolvePreview = async (requestIndex, title, pending) => {
    f.previewDelays.shift()();
    await new Promise(setImmediate);
    const view = { ...sent.view, title };
    f.reads[requestIndex].resolve({ msgs: [{ ...sent, view }], history: { preview_pending: pending } });
    await new Promise(setImmediate);
    assert.equal(row().view.title, title);
  };

  await resolvePreview(2, "第一张链接卡片", true);
  assert.equal(row().peer_read, false);
  const refresh = f.loadConv();
  f.reads[3].resolve({ ...f.detail(0, "最新消息"), history: { peer_reads: { "82": true } } });
  await refresh;
  await resolvePreview(4, "两张链接卡片已补齐", false);
  assert.equal(row().peer_read, true);
});

test("connecting transitions to failure and recovers to full history on initial open", async () => {
  const f = fixture();
  const open = f.openInboxConv("one");
  f.reads[0].resolve({ conv: { ...f.convs[0] }, msgs: [], history_unavailable: true, history_connecting: true });
  await open;
  assert.equal(f.draws.at(-1).detail.history_connecting, true);
  assert.equal(f.draws.at(-1).detail.history_unavailable, true);
  assert.deepEqual(f.seen, []);

  const fail = f.loadConv();
  f.reads[1].resolve({ conv: { ...f.convs[0] }, msgs: [], history_unavailable: true });
  await tick();
  f.previewDelays.shift()();
  await tick();
  f.reads[2].resolve({ conv: { ...f.convs[0] }, msgs: [], history_unavailable: true });
  await fail;
  assert.equal(f.detailNow(), null, "with nothing to show it is a failure with a retry");
  assert.match(f.loadErrorNow(), /暂时无法/);
  f.openInboxConv("one");
  assert.equal(f.loadErrorNow(), "");

  const recover = f.loaded();
  f.reads[3].resolve(f.detail(0, "已恢复", true));
  await recover;
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "已恢复");
  assert.equal(f.draws.at(-1).detail.history_unavailable, undefined);
  assert.equal(f.draws.at(-1).detail.history_connecting, undefined);
});

test("failed and connecting polls keep loaded history, merge local messages, and surface real failures", async () => {
  const f = fixture();
  const open = f.openInboxConv("one");
  f.reads[0].resolve({
    conv: { ...f.convs[0] },
    msgs: [{ id: "m1", text: "完整历史", at: "2026-12-07T10:00:00Z" }],
    lark: { topic_mode: true },
    history: { next: "m:10" },
  });
  await open;

  const connecting = f.loadConv();
  f.reads.at(-1).resolve({ conv: { ...f.convs[0] }, msgs: [], history_unavailable: true, history_connecting: true });
  await connecting;
  assert.deepEqual(Array.from(f.detailNow().msgs, (m) => m.text), ["完整历史"]);
  assert.equal(f.detailNow().lark.topic_mode, true);
  assert.equal(f.detailNow().history_connecting, true);
  assert.equal(f.detailNow().history_unavailable, true);

  // Three consecutive real failures preserve history, merge new local messages, and keep showing the failure banner.
  for (const msgs of [
    [{ id: "m2", text: "新到的消息", at: "2026-12-07T10:01:00Z" }],
    [{ id: "m2", text: "新到的消息", at: "2026-12-07T10:01:00Z" }],
    [{ id: "m2", text: "新到的消息", at: "2026-12-07T10:01:00Z" }, { id: "m3", text: "第三轮新消息", at: "2026-12-07T10:02:00Z" }],
  ]) {
    const refresh = f.loadConv();
    f.reads.at(-1).resolve({ conv: { ...f.convs[0] }, msgs, history_unavailable: true });
    await refresh;
  }
  assert.deepEqual(Array.from(f.detailNow().msgs, (m) => m.text), ["完整历史", "新到的消息", "第三轮新消息"]);
  assert.equal(f.detailNow().lark.topic_mode, true);
  assert.equal(f.detailNow().history_unavailable, true);
  assert.equal(f.detailNow().history_connecting, undefined);

  // Switching away and back shows what was read, with the ongoing failure still on it.
  f.openInboxConv("two");
  f.openInboxConv("one");
  assert.deepEqual(Array.from(f.draws.at(-1).detail.msgs, (m) => m.text), ["完整历史", "新到的消息", "第三轮新消息"]);
  assert.equal(f.draws.at(-1).detail.history_unavailable, true);
  const recover = f.loaded();
  f.reads.at(-1).resolve({
    conv: { ...f.convs[0] },
    msgs: [{ id: "m1", text: "完整历史", at: "2026-12-07T10:00:00Z" }, { id: "m3", text: "第三轮新消息", at: "2026-12-07T10:02:00Z" }],
    lark: { topic_mode: true },
    history_unavailable: false,
  });
  await recover;
  assert.equal(f.detailNow().history_unavailable, false);
  assert.equal(f.detailNow().history_connecting, undefined);
  assert.equal(f.detailNow().history_loaded, undefined);
});

test("cached Lark detail preserves its localized name while the list name stays current", async () => {
  const f = fixture(["larkx:one", "two"]);
  f.convs[0].name = "Default name";
  const first = f.openInboxConv("larkx:one");
  const detail = f.detail(0, "Localized message");
  detail.conv.name = "显示名称";
  f.reads[0].resolve(detail);
  await first;
  f.closeInboxConv();

  const reopened = f.openInboxConv("larkx:one");
  assert.equal(f.draws.at(-1).detail.conv.name, "显示名称");
  f.reads[1].resolve(detail);
  await reopened;
  f.closeInboxConv();

  f.convs[0].name = "Renamed";
  const renamed = f.openInboxConv("larkx:one");
  assert.equal(f.draws.at(-1).detail.conv.name, "Renamed");
  f.reads[2].resolve(f.detail(0, "New message"));
  await renamed;
});

const tick = () => new Promise((resolve) => setImmediate(resolve));

test("a conversation that cannot be read is tried once more, then says why and stays open", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  assert.ok(f.reads[0].options.signal instanceof AbortSignal, "a lost request must end");
  f.reads[0].reject(new DOMException("signal timed out", "TimeoutError"));
  await tick();
  assert.equal(f.reads.length, 1, "the retry waits a moment");
  assert.equal(f.draws.at(-1).preview.conv.preview, "latest");
  f.previewDelays.shift()();
  await tick();
  assert.equal(f.reads.length, 2);
  f.reads[1].reject(Object.assign(new Error("bad gateway"), { status: 502 }));
  await opening;
  assert.equal(f.reads.length, 2, "one retry only");
  assert.equal(f.draws.at(-1).id, "one");
  assert.equal(f.loadErrorNow(), "bad gateway");
  assert.deepEqual(f.seen, []);

  const poll = f.loadConv();
  f.reads[2].resolve(f.detail(0, "recovered"));
  await poll;
  assert.equal(f.loadErrorNow(), "");
  assert.equal(f.detailNow().msgs[0].text, "recovered");
});

test("a timeout is told with the next read of the same app and account only, once", async () => {
  const f = fixture(["larkx:1", "wechat:1", "larkx:2"]);
  const late = async (id) => {
    const opening = f.openInboxConv(id);
    f.reads.at(-1).reject(new DOMException("signal timed out", "TimeoutError"));
    await tick();
    f.previewDelays.shift()();
    await tick();
    f.reads.at(-1).reject(new DOMException("signal timed out", "TimeoutError"));
    await opening;
  };
  const told = () => f.reads.at(-1).path.includes("timed_out=1");
  f.setAccount("a");
  await late("larkx:1");
  assert.ok(told(), "the second try tells of the first");
  f.openInboxConv("wechat:1");
  assert.match(f.reads.at(-1).path, /id=wechat/);
  assert.ok(!told(), "WeChat was not late");
  f.setAccount("b");
  f.openInboxConv("larkx:1");
  assert.ok(!told(), "nor was the other account");
  f.setAccount("a");
  f.openInboxConv("larkx:2");
  assert.ok(told());
  f.openInboxConv("larkx:1");
  assert.equal(f.reads.length, 6);
  assert.ok(!told(), "once");
});

test("a retry that succeeds opens the conversation as usual", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  f.reads[0].reject(new TypeError("Failed to fetch"));
  await tick();
  f.previewDelays.shift()();
  await tick();
  f.reads[1].resolve(f.detail(0, "history"));
  await opening;
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "history");
  assert.deepEqual(f.seen, [], "a second try must not mark the whole conversation read");
});

test("an empty conversation without a read boundary is not marked read by opening it", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  f.reads[0].resolve({ ...f.detail(0, ""), msgs: [] });
  await opening;
  assert.deepEqual(f.seen, []);
  assert.equal(f.loadErrorNow(), "");
  assert.equal(f.draws.at(-1).detail.msgs.length, 0, "a conversation that is really empty shows as empty");
  const poll = f.loadConv();
  f.reads[1].reject(new TypeError("Failed to fetch"));
  await poll;
  assert.equal(f.detailNow().msgs.length, 0, "and still does when a poll fails");
  assert.equal(f.loadErrorNow(), "");
});

test("an unavailable answer with nothing to show is a failure: tried again, then a reason", async () => {
  const f = fixture();
  const nothing = () => ({ conv: { ...f.convs[0] }, msgs: [], history_unavailable: true });
  const opening = f.openInboxConv("one");
  f.reads[0].resolve(nothing());
  await tick();
  assert.equal(f.draws.at(-1).detail, null);
  f.previewDelays.shift()();
  await tick();
  assert.equal(f.reads.length, 2);
  f.reads[1].resolve(nothing());
  await opening;
  assert.match(f.loadErrorNow(), /暂时无法/);
  assert.equal(f.detailNow(), null);
  assert.deepEqual(f.seen, []);
});

test("a slow read says so after a while and stops saying it once it lands", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  assert.equal(f.loadSlowNow(), false);
  f.slowTimers[0].fn();
  assert.equal(f.slowTimers[0].ms, 5000);
  assert.equal(f.loadSlowNow(), true);
  f.reads[0].resolve(f.detail(0, "history"));
  await opening;
  assert.equal(f.loadSlowNow(), false);
  assert.deepEqual(f.seen, ["one"]);
  f.openInboxConv("two");
  f.openInboxConv("one");
  f.slowTimers[1].fn();
  assert.equal(f.loadSlowNow(), false, "the timer of a conversation that was left does nothing");
});

test("a failed refresh keeps the messages on screen and never marks the conversation read", async () => {
  const f = fixture();
  f.openInboxConv("one");
  f.reads[0].resolve(f.detail(0, "history"));
  await f.loaded();
  f.openInboxConv("two");
  const seen = f.seen.length;
  const reopening = f.openInboxConv("one");
  f.reads[2].reject(Object.assign(new Error("bad gateway"), { status: 502 }));
  await reopening;
  assert.equal(f.draws.at(-1).id, "one");
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "history");
  assert.equal(f.loadErrorNow(), "");
  assert.equal(f.seen.length, seen);
});

test("a retry pending when the reader leaves is dropped, and a deleted conversation closes", async () => {
  const f = fixture();
  const left = f.openInboxConv("one");
  f.reads[0].reject(new TypeError("Failed to fetch"));
  await tick();
  f.openInboxConv("two");
  f.previewDelays.shift()();
  await left;
  assert.deepEqual(f.reads.map((r) => r.path), ["/api/inbox/conv?id=one", "/api/inbox/conv?id=two"]);
  f.reads[1].reject(Object.assign(new Error("no conversation two"), { status: 404 }));
  await f.loaded();
  assert.equal(f.draws.at(-1).id, "");
});

for (const [name, change] of Object.entries({ unread: { unread: 1 }, timestamp: { last_at: "later" }, preview: { preview: "new" } })) {
  test(`a changed ${name} shows the kept messages first, then the new ones`, async () => {
    const f = fixture();
    f.openInboxConv("one");
    f.reads[0].resolve(f.detail(0, "old"));
    await f.loaded();
    f.openInboxConv("two");
    Object.assign(f.convs[0], change);
    const seen = f.seen.length;
    f.openInboxConv("one");
    assert.equal(f.draws.at(-1).detail.msgs[0].text, "old");
    assert.equal(f.draws.at(-1).detail.conv.unread, f.convs[0].unread);
    assert.equal(f.seen.length, seen, "the kept copy alone marks nothing read");
    f.reads[2].resolve(f.detail(0, "new"));
    await f.loaded();
    assert.equal(f.draws.at(-1).detail.msgs[0].text, "new");
  });
}

test("a kept copy older than the list says so when the refresh fails", async () => {
  const f = fixture();
  f.openInboxConv("one");
  f.reads[0].resolve(f.detail(0, "old"));
  await f.loaded();
  f.openInboxConv("two");
  f.convs[0].last_at = "later";
  const opening = f.openInboxConv("one");
  f.reads[2].reject(Object.assign(new Error("bad gateway"), { status: 502 }));
  await opening;
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "old");
  assert.equal(f.draws.at(-1).detail.history_unavailable, true);
});

test("reading ahead only asks for a marked copy and keeps it: nothing is opened, written or marked read", async () => {
  const f = fixture();
  f.convs[0].unread = 3;
  const before = JSON.stringify(f.convs);
  const reading = f.preloadInboxConv("one", new AbortController().signal);
  assert.deepEqual(f.reads.map((r) => r.path), ["/api/inbox/conv?id=one&prefetch=1"]);
  f.reads[0].resolve(f.detail(0, "ahead"));
  await reading;
  assert.equal(JSON.stringify(f.convs), before);
  assert.deepEqual([f.seen, f.writes, f.progress, f.draws, f.canceled], [[], [], [], [], []]);

  f.openInboxConv("one");
  assert.equal(f.draws.at(-1).detail.msgs[0].text, "ahead");
  assert.equal(f.draws.at(-1).detail.conv.unread, 3);
  assert.equal(f.reads[1].path, "/api/inbox/conv?id=one", "opening reads it for real");
});

test("an unusable answer to a read ahead is not kept", async () => {
  const f = fixture();
  const failing = f.preloadInboxConv("one", new AbortController().signal);
  f.reads[0].resolve({ ...f.detail(0, "ahead"), history_unavailable: true });
  await assert.rejects(failing, "a failure, so that reading ahead pauses");
  for (const change of [{ conv: { id: "two" } }, { conv: undefined }]) {
    const reading = f.preloadInboxConv("one", new AbortController().signal);
    f.reads.at(-1).resolve({ ...f.detail(0, "ahead"), ...change });
    await reading;
    assert.equal(f.kept().size, 0);
  }
  const gone = new AbortController(), late = f.preloadInboxConv("one", gone.signal);
  gone.abort();
  f.reads.at(-1).resolve(f.detail(0, "late"));
  await late;
  assert.equal(f.kept().size, 0);
});

test("kept conversations are bounded by count and by size", async () => {
  const f = fixture(Array.from({ length: 40 }, (_, i) => "c" + i));
  const keep = async (i, text) => {
    const reading = f.preloadInboxConv("c" + i, new AbortController().signal);
    f.reads.at(-1).resolve(f.detail(i, text));
    await reading;
  };
  for (let i = 0; i < 40; i++) await keep(i, "short");
  assert.equal(f.kept().size, 30);
  assert.ok(!f.kept().has("c9") && f.kept().has("c39"));
  await keep(0, "x".repeat(3_000_000));
  await keep(1, "x".repeat(3_000_000));
  assert.deepEqual([...f.kept().keys()], ["c1"]);
});

test("someone reading the kept copy is not taken to the unread topic when the refresh lands", () => {
  const f = fixture();
  f.convs[0].unread = 2;
  f.openInboxConv("one");
  const list = messageList({ topic: true, top: 700 });
  list.querySelector = (selector) => (selector === "[data-unread-anchor]" ? list.children[0] : null);
  f.showMessages(list);
  f.placeInboxMessages(list, {}, { atBottom: false, position: { scrollTop: 700 } });
  assert.notEqual(list.scrollTop, 2388);
});

// Which read may mark the whole conversation read: the opening's own, at the first try, with messages in view.
for (const [late, settle] of [
  ["succeeds late", (f) => f.reads[0].resolve(f.detail(0, "late"))],
  ["times out", (f) => f.reads[0].reject(new DOMException("signal timed out", "TimeoutError"))],
]) {
  for (const order of ["after the new one", "before the new one"]) {
    test(`重试 gives up the first read: it ${late} ${order} and marks nothing read`, async () => {
      const f = fixture();
      const opening = f.openInboxConv("one");
      const retry = f.retryInboxConv();
      assert.equal(f.reads[0].options.signal.aborted, true, "the first request is cancelled");
      assert.equal(f.reads.length, 2);
      if (order.startsWith("before")) { settle(f); await opening; }
      f.reads[1].resolve(f.detail(0, "retried"));
      await retry;
      if (order.startsWith("after")) { settle(f); await opening; }
      await tick();
      assert.equal(f.detailNow().msgs[0].text, "retried");
      assert.equal(f.loadErrorNow(), "");
      assert.equal(f.reads.length, 2, "the first read is not tried again");
      assert.deepEqual(f.seen, []);
    });
  }
}

test("重试 twice keeps only the last read, and none of the three marks anything read", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one"), first = f.retryInboxConv(), second = f.retryInboxConv();
  assert.deepEqual(f.reads.map((r) => r.options.signal.aborted), [true, true, false]);
  f.reads[2].resolve(f.detail(0, "last"));
  assert.ok(await second);
  f.reads[1].resolve(f.detail(0, "first retry"));
  f.reads[0].resolve(f.detail(0, "opening"));
  assert.equal(await first, false);
  await opening;
  assert.equal(f.detailNow().msgs[0].text, "last");
  assert.deepEqual(f.seen, []);
});

test("leaving and coming back: only the read of the last opening marks it read", async () => {
  const f = fixture();
  const left = f.openInboxConv("one");
  f.openInboxConv("two");
  const back = f.openInboxConv("one");
  f.reads[0].resolve(f.detail(0, "of the first visit"));
  f.reads[1].resolve(f.detail(1, "of the other one"));
  await left;
  await tick();
  assert.deepEqual(f.seen, []);
  assert.equal(f.detailNow(), null);
  f.reads[2].resolve(f.detail(0, "current"));
  await back;
  assert.deepEqual(f.seen, ["one"]);
});

test("a read replaced by a newer one does not mark by what the newer one brought", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  const saved = f.setConv({ on: true });
  f.writes[0]({});
  await tick();
  f.reads[1].resolve(f.detail(0, "newer"));
  await saved;
  f.reads[0].resolve(f.detail(0, "older"));
  await opening;
  assert.equal(f.detailNow().msgs[0].text, "newer");
  assert.deepEqual(f.seen, []);
});

test("messages that land while the page is in the background count once the reader is back and they are read again", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  f.page.hidden = true;
  f.reads[0].resolve(f.detail(0, "landed unseen"));
  await opening;
  assert.deepEqual(f.seen, []);
  f.comeBack();
  assert.deepEqual(f.seen, []);
  f.reads[1].resolve(f.detail(0, "current"));
  await tick();
  assert.deepEqual(f.seen, ["one"]);
});

test("coming back to another conversation, or to a failing line, marks nothing", async () => {
  for (const then of ["left", "failed"]) {
    const f = fixture();
    const opening = f.openInboxConv("one");
    f.page.hidden = true;
    f.reads[0].resolve(f.detail(0, "landed unseen"));
    await opening;
    if (then === "left") f.openInboxConv("two");
    f.comeBack();
    f.reads[1].reject(new TypeError("Failed to fetch"));
    await tick();
    assert.deepEqual(f.seen, [], then);
  }
});

test("a copy read ahead never counts as read: not when the reader engages it, not when the refresh fails", async () => {
  const f = fixture();
  f.convs[0].unread = 2;
  const reading = f.preloadInboxConv("one", new AbortController().signal);
  f.reads[0].resolve(f.detail(0, "ahead"));
  await reading;
  const opening = f.openInboxConv("one", false, true);
  assert.equal(f.detailNow().msgs[0].text, "ahead");
  f.engageInboxPreview();
  assert.deepEqual(f.seen, []);
  f.reads[1].reject(Object.assign(new Error("bad gateway"), { status: 502 }));
  await opening;
  assert.deepEqual(f.seen, []);
});

test("a chat Duomu does not handle is kept for five minutes, read ahead or opened", async (t) => {
  const f = fixture();
  let now = 1_000_000;
  t.mock.method(Date, "now", () => now);
  f.convs[0].on = false;
  const ahead = f.preloadInboxConv("one", new AbortController().signal);
  f.reads[0].resolve(f.detail(0, "ahead"));
  await ahead;
  now += 5 * 60_000;
  const [first] = f.slowTimers.filter((timer) => timer.ms === 5 * 60_000);
  first.fn();
  assert.equal(f.kept().size, 0, "read ahead and never opened: gone too");

  const opening = f.openInboxConv("one");
  f.reads[1].resolve(f.detail(0, "opened"));
  await opening;
  f.closeInboxConv();
  now += 4 * 60_000;
  f.openInboxConv("one");
  assert.equal(f.detailNow().msgs[0].text, "opened", "shown at once on return");
  f.closeInboxConv();

  now += 60_000;
  const timers = f.slowTimers.filter((timer) => timer.ms === 5 * 60_000 && timer !== first);
  assert.equal(timers.length, 1, "one timer however many are kept");
  timers[0].fn();
  assert.equal(f.kept().size, 0, "gone from memory, not only from view");
});

test("a page frozen past the five minutes does not show the copy on return", async (t) => {
  const f = fixture();
  let now = 1_000_000;
  t.mock.method(Date, "now", () => now);
  f.convs[0].on = false;
  const opening = f.openInboxConv("one");
  f.reads[0].resolve(f.detail(0, "opened"));
  await opening;
  f.closeInboxConv();
  now += 5 * 60_000;
  f.openInboxConv("one");
  assert.equal(f.detailNow(), null);
  assert.equal(f.kept().size, 0);
});

test("an answer from before the switch was turned off is not kept", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  f.convs[0].on = false; // the list already knows
  f.reads[0].resolve({ ...f.detail(0, "before"), conv: { ...f.convs[0], on: true } });
  await opening;
  assert.equal(f.kept().size, 0);
});

test("switching a chat off drops what was kept and cancels what is under way", async () => {
  const f = fixture();
  f.openInboxConv("one");
  f.reads[0].resolve(f.detail(0, "history"));
  await f.loaded();
  assert.equal(f.kept().size, 1);
  void f.loadConv(); // the poll is reading it again
  const saved = f.setConv({ on: false });
  f.convs[0].on = false;
  f.writes[0]({});
  await tick();
  assert.equal(f.kept().size, 0, "at once");
  assert.equal(f.reads[1].options.signal.aborted, true);
  f.reads[1].resolve({ ...f.detail(0, "before the switch"), conv: { ...f.convs[0], on: true } });
  f.reads[2].resolve(f.detail(0, "after"));
  await saved;
  assert.equal(f.detailNow().msgs[0].text, "after");
  assert.equal(f.kept().get("one").detail.msgs[0].text, "after", "only what the reader has open now");
  assert.ok(f.dropped.length);
});

test("a list that says a chat is off, switched on another device, drops its kept copy", async () => {
  const f = fixture();
  for (const [i, id] of ["one", "two"].entries()) {
    f.openInboxConv(id);
    f.reads[i].resolve(f.detail(i, id));
    await f.loaded();
  }
  f.dropped.length = 0;
  f.forgetClosedInboxConvs([{ ...f.convs[0], on: false }, f.convs[1]]);
  assert.deepEqual([...f.kept().keys()], ["two"]);
  assert.deepEqual(f.dropped, [], "a list alone cancels nothing");
  assert.equal(f.stops.rechecked, 1, "what is being read ahead is held against the new list");
});

test("another Feishu account never sees, or gets handed, the copies of the one before", async () => {
  const f = fixture(["larkx:one", "larkx:two"]);
  const keep = async (i, text) => {
    f.openInboxConv(f.convs[i].id);
    f.reads.at(-1).resolve(f.detail(i, text));
    await f.loaded();
  };
  f.setAccount("A");
  await keep(0, "of A");
  f.openInboxConv("larkx:two");
  const late = f.preloadInboxConv("larkx:one", new AbortController().signal), lateRead = f.reads.at(-1), openRead = f.reads.at(-2);
  // The list says B before anything was cleared: the copy is checked when it is shown.
  f.setAccount("B");
  f.openInboxConv("larkx:one");
  assert.equal(f.detailNow(), null);
  assert.equal(f.draws.at(-1).detail, null);

  const reading = f.reads.at(-1);
  f.forgetInboxAccount(true);
  assert.equal(f.kept().size, 0);
  assert.ok(f.stops.n, "reads ahead are cancelled");
  assert.equal(reading.options.signal.aborted, true);
  for (const read of [lateRead, openRead, reading]) read.resolve(f.detail(0, "late, of A"));
  await late;
  await tick();
  assert.equal(f.kept().size, 0);
  assert.equal(f.detailNow(), null);
  assert.deepEqual(f.seen, ["larkx:one"], "only A's own opening counted");
});

test("signing out of Feishu clears what is kept but leaves the open chat on screen", async () => {
  const f = fixture(["larkx:one"]);
  f.setAccount("A");
  f.openInboxConv("larkx:one");
  f.reads[0].resolve(f.detail(0, "of A"));
  await f.loaded();
  f.forgetInboxAccount(false);
  assert.equal(f.kept().size, 0);
  assert.equal(f.detailNow().msgs[0].text, "of A");
});

test("while someone types, the answer waits off screen and marks nothing read until it is drawn", async () => {
  const f = fixture();
  const reading = f.preloadInboxConv("one", new AbortController().signal);
  f.reads[0].resolve(f.detail(0, "old"));
  await reading;
  f.convs[0].unread = 1;
  const opening = f.openInboxConv("one");
  f.page.typing = true;
  f.reads[1].resolve(f.detail(0, "new"));
  await opening;
  assert.deepEqual(f.seen, [], "the old copy is still on screen");
  f.page.typing = false;
  f.redraw();
  assert.deepEqual(f.seen, ["one"]);
});

test("leaving while the answer waits off screen marks nothing read", async () => {
  const f = fixture();
  const opening = f.openInboxConv("one");
  f.page.typing = true;
  f.reads[0].resolve(f.detail(0, "new"));
  await opening;
  f.closeInboxConv();
  f.page.typing = false;
  f.redraw();
  assert.deepEqual(f.seen, []);
});

test("opening gives up the reads ahead, and a late one cannot replace what the real read kept", async () => {
  const f = fixture();
  const gone = new AbortController();
  const ahead = f.preloadInboxConv("one", gone.signal);
  const stops = f.stops.n;
  const opening = f.openInboxConv("one");
  assert.ok(f.stops.n > stops);
  assert.deepEqual(f.dropped, ["one"]);
  gone.abort(); // what drop and stop do to it
  f.reads[1].resolve(f.detail(0, "real"));
  await opening;
  f.reads[0].resolve(f.detail(0, "late"));
  await ahead;
  assert.equal(f.kept().get("one").detail.msgs[0].text, "real");
});
