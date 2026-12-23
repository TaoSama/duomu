/* Unified top status & alert bar model: 4-tier severity normalization
   (fatal > error > warn > info), deterministic sorting, and localStorage
   snooze persistence with expiry and status-escalation auto-restore.
   Loaded after router-recovery.js and before app-resource-alerts.js. */
(() => {
  "use strict";

  const STORAGE_KEY = "duomu.topAlerts.snoozed.v1";
  const SEV_RANK = Object.freeze({ fatal: 0, error: 1, warn: 2, info: 3 });
  const SEV_ICON = Object.freeze({
    fatal: "shield-alert",
    error: "circle-x",
    warn: "triangle-alert",
    info: "info",
  });
  const SNOOZE_MODES = Object.freeze(["15m", "1h", "today", "change"]);
  const MAX_SNOOZE_RECORDS = 64;

  function normalizeSeverity(value) {
    const raw = String(value || "").toLowerCase();
    if (raw === "fatal") return "fatal";
    if (raw === "error" || raw === "danger") return "error";
    if (raw === "warn" || raw === "warning") return "warn";
    return "info";
  }

  function resourceSeverity(alert) {
    if (!alert) return "info";
    if (alert.severity === "fatal" || alert.kind === "resource_critical") return "fatal";
    return normalizeSeverity(alert.severity);
  }

  function failoverSeverity(fallback) {
    return fallback?.phase === "exhausted" ? "fatal" : "info";
  }

  function computeSnoozeUntil(mode, nowMs = Date.now()) {
    if (mode === "15m") return nowMs + 15 * 60 * 1000;
    if (mode === "1h") return nowMs + 60 * 60 * 1000;
    if (mode === "today") {
      const end = new Date(nowMs);
      end.setHours(23, 59, 59, 999);
      return end.getTime();
    }
    return null;
  }

  function resolveStorage(storage) {
    if (storage !== undefined) return storage;
    try {
      return globalThis.localStorage;
    } catch {
      return null;
    }
  }

  function readSnoozed(storage) {
    try {
      const store = resolveStorage(storage);
      const raw = store?.getItem?.(STORAGE_KEY);
      if (!raw) return {};
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
      const out = {};
      for (const [id, rec] of Object.entries(parsed)) {
        if (!rec || typeof rec !== "object") continue;
        if (!SNOOZE_MODES.includes(rec.mode)) continue;
        const until = rec.until === null || rec.until === undefined ? null : Number(rec.until);
        if (until !== null && !Number.isFinite(until)) continue;
        const sevRank = Number(rec.sevRank);
        out[id] = {
          mode: rec.mode,
          until,
          sevRank: Number.isFinite(sevRank) ? sevRank : SEV_RANK.info,
          signature: String(rec.signature || ""),
          baseSignature: typeof rec.baseSignature === "string" ? rec.baseSignature : "",
          snoozedAt: Number(rec.snoozedAt) || 0,
        };
      }
      return out;
    } catch {
      return {};
    }
  }

  function writeSnoozed(map, storage) {
    try {
      const store = resolveStorage(storage);
      const entries = Object.entries(map || {});
      if (!entries.length) {
        store?.removeItem?.(STORAGE_KEY);
        return;
      }
      const trimmed = entries.length > MAX_SNOOZE_RECORDS
        ? entries.sort((a, b) => (b[1].snoozedAt || 0) - (a[1].snoozedAt || 0)).slice(0, MAX_SNOOZE_RECORDS)
        : entries;
      store?.setItem?.(STORAGE_KEY, JSON.stringify(Object.fromEntries(trimmed)));
    } catch {
      /* storage unavailable or quota exceeded */
    }
  }

  function resourceBaseSignature(alert, sev) {
    return JSON.stringify([
      "r",
      alert.id || alert.dismiss_id || "",
      alert.kind || "",
      alert.machine_id || "",
      sev,
      alert.summary || "",
    ]);
  }

  function resourceSignature(alert, sev) {
    const detail = alert.detail && typeof alert.detail === "object"
      ? JSON.stringify(alert.detail)
      : String(alert.detail || "");
    return JSON.stringify([
      "r",
      alert.id || alert.dismiss_id || "",
      alert.kind || "",
      alert.machine_id || "",
      sev,
      alert.summary || "",
      alert.reason || "",
      detail,
    ]);
  }

  function failoverBaseSignature(fallback, sev) {
    return JSON.stringify([
      "f",
      fallback?.phase || "",
      sev,
      fallback?.current_slot_id || "",
      fallback?.current_slot_number || 0,
      fallback?.switch_gen || 0,
      fallback?.ready_dismissed_at ? 1 : 0,
      fallback?.same_alias_attempts || 0,
      fallback?.same_alias_total_rotations || 0,
      fallback?.primary_probe_unsupported ? 1 : 0,
    ]);
  }

  function failoverSignature(fallback, sev) {
    return JSON.stringify([
      "f",
      fallback?.phase || "",
      sev,
      fallback?.current_slot_id || "",
      fallback?.current_slot_number || 0,
      fallback?.switch_gen || 0,
      fallback?.ready_dismissed_at ? 1 : 0,
      fallback?.same_alias_attempts || 0,
      fallback?.same_alias_total_rotations || 0,
      fallback?.primary_probe_unsupported ? 1 : 0,
      fallback?.reset_hint || "",
    ]);
  }

  function buildItems({
    resourceAlerts = [],
    failover = null,
    failoverView = null,
    sseDisconnected = false,
    sseView = null,
    localize = (s) => s,
    nowMs = Date.now(),
  } = {}) {
    const items = [];
    let order = 0;

    if (sseDisconnected) {
      const sev = normalizeSeverity(sseView?.sev || "error");
      const sseSig = JSON.stringify(["s", sev, sseView?.status || "disconnected"]);
      items.push({
        id: "sse:disconnected",
        source: "sse",
        sev,
        rank: SEV_RANK[sev],
        icon: SEV_ICON[sev],
        order: order++,
        title: sseView?.title || "",
        reason: sseView?.reason || "",
        titleAttr: "",
        muted: false,
        mutedUntil: "",
        canMute: false,
        canDismiss: false,
        dismissId: "",
        kind: "sse_disconnected",
        machineId: "",
        actions: Array.isArray(sseView?.actions) ? sseView.actions.filter(Boolean) : [],
        signature: sseSig,
        baseSignature: sseSig,
        raw: sseView || { status: "disconnected" },
      });
    }

    for (const alert of Array.isArray(resourceAlerts) ? resourceAlerts : []) {
      if (!alert || alert.dismissed) continue;
      const sev = resourceSeverity(alert);
      const id = alert.id || alert.dismiss_id || `resource:${alert.kind || "alert"}:${alert.machine_id || "hub"}:${order}`;
      const mutedUntil = alert.muted_until ? Date.parse(alert.muted_until) : 0;
      items.push({
        id,
        source: "resource",
        sev,
        rank: SEV_RANK[sev],
        icon: SEV_ICON[sev],
        order: order++,
        title: localize(alert.summary || ""),
        reason: alert.reason ? localize(alert.reason) : "",
        titleAttr: "",
        muted: Number.isFinite(mutedUntil) && mutedUntil > nowMs,
        mutedUntil: alert.muted_until || "",
        canMute: Boolean(alert.machine_id || alert.kind),
        canDismiss: Boolean(alert.dismiss_id),
        dismissId: alert.dismiss_id || "",
        kind: alert.kind || "",
        machineId: alert.machine_id || "hub",
        signature: resourceSignature(alert, sev),
        baseSignature: resourceBaseSignature(alert, sev),
        raw: alert,
      });
    }

    if (failover && failoverView) {
      const sev = failoverView.sev || failoverSeverity(failover);
      const hintText = failoverView.hint && !failoverView.at ? failoverView.hint : "";
      items.push({
        id: "router:failover",
        source: "failover",
        sev,
        rank: SEV_RANK[sev],
        icon: SEV_ICON[sev],
        order: order++,
        title: failoverView.text || "",
        reason: hintText,
        titleAttr: failoverView.hint && failoverView.at ? failoverView.hint : "",
        muted: false,
        mutedUntil: "",
        canMute: false,
        canDismiss: Boolean(failoverView.dismissible),
        dismissId: "",
        kind: "router_failover",
        machineId: "",
        actions: Array.isArray(failoverView.actions) ? failoverView.actions.filter(Boolean) : [],
        signature: failoverSignature(failover, sev),
        baseSignature: failoverBaseSignature(failover, sev),
        raw: failover,
      });
    }

    items.sort((a, b) => a.rank - b.rank || a.order - b.order);
    return items;
  }

  function reconcileSnoozed(items, snoozedMap = {}, nowMs = Date.now(), { pruneMissing = false } = {}) {
    const nextMap = { ...snoozedMap };
    const activeIds = new Set(items.map((item) => item.id));
    let changed = false;
    let nextExpiryMs = Infinity;
    const visible = [];
    const snoozed = [];

    for (const [id, rec] of Object.entries(nextMap)) {
      if (rec.until !== null && nowMs >= rec.until) {
        delete nextMap[id];
        changed = true;
      } else if (pruneMissing && !activeIds.has(id)) {
        delete nextMap[id];
        changed = true;
      }
    }

    for (const item of items) {
      const rec = nextMap[item.id];
      if (!rec) {
        visible.push(item);
        continue;
      }
      const escalated = item.rank < rec.sevRank;
      const itemBaseSig = item.baseSignature || item.signature;
      const statusChanged = rec.mode === "change"
        ? rec.signature !== item.signature
        : (rec.baseSignature ? rec.baseSignature !== itemBaseSig : rec.signature !== item.signature);
      if (escalated || statusChanged) {
        delete nextMap[item.id];
        changed = true;
        visible.push(item);
        continue;
      }
      snoozed.push({ ...item, snooze: rec });
      if (rec.until !== null && rec.until < nextExpiryMs) nextExpiryMs = rec.until;
    }

    return {
      visible,
      snoozed,
      nextMap,
      changed,
      nextExpiryMs: Number.isFinite(nextExpiryMs) ? nextExpiryMs : null,
    };
  }

  function snoozeItem(map, item, mode, nowMs = Date.now()) {
    if (!item || !SNOOZE_MODES.includes(mode)) return { ...map };
    return {
      ...map,
      [item.id]: {
        mode,
        until: computeSnoozeUntil(mode, nowMs),
        sevRank: item.rank,
        signature: item.signature,
        baseSignature: item.baseSignature || item.signature,
        snoozedAt: nowMs,
      },
    };
  }

  function unsnoozeItem(map, id) {
    if (!map || !Object.prototype.hasOwnProperty.call(map, id)) return { ...(map || {}) };
    const next = { ...map };
    delete next[id];
    return next;
  }

  function unsnoozeItems(map, ids) {
    const next = { ...(map || {}) };
    for (const id of ids || []) delete next[id];
    return next;
  }

  window.duomuTopAlerts = {
    STORAGE_KEY,
    SEV_RANK,
    SEV_ICON,
    SNOOZE_MODES,
    normalizeSeverity,
    resourceSeverity,
    failoverSeverity,
    computeSnoozeUntil,
    readSnoozed,
    writeSnoozed,
    resourceSignature,
    failoverSignature,
    buildItems,
    reconcileSnoozed,
    snoozeItem,
    unsnoozeItem,
    unsnoozeItems,
  };
})();
