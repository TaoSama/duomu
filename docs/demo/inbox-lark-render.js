// Lark inbox message and topic renderers.
(() => {
  const { svg: ico } = window.duomuIcons;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const LIKE = "THUMBSUP";
  const EMOJI_FALLBACK = {
    THUMBSUP: "👍", HEART: "❤️", LAUGH: "😂", THANKS: "🙏", EYES: "👀", PARTY: "🎉",
    OK: "👌", SMILE: "🙂", OnIt: "👀", SOB: "😭", CLAP: "👏", FIRE: "🔥",
  };
  const AVATAR_TOKENS = [
    "var(--lark-ava-0)", "var(--lark-ava-1)", "var(--lark-ava-2)",
    "var(--lark-ava-3)", "var(--lark-ava-4)", "var(--lark-ava-5)",
  ];
  const avatarColor = (seed) => {
    let h = 0;
    const s = String(seed || "");
    for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0;
    return AVATAR_TOKENS[h % AVATAR_TOKENS.length];
  };
  let esc;
  const rawID = (m) => m.source_id || m.id;
  const availableMessage = (m) => m?.id && (!m.id.startsWith("out:") || m.source_id) && !["system", "recalled"].includes(m.view?.kind);
  const canRecall = (m) => availableMessage(m) && m.mine && m.can_recall;
  const canUrgent = (m) => availableMessage(m) && m.mine && !!m.can_urgent;
  const summary = (m) => duomuInboxMessage.legacyPreview(m?.text).replace(/\s+/g, " ").trim();
  const title = (m) => m?.view?.title || (m?.view?.forward ? m.view.subtitle : [...summary(m)].slice(0, 48).join("")) || tx("lark.topicFallback", "话题");
  const emojiCatalog = (lark) => new Map((lark?.emoji || []).map((e) => [e.key, e]));
  const emojiLabel = (e, key) => e?.label || EMOJI_FALLBACK[key] || key;
  const emojiIcon = (e, key) => {
    const text = esc(EMOJI_FALLBACK[key] || e?.label || key);
    const url = e?.url || "";
    return `<span class="lark-inbox-emoji" aria-hidden="true">${url.startsWith("/api/inbox/avatar?") ? `<img src="${esc(url)}" alt=""><span>${text}</span>` : text}</span>`;
  };
  function reactionRenderer(lark, readOnly = false) {
    let emojis;
    return (m, entries = m.reactions) => {
      if (!entries?.length) return "";
      emojis ??= emojiCatalog(lark);
      const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
      return `<div class="lark-inbox-reactions">${entries.map((r) => {
        const names = (r.names || []).filter(Boolean);
        const count = Math.max(r.count || 0, names.length);
        const label = names.length === count && count > 0 && count <= 2 ? names.join(sep) : tx("lark.peopleCount", "{n} 人", { n: count });
        const emoji = emojis.get(r.key);
        const name = emojiLabel(emoji, r.key);
        const content = `${emojiIcon(emoji, r.key)}<span>${esc(label)}</span>`;
        if (readOnly) {
          return `<span class="lark-inbox-reaction" aria-label="${esc(name)}，${esc(label)}" title="${esc(names.join(sep) || name)}">${content}</span>`;
        }
        const ariaAct = r.mine ? tx("lark.reactUndo", "撤销") : tx("lark.reactAdd", "回应");
        return `<button type="button" class="lark-inbox-reaction" data-lark-reaction="${esc(r.key)}"
          aria-pressed="${!!r.mine}" aria-label="${esc(ariaAct)}${esc(name)}，${esc(label)}" title="${esc(names.join(sep) || name)}">
          ${content}</button>`;
      }).join("")}</div>`;
    };
  }
  const messageAttrs = (m, lark) => lark && availableMessage(m) ? ' data-lark-message tabindex="0" aria-keyshortcuts="Shift+F10 ContextMenu"' : "";
  const button = (attr, icon, text, attrs = "") => `<button type="button" ${attr} ${attrs}>${ico(icon)}<span>${esc(text)}</span></button>`;
  const commentHint = (comments) => comments?.preview ? ` title="${esc(comments.preview)}" aria-description="${esc(comments.preview)}"` : "";
  const commentCount = (root, comments) => Math.max(root.reply_count || 0, comments?.count || 0);
  const openButton = (m, comments) => isRoot(m)
    ? button("data-lark-open-topic", "message-square-text", tx("lark.commentsCount", "{n} 条评论", { n: commentCount(m, comments) }), 'class="conv-chip-btn lark-topic-link"' + commentHint(comments))
    : "";
  const subscribeButton = (m, head = false) => button("data-lark-subscribe", m.subscribed ? "check" : "bookmark-plus", m.subscribed ? tx("lark.subscribed", "已订阅") : tx("lark.subscribe", "订阅"),
    `aria-pressed="${!!m.subscribed}"${head ? ` class="btn small lark-topic-follow" data-msg-id="${esc(m.id)}"` : ""}`);
  const isComment = (m) => !!m.root_id && m.root_id !== rawID(m);
  const isRoot = (m) => availableMessage(m) && m.thread_id && !isComment(m);
  const commentsIn = (msgs, root) => msgs.filter((m) => rawID(m) !== rawID(root) && (m.thread_id === root.thread_id || m.root_id === rawID(root)));

  function commentSummaries(msgs) {
    const summaries = new Map();
    for (const m of msgs) {
      if (!isComment(m)) continue;
      const previous = summaries.get(m.root_id);
      summaries.set(m.root_id, { count: (previous?.count || 0) + 1, preview: [...summary(m)].slice(0, 80).join("") });
    }
    return summaries;
  }

  function topicCard(m, c, lark, reactions, clock, detail = false, unreadAnchor = false, comments) {
    const like = m.reactions?.find((r) => r.key === LIKE), count = commentCount(m, comments);
    const heading = m.view?.kind === "post" ? m.view.title : "";
    let body;
    if (detail || m.view?.forward) {
      const view = heading ? { ...m.view, title: "" } : m.view;
      body = view && (view.kind !== "forward" || view.forward)
        ? duomuInboxMessage.render(view, { convId: c.id, msgId: m.id, lark }) : window.duomuInboxEmoji.text(m.text, lark, duomuInboxMessage.plainText);
    } else {
      const text = duomuInboxMessage.legacyPreview(m.text).trim();
      const preview = heading && text.startsWith(heading) ? text.slice(heading.length).trim() : text;
      body = window.duomuInboxEmoji.text(preview.length > 240 ? preview.slice(0, 240).trimEnd() + "…" : preview, lark);
    }
    const headingHTML = window.duomuInboxEmoji.text(heading, lark);
    const boundary = m.comment_boundary;
    const unreadComments = m.unread_comments && (!boundary || Math.max(boundary.badge, c.read_topics?.[boundary.stream]?.badge || 0) < boundary.last_badge);
    const face = `<span class="conv-ava" aria-hidden="true">${esc((m.sender_name || "?").slice(0, 1))}${m.avatar ? `<img class="inbox-pic" src="${esc(m.avatar)}" alt="" loading="lazy" decoding="async">` : ""}</span>`;
    return `<li class="lark-topic-card" data-msg-id="${esc(m.id)}"${unreadAnchor ? " data-unread-anchor" : ""}>
      <div class="lark-topic-body${detail ? " im-rich" : ""}"${messageAttrs(m, lark)}>
        <div class="lark-topic-meta">${window.duomuInboxProfile?.trigger(c, m, face, esc) ?? face}
          <b>${esc(m.mine ? tx("inbox.you", "你") : m.sender_name || "")}</b><time>${esc(clock(m.at))}</time>${unreadAnchor === "exact" ? `<span class="lark-topic-unread">${tx("lark.firstUnreadTopic", "第一条未读话题")}</span>` : ""}${unreadComments ? `<span class="lark-topic-unread">${tx("lark.unreadComments", "有未读评论")}</span>` : ""}</div>
        ${heading ? `<h3>${detail ? headingHTML : `<button type="button" data-lark-open-topic>${headingHTML}</button>`}</h3>` : ""}
        ${body ? `<div class="lark-topic-content">${body}</div>` : ""}
        ${reactions(m, m.reactions?.filter((r) => r.key !== LIKE))}
      </div>
      <div class="lark-topic-acts">
        ${button("data-lark-like", "thumbs-up", `${like?.mine ? tx("lark.liked", "已赞") : tx("lark.like", "点赞")}${like?.count ? ` ${like.count}` : ""}`, `aria-pressed="${!!like?.mine}"`)}
        ${button("data-lark-open-topic data-lark-comment", "message-square-text", `${tx("lark.comment", "评论")}${count ? ` ${count}` : ""}`, commentHint(comments))}
        ${button("data-lark-forward data-lark-topic-forward", "forward", tx("lark.forward", "转发"))}
        ${subscribeButton(m)}
      </div>
    </li>`;
  }
  function topicFeed(msgs, c, lark, reactions, clock, renderMessage, filter, unreadID, unreadCount, history = "", unreadExact = false) {
    const roots = msgs.filter(isRoot);
    const records = filter === "subscribed" ? roots.filter((m) => m.subscribed) : msgs.filter((m) => !isComment(m));
    const tabs = [["all", tx("inbox.filterAll", "全部")], ["subscribed", tx("lark.tabSubscribed", "我订阅的")]].map(([key, text]) =>
      `<button type="button" data-lark-filter="${key}" aria-pressed="${filter === key}">${text}</button>`).join("");
    const unread = msgs.find((m) => m.id === unreadID);
    const summaries = commentSummaries(msgs);
    const cards = records.map((m, i, list) => {
      const anchor = unread && unreadCount > 0 && (m === unread ||
        (isRoot(m) && (m.thread_id === unread.thread_id || rawID(m) === unread.root_id)));
      return isRoot(m) ? topicCard(m, c, lark, reactions, clock, false, anchor && (unreadExact ? "exact" : true), summaries.get(rawID(m))) : renderMessage(m, i, list, anchor);
    }).join("");
    return `<div class="lark-topic-tabs" aria-label="${esc(tx("lark.filterTopicsAria", "筛选话题"))}">${tabs}</div>
      <ul class="conv-msgs lark-topic-list lark-topic-feed" aria-label="${esc(tx("lark.topicListAria", "话题列表"))}">${history}${cards || `<li class="empty-row">${filter === "subscribed" ? tx("lark.emptySubscribed", "暂无订阅的话题") : tx("lark.emptyTopics", "暂无话题")}</li>`}</ul>`;
  }
  function topicDetail(root, msgs, c, lark, reactions, clock, renderMessage) {
    const comments = commentsIn(msgs, root);
    return `<ul class="conv-msgs lark-topic-list" aria-label="${esc(tx("lark.topicDetailAria", "话题详情"))}">
      ${topicCard(root, c, lark, reactions, clock, true)}
      <li class="lark-topic-comments">${tx("lark.commentsHeading", "评论")} <span>${Math.max(root.reply_count || 0, comments.length)}</span></li>
      ${comments.map(renderMessage).join("")}
      ${comments.length ? "" : `<li class="empty-row">${tx("lark.noComments", "暂无评论")}</li>`}
    </ul>`;
  }

  function messageIndex(messages) {
    const index = new Map();
    for (const message of messages) {
      const id = rawID(message);
      if (!index.has(id)) index.set(id, message);
    }
    return index;
  }

  function messageQuote(quote, messages, topicRoot, lark) {
    if (!quote) return "";
    const prefix = tx("lark.quoteReply", "回复 {name}：", { name: quote.sender_name });
    const label = esc(prefix + quote.summary);
    const body = esc(prefix) + window.duomuInboxEmoji.text(quote.summary, lark);
    const original = rawID(topicRoot || {}) === quote.message_id ? topicRoot
      : messages.get(quote.message_id);
    return original
      ? `<button type="button" class="lark-message-quote" data-conv-jump-quote="${esc(original.id)}" title="${label}">${body}</button>`
      : `<div class="lark-message-quote" title="${label}">${body}</div>`;
  }

  function messageReceipt(c, m) {
    if (c.kind === "group" && m.group_read && m.mine && !m.bot && (!m.ref || m.human) && availableMessage(m)) {
      return window.duomuInboxGroupReceipts.button(m.group_read);
    }
    if (c.kind !== "dm" || c.tags?.includes("bot") || !m.mine || typeof m.peer_read !== "boolean" ||
        !availableMessage(m)) return "";
    const label = m.peer_read ? tx("lark.read", "已读") : tx("lark.unread", "未读");
    return `<span class="lark-message-receipt${m.peer_read ? " read" : ""}" role="img" aria-label="${label}" title="${label}">${ico(m.peer_read ? "circle-check" : "circle")}</span>`;
  }

  function quoteHTML(reply, lark) {
    const cancel = esc(tx("common.cancelQuote", "取消引用"));
    return reply?.message ? `<div class="lark-inbox-quote"><div><b>${reply.mode === "create_topic" ? tx("lark.createTopic", "创建话题") : tx("inbox.replyTitle", "回复")}${reply.message.sender_name ? ` · ${esc(reply.message.mine ? tx("inbox.you", "你") : reply.message.sender_name)}` : ""}</b>
      <span>${window.duomuInboxEmoji.text(duomuInboxMessage.legacyPreview(reply.message.text).trim() || title(reply.message), lark)}</span></div>
      <button type="button" class="icon-btn" data-lark-cancel-reply aria-label="${cancel}" data-tip="${cancel}">${ico("x")}</button></div>` : "";
  }

  async function resolveLinkedTarget(targetID, { detail, active, openTopic, readMessage, quoteMessage }) {
    if (!detail?.lark || !active()) return null;
    const topicMode = !!detail.lark.topic_mode;
    const ordinaryGroup = detail.conv?.kind === "group" && !topicMode;
    const msgs = detail.msgs || [];
    const knownRoot = msgs.find((m) => isRoot(m) && rawID(m) === targetID);
    if (knownRoot) {
      const thread = await openTopic(targetID);
      return thread ? { kind: "topic", thread } : null;
    }
    const knownComment = msgs.find((m) => isComment(m) && rawID(m) === targetID && m.thread_id && m.root_id);
    if (knownComment) {
      const thread = await openTopic(knownComment.root_id, { thread_id: knownComment.thread_id, message_id: targetID });
      return thread ? { kind: "topic", thread, messageId: targetID } : null;
    }
    const knownMsg = ordinaryGroup && msgs.find((m) => availableMessage(m) && rawID(m) === targetID && !isRoot(m) && !isComment(m));
    if (knownMsg) {
      quoteMessage(knownMsg, detail.inboxLang);
      return { kind: "message", message: knownMsg };
    }
    let topicErr = null;
    try {
      const thread = await openTopic(targetID);
      if (thread) return { kind: "topic", thread };
    } catch (err) {
      topicErr = err;
    }
    if (!active()) return null;
    if (!ordinaryGroup) {
      if (topicErr) throw topicErr;
      return null;
    }
    const msg = await readMessage(targetID);
    if (!active() || !msg || !availableMessage(msg)) return null;
    if (isRoot(msg)) {
      const thread = await openTopic(targetID, { thread_id: msg.thread_id, message_id: targetID });
      return thread ? { kind: "topic", thread } : null;
    }
    if (isComment(msg) && msg.root_id && msg.thread_id) {
      const thread = await openTopic(msg.root_id, { thread_id: msg.thread_id, message_id: targetID });
      return thread ? { kind: "topic", thread, messageId: targetID } : null;
    }
    quoteMessage(msg);
    return { kind: "message", message: msg };
  }

  window.duomuInboxLarkRender = {
    init: (escape) => { esc = escape; },
    LIKE, rawID, availableMessage, canRecall, canUrgent, avatarColor, summary, title, emojiCatalog, emojiLabel, emojiIcon,
    reactionRenderer, messageAttrs, button, openButton, subscribeButton, isRoot, isComment, commentsIn, commentSummaries,
    topicCard, topicFeed, topicDetail, messageIndex, messageQuote, messageReceipt, quoteHTML, resolveLinkedTarget,
  };
})();
