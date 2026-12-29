// Duomu Bookmarks UI & persistence bridge:
// - Message action button (.bm-btn) in main chat (.msg-acts, user & assistant)
// - Selection excerpt save (invoked from app-chat-quotes.js)
// - 5th tab in #task-panel (search, topic/tag/pinned filter rail, row actions, mobile ⋯ menu)
// - Full reader drawer borrowing #run-view (with degraded source handling)
// - Edit modal dialog (dialog.sheet) with read-only source question & .inbox-chip tag picks
// - Jump-to-original with excerpt highlighting & Cmd+K search helpers
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get bookmarks() { return bookmarks; },
    get loadBookmarks() { return loadBookmarks; },
    get bookmarksVersionChanged() { return bookmarksVersionChanged; },
    get resetBookmarks() { return resetBookmarks; },
    get bookmarkActBtn() { return bookmarkActBtn; },
    get createBookmark() { return createBookmark; },
    get taskBookmarks() { return taskBookmarks; },
    get bmInputComposing() { return bmComposing; },
    get patchBookmarkPanel() { return patchBookmarkPanel; },
    get syncBookmarkTabUI() { return syncBookmarkTabUI; },
    get syncTabRail() { return syncTabRail; },
    get openBookmarksPanel() { return openBookmarksPanel; },
    get jumpToBookmark() { return jumpToBookmark; },
    get bookmarkSearchItemHTML() { return bookmarkSearchItemHTML; },
    get matchBookmarksForSearch() { return matchBookmarksForSearch; },
    get parseBookmarkSearchQuery() { return parseBookmarkSearchQuery; },
  };

  const B = globalThis.duomuBookmarks;
  const esc = (s) => (0, shared.esc)(String(s ?? ""));
  const ico = (name, cls = "") => (0, shared.ico)(name, cls);
  const L = (key, vars, fallback) => {
    const out = globalThis.DuomuI18n?.t?.("bm." + key, vars);
    if (out != null && out !== "bm." + key) return out;
    const raw = fallback ?? key;
    return vars ? String(raw).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : raw;
  };
  const commonTx = (key, fallback) => globalThis.DuomuI18n?.t?.(key, null, fallback) ?? fallback;

  let bookmarks = [];
  let loadPromise = null;
  let loaded = false;
  let bmComposing = false;
  const bmFilter = { q: "", pinned: false, topic: "", tag: "", entry: "" };
  let popMenu = null;
  let editDialog = null;
  let readerItem = null;
  let activeMarkTimers = [];
  let railScrollState = null;

  const topicColorVar = (name) => {
    if (!name) return "";
    const live = shared.topicByName?.(name);
    const c = live?.color || globalThis.duomuTopics?.colorOf?.(name) || 1;
    return `--tc:var(--topic-${c})`;
  };

  const highlight = (text, q) => {
    const str = String(text || "");
    const terms = [...new Set(String(q || "").trim().split(/\s+/).filter(Boolean))].sort((a, b) => b.length - a.length);
    if (!terms.length || !str) return esc(str);
    const re = new RegExp("(" + terms.map(shared.reEsc).join("|") + ")", "gi");
    let out = "", pos = 0;
    for (const m of str.matchAll(re)) {
      if (m.index > pos) out += esc(str.slice(pos, m.index));
      if (!m[0]) continue;
      out += `<mark>${esc(m[0])}</mark>`;
      pos = m.index + m[0].length;
    }
    if (pos < str.length) out += esc(str.slice(pos));
    return out;
  };

  const bookmarksForEntry = (entryId) => bookmarks.filter((b) => b.source_entry_id === entryId);
  const hasFullForEntry = (entryId) => bookmarks.some((b) => b.source_entry_id === entryId && b.selection_mode === "full");

  function effectiveSourceStatus(b) {
    if (!b) return "missing";
    if (b.source_status === "ok" || b.source_status === "archived" || b.source_status === "missing") {
      return b.source_status;
    }
    return b.source_entry_id ? "ok" : "missing";
  }

  function upsertLocal(item) {
    if (!item?.id) return;
    const idx = bookmarks.findIndex((b) => b.id === item.id);
    if (idx >= 0) bookmarks[idx] = item;
    else bookmarks.unshift(item);
    bookmarks = B.sort(bookmarks);
  }

  async function loadBookmarks(force = false) {
    if (loadPromise && !force) return loadPromise;
    const req = (0, shared.api)("/api/super/bookmarks", { hub: false }).then((data) => {
      if (loadPromise !== req) return;
      bookmarks = B.sort(Array.isArray(data?.items) ? data.items : []);
      loaded = true;
      syncAllBookmarkUI();
    }).catch((err) => {
      if (err?.message !== "unauthorized") console.warn("load bookmarks:", err?.message || err);
    }).finally(() => {
      if (loadPromise === req) loadPromise = null;
    });
    loadPromise = req;
    return req;
  }

  function bookmarksVersionChanged() {
    if (!shared.taskAuthenticated) return;
    void loadBookmarks(true);
  }

  function resetBookmarks() {
    loadPromise = null;
    loaded = false;
    bookmarks = [];
    bmFilter.q = "";
    bmFilter.pinned = false;
    bmFilter.topic = "";
    bmFilter.tag = "";
    bmFilter.entry = "";
    closePopMenu();
    editDialog?.close();
    closeBookmarkReader(false);
    clearJumpMarks();
  }

  function syncAllBookmarkUI() {
    syncMsgBookmarkButtons();
    shared.renderTaskPanel?.();
    if (readerItem) renderBookmarkReader();
    shared.refreshSuperSearch?.();
  }

  // ─── 1. 消息操作栏按钮 .bm-btn（紧跟 .pin-btn，用于主会话用户与助手消息） ───
  function bookmarkActBtn(entryId) {
    if (!entryId) return "";
    const saved = bookmarksForEntry(entryId).length > 0;
    const label = saved ? L("saved", null, "已存书签") : L("save", null, "存为书签");
    return `<button type="button" class="bm-btn${saved ? " on" : ""}" data-bm-entry="${esc(entryId)}" data-bm-saved="${saved}" aria-pressed="${saved}" data-tip="${esc(label)}" aria-label="${esc(label)}">${ico(saved ? "bookmark-check" : "bookmark")}</button>`;
  }

  function syncMsgBookmarkButtons() {
    for (const btn of document.querySelectorAll(":is(#super-thread, #run-thread) .bm-btn[data-bm-entry]")) {
      const entryId = btn.dataset.bmEntry;
      if (!entryId) continue;
      const saved = bookmarksForEntry(entryId).length > 0;
      const savedStr = String(saved);
      const label = saved ? L("saved", null, "已存书签") : L("save", null, "存为书签");
      if (btn.dataset.bmSaved !== savedStr || btn.dataset.tip !== label || btn.getAttribute?.("aria-label") !== label) {
        btn.dataset.bmSaved = savedStr;
        btn.classList.toggle("on", saved);
        btn.setAttribute("aria-pressed", savedStr);
        btn.dataset.tip = label;
        btn.setAttribute("aria-label", label);
        btn.removeAttribute?.("title");
        btn.innerHTML = ico(saved ? "bookmark-check" : "bookmark");
      }
    }
  }

  // ─── 2. Toast（带「编辑」与「查看」两个轻动作，复用原生 #toasts） ───
  function showSavedToast(item) {
    const label = item.selection_mode === "excerpt"
      ? L("toastSavedExcerpt", { title: item.title }, `已存摘录书签「${item.title}」`)
      : L("toastSaved", { title: item.title }, `已存为书签「${item.title}」`);
    const close = (0, shared.toast)(label, "", {
      key: "bm-saved",
      ms: 5200,
      action: { label: L("toastView", null, "查看"), onClick: () => openBookmarksPanel({ focusId: item.id }) },
    });
    const toastEl = (0, shared.$)("#toasts")?.lastElementChild;
    if (toastEl && toastEl.lastElementChild?.classList?.contains("toast-act")) {
      const editBtn = document.createElement("button");
      editBtn.type = "button";
      editBtn.className = "toast-act";
      editBtn.textContent = L("editShort", null, "编辑");
      editBtn.addEventListener("click", () => {
        close?.();
        openEditSheet(item);
      });
      toastEl.lastElementChild.before(editBtn);
    }
  }

  function findBookmarkEntryContext(entryId, topicHint = "") {
    const chatList = shared.chatEntries?.() || [];
    const topicList = shared.topicReaderEntries || [];
    const runList = shared.runOpen?.root ? (shared.runs?.threads?.get?.(shared.runOpen.root)?.items || []) : [];
    if (!entryId) return { entry: null, list: topicHint && topicList.length ? topicList : chatList };
    if (topicHint && topicList.length) {
      const hit = topicList.find((e) => e.id === entryId);
      if (hit) return { entry: hit, list: topicList };
    }
    const inChat = chatList.find((e) => e.id === entryId);
    if (inChat) return { entry: inChat, list: chatList };
    const inTopic = topicList.find((e) => e.id === entryId);
    if (inTopic) return { entry: inTopic, list: topicList };
    const inRun = runList.find((e) => e.id === entryId);
    if (inRun) return { entry: inRun, list: runList };
    return { entry: null, list: chatList };
  }

  async function createBookmark({ entryId = "", content = "", topic = "", selectionMode = "full", anchor = "" } = {}) {
    const { entry, list } = findBookmarkEntryContext(entryId, topic);
    const body = String(content || entry?.text || "").trim();
    if (!body) return null;
    const effTopic = entry?.topic || (entry ? globalThis.duomuTopics?.effectiveTopics?.(list)?.get?.(entry) : "") || topic || "";
    const sq = B.findSourceQuery(entry, list, L("you", null, "你"));
    const payload = {
      title: B.extractTitle(body, L("untitled", null, "未命名书签")),
      content: body,
      excerpt_anchor: anchor || (selectionMode === "excerpt" ? B.plain(body).slice(0, 48) : ""),
      note: "",
      tags: [],
      source_entry_id: entryId,
      source_topic: effTopic,
      source_role: entry?.role === "user" ? "user" : "collie",
      source_at: +new Date(entry?.at || Date.now()) || Date.now(),
      source_query: sq.text,
      source_query_entry_id: sq.id,
      source_query_who: sq.who,
      selection_mode: selectionMode === "excerpt" ? "excerpt" : "full",
    };
    try {
      const res = await (0, shared.api)("/api/super/bookmarks", { hub: false, body: payload });
      const item = res?.item;
      if (!item) return null;
      upsertLocal(item);
      syncAllBookmarkUI();
      if (res.duplicate) {
        (0, shared.toast)(L("toastDuplicate", null, "这条内容已在书签里"), "", {
          action: { label: L("toastView", null, "查看"), onClick: () => openBookmarksPanel({ focusId: item.id }) },
        });
      } else {
        showSavedToast(item);
      }
      return item;
    } catch (err) {
      (0, shared.toast)(err?.message || L("toastSaveFail", null, "保存书签失败"), "attn");
      return null;
    }
  }

  async function toggleBookmarkPin(item) {
    if (!item?.id) return;
    const next = !item.pinned;
    try {
      const res = await (0, shared.api)("/api/super/bookmarks/" + encodeURIComponent(item.id), {
        hub: false,
        body: { pinned: next },
      });
      if (res?.item) upsertLocal(res.item);
      syncAllBookmarkUI();
      (0, shared.toast)(next ? L("toastPinned", null, "已置顶书签") : L("toastUnpinned", null, "已取消置顶"));
    } catch (err) {
      (0, shared.toast)(err?.message || L("toastSaveFail", null, "保存书签失败"), "attn");
    }
  }

  async function removeBookmark(item) {
    if (!item?.id) return;
    const ok = await shared.ask?.({
      title: L("deleteConfirmTitle", { title: item.title }, `删除书签「${item.title}」？`),
      text: L("deleteConfirmText", null, "只删除书签记录，不会影响原始对话消息。"),
      ok: L("deleteShort", null, "删除"),
      warn: true,
    });
    if (!ok) return;
    try {
      await (0, shared.api)("/api/super/bookmarks/" + encodeURIComponent(item.id) + "/delete", { hub: false, body: {} });
      bookmarks = bookmarks.filter((b) => b.id !== item.id);
      if (readerItem?.id === item.id) closeBookmarkReader(false);
      syncAllBookmarkUI();
      (0, shared.toast)(L("toastDeleted", null, "已删除书签"));
    } catch (err) {
      (0, shared.toast)(err?.message || L("toastSaveFail", null, "保存书签失败"), "attn");
    }
  }

  // ─── 3. 消息操作栏气泡菜单 & 列表行 ⋯ 菜单 ───
  function closePopMenu() {
    popMenu?.remove();
    popMenu = null;
  }

  function openMsgBookmarkMenu(entryId, anchorBtn, { focus = false, topic = "" } = {}) {
    closePopMenu();
    const items = bookmarksForEntry(entryId);
    if (!items.length) return;
    const primary = items.find((b) => b.selection_mode === "full") || items[0];
    const menu = popMenu = document.createElement("div");
    menu.className = "menu bm-pop";
    menu.setAttribute("role", "menu");
    menu._touchClose = closePopMenu;
    menu._closeOnScroll = true;
    menu.innerHTML = [
      !hasFullForEntry(entryId) ? `<button type="button" role="menuitem" data-pop="save-full">${esc(L("saveFull", null, "存整条消息"))}</button>` : "",
      `<button type="button" role="menuitem" data-pop="view"><span>${esc(L("viewInList", null, "在书签里查看"))}</span>${items.length > 1 ? `<span class="bm-pop-sub">${esc(L("countSub", { n: items.length }, `${items.length} 条`))}</span>` : ""}</button>`,
      `<button type="button" role="menuitem" data-pop="edit">${esc(L("edit", null, "编辑标题与标签"))}</button>`,
      `<hr>`,
      `<button type="button" role="menuitem" class="danger" data-pop="remove">${esc(L("remove", null, "取消书签"))}</button>`,
    ].filter(Boolean).join("");
    document.body.append(menu);
    const r = anchorBtn.getBoundingClientRect();
    const mw = menu.offsetWidth || 180, mh = menu.offsetHeight || 140;
    const left = Math.max(8, Math.min(r.left, innerWidth - mw - 8));
    const top = r.bottom + mh + 10 <= innerHeight ? r.bottom + 6 : Math.max(8, r.top - mh - 6);
    menu.style.left = left + "px";
    menu.style.top = top + "px";
    if (focus) menu.querySelector("button")?.focus({ preventScroll: true });

    menu.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape") { closePopMenu(); anchorBtn.focus({ preventScroll: true }); ev.stopPropagation(); }
    });
    menu.addEventListener("click", async (ev) => {
      const b = ev.target.closest("button[data-pop]");
      if (!b) return;
      const act = b.dataset.pop;
      closePopMenu();
      if (act === "save-full") {
        await createBookmark({ entryId, topic, selectionMode: "full" });
      } else if (act === "view") {
        openBookmarksPanel({ entryFilter: items.length > 1 ? entryId : "" });
      } else if (act === "edit") {
        openEditSheet(primary);
      } else if (act === "remove") {
        await removeBookmark(primary);
      }
    });
  }

  function openRowMoreMenu(item, anchorBtn) {
    closePopMenu();
    const st = effectiveSourceStatus(item);
    const jumpLabel = st === "archived"
      ? L("viewArchive", null, "在归档里查看")
      : L("jump", null, "跳回原处");
    const jumpDisabled = st === "missing";
    const menu = popMenu = document.createElement("div");
    menu.className = "menu bm-pop";
    menu.setAttribute("role", "menu");
    menu._touchClose = closePopMenu;
    menu._closeOnScroll = true;
    menu.innerHTML = [
      `<button type="button" role="menuitem" data-row-pop="jump"${jumpDisabled ? ` disabled title="${esc(L("sourceMissing", null, "原消息已不在当前对话里"))}"` : ""}>${esc(jumpLabel)}</button>`,
      `<button type="button" role="menuitem" data-row-pop="pin">${esc(item.pinned ? L("unpin", null, "取消置顶") : L("pin", null, "置顶"))}</button>`,
      `<button type="button" role="menuitem" data-row-pop="edit">${esc(L("edit", null, "编辑标题与标签"))}</button>`,
      `<hr>`,
      `<button type="button" role="menuitem" class="danger" data-row-pop="remove">${esc(L("delete", null, "删除书签"))}</button>`,
    ].join("");
    document.body.append(menu);
    const r = anchorBtn.getBoundingClientRect();
    const mw = menu.offsetWidth || 176, mh = menu.offsetHeight || 160;
    const left = Math.max(8, Math.min(r.right - mw, innerWidth - mw - 8));
    const top = r.bottom + mh + 10 <= innerHeight ? r.bottom + 6 : Math.max(8, r.top - mh - 6);
    menu.style.left = left + "px";
    menu.style.top = top + "px";
    menu.addEventListener("click", async (ev) => {
      const b = ev.target.closest("button[data-row-pop]");
      if (!b || b.disabled) return;
      const act = b.dataset.rowPop;
      closePopMenu();
      if (act === "jump") await jumpToBookmark(item);
      else if (act === "pin") await toggleBookmarkPin(item);
      else if (act === "edit") openEditSheet(item);
      else if (act === "remove") await removeBookmark(item);
    });
  }

  document.addEventListener("pointerdown", (ev) => {
    if (popMenu && !popMenu.contains(ev.target) && !ev.target.closest?.(".bm-btn[data-bm-entry]") && !ev.target.closest?.("[data-bm-more]")) {
      closePopMenu();
    }
  }, true);

  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && popMenu) {
      ev.preventDefault();
      closePopMenu();
    }
  });

  document.addEventListener("click", (ev) => {
    const btn = ev.target.closest?.(".bm-btn[data-bm-entry]");
    if (!btn) return;
    ev.preventDefault();
    ev.stopPropagation();
    const entryId = btn.dataset.bmEntry;
    const sel = window.getSelection?.();
    const msg = btn.closest(".msg") || btn.closest(".mine")?.querySelector(".msg");
    const topicHint = btn.closest("#run-thread") ? (shared.topicReaderName || "") : "";
    if (sel && !sel.isCollapsed && msg && msg.contains(sel.anchorNode) && sel.toString().trim()) {
      const text = sel.toString().trim();
      sel.removeAllRanges();
      void createBookmark({ entryId, content: text, topic: topicHint, selectionMode: "excerpt", anchor: text.slice(0, 60) });
      return;
    }
    if (bookmarksForEntry(entryId).length) {
      openMsgBookmarkMenu(entryId, btn, { focus: ev.detail === 0, topic: topicHint });
    } else {
      void createBookmark({ entryId, topic: topicHint, selectionMode: "full" });
    }
  }, true);

  // ─── 4. #task-panel 第 5 页签「书签」渲染、筛选栏与页签栏溢出同步 ───
  const BM_EXCERPT_LIMIT = 320;
  function bookmarkExcerpt(b, q) {
    const full = typeof B.plainOf === "function" ? B.plainOf(b) : B.plain(b.content);
    if (full.length <= BM_EXCERPT_LIMIT) return full;
    const rawQ = String(q || "").trim().toLowerCase();
    if (rawQ) {
      const terms = rawQ.split(/\s+/).filter(Boolean);
      const lower = full.toLowerCase();
      let hit = -1;
      for (const term of terms) {
        const idx = lower.indexOf(term);
        if (idx >= 0 && (hit < 0 || idx < hit)) hit = idx;
      }
      if (hit >= BM_EXCERPT_LIMIT - 60) {
        const start = Math.max(0, hit - 60);
        const end = Math.min(full.length, start + BM_EXCERPT_LIMIT);
        return (start > 0 ? "…" : "") + full.slice(start, end) + (end < full.length ? "…" : "");
      }
    }
    return full.slice(0, BM_EXCERPT_LIMIT) + "…";
  }

  function bookmarksPanelParts() {
    const all = B.sort(bookmarks);
    const pinnedCount = all.filter((b) => b.pinned).length;
    const topicCounts = new Map();
    const tagCounts = new Map();
    for (const b of all) {
      if (b.source_topic) topicCounts.set(b.source_topic, (topicCounts.get(b.source_topic) || 0) + 1);
      for (const tg of b.tags || []) tagCounts.set(tg, (tagCounts.get(tg) || 0) + 1);
    }
    const items = B.filter(all, bmFilter);
    const allActive = !bmFilter.pinned && !bmFilter.topic && !bmFilter.tag;

    const chips = [
      `<button type="button" class="inbox-chip${allActive ? " on" : ""}" data-bm-f="all" data-inbox-sub="all"${allActive ? ' aria-current="true"' : ""}><span>${esc(L("all", null, "全部"))}</span><span class="inbox-nav-n">${all.length}</span></button>`,
      `<button type="button" class="inbox-chip${bmFilter.pinned ? " on" : ""}" data-bm-f="pinned" data-inbox-sub="pinned"${bmFilter.pinned ? ' aria-current="true"' : ""}>${ico("arrow-up-to-line")}<span>${esc(L("pinned", null, "置顶"))}</span>${pinnedCount ? `<span class="inbox-nav-n">${pinnedCount}</span>` : ""}</button>`,
      ...[...topicCounts.entries()].map(([name, cnt]) => {
        const on = bmFilter.topic === name;
        return `<button type="button" class="inbox-chip${on ? " on" : ""}" data-bm-f="topic" data-bm-v="${esc(name)}" data-inbox-sub="topic:${esc(name)}"${on ? ' aria-current="true"' : ""}><span class="pt-dot" style="${topicColorVar(name)}"></span><span>${esc(name)}</span><span class="inbox-nav-n">${cnt}</span></button>`;
      }),
      ...[...tagCounts.entries()].slice(0, 6).map(([name, cnt]) => {
        const on = bmFilter.tag === name;
        return `<button type="button" class="inbox-chip${on ? " on" : ""}" data-bm-f="tag" data-bm-v="${esc(name)}" data-inbox-sub="tag:${esc(name)}"${on ? ' aria-current="true"' : ""}><span>#${esc(name)}</span><span class="inbox-nav-n">${cnt}</span></button>`;
      }),
    ].join("");

    const backTip = esc(L("filterBack", null, "向左滚动筛选"));
    const fwdTip = esc(L("filterForward", null, "向右滚动筛选"));
    const filterRailInnerHTML = `<button type="button" class="inbox-filter-arrow" data-inbox-filter-arrow="-1" aria-label="${backTip}" data-tip="${backTip}" aria-disabled="true">${ico("chevron-left")}</button>
      <div class="inbox-chips" role="toolbar" aria-label="${esc(L("filterBarAria", null, "书签筛选"))}">${chips}</div>
      <button type="button" class="inbox-filter-arrow" data-inbox-filter-arrow="1" aria-label="${fwdTip}" data-tip="${fwdTip}" aria-disabled="true">${ico("chevron-right")}</button>`;
    const filterRail = `<div class="inbox-filter-rail" data-inbox-filters="bookmarks">
      ${filterRailInnerHTML}
    </div>`;

    const entryBanner = bmFilter.entry
      ? `<div class="bm-entry-banner"><span>${esc(L("entryBanner", { n: items.length }, `当前仅看该消息下的 ${items.length} 条书签`))}</span><button type="button" class="btn small" data-bm-clear-entry>${esc(L("viewAll", null, "查看全部"))}</button></div>`
      : "";

    const rows = items.length
      ? `<div class="bm-list">${items.map((b) => {
          const when = b.created_at ? (shared.sepTime?.(b.created_at) || "") : "";
          const fullWhen = b.created_at ? (shared.fullTime?.(b.created_at) || "") : "";
          const excerpt = bookmarkExcerpt(b, bmFilter.q);
          const isExcerpt = b.selection_mode === "excerpt";
          const st = effectiveSourceStatus(b);
          const jumpMissing = st === "missing";
          const jumpTitle = jumpMissing
            ? L("sourceMissing", null, "原消息已不在当前对话里")
            : st === "archived"
              ? L("viewArchive", null, "在归档里查看")
              : L("jump", null, "跳回原处");
          const queryDisabled = !b.source_query_entry_id || b.source_query_status === "missing";
          const srcQ = b.source_query
            ? `<button type="button" class="bm-src-q" data-bm-jump-query="${esc(b.id)}"${queryDisabled ? " disabled" : ""} title="${esc(b.source_query)}"><span class="bm-src-q-who">${esc(L("asked", { who: L("you", null, "你") }, "你问"))}</span><span class="bm-src-q-text">${highlight(b.source_query, bmFilter.q)}</span></button>`
            : "";
          const topicPill = b.source_topic
            ? `<button type="button" class="ptx-pill bm-topic-btn" style="${topicColorVar(b.source_topic)}" data-bm-f="topic" data-bm-v="${esc(b.source_topic)}" title="${esc(L("byTopic", null, "按话题筛选"))}"><span class="pt-dot"></span><span>${esc(b.source_topic)}</span></button>`
            : "";
          const tagsHTML = (b.tags || []).map((tg) =>
            `<button type="button" class="bm-tag-btn" data-bm-f="tag" data-bm-v="${esc(tg)}" title="${esc(L("byTag", null, "按标签筛选"))}">#${esc(tg)}</button>`
          ).join("");
          return `<article class="tp-item bm-item" data-bm-id="${esc(b.id)}">
            <div class="bm-row-head">
              ${b.pinned ? `<span class="bm-top-mark" title="${esc(L("pinnedTitle", null, "已置顶"))}">${ico("arrow-up-to-line")}</span>` : ""}
              <button type="button" class="bm-title-btn" data-bm-open="${esc(b.id)}" title="${esc(L("open", null, "打开书签全文"))}">${highlight(b.title, bmFilter.q)}</button>
              ${isExcerpt ? `<span class="pill plain">${esc(L("excerpt", null, "摘录"))}</span>` : ""}
              <time class="bm-time" title="${esc(fullWhen)}">${esc(when)}</time>
            </div>
            <p class="bm-excerpt">${highlight(excerpt, bmFilter.q)}</p>
            ${srcQ}
            <div class="bm-foot">
              <div class="bm-meta-left">${topicPill}${tagsHTML}</div>
              <div class="bm-row-acts">
                <button type="button" class="bm-act${b.pinned ? " is-pinned" : ""}" data-bm-pin="${esc(b.id)}" aria-pressed="${b.pinned}" title="${esc(b.pinned ? L("unpin", null, "取消置顶") : L("pin", null, "置顶"))}" aria-label="${esc(b.pinned ? L("unpin", null, "取消置顶") : L("pin", null, "置顶"))}">${ico("arrow-up-to-line")}</button>
                <button type="button" class="bm-act" data-bm-edit="${esc(b.id)}" title="${esc(L("edit", null, "编辑标题与标签"))}" aria-label="${esc(L("edit", null, "编辑标题与标签"))}">${ico("pencil")}</button>
                <button type="button" class="bm-act" data-bm-jump="${esc(b.id)}"${jumpMissing ? " disabled" : ""} title="${esc(jumpTitle)}" aria-label="${esc(jumpTitle)}">${ico(st === "archived" ? "archive" : "arrow-up-right")}</button>
                <button type="button" class="bm-act bm-act-del" data-bm-del="${esc(b.id)}" title="${esc(L("delete", null, "删除书签"))}" aria-label="${esc(L("delete", null, "删除书签"))}">${ico("trash-2")}</button>
              </div>
              <button type="button" class="bm-more-btn" data-bm-more="${esc(b.id)}" title="${esc(L("more", null, "更多操作"))}" aria-label="${esc(L("more", null, "更多操作"))}">${ico("ellipsis")}</button>
            </div>
          </article>`;
        }).join("")}</div>`
      : `<div class="empty-row with-ico bm-empty">${ico("bookmark")}<strong>${esc(all.length ? L("emptyNoMatch", null, "没有匹配的书签") : L("emptyNone", null, "还没有书签"))}</strong><p>${esc(all.length ? L("emptyNoMatchSub", null, "试试切换筛选条件或清空关键词。") : L("emptyNoneSub", null, "在对话里点消息下方的书签图标，或划选一段文字存为书签。"))}</p></div>`;

    const resultsInnerHTML = `${entryBanner}${rows}`;
    const html = `<div class="bm-panel-tools">
      <div class="inbox-search-actions">
        <label class="inbox-search bm-search input-group">
          ${ico("search")}
          <input type="search" id="bm-panel-q" value="${esc(bmFilter.q)}" placeholder="${esc(L("filterPh", null, "筛选书签、提问或标签…"))}" aria-label="${esc(L("filterAria", null, "筛选书签"))}" autocomplete="off">
          <button type="button" class="inbox-search-clr" data-bm-q-clear aria-label="${esc(L("clearFilter", null, "清空筛选"))}" title="${esc(L("clearFilter", null, "清空筛选"))}"${bmFilter.q ? "" : " hidden"}>${ico("x")}</button>
        </label>
      </div>
      ${filterRail}
    </div><div class="bm-results" data-bm-results>${resultsInnerHTML}</div>`;
    return { filterRailInnerHTML, resultsInnerHTML, html };
  }

  function patchBookmarkPanel(panel = taskPanel, prebuiltParts = null) {
    if (!panel || panel.hidden) return false;
    const results = panel.querySelector("[data-bm-results]");
    const input = panel.querySelector("#bm-panel-q");
    if (!results || !input) return false;
    if (!bmComposing && input.value !== bmFilter.q) input.value = bmFilter.q;
    const parts = prebuiltParts || bookmarksPanelParts();
    if (results.innerHTML !== parts.resultsInnerHTML) results.innerHTML = parts.resultsInnerHTML;
    const clearBtn = panel.querySelector("[data-bm-q-clear]");
    if (clearBtn) clearBtn.hidden = !bmFilter.q;
    const curRail = panel.querySelector("[data-inbox-filters='bookmarks']");
    if (curRail && curRail.innerHTML !== parts.filterRailInnerHTML) {
      railScrollState = bmFilterRail?.capture();
      curRail.innerHTML = parts.filterRailInnerHTML;
      bmFilterRail?.mount(railScrollState);
      railScrollState = null;
    }
    return true;
  }

  function taskBookmarks(opts) {
    if (!loaded && shared.taskAuthenticated && !loadPromise) void loadBookmarks(false);
    const count = bookmarks.length;
    if (opts?.countOnly) return { count, html: "" };
    const parts = bookmarksPanelParts();
    return { count, html: parts.html, parts };
  }

  const taskPanel = (0, shared.$)("#task-panel");
  const bmFilterRail = taskPanel && globalThis.duomuInboxFilters?.bind
    ? globalThis.duomuInboxFilters.bind(taskPanel, shared.narrow)
    : null;

  // 页签行放不下时，按收件箱筛选栏的同一套属性显示箭头与边缘渐隐，并把选中页签滚进视野。
  // P2-3 收口：把 .seg 右侧 padding 计入滚入偏移，且采用 4px 容差，避免最右端残留 3px 可点态。
  function syncTabRail({ reveal = false } = {}) {
    const rail = taskPanel?.querySelector(".bm-tab-rail");
    const seg = rail?.querySelector(".seg");
    if (!seg || !seg.clientWidth) return;
    const rawMax = seg.scrollWidth - seg.clientWidth;
    rail.toggleAttribute("data-overflow", rawMax > 4);
    const max = Math.max(0, seg.scrollWidth - seg.clientWidth);
    if (reveal) {
      const on = seg.querySelector("button.on");
      if (on) {
        const cs = getComputedStyle(seg);
        const padL = parseFloat(cs.paddingLeft) || 0;
        const padR = parseFloat(cs.paddingRight) || 0;
        const v = seg.getBoundingClientRect(), r = on.getBoundingClientRect();
        if (r.right + padR > v.right) {
          seg.scrollLeft = Math.min(max, Math.ceil(seg.scrollLeft + (r.right + padR - v.right)));
        } else if (r.left - padL < v.left) {
          seg.scrollLeft = Math.max(0, Math.floor(seg.scrollLeft + (r.left - padL - v.left)));
        }
      }
    }
    const back = seg.scrollLeft > 4;
    const fwd = seg.scrollLeft < max - 4;
    rail.toggleAttribute("data-overflow-left", max > 4 && back);
    rail.toggleAttribute("data-overflow-right", max > 4 && fwd);
    for (const a of rail.querySelectorAll("[data-bm-tabs-arrow]")) {
      a.setAttribute("aria-disabled", String(a.dataset.bmTabsArrow === "-1" ? !back : !fwd));
    }
  }

  function syncBookmarkTabUI(panel, { revealTab = false } = {}) {
    if (!panel || panel.hidden) return;
    if (panel.querySelector("[data-inbox-filters='bookmarks']")) {
      bmFilterRail?.mount(railScrollState);
      railScrollState = null;
    }
    syncTabRail({ reveal: revealTab });
  }

  function openBookmarksPanel({ entryFilter = "", focusId = "" } = {}) {
    bmFilter.entry = entryFilter || "";
    if (entryFilter) {
      bmComposing = false;
      bmFilter.q = "";
      bmFilter.pinned = false;
      bmFilter.topic = "";
      bmFilter.tag = "";
    }
    if (taskPanel?.hidden) {
      shared.toggleTaskPanel?.(true, { tab: "bookmarks" });
    } else {
      shared.selectTaskTab?.("bookmarks");
    }
    shared.renderTaskPanel?.();
    if (focusId) {
      const row = taskPanel?.querySelector(`.bm-item[data-bm-id="${CSS.escape(focusId)}"]`);
      row?.scrollIntoView({ block: "nearest" });
    }
  }

  if (taskPanel) {
    taskPanel.addEventListener("scroll", (ev) => {
      if (ev.target.matches?.(".bm-tab-rail .seg")) syncTabRail();
    }, true);
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(() => syncTabRail()).observe(taskPanel);
    }
    globalThis.DuomuI18n?.onChange?.(() => {
      requestAnimationFrame(() => syncTabRail({ reveal: true }));
    });
    taskPanel.addEventListener("click", (ev) => {
      const arrow = ev.target.closest?.("[data-bm-tabs-arrow]");
      if (arrow) {
        ev.stopPropagation();
        if (arrow.getAttribute("aria-disabled") === "true") return;
        const seg = arrow.closest(".bm-tab-rail")?.querySelector(".seg");
        const instant = typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;
        seg?.scrollBy({ left: Number(arrow.dataset.bmTabsArrow) * Math.round(seg.clientWidth * 0.72), behavior: instant ? "instant" : "smooth" });
        return;
      }
      const clearQ = ev.target.closest?.("[data-bm-q-clear]");
      if (clearQ) {
        ev.stopPropagation();
        railScrollState = bmFilterRail?.capture();
        bmComposing = false;
        bmFilter.q = "";
        shared.renderTaskPanel?.();
        taskPanel.querySelector("#bm-panel-q")?.focus({ preventScroll: true });
        return;
      }
      const clearEntry = ev.target.closest?.("[data-bm-clear-entry]");
      if (clearEntry) {
        ev.stopPropagation();
        railScrollState = bmFilterRail?.capture();
        bmFilter.entry = "";
        shared.renderTaskPanel?.();
        return;
      }
      const fBtn = ev.target.closest?.("[data-bm-f]");
      if (fBtn) {
        ev.stopPropagation();
        railScrollState = bmFilterRail?.capture();
        const kind = fBtn.dataset.bmF, val = fBtn.dataset.bmV || "";
        if (kind === "all") { bmFilter.pinned = false; bmFilter.topic = ""; bmFilter.tag = ""; }
        else if (kind === "pinned") { bmFilter.pinned = !bmFilter.pinned; }
        else if (kind === "topic") { bmFilter.topic = bmFilter.topic === val ? "" : val; bmFilter.tag = ""; }
        else if (kind === "tag") { bmFilter.tag = bmFilter.tag === val ? "" : val; bmFilter.topic = ""; }
        shared.renderTaskPanel?.();
        return;
      }
      const pinBtn = ev.target.closest?.("[data-bm-pin]");
      if (pinBtn) {
        ev.stopPropagation();
        const item = bookmarks.find((b) => b.id === pinBtn.dataset.bmPin);
        if (item) void toggleBookmarkPin(item);
        return;
      }
      const delBtn = ev.target.closest?.("[data-bm-del]");
      if (delBtn) {
        ev.stopPropagation();
        const item = bookmarks.find((b) => b.id === delBtn.dataset.bmDel);
        if (item) void removeBookmark(item);
        return;
      }
      const openBtn = ev.target.closest?.("[data-bm-open]");
      if (openBtn) {
        ev.stopPropagation();
        const item = bookmarks.find((b) => b.id === openBtn.dataset.bmOpen);
        if (item) openBookmarkReader(item);
        return;
      }
      const editBtn = ev.target.closest?.("[data-bm-edit]");
      if (editBtn) {
        ev.stopPropagation();
        const item = bookmarks.find((b) => b.id === editBtn.dataset.bmEdit);
        if (item) openEditSheet(item);
        return;
      }
      const jumpQ = ev.target.closest?.("[data-bm-jump-query]");
      if (jumpQ) {
        ev.stopPropagation();
        if (jumpQ.disabled) return;
        const item = bookmarks.find((b) => b.id === jumpQ.dataset.bmJumpQuery);
        if (item?.source_query_entry_id) void jumpToEntryFromBookmark(item.source_query_entry_id, "");
        return;
      }
      const moreBtn = ev.target.closest?.("[data-bm-more]");
      if (moreBtn) {
        ev.stopPropagation();
        const item = bookmarks.find((b) => b.id === moreBtn.dataset.bmMore);
        if (item) openRowMoreMenu(item, moreBtn);
        return;
      }
      const jumpBtn = ev.target.closest?.("[data-bm-jump]");
      if (jumpBtn) {
        ev.stopPropagation();
        if (jumpBtn.disabled) return;
        const item = bookmarks.find((b) => b.id === jumpBtn.dataset.bmJump);
        if (item) void jumpToBookmark(item);
        return;
      }
      const row = ev.target.closest?.(".bm-item[data-bm-id]");
      if (row && !ev.target.closest?.("button, a, input")) {
        ev.stopPropagation();
        const item = bookmarks.find((b) => b.id === row.dataset.bmId);
        if (item) openBookmarkReader(item);
      }
    });

    taskPanel.addEventListener("compositionstart", (ev) => {
      if (ev.target?.id === "bm-panel-q") bmComposing = true;
    });
    taskPanel.addEventListener("compositionend", (ev) => {
      if (ev.target?.id !== "bm-panel-q") return;
      bmComposing = false;
      bmFilter.q = ev.target.value;
      shared.renderTaskPanel?.();
    });
    taskPanel.addEventListener("focusout", (ev) => {
      if (ev.target?.id === "bm-panel-q" && bmComposing) bmComposing = false;
    });
    taskPanel.addEventListener("input", (ev) => {
      if (ev.target?.id !== "bm-panel-q") return;
      if (bmComposing || ev.isComposing) return;
      bmFilter.q = ev.target.value;
      shared.renderTaskPanel?.();
    });
  }

  // ─── 5. 跳回原处高亮（支持失效降级：归档打开话题归档，缺失则打开全文快照） ───
  function clearJumpMarks() {
    for (const t of activeMarkTimers) clearTimeout(t);
    activeMarkTimers = [];
    for (const el of document.querySelectorAll("#super-thread .bm-jump-target")) {
      el.classList.remove("bm-jump-target");
    }
    for (const mark of document.querySelectorAll("mark.bm-jump-mark")) {
      const parent = mark.parentNode;
      if (!parent) continue;
      while (mark.firstChild) parent.insertBefore(mark.firstChild, mark);
      parent.removeChild(mark);
      parent.normalize();
    }
  }

  function highlightExcerptInMsg(msgEl, anchorText) {
    clearJumpMarks();
    const needle = String(anchorText || "").trim();
    if (!msgEl || !needle) return false;
    const body = msgEl.querySelector(".chat-quote-body") || msgEl;
    const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
    const lowNeedle = needle.toLowerCase();
    let node;
    while ((node = walker.nextNode())) {
      if (node.parentElement?.closest?.(".msg-acts, .md-code-bar")) continue;
      const idx = node.nodeValue.toLowerCase().indexOf(lowNeedle);
      if (idx < 0) continue;
      const range = document.createRange();
      range.setStart(node, idx);
      range.setEnd(node, idx + needle.length);
      const mark = document.createElement("mark");
      mark.className = "bm-jump-mark";
      range.surroundContents(mark);
      mark.scrollIntoView({ block: "center", behavior: "instant" });
      activeMarkTimers.push(setTimeout(() => mark.classList.add("is-fading"), 2600));
      activeMarkTimers.push(setTimeout(() => clearJumpMarks(), 3300));
      return true;
    }
    return false;
  }

  async function jumpToEntryFromBookmark(entryId, excerptAnchor = "") {
    if (!entryId) return false;
    if (taskPanel && !taskPanel.hidden && (!shared.taskDock?.pinned || shared.narrow())) {
      shared.toggleTaskPanel?.(false);
    }
    if (shared.narrow() && readerItem) closeBookmarkReader(false);
    await shared.jumpToEntry?.(entryId);
    const target = document.querySelector(`#super-thread .msg[data-id="${CSS.escape(entryId)}"]`);
    if (target) {
      if (excerptAnchor) highlightExcerptInMsg(target, excerptAnchor);
      else clearJumpMarks();
      target.classList.add("bm-jump-target");
      activeMarkTimers.push(setTimeout(() => target.classList.remove("bm-jump-target"), 2400));
      return true;
    }
    return false;
  }

  function openArchivedTopic(topicName) {
    if (!topicName) return false;
    // Reuse app-topic-reader.js [data-pt-open] trigger so archive reading stays unified.
    const tmp = document.createElement("button");
    tmp.type = "button";
    tmp.hidden = true;
    tmp.dataset.ptOpen = topicName;
    document.body.append(tmp);
    tmp.click();
    tmp.remove();
    return true;
  }

  async function jumpToBookmark(item) {
    if (!item) return;
    const st = effectiveSourceStatus(item);
    if (st === "archived" && item.source_topic) {
      if (taskPanel && !taskPanel.hidden && (!shared.taskDock?.pinned || shared.narrow())) {
        shared.toggleTaskPanel?.(false);
      }
      openArchivedTopic(item.source_topic);
      return;
    }
    if (st === "missing" || !item.source_entry_id) {
      openBookmarkReader(item);
      return;
    }
    const anchor = item.selection_mode === "excerpt" ? (item.excerpt_anchor || B.plain(item.content).slice(0, 32)) : "";
    const landed = await jumpToEntryFromBookmark(item.source_entry_id, anchor);
    if (!landed) openBookmarkReader(item);
  }

  // ─── 6. 复用 #run-view 侧栏阅读单条书签全文 ───
  const runPane = (0, shared.$)("#run-view");
  const runBox = (0, shared.$)("#run-thread");
  const runTitle = (0, shared.$)("#run-title");
  const runComposer = (0, shared.$)("#run-composer");
  const lender = shared.lendRunPane?.({
    isOpen: () => !!readerItem,
    dismiss: dismissBookmarkReader,
    close: (handover) => closeBookmarkReader(false, handover),
    sync: syncBookmarkReader,
  });

  let readerIdx = -1, readerShut = -1;
  function openBookmarkReader(item, fromHistory = false) {
    if (!runPane || !runBox || !lender) return;
    const yieldFile = shared.roomFor && !shared.roomFor("run");
    if (yieldFile) shared.closeFilePane?.();
    const taskPopover = taskPanel && !taskPanel.hidden && (!shared.taskDock?.pinned || shared.narrow());
    const panelStep = taskPopover && !!history.state?.taskPanel?.layer;
    if (taskPopover) shared.toggleTaskPanel?.(false);
    if (!fromHistory) {
      lender.stepReader({ kind: "bookmark", id: item.id }, yieldFile, panelStep);
      readerShut = -1;
    }
    readerIdx = history.state?.readerStart ?? shared.navCur;
    lender.yieldRun();
    readerItem = item;
    lender.setWidth();
    runPane.classList.remove("is-topic");
    if (runComposer) runComposer.hidden = true;
    runPane.hidden = false;
    (0, shared.$)("#app")?.classList.add("has-run");
    renderBookmarkReader();
  }

  function dismissBookmarkReader() {
    const index = readerIdx;
    closeBookmarkReader(false);
    if (history.state?.reader?.kind !== "bookmark") { readerShut = index; return; }
    lender.dismissPaneStep(index, () => {
      readerShut = index;
      const st = history.state;
      if (st?.reader?.kind === "bookmark") history.replaceState({ ...st, reader: undefined, readerStart: undefined }, "");
    });
  }

  function syncBookmarkReader(st) {
    if (st?.reader?.kind !== "bookmark") return false;
    if ((st.readerStart ?? shared.navCur) === readerShut) {
      history.replaceState({ ...st, reader: undefined, readerStart: undefined, closedPane: true }, "");
      return false;
    }
    const item = bookmarks.find((b) => b.id === st.reader.id);
    if (!item) return false;
    if (readerItem?.id !== item.id) openBookmarkReader(item, true);
    readerIdx = st.readerStart ?? readerIdx;
    return true;
  }

  function closeBookmarkReader(restorePanel = false, handover = false) {
    if (!readerItem) return;
    readerItem = null;
    if (runComposer) runComposer.hidden = false;
    if (handover) return;
    if (runPane) runPane.hidden = true;
    (0, shared.$)("#app")?.classList.remove("has-run");
    if (restorePanel) openBookmarksPanel();
  }

  function renderBookmarkReader() {
    if (!readerItem || !runBox || !runTitle) return;
    const b = bookmarks.find((x) => x.id === readerItem.id);
    if (!b) { closeBookmarkReader(false); return; }
    readerItem = b;
    runTitle.innerHTML = `${ico("bookmark")}<span>${esc(b.title)}</span>`;
    const when = b.created_at ? (shared.fullTime?.(b.created_at) || shared.sepTime?.(b.created_at) || "") : "";
    const roleText = b.source_role === "user" ? L("roleUser", null, "你的消息") : L("roleDuomu", null, "Duomu 回复");
    const modeText = b.selection_mode === "excerpt" ? L("modeExcerpt", null, "划词摘录") : L("modeFull", null, "整条消息");
    const topicPill = b.source_topic
      ? `<span class="ptx-pill" style="${topicColorVar(b.source_topic)}"><span class="pt-dot"></span><span>${esc(b.source_topic)}</span></span>`
      : "";
    const tags = (b.tags || []).map((tg) => `<span class="pill plain">#${esc(tg)}</span>`).join("");
    const bodyHTML = shared.md ? shared.md(b.content, { rich: true, copyCode: true }) : `<p>${esc(b.content)}</p>`;
    const st = effectiveSourceStatus(b);
    const jumpDisabled = st === "missing";
    const jumpLabel = st === "archived"
      ? L("viewArchive", null, "在归档里查看")
      : L("jump", null, "跳回原处");
    const jumpIcon = st === "archived" ? "archive" : "arrow-up-right";
    const canJumpQuery = b.source_query_entry_id && b.source_query_status !== "missing";
    runBox.innerHTML = `<div class="bm-reader">
      <div class="bm-reader-meta">
        ${topicPill}
        <span>${esc(roleText)} · ${esc(modeText)}</span>
        ${when ? `<span>· ${esc(when)}</span>` : ""}
        ${tags}
      </div>
      ${b.source_query ? `<section class="bm-reader-section">
        <div class="bm-reader-section-head">
          <strong>${esc(L("sourceQueryHead", { who: L("you", null, "你") }, "来源提问（你）"))}</strong>
          ${canJumpQuery ? `<button type="button" class="pt-link" data-bm-r-jumpq>${esc(L("jumpQuery", null, "跳回原提问"))}</button>` : ""}
        </div>
        <p class="bm-reader-section-body">${esc(b.source_query)}</p>
      </section>` : ""}
      ${b.note ? `<section class="bm-reader-section">
        <div class="bm-reader-section-head"><strong>${esc(L("noteHead", null, "备注"))}</strong></div>
        <p class="bm-reader-section-body is-note">${esc(b.note)}</p>
      </section>` : ""}
      <div class="bm-reader-body">${bodyHTML}</div>
      ${jumpDisabled ? `<p class="bm-reader-degraded">${esc(L("sourceMissing", null, "原消息已不在当前对话里"))}</p>` : ""}
      <div class="bm-reader-acts">
        <button type="button" class="btn small primary" data-bm-r-jump${jumpDisabled ? " disabled aria-disabled=\"true\"" : ""}>${ico(jumpIcon)}<span>${esc(jumpLabel)}</span></button>
        <button type="button" class="btn small" data-bm-r-copy>${ico("copy")}<span>${esc(L("copyOriginal", null, "复制原话"))}</span></button>
        <button type="button" class="btn small${b.pinned ? " bm-pin-active" : ""}" data-bm-r-pin aria-pressed="${b.pinned}">${ico("arrow-up-to-line")}<span>${esc(b.pinned ? L("pinnedTitle", null, "已置顶") : L("pin", null, "置顶"))}</span></button>
        <button type="button" class="btn small ghost" data-bm-r-edit>${ico("pencil")}<span>${esc(L("editShort", null, "编辑"))}</span></button>
        <button type="button" class="btn small danger bm-del-btn" data-bm-r-del>${ico("trash-2")}<span>${esc(L("deleteShort", null, "删除"))}</span></button>
      </div>
    </div>`;
  }

  runPane?.addEventListener("click", async (ev) => {
    if (!readerItem) return;
    const jumpBtn = ev.target.closest?.("[data-bm-r-jump]");
    if (jumpBtn) {
      if (!jumpBtn.disabled) await jumpToBookmark(readerItem);
      return;
    }
    if (ev.target.closest?.("[data-bm-r-jumpq]")) {
      await jumpToEntryFromBookmark(readerItem.source_query_entry_id, "");
      return;
    }
    if (ev.target.closest?.("[data-bm-r-copy]")) {
      const ok = await shared.copyText?.(readerItem.content);
      (0, shared.toast)(ok ? L("toastCopied", null, "已复制原话") : L("toastCopyFail", null, "复制失败"), ok ? "" : "attn");
      return;
    }
    if (ev.target.closest?.("[data-bm-r-pin]")) { await toggleBookmarkPin(readerItem); return; }
    if (ev.target.closest?.("[data-bm-r-edit]")) { openEditSheet(readerItem); return; }
    if (ev.target.closest?.("[data-bm-r-del]")) { await removeBookmark(readerItem); return; }
  });

  // ─── 7. 编辑书签弹层（dialog.sheet；来源提问只读；标签快选复用 .inbox-chip） ───
  function openEditSheet(item) {
    editDialog?.close();
    const allTags = [...new Set(bookmarks.flatMap((b) => b.tags || []))].slice(0, 8);
    const dlg = editDialog = document.createElement("dialog");
    dlg.className = "sheet";
    dlg.id = "bm-edit-sheet";
    dlg.setAttribute("aria-labelledby", "bm-edit-title");
    const closeLabel = commonTx("common.close", "关闭");
    const cancelLabel = commonTx("common.cancel", "取消");
    const saveLabel = commonTx("common.save", "保存");
    dlg.innerHTML = `<form method="dialog" novalidate>
      <header class="sheet-head">
        <h3 id="bm-edit-title">${esc(L("editTitle", null, "编辑书签"))}</h3>
        <button type="button" class="icon-btn" data-bm-edit-cancel aria-label="${esc(closeLabel)}" title="${esc(closeLabel)}">${ico("x")}</button>
      </header>
      <div class="sheet-body">
        <div class="field">
          <label for="bm-ed-title">${esc(L("fieldTitle", null, "标题"))}</label>
          <input id="bm-ed-title" name="title" required value="${esc(item.title)}" autocomplete="off">
        </div>
        <div class="field">
          <label for="bm-ed-tags">${esc(L("fieldTags", null, "标签"))} <span class="muted">${esc(L("fieldTagsHint", null, "逗号或空格分隔"))}</span></label>
          <input id="bm-ed-tags" name="tags" value="${esc((item.tags || []).join(", "))}" placeholder="${esc(L("fieldTagsPh", null, "例如：sql, 排查, 发布"))}" autocomplete="off">
          ${allTags.length ? `<div class="bm-tag-picks">${allTags.map((tg) =>
            `<button type="button" class="inbox-chip${(item.tags || []).includes(tg) ? " on" : ""}" data-pick-tag="${esc(tg)}" aria-pressed="${(item.tags || []).includes(tg)}">#${esc(tg)}</button>`
          ).join("")}</div>` : ""}
        </div>
        <div class="field">
          <label for="bm-ed-note">${esc(L("fieldNote", null, "备注"))} <span class="muted">${esc(L("fieldNoteHint", null, "可选"))}</span></label>
          <textarea id="bm-ed-note" name="note" rows="2" placeholder="${esc(L("fieldNotePh", null, "记一句背景或下次怎么用…"))}">${esc(item.note || "")}</textarea>
        </div>
        ${item.source_query ? `<div class="field">
          <label>${esc(L("fieldQuery", null, "来源提问"))} <span class="muted">${esc(L("fieldQueryHint", null, "自动记录，用于跳回原提问（只读）"))}</span></label>
          <p class="bm-readonly-query">${esc(L("asked", { who: L("you", null, "你") }, "你问"))}：${esc(item.source_query)}</p>
        </div>` : ""}
      </div>
      <footer class="sheet-foot">
        <button type="button" class="btn" data-bm-edit-cancel>${esc(cancelLabel)}</button>
        <button type="submit" class="btn primary">${esc(saveLabel)}</button>
      </footer>
    </form>`;
    document.body.append(dlg);
    const form = dlg.querySelector("form");
    const tagsInput = form.elements.tags;
    const submitBtn = form.querySelector('button[type="submit"]');
    const syncPicks = () => {
      const cur = new Set(B.parseTagsInput(tagsInput.value));
      for (const p of dlg.querySelectorAll("[data-pick-tag]")) {
        const has = cur.has(p.dataset.pickTag);
        p.setAttribute("aria-pressed", String(has));
        p.classList.toggle("on", has);
      }
    };
    dlg.addEventListener("click", (ev) => {
      if (ev.target.closest?.("[data-bm-edit-cancel]")) { dlg.close(); return; }
      const pick = ev.target.closest?.("[data-pick-tag]");
      if (pick) {
        const cur = new Set(B.parseTagsInput(tagsInput.value)), name = pick.dataset.pickTag;
        if (cur.has(name)) cur.delete(name); else cur.add(name);
        tagsInput.value = [...cur].join(", ");
        tagsInput.dispatchEvent(new Event("input", { bubbles: true }));
      }
    });
    tagsInput.addEventListener("input", syncPicks);
    form.addEventListener("submit", async (ev) => {
      ev.preventDefault();
      if (submitBtn?.disabled) return;
      const title = form.elements.title.value.trim();
      if (!title) {
        (0, shared.toast)(L("toastTitleEmpty", null, "标题不能为空"), "attn");
        form.elements.title.focus();
        return;
      }
      const tags = B.parseTagsInput(tagsInput.value);
      const note = form.elements.note.value.trim();
      if (submitBtn) { submitBtn.disabled = true; (0, shared.busy)(submitBtn, true); }
      try {
        const res = await (0, shared.api)("/api/super/bookmarks/" + encodeURIComponent(item.id), {
          hub: false,
          body: { title, tags, note },
        });
        if (res?.item) upsertLocal(res.item);
        dlg.close();
        syncAllBookmarkUI();
        (0, shared.toast)(L("toastUpdated", null, "已保存书签修改"));
      } catch (err) {
        (0, shared.toast)(err?.message || L("toastSaveFail", null, "保存书签失败"), "attn");
      } finally {
        if (submitBtn) { submitBtn.disabled = false; (0, shared.busy)(submitBtn, false); }
      }
    });
    dlg.addEventListener("close", () => { dlg.remove(); if (editDialog === dlg) editDialog = null; });
    dlg.showModal();
  }

  // ─── 8. Cmd+K 搜索助手 ───
  function parseBookmarkSearchQuery(rawQ) {
    return B.parseSearchQuery(rawQ);
  }

  function matchBookmarksForSearch(rawQ) {
    return B.matchSearch(bookmarks, rawQ);
  }

  function bookmarkSearchItemHTML(b, q, idAttr, highlightFn = highlight) {
    const when = b.created_at ? (shared.sepTime?.(b.created_at) || "") : "";
    const topicHTML = b.source_topic
      ? `<span class="ss-bm-topic"><span class="pt-dot" style="${topicColorVar(b.source_topic)}"></span><span>${esc(b.source_topic)}</span></span>`
      : "";
    const queryLine = b.source_query
      ? `<div class="ss-bm-query">${topicHTML}${esc(L("asked", { who: L("you", null, "你") }, "你问"))}：${highlightFn(b.source_query, q)}</div>`
      : "";
    return `<button type="button" class="ss-item is-bm" id="${esc(idAttr)}" role="option" aria-selected="false" data-bm-hit="${esc(b.id)}">
      <div class="ss-top">
        <span class="ss-lead ss-bm-lead">
          <span class="pill plain">${ico("bookmark")}<span>${esc(L("badge", null, "书签"))}</span></span>
          ${b.pinned ? `<span class="ss-bm-top" title="${esc(L("pinnedTitle", null, "已置顶"))}">${ico("arrow-up-to-line")}</span>` : ""}
          <span class="ss-bm-title">${highlightFn(b.title, q)}</span>
        </span>
        <span class="ss-bm-when">${topicHTML}${when ? `<span>${esc(when)}</span>` : ""}</span>
      </div>
      <div class="ss-snip">${highlightFn(B.plain(b.content), q)}</div>
      ${queryLine}
    </button>`;
  }

  globalThis.DuomuI18n?.onChange?.(() => {
    syncMsgBookmarkButtons();
    if (readerItem) renderBookmarkReader();
    if (taskPanel && !taskPanel.hidden) shared.renderTaskPanel?.();
  });
});
