duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get showFilePane() { return showFilePane; },
    get startReaderFile() { return startReaderFile; },
    get carryFilePane() { return carryFilePane; },
    get closeFilePane() { return closeFilePane; },
    get dismissFile() { return dismissFile; },
    get openReaderLink() { return openReaderLink; },
    get setDirectoryLocation() { return setDirectoryLocation; },
    get openDirectoryCrumb() { return openDirectoryCrumb; },
    get syncFile() { return syncFile; },
    get syncFileSwipeState() { return syncFileSwipeState; },
    get drawBehindFile() { return drawBehindFile; },
    get discardCoveredDraw() { return discardCoveredDraw; },
    get showFileImage() { return showFileImage; },
    get resolveCiteMachine() { return resolveCiteMachine; },
  };

  const codeCopyTimers = new WeakMap();
  // Installed apps own a single window with no tab strip: the wide reader's
  // target="_blank" link would stack another full-screen window per click, and
  // windows closed back to the main route linger as hidden resident SPAs. Open
  // the hash route inside this window instead; ordinary browser tabs keep the
  // new-tab behavior so two views can sit side by side.
  const standaloneAppWindow = () => globalThis.navigator?.standalone === true ||
    (typeof matchMedia === "function" && !!matchMedia("(display-mode: standalone)")?.matches);
  // A quote header's display name proves no identity: a renamed computer's old
  // name can be taken over by another one. Only the stable machine id written
  // by new quotes is trusted; name-only legacy quotes stay unresolved and
  // never trigger a read on a same-named machine.
  function resolveCiteMachine(machineID) {
    if (machineID === undefined) return null;
    const m = (shared.state.machines || []).find((x) => (x.id || "") === machineID);
    if (!m) return null;
    return { machine: m.id || "", offline: !(m.local || m.online) };
  }
  document.addEventListener("click", (e) => {
    const wide = e.target.closest("#fv-wide");
    if (wide && e.button === 0 && !e.defaultPrevented &&
        !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey && standaloneAppWindow()) {
      const href = wide.getAttribute("href");
      // Only same-origin hash routes navigate in place. Absolute links such as
      // a delivery PR's GitHub URL keep their target="_blank" behavior.
      if (href?.startsWith("#")) {
        e.preventDefault();
        (0, shared.followHash)(href);
        return;
      }
    }
    const copy = e.target.closest(".md-code-copy");
    if (copy) {
      const code = copy.closest(".md-code").querySelector("pre > code");
      (0, shared.copyText)(code.textContent, copy.closest("dialog") || document.body).then((ok) => {
        const label = copy.querySelector("span");
        clearTimeout(codeCopyTimers.get(copy));
        copy.toggleAttribute("data-copied", ok);
        label.textContent = ok ? (globalThis.DuomuI18n?.t("common.copied") ?? "已复制") : (globalThis.DuomuI18n?.t("common.copy") ?? "复制");
        if (ok) codeCopyTimers.set(copy, setTimeout(() => {
          copy.removeAttribute("data-copied");
          label.textContent = globalThis.DuomuI18n?.t("common.copy") ?? "复制";
        }, 1500));
        (0, shared.toast)(ok ? (globalThis.DuomuI18n?.t("reader.copiedCode") ?? "已复制代码") : (globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败"), ok ? "" : "attn");
      });
      return;
    }
    const tableCopy = e.target.closest(".md-table-copy");
    if (tableCopy) {
      const region = tableCopy.closest(".rich-table");
      const markdown = tableCopy.dataset.tableFormat === "MD";
      const text = markdown ? region.dataset.tableSource : [...region.querySelector("table").rows].map((row) =>
        [...row.cells].map((cell) => {
          const text = cell.innerText.trim();
          return /[\t\r\n"]/.test(text) ? '"' + text.replaceAll('"', '""') + '"' : text;
        }).join("\t")).join("\n");
      (0, shared.copyText)(text, tableCopy.closest("dialog") || document.body).then((ok) => (0, shared.toast)(ok ? (globalThis.DuomuI18n?.t("reader.copiedTable") ?? "已复制表格") : (globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败"), ok ? "" : "attn"));
      return;
    }
    const markdown = e.target.closest(".fv-md, .rv-md");
    if (markdown && (e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) &&
        e.target.closest('a[href^="http" i]')) return;
    const gallery = markdown && (0, shared.markdownGallery)(e.target, markdown);
    if (gallery) {
      e.preventDefault();
      (0, shared.openLightbox)(gallery.items, gallery.index);
      return;
    }
    const t = e.target.closest(".thumb[data-img]");
    if (t) {
      e.preventDefault();
      if (t.closest("#fv-body")) {
        openReaderLink(t.dataset.img, t.dataset.imgMachine);
        return;
      }
      const { items, index } = (0, shared.collectGallery)(t, (0, shared.thumbItem)(t));
      (0, shared.openLightbox)(items, index);
      return;
    }
    const mb = e.target.closest(".md-img-btn[data-img-url]");
    if (mb) {
      e.preventDefault();
      if (mb.closest("#fv-body")) {
        openReaderLink(mb.dataset.imgUrl, undefined, { imageURL: mb.dataset.imgUrl, alt: mb.dataset.imgAlt });
        return;
      }
      const { items, index } = (0, shared.collectGallery)(mb, { url: mb.dataset.imgUrl, alt: mb.dataset.imgAlt || "" });
      (0, shared.openLightbox)(items, index);
      return;
    }
    const citeLink = e.target.closest("a[data-cite-path]");
    if (citeLink) {
      e.preventDefault();
      const d = citeLink.dataset;
      const cite = {
        node: d.citeNode, machine: d.citeMachine, path: d.citePath, version: d.citeVersion,
        a: Number(d.citeA) || 0, b: Number(d.citeB) || 0,
        excerpt: d.citeExcerpt || "",
        note: citeLink.closest(".re")?.querySelector(".q-r")?.textContent || "",
      };
      const resolved = resolveCiteMachine(d.citeMachine);
      if (!resolved) {
        (0, shared.openFile)(d.citePath, false, { cite, source: citeLink, unresolved: true });
        return;
      }
      (0, shared.openFile)(d.citePath, false, { machine: resolved.machine, offline: resolved.offline, cite, source: citeLink });
      return;
    }
    const a = e.target.closest("a.fpath");
    if (a) {
      e.preventDefault();
      const line = Number(a.dataset.fileLine) || 0;
      const origin = a.closest("#run-thread") && shared.runOpen ? "run:" + shared.runOpen.root : undefined;
      if (a.dataset.chatFile) {
        const { fileCwd, fileOrigin = "" } = a.closest(".msg").dataset;
        const path = (0, shared.relativeFilePath)(fileCwd === "/" ? "/" : fileCwd + "/", a.dataset.chatFile);
        (0, shared.openFile)(path, false, { machine: fileOrigin, origin, line, source: a, directory: a.dataset.chatFile.endsWith("/") });
        return;
      }
      if (a.dataset.relativeFile) {
        const wide = !!a.closest("#rv-body"), source = wide ? shared.rvCur : shared.fvCur;
        if (!source) return;
        const path = (0, shared.relativeFilePath)(source.path, a.dataset.relativeFile);
        if (wide) {
          (0, shared.captureViewScroll)();
          (0, shared.followHash)((0, shared.wideFileHash)(path, source.machine, shared.wideFeedback.from ? shared.wideFeedback : null, true));
        } else openReaderLink(path, source.machine, { directory: a.dataset.relativeFile.endsWith("/") });
        return;
      }
      const { path, machine, fallback } = (0, shared.fileLinkTarget)(a);
      if (a.closest("#fv-body")) {
        openReaderLink(path, machine ?? shared.fvCur?.machine, {}, fallback);
        return;
      }
      if (shared.IMG_EXT.test(path)) {
        const { items, index } = (0, shared.collectGallery)(a, { path, machine, fallback });
        (0, shared.openLightbox)(items, index);
        return;
      }
      if (shared.view === "file") {
        (0, shared.followHash)((0, shared.wideFileHash)(path, machine ?? shared.rvCur?.machine, shared.wideFeedback.from ? shared.wideFeedback : null, machine !== undefined, fallback));
        return;
      }
      (0, shared.openFile)(path, false, { machine, fallback, origin, line, source: a.closest(".msg") ? a : undefined });
      return;
    }
    const wideImg = e.target.closest(".rv-img img[data-wide-img]");
    if (wideImg) {
      e.preventDefault();
      (0, shared.openLightbox)([{ path: wideImg.dataset.wideImg, machine: shared.rvCur.machine, alt: wideImg.getAttribute("alt") || "" }], 0);
      return;
    }
    const inboxPreview = e.target.closest("[data-inbox-preview]");
    if (inboxPreview) {
      e.preventDefault();
      const forwardDialog = inboxPreview.closest("dialog.im-forward-dialog[open]");
      if (forwardDialog) forwardDialog.close();
      const d = inboxPreview.dataset;
      (0, shared.openInboxFile)({
        url: d.previewUrl || "",
        name: d.previewName || "",
        kind: d.previewKind || "file",
        size: Number(d.previewSize) || 0,
        mime: d.previewMime || "",
        duration: Number(d.previewDuration) || 0,
        poster: d.previewPoster || "",
        transcript: d.previewTranscript || "",
        source: forwardDialog ? undefined : inboxPreview,
      });
      return;
    }
    const rawImg = e.target.closest(".msg img, .im-forward-dialog .im-image, .mem-body img, .fv-md img, .rv-md img");
    if (rawImg && !rawImg.closest(`${shared.RAW_IMG_IGNORE}, .im-video-poster`)) {
      const u = rawImg.currentSrc || rawImg.getAttribute("src") || "";
      if (u) {
        e.preventDefault();
        if (rawImg.closest("#fv-body")) {
          openReaderLink(u, undefined, { imageURL: u, alt: rawImg.alt });
          return;
        }
        const { items, index } = (0, shared.collectGallery)(rawImg, { url: u, alt: rawImg.getAttribute("alt") || "" });
        (0, shared.openLightbox)(items, index);
      }
    }
  });
  function posterFailureStatus(img, posterURL) {
    try {
      if (typeof performance?.getEntriesByName !== "function") return 0;
      const abs = img.currentSrc || new URL(posterURL, location.href).href;
      const entries = performance.getEntriesByName(abs, "resource");
      const last = entries[entries.length - 1];
      if (!last || typeof last.responseStatus !== "number") return 0;
      if (typeof last.responseEnd === "number" && performance.now() - last.responseEnd > 5000) return 0;
      return last.responseStatus;
    } catch {
      return 0;
    }
  }
  document.addEventListener("error", (e) => {
    if (!e.target.matches?.(".im-video-poster")) return;
    const img = e.target;
    const btn = img.closest(".im-video-btn");
    const posterURL = img.getAttribute("src") || btn?.dataset?.previewPoster || "";
    if (posterURL) {
      const status = posterFailureStatus(img, posterURL);
      window.duomuInboxMessage?.markPosterFailed?.(posterURL, { status });
    }
    img.hidden = true;
    img.removeAttribute("src");
    btn?.classList.add("no-poster");
    img.closest(".im-video-stage")?.classList.add("no-poster");
    if (btn?.dataset?.previewPoster) delete btn.dataset.previewPoster;
    console.warn("inbox video poster failed to load", { kind: btn?.dataset?.previewKind || "video" });
  }, true);
  // Wide screens: a panel to the right of the conversation, which stays
  // usable; its width is dragged and remembered. Narrow ones: full screen.
  const pane = (0, shared.$)("#file-view");
  const app = (0, shared.$)("#app");
  const coveredDraws = new Map();
  const fileCoversApp = () => (0, shared.narrow)() && app.classList.contains("has-file");
  // Keep receiving live state while the mobile drawer covers the app. Repaint
  // each covered view once, from the latest state, when it is visible again.
  function drawBehindFile(draw, opts) {
    if (fileCoversApp()) {
      const pending = coveredDraws.get(draw);
      // A state or read-cursor update must preserve an earlier request to follow the tail.
      if (!pending?.scrollBottom || opts?.scrollBottom) coveredDraws.set(draw, opts ?? pending);
      return;
    }
    discardCoveredDraw(draw);
    draw(opts);
  }
  function discardCoveredDraw(draw) {
    coveredDraws.delete(draw);
  }
  function flushCoveredDraws() {
    if (app.hidden) coveredDraws.clear();
    if (fileCoversApp()) return;
    for (const [draw, opts] of coveredDraws) drawBehindFile(draw, opts);
  }
  shared.narrowMQ?.addEventListener("change", flushCoveredDraws);
  let paneTimer, fileEntry, fileIdx = -1, fileShut = -1, fileSource, pendingFile, pendingCarriedClose; // as runIdx and runShut
  const atFileStep = () => history.state?.file && shared.navCur === fileIdx;
  // Open, it is a step in history of its own, as a run is (layerStep).
  function showFilePane(path, fromHistory = false, { machine, fallback, origin, relative, inPane, deliveryTask, deliveryDiff, inboxFile = null, imageURL, alt, line, directory, directoryRoot, cite = null, offline = false, unresolved = false, newStep = false, lark = false } = {}) {
    clearTimeout(paneTimer);
    if (typeof shared.closeGlobalSearch === "function") (0, shared.closeGlobalSearch)();
    if (!lark && typeof shared.releaseLarkPane === "function") (0, shared.releaseLarkPane)(false);
    (0, shared.clearDirectoryView)();
    if (!fromHistory && (deliveryTask || lark)) fileSource = null;
    const previous = (0, shared.$)("#app").classList.contains("has-file") && atFileStep() && history.state.file;
    const replace = !relative && !newStep && previous;
    const start = fromHistory ? history.state.file.start ?? shared.navCur
      : previous?.start ?? (replace ? shared.navCur : shared.navCur + 1);
    const carried = (fromHistory ? history.state.file : previous)?.carried;
    fileEntry = { path, machine, fallback, origin, relative, inPane, deliveryTask, deliveryDiff, inboxFile, imageURL, alt, line, directory, directoryRoot, cite, offline, unresolved, lark, start, carried };
    // Restore the file width without counting a run that this step closes.
    const yieldRun = !(0, shared.narrow)() && ((fromHistory && !history.state?.run && !history.state?.reader) || !(0, shared.roomFor)("file"));
    if (yieldRun) (0, shared.closeRun)();
    if (!fromHistory) {
      if (replace) history.replaceState({ ...history.state, file: fileEntry, ...(yieldRun && { run: undefined, runStart: undefined, reader: undefined, readerStart: undefined }) }, "");
      else (0, shared.layerStep)({ file: fileEntry });
      fileIdx = shared.navCur; fileShut = -1;
    }
    shared.fileHistory.set(shared.navCur, start);
    syncDirectoryControls();
    // Until it has been dragged: a little under half the window.
    (0, shared.setBesideW)("file", shared.store.get("fileW", 0) || innerWidth * 0.45);
    if (pane.hidden) { pane.hidden = false; pane.offsetWidth; }
    (0, shared.$)("#app").classList.add("has-file");
  }
  function startReaderFile(path, options, fromHistory) {
    const { source } = options;
    if (!fromHistory && !options.relative) {
      if (source && atFileStep() && (0, shared.$)("#app").classList.contains("has-file") && shared.navCur > fileEntry.start) {
        pendingFile = { path, options, source };
        stepFileHistory(fileEntry.start - shared.navCur - 1);
        return false;
      }
      fileSource = source;
      if (source) (0, shared.clearDirectoryView)(true);
    }
    return true;
  }
  function syncDirectoryControls() {
    pane.classList.toggle("has-directory-history", Boolean(fileEntry.directory || fileEntry.directoryRoot));
    pane.classList.toggle("has-file-back", shared.navCur > fileEntry.start);
  }
  // A feedback destination and its open reader share one history entry.
  function carryFilePane(idx) {
    fileEntry = { ...fileEntry, start: idx, carried: true };
    fileIdx = idx;
    fileShut = -1;
    shared.fileHistory.set(idx, idx);
    return fileEntry;
  }
  function setDirectoryLocation(path, machine, root) {
    const directoryRoot = root && (0, shared.directoryContains)(root, path) ? root : path;
    fileEntry = { ...fileEntry, machine, fallback: false, directory: true, directoryRoot };
    if (atFileStep()) history.replaceState({ ...history.state, file: fileEntry }, "");
    syncDirectoryControls();
    (0, shared.syncFileBar)("fv", {});
    (0, shared.$)("#fv-name").textContent = path.split("/").at(-1) || "/";
    (0, shared.renderDirectoryPath)(path, machine, fileEntry.directoryRoot);
  }
  function openDirectoryCrumb(path, machine) {
    const index = atFileStep() ? (0, shared.directoryHistoryIndex)(path, machine, fileEntry.start) : -1;
    if (index >= 0) {
      (0, shared.saveDirectoryView)();
      stepFileHistory(index - shared.navCur);
    } else openReaderLink(path, machine, { directory: true });
  }
  function closeFilePane({ routeChange = false } = {}) {
    app.classList.remove("has-file");
    if (typeof shared.releaseLarkPane === "function") (0, shared.releaseLarkPane)(true);
    shared.fileSeq++;
    if (typeof shared.abortFileLoad === "function") (0, shared.abortFileLoad)();
    (0, shared.clearDirectoryView)();
    fileSource?.focus({ preventScroll: true });
    fileSource = null;
    shared.fileImageZoom = null;
    shared.quoteSelection.clear();
    (0, shared.closeFeedbackMenu)();
    if (typeof shared.stopFileMedia === "function") (0, shared.stopFileMedia)();
    (0, shared.$)("#fv-body > :is(.fv-html-sandbox, .fv-img, .fv-media, .fv-pdf-wrap)")?.remove();
    // Route setup draws the destination and owns its scroll position.
    if (routeChange) coveredDraws.clear();
    else flushCoveredDraws();
    clearTimeout(paneTimer);
    paneTimer = setTimeout(() => {
      pane.hidden = true;
      if (shared.fileUrl) URL.revokeObjectURL(shared.fileUrl), shared.fileUrl = "";
    }, 360);
  }
  function stepFileHistory(steps, onFailure) {
    // history.go also counts a report iframe's own navigation. Traverse
    // by the app's entry when the browser exposes the Navigation API.
    const nav = window.navigation, current = nav?.currentEntry;
    const target = current && nav.entries()[current.index + steps];
    if (target) {
      nav.traverseTo(target.key).finished.catch((err) => {
        onFailure?.();
        if (err.name !== "AbortError") console.warn("切换文件：", err);
      });
    } else history.go(steps);
  }
  function closeFileStep() {
    closeFilePane();
    // This is also the destination route, which stays in history after closing.
    history.replaceState({ ...history.state, file: null }, "");
  }
  // The back button and system gesture step through linked files. Close and
  // Escape dismiss the whole viewer in one action.
  function dismissFile(back = false) {
    if (atFileStep()) {
      if (history.state?.leaderChat) { closeFileStep(); return; }
      const { start } = fileEntry;
      const atStart = start === shared.navCur;
      const prev = atStart ? history.state.duomuPrev : shared.navTrail.get(start - 1);
      if (fileEntry.carried || (prev && prev !== shared.navHash)) {
        if (atStart) { closeFileStep(); return; }
        if (!back) {
          const pending = pendingCarriedClose = { start, from: shared.navCur };
          stepFileHistory(start - shared.navCur, () => {
            if (pendingCarriedClose === pending) pendingCarriedClose = null;
          });
          return;
        }
      }
      stepFileHistory(back ? -1 : start - shared.navCur - 1);
      return;
    }
    closeFilePane();
    fileShut = fileEntry.start;
    if (history.state?.file) history.replaceState({ ...history.state, file: undefined }, "");
  }
  // After going back or forward: closed when back before the step that
  // opened it; opened again going forward onto that step.
  function syncFile() {
    let f = history.state?.file;
    if (typeof f === "string") f = { path: f };
    const close = pendingCarriedClose;
    if (close && close.from !== shared.navCur) {
      pendingCarriedClose = null;
      if (close.start === shared.navCur && f?.start === close.start) {
        closeFileStep();
        return;
      }
    }
    // Returning from a delivery artifact should skip entries from the viewer
    // it replaced, including any links opened inside that viewer.
    const replaced = f && fileEntry?.inPane && !f.inPane && f.start === fileEntry.start && shared.navCur < fileIdx;
    const open = (0, shared.$)("#app").classList.contains("has-file");
    // Closed Feishu tabs are not read again on Forward.
    const shut = f && ((f.start ?? shared.navCur) === fileShut || (f.lark && !(open && fileEntry?.lark)));
    if (replaced || shut) {
      history.replaceState({ ...history.state, file: undefined, ...(shut && { closedPane: true }) }, "");
      f = null;
    }
    if (!f) {
      if (open && (history.state?.file === null || shared.navCur < fileIdx)) closeFilePane();
      if (pendingFile) {
        const { path, options, source } = pendingFile;
        pendingFile = null;
        (0, shared.openFile)(path, false, { ...options, source });
      }
      return;
    }
    const stepped = shared.navCur !== fileIdx && (f.scrollTop != null || shared.fileHistory.has(shared.navCur));
    const citeChanged = fileEntry && (Boolean(f.cite) !== Boolean(fileEntry.cite) ||
      (f.cite && (f.cite.version !== fileEntry.cite?.version || f.cite.a !== fileEntry.cite?.a || f.unresolved !== fileEntry.unresolved)));
    if (!open || !fileEntry || fileEntry.path !== f.path || fileEntry.machine !== f.machine ||
        fileEntry.fallback !== f.fallback || fileEntry.line !== f.line || fileEntry.imageURL !== f.imageURL || fileEntry.deliveryTask !== f.deliveryTask || fileEntry.deliveryDiff !== f.deliveryDiff || fileEntry.inboxFile?.url !== f.inboxFile?.url || citeChanged || stepped) {
      fileIdx = shared.navCur;
      if (f.inboxFile) (0, shared.openInboxFile)(f.inboxFile, true);
      else if (f.deliveryDiff) (0, shared.openDeliveryDiff)(f.deliveryTask, null, true);
      else if (f.deliveryTask) (0, shared.openDeliveryPR)(f.deliveryTask, null, true);
      else (0, shared.openFile)(f.path, true, f);
    }
  }
  function openReaderLink(path, machine, target = {}, fallback = false) {
    (0, shared.saveDirectoryView)(document.activeElement);
    const { directoryRoot } = fileEntry;
    if (atFileStep()) history.replaceState({ ...history.state, file: {
      ...fileEntry, machine: shared.fvCur?.machine ?? fileEntry.machine, fallback: !shared.fvCur && fileEntry.fallback, scrollTop: (0, shared.$)("#fv-body").scrollTop,
    } }, "");
    (0, shared.openFile)(path, false, { machine, fallback, origin: shared.feedbackOrigin, relative: true, directoryRoot, ...target });
  }
  const canSwipeFile = (direction) => {
    const start = history.state?.file?.start;
    return (direction === -1 || direction === 1) && start != null && shared.navCur === fileIdx &&
      (0, shared.$)("#app").classList.contains("has-file") && shared.fileHistory.get(shared.navCur + direction) === start;
  };
  function syncFileSwipeState() {
    shared.fvCur?.report?.contentWindow?.postMessage({
      type: "collie-file-swipe-state", back: canSwipeFile(-1), forward: canSwipeFile(1),
    }, "*");
  }
  function swipeFile(direction) {
    if (canSwipeFile(direction)) stepFileHistory(direction);
  }
  duomuHTMLSelection.bindSwipe(pane, canSwipeFile, swipeFile, (target, event) =>
    Boolean(target.closest("button, .fv-grip, .fv-img.is-zoomed") ||
      (event.type === "touchstart" && target.closest(".fv-img-stage"))));
  addEventListener("message", (e) => {
    if (e.origin !== "null" || !shared.fvCur?.report || e.source !== shared.fvCur.report.contentWindow ||
        !(0, shared.$)("#app").classList.contains("has-file")) return;
    if (e.data?.type === "collie-file-swipe-ready") syncFileSwipeState();
    if (e.data?.type === "collie-file-swipe") swipeFile(e.data.direction);
    if (e.data?.type === "collie-file-image" && shared.fvCur.scopedHTML) {
      const url = duomuHTMLSelection.scopedImage(e.data.url, shared.fvCur.frame.src);
      if (url) openReaderLink((0, shared.baseFileName)(url.href), undefined, { imageURL: url.href });
    }
  });

  function showFileImage(url, alt, svg = false) {
    const body = (0, shared.$)("#fv-body");
    body.innerHTML = `<div class="fv-img">
      <div class="fv-img-stage" tabindex="0" aria-label="${globalThis.DuomuI18n?.t("lb.title") ?? "图片预览"}"><img alt="${(0, shared.esc)(alt)}" draggable="false"></div>
      <button type="button" class="btn small fv-zoom" aria-pressed="false"><span>1x</span></button>
    </div>`;
    const root = (0, shared.$)(".fv-img", body), stage = (0, shared.$)(".fv-img-stage", root), image = (0, shared.$)("img", stage), button = (0, shared.$)(".fv-zoom", root);
    image.classList.toggle("is-svg", svg);
    image.src = url;
    shared.fileImageZoom = duomuImageZoom.create({ root, stage, image, button, percent: (0, shared.$)("span", button), narrow:shared.narrow,
      canSwipe: () => canSwipeFile(-1) || canSwipeFile(1), canGo: canSwipeFile, onSwipe: swipeFile });
    shared.fileImageZoom.render();
    stage.addEventListener("wheel", (ev) => {
      if (!ev.ctrlKey && Math.abs(ev.deltaX) > Math.abs(ev.deltaY)) return;
      ev.preventDefault();
      shared.fileImageZoom.wheel(ev, ev.deltaY * (ev.deltaMode === 1 ? 16 : 1));
    }, { passive: false });
  }
  document.addEventListener("keydown", (e) => {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey ||
        e.target.closest("input, textarea, select, [contenteditable], dialog[open]") ||
        (!pane.contains(e.target) && e.target !== document.body) || !(0, shared.$)("#app").classList.contains("has-file") ||
        !(0, shared.$)(".fv-img", pane) || (0, shared.$)("dialog[open]")) return;
    shared.fileImageZoom.key(e);
  });
  // Capture the leaving list before an app or browser history traversal.
  (0, shared.$)("#fv-body").addEventListener("scroll", () => (0, shared.saveDirectoryView)(), { passive: true });
  pane.addEventListener("click", (e) => {
    const button = e.target.closest("[data-fv-close]");
    if (button) dismissFile(button.classList.contains("fv-back"));
  });
  document.addEventListener("keydown", (e) => { if (!e.defaultPrevented && e.key === "Escape" && !pane.hidden && !document.querySelector("dialog[open]")) dismissFile(); });
  let fileDragW = 0;
  (0, shared.dragGrip)((0, shared.$)("#fv-grip"), {
    onStart: () => (0, shared.besideMax)("file"),
    onMove: (x, max) => { fileDragW = (0, shared.setBesideW)("file", innerWidth - x, max); },
    onEnd: () => shared.store.set("fileW", fileDragW),
  });

});
