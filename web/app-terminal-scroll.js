duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get updateScreenScrollbar() { return updateScreenScrollbar; },
    get sendScreenHome() { return sendScreenHome; },
    get armTopProbe() { return armTopProbe; },
    get paintScreenLines() { return paintScreenLines; },
    get forwardScroll() { return forwardScroll; },
    get termTheme() { return termTheme; },
    get setTermLook() { return setTermLook; },
    get narrowScreen() { return narrowScreen; },
    get SCREEN_RESIZE_DEBOUNCE_MS() { return SCREEN_RESIZE_DEBOUNCE_MS; },
    get SCREEN_RESIZE_IDLE_MS() { return SCREEN_RESIZE_IDLE_MS; },
    get screenResize() { return screenResize; },
    get readableTermFs() { return readableTermFs; },
    get screenAvailBox() { return screenAvailBox; },
    get computeScreenResizeTarget() { return computeScreenResizeTarget; },
  };

  function updateScreenScrollbar() {
    const sbEl = (0, shared.$)("#screen-sb"), thumb = (0, shared.$)("#screen-sb-thumb");
    if (!sbEl || !thumb) return;
    if (!shared.screenWheel || (0, shared.curMode)() !== "screen") {
      sbEl.hidden = true;
      return;
    }
    const sb = shared.screenCache.scrollbar();
    if (!sb.visible) {
      sbEl.hidden = true;
      (0, shared.hideJump)();
      return;
    }
    sbEl.hidden = false;
    const trackH = sbEl.clientHeight || 1;
    const thumbH = Math.max(28, Math.min(trackH, Math.round(trackH * sb.thumbRatio)));
    const maxTop = Math.max(0, trackH - thumbH);
    thumb.style.height = thumbH + "px";
    thumb.style.top = Math.round(maxTop * sb.ratio) + "px";
    sbEl.dataset.ratio = sb.ratio.toFixed(3);
    sbEl.dataset.cached = String(sb.cached);
    sbEl.dataset.total = String(sb.total);
    if (sb.atBottom) (0, shared.hideJump)(); else (0, shared.$)("#jump").hidden = false;
  }

  function sendScreenHome() {
    if (!shared.current) return;
    if (shared.homeFollowupBusy) {
      shared.screenCache.returnToLive();
      updateScreenScrollbar();
      return;
    }
    (0, shared.cancelScreenScrollTimers)();
    shared.wheelOut.drop();
    const home = shared.wheelUp.home();
    const pane = home?.pane || shared.current;
    const text = home?.text || window.duomuWheel.HOME_SEQ;
    shared.homeFollowups = 6;
    shared.homeFollowupBusy = true;
    shared.screenCache.returnToLive();
    (0, shared.postScreenText)(pane, text)
      .then((frame) => {
        shared.homeFollowupBusy = false;
        if (pane !== shared.current || (0, shared.curMode)() !== "screen") return;
        if (frame) (0, shared.paintScreenFrame)(frame);
      })
      .catch((e) => { shared.homeFollowupBusy = false; if (e?.name !== "TimeoutError" && e?.name !== "AbortError") (0, shared.toast)(e.message); });
    updateScreenScrollbar();
  }

  function sendScreenPageUp(count = 1) {
    if (!shared.current || shared.pageUpBusy) return;
    shared.homeFollowups = 0;
    shared.pageUpBusy = true;
    const n = Math.min(6, Math.max(1, count | 0));
    const pane = shared.current;
    const genBefore = shared.screenPrependGen;
    const wg = shared.wheelGen;
    const tSent = performance.now();
    shared.wheelUp.scrolled(pane, -n * Math.max(10, (shared.size.rows || 40) - 8));
    (0, shared.postScreenText)(pane, window.duomuWheel.PAGE_UP.repeat(n))
      .then((frame) => {
        const rtt = performance.now() - tSent;
        shared.lastWheelRtt = shared.lastWheelRtt * 0.6 + rtt * 0.4;
        if (wg !== shared.wheelGen || pane !== shared.current || (0, shared.curMode)() !== "screen") return;
        if (frame) (0, shared.paintScreenFrame)(frame);
        if (shared.screenPrependGen === genBefore) {
          armTopProbe(Math.max(400, Math.round(shared.lastWheelRtt * 1.5 + 220)));
        }
      })
      .catch((e) => { if (e?.name !== "TimeoutError" && e?.name !== "AbortError") (0, shared.toast)(e.message); })
      .finally(() => { shared.pageUpBusy = false; });
  }

  function armTopProbe(delayMs = 450) {
    clearTimeout(shared.topProbeTimer);
    shared.topProbeTimer = setTimeout(() => {
      shared.topProbeTimer = null;
      if (shared.screenCache.noteNoChangeAfterUp()) {
        shared.pendingScrollPerf = null;
        updateScreenScrollbar();
      }
    }, delayMs);
  }

  function scheduleAgentSync(syncDelta) {
    clearTimeout(shared.scrollSyncTimer);
    if (!syncDelta || !shared.current) return;
    shared.scrollSyncTimer = setTimeout(() => {
      shared.scrollSyncTimer = null;
      if (!shared.current || !shared.screenWheel || (0, shared.curMode)() !== "screen") return;
      const st = shared.screenCache.state();
      if (st.atBottom) {
        if (st.agentTop < Math.max(0, st.cached - (st.bodyRows || 1))) sendScreenHome();
        return;
      }
      const delta = st.viewTop - st.agentTop;
      if (!delta) return;
      const ticks = Math.sign(delta) * Math.max(1, Math.round(Math.abs(delta) / (st.linesPerTick || 1)));
      shared.wheelUp.scrolled(shared.current, ticks);
      shared.wheelOut.scroll(shared.current, ticks, shared.size.cols, shared.size.rows);
      shared.screenCache.noteAgentSync(ticks);
    }, 85);
  }

  function paintScreenLines(lines, cols, paneRows, cursor, { stick = false, savedTop = 0, perf = null } = {}) {
    if (!shared.term) return false;
    const el = (0, shared.$)("#screen");
    const rows = shared.screenWheel ? Math.max(paneRows || 1, lines.length) : Math.max(1, lines.length);
    const dimChanged = cols !== shared.size.cols || paneRows !== shared.size.rows;
    if (dimChanged) shared.size = { cols, rows: paneRows };
    const full = !shared.prevScreenLines || cols !== shared.term.cols || rows < shared.term.rows;
    if (cols !== shared.term.cols || rows !== shared.term.rows) {
      if (full) shared.term.reset();
      shared.term.resize(cols, rows);
    }
    if (dimChanged) (0, shared.fitTerm)();
    let out = "";
    for (let r = 0; r < rows; r++) {
      const line = lines[r] ?? "";
      if (full || shared.prevScreenLines[r] !== line) out += `\x1b[${r + 1};1H\x1b[0m\x1b[2K${line}`;
    }
    // The frame saved the cursor (ESC 7) where the pane's is; an unchanged
    // row keeps what it saved last time.
    if (out) out = "\x1b[?25l\x1b[?7l" + out + (cursor ? "\x1b8\x1b[0m\x1b[?25h" : "");
    shared.prevScreenLines = lines.length === rows ? lines.slice() : Array.from({ length: rows }, (_, r) => lines[r] ?? "");
    shared.screenFresh = false;
    const finishScroll = () => {
      if (shared.screenWheel) {
        // Fullscreen agents fit inside #screen (no vertical bounce back to
        // scrollHeight when scrollHeight - clientHeight < 40).
        if (el.scrollHeight <= el.clientHeight + 2) el.scrollTop = 0;
        updateScreenScrollbar();
        return;
      }
      if (stick) {
        el.scrollTop = el.scrollHeight;
        (0, shared.hideJump)();
      } else {
        el.scrollTop = savedTop;
        if ((0, shared.screenNearBottom)()) (0, shared.hideJump)(); else (0, shared.$)("#jump").hidden = false;
      }
    };
    if (!out) { finishScroll(); return false; }
    shared.term.write(out, () => {
      finishScroll();
      if (perf) {
        const domMs = performance.now() - perf.t0;
        requestAnimationFrame(() => {
          finishScroll();
          (0, shared.recordScreenPerf)({
            kind: shared.screenKind,
            hit: perf.hit,
            domMs,
            paintMs: performance.now() - perf.t0,
            sseMs: perf.sseMs ?? 0,
            cached: shared.screenCache.state().cached,
          });
        });
      } else {
        requestAnimationFrame(finishScroll);
      }
    });
    return true;
  }

  // An agent drawing fullscreen keeps its history to itself, so once the
  // page can't scroll any further that way, the wheel or a finger's drag
  // scrolls the local frame cache immediately (< 5ms on hit) and syncs /
  // prefetches the real agent with short SGR wheel reports.
  function forwardScroll() {
    const el = (0, shared.$)("#screen");
    const lineH = () => shared.term.options.fontSize * shared.term.options.lineHeight;
    const atEdge = (dy) => {
      if (shared.screenWheel && el.scrollHeight <= el.clientHeight + 2) return true;
      return dy < 0 ? el.scrollTop <= 0 : el.scrollHeight - el.scrollTop - el.clientHeight <= 1;
    };
    const on = () => shared.screenWheel && (0, shared.curMode)() === "screen";
    let rest = 0;
    // dy < 0 is toward older output.
    const scrollPane = (dy) => {
      if (rest && Math.sign(rest) !== Math.sign(dy)) rest = 0;
      rest += dy;
      const n = Math.trunc(rest / lineH());
      if (!n) return;
      rest -= n * lineH();
      if (n < 0) shared.homeFollowups = 0;
      const t0 = performance.now();
      const res = shared.screenCache.scroll(n, t0);
      if (res.renderLines) {
        const st = shared.screenCache.state();
        paintScreenLines(res.renderLines, shared.size.cols || shared.term.cols, shared.size.rows || shared.term.rows, st.atBottom ? shared.screenCursor : false, {
          perf: { t0, hit: res.hit, sseMs: 0 },
        });
        updateScreenScrollbar();
      }
      if (res.goHome) {
        sendScreenHome();
        return;
      }
      if (res.sendTicks) {
        clearTimeout(shared.scrollSyncTimer);
        shared.scrollSyncTimer = null;
        clearTimeout(shared.topProbeTimer);
        shared.topProbeTimer = null;
        if (!res.hit) shared.pendingScrollPerf = { t0, hit: false };
        shared.wheelUp.scrolled(shared.current, res.sendTicks);
        shared.wheelOut.scroll(shared.current, res.sendTicks, shared.size.cols, shared.size.rows);
      } else if (res.syncDelta) {
        scheduleAgentSync(res.syncDelta);
      }
    };
    el.addEventListener("wheel", (e) => {
      if (!on() || !e.deltaY || Math.abs(e.deltaX) > Math.abs(e.deltaY) || !atEdge(e.deltaY)) return;
      e.preventDefault();
      scrollPane(e.deltaMode === 1 ? e.deltaY * lineH() : e.deltaMode === 2 ? e.deltaY * el.clientHeight : e.deltaY);
    }, { passive: false });
    // Real right-edge scrollbar: click track or drag thumb smoothly.
    const sbEl = (0, shared.$)("#screen-sb"), thumb = (0, shared.$)("#screen-sb-thumb");
    if (sbEl && thumb) {
      let dragging = false, grabFrac = 0.5, lastDragPageAt = 0;
      const ratioFromY = (clientY) => {
        const rect = sbEl.getBoundingClientRect();
        if (clientY <= rect.top + 6) return 0;
        if (clientY >= rect.bottom - 6) return 1;
        const th = thumb.offsetHeight || 28;
        const maxTop = Math.max(1, rect.height - th);
        const grabOff = grabFrac * th;
        return Math.max(0, Math.min(1, (clientY - rect.top - grabOff) / maxTop));
      };
      const scrubTo = (ratio) => {
        if (!on()) return;
        const t0 = performance.now();
        const res = shared.screenCache.scrollToRatio(ratio, t0);
        if (res.renderLines) {
          paintScreenLines(res.renderLines, shared.size.cols || shared.term.cols, shared.size.rows || shared.term.rows, res.goHome ? shared.screenCursor : false, {
            perf: { t0, hit: true, sseMs: 0 },
          });
          updateScreenScrollbar();
        }
        if (res.goHome) {
          sendScreenHome();
        } else if (res.pageUp) {
          clearTimeout(shared.scrollSyncTimer); shared.scrollSyncTimer = null;
          clearTimeout(shared.topProbeTimer); shared.topProbeTimer = null;
          shared.wheelOut.drop();
          if (t0 - lastDragPageAt > 60) {
            lastDragPageAt = t0;
            sendScreenPageUp(res.pageUp);
          }
        } else if (res.sendTicks) {
          clearTimeout(shared.scrollSyncTimer); shared.scrollSyncTimer = null;
          clearTimeout(shared.topProbeTimer); shared.topProbeTimer = null;
          shared.wheelUp.scrolled(shared.current, res.sendTicks);
          shared.wheelOut.scroll(shared.current, res.sendTicks, shared.size.cols, shared.size.rows);
        } else if (res.syncDelta) {
          scheduleAgentSync(res.syncDelta);
        }
      };
      sbEl.addEventListener("pointerdown", (e) => {
        if (!on() || e.button !== 0) return;
        e.preventDefault();
        const tr = thumb.getBoundingClientRect();
        grabFrac = (e.clientY >= tr.top && e.clientY <= tr.bottom && tr.height > 0)
          ? (e.clientY - tr.top) / tr.height
          : 0.5;
        dragging = true;
        sbEl.classList.add("drag");
        sbEl.setPointerCapture?.(e.pointerId);
        scrubTo(ratioFromY(e.clientY));
      });
      sbEl.addEventListener("pointermove", (e) => {
        if (!dragging) return;
        e.preventDefault();
        scrubTo(ratioFromY(e.clientY));
      });
      const endDrag = (e) => {
        if (!dragging) return;
        dragging = false;
        sbEl.classList.remove("drag");
        try { sbEl.releasePointerCapture?.(e.pointerId); } catch {}
      };
      sbEl.addEventListener("pointerup", endDrag);
      sbEl.addEventListener("pointercancel", endDrag);
      sbEl.addEventListener("wheel", (e) => {
        if (!on() || !e.deltaY) return;
        e.preventDefault();
        scrollPane(e.deltaMode === 1 ? e.deltaY * lineH() : e.deltaMode === 2 ? e.deltaY * el.clientHeight : e.deltaY);
      }, { passive: false });
    }
    // A drag goes one way: sideways stays the page's (a phone pans a wide
    // screen); up and down scroll the page first, the program after.
    let x0 = 0, y0 = 0, axis = null;
    el.addEventListener("touchstart", (e) => {
      if (e.touches.length !== 1) { axis = "x"; return; }
      ({ clientX: x0, clientY: y0 } = e.touches[0]);
      axis = null;
      rest = 0;
    }, { capture: true, passive: true });
    el.addEventListener("touchmove", (e) => {
      if (!on() || e.touches.length !== 1 || axis === "x") return;
      const { clientX: x, clientY: y } = e.touches[0];
      if (!axis) {
        if (Math.hypot(x - x0, y - y0) < 8) return;
        axis = Math.abs(y - y0) > Math.abs(x - x0) ? "y" : "x";
        if (axis === "x") return;
      }
      const dy = y0 - y;
      y0 = y;
      if (!atEdge(dy)) return;
      if (e.cancelable) e.preventDefault();
      scrollPane(dy);
    }, { capture: true, passive: false });
  }
  // The viewer's terminal colours: the skin's, or the terminal an agent
  // drew for (data-term, app.css).
  function termTheme() {
    const css = getComputedStyle((0, shared.$)("#viewer"));
    const fg = css.getPropertyValue("--term-fg").trim(), bg = css.getPropertyValue("--term-bg").trim();
    return { background: "rgba(0,0,0,0)", foreground: fg, cursor: fg, cursorAccent: bg, selectionBackground: "rgba(127,127,127,.3)" };
  }
  function setTermLook(kind) {
    const v = (0, shared.$)("#viewer"), want = kind === "codex" ? kind : "";
    if ((v.dataset.term || "") === want) return;
    if (want) v.dataset.term = want; else delete v.dataset.term;
    if (shared.term) shared.term.options.theme = termTheme();
  }
  // On narrow screens, ask herdr (via POST /api/panes/{id}/resize) to reflow
  // the pane's PTY to whatever columns fit at a readable 12–13px font size, and
  // restore the original geometry on leave, background, wide resize, or idle.
  // If a pane stays wider than fits (e.g. demo or older node), keep readable
  // text with sideways scroll and offer #term-fit (全览/放大).
  const narrowScreen = matchMedia("(max-width: 760px)");
  const SCREEN_RESIZE_DEBOUNCE_MS = 120;
  const SCREEN_RESIZE_IDLE_MS = 120_000;
  const screenResize = {
    pane: "", cols: 0, rows: 0, width: 0, height: 0,
    idleTimer: null, debounceTimer: null, idleReleased: false,
  };
  const readableTermFs = (availW) => (availW < 500 ? 12 : 13);
  function screenAvailBox() {
    const el = (0, shared.$)("#screen");
    if (!el) return null;
    const cs = getComputedStyle(el);
    const padX = parseFloat(cs.paddingLeft) + parseFloat(cs.paddingRight);
    const padY = parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom);
    return { el, padX, padY, availW: el.clientWidth - padX, availH: el.clientHeight - padY };
  }
  function screenCellSize(fs) {
    const curFs = shared.term?.options?.fontSize || 13;
    const cell = shared.term?._core?._renderService?.dimensions?.css?.cell;
    const scale = curFs > 0 ? fs / curFs : 1;
    const w = cell?.width > 0 ? cell.width * scale : fs * 0.602;
    const h = cell?.height > 0 ? cell.height * scale : fs * (shared.term?.options?.lineHeight || 1.15) * 1.24;
    return { w, h };
  }
  function computeScreenResizeTarget() {
    if (!shared.term || shared.view !== "pane" || !shared.current || (0, shared.curMode)() !== "screen") return null;
    if (document.hidden || !narrowScreen.matches || shared.store.get("term-overview", false)) return null;
    const box = screenAvailBox();
    if (!box || box.availW <= 40 || box.availH <= 40) return null;
    const targetFs = readableTermFs(box.availW);
    const cell = screenCellSize(targetFs);
    const cols = Math.max(30, Math.min(200, Math.floor((box.availW - 2) / cell.w)));
    let rows = Math.max(16, Math.min(120, Math.floor((box.availH - 2) / cell.h)));
    // Virtual keyboard shrinks viewport height without changing width: keep the
    // existing row count so fullscreen TUIs do not redraw and drop history.
    const kbOpen = document.documentElement.classList.contains("kb-open") || !!(0, shared.$)("#viewer")?.classList.contains("typing");
    const sameWidth = screenResize.pane === shared.current && screenResize.rows > 0 && Math.abs(box.availW - screenResize.width) < 12;
    if (sameWidth && (kbOpen || (box.availH < screenResize.height - 80 && rows < screenResize.rows))) {
      rows = screenResize.rows;
    }
    return { cols, rows, availW: box.availW, availH: box.availH, targetFs };
  }
});
