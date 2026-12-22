duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get activeSessionTarget() { return activeSessionTarget; },
    get locateTranscriptHit() { return locateTranscriptHit; },
    get viewingSearchSession() { return isViewingCurrentSession; },
    get searchSessionHits() { return searchSessionHits; },
  };

  const $ = (selector) => (0, shared.$)(selector);
  const tx = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

  function isViewingCurrentSession(target) {
    if (!target) return false;
    if (shared.view === "pane" && target.sourceType === "pane" && target.paneId === shared.current) return true;
    if (shared.view === "ext") {
      if (target.sourceType === "external" && target.extId === shared.extCur) return true;
      if (target.sourceType === "history" && target.historyId && shared.extCur === "h:" + target.historyId) return true;
    }
    return false;
  }

  function findLocNodeInThread(thread, loc) {
    if (!thread || !loc) return null;
    const at = CSS.escape(String(loc.at));
    const part = CSS.escape(String(loc.part || 0));
    const exact = thread.querySelector(`[data-loc-at="${at}"][data-loc-part="${part}"]`);
    if (exact) return exact;
    return thread.querySelector(`[data-loc-at="${at}"]`);
  }

  function revealLocNode(node, viewKind) {
    if (!node) return false;
    let p = node.parentElement;
    while (p && p !== document.body) {
      if (p.tagName === "DETAILS") p.open = true;
      p = p.parentElement;
    }
    if (node.tagName === "DETAILS") node.open = true;
    const sc = typeof shared.viewScroller === "function" ? (0, shared.viewScroller)(viewKind) : node.closest(".chat, .viewer");
    if (sc) {
      const sr = sc.getBoundingClientRect();
      const tr = node.getBoundingClientRect();
      sc.scrollTo({ top: Math.max(0, sc.scrollTop + tr.top - sr.top - 24), behavior: reduced() ? "auto" : "smooth" });
    } else {
      node.scrollIntoView({ block: "center", behavior: reduced() ? "auto" : "smooth" });
    }
    shared.replayClass?.(node, "flash");
    return true;
  }

  async function locateInActiveThread(loc, target) {
    if (!isViewingCurrentSession(target)) return false;
    const viewKind = shared.view === "pane" ? "pane" : shared.view === "ext" ? "ext" : "";
    if (!viewKind) return false;
    const thread = $(viewKind === "pane" ? "#thread" : "#x-thread");
    if (!thread) return false;
    if (viewKind === "pane" && typeof shared.curMode === "function" && (0, shared.curMode)() !== "chat") {
      $("#mode-seg [data-mode='chat']")?.click();
    }
    let node = findLocNodeInThread(thread, loc);
    if (node) return revealLocNode(node, viewKind);

    const opening = thread._earlier;
    if (!opening?.url || typeof shared.loadEarlier !== "function") return false;
    (0, shared.toast)?.(tx("tsearch.locating", "正在定位到原会话位置…"));
    for (let guard = 0; guard < 50 && thread._earlier === opening && isViewingCurrentSession(target); guard++) {
      node = findLocNodeInThread(thread, loc);
      if (node) return revealLocNode(node, viewKind);
      const cursor = typeof shared.earlierCursor === "function" ? (0, shared.earlierCursor)(thread) : 0;
      if (!cursor || opening.failed) break;
      if (opening.loading) {
        await new Promise((r) => setTimeout(r, 60));
        continue;
      }
      const before = cursor;
      await (0, shared.loadEarlier)(thread, opening);
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      if (!isViewingCurrentSession(target)) return false;
      node = findLocNodeInThread(thread, loc);
      if (node) return revealLocNode(node, viewKind);
      if ((0, shared.earlierCursor)(thread) === before && !opening.loading) break;
    }
    return false;
  }

  function activeSessionTarget(viewKind) {
    if (viewKind === "pane" && shared.current) {
      const a = typeof shared.find === "function" ? (0, shared.find)(shared.current) : null;
      const thread = $("#thread");
      return {
        sourceType: "pane",
        paneId: shared.current,
        kind: a?.kind || "",
        cwd: a?.cwd || "",
        machine: a?.machine || "",
        title: $("#d-name")?.textContent?.trim() || a?.topic || a?.name || "",
        sessionRef: "#/p/" + encodeURIComponent(shared.current),
        generation: thread?._generation || "",
      };
    }
    if (viewKind === "ext" && shared.extCur) {
      const thread = $("#x-thread");
      if (shared.extCur.startsWith("h:")) {
        const hid = shared.extCur.slice(2);
        const h = (0, shared.historyEntry)(hid);
        if (!h) return null;
        return {
          sourceType: "history",
          historyId: hid,
          kind: h.kind || "claude",
          session: h.session || "",
          cwd: h.cwd || "",
          machine: h.machine || "",
          title: $("#x-name")?.textContent?.trim() || h.title || h.name || "",
          sessionRef: "#/h/" + encodeURIComponent(hid),
          generation: thread?._generation || "",
        };
      }
      const e = (shared.ext || []).find((x) => x.id === shared.extCur);
      return {
        sourceType: "external",
        extId: shared.extCur,
        kind: e?.kind || "",
        session: e?.session || "",
        cwd: e?.cwd || "",
        machine: e?.machine || "",
        title: $("#x-name")?.textContent?.trim() || e?.title || "",
        sessionRef: "#/x/" + encodeURIComponent(shared.extCur),
        generation: thread?._generation || "",
      };
    }
    return null;
  }

  async function locateTranscriptHit(target, loc) {
    const href = target.sessionRef;
    if (!href || !loc) return;
    if (!isViewingCurrentSession(target)) (0, shared.followHash)(href);
    // The hash can change before the transcript's first response arrives.
    for (let attempt = 0; attempt < 100 && location.hash === href; attempt++) {
      if (isViewingCurrentSession(target)) {
        if (shared.view === "pane" && (0, shared.curMode)() !== "chat") $("#mode-seg [data-mode='chat']")?.click();
        const thread = $(shared.view === "pane" ? "#thread" : "#x-thread");
        if (findLocNodeInThread(thread, loc) || (thread?._earlier && shared.earlierCursor(thread))) {
          if (await locateInActiveThread(loc, target)) return;
          break;
        }
      }
      await new Promise((resolve) => setTimeout(resolve, 60));
    }
    if (location.hash === href) (0, shared.toast)(tx("search.locateFailed", "未能在会话中定位命中"), "attn");
  }

  async function searchSessionHits(scope, target, q, criteria, page, refreshGen, signal, limit) {
    const { role, engine, since, session, caseSensitive } = criteria;
    if (scope === "current") {
      const endpoint = duomuTranscriptSearchModel.buildSearchEndpoint(target);
      if (!endpoint) throw new Error(tx("tsearch.failed", "搜索失败，请重试"));
      const body = { query: q, roles: role ? [role] : ["user", "assistant", "tool"], case_sensitive: caseSensitive, limit, browse: !q };
      if (!refreshGen && target.generation) body.generation = target.generation;
      if (page?.before) body.before = page.before;
      const data = await (0, shared.api)(endpoint, { body, signal });
      const hits = (data.hits || []).map((h) => ({ ...h, key: `${target.sessionRef}:${h.loc.at}:${h.loc.part || 0}` }));
      return { hits, total: page?.total ?? data.total, hasMore: !!data.has_more, before: hits.at(-1)?.loc, generation: data.generation };
    }
    const body = { query: q, engine, role, since, session, case_sensitive: caseSensitive, limit, browse: !q };
    if (page?.cursor) body.cursor = page.cursor;
    const data = await (0, shared.api)("/api/search/sessions", { body, signal });
    const cursor = data.next_cursor || "";
    const hasMore = !!data.has_more && !!cursor;
    const retryable = !hasMore && !!cursor;
    return {
      hits: (data.results || []).map((h) => ({ ...h, key: h.doc_id })),
      total: data.total, totalCapped: !!data.total_capped, hasMore, retryable,
      cursor, coverage: data.coverage, sessions: data.sessions,
    };
  }
});
