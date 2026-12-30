duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get older() { return older; }, set older(value) { older = value; },
    get olderBusy() { return olderBusy; }, set olderBusy(value) { olderBusy = value; },
    get olderFailedBefore() { return olderFailedBefore; }, set olderFailedBefore(value) { olderFailedBefore = value; },
    get olderPrefetch() { return olderPrefetch; },
    get inboxOlderPrefetch() { return inboxOlderPrefetch; },
    get prefetchOlder() { return prefetchOlder; },
    get liveEntries() { return liveEntries; },
    get chatEntries() { return chatEntries; },
    get receiptAttemptIsNewer() { return receiptAttemptIsNewer; },
    get canLoadOlder() { return canLoadOlder; },
    get loadOlder() { return loadOlder; },
    get loadAround() { return loadAround; },
    get loadNewer() { return loadNewer; },
    get historyPagingHTML() { return historyPagingHTML; },
    get olderPagerHTML() { return olderPagerHTML; },
    get newerPagerHTML() { return newerPagerHTML; },
    get readingHistory() { return !!historyWindow; },
    get leaveHistory() { return leaveHistory; },
    get segmentsConnect() { return segmentsConnect; },
    get viewerAboveBottom() { return viewerAboveBottom; },
    get reconcileLiveEntries() { return reconcileLiveEntries; },
    get syncHistoryWithLive() { return syncHistoryWithLive; },
    get bridgeUnreadHistory() { return bridgeUnreadHistory; },
    get chatHistoryRevisionChanged() { return invalidatePagedHistory; },
    get updateHistoricalEntries() { return updateHistoricalEntries; },
    get centerTop() { return centerTop; },
    get chatEntrySelector() { return chatEntrySelector; },
    get jumpToEntry() { return jumpToEntry; },
  };

  let older = [], olderMore = null, olderBefore = "", olderBusy = false, olderFailedBefore = "";
  let historyWindow = null, historyEpoch = 0;
  let liveSnapshotSeen = false, unreadBridging = false;
  const MAX_UNREAD_BRIDGE_PAGES = 2;
  const HISTORY_AROUND_TIMEOUT_MS = 30_000;
  let aroundSeq = 0, aroundController = null, closeUnreadFailToast = null;
  const entryNum = (id) => {
    const m = /^e(\d+)$/.exec(String(id || ""));
    return m ? Number(m[1]) : 0;
  };
  const isEntryId = (id) => entryNum(id) > 0;
  const HISTORY_PREFETCH_MS = 10_000;
  function historyPrefetch({ keepTimeout = false } = {}) {
    let pending;
    function cancel() {
      if (!pending) return;
      clearTimeout(pending.timer);
      pending.controller.abort();
      pending = null;
    }
    function prime(url) {
      if (pending?.url === url && pending.until > Date.now()) return;
      cancel();
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), HISTORY_PREFETCH_MS);
      pending = { url, controller, timer, until: Date.now() + HISTORY_PREFETCH_MS,
        promise: Promise.resolve().then(() => (0, shared.api)(url, { signal: controller.signal })).catch((err) => {
          if (!controller.signal.aborted) console.debug("prefetching conversation history:", err.message);
          return null;
        }).finally(() => clearTimeout(timer)) };
    }
    function get(url) {
      if (pending?.url === url && pending.until > Date.now()) {
        const { promise, timer } = pending;
        if (!keepTimeout) clearTimeout(timer);
        pending = null;
        return promise;
      }
      cancel();
      return null;
    }
    return { prime, get, cancel };
  }
  const olderPrefetch = historyPrefetch(), inboxOlderPrefetch = historyPrefetch({ keepTimeout: true });
  const mergeTopicColors = (colors) => {
    if (!colors || typeof colors !== "object") return;
    shared.sup.topic_colors = { ...(shared.sup.topic_colors || {}), ...colors };
  };
  const historyURL = (edge, id) => "/api/super/earlier?" + edge + "=" + encodeURIComponent(id);
  const olderCursor = () => historyWindow?.before || olderBefore || liveEntries()[0]?.id;
  function prefetchOlder() {
    if (shared.view !== "collie" || !canLoadOlder() || olderBusy || olderFailedBefore) return;
    const before = olderCursor();
    if (before) olderPrefetch.prime(historyURL("before", before));
  }
  function receiptAttemptIsNewer(receipt, entry) {
    return Number(receipt.trigger_id.slice(1)) > Number(entry.trigger_id?.slice(1) || 0);
  }
  function updateHistoricalEntries(update) {
    older = older.map(update);
    if (historyWindow) historyWindow.entries = historyWindow.entries.map(update);
  }
  function liveEntries() {
    const have = new Set(shared.sup.entries.map((e) => e.id));
    return [...older.filter((e) => !have.has(e.id)), ...shared.sup.entries];
  }
  function chatEntries() {
    const live = liveEntries();
    const have = new Set(live.map((e) => e.id));
    const clients = new Set(live.map((e) => e.client_id).filter(Boolean));
    for (let i = shared.pendingSays.length - 1; i >= 0; i--) {
      const mine = shared.pendingSays[i];
      if (have.has(mine.id) || clients.has(mine.client_id)) shared.pendingSays.splice(i, 1);
    }
    const lateSummaries = shared.sup.late_summaries;
    if (lateSummaries) {
      updateHistoricalEntries((e) => {
        const updated = lateSummaries[e.id];
        return updated && updated !== e ? updated : e;
      });
    }
    const late = shared.sup.late_receipts;
    if (late) {
      const lateValues = Object.values(late);
      updateHistoricalEntries((e) => {
        const receipt = late[e.id];
        if (receipt?.trigger_id && receipt.entry_id === e.id && receipt !== e.receipt) {
          const state = e.receipt?.state;
          const pending = state === "unknown" || state === "sending" || state === "queued" || state === "offline";
          if (receiptAttemptIsNewer(receipt, e) || (receipt.trigger_id === e.trigger_id && pending)) {
            return { ...e, trigger_id: receipt.trigger_id, receipt };
          }
        }
        if (Array.isArray(e.failed_items) && e.failed_items.length) {
          let changed = false;
          const items = e.failed_items.map((it) => {
            const lr = (it.entry_id && late[it.entry_id]) || lateValues.find((r) => r?.trigger_id && r.trigger_id === it.trigger_id);
            if (!lr || lr === it.receipt || (lr.trigger_id !== it.trigger_id && !receiptAttemptIsNewer(lr, it))) return it;
            if (lr.trigger_id === it.receipt?.trigger_id && lr.state === it.receipt?.state && !!lr.retry === !!it.receipt?.retry && lr.confirmed === it.receipt?.confirmed) return it;
            changed = true;
            return { ...it, receipt: lr };
          });
          if (changed) {
            const active = items.filter((it) => it.receipt?.state === "unknown" || it.receipt?.state === "failed");
            const next = active[active.length - 1];
            return next
              ? { ...e, trigger_id: next.trigger_id, receipt: next.receipt, failed_items: items }
              : { ...e, failed_items: items, receipt: items[items.length - 1]?.receipt || e.receipt };
          }
        }
        return e;
      });
    }
    if (older.some((e) => e.silent_ack) || historyWindow?.entries.some((e) => e.silent_ack)) {
      const answered = new Set(shared.sup.entries.map((e) => e.cleared_ack).filter(Boolean));
      updateHistoricalEntries((e) => e.silent_ack && answered.has(e.id) ? { ...e, silent_ack: false } : e);
    }
    return historyWindow ? historyWindow.entries : [...liveEntries(), ...shared.pendingSays];
  }
  const canLoadOlder = () => !!olderFailedBefore || (historyWindow?.more ?? olderMore ?? !!shared.sup.earlier);
  function leaveHistory() {
    if (!historyWindow) return;
    historyWindow = null;
    olderFailedBefore = "";
    olderPrefetch.cancel();
  }
  // A topic rewrite changes rows behind an already-loaded page. Drop those
  // pages; the live snapshot and the next load use the new classification.
  function invalidatePagedHistory() {
    historyEpoch++;
    aroundSeq++;
    aroundController?.abort();
    aroundController = null;
    older = [];
    olderMore = null;
    olderBefore = "";
    olderFailedBefore = "";
    historyWindow = null;
    olderPrefetch.cancel();
  }
  // Single source of truth for whether an older contiguous segment (`left`)
  // connects seamlessly onto a newer contiguous segment (`right`) with zero
  // missing server entries between them and without regressing `left`'s tail.
  // Two segments connect only when:
  //   1. `left` reaches or overlaps `right`'s start (and `right` covers `left`'s end), OR
  //   2. the server explicitly guarantees nothing exists before `right` (`right.more === false`), OR
  //   3. `right` is empty and `left.newer === false`.
  function segmentsConnect(left, right) {
    const leftEntries = Array.isArray(left?.entries) ? left.entries : [];
    const rightEntries = Array.isArray(right?.entries) ? right.entries : [];
    if (!leftEntries.length) return false;
    if (!rightEntries.length) return left.newer === false;
    const rightIds = new Set(rightEntries.map((e) => e?.id).filter(Boolean));
    const leftLastId = leftEntries.at(-1)?.id || "";
    if (leftLastId && rightIds.has(leftLastId)) return true;
    const leftEnd = left.after || leftLastId;
    const rightStart = right.before || rightEntries[0]?.id || "";
    const rightEnd = right.after || rightEntries.at(-1)?.id || "";
    if (isEntryId(leftEnd) && isEntryId(rightStart)) {
      const lEnd = entryNum(leftEnd);
      const rStart = entryNum(rightStart);
      const rEnd = entryNum(rightEnd);
      if (rEnd && rEnd < lEnd) return false;
      if (lEnd >= rStart) return true;
      return right.more === false;
    }
    if (leftEntries.some((e) => e?.id && rightIds.has(e.id))) return true;
    return !right.more || left.newer === false;
  }
  function prefixBefore(leftEntries, rightEntries, rightStart) {
    if (!leftEntries.length) return [];
    if (!rightEntries.length) return [...leftEntries];
    const rightIds = new Set(rightEntries.map((e) => e?.id).filter(Boolean));
    if (isEntryId(rightStart)) {
      const rStart = entryNum(rightStart);
      return leftEntries.filter((e) => e?.id && !rightIds.has(e.id) && (!isEntryId(e.id) || entryNum(e.id) < rStart));
    }
    return leftEntries.filter((e) => !e?.id || !rightIds.has(e.id));
  }
  function liveSegment(supObj = shared.sup) {
    const supEntries = Array.isArray(supObj?.entries) ? supObj.entries : [];
    const have = new Set(supEntries.map((e) => e?.id).filter(Boolean));
    const entries = older.length
      ? [...older.filter((e) => !e?.id || !have.has(e.id)), ...supEntries]
      : supEntries;
    return {
      entries,
      before: older.length ? (olderBefore || entries[0]?.id || "") : (supEntries[0]?.id || ""),
      after: entries.at(-1)?.id || "",
      more: older.length ? (olderMore ?? !!supObj?.earlier) : !!supObj?.earlier,
      newer: false,
    };
  }
  function snapshotSegment(supObj) {
    const entries = Array.isArray(supObj?.entries) ? supObj.entries : [];
    return {
      entries,
      before: entries[0]?.id || "",
      after: entries.at(-1)?.id || "",
      more: !!supObj?.earlier,
      newer: false,
    };
  }
  function clearOlder() {
    older = [];
    olderMore = null;
    olderBefore = "";
    olderFailedBefore = "";
  }
  function setOlderFromPrefix(prefix, more, before) {
    older = prefix;
    if (prefix.length) {
      olderMore = more;
      olderBefore = before || prefix[0]?.id || "";
    } else {
      olderMore = null;
      olderBefore = "";
    }
  }
  function viewerAboveBottom() {
    const sc = typeof shared.$ === "function" ? (0, shared.$)("#super-thread")?.parentElement : null;
    if (typeof shared.view !== "undefined" && shared.view === "collie") {
      if (typeof shared.jumpPinned !== "undefined" && shared.jumpPinned) return true;
      if (sc && sc.clientHeight > 0) {
        const pad = (typeof shared.optCompose !== "undefined" && shared.optCompose?.collapsePad?.()) || 0;
        return (sc.scrollHeight - pad) - sc.scrollTop - sc.clientHeight > 4;
      }
      return false;
    }
    return typeof shared.scrollByRoute !== "undefined" && shared.scrollByRoute?.get?.("collie")?.atBottom === false;
  }
  function joinLive(supObj = shared.sup) {
    if (!historyWindow) return false;
    const live = liveSegment(supObj);
    if (!segmentsConnect(historyWindow, live)) {
      const hEnd = entryNum(historyWindow.after || historyWindow.entries?.at(-1)?.id);
      const lEnd = entryNum(live.after);
      if (hEnd && lEnd && lEnd > hEnd) historyWindow.newer = true;
      return false;
    }
    const prefix = prefixBefore(historyWindow.entries, live.entries, live.before);
    if (prefix.length) {
      older = [...prefix, ...older];
      olderMore = historyWindow.more;
      olderBefore = historyWindow.before || prefix[0]?.id || "";
    }
    leaveHistory();
    return true;
  }
  async function bridgeUnreadHistory() {
    if (unreadBridging || !liveSnapshotSeen || !historyWindow?.forUnread || !historyWindow.newer ||
        historyWindow.newerFailed || shared.mainChatScroll?.navigating) return false;
    if (shared.view !== "collie" && !shared.tabShell?.isParked?.("chat")) return false;
    unreadBridging = true;
    try {
      while (historyWindow?.forUnread && historyWindow.newer && !historyWindow.newerFailed &&
          (historyWindow.unreadBridgePages || 0) < MAX_UNREAD_BRIDGE_PAGES &&
          !shared.mainChatScroll?.navigating &&
          (shared.view === "collie" || !!shared.tabShell?.isParked?.("chat"))) {
        const h = historyWindow;
        if (olderBusy || h.newerBusy) break;
        h.unreadBridgePages = (h.unreadBridgePages || 0) + 1;
        await loadNewer();
        if (historyWindow !== h) return true;
      }
      return !historyWindow;
    } finally {
      unreadBridging = false;
    }
  }
  // Reconcile the three segments (historyWindow, older, sup.entries) through
  // `segmentsConnect` whenever a new snapshot replaces `prevSup`:
  // - `older` is ALWAYS kept strictly contiguous with `nextSup.entries` (never gapped).
  // - A contiguous view that becomes disjoint from `nextSup` (>200 gap) is preserved
  //   as a detached `historyWindow` with `newer: true` ("加载更新消息") instead of
  //   jumping to the tail or leaving a silent hole.
  function reconcileHistory(prevSup, nextSup, {
    live = false,
    fromSnap = false,
    allowBridge = true,
    prevUnread,
    prevAboveBottom,
  } = {}) {
    if (live) liveSnapshotSeen = true;
    const prevObj = Array.isArray(prevSup) ? { entries: prevSup, earlier: true } : prevSup;
    const prevEntries = Array.isArray(prevObj?.entries) ? prevObj.entries : [];
    const nextSeg = snapshotSegment(nextSup);
    const hasPrev = older.length > 0 || prevEntries.length > 0;
    const aboveBottom = typeof prevAboveBottom === "boolean" ? prevAboveBottom : viewerAboveBottom();

    if (historyWindow) {
      if (older.length) {
        const prevLive = liveSegment(prevObj);
        if (nextSeg.entries.length && segmentsConnect(prevLive, nextSeg)) {
          const prefix = prefixBefore(prevLive.entries, nextSeg.entries, nextSeg.before);
          setOlderFromPrefix(prefix, prevLive.more, prevLive.before);
        } else {
          clearOlder();
        }
      }
      if (joinLive(nextSup)) return true;
      if (allowBridge && historyWindow?.forUnread && historyWindow.newer && liveSnapshotSeen &&
          !shared.mainChatScroll?.navigating) {
        void bridgeUnreadHistory();
      }
      return false;
    }

    if (!hasPrev || !nextSeg.entries.length) return false;
    const prevLive = liveSegment(prevObj);
    if (segmentsConnect(prevLive, nextSeg)) {
      const keepPrefix = older.length > 0 || olderBusy || olderFailedBefore || aboveBottom;
      if (keepPrefix) {
        const prefix = prefixBefore(prevLive.entries, nextSeg.entries, nextSeg.before);
        setOlderFromPrefix(prefix, prevLive.more, prevLive.before);
      } else {
        clearOlder();
      }
      return false;
    }

    const prevEnd = entryNum(prevLive.after);
    const nextEnd = entryNum(nextSeg.after);
    if (prevEnd && nextEnd && nextEnd < prevEnd) return false;
    // Judge using pre-snapshot state (never the incoming snapshot's unread count):
    // a reader sitting at the bottom with 0 unread before reconnect follows live
    // to the latest tail; someone scrolled up or already holding unread keeps
    // their reading anchor in a detached history window.
    const hadUnread = (typeof prevUnread === "number"
      ? prevUnread
      : Number(prevObj?.read?.unread || 0)) > 0;
    const preserveReading = olderBusy || olderFailedBefore || aboveBottom || hadUnread;
    clearOlder();
    if (!preserveReading) return false;

    historyWindow = {
      entries: prevLive.entries,
      before: prevLive.before,
      after: prevLive.after,
      more: prevLive.more,
      newer: !prevEnd || !nextEnd || nextEnd > prevEnd,
      forUnread: !!(fromSnap && hadUnread),
      unreadBridgePages: 0,
    };
    if (allowBridge && historyWindow.forUnread && historyWindow.newer && liveSnapshotSeen &&
        !shared.mainChatScroll?.navigating) {
      void bridgeUnreadHistory();
    }
    return true;
  }
  function reconcileLiveEntries(prevSup, nextSup, { live = false, prevUnread, prevAboveBottom } = {}) {
    return reconcileHistory(prevSup, nextSup, { live, allowBridge: false, prevUnread, prevAboveBottom });
  }
  function syncHistoryWithLive(prevSup, { live = false, fromSnap = false, prevUnread, prevAboveBottom } = {}) {
    return reconcileHistory(prevSup, shared.sup, { live, fromSnap, allowBridge: true, prevUnread, prevAboveBottom });
  }
  // A missing target returns null. A failed or superseded request returns false.
  async function loadAround(id, current, nearest = false, { forUnread = false, silent = false } = {}) {
    if (!id) return false;
    const epoch = historyEpoch;
    const seq = ++aroundSeq;
    aroundController?.abort();
    aroundController = null;
    if (liveEntries().some((e) => e.id === id)) {
      leaveHistory();
    } else {
      const controller = typeof AbortController === "function" ? new AbortController() : null;
      aroundController = controller;
      let timer = 0, r;
      try {
        const req = Promise.resolve().then(() => (0, shared.api)(
          historyURL("around", id),
          controller ? { signal: controller.signal } : undefined,
        ));
        if (typeof setTimeout === "function") {
          req.catch(() => {});
          const timeout = new Promise((_, reject) => {
            timer = setTimeout(() => {
              controller?.abort();
              reject(Object.assign(new Error(globalThis.DuomuI18n?.t("hub.unreachable") ?? "连不上 hub，请检查网络后重试"), { name: "TimeoutError" }));
            }, HISTORY_AROUND_TIMEOUT_MS);
          });
          r = await Promise.race([req, timeout]);
        } else {
          r = await req;
        }
      } catch (err) {
        const stillSame = epoch === historyEpoch && seq === aroundSeq;
        const hasRead = typeof shared.superRead !== "undefined" ? shared.superRead : null;
        const firstUnreadVisible = !!(forUnread && hasRead?.read?.first_unread &&
          typeof shared.superMessage === "function" && (0, shared.superMessage)(hasRead.read.first_unread));
        const unreadStillHeld = !!(forUnread && (!hasRead || (hasRead.unread > 0 && hasRead.skippedUnread)));
        if (forUnread && !silent && !firstUnreadVisible && stillSame && shared.view === "collie" && (current() || unreadStillHeld)) {
          const getText = () => globalThis.DuomuI18n?.t("chat.loadUnreadFail") ?? "加载未读历史失败，已保留未读状态，请稍后重试";
          closeUnreadFailToast?.();
          closeUnreadFailToast = (0, shared.toast)(getText(), "attn", { getText }) || null;
        } else if (!forUnread && !silent && stillSame && current() && shared.view === "collie") {
          (0, shared.toast)(err.message, "attn");
        }
        return false;
      } finally {
        if (timer && typeof clearTimeout === "function") clearTimeout(timer);
        if (aroundController === controller) aroundController = null;
      }
      if (!current() || epoch !== historyEpoch || seq !== aroundSeq) return false;
      if (!r.entries.length || (!nearest && !r.entries.some((e) => e.id === id))) {
        if (!nearest) (0, shared.toast)(globalThis.DuomuI18n?.t("chat.msgGone") ?? "这条消息已经不在这里");
        return null;
      }
      olderPrefetch.cancel();
      olderFailedBefore = "";
      mergeTopicColors(r.topic_colors);
      if (forUnread) {
        r.forUnread = true;
        r.unreadBridgePages = 0;
      }
      historyWindow = r;
      joinLive();
    }
    if (forUnread) {
      closeUnreadFailToast?.();
      closeUnreadFailToast = null;
    }
    (0, shared.renderSuper)({ preserve: true });
    return true;
  }
  async function loadOlder() {
    const history = historyWindow;
    const before = olderFailedBefore || olderCursor();
    const epoch = historyEpoch;
    if (olderBusy || history?.newerBusy || !before) return false;
    const busyAnchor = shared.mainChatScroll?.captureSnapshot?.({ allowBottom: false }) || null;
    olderBusy = true;
    (0, shared.renderSuper)({ preserve: true, restore: busyAnchor });
    let anchor;
    try {
      const url = historyURL("before", before);
      const primed = olderPrefetch.get(url);
      const r = (primed && await primed) || await (0, shared.api)(url);
      if (history !== historyWindow || before !== (olderFailedBefore || olderCursor()) || epoch !== historyEpoch) return false;
      mergeTopicColors(r.topic_colors);
      anchor = shared.mainChatScroll?.captureSnapshot?.({ allowBottom: false }) || null;
      if (history) {
        const seen = new Set(history.entries.map((e) => e?.id).filter(Boolean));
        const added = r.entries.filter((e) => !e?.id || !seen.has(e.id));
        history.entries = [...added, ...history.entries];
        history.before = r.before || before;
        history.more = r.more;
      } else {
        const seen = new Set(older.map((e) => e?.id).filter(Boolean));
        const added = r.entries.filter((e) => !e?.id || !seen.has(e.id));
        older = [...added, ...older];
        olderBefore = r.before || before;
        olderMore = r.more;
      }
      olderFailedBefore = "";
      return r.entries.length > 0;
    } catch (err) {
      if (history === historyWindow) {
        olderFailedBefore = before;
        anchor = shared.mainChatScroll?.captureSnapshot?.({ allowBottom: false }) || null;
      }
      return false;
    } finally {
      olderBusy = false;
      (0, shared.renderSuper)({ preserve: true, restore: anchor });
    }
  }
  async function loadNewer(retry = false) {
    const history = historyWindow;
    if (!history?.newer || olderBusy || history.newerBusy || (history.newerFailed && !retry)) return;
    const busyAnchor = shared.mainChatScroll?.captureSnapshot?.({ allowBottom: false }) || null;
    history.newerBusy = true;
    (0, shared.renderSuper)({ preserve: true, restore: busyAnchor });
    let restore, loaded = false;
    try {
      const r = await (0, shared.api)(historyURL("after", history.after));
      if (history !== historyWindow) return;
      mergeTopicColors(r.topic_colors);
      restore = shared.mainChatScroll?.captureSnapshot?.({ allowBottom: false }) || null;
      const seen = new Set(history.entries.map((e) => e?.id).filter(Boolean));
      const added = r.entries.filter((e) => !e?.id || !seen.has(e.id));
      if (added.length) history.entries = [...history.entries, ...added];
      history.after = r.after || history.after;
      history.newer = r.newer;
      history.newerFailed = false;
      loaded = true;
    } catch (err) {
      if (history === historyWindow) {
        history.newerFailed = true;
        restore = shared.mainChatScroll?.captureSnapshot?.({ allowBottom: false }) || null;
      }
    } finally {
      history.newerBusy = false;
      if (history === historyWindow) {
        if (loaded) joinLive();
        (0, shared.renderSuper)({ preserve: true, restore: restore });
      }
    }
  }
  function olderPagerHTML() {
    const rowClass = "earlier-row";
    if (olderBusy) return `<div class="${rowClass}" role="status">${globalThis.DuomuI18n?.t("common.loading") ?? "加载中…"}</div>`;
    if (olderFailedBefore) return `<div class="${rowClass}"><button type="button" class="btn" data-load-older>${globalThis.DuomuI18n?.t("chat.loadOlderFail") ?? "加载历史失败，重试"}</button></div>`;
    if (historyWindow?.more) return `<div class="${rowClass}"><button type="button" class="btn" data-load-older>${globalThis.DuomuI18n?.t("chat.loadOlder") ?? "加载更早消息"}</button></div>`;
    return "";
  }
  function newerPagerHTML() {
    if (historyWindow?.newerBusy) return `<div class="earlier-row newer-row" role="status">${globalThis.DuomuI18n?.t("common.loading") ?? "加载中…"}</div>`;
    if (historyWindow?.newer) return `<div class="earlier-row newer-row"><button type="button" class="btn" data-load-newer>${historyWindow.newerFailed ? (globalThis.DuomuI18n?.t("chat.loadNewerFail") ?? "加载更新消息失败，重试") : (globalThis.DuomuI18n?.t("chat.loadNewer") ?? "加载更新消息")}</button></div>`;
    return "";
  }
  // An edge can be reached without any scroll event when most rows are folded.
  function historyPagingHTML(html) {
    const older = olderPagerHTML();
    const newer = newerPagerHTML();
    return (older ? older : "") + html + (newer ? newer : "");
  }
  // Where scroller sc puts element m in its middle.
  function centerTop(sc, m) {
    const sr = sc.getBoundingClientRect(), mr = m.getBoundingClientRect();
    return Math.max(0, Math.min(sc.scrollHeight - sc.clientHeight, sc.scrollTop + (mr.top - sr.top) - Math.max(24, (sc.clientHeight - mr.height) / 2)));
  }
  let landingMarks = [];
  let landingMarkTimer = 0;
  function clearLandingMarks() {
    clearTimeout(landingMarkTimer);
    landingMarkTimer = 0;
    for (const mark of landingMarks) {
      const parent = mark.parentNode;
      if (!parent) continue;
      parent.replaceChild(document.createTextNode(mark.textContent || ""), mark);
      parent.normalize();
    }
    landingMarks = [];
  }
  function applyLandingWordHighlight(root, rawQuery) {
    clearLandingMarks();
    const terms = [...new Set(String(rawQuery || "").trim().split(/\s+/).filter((w) => w.length >= 1))];
    if (!root || !terms.length || typeof document.createTreeWalker !== "function") return;
    const pattern = new RegExp("(" + terms.map((w) => w.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join("|") + ")", "gi");
    const scopeEl = root.querySelector(".chat-quote-body") || root;
    const walker = document.createTreeWalker(scopeEl, NodeFilter.SHOW_TEXT, {
      acceptNode(node) {
        if (!node.nodeValue || !node.nodeValue.trim()) return NodeFilter.FILTER_REJECT;
        const p = node.parentElement;
        if (!p || p.closest("button, mark, script, style, .msg-acts, .reply-opts, .msg-recall-row")) return NodeFilter.FILTER_REJECT;
        return NodeFilter.FILTER_ACCEPT;
      },
    });
    const nodes = [];
    let n;
    while ((n = walker.nextNode())) nodes.push(n);
    const created = [];
    for (const textNode of nodes) {
      const val = textNode.nodeValue;
      pattern.lastIndex = 0;
      if (!pattern.test(val)) continue;
      pattern.lastIndex = 0;
      const frag = document.createDocumentFragment();
      let last = 0;
      for (const m of val.matchAll(pattern)) {
        if (m.index > last) frag.append(document.createTextNode(val.slice(last, m.index)));
        if (!m[0]) continue;
        const mark = document.createElement("mark");
        mark.className = "search-hit-mark";
        mark.textContent = m[0];
        frag.append(mark);
        created.push(mark);
        last = m.index + m[0].length;
      }
      if (last < val.length) frag.append(document.createTextNode(val.slice(last)));
      textNode.parentNode?.replaceChild(frag, textNode);
    }
    landingMarks = created;
    if (created.length) {
      landingMarkTimer = setTimeout(clearLandingMarks, 4500);
    }
  }

  const chatEntrySelector = (id) => `:is(.msg, .event)[data-id="${CSS.escape(id)}"]`;
  async function jumpToEntry(id, opts = {}) {
    if (!id) return;
    const token = shared.mainChatScroll.beginNavigation("entry", id);
    const current = () => shared.mainChatScroll.valid(token) && shared.view === "collie";
    shared.readOpenPending = false;
    shared.pendingOpen = false;
    (0, shared.renderPendingBar)();
    const sel = `#super-thread ${chatEntrySelector(id)}`;
    if (typeof shared.clearTopicFilterForEntry === "function") shared.clearTopicFilterForEntry(id, { onlyIfKnown: true });
    // Folded into a run, or in the run open beside: show it there.
    const inRun = () => shared.runs.folded.has(id) || (!!shared.runOpen && shared.runs.member.get(id) === shared.runOpen.root);
    if (inRun()) {
      if (typeof shared.unreadLoadPending !== "undefined") shared.unreadLoadPending = false;
      shared.mainChatScroll.cancelNavigation(token);
      (0, shared.openRun)(shared.runs.member.get(id), id);
      return;
    }
    if (shared.sup.quiet_chat && shared.quietChatReveal !== id) {
      shared.quietChatReveal = id;
      (0, shared.renderSuper)();
    }
    let m = document.querySelector(sel);
    if (!m) {
      if (!await loadAround(id, current) || !current()) return;
      if (typeof shared.clearTopicFilterForEntry === "function") shared.clearTopicFilterForEntry(id);
      if (inRun()) {
        if (typeof shared.unreadLoadPending !== "undefined") shared.unreadLoadPending = false;
        shared.mainChatScroll.cancelNavigation(token);
        (0, shared.openRun)(shared.runs.member.get(id), id);
        return;
      }
      m = document.querySelector(sel);
      if (!m) {
        shared.mainChatScroll.cancelNavigation(token);
        (0, shared.toast)(globalThis.DuomuI18n?.t("chat.msgGone") ?? "这条消息已经不在这里");
        return;
      }
    }
    if (m.closest?.(".pt-hide") || m.classList?.contains?.("pt-hide")) {
      if (typeof shared.clearTopicFilter === "function") shared.clearTopicFilter();
      m = document.querySelector(sel);
      if (!m) { shared.mainChatScroll.cancelNavigation(token); return; }
    }
    if (!current()) return;
    shared.flashEntry = { id, until: Date.now() + 2200 };
    const result = await shared.mainChatScroll.scrollToTarget(token, { el: m, align: "center" });
    if (result.cancelled || !current()) return;
    const hit = document.querySelector(sel);
    if (typeof shared.unreadLoadPending !== "undefined") shared.unreadLoadPending = false;
    shared.mainChatScroll.land(token, {
      mode: "anchor",
      id,
      viewportY: hit ? hit.getBoundingClientRect().top : undefined,
    });
    (0, shared.captureViewScroll)("collie", null, shared.navCur);
    (0, shared.updateSuperJump)();
    shared.flashEntry = { id, until: Date.now() + 1550 };
    if (hit) {
      (0, shared.replayClass)(hit, "flash");
      if (opts?.highlightQuery) applyLandingWordHighlight(hit, opts.highlightQuery);
    }
    setTimeout(() => {
      if (shared.flashEntry.id === id && Date.now() >= shared.flashEntry.until) {
        document.querySelector(sel)?.classList.remove("flash");
      }
    }, 1600);
  }

});
