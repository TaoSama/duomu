// The workbench groups conversations across channels. The inbox still owns
// the conversation rows, search, actions and live message history.
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const extApi = window.duomuExt;
  const { inboxFilters, shortTime, inboxPlace } = extApi;
  const origInboxShown = extApi.inboxShown;
  const origInboxListRowsHTML = extApi.inboxListRowsHTML;
  const origInboxHTML = extApi.inboxHTML;
  const { svg: ico } = window.duomuIcons;
  const { channel, aiChannel, listed, unread, atMe, filterCount, chip, chips, rail, channelMenu, search, readAll } = inboxFilters;
  const classic = (key) => inboxFilters.subs.find(([id]) => id === key).slice(1, 3);
  const alert = (c) => !!c.tags?.includes("alert");
  const need = (c) => atMe(c) || (unread(c) && alert(c)) ||
    (classic("dm")[1](c) && c.kind === "dm" && !c.owner && !c.muted);
  const DEFAULT_WINDOW_SIZE = 80;
  const WINDOW_STEP = 80;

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
  const emptyText = (key) => filterSpec(key)[3];

  const hayCache = new WeakMap();
  function convHay(c) {
    const name = c.name || "", chat = c.chat || "", preview = c.preview || "";
    const cached = hayCache.get(c);
    if (cached && cached.name === name && cached.chat === chat && cached.preview === preview) return cached.hay;
    const hay = `${name} ${chat} ${preview}`.toLowerCase();
    hayCache.set(c, { name, chat, preview, hay });
    return hay;
  }

  let shownCache = null;
  function filterShown(r, scope, key, query = "", matches) {
    const convs = r?.convs;
    const active = filterFor(r, key, scope);
    const q = String(query || "").trim().toLowerCase();
    const matchSize = matches?.size || 0;
    if (
      shownCache &&
      shownCache.convs === convs &&
      shownCache.len === (convs?.length || 0) &&
      shownCache.scope === scope &&
      shownCache.active === active &&
      shownCache.q === q &&
      shownCache.matches === matches &&
      shownCache.matchSize === matchSize
    ) {
      return shownCache.list;
    }
    let list = show(r, active, scope);
    if (q) {
      list = list.filter((c) => convHay(c).includes(q) || matches?.has(c.id));
    }
    shownCache = { convs, len: convs?.length || 0, scope, active, q, matches, matchSize, list };
    return list;
  }

  let windowLimit = DEFAULT_WINDOW_SIZE;
  let windowKey = "";
  function syncWindow(scope, key, query) {
    const nextKey = `${scope}|${key}|${String(query || "").trim().toLowerCase()}`;
    if (nextKey !== windowKey) {
      windowKey = nextKey;
      windowLimit = DEFAULT_WINDOW_SIZE;
    }
    return windowLimit;
  }
  function resetWindow() {
    windowLimit = DEFAULT_WINDOW_SIZE;
    windowKey = "";
  }
  function expandWindow(step = WINDOW_STEP) {
    windowLimit += step;
    return windowLimit;
  }
  function getWindowLimit() { return windowLimit; }
  function moreLabel(shownCount, total) {
    return `${tx("common.loadMore", "加载更多")} (${shownCount}/${total})`;
  }
  function moreRowHTML(shownCount, total) {
    return `<li class="wb-messages-more" data-wb-messages-more data-shown="${shownCount}" data-total="${total}"><button type="button" class="btn small ghost" data-wb-messages-load-more>${moreLabel(shownCount, total)}</button></li>`;
  }
  function markPinnedRowHTML(html) {
    return html.replace('<li class="inbox-item">', '<li class="inbox-item" data-wb-messages-pinned="1">');
  }
  function windowedSlice(shown, cur, limit = windowLimit) {
    const headCount = Math.min(shown.length, limit);
    const slice = shown.slice(0, headCount);
    const curIdx = cur ? shown.findIndex((c) => c.id === cur) : -1;
    const pinned = curIdx >= headCount ? shown[curIdx] : null;
    const hasMore = headCount < shown.length && !(pinned && headCount === shown.length - 1);
    return { slice, headCount, pinned, total: shown.length, hasMore };
  }

  function placeholderConv(r, scope) {
    const all = listed(r);
    if (!all.length) return null;
    if (scope !== channel && scope !== aiChannel && scope !== "github") {
      return all.find((c) => c.ext === scope) || all[0];
    }
    return all[0];
  }

  if (typeof origInboxShown === "function") {
    extApi.inboxShown = function workbenchInboxShown(r, scope, sub, query = "", matches, workbench = false) {
      if (workbench || scope === channel) return filterShown(r, scope, sub, query, matches);
      return origInboxShown(r, scope, sub, query, matches, workbench);
    };
  }
  if (typeof origInboxListRowsHTML === "function") {
    extApi.inboxListRowsHTML = function workbenchInboxListRowsHTML(r, cur, scope, sub, query = "", matches, workbench = false, part) {
      if (!workbench && scope !== channel) return origInboxListRowsHTML(r, cur, scope, sub, query, matches, workbench, part);
      const active = filterFor(r, sub, scope);
      const limit = syncWindow(scope, active, query);
      const shown = filterShown(r, scope, active, query, matches);
      if (!shown.length) {
        const seed = !String(query || "").trim() ? placeholderConv(r, scope) : null;
        return origInboxListRowsHTML({ ...r, convs: seed ? [seed] : [] }, cur, scope, active, query, matches, workbench);
      }
      const { slice, headCount, pinned, total, hasMore } = windowedSlice(shown, cur, limit);
      let html = origInboxListRowsHTML({ ...r, convs: slice }, cur, scope, active, query, matches, workbench);
      if (pinned) {
        html += markPinnedRowHTML(origInboxListRowsHTML({ ...r, convs: [pinned] }, cur, scope, active, query, matches, workbench));
      }
      return hasMore ? html + moreRowHTML(headCount, total) : html;
    };
  }
  if (typeof origInboxHTML === "function") {
    extApi.inboxHTML = function workbenchInboxHTML(r, cur, detail, scope, sub, opts = {}) {
      if (!opts?.workbench && scope !== channel) return origInboxHTML(r, cur, detail, scope, sub, opts);
      const all = listed(r);
      if (!all.length) return origInboxHTML(r, cur, detail, scope, sub, opts);
      const active = filterFor(r, sub, scope);
      const query = String(opts?.query || "");
      const limit = syncWindow(scope, active, query);
      const shown = filterShown(r, scope, active, query, opts?.matches);
      if (!shown.length) {
        const seed = placeholderConv(r, scope);
        return origInboxHTML({ ...r, convs: seed ? [seed] : [] }, cur, detail, scope, active, opts);
      }
      const { slice, headCount, pinned, total, hasMore } = windowedSlice(shown, cur, limit);
      const html = origInboxHTML({ ...r, convs: slice }, cur, detail, scope, active, opts);
      const tail = (pinned ? markPinnedRowHTML(origInboxListRowsHTML({ ...r, convs: [pinned] }, cur, scope, active, query, opts?.matches, true)) : "")
        + (hasMore ? moreRowHTML(headCount, total) : "");
      if (!tail) return html;
      const marker = '</ul></div>\n        </div>\n        <div class="inbox-detail"';
      const idx = html.indexOf(marker);
      return idx >= 0 ? html.slice(0, idx) + tail + html.slice(idx) : html.replace("</ul></div>", tail + "</ul></div>");
    };
  }

  function createSearchController({ delayMs = 120, onCommit } = {}) {
    let composing = false;
    let timer = null;
    let raf = 0;
    let pendingValue = null;

    function cancelScheduled() {
      if (timer !== null) { clearTimeout(timer); timer = null; }
      if (raf && typeof cancelAnimationFrame === "function") { cancelAnimationFrame(raf); raf = 0; }
    }
    function flush(value) {
      cancelScheduled();
      pendingValue = null;
      onCommit?.(value);
    }
    function scheduleFlush(value) {
      pendingValue = value;
      if (typeof requestAnimationFrame === "function") {
        if (raf) cancelAnimationFrame(raf);
        raf = requestAnimationFrame(() => {
          raf = 0;
          const v = pendingValue;
          pendingValue = null;
          if (v !== null) onCommit?.(v);
        });
      } else {
        flush(value);
      }
    }
    return {
      isComposing: () => composing,
      onCompositionStart() {
        composing = true;
        cancelScheduled();
      },
      onInput(value, opts = {}) {
        if (composing || opts.isComposing) return;
        const next = String(value ?? "");
        cancelScheduled();
        if (!next.trim()) {
          flush(next);
          return;
        }
        timer = setTimeout(() => {
          timer = null;
          scheduleFlush(next);
        }, delayMs);
      },
      onCompositionEnd(value) {
        composing = false;
        const next = String(value ?? "");
        cancelScheduled();
        scheduleFlush(next);
      },
      cancel() {
        composing = false;
        pendingValue = null;
        cancelScheduled();
      },
    };
  }

  function parseSingleItem(html) {
    const box = document.createElement("ul");
    box.innerHTML = html;
    return box.firstElementChild;
  }

  function focusRow(row) {
    if (!row) return;
    const focusTarget = row.querySelector?.("button, a, [tabindex], [data-conv]") || row;
    if (typeof focusTarget.focus === "function") {
      if (!focusTarget.hasAttribute?.("tabindex") && !focusTarget.matches?.("button, a")) {
        focusTarget.setAttribute?.("tabindex", "-1");
      }
      focusTarget.focus({ preventScroll: true });
    }
  }

  function patchRows(ul, items, moreHTML = "", moreInfo = null) {
    if (!ul) return;
    if (typeof document?.createElement !== "function") {
      ul.innerHTML = items.map((item) => item.html).join("") + moreHTML;
      return;
    }
    const existingByKey = new Map();
    let existingMore = null;
    for (const child of [...ul.children]) {
      if (child.hasAttribute?.("data-wb-messages-more")) {
        existingMore = child;
        continue;
      }
      const key = child._wbConvKey || child.querySelector?.("[data-conv]")?.dataset?.conv;
      if (key && !existingByKey.has(key)) existingByKey.set(key, child);
    }
    const active = document.activeElement;
    const focusedMore = !!(existingMore && active && existingMore.contains(active));
    const focusedRowEl = !focusedMore && active && ul.contains(active) ? active.closest?.("li.inbox-item") : null;
    const focusedRowKey = focusedRowEl
      ? (focusedRowEl._wbConvKey || focusedRowEl.querySelector?.("[data-conv]")?.dataset?.conv || "")
      : "";

    const nextNodes = [];
    const used = new Set();
    let firstAdded = null;
    let moreNode = null;
    for (const item of items) {
      const existing = existingByKey.get(item.key);
      if (existing && (existing._wbRowHTML === item.html || (!existing._wbRowHTML && existing.outerHTML === item.html))) {
        existing._wbRowHTML = item.html;
        used.add(existing);
        nextNodes.push(existing);
      } else {
        const node = parseSingleItem(item.html);
        if (node) {
          node._wbConvKey = item.key;
          node._wbRowHTML = item.html;
          if (!firstAdded) firstAdded = node;
          nextNodes.push(node);
        }
      }
    }
    if (moreHTML) {
      if (existingMore && moreInfo) {
        existingMore.dataset.shown = String(moreInfo.shown);
        existingMore.dataset.total = String(moreInfo.total);
        const btn = existingMore.querySelector?.("[data-wb-messages-load-more]");
        if (btn) btn.textContent = moreLabel(moreInfo.shown, moreInfo.total);
        used.add(existingMore);
        moreNode = existingMore;
        nextNodes.push(existingMore);
      } else {
        moreNode = parseSingleItem(moreHTML);
        if (moreNode) nextNodes.push(moreNode);
      }
    }
    for (const child of [...ul.children]) {
      if (!used.has(child)) child.remove();
    }
    for (let i = 0; i < nextNodes.length; i++) {
      const want = nextNodes[i];
      const curNode = ul.children[i] || null;
      if (curNode !== want) ul.insertBefore(want, curNode);
    }
    if (focusedMore) {
      if (moreNode) {
        if (!moreNode.contains(document.activeElement)) {
          moreNode.querySelector?.("[data-wb-messages-load-more]")?.focus?.({ preventScroll: true });
        }
      } else {
        const rows = ul.querySelectorAll("li.inbox-item");
        focusRow(firstAdded || rows[rows.length - 1] || null);
      }
    } else if (focusedRowKey && (!document.activeElement || !ul.contains(document.activeElement))) {
      const match = [...ul.children].find((child) =>
        (child._wbConvKey || child.querySelector?.("[data-conv]")?.dataset?.conv) === focusedRowKey
      );
      focusRow(match);
    }
  }

  function renderPatchedRows(ul, r, cur, scope, sub, query = "", matches, limit = null) {
    const active = filterFor(r, sub, scope);
    const effLimit = limit ?? syncWindow(scope, active, query);
    const shown = filterShown(r, scope, active, query, matches);
    if (!shown.length) {
      const seed = !String(query || "").trim() ? placeholderConv(r, scope) : null;
      ul.innerHTML = origInboxListRowsHTML({ ...r, convs: seed ? [seed] : [] }, cur, scope, active, query, matches, true);
      return shown;
    }
    const { slice, headCount, pinned, total, hasMore } = windowedSlice(shown, cur, effLimit);
    const items = slice.map((c) => ({
      key: c.id,
      html: origInboxListRowsHTML({ ...r, convs: [c] }, cur, scope, active, query, matches, true),
    }));
    if (pinned) {
      items.push({
        key: pinned.id,
        html: markPinnedRowHTML(origInboxListRowsHTML({ ...r, convs: [pinned] }, cur, scope, active, query, matches, true)),
      });
    }
    patchRows(ul, items, hasMore ? moreRowHTML(headCount, total) : "", hasMore ? { shown: headCount, total } : null);
    return shown;
  }

  function appendMoreRows(ul, r, cur, scope, sub, query = "", matches) {
    if (!ul || !r) return false;
    const more = ul.querySelector("[data-wb-messages-more]");
    if (!more) return false;
    const active = filterFor(r, sub, scope);
    const shown = filterShown(r, scope, active, query, matches);
    const already = Number(more.dataset.shown || 0);
    if (already >= shown.length) { more.remove(); return false; }
    windowKey = `${scope}|${active}|${String(query || "").trim().toLowerCase()}`;
    windowLimit = Math.max(already + WINDOW_STEP, windowLimit + WINDOW_STEP);
    const end = Math.min(shown.length, windowLimit);
    const curIdx = cur ? shown.findIndex((c) => c.id === cur) : -1;
    const pinnedStillBeyond = curIdx >= end;
    const hasMore = end < shown.length && !(pinnedStillBeyond && end === shown.length - 1);
    const batch = shown.slice(already, end);
    const batchHTML = origInboxListRowsHTML({ ...r, convs: batch }, cur, scope, active, query, matches, true);
    if (typeof document?.createElement === "function") {
      const pinnedEl = ul.querySelector("[data-wb-messages-pinned]");
      if (pinnedEl && !pinnedStillBeyond) pinnedEl.remove();
      const anchor = (pinnedStillBeyond && pinnedEl && pinnedEl.parentNode === ul) ? pinnedEl : more;
      let firstNew = null;
      for (const c of batch) {
        const rowHtml = origInboxListRowsHTML({ ...r, convs: [c] }, cur, scope, active, query, matches, true);
        const child = parseSingleItem(rowHtml);
        if (!child) continue;
        child._wbConvKey = c.id;
        child._wbRowHTML = rowHtml;
        if (!firstNew) firstNew = child;
        ul.insertBefore(child, anchor);
      }
      if (hasMore) {
        more.dataset.shown = String(end);
        more.dataset.total = String(shown.length);
        const btn = more.querySelector("[data-wb-messages-load-more]");
        if (btn) btn.textContent = moreLabel(end, shown.length);
      } else {
        const hadFocus = !!(document.activeElement && more.contains(document.activeElement));
        more.remove();
        if (hadFocus) focusRow(firstNew);
      }
    } else {
      more.remove();
      ul.innerHTML += batchHTML + (hasMore ? moreRowHTML(end, shown.length) : "");
    }
    return true;
  }

  const channelNames = { larkx: "飞书", wechat: "微信" };
  const stateDefs = {
    pending: ["wb.syncPending", "检查中"],
    healthy: ["wb.syncHealthy", "正常"],
    login: ["wb.syncLogin", "未登录"],
    error: ["wb.syncError", "出错"],
  };
  const stateTone = { pending: "attn", login: "attn", error: "bad" };
  const channelName = (id) => globalThis.DuomuI18n?.localizeExtLabel?.(id, channelNames[id] || id) || channelNames[id] || id;
  const activeChannels = (sync) => Object.entries(sync || {}).filter(([, status]) => status.state !== "off");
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
      const labelHTML = esc(`${label} · ${tx(...stateDefs[state])}`);
      const statusHTML = stateTone[state] ? `<span class="pill ${stateTone[state]}">${labelHTML}</span>` : `<span>${labelHTML}</span>`;
      return `<span class="wb-messages-channel" data-state="${state}">${statusHTML}${checkedHTML}</span>`;
    });
    return `<div class="wb-messages-sync" role="group" aria-label="${esc(tx("wb.syncStatusAria", "渠道同步状态"))}">${rows.join("")}</div>`;
  }

  const MAIN_FILTERS = ["need", "unread", "all"];
  // Phones and foldables keep the main filters in reach; the rest open from one button, named after the chosen one.
  function compactFilters(filters, scope, toolbar, esc) {
    const main = MAIN_FILTERS.map((key) => filters.find(([id]) => id === key));
    const rest = filters.filter(([id]) => !MAIN_FILTERS.includes(id)), picked = rest.find((f) => f[4]);
    const count = ([, , n, , , tone]) => `<span class="inbox-nav-n${tone}">${n}</span>`;
    const more = tx("wb.msgMoreFilters", "更多筛选");
    return `<div class="wb-messages-filters">${rail(scope, toolbar(main.map(([id, label, n, , ...state]) => chip(id, label, n, "", ...state, true))))}
        <div class="menu-wrap">
          <button type="button" class="inbox-chip${picked ? " on" : ""}" data-menu="wb-messages-filter-menu" aria-controls="wb-messages-filter-menu" aria-expanded="false"${picked ? "" : ` aria-label="${esc(more)}"`}><span>${esc(picked ? picked[1] : tx("common.more", "更多"))}</span>${picked ? count(picked) : ""}${ico("chevron-down")}</button>
          <div class="menu wb-messages-menu" id="wb-messages-filter-menu" role="group" aria-label="${esc(more)}" data-escape-menu hidden>${rest.map((f) =>
            `<button type="button" data-wb-inbox-filter="${esc(f[0])}"${f === picked ? ' class="on" aria-current="true"' : ""}>${ico(f[3])}<span>${esc(f[1])}</span>${count(f)}</button>`).join("")}</div>
        </div></div>`;
  }

  function header(r, key, format, { scope = channel, query = "", matches, helpOpen = false, searchOpen = false, compact = false } = {}) {
    const convs = scopeConvs(r, scope);
    const hasAlerts = convs.some(alert);
    const active = filterFor(r, key, scope);
    const icons = { need: "eye", all: "message-square-text", pinned: "pin", unread: "message-square-dot", at: "at-sign", dm: "user", group: "users", doc: "file-text", alarm: "triangle-alert" };
    const filters = getFilters()
      .filter(([id]) => (id !== "alarm" || hasAlerts) && (id !== "pinned" || hasPinnedFilter(scope)) && (id !== "doc" || scope === channel || scope === "larkx"))
      .map(([id, label, pick]) => {
        const n = filterCount(convs, id, pick);
        return [id, label, n, icons[id], id === active, n && id === "at" ? " attn" : n && !["all", "pinned"].includes(id) ? " info" : ""];
      });
    const toolbar = (buttons) => chips(tx("wb.msgFilterAria", "筛选消息"), buttons.join(""));
    const place = inboxPlace(r, scope, active, true);
    const shown = place.github ? [] : filterShown(r, scope, active, query, matches);
    const scopeLabel = place.github ? r?.channels?.github?.label || "GitHub"
      : place.on ? tx("ext.aiHandled", "已交给 AI")
      : (place.ch ? (globalThis.DuomuI18n?.localizeExtLabel?.(place.ch.id, place.ch.label) || place.ch.label) : "");
    const { esc } = format;
    const searchAria = esc(tx("inbox.searchAria", "搜索会话"));
    const searchButton = `<button type="button" class="icon-btn" data-wb-inbox-search-toggle aria-label="${searchAria}" aria-expanded="${searchOpen}" aria-controls="wb-messages-search-panel" data-tip="${searchAria}">${ico("search")}</button>`;
    const searchPanel = `<div class="wb-messages-search-panel" id="wb-messages-search-panel" data-wb-inbox-search-panel${searchOpen ? "" : " hidden"}>${search(query, shown.length)}</div>`;
    const toolsTitle = tx("wb.msgToolsTitle", "渠道和消息操作");
    const toolsAria = scopeLabel ? tx("wb.msgToolsScopedAria", "{scope}，渠道和消息操作", { scope: scopeLabel }) : toolsTitle;
    return `<div class="wb-messages-head">
      <div class="wb-messages-toolbar">
        ${place.github ? "" : compact ? compactFilters(filters, scope, toolbar, format.esc) : rail(scope, toolbar(filters.map((f) => chip(...f, true))))}
        <div class="wb-messages-actions">${place.github ? "" : searchButton}
        <div class="menu-wrap wb-messages-tools">
          <button type="button" class="icon-btn" data-menu="wb-messages-menu" aria-controls="wb-messages-menu" aria-expanded="false" data-tip="${esc(toolsTitle)}" data-tip-icon-only aria-label="${esc(toolsAria)}">${scopeLabel ? `<span>${esc(scopeLabel)}</span>${ico("chevron-down")}` : ico("ellipsis")}</button>
          <div class="menu wb-messages-menu" id="wb-messages-menu" data-escape-menu hidden>${channelMenu(place, r, helpOpen)}${place.github ? "" : readAll(shown.some(unread))}
            <hr>
            <button type="button" data-wb-refresh-messages>${tx("wb.refreshMsgs", "刷新消息")}</button>
            <button type="button" data-wb-switch>${esc(tx("wb.searchWorkbench", "搜索工作台"))}</button></div>
        </div></div>
        ${place.github ? "" : searchPanel}
      </div>
      ${channelSync(r?.channel_sync, format)}</div>`;
  }

  window.duomuWorkbenchMessages = {
    channel, filterFor, show, emptyText, header, alert,
    filterShown, createSearchController, patchRows, renderPatchedRows, appendMoreRows,
    resetWindow, expandWindow, getWindowLimit, DEFAULT_WINDOW_SIZE, WINDOW_STEP,
  };
})();
