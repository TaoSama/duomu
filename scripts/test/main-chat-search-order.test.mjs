import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { test } from "node:test";

const readWeb = (name) => readFileSync(new URL("../../web/" + name, import.meta.url), "utf8");

function createHarness({ agents = [], workers = [], bookmarks = [], apiHandler }) {
  let lang = "zh";
  const dict = {
    "search.kindTask": ["任务", "Task"],
    "search.kindChat": ["会话", "Chat"],
    "search.taskOpen": ["会话打开中", "Session open"],
    "search.taskStatusArchived": ["已归档", "Archived"],
    "search.groupRecent": ["最近", "Recent"],
    "search.groupAllBookmarks": ["全部书签", "All bookmarks"],
    "chat.wstate.ended": ["已结束", "Ended"],
    "chat.you": ["你", "You"],
  };
  const statusLabels = {
    retrying: ["重试中", "Retrying"],
    error: ["运行出错", "Error"],
  };
  const DuomuI18n = {
    t(key) {
      const pair = dict[key];
      return pair ? pair[lang === "en" ? 1 : 0] : key;
    },
    setLang(next) { lang = next; },
  };
  const shared = {
    esc: (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;" }[c])),
    ico: (name) => `<svg data-ico="${name}"></svg>`,
    sepTime: (ms) => (lang === "en" ? `T:${ms}` : `时:${ms}`),
    fullTime: (ms) => `FULL:${ms}`,
    state: { agents },
    sup: { workers },
    STATUS_LABEL: new Proxy({}, {
      get: (_, key) => {
        const pair = statusLabels[String(key)];
        return pair ? pair[lang === "en" ? 1 : 0] : "";
      },
    }),
    liveWorkerPane: (w) => agents.find((a) => !a.hub && a.pane_id === w.pane_id && a.name === w.name) || null,
    workerStatus: (w, live) => w.recovery || live?.status || w.status || "idle",
    recoveryStatus: (st) => st === "retrying" || st === "error",
    parseBookmarkSearchQuery: (raw) => ctx.duomuBookmarks.parseSearchQuery(raw),
    matchBookmarksForSearch: (raw) => ctx.duomuBookmarks.matchSearch(bookmarks, raw),
    bookmarkSearchItemHTML: (b, _q, id) => `<button type="button" class="ss-item is-bm" id="${id}" role="option" data-bm-hit="${b.id}">${b.title}</button>`,
    searchGroupLabelHTML: (key) => `<div class="group-label" role="presentation">${DuomuI18n.t(key)}</div>`,
    api: async (url, opts) => apiHandler(url, opts),
  };
  let bindings;
  const ctx = {
    DuomuI18n,
    URLSearchParams,
    Date,
    Math,
    Number,
    String,
    Array,
    Set,
    Map,
    Object,
    duomuApp: {
      register(fn) {
        const gen = fn(shared);
        bindings = gen.next().value;
        gen.next();
      },
    },
  };
  ctx.globalThis = ctx;
  ctx.window = ctx;
  vm.runInNewContext(readWeb("time.js"), ctx);
  vm.runInNewContext(readWeb("transcript-search-model.js"), ctx);
  vm.runInNewContext(readWeb("search-task-query.js"), ctx);
  vm.runInNewContext(readWeb("bookmarks.js"), ctx);
  vm.runInNewContext(readWeb("app-main-chat-search.js"), ctx);
  return { bindings, DuomuI18n, shared };
}

test("keyword search interleaves tasks, chat sessions, and bookmarks strictly by descending timestamp", async () => {
  const t = (min) => new Date(Date.UTC(2026, 11, 24, 12, min, 0)).toISOString();
  const h = createHarness({
    agents: [
      { pane_id: "p1", name: "wk-new", topic: "新任务", status: "working" },
      { pane_id: "p2", name: "wk-old", topic: "旧任务", status: "idle" },
    ],
    workers: [
      { name: "wk-new", pane_id: "p1", searchable: true, created_at: t(10), report_at: t(40), recovery: "retrying" },
      { name: "wk-old", pane_id: "p2", searchable: true, created_at: t(20) },
    ],
    bookmarks: [
      { id: "bm1", title: "分页书签", content: "分页说明", created_at: Date.parse(t(35)), pinned: true },
    ],
    apiHandler: async () => ({
      results: [
        { id: "e50", role: "collie", at: t(50), snippet: "最新分页回复" },
        { id: "e30", role: "user", at: t(30), snippet: "中间分页提问" },
        { id: "e10", role: "collie", at: t(10), snippet: "较早分页回复" },
      ],
      total: 3,
      has_more: false,
      workers: [
        { name: "wk-new", title: "新任务", snippet: "分页修复", at: t(40), pane_id: "p1" },
        { name: "wk-old", title: "旧任务", snippet: "分页检查", at: t(20), pane_id: "p2" },
        { name: "wk-arch", title: "归档任务", snippet: "分页回归", at: t(5), history_id: "h1" },
      ],
    }),
  });

  const res = await h.bindings.searchMainChat("分页", "main", new AbortController().signal);
  assert.deepEqual(
    Array.from(res.hits, (item) => item.key),
    ["chat:e50", "task:#/p/p1", "bookmark:bm1", "chat:e30", "task:#/p/p2", "chat:e10", "task:#/h/h1"],
  );
  assert.equal(res.total, 7);
  assert.equal(res.hasMore, false);
});

test("browse mode mixes active tasks, archived tasks, bookmarks, and chat under one Recent heading without type blocks", async () => {
  const t = (min) => new Date(Date.UTC(2026, 11, 24, 12, min, 0)).toISOString();
  const h = createHarness({
    agents: [{ pane_id: "p1", name: "wk-live", topic: "进行中任务A", status: "working" }],
    workers: [{ name: "wk-live", pane_id: "p1", searchable: true, created_at: t(25) }],
    bookmarks: [
      { id: "bm-mid", title: "中间书签", content: "书签正文", created_at: Date.parse(t(37)), pinned: false },
      { id: "bm-old", title: "更早书签", content: "旧书签正文", created_at: Date.parse(t(5)), pinned: true },
    ],
    apiHandler: async () => ({
      results: [
        { id: "e40", role: "collie", at: t(40), snippet: "最新主对话" },
        { id: "e15", role: "user", at: t(15), snippet: "更早主对话" },
      ],
      total: 2,
      has_more: false,
      workers: [
        { name: "wk-arch", title: "刚归档任务", snippet: "归档摘要", at: t(35), history_id: "h9" },
        { name: "wk-live", title: "进行中任务A", snippet: "进行中摘要", at: t(25), pane_id: "p1" },
      ],
    }),
  });

  const res = await h.bindings.searchMainChat("", "main", new AbortController().signal);
  assert.deepEqual(
    Array.from(res.hits, (item) => item.key),
    ["chat:e40", "bookmark:bm-mid", "task:#/h/h9", "task:#/p/p1", "chat:e15", "bookmark:bm-old"],
  );
  assert.ok(res.hits.every((item) => item.group === "search.groupRecent"));

  const htmlZh = h.bindings.renderMainSearchHits(res.hits, "");
  assert.equal((htmlZh.match(/class="group-label"/g) || []).length, 1);
  assert.match(htmlZh, />最近<\/div>/);
  assert.match(htmlZh, /已归档 · 时:/);
  assert.match(htmlZh, /会话打开中 · 时:/);
  assert.match(htmlZh, /data-bm-hit="bm-mid"/);

  h.DuomuI18n.setLang("en");
  const htmlEn = h.bindings.renderMainSearchHits(res.hits, "");
  assert.equal((htmlEn.match(/class="group-label"/g) || []).length, 1);
  assert.match(htmlEn, />Recent<\/div>/);
  assert.match(htmlEn, />Task<\/span>/);
  assert.match(htmlEn, />Chat<\/span>/);
  assert.match(htmlEn, /Archived · T:/);
  assert.match(htmlEn, /Session open · T:/);
});

test("multi-page watermark merge preserves strict global descending order across pages", async () => {
  const iso = (sec) => new Date(Date.UTC(2026, 11, 24, 12, 0, sec)).toISOString();
  // Create 35 chat messages (sec 100..66) across two server pages (page1=30, page2=5).
  const allChats = Array.from({ length: 35 }, (_, idx) => {
    const sec = 100 - idx;
    return { id: `e${sec}`, role: "collie", at: iso(sec), snippet: `分页消息 ${sec}` };
  });
  const calls = [];
  const h = createHarness({
    agents: [
      { pane_id: "p-top", name: "wk-top", topic: "顶部任务", status: "working" },
      { pane_id: "p-mid", name: "wk-mid", topic: "中段任务", status: "working" },
      { pane_id: "p-old", name: "wk-old", topic: "底部任务", status: "idle" },
    ],
    workers: [
      { name: "wk-top", pane_id: "p-top", searchable: true, created_at: iso(95) },
      { name: "wk-mid", pane_id: "p-mid", searchable: true, created_at: iso(68) },
      { name: "wk-old", pane_id: "p-old", searchable: true, created_at: iso(20) },
    ],
    bookmarks: [
      { id: "bm-p1", title: "分页书签1", content: "分页", created_at: Date.parse(iso(85)) },
      { id: "bm-p2", title: "分页书签2", content: "分页", created_at: Date.parse(iso(67)) },
    ],
    apiHandler: async (url) => {
      calls.push(url);
      const u = new URL(url, "http://test.local");
      const cursor = Number(u.searchParams.get("cursor") || "0");
      const limit = Number(u.searchParams.get("limit") || "30");
      const slice = allChats.slice(cursor, cursor + limit);
      const hasMore = cursor + limit < allChats.length;
      return {
        results: slice,
        total: allChats.length,
        has_more: hasMore,
        next_cursor: hasMore ? String(cursor + limit) : "",
        workers: u.searchParams.get("workers") === "1" ? [
          { name: "wk-top", title: "顶部任务", snippet: "分页", at: iso(95), pane_id: "p-top" },
          { name: "wk-mid", title: "中段任务", snippet: "分页", at: iso(68), pane_id: "p-mid" },
          { name: "wk-old", title: "底部任务", snippet: "分页", at: iso(20), pane_id: "p-old" },
        ] : [],
      };
    },
  });

  const sig = new AbortController().signal;
  const page1 = await h.bindings.searchMainChat("分页", "main", sig);
  assert.equal(page1.hits.length, 30);
  assert.equal(page1.hasMore, true);
  assert.equal(page1.total, 40);
  // Tasks/bookmarks older than page1 chat watermark (iso(71)) must be deferred to page 2.
  assert.ok(page1.hits.some((x) => x.key === "task:#/p/p-top"));
  assert.ok(page1.hits.some((x) => x.key === "bookmark:bm-p1"));
  assert.ok(!page1.hits.some((x) => x.key === "task:#/p/p-mid"));
  assert.ok(!page1.hits.some((x) => x.key === "task:#/p/p-old"));

  const page2 = await h.bindings.searchMainChat("分页", "main", sig, page1.cursor);
  assert.equal(page2.hasMore, false);
  assert.equal(page2.total, 40);

  const combined = [...page1.hits, ...page2.hits];
  assert.equal(combined.length, 40);
  assert.equal(new Set(combined.map((x) => x.key)).size, 40);

  // Verify strict global reverse-chronological monotonicity across the full combined list.
  const times = combined.map((item) => Date.parse(item.bookmark ? new Date(item.bookmark.created_at).toISOString() : item.at));
  for (let i = 1; i < times.length; i++) {
    assert.ok(times[i - 1] >= times[i], `out of order at ${i}: ${times[i - 1]} < ${times[i]}`);
  }
  assert.equal(combined.at(-1).key, "task:#/p/p-old");
  assert.equal(calls.length, 2);
  assert.doesNotMatch(calls[1], /workers=1/, "continuation page should not rescan workers");
});

test("missing, invalid, and Go zero timestamps sink cleanly to the bottom with deterministic tie-breaking", async () => {
  const valid = new Date(Date.UTC(2026, 11, 24, 12, 0, 0)).toISOString();
  const h = createHarness({
    agents: [
      { pane_id: "p-gozero", name: "wk-gozero", topic: "Go零值时间", status: "idle" },
      { pane_id: "p-tie", name: "wk-tie", topic: "同时间任务", status: "working" },
    ],
    workers: [
      { name: "wk-gozero", pane_id: "p-gozero", searchable: true, created_at: "0001-01-01T00:00:00Z" },
      { name: "wk-tie", pane_id: "p-tie", searchable: true, created_at: valid },
    ],
    apiHandler: async () => ({
      results: [
        { id: "e9", role: "user", at: valid, snippet: "同时间消息9" },
        { id: "e12", role: "collie", at: valid, snippet: "同时间消息12" },
        { id: "e1", role: "user", at: "", snippet: "空时间消息" },
      ],
      total: 3,
      has_more: false,
      workers: [
        { name: "wk-gozero", title: "Go零值时间", snippet: "测试", at: "0001-01-01T00:00:00Z", pane_id: "p-gozero" },
        { name: "wk-tie", title: "同时间任务", snippet: "测试", at: valid, pane_id: "p-tie" },
      ],
    }),
  });

  const res = await h.bindings.searchMainChat("测试", "main", new AbortController().signal);
  // First 3 have valid timestamp; among equal timestamps chat e12 precedes e9; zero/empty timestamps come last.
  const keys = Array.from(res.hits, (item) => item.key);
  assert.deepEqual(keys.slice(0, 3).sort(), ["chat:e12", "chat:e9", "task:#/p/p-tie"]);
  assert.ok(keys.indexOf("chat:e12") < keys.indexOf("chat:e9"), "higher entry ID precedes lower on equal timestamp");
  assert.deepEqual(keys.slice(3).sort(), ["chat:e1", "task:#/p/p-gozero"]);

  // Zero/Go-zero timestamps must not render bogus year 0001 or trailing separator.
  const html = h.bindings.renderMainSearchHits(res.hits, "测试");
  assert.doesNotMatch(html, /0001/);
  assert.match(html, /<span class="ss-when">会话打开中<\/span>/);

  // Preview `who` getter reflects live language switching.
  const taskHit = res.hits.find((item) => item.key === "task:#/p/p-tie");
  const preview = await h.bindings.loadMainSearchPreview(taskHit, 3, 3, new AbortController().signal);
  assert.equal(preview.items[0].who, "会话打开中");
  h.DuomuI18n.setLang("en");
  assert.equal(preview.items[0].who, "Session open");
});

test("cross-page merge uses (time, tieKey) cursor so equal-timestamp non-chat items do not jump ahead of next-page chat", async () => {
  const sameTs = new Date(Date.UTC(2026, 11, 24, 12, 0, 0)).toISOString();
  const newerTs = new Date(Date.UTC(2026, 11, 24, 12, 1, 0)).toISOString();
  // Server returns only 2 items on page 1 (< pageSize 30) with has_more=true, ending at e100 (sameTs).
  // Page 2 returns e99 (sameTs, tieKey "chat:...99" > "bookmark:bm-tie").
  // Because the merge cursor compares (time, tieKey) rather than scalar time alone,
  // bm-tie must stay held until page 2 so global order stays [e200, e100, e99, bm-tie].
  const p1Chats = [
    { id: "e200", role: "collie", at: newerTs, snippet: "分页 200" },
    { id: "e100", role: "collie", at: sameTs, snippet: "分页边界100" },
  ];
  const p2Chats = [{ id: "e99", role: "collie", at: sameTs, snippet: "分页边界99" }];

  const requestedURLs = [];
  const h = createHarness({
    bookmarks: [
      { id: "bm-tie", title: "同毫秒书签", content: "分页边界", created_at: Date.parse(sameTs) },
    ],
    apiHandler: async (url) => {
      requestedURLs.push(url);
      const u = new URL(url, "http://test.local");
      if (!u.searchParams.get("cursor")) {
        return { results: p1Chats, total: 3, has_more: true, next_cursor: "c2", workers: [] };
      }
      return { results: p2Chats, total: 3, has_more: false, next_cursor: "", workers: [] };
    },
  });

  const sig = new AbortController().signal;
  const page1 = await h.bindings.searchMainChat("分页", "main", sig);
  assert.deepEqual(Array.from(page1.hits, (x) => x.key), ["chat:e200", "chat:e100"]);
  assert.equal(page1.hasMore, true);

  const page2 = await h.bindings.searchMainChat("分页", "main", sig, page1.cursor);
  assert.deepEqual(Array.from(page2.hits, (x) => x.key), ["chat:e99", "bookmark:bm-tie"]);
  assert.equal(page2.hasMore, false);

  // Also verify status-prefixed query forwards task_status to backend before truncation.
  await h.bindings.searchMainChat("已归档 分页", "main", sig);
  const statusURL = new URL(requestedURLs.at(-1), "http://test.local");
  assert.equal(statusURL.searchParams.get("task_status"), "history");
  assert.equal(statusURL.searchParams.get("task_q"), "分页");
});

test("same-millisecond sub-ms timestamps preserve exact nanosecond ordering across tasks, chats, and page boundaries", async () => {
  const ts900 = "2026-12-24T14:00:00.000900Z";
  const ts600 = "2026-12-24T14:00:00.000600Z";
  const ts500 = "2026-12-24T14:00:00.000500Z";
  const ts100 = "2026-12-24T14:00:00.000100Z";

  const h = createHarness({
    agents: [
      { pane_id: "p-older", name: "wk-older", topic: "微秒较旧任务", status: "working" },
      { pane_id: "p-newer", name: "wk-newer", topic: "微秒较新任务", status: "working" },
    ],
    workers: [
      { name: "wk-older", pane_id: "p-older", searchable: true, created_at: ts100 },
      { name: "wk-newer", pane_id: "p-newer", searchable: true, created_at: ts600 },
    ],
    apiHandler: async (url) => {
      const u = new URL(url, "http://test.local");
      if (!u.searchParams.get("cursor")) {
        return {
          results: [{ id: "e1", role: "user", at: ts900, snippet: "微秒会话900" }],
          total: 2,
          has_more: true,
          next_cursor: "p2",
          workers: [
            { name: "wk-newer", title: "微秒较新任务", snippet: "微秒任务600", at: ts600, pane_id: "p-newer" },
            { name: "wk-older", title: "微秒较旧任务", snippet: "微秒任务100", at: ts100, pane_id: "p-older" },
          ],
        };
      }
      return {
        results: [{ id: "e2", role: "collie", at: ts500, snippet: "微秒会话500" }],
        total: 2,
        has_more: false,
        next_cursor: "",
        workers: [],
      };
    },
  });

  const sig = new AbortController().signal;
  // Page 1 floor is chat e1 (+900µs): both tasks (+600µs and +100µs) are older than +900µs,
  // so neither may leap ahead of page 1 chat e1 or page 2 chat e2 (+500µs for +100µs task).
  const page1 = await h.bindings.searchMainChat("微秒", "main", sig);
  assert.deepEqual(Array.from(page1.hits, (x) => x.key), ["chat:e1"]);
  assert.equal(page1.hasMore, true);

  const page2 = await h.bindings.searchMainChat("微秒", "main", sig, page1.cursor);
  assert.deepEqual(
    Array.from(page2.hits, (x) => x.key),
    ["task:#/p/p-newer", "chat:e2", "task:#/p/p-older"],
  );
  assert.equal(page2.hasMore, false);
});
