(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const fmtCache = new Map();
  let lastTz = "";
  const readTzKey = () => {
    let iana = "";
    try { iana = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
    const winter = new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset();
    const summer = new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset();
    return `${iana}|${winter}|${summer}|${new Date().getTimezoneOffset()}`;
  };
  function getFmt(locale, key, options, tz = readTzKey()) {
    if (tz !== lastTz) { fmtCache.clear(); lastTz = tz; }
    const cacheKey = `${locale}|${key}`;
    let fmt = fmtCache.get(cacheKey);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(locale, options);
      fmtCache.set(cacheKey, fmt);
    }
    return fmt;
  }
  const timeFormat = (d, tz) => getFmt(globalThis.DuomuI18n?.locale?.() || "zh-CN", "hhmm", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }, tz).format(d);

  function dateText(date, tz) {
    if (globalThis.DuomuI18n?.isEn?.()) {
      return getFmt("en-US", "mdw", { month: "short", day: "numeric", weekday: "short" }, tz).format(date);
    }
    const wd = getFmt("zh-CN", "w", { weekday: "short" }, tz).format(date);
    return `${date.getMonth() + 1} 月 ${date.getDate()} 日 ${wd}`;
  }

  const compact = (raw, max) => window.duomuWorkbenchText.line(raw, max);

  function render({ esc, ico, rows, pending, state, now, outcomes, filesState, detail, openPanels, tz }) {
    const activeTz = tz || readTzKey();
    const { messagesPath } = window.duomuWorkbenchShell;
    const { itemPath } = window.duomuWorkbenchTodayData;

    function attentionItems(rows, pending, state) {
      const pendingItems = [...pending.values()];
      const decisions = pendingItems.filter((item) => !item.review)
        .map((item) => ({
          ...item, href: itemPath(item.id), original: item.href, icon: "bell", tone: "attention",
          detail: compact(item.options.slice(0, 2).join(" / ") || item.context[0]?.text, 55),
        }));
      const decisionPanes = new Set(pendingItems.map((item) => item.pane).filter(Boolean));
      const replies = (state.sessionReplies || []).filter((item) => !decisionPanes.has(item.pane))
        .map((item) => ({ ...item, icon: "message-square-text", tone: "attention" }));
      const inbox = (state.inboxAttention || []).map((item) => ({ ...item, icon: "inbox", tone: "inbox" }));
      const alerts = rows.filter((row) => row.kind === "alert").map((row) => ({
        ...row, detail: row.source, tag: tx("wb.tagAlert", "异常"), icon: "triangle-alert", tone: "error",
      }));
      return [
        { name: tx("wb.attConfirmReply", "确认与回复"), items: [...decisions, ...replies] },
        { name: tx("wb.attInbox", "消息"), items: inbox },
        { name: tx("wb.attAlerts", "异常"), items: alerts },
      ];
    }

    const pillTones = { attention: "attn", inbox: "info", activity: "info", error: "bad" };
    function itemHTML(row) {
      const date = new Date(row.at);
      const valid = Number.isFinite(date.getTime()) && date.getTime() > 0;
      let stamp = "";
      if (valid) {
        const hhmm = timeFormat(date, activeTz);
        const displayTime = date.toDateString() === now.toDateString()
          ? hhmm : `${date.getMonth() + 1}/${date.getDate()}`;
        stamp = `<time datetime="${date.toISOString()}" title="${esc(dateText(date, activeTz) + " " + hhmm)}">${displayTime}</time>`;
      }
      const text = `<span class="wb-today-item-icon">${ico(row.icon)}</span>
        <span class="wb-today-item-copy">
          <strong class="tm-title">${esc(row.title)}</strong>
          ${row.detail && row.detail !== row.title ? `<span class="meta">${esc(row.detail)}</span>` : ""}
        </span>
        <span class="wb-today-item-meta">${row.tag ? `<span class="pill ${pillTones[row.tone] || "plain"}">${esc(row.tag)}</span>` : ""}${stamp}</span>`;
      return `<li class="wb-today-item"${row.tone ? ` data-tone="${row.tone}"` : ""}>
        <a class="row" href="${esc(row.href)}"${row.attrs || ""}${row.id && row.id === detail ? ' aria-current="true"' : ""}>${text}${row.original ? "" : ico("chevron-right")}</a>
        ${row.original ? `<a class="icon-btn wb-today-original" href="${esc(row.original)}" aria-label="${esc(tx("wb.openOrigAria", "打开原决策 {title}", { title: row.title }))}" title="${esc(tx("wb.openOrigTitle", "打开原决策"))}">${ico("external-link")}</a>` : ""}
      </li>`;
    }

    function itemList(rows, key, max) {
      if (!rows.length) return "";
      const visible = rows.slice(0, max), rest = rows.slice(max);
      const lazy = openPanels instanceof Set;
      const expanded = !lazy || openPanels.has(key);
      return `<ul class="rows">${visible.map(itemHTML).join("")}</ul>
        ${rest.length ? `<details class="wb-today-more" data-wb-agenda-panel="${key}"${lazy && expanded ? " open" : ""}>
          <summary>${tx("wb.moreCount", "另有 {n} 项", { n: rest.length })}${ico("chevron-right")}</summary>
          ${expanded ? `<ul class="rows">${rest.map(itemHTML).join("")}</ul>` : ""}
        </details>` : ""}`;
    }

    function sectionHead(title, destination) {
      return `<div class="card-h"><h2 tabindex="-1">${title}</h2>${destination || ""}</div>`;
    }

    function outcomeHTML() {
      const isReport = (item) => item.outcomeKind === "report" || (!item.outcomeKind && item.tag === "任务回报");
      const primary = outcomes.filter((item) => !isReport(item));
      const ordered = [...primary, ...outcomes.filter(isReport)];
      return `<section class="wb-today-outcomes card" id="wb-today-outcomes">
        ${sectionHead(tx("wb.secOutcomes", "今天做了什么"))}
        ${itemList(ordered, "outcomes", 3)}
        ${outcomes.length ? "" : `<p class="empty-row">${filesState === "loading" ? tx("wb.outcomesLoading", "正在读取今天的结案记录…") :
          filesState === "error" ? tx("wb.outcomesErr", "暂时无法读取结案记录") : tx("wb.outcomesEmpty", "今天还没有结案、发布或结论记录")}</p>`}
      </section>`;
    }

    function activityHTML() {
      const activity = (state.activity || []).map((item) => ({
        ...item, tag: item.statusLabel, icon: "circle-dot", tone: "activity",
        title: compact(item.title, 72), detail: compact(item.detail, 120),
      }));
      return `<section class="wb-today-activity card" id="wb-today-activity">
        ${sectionHead(tx("wb.secActivity", "我正在做的"), `<a class="btn small" href="#/collie">${tx("wb.sessionsLink", "会话")}</a>`)}
        ${itemList(activity, "activity", 4) || `<p class="empty-row">${tx("wb.activityEmpty", "当前没有运行中的任务或会话")}</p>`}
      </section>`;
    }

    function attentionHTML(groups) {
      const count = groups.reduce((sum, group) => sum + group.items.length, 0);
      return `<section class="wb-today-attention card" id="wb-today-attention">
        ${sectionHead(tx("wb.secAttention", "需要我处理或关注"), `<a class="btn small" href="${messagesPath}">${tx("wb.pageMessages", "消息")}</a>`)}
        ${!count && !["loading", "error"].includes(state.inboxState)
          ? `<p class="empty-row">${tx("wb.attentionEmpty", "当前没有需要处理的事项")}</p>` : ""}
        ${state.inboxState === "loading" ? `<p class="empty-row" role="status">${tx("wb.inboxLoading", "正在读取收件箱…")}</p>` : ""}
        ${state.inboxState === "error" ? `<p class="empty-row">${tx("wb.inboxErr", '暂时无法读取收件箱，<a href="{href}">打开消息</a>查看。', { href: messagesPath })}</p>` : ""}
        ${groups.map(({ name, items }, i) => items.length ? `<div class="wb-today-attention-group">
          <h3>${name}</h3>
          ${itemList(items, "attention-" + i, 2)}
        </div>` : "").join("")}
        ${Number.isFinite(state.inbox?.unread) ? `<p class="wb-today-inbox-link">${tx("wb.briefUnread", '<a href="{href}">消息</a>有 {n} 个未读会话', { href: messagesPath, n: state.inbox.unread })}</p>` : ""}
      </section>`;
    }

    return `<div class="wb-today-page is-queue">
      <div class="wb-today-grid">
        ${attentionHTML(attentionItems(rows, pending, state))}
        ${activityHTML()}
        ${outcomeHTML()}
      </div>
    </div>`;
  }

  window.duomuWorkbenchTodayStatus = { render };
})();
