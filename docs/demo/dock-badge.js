/* PWA Dock badge model & Web App Badging API controller.
   Supports exactly 3 modes: "off", "pending", and "pending_alerts"
   (pending confirmations + alerts at error severity and above).
   Loaded after top-alert-model.js and before app-dock-badge.js. */
(() => {
  "use strict";

  const MODES = Object.freeze(["off", "pending", "pending_alerts"]);
  const DEFAULT_MODE = "pending";
  const PREF_KEY = "dockBadge";

  function normalizeMode(value) {
    return MODES.includes(value) ? value : DEFAULT_MODE;
  }

  function isSupported(nav = globalThis.navigator) {
    return Boolean(nav && typeof nav.setAppBadge === "function");
  }

  function isErrorOrAboveSeverity(sev) {
    const topAlerts = globalThis.duomuTopAlerts;
    if (typeof topAlerts?.isErrorOrAbove === "function") return topAlerts.isErrorOrAbove(sev);
    const raw = String(sev || "").toLowerCase();
    return raw === "fatal" || raw === "critical" || raw === "error" || raw === "danger";
  }

  function itemSeverity(item) {
    if (!item || typeof item !== "object") return "info";
    if (typeof item.sev === "string" && item.sev) return item.sev;
    const topAlerts = globalThis.duomuTopAlerts;
    if (typeof topAlerts?.resourceSeverity === "function") return topAlerts.resourceSeverity(item);
    if (item.kind === "resource_critical") return "fatal";
    return item.severity || "info";
  }

  function countErrorAlerts(items) {
    if (!Array.isArray(items) || !items.length) return 0;
    let count = 0;
    for (const item of items) {
      if (!item || item.dismissed) continue;
      if (isErrorOrAboveSeverity(itemSeverity(item))) count++;
    }
    return count;
  }

  function toNonNegInt(value) {
    const n = Number(value);
    if (!Number.isFinite(n) || n <= 0) return 0;
    return Math.floor(n);
  }

  function computeCount({ mode = DEFAULT_MODE, pendingCount = 0, errorAlertCount = 0 } = {}) {
    const resolvedMode = normalizeMode(mode);
    if (resolvedMode === "off") return 0;
    const pending = toNonNegInt(pendingCount);
    if (resolvedMode === "pending") return pending;
    return pending + toNonNegInt(errorAlertCount);
  }

  function safeInvoke(fn, thisArg, args) {
    try {
      const res = fn.apply(thisArg, args);
      if (res && typeof res.catch === "function") res.catch(() => {});
      return true;
    } catch {
      return false;
    }
  }

  function createController({ navigator: nav } = {}) {
    let lastApplied = null;

    function resolveNav() {
      return nav !== undefined ? nav : globalThis.navigator;
    }

    function apply(count, { force = false } = {}) {
      const n = toNonNegInt(count);
      const target = resolveNav();
      if (!target) return { supported: false, applied: false, count: n };

      if (n > 0) {
        if (typeof target.setAppBadge !== "function") {
          return { supported: false, applied: false, count: n };
        }
        if (!force && lastApplied === n) {
          return { supported: true, applied: false, count: n };
        }
        lastApplied = n;
        safeInvoke(target.setAppBadge, target, [n]);
        return { supported: true, applied: true, count: n };
      }

      const canClear = typeof target.clearAppBadge === "function";
      const canSet = typeof target.setAppBadge === "function";
      if (!canClear && !canSet) {
        return { supported: false, applied: false, count: 0 };
      }
      if (!force && lastApplied === 0) {
        return { supported: true, applied: false, count: 0 };
      }
      lastApplied = 0;
      if (canClear) safeInvoke(target.clearAppBadge, target, []);
      else safeInvoke(target.setAppBadge, target, [0]);
      return { supported: true, applied: true, count: 0 };
    }

    function clear({ force = true } = {}) {
      return apply(0, { force });
    }

    function reset() {
      lastApplied = null;
    }

    return { apply, clear, reset };
  }

  window.duomuDockBadge = {
    MODES,
    DEFAULT_MODE,
    PREF_KEY,
    normalizeMode,
    isSupported,
    isErrorOrAboveSeverity,
    countErrorAlerts,
    computeCount,
    createController,
  };
})();
