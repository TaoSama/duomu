duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get isOpenTask() { return isOpenTask; },
    get taskWorkers() { return taskWorkers; },
    get chatWorkerLinks() { return chatWorkerLinks; },
    get workerHref() { return workerHref; },
    get workerLinkHTML() { return workerLinkHTML; },
    get memEditing() { return memEditing; }, set memEditing(value) { memEditing = value; },
    get memSig() { return memSig; },
    get memParked() { return memParked; }, set memParked(value) { memParked = value; },
    get ensureMemPath() { return ensureMemPath; },
    get invalidateMemText() { return invalidateMemText; },
    get rearmDoneGroup() { return rearmDoneGroup; },
    get reloadOpenDoneGroup() { return reloadOpenDoneGroup; },
    get memHTML() { return memHTML; },
    get memSearchInputFocused() { return memSearchInputFocused; },
    get inboxHTML() { return inboxHTML; },
    get toggleLarkThread() { return toggleLarkThread; },
    get deleteEventThread() { return deleteEventThread; },
    get threadsHTML() { return threadsHTML; },
    get hooksHTML() { return hooksHTML; },
    get policyRow() { return policyRow; },
  };

  // ───────────────────────────── memory: what Duomu keeps between sessions
  const isOpenTask = (f) => /^tasks\/[^/]+\.md$/.test(f.name); // tasks/done/ holds finished ones
  // A task names the workers on it (a name can be reused: the newest one).
  function taskWorkers(text, workerIndex) {
    const latestByName = workerIndex?.latestByName;
    if (latestByName) {
      if (!latestByName.size || !text) return [];
      const seen = new Set();
      const out = [];
      for (const tok of text.match(/[\w-]+/g) || []) {
        if (seen.has(tok)) continue;
        const w = latestByName.get(tok);
        if (w) { seen.add(tok); out.push(w); }
      }
      return out;
    }
    const names = new Set(text?.match(/[\w-]+/g));
    const latest = new Map();
    for (const w of shared.sup.workers) {
      if (names.has(w.name) && (!latest.has(w.name) || new Date(w.created_at) > new Date(latest.get(w.name).created_at))) latest.set(w.name, w);
    }
    return [...latest.values()];
  }
  // A worker's session: live, or the one it ended with.
  function workerHref(w, pane = (0, shared.liveWorkerPane)(w)?.pane_id || "") {
    const past = !pane && (0, shared.workerRecord)(w);
    return pane ? `#/p/${encodeURIComponent(pane)}` : past ? `#/h/${encodeURIComponent(past.id)}` : "";
  }
  // A worker as a link to its session, with its state.
  function workerLinkHTML(w, { cls = "", name = (0, shared.workerLabel)(w), more = "", href = workerHref(w) } = {}) {
    const st = (0, shared.workerStatus)(w);
    return `<a ${cls ? `class="${cls}"` : ""} ${href ? `href="${href}"` : ""} title="${(0, shared.esc)((0, shared.workerLabel)(w) + " · " + (shared.KIND_LABEL[w.kind] || w.kind) + " · " + (shared.STATUS_LABEL[st] || st))}"><span class="dot ${(0, shared.esc)(st)}"></span>${(0, shared.esc)(name)}${more ? `<span class="k">${(0, shared.esc)(more)}</span>` : ""}</a>`;
  }
  // Resolve mentions once per draw, shared by the chat and its reply run.
  function chatWorkerLinks() {
    const byName = new Map(), history = new Map(), resolved = new WeakMap();
    const add = (w, start, end, href, live = false) => {
      const rows = byName.get(w.name) || [];
      const html = href && workerLinkHTML(w, { cls: "chat-ref", name: w.name, href });
      rows.push({ start, end, href, html, live });
      byName.set(w.name, rows);
    };
    for (const h of shared.hist) {
      if (h.hub || !h.name || !h.session) continue;
      const rows = history.get(h.name) || [];
      rows.push(h);
      history.set(h.name, rows);
      if (h.worker_created_at) add({ ...h, ended: true, status: "done" }, Date.parse(h.worker_created_at), Date.parse(h.ended), `#/h/${encodeURIComponent(h.id)}`);
    }
    for (const w of shared.sup.workers) {
      const pane = (0, shared.liveWorkerPane)(w)?.pane_id;
      const start = Date.parse(w.created_at);
      const past = !pane && (history.get(w.name) || []).filter((h) =>
        Date.parse(h.ended) >= start && (!w.session || h.session === w.session) &&
        (h.worker_created_at ? Date.parse(h.worker_created_at) === start : !!w.session));
      const href = pane ? `#/p/${encodeURIComponent(pane)}` : past?.length === 1 ? `#/h/${encodeURIComponent(past[0].id)}` : "";
      add(w, start, Infinity, href, !!pane);
    }
    if (!byName.size) return () => [];
    return (entry) => {
      if (resolved.has(entry)) return resolved.get(entry);
      const links = [], at = Date.parse(entry.at);
      for (const name of new Set(entry.text?.match(/[\w-]+/g))) {
        let best = null, ambiguous = false;
        for (const row of byName.get(name) || []) {
          if (!(row.start <= at && at <= row.end)) continue;
          if (!best || row.start > best.start) {
            best = row; ambiguous = false;
          } else if (row.start === best.start && row.href) {
            if (!best.href || (row.live && !best.live)) {
              best = row; ambiguous = false;
            } else if (row.live === best.live && row.href !== best.href) {
              ambiguous = true;
            }
          }
        }
        if (!ambiguous && best?.html) links.push([name, best.html]);
      }
      resolved.set(entry, links);
      return links;
    };
  }
  // The workers on a task, live, each opening its session.
  function taskCrewHTML(ws) {
    return ws.length ? `<span class="mem-crew">${ws.map((w) => workerLinkHTML(w)).join("")}</span>` : "";
  }
  let memEditing = false;
  // Workers' states count too: the task cards show them.
  const memSig = (r) => (globalThis.DuomuI18n?.getLang?.() || "zh") + "|" + JSON.stringify(r) + shared.sup.workers.map((w) => w.name + ":" + (0, shared.workerStatus)(w)).join();
  // memoryHTML renders every file's markdown; the last result is kept, and
  // made while idle when the data arrives, so opening the tab only draws it.
  let memDrawn = { sig: "", html: "" };
  let memParked = null;
  // Summary responses omit heavy bodies; full texts are fetched on first
  // expand and cached here keyed by file version so external edits invalidate
  // stale bodies instead of letting an old cache shadow newer content.
  const memFullTexts = new Map(); // path -> { text, mod, size }
  const memInflight = new Map();
  let memDoneFiles = [];
  let memDoneLoaded = false;
  let memDoneInflight = null;
  // The completed-task group's expanded intent. The details node is rebuilt on
  // every render (and parked across tab switches), so its open state cannot
  // survive without an explicit flag; toggling the group updates it.
  let memDoneKeepOpen = false;
  // Done signature reconciled by the last successful full load, and the
  // generation of that load. A summary whose done signature no longer matches
  // re-arms the latch so externally archived/deleted tasks are fetched again;
  // the generation makes a stale in-flight response discard itself. The
  // signature prefers the hub's name+size+mtime digest, which also detects a
  // same-count swap, and falls back to the count for older hubs without the
  // digest.
  let memDoneSig = null;
  let memDoneGen = 0;
  const doneSigOf = (r) => {
    if (!r) return "";
    if (r.done_sig != null && r.done_sig !== "") return r.done_sig;
    return r.done_count == null ? "" : "count:" + r.done_count;
  };
  const memDreamKey = (name) => "dreams/" + name;
  const memVersion = (f) => String(f?.mod ?? "") + "|" + String(f?.size ?? 0);
  const hydrateMemFile = (f) => {
    if (!f?.summary_only) return f;
    const cached = memFullTexts.get(f.name);
    // Only reuse a cached body when the listing still reports the same
    // version; a changed mod/size means the cache is stale and must be refetched.
    if (!cached || cached.version !== memVersion(f)) return f;
    return { ...f, text: cached.text, summary_only: false };
  };
  const fetchMemFile = (path, versionInfo) => {
    const cached = memFullTexts.get(path);
    // An empty version (no listing entry, e.g. a dream outside the summary)
    // must not force a refetch: reuse the cached body when we cannot compare.
    const wanted = versionInfo?.mod ? memVersion(versionInfo) : "";
    if (cached && (!wanted || cached.version === wanted)) {
      return Promise.resolve(cached.text);
    }
    if (!memInflight.has(path)) {
      memInflight.set(path, (0, shared.api)("/api/super/memory?file=" + encodeURIComponent(path))
        .then((r) => {
          const file = r.file || {};
          const text = file.text ?? "";
          memFullTexts.set(path, { text, version: memVersion(file) });
          return text;
        })
        .finally(() => memInflight.delete(path)));
    }
    return memInflight.get(path);
  };
  // Drop every cached body whose version no longer matches the current
  // listing, and remove entries for files that disappeared. Dreams and the
  // lazily loaded done group live under different keys, so callers must pass
  // all three sources or their cached bodies would be evicted on every redraw.
  const pruneMemTextCache = (files) => {
    const live = new Map((files || []).map((f) => [f.name, memVersion(f)]));
    for (const [path, entry] of memFullTexts) {
      const current = live.get(path);
      if (current === undefined || (current && entry.version !== current)) {
        memFullTexts.delete(path);
      }
    }
  };
  // Drop cached bodies after an explicit save/delete so the next render
  // refetches the authoritative content instead of showing stale text.
  // Clear the one-shot done-loading state and invalidate any in-flight load.
  function resetDoneLatch() {
    memDoneLoaded = false;
    memDoneSig = null;
    memDoneGen++;
    memDoneInflight = null;
  }
  function invalidateMemText(path) {
    if (!path) {
      memFullTexts.clear();
      resetDoneLatch();
      memDoneFiles = [];
      return;
    }
    memFullTexts.delete(path);
    if (path.startsWith("tasks/done/")) {
      resetDoneLatch();
      memDoneFiles = memDoneFiles.filter((f) => f.name !== path);
    }
  }
  // Re-arm the done latch when the summary's done signature no longer matches
  // the last full load, so external archives/deletes (including same-count
  // swaps visible only through the digest) are picked up. Bumping the
  // generation invalidates any in-flight stale full=1 response.
  const rearmDoneIfChanged = (r) => {
    if (!memDoneLoaded) return false;
    const want = doneSigOf(r);
    if (!want || want === memDoneSig) return false;
    resetDoneLatch();
    return true;
  };
  const redrawMemBody = () => {
    const body = (0, shared.$)("#auto-body");
    const r = shared.autoData.memory;
    if (!body || !r) return;
    const onMemoryTab = (0, shared.shownAutoTab)() === "memory";
    const doneWasOpen = onMemoryTab && (memDoneKeepOpen || !!body.querySelector("details.mem-done")?.open);
    rearmDoneIfChanged(r);
    const liveFiles = [
      ...(r.files || []),
      ...(r.dreams || []).map((d) => ({ name: memDreamKey(d.name), mod: d.mod, size: d.size })),
      ...memDoneFiles,
    ];
    pruneMemTextCache(liveFiles);
    // The cached HTML and any nodes parked for a tab switch predate this state:
    // a lazy card body or a full=1 response can resolve while another auto tab
    // is shown. Invalidate them regardless of the active tab so the next memory
    // mount rebuilds from memFullTexts instead of restoring a "loading"
    // placeholder; only the DOM write itself is gated on the memory tab.
    memDrawn = { sig: "", html: "" };
    shared.memParked = null;
    if (!onMemoryTab) return;
    const openPaths = new Set([...(body.querySelectorAll?.(".mem-fold[open][data-path]") || [])].map((d) => d.dataset.path));
    const restoreView = globalThis.duomuViewState?.captureViewState(body, {
      focusAttrs: [(el) => {
        const p = el.closest?.("details[data-path]")?.dataset.path;
        return p ? `details[data-path="${CSS.escape(p)}"] > summary` : "";
      }],
    });
    const sig = memSig(r);
    body._memSig = sig;
    body.innerHTML = (0, shared.memHTML)(r, sig);
    for (const d of body.querySelectorAll?.(".mem-fold[data-path]") || []) {
      if (openPaths.has(d.dataset.path)) d.open = true;
    }
    // Keep an expanded done group live across the redraw: re-fetch a re-armed
    // placeholder, or reopen an already loaded group.
    if (doneWasOpen && r.done_count) {
      if (!memDoneLoaded) void ensureDoneFiles();
      else {
        const reopened = body.querySelector?.('details.mem-done[data-path="tasks/done/"]');
        if (reopened) reopened.open = true;
      }
    }
    restoreView?.();
  };

  // Production poll hook (drawAuto → memHTML), called before the memory HTML is
  // rebuilt. Re-arms the done latch when the summary's done signature changed,
  // so a redraw driven by the 5s summary poll picks up external archives/deletes.
  function rearmDoneGroup(r) {
    return rearmDoneIfChanged(r);
  }
  // Production poll hook, called after the poll renderer replaced the DOM. The
  // expand-intent flag (not the rebuilt node's open attribute) is the source of
  // truth: a failed load clears the flag, and a poll that reopens the details
  // while restoring open states must not turn that into another full=1. An
  // already loaded group is simply reopened so the intent survives a tab
  // switch even though the details node was rebuilt.
  function reloadOpenDoneGroup(r) {
    const body = (0, shared.$)("#auto-body");
    const box = body?.querySelector('details.mem-done[data-path="tasks/done/"]');
    if (!memDoneKeepOpen) {
      if (box?.open) box.open = false; // honor a failure/collapse across a rebuild
      return Promise.resolve();
    }
    if (box && !box.open) box.open = true;
    if (!r?.done_count || memDoneLoaded) return Promise.resolve();
    // Return the loader promise so callers/tests can await it; drawAuto invokes
    // it without awaiting, so production remains fire-and-forget.
    return ensureDoneFiles();
  }

  // Memory full-text search served from the hub's FTS5 index. Remote hits are
  // snippet-only by default, so the payload stays light.
  const memSearch = {
    query: "", timer: 0, req: null, pending: false,
    files: [], dreams: [], totalFiles: 0, totalHits: 0, truncated: false,
  };
  const memSearchActive = () => memSearch.query.trim() !== "";
  const memSearchMetaText = () => {
    if (memSearch.pending) return globalThis.DuomuI18n?.t("mem.searchPending") ?? "搜索中…";
    if (!memSearchActive()) return "";
    const head = globalThis.DuomuI18n?.t("mem.searchMeta", { files: memSearch.totalFiles, hits: memSearch.totalHits })
      ?? `${memSearch.totalFiles} 个文件 · ${memSearch.totalHits} 处命中`;
    return memSearch.truncated
      ? head + (globalThis.DuomuI18n?.t("mem.searchTruncatedNote") ?? "（结果过多，仅显示部分）")
      : head;
  };
  // The toolbar is a persistent node: keystrokes only refresh the results
  // region and this status line, never the <input>, so IME composition and
  // focus survive every redraw. This runs only on full mount/redraw, so it
  // renders the current query state (value, clear button, status) without
  // disturbing a focused input's in-flight composition.
  function memSearchToolbarHTML() {
    const query = memSearch.query;
    const meta = memSearchMetaText();
    return `<div class="mem-search-bar"><div class="mem-search input-group">
        ${(0, shared.ico)("search")}
        <input type="search" data-mem-search autocomplete="off" spellcheck="false"
          value="${(0, shared.esc)(query)}"
          placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("mem.searchPh") ?? "搜索记忆和做梦日记…")}"
          aria-label="${(0, shared.esc)(globalThis.DuomuI18n?.t("mem.searchAria") ?? "搜索记忆")}">
        <button type="button" class="mem-search-clr" data-mem-search-clear${memSearchActive() ? "" : " hidden"}
          aria-label="${(0, shared.esc)(globalThis.DuomuI18n?.t("mem.clearSearch") ?? "清空搜索")}">${(0, shared.ico)("x")}</button>
      </div><span class="mem-search-meta"${meta ? "" : " hidden"}>${(0, shared.esc)(meta)}</span></div>`;
  }
  function memSearchHitHTML(f) {
    const sub = f.snippet || f.preview || "";
    return `<div class="mem-search-hit" data-path="${(0, shared.esc)(f.name)}">
        <div class="mem-search-hit-head">
          <span class="mono mem-name" title="${(0, shared.esc)(f.name)}">${(0, shared.esc)(f.title || f.name)}</span>
          ${f.hits ? `<span class="mem-hit-cnt">${f.hits}</span>` : ""}
          <span class="muted mem-size">${dayTime(f.mod)}</span>
        </div>
        ${sub ? `<div class="mem-search-snip">${(0, shared.esc)(sub)}</div>` : ""}
      </div>`;
  }
  function memSearchBodyHTML() {
    if (memSearch.pending) return "";
    const files = memSearch.files, dreams = memSearch.dreams;
    if (!files.length && !dreams.length) {
      return `<div class="card"><div class="mem-search-empty">${(0, shared.esc)(globalThis.DuomuI18n?.t("mem.searchEmpty") ?? "没有匹配的记忆")}</div></div>`;
    }
    const group = (title, list) => list.length
      ? `<h4 class="mem-h">${(0, shared.esc)(title)}</h4><div class="card">${list.map(memSearchHitHTML).join("")}</div>`
      : "";
    return group(globalThis.DuomuI18n?.t("mem.grpSearchFiles") ?? "记忆文件", files)
      + group(globalThis.DuomuI18n?.t("mem.dreamLogs") ?? "做梦日记", dreams);
  }
  // Patch only the toolbar status line and clear button; the input is untouched.
  function memRenderToolbarMeta() {
    const bar = (0, shared.$)("#auto-body .mem-search-bar");
    if (!bar) return;
    const meta = bar.querySelector(".mem-search-meta");
    const text = memSearchMetaText();
    if (meta) {
      meta.textContent = text;
      meta.hidden = !text;
    }
    const clr = bar.querySelector("[data-mem-search-clear]");
    if (clr) clr.hidden = !memSearchActive();
  }
  function memRenderBody(html) {
    const region = (0, shared.$)("#auto-body .mem-view-body");
    if (region) region.innerHTML = html;
  }
  // Full redraw only when the toolbar does not exist yet (tab open / data
  // poll). Once mounted, keystrokes and search results use targeted patches.
  function redrawMemView() {
    const body = (0, shared.$)("#auto-body");
    if (!body || (0, shared.shownAutoTab)() !== "memory" || !shared.autoData.memory) {
      shared.memParked = null;
      return;
    }
    if (body.querySelector("[data-mem-search]")) {
      memRenderToolbarMeta();
      memRenderBody(memSearchActive() ? memSearchBodyHTML() : memNormalBodyHTML(shared.autoData.memory));
      return;
    }
    const prevQuery = memSearch.query;
    body._memSig = "";
    (0, shared.drawAuto)(shared.autoData.memory);
    const next = body.querySelector("[data-mem-search]");
    if (next) {
      if (prevQuery) next.value = prevQuery;
      memRenderToolbarMeta();
    }
  }
  // Poll-driven redraws must not destroy a focused search input mid-composition.
  function memSearchInputFocused() {
    const input = (0, shared.$)("#auto-body [data-mem-search]");
    return !!input && document.activeElement === input;
  }
  async function runMemSearch(trimmed) {
    const req = memSearch.req = new AbortController();
    try {
      const res = await (0, shared.api)("/api/super/memory/search?q=" + encodeURIComponent(trimmed) + "&limit=60", { signal: req.signal });
      if (req.signal.aborted || memSearch.query.trim() !== trimmed) return;
      memSearch.files = res.files || [];
      memSearch.dreams = res.dreams || [];
      memSearch.totalFiles = Number(res.total_files) || 0;
      memSearch.totalHits = Number(res.total_hits) || 0;
      memSearch.truncated = !!res.truncated;
      memSearch.pending = false;
      memRenderToolbarMeta();
      memRenderBody(memSearchBodyHTML());
    } catch (err) {
      if (req.signal.aborted || memSearch.query.trim() !== trimmed) return;
      memSearch.pending = false;
      memRenderToolbarMeta();
      memRenderBody(memSearchBodyHTML());
      (0, shared.toast)(err.message, "attn");
    } finally {
      if (memSearch.req === req) memSearch.req = null;
    }
  }
  // Keep the mounted <input> text in sync with programmatic query changes.
  // Keystrokes arrive with input.value already equal to query, so the guard
  // makes this a no-op while typing/composing; only clear/hit-click (where the
  // node keeps stale text after setMemSearch("")) actually rewrites the value.
  function syncMemSearchInput(query) {
    const input = (0, shared.$)("#auto-body [data-mem-search]");
    if (input && input.value !== query) input.value = query;
  }
  function setMemSearch(query) {
    memSearch.query = query;
    syncMemSearchInput(query);
    shared.memParked = null;
    memSearch.req?.abort();
    clearTimeout(memSearch.timer);
    memSearch.timer = 0;
    const trimmed = query.trim();
    if (!trimmed) {
      memSearch.pending = false;
      memSearch.files = []; memSearch.dreams = [];
      memSearch.totalFiles = 0; memSearch.totalHits = 0; memSearch.truncated = false;
      redrawMemView();
      return;
    }
    // Targeted refresh: the existing input keeps DOM identity, focus, and any
    // in-progress IME composition.
    memSearch.pending = true;
    memRenderToolbarMeta();
    memRenderBody("");
    memSearch.timer = setTimeout(() => {
      memSearch.timer = 0;
      void runMemSearch(trimmed);
    }, 200);
  }
  (0, shared.$)("#auto-body").addEventListener("input", (e) => {
    if (e.target.matches?.("[data-mem-search]")) setMemSearch(e.target.value);
  });
  (0, shared.$)("#auto-body").addEventListener("click", (e) => {
    if (e.target.closest?.("[data-mem-search-clear]")) {
      setMemSearch("");
      (0, shared.$)("#auto-body [data-mem-search]")?.focus();
      return;
    }
    const hit = e.target.closest?.(".mem-search-hit");
    if (hit) openMemHit(hit.dataset.path);
  });
  // Summary-mode cards and dream journals fetch their body on first expand.
  // The <details> toggle event never bubbles, so listen in the capture phase:
  // a plain delegated listener on #auto-body would miss native toggles entirely,
  // and the expand-intent flag below would drift from the user's real action.
  (0, shared.$)("#auto-body").addEventListener("toggle", (e) => {
    const lazyCard = e.target.closest?.("details[data-lazy]");
    if (lazyCard?.open) void ensureLazyMemCard(lazyCard);
    // Scope by the group data-path: the timers tab's "Ended" details reuses the
    // mem-done class (with data-ended-timers), and this listener is delegated
    // on the persistent #auto-body, so an unscoped selector would let timer
    // toggles overwrite the memory group's expand intent.
    const doneBox = e.target.closest?.('details.mem-done[data-path="tasks/done/"]');
    if (doneBox) {
      // Track the expand intent independently of the node, which is rebuilt on
      // every redraw and parked while another auto tab is shown.
      memDoneKeepOpen = !!doneBox.open;
      if (doneBox.open && doneBox.hasAttribute("data-done-lazy")) void ensureDoneFiles(doneBox);
    }
  }, true);
  // Deep links (#/auto/memory?file=) land before the lazy body exists; load the
  // done group or the single file first, then let the normal reveal focus it.
  async function ensureMemPath(path) {
    if (!path) return;
    const body = (0, shared.$)("#auto-body");
    if (path.startsWith("tasks/done/") && !memDoneLoaded) {
      const doneEl = body.querySelector('details.mem-done[data-path="tasks/done/"]');
      if (doneEl) {
        memDoneKeepOpen = true;
        doneEl.open = true;
        await ensureDoneFiles(doneEl);
      }
    }
    const card = body.querySelector(`.mem-fold[data-path="${CSS.escape(path)}"]`);
    if (card?.dataset.lazy) {
      card.open = true;
      await ensureLazyMemCard(card, { reveal: true });
    } else if (card) {
      card.open = true;
      (0, shared.markProgrammaticScroll)?.();
      card.scrollIntoView?.({ behavior: "smooth", block: "start" });
    }
  }
  async function ensureLazyMemCard(cardEl, { reveal = false } = {}) {
    const path = cardEl.dataset.path;
    const hint = cardEl.querySelector(".mem-lazy-hint");
    if (hint) hint.textContent = globalThis.DuomuI18n?.t("mem.loadingBody") ?? "正在读取正文…";
    try {
      const listing = (shared.autoData.memory?.files || [])
        .concat(memDoneFiles)
        .find((f) => f.name === path) || {};
      await fetchMemFile(path, listing);
      redrawMemBody();
      const reopened = (0, shared.$)(`#auto-body .mem-fold[data-path="${CSS.escape(path)}"]`);
      if (reopened) {
        reopened.open = true;
        if (reveal) {
          (0, shared.markProgrammaticScroll)?.();
          reopened.scrollIntoView?.({ behavior: "smooth", block: "start" });
        }
      }
    } catch (err) {
      cardEl.open = false;
      if (hint) hint.textContent = globalThis.DuomuI18n?.t("mem.loadBodyFail") ?? "正文读取失败，再点一次重试";
      (0, shared.toast)(err.message, "attn");
    }
  }
  // Single-flight loader for the completed-task group; concurrent toggles and
  // deep links share one full=1 request. The generation guard makes a response
  // that lost the race to a newer load discard itself instead of overwriting
  // fresher state. Failures toast and resolve (callers fire-and-forget) rather
  // than producing an unhandled rejection.
  function ensureDoneFiles(doneEl) {
    const currentSig = doneSigOf(shared.autoData.memory);
    if (memDoneLoaded && (!currentSig || currentSig === memDoneSig)) {
      return Promise.resolve();
    }
    if (memDoneInflight) return memDoneInflight;
    const gen = ++memDoneGen;
    const hint = doneEl?.querySelector(".mem-lazy-hint");
    if (hint) hint.textContent = globalThis.DuomuI18n?.t("mem.loadingDone") ?? "正在读取已完成任务…";
    memDoneInflight = (async () => {
      try {
        const full = await (0, shared.api)("/api/super/memory?full=1");
        if (gen !== memDoneGen) return; // superseded; a newer load owns the state
        shared.autoData.memory = { ...shared.autoData.memory, ...full };
        // Keep only the done group as an extra data source; the normal
        // summary files stay owned by autoData.memory to avoid duplicates.
        memDoneFiles = (full.files || []).filter((f) => f.name.startsWith("tasks/done/"));
        for (const f of full.files || []) {
          if (f.text) memFullTexts.set(f.name, { text: f.text, version: memVersion(f) });
        }
        for (const d of full.dreams || []) {
          if (d.text) memFullTexts.set(memDreamKey(d.name), { text: d.text, version: memVersion(d) });
        }
        // Reconcile against the same signature shape the summary poll uses:
        // the hub digest when present, otherwise the count for older hubs.
        memDoneSig = doneSigOf(full);
        memDoneLoaded = true;
        redrawMemBody();
        const reopened = (0, shared.$)('#auto-body details.mem-done[data-path="tasks/done/"]');
        if (reopened) { memDoneKeepOpen = true; reopened.open = true; }
      } catch (err) {
        if (gen !== memDoneGen) return;
        // Drop the expand intent on failure: otherwise a poll that restores the
        // details open state would issue another heavy full=1 without any user
        // action. Require an explicit reopen to retry. The no-arg poll path has
        // no doneEl, so also close whatever group node is mounted.
        memDoneKeepOpen = false;
        if (doneEl) doneEl.open = false;
        const mounted = (0, shared.$)('#auto-body details.mem-done[data-path="tasks/done/"]');
        if (mounted && mounted.open) mounted.open = false;
        if (hint) hint.textContent = globalThis.DuomuI18n?.t("mem.loadBodyFail") ?? "正文读取失败，再点一次重试";
        (0, shared.toast)(err.message, "attn");
      } finally {
        if (gen === memDoneGen) memDoneInflight = null;
      }
    })();
    return memDoneInflight;
  }
  // Clear the search, restore the normal grouped view, then expand and scroll
  // to the file the snippet came from. Done-task hits trigger lazy loading
  // because default summary responses omit their cards.
  function openMemHit(path) {
    if (!path) return;
    setMemSearch("");
    requestAnimationFrame(async () => {
      const body = (0, shared.$)("#auto-body");
      let target = body.querySelector(`.mem-fold[data-path="${CSS.escape(path)}"]`);
      if (!target && path.startsWith("tasks/done/")) {
        await ensureMemPath(path);
        target = body.querySelector(`.mem-fold[data-path="${CSS.escape(path)}"]`);
      }
      if (target) {
        target.closest(".mem-done") && (target.closest(".mem-done").open = true);
        target.open = true;
        if (target.dataset.lazy) void ensureLazyMemCard(target);
        target.scrollIntoView({ behavior: "smooth", block: "start" });
        return;
      }
      // Dream journals render as plain details without a data-path.
      const base = path.replace(/\.md$/, "");
      for (const dEl of body.querySelectorAll(".mem-view-body details")) {
        if (dEl.textContent.includes(base)) {
          dEl.open = true;
          if (dEl.dataset.lazy) void ensureLazyMemCard(dEl);
          dEl.scrollIntoView({ behavior: "smooth", block: "start" });
          break;
        }
      }
    });
  }
  // Normal memory content without the persistent search toolbar, so targeted
  // re-renders can swap only the body region.
  function memNormalBodyHTML(r) {
    return memoryHTML(r);
  }
  function memHTML(r, sig = memSig(r)) {
    const body = memSearchActive() ? memSearchBodyHTML() : (() => {
      if (memDrawn.sig !== sig) memDrawn = { sig, html: memoryHTML(r) };
      return memDrawn.html;
    })();
    return memSearchToolbarHTML() + `<div class="mem-view-body">${body}</div>`;
  }
  const kb = (n) => (n / 1024).toFixed(1) + " KB";
  const kbNum = (n) => (n / 1024).toFixed(1);
  const kbCap = (n) => (n % 1024 === 0 ? String(n / 1024) : (n / 1024).toFixed(1)) + " KB";
  const enShortDate = (() => {
    let fmt, fmtTz = "";
    return (d) => {
      if (isNaN(d)) return "Invalid Date";
      const tz = globalThis.window?.duomuTime?.localTimeZone?.() ?? new Intl.DateTimeFormat().resolvedOptions?.()?.timeZone ?? "";
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" });
      }
      return fmt.format(d);
    };
  })();
  const dayTime = (t) => {
    const d = new Date(t), today = new Date().toDateString(), tmr = new Date(Date.now() + 864e5).toDateString();
    const hm = d.toTimeString().slice(0, 5);
    if (d.toDateString() === today) return globalThis.DuomuI18n?.t("mem.today", { hm }) ?? ("今天 " + hm);
    if (d.toDateString() === tmr) return globalThis.DuomuI18n?.t("mem.tomorrow", { hm }) ?? ("明天 " + hm);
    if (globalThis.DuomuI18n?.isEn?.()) return enShortDate(d) + " " + hm;
    return `${d.getMonth() + 1}月${d.getDate()}日 ${hm}`;
  };
  function memoryHTML(r) {
    // Deduplicate by name: after a full=1 load the listing may already contain
    // done files, and memDoneFiles must not render the same card twice.
    const seenNames = new Set();
    const files = [];
    for (const f of (r.files || []).map(hydrateMemFile)) {
      if (seenNames.has(f.name)) continue;
      seenNames.add(f.name);
      files.push(f);
    }
    if (memDoneLoaded) {
      for (const f of memDoneFiles.map(hydrateMemFile)) {
        if (seenNames.has(f.name)) continue;
        seenNames.add(f.name);
        files.push(f);
      }
    }
    const by = (f) => files.filter(f);
    const dream = r.dreaming
      ? (globalThis.DuomuI18n?.t("mem.dreamingBanner") ?? "<b>Duomu 正在做梦</b>：回顾最近的对话，整理记忆。整理完会自己醒来，期间的消息会先攒着。")
      : (globalThis.DuomuI18n?.t("mem.lastDream", {
        last: r.last_dream ? dayTime(r.last_dream) : (globalThis.DuomuI18n?.t("mem.notYet") ?? "还没有"),
        next: r.next_dream ? (globalThis.DuomuI18n?.t("mem.nextDreamCond", { time: dayTime(r.next_dream) }) ?? (dayTime(r.next_dream) + "（当天有新对话才会做）")) : (globalThis.DuomuI18n?.t("mem.off") ?? "已关闭"),
      }) ?? `上次做梦：${r.last_dream ? dayTime(r.last_dream) : "还没有"}　·　下次：${r.next_dream ? dayTime(r.next_dream) + "（当天有新对话才会做）" : "已关闭"}`);
    const firstLine = (t, dflt) => t.split("\n").filter((l) => !/^\s*#/.test(l)).map((l) => l.replace(/^[>*\-\s]+/, "").replace(/`|\*\*/g, "").trim()).find(Boolean) || dflt;
    const crew = (f) => taskCrewHTML(taskWorkers(f.text));
    const projectNoteSlug = (name) => {
      const m = /^notes\/([^/]+)\.md$/i.exec(String(name || ""));
      return m && m[1].toLowerCase() !== "index" ? m[1] : "";
    };
    const projectNoteTag = (f) => {
      const slug = projectNoteSlug(f?.name);
      if (!slug) return "";
      const over2k = Number(f.size || 0) > 2048;
      const lbl = over2k
        ? (globalThis.DuomuI18n?.t("scopes.noteFtsTag") ?? "超出 2 KB · 可按关键词召回")
        : (globalThis.DuomuI18n?.t("scopes.noteDirectTag") ?? "可直接使用");
      return `<span class="mem-note-tag${over2k ? " is-fts" : ""}">${(0, shared.esc)(lbl)}</span>`;
    };
    const projectNoteCfgBtn = (f) => {
      const slug = projectNoteSlug(f?.name);
      if (!slug) return "";
      const lbl = globalThis.DuomuI18n?.t("topic.config") ?? "配置";
      return `<button type="button" class="btn small" data-scope-sheet-open="project:${(0, shared.esc)(slug.toLowerCase())}">${(0, shared.esc)(lbl)}</button>`;
    };
    const memTitle = (f) => f.title || f.name;
    const card = (f, o = {}) => {
      const edit = !f.legacy && o.edit !== false;
      const noteTag = projectNoteTag(f);
      if (f.summary_only) {
        const label = o.label || memTitle(f);
        const sub = f.preview || "";
        return `<details class="mem-fold mem-lazy" data-path="${(0, shared.esc)(f.name)}" data-lazy="1"><summary>
          <span class="mem-name" title="${(0, shared.esc)(f.name)}">${(0, shared.esc)(label)}</span><span class="grow mem-sub">${(0, shared.esc)(sub)}</span>${noteTag}<span class="muted mem-size">${kb(f.size)}</span></summary>
        <div class="mem-body muted mem-lazy-hint" data-view>${globalThis.DuomuI18n?.t("mem.expandToLoad", { name: (0, shared.esc)(label) }) ?? "展开时读取正文…"}</div></details>`;
      }
      const sub = o.sub ?? firstLine(f.text, "");
      return `<details class="mem-fold" ${o.open ? "open" : ""} data-path="${(0, shared.esc)(f.name)}"><summary>
          <span class="mem-name" title="${(0, shared.esc)(f.name)}">${(0, shared.esc)(o.label || memTitle(f))}</span><span class="grow mem-sub">${(0, shared.esc)(sub)}</span>${noteTag}<span class="muted mem-size">${kb(f.size)}</span></summary>
        <div class="mem-body msg assistant" data-view>${(0, shared.md)(f.text)}</div>
        ${edit ? `<div class="mem-tools">${o.crew ? crew(f) : ""}<span class="muted grow mem-file"><span class="mono" title="${(0, shared.esc)(f.name)}">${(0, shared.esc)(f.name)}</span><span>· ${(0, shared.esc)(globalThis.DuomuI18n?.t("mem.updatedAt", { time: dayTime(f.mod) }) ?? `${dayTime(f.mod)} 更新`)}</span></span>${projectNoteCfgBtn(f)}<div class="mem-actions"><button class="btn small" data-act="mem-edit">${globalThis.DuomuI18n?.t("mem.edit") ?? "编辑"}</button><button class="btn small warn" data-act="mem-del">${globalThis.DuomuI18n?.t("mem.del") ?? "删除"}</button></div></div>
        <form class="mem-edit" hidden><textarea name="text" spellcheck="false">${(0, shared.esc)(f.text)}</textarea>
          <div class="form-actions"><span class="muted grow">${globalThis.DuomuI18n?.t("mem.editHint") ?? "Duomu 下次读这个文件时生效。"}</span><button type="button" class="btn small" data-act="mem-cancel">${globalThis.DuomuI18n?.t("common.cancel") ?? "取消"}</button><button class="btn primary small">${globalThis.DuomuI18n?.t("set.save") ?? "保存"}</button></div></form>` : ""}
      </details>`;
    };
    const group = (title, note, list, o = {}) => list.length || o.always ? `<h4 class="mem-h">${title}<span class="muted">${note}</span></h4>
      <div class="card">${list.length ? list.map((f, i) => card(f, typeof o.card === "function" ? o.card(f, i) : o.card || {})).join("") : `<div class="empty-row">${o.empty || (globalThis.DuomuI18n?.t("mem.empty") ?? "空")}</div>`}</div>` : "";
    const ins = by((f) => f.name === "instructions.md");
    const tasks = by(isOpenTask);
    const goals = by((f) => f.name === "okr.md" || f.name === "okr-done.md").sort((a, b) => (a.name === "okr.md" ? -1 : b.name === "okr.md" ? 1 : 0));
    const notes = by((f) => f.name.startsWith("notes/")).sort((a, b) => (a.name === "notes/index.md" ? -1 : b.name === "notes/index.md" ? 1 : a.name.localeCompare(b.name)));
    const done = by((f) => f.name.startsWith("tasks/done/")).sort((a, b) => new Date(b.mod) - new Date(a.mod));
    const msgs = by((f) => f.name === "messages.md");
    const legacy = by((f) => f.legacy);
    const msgBytes = r.messages ?? msgs.reduce((s, f) => s + (f.size || 0), 0);
    const upFront = r.up_front ?? Math.max(0, (r.loaded || 0) - msgBytes);
    const budget = r.budget || (10 << 10);
    const over = upFront > budget;
    if (memSearchActive()) return memSearchBodyHTML();
    const readErrors = (r.read_errors || []).map((e) => `<p class="ext-warn bad">${(0, shared.esc)(e.error)}</p>`).join("");
    // Over budget is something to act on, so it goes ahead of the contents.
    const status = `<div class="card"><div class="mem-dream"><button class="btn small" data-act="dream-now" ${r.dreaming ? "disabled" : ""}>${r.dreaming ? (globalThis.DuomuI18n?.t("mem.dreamingBtn") ?? "做梦中…") : (globalThis.DuomuI18n?.t("mem.dreamNowBtn") ?? "现在整理")}</button>
        <span class="dot ${r.dreaming ? "starting" : "asleep"}"></span><span class="grow">${dream}</span></div>
        <div class="mem-load">
          <div class="mem-load-row">
            <span class="mem-load-main" id="mem-front-label">${globalThis.DuomuI18n?.t("mem.upFront") ?? "前置记忆"} <b class="${over ? "warn" : ""}">${kbNum(upFront)}</b> / ${kbCap(budget)}${over ? `<span class="mem-warn-note">${globalThis.DuomuI18n?.t("mem.overBudget") ?? "超出预算，做梦时会精简"}</span>` : ""}</span>
            <span class="mem-load-msg">${globalThis.DuomuI18n?.t("mem.recentMsgs") ?? "近期消息"} <b>${kb(msgBytes)}</b><span class="muted">${globalThis.DuomuI18n?.t("mem.autoRecorded") ?? " · 自动记录"}</span></span>
          </div>
          <progress class="mem-meter${over ? " warn" : ""}" max="${budget}" value="${Math.min(upFront, budget)}" aria-labelledby="mem-front-label"></progress>
          <div class="mem-load-sub muted">${globalThis.DuomuI18n?.t("mem.budgetNote", { cap: kbCap(budget) }) ?? `仅指令、笔记索引与进行中任务计入 ${kbCap(budget)} 预算；<code>messages.md</code> 由 hub 自动维护，不占预算`}</div>
        </div></div>`;
    return `${readErrors}
      ${over ? status : ""}
      ${legacy.length ? group(globalThis.DuomuI18n?.t("mem.grpLegacy") ?? "旧版记忆", globalThis.DuomuI18n?.t("mem.grpLegacyNote") ?? "等下次做梦或换会话时拆进 memory/", legacy, { card: { open: true } }) : ""}
      ${group(globalThis.DuomuI18n?.t("mem.grpTasks") ?? "进行中的任务", globalThis.DuomuI18n?.t("mem.grpTasksNote") ?? "一件事一个文件，每次都读", tasks, { card: { label: undefined, crew: true }, always: true, empty: globalThis.DuomuI18n?.t("mem.noTasks") ?? "没有进行中的任务" })}
      ${group(globalThis.DuomuI18n?.t("mem.grpGoals") ?? "目标", globalThis.DuomuI18n?.t("mem.grpGoalsNote") ?? "需要时读", goals, { card: (f) => ({ label: f.name }) })}
      ${group(globalThis.DuomuI18n?.t("mem.grpIns") ?? "指令", globalThis.DuomuI18n?.t("mem.grpInsNote") ?? "你的长期要求和偏好，每次都读", ins, { card: { open: true, label: "instructions.md", sub: "" }, always: true, empty: globalThis.DuomuI18n?.t("mem.notYet") ?? "还没有" })}
      ${group(globalThis.DuomuI18n?.t("mem.grpNotes") ?? "笔记", globalThis.DuomuI18n?.t("mem.grpNotesNote") ?? "只先读索引，其余需要时读", notes, { card: (f) => ({ open: f.name === "notes/index.md" }) })}
      ${group(globalThis.DuomuI18n?.t("mem.grpMsgs") ?? "最近说过的话", globalThis.DuomuI18n?.t("mem.grpMsgsNote") ?? "hub 自动记录最近 10 条，每次都读，避免重复", msgs, { card: { edit: false, label: "messages.md" } })}
      ${over ? "" : status}
      ${(r.dreams || []).length ? `<h4 class="mem-h">${globalThis.DuomuI18n?.t("mem.dreamLogs") ?? "做梦日记"}</h4><div class="card">${r.dreams.map((rawDream, i) => {
        const d = hydrateMemFile({ ...rawDream, name: memDreamKey(rawDream.name) });
        if (d.summary_only) {
          return `<details class="mem-fold mem-lazy" data-path="${(0, shared.esc)(memDreamKey(rawDream.name))}" data-lazy="1"><summary><span class="muted mono mem-name">${(0, shared.esc)(rawDream.name.replace(/\.md$/, ""))}</span><span class="grow mem-sub">${(0, shared.esc)(rawDream.preview || rawDream.title || rawDream.name)}</span></summary><div class="mem-body muted mem-lazy-hint" data-view>${globalThis.DuomuI18n?.t("mem.expandToLoad", { name: "" }) ?? "展开时读取正文…"}</div></details>`;
        }
        return `<details class="mem-fold" ${i === 0 ? "open" : ""}><summary><span class="muted mono mem-name">${(0, shared.esc)(d.name.replace(/^dreams\//, "").replace(/\.md$/, ""))}</span><span class="grow mem-sub">${(0, shared.esc)(firstLine(d.text, d.name))}</span></summary><div class="mem-body msg assistant">${(0, shared.md)(d.text)}</div></details>`;
      }).join("")}</div>` : ""}
      ${done.length ? `<details class="mem-done" data-path="tasks/done/"><summary class="mem-h touch-hit">${globalThis.DuomuI18n?.t("mem.doneTitle") ?? "已完成"}<span class="muted">${globalThis.DuomuI18n?.t("mem.doneNote", { n: done.length }) ?? `${done.length} 件 · 做完或放弃的任务，不再先读`}</span></summary>
        <div class="card">${done.map((f) => card(f)).join("")}</div></details>` : (!memDoneLoaded && r.done_count ? `<details class="mem-done" data-path="tasks/done/" data-done-lazy="1"><summary class="mem-h touch-hit">${globalThis.DuomuI18n?.t("mem.doneTitle") ?? "已完成"}<span class="muted">${globalThis.DuomuI18n?.t("mem.doneNote", { n: r.done_count }) ?? `${r.done_count} 件 · 做完或放弃的任务，不再先读`}</span></summary><div class="card"><div class="mem-body muted mem-lazy-hint">${globalThis.DuomuI18n?.t("mem.expandToLoadDone") ?? "展开时读取已完成任务…"}</div></div></details>` : "")}
      <p class="panel-intro">${globalThis.DuomuI18n?.t("mem.intro", { dir: (0, shared.esc)(r.dir) }) ?? `Duomu 的长期记忆在 <code>${(0, shared.esc)(r.dir)}/memory</code>，按用途分开：每次新会话只先读<b>指令、笔记索引、进行中的任务和最近说过的话</b>，其余需要时再看。「做梦」时，Duomu 回顾最近的会话来整理记忆：替换过时的条目，发现只有跨多次对话才看得出的习惯（标记为 inferred）。`}</p>`;
  }

  function inboxHTML(ts) {
    const actor = (s) => globalThis.duomuActor ? globalThis.duomuActor.display(s) : (/^(?:collie|router|duomu)$/i.test(String(s || "").trim()) ? "Duomu" : String(s || "").trim());
    const stLabel = (s) => {
      const zh = { queued: "排队", delivered: "已投递", interrupted: "处理受阻", ignored: "已忽略", failed: "未送达" }[s];
      return zh ? (globalThis.DuomuI18n?.t("evt.st." + s) ?? zh) : s;
    };
    return `<p class="panel-intro">${globalThis.DuomuI18n?.t("evt.intro") ?? "你的消息、外部事件、扩展会话里唤起的请求、定时器，以及派出的 agent 完成或卡住，都会进这里。先按来源策略过滤；订阅了线程的 agent 直接收到，其余交给 Duomu 判断。对方正忙时事件会先攒着，空闲后一次送过去。"}</p>
      <div class="card"><ul class="rows">${ts.length ? ts.map((t) => `<li class="row evt-row">
        <span class="badge ${(0, shared.esc)(t.status === "queued" ? "queued" : t.status === "ignored" ? "ignored" : (t.status === "failed" || t.status === "interrupted") ? "failed" : t.action === "candidate" ? "candidate" : "")}">${(0, shared.esc)(stLabel(t.status))}</span>
        <div><div class="meta"><b>#${(0, shared.esc)(t.id)}</b><span class="src" title="${(0, shared.esc)(shared.SOURCE_LABEL[t.source] || duomuExt.label(t.source) || t.source)}">${(0, shared.sourceMark)(t.source)}${(0, shared.esc)(shared.SOURCE_LABEL[t.source] || duomuExt.label(t.source) || t.source)}</span><span class="evt-route"><span>${(0, shared.esc)((0, shared.wechatThreadName)(t.thread))}</span>${t.from ? `<span>from ${(0, shared.esc)(actor(t.from))}</span>` : ""}${t.title ? `<span class="evt-title">${(0, shared.esc)(t.title)}</span>` : ""}${t.targets?.length ? `<span>→ ${(0, shared.esc)(t.targets.map((x) => actor(x)).join(", "))}</span>` : ""}${t.action === "candidate" ? "<span>candidate</span>" : ""}</span></div>
        <div class="text">${(0, shared.esc)(t.text)}</div></div>
        <span class="right">${(0, shared.sepTime)(t.at)}</span></li>`).join("") : `<li class="empty-row with-ico">${(0, shared.ico)("inbox")}<div>${globalThis.DuomuI18n?.t("evt.empty") ?? "还没有事件"}</div></li>`}</ul></div>`;
  }

  const mainEventThread = "chat:main";
  const threadActor = (s) => globalThis.duomuActor ? globalThis.duomuActor.display(s) : (/^(?:collie|router|duomu)$/i.test(String(s || "").trim()) ? "Duomu" : String(s || "").trim());
  const larkThreadLabel = (th, data) => [data.name, data.from, th.title].filter(Boolean).join(" · ");
  const threadEventCount = (th, counts) => counts?.[th.id] ?? th.triggers?.length ?? 0;

  function threadDeleteButton(id, label) {
    if (id === mainEventThread) return "";
    return `<button type="button" class="icon-btn thread-delete" data-thread-delete="${(0, shared.esc)(id)}" aria-label="${(0, shared.esc)(globalThis.DuomuI18n?.t("evt.delThreadAria", { label }) ?? ("删除线程 " + label))}">${(0, shared.ico)("trash-2")}</button>`;
  }

  function larkThreadRow(th, count, data, links) {
    const open = shared.larkThreadOpen?.id === th.id;
    const label = larkThreadLabel(th, data);
    const channel = th.id.startsWith("ext:lark-bot:") ? (globalThis.DuomuI18n?.t("evt.chLarkBot") ?? "飞书机器人") : (globalThis.DuomuI18n?.t("evt.chLark") ?? "飞书");
    const detailId = "lark-thread-" + th.id;
    const subscribers = th.subscribers || [];
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    const route = subscribers.length ? subscribers.map((name, i) => {
      const shown = threadActor(name);
      return links[i] ? `<a href="${(0, shared.esc)(links[i])}">${(0, shared.esc)(shown)}</a>` : (0, shared.esc)(shown);
    }).join(sep) : "Duomu";
    const messages = shared.larkThreadOpen?.messages;
    const detail = !open ? "" : shared.larkThreadOpen.error
      ? `<div role="status">${(0, shared.esc)(shared.larkThreadOpen.error)}</div>`
      : messages?.length ? messages.map((m) => `<div><div class="meta">${(0, shared.esc)(threadActor(m.from))} <span>${(0, shared.fullTime)(m.at)}</span></div><div class="text">${(0, shared.esc)(m.text)}</div></div>`).join("")
        : `<div role="status">${messages ? (globalThis.DuomuI18n?.t("evt.noRecorded") ?? "暂无已记录的消息") : (globalThis.DuomuI18n?.t("auto.loading") ?? "正在读取…")}</div>`;
    const id = (0, shared.esc)(th.id);
    return `<li class="row thread-row lark-thread-row" data-thread-row="${id}" data-lark-thread="${id}">
      <span class="badge">${count}</span>
      <div class="lark-thread-cell">
        <div class="meta">
          <span class="lark-thread-name" title="${(0, shared.esc)(label)}">${channel} · ${(0, shared.esc)(label)}</span>${data.is_topic ? `<span class="pill plain lark-thread-topic">${globalThis.DuomuI18n?.t("evt.topic") ?? "话题"}</span>` : ""}
          <span class="lark-thread-route">→ ${route}</span>
        </div>
      </div>
      <button type="button" class="icon-btn lark-thread-toggle" aria-expanded="${open}" aria-controls="${(0, shared.esc)(detailId)}" aria-label="${(0, shared.esc)(open ? (globalThis.DuomuI18n?.t("evt.collapseAria", { label }) ?? ("收起 " + label)) : (globalThis.DuomuI18n?.t("evt.expandAria", { label }) ?? ("展开 " + label)))}">${(0, shared.ico)("chevron-left")}</button>
      <span class="right">${(0, shared.sepTime)(data.at || th.last_at)}</span>
      ${threadDeleteButton(th.id, label)}
      <div id="${(0, shared.esc)(detailId)}" class="lark-thread-detail" ${open ? "" : "hidden"}>
        <div class="meta">${globalThis.DuomuI18n?.t("evt.recordedHeader") ?? "已记录的消息"}<span>${globalThis.DuomuI18n?.t("evt.lastDispatch", { time: (0, shared.fullTime)(th.last_at) }) ?? `最近调度 ${(0, shared.fullTime)(th.last_at)}`}</span></div>${detail}
      </div>
    </li>`;
  }

  async function toggleLarkThread(id) {
    const request = shared.larkThreadOpen?.id === id ? null : { id };
    shared.larkThreadOpen = request;
    (0, shared.drawAuto)(shared.autoData.triggers);
    if (!request) return;
    try {
      request.messages = (await (0, shared.api)("/api/inbox/lark-thread?id=" + encodeURIComponent(id))).messages || [];
    } catch (err) {
      request.error = err.message;
    }
    if (shared.larkThreadOpen === request && shared.view === "auto" && shared.autoTab === "events" && shared.eventsSub === "threads") (0, shared.drawAuto)(shared.autoData.triggers);
  }

  const deletingThreads = new Set();
  async function deleteEventThread(button) {
    const id = button.dataset.threadDelete, data = shared.autoData.triggers;
    const thread = data?.threads?.find((th) => th.id === id);
    if (!thread || id === mainEventThread || deletingThreads.has(id)) return;
    const lark = data.lark_threads?.[id];
    const label = lark ? larkThreadLabel(thread, lark) : (0, shared.wechatThreadName)(id);
    const external = /^(ext|github):/.test(id);
    const path = "/api/super/threads/delete";
    const restoreFocus = () => (0, shared.$)(`#auto-body [data-thread-delete="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });

    deletingThreads.add(id);
    try {
      const snapshot = await (0, shared.api)(path, { body: { ids: [id], preview: true }, hub: false });
      const scope = external ? (globalThis.DuomuI18n?.t("evt.delScopeDuomu") ?? " Duomu 中的") : "";
      const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
      const details = [label, globalThis.DuomuI18n?.t("evt.delThreadDetail", { scope, n: snapshot.count }) ?? `将永久删除${scope}此线程及其 ${snapshot.count} 条事件记录。`, globalThis.DuomuI18n?.t("evt.delIrreversible") ?? "删除后无法恢复。"];
      if (thread.subscribers?.length) {
        const subs = thread.subscribers.map((x) => threadActor(x)).join(sep);
        details.push(globalThis.DuomuI18n?.t("evt.delSubsNote", { subs }) ?? `同时移除 ${subs} 的订阅，不会停止 Agent 会话。`);
      }
      if (external) details.push(globalThis.DuomuI18n?.t("evt.delExtKeep") ?? "原渠道消息会保留。", globalThis.DuomuI18n?.t("evt.delExtReturn") ?? "收到新的触发事件后，此线程可重新出现。");
      const accepted = (0, shared.ask)({ title: globalThis.DuomuI18n?.t("evt.delTitle") ?? "删除线程？", text: details.join("\n"), ok: globalThis.DuomuI18n?.t("evt.delOk") ?? "永久删除", warn: true });
      (0, shared.$)("#ask [data-ask-cancel]").focus();
      if (!(await accepted)) { restoreFocus(); return; }
      await (0, shared.api)(path, { body: { ids: [id], snapshot }, hub: false });
      delete shared.autoInflight.triggers;
      const latest = shared.autoData.triggers;
      if (latest) {
        delete latest.counts?.[id];
        delete latest.lark_threads?.[id];
        latest.threads = (latest.threads || []).filter((th) => th.id !== id);
        latest.triggers = (latest.triggers || []).filter((t) => t.thread !== id);
      }
      if (shared.larkThreadOpen?.id === id) shared.larkThreadOpen = null;
      if (shared.view === "auto" && shared.autoTab === "events") {
        if (latest) (0, shared.drawAuto)(latest);
        await (0, shared.loadAuto)();
      }
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      restoreFocus();
    } finally {
      deletingThreads.delete(id);
    }
  }

  // counts are each thread's total events from the DB; th.triggers holds only the latest.
  function threadsHTML(ths, counts, lark, links) {
    return `<p class="panel-intro">${globalThis.DuomuI18n?.t("evt.threadsIntro") ?? "同一个对话、Issue/PR 或群聊话题里的连续事件构成一条线程。Duomu 派出的 agent 订阅线程后，后续事件直达它，不再经过 Duomu。chat:main 始终由 Duomu 自己处理。"}</p>
      <div class="card"><ul class="rows">${ths.length ? ths.map((th) => {
        const count = threadEventCount(th, counts);
        if (Object.hasOwn(lark, th.id)) return larkThreadRow(th, count, lark[th.id], links.get(th.id) || []);
        const label = (0, shared.wechatThreadName)(th.id);
        return `<li class="row thread-row" data-thread-row="${(0, shared.esc)(th.id)}"><span class="badge">${count}</span>
          <div class="thread-info"><div class="meta"><b>${(0, shared.esc)(label)}</b>${th.subscribers?.length ? `<span>${globalThis.DuomuI18n?.t("evt.subs", { list: (0, shared.esc)(th.subscribers.map((x) => threadActor(x)).join(", ")) }) ?? `订阅：${(0, shared.esc)(th.subscribers.map((x) => threadActor(x)).join(", "))}`}</span>` : "<span>→ Duomu</span>"}</div></div>
          <span class="right">${(0, shared.sepTime)(th.last_at)}</span>${threadDeleteButton(th.id, label)}</li>`;
      }).join("") : `<li class="empty-row with-ico">${(0, shared.ico)("messages-square")}<div>${globalThis.DuomuI18n?.t("evt.noThreads") ?? "还没有线程"}</div></li>`}</ul></div>`;
  }

  function hooksHTML(r) {
    const base = location.origin + "/hooks/";
    const url = (src) => `${base}${src}?key=${r.hook_key}`;
    const copyTitle = globalThis.DuomuI18n?.t("common.copy") ?? "复制";
    return `<p class="panel-intro">${globalThis.DuomuI18n?.t("hook.intro") ?? "把外部事件接进来。Webhook 立即返回 202，过滤和路由在「事件」里异步完成。未经请求的事件默认是 <b>candidate</b>：只有 Duomu 的记忆或你的规则覆盖到时才会行动，否则保持安静。"}</p>
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("webhook", globalThis.DuomuI18n?.t("hook.urlsTitle") ?? "Webhook 地址")}</div><div class="form">
        <label>GitHub <small>${globalThis.DuomuI18n?.t("hook.githubSub") ?? "Settings → Webhooks，Content type 选 application/json"}</small><div class="code"><span>${(0, shared.esc)(url("github"))}</span><button class="icon-btn" data-copy="${(0, shared.esc)(url("github"))}" title="${copyTitle}"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg></button></div></label>
        <label>${globalThis.DuomuI18n?.t("hook.feishu") ?? "飞书 / Lark"} <small>${globalThis.DuomuI18n?.t("hook.feishuSub") ?? "事件订阅的请求地址，已支持 url_verification"}</small><div class="code"><span>${(0, shared.esc)(url("feishu"))}</span><button class="icon-btn" data-copy="${(0, shared.esc)(url("feishu"))}" title="${copyTitle}"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg></button></div></label>
        <label>${globalThis.DuomuI18n?.t("hook.generic") ?? "通用"} <small>${globalThis.DuomuI18n?.t("hook.genericSub") ?? 'POST JSON：{"text","thread","from","id"}，source 名可自取'}</small><div class="code"><span>curl -X POST '${(0, shared.esc)(url("ci"))}' -H 'Content-Type: application/json' -d '{"thread":"build-42","text":"nightly build failed"}'</span></div></label>
      </div></div>
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("shield-check", globalThis.DuomuI18n?.t("hook.policyTitle") ?? "来源策略（快路径）")}<button class="btn small" id="add-policy">${globalThis.DuomuI18n?.t("dev.add") ?? "添加"}</button></div>
        <div id="policies">${(r.policies || []).map(policyRow).join("")}</div>
        <div class="form"><div class="form-actions"><button class="btn primary small" id="save-policies">${globalThis.DuomuI18n?.t("hook.savePolicies") ?? "保存策略"}</button></div></div></div>`;
  }

  function policyRow(p = { source: "webhook:", action: "candidate", allow: [] }) {
    const actLabel = (a) => globalThis.DuomuI18n?.t("hook.act." + a) ?? { respond: "直接响应", candidate: "候选（Duomu 判断）", ignore: "忽略" }[a];
    return `<div class="policy">
      <label class="input-hit"><input data-f="source" class="mono" value="${(0, shared.esc)(p.source)}" placeholder="webhook:github" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
      <select data-f="action" data-pick="compact">${["respond", "candidate", "ignore"].map((a) => `<option value="${a}" ${p.action === a ? "selected" : ""}>${actLabel(a)}</option>`).join("")}</select>
      <label class="input-hit"><input data-f="allow" value="${(0, shared.esc)((p.allow || []).join(", "))}" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("hook.allowPh") ?? "白名单（可选，逗号分隔）")}" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
      <button type="button" class="icon-btn" data-del-policy title="${globalThis.DuomuI18n?.t("mem.del") ?? "删除"}"><svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg></button></div>`;
  }

});
