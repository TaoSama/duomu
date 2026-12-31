duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get ext() { return ext; }, set ext(value) { ext = value; },
    get extTimer() { return extTimer; }, set extTimer(value) { extTimer = value; },
    get extStream() { return extStream; }, set extStream(value) { extStream = value; },
    get extCur() { return extCur; }, set extCur(value) { extCur = value; },
    get sessionListsVersion() { return sessionListsVersion; }, set sessionListsVersion(value) { sessionListsVersion = value; },
    get localExtReady() { return localExtReady; }, set localExtReady(value) { localExtReady = value; },
    get localHistReady() { return localHistReady; }, set localHistReady(value) { localHistReady = value; },
    get localShareStateReady() { return localShareStateReady; }, set localShareStateReady(value) { localShareStateReady = value; },
    get shareHubsReady() { return shareHubsReady; }, set shareHubsReady(value) { shareHubsReady = value; },
    get projectSourcesReady() { return projectSourcesReady; },
    get duomuExternalSessionSet() { return duomuExternalSessionSet; },
    get isDuomuExternal() { return isDuomuExternal; },
    get loadExternal() { return loadExternal; },
    get hist() { return hist; }, set hist(value) { hist = value; },
    get lifecycle() { return lifecycle; },
    get lifecycleCounts() { return lifecycleCounts; },
    get lifecycleID() { return lifecycleID; },
    get isArchivedHistory() { return isArchivedHistory; },
    get archiveLabel() { return archiveLabel; },
    get historyEntry() { return historyEntry; },
    get loadLifecycle() { return loadLifecycle; },
    get loadVisibleLifecycle() { return loadVisibleLifecycle; },
    get lifecycleChanged() { return lifecycleChanged; },
    get unarchiveLifecycle() { return unarchiveLifecycle; },
    get workerHist() { return workerHist; },
    get workerRecord() { return workerRecord; },
    get routerHist() { return routerHist; },
    get loadHistory() { return loadHistory; },
    get ago() { return ago; },
    get histName() { return histName; },
    get renderHistHead() { return renderHistHead; },
    get openHist() { return openHist; },
    get openRecordOf() { return openRecordOf; },
    get seeRecord() { return seeRecord; },
    get continueHist() { return continueHist; },
    get extName() { return extName; },
    get RECENT_N() { return RECENT_N; },
    get FOLDER_SVG() { return FOLDER_SVG; },
    get SIDE_KINDS() { return SIDE_KINDS; },
  };

  // ───────────────────────────── agents in other terminals (outside herdr)
  let ext = [], extTimer, extStream = null, extCur = null;
  let sessionListsVersion = 0;
  let localExtReady = false, localHistReady = false, localShareStateReady = false, shareHubsReady = false;
  const isDuomuExternalTitle = (title) => {
    const t = String(title || "").trim();
    return t.startsWith("[collie]") || t.startsWith("You are worker ");
  };
  function duomuExternalSessionSet() {
    const sessions = new Set();
    const workers = typeof shared.sup !== "undefined" ? (shared.sup?.workers || []) : [];
    for (const w of workers) if (w?.session) sessions.add(w.session);
    const agents = typeof shared.state !== "undefined" ? (shared.state?.agents || []) : [];
    const isRouter = typeof shared.isLocalRouter === "function" ? (0, shared.isLocalRouter) : null;
    const isW = typeof shared.isWorker === "function" ? (0, shared.isWorker) : null;
    for (const a of agents) {
      if (a?.session && (isRouter?.(a) || isW?.(a.name))) sessions.add(a.session);
    }
    const isRouterHist = typeof shared.isRouterHistory === "function" ? (0, shared.isRouterHistory) : null;
    for (const h of (typeof hist !== "undefined" && Array.isArray(hist) ? hist : [])) {
      if (h?.session && isRouterHist?.(h)) sessions.add(h.session);
    }
    return sessions;
  }
  function isDuomuExternal(item, owned = duomuExternalSessionSet()) {
    if (!item) return false;
    if (item.session && owned.has(item.session)) return true;
    return isDuomuExternalTitle(item.title);
  }
  let extLoadSeq = 0, extAppliedSeq = 0, lastExtSig = "", lastExtVersion = -1;
  async function loadExternal() {
    if (document.hidden && ext.length) return;
    const version = sessionListsVersion;
    const seq = ++extLoadSeq;
    const isFresh = () => seq > extAppliedSeq && version === sessionListsVersion;
    let result;
    try { result = await (0, shared.api)("/api/external"); } catch {
      if (!isFresh()) return;
      extAppliedSeq = seq;
      localExtReady = false;
      for (const key of shared.missingSince.keys()) if (!(0, shared.draftMissingFromLists)(key)) shared.missingSince.delete(key);
      return;
    }
    if (!isFresh()) return;
    const owned = duomuExternalSessionSet();
    const rows = (result.sessions || []).concat(...await fromHubs("/api/external", "ext", seq, isFresh))
      .filter((e) => !isDuomuExternal(e, owned));
    if (!isFresh()) return;
    extAppliedSeq = seq;
    if (typeof shared.notifyExternalCompletions === "function") (0, shared.notifyExternalCompletions)(ext, rows);
    const wasReady = localExtReady;
    const sig = JSON.stringify(rows);
    ext = rows;
    localExtReady = true;
    if (wasReady && version === lastExtVersion && sig === lastExtSig) return;
    lastExtVersion = version;
    lastExtSig = sig;
    (0, shared.renderExt)();
    if (shared.view === "ext") (0, shared.renderExtHead)();
    if (shared.view === "wb") shared.workbench.refreshAgenda();
  }

  // The same list from every other hub, ids tagged; a hub that doesn't
  // answer keeps what it showed last until it is marked offline.
  async function fromHubs(path, field, seq, isFresh) {
    const seqKey = field + "Seq";
    const canWrite = (r) => !isFresh || (isFresh() && seq > (r[seqKey] || 0));
    const markWritten = (r) => { if (isFresh) r[seqKey] = seq; };
    return Promise.all(shared.hubs.map(async (h) => {
      const r = shared.remote.get(h.key);
      if (!r) return [];
      if (!r.online) {
        if (canWrite(r)) {
          markWritten(r);
          r[field + "Ready"] = false;
          r[field] = [];
        }
        return [];
      }
      try {
        const d = await (0, shared.api)(path, { hub: h });
        if (!canWrite(r)) return r[field] || [];
        markWritten(r);
        r[field + "Ready"] = true;
        r[field] = (d.sessions || []).map((e) => ({
          ...(0, shared.tagIds)(e, h.key), id: (0, shared.tagged)(e.id, h.key), machine: (0, shared.tagged)(e.machine, h.key), hub: h.key,
        }));
      } catch {
        if (canWrite(r)) {
          markWritten(r);
          r[field + "Ready"] = false;
        }
      }
      return r[field] || [];
    }));
  }

  // A legacy basename is safe to migrate only after every project source has
  // answered; an offline or still-loading hub may hold another root with it.
  function projectSourcesReady() {
    if (!localExtReady || !localHistReady || !localShareStateReady || !shareHubsReady) return false;
    return shared.hubs.every((h) => {
      const r = shared.remote.get(h.key);
      return !!r?.online && r.extReady === true && r.histReady === true;
    });
  }

  // ───────────────────────────── ended sessions: read them, continue them
  let hist = [];
  const lifecycle = {
    stopped: { rows: [], next: "", kind: null },
    archived: { rows: [], next: "", kind: null },
  };
  let lifecycleDetail = null;
  const lifecycleCounts = { kind: null, counts: {}, request: null };
  const lifecycleID = (id) => id.startsWith("s-");
  const isArchivedHistory = (h) => !!(h?.archived_at || h?.native_at);
  const autoArchiveLabel = new Proxy({ task_closed: "任务完成", stopped: "自动归档" }, {
    get(target, prop) {
      if (prop === "task_closed") return globalThis.DuomuI18n?.t("hist.taskClosed") ?? target.task_closed;
      if (prop === "stopped") return globalThis.DuomuI18n?.t("hist.autoArchive") ?? target.stopped;
      return target[prop];
    },
  });
  const archiveLabel = (h) => h.archived_at ? (autoArchiveLabel[h.auto_reason] || (globalThis.DuomuI18n?.t("hist.manualArchive") ?? "手动归档"))
    : h.native_at ? (h.surface === "desktop" ? (globalThis.DuomuI18n?.t("hist.nativeArchive") ?? "原生归档") : (globalThis.DuomuI18n?.t("hist.cliArchive") ?? "CLI 原生归档"))
    : h.stop_reason === "runtime_error" ? (globalThis.DuomuI18n?.t("hist.runtimeErr") ?? "异常退出") : h.owned ? (globalThis.DuomuI18n?.t("side.byDuomu") ?? "Duomu 派出") : h.stopped_at ? (globalThis.DuomuI18n?.t("hist.exited") ?? "会话已退出") : "";
  const historyEntry = (id) => lifecycleDetail?.id === id ? lifecycleDetail
    : lifecycle.stopped.rows.find((h) => h.id === id) || lifecycle.archived.rows.find((h) => h.id === id) || hist.find((h) => h.id === id);
  async function loadLifecycleDetails(id) {
    const next = await (0, shared.api)("/api/session-lifecycle/" + encodeURIComponent(id));
    if (shared.view === "ext" && extCur === "h:" + id) lifecycleDetail = next;
  }
  async function loadLifecycle(group, more = false) {
    const page = lifecycle[group];
    const kind = shared.sideKind;
    if (shared.sideView !== "status" || kind === "term" || shared.sideFold["status:" + group] !== false) return;
    if (more && (page.kind !== kind || !page.next)) return;
    const MAX_LIMIT = 200;
    const sameKind = page.kind === kind;
    const reqField = more ? "moreRequest" : "refreshRequest";
    const parseCursor = (cursor) => {
      if (typeof cursor !== "string") return null;
      const sep = cursor.indexOf(":");
      if (sep <= 0) return null;
      const ms = Number(cursor.slice(0, sep));
      const id = cursor.slice(sep + 1);
      return Number.isFinite(ms) && id ? { ms, id } : null;
    };
    const rowTimeMs = (row) => {
      if (!row) return 0;
      if (group === "archived") {
        return Math.max(Date.parse(row.archived_at) || 0, Date.parse(row.native_at) || 0);
      }
      return Date.parse(row.stopped_at) || 0;
    };
    const cmpCursorDesc = (a, b) => {
      if (a.ms !== b.ms) return a.ms > b.ms ? -1 : 1;
      if (a.id !== b.id) return a.id > b.id ? -1 : 1;
      return 0;
    };
    const isStrictlyOlder = (row, cut) => {
      if (!cut) return false;
      const ms = rowTimeMs(row);
      if (ms <= 0) return false;
      return ms < cut.ms || (ms === cut.ms && row.id < cut.id);
    };
    const pickNewerRow = (existing, incoming, incomingPreferred) => {
      const ev = typeof existing.version === "number" ? existing.version : -1;
      const iv = typeof incoming.version === "number" ? incoming.version : -1;
      if (ev >= 0 && iv >= 0 && ev !== iv) return iv > ev ? incoming : existing;
      const em = rowTimeMs(existing), im = rowTimeMs(incoming);
      if (em > 0 && im > 0 && em !== im) return im > em ? incoming : existing;
      return incomingPreferred ? incoming : existing;
    };
    const sortRowsDesc = (rows) => {
      if (rows.length < 2 || !rows.every((r) => rowTimeMs(r) > 0)) return rows;
      return rows.slice().sort((a, b) => cmpCursorDesc({ ms: rowTimeMs(a), id: a.id }, { ms: rowTimeMs(b), id: b.id }));
    };
    const olderCursor = (c1, c2) => {
      if (!c1 || !c2) return "";
      const p1 = parseCursor(c1), p2 = parseCursor(c2);
      if (!p1) return c2;
      if (!p2) return c1;
      return cmpCursorDesc(p1, p2) >= 0 ? c1 : c2;
    };
    const buildQuery = (before, limit) => {
      const q = new URLSearchParams({ group });
      if (kind) q.set("kind", kind);
      if (before) q.set("before", before);
      if (limit > 20) q.set("limit", Math.min(MAX_LIMIT, limit));
      return q.toString();
    };
    const prevRows = sameKind ? page.rows.slice() : [];
    const prevCount = prevRows.length;
    const curChangeGen = page.changeGen || 0;
    const query = more ? buildQuery(page.next, 20) : buildQuery("", Math.min(MAX_LIMIT, prevCount));
    if (
      page[reqField] &&
      page[reqField].query === query &&
      page[reqField].changeGen === curChangeGen &&
      (more || page[reqField].depth === prevCount)
    ) return;
    page[reqField]?.abort();
    if (!more && !sameKind) {
      page.moreRequest?.abort();
      page.moreRequest = null;
    }
    const request = new AbortController();
    request.query = query;
    request.kind = kind;
    request.depth = prevCount;
    request.changeGen = curChangeGen;
    let resolveRefresh;
    if (!more) {
      request.done = new Promise((resolve) => { resolveRefresh = resolve; });
      page.refreshPromise = request.done;
    }
    page[reqField] = request;
    let startRefreshGen = page.refreshGen || 0;
    let startChangeGen = curChangeGen;
    const startMoreGen = page.moreGen || 0;
    const mergeVerifiedWithTail = (verifiedMap, cursor) => {
      const cut = parseCursor(cursor);
      const merged = new Map(verifiedMap);
      let keptTail = false;
      for (const row of page.rows) {
        const fresh = merged.get(row.id);
        if (fresh) {
          merged.set(row.id, pickNewerRow(row, fresh, true));
          continue;
        }
        if (cut && isStrictlyOlder(row, cut)) {
          merged.set(row.id, row);
          keptTail = true;
        }
      }
      page.kind = kind;
      page.rows = sortRowsDesc([...merged.values()]);
      page.next = keptTail ? olderCursor(page.next, cursor) : cursor;
    };
    try {
      const result = await (0, shared.api)("/api/session-lifecycle?" + query, { signal: request.signal });
      if (page[reqField] !== request || shared.sideKind !== kind) return;
      let incoming = result.sessions || [];
      let nextCursor = result.next || "";
      if (more) {
        if (page.kind !== kind) return;
        // If a server session-lifecycle change event arrived while this page
        // was in flight, its snapshot may include deleted rows. Wait for any
        // triggered refresh to settle and re-fetch from the current cursor.
        for (let retry = 0; retry < 3 && (page.changeGen || 0) !== startChangeGen; retry++) {
          const pendingRefresh = page.refreshPromise;
          if (pendingRefresh) await pendingRefresh;
          if (page.moreRequest !== request || shared.sideKind !== kind || page.kind !== kind || !page.next) return;
          startChangeGen = page.changeGen || 0;
          startRefreshGen = page.refreshGen || 0;
          const refreshedPage = await (0, shared.api)(
            "/api/session-lifecycle?" + buildQuery(page.next, 20),
            { signal: request.signal },
          );
          if (page.moreRequest !== request || shared.sideKind !== kind || page.kind !== kind) return;
          incoming = refreshedPage.sessions || [];
          nextCursor = refreshedPage.next || "";
        }
        if ((page.changeGen || 0) !== startChangeGen) return;
        const refreshAdvanced = (page.refreshGen || 0) !== startRefreshGen;
        const refreshCut = refreshAdvanced ? parseCursor(page.refreshCursor || "") : null;
        const rowsMap = new Map(page.rows.map((h) => [h.id, h]));
        for (const h of incoming) {
          const existing = rowsMap.get(h.id);
          if (existing) {
            rowsMap.set(h.id, pickNewerRow(existing, h, !refreshAdvanced));
          } else if (!refreshAdvanced || (refreshCut && isStrictlyOlder(h, refreshCut))) {
            rowsMap.set(h.id, h);
          }
        }
        page.rows = sortRowsDesc([...rowsMap.values()]);
        if (!refreshAdvanced) {
          page.next = nextCursor;
        } else if (page.next === "") {
          page.next = "";
        } else {
          page.next = olderCursor(page.next, nextCursor);
        }
        page.moreGen = (page.moreGen || 0) + 1;
      } else {
        const collected = new Map();
        for (const h of incoming) collected.set(h.id, h);
        let cursor = nextCursor;
        let partialTail = false;
        // Revalidate every visited page beyond the server's 200-row cap in
        // bounded batches, committing verified prefixes progressively without
        // ever truncating unverified tail rows or rewinding the cursor.
        if (sameKind && prevCount > MAX_LIMIT && cursor) {
          const CHUNK_BATCH = 20;
          const MAX_CHUNKS = 500;
          const prevCursors = prevRows.map((row) => ({ id: row.id, ms: rowTimeMs(row) }));
          const countRemaining = (cur) => {
            const cut = parseCursor(cur);
            if (!cut) return Math.max(0, prevCount - collected.size);
            let n = 0;
            for (const entry of prevCursors) {
              if (!collected.has(entry.id) && entry.ms > 0 && (entry.ms < cut.ms || (entry.ms === cut.ms && entry.id < cut.id))) n++;
            }
            return n;
          };
          let totalChunks = 0;
          let batchChunks = 0;
          while (cursor) {
            const remaining = countRemaining(cursor);
            if (remaining <= 0) break;
            if (totalChunks >= MAX_CHUNKS) {
              partialTail = true;
              break;
            }
            const chunkLimit = Math.min(MAX_LIMIT, Math.max(20, remaining));
            const chunk = await (0, shared.api)("/api/session-lifecycle?" + buildQuery(cursor, chunkLimit), { signal: request.signal });
            if (page.refreshRequest !== request || shared.sideKind !== kind) return;
            const chunkRows = chunk.sessions || [];
            const chunkNext = chunk.next || "";
            for (const h of chunkRows) {
              const existing = collected.get(h.id);
              collected.set(h.id, existing ? pickNewerRow(existing, h, false) : h);
            }
            totalChunks++;
            batchChunks++;
            if (!chunkRows.length || !chunkNext) {
              cursor = chunkNext;
              break;
            }
            const prevCur = parseCursor(cursor);
            const nextCur = parseCursor(chunkNext);
            if (chunkNext === cursor || (prevCur && nextCur && cmpCursorDesc(nextCur, prevCur) <= 0)) {
              partialTail = true;
              break;
            }
            cursor = chunkNext;
            if (batchChunks >= CHUNK_BATCH && countRemaining(cursor) > 0) {
              // Commit the verified prefix while keeping the unverified tail
              // and cursor intact before continuing with the next batch.
              mergeVerifiedWithTail(collected, cursor);
              page.refreshCursor = cursor;
              page.refreshGen = (page.refreshGen || 0) + 1;
              (0, shared.renderSessions)();
              batchChunks = 0;
            }
          }
        }
        if (!cursor && !partialTail) {
          if (page.moreRequest) {
            page.moreRequest.abort();
            page.moreRequest = null;
          }
          page.kind = kind;
          page.rows = sortRowsDesc([...collected.values()]);
          page.next = "";
        } else if (partialTail || (sameKind && (page.moreGen || 0) > startMoreGen)) {
          // Either a chunk cap / non-monotonic cursor left an unverified tail,
          // or a concurrent load-more appended deeper rows while refresh ran.
          mergeVerifiedWithTail(collected, cursor);
        } else {
          page.kind = kind;
          page.rows = sortRowsDesc([...collected.values()]);
          page.next = cursor;
        }
        page.refreshCursor = cursor;
        page.refreshGen = (page.refreshGen || 0) + 1;
      }
      if (group === "archived" && !more && shared.sideKind === kind) loadLifecycleCounts();
    } catch (err) {
      if (err.name !== "AbortError" && page[reqField] === request) (0, shared.toast)(err.message, "attn");
    } finally {
      if (!more) {
        if (page.refreshPromise === request.done) page.refreshPromise = null;
        resolveRefresh?.();
      }
      if (page[reqField] === request) {
        page[reqField] = null;
        (0, shared.renderSessions)();
      }
    }
  }
  async function loadLifecycleCounts() {
    const kind = shared.sideKind;
    if (shared.sideView !== "status" || kind === "term" || lifecycleCounts.request?.kind === kind) return;
    lifecycleCounts.request?.abort();
    const request = new AbortController();
    request.kind = kind;
    lifecycleCounts.request = request;
    try {
      const counts = await (0, shared.api)("/api/session-lifecycle/counts?" + new URLSearchParams({ kind }), { signal: request.signal });
      if (lifecycleCounts.request !== request) return;
      lifecycleCounts.kind = kind;
      lifecycleCounts.counts = counts;
      (0, shared.renderSessions)();
    } catch (err) {
      if (err.name !== "AbortError") console.warn("reading session group counts", err);
    } finally {
      if (lifecycleCounts.request === request) lifecycleCounts.request = null;
    }
  }
  function loadVisibleLifecycle() {
    if (shared.sideView !== "status") return;
    loadLifecycleCounts();
    for (const group of Object.keys(lifecycle)) {
      if (shared.sideFold["status:" + group] === false) loadLifecycle(group);
    }
  }
  setInterval(() => {
    if (!document.hidden && shared.sideView === "status" && shared.sideFold["status:archived"] === false) loadLifecycle("archived");
  }, 20000);
  async function lifecycleChanged() {
    for (const p of Object.values(lifecycle)) p.changeGen = (p.changeGen || 0) + 1;
    (0, shared.loadMarks)();
    loadVisibleLifecycle();
    if (shared.view !== "ext" || !extCur?.startsWith("h:s-")) return;
    const id = extCur.slice(2);
    try {
      await loadLifecycleDetails(id);
      if (extCur === "h:" + id) renderHistHead(id);
    } catch (err) {
      if (err.status !== 404) console.warn("refresh session history", err);
    }
  }
  async function unarchiveLifecycle(h) {
    try {
      if (h.native_at || (!h.auto_reason && h.kind === "claude" && h.surface === "desktop")) {
        await (0, shared.api)(`/api/sessions/${(0, shared.sessionPath)(h)}/unarchive`, { body: { kind: h.kind, surface: h.surface } });
      }
      await (0, shared.setMark)((0, shared.markKey)(h.machine, h.kind, h.session), {
        collie_archived: false, expected_version: h.version,
      });
      if (typeof lifecycle !== "undefined" && lifecycle.archived?.rows) {
        lifecycle.archived.changeGen = (lifecycle.archived.changeGen || 0) + 1;
        lifecycle.archived.refreshRequest?.abort();
        lifecycle.archived.refreshRequest = null;
        lifecycle.archived.rows = lifecycle.archived.rows.filter((row) => row.id !== h.id);
      }
      (0, shared.toast)(globalThis.DuomuI18n?.t("ctx.unarchivedDone") ?? "已取消归档");
      await lifecycleChanged();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      if (err.status === 409) await lifecycleChanged();
    }
  }
  // workerHist: the ended session named name that a line at time at was
  // about: the first of that name to end after it.
  const workerHist = (name, at) => {
    const t = new Date(at);
    let best = null;
    for (const h of hist) if (h.name === name && new Date(h.ended) >= t && (!best || new Date(h.ended) < new Date(best.ended))) best = h;
    return best;
  };
  // workerRecord: the record w left. A worker that switched sessions left one for
  // each, so until it is known to have ended only its last session's counts.
  const sameSession = (w, h) => !!w.session && w.session === h.session && (w.machine || "") === (h.machine || "");
  const workerRecord = (w) => hist.find((h) => sameSession(w, h) && new Date(h.ended) >= new Date(w.created_at))
    || (w.ended || !w.session ? workerHist(w.name, w.created_at) : null);
  // routerHist: the ended Duomu session closest in time to an older
  // handover/dream line written before explicit "h:<id>" refs.
  const routerHist = (at) => {
    const t = +new Date(at);
    if (!t) return null;
    let best = null, bestDiff = 10 * 60e3;
    for (const h of hist) {
      if (!(0, shared.isRouterHistory)(h)) continue;
      const d = Math.abs(+new Date(h.ended) - t);
      if (d < bestDiff) { best = h; bestDiff = d; }
    }
    return best;
  };
  let lastHistSig = "", lastHistVersion = -1;
  // Returns the error when this hub's list could not be read.
  async function loadHistory() {
    (0, shared.loadMarks)();
    const version = sessionListsVersion;
    let local;
    try { local = (await (0, shared.api)("/api/history")).sessions || []; } catch (err) {
      if (version === sessionListsVersion) localHistReady = false;
      return err;
    }
    const rows = local.concat(...await fromHubs("/api/history", "hist"));
    if (version !== sessionListsVersion) return;
    const wasReady = localHistReady;
    const sig = JSON.stringify(rows);
    hist = rows;
    localHistReady = true;
    checkHistGone();
    followRecord();
    if (wasReady && version === lastHistVersion && sig === lastHistSig) return;
    lastHistVersion = version;
    lastHistSig = sig;
    renderHist();
    if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
    if (shared.view === "ext" && extCur?.startsWith("h:")) renderHistHead(extCur.slice(2));
  }
  // The open session, once it is known to be gone. The list of its own computer says
  // so: one that is offline or did not answer says nothing about its sessions.
  let goneHist = "";
  function checkHistGone() {
    const hid = shared.view === "ext" && extCur?.startsWith("h:") ? extCur.slice(2) : "";
    if (!hid || lifecycleID(hid)) return;
    if (historyEntry(hid)) { goneHist = ""; return; }
    const hub = (0, shared.hubSuffix)(hid).slice(1);
    if (goneHist === hid || (hub && !shared.remote.get(hub)?.histReady)) return;
    goneHist = hid;
    renderHistHead(hid);
    const el = (0, shared.$)("#x-thread");
    if (el._histError) el.innerHTML = ""; // it is out of date now
    el._histError = false;
  }
  const ago = (t) => {
    const ms = typeof t === "number" ? t : Date.parse(t);
    if (!Number.isFinite(ms) || ms <= 0) return "";
    const s = (Date.now() - ms) / 1000;
    return s < 90 ? (globalThis.DuomuI18n?.t("hist.agoNow") ?? "刚刚")
      : s < 3600 ? (globalThis.DuomuI18n?.t("hist.agoMin", { n: Math.round(s / 60) }) ?? (Math.round(s / 60) + " 分钟前"))
      : s < 86400 ? (globalThis.DuomuI18n?.t("hist.agoHour", { n: Math.round(s / 3600) }) ?? (Math.round(s / 3600) + " 小时前"))
      : (globalThis.DuomuI18n?.t("hist.agoDay", { n: Math.round(s / 86400) }) ?? (Math.round(s / 86400) + " 天前"));
  };
  const histName = (h) => h.title || (h.name && !(0, shared.autoName)(h.name) ? h.name : h.cwd ? (0, shared.base)((0, shared.tilde)(h.cwd)) : h.session);
  const histOnline = (h) => !h.machine || (shared.state.machines || []).some((m) => m.id === h.machine && m.online);
  const renderHist = () => (0, shared.renderSessions)();
  function renderHistHead(hid) {
    const h = historyEntry(hid);
    const cold = lifecycleID(hid), archived = cold && isArchivedHistory(h);
    const on = h && histOnline(h);
    (0, shared.$)("#x-name").textContent = h ? histName(h) : (globalThis.DuomuI18n?.t("hist.endedTitle") ?? "已结束的会话");
    (0, shared.$)("#x-kind").textContent = h ? (cold ? shared.AGENT_LABEL[h.kind] : shared.KIND_LABEL[h.kind]) || h.kind : "";
    (0, shared.$)("#x-tag").textContent = archived ? (globalThis.DuomuI18n?.t("side.grp.archived") ?? "已归档") : cold && h?.stopped_at ? (globalThis.DuomuI18n?.t("ext.stopped") ?? "已停止") : (globalThis.DuomuI18n?.t("ext.ended") ?? "已结束");
    (0, shared.$)("#x-status").className = "status ended";
    (0, shared.$)("#x-status").textContent = h ? cold && archiveLabel(h) || (h.ended ? (globalThis.DuomuI18n?.t("hist.endedAgo", { ago: ago(h.ended) }) ?? ("结束于 " + ago(h.ended))) : "") : "";
    const cwdText = h ? [h.machine ? (0, shared.machineName)(h.machine) : "", h.cwd ? (0, shared.tilde)(h.cwd) : ""].filter(Boolean).join(" · ") : "";
    (0, shared.renderSessionCwd)("x-cwd", cwdText, h?.cwd);
    const where = h?.machine ? (globalThis.DuomuI18n?.t("hist.continueWhere", { name: (0, shared.machineName)(h.machine) }) ?? ("在 " + (0, shared.machineName)(h.machine) + " 上")) : "";
    (0, shared.$)("#x-note").textContent = (cold && h) || (!h && goneHist !== hid) ? "" : !h ? (globalThis.DuomuI18n?.t("hist.missing") ?? "这条记录已经不在了。")
      : on ? (globalThis.DuomuI18n?.t("hist.continueNote", { where, kind: shared.KIND_LABEL[h.kind] || h.kind }) ?? `继续会${where}用同一个会话重新打开 ${shared.KIND_LABEL[h.kind] || h.kind}，之前的上下文都还在。`)
      : (globalThis.DuomuI18n?.t("hist.offlineNote", { name: (0, shared.machineName)(h.machine) }) ?? `${(0, shared.machineName)(h.machine)} 现在不在线，连上后才能继续。`);
    const b = (0, shared.$)("#x-takeover");
    b.textContent = archived ? (globalThis.DuomuI18n?.t("side.unarchive") ?? "取消归档") : (globalThis.DuomuI18n?.t("hist.continueBtn") ?? "继续这个会话");
    b.hidden = cold ? archived ? !h?.archived_at : !h?.stopped_at : false;
    b.disabled = cold && archived ? false : !on || (cold && !h?.cwd);
    b.title = cold && !archived && b.disabled ? (on ? (globalThis.DuomuI18n?.t("hist.noCwd") ?? "找不到原工作目录") : (globalThis.DuomuI18n?.t("hist.machineOffline") ?? "这台电脑不在线")) : "";
    (0, shared.$)("#x-forget").hidden = !h || cold;
  }
  function histLoadError(el, hid, restore, err) {
    el._histError = true;
    el.innerHTML = `<div class="thread-empty"><p>${(0, shared.esc)(err.message)}</p><button type="button" class="btn small">${(0, shared.esc)(globalThis.DuomuI18n?.t("common.retry") ?? "重试")}</button></div>`;
    el.querySelector?.("button")?.addEventListener("click", () => void openHist(hid, restore));
  }
  async function openHist(hid, restore = null) {
    (0, shared.resetTailView)();
    // History transcripts are read-only; never keep a composer left visible by
    // a previously opened live external session.
    (0, shared.$)("#x-composer").hidden = true;
    const el = (0, shared.$)("#x-thread");
    const opening = (0, shared.resetEarlier)(el, null);
    const isWorkerHistory = (h) => h && (h.owned || shared.sup.workers.some((w) =>
      w.ended && w.session && w.session === h.session && (w.machine || "") === (h.machine || "")));
    el._historyWorker = isWorkerHistory(historyEntry(hid));
    el._extGone = false;
    el._extStatus = "";
    el._histError = el._transcriptGone = false;
    goneHist = "";
    const mine = () => shared.view === "ext" && extCur === "h:" + hid;
    const stillOpening = () => mine() && el._earlier === opening;
    el._msgs = null;
    el._restore = restore && !restore.atBottom ? restore : null;
    if ((0, shared.hubSuffix)(hid) && !(0, shared.hubOf)(hid)) {
      await shared.hubsLoaded;
      if (!stillOpening() || !(0, shared.hubOf)(hid)) return;
    }
    (0, shared.primeThread)(el, "h:" + hid, historyEntry(hid)?.machine);
    if (lifecycleID(hid)) {
      try { await loadLifecycleDetails(hid); } catch (err) {
        if (stillOpening()) {
          if (err.status === 404) goneHist = hid;
          renderHistHead(hid);
          histLoadError(el, hid, restore, err);
        }
        return;
      }
    } else if (!historyEntry(hid)) {
      const err = await loadHistory();
      if (stillOpening() && !historyEntry(hid) && goneHist !== hid) {
        renderHistHead(hid);
        histLoadError(el, hid, restore, err || new Error(globalThis.DuomuI18n?.t("hub.unreachable") ?? "连不上 hub，请检查网络后重试"));
        return;
      }
    }
    if (!stillOpening()) return;
    renderHistHead(hid);
    const h = historyEntry(hid);
    if (!h) { el.innerHTML = ""; el._restore = null; return; }
    if ((0, shared.hubSuffix)(h.machine) && !(0, shared.hubOf)(h.machine)) {
      await shared.hubsLoaded;
      if (!stillOpening() || !(0, shared.hubOf)(h.machine)) return;
    }
    el._historyWorker = isWorkerHistory(h);
    const q = new URLSearchParams({ kind: h.kind, session: h.session, cwd: h.cwd });
    if (h.machine) q.set("machine", h.machine);
    const abort = opening.abort = new AbortController();
    let r;
    try {
      r = await (0, shared.api)("/api/transcript?" + q + "&stream=1", {
        signal: abort.signal, progress: (p) => { if (stillOpening()) (0, shared.setThreadProgress)(el, p); },
      });
    } catch (err) {
      if (stillOpening()) {
        el._restore = null;
        histLoadError(el, hid, restore, err);
        if (err.status === 404) { el._transcriptGone = true; seeRecord(); }
      }
      return;
    }
    if (!stillOpening()) return;
    (0, shared.resetEarlier)(el, (c) => `/api/transcript?${q}&before=${c}`);
    el._msgs = (0, shared.sameMessages)(el._renderedMsgs || [], r.messages || []); el._plan = r.plan; el._generation = r.generation; el._liveEarlier = r.earlier || 0;
    (0, shared.keepThread)("h:" + hid, el._msgs, el._plan);
    el._redraw = () => { if (mine()) (0, shared.drawThread)((0, shared.threadMsgs)(el), el, globalThis.DuomuI18n?.t("hist.empty") ?? "这个会话没有消息。"); };
    el._redraw();
    seeRecord();
  }
  const RESUME = { claude: (s) => ["--resume", s], codex: (s) => ["resume", s], agy: (s) => ["--conversation", s] };
  async function continueHist(hid) {
    const h = historyEntry(hid);
    if (!h || !RESUME[h.kind] || (lifecycleID(hid) && (isArchivedHistory(h) || !h.stopped_at || !h.cwd))) return;
    const b = (0, shared.$)("#x-takeover");
    b.disabled = true; b.textContent = globalThis.DuomuI18n?.t("hist.opening") ?? "正在打开…";
    try {
      const r = await (0, shared.api)("/api/agents", { body: {
        kind: h.kind, cwd: h.cwd, machine: h.machine || "", name: "", label: histName(h).slice(0, 40), args: RESUME[h.kind](h.session),
      } });
      if (r.warning) (0, shared.toast)(r.warning);
      if (!lifecycleID(hid)) {
        await (0, shared.api)(`/api/history/${encodeURIComponent(h.id)}/delete`, { body: {} }).catch(() => {});
        hist = hist.filter((x) => x.id !== h.id);
        lastHistSig = "";
      }
      renderHist();
      (0, shared.replaceHash)("#/p/" + encodeURIComponent(r.pane_id));
      (0, shared.route)();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      renderHistHead(hid);
    }
  }
  (0, shared.$)("#x-forget").addEventListener("click", async () => {
    const hid = extCur?.startsWith("h:") && extCur.slice(2);
    if (!hid) return;
    try { await (0, shared.api)(`/api/history/${encodeURIComponent(hid)}/delete`, { body: {} }); } catch (err) { (0, shared.toast)(err.message, "attn"); return; }
    hist = hist.filter((x) => x.id !== hid);
    lastHistSig = "";
    renderHist();
    if (shared.store.get("last") === location.hash) shared.store.set("last", duomuMainRoute.home);
    (0, shared.goBack)(true);
  });
  // A worker whose pane had closed before its page opened: that page moves on
  // to the record it left, which is saved seconds after the pane goes.
  const RECORD_POLL_MS = 1000, RECORD_WAIT_MS = 60_000;
  let recordWait = null;
  function openRecordOf(pane) {
    clearTimeout(recordWait?.timer);
    recordWait = { pane, until: Date.now() + RECORD_WAIT_MS };
    void pollRecord(recordWait);
  }
  async function pollRecord(wait) {
    await loadHistory();
    if (recordWait === wait && Date.now() < wait.until) wait.timer = setTimeout(() => void pollRecord(wait), RECORD_POLL_MS);
  }
  // Runs after each load of the ended sessions, so a late record still opens.
  function followRecord() {
    if (!recordWait) return;
    if (shared.view !== "pane" || shared.current !== recordWait.pane || (0, shared.$)("#gone").hidden) {
      clearTimeout(recordWait.timer);
      recordWait = null;
      return;
    }
    const workers = shared.sup.workers;
    recordWait.worker ||= workers.filter((w) => w.pane_id === recordWait.pane)
      .reduce((a, b) => (a && Date.parse(a.created_at) >= Date.parse(b.created_at) ? a : b), null);
    const first = recordWait.worker;
    if (!first) return;
    const w = workers.find((x) => x.name === first.name && x.created_at === first.created_at) || first;
    // The retry button of a failed conversation session is on this page.
    if (w.conv && w.failed_trigger) return;
    const h = workerRecord(w);
    if (!h) {
      // It left no record: this page is all there is.
      if (w.ended && (!w.session || Date.now() >= recordWait.until)) seeWorker(w);
      return;
    }
    clearTimeout(recordWait.timer);
    recordWait = null;
    (0, shared.replaceHash)("#/h/" + encodeURIComponent(h.id));
    (0, shared.route)();
  }
  // A session that died at work stays marked until you have its record in
  // front of you, or its computer says the conversation is no longer there.
  function seeRecord() {
    const el = (0, shared.$)("#x-thread");
    if (shared.view !== "ext" || !extCur?.startsWith("h:") || !(el._msgs || el._transcriptGone)) return;
    const h = historyEntry(extCur.slice(2));
    if (!h) return;
    for (const w of shared.sup.workers) {
      if (sameSession(w, h) || workerRecord(w)?.id === h.id) seeWorker(w);
    }
  }
  const workerSeenAt = new Map();
  function seeWorker(w) {
    const key = w.name + "|" + w.created_at;
    // One not known to have ended yet is noted, so its exit is no news.
    if ((w.ended ? !w.died_mid_turn : (0, shared.liveWorkerPane)(w)) || document.hidden || Date.now() - (workerSeenAt.get(key) || 0) < 3000) return;
    workerSeenAt.set(key, Date.now());
    (0, shared.api)("/api/seen", { body: { worker: w.name, created_at: w.created_at }, hub: false }).catch(() => workerSeenAt.delete(key));
  }
  document.addEventListener("visibilitychange", seeRecord);
  const extName = (e) => e.title || (e.cwd ? e.cwd.split("/").filter(Boolean).pop() : "") || shared.KIND_LABEL[e.kind] || e.kind;
  // The sidebar lists sessions by project (the repository they run in), what
  // needs you on top. The view shows them all, one computer's, or by what
  // you need: what needs you, what just finished, what is going on now
  // (herdr agents, yours and Duomu's, and other apps' running sessions),
  // what rests, then what you did lately (other apps' resting conversations
  // and ended herdr sessions, merged). A kind narrows to one agent or the
  // terminals.
  const RECENT_N = 8;
  const FOLDER_SVG = '<svg class="gico" viewBox="0 0 24 24"><path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z"/></svg>';
  const SIDE_KINDS = [...shared.AGENT_KINDS, ["term", "终端"]];
});
