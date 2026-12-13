collieApp.register(function* (shared) {
  "use strict";
  yield {
    get trackOverlay() { return trackOverlay; },
    get untrackOverlay() { return untrackOverlay; },
    get closeRouteOverlays() { return closeRouteOverlays; },
    get restoreRouteOverlays() { return restoreRouteOverlays; },
    get overlayHistory() { return overlayHistory; },
    get skipConsumedStep() { return skipConsumedStep; },
    get skipClosedPane() { return skipClosedPane; },
  };

  // History carries only IDs. Keep DOM nodes and callbacks in this page.
  const layers = new Map();
  const active = [];
  let serial = 0, pendingBack;
  const overlayHistory = () => active.map((layer) => layer.id);
  const ownsEntry = ({ layer: { step, id }, hash }) => location.hash === hash &&
    history.state?.collieIdx === step && history.state.overlays?.at(-1) === id;
  const forgetForward = () => {
    for (const [id, layer] of layers) if (layer.step > shared.navCur && !active.includes(layer)) layers.delete(id);
  };

  function trackOverlay(key, show, hide) {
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
    const index = active.findIndex((layer) => layer.key === key);
    if (index < 0) return;
    const [layer] = active.splice(index, 1);
    const state = history.state;
    if (!state?.overlays?.includes(layer.id)) return;
    // A replaced Leader layer intentionally has step one greater than collieIdx.
    if (state.collieIdx !== layer.step || state.overlays.at(-1) !== layer.id) {
      history.replaceState({ ...state, overlays: overlayHistory() }, "");
      return;
    }
    // Picking an action can synchronously replace the menu with a dialog.
    const pending = pendingBack = { layer, hash: location.hash };
    setTimeout(() => {
      if (pendingBack !== pending) return;
      if (!ownsEntry(pending)) { cancelOverlayBack(); return; }
      pendingBack = null;
      history.back();
    }, 0);
  }

  function cancelOverlayBack() {
    const { layer, hash } = pendingBack;
    // The action already entered a new route, so skip the consumed overlay.
    const destination = history.state?.collieIdx;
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
    const { collieIdx, colliePrev, closedPane, overlays, ...state } = history.state || {};
    if (!closedPane || collieIdx === previous || colliePrev !== shared.navHash || overlays?.length ||
        Object.values(state).some((value) => value !== undefined)) return false;
    history.go(Math.sign(collieIdx - previous));
    return true;
  }

  const repeatableDialogs = ["router-picker", "launch", "receipt-dialog", "github-settings"];
  const oneShotDialogs = ["ask", "task-reminder", "imgedit", "cam"];
  // The native close event is asynchronous. Observe state changes together so
  // a dialog replaced by another can reuse the current entry.
  const dialogs = new MutationObserver((records) => {
    for (const dialog of new Set(records.map((record) => record.target))) {
      if (dialog.open) {
        trackOverlay(dialog, repeatableDialogs.includes(dialog.id) ? () => dialog.showModal() : null, () => dialog.close());
      } else untrackOverlay(dialog);
    }
  });
  for (const id of [...repeatableDialogs, ...oneShotDialogs]) {
    const dialog = (0, shared.$)("#" + id);
    if (dialog) dialogs.observe(dialog, { attributes: true, attributeFilter: ["open"] });
  }
});
