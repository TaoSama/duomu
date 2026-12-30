duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get trackOverlay() { return trackOverlay; },
    get untrackOverlay() { return untrackOverlay; },
    get afterOverlayBack() { return afterOverlayBack; },
    get syncBackLayer() { return syncBackLayer; },
    get inSteppedDialog() { return inSteppedDialog; },
    get closeRouteOverlays() { return closeRouteOverlays; },
    get restoreRouteOverlays() { return restoreRouteOverlays; },
    get overlayHistory() { return overlayHistory; },
    get skipConsumedStep() { return skipConsumedStep; },
    get skipClosedPane() { return skipClosedPane; },
  };

  // History carries only IDs. Keep DOM nodes and callbacks in this page.
  // Entries outlive a reload but layers do not, so an ID names the load it came
  // from, and the step it owns if it has one to give back.
  const pageLoad = Date.now().toString(36);
  const layerId = (step) => `${pageLoad}:${step ?? ""}:${++serial}`;
  const ownedStep = (id) => Number(String(id).split(":")[1] || NaN);
  const layers = new Map();
  const active = [];
  const BACK_TIMEOUT_MS = 1000;
  const ACTION_MS = 300;
  const SEEN_STEPS = 10, SEEN_STEP_MS = 50;
  let serial = 0, pendingBack;
  // The step of a layer that went away without the user closing it.
  let spent = null;
  // How long ago that was, in time the page was responsive: during a freeze a
  // Back waits unseen, and popstate is only stamped once it is handled.
  function startAging(step) {
    clearInterval(step.timer);
    step.unseen = 0;
    step.timer = setInterval(() => { if (++step.unseen >= SEEN_STEPS) clearInterval(step.timer); }, SEEN_STEP_MS);
  }
  const overlayHistory = () => active.map((layer) => layer.id);
  const ownsEntry = ({ layer: { step, id }, hash }) => location.hash === hash &&
    history.state?.duomuIdx === step && history.state.overlays?.at(-1) === id;
  const forgetForward = () => {
    for (const [id, layer] of layers) if (layer.step > shared.navCur && !active.includes(layer)) layers.delete(id);
  };

  // history.back() lands later. Until it does, a new layer would be pushed onto
  // the entry being left, so changes wait and run in order once it has.
  const waiting = [];
  let returning = 0, leaving;
  function stepBack() {
    if (returning) clearTimeout(returning);
    leaving = shared.navCur;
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

  // Leaving the page while a closed layer's step is still going back would be undone by it.
  function afterOverlayBack(run) {
    if (returning || pendingBack) waiting.push(run);
    else run();
  }

  // A step back of our own is safe only while the user is busy on the page. When
  // a redraw drops a layer, their Back may already be on its way, unseen until it
  // lands, and a second one would leave the page. Such a step stays until then.
  let acting = 0;
  const endAction = () => { clearTimeout(acting); acting = 0; };
  if (typeof addEventListener === "function") for (const type of ["click", "keydown", "touchend"]) {
    addEventListener(type, () => { endAction(); acting = setTimeout(endAction, ACTION_MS); }, true);
  }

  function trackOverlay(key, show, hide) {
    if (returning) { waiting.push(() => trackOverlay(key, show, hide)); return; }
    if (active.some((layer) => layer.key === key)) return;
    if (acting) endAction(); // It opened this layer.
    const reuse = [pendingBack, spent].find((step) => step && ownsEntry(step));
    const inherits = !reuse && key.id === "super-search" && history.state?.quickSearch === shared.navCur;
    // Whoever registers a dialog, Back on a phone goes through its close checks.
    if (!show && key.localName === "dialog" && backCloses()) hide = () => backDialog(key);
    forgetForward();
    const step = shared.navCur + (reuse || inherits ? 0 : 1);
    // The step search inherits may have changed page too; closing search then stays on it.
    const changedPage = inherits && history.state.duomuPrev !== shared.navHash;
    const layer = { id: layerId(changedPage ? null : step), key, show, hide, step, keepsEntry: changedPage };
    layers.set(layer.id, layer);
    active.push(layer);
    const overlays = overlayHistory();
    if (reuse) {
      layers.delete(reuse.layer.id);
      if (reuse === pendingBack) pendingBack = null;
      else spent = null;
      history.replaceState({ ...history.state, overlays }, "");
    } else if (inherits) {
      history.replaceState({ ...history.state, quickSearch: undefined, overlays }, "");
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
    const dropped = backCloses() && !acting;
    if (dropped) layer.show = null;
    // A replaced Leader layer intentionally has step one greater than duomuIdx.
    if (layer.keepsEntry || state.duomuIdx !== layer.step || state.overlays.at(-1) !== layer.id) {
      const above = spent && ownsEntry(spent) ? [spent.layer.id] : [];
      if (dropped && above.length) startAging(spent);
      // The entry it owned is still below: pass it by instead of opening the layer again.
      if (!layer.keepsEntry) layer.show = null;
      history.replaceState({ ...state, overlays: [...overlayHistory(), ...above] }, "");
      return;
    }
    if (dropped) { startAging(spent = { layer, hash: location.hash, step: layer.step }); return; }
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
    if (spent && shared.navCur > spent.step) spent = null;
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
    const left = spent && previous === spent.step && shared.navCur === previous - 1 ? spent : null;
    if (shared.navCur !== previous) spent = null;
    // A page opened before the step back landed was left again with it: reopen it.
    const opened = shared.navTrail.get(previous);
    if (returning && previous > leaving && shared.navCur <= leaving && opened && opened !== shared.navHash) {
      location.hash = opened;
      return;
    }
    if (history.state?.leaderChat) {
      // Replaced one-shot dialogs own no step that Back or Forward could consume.
      const restorable = ids.filter((id) => { const layer = layers.get(id); return layer && (active.includes(layer) || layer.show); });
      if (restorable.length !== ids.length) {
        ids = restorable;
        history.replaceState({ ...history.state, overlays: ids }, "");
      }
    }
    const id = ids.at(-1), top = layers.get(id);
    if (id && (!top || top.keepsEntry) && !active.includes(top)) {
      // Nothing can show this layer again. Leave the step it owned, or drop the mark.
      if (ownedStep(id) === shared.navCur && shared.navCur > 0) {
        const forward = shared.navCur > previous;
        if (forward) skipConsumedStep(previous);
        else if (shared.navCur < previous || !returning) stepBack();
        return;
      }
      ids = ids.filter((known) => layers.has(known) && !layers.get(known).keepsEntry);
      history.replaceState({ ...history.state, overlays: ids }, "");
    }
    if (top && !top.keepsEntry && !top.show && !active.includes(top) && skipConsumedStep(previous)) {
      if (left) { left.step = shared.navCur; spent = left; }
      return;
    }
    // Back while the layer was still in sight was meant for it. Later, it was meant for this page.
    if (left?.unseen >= SEEN_STEPS && shared.navCur > 0) { stepBack(); return; }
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
  // A dialog that already owns the current history state or route step must not
  // receive a second overlay step when MutationObserver sees it open.
  const ownsHistoryStep = (dialog) => {
    if (dialog.id === "ha-pop") return true;
    if (dialog.id === "task-delivery") return !!history.state?.delivery || duomuTaskDelivery.deliveryLink.test(location.hash);
    if (dialog.id === "quickview-dialog") return !!history.state?.quickView;
    if (dialog.id === "share-sheet") return !!globalThis.duomuShare?.request?.(location.hash);
    if (dialog.matches(".lark-inbox-menu")) return !!history.state?.inboxMenu;
    return false;
  };
  const namedDialog = (dialog) => repeatableDialogs.includes(dialog.id) || oneShotDialogs.includes(dialog.id);
  const steppedDialogs = new Set();

  function stepsBack(dialog) {
    if (!dialog.open || !dialog.isConnected) return false;
    if (namedDialog(dialog)) return true;
    return backCloses() && dialog.matches(":modal") && !ownsHistoryStep(dialog);
  }
  function trackDialog(dialog) {
    trackOverlay(dialog, repeatableDialogs.includes(dialog.id) ? () => dialog.showModal() : null, () => backDialog(dialog));
  }

  const closeDialog = (dialog) => namedDialog(dialog) ? dialog.close() : (0, shared.dismissDialog)(dialog);
  // Back closes like Escape, and on touch asks before dropping something typed.
  // A guard may keep the dialog open, or only step back inside it; it then
  // needs a new entry, below any question it raised.
  function backDialog(dialog) {
    queueMicrotask(() => { if (stepsBack(dialog)) trackDialog(dialog); });
    if (backCloses() && shared.isSheetSubmitting(dialog)) return;
    // A dialog with a question of its own asks it while closing.
    if (!backCloses() || shared.hasCustomSheetGuard(dialog) || !shared.hasUnsavedSheetEdits(dialog)) { closeDialog(dialog); return; }
    void shared.ask({
      title: DuomuI18n.t("mt.discardTitle"), ok: DuomuI18n.t("mt.discardOk"), warn: true,
    }).then((ok) => { if (ok) closeDialog(dialog); });
  }

  // Whether a click landed in a dialog that Back closes, or opened one.
  const inSteppedDialog = (target) => backCloses() &&
    (steppedDialogs.size > 0 || !!target.closest("dialog") || !!document.querySelector("dialog[open]"));

  // The native close event is asynchronous. Observe state changes together so
  // a dialog replaced by another can reuse the current entry.
  const dialogs = new MutationObserver((records) => {
    const changed = new Set(records.filter((record) => record.type === "attributes" && record.target.localName === "dialog")
      .map((record) => record.target));
    for (const dialog of steppedDialogs) {
      if (stepsBack(dialog)) continue;
      steppedDialogs.delete(dialog);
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
  if (typeof document !== "undefined") observeDialogs();
});
