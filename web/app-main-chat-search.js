duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get jumpMainSearchHit() { return jumpMainSearchHit; },
    get mainSearchPreviewTarget() { return mainSearchPreviewTarget; },
    get loadMainSearchPreview() { return loadMainSearchPreview; },
    get quoteSearchHit() { return quoteSearchHit; },
    get searchMainChat() { return searchMainChat; },
    get renderMainSearchHits() { return renderMainSearchHits; },
  };

  const taskQuery = globalThis.duomuSearchTaskQuery;
  const recentActiveTaskLimit = 5;
  const recentChatLimit = 10;
  const recentArchivedTaskLimit = 3;
  const highlightSnippet = (text, q) => duomuTranscriptSearchModel.highlightTermsHTML(text || "", q, false, shared.esc);

  const localTaskMatches = (q) => {
    const words = String(q || "").toLowerCase().split(/\s+/).filter(Boolean);
    return shared.sup.workers.flatMap((w) => {
      if (!w.searchable || w.conv) return [];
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
      return hits.sort((a, b) => (+new Date(b.at) || 0) - (+new Date(a.at) || 0));
    }
    return hits;
  };

  async function searchMainChat(q, scope, signal, cursor = "") {
    const bookmarkQuery = shared.parseBookmarkSearchQuery(q);
    const onlyBookmarks = scope === "bookmarks" || bookmarkQuery.onlyBookmark;
    const parsed = taskQuery.parse(onlyBookmarks ? "" : q);
    const bookmarks = shared.matchBookmarksForSearch(q);
    if (onlyBookmarks) {
      const group = !q ? "search.groupAllBookmarks" : "";
      const bookmarkHits = bookmarks.map((bookmark) => ({ bookmark, key: "bookmark:" + bookmark.id, group }));
      return { hits: bookmarkHits, total: bookmarkHits.length };
    }

    const browse = !q;
    const pureStatusFilter = !!parsed.status && !parsed.textQuery;
    const textQ = pureStatusFilter ? "" : q;
    const params = new URLSearchParams({ q: textQ, limit: String(browse ? recentChatLimit : 30), workers: "1" });
    if (browse) params.set("browse", "1");
    if (parsed.status) params.set("task_q", parsed.textQuery);
    if (!browse && cursor) params.set("cursor", cursor);
    let data, error;
    try {
      data = await (0, shared.api)(`/api/super/search?${params}`, { signal });
    } catch (err) {
      if (signal.aborted) throw err;
      error = true;
    }
    const localTasks = localTaskMatches(parsed.textQuery);
    const allTasks = taskHits([...(data?.workers || []), ...localTasks], parsed)
      .map((task) => ({ ...task, key: "task:" + task.href }));
    if (browse) {
      const activeTasks = allTasks
        .filter((task) => !task.history_id)
        .sort((a, b) => (a.bucket === "ended") - (b.bucket === "ended") || (+new Date(b.at) || 0) - (+new Date(a.at) || 0))
        .slice(0, recentActiveTaskLimit)
        .map((task) => ({ ...task, group: "search.groupActiveTasks" }));
      const messages = (data?.results || [])
        .slice(0, recentChatLimit)
        .map((msg) => ({ ...msg, key: "chat:" + msg.id, group: "search.groupRecentChat" }));
      const archivedTasks = allTasks
        .filter((task) => !!task.history_id)
        .slice(0, recentArchivedTaskLimit)
        .map((task) => ({ ...task, group: "search.groupArchivedTasks" }));
      const hits = [...activeTasks, ...messages, ...archivedTasks];
      return { hits, total: hits.length, cursor: "", hasMore: false, error };
    }
    const bookmarkHits = pureStatusFilter
      ? []
      : bookmarks.map((bookmark) => ({ bookmark, key: "bookmark:" + bookmark.id }));
    const messages = (data?.results || []).map((msg) => ({ ...msg, key: "chat:" + msg.id }));
    return {
      hits: [...bookmarkHits, ...allTasks, ...messages],
      total: bookmarkHits.length + allTasks.length + (data?.total ?? messages.length),
      cursor: data?.next_cursor || "", hasMore: !!data?.has_more && !!data?.next_cursor,
      error,
    };
  }

  function renderMainSearchHits(hits, q) {
    const bmParsed = shared.parseBookmarkSearchQuery(q);
    const parsed = taskQuery.parse(q);
    const pureStatusFilter = !!parsed.status && !parsed.textQuery;
    const textQ = pureStatusFilter ? "" : q;
    const taskKindLabel = globalThis.DuomuI18n?.t("search.kindTask") ?? "任务";
    const chatKindLabel = globalThis.DuomuI18n?.t("search.kindChat") ?? "会话";
    const taskBadge = `<span class="pill plain">${(0, shared.ico)("list-checks")}<span>${(0, shared.esc)(taskKindLabel)}</span></span>`;
    const chatBadge = `<span class="pill plain">${(0, shared.ico)("message-square-text")}<span>${(0, shared.esc)(chatKindLabel)}</span></span>`;
    let prevGroup = "";
    return hits.map((h, i) => {
      let heading = "";
      if (h.group && h.group !== prevGroup) {
        prevGroup = h.group;
        heading = shared.searchGroupLabelHTML(h.group);
      }
      if (h.bookmark && shared.bookmarkSearchItemHTML) {
        return heading + shared.bookmarkSearchItemHTML(h.bookmark, bmParsed.cleanQ, `ss-opt-${i}`, highlightSnippet);
      }
      const who = h.role === "user" ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : "Duomu";
      if (h.href) {
        return heading + `<button type="button" class="ss-item is-task" id="ss-opt-${i}" role="option" aria-selected="false">
          <div class="ss-top"><span class="ss-lead">${taskBadge}<span class="ss-who user">${highlightSnippet(h.title, parsed.textQuery)}</span></span><span class="ss-when">${(0, shared.esc)(h.status)}</span></div>
          <div class="ss-snip">${highlightSnippet(h.snippet, parsed.textQuery)}</div>
        </button>`;
      }
      const at = +new Date(h.at) || 0;
      return heading + `<button type="button" class="ss-item is-chat" id="ss-opt-${i}" role="option" aria-selected="false" data-hit-id="${(0, shared.esc)(h.id)}">
        <div class="ss-top"><span class="ss-lead">${chatBadge}<span class="ss-who ${h.role === "user" ? "user" : "collie"}">${who}</span></span><span class="ss-when"${at ? ` title="${(0, shared.esc)((0, shared.fullTime)(at))}"` : ""}>${(0, shared.esc)(at ? (0, shared.sepTime)(at) : "")}</span></div>
        <div class="ss-snip">${highlightSnippet(h.snippet, textQ)}</div>
      </button>`;
    }).join("");
  }

  const you = () => globalThis.DuomuI18n.t("chat.you");
  function mainSearchPreviewTarget(hit) {
    if (hit.bookmark) return { title: hit.bookmark.title };
    if (hit.href) return { title: hit.title };
    return { title: "Duomu" };
  }

  async function loadMainSearchPreview(hit, before, after, signal) {
    if (hit.bookmark) {
      const b = hit.bookmark;
      return { items: [
        ...(b.source_query ? [{ role: "user", who: you(), text: b.source_query }] : []),
        { target: true, role: "assistant", who: b.title, text: b.content },
      ] };
    }
    if (hit.href) {
      const worker = (shared.sup.workers || []).find((w) => w.name === hit.name && (hit.history_id ? w.ended : w.pane_id === hit.pane_id)
        && (!hit.session || !w.session || hit.session === w.session));
      return { items: [{ target: true, role: "assistant", who: hit.status, text: worker?.task || hit.snippet }] };
    }

    const data = await (0, shared.api)("/api/super/earlier?around=" + encodeURIComponent(hit.id), { signal });
    const entries = (data.entries || []).filter((e) => !e.removed);
    const index = entries.findIndex((e) => e.id === hit.id);
    if (index < 0) return { items: [] };
    return {
      more_before: index > before && before < 20,
      more_after: entries.length - index - 1 > after && after < 20,
      items: entries.slice(Math.max(0, index - before), index + after + 1).map((e) => ({
        target: e.id === hit.id, role: e.role === "user" ? "user" : "assistant", who: e.role === "user" ? you() : "Duomu",
        text: e.text || "", at: +new Date(e.at) || 0,
      })),
    };
  }

  function quoteSearchHit(who, text) {
    if (shared.view !== "collie") {
      (0, shared.followHash)("#/collie");
      if (shared.view !== "collie") (0, shared.route)();
    }
    (0, shared.setReply)({ who, text });
  }

  async function jumpMainSearchHit(hit) {
    if (hit.href) { (0, shared.followHash)(hit.href); return; }
    if (hit.bookmark) {
      if (shared.view !== "collie") {
        (0, shared.followHash)("#/collie");
        await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      }
      if (shared.view === "collie") await shared.jumpToBookmark(hit.bookmark);
      return;
    }
    if (shared.view === "collie") await shared.jumpToEntry(hit.id);
    else (0, shared.followHash)("#/collie?entry=" + encodeURIComponent(hit.id));
  }
});
