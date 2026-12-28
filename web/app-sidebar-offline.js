duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get withOfflineCache() { return withOfflineCache; },
    get machineOnline() { return machineOnline; },
    get machineColor() { return machineColor; },
    get clearOfflineCache() { return clearOfflineCache; },
    get markOffline() { return markOffline; },
    get offlineReadOnly() { return offlineReadOnly; },
    get unlinkRow() { return unlinkRow; },
  };

  // A computer that drops off keeps its projects and sessions where they were:
  // the sidebar shows the last rows it saw from that computer, read-only, until
  // it answers again. The last rows are kept in this browser, so a reload while
  // the computer is down still shows them.
  const t = (key, zh, vars) => globalThis.DuomuI18n?.t(key, vars, zh) ?? zh;
  const STORE_KEY = "sideOfflineCache";
  const MAX_ROWS = 200;
  const MAX_AGE_MS = 30 * 24 * 3600 * 1000;
  // An online computer's saved copy is rewritten at least this often, so the
  // age the expiry reads stays close to when it was last seen.
  const REFRESH_MS = 24 * 3600 * 1000;
  // Only what drawing and grouping a read-only row needs: where it groups, how
  // it sorts (the exact event times and tie-breakers the status view reads),
  // which status section it falls in and what it says. Glyphs are rebuilt from
  // the kind; nothing navigable is kept.
  const ROW_FIELDS = ["id", "src", "machine", "kind", "surface", "bucket", "rank", "human", "term", "name",
    "cwd", "workDir", "projectDir", "projectPath", "pinned", "fresh", "status", "rawStatus", "live", "ended", "quietAsk", "session", "key",
    "humanAt", "startedAt", "doneSince", "endedAt", "ws", "wsNum"];
  const LOOK_FIELDS = ["name", "sub", "subTime", "dot", "owned", "ended", "scheduled", "git"];
  const pick = (from, fields) => Object.fromEntries(fields.filter((k) => from[k] !== undefined).map((k) => [k, from[k]]));
  // A manual unread keeps only its flag and when it was set, not the whole mark.
  const slim = (r) => ({ ...pick(r, ROW_FIELDS), t: +r.t || 0,
    ...(r.mark?.unread ? { unread: true, ...(r.mark.unread_at ? { unreadAt: r.mark.unread_at } : {}) } : {}),
    presentation: pick(r.presentation || {}, LOOK_FIELDS) });
  const revive = ({ unread, unreadAt, ...r }) => ({ ...r,
    ...(unread ? { mark: { unread: true, ...(unreadAt ? { unread_at: unreadAt } : {}) } } : {}), presentation: { ...r.presentation,
    glyph: (0, shared.sessionGlyph)(r.term || r.bucket === "term" ? "shell" : r.kind, r.surface) } });
  // Per computer: when its rows were last saved, the rows this page shows
  // while it is down, and their saved text to spot changes.
  const seen = new Map();
  for (const [id, snap] of Object.entries(shared.store.get(STORE_KEY, {}) || {})) {
    if (!Array.isArray(snap?.rows)) continue;
    const rows = snap.rows.slice(0, MAX_ROWS);
    seen.set(id, { at: +snap.at || 0, rows: rows.map(revive), slimRows: rows, text: JSON.stringify(rows) });
  }
  // Signing out or losing the session forgets the saved rows with the startup snapshot.
  function clearOfflineCache() {
    shared.store.del(STORE_KEY);
    seen.clear();
  }
  // Takes in what each online computer shows now, drops computers no longer
  // paired or down for too long, and writes only when something changed.
  function track(machines, byMachine) {
    const now = Date.now();
    let changed = false;
    for (const [id, snap] of seen) {
      const unpaired = machines.length && !machines.some((m) => m.id === id);
      if (unpaired || (!machineOnline(id) && now - snap.at > MAX_AGE_MS)) { seen.delete(id); changed = true; }
    }
    for (const m of machines) {
      if (!machineOnline(m.id)) continue;
      const rows = (byMachine.get(m.id) || []).slice(0, MAX_ROWS);
      const slimRows = rows.map(slim);
      const text = JSON.stringify(slimRows);
      const old = seen.get(m.id);
      if (old?.text === text && now - old.at < REFRESH_MS) { old.rows = rows; continue; }
      seen.set(m.id, { at: now, rows, slimRows, text });
      changed = true;
    }
    if (!changed) return;
    shared.store.set(STORE_KEY, Object.fromEntries([...seen].map(([id, snap]) => [id, { at: snap.at, rows: snap.slimRows }])));
  }

  // Each computer's own color, so two computers never read alike: the
  // category palette in computer-id order, distinct for up to its 12 colors.
  const MACHINE_COLORS = 12;
  function machineColor(id) {
    const ids = (shared.state.machines || []).map((m) => m.id).sort();
    const at = ids.indexOf(id || "");
    return at < 0 ? "" : `var(--topic-${(at % MACHINE_COLORS) + 1})`;
  }
  function machineOnline(id) {
    const m = (shared.state.machines || []).find((x) => x.id === (id || ""));
    return !m || (m.local ? shared.state.ok !== false : !!m.online);
  }

  // rows: this render's rows; render(row) rebuilds one row's HTML. Returns the
  // rows to show, with an offline computer's last known rows marked read-only.
  function withOfflineCache(rows, render) {
    const byMachine = new Map();
    for (const r of rows) {
      const id = r.machine || "";
      if (!byMachine.has(id)) byMachine.set(id, []);
      byMachine.get(id).push(r);
    }
    track(shared.state.machines || [], byMachine);
    const out = rows.filter((r) => machineOnline(r.machine));
    // An offline computer shows what this page last saw from it, plus whatever
    // the hub still lists for it (history, desktop sessions), even when the
    // page opened after it went down.
    for (const id of new Set([...seen.keys(), ...byMachine.keys()])) {
      if (machineOnline(id)) continue;
      const shown = new Map((seen.get(id)?.rows || []).map((r) => [r.id, r]));
      for (const r of byMachine.get(id) || []) shown.set(r.id, r);
      for (const r of [...shown.values()].slice(0, MAX_ROWS)) out.push(asCached(r, render));
    }
    return out;
  }
  // Rows built after the cache pass (Feishu tasks whose pane is gone) go
  // read-only the same way when their computer is down, keeping their own HTML.
  const markOffline = (rows) => rows.map((r) => (machineOnline(r.machine) ? r : asCached(r)));
  function asCached(row, render) {
    if (row.offlineCache) return row;
    // The attribute carries the computer's name for the read-only notice.
    const attr = ` data-offline-cache="${(0, shared.esc)((0, shared.machineName)(row.machine))}"`;
    const attrs = (row.attrs || ` data-row="${(0, shared.esc)(row.id)}"`) + attr;
    const cached = { ...row, attrs, active: false, offlineCache: true };
    // Rows that bring their own HTML keep it; the attribute goes onto it so the
    // read-only notice still finds the computer.
    cached.html = unlinkRow(row.presentation && render ? render(cached) : (row.html || "").replace(" data-row=", attr + " data-row="));
    return cached;
  }
  // Nothing to open while the computer is down: no link to follow, even in a
  // new tab. Rows drawn again later (leader trees, the status view) pass through here too.
  const unlinkRow = (html) => html.replace(/(<a class="(?:nav-)?item\b[^>]*?) href="[^"]*"/g, "$1");
  const offlineNotice = (name) => (0, shared.toast)(t("side.offlineReadOnly", `${name} 离线，这里是上次的缓存，上线后才能操作`, { name }));
  // For actions that do not start from a click on the row (a long press, a
  // menu opened before the computer dropped): true, with the same notice,
  // when the row is a cached copy or its computer is down now.
  function offlineReadOnly(row) {
    if (!row || (!row.offlineCache && machineOnline(row.machine))) return false;
    offlineNotice((0, shared.machineName)(row.machine));
    return true;
  }

  // Cached rows and an offline project's archive are look-only: acting on them
  // explains why instead of sending a request nobody can answer. Pinning a
  // project is this browser's own setting and works offline too.
  const OFFLINE_ROW = "[data-offline-cache]";
  function offlineTarget(target) {
    const li = target.closest?.("#side-groups li");
    if (li?.querySelector(`:scope > ${OFFLINE_ROW}, :scope > .leader-parent-line > ${OFFLINE_ROW}`) || target.closest?.(OFFLINE_ROW)) return li || target.closest(OFFLINE_ROW);
    const act = target.closest?.("#side-groups .proj-act-btn[data-proj-archive], #side-groups .proj-act-btn[data-proj-add]");
    return act?.closest(".group.proj[data-machine-offline]") ? act : null;
  }
  function blockOffline(event) {
    const el = offlineTarget(event.target);
    if (!el) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    const name = (el.matches(OFFLINE_ROW) ? el : el.querySelector?.(OFFLINE_ROW))?.dataset.offlineCache
      || el.closest(".group.proj")?.dataset.machineOffline
      || t("side.thisMachine", "这台电脑");
    offlineNotice(name);
  }
  for (const type of ["click", "contextmenu"]) document.addEventListener(type, blockOffline, true);
});
