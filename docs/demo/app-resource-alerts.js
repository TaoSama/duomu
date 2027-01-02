duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderResourceAlerts() { return renderResourceAlerts; },
    get closeResourceAlertPop() { return closePop; },
    get allAlertItems() { return lastItems; },
    get activeAlertItems() { return lastVisibleItems; },
    get snoozedAlertItems() { return lastSnoozed; },
    get hasComputedAlerts() { return hasComputedAlerts; },
    get topAlertInlineSnoozeId() { return inlineSnoozeScope === "wb" ? inlineSnoozeId : null; },
    get handleTopAlertClick() { return handleTopAlertClick; },
  };

  const tx = (key, zh, vars) => (0, shared.tx)(key, zh, vars);
  const esc = (value) => (0, shared.esc)(value);
  const ico = (name, cls = "") => {
    const svg = (0, shared.ico)(name);
    if (!svg || !cls) return svg;
    return svg.replace('class="ico"', `class="ico ${esc(cls)}"`);
  };
  const model = () => globalThis.duomuTopAlerts;
  const resourceAlerts = () => Array.isArray(shared.sup?.resource_alerts) ? shared.sup.resource_alerts : [];
  const localize = (text) => globalThis.DuomuI18n?.localizeAlertText?.(text) ?? String(text ?? "");
  const isNarrow = () => Boolean(shared.narrow?.());
  const agentLabels = () => {
    if (!Array.isArray(shared.AGENT_KINDS)) return {};
    const aliasKind = typeof shared.aliasKind === "function" ? shared.aliasKind : (k) => k;
    return Object.fromEntries(shared.AGENT_KINDS.map(([kind, label]) => [aliasKind(kind), label]));
  };

  let lastSignature = "";
  let lastWbSignature = "";
  let lastItems = [];
  let lastVisibleItems = [];
  let lastSnoozed = [];
  let hasComputedAlerts = false;
  let inlineSnoozeId = null;
  let inlineSnoozeScope = null;
  let expiryTimer = null;
  // A reload forgets what this tab saw, so snoozes from before the page began loading count as seen: all its
  // data is newer. A later one may be another tab's, for an alert the early requests were too soon to include.
  const seenActiveIds = new Set(Object.entries(model()?.readSnoozed() || {})
    .filter(([, rec]) => rec.snoozedAt < performance.timeOrigin).map(([id]) => id));

  function clearInlineSnooze() {
    inlineSnoozeId = null;
    inlineSnoozeScope = null;
  }

  // Recall list popover/sheet reusing web/app-pickers.css (.pick-pop, .pick-pop.sheet, .pick-back).
  let pop = null;
  let popBack = null;
  let recallAnchor = null;

  function ensurePop() {
    if (pop || typeof document === "undefined" || !document.body) return pop;
    popBack = document.createElement("div");
    popBack.className = "pick-back ta-pop-back";
    popBack.hidden = true;
    pop = document.createElement("div");
    pop.className = "pick-pop ta-pop";
    pop.hidden = true;
    pop.setAttribute("role", "menu");
    document.body.append(popBack, pop);

    popBack.addEventListener("click", () => closePop(true));
    pop.addEventListener("click", (event) => { onPopClick(event); });
    pop.addEventListener("keydown", onPopKeydown);
    document.addEventListener("click", (event) => {
      if (recallAnchor && !pop.hidden && !pop.contains(event.target) && !recallAnchor.contains?.(event.target)) {
        closePop(false);
      }
      if (inlineSnoozeId && !event.target.closest?.(".ta-inline-snooze") && !event.target.closest?.("[data-ta-snooze-open]")) {
        clearInlineSnooze();
        lastSignature = "";
        renderResourceAlerts();
      }
    });
    document.addEventListener("keydown", (event) => {
      if (event.key !== "Escape") return;
      if (recallAnchor && !pop.hidden) {
        event.preventDefault();
        closePop(true);
        return;
      }
      if (inlineSnoozeId) {
        event.preventDefault();
        const prevId = inlineSnoozeId;
        const prevScope = inlineSnoozeScope;
        clearInlineSnooze();
        lastSignature = "";
        renderResourceAlerts();
        const safeId = globalThis.CSS?.escape ? globalThis.CSS.escape(prevId) : prevId;
        const target = prevScope === "wb"
          ? (0, shared.$)(`#v-wb [data-ta-snooze-open="${safeId}"]`)
          : (0, shared.$)(`#resource-alert-bar [data-ta-snooze-open="${safeId}"]`);
        target?.focus?.({ preventScroll: true });
      }
    });
    globalThis.addEventListener?.("resize", () => {
      if (recallAnchor && !pop.hidden) positionPop();
    });
    return pop;
  }

  function closePop(refocus = false) {
    if (!recallAnchor) return;
    const prev = recallAnchor;
    recallAnchor = null;
    if (pop) {
      pop.hidden = true;
      pop.replaceChildren();
    }
    if (popBack) popBack.hidden = true;
    prev.setAttribute?.("aria-expanded", "false");
    shared.untrackOverlay?.(pop);
    if (refocus && prev.isConnected) prev.focus({ preventScroll: true });
  }

  function positionPop() {
    if (!pop || !recallAnchor) return;
    const sheet = isNarrow();
    pop.classList.toggle("sheet", sheet);
    if (popBack) popBack.hidden = !sheet;
    if (sheet) {
      pop.style.cssText = "";
      return;
    }
    if (!recallAnchor.getBoundingClientRect) return;
    const r = recallAnchor.getBoundingClientRect();
    const w = pop.offsetWidth || 260;
    const h = pop.offsetHeight || 180;
    const left = Math.min(Math.max(8, r.right - w), Math.max(8, (globalThis.innerWidth || 1280) - w - 8));
    const vh = globalThis.innerHeight || 900;
    const below = vh - r.bottom - 8;
    const top = below >= h + 6 || below >= r.top ? r.bottom + 6 : Math.max(8, r.top - h - 6);
    pop.style.left = left + "px";
    pop.style.top = top + "px";
  }

  function onPopKeydown(event) {
    if (!pop || pop.hidden) return;
    const items = [...pop.querySelectorAll("button:not([disabled])")];
    if (!items.length) return;
    const i = items.indexOf(document.activeElement);
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      items[(i + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus();
    } else if (event.key === "Home") {
      event.preventDefault();
      items[0]?.focus();
    } else if (event.key === "End") {
      event.preventDefault();
      items[items.length - 1]?.focus();
    } else if (event.key === "Tab") {
      closePop(false);
    }
  }

  function renderRecallPopContent(preserveFocus = false) {
    if (!pop) return;
    const activeEl = preserveFocus && typeof document !== "undefined" ? document.activeElement : null;
    const focusedInside = Boolean(activeEl && pop.contains?.(activeEl));
    const focusedAct = focusedInside ? activeEl.dataset?.taAct || "" : "";
    const focusedItemId = focusedInside ? activeEl.dataset?.itemId || "" : "";
    const nowMs = Date.now();
    const M = model();
    const rows = lastSnoozed.map((item) => `<div class="ta-recall-row" data-sev="${esc(item.sev)}">
      <div class="ta-recall-info">
        <div class="ta-recall-title">${ico(item.icon, "ta-ico")}<span>${esc(item.title)}</span></div>
        <div class="ta-recall-sub">${esc(M?.formatRemaining?.(item.snooze, tx, nowMs) || "")}</div>
      </div>
      <button type="button" class="btn small ghost" data-ta-act="restore" data-item-id="${esc(item.id)}">${esc(tx("alert.restore", "恢复"))}</button>
    </div>`).join("");
    const allBtn = lastSnoozed.length > 1
      ? `<hr class="ta-pop-sep"><button type="button" class="po" role="menuitem" data-ta-act="restore-all"><span class="ta-po-l">${ico("refresh-cw")}<span>${esc(tx("alert.restoreAll", "全部恢复"))}</span></span></button>`
      : "";
    pop.innerHTML = `<div class="ph">${esc(tx("alert.snoozedListHeader", "已暂隐（{n}）", { n: lastSnoozed.length }))}</div>${rows}${allBtn}`;
    positionPop();
    if (focusedInside) {
      let target = null;
      if (focusedAct === "restore" && focusedItemId) {
        const safeId = globalThis.CSS?.escape ? globalThis.CSS.escape(focusedItemId) : focusedItemId;
        target = pop.querySelector?.(`[data-ta-act="restore"][data-item-id="${safeId}"]`);
      } else if (focusedAct === "restore-all") {
        target = pop.querySelector?.('[data-ta-act="restore-all"]');
      }
      (target || pop.querySelector?.("button:not([disabled])"))?.focus?.({ preventScroll: true });
    }
  }

  function openRecallMenu(anchor) {
    if (!ensurePop() || !lastSnoozed.length) return;
    if (recallAnchor) {
      closePop(true);
      return;
    }
    recallAnchor = anchor;
    anchor.setAttribute("aria-expanded", "true");
    pop.hidden = false;
    renderRecallPopContent(false);
    pop.querySelector("button:not([disabled])")?.focus({ preventScroll: true });
    if (isNarrow()) shared.trackOverlay?.(pop, () => openRecallMenu(anchor), () => closePop(false));
  }

  async function muteAlertItem(item, triggerButton) {
    if (!item || item.source !== "resource") return;
    if (triggerButton?.getAttribute?.("aria-busy") === "true") return;
    if (triggerButton) (0, shared.busy)(triggerButton, true);
    try {
      const result = await (0, shared.api)("/api/super/resource-alert/mute", {
        body: { machine_id: item.machineId, kind: item.kind },
      });
      const until = result?.muted_until;
      if (until) {
        shared.sup.resource_alerts = resourceAlerts().map((alert) => {
          const same = (alert.machine_id || "hub") === item.machineId && alert.kind === item.kind;
          return same ? { ...alert, muted_until: until } : alert;
        });
      }
      lastSignature = "";
      renderResourceAlerts();
    } catch (err) {
      (0, shared.toast)(err.message);
      lastSignature = "";
      renderResourceAlerts();
    } finally {
      if (triggerButton) (0, shared.busy)(triggerButton, false);
    }
  }

  function snoozeAlertItem(item, duration) {
    const M = model();
    clearInlineSnooze();
    if (!M || !item) return;
    M.writeSnoozed(M.snoozeItem(M.readSnoozed(), item, duration));
    lastSignature = "";
    renderResourceAlerts();
  }

  async function dismissAlertItem(item, triggerButton) {
    if (!item || !item.canDismiss) return;
    // A local close must never choose a recovery action or mute push notifications.
    if (!item.dismissId && !item.dismissOnServer) return snoozeAlertItem(item, "change");
    if (triggerButton?.getAttribute?.("aria-busy") === "true") return;
    if (triggerButton) (0, shared.busy)(triggerButton, true);
    try {
      if (item.source === "failover") {
        await (0, shared.api)("/api/super/router/fallback/dismiss", { body: {} });
      } else {
        await (0, shared.api)("/api/super/resource-alert/dismiss", { body: { id: item.dismissId } });
      }
    } catch (err) {
      (0, shared.toast)(err.message);
    } finally {
      if (triggerButton) (0, shared.busy)(triggerButton, false);
    }
  }

  function onPopClick(event) {
    const btn = event.target.closest("[data-ta-act]");
    if (!btn || btn.disabled) return;
    const act = btn.dataset.taAct;
    const itemId = btn.dataset.itemId || "";
    const M = model();
    if (!M) return;

    if (act === "restore") {
      const next = M.unsnoozeItem(M.readSnoozed(), itemId);
      M.writeSnoozed(next);
      closePop(false);
      lastSignature = "";
      renderResourceAlerts();
      return;
    }

    if (act === "restore-all") {
      const next = M.unsnoozeItems(M.readSnoozed(), lastSnoozed.map((item) => item.id));
      M.writeSnoozed(next);
      closePop(false);
      lastSignature = "";
      renderResourceAlerts();
    }
  }

  function buildFailoverView(startupCancelledView) {
    const fallback = shared.sup?.router?.fallback;
    const recovery = globalThis.duomuRouterRecovery;
    if (!fallback || !recovery?.failoverBar) return { fallback: null, failoverView: null };
    if (startupCancelledView && ["switching", "rotating_same_alias"].includes(fallback.phase)) {
      return { fallback, failoverView: null };
    }
    const view = recovery.failoverBar(fallback, { narrow: isNarrow(), esc, ico: (n) => (0, shared.ico)(n), labels: agentLabels() });
    if (!view) return { fallback, failoverView: null };
    const localizedHint = fallback.reset_hint ? localize(fallback.reset_hint) : "";
    const hint = localizedHint ? globalThis.DuomuI18n?.t?.("fallback.primaryResetHint", { hint: localizedHint }) || "" : "";
    const at = recovery.recoveryDate?.(fallback.primary_cooldown_end) || "";
    if (hint && ["active", "primary_ready", "exhausted"].includes(fallback.phase)) {
      Object.assign(view, { hint, at });
    }
    return { fallback, failoverView: view };
  }

  function buildStartupCancelledView() {
    const r = shared.sup?.router;
    if (!r?.startup_cancelled || r.alive) return null;
    return {
      sev: "info",
      icon: "",
      title: tx("chat.startupPausedBar", "自动拉起已暂停"),
      reason: "",
      actions: [
        `<button type="button" class="btn small ghost ta-biz" data-router-picker="recovery">${esc(tx("collie.menuSwitchAgent", "切换 Agent"))}</button>`,
        `<button type="button" class="btn small primary" data-ta-router-restart>${esc(tx("chat.restartStartup", "重新启动"))}</button>`,
      ],
    };
  }

  function buildSSEView(sseDown) {
    if (!sseDown) return null;
    return {
      sev: "error",
      status: "disconnected",
      title: tx("alert.sseDisconnected", "实时连接已断开，正在重连"),
      reason: "",
      actions: [`<button type="button" class="btn small ghost ta-biz" data-ta-reconnect>${esc(tx("alert.reconnectNow", "立即重连"))}</button>`],
    };
  }

  function renderRow(item) {
    const barSnoozeId = inlineSnoozeScope === "wb" ? null : inlineSnoozeId;
    return model()?.renderRowHTML?.(item, { inlineSnoozeId: barSnoozeId, narrow: isNarrow(), esc, ico, tx }) || "";
  }

  function syncHeadRecallButton(snoozed) {
    const btn = (0, shared.$)("#top-alert-recall-btn");
    if (!btn) return;
    if (!snoozed.length) {
      btn.hidden = true;
      btn.replaceChildren?.();
      btn.classList?.remove?.("has-fatal", "has-error");
      btn.setAttribute?.("aria-expanded", "false");
      return;
    }
    const label = tx("alert.snoozedSummary", "已暂隐 {n} 条", { n: snoozed.length });
    btn.hidden = false;
    btn.classList?.toggle?.("has-fatal", snoozed.some((item) => item.sev === "fatal"));
    btn.classList?.toggle?.("has-error", snoozed.some((item) => item.sev === "error"));
    btn.setAttribute?.("aria-label", label);
    btn.setAttribute?.("data-tip", label);
    btn.innerHTML = `${ico("bell-off")}<span class="ta-recall-badge">${snoozed.length}</span>`;
  }

  function scheduleExpiry(nextExpiryMs, nowMs) {
    if (expiryTimer) {
      clearTimeout(expiryTimer);
      expiryTimer = null;
    }
    if (nextExpiryMs === null) return;
    const delay = Math.min(2147483647, Math.max(50, nextExpiryMs - nowMs));
    expiryTimer = setTimeout(() => {
      expiryTimer = null;
      lastSignature = "";
      renderResourceAlerts();
    }, delay);
    expiryTimer?.unref?.();
  }

  function renderResourceAlerts({ readOnlySnooze = false } = {}) {
    const bar = (0, shared.$)("#resource-alert-bar");
    if (!bar) return;
    const M = model();
    const nowMs = Date.now();
    const alerts = resourceAlerts();
    const sseDown = Boolean(shared.sseDisconnected || shared.sup?.sse_disconnected);
    const sseUnstable = Boolean(sseDown || shared.sseTransportDown);
    const sseView = buildSSEView(sseDown);
    const startupCancelledView = buildStartupCancelledView();
    const { fallback, failoverView } = buildFailoverView(startupCancelledView);
    const items = M
      ? M.buildItems({
        resourceAlerts: alerts,
        failover: fallback,
        failoverView,
        startupCancelled: Boolean(startupCancelledView),
        startupCancelledView,
        sseDisconnected: sseDown,
        sseView,
        localize,
        nowMs,
      })
      : [];

    const isLiveAlerts = !readOnlySnooze && !sseUnstable && (
      typeof shared.sup?.liveAlerts === "boolean" ? shared.sup.liveAlerts : shared.sup?.live === true
    );
    const isLiveFallback = !readOnlySnooze && !sseUnstable && (
      typeof shared.sup?.liveFallback === "boolean"
        ? shared.sup.liveFallback
        : (shared.sup?.live === true && (
          shared.sup?.hasRouter ?? Boolean(shared.sup?.router && Object.prototype.hasOwnProperty.call(shared.sup.router, "fallback"))
        ))
    );
    const reconciled = M
      ? (readOnlySnooze
        ? M.reconcileSnoozed(items, M.readSnoozed(), nowMs, { pruneMissing: false })
        : M.reconcileLiveState({
          items,
          snoozedMap: M.readSnoozed(),
          seenActiveIds,
          isLiveAlerts,
          isLiveFallback,
          hasFailover: Boolean(failoverView),
          sseDown,
          nowMs,
        }))
      : { visible: items, snoozed: [], nextMap: {}, changed: false, nextExpiryMs: null };
    if (M && !readOnlySnooze && reconciled.changed) M.writeSnoozed(reconciled.nextMap);
    scheduleExpiry(reconciled.nextExpiryMs, nowMs);

    lastItems = items;
    lastVisibleItems = reconciled.visible;
    lastSnoozed = reconciled.snoozed;
    hasComputedAlerts = true;
    if (typeof shared.syncDockBadge === "function") shared.syncDockBadge();

    if (inlineSnoozeId && !reconciled.visible.some((i) => i.id === inlineSnoozeId)) {
      clearInlineSnooze();
    }

    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    const dataSignature = JSON.stringify([
      lang,
      reconciled.visible.map((i) => [i.id, i.sev, i.title, i.reason, i.titleAttr, i.muted, i.canMute, i.canDismiss, i.actions || null]),
      reconciled.snoozed.map((i) => [i.id, i.sev, i.title, i.snooze?.mode, i.snooze?.until]),
    ]);
    const signature = JSON.stringify([isNarrow(), inlineSnoozeScope, inlineSnoozeId, dataSignature]);
    if (signature === lastSignature) return;
    const wbSignature = JSON.stringify([inlineSnoozeScope === "wb" ? inlineSnoozeId : null, dataSignature]);
    const wbChanged = wbSignature !== lastWbSignature;
    lastWbSignature = wbSignature;
    lastSignature = signature;

    syncHeadRecallButton(reconciled.snoozed);
    if (recallAnchor && pop && !pop.hidden) {
      if (!reconciled.snoozed.length) closePop(false);
      else renderRecallPopContent(true);
    }

    if (!reconciled.visible.length) {
      bar.hidden = true;
      bar.replaceChildren();
      shared.taskDock?.syncPanel?.();
      if (shared.view === "wb") shared.workbench?.refreshAgenda?.();
      else if (wbChanged) shared.tabShell?.parkedStale?.("today");
      return;
    }

    bar.innerHTML = reconciled.visible.map(renderRow).join("");
    bar.hidden = false;
    shared.taskDock?.syncPanel?.();
    if (shared.view === "wb") shared.workbench?.refreshAgenda?.();
    else if (wbChanged) shared.tabShell?.parkedStale?.("today");
  }

  async function handleTopAlertClick(event) {
    const scope = event.currentTarget || event.target?.closest?.("#resource-alert-bar, #v-wb") || barEl;
    const main = event.target.closest("#resource-alert-bar .ta-main");
    if (main && isNarrow() && !event.target.closest("a")) {
      const item = lastItems.find((i) => i.id === main.closest(".ta-row").dataset.alertId);
      if (!item) return false;
      (0, shared.toast)([item.title, item.reason, item.titleAttr].filter(Boolean).join(" · "), "", { ms: 6000 });
      return true;
    }
    const title = event.target.closest('#resource-alert-bar .ta-row[data-alert-source="failover"] .ta-title');
    if (title && title.scrollHeight > title.clientHeight && getComputedStyle(title).webkitLineClamp === "2") {
      (0, shared.toast)(title.textContent);
      return true;
    }
    const restartBtn = event.target.closest("[data-ta-router-restart]");
    if (restartBtn) {
      event.stopPropagation();
      if (restartBtn.disabled || restartBtn.getAttribute("aria-busy") === "true") return true;
      (0, shared.busy)(restartBtn, true);
      try {
        await (0, shared.api)("/api/super/router/restart", { method: "POST", body: {} });
      } catch (err) {
        const i18n = globalThis.DuomuI18n;
        (0, shared.toast)(i18n?.localizeServerError?.(err) ?? i18n?.localizeServerText?.(err.message) ?? err.message, "attn", err.toastOpts);
      } finally {
        (0, shared.busy)(restartBtn, false);
      }
      return true;
    }
    const reconnectBtn = event.target.closest("[data-ta-reconnect]");
    if (reconnectBtn) {
      event.stopPropagation();
      shared.connect?.();
      return true;
    }
    const openBtn = event.target.closest("[data-ta-snooze-open]");
    if (openBtn) {
      event.stopPropagation();
      ensurePop();
      const inWb = Boolean(openBtn.closest?.("#v-wb") || (!openBtn.closest?.("#resource-alert-bar") && shared.view === "wb"));
      inlineSnoozeScope = inWb ? "wb" : "bar";
      inlineSnoozeId = openBtn.dataset.taSnoozeOpen;
      lastSignature = "";
      renderResourceAlerts();
      const capsule = scope?.querySelector?.(".ta-inline-snooze") || barEl?.querySelector?.(".ta-inline-snooze");
      capsule?.scrollIntoView?.({ block: "nearest" });
      capsule?.querySelector?.(".ta-dur-btn")?.focus?.({ preventScroll: true });
      return true;
    }
    const cancelBtn = event.target.closest("[data-ta-snooze-cancel]");
    if (cancelBtn) {
      event.stopPropagation();
      clearInlineSnooze();
      lastSignature = "";
      renderResourceAlerts();
      return true;
    }
    const pickBtn = event.target.closest("[data-ta-pick]");
    if (pickBtn) {
      event.stopPropagation();
      const item = lastItems.find((entry) => entry.id === pickBtn.dataset.itemId);
      snoozeAlertItem(item, pickBtn.dataset.taPick);
      return true;
    }
    const muteBtn = event.target.closest("[data-resource-mute]");
    if (muteBtn) {
      event.stopPropagation?.();
      if (muteBtn.disabled) return true;
      const id = muteBtn.dataset.resourceMute;
      const item = lastItems.find((entry) => entry.id === id);
      if (item) await muteAlertItem(item, muteBtn);
      return true;
    }
    const dismissBtn = event.target.closest("[data-ta-dismiss], [data-resource-dismiss]");
    if (dismissBtn) {
      event.stopPropagation?.();
      const id = dismissBtn.dataset.taDismiss || dismissBtn.dataset.resourceDismiss;
      const item = lastItems.find((entry) => entry.id === id || entry.dismissId === id);
      if (item) await dismissAlertItem(item, dismissBtn);
      return true;
    }
    return false;
  }

  shared.narrowMQ?.addEventListener("change", () => renderResourceAlerts());
  for (const selector of ["#ha-router-alert", "#worker-error"]) {
    (0, shared.$)(selector)?.addEventListener("click", (event) => {
      const title = event.target.closest(".banner-detail");
      if (title) (0, shared.toast)(title.innerText.trim(), "", { ms: 6000 });
    });
  }
  const barEl = (0, shared.$)("#resource-alert-bar");
  barEl?.addEventListener("click", handleTopAlertClick);

  const headRecallBtn = (0, shared.$)("#top-alert-recall-btn");
  headRecallBtn?.addEventListener?.("click", (event) => {
    event.stopPropagation();
    openRecallMenu(headRecallBtn);
  });

  globalThis.DuomuI18n?.onChange?.(() => {
    closePop(false);
    clearInlineSnooze();
    lastSignature = "";
    renderResourceAlerts();
  });

  globalThis.addEventListener?.("storage", (event) => {
    const key = model()?.STORAGE_KEY;
    if (!key) return;
    if (event.key !== null && event.key !== key) return;
    closePop(false);
    clearInlineSnooze();
    lastSignature = "";
    renderResourceAlerts({ readOnlySnooze: true });
  });
});
