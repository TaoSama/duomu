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
  const MOBILE_QUERY = "(max-width: 760px), (max-height: 500px) and (pointer: coarse)";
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

  const store = C.createStore({
    request: (body, opts) => api(body, opts),
    readView: () => {
      const grid = root?.querySelector(".lk-inner > .lk-sheet [data-lk-grid]");
      return { scrollY: scrollEl?.scrollTop || 0, scrollX: grid?.scrollLeft || 0, gridY: grid?.scrollTop || 0 };
    },
  });
  let api = defaultRequest;
  let applyPermApi = defaultApplyPerm;
  let messageLocator = null; // (conv, messageId) => {el}|null|Promise
  let narrow = () => {
    try { return globalThis.matchMedia?.(MOBILE_QUERY).matches; } catch { return false; }
  };
  let root, scrollEl, launcher, lastReturnTo = null;
  let onVisibility = null, onRender = null, renderedVisible = false;

  function configure(deps = {}) {
    if (typeof deps.api === "function") api = deps.api;
    if (typeof deps.applyPerm === "function") applyPermApi = deps.applyPerm;
    if (typeof deps.locateMessage === "function") messageLocator = deps.locateMessage;
    if (typeof deps.narrow === "function") narrow = deps.narrow;
    if (typeof deps.onVisibility === "function") onVisibility = deps.onVisibility;
    // The host shows the title in its own header and quotes from the body.
    if (typeof deps.onRender === "function") onRender = deps.onRender;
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
    root.addEventListener("input", onPermInput);
    root.addEventListener("change", onPermInput);
    root.addEventListener("scroll", onScroll, true);
    // Capture: image errors do not bubble.
    root.addEventListener("error", onMediaError, true);
    scrollEl.addEventListener("scroll", () => store.rememberView({ scrollY: scrollEl.scrollTop }), { passive: true });
    // Capture: a sheet opened from a document steps back before the hosting
    // reader's own Escape closes the whole panel.
    document.addEventListener("keydown", onKeydown, true);
    store.subscribe(render);
  }

  // An image or whiteboard Feishu would not hand over (expired grant, offline
  // computer, failed download) falls back to Feishu's grey block.
  function onMediaError(event) {
    const img = event.target;
    if (!img?.matches?.("img[data-lk-media]")) return;
    const fig = img.closest("figure");
    const fallback = fig?.querySelector("template[data-lk-fallback]");
    if (fallback) fig.replaceWith(fallback.content.cloneNode(true));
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
    if (!state.visible) return;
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
    if (!isSheet) {
      C.mountHTMLBlocks(body);
      lookup?.fill();
    }

    // Restore per-tab scroll / cell after the new tree is attached.
    scrollEl.scrollTop = current.scrollY || 0;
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
    const hit = event.target.closest("[data-lk-tab],[data-lk-tab-x],[data-lk-cell],[data-lk-embed-open],[data-lk-source-jump],[data-lk-app],[data-lk-retry],[data-lk-toc],[data-lk-sheet],[data-lk-perm-submit],[data-lk-perm-reapply]");
    if (!hit || !root.contains(hit)) return;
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
  function close(restoreFocus = true) { return closeReader(restoreFocus); }
  function disable() { setEnabled(false); }
  // false until the extension list has been seen once; an empty task
  // artifact list only hides the reader, it does not report the state.
  let extensionKnown = false;
  function setEnabled(on) {
    const enabled = !!on;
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

  /* ── inline entry points next to Feishu links in rendered messages ─── */
  // The inbox always renders inside #auto-body, also when the workbench hosts it.
  const inboxHost = document.querySelector("#auto-body");
  let inlineEnabled = false;
  const inlineListeners = new Set();
  let enhanceQueued = false;
  const enhancedAnchors = new WeakSet();
  const INLINE_READ_LABEL = "deliv.larkRead";
  const LARK_DOMAIN_SUFFIX_RE = /\.(feishu\.cn|larkoffice\.com|larksuite\.com)$/i;
  const LARK_TRACKING_PARAM_RE = /^(?:utm_.*|from|fromscene|from_scene|doc_from|docfrom|lk_jump_to_browser|lk_mobile_jump_to_browser)$/i;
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
      // in raw query or fragment before ignoring tracking parameters.
      if ((u.port && u.port !== "443") || u.hostname.includes("..") || u.href.length > 4096) return "";
      if (INVALID_RAW_URL_CHAR_RE.test(u.href)) return "";
      if (rawQuery.includes(";") || INVALID_PERCENT_ESCAPE_RE.test(rawQuery)) return "";
      if (INVALID_PERCENT_ESCAPE_RE.test(rawFragment)) return "";
      return u.href;
    } catch { return ""; }
  }

  function decodeLarkFragment(hash) {
    const raw = hash ? hash.slice(1) : "";
    if (!raw) return "";
    try {
      return decodeURIComponent(raw);
    } catch {
      return raw.replace(/%[0-9a-f]{2}/gi, (m) => m.toUpperCase());
    }
  }

  // Structured target identity shared by cards and inline links within a
  // message: preserves host/path identity, all non-tracking query parameters
  // (sheet, range, table, view, ...), same-key value order (matching Go
  // url.ParseQuery().Get), and decoded fragment as separate fields while
  // ignoring tracking params and normalizing parameter order / encoding.
  function larkTargetKey(href) {
    const ref = C.larkDocRef(href);
    if (!ref) return "";
    try {
      const u = new URL(href);
      const canon = new URL(ref.canonical);
      const docId = canon.hostname.toLowerCase().replace(LARK_DOMAIN_SUFFIX_RE, ".feishu") + canon.pathname;
      const params = [];
      for (const [k, v] of u.searchParams) {
        if (LARK_TRACKING_PARAM_RE.test(k)) continue;
        params.push([k, v]);
      }
      params.sort((a, b) => (a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0));
      const fragment = decodeLarkFragment(u.hash);
      return JSON.stringify([docId, params, fragment]);
    } catch { return ref.canonical; }
  }

  function messageContainer(a) {
    return a.closest?.(".im-forward-entry")
      || a.closest?.("[data-msg-id]")
      || a.closest?.(".kb-document-card")
      || a.closest?.(".im-content")
      || null;
  }

  function removeAdjacentInlineRead(a) {
    const next = a.nextElementSibling;
    if (next?.matches?.(".lk-read-inline")) next.remove();
    if (a.dataset?.larkEnhanced) delete a.dataset.larkEnhanced;
    enhancedAnchors.delete(a);
  }

  function enhanceInline(root) {
    if (!inlineEnabled) return;
    const scopes = root ? [root] : [
      document.querySelector("#inbox-detail"),
      ...document.querySelectorAll(".kb-material-msgs, .kb-document-card"),
    ];
    const anchors = scopes.flatMap((scope) =>
      Array.from(scope?.querySelectorAll("a.im-rich-link[href], a.im-link-card[href], a.url[href], .im-content a[href]") || []));
    const cardTargets = new Map();
    const inlineTargets = new Map();
    const candidates = [];

    for (const a of anchors) {
      const conv = a.closest?.(".conv-card") || a.closest?.("[data-conv-id]");
      if (!conv?.getAttribute?.("data-conv-id")?.startsWith("larkx:")) continue;
      const href = readableLarkHref(a.href || a.getAttribute?.("href"));
      if (!href) continue;
      const targetKey = larkTargetKey(href);
      const isCard = !!a.matches?.(".im-link-card");
      const container = messageContainer(a);
      if (isCard && container && targetKey) {
        let targets = cardTargets.get(container);
        if (!targets) { targets = new Set(); cardTargets.set(container, targets); }
        targets.add(targetKey);
      }
      candidates.push({ a, href, targetKey, isCard, container });
    }

    for (const { a, href, targetKey, isCard, container } of candidates) {
      if (isCard) {
        if (enhancedAnchors.has(a) || a.dataset.larkEnhanced === "1") continue;
        enhancedAnchors.add(a);
        a.dataset.larkEnhanced = "1";
        const label = tx(INLINE_READ_LABEL, "阅读正文");
        const btn = document.createElement("button");
        btn.type = "button";
        btn.dataset.larkRead = "1";
        btn.dataset.larkUrl = href;
        const card = document.createElement("span");
        card.className = "lk-read-card";
        btn.className = "lk-read-card-button";
        btn.title = label;
        btn.setAttribute("aria-label", label);
        btn.setAttribute("data-i18n-title", INLINE_READ_LABEL);
        btn.setAttribute("data-i18n-aria", INLINE_READ_LABEL);
        btn.innerHTML = svg("book-open");
        a.replaceWith(card);
        card.append(a, btn);
        continue;
      }

      if (a.closest?.("button")?.tagName === "BUTTON") {
        removeAdjacentInlineRead(a);
        continue;
      }

      const coveredByCard = !!(container && targetKey && cardTargets.get(container)?.has(targetKey));
      const seenTargets = container ? inlineTargets.get(container) : null;
      const alreadyHasInline = !!(seenTargets && targetKey && seenTargets.has(targetKey));

      if (coveredByCard || alreadyHasInline) {
        removeAdjacentInlineRead(a);
        continue;
      }

      if (container && targetKey) {
        let targets = inlineTargets.get(container);
        if (!targets) { targets = new Set(); inlineTargets.set(container, targets); }
        targets.add(targetKey);
      }

      if (enhancedAnchors.has(a) || a.dataset.larkEnhanced === "1") continue;
      enhancedAnchors.add(a);
      a.dataset.larkEnhanced = "1";
      const label = tx(INLINE_READ_LABEL, "阅读正文");
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "lk-read-inline";
      btn.dataset.larkRead = "1";
      btn.dataset.larkUrl = href;
      btn.setAttribute("data-i18n", INLINE_READ_LABEL);
      btn.textContent = label;
      a.insertAdjacentElement("afterend", btn);
    }
  }
  function scheduleEnhance() {
    if (enhanceQueued) return;
    enhanceQueued = true;
    const run = () => { enhanceQueued = false; enhanceInline(); };
    if (globalThis.requestAnimationFrame) requestAnimationFrame(run);
    else setTimeout(run, 60);
  }
  function setInlineEnabled(on) {
    const next = !!on;
    if (inlineEnabled === next) return;
    inlineEnabled = next;
    for (const fn of inlineListeners) fn(inlineEnabled);
    document.querySelectorAll(".lk-delivery").forEach((section) => { section.hidden = !inlineEnabled; });
    if (!inlineEnabled) {
      document.querySelectorAll(".lk-read-inline").forEach((b) => b.remove());
      document.querySelectorAll(".lk-read-card").forEach((card) => {
        const link = card.querySelector("a.im-link-card");
        if (link) card.replaceWith(link);
        else card.remove();
      });
      document.querySelectorAll('[data-lark-enhanced="1"]').forEach((a) => {
        delete a.dataset.larkEnhanced;
        enhancedAnchors.delete(a);
      });
    } else scheduleEnhance();
  }

  function resolveMessageSource(btn) {
    const row = btn.closest("[data-msg-id]");
    const messageId = row?.getAttribute("data-msg-id") || "";
    const card = btn.closest(".conv-card") || btn.closest("[data-conv-id]");
    const conv = card?.getAttribute("data-conv-id")
      || document.querySelector("#inbox-rows .inbox-row.sel")?.getAttribute("data-conv")
      || (history.state && history.state.inboxConv) || "";
    const url = btn.dataset.larkUrl || "";
    const proofs = row?.dataset.kbReaderLinks;
    const archiveProof = proofs ? JSON.parse(proofs)[C.larkDocRef(url)?.canonical] : undefined;
    return { conv: conv || "", messageId: messageId || "", url, archiveProof, lang: globalThis.DuomuI18n?.getLang?.() };
  }

  document.addEventListener("click", (event) => {
    const btn = event.target.closest?.("[data-lark-read]");
    if (!btn) return;
    event.preventDefault();
    event.stopPropagation();
    const source = resolveMessageSource(btn);
    btn.closest("dialog.im-forward-dialog[open]")?.close();
    openMessage(source);
  }, true);

  if (inboxHost) {
    enhanceInline();
    const observer = new MutationObserver(scheduleEnhance);
    observer.observe(inboxHost, { childList: true, subtree: true });
  }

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
    configure, openTask, openMessage, openLink, openChild, close, disable,
    extensionKnown: () => extensionKnown,
    // Whether Feishu links should open here now (larkx confirmed on).
    readable: () => inlineEnabled,
    onReadableChange: (fn) => { inlineListeners.add(fn); return () => inlineListeners.delete(fn); },
    applyExternalArtifacts, applyExtensionState, setMessageLocator, enhanceInline, setInlineEnabled,
    state: () => store.snapshot(), _store: store,
  };
})();
