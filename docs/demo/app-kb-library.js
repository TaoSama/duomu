duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderKBLibrary() { return renderKBLibrary; },
    get refreshKBEntries() { return refreshEntries; },
    get patchKBListBody() { return patchListBody; },
    get refreshKBListAfterMutation() { return refreshListAfterMutation; },
    get kbTileHTML() { return tileHTML; },
    get kbEntryBadges() { return entryBadges; },
  };

  const { esc, ico } = shared;
  const h = () => shared.kbHelpers;
  let searchTimer = null, searchRequest, composingInput, pausedSearch = false;
  let delegated = false;
  let filterRail = null;

  function extOf(source) {
    return source?.startsWith("ext:") ? source.slice(4) : "";
  }

  function tileHTML(e, sizeCls = "") {
    const kind = e?.kind || "doc";
    const size = sizeCls ? " " + sizeCls : "";
    if (kind === "project") {
      const tone = h().importanceTone(e.importance).tile || "t-p2";
      return `<span class="kb-tile ${tone}${size}" aria-hidden="true">${ico("folder")}</span>`;
    }
    if (kind === "topic") {
      return `<span class="kb-tile t-topic${size}" aria-hidden="true">${ico("lightbulb")}</span>`;
    }
    if (["chat", "doc", "person"].includes(kind)) {
      const portrait = e.portrait || {};
      const docType = portrait.doc_type || globalThis.duomuLarkCore?.larkDocRef(e.item_url, { includeBitable: true })?.kind;
      const ext = extOf(e.source) || (portrait.avatar || portrait.chat_kind || docType ? "larkx" : "");
      const chatKind = portrait.chat_kind || e.chat_kind || "group";
      const av = duomuExt.avatar({ ext, kind: kind === "chat" ? chatKind : kind, name: e.title, avatar: portrait.avatar, doc_type: docType }, h().sourceLabel(e.source));
      return `<span class="kb-ava-wrap${size}${kind === "chat" && chatKind === "group" ? " kb-ava-grp" : ""}" aria-hidden="true">${av}</span>`;
    }
    const meta = h().KIND_META[kind] || h().KIND_META.doc;
    return `<span class="kb-tile${size}" aria-hidden="true">${ico(meta.icon)}</span>`;
  }

  function entrySummaryLine(e) {
    const t = h().tt;
    if (e.one_line) return e.one_line;
    if (e.note) return e.note;
    if (e.kind === "person") {
      const p = Number(e.project_count) || 0;
      const c = Number(e.chat_count) || 0;
      if (p && c) return t("kb.personStats", "{p} 个项目 · {c} 个会话", { p, c });
      if (p) return t("kb.personStatsProjects", "{p} 个项目", { p });
      if (c) return t("kb.personStatsChats", "{c} 个会话", { c });
    }
    if (e.kind === "topic" && Number(e.point_count) > 0) {
      return t("kb.pointCount", "{n} 条知识点", { n: e.point_count });
    }
    if (e.kind === "doc" && e.where_name) return e.where_name;
    return "";
  }

  function entryBadges(e, showKind) {
    const t = h().tt;
    const parts = [];
    if (showKind) parts.push(`<span class="kb-badge">${esc(h().kindLabel(e.kind))}</span>`);
    if (e.kind === "project" && e.project_status) {
      const sm = h().projectStatusMeta(e.project_status);
      if (sm) parts.push(`<span class="kb-badge ${sm.badge}">${esc(sm.text)}</span>`);
    }
    if (e.importance === "P0" || e.importance === "P1") {
      const imp = h().importanceTone(e.importance);
      parts.push(`<span class="kb-badge ${imp.badge}">${esc(e.importance)}</span>`);
    }
    if (e.pinned) parts.push(`<span class="kb-badge">${esc(t("kb.pinnedFlag", "重点"))}</span>`);
    if (!e.private && !h().isRawKind(e.kind)) {
      parts.push(`<span class="kb-badge ok">${esc(t("kb.publicFlag", "已公开"))}</span>`);
    }
    if (e.status === "fading") parts.push(`<span class="kb-badge">${esc(t("kb.staleFlag", "久未用"))}</span>`);
    for (const tag of (e.tags || []).slice(0, 2)) {
      parts.push(`<span class="meta-tag">#${esc(tag)}</span>`);
    }
    return parts.join("");
  }

  function emptyHTML(icon, title, desc, action = "") {
    return `<div class="kb-empty"><div class="kb-empty-ico">${ico(icon)}</div><h3>${esc(title)}</h3><p>${esc(desc)}</p>${action}</div>`;
  }

  // Background mutations (visibility/restore) must keep the open archive
  // selected even when it sits outside the current kind filter or entry
  // window; only an explicit filter switch or a delete lets the selection move.
  async function refreshEntries({ preserveSelection = false, append = false, isCurrent } = {}) {
    const st = h().state;
    const seq = (st.entriesSeq = (st.entriesSeq || 0) + 1);
    if (!append) st.entriesLoadingMore = false;
    const kind = st.kindFilter;
    const offset = append ? st.entries.length : 0;
    const data = await h().api.entries(kind, { offset, limit: 40 });
    if (seq !== st.entriesSeq || kind !== st.kindFilter || (isCurrent && !isCurrent())) return null;
    if (data.counts) st.counts = data.counts;
    const rows = (data.entries || []).map((entry) => ({ ...entry, portrait: data.portraits?.[entry.object_id] }));
    if (append) {
      const seen = new Set(st.entries.map((e) => e.object_id));
      for (const r of rows) if (!seen.has(r.object_id)) st.entries.push(r);
    } else {
      st.entries = rows;
    }
    st.entriesTotal = typeof data.total === "number" ? data.total : st.entries.length;
    st.entriesHasMore = Boolean(data.has_more);
    st.entriesLoaded = true;
    if (!append && !preserveSelection && !st.entries.some((e) => e.object_id === st.selectedId)) {
      st.selectedId = st.entries[0]?.object_id || "";
    }
    return st.entries;
  }

  // Single post-mutation list refresh: re-run an active search so a trashed or
  // hidden id leaves the result rows, otherwise redraw the grouped list.
  async function refreshListAfterMutation() {
    const st = h().state;
    renderTop();
    if (st.query.trim()) {
      st.search.seq++;
      await runSearch(st.search.seq);
    } else {
      patchListBody();
    }
  }

  function renderEntryRow(e, selected) {
    const sum = entrySummaryLine(e);
    const badges = entryBadges(e, h().state.kindFilter === "all");
    const shortT = h().formatTime(e.updated_at);
    const fullT = h().formatFullTime(e.updated_at);
    return `<button type="button" class="kb-entry ${selected ? "sel" : ""}" data-kb-open="${esc(e.object_id)}">
      ${tileHTML(e)}
      <span class="kb-entry-body">
        <span class="kb-entry-top">
          <span class="kb-entry-title">${esc(h().entryDisplayTitle(e))}</span>
          ${shortT ? `<time class="kb-entry-time"${fullT ? ` title="${esc(fullT)}"` : ""}>${esc(shortT)}</time>` : ""}
        </span>
        ${sum ? `<span class="kb-entry-sum">${esc(sum)}</span>` : ""}
        ${badges ? `<span class="kb-entry-meta">${badges}</span>` : ""}
      </span>
    </button>`;
  }

  function renderGroups(entries, selectedID) {
    const t = h().tt;
    const st = h().state;
    const { pinned, active, fading } = h().groupEntries(entries);
    const sections = [];
    const total = Math.max(st.entriesTotal || 0, entries.length);
    if (pinned.length) {
      sections.push(`<div class="kb-sec"><div class="kb-sec-head"><span>${esc(t("kb.groupPinned", "重点"))}</span><span>${pinned.length}</span></div>
        <div class="kb-sec-card">${pinned.map((e) => renderEntryRow(e, e.object_id === selectedID)).join("")}</div></div>`);
    }
    if (active.length) {
      const activeTotal = !pinned.length && !fading.length && total > active.length ? total : active.length;
      sections.push(`<div class="kb-sec"><div class="kb-sec-head"><span>${esc(pinned.length ? t("kb.groupOther", "其他活跃") : t("kb.groupActive", "全部"))}</span><span>${activeTotal}</span></div>
        <div class="kb-sec-card">${active.map((e) => renderEntryRow(e, e.object_id === selectedID)).join("")}</div></div>`);
    }
    if (fading.length) {
      sections.push(`<div class="kb-sec"><div class="kb-sec-card">
        <details class="kb-sec-fold"><summary><span>${esc(t("kb.groupStale", "久未用"))}</span><span class="muted">${fading.length}</span>${ico("chevron-right", "chev")}</summary>
        <div>${fading.map((e) => renderEntryRow(e, e.object_id === selectedID)).join("")}</div></details></div>
        <p class="kb-sec-foot">${esc(t("kb.groupStaleFoot", "超过 60 天未被引用的条目自动收纳于此。"))}</p></div>`);
    }
    if (st.entriesHasMore) {
      const rem = Math.max(1, total - entries.length);
      const step = Math.min(40, rem);
      sections.push(`<div class="kb-list-foot">
        <span class="muted">${esc(t("kb.listShown", "已显示 {shown} / {total}", { shown: entries.length, total }))}</span>
        <button type="button" class="btn small" data-kb-load-more${st.entriesLoadingMore ? " disabled" : ""}>${esc(st.entriesLoadingMore ? t("common.loading", "加载中…") : t("kb.loadMore", "再显示 {n} 个", { n: step }))}</button>
      </div>`);
    }
    return sections.join("");
  }

  function renderSearchResults(results, q, selectedID) {
    const t = h().tt;
    if (!results.length) {
      const st = h().state;
      return emptyHTML("search", t("kb.noResultsTitle", "无结果", { q }),
        st.scope === "public" ? t("kb.noResultsPublic", "切换到全部范围查看私密档案。") : t("kb.noResultsHint", "换个关键词试试。"));
    }
    const groups = new Map();
    for (const hit of results) {
      if (!groups.has(hit.kind)) groups.set(hit.kind, []);
      groups.get(hit.kind).push(hit);
    }
    return [...groups.entries()].map(([kind, hits]) => `
      <div class="kb-sec">
        <div class="kb-sec-head"><span>${esc(h().kindLabel(kind))}</span><span>${hits.length}</span></div>
        <div class="kb-sec-card">${hits.map((hit) => {
          const display = h().searchHitDisplay(hit);
          const shortT = h().formatTime(hit.updated_at);
          const fullT = h().formatFullTime(hit.updated_at);
          return `<button type="button" class="kb-entry ${hit.id === selectedID ? "sel" : ""}" data-kb-open="${esc(hit.id)}">
          ${tileHTML({ kind, title: display.title, source: hit.source?.split(" · ")[0] || "", portrait: hit.portrait }, "sm")}
          <span class="kb-entry-body">
            <span class="kb-entry-top">
              <span class="kb-entry-title">${h().highlight(display.title, q)}</span>
              ${shortT ? `<time class="kb-entry-time"${fullT ? ` title="${esc(fullT)}"` : ""}>${esc(shortT)}</time>` : ""}
            </span>
            ${hit.snippet ? `<span class="hit-src">${esc(display.source)}</span><span class="hit-line">${h().highlight(hit.snippet, q)}</span>` : ""}
          </span>
        </button>`; }).join("")}</div>
      </div>`).join("");
  }

  function listTopHTML() {
    const st = h().state;
    const t = h().tt;
    const q = st.query.trim();
    const counts = st.counts;
    const chips = [
      ["all", t("kb.kindAll", "全部"), "", counts ? counts.all : null],
      ...h().KIND_ORDER.map((k) => [k, h().kindLabel(k), h().KIND_META[k]?.icon || "", counts ? (counts[k] ?? 0) : null]),
    ];
    return `<div class="kb-list-top" id="kb-list-top">
      <div class="kb-list-head">
        <h2>${esc(t("kb.navTitle", "知识库"))}</h2>
        <button type="button" class="btn small" id="kb-open-map" title="${esc(t("kb.openMap", "导图"))}">${ico("network")}<span>${esc(t("kb.openMap", "导图"))}</span></button>
        <div class="kb-list-acts">
          <button type="button" class="icon-btn" id="kb-open-rules" title="${esc(t("kb.rulesEntry", "采集规则与设置"))}" aria-label="${esc(t("kb.rulesEntry", "采集规则与设置"))}">${ico("sliders-horizontal")}</button>
          <button type="button" class="icon-btn" id="kb-open-trash" title="${esc(t("kb.trash", "回收站"))}" aria-label="${esc(t("kb.trash", "回收站"))}">${ico("trash-2")}</button>
        </div>
      </div>
      <label class="inbox-search kb-search input-group">
        ${ico("search")}
        <input type="search" id="kb-search-input" value="${esc(st.query)}" placeholder="${esc(t("kb.searchPh", "搜索…"))}" autocomplete="off">
        ${st.query ? `<button type="button" class="search-clr" id="kb-search-clear" aria-label="${esc(t("kb.clear", "清空"))}">${ico("x")}</button>` : ""}
      </label>
      ${q ? `<div class="kb-search-scope"><span>${esc(t("kb.searchScope", "检索范围"))}</span>
        <div class="kb-scope-seg" role="radiogroup" aria-label="${esc(t("kb.searchScope", "检索范围"))}">
          <button type="button" class="${st.scope === "all" ? "on" : ""}" data-kb-scope="all">${esc(t("kb.scopeAll", "全部（含仅自己）"))}</button>
          <button type="button" class="${st.scope === "public" ? "on" : ""}" data-kb-scope="public">${esc(t("kb.scopePublic", "仅公开索引"))}</button>
        </div></div>`
        : `<div class="inbox-filter-rail kb-filter-rail" data-inbox-filters="kb">
          <button type="button" class="inbox-filter-arrow" data-inbox-filter-arrow="-1" aria-label="${esc(t("common.prev", "向左"))}" data-tip="${esc(t("common.prev", "向左"))}" aria-disabled="true">${ico("chevron-left")}</button>
          <div class="inbox-chips" role="tablist" aria-label="${esc(t("kb.kindAll", "全部"))}">
            ${chips.map(([k, label, icon, count]) => `<button type="button" class="inbox-chip${st.kindFilter === k ? " on" : ""}" data-kb-kind="${k}" data-inbox-sub="${k}"${st.kindFilter === k ? ' aria-current="true"' : ""}>${icon ? ico(icon) : ""}<span>${esc(label)}</span>${count !== null && count !== undefined ? `<span class="inbox-nav-n">${count}</span>` : ""}</button>`).join("")}
          </div>
          <button type="button" class="inbox-filter-arrow" data-inbox-filter-arrow="1" aria-label="${esc(t("common.next", "向右"))}" data-tip="${esc(t("common.next", "向右"))}" aria-disabled="true">${ico("chevron-right")}</button>
        </div>`}
    </div>`;
  }

  function mountFilterRail(previous = null) {
    const top = shared.$("#kb-list-top");
    if (!top || !globalThis.duomuInboxFilters?.bind) return;
    filterRail = globalThis.duomuInboxFilters.bind(top, () => shared.narrow?.() ?? false);
    filterRail.mount(previous);
  }

  function renderTop() {
    const old = shared.$("#kb-list-top");
    if (!old || typeof document.createRange !== "function") return;
    const prevRail = filterRail?.capture?.() ?? null;
    const restore = globalThis.duomuViewState?.captureViewState(old, {
      scroll: [".inbox-chips"],
      focusAttrs: ["data-kb-kind", "data-kb-scope", (el) => (el.id === "kb-search-clear" ? "#kb-search-input" : "")],
    });
    const next = document.createRange().createContextualFragment(listTopHTML()).firstElementChild;
    const input = old.querySelector("#kb-search-input");
    if (input !== composingInput && input.value !== h().state.query) input.value = h().state.query;
    const clear = old.querySelector("#kb-search-clear"), nextClear = next.querySelector("#kb-search-clear");
    if (clear && !nextClear) clear.remove();
    if (nextClear && !clear) input.after(nextClear);
    old.lastElementChild.replaceWith(next.lastElementChild);
    filterRail?.mount(prevRail);
    restore?.();
  }

  async function runSearch(seq) {
    const st = h().state;
    if (st.search.seq !== seq) return;
    const q = st.query.trim();
    searchRequest?.abort();
    st.search.loading = Boolean(q);
    patchListBody();
    if (!q) return;
    const request = searchRequest = new AbortController();
    try {
      const data = await h().api.search(q, st.kindFilter, st.scope, request.signal);
      if (st.search.seq !== seq) return;
      st.search.results = (data.results || []).map((hit) => ({ ...hit, portrait: data.portraits?.[hit.id] }));
      st.search.loading = false;
      patchListBody();
    } catch (err) {
      if (request.signal.aborted || st.search.seq !== seq) return;
      st.search.loading = false;
      st.search.results = [];
      shared.toast?.(err.message, "attn");
      patchListBody();
    } finally {
      if (searchRequest === request) searchRequest = null;
    }
  }

  function patchListBody() {
    const host = shared.$("#kb-list-scroll");
    if (!host) return;
    const st = h().state;
    const q = st.query.trim();
    const listKey = `${st.kindFilter}|${st.scope}|${q}`;
    const sameList = host._kbListKey === listKey;
    const foldOpen = sameList && !!host.querySelector?.("details.kb-sec-fold[open]");
    const restore = sameList ? globalThis.duomuViewState?.captureViewState(host, {
      scroll: [host],
      focusAttrs: [(el) => {
        const id = el.closest?.("[data-kb-open]")?.dataset?.kbOpen;
        return id ? `[data-kb-open="${CSS.escape(id)}"]` : "";
      }],
    }) : null;
    host._kbListKey = listKey;
    if (q && st.search.loading) {
      host.innerHTML = `<div class="kb-empty" role="status"><p>${esc(h().tt("common.loading", "加载中…"))}</p></div>`;
    } else if (q) host.innerHTML = renderSearchResults(st.search.results || [], q, st.selectedId);
    else if (!st.entriesLoaded && (!sameList || !st.entries.length)) host.innerHTML = "";
    else if (!st.entries.length) host.innerHTML = emptyHTML("library", h().tt("kb.emptyTitle", "还没有档案"), h().tt("kb.emptyDesc", ""),
      `<button type="button" class="btn small" id="kb-empty-rules">${esc(h().tt("kb.openRules", "查看采集规则"))}</button>`);
    else host.innerHTML = renderGroups(st.entries, st.selectedId);
    if (foldOpen) {
      const fold = host.querySelector?.("details.kb-sec-fold");
      if (fold) fold.open = true;
    }
    restore?.();
  }

  function ensureSelection() {
    const st = h().state;
    // An explicit cross-surface choice (knowledge map jump) is authoritative
    // even when the id is outside the loaded window or current kind filter;
    // the detail endpoint can always load it by id.
    if (st.explicitSelect) {
      st.selectedId = st.explicitSelect;
      return st.selectedId;
    }
    const pool = st.entries || [];
    if (!pool.some((e) => e.object_id === st.selectedId)) st.selectedId = pool[0]?.object_id || "";
    return st.selectedId;
  }

  async function renderKBLibrary(isCurrent = h().beginRender()) {
    const st = h().state;
    const t = h().tt;
    const body = shared.$("#auto-body");
    body.classList.add("kb-full");
    const keepDrill = !!st.explicitSelect;
    if (!keepDrill) st.mobileDetail = false;
    if (!st.entriesLoaded) {
      try {
        await refreshEntries({ isCurrent });
      } catch (err) {
        if (!isCurrent()) return;
        body.innerHTML = `<div class="kb-empty"><div class="kb-empty-ico">${ico("circle-alert")}</div><h3>${esc(h().tt("kb.loadFailedTitle", "加载失败"))}</h3><p>${esc(err.message)}</p>
          <button type="button" class="btn small primary" data-kb-reload>${esc(h().tt("kb.retry", "重试"))}</button></div>`;
        body.querySelector("[data-kb-reload]")?.addEventListener("click", () => void shared.openKB());
        return;
      }
    }
    if (!isCurrent()) return;
    const selectedID = ensureSelection();
    body.innerHTML = `<div class="kb-shell" id="kb-shell">
      <section class="kb-list-col" aria-label="${esc(t("kb.navTitle", "知识库"))}">
        ${listTopHTML()}
        <div class="kb-list-scroll" id="kb-list-scroll"></div>
      </section>
      <section class="kb-detail-col" aria-label="${esc(t("kb.detailEmpty", "档案详情"))}" id="kb-detail-col"></section>
    </div>`;
    shared.$("#kb-shell")?.classList.toggle("mobile-detail", keepDrill);
    mountFilterRail();
    if (st.query.trim() && st.search.results === null && !st.search.loading) {
      cancelSearch();
      void runSearch(st.search.seq);
    } else patchListBody();
    st.explicitSelect = "";
    void (0, shared.renderKBDetail)(selectedID, st.query.trim());
    bindDelegated();
  }

  function goSettings() {
    // Push a dedicated history entry tagged with this source so the sub-page
    // back button returns to the library; works even while the engine is off.
    shared.openKBSettings();
  }

  function cancelSearch() {
    h().state.search.seq++;
    clearTimeout(searchTimer);
    searchTimer = null;
    searchRequest?.abort();
  }

  function updateQuery(input, resume = false) {
    const st = h().state;
    if (st.query === input.value && !resume) return;
    const previous = st.query;
    st.query = input.value;
    if (!!previous !== !!st.query || !!previous.trim() !== !!st.query.trim()) renderTop();
    cancelSearch();
    const seq = st.search.seq;
    searchTimer = setTimeout(() => {
      searchTimer = null;
      void runSearch(seq);
    }, 300);
  }

  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    const searchInput = (ev) => shared.$("#kb-shell") && ev.target.closest?.("#kb-search-input");
    document.addEventListener("compositionstart", (ev) => {
      const input = searchInput(ev);
      if (!input) return;
      composingInput = input;
      pausedSearch = searchTimer != null || !!searchRequest;
      cancelSearch();
    });
    document.addEventListener("compositionend", (ev) => {
      const input = searchInput(ev);
      if (!input) return;
      composingInput = null;
      updateQuery(input, pausedSearch);
      pausedSearch = false;
    });
    document.addEventListener("input", (ev) => {
      const input = searchInput(ev);
      if (input && !ev.isComposing && input !== composingInput) updateQuery(input);
    });
    document.addEventListener("click", (ev) => {
      if (!shared.$("#kb-shell") && !shared.$("#auto-body.kb-full")) return;
      const b = ev.target.closest("button");
      if (!b) return;
      const st = h().state;
      if (b.id === "kb-search-clear") {
        cancelSearch();
        st.query = "";
        st.search = { seq: st.search.seq, results: null, loading: false };
        renderTop(); patchListBody();
      } else if (b.dataset.kbScope) {
        st.scope = b.dataset.kbScope;
        st.search.seq++;
        renderTop();
        void runSearch(st.search.seq);
      } else if (b.dataset.kbKind) {
        st.kindFilter = b.dataset.kbKind;
        st.entriesLoaded = false;
        st.entriesLoadingMore = false;
        st.explicitSelect = "";
        renderTop();
        const expectedSeq = (st.entriesSeq || 0) + 1;
        refreshEntries().then((rows) => {
          if (!rows || st.entriesSeq !== expectedSeq) return;
          patchListBody();
          return ensureSelection();
        }).then((id) => {
          if (id === undefined || st.entriesSeq !== expectedSeq) return;
          return (0, shared.renderKBDetail)(id, "");
        }).catch((err) => {
          if (st.entriesSeq === expectedSeq) shared.toast?.(err.message, "attn");
        });
      } else if (b.id === "kb-open-map") {
        st.map.selected = "root";
        void shared.kbNavigate?.("#/auto/kb/map");
      } else if (b.id === "kb-open-trash") {
        void (0, shared.openKBTrash)();
      } else if (b.id === "kb-open-rules" || b.id === "kb-empty-rules") {
        goSettings();
      } else if (b.dataset.kbOpen) {
        st.selectedId = b.dataset.kbOpen;
        st.mobileDetail = true;
        shared.$("#kb-shell")?.classList.add("mobile-detail");
        patchListBody();
        void (0, shared.renderKBDetail)(st.selectedId, st.query.trim());
      } else if (b.dataset.kbLoadMore !== undefined) {
        if (st.entriesLoadingMore || !st.entriesHasMore) return;
        st.entriesLoadingMore = true;
        patchListBody();
        const seqBefore = st.entriesSeq || 0;
        refreshEntries({ append: true, preserveSelection: true })
          .catch((err) => {
            if (st.entriesSeq === seqBefore + 1) shared.toast?.(err.message, "attn");
          })
          .finally(() => {
            if (st.entriesSeq === seqBefore + 1) {
              st.entriesLoadingMore = false;
              patchListBody();
            }
          });
      }
    });
  }
});
