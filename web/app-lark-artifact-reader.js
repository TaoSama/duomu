/* Feishu artifact reader DOM controller. The state machine and all pure
 * rendering live in duomuLarkCore; this module only mounts the surface and
 * translates events into store calls. Loaded after app-lark-artifact-core.js. */
(() => {
  "use strict";
  const C = globalThis.duomuLarkCore;
  if (!C) return;
  const svg = (name) => globalThis.duomuIcons?.svg?.(name) || "";
  const tx = (key, zh, vars) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(key, vars, zh)
    : vars ? zh.replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : zh;

  const READ_ENDPOINT = "/api/super/lark-artifact/read";
  const APPLY_PERM_ENDPOINT = "/api/super/lark-artifact/apply-permission";
  const MOBILE_QUERY = "(max-width: 599.98px), (max-height: 500px) and (pointer: coarse)";
  const view = globalThis.duomuLarkView?.createLarkView({ tx, svg });
  const createLauncher = globalThis.duomuLarkLauncher?.create;
  if (!view || !createLauncher) return;
  const lookup = C.createLookup?.({ tx, lang: () => globalThis.DuomuI18n?.getLang?.() || "zh",
    currentBody: () => (root && !root.hidden ? root.querySelector("[data-lk-body]") : null), currentScroller: () => scrollEl });

  function postJSON(endpoint, body, opts = {}) {
    return fetch(endpoint, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      credentials: "same-origin",
      cache: "no-store",
      signal: opts.signal,
      body: JSON.stringify(body),
    }).then(async (res) => {
      let data = {};
      try { data = await res.json(); } catch { data = {}; }
      if (!res.ok) {
        throw Object.assign(new Error(data.error || res.statusText || "read failed"),
          { status: res.status, code: data.code, data });
      }
      return data;
    });
  }
  const defaultRequest = (body, opts) => postJSON(READ_ENDPOINT, body, opts);
  const defaultApplyPerm = (body, opts) => postJSON(APPLY_PERM_ENDPOINT, body, opts);
  const defaultMediaFetch = (url, opts) => fetch(url, {
    credentials: "same-origin",
    signal: opts?.signal,
  });
  const MEDIA_CONCURRENCY = 4;
  const MEDIA_ROOT_MARGIN = 200;
  const MEDIA_SCROLL_SETTLE_MS = 50;
  const MEDIA_FAST_SCROLL_PX_S = 2400;
  const MEDIA_SWEEP_INTERVAL_MS = 100;
  const PREVIEW_CACHE_MAX = 200;
  // In-memory cache for preview-only blobs while the reader remains open;
  // cleared and revoked as soon as the reader closes (never persisted to disk).
  const previewBlobCache = new Map(); // src -> { url, mime }

  const store = C.createStore({
    request: (body, opts) => api(body, opts),
    readView: () => {
      const grid = root?.querySelector(".lk-inner > .lk-sheet [data-lk-grid]");
      return { scrollY: scrollEl?.scrollTop || 0, scrollX: grid?.scrollLeft || 0, gridY: grid?.scrollTop || 0 };
    },
  });
  let api = defaultRequest;
  let applyPermApi = defaultApplyPerm;
  let mediaFetchApi = defaultMediaFetch;
  let messageLocator = null; // (conv, messageId) => {el}|null|Promise
  let narrow = () => {
    try { return globalThis.matchMedia?.(MOBILE_QUERY).matches; } catch { return false; }
  };
  let root, scrollEl, launcher, lastReturnTo = null;
  let onVisibility = null, onRender = null, onMediaOpen = null, renderedVisible = false;
  let mediaSession = null;

  function configure(deps = {}) {
    if (typeof deps.api === "function") api = deps.api;
    if (typeof deps.applyPerm === "function") applyPermApi = deps.applyPerm;
    if (typeof deps.mediaFetch === "function") mediaFetchApi = deps.mediaFetch;
    if (typeof deps.locateMessage === "function") messageLocator = deps.locateMessage;
    if (typeof deps.narrow === "function") narrow = deps.narrow;
    if (typeof deps.onVisibility === "function") onVisibility = deps.onVisibility;
    // The host shows the title in its own header and quotes from the body.
    if (typeof deps.onRender === "function") onRender = deps.onRender;
    if (typeof deps.onMediaOpen === "function") onMediaOpen = deps.onMediaOpen;
  }

  function ensureDom() {
    if (root) return;
    root = document.createElement("section");
    root.className = "lk-reader";
    root.id = "lark-artifact-reader";
    root.setAttribute("aria-label", tx("larkReader.title", "飞书阅读器"));
    root.hidden = true;
    root.innerHTML = `
      <nav class="lk-tabs" data-lk-tabs role="tablist" aria-label="${C.esc(tx("larkReader.tabs", "阅读标签"))}" hidden></nav>
      <div class="lk-scroll" data-lk-scroll tabindex="-1">
        <div class="lk-inner" data-lk-body></div>
      </div>
      <footer class="lk-actions">
        <button type="button" class="btn primary" data-lk-app>${svg("smartphone")}<span>${tx("larkReader.openApp", "在飞书 APP 中打开")}</span></button>
      </footer>`;
    document.body.appendChild(root);
    scrollEl = root.querySelector("[data-lk-scroll]");
    launcher = createLauncher({ tx, narrow: () => narrow() });

    root.addEventListener("click", onClick);
    root.addEventListener("contextmenu", onContextMenu);
    root.addEventListener("input", onPermInput);
    root.addEventListener("change", onPermInput);
    root.addEventListener("scroll", onScroll, true);
    // Capture: image decode errors do not bubble.
    root.addEventListener("error", onMediaError, true);
    scrollEl.addEventListener("scroll", () => store.rememberView({ scrollY: scrollEl.scrollTop }), { passive: true });
    // Capture: a sheet opened from a document steps back before the hosting
    // reader's own Escape closes the whole panel.
    document.addEventListener("keydown", onKeydown, true);
    store.subscribe(render);
  }

  function onContextMenu(event) {
    if (event.target?.closest?.('img[data-lk-preview-only="1"]')) event.preventDefault();
  }

  function clearPreviewBlobCache() {
    for (const entry of previewBlobCache.values()) {
      try { globalThis.URL?.revokeObjectURL?.(entry.url); } catch {}
    }
    previewBlobCache.clear();
  }

  function rememberPreviewBlob(src, url, mime) {
    const existing = previewBlobCache.get(src);
    if (existing) {
      if (existing.url !== url) {
        try { globalThis.URL?.revokeObjectURL?.(existing.url); } catch {}
      }
      previewBlobCache.delete(src);
    }
    while (previewBlobCache.size >= PREVIEW_CACHE_MAX) {
      const oldestKey = previewBlobCache.keys().next().value;
      const oldest = previewBlobCache.get(oldestKey);
      previewBlobCache.delete(oldestKey);
      if (oldest?.url) {
        try { globalThis.URL?.revokeObjectURL?.(oldest.url); } catch {}
      }
    }
    previewBlobCache.set(src, { url, mime: mime || "" });
  }

  function cleanupMediaSession() {
    if (!mediaSession) return;
    const prev = mediaSession;
    mediaSession = null;
    prev.abort.abort();
    for (const ctrl of prev.inFlight.values()) ctrl.abort();
    prev.inFlight.clear();
    prev.pending.clear();
    prev.observer?.disconnect?.();
    if (prev.scrollSweep && scrollEl) {
      scrollEl.removeEventListener("scroll", prev.scrollSweep);
    }
    if (prev.scrollTimer) {
      clearTimeout(prev.scrollTimer);
      prev.scrollTimer = 0;
    }
    for (const u of prev.blobURLs) {
      try { globalThis.URL?.revokeObjectURL?.(u); } catch {}
    }
    prev.blobURLs.clear();
  }

  function failMedia(session, img, reason) {
    if (session && mediaSession !== session) return;
    if (session) {
      session.loaded.add(img);
      session.pending.delete(img);
      session.inFlight.delete(img);
      session.observer?.unobserve?.(img);
    }
    const fig = img.closest?.("figure");
    const fallback = fig?.querySelector?.("template[data-lk-fallback]");
    if (!fallback) return;
    const frag = fallback.content.cloneNode(true);
    const ph = frag?.firstElementChild || frag;
    const reasonEl = ph?.querySelector?.("[data-lk-ph-reason]");
    if (reasonEl && reason) reasonEl.textContent = reason;
    if (session && ph) session.stashedFigures.set(ph, { figure: fig, img });
    fig.replaceWith(frag);
  }

  function onMediaError(event) {
    const img = event.target;
    if (!img?.matches?.("img[data-lk-media]")) return;
    failMedia(mediaSession, img, "");
  }

  function isNearViewport(img) {
    if (!scrollEl?.getBoundingClientRect || !img?.getBoundingClientRect) return true;
    const vp = scrollEl.getBoundingClientRect();
    if (!(vp.height > 0 && vp.width > 0)) return true;
    const r = img.getBoundingClientRect();
    return r.bottom >= vp.top - MEDIA_ROOT_MARGIN && r.top <= vp.bottom + MEDIA_ROOT_MARGIN;
  }

  function viewportDistance(img) {
    if (!scrollEl?.getBoundingClientRect || !img?.getBoundingClientRect) return 0;
    const vp = scrollEl.getBoundingClientRect();
    if (!(vp.height > 0 && vp.width > 0)) return 0;
    const r = img.getBoundingClientRect();
    const inView = r.bottom >= vp.top && r.top <= vp.bottom;
    const center = (vp.top + vp.bottom) / 2;
    const imgCenter = (r.top + r.bottom) / 2;
    return (inView ? 0 : 100000) + Math.abs(imgCenter - center);
  }

  function applyLoadedMedia(session, img, url, previewOnly, mime) {
    const fig = img.closest?.("figure");
    if (previewOnly) {
      if (img.dataset) img.dataset.lkPreviewOnly = "1";
      img.setAttribute?.("data-lk-preview-only", "1");
      img.draggable = false;
      if (fig?.dataset) fig.dataset.lkPreviewOnly = "1";
    } else {
      if (img.dataset) delete img.dataset.lkPreviewOnly;
      img.removeAttribute?.("data-lk-preview-only");
      img.draggable = true;
      if (fig?.dataset) delete fig.dataset.lkPreviewOnly;
    }
    if (mime && img.dataset) img.dataset.lkMime = mime;
    session.loaded.add(img);
    session.pending.delete(img);
    session.observer?.unobserve?.(img);
    img.setAttribute?.("src", url);
    img.src = url;
  }

  function cancelOffscreenMedia(session, img) {
    session.pending.delete(img);
    const ctrl = session.inFlight.get(img);
    if (ctrl) {
      session.inFlight.delete(img);
      ctrl.abort();
    }
  }

  function pruneOffscreenMedia(session) {
    if (mediaSession !== session || session.abort.signal.aborted || !session.observer) return;
    for (const [img] of [...session.inFlight.entries()]) {
      if (img.isConnected === false || !isNearViewport(img)) cancelOffscreenMedia(session, img);
    }
    for (const img of [...session.pending]) {
      if (img.isConnected === false || !isNearViewport(img)) session.pending.delete(img);
    }
  }

  function sweepViewportMedia(session) {
    if (mediaSession !== session || session.abort.signal.aborted || !session.observer) return;
    pruneOffscreenMedia(session);
    for (const img of session.imgs) {
      if (session.loaded.has(img) || session.inFlight.has(img) || img.isConnected === false) continue;
      if (isNearViewport(img)) session.pending.add(img);
    }
    pumpMedia(session);
  }

  function enqueueMedia(session, img) {
    if (!session || mediaSession !== session || session.abort.signal.aborted) return;
    if (session.loaded.has(img) || session.inFlight.has(img)) return;
    session.pending.add(img);
    pumpMedia(session);
  }

  function pickNextMedia(session) {
    let best = null, bestDist = Infinity;
    for (const img of [...session.pending]) {
      if (!img || img.isConnected === false || session.loaded.has(img) || session.inFlight.has(img)) {
        session.pending.delete(img);
        continue;
      }
      if (session.observer && !isNearViewport(img)) {
        session.pending.delete(img);
        continue;
      }
      const d = session.observer ? viewportDistance(img) : 0;
      if (d < bestDist) {
        best = img;
        bestDist = d;
        if (d === 0) break;
      }
    }
    if (best) session.pending.delete(best);
    return best;
  }

  function pumpMedia(session) {
    if (session.scrolling) return;
    while (mediaSession === session && !session.abort.signal.aborted &&
      session.inFlight.size < MEDIA_CONCURRENCY && session.pending.size > 0) {
      const img = pickNextMedia(session);
      if (!img) break;
      const src = img.getAttribute?.("data-lk-src") || "";
      if (!src) continue;
      const cached = previewBlobCache.get(src);
      if (cached) {
        // Touch LRU order and reuse preview blob in memory while reader is open.
        previewBlobCache.delete(src);
        previewBlobCache.set(src, cached);
        applyLoadedMedia(session, img, cached.url, true, cached.mime);
        continue;
      }
      const ctrl = new AbortController();
      session.inFlight.set(img, ctrl);
      loadOneMedia(session, img, src, ctrl);
    }
  }

  async function loadOneMedia(session, img, src, ctrl) {
    try {
      const res = await mediaFetchApi(src, { signal: ctrl.signal });
      if (mediaSession !== session || session.abort.signal.aborted || ctrl.signal.aborted || img.isConnected === false) return;
      if (!res?.ok) {
        let msg = "";
        try {
          const data = await res.json();
          msg = String(data?.error || "").trim();
        } catch {}
        failMedia(session, img, msg);
        return;
      }
      const previewOnly = res.headers?.get?.("X-Duomu-Lark-Preview-Only") === "1";
      const blob = await res.blob();
      if (mediaSession !== session || session.abort.signal.aborted || ctrl.signal.aborted || img.isConnected === false) return;
      const url = globalThis.URL?.createObjectURL ? globalThis.URL.createObjectURL(blob) : src;
      if (previewOnly) {
        if (url !== src) rememberPreviewBlob(src, url, blob?.type);
      } else if (url !== src) {
        session.blobURLs.add(url);
      }
      applyLoadedMedia(session, img, url, previewOnly, blob?.type || "");
    } catch (err) {
      if (mediaSession !== session || session.abort.signal.aborted || ctrl.signal.aborted || err?.name === "AbortError") return;
      failMedia(session, img, tx("larkReader.mediaNetworkFailed", "网络连接异常，图片加载失败。"));
    } finally {
      if (session.inFlight.get(img) === ctrl) session.inFlight.delete(img);
      pumpMedia(session);
    }
  }

  function mountBodyMedia(body) {
    cleanupMediaSession();
    const imgs = body?.querySelectorAll ? [...body.querySelectorAll("img[data-lk-media][data-lk-src]")] : [];
    if (!imgs.length) return;
    const session = {
      abort: new AbortController(),
      observer: null,
      scrollSweep: null,
      scrollTimer: 0,
      scrolling: false,
      lastScrollY: scrollEl?.scrollTop || 0,
      lastScrollAt: 0,
      scrollSpeed: 0,
      lastSweepAt: 0,
      imgs,
      blobURLs: new Set(),
      pending: new Set(),
      inFlight: new Map(),
      loaded: new WeakSet(),
      stashedFigures: new WeakMap(),
    };
    mediaSession = session;
    if (typeof globalThis.IntersectionObserver === "function" && scrollEl) {
      const obs = new globalThis.IntersectionObserver((entries) => {
        if (mediaSession !== session) return;
        for (const entry of entries) {
          const img = entry.target;
          if (session.loaded.has(img)) { obs.unobserve(img); continue; }
          if (entry.isIntersecting) {
            if (!session.inFlight.has(img)) session.pending.add(img);
          } else {
            cancelOffscreenMedia(session, img);
          }
        }
        pumpMedia(session);
      }, { root: scrollEl, rootMargin: `${MEDIA_ROOT_MARGIN}px 0px` });
      session.observer = obs;
      for (const img of imgs) obs.observe(img);
      const onScrollMedia = () => {
        if (mediaSession !== session) return;
        const now = globalThis.performance?.now ? globalThis.performance.now() : Date.now();
        const y = scrollEl.scrollTop || 0;
        const vpH = scrollEl.clientHeight || scrollEl.getBoundingClientRect?.().height || 800;
        const dy = Math.abs(y - session.lastScrollY);
        const dt = session.lastScrollAt ? now - session.lastScrollAt : Infinity;
        session.lastScrollY = y;
        session.lastScrollAt = now;
        if (dt > 160) {
          session.scrollSpeed = 0;
        } else {
          const inst = (dy * 1000) / Math.max(dt, 16);
          session.scrollSpeed = session.scrollSpeed ? session.scrollSpeed * 0.5 + inst * 0.5 : inst;
        }
        const fast = dy >= vpH || session.scrollSpeed >= MEDIA_FAST_SCROLL_PX_S;
        session.scrolling = fast;
        pruneOffscreenMedia(session);
        if (!fast) {
          if (now - session.lastSweepAt >= MEDIA_SWEEP_INTERVAL_MS) {
            session.lastSweepAt = now;
            sweepViewportMedia(session);
          } else {
            pumpMedia(session);
          }
        }
        if (session.scrollTimer) clearTimeout(session.scrollTimer);
        session.scrollTimer = setTimeout(() => {
          session.scrollTimer = 0;
          if (mediaSession !== session) return;
          session.scrolling = false;
          session.scrollSpeed = 0;
          session.lastSweepAt = globalThis.performance?.now ? globalThis.performance.now() : Date.now();
          sweepViewportMedia(session);
        }, MEDIA_SCROLL_SETTLE_MS);
      };
      session.scrollSweep = onScrollMedia;
      scrollEl.addEventListener("scroll", onScrollMedia, { passive: true });
    } else {
      for (const img of imgs) enqueueMedia(session, img);
    }
  }

  function retryMedia(button) {
    const ph = button.closest?.(".lk-ph");
    if (!ph || !mediaSession) return;
    const entry = mediaSession.stashedFigures.get(ph);
    if (!entry) return;
    mediaSession.stashedFigures.delete(ph);
    const { figure, img } = entry;
    img.removeAttribute?.("src");
    ph.replaceWith(figure);
    mediaSession.loaded.delete(img);
    mediaSession.scrolling = false;
    mediaSession.observer?.observe?.(img);
    enqueueMedia(mediaSession, img);
  }

  const MIME_EXT = { "image/png": "png", "image/jpeg": "jpg", "image/webp": "webp", "image/gif": "gif", "image/svg+xml": "svg", "image/avif": "avif" };
  function mediaDisplayName(el) {
    const rawName = (el.getAttribute?.("data-lk-name") || "").trim();
    if (rawName) return rawName;
    const cap = el.closest?.("figure")?.querySelector?.("figcaption")?.textContent?.trim() || "";
    const alt = (el.getAttribute?.("alt") || "").trim();
    const base = (cap || alt || (el.closest?.("figure")?.classList?.contains("lk-figure-whiteboard")
      ? tx("larkReader.whiteboard", "画板") : tx("larkReader.image", "图片"))).replace(/[\\/:*?"<>|]+/g, "_");
    const ext = MIME_EXT[(el.dataset?.lkMime || "").toLowerCase()] || "png";
    return /\.[A-Za-z0-9]{1,8}$/.test(base) ? base : `${base}.${ext}`;
  }

  function openMediaLightbox(img) {
    if (!onMediaOpen || !img || !(img.naturalWidth > 0)) return false;
    const scope = img.closest?.(".lk-doc");
    const nodes = scope?.querySelectorAll
      ? [...scope.querySelectorAll("img[data-lk-media]")].filter((el) => el.naturalWidth > 0)
      : [img];
    if (!nodes.length) return false;
    const index = Math.max(0, nodes.indexOf(img));
    const items = nodes.map((el) => {
      const previewOnly = el.dataset?.lkPreviewOnly === "1" || el.getAttribute?.("data-lk-preview-only") === "1";
      const alt = el.closest?.("figure")?.querySelector?.("figcaption")?.textContent?.trim() || el.getAttribute?.("alt") || "";
      const url = previewOnly
        ? (el.currentSrc || el.getAttribute?.("src") || "")
        : (el.getAttribute?.("data-lk-src") || el.currentSrc || el.getAttribute?.("src") || "");
      const item = { url, alt, name: mediaDisplayName(el) };
      if (previewOnly) item.previewOnly = true;
      return item;
    }).filter((item) => item.url);
    if (!items.length) return false;
    onMediaOpen(items, Math.min(index, items.length - 1));
    return true;
  }

  function onScroll(event) {
    const grid = event.target.closest?.(".lk-grid-scroll");
    if (grid && !grid.closest("[data-lk-embed]")) store.rememberView({ scrollX: grid.scrollLeft, gridY: grid.scrollTop });
  }

  function errorLaunchTarget(err) {
    const shareMeta = C.requestShareMeta?.(err?.request);
    return shareMeta ? { shareMeta } : null;
  }

  function render(state) {
    if (!root) return;
    root.hidden = !state.visible;
    if (renderedVisible !== state.visible) {
      renderedVisible = state.visible;
      onVisibility?.(state.visible, root);
    }
    if (!state.visible) {
      lookup?.cancelTables?.();
      cleanupMediaSession();
      clearPreviewBlobCache();
      return;
    }
    const tabsNav = root.querySelector("[data-lk-tabs]");
    const restoreTabs = globalThis.duomuViewState?.captureViewState(tabsNav, { focusAttrs: ["data-lk-tab"] });
    const focusedSheet = globalThis.duomuSheetGrid.hasSheetTabFocus(root);
    tabsNav.hidden = state.keys.length === 0;
    tabsNav.innerHTML = view.tabsHTML(state);
    restoreTabs?.();
    const current = store.current();
    const body = root.querySelector("[data-lk-body]");
    const actionsBar = root.querySelector(".lk-actions");

    if (!current) {
      cleanupMediaSession();
      const errTarget = errorLaunchTarget(state.error);
      if (actionsBar) {
        actionsBar.hidden = !!(state.error && !errTarget);
        const isPerm403 = state.error?.status === 403 &&
          (state.error?.code === "permission_denied" || !!state.error?.permissionApply?.supported);
        const appBtn = actionsBar.querySelector?.("[data-lk-app]");
        appBtn?.classList?.toggle("primary", !isPerm403);
      }
      body.innerHTML = state.error ? view.errorHTML(state)
        : `<div class="lk-loading" role="status">${svg("loader-circle")}<span>${C.esc(tx("larkReader.loading", "正在读取飞书内容…"))}</span></div>`;
      const errTitle = state.error?.request?.title || tx("larkReader.title", "飞书阅读器");
      onRender?.({ title: errTitle, subtitle: "", tab: null, body, shareMeta: errTarget?.shareMeta || null });
      return;
    }
    if (actionsBar) {
      actionsBar.hidden = false;
      actionsBar.querySelector?.("[data-lk-app]")?.classList?.toggle("primary", true);
    }

    const isSheet = current.format === "csv" || current.kind === "sheet";
    const loadError = state.error && state.error.key !== current.key ? view.errorHTML(state, true) : "";
    body.innerHTML = loadError + (isSheet ? view.sheetHTML(current) : view.docHTML(current)) + view.sourceBox(current);

    // Restore per-tab scroll / cell before mounting media observers so lazy
    // loading prioritizes the images actually visible at the restored position.
    scrollEl.scrollTop = current.scrollY || 0;
    if (!isSheet) {
      C.mountHTMLBlocks(body);
      C.mountTableFades?.(body);
      mountBodyMedia(body);
      lookup?.fill();
    } else {
      cleanupMediaSession();
    }
    const grid = isSheet && body.querySelector("[data-lk-grid]");
    if (grid) {
      grid.scrollLeft = current.scrollX || 0;
      grid.scrollTop = current.gridY || 0;
    }
    if (focusedSheet) globalThis.duomuSheetGrid.restoreSheetTabFocus(body, true);
    if (isSheet && current.cell) {
      const btn = body.querySelector(`[data-lk-cell="${C.esc(current.cell)}"]`);
      if (btn) btn.setAttribute("aria-pressed", "true");
      const cur = body.querySelector("[data-lk-current-cell]");
      if (cur) cur.textContent = current.cell;
    }
    revealBlock(current, body);
    onRender?.({ title: view.tabTitle(current), tab: current, body, subtitle: view.tabSubtitle(current) });
  }

  function revealBlock(tab, body) {
    // One-shot anchor: initialized from the share/location block and re-armed
    // by backToParent. The persistent blockId must not re-scroll on tab switch,
    // otherwise it would override the tab's own restored scroll position.
    const block = tab.pendingBlock;
    if (!block) return;
    tab.pendingBlock = null;
    const target = body.querySelector(`[data-lk-block="${cssEscape(block)}"]`) ||
      body.querySelector(`[data-lk-embed="${cssEscape(block)}"]`);
    if (target) scrollToTarget(target);
  }
  function scrollToTarget(target) {
    requestAnimationFrame(() => {
      const container = scrollEl;
      if (!target.isConnected || !container.contains(target)) return;
      const viewport = container.getBoundingClientRect();
      const callout = target.closest(".lk-callout");
      const start = callout && target.getBoundingClientRect().bottom - callout.getBoundingClientRect().top < viewport.height - 24
        ? callout : target;
      const top = start.getBoundingClientRect().top - viewport.top + container.scrollTop - 12;
      container.scrollTo({ top: Math.max(0, top), behavior: "auto" });
      target.setAttribute("data-lk-highlight", "true");
      setTimeout(() => target.removeAttribute("data-lk-highlight"), 2400);
    });
  }
  function cssEscape(value) {
    return globalThis.CSS?.escape ? CSS.escape(value) : String(value).replace(/["\\]/g, "\\$&");
  }

  function blockToChildKey(tab, blockId) {
    const child = (tab.response?.embedded_sheets || []).find((c) =>
      (c.location?.block_id || c.parent?.block_id) === blockId);
    return child ? C.childTabKey(child) : "";
  }

  function onPermInput(event) {
    const target = event.target;
    if (!target || !root?.contains?.(target)) return;
    if (target.hasAttribute?.("data-lk-perm-select")) {
      store.setPermDraft({ perm: target.value });
    } else if (target.hasAttribute?.("data-lk-perm-remark")) {
      store.setPermDraft({ remark: target.value });
    }
  }

  function onClick(event) {
    const hit = event.target.closest("[data-lk-tab],[data-lk-tab-x],[data-lk-cell],[data-lk-embed-open],[data-lk-source-jump],[data-lk-app],[data-lk-retry],[data-lk-media-retry],[data-lk-toc],[data-lk-sheet],[data-lk-perm-submit],[data-lk-perm-reapply],img[data-lk-media]");
    if (!hit || !root.contains(hit)) return;
    if (hit.hasAttribute("data-lk-media-retry")) { retryMedia(hit); return; }
    if (hit.hasAttribute("data-lk-media")) { openMediaLightbox(hit); return; }
    if (hit.hasAttribute("data-lk-sheet")) { store.openSheet(hit.getAttribute("data-lk-sheet")); return; }
    if (hit.hasAttribute("data-lk-toc")) {
      const target = root.querySelector(`[data-lk-body] .lk-doc [data-lk-block="${cssEscape(hit.getAttribute("data-lk-toc"))}"]`);
      if (target) scrollToTarget(target);
      return;
    }
    if (hit.hasAttribute("data-lk-tab-x")) {
      const key = hit.getAttribute("data-lk-tab-x");
      store.closeTab(key);
      return;
    }
    if (hit.hasAttribute("data-lk-tab")) { store.switchTo(hit.getAttribute("data-lk-tab")); return; }
    if (hit.hasAttribute("data-lk-cell")) {
      const cell = hit.getAttribute("data-lk-cell");
      if (event.target.closest?.("a[href]")) return;
      const body = hit.closest(".lk-sheet");
      if (!body.closest("[data-lk-embed]")) store.selectCell(cell);
      body.querySelectorAll("[data-lk-cell]").forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.lkCell === cell)));
      const cur = body.querySelector("[data-lk-current-cell]");
      if (cur) cur.textContent = cell;
      const val = hit.textContent.trim();
      const valEl = body.querySelector("[data-lk-cell-value]");
      if (valEl) valEl.textContent = val;
      return;
    }
    if (hit.hasAttribute("data-lk-embed-open")) {
      const tab = store.current();
      const block = hit.getAttribute("data-lk-embed-open");
      const key = blockToChildKey(tab, block);
      if (key) store.openChild(key);
      return;
    }
    if (hit.hasAttribute("data-lk-source-jump")) return goToSource();
    if (hit.hasAttribute("data-lk-retry")) return retry();
    if (hit.hasAttribute("data-lk-perm-submit")) return applyPermission();
    if (hit.hasAttribute("data-lk-perm-reapply")) {
      store.setPermState({ reapplying: true, error: "" });
      return;
    }
    if (hit.hasAttribute("data-lk-app")) return launcher.app(store.current() || errorLaunchTarget(store.snapshot().error));
  }

  function moveTabFocus(event) {
    const tabButton = event.target.closest?.("[data-lk-tab]");
    if (!tabButton || !["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return false;
    const keys = store.snapshot().keys;
    if (!keys.length) return false;
    event.preventDefault();
    const currentKey = tabButton.getAttribute("data-lk-tab");
    const index = Math.max(0, keys.indexOf(currentKey));
    const next = event.key === "Home" ? 0 : event.key === "End" ? keys.length - 1
      : (index + (event.key === "ArrowRight" ? 1 : -1) + keys.length) % keys.length;
    const key = keys[next];
    store.switchTo(key);
    root.querySelector(`[data-lk-tab="${cssEscape(key)}"]`)?.focus();
    return true;
  }

  function onKeydown(event) {
    if (!root || root.hidden || !root.isConnected) return;
    if (moveTabFocus(event)) return;
    const remarkInput = event.key === "Enter" && !event.isComposing && event.target.closest?.("[data-lk-perm-remark]");
    if (remarkInput && root.contains(remarkInput)) {
      event.preventDefault();
      applyPermission();
      return;
    }
    const cell = (event.key === "Enter" || event.key === " ") && event.target.matches?.("[data-lk-cell]") && event.target;
    if (cell && root.contains(cell)) {
      event.preventDefault();
      cell.click();
      return;
    }
    const media = (event.key === "Enter" || event.key === " ") && event.target.matches?.("img[data-lk-media]") && event.target;
    if (media && root.contains(media)) {
      event.preventDefault();
      openMediaLightbox(media);
      return;
    }
    if (event.key !== "Escape" || event.defaultPrevented) return;
    if (launcher?.isOpen()) return;
    if (document.querySelector("dialog[open]")) return; // let other layers handle
    const cur = store.current();
    if (cur?.parentKey && store.backToParent(cur.key)) {
      event.preventDefault();
      event.stopPropagation();
    }
    // Otherwise the file reader closes itself.
  }

  async function goToSource() {
    const tab = store.current();
    const src = tab?.source;
    const status = root.querySelector("[data-lk-source-status]");
    if (!src || src.kind !== "message") return;
    let result;
    try {
      result = await C.locateSourceMessage(src, {
        findLoaded: async (conv, id) => {
          const escId = cssEscape(id);
          for (const node of document.querySelectorAll(`.conv-card [data-msg-id="${escId}"]`)) {
            const card = node.closest(".conv-card");
            if (!card || card.closest("[hidden]")) continue;
            const cardConv = card.getAttribute("data-conv-id");
            if (conv && cardConv !== conv) continue;
            return node;
          }
          // App seam may open the conversation and resolve the mounted node.
          if (messageLocator) {
            const located = await messageLocator(conv, id);
            return located?.nodeType ? located : (located?.node || located?.element || null);
          }
          return null;
        },
        load: defaultLoadMessage,
      });
    } catch { result = { ok: false, reason: "unavailable" }; }
    if (result?.ok && result.node) {
      const node = result.node;
      node.scrollIntoView({ block: "center", behavior: "smooth" });
      node.setAttribute("data-lk-source-highlight", "true");
      setTimeout(() => node.removeAttribute("data-lk-source-highlight"), 2600);
      node.focus?.({ preventScroll: true });
      closeReader(false);
      return;
    }
    if (status) {
      status.textContent = result?.reason === "missing"
        ? tx("larkReader.sourceMissing", "找不到这条来源消息，可能已删除或不在当前会话。")
        : tx("larkReader.sourceUnavailable", "来源消息未加载或暂不可定位，请在飞书收件箱打开对应会话后重试。");
    }
  }

  function retry() {
    const request = store.snapshot().error?.request;
    if (!request) return Promise.resolve(null);
    ensureDom();
    return store.open(request);
  }

  async function applyPermission() {
    const snap = store.snapshot();
    const err = snap.error;
    if (!err || err.status !== 403 || !err.request?.body || err.permForm?.submitting) return null;
    const perm = err.permForm?.perm === "edit" ? "edit" : "view";
    const remark = String(err.permForm?.remark || "").trim();
    const gen = snap.generation;
    const key = err.key;
    store.setPermState({ submitting: true, error: "", perm, remark });
    const reqBody = { ...err.request.body, perm };
    delete reqBody.sheet;
    if (remark) reqBody.remark = remark;
    let res;
    try {
      res = await applyPermApi(reqBody, {});
    } catch (applyErr) {
      const cur = store.snapshot();
      if (cur.generation !== gen || cur.error?.key !== key) return null;
      store.setPermState({
        submitting: false,
        error: applyErr?.message || tx("larkReader.permApplyFailed", "权限申请发送失败，请稍后重试"),
      });
      return null;
    }
    const cur = store.snapshot();
    if (cur.generation !== gen || cur.error?.key !== key) return null;
    const applied = res?.applied && typeof res.applied === "object"
      ? res.applied
      : { perm, remark, applied_at: Math.floor(Date.now() / 1000) };
    store.setPermState({ applied });
    return applied;
  }

  function captureReturnTo(opener) {
    lastReturnTo = opener ? {
      el: opener,
      scrollEl: opener.closest?.(".conv-msgs, .task-panel, .task-delivery-body, .d-list, .viewer, .scroll, .conv-scroll, .inbox-detail, main") || null,
    } : lastReturnTo;
  }

  function closeReader(restoreFocus = true) {
    const back = lastReturnTo;
    clearPreviewBlobCache();
    store.closeReader();
    if (!restoreFocus) return;
    // Fill only the gap so the source button is fully visible; never scroll
    // when it is already in view.
    const el = back?.el, container = back?.scrollEl;
    if (el && el.isConnected && container) {
      const delta = C.returnScrollDelta(el.getBoundingClientRect(), container.getBoundingClientRect());
      if (delta) container.scrollTop += delta;
      el.focus?.({ preventScroll: true });
    } else if (el && el.isConnected) {
      el.focus?.({ preventScroll: true });
    }
    lastReturnTo = null;
  }

  const opener = (open) => (payload) => {
    ensureDom();
    captureReturnTo(payload.opener);
    return open(payload);
  };
  const openTask = opener(store.openTask);
  const openMessage = opener(store.openMessage);
  const openLink = opener(store.openLink);
  function openChild(key) { ensureDom(); return store.openChild(key); }
  function disable() { setEnabled(false); }
  // false until the extension list has been seen once; an empty task
  // artifact list only hides the reader, it does not report the state.
  let extensionKnown = false;
  function setEnabled(on) {
    const enabled = !!on;
    if (!enabled) clearPreviewBlobCache();
    if (store.isEnabled() !== enabled) {
      if (enabled) store.enable();
      else store.disable();
    }
    setInlineEnabled(enabled);
  }
  function applyExtensionState(extensions) {
    if (!Array.isArray(extensions)) return;
    const larkx = extensions.find((item) => item?.manifest?.id === "larkx");
    extensionKnown = true;
    setEnabled(!!larkx?.setting?.enabled);
  }
  function applyExternalArtifacts(list) {
    if (Array.isArray(list) && list.length === 0) {
      setEnabled(false);
      return "cleared";
    }
    return false;
  }
  function setMessageLocator(fn) { messageLocator = fn; }

  /* ── Feishu link entry points in rendered messages ─────────────────── */
  let inlineEnabled = false;
  const inlineListeners = new Set();
  const INVALID_PERCENT_ESCAPE_RE = /%(?![0-9a-f]{2})/i;
  const INVALID_RAW_URL_CHAR_RE = /[\\\x00-\x1f\x7f]/;

  function readableLarkHref(href) {
    if (!C.larkDocRef(href)) return "";
    try {
      const u = new URL(href);
      const rawQuery = u.search ? u.search.slice(1) : "";
      const rawFragment = u.hash ? u.hash.slice(1) : "";
      // Match server-side parseLarkArtifact (url.Parse + url.ParseQuery):
      // reject non-443 ports, double-dot hosts, overlong URLs, backslashes or
      // control chars, semicolons in raw query, and malformed percent escapes
      // in raw query or fragment.
      if ((u.port && u.port !== "443") || u.hostname.includes("..") || u.href.length > 4096) return "";
      if (INVALID_RAW_URL_CHAR_RE.test(u.href)) return "";
      if (rawQuery.includes(";") || INVALID_PERCENT_ESCAPE_RE.test(rawQuery)) return "";
      if (INVALID_PERCENT_ESCAPE_RE.test(rawFragment)) return "";
      return u.href;
    } catch { return ""; }
  }

  function setInlineEnabled(on) {
    const next = !!on;
    if (inlineEnabled === next) return;
    inlineEnabled = next;
    for (const fn of inlineListeners) fn(inlineEnabled);
    document.querySelectorAll(".lk-delivery").forEach((section) => { section.hidden = !inlineEnabled; });
  }

  function readableInlineAnchor(target) {
    // Clicking the card's external-link icon opens Feishu directly.
    if (target?.closest?.(".im-link-ext")) return null;
    const a = target?.closest?.("a[href]");
    if (!a) return null;
    // Card action buttons (e.g. "查看变更详情") keep their original action.
    if (a.matches?.(".im-action, .im-file-dl") || a.closest?.("button")) return null;
    if (!(a.matches?.(".im-link-card, .im-rich-link, .url") || a.closest?.(".im-content, .conv-bubble"))) return null;
    const conv = a.closest?.(".conv-card") || a.closest?.("[data-conv-id]");
    if (!conv?.getAttribute?.("data-conv-id")?.startsWith("larkx:")) return null;
    const href = readableLarkHref(a.href || a.getAttribute?.("href"));
    if (!href) return null;
    return { anchor: a, url: href };
  }

  function resolveMessageSource(el, explicitUrl = "", includeOpener = false) {
    const row = el.closest?.("[data-msg-id]");
    const messageId = row?.getAttribute?.("data-msg-id") || "";
    const card = el.closest?.(".conv-card") || el.closest?.("[data-conv-id]");
    const conv = card?.getAttribute?.("data-conv-id")
      || document.querySelector("#inbox-rows .inbox-row.sel")?.getAttribute("data-conv")
      || (history.state && history.state.inboxConv) || "";
    const url = explicitUrl || el.dataset?.larkUrl || el.href || el.getAttribute?.("href") || "";
    const proofs = row?.dataset?.kbReaderLinks;
    const archiveProof = proofs ? JSON.parse(proofs)[C.larkDocRef(url)?.canonical] : undefined;
    const cardTitle = el.querySelector?.(".im-link-title")?.textContent?.trim() || C.linkTitle?.(el.textContent) || "";
    const source = { conv: conv || "", messageId: messageId || "", url, archiveProof, lang: globalThis.DuomuI18n?.getLang?.() };
    if (cardTitle) source.title = cardTitle;
    if (includeOpener) source.opener = el;
    return source;
  }

  document.addEventListener("click", (event) => {
    if (!inlineEnabled || event.defaultPrevented || event.button !== 0 ||
      event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const hit = readableInlineAnchor(event.target);
    if (!hit) return;
    event.preventDefault();
    event.stopPropagation();
    const forwardDialog = hit.anchor.closest?.("dialog.im-forward-dialog[open]");
    const source = resolveMessageSource(hit.anchor, hit.url, !forwardDialog);
    forwardDialog?.close();
    openMessage(source);
  }, true);

  // Best-effort check through the existing inbox conversation API when the
  // row is not mounted. Bounded pagination; absence/unavailability is reported.
  async function defaultLoadMessage(conv, messageId) {
    if (!conv) return null;
    let before = "";
    for (let page = 0; page < 12; page++) {
      const q = new URLSearchParams({ id: conv });
      if (before) q.set("before", before);
      const res = await fetch("/api/inbox/conv?" + q.toString(), { credentials: "same-origin" });
      if (!res.ok) throw new Error("conv " + res.status);
      const data = await res.json();
      const hit = (data.msgs || []).find((m) => String(m.id) === String(messageId));
      if (hit) return hit;
      if (data.history_unavailable || data.history_connecting) {
        throw new Error("source history unavailable");
      }
      before = data.history?.next || "";
      if (!before) break;
    }
    // A cursor left after the bounded walk means the source was not fully
    // searched; that is different from a completed search with no match.
    if (before) throw new Error("source history page limit reached");
    return null;
  }

  globalThis.duomuLarkReader = {
    configure, openTask, openMessage, openLink, openChild, close: closeReader, disable,
    extensionKnown: () => extensionKnown,
    // Whether Feishu links should open here now (larkx confirmed on).
    readable: () => inlineEnabled,
    onReadableChange: (fn) => { inlineListeners.add(fn); return () => inlineListeners.delete(fn); },
    applyExternalArtifacts, applyExtensionState, setMessageLocator, setInlineEnabled,
    state: () => store.snapshot(), _store: store,
  };
})();
