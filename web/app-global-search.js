duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get hideSearchPanel() { return closeGlobalSearch; },
    get closeGlobalSearch() { return closeGlobalSearch; },
    get captureGlobalSearch() { return captureGlobalSearch; },
    get restoreGlobalSearch() { return restoreGlobalSearch; },
    get suspendSuperSearch() { return suspendSuperSearch; },
    get restoreSuperSearch() { return restoreGlobalSearch; },
    get refreshSuperSearch() { return refreshSuperSearch; },
    get backSearchPreview() { return backSearchPreview; },
    get stepSearchHit() { return stepSearchHit; },
    get jumpSearchHit() { return jumpSearchHit; },
    get searchGroupLabelHTML() { return searchGroupLabelHTML; },
  };

  const $ = (s, el) => (0, shared.$)(s, el);
  const $$ = (s, el) => (0, shared.$$)(s, el);
  const esc = (s) => (0, shared.esc)(s);
  const ico = (name) => (0, shared.ico)(name);
  const t = (key, vars) => globalThis.DuomuI18n.t(key, vars);
  const model = globalThis.duomuTranscriptSearchModel;
  let dialog;
  if (!model || !globalThis.DuomuI18n) return;
  const isMac = /Mac|iPhone|iPad/.test(navigator.platform || "");
  const slowSearchMs = 350, previewDelayMs = 80, sessionPageSize = 40;
  // Session search asks every computer, so it waits for a longer pause in typing.
  const debounceMs = () => onAgentScope() ? 180 : 120;
  const sideInput = $("#side-search-input");
  const sideBtn = $("#side-search-fulltext");
  const mainBtn = $("#super-search-btn");
  dialog = document.createElement("dialog");
  Object.assign(dialog, { id: "super-search", className: "sheet global-search" });
  dialog.dataset.pickLocal = "";
  const label = (key) => esc(t(key));
  const scopeKeys = {
    main: "tsearch.scopeMainChat", all: "tsearch.scopeAgentSessions",
    bookmarks: "search.bookmarks", current: "tsearch.scopeCurrent",
  };
  const shortKeys = { "tsearch.scopeMainChat": "tsearch.scopeMainChatShort", "tsearch.scopeAgentSessions": "tsearch.scopeAgentSessionsShort" };
  const roleKeys = { "": "tsearch.roleAll", user: "tsearch.roleUser", assistant: "tsearch.roleAssistant", tool: "tsearch.roleTool" };
  const scopeHTML = Object.entries(scopeKeys).map(([value, key]) =>
    `<button type="button" data-search-scope="${value}" aria-pressed="false"><span class="narrow-hide" data-i18n="${key}">${label(key)}</span><span class="narrow-only" data-i18n="${shortKeys[key] || key}">${label(shortKeys[key] || key)}</span></button>`).join("");
  const roleHTML = Object.entries(roleKeys).map(([value, key]) =>
    `<button type="button" class="ts-chip" data-search-role="${value}" data-i18n="${key}" aria-pressed="false">${label(key)}</button>`).join("");
  const option = (value, key) => `<option value="${value}" data-i18n="${key}">${label(key)}</option>`;
  dialog.innerHTML = `
    <header class="search-head">
      <div class="search-bar">
        <div class="search-field input-group">
          <label for="super-search-input" class="ss-ico">${ico("search")}<span class="visually-hidden" data-i18n="search.dialog">${label("search.dialog")}</span></label>
          <input id="super-search-input" type="search" role="combobox" aria-autocomplete="list" aria-expanded="true"
                 aria-controls="super-search-list" autocomplete="off" autocorrect="off" autocapitalize="none" spellcheck="false" enterkeyhint="search" autofocus>
          <span class="ts-meta" id="super-search-meta" aria-live="polite"></span>
          <button class="ts-clear" type="button" id="super-search-clear" data-i18n-tip="common.clearInput" data-i18n-aria="common.clearInput" data-tip="${label("common.clearInput")}" aria-label="${label("common.clearInput")}" hidden>${ico("x")}</button>
        </div>
        <button class="ts-case-btn" type="button" data-search-case data-i18n-tip="tsearch.caseSensitive" data-i18n-aria="tsearch.caseSensitive" data-tip="${label("tsearch.caseSensitive")}" aria-pressed="false">Aa</button>
        <button class="icon-btn ts-close" type="button" id="super-search-close" data-i18n-tip="common.close" data-i18n-aria="common.close" data-tip="${label("common.close")}" aria-label="${label("common.close")}">${ico("x")}</button>
      </div>
      <div class="search-scope-row">
        <div class="seg search-scopes" role="group" data-i18n-aria="search.scope">${scopeHTML}</div>
        <div class="search-strict-wrap">
          <button type="button" class="search-strict-btn" data-search-strict aria-pressed="false" >${ico("lock")}<span class="narrow-hide" data-search-strict-label></span><span class="narrow-only" data-search-strict-short></span></button>
        </div>
      </div>
      <div class="ts-filters search-filters" hidden>
        <div class="ts-role-chips" role="group" data-i18n-aria="search.role">${roleHTML}</div>
        <div class="ts-cross-filters">
          <select class="ts-select" data-search-filter="engine" data-i18n-aria="search.engine" aria-label="${label("search.engine")}">
            ${option("", "tsearch.engineAll")}<option value="claude">Claude Code</option><option value="codex">Codex</option><option value="agy">Antigravity</option>
          </select>
          <select class="ts-select" data-search-filter="since" data-i18n-aria="search.date" aria-label="${label("search.date")}">
            ${option("all", "tsearch.sinceAll")}${option("today", "tsearch.sinceToday")}${option("7d", "tsearch.since7d")}${option("30d", "tsearch.since30d")}
          </select>
          <select class="ts-select" data-search-filter="session" data-i18n-aria="tsearch.scopeAll" aria-label="${label("tsearch.scopeAll")}">
            ${option("", "tsearch.sessionAllEmpty")}
          </select>
        </div>
      </div>
    </header>
    <div class="ts-notice" data-search-notice hidden>
      <span data-search-notice-text data-i18n="search.stale">${label("search.stale")}</span>
      <button class="btn small" type="button" data-search-refresh data-i18n="tsearch.refresh">${label("tsearch.refresh")}</button>
    </div>
    <div class="search-split">
      <div class="search-results">
        <div class="search-coverage" hidden></div>
        <div class="search-scroll">
          <div class="ss-list" id="super-search-list" role="listbox" data-i18n-aria="collie.searchResults"></div>
          <div class="search-empty" role="status" hidden></div>
          <button type="button" class="btn small ghost search-more" data-search-more data-i18n="tsearch.loadMore" hidden>${label("tsearch.loadMore")}</button>
        </div>
      </div>
      <section id="search-preview" class="search-preview" data-i18n-aria="tsearch.readerTitle"></section>
    </div>`;
  document.body.append(dialog);

  const input = $("#super-search-input"), list = $("#super-search-list");
  const empty = $(".search-empty", dialog), coverage = $(".search-coverage", dialog);
  const more = $("[data-search-more]", dialog);
  const filters = $(".search-filters", dialog);
  const sessionSelect = $("[data-search-filter=session]", dialog);
  const filtersDefault = () => ({ role: "", engine: "", since: "all", session: "", caseSensitive: false });
  let scope = "main", criteria = filtersDefault(), currentTarget, opener, routeAtOpen;
  let strictProject = "", strictEnabled = false;
  let result = { hits: [] }, active = -1, previewing = false, timer = 0, request, slowTimer = 0;
  let instant = false, previewTimer = 0, listHTML = "", shownKey = "";
  let shownContext = "", prefilled = false; // what the rows on screen belong to, and whether the hub has confirmed them
  let loading = false, stale = false, staleKey = "search.stale", slow = false;
  const lastQuery = { main: "", current: "", all: "", bookmarks: "" };
  const onAgentScope = () => scope === "all" || scope === "current";
  const rows = () => Array.from(list.querySelectorAll('[role="option"]'));
  const query = () => input.value.trim();
  const effectiveTextQuery = (hit) => {
    const raw = query();
    if (!raw || onAgentScope()) return raw;
    const bm = shared.parseBookmarkSearchQuery?.(raw);
    if (scope === "bookmarks" || bm?.onlyBookmark) return bm?.cleanQ || "";
    const parsed = globalThis.duomuSearchTaskQuery?.parse(raw);
    if (!parsed?.status) return raw;
    if (!parsed.textQuery) return "";
    return hit?.href ? parsed.textQuery : raw;
  };
  const searchGroupLabelHTML = (key) => `<div class="group-label" role="presentation">${label(key)}</div>`;
  const narrow = () => (0, shared.narrow)();
  const hasFilters = () => criteria.role || criteria.engine || criteria.since !== "all" || criteria.session || criteria.caseSensitive;
  const setPressed = (button, on) => {
    button.classList.toggle("on", on);
    button.setAttribute("aria-pressed", String(on));
  };

  function syncUI() {
    for (const b of $$("[data-search-scope]", dialog)) {
      b.hidden = scope === "current" ? b.dataset.searchScope !== "current" : b.dataset.searchScope === "current";
      setPressed(b, b.dataset.searchScope === scope);
      b.disabled = scope === "current";
    }
    for (const b of $$("[data-search-role]", dialog)) setPressed(b, b.dataset.searchRole === criteria.role);
    for (const sel of $$("[data-search-filter]", dialog)) {
      sel.value = criteria[sel.dataset.searchFilter];
      (0, shared.enhance)(sel);
      (0, shared.syncPick)(sel);
    }
    const placeholders = { current: "tsearch.placeholderCurrent", all: "tsearch.placeholderAll", bookmarks: "search.bookmarksPlaceholder", main: "search.mainPlaceholder" };
    input.placeholder = t(placeholders[scope]);
    filters.hidden = !onAgentScope();
    $(".ts-cross-filters", dialog).hidden = scope !== "all";
    const caseButton = $("[data-search-case]", dialog);
    caseButton.hidden = !onAgentScope();
    setPressed(caseButton, criteria.caseSensitive);
    const strictBtn = $("[data-search-strict]", dialog);
    if (strictBtn) {
      const disabled = onAgentScope() || !strictProject;
      const activeStrict = !disabled && strictEnabled;
      strictBtn.disabled = disabled;
      strictBtn.setAttribute("aria-disabled", String(disabled));
      setPressed(strictBtn, activeStrict);
      const state = !strictProject ? t("search.strictNone") : activeStrict ? t("search.strictOnly", { project: strictProject }) : t("search.strictAll");
      const name = t("search.strictState", { state });
      $("[data-search-strict-label]", strictBtn).textContent = state;
      $("[data-search-strict-short]", strictBtn).textContent = !strictProject ? t("search.strictNoneShort") : activeStrict ? strictProject : t("search.strictAllShort");
      strictBtn.title = onAgentScope() ? t("search.strictAgentBoundary") : name;
      strictBtn.setAttribute("aria-label", name);
    }
    $("#super-search-clear").hidden = !input.value;
    const notice = $("[data-search-notice]", dialog);
    notice.hidden = !stale;
    const noticeText = notice?.querySelector?.("[data-search-notice-text]");
    if (noticeText) {
      noticeText.dataset.i18n = staleKey;
      noticeText.textContent = t(staleKey);
    }
    const sideOpen = dialog.open && scope === "all";
    const sideLabel = t(sideOpen ? "tsearch.sideFulltextClose" : "tsearch.sideFulltext");
    sideBtn.setAttribute("aria-expanded", String(sideOpen));
    sideBtn.setAttribute("aria-pressed", String(sideOpen));
    sideBtn.setAttribute("aria-label", sideLabel);
    $("#side-search-fulltext-tip strong").textContent = sideLabel;
    mainBtn.setAttribute("aria-expanded", String(dialog.open && scope === "main"));
    for (const button of $$("[data-current-search]")) {
      button.setAttribute("aria-expanded", String(dialog.open && scope === "current" && button === opener));
    }
  }
  function syncSessions(sessions) {
    if (!sessions) return;
    const options = [new Option(t("tsearch.sessionAllEmpty"), "")];
    for (const session of sessions) {
      const engine = model.engineDisplayName(session.kind);
      options.push(new Option(`${session.title || engine} · ${engine}`, session.session_key));
    }
    if (criteria.session && !sessions.some((s) => s.session_key === criteria.session)) {
      const selected = sessionSelect.selectedOptions[0];
      options.push(new Option(selected?.textContent || t("tsearch.scopeCurrent"), criteria.session));
    }
    sessionSelect.replaceChildren(...options);
    sessionSelect.value = criteria.session;
    (0, shared.syncPick)(sessionSelect);
  }
  function renderSessionHits() {
    if (!result.hits.length) return "";
    const heading = !query() && !hasFilters() ? searchGroupLabelHTML("search.groupRecent") : "";
    return heading + result.hits.map((h, i) => {
      const title = h.title || currentTarget?.title || model.engineDisplayName(h.kind);
      const when = shared.searchTurnTime(h.at);
      const role = shared.searchRoleLabel(h.role, h.tool_name);
      return `<button type="button" class="ts-hit" id="ss-opt-${i}" role="option" aria-selected="false">
        <span class="ts-hit-top"><span class="ts-hit-lead">
          <span class="ts-hit-role${h.tool_error ? " is-err" : ""}">${esc(role)}</span>
          <span class="ts-hit-title">${esc(title)}</span></span>
          <span class="ts-hit-meta">${esc(when)}</span></span>
        <span class="ts-hit-snip">${model.highlightTermsHTML(h.snippet || "", query(), criteria.caseSensitive, esc)}</span>
      </button>`;
    }).join("");
  }
  function renderResults() {
    const rowWithFocus = document.activeElement?.closest('[role="option"]');
    const restoreRow = rowWithFocus && list.contains(rowWithFocus);
    const hadMoreFocus = document.activeElement === more;
    const isBrowse = !query() && !hasFilters();
    const hasTextQuery = !!effectiveTextQuery();
    const html = onAgentScope() ? renderSessionHits() : shared.renderMainSearchHits(result.hits, query());
    if (html !== listHTML) list.innerHTML = listHTML = html;
    const canContinue = !!(result.hasMore || (result.retryable && result.cursor));
    more.hidden = !canContinue;
    const moreKey = result.hasMore
      ? (!hasTextQuery ? "search.loadMoreRecent" : "tsearch.loadMore")
      : "tsearch.retryIncomplete";
    more.dataset.i18n = moreKey;
    more.textContent = t(moreKey);
    more.setAttribute("aria-disabled", String(loading));
    const baseCoverage = result.coverage
      ? model.formatCoverageSummary(result.coverage, result.total, shared.tx, { omitTotal: true, totalCapped: result.totalCapped })
      : "";
    const agentBoundary = onAgentScope() ? t("search.strictAgentBoundary") : "";
    coverage.textContent = [baseCoverage, agentBoundary].filter(Boolean).join(" · ");
    coverage.hidden = !coverage.textContent;
    const incompleteNodes = !!(result.coverage?.timed_out_machines || result.coverage?.failed_machines);
    const uncertainCount = !!result.coverage?.count_uncertain;
    const total = uncertainCount
      ? `~${result.total}`
      : (result.totalCapped || incompleteNodes)
        ? `${result.total}+`
        : result.total;
    $("#super-search-meta").textContent = !hasTextQuery || result.total == null || result.error ? "" : canContinue
      ? t("tsearch.countMore", { shown: result.hits.length, total })
      : t("tsearch.count", { n: total });
    const emptyKey = isBrowse
      ? (scope === "bookmarks" ? "search.noBookmarks"
        : scope === "all" ? "search.emptyRecentSessions"
        : scope === "current" ? "search.emptyRecentCurrent"
        : "search.emptyRecentMain")
      : "search.noResults";
    const message = loading ? (onAgentScope() ? "tsearch.loading" : "search.loading")
      : result.error || (!stale && !result.hits.length ? (result.retryable ? "tsearch.partialEmpty" : emptyKey) : "");
    const isBlank = !loading && !result.error && !!message;
    empty.hidden = !message;
    empty.classList.toggle("is-blank", isBlank);
    const blankIcon = isBlank && isBrowse && scope === "bookmarks" ? ico("bookmark") : "";
    empty.innerHTML = message ? `${blankIcon}<span>${label(message)}</span>
      ${slow && loading ? `<button type="button" class="btn small ghost" data-search-cancel>${label("tsearch.cancelSearch")}</button>` : ""}
      ${result.error && !loading ? `<button type="button" class="btn small" data-search-refresh>${label("tsearch.refresh")}</button>` : ""}
      ${!loading && !result.error && hasFilters() ? `<button type="button" class="btn small" data-search-reset>${label("tsearch.clearFilters")}</button>` : ""}` : "";
    syncActive();
    if (restoreRow || (hadMoreFocus && more.hidden)) (rows()[active] || input).focus({ preventScroll: true });
  }
  function hitTarget(hit) {
    if (scope === "current") return currentTarget;
    return {
      sourceType: hit.source_type || (hit.pane_id ? "pane" : hit.ext_id ? "external" : "history"),
      paneId: hit.pane_id, extId: hit.ext_id, historyId: hit.history_id, kind: hit.kind,
      session: hit.session, cwd: hit.cwd, machine: hit.machine, title: hit.title,
      sessionRef: model.normalizeSessionRef(hit.session_ref), generation: hit.generation,
    };
  }
  function syncActive({ focus = false, scroll = false } = {}) {
    const buttons = rows();
    buttons.forEach((button, i) => {
      button.classList.toggle("active", i === active);
      button.setAttribute("aria-selected", String(i === active));
      button.tabIndex = i === active ? 0 : -1;
    });
    const button = buttons[active];
    if (button) input.setAttribute("aria-activedescendant", button.id);
    else input.removeAttribute("aria-activedescendant");
    if (focus) button?.focus({ preventScroll: true });
    if (scroll) button?.scrollIntoView({ block: "nearest" });

    clearTimeout(previewTimer);
    // While typing, the list comes first and the preview follows once it is on screen.
    if (instant && !previewing) previewTimer = setTimeout(syncPreview, previewDelayMs);
    else syncPreview();
  }
  function syncPreview() {
    if (!shared.openContextHit) return;
    if (narrow() && !previewing) { shared.closeTranscriptReader(); return; }
    const hit = result.hits[active];
    const target = hit && (onAgentScope() ? hitTarget(hit) : shared.mainSearchPreviewTarget(hit));
    shared.openContextHit(hit, target, {
      query: effectiveTextQuery(hit),
      caseSensitive: criteria.caseSensitive, hits: result.hits, hitIdx: active,
      load: hit && !onAgentScope() ? (before, after, signal) => shared.loadMainSearchPreview(hit, before, after, signal) : null,
      controller: { refreshSearch: refresh, markStaleGeneration: () => { stale = true; staleKey = "search.stale"; syncUI(); } },
    });
  }
  function cancelSearch() {
    clearTimeout(timer);
    clearTimeout(slowTimer);
    clearTimeout(previewTimer);
    timer = 0;
    slow = loading = instant = false;
    request?.abort();
    request = null;
  }

  const projectScope = () => ({ project: strictProject, strict: !!(strictEnabled && strictProject) });
  // Everything besides the text that decides which rows may show.
  const searchContext = () => JSON.stringify([shared.signOutVersion, scope, onAgentScope() ? criteria : projectScope(),
    scope === "current" ? [currentTarget?.paneId, currentTarget?.extId, currentTarget?.historyId, currentTarget?.machine] : 0]);
  const searchKey = () => searchContext() + query();

  // Rows that are right for this query already: messages, tasks and bookmarks in
  // the page; for sessions, a remembered answer or, in the same scope and filters,
  // the rows on screen whose text still matches what was typed.
  function showNow() {
    const key = searchKey(), context = searchContext(), activeKey = key === shownKey ? result.hits[active]?.key : "";
    const sameContext = context === shownContext;
    result = !onAgentScope() ? shared.searchMainChatNow(query(), scope, projectScope())
      : shared.recallSearch(key) || { hits: sameContext ? shared.narrowSearchHits(result.hits, query(), criteria.caseSensitive) : [] };
    const { hits } = result;
    shownKey = key;
    shownContext = context;
    active = hits.length ? Math.max(0, hits.findIndex((hit) => hit.key === activeKey)) : -1;
    stale = false;
    staleKey = "search.stale";
    instant = prefilled = true;
    loading = result.total == null; // bookmarks are all in the page
    renderResults();
  }
  // No answer came: rows the hub never confirmed must not pass for one.
  function dropPrefilled() {
    if (!prefilled) return;
    prefilled = false;
    result = { hits: [] };
    active = -1;
  }

  async function search({ append = false, refreshGen = false, shown = false } = {}) {
    cancelSearch();
    if (!dialog.open) return;
    const q = query(), key = searchKey();
    const ctrl = request = new AbortController();
    slowTimer = setTimeout(() => { slow = true; renderResults(); }, slowSearchMs);
    if (append) { loading = true; renderResults(); }
    else if (shown) loading = instant = true;
    else showNow();
    try {
      const data = onAgentScope()
        ? await shared.searchSessionHits(scope, currentTarget, q, criteria, append ? result : null, refreshGen, ctrl.signal, sessionPageSize)
        : await shared.searchMainChat(q, scope, ctrl.signal, append ? result.cursor : "", projectScope());
      if (ctrl.signal.aborted) return;
      if (data.generation && currentTarget) currentTarget.generation = data.generation;
      syncSessions(data.sessions);
      const previous = append ? result.hits : [];
      const keys = new Set(previous.map((hit) => hit.key));
      const mergedHits = [...previous, ...data.hits.filter((hit) => !keys.has(hit.key))];
      const total = data.total == null ? null : Math.max(Number(data.total || 0), mergedHits.length);
      const activeKey = result.hits[active]?.key;
      result = { ...data, total, error: data.error ? "search.failed" : "", hits: mergedHits };
      prefilled = false;
      active = mergedHits.length ? Math.max(0, append ? active : mergedHits.findIndex((hit) => hit.key === activeKey)) : -1;
      if (onAgentScope() && !append && !data.error && !data.retryable) shared.rememberSearch(key, { hits: mergedHits });
    } catch (error) {
      if (ctrl.signal.aborted) return;
      dropPrefilled();
      stale = error.status === 409;
      if (stale) {
        staleKey = error.code === "search_cursor_expired" ? "search.cursorExpired" : "search.stale";
        if (currentTarget) currentTarget.generation = "";
        result = { ...result, hasMore: false, retryable: false, cursor: "" };
      } else {
        result.error = error.status === 429 ? "tsearch.rateLimited" : error.status === 503 ? "tsearch.offlineNode" : "tsearch.failed";
      }
    } finally {
      if (request === ctrl) {
        clearTimeout(slowTimer);
        request = null;
        loading = slow = instant = false;
        syncUI();
        renderResults();
      }
    }
  }
  function refresh() {
    if (previewing) backSearchPreview();
    input.focus({ preventScroll: true });
    void search({ refreshGen: true });
  }
  function open(scopeToOpen, { text, trigger, select = true, target } = {}) {
    if (!dialog.open && ($("dialog:modal") || $("#app").hidden)) return;
    if (dialog.open) lastQuery[scope] = input.value;
    else {
      opener = trigger || document.activeElement;
      routeAtOpen = location.hash;
      if (scopeToOpen === "main" && shared.optCompose?.isLinked?.("main")) {
        shared.optCompose.unlink("search", { restoreSearch: false });
      }
      strictProject = shared.activeProjectForSearch?.() || "";
      strictEnabled = !!(strictProject && shared.defaultStrictSearchEnabled?.());
    }
    scope = scopeToOpen;
    currentTarget = target || (scope === "current" ? shared.activeSessionTarget(shared.view) : null);
    criteria = filtersDefault();
    previewing = false;
    dialog.classList.remove("is-previewing");
    input.value = text ?? lastQuery[scope];
    if (!dialog.open) dialog.showModal();
    input.focus({ preventScroll: true });
    if (select) input.select();
    syncUI();
    void search();
  }
  function closeGlobalSearch(restoreFocus = false) {
    if (!dialog?.open) return;
    lastQuery[scope] = input.value;
    cancelSearch();
    if (dialog.contains(shared.pickOpen)) (0, shared.closePick)();
    shared.closeTranscriptReader?.();
    dialog.close();
    syncUI();
    if (restoreFocus) {
      const fallback = opener?.hasAttribute("data-side-fulltext") ? $("[data-side-fulltext]") || sideBtn : mainBtn;
      const target = opener?.isConnected && opener.getClientRects().length ? opener : fallback;
      target?.focus({ preventScroll: true });
    }
    opener = null;
  }
  function captureGlobalSearch() {
    return dialog ? { query: scope === "main" ? input.value : lastQuery.main, wasOpen: dialog.open && scope === "main" } : null;
  }
  function suspendSuperSearch() {
    const snapshot = captureGlobalSearch();
    if (!snapshot?.wasOpen) return null;
    closeGlobalSearch();
    return snapshot;
  }
  function restoreGlobalSearch(snap) {
    if (!snap || shared.view !== "collie") return;
    if (snap.wasOpen) open("main", { text: snap.query, trigger: mainBtn, select: false });
    else {
      closeGlobalSearch();
      input.value = lastQuery.main = snap.query;
    }
  }
  function refreshSuperSearch() { if (dialog?.open && !onAgentScope() && !loading && !timer) void search(); }
  function stepSearchHit(delta, focus = false) {
    const next = Math.max(0, Math.min(result.hits.length - 1, active + delta));
    if (!result.hits.length || next === active) return;
    active = next;
    syncActive({ focus, scroll: !previewing });
  }
  function backSearchPreview() {
    if (!previewing) return;
    previewing = false;
    dialog.classList.remove("is-previewing");
    syncActive({ focus: true, scroll: true });
  }
  function jumpSearchHit(loc) {
    const hit = result.hits[active];
    if (!hit) return;
    const target = onAgentScope() ? hitTarget(hit) : null;
    const position = loc || shared.searchPreviewLoc(hit) || hit.loc;
    const highlightQ = !target ? effectiveTextQuery(hit) : "";
    closeGlobalSearch();
    if (target) void shared.locateTranscriptHit(target, position);
    else void shared.jumpMainSearchHit(hit, highlightQ);
  }

  dialog.addEventListener("click", (e) => {
    if (e.target === dialog) { dismissSearch(e); return; }
    const button = e.target.closest("button");
    if (!button) return;
    const index = rows().indexOf(button);
    if (index >= 0) {
      active = index;
      if (narrow()) {
        previewing = true;
        dialog.classList.add("is-previewing");
      }
      syncActive();
      if (previewing) $("#tr-back").focus({ preventScroll: true });
      return;
    }
    if (button.id === "super-search-close") closeGlobalSearch(true);
    else if (button.id === "super-search-clear") { input.value = ""; refresh(); }
    else if (button.hasAttribute("data-search-refresh")) refresh();
    else if (button.hasAttribute("data-search-reset")) { criteria = filtersDefault(); syncUI(); refresh(); }
    else if (button.hasAttribute("data-search-cancel")) { cancelSearch(); dropPrefilled(); input.focus(); renderResults(); }
    else if (button === more && !loading) void search({ append: true });
    else if (button.dataset.searchScope && button.dataset.searchScope !== scope) {
      open(button.dataset.searchScope, { text: input.value, select: false });
    } else if (button.hasAttribute("data-search-role")) {
      criteria.role = button.dataset.searchRole;
      syncUI();
      void search();
    } else if (button.hasAttribute("data-search-case")) {
      criteria.caseSensitive = !criteria.caseSensitive;
      syncUI();
      void search();
    } else if (button.hasAttribute("data-search-strict")) {
      if (onAgentScope() || !strictProject) return;
      strictEnabled = !strictEnabled;
      syncUI();
      void search();
    }
  });

  dialog.addEventListener("change", (e) => {
    const key = e.target.dataset.searchFilter;
    if (!key) return;
    criteria[key] = e.target.value;
    void search();
  });
  function onInput(e) {
    if (e.isComposing) return;
    cancelSearch();
    const wasStale = stale;
    showNow();
    if (wasStale) syncUI();
    else $("#super-search-clear").hidden = !input.value;
    timer = setTimeout(() => { timer = 0; void search({ shown: true }); }, debounceMs());
  }
  for (const event of ["input", "compositionend"]) input.addEventListener(event, onInput);
  function dismissSearch(e) {
    e.preventDefault();
    e.stopPropagation();
    if (shared.pickOpen) (0, shared.closePick)(true);
    else if (previewing) backSearchPreview();
    else closeGlobalSearch(true);
  }
  dialog.addEventListener("cancel", dismissSearch);
  dialog.addEventListener("keydown", (e) => {
    if (e.defaultPrevented || (0, shared.composing)(e) || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === "Escape") { dismissSearch(e); return; }
    if (shared.pickOpen) return;
    const row = list.contains(e.target);
    if (e.target !== input && !row) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      stepSearchHit(e.key === "ArrowDown" ? 1 : -1, row);
    } else if (e.key === "Enter") {
      e.preventDefault();
      if (timer || result.error) { clearTimeout(timer); timer = 0; void search(); }
      else { if (row) active = rows().indexOf(e.target); jumpSearchHit(); }
    }
  });

  $("#side-search-fulltext-tip .tip-sub").textContent = isMac ? "⇧⌘F" : "Ctrl+Shift+F";
  sideBtn.innerHTML = ico("text-search");
  sideBtn.setAttribute("aria-controls", dialog.id);
  sideBtn.addEventListener("click", () => open("all", { text: sideInput.value.trim() || undefined, trigger: sideBtn }));
  $("#side-groups").addEventListener("click", (e) => {
    const button = e.target.closest("[data-side-fulltext]");
    if (button) open("all", { text: button.dataset.sideFulltext, trigger: button });
  });
  mainBtn.addEventListener("click", () => open("main", { trigger: mainBtn }));
  for (const selector of ["#detail > .d-head", "#v-ext > .d-head"]) {
    const header = $(selector);
    const button = document.createElement("button");
    button.type = "button";
    button.className = "icon-btn ts-trigger-btn";
    button.dataset.currentSearch = "";
    button.setAttribute("aria-controls", dialog.id);
    button.innerHTML = ico("search");
    header.insertBefore(button, header.querySelector("#mode-seg, #x-mode-seg, .menu-wrap"));
    button.addEventListener("click", () => {
      const target = shared.activeSessionTarget(shared.view);
      if (target) open("current", { trigger: button, target });
    });
  }
  function syncLabels() {
    dialog.setAttribute("aria-label", t("search.dialog"));
    const key = isMac ? "⌘F" : "Ctrl+F";
    for (const button of $$("[data-current-search]")) {
      const tip = t("tsearch.openShortcut", { key });
      if (button.dataset) button.dataset.tip = tip;
      else button.setAttribute?.("data-tip", tip);
      button.removeAttribute?.("title");
      button.setAttribute("aria-label", t("tsearch.openTitle"));
    }
    const mainTip = t("collie.searchTitleShortcut", { key: isMac ? "⌘K" : "Ctrl+K" });
    if (mainBtn.dataset) mainBtn.dataset.tip = mainTip;
    else mainBtn.setAttribute?.("data-tip", mainTip);
    mainBtn.removeAttribute?.("title");
    syncUI();
    if (dialog.open) renderResults();
  }
  globalThis.DuomuI18n.onChange(syncLabels);
  syncLabels();
  document.addEventListener("keydown", (e) => {
    if (e.defaultPrevented || e.repeat || (0, shared.composing)(e) || e.altKey || !(e.metaKey || e.ctrlKey)) return;
    const key = e.key.toLowerCase();
    if (key === "k" && !e.shiftKey && (dialog.open || !$("dialog:modal")) && !$("#app").hidden) {
      e.preventDefault();
      open("main");
    } else if (key === "f" && (dialog.open || !$("dialog:modal")) && !$("#app").hidden) {
      if (e.shiftKey) {
        e.preventDefault();
        open("all", { text: sideInput.value.trim() || (dialog.open && input.value.trim() ? input.value : undefined) });
      } else {
        const target = shared.activeSessionTarget(shared.view);
        if (!target || (dialog.open && document.activeElement === input)) return;
        e.preventDefault();
        open("current", { target });
      }
    }
  }, { capture: true });
  shared.narrowMQ.addEventListener("change", () => {
    if (!dialog.open) return;
    if (!narrow()) {
      const backHadFocus = document.activeElement === $("#tr-back");
      previewing = false;
      dialog.classList.remove("is-previewing");
      if (backHadFocus) (rows()[active] || input).focus({ preventScroll: true });
    } else if ($("#search-preview").contains(document.activeElement)) input.focus({ preventScroll: true });
    syncActive();
  });
  addEventListener("hashchange", () => {
    if (dialog.open && location.hash !== routeAtOpen) closeGlobalSearch();
  });
});
