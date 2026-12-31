duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get noteScreenActivity() { return noteScreenActivity; },
    get scheduleScreenResize() { return scheduleScreenResize; },
    get fitTerm() { return fitTerm; },
    get openPaneStream() { return openPaneStream; },
    get openStream() { return openStream; },
    get closeStream() { return closeStream; },
    get postScreenText() { return postScreenText; },
    get paintScreenFrame() { return paintScreenFrame; },
    get cleanLog() { return cleanLog; },
  };

  function armScreenResizeIdle() {
    clearTimeout(shared.screenResize.idleTimer);
    shared.screenResize.idleTimer = null;
    if (!shared.screenResize.pane) return;
    shared.screenResize.idleTimer = setTimeout(() => {
      shared.screenResize.idleReleased = true;
      restoreScreenSize();
    }, shared.SCREEN_RESIZE_IDLE_MS);
  }
  function noteScreenActivity() {
    if (shared.screenResize.pane) {
      armScreenResizeIdle();
      return;
    }
    if (shared.screenResize.idleReleased && shared.view === "pane" && shared.current && (0, shared.curMode)() === "screen" && shared.narrowScreen.matches && !document.hidden) {
      shared.screenResize.idleReleased = false;
      scheduleScreenResize(0);
    }
  }
  function restoreScreenSize(keepalive = false, clearIdle = false) {
    clearTimeout(shared.screenResize.debounceTimer);
    shared.screenResize.debounceTimer = null;
    clearTimeout(shared.screenResize.idleTimer);
    shared.screenResize.idleTimer = null;
    if (clearIdle) shared.screenResize.idleReleased = false;
    const pane = shared.screenResize.pane;
    shared.screenResize.pane = "";
    shared.screenResize.cols = shared.screenResize.rows = shared.screenResize.width = shared.screenResize.height = 0;
    if (!pane) return;
    (0, shared.postPane)(pane, "resize", { restore: true }, { keepalive, timeoutMs: 3000 }).catch(() => {});
  }
  function applyScreenResize() {
    shared.screenResize.debounceTimer = null;
    const t = (0, shared.computeScreenResizeTarget)();
    if (!t) {
      if (shared.screenResize.pane) restoreScreenSize();
      return;
    }
    const pane = shared.current;
    if (shared.screenResize.pane === pane && shared.screenResize.cols === t.cols && shared.screenResize.rows === t.rows) {
      shared.screenResize.width = t.availW;
      shared.screenResize.height = Math.max(shared.screenResize.height, t.availH);
      return;
    }
    if (shared.screenResize.pane && shared.screenResize.pane !== pane) restoreScreenSize();
    shared.screenResize.pane = pane;
    shared.screenResize.cols = t.cols;
    shared.screenResize.rows = t.rows;
    shared.screenResize.width = t.availW;
    shared.screenResize.height = t.availH;
    shared.screenResize.idleReleased = false;
    armScreenResizeIdle();
    (0, shared.postPane)(pane, "resize", { cols: t.cols, rows: t.rows }, { timeoutMs: 4000 }).catch(() => {
      if (shared.screenResize.pane === pane) {
        clearTimeout(shared.screenResize.idleTimer);
        shared.screenResize.idleTimer = null;
        shared.screenResize.pane = "";
        shared.screenResize.cols = shared.screenResize.rows = shared.screenResize.width = shared.screenResize.height = 0;
      }
    });
  }
  function scheduleScreenResize(delay = shared.SCREEN_RESIZE_DEBOUNCE_MS, force = false) {
    clearTimeout(shared.screenResize.debounceTimer);
    shared.screenResize.debounceTimer = null;
    if (force) shared.screenResize.idleReleased = false;
    if (shared.view !== "pane" || !shared.current || (0, shared.curMode)() !== "screen" || document.hidden || !shared.narrowScreen.matches || shared.store.get("term-overview", false)) {
      if (shared.screenResize.pane) restoreScreenSize();
      return;
    }
    if (shared.screenResize.idleReleased) return;
    if (delay <= 0) { applyScreenResize(); return; }
    shared.screenResize.debounceTimer = setTimeout(applyScreenResize, delay);
  }
  function fitTerm() {
    if (!shared.term || !shared.size.cols) return;
    const box = (0, shared.screenAvailBox)();
    if (!box || box.availW <= 0) return;
    const { el, padX, padY, availW, availH } = box;
    const was = (0, shared.screenNearBottom)();
    const fitW = Math.floor((availW / shared.size.cols / 0.602) * 2) / 2;
    const overview = shared.store.get("term-overview", false);
    const minRead = shared.narrowScreen.matches ? (0, shared.readableTermFs)(availW) : 11;
    const maxFs = shared.narrowScreen.matches && !overview ? Math.min(14, Math.max(fitW, minRead)) : Math.max(4.5, Math.min(14, fitW));
    let fs = maxFs;
    // Fullscreen agents (screenWheel) own their scrollback: measure xterm's
    // real cell height (font glyph ascent+descent × lineHeight) and fit all
    // pane rows inside #screen vertically so no viewport clips the bottom row.
    const fitVert = !!(shared.screenWheel && shared.size.rows && (!shared.narrowScreen.matches || overview) && availH > 40);
    const measureColsW = () => {
      const cellW = shared.term._core?._renderService?.dimensions?.css?.cell?.width;
      if (cellW > 0) return cellW * shared.size.cols;
      const rowsEl = el.querySelector(".xterm-rows");
      return rowsEl ? rowsEl.getBoundingClientRect().width : 0;
    };
    const measureRowsH = () => {
      const cellH = shared.term._core?._renderService?.dimensions?.css?.cell?.height;
      if (cellH > 0) return cellH * shared.size.rows;
      const rowsEl = el.querySelector(".xterm-rows");
      return rowsEl ? rowsEl.getBoundingClientRect().height : 0;
    };
    if (fitVert) {
      const est = Math.floor(((availH / shared.size.rows) / (shared.term.options.lineHeight * 1.24)) * 2) / 2;
      if (est >= 7) fs = Math.min(fs, est);
    }
    const prevFs = shared.term.options.fontSize;
    if (shared.term.options.fontSize !== fs) shared.term.options.fontSize = fs;
    if (shared.narrowScreen.matches && !overview && fitW >= minRead) {
      // Keep reflowed narrow panes inside availW even when real glyph width is
      // slightly wider than 0.602em, without shrinking below readable size.
      for (let i = 0; i < 6 && fs > minRead; i++) {
        if (measureColsW() <= availW + 0.5 && el.scrollWidth <= el.clientWidth) break;
        fs = Math.max(minRead, fs - 0.5);
        shared.term.options.fontSize = fs;
      }
    }
    if (fitVert) {
      // Closed-loop exact fit: step up if we were conservative, then step down
      // until the real measured terminal height fits inside availH with 0 clip.
      for (let i = 0; i < 4 && fs + 0.5 <= maxFs; i++) {
        const tryFs = fs + 0.5;
        shared.term.options.fontSize = tryFs;
        if (measureRowsH() <= availH && el.scrollHeight <= el.clientHeight) fs = tryFs;
        else { shared.term.options.fontSize = fs; break; }
      }
      for (let i = 0; i < 10 && fs > 7; i++) {
        if (measureRowsH() <= availH && el.scrollHeight <= el.clientHeight) break;
        fs = Math.max(7, fs - 0.5);
        shared.term.options.fontSize = fs;
      }
    }
    if (shared.term.options.fontSize !== prevFs || fitVert) {
      if (was && !shared.screenWheel) requestAnimationFrame(() => { el.scrollTop = el.scrollHeight; (0, shared.hideJump)(); });
      else if (shared.screenWheel) requestAnimationFrame(() => { if (el.scrollHeight <= el.clientHeight + 2) el.scrollTop = 0; (0, shared.updateScreenScrollbar)(); });
    }
    (0, shared.$)("#term-fit").textContent = overview ? (globalThis.DuomuI18n?.t("pane.termZoom") ?? "放大") : (globalThis.DuomuI18n?.t("pane.termFit") ?? "全览");
    (0, shared.$)("#term-fit").hidden = !shared.narrowScreen.matches || fitW >= 11;
  }
  addEventListener("resize", () => { if ((0, shared.curMode)() === "screen") { fitTerm(); scheduleScreenResize(); } });
  addEventListener("pagehide", () => restoreScreenSize(true));
  (0, shared.$)("#term-fit").addEventListener("click", () => {
    shared.store.set("term-overview", !shared.store.get("term-overview", false));
    fitTerm();
    scheduleScreenResize(0);
  });
  (0, shared.$)("#term-kbd").addEventListener("click", () => shared.term?.focus());

  const PANE_RETRY_START_MS = 1000, PANE_RETRY_MAX_MS = 5000;
  function setPaneRetry(retrying) {
    const status = (0, shared.$)("#pane-reconnect"), label = retrying ? (globalThis.DuomuI18n?.t("pane.reconnecting") ?? "重连中") : "";
    if (status.textContent !== label) status.textContent = label;
  }
  function openPaneStream(source, bind) {
    shared.stream?.close();
    setPaneRetry(false);
    let timer = null, retries = 0;
    const pane = shared.stream = { es: null, close, retryNow };
    function close() {
      clearTimeout(timer);
      timer = null;
      const es = pane.es;
      pane.es = null;
      es?.close();
    }
    function retryNow() {
      if (timer !== null) start();
    }
    function start() {
      if (shared.stream !== pane) return;
      close();
      const { es, fallback } = source();
      pane.es = es;
      const listen = (type, receive) => es.addEventListener(type, (e) => {
        if (shared.stream === pane && pane.es === es) receive(e);
      });
      const ready = () => {
        if (retries) setPaneRetry(false);
        retries = 0;
        pane.answered = true;
      };
      const reopen = () => { if (pane.es === es) start(); };
      listen("error", () => {
        close(); // own the retry even when EventSource would retry on its own
        if (fallback) { fallback(); start(); return; }
        setPaneRetry(true);
        const ceiling = Math.min(PANE_RETRY_START_MS * 2 ** retries++, PANE_RETRY_MAX_MS);
        timer = setTimeout(start, ceiling * (0.5 + Math.random() * 0.5));
      });
      bind({ listen, ready, reopen, retrying: retries > 0, direct: !!fallback });
    }
    start();
    return pane;
  }
  addEventListener("online", () => shared.stream?.retryNow());
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      if (typeof restoreScreenSize === "function") restoreScreenSize(true);
    } else {
      shared.stream?.retryNow();
      if (typeof scheduleScreenResize === "function" && shared.view === "pane" && shared.current && (0, shared.curMode)() === "screen") {
        scheduleScreenResize(0, true);
      }
    }
  });

  let streamOpenSeq = 0, termRetryButton = null;
  function openStream(restore = null) {
    const seq = ++streamOpenSeq, id = shared.current;
    (0, shared.applyMode)();
    const m = (0, shared.curMode)();
    if (m === "chat") return (0, shared.openChat)(id, restore);
    let pendingRestore = restore && !restore.atBottom ? restore : null;
    let bufferedFrame;
    const mountScreen = () => {
      (0, shared.ensureTerm)();
      if (typeof scheduleScreenResize === "function") scheduleScreenResize(0, true);
      if (bufferedFrame) {
        paintScreenFrame(bufferedFrame, pendingRestore);
        bufferedFrame = null;
        pendingRestore = null;
      }
    };
    if (m === "screen") {
      if (window.Terminal) mountScreen();
      else (0, shared.loadTermScript)().then(() => {
        if (streamOpenSeq === seq) mountScreen();
      }).catch((err) => {
        if (streamOpenSeq !== seq) return;
        closeStream();
        const retrySeq = streamOpenSeq;
        (0, shared.toast)(err.message, "attn");
        const retry = document.createElement("button");
        retry.type = "button";
        retry.className = "btn small";
        retry.textContent = globalThis.DuomuI18n?.t("pane.reloadTerm") ?? "重新加载终端";
        retry.onclick = () => {
          retry.remove();
          termRetryButton = null;
          if (streamOpenSeq === retrySeq) openStream(restore);
        };
        (0, shared.$)("#screen").append(retry);
        termRetryButton = retry;
      });
    }
    const part = m === "screen" ? "stream?mode=screen&diff=1" : "stream?mode=" + m;
    openPaneStream(() => {
      const d = (0, shared.directOf)(id);
      return d ? { es: new EventSource((0, shared.directURL)(d, id, part)), fallback: () => (0, shared.dropDirect)(id) }
        : { es: (0, shared.openES)((0, shared.paneURL)(id, "stream") + "?mode=" + m + (m === "screen" ? "&diff=1" : "")) };
    }, ({ listen, ready, reopen, direct }) => {
      if (m === "screen") shared.lastScreenRevision = 0;
      // Prefer the node when this browser can reach it directly.
      if (!direct) (0, shared.probeDirect)(id).then((got) => { if (got) reopen(); });
      listen("frame", (e) => {
        const f = JSON.parse(e.data);
        if (m === "screen" && "kind" in f) (0, shared.notePaneTarget)(id, "screen", { kind: f.bare ? "" : f.kind || "", gen: f.gen }, shared.stream);
        if (m === "screen") {
          const frame = drawScreen(f, pendingRestore);
          if (!shared.term) bufferedFrame = frame;
        } else drawLog(f.text, pendingRestore);
        if (!bufferedFrame) pendingRestore = null;
        ready();
      });
      listen("hist", (e) => {
        if (m !== "screen" || typeof shared.screenCache === "undefined") return;
        const h = JSON.parse(e.data).hist || 0;
        if (shared.screenCache.setHistHint(h)) (0, shared.updateScreenScrollbar)();
      });
      listen("gone", () => { (0, shared.$)("#gone").hidden = false; if (!shared.stream.answered) (0, shared.openRecordOf)(id); shared.wheelUp.forget(); closeStream(); });
    });
  }
  function closeStream() {
    streamOpenSeq++;
    termRetryButton?.remove();
    termRetryButton = null;
    if (typeof restoreScreenSize === "function") restoreScreenSize(false, true);
    shared.stream?.close(); shared.stream = null; setPaneRetry(false); shared.term?.blur();
    (0, shared.resetEarlier)((0, shared.$)("#thread"), null);
    window.duomuPaneStartup?.reset((0, shared.$)("#thread"));
    if (typeof shared.cancelScreenScrollTimers === "function") (0, shared.cancelScreenScrollTimers)();
    shared.wheelOut.drop();
    // Leaving the screen: an agent scrolled up from here goes back to the
    // bottom, after whatever is still on its way to it.
    const home = shared.wheelUp.home();
    if (home) {
      const expect = (0, shared.paneExpect)(home.pane, true);
      shared.sendChain = shared.sendChain.then(() => (0, shared.postPane)(home.pane, "text", { text: home.text, expect })).catch((e) => (0, shared.toast)(e.message));
    }
  }

  async function postScreenText(pane, text, wait = true) {
    const es = shared.stream?.es, base = shared.sseScreenLines, seq = shared.lastSseSeq;
    const expect = (0, shared.paneExpect)(pane, true);
    const body = wait ? { text, wait, diff: true, base_seq: seq, expect } : { text, expect };
    const { frame } = await (0, shared.postPane)(pane, "text", body, { timeoutMs: 4000 });
    if (frame && es === shared.stream?.es && base === shared.sseScreenLines && (frame.base_seq ?? seq) === seq) {
      return { ...frame, lines: window.duomuScreenCache.applyFramePatch(base, frame) };
    }
  }

  function drawScreen(f, restore = null) {
    shared.sseScreenLines = window.duomuScreenCache.applyFramePatch(shared.sseScreenLines, f);
    shared.lastSseSeq = f.seq || 0;
    const frame = { ...f, lines: shared.sseScreenLines };
    paintScreenFrame(frame, restore);
    return frame;
  }

  function paintScreenFrame(f, restore = null) {
    if (!shared.term || (f.revision && f.revision < shared.lastScreenRevision)) return;
    shared.lastScreenRevision = f.revision || shared.lastScreenRevision;
    const sseNow = performance.now();
    (0, shared.setScreenWheel)(!!f.wheel);
    shared.screenKind = f.kind || "";
    shared.screenCursor = !!f.cursor;
    const el = (0, shared.$)("#screen");
    const stick = restore ? !!restore.atBottom : (shared.screenFresh || (0, shared.screenNearBottom)());
    (0, shared.setTermLook)(f.kind);
    const decoded = f.lines;
    if (!shared.screenFresh && shared.term.hasSelection()) {
      shared.pendingScreen = f;
      return;
    }
    // Holding a frame back while you read up the page only helps where the
    // page has history; a fullscreen program's frame is all there is.
    if (!stick && shared.prevScreenLines && !shared.screenWheel) {
      const check = Math.min(6, shared.prevScreenLines.length);
      const sameHead = decoded.length >= shared.prevScreenLines.length &&
        shared.prevScreenLines.slice(0, check).every((l, i) => decoded[i] === l);
      if (!sameHead) {
        shared.pendingScreen = f;
        (0, shared.$)("#jump").hidden = false;
        return;
      }
    }
    shared.pendingScreen = null;
    const savedTop = restore && !restore.atBottom ? restore.scrollTop : el.scrollTop;
    const cols = f.cols || shared.size.cols || 120;
    const paneRows = f.rows || shared.size.rows || 40;
    let lines = decoded;
    let cursor = !!f.cursor;
    let perf = null;
    if (shared.screenWheel) {
      const ing = shared.screenCache.ingest(decoded, {
        pane: shared.current, kind: shared.screenKind, cols, rows: paneRows, hist: f.hist || 0, now: sseNow,
      });
      if (ing.prepended > 0) {
        shared.screenPrependGen++;
        clearTimeout(shared.topProbeTimer);
        shared.topProbeTimer = null;
      }
      lines = ing.renderLines;
      cursor = ing.atBottom ? !!f.cursor : false;
      if (shared.pendingScrollPerf && ing.changed) {
        perf = { t0: shared.pendingScrollPerf.t0, hit: false, sseMs: sseNow - shared.pendingScrollPerf.t0 };
      }
      // If returning to bottom (e.g. agy from top of a very long history) and
      // the agent still shows a scroll-down indicator ("↓ 27 lines"), send
      // bounded follow-up PageDown bursts until the real bottom is reached.
      if (shared.homeFollowups > 0) {
        if (!ing.scrolledIndicator) {
          shared.homeFollowups = 0;
        } else if (!shared.homeFollowupBusy && shared.current) {
          shared.homeFollowups--;
          shared.homeFollowupBusy = true;
          const pane = shared.current;
          const pages = Math.min(12, Math.max(2, Math.ceil((ing.belowLines || 80) / Math.max(10, paneRows - 8))));
          postScreenText(pane, window.duomuWheel.PAGE_DOWN.repeat(pages))
            .then((frame) => {
              shared.homeFollowupBusy = false;
              if (pane !== shared.current || (0, shared.curMode)() !== "screen") return;
              if (frame) paintScreenFrame(frame);
            })
            .catch(() => { shared.homeFollowupBusy = false; });
        }
      }
    } else if (lines.length > 0) {
      lines = lines.slice();
      lines[0] = window.duomuScreenCache.polishClaudeRow0(lines[0], shared.screenKind);
    }
    const painted = (0, shared.paintScreenLines)(lines, cols, paneRows, cursor, { stick, savedTop, perf });
    if (painted && perf && shared.pendingScrollPerf && shared.pendingScrollPerf.t0 === perf.t0) {
      shared.pendingScrollPerf = null;
    }
  }
  function cleanLog(text) {
    return text.split("\n").map((l) => l.replace(/\s+$/, ""))
      .map((l) => (/^\s*[─━═\-]{16,}\s*$/.test(l) ? "────────────────" : l))
      .join("\n").replace(/\n{3,}/g, "\n\n").trim() + "\n";
  }
  function drawLog(text, restore = null) {
    const el = (0, shared.$)("#log");
    const atBottom = restore ? !!restore.atBottom : (el.scrollHeight - el.scrollTop - el.clientHeight < 40);
    el.textContent = cleanLog(text);
    if (restore && !restore.atBottom) {
      (0, shared.restoreSimpleScroll)(el, restore);
      if (el.scrollHeight - el.scrollTop - el.clientHeight < 40) (0, shared.hideJump)(); else (0, shared.$)("#jump").hidden = false;
      return;
    }
    if (atBottom) { el.scrollTop = el.scrollHeight; (0, shared.hideJump)(); } else (0, shared.$)("#jump").hidden = false;
  }
  (0, shared.$)("#screen").addEventListener("scroll", () => {
    if ((0, shared.curMode)() !== "screen") return;
    if (shared.screenWheel) { (0, shared.updateScreenScrollbar)(); return; }
    if ((0, shared.screenNearBottom)()) {
      (0, shared.hideJump)();
      if (shared.pendingScreen) { const p = shared.pendingScreen; shared.pendingScreen = null; paintScreenFrame(p); }
    } else {
      (0, shared.$)("#jump").hidden = false;
    }
  }, { passive: true });
  (0, shared.$)("#log").addEventListener("scroll", () => {
    if ((0, shared.curMode)() !== "log") return;
    const el = (0, shared.$)("#log");
    if (el.scrollHeight - el.scrollTop - el.clientHeight < 40) (0, shared.hideJump)(); else (0, shared.$)("#jump").hidden = false;
  }, { passive: true });
  (0, shared.$)("#jump").addEventListener("click", () => {
    if ((0, shared.curMode)() === "screen") {
      if (shared.screenWheel) {
        const res = shared.screenCache.scrollToRatio(1, performance.now());
        if (res.renderLines) (0, shared.paintScreenLines)(res.renderLines, shared.size.cols || shared.term.cols, shared.size.rows || shared.term.rows, shared.screenCursor);
        (0, shared.sendScreenHome)();
        return;
      }
      const el = (0, shared.$)("#screen");
      el.scrollTop = el.scrollHeight;
      (0, shared.hideJump)();
      if (shared.pendingScreen) { const p = shared.pendingScreen; shared.pendingScreen = null; paintScreenFrame(p); }
    } else {
      const el = (0, shared.$)("#log");
      el.scrollTop = el.scrollHeight;
      (0, shared.hideJump)();
    }
  });

});
