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
  const NON_MUTABLE_KINDS = new Set(["extension", "router_launch_fail", "router_problem", "delivery_fail", "kb_generation"]);

  function normalizeSeverity(value) {
    const raw = String(value || "").toLowerCase();
    if (raw === "fatal" || raw === "critical") return "fatal";
    if (raw === "error" || raw === "danger") return "error";
    if (raw === "warn" || raw === "warning") return "warn";
    return "info";
  }

  function isErrorOrAbove(value) {
    return SEV_RANK[normalizeSeverity(value)] <= SEV_RANK.error;
  }

  function resourceSeverity(alert) {
    if (!alert) return "info";
    const sev = normalizeSeverity(alert.severity);
    if (sev === "fatal" || alert.kind === "resource_critical") return "fatal";
    return sev;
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

  function readSnoozed(storage, key = STORAGE_KEY) {
    try {
      const store = resolveStorage(storage);
      const raw = store?.getItem?.(key);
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

  function writeSnoozed(map, storage, key = STORAGE_KEY) {
    try {
      const store = resolveStorage(storage);
      const entries = Object.entries(map || {});
      if (!entries.length) {
        store?.removeItem?.(key);
        return;
      }
      const trimmed = entries.length > MAX_SNOOZE_RECORDS
        ? entries.sort((a, b) => (b[1].snoozedAt || 0) - (a[1].snoozedAt || 0)).slice(0, MAX_SNOOZE_RECORDS)
        : entries;
      store?.setItem?.(key, JSON.stringify(Object.fromEntries(trimmed)));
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
      alert.kind === "cache_low" ? "" : (alert.summary || ""),
      alert.since || "",
    ]);
  }

  function normalizeBaseSignature(sig) {
    if (!sig) return "";
    try {
      const parsed = JSON.parse(sig);
      if (Array.isArray(parsed) && parsed[0] === "r" && parsed[2] === "cache_low" && parsed.length >= 7) {
        return JSON.stringify(["r", parsed[1], parsed[2], parsed[3], parsed[4], "", parsed[6]]);
      }
    } catch {
      /* non-JSON or custom signature */
    }
    return sig;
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
      alert.since || "",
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
    startupCancelled = false,
    startupCancelledView = null,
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
        canDismiss: true,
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
      const extension = alert.kind === "extension" && alert.extension_id;
      const i18n = globalThis.DuomuI18n;
      const mutedUntil = alert.muted_until ? Date.parse(alert.muted_until) : 0;
      items.push({
        id,
        source: "resource",
        sev,
        rank: SEV_RANK[sev],
        icon: SEV_ICON[sev],
        order: order++,
        title: extension ? (i18n?.extensionSummary?.(alert.summary, extension) ?? alert.summary) : localize(alert.summary || ""),
        reason: !extension && alert.reason ? localize(alert.reason) : "",
        titleAttr: extension ? (i18n?.extensionReason?.(alert.reason) ?? alert.reason) : "",
        href: extension ? "#/auto/hooks/ext/" + encodeURIComponent(extension) : "",
        muted: Number.isFinite(mutedUntil) && mutedUntil > nowMs,
        mutedUntil: alert.muted_until || "",
        canMute: Boolean((alert.machine_id || alert.kind) && !NON_MUTABLE_KINDS.has(alert.kind)),
        canDismiss: true,
        dismissId: alert.dismiss_id || "",
        kind: alert.kind || "",
        machineId: alert.machine_id || "hub",
        since: alert.since || "",
        entryId: alert.entry_id || "",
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
        shortTitle: failoverView.shortText,
        title: failoverView.text || "",
        reason: hintText,
        titleAttr: failoverView.hint && failoverView.at ? failoverView.hint : "",
        muted: false,
        mutedUntil: "",
        canMute: false,
        canDismiss: true,
        dismissOnServer: Boolean(failoverView.dismissible),
        dismissId: "",
        kind: "router_failover",
        machineId: "",
        actions: Array.isArray(failoverView.actions) ? failoverView.actions.filter(Boolean) : [],
        signature: failoverSignature(failover, sev),
        baseSignature: failoverBaseSignature(failover, sev),
        raw: failover,
      });
    }

    if (startupCancelled && startupCancelledView) {
      const sev = normalizeSeverity(startupCancelledView.sev || "info");
      const icon = Object.prototype.hasOwnProperty.call(startupCancelledView, "icon")
        ? startupCancelledView.icon
        : SEV_ICON[sev];
      const sig = JSON.stringify(["sc", sev, startupCancelledView.title || ""]);
      items.push({
        id: "router:startup_cancelled",
        source: "startup_cancelled",
        sev,
        rank: SEV_RANK[sev],
        icon,
        order: order++,
        title: startupCancelledView.title || "",
        reason: startupCancelledView.reason || "",
        titleAttr: "",
        muted: false,
        mutedUntil: "",
        canMute: false,
        canSnooze: false,
        canDismiss: true,
        dismissId: "",
        kind: "router_startup_cancelled",
        machineId: "",
        actions: Array.isArray(startupCancelledView.actions) ? startupCancelledView.actions.filter(Boolean) : [],
        signature: sig,
        baseSignature: sig,
        raw: startupCancelledView,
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
        : (rec.baseSignature
          ? normalizeBaseSignature(rec.baseSignature) !== itemBaseSig
          : (item.kind === "cache_low"
            ? normalizeBaseSignature(rec.signature) !== itemBaseSig
            : rec.signature !== item.signature));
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

  function formatRemaining(rec, tx, nowMs = Date.now()) {
    if (!rec) return "";
    if (rec.mode === "change" || rec.until === null) return tx("alert.untilChange", "直到状态变化");
    if (rec.mode === "today") return tx("alert.untilToday", "今天内");
    const mins = Math.max(1, Math.ceil((rec.until - nowMs) / 60000));
    if (mins >= 60) return tx("alert.remainingHr", "剩余 {n} 小时", { n: Math.ceil(mins / 60) });
    return tx("alert.remainingMin", "剩余 {n} 分钟", { n: mins });
  }

  // Reconcile snooze persistence per domain: only explicit authoritative live
  // fields prune recovered records; truncated/empty/disconnect frames never do.
  // Tabs share the records but not their frames, so a tab only prunes what it
  // has itself seen active: one that lags would wipe a snooze just made elsewhere.
  function reconcileLiveState({
    items = [],
    snoozedMap = {},
    seenActiveIds = new Set(),
    isLiveSnapshot = false,
    isLiveAlerts = isLiveSnapshot,
    hasLiveRouter = false,
    isLiveFallback = hasLiveRouter,
    hasFailover = false,
    sseDown = false,
    nowMs = Date.now(),
  } = {}) {
    const activeIds = new Set(items.map((item) => item.id));
    let nextMap = { ...snoozedMap };
    let mapMutated = false;

    if (isLiveAlerts && !sseDown) {
      for (const id of [...seenActiveIds]) {
        if (id === "router:failover" || id === "router:startup_cancelled" || id === "sse:disconnected" || activeIds.has(id)) continue;
        seenActiveIds.delete(id);
        if (Object.prototype.hasOwnProperty.call(nextMap, id)) {
          nextMap = unsnoozeItem(nextMap, id);
          mapMutated = true;
        }
      }
      for (const id of activeIds) {
        if (id !== "router:failover" && id !== "router:startup_cancelled" && id !== "sse:disconnected") seenActiveIds.add(id);
      }
    }
    if (isLiveFallback && !sseDown) {
      for (const [id, active] of [["router:failover", hasFailover], ["router:startup_cancelled", activeIds.has("router:startup_cancelled")]]) {
        if (active) seenActiveIds.add(id);
        else if (seenActiveIds.delete(id) && Object.prototype.hasOwnProperty.call(nextMap, id)) {
          nextMap = unsnoozeItem(nextMap, id);
          mapMutated = true;
        }
      }
    }
    if (!sseDown && seenActiveIds.delete("sse:disconnected") && Object.prototype.hasOwnProperty.call(nextMap, "sse:disconnected")) {
      nextMap = unsnoozeItem(nextMap, "sse:disconnected");
      mapMutated = true;
    } else if (sseDown && activeIds.has("sse:disconnected")) {
      seenActiveIds.add("sse:disconnected");
    }

    const reconciled = reconcileSnoozed(items, nextMap, nowMs, { pruneMissing: false });
    return { ...reconciled, changed: reconciled.changed || mapMutated };
  }

  function resourceActionsHTML(item, { esc, tx, narrow }) {
    if (item.href) return "";
    const actions = [];
    if (item.kind === "small_model_fail") {
      actions.push(`<a class="btn small ghost ta-biz" href="#/auto/hooks/ext/small-model">${esc(narrow ? tx("alert.modelShort", "换模型") : tx("alert.switchModel", "去换模型"))}</a>`);
    }
    if (item.entryId || NON_MUTABLE_KINDS.has(item.kind)) {
      const href = item.entryId ? duomuMainRoute.entry(item.entryId) : duomuMainRoute.home;
      actions.push(`<a class="btn small ghost ta-biz" href="${esc(href)}">${esc(tx("wb.view", "查看"))}</a>`);
      return actions.join("");
    }
    const logClass = item.sev === "fatal" ? "btn small primary danger" : "btn small ghost ta-biz";
    actions.push(`<a class="${logClass}" href="#/auto/events/logs?cat=alert">${esc(narrow && item.kind === "small_model_fail" ? tx("alert.logsShort", "日志") : tx("alert.viewLogs", "查看日志"))}</a>`);
    return actions.join("");
  }

  function inlineSnoozeHTML(item, { esc, ico, tx }) {
    const id = esc(item.id);
    const groupLabel = esc(tx("alert.snoozeDisplay", "暂隐显示"));
    const cancelLabel = esc(tx("common.cancel", "取消"));
    const pills = [
      ["15m", tx("alert.snoozeShort15m", "15m"), tx("alert.snooze15m", "15 分钟")],
      ["1h", tx("alert.snoozeShort1h", "1h"), tx("alert.snooze1h", "1 小时")],
      ["today", tx("alert.snoozeShortToday", "今日"), tx("alert.snoozeToday", "今天内")],
      ["change", tx("alert.snoozeShortChange", "变化"), tx("alert.snoozeUntilChange", "直到状态变化")],
    ].map(([dur, shortText, fullText]) =>
      `<button type="button" class="ta-dur-btn" data-ta-pick="${dur}" data-item-id="${id}" title="${esc(fullText)}">${esc(shortText)}</button>`
    ).join("");
    return `<div class="ta-inline-snooze" role="group" aria-label="${groupLabel}">
      <span class="ta-inline-snooze-lbl">${esc(tx("alert.snooze", "暂隐"))}</span>
      ${pills}
      <button type="button" class="ta-dur-btn cancel" data-ta-snooze-cancel aria-label="${cancelLabel}" title="${cancelLabel}">${ico("x")}</button>
    </div>`;
  }

  function rowActionsHTML(item, ctx) {
    if (ctx.inlineSnoozeId === item.id) return inlineSnoozeHTML(item, ctx);
    const { esc, ico, tx } = ctx;
    const bizActions = item.source === "failover" || item.source === "sse" || item.source === "startup_cancelled"
      ? (item.actions || []).join("")
      : resourceActionsHTML(item, ctx);
    const muteTitle = item.muted
      ? tx("alert.mutedPush2h", "推送已静音 2h")
      : tx("alert.mutePush2h", "仅静音推送 2h");
    const muteAria = item.muted
      ? tx("alert.mutedPushAria", "推送已静音 2h：{summary}", { summary: item.title })
      : tx("alert.mutePushAria", "仅静音推送 2h：{summary}", { summary: item.title });
    const muteBtn = item.canMute
      ? `<button type="button" class="icon-btn ta-icon-act${item.muted ? " is-muted" : ""}" data-resource-mute="${esc(item.id)}"${item.muted ? " disabled" : ""} aria-label="${esc(muteAria)}" title="${esc(muteTitle)}">${ico(item.muted ? "bell-off" : "bell")}</button>`
      : "";
    const snoozeAria = esc(tx("alert.snoozeAria", "暂隐显示：{summary}", { summary: item.title }));
    const snoozeBtn = item.canSnooze === false
      ? ""
      : `<button type="button" class="btn small ghost ta-snooze-btn" data-ta-snooze-open="${esc(item.id)}" aria-expanded="false" aria-label="${snoozeAria}">${ico("clock")}<span class="narrow-hide">${esc(tx("alert.snooze", "暂隐"))}</span></button>`;
    const dismissTitle = item.source === "failover"
      ? tx("alert.dismissNotice", "关闭提示")
      : tx("alert.dismiss", "关闭告警");
    const dismissAria = item.source === "failover"
      ? tx("alert.dismissNoticeLabel", "关闭提示：{summary}", { summary: item.title })
      : tx("alert.dismissLabel", "关闭告警：{summary}", { summary: item.title });
    const dismissBtn = item.canDismiss
      ? `<button type="button" class="icon-btn ta-icon-act" data-resource-dismiss="${esc(item.dismissId || item.id)}" data-ta-dismiss="${esc(item.id)}" aria-label="${esc(dismissAria)}" title="${esc(dismissTitle)}">${ico("x")}</button>`
      : "";
    return `${bizActions}${muteBtn}${snoozeBtn}${dismissBtn}`;
  }

  function renderRowHTML(item, ctx) {
    const { esc, ico, tx } = ctx;
    const mutedBadge = item.muted
      ? `<span class="ta-muted-badge">${ico("bell-off")}<span>${esc(tx("alert.mutedTag", "已静音"))}</span></span>`
      : "";
    const titleHTML = item.href
      ? `<a class="ta-title" href="${esc(item.href)}">${esc(tx("alert.extensionTitle", "{summary}，点击查看设置", { summary: item.title }))}</a>`
      : `<strong class="ta-title">${esc(ctx.narrow && item.shortTitle || item.title)}</strong>`;
    const reasonHTML = item.reason ? `<span class="ta-reason">${esc(item.reason)}</span>` : "";
    const titleAttr = item.titleAttr ? ` title="${esc(item.titleAttr)}"` : "";
    const mainTag = ctx.narrow && !item.href ? "button" : "div";
    const iconHTML = item.icon ? ico(item.icon, "ta-ico") : "";
    return `<div class="ta-row" data-sev="${esc(item.sev)}" data-alert-id="${esc(item.id)}" data-alert-source="${esc(item.source)}">
      <${mainTag} ${mainTag === "button" ? 'type="button" class="ta-main touch-hit"' : 'class="ta-main"'}${titleAttr}>
        ${iconHTML}
        <span class="ta-text">${titleHTML}${reasonHTML}${mutedBadge}</span>
      </${mainTag}>
      <div class="ta-acts">${rowActionsHTML(item, ctx)}</div>
    </div>`;
  }

  window.duomuTopAlerts = {
    STORAGE_KEY,
    SEV_RANK,
    SEV_ICON,
    SNOOZE_MODES,
    normalizeSeverity,
    isErrorOrAbove,
    resourceSeverity,
    failoverSeverity,
    computeSnoozeUntil,
    readSnoozed,
    writeSnoozed,
    resourceSignature,
    failoverSignature,
    buildItems,
    reconcileSnoozed,
    reconcileLiveState,
    formatRemaining,
    inlineSnoozeHTML,
    rowActionsHTML,
    renderRowHTML,
    snoozeItem,
    unsnoozeItem,
    unsnoozeItems,
  };
})();
