// Made-up document discussions for the browser-only demo.
(() => {
  // The newest comment, 10:24, is always three hours old. Fixed clock times would lie
  // in the future every morning and move these documents to the top of the inbox.
  const newest = Date.now() - 3 * 3600e3;
  const time = (hour, minute) => new Date(newest - ((10 - hour) * 60 + 24 - minute) * 60e3);
  const reply = (id, author, text, hour, minute, extra = {}) =>
    ({ id, author, text, at: time(hour, minute).getTime() / 1000, ...extra });
  const quote = "首批灰度覆盖 10% 流量，观察 30 分钟后再扩大范围。";
  const first = [
    { id: "threshold", title: "自动回滚阈值", block: "demo_block_threshold", quote, solved: false, next: "more-replies", replies: [
      reply("root", "发布同学", "这里可以补一个自动回滚阈值吗？灰度期间谁来判断是否继续？", 10, 12, { at_me: true }),
      reply("reply-1", "演示成员", "值班同学来判断。判断口径见告警值班手册。", 10, 24, { parts: [
        { text: "值班同学来判断。判断口径见" },
        { text: "告警值班手册", url: "https://docs.example.test/wiki/example-alerts" },
        { text: "。" },
      ] }),
    ] },
    { id: "handover", title: "值班交接", block: "demo_block_handover", quote: "每次扩量前由当班同学确认观测结果。", solved: false,
      replies: [reply("root", "值班同学", "交接清单里加一条告警看板地址吧。", 10, 5)] },
    { id: "window", title: "发布窗口", block: "demo_block_window", quote: "周二 14:00–16:00 执行首轮发布。", solved: true,
      replies: [reply("root", "发布同学", "已经和测试同学确认过时间。", 9, 54)] },
  ];
  const files = [
    ["release", "灰度发布与回滚方案", "发布同学", "这里可以补一个自动回滚阈值吗？", 10, 2, first],
    ["feedback", "客户反馈归档规范", "归档同学", "重复反馈的判定口径已补齐", 9, 1, [
      { id: "duplicate", title: "重复反馈", quote: "同一种问题放进同一个归档条目。", replies: [reply("root", "归档同学", "重复反馈的判定口径已补齐", 9, 24)] },
    ]],
    ["weekly", "周会纪要 · 需求评审", "评审同学", "已确认评审范围", 8, 0, [
      { id: "scope", title: "评审范围", quote: "下一次评审覆盖首批需求。", solved: true, replies: [reply("root", "评审同学", "已确认评审范围", 8, 24)] },
    ]],
  ];
  const items = files.map(([key, name, author, text, hour, count, comments], i) => {
    const chat = "doc:demo-" + key, id = "larkx:" + chat, at = time(hour, 24).toISOString();
    const notices = Array.from({ length: Math.max(1, count) }, (_, j) => {
      const mid = String(7000000000000000001n + BigInt(i * 10 + j));
      const followup = i === 0 && j === 1 ? comments[0].replies[1] : null;
      return { id: "doc:" + mid, at, text: followup?.text || text, sender_name: followup?.author || author, at_me: i === 0 && j === 0,
        doc_notice: { id: mid, kind: followup || i ? "reply" : "comment", comment_id: comments[0]?.id, unread: count > 0 } };
    });
    return { conv: { id, chat, ext: "larkx", label: "飞书", name, kind: "doc", last_at: at, preview: author + "：" + text,
      unread: count, app_unread: count, at_me: i === 0, on: false, send_as: "none", send_media: "none" },
      ai: { available: true, enabled: i === 0, ...(i === 0 ? { worker: "larkx-release" } : {}), all: false, anyone: false, allow_dangerous: false, handler: "agent", trigger: "/ai", threads: {} },
      notices, comments, url: "https://docs.example.test/docx/example-" + key };
  });
  const byID = new Map(items.map((item) => [item.conv.id, item]));
  const pending = new Map();
  let draft;
  const clone = (x) => structuredClone(x);

  function inboxRead(id, sync, notice) {
    const item = byID.get(id);
    if (!item) return;
    for (const m of item.notices) if (!notice || m.doc_notice.id === notice) {
      m.doc_notice.seen = true;
      if (sync) m.doc_notice.unread = false;
    }
    const unread = item.notices.filter((m) => m.doc_notice.unread);
    item.conv.app_unread = unread.length;
    item.conv.unread = unread.filter((m) => !m.doc_notice.seen).length;
    item.conv.at_me = unread.some((m) => !m.doc_notice.seen && m.at_me);
  }

  function detail(id, readBack) {
    const item = byID.get(id);
    if (!item) return;
    const result = { status: "ok", comments: item.comments, can_reply: true, can_resolve: true, can_draft: true, account: "示例账号" };
    return clone({ conv: item.conv, msgs: item.notices, doc: { version: 1, type: 8, no_footer: !!item.conv.no_footer, result, ai: item.ai, url: item.url, read_back: readBack } });
  }

  function action(input) {
    const item = byID.get(input.id), thread = item?.comments.find((t) => t.id === input.comment);
    if (!item) return { error: "找不到这个文档" };
    switch (input.action) {
      case "ai_enable":
      case "ai_disable":
        item.ai.enabled = input.action === "ai_enable";
        return clone(item.ai);
      case "ai_settings": {
        const { on, ...settings } = input.settings || {};
        Object.assign(item.ai, settings);
        if (on !== undefined) item.ai.enabled = on;
        if (!item.ai.enabled || !item.ai.anyone) item.ai.allow_dangerous = false;
        return clone(item.ai);
      }
      case "ai_status":
        return clone(item.ai);
      case "list":
        return detail(input.id).doc.result;
      case "comment":
        return thread ? { comments: [clone(thread)] } : { error: "找不到这条评论" };
      case "replies":
        return { replies: thread?.next === input.cursor
          ? [reply("reply-2", "演示成员", "已经把判断口径补进值班清单。", 10, 26)] : [] };
      case "seen":
        inboxRead(input.id, false, input.notice);
        return { read: 1 };
      case "read": {
        const event = item.notices.find((m) => m.doc_notice.id === input.notice);
        if (!event) return { error: "找不到这条通知" };
        inboxRead(input.id, true, input.notice);
        return { status: "read" };
      }
      case "prepare_reply": {
        if (!thread || thread.solved) return { error: "当前评论暂无法回复" };
        const raw = String(input.text || "").trim();
        if (!raw) return { error: "回复内容或目标无效" };
        const text = input.ai_footer && !item.conv.no_footer
          ? `${raw}\n\n🤖 AI 代答，仅供参考 · Claude Code · Opus 5.5 · —`
          : raw;
        const ref = "demo-" + (pending.size + 1);
        pending.set(ref, { id: input.id, comment: input.comment, text });
        return { account: "示例账号", ref, proof: ref, text };
      }
      case "reply": {
        const record = pending.get(input.ref);
        if (!thread || !record || record.id !== input.id || record.comment !== input.comment || record.text !== input.text) return { error: "请重新确认回复" };
        if (!record.reply) {
          const latestAt = thread.replies.reduce((max, row) => Math.max(max, Number(row.at) || 0), 0);
          record.reply = { id: input.ref, author: "示例账号", text: record.text, at: Math.max(Date.now() / 1000, latestAt + 1), mine: true };
          thread.replies.push(record.reply);
        }
        return { reply: clone(record.reply) };
      }
      case "draft": {
        if (!thread) return { error: "找不到这条评论" };
        const prompt = [thread.quote && "引用：" + thread.quote,
          ...thread.replies.map((row) => row.author + "：" + row.text)].filter(Boolean);
        draft = { status: "done", draft: "我会补充自动回滚阈值。建议 5xx 错误率连续 5 分钟高于 1% 时停止扩量，由当班同学确认回滚。这个数值先作为建议，请再核对告警基线。" };
        return { id: "demo-doc-draft", context: prompt };
      }
      case "resolve":
      case "reopen":
        if (!thread) return { error: "找不到这条评论" };
        thread.solved = input.action === "resolve";
        return { solved: thread.solved };
      case "handoff":
        return { trigger: "demo-task", href: "#/collie" };
      default:
        return { error: "无效的文档评论操作" };
    }
  }

  function search(query) {
    return items.filter(({ conv, notices, comments }) => [conv.name, ...notices.flatMap((m) => [m.sender_name, m.text]),
      ...comments.flatMap((t) => [t.quote, ...t.replies.flatMap((m) => [m.author, m.text])])]
      .some((part) => part?.toLowerCase().includes(query))).map(({ conv }) => conv.id);
  }

  window.duomuDemoDocs = {
    convs: items.map(({ conv }) => conv), detail, action, inboxRead, search,
    draft: (id) => id === "demo-doc-draft" ? draft : null,
  };
})();
