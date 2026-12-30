(() => {
  "use strict";
  let states, refreshAI, notifyRedraw, accountRevision = 0, draftRunSeq = 0;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const draftErrorText = (code, fallback) => ({
    not_signed_in: tx("doc.draftErrNotSignedIn", "当前调度模型未登录，请先在对应电脑完成登录后重试"),
    rate_limited: tx("doc.draftErrRateLimited", "当前调度模型已触发限流或额度不足，请稍后重试"),
    timeout: tx("doc.draftErrTimeout", "起草超时，请重试"),
    empty_reply: tx("doc.draftErrEmptyReply", "模型返回了空内容，请重试"),
    unsupported_engine: tx("doc.draftErrUnsupportedEngine", "文档评论起草仅支持 Codex、Claude 或 Antigravity 调度"),
    busy: tx("doc.draftErrBusy", "调度模型正忙，请稍后重试"),
    node_upgrade_required: tx("doc.draftErrNodeUpgrade", "调度所在电脑的 Duomu 版本过旧，请升级后再试"),
    hub_upgrade_required: tx("doc.draftErrHubUpgrade", "文档评论 AI 起草已迁至 Duomu 主站，请升级 Duomu 主站后再使用"),
    ext_upgrade_required: tx("doc.draftErrExtUpgrade", "飞书扩展版本过旧，请升级飞书扩展后再试"),
  })[code] || fallback || tx("doc.draftFailed", "未能起草回复，请稍后重试");
  const drafts = new Map();
  const modes = () => [
    ["direct", "message-square-reply", tx("inbox.modeReplySelf", "我直接回复"), tx("doc.phDirect", "回复此条文档评论…"), tx("doc.hintDirect", "本人身份 · 发送前确认")],
    ["ai", "sparkles", tx("inbox.modeAi", "AI 帮回"), tx("doc.phAi", "给 AI 的回复要求（选填）"), tx("doc.hintAi", "使用当前评论和批注原文")],
    ["collie", "bot", tx("inbox.modeDuomu", "发给 Duomu"), tx("doc.phDuomu", "交办要求（选填）"), tx("doc.hintDuomu", "附上你选择的评论和来源")],
  ];
  const statusText = (k) => ({
    account_mismatch: tx("doc.stAccountMismatch", "扫码账号已变更，请重新打开文档。"),
    permission: tx("doc.stPermission", "当前账号无权读取完整评论"), missing: tx("doc.stMissing", "文档或评论已不可用"), offline: tx("doc.stOffline", "飞书暂未连接"),
    unavailable: tx("doc.stUnavailable", "暂时无法读取完整评论"), timeout: tx("doc.stTimeout", "读取飞书评论超时"), web_unavailable: tx("doc.stUnavailable", "暂时无法读取完整评论"),
    invalid_document_url: tx("doc.stInvalidUrl", "文档链接不可用"), unsupported: tx("doc.stUnsupported", "在飞书中查看完整评论"), rate_limited: tx("doc.stRateLimited", "评论加载过于频繁，请稍后重试"),
    ext_upgrade_required: tx("doc.draftErrExtUpgrade", "飞书扩展版本过旧，请升级飞书扩展后再试"),
    notifications_only: tx("doc.stUnsupported", "在飞书中查看完整评论"), partial: tx("doc.stPartial", "部分评论暂未加载"),
  })[k];
  const esc = (text) => window.duomuMarkdown.esc(text);
  const ico = (name) => window.duomuIcons.svg(name);
  const options = (id) => states?.peek(id);
  function discardDraft(state, key) {
    state.drafts.delete(key);
    if (!state.drafts.size && drafts.get(state.id) === state.drafts) drafts.delete(state.id);
  }
  const draftKey = (state) => (state.thread || "notice:" + state.notice) + ":" + state.mode;
  const button = (action, label, disabled = false, classes = "btn primary conv-act-btn") =>
    `<button type="button" class="${classes}" data-doc-action="${action}"${disabled ? " disabled" : ""}>${label}</button>`;
  const disabled = (yes) => yes ? " disabled" : "";
  const press = (yes) => yes ? " on" : "";
  function webLink(input, protocols = ["https:"]) {
    if (typeof input !== "string" || /[\s\x00-\x1f\x7f-\x9f]/u.test(input) || !/^https?:\/\//i.test(input)) return "";
    try {
      const url = new URL(input);
      if (!protocols.includes(url.protocol) || url.username || url.password) return "";
      return url.href;
    } catch (err) {
      if (err instanceof TypeError) return "";
      throw err;
    }
  }
  function positionLink(source, thread) {
    if (!source || !/^[\w-]{1,128}$/.test(thread?.id || "")) return "";
    const url = new URL(source);
    url.searchParams.set("preview_comment_id", thread.id);
    url.hash = /^\/(docx|wiki)\//.test(url.pathname) && /^[\w-]{1,128}$/.test(thread.block || "") ? thread.block : "";
    return url.href;
  }
  const openLink = (url, label, className = "") => url
    ? `<a class="${className}" href="${esc(url)}" target="_blank" rel="noopener noreferrer">${label}</a>` : "";
  const kindLabel = (k) => ({ comment: tx("doc.kindComment", "评论"), reply: tx("doc.kindReply", "回复"), mention: tx("doc.kindMention", "提及") })[k];
  const summary = (text) => (text || "").replace(/\s+/g, " ").trim();
  function mergeComments(state, list) {
    for (const thread of list || []) {
      const old = state.threads.get(thread.id);
      const rows = new Map((old?.replies || []).map((reply) => [reply.id, reply]));
      for (const reply of thread.replies || []) rows.set(reply.id, reply);
      const replies = [...rows.values()].sort((a, b) => (a.at || 0) - (b.at || 0));
      const next = old?.repliesPaged && !thread.repliesPaged ? old.next : thread.next ?? old?.next;
      state.threads.set(thread.id, { ...old, ...thread, replies, next });
    }
  }
  function sync(detail) {
    const id = detail.conv.id;
    states ??= window.duomuInboxHistory.documentDetails();
    const state = states.use(id, () => ({ id, accountRevision, mode: "direct", drafts: drafts.get(id) || new Map(),
      threads: new Map(), thread: "", notice: "", filter: "all", scroll: 0 }));
    if (state.detail !== detail) {
      state.detail = detail;
      const doc = detail.doc || {};
      state.result = { ...doc.result };
      state.notices = [...(detail.msgs || [])].reverse();
      if (state.result.status && !["ok", "partial"].includes(state.result.status)) {
        state.threads.clear();
        state.thread = "";
        state.paged = false;
      }
      mergeComments(state, state.result.comments);
      if (!state.paged) state.next = state.result.next || "";
      if (!state.thread && !state.notice) {
        const anchor = state.notices[0]?.doc_notice?.comment_id;
        state.thread = state.threads.has(anchor) ? anchor : state.threads.keys().next().value || "";
        if (!state.thread) state.notice = state.notices[0]?.id || "";
      }
    }
    return state;
  }
  const currentNotice = (state) => state.notices.find((m) => m.id === state.notice);
  function timeline(rows, lark) {
    return `<ol class="doc-messages" aria-label="${esc(tx("doc.timelineAria", "评论与回复"))}">${rows.map((m, i) => {
      const author = m.mine ? tx("inbox.you", "你") : m.author || m.sender_name || tx("doc.memberFallback", "文档成员");
      const date = typeof m.at === "number" ? m.at * 1000 : m.at;
      const label = kindLabel(m.doc_notice?.kind) || (i ? kindLabel("reply") : kindLabel("comment"));
      const parts = m.parts || m.doc_notice?.parts;
      const body = parts?.length ? parts.map((part) => {
        const label = esc(part.text);
        if (part.mention === "self" || part.mention === "person") {
          return window.duomuInboxMessage.mention(label, part.mention === "self");
        }
        const url = webLink(part.url, ["http:", "https:"]);
        const linkLabel = part.mention === "link" && !label.startsWith("@") ? "@" + label : label;
        return openLink(url, linkLabel, "doc-inline-link") ||
          (part.literal ? label : window.duomuInboxEmoji.text(part.text, lark));
      }).join("") : window.duomuInboxEmoji.text(m.text, lark);
      const atMeBadge = m.at_me && !parts?.some((part) => part.mention === "self");
      const avatar = m.avatar?.startsWith("/api/inbox/avatar?")
        ? `<img class="inbox-pic" src="${esc(m.avatar)}" alt="" loading="lazy" decoding="async">` : "";
      return `<li class="conv-msg head them doc-message${i ? " doc-reply" : ""}">
        <span class="conv-ava" aria-hidden="true">${esc(Array.from(author)[0])}${avatar}</span>
        <div class="conv-body"><div class="meta"><b>${esc(author)}</b>${date ? `<time>${esc(duomuExt.shortTime(date))}</time>` : ""}
          <span>${label}</span>${atMeBadge ? `<span class="inbox-at">${tx("im.atYou", "@你")}</span>` : ""}</div>
          <p class="msg conv-bubble">${body}</p></div></li>`;
    }).join("")}</ol>`;
  }
  const canReplyTo = (state, thread, draft) => thread && !thread.solved &&
    (!thread.whole || state.result.can_reply_whole) && state.result.can_reply && !draft.uncertain;
  function dock(state, thread) {
    const modeList = modes();
    const [mode, , , placeholder, hint] = modeList.find(([id]) => id === state.mode);
    const draft = state.drafts.get(draftKey(state)) || {};
    const canReply = canReplyTo(state, thread, draft);
    const canDraft = !!(thread && !thread.solved && state.result.can_draft);
    const canAct = mode === "collie" || (mode === "direct" ? canReply : canDraft);
    const waiting = !!draft.waiting;
    const noFooter = !!state.detail.doc?.no_footer;
    const footerChecked = !noFooter && draft.footer !== false;
    const footerToggle = (isDisabled) => mode === "ai" && !noFooter
      ? `<label class="conv-draft-opt"><input type="checkbox" data-doc-draft-footer${footerChecked ? " checked" : ""}${isDisabled ? " disabled" : ""}><span>${esc(tx("inbox.attachAiFooter", "附带 AI 代答尾标"))}</span></label>`
      : "";
    const editorEmoji = () => window.duomuInboxEmoji.button(state.detail.lark, !canReply || waiting);
    let content;
    if (mode === "ai" && draft.generated) {
      const footer = footerToggle(waiting);
      content = `<div class="conv-draft">
        <div class="conv-draft-head"><b class="conv-draft-title">${ico("sparkles")} ${tx("doc.draftTitle", "回复草稿")}</b><span class="muted">${tx("doc.draftPending", "待你确认")}</span></div>
        ${draft.context?.length ? `<details class="doc-context"><summary>${tx("doc.draftContext", "查看起草所用上下文")}</summary>${draft.context.map((s) => `<p>${esc(s)}</p>`).join("")}</details>` : ""}
        <div class="doc-editor cbox"><textarea class="conv-draft-text" aria-label="${esc(tx("doc.draftEditAria", "编辑回复草稿"))}" data-doc-input data-doc-draft="${esc(draftKey(state))}" data-reminder="${esc(draft.reminder || "")}">${esc(draft.text)}</textarea></div>
        <div class="doc-controls conv-cbar conv-draft-foot">${editorEmoji()}${footer}<span class="spacer"></span>${button("discard", tx("inbox.discardDraft", "放弃草稿"), waiting, "btn ghost")}${button("review", tx("doc.previewReply", "预览回复"), !canReply || !draft.text?.trim() || waiting)}</div>
      </div>`;
    } else {
      const action = mode === "ai" ? "generate" : mode === "collie" ? "handoff" : "review";
      const label = mode === "ai" ? tx("doc.draftForComment", "按当前评论起草") : mode === "collie" ? tx("doc.previewHandoff", "预览交办") : tx("doc.previewReply", "预览回复");
      const disabledHint = thread?.solved ? tx("doc.solvedHint", "评论已解决") : thread?.whole && !state.result.can_reply_whole ? tx("doc.wholeHint", "全文评论请在飞书回复") : draft.uncertain ? tx("doc.uncertainHint", "请到飞书确认回复是否发出") : tx("doc.replyInFeishu", "请在飞书中回复");
      const footer = footerToggle(waiting || !canAct);
      content = `<div class="conv-dock-hint">${ico(mode === "ai" ? "file-text" : "info")}<span>${canAct ? hint : disabledHint}</span></div>
        <div class="doc-editor cbox"><textarea aria-label="${esc(placeholder)}" placeholder="${esc(placeholder)}" data-doc-input data-doc-draft="${esc(draftKey(state))}" data-reminder="${esc(draft.reminder || "")}"${disabled(waiting || !canAct)}>${esc(draft.text || "")}</textarea>
        <div class="doc-controls conv-cbar${footer ? " conv-draft-foot" : ""}">${mode === "direct" ? editorEmoji() : footer}${footer ? '<span class="spacer"></span>' : ""}${waiting ? `${button("discard", tx("doc.cancelDraft", "取消起草"), false, "btn ghost")}<span role="status">${tx("doc.drafting", "正在起草…")}</span>`
          : button(action, label, !canAct || (mode === "direct" && !draft.text?.trim()))}</div></div>`;
    }
    return `<div class="conv-dock" data-mode="${mode}">
      <div class="conv-modes" role="group" aria-label="${esc(tx("doc.modesAria", "处理方式"))}">${modeList.map(([id, icon, label]) =>
        `<button type="button" class="conv-mode${press(mode === id)}" aria-pressed="${mode === id}" data-doc-mode="${id}">${ico(icon)}${label}</button>`).join("")}</div>
      <div class="conv-dock-body">${draft.error ? `<p class="doc-status" role="status">${esc(draft.error)}</p>` : ""}${!thread && mode !== "collie" ? `<p class="doc-status">${hintForNotice(state)}</p>` : content}</div></div>`;
  }

  const hintForNotice = (state) => state.threads.size ? tx("doc.pickCommentHint", "选择一条评论开始处理") : tx("doc.viewInFeishuHint", "完整评论可在飞书查看");
  function render(detail) {
    const state = sync(detail), c = detail.conv, doc = detail.doc || {};
    const t = state.threads.get(state.thread), notice = currentNotice(state), n = notice?.doc_notice;
    const source = webLink(doc.url), anchor = positionLink(source, t), ai = window.duomuInboxHistory;
    const tabs = [...state.threads.values()].filter((thread) => state.filter === "all" || !thread.solved);
    const status = state.result.status;
    const statusMessage = statusText(status) || (status && status !== "ok" ? statusText("unavailable") : "");
    const readStatus = detail.read_error || (doc.read_back && !c.unread && c.app_unread > 0
      ? tx("doc.unreadSyncHint", "飞书仍有未读通知。重新打开文档可同步。") : "");
    const empty = state.linkError || statusMessage ||
      (!notice && (state.filter === "open" ? tx("doc.noOpenComments", "没有未解决的评论") : tx("doc.noReadableComments", "没有可读取的评论")));
    const choose = (kind, id, title, text, active) =>
      `<button type="button" class="doc-choice${press(active)}" aria-pressed="${active}" data-doc-${kind}="${esc(id)}"><b>${esc(title)}</b><span>${window.duomuInboxEmoji.text(text, detail.lark)}</span></button>`;
    const sourceTitle = openLink(source, esc(c.name), "doc-source-title") || esc(c.name);
    return `<article class="card conv-card doc-card" data-doc-card="${esc(c.id)}">
      <div class="card-h conv-head">
        <button type="button" class="icon-btn conv-back" data-conv-close aria-label="${esc(tx("inbox.backList", "返回会话列表"))}" data-tip="${esc(tx("inbox.backList", "返回会话列表"))}">${ico("chevron-left")}</button>
        <div class="conv-title"><span class="inbox-ava">${window.duomuLarkDocIcons.svg(doc.result?.target_type || c.doc_type)}</span><div class="conv-title-meta"><div class="conv-title-name" title="${esc(c.name)}">${sourceTitle}</div>
        <div class="conv-title-sub">${tx("doc.subTitle", "飞书 · 文档评论")}</div></div></div>
        <div class="conv-head-acts">${ai.docAIHeader(state)}${openLink(source, ico("external-link") + `<span>${tx("doc.openDoc", "打开文档")}</span>`, "btn small ghost")}</div>
      </div>
      <div data-doc-ai-settings>${ai.docAISettings(state)}</div>
      ${state.threads.size ? `<div class="doc-threadbar">
        <div class="doc-threads" role="group" aria-label="${esc(tx("doc.threadsAria", "评论和通知"))}">
          ${tabs.map((row) => {
            const count = Math.max(0, (row.replies?.length || 0) - 1);
            const replyTxt = tx("doc.repliesCount", "{n} 条回复", { n: `${count}${row.next ? "+" : ""}` });
            return choose("thread", row.id, `${row.solved ? tx("doc.solvedPrefix", "已解决 · ") : ""}${replyTxt}`,
              summary(row.replies?.[0]?.text || row.title) || tx("inbox.kindDoc", "文档评论"), state.thread === row.id);
          }).join("")}
          ${state.notices.length ? choose("notice", notice?.id || state.notices[0].id, tx("doc.noticesCount", "{n} 条通知", { n: state.notices.length }), tx("doc.noticesSub", "评论、回复和提及"), !!notice) : ""}
        </div>
        <label class="input-hit doc-thread-filter-hit"><select class="doc-thread-filter" aria-label="${esc(tx("doc.filterAria", "筛选评论"))}" data-native data-doc-filter>
          <option value="all">${tx("inbox.filterAll", "全部")}</option><option value="open"${state.filter === "open" ? " selected" : ""}>${tx("doc.filterOpen", "未解决")}</option></select></label>
      </div>` : ""}
      <div class="doc-scroll">
        ${t && state.result.status === "partial" ? `<p class="doc-status" role="status">${tx("doc.stPartial", "部分评论暂未加载")}</p>` : ""}
        ${readStatus ? `<p class="doc-status" role="status">${esc(readStatus)}</p>` : ""}
        ${state.error ? `<p class="doc-status" role="status">${esc(state.error)}</p>` : ""}
        ${t ? `<div class="doc-title"><h2>${esc(t.title || tx("inbox.kindDoc", "文档评论"))}</h2><span class="pill ${t.solved ? "ok" : "attn"}">${t.solved ? tx("doc.pillSolved", "已解决") : tx("doc.pillOpen", "待处理")}</span>
          ${state.result.can_resolve ? button(t.solved ? "reopen" : "resolve", t.solved ? tx("doc.reopen", "重开") : tx("doc.resolve", "解决"), !!state.busy, "btn ghost small doc-resolve") : ""}</div>
          <section class="doc-quote" aria-label="${esc(tx("doc.quoteAria", "被批注原文"))}"><div class="doc-quote-meta">${ico("quote")}<b>${t.whole ? tx("doc.wholeDoc", "全文评论") : t.quote ? tx("doc.quoteAria", "被批注原文") : tx("doc.quoteUnavail", "批注原文不可用")}</b>
            ${anchor ? openLink(anchor, tx("doc.locateComment", "定位到评论")) : t.whole ? "" : openLink(source, tx("doc.posUnavailOpen", "位置不可用，打开文档")) || `<span>${tx("doc.posUnavail", "位置不可用")}</span>`}</div>
            ${t.quote ? `<blockquote>${esc(t.quote)}</blockquote>` : ""}
          </section>
          <div data-doc-ai-status aria-live="polite">${ai.docAIStatus(state)}</div>
          ${timeline(t.replies || [], detail.lark)}${t.next ? button("replies", tx("doc.loadMoreReplies", "加载更多回复"), !!state.busy, "btn ghost") : ""}`
        : `${empty ? `<p class="doc-status" role="status">${esc(empty)}</p>` : ""}
          ${notice ? `${state.notices.length > 1 ? `<div class="doc-notices" role="group" aria-label="${esc(tx("doc.noticesAria", "文档通知"))}">${state.notices.map((m) =>
            choose("notice", m.id, [m.sender_name, kindLabel(m.doc_notice?.kind)].filter(Boolean).join(" · ") || tx("doc.feishuNotice", "飞书通知"),
              summary(m.text) || tx("doc.viewNotice", "查看通知"), m.id === notice.id)).join("")}</div>` : ""}
            ${timeline([notice], detail.lark)}<div class="doc-notice-actions">
            ${n?.comment_id && ["ok", "partial"].includes(state.result.status) ? button("locate", tx("doc.locateNotice", "查看对应评论"), !!state.busy, "btn ghost") : ""}
            </div>` : ""}`}
        ${state.next ? button("list", tx("doc.loadOlder", "加载更早评论"), !!state.busy, "btn ghost") : ""}
      </div>
      ${dock(state, t)}
    </article>`;
  }
  function mount(card) {
    if (!card || card._releaseDoc) return;
    const state = options(card.dataset.docCard), scroller = card.querySelector(".doc-scroll");
    const rememberScroll = () => { state.scroll = scroller.scrollTop; };
    const aiTimer = state.detail.doc?.ai?.available && setInterval(() => refreshAI?.(card, state), 5000);
    card._releaseDoc = () => {
      scroller.removeEventListener("scroll", rememberScroll);
      if (aiTimer) clearInterval(aiTimer);
    };
    states.open(state);
    scroller.scrollTop = state.scroll;
    scroller.addEventListener("scroll", rememberScroll, { passive: true });
  }
  function release(card) {
    if (!card?._releaseDoc) return;
    card._releaseDoc();
    delete card._releaseDoc;
    const state = options(card.dataset.docCard);
    if (state) states.close(state);
  }
  function redraw(state, focus = "") {
    if (options(state.id) !== state) return;
    const previous = document.querySelector(`.doc-card[data-doc-card="${CSS.escape(state.id)}"]`);
    if (!previous) return;
    const template = document.createElement("template");
    template.innerHTML = render(state.detail);
    const next = template.content.firstElementChild;
    window.duomuInboxHistory.replaceDocumentCard(previous, next);
    if (focus) next.querySelector(focus)?.focus({ preventScroll: true });
    notifyRedraw?.();
  }
  function bind(request, reminderUsed, toast, onRedraw, editDraft, draftClaim) {
    notifyRedraw = typeof onRedraw === "function" ? onRedraw : null;
    const cardOf = (target) => target.closest(".doc-card");
    const ask = (state, action, params = {}) => state.accountRevision === accountRevision
      ? request("/api/inbox/lark-doc", { body: { id: state.id, action, ...params } })
      : Promise.reject(new Error(tx("doc.accountSwitched", "飞书账号已切换")));
    refreshAI = window.duomuInboxHistory.refreshDocAI(ask);
    const readThread = async (state, id) => {
      if (!state.threads.has(id)) mergeComments(state, (await ask(state, "comment", { comment: id })).comments);
      if (!state.threads.has(id)) throw new Error(tx("doc.commentUnlocatable", "这条评论暂无法定位"));
      state.notice = "";
      state.linkError = "";
      state.thread = id;
      state.mode = "direct";
      state.filter = "all";
      state.scroll = 0;
    };
    const selectNotice = (state, id) => {
      state.notice = id;
      state.linkError = "";
      state.thread = "";
      state.mode = "direct";
      state.scroll = 0;
    };
    const reviewDocument = (title, target, text, label, parts = [], lark) => new Promise((resolve) => {
      const dialog = document.createElement("dialog");
      dialog.className = "doc-review";
      dialog.innerHTML = `<form method="dialog"><h3>${esc(title)}</h3><p class="muted">${esc(target)}</p>
        <blockquote>${window.duomuInboxEmoji.text(text, lark)}</blockquote>
        ${parts.length ? `<fieldset class="doc-review-parts"><legend>${tx("doc.handoffParts", "交办内容")}</legend>${parts.map(([id, label, part]) =>
          `<label><input type="checkbox" value="${id}" checked><b>${label}</b><span>${esc(part)}</span></label>`).join("")}</fieldset>` : ""}
        <div class="doc-controls"><button class="btn" value="cancel" autofocus>${tx("common.cancel", "取消")}</button>
        <button class="btn primary" value="confirm">${esc(label)}</button></div></form>`;
      document.body.append(dialog);
      dialog.addEventListener("close", () => {
        const confirmed = dialog.returnValue === "confirm";
        const omit = [...dialog.querySelectorAll("input[type=checkbox]:not(:checked)")].map((input) => input.value);
        dialog.remove();
        resolve(confirmed ? { omit } : null);
      }, { once: true });
      dialog.showModal();
    });

    async function generate(state, draft, thread, key) {
      if (draft.waiting) return;
      const run = ++draftRunSeq, rev = state.accountRevision, docId = state.id, threadId = thread.id;
      const clientRef = `doc-draft-${run}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
      const isCurrent = () => draft.waiting && draft.run === run && state.accountRevision === rev && state.drafts.get(key) === draft;
      const isViewing = () => state.accountRevision === rev && options(docId) === state && state.thread === threadId && state.mode === "ai";
      draft.run = run;
      draft.id = "";
      draft.clientRef = clientRef;
      draft.waiting = true;
      draft.error = "";
      redraw(state);
      try {
        const res = await ask(state, "draft", { comment: threadId, text: draft.text || "", ref: clientRef });
        if (!isCurrent()) {
          if (res?.id) {
            try { await ask(state, "cancel_draft", { ref: res.id }); }
            catch (err) { console.debug("document draft cancellation:", err.message); }
          }
          return;
        }
        draft.id = res.id;
        draft.context = res.context;
        while (isCurrent()) {
          const reply = await request("/api/inbox/draft?id=" + encodeURIComponent(res.id));
          if (!isCurrent()) return;
          if (reply.conv && reply.conv !== docId) return;
          if (reply.status === "done") {
            draft.generated = true;
            draft.text = reply.draft;
            break;
          }
          if (reply.status === "error") {
            const err = new Error(draftErrorText(reply.error_code, reply.error));
            err.code = reply.error_code || "";
            throw err;
          }
          await new Promise((resolve) => {
            const timer = setTimeout(() => { draft.abortSleep = null; resolve(); }, 1000);
            draft.abortSleep = () => { clearTimeout(timer); draft.abortSleep = null; resolve(); };
          });
        }
      } catch (err) {
        if (isCurrent()) draft.error = draftErrorText(err?.code, err?.message);
      } finally {
        if (draft.run === run) {
          draft.waiting = false;
          draft.abortSleep = null;
        }
        if (isViewing() && state.drafts.get(key) === draft) redraw(state);
      }
    }

    async function act(state, action, thread, draft, key, button) {
      const review = (...args) => state.accountRevision === accountRevision && reviewDocument(...args);
      const c = state.detail.conv, comment = thread?.id || "";
      const notice = currentNotice(state)?.doc_notice;
      const title = [c.name, thread?.title].filter(Boolean).join(" · ");
      if (action === "ai-toggle") {
        const ai = state.detail.doc.ai, field = button.dataset.docSetting || "on";
        const value = button.dataset.docValue;
        const next = field === "on" ? !ai.enabled : value === undefined ? !ai[field] : value === "true" ? true : value === "false" ? false : value;
        state.detail.doc.ai = await ask(state, "ai_settings", { settings: { [field]: next } });
      }
      if (action === "locate") await readThread(state, notice.comment_id);
      if (action === "list") {
        const result = await ask(state, "list", { cursor: state.next });
        mergeComments(state, result.comments);
        state.result.status = result.status;
        state.paged = true;
        state.next = result.next || "";
      }
      if (action === "replies") {
        const result = await ask(state, "replies", { comment, cursor: thread.next });
        mergeComments(state, [{ id: comment, replies: result.replies, next: result.next || "", repliesPaged: true }]);
      }
      if (action === "resolve" || action === "reopen") {
        const label = action === "resolve" ? tx("doc.resolveComment", "解决评论") : tx("doc.reopenComment", "重开评论");
        if (await review(label, title, "", label)) {
          const result = await ask(state, action, { comment });
          thread.solved = result.solved;
          mergeComments(state, result.comments);
          if (result.status === "refresh_failed") state.error = tx("doc.refreshFailed", "评论状态已更新，暂时无法刷新。");
        }
      }
      if (action === "review") {
        const text = draft.text.trim();
        const includeFooter = state.mode === "ai" && !state.detail.doc?.no_footer && draft.footer !== false;
        const prepared = await ask(state, "prepare_reply", { comment, text, ...(includeFooter ? { ai_footer: true } : {}) });
        const sendText = prepared.text || text;
        const reviewTitle = includeFooter
          ? tx("doc.confirmReplyFooterTitle", "确认附带 AI 尾标回复")
          : tx("doc.confirmReplyTitle", "确认以本人身份回复");
        if (await review(reviewTitle, `${title} · ${prepared.account}`, sendText, tx("doc.confirmSend", "确认发送"), [], state.detail.lark)) {
          try {
            const claim = draft.reminder ? { ...await draftClaim(draft.reminder, text), draft_text: text } : {};
            const result = await ask(state, "reply", { comment, text: sendText, ref: prepared.ref, proof: prepared.proof, ...claim });
            mergeComments(state, result.comments || (result.reply ? [{ id: comment, replies: [result.reply] }] : []));
            if (result.status === "refresh_failed" || !result.reply) state.error = tx("doc.replyRefreshFailed", "回复已发送，请稍后刷新查看。");
            if (draft.reminder) reminderUsed(draft.reminder);
            discardDraft(state, key);
          } catch (err) {
            if (err.code === "uncertain") draft.uncertain = true;
            throw err;
          }
        }
      }
      if (action === "handoff") {
        const text = draft.text || "";
        const threadText = thread ? (thread.replies || []).map((r) => r.text).join("\n") : currentNotice(state)?.text || "";
        const parts = [
          ["quote", tx("doc.quoteAria", "被批注原文"), thread?.quote],
          ["thread", tx("doc.timelineAria", "评论与回复"), threadText],
          ["link", tx("doc.sourceFeishu", "飞书来源"), state.detail.doc?.url],
        ].filter(([, , text]) => text);
        const confirmed = await review(tx("doc.confirmHandoffTitle", "确认交办给 Duomu"), title, text, tx("doc.confirmHandoff", "确认交办"), parts);
        if (confirmed) {
          const excerpts = parts.filter(([id]) => id !== "link" && !confirmed.omit.includes(id)).map(([, , text]) => text);
          const result = await ask(state, "handoff", { comment, notice: comment ? "" : notice?.id || "", text, excerpts,
            source_link: parts.some(([id]) => id === "link") && !confirmed.omit.includes("link") });
          discardDraft(state, key);
          const href = duomuMainRoute.canonical(result.href || "");
          const action = href === duomuMainRoute.home || duomuMainRoute.entryLink.test(href)
            ? { label: tx("doc.openDuomu", "打开 Duomu"), onClick: () => { location.hash = href; } } : undefined;
          toast(tx("doc.handedOff", "已交办给 Duomu"), "", { action });
        }
      }
    }

    document.addEventListener("input", (event) => {
      if (!event.target.matches("[data-doc-input]")) return;
      const card = cardOf(event.target), state = options(card.dataset.docCard), key = draftKey(state);
      const draft = state.drafts.get(key) || {};
      draft.text = event.target.value;
      if (draft.reminder) editDraft?.(draft.reminder, draft.text);
      state.drafts.set(key, draft);
      drafts.set(state.id, state.drafts);
      const preview = card.querySelector('[data-doc-action="review"]');
      const thread = state.threads.get(state.thread);
      if (preview) preview.disabled = !canReplyTo(state, thread, draft) || !draft.text.trim();
    });
    document.addEventListener("change", (event) => {
      const control = event.target;
      if (control.matches("[data-doc-draft-footer]")) {
        const card = cardOf(control), state = options(card.dataset.docCard), key = draftKey(state);
        const draft = state.drafts.get(key) || {};
        draft.footer = control.checked;
        state.drafts.set(key, draft);
        drafts.set(state.id, state.drafts);
        return;
      }
      if (!control.matches("[data-doc-filter]")) return;
      const card = cardOf(control), state = options(card.dataset.docCard);
      state.filter = control.value;
      if (state.filter === "open" && state.threads.get(state.thread)?.solved) {
        state.thread = [...state.threads.values()].find((thread) => !thread.solved)?.id || "";
        state.scroll = 0;
      }
      redraw(state, "[data-doc-filter]");
    });
    document.addEventListener("click", async (event) => {
      const button = event.target.closest("[data-doc-mode], [data-doc-thread], [data-doc-notice], [data-doc-action], .doc-card [data-inline-emoji]");
      if (!button) return;
      const state = options(cardOf(button).dataset.docCard);
      const { docMode, docThread, docNotice, docAction, inlineEmoji } = button.dataset;
      if (inlineEmoji !== undefined) {
        window.duomuInboxEmoji.click(button, state.detail.lark, button.closest(".conv-dock")?.querySelector("[data-doc-input]"), event);
        return;
      }
      if (docAction === "ai-panel") { state.settingsOpen = !state.settingsOpen; redraw(state, '[data-doc-action="ai-panel"]'); return; }
      if (docMode) { state.mode = docMode; redraw(state, '[data-doc-mode][aria-pressed="true"]'); return; }
      if (docThread) { await readThread(state, docThread); redraw(state, '[data-doc-thread][aria-pressed="true"]'); return; }
      if (docNotice) { selectNotice(state, docNotice); redraw(state, `${button.closest(".doc-notices") ? ".doc-notices" : ".doc-threads"} [data-doc-notice="${CSS.escape(docNotice)}"]`); return; }
      const key = draftKey(state), draft = state.drafts.get(key) || {};
      const thread = state.threads.get(state.thread);
      if (["generate", "review", "handoff"].includes(docAction)) state.drafts.set(key, draft);
      if (docAction === "discard") {
        const cancelRef = draft.waiting ? (draft.id || draft.clientRef || "") : "";
        draft.waiting = false;
        draft.abortSleep?.();
        if (draft.reminder) editDraft?.(draft.reminder, "");
        discardDraft(state, key);
        redraw(state);
        if (cancelRef) {
          try { await ask(state, "cancel_draft", { ref: cancelRef }); }
          catch (err) { console.debug("document draft cancellation:", err.message); }
        }
        return;
      }
      if (docAction === "generate") {
        if (draft.waiting) return;
        drafts.set(state.id, state.drafts);
        void generate(state, draft, thread, key);
        return;
      }
      if (state.busy) return;
      state.busy = true;
      button.disabled = true;
      state.error = "";
      try { await act(state, docAction, thread, draft, key, button); }
      catch (err) {
        state.error = err.message;
      }
      finally {
        state.busy = false;
        const focusSel = docAction === "ai-toggle"
          ? '[data-doc-action="ai-toggle"]'
            + (button.dataset.docSetting ? `[data-doc-setting="${CSS.escape(button.dataset.docSetting)}"]` : "")
            + (button.dataset.docValue !== undefined ? `[data-doc-value="${CSS.escape(button.dataset.docValue)}"]` : "")
          : "";
        redraw(state, focusSel);
      }
    });

    return async (detail, target) => {
      const state = sync(detail);
      const isNotice = target.startsWith("n-");
      const notice = isNotice && state.notices.find((row) => row.id === "doc:" + target.slice(2));
      try {
        if (notice?.doc_notice?.comment_id) await readThread(state, notice.doc_notice.comment_id);
        else if (notice) selectNotice(state, notice.id);
        else if (isNotice) throw new Error(tx("doc.noticeUnlocatable", "这条通知暂无法定位"));
        else await readThread(state, target);
      } catch (err) {
        selectNotice(state, notice?.id || "");
        state.linkError = err.message;
      }
      redraw(state);
      return !!state.thread && !state.linkError;
    };
  }
  function prefill(detail, text, reminder) {
    const state = sync(detail);
    if (!state.thread) return false;
    const key = state.thread + ":direct";
    const draft = state.drafts.get(key) || {};
    if (draft.text?.trim()) return false;
    state.drafts.set(key, { ...draft, text, reminder });
    drafts.set(state.id, state.drafts);
    state.mode = "direct";
    redraw(state);
    return true;
  }
  function clear() {
    accountRevision++;
    const card = document.querySelector(".doc-card");
    release(card);
    card?.remove();
    for (const dialog of document.querySelectorAll(".doc-review[open]")) dialog.close("cancel");
    for (const items of drafts.values()) for (const draft of items.values()) {
      draft.waiting = false;
      draft.abortSleep?.();
    }
    drafts.clear();
    states?.clear();
    notifyRedraw?.();
  }
  window.duomuInboxDocs = { bind, clear, mount, prefill, release, render };
})();
