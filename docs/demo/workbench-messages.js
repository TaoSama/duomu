// The workbench groups conversations across channels. The inbox still owns
// the conversation rows, search, actions and live message history.
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const { inboxFilters, shortTime, inboxPlace, inboxShown } = window.duomuExt;
  const { svg: ico } = window.duomuIcons;
  const { channel, aiChannel, listed, unread, atMe, filterCount, chip, chips, rail, channelMenu, search, readAll } = inboxFilters;
  const classic = (key) => inboxFilters.subs.find(([id]) => id === key).slice(1, 3);
  const alert = (c) => !!c.tags?.includes("alert");
  const need = (c) => atMe(c) || (unread(c) && alert(c)) ||
    (classic("dm")[1](c) && c.kind === "dm" && !c.owner && !c.muted);
  const getFilters = () => [
    ["need", tx("wb.needLook", "需要看"), need, tx("wb.msgEmptyNeed", "没有需要看的消息")],
    ["all", ...classic(""), tx("inbox.emptyNone", "没有会话")],
    ["pinned", ...classic("pinned"), tx("inbox.emptyPinned", "还没有置顶会话")],
    ["unread", ...classic("unread"), tx("wb.msgEmptyUnread", "没有未读会话")],
    ["at", ...classic("at"), tx("wb.msgEmptyAt", "没有未读的 @ 消息")],
    ["dm", ...classic("dm"), tx("wb.msgEmptyDm", "没有未读的单聊")],
    ["group", ...classic("group"), tx("wb.msgEmptyGroup", "没有未读的群聊")],
    ["doc", ...classic("doc"), tx("wb.msgEmptyDoc", "没有文档评论")],
    ["alarm", tx("wb.msgFilterAlarm", "线上告警"), alert, tx("wb.msgEmptyAlarm", "没有线上告警")],
  ];
  const filterSpec = (key) => {
    const list = getFilters();
    return list.find(([id]) => id === key) || list[0];
  };
  const scopeConvs = (r, scope) => scope === channel ? listed(r) : listed(r).filter(
    (c) => scope === aiChannel ? c.on : c.ext === scope);
  const hasPinnedFilter = (scope) => scope !== channel && scope !== aiChannel && scope !== "github";
  const filterFor = (r, key, scope = channel) => (key === "alarm" && !scopeConvs(r, scope).some(alert)) ||
    (key === "pinned" && !hasPinnedFilter(scope)) || (key === "doc" && scope !== channel && scope !== "larkx") ? "need" : filterSpec(key)[0];
  const show = (r, key, scope = channel) => scopeConvs(r, scope).filter(filterSpec(filterFor(r, key, scope))[2]);
  const countNeed = (r) => listed(r).filter(need).length;
  const emptyText = (key) => filterSpec(key)[3];

  const channelNames = { larkx: "飞书", wechat: "微信" };
  const stateDefs = {
    pending: ["wb.syncPending", "检查中"],
    healthy: ["wb.syncHealthy", "正常"],
    login: ["wb.syncLogin", "未登录"],
    error: ["wb.syncError", "出错"],
  };
  const stateLabel = (s) => stateDefs[s] ? tx(stateDefs[s][0], stateDefs[s][1]) : tx("wb.syncPending", "检查中");
  const channelName = (id) => globalThis.DuomuI18n?.localizeExtLabel?.(id, channelNames[id] || id) || channelNames[id] || id;
  const activeChannels = (sync) => Object.entries(sync || {}).filter(([, status]) => status.state !== "off");
  const channelMachines = (rows) => [...new Set(rows.map(([, status]) => status.machine).filter(Boolean))].join(" / ");
  function meta(r) {
    const rows = activeChannels(r?.channel_sync);
    if (!rows.length) return "";
    const names = rows.map(([id]) => channelName(id)).join(" + ");
    return [tx("wb.extSuffix", "{names}扩展", { names }), channelMachines(rows)].filter(Boolean).join(" · ");
  }
  function channelSync(sync, { esc, when }) {
    const entries = activeChannels(sync);
    if (!entries.length) return "";
    const rows = entries.map(([id, status]) => {
      const label = channelName(id);
      const state = Object.hasOwn(stateDefs, status.state) ? status.state : "pending";
      const checked = status.checked_at;
      const minutes = Math.max(0, Math.floor((Date.now() - Date.parse(checked)) / 60_000));
      let checkedHTML = "";
      if (Number.isFinite(minutes)) {
        const age = minutes < 1 ? tx("wb.checkedJustNow", "刚刚检查")
          : minutes < 60 ? tx("wb.checkedMinsAgo", "{m} 分钟前检查", { m: minutes })
          : tx("wb.checkedAt", "检查于 {time}", { time: shortTime(checked) });
        checkedHTML = ` · <time datetime="${esc(checked)}" title="${esc(when(checked))}">${esc(age)}</time>`;
      }
      const runTitle = status.machine ? ` title="${esc(tx("wb.channelRunsOn", "{label}运行在 {machine}", { label, machine: status.machine }))}"` : "";
      return `<span class="wb-messages-channel" data-state="${state}"${runTitle}><span class="wb-messages-sync-dot" aria-hidden="true"></span><span>${esc(label)} · ${stateLabel(state)}${checkedHTML}</span></span>`;
    });
    const machines = channelMachines(entries);
    const machine = machines ? `<span class="wb-messages-machine">${tx("wb.extRunOn", "运行在 {machine}", { machine: esc(machines) })}</span>` : "";
    return `<div class="wb-messages-sync" role="group" aria-label="${esc(tx("wb.syncStatusAria", "渠道同步状态"))}">${rows.join("")}${machine}</div>`;
  }

  function header(r, key, format, { scope = channel, query = "", matches, helpOpen = false, searchOpen = false, menuOpen = false } = {}) {
    const convs = scopeConvs(r, scope);
    const hasAlerts = convs.some(alert);
    const active = filterFor(r, key, scope);
    const buttons = getFilters()
      .filter(([id]) => (id !== "alarm" || hasAlerts) && (id !== "pinned" || hasPinnedFilter(scope)) && (id !== "doc" || scope === channel || scope === "larkx"))
      .map(([id, label, pick]) => {
        const n = filterCount(convs, id, pick);
        return chip(id, label, n, "", id === active, id === "doc" && n ? " info" : "", true);
      });
    const place = inboxPlace(r, scope, active, true);
    const shown = place.github ? [] : inboxShown(r, scope, active, query, matches, true);
    const scopeLabel = place.github ? r?.channels?.github?.label || "GitHub"
      : place.on ? tx("ext.aiHandled", "已交给 AI")
      : (place.ch ? (globalThis.DuomuI18n?.localizeExtLabel?.(place.ch.id, place.ch.label) || place.ch.label) : "");
    const { esc } = format;
    const searchAria = esc(tx("inbox.searchAria", "搜索会话"));
    const searchButton = `<button type="button" class="icon-btn" data-wb-inbox-search-toggle aria-label="${searchAria}" aria-expanded="${searchOpen}" aria-controls="wb-messages-search-panel" title="${searchAria}">${ico("search")}</button>`;
    const searchPanel = `<div class="wb-messages-search-panel" id="wb-messages-search-panel" data-wb-inbox-search-panel${searchOpen ? "" : " hidden"}>${search(query, shown.length)}</div>`;
    const toolsTitle = tx("wb.msgToolsTitle", "渠道和消息操作");
    const toolsAria = scopeLabel ? tx("wb.msgToolsScopedAria", "{scope}，渠道和消息操作", { scope: scopeLabel }) : toolsTitle;
    return `<div class="wb-messages-head"><h1>${tx("wb.pageMessages", "消息")}</h1><p>${hasAlerts ? tx("wb.msgLeadAlerts", "飞书和微信的会话在一处，线上告警单独一栏。") : tx("wb.msgLead", "飞书和微信的会话在一处。")}</p>
      <div class="wb-messages-toolbar">
        ${place.github ? "" : rail(scope, chips(tx("wb.msgFilterAria", "筛选消息"), buttons.join("")))}
        ${place.github ? "" : searchButton}
        <details class="wb-messages-tools"${menuOpen ? " open" : ""}>
          <summary class="icon-btn" title="${esc(toolsTitle)}" aria-label="${esc(toolsAria)}">${scopeLabel ? `<span>${esc(scopeLabel)}</span>${ico("chevron-down")}` : ico("ellipsis")}</summary>
          <div class="wb-messages-menu">${channelMenu(place, r, helpOpen)}${place.github ? "" : readAll(shown.some(unread))}</div>
        </details>
        ${place.github ? "" : searchPanel}
      </div>
      ${channelSync(r?.channel_sync, format)}</div>`;
  }

  window.duomuWorkbenchMessages = { channel, filterFor, show, countNeed, emptyText, header, meta, alert };
})();
