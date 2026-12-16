# 书签（Bookmarks）

书签用于保存人在主会话（`chat:main`）里值得反复回看的整条消息或划词摘录，落盘在 hub 的 `herd.db`（`bookmarks` 表），通过 SSE 事件 `bookmarks-version` 在多设备浏览器之间同步。

## 隐私与访问边界

- **仅对人的浏览器（Web/PWA）开放**：`GET /api/super/bookmarks`、`POST /api/super/bookmarks`、`POST /api/super/bookmarks/{id}`、`POST /api/super/bookmarks/{id}/delete` 由 `authorizeBookmarks`（`internal/duomu/bookmarks.go`）鉴权。
- 放行条件：
  1. 配对设备且 `device.Kind == "browser"`；
  2. 或 master token 且来自同源浏览器 Cookie（`requestTokenCookie` 且 `cookieAllowed`）。
- 一律返回 **403 Forbidden**：带 `X-Duomu-Pane` / `X-Collie-Pane` 头的 Agent 请求、使用 `Authorization: Bearer` 的 CLI/脚本 master token 请求、以及 `Kind != "browser"` 的 node/machine 配对设备。
- 书签不写入 `super` 快照、不进 FTS 索引、不提供 Agent CLI 子命令、不注入 Router/Worker 提示词；SSE 仅推送递增版本号 `bookmarks-version`（不推正文），启动时以纳秒时间戳懒初始化避免 hub 重启版本回绕。

## 快照与来源降级

- 保存时冻结正文快照与来源提问（`source_query` / `content` / `source_entry_id` 更新接口只读不改）。
- 列表、创建和更新接口通过 `enrichBookmarkStatuses` 解析来源状态：
  - `ok`：原条目仍在主会话且所属话题未手工关闭，可跳回原处并高亮摘录片段。
  - `archived`：所属话题已手工关闭（`topicManualClosed`），或原条目已移除但该话题仍有存活条目，点击「在归档里查看」打开话题归档阅读。
  - `missing`：原条目与话题均不存在，跳转按钮禁用，在 `#run-view` 侧栏阅读快照正文。
- 来源状态查询如遇 SQLite 错误一律透传 HTTP 500，不静默降级为 `missing`。

## 前端入口与搜索语法

- **入口**：主会话助手与用户消息操作栏紧跟「钉住」后；主会话划词浮条中位于「侧边聊天」之前（侧边会话第一期不开放书签）。
- **列表与阅读**：位于 `#task-panel` 第 5 页签（英文溢出复用 `.inbox-filter-rail`），点击单条复用 `#run-view` 侧栏全文阅读，置顶使用 `arrow-up-to-line`。
- **⌘K 全局搜索**：空输入时展示至多 3 条置顶/最近书签；有关键词时书签排在任务与会话之前，三类结果统一带 `.pill.plain` 图标徽标；支持 `is:bookmark` / `type:bookmark` / `is:bm` / `is:书签` 前缀仅筛选书签。
