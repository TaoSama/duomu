/* Demo-only fixture for the knowledge base.
   It wraps the fake EventSource and fetch so the browser-only demo can show
   populated KB views without a hub. Every record here is made-up mock data
   and mirrors a state the real API can legally produce. */
(() => {
  "use strict";
  let demoStream;
  const BaseES = window.EventSource;
  if (BaseES?.prototype?.emit) {
    const origEmit = BaseES.prototype.emit;
    BaseES.prototype.emit = function (type, data) {
      if (type === "super" && data && typeof data === "object") {
        demoStream = this;
        Object.assign(data, kbFrame());
      }
      return origEmit.call(this, type, data);
    };
  }

  const mockEntries = [
    { object_id: "proj-atlas", kind: "project", path: "projects/proj-atlas", title: "Atlas 导航重构", parent_id: "", status: "active", revision: 4, private: false, pinned: true, updated_at: 1733700000, last_seen_at: 1733700000 },
    { object_id: "proj-borealis", kind: "project", path: "projects/proj-borealis", title: "Borealis 数据看板", parent_id: "", status: "active", revision: 2, private: false, updated_at: 1733600000, last_seen_at: 1733600000 },
    { object_id: "topic-fade-rule", kind: "topic", path: "topics/topic-fade-rule", title: "60 天淡出规则", parent_id: "proj-atlas", status: "active", revision: 1, private: false, updated_at: 1733500000, last_seen_at: 1733500000 },
    { object_id: "chat-weekly", kind: "chat", path: "chats/chat-weekly", title: "周会纪要会话", parent_id: "proj-borealis", status: "active", revision: 1, private: true, updated_at: 1733400000, last_seen_at: 1733400000 },
    { object_id: "person-lin", kind: "person", path: "people/person-lin", title: "林·项目对接人", parent_id: "", status: "fading", revision: 3, private: false, updated_at: 1730000000, last_seen_at: 1730000000 },
    { object_id: "doc-spec", kind: "doc", path: "docs/doc-spec", title: "采集规则设计文档", parent_id: "proj-atlas", status: "active", revision: 1, private: true, updated_at: 1733300000, last_seen_at: 1733300000 },
  ];

  const mockTrash = [
    { object_id: "topic-archived", kind: "topic", path: "topics/topic-archived", title: "已归档的旧主题", parent_id: "", status: "trashed", revision: 2, private: false, updated_at: 1729000000, last_seen_at: 1729000000, deleted_at: 1729100000 },
  ];

  const mockTree = {
    "proj-atlas": ["topic-fade-rule", "doc-spec"],
    "proj-borealis": ["chat-weekly"],
  };
  const mockNodes = mockEntries.map((e) => ({ id: e.object_id, kind: e.kind, title: e.title, parent_id: e.parent_id }));

  // Raw archives carry what the hub resolves provenance to: chats point at a
  // conversation the demo inbox really has (scripts/demo/demo.js), docs at a
  // demo workbench module; derived kinds trace back to the chat lines.
  const mockConv = { id: "larkx:oc_7", ext: "larkx", chat: "oc_7", label: "飞书", name: "数据库值班群", kind: "group" };
  const mockLines = [
    { id: "d2", at: "2024-12-09T23:12:00+08:00", sender: "u-wang", sender_name: "王五", text: "昨晚 23:10 数据库连接池告警，我先看下监控" },
    { id: "d4", at: "2024-12-10T00:20:00+08:00", sender: "u-li", sender_name: "李四", text: "复盘记录", view: { kind: "post", title: "复盘记录", nodes: [
      { kind: "paragraph", children: [{ kind: "text", text: "复盘要点", tone: "bold" }] },
      { kind: "quote", children: [{ kind: "paragraph", children: [{ kind: "text", text: "恢复时间已更新。" }] }] },
      { kind: "paragraph", children: [{ kind: "link", text: "记录", url: "https://example.com/review" }] },
    ] } },
  ];
  const mockModule = { id: "books", title: "读书", icon: "📚", kind: "web" };
  function mockProvenance(entry) {
    if (entry.kind === "doc") return [{ source: "wb:books", ref: "books", locator: "snap-demo", module: mockModule }];
    return mockLines.map((msg) => ({ source: "ext:larkx", ref: mockConv.id, locator: msg.id, conv: mockConv, msg: { ...msg, conv: mockConv.id } }));
  }

  const kbJSON = (obj) => new Response(JSON.stringify(obj), { status: 200, headers: { "Content-Type": "application/json" } });
  const mockSettings = { enabled: true, version: 1, auto_fade: true, provider_id: "", model: "", machine: "" };
  let mockGroup = { enabled: false, version: 1, block: [{ text: "示例项目", mention: true }, { text: "示例项目周会群" }] };
  let mockDepartments = { digest: "demo-now", count: 2, at: "2026-12-01T10:00:00Z", proposed: { at: "2026-12-29T10:00:00Z", count: 3, added: ["示例公司-研发中心-测试组"], removed: [], digest: "demo" } };
  let mockRules = {
    version: 0,
    chat_layers: [["mentions", "mine"], ["dm"], ["group"], ["bot"], ["official"], ["muted"], ["topic_group"], ["collapsed"], ["done"]],
    doc_layers: [["mentions", "comment_mentions"], ["authored"], ["viewed"]],
    chat_rules: {
      mentions: { enabled: true, include_all: true }, mine: { enabled: true, context: 50 },
      dm: { enabled: true }, group: { enabled: false }, bot: { enabled: false },
      official: { enabled: false }, muted: { enabled: false }, topic_group: { enabled: false },
      collapsed: { enabled: false }, done: { enabled: false },
    },
    doc_rules: { mentions: { enabled: true }, comment_mentions: { enabled: true }, authored: { enabled: true }, viewed: { enabled: true } },
    overrides: [],
    retention: { text_days: 365, attachment_days: 30 },
  };
  const demoFetch = window.fetch.bind(window);
  const kbFrame = () => ({ kb: mockSettings.enabled, kb_status: mockSettings.enabled ? "on" : "off", kb_rev: mockSettings.version });
  // Topic points for the knowledge map, as GET /api/kb/map serves them.
  const pt = (id, path, kind, text, extra = {}) => ({ id, path, kind, text, sources: [{ kind: "chat", id: "chat-weekly" }], ...extra });
  const mockMap = { topics: [
    { id: "topic-fade-rule", name: "60 天淡出规则", updated_at: 1733500000, links: [{ kind: "chat", id: "chat-weekly", name: "周会纪要会话" }], points: [
      pt("f1", ["判定"], "concept", "超过 60 天未再出现的档案进入淡出", { when: "2026-12-02" }),
      pt("f2", ["判定"], "decision", "置顶档案不淡出", { why: "置顶表示人工确认长期有用" }),
      pt("f3", ["恢复"], "practice", "淡出档案再次被提及时自动恢复"),
      pt("f4", ["恢复"], "pitfall", "恢复后要重算更新时间", { why: "否则会马上再次淡出" }),
      pt("f5", [], "question", "淡出天数是否按主题区分"),
    ] },
    { id: "topic-nav", name: "导航折叠", updated_at: 1733450000, links: [{ kind: "chat", id: "chat-weekly", name: "周会纪要会话" }], points: [
      pt("n1", ["状态保存"], "practice", "折叠状态保存到本地，下次打开时恢复"),
      pt("n2", ["状态保存"], "fact", "每台设备单独记住"),
      pt("n3", ["手机"], "decision", "手机默认全部收起", { why: "首屏放不下展开的分组" }),
      pt("n4", ["手机", "手势"], "pitfall", "横滑和返回手势冲突"),
    ] },
    { id: "topic-board", name: "看板指标", updated_at: 1733400000, links: [], points: [
      pt("b1", ["口径"], "fact", "活跃按 7 天内有提交计算", { sources: [] }),
      pt("b2", ["口径"], "question", "是否排除机器人账号", { sources: [] }),
      pt("b3", ["刷新"], "practice", "整点刷新，失败时保留上次结果", { sources: [] }),
    ] },
    { id: "topic-rules", name: "采集规则", updated_at: 1733300000, links: [], points: [
      pt("r1", [], "concept", "规则按层从上到下匹配", { sources: [] }),
      pt("r2", [], "fact", "免打扰的群默认不采集", { sources: [] }),
    ] },
  ] };

  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const p = url.pathname;
    if (p === "/api/super") {
      const res = await demoFetch(input, init);
      const data = await res.clone().json();
      return kbJSON(Object.assign(data, kbFrame()));
    }
    if (p === "/api/ext" || (p === "/api/ext/kb" && init?.method === "POST")) {
      const bundle = await (await demoFetch("/api/ext")).json();
      const view = bundle.extensions.find((ext) => ext.manifest.id === "kb");
      if (p === "/api/ext/kb") {
        mockSettings.enabled = JSON.parse(init.body).enabled;
        mockSettings.version++;
        const frame = await (await demoFetch("/api/super")).json();
        demoStream?.emit("super", frame);
      }
      view.setting = { id: "kb", enabled: mockSettings.enabled, machine: mockSettings.machine };
      view.status = { state: mockSettings.enabled ? "ok" : "off", detail: { phase: kbFrame().kb_status } };
      return kbJSON(p === "/api/ext" ? bundle : { view, setting: view.setting });
    }
    if (p === "/api/super/kb/settings" || p === "/api/super/kb/model" || p === "/api/super/kb/machine") {
      if (init?.method === "POST") Object.assign(mockSettings, JSON.parse(init.body), { version: mockSettings.version + 1 });
      const { machines } = await (await demoFetch("/api/ext/small-model/providers")).json();
      return kbJSON({ settings: mockSettings, machines, status: kbFrame().kb_status, status_error: "", rev: mockSettings.version,
        placement: { machine: mockSettings.machine, state: "ready" },
        generation: { state: !mockSettings.enabled ? "paused" : mockSettings.model ? "ready" : "unbound" } });
    }
    if (p === "/api/super/kb/group") {
      if (init?.method === "POST") mockGroup = { ...JSON.parse(init.body), version: mockGroup.version + 1 };
      return kbJSON(mockGroup);
    }
    if (p === "/api/super/asker-departments") {
      if (init?.method === "POST") mockDepartments = { count: 3, at: "2026-12-30T10:00:00Z" };
      return kbJSON(mockDepartments);
    }
    if (p === "/api/super/kb/retry") {
      return kbJSON({ settings: { enabled: true, version: 1, auto_fade: true }, status: "starting", rev: 2 });
    }
    if (p === "/api/super/kb/rules") {
      if (init?.method === "POST") {
        const { kb_rules } = JSON.parse(init.body);
        mockRules = { ...kb_rules, version: mockRules.version + 1 };
      }
      return kbJSON({ kb_rules: mockRules });
    }
    if (p === "/api/kb/overview") {
      if (url.searchParams.get("fault") === "1") {
        return new Response(JSON.stringify({ error: "boom" }), { status: 500, headers: { "Content-Type": "application/json" } });
      }
      return kbJSON({ status: "on", rev: 1, projects: 2, topics: 1, fading: 1, last_run_at: null });
    }
    if (p === "/api/kb/entries") {
      const kind = url.searchParams.get("kind");
      const entries = kind ? mockEntries.filter((e) => e.kind === kind) : mockEntries;
      return kbJSON({ entries });
    }
    if (p === "/api/kb/search") {
      const q = (url.searchParams.get("q") || "").toLowerCase();
      const results = mockEntries
        .filter((e) => !q || e.title.toLowerCase().includes(q))
        .map((e) => ({ id: e.object_id, kind: e.kind, title: e.title, snippet: `mock snippet mentioning ${q || e.title}`, source: "demo", updated_at: e.updated_at }));
      return kbJSON({ query: q, results, scope: url.searchParams.get("scope") === "public" ? "public" : "all" });
    }
    if (p === "/api/kb/map") return kbJSON(mockMap);
    if (p === "/api/kb/tree") return kbJSON({ tree: mockTree, nodes: mockNodes });
    if (p === "/api/kb/trash" && init?.method === "POST") return kbJSON({ ok: true });
    if (p === "/api/kb/trash") return kbJSON({ entries: mockTrash });
    if (p === "/api/kb/trash/restore") return kbJSON({ ok: true });
    if (p === "/api/kb/entries/private") return kbJSON({ ok: true });
    if (p === "/api/kb/projects/parent") return kbJSON({ ok: true });
    if (p === "/api/kb/links/exclude" || p === "/api/kb/links/reallow") return kbJSON({ ok: true });
    if (p === "/api/kb/entries/promote") {
      const promoted = {
        object_id: "topic-derived-demo", kind: "topic", path: "topics/topic-derived-demo.md",
        title: "派生知识主题", parent_id: "", status: "active", revision: 1, private: true,
        updated_at: Math.floor(Date.now() / 1000), last_seen_at: Math.floor(Date.now() / 1000),
      };
      if (!mockEntries.some((e) => e.object_id === promoted.object_id)) mockEntries.push(promoted);
      return kbJSON({ ok: true, entry: promoted });
    }
    if (p.startsWith("/api/kb/entries/") && p.endsWith("/sources")) {
      const id = p.split("/")[4];
      const sources = (mockTree[id] || []).map((source) => mockNodes.find((node) => node.id === source))
        .filter((node) => node && ["chat", "doc"].includes(node.kind));
      return kbJSON({ sources });
    }
    if (p.startsWith("/api/kb/entries/") && p.endsWith("/material")) {
      return kbJSON({ material: "导航设计讨论记录：折叠状态保存到本地，下次打开时恢复。" });
    }
    if (p.startsWith("/api/kb/entries/") && p.endsWith("/summary")) {
      return kbJSON({ object_id: p.split("/")[4], summary: "# 摘要\n\n这是演示用的物化摘要正文。\n" });
    }
    if (p.startsWith("/api/kb/entries/")) {
      const id = decodeURIComponent(p.split("/").pop());
      const entry = mockEntries.find((e) => e.object_id === id);
      return entry
        ? kbJSON({ entry, provenance: mockProvenance(entry), links: [] })
        : new Response(JSON.stringify({ error: "not found" }), { status: 404, headers: { "Content-Type": "application/json" } });
    }
    return demoFetch(input, init);
  };
})();
