// Inbox conversation detail rendering (split from ext-inbox.js):
// message bubbles, topic feeds, composer dock (reply / AI draft / handoff to Duomu), and settings panel.
(() => {
  const tx = (key, vars, zh) => globalThis.DuomuI18n?.t(key, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);

  function sendProfile(c) {
    const sendAs = c?.send_as || (c?.owner ? "bot" : "self"), canSend = sendAs !== "none", botSend = sendAs === "bot";
    return { sendAs, canSend, botSend, hasAI: canSend && !botSend && c?.ext !== "wechat" };
  }

  function create(deps) {
    const {
      esc, hhmm, fullTime, md, workerHref, ico, logo,
      extLabel, kindLabel, outLine, dayLabel, avatar, avatarImage, SQUARE,
    } = deps;

    const retryButton = () => `<button type="button" class="btn small" data-conv-retry>${esc(tx("common.retry", null, "重试"))}</button>`;
    function bannerHTML(id, state, tone, body, attrs = 'role="status"') {
      const notice = globalThis.duomuInlineNotice?.(id + ":" + state[0], state[1]);
      // Draft sync also uses the hidden link to detect a newly arrived draft.
      return `<div class="conv-banner${tone ? " " + tone : ""}" data-inline-notice${notice?.hidden ? " hidden" : ""} ${attrs}>${body}${notice?.button || ""}</div>`;
    }
    function convPreviewHTML(d, { linkedTopicStatus, loadError, loadSlow, skeleton = "" }) {
      const c = d?.conv, clean = c?.ext === "larkx" ? duomuInboxMessage.legacyPreview : (text) => text;
      const preview = clean(c?.preview), messages = (d?.msgs || []).map((m) => clean(m.text)).filter(Boolean);
      const backLabel = tx("inbox.backList", null, "返回会话列表");
      const status = loadError || (loadSlow ? tx("inbox.loadConvSlow", null, "比平时慢，还在读取…")
        : linkedTopicStatus || (messages.length ? tx("inbox.syncingHistory", null, "正在同步完整历史，暂显示本地已保留消息…") : tx("inbox.loadingConv", null, "正在读取会话…")));
      const retry = loadError || loadSlow ? retryButton() : "";
      const banner = bannerHTML("conv-preview", [c?.id, status], loadError ? "warn" : "", `<span>${esc(status)}</span>${retry}`, loadError ? 'role="alert"' : 'role="status"');
      return `<div class="card conv-card" data-inbox-conv-preview${loadError ? "" : ' aria-busy="true"'}>
        <div class="card-h conv-head">
          <button type="button" class="icon-btn conv-back" data-conv-close aria-label="${esc(backLabel)}" data-tip="${esc(backLabel)}">${ico("chevron-left")}</button>
          ${c ? `<div class="conv-title">${avatar(c)}<div class="conv-title-meta"><div class="conv-title-name">${esc(c.name || c.chat)}</div></div></div>` : ""}
        </div>
        <div class="conv-stage">
          <div class="conv-preview-msgs">
            ${messages.length ? `<ul class="rows" aria-label="${esc(tx("inbox.localPreviewAria", null, "本地已保留消息"))}">${messages.map((text) => `<li class="empty-row">${esc(text)}</li>`).join("")}</ul>` : preview ? `<div class="empty-row">${esc(preview)}</div>` : ""}
            ${messages.length || loadError ? "" : skeleton}
          </div>
          ${banner}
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
    function senderAvatar(c, head, ai, pic, name, message) {
      const fallback = ai ? ico("bot") : esc([...(name || "?")][0]);
      const face = `<span class="conv-ava${SQUARE.has(c.ext) ? " sq" : ""}" aria-hidden="true">${head ? fallback + avatarImage(pic) : ""}</span>`;
      return head && message ? (window.duomuInboxProfile?.trigger(c, message, face, esc) ?? face) : face;
    }
    const startsRun = (m, prev) => !prev || who(prev) !== who(m) || dayLabel(prev.at) !== dayLabel(m.at) || Date.parse(m.at) - Date.parse(prev.at) > RUN_GAP;

    // One message's bubble content, shared by the conversation view and any
    // surface that shows an original inbox message (the knowledge archive).
    function messageBody(c, m, lark = null) {
      // A recalled message whose original the extension kept shows that
      // original, read-only, marked as recalled.
      const original = m.view?.kind === "recalled" ? m.view.original : null;
      if (original) {
        const shown = messageBody({ ...c, id: "" }, { ...m, ref: "", view: original }, lark);
        const tag = `<span class="im-recalled-tag">${esc(tx("im.recalled", null, "（已撤回）"))}</span>`;
        return { rich: shown.rich, card: false, recalled: true, body: `<div class="im-recalled">${shown.body}${tag}</div>` };
      }
      const rich = m.view && !m.ref && (m.view.kind !== "forward" || m.view.forward);
      let text = c.ext === "larkx" ? duomuInboxMessage.legacyPreview(m.text) : m.text;
      if (c.ext === "larkx" && /^\[合并转发\] [^\r\n]+ 共\d+条:\r?\n/.test(text)) {
        text = text.replace(/^ {2}\d+: \[富文本\](?:[ \t]*\r?\n|[ \t]+)(?=\S)/gm, "");
      }
      const onlyLinkCards = rich && m.view.kind === "post" && !m.view.title && Array.isArray(m.view.nodes) && m.view.nodes.length > 0 && m.view.nodes.every((n) => n && n.kind === "link-card");
      const card = rich && (["card", "calendar", "media", "forward"].includes(m.view.kind) || onlyLinkCards);
      const body = rich ? duomuInboxMessage.render(m.view, { convId: c.id, msgId: m.id, lark })
        : (m.ref && !m.human) ? md(m.text) : c.ext === "larkx" ? window.duomuInboxEmoji.text(text, lark, duomuInboxMessage.plainText) : esc(text);
      return { rich, card, body };
    }

    function archivedMessagesHTML(c, msgs) {
      const lark = c.ext === "larkx" && window.duomuInboxLarkRender;
      const index = lark ? lark.messageIndex(msgs) : null;
      const reactions = lark ? lark.reactionRenderer(null, true) : () => "";
      return msgs.map((m, i) => {
        const prev = msgs[i - 1], day = m.at ? dayLabel(m.at) : "";
        const dayEl = day && (!prev?.at || dayLabel(prev.at) !== day) ? `<li class="conv-day"><span>${esc(day)}</span></li>` : "";
        if (m.view?.kind === "system") return `${dayEl}<li class="conv-sys">${duomuInboxMessage.render(m.view)}</li>`;
        const { rich, card, body, recalled } = messageBody({ ...c, id: "" }, m);
        const { ai, mine, pic, name } = messageSender(c, m);
        const head = startsRun(m, prev);
        const quote = lark ? lark.messageQuote(m.reply_quote, index) : "";
        const forward = m.view?.forward ? m.view : m.view?.original?.forward ? m.view.original : null;
        const forwardAttr = forward ? ` data-kb-forward="${esc(JSON.stringify(forward))}"` : "";
        const readerAttr = m.readerLinks ? ` data-kb-reader-links="${esc(JSON.stringify(m.readerLinks))}"` : "";
        const topic = m.root_id || (m.thread_id ? m.id : "");
        const topicAttrs = topic ? ` data-kb-topic-root="${esc(topic)}" data-kb-topic-thread="${esc(m.thread_id || "")}"` : "";
        const locateLabel = tx("larkReader.locateMessage", null, "在会话中定位来源消息");
        const origin = c.ext === "larkx" && c.id?.startsWith("larkx:") && m.id
          ? `<button type="button" class="conv-chip-btn" data-kb-locate-message${topicAttrs} title="${esc(locateLabel)}"${topic ? "" : ` aria-label="${esc(locateLabel)}"`}>${ico(topic ? "message-square-text" : "search")}${topic ? `<span>${esc(tx("lark.topicFallback", null, "话题"))}</span>`
            : `<span class="narrow-hide">${esc(locateLabel)}</span><span class="narrow-only">${esc(tx("larkReader.locateMessageShort", null, "定位原消息"))}</span>`}</button>` : "";
        const meta = head ? `<div class="meta">${name ? `<b>${esc(name)}</b>` : ""}${ai ? `<span class="conv-ai">${ico("bot")}${esc(tx("inbox.aiReplyBadge", null, "AI 代答"))}</span>` : ""}${m.at ? `<time title="${esc(fullTime(m.at))}">${esc(hhmm(m.at))}</time>` : ""}</div>` : "";
        return `${dayEl}<li class="conv-msg ${mine ? "me" : "them"}${head ? " head" : ""}" data-conv-id="${esc(c.id || "")}" data-msg-id="${esc(m.id || "")}"${forwardAttr}${readerAttr}>
          ${mine ? "" : senderAvatar(c, head, ai, pic, name)}
          <div class="conv-body">${meta}<div class="msg conv-bubble${card ? " bare" : ""}${recalled ? " recalled" : ""} ${rich ? "im-rich" : (m.ref && !m.human) ? "assistant" : ""}">${quote}${body}${reactions(m)}</div>${origin}</div></li>`;
      }).join("");
    }

    const detailHTML = (cur, detail, trigger, opts = {}) => cur ? detail ? convHTML(detail, trigger, opts) : convPreviewHTML(opts.preview, opts)
      : `<div class="card conv-empty-card"><div class="empty-row with-ico">${ico("messages-square")}<div><b>${esc(tx("inbox.pickConvTitle", null, "选一个会话"))}</b><span class="muted">${esc(tx("inbox.pickConvSub", null, "查看时间正序历史、直接回复、AI 帮回或带上下文发给 Duomu"))}</span></div></div></div>`;

    const inboxHistoryHTML = (older, topicFeed) => (older?.next || older?.error)
      ? `<li class="conv-history">
          ${older.next ? `<button type="button" class="btn ghost" data-inbox-older ${older.loading ? 'disabled aria-busy="true"' : ""}>${esc(older.loading ? tx("common.loading", null, "正在加载…") : older.error ? tx("inbox.retryOlder", null, "重试加载更早消息") : topicFeed ? tx("inbox.loadOlderTopics", null, "加载更早话题") : tx("inbox.loadOlderMsgs", null, "加载更早消息"))}</button>` : ""}
          ${older.error ? `<span role="status">${esc(older.error)}</span>` : ""}</li>` : "";

    function convHTML(d, trigger, opts = {}) {
      if (!d) return `<div class="card conv-card"><div class="empty-row">${esc(tx("auto.loading", null, "正在读取…"))}</div></div>`;
      const c = d.conv, msgs = d.msgs || [], outs = d.outbox || {};
      if (c.kind === "doc") return window.duomuInboxDocs.render(d);
      globalThis.duomuInlineNotice?.("conv-preview:" + c.id, null);
      if (!d.history_connecting && !d.history_unavailable) globalThis.duomuInlineNotice?.("conv-history:" + c.id, null);
      if (!opts.waitingDraft) globalThis.duomuInlineNotice?.("conv-draft:" + c.id, null);
      if (!opts.linkedTopicStatus) globalThis.duomuInlineNotice?.("conv-topic:" + c.id, null);
      const workbench = !!opts.workbench, messageAlert = workbench && window.duomuWorkbenchMessages.alert(c);
      const chName = extLabel(c.ext, c.label || (c.ext === "wechat" ? "微信" : "飞书"));
      const lark = c.ext === "larkx" && d.lark ? { ...d.lark } : null;
      const { topicRoot, topicMsgs, topicFilter = "all", larkReply, larkPublish } = opts;
      const reactions = lark || topicRoot ? duomuInboxLark.reactionRenderer(lark) : null;
      const topicFeed = !!lark?.topic_mode && !topicRoot;
      const chatMsgs = c.ext === "larkx" && c.kind === "group" && !topicRoot && !topicFeed ? msgs.filter((m) => !duomuInboxLark.isComment(m)) : msgs;
      const kindName = topicRoot ? tx("inbox.topicSuffix", { name: c.name || c.chat }, `${c.name || c.chat} · 话题`) : topicFeed ? tx("inbox.topicGroup", null, "话题群") : kindLabel(c);
      const seg = (name, val, optsList) => `<div class="seg">${optsList.map(([v, l]) => `<button type="button" data-conv-set="${name}" data-v="${v}" class="${String(val) === String(v) ? "on" : ""}">${esc(l)}</button>`).join("")}</div>`;
      const href = c.worker ? workerHref(c.worker) : "";
      const worker = c.worker ? (href ? `<a href="${esc(href)}">${esc(c.worker)} →</a>` : esc(c.worker)) : "";
      // The header shows the product label only; the internal worker technical
      // name stays in the settings panel below where it can be followed.
      const dedicatedLabel = tx("bot.agentTitle", null, "专属 Agent");
      const handling = c.on ? (c.bot_agent || c.handler === "agent" ? dedicatedLabel : tx("inbox.duomuHandling", null, "Duomu 处理")) : "";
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
      const closeOutLabel = esc(tx("inbox.closeOutAlert", null, "关闭发件提示"));
      const closeBannerLabel = esc(tx("inbox.closeBanner", null, "关闭提示"));
      const outAlert = failed && failed.ref !== opts.dismissedOutRef && !(sent && outTime(sent) > outTime(failed))
        ? `<div class="conv-banner warn">${outLine(failed)}<button type="button" class="icon-btn" data-conv-out-alert-close="${esc(failed.ref)}" aria-label="${closeOutLabel}" data-tip="${closeOutLabel}">${ico("x")}</button></div>` : "";
      const sentBanner = opts.sentBanner ? `<div class="conv-banner info"><span>${esc(opts.sentBanner)}</span><a href="${duomuMainRoute.home}">${esc(tx("inbox.viewChatLink", null, "查看对话 →"))}</a><button type="button" class="icon-btn" data-conv-banner-close aria-label="${closeBannerLabel}" data-tip="${closeBannerLabel}">${ico("x")}</button></div>` : "";

      const commentSummaries = lark && !topicFeed && !topicRoot ? duomuInboxLark.commentSummaries(msgs) : null;
      let indexedList, quoteIndex;
      const msg = (m, i, list, topicUnreadAnchor = false) => {
        const o = m.ref ? outs[m.ref] : null;
        const day = dayLabel(m.at), prev = list[i - 1];
        const dayEl = !prev || dayLabel(prev.at) !== day ? `<li class="conv-day"><span>${esc(day)}</span></li>` : "";
        const unreadLabel = opts.unreadExact ? (workbench ? tx("inbox.unreadBelow", null, "以下未读") : tx("inbox.firstUnread", null, "第一条未读消息")) : tx("inbox.unreadApprox", null, "未读范围参考");
        const unreadEl = !topicFeed && unreadAnchor && m.id === unreadAnchor && unreadCount > 0 ? `<li class="conv-unread-line" data-unread-anchor><span>${esc(unreadLabel)}</span></li>` : "";
        if (m.view?.kind === "system") return `${dayEl}${unreadEl}<li class="conv-sys" data-msg-id="${esc(m.id || "")}"${topicUnreadAnchor ? " data-unread-anchor" : ""}>${duomuInboxMessage.render(m.view)}</li>`;
        const { rich, card, body, recalled } = messageBody(c, m, lark);
        const { ai, mine, pic, name } = messageSender(c, m);
        const head = !!unreadEl || startsRun(m, prev);
        if (c.ext === "larkx" && m.reply_quote && indexedList !== list) { indexedList = list; quoteIndex = duomuInboxLark.messageIndex(list); }
        const quote = c.ext === "larkx" && m.reply_quote ? duomuInboxLark.messageQuote(m.reply_quote, quoteIndex, topicRoot, lark) : "";
        const receipt = c.ext === "larkx" ? duomuInboxLark.messageReceipt(c, m) : "";
        const hasGroupReceipt = c.kind === "group" && !!receipt;
        const bubble = `<div class="msg conv-bubble${card ? " bare" : ""}${recalled ? " recalled" : ""} ${rich ? "im-rich" : (m.ref && !m.human) ? "assistant" : ""}"${lark ? duomuInboxLark.messageAttrs(m, lark) : ""}>${quote}${body}${lark ? reactions(m) : ""}${hasGroupReceipt ? "" : receipt}</div>`;
        const meta = head ? `<div class="meta">${name ? `<b>${esc(name)}</b>` : ""}${ai ? `<span class="conv-ai">${ico("bot")}${esc(tx("inbox.aiReplyBadge", null, "AI 代答"))}</span>` : ""}<time title="${esc(fullTime(m.at))}">${esc(hhmm(m.at))}</time></div>` : "";
        return `${dayEl}${unreadEl}<li class="conv-msg ${mine ? "me" : "them"}${head ? " head" : ""}" data-msg-id="${esc(m.id || "")}"${topicUnreadAnchor ? " data-unread-anchor" : ""}>
          ${mine ? "" : senderAvatar(c, head, ai, pic, name, m)}
          <div class="conv-body">${meta}
            ${hasGroupReceipt ? `<div class="conv-bubble-line">${bubble}${receipt}</div>` : bubble}
            ${lark && !topicRoot && !topicFeed ? duomuInboxLark.openButton(m, commentSummaries?.get(m.source_id || m.id)) : ""}${o ? outLine(o) : ""}</div></li>`;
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
      const draftTarget = topicRoot ? tx("inbox.draftTargetComment", { title: duomuInboxLark.title(topicRoot) }, `确认后在「${duomuInboxLark.title(topicRoot)}」下发表评论`)
        : topicFeed || larkReply?.mode === "create_topic" ? tx("inbox.draftTargetTopic", { name: c.name || c.chat }, `确认后在「${c.name || c.chat}」发布话题`) : tx("inbox.draftTargetSend", { ch: chName }, `确认后发往${chName}`);
      const directBtnLabel = topicRoot ? tx("inbox.directComment", null, "直接发表评论") : topicFeed || larkReply?.mode === "create_topic" ? tx("inbox.directTopic", null, "直接发布话题") : tx("inbox.modeReplyDirect", null, "直接发送");
      const directBtnTitle = topicRoot || topicFeed || larkReply?.mode === "create_topic" ? directBtnLabel : tx("inbox.directSendTo", { ch: chName }, `直接发送到${chName}`);
      const attachLabel = esc(tx("common.attach", null, "添加图片或文件"));
      const attachBtn = `<button type="button" class="icon-btn attach" aria-label="${attachLabel}" data-tip="${attachLabel}" aria-haspopup="menu" aria-expanded="false"><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg></button>`;
      const emojiBtn = c.ext === "larkx" ? window.duomuInboxEmoji.button(lark) : "";
      const mentionBtn = (key, disabled = false) => c.ext === "larkx" ? (globalThis.duomuInboxMention?.button(c, key, disabled) || "") : "";
      const mentionPills = (key, text) => c.ext === "larkx" ? (globalThis.duomuInboxMention?.pillsHTML(c, key, text) || "") : "";
      const modeTabs = `<div class="conv-modes${hasAI ? "" : " two"}" role="tablist" aria-label="${esc(tx("inbox.modeAria", null, "回复或处理方式"))}">
        <button type="button" role="tab" class="conv-mode${mode === "reply" ? " on" : ""}" aria-selected="${mode === "reply"}" data-conv-mode="reply" ${canSend ? "" : `disabled title="${esc(tx("inbox.modeNoSend", null, "该扩展不支持直接发送"))}"`}>${ico("send")}<span>${esc(replyTabLabel)}</span></button>
        ${hasAI ? `<button type="button" role="tab" class="conv-mode${mode === "ai" ? " on" : ""}" aria-selected="${mode === "ai"}" data-conv-mode="ai">${ico("sparkles")}<span>${esc(tx("inbox.modeAi", null, "AI 帮回"))}</span></button>` : ""}
        <button type="button" role="tab" class="conv-mode${mode === "collie" ? " on" : ""}" aria-selected="${mode === "collie"}" data-conv-mode="collie">${ico("bot")}<span>${esc(tx("inbox.modeDuomu", null, "发给 Duomu"))}</span></button>
      </div>`;
      const doneButton = workbench && !topicRoot && (c.unread > 0 || unreadCount > 0) ? `<button type="button" class="btn small ghost" data-wb-inbox-done>${esc(messageAlert ? tx("inbox.markSeen", null, "标为已看") : tx("inbox.noReplyNeeded", null, "不用回"))}</button>` : "";
      const shortcutHint = (action) => opts.sendShortcut ? `<span class="conv-shortcut muted">${esc(opts.sendShortcut)} ${esc(action)}</span>` : "";
      const composerBar = (tools, actions, shortcut = "", extraClass = "") => `<div class="cbar conv-cbar${extraClass}">
        ${tools}<span class="spacer"></span>${doneButton}${shortcut ? shortcutHint(shortcut) : ""}${actions}
      </div>`;
      const last = workbench && (topicRoot ? topicMsgs || [] : msgs).findLast((m) => m.text?.trim() && !["recalled", "system"].includes(m.view?.kind));
      const recent = workbench ? last?.text || (topicRoot ? topicRoot.text : c.preview) || "" : "";
      const excerpt = recent && c.ext === "larkx" ? duomuInboxMessage.legacyPreview(recent) : recent;
      const chars = [...excerpt.replace(/\s+/g, " ").trim()];
      const assistHead = workbench && chars.length
        ? `<div class="conv-dock-hint wb-conv-recent"><b>${esc(tx("inbox.recentMsg", null, "最近消息"))}</b><span>${esc(chars.length <= 180 ? chars.join("") : chars.slice(0, 180).join("") + "…")}</span></div>` : "";

      const draftProgress = (label) => `<span class="conv-draft-title"><span class="spinner small" aria-hidden="true"></span><b data-draft-stage role="status">${esc(label)}</b><span class="muted conv-draft-elapsed" data-draft-elapsed></span></span>`;
      let dockBody = "";
      if (mode === "reply" && topicFeed && !larkPublish) {
        const pub = `<button type="button" class="btn primary small" data-lark-publish>${ico("plus")}${esc(tx("inbox.postTopic", null, "发布话题"))}</button>`;
        dockBody = workbench ? composerBar("", pub) : `<div class="lark-publish-row"><button type="button" class="btn primary" data-lark-publish>${ico("plus")}${esc(tx("inbox.postTopic", null, "发布话题"))}</button></div>`;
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
        const sendReply = `<button type="button" class="btn ${personalSend ? "" : "primary "}small conv-act-btn" data-conv-send-reply>${ico("send")}<span>${esc(sendBtnLabel)}</span></button>`;
        const sendPersonal = personalSend ? `<button type="button" class="btn primary small conv-act-btn" data-conv-send-reply data-conv-send-personal>${ico("send")}<span>${esc(tx("inbox.sendAsSelf", null, "以本人发送"))}</span></button>` : "";
        dockBody = `<div class="conv-dock-hint">${logo(c.ext)}<span>${esc(replyHint)}</span></div>
          <div class="cbox conv-cbox" data-send-media="${esc(sendMedia)}"><div class="files" hidden></div><div class="conv-media-warn" data-conv-media-warn hidden></div>
            ${larkReply ? duomuInboxLark.quoteHTML(larkReply, lark) : ""}
            ${mentionPills("reply", inputText)}
            <textarea class="conv-input" rows="1" data-conv-input data-reminder="${esc(opts.inputReminder || "")}" placeholder="${esc(inputHint)}">${esc(inputText)}</textarea>
            ${composerBar(attachBtn + emojiBtn + mentionBtn("reply"), topicCancel + sendReply + sendPersonal, sendLabel)}
            <input type="file" multiple hidden></div>`;
      } else if (mode === "ai") {
        const footerToggle = (checked, disabled = false) => noFooter
          ? ""
          : `<label class="conv-draft-opt"><input type="checkbox" data-conv-draft-footer ${checked ? "checked" : ""} ${disabled ? "disabled" : ""}><span>${esc(tx("inbox.attachAiFooter", null, "附带 AI 代答尾标"))}</span></label>`;
        if (draft && draft.loading && !draft.text) {
          dockBody = `<div class="conv-draft conv-draft-wait"><div class="conv-draft-head"><span class="conv-draft-status">${draftProgress(tx("inbox.drafting", null, "正在起草回复…"))}<span class="muted conv-draft-context">${esc(tx("inbox.draftEditable", null, "生成后可编辑草稿"))}</span></span><button type="button" class="btn small ghost" data-conv-draft-cancel>${esc(tx("common.cancel", null, "取消"))}</button></div></div>${doneButton ? composerBar("", "") : ""}`;
        } else if (draft && draft.text) {
          const discard = `<button type="button" class="btn small ghost conv-draft-discard-foot" data-conv-draft-cancel>${esc(tx("inbox.discard", null, "放弃"))}</button>`;
          const confirm = `<button type="button" class="btn primary small" data-conv-draft-send ${draft.loading ? "disabled" : ""} title="${esc(directBtnTitle)}">${ico("send")}<span>${esc(directBtnLabel)}</span></button>`;
          const reminder = draft.source === "reminder";
          const selfContext = tx("inbox.reminderDraftSelf", { ch: chName }, `来自主对话 · 将以你本人身份发往${chName}，尚未发出`);
          const footerContext = tx("inbox.reminderDraftFooter", { ch: chName }, `来自主对话 · 将附带 AI 尾标发往${chName}，尚未发出`);
          const context = reminder ? (draft.footer ? footerContext : selfContext) : tx("inbox.draftNotSent", { target: draftTarget }, `${draftTarget}，尚未发出`);
          const title = reminder ? tx("inbox.prefilledDraftTitle", null, "预填草稿") : tx("inbox.aiDraftTitle", null, "AI 草稿");
          const regenerate = `<button type="button" class="conv-chip-btn" data-conv-draft-refine="regenerate" title="${esc(tx("inbox.regenerateTitle", null, "让 AI 按最近消息重新生成"))}" ${draft.loading ? "disabled" : ""}>${ico("refresh-cw")}<span>${esc(tx("inbox.regenerate", null, "重写"))}</span></button>`;
          const footer = noFooter ? `<span class="muted conv-draft-note">${esc(tx("inbox.draftedBy", { via: draft.via || "Duomu" }, `由 ${draft.via || "Duomu"} 起草`))}</span>` : footerToggle(!!draft.footer, !!draft.loading);
          dockBody = `<div class="conv-draft"><div class="conv-draft-head"><span class="conv-draft-status">${draft.loading ? draftProgress(tx("inbox.rewriting", null, "改写中…")) : `<span class="conv-draft-title">${ico("sparkles")}<b>${esc(title)}</b></span>`}<span class="muted conv-draft-context"${reminder ? ` data-conv-draft-context data-self-context="${esc(selfContext)}" data-footer-context="${esc(footerContext)}"` : ""}>${esc(context)}</span></span>
              <div class="conv-draft-tools"><button type="button" class="conv-chip-btn" data-conv-draft-refine="shorter" ${draft.loading ? "disabled" : ""}>${esc(draft.loading ? tx("inbox.rewriting", null, "改写中…") : tx("inbox.refineShorter", null, "更简短"))}</button><button type="button" class="conv-chip-btn" data-conv-draft-refine="formal" ${draft.loading ? "disabled" : ""}>${esc(tx("inbox.refineFormal", null, "更正式"))}</button>${regenerate}<button type="button" class="icon-btn" data-conv-draft-cancel aria-label="${esc(tx("inbox.cancelDraft", null, "取消草稿"))}" data-tip="${esc(tx("inbox.discardDraft", null, "放弃草稿"))}">${ico("x")}</button></div></div>
              <div class="cbox conv-cbox" data-send-media="${sendMedia === "none" ? "draft" : esc(sendMedia)}"><div class="files" hidden></div><div class="conv-media-warn" data-conv-media-warn hidden></div>
                ${larkReply ? duomuInboxLark.quoteHTML(larkReply, lark) : ""}
                ${mentionPills("aiDraft", draft.text)}
                <textarea class="conv-draft-text" rows="3" data-conv-draft-text data-reminder="${esc(draft.reminderId || "")}" aria-label="${esc(tx("inbox.editAiDraftAria", null, "编辑 AI 起草的回复"))}" ${draft.loading ? "disabled" : ""}>${esc(draft.text)}</textarea>
                ${workbench ? composerBar(attachBtn + emojiBtn + mentionBtn("aiDraft", !!draft.loading) + footer, discard + confirm, sendLabel, " conv-draft-foot") : `<div class="cbar conv-cbar conv-draft-foot">${attachBtn}${emojiBtn}${mentionBtn("aiDraft", !!draft.loading)}${footer}<span class="spacer"></span><div class="conv-draft-acts">${shortcutHint(sendLabel)}${discard}${confirm}</div></div>`}
                <input type="file" multiple hidden></div></div>`;
        } else {
          const generate = `<button type="button" class="btn primary small conv-act-btn" data-conv-draft-gen ${draft?.loading ? "disabled" : ""}>${ico("sparkles")}<span>${esc(draft?.loading ? tx("inbox.genDrafting", null, "起草中…") : tx("inbox.genDraft", null, "生成草稿"))}</span></button>`;
          const direct = `<button type="button" class="btn small conv-act-btn" data-conv-send-reply data-conv-ai-direct ${inputText.trim() ? "" : "hidden"} title="${esc(directBtnTitle)}">${ico("send")}<span>${esc(directBtnLabel)}</span></button>`;
          const draftSc = tx("inbox.shortcutDraft", null, "起草");
          const aiFooter = footerToggle(opts.aiFooter !== false, !!draft?.loading);
          const pbOn = !globalThis.document?.documentElement?.classList?.contains?.("prompt-buttons-off");
          const aiChips = window.duomuPromptButtons?.inboxChips?.("ai", pbOn) || [
            { attr: "data-conv-ai-quick", value: "先回复收到，告知我会跟进", label: tx("inbox.quickAck", null, "先回收到") },
            { attr: "data-conv-ai-quick", value: "说明正在排查，有进展同步", label: tx("inbox.quickProg", null, "同步进展") },
            { attr: "data-conv-ai-quick", value: "礼貌说明改期到明天下午", label: tx("inbox.quickResched", null, "礼貌改期") },
          ];
          dockBody = `<div class="conv-dock-hint">${ico("sparkles")}<span>${esc(tx("inbox.aiHint", null, "AI 读取最近消息起草回复；若框内已是成品，可直接发送跳过起草"))}</span></div>
            <div class="conv-quick-row" data-conv-quick-mode="ai">${aiChips.map((chip) => chip.promptId
              ? `<button type="button" class="conv-chip-btn" data-prompt-button="${esc(chip.promptId)}" data-prompt-surface="inbox" data-prompt-tone="${esc(chip.tone || "language")}">${esc(chip.label)}</button>`
              : `<button type="button" class="conv-chip-btn" ${chip.attr}="${esc(chip.value)}">${esc(chip.label)}</button>`).join("")}</div>
            <div class="cbox conv-cbox" data-send-media="draft"><div class="files" hidden></div><div class="conv-media-warn" data-conv-media-warn hidden></div>
              ${larkReply ? duomuInboxLark.quoteHTML(larkReply, lark) : ""}
              <textarea class="conv-input" rows="1" data-conv-input placeholder="${esc(tx("inbox.aiInputPh", null, "输入回复意图（或直接粘贴草稿后点「直接发送」）…"))}">${esc(inputText)}</textarea>
              ${composerBar(attachBtn + aiFooter, direct + generate, draftSc)}
              <input type="file" multiple hidden></div>`;
        }
      } else {
        const askBtn = `<button type="button" class="btn primary small conv-act-btn" data-conv-send-collie${messageAlert ? " data-wb-inbox-watch" : ""}>${ico("bot")}<span>${esc(messageAlert ? tx("inbox.watchAlertBtn", null, "交给 Duomu 盯着") : workbench ? tx("inbox.handoffBtn", null, "交给 Duomu") : tx("inbox.modeDuomu", null, "发给 Duomu"))}</span></button>`;
        const handoffContext = !workbench || ctxN ? tx("inbox.handoffCtx", { name: c.name || c.chat, n: ctxN || 1 }, `附带「${c.name || c.chat}」最近 ${ctxN || 1} 条消息上下文 · `) : "";
        const pbOn = !globalThis.document?.documentElement?.classList?.contains?.("prompt-buttons-off");
        const duomuChips = window.duomuPromptButtons?.inboxChips?.("duomu", pbOn) || [
          { attr: "data-conv-duomu-quick", value: "帮我总结这个会话的重点结论和待办", label: tx("inbox.duomuQuickSum", null, "总结要点") },
          { attr: "data-conv-duomu-quick", value: "根据会话里提到的报错和需求，帮我查一下相关代码", label: tx("inbox.duomuQuickCode", null, "查相关代码") },
          { attr: "data-conv-duomu-quick", value: "把会话里需要我处理的事情列个清单", label: tx("inbox.duomuQuickTodo", null, "提取待办") },
        ];
        const handoffHint = `<div class="conv-dock-hint">${ico("bot")}<span>${esc(handoffContext + tx("inbox.handoffOnly", { ch: chName }, `仅发给 Duomu，不发回${chName}`))}</span></div>
          <div class="conv-quick-row" data-conv-quick-mode="duomu">${duomuChips.map((chip) => chip.promptId
            ? `<button type="button" class="conv-chip-btn" data-prompt-button="${esc(chip.promptId)}" data-prompt-surface="inbox" data-prompt-tone="${esc(chip.tone || "analysis")}">${esc(chip.label)}</button>`
            : `<button type="button" class="conv-chip-btn" ${chip.attr}="${esc(chip.value)}">${esc(chip.label)}</button>`).join("")}</div>`;
        const handoffInput = `<textarea class="conv-input" rows="1" data-conv-input placeholder="${esc(tx("inbox.duomuInputPh", null, "让 Duomu 总结、查代码或派活处理…"))}">${esc(inputText)}</textarea>`;
        dockBody = `${messageAlert ? "" : handoffHint}<div class="cbox conv-cbox" data-send-media="all"><div class="files" hidden></div>
            ${messageAlert ? `<details class="wb-conv-watch-options"${inputText ? " open" : ""}><summary>${esc(tx("inbox.extraNotes", null, "补充说明"))}</summary>${handoffHint}${handoffInput}</details>` : handoffInput}
            ${composerBar(attachBtn, askBtn, sendLabel)}
            <input type="file" multiple hidden></div>`;
      }

      const trig = trigger || "/ai";
      const face = avatar(c);
      const titleAvatar = window.duomuInboxProfile?.trigger(c, null, face, esc) ?? face;
      return `<div class="card conv-card${topicRoot ? " lark-topic-conv" : ""}" data-conv-id="${esc(c.id)}">
        <div class="card-h conv-head${topicRoot ? " lark-topic-head" : ""}">
          ${topicRoot ? `<button type="button" class="icon-btn conv-back lark-topic-back" data-lark-back aria-label="${esc(tx("inbox.backConv", null, "返回会话"))}" data-tip="${esc(tx("inbox.backConv", null, "返回会话"))}">${ico("chevron-left")}</button>`
            : `<button type="button" class="icon-btn conv-back" data-conv-close aria-label="${esc(tx("inbox.backList", null, "返回会话列表"))}" data-tip="${esc(tx("inbox.backList", null, "返回会话列表"))}">${ico("chevron-left")}</button>`}
          <div class="conv-title">${titleAvatar}<div class="conv-title-meta">
            <div class="conv-title-name"${c.name && c.name !== c.chat ? ` title="${esc(c.chat)}"` : ""}>${topicRoot ? window.duomuInboxEmoji.text(duomuInboxLark.title(topicRoot), lark) : esc(c.name || c.chat)}</div>
            <div class="conv-title-sub">${esc(subParts.join(" · "))}</div></div></div>
          <div class="conv-head-acts">
            ${topicRoot ? duomuInboxLark.subscribeButton(topicRoot, true) : ""}
            ${opts.linkedTopicStatus && workbench ? "" : `<div class="conv-ai-pill" title="${esc(tx("inbox.handleChatTitle", { trigger: trig }, `处理这个会话：打开后自动响应 ${trig}`))}"><span class="conv-ai-lab">AI</span><button type="button" class="switch" role="switch" aria-checked="${!!c.on}" aria-label="${esc(tx("inbox.handleChat", null, "处理这个会话"))}" data-conv-on></button></div>`}
            <button type="button" class="icon-btn conv-cfg-btn${opts.settingsOpen ? " on" : ""}" data-conv-cfg aria-expanded="${!!opts.settingsOpen}" aria-label="${esc(tx("inbox.chatSettings", null, "会话设置"))}" data-tip="${esc(tx("inbox.chatSettings", null, "会话设置"))}">${ico("sliders-horizontal")}</button>
          </div>
        </div>
        ${opts.settingsOpen ? `<div class="form conv-settings">
          <div class="conv-rule set-row set-row-flush">
            <div class="set-row-main">
              <b class="set-row-title">${esc(tx("inbox.handleChat", null, "处理这个会话"))}</b>
              <div class="set-row-ctrl"><button type="button" class="switch" role="switch" aria-checked="${!!c.on}" aria-label="${esc(tx("inbox.handleChat", null, "处理这个会话"))}" data-conv-on></button></div>
            </div>
            <small class="set-row-desc">${esc(tx("inbox.handleChatHint", { trigger: trig }, `打开后，以 ${trig} 开头的消息交给 agent，并保存会话上下文`))}</small>
          </div>
          ${c.on ? `${c.owner ? "" : `<div class="conv-rule set-row set-row-flush set-row-has-seg">
              <div class="set-row-main">
                <span class="set-row-title">${esc(tx("inbox.whoTriggers", null, "谁能唤起"))}</span>
                <div class="set-row-ctrl">${seg("anyone", !!c.anyone, [[false, tx("inbox.onlyMe", null, "只有我")], [true, tx("inbox.anyone", null, "任何人")]])}</div>
              </div>
            </div>
            ${c.anyone ? (c.ext === "larkx" ? `<div class="conv-rule set-row set-row-flush">
              <div class="set-row-main">
                <span class="set-row-title conv-danger-label">${esc(tx("inbox.allowDanger", null, "允许危险操作"))}</span>
                <div class="set-row-ctrl"><button type="button" class="switch" role="switch" aria-checked="${!!c.allow_dangerous}" aria-label="${esc(tx("inbox.allowDanger", null, "允许危险操作"))}" aria-describedby="conv-danger-desc" data-conv-danger></button></div>
              </div>
              <p class="ext-warn" id="conv-danger-desc">${tx("inbox.dangerDesc", null, "关时，其他成员唤起的 Agent 不读私人资料、不执行高风险操作。<br>这是模型行为限制。开启后，本会话的任何成员都可以提出此类请求。")}</p>
            </div>` : `<p class="ext-warn">${esc(tx("inbox.anyoneWarn", null, "任何人都能唤起时，专属 agent 按普通权限在配置的工作目录里工作，安全约束由提示词承担：只对信任的群打开。"))}</p>`) : ""}`}
            <div class="conv-rule set-row set-row-flush${c.bot_agent ? "" : " set-row-has-seg"}">
              <div class="set-row-main">
                <span class="set-row-title">${esc(tx("inbox.routeTo", null, "交给"))}</span>
                <div class="set-row-ctrl">${c.bot_agent ? `<b>${esc(tx("inbox.botDedicated", null, "机器人专属 Agent"))}</b>` : seg("handler", c.handler, [["collie", "Duomu"], ["agent", tx("inbox.dedicatedAgent", null, "专属 agent")]])}</div>
              </div>
              ${c.bot_agent || c.handler === "agent" ? `<small class="set-row-desc">${worker || esc(tx("inbox.startOnFirst", null, "第一次唤起时启动"))}</small>` : ""}
            </div>` : ""}
        </div>` : ""}
        ${outAlert}${sentBanner}
        <div class="conv-stage">
          ${topicRoot ? duomuInboxLark.topicDetail(topicRoot, topicMsgs || msgs, c, lark, reactions, hhmm, msg)
            : topicFeed ? duomuInboxLark.topicFeed(msgs, c, lark, reactions, hhmm, msg, topicFilter, unreadAnchor, unreadCount, history, opts.unreadExact)
            : chatMsgs.length || history ? `<ul class="conv-msgs" aria-label="${esc(tx("inbox.recentMsgsAria", null, "最近消息"))}">${history}${chatMsgs.map(msg).join("")}</ul>`
            : `<div class="conv-msgs conv-msgs-empty"><div class="empty-row">${esc((c.ext === "larkx" ? duomuInboxMessage.legacyPreview(c.latest_topic || msgs.length ? "" : c.preview) : c.preview || "") || (d.history_unavailable ? "" : c.on ? tx("inbox.emptyEnabled", null, "打开以后的消息会出现在这里") : tx("inbox.emptyMsgs", null, "暂无消息")))}</div></div>`}
          ${d.history_connecting ? bannerHTML("conv-history", [c.id, "connecting"], "info", esc(tx("inbox.larkConnecting", null, "正在连接飞书")))
            : d.history_unavailable ? bannerHTML("conv-history", [c.id, "unavailable"], "warn", esc(tx("inbox.larkHistUnavail", null, "暂时无法从飞书读取最近消息")) + (d.ahead ? retryButton() : "")) : ""}
          <div class="conv-jumps" aria-label="${esc(tx("inbox.jumpsAria", null, "消息快速跳转"))}">
            ${mentionJump ? `<button type="button" class="conv-jump conv-jump-unread" data-conv-jump-mention title="${esc(tx("inbox.jumpMentionTitle", null, "跳转到第一条未读 @ 消息"))}" hidden${opts.mentionLoading ? ' aria-busy="true" disabled' : ""}>${ico("arrow-up")}<span>${esc(tx("inbox.jumpMention", null, "@ 你"))}</span></button>` : ""}
            <button type="button" class="conv-jump conv-jump-unread" data-conv-jump-unread title="${esc(opts.unreadExact ? tx("inbox.jumpUnreadExact", null, "跳转到第一条未读") : tx("inbox.jumpUnreadApprox", null, "跳转到未读范围参考"))}"${showUnreadBtn && !mentionJump ? "" : " hidden"}>${ico("arrow-up")}<span>${esc(topicFeed ? tx("inbox.unreadTopics", { n: unreadCount }, `${unreadCount} 个未读话题`) : tx("inbox.unreadMsgs", { n: unreadCount }, `${unreadCount} 条未读`))}</span></button>
            <button type="button" class="conv-jump conv-jump-bottom" data-conv-jump-bottom aria-label="${esc(tx("inbox.jumpBottom", null, "跳到最新消息"))}" data-tip="${esc(tx("inbox.jumpBottom", null, "跳到最新消息"))}" hidden>${ico("arrow-down")}</button>
          </div>
        </div>
        ${opts.waitingDraft ? bannerHTML("conv-draft", [c.id, opts.waitingDraft], "info", `<span>${esc(tx("inbox.draftWaiting", null, "有一份草稿等你确认"))}</span><a href="${esc(opts.waitingDraft)}">${esc(tx("msg.openInboxDraft", null, "打开收件箱草稿"))}</a>`, "data-draft-waiting") : ""}
        ${opts.linkedTopicStatus ? bannerHTML("conv-topic", [c.id, opts.linkedTopicStatus], "", esc(opts.linkedTopicStatus)) : `<div class="conv-dock" data-mode="${esc(mode)}">${modeTabs}<div class="conv-dock-body">${assistHead}${dockBody}</div></div>`}
      </div>`;
    }

    return { convHTML, detailHTML, inboxHistoryHTML, archivedMessagesHTML };
  }

  window.duomuExtConv = { create, sendProfile };
})();
