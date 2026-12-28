duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get sideQuery() { return sideQuery; },
    set sideQuery(value) { sideQuery = String(value ?? ""); },
    get isSideComposing() { return isSideComposing; },
    get queryTerms() { return queryTerms; },
    get highlightSide() { return highlightSide; },
    get rowMatchesQuery() { return rowMatchesQuery; },
    get projectLabelMatches() { return projectLabelMatches; },
    get projectLabelOf() { return projectLabelOf; },
    get projectDisplayLabels() { return projectDisplayLabels; },
    get migrateProjectPrefs() { return migrateProjectPrefs; },
    get rowProjectKey() { return rowProjectKey; },
    get isDerivedRow() { return isDerivedRow; },
    get isRowUnread() { return isRowUnread; },
    get projectPin() { return projectPin; },
    get archiveProject() { return archiveProject; },
    get toggleProjectPin() { return toggleProjectPin; },
    get markAllRead() { return markAllRead; },
    get markRowsRead() { return markRowsRead; },
    get derivedOpen() { return derivedOpen; },
    get setDerivedOpen() { return setDerivedOpen; },
    get renderProjectGroup() { return renderProjectGroup; },
    get projectGroupDescriptor() { return projectGroupDescriptor; },
    get readProjectPins() { return readPrefs; },
    get readDerivedOpenMap() { return readDerivedMap; },
    get pinnedCountHTML() { return pinnedCountHTML; },
  };

  // Project pinning is this browser's view preference, like the sidebar folds
  // and kind filters; session marks stay owned by the hub.
  const PROJECT_PREFS_KEY = "sideProjects";
  const DERIVED_KEY = "sideDerivedOpen";
  let sideQuery = "";
  // An IME composition owns the input until compositionend: background
  // re-renders must neither overwrite its text nor commit a partial query.
  let composing = false;
  const isSideComposing = () => composing;

  const t = (key, fallback, params) => globalThis.DuomuI18n?.t(key, params, fallback) ?? fallback;
  let cachedQueryStr = null, cachedTerms = [], cachedHighlightRe = null;
  function syncQueryCache() {
    if (cachedQueryStr === sideQuery) return;
    cachedQueryStr = sideQuery;
    cachedTerms = [...new Set(sideQuery.trim().toLowerCase().split(/\s+/).filter(Boolean))];
    cachedHighlightRe = cachedTerms.length
      ? new RegExp("(" + cachedTerms.map(shared.reEsc).join("|") + ")", "gi")
      : null;
  }
  const queryTerms = () => { syncQueryCache(); return cachedTerms; };

  // Escape first, then wrap the matched slices so user typing can't become HTML.
  function highlightSide(text) {
    const value = String(text ?? "");
    syncQueryCache();
    if (!cachedHighlightRe) return (0, shared.esc)(value);
    cachedHighlightRe.lastIndex = 0;
    let out = "", pos = 0;
    for (const m of value.matchAll(cachedHighlightRe)) {
      if (m.index > pos) out += (0, shared.esc)(value.slice(pos, m.index));
      if (!m[0]) continue;
      out += `<mark class="side-mark">${(0, shared.esc)(m[0])}</mark>`;
      pos = m.index + m[0].length;
    }
    if (pos < value.length) out += (0, shared.esc)(value.slice(pos));
    return out;
  }

  // Equal basenames on one machine still belong to distinct repository roots.
  const projectRootOf = (row) => shared.repoOf(row.projectPath || row.projectDir || row.cwd);
  const projectLabelOf = (row) => {
    const path = projectRootOf(row);
    return path ? (0, shared.base)(path) : t("side.grp.other", "其他");
  };
  const rowProjectKey = (row) => (row.machine || "") + "\n" + (projectRootOf(row) || t("side.grp.other", "其他"));
  const pathSuffix = (path, depth) => path.split("/").filter(Boolean).slice(-depth).join("/");
  function projectRootsByLegacyKey(rows, includeOriginalPaths = false) {
    const groups = new Map(), originals = new Map();
    const add = (by, oldKey, project) => {
      if (!by.has(oldKey)) by.set(oldKey, new Map());
      by.get(oldKey).set(project.key, project);
    };
    for (const row of rows || []) {
      const root = projectRootOf(row);
      if (!root) continue;
      const key = rowProjectKey(row), machine = row.machine || "", label = (0, shared.base)(root);
      const project = { key, machine, root, label };
      // A session that works in another checkout leaves its launch directory's preferences.
      if (includeOriginalPaths && !row.workDir) {
        const originalRoot = shared.repoOf(row.projectDir || row.cwd);
        if (originalRoot) add(originals, machine + "\n" + originalRoot, project);
      }
      add(groups, machine + "\n" + label, project);
    }
    return includeOriginalPaths ? new Map([...originals, ...groups]) : groups;
  }
  function projectDisplayLabels(rows) {
    const labels = new Map();
    for (const roots of projectRootsByLegacyKey(rows).values()) {
      const conflicts = [...roots.values()];
      for (const project of conflicts) labels.set(project.key, project.label);
      if (conflicts.length < 2) continue;
      const maxDepth = Math.max(...conflicts.map((p) => p.root.split("/").filter(Boolean).length));
      // A suffix is usable only when it distinguishes the whole conflict set.
      for (let depth = 2; depth <= maxDepth; depth++) {
        const suffixes = conflicts.map((p) => pathSuffix(p.root, depth));
        if (new Set(suffixes).size !== conflicts.length) continue;
        conflicts.forEach((p, i) => labels.set(p.key, suffixes[i]));
        break;
      }
    }
    return labels;
  }
  // A worktree session lives below its repository and folds under it.
  const isDerivedRow = (row) => {
    // A session that moved into a checkout is grouped by its repository.
    if (row.workDir) return row.workDir !== (row.projectPath || row.workDir);
    const cwd = String(row.cwd || "").replace(/\/+$/, "");
    return !!cwd && cwd !== shared.repoOf(cwd);
  };
  // Unread means an explicit mark, or a live pane resting in the native done
  // state that the existing context menu also offers to mark as read.
  const isRowUnread = (row) => !!row?.mark?.unread || (row?.src === "pane" && row?.status === "done");
  function rowMatchesQuery(row) {
    const terms = queryTerms();
    if (!terms.length) return true;
    const git = row.presentation?.git;
    const hay = [row.name, row.presentation?.sub, row.term, row.cwd, row.projectDir, row.projectPath, row.session,
      git?.branch, git?.worktree, git?.detached]
      .filter((v) => v != null).join(" ").toLowerCase();
    return terms.every((word) => hay.includes(word));
  }
  function projectLabelMatches(label) {
    const terms = queryTerms();
    if (!terms.length) return false;
    const text = String(label || "").toLowerCase();
    return terms.every((word) => text.includes(word));
  }

  const readPrefs = () => shared.store.get(PROJECT_PREFS_KEY, {}) || {};
  const writePrefs = (prefs) => shared.store.set(PROJECT_PREFS_KEY, prefs);
  const moveLegacyKey = (prefs, oldKey, newKey) => {
    if (oldKey === newKey || !(oldKey in prefs)) return false;
    if (!(newKey in prefs)) prefs[newKey] = prefs[oldKey];
    delete prefs[oldKey];
    return true;
  };
  // Repeat the migration only when the row-to-root mapping changes.
  let prefsMigrationSignature = "";
  function migrateProjectPrefs(rows, sourcesReady) {
    if (!sourcesReady) return;
    const rootsByLegacyKey = projectRootsByLegacyKey(rows, true);
    const signature = [...rootsByLegacyKey].map(([key, roots]) => key + "\n" + [...roots.keys()].sort().join("\n")).sort().join("|");
    if (signature === prefsMigrationSignature) return;
    const prefs = readPrefs();
    const folds = shared.store.get("sideFold", {}) || {};
    const derived = shared.store.get(DERIVED_KEY, {}) || {};
    let prefsChanged = false, foldsChanged = false, derivedChanged = false;
    const foldMoves = [];
    for (const [oldKey, roots] of rootsByLegacyKey) {
      if (roots.size !== 1) continue; // An ambiguous old basename must not seed two roots.
      const newKey = roots.keys().next().value;
      if (moveLegacyKey(prefs, oldKey, newKey)) prefsChanged = true;
      const oldFold = "p:" + oldKey, newFold = "p:" + newKey;
      if (moveLegacyKey(folds, oldFold, newFold)) {
        foldMoves.push({ oldFold, newFold });
        foldsChanged = true;
      }
      if (moveLegacyKey(derived, oldKey, newKey)) derivedChanged = true;
    }
    if (prefsChanged) writePrefs(prefs);
    if (foldsChanged) {
      shared.store.set("sideFold", folds);
      for (const { oldFold, newFold } of foldMoves) {
        shared.sideFold[newFold] = folds[newFold];
        delete shared.sideFold[oldFold];
      }
    }
    if (derivedChanged) shared.store.set(DERIVED_KEY, derived);
    prefsMigrationSignature = signature;
  }
  const projectPin = (key) => !!readPrefs()[key]?.p;
  function toggleProjectPin(key) {
    const prefs = readPrefs();
    if (projectPin(key)) delete prefs[key];
    else prefs[key] = { p: true };
    writePrefs(prefs);
  }
  const archivingProjects = new Set();
  async function archiveProject(key, trigger) {
    if (archivingProjects.has(key)) return;
    const rows = (shared.sideAllRows || []).filter((r) => (0, shared.rowProjectKey)(r) === key);
    if (!rows.length) return;
    archivingProjects.add(key);
    (0, shared.busy)(trigger, true);
    try {
      const labels = projectDisplayLabels(shared.sideAllRows || rows);
      await (0, shared.archiveProjectSessions)(labels.get(key) || (0, shared.projectLabelOf)(rows[0]), rows);
    } finally {
      (0, shared.busy)(trigger, false);
      archivingProjects.delete(key);
      (0, shared.renderSessions)();
    }
  }

  // Batch read only touches rows currently visible under the active view, kind
  // and search filters; each row reuses the shared seen + mark-clear path.
  async function markAllRead() {
    const scope = shared.sideVisibleRows || shared.sideAllRows || [];
    const unread = scope.filter((r) => isRowUnread(r) && !r.offlineCache && (r.key || (r.src === "pane" && r.status === "done")));
    if (!unread.length) {
      (0, shared.toast)(t("side.noUnread", "当前无未读会话"));
      return;
    }
    await markRowsRead(unread);
  }
  async function markRowsRead(unread) {
    if (!unread.length) return;
    const undoKeys = [];
    for (const row of unread) {
      const undoKey = await shared.readRow(row);
      if (undoKey) undoKeys.push(undoKey);
    }
    const n = unread.length;
    // Native pane seen cannot be reversed, so only offer Undo when at least one
    // explicit mark can actually be restored; a native-only batch gets no dead action.
    const opts = undoKeys.length ? {
      action: {
        label: t("ctx.undo", "撤销"),
        onClick: async () => {
          for (const key of undoKeys) await shared.setMark(key, { unread: true });
        },
      },
    } : undefined;
    (0, shared.toast)(t(n === 1 ? "side.markedReadAllOne" : "side.markedReadAll",
      n === 1 ? "已将 1 个未读会话标为已读" : `已将 ${n} 个未读会话标为已读`, { n }), "", opts);
  }

  // Derived groups default to collapsed; only explicit opens are stored. While
  // searching they open, and folding one then is kept apart from the saved state.
  const derivedFoldKey = (key) => "d:" + key;
  const readDerivedMap = () => shared.store.get(DERIVED_KEY, {}) || {};
  const derivedOpen = (key) => !!readDerivedMap()[key];
  function setDerivedOpen(key, open) {
    const map = { ...(shared.store.get(DERIVED_KEY, {}) || {}) };
    if (open) map[key] = true; else delete map[key];
    shared.store.set(DERIVED_KEY, map);
  }

  const tSide = (key, zh, vars) => globalThis.DuomuI18n?.t(key, vars, zh) ?? zh;

  // The computer a project lives on, as a dot and its name: green while it is
  // up, hollow while its sessions are only the last cached view.
  function projectMachineHTML(g) {
    if ((shared.state?.machines || []).length < 2) return g.on ? `<span class="gon">${(0, shared.esc)(g.on)}</span>` : "";
    const up = (0, shared.machineOnline)(g.machine);
    const name = (0, shared.machineName)(g.machine);
    const tip = up ? name : tSide("side.machineOfflineCached", `${name} 离线，显示上次的缓存`, { name });
    const color = (0, shared.machineColor)(g.machine);
    return `<span class="proj-machine${up ? "" : " offline"}"${color ? ` style="--mc: ${color}"` : ""} title="${(0, shared.esc)(tip)}"><span class="dot ${up ? "online" : "offline"}"></span><span class="pm-name">${(0, shared.esc)(name)}</span></span>`;
  }
  // How many sessions a project holds, led by the marks of the agents running
  // them (most used first, at most three).
  const PROJECT_AGENT_MARKS = 3;
  function projectAgentsHTML(rows) {
    if (!rows.length) return "";
    const byKind = new Map();
    for (const r of rows) {
      const k = r.bucket === "term" || r.term ? "term" : (0, shared.shortKind)(r.kind) || "agent";
      byKind.set(k, (byKind.get(k) || 0) + 1);
    }
    const kinds = [...byKind].sort((a, b) => b[1] - a[1]);
    const label = (k) => k === "term" ? tSide("launch.shell", "终端") : (shared.SIDE_KINDS.find(([v]) => v === k)?.[1] || k);
    const tip = tSide("side.projectSessions", `${rows.length} 个会话`, { n: rows.length }) + "：" + kinds.map(([k, n]) => `${label(k)} ${n}`).join(" · ");
    const marks = kinds.slice(0, PROJECT_AGENT_MARKS).map(([k]) => `<span class="pa-mark">${(0, shared.sessionGlyph)(k === "term" ? "shell" : k)}</span>`).join("");
    return `<span class="proj-agents" title="${(0, shared.esc)(tip)}" aria-label="${(0, shared.esc)(tip)}"><span class="pa-marks" aria-hidden="true">${marks}</span><span class="pa-n">${rows.length}</span></span>`;
  }

  // 置顶's count in the same chips a project head uses: its sessions led by
  // their agents' marks, and beside them a folder chip for pinned projects.
  function pinnedCountHTML(rows, projectCount) {
    if (!projectCount) return projectAgentsHTML(rows);
    const tip = tSide("side.pinnedProjects", `${projectCount} 个项目`, { n: projectCount });
    const folder = `<span class="proj-agents pin-projects" title="${(0, shared.esc)(tip)}" aria-label="${(0, shared.esc)(tip)}"><span class="pa-marks" aria-hidden="true"><span class="pa-mark">${(0, shared.ico)("folder")}</span></span><span class="pa-n">${projectCount}</span></span>`;
    return projectAgentsHTML(rows) + folder;
  }

  // A live project group: root sessions plus a foldable worktree-derived group.
  function projectGroupDescriptor(g, ctx) {
    const { query, rows, sideFold, foldOf, endedRank, extAll, recentN, matchedProjects, derivedMap } = ctx;
    const fk = "p:" + g.key;
    // While searching, a project that still has a match is forced open and the
    // saved fold is ignored; with no query, the stored fold preference applies.
    const hasMatch = !query || (matchedProjects ? matchedProjects.has(g.key) : rows.some((r) => (0, shared.rowProjectKey)(r) === g.key));
    const folded = foldOf(fk, fk in sideFold ? sideFold[fk] : false, query, !hasMatch);
    // labelLeaderSessions moves tree children out of g.rows; keep the same
    // membership when splitting root and derived sections for rendering.
    const live = new Set(g.rows);
    const ownRows = g.rootRows.filter((r) => live.has(r));
    const branchRows = g.derivedRows.filter((r) => live.has(r));
    // With no session of its own, an open project would show only a folded
    // 派生分支 head and read as folded itself: list its derived sessions
    // directly under a sub-label that says so, and the project's own fold is
    // the only one.
    const derivedOnly = !ownRows.length && branchRows.length;
    const root = ownRows.length ? ownRows : branchRows;
    const derived = ownRows.length ? branchRows : [];
    const open = root.filter((r) => r.rank < endedRank), ended = root.filter((r) => r.rank >= endedRank);
    let shown = extAll ? ended : ended.slice(0, recentN);
    const cur = shared.view === "ext" && shared.extCur && ended.find((r) => r.id === shared.extCur && !shown.includes(r));
    if (cur) shown = [...shown, cur];
    const shownRows = [...open, ...shown];
    const isDerivedOpen = derivedMap ? !!derivedMap[g.key] : derivedOpen(g.key);
    const derivedExpanded = !foldOf(derivedFoldKey(g.key), !isDerivedOpen, query);
    const pinLabel = tSide(g.pinned ? "side.unpinProject" : "side.pinProject", g.pinned ? "取消置顶项目" : "置顶项目");
    const archLabel = tSide("side.archiveProject", "归档项目");
    const archiveBusy = archivingProjects.has(g.key) ? 'aria-busy="true" disabled' : "";
    const acts = `<span class="proj-acts">
      <button type="button" class="proj-act-btn${g.pinned ? " on" : ""}" data-proj-pin="${(0, shared.esc)(g.key)}" title="${(0, shared.esc)(pinLabel)}" aria-label="${(0, shared.esc)(pinLabel)}" aria-pressed="${g.pinned ? "true" : "false"}">${shared.ico("pin")}</button>
      <button type="button" class="proj-act-btn danger-hover" data-proj-archive="${(0, shared.esc)(g.key)}" title="${(0, shared.esc)(archLabel)}" aria-label="${(0, shared.esc)(archLabel)}" ${archiveBusy}>${shared.ico("archive")}</button>
    </span>`;
    // Keep the collapse entry whenever the history overflows, in both states.
    const more = ended.length > recentN
      ? `<li><button type="button" class="more-row" data-act="ext-more">${(0, shared.esc)(extAll
        ? (globalThis.DuomuI18n?.t("side.showLess") ?? "收起")
        : tSide("side.moreCount", `还有 ${ended.length - recentN} 个`, { n: ended.length - recentN }))}</button></li>` : "";
    const hashSig = typeof shared.sideHashSig === "function" ? shared.sideHashSig : (s) => s;
    const rowSig = (r) => r._sig || (r._sig = hashSig(r.html));
    const derivedSummaryHTML = derived.length
      ? `${shared.ico("git-branch")}<span>${(0, shared.esc)(tSide("side.derivedBranches", `派生分支 · ${derived.length}`, { n: derived.length }))}</span>${shared.ico("chevron-right", "dg-chev")}`
      : "";
    const derivedItems = derived.length
      ? derived.map((r) => ({ key: "row:" + r.id, sig: rowSig(r), html: r.html }))
      : null;
    const buildDerivedHTML = () => derived.length ? `<details class="derived-group" data-derived="${(0, shared.esc)(g.key)}" ${derivedExpanded ? "open" : ""}>
      <summary>${derivedSummaryHTML}</summary>
      <ul class="list">${derived.map((r) => r.html).join("")}</ul>
    </details>` : "";
    // The computer's name marks a project whose computer is down, on one
    // computer or many, for the read-only notice.
    const offlineName = (0, shared.machineOnline)(g.machine) ? "" : (0, shared.machineName)(g.machine);
    const offline = offlineName ? ` data-machine-offline="${(0, shared.esc)(offlineName)}"` : "";
    const strictLock = shared.isProjectStrict?.(g.label)
      ? `<span class="proj-lock-ico" title="${(0, shared.esc)(tSide("scopes.strictBadge", "严格隔离"))}" aria-label="${(0, shared.esc)(tSide("scopes.strictBadge", "严格隔离"))}">${(0, shared.ico)("lock")}</span>`
      : "";
    const summaryHTML = `<h2>${shared.FOLDER_SVG}<span class="gname">${query ? (0, shared.highlightSide)(g.label) : (0, shared.esc)(g.label)}</span>${strictLock}${projectMachineHTML(g)}${projectAgentsHTML(g.rows)}</h2>${acts}`;
    const listItems = [];
    if (derivedOnly) {
      const subHTML = `<li class="status-sublabel" role="presentation">${(0, shared.esc)(tSide("side.derivedOnly", `没有 main 上的会话 · ${branchRows.length}\u00a0个在派生分支`, { n: branchRows.length }))}</li>`;
      listItems.push({ key: "sublabel:derivedOnly", sig: hashSig(subHTML), html: subHTML });
    }
    for (const r of shownRows) listItems.push({ key: "row:" + r.id, sig: rowSig(r), html: r.html });
    if (more) listItems.push({ key: "more", sig: hashSig(more), html: more });
    const listSig = hashSig(listItems.map((it) => it.key + ":" + it.sig).join("\0"));
    const derivedListSig = derivedItems ? hashSig(derivedItems.map((it) => it.key + ":" + it.sig).join("\0")) : "";
    const derivedObj = derived.length ? {
      key: g.key,
      open: derivedExpanded,
      summaryHTML: derivedSummaryHTML,
      items: derivedItems,
      listSig: derivedListSig,
      sig: g.key + "|" + (derivedExpanded ? 1 : 0) + "|" + hashSig(derivedSummaryHTML) + "|" + derivedListSig,
      html: buildDerivedHTML,
    } : null;
    const summarySig = hashSig((g.title || "") + "\0" + summaryHTML);
    const fullHTML = () => `<details class="group proj"${offline} data-fold="${(0, shared.esc)(fk)}" data-dflt="0" ${folded ? "" : "open"}>
      <summary${g.title ? ` title="${(0, shared.esc)(g.title)}"` : ""}>${summaryHTML}</summary>
      <ul class="list">${listItems.map((it) => it.html).join("")}</ul>
      ${buildDerivedHTML()}
    </details>`;
    return {
      kind: "group",
      fold: fk,
      open: !folded,
      dflt: "0",
      cls: "group proj",
      offline: offlineName,
      summaryTitle: g.title || "",
      summaryHTML,
      summarySig,
      archiveActionHTML: "",
      listClass: "list",
      listItems,
      listSig,
      derived: derivedObj,
      projects: null,
      sig: fk + "|" + (folded ? 0 : 1) + "|" + offlineName + "|" + summarySig + "|" + listSig + "|" + (derivedObj ? derivedObj.sig : ""),
      html: fullHTML,
    };
  }
  function renderProjectGroup(g, ctx) {
    return projectGroupDescriptor(g, ctx).html();
  }

  // Re-rendering rebuilds the sidebar DOM. Normally put keyboard focus back
  // onto the activated control; while an IME composition owns the search field,
  // return focus there so the in-progress text and composition are not dropped.
  const refocus = (selector) => requestAnimationFrame(() => {
    const target = composing ? "#side-search-input" : selector;
    document.querySelector(target)?.focus({ preventScroll: true });
  });
  function initSidebarProjects() {
    const input = (0, shared.$)("#side-search-input");
    const clearBtn = (0, shared.$)("#side-search-clear");
    const syncInput = () => {
      sideQuery = input.value;
      clearBtn.hidden = !sideQuery;
      (0, shared.renderSessions)();
    };
    input?.addEventListener("compositionstart", () => { composing = true; });
    input?.addEventListener("compositionend", () => {
      composing = false;
      syncInput();
    });
    input?.addEventListener("input", (event) => {
      if (event.isComposing || composing) return;
      syncInput();
    });
    clearBtn?.addEventListener("click", () => {
      sideQuery = "";
      input.value = "";
      clearBtn.hidden = true;
      input.focus({ preventScroll: true });
      (0, shared.renderSessions)();
    });

    const box = (0, shared.$)("#side-groups");
    const batchBtn = (0, shared.$)("#side-batch-read");
    batchBtn?.addEventListener("click", () => { markAllRead().catch((err) => (0, shared.toast)(err.message, "attn")); });
    if (!box) return;
    // Capture phase: project controls live inside a fold summary whose own
    // click handler on .side-scroll would otherwise toggle the group too.
    box.addEventListener("click", async (event) => {
      const pinBtn = event.target.closest("[data-proj-pin]");
      const archBtn = event.target.closest("[data-proj-archive]");
      if (!pinBtn && !archBtn) return;
      event.preventDefault();
      event.stopPropagation();
      if (pinBtn) {
        const key = pinBtn.dataset.projPin;
        toggleProjectPin(key);
        (0, shared.renderSessions)();
        refocus(`.proj-act-btn[data-proj-pin="${CSS.escape(key)}"]`);
        return;
      }
      const key = archBtn.dataset.projArchive;
      try {
        await archiveProject(key, archBtn);
      } catch (err) {
        (0, shared.toast)(err.message, "attn");
      } finally {
        const selector = `.proj-act-btn[data-proj-archive="${CSS.escape(key)}"]`;
        refocus(document.querySelector(selector) ? selector : "#side-search-input");
      }
    }, true);
    // The toggle event does not bubble: listen in the capture phase so an
    // explicit derived-group open actually persists across re-renders.
    box.addEventListener("toggle", (event) => {
      const det = event.target.closest?.(".derived-group");
      if (!det || !box.contains(det)) return;
      if (sideQuery.trim()) shared.searchFold[derivedFoldKey(det.dataset.derived)] = !det.open;
      else setDerivedOpen(det.dataset.derived, det.open);
      shared.syncSideSelect?.();
    }, true);
  }

  initSidebarProjects();
});
