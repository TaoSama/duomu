collieApp.register(function* (shared) {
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
  let searchTimer = null;
  let delegated = false;

  function tileHTML(e, sizeCls = "") {
    const meta = h().KIND_META[e.kind] || h().KIND_META.doc;
    const ch = e.kind === "person" || e.kind === "chat" ? Array.from((e.title || "").trim())[0] || "" : "";
    return `<span class="kb-tile ${sizeCls}" aria-hidden="true">${ch ? esc(ch) : ico(meta.icon)}</span>`;
  }

  function entryBadges(e, showKind) {
    const t = h().tt;
    const parts = [];
    if (showKind) parts.push(`<span class="kb-badge">${esc(h().kindLabel(e.kind))}</span>`);
    if (e.pinned) parts.push(`<span class="kb-badge">${esc(t("kb.pinnedFlag", "重点"))}</span>`);
    if (e.private || h().isRawKind(e.kind)) parts.push(`<span class="kb-badge">${esc(t("kb.privateOnly", "仅自己"))}</span>`);
    if (e.status === "fading") parts.push(`<span class="kb-badge">${esc(t("kb.staleFlag", "久未用"))}</span>`);
    return parts.join("");
  }

  function emptyHTML(icon, title, desc, action = "") {
    return `<div class="kb-empty"><div class="kb-empty-ico">${ico(icon)}</div><h3>${esc(title)}</h3><p>${esc(desc)}</p>${action}</div>`;
  }

  // Background mutations (visibility/restore) must keep the open archive
  // selected even when it sits outside the current kind filter or entry
  // window; only an explicit filter switch or a delete lets the selection move.
  async function refreshEntries({ preserveSelection = false, isCurrent } = {}) {
    const st = h().state;
    const data = await h().api.entries(st.kindFilter);
    if (isCurrent && !isCurrent()) return st.entries;
    st.entries = data.entries || [];
    st.entriesLoaded = true;
    if (!preserveSelection && !st.entries.some((e) => e.object_id === st.selectedId)) {
      st.selectedId = st.entries[0]?.object_id || "";
    }
    return st.entries;
  }

  // Single post-mutation list refresh: re-run an active search so a trashed or
  // hidden id leaves the result rows, otherwise redraw the grouped list.
  async function refreshListAfterMutation() {
    const st = h().state;
    if (st.query.trim()) {
      st.search.seq++;
      await runSearch(st.search.seq);
    } else {
      patchListBody();
    }
  }

  function renderEntryRow(e, selected) {
    return `<button type="button" class="kb-entry ${selected ? "sel" : ""}" data-kb-open="${esc(e.object_id)}">
      ${tileHTML(e)}
      <span class="kb-entry-body">
        <span class="kb-entry-top">
          <span class="kb-entry-title">${esc(h().entryDisplayTitle(e))}</span>
          <span class="kb-entry-time">${esc(h().kbAgo(e.updated_at))}</span>
        </span>
        <span class="kb-entry-meta">${entryBadges(e, h().state.kindFilter === "all")}</span>
      </span>
    </button>`;
  }

  function renderGroups(entries, selectedID) {
    const t = h().tt;
    const { pinned, active, fading } = h().groupEntries(entries);
    const sections = [];
    if (pinned.length) {
      sections.push(`<div class="kb-sec"><div class="kb-sec-head"><span>${esc(t("kb.groupPinned", "重点"))}</span><span>${pinned.length}</span></div>
        <div class="kb-sec-card">${pinned.map((e) => renderEntryRow(e, e.object_id === selectedID)).join("")}</div></div>`);
    }
    if (active.length) {
      sections.push(`<div class="kb-sec"><div class="kb-sec-head"><span>${esc(pinned.length ? t("kb.groupOther", "其他活跃") : t("kb.groupActive", "全部"))}</span><span>${active.length}</span></div>
        <div class="kb-sec-card">${active.map((e) => renderEntryRow(e, e.object_id === selectedID)).join("")}</div></div>`);
    }
    if (fading.length) {
      sections.push(`<div class="kb-sec"><div class="kb-sec-card">
        <details class="kb-sec-fold"><summary><span>${esc(t("kb.groupStale", "久未用"))}</span><span class="muted">${fading.length}</span>${ico("chevron-right", "chev")}</summary>
        <div>${fading.map((e) => renderEntryRow(e, e.object_id === selectedID)).join("")}</div></details></div>
        <p class="kb-sec-foot">${esc(t("kb.groupStaleFoot", "超过 60 天未被引用的条目自动收纳于此。"))}</p></div>`);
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
          return `<button type="button" class="kb-entry ${hit.id === selectedID ? "sel" : ""}" data-kb-open="${esc(hit.id)}">
          ${tileHTML({ kind, title: display.title }, "sm")}
          <span class="kb-entry-body">
            <span class="kb-entry-top">
              <span class="kb-entry-title">${h().highlight(display.title, q)}</span>
              <span class="kb-entry-time">${esc(t("kb.hitCount", "{n} 处", { n: 1 }))}</span>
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
    const chips = [["all", t("kb.kindAll", "全部")], ...h().KIND_ORDER.map((k) => [k, h().kindLabel(k)])];
    return `<div class="kb-list-top" id="kb-list-top">
      <div class="kb-list-head">
        <h2>${esc(t("kb.navTitle", "知识库"))}</h2>
        <div class="kb-list-acts">
          <button type="button" class="btn small" id="kb-open-map" title="${esc(t("kb.openMap", "导图"))}">${ico("network")}<span>${esc(t("kb.openMap", "导图"))}</span></button>
          <button type="button" class="icon-btn" id="kb-open-rules" title="${esc(t("kb.rulesEntry", "采集规则与设置"))}" aria-label="${esc(t("kb.rulesEntry", "采集规则与设置"))}">${ico("sliders-horizontal")}</button>
          <button type="button" class="icon-btn" id="kb-open-trash" title="${esc(t("kb.trash", "回收站"))}" aria-label="${esc(t("kb.trash", "回收站"))}">${ico("trash-2")}</button>
        </div>
      </div>
      <label class="inbox-search kb-search">
        ${ico("search")}
        <input type="search" id="kb-search-input" value="${esc(st.query)}" placeholder="${esc(t("kb.searchPh", "搜索…"))}" autocomplete="off">
        ${st.query ? `<button type="button" class="search-clr" id="kb-search-clear" aria-label="${esc(t("kb.clear", "清空"))}">${ico("x")}</button>` : ""}
      </label>
      ${q ? `<div class="kb-search-scope"><span>${esc(t("kb.searchScope", "检索范围"))}</span>
        <div class="kb-scope-seg" role="radiogroup" aria-label="${esc(t("kb.searchScope", "检索范围"))}">
          <button type="button" class="${st.scope === "all" ? "on" : ""}" data-kb-scope="all">${esc(t("kb.scopeAll", "全部（含仅自己）"))}</button>
          <button type="button" class="${st.scope === "public" ? "on" : ""}" data-kb-scope="public">${esc(t("kb.scopePublic", "仅公开索引"))}</button>
        </div></div>`
        : `<div class="kb-filter-row"><nav class="kb-chips" aria-label="${esc(t("kb.kindAll", "全部"))}">
          ${chips.map(([k, label]) => `<button type="button" class="kb-chip ${st.kindFilter === k ? "on" : ""}" data-kb-kind="${k}">${esc(label)}</button>`).join("")}
        </nav></div>`}
    </div>`;
  }

  function renderTop() {
    const old = shared.$("#kb-list-top");
    if (!old) return;
    const chipsScroll = old.querySelector?.(".kb-chips")?.scrollLeft || 0;
    const active = document.activeElement;
    let focusSel = "";
    if (active && old.contains?.(active)) {
      if (active.dataset?.kbKind) focusSel = `[data-kb-kind="${CSS.escape(active.dataset.kbKind)}"]`;
      else if (active.dataset?.kbScope) focusSel = `[data-kb-scope="${CSS.escape(active.dataset.kbScope)}"]`;
      else if (active.id === "kb-search-clear") focusSel = "#kb-search-input";
    }
    const frag = document.createRange().createContextualFragment(listTopHTML());
    old.replaceWith(frag);
    const next = shared.$("#kb-list-top");
    const nextChips = next?.querySelector?.(".kb-chips");
    if (nextChips && chipsScroll) nextChips.scrollLeft = chipsScroll;
    if (focusSel) next?.querySelector?.(focusSel)?.focus?.({ preventScroll: true });
  }

  async function runSearch(seq) {
    const st = h().state;
    if (st.search.seq !== seq) return;
    const q = st.query.trim();
    st.search.loading = Boolean(q);
    patchListBody();
    if (!q) return;
    try {
      const data = await h().api.search(q, st.kindFilter, st.scope);
      if (st.search.seq !== seq) return;
      st.search.results = data.results || [];
      st.search.loading = false;
      patchListBody();
    } catch (err) {
      if (st.search.seq !== seq) return;
      st.search.loading = false;
      st.search.results = [];
      shared.toast?.(err.message, "attn");
      patchListBody();
    }
  }

  function patchListBody() {
    const host = shared.$("#kb-list-scroll");
    if (!host) return;
    const st = h().state;
    const q = st.query.trim();
    const listKey = `${st.kindFilter}|${st.scope}|${q}`;
    const sameList = host._kbListKey === listKey;
    const prevScroll = sameList ? host.scrollTop : 0;
    const foldOpen = sameList && !!host.querySelector?.("details.kb-sec-fold[open]");
    const active = document.activeElement;
    const focusedOpen = sameList && active && host.contains?.(active) ? (active.closest?.("[data-kb-open]")?.dataset?.kbOpen || "") : "";
    host._kbListKey = listKey;
    if (q && st.search.loading) {
      host.innerHTML = `<div class="kb-empty" role="status"><p>${esc(h().tt("common.loading", "加载中…"))}</p></div>`;
    } else if (q) host.innerHTML = renderSearchResults(st.search.results || [], q, st.selectedId);
    else if (!st.entriesLoaded) host.innerHTML = "";
    else if (!st.entries.length) host.innerHTML = emptyHTML("library", h().tt("kb.emptyTitle", "还没有档案"), h().tt("kb.emptyDesc", ""),
      `<button type="button" class="btn small" id="kb-empty-rules">${esc(h().tt("kb.openRules", "查看采集规则"))}</button>`);
    else host.innerHTML = renderGroups(st.entries, st.selectedId);
    if (foldOpen) {
      const fold = host.querySelector?.("details.kb-sec-fold");
      if (fold) fold.open = true;
    }
    if (prevScroll) host.scrollTop = prevScroll;
    if (focusedOpen) host.querySelector?.(`[data-kb-open="${CSS.escape(focusedOpen)}"]`)?.focus?.({ preventScroll: true });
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
    if (st.query.trim() && st.search.results === null && !st.search.loading) {
      clearTimeout(searchTimer);
      void runSearch(++st.search.seq);
    } else patchListBody();
    st.explicitSelect = "";
    void (0, shared.renderKBDetail)(selectedID, st.query.trim());
    bindDelegated();
  }

  function goSettings() {
    // Push a dedicated history entry tagged with this source so the sub-page
    // back button returns to the library; works even while the engine is off.
    shared.openKBSettings?.("library");
  }

  // Delegated once: rows and the filter bar are re-created on every keystroke.
  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    document.addEventListener("input", (ev) => {
      const input = ev.target.closest?.("#kb-search-input");
      if (!input || !shared.$("#kb-shell")) return;
      const st = h().state;
      const wasSearching = st.query.trim() !== "";
      st.query = input.value;
      const isSearching = st.query.trim() !== "";
      if (wasSearching !== isSearching) renderTop();
      st.search.seq++;
      const seq = st.search.seq;
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => void runSearch(seq), 300);
      const next = shared.$("#kb-search-input");
      if (next && next !== input) { next.focus(); next.setSelectionRange(next.value.length, next.value.length); }
    });
    document.addEventListener("click", (ev) => {
      if (!shared.$("#kb-shell") && !shared.$("#auto-body.kb-full")) return;
      const b = ev.target.closest("button");
      if (!b) return;
      const st = h().state;
      if (b.id === "kb-search-clear") {
        st.query = "";
        st.search = { seq: st.search.seq + 1, results: null, loading: false };
        renderTop(); patchListBody();
      } else if (b.dataset.kbScope) {
        st.scope = b.dataset.kbScope;
        st.search.seq++;
        renderTop();
        void runSearch(st.search.seq);
      } else if (b.dataset.kbKind) {
        st.kindFilter = b.dataset.kbKind;
        st.entriesLoaded = false;
        st.explicitSelect = "";
        renderTop();
        refreshEntries().then(() => { patchListBody(); return ensureSelection(); }).then((id) => (0, shared.renderKBDetail)(id, "")).catch((err) => shared.toast?.(err.message, "attn"));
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
      }
    });
  }
});
