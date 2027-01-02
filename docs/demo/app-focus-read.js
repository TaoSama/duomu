// Main chat text-only focus-read mode: collapses usage row, topic bar, pinned/waiting
// trays and composer box from the composer's top-right edge, restoring from the
// lower-right corner while keeping drafts, alerts, Back/Esc order and scroll position.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get focusRead() { return api; },
  };

  const view = (0, shared.$)("#v-duomu");
  const composer = (0, shared.$)("#super-composer");
  const cbox = composer?.querySelector?.(".cbox") || null;
  const input = (0, shared.$)("#super-input");
  if (!view || !composer || !cbox) {
    var api = {
      get active() { return false; },
      enter() {},
      exit() {},
      toggle() {},
      sync() {},
    };
    return;
  }

  const tx = (key, fallback, vars) => {
    const out = globalThis.DuomuI18n?.t?.(key, vars);
    if (out != null && out !== key) return out;
    return vars ? String(fallback).replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : fallback;
  };
  const iconSVG = (name) => (typeof shared.ico === "function" ? shared.ico(name) : globalThis.duomuIcons?.svg?.(name) || "");

  let active = false;
  let baselineIds = new Set();

  // Mount collapse button right after .composer-editor (before .cbar) so landscape
  // resting flex flow naturally places it inline between textarea and .cbar.
  let collapseBtn = document.getElementById("focus-composer-btn");
  if (!collapseBtn) {
    collapseBtn = document.createElement("button");
    collapseBtn.type = "button";
    collapseBtn.id = "focus-composer-btn";
    collapseBtn.className = "icon-btn focus-read-collapse";
    collapseBtn.setAttribute("data-i18n-tip", "chat.focusReadEnter");
    collapseBtn.setAttribute("data-i18n-aria", "chat.focusReadEnter");
    collapseBtn.setAttribute("aria-pressed", "false");
    collapseBtn.innerHTML = iconSVG("panel-bottom-close");
    const editor = cbox.querySelector(".composer-editor");
    if (editor && editor.parentElement === cbox) editor.after(collapseBtn);
    else cbox.append(collapseBtn);
  }

  // Mount lower-right restore button inside #super-composer beside #super-jump so it
  // inherits safe-area bottom, mobile 5-tab boundary, and docked task panel reserve.
  let restoreBtn = document.getElementById("focus-restore-btn");
  if (!restoreBtn) {
    restoreBtn = document.createElement("button");
    restoreBtn.type = "button";
    restoreBtn.id = "focus-restore-btn";
    restoreBtn.className = "focus-read-restore";
    restoreBtn.hidden = true;
    restoreBtn.innerHTML = `${iconSVG("panel-bottom-open")}<span class="focus-read-badge" id="focus-restore-badge" aria-hidden="true" hidden></span>`;
    const jump = document.getElementById("super-jump");
    if (jump && jump.parentElement === composer) jump.after(restoreBtn);
    else composer.prepend(restoreBtn);
  }
  const badge = restoreBtn.querySelector("#focus-restore-badge");

  function setTipAndAria(el, label) {
    if (!el) return;
    if (el.dataset) {
      if (el.dataset.tip !== label) el.dataset.tip = label;
    } else if (el.getAttribute?.("data-tip") !== label) {
      el.setAttribute?.("data-tip", label);
    }
    if (el.hasAttribute?.("title")) el.removeAttribute("title");
    if (el.getAttribute?.("aria-label") !== label) el.setAttribute?.("aria-label", label);
  }

  function hasDraft() {
    if (input?.value?.trim()) return true;
    for (const sel of ["#re-draft", "#opt-link-bar", ".files", ".pastes", ".qd"]) {
      const el = cbox.querySelector(sel);
      if (el && !el.hidden && (sel !== ".files" && sel !== ".pastes" || el.childElementCount > 0)) return true;
    }
    return false;
  }

  function computeStatus() {
    const offlineFailed = Array.isArray(shared.sup?.offline_receipts) ? shared.sup.offline_receipts.length : 0;
    const pendingFailed = Array.isArray(shared.pendingSays)
      ? shared.pendingSays.filter((m) => m?.receipt?.state === "failed" || m?.receipt?.state === "unknown").length
      : 0;
    const banner = (0, shared.$)("#receipt-banner");
    const bannerFailed = !!(banner && !banner.hidden && banner.childElementCount > 0);
    const failCount = offlineFailed + pendingFailed || (bannerFailed ? 1 : 0);

    const pend = typeof shared.activePending === "function" ? shared.activePending().length : 0;
    const paneReplies = typeof shared.panePrompts === "function" ? shared.panePrompts().length : 0;
    const inboxReplies = typeof shared.inboxPendingItems === "function" ? shared.inboxPendingItems().length : 0;
    const waitCount = pend + paneReplies + inboxReplies;

    const entries = typeof shared.chatEntries === "function" ? shared.chatEntries() : (shared.sup?.entries || []);
    let arrived = 0;
    if (active) {
      for (const e of entries) {
        if (!e || e.removed || e.receipt?.state === "removed" || e.role === "user") continue;
        const key = e.id || e.client_id || "";
        if (key && !baselineIds.has(key)) arrived++;
      }
    }
    const unread = shared.superRead?.unread
      ? (shared.superRead.waterline?.(entries)?.unread ?? shared.superRead.unread)
      : 0;
    const newCount = active ? Math.max(arrived, unread) : 0;

    return { failCount, waitCount, newCount, draft: hasDraft() };
  }

  function syncLabelsAndBadge() {
    setTipAndAria(collapseBtn, tx("chat.focusReadEnter", "收起输入区（专注阅读）"));
    collapseBtn.setAttribute("aria-pressed", String(active));
    restoreBtn.hidden = !active;

    const baseExit = tx("chat.focusReadExit", "展开输入区");
    if (!active) {
      restoreBtn.removeAttribute("data-alert");
      if (badge) {
        badge.hidden = true;
        badge.textContent = "";
        badge.className = "focus-read-badge";
      }
      setTipAndAria(restoreBtn, baseExit);
      return;
    }

    const { failCount, waitCount, newCount, draft } = computeStatus();
    let kind = "";
    let countText = "";
    let detail = "";
    if (failCount > 0) {
      kind = "fail";
      detail = tx("chat.focusReadFail", "有发送失败的消息");
    } else if (waitCount > 0) {
      kind = "wait";
      countText = waitCount > 99 ? "99+" : String(waitCount);
      detail = tx("chat.focusReadWait", "{n} 项待处理", { n: countText });
    } else if (newCount > 0) {
      kind = "new";
      countText = newCount > 99 ? "99+" : String(newCount);
      detail = tx("chat.focusReadNew", "{n} 条新消息", { n: countText });
    } else if (draft) {
      kind = "draft";
      detail = tx("chat.focusReadDraft", "有未发送草稿");
    }

    if (kind) restoreBtn.dataset.alert = kind;
    else restoreBtn.removeAttribute("data-alert");

    if (badge) {
      badge.hidden = !kind;
      badge.textContent = countText;
      badge.className = kind ? `focus-read-badge is-${kind}` : "focus-read-badge";
    }
    const label = detail ? tx("chat.focusReadAria", "{action}（{detail}）", { action: baseExit, detail }) : baseExit;
    setTipAndAria(restoreBtn, label);
  }

  function snapshotEntries() {
    baselineIds = new Set();
    const entries = typeof shared.chatEntries === "function" ? shared.chatEntries() : (shared.sup?.entries || []);
    for (const e of entries) {
      const key = e?.id || e?.client_id || "";
      if (key) baselineIds.add(key);
    }
  }

  function hasHigherOverlay() {
    if (document.querySelector("dialog[open]")) return true;
    if (document.body.classList.contains("mob-drawer-open")) return true;
    const app = (0, shared.$)("#app");
    if (app?.classList.contains("has-file") || app?.classList.contains("has-run")) return true;
    const search = (0, shared.$)("#super-search");
    if (search?.open) return true;
    const taskPanel = (0, shared.$)("#task-panel");
    if (taskPanel && !taskPanel.hidden && !shared.taskDock?.pinned) return true;
    if (shared.hdrStatus?.openId || shared.hdrStatus?.pinnedId) return true;
    if (shared.attachOpen || shared.pickOpen) return true;
    for (const sel of [".menu:not([hidden])", ".ctx-menu:not([hidden])", ".qt-menu:not([hidden])", ".pick-pop:not([hidden])", "#attach-pop:not([hidden])", ".bm-pop:not([hidden])"]) {
      if (document.querySelector(sel)) return true;
    }
    return false;
  }

  function setActive(next, { reason = "toggle", focus = false, fromHistory = false } = {}) {
    const want = Boolean(next);
    if (want && shared.view !== "collie") return;
    if (want === active) {
      if (!want && !fromHistory) shared.syncBackLayer?.(restoreBtn, false);
      syncLabelsAndBadge();
      return;
    }

    const scrollCtrl = shared.mainChatScroll;
    const preserveScroll = shared.view === "collie" && !view.hidden && reason !== "leave";
    const snap = preserveScroll ? scrollCtrl?.captureSnapshot?.({ allowBottom: true }) : null;

    active = want;
    if (want) {
      snapshotEntries();
      // Dismiss open composer popovers and on-screen keyboard before hiding composer.
      shared.topicRuntime?.closeBar?.();
      if (shared.pendingOpen) {
        shared.pendingOpen = false;
        shared.renderPendingBar?.({ jump: false });
      }
      if (shared.hdrStatus?.openId || shared.hdrStatus?.pinnedId) shared.closeHeaderStatus?.();
      shared.closeAttach?.();
      if (document.activeElement && composer.contains(document.activeElement)) {
        document.activeElement.blur?.();
      }
      composer.classList.remove("is-writing");
    } else {
      baselineIds.clear();
    }

    view.classList.toggle("is-focus-read", active);
    syncLabelsAndBadge();

    if (want) {
      shared.syncBackLayer?.(restoreBtn, true, () => setActive(false, { reason: "back", fromHistory: true }));
    } else if (!fromHistory) {
      shared.syncBackLayer?.(restoreBtn, false);
    }

    if (preserveScroll && snap) {
      scrollCtrl.restoreSnapshot(snap);
      scrollCtrl.reconcileNow?.();
    }

    shared.refreshMainRail?.();
    shared.updateSuperJump?.();
    shared.syncToastPos?.();
    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(() => {
        if (preserveScroll && snap && shared.view === "collie" && !view.hidden) {
          scrollCtrl.reconcileNow?.();
        }
        shared.refreshMainRail?.();
        shared.updateSuperJump?.();
        shared.syncToastPos?.();
      });
    }

    if (!want && focus) {
      collapseBtn.focus?.({ preventScroll: true });
    }
  }

  collapseBtn.addEventListener("click", (ev) => {
    ev.preventDefault();
    setActive(true, { reason: "button" });
  });
  restoreBtn.addEventListener("click", (ev) => {
    ev.preventDefault();
    setActive(false, { reason: "button", focus: false });
  });

  // Capture-phase Escape leaves focus-read mode first once no higher overlay is open.
  document.addEventListener("keydown", (ev) => {
    if (!active || ev.key !== "Escape" || ev.defaultPrevented || shared.view !== "collie" || shared.composing?.(ev)) return;
    if (hasHigherOverlay()) return;
    ev.preventDefault();
    ev.stopPropagation();
    setActive(false, { reason: "esc", focus: true });
  }, true);

  input?.addEventListener("input", () => {
    if (active) syncLabelsAndBadge();
  });
  globalThis.DuomuI18n?.onChange?.(syncLabelsAndBadge);

  syncLabelsAndBadge();

  var api = {
    get active() { return active; },
    enter(opts) { setActive(true, opts); },
    exit(opts) { setActive(false, opts); },
    toggle(opts) { setActive(!active, opts); },
    sync: syncLabelsAndBadge,
  };
});
