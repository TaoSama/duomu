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
      if (!item || item.dismissed || item.kind === "extension") continue;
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

  function invokeBadge(fn, thisArg, args, onError) {
    try {
      const res = fn.apply(thisArg, args);
      if (res && typeof res.then === "function") {
        res.then(undefined, () => {
          onError();
        });
      }
      return true;
    } catch {
      onError();
      return false;
    }
  }

  function createController({ navigator: nav } = {}) {
    let lastApplied = null;
    let seq = 0;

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
        const callSeq = ++seq;
        lastApplied = n;
        const ok = invokeBadge(target.setAppBadge, target, [n], () => {
          if (seq === callSeq) lastApplied = null;
        });
        return { supported: true, applied: ok, count: n };
      }

      const canClear = typeof target.clearAppBadge === "function";
      const canSet = typeof target.setAppBadge === "function";
      if (!canClear && !canSet) {
        return { supported: false, applied: false, count: 0 };
      }
      if (!force && lastApplied === 0) {
        return { supported: true, applied: false, count: 0 };
      }
      const callSeq = ++seq;
      lastApplied = 0;
      const onError = () => {
        if (seq === callSeq) lastApplied = null;
      };
      const ok = canClear
        ? invokeBadge(target.clearAppBadge, target, [], onError)
        : invokeBadge(target.setAppBadge, target, [0], onError);
      return { supported: true, applied: ok, count: 0 };
    }

    function clear({ force = true } = {}) {
      return apply(0, { force });
    }

    function reset() {
      seq++;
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
