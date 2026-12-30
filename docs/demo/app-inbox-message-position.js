duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get inboxDetailOpts() { return inboxDetailOpts; },
    get inboxBottomDistance() { return inboxBottomDistance; },
    get captureInboxMessagePosition() { return captureInboxMessagePosition; },
    get inboxUnreadTop() { return inboxUnreadTop; },
    get placeInboxMessages() { return placeInboxMessages; },
    get restoreInboxTopicFocus() { return restoreInboxTopicFocus; },
    get syncConvJumps() { return syncConvJumps; },
    get jumpInboxBottom() { return jumpInboxBottom; },
    get bindConvMsgs() { return bindConvMsgs; },
  };

  function inboxDetailOpts() {
    const u = shared.inboxUnread && shared.inboxUnread.conv === shared.inboxCur ? shared.inboxUnread : null;
    const lark = shared.inboxLark.opts();
    const mentionJump = u?.mentionMore || (u?.mentionId && (lark.topicFilter !== "subscribed" ||
      shared.inboxDetail?.msgs?.some((m) => m.id === u.mentionId && m.subscribed)));
    const dr = shared.inboxDraft && shared.inboxDraft.conv === shared.inboxCur ? shared.inboxDraft : null;
    return {
      settingsOpen: shared.inboxCfgOpen,
      workbench: (0, shared.workbenchInbox)(),
      preview: shared.inboxDetail ? null : shared.inboxPreview,
      skeleton: !shared.inboxDetail && shared.inboxPreview ? (0, shared.skeletonHTML)() : "",
      loadError: shared.inboxDetail ? "" : shared.inboxLoadError,
      loadSlow: !shared.inboxDetail && shared.inboxLoadSlow,
      unreadAnchor: u?.anchorId || "",
      unreadCount: u?.count || 0,
      unreadExact: !!u?.exact,
      mentionJump: !!mentionJump,
      mentionLoading: !!u?.mentionLoading,
      older: shared.inboxOlder && { next: shared.inboxOlder.next, loading: shared.inboxOlder.loading, error: shared.inboxOlder.error },
      composerMode: shared.inboxMode,
      sendShortcut: (0, shared.sendShortcut)(),
      draft: dr && { text: dr.text, loading: dr.loading, footer: dr.footer, via: dr.via, source: dr.source, reminderId: dr.reminderId },
      aiFooter: shared.inboxAiFooter,
      waitingDraft: shared.waitingDraftHref?.() || "",
      inputText: shared.inboxInput,
      inputReminder: shared.activeInboxLink?.prefilled && (shared.activeInboxLink.topicThread || "") === shared.inboxTopicContext ? shared.activeInboxLink.draft : "",
      linkedTopicStatus: shared.activeInboxLink?.topic && !shared.activeInboxLink.topicReady && !shared.inboxTopicContext
        ? shared.activeInboxLink.topicError || (globalThis.DuomuI18n?.t("inbox.openingTopic") ?? "正在打开飞书话题…") : "",
      dismissedOutRef: shared.store.get(`inboxOutAlert:${shared.inboxCur}`),
      sentBanner: shared.inboxSentBanner,
      ...lark,
    };
  }
  const inboxBottomDistance = (msgs) => msgs.scrollHeight - msgs.scrollTop - msgs.clientHeight;
  const inboxHistoryTail = "--inbox-history-tail";
  const inboxTailSize = (msgs) => Number.parseFloat(msgs.style.getPropertyValue(inboxHistoryTail)) || 0;
  function captureInboxMessagePosition(msgs) {
    if (!msgs) return null;
    const scrollTop = msgs.scrollTop;
    const edge = msgs.getBoundingClientRect().top;
    const anchor = [...msgs.children].find((row) => row.dataset.msgId && row.getBoundingClientRect().bottom > edge);
    return anchor ? { scrollTop, anchorId: anchor.dataset.msgId, offset: anchor.getBoundingClientRect().top - edge }
      : { scrollTop };
  }
  function inboxMessageAnchor(msgs, place) {
    return place.anchorId && msgs.querySelector(`[data-msg-id="${CSS.escape(place.anchorId)}"]`);
  }
  function inboxMessageTop(msgs, place, anchor = inboxMessageAnchor(msgs, place)) {
    return anchor ? msgs.scrollTop + anchor.getBoundingClientRect().top - msgs.getBoundingClientRect().top - place.offset
      : place.scrollTop;
  }
  function restoreInboxMessagePosition(msgs, place, keepAnchor = false) {
    const anchor = inboxMessageAnchor(msgs, place);
    const top = inboxMessageTop(msgs, place, anchor);
    const shortfall = top - msgs.scrollTop - inboxBottomDistance(msgs);
    if (keepAnchor && anchor && shortfall > 0 && msgs.scrollHeight > msgs.clientHeight) {
      // Preserve the blank space below a short window when older rows make it scrollable.
      msgs.style.setProperty(inboxHistoryTail, `${inboxTailSize(msgs) + Math.ceil(shortfall)}px`);
    }
    if (anchor ? Math.abs(top - msgs.scrollTop) >= 1 : top !== msgs.scrollTop) msgs.scrollTop = top;
  }
  function inboxUnreadTop(msgs, anchor) {
    return Math.max(0, anchor.offsetTop - msgs.offsetTop - 12);
  }
  function placeInboxMessages(msgs, opts, previous) {
    const returning = !opts.topicRoot && shared.inboxParentScroll;
    // Someone already reading the kept copy is not taken to the unread mark.
    const reading = previous.position && !previous.atBottom;
    const unread = shared.inboxUnread?.jump && !reading && msgs.classList.contains("lark-topic-feed") && msgs.querySelector("[data-unread-anchor]");
    if (returning) {
      shared.inboxParentScroll = null;
      shared.inboxNeedTop = shared.inboxNeedBottom = false;
      restoreInboxMessagePosition(msgs, returning);
    } else if (unread) {
      shared.inboxUnread.jump = false;
      shared.inboxNeedTop = shared.inboxNeedBottom = false;
      msgs.scrollTop = inboxUnreadTop(msgs, unread);
    } else if (shared.inboxNeedTop) {
      shared.inboxNeedTop = false;
      msgs.scrollTop = 0;
    } else if (shared.inboxNeedBottom || previous.atBottom) {
      if (shared.inboxNeedBottom) msgs.style.removeProperty(inboxHistoryTail);
      shared.inboxNeedBottom = false;
      if (inboxBottomDistance(msgs) >= 1) msgs.scrollTop = msgs.scrollHeight;
    } else if (previous.position) {
      restoreInboxMessagePosition(msgs, previous.position, previous.keepAnchor);
    }
  }
  function restoreInboxTopicFocus(msgs) {
    if (!msgs.classList.contains("lark-topic-feed")) return;
    if (shared.inboxFilterFocus) {
      (0, shared.$)("#inbox-detail [data-lark-filter=" + shared.inboxFilterFocus + "]")?.focus({ preventScroll: true });
      shared.inboxFilterFocus = "";
      return;
    }
    if (!shared.inboxTopicFocus) return;
    const { id, opener } = shared.inboxTopicFocus;
    const card = id && msgs.querySelector(`[data-msg-id="${CSS.escape(id)}"]`);
    const control = opener === "comment" ? "[data-lark-comment]" : opener === "body" ? ".lark-topic-body" : "h3 button";
    (card?.querySelector(control) || card?.querySelector(".lark-topic-body") || (0, shared.$)("#inbox-detail [data-lark-filter][aria-pressed=true]"))?.focus({ preventScroll: true });
    shared.inboxTopicFocus = null;
  }
  function inboxJumpBackTop(msgs) {
    if (!shared.inboxJumpBack) return null;
    const anchor = inboxMessageAnchor(msgs, shared.inboxJumpBack);
    if (!anchor) {
      shared.inboxJumpBack = null;
      return null;
    }
    const top = Math.max(0, inboxMessageTop(msgs, shared.inboxJumpBack, anchor));
    return top < msgs.scrollHeight - msgs.clientHeight - inboxTailSize(msgs) - 4 ? top : null;
  }
  function syncConvJumps() {
    const msgs = (0, shared.$)("#inbox-detail .conv-msgs");
    if (!msgs) return;
    const unread = (0, shared.$)("#inbox-detail [data-conv-jump-unread]");
    const mention = (0, shared.$)("#inbox-detail [data-conv-jump-mention]");
    const bottom = (0, shared.$)("#inbox-detail [data-conv-jump-bottom]");
    const u = shared.inboxUnread?.conv === shared.inboxCur && shared.inboxUnread.count > 0 ? shared.inboxUnread : null;
    const box = msgs.getBoundingClientRect();
    const direction = (anchor) => {
      if (!anchor) return "";
      const marker = anchor.getBoundingClientRect();
      return marker.bottom <= box.top ? "up" : marker.top >= box.bottom ? "down" : "";
    };
    const at = mention && u?.mentionId && msgs.querySelector(`[data-msg-id="${CSS.escape(u.mentionId)}"]`);
    const mentionDir = mention && (u?.mentionMore ? "up" : direction(at));
    const unreadDir = unread && u && !mentionDir && direction(msgs.querySelector("[data-unread-anchor]"));
    if (mention) {
      mention.hidden = !mentionDir;
      mention.classList.toggle("below", mentionDir === "down");
    }
    if (unread) {
      unread.hidden = !unreadDir;
      unread.classList.toggle("below", unreadDir === "down");
    }
    if (bottom) {
      const distance = inboxBottomDistance(msgs) - inboxTailSize(msgs);
      const animating = shared.inboxJumping.has(msgs);
      const backTop = inboxJumpBackTop(msgs);
      const back = animating ? shared.inboxJumping.get(msgs) : distance <= 4 && backTop !== null && backTop < msgs.scrollTop - 4;
      bottom.classList.toggle("points-up", !!back);
      const bottomLabel = back ? (globalThis.DuomuI18n?.t("inbox.jumpBack") ?? "返回上次阅读位置") : (globalThis.DuomuI18n?.t("inbox.jumpBottom") ?? "跳到最新消息");
      if (bottom.dataset) bottom.dataset.tip = bottomLabel;
      bottom.removeAttribute?.("title");
      bottom.setAttribute("aria-label", bottomLabel);
      bottom.hidden = !animating && !back && distance <= (backTop !== null ? 4 : 72);
    }
  }
  async function jumpInboxBottom(button) {
    const msgs = (0, shared.$)("#inbox-detail .conv-msgs");
    if (!msgs || shared.inboxJumping.has(msgs)) return;
    const returning = button.classList.contains("points-up");
    const backTop = returning ? inboxJumpBackTop(msgs) : null;
    if (returning && (backTop === null || backTop >= msgs.scrollTop - 4)) {
      syncConvJumps();
      return;
    }
    if (!returning) {
      if (shared.inboxCur.startsWith("larkx:")) shared.inboxJumpBack = captureInboxMessagePosition(msgs);
      msgs.style.removeProperty(inboxHistoryTail);
    }
    const top = returning ? backTop : msgs.scrollHeight - msgs.clientHeight;
    const smooth = !matchMedia("(prefers-reduced-motion: reduce)").matches;
    shared.inboxJumping.set(msgs, returning);
    try {
      await (0, shared.scrollToAsync)(msgs, top, smooth ? "smooth" : "instant");
    } finally {
      shared.inboxJumping.delete(msgs);
      syncConvJumps();
    }
  }
  function bindConvMsgs() {
    const msgs = (0, shared.$)("#inbox-detail .conv-msgs");
    if (!msgs) return;
    requestAnimationFrame(syncConvJumps);
    if (msgs._bound) return;
    msgs._bound = true;
    if ((0, shared.workbenchInbox)()) msgs.tabIndex = 0;
    let historyIntentUntil = 0, towardLatest = false, touchY = 0;
    const trimHistoryTail = () => {
      const tail = inboxTailSize(msgs);
      if (tail && inboxBottomDistance(msgs) <= tail + 1) msgs.style.removeProperty(inboxHistoryTail);
    };
    const historyIntent = (direction) => {
      (0, shared.engageInboxPreview)();
      historyIntentUntil = performance.now() + 1200;
      towardLatest = direction > 0;
      if (towardLatest) trimHistoryTail();
      if (direction < 0 && msgs.scrollTop <= 1) (0, shared.maybeLoadInboxOlder)(msgs);
    };
    msgs.addEventListener("wheel", (e) => historyIntent(e.deltaY), { passive: true });
    msgs.addEventListener("touchstart", (e) => { touchY = e.touches[0].clientY; }, { passive: true });
    msgs.addEventListener("touchmove", (e) => {
      const y = e.touches[0].clientY;
      historyIntent(touchY - y);
      touchY = y;
    }, { passive: true });
    msgs.addEventListener("pointerdown", () => historyIntent(0), { passive: true });
    msgs.addEventListener("focusin", shared.engageInboxPreview);
    msgs.addEventListener("keydown", (e) => {
      const older = ["Home", "PageUp", "ArrowUp"].includes(e.key);
      historyIntent(older ? -1 : Number(["End", "PageDown", "ArrowDown"].includes(e.key)));
    });
    msgs.addEventListener("scroll", () => {
      const now = performance.now();
      const userScroll = now < historyIntentUntil && now >= shared.programmaticScrollUntil;
      if (userScroll && towardLatest) trimHistoryTail();
      syncConvJumps();
      (0, shared.scheduleInboxReads)();
      if (userScroll) (0, shared.maybeLoadInboxOlder)(msgs);
    }, { passive: true });
    if (shared.inboxNeedBottom) {
      shared.inboxNeedBottom = false;
      msgs.scrollTop = msgs.scrollHeight;
    }
  }
});
