/* Feishu artifact reader DOM controller. The state machine and all pure
 * rendering live in collieLarkCore; this module only mounts the surface and
 * translates events into store calls. Loaded after app-lark-artifact-core.js. */
(() => {
  "use strict";
  const C = globalThis.collieLarkCore;
  if (!C) return;
  const svg = (name) => globalThis.collieIcons?.svg?.(name) || "";
  const tx = (key, zh, vars) => globalThis.CollieI18n
    ? globalThis.CollieI18n.t(key, vars, zh)
    : vars ? zh.replace(/\{(\w+)\}/g, (_, m) => vars[m] ?? "") : zh;

  const READ_ENDPOINT = "/api/super/lark-artifact/read";
  const MOBILE_QUERY = "(max-width: 760px), (max-height: 500px) and (pointer: coarse)";
  const view = globalThis.collieLarkView?.createLarkView({ tx, svg });
  const createLauncher = globalThis.collieLarkLauncher?.create;
  if (!view || !createLauncher) return;

  function defaultRequest(body, opts = {}) {
    return fetch(READ_ENDPOINT, {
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
        throw Object.assign(new Error(data.error || res.statusText || "read failed"), { status: res.status });
      }
      return data;
    });
  }

  const store = C.createStore({
    request: (body, opts) => api(body, opts),
    readView: () => {
      const grid = root?.querySelector("[data-lk-grid]");
      return { scrollY: scrollEl?.scrollTop || 0, scrollX: grid?.scrollLeft || 0, gridY: grid?.scrollTop || 0 };
    },
  });
  let api = defaultRequest;
  let messageLocator = null; // (conv, messageId) => {el}|null|Promise
  let narrow = () => {
    try { return globalThis.matchMedia?.(MOBILE_QUERY).matches; } catch { return false; }
  };
  let root, scrollEl, launcher, lastReturnTo = null;
  let onVisibility = null, renderedVisible = false;

  function configure(deps = {}) {
    if (typeof deps.api === "function") api = deps.api;
    if (typeof deps.locateMessage === "function") messageLocator = deps.locateMessage;
    if (typeof deps.narrow === "function") narrow = deps.narrow;
    if (typeof deps.onVisibility === "function") onVisibility = deps.onVisibility;
  }

  function ensureDom() {
    if (root) return;
    root = document.createElement("section");
    root.className = "lk-reader";
    root.id = "lark-artifact-reader";
    root.setAttribute("role", "dialog");
    root.setAttribute("aria-modal", "false");
    root.setAttribute("aria-label", tx("larkReader.title", "飞书阅读器"));
    root.hidden = true;
    root.innerHTML = `
      <header class="lk-head">
        <button type="button" class="btn ghost lk-back" data-lk-back>${svg("undo-2")}<span data-lk-back-label>${tx("larkReader.back", "返回")}</span></button>
        <div class="lk-title"><strong data-lk-title></strong><small data-lk-subtitle></small></div>
        <button type="button" class="icon-btn lk-close" data-lk-close aria-label="${C.esc(tx("larkReader.close", "关闭"))}">${svg("x")}</button>
      </header>
      <nav class="lk-tabs" data-lk-tabs role="tablist" aria-label="${C.esc(tx("larkReader.tabs", "阅读标签"))}" hidden></nav>
      <div class="lk-scroll" data-lk-scroll tabindex="-1">
        <div class="lk-inner" data-lk-body></div>
      </div>
      <footer class="lk-actions">
        <button type="button" class="btn primary" data-lk-app>${svg("smartphone")}<span>${tx("larkReader.openApp", "在飞书 APP 中打开")}</span></button>
        <button type="button" class="btn" data-lk-web>${svg("external-link")}<span>${tx("larkReader.openBrowser", "在浏览器中打开")}</span></button>
      </footer>`;
    document.body.appendChild(root);
    scrollEl = root.querySelector("[data-lk-scroll]");
    launcher = createLauncher({ tx, narrow: () => narrow() });

    root.addEventListener("click", onClick);
    root.addEventListener("scroll", onScroll, true);
    scrollEl.addEventListener("scroll", () => store.rememberView({ scrollY: scrollEl.scrollTop }), { passive: true });
    document.addEventListener("keydown", onKeydown);
    store.subscribe(render);
  }

  function onScroll(event) {
    const grid = event.target.closest?.(".lk-grid-scroll");
    if (grid) store.rememberView({ scrollX: grid.scrollLeft, gridY: grid.scrollTop });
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
    tabsNav.hidden = state.keys.length === 0;
    tabsNav.innerHTML = view.tabsHTML(state);
    const backLabel = root.querySelector("[data-lk-back-label]");
    const current = store.current();
    const isChild = !!current?.parentKey;
    backLabel.textContent = isChild ? tx("larkReader.backToDoc", "返回文档") : tx("larkReader.back", "返回");

    const body = root.querySelector("[data-lk-body]");
    const titleEl = root.querySelector("[data-lk-title]");
    const subEl = root.querySelector("[data-lk-subtitle]");

    if (!current) {
      titleEl.textContent = tx("larkReader.title", "飞书阅读器");
      subEl.textContent = "";
      body.innerHTML = state.error ? view.errorHTML(state)
        : `<div class="lk-loading" role="status">${svg("loader-circle")}<span>${C.esc(tx("larkReader.loading", "正在读取飞书内容…"))}</span></div>`;
      return;
    }

    titleEl.textContent = view.tabTitle(current);
    subEl.textContent = view.kindLabel(current) + (current.response?.location?.sheet_title ? ` · ${current.response.location.sheet_title}` : "");
    const isSheet = current.format === "csv" || current.kind === "sheet";
    const loadError = state.error && state.error.key !== current.key ? view.errorHTML(state, true) : "";
    body.innerHTML = loadError + (isSheet ? view.sheetHTML(current) : view.docHTML(current)) + view.sourceBox(current);

    // Restore per-tab scroll / cell after the new tree is attached.
    scrollEl.scrollTop = current.scrollY || 0;
    const grid = body.querySelector("[data-lk-grid]");
    if (grid) {
      grid.scrollLeft = current.scrollX || 0;
      grid.scrollTop = current.gridY || 0;
    }
    if (isSheet && current.cell) {
      const btn = body.querySelector(`[data-lk-cell="${C.esc(current.cell)}"]`);
      if (btn) btn.setAttribute("aria-pressed", "true");
      const cur = body.querySelector("[data-lk-current-cell]");
      if (cur) cur.textContent = current.cell;
    }
    revealBlock(current, body);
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
    if (!target) return;
    requestAnimationFrame(() => {
      const container = scrollEl;
      const top = target.getBoundingClientRect().top - container.getBoundingClientRect().top + container.scrollTop - 12;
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

  function onClick(event) {
    const hit = event.target.closest("[data-lk-close],[data-lk-back],[data-lk-tab],[data-lk-tab-x],[data-lk-cell],[data-lk-embed-open],[data-lk-source-jump],[data-lk-app],[data-lk-web],[data-lk-retry]");
    if (!hit || !root.contains(hit)) return;
    if (hit.hasAttribute("data-lk-close")) return closeReader();
    if (hit.hasAttribute("data-lk-back")) {
      const cur = store.current();
      if (cur?.parentKey && store.backToParent(cur.key)) return;
      return closeReader();
    }
    if (hit.hasAttribute("data-lk-tab-x")) {
      const key = hit.getAttribute("data-lk-tab-x");
      store.closeTab(key);
      return;
    }
    if (hit.hasAttribute("data-lk-tab")) { store.switchTo(hit.getAttribute("data-lk-tab")); return; }
    if (hit.hasAttribute("data-lk-cell")) {
      const cell = hit.getAttribute("data-lk-cell");
      store.selectCell(cell);
      const body = root.querySelector("[data-lk-body]");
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
    if (hit.hasAttribute("data-lk-app")) return launcher.app(store.current());
    if (hit.hasAttribute("data-lk-web")) return launcher.browser(store.current());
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
    if (!root || root.hidden) return;
    if (moveTabFocus(event)) return;
    if (event.key !== "Escape") return;
    if (launcher?.isOpen()) return;
    if (document.querySelector("dialog[open]")) return; // let other layers handle
    event.stopPropagation();
    const cur = store.current();
    if (cur?.parentKey && store.backToParent(cur.key)) return;
    closeReader();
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
          const node = document.querySelector(`[data-msg-id="${cssEscape(id)}"]`);
          if (node) {
            const cardConv = node.closest(".conv-card")?.getAttribute("data-conv-id");
            if (conv && cardConv && cardConv !== conv) return null;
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
  const openEntry = opener(store.openEntry);
  function openChild(key) { ensureDom(); return store.openChild(key); }
  function close() { return closeReader(); }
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
  // Only the shapes the server reads: one kind segment plus one token.
  const READABLE_PATH = /^\/(?:docx|sheets|wiki)\/[A-Za-z0-9_-]{1,128}$/i;
  // The inbox always renders inside #auto-body, also when the workbench hosts it.
  const inboxHost = document.querySelector("#auto-body");
  let inlineEnabled = false;
  let enhanceQueued = false;
  const enhancedAnchors = new WeakSet();

  function readableLarkHref(href) {
    if (!C.isLarkURL(href)) return "";
    try {
      const u = new URL(href);
      return READABLE_PATH.test(u.pathname) ? u.href : "";
    } catch { return ""; }
  }

  function enhanceInline(root) {
    if (!inlineEnabled) return;
    const scope = root || document.querySelector("#inbox-detail");
    if (!scope) return;
    const anchors = scope.querySelectorAll("a.im-rich-link[href], a.im-link-card[href], a.url[href], .im-content a[href]");
    anchors.forEach((a) => {
      if (enhancedAnchors.has(a) || a.dataset.larkEnhanced === "1") return;
      // The server verifies the source message only in Feishu (larkx) conversations.
      if (!a.closest(".conv-card")?.getAttribute("data-conv-id")?.startsWith("larkx:")) return;
      const href = readableLarkHref(a.href || a.getAttribute("href"));
      if (!href) return;
      enhancedAnchors.add(a);
      a.dataset.larkEnhanced = "1";
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "lk-read-inline";
      btn.dataset.larkRead = "1";
      btn.dataset.larkUrl = href;
      btn.textContent = tx("deliv.larkRead", "阅读正文");
      a.insertAdjacentElement("afterend", btn);
    });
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
    document.querySelectorAll(".lk-delivery").forEach((section) => { section.hidden = !inlineEnabled; });
    if (!inlineEnabled) {
      document.querySelectorAll(".lk-read-inline").forEach((b) => b.remove());
      document.querySelectorAll('[data-lark-enhanced="1"]').forEach((a) => {
        delete a.dataset.larkEnhanced;
        enhancedAnchors.delete(a);
      });
    } else scheduleEnhance();
  }

  /* ── Feishu attachments and links in Collie's own chat entries ──────── */
  // Main chat (and other chat threads) plus the run pane beside it.
  const CHAT_SURFACES = "#super-thread, #run-thread";
  function chatEntrySource(a) {
    if (!a.closest(CHAT_SURFACES)) return null;
    const entry = a.closest(".msg.assistant[data-id]")?.getAttribute("data-id") || "";
    // The hub matches the URL exactly as Collie stored it.
    const url = a.dataset.larkUrl || a.getAttribute("href") || "";
    return entry && readableLarkHref(url) ? { entry, url } : null;
  }
  document.addEventListener("click", (event) => {
    if (!inlineEnabled || event.defaultPrevented || event.button !== 0 ||
      event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const a = event.target.closest?.("a[href]");
    const source = a && chatEntrySource(a);
    if (!source) return; // larkx off or not readable: the link opens Feishu
    event.preventDefault();
    event.stopPropagation();
    openEntry({ ...source, kind: a.dataset.larkKind || "", opener: a });
  }, true);

  function resolveMessageSource(btn) {
    const row = btn.closest("[data-msg-id]");
    const messageId = row?.getAttribute("data-msg-id") || "";
    const card = btn.closest(".conv-card");
    const conv = card?.getAttribute("data-conv-id")
      || document.querySelector("#inbox-rows .inbox-row.sel")?.getAttribute("data-conv")
      || (history.state && history.state.inboxConv) || "";
    return { conv: conv || "", messageId: messageId || "", url: btn.dataset.larkUrl || "" };
  }

  document.addEventListener("click", (event) => {
    const btn = event.target.closest?.("[data-lark-read]");
    if (!btn) return;
    event.preventDefault();
    event.stopPropagation();
    const source = resolveMessageSource(btn);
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

  globalThis.collieLarkReader = {
    configure, openTask, openMessage, openEntry, openChild, close, disable,
    extensionKnown: () => extensionKnown,
    applyExternalArtifacts, applyExtensionState, setMessageLocator, enhanceInline, setInlineEnabled,
    state: () => store.snapshot(), _store: store,
  };
})();
