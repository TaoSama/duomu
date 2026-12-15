// Inbox conversation detail rendering (split from ext-inbox.js):
// message bubbles, topic feeds, composer dock (reply / AI draft / handoff to Collie), and settings panel.
(() => {
  const tx = (key, vars, zh) => globalThis.CollieI18n?.t(key, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);

  function sendProfile(c) {
    const sendAs = c?.send_as || (c?.owner ? "bot" : "self"), canSend = sendAs !== "none", botSend = sendAs === "bot";
    return { sendAs, canSend, botSend, hasAI: canSend && !botSend && c?.ext !== "wechat" };
  }

  function create(deps) {
    const {
      esc, hhmm, fullTime, md, workerHref, ico, logo,
      extLabel, kindLabel, outLine, dayLabel, avatar, workbenchAvatar, SQUARE,
    } = deps;

    function convPreviewHTML(d, linkedStatus, workbench) {
      const c = d?.conv, clean = c?.ext === "larkx" ? collieInboxMessage.legacyPreview : (text) => text;
      const preview = clean(c?.preview), messages = (d?.msgs || []).map((m) => clean(m.text)).filter(Boolean);
      const backLabel = tx("inbox.backList", null, "返回会话列表");
      return `<div class="card conv-card" data-inbox-conv-preview aria-busy="true">
        <div class="card-h conv-head${workbench ? " wb-conv-head" : ""}">
          <button type="button" class="icon-btn conv-back" data-conv-close aria-label="${esc(backLabel)}" title="${esc(backLabel)}">${ico("chevron-left")}</button>
          ${c ? `<div class="conv-title">${workbench ? workbenchAvatar(c, extLabel(c.ext, c.label || c.ext)) : avatar(c)}<div class="conv-title-meta"><div class="conv-title-name">${esc(c.name || c.chat)}</div></div></div>` : ""}
        </div>
        <div class="conv-stage">
          <div class="conv-preview-msgs">
            ${messages.length ? `<ul class="rows" aria-label="${esc(tx("inbox.localPreviewAria", null, "本地已保留消息"))}">${messages.map((text) => `<li class="empty-row">${esc(text)}</li>`).join("")}</ul>` : preview ? `<div class="empty-row">${esc(preview)}</div>` : ""}
          </div>
          <div class="conv-banner" role="status">${esc(linkedStatus || (messages.length ? tx("inbox.syncingHistory", null, "正在同步完整历史，暂显示本地已保留消息…") : tx("inbox.loadingConv", null, "正在读取会话…")))}</div>
        </div>
      </div>`;
    }

    const RUN_GAP = 5 * 60e3;
    const who = (m) => (!m.human && (m.ref || m.bot)) ? "ai" : m.mine ? "me" : m.sender || m.sender_name || "";
    function messageSender(c, m) {
      const ai = who(m) === "ai", mine = ai ? !c.owner : m.mine;
      const bot = ai && c.owner, pic = bot ? c.avatar : m.avatar;
      const name = bot ? c.name : ai ? "" : m.mine ? tx("inbox.you", null, "你") : m.sender_name || "";
      return { ai, mine, pic, name };
    }
    const startsRun = (m, prev) => !prev || who(prev) !== who(m) || dayLabel(prev.at) !== dayLabel(m.at) || Date.parse(m.at) - Date.parse(prev.at) > RUN_GAP;

    // One message's bubble content, shared by the conversation view and any
    // surface that shows an original inbox message (the knowledge archive).
    function messageBody(c, m, lark = null) {
      const styledRecalled = m.view?.kind === "recalled" && !!c.show_recalled;
      const rich = m.view && (!m.ref || styledRecalled) && (m.view.kind !== "forward" || m.view.forward);
      let text = c.ext === "larkx" ? collieInboxMessage.legacyPreview(m.text) : m.text;
      if (m.view?.kind === "recalled" && !c.show_recalled) {
        text = tx("im.recalledFallback", null, "撤回了一条消息");
      }
      if (c.ext === "larkx" && /^\[合并转发\] [^\r\n]+ 共\d+条:\r?\n/.test(text)) {
        text = text.replace(/^ {2}\d+: \[富文本\](?:[ \t]*\r?\n|[ \t]+)(?=\S)/gm, "");
      }
      const onlyLinkCards = rich && m.view.kind === "post" && !m.view.title && Array.isArray(m.view.nodes) && m.view.nodes.length > 0 && m.view.nodes.every((n) => n && n.kind === "link-card");
      const card = rich && (["card", "calendar", "media", "forward"].includes(m.view.kind) || onlyLinkCards);
      const body = rich ? collieInboxMessage.render(m.view, { convId: c.id, msgId: m.id, lark, showRecalled: !!c.show_recalled })
        : (m.ref && !m.human && m.view?.kind !== "recalled") ? md(m.text) : c.ext === "larkx" ? window.collieInboxEmoji.text(text, lark, collieInboxMessage.plainText) : esc(text);
      return { rich, card, body };
    }

    // Archived messages drawn as a read-only thread: no conversation id, so
    // cards render without actions, and no reply, reaction or receipt chrome.
    function archivedMessagesHTML(c, msgs) {
      const conv = { ...c, id: "" };
      return msgs.map((m, i) => {
        // A line archived without its send time shows no date or time
        // rather than one it was never sent at.
        const prev = msgs[i - 1], day = m.at ? dayLabel(m.at) : "";
        const dayEl = day && (!prev?.at || dayLabel(prev.at) !== day) ? `<li class="conv-day"><span>${esc(day)}</span></li>` : "";
        if (m.view?.kind === "system") return `${dayEl}<li class="conv-sys">${collieInboxMessage.render(m.view)}</li>`;
        const { rich, card, body } = messageBody(conv, m);
        const recalledCls = m.view?.kind === "recalled" && !!c.show_recalled ? (m.view.tone === "cached" ? " recalled" : " recalled recalled-plain") : "";
        const { ai, mine, pic, name } = messageSender(c, m);
        const head = startsRun(m, prev);
        const meta = head ? `<div class="meta">${name ? `<b>${esc(name)}</b>` : ""}${ai ? `<span class="conv-ai">${ico("bot")}${esc(tx("inbox.aiReplyBadge", null, "AI 代答"))}</span>` : ""}${m.at ? `<time title="${esc(fullTime(m.at))}">${esc(hhmm(m.at))}</time>` : ""}</div>` : "";
        return `${dayEl}<li class="conv-msg ${mine ? "me" : "them"}${head ? " head" : ""}">
          ${mine ? "" : `<span class="conv-ava${SQUARE.has(c.ext) ? " sq" : ""}" aria-hidden="true">${head ? `${ai ? ico("bot") : esc((name || "?").slice(0, 1))}${pic ? `<img class="inbox-pic" src="${esc(pic)}" alt="" loading="lazy" decoding="async">` : ""}` : ""}</span>`}
          <div class="conv-body">${meta}<div class="msg conv-bubble${card ? " bare" : ""}${recalledCls} ${rich ? "im-rich" : (m.ref && !m.human) ? "assistant" : ""}">${body}</div></div></li>`;
      }).join("");
    }

    const detailHTML = (cur, detail, trigger, opts = {}) => cur ? detail ? convHTML(detail, trigger, opts) : convPreviewHTML(opts.preview, opts.linkedTopicStatus, opts.workbench)
      : `<div class="card conv-empty-card"><div class="empty-row with-ico">${ico("messages-square")}<div><b>${esc(tx("inbox.pickConvTitle", null, "选一个会话"))}</b><span class="muted">${esc(tx("inbox.pickConvSub", null, "查看时间正序历史、直接回复、AI 帮回或带上下文发给 Collie"))}</span></div></div></div>`;

    const inboxHistoryHTML = (older, topicFeed) => (older?.next || older?.error)
      ? `<li class="conv-history">
          ${older.next ? `<button type="button" class="btn ghost" data-inbox-older ${older.loading ? 'disabled aria-busy="true"' : ""}>${esc(older.loading ? tx("common.loading", null, "正在加载…") : older.error ? tx("inbox.retryOlder", null, "重试加载更早消息") : topicFeed ? tx("inbox.loadOlderTopics", null, "加载更早话题") : tx("inbox.loadOlderMsgs", null, "加载更早消息"))}</button>` : ""}
          ${older.error ? `<span role="status">${esc(older.error)}</span>` : ""}</li>` : "";

    function convHTML(d, trigger, opts = {}) {
      if (!d) return `<div class="card conv-card"><div class="empty-row">${esc(tx("auto.loading", null, "正在读取…"))}</div></div>`;
      const c = d.conv, msgs = d.msgs || [], outs = d.outbox || {};
      if (c.kind === "doc") return window.collieInboxDocs.render(d);
      const workbench = !!opts.workbench, messageAlert = workbench && window.collieWorkbenchMessages.alert(c);
      const chName = extLabel(c.ext, c.label || (c.ext === "wechat" ? "微信" : "飞书"));
      const lark = c.ext === "larkx" && d.lark ? { ...d.lark } : null;
      const { topicRoot, topicMsgs, topicFilter = "all", larkReply, larkPublish } = opts;
      const reactions = lark || topicRoot ? collieInboxLark.reactionRenderer(lark) : null;
      const topicFeed = !!lark?.topic_mode && !topicRoot;
      const kindName = topicRoot ? tx("inbox.topicSuffix", { name: c.name || c.chat }, `${c.name || c.chat} · 话题`) : topicFeed ? tx("inbox.topicGroup", null, "话题群") : kindLabel(c);
      const seg = (name, val, optsList) => `<div class="seg">${optsList.map(([v, l]) => `<button type="button" data-conv-set="${name}" data-v="${v}" class="${String(val) === String(v) ? "on" : ""}">${esc(l)}</button>`).join("")}</div>`;
      const href = c.worker ? workerHref(c.worker) : "";
      const worker = c.worker ? (href ? `<a href="${esc(href)}">${esc(c.worker)} →</a>` : esc(c.worker)) : "";
      // The header shows the product label only; the internal worker technical
      // name stays in the settings panel below where it can be followed.
      const dedicatedLabel = tx("bot.agentTitle", null, "专属 Agent");
      const handling = c.on ? (c.bot_agent || c.handler === "agent" ? dedicatedLabel : tx("inbox.collieHandling", null, "Collie 处理")) : "";
      const subParts = [chName, workbench && c.kind === "group" && !topicRoot && !topicFeed ? tx("inbox.kindGroupFull", null, "群聊") : kindName, workbench ? "" : handling].filter(Boolean);

      const unreadAnchor = topicRoot ? "" : opts.unreadAnchor || "", unreadCount = opts.unreadCount || 0;
      const mentionJump = !topicRoot && opts.mentionJump;
      const { sendAs, canSend, botSend, hasAI } = sendProfile(c);
      const personalSend = botSend && c.ext === "lark-bot" && c.kind === "dm" && c.personal_send;
      const noFooter = !!c.no_footer || botSend;
      const sendMedia = c.send_media || (c.ext === "larkx" ? "none" : (canSend ? "all" : "none"));

      const outTime = (o) => Date.parse(o.done_at || o.at);
      const orderedOuts = Object.values(outs).filter(Boolean).sort((a, b) => outTime(b) - outTime(a));
      const failed = orderedOuts.find((o) => ["failed", "uncertain", "expired"].includes(o.state));
      const sent = orderedOuts.find((o) => o.state === "sent");
      const outAlert = failed && failed.ref !== opts.dismissedOutRef && !(sent && outTime(sent) > outTime(failed))
        ? `<div class="conv-banner warn">${outLine(failed)}<button type="button" class="icon-btn" data-conv-out-alert-close="${esc(failed.ref)}" aria-label="${esc(tx("inbox.closeOutAlert", null, "关闭发件提示"))}">${ico("x")}</button></div>` : "";
      const sentBanner = opts.sentBanner ? `<div class="conv-banner info"><span>${esc(opts.sentBanner)}</span><a href="#/collie">${esc(tx("inbox.viewChatLink", null, "查看对话 →"))}</a><button type="button" class="icon-btn" data-conv-banner-close aria-label="${esc(tx("inbox.closeBanner", null, "关闭提示"))}">${ico("x")}</button></div>` : "";

      let indexedList, quoteIndex;
      const msg = (m, i, list, topicUnreadAnchor = false) => {
        const o = m.ref ? outs[m.ref] : null;
        const day = dayLabel(m.at), prev = list[i - 1];
        const dayEl = !prev || dayLabel(prev.at) !== day ? `<li class="conv-day"><span>${esc(day)}</span></li>` : "";
        const unreadLabel = opts.unreadExact ? (workbench ? tx("inbox.unreadBelow", null, "以下未读") : tx("inbox.firstUnread", null, "第一条未读消息")) : tx("inbox.unreadApprox", null, "未读范围参考");
        const unreadEl = !topicFeed && unreadAnchor && m.id === unreadAnchor && unreadCount > 0 ? `<li class="conv-unread-line" data-unread-anchor><span>${esc(unreadLabel)}</span></li>` : "";
        if (m.view?.kind === "system") return `${dayEl}${unreadEl}<li class="conv-sys" data-msg-id="${esc(m.id || "")}"${topicUnreadAnchor ? " data-unread-anchor" : ""}>${collieInboxMessage.render(m.view)}</li>`;
        const { rich, card, body } = messageBody(c, m, lark);
        const showRecalledStyle = m.view?.kind === "recalled" && !!c.show_recalled;
        const recalledCls = showRecalledStyle ? (m.view.tone === "cached" ? " recalled" : " recalled recalled-plain") : "";
        const { ai, mine, pic, name } = messageSender(c, m);
        const head = !!unreadEl || startsRun(m, prev);
        if (c.ext === "larkx" && m.reply_quote && indexedList !== list) { indexedList = list; quoteIndex = collieInboxLark.messageIndex(list); }
        const quote = c.ext === "larkx" && m.reply_quote ? collieInboxLark.messageQuote(m.reply_quote, quoteIndex, topicRoot, lark) : "";
        const receipt = c.ext === "larkx" ? collieInboxLark.messageReceipt(c, m) : "";
        const metaInBubble = workbench && mine && !rich && (!m.ref || m.human);
        const meta = head ? `<div class="meta">${name ? `<b>${esc(name)}</b>` : ""}${ai ? `<span class="conv-ai">${ico("bot")}${esc(tx("inbox.aiReplyBadge", null, "AI 代答"))}</span>` : ""}${workbench && (name || ai) ? '<span aria-hidden="true">·</span>' : ""}<time title="${esc(fullTime(m.at))}">${esc(hhmm(m.at))}</time></div>` : "";
        return `${dayEl}${unreadEl}<li class="conv-msg ${mine ? "me" : "them"}${head ? " head" : ""}" data-msg-id="${esc(m.id || "")}"${topicUnreadAnchor ? " data-unread-anchor" : ""}>
          ${mine || workbench ? "" : `<span class="conv-ava${SQUARE.has(c.ext) ? " sq" : ""}" aria-hidden="true">${head ? `${ai ? ico("bot") : esc((name || "?").slice(0, 1))}${pic ? `<img class="inbox-pic" src="${esc(pic)}" alt="" loading="lazy" decoding="async">` : ""}` : ""}</span>`}
          <div class="conv-body">${metaInBubble ? "" : meta}
            <div class="msg conv-bubble${card ? " bare" : ""}${recalledCls} ${rich ? "im-rich" : (m.ref && !m.human) ? "assistant" : ""}"${lark ? collieInboxLark.messageAttrs(m, lark) : ""}>${metaInBubble ? meta : ""}${quote}${body}${lark ? reactions(m) : ""}${receipt}</div>
            ${lark && !topicRoot && !topicFeed ? collieInboxLark.openButton(m) : ""}${o ? outLine(o) : ""}</div></li>`;
      };

      let mode = canSend ? (opts.composerMode || "reply") : "collie";
      if (mode === "ai" && !hasAI) mode = "reply";
      const inputText = opts.inputText || "", draft = opts.draft || null;
      const history = topicRoot ? "" : inboxHistoryHTML(opts.older, topicFeed);
      const showUnreadBtn = !!unreadAnchor && unreadCount > 0, ctxN = Math.min(msgs.length, workbench ? 10 : 20);
      const sendLabel = tx("common.send", null, "发送");
      const replyTabLabel = personalSend ? tx("inbox.modeReplyDirect", null, "直接发送") : botSend ? tx("inbox.modeReplyBot", null, "机器人发送") : tx("inbox.modeReplySelf", null, "我直接回复");
      const sendBtnLabel = botSend ? tx("inbox.sendAsBot", null, "以机器人发送") : topicRoot ? tx("inbox.postComment", null, "发表评论") : topicFeed || larkReply?.mode === "create_topic" ? tx("inbox.postTopic", null, "发布话题") : tx("inbox.sendTo", { ch: chName }, `发送到${chName}`);
      const inputHint = personalSend ? tx("inbox.phPersonal", { name: c.name || chName }, `发消息给「${c.name || chName}」…`) : botSend ? tx("inbox.phBot", { ch: chName }, `以机器人身份发到你的${chName}…`) : topicRoot ? tx("inbox.phComment", null, "写评论…") : topicFeed || larkReply?.mode === "create_topic" ? tx("inbox.phTopic", null, "写下话题内容…") : tx("inbox.phReply", { name: c.name || c.chat }, `回复「${c.name || c.chat}」…`);
      const draftTarget = topicRoot ? tx("inbox.draftTargetComment", { title: collieInboxLark.title(topicRoot) }, `确认后在「${collieInboxLark.title(topicRoot)}」下发表评论`)
        : topicFeed || larkReply?.mode === "create_topic" ? tx("inbox.draftTargetTopic", { name: c.name || c.chat }, `确认后在「${c.name || c.chat}」发布话题`) : tx("inbox.draftTargetSend", { ch: chName }, `确认后发往${chName}`);
      const directBtnLabel = topicRoot ? tx("inbox.directComment", null, "直接发表评论") : topicFeed || larkReply?.mode === "create_topic" ? tx("inbox.directTopic", null, "直接发布话题") : tx("inbox.modeReplyDirect", null, "直接发送");
      const directBtnTitle = topicRoot || topicFeed || larkReply?.mode === "create_topic" ? directBtnLabel : tx("inbox.directSendTo", { ch: chName }, `直接发送到${chName}`);
      const attachBtn = `<button type="button" class="icon-btn attach" title="${esc(tx("common.attach", null, "添加图片或文件"))}" aria-haspopup="menu" aria-expanded="false"><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg></button>`;
      const emojiBtn = c.ext === "larkx" ? window.collieInboxEmoji.button(lark) : "";
      const modeTabs = `<div class="conv-modes${hasAI ? "" : " two"}" role="tablist" aria-label="${esc(tx("inbox.modeAria", null, "回复或处理方式"))}">
        <button type="button" role="tab" class="conv-mode${mode === "reply" ? " on" : ""}" aria-selected="${mode === "reply"}" data-conv-mode="reply" ${canSend ? "" : `disabled title="${esc(tx("inbox.modeNoSend", null, "该扩展不支持直接发送"))}"`}>${ico("send")}<span>${esc(replyTabLabel)}</span></button>
        ${hasAI ? `<button type="button" role="tab" class="conv-mode${mode === "ai" ? " on" : ""}" aria-selected="${mode === "ai"}" data-conv-mode="ai">${ico("sparkles")}<span>${esc(tx("inbox.modeAi", null, "AI 帮回"))}</span></button>` : ""}
        <button type="button" role="tab" class="conv-mode${mode === "collie" ? " on" : ""}" aria-selected="${mode === "collie"}" data-conv-mode="collie">${ico("bot")}<span>${esc(tx("inbox.modeCollie", null, "发给 Collie"))}</span></button>
      </div>`;
      const doneButton = !topicRoot && (c.unread > 0 || unreadCount > 0) ? `<button type="button" class="btn small ghost" data-wb-inbox-done>${esc(messageAlert ? tx("inbox.markSeen", null, "标为已看") : tx("inbox.noReplyNeeded", null, "不用回"))}</button>` : "";
      const handoffButton = mode !== "collie" ? `<button type="button" class="btn small" data-conv-mode="collie">${esc(tx("inbox.handoffBtn", null, "交给 Collie"))}</button>` : "";
      const shortcutHint = (action) => opts.sendShortcut ? `<span class="conv-shortcut muted">${esc(opts.sendShortcut)} ${esc(action)}</span>` : "";
      const assistBar = (action, tools = "", shortcut = "") => `<div class="cbar conv-cbar wb-conv-actions">
        ${action}${handoffButton}${doneButton}<span class="spacer"></span>${tools}
        <details class="wb-conv-modes"><summary class="icon-btn" title="${esc(tx("inbox.replyMethod", null, "回复方式"))}" aria-label="${esc(tx("inbox.replyMethod", null, "回复方式"))}">${ico("ellipsis")}</summary>${modeTabs}</details>
        ${shortcut ? shortcutHint(shortcut) : ""}
      </div>`;
      const last = workbench && (topicRoot ? topicMsgs || [] : msgs).findLast((m) => m.text?.trim() && !["recalled", "system"].includes(m.view?.kind));
      const recent = workbench ? last?.text || (topicRoot ? topicRoot.text : c.preview) || "" : "";
      const excerpt = recent && c.ext === "larkx" ? collieInboxMessage.legacyPreview(recent) : recent;
      const chars = [...excerpt.replace(/\s+/g, " ").trim()];
      const assistHead = !workbench ? "" : chars.length
        ? `<div class="wb-conv-assist-head">${ico("sparkles")}<b>${esc(tx("inbox.recentMsg", null, "最近消息"))}</b>${mode !== "collie" ? `<span class="muted">${esc(tx("inbox.sentByYou", null, "· 由你发送"))}</span>` : ""}</div>
          <div class="wb-conv-summary">${esc(chars.length <= 180 ? chars.join("") : chars.slice(0, 180).join("") + "…")}</div>`
        : `<div class="wb-conv-assist-head">${ico("sparkles")}<b>${esc(mode === "collie" ? tx("inbox.handoffBtn", null, "交给 Collie") : tx("inbox.replyTitle", null, "回复"))}</b></div>`;

      const draftProgress = (label) => `<span class="conv-draft-title"><span class="spinner small" aria-hidden="true"></span><b data-draft-stage role="status">${esc(label)}</b><span class="muted conv-draft-elapsed" data-draft-elapsed></span></span>`;
      let dockBody = "";
      if (mode === "reply" && topicFeed && !larkPublish) {
        const pub = `<button type="button" class="btn primary small" data-lark-publish>${ico("plus")}${esc(tx("inbox.postTopic", null, "发布话题"))}</button>`;
        dockBody = workbench ? assistBar(pub) : `<div class="lark-publish-row"><button type="button" class="btn primary" data-lark-publish>${ico("plus")}${esc(tx("inbox.postTopic", null, "发布话题"))}</button></div>`;
      } else if (mode === "reply") {
        // The hint names the sending bot, never the group conversation. A DM's
        // conv name is the bot itself, so keep the old fallback there; a group
        // without bot_name falls back to the channel label instead of the group name.
        const larkBotName = c.bot_name || (c.kind === "dm" ? (c.name || chName) : chName);
        const replyHint = personalSend ? tx("inbox.hintPersonal", null, "以你的飞书账号发文字给机器人。图片和文件可用机器人身份发送。")
          : botSend ? (c.ext === "lark-bot"
            ? (sendMedia === "all" ? tx("inbox.hintLarkBotAll", { name: larkBotName }, `以机器人「${larkBotName}」身份发送到飞书，支持文字、图片和文件`) : tx("inbox.hintLarkBotText", { name: larkBotName }, `以机器人「${larkBotName}」身份发送到飞书，支持文字`))
            : tx("inbox.hintWechatBot", { ch: chName, name: c.name || chName }, `${chName}仅支持以机器人「${c.name || chName}」身份发到你的${chName}（不能以你本人身份发送，支持文字/图片/文件）`))
          : (sendMedia === "images" ? tx("inbox.hintSelfImg", { ch: chName }, `以你本人身份直接发送到${chName}，支持文字和图片，不带 AI 尾标`) : tx("inbox.hintSelfText", { ch: chName }, `以你本人身份直接发送到${chName}，不带 AI 尾标`));
        const topicCancel = topicFeed && larkPublish ? `<button type="button" class="btn small ghost" data-lark-cancel-reply>${esc(tx("common.cancel", null, "取消"))}</button>` : "";
        const shortenSend = workbench && !topicRoot && !topicFeed && larkReply?.mode !== "create_topic";
        const sendReply = `<button type="button" class="btn ${personalSend ? "" : "primary "}small conv-act-btn" data-conv-send-reply${shortenSend ? ` title="${esc(sendBtnLabel)}"` : ""}>${ico("send")}<span>${esc(shortenSend && !personalSend ? sendLabel : sendBtnLabel)}</span></button>`;
        const sendPersonal = personalSend ? `<button type="button" class="btn primary small conv-act-btn" data-conv-send-reply data-conv-send-personal${workbench ? ` title="${esc(tx("inbox.sendAsSelf", null, "以本人发送"))}"` : ""}>${ico("send")}<span>${esc(workbench ? sendLabel : tx("inbox.sendAsSelf", null, "以本人发送"))}</span></button>` : "";
        const showHint = !workbench || botSend;
        dockBody = `${showHint ? `<div class="conv-dock-hint">${workbench ? "" : logo(c.ext)}<span>${esc(replyHint)}</span></div>` : ""}
          <div class="cbox conv-cbox" data-send-media="${esc(sendMedia)}"><div class="files" hidden></div><div class="conv-media-warn" data-conv-media-warn hidden></div>
            ${larkReply ? collieInboxLark.quoteHTML(larkReply, lark) : ""}
            <textarea class="conv-input" rows="${workbench ? 2 : 1}" data-conv-input placeholder="${esc(inputHint)}">${esc(inputText)}</textarea>
            ${workbench ? assistBar(sendPersonal || sendReply, `${personalSend ? sendReply : ""}${attachBtn}${emojiBtn}${topicCancel}`, sendLabel) : `<div class="cbar conv-cbar">${attachBtn}${emojiBtn}<span class="spacer"></span>${shortcutHint(sendLabel)}${topicCancel}${sendReply}${sendPersonal}</div>`}
            <input type="file" multiple hidden></div>`;
      } else if (mode === "ai") {
        if (draft && draft.loading && !draft.text) {
          dockBody = `<div class="conv-draft conv-draft-wait"><div class="conv-draft-head"><span class="conv-draft-status">${draftProgress(tx("inbox.drafting", null, "正在起草回复…"))}<span class="muted conv-draft-context">${esc(tx("inbox.draftEditable", null, "生成后可编辑草稿"))}</span></span><button type="button" class="btn small ghost" data-conv-draft-cancel>${esc(tx("common.cancel", null, "取消"))}</button></div></div>${workbench ? assistBar("") : ""}`;
        } else if (draft && draft.text) {
          const discard = `<button type="button" class="btn small ghost conv-draft-discard-foot" data-conv-draft-cancel>${esc(tx("inbox.discard", null, "放弃"))}</button>`;
          const confirm = `<button type="button" class="btn primary small" data-conv-draft-send ${draft.loading ? "disabled" : ""} title="${esc(directBtnTitle)}">${ico("send")}<span>${esc(directBtnLabel)}</span></button>`;
          const reminder = draft.source === "reminder";
          const selfContext = tx("inbox.reminderDraftSelf", { ch: chName }, `来自主对话 · 将以你本人身份发往${chName}，尚未发出`);
          const footerContext = tx("inbox.reminderDraftFooter", { ch: chName }, `来自主对话 · 将附带 AI 尾标发往${chName}，尚未发出`);
          const context = reminder ? (draft.footer ? footerContext : selfContext) : tx("inbox.draftNotSent", { target: draftTarget }, `${draftTarget}，尚未发出`);
          const title = reminder ? tx("inbox.prefilledDraftTitle", null, "预填草稿") : tx("inbox.aiDraftTitle", null, "AI 草稿");
          const regenerate = `<button type="button" class="conv-chip-btn" data-conv-draft-refine="regenerate" title="${esc(tx("inbox.regenerateTitle", null, "让 AI 按最近消息重新生成"))}" ${draft.loading ? "disabled" : ""}>${ico("refresh-cw")}<span>${esc(tx("inbox.regenerate", null, "重写"))}</span></button>`;
          const footer = noFooter ? `<span class="muted conv-draft-note">${esc(tx("inbox.draftedBy", { via: draft.via || "Collie" }, `由 ${draft.via || "Collie"} 起草`))}</span>` : `<label class="conv-draft-opt"><input type="checkbox" data-conv-draft-footer ${draft.footer ? "checked" : ""} ${draft.loading ? "disabled" : ""}><span>${esc(tx("inbox.attachAiFooter", null, "附带 AI 代答尾标"))}</span></label>`;
          dockBody = `<div class="conv-draft"><div class="conv-draft-head"><span class="conv-draft-status">${draft.loading ? draftProgress(tx("inbox.rewriting", null, "改写中…")) : `<span class="conv-draft-title">${ico("sparkles")}<b>${esc(title)}</b></span>`}<span class="muted conv-draft-context"${reminder ? ` data-conv-draft-context data-self-context="${esc(selfContext)}" data-footer-context="${esc(footerContext)}"` : ""}>${esc(context)}</span></span>
              <div class="conv-draft-tools"><button type="button" class="conv-chip-btn" data-conv-draft-refine="shorter" ${draft.loading ? "disabled" : ""}>${esc(draft.loading ? tx("inbox.rewriting", null, "改写中…") : tx("inbox.refineShorter", null, "更简短"))}</button><button type="button" class="conv-chip-btn" data-conv-draft-refine="formal" ${draft.loading ? "disabled" : ""}>${esc(tx("inbox.refineFormal", null, "更正式"))}</button>${regenerate}<button type="button" class="icon-btn" data-conv-draft-cancel aria-label="${esc(tx("inbox.cancelDraft", null, "取消草稿"))}" title="${esc(tx("inbox.discardDraft", null, "放弃草稿"))}">${ico("x")}</button></div></div>
              <div class="cbox conv-cbox" data-send-media="${sendMedia === "none" ? "draft" : esc(sendMedia)}"><div class="files" hidden></div><div class="conv-media-warn" data-conv-media-warn hidden></div>
                <textarea class="conv-draft-text" rows="${workbench ? 2 : 3}" data-conv-draft-text aria-label="${esc(tx("inbox.editAiDraftAria", null, "编辑 AI 起草的回复"))}" ${draft.loading ? "disabled" : ""}>${esc(draft.text)}</textarea>
                ${workbench ? assistBar(confirm, `${footer}${attachBtn}${emojiBtn}${discard}`, sendLabel) : `<div class="cbar conv-cbar conv-draft-foot">${attachBtn}${emojiBtn}${footer}<span class="spacer"></span><div class="conv-draft-acts">${shortcutHint(sendLabel)}${discard}${confirm}</div></div>`}
                <input type="file" multiple hidden></div></div>`;
        } else {
          const generate = `<button type="button" class="btn primary small conv-act-btn" data-conv-draft-gen ${draft?.loading ? "disabled" : ""}>${ico("sparkles")}<span>${esc(draft?.loading ? tx("inbox.genDrafting", null, "起草中…") : tx("inbox.genDraft", null, "生成草稿"))}</span></button>`;
          const direct = `<button type="button" class="btn small conv-act-btn" data-conv-send-reply data-conv-ai-direct ${inputText.trim() ? "" : "hidden"} title="${esc(directBtnTitle)}">${ico("send")}<span>${esc(directBtnLabel)}</span></button>`;
          const draftSc = tx("inbox.shortcutDraft", null, "起草");
          dockBody = `<div class="conv-dock-hint">${ico("sparkles")}<span>${esc(tx("inbox.aiHint", null, "AI 读取最近消息起草回复；若框内已是成品，可直接发送跳过起草"))}</span></div>
            <div class="conv-quick-row">
              <button type="button" class="conv-chip-btn" data-conv-ai-quick="先回复收到，告知我会跟进">${esc(tx("inbox.quickAck", null, "先回收到"))}</button>
              <button type="button" class="conv-chip-btn" data-conv-ai-quick="说明正在排查，有进展同步">${esc(tx("inbox.quickProg", null, "同步进展"))}</button>
              <button type="button" class="conv-chip-btn" data-conv-ai-quick="礼貌说明改期到明天下午">${esc(tx("inbox.quickResched", null, "礼貌改期"))}</button>
            </div>
            <div class="cbox conv-cbox" data-send-media="draft"><div class="files" hidden></div><div class="conv-media-warn" data-conv-media-warn hidden></div>
              <textarea class="conv-input" rows="${workbench ? 2 : 1}" data-conv-input placeholder="${esc(tx("inbox.aiInputPh", null, "输入回复意图（或直接粘贴草稿后点「直接发送」）…"))}">${esc(inputText)}</textarea>
              ${workbench ? assistBar(`${direct}${generate}`, attachBtn, draftSc) : `<div class="cbar conv-cbar">${attachBtn}<span class="spacer"></span>${shortcutHint(draftSc)}${direct}${generate}</div>`}
              <input type="file" multiple hidden></div>`;
        }
      } else {
        const askBtn = `<button type="button" class="btn primary small conv-act-btn" data-conv-send-collie${messageAlert ? " data-wb-inbox-watch" : ""}>${ico("bot")}<span>${esc(messageAlert ? tx("inbox.watchAlertBtn", null, "交给 Collie 盯着") : workbench ? tx("inbox.handoffBtn", null, "交给 Collie") : tx("inbox.modeCollie", null, "发给 Collie"))}</span></button>`;
        const handoffContext = !workbench || ctxN ? tx("inbox.handoffCtx", { name: c.name || c.chat, n: ctxN || 1 }, `附带「${c.name || c.chat}」最近 ${ctxN || 1} 条消息上下文 · `) : "";
        const handoffHint = `<div class="conv-dock-hint">${ico("bot")}<span>${esc(handoffContext + tx("inbox.handoffOnly", { ch: chName }, `仅发给 Collie，不发回${chName}`))}</span></div>
          <div class="conv-quick-row">
            <button type="button" class="conv-chip-btn" data-conv-collie-quick="帮我总结这个会话的重点结论和待办">${esc(tx("inbox.collieQuickSum", null, "总结要点"))}</button>
            <button type="button" class="conv-chip-btn" data-conv-collie-quick="根据会话里提到的报错和需求，帮我查一下相关代码">${esc(tx("inbox.collieQuickCode", null, "查相关代码"))}</button>
            <button type="button" class="conv-chip-btn" data-conv-collie-quick="把会话里需要我处理的事情列个清单">${esc(tx("inbox.collieQuickTodo", null, "提取待办"))}</button>
          </div>`;
        const handoffInput = `<textarea class="conv-input" rows="${workbench ? 2 : 1}" data-conv-input placeholder="${esc(tx("inbox.collieInputPh", null, "让 Collie 总结、查代码或派活处理…"))}">${esc(inputText)}</textarea>`;
        dockBody = `${messageAlert ? "" : handoffHint}<div class="cbox conv-cbox" data-send-media="all"><div class="files" hidden></div>
            ${messageAlert ? `<details class="wb-conv-watch-options"${inputText ? " open" : ""}><summary>${esc(tx("inbox.extraNotes", null, "补充说明"))}</summary>${handoffHint}${handoffInput}</details>` : handoffInput}
            ${workbench ? assistBar(askBtn, attachBtn, sendLabel) : `<div class="cbar conv-cbar">${attachBtn}<span class="spacer"></span>${shortcutHint(sendLabel)}${askBtn}</div>`}
            <input type="file" multiple hidden></div>`;
      }

      const trig = trigger || "/ai";
      return `<div class="card conv-card${topicRoot ? " lark-topic-conv" : ""}" data-conv-id="${esc(c.id)}">
        <div class="card-h conv-head${topicRoot ? " lark-topic-head" : ""}${workbench ? " wb-conv-head" : ""}">
          ${topicRoot ? `<button type="button" class="icon-btn conv-back lark-topic-back" data-lark-back aria-label="${esc(tx("inbox.backConv", null, "返回会话"))}" title="${esc(tx("inbox.backConv", null, "返回会话"))}">${ico("chevron-left")}</button>`
            : `<button type="button" class="icon-btn conv-back" data-conv-close aria-label="${esc(tx("inbox.backList", null, "返回会话列表"))}" title="${esc(tx("inbox.backList", null, "返回会话列表"))}">${ico("chevron-left")}</button>`}
          <div class="conv-title">${workbench ? workbenchAvatar(c, chName) : avatar(c)}<div class="conv-title-meta">
            <div class="conv-title-name"${c.name && c.name !== c.chat ? ` title="${esc(c.chat)}"` : ""}>${topicRoot ? window.collieInboxEmoji.text(collieInboxLark.title(topicRoot), lark) : esc(c.name || c.chat)}</div>
            <div class="conv-title-sub">${esc(subParts.join(" · "))}</div></div></div>
          <div class="conv-head-acts">
            ${topicRoot ? collieInboxLark.subscribeButton(topicRoot, true) : ""}
            ${workbench ? (opts.linkedTopicStatus ? "" : `<button type="button" class="icon-btn wb-conv-assistant" data-conv-mode="collie" aria-label="${esc(tx("inbox.askCollieAbout", null, "用当前会话问 Collie"))}" title="${esc(tx("inbox.askCollieAbout", null, "用当前会话问 Collie"))}">${ico("sparkles")}</button>`) : `<div class="conv-ai-pill" title="${esc(tx("inbox.handleChatTitle", { trigger: trig }, `处理这个会话：打开后自动响应 ${trig}`))}"><span class="conv-ai-lab">AI</span><button type="button" class="switch" role="switch" aria-checked="${!!c.on}" aria-label="${esc(tx("inbox.handleChat", null, "处理这个会话"))}" data-conv-on></button></div>`}
            <button type="button" class="icon-btn conv-cfg-btn${workbench ? " wb-conv-settings" : ""}${opts.settingsOpen ? " on" : ""}" data-conv-cfg aria-expanded="${!!opts.settingsOpen}" aria-label="${esc(tx("inbox.chatSettings", null, "会话设置"))}" title="${esc(tx("inbox.chatSettingsTitle", null, "会话处理设置"))}">${ico(workbench ? "ellipsis" : "sliders-horizontal")}</button>
          </div>
        </div>
        ${opts.settingsOpen ? `<div class="form conv-settings">
          <div class="conv-rule"><button type="button" class="switch" role="switch" aria-checked="${!!c.on}" aria-label="${esc(tx("inbox.handleChat", null, "处理这个会话"))}" data-conv-on></button><span><b>${esc(tx("inbox.handleChat", null, "处理这个会话"))}</b><small class="muted">${esc(tx("inbox.handleChatHint", { trigger: trig }, `打开后，以 ${trig} 开头的消息交给 agent，并保存会话上下文`))}</small></span></div>
          ${c.on ? `${c.owner ? "" : `<div class="conv-rule"><span class="tm-lab">${esc(tx("inbox.whoTriggers", null, "谁能唤起"))}</span>${seg("anyone", !!c.anyone, [[false, tx("inbox.onlyMe", null, "只有我")], [true, tx("inbox.anyone", null, "任何人")]])}</div>
            ${c.anyone ? (c.ext === "larkx" ? `<div class="conv-rule"><span class="tm-lab conv-danger-label">${esc(tx("inbox.allowDanger", null, "允许危险操作"))}</span><button type="button" class="switch" role="switch" aria-checked="${!!c.allow_dangerous}" aria-label="${esc(tx("inbox.allowDanger", null, "允许危险操作"))}" aria-describedby="conv-danger-desc" data-conv-danger></button></div><p class="ext-warn" id="conv-danger-desc">${tx("inbox.dangerDesc", null, "关时，其他成员唤起的 Agent 不读私人资料、不执行高风险操作。<br>这是模型行为限制。开启后，本会话的任何成员都可以提出此类请求。")}</p>` : `<p class="ext-warn">${esc(tx("inbox.anyoneWarn", null, "任何人都能唤起时，专属 agent 按普通权限在配置的工作目录里工作，安全约束由提示词承担：只对信任的群打开。"))}</p>`) : ""}`}
            <div class="conv-rule"><span class="tm-lab">${esc(tx("inbox.routeTo", null, "交给"))}</span>${c.bot_agent ? `<b>${esc(tx("inbox.botDedicated", null, "机器人专属 Agent"))}</b>` : seg("handler", c.handler, [["collie", "Collie"], ["agent", tx("inbox.dedicatedAgent", null, "专属 agent")]])}${c.bot_agent || c.handler === "agent" ? `<span class="muted">${worker || esc(tx("inbox.startOnFirst", null, "第一次唤起时启动"))}</span>` : ""}</div>` : ""}
        </div>` : ""}
        ${outAlert}${sentBanner}
        <div class="conv-stage">
          ${topicRoot ? collieInboxLark.topicDetail(topicRoot, topicMsgs || msgs, c, lark, reactions, hhmm, msg)
            : topicFeed ? collieInboxLark.topicFeed(msgs, c, lark, reactions, hhmm, msg, topicFilter, unreadAnchor, unreadCount, history, opts.unreadExact)
            : msgs.length || history ? `<ul class="conv-msgs" aria-label="${esc(tx("inbox.recentMsgsAria", null, "最近消息"))}">${history}${msgs.map(msg).join("")}</ul>`
            : `<div class="conv-msgs conv-msgs-empty"><div class="empty-row">${esc((c.ext === "larkx" ? collieInboxMessage.legacyPreview(c.preview) : c.preview || "") || (c.on ? tx("inbox.emptyEnabled", null, "打开以后的消息会出现在这里") : tx("inbox.emptyMsgs", null, "暂无消息")))}</div></div>`}
          ${d.history_connecting ? `<div class="conv-banner info" role="status">${esc(tx("inbox.larkConnecting", null, "正在连接飞书"))}</div>` : d.history_unavailable ? `<div class="conv-banner warn">${esc(tx("inbox.larkHistUnavail", null, "暂时无法从飞书读取最近消息"))}</div>` : ""}
          <div class="conv-jumps" aria-label="${esc(tx("inbox.jumpsAria", null, "消息快速跳转"))}">
            ${mentionJump ? `<button type="button" class="conv-jump conv-jump-unread" data-conv-jump-mention title="${esc(tx("inbox.jumpMentionTitle", null, "跳转到第一条未读 @ 消息"))}" hidden${opts.mentionLoading ? ' aria-busy="true" disabled' : ""}>${ico("arrow-up")}<span>${esc(tx("inbox.jumpMention", null, "@ 你"))}</span></button>` : ""}
            <button type="button" class="conv-jump conv-jump-unread" data-conv-jump-unread title="${esc(opts.unreadExact ? tx("inbox.jumpUnreadExact", null, "跳转到第一条未读") : tx("inbox.jumpUnreadApprox", null, "跳转到未读范围参考"))}"${showUnreadBtn && !mentionJump ? "" : " hidden"}>${ico("arrow-up")}<span>${esc(topicFeed ? tx("inbox.unreadTopics", { n: unreadCount }, `${unreadCount} 个未读话题`) : tx("inbox.unreadMsgs", { n: unreadCount }, `${unreadCount} 条未读`))}</span></button>
            <button type="button" class="conv-jump conv-jump-bottom" data-conv-jump-bottom aria-label="${esc(tx("inbox.jumpBottom", null, "跳到最新消息"))}" title="${esc(tx("inbox.jumpBottom", null, "跳到最新消息"))}" hidden>${ico("arrow-down")}</button>
          </div>
        </div>
        ${opts.linkedTopicStatus ? `<div class="conv-banner" role="status">${esc(opts.linkedTopicStatus)}</div>` : `<div class="conv-dock${workbench ? " wb-conv-assist" : ""}" data-mode="${esc(mode)}">${workbench ? assistHead : modeTabs}<div class="conv-dock-body">${dockBody}</div></div>`}
      </div>`;
    }

    return { convHTML, detailHTML, inboxHistoryHTML, archivedMessagesHTML };
  }

  window.collieExtConv = { create, sendProfile };
})();
