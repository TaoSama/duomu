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
  let mockGroup = {
    enabled: false,
    version: 1,
    takeover: 0,
    allowed: 1842,
    blocked: 618,
    pending: 0,
    block: [
      { text: "示例项目-春雷", mention: true },
      { text: "示例代号-北极星", mention: true },
      { text: "示例活动-年度峰会", mention: true },
      { text: "年度绩效", mention: true },
      { text: "薪资方案", mention: true },
      { text: "晋升评审", mention: true },
      { text: "内审报告", mention: true },
      { text: "安全演练-甲", mention: true },
      { text: "安全演练-乙", mention: true },
      { text: "压测基线-示例", mention: true },
      { text: "客户账号清单", mention: true },
      { text: "测试密钥", mention: true },
      { text: "权限审批单", mention: true },
      { text: "示例合作方-蓝鲸", mention: true },
      { text: "示例硬件-原型机", mention: true },
      { text: "未发布机型-M9", mention: true },
      { text: "组织调整", mention: true },
      { text: "人员编制", mention: true },
      { text: "示例项目-春雷周会群" },
      { text: "示例项目-北极星核心群" },
      { text: "示例安全评审文档" },
      { text: "7310000000000001001 示例保密项目群" },
      { text: "https://example.feishu.cn/docx/SampleDocToken01 示例架构评审" },
      { text: "示例架构师同步群" },
      { text: "示例研发效能复盘" },
      { text: "示例灰度发布群" },
      { text: "示例客户反馈汇总" },
      { text: "示例硬件调试记录" },
      { text: "示例成本核算表" },
      { text: "7310000000000001002 示例内部同步群" },
      { text: "示例外包管理文档" },
      { text: "示例季度复盘主题" },
    ],
  };
  const mockDeptList = (() => {
    const groups = [
      ["终端系统部", ["内核与驱动组", "图形渲染组", "窗口合成组", "音频引擎组", "电源与功耗组", "安全沙箱组", "启动优化组", "文件系统组", "网络协议栈组", "蓝牙与连接组", "传感器框架组", "编译工具链组", "系统升级组", "崩溃诊断组", "测试平台组", "内存管理组", "调度器优化组", "外设适配组", "相机管线组", "显示调优组"]],
      ["终端应用部", ["桌面与启动器组", "通知中心组", "系统设置组", "输入法组", "文件管理组", "多端协同组", "投屏服务组", "主题引擎组", "无障碍体验组", "国际化适配组", "应用商店组", "系统日历组", "媒体播放组", "隐私权限组", "快捷指令组", "锁屏组件组"]],
      ["空间交互部", ["手势识别组", "眼动追踪组", "空间定位组", "场景重建组", "光学标定组", "渲染管线组", "低延迟串流组", "空间音频组", "交互框架组", "仿真测试组", "算法加速组", "姿态融合组", "标定工具组", "材质引擎组", "物理模拟组", "开发者套件组"]],
      ["基础架构部", ["端云同步组", "账号与鉴权组", "配置中心组", "日志采集组", "灰度发布组", "监控告警组", "存储引擎组", "消息总线组", "网关路由组", "构建流水线组", "容器编排组", "容灾演练组", "边缘加速组", "数据校验组", "压测平台组", "研发工具组"]],
      ["硬件工程部", ["主板设计组", "射频天线组", "结构热设计组", "声学测试组", "光学模组组", "电池管理组", "产线自动化组", "可靠性实验室", "器件选型组", "固件开发组", "EMC 合规组", "封装工艺组", "样机试产组", "质量追溯组", "散热仿真组", "接口规范组"]],
      ["智能体验部", ["端侧推理组", "语音唤醒组", "语义检索组", "摘要生成组", "意图路由组", "评测基准组", "数据脱敏组", "多模态理解组", "知识抽取组", "提示词工程组", "效果观测组", "安全护栏组", "上下文管理组", "插件框架组", "响应优化组", "缓存加速组"]],
      ["产品与设计部", ["系统交互设计", "视觉规范组", "动效设计组", "用户研究组", "开发者文档组", "版本规划组", "体验度量组", "生态合作组", "需求管理组", "发布运营组", "反馈分诊组", "设计系统组", "可用性测试组", "本地化文案组", "技术写作组", "标准合规组"]],
    ];
    const out = [];
    for (const [dept, teams] of groups) {
      for (const team of teams) {
        if (out.length < 116) out.push(`示例组织 / ${dept} / ${team}`);
      }
    }
    return out;
  })();
  let mockDepartments = {
    digest: "demo-now",
    count: mockDeptList.length,
    at: "2026-12-01T10:00:00Z",
    departments: [...mockDeptList],
  };
  const mockGroupInspectItems = [
    { ref: "point:1", kind: "topic", title: "终端渲染管线优化方案", source: "示例渲染技术群", status: "allowed", reason: "" },
    { ref: "doc:2", kind: "doc", title: "示例设备端身份校验接入指南", source: "示例平台文档", status: "allowed", reason: "" },
    { ref: "log:3", kind: "project", title: "示例项目-春雷里程碑同步", source: "示例项目-春雷周会群", status: "blocked", reason: "在不给的名单里" },
    { ref: "point:4", kind: "topic", title: "示例研发效能周报（第 12 周）", source: "示例研发同步群", status: "blocked", reason: "模型不给：对人的评价" },
    { ref: "doc:5", kind: "doc", title: "示例硬件-原型机功耗测试", source: "示例硬件调试记录", status: "blocked", reason: "在不给的名单里" },
    { ref: "log:6", kind: "project", title: "示例保密项目群进展摘要", source: "示例保密项目群", status: "blocked", reason: "来自保密群或保密项目" },
  ];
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
      if (init?.method === "POST") {
        const body = JSON.parse(init.body);
        if (body.version !== mockGroup.version || body.departments !== mockDepartments.digest) {
          return new Response(JSON.stringify({ error: "changed", code: "changed" }), { status: 409, headers: { "Content-Type": "application/json" } });
        }
        const sameBlock = JSON.stringify(body.block || []) === JSON.stringify(mockGroup.block || []);
        if (body.enabled && mockGroup.pending !== 0) {
          return new Response(JSON.stringify({ error: "pending", code: "pending" }), { status: 409, headers: { "Content-Type": "application/json" } });
        }
        if (!sameBlock && (mockGroup.enabled || body.enabled)) {
          return new Response(JSON.stringify({ error: "turn off first", code: "enabled" }), { status: 409, headers: { "Content-Type": "application/json" } });
        }
        mockGroup = {
          ...mockGroup,
          ...body,
          version: sameBlock && body.enabled === mockGroup.enabled ? mockGroup.version : mockGroup.version + 1,
          allowed: sameBlock ? mockGroup.allowed : null,
          blocked: sameBlock ? mockGroup.blocked : null,
          pending: sameBlock ? mockGroup.pending : null,
        };
      } else if (mockGroup.pending === null && mockGroup.block?.length) {
        // First poll after saving a new list transitions from "not counted yet" to counting/re-checking progress.
        mockGroup = { ...mockGroup, allowed: 1502, blocked: 618, pending: 340 };
      }
      return kbJSON(mockGroup);
    }
    if (p === "/api/super/kb/group/inspect") {
      const q = (url.searchParams.get("q") || "").trim().toLowerCase();
      const items = mockGroupInspectItems.filter((it) => !q || `${it.title} ${it.source} ${it.reason}`.toLowerCase().includes(q));
      return kbJSON({ items, allowed: mockGroup.allowed, blocked: mockGroup.blocked, pending: mockGroup.pending });
    }
    if (p === "/api/super/asker-departments") {
      if (init?.method === "POST") {
        const body = JSON.parse(init.body);
        if (Array.isArray(body.departments)) {
          if (body.digest !== mockDepartments.digest) {
            return new Response(JSON.stringify({ error: "changed", code: "changed" }), { status: 409, headers: { "Content-Type": "application/json" } });
          }
          const uniq = [...new Set(body.departments.map((s) => String(s).trim()).filter(Boolean))].sort();
          mockDepartments = { digest: "demo-" + Date.now(), count: uniq.length, at: "2026-12-30T10:00:00Z", departments: uniq };
        } else {
          mockDepartments = { digest: "demo-confirmed", count: mockDepartments.departments.length, at: "2026-12-30T10:00:00Z", departments: mockDepartments.departments };
        }
      }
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
