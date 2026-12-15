/* Duomu i18n dictionary — agent-assisted feedback. */
(() => {
  "use strict";
  globalThis.DuomuI18n?.add({
    "feedback.title": ["反馈问题", "Report a problem"],
    "feedback.linked": ["关联消息", "Linked message"],
    "feedback.detach": ["取消关联，改为通用反馈", "Unlink this message and send general feedback"],
    "feedback.description": ["问题描述", "Problem description"],
    "feedback.required": ["必填 · ⌘/Ctrl + Enter 提交", "Required · ⌘/Ctrl + Enter to submit"],
    "feedback.placeholder": ["哪里不对劲？你做了什么、实际发生了什么、预期是什么…", "What went wrong? Include what you did, what happened, and what you expected…"],
    "feedback.screenshot": ["补充截图", "Screenshot"],
    "feedback.screenshotHint": ["可选 · 支持粘贴、拖入或选择（≤25 MB）", "Optional · paste, drop, or choose an image (≤25 MB)"],
    "feedback.addScreenshot": ["添加 / 粘贴截图", "Add / paste screenshot"],
    "feedback.removeScreenshot": ["移除截图", "Remove screenshot"],
    "feedback.include": ["自动附带排查上下文（已脱敏）", "Include sanitized troubleshooting context"],
    "feedback.expand": ["展开明细", "Show details"],
    "feedback.collapse": ["收起明细", "Hide details"],
    "feedback.page": ["当前页面", "Current page"],
    "feedback.environment": ["版本与终端", "Version & browser"],
    "feedback.session": ["会话状态", "Session state"],
    "feedback.recentErrors": ["最近报错", "Recent errors"],
    "feedback.guard": ["仅含路由、版本号、状态摘要与去参接口状态码；不附带 Token、Cookie、环境变量、未关联聊天正文或本地文件内容。", "Only routes, versions, state summaries, and query-free API statuses are included. Never tokens, cookies, environment variables, unrelated chat text, or local file contents."],
    "feedback.footerNote": ["派只读排查 Agent · 确认前不会自动提 Issue", "A read-only agent investigates · no issue is created without confirmation"],
    "feedback.start": ["开始排查", "Investigate"],
    "feedback.dispatching": ["派发中…", "Dispatching…"],
    "feedback.sent": ["已交给 Duomu 排查 · #{id} · 查明后发来确认卡", "Duomu is investigating · #{id} · you will get a confirmation card"],
    "feedback.noErrors": ["暂无", "None"],
    "feedback.noWorkers": ["无活跃 worker", "No active workers"],
    "feedback.nodes": ["{n} 台在线节点", "{n} online nodes"],
    "feedback.invalidImage": ["请选择 PNG、JPEG、GIF、WebP 或 SVG 图片", "Choose a PNG, JPEG, GIF, WebP, or SVG image"],
    "feedback.tooLarge": ["图片不能超过 25 MB", "Images must be no larger than 25 MB"],
    "feedback.loginExpired": ["登录已过期，请重新登录", "Your session has expired. Sign in again."],
  });
})();
