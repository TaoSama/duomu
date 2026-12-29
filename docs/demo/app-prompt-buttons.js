duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get promptAction() { return act; },
    get promptButtonsOn() { return enabled; },
    get syncPromptButtons() { return sync; },
    get setPromptButtonsEnabled() { return setEnabled; },
    get promptExternalEvent() { return externalEvent; },
    get promptPaneSend() { return paneSend; },
    get syncAsidePromptButtons() { return syncAside; },
    get applyPromptButtonsConfig() { return applyRemoteConfig; },
    get subscribePromptButtons() { return subscribeConfig; },
    get promptButtonsRevSeen() { return revSeen; },
    get openPromptButtonFinder() { return openFinder; },
  };

  const model = window.duomuPromptButtons;
  if (!model) return;
  const forms = {
    super: "#super-composer", topic: "#run-composer", pane: "#composer", ext: "#x-composer",
  };
  const viewKind = { collie: "super", pane: "pane", ext: "ext" };
  const devKinds = new Set(["claude", "codex", "agy", "antigravity", "gemini", "opencode"]);
  let externalFailed = false;
  const failedPaneSend = new Map(); // paneId -> stable worker key ("name:created_at")
  let enabledOverride;
  let loadedAuth = -1;
  let appliedRev = -1;
  let requestSeq = 0;
  let configInFlight = null;
  let lastConfigError = "";
  let pendingRefresh = false;
  const subscribers = new Set();
  let activeAsideForm = null;
  let activeAsideError = false;
  const enabled = () => enabledOverride ?? (shared.sup?.prompt_buttons !== false);
  const tx = (zh, en) => window.DuomuI18n?.isEn?.() ? en : zh;
  const esc = (s) => (0, shared.esc)(String(s ?? ""));
  const formOf = (kind) => document.querySelector(forms[kind]);
  const workerKey = (worker) => worker ? `${worker.name || ""}:${worker.created_at || ""}` : "";

  function subscribeConfig(fn) {
    if (typeof fn !== "function") return () => {};
    subscribers.add(fn);
    return () => subscribers.delete(fn);
  }

  function notifySubscribers(cfg, err = "") {
    for (const fn of subscribers) {
      try { fn(cfg, err); } catch {}
    }
  }

  // ───────────────────────────── Preview result sheet (streaming SSE + Lark confirm)
  const dialog = document.createElement("dialog");
  dialog.className = "sheet prompt-result-sheet";
  dialog.setAttribute("aria-labelledby", "prompt-result-sheet-title");
  dialog.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><div class="prompt-result-title"><h3 id="prompt-result-sheet-title"></h3><span class="prompt-result-meta muted" hidden></span></div>
      <button type="button" class="icon-btn" data-preview-action="close">${shared.ico("x")}</button></header>
    <div class="sheet-body session-markdown msg" aria-live="polite"></div>
    <div class="pb-lark-panel" hidden></div>
    <footer class="sheet-foot"></footer>`;
  document.body.append(dialog);
  const heading = dialog.querySelector("h3");
  const metaBadge = dialog.querySelector(".prompt-result-meta");
  const body = dialog.querySelector(".sheet-body");
  const larkPanel = dialog.querySelector(".pb-lark-panel");
  const footer = dialog.querySelector(".sheet-foot");
  let preview;
  const clearWaitTimer = (run) => {
    if (run?.waitTimer) {
      clearInterval(run.waitTimer);
      run.waitTimer = null;
    }
  };
  const close = () => {
    clearWaitTimer(preview);
    preview?.request?.abort();
    preview = null;
    larkPanel.hidden = true;
    larkPanel.innerHTML = "";
    if (dialog.open) dialog.close();
  };
  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    close();
    shared.untrackOverlay(dialog);
  });
  dialog.addEventListener("cancel", (event) => { event.preventDefault(); close(); });

  // ───────────────────────────── Ctrl+. / Cmd+. quick prompt button finder
  const finder = document.createElement("dialog");
  finder.className = "sheet prompt-finder-sheet";
  finder.setAttribute("aria-labelledby", "prompt-finder-title");
  finder.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head"><h3 id="prompt-finder-title"></h3>
      <button type="button" class="icon-btn" data-finder-close>${shared.ico("x")}</button></header>
    <div class="prompt-finder-search"><input type="search" data-finder-query autocomplete="off" spellcheck="false"></div>
    <div class="sheet-body prompt-finder-list" role="listbox"></div>
    <footer class="sheet-foot prompt-finder-foot"></footer>`;
  document.body.append(finder);
  const finderTitle = finder.querySelector("#prompt-finder-title");
  const finderInput = finder.querySelector("[data-finder-query]");
  const finderList = finder.querySelector(".prompt-finder-list");
  const finderFoot = finder.querySelector(".prompt-finder-foot");
  let finderIdx = 0;
  let finderItems = [];

  function closeFinder() {
    if (finder.open) finder.close();
  }
  finder.addEventListener("close", () => shared.untrackOverlay?.(finder));
  finder.addEventListener("cancel", (event) => { event.preventDefault(); closeFinder(); });

  function latestAssistantMessageText(kind) {
    if (kind === "super") {
      const all = (shared.chatEntries?.() || []).filter((e) => !e.removed && (e.role === "collie" || e.role === "assistant") && e.text?.trim());
      const activeFilter = typeof shared.topicFilter === "string" ? shared.topicFilter : "";
      // Main session without a topic filter: strictly match untagged main-chat entries only.
      // Never fall back to topic-tagged entries rendered in the timeline (R3 P1-7).
      const hit = all.findLast(activeFilter ? (e) => e.topic === activeFilter : (e) => !e.topic);
      return hit ? model.stripAllMarkers(hit.text) : "";
    }
    if (kind === "topic") {
      const topicName = shared.topicReaderName || "";
      let entries = [];
      if (topicName) {
        const seen = new Set();
        for (const e of [...(shared.topicReaderEntries || []), ...(shared.chatEntries?.() || [])]) {
          if (!e || e.topic !== topicName || seen.has(e.id)) continue;
          seen.add(e.id);
          entries.push(e);
        }
      } else if (shared.runOpen?.root) {
        const root = shared.runOpen.root;
        entries = (shared.chatEntries?.() || []).filter((e) => e && (e.id === root || e.re === root));
      } else {
        entries = shared.topicReaderEntries || [];
      }
      const last = entries.findLast((e) => !e.removed && (e.role === "collie" || e.role === "assistant") && e.text?.trim());
      return last ? model.stripAllMarkers(last.text) : "";
    }
    const threadId = kind === "pane" ? "thread" : kind === "ext" ? "x-thread" : "";
    const thread = threadId && document.getElementById(threadId);
    if (!thread) return "";
    const msgs = shared.threadMsgs?.(thread) || [];
    const last = msgs.findLast((m) => m.kind === "assistant" && m.text?.trim());
    return last ? model.stripAllMarkers(last.text) : "";
  }

  function resolveFinderQuote(it, kind) {
    const sel = String(getSelection?.()?.toString() || "").trim();
    if (sel) return sel;
    if (it.input_source === "draft") {
      return (formOf(kind)?.querySelector("textarea")?.value || "").trim();
    }
    const latest = latestAssistantMessageText(kind);
    if (latest) return latest;
    return (formOf(kind)?.querySelector("textarea")?.value || "").trim();
  }

  function renderFinder() {
    const q = (finderInput.value || "").trim().toLowerCase();
    const all = model.listItems().filter((it) => it.enabled);
    finderItems = q
      ? all.filter((it) => (model.label(it.id) + "\n" + (model.displayPrompt?.(it) ?? it.prompt ?? "")).toLowerCase().includes(q))
      : all;
    if (finderIdx >= finderItems.length) finderIdx = Math.max(0, finderItems.length - 1);
    finderTitle.textContent = tx("快捷按钮面板", "Prompt buttons");
    finderInput.placeholder = tx("搜索并运行快捷按钮…", "Search and run prompt buttons…");
    finderInput.setAttribute("aria-label", finderInput.placeholder);
    const closeBtn = finder.querySelector("[data-finder-close]");
    closeBtn.title = tx("关闭", "Close");
    closeBtn.setAttribute("aria-label", closeBtn.title);
    if (!finderItems.length) {
      finderList.innerHTML = `<div class="empty-row">${esc(tx("没有匹配的快捷按钮", "No matching prompt buttons"))}</div>`;
    } else {
      finderList.innerHTML = finderItems.map((it, i) => {
        const modeText = it.mode === "preview" ? tx("预览", "Preview")
          : it.mode === "fill" ? tx("填空", "Fill")
          : it.mode === "send" ? tx("直发", "Send")
          : tx("草稿", "Draft");
        const snippet = (model.displayPrompt?.(it) ?? it.prompt ?? "").split("\n")[0];
        return `<button type="button" role="option" aria-selected="${i === finderIdx}" class="prompt-finder-row${i === finderIdx ? " on" : ""}" data-finder-run="${esc(it.id)}">
          <span class="prompt-finder-ico" data-prompt-tone="${esc(it.tone || "analysis")}">${window.duomuIcons?.svg(it.icon || "sparkles") || ""}</span>
          <span class="prompt-finder-main"><span class="prompt-finder-name">${esc(model.label(it.id))}</span><span class="prompt-finder-snippet">${esc(snippet)}</span></span>
          <span class="pill plain">${esc(modeText)}</span>
        </button>`;
      }).join("");
    }
    finderFoot.innerHTML = `<a class="btn small ghost" href="#/auto/hooks/ext/prompt-buttons" data-finder-manage>${shared.ico("sliders-horizontal")}<span>${esc(tx("管理快捷按钮", "Manage shortcuts"))}</span></a>`;
  }

  function openFinder() {
    if (!enabled()) return;
    finderIdx = 0;
    finderInput.value = "";
    renderFinder();
    if (!finder.open) {
      finder.showModal();
      shared.trackOverlay?.(finder, null, closeFinder);
    }
    setTimeout(() => finderInput.focus({ preventScroll: true }), 0);
  }

  function runFinderItem(id) {
    const it = model.item(id);
    if (!it) return closeFinder();
    const kind = shared.topicReaderName ? "topic" : viewKind[shared.view] || "super";
    const quote = it.mode === "preview" ? resolveFinderQuote(it, kind) : String(getSelection?.()?.toString() || "").trim();
    closeFinder();
    if (it.mode === "preview" && !quote) {
      shared.toast(tx("请先选中一段文字，或在有消息/草稿的会话中使用预览按钮", "Select text or open a conversation with content before running a preview button"), "attn");
      return;
    }
    void act(id, quote, kind).catch((err) => shared.toast(err.message, "attn"));
  }

  finderInput.addEventListener("input", () => { finderIdx = 0; renderFinder(); });
  finderInput.addEventListener("keydown", (event) => {
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (finderItems.length) { finderIdx = (finderIdx + 1) % finderItems.length; renderFinder(); }
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      if (finderItems.length) { finderIdx = (finderIdx - 1 + finderItems.length) % finderItems.length; renderFinder(); }
    } else if (event.key === "Enter" && finderItems[finderIdx]) {
      event.preventDefault();
      runFinderItem(finderItems[finderIdx].id);
    }
  });
  finder.addEventListener("click", (event) => {
    if (event.target === finder || event.target.closest("[data-finder-close]")) return closeFinder();
    if (event.target.closest("[data-finder-manage]")) return closeFinder();
    const row = event.target.closest("[data-finder-run]");
    if (row) runFinderItem(row.dataset.finderRun);
  });

  document.addEventListener("keydown", (event) => {
    if ((event.metaKey || event.ctrlKey) && !event.altKey && !event.shiftKey && event.key === ".") {
      if (!enabled()) return;
      event.preventDefault();
      if (finder.open) closeFinder();
      else openFinder();
    }
  });

  // ───────────────────────────── Right-click quick management menu + Undo
  const ctxMenu = document.createElement("div");
  ctxMenu.className = "menu prompt-btn-ctx-menu";
  ctxMenu.setAttribute("role", "menu");
  ctxMenu.hidden = true;
  document.body.append(ctxMenu);
  let ctxTargetId = "";

  const DOCK_ORDER = ["top", "tools", "left", "right"];
  const mapDocks = (fn) => Object.fromEntries(DOCK_ORDER.map((d) => [d, fn(d)]));
  const dockLabels = () => ({
    top: tx("输入框上方", "Above input"),
    tools: tx("工具栏", "Toolbar"),
    left: tx("输入左侧", "Left of input"),
    right: tx("输入右侧", "Right of input"),
  });

  function closeCtxMenu() {
    ctxMenu.hidden = true;
    ctxTargetId = "";
  }
  ctxMenu._touchClose = closeCtxMenu;

  function openCtxMenu(id, x, y, focusFirst = false) {
    const it = model.item(id);
    if (!it) return;
    ctxTargetId = id;
    const curDock = it.mounts?.dock || "none";
    const isDock = model.isComposerDock(curDock);
    const labels = dockLabels();
    const moveItems = isDock
      ? `<div class="prompt-btn-ctx-sep" role="separator"></div>
         <div class="prompt-btn-ctx-head">${esc(tx("移动停靠位", "Move dock"))}</div>
         ${DOCK_ORDER.filter((d) => d !== curDock).map((d) =>
           `<button type="button" class="menu-item" role="menuitem" data-pb-ctx="move-dock" data-pb-dock="${d}">${shared.ico("arrow-left-right")}<span>${esc(tx(`移到${labels[d]}`, `Move to ${labels[d]}`))}</span></button>`
         ).join("")}`
      : "";
    ctxMenu.innerHTML = `
      <button type="button" class="menu-item" role="menuitem" data-pb-ctx="edit">${shared.ico("pencil")}<span>${esc(tx("编辑按钮", "Edit button"))}</span></button>
      ${isDock ? `<button type="button" class="menu-item" role="menuitem" data-pb-ctx="toggle-label">${shared.ico("type")}<span>${esc(it.show_label ? tx("仅显示图标", "Icon only") : tx("显示按钮名称", "Show label"))}</span></button>` : ""}
      ${moveItems}
      <div class="prompt-btn-ctx-sep" role="separator"></div>
      <button type="button" class="menu-item" role="menuitem" data-pb-ctx="pause">${shared.ico("pause")}<span>${esc(tx("暂停此按钮", "Pause button"))}</span></button>`;
    ctxMenu.hidden = false;
    const vw = window.innerWidth, vh = window.innerHeight;
    const rect = ctxMenu.getBoundingClientRect();
    const left = Math.min(Math.max(8, x), Math.max(8, vw - rect.width - 8));
    const top = Math.min(Math.max(8, y), Math.max(8, vh - rect.height - 8));
    ctxMenu.style.left = `${left}px`;
    ctxMenu.style.top = `${top}px`;
    if (focusFirst) ctxMenu.querySelector('[role="menuitem"]')?.focus();
  }

  function toastWithUndo(msg, undoMsg, onUndo) {
    shared.toast(msg, "", {
      ms: 5000,
      action: {
        label: tx("撤销", "Undo"),
        onClick: async () => {
          try {
            if (await onUndo() !== false) shared.toast(typeof undoMsg === "function" ? undoMsg() : undoMsg);
          } catch (err) {
            shared.toast(err.message, "attn");
          }
        },
      },
    });
  }

  async function moveButtonDock(id, targetDock) {
    if (!DOCK_ORDER.includes(targetDock)) return;
    const it = model.item(id);
    if (!it) return;
    const prevDock = it.mounts?.dock || "none";
    if (!model.isComposerDock(prevDock) || prevDock === targetDock) return;
    const next = { ...it, mounts: { ...(it.mounts || {}), dock: targetDock } };
    const warn = model.validateButton?.(next);
    if (warn) {
      shared.toast(warn, "attn");
      return;
    }
    const name = model.label(id);
    const labels = dockLabels();
    try {
      await postPromptButtons({ action: "save", item: next });
      toastWithUndo(
        tx(`已将「${name}」移到${labels[targetDock]}`, `Moved "${name}" to ${labels[targetDock]}`),
        () => {
          const curName = model.item(id) ? model.label(id) : name;
          const prevLabel = dockLabels()[prevDock];
          return tx(`已还原「${curName}」到${prevLabel}`, `Restored "${curName}" to ${prevLabel}`);
        },
        async () => {
          const cur = model.item(id);
          if (!cur) return false;
          await postPromptButtons({ action: "save", item: { ...cur, mounts: { ...(cur.mounts || {}), dock: prevDock } } });
        },
      );
    } catch (err) {
      shared.toast(err.message, "attn");
    }
  }

  // Direct drag-and-drop re-docking on composer prompt buttons (P1-3)
  let composerDrag = null;

  function clearComposerDropZones() {
    if (!composerDrag) return;
    const { cbox, el } = composerDrag;
    el?.classList.remove("pb-dragging");
    cbox?.classList.remove("pb-dragging-composer");
    cbox?.querySelectorAll(".pb-drop-zone").forEach((z) => z.remove());
    cbox?.querySelectorAll(".pb-drop-over").forEach((z) => z.classList.remove("pb-drop-over"));
    unwrapTempSideWrap(cbox);
    composerDrag = null;
    flushHeldSync();
  }

  function showComposerDropZones(cbox, sourceDock) {
    if (!cbox) return;
    const labels = dockLabels();
    const makeZone = (dock) => {
      const z = document.createElement("div");
      z.className = `pb-drop-zone pb-drop-${dock}`;
      z.dataset.pbDropDock = dock;
      z.textContent = tx(`拖到${labels[dock]}`, `Drop: ${labels[dock]}`);
      return z;
    };
    if (sourceDock !== "top" && !cbox.querySelector(".prompt-buttons-dock")) {
      cbox.prepend(makeZone("top"));
    }
    if (sourceDock !== "tools" && !cbox.querySelector(".prompt-buttons-tools")) {
      const cbar = cbox.querySelector(".cbar");
      if (cbar) {
        const spacer = cbar.querySelector(".spacer");
        const z = makeZone("tools");
        if (spacer) spacer.before(z);
        else cbar.append(z);
      }
    }
    const ta = cbox.querySelector("textarea");
    if (ta && (sourceDock !== "left" || sourceDock !== "right")) {
      let row = cbox.querySelector(".pb-input-side-wrap");
      if (!row && window.innerWidth > 760) {
        row = document.createElement("div");
        row.className = "pb-input-side-wrap pb-drop-temp-wrap";
        ta.parentNode.insertBefore(row, ta);
        row.appendChild(ta);
      }
      if (row) {
        if (sourceDock !== "left" && !row.querySelector(".prompt-buttons-left")) row.prepend(makeZone("left"));
        if (sourceDock !== "right" && !row.querySelector(".prompt-buttons-right")) row.append(makeZone("right"));
      }
    }
  }

  function unwrapTempSideWrap(cbox) {
    const row = cbox?.querySelector(".pb-input-side-wrap.pb-drop-temp-wrap");
    if (!row) return;
    const ta = row.querySelector("textarea");
    if (ta) row.parentNode.insertBefore(ta, row);
    row.remove();
  }

  document.addEventListener("dragstart", (event) => {
    const btn = event.target.closest?.('[data-prompt-button][draggable="true"]');
    if (!btn || !enabled()) return;
    const cbox = btn.closest(".cbox");
    const id = btn.dataset.promptButton;
    const sourceDock = btn.dataset.promptDock || btn.closest("[data-prompt-dock-slot]")?.dataset.promptDockSlot || "";
    if (!cbox || !id || !DOCK_ORDER.includes(sourceDock)) return;
    composerDrag = { id, sourceDock, cbox, el: btn };
    btn.classList.add("pb-dragging");
    cbox.classList.add("pb-dragging-composer");
    event.dataTransfer?.setData("text/plain", id);
    if (event.dataTransfer) event.dataTransfer.effectAllowed = "move";
    showComposerDropZones(cbox, sourceDock);
  });

  document.addEventListener("dragover", (event) => {
    if (!composerDrag) return;
    const zone = event.target.closest?.("[data-pb-drop-dock], [data-prompt-dock-slot]");
    if (!zone || !composerDrag.cbox.contains(zone)) return;
    const targetDock = zone.dataset.pbDropDock || zone.dataset.promptDockSlot;
    if (!DOCK_ORDER.includes(targetDock)) return;
    event.preventDefault();
    if (event.dataTransfer) event.dataTransfer.dropEffect = "move";
    composerDrag.cbox.querySelectorAll(".pb-drop-over").forEach((z) => {
      if (z !== zone) z.classList.remove("pb-drop-over");
    });
    zone.classList.add("pb-drop-over");
  });

  document.addEventListener("drop", (event) => {
    if (!composerDrag) return;
    const state = composerDrag;
    const zone = event.target.closest?.("[data-pb-drop-dock], [data-prompt-dock-slot]");
    const targetDock = zone && state.cbox.contains(zone)
      ? (zone.dataset.pbDropDock || zone.dataset.promptDockSlot)
      : "";
    clearComposerDropZones();
    if (!DOCK_ORDER.includes(targetDock) || targetDock === state.sourceDock) return;
    event.preventDefault();
    void moveButtonDock(state.id, targetDock);
  });

  document.addEventListener("dragend", () => {
    clearComposerDropZones();
  });

  document.addEventListener("contextmenu", (event) => {
    const btn = event.target.closest("[data-prompt-button]");
    if (!btn || btn.closest(".qbar") || !enabled()) return;
    const id = btn.dataset.promptButton;
    if (!model.item(id)) return;
    event.preventDefault();
    openCtxMenu(id, event.clientX, event.clientY, false);
  });
  document.addEventListener("click", (event) => {
    if (!ctxMenu.hidden && !event.target.closest(".prompt-btn-ctx-menu")) closeCtxMenu();
  });
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape") {
      if (!ctxMenu.hidden) { closeCtxMenu(); return; }
      if (composerDrag) { clearComposerDropZones(); return; }
    }
    if (!ctxMenu.hidden && ctxMenu.contains(document.activeElement)) {
      const items = [...ctxMenu.querySelectorAll('[role="menuitem"]')];
      const delta = event.key === "ArrowDown" ? 1 : event.key === "ArrowUp" ? -1 : 0;
      if (delta && items.length) {
        event.preventDefault();
        items[(items.indexOf(document.activeElement) + delta + items.length) % items.length]?.focus();
        return;
      }
    }
    // Keyboard re-docking (Alt+Arrow) and keyboard context menu (Shift+F10 / ContextMenu)
    const focusedBtn = document.activeElement?.closest?.('[data-prompt-button][draggable="true"]');
    if (focusedBtn && enabled()) {
      const id = focusedBtn.dataset.promptButton;
      if (event.key === "ContextMenu" || (event.shiftKey && event.key === "F10")) {
        event.preventDefault();
        const r = focusedBtn.getBoundingClientRect();
        openCtxMenu(id, r.left, r.bottom + 4, true);
        return;
      }
      if (event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey) {
        const keyDock = { ArrowUp: "top", ArrowDown: "tools", ArrowLeft: "left", ArrowRight: "right" }[event.key];
        if (keyDock) {
          event.preventDefault();
          void moveButtonDock(id, keyDock);
        }
      }
    }
  });

  async function postPromptButtons(body) {
    const payload = appliedRev >= 0 ? { expected_revision: appliedRev, ...body } : body;
    const cfg = await (0, shared.api)("/api/prompt-buttons", { body: payload, hub: false });
    applyRemoteConfig(cfg);
  }

  ctxMenu.addEventListener("click", async (event) => {
    const actBtn = event.target.closest("[data-pb-ctx]");
    if (!actBtn || !ctxTargetId) return;
    const id = ctxTargetId;
    const action = actBtn.dataset.pbCtx;
    closeCtxMenu();
    const it = model.item(id);
    if (!it) return;
    if (action === "edit") {
      if (location.hash !== "#/auto/hooks/ext/prompt-buttons") {
        location.hash = "#/auto/hooks/ext/prompt-buttons";
        shared.route?.();
      }
      setTimeout(() => shared.openPromptButtonEditor?.(id), 80);
      return;
    }
    if (action === "toggle-label") {
      const nextShow = !it.show_label;
      try {
        await postPromptButtons({ action: "save", item: { ...it, show_label: nextShow } });
        shared.toast(nextShow ? tx("已显示按钮名称", "Button label shown") : tx("已切换为仅显示图标", "Switched to icon only"));
      } catch (err) {
        shared.toast(err.message, "attn");
      }
      return;
    }
    if (action === "move-dock") {
      const targetDock = actBtn.dataset.pbDock || "";
      await moveButtonDock(id, targetDock);
      return;
    }
    if (action === "pause") {
      const name = model.label(id);
      try {
        await postPromptButtons({ action: "toggle", id, enabled: false });
        toastWithUndo(
          tx(`已暂停「${name}」`, `Paused "${name}"`),
          () => {
            const curName = model.item(id) ? model.label(id) : name;
            return tx(`已恢复「${curName}」`, `Restored "${curName}"`);
          },
          () => postPromptButtons({ action: "toggle", id, enabled: true }),
        );
      } catch (err) {
        shared.toast(err.message, "attn");
      }
    }
  });

  // ───────────────────────────── Monotonic revision config store (P1-8 & P1-9)
  function applyRemoteConfig(cfg) {
    if (!cfg || !Array.isArray(cfg.items)) return false;
    const auth = shared.signOutVersion ?? 0;
    const nextRev = typeof cfg.revision === "number" ? cfg.revision : -1;
    if (loadedAuth === auth && appliedRev >= 0 && nextRev >= 0 && nextRev < appliedRev) {
      return false; // Reject stale out-of-order response
    }
    model.applyConfig(cfg);
    if (nextRev >= 0) appliedRev = nextRev;
    loadedAuth = auth;
    lastConfigError = "";
    sync(true);
    notifySubscribers(cfg, "");
    return true;
  }

  async function refreshConfig(force = false) {
    const auth = shared.signOutVersion ?? 0;
    if (loadedAuth !== auth) {
      appliedRev = -1;
      lastConfigError = "";
    }
    if (configInFlight) {
      if (force) pendingRefresh = true;
      return configInFlight;
    }
    if (!force && loadedAuth === auth && appliedRev >= 0 && !lastConfigError) {
      return model.getConfig();
    }
    const seq = ++requestSeq;
    const req = (0, shared.api)("/api/prompt-buttons", { hub: false })
      .then((cfg) => {
        if ((shared.signOutVersion ?? 0) !== auth || seq < requestSeq) return model.getConfig();
        applyRemoteConfig(cfg);
        return cfg;
      })
      .catch((err) => {
        if ((shared.signOutVersion ?? 0) === auth) {
          lastConfigError = err?.message || String(err || "load failed");
          notifySubscribers(null, lastConfigError);
        }
        throw err;
      })
      .finally(() => {
        if (configInFlight === req) {
          configInFlight = null;
          if (pendingRefresh) {
            pendingRefresh = false;
            void refreshConfig(true).catch(() => {});
          }
        }
      });
    configInFlight = req;
    return req;
  }

  function revSeen(rev) {
    const next = Number(rev) || 0;
    const auth = shared.signOutVersion ?? 0;
    if (loadedAuth !== auth || appliedRev < 0 || next > appliedRev) {
      void refreshConfig(true).catch(() => {});
    }
  }

  // Every chat snapshot repeats the switch. Rows are drawn with their buttons
  // already in them, so mounted ones only need redoing when it really flipped.
  let mountedOn = null;
  function setEnabled(value) {
    enabledOverride = value;
    const on = enabled(), flipped = on !== mountedOn;
    mountedOn = on;
    sync(flipped);
  }

  function externalEvent(event, detail) {
    externalFailed = model.externalError(externalFailed, event, detail);
    sync();
  }

  function paneSend(id, pending = true) {
    if (!pending) {
      if (failedPaneSend.delete(id)) sync();
      return;
    }
    const pane = shared.find(id);
    const worker = pane && shared.workerAtPane(id, pane);
    const msgs = shared.threadMsgs?.(document.getElementById("thread")) || null;
    if (worker && model.failed("pane", { status: shared.workerStatus(worker, pane), outcome: worker.last_turn_outcome, msgs })) {
      failedPaneSend.set(id, workerKey(worker));
      sync();
    }
  }

  // Composer widths as last laid out: reading them on every sync would force
  // a layout in the middle of a redraw.
  let pageWidth = 0; // innerWidth can force a layout too
  const windowWidth = () => pageWidth ||= window.innerWidth;
  window.addEventListener?.("resize", () => { pageWidth = 0; });
  const cboxWidths = new WeakMap();
  const cboxResizeObserver = typeof ResizeObserver === "function"
    ? new ResizeObserver((entries) => {
      let resized = false;
      for (const { target } of entries) {
        const width = target.getBoundingClientRect().width;
        if (!width || cboxWidths.get(target) === width) continue; // 0: its view is hidden
        cboxWidths.set(target, width);
        resized = true;
      }
      if (resized) sync(false);
    })
    : null;
  function cboxWidthOf(cbox) {
    if (cboxWidths.has(cbox)) return cboxWidths.get(cbox);
    const width = cbox.getBoundingClientRect().width;
    if (cboxResizeObserver) {
      cboxWidths.set(cbox, width);
      cboxResizeObserver.observe(cbox);
    }
    return width;
  }

  // Replacing a button between its press and its click loses the click, so bars
  // stay as they are until the press or drag on one of their buttons ends.
  const PRESSABLE = "[data-prompt-button], [data-pb-overflow-finder], .conv-quick-row button";
  const TOUCH_CLICK_MS = 300; // a touch click is its own event, shortly after pointerup
  let pressed = false;
  let pressTimer = 0;
  let heldSync = null;
  function holdSync(configChanged) {
    if (!pressed && !composerDrag) return false;
    heldSync = { configChanged: configChanged || !!heldSync?.configChanged };
    return true;
  }
  function flushHeldSync() {
    if (!heldSync || pressed || composerDrag) return;
    const { configChanged } = heldSync;
    heldSync = null;
    sync(configChanged);
  }
  function beginPress(event) {
    if (!event.target.closest?.(PRESSABLE)) return;
    clearTimeout(pressTimer);
    pressed = true;
  }
  function endPress(delay = 0) {
    if (!pressed) return;
    clearTimeout(pressTimer);
    pressTimer = setTimeout(() => { pressed = false; flushHeldSync(); }, delay);
  }
  document.addEventListener("pointerdown", beginPress, true);
  document.addEventListener("pointerup", (event) => endPress(event.pointerType === "mouse" ? 0 : TOUCH_CLICK_MS), true);
  document.addEventListener("pointercancel", () => endPress(), true);
  document.addEventListener("click", () => endPress(), true);
  document.addEventListener("keydown", (event) => { if (event.key === " ") beginPress(event); }, true);
  document.addEventListener("keyup", (event) => { if (event.key === " ") endPress(); }, true);
  window.addEventListener?.("blur", () => endPress());

  // Redraws part of scope, then puts focus back where the reader had it: on the
  // same field, or on the button that took the focused one's place.
  function redrawKeepingFocus(scope, redraw) {
    const focused = document.activeElement;
    if (!focused || !scope.contains?.(focused)) return redraw();
    const id = focused.dataset?.promptButton;
    redraw();
    if (document.activeElement === focused) return;
    const next = focused.isConnected ? focused
      : id && [...scope.querySelectorAll("[data-prompt-button]")].find((el) => el.dataset.promptButton === id);
    next?.focus({ preventScroll: true });
  }

  function estimateDockBtnWidth(id, narrow) {
    const it = model.item(id);
    if (!it?.show_label) return narrow ? 46 : 34;
    const chars = [...model.label(id)].length;
    return Math.min(narrow ? 128 : 152, (narrow ? 38 : 34) + chars * (narrow ? 12 : 11)) + 4;
  }

  function renderDockSlots(form, actionsByDock) {
    if (!form) return;
    const cbox = form.querySelector(".cbox");
    if (!cbox) return;
    const cboxWidth = Math.round(cboxWidthOf(cbox) || Math.max(320, windowWidth() - 32));
    const narrow = windowWidth() <= 760 || cboxWidth < 500;
    const widthBucket = narrow ? "narrow" : String(Math.floor(cboxWidth / 40));
    const sig = widthBucket + "|" + (window.DuomuI18n?.isEn?.() ? "en" : "zh") + "|" + ["top", "tools", "left", "right"].map((d) =>
      `${d}:${(actionsByDock[d] || []).map((id) => {
        const it = model.item(id);
        return `${id}:${model.label(id)}:${it?.icon || ""}:${it?.tone || ""}:${it?.show_label ? 1 : 0}`;
      }).join(",")}`
    ).join("|");
    if (form.dataset.promptButtons === sig) return;
    form.dataset.promptButtons = sig;
    redrawKeepingFocus(cbox, () => drawDockSlots(form, cbox, actionsByDock, cboxWidth, narrow));
  }

  function drawDockSlots(form, cbox, actionsByDock, cboxWidth, narrow) {
    form.querySelector(".prompt-buttons-dock")?.remove();
    form.querySelector(".prompt-buttons-tools")?.remove();
    form.querySelector(".prompt-buttons-left")?.remove();
    form.querySelector(".prompt-buttons-right")?.remove();
    form.querySelector(".pb-overflow-btn")?.remove();

    // P1-8: Responsive side-dock capacity limit so textarea always keeps editable width.
    const minTextareaWidth = narrow ? 200 : 240;
    const sideBudget = narrow ? 0 : Math.max(0, cboxWidth - minTextareaWidth - 28);
    const keepLeft = [];
    const keepRight = [];
    const folded = [];
    const origLeft = [...(actionsByDock.left || [])];
    const origRight = [...(actionsByDock.right || [])];

    if (sideBudget <= 0) {
      folded.push(...origLeft, ...origRight);
    } else {
      let used = 0;
      const halfBudget = Math.floor(sideBudget / 2);
      const fitSide = (orig, keep, otherEmpty) => {
        let usedSide = 0;
        for (const id of orig) {
          const w = estimateDockBtnWidth(id, false);
          if (keep.length < 2 && used + w <= sideBudget && (otherEmpty || usedSide + w <= halfBudget)) {
            keep.push(id);
            used += w;
            usedSide += w;
          } else {
            folded.push(id);
          }
        }
      };
      fitSide(origLeft, keepLeft, origRight.length === 0);
      fitSide(origRight, keepRight, origLeft.length === 0);
    }

    const combinedTop = [...(actionsByDock.top || []), ...folded];
    let topVisible = combinedTop;
    let overflowCount = 0;
    if (narrow && combinedTop.length > 5) {
      topVisible = combinedTop.slice(0, 5);
      overflowCount = combinedTop.length - topVisible.length;
    }

    if (topVisible.length || overflowCount > 0) {
      cbox.insertAdjacentHTML("afterbegin", model.buttons(topVisible, "dock") || `<span class="prompt-buttons prompt-buttons-dock" data-prompt-dock-slot="top"></span>`);
      if (overflowCount > 0) {
        const dockEl = cbox.querySelector(".prompt-buttons-dock");
        dockEl?.insertAdjacentHTML("beforeend", `<button type="button" class="pb-overflow-btn" data-pb-overflow-finder aria-label="${esc(tx(`查看其余 ${overflowCount} 个快捷按钮`, `View ${overflowCount} more prompt buttons`))}" title="${esc(tx("更多快捷按钮 (Ctrl+.)", "More prompt buttons (Ctrl+.)"))}">+${overflowCount}</button>`);
      }
    }
    if (actionsByDock.tools?.length) {
      const cbar = cbox.querySelector(".cbar");
      if (cbar) {
        const spacer = cbar.querySelector(".spacer");
        const html = model.buttons(actionsByDock.tools, "tools");
        if (spacer) spacer.insertAdjacentHTML("beforebegin", html);
        else cbar.insertAdjacentHTML("beforeend", html);
      }
    }
    const ta = cbox.querySelector("textarea");
    if (ta && (keepLeft.length || keepRight.length)) {
      let row = cbox.querySelector(".pb-input-side-wrap");
      if (!row) {
        row = document.createElement("div");
        row.className = "pb-input-side-wrap";
        ta.parentNode.insertBefore(row, ta);
        row.appendChild(ta);
      }
      if (keepLeft.length) row.insertAdjacentHTML("afterbegin", model.buttons(keepLeft, "left"));
      if (keepRight.length) row.insertAdjacentHTML("beforeend", model.buttons(keepRight, "right"));

      // Post-layout guard: if actual rendered labels still squeeze textarea below minTextareaWidth
      // or cause horizontal overflow, fold rightmost side buttons into top dock.
      let guard = 0;
      while (guard++ < 6 && row.clientWidth > 0 && (row.scrollWidth > row.clientWidth + 1 || ta.getBoundingClientRect().width < minTextareaWidth - 1)) {
        const rightGroup = row.querySelector(".prompt-buttons-right");
        const leftGroup = row.querySelector(".prompt-buttons-left");
        const pickGroup = (rightGroup && (!leftGroup || rightGroup.scrollWidth >= leftGroup.scrollWidth)) ? rightGroup : leftGroup;
        const btn = pickGroup?.lastElementChild;
        if (!btn) break;
        const moveId = btn.dataset.promptButton;
        btn.remove();
        if (pickGroup.children.length === 0) pickGroup.remove();
        if (moveId) {
          let dockEl = cbox.querySelector(".prompt-buttons-dock");
          if (!dockEl) {
            cbox.insertAdjacentHTML("afterbegin", `<span class="prompt-buttons prompt-buttons-dock" data-prompt-dock-slot="top"></span>`);
            dockEl = cbox.querySelector(".prompt-buttons-dock");
          }
          dockEl.insertAdjacentHTML("beforeend", model.buttons([moveId], "dock").replace(/^<span[^>]*>|<\/span>$/g, ""));
        }
      }
      if (!row.querySelector(".prompt-buttons-left") && !row.querySelector(".prompt-buttons-right")) {
        row.parentNode.insertBefore(ta, row);
        row.remove();
      }
    } else {
      const row = cbox.querySelector(".pb-input-side-wrap");
      if (row && ta && row.contains(ta)) {
        row.parentNode.insertBefore(ta, row);
        row.remove();
      }
    }
  }

  function syncAside(form, hasError) {
    activeAsideForm = form || null;
    activeAsideError = Boolean(hasError);
    if (!form || !form.isConnected || holdSync(false)) return;
    const on = enabled();
    const isErr = model.failed("aside", { error: activeAsideError });
    const byDock = mapDocks((dock) => (on ? model.composerActions("aside", isErr, false, { dock }) : []));
    renderDockSlots(form, byDock);
  }

  function composerState(kind) {
    switch (kind) {
      case "super": {
        const entries = shared.chatEntries().filter((e) => !e.topic);
        const st = shared.sup?.router?.status || "";
        const runState = st === "working" ? "working" : (entries.length ? "done" : "");
        return { error: model.failed(kind, { entries, router: shared.sup?.router }), dev: false, runState };
      }
      case "topic": {
        if (!shared.topicReaderName) return null;
        const entries = shared.topicReaderEntries || [];
        return { error: model.failed(kind, { entries }), dev: false, runState: entries.length ? "done" : "" };
      }
      case "ext": {
        const ext = shared.ext.find((e) => e.id === shared.extCur);
        if (!ext?.can_send) return null;
        const msgs = shared.threadMsgs?.(document.getElementById("x-thread")) || null;
        const runState = ext.status === "working" ? "working" : (msgs?.length ? "done" : "");
        return { error: model.failed(kind, { external: externalFailed, msgs }), dev: devKinds.has(shared.shortKind(ext.kind)), runState };
      }
      case "pane": {
        const pane = shared.find(shared.current);
        if (!pane?.is_agent || pane.can_send === false) return null;
        const worker = shared.workerAtPane(shared.current, pane);
        const status = worker && shared.workerStatus(worker, pane);
        const msgs = shared.threadMsgs?.(document.getElementById("thread")) || null;
        const error = model.failed(kind, { status, outcome: worker?.last_turn_outcome, msgs });
        const key = workerKey(worker);
        const suppressed = failedPaneSend.get(shared.current);
        if (suppressed && (key !== suppressed || !error)) failedPaneSend.delete(shared.current);
        const runState = status === "working" ? "working" : (status === "done" || status === "idle" ? "done" : "");
        return { error: error && !(suppressed && key === suppressed), dev: true, runState };
      }
      default: return null;
    }
  }

  function dockActionsBySlot(kind) {
    const st = composerState(kind);
    return mapDocks((dock) => (st ? model.composerActions(kind, st.error, st.dev, { dock, runState: st.runState }) : []));
  }

  function renderInboxQuickRowHTML(mode) {
    const chips = model.inboxChips(mode, enabled());
    return chips.map((chip) => chip.promptId
      ? `<button type="button" class="conv-chip-btn" data-prompt-button="${esc(chip.promptId)}" data-prompt-surface="inbox" data-prompt-tone="${esc(chip.tone || (mode === "ai" ? "language" : "analysis"))}">${esc(chip.label)}</button>`
      : `<button type="button" class="conv-chip-btn" ${chip.attr}="${esc(chip.value)}">${esc(chip.label)}</button>`).join("");
  }

  // The markup as the browser would report it back, to compare with a mounted bar.
  const template = document.createElement("template");
  function normalizedHTML(html) {
    template.innerHTML = html;
    return template.innerHTML;
  }

  function resyncMountedBars() {
    shared.syncChatQuoteBar?.();
    const fill = (box, html) => {
      if (box.innerHTML !== normalizedHTML(html)) redrawKeepingFocus(box, () => { box.innerHTML = html; });
    };
    const codeHtml = enabled() ? model.buttons(model.codeActions(), "code") : "";
    for (const bar of document.querySelectorAll(".md-code-acts")) {
      const holder = bar.querySelector(".prompt-buttons-code");
      if ((holder?.outerHTML || "") === normalizedHTML(codeHtml)) continue;
      redrawKeepingFocus(bar, () => {
        holder?.remove();
        if (codeHtml) bar.insertAdjacentHTML("beforeend", codeHtml);
      });
    }
    for (const row of document.querySelectorAll(".conv-quick-row[data-conv-quick-mode]")) {
      const mode = row.dataset.convQuickMode;
      if (mode === "ai" || mode === "duomu") {
        fill(row, renderInboxQuickRowHTML(mode));
      }
    }
    // P1-6: hot-sync mounted GitHub issue/PR prompt dock in place without touching
    // the textarea draft, focus, selected issue, or read state.
    const ghHtml = enabled() ? model.buttons(model.inboxActions("github"), "dock", { surface: "github" }) : "";
    for (const slot of document.querySelectorAll(".pb-gh-dock-slot[data-gh-prompt-slot]")) {
      fill(slot, ghHtml);
    }
    for (const threadId of ["super-thread", "run-thread", "thread", "x-thread"]) {
      const thread = document.getElementById(threadId);
      if (!thread) continue;
      const kind = threadId === "super-thread" ? "super"
        : threadId === "run-thread" ? (shared.topicReaderName ? "topic" : "super")
        : threadId === "thread" ? "pane" : "ext";
      for (const acts of thread.querySelectorAll(".msg-acts")) {
        const holder = acts.querySelector(".prompt-buttons-message");
        const isAssistant = acts.closest(".msg.assistant") || acts.closest(".ext-msg-wrap")?.querySelector(".msg.assistant");
        if (!isAssistant) continue;
        // CRITICAL (P1-4): evaluate messageActions against RAW unstripped text so
        // trailing markers like <!-- duomu:plan.ready --> survive hot re-renders!
        const raw = messageRawSource(acts, thread, kind);
        const nextHtml = enabled() && raw.trim() ? model.buttons(model.messageActions(raw), "message") : "";
        if ((holder?.outerHTML || "") === normalizedHTML(nextHtml)) continue;
        if (holder) {
          redrawKeepingFocus(acts, () => {
            if (nextHtml) holder.outerHTML = nextHtml;
            else holder.remove();
          });
        } else if (nextHtml) {
          const time = acts.querySelector(".t");
          if (time) time.insertAdjacentHTML("beforebegin", nextHtml);
          else acts.insertAdjacentHTML("beforeend", nextHtml);
        }
      }
    }
  }

  function sync(configChanged = false) {
    const on = enabled();
    document.documentElement.classList.toggle("prompt-buttons-off", !on);
    if (preview && (!on || !isCurrent(preview.context))) close();
    if (holdSync(configChanged)) return;
    const kinds = [on && viewKind[shared.view], "topic"].filter(Boolean);
    for (const kind of kinds) {
      const form = formOf(kind);
      if (!form) continue;
      const byDock = on ? dockActionsBySlot(kind) : mapDocks(() => []);
      renderDockSlots(form, byDock);
    }
    if (activeAsideForm?.isConnected) syncAside(activeAsideForm, activeAsideError);
    if (configChanged) {
      resyncMountedBars();
      if (preview && dialog.open && !preview.streaming) {
        const larkKind = larkTargetKind(preview.id);
        if (larkKind && Array.isArray(preview.larkConvs)) renderLarkPanel(preview, larkKind);
      }
    }
  }

  function contextOf(kind) {
    kind ||= shared.topicReaderName ? "topic" : viewKind[shared.view];
    if (kind === "topic") return { kind, owner: shared.topicReaderName, view: shared.view };
    return { kind: kind || "super", owner: shared.asideOwner(), view: shared.view };
  }

  function docDraftKeyOf(el) {
    const raw = el?.getAttribute?.("data-doc-draft");
    return typeof raw === "string" ? raw : (el?.dataset?.docDraft ?? "");
  }

  function captureInboxTarget(inbox) {
    if (!inbox) return null;
    const card = inbox.closest?.(".conv-card[data-conv-id], .doc-card[data-doc-card], .gh-card[data-gh-current]");
    if (card?.dataset?.convId) {
      return {
        kind: "conv",
        id: card.dataset.convId,
        topic: typeof shared.inboxTopicContext === "string" ? shared.inboxTopicContext : "",
        input: inbox,
        preferDraft: !!inbox.hasAttribute?.("data-conv-draft-text"),
      };
    }
    if (card?.dataset?.docCard) {
      return {
        kind: "doc",
        id: card.dataset.docCard,
        draft: docDraftKeyOf(inbox),
        input: inbox,
      };
    }
    if (card?.dataset?.ghCurrent) {
      return { kind: "gh", id: card.dataset.ghCurrent, input: inbox };
    }
    return { kind: "el", id: "", input: inbox };
  }

  function findDocInput(card, target) {
    if (!card) return null;
    const inputs = card.querySelectorAll
      ? Array.from(card.querySelectorAll("[data-doc-input]"))
      : [card.querySelector?.("[data-doc-input]")].filter(Boolean);
    const want = target.draft || "";
    return inputs.find((el) => docDraftKeyOf(el) === want) || null;
  }

  function inboxCardSelector(target) {
    if (!target?.id) return "";
    const escaped = typeof CSS?.escape === "function" ? CSS.escape(target.id) : target.id.replace(/["\\]/g, "\\$&");
    if (target.kind === "conv") return `.conv-card[data-conv-id="${escaped}"]`;
    if (target.kind === "doc") return `.doc-card[data-doc-card="${escaped}"]`;
    if (target.kind === "gh") return `.gh-card[data-gh-current="${escaped}"]`;
    return "";
  }

  function findInboxCard(target) {
    const sel = inboxCardSelector(target);
    if (!sel) return null;
    const detailRoot = document.querySelector("#inbox-detail");
    const card = detailRoot ? detailRoot.querySelector(sel) : document.querySelector(sel);
    return card && !card.closest("[hidden]") ? card : null;
  }

  function inboxTargetCurrent(target) {
    if (!target) return true;
    if (target.kind === "conv" || target.kind === "doc") {
      if (typeof shared.inboxCur === "string" && shared.inboxCur !== target.id) return false;
    }
    if (target.kind === "conv" && typeof shared.inboxTopicContext === "string" && shared.inboxTopicContext !== target.topic) {
      return false;
    }
    if (target.kind === "gh") {
      const gh = shared.githubInbox;
      if (typeof gh?.current === "function") {
        const curGh = gh.current();
        const curGhId = typeof curGh === "string" ? curGh : (typeof curGh?.id === "string" ? curGh.id : "");
        if (curGhId !== target.id) return false;
      }
    }
    if (target.kind === "el") return !!target.input?.isConnected;
    const card = findInboxCard(target);
    if (!card) return false;
    if (target.kind === "doc") return !!findDocInput(card, target);
    return true;
  }

  function resolveInboxInput(target) {
    if (!target || !inboxTargetCurrent(target)) return null;
    const usable = (el) => {
      if (!el?.isConnected || el.disabled || el.readOnly) return false;
      if (target.kind === "doc" && docDraftKeyOf(el) !== (target.draft || "")) return false;
      return !!(el.closest("details.wb-conv-watch-options") || !el.closest("[hidden]"));
    };
    if (usable(target.input)) return target.input;
    const card = findInboxCard(target);
    if (!card) return null;
    let next = null;
    if (target.kind === "doc") {
      next = findDocInput(card, target);
    } else if (target.kind === "gh") {
      next = card.querySelector("[data-gh-input]");
    } else {
      next = target.preferDraft
        ? (card.querySelector("[data-conv-draft-text]") || card.querySelector("[data-conv-input]"))
        : (card.querySelector("[data-conv-input]") || card.querySelector("[data-conv-draft-text]"));
    }
    if (!usable(next)) return null;
    target.input = next;
    return next;
  }

  function isCurrent(ctx) {
    if (ctx.auth !== shared.signOutVersion || ctx.view !== shared.view) return false;
    if (ctx.inboxTarget && !inboxTargetCurrent(ctx.inboxTarget)) return false;
    return ctx.kind === "topic" ? !!ctx.owner && ctx.owner === shared.topicReaderName : ctx.owner === shared.asideOwner();
  }

  function destination(ctx) {
    if (!isCurrent(ctx)) return null;
    if (ctx.asideForm) return ctx.asideForm.isConnected ? { form: ctx.asideForm } : null;
    if (ctx.inboxTarget || ctx.inbox) {
      const input = ctx.inboxTarget ? resolveInboxInput(ctx.inboxTarget) : ctx.inbox;
      if (input?.isConnected && (input.closest("details.wb-conv-watch-options") || !input.closest("[hidden]"))) {
        return { inbox: input };
      }
      return null;
    }
    if (ctx.kind === "topic") {
      const topicForm = formOf("topic");
      if (topicForm && !topicForm.closest("[hidden]")) return { form: topicForm };
      return { form: formOf("super"), fallback: true };
    }
    const target = shared.asideCarryTarget(ctx);
    const pane = target.session === "pane" && shared.find(ctx.owner.slice("pane:".length));
    if (target.toDuomu || (pane && pane.can_send === false) || ctx.view !== viewFor(ctx.kind)) {
      return { form: formOf("super"), fallback: true };
    }
    return { form: formOf(ctx.kind) };
  }

  const viewFor = (kind) => kind === "super" ? "collie" : kind;

  const draftOwner = (form) => form?._optDraft?.() || form?._selectDraft?.();
  function applyMessageQuote(sourceMsg, target) {
    if (!sourceMsg?.text) return;
    if (target?.fallback) {
      shared.setReply?.({ who: sourceMsg.who || "Agent", text: sourceMsg.text }, { focus: false });
      return;
    }
    if (sourceMsg.el) {
      const info = shared.threadQuoteInfo?.(sourceMsg.el, sourceMsg.text);
      if (info?.apply) {
        info.apply();
        return;
      }
    }
    if (sourceMsg.kind === "super") {
      shared.setReply?.({ id: sourceMsg.id || "", who: sourceMsg.who || "Duomu", text: sourceMsg.text }, { focus: false });
    } else if (sourceMsg.kind === "pane" || sourceMsg.kind === "ext") {
      shared.quoteIntoSession?.(sourceMsg.kind, { who: sourceMsg.who || "Agent", text: sourceMsg.text });
    }
  }
  async function writeDraft(target, text, { fill, quote, title, dock, fields, onConfirm, confirmLabel, sourceMsg, nativeQuote } = {}) {
    if (target.fallback) {
      if (shared.topicReaderName) shared.dismissRun();
      if (shared.view !== "collie") {
        location.hash = "#/collie";
        shared.route();
      }
    }
    if (target.inbox) {
      const details = target.inbox.closest("details.wb-conv-watch-options");
      if (details && !details.open) details.open = true;
    }
    const form = target.inbox?.closest(".cbox") || target.form;
    const input = target.inbox || form?.querySelector("textarea");
    if (!input) return false;
    const owner = draftOwner(form);
    await owner?.loading;
    if (input.disabled || input.readOnly || form.closest("[hidden]") || (owner && draftOwner(form) !== owner)) return false;
    if (fill && duomuPromptLibrary.fields(text).length) {
      if (dock && !dock.getClientRects().length) return false;
      const deferQuote = !!(sourceMsg || nativeQuote);
      const fillConfirm = deferQuote ? async (resolved) => {
        await owner?.loading;
        await owner?.writing;
        if (input.disabled || input.readOnly || (owner && draftOwner(form) !== owner)) return;
        if (sourceMsg) applyMessageQuote(sourceMsg, target);
        const attachedNative = nativeQuote ? Boolean(await nativeQuote(target.form, !!target.fallback)) : false;
        const effectiveQuote = attachedNative ? "" : quote;
        if (typeof onConfirm === "function") {
          await onConfirm(resolved, effectiveQuote);
          return;
        }
        const finalValue = model.quoteDraft(resolved, effectiveQuote);
        input.value = duomuPromptLibrary.append(input.value, finalValue);
        const ev = new Event("input", { bubbles: true });
        ev.promptHistoryRecall = true;
        ev.promptLibraryInsert = true;
        input.dispatchEvent(ev);
        input.focus({ preventScroll: true });
        const end = input.value.length;
        try { input.setSelectionRange?.(end, end); } catch {}
      } : onConfirm;
      const fillDialog = shared.openBuiltinPromptFill(
        { form, input, owner },
        text,
        {
          title,
          quote: deferQuote ? "" : quote,
          optionalLast: !fields?.length && title === model.label("plan"),
          fields,
          onConfirm: fillConfirm,
          confirmLabel,
        },
      );
      if (dock && fillDialog) {
        const cbox = dock.parentElement;
        const observer = new MutationObserver(() => {
          const currentDock = cbox.querySelector(".prompt-buttons-dock");
          if (currentDock && getComputedStyle(currentDock).display === "none" && fillDialog.open) {
            fillDialog.close();
            input.focus({ preventScroll: true });
          }
        });
        observer.observe(cbox, { subtree: true, attributes: true, attributeFilter: ["hidden"] });
        fillDialog.addEventListener("close", () => observer.disconnect(), { once: true });
      }
    } else {
      if (sourceMsg) applyMessageQuote(sourceMsg, target);
      const attachedNative = nativeQuote ? Boolean(await nativeQuote(target.form, !!target.fallback)) : false;
      const effectiveQuote = attachedNative ? "" : quote;
      const value = model.quoteDraft(text, effectiveQuote);
      input.value = duomuPromptLibrary.append(input.value, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.focus({ preventScroll: true });
      const end = input.value.length;
      try { input.setSelectionRange?.(end, end); } catch {}
    }
  }

  async function launchPreview(context, id, quote, question) {
    if (!quote.trim()) return;
    close();
    preview = { context, quote, question, id, reply: "", engine: "", modelName: "", fallback: false, streaming: true };
    heading.textContent = model.label(id);
    metaBadge.hidden = true;
    metaBadge.textContent = "";
    const x = dialog.querySelector("[data-preview-action=close]");
    const closeLabel = tx("关闭", "Close");
    x.dataset.tip = closeLabel;
    x.removeAttribute("title");
    x.setAttribute("aria-label", closeLabel);
    dialog.showModal();
    shared.trackOverlay(dialog, null, close);
    await requestPreview(preview);
  }

  async function act(id, quote = "", kind, inbox = null, dock = null, asideForm = null, opts = {}) {
    if (!enabled()) return;
    const it = model.item(id);
    if (!it || !it.enabled) return;
    const surface = opts.surface || (inbox?.hasAttribute?.("data-gh-input") ? "github" : inbox ? "inbox" : "");
    // P1-6: Execution-time surface eligibility guard in case a stale DOM button is clicked.
    if (surface === "github" && !model.inboxActions("github").includes(id)) return;
    if (surface === "inbox" && inbox) {
      const modeAttr = inbox.closest?.(".conv-dock")?.dataset?.mode;
      const inboxMode = modeAttr === "ai" ? "ai" : modeAttr === "collie" ? "duomu" : "";
      if (inboxMode && !model.inboxChips(inboxMode, true).some((c) => c.promptId === id)) return;
    }
    const inboxTarget = captureInboxTarget(inbox);
    const context = { ...contextOf(kind), auth: shared.signOutVersion, inbox, inboxTarget, asideForm };
    const question = model.instruction(id, context.kind);
    const mode = model.modeForSurface(id, surface);
    const fields = model.fieldsOf(id);
    const hasFields = duomuPromptLibrary.fields(question).length > 0;

    if (mode === "preview") {
      if (!quote.trim()) {
        shared.toast(tx("没有可供预览的内容，请先选中文字或输入草稿", "No content to preview — select text or enter a draft first"), "attn");
        return;
      }
      if (hasFields && typeof shared.openBuiltinPromptFill === "function") {
        shared.openBuiltinPromptFill(
          { form: formOf(context.kind) || document.body, input: document.createElement("textarea") },
          question,
          {
            title: model.label(id),
            fields,
            confirmLabel: tx("生成预览", "Generate preview"),
            onConfirm: (resolvedQuestion) => {
              void launchPreview(context, id, quote, resolvedQuestion);
            },
          },
        );
        return;
      }
      await launchPreview(context, id, quote, question);
      return;
    }
    const target = opts.targetForm?.isConnected && !opts.targetForm.closest("[hidden]")
      ? { form: opts.targetForm }
      : destination(context);
    if (!target) return;
    const canDirectSend = mode === "send" && !opts.forceDraft && target.form?._sendText && !target.fallback && !target.inbox;
    if (canDirectSend && !hasFields) {
      if (opts.sourceMsg) applyMessageQuote(opts.sourceMsg, target);
      const value = model.quoteDraft(question, quote);
      try {
        await target.form._sendText(value, { includeReply: !!opts.sourceMsg });
      } catch (err) {
        shared.toast(err.message, "attn");
      }
      return;
    }
    await writeDraft(target, question, {
      fill: mode === "fill" || hasFields,
      quote,
      title: model.label(id),
      dock,
      fields,
      sourceMsg: opts.sourceMsg,
      nativeQuote: opts.nativeQuote,
      confirmLabel: canDirectSend ? tx("直接发送", "Send") : undefined,
      onConfirm: canDirectSend ? async (resolved, effectiveQuote = quote) => {
        try {
          await target.form._sendText(model.quoteDraft(resolved, effectiveQuote), { includeReply: !!opts.sourceMsg });
        } catch (err) {
          shared.toast(err.message, "attn");
        }
      } : undefined,
    });
  }

  function updatePreviewMeta(run) {
    if (run.engine === "small-model" && run.modelName) {
      metaBadge.textContent = `${tx("小模型", "Small model")} · ${run.modelName}`;
      metaBadge.hidden = false;
    } else if (run.fallback) {
      metaBadge.textContent = run.modelName
        ? `${tx("已回退调度模型", "Fallback to router")} · ${run.modelName}`
        : tx("已回退调度模型", "Fallback to router");
      metaBadge.hidden = false;
    } else if (run.engine === "router" && run.modelName) {
      metaBadge.textContent = `${tx("调度模型", "Router")} · ${run.modelName}`;
      metaBadge.hidden = false;
    } else {
      metaBadge.hidden = true;
    }
  }

  function larkTargetKind(id) {
    const it = model.item(id);
    if (!it) return "";
    if (it.confirm_target === "lark-gif" || it.starter_id === "pro-gif-intro" || it.id === "pro-gif-intro") return "lark-gif";
    if (it.confirm_target === "lark") return "lark";
    return "";
  }

  function larkConvSupportsGif(c) {
    return c && (c.send_media === "images" || c.send_media === "all");
  }

  function larkConvNoFooter(c) {
    return !c || !!c.no_footer || c.send_as === "bot" || !!c.owner;
  }

  function larkSenderIdentity(c) {
    return (c?.send_as === "bot" || c?.owner)
      ? tx("机器人身份", "Bot identity")
      : tx("你本人身份", "Your own identity");
  }

  function syncLarkFooterRow(run) {
    const wrap = larkPanel.querySelector("[data-pb-lark-footer-wrap]");
    if (!wrap) return;
    const convs = run.larkConvs || [];
    const selectedConv = convs.find((c) => c.id === run.larkConvId) || null;
    const show = convs.length > 0 && (selectedConv ? !larkConvNoFooter(selectedConv) : convs.some((c) => !larkConvNoFooter(c)));
    wrap.hidden = !show;
    const cb = wrap.querySelector("[data-pb-lark-footer]");
    if (cb) {
      cb.checked = run.larkAiFooter !== false;
      cb.disabled = !!run.larkSending || !!run.larkUncertain;
    }
  }

  function syncLarkSendButton(run, targetKind) {
    const sendBtn = footer.querySelector('[data-preview-action="lark-confirm"]');
    if (!sendBtn) return;
    const conv = (run.larkConvs || []).find((c) => c.id === run.larkConvId);
    const mediaOk = targetKind !== "lark-gif" || (!!run.gifArtifact && larkConvSupportsGif(conv));
    sendBtn.disabled = !!run.larkSending || !!run.larkUncertain || !conv || !mediaOk;
    syncLarkFooterRow(run);
  }

  async function loadLarkPreviewTargets(run, targetKind) {
    larkPanel.hidden = false;
    larkPanel.innerHTML = `<div class="muted">${esc(tx("正在加载飞书接收列表…", "Loading Feishu recipients…"))}</div>`;
    let convs = [];
    try {
      const data = await (0, shared.api)("/api/inbox", { hub: false });
      convs = (data?.convs || []).filter((c) => {
        if ((c.ext !== "larkx" && c.ext !== "lark-bot") || !c.send_as || c.send_as === "none" || c.kind === "doc") return false;
        if (targetKind === "lark-gif" && !larkConvSupportsGif(c)) return false;
        return true;
      });
    } catch (err) {
      run.larkError = err?.message || tx("读取飞书会话失败", "Failed to load Feishu chats");
    }
    if (preview !== run || !dialog.open) return;
    run.larkConvs = convs;
    if (!convs.some((c) => c.id === run.larkConvId)) run.larkConvId = "";

    if (targetKind === "lark-gif" && !run.gifArtifact) {
      try {
        run.gifArtifact = await (0, shared.api)("/api/prompt-buttons/gif", {
          body: { title: model.label(run.id), text: run.reply },
          hub: false,
        });
      } catch (err) {
        run.gifError = err?.message || tx("生成动图失败", "GIF generation failed");
      }
    }
    if (preview !== run || !dialog.open) return;
    renderLarkPanel(run, targetKind);
  }

  function renderLarkPanel(run, targetKind) {
    const convs = run.larkConvs || [];
    // Never pre-select a recipient automatically: require explicit user choice (R3 P1-3).
    const selectedId = convs.some((c) => c.id === run.larkConvId) ? run.larkConvId : "";
    run.larkConvId = selectedId;

    let gifHtml = "";
    if (targetKind === "lark-gif") {
      if (run.gifArtifact) {
        const kb = Math.max(1, Math.round((run.gifArtifact.size || 0) / 1024));
        gifHtml = `<div class="pb-gif-box" data-pb-gif-ready="1">
          <img class="pb-gif-preview" src="${esc(run.gifArtifact.data_url)}" alt="${esc(tx("四幕介绍动图预览", "4-scene intro GIF preview"))}">
          <div class="pb-gif-meta">
            <span>${esc(`${run.gifArtifact.name} · ${run.gifArtifact.frames || 4} ${tx("幕", "scenes")} · ${kb} KB`)}</span>
            <a class="btn small ghost" href="${esc(run.gifArtifact.data_url)}" download="${esc(run.gifArtifact.name)}">${esc(tx("下载 GIF", "Download GIF"))}</a>
            <button type="button" class="btn small ghost" data-preview-action="gif-regen">${esc(tx("重新生成", "Regenerate"))}</button>
          </div>
        </div>`;
      } else {
        gifHtml = `<div class="pb-gif-box"><span class="muted">${esc(run.gifError || tx("尚未生成 GIF 文件", "GIF not generated yet"))}</span>
          <button type="button" class="btn small" data-preview-action="gif-regen">${esc(tx("生成四幕 GIF", "Generate 4-scene GIF"))}</button></div>`;
      }
    }

    const emptyMsg = run.larkError || (targetKind === "lark-gif"
      ? tx("暂无支持发送动图/图片的飞书会话", "No Feishu chats supporting image/GIF attachments")
      : tx("暂无可发送的飞书会话，请先在「接入」启用并登录飞书扩展", "No writable Feishu chats available — enable Feishu in Extensions first"));

    const selectHtml = convs.length
      ? `<div class="pb-lark-row">
          <label class="pb-lark-lab" for="pb-lark-target-sel">${esc(tx("飞书接收对象", "Feishu recipient"))}</label>
          <select id="pb-lark-target-sel" data-pb-lark-target aria-label="${esc(tx("飞书接收对象", "Feishu recipient"))}">
            <option value=""${selectedId === "" ? " selected" : ""}>${esc(tx("请选择飞书接收对象…", "Select a Feishu recipient…"))}</option>
            ${convs.map((c) => {
              const kindTag = c.kind === "dm" ? tx("私聊", "DM") : tx("群聊", "Group");
              const label = `${c.name || c.chat || c.id} (${kindTag})`;
              return `<option value="${esc(c.id)}"${c.id === selectedId ? " selected" : ""}>${esc(label)}</option>`;
            }).join("")}
          </select>
        </div>`
      : `<div class="muted">${esc(emptyMsg)}</div>`;

    const footerLabel = globalThis.DuomuI18n?.t("inbox.attachAiFooter", null, "附带 AI 代答尾标")
      ?? tx("附带 AI 代答尾标", "Include AI footer");
    const footerHtml = convs.length
      ? `<div class="pb-lark-row pb-lark-footer-row" data-pb-lark-footer-wrap hidden>
          <label class="conv-draft-opt"><input type="checkbox" data-pb-lark-footer${run.larkAiFooter !== false ? " checked" : ""}${run.larkSending || run.larkUncertain ? " disabled" : ""}><span>${esc(footerLabel)}</span></label>
        </div>`
      : "";

    const statusHtml = run.larkUncertain
      ? `<div class="pb-preview-warn" role="alert" data-pb-lark-uncertain="1">${esc(run.larkUncertain)}</div>`
      : "";

    larkPanel.hidden = false;
    larkPanel.innerHTML = gifHtml + selectHtml + footerHtml + statusHtml;
    const sel = larkPanel.querySelector("[data-pb-lark-target]");
    if (sel) {
      shared.enhance?.(sel);
      sel.addEventListener("change", () => {
        run.larkConvId = convs.some((c) => c.id === sel.value) ? sel.value : "";
        syncLarkSendButton(run, targetKind);
      });
    }
    const footerCb = larkPanel.querySelector("[data-pb-lark-footer]");
    if (footerCb) {
      footerCb.addEventListener("change", () => {
        run.larkAiFooter = footerCb.checked;
      });
    }
    syncLarkSendButton(run, targetKind);
  }

  function renderReady(run) {
    clearWaitTimer(run);
    window.duomuRichText.replaceThread(body, shared.md(run.reply, { rich: true, session: true }));
    updatePreviewMeta(run);
    const target = destination(run.context);
    const larkKind = larkTargetKind(run.id);
    const btn = (id, label, cls = "", extra = "") => `<button type="button" class="btn ${cls}" data-preview-action="${id}"${extra}>${label}</button>`;
    if (larkKind) {
      footer.innerHTML = btn("copy", tx("复制", "Copy"))
        + (target ? btn("draft", target.fallback ? tx("塞回主会话", "Add to main chat") : tx("塞回输入框", "Add to composer")) : "")
        + btn("lark-confirm", larkKind === "lark-gif" ? tx("发送动图到飞书…", "Send GIF to Feishu…") : tx("发送到飞书…", "Send to Feishu…"), "primary", " disabled");
      void loadLarkPreviewTargets(run, larkKind);
      return;
    }
    larkPanel.hidden = true;
    larkPanel.innerHTML = "";
    footer.innerHTML = btn("copy", tx("复制", "Copy"))
      + (target ? btn("draft", target.fallback ? tx("塞回主会话", "Add to main chat") : tx("塞回输入框", "Add to composer")) : "")
      + (target?.form?._sendText && !target.fallback ? btn("send", tx("直接发送", "Send"), "primary") : "");
  }

  async function requestPreview(run) {
    clearWaitTimer(run);
    const request = new AbortController();
    run.request = request;
    run.reply = "";
    run.gifArtifact = null;
    run.gifError = "";
    run.larkError = "";
    run.larkConvId = "";
    run.larkAiFooter = true;
    run.larkSending = false;
    run.larkUncertain = "";
    run.streaming = true;
    let firstChunkShown = false;
    const startedAt = Date.now();
    larkPanel.hidden = true;
    larkPanel.innerHTML = "";
    const deadline = setTimeout(() => request.abort(), 130_000);
    footer.innerHTML = `<button type="button" class="btn" data-preview-action="close">${esc(tx("取消", "Cancel"))}</button>`;
    body.innerHTML = `<div class="pb-preview-loading" role="status" aria-live="polite">
      <span class="pb-spin" aria-hidden="true"></span>
      <div class="pb-preview-loading-text">
        <span class="pb-preview-stage" data-pb-stage>${esc(tx("正在连接预览模型…", "Connecting to preview model…"))}</span>
        <span class="muted" data-pb-elapsed>${esc(tx("已等待 0s", "Elapsed 0s"))}</span>
      </div>
    </div>`;
    body.setAttribute("aria-busy", "true");
    run.waitTimer = setInterval(() => {
      if (preview !== run || !dialog.open || firstChunkShown) {
        clearWaitTimer(run);
        return;
      }
      const secs = Math.max(0, Math.floor((Date.now() - startedAt) / 1000));
      const stageEl = body.querySelector("[data-pb-stage]");
      const elapsedEl = body.querySelector("[data-pb-elapsed]");
      if (stageEl && secs >= 3) {
        stageEl.textContent = tx("模型思考中…", "Thinking…");
      }
      if (elapsedEl) {
        elapsedEl.textContent = tx(`已等待 ${secs}s`, `Elapsed ${secs}s`);
      }
    }, 1000);
    try {
      const res = await fetch("/api/prompt-preview", {
        method: "POST",
        headers: { "Content-Type": "application/json", Accept: "text/event-stream" },
        body: JSON.stringify({ quote: run.quote, question: run.question, stream: true }),
        signal: request.signal,
        credentials: "same-origin",
      });
      if (preview !== run || !dialog.open) return;
      if (!isCurrent(run.context)) return close();
      const ct = (res.headers.get("Content-Type") || "").toLowerCase();
      if (!res.ok) {
        let data = {};
        try { data = await res.json(); } catch {}
        throw Object.assign(new Error(data.error || res.statusText || `HTTP ${res.status}`), { status: res.status, code: data.code });
      }
      if (ct.includes("text/event-stream") && res.body) {
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";
        let eventName = "";
        let dataLines = [];
        let gotDone = false;

        const dispatchEvent = (name, rawData) => {
          if (!rawData) return;
          let parsed = null;
          try { parsed = JSON.parse(rawData); } catch { return; }
          if (name === "meta") {
            run.engine = parsed.engine || "";
            run.modelName = parsed.model || "";
            run.fallback = !!parsed.fallback;
            updatePreviewMeta(run);
          } else if (name === "chunk") {
            if (typeof parsed.delta === "string" && parsed.delta) {
              if (!firstChunkShown) {
                firstChunkShown = true;
                clearWaitTimer(run);
                footer.innerHTML = `<span class="pb-stream-status"><span class="pb-spin" aria-hidden="true"></span>${esc(tx("正在流式输出…", "Streaming…"))}</span><button type="button" class="btn" data-preview-action="close">${esc(tx("取消", "Cancel"))}</button>`;
              }
              run.reply += parsed.delta;
              window.duomuRichText.replaceThread(body, shared.md(run.reply, { rich: true, session: true }));
            }
          } else if (name === "done") {
            gotDone = true;
            if (typeof parsed.reply === "string" && parsed.reply) run.reply = parsed.reply;
            if (parsed.engine) run.engine = parsed.engine;
            if (parsed.model) run.modelName = parsed.model;
            if (typeof parsed.fallback === "boolean") run.fallback = parsed.fallback;
          } else if (name === "error") {
            throw Object.assign(new Error(parsed.error || tx("预览生成失败", "Preview failed")), { code: parsed.code, truncated: !!parsed.truncated });
          }
        };

        try {
          for (;;) {
            const { value, done } = await reader.read();
            if (value) buffer += decoder.decode(value, { stream: !done });
            const lines = buffer.split(/\r?\n/);
            buffer = done ? "" : lines.pop();
            for (const line of lines) {
              if (line === "") {
                if (dataLines.length) {
                  dispatchEvent(eventName || "message", dataLines.join("\n"));
                  eventName = "";
                  dataLines = [];
                }
              } else if (line.startsWith("event:")) {
                eventName = line.slice(6).trim();
              } else if (line.startsWith("data:")) {
                dataLines.push(line.slice(5).trimStart());
              }
            }
            if (done) {
              if (dataLines.length) dispatchEvent(eventName || "message", dataLines.join("\n"));
              break;
            }
          }
        } finally {
          reader.releaseLock();
        }
        if (preview !== run || !dialog.open) return;
        if (!isCurrent(run.context)) return close();
        // P1-2: Never treat a truncated stream (EOF without application-level done) as complete!
        if (!gotDone) {
          throw new Error(tx("预览流式中断，内容不完整，请重试", "Preview stream interrupted before completion — please retry"));
        }
        if (!run.reply.trim()) {
          throw new Error(tx("预览未返回有效内容，请重试", "Preview returned empty content — please retry"));
        }
        run.streaming = false;
        renderReady(run);
        return;
      }

      // JSON response fallback (e.g. non-streaming servers or test stubs)
      const data = await res.json();
      if (preview !== run || !dialog.open) return;
      if (!isCurrent(run.context)) return close();
      run.reply = data.reply || "";
      run.engine = data.engine || "";
      run.modelName = data.model || "";
      run.fallback = !!data.fallback;
      run.streaming = false;
      renderReady(run);
    } catch (err) {
      clearWaitTimer(run);
      if (preview !== run || !dialog.open) return;
      run.streaming = false;
      larkPanel.hidden = true;
      larkPanel.innerHTML = "";
      const errMsg = request.signal.aborted ? tx("生成超时", "Preview timed out") : shared.asideErrorMessage(err);
      if (run.reply.trim()) {
        window.duomuRichText.replaceThread(body, shared.md(run.reply, { rich: true, session: true }));
        body.insertAdjacentHTML("beforeend", `<div class="pb-preview-warn" role="alert">${esc(errMsg)}</div>`);
      } else {
        body.innerHTML = `<div class="pb-preview-warn pb-preview-error" role="alert">${esc(errMsg)}</div>`;
      }
      footer.innerHTML = `<button type="button" class="btn" data-preview-action="close">${esc(tx("关闭", "Close"))}</button><button type="button" class="btn primary" data-preview-action="retry">${esc(tx("重试", "Retry"))}</button>`;
    } finally {
      clearWaitTimer(run);
      clearTimeout(deadline);
      if (preview === run) {
        run.request = null;
        body.removeAttribute("aria-busy");
      }
    }
  }

  dialog.addEventListener("click", async (event) => {
    const action = event.target.closest("[data-preview-action]")?.dataset.previewAction;
    const run = preview;
    if (event.target === dialog || action === "close") return close();
    if (!run || !action) return;
    if (action === "retry") return requestPreview(run);
    if (action === "gif-regen") {
      run.gifArtifact = null;
      run.gifError = "";
      await loadLarkPreviewTargets(run, "lark-gif");
      return;
    }
    if (action === "lark-confirm") {
      if (run.larkSending || run.larkUncertain) return;
      const conv = (run.larkConvs || []).find((c) => c.id === run.larkConvId);
      if (!conv) {
        shared.toast(tx("请先选择一个飞书接收对象", "Select a Feishu recipient first"), "attn");
        return;
      }
      const larkKind = larkTargetKind(run.id);
      if (larkKind === "lark-gif" && (!run.gifArtifact || !larkConvSupportsGif(conv))) {
        shared.toast(tx("当前会话不支持发送动图，请重新选择接收对象", "This chat does not support GIF attachments — choose another recipient"), "attn");
        syncLarkSendButton(run, larkKind);
        return;
      }
      const recipientName = conv.name || conv.chat || conv.id;
      const chatKind = conv.kind === "dm" ? tx("私聊", "DM") : tx("群聊", "Group");
      const senderId = larkSenderIdentity(conv);
      const excerpt = run.reply.trim().slice(0, 120) + (run.reply.trim().length > 120 ? "…" : "");
      const bodyMsg = run.gifArtifact
        ? tx(`接收对象：${recipientName}（${chatKind}）\n发送身份：${senderId}\n附件：${run.gifArtifact.name}\n\n${excerpt}`, `Recipient: ${recipientName} (${chatKind})\nSender: ${senderId}\nAttachment: ${run.gifArtifact.name}\n\n${excerpt}`)
        : tx(`接收对象：${recipientName}（${chatKind}）\n发送身份：${senderId}\n\n${excerpt}`, `Recipient: ${recipientName} (${chatKind})\nSender: ${senderId}\n\n${excerpt}`);
      const ok = await shared.ask({
        title: tx("确认发往飞书", "Confirm send to Feishu"),
        text: bodyMsg,
        ok: tx("确认发送", "Send now"),
      });
      if (!ok || preview !== run || !dialog.open || run.larkSending || run.larkUncertain) return;
      run.larkSending = true;
      const sendBtn = footer.querySelector('[data-preview-action="lark-confirm"]');
      if (sendBtn) {
        sendBtn.disabled = true;
        shared.busy?.(sendBtn, true);
      }
      syncLarkFooterRow(run);
      const includeFooter = !larkConvNoFooter(conv) && run.larkAiFooter !== false;
      const payload = { id: conv.id, text: run.reply, ai_footer: includeFooter };
      if (run.gifArtifact) {
        payload.files = [{ path: run.gifArtifact.path, name: run.gifArtifact.name, mime: run.gifArtifact.mime || "image/gif" }];
      }
      try {
        const res = await (0, shared.api)("/api/inbox/reply", { body: payload, hub: false });
        if (preview !== run) return;
        const state = String(res?.state || "").toLowerCase();
        const reason = String(res?.reason || "").trim();
        if (state === "sent") {
          const sentMsg = (conv.send_as === "bot" || conv.owner)
            ? tx(`已以机器人身份发送到飞书「${recipientName}」`, `Sent as bot to Feishu "${recipientName}"`)
            : tx(`已发送到飞书「${recipientName}」`, `Sent to Feishu "${recipientName}"`);
          shared.toast(sentMsg);
          close();
        } else if (state === "deferred" || state === "pending") {
          shared.toast(reason || tx("已提交，稍后送达", "Submitted — will be delivered shortly"), "attn");
          close();
        } else {
          const uncertainMsg = reason
            ? (reason.includes("未确认") || /unconfirm|uncertain/i.test(reason) ? reason : tx(`投递结果未确认：${reason}（请先在飞书核对，切勿重复发送）`, `Delivery unconfirmed: ${reason} (check Feishu before resending)`))
            : tx("投递结果未确认，请先在飞书核对，切勿重复发送", "Delivery unconfirmed — check Feishu before resending");
          run.larkUncertain = uncertainMsg;
          shared.toast(uncertainMsg, "attn");
          if (dialog.open) renderLarkPanel(run, larkKind);
        }
      } catch (err) {
        shared.toast(err.message, "attn");
      } finally {
        run.larkSending = false;
        if (sendBtn) shared.busy?.(sendBtn, false);
        if (preview === run && dialog.open) syncLarkSendButton(run, larkKind);
      }
      return;
    }
    if (action === "copy") {
      const ok = await shared.copyText(run.reply, dialog);
      shared.toast(ok ? tx("已复制", "Copied") : tx("复制失败", "Copy failed"), ok ? "" : "attn");
      return;
    }
    const target = destination(run.context);
    if (!target) return close();
    close();
    if (action === "draft") await writeDraft(target, run.reply);
    else if (target.form?._sendText && !target.fallback) {
      try { await target.form._sendText(run.reply, { includeReply: false }); }
      catch (err) { shared.toast(err.message, "attn"); }
    }
  });

  function messageRawSource(node, thread, kind) {
    if (kind === "super" || kind === "topic") {
      const id = node.closest("[data-id]")?.dataset.id;
      const entries = kind === "topic" ? shared.topicReaderEntries : shared.chatEntries();
      return entries.find((e) => e.id === id)?.text || "";
    }
    const msg = node.closest(".ext-msg-wrap")?.querySelector(".msg");
    if (!msg) return "";
    const id = msg.dataset.id;
    // The messages on screen: newer ones can be waiting for a press to end.
    return (thread._renderedMsgs || shared.threadMsgs(thread)).find((m) => shared.nonMainShare.virtualId(m) === id)?.text || "";
  }

  function messageSource(node, thread, kind) {
    return model.stripAllMarkers(messageRawSource(node, thread, kind));
  }

  document.addEventListener("click", (event) => {
    if (event.target.closest("[data-pb-overflow-finder]")) {
      openFinder();
      return;
    }
    const button = event.target.closest("[data-prompt-button]");
    if (!button || button.closest(".qbar")) return;
    const id = button.dataset.promptButton;
    const it = model.item(id);
    if (!it || !it.enabled) return;
    const form = button.closest("form");
    const asideForm = form?.closest(".aside-sheet") ? form : null;
    const thread = button.closest("#super-thread, #run-thread, #thread, #x-thread");
    const runKind = shared.topicReaderName ? "topic" : "super";
    const kind = asideForm ? "aside"
      : Object.keys(forms).find((key) => form?.matches(forms[key]))
      || ({ "super-thread": "super", "run-thread": runKind, thread: "pane", "x-thread": "ext" })[thread?.id];
    const inbox = button.closest(".conv-cbox")?.querySelector("[data-conv-input], [data-conv-draft-text], [data-gh-input], [data-doc-input]")
      || button.closest(".conv-dock-body")?.querySelector("[data-conv-input], [data-conv-draft-text], [data-gh-input], [data-doc-input]");
    const surface = button.dataset.promptSurface || (inbox ? "inbox" : "");
    const effectiveMode = model.modeForSurface(id, surface);
    let quote = "";
    let sourceMsg = null;
    if (thread && button.closest(".msg-acts")) {
      const cleanText = messageSource(button, thread, kind);
      const msgEl = (kind === "super" || kind === "topic")
        ? button.closest("[data-id]")
        : button.closest(".ext-msg-wrap")?.querySelector(".msg");
      if (cleanText) {
        const who = (kind === "super" || kind === "topic") ? "Duomu" : "Agent";
        sourceMsg = { el: msgEl, id: msgEl?.dataset?.id || "", kind, who, text: cleanText };
      }
    }
    if (effectiveMode === "preview") {
      const code = button.closest(".md-code")?.querySelector("code");
      const inboxCard = (inbox || button)?.closest(".conv-card");
      if (code) quote = code.textContent;
      else if (thread) quote = sourceMsg?.text || messageSource(button, thread, kind);
      else if (inboxCard) quote = [...inboxCard.querySelectorAll(".conv-bubble, .gh-body .msg, .gh-tl-body")]
        .slice(-12).map((node) => node.textContent.trim()).filter(Boolean).join("\n\n");
      else if (form) {
        if (it.input_source === "latest") quote = latestAssistantMessageText(kind || "super");
        else quote = (form.querySelector("textarea")?.value || "").trim();
      }
    }
    void act(id, quote, kind, inbox, button.closest(".prompt-buttons-dock"), asideForm, {
      forceDraft: event.metaKey || event.ctrlKey,
      surface,
      sourceMsg: effectiveMode === "preview" ? null : sourceMsg,
    }).catch((err) => shared.toast(err.message, "attn"));
  });

  window.DuomuI18n?.onChange?.(() => sync(true));
  addEventListener("hashchange", () => requestAnimationFrame(() => sync()));
  addEventListener("resize", () => sync(false));
  sync();
});
