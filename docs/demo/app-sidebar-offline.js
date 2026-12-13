collieApp.register(function* (shared) {
  "use strict";
  yield {
    get withOfflineCache() { return withOfflineCache; },
    get machineOnline() { return machineOnline; },
    get clearOfflineCache() { return clearOfflineCache; },
  };

  // A computer that drops off keeps its projects and sessions where they were:
  // the sidebar shows the last rows it saw from that computer, read-only, until
  // it answers again. The last rows are kept in this browser, so a reload while
  // the computer is down still shows them.
  const t = (key, zh, vars) => globalThis.CollieI18n?.t(key, vars, zh) ?? zh;
  const STORE_KEY = "sideOfflineCache";
  const MAX_ROWS = 200;
  const MAX_AGE_MS = 30 * 24 * 3600 * 1000;
  // Only what drawing a read-only row needs: where it groups, how it sorts and
  // what it says. Glyphs are rebuilt from the kind; nothing navigable is kept.
  const ROW_FIELDS = ["id", "src", "machine", "kind", "surface", "bucket", "rank", "human", "term", "name",
    "cwd", "projectDir", "projectPath", "pinned", "status", "session", "key"];
  const LOOK_FIELDS = ["name", "sub", "dot", "owned", "ended", "scheduled", "git"];
  const pick = (from, fields) => Object.fromEntries(fields.filter((k) => from[k] !== undefined).map((k) => [k, from[k]]));
  const slim = (r) => ({ ...pick(r, ROW_FIELDS), t: +r.t || 0, presentation: pick(r.presentation || {}, LOOK_FIELDS) });
  const revive = (r) => ({ ...r, presentation: { ...r.presentation,
    glyph: (0, shared.sessionGlyph)(r.term || r.bucket === "term" ? "shell" : r.kind, r.surface) } });
  const lastSeen = new Map();
  const saved = new Map();
  for (const [id, snap] of Object.entries(shared.store.get(STORE_KEY, {}) || {})) {
    if (!Array.isArray(snap?.rows) || Date.now() - (snap.at || 0) > MAX_AGE_MS) continue;
    lastSeen.set(id, snap.rows.map(revive));
    saved.set(id, JSON.stringify(snap.rows));
  }
  // Signing out or losing the session forgets the saved rows with the startup snapshot.
  function clearOfflineCache() {
    shared.store.del(STORE_KEY);
    lastSeen.clear();
    saved.clear();
  }
  // Writes only when a computer's rows changed, and forgets computers no
  // longer paired.
  function persist(machines) {
    let changed = false;
    for (const id of [...saved.keys()]) {
      if (machines.length && !machines.some((m) => m.id === id)) { saved.delete(id); lastSeen.delete(id); changed = true; }
    }
    for (const m of machines) {
      if (!machineOnline(m.id)) continue;
      const rows = (lastSeen.get(m.id) || []).slice(0, MAX_ROWS).map(slim);
      const text = JSON.stringify(rows);
      if (saved.get(m.id) !== text) { saved.set(m.id, text); changed = true; }
    }
    if (!changed) return;
    const old = shared.store.get(STORE_KEY, {}) || {};
    const snaps = {};
    for (const [id, text] of saved) {
      snaps[id] = machineOnline(id) || !old[id] ? { at: Date.now(), rows: JSON.parse(text) } : old[id];
    }
    shared.store.set(STORE_KEY, snaps);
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
    const machines = shared.state.machines || [];
    for (const m of machines) {
      if (machineOnline(m.id)) lastSeen.set(m.id, byMachine.get(m.id) || []);
    }
    persist(machines);
    const out = rows.filter((r) => machineOnline(r.machine));
    // An offline computer shows what this page last saw from it, plus whatever
    // the hub still lists for it (history, desktop sessions), even when the
    // page opened after it went down.
    for (const id of new Set([...lastSeen.keys(), ...byMachine.keys()])) {
      if (machineOnline(id)) continue;
      const shown = new Map((lastSeen.get(id) || []).map((r) => [r.id, r]));
      for (const r of byMachine.get(id) || []) shown.set(r.id, r);
      for (const r of shown.values()) out.push(asCached(r, render));
    }
    return out;
  }
  function asCached(row, render) {
    if (row.offlineCache) return row;
    // The attribute carries the computer's name for the read-only notice.
    const attr = ` data-offline-cache="${(0, shared.esc)((0, shared.machineName)(row.machine))}"`;
    const attrs = (row.attrs || ` data-row="${(0, shared.esc)(row.id)}"`) + attr;
    const cached = { ...row, attrs, active: false, offlineCache: true };
    // Rows drawn without a presentation (Lark tasks) keep their HTML; the
    // attribute goes onto it so the read-only notice still finds the computer.
    cached.html = row.presentation ? render(cached) : (row.html || "").replace(" data-row=", attr + " data-row=");
    return cached;
  }

  // Cached rows and an offline project's own buttons are look-only: acting on
  // them explains why instead of sending a request nobody can answer.
  const OFFLINE_ROW = "[data-offline-cache]";
  function offlineTarget(target) {
    const li = target.closest?.("#side-groups li");
    if (li?.querySelector(`:scope > ${OFFLINE_ROW}, :scope > .leader-parent-line > ${OFFLINE_ROW}`) || target.closest?.(OFFLINE_ROW)) return li || target.closest(OFFLINE_ROW);
    const act = target.closest?.("#side-groups .proj-act-btn");
    return act?.closest(".group.proj")?.querySelector(":scope > summary .proj-machine.offline") ? act : null;
  }
  function blockOffline(event) {
    const el = offlineTarget(event.target);
    if (!el) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    const name = (el.matches(OFFLINE_ROW) ? el : el.querySelector?.(OFFLINE_ROW))?.dataset.offlineCache
      || el.closest(".group.proj")?.querySelector(":scope > summary .proj-machine")?.textContent.trim()
      || t("side.thisMachine", "这台电脑");
    (0, shared.toast)(t("side.offlineReadOnly", `${name} 离线，这里是上次的缓存，上线后才能操作`, { name }));
  }
  for (const type of ["click", "contextmenu"]) document.addEventListener(type, blockOffline, true);
});
