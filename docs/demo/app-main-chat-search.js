duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get jumpMainSearchHit() { return jumpMainSearchHit; },
    get mainSearchPreviewTarget() { return mainSearchPreviewTarget; },
    get loadMainSearchPreview() { return loadMainSearchPreview; },
    get quoteSearchHit() { return quoteSearchHit; },
    get searchMainChat() { return searchMainChat; },
    get searchMainChatNow() { return searchMainChatNow; },
    get renderMainSearchHits() { return renderMainSearchHits; },
  };

  const taskQuery = globalThis.duomuSearchTaskQuery;
  const browsePageSize = 20;
  const searchPageSize = 30;
  const highlightSnippet = (text, q) => duomuTranscriptSearchModel.highlightTermsHTML(text || "", q, false, shared.esc);

  function parseExactTime(raw) {
    if (typeof raw === "number") {
      if (!Number.isFinite(raw) || raw <= 0) return null;
      const sec = Math.floor(raw / 1000);
      return [sec, Math.round((raw - sec * 1000) * 1_000_000)];
    }
    if (!raw) return null;
    if (globalThis.duomuTime?.parseExact) return globalThis.duomuTime.parseExact(raw);
    const ms = Date.parse(raw);
    if (!Number.isFinite(ms) || ms <= 0) return null;
    const sec = Math.floor(ms / 1000);
    return [sec, (ms - sec * 1000) * 1_000_000];
  }

  function compareExactTime(a, b) {
    const ta = parseExactTime(a), tb = parseExactTime(b);
    if (!ta && !tb) return 0;
    if (!ta) return -1;
    if (!tb) return 1;
    return ta[0] !== tb[0] ? ta[0] - tb[0] : ta[1] - tb[1];
  }

  function parseTimestamp(raw) {
    const exact = parseExactTime(raw);
    return exact ? exact[0] * 1000 + Math.floor(exact[1] / 1_000_000) : 0;
  }

  function latestTime(...values) {
    let best = "";
    for (const v of values) {
      if (!parseExactTime(v)) continue;
      if (!best || compareExactTime(v, best) > 0) best = v;
    }
    return best;
  }

  function hitRawTime(hit) {
    if (!hit) return "";
    if (hit.bookmark) {
      for (const v of [hit.bookmark.created_at, hit.bookmark.updated_at, hit.bookmark.source_at]) {
        if (parseExactTime(v)) return v;
      }
      return "";
    }
    return parseExactTime(hit.at) ? hit.at : "";
  }

  function hitTime(hit) {
    return parseTimestamp(hitRawTime(hit));
  }

  function entrySeq(id) {
    const m = String(id || "").match(/(\d+)$/);
    return m ? Number(m[1]) : 0;
  }

  function hitTieKey(hit) {
    if (!hit) return "";
    if (hit.bookmark) return "bookmark:" + String(hit.bookmark.id || hit.key || "");
    if (hit.href) return "task:" + String(hit.href || hit.key || "");
    const seq = entrySeq(hit.id);
    return "chat:" + String(seq).padStart(16, "0") + ":" + String(hit.id || hit.key || "");
  }

  function compareMainHits(a, b) {
    const diff = compareExactTime(hitRawTime(b), hitRawTime(a));
    if (diff !== 0) return diff;
    const ka = hitTieKey(a), kb = hitTieKey(b);
    return kb > ka ? 1 : kb < ka ? -1 : 0;
  }

  function taskStatusLabel(hit) {
    if (hit.statusKind === "archived") return globalThis.DuomuI18n?.t("search.taskStatusArchived") ?? "已归档";
    if (hit.statusKind === "ended") return globalThis.DuomuI18n?.t("chat.wstate.ended") ?? "已结束";
    if (hit.statusKind === "recovery") return shared.STATUS_LABEL?.[hit.statusCode] || hit.status || "";
    if (hit.statusKind === "open") return globalThis.DuomuI18n?.t("search.taskOpen") ?? "会话打开中";
    return hit.status || "";
  }

  const localTaskMatches = (q, strictProject = "") => {
    const words = String(q || "").toLowerCase().split(/\s+/).filter(Boolean);
    const wantProj = String(strictProject || "").toLowerCase();
    return shared.sup.workers.flatMap((w) => {
      if (!w.searchable || w.conv) return [];
      const live = (0, shared.liveWorkerPane)(w);
      if (!live) return [];
      if (wantProj) {
        const cwd = live.cwd || w.cwd || "";
        const proj = cwd ? String(shared.base?.(shared.repoOf?.(cwd) || cwd) || "").toLowerCase() : "";
        if (proj !== wantProj) return [];
      }
      const label = live.topic || w.name;
      const text = (label + " " + w.name).toLowerCase();
      return words.every((word) => text.includes(word))
        ? [{
          name: w.name,
          title: label,
          at: latestTime(w.created_at, w.report_at, w.busy_since, w.ended_at),
          snippet: w.name,
          pane_id: live.pane_id,
          session: live.session,
        }]
        : [];
    });
  };
  const taskHits = (workers, parsed) => {
    const filter = parsed.status;
    const recent = !filter && !parsed.textQuery;
    const panes = new Map(shared.state.agents.filter((a) => !a.hub).map((a) => [a.pane_id, a]));
    const active = new Map(shared.sup.workers.filter((w) => !w.ended).map((w) => [w.name, w]));
    const seen = new Set();
    return workers.flatMap((w) => {
      const live = panes.get(w.pane_id);
      if (!w.history_id && (!live || live.name !== w.name || (w.session && live.session && w.session !== live.session))) return [];
      const href = w.history_id ? "#/h/" + encodeURIComponent(w.history_id) : "#/p/" + encodeURIComponent(w.pane_id);
      if (seen.has(href)) return [];
      seen.add(href);
      const worker = active.get(w.name), status = worker && (0, shared.workerStatus)(worker, live);
      const ended = w.history_id || worker?.ended;
      let statusKind = "open", statusCode = "";
      if (w.history_id) {
        statusKind = (recent || filter === "history") ? "archived" : "ended";
      } else if ((0, shared.recoveryStatus)(status)) {
        statusKind = "recovery";
        statusCode = status;
      }
      const hit = { ...w, href, statusKind, statusCode, bucket: taskQuery.bucket(status, ended) };
      hit.status = taskStatusLabel(hit);
      return [hit];
    }).filter((task) => taskQuery.matches(filter, task));
  };

  function isChatHit(hit) {
    return !!hit && !hit.href && !hit.bookmark;
  }

  function oldestHit(list) {
    let min = null;
    for (const item of list) {
      if (!min || compareMainHits(item, min) > 0) min = item;
    }
    return min;
  }

  function isBeforeFloor(item, state) {
    return !state.chatHasMore || !state.floorHit || compareMainHits(item, state.floorHit) <= 0;
  }

  function emitMainPage(state, pageSize, group, error) {
    const eligibleNonChat = [];
    const stillHeldNonChat = [];
    for (const item of state.heldNonChat) {
      if (isBeforeFloor(item, state)) eligibleNonChat.push(item);
      else stillHeldNonChat.push(item);
    }
    const candidates = [...state.pendingChat, ...eligibleNonChat].sort(compareMainHits);
    const slice = candidates.slice(0, pageSize);
    const overflow = candidates.slice(pageSize);
    const nextPendingChat = [];
    const overflowNonChat = [];
    for (const item of overflow) {
      if (isChatHit(item)) nextPendingChat.push(item);
      else overflowNonChat.push(item);
    }
    const nextHeldNonChat = [...overflowNonChat, ...stillHeldNonChat].sort(compareMainHits);
    const hits = group ? slice.map((item) => ({ ...item, group })) : slice;
    const hasMore = !!(state.chatHasMore || nextPendingChat.length || nextHeldNonChat.length);
    const nextCursor = hasMore ? {
      ...state,
      pendingChat: nextPendingChat,
      heldNonChat: nextHeldNonChat,
    } : "";
    return {
      hits,
      total: state.nonChatTotal + state.chatTotal,
      cursor: nextCursor,
      hasMore,
      error,
    };
  }

  function bookmarkMatchesStrictProject(bm, strictProject) {
    if (!strictProject) return true;
    const want = String(strictProject).trim().toLowerCase();
    if (!want) return false;
    // Consume only authoritative backend-resolved project attribution so
    // server-side conflicts and missing/removed sources stay excluded.
    return typeof bm?.project === "string" && bm.project.trim().toLowerCase() === want;
  }

  // Bookmarks live in the page, so their search never waits for the hub.
  function searchBookmarks(q, strictProject) {
    const bookmarks = shared.matchBookmarksForSearch(q).filter((bm) => bookmarkMatchesStrictProject(bm, strictProject));
    const group = !q ? "search.groupAllBookmarks" : "";
    const hits = bookmarks.map((bookmark) => ({ bookmark, key: "bookmark:" + bookmark.id, group }));
    return { hits, total: hits.length };
  }

  const strictProjectOf = (scopeOpts) => scopeOpts?.strict && scopeOpts?.project ? String(scopeOpts.project) : "";
  const onlyBookmarks = (q, scope) => scope === "bookmarks" || shared.parseBookmarkSearchQuery(q).onlyBookmark;

  // What the page already holds, in the order the hub's answer will have.
  // Messages carry no project, so a strict search leaves them to the hub.
  function searchMainChatNow(q, scope, scopeOpts = null) {
    const strictProject = strictProjectOf(scopeOpts);
    if (onlyBookmarks(q, scope)) return searchBookmarks(q, strictProject);
    const parsed = taskQuery.parse(q);
    const pageSize = q ? searchPageSize : browsePageSize;
    const chat = strictProject || (parsed.status && !parsed.textQuery) ? [] : shared.searchLocalEntries(q, pageSize);
    // Older matches may still come: hold tasks and bookmarks that belong after them.
    const { hits } = firstMainPage(q, parsed, strictProject, { results: chat, has_more: true, next_cursor: "local" }, false);
    return { hits, total: null };
  }

  async function searchMainChat(q, scope, signal, pageState = "", scopeOpts = null) {
    const strictProject = strictProjectOf(scopeOpts);
    if (onlyBookmarks(q, scope)) return searchBookmarks(q, strictProject);
    const parsed = taskQuery.parse(q);

    const browse = !q;
    const pureStatusFilter = !!parsed.status && !parsed.textQuery;
    const textQ = pureStatusFilter ? "" : q;
    const pageSize = browse ? browsePageSize : searchPageSize;
    const group = browse ? "search.groupRecent" : "";

    if (pageState && typeof pageState === "object") {
      const eligibleCount = pageState.pendingChat.length + pageState.heldNonChat.filter(
        (item) => isBeforeFloor(item, pageState)
      ).length;
      if (!pageState.chatHasMore || eligibleCount >= pageSize) {
        return emitMainPage(pageState, pageSize, group, false);
      }
      const params = new URLSearchParams({ q: textQ, limit: String(pageSize) });
      if (browse) params.set("browse", "1");
      if (pageState.chatCursor) params.set("cursor", pageState.chatCursor);
      if (strictProject) {
        params.set("project", strictProject);
        params.set("strict_project_scope", "1");
      }
      let data;
      try {
        data = await (0, shared.api)(`/api/super/search?${params}`, { signal });
      } catch (err) {
        if (signal.aborted) throw err;
        return {
          hits: [],
          total: pageState.nonChatTotal + pageState.chatTotal,
          cursor: pageState,
          hasMore: true,
          error: true,
        };
      }
      const seenKeys = new Set(pageState.seenKeys);
      const newMessages = [];
      for (const msg of (data?.results || [])) {
        const key = "chat:" + msg.id;
        if (seenKeys.has(key)) continue;
        seenKeys.add(key);
        newMessages.push({ ...msg, key });
      }
      const chatHasMore = !!(data?.has_more && data?.next_cursor);
      const batchFloor = oldestHit(newMessages);
      const nextFloor = !chatHasMore
        ? null
        : !pageState.floorHit
          ? batchFloor
          : !batchFloor
            ? pageState.floorHit
            : (compareMainHits(batchFloor, pageState.floorHit) > 0 ? batchFloor : pageState.floorHit);
      const updatedState = {
        ...pageState,
        pendingChat: [...pageState.pendingChat, ...newMessages],
        chatHasMore,
        chatCursor: chatHasMore ? data.next_cursor : "",
        floorHit: nextFloor,
        chatTotal: Math.max(pageState.chatTotal, data?.total ?? 0),
        seenKeys,
      };
      return emitMainPage(updatedState, pageSize, group, false);
    }

    const params = new URLSearchParams({ q: textQ, limit: String(pageSize), workers: "1" });
    if (browse) params.set("browse", "1");
    if (parsed.status) {
      params.set("task_q", parsed.textQuery);
      params.set("task_status", parsed.status);
    }
    if (strictProject) {
      params.set("project", strictProject);
      params.set("strict_project_scope", "1");
    }
    if (typeof pageState === "string" && pageState) params.set("cursor", pageState);
    let data, error;
    try {
      data = await (0, shared.api)(`/api/super/search?${params}`, { signal });
    } catch (err) {
      if (signal.aborted) throw err;
      error = true;
    }
    return firstMainPage(q, parsed, strictProject, data, error);
  }

  function firstMainPage(q, parsed, strictProject, data, error) {
    const browse = !q;
    const pureStatusFilter = !!parsed.status && !parsed.textQuery;
    const localTasks = localTaskMatches(parsed.textQuery, strictProject);
    const allTasks = taskHits([...(data?.workers || []), ...localTasks], parsed)
      .map((task) => ({ ...task, key: "task:" + task.href }));
    const bookmarkHits = pureStatusFilter
      ? []
      : shared.matchBookmarksForSearch(q)
        .filter((bm) => bookmarkMatchesStrictProject(bm, strictProject))
        .map((bookmark) => ({ bookmark, key: "bookmark:" + bookmark.id }));
    const seenKeys = new Set();
    const messages = [];
    for (const msg of (data?.results || [])) {
      const key = "chat:" + msg.id;
      if (seenKeys.has(key)) continue;
      seenKeys.add(key);
      messages.push({ ...msg, key });
    }
    const nonChat = [...bookmarkHits, ...allTasks].sort(compareMainHits);
    const chatHasMore = !!(data?.has_more && data?.next_cursor);
    const floorHit = chatHasMore ? oldestHit(messages) : null;
    const state = {
      pendingChat: messages,
      heldNonChat: nonChat,
      chatCursor: chatHasMore ? data.next_cursor : "",
      chatHasMore,
      floorHit,
      chatTotal: data?.total ?? messages.length,
      nonChatTotal: nonChat.length,
      seenKeys,
    };
    return emitMainPage(state, browse ? browsePageSize : searchPageSize, browse ? "search.groupRecent" : "", error);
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
        const at = parseTimestamp(h.at);
        const statusText = taskStatusLabel(h);
        const whenText = at ? (0, shared.sepTime)(at) : "";
        const metaText = statusText && whenText ? `${statusText} · ${whenText}` : (statusText || whenText);
        return heading + `<button type="button" class="ss-item is-task" id="ss-opt-${i}" role="option" aria-selected="false">
          <div class="ss-top"><span class="ss-lead">${taskBadge}<span class="ss-who user">${highlightSnippet(h.title, parsed.textQuery)}</span></span><span class="ss-when"${at ? ` title="${(0, shared.esc)((0, shared.fullTime)(at))}"` : ""}>${(0, shared.esc)(metaText)}</span></div>
          <div class="ss-snip">${highlightSnippet(h.snippet, parsed.textQuery)}</div>
        </button>`;
      }
      const at = parseTimestamp(h.at);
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
        ...(b.source_query ? [{ role: "user", get who() { return you(); }, text: b.source_query }] : []),
        { target: true, role: "assistant", who: b.title, text: b.content, at: hitTime(hit) },
      ] };
    }
    if (hit.href) {
      const worker = (shared.sup.workers || []).find((w) => w.name === hit.name && (hit.history_id ? w.ended : w.pane_id === hit.pane_id)
        && (!hit.session || !w.session || hit.session === w.session));
      return { items: [{ target: true, role: "assistant", get who() { return taskStatusLabel(hit); }, text: worker?.task || hit.snippet, at: parseTimestamp(hit.at) }] };
    }

    const entries = shared.localSearchContext(hit.id, before)
      || ((await (0, shared.api)("/api/super/earlier?around=" + encodeURIComponent(hit.id), { signal })).entries || []).filter((e) => !e.removed);
    const index = entries.findIndex((e) => e.id === hit.id);
    if (index < 0) return { items: [] };
    return {
      more_before: index > before && before < 20,
      more_after: entries.length - index - 1 > after && after < 20,
      items: entries.slice(Math.max(0, index - before), index + after + 1).map((e) => ({
        target: e.id === hit.id,
        role: e.role === "user" ? "user" : "assistant",
        get who() { return e.role === "user" ? you() : "Duomu"; },
        text: e.text || "",
        at: parseTimestamp(e.at),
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

  async function jumpMainSearchHit(hit, highlightQuery = "") {
    if (hit.href) { (0, shared.followHash)(hit.href); return; }
    if (hit.bookmark) {
      if (shared.view !== "collie") {
        (0, shared.followHash)("#/collie");
        await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      }
      if (shared.view === "collie") await shared.jumpToBookmark(hit.bookmark);
      return;
    }
    if (shared.view === "collie") await shared.jumpToEntry(hit.id, highlightQuery ? { highlightQuery } : undefined);
    else (0, shared.followHash)("#/collie?entry=" + encodeURIComponent(hit.id));
  }
});
