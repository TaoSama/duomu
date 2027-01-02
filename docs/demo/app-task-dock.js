duomuApp.register(function* (shared) {
  "use strict";
  yield { get taskDock() { return taskDock; } };

  const DEFAULT_WIDTH = 314, MIN_WIDTH = 280, MAX_WIDTH = 480, TWO_COLUMNS = 400;
  const INSET = 12, MIN_CHAT = 560, KEY_STEP = 16, WIDTH_KEY = "taskDockWidth", PIN_KEY = "taskDockPinned";
  const { $, ico, store, narrow, narrowMQ } = shared;
  const app = $("#app"), view = $("#v-duomu"), chat = $("#v-duomu > .chatbg");
  const panel = $("#task-panel"), opener = $("#task-btn");
  const composer = $("#super-composer"), inputBox = $(".cbox", composer);
  const handle = $("#task-dock-handle"), restore = $("#task-dock-restore");
  const savedWidth = store.get(WIDTH_KEY, DEFAULT_WIDTH);
  let preferredWidth = Number.isInteger(savedWidth) && savedWidth >= MIN_WIDTH && savedWidth <= MAX_WIDTH ? savedWidth : DEFAULT_WIDTH;
  let preferredPinned = store.get(PIN_KEY, false) === true;
  let pinned = false, collapsed = false, drag = null;
  let available = 0, width = DEFAULT_WIDTH;
  const pinHintHTML = '<p class="tp-pin-hint" id="tp-pin-hint" role="status" hidden></p>';
  const syncRestore = () => { restore.innerHTML = ico("pin") + (globalThis.DuomuI18n?.t("collie.tasksLabel") ?? "任务"); };
  syncRestore();
  globalThis.DuomuI18n?.onChange?.(syncRestore);

  const pinMarkup = () => `<button type="button" class="btn small tp-pin" data-task-control="pin">${ico("pin")}<span>${globalThis.DuomuI18n?.t("task.dockPin") ?? "钉住"}</span></button>`;

  function controlsHTML(includePin = false) {
    const collapse = globalThis.DuomuI18n?.t("task.dockCollapse") ?? "收起到右侧";
    const closeLbl = globalThis.DuomuI18n?.t("task.dockClose") ?? "关闭任务";
    return `<div class="tp-controls">
      ${includePin ? pinMarkup() : ""}
      <button type="button" class="icon-btn tp-collapse" data-task-control="collapse" aria-label="${collapse}" title="${collapse}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12h14"/></svg></button>
      <button type="button" class="icon-btn" data-task-control="close" aria-label="${closeLbl}" title="${closeLbl}">${ico("x")}</button>
    </div>`;
  }

  function syncControls() {
    const button = $("[data-task-control=pin]", panel);
    if (!button) return;
    const canPin = available >= DEFAULT_WIDTH;
    const hint = $("#tp-pin-hint", panel);
    const narrowHint = app.classList.contains("sidebar-collapsed")
      ? (globalThis.DuomuI18n?.t("task.dockNarrowCollapsed") ?? "窗口较窄，拉宽窗口后可钉住")
      : (globalThis.DuomuI18n?.t("task.dockNarrow") ?? "窗口较窄，收起左侧列表或拉宽窗口后可钉住");
    const unpinLbl = globalThis.DuomuI18n?.t("task.dockUnpin") ?? "取消钉住";
    const pinLbl = globalThis.DuomuI18n?.t("task.dockPin") ?? "钉住";
    button.setAttribute("aria-pressed", String(pinned));
    button.setAttribute("aria-disabled", String(!pinned && !canPin));
    button.title = pinned ? unpinLbl : canPin ? (globalThis.DuomuI18n?.t("task.dockPinTitle") ?? "将任务钉到聊天右侧") : narrowHint;
    const label = $("span", button), pinLabel = pinned ? (globalThis.DuomuI18n?.t("task.dockUnpinShort") ?? "取消") : pinLbl;
    button.setAttribute("aria-label", pinned ? unpinLbl : pinLbl);
    if (label.textContent !== pinLabel) label.textContent = pinLabel;
    const hintText = narrowHint + (globalThis.DuomuI18n?.isEn?.() ? "." : "。");
    if (hint.textContent !== hintText) hint.textContent = hintText;
    if (pinned || canPin || narrow()) {
      hint.hidden = true;
      button.removeAttribute("aria-describedby");
    }
  }

  function availableWidth(frame = view.getBoundingClientRect()) {
    if (narrow()) return 0;
    let w = frame.width;
    if (shared.wideMQ?.matches && typeof shared.besideW === "function") {
      const beside = shared.besideW();
      if (beside > 0) {
        const sideW = $(".side")?.offsetWidth || 0;
        w = Math.min(w, innerWidth - sideW - beside);
      }
    }
    return Math.min(MAX_WIDTH, Math.floor(w) - MIN_CHAT - INSET * 2);
  }

  // Room for a panel docked beside a conversation of this frame; 0 when it
  // has to float instead. The side chat docks by the same measure.
  function dockSpace(frame) {
    const space = availableWidth(frame);
    return space >= MIN_WIDTH ? space : 0;
  }

  function canRestore() {
    return preferredPinned && shared.view === "collie" && shared.taskAuthenticated && availableWidth() >= MIN_WIDTH;
  }

  function updateLayout() {
    // #/tasks shows the panel as a page: there is nothing to dock or measure.
    if (shared.view === "tasks") {
      pinned = collapsed = false;
      panel.inert = false;
      for (const attr of ["data-pinned", "data-two-columns", "data-collapsed"]) panel.removeAttribute(attr);
      shared.syncTaskPopover?.();
      syncControls();
      return;
    }
    syncLayoutMetrics();
    const open = !panel.hidden;
    const wasCollapsed = collapsed;
    const frame = view.getBoundingClientRect();
    available = availableWidth(frame);
    pinned = preferredPinned && open && available >= MIN_WIDTH;
    shared.syncTaskPopover?.();
    if (!pinned) collapsed = false;
    if (!pinned && drag && handle.hasPointerCapture(drag.id)) handle.releasePointerCapture(drag.id);
    width = Math.min(preferredWidth, Math.max(MIN_WIDTH, available));
    view.toggleAttribute("data-task-docked", pinned && !collapsed);
    panel.toggleAttribute("data-pinned", pinned);
    if (pinned) {
      view.style.setProperty("--task-dock-right", (innerWidth - frame.right + INSET) + "px");
      view.style.setProperty("--task-dock-width", width + "px");
      view.style.setProperty("--task-dock-reserve", (width + INSET * 2) + "px");
      handle.setAttribute("aria-valuemax", available);
      handle.setAttribute("aria-valuenow", width);
      handle.setAttribute("aria-valuetext", globalThis.DuomuI18n?.t("task.dockPx", { n: width }) ?? (width + " 像素"));
    }
    if (open) {
      const bottom = (view.classList?.contains?.("is-focus-read")
        ? chat.getBoundingClientRect().bottom
        : (pinned ? inputBox : composer).getBoundingClientRect().top) - INSET;
      if (pinned) {
        const top = chat.getBoundingClientRect().top + INSET;
        view.style.setProperty("--task-dock-top", top + "px");
        view.style.setProperty("--task-panel-height", Math.max(0, bottom - top) + "px");
      } else if (panel.offsetParent) {
        // The opening animation translates the panel. Measure its layout position.
        const parent = panel.offsetParent;
        const top = parent.getBoundingClientRect().top + parent.clientTop + panel.offsetTop;
        view.style.setProperty("--task-panel-height", Math.max(0, bottom - top) + "px");
      }
    }
    panel.toggleAttribute("data-two-columns", pinned && width >= TWO_COLUMNS);
    panel.setAttribute("role", pinned ? "complementary" : "dialog");
    panel.inert = collapsed;
    handle.hidden = restore.hidden = !pinned;
    for (const el of [panel, handle, restore]) el.toggleAttribute("data-collapsed", collapsed);
    handle.inert = collapsed;
    restore.inert = !collapsed;
    opener.setAttribute("aria-expanded", String(open && !collapsed));
    opener.classList.toggle("on", open && !collapsed);
    syncControls();
    if (wasCollapsed && !collapsed && open) { shared.retryFailedGoals?.(); shared.renderTaskPanel?.(); }
  }

  function syncPanel() {
    const wasCollapsed = collapsed;
    collapsed = false;
    updateLayout();
    if (wasCollapsed && !panel.hidden) shared.renderTaskPanel?.();
  }

  function close() {
    if (pinned) store.set(PIN_KEY, preferredPinned = false);
    // Hide the panel through the normal dismissal path before clearing its dock layout.
    shared.dismissTaskPanel();
    opener.focus({ preventScroll: true });
  }

  function focusPinned() {
    const wasCollapsed = collapsed;
    collapsed = false;
    updateLayout();
    if (wasCollapsed && !panel.hidden) shared.renderTaskPanel?.();
    $("[data-task-control=pin]", panel)?.focus({ preventScroll: true });
  }

  function activate(control) {
    switch (control) {
      case "pin":
        if (pinned) { close(); return; }
        if (available < DEFAULT_WIDTH) {
          const hint = $("#tp-pin-hint", panel);
          hint.hidden = false;
          $("[data-task-control=pin]", panel).setAttribute("aria-describedby", hint.id);
          return;
        }
        store.set(PIN_KEY, preferredPinned = true);
        updateLayout();
        return;
      case "collapse":
        collapsed = true;
        updateLayout();
        if (typeof window !== "undefined") window.duomuTime?.syncTimers?.();
        restore.focus({ preventScroll: true });
        return;
      case "close":
        close();
    }
  }

  function resize(next, limit = available) {
    preferredWidth = Math.max(MIN_WIDTH, Math.min(next, limit));
    updateLayout();
    if (!drag) store.set(WIDTH_KEY, preferredWidth);
  }

  handle.addEventListener("pointerdown", (event) => {
    if (event.button !== 0 || drag) return;
    drag = { id: event.pointerId, x: event.clientX, width, preferredWidth };
    handle.setPointerCapture(event.pointerId);
    document.body.setAttribute("data-task-resizing", "");
  });
  handle.addEventListener("pointermove", (event) => {
    if (drag?.id !== event.pointerId) return;
    const delta = drag.x - event.clientX;
    if (delta) resize(Math.round(drag.width + delta));
    else resize(drag.preferredWidth, MAX_WIDTH);
  });
  handle.addEventListener("lostpointercapture", () => {
    if (!drag) return;
    if (preferredWidth !== drag.preferredWidth) store.set(WIDTH_KEY, preferredWidth);
    drag = null;
    document.body.removeAttribute("data-task-resizing");
  });
  handle.addEventListener("dblclick", () => resize(DEFAULT_WIDTH, MAX_WIDTH));
  handle.addEventListener("keydown", (event) => {
    const next = { ArrowLeft: width + KEY_STEP, ArrowRight: width - KEY_STEP, Home: MIN_WIDTH, End: available, Enter: DEFAULT_WIDTH }[event.key];
    if (!Number.isInteger(next)) return;
    event.preventDefault();
    resize(next, event.key === "Enter" ? MAX_WIDTH : available);
  });
  restore.addEventListener("click", focusPinned);

  function restoreSavedPin() {
    if (panel.hidden && canRestore()) shared.toggleTaskPanel(true);
  }

  const head = $(".d-head", view);
  const decided = globalThis.document?.getElementById?.("decided") || null;
  let observedUpdateBar = null;
  function syncLayoutMetrics() {
    const rootStyle = globalThis.document?.documentElement?.style;
    const ub = globalThis.document?.getElementById?.("update-bar") || null;
    if (ub !== observedUpdateBar) {
      if (observedUpdateBar) observer.unobserve?.(observedUpdateBar);
      observedUpdateBar = ub;
      if (observedUpdateBar) observer.observe?.(observedUpdateBar);
    }
    const dec = decided || globalThis.document?.getElementById?.("decided") || null;
    // Measure everything before writing: one write in between costs a second layout.
    const headRect = head?.getBoundingClientRect?.();
    const headHeight = headRect && headRect.height > 0 ? Math.ceil(headRect.height) : 0;
    const ubHeight = ub && !ub.hidden ? Math.ceil(ub.getBoundingClientRect?.().height || 0) : 0;
    const decHeight = dec && !dec.hidden ? Math.ceil(dec.getBoundingClientRect?.().height || 0) : 0;
    let overlayMax = null, lift = 0;
    if (headHeight) {
      const chatTop = chat?.getBoundingClientRect?.().top || 0;
      const topLimit = Math.max(headRect.bottom || 0, chatTop);
      const ptxBar = $("#ptx-bar"), pendingWrap = $("#pending-wrap"), notifyWrap = $("#notify-stash-wrap");
      const ptxAnchor = ptxBar && !ptxBar.hidden ? (ptxBar.querySelector?.(".ptx-bar-note, .ptx-bar-row") || ptxBar) : null;
      const ptxRect = ptxAnchor ? ptxAnchor.getBoundingClientRect?.() : null;
      const pendingRect = pendingWrap && !pendingWrap.hidden ? pendingWrap.getBoundingClientRect?.() : null;
      const notifyRect = notifyWrap && !notifyWrap.hidden ? notifyWrap.getBoundingClientRect?.() : null;
      const ptxVisible = !!(ptxRect && ptxRect.height > 0);
      const pendingVisible = !!(pendingRect && pendingRect.height > 0);
      const notifyVisible = !!(notifyRect && notifyRect.height > 0);
      const landscapeFiltered = !!(
        ptxBar && !ptxBar.hidden && ptxBar.querySelector?.(".ptx-bar-note") &&
        globalThis.matchMedia?.("(min-width: 560px) and (max-width: 1000px) and (max-height: 500px) and (pointer: coarse)")?.matches
      );
      const compTop = composer?.getBoundingClientRect?.().top || 0;
      const baseAnchor = ptxVisible ? ptxRect.top : pendingVisible ? pendingRect.top : compTop;
      const anchorTop = landscapeFiltered && notifyVisible && baseAnchor > 0 ? Math.min(baseAnchor, compTop > 0 ? compTop : notifyRect.top) : baseAnchor;
      if (anchorTop > 0) overlayMax = Math.max(0, Math.floor((anchorTop - 6) - (topLimit + 6)));
      if (ptxVisible && pendingVisible) lift = Math.max(0, Math.ceil(pendingRect.top - ptxRect.top));
    }
    if (headHeight) {
      rootStyle?.setProperty?.("--duomu-head-h", headHeight + "px");
      // On the form that reads them: on the view, every message would inherit
      // them and be restyled whenever the input grows.
      if (overlayMax !== null) composer.style.setProperty("--composer-overlay-max", overlayMax + "px");
      composer.style.setProperty("--pending-list-lift", lift + "px");
    }
    if (ubHeight > 0) rootStyle?.setProperty?.("--update-bar-h", ubHeight + "px");
    else rootStyle?.removeProperty?.("--update-bar-h");
    if (decHeight > 0) rootStyle?.setProperty?.("--decided-h", decHeight + "px");
    else rootStyle?.removeProperty?.("--decided-h");
    globalThis.document?.body?.classList?.toggle?.("has-decided", decHeight > 0);
  }

  // Menus and dialogs are appended to <body> too; only the update bar matters here.
  function onBodyChildren() {
    if ((globalThis.document.getElementById?.("update-bar") || null) !== observedUpdateBar) syncLayoutMetrics();
  }

  function syncSize() {
    syncLayoutMetrics();
    if (panel.hidden) restoreSavedPin();
    else updateLayout();
  }

  const observer = new ResizeObserver(syncSize);
  for (const el of [view, head, $(".crew-strip", view), $("#ha-router-alert"), $("#resource-alert-bar"), $("#super-search"), composer, decided]) if (el) observer.observe(el);
  if (typeof MutationObserver === "function") {
    if (globalThis.document?.body) new MutationObserver(onBodyChildren).observe(globalThis.document.body, { childList: true });
    if (decided) new MutationObserver(() => { syncLayoutMetrics(); shared.mainChatScroll?.reconcileNow(); }).observe(decided, { attributes: true, attributeFilter: ["hidden"] });
  }
  syncLayoutMetrics();
  narrowMQ.addEventListener("change", syncSize);

  const taskDock = { get pinned() { return pinned; }, get collapsed() { return collapsed; }, get pinHTML() { return pinMarkup(); }, canRestore, dockSpace, restoreSavedPin, controlsHTML, pinHintHTML, syncControls, syncPanel, focusPinned, activate };
});
