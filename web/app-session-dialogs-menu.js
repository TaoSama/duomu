duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get busy() { return busy; },
    get ask() { return ask; },
    get deleteArchivedSession() { return deleteArchivedSession; },
    get CTX_ICONS() { return CTX_ICONS; },
    get closeCtx() { return closeCtx; },
    get sessionPath() { return sessionPath; },
    get readRow() { return readRow; },
    get archiveProjectSessions() { return archiveProjectSessions; },
    get pinRow() { return pinRow; },
  };

  // ───────────────────────────── the app's own confirm and prompt
  // ask() resolves true (or the text typed, when given a value to edit) on
  // OK, null when cancelled; warn colours OK for what can't be taken back.
  const askDlg = (0, shared.$)("#ask");
  // askEnd answers the ask on screen; replacing it answers the old one null.
  let askEnd = null;
  // A button working on what it was clicked for: a spinner, no second click (app.css .btn[aria-busy]).
  function busy(b, on = true, label) {
    if (!b) return;
    if (on) b.setAttribute("aria-busy", "true"); else b.removeAttribute("aria-busy");
    if (label) b.textContent = label;
  }
  function ask({ title, text = "", value, ok = globalThis.DuomuI18n?.t("common.ok") ?? "确定", alt = "", warn = false, altWarn = false, compact = false }) {
    askEnd?.("");
    if (askDlg.open) askDlg.close("");
    shared.resetSheetEdits?.(askDlg);
    (0, shared.$)("#ask-title").textContent = title;
    (0, shared.$)("#ask-text").textContent = text;
    (0, shared.$)("#ask-text").hidden = !text;
    const input = (0, shared.$)("#ask-input"), okBtn = (0, shared.$)("#ask-ok"), altBtn = (0, shared.$)("#ask-alt");
    (0, shared.$)("#ask-field").hidden = value === undefined;
    input.value = value ?? "";
    okBtn.textContent = ok;
    okBtn.classList.toggle("warn", warn);
    if (altBtn) {
      altBtn.textContent = alt;
      altBtn.hidden = !alt;
      altBtn.classList.toggle("danger", !!alt && altWarn);
    }
    askDlg.classList.toggle("ask-compact", compact);
    askDlg.classList.toggle("ask-choice", !!alt);
    askDlg.returnValue = "";
    askDlg.showModal();
    if (value === undefined) okBtn.focus(); else { input.focus(); input.select(); }
    return new Promise((resolve) => askEnd = (rv) => {
      askEnd = null;
      if (alt) return resolve(rv === "ok" || rv === "alt" ? rv : null);
      resolve(rv !== "ok" ? null : value === undefined ? true : input.value);
    });
  }
  // A close queued by replacing an ask arrives once the new one is open: not its answer.
  function clearClosedAsk() {
    if (askDlg.open) return;
    (0, shared.$)("#ask-title").textContent = "";
    (0, shared.$)("#ask-text").textContent = "";
    (0, shared.$)("#ask-text").hidden = true;
    (0, shared.$)("#ask-ok").textContent = globalThis.DuomuI18n?.t("common.ok") ?? "确定";
    const altBtn = (0, shared.$)("#ask-alt");
    if (altBtn) {
      altBtn.textContent = "";
      altBtn.hidden = true;
      altBtn.classList.remove("danger", "warn");
    }
  }
  askDlg.addEventListener("close", () => { if (!askDlg.open) { askDlg.classList.remove("ask-compact", "ask-choice"); clearClosedAsk(); askEnd?.(askDlg.returnValue); } });
  askDlg.addEventListener("click", (e) => { if (e.target.closest("[data-ask-cancel]") || e.target === askDlg) askDlg.close(""); });
  // Enter that picks an input-method word must not submit.
  (0, shared.$)("#ask-input").addEventListener("keydown", (e) => { if (e.key === "Enter" && (0, shared.composing)(e)) e.preventDefault(); });

  let archiveDeleteDialog;
  function deleteArchivedSession(row, trigger) {
    archiveDeleteDialog ??= duomuArchiveDelete({ api:shared.api, ask, busy, esc:shared.esc, machineName:shared.machineName, kindLabels: shared.AGENT_LABEL,
      deleted({ id, session, kind, machine }) {
        shared.sessionListsVersion++;
        const key = (0, shared.markKey)(machine, kind, session);
        let closeCurrent = shared.extCur === "h:" + id;
        if (key) {
          const matches = (row) => (0, shared.markKey)(row.machine, row.kind, row.session) === key;
          closeCurrent ||= shared.ext.some((row) => row.id === shared.extCur && matches(row))
            || shared.hist.some((row) => "h:" + row.id === shared.extCur && matches(row));
          shared.ext = shared.ext.filter((row) => !matches(row));
          shared.hist = shared.hist.filter((row) => !matches(row));
        }
        const page = shared.lifecycle.archived;
        page.changeGen = (page.changeGen || 0) + 1;
        page.request?.abort();
        page.request = null;
        page.refreshRequest?.abort();
        page.refreshRequest = null;
        page.moreRequest?.abort();
        page.moreRequest = null;
        shared.lifecycleCounts.request?.abort();
        shared.lifecycleCounts.request = null;
        page.rows = page.rows.filter((h) => h.id !== id);
        if (closeCurrent) location.hash = (0, shared.narrow)() ? "#/" : duomuMainRoute.home;
        (0, shared.loadVisibleLifecycle)();
        (0, shared.renderSessions)();
      },
      async remaining() {
        shared.sideKind = "";
        shared.store.set("sideKind", shared.sideKind);
        await (0, shared.loadLifecycle)("archived");
        (0, shared.$)('[data-fold="status:archived"]')?.scrollIntoView({ block: "nearest" });
      },
      focus(row) {
        const item = row && (0, shared.$$)("#side-groups .item[data-row]").find((el) => el.dataset.row === row.id);
        (item || (0, shared.$)('[data-fold="status:archived"] summary'))?.focus();
      },
    });
    return archiveDeleteDialog(row, trigger);
  }

  // ───────────────────────────── a session's menu
  // Right-click a session or project (or hold on touch / Shift+F10):
  // project row opens Entry B (config / pin / archive); session row adds
  // "Project config" above archive when belonging to a real project.
  const ctxPop = document.createElement("div");
  ctxPop.id = "ctx-pop";
  ctxPop.className = "pick-pop ctx-menu"; ctxPop.hidden = true; ctxPop.setAttribute("role", "menu");
  const ctxBack = document.createElement("div");
  ctxBack.id = "ctx-back";
  ctxBack.className = "pick-back"; ctxBack.hidden = true;
  document.body.append(ctxBack, ctxPop);
  let ctxRow = null;
  let ctxMode = "";
  let ctxProjKey = "";
  let ctxCoords = { x: 0, y: 0 };
  let ctxReturnSelector = "";
  const escAttrSel = (s) => (typeof CSS !== "undefined" && typeof CSS.escape === "function")
    ? CSS.escape(s)
    : String(s ?? "").replace(/\\/g, "\\\\").replace(/"/g, '\\"').replace(/\n/g, "\\a ");
  const projSummarySel = (key) => `details.group.proj[data-fold="${escAttrSel("p:" + key)}"] > summary`;
  const rowItemSel = (id) => `#side-groups .item[data-row="${escAttrSel(id)}"]`;
  const CTX_ICONS = {
    rename: '<svg viewBox="0 0 24 24"><path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg>',
    unread: '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="8"/></svg>',
    read: '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="8"/><path d="M8.5 12.5l2.5 2.5 4.5-5"/></svg>',
    copy: '<svg viewBox="0 0 24 24"><rect x="8" y="8" width="12" height="12" rx="2.5"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>',
    pin: shared.ICON_PIN,
    "project-config": shared.ico("sliders-horizontal"),
    archive: '<svg viewBox="0 0 24 24"><rect x="3.5" y="4.5" width="17" height="4.5" rx="1.5"/><path d="M5 9v9a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V9M10 13h4"/></svg>',
    delete: '<svg viewBox="0 0 24 24"><path d="M3 6h18m-2 0v14a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6m3 0V4a1 1 0 0 1 1-1h6a1 1 0 0 1 1 1v2m-6 4v7m4-7v7"/></svg>',
    close: '<svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg>',
  };
  // A running Claude Code renames itself by its /rename; the others by their own API.
  const typesRename = (r) => r.src === "pane" && r.kind === "claude";
  function positionCtx(x, y, returnSel, focusIdx = 0) {
    // A phone gets it in the middle, as the app's confirm; a mouse, at the
    // pointer; an unfolded phone, beside the row that was held.
    const center = (0, shared.narrow)();
    ctxPop.classList.toggle("center", center);
    ctxBack.hidden = !center;
    ctxPop.hidden = false;
    if (center) {
      ctxPop.style.cssText = "";
    } else {
      ctxPop.style.cssText = "";
      ctxPop.style.minWidth = ctxMode === "project" ? "224px" : "200px";
      let px = x, py = y;
      const held = returnSel && shared.touchMQ.matches ? document.querySelector(returnSel)?.getBoundingClientRect() : null;
      if (held && (held.width || held.height)) { px = held.right - 4; py = held.top; }
      else if (!px && !py && returnSel) {
        const anchor = document.querySelector(returnSel)?.getBoundingClientRect();
        if (anchor) { px = anchor.left + 16; py = anchor.bottom + 4; }
      }
      const w = ctxPop.offsetWidth, h = ctxPop.offsetHeight;
      ctxPop.style.left = Math.round(Math.min(Math.max(8, px), innerWidth - w - 8)) + "px";
      ctxPop.style.top = Math.round(Math.min(Math.max(8, py), innerHeight - h - 8)) + "px";
    }
    const btns = [...ctxPop.querySelectorAll(".po:not([disabled])")];
    btns[Math.min(focusIdx, Math.max(0, btns.length - 1))]?.focus({ preventScroll: true });
  }
  function openCtx(row, x, y, returnSel = rowItemSel(row.id), focusIdx = 0) {
    if ((0, shared.offlineReadOnly)(row)) return;
    (0, shared.closePick)();
    (0, shared.closeAttach)();
    shared.closeProjMore?.(false);
    ctxMode = "session";
    ctxRow = row;
    ctxProjKey = "";
    ctxCoords = { x, y };
    ctxReturnSelector = returnSel || "";
    ctxPop.setAttribute("aria-label", globalThis.DuomuI18n?.t("ctx.menuLabel") ?? "会话操作菜单");
    const unread = !!row.mark?.unread || (row.src === "pane" && row.status === "done");
    const archived = (0, shared.isDuomuArchived)(row) || (0, shared.isArchivedHistory)(row.lifecycle);
    const items = row.term ? [["close", globalThis.DuomuI18n?.t("common.close") ?? "关闭", false]]
      : row.lifecycle?.native_at && !row.lifecycle.archived_at ? [["copy", globalThis.DuomuI18n?.t("ctx.copySessionId") ?? "复制对话 ID", false]]
      : [
      ["rename", globalThis.DuomuI18n?.t("ctx.rename") ?? "重命名", !typesRename(row) && !row.session],
      ...(row.lifecycle ? [] : [[unread ? "read" : "unread", unread ? (globalThis.DuomuI18n?.t("ctx.markRead") ?? "标记为已读") : (globalThis.DuomuI18n?.t("ctx.markUnread") ?? "标记为未读"), unread ? (!row.key && !(row.src === "pane" && row.status === "done")) : !row.key]]),
      ["copy", globalThis.DuomuI18n?.t("ctx.copySessionId") ?? "复制对话 ID", !row.session],
      ...(archived || row.lifecycle ? [] : [["pin", row.pinned ? (globalThis.DuomuI18n?.t("side.unpin") ?? "取消置顶") : (globalThis.DuomuI18n?.t("side.pin") ?? "置顶"), !row.key]]),
      ["archive", archived ? (globalThis.DuomuI18n?.t("side.unarchive") ?? "取消归档") : (globalThis.DuomuI18n?.t("side.archive") ?? "归档"), !row.key || (!!row.lifecycle?.native_at && !row.lifecycle.archived_at)],
    ];
    if ((0, shared.isArchivedHistory)(row.lifecycle)) items.push(["delete", globalThis.DuomuI18n?.t("common.delete") ?? "删除", false]);
    if (!row.term) {
      const projRoot = typeof shared.repoOf === "function" ? shared.repoOf(row.projectPath || row.projectDir || row.cwd) : "";
      const projName = projRoot && typeof shared.base === "function" ? shared.base(projRoot) : "";
      const projCwd = projRoot && typeof shared.tilde === "function" ? shared.tilde(projRoot) : projRoot;
      if (projName) {
        const cfgEntry = ["project-config", globalThis.DuomuI18n?.t("side.projectConfig") ?? "项目配置", false, { badge: projName, cwd: projCwd }];
        const archIdx = items.findIndex(([act]) => act === "archive");
        if (archIdx >= 0) items.splice(archIdx, 0, ["sep"], cfgEntry, ["sep"]);
        else items.push(["sep"], cfgEntry);
      }
    }
    ctxPop.innerHTML = `<div class="ph"><div class="dir-pop-head-row"><span>${(0, shared.esc)(row.term || row.name)}</span></div></div>` + items.map((entry) => {
      if (entry[0] === "sep") return '<hr class="pop-sep" role="separator">';
      const [act, label, off, extra] = entry;
      const danger = act === "close" || act === "delete" || (act === "archive" && !archived && archiveClosesPane(row));
      const badge = extra?.badge ? `<span class="opt-badge">${(0, shared.esc)(extra.badge)}</span>` : "";
      const dataExtra = act === "project-config"
        ? ` data-ctx-proj-name="${(0, shared.esc)(extra.badge)}" data-ctx-proj-cwd="${(0, shared.esc)(extra.cwd || "")}"`
        : "";
      return `<button type="button" class="po${danger ? " danger" : ""}" role="menuitem" data-ctx="${act}"${dataExtra} ${off ? "disabled" : ""}><span class="pi">${CTX_ICONS[act]}</span><span class="pl"><span>${(0, shared.esc)(label)}</span></span>${badge}</button>`;
    }).join("");
    positionCtx(x, y, ctxReturnSelector, focusIdx);
    (0, shared.trackOverlay)(ctxPop, () => openCtx(row, x, y, ctxReturnSelector), () => closeCtx(false));
  }
  function openProjectCtx(projKey, x, y, returnSel = projSummarySel(projKey), focusIdx = 0) {
    const meta = shared.projectMeta?.(projKey);
    if (!meta || typeof shared.buildProjectMenuHTML !== "function") return;
    (0, shared.closePick)();
    (0, shared.closeAttach)();
    shared.closeProjMore?.(false);
    ctxMode = "project";
    ctxRow = null;
    ctxProjKey = projKey;
    ctxCoords = { x, y };
    ctxReturnSelector = returnSel || "";
    ctxPop.setAttribute("aria-label", globalThis.DuomuI18n?.t("ctx.projectMenuLabel") ?? "项目操作菜单");
    ctxPop.innerHTML = shared.buildProjectMenuHTML(meta, { prefix: "ctx", showHandle: false });
    positionCtx(x, y, ctxReturnSelector, focusIdx);
    (0, shared.trackOverlay)(ctxPop, () => openProjectCtx(projKey, x, y, ctxReturnSelector), () => closeCtx(false));
  }
  function closeCtx(restoreFocus = false) {
    const retSel = ctxReturnSelector;
    ctxPop.hidden = true;
    ctxBack.hidden = true;
    ctxPop.classList.remove("center");
    ctxPop.innerHTML = "";
    ctxPop.removeAttribute("aria-label");
    ctxRow = null;
    ctxMode = "";
    ctxProjKey = "";
    ctxReturnSelector = "";
    (0, shared.untrackOverlay)(ctxPop);
    if (restoreFocus && retSel) {
      document.querySelector(retSel)?.focus({ preventScroll: true });
    }
  }
  const sideBox = (0, shared.$)("#side-groups");
  const projSummaryFromTarget = (target) => {
    if (target.closest?.(".proj-act-btn, [data-row-act]")) return null;
    return target.closest?.('details.group.proj[data-fold^="p:"] > summary') || null;
  };
  const projKeyOfSummary = (sum) => {
    const fold = sum?.closest("details.group.proj")?.dataset?.fold || "";
    return fold.startsWith("p:") ? fold.slice(2) : "";
  };
  // Holding a session or project on a touch screen opens the menu too (iOS sends
  // no contextmenu for a link/summary); the tap that ends the hold doesn't open
  // or fold it.
  const HOLD_MS = 500, HOLD_SLOP = 10;
  let hold = null;
  const dropHold = () => { if (hold) clearTimeout(hold.t); };
  sideBox.addEventListener("contextmenu", (e) => {
    const itemEl = e.target.closest(".item[data-row]");
    if (itemEl) {
      const row = shared.sideByRow.get(itemEl.dataset.row);
      if (!row) return;
      e.preventDefault();
      dropHold();
      if (hold) hold.fired = true;
      openCtx(row, e.clientX, e.clientY, rowItemSel(row.id));
      return;
    }
    const sum = projSummaryFromTarget(e.target);
    if (sum) {
      const key = projKeyOfSummary(sum);
      if (!key || !shared.projectMeta?.(key)) return;
      e.preventDefault();
      dropHold();
      if (hold) hold.fired = true;
      openProjectCtx(key, e.clientX, e.clientY, projSummarySel(key));
    }
  });
  sideBox.addEventListener("keydown", (e) => {
    if (e.key !== "ContextMenu" && !(e.shiftKey && e.key === "F10")) return;
    const itemEl = e.target.closest?.(".item[data-row]");
    if (itemEl) {
      const row = shared.sideByRow.get(itemEl.dataset.row);
      if (!row) return;
      e.preventDefault();
      openCtx(row, 0, 0, rowItemSel(row.id));
      return;
    }
    const sum = projSummaryFromTarget(e.target);
    if (sum) {
      const key = projKeyOfSummary(sum);
      if (!key || !shared.projectMeta?.(key)) return;
      e.preventDefault();
      openProjectCtx(key, 0, 0, projSummarySel(key));
    }
  });
  sideBox.addEventListener("pointerdown", (e) => {
    hold = null;
    if (e.pointerType !== "touch") return;
    if (e.target.closest?.(".proj-act-btn, [data-row-act]")) return;
    const itemEl = e.target.closest(".item[data-row]");
    const sum = itemEl ? null : projSummaryFromTarget(e.target);
    if (!itemEl && !sum) return;
    const h = hold = { x: e.clientX, y: e.clientY, fired: false };
    // Lifting the finger after the menu opened would send compatibility mouse
    // events that close it again, open the row, fold the project, or pick the
    // menu item under the finger; cancel them on the initial touch target.
    e.target.addEventListener("touchend", (te) => {
      if (!h.fired) return;
      te.preventDefault();
      if (hold === h) hold = null;
    }, { once: true, passive: false });
    hold.t = setTimeout(() => {
      if (!hold || hold !== h) return;
      if (itemEl) {
        const row = shared.sideByRow.get(itemEl.dataset.row);
        if (!row) return;
        h.fired = true;
        if (!shared.view) { shared.lastSideRow = row.id; (0, shared.renderSessions)(); }
        openCtx(row, h.x, h.y, rowItemSel(row.id));
      } else if (sum) {
        const key = projKeyOfSummary(sum);
        if (!key || !shared.projectMeta?.(key)) return;
        h.fired = true;
        openProjectCtx(key, h.x, h.y, projSummarySel(key));
      }
    }, HOLD_MS);
  });
  sideBox.addEventListener("pointermove", (e) => {
    if (hold && !hold.fired && Math.hypot(e.clientX - hold.x, e.clientY - hold.y) > HOLD_SLOP) { dropHold(); hold = null; }
  });
  sideBox.addEventListener("pointerup", dropHold);
  sideBox.addEventListener("pointercancel", () => { dropHold(); hold = null; });
  sideBox.addEventListener("click", (e) => {
    const actBtn = e.target.closest("[data-row-act]");
    if (actBtn) {
      e.preventDefault();
      e.stopPropagation();
      const row = shared.sideByRow.get(actBtn.dataset.row);
      if (row) {
        if (actBtn.dataset.rowAct === "read") {
          markRowRead(row).catch((err) => (0, shared.toast)(err.message, "attn"));
        } else {
          const p = actBtn.dataset.rowAct === "pin" ? pinRow(row, !row.pinned)
            : row.lifecycle?.archived_at ? (0, shared.unarchiveLifecycle)(row.lifecycle) : archiveRow(row, !(0, shared.isDuomuArchived)(row));
          p.catch((err) => (0, shared.toast)(err.message, "attn"));
        }
      }
      hold = null;
      return;
    }
    if (hold?.fired) { e.preventDefault(); e.stopPropagation(); }
    hold = null;
  }, true);
  ctxBack.addEventListener("click", () => closeCtx(true));
  document.addEventListener("mousedown", (e) => { if (!ctxPop.hidden && !ctxPop.contains(e.target)) closeCtx(false); });
  ctxPop.addEventListener("keydown", (e) => {
    if (ctxPop.hidden) return;
    const btns = [...ctxPop.querySelectorAll(".po:not([disabled])")];
    if (!btns.length) return;
    const idx = btns.indexOf(document.activeElement);
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      closeCtx(true);
    } else if (e.key === "ArrowDown") {
      e.preventDefault();
      btns[(idx + 1 + btns.length) % btns.length].focus({ preventScroll: true });
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      btns[(idx - 1 + btns.length) % btns.length].focus({ preventScroll: true });
    } else if (e.key === "Home") {
      e.preventDefault();
      btns[0].focus({ preventScroll: true });
    } else if (e.key === "End") {
      e.preventDefault();
      btns[btns.length - 1].focus({ preventScroll: true });
    } else if (e.key === "Tab") {
      closeCtx(false);
    }
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !ctxPop.hidden) {
      e.preventDefault();
      e.stopPropagation();
      closeCtx(true);
    }
  });
  addEventListener("resize", () => { if (!ctxPop.hidden) closeCtx(false); });
  globalThis.DuomuI18n?.onChange?.(() => {
    clearClosedAsk();
    if (ctxPop.hidden) {
      ctxPop.innerHTML = "";
      ctxPop.removeAttribute("aria-label");
      return;
    }
    const btns = [...ctxPop.querySelectorAll(".po:not([disabled])")];
    const focusIdx = Math.max(0, btns.indexOf(document.activeElement));
    if (ctxMode === "project" && ctxProjKey) openProjectCtx(ctxProjKey, ctxCoords.x, ctxCoords.y, ctxReturnSelector, focusIdx);
    else if (ctxMode === "session" && ctxRow) openCtx(ctxRow, ctxCoords.x, ctxCoords.y, ctxReturnSelector, focusIdx);
  });
  ctxPop.addEventListener("click", async (e) => {
    const projBtn = e.target.closest("[data-ctx-proj]");
    if (projBtn && ctxMode === "project") {
      const act = projBtn.dataset.ctxProj;
      const key = projBtn.dataset.projKey || ctxProjKey;
      const retSel = ctxReturnSelector || projSummarySel(key);
      const meta = shared.projectMeta?.(key);
      closeCtx(false);
      if (!meta) return;
      if (act === "config") {
        void shared.openScopeSheet?.("project:" + meta.scopeName.toLowerCase(), retSel, { cwd: meta.cwd });
        return;
      }
      if (act === "pin") {
        shared.toggleProjectPin?.(key);
        (0, shared.renderSessions)();
        requestAnimationFrame(() => document.querySelector(retSel)?.focus({ preventScroll: true }));
        return;
      }
      if (act === "archive") {
        if (meta.offlineName) {
          (0, shared.toast)(globalThis.DuomuI18n?.t("side.offlineReadOnly", { name: meta.offlineName }) ?? `${meta.offlineName} 离线，这里是上次的缓存，上线后才能操作`);
          requestAnimationFrame(() => document.querySelector(retSel)?.focus({ preventScroll: true }));
          return;
        }
        try {
          await shared.archiveProject?.(key, document.querySelector(retSel));
        } catch (err) {
          (0, shared.toast)(err.message, "attn");
        } finally {
          requestAnimationFrame(() => {
            (document.querySelector(retSel) || document.querySelector("#side-search-input"))?.focus({ preventScroll: true });
          });
        }
      }
      return;
    }
    const b = e.target.closest("[data-ctx]");
    if (!b || !ctxRow) return;
    const row = ctxRow, act = b.dataset.ctx, retSel = ctxReturnSelector || rowItemSel(row.id);
    const projName = b.dataset.ctxProjName || "";
    const projCwd = b.dataset.ctxProjCwd || "";
    closeCtx(false);
    if (act === "project-config" && projName) {
      void shared.openScopeSheet?.("project:" + projName.toLowerCase(), retSel, { cwd: projCwd });
      return;
    }
    if ((0, shared.offlineReadOnly)(shared.sideByRow.get(row.id) || row)) return;
    try { await ctxAct(row, act); } catch (err) { (0, shared.toast)(err.message, "attn", err.toastOpts); }
  });
  // The session's id with its computer (and hub), so the request goes there.
  const sessionPath = (r) => {
    const [m, hub] = (0, shared.machineParts)(r.machine);
    return encodeURIComponent(r.session + (m ? "@" + m : "") + (hub ? "!" + hub : ""));
  };
  async function ctxAct(r, act) {
    if (act === "delete") return deleteArchivedSession(r);
    if (act === "archive" && r.lifecycle?.archived_at) return (0, shared.unarchiveLifecycle)(r.lifecycle);
    if (act === "copy") { await (0, shared.copy)(r.session); (0, shared.toast)(globalThis.DuomuI18n?.t("ctx.copied", { id: r.session }) ?? ("已复制 " + r.session)); }
    else if (act === "read") return readRow(r);
    else if (act === "unread") await (0, shared.setMark)(r.key, { unread: true });
    else if (act === "rename") await renameRow(r);
    else if (act === "pin") await pinRow(r, !r.pinned);
    else if (act === "archive") await archiveRow(r, !(0, shared.isDuomuArchived)(r));
    else if (act === "close") await closeTerm(r);
  }
  async function renameRow(r) {
    const name = (await ask({ title: globalThis.DuomuI18n?.t("ctx.rename") ?? "重命名", value: r.name, ok: globalThis.DuomuI18n?.t("ctx.renameOk") ?? "改名" }))?.replace(/\s+/g, " ").trim();
    if (!name || name === r.name) return;
    if (typesRename(r)) {
      // Typed into it: only while it waits for you, not mid-task or on a question.
      if (!["idle", "done"].includes(r.status)) throw new Error(globalThis.DuomuI18n?.t("ctx.renameBusy") ?? "它正在干活或在等你确认：等它停下来再改名");
      await (0, shared.postPaneChecked)(r.id, (0, shared.paneURL)(r.id, "text"), { text: "/rename " + name, enter: true }, "sent");
    } else {
      await (0, shared.api)(`/api/sessions/${sessionPath(r)}/rename`, { body: { kind: r.kind, name } });
      if (r.src !== "pane") await (0, shared.setMark)(r.key, { title: name });
      if (r.src === "ext") (0, shared.loadExternal)();
    }
    (0, shared.toast)(globalThis.DuomuI18n?.t("ctx.renamed", { name }) ?? ("已改名为「" + name + "」"));
  }
  // Shared mark-as-read path for the context menu, inline row action and batch
  // read: a resting done pane is seen natively, and an explicit unread mark is
  // cleared. Returns the mark key when an undo can restore the unread state.
  async function readRow(r) {
    const hadMark = !!r.mark?.unread;
    if (r.src === "pane" && r.status === "done") {
      await (0, shared.api)("/api/seen", { body: { pane: r.id } });
      const a = shared.state.agents.find((x) => x.pane_id === r.id);
      if (a && a.status === "done") { a.status = "idle"; delete a.done_since; }
    }
    if (r.key && hadMark) await (0, shared.setMark)(r.key, { unread: false });
    else (0, shared.renderSessions)();
    return hadMark ? r.key : null;
  }
  async function markRowRead(row) {
    if (!(0, shared.isRowUnread)(row)) return;
    const undoKey = await readRow(row);
    const done = globalThis.DuomuI18n?.t("side.markedReadOne") ?? "已标为已读";
    // A native seen cannot be undone; only an explicit unread mark can.
    if (!undoKey) { (0, shared.toast)(done); return; }
    const undo = globalThis.DuomuI18n?.t("ctx.undo") ?? "撤销";
    (0, shared.toast)(done, "", {
      action: { label: undo, onClick: () => shared.setMark(undoKey, { unread: true }) },
    });
  }
  const changingPin = new Set();
  async function pinRow(r, pinned, { quiet = false } = {}) {
    if (!r.key || changingPin.has(r.key)) return;
    changingPin.add(r.key);
    try {
      const nativeCodex = r.kind === "codex";
      const nativeAgy = r.kind === "agy" && r.src === "ext" && r.surface !== "cli";
      if (nativeCodex || nativeAgy) {
        await (0, shared.api)(`/api/sessions/${sessionPath(r)}/pin`, { body: { kind: r.kind, surface: r.surface || "", pinned } });
      }
      if (!nativeCodex) {
        await (0, shared.setMark)(r.key, { pinned });
      }
      if (nativeCodex || nativeAgy) {
        if (r.src === "pane") { const a = shared.state.agents.find((x) => x.pane_id === r.id); if (a) a.pinned = pinned; }
        else if (r.src === "ext") { const e = shared.ext.find((x) => x.id === r.id); if (e) e.pinned = pinned; }
        else if (r.src === "hist") { const h = shared.hist.find((x) => "h:" + x.id === r.id); if (h) h.pinned = pinned; }
        (0, shared.renderSessions)();
        if (r.src === "ext") (0, shared.loadExternal)();
        if (r.src === "hist") (0, shared.loadHistory)();
      }
      if (!quiet) (0, shared.toast)(pinned ? (globalThis.DuomuI18n?.t("ctx.pinned") ?? "已置顶") : (globalThis.DuomuI18n?.t("ctx.unpinned") ?? "已取消置顶"));
    } finally {
      changingPin.delete(r.key);
    }
  }
  const changingArchive = new Set();
  const archiveClosesPane = (r) => r.kind === "codex" && r.src === "pane";
  const RUNNING_PANE_STATES = new Set(["working", "blocked", "compacting", "waiting", "starting"]);
  const findExt = (id) => (typeof shared.ext !== "undefined" && Array.isArray(shared.ext)
    ? shared.ext.find((e) => e.id === id)
    : null);
  const isStoppableExternal = (e) => !!e && !!e.live && !!e.can_stop && e.send_via === "headless" &&
    !e.read_only && e.can_send !== false && RUNNING_PANE_STATES.has(e.status);
  const isRunningCategory = (category) => category === "running_pane" || category === "running_ext";
  const archiveErrorDetail = (err) => [404, 405].includes(err.status)
    ? (globalThis.DuomuI18n?.t("ctx.oldVersion") ?? "这台电脑的 Duomu 版本可能较旧")
    : err.status ? err.message : (globalThis.DuomuI18n?.t("ctx.unreachable") ?? "连接不到这台电脑，请重试");
  const stopErrorDetail = (err) => err?.status ? (err.message || archiveErrorDetail(err))
    : err?.name === "TypeError" ? (globalThis.DuomuI18n?.t("ctx.unreachable") ?? "连接不到这台电脑，请重试")
    : (err?.message || archiveErrorDetail(err));

  function snapshotArchiveTarget(r) {
    if (!r || r.term) return { category: "normal" };
    if (r.src === "pane") {
      const livePane = (0, shared.find)(r.id);
      if (livePane) {
        const worker = typeof shared.workerAtPane === "function" ? (0, shared.workerAtPane)(r.id, livePane) : null;
        const running = RUNNING_PANE_STATES.has(livePane.status);
        return {
          category: running ? "running_pane" : (archiveClosesPane(r) ? "idle_codex_pane" : "normal"),
          hasPane: true,
          gen: livePane.gen,
          workerName: worker?.name || "",
          workerCreatedAt: worker?.created_at || "",
        };
      }
      const running = RUNNING_PANE_STATES.has(r.rawStatus) || RUNNING_PANE_STATES.has(r.status);
      return {
        category: running ? "running_pane" : (archiveClosesPane(r) ? "idle_codex_pane" : "normal"),
        hasPane: false,
        gen: undefined,
        workerName: "",
        workerCreatedAt: "",
      };
    }
    if (r.src === "ext") {
      const liveExt = findExt(r.id);
      if (liveExt) {
        return { category: liveExt.session === r.session && isStoppableExternal(liveExt) ? "running_ext" : "normal" };
      }
      const rowRunningExt = !!r.live && !!(r.canStop ?? r.can_stop) && (r.sendVia ?? r.send_via) === "headless" &&
        !(r.readOnly ?? r.read_only) && (r.canSend ?? r.can_send) !== false &&
        (RUNNING_PANE_STATES.has(r.rawStatus) || RUNNING_PANE_STATES.has(r.status));
      return { category: rowRunningExt ? "running_ext" : "normal" };
    }
    return { category: "normal" };
  }

  function verifyArchiveTarget(r, snap, stopRunning) {
    if (!r || r.term) return { ok: true };
    if (r.src === "pane") {
      const livePane = (0, shared.find)(r.id);
      if (!livePane) {
        if (snap.category === "running_pane") {
          return { ok: false, reason: stopRunning ? "stop_unconfirmed" : "state_changed" };
        }
        if (snap.category === "idle_codex_pane") return { ok: false, reason: "pane_changed" };
        return { ok: true };
      }
      if (!snap.hasPane || livePane.session !== r.session || livePane.gen !== snap.gen) {
        return { ok: false, reason: "pane_changed" };
      }
      const curWorker = typeof shared.workerAtPane === "function" ? (0, shared.workerAtPane)(r.id, livePane) : null;
      if ((curWorker?.name || "") !== snap.workerName || (curWorker?.created_at || "") !== snap.workerCreatedAt) {
        return { ok: false, reason: "pane_changed" };
      }
      const curCategory = RUNNING_PANE_STATES.has(livePane.status)
        ? "running_pane"
        : (archiveClosesPane(r) ? "idle_codex_pane" : "normal");
      if (curCategory !== snap.category) return { ok: false, reason: "state_changed" };
      return { ok: true };
    }
    if (r.src === "ext" && typeof shared.ext !== "undefined" && Array.isArray(shared.ext)) {
      const liveExt = findExt(r.id);
      if (!liveExt) {
        if (snap.category === "running_ext") {
          return { ok: false, reason: stopRunning ? "stop_unconfirmed" : "state_changed" };
        }
        return { ok: true };
      }
      if (liveExt.session !== r.session && (snap.category === "running_ext" || isStoppableExternal(liveExt))) {
        return { ok: false, reason: "pane_changed" };
      }
      const curCategory = isStoppableExternal(liveExt) ? "running_ext" : "normal";
      if (curCategory !== snap.category) return { ok: false, reason: "state_changed" };
    }
    return { ok: true };
  }

  function removeOriginalPane(r, snap) {
    const matches = (a) => {
      if (a.pane_id !== r.id || a.session !== r.session || a.gen !== snap.gen) return false;
      const curW = typeof shared.workerAtPane === "function" ? (0, shared.workerAtPane)(r.id, a) : null;
      return !curW || ((curW.name || "") === snap.workerName && (curW.created_at || "") === snap.workerCreatedAt);
    };
    const removedCurrent = shared.view === "pane" && shared.current === r.id && shared.state.agents.some(matches);
    shared.state = { ...shared.state, agents: shared.state.agents.filter((a) => !matches(a)) };
    if (removedCurrent) (0, shared.goBack)(true);
  }

  async function stopRunningPane(r, snap) {
    const check = verifyArchiveTarget(r, snap, true);
    if (!check.ok) return check;
    try {
      if (snap.workerCreatedAt) {
        await (0, shared.api)("/api/super/stop", { body: { worker: snap.workerName, created_at: snap.workerCreatedAt }, hub: false });
      } else {
        const expect = { kind: r.kind, session: r.session, gen: snap.gen };
        await (0, shared.api)((0, shared.paneURL)(r.id, "close"), { body: { expect } });
      }
    } catch (err) {
      if (err?.code === "pane_changed") return { ok: false, reason: "pane_changed" };
      return { ok: false, reason: "stop_failed", detail: stopErrorDetail(err) };
    }
    removeOriginalPane(r, snap);
    return { ok: true, closed: true };
  }

  async function stopRunningExternal(r, snap) {
    const check = verifyArchiveTarget(r, snap, true);
    if (!check.ok) return check;
    try {
      const res = await (0, shared.api)(`/api/external/${encodeURIComponent(r.id)}/stop`, { body: {} });
      if (!res?.stopped) return { ok: false, reason: "stop_unconfirmed" };
    } catch (err) {
      return { ok: false, reason: "stop_failed", detail: stopErrorDetail(err) };
    }
    return { ok: true, closed: true };
  }

  // The operation itself has no dialog, toast or list refresh. Single-session
  // and project actions share it, so both persist Duomu state and synchronize
  // the agent's native archive in exactly the same order.
  async function changeArchive(r, archived, { stopRunning = false, markOnly = false, snapshot = null } = {}) {
    if (changingArchive.has(r.key)) return { ok: false, reason: "busy" };
    const snap = archived ? (snapshot || snapshotArchiveTarget(r)) : null;
    if (archived) {
      const check = verifyArchiveTarget(r, snap, stopRunning);
      if (!check.ok) return check;
    }
    const markOnlyArchive = archived && (
      (snap.category === "running_pane" && !stopRunning && archiveClosesPane(r)) ||
      (snap.category === "running_ext" && !stopRunning)
    );
    const closeIdleCodex = archived && snap.category === "idle_codex_pane";
    changingArchive.add(r.key);
    try {
      if (!archived && markOnly) {
        await (0, shared.setMark)(r.key, { collie_archived: false });
        return { ok: true, note: "" };
      }
      let closed = closeIdleCodex;
      if (archived) {
        if (snap.category === "running_pane" && stopRunning) {
          const stopped = await stopRunningPane(r, snap);
          if (!stopped.ok) return stopped;
          closed = stopped.closed;
        } else if (snap.category === "running_ext" && stopRunning) {
          const stopped = await stopRunningExternal(r, snap);
          if (!stopped.ok) return stopped;
          closed = stopped.closed;
        }
        const writtenMark = await (0, shared.setMark)(r.key, { collie_archived: true, archive: { name: r.name, cwd: r.cwd, surface: r.surface } });
        if (markOnlyArchive) return { ok: true, note: "", markOnly: true };
        if (closeIdleCodex) {
          const preClose = verifyArchiveTarget(r, snap, false);
          if (!preClose.ok) {
            const version = writtenMark?.archive_version;
            if (version != null) {
              try {
                await (0, shared.setMark)(r.key, { collie_archived: false, expected_version: version });
              } catch (err) {
                if (err?.status !== 409) throw err;
              }
            }
            return preClose;
          }
        }
      }
      let result;
      try {
        if (closeIdleCodex) {
          // Close only while the pane still holds this session: one that
          // replaced it keeps running, and this one is archived all the same.
          const expect = { kind: r.kind, session: r.session, gen: snap.gen };
          try {
            await (0, shared.api)((0, shared.paneURL)(r.id, "close"), { body: { expect } });
            removeOriginalPane(r, snap);
          } catch (err) {
            if (err.code !== "pane_changed") throw err;
            closed = false;
          }
        }
        result = await (0, shared.api)(`/api/sessions/${sessionPath(r)}/${archived ? "archive" : "unarchive"}`, { body: { kind: r.kind, surface: r.surface, just_closed: closed } });
      } catch (err) {
        // Duomu archive state is deliberately retained when native sync fails.
        return { ok: false, partial: archived, reason: "native", detail: archiveErrorDetail(err), markOnly: false };
      }
      if (!archived) await (0, shared.setMark)(r.key, { collie_archived: false });
      return { ok: true, note: result.note || "", markOnly: false };
    } finally {
      changingArchive.delete(r.key);
    }
  }
  function archiveResultMessage(r, archived, result) {
    const agent = shared.AGENT_LABEL[r.kind] || r.kind;
    if (result.reason === "pane_changed") return globalThis.DuomuI18n?.t("ctx.paneChanged") ?? "窗格里的会话已变化，请重新选择要归档的会话";
    if (result.reason === "state_changed") return globalThis.DuomuI18n?.t("ctx.archiveStateChanged") ?? "会话运行状态已变化，已跳过，请重新确认";
    if (result.reason === "stop_unconfirmed") return globalThis.DuomuI18n?.t("ctx.archiveStopUnconfirmed") ?? "无法确认会话已停止，未归档";
    if (result.reason === "stop_failed") return globalThis.DuomuI18n?.t("ctx.archiveStopFailed", { detail: result.detail }) ?? `停止失败，未归档：${result.detail}`;
    if (result.reason === "busy") return globalThis.DuomuI18n?.t("ctx.archiveInProgress") ?? "另一个归档操作正在进行";
    if (!result.ok && result.reason === "native") {
      return archived
        ? (globalThis.DuomuI18n?.t("ctx.archivePartial", { agent, detail: result.detail }) ?? `已在 Duomu 归档，但 ${agent} 那边没改成：${result.detail}`)
        : (globalThis.DuomuI18n?.t("ctx.unarchivePartial", { agent, detail: result.detail }) ?? `取消归档失败， ${agent} 那边没改成：${result.detail}`);
    }
    if (!result.ok) return result.detail;
    if (result.note) {
      return archived
        ? (globalThis.DuomuI18n?.t("ctx.archivedNote", { note: result.note }) ?? `已在 Duomu 归档。${result.note}`)
        : (globalThis.DuomuI18n?.t("ctx.unarchivedNote", { note: result.note }) ?? `已在 Duomu 取消归档。${result.note}`);
    }
    return archived ? (globalThis.DuomuI18n?.t("ctx.archivedDone") ?? "已归档") : (globalThis.DuomuI18n?.t("ctx.unarchivedDone") ?? "已取消归档");
  }
  async function archiveRow(r, archived, { markOnly = false } = {}) {
    if (changingArchive.has(r.key)) return { ok: false, reason: "busy" };
    const snap = archived ? snapshotArchiveTarget(r) : null;
    const closePane = archived && snap.category === "idle_codex_pane";
    const running = archived && isRunningCategory(snap.category);
    let stopRunning = false;
    if (archived) {
      if (running) {
        const choice = await ask({
          title: globalThis.DuomuI18n?.t("ctx.archiveTitle", { name: r.name }) ?? `归档「${r.name}」？`,
          text: globalThis.DuomuI18n?.t("ctx.archiveRunning") ?? "这个会话还在运行。",
          ok: globalThis.DuomuI18n?.t("ctx.archiveKeepRunning") ?? "仅归档，后台继续",
          alt: globalThis.DuomuI18n?.t("ctx.archiveStopFirst") ?? "停止并归档",
          altWarn: true,
        });
        if (!choice) return;
        stopRunning = choice === "alt";
      } else if (!await ask({
        title: globalThis.DuomuI18n?.t("ctx.archiveTitle", { name: r.name }) ?? `归档「${r.name}」？`,
        text: closePane
          ? (globalThis.DuomuI18n?.t("ctx.archiveCodex") ?? "会先关闭这个 Codex 窗格，再同步归档。")
          : (globalThis.DuomuI18n?.t("ctx.archiveNormal") ?? "Duomu 会尝试同步归档。"),
        ok: globalThis.DuomuI18n?.t("side.archive") ?? "归档",
      })) return;
    }
    const result = await changeArchive(r, archived, { stopRunning, markOnly, snapshot: snap });
    if (result.reason === "busy") return result;
    const undo = archived && (result.ok || result.partial)
      ? { action: { label: globalThis.DuomuI18n?.t("ctx.undo") ?? "撤销", onClick: () => archiveRow(r, false, { markOnly: !!result.markOnly }) } }
      : undefined;
    (0, shared.toast)(archiveResultMessage(r, archived, result), !result.ok || result.note ? "attn" : "", undo);
    if (result.ok) {
      (0, shared.loadExternal)();
      (0, shared.loadHistory)();
    }
    return result;
  }
  async function openArchivedSessions() {
    shared.sideView = "status";
    shared.store.set("sideView", shared.sideView);
    shared.sideKind = "";
    shared.store.set("sideKind", shared.sideKind);
    shared.sideFold["status:archived"] = false;
    shared.store.set("sideFold", shared.sideFold);
    (0, shared.renderSessions)();
    await (0, shared.loadLifecycle)("archived");
    const summary = (0, shared.$)('[data-fold="status:archived"] > summary');
    summary?.focus({ preventScroll: true });
    summary?.scrollIntoView({ block: "nearest" });
  }
  // title replaces the project wording when a hand-picked selection is archived.
  async function archiveProjectSessions(name, rows, { title } = {}) {
    const sessions = [...new Map(rows.filter((r) => r.key && r.session && !r.term).map((r) => [r.key, r])).values()];
    if (!sessions.length) {
      (0, shared.toast)(globalThis.DuomuI18n?.t("side.archiveProjectEmpty") ?? "项目中没有可归档的会话", "attn");
      return { results: [] };
    }
    const snapshots = sessions.map((row) => ({ row, snap: snapshotArchiveTarget(row) }));
    const runningCount = snapshots.filter(({ snap }) => isRunningCategory(snap.category)).length;
    const idleCodexPanes = snapshots.filter(({ snap }) => snap.category === "idle_codex_pane").length;
    let stopRunning = false;
    if (runningCount > 0) {
      const text = idleCodexPanes
        ? (globalThis.DuomuI18n?.t("side.archiveProjectRunningClose", { n: sessions.length, running: runningCount, panes: idleCodexPanes }) ?? `共 ${sessions.length} 个会话，其中 ${runningCount} 个还在运行；另有 ${idleCodexPanes} 个空闲 Codex 窗格会先关闭。`)
        : (globalThis.DuomuI18n?.t("side.archiveProjectRunning", { n: sessions.length, running: runningCount }) ?? `共 ${sessions.length} 个会话，其中 ${runningCount} 个还在运行。`);
      const choice = await ask({
        title: title ?? globalThis.DuomuI18n?.t("side.archiveProjectTitle", { name }) ?? `归档项目「${name}」？`,
        text,
        ok: globalThis.DuomuI18n?.t("ctx.archiveKeepRunning") ?? "仅归档，后台继续",
        alt: globalThis.DuomuI18n?.t("ctx.archiveStopFirst") ?? "停止并归档",
        altWarn: true,
      });
      if (!choice) return { results: [] };
      stopRunning = choice === "alt";
    } else {
      const panes = idleCodexPanes;
      const text = panes
        ? (globalThis.DuomuI18n?.t("side.archiveProjectClose", { n: sessions.length, panes }) ?? `将逐个归档 ${sessions.length} 个会话；${panes} 个 Codex 窗格会先关闭，正在运行的任务会被中断。`)
        : (globalThis.DuomuI18n?.t("side.archiveProjectText", { n: sessions.length }) ?? `将逐个归档 ${sessions.length} 个会话，并同步原生归档状态。`);
      if (!await ask({
        title: title ?? globalThis.DuomuI18n?.t("side.archiveProjectTitle", { name }) ?? `归档项目「${name}」？`,
        text,
        ok: globalThis.DuomuI18n?.t("side.archive") ?? "归档",
        warn: panes > 0,
      })) return { results: [] };
    }

    const results = [];
    for (const { row, snap } of snapshots) {
      try {
        results.push({ row, result: await changeArchive(row, true, { stopRunning, snapshot: snap }) });
      } catch (err) {
        results.push({ row, result: { ok: false, reason: "error", detail: err.message || String(err) } });
      }
    }
    let refreshError = "";
    try {
      await Promise.all([(0, shared.loadExternal)(), (0, shared.loadHistory)()]);
    } catch (err) {
      refreshError = err.message || String(err);
    }
    const archivedCount = results.filter(({ result }) => result.ok || result.partial).length;
    const formatIssue = ({ row, result }) => `${row.name || row.session}: ${archiveResultMessage(row, true, result)}`;
    const failures = results.filter(({ result }) => !result.ok).map(formatIssue);
    if (refreshError) failures.push(globalThis.DuomuI18n?.t("side.archiveProjectRefresh", { detail: refreshError }) ?? `列表刷新失败：${refreshError}`);
    if (failures.length) {
      await ask({
        title: globalThis.DuomuI18n?.t("side.archiveProjectIssuesTitle", { n: failures.length }) ?? `归档结果：${failures.length} 项需要处理`,
        text: failures.join("\n"),
        ok: globalThis.DuomuI18n?.t("common.ok") ?? "确定",
      });
    }
    const noteGroups = new Map();
    for (const { row, result } of results) {
      if (!result.ok || !result.note) continue;
      // An agent-wide caveat can come back for every session. Show each
      // distinct result once and group the session names it applies to.
      const message = archiveResultMessage(row, true, result);
      let names = noteGroups.get(message);
      if (!names) { names = []; noteGroups.set(message, names); }
      names.push(row.name || row.session);
    }
    const notes = [...noteGroups].map(([message, names]) => `${names.join(", ")}: ${message}`);
    const opts = archivedCount ? { action: { label: globalThis.DuomuI18n?.t("side.viewArchived") ?? "查看已归档", onClick: openArchivedSessions } } : undefined;
    if (!failures.length && !notes.length) {
      (0, shared.toast)(globalThis.DuomuI18n?.t("side.archiveProjectDone", { n: archivedCount }) ?? `已归档 ${archivedCount} 个会话`, "", opts);
    } else {
      const summary = globalThis.DuomuI18n?.t("side.archiveProjectSummary", { archived: archivedCount, total: sessions.length }) ?? `已在 Duomu 归档 ${archivedCount}/${sessions.length} 个会话`;
      (0, shared.toast)(summary + (notes.length ? `. ${notes.join("; ")}` : ""), "attn", opts);
    }
    return { results };
  }
  async function closeTerm(r) {
    if (!await ask({ title: globalThis.DuomuI18n?.t("ctx.closeTermTitle", { name: r.term }) ?? `关闭终端「${r.term}」？`, text: globalThis.DuomuI18n?.t("ctx.closeTermText") ?? "里面在跑的进程会被结束。", ok: globalThis.DuomuI18n?.t("common.close") ?? "关闭", warn: true })) return;
    await (0, shared.postPaneChecked)(r.id, (0, shared.paneURL)(r.id, "close"), {}, "close");
    shared.state = { ...shared.state, shells: shared.state.shells.filter((a) => a.pane_id !== r.id) };
    if (shared.store.get("last") === "#/p/" + encodeURIComponent(r.id)) shared.store.set("last", duomuMainRoute.home);
    if (shared.view === "pane" && shared.current === r.id) (0, shared.goBack)(true);
    (0, shared.renderSessions)();
    (0, shared.toast)(globalThis.DuomuI18n?.t("ctx.closed") ?? "已关闭");
  }
});
