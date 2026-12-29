duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get computePendingCount() { return computePendingCount; },
    get syncDockBadge() { return syncDockBadge; },
    get clearDockBadge() { return clearDockBadge; },
    get getDockBadgeSnapshot() { return getDockBadgeSnapshot; },
  };

  const api = () => globalThis.duomuDockBadge;
  const controller = api()?.createController?.() || null;

  function isSignedOut() {
    const loginEl = (0, shared.$)("#login");
    const appEl = (0, shared.$)("#app");
    if (loginEl && !loginEl.hidden) return true;
    if (appEl && appEl.hidden) return true;
    return false;
  }

  function computePendingCount() {
    const chatPending = typeof shared.activePending === "function" ? shared.activePending().length : 0;
    const panePending = typeof shared.panePrompts === "function" ? shared.panePrompts().length : 0;
    return chatPending + panePending;
  }

  function computeErrorAlertCount() {
    const badge = api();
    if (!badge) return 0;
    const M = globalThis.duomuTopAlerts;
    if (shared.hasComputedAlerts) {
      if (Array.isArray(shared.allAlertItems) && M?.reconcileSnoozed && M?.readSnoozed) {
        const reconciled = M.reconcileSnoozed(shared.allAlertItems, M.readSnoozed(), Date.now(), { pruneMissing: false });
        return badge.countErrorAlerts(reconciled.visible);
      }
      return badge.countErrorAlerts(shared.activeAlertItems);
    }
    const alerts = Array.isArray(shared.sup?.resource_alerts) ? shared.sup.resource_alerts : [];
    if (M?.buildItems) {
      const sseDown = Boolean(shared.sseDisconnected || shared.sup?.sse_disconnected);
      const fallback = shared.sup?.router?.fallback || null;
      const failoverView = fallback?.phase === "exhausted" ? { sev: "fatal" } : null;
      const items = M.buildItems({
        resourceAlerts: alerts,
        failover: fallback,
        failoverView,
        sseDisconnected: sseDown,
        sseView: sseDown ? { sev: "error", status: "disconnected" } : null,
      });
      const reconciled = M.reconcileSnoozed(items, M.readSnoozed());
      return badge.countErrorAlerts(reconciled.visible);
    }
    return badge.countErrorAlerts(alerts);
  }

  function getDockBadgeSnapshot() {
    const badge = api();
    const mode = shared.prefs?.dockBadge?.() ?? badge?.DEFAULT_MODE ?? "pending";
    const pendingCount = computePendingCount();
    const errorAlertCount = computeErrorAlertCount();
    const count = badge ? badge.computeCount({ mode, pendingCount, errorAlertCount }) : 0;
    return {
      mode,
      pendingCount,
      errorAlertCount,
      count,
      supported: Boolean(badge?.isSupported?.()),
    };
  }

  function clearDockBadge() {
    shared.renderMobileChatBadge?.(0, 0);
    return controller?.clear({ force: true }) ?? { supported: false, applied: false, count: 0 };
  }

  let syncingForeground = false;

  function syncDockBadge({ force = false } = {}) {
    if (!controller) return { supported: false, applied: false, count: 0 };
    if (syncingForeground) return { supported: Boolean(api()?.isSupported?.()), applied: false, count: 0 };
    if (isSignedOut()) {
      shared.renderMobileChatBadge?.(0, 0);
      return controller.clear({ force });
    }
    const snap = getDockBadgeSnapshot();
    shared.renderMobileChatBadge?.(snap.pendingCount);
    return controller.apply(snap.count, { force });
  }

  function syncOnForeground() {
    if (syncingForeground) return;
    syncingForeground = true;
    try {
      if (typeof shared.renderResourceAlerts === "function") {
        shared.renderResourceAlerts({ readOnlySnooze: true });
      }
    } finally {
      syncingForeground = false;
    }
    syncDockBadge({ force: true });
  }

  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) syncOnForeground();
    });
  }
  if (typeof addEventListener === "function") {
    addEventListener("focus", () => {
      syncOnForeground();
    });
  }
});
