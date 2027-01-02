// Inbox list rendering helpers (split from ext.js): channels, filters, list rows,
// timestamps, and outbox status. Conversation detail rendering lives in ext-conv.js.
(() => {
  const tx = (key, vars, zh) => globalThis.DuomuI18n?.t(key, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);
  const extLabel = (id, fb) => globalThis.DuomuI18n?.localizeExtLabel ? globalThis.DuomuI18n.localizeExtLabel(id, fb) : (fb || id || "");
  const AI_HANDLED_LABEL = () => tx("ext.aiHandled", null, "已交给 AI");

  const OUT_SPEC = {
    pending: ["inbox.outPending", "发送中", ""],
    sent: ["inbox.outSent", "已发出", "ok"],
    deferred: ["inbox.outDeferred", "暂缓，稍后送达", "attn"],
    uncertain: ["inbox.outUncertain", "可能已发出，为避免重复没有重发，去原应用确认", "bad"],
    failed: ["inbox.outFailed", "没发出", "bad"],
    expired: ["inbox.outExpired", "已过期，没发出", "bad"],
  };
  const KIND_KEY = {
    dm: ["inbox.kindDm", "私聊"],
    group: ["inbox.kindGroup", "群"],
    self: ["inbox.kindSelf", "和自己"],
    doc: ["inbox.kindDoc", "文档评论"],
    bot: ["inbox.kindBot", "机器人"],
  };
  const isBot = (c) => c.kind === "bot" || !!c.tags?.includes("bot");
  const kindLabel = (c) => {
    const k = KIND_KEY[isBot(c) ? "bot" : c.kind];
    return k ? tx(k[0], null, k[1]) : (c.kind || "");
  };
  const KIND_ICON = { dm: "user", group: "users", self: "user", doc: "file-text" };
  const SQUARE = new Set(["wechat"]);
  const unread = (c) => c.unread > 0;
  const unreadActive = (c) => unread(c) && !c.muted;
  const atMe = (c) => unread(c) && c.at_me;
  const AI_ON = "on";
  const INBOX_SKELETON_CHANNELS = 3, INBOX_SKELETON_CHIPS = 3, INBOX_SKELETON_ROWS = 8;
  const INBOX_ALL = ":all";
  const SUB_DEFS = [
    ["", "inbox.filterAll", "全部", () => true, "message-square-text", false],
    ["pinned", "inbox.filterPinned", "置顶", (c) => c.pinned, "pin", false],
    ["unread", "inbox.filterUnread", "未读", unread, "message-square-dot", false],
    ["dm", "inbox.filterDm", "单聊", (c) => unread(c) && (c.kind === "dm" || c.kind === "self") && !isBot(c), "user", true],
    ["at", "inbox.filterAt", "@我", atMe, "at-sign", true],
    ["group", "inbox.filterGroup", "群聊", (c) => unread(c) && c.kind === "group", "users", true],
    ["doc", "inbox.filterDoc", "文档评论", (c) => c.kind === "doc", "file-text", false],
  ];
  const getSubs = () => SUB_DEFS.map(([k, tk, fb, pick, icon, mixed]) => [k, tx(tk, null, fb), pick, icon, mixed]);
  const filterCount = (convs, key, pick) => convs.filter((c) => pick(c) && (key !== "doc" || unread(c))).length;
  const channelSubs = (ch) => getSubs().filter(([key]) => key !== "doc" || ch.id === "larkx");
  const listed = (r) => (r?.convs || []).filter((c) => !c.hidden);
  const unreadText = (n) => n > 99 ? "99+" : String(n);
  const unreadOf = (convs) => convs.filter(unreadActive).length;

  function create(deps) {
    const { getEnv, ico, logo, connectionIssue, statePill } = deps;
    const esc = (s) => getEnv().esc(s);
    const hhmm = (v) => getEnv().hhmm(v);
    const calendarDate = (d, n) => getEnv().calendarDate(d, n);
    const fullTime = (v) => getEnv().fullTime(v);
    const md = (v) => getEnv().md(v);
    const workerHref = (v) => getEnv().workerHref(v);

    function outLine(o) {
      if (!o || o.state === "sent") return "";
      const sp = OUT_SPEC[o.state];
      const [text, tone] = sp ? [tx(sp[0], null, sp[1]), sp[2]] : [o.state, ""];
      const sep = globalThis.DuomuI18n?.isEn?.() ? ": " : "：";
      return `<span class="ext-out ${tone}">${esc(text)}${o.reason && o.state !== "pending" ? sep + esc(o.reason) : ""}</span>`;
    }

    const WD_ZH = "日一二三四五六";
    function shortTime(ts) {
      const d = new Date(ts);
      if (!(d.getFullYear() > 2000)) return "";
      const now = new Date(), day = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime();
      const days = Math.round((day(now) - day(d)) / 864e5);
      if (d.getFullYear() !== now.getFullYear()) return calendarDate(d, now);
      if (days <= 0) return hhmm(ts);
      if (days === 1) return tx("common.yesterday", null, "昨天");
      if (days < 7) {
        const wd = tx("inbox.wd" + d.getDay(), null, WD_ZH[d.getDay()]);
        return tx("inbox.weekdayPrefix", { day: wd }, "周" + wd);
      }
      return calendarDate(d, now);
    }

    function dayLabel(ts) {
      const d = new Date(ts), now = new Date();
      const days = Math.round((new Date(now.getFullYear(), now.getMonth(), now.getDate()) - new Date(d.getFullYear(), d.getMonth(), d.getDate())) / 864e5);
      if (d.getFullYear() !== now.getFullYear()) return calendarDate(d, now);
      if (days <= 0) return tx("common.today", null, "今天");
      if (days === 1) return tx("common.yesterday", null, "昨天");
      return calendarDate(d, now);
    }

    const avatarImage = (pic) => pic ? `<img class="inbox-pic" src="${esc(pic)}" alt="" loading="lazy" decoding="async">` : "";
    const avatar = (c, title = "") => `<span class="inbox-ava${SQUARE.has(c.ext) ? " sq" : ""}"${title ? ` title="${esc(title)}"` : ""}>${c.ext === "larkx" && c.kind === "doc" ? window.duomuLarkDocIcons.svg(c.doc_type) : c.kind === "person" ? esc([...(c.name || "?")][0]) : ico(isBot(c) ? "bot" : KIND_ICON[c.kind] || "message-circle")}${avatarImage(c.avatar)}${logo(c.ext)}</span>`;

    const convApi = window.duomuExtConv ? window.duomuExtConv.create({
      esc, hhmm, fullTime, md, workerHref, ico, logo,
      extLabel, kindLabel, outLine, dayLabel, avatar, avatarImage, SQUARE,
    }) : {};
    const detailHTML = (...args) => convApi.detailHTML ? convApi.detailHTML(...args) : "";

    function channels(r) {
      const by = new Map();
      for (const c of listed(r)) {
        if (!by.has(c.ext)) by.set(c.ext, { id: c.ext, label: extLabel(c.ext, c.label || c.ext), convs: [] });
        by.get(c.ext).convs.push(c);
      }
      for (const ch of by.values()) ch.mixed = new Set(ch.convs.map((c) => c.kind === "group" ? "group" : "dm")).size > 1;
      return [...by.values()].sort((a, b) => Number(a.id === "lark-bot") - Number(b.id === "lark-bot") || a.id.localeCompare(b.id));
    }

    function inboxPlace(r, channel, sub, workbench = false) {
      const chs = channels(r);
      if (workbench || channel === INBOX_ALL) return {
        chs, all: true, on: channel === AI_ON, github: channel === "github",
        ch: chs.find((x) => x.id === channel), sub: window.duomuWorkbenchMessages.filterFor(r, sub, channel),
      };
      if (channel === AI_ON) return { chs, on: true, sub: "" };
      const ch = chs.find((x) => x.id === channel) || chs[0];
      const s = ch && channelSubs(ch).find(([k, , , , mixed]) => k === (sub || "") && (!mixed || ch.mixed));
      return { chs, ch, sub: s ? s[0] : "" };
    }

    function inboxShown(r, channel, sub, query = "", matches, workbench = false) {
      const p = inboxPlace(r, channel, sub, workbench);
      let list = p.all ? window.duomuWorkbenchMessages.show(r, p.sub, channel)
        : p.on ? listed(r).filter((c) => c.on)
        : (p.ch ? p.ch.convs.filter(SUB_DEFS.find(([k]) => k === p.sub)[3]) : []);
      const q = String(query || "").trim().toLowerCase();
      if (q) {
        list = list.filter((c) => `${c.name || ""} ${c.chat || ""} ${c.preview || ""}`.toLowerCase().includes(q) || matches?.has(c.id));
      }
      return list;
    }

    function hi(text, query) {
      const s = String(text ?? ""), q = String(query || "").trim();
      if (!q) return esc(s);
      const low = s.toLowerCase(), ql = q.toLowerCase();
      let out = "", pos = 0, idx;
      while ((idx = low.indexOf(ql, pos)) >= 0) {
        out += esc(s.slice(pos, idx)) + `<mark class="inbox-hl">${esc(s.slice(idx, idx + q.length))}</mark>`;
        pos = idx + q.length;
      }
      return out + esc(s.slice(pos));
    }

    const helpButton = (open) => {
      const tip = esc(tx("inbox.helpTitle", null, "收件箱使用说明"));
      return `<button type="button" class="inbox-help-btn${open ? " on" : ""}" data-inbox-help aria-expanded="${!!open}" aria-label="${tip}" data-tip="${tip}" data-tip-icon-only>${ico("help-circle")}<span>${esc(tx("inbox.help", null, "说明"))}</span></button>`;
    };

    function channelsHTML(p, r, helpOpen = false, compact = false) {
      const item = (key, lead, label, n, tone, on) => {
        const issue = connectionIssue(r?.channel_issues?.[key]);
        const countTitle = compact && key === "github" && n ? ` title="${esc(tx("inbox.ghCountTitle", { n }, `${n} 项需要我`))}"` : "";
        return `<button type="button" class="inbox-ch${on ? " on" : ""}${issue ? " inbox-ch-issue" : ""}" data-inbox-channel="${esc(key)}"${on ? ' aria-current="true"' : ""}>${lead}<span class="inbox-ch-l">${esc(label)}${issue ? statePill(issue) : ""}</span>${n ? `<span class="inbox-ch-n${tone}"${countTitle}>${unreadText(n)}</span>` : ""}</button>`;
      };
      const ai = listed(r).filter((c) => c.on).length;
      return `<nav class="inbox-chs" aria-label="${esc(tx("inbox.channelsAria", null, "渠道"))}">
        ${compact ? item(INBOX_ALL, ico("inbox"), tx("inbox.allChannels", null, "全部渠道"), 0, "", !p.github && !p.on && !p.ch) : ""}
        ${p.chs.map((ch) => item(ch.id, logo(ch.id) || ico("message-circle"), ch.label, unreadOf(ch.convs), ch.convs.some(atMe) ? " attn" : "", !p.github && !p.on && p.ch?.id === ch.id)).join("")}
        ${r?.channels?.github ? item("github", logo("github") || ico("git-branch"), r.channels.github.label, r.channels.github.view?.count, compact ? " plain" : " attn", p.github) : ""}
        <span class="inbox-chs-sep" aria-hidden="true"></span>
        ${item(AI_ON, ico("bot"), AI_HANDLED_LABEL(), ai, " plain", p.on)}
        ${helpButton(helpOpen)}
      </nav>`;
    }

    function inboxChipHTML(key, label, count, icon, on, tone, workbench = false) {
      const unreadLabel = key === "doc" ? ` aria-label="${esc(tx("inbox.filterDocAria", { label, count }, `${label}，${count} 篇未读`))}"` : "";
      return `<button type="button" class="inbox-chip${on ? " on" : ""}" data-inbox-sub="${esc(key)}"${workbench ? ` data-wb-inbox-filter="${esc(key)}"` : ""}${on ? ' aria-current="true"' : ""}${unreadLabel}>${icon ? ico(icon) : ""}<span>${esc(label)}</span><span class="inbox-nav-n${tone}">${count}</span></button>`;
    }
    const inboxChipsHTML = (label, chips) => `<div class="inbox-chips" role="toolbar" aria-label="${esc(label)}">${chips}</div>`;
    function inboxFilterRailHTML(channel, chips) {
      const arrow = (direction, icon, label) => `<button type="button" class="inbox-filter-arrow" data-inbox-filter-arrow="${direction}" aria-label="${esc(label)}" aria-disabled="true" data-tip="${esc(label)}">${ico(icon)}</button>`;
      return `<div class="inbox-filter-rail" data-inbox-filters="${esc(channel)}">${arrow(-1, "chevron-left", tx("inbox.filterScrollLeft", null, "向左滚动筛选"))}${chips}${arrow(1, "chevron-right", tx("inbox.filterScrollRight", null, "向右滚动筛选"))}</div>`;
    }
    function inboxFiltersHTML(p) {
      if (p.on || !p.ch) return "";
      const chip = ([k, l, pick, icon, mixed]) => {
        if (mixed && !p.ch.mixed) return "";
        const n = filterCount(p.ch.convs, k, pick), on = p.sub === k;
        const tone = n && k === "at" ? " attn" : n && k && k !== "pinned" ? " info" : "";
        return inboxChipHTML(k, l, n, icon, on, tone);
      };
      return inboxChipsHTML(tx("inbox.filterToolbarAria", { label: p.ch.label }, `筛选${p.ch.label}会话`), channelSubs(p.ch).map(chip).join(""));
    }

    const inboxUnreadTitle = (n, muted) => muted
      ? tx("inbox.unreadTitleMuted", { n }, `${n} 条未读（免打扰）`)
      : tx("inbox.unreadTitle", { n }, `${n} 条未读`);
    const inboxUnreadBadge = (n, muted) => n > 0
      ? `<span class="inbox-unread${muted ? " muted" : ""}" title="${esc(inboxUnreadTitle(n, muted))}">${unreadText(n)}</span>` : "";

    function syncInboxUnreadBadge(root, c) {
      const row = root.querySelector(`#inbox-rows [data-conv="${CSS.escape(c.id)}"]`);
      if (!row) return;
      const n = c.unread || 0;
      row.classList.toggle("unread", n > 0);
      if (!atMe(c)) row.querySelector(".inbox-at")?.remove();
      const badge = row.querySelector(".inbox-unread");
      if (n <= 0) badge?.remove();
      else if (badge) {
        badge.textContent = unreadText(n);
        badge.title = inboxUnreadTitle(n, c.muted);
        badge.classList.toggle("muted", !!c.muted);
      } else row.querySelector(".inbox-l2").insertAdjacentHTML("beforeend", inboxUnreadBadge(n, c.muted));
    }

    const inboxGapHTML = ({ key, height }) => `<li class="inbox-gap" data-inbox-gap="${key}" aria-hidden="true" style="height:${height}px"></li>`;

    // part: the rows to draw out of a long list, and the height of each stretch left out.
    function inboxListRowsHTML(r, cur, channel, sub, query = "", matches, workbench = false, part) {
      const p = inboxPlace(r, channel, sub, workbench);
      const shown = part ? [] : inboxShown(r, channel, sub, query, matches, workbench);
      const q = String(query || "").trim();
      const markReadText = tx("inbox.markRead", null, "标为已读");
      const row = (c, index) => {
        const n = c.unread > 0 ? c.unread : 0, kind = kindLabel(c);
        const name = c.name || c.chat, chLabel = extLabel(c.ext, c.label || c.ext);
        const line = c.ext === "larkx" ? duomuInboxMessage.legacyPreview(c.preview) : c.preview || "";
        const preview = c.kind === "dm" && line.startsWith(name + ": ") ? line.slice(name.length + 2) : line;
        const pinLabel = c.pinned ? tx("common.unpin", null, "取消置顶") : tx("common.pin", null, "置顶");
        const mention = atMe(c) ? `<span class="inbox-at">${esc(tx("inbox.mentionBadge", null, "[有人@我]"))}</span>` : "";
        const alarm = p.all && window.duomuWorkbenchMessages.alert(c) ? `<span class="pill plain bad wb-messages-alert">${esc(tx("inbox.alertBadge", null, "告警"))}</span>` : "";
        const place = part ? ` aria-setsize="${part.total}" aria-posinset="${index + 1}"` : "";
        return `<li class="inbox-item"${place}>
          <div class="inbox-swipe pin" aria-hidden="true">${ico("pin")}<span>${esc(pinLabel)}</span></div>
          ${n ? `<div class="inbox-swipe read" aria-hidden="true">${ico("check")}<span>${esc(markReadText)}</span></div>` : ""}
          <div class="row inbox-row${n ? " unread" : ""}${c.id === cur ? " sel" : ""}" data-conv="${esc(c.id)}">
            ${avatar(c, `${chLabel} · ${kind}`)}
            <div class="inbox-main">
              <div class="inbox-l1"><button type="button" class="inbox-name inbox-open"${name !== c.chat ? ` title="${esc(name)}"` : ""}>${hi(name, q)}</button>${c.pinned ? `<span class="inbox-pin" role="img" aria-label="${esc(tx("common.pinned", null, "已置顶"))}" title="${esc(tx("common.pinned", null, "已置顶"))}">${ico("pin")}</span>` : ""}${c.muted ? `<span class="inbox-mute" title="${esc(tx("inbox.mutedTitle", null, "在原应用里设了免打扰"))}">${ico("bell-off")}</span>` : ""}${c.on ? `<span class="pill plain info inbox-on">AI</span>` : ""}<time class="inbox-time" datetime="${esc(c.last_at || "")}" title="${esc(fullTime(c.last_at))}">${esc(shortTime(c.last_at))}</time><span class="inbox-acts">
                <button type="button" class="row-act pin-act${c.pinned ? " on" : ""}" data-inbox-row-act="pin" aria-label="${esc(pinLabel)}" aria-pressed="${!!c.pinned}" data-tip="${esc(pinLabel)}">${ico("pin")}</button>
                ${n ? `<button type="button" class="row-act" data-inbox-row-act="read" aria-label="${esc(markReadText)}" data-tip="${esc(markReadText)}">${ico("check")}</button>` : ""}
              </span></div>
              <div class="inbox-l2"><span class="inbox-prev">${mention}${alarm}${hi(preview, q)}</span>${inboxUnreadBadge(n, c.muted)}</div>
              ${c.on ? outLine(c.out) : ""}
            </div>
          </div>
        </li>`;
      };
      const html = part ? part.items.map((item) => item.conv ? row(item.conv, item.index) : inboxGapHTML(item)).join("") : shown.map(row).join("");
      if (html) return html;
      if (q) return `<li class="empty-row inbox-empty-q"><div>${esc(tx("inbox.emptyQuery", { q }, `没有匹配「${q}」的会话`))}</div><button type="button" class="btn small ghost" data-inbox-search-clear>${esc(tx("inbox.clearSearch", null, "清空搜索"))}</button></li>`;
      if (p.all) return `<li class="empty-row">${esc(window.duomuWorkbenchMessages.emptyText(p.sub))}</li>`;
      return `<li class="empty-row">${esc(p.sub === "pinned" ? tx("inbox.emptyPinned", null, "还没有置顶会话") : p.sub ? tx("inbox.emptyCaughtUp", null, "都读过了") : tx("inbox.emptyNone", null, "没有会话"))}</li>`;
    }

    const inboxIntro = (r) => tx("inbox.intro", { trigger: esc(r?.trigger || "/ai") }, `打开的扩展收到的会话都在这里。你本人发的、以触发词 <b>${esc(r?.trigger || "/ai")}</b> 开头的消息，在任何会话都会交给 Duomu 或专属 agent，回复带尾标发回原会话；会话开关只管别人的消息。<br>交给专属 agent 时，/ai 后可加 alias 指定 agent，如 /ai agyn …；不写用默认`);
    const inboxHelp = (r) => `<div class="inbox-help-bar"><p>${inboxIntro(r)}</p><button type="button" class="icon-btn" data-inbox-help aria-label="${esc(tx("inbox.helpClose", null, "收起说明"))}" data-tip="${esc(tx("inbox.helpClose", null, "收起说明"))}">${ico("x")}</button></div>`;
    const inboxReadAllHTML = (unreadHere, items = false) => `<button type="button" class="btn small ghost inbox-read-all" ${items ? 'data-gh="read-all"' : "data-inbox-read-all"} aria-label="${esc(tx("inbox.readAll", null, "全部已读"))}" ${unreadHere ? "" : "disabled"} title="${esc(items ? tx("inbox.readAllItemsTitle", null, "把这个列表里的事项都标为已读") : tx("inbox.readAllChatsTitle", null, "把这个列表里的会话都标为已读"))}">${ico("check-check")}<span>${esc(tx("inbox.readAll", null, "全部已读"))}</span></button>`;
    const inboxSearchHTML = (query, count) => `<div class="inbox-search input-group">
        ${ico("search")}
        <input type="search" value="${esc(query)}" placeholder="${esc(tx("inbox.searchPh", null, "搜索会话或消息…"))}" aria-label="${esc(tx("inbox.searchAria", null, "搜索会话"))}" title="${esc(tx("inbox.searchTitle", null, "搜索会话名称、预览和 Duomu 保留的消息正文"))}" data-inbox-search autocomplete="off" spellcheck="false">
        <span class="inbox-search-meta"${query.trim() ? "" : " hidden"}><span class="inbox-search-cnt">${count}</span><button type="button" class="inbox-search-clr" data-inbox-search-clear aria-label="${esc(tx("inbox.clearSearch", null, "清空搜索"))}" data-tip="${esc(tx("inbox.clearSearch", null, "清空搜索"))}">${ico("x")}</button></span>
      </div>`;

    // Stands in for the inbox until its first answer. It wears the real controls' classes, so
    // every breakpoint gives it their sizes and the first conversation lands where its row was.
    function inboxSkeletonHTML(channel) {
      const label = esc(tx("auto.loading", null, "正在读取…"));
      const row = `<li class="inbox-item"><div class="row inbox-row skel-row"><span class="inbox-ava"></span><div class="inbox-main"><div class="inbox-l1"><span class="inbox-name">&nbsp;<span class="skel-line"></span></span></div><div class="inbox-l2"><span class="inbox-prev">&nbsp;<span class="skel-line short"></span></span></div></div></div></li>`;
      const head = channel === AI_ON ? '<div class="inbox-head"></div>'
        : `<div class="inbox-filter-rail"><div class="inbox-chips">${'<span class="inbox-chip"></span>'.repeat(INBOX_SKELETON_CHIPS)}</div></div>`;
      return `<div class="inbox-split" role="status" aria-busy="true" aria-label="${label}">
        <div class="inbox-chs" aria-hidden="true">${'<span class="inbox-ch"></span>'.repeat(INBOX_SKELETON_CHANNELS)}<span class="inbox-help-btn"></span></div>
        <div class="inbox-col" aria-hidden="true">
          <div class="inbox-search-actions"><div class="inbox-search input-group"></div><span class="btn small ghost inbox-read-all"></span></div>
          ${head}
          <div class="card inbox-list"><ul class="rows">${row.repeat(INBOX_SKELETON_ROWS)}</ul></div>
        </div>
        <div class="inbox-detail" aria-hidden="true"><div class="card conv-empty-card"></div></div>
      </div>`;
    }

    function inboxHTML(r, cur, detail, channel, sub, opts = {}) {
      const convs = listed(r), query = String(opts.query || ""), helpOpen = !!opts.helpOpen;
      const introText = inboxIntro(r), p = inboxPlace(r, channel, sub, opts.workbench);
      const emptySetup = tx("inbox.emptySetup", null, '还没有会话。先在 <a href="#/auto" data-auto-tab="hooks">接入</a> 打开一个扩展并登录');
      if (!convs.length && !r?.channels?.github && !p.all) return `<p class="panel-intro">${introText}</p><div class="card"><div class="empty-row with-ico">${ico("inbox")}<div>${emptySetup}</div></div></div>`;
      if (!convs.length && !p.on) return `<div class="inbox-split">${p.all ? "" : channelsHTML(p, r, helpOpen)}<div class="inbox-col"><div class="card"><div class="empty-row with-ico">${ico("inbox")}<div>${emptySetup}</div></div></div></div></div>`;
      const shown = inboxShown(r, channel, sub, query, opts.matches, opts.workbench);
      const unreadHere = shown.some((c) => c.unread > 0), helpBar = helpOpen ? inboxHelp(r) : "";
      const chLabel = p.on ? AI_HANDLED_LABEL() : p.ch?.label || "";
      const issue = p.ch && connectionIssue(r?.channel_issues?.[p.ch.id]);
      const notice = p.ch && globalThis.duomuInlineNotice?.("inbox-channel:" + p.ch.id, issue?.key || null);
      const issueBanner = issue && !notice?.hidden ? `<div class="conv-banner warn inbox-channel-banner" data-inline-notice role="status"><span>${esc(tx("inbox.issueBanner", { channel: chLabel, status: issue.label }, `${chLabel}${issue.label}，消息已停止同步`))}</span><a href="#/auto/hooks/ext/${encodeURIComponent(p.ch.id)}">${esc(issue.login ? tx("inbox.issueLogin", null, "去登录") : tx("inbox.issueCheck", null, "查看接入"))}</a>${notice?.button || ""}</div>` : "";
      const filters = inboxFiltersHTML(p);
      const head = p.all ? "" : filters ? inboxFilterRailHTML(p.ch.id, filters) : `<div class="inbox-head"><span class="inbox-head-t">${esc(chLabel)}<span class="muted">${shown.length}</span></span></div>`;
      return `${helpBar}<div class="inbox-split ${cur ? "has-cur" : ""}">
        ${p.all ? "" : channelsHTML(p, r, helpOpen)}
        <div class="inbox-col">
          ${issueBanner}
          ${p.all ? "" : `<div class="inbox-search-actions">${inboxSearchHTML(query, shown.length)}${inboxReadAllHTML(unreadHere)}</div>`}
          ${head}
          <div class="card inbox-list"><ul class="rows" id="inbox-rows">${inboxListRowsHTML(r, cur, channel, sub, query, opts.matches, opts.workbench, opts.part)}</ul></div>
        </div>
        <div class="inbox-detail" id="inbox-detail">${detailHTML(cur, detail, r?.trigger, opts.detailOpts)}</div>
      </div>`;
    }

    function timerChannels(r) {
      return (r?.convs || []).filter((c) => c.on).map((c) => {
        const ch = extLabel(c.ext, c.label || c.ext);
        return `<option value="ext:${esc(c.id)}" data-sub="${esc(ch)}">${esc(ch)} · ${esc(c.name || c.chat)}</option>`;
      }).join("");
    }

    return {
      shortTime, githubChannels: (r, help, workbench) => ({ nav: workbench ? "" : channelsHTML({ chs: channels(r), github: true }, r, help), help: help ? inboxHelp(r) : "" }),
      inboxHTML, inboxSkeletonHTML, inboxListRowsHTML, syncInboxUnreadBadge, inboxFiltersHTML, inboxShown, inboxPlace,
      inboxFilters: {
        channel: INBOX_ALL, aiChannel: AI_ON, get subs() { return getSubs(); },
        listed, unread, atMe, filterCount, chip: inboxChipHTML, chips: inboxChipsHTML, rail: inboxFilterRailHTML,
        channelMenu: (p, r, help) => channelsHTML(p, r, help, true), search: inboxSearchHTML, readAll: inboxReadAllHTML,
      },
      ...convApi, detailHTML, timerChannels, avatar, dayLabel,
    };
  }

  window.duomuExtInbox = { create };
})();
