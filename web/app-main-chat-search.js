duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get hideSearchPanel() { return hideSearchPanel; },
    get captureGlobalSearch() { return captureGlobalSearch; },
    get restoreGlobalSearch() { return restoreGlobalSearch; },
    get suspendSuperSearch() { return suspendSuperSearch; },
    get restoreSuperSearch() { return restoreSuperSearch; },
    get refreshSuperSearch() { return refreshSuperSearch; },
  };

  // ───────────────────────────── Duomu conversation search
  let searchTimer = 0, searchAbort = null, searchSeq = 0;
  let searchQuery = "", searchHits = [], searchIdx = -1, searchSettled = false;
  let lastSearchPayload = { messages: [], total: 0, hasMore: false, workers: [] };
  let suspendSearchFn = null, restoreSearchFn = null, refreshSearchFn = null;
  let captureGlobalSearchFn = null, applyGlobalSearchFn = null;
  {
    const btn = (0, shared.$)("#super-search-btn"), wrap = (0, shared.$)("#super-search"), input = (0, shared.$)("#super-search-input");
    const clearBtn = (0, shared.$)("#super-search-clear"), closeBtn = (0, shared.$)("#super-search-close");
    const metaEl = (0, shared.$)("#super-search-meta"), panel = (0, shared.$)("#super-search-panel");
    const headEl = (0, shared.$)("#super-search-head"), listEl = (0, shared.$)("#super-search-list");
    const taskQuery = globalThis.duomuSearchTaskQuery;
    const recentTaskLimit = 10;
    const isMac = /Mac|iPhone|iPad/.test(navigator.platform || "");
    const syncSearchBtnTitle = () => {
      if (btn && matchMedia("(pointer: fine)").matches) {
        const key = isMac ? "⌘K" : "Ctrl+K";
        btn.title = globalThis.DuomuI18n?.t("collie.searchTitleShortcut", { key }) ?? `搜索对话或任务 (${key})`;
      }
    };
    syncSearchBtnTitle();
    globalThis.DuomuI18n?.onChange?.(syncSearchBtnTitle);
    const highlightSnippet = (snippet, q) => {
      const text = String(snippet || "");
      const terms = [...new Set(String(q || "").trim().split(/\s+/).filter(Boolean))].sort((a, b) => b.length - a.length);
      if (!terms.length || !text) return (0, shared.esc)(text);
      const re = new RegExp("(" + terms.map(shared.reEsc).join("|") + ")", "gi");
      let out = "", pos = 0;
      for (const m of text.matchAll(re)) {
        if (m.index > pos) out += (0, shared.esc)(text.slice(pos, m.index));
        if (!m[0]) continue;
        out += `<mark>${(0, shared.esc)(m[0])}</mark>`;
        pos = m.index + m[0].length;
      }
      if (pos < text.length) out += (0, shared.esc)(text.slice(pos));
      return out;
    };
    const syncSearchActive = (scrollInto = true) => {
      if (!listEl || !input) return;
      const items = (0, shared.$$)(".ss-item", listEl);
      items.forEach((el, idx) => {
        const on = idx === searchIdx;
        el.classList.toggle("active", on);
        el.setAttribute("aria-selected", String(on));
        if (on && scrollInto) el.scrollIntoView({ block: "nearest" });
      });
      const activeId = searchIdx >= 0 && items[searchIdx] ? items[searchIdx].id : "";
      if (activeId) input.setAttribute("aria-activedescendant", activeId);
      else input.removeAttribute("aria-activedescendant");
    };
    function showSearchPanel() {
      if (!panel || !input) return;
      panel.hidden = false;
      input.setAttribute("aria-expanded", "true");
    }
    window.__duomuHideSearchPanel = () => {
      if (!panel || !input) return;
      panel.hidden = true;
      input.setAttribute("aria-expanded", "false");
      input.removeAttribute("aria-activedescendant");
    };
    const localTaskMatches = (q) => {
      const words = q.toLowerCase().split(/\s+/);
      return shared.sup.workers.flatMap((w) => {
        if (!w.searchable) return [];
        const live = (0, shared.liveWorkerPane)(w);
        if (!live) return [];
        const label = live.topic || w.name;
        const text = (label + " " + w.name).toLowerCase();
        return words.every((word) => text.includes(word))
          ? [{ name: w.name, title: label, at: w.created_at, snippet: w.name, pane_id: live.pane_id, session: live.session }]
          : [];
      });
    };
    const taskHits = (workers, parsed) => {
      const filter = parsed.status;
      const recent = !filter && !parsed.textQuery;
      const panes = new Map(shared.state.agents.filter((a) => !a.hub).map((a) => [a.pane_id, a]));
      const active = new Map(shared.sup.workers.filter((w) => !w.ended).map((w) => [w.name, w]));
      const seen = new Set();
      const hits = workers.flatMap((w) => {
        const live = panes.get(w.pane_id);
        if (!w.history_id && (!live || live.name !== w.name || (w.session && live.session && w.session !== live.session))) return [];
        const href = w.history_id ? "#/h/" + encodeURIComponent(w.history_id) : "#/p/" + encodeURIComponent(w.pane_id);
        if (seen.has(href)) return [];
        seen.add(href);
        const worker = active.get(w.name), status = worker && (0, shared.workerStatus)(worker, live);
        const ended = w.history_id || worker?.ended;
        const state = w.history_id
          ? ((recent || filter === "history") ? (globalThis.DuomuI18n?.t("search.taskStatusArchived") ?? "已归档") : (globalThis.DuomuI18n?.t("chat.wstate.ended") ?? "已结束"))
          : (0, shared.recoveryStatus)(status) ? shared.STATUS_LABEL[status] : (globalThis.DuomuI18n?.t("search.taskOpen") ?? "会话打开中");
        return [{ ...w, href, status: state, bucket: taskQuery.bucket(status, ended) }];
      }).filter((task) => taskQuery.matches(filter, task));
      if (recent) {
        return hits.sort((a, b) => (+new Date(b.at) || 0) - (+new Date(a.at) || 0)).slice(0, recentTaskLimit);
      }
      return hits;
    };
    const renderSearchResults = (q, messages, total, hasMore, { workers = [], loading = false, failed = false } = {}) => {
      const bmParsed = shared.parseBookmarkSearchQuery ? shared.parseBookmarkSearchQuery(q) : { onlyBookmark: false, cleanQ: q };
      const bmMatched = shared.matchBookmarksForSearch ? shared.matchBookmarksForSearch(q) : [];
      const bmList = (!q && !bmParsed.onlyBookmark) ? bmMatched.slice(0, 3) : bmMatched;
      const bmHits = bmList.map((b) => ({ bookmark: b }));
      const parsed = taskQuery.parse(bmParsed.onlyBookmark ? "" : q);
      const localTasks = (!bmParsed.onlyBookmark && q) ? localTaskMatches(parsed.textQuery) : [];
      const tasks = bmParsed.onlyBookmark ? [] : taskHits([...workers, ...localTasks], parsed);
      const msgs = bmParsed.onlyBookmark ? [] : messages;
      const msgTotal = bmParsed.onlyBookmark ? 0 : total;
      const hits = [...bmHits, ...tasks, ...msgs];
      const prior = q === searchQuery ? searchHits[searchIdx] : null;
      searchQuery = q;
      searchHits = hits;
      searchSettled = !loading && !failed;
      lastSearchPayload = { messages, total, hasMore, workers };
      if (!q && !hits.length) {
        metaEl.hidden = true;
        metaEl.textContent = "";
        headEl.hidden = true;
        listEl.innerHTML = "";
        searchIdx = -1;
        window.__duomuHideSearchPanel();
        return;
      }
      metaEl.hidden = !q || loading || failed;
      const count = bmHits.length + tasks.length + msgTotal;
      metaEl.textContent = (hasMore && !bmParsed.onlyBookmark)
        ? (globalThis.DuomuI18n?.t("search.countMore", { shown: hits.length, total: count }) ?? `${hits.length}/${count} 条`)
        : (globalThis.DuomuI18n?.t("search.count", { n: count }) ?? `${count} 条`);
      if (!hits.length) {
        headEl.hidden = true;
        const emptyMsg = loading
          ? (globalThis.DuomuI18n?.t("search.loading") ?? "正在搜索…")
          : failed
            ? (globalThis.DuomuI18n?.t("search.failed") ?? "搜索失败，请重试")
            : bmParsed.onlyBookmark && !bmParsed.cleanQ
              ? (globalThis.DuomuI18n?.t("search.noBookmarks") ?? "还没有书签")
              : bmParsed.onlyBookmark
                ? (globalThis.DuomuI18n?.t("search.emptyBookmarks", { q: bmParsed.cleanQ }) ?? `没有找到包含「${bmParsed.cleanQ}」的书签`)
                : (globalThis.DuomuI18n?.t("search.empty", { q }) ?? `没有找到包含「${q}」的对话或任务`);
        listEl.innerHTML = `<div class="ss-empty">${(0, shared.esc)(emptyMsg)}</div>`;
        searchIdx = -1;
        showSearchPanel();
        input.removeAttribute("aria-activedescendant");
        return;
      }
      headEl.hidden = false;
      let headText;
      if (!q) {
        headText = bmHits.length && tasks.length
          ? (globalThis.DuomuI18n?.t("search.recentBookmarksTasks") ?? "最近书签与任务")
          : bmHits.length
            ? (globalThis.DuomuI18n?.t("search.recentBookmarks") ?? "最近书签")
            : (globalThis.DuomuI18n?.t("search.recentTasks") ?? "最近已结束 / 已归档任务");
      } else if (bmParsed.onlyBookmark && !bmParsed.cleanQ) {
        headText = globalThis.DuomuI18n?.t("search.allBookmarks", { n: bmHits.length }) ?? `全部书签（${bmHits.length} 条）`;
      } else if (bmHits.length) {
        const parts = [globalThis.DuomuI18n?.t("search.partBookmarks", { n: bmHits.length }) ?? `${bmHits.length} 条书签`];
        if (tasks.length) parts.push(globalThis.DuomuI18n?.t("search.partTasks", { n: tasks.length }) ?? `${tasks.length} 个任务`);
        if (!loading && !failed && msgTotal) parts.push(globalThis.DuomuI18n?.t("search.partMsgs", { n: msgTotal }) ?? `${msgTotal} 条消息`);
        const suffix = failed ? (globalThis.DuomuI18n?.t("search.headTasksFail") ?? " · 消息搜索失败") : "";
        headText = (globalThis.DuomuI18n?.t("search.headFoundParts", { parts: parts.join(" · ") }) ?? `找到 ${parts.join(" · ")}`) + suffix;
      } else if (tasks.length) {
        headText = globalThis.DuomuI18n?.t("search.headTasks", {
          tasks: tasks.length,
          rest: loading ? "" : failed ? (globalThis.DuomuI18n?.t("search.headTasksFail") ?? " · 消息搜索失败") : (globalThis.DuomuI18n?.t("search.headTasksMsgs", { n: msgTotal }) ?? ` · ${msgTotal} 条消息`),
        }) ?? `${tasks.length} 个任务${loading ? "" : failed ? " · 消息搜索失败" : ` · ${msgTotal} 条消息`}`;
      } else if (hasMore) {
        headText = globalThis.DuomuI18n?.t("search.headMore", { total: msgTotal, shown: msgs.length }) ?? `找到 ${msgTotal} 条，显示最近 ${msgs.length} 条`;
      } else {
        headText = globalThis.DuomuI18n?.t("search.headFound", { total: msgTotal }) ?? `找到 ${msgTotal} 条相关消息`;
      }
      headEl.innerHTML = `<span>${(0, shared.esc)(headText)}</span><span class="ss-hint">${(0, shared.esc)(globalThis.DuomuI18n?.t("search.hint") ?? "↑↓ 选择 · ↵ 定位")}</span>`;
      searchIdx = prior ? Math.max(0, hits.findIndex((hit) => prior.bookmark ? hit.bookmark?.id === prior.bookmark.id : prior.href ? hit.href === prior.href : hit.id === prior.id)) : 0;
      const taskKindLabel = globalThis.DuomuI18n?.t("search.kindTask") ?? "任务";
      const chatKindLabel = globalThis.DuomuI18n?.t("search.kindChat") ?? "会话";
      const taskBadge = `<span class="pill plain">${(0, shared.ico)("list-checks")}<span>${(0, shared.esc)(taskKindLabel)}</span></span>`;
      const chatBadge = `<span class="pill plain">${(0, shared.ico)("message-square-text")}<span>${(0, shared.esc)(chatKindLabel)}</span></span>`;
      listEl.innerHTML = hits.map((h, i) => {
        if (h.bookmark && shared.bookmarkSearchItemHTML) {
          return shared.bookmarkSearchItemHTML(h.bookmark, bmParsed.cleanQ, `ss-opt-${i}`, highlightSnippet);
        }
        const who = h.role === "user" ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : "Duomu";
        if (h.href) {
          return `<button type="button" class="ss-item is-task" id="ss-opt-${i}" role="option" aria-selected="false">
            <div class="ss-top"><span class="ss-lead">${taskBadge}<span class="ss-who user">${highlightSnippet(h.title, parsed.textQuery)}</span></span><span class="ss-when">${(0, shared.esc)(h.status)}</span></div>
            <div class="ss-snip">${highlightSnippet(h.snippet, parsed.textQuery)}</div>
          </button>`;
        }
        const at = +new Date(h.at) || 0;
        return `<button type="button" class="ss-item is-chat${i === 0 ? " active" : ""}" id="ss-opt-${i}" role="option" aria-selected="${i === 0}" data-hit-id="${(0, shared.esc)(h.id)}">
          <div class="ss-top"><span class="ss-lead">${chatBadge}<span class="ss-who ${h.role === "user" ? "user" : "collie"}">${who}</span></span><span class="ss-when"${at ? ` title="${(0, shared.esc)((0, shared.fullTime)(at))}"` : ""}>${(0, shared.esc)(at ? (0, shared.sepTime)(at) : "")}</span></div>
          <div class="ss-snip">${highlightSnippet(h.snippet, q)}</div>
        </button>`;
      }).join("");
      showSearchPanel();
      syncSearchActive(false);
    };
    refreshSearchFn = () => {
      if (!panel || panel.hidden || !wrap || wrap.hidden) return;
      const q = input.value.trim();
      if (q !== searchQuery) return;
      renderSearchResults(q, lastSearchPayload.messages, lastSearchPayload.total, lastSearchPayload.hasMore, { workers: lastSearchPayload.workers });
    };
    const cancelSearch = () => {
      clearTimeout(searchTimer);
      searchTimer = 0;
      searchAbort?.abort();
      searchAbort = null;
      return ++searchSeq;
    };
    const runSuperSearch = async (raw) => {
      const q = String(raw || "").trim();
      const seq = cancelSearch();
      const bmParsed = shared.parseBookmarkSearchQuery ? shared.parseBookmarkSearchQuery(q) : { onlyBookmark: false, cleanQ: q };
      if (bmParsed.onlyBookmark) {
        renderSearchResults(q, [], 0, false, { workers: [] });
        return;
      }
      renderSearchResults(q, [], 0, false, { loading: !!q });
      const ctrl = new AbortController();
      searchAbort = ctrl;
      try {
        const parsed = taskQuery.parse(q);
        const params = new URLSearchParams({ q, limit: "30", workers: "1" });
        if (parsed.status) params.set("task_q", parsed.textQuery);
        const res = await fetch(`/api/super/search?${params}`, {
          credentials: "same-origin",
          signal: ctrl.signal,
        });
        (0, shared.noteBuild)(res.headers.get("X-Duomu-Web") || res.headers.get("X-Collie-Web"));
        if (res.status === 401) { (0, shared.showLogin)(); return; }
        if (!res.ok) throw new Error(res.statusText);
        const data = await res.json();
        if (seq !== searchSeq || shared.view !== "collie" || input.value.trim() !== q) return;
        renderSearchResults(q, data.results || [], data.total || 0, !!data.has_more, { workers: data.workers || [] });
      } catch (err) {
        if (err?.name === "AbortError" || seq !== searchSeq || shared.view !== "collie" || input.value.trim() !== q) return;
        renderSearchResults(q, [], 0, false, { failed: true });
      } finally {
        if (searchAbort === ctrl) searchAbort = null;
      }
    };
    const restoreSearch = () => {
      const q = input.value.trim();
      if (wrap.hidden) return;
      if (!q) {
        if (searchQuery === "" && (searchAbort || (searchSettled && searchHits.length))) {
          if (searchHits.length) {
            showSearchPanel();
            syncSearchActive(false);
          }
        } else {
          runSuperSearch("");
        }
        return;
      }
      if (q === searchQuery && (searchSettled || searchAbort)) {
        showSearchPanel();
        syncSearchActive(false);
      } else {
        runSuperSearch(q);
      }
    };
    const openSuperSearch = (selectExisting = false) => {
      if (!wrap || !input || !btn) return;
      if (typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) {
        shared.optCompose.unlink("search", { restoreSearch: false });
      }
      const wasHidden = wrap.hidden;
      wrap.hidden = false;
      btn.classList.add("on");
      btn.setAttribute("aria-expanded", "true");
      if (document.activeElement === input) restoreSearch();
      else input.focus({ preventScroll: true });
      if (selectExisting && !wasHidden && input.value) input.select();
    };
    suspendSearchFn = () => {
      if (!wrap || wrap.hidden || !btn) return null;
      const snap = { wasOpen: true, panelWasOpen: !panel?.hidden || !!searchTimer || !!searchAbort };
      cancelSearch();
      window.__duomuHideSearchPanel();
      wrap.hidden = true;
      btn.classList.remove("on");
      btn.setAttribute("aria-expanded", "false");
      return snap;
    };
    restoreSearchFn = (snap) => {
      if (!snap?.wasOpen || !wrap || !btn || shared.view !== "collie") return;
      wrap.hidden = false;
      btn.classList.add("on");
      btn.setAttribute("aria-expanded", "true");
      if (snap.panelWasOpen) restoreSearch();
    };
    const closeSuperSearch = (refocus = false) => {
      if (!wrap || !input || !btn) return;
      cancelSearch();
      window.__duomuHideSearchPanel();
      wrap.hidden = true;
      btn.classList.remove("on");
      btn.setAttribute("aria-expanded", "false");
      if (refocus && shared.view === "collie") {
        if (!(0, shared.narrow)()) (0, shared.$)("#super-input")?.focus({ preventScroll: true });
        else btn.focus({ preventScroll: true });
      }
    };
    captureGlobalSearchFn = () => wrap && input ? {
      open: !wrap.hidden,
      query: input.value,
      panelOpen: !panel?.hidden || !!searchTimer || !!searchAbort,
    } : null;
    applyGlobalSearchFn = (snap) => {
      if (!snap || shared.view !== "collie" || !wrap || !input || !btn) return;
      input.value = snap.query || "";
      clearBtn.hidden = !input.value;
      if (!snap.open) { closeSuperSearch(false); return; }
      restoreSearchFn({ wasOpen: true, panelWasOpen: snap.panelOpen });
      if (!snap.panelOpen) window.__duomuHideSearchPanel();
    };
    const selectSearchHit = (hit) => {
      if (!hit || input.value.trim() !== searchQuery) return;
      cancelSearch();
      if (hit.bookmark) {
        window.__duomuHideSearchPanel();
        if ((0, shared.narrow)()) input?.blur();
        void shared.jumpToBookmark?.(hit.bookmark);
        return;
      }
      if (hit.href) {
        window.__duomuHideSearchPanel();
        input.blur();
        (0, shared.followHash)(hit.href);
        return;
      }
      window.__duomuHideSearchPanel();
      if ((0, shared.narrow)()) input?.blur();
      (0, shared.jumpToEntry)(hit.id);
    };
    btn?.addEventListener("click", (e) => {
      e.preventDefault();
      if (wrap.hidden) openSuperSearch(false);
      else closeSuperSearch(true);
    });
    clearBtn?.addEventListener("click", () => {
      cancelSearch();
      input.value = "";
      clearBtn.hidden = true;
      runSuperSearch("");
      input.focus({ preventScroll: true });
    });
    closeBtn?.addEventListener("click", () => closeSuperSearch(true));
    const onSearchInput = (event) => {
      if (event.isComposing) return;
      const raw = input.value;
      clearBtn.hidden = !raw.length;
      cancelSearch();
      if (raw.trim() !== searchQuery) window.__duomuHideSearchPanel();
      if (!raw.trim()) {
        runSuperSearch("");
        return;
      }
      searchTimer = setTimeout(() => { searchTimer = 0; runSuperSearch(raw); }, 180);
    };
    input?.addEventListener("input", onSearchInput);
    input?.addEventListener("compositionend", onSearchInput);
    input?.addEventListener("focus", restoreSearch);
    input?.addEventListener("keydown", (e) => {
      if ((0, shared.composing)(e)) return;
      const currentHits = input.value.trim() === searchQuery && searchHits.length;
      if (e.key === "ArrowDown" && currentHits) {
        e.preventDefault();
        if (panel.hidden) showSearchPanel();
        searchIdx = (searchIdx + 1) % searchHits.length;
        syncSearchActive(true);
      } else if (e.key === "ArrowUp" && currentHits) {
        e.preventDefault();
        if (panel.hidden) showSearchPanel();
        searchIdx = (searchIdx - 1 + searchHits.length) % searchHits.length;
        syncSearchActive(true);
      } else if (e.key === "Enter") {
        e.preventDefault();
        const q = input.value.trim();
        if (q === searchQuery && searchSettled && searchHits.length) {
          const hit = searchHits[Math.max(0, searchIdx)];
          selectSearchHit(hit);
        } else {
          runSuperSearch(q);
        }
      }
    });
    listEl?.addEventListener("mousemove", (e) => {
      const item = e.target.closest(".ss-item");
      if (!item) return;
      const idx = (0, shared.$$)(".ss-item", listEl).indexOf(item);
      if (idx >= 0 && idx !== searchIdx) {
        searchIdx = idx;
        syncSearchActive(false);
      }
    });
    listEl?.addEventListener("click", (e) => {
      const item = e.target.closest(".ss-item");
      if (item) {
        e.preventDefault();
        selectSearchHit(searchHits[(0, shared.$$)(".ss-item", listEl).indexOf(item)]);
      }
    });
    document.addEventListener("mousedown", (e) => {
      if (!wrap || wrap.hidden) return;
      if (wrap.contains(e.target) || btn?.contains(e.target)) return;
      if (e.target?.closest?.("#super-thread [data-opt-write]")) return;
      if (!input.value.trim()) closeSuperSearch(false);
      else {
        cancelSearch();
        window.__duomuHideSearchPanel();
      }
    });
    document.addEventListener("keydown", (e) => {
      if (shared.view !== "collie" || document.querySelector("dialog[open]")) return;
      if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === "k") {
        e.preventDefault();
        openSuperSearch(true);
        return;
      }
      if (e.key === "Escape" && wrap && !wrap.hidden && !(0, shared.composing)(e)) {
        if ((typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) || shared.pickOpen || shared.pendingOpen || !(0, shared.$)("#file-view")?.hidden) return;
        e.preventDefault();
        closeSuperSearch(true);
      }
    });
  }
  function hideSearchPanel() {
    window.__duomuHideSearchPanel?.();
  }
  function captureGlobalSearch() {
    return captureGlobalSearchFn?.() || null;
  }
  function restoreGlobalSearch(snap) {
    applyGlobalSearchFn?.(snap);
  }
  function suspendSuperSearch() {
    return suspendSearchFn ? suspendSearchFn() : null;
  }
  function restoreSuperSearch(snap) {
    restoreSearchFn?.(snap);
  }
  function refreshSuperSearch() {
    refreshSearchFn?.();
  }

});
