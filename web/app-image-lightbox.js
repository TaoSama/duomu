duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get lbImg() { return lbImg; },
    get RAW_IMG_IGNORE() { return RAW_IMG_IGNORE; },
    get thumbItem() { return thumbItem; },
    get collectGallery() { return collectGallery; },
    get markdownGallery() { return markdownGallery; },
    get openLightbox() { return openLightbox; },
    get updateLightbox() { return updateLightbox; },
    get isLightboxOpen() { return isLightboxOpen; },
  };

  // ───────────────────────────── fullscreen image lightbox
  const lightbox = (0, shared.$)("#lightbox"), lbStage = (0, shared.$)("#lb-stage"), lbImg = (0, shared.$)("#lb-img");
  const lbName = (0, shared.$)("#lb-name"), lbCount = (0, shared.$)("#lb-count"), lbMeta = (0, shared.$)("#lb-meta"), lbStatus = (0, shared.$)("#lb-status");
  const lbZoomBtn = (0, shared.$)("#lb-zoom"), lbZoomPct = (0, shared.$)("#lb-zoom-pct"), lbOpenLink = (0, shared.$)("#lb-open"), lbDlLink = (0, shared.$)("#lb-dl");
  const lbPrevBtn = (0, shared.$)("#lb-prev"), lbNextBtn = (0, shared.$)("#lb-next"), lbCloseBtn = (0, shared.$)("#lb-close"), lbEditBtn = (0, shared.$)("#lb-edit");
  let lbItems = [], lbIdx = 0, lbSeq = 0, lbTempUrl = "", lbCurMeta = null, lbEditRefocus = false, lbAbort = null;
  function abortLbLoad() {
    lbAbort?.abort();
    lbAbort = null;
  }
  let lbSavedScroll = null;
  const lbTabProtected = new Set();

  let supportsDisplayTransition;
  function canTransitionDisplay() {
    if (supportsDisplayTransition !== undefined) return supportsDisplayTransition;
    if (!window.CSS?.supports?.("transition-behavior", "allow-discrete") || !document.body) return false;
    const probe = document.createElement("div");
    probe.style.cssText = "transition: display 1s allow-discrete !important; display: block;";
    document.body.appendChild(probe);
    getComputedStyle(probe).display;
    probe.style.display = "none";
    supportsDisplayTransition = getComputedStyle(probe).display === "block";
    probe.remove();
    return supportsDisplayTransition;
  }
  const supportsTopLayerExit = () => !!(window.CSS?.supports?.("overlay", "auto") && canTransitionDisplay());

  function releaseLbTempUrl() {
    if (!lbTempUrl) return;
    const u = lbTempUrl;
    lbTempUrl = "";
    // Never revoke an ObjectURL currently shared with the `thumbs` cache.
    for (const v of shared.thumbs.values()) if (v === u) return;
    if (lbTabProtected.has(u)) {
      setTimeout(() => { lbTabProtected.delete(u); URL.revokeObjectURL(u); }, 60000);
    } else {
      URL.revokeObjectURL(u);
    }
  }
  const cleanImgName = (raw, fallback = globalThis.DuomuI18n?.t("msg.imageFallback") ?? "图片") => {
    const s = String(raw || "").split(/[?#]/)[0].replace(/\/+$/, "");
    const n = s.split("/").pop() || "";
    try { return decodeURIComponent(n) || fallback; } catch { return n || fallback; }
  };
  function updateLbMeta() {
    if (!lbMeta) return;
    const parts = [];
    if (lbCurMeta) {
      const multi = (shared.state.machines || []).length > 1;
      if (multi || lbCurMeta.machine) parts.push((0, shared.machineName)(lbCurMeta.machine));
      if (lbCurMeta.isSvg) parts.push("SVG");
      else if (lbCurMeta.width > 0 && lbCurMeta.height > 0) parts.push(`${lbCurMeta.width} × ${lbCurMeta.height}`);
      if (lbCurMeta.size > 0) parts.push((0, shared.fmtSize)(lbCurMeta.size));
    }
    lbMeta.textContent = parts.join(" · ");
  }
  function setLbReady(ready, url = "", dlName = "") {
    const previewOnly = Boolean(lbItems[lbIdx]?.previewOnly);
    // focus waits on Close while the edited picture loads, then goes back
    if (!ready && document.activeElement === lbEditBtn) { lbCloseBtn?.focus({ preventScroll: true }); lbEditRefocus = true; }
    lbEditBtn.disabled = !ready || previewOnly;
    if (ready && !previewOnly && lbEditRefocus && document.activeElement === lbCloseBtn && !lbEditBtn.hidden) lbEditBtn.focus({ preventScroll: true });
    if (ready) lbEditRefocus = false;
    if (lbZoomBtn) {
      if (!ready && document.activeElement === lbZoomBtn) lbCloseBtn?.focus({ preventScroll: true });
      lbZoomBtn.disabled = !ready;
    }
    for (const a of [lbOpenLink, lbDlLink]) {
      if (!a) continue;
      if (ready && url && !previewOnly) {
        a.href = url;
        a.removeAttribute("aria-disabled");
        a.tabIndex = 0;
      } else {
        a.href = "#";
        a.setAttribute("aria-disabled", "true");
        a.tabIndex = -1;
      }
    }
    if (lbDlLink) {
      if (ready && dlName && !previewOnly) lbDlLink.setAttribute("download", dlName);
      else lbDlLink.removeAttribute("download");
    }
  }
  const thumbItem = ({ dataset }) => ({ path: dataset.img, machine: dataset.imgMachine, alt: dataset.imgAlt || "" });
  const RAW_IMG_IGNORE = ".avatar, .re, .thumb, .md-img-btn, button, a[href], .lark-inbox-emoji, .im-emoji, .inbox-pic";
  const galleryControls = ".thumb[data-img], .md-img-btn[data-img-url], a.fpath[data-path]";
  const markdownGalleryControls = galleryControls + ', a.fpath[data-relative-file], a[href^="http" i]';
  function galleryItem(el, source) {
    if (el.closest(".avatar, .re")) return;
    if (el.classList.contains("thumb") && el.dataset.img) return thumbItem(el);
    if (el.classList.contains("md-img-btn") && el.dataset.imgUrl) return { url: el.dataset.imgUrl, alt: el.dataset.imgAlt || "" };
    if (el.matches("a.fpath[data-path]") && shared.IMG_EXT.test(el.dataset.path)) {
      const item = (0, shared.fileLinkTarget)(el);
      if (source) item.machine ??= source.machine;
      return item;
    }
    if (source && el.matches("a.fpath[data-relative-file]") && shared.IMG_EXT.test(el.dataset.relativeFile)) {
      return { path: (0, shared.relativeFilePath)(source.path, el.dataset.relativeFile), machine: source.machine };
    }
    if (source && el.tagName === "A" && /^https?:$/.test(el.protocol) && shared.IMG_EXT.test(el.pathname)) {
      return { url: el.href };
    }
    if (el.tagName === "IMG" && !el.closest(RAW_IMG_IGNORE)) {
      const url = el.currentSrc || el.getAttribute("src");
      if (url) return { url, alt: el.getAttribute("alt") || "" };
    }
  }
  function markdownGallery(target, scope) {
    const source = scope.classList.contains("fv-md") ? shared.fvCur : shared.rvCur;
    const trigger = target.closest(markdownGalleryControls) || target.closest("img");
    const item = source && trigger && scope.contains(trigger) && galleryItem(trigger, source);
    if (item) return collectGallery(trigger, item, scope, source);
  }
  function lightboxItemKey(item) {
    return item.path ? (item.fallback ? "f:" : "p:") + (0, shared.thumbKey)(item.path, item.machine) : "u:" + item.url;
  }
  function collectGallery(triggerEl, fallbackItem, markdownScope, source) {
    const message = markdownScope || triggerEl?.closest(".msg");
    const thread = !markdownScope && message?.closest("#super-thread, #run-thread, #thread, #x-thread");
    const scope = markdownScope || thread || triggerEl?.closest(".rv-md, .fv-md, .mem-body") || message || triggerEl?.closest(".thumbs");
    if (!scope) return { items: [fallbackItem], index: 0 };
    const want = lightboxItemKey(fallbackItem), seen = new Map(), items = [];
    let index = -1;
    const controls = source ? markdownGalleryControls : galleryControls;
    for (const el of scope.querySelectorAll(controls + ", img")) {
      const owner = thread ? el.closest(".msg") : scope;
      if (!owner) continue;
      const item = galleryItem(el, source);
      if (!item) continue;
      if (!seen.has(owner)) seen.set(owner, new Map());
      const indexes = seen.get(owner), key = lightboxItemKey(item);
      if (!indexes.has(key)) {
        indexes.set(key, items.length);
        items.push(item);
      } else if (item.alt) {
        items[indexes.get(key)].alt = item.alt;
      }
      if (owner === (thread ? message : scope) && key === want) index = indexes.get(key);
    }
    if (index < 0) { items.push(fallbackItem); index = items.length - 1; }
    return { items, index };
  }
  const lbHasSlide = (idx) => idx >= 0 && idx < lbItems.length;
  const lbZoom = lightbox && duomuImageZoom.create({
    root: lightbox, stage: lbStage, image: lbImg, button: lbZoomBtn, percent: lbZoomPct, narrow:shared.narrow, singleClick: true,
    canSwipe: () => lbItems.length > 1, canGo: (dir) => lbHasSlide(lbIdx + dir),
    onSwipe: (dir) => showLbSlide(lbIdx + dir), onBackdrop: closeLightbox,
  });
  function renderLbNavigation() {
    const item = lbItems[lbIdx], multi = lbItems.length > 1;
    const previewOnly = Boolean(item?.previewOnly);
    lbEditBtn.hidden = previewOnly || !item?.edit;
    if (lbOpenLink) lbOpenLink.hidden = previewOnly;
    if (lbDlLink) lbDlLink.hidden = previewOnly;
    lbImg.draggable = !previewOnly;
    if (previewOnly) lbImg.dataset.lkPreviewOnly = "1";
    else delete lbImg.dataset.lkPreviewOnly;
    lbPrevBtn.hidden = !multi;
    lbNextBtn.hidden = !multi;
    lbPrevBtn.setAttribute("aria-disabled", String(!lbHasSlide(lbIdx - 1)));
    lbNextBtn.setAttribute("aria-disabled", String(!lbHasSlide(lbIdx + 1)));
    lbCount.hidden = !multi;
    if (multi) lbCount.textContent = `${lbIdx + 1} / ${lbItems.length}`;
  }
  async function showLbSlide(idx) {
    if (!lbHasSlide(idx)) return;
    lbIdx = idx;
    const item = lbItems[lbIdx], seq = ++lbSeq;
    abortLbLoad();
    releaseLbTempUrl();
    lbZoom.reset(true);
    renderLbNavigation();

    const name = item.name ?? cleanImgName(item.path || item.url, item.alt || (globalThis.DuomuI18n?.t("msg.imageFallback") ?? "图片"));
    lbName.textContent = item.alt && !item.path ? item.alt : name;
    lbCurMeta = null;
    updateLbMeta();
    setLbReady(false);

    const isSvg = /\.svg(?:$|[?#])/i.test(item.path || item.url || "");
    lbImg.classList.toggle("is-svg", isSvg);
    lbImg.alt = item.alt || name;

    const showErr = (msg) => {
      if (seq !== lbSeq) return;
      lbImg.hidden = true;
      lbImg.removeAttribute("src");
      lbStatus.className = "lb-status";
      lbStatus.textContent = msg;
      lbStatus.hidden = false;
      setLbReady(false);
    };
    const showUrl = (u, meta) => {
      if (seq !== lbSeq) return;
      lbCurMeta = { ...meta, isSvg, width: 0, height: 0 };
      updateLbMeta();
      lbImg.onload = () => {
        if (seq !== lbSeq) return;
        lbStatus.hidden = true;
        lbImg.hidden = false;
        if (lbCurMeta) {
          lbCurMeta.width = lbImg.naturalWidth || 0;
          lbCurMeta.height = lbImg.naturalHeight || 0;
          updateLbMeta();
        }
        setLbReady(true, u, name);
      };
      lbImg.onerror = () => showErr(globalThis.DuomuI18n?.t("lb.loadFail") ?? "这张图片加载失败了。");
      lbImg.src = u;
    };

    // 1. Direct remote/static URL (e.g. Markdown ![alt](https://...))
    if (!item.path && item.url) {
      lbImg.hidden = true;
      lbStatus.className = "lb-status loading";
      lbStatus.textContent = globalThis.DuomuI18n?.t("lb.loadingImg") ?? "加载图片中…";
      lbStatus.hidden = false;
      showUrl(item.url, {});
      return;
    }

    // 2. Cached in `thumbs`: instant display, zero refetch, never revoked on close.
    const key = (0, shared.thumbKey)(item.path, item.machine);
    const cached = !item.fallback && shared.thumbs.get(key), cm = shared.thumbMeta.get(key) || {};
    if (cached && !cm.thumb) {
      lbStatus.hidden = true;
      showUrl(cached, { size: cm.size || 0, machine: cm.machine ?? (0, shared.fileContextMachine)() ?? "" });
      return;
    }

    // 3. Cross-machine fetch via `findFile` (hub / node / remote hub Bearer).
    // A shrunk thumbnail stands in until the original lands.
    lbImg.onload = lbImg.onerror = null;
    if (cached) {
      lbStatus.hidden = true;
      lbImg.src = cached;
      lbImg.hidden = false;
    } else {
      lbImg.hidden = true;
      lbImg.removeAttribute("src");
      lbStatus.className = "lb-status loading";
      lbStatus.textContent = globalThis.DuomuI18n?.t("lb.loadingOrig") ?? "读取原图中…";
      lbStatus.hidden = false;
    }
    const tries = item.fallback ? (0, shared.fileTries)(item.machine) : item.machine !== undefined ? [item.machine]
      : cached ? [...new Set([cm.machine ?? "", ...(0, shared.fileTries)()])] : (0, shared.fileTries)();
    // Without the original the stand-in stays: better than an error over a picture.
    const fail = (msg) => { if (!cached) showErr(msg); };
    const ctl = lbAbort = new AbortController();
    let f = null;
    try {
      f = await (0, shared.findFile)(item.path, tries, { sameMachine: item.machine !== undefined, preferFirst: item.fallback, signal: ctl.signal });
    } catch (err) {
      if (seq !== lbSeq || ctl.signal.aborted) return;
      fail(err.message || (globalThis.DuomuI18n?.t("lb.openFail") ?? "打不开这张图片。"));
      return;
    } finally {
      if (lbAbort === ctl) lbAbort = null;
    }
    if (seq !== lbSeq) return;
    if (!f) {
      fail(tries.length > 1 ? (globalThis.DuomuI18n?.t("lb.notFoundMulti") ?? "在各台电脑上都没找到这张图片。") : (globalThis.DuomuI18n?.t("lb.notFoundSingle") ?? "在这台电脑上都没找到这张图片。"));
      return;
    }
    if (f.kind !== "image") {
      fail(f.size > 20 << 20 ? (globalThis.DuomuI18n?.t("lb.tooLarge", { size: (0, shared.fmtSize)(f.size) }) ?? `这张图片有 ${(0, shared.fmtSize)(f.size)}（超过 20 MB），没法直接预览。`) : (globalThis.DuomuI18n?.t("lb.unsupported") ?? "这个文件不是受支持的图片格式。"));
      return;
    }
    let blobUrl;
    const matchingThumb = !item.fallback && [...document.querySelectorAll(`.thumb[data-img="${CSS.escape(item.path)}"]`)]
      .some((el) => el.dataset.imgMachine === item.machine);
    if (matchingThumb) {
      blobUrl = (0, shared.showThumb)(item.path, { ...f, thumb: false }, item.machine);
    } else {
      blobUrl = lbTempUrl = URL.createObjectURL(new Blob([f.blob], { type: (0, shared.imgMime)(item.path) }));
    }
    showUrl(blobUrl, { size: f.size, machine: f.machine });
  }
  let lbVisit;
  function openLightbox(items, index = 0, visit = { items, index }) {
    if (!lightbox || !items?.length) return;
    visit.items = items;
    (0, shared.trackOverlay)(lightbox, () => openLightbox(visit.items, visit.index, visit), closeLightbox);
    lbVisit = visit;
    const sc = (0, shared.viewScroller)(shared.view);
    lbSavedScroll = sc ? { sc, top: sc.scrollTop } : null;
    lbItems = items;
    lightbox.removeAttribute("data-closing");
    if (!lightbox.open) {
      (0, shared.markProgrammaticScroll)(150);
      lightbox.showModal();
      if (lbSavedScroll?.sc && lbSavedScroll.sc.scrollTop !== lbSavedScroll.top) {
        lbSavedScroll.sc.scrollTop = lbSavedScroll.top;
      }
    }
    showLbSlide(index);
  }
  function updateLightbox(currentItems, items) {
    if (!lightbox?.open || lbItems !== currentItems || !items?.length) return;
    const current = lbItems[lbIdx], key = lightboxItemKey(current);
    const index = items.findIndex((item) => lightboxItemKey(item) === key);
    if (index < 0) return;
    lbItems = items;
    lbIdx = index;
    if (lbVisit) lbVisit.items = items;
    renderLbNavigation();
  }
  function isLightboxOpen(items) {
    return Boolean(lightbox?.open && lbItems === items);
  }
  async function closeLightbox() {
    if (!lightbox?.open || lightbox.hasAttribute("data-closing")) return;
    abortLbLoad();
    (0, shared.markProgrammaticScroll)(180);
    if (!supportsTopLayerExit()) {
      lightbox.setAttribute("data-closing", "");
      const anims = lightbox.getAnimations({ subtree: true });
      if (anims.length) {
        await Promise.race([
          Promise.allSettled(anims.map((a) => a.finished)),
          new Promise((r) => setTimeout(r, 240)),
        ]);
      }
      if (!lightbox.hasAttribute("data-closing")) return;
      lightbox.removeAttribute("data-closing");
    }
    if (lightbox.open) lightbox.close();
  }
  if (lightbox) {
    // Fallback for browsers without native <dialog closedby="any"> support.
    if (!("closedBy" in HTMLDialogElement.prototype)) {
      lightbox.addEventListener("click", (ev) => {
        if (ev.target !== lightbox) return;
        const r = lightbox.getBoundingClientRect();
        const inside = r.top <= ev.clientY && ev.clientY <= r.top + r.height && r.left <= ev.clientX && ev.clientX <= r.left + r.width;
        if (!inside) closeLightbox();
      });
    }
    lightbox.addEventListener("cancel", (ev) => {
      (0, shared.markProgrammaticScroll)(180);
      if (!supportsTopLayerExit()) {
        ev.preventDefault();
        closeLightbox();
      }
    });
    let lbWheelX = 0, lbWheelLast = 0, lbWheelLock = 0;
    lightbox.addEventListener("close", () => {
      if (lightbox.open) return;
      if (lbVisit) lbVisit.index = lbIdx;
      (0, shared.untrackOverlay)(lightbox);
      lightbox.returnValue = "";
      lightbox.removeAttribute("data-closing");
      lightbox.classList.remove("is-zoomed", "is-dragging", "no-anim");
      lbSeq++;
      abortLbLoad();
      releaseLbTempUrl();
      lbImg.onload = lbImg.onerror = null;
      lbImg.removeAttribute("src");
      delete lbImg.dataset.lkPreviewOnly;
      lbImg.draggable = true;
      lbImg.hidden = true;
      lbStatus.hidden = true;
      lbZoom.reset();
      lbWheelX = 0; lbWheelLast = 0; lbWheelLock = 0;
      if (lbSavedScroll?.sc && lbSavedScroll.sc.scrollTop !== lbSavedScroll.top) {
        (0, shared.markProgrammaticScroll)(120);
        lbSavedScroll.sc.scrollTop = lbSavedScroll.top;
      }
      lbSavedScroll = null;
    });
    lbCloseBtn?.addEventListener("click", () => closeLightbox());
    // the edited picture takes the original's place in the preview
    lbEditBtn.addEventListener("click", async () => {
      const item = lbItems[lbIdx], shown = await item?.edit?.();
      if (!shown || !lightbox.open || !lbItems.includes(item)) return;
      Object.assign(item, shown);
      showLbSlide(lbItems.indexOf(item));
    });
    lbImg?.addEventListener("contextmenu", (ev) => {
      if (lbItems[lbIdx]?.previewOnly) ev.preventDefault();
    });
    lbOpenLink?.addEventListener("click", (ev) => {
      if (lbOpenLink.getAttribute("aria-disabled") === "true" || lbItems[lbIdx]?.previewOnly) { ev.preventDefault(); return; }
      if (lbTempUrl && lbOpenLink.href === lbTempUrl) lbTabProtected.add(lbTempUrl);
    });
    lbDlLink?.addEventListener("click", (ev) => {
      if (lbDlLink.getAttribute("aria-disabled") === "true" || lbItems[lbIdx]?.previewOnly) ev.preventDefault();
    });
    lbPrevBtn?.addEventListener("click", () => showLbSlide(lbIdx - 1));
    lbNextBtn?.addEventListener("click", () => showLbSlide(lbIdx + 1));
    document.addEventListener("keydown", (ev) => {
      if (!lightbox.open || lightbox.hasAttribute("data-closing") || window.duomuImageEditor?.isOpen() || ev.metaKey || ev.ctrlKey || ev.altKey) return;
      if (ev.key === "ArrowLeft" && lbItems.length > 1) { ev.preventDefault(); showLbSlide(lbIdx - 1); }
      else if (ev.key === "ArrowRight" && lbItems.length > 1) { ev.preventDefault(); showLbSlide(lbIdx + 1); }
      else lbZoom.key(ev);
    });
    lightbox.addEventListener("wheel", (ev) => {
      if (lbImg.hidden || lbZoomBtn?.disabled) return;
      ev.preventDefault();
      const now = performance.now();
      const dx = ev.deltaMode === 1 ? ev.deltaX * 16 : ev.deltaX;
      const dy = ev.deltaMode === 1 ? ev.deltaY * 16 : ev.deltaY;
      if (!ev.ctrlKey && lbZoom.scale <= 1.005) {
        if (now < lbWheelLock) return;
        if (lbItems.length > 1 && Math.abs(dx) > Math.abs(dy)) {
          if (now - lbWheelLast > 160) lbWheelX = 0;
          lbWheelLast = now;
          lbWheelX += dx;
          if (Math.abs(lbWheelX) >= 60) {
            const dir = lbWheelX > 0 ? 1 : -1;
            lbWheelX = 0;
            lbWheelLock = now + 450;
            showLbSlide(lbIdx + dir);
          }
          return;
        }
      }
      lbZoom.wheel(ev, dy);
    }, { passive: false });


  }

});
