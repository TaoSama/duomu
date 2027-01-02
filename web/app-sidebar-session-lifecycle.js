duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get extAll() { return extAll; }, set extAll(value) { extAll = value; },
    get sideView() { return sideView; }, set sideView(value) { sideView = value; },
    get sideKind() { return sideKind; }, set sideKind(value) { sideKind = value; },
    get sideFold() { return sideFold; },
    get searchFold() { return searchFold; },
    get RANK() { return RANK; },
    get readOnlyHidden() { return readOnlyHidden; },
    get renderExt() { return renderExt; },
    get marks() { return marks; }, set marks(value) { marks = value; },
    get sideByRow() { return sideByRow; }, set sideByRow(value) { sideByRow = value; },
    get machineParts() { return machineParts; },
    get markKey() { return markKey; },
    get loadMarks() { return loadMarks; },
    get isDuomuArchived() { return isDuomuArchived; },
    get setMark() { return setMark; },
    get sideGroups() { return sideGroups; },
    get sessionGroupTitle() { return sessionGroupTitle; },
    get renderSessions() { return renderSessions; },
    get repoOf() { return repoOf; },
    get allProjectNames() { return allProjectNames; },
    get sideAllRows() { return lastRows; },
    get sideVisibleRows() { return visibleRows; },
  };

  let extAll = shared.store.get("extAll", false);
  let sideView = shared.store.get("sideView", "all"), sideKind = shared.store.get("sideKind", "");
  if (!(sideView === "all" || sideView === "status" || sideView.startsWith("m:"))) sideView = "all";
  if (!shared.SIDE_KINDS.some(([k]) => k === sideKind)) sideKind = "";
  // Folds of groupings that are gone are dropped.
  const sideFold = Object.fromEntries(Object.entries(shared.store.get("sideFold", {})).filter(([k]) => /^(status|p|lark):/.test(k) && k !== "status:done" && k !== "status:idle"));
  // While a search is on, groups with a match open and a fold the human makes
  // lives here, in memory only; clearing the search drops it and the saved
  // folds apply again.
  const searchFold = {};
  // The fold a group shows: while searching, the one made during the search or
  // else `searched` (open unless told); otherwise the saved one.
  const foldOf = (fk, saved, query, searched = false) => (query ? (fk in searchFold ? searchFold[fk] : searched) : saved);
  const EXT_STATE_ZH = { working: "在干活", waiting: "在等后台任务", idle: "开着，在等你", blocked: "等电脑那边确认" };
  const extStateLabel = (st) => EXT_STATE_ZH[st] ? (globalThis.DuomuI18n?.t("side.ext." + st) ?? EXT_STATE_ZH[st]) : (globalThis.DuomuI18n?.t("side.running") ?? "正在运行");
  const RANK = { working: 0, compacting: 0, waiting: 0.5, starting: 1, blocked: 2, done: 3, unknown: 4, idle: 4 };
  // Waiting for its first message: a fresh pane in any other state was given
  // work. The hub only drops fresh once it sees that, so the row checks too.
  const FRESH_STATES = new Set(["idle", "unknown", "starting"]);
  const ENDED_RANK = 9; // ended and resting sessions sort after anything open
  const STATUS_GROUPS = [["attn", "需要你"], ["going", "进行中"], ["recent", "最近"], ["stopped", "已停止"], ["archived", "已归档"], ["term", "终端"]];
  const groupLabel = (key, zh) => globalThis.DuomuI18n?.t("side.grp." + key) ?? zh;
  // Worktrees live inside their repository: list them under it.
  const WORKTREE_RE = /^(.+?)\/(?:\.worktrees|\.claude\/worktrees|\.herdr\/worktrees)\/./;
  const repoOf = (cwd) => { const p = (cwd || "").replace(/\/+$/, ""); return p.match(WORKTREE_RE)?.[1] || p; };
  // Another app's session Duomu can only read (no way to send to it). The
  // one open now stays, so it doesn't vanish under you.
  const readOnlyHidden = (e) => !e.can_send && !shared.prefs.readOnly() && !(shared.view === "ext" && shared.extCur === e.id);
  function renderExt() { renderSessions(); }
  // What the hub keeps about a session for you (marked unread, hidden, the
  // name you gave it), by computer, agent and session. A remote hub's tag is
  // spelled differently in the key so the request stays on this hub.
  let marks = {}, marksVersion = 0, lastMarksSig = "", sideByRow = new Map(), lastRows = [], visibleRows = [];
  // Ids from another hub may carry its tag more than once; the key keeps one.
  const machineParts = (machine) => String(machine || "").split("!");
  const markKey = (machine, kind, session) => {
    if (!session) return "";
    const [m, hub] = machineParts(machine);
    return [m + (hub ? "~" + hub : ""), (0, shared.shortKind)(kind), session].join("|");
  };
  async function loadMarks() {
    const version = marksVersion;
    let result;
    try { result = await (0, shared.api)("/api/marks"); } catch { return; }
    if (version !== marksVersion) return;
    const next = result.marks || {};
    const sig = JSON.stringify(next);
    if (sig === lastMarksSig) return;
    lastMarksSig = sig;
    marks = next;
    renderSessions();
  }
  // Only Claude used the old hub archive field.
  const isDuomuArchived = ({ kind, mark }) => !!(mark?.collie_archived || (kind === "claude" && mark?.archived));
  async function setMark(key, change) {
    marks = (await (0, shared.api)("/api/marks", { body: { key, ...change } })).marks || {};
    lastMarksSig = JSON.stringify(marks);
    marksVersion++;
    renderSessions();
    return marks[key];
  }
  // Codex reads native pin back from state_5.sqlite; agy desktop combines
  // native annotation with hub marks; Claude and agy CLI store pin in hub marks.
  const isRowPinned = (nativePinned, kind, src, surface, mark) => {
    if (kind === "codex") return !!nativePinned;
    if (kind === "agy" && src === "ext" && surface !== "cli") return !!(nativePinned || mark?.pinned);
    return !!mark?.pinned;
  };
  function lifecycleRow(h) {
    const id = "h:" + h.id;
    const key = markKey(h.machine, h.kind, h.session), mark = marks[key];
    const name = mark?.title || (0, shared.histName)(h);
    const archived = (0, shared.isArchivedHistory)(h);
    const t = h.ended;
    const row = { name, glyph: (0, shared.sessionGlyph)(h.kind, h.surface || "cli"), ended: true,
      sub: [shared.KIND_LABEL[h.kind] || h.kind, (0, shared.archiveLabel)(h), (0, shared.machineName)(h.machine), t ? (0, shared.ago)(t) : ""].filter(Boolean).join(" · ") };
    const html = (0, shared.sideSessionHTML)(row, { id, key: archived && !h.archived_at ? "" : key, archived, canPin: false, unread: (0, shared.isRowUnread)({ src: "hist", mark }),
      href: "#/h/" + encodeURIComponent(h.id), attrs: ` data-row="${(0, shared.esc)(id)}"`, active: shared.view === "ext" && shared.extCur === id });
    return { id, html, key, mark, machine: h.machine || "", kind: h.kind, src: "hist", session: h.session,
      name, cwd: h.cwd, surface: h.surface || "cli", rank: ENDED_RANK, t: Date.parse(t), lifecycle: h };
  }
  function sideRows() {
    const many = (shared.state.machines || []).length > 1;
    const rowAttrs = (id, m) => ` data-row="${(0, shared.esc)(id)}"${m?.unread ? " data-unread" : ""}`;
    const unreadDot = `<span class="dot done" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("side.unread") ?? "未读")}"></span>`;
    const tsMs = (v) => {
      if (v == null || v === "" || v === 0) return 0;
      const n = typeof v === "number" ? v : Date.parse(v);
      return Number.isFinite(n) && n > 0 ? n : 0;
    };
    const extPresentation = (e, m) => {
      const open = e.live && e.status === "idle";
      const appName = e.app ? (globalThis.DuomuI18n?.localizeServerText?.(e.app) ?? e.app) : "";
      const lastAt = tsMs(e.updated) ? e.updated : tsMs(e.started) ? e.started : 0;
      const sub = [appName || shared.KIND_LABEL[e.kind] || e.kind, many && e.machine ? (0, shared.machineName)(e.machine) : "", (e.live && !open) || !lastAt ? "" : (0, shared.ago)(lastAt)].filter(Boolean).join(" · ");
      const dot = e.live ? `<span class="dot ${(0, shared.esc)(e.status || "unknown")}" title="${(0, shared.esc)(extStateLabel(e.status))}"></span>` : m?.unread ? unreadDot : "";
      return { name: m?.title || (0, shared.extName)(e), sub, glyph: (0, shared.sessionGlyph)(e.kind, e.surface), dot, scheduled: e.scheduled, git: e.git, ended: !e.live };
    };
    const workerByPane = new Map();
    const allWorkers = shared.sup.workers || [];
    if (typeof shared.workerOwnsPane === "function" && allWorkers.length) {
      for (const a of shared.state.agents || []) {
        const w = allWorkers.find((x) => (0, shared.workerOwnsPane)(x, a));
        if (w) workerByPane.set(a.pane_id, w);
      }
    }
    const pane = (a, term) => {
      const kind = term ? "" : (0, shared.shortKind)(a.kind);
      const key = term || (0, shared.isLocalRouter)(a) ? "" : markKey(a.machine, a.kind, a.session), m = marks[key];
      const archived = isDuomuArchived({ kind, mark: m });
      const pinned = !term && !(0, shared.isLocalRouter)(a) && isRowPinned(a.pinned, kind, "pane", "cli", m);
      // Marked unread, a resting agent reads as finished and not looked at.
      const askMuted = a.status === "blocked" && !a.quiet_ask && (!!a.ask_muted || !!shared.mutedAsksLocal?.has(a.pane_id));
      const status = a.quiet_ask ? "working" : askMuted ? "muted-wait" : m?.unread && a.status === "idle" ? "done" : a.status;
      const v = status === a.status ? a : { ...a, status };
      const rank = RANK[v.status] ?? 3;
      const bucket = term ? "term" : v.status === "blocked" ? "attn" : v.status === "done" ? "done" : v.status === "muted-wait" ? "idle" : rank <= 1 ? "going" : "idle";
      const presentation = (0, shared.panePresentation)(v, { workerByPane });
      const active = (shared.view === "pane" && v.pane_id === shared.current) || (!shared.view && shared.lastSideRow === v.pane_id);
      const href = "#/p/" + encodeURIComponent(a.pane_id), attrs = rowAttrs(a.pane_id, m);
      const html = (0, shared.sideSessionHTML)(presentation, { id: a.pane_id, key, pinned, archived, active, attrs, href, unread: (0, shared.isRowUnread)({ src: "pane", status: v.status, mark: m }) });
      // A session nothing was sent in yet sits with the pinned ones until its
      // first message, so it doesn't sink among older rows. The mark is untouched.
      const fresh = !term && !!a.fresh && !pinned && !archived && !(0, shared.isLocalRouter)(a) && FRESH_STATES.has(v.status);
      const wsNum = typeof a.workspace_number === "number" && Number.isFinite(a.workspace_number) ? a.workspace_number : undefined;
      return { id: a.pane_id, src: "pane", html, presentation, href, attrs, active, duomuArchived: archived, bucket, kind, rank, t: 0,
        human: +new Date(a.human_at || 0), humanAt: a.human_at || 0, startedAt: a.started_at || 0, doneSince: a.status === "done" ? (a.done_since || 0) : 0, endedAt: 0,
        rawStatus: a.status, quietAsk: !!a.quiet_ask, wsNum, machine: a.machine || "", cwd: a.cwd, workDir: a.work_dir, projectPath: a.project_path,
        key, mark: m, session: a.session || "", name: term ? "" : presentation.name, term: term ? presentation.name : "", status, surface: "cli", ws: a.workspace_id, live: true, archived: !!a.archived, scheduled: !!a.scheduled, pinned, fresh };
    };
    // Another app's session that is only open (kept alive in the background,
    // nothing running) is listed under 最近 by its time, its dot saying it is
    // still open. Duomu's own ended sessions are reached from its conversation.
    const going = (e) => e.live && e.status !== "idle" && e.status !== "unknown";
    const workers = new Set(shared.sup.workers.map((w) => w.name));
    // A worker's session is Duomu's by its id: its title can change (Codex
    // names threads, anyone can rename them).
    const workerSessions = new Set(shared.sup.workers.map((w) => w.session).filter(Boolean));
    const duomuRan = (h) => (0, shared.isRouterHistory)(h) || workers.has(h.name) || workerSessions.has(h.session);
    const rest = (r) => {
      // Marked unread, it waits under 完成未看 until opened.
      if (r.mark?.unread && r.rank >= ENDED_RANK) r.bucket = "done";
      return r;
    };
    const duomuExtSessions = typeof shared.duomuExternalSessionSet === "function"
      ? (0, shared.duomuExternalSessionSet)()
      : workerSessions;
    const isDuomuExt = (e) => typeof shared.isDuomuExternal === "function"
      ? (0, shared.isDuomuExternal)(e, duomuExtSessions)
      : (!!e.session && duomuExtSessions.has(e.session));
    const extRows = shared.ext.filter((e) => !readOnlyHidden(e) && !isDuomuExt(e)).map((e) => {
      const kind = (0, shared.shortKind)(e.kind), machine = e.machine || "", key = markKey(machine, e.kind, e.session), m = marks[key];
      const archived = isDuomuArchived({ kind, mark: m });
      const pinned = isRowPinned(e.pinned, kind, "ext", e.surface, m);
      const presentation = extPresentation(e, m);
      const active = (shared.view === "ext" && shared.extCur === e.id) || (!shared.view && shared.lastSideRow === e.id);
      const href = "#/x/" + encodeURIComponent(e.id), attrs = rowAttrs(e.id, m);
      const html = (0, shared.sideSessionHTML)(presentation, { id: e.id, key, pinned, archived, active, attrs, href, unread: (0, shared.isRowUnread)({ src: "ext", mark: m }) });
      return rest({ id: e.id, src: "ext", html, presentation, href, attrs, active, duomuArchived: archived, kind, bucket: going(e) ? "going" : "recent", rank: going(e) ? RANK[e.status] ?? 3 : ENDED_RANK,
        t: tsMs(e.updated) || tsMs(e.started) || 0, human: tsMs(e.human_at) || tsMs(e.started) || 0, humanAt: e.human_at || 0, startedAt: e.started || e.started_at || 0, doneSince: 0, endedAt: e.ended_at || 0,
        rawStatus: e.status || "", quietAsk: false, machine, cwd: e.cwd, workDir: e.work_dir, projectDir: e.project_dir, projectPath: e.project_path, key, mark: m, session: e.session || "", name: presentation.name, status: e.status, surface: e.surface, live: !!e.live, canStop: !!e.can_stop, sendVia: e.send_via || "", canSend: !!e.can_send, readOnly: e.read_only || "", scheduled: !!e.scheduled, pinned });
    });
    const histRows = shared.hist.filter((h) => !duomuRan(h)).map((h) => {
      const kind = (0, shared.shortKind)(h.kind), machine = h.machine || "", key = markKey(machine, h.kind, h.session), m = marks[key];
      const archived = isDuomuArchived({ kind, mark: m });
      const pinned = isRowPinned(h.pinned, kind, "hist", "cli", m);
      const id = "h:" + h.id;
      const sub = [shared.KIND_LABEL[h.kind] || h.kind, many ? (0, shared.machineName)(h.machine) : "", (0, shared.ago)(h.ended)].filter(Boolean).join(" · ");
      const presentation = { name: m?.title || (0, shared.histName)(h), sub, glyph: (0, shared.sessionGlyph)(h.kind, "cli"), dot: m?.unread ? unreadDot : "", scheduled: h.scheduled, git: h.git, ended: true };
      const active = (shared.view === "ext" && shared.extCur === id) || (!shared.view && shared.lastSideRow === id);
      const href = "#/h/" + encodeURIComponent(h.id), attrs = rowAttrs(id, m);
      const html = (0, shared.sideSessionHTML)(presentation, { id, key, pinned, archived, active, attrs, href, unread: (0, shared.isRowUnread)({ src: "hist", mark: m }) });
      return rest({ id, src: "hist", html, presentation, href, attrs, active, duomuArchived: archived, kind, bucket: "recent", rank: ENDED_RANK, t: new Date(h.ended),
        human: +new Date(h.human_at || h.ended), humanAt: h.human_at || 0, startedAt: h.started_at || h.worker_created_at || 0, doneSince: 0, endedAt: h.ended || h.ended_at || 0,
        rawStatus: "ended", quietAsk: false, machine, cwd: h.cwd, workDir: h.work_dir, projectPath: h.project_path,
        key, mark: m, session: h.session || "", name: presentation.name, surface: "cli", live: false, scheduled: !!h.scheduled, pinned });
    });
    // An app can list a session herdr ran too (Antigravity's lists the CLI's):
    // one row each, the app's while it runs there, herdr's otherwise.
    const liveKeys = new Set(extRows.filter((r) => r.live && r.key).map((r) => r.key));
    const histKeys = new Set(histRows.map((r) => r.key).filter(Boolean));
    const paneRows = [
      ...shared.state.agents.filter((a) => !(0, shared.isLocalRouter)(a) || a.status === "blocked").map((a) => pane(a, false)),
      ...shared.state.shells.filter((a) => !a.worker_shell).map((a) => pane(a, true)),
    ];
    // A pane herdr just started can still show up as a live external session
    // inside the scan window, producing two rows for one session. Pane rows
    // are authoritative; drop only the live ext row with the same key.
    const paneKeys = new Set(paneRows.map((r) => r.key).filter(Boolean));
    return [
      ...paneRows,
      ...extRows.filter((r) => (r.live || !histKeys.has(r.key)) && !(r.live && paneKeys.has(r.key))),
      ...histRows.filter((r) => !liveKeys.has(r.key)),
    ].filter((r) => !(r.archived && r.rank >= RANK.done));
  }
  // [{ key, label, on, title, rows }], in the order they are listed. In both
  // views a pinned project sits inside 置顶 with the pinned sessions, folds
  // with it, and its sessions leave the sections below.
  function sideGroups(rows, grouping = sideView) {
    const sortRows = (list) => list.sort((x, y) => (y.pinned ? 1 : 0) - (x.pinned ? 1 : 0) || x.rank - y.rank || y.t - x.t);
    // Fresh sessions lead 置顶, the newest first, until their first message.
    const sortPinned = (list) => {
      const at = (r) => (0, shared.validTimestamp)(r.startedAt);
      const ws = (r) => { const n = (0, shared.workspaceSortNum)(r); return Number.isFinite(n) ? n : -1; };
      const fresh = list.filter((r) => r.fresh).sort((x, y) => at(y) - at(x) || ws(y) - ws(x));
      return [...fresh, ...sortRows(list.filter((r) => !r.fresh))];
    };
    const onTop = (r) => r.pinned || r.fresh;
    const status = grouping === "status";
    const isAttn = status ? (r) => (0, shared.statusIsBlocked)(r) : (r) => r.bucket === "attn";
    const loose = rows.filter((r) => !isAttn(r) && !onTop(r));
    // The status view sorts by state and only lifts pinned projects out of it;
    // each project's pin is read once per render, not once per row.
    const pins = new Map();
    const projectPinned = (r) => {
      const key = (0, shared.rowProjectKey)(r);
      if (!pins.has(key)) pins.set(key, (0, shared.projectPin)(key));
      return pins.get(key);
    };
    const pinnedLoose = status ? loose.filter(projectPinned) : loose;
    const projects = pinnedLoose.length ? projectGroups(pinnedLoose, sortRows) : [];
    const pinnedProjects = projects.filter((g) => g.pinned);
    const attn = rows.filter(isAttn);
    const pinnedGroup = { key: "pinned", label: groupLabel("pinned", "置顶"), rows: sortPinned(rows.filter((r) => onTop(r) && !isAttn(r))), projects: pinnedProjects };
    if (status) {
      const inPinnedProject = new Set(pinnedProjects.flatMap((g) => g.rows));
      const rest = rows.filter((r) => !onTop(r) && !isAttn(r) && !inPinnedProject.has(r));
      return [
        { key: "attn", label: groupLabel("attn", "需要你"), rows: attn.sort(shared.compareStatusAttnRows) },
        pinnedGroup,
        ...STATUS_GROUPS.filter(([k]) => k !== "attn").map(([key, label]) => {
          const list = rest.filter((r) => (0, shared.statusBucket)(r) === key);
          if (key === "going") {
            list.sort(shared.compareStatusRows);
            return { key, label: groupLabel(key, label), rows: list, countHTML: (0, shared.mergedCountHTML)(list) };
          }
          return { key, label: groupLabel(key, label), rows: sortRows(list) };
        }),
      ];
    }
    return [
      { key: "attn", label: groupLabel("attn", "需要你"), rows: sortRows(attn) },
      pinnedGroup,
      ...projects.filter((g) => !g.pinned),
    ];
  }
  // A project is its full repository root on one computer: a repository and
  // its worktrees (wherever they live) are one project. Pinned projects come
  // first; the rest keeps its recent-activity order.
  function projectGroups(rows, sortRows) {
    const allProjectRows = shared.sideAllRows?.length ? shared.sideAllRows : rows;
    shared.migrateProjectPrefs?.(allProjectRows, shared.projectSourcesReady?.() === true);
    const by = new Map();
    for (const r of rows) {
      const path = repoOf(r.projectPath || r.projectDir || r.cwd), label = (0, shared.projectLabelOf)(r), key = (0, shared.rowProjectKey)(r);
      if (!by.has(key)) by.set(key, { key, machine: r.machine, label, baseLabel: label, rootPath: path || "", paths: new Set(), project: true, rows: [], rootRows: [], derivedRows: [], last: 0 });
      const g = by.get(key);
      if (path) {
        if (!g.rootPath) g.rootPath = path;
        g.paths.add((0, shared.tilde)(path));
      }
      g.rows.push(r); g.last = Math.max(g.last, r.human || 0);
    }
    const displayLabels = shared.projectDisplayLabels?.(allProjectRows) || new Map();
    for (const [key, project] of by) project.label = displayLabels.get(key) || project.label;
    const pinPrefs = typeof shared.readProjectPins === "function" ? shared.readProjectPins() : null;
    const isProjectPinned = (key) => (pinPrefs ? !!pinPrefs[key]?.p : (0, shared.projectPin)(key));
    for (const g of by.values()) g.pinned = isProjectPinned(g.key);
    const groups = [...by.values()].sort((x, y) => Number(y.pinned) - Number(x.pinned)
      || y.last - x.last || x.label.localeCompare(y.label));
    // O(P) cross-machine baseLabel collision index instead of O(P^2) scan.
    const machinesByBaseLabel = new Map();
    for (const g of groups) {
      let set = machinesByBaseLabel.get(g.baseLabel);
      if (!set) machinesByBaseLabel.set(g.baseLabel, set = new Set());
      set.add(g.machine);
    }
    for (const g of groups) {
      g.title = [...g.paths].join("\n");
      // Path suffixes disambiguate local roots; another computer using the
      // original basename still needs its machine label.
      if ((machinesByBaseLabel.get(g.baseLabel)?.size || 0) > 1) g.on = (0, shared.machineName)(g.machine);
      sortRows(g.rows);
      for (const r of g.rows) ((0, shared.isDerivedRow)(r) ? g.derivedRows : g.rootRows).push(r);
    }
    return groups;
  }
  // Each group leads with the icon the app already uses for that state:
  // the hand for 需要你, the pin for 置顶, play / done / stopped / archive /
  // terminal for the status sections.
  const GROUP_ICONS = { attn: "hand", pinned: "pin", going: "play", recent: "circle-check", stopped: "circle-dot", archived: "archive", term: "terminal" };
  const groupIcon = (g) => g.project ? shared.FOLDER_SVG : GROUP_ICONS[g.key] ? (0, shared.ico)(GROUP_ICONS[g.key], `gico grp-ico${g.key === "attn" ? " grp-attn" : ""}`) : "";
  const sessionGroupTitle = (g, count, icon = groupIcon(g)) =>
    `<h2>${icon}<span class="gname">${(0, shared.esc)(g.label)}</span>${g.on ? `<span class="gon">${(0, shared.esc)(g.on)}</span>` : ""}${g.countHTML ? g.countHTML : count ? `<span class="count">${(0, shared.esc)(count)}</span>` : ""}</h2>`;

  // A Feishu worker whose pane was reclaimed still sits in the 2-minute fade
  // window: build a quiet ended row from the summary so the folder can show it
  // without any live agent data.
  // One presentation for every ended Feishu row, whether its pane still renders
  // or was reclaimed: the capped task title as the name and the source
  // conversation plus done/fading state as the subtitle.
  function larkEndedPresentation(w, baseGlyph, { withFade = true } = {}) {
    const failed = w.status === "failed" || w.status === "error";
    const stateText = failed
      ? (globalThis.DuomuI18n?.t("side.lark.failed") ?? "已失败")
      : (globalThis.DuomuI18n?.t("side.lark.done") ?? "已完成");
    const fade = globalThis.DuomuI18n?.t("side.lark.fading") ?? "即将自动移出";
    const title = w.title || w.name;
    const sub = [w.conv_name, stateText, (0, shared.ago)(w.ended_at), withFade ? fade : ""]
      .filter(Boolean).join(" · ");
    return {
      name: title,
      sub,
      glyph: baseGlyph || (0, shared.sessionGlyph)(w.kind, "cli"),
      dot: `<span class="dot ${failed ? "error" : "done"}"></span>`,
      ended: true,
    };
  }
  // A Feishu worker whose pane was reclaimed still sits in the 2-minute fade
  // window: build a quiet ended row from the summary so the folder can show it
  // without any live agent data.
  function endedLarkRow(w, extBySession = null, histBySession = null) {
    const id = "larkw:" + w.name;
    const ext = w.session ? (extBySession ? extBySession.get(w.session) : shared.ext.find((e) => e.session === w.session)) : null;
    const hist = !ext && w.session ? (histBySession ? histBySession.get(w.session) : shared.hist.find((h) => h.session === w.session)) : null;
    const href = ext ? "#/x/" + encodeURIComponent(ext.id) : hist ? "#/h/" + encodeURIComponent(hist.id) : "";
    const presentation = larkEndedPresentation(w);
    const attrs = ` data-row="${(0, shared.esc)(id)}"`;
    const row = { id, src: "lark-ended", presentation, href, attrs, active: false,
      bucket: "recent", kind: (0, shared.shortKind)(w.kind), rank: ENDED_RANK,
      t: Date.parse(w.ended_at) || 0, machine: w.machine || "", name: presentation.name,
      status: w.status, live: false, pinned: false, session: w.session || "", ended: true };
    row.html = (0, shared.sideSessionHTML)(presentation, { id, key: "", archived: false, canPin: false, active: false, href, attrs });
    // With no surviving external session there is nowhere to navigate: the row
    // renders as a <button type="button">. Drop it from the tab order and mark
    // it non-interactive rather than leaving a focusable control that does nothing.
    if (!href) {
      row.html = row.html.replace('type="button"', 'type="button" tabindex="-1" aria-disabled="true"');
    }
    return row;
  }
  // Recover a Feishu worker's persisted pin after its pane is gone. The hub mark
  // is keyed by machine/kind/session, which the worker summary still carries, so
  // the pin survives pane reclamation even though no live pane row remains.
  function isWorkerPinned(w) {
    if (!w || !w.session) return false;
    const key = markKey(w.machine, w.kind, w.session);
    return !!key && !!marks[key]?.pinned;
  }
  // Archive wins over the recovered pin: a worker the human archived must not
  // be resurrected into 置顶 by the synthetic row, even if its pin is still set.
  function isWorkerArchived(w) {
    if (!w || !w.session) return false;
    const key = markKey(w.machine, w.kind, w.session);
    if (!key) return false;
    return isDuomuArchived({ kind: (0, shared.shortKind)(w.kind), mark: marks[key] });
  }
  // A live Feishu task reads "source conversation · state · sent N ago".
  const larkLiveSub = (w) => [w.conv_name, extStateLabel(w.status), (0, shared.ago)(w.created_at)].filter(Boolean).join(" · ");
  // A pinned Feishu worker whose pane was reclaimed is rendered back into the
  // 置顶 group (never the fade folder), carrying its real mark key so the
  // existing pin/unpin and navigation actions keep working.
  function pinnedLarkRow(w, extBySession = null, histBySession = null) {
    const id = "larkw:" + w.name;
    const key = markKey(w.machine, w.kind, w.session);
    const ext = w.session ? (extBySession ? extBySession.get(w.session) : shared.ext.find((e) => e.session === w.session)) : null;
    const hist = !ext && w.session ? (histBySession ? histBySession.get(w.session) : shared.hist.find((h) => h.session === w.session)) : null;
    const href = ext ? "#/x/" + encodeURIComponent(ext.id) : hist ? "#/h/" + encodeURIComponent(hist.id) : "";
    const presentation = w.ended
      ? larkEndedPresentation(w, undefined, { withFade: false })
      : {
          name: w.title || w.name,
          sub: larkLiveSub(w), subTime: (0, shared.ago)(w.created_at) || undefined,
          glyph: (0, shared.sessionGlyph)(w.kind, "cli"),
          dot: "", ended: false,
        };
    const attrs = ` data-row="${(0, shared.esc)(id)}"`;
    const mark = marks[key] || {};
    const archived = isDuomuArchived({ kind: (0, shared.shortKind)(w.kind), mark });
    const row = { id, src: "lark-pinned", presentation, href, attrs, active: false,
      bucket: "pinned", kind: (0, shared.shortKind)(w.kind),
      rank: w.ended ? ENDED_RANK : (RANK[w.status] ?? 3),
      t: Date.parse(w.ended_at) || 0, machine: w.machine || "", name: presentation.name,
      status: w.status, live: !w.ended, pinned: true, key, mark,
      session: w.session || "", ended: !!w.ended };
    row.html = (0, shared.sideSessionHTML)(presentation, { id, key, pinned: true, archived, canPin: true, active: false, href, attrs });
    if (!href) {
      row.html = row.html.replace('type="button"', 'type="button" tabindex="-1" aria-disabled="true"');
    }
    return row;
  }
  // Rewrite a live Feishu pane row's subtitle to "source conversation · state"
  // so the folder reads by conversation instead of machine/working directory.
  function larkLiveRow(row, worker) {
    if (!row.presentation) return row;
    // Inline mark-as-read only exists where the sidebar branch supplies
    // isRowUnread; standalone it is undefined and the option is simply omitted.
    const unread = shared.isRowUnread ? (0, shared.isRowUnread)(row) : undefined;
    if (worker.ended) {
      // Same ended presentation as a reclaimed-pane row, but keep this pane's
      // real glyph, navigation target and inline mark-as-read action.
      const presentation = larkEndedPresentation(worker, row.presentation.glyph);
      const endedRow = { ...row, presentation, ended: true, status: worker.status, name: presentation.name };
      endedRow.html = (0, shared.sideSessionHTML)(presentation, {
        id: row.id, key: row.key || "", pinned: !!row.pinned, archived: !!row.archived,
        active: !!row.active, href: row.href, attrs: row.attrs, unread,
      });
      return endedRow;
    }
    if (!worker.conv_name) return row;
    const presentation = { ...row.presentation, sub: larkLiveSub(worker), subTime: (0, shared.ago)(worker.created_at) || undefined };
    return { ...row, presentation, html: (0, shared.sideSessionHTML)(presentation, {
      id: row.id, key: row.key || "", pinned: !!row.pinned, archived: !!row.archived,
      active: !!row.active, href: row.href, attrs: row.attrs, unread,
    }) };
  }
  // The virtual folder collecting Feishu message tasks, placed below 置顶.
  // liveRows are already rendered (the caller reuses the same objects for the
  // batch mark-as-read scope); endedRows are the short-lived fade rows.
  function larkTaskGroup(liveRows, endedRows, query) {
    // Deterministic order instead of trusting the herdr listing: active rows
    // first by status rank, then most recently active; ended rows (rank ENDED)
    // naturally sink to the bottom, newest fade row first among them. Stable.
    const rows = [...liveRows, ...endedRows]
      .sort((x, y) => (x.rank ?? ENDED_RANK) - (y.rank ?? ENDED_RANK) || (y.t || 0) - (x.t || 0));
    if (!rows.length) return null;
    const down = larkConnectionDown();
    const logo = larkFolderLogoHTML();
    const conn = down
      ? `<span class="lark-conn-label">${(0, shared.esc)(globalThis.DuomuI18n?.t("side.lark.reconnecting") ?? "正在重连")}</span><span class="dot lark-conn-down" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("side.lark.reconnectTip") ?? "飞书实时连接中断，正在重连；重放消息按 ID 去重，不会重复派单")}"></span>`
      : "";
    const fk = shared.LARK_TASK_FOLD_KEY;
    // While searching, a folder with a match is forced open and the stored fold
    // is ignored, matching project folder behavior.
    const folded = foldOf(fk, fk in sideFold ? sideFold[fk] : false, query);
    const title = globalThis.DuomuI18n?.t("side.lark.folder") ?? "飞书消息任务";
    const countHTML = typeof shared.projectAgentsHTML === "function"
      ? (0, shared.projectAgentsHTML)(rows)
      : `<span class="count">${rows.length}</span>`;
    const summaryHTML = `<h2>${logo}<span class="gname">${(0, shared.esc)(title)}</span>${conn}${countHTML}</h2>`;
    const listItems = rows.map((r) => ({ key: "row:" + r.id, sig: r.html, html: r.html }));
    const listSig = listItems.map((it) => it.key + ":" + it.sig).join("\0");
    const fullHTML = `<details class="group lark-task-fold" data-fold="${(0, shared.esc)(fk)}" data-dflt="0" ${folded ? "" : "open"}>
        <summary>${summaryHTML}</summary>
        <ul class="list">${rows.map((r) => r.html).join("")}</ul>
      </details>`;
    return {
      key: "lark-tasks", lark: true, label: title, rows, folded,
      html: fullHTML,
      descriptor: {
        kind: "group",
        fold: fk,
        open: !folded,
        dflt: "0",
        cls: "group lark-task-fold",
        offline: "",
        summaryTitle: "",
        summaryHTML,
        summarySig: "\0" + summaryHTML,
        archiveActionHTML: "",
        listClass: "list",
        listItems,
        listSig,
        derived: null,
        projects: null,
        sig: fk + "|" + (folded ? 0 : 1) + "|" + summaryHTML + "|" + listSig,
        html: () => fullHTML,
      },
    };
  }
  // Only a real channel fault (error: sync disconnected, process failed or
  // dial error) shows the reconnect indicator. "pending" is a connector still
  // starting and "login" means the user must sign in again; neither is an
  // in-progress reconnect, so they must not raise the amber label. A disabled
  // (off) extension is an intentional state, not an outage either.
  function larkConnectionDown() {
    const links = shared.sup?.ext_links || {};
    return Object.entries(links).some(([id, state]) =>
      (0, shared.larkConvExt)(id) && state === "error");
  }
  // The connector logo is served straight by the hub (and from ext-icons/ in
  // the static demo), so the folder can render it before the lazily-loaded
  // 接入 data has taught duomuExt its icon cache.
  function larkFolderLogoHTML() {
    const cached = window.duomuExt?.logo?.("larkx");
    if (cached) return cached;
    const src = window.__duomuDemo ? "ext-icons/larkx.png" : "/api/ext/larkx/icon";
    return `<img class="src-logo" src="${(0, shared.esc)(src)}" alt="">`;
  }

  const LEADER_FOLD_KEY = "sideLeaderFold";
  const sideHere = (r) => shared.view === "ext" ? r.id === shared.extCur : shared.view === "pane" && r.id === shared.current;
  // Opening a session marked unread reads it, once per opening: marking the
  // open one unread keeps it so.
  let hereSeen = "";
  function readOnOpen(all) {
    // An offline computer's cached row is look-only: opening it marks nothing;
    // once the computer is back and the row is live, the usual read applies.
    const here = all.find((r) => !r.offlineCache && sideHere(r));
    if (here?.id === hereSeen) return;
    hereSeen = here?.id || "";
    if (here?.mark?.unread) setMark(here.key, { unread: false }).catch((err) => (0, shared.toast)(err.message, "attn"));
  }
  // Folded leader trees, by run id, kept across reloads like the group folds.
  const foldedLeaders = new Set(shared.store.get(LEADER_FOLD_KEY, []) || []);
  function renderSideRowHTML(row, { tree, inMergedStatus = false } = {}) {
    if (!row.presentation) return row.html;
    const subKind = inMergedStatus ? (0, shared.statusSubKind)(row) : "";
    const statusUnread = inMergedStatus && subKind === "unread";
    const presentation = statusUnread && row.src === "ext"
      ? { ...row.presentation, dot: `<span class="dot done" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("side.unread") ?? "未读")}"></span>` }
      : row.presentation;
    const html = (0, shared.sideSessionHTML)(presentation, {
      id: row.id, key: row.key, pinned: row.pinned, archived: row.duomuArchived ?? row.archived, tree,
      href: row.href || "#/p/" + encodeURIComponent(row.id),
      attrs: row.attrs || ` data-row="${(0, shared.esc)(row.id)}"${row.mark?.unread ? " data-unread" : ""}`,
      active: row.active ?? (shared.view === "pane" && shared.current === row.id),
      statusUnread, unread: (0, shared.isRowUnread)(row),
    });
    return row.offlineCache ? (0, shared.unlinkRow)(html) : html;
  }
  // Reuse the displayed groups when possible. A filtered sidebar only needs
  // a second grouping when the settings page requests the unfiltered order.
  let projectNames = null;
  function namesFromGroups(groups) {
    const names = [];
    for (const group of groups) {
      for (const project of group.project ? [group] : group.projects || []) {
        if (project.rootPath) names.push(project.baseLabel);
      }
    }
    return names;
  }
  function allProjectNames() {
    if (projectNames) return projectNames;
    const { movedIds } = shared.partitionLarkTaskRows(shared.sup.workers, lastRows, Date.now(), undefined, isWorkerPinned);
    const rows = lastRows.filter((row) => !movedIds.has(row.id));
    projectNames = namesFromGroups(labelLeaderSessions(sideGroups(rows, "all"), rows, "all", false));
    return projectNames;
  }
  function labelLeaderSessions(groups, rows, grouping = sideView, render = true) {
    const byPane = new Map(rows.map((row) => [row.id, row]));
    const byRun = new Map();
    const isStatus = grouping === "status";
    const inMerged = (row) => isStatus && !row.pinned && !row.fresh && (0, shared.statusBucket)(row) === "going";
    for (const run of shared.sup.leaders || []) {
      const row = byPane.get(run.pane);
      if (!row?.presentation) continue;
      byRun.set(run.id, { run, row, children: [] });
      if (!render) continue;
      row.presentation.name = run.title;
      row.presentation.owned = true;
      const sentAgo = (0, shared.ago)(run.created_at || run.started_at);
      row.presentation.sub = [run.machine_name, run.alias || run.primitive, sentAgo].filter(Boolean).join(" · ");
      row.presentation.subTime = sentAgo || undefined;
      row.html = renderSideRowHTML(row, { inMergedStatus: inMerged(row) });
      row._leaderRendered = true;
    }
    const moved = new Set();
    for (const { run, row } of byRun.values()) {
      const parent = byRun.get(run.parent);
      if (!parent || row.pinned || row.fresh) continue;
      if (isStatus) {
        if ((0, shared.statusLeaderState)(parent.row) !== (0, shared.statusLeaderState)(row)) continue;
      } else if (row.bucket === "attn") continue;
      parent.children.push(row);
      moved.add(row.id);
    }
    for (const { run, row, children } of byRun.values()) {
      if (!render || !children.length) continue;
      if (isStatus && inMerged(row)) children.sort(shared.compareStatusRows);
      const id = shared.esc(run.id), collapsed = foldedLeaders.has(run.id), tree = "leader-tree-" + id;
      const childHTML = children.map((child) => renderSideRowHTML(child, { inMergedStatus: inMerged(child) })).join("");
      row.html = renderSideRowHTML(row, {
        inMergedStatus: inMerged(row),
        tree: {
          toggle: `<button type="button" class="icon-btn leader-tree-toggle" data-leader-tree="${id}" aria-controls="${tree}" aria-expanded="${!collapsed}" aria-label="${shared.esc(collapsed ? (globalThis.DuomuI18n?.t("side.expandChildren") ?? "展开子会话") : (globalThis.DuomuI18n?.t("side.collapseChildren") ?? "收起子会话"))}">${shared.ico("chevron-right")}</button>`,
          list: `<ul class="list leader-tree" id="${tree}"${collapsed ? " hidden" : ""}>${childHTML}</ul>`,
        },
      });
      row._leaderRendered = true;
    }
    if (!moved.size) return groups;
    // A child shown under its parent's tree leaves every other list it was in,
    // pinned projects included.
    const unmoved = (list) => list.filter((row) => !moved.has(row.id));
    return groups.flatMap((group) => {
      const visible = unmoved(group.rows);
      // A pinned project left empty goes too, and 置顶 with it once nothing is left.
      const projects = group.projects?.map((p) => ({ ...p, rows: unmoved(p.rows) })).filter((p) => p.rows.length);
      const keep = visible.length || projects?.length || !(group.rows.length || group.projects?.length) || group.key === "going";
      return keep ? [{ ...group, rows: visible, ...(projects ? { projects } : {}) }] : [];
    });
  }
  shared.$("#side-groups").addEventListener("click", (event) => {
    const button = event.target.closest("[data-leader-tree]");
    if (!button) return;
    const id = button.dataset.leaderTree;
    if (foldedLeaders.has(id)) foldedLeaders.delete(id);
    else foldedLeaders.add(id);
    // Runs that are gone take their fold with them.
    const runs = new Set((shared.sup.leaders || []).map((run) => run.id));
    for (const run of foldedLeaders) if (!runs.has(run)) foldedLeaders.delete(run);
    shared.store.set(LEADER_FOLD_KEY, [...foldedLeaders]);
    renderSessions();
    shared.$(`[data-leader-tree="${CSS.escape(id)}"]`)?.focus({ preventScroll: true });
  });
  function renderSessions() {
    const all = (0, shared.withOfflineCache)(sideRows().filter((r) => !isDuomuArchived(r)), renderSideRowHTML);
    lastRows = all;
    readOnOpen(all);
    sideByRow = new Map(all.filter((r) => r.kind || r.term).map((r) => [r.id, r]));
    (0, shared.rememberShareTargets)(all);
    const sources = JSON.stringify([shared.localState.ok, shared.localShareStateReady, shared.localExtReady, shared.state.agents.map((a) => a.pane_id),
      shared.state.shells.map((a) => a.pane_id), shared.ext.map((e) => e.id), (shared.state.machines || []).map((m) => [m.id, m.online])]);
    if (sources !== shared.draftSources) {
      shared.draftSources = sources;
      for (const key of shared.missingSince.keys()) if (!(0, shared.draftMissingFromLists)(key)) shared.missingSince.delete(key);
      (0, shared.scheduleDraftPrune)();
    }
    const kindOf = (r) => r.bucket === "term" ? "term" : r.kind;
    const nOn = {};
    for (const r of all) nOn[r.machine] = (nOn[r.machine] || 0) + 1;
    const ms = shared.state.machines || [];
    // A hub computer is the hub's own machine: this hub's local one, or a
    // remote hub whose tagged id is only its "!<key>" suffix (bare id empty).
    const isHubMachine = (m) => m.local === true || (!!m.hub && String(m.id).split("!")[0] === "");
    const hubIds = new Set(ms.filter(isHubMachine).map((m) => m.id));
    const online = (id) => { const m = ms.find((x) => x.id === id); return m ? (m.local ? shared.state.ok : m.online) : undefined; };
    let on = sideView.startsWith("m:") ? sideView.slice(2) : null;
    const isAttn = (r) => sideView === "status" ? (0, shared.statusIsBlocked)(r) : r.bucket === "attn";
    const now = Date.now();
    // Chip eligibility uses one global source of truth: partition the Feishu
    // workers against every sidebar row BEFORE the machine/kind/search filters.
    // The globally visible synthetic tasks (fade-window ended rows and
    // non-archived recovered pins) derive both the candidates and the counts,
    // so selecting one computer or searching never removes another computer's
    // chip, and a worker past its fade window stops being a candidate at all.
    const globalLark = (0, shared.partitionLarkTaskRows)(shared.sup.workers, all, now, isAttn, isWorkerPinned);
    const globalSyntheticWorkers = [
      ...globalLark.ended,
      ...globalLark.pinnedOrphans.filter((w) => !isWorkerArchived(w)),
    ];
    for (const w of globalSyntheticWorkers) {
      const id = w.machine || "";
      nOn[id] = (nOn[id] || 0) + 1;
    }
    const candidateIds = [...ms.map((m) => m.id), ...all.map((r) => r.machine), ...globalSyntheticWorkers.map((w) => w.machine || "")];
    // A chip needs a visible task of its own (or an active saved filter). Hub
    // computers keep the fixed "hub" name and sink to the end of the row.
    const orderChips = (counts) => {
      const seen = new Set();
      const chips = [];
      for (const id of candidateIds) {
        if (seen.has(id)) continue;
        seen.add(id);
        if (counts[id] || id === on) chips.push(id);
      }
      return [...chips.filter((id) => !hubIds.has(id)), ...chips.filter((id) => hubIds.has(id))];
    };
    const ids = orderChips(nOn);
    // A computer that is gone (not even offline) leaves the view on all.
    if (on !== null && !ids.includes(on)) { on = null; sideView = "all"; }
    const inView = (r) => on === null || r.machine === on;
    const query = shared.sideQuery.trim();
    if (!query) for (const k of Object.keys(searchFold)) delete searchFold[k];
    const viewRows = all.filter((r) => inView(r) || isAttn(r));
    let rows = sideKind ? viewRows.filter((r) => kindOf(r) === sideKind || isAttn(r)) : viewRows;
    if (query) {
      const hitProjects = new Set();
      for (const r of all) {
        if ((0, shared.projectLabelMatches)((0, shared.projectLabelOf)(r))) hitProjects.add((0, shared.rowProjectKey)(r));
      }
      rows = rows.filter((r) => hitProjects.has((0, shared.rowProjectKey)(r)) || (0, shared.rowMatchesQuery)(r));
    }
    // Feishu message tasks form a virtual folder that is not owned by any
    // project, so its rows are partitioned before the project archive and
    // search filters and are exempt from both. They still obey machine/kind.
    const larkScopedRows = all.filter((r) => (inView(r) || isAttn(r))
      && (!sideKind || kindOf(r) === sideKind || isAttn(r)));
    const larkPartition = (0, shared.partitionLarkTaskRows)(shared.sup.workers, larkScopedRows, now, isAttn, isWorkerPinned);
    const larkTerms = (0, shared.queryTerms)();
    const renderedLarkLive = larkPartition.live
      .filter(({ row, worker }) => (0, shared.larkMatchesTerms)(worker, row, larkTerms))
      .map(({ row, worker }) => larkLiveRow(row, worker));
    const obeysMachineKind = (w) => (on === null || w.machine === on)
      && (!sideKind || (0, shared.shortKind)(w.kind) === sideKind);
    const extBySession = new Map();
    const histBySession = new Map();
    if (larkPartition.ended.length || larkPartition.pinnedOrphans.length) {
      const extList = typeof shared.ext !== "undefined" && Array.isArray(shared.ext) ? shared.ext : [];
      for (const e of extList) if (e.session && !extBySession.has(e.session)) extBySession.set(e.session, e);
      const histList = typeof shared.hist !== "undefined" && Array.isArray(shared.hist) ? shared.hist : [];
      for (const h of histList) if (h.session && !histBySession.has(h.session)) histBySession.set(h.session, h);
    }
    const larkEndedRows = larkPartition.ended
      .filter(obeysMachineKind)
      .filter((w) => (0, shared.larkMatchesTerms)(w, null, larkTerms))
      .map((w) => endedLarkRow(w, extBySession, histBySession));
    const larkEndedShown = (0, shared.markOffline)(larkEndedRows);
    // Reclaimed but persistently pinned workers go back to 置顶, not the folder.
    // Archive takes precedence (no resurrection), and they obey the active
    // search just like every other row, so a no-match query hides them too.
    const pinnedOrphanRows = larkPartition.pinnedOrphans
      .filter((w) => !isWorkerArchived(w))
      .filter(obeysMachineKind)
      .filter((w) => (0, shared.larkMatchesTerms)(w, null, larkTerms))
      .map((w) => pinnedLarkRow(w, extBySession, histBySession));
    const pinnedOrphanShown = (0, shared.markOffline)(pinnedOrphanRows);
    // Their unpin, archive and menu look the row up here like any other row.
    for (const r of pinnedOrphanShown) sideByRow.set(r.id, r);
    const regularRows = rows.filter((r) => !larkPartition.movedIds.has(r.id)).concat(pinnedOrphanShown);
    const larkGroup = larkTaskGroup(renderedLarkLive, larkEndedShown, query);
    // The batch mark-as-read scope is exactly what is on screen after every
    // filter, including the Feishu folder rows and reclaimed pinned rows.
    visibleRows = [...regularRows, ...renderedLarkLive, ...larkEndedShown];
    const nKind = {};
    for (const r of all) if (inView(r)) nKind[kindOf(r)] = (nKind[kindOf(r)] || 0) + 1;
    // The same Feishu task rows the computer counts include.
    for (const w of globalSyntheticWorkers) {
      if (on !== null && (w.machine || "") !== on) continue;
      const k = (0, shared.shortKind)(w.kind);
      nKind[k] = (nKind[k] || 0) + 1;
    }
    const viewList = [["all", globalThis.DuomuI18n?.t("side.viewAll") ?? "全部"], ["status", globalThis.DuomuI18n?.t("side.viewStatus") ?? "状态"], ...(ids.length > 1 || on !== null ? ids.map((id) => {
      const isHub = hubIds.has(id);
      // Every hub chip reads "hub"; its real machine name survives on hover
      // and for assistive tech, so two hubs in one row stay distinguishable.
      const realName = (0, shared.machineName)(id);
      return ["m:" + id, isHub ? "hub" : realName, online(id), isHub ? realName : "", (0, shared.machineColor)(id)];
    }) : [])];
    const viewHTML = viewList.map(([v, label, up, title, color]) =>
      `<button type="button" data-view="${(0, shared.esc)(v)}" class="${[v === sideView ? "on" : "", color && up ? "vm" : ""].filter(Boolean).join(" ")}"${color && up ? ` style="--mc: ${color}"` : ""}${title ? ` title="${(0, shared.esc)(title)}" aria-label="${(0, shared.esc)(title)}"` : ""}>${up === undefined ? "" : `<span class="dot ${up ? "online" : "offline"}"></span>`}${(0, shared.esc)(label)}</button>`).join("");
    const kinds = shared.SIDE_KINDS.filter(([v]) => nKind[v] || v === sideKind);
    const chipsHTML = kinds.length < 2 && !sideKind ? "" : kinds.map(([v, label]) => {
      const text = v === "term" ? (globalThis.DuomuI18n?.t("launch.shell") ?? label) : label;
      const mark = (0, shared.sessionGlyph)(v === "term" ? "shell" : v);
      return `<button type="button" data-kind="${v}" class="${v === sideKind ? "on" : ""}" title="${(0, shared.esc)(text)}" aria-label="${(0, shared.esc)(`${text} ${nKind[v] || 0}`)}"><span class="kmark" aria-hidden="true">${mark}</span><span class="k">${nKind[v] || 0}</span></button>`;
    }).join("");

    const tSide = (key, zh, vars) => globalThis.DuomuI18n?.t(key, vars, zh) ?? zh;
    const matchedProjects = query ? new Set(rows.map((r) => (0, shared.rowProjectKey)(r))) : null;
    const derivedMap = typeof shared.readDerivedOpenMap === "function" ? shared.readDerivedOpenMap() : null;
    const projectCtx = { query, rows, sideFold, foldOf, endedRank: ENDED_RANK, extAll, recentN: shared.RECENT_N, matchedProjects, derivedMap };
    const projectGroupDesc = (g) => {
      if (typeof shared.projectGroupDescriptor === "function") return (0, shared.projectGroupDescriptor)(g, projectCtx);
      const html = (0, shared.renderProjectGroup)(g, projectCtx);
      return { kind: "group", fold: "p:" + g.key, sig: html, html: () => html };
    };
    const groupDesc = (g) => {
      if (g.lark) return g.descriptor;
      if (g.project) return projectGroupDesc(g);
      const mergedStatus = sideView === "status" && g.key === "going";
      const open = g.rows.filter((r) => r.rank < ENDED_RANK), ended = g.rows.filter((r) => r.rank >= ENDED_RANK);
      let shown = extAll || g.key === "pinned" ? ended : ended.slice(0, shared.RECENT_N);
      const cur = shared.view === "ext" && shared.extCur && ended.find((r) => r.id === shared.extCur && !shown.includes(r));
      if (cur) shown = [...shown, cur];
      const cold = typeof shared.lifecycle !== "undefined" && shared.lifecycle[g.key];
      if (cold) shown = ended;
      const fk = (g.project ? "p:" : "status:") + g.key;
      const dflt = !!cold || (!g.project && g.key === "term" && sideKind !== "term");
      const stored = fk in sideFold ? sideFold[fk] : dflt;
      // A searched group with hits shows them; the archive pages keep their fold.
      const folded = cold ? stored : foldOf(fk, stored, query);
      const busy = !mergedStatus && g.key === "going" ? g.rows.filter((r) => r.rank <= 1).length : 0;
      // A pinned project counts as one entry in 置顶, however many sessions it holds.
      const pinnedProjects = g.projects || [];
      const count = g.count ?? (busy ? (globalThis.DuomuI18n?.t("side.busyCount", { n: busy }) ?? `${busy} 个在跑`) : g.rows.length + pinnedProjects.length || "");
      const titleGroup = g.key === "pinned" ? { ...g, countHTML: (0, shared.pinnedCountHTML)(g.rows, pinnedProjects.length) } : g;
      const archived = g.key === "archived";
      const archiveAction = archived && (g.total || count)
        ? `<button type="button" class="archive-delete-action" data-archive-delete>${(0, shared.esc)(globalThis.DuomuI18n?.t("side.deleteAllArchived") ?? "删除全部归档")}</button>` : "";
      const empty = g.key === "going" && !g.rows.length
        ? `<li class="empty-hint">${(0, shared.esc)(globalThis.DuomuI18n?.t("side.emptyGoing") ?? "没有在跑的会话。点右上角 + 新建，或让 Duomu 派一个。")}</li>`
        : archived && !archiveAction && cold.kind === sideKind ? `<li class="empty-hint">${(0, shared.esc)(globalThis.DuomuI18n?.t("side.emptyArchived") ?? "暂无已归档的会话")}</li>` : "";
      let visibleRows;
      if (mergedStatus) {
        const keepEnded = new Set(shown);
        visibleRows = g.rows.filter((r) => r.rank < ENDED_RANK || keepEnded.has(r));
      } else {
        visibleRows = [...open, ...shown];
      }
      const listItems = [];
      for (let i = 0; i < visibleRows.length; i++) {
        const r = visibleRows[i];
        if (mergedStatus && i > 0) {
          const prevSub = (0, shared.statusSubKind)(visibleRows[i - 1]);
          const curSub = (0, shared.statusSubKind)(r);
          if (curSub !== prevSub) {
            if (curSub === "running") {
              const sep = `<li class="status-sublabel" role="presentation">${(0, shared.esc)(globalThis.DuomuI18n?.t("side.running") ?? "正在运行")}</li>`;
              listItems.push({ key: "sublabel:running", sig: sep, html: sep });
            } else if (curSub === "idle") {
              const sep = `<li class="status-sublabel" role="presentation">${(0, shared.esc)(globalThis.DuomuI18n?.t("side.grp.idle") ?? "空闲")}</li>`;
              listItems.push({ key: "sublabel:idle", sig: sep, html: sep });
            }
          }
        }
        const rowHTML = mergedStatus && !r._leaderRendered ? renderSideRowHTML(r, { inMergedStatus: true }) : r.html;
        const hashSig = typeof shared.sideHashSig === "function" ? shared.sideHashSig : (s) => s;
        const rSig = rowHTML === r.html ? (r._sig || (r._sig = hashSig(rowHTML))) : hashSig(rowHTML);
        listItems.push({ key: "row:" + r.id, sig: rSig, html: rowHTML });
      }
      if (empty) listItems.push({ key: "empty", sig: empty, html: empty });
      const moreHTML = cold ? (cold.kind === sideKind && cold.next
        ? `<li><button type="button" class="more-row" data-lifecycle-more="${g.key}">${(0, shared.esc)(globalThis.DuomuI18n?.t("side.loadMore") ?? "加载更多")}</button></li>` : "")
        : g.key !== "pinned" && ended.length > shared.RECENT_N
          ? `<li class="more-row-item" data-list-fold-sticky><button type="button" class="more-row" data-act="ext-more" data-list-fold-toggle aria-expanded="${extAll ? "true" : "false"}">${(0, shared.esc)(extAll ? (globalThis.DuomuI18n?.t("side.showLess") ?? "收起") : (globalThis.DuomuI18n?.t("side.moreCount", { n: ended.length - shared.RECENT_N }) ?? `还有 ${ended.length - shared.RECENT_N} 个`))}</button></li>` : "";
      if (moreHTML) listItems.push({ key: "more", sig: moreHTML, html: moreHTML });
      const hasList = listItems.length > 0 || !pinnedProjects.length;
      const listClass = hasList ? `list${g.key === "attn" ? " attn" : ""}` : null;
      const hashSig = typeof shared.sideHashSig === "function" ? shared.sideHashSig : (s) => s;
      const listSig = hasList ? hashSig(listItems.map((it) => it.key + ":" + it.sig).join("\0")) : "";
      const summaryHTML = sessionGroupTitle(titleGroup, count);
      const summarySig = (g.title || "") + "\0" + summaryHTML;
      const shownArchive = folded ? "" : archiveAction;
      const projectDescs = !folded && pinnedProjects.length ? pinnedProjects.map(projectGroupDesc) : null;
      const projectsSig = projectDescs ? projectDescs.map((p) => p.fold + ":" + p.sig).join("\0") : "";
      const cls = `group${pinnedProjects.length ? " has-projects" : ""}`;
      const fullHTML = () => {
        const list = hasList ? `<ul class="${listClass}">${listItems.map((it) => it.html).join("")}</ul>` : "";
        return `<details class="${cls}" data-fold="${(0, shared.esc)(fk)}" data-dflt="${dflt ? 1 : 0}" ${folded ? "" : "open"}>
        <summary${g.title ? ` title="${(0, shared.esc)(g.title)}"` : ""}>${summaryHTML}</summary>${shownArchive}
        ${list}
        ${projectDescs ? projectDescs.map((p) => p.html()).join("") : ""}
      </details>`;
      };
      return {
        kind: "group",
        fold: fk,
        open: !folded,
        dflt: dflt ? "1" : "0",
        cls,
        offline: "",
        summaryTitle: g.title || "",
        summaryHTML,
        summarySig,
        archiveActionHTML: shownArchive,
        listClass,
        listItems,
        listSig,
        derived: null,
        projects: projectDescs,
        sig: fk + "|" + (folded ? 0 : 1) + "|" + (dflt ? 1 : 0) + "|" + cls + "|" + summarySig + "|" + shownArchive + "|" + (listClass || "") + "|" + listSig + "|" + projectsSig,
        html: fullHTML,
      };
    };
    // 进行中 is always there when nothing runs, to say how to start one.
    const groups = sideGroups(regularRows).filter((g) => g.rows.length || g.projects?.length || (g.key === "going" && !sideKind
      && !regularRows.some((r) => ["done", "going", "idle"].includes(sideView === "status" ? (0, shared.statusBucket)(r) : r.bucket))));
    // The Feishu task folder sits directly below 置顶 in both views; with an
    // empty 置顶 it keeps the same relative slot below 需要你.
    (0, shared.placeLarkGroup)(groups, larkGroup);
    if (sideView === "status" && sideKind !== "term" && typeof shared.lifecycle !== "undefined") {
      const hotKeys = new Set(all.filter((r) => r.live).map((r) => r.key));
      for (const [key, label] of STATUS_GROUPS) {
        const page = shared.lifecycle[key];
        if (!page) continue;
        const isOpen = sideFold["status:" + key] === false;
        // Native rows can exist before this browser has opened the archive.
        const discoverable = key === "archived" && page.kind !== sideKind && ["", "codex", "agy"].includes(sideKind);
        const cold = (page.kind === sideKind ? page.rows : []).map(lifecycleRow)
          .filter((r) => !hotKeys.has(r.key));
        const count = (shared.lifecycleCounts.kind === sideKind ? shared.lifecycleCounts.counts[key] : 0) || cold.length;
        if (!count && !isOpen && !discoverable) continue;
        for (const row of cold) sideByRow.set(row.id, row);
        const terminal = groups.findIndex((g) => g.key === "term");
        groups.splice(terminal < 0 ? groups.length : terminal, 0, { key, label: groupLabel(key, label), rows: cold, count, total: shared.lifecycleCounts.counts.archived_total });
      }
    }
    const labeled = labelLeaderSessions(groups, regularRows, sideView);
    projectNames = sideView === "all" && !sideKind && !query ? namesFromGroups(labeled) : null;
    if (typeof shared.refreshScopeProjects === "function") shared.refreshScopeProjects();
    const groupDescs = labeled.map(groupDesc);
    const emptyText = query
      ? tSide("side.searchEmpty", `未找到匹配「${query}」的项目或会话。`, { q: query })
      : sideKind === "term" ? (globalThis.DuomuI18n?.t("side.emptyTerm") ?? "没有开着的终端。")
      : sideKind ? (globalThis.DuomuI18n?.t("side.emptyKind") ?? "没有这个 agent 的会话。")
      : on !== null ? (globalThis.DuomuI18n?.t("side.emptyMachine") ?? "这台电脑上没有会话。")
      : (globalThis.DuomuI18n?.t("side.emptyAll") ?? "没有会话。点右上角 + 新建，或让 Duomu 派一个。");
    const emptyFallback = query
      ? `<button type="button" class="btn small side-empty-fulltext" data-side-fulltext="${(0, shared.esc)(query)}">${(0, shared.esc)(tSide("tsearch.sideSearchFallback", `在所有会话正文中搜索「${query}」`, { q: query }))}</button>`
      : "";
    const emptyHTML = `<p class="empty-hint">${(0, shared.esc)(emptyText)}</p>${emptyFallback}`;
    const descriptors = groupDescs.length ? groupDescs : [{ kind: "empty", sig: emptyHTML, html: () => emptyHTML }];
    const box = (0, shared.$)("#side-groups"), views = (0, shared.$)("#side-view"), bar = (0, shared.$)("#side-only");
    const searchInput = (0, shared.$)("#side-search-input"), searchClear = (0, shared.$)("#side-search-clear");
    // While an IME composition owns the field, a background render must not
    // overwrite its in-progress text or commit a partial query.
    if (searchInput && !(0, shared.isSideComposing)() && searchInput.value !== shared.sideQuery) {
      searchInput.value = shared.sideQuery;
    }
    if (searchClear) searchClear.hidden = !shared.sideQuery;
    const unreadRows = visibleRows.filter((r) => (0, shared.isRowUnread)(r) && !r.offlineCache);
    const batchBtn = (0, shared.$)("#side-batch-read"), batchDot = (0, shared.$)("#side-batch-unread-dot");
    if (batchBtn) {
      const n = unreadRows.length;
      const label = n
        ? tSide("side.markAllReadCount", `全部标为已读（${n} 未读）`, { n })
        : tSide("side.noUnread", "当前无未读会话");
      const tip = (0, shared.$)("#side-batch-read-tip > strong");
      if (tip) tip.textContent = label;
      batchBtn.setAttribute("aria-label", label);
    }
    if (batchDot) batchDot.hidden = !unreadRows.length;
    const side = box.closest?.(".side") || (0, shared.$)("#session-sidebar");
    if (side?.dataset) {
      if (sideView === "status") side.dataset.sideView = "status";
      else delete side.dataset.sideView;
    }
    if (typeof shared.patchSessionGroups === "function" && box.ownerDocument) {
      (0, shared.patchSessionGroups)(box, descriptors);
    } else {
      const html = descriptors.map((d) => d.html()).join("");
      if (box._html !== html) {
        box._html = html;
        if (typeof shared.replaceSessionGroups === "function") (0, shared.replaceSessionGroups)(box, html);
        else box.innerHTML = html;
      }
    }
    if (views._html !== viewHTML) {
      const restore = globalThis.duomuViewState?.captureViewState(views, { focusAttrs: ["data-view"] });
      views.innerHTML = views._html = viewHTML;
      restore?.();
    }
    if (bar._html !== chipsHTML) {
      const restore = globalThis.duomuViewState?.captureViewState(bar, { focusAttrs: ["data-kind"] });
      bar.innerHTML = bar._html = chipsHTML;
      restore?.();
    }
    bar.hidden = !chipsHTML;
    (0, shared.syncSideSelect)();
    shared.sharePicker.refresh();
    syncSidebarFoldScroller(box);
  }
  function syncSidebarFoldScroller(box = (0, shared.$)("#side-groups")) {
    if (!box) return;
    const foldScroller = globalThis.duomuListFold?.findScroller(box) || null;
    if (box._foldScroller && box._foldScroller !== foldScroller) {
      globalThis.duomuListFold?.detach?.(box._foldScroller);
    }
    box._foldScroller = foldScroller;
    if (foldScroller) globalThis.duomuListFold.attach(foldScroller);
  }
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    const sideNarrowMQ = window.matchMedia("(max-width: 760px)");
    sideNarrowMQ.addEventListener?.("change", () => syncSidebarFoldScroller());
  }
  // Look up the open session again in a moment (a few times at most).
});
