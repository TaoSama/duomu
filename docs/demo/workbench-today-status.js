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
  const RUNTIME_ALERT_KINDS = new Set(["router_launch_fail", "router_problem", "delivery_fail"]);

  function resolveUnifiedAlerts(state) {
    if (Array.isArray(state?.alerts)) {
      return state.alerts.filter((item) => item && item.sev !== "info");
    }
    if (!Array.isArray(state?.resource_alerts) || !state.resource_alerts.length) return [];
    const M = window.duomuTopAlerts || globalThis.duomuTopAlerts;
    const localize = (text) => globalThis.DuomuI18n?.localizeAlertText?.(text) ?? String(text ?? "");
    if (M?.buildItems) {
      return M.buildItems({ resourceAlerts: state.resource_alerts, localize }).filter((item) => item && item.sev !== "info");
    }
    return state.resource_alerts
      .filter((alert) => alert && !alert.dismissed)
      .map((alert, i) => {
        const rawSev = String(alert.severity || "").toLowerCase();
        const sev = rawSev === "fatal" || rawSev === "critical" || alert.kind === "resource_critical"
          ? "fatal" : rawSev === "warn" || rawSev === "warning" ? "warn" : rawSev === "info" ? "info" : "error";
        return {
          id: alert.id || alert.dismiss_id || `resource:${alert.kind || "alert"}:${alert.machine_id || "hub"}:${i}`,
          source: "resource",
          sev,
          icon: sev === "fatal" ? "shield-alert" : sev === "warn" ? "triangle-alert" : "circle-x",
          href: alert.kind === "extension" ? "#/auto/hooks/ext/" + encodeURIComponent(alert.extension_id) : "",
          title: alert.kind === "extension" ? (globalThis.DuomuI18n?.extensionSummary?.(alert.summary, alert.extension_id) ?? alert.summary) : localize(alert.summary || ""),
          reason: alert.kind !== "extension" && alert.reason ? localize(alert.reason) : "",
          muted: Boolean(alert.muted_until && Date.parse(alert.muted_until) > Date.now()),
          canMute: Boolean((alert.machine_id || alert.kind) && alert.kind !== "extension" && !RUNTIME_ALERT_KINDS.has(alert.kind)),
          canDismiss: Boolean(alert.dismiss_id),
          dismissId: alert.dismiss_id || "",
          kind: alert.kind || "",
          machineId: alert.machine_id || "hub",
          since: alert.since || "",
          entryId: alert.entry_id || "",
          raw: alert,
        };
      })
      .filter((item) => item.sev !== "info");
  }

  function alertHref(item) {
    if (item.href) return item.href;
    if (item.entryId) return "#/collie?entry=" + encodeURIComponent(item.entryId);
    if (item.kind === "small_model_fail") return "#/auto/hooks/ext/small-model";
    if (item.source === "resource" && !RUNTIME_ALERT_KINDS.has(item.kind)) return "#/auto/events/logs?cat=alert";
    return "#/collie";
  }

  function alertTag(sev) {
    if (sev === "fatal") return tx("wb.tagAlertFatal", "严重");
    if (sev === "warn") return tx("wb.tagAlertWarn", "预警");
    return tx("wb.tagAlert", "异常");
  }

  function render({ esc, ico, rows, pending, state, now, outcomes, filesState, detail, openPanels, tz }) {
    const activeTz = tz || readTzKey();
    const { messagesPath } = window.duomuWorkbenchShell;
    const { itemPath } = window.duomuWorkbenchTodayData;
    const inlineSnoozeId = state?.alertInlineSnoozeId || "";

    function alertActionsHTML(item) {
      if (!item) return "";
      if (inlineSnoozeId && inlineSnoozeId === item.id) {
        const inline = (window.duomuTopAlerts || globalThis.duomuTopAlerts)?.inlineSnoozeHTML?.(item, { esc, ico, tx });
        if (inline) return `<div class="wb-today-alert-acts ta-acts" data-sev="${esc(item.sev || "error")}">${inline}</div>`;
      }
      const parts = [];
      if (item.source === "sse") {
        parts.push(`<button type="button" class="btn small ghost ta-biz" data-ta-reconnect>${esc(tx("alert.reconnectNow", "立即重连"))}</button>`);
      } else if (item.kind === "small_model_fail") {
        parts.push(`<a class="btn small ghost ta-biz" href="#/auto/hooks/ext/small-model">${esc(tx("alert.switchModel", "去换模型"))}</a>`);
      }
      if (item.canMute) {
        const muteTitle = item.muted ? tx("alert.mutedPush2h", "推送已静音 2h") : tx("alert.mutePush2h", "仅静音推送 2h");
        const muteAria = item.muted
          ? tx("alert.mutedPushAria", "推送已静音 2h：{summary}", { summary: item.title })
          : tx("alert.mutePushAria", "仅静音推送 2h：{summary}", { summary: item.title });
        parts.push(`<button type="button" class="icon-btn ta-icon-act${item.muted ? " is-muted" : ""}" data-resource-mute="${esc(item.id)}"${item.muted ? " disabled" : ""} aria-label="${esc(muteAria)}" title="${esc(muteTitle)}">${ico(item.muted ? "bell-off" : "bell")}</button>`);
      }
      if (item.canSnooze !== false) {
        const snoozeAria = esc(tx("alert.snoozeAria", "暂隐显示：{summary}", { summary: item.title }));
        parts.push(`<button type="button" class="btn small ghost ta-snooze-btn" data-ta-snooze-open="${esc(item.id)}" aria-expanded="false" aria-label="${snoozeAria}">${ico("clock")}<span>${esc(tx("alert.snooze", "暂隐"))}</span></button>`);
      }
      if (item.canDismiss) {
        const dismissTitle = item.source === "failover" ? tx("alert.dismissNotice", "关闭提示") : tx("alert.dismiss", "关闭告警");
        const dismissAria = item.source === "failover"
          ? tx("alert.dismissNoticeLabel", "关闭提示：{summary}", { summary: item.title })
          : tx("alert.dismissLabel", "关闭告警：{summary}", { summary: item.title });
        parts.push(`<button type="button" class="icon-btn ta-icon-act" data-resource-dismiss="${esc(item.dismissId || item.id)}" data-ta-dismiss="${esc(item.id)}" aria-label="${esc(dismissAria)}" title="${esc(dismissTitle)}">${ico("x")}</button>`);
      }
      return parts.length ? `<div class="wb-today-alert-acts ta-acts" data-sev="${esc(item.sev || "error")}">${parts.join("")}</div>` : "";
    }

    function attentionItems(pending, state) {
      const pendingItems = [...pending.values()];
      const decisions = pendingItems.filter((item) => !item.review)
        .map((item) => ({
          ...item, href: itemPath(item.id), original: item.href, icon: "bell", tone: "attention",
          detail: compact(item.options.slice(0, 2).join(" / ") || item.context[0]?.text, 120),
        }));
      const decisionPanes = new Set(pendingItems.map((item) => item.pane).filter(Boolean));
      const replies = (state.sessionReplies || []).filter((item) => !decisionPanes.has(item.pane))
        .map((item) => ({ ...item, icon: "message-square-text", tone: "attention" }));
      const inbox = (state.inboxAttention || []).map((item) => ({ ...item, icon: "inbox", tone: "inbox" }));
      const alerts = resolveUnifiedAlerts(state).map((item) => ({
        id: item.id,
        title: item.title,
        detail: item.kind === "extension" ? tx("alert.viewSettings", "点击查看设置")
          : item.reason || (item.machineId && item.machineId !== "hub" ? item.machineId : ""),
        at: item.since || item.raw?.since || "",
        href: alertHref(item),
        tag: alertTag(item.sev),
        icon: item.icon || "triangle-alert",
        tone: item.sev === "warn" ? "attention" : "error",
        sev: item.sev || "error",
        alert: item,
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
      const hasDetail = Boolean(row.detail && row.detail !== row.title);
      const tagHTML = row.tag ? `<span class="pill ${pillTones[row.tone] || "plain"}" title="${esc(row.tag)}"><span class="wb-today-pill-txt">${esc(row.tag)}</span></span>` : "";
      const chevronHTML = row.original || row.alert ? "" : ico("chevron-right");
      const text = `<span class="wb-today-item-icon">${ico(row.icon)}</span>
        <span class="wb-today-item-copy">
          <span class="wb-today-item-head">
            <strong class="tm-title" title="${esc(row.title)}">${esc(row.title)}</strong>
            <span class="wb-today-item-meta">${tagHTML}${!hasDetail ? stamp : ""}${chevronHTML}</span>
          </span>
          ${hasDetail ? `<span class="wb-today-item-foot"><span class="meta">${esc(row.detail)}</span>${stamp}</span>` : ""}
        </span>`;
      const alertAttrs = row.alert
        ? ` data-wb-alert="1" data-alert-id="${esc(row.alert.id)}" data-sev="${esc(row.sev || "error")}"`
        : "";
      return `<li class="wb-today-item"${row.tone ? ` data-tone="${row.tone}"` : ""}${alertAttrs}>
        <a href="${esc(row.href)}" class="row"${row.attrs || ""}${row.id && row.id === detail ? ' aria-current="true"' : ""}>${text}</a>
        ${row.alert ? alertActionsHTML(row.alert) : ""}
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

    function sectionHead(title, statusHTML = "") {
      return `<div class="card-h"><h2 tabindex="-1">${title}</h2>${statusHTML}</div>`;
    }

    function outcomeHTML() {
      const isReport = (item) => item.outcomeKind === "report" || (!item.outcomeKind && item.tag === "任务回报");
      const primary = outcomes.filter((item) => !isReport(item));
      const ordered = [...primary, ...outcomes.filter(isReport)];
      const headStatus = filesState === "loading" && outcomes.length
        ? `<span class="wb-card-status" role="status">${tx("wb.outcomesLoading", "正在读取今天的结案记录…")}</span>`
        : "";
      return `<section class="wb-today-outcomes card" id="wb-today-outcomes">
        ${sectionHead(tx("wb.secOutcomes", "今天做了什么"), headStatus)}
        ${itemList(ordered, "outcomes", 3)}
        ${outcomes.length ? "" : `<p class="empty-row">${filesState === "loading" ? tx("wb.outcomesLoading", "正在读取今天的结案记录…") :
          filesState === "error" ? tx("wb.outcomesErr", "暂时无法读取结案记录") : tx("wb.outcomesEmpty", "今天还没有结案、发布或结论记录")}</p>`}
      </section>`;
    }

    function activityHTML() {
      const activity = (state.activity || []).map((item) => ({
        ...item, tag: item.statusLabel, icon: "circle-dot", tone: "activity",
        title: compact(item.title, 180), detail: compact(item.detail, 280),
      }));
      return `<section class="wb-today-activity card" id="wb-today-activity">
        ${sectionHead(tx("wb.secActivity", "我正在做的"))}
        ${itemList(activity, "activity", 4) || `<p class="empty-row">${tx("wb.activityEmpty", "当前没有运行中的任务或会话")}</p>`}
      </section>`;
    }

    function inboxSkeletonGroupHTML(hint) {
      const n = Number.isInteger(hint) ? hint : 3;
      if (n <= 0) return "";
      const visibleCount = Math.min(2, n);
      const itemSkel = `<li class="wb-today-item wb-today-item-skel" aria-hidden="true">
        <div class="row">
          <span class="wb-today-item-icon skel-box sm"></span>
          <span class="wb-today-item-copy">
            <span class="wb-today-item-head"><span class="skel-line wb-skel-title"></span><span class="skel-pill wb-skel-pill"></span></span>
            <span class="wb-today-item-foot"><span class="skel-line short wb-skel-meta"></span></span>
          </span>
        </div>
      </li>`;
      const moreSkel = n > 2
        ? `<div class="wb-today-more-skel" aria-hidden="true"><span class="skel-line short"></span></div>`
        : "";
      return `<div class="wb-today-attention-group is-loading" aria-busy="true">
        <h3>${tx("wb.attInbox", "消息")}</h3>
        <ul class="rows">${itemSkel.repeat(visibleCount)}</ul>
        ${moreSkel}
      </div>`;
    }

    function attentionHTML(groups) {
      const count = groups.reduce((sum, group) => sum + group.items.length, 0);
      const loadingInbox = state.inboxState === "loading";
      const showInboxSkel = loadingInbox && groups[1].items.length === 0;
      const skelHint = Number.isInteger(state.inboxHint) ? state.inboxHint : 3;
      const inlineLoading = loadingInbox && (count > 0 || skelHint > 0)
        ? `<span class="wb-card-status" role="status">${tx("wb.inboxLoading", "正在读取收件箱…")}</span>`
        : "";
      const inboxFooter = Number.isFinite(state.inbox?.unread)
        ? `<p class="wb-today-inbox-link">${tx("wb.briefUnread", '<a href="{href}">消息</a>有 {n} 个未读会话', { href: messagesPath, n: state.inbox.unread })}</p>`
        : loadingInbox
          ? `<p class="wb-today-inbox-link is-loading" aria-hidden="true"><span class="skel-line wb-skel-link"></span></p>`
          : "";
      return `<section class="wb-today-attention card" id="wb-today-attention">
        ${sectionHead(tx("wb.secAttention", "需要我处理或关注"), inlineLoading)}
        ${!count && !["loading", "error"].includes(state.inboxState)
          ? `<p class="empty-row">${tx("wb.attentionEmpty", "当前没有需要处理的事项")}</p>` : ""}
        ${loadingInbox && !count && skelHint <= 0 ? `<p class="empty-row" role="status">${tx("wb.inboxLoading", "正在读取收件箱…")}</p>` : ""}
        ${state.inboxState === "error" ? `<p class="empty-row">${tx("wb.inboxErr", '暂时无法读取收件箱，<a href="{href}">打开消息</a>查看。', { href: messagesPath })}</p>` : ""}
        ${groups.map(({ name, items }, i) => {
          if (items.length) {
            return `<div class="wb-today-attention-group">
          <h3>${name}</h3>
          ${itemList(items, "attention-" + i, 2)}
        </div>`;
          }
          if (i === 1 && showInboxSkel) return inboxSkeletonGroupHTML(skelHint);
          return "";
        }).join("")}
        ${inboxFooter}
      </section>`;
    }

    return `<div class="wb-today-page is-queue">
      <div class="wb-today-grid">
        ${attentionHTML(attentionItems(pending, state))}
        ${activityHTML()}
        ${outcomeHTML()}
      </div>
    </div>`;
  }

  window.duomuWorkbenchTodayStatus = { render };
})();
