duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get mainChatScroll() { return controller; },
    // Compatibility surface for modules that still reason about jump state.
    get jumpPinned() { return controller.jumpPinned; },
    get jumpPinId() { return controller.jumpPinId; },
    get entryScrolling() { return controller.navigating; },
  };

  // The single owner of scrollTop for #v-duomu > .viewer.chatbg.
  //
  // Three mutually exclusive modes replace the old pile of overlapping flags
  // (jumpPinned / entryScrolling / superJumping / activeDuomuRestore /
  // duomuAnchorGuard / programmaticScrollUntil):
  //
  //   following-bottom    pin to the newest content; late layout re-pins
  //   reading-anchored    one anchor card held at a fixed viewport Y through
  //                       any DOM or viewport change above it
  //   navigating-to-target deterministic jump; background events never cancel
  //
  // Only user input (wheel / touch / scrollbar / keyboard) cancels a jump.
  const TOP_PAD = 20;
  const CENTER_MIN = 24;
  const ANCHOR_EDGE = 4;
  const PROGRAMMATIC_TOLERANCE_PX = 2;
  const IDLE_MS = 200;
  const STABLE_MS = 180;
  const NAV_TIMEOUT_MS = 3000;
  const RESIZE_SETTLE_MS = 450;

  let mode = "following-bottom";
  let anchor = null; // { id, viewportY, pinnedByJump }
  let nav = null; // { token, kind, targetId }
  let navSeq = 0;
  let userActive = false;
  let userGesture = false;
  let userScrolled = false;
  let pendingRevealTopId = "";
  let idleTimer = 0;
  let ro = null;
  let roRAF = 0;
  let started = false;
  // Writes issued by the controller itself: scroll events produced by those
  // writes must not drive progressive-read, paging or skip-anchor release,
  // which only react to real user scrolling.
  let programmaticPending = 0;
  let programmaticTop = null;
  let programmaticRAF = 0;
  // Last observed scroller client height, used to only pull the linked option
  // card back when the viewport actually shrinks (input growth, keyboard).
  let lastClientH = 0;
  // Unfolding or rotating makes the browser move the scroller itself. Those
  // scroll events are layout, not a reader leaving the bottom.
  let resizedUntil = 0;
  const frameListeners = new Set();

  const sc = () => shared.$?.("#super-thread")?.parentElement || null;
  const thread = () => shared.$?.("#super-thread") || null;
  // A parked chat keeps its place while messages arrive, like a visible one.
  const inDuomu = () => shared.view === "collie" || !!shared.tabShell?.isParked("chat");
  const entryEl = (id) => {
    if (!id) return null;
    const b = thread();
    return b?.querySelector(`:is(.msg, .event)[data-id="${CSS.escape(id)}"]`) || null;
  };
  const atBottom = () => {
    const el = sc();
    return !!el?.clientHeight &&
      el.scrollHeight - el.scrollTop - el.clientHeight <= shared.AT_BOTTOM_PX;
  };

  // Scroll events are dispatched as a separate task before the next animation
  // frame, so a rAF sweep clears the flag if a write produced no scroll event.
  function armProgrammatic(top = null) {
    programmaticPending++;
    programmaticTop = top;
    if (programmaticRAF || typeof requestAnimationFrame !== "function") return;
    programmaticRAF = requestAnimationFrame(() => {
      programmaticRAF = 0;
      programmaticPending = 0;
      programmaticTop = null;
    });
  }

  function writeTop(top) {
    const el = sc();
    if (!el) return;
    const clamped = Math.max(0, Math.min(top, el.scrollHeight - el.clientHeight));
    if (Math.abs(clamped - el.scrollTop) < 0.5) return;
    // Keep the generic view-level scroll capture and the cross-view
    // _loadMore gate aware that this write is programmatic.
    shared.markProgrammaticScroll?.();
    armProgrammatic(clamped);
    el.scrollTop = clamped;
    if (programmaticPending > 0) programmaticTop = el.scrollTop;
  }

  // First talk row crossing the top edge; the anchor for quiet reading.
  function firstVisibleRow() {
    const b = thread(), el = sc();
    if (!b || !el || el.clientHeight <= 0) return null;
    let msgs = b.querySelectorAll(".msg[data-id]");
    if (!msgs.length) msgs = b.querySelectorAll(":is(.msg, .event)[data-id]");
    if (!msgs.length) return null;
    const edge = el.getBoundingClientRect().top + ANCHOR_EDGE;
    let lo = 0, hi = msgs.length - 1, pick = msgs[msgs.length - 1];
    while (lo <= hi) {
      const mid = (lo + hi) >> 1;
      const mr = msgs[mid].getBoundingClientRect();
      const bottom = typeof mr.bottom === "number" ? mr.bottom : mr.top + 1;
      if (bottom > edge) { pick = msgs[mid]; hi = mid - 1; }
      else lo = mid + 1;
    }
    return pick.dataset.id ? { id: pick.dataset.id, viewportY: pick.getBoundingClientRect().top } : null;
  }

  function clearIdle() {
    if (idleTimer) { clearTimeout(idleTimer); idleTimer = 0; }
  }

  function followBottom() {
    clearIdle();
    userActive = false;
    userGesture = false;
    pendingRevealTopId = "";
    mode = "following-bottom";
    anchor = null;
    const el = sc();
    if (el) writeTop(el.scrollHeight);
  }

  function settleFromCurrent() {
    clearIdle();
    pendingRevealTopId = "";
    const el = sc();
    if (!el || !inDuomu() || el.clientHeight <= 0) return;
    const history = shared.readingHistory;
    const unread = shared.superRead?.unread || 0;
    if (!history && !unread && atBottom()) { followBottom(); return; }
    const row = firstVisibleRow();
    if (row) {
      mode = "reading-anchored";
      anchor = { id: row.id, viewportY: row.viewportY, pinnedByJump: false };
    } else {
      mode = "reading-anchored";
    }
  }

  function markUserIntent() {
    resizedUntil = 0;
    if (!inDuomu()) return;
    if (!userActive) {
      userScrolled = false;
      pendingRevealTopId = "";
    }
    userActive = true;
    userGesture = true;
    if (nav) {
      // Only the user cancels a navigation; SSE frames, read acks and timer
      // ticks never do.
      nav.token.cancelled = true;
      nav = null;
      settleFromCurrent();
      return;
    }
    clearIdle();
  }

  function scheduleIdle() {
    clearIdle();
    idleTimer = setTimeout(() => {
      idleTimer = 0;
      if (!userActive) return;
      userActive = false;
      userGesture = false;
      if (nav) { pendingRevealTopId = ""; return; }
      // An input at either boundary can produce no scroll event, even if
      // content grows while the gesture temporarily suppresses pinning.
      if (userScrolled) settleFromCurrent();
      else reconcile();
    }, IDLE_MS);
  }

  function revealTop(id) {
    const el = sc();
    const revealEl = id ? entryEl(id) : null;
    if (!el || !revealEl || el.clientHeight <= 0) return false;
    const sr = el.getBoundingClientRect(), er = revealEl.getBoundingClientRect();
    const wantTop = Math.max(0, Math.round(el.scrollTop + (er.top - sr.top) - TOP_PAD));
    const maxTop = el.scrollHeight - el.clientHeight;
    const overflows = er.height > el.clientHeight - TOP_PAD - 16 || maxTop - wantTop > 24;
    if (overflows && maxTop > wantTop + 16) {
      mode = "reading-anchored";
      writeTop(wantTop);
      anchor = { id, viewportY: revealEl.getBoundingClientRect().top, pinnedByJump: false };
      return true;
    }
    return false;
  }

  // Re-pin the anchor using viewport-absolute Y: growth below the anchor
  // changes nothing, growth above it is corrected in a single write.
  function reconcile() {
    const el = sc();
    if (!el || !inDuomu() || el.clientHeight <= 0) return;
    // Never fight a user who is scrolling or selecting text.
    if (userActive || shared.chatSelectionActive?.()) return;
    const opt = shared.optCompose;
    const linked = !!opt?.isLinked?.("main");
    // The linked composer only owns visibility while the scroller actually
    // shrinks: a background SSE frame while the user reads upward must not
    // drag the viewport back to the reply card.
    if (linked && lastClientH && el.clientHeight < lastClientH) {
      opt.ensureLinkedVisible("main");
    }
    lastClientH = el.clientHeight;
    if (opt?.suppressesPin?.()) return;
    // While linked, never auto-pin to the live tail; anchored compensation
    // below still runs normally.
    if (linked && mode === "following-bottom") return;
    if (mode === "following-bottom") {
      if (nav) return;
      const revealId = pendingRevealTopId;
      pendingRevealTopId = "";
      if (revealId && !shared.readingHistory && revealTop(revealId)) return;
      // A history window or an unread waterline means the reader is not at
      // the live tail: drop the bottom pin instead of yanking them down.
      if (shared.readingHistory || (shared.superRead?.unread || 0) > 0) {
        settleFromCurrent();
        return;
      }
      writeTop(el.scrollHeight);
      return;
    }
    if (mode !== "reading-anchored" || !anchor) return;
    const target = entryEl(anchor.id);
    if (!target) {
      const row = firstVisibleRow();
      if (row) anchor = { id: row.id, viewportY: row.viewportY, pinnedByJump: false };
      return;
    }
    const delta = target.getBoundingClientRect().top - anchor.viewportY;
    if (Math.abs(delta) >= 0.5) writeTop(el.scrollTop + delta);
  }

  // A viewer that grows makes the browser clamp scrollTop; the scroll event it
  // raises must not count as the user leaving the bottom.
  function expectClampScroll() {
    if (mode === "following-bottom" && !userActive) {
      resizedUntil = performance.now() + RESIZE_SETTLE_MS;
    }
  }

  // Chrome above the viewer changed height in this task: correct the position
  // before the paint, since the ResizeObserver path lands one frame later.
  function reconcileNow() {
    expectClampScroll();
    reconcile();
  }

  function scheduleReconcile() {
    if (typeof requestAnimationFrame !== "function") { reconcile(); return; }
    if (roRAF) return;
    roRAF = requestAnimationFrame(() => { roRAF = 0; reconcile(); });
  }

  // ───────────────────────────── navigation
  function beginNavigation(kind, targetId = "") {
    if (nav) nav.token.cancelled = true;
    const token = { seq: ++navSeq, kind, targetId, cancelled: false };
    nav = { token, kind, targetId };
    mode = "navigating-to-target";
    anchor = null;
    userActive = false;
    userGesture = false;
    pendingRevealTopId = "";
    clearIdle();
    return token;
  }

  const valid = (token) => !!nav && nav.token === token && !token.cancelled;

  function cancelNavigation(token) {
    if (!nav) return;
    if (token && nav.token !== token) return;
    nav.token.cancelled = true;
    nav = null;
    settleFromCurrent();
  }

  function targetTopFor(el, align) {
    const el2 = sc();
    if (!el2 || !el) return 0;
    const sr = el2.getBoundingClientRect(), mr = el.getBoundingClientRect();
    if (align === "top") {
      return Math.max(0, Math.min(el2.scrollHeight - el2.clientHeight,
        el2.scrollTop + (mr.top - sr.top) - TOP_PAD));
    }
    return Math.max(0, Math.min(el2.scrollHeight - el2.clientHeight,
      el2.scrollTop + (mr.top - sr.top) - Math.max(CENTER_MIN, (el2.clientHeight - mr.height) / 2)));
  }

  // Resolve when the smooth scroll truly settles: scrollend, or two stable
  // frames with no scrollTop change for STABLE_MS. A busy main thread no
  // longer ends the wait early (the old 110ms idle misfire). A cancelled
  // navigation or an instant/zero-distance write resolves immediately.
  function settleScroll(token = null) {
    const el = sc();
    if (!el) return Promise.resolve();
    if (token?.cancelled) return Promise.resolve();
    return new Promise((resolve) => {
      let timer = 0, stableSince = 0, lastTop = el.scrollTop;
      const cleanup = () => {
        clearTimeout(timer);
        el.removeEventListener("scrollend", onEnd);
        el.removeEventListener("scroll", onScroll);
        cancelAnimationFrame(raf);
        resolve();
      };
      const onEnd = () => cleanup();
      const onScroll = () => {
        if (token?.cancelled) { cleanup(); return; }
        stableSince = 0;
        clearTimeout(timer);
        timer = setTimeout(cleanup, STABLE_MS);
      };
      let raf = 0;
      const frame = () => {
        raf = requestAnimationFrame(frame);
        if (token?.cancelled) { cleanup(); return; }
        if (el.scrollTop === lastTop) {
          if (!stableSince) stableSince = performance.now();
          else if (performance.now() - stableSince >= STABLE_MS) cleanup();
        } else {
          stableSince = 0;
          lastTop = el.scrollTop;
        }
      };
      el.addEventListener("scrollend", onEnd, { once: true });
      el.addEventListener("scroll", onScroll, { passive: true });
      timer = setTimeout(cleanup, NAV_TIMEOUT_MS);
      raf = requestAnimationFrame(frame);
    });
  }

  function resolveWant(spec) {
    if (typeof spec.top === "number") return spec.top;
    if (typeof spec.resolveTop === "function") {
      const resolved = spec.resolveTop();
      if (typeof resolved === "number") return resolved;
    }
    return targetTopFor(spec.el, spec.align || "center");
  }

  // Recompute the desired position after the scroll settles: a live callback
  // sees late layout shifts; a connected element is re-measured directly.
  function resolveLanded(spec) {
    if (typeof spec.resolveTop === "function") return spec.resolveTop();
    if (spec.el?.isConnected) return targetTopFor(spec.el, spec.align || "center");
    return null;
  }

  async function scrollToTarget(token, spec) {
    const el = sc();
    if (!el || !valid(token)) return { cancelled: true };
    const want = resolveWant(spec);
    const smooth = spec.behavior !== "auto" &&
      !matchMedia("(prefers-reduced-motion: reduce)").matches;
    if (!smooth || Math.abs(want - el.scrollTop) < 1) {
      if (Math.abs(want - el.scrollTop) >= 0.5) writeTop(want);
      if (!valid(token)) return { cancelled: true };
    } else {
      // Long jumps teleport most of the distance first, all under navigation
      // protection, so no SSE frame can cut the animation in half.
      if (Math.abs(want - el.scrollTop) > el.clientHeight * 2.2) {
        writeTop(want - Math.sign(want - el.scrollTop) * el.clientHeight * 0.9);
      }
      shared.markProgrammaticScroll?.(200);
      armProgrammatic();
      el.scrollTo({ top: want, behavior: "smooth" });
      await settleScroll(token);
      if (!valid(token)) return { cancelled: true };
    }
    // Landing recheck: late images or SSE layout may have shifted the target.
    const landed = resolveLanded(spec);
    if (landed !== null && Math.abs(el.scrollTop - landed) > 2) writeTop(landed);
    return { cancelled: false, top: el.scrollTop };
  }

  function land(token, landing) {
    if (!valid(token)) return false;
    nav = null;
    if (landing.mode === "bottom") { followBottom(); return true; }
    const el = entryEl(landing.id);
    const viewportY = typeof landing.viewportY === "number"
      ? landing.viewportY
      : el?.getBoundingClientRect().top;
    if (!el || typeof viewportY !== "number") { followBottom(); return false; }
    mode = "reading-anchored";
    anchor = { id: landing.id, viewportY, pinnedByJump: landing.pinnedByJump !== false };
    reconcile();
    return true;
  }

  // Close a navigation while restoring a captured reading snapshot (route
  // re-entry): the snapshot carries viewport-relative offsets, so the restore
  // is never marked as a jump pin.
  function landSnapshot(token, snap) {
    if (!valid(token) || !snap) return false;
    nav = null;
    restoreSnapshot(snap);
    return true;
  }

  // ───────────────────────────── render integration
  // Called once after every keyed DOM patch. followBottom mirrors the
  // reader's intent computed by the renderer; revealTopId is a genuinely new
  // tall tail reply whose start should stay on screen.
  function handleRender({ followBottom: stickBottom = false, revealTopId = "", explicit = false } = {}) {
    const el = sc();
    if (!el || !inDuomu() || el.clientHeight <= 0) return;
    if (mode === "navigating-to-target") return;
    if (stickBottom) {
      if (userGesture && !explicit) {
        if (revealTopId && !userScrolled && !pendingRevealTopId) pendingRevealTopId = revealTopId;
        return;
      }
      pendingRevealTopId = "";
      if (revealTop(revealTopId)) return;
      followBottom();
      return;
    }
    if (userGesture && mode === "following-bottom" && !shared.readingHistory && (pendingRevealTopId || !(shared.superRead?.unread > 0))) return;
    // The renderer judged this frame as non-live (unread waterline, history
    // window or explicit preserve): a bottom pin here would yank the reader
    // on the next layout change, so settle into an anchored position instead.
    if (mode === "following-bottom") {
      settleFromCurrent();
      return;
    }
    if (mode === "reading-anchored") reconcile();
  }

  // opt-compose: reveal a card the user is replying to, without fighting the
  // active mode.
  function requestReveal(id, pad = 10) {
    const el = sc(), b = thread();
    if (!el || !b || el.clientHeight <= 0 || nav) return;
    const msg = b.querySelector(`.msg[data-id="${CSS.escape(id)}"]`);
    if (!msg) return;
    const stem = msg.querySelector(".chat-quote-body") || msg;
    const vRect = el.getBoundingClientRect();
    const rRect = msg.getBoundingClientRect();
    const mRect = stem.getBoundingClientRect();
    let delta = 0;
    if (rRect.height > vRect.height - pad * 2 || mRect.top < vRect.top + pad) {
      delta = mRect.top - (vRect.top + pad);
    } else if (rRect.bottom > vRect.bottom - pad) {
      delta = Math.min(rRect.bottom - (vRect.bottom - pad),
        Math.max(0, mRect.top - (vRect.top + pad)));
    }
    if (Math.abs(delta) > 0.5) {
      writeTop(el.scrollTop + delta);
      if (anchor && entryEl(anchor.id)) anchor.viewportY = entryEl(anchor.id).getBoundingClientRect().top;
    }
  }

  function adjustBy(delta) {
    const el = sc();
    if (!el || !delta || nav) return;
    writeTop(el.scrollTop + delta);
    if (anchor && entryEl(anchor.id)) anchor.viewportY = entryEl(anchor.id).getBoundingClientRect().top;
  }

  // Rows changed size by themselves and moved the page by delta. Unlike
  // adjustBy, the anchor keeps its place: scrollTop snaps to whole pixels, and
  // taking over the snapped place each time would let the reader drift.
  function undoShift(delta) {
    const el = sc();
    if (!el || !delta || nav) return;
    const row = anchor && entryEl(anchor.id);
    const off = row ? row.getBoundingClientRect().top - anchor.viewportY : NaN;
    if (Math.abs(off - delta) < 1) writeTop(el.scrollTop + off);
    else adjustBy(delta);
  }

  function captureSnapshot({ allowBottom = true } = {}) {
    const el = sc();
    if (!el || el.clientHeight <= 0) return null;
    if (allowBottom && !shared.readingHistory && !userActive && (mode === "following-bottom" || atBottom())) {
      return { atBottom: true, anchorId: "", anchorOffset: 0 };
    }
    if (!userActive && mode === "reading-anchored" && anchor) {
      const target = entryEl(anchor.id);
      if (target) {
        const sr = el.getBoundingClientRect();
        const srBottom = typeof sr.bottom === "number" ? sr.bottom : sr.top + el.clientHeight;
        const mr = target.getBoundingClientRect();
        const bottom = typeof mr.bottom === "number" ? mr.bottom : mr.top + 1;
        if (typeof mr.top === "number" && bottom > sr.top && mr.top < srBottom) {
          return {
            atBottom: false,
            anchorId: anchor.id,
            anchorOffset: mr.top - sr.top,
          };
        }
      }
    }
    const row = firstVisibleRow();
    if (row) {
      return {
        atBottom: false,
        anchorId: row.id,
        anchorOffset: row.viewportY - el.getBoundingClientRect().top,
      };
    }
    return { atBottom: false, anchorId: "", anchorOffset: 0, scrollTop: el.scrollTop };
  }

  function restoreSnapshot(snap) {
    const el = sc();
    if (!el || !snap) return;
    pendingRevealTopId = "";
    if (snap.atBottom && !shared.readingHistory) { followBottom(); return; }
    if (snap.anchorId) {
      const target = entryEl(snap.anchorId);
      if (target) {
        mode = "reading-anchored";
        anchor = {
          id: snap.anchorId,
          viewportY: el.getBoundingClientRect().top + snap.anchorOffset,
          pinnedByJump: false,
        };
        if (userActive && !shared.chatSelectionActive?.()) {
          // Compensate a synchronous DOM mutation (such as history prepend) in
          // one relative write while preserving the active gesture state.
          const delta = target.getBoundingClientRect().top - anchor.viewportY;
          if (Math.abs(delta) >= 0.5) writeTop(el.scrollTop + delta);
        } else {
          reconcile();
        }
        return;
      }
    }
    writeTop(snap.scrollTop || 0);
    if (!userActive) settleFromCurrent();
  }

  function addFrameListener(fn) { frameListeners.add(fn); return () => frameListeners.delete(fn); }

  function start() {
    if (started) return;
    started = true;
    const el = sc(), b = thread();
    if (!el || !b) return;
    el.addEventListener("wheel", () => {
      markUserIntent();
      scheduleIdle();
    }, { passive: true });
    el.addEventListener("touchstart", markUserIntent, { passive: true });
    el.addEventListener("touchmove", markUserIntent, { passive: true });
    el.addEventListener("touchend", scheduleIdle, { passive: true });
    el.addEventListener("touchcancel", scheduleIdle, { passive: true });
    // Only a press directly on the scroller (scrollbar drag / empty track)
    // marks intent: clicks on message buttons, links or cards must not latch
    // userActive, since a plain click fires no scroll event to release it.
    el.addEventListener("pointerdown", (ev) => {
      if (ev.target === el) markUserIntent();
    }, { passive: true });
    el.addEventListener("pointerup", scheduleIdle, { passive: true });
    el.addEventListener("pointercancel", scheduleIdle, { passive: true });
    el.addEventListener("keydown", (ev) => {
      if (ev.target === el && ["ArrowDown", "ArrowUp", "PageDown", "PageUp", "Home", "End", " "].includes(ev.key)) {
        markUserIntent();
        scheduleIdle();
      }
    });
    el.addEventListener("scroll", () => {
      // Smooth navigation scrolls are programmatic too; instant writes arm
      // the flag directly in writeTop. If a user gesture moved the scroller
      // away from the programmatic target before the coalesced scroll event
      // arrived, treat it as a real user scroll instead of yanking back.
      const movedAway = userGesture && programmaticTop !== null &&
        Math.abs(el.scrollTop - programmaticTop) > PROGRAMMATIC_TOLERANCE_PX;
      const programmatic = (programmaticPending > 0 && !movedAway) || !!nav || performance.now() < resizedUntil;
      if (!programmatic && !nav) {
        userScrolled = true;
        userActive = true;
        pendingRevealTopId = "";
        scheduleIdle();
      }
      for (const fn of frameListeners) {
        try { fn(programmatic); } catch (err) { console.warn("main chat scroll listener:", err); }
      }
      programmaticPending = 0;
      programmaticTop = null;
    }, { passive: true });
    addEventListener("resize", () => {
      expectClampScroll();
      scheduleReconcile();
    });
    if (typeof ResizeObserver === "function") {
      ro = new ResizeObserver(scheduleReconcile);
      ro.observe(b);
      ro.observe(el);
    }
  }

  const controller = {
    start,
    viewportChanged: scheduleReconcile,
    reconcileNow,
    get mode() { return mode; },
    get navigating() { return mode === "navigating-to-target"; },
    get navTargetId() { return nav?.targetId || ""; },
    get jumpPinned() {
      return mode === "navigating-to-target" ||
        (mode === "reading-anchored" && !!anchor?.pinnedByJump);
    },
    get jumpPinId() {
      if (mode === "navigating-to-target") return nav?.targetId || "";
      if (mode === "reading-anchored" && anchor?.pinnedByJump) return anchor.id;
      return "";
    },
    get userInteracting() { return userActive; },
    atBottom,
    beginNavigation,
    cancelNavigation,
    valid,
    scrollToTarget,
    land,
    landSnapshot,
    handleRender,
    followBottom,
    settle: settleFromCurrent,
    requestReveal,
    adjustBy,
    undoShift,
    captureSnapshot,
    restoreSnapshot,
    addFrameListener,
    targetTopFor,
  };
});
