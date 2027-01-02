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
    get optSettledLocal() { return optSettledLocal; },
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
    get unreadLoadPending() { return unreadLoadPending; }, set unreadLoadPending(value) { unreadLoadPending = value; },
    get activePending() { return activePending; },
    get noticeText() { return noticeText; },
    get deferPending() { return deferPending; },
    get deferPinButton() { return deferPinButton; },
    get answersPending() { return answersPending; },
    get clientPinSummary() { return clientPinSummary; },
    get activePinned() { return activePinned; },
    get togglePin() { return togglePin; },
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
    const key = [r.alive ? 1 : 0, r.kind, r.model, r.effort, r.machine, r.alias, shared.modelGen, globalThis.DuomuI18n?.getLang?.() || "zh"].join("|");
    if (el._key === key) return;
    el._key = key;
    let model = r.model, effort = r.effort;
    if (!model || (!r.alive && !effort)) {
      if (r.alias) {
        const alias = await (0, shared.aliasNamed)(r.machine, r.alias);
        const pinned = (0, shared.aliasRuns)(alias);
        model ||= pinned;
        if (!r.alive && model === pinned) effort ||= alias.effort;
      } else if (r.kind) {
        const info = await (0, shared.modelsFor)((0, shared.shortKind)(r.kind), r.machine || "");
        model ||= info.default;
        if (!r.alive) effort ||= (0, shared.defaultEffortOf)(info, (0, shared.modelOption)(info, model));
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
  const routineMaintenance = /^已自动换到 .+ 答完 · 「.+」$|^(?:Duomu|Collie) (?:睡一会儿，回顾最近的对话|醒了[。，]|的上下文用了 \d+%，正在把要记住的事写进记忆|正在写入记忆，交接后|换了一个新会话，记忆已交接|正在换新会话，已同步原有记忆)/;
  const blockedReportPrefix = /^\s*BLOCKED[ \t]*[:：]/i;
  function quietChatEvent(e) {
    if (e.role !== "event") return false;
    if (e.tone === "done" && e.ref && e.text?.startsWith(e.ref + " 回报：")) {
      return !blockedReportPrefix.test(e.text.slice(e.ref.length + " 回报：".length));
    }
    return e.tone === "info" && !e.ref && routineMaintenance.test(e.text);
  }
  function routerQueueSummary(active) {
    const queued = (0, shared.routerQueued)();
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
  let drawn = { allEntries: [], pinIds: new Set(), replyOpts: () => "", workerLinks: () => [] };
  // Items dismissed locally via × before the hub's next stream frame lands.
  const dismissedLocal = new Set();
  // Option cards the hub rejected with 409 (already settled elsewhere) before the next SSE frame lands.
  const optSettledLocal = new Map();
  const mutedAsksLocal = new Map();
  // Optimistic hide for conversations the hub confirmed marked read. The TTL
  // guarantees a failed snapshot refresh can never hide an item for good.
  const inboxClearedLocal = new Map();
  const LOCAL_MUTE_TTL_MS = 5000;
  const LOCAL_INBOX_CLEAR_TTL_MS = 30000;
  function reconcileClearPendingLocal(supSnap, agents) {
    if (supSnap?.livePending) {
      const ids = new Set((supSnap.pending || []).map((p) => p?.id));
      const otherIds = new Set((supSnap.other_pending || []).map((p) => p?.id));
      const deferredIds = new Set((supSnap.pinned || []).filter((p) => p?.deferred).map((p) => p.id));
      for (const id of dismissedLocal) {
        if (!ids.has(id)) dismissedLocal.delete(id);
      }
      for (const id of optSettledLocal.keys()) {
        if (!ids.has(id) && !otherIds.has(id) && !deferredIds.has(id)) optSettledLocal.delete(id);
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
  let superJumpBack = null, superJumping = null, unreadOpeningToken = null;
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
    if (readStage === "unread-return") {
      if (typeof unreadOpeningToken !== "undefined" && unreadOpeningToken &&
          typeof shared.mainChatScroll !== "undefined" && shared.mainChatScroll?.valid?.(unreadOpeningToken)) {
        return shared.superRead.unread ? "unread" : "bottom";
      }
      return "unread-return";
    }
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
    const unread = shared.superRead.unread ? shared.superRead.waterline((0, shared.chatEntries)()).unread : 0;
    const capped = unread > 99 ? "99+" : String(unread);
    const label = stage === "unread-return"
      ? (globalThis.DuomuI18n?.t("collie.jumpUnreadReturn", { n: capped }) ?? `回到未读（${capped} 条）`)
      : stage === "unread" ? (globalThis.DuomuI18n?.t("collie.jumpUnread") ?? "跳到未读起点")
        : stage === "return" ? (globalThis.DuomuI18n?.t("collie.jumpReturn") ?? "返回上次阅读位置")
          : (globalThis.DuomuI18n?.t("collie.jumpLatest") ?? "跳到最新消息");
    const wantAria = unread ? (globalThis.DuomuI18n?.t("collie.jumpUnreadAria", { label, n: unread }) ?? `${label}，${unread} 条未读`) : label;
    const wantPointsUp = !!(superJumping?.pointsUp ?? superJumpPointsUp(sc, stage));
    if (btn.dataset.stage !== stage) btn.dataset.stage = stage;
    if (typeof btn.classList?.contains !== "function" || btn.classList.contains("points-up") !== wantPointsUp) btn.classList.toggle("points-up", wantPointsUp);
    if (btn.dataset) {
      if (btn.dataset.tip !== label) btn.dataset.tip = label;
    } else if (typeof btn.getAttribute !== "function" || btn.getAttribute("data-tip") !== label) {
      btn.setAttribute?.("data-tip", label);
    }
    if (typeof btn.removeAttribute === "function") {
      if (!btn.hasAttribute || btn.hasAttribute("title")) btn.removeAttribute("title");
    } else if (btn.title) {
      btn.title = "";
    }
    if (typeof btn.getAttribute !== "function" || btn.getAttribute("aria-label") !== wantAria) btn.setAttribute("aria-label", wantAria);
    const badge = (0, shared.$)("#super-unread-count");
    if (badge) {
      const hideBadge = !unread || stage === "unread-return";
      if (badge.hidden !== hideBadge) badge.hidden = hideBadge;
      if (badge.textContent !== capped) badge.textContent = capped;
    }
    const text = (0, shared.$)("#super-jump-label");
    if (text) {
      const hideText = stage !== "unread-return";
      if (text.hidden !== hideText) text.hidden = hideText;
      if (!hideText && text.textContent !== label) text.textContent = label;
    }
    const linked = typeof shared.optCompose !== "undefined" && !!shared.optCompose?.isLinked?.("main");
    const show = shared.view === "collie" && !pendingOpen && !linked &&
      (superJumping || unread > 0 || stage === "return" || stage === "unread-return" || shared.readingHistory || dist > (backTop !== null ? 4 : SUPER_JUMP_DIST));
    if (btn.hidden === !show) { if (typeof shared.focusRead !== "undefined") shared.focusRead?.syncUnread?.(unread); return; }
    const hadFocus = !show && document.activeElement === btn;
    btn.hidden = !show;
    if (hadFocus) sc.focus({ preventScroll: true });
    if (typeof shared.focusRead !== "undefined") shared.focusRead?.syncUnread?.(unread);
    if ((0, shared.$)("#toasts")?.childElementCount) (0, shared.syncToastPos)?.();
  }

  function superAtBottom(sc = (0, shared.viewScroller)("collie")) {
    const pad = (typeof shared.optCompose !== "undefined" && shared.optCompose?.collapsePad?.()) || 0;
    return !shared.readingHistory && !!sc?.clientHeight && (sc.scrollHeight - pad) - sc.scrollTop - sc.clientHeight <= 4;
  }
  function markSuperRead() {
    const latest = shared.superRead.read?.latest;
    if (!latest || shared.view !== "collie" || document.hidden || !superAtBottom() ||
        !shared.sup.entries.some((entry) => entry.id === latest)) return;
    if (shared.superRead.seeLatest()) {
      unreadLoadPending = false;
      (0, shared.renderSuper)({ scrollBottom: true });
    }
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
    const unread = shared.superRead.unread;
    if ((!unread && !scrollReadTimer) || shared.superRead.skippedUnread) return;
    if (superAtBottom(sc)) {
      if (scrollReadTimer) { clearTimeout(scrollReadTimer); scrollReadTimer = 0; }
      markSuperRead();
      return;
    }
    if (!unread) return;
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
    let el = box.querySelector(`.msg[data-id="${CSS.escape(held.unreadFirstId)}"]`);
    if (!el) {
      const first = box.querySelector(".msg[data-id]");
      if (first && (0, shared.canLoadOlder)() && !duomuChatUnread.atOrAfter(held.unreadFirstId, first.dataset.id)) return false;
      el = box.querySelector(".super-unread-separator");
    }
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
  async function loadSuperReadAnchor(id, current, opts = {}) {
    if (id && !superMessage(id) && !runs.folded.has(id)) {
      return await (0, shared.loadAround)(id, current, true, { forUnread: true, ...opts });
    }
    return true;
  }

  let unreadLoadPending = false;
  async function openSuperRead(saved = shared.scrollByRoute.get("collie"), quickReturn = false) {
    const read = shared.superRead.read;
    if (!read) return;
    shared.readOpenPending = false;
    const token = shared.mainChatScroll.beginNavigation("open-read");
    // A parked chat is put in place ahead of time; only a visible one marks messages read.
    const current = () => shared.mainChatScroll.valid(token) && (shared.view === "collie" || !!shared.tabShell?.isParked("chat"));
    const retryPendingLoad = unreadLoadPending && !!shared.superRead.skippedUnread;
    const sameWaterline = saved?.readId === read.id && saved?.firstUnread === read.first_unread;
    const restoreSaved = !retryPendingLoad && !!(saved && !saved.atBottom && (quickReturn || !shared.superRead.unread || sameWaterline));
    if (saved && !saved.history) {
      const keepDetached = restoreSaved && saved.anchorId &&
        !(typeof shared.liveEntries === "function" && (0, shared.liveEntries)().some((e) => e.id === saved.anchorId)) &&
        (0, shared.chatEntries)().some((e) => e.id === saved.anchorId);
      if (!keepDetached) (0, shared.leaveHistory)();
    }
    if (restoreSaved) {
      let heldForRestore = false;
      if (saved.anchorId && !(0, shared.duomuAnchorElement)(saved)) {
        if (shared.superRead.unread && read.first_unread && !superMessage(read.first_unread) && !shared.superRead.skippedUnread) {
          shared.superRead.holdSkipped(read.id || read.first_unread, read.first_unread);
          heldForRestore = true;
          unreadOpeningToken = token;
        }
        let loaded;
        try {
          loaded = await (0, shared.loadAround)(saved.anchorId, current, true);
        } finally {
          if (unreadOpeningToken === token) unreadOpeningToken = null;
        }
        if (loaded === false) {
          shared.mainChatScroll.cancelNavigation(token);
          updateSuperJump();
          return false;
        }
      }
      if (!current()) return false;
      unreadLoadPending = false;
      if (heldForRestore) shared.superRead.clearSkipped();
      (0, shared.renderSuper)({ force: true });
      // Restore the saved viewport-absolute position (anchor offset or raw
      // scrollTop) and close the navigation without marking the position as a
      // jump pin.
      shared.mainChatScroll.landSnapshot(token, saved);
      if (typeof shared.bridgeUnreadHistory === "function") void (0, shared.bridgeUnreadHistory)();
      if (heldForRestore) updateSuperJump();
      return true;
    }
    if (!shared.superRead.unread) {
      unreadLoadPending = false;
      (0, shared.leaveHistory)();
      (0, shared.renderSuper)({ force: true, scrollBottom: true });
      shared.mainChatScroll.land(token, { mode: "bottom" });
      return true;
    }
    (0, shared.renderSuper)({ force: true });
    const id = read.id || read.first_unread;
    const missingFirstUnread = !!(read.first_unread && !superMessage(read.first_unread) && !runs.folded.has(read.first_unread));
    const needAround = !!(id && (missingFirstUnread || (!superMessage(id) && !runs.folded.has(id))));
    let loaded = true;
    if (needAround) {
      if (read.first_unread && !shared.superRead.skippedUnread) {
        shared.superRead.holdSkipped(id, read.first_unread);
        unreadOpeningToken = token;
      }
      if (missingFirstUnread) unreadLoadPending = true;
      try {
        loaded = missingFirstUnread && superMessage(id)
          ? await (0, shared.loadAround)(id, current, true, { forUnread: true })
          : await loadSuperReadAnchor(id, current, { silent: !missingFirstUnread });
      } finally {
        if (unreadOpeningToken === token) unreadOpeningToken = null;
      }
    }
    if (!current()) return false;
    const hasFirstUnread = !!(read.first_unread && (superMessage(read.first_unread) || runs.folded.has(read.first_unread)));
    if (loaded === false && !hasFirstUnread) {
      unreadLoadPending = false;
      shared.mainChatScroll.cancelNavigation(token);
      if (read.first_unread && !shared.superRead.skippedUnread) {
        shared.superRead.holdSkipped(id, read.first_unread);
      }
      updateSuperJump();
      return false;
    }
    const target = superReadAnchor(loaded === false ? read.first_unread : id);
    if (!target) { shared.mainChatScroll.cancelNavigation(token); return false; }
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
    if (res.cancelled || !current()) return false;
    unreadLoadPending = false;
    // Re-entering the chat at the saved boundary supersedes any held unread.
    shared.superRead.clearSkipped();
    shared.mainChatScroll.land(token, {
      mode: "anchor",
      id: target.dataset.id,
      viewportY: target.getBoundingClientRect().top,
    });
    if (typeof shared.bridgeUnreadHistory === "function") void (0, shared.bridgeUnreadHistory)();
    markSuperRead();
    updateSuperJump();
  }

  function answersPending(message, id, options) {
    const text = String(message.text || "").trim();
    return message.role === "user" && !message.removed && message.re?.entry === id &&
      (!options?.length || !!message.answer || options.some((o) => String(o).trim() === text));
  }
  function optimisticallyResolved({ id, options }) {
    return dismissedLocal.has(id) ||
      (typeof shared.optSettledLocal !== "undefined" && shared.optSettledLocal?.has?.(id)) ||
      pendingSays.some((m) => (m.pending || m.receipt?.state === "unknown") && answersPending(m, id, options));
  }
  function activePending(includeOther = false) {
    const pending = shared.sup.pending || [];
    const all = includeOther ? [...pending, ...(shared.sup.other_pending || [])] : pending;
    return all.filter((p) => p?.id && !optimisticallyResolved(p));
  }
  // Your assistant's draft card is worded by the hub, so its line follows the language here.
  const noticeText = (text) => globalThis.DuomuI18n?.localizeDraftNotice?.(text) ?? text;
  const noticeShown = (p) => ({ ...p, summary: noticeText(p.summary) });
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
    const base = [];
    for (const p of shared.sup.pinned || []) {
      if (!p?.id) continue;
      const regular = shared.pinnedLocal.get(p.id)?.pinned ?? (!p.deferred || p.regular);
      if (p.deferred && !optimisticallyResolved(p)) base.push({ ...p, regular });
      else if (regular) base.push(p.deferred ? { ...p, deferred: false } : p);
    }
    const have = new Set(base.map((p) => p.id));
    const added = [];
    for (const [id, loc] of shared.pinnedLocal) {
      if (loc.pinned && !have.has(id) && loc.item) added.push(loc.item);
    }
    return added.length ? [...base, ...added] : base;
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
    const cur = activePinned().some((p) => p.id === id && (!p.deferred || p.regular));
    const next = typeof forceVal === "boolean" ? forceVal : !cur;
    if (next === cur) return;
    const e = (0, shared.chatEntries)().find((x) => x.id === id);
    shared.pinnedLocal.set(id, {
      pinned: next,
      item: next ? { id, at: e?.at || new Date().toISOString(), role: e?.role || "collie", summary: clientPinSummary(e) } : null,
    });
    if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
    try {
      await (0, shared.api)("/api/super/pin", { body: { id, pinned: next } });
    } catch (err) {
      shared.pinnedLocal.delete(id);
      if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
      (0, shared.toast)(err.message, "attn");
    }
  }
  function deferPinButton(id, restore = false, list = false, compact = false) {
    const t = globalThis.DuomuI18n?.t;
    const pin = t?.("chat.deferPin") ?? "钉住免扰";
    const label = restore ? (t?.("chat.pendingPinned") ?? "已钉住") : pin;
    const action = restore ? (t?.("chat.deferRestore") ?? "恢复提醒") : pin;
    const cls = list ? "pending-x pending-defer" : "reply-dismiss reply-defer";
    const aria = list ? `aria-label="${shared.esc(action)}"` : `aria-pressed="${restore}"`;
    const size = compact === true ? "lbl" : compact;
    const body = list
      ? ""
      : compact && !restore
        ? `<span class="${size}-full">${shared.esc(label)}</span><span class="${size}-short" aria-hidden="true">${shared.esc(t?.("chat.deferPinShort") ?? "免扰")}</span>`
        : `<span>${shared.esc(label)}</span>`;
    return `<button type="button" class="${cls}" data-${restore ? "resume-pending" : "defer-pending"}="${shared.esc(id)}" title="${shared.esc(action)}" ${aria}>${ICON_PIN}${body}</button>`;
  }

  const deferRequests = new Set();
  async function deferPending(button) {
    const id = button.dataset.deferPending || button.dataset.resumePending;
    if (deferRequests.has(id)) return;
    deferRequests.add(id);
    const deferred = Boolean(button.dataset.deferPending);
    // Keep native keyboard focus while the server commits the change.
    button.setAttribute("aria-disabled", "true");
    const request = (value) => shared.api("/api/super/defer-pending", { body: { id, deferred: value } });
    try {
      await request(deferred);
      const t = globalThis.DuomuI18n?.t;
      if (deferred) {
        shared.toast(t?.("chat.deferred") ?? "已钉住 · 免提醒", "pending-defer-toast", {
          action: { label: t?.("common.undo") ?? "撤销", onClick: () => request(false) }, ms: 5000,
        });
      } else {
        shared.toast(t?.("chat.deferRestored") ?? "已恢复提醒");
      }
    } catch (err) {
      shared.toast(err.message, "attn");
    } finally {
      deferRequests.delete(id);
      button.removeAttribute("aria-disabled");
    }
  }

  function panePrompts({ includeMachine = true } = {}) {
    const localMuted = typeof mutedAsksLocal !== "undefined" ? mutedAsksLocal : null;
    return shared.state.agents.filter((a) => a.status === "blocked" && !a.quiet_ask && !a.ask_muted && !localMuted?.has(a.pane_id)).map((a) => ({
      pane: a.pane_id, sig: a.ask_sig || "", summary: (0, shared.title)(a), context: [shared.KIND_LABEL[a.kind] || a.kind, includeMachine && (0, shared.machineName)(a.machine)].filter(Boolean).join(" · "),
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
  function renderPendingBar({ jump = true } = {}) {
    if (typeof shared.syncDockBadge === "function") shared.syncDockBadge();
    if (typeof shared.focusRead !== "undefined") shared.focusRead?.syncData?.();
    const wrap = (0, shared.$)("#pending-wrap"), bar = (0, shared.$)("#pending-bar"), listEl = (0, shared.$)("#pending-list");
    if ((0, shared.$)(".pending-defer-toast")) requestAnimationFrame(() => (0, shared.syncToastPos)());
    if (!wrap) return;
    if (typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) {
      pendingOpen = false;
      wrap.hidden = true;
      wrap.classList.remove("open");
      if (listEl) { listEl.hidden = true; shared.untrackOverlay(listEl); }
      if (jump) updateSuperJump();
      return;
    }
    const pend = activePending().map(noticeShown), pinsAll = activePinned().map(noticeShown);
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
      shared.untrackOverlay(listEl);
      pendingBarSig = pendingListSig = "";
      if (typeof syncClearPendingSheet === "function") syncClearPendingSheet();
      if (jump) updateSuperJump();
      return;
    }
    wrap.hidden = false;
    wrap.classList.toggle("open", pendingOpen);
    if (pendingOpen) {
      shared.trackOverlay(listEl, null, () => {
        pendingOpen = false;
        renderPendingBar();
        bar.querySelector?.("[data-toggle-pending]")?.focus?.({ preventScroll: true });
      });
    } else shared.untrackOverlay(listEl);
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
    const unpinLabel = globalThis.DuomuI18n?.t("chat.unpin") ?? "取消钉住";
    const clearAllLabel = globalThis.DuomuI18n?.t("chat.clearAll") ?? "一键清除";
    const clearAllTitle = globalThis.DuomuI18n?.t("chat.clearAllTitle") ?? "清除全部待确认与待回复提醒（不批准审批、不发送回复）";
    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    const label = [
      countLabel(pendBarLabel, pend.length),
      countLabel(replyBarLabel, replies.length),
      countLabel(pinBarLabel, pinsAll.length),
    ].filter(Boolean).join(" · ");
    const dismissButton = (p) => p.require_choice ? "" : `<button type="button" class="pending-x" data-dismiss="${shared.esc(p.id)}" title="${shared.esc(dismissLabel)}" aria-label="${shared.esc(dismissLabel)}">${ICON_X}</button>`;
    const clearAllButton = clearableCount > 0
      ? `<button type="button" class="pending-clear-all" data-clear-all title="${(0, shared.esc)(clearAllTitle)}" aria-label="${(0, shared.esc)(clearAllLabel)}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 6h18M8 6V4h8v2M6 6l1 14h10l1-14"/></svg><span>${(0, shared.esc)(clearAllLabel)}</span></button>`
      : "";
    const unpinButton = (p) => p.deferred ? deferPinButton(p.id, true, true)
      : `<button type="button" class="pending-x" data-unpin="${shared.esc(p.id)}" title="${shared.esc(unpinLabel)}" aria-label="${shared.esc(unpinLabel)}">${ICON_X}</button>`;
    const deferredLabel = (p) => p.options?.length
      ? (globalThis.DuomuI18n?.t("chat.deferredOptions", { n: p.options.length }) ?? `${p.options.length} 个选项`)
      : (globalThis.DuomuI18n?.t("chat.pleaseCheck") ?? "请查看");
    const barSig = JSON.stringify([lang, total, clearableCount, label, lastPend?.id, firstReply?.pane || firstReply?.inboxId, lastPin?.id, lastPin?.deferred, sum]);
    if (barSig !== pendingBarSig) {
      pendingBarSig = barSig;
      const lead = lastPend || firstReply ? `<span class="pending-dot"></span>` : `<span class="pending-pin-ico">${ICON_PIN}</span>`;
      if (total === 1 && firstReply) {
        bar.innerHTML = `<a class="pending-main" data-goto-reply href="${replyHref(firstReply)}" title="${(0, shared.esc)(sum)}">
            ${lead}<span class="pending-label">${(0, shared.esc)(label)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(sum)}</span>
          </a>${clearAllButton}`;
      } else if (total === 1) {
        const onlyId = lastPend ? lastPend.id : lastPin.id;
        const tailBtn = lastPend
          ? clearAllButton
          : unpinButton(lastPin);
        bar.innerHTML = `<button type="button" class="pending-main" data-goto-pending="${(0, shared.esc)(onlyId)}" title="${(0, shared.esc)(sum)}">
            ${lead}<span class="pending-label">${(0, shared.esc)(label)}</span><span class="pending-sep">·</span><span class="pending-sum">${(0, shared.esc)(sum)}</span>
          </button>${tailBtn}`;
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
      const listSig = JSON.stringify([
        lang,
        pend.map((p) => [p.id, p.summary, p.at, pinIds.has(p.id), p.check, !!p.options?.length]),
        replies,
        pinsOnly.map((p) => [p.id, p.summary, p.at, p.role, p.deferred, p.options?.length]),
      ]);
      if (listSig !== pendingListSig) {
        pendingListSig = listSig;
        const pendRows = [...pend].reverse().map((p) => `<div class="pending-item">
          <button type="button" class="pending-jump" data-goto-pending="${(0, shared.esc)(p.id)}" title="${(0, shared.esc)(p.summary)}">
            <span class="pending-dot"></span>${pinIds.has(p.id) ? `<span class="pending-both-pin" title="${(0, shared.esc)(pinLabel)}">${ICON_PIN}</span>` : ""}<span class="pending-sum">${(0, shared.esc)(p.summary)}</span>${replies.length ? `<span class="pending-time">${(0, shared.esc)(p.options?.length ? (globalThis.DuomuI18n?.t("chat.pleaseChoose") ?? "请选择") : p.check ? (globalThis.DuomuI18n?.t("chat.pleaseCheck") ?? "请查看") : (globalThis.DuomuI18n?.t("chat.pendingShort") ?? "待确认"))}</span>` : ""}<span class="pending-time">${(0, shared.esc)((0, shared.sepTime)(p.at))}</span>
          </button>${dismissButton(p)}${p.options?.length || p.check ? deferPinButton(p.id, false, true) : ""}
        </div>`);
        const pinRows = [...pinsOnly].reverse().map((p) => {
          const ps = pinDisplaySummary(p);
          return `<div class="pending-item is-pin">
          <button type="button" class="pending-jump" data-goto-pending="${(0, shared.esc)(p.id)}" title="${(0, shared.esc)(ps)}">
            <span class="pending-pin-ico">${ICON_PIN}</span><span class="pending-sum">${(0, shared.esc)(ps)}</span><span class="pending-time">${shared.esc(p.deferred ? deferredLabel(p) : shared.sepTime(p.at))}</span>
          </button>${unpinButton(p)}
        </div>`;
        });
        const replyRows = replies.map((p) => `<div class="pending-item">
          <a class="pending-jump" data-goto-reply href="${replyHref(p)}" title="${(0, shared.esc)(p.summary)}">
            <span class="pending-dot"></span><span class="pending-sum">${(0, shared.esc)(p.summary)}</span><span class="pending-time">${(0, shared.esc)(p.context)}</span>
          </a>
        </div>`);
        const group = (label, rows) => rows.length ? `<section class="pending-group" aria-label="${(0, shared.esc)(label)}">
          <div class="pending-group-title">${(0, shared.esc)(label)}<span>${rows.length}</span></div>${rows.join("")}</section>` : "";
        const pending = replies.length ? group(pendLabel, pendRows) + group(replyLabel, replyRows) : pendRows.join("");
        listEl.innerHTML = pending + pinRows.join("");
      }
      listEl.hidden = false;
    } else {
      listEl.hidden = true;
      listEl.innerHTML = "";
      pendingListSig = "";
    }
    if (typeof syncClearPendingSheet === "function") syncClearPendingSheet();
    if (jump) updateSuperJump();
  }
  async function dismissPending(id, reply = false) {
    if (!id || dismissedLocal.has(id)) return false;
    const hasAckAt = typeof dismissedAt !== "undefined";
    const prevAt = hasAckAt ? dismissedAt.get(id) : undefined;
    dismissedLocal.add(id);
    if (hasAckAt) {
      const at = new Date().toISOString();
      dismissedAt.set(id, reply ? { at, kind: "reply" } : at);
      if (typeof persistDismissedAt === "function") persistDismissedAt();
    }
    if (typeof markJustSettled === "function") markJustSettled(id);
    if (typeof shared.optCompose !== "undefined") shared.optCompose?.unlinkIfEntry?.(id, "dismiss");
    if ((0, shared.superDraft)().reply?.entry === id) (0, shared.setReply)(null);
    (0, shared.renderSide)();
    if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
    try {
      await (0, shared.api)("/api/super/dismiss", { body: { id } });
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCardSettled?.(id);
      return true;
    } catch (err) {
      dismissedLocal.delete(id);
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
      if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
      (0, shared.toast)(globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message, "attn");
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
    const pend = activePending().map(noticeShown);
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
    (0, shared.busy)(btn, clearSheetBusy);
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
      if (typeof optSettledLocal !== "undefined") optSettledLocal.delete(id);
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
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true }); else shared.tabShell?.parkedStale("chat");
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
      if (shared.view === "collie") (0, shared.renderSuper)({ force: true }); else shared.tabShell?.parkedStale("chat");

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
    if (shared.view === "collie") (0, shared.renderSuper)({ force: true }); else shared.tabShell?.parkedStale("chat");
    try {
      await (0, shared.api)("/api/super/unmute-ask", { body: { pane } });
      if (typeof shared.loadSuperAsk === "function") (0, shared.loadSuperAsk)(pane, true);
    } catch (err) {
      mutedAsksLocal.set(pane, { sig: agent?.ask_sig || "", until: Date.now() + LOCAL_MUTE_TTL_MS });
      if (agent) agent.ask_muted = true;
      (0, shared.renderSide)();
      if (shared.view === "collie") (0, shared.renderSuper)({ force: true }); else shared.tabShell?.parkedStale("chat");
      (0, shared.toast)(err.message, "attn");
    }
  }

  // Older chat, loaded a page at a time when you ask: the hub only sends the
  // latest 200 lines. olderMore: whether there is more before that.
});
