duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get superSig() { return superSig; }, set superSig(value) { superSig = value; },
    get lastRouter() { return lastRouter; }, set lastRouter(value) { lastRouter = value; },
    get lastRouterModel() { return lastRouterModel; }, set lastRouterModel(value) { lastRouterModel = value; },
    get renderRouterModel() { return renderRouterModel; },
    get workerChatter() { return workerChatter; },
    get inboxPendingHref() { return inboxPendingHref; },
    get quietChatEvent() { return quietChatEvent; },
    get quietChatReveal() { return quietChatReveal; }, set quietChatReveal(value) { quietChatReveal = value; },
    get routerQueueSummary() { return routerQueueSummary; },
    get pendingSays() { return pendingSays; },
    get talkKey() { return talkKey; },
    get runs() { return runs; }, set runs(value) { runs = value; },
    get runOpen() { return runOpen; }, set runOpen(value) { runOpen = value; },
    get drawn() { return drawn; }, set drawn(value) { drawn = value; },
    get dismissedLocal() { return dismissedLocal; },
    get deferredLocal() { return deferredLocal; },
    get dismissedAt() { return dismissedAt; },
    get settledTrayOpen() { return settledTrayOpen; },
    get toggleSettledTray() { return toggleSettledTray; },
    get justSettled() { return justSettled; },
    get markJustSettled() { return markJustSettled; },
    get ICON_PIN() { return ICON_PIN; },
    get pendingOpen() { return pendingOpen; }, set pendingOpen(value) { pendingOpen = value; },
    get flashEntry() { return flashEntry; }, set flashEntry(value) { flashEntry = value; },
    get jumpSeq() { return jumpSeq; }, set jumpSeq(value) { jumpSeq = value; },
    get superJumpBack() { return superJumpBack; }, set superJumpBack(value) { superJumpBack = value; },
    get superJumping() { return superJumping; }, set superJumping(value) { superJumping = value; },
    get scrollToAsync() { return scrollToAsync; },
    get rememberSuperJumpBack() { return rememberSuperJumpBack; },
    get returnToSuperRead() { return returnToSuperRead; },
    get superJumpBackTop() { return superJumpBackTop; },
    get superJumpStage() { return superJumpStage; },
    get superJumpPointsUp() { return superJumpPointsUp; },
    get updateSuperJump() { return updateSuperJump; },
    get superAtBottom() { return superAtBottom; },
    get markSuperRead() { return markSuperRead; },
    get advanceReadByScroll() { return advanceReadByScroll; },
    get reachedSkippedAnchor() { return reachedSkippedAnchor; },
    get saveSuperRead() { return saveSuperRead; },
    get superMessage() { return superMessage; },
    get loadSuperReadAnchor() { return loadSuperReadAnchor; },
    get openSuperRead() { return openSuperRead; },
    get activePending() { return activePending; },
    get answersPending() { return answersPending; },
    get clientPinSummary() { return clientPinSummary; },
    get activePinned() { return activePinned; },
    get activeDeferred() { return activeDeferred; },
    get togglePin() { return togglePin; },
    get deferPending() { return deferPending; },
    get deferAsk() { return deferAsk; },
    get isAskDeferred() { return isAskDeferred; },
    get clearDeferredPinOptimistic() { return clearDeferredPinOptimistic; },
    get mutedAsksLocal() { return mutedAsksLocal; },
    get inboxClearedLocal() { return inboxClearedLocal; },
    get reconcileClearPendingLocal() { return reconcileClearPendingLocal; },
    get panePrompts() { return panePrompts; },
    get inboxPendingItems() { return inboxPendingItems; },
    get clearablePendingItems() { return clearablePendingItems; },
    get replyHref() { return replyHref; },
    get renderPendingBar() { return renderPendingBar; },
    get dismissPending() { return dismissPending; },
    get dismissReplyReminder() { return dismissReplyReminder; },
    get openClearPendingSheet() { return openClearPendingSheet; },
    get closeClearPendingSheet() { return closeClearPendingSheet; },
    get renderClearPendingSheet() { return renderClearPendingSheet; },
    get toggleClearSheetItem() { return toggleClearSheetItem; },
    get toggleClearSheetGroup() { return toggleClearSheetGroup; },
    get confirmClearPending() { return confirmClearPending; },
    get unmuteAsk() { return unmuteAsk; },
  };

  // ───────────────────────────── Duomu (super-agent) view
  let superSig = "", lastRouter = null, lastRouterModel = "";
  // Which model Duomu itself runs with, next to its status.
  async function renderRouterModel(r) {
    const el = (0, shared.$)("#router-model");
    lastRouter = r;
    const apply = (0, shared.$)("#router-apply");
    apply.hidden = !r.pending;
    apply.disabled = !!(r.switch_to || r.handover);
    const key = [r.kind, r.model, r.effort, r.machine, r.alias, shared.modelGen, globalThis.DuomuI18n?.getLang?.() || "zh"].join("|");
    if (el._key === key) return;
    el._key = key;
    let model = r.model, effort = r.effort;
    if (!model || !effort) {
      if (r.alias) {
        const alias = await (0, shared.aliasNamed)(r.machine, r.alias);
        const pinned = (0, shared.aliasRuns)(alias);
        model ||= pinned;
        if (model === pinned) effort ||= alias.effort;
      } else if (r.kind) {
        const info = await (0, shared.modelsFor)((0, shared.shortKind)(r.kind), r.machine || "");
        model ||= info.default;
        effort ||= info.default_effort;
      }
    }
    if (el._key !== key) return;
    lastRouterModel = model || "";
    const parts = [];
    const defSuf = globalThis.DuomuI18n?.t("chat.defaultSuffix") ?? "（默认）";
    if (model) parts.push((0, shared.esc)((0, shared.modelName)(model)) + (r.model || r.alias ? "" : (0, shared.esc)(defSuf)));
    if (effort) parts.push((0, shared.esc)(globalThis.DuomuI18n?.t("chat.effortPrefix") ?? "思考 ") + (0, shared.esc)(shared.EFFORT_LABEL[effort] || effort) + (r.effort || r.alias ? "" : (0, shared.esc)(defSuf)));
    el.innerHTML = parts.join(" · ");
    // The composer's switch chip names Duomu's own agent and model.
    const chip = (0, shared.$)("#t-router .pv");
    if (chip) chip.innerHTML = `<span class="pi">${shared.GLYPHS[(0, shared.shortKind)(r.kind)] || ""}</span><span class="pt">Duomu${model ? " · " + (0, shared.esc)((0, shared.modelName)(model)) : ""}</span>`;
    const mPart = model ? (globalThis.DuomuI18n?.t("chat.modelTitleModel", { model }) ?? ("：" + model)) : "";
    const ePart = effort ? (globalThis.DuomuI18n?.t("chat.modelTitleEffort", { effort }) ?? ("，思考强度 " + effort)) : "";
    el.title = globalThis.DuomuI18n?.t("chat.modelTitle", { model: mPart, effort: ePart }) ?? `Duomu 自己用的模型${mPart}${ePart}（自动化 → 设置 → Duomu 自己）`;
    if (shared.view === "collie") (0, shared.maybeRefreshHeaderStatus)();
  }
  // A worker's comings and goings: its spawn line shows where it stands, and
  // a dialog waiting on the human shows as a card below. Reports and errors stay.
  const CHATTER = /\s(完成了一轮|等你确认|已停止|已退出|回来了（herdr 恢复了它的窗格）)$/;
  const workerChatter = (e) => e.ref && e.ref !== shared.ROUTER && (e.tone === "done" || e.tone === "info" || e.tone === "blocked") && !e.text?.startsWith(e.ref + " 回报：") && CHATTER.test(e.text);
  let quietChatReveal = "";
  // These are the routine, unlinked notices emitted by report, dream and
  // handover. Linked history entries, blocked reports and failures stay visible.
  const routineMaintenance = /^(?:Duomu|Collie) (?:睡一会儿，回顾最近的对话|醒了[。，]|的上下文用了 \d+%，正在把要记住的事写进记忆|正在写入记忆，交接后|换了一个新会话，记忆已交接|正在换新会话，已同步原有记忆)/;
  const blockedReportPrefix = /^\s*BLOCKED[ \t]*[:：]/i;
  function quietChatEvent(e) {
    if (e.role !== "event") return false;
    if (e.tone === "done" && e.ref && e.text?.startsWith(e.ref + " 回报：")) {
      return !blockedReportPrefix.test(e.text.slice(e.ref.length + " 回报：".length));
    }
    return e.tone === "info" && !e.ref && routineMaintenance.test(e.text);
  }
  // Messages waiting for Duomu itself (an older hub only counts them all).
  const routerQueued = () => shared.sup.queued_router ?? shared.sup.queued;
  function routerQueueSummary(active) {
    const queued = routerQueued();
    return shared.sup.paused ? (globalThis.DuomuI18n?.t("chat.paused") ?? "已暂停投递") : queued > 0 ? (globalThis.DuomuI18n?.t("chat.queuedCount", { n: queued }) ?? `${queued} 条事件排队中`) : (0, shared.activeWorkerSummary)(active);
  }
  // Messages you sent that the hub's stream hasn't shown yet.
  const pendingSays = [];
  // A message's key for runs of replies: its id, or a stand-in until it has one.
  let talkSeq = 0;
  const talkKey = (e) => e.id || (e._k ||= "l" + ++talkSeq);
  // Runs of replies as last drawn (threads.js).
  let runs = duomuThreads.group([], talkKey);
  // The run open beside the chat: its first message, and the one it was
  // opened at, which finds the run again when an earlier first message loads.
  let runOpen = null;
  // The messages, pins, quick replies and worker links from the last draw.
  let drawn = { allEntries: [], pinIds: new Set(), deferredIds: new Set(), replyOpts: () => "", workerLinks: () => [] };
  // Items dismissed locally via × before the hub's next stream frame lands.
  const dismissedLocal = new Set();
  // Optimistic defer-to-pin toggles before the hub's next stream frame lands: id -> { deferred, item, pendingItem }.
  const deferredLocal = new Map();
  const mutedAsksLocal = new Map();
  // Optimistic hide for conversations the hub confirmed marked read. The TTL
  // guarantees a failed snapshot refresh can never hide an item for good.
  const inboxClearedLocal = new Map();
  const LOCAL_MUTE_TTL_MS = 5000;
  const LOCAL_INBOX_CLEAR_TTL_MS = 30000;
  function reconcileClearPendingLocal(supSnap, agents) {
    if (supSnap?.livePending) {
      const ids = new Set((supSnap.pending || []).map((p) => p?.id));
      const deferredIds = new Set();
      for (const p of supSnap.pinned || []) {
        if (p?.id && p.deferred) {
          ids.add(p.id);
          deferredIds.add(p.id);
        }
      }
      for (const id of dismissedLocal) {
        if (!ids.has(id)) dismissedLocal.delete(id);
      }
      for (const [id, loc] of deferredLocal) {
        if (deferredIds.has(id) === loc.deferred) deferredLocal.delete(id);
      }
    }
    if (supSnap && Array.isArray(supSnap.inbox_pending)) {
      const inboxIds = new Set(supSnap.inbox_pending.map((c) => c?.id));
      const nowMs = Date.now();
      for (const [id, expireAt] of inboxClearedLocal) {
        if (!inboxIds.has(id) || nowMs > expireAt) inboxClearedLocal.delete(id);
      }
    }
    if (Array.isArray(agents)) {
      const byPane = new Map(agents.map((a) => [a.pane_id, a]));
      const nowMs = Date.now();
      for (const [pane, rec] of mutedAsksLocal) {
        const a = byPane.get(pane);
        if (!a || a.status !== "blocked" || a.ask_muted || (a.ask_sig && rec?.sig && a.ask_sig !== rec.sig) || (rec?.until && nowMs > rec.until)) {
          mutedAsksLocal.delete(pane);
        }
      }
    }
  }
  const DISMISSED_AT_KEY = "duomu.settledAckAt.v1";
  const DISMISSED_AT_MAX = 200;
  function readDismissedTimes() {
    const records = new Map();
    try {
      const raw = globalThis.localStorage?.getItem(DISMISSED_AT_KEY);
      if (raw) {
        const obj = JSON.parse(raw);
        if (obj && typeof obj === "object") {
          for (const [id, value] of Object.entries(obj)) {
            if (typeof value === "string" && value) records.set(id, value);
            else if (value?.kind === "reply" && typeof value.at === "string" && value.at) records.set(id, value);
          }
        }
      }
    } catch {}
    return records;
  }
  function persistDismissedAt() {
    try {
      while (dismissedAt.size > DISMISSED_AT_MAX) {
        const oldest = dismissedAt.keys().next().value;
        if (oldest === undefined) break;
        dismissedAt.delete(oldest);
      }
      if (dismissedAt.size) globalThis.localStorage?.setItem(DISMISSED_AT_KEY, JSON.stringify(Object.fromEntries(dismissedAt)));
      else globalThis.localStorage?.removeItem(DISMISSED_AT_KEY);
    } catch {}
  }
  const dismissedAt = readDismissedTimes();
  const settledTrayOpen = new Set();
  function toggleSettledTray(id, scope = "main") {
    if (!id) return false;
    const key = `${scope}:${id}`;
    if (settledTrayOpen.has(key)) { settledTrayOpen.delete(key); return false; }
    settledTrayOpen.add(key);
    return true;
  }
  const justSettled = new Map();
  function markJustSettled(id) {
    if (!id) return;
    const prev = justSettled.get(id);
    if (prev) clearTimeout(prev);
    justSettled.set(id, setTimeout(() => { justSettled.delete(id); }, 600));
  }
  const ICON_X = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M7 7l10 10M17 7L7 17"/></svg>`;
  const ICON_PIN = duomuIcons.svg("pin");
  let pendingOpen = false, pendingBarSig = "", pendingListSig = "", flashEntry = { id: "", until: 0 }, jumpSeq = 0;
  let superJumpBack = null, superJumping = null;
  const SUPER_JUMP_DIST = 160;

  function scrollToAsync(sc, top, behavior = "smooth") {
    const res = sc.scrollTo({ top, behavior });
    if (res instanceof Promise) return res;
    if (behavior !== "smooth" || Math.abs(sc.scrollTop - top) < 2) return Promise.resolve();
    return new Promise((resolve) => {
      let tid;
      const done = () => {
        clearTimeout(tid);
        sc.removeEventListener("scrollend", done);
        sc.removeEventListener("scroll", onScroll);
        resolve();
      };
      const onScroll = () => { clearTimeout(tid); tid = setTimeout(done, 110); };
      sc.addEventListener("scrollend", done, { once: true });
      sc.addEventListener("scroll", onScroll, { passive: true });
      tid = setTimeout(done, 120);
    });
  }
  function rememberSuperJumpBack(sc) {
    const snap = shared.mainChatScroll?.captureSnapshot?.();
    const anchor = snap?.anchorId ? { anchorId: snap.anchorId, anchorOffset: snap.anchorOffset }
      : (0, shared.captureDuomuAnchor)(sc, true);
    superJumpBack = anchor && { ...anchor, history: shared.readingHistory };
  }
  function superJumpBackTop(sc) {
    if (!superJumpBack) return null;
    const anchor = (0, shared.duomuAnchorElement)(superJumpBack);
    if (!anchor) {
      if (superJumpBack.history) return null;
      superJumpBack = null;
      return null;
    }
    const top = Math.max(0, (0, shared.duomuAnchorTop)(sc, superJumpBack, anchor));
    const bottom = sc.scrollHeight - sc.clientHeight;
    if (shared.readingHistory) return Math.min(top, Math.max(0, bottom));
    return top < bottom - 4 ? top : null;
  }
  async function returnToSuperRead(sc, backTop, current, smooth, token) {
    if (backTop === null) {
      const bookmark = superJumpBack;
      const found = await (0, shared.loadAround)(bookmark.anchorId, current);
      if (!current() || superJumpBack !== bookmark) return false;
      if (found === null || (found && !(0, shared.duomuAnchorElement)(bookmark))) {
        superJumpBack = null;
        if (found) {
          (0, shared.toast)(globalThis.DuomuI18n?.t("chat.msgGone") ?? "这条消息已经不在这里");
          (0, shared.renderSuper)({ scrollBottom: true });
        }
        return false;
      }
      if (!found) return false;
    }
    const target = backTop ?? superJumpBackTop(sc);
    if (!current() || target === null) return false;
    const res = await shared.mainChatScroll.scrollToTarget(token, {
      top: target,
      behavior: smooth ? "smooth" : "auto",
      resolveTop: () => superJumpBackTop(sc),
    });
    if (res.cancelled || !current()) return false;
    const top = superJumpBackTop(sc);
    if (top === null) return false;
    return shared.mainChatScroll.land(token, {
      mode: "anchor",
      id: superJumpBack?.anchorId || "",
      viewportY: (0, shared.duomuAnchorElement)(superJumpBack)?.getBoundingClientRect().top,
    });
  }
  function superJumpStage(sc, backTop) {
    const readStage = shared.superRead.stage();
    if (readStage === "unread-return") return "unread-return";
    if (readStage === "unread") return "unread";
    if (superAtBottom(sc) && (superJumpBack?.history || backTop !== null && backTop < sc.scrollTop - 4)) return "return";
    return "bottom";
  }
  function superJumpPointsUp(sc, stage) {
    if (stage === "return" || stage === "unread-return") return true;
    if (stage !== "unread") return false;
    const divider = (0, shared.$)("#super-unread-separator");
    return !divider || divider.getBoundingClientRect().top < sc.getBoundingClientRect().top + 16;
  }
  function updateSuperJump() {
    const btn = (0, shared.$)("#super-jump"), sc = (0, shared.$)("#super-thread")?.parentElement;
    if (!btn || !sc) return;
    const pad = (typeof shared.optCompose !== "undefined" && shared.optCompose?.collapsePad?.()) || 0;
    const dist = (sc.scrollHeight - pad) - sc.scrollTop - sc.clientHeight;
    const backTop = superJumpBackTop(sc);
    const stage = superJumping?.stage || superJumpStage(sc, backTop);
    const unread = shared.superRead.waterline((0, shared.chatEntries)()).unread;
    const capped = unread > 99 ? "99+" : String(unread);
    const label = stage === "unread-return"
      ? (globalThis.DuomuI18n?.t("collie.jumpUnreadReturn", { n: capped }) ?? `回到未读（${capped} 条）`)
      : stage === "unread" ? (globalThis.DuomuI18n?.t("collie.jumpUnread") ?? "跳到未读起点")
        : stage === "return" ? (globalThis.DuomuI18n?.t("collie.jumpReturn") ?? "返回上次阅读位置")
          : (globalThis.DuomuI18n?.t("collie.jumpLatest") ?? "跳到最新消息");
    btn.dataset.stage = stage;
    btn.classList.toggle("points-up", superJumping?.pointsUp ?? superJumpPointsUp(sc, stage));
    btn.title = label;
    btn.setAttribute("aria-label", unread ? (globalThis.DuomuI18n?.t("collie.jumpUnreadAria", { label, n: unread }) ?? `${label}，${unread} 条未读`) : label);
    const badge = (0, shared.$)("#super-unread-count");
    badge.hidden = !unread || stage === "unread-return";
    badge.textContent = capped;
    const text = (0, shared.$)("#super-jump-label");
    if (text) {
      text.hidden = stage !== "unread-return";
      if (!text.hidden) text.textContent = label;
    }
    const linked = typeof shared.optCompose !== "undefined" && !!shared.optCompose?.isLinked?.("main");
    const show = shared.view === "collie" && !pendingOpen && !linked &&
      (superJumping || unread > 0 || stage === "return" || stage === "unread-return" || shared.readingHistory || dist > (backTop !== null ? 4 : SUPER_JUMP_DIST));
    if (btn.hidden === !show) return;
    const hadFocus = !show && document.activeElement === btn;
    btn.hidden = !show;
    if (hadFocus) sc.focus({ preventScroll: true });
  }

  function superAtBottom(sc = (0, shared.viewScroller)("collie")) {
    const pad = (typeof shared.optCompose !== "undefined" && shared.optCompose?.collapsePad?.()) || 0;
    return !shared.readingHistory && !!sc?.clientHeight && (sc.scrollHeight - pad) - sc.scrollTop - sc.clientHeight <= 4;
  }
  function markSuperRead() {
    const latest = shared.superRead.read?.latest;
    if (!latest || shared.view !== "collie" || document.hidden || !superAtBottom() ||
        !shared.sup.entries.some((entry) => entry.id === latest)) return;
    if (shared.superRead.seeLatest()) (0, shared.renderSuper)({ scrollBottom: true });
    saveSuperRead();
  }
  // Progressive read: rows scrolled past the top edge advance the single local
  // cursor one entry at a time; reaching the bottom still marks everything read.
  // Intermediate advances are debounced to avoid a read POST and full redraw on
  // every scroll frame, while reaching the bottom commits immediately.
  const SCROLL_READ_DEBOUNCE_MS = 250;
  let scrollReadTimer = 0;
  function advanceReadByScroll(sc = (0, shared.viewScroller)("collie")) {
    if (shared.view !== "collie" || document.hidden || shared.readingHistory ||
        shared.chatSelectionActive() || shared.mainChatScroll?.navigating || !sc?.clientHeight) return;
    if (shared.superRead.skippedUnread) return;
    if (superAtBottom(sc)) {
      if (scrollReadTimer) { clearTimeout(scrollReadTimer); scrollReadTimer = 0; }
      markSuperRead();
      return;
    }
    const box = (0, shared.$)("#super-thread");
    const cutoff = sc.getBoundingClientRect().top + 24;
    let pick = null;
    for (const row of box.querySelectorAll(".msg[data-id]")) {
      if (row.getBoundingClientRect().bottom <= cutoff) pick = row;
      else break;
    }
    if (!pick || !shared.superRead.advanceTo(pick.dataset.id)) return;
    (0, shared.updateSuperJump)();
    if (scrollReadTimer) clearTimeout(scrollReadTimer);
    scrollReadTimer = setTimeout(() => {
      scrollReadTimer = 0;
      saveSuperRead();
    }, SCROLL_READ_DEBOUNCE_MS);
  }
  // The held "back to unread" anchor is considered reached once it enters the
  // upper part of the viewport, so a manual scroll releases the held unread.
  function reachedSkippedAnchor(sc = (0, shared.viewScroller)("collie")) {
    const held = shared.superRead.skippedUnread;
    if (!held || !sc?.clientHeight) return false;
    const box = (0, shared.$)("#super-thread");
    const el = box.querySelector(`.msg[data-id="${CSS.escape(held.unreadFirstId)}"]`)
      || box.querySelector(".super-unread-separator");
    if (!el) return false;
    return el.getBoundingClientRect().top - sc.getBoundingClientRect().top >= -48;
  }
  async function saveSuperRead() {
    const id = shared.superRead.pending;
    if (!id || shared.readSending) return;
    shared.readSending = true;
    try {
      const next = await (0, shared.api)("/api/super/read", { body: { id } });
      // The local cursor already reflects this position: persist the server
      // snapshot without rebuilding the DOM or moving the unread separator.
      shared.superRead.receive(next, { localProgress: true });
      (0, shared.updateSuperJump)();
    } catch (err) {
      console.warn("saving chat read position:", err);
    } finally {
      shared.readSending = false;
    }
    if (shared.superRead.pending !== id) saveSuperRead();
  }
  function superMessage(id) {
    return id && (0, shared.$)(`#super-thread .msg[data-id="${CSS.escape(id)}"]`);
  }
  function superReadAnchor(id) {
    const exact = superMessage(id);
    if (exact) return exact;
    const box = (0, shared.$)("#super-thread");
    const rows = [...box.querySelectorAll(".msg[data-id]")];
    return rows.find((row) => duomuChatUnread.atOrAfter(row.dataset.id, id)) || rows.at(-1);
  }
  async function loadSuperReadAnchor(id, current) {
    if (id && !superMessage(id) && !runs.folded.has(id)) {
      await (0, shared.loadAround)(id, current, true);
    }
  }

  async function openSuperRead(saved = shared.scrollByRoute.get("collie"), quickReturn = false) {
    const read = shared.superRead.read;
    if (!read) return;
    shared.readOpenPending = false;
    const token = shared.mainChatScroll.beginNavigation("open-read");
    const current = () => shared.mainChatScroll.valid(token) && shared.view === "collie";
    if (saved && !saved.history) (0, shared.leaveHistory)();
    const sameWaterline = saved?.readId === read.id && saved?.firstUnread === read.first_unread;
    if (saved && !saved.atBottom && (quickReturn || !shared.superRead.unread || sameWaterline)) {
      if (saved.anchorId && !(0, shared.duomuAnchorElement)(saved) && (saved.history || quickReturn)) {
        await (0, shared.loadAround)(saved.anchorId, current, true);
      }
      if (!current()) return;
      (0, shared.renderSuper)({ force: true });
      // Restore the saved viewport-absolute position (anchor offset or raw
      // scrollTop) and close the navigation without marking the position as a
      // jump pin.
      shared.mainChatScroll.landSnapshot(token, saved);
      return;
    }
    if (!shared.superRead.unread) {
      (0, shared.renderSuper)({ force: true, scrollBottom: true });
      shared.mainChatScroll.land(token, { mode: "bottom" });
      return;
    }
    (0, shared.renderSuper)({ force: true });
    const id = read.id || read.first_unread;
    await loadSuperReadAnchor(id, current);
    if (!current()) return;
    const target = superReadAnchor(id);
    if (!target) { shared.mainChatScroll.cancelNavigation(token); return; }
    const sc = (0, shared.viewScroller)("collie");
    const top = sc.scrollTop + target.getBoundingClientRect().top - sc.getBoundingClientRect().top - 18;
    // Instant positioning with the target element attached so the landing
    // recheck runs against the real card rather than a stale numeric top.
    const res = await shared.mainChatScroll.scrollToTarget(token, {
      top,
      behavior: "auto",
      el: target,
      align: "top",
    });
    if (res.cancelled || !current()) return;
    // Re-entering the chat at the saved boundary supersedes any held unread.
    shared.superRead.clearSkipped();
    shared.mainChatScroll.land(token, {
      mode: "anchor",
      id: target.dataset.id,
      viewportY: target.getBoundingClientRect().top,
    });
    markSuperRead();
    updateSuperJump();
  }

  function answersPending(message, id, options) {
    return message.role === "user" && !message.removed && message.re?.entry === id &&
      (!options?.length || !!message.answer || options.includes(message.text.trim()));
  }
  function optimisticallyResolved({ id, options }) {
    if (dismissedLocal.has(id)) return true;
    const localDeferred = typeof deferredLocal !== "undefined" ? deferredLocal : null;
    if (localDeferred?.get(id)?.deferred === true) return true;
    return pendingSays.some((m) => m.pending && answersPending(m, id, options));
  }
  function activePending() {
    const base = (shared.sup.pending || []).filter((p) => p?.id && !optimisticallyResolved(p));
    const localDeferred = typeof deferredLocal !== "undefined" ? deferredLocal : null;
    if (!localDeferred?.size) return base;
    const have = new Set(base.map((p) => p.id));
    const restored = [];
    for (const [id, loc] of localDeferred) {
      if (loc.deferred === false && loc.pendingItem && !have.has(id) && !optimisticallyResolved(loc.pendingItem)) {
        restored.push(loc.pendingItem);
      }
    }
    return restored.length ? [...base, ...restored] : base;
  }
  function clientPinSummary(e) {
    if (!e) return "";
    let t = String(e.text || "");
    if (e.role === "user") {
      const cut = t.indexOf("\n\n[The human picked");
      if (cut >= 0) t = t.slice(0, cut);
      const att = t.lastIndexOf("附件：\n");
      if (att >= 0) t = (t.slice(0, att).trim() + " 📎").trim();
    }
    return (0, shared.plainLine)(t.replace(/```[\s\S]*?```/g, " ").replace(/\[image:[^\]]+\]/g, " ")).slice(0, 120) || (0, shared.plainLine)(t).slice(0, 120);
  }
  function activePinned() {
    const localDeferred = typeof deferredLocal !== "undefined" ? deferredLocal : null;
    const base = [];
    const have = new Set();
    for (const p of shared.sup.pinned || []) {
      if (!p?.id) continue;
      if (shared.pinnedLocal.get(p.id)?.pinned === false) continue;
      const dLoc = localDeferred?.get(p.id);
      if (dLoc?.deferred === false) continue;
      const item = dLoc?.deferred === true && dLoc.item ? { ...p, ...dLoc.item, deferred: true } : p;
      base.push(item);
      have.add(p.id);
    }
    const added = [];
    for (const [id, loc] of shared.pinnedLocal) {
      if (loc.pinned && !have.has(id) && loc.item) {
        const dLoc = localDeferred?.get(id);
        if (dLoc?.deferred === false) continue;
        added.push(dLoc?.deferred === true && dLoc.item ? { ...loc.item, ...dLoc.item, deferred: true } : loc.item);
        have.add(id);
      }
    }
    if (localDeferred?.size) {
      for (const [id, loc] of localDeferred) {
        if (loc.deferred === true && !have.has(id) && loc.item) {
          added.push(loc.item);
          have.add(id);
        }
      }
    }
    return added.length ? [...base, ...added] : base;
  }
  function activeDeferred() {
    return activePinned().filter((p) => p?.deferred && !dismissedLocal.has(p.id) &&
      !pendingSays.some((m) => m.pending && answersPending(m, p.id, p.options)));
  }
  function clearDeferredPinOptimistic(id) {
    if (!id) return false;
    const wasDeferred = activePinned().some((p) => p.id === id && p.deferred);
    if (!wasDeferred) return false;
    deferredLocal.delete(id);
    shared.pinnedLocal.set(id, { pinned: false, item: null });
    pendingBarSig = pendingListSig = "";
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
    return true;
  }
  const deferInFlight = new Set();
  async function deferPending(id, deferred = true, { quiet = false } = {}) {
    if (!id || deferInFlight.has(id)) return false;
    const want = !!deferred;
    const currentlyDeferred = activePinned().some((p) => p.id === id && p.deferred);
    if (want === currentlyDeferred) return true;
    const prevDeferredLoc = deferredLocal.get(id);
    const prevPinnedLoc = shared.pinnedLocal.get(id);
    const entry = (0, shared.chatEntries)().find((x) => x.id === id);
    const pendItem = (shared.sup.pending || []).find((p) => p?.id === id) || activePending().find((p) => p?.id === id);
    const pinItem = (shared.sup.pinned || []).find((p) => p?.id === id) || activePinned().find((p) => p?.id === id);
    const cleanOpts = (raw) => Array.isArray(raw) ? raw.filter((o) => typeof o === "string" && o.trim()) : [];
    const opts = cleanOpts(pendItem?.options || pinItem?.options || entry?.options);
    const check = !!(pendItem?.check || pinItem?.check || entry?.check);
    const requireChoice = !!(pendItem?.require_choice || pinItem?.require_choice || entry?.tone === "leader-decision");
    const summary = pendItem?.summary || pinItem?.summary || clientPinSummary(entry);
    const at = pendItem?.at || pinItem?.at || entry?.at || new Date().toISOString();

    if (want) {
      shared.pinnedLocal.delete(id);
      deferredLocal.set(id, {
        deferred: true,
        item: { id, at, role: entry?.role || "collie", summary, deferred: true, options: opts, check, require_choice: requireChoice },
      });
    } else {
      shared.pinnedLocal.delete(id);
      deferredLocal.set(id, {
        deferred: false,
        pendingItem: { id, at, summary, options: opts, check, require_choice: requireChoice, explicit: true },
      });
    }
    pendingBarSig = pendingListSig = "";
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
    deferInFlight.add(id);
    try {
      const res = await (0, shared.api)("/api/super/defer-pending", { body: { id, deferred: want } });
      if (want && res?.auto_pick_cancelled) {
        shared.markAutoPickCancelledLocal?.(id);
        if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
      }
      if (!want && res && !res.restored) {
        // Entry was already expired or resolved on the hub: do not keep an optimistic pending item.
        deferredLocal.set(id, { deferred: false, pendingItem: null });
        pendingBarSig = pendingListSig = "";
        (0, shared.renderSide)();
        if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
      }
      if (!quiet) {
        const msg = want
          ? (res?.auto_pick_cancelled
            ? (globalThis.DuomuI18n?.t("chat.deferPinAutoPickToast") ?? "已钉住待看 · 提醒静音、倒计时代选已取消")
            : (globalThis.DuomuI18n?.t("chat.deferPinToast") ?? "已钉住待看 · 提醒已静音"))
          : (res?.restored
            ? (globalThis.DuomuI18n?.t("chat.deferUnpinRestoredToast") ?? "已取消钉住，已恢复回待你确认")
            : (globalThis.DuomuI18n?.t("chat.deferUnpinToast") ?? "已取消钉住"));
        (0, shared.toast)(msg, "", {
          key: "defer-pending",
          ms: 5000,
          action: {
            label: globalThis.DuomuI18n?.t("chat.clearUndo") ?? "撤销",
            onClick: () => { void deferPending(id, !want, { quiet: true }); },
          },
        });
      }
      return true;
    } catch (err) {
      if (prevDeferredLoc) deferredLocal.set(id, prevDeferredLoc);
      else deferredLocal.delete(id);
      if (prevPinnedLoc) shared.pinnedLocal.set(id, prevPinnedLoc);
      else shared.pinnedLocal.delete(id);
      pendingBarSig = pendingListSig = "";
      (0, shared.renderSide)();
      if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
      (0, shared.toast)(err.message, "attn");
      return false;
    } finally {
      deferInFlight.delete(id);
    }
  }
  function isAskDeferred(pane, sig = "") {
    if (!pane) return false;
    const pid = `pane:${pane}`;
    const item = activePinned().find((p) => (p.pane === pane || p.id === pid) && p.deferred);
    if (!item) return false;
    if (sig && item.sig && item.sig !== sig) return false;
    return true;
  }
  async function deferAsk(pane, sig = "", deferred = true, { summary = "", choices = [], quiet = false } = {}) {
    if (!pane) return false;
    const pid = `pane:${pane}`;
    if (deferInFlight.has(pid)) return false;
    const want = !!deferred;
    const agent = (shared.state?.agents || []).find((a) => a.pane_id === pane);
    const curPin = activePinned().find((p) => p.pane === pane || p.id === pid);
    const liveSig = agent?.ask_sig || (typeof shared.superAsks !== "undefined" ? shared.superAsks?.get?.(pane)?.sig : "") || "";
    const resolvedSig = sig || (want ? liveSig : curPin?.sig) || curPin?.sig || liveSig || "";
    if (!want && sig && curPin?.sig && curPin.sig !== sig) return false;
    if (want && sig && liveSig && liveSig !== sig) return false;
    const currentlyDeferred = isAskDeferred(pane, resolvedSig);
    if (want === currentlyDeferred) return true;
    const prevDeferredLoc = deferredLocal.get(pid);
    const prevPinnedLoc = shared.pinnedLocal.get(pid);
    const prevMuted = mutedAsksLocal.get(pane);
    const resolvedSummary = summary || curPin?.summary || (agent ? `${(0, shared.title)(agent)} 需要你确认` : "终端审批待看");
    const resolvedChoices = Array.isArray(choices) && choices.length ? choices : (curPin?.options || []);

    if (want) {
      shared.pinnedLocal.delete(pid);
      deferredLocal.set(pid, {
        deferred: true,
        item: { id: pid, pane, sig: resolvedSig, at: new Date().toISOString(), role: "pane", summary: resolvedSummary, deferred: true, options: resolvedChoices },
      });
      mutedAsksLocal.set(pane, { sig: resolvedSig, until: Date.now() + LOCAL_MUTE_TTL_MS });
    } else {
      shared.pinnedLocal.delete(pid);
      deferredLocal.set(pid, { deferred: false, pendingItem: null });
      mutedAsksLocal.delete(pane);
    }
    pendingBarSig = pendingListSig = "";
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
    if (shared.view === "pane" && shared.current === pane && typeof shared.refreshPaneAskView === "function") shared.refreshPaneAskView();
    deferInFlight.add(pid);
    try {
      const res = await (0, shared.api)("/api/super/defer-pending", {
        body: { pane, sig: resolvedSig, summary: resolvedSummary, choices: resolvedChoices, deferred: want },
      });
      if (!quiet) {
        const msg = want
          ? (globalThis.DuomuI18n?.t("chat.deferPinToast") ?? "已钉住待看 · 提醒已静音")
          : (res?.restored
            ? (globalThis.DuomuI18n?.t("chat.deferUnpinRestoredToast") ?? "已取消钉住，已恢复回待你确认")
            : (globalThis.DuomuI18n?.t("chat.deferUnpinToast") ?? "已取消钉住"));
        (0, shared.toast)(msg, "", {
          key: "defer-pending",
          ms: 5000,
          action: {
            label: globalThis.DuomuI18n?.t("chat.clearUndo") ?? "撤销",
            onClick: () => { void deferAsk(pane, resolvedSig, !want, { summary: resolvedSummary, choices: resolvedChoices, quiet: true }); },
          },
        });
      }
      return true;
    } catch (err) {
      if (prevDeferredLoc) deferredLocal.set(pid, prevDeferredLoc);
      else deferredLocal.delete(pid);
      if (prevPinnedLoc) shared.pinnedLocal.set(pid, prevPinnedLoc);
      else shared.pinnedLocal.delete(pid);
      if (prevMuted) mutedAsksLocal.set(pane, prevMuted);
      else mutedAsksLocal.delete(pane);
      pendingBarSig = pendingListSig = "";
      (0, shared.renderSide)();
      if (shared.view === "collie") (0, shared.renderSuper)({ force: true, preserve: true });
      if (shared.view === "pane" && shared.current === pane && typeof shared.refreshPaneAskView === "function") shared.refreshPaneAskView();
      (0, shared.toast)(err.message, "attn");
      return false;
    } finally {
      deferInFlight.delete(pid);
    }
  }
  const pinDisplaySummary = (p) => {
    const s = p.summary || "";
    if (p.role !== "user" || !s) return s;
    const prefix = globalThis.DuomuI18n?.t("chat.youPrefix") ?? "你：";
    if (s.startsWith(prefix)) return s;
    if (s.startsWith("你：")) return prefix + s.slice(2);
    return prefix + s;
  };
  async function togglePin(id, forceVal) {
    if (!id) return;
    const curItem = activePinned().find((p) => p.id === id);
    const cur = !!curItem;
    const next = typeof forceVal === "boolean" ? forceVal : !cur;
    if (next === cur) return;
    if (!next && curItem?.deferred) {
      if (curItem.pane || id.startsWith("pane:")) {
        await deferAsk(curItem.pane || id.slice(5), curItem.sig || "", false);
      } else {
        await deferPending(id, false);
      }
      return;
    }
    const e = (0, shared.chatEntries)().find((x) => x.id === id);
    shared.pinnedLocal.set(id, {
      pinned: next,
      item: next ? { id, at: e?.at || new Date().toISOString(), role: e?.role || "collie", summary: clientPinSummary(e) } : null,
    });
    if (shared.view === "collie") (0, shared.renderSuper)();
    try {
      await (0, shared.api)("/api/super/pin", { body: { id, pinned: next } });
    } catch (err) {
      shared.pinnedLocal.delete(id);
      if (shared.view === "collie") (0, shared.renderSuper)();
      (0, shared.toast)(err.message, "attn");
    }
  }
  function panePrompts({ includeMachine = true } = {}) {
    const localMuted = typeof mutedAsksLocal !== "undefined" ? mutedAsksLocal : null;
    const asks = typeof shared.superAsks !== "undefined" ? shared.superAsks : null;
    return shared.state.agents.filter((a) => {
      if (a.status !== "blocked" || a.quiet_ask || a.ask_muted) return false;
      const sig = a.ask_sig || asks?.get?.(a.pane_id)?.sig || "";
      const lm = localMuted?.get?.(a.pane_id);
      if (lm && (!sig || !lm.sig || lm.sig === sig)) return false;
      if (typeof isAskDeferred === "function" && isAskDeferred(a.pane_id, sig)) return false;
      return true;
    }).map((a) => ({
      pane: a.pane_id, sig: a.ask_sig || asks?.get?.(a.pane_id)?.sig || "", summary: (0, shared.title)(a), context: [shared.KIND_LABEL[a.kind] || a.kind, includeMachine && (0, shared.machineName)(a.machine)].filter(Boolean).join(" · "),
    }));
  }
  function inboxPendingHref(item) {
    if (!item?.ext || !item?.id) return "#/auto/inbox";
    const prefix = item.ext + ":";
    const rawChat = item.id.startsWith(prefix) ? item.id.slice(prefix.length) : "";
    if (!rawChat) return "#/auto/inbox";
    const chat = encodeURIComponent(rawChat).replace(/[!'()*]/g, (ch) => "%" + ch.charCodeAt(0).toString(16).toUpperCase());
    return "#/inbox/" + item.ext + "/" + chat;
  }
  function inboxPendingItems() {
    const raw = typeof shared.sup !== "undefined" && Array.isArray(shared.sup?.inbox_pending) ? shared.sup.inbox_pending : [];
    const localCleared = typeof inboxClearedLocal !== "undefined" ? inboxClearedLocal : null;
    return raw.filter((c) => c?.id && c.unread > 0 && !localCleared?.has(c.id)).map((c) => {
      const src = globalThis.DuomuI18n?.localizeExtLabel?.(c.ext, c.source) || c.source || c.ext || "";
      const name = c.name || src || c.id;
      const preview = c.preview ? `${name}：${c.preview}` : name;
      return {
        inboxId: c.id,
        ext: c.ext,
        source: src,
        kind: c.kind || "group",
        name,
        summary: preview,
        at: c.at,
        unread: c.unread,
        atMe: !!c.at_me,
        context: src,
        href: inboxPendingHref(c),
      };
    });
  }
  const replyHref = (item) => item.inboxId ? item.href : "#/d/pane/" + encodeURIComponent(item.pane);
  function renderPendingBar() {
    const wrap = (0, shared.$)("#pending-wrap"), bar = (0, shared.$)("#pending-bar"), listEl = (0, shared.$)("#pending-list");
    if (!wrap) return;
    if (typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) {
      pendingOpen = false;
      wrap.hidden = true;
      wrap.classList.remove("open");
      if (listEl) listEl.hidden = true;
      updateSuperJump();
      return;
    }
    const pend = activePending(), pinsAll = activePinned();
    const pendIds = new Set(pend.map((p) => p.id));
    const pinIds = new Set(pinsAll.map((p) => p.id));
    const pinsOnly = pinsAll.filter((p) => !pendIds.has(p.id));
    const paneReplies = panePrompts();
    const inboxReplies = inboxPendingItems();
    const replies = [...paneReplies, ...inboxReplies];
    const clearableCount = pend.filter((p) => !p.require_choice).length + replies.length;
    const total = pend.length + replies.length + pinsOnly.length;
    if (total < 2) pendingOpen = false;
    if (!total) {
      wrap.hidden = true;
      wrap.classList.remove("open", "pin-only", "multi-bucket");
      listEl.hidden = true;
      pendingBarSig = pendingListSig = "";
      if (typeof syncClearPendingSheet === "function") syncClearPendingSheet();
      updateSuperJump();
      return;
    }
    wrap.hidden = false;
    wrap.classList.toggle("open", pendingOpen);
    wrap.classList.toggle("pin-only", !pend.length && !replies.length);
    const lastPend = pend.at(-1), firstReply = replies[0], lastPin = pinsAll.at(-1);
    const sum = lastPend?.summary ?? firstReply?.summary ?? pinDisplaySummary(lastPin);
    const countLabel = (label, count) => count ? (total === 1 ? label : `${label} (${count})`) : "";
    const buckets = (pend.length ? 1 : 0) + (replies.length ? 1 : 0) + (pinsAll.length ? 1 : 0);
    wrap.classList.toggle("multi-bucket", buckets >= 3);
    const pendLabel = globalThis.DuomuI18n?.t("chat.pendingConfirm") ?? "待你确认";
    const replyLabel = globalThis.DuomuI18n?.t("chat.pendingReply") ?? "待你回复";
    const pinLabel = globalThis.DuomuI18n?.t("chat.pendingPinned") ?? "已钉住";
    const pendBarLabel = buckets > 1 ? (globalThis.DuomuI18n?.t("chat.pendingConfirmShort") ?? pendLabel) : pendLabel;
    const replyBarLabel = buckets > 1 ? (globalThis.DuomuI18n?.t("chat.pendingReplyShort") ?? replyLabel) : replyLabel;
    const pinBarLabel = buckets > 1 ? (globalThis.DuomuI18n?.t("chat.pendingPinnedShort") ?? pinLabel) : pinLabel;
    const dismissLabel = globalThis.DuomuI18n?.t("chat.dismiss") ?? "忽略";
    const deferQuickLabel = globalThis.DuomuI18n?.t("chat.pendingPinQuickTitle") ?? "钉住待看（免提醒）";
    const unpinLabel = globalThis.DuomuI18n?.t("chat.unpin") ?? "取消钉住";
    const unpinRestoreLabel = globalThis.DuomuI18n?.t("chat.pendingUnpinRestoreTitle") ?? "取消钉住（恢复回待确认）";
    const pinnedHintLabel = globalThis.DuomuI18n?.t("chat.pendingPinnedHint") ?? "免提醒 · 点条目回原消息拍板";
    const normalPinTag = globalThis.DuomuI18n?.t("chat.pendingNormalPin") ?? "普通钉住";
    const checkTagLabel = globalThis.DuomuI18n?.t("chat.clearTagCheck") ?? "待查看";
    const clearAllLabel = globalThis.DuomuI18n?.t("chat.clearAll") ?? "一键清除";
    const clearAllTitle = globalThis.DuomuI18n?.t("chat.clearAllTitle") ?? "清除全部待确认与待回复提醒（不批准审批、不发送回复）";
    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    const label = [
      countLabel(pendBarLabel, pend.length),
      countLabel(replyBarLabel, replies.length),
      countLabel(pinBarLabel, pinsAll.length),
    ].filter(Boolean).join(" · ");
    const deferQuickButton = (p) => `<button type="button" class="pending-act pending-pin-act" data-defer-pending="${shared.esc(p.id)}" title="${shared.esc(deferQuickLabel)}" aria-label="${shared.esc(deferQuickLabel)}">${ICON_PIN}</button>`;
    const dismissButton = (p) => p.require_choice ? "" : `<button type="button" class="pending-x" data-dismiss="${shared.esc(p.id)}" title="${shared.esc(dismissLabel)}" aria-label="${shared.esc(dismissLabel)}">${ICON_X}</button>`;
    const clearAllButton = clearableCount > 0
      ? `<button type="button" class="pending-clear-all" data-clear-all title="${(0, shared.esc)(clearAllTitle)}" aria-label="${(0, shared.esc)(clearAllLabel)}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14"/></svg><span>${(0, shared.esc)(clearAllLabel)}</span></button>`
      : "";
    const barSig = JSON.stringify([lang, total, clearableCount, label, lastPend?.id, firstReply?.pane || firstReply?.inboxId, lastPin?.id, !!lastPin?.deferred, sum]);
    if (barSig !== pendingBarSig) {
      pendingBarSig = barSig;
      const lead = lastPend || firstReply ? `<span class="pending-dot"></span>` : `<span class="pending-pin-ico">${ICON_PIN}</span>`;
      if (total === 1 && firstReply) {
        bar.innerHTML = `<a class="pending-main" data-goto-reply href="${replyHref(firstReply)}" title="${(0, shared.esc)(sum)}">
            ${lead}<span class="pending-label">${(0, shared.esc)(label)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(sum)}</span>
          </a>${clearAllButton}`;
      } else if (total === 1) {
        const onlyId = lastPend ? lastPend.id : lastPin.id;
        const onlyUnpinLabel = lastPin?.deferred ? unpinRestoreLabel : unpinLabel;
        const tailBtn = lastPend
          ? clearAllButton
          : `<button type="button" class="pending-x" data-unpin="${(0, shared.esc)(onlyId)}" title="${(0, shared.esc)(onlyUnpinLabel)}" aria-label="${(0, shared.esc)(onlyUnpinLabel)}">${ICON_X}</button>`;
        if (!lastPend && lastPin?.pane) {
          bar.innerHTML = `<a class="pending-main" data-goto-reply href="#/p/${encodeURIComponent(lastPin.pane)}" title="${(0, shared.esc)(sum)}">
            ${lead}<span class="pending-label">${(0, shared.esc)(label)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(sum)}</span>
          </a>${tailBtn}`;
        } else {
          bar.innerHTML = `<button type="button" class="pending-main" data-goto-pending="${(0, shared.esc)(onlyId)}" title="${(0, shared.esc)(sum)}">
            ${lead}<span class="pending-label">${(0, shared.esc)(label)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(sum)}</span>
          </button>${tailBtn}`;
        }
      } else {
        bar.innerHTML = `<button type="button" class="pending-main" data-toggle-pending aria-expanded="${pendingOpen}" title="${(0, shared.esc)(sum)}">
            ${lead}<span class="pending-label">${(0, shared.esc)(label)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(sum)}</span>
            <svg class="pending-chev" viewBox="0 0 24 24" aria-hidden="true"><path d="M7 14l5-5 5 5"/></svg>
          </button>${clearAllButton}`;
      }
    } else {
      bar.querySelector("[data-toggle-pending]")?.setAttribute("aria-expanded", String(pendingOpen));
    }
    if (total >= 2 && pendingOpen) {
      const deferredPins = pinsOnly.filter((p) => p.deferred);
      const normalPins = pinsOnly.filter((p) => !p.deferred);
      const hasDeferredPins = deferredPins.length > 0;
      const orderedPins = hasDeferredPins ? [...[...deferredPins].reverse(), ...[...normalPins].reverse()] : [...pinsOnly].reverse();
      const listSig = JSON.stringify([
        lang,
        pend.map((p) => [p.id, p.summary, p.at, pinIds.has(p.id), p.check, !!p.options?.length, !!p.require_choice]),
        replies,
        orderedPins.map((p) => [p.id, p.summary, p.at, p.role, !!p.deferred, p.options?.length || 0, !!p.check]),
      ]);
      if (listSig !== pendingListSig) {
        pendingListSig = listSig;
        const pendRows = [...pend].reverse().map((p) => `<div class="pending-item">
          <button type="button" class="pending-jump" data-goto-pending="${(0, shared.esc)(p.id)}" title="${(0, shared.esc)(p.summary)}">
            <span class="pending-dot"></span>${pinIds.has(p.id) ? `<span class="pending-both-pin" title="${(0, shared.esc)(pinLabel)}">${ICON_PIN}</span>` : ""}<span class="pending-sum">${(0, shared.esc)(p.summary)}</span>${replies.length ? `<span class="pending-time">${(0, shared.esc)(p.options?.length ? (globalThis.DuomuI18n?.t("chat.pleaseChoose") ?? "请选择") : p.check ? (globalThis.DuomuI18n?.t("chat.pleaseCheck") ?? "请查看") : (globalThis.DuomuI18n?.t("chat.pendingShort") ?? "待确认"))}</span>` : ""}<span class="pending-time">${(0, shared.esc)((0, shared.sepTime)(p.at))}</span>
          </button>${deferQuickButton(p)}${dismissButton(p)}
        </div>`);
        const askPinTagLabel = globalThis.DuomuI18n?.t("chat.pendingAskPinTag") ?? "审批待看";
        const pinRows = orderedPins.map((p) => {
          const ps = pinDisplaySummary(p);
          const optCount = Array.isArray(p.options) ? p.options.length : 0;
          const tagHTML = p.deferred
            ? `<span class="pending-tag is-opt">${(0, shared.esc)(optCount > 0 ? (globalThis.DuomuI18n?.t("chat.pendingOptCount", { n: optCount }) ?? `${optCount} 个选项`) : (p.pane ? askPinTagLabel : checkTagLabel))}</span>`
            : (hasDeferredPins ? `<span class="pending-tag">${(0, shared.esc)(normalPinTag)}</span>` : "");
          const rowUnpinLabel = p.deferred ? unpinRestoreLabel : unpinLabel;
          const jumpEl = p.pane
            ? `<a class="pending-jump" data-goto-reply href="#/p/${encodeURIComponent(p.pane)}" title="${(0, shared.esc)(ps)}">
            <span class="pending-pin-ico">${ICON_PIN}</span><span class="pending-sum">${(0, shared.esc)(ps)}</span>${tagHTML}<span class="pending-time">${(0, shared.esc)((0, shared.sepTime)(p.at))}</span>
          </a>`
            : `<button type="button" class="pending-jump" data-goto-pending="${(0, shared.esc)(p.id)}" title="${(0, shared.esc)(ps)}">
            <span class="pending-pin-ico">${ICON_PIN}</span><span class="pending-sum">${(0, shared.esc)(ps)}</span>${tagHTML}<span class="pending-time">${(0, shared.esc)((0, shared.sepTime)(p.at))}</span>
          </button>`;
          return `<div class="pending-item is-pin${p.deferred ? " is-deferred-pin" : ""}">
          ${jumpEl}<button type="button" class="pending-x" data-unpin="${(0, shared.esc)(p.id)}" title="${(0, shared.esc)(rowUnpinLabel)}" aria-label="${(0, shared.esc)(rowUnpinLabel)}">${ICON_X}</button>
        </div>`;
        });
        const replyRows = replies.map((p) => `<div class="pending-item">
          <a class="pending-jump" data-goto-reply href="${replyHref(p)}" title="${(0, shared.esc)(p.summary)}">
            <span class="pending-dot"></span><span class="pending-sum">${(0, shared.esc)(p.summary)}</span><span class="pending-time">${(0, shared.esc)(p.context)}</span>
          </a>${p.pane ? `<button type="button" class="pending-act pending-pin-act" data-defer-ask-pane="${(0, shared.esc)(p.pane)}" data-defer-sig="${(0, shared.esc)(p.sig || "")}" title="${(0, shared.esc)(deferQuickLabel)}" aria-label="${(0, shared.esc)(deferQuickLabel)}">${ICON_PIN}</button>` : ""}
        </div>`);
        const group = (title, rows, hint = "") => rows.length ? `<section class="pending-group" aria-label="${(0, shared.esc)(title)}">
          <div class="pending-group-title"><span class="pending-group-lead">${(0, shared.esc)(title)}<span>${rows.length}</span></span>${hint ? `<span class="pending-group-hint">${(0, shared.esc)(hint)}</span>` : ""}</div>${rows.join("")}</section>` : "";
        const useGroups = replies.length > 0 || (pendRows.length > 0 && pinRows.length > 0) || hasDeferredPins;
        if (useGroups) {
          listEl.innerHTML = group(pendLabel, pendRows) + group(replyLabel, replyRows) + group(pinLabel, pinRows, hasDeferredPins ? pinnedHintLabel : "");
        } else {
          listEl.innerHTML = pendRows.join("") + pinRows.join("");
        }
      }
      listEl.hidden = false;
    } else {
      listEl.hidden = true;
      listEl.innerHTML = "";
      pendingListSig = "";
    }
    if (typeof syncClearPendingSheet === "function") syncClearPendingSheet();
    updateSuperJump();
    if (typeof shared.syncToastPos === "function" && (0, shared.$)("#toasts")?.childElementCount) (0, shared.syncToastPos)();
  }
  async function dismissPending(id, reply = false) {
    if (!id || dismissedLocal.has(id)) return false;
    const hasAckAt = typeof dismissedAt !== "undefined";
    const prevAt = hasAckAt ? dismissedAt.get(id) : undefined;
    const localDeferred = typeof deferredLocal !== "undefined" ? deferredLocal : null;
    const localPinned = typeof shared.pinnedLocal !== "undefined" ? shared.pinnedLocal : null;
    const prevDeferredLoc = localDeferred?.get(id);
    const prevPinnedLoc = localPinned?.get(id);
    const wasDeferred = typeof activePinned === "function" && activePinned().some((p) => p.id === id && p.deferred);
    dismissedLocal.add(id);
    if (wasDeferred) {
      localDeferred?.delete(id);
      localPinned?.set(id, { pinned: false, item: null });
    }
    if (hasAckAt) {
      const at = new Date().toISOString();
      dismissedAt.set(id, reply ? { at, kind: "reply" } : at);
      if (typeof persistDismissedAt === "function") persistDismissedAt();
    }
    if (typeof markJustSettled === "function") markJustSettled(id);
    if (typeof shared.optCompose !== "undefined") shared.optCompose?.unlinkIfEntry?.(id, "dismiss");
    if ((0, shared.superDraft)().reply?.entry === id) (0, shared.setReply)(null);
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)();
    try {
      await (0, shared.api)("/api/super/dismiss", { body: { id } });
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCardSettled?.(id);
      return true;
    } catch (err) {
      dismissedLocal.delete(id);
      if (wasDeferred) {
        if (localDeferred) {
          if (prevDeferredLoc) localDeferred.set(id, prevDeferredLoc);
          else localDeferred.delete(id);
        }
        if (localPinned) {
          if (prevPinnedLoc) localPinned.set(id, prevPinnedLoc);
          else localPinned.delete(id);
        }
      }
      if (hasAckAt) {
        if (prevAt) dismissedAt.set(id, prevAt);
        else dismissedAt.delete(id);
        if (typeof persistDismissedAt === "function") persistDismissedAt();
      }
      if (typeof justSettled !== "undefined") {
        const t = justSettled.get(id);
        if (t) clearTimeout(t);
        justSettled.delete(id);
      }
      (0, shared.renderSide)();
      if (shared.view === "collie") (0, shared.renderSuper)();
      (0, shared.toast)(err.message, "attn");
      return false;
    }
  }

  async function dismissReplyReminder(id, scope = "main") {
    if (!id) return false;
    const root = scope === "run" ? "#run-thread" : "#super-thread";
    const focusControl = (settled) => {
      if (typeof shared.$ !== "function") return false;
      const block = (0, shared.$)(`${root} [data-settled-record="${CSS.escape(id)}"]`);
      const target = settled ? block?.querySelector("[data-settled-toggle]") || block : (0, shared.$)(`${root} [data-reply-dismiss="${CSS.escape(id)}"]`);
      if (!target) return false;
      target.focus({ preventScroll: true });
      return true;
    };
    const focusAfterRestore = async () => {
      if (typeof shared.$ !== "function") return;
      // The restored option row appears with the next snapshot, after the HTTP response.
      for (let attempt = 0; attempt < 50; attempt++) {
        if (focusControl(false)) return;
        await (0, shared.sleep)(100);
      }
      if (!focusControl(false)) focusControl(true);
    };
    if (await dismissPending(id, true)) {
      focusControl(true);
      (0, shared.toast)(globalThis.DuomuI18n?.t("chat.replyDismissed") ?? "已忽略这条回复 · 未代做选择", "", {
        ms: 5000,
        action: {
          label: globalThis.DuomuI18n?.t("chat.clearUndo") ?? "撤销",
          onClick: async () => {
            const res = await restoreClearedPending({ pending_ids: [id], unmute_panes: [], inbox: [] }, true);
            if (res?.restored > 0) await focusAfterRestore();
            else focusControl(true);
          },
        },
      });
      return true;
    }
    return false;
  }

  // ───────────────────────────── Selective Clear-Pending Sheet
  const clearSheetExcluded = new Set();
  let clearSheetBusy = false;

  function inboxTagLabel(item) {
    const src = item.source || item.ext || "";
    if (item.atMe) return globalThis.DuomuI18n?.t("chat.clearTagAtMe", { src }) ?? `${src} · @我`;
    if (item.kind === "dm") return globalThis.DuomuI18n?.t("chat.clearTagDm", { src }) ?? `${src} · 单聊`;
    if (item.kind === "doc") return globalThis.DuomuI18n?.t("chat.clearTagDoc", { src }) ?? `${src} · 文档`;
    return globalThis.DuomuI18n?.t("chat.clearTagGroup", { src }) ?? `${src} · 群聊`;
  }

  function clearablePendingItems() {
    const pend = activePending();
    let requiredCount = 0;
    const confirms = [];
    for (const p of [...pend].reverse()) {
      if (p.require_choice) { requiredCount++; continue; }
      const isOpt = !!p.options?.length;
      confirms.push({
        key: "p:" + p.id,
        group: "confirm",
        kind: "pending",
        id: p.id,
        summary: p.summary,
        tag: isOpt
          ? (globalThis.DuomuI18n?.t("chat.clearTagOpt") ?? "选项确认")
          : (globalThis.DuomuI18n?.t("chat.clearTagCheck") ?? "待查看"),
        actionHint: isOpt
          ? (globalThis.DuomuI18n?.t("chat.clearHintOpt") ?? "忽略提醒（不代做选择）")
          : (globalThis.DuomuI18n?.t("chat.clearHintCheck") ?? "标为已看"),
        risk: false,
      });
    }
    for (const a of panePrompts()) {
      const askEntry = typeof shared.superAsks !== "undefined" ? shared.superAsks.get(a.pane) : null;
      const sig = a.sig || askEntry?.sig || "";
      confirms.push({
        key: "a:" + a.pane,
        group: "confirm",
        kind: "ask",
        pane: a.pane,
        sig,
        summary: a.summary,
        tag: globalThis.DuomuI18n?.t("chat.clearTagApproval") ?? "权限审批",
        actionHint: globalThis.DuomuI18n?.t("chat.clearHintApproval") ?? "仅收起提醒（绝不自动批准）",
        risk: true,
      });
    }
    const replies = inboxPendingItems().map((c) => ({
      key: "i:" + c.inboxId,
      group: "reply",
      kind: "inbox",
      id: c.inboxId,
      summary: c.summary,
      tag: inboxTagLabel(c),
      actionHint: globalThis.DuomuI18n?.t("chat.clearHintInbox") ?? "标为已读（不发送回复）",
      risk: false,
    }));
    return { confirms, replies, requiredCount };
  }

  function renderClearPendingSheet() {
    const dlg = (0, shared.$)("#clear-pending-sheet");
    const body = (0, shared.$)("#clear-pending-body");
    const btn = (0, shared.$)("#clear-pending-confirm");
    if (!dlg || !body || !btn) return;
    const { confirms, replies, requiredCount } = clearablePendingItems();
    const all = [...confirms, ...replies];
    const activeKeys = new Set(all.map((x) => x.key));
    for (const k of clearSheetExcluded) {
      if (!activeKeys.has(k)) clearSheetExcluded.delete(k);
    }
    if (!all.length) {
      closeClearPendingSheet();
      return;
    }
    const confirmTitle = globalThis.DuomuI18n?.t("chat.clearGroupConfirm") ?? "待确认";
    const replyTitle = globalThis.DuomuI18n?.t("chat.clearGroupReply") ?? "待回复";
    const renderGroup = (groupKey, title, items) => {
      if (!items.length) return "";
      const selCount = items.filter((x) => !clearSheetExcluded.has(x.key)).length;
      const allOn = selCount === items.length;
      const selText = globalThis.DuomuI18n?.t("chat.clearGroupSel", { sel: selCount, total: items.length }) ?? `已选 ${selCount}/${items.length}`;
      const rows = items.map((it) => {
        const on = !clearSheetExcluded.has(it.key);
        return `<label class="sheet-item${on ? "" : " unchecked"}">
          <input type="checkbox" data-clear-item="${(0, shared.esc)(it.key)}"${on ? " checked" : ""}${clearSheetBusy ? " disabled" : ""}>
          <span class="sheet-item-body">
            <div class="sheet-item-title">${(0, shared.esc)(it.summary)}</div>
            <div class="sheet-item-meta">
              <span>${(0, shared.esc)(it.tag)}</span>
              <span>·</span>
              <span${it.risk ? ' class="risk-note"' : ""}>${(0, shared.esc)(it.actionHint)}</span>
            </div>
          </span>
        </label>`;
      }).join("");
      return `<section class="sheet-group">
        <label class="sheet-group-toggle">
          <span class="sheet-group-left">
            <input type="checkbox" data-clear-group="${(0, shared.esc)(groupKey)}"${allOn ? " checked" : ""}${clearSheetBusy ? " disabled" : ""}>
            <span>${(0, shared.esc)(title)}</span>
          </span>
          <span class="sheet-group-sub">${(0, shared.esc)(selText)}</span>
        </label>
        ${rows}
      </section>`;
    };
    const reqNote = requiredCount > 0
      ? `<p class="sheet-required-note">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.clearRequiredNote", { n: requiredCount }) ?? `另有 ${requiredCount} 项关键决策需在卡片上直接选择，不参与一键清除`)}</p>`
      : "";
    const restoreView = globalThis.duomuViewState?.captureViewState(body, { focusAttrs: ["data-clear-item", "data-clear-group"] });
    body.innerHTML = renderGroup("confirm", confirmTitle, confirms) + renderGroup("reply", replyTitle, replies) + reqNote;
    restoreView?.();
    for (const [key, items] of [["confirm", confirms], ["reply", replies]]) {
      const cb = body.querySelector(`input[data-clear-group="${key}"]`);
      if (!cb) continue;
      const selCount = items.filter((x) => !clearSheetExcluded.has(x.key)).length;
      cb.indeterminate = selCount > 0 && selCount < items.length;
    }
    const totalSel = all.filter((x) => !clearSheetExcluded.has(x.key)).length;
    btn.disabled = clearSheetBusy || totalSel === 0;
    btn.textContent = clearSheetBusy
      ? (globalThis.DuomuI18n?.t("chat.clearClearing") ?? "正在清除…")
      : totalSel > 0
        ? (globalThis.DuomuI18n?.t("chat.clearConfirmBtn", { n: totalSel }) ?? `确认清除 (${totalSel})`)
        : (globalThis.DuomuI18n?.t("chat.clearSelectHint") ?? "请选择要清除的项");
  }

  function openClearPendingSheet() {
    const dlg = (0, shared.$)("#clear-pending-sheet");
    if (!dlg) return;
    const { confirms, replies } = clearablePendingItems();
    if (!confirms.length && !replies.length) return;
    clearSheetExcluded.clear();
    clearSheetBusy = false;
    if (pendingOpen) {
      pendingOpen = false;
      renderPendingBar();
    }
    renderClearPendingSheet();
    if (!dlg.open) dlg.showModal();
  }

  function closeClearPendingSheet() {
    const dlg = (0, shared.$)("#clear-pending-sheet");
    if (dlg?.open) dlg.close();
  }

  function syncClearPendingSheet() {
    const dlg = (0, shared.$)("#clear-pending-sheet");
    if (dlg?.open) renderClearPendingSheet();
  }

  function toggleClearSheetItem(key, checked) {
    if (!key) return;
    if (checked) clearSheetExcluded.delete(key);
    else clearSheetExcluded.add(key);
    renderClearPendingSheet();
  }

  function toggleClearSheetGroup(groupKey, checked) {
    const { confirms, replies } = clearablePendingItems();
    const list = groupKey === "confirm" ? confirms : replies;
    for (const it of list) {
      if (checked) clearSheetExcluded.delete(it.key);
      else clearSheetExcluded.add(it.key);
    }
    renderClearPendingSheet();
  }

  async function restoreClearedPending(undoData, reply = false) {
    if (!undoData) return;
    const res = await (0, shared.api)("/api/super/restore-pending", {
      body: {
        pending_ids: undoData.pending_ids || [],
        unmute_panes: undoData.unmute_panes || [],
        inbox: undoData.inbox || [],
      },
    });
    const clearReplyRecords = reply && res?.restored > 0;
    let replyRecordsChanged = false;
    for (const id of undoData.pending_ids || []) {
      dismissedLocal.delete(id);
      if (clearReplyRecords && dismissedAt.get(id)?.kind === "reply") {
        dismissedAt.delete(id);
        replyRecordsChanged = true;
      }
    }
    if (replyRecordsChanged) persistDismissedAt();
    for (const pane of undoData.unmute_panes || []) {
      mutedAsksLocal.delete(pane);
      const a = shared.state.agents.find((x) => x.pane_id === pane);
      if (a) a.ask_muted = false;
    }
    for (const item of undoData.inbox || []) inboxClearedLocal.delete(item.id);
    pendingBarSig = pendingListSig = "";
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true });
    if (res?.restored > 0 && res?.skipped > 0) {
      (0, shared.toast)(globalThis.DuomuI18n?.t("chat.clearUndonePartial", { n: res.restored, skipped: res.skipped }) ?? `已恢复 ${res.restored} 项提醒（${res.skipped} 项已同步，无法撤销）`);
    } else if (res?.restored > 0) {
      (0, shared.toast)(globalThis.DuomuI18n?.t("chat.clearUndone", { n: res.restored }) ?? `已恢复 ${res.restored} 项提醒`);
    } else if (res?.skipped > 0) {
      (0, shared.toast)(globalThis.DuomuI18n?.t("chat.clearUndoSkipped") ?? "外部状态已同步，无法撤销");
    }
    return res;
  }

  async function confirmClearPending() {
    if (clearSheetBusy) return;
    const { confirms, replies } = clearablePendingItems();
    const chosen = [...confirms, ...replies].filter((x) => !clearSheetExcluded.has(x.key));
    if (!chosen.length) return;
    const pending_ids = [];
    const mute_asks = [];
    const inbox_ids = [];
    for (const it of chosen) {
      if (it.kind === "pending") pending_ids.push(it.id);
      else if (it.kind === "ask") mute_asks.push(it.sig ? { pane: it.pane, sig: it.sig } : { pane: it.pane });
      else if (it.kind === "inbox") inbox_ids.push(it.id);
    }
    clearSheetBusy = true;
    renderClearPendingSheet();
    try {
      const res = await (0, shared.api)("/api/super/clear-pending", {
        body: { pending_ids, mute_asks, inbox_ids },
      });
      const nowIso = new Date().toISOString();
      for (const id of res.dismissed_ids || []) {
        dismissedLocal.add(id);
        dismissedAt.set(id, nowIso);
        if (typeof shared.optCompose !== "undefined") shared.optCompose?.unlinkIfEntry?.(id, "dismiss");
        if ((0, shared.superDraft)().reply?.entry === id) (0, shared.setReply)(null);
      }
      if ((res.dismissed_ids || []).length) persistDismissedAt();
      const muteSigByPane = new Map(mute_asks.map((m) => [m.pane, m.sig || ""]));
      for (const pane of res.muted_panes || []) {
        const a = shared.state.agents.find((x) => x.pane_id === pane);
        mutedAsksLocal.set(pane, { sig: muteSigByPane.get(pane) || a?.ask_sig || "", until: Date.now() + LOCAL_MUTE_TTL_MS });
        if (a) a.ask_muted = true;
      }
      // Only conversations the hub confirmed as marked read leave the bar;
      // failed or unconfirmed items stay visible so the failure is never hidden.
      const clearExpireAt = Date.now() + LOCAL_INBOX_CLEAR_TTL_MS;
      for (const id of res.inbox_cleared_ids || []) inboxClearedLocal.set(id, clearExpireAt);
      clearSheetBusy = false;
      closeClearPendingSheet();
      pendingBarSig = pendingListSig = "";
      (0, shared.renderSide)();
      if (shared.view === "collie") (0, shared.renderSuper)({ force: true });

      const cleared = res.cleared || 0;
      const gone = res.skipped_gone || 0;
      const failed = res.failed_count || 0;
      const warn = (res.sync_warnings || []).length;
      const undoData = {
        pending_ids: res.dismissed_ids || [],
        unmute_panes: res.muted_panes || [],
        inbox: res.inbox_restorable || [],
      };
      const canUndo = undoData.pending_ids.length + undoData.unmute_panes.length + undoData.inbox.length > 0;
      let msg;
      let kind = "";
      if (cleared === 0 && failed > 0) {
        msg = globalThis.DuomuI18n?.t("chat.clearFailedAll", { failed }) ?? `${failed} 项处理失败，请重试`;
        kind = "attn";
      } else if (cleared === 0) {
        msg = globalThis.DuomuI18n?.t("chat.clearNothing") ?? "所选项已提前处理完毕";
      } else if (failed > 0 && warn > 0) {
        msg = globalThis.DuomuI18n?.t("chat.clearDoneFailedWarn", { n: cleared, failed, warn }) ?? `已清除 ${cleared} 项，${failed} 项失败、${warn} 项飞书已读尚未确认`;
        kind = "attn";
      } else if (failed > 0) {
        msg = globalThis.DuomuI18n?.t("chat.clearDoneFailed", { n: cleared, failed }) ?? `已清除 ${cleared} 项，${failed} 项失败请重试`;
        kind = "attn";
      } else if (warn > 0) {
        msg = globalThis.DuomuI18n?.t("chat.clearDoneWarn", { n: cleared, warn }) ?? `已清除 ${cleared} 项，${warn} 项本地已标读、飞书已读尚未确认`;
      } else if (gone > 0) {
        msg = globalThis.DuomuI18n?.t("chat.clearDonePartial", { n: cleared, gone }) ?? `已清除 ${cleared} 项（${gone} 项已先行处理）`;
      } else {
        msg = globalThis.DuomuI18n?.t("chat.clearDone", { n: cleared }) ?? `已清除 ${cleared} 项`;
      }
      (0, shared.toast)(msg, kind, canUndo ? {
        ms: 5000,
        action: {
          label: globalThis.DuomuI18n?.t("chat.clearUndo") ?? "撤销",
          onClick: () => restoreClearedPending(undoData),
        },
      } : undefined);
    } catch (err) {
      clearSheetBusy = false;
      renderClearPendingSheet();
      (0, shared.toast)(err.message, "attn");
    }
  }

  async function unmuteAsk(pane) {
    if (!pane) return;
    mutedAsksLocal.delete(pane);
    const agent = shared.state.agents.find((x) => x.pane_id === pane);
    if (agent) agent.ask_muted = false;
    pendingBarSig = pendingListSig = "";
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true });
    try {
      await (0, shared.api)("/api/super/unmute-ask", { body: { pane } });
      if (typeof shared.loadSuperAsk === "function") (0, shared.loadSuperAsk)(pane, true);
    } catch (err) {
      mutedAsksLocal.set(pane, { sig: agent?.ask_sig || "", until: Date.now() + LOCAL_MUTE_TTL_MS });
      if (agent) agent.ask_muted = true;
      (0, shared.renderSide)();
      if (shared.view === "collie") (0, shared.renderSuper)({ force: true });
      (0, shared.toast)(err.message, "attn");
    }
  }

  // Older chat, loaded a page at a time when you ask: the hub only sends the
  // latest 200 lines. olderMore: whether there is more before that.
});
