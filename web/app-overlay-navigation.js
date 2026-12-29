duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get trackOverlay() { return trackOverlay; },
    get untrackOverlay() { return untrackOverlay; },
    get syncBackLayer() { return syncBackLayer; },
    get closeRouteOverlays() { return closeRouteOverlays; },
    get restoreRouteOverlays() { return restoreRouteOverlays; },
    get overlayHistory() { return overlayHistory; },
    get skipConsumedStep() { return skipConsumedStep; },
    get skipClosedPane() { return skipClosedPane; },
  };

  // History carries only IDs. Keep DOM nodes and callbacks in this page.
  const layers = new Map();
  const active = [];
  const BACK_TIMEOUT_MS = 1000;
  let serial = 0, pendingBack;
  const overlayHistory = () => active.map((layer) => layer.id);
  const ownsEntry = ({ layer: { step, id }, hash }) => location.hash === hash &&
    history.state?.duomuIdx === step && history.state.overlays?.at(-1) === id;
  const forgetForward = () => {
    for (const [id, layer] of layers) if (layer.step > shared.navCur && !active.includes(layer)) layers.delete(id);
  };

  // history.back() lands later. Until it does, a new layer would be pushed onto
  // the entry being left, so changes wait and run in order once it has.
  const waiting = [];
  let returning = 0;
  function stepBack() {
    if (typeof addEventListener === "function") returning = setTimeout(settle, BACK_TIMEOUT_MS);
    history.back();
  }
  function settle() {
    if (returning) clearTimeout(returning);
    returning = 0;
    for (const change of waiting.splice(0)) change();
  }
  if (typeof addEventListener === "function") addEventListener("popstate", () => {
    if (!returning) return;
    clearTimeout(returning);
    returning = setTimeout(settle, 0);
  });

  function trackOverlay(key, show, hide) {
    if (returning) { waiting.push(() => trackOverlay(key, show, hide)); return; }
    if (active.some((layer) => layer.key === key)) return;
    const replace = pendingBack && ownsEntry(pendingBack);
    forgetForward();
    const layer = { id: ++serial, key, show, hide, step: shared.navCur + (replace ? 0 : 1) };
    layers.set(layer.id, layer);
    active.push(layer);
    const overlays = overlayHistory();
    if (replace) {
      layers.delete(pendingBack.layer.id);
      pendingBack = null;
      history.replaceState({ ...history.state, overlays }, "");
    } else {
      const inboxMenu = history.state?.inboxMenu;
      if (inboxMenu?.kind === "forward" && key.closest?.(".lark-inbox-menu")) {
        (0, shared.layerStep)({ overlays, inboxMenu });
      } else (0, shared.layerStep)({ overlays });
    }
  }

  function untrackOverlay(key) {
    // One step at a time: the layer below goes once this one's entry is gone.
    if (returning || (pendingBack && pendingBack.layer.key !== key && ownsEntry(pendingBack))) {
      waiting.push(() => untrackOverlay(key));
      return;
    }
    const index = active.findIndex((layer) => layer.key === key);
    if (index < 0) return;
    const [layer] = active.splice(index, 1);
    const state = history.state;
    if (!state?.overlays?.includes(layer.id)) return;
    // A replaced Leader layer intentionally has step one greater than duomuIdx.
    if (state.duomuIdx !== layer.step || state.overlays.at(-1) !== layer.id) {
      history.replaceState({ ...state, overlays: overlayHistory() }, "");
      return;
    }
    // Picking an action can synchronously replace the menu with a dialog.
    const pending = pendingBack = { layer, hash: location.hash };
    setTimeout(() => {
      if (pendingBack !== pending) return;
      if (!ownsEntry(pending)) { cancelOverlayBack(); settle(); return; }
      pendingBack = null;
      stepBack();
    }, 0);
  }

  function cancelOverlayBack() {
    const { layer, hash } = pendingBack;
    // The action already entered a new route, so skip the consumed overlay.
    const destination = history.state?.duomuIdx;
    if (location.hash !== hash && (destination == null || destination > layer.step)) layer.show = null;
    pendingBack = null;
  }

  function closeRouteOverlays(ids = []) {
    if (pendingBack && !ownsEntry(pendingBack)) cancelOverlayBack();
    for (let i = active.length - 1; i >= 0; i--) {
      if (ids.includes(active[i].id)) continue;
      const [layer] = active.splice(i, 1);
      layer.hide();
    }
  }

  function skipConsumedStep(previous) {
    if (shared.navCur === previous) return false;
    // Skip a consumed step, or return to its parent if already at the end.
    const forward = shared.navCur > previous &&
      (window.navigation?.canGoForward ?? shared.navTrail.has(shared.navCur + 1));
    history.go(forward ? 1 : -1);
    return true;
  }

  function restoreRouteOverlays(ids = [], previous) {
    if (history.state?.leaderChat) {
      // Replaced one-shot dialogs own no step that Back or Forward could consume.
      const restorable = ids.filter((id) => { const layer = layers.get(id); return layer && (active.includes(layer) || layer.show); });
      if (restorable.length !== ids.length) {
        ids = restorable;
        history.replaceState({ ...history.state, overlays: ids }, "");
      }
    }
    const top = layers.get(ids.at(-1));
    if (top && !top.show && !active.includes(top) && skipConsumedStep(previous)) return;
    for (const id of ids) {
      const layer = layers.get(id);
      if (!layer?.show || active.includes(layer)) continue;
      active.push(layer);
      if (layer.show() === false) active.pop();
    }
  }

  function skipClosedPane(previous) {
    const { duomuIdx, duomuPrev, closedPane, overlays, ...state } = history.state || {};
    if (!closedPane || duomuIdx === previous || duomuPrev !== shared.navHash || overlays?.length ||
        Object.values(state).some((value) => value !== undefined)) return false;
    history.go(Math.sign(duomuIdx - previous));
    return true;
  }

  // Back is how a phone or an unfolded tablet closes things. With a mouse, layers keep their own controls.
  const backCloses = () => !!(shared.narrow?.() || shared.touchMQ?.matches);
  function syncBackLayer(key, open, hide) {
    if (open && backCloses()) trackOverlay(key, null, hide);
    else untrackOverlay(key);
  }

  const repeatableDialogs = ["router-picker", "launch", "receipt-dialog", "github-settings"];
  const oneShotDialogs = ["ask", "task-reminder", "imgedit", "cam"];
  // These dialogs already follow a history step or a route of their own.
  const routedDialogs = "#quickview-dialog, #share-sheet, .lark-inbox-menu:not(.im-forward-dialog)";
  const routed = (dialog) => {
    if (dialog.id === "task-delivery") return !!history.state?.delivery || duomuTaskDelivery.deliveryLink.test(location.hash);
    if (dialog.id === "super-search") return history.state?.quickSearch === shared.navCur;
    return dialog.matches(routedDialogs);
  };
  const namedDialog = (dialog) => repeatableDialogs.includes(dialog.id) || oneShotDialogs.includes(dialog.id);
  const steppedDialogs = new Set();

  function stepsBack(dialog) {
    if (!dialog.open || !dialog.isConnected) return false;
    if (namedDialog(dialog)) return true;
    return backCloses() && dialog.matches(":modal") && !routed(dialog);
  }
  function trackDialog(dialog) {
    trackOverlay(dialog, repeatableDialogs.includes(dialog.id) ? () => dialog.showModal() : null, () => backDialog(dialog));
  }

  // What was typed or switched in each open dialog. These keep it when closed, or ask on their own.
  const keepsEdits = "#ask, #feedback-dialog, .aside-sheet, .global-search, .wb-command-palette, .mt-sheet";
  const edits = new WeakMap();
  function noteEdit(event) {
    const dialog = event.target.closest?.("dialog[open]");
    if (!steppedDialogs.has(dialog) || dialog.matches(keepsEdits) || event.target.type === "search") return;
    if (!edits.has(dialog)) edits.set(dialog, new Set());
    edits.get(dialog).add(event.target);
  }
  function hasEdits(dialog) {
    return [...(edits.get(dialog) || [])].some((field) => {
      if (!field.isConnected) return false;
      if (field.matches("input:not([type=checkbox], [type=radio]), textarea")) return field.value !== field.defaultValue;
      return true;
    });
  }
  const closeDialog = (dialog) => namedDialog(dialog) ? dialog.close() : (0, shared.dismissDialog)(dialog);
  // Back closes like Escape, and on touch asks before dropping something typed.
  // A guard may keep the dialog open, or only step back inside it; it then
  // needs a new entry, below any question it raised.
  function backDialog(dialog) {
    queueMicrotask(() => { if (stepsBack(dialog)) trackDialog(dialog); });
    if (!backCloses() || !hasEdits(dialog)) { closeDialog(dialog); return; }
    void shared.ask({
      title: DuomuI18n.t("mt.discardTitle"), ok: DuomuI18n.t("mt.discardOk"), warn: true,
    }).then((ok) => { if (ok) closeDialog(dialog); });
  }

  // The native close event is asynchronous. Observe state changes together so
  // a dialog replaced by another can reuse the current entry.
  const dialogs = new MutationObserver((records) => {
    const changed = new Set(records.filter((record) => record.type === "attributes" && record.target.localName === "dialog")
      .map((record) => record.target));
    for (const dialog of steppedDialogs) {
      if (stepsBack(dialog)) continue;
      steppedDialogs.delete(dialog);
      edits.delete(dialog);
      untrackOverlay(dialog);
    }
    for (const dialog of changed) {
      if (!stepsBack(dialog)) continue;
      steppedDialogs.add(dialog);
      trackDialog(dialog);
    }
    observeDialogs();
  });
  // A redraw can drop an open dialog without closing it. Watch for that only
  // while one is open: the page changes too often to watch all the time.
  let watchingRemoval = null;
  function observeDialogs() {
    const childList = steppedDialogs.size > 0;
    if (childList === watchingRemoval) return;
    watchingRemoval = childList;
    dialogs.observe(document.documentElement, { subtree: true, attributes: true, attributeFilter: ["open"], childList });
  }
  if (typeof document !== "undefined") {
    observeDialogs();
    for (const type of ["input", "change"]) document.addEventListener(type, noteEdit, true);
  }
});
