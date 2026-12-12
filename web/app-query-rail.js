collieApp.register(function* (shared) {
  "use strict";
  yield {
    get captureQueryRails() { return captureQueryRails; },
    get restoreQueryRails() { return restoreQueryRails; },
  };

  const controllers = new Map();

  const model = shared.threadRailModel;
  const $ = (s, el) => (0, shared.$)(s, el), tx = (key, fallback, vars) => shared.tx(key, fallback, vars);
  const esc = shared.esc, ico = shared.ico;
  const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;

  function createController(kind, viewID, threadID) {
    const view = $(viewID), thread = $(threadID), header = view?.querySelector(".d-head");
    if (!view || !thread || !header) return;
    const state = {
      items: [], indexed: [], key: "", opening: null, generation: "",
      attempted: false, loaded: false, loading: null, failed: false,
      active: 0, selected: null, panelOpen: false, showAll: false, renderSig: "", jumping: false, pendingRestore: null,
    };
    const prefix = kind === "pane" ? "pane" : "ext";
    const rail = Object.assign(document.createElement("nav"), { className: "thread-rail", id: `${prefix}-rail` });
    rail.setAttribute("aria-label", tx("rail.nav", "对话导航"));
    rail.innerHTML = `<div class="tr-dots"></div><div class="tr-tip" hidden></div>`;
    const dots = rail.querySelector(".tr-dots"), tip = rail.querySelector(".tr-tip");
    const queryButton = Object.assign(document.createElement("button"), { className: "icon-btn query-jump-btn", id: `${prefix}-query-jump-btn`, type: "button", hidden: true });
    const queryLabel = tx("rail.queryNav", "提问导航");
    queryButton.setAttribute("aria-label", queryLabel); queryButton.title = queryLabel; queryButton.setAttribute("aria-expanded", "false");
    queryButton.setAttribute("aria-controls", `${prefix}-query-jump-panel`); queryButton.innerHTML = ico("list-checks");
    const panel = Object.assign(document.createElement("div"), { className: "query-jump-panel", id: `${prefix}-query-jump-panel`, hidden: true });
    const before = header.querySelector(".menu-wrap, #x-mode-seg, .cwd-tip");
    if (before?.parentElement === header && typeof header.insertBefore === "function") header.insertBefore(queryButton, before);
    else header.append(queryButton);
    header.append(panel); view.append(rail);
    const jumpAnchor = Object.assign(document.createElement("div"), { className: "session-jump-anchor" });
    const jumpButton = Object.assign(document.createElement("button"), { className: "super-jump session-jump", id: `${prefix}-jump`, type: "button", hidden: true });
    jumpButton.setAttribute("aria-label", tx("pane.jumpLatest", "回到最新")); jumpButton.title = tx("pane.jumpLatest", "回到最新"); jumpButton.innerHTML = ico("arrow-down");
    jumpAnchor.append(jumpButton); (kind === "ext" && thread.parentElement ? thread.parentElement : thread).after(jumpAnchor);
    const scroller = () => (0, shared.viewScroller)(kind);
    let tipTimer = 0, refreshRAF = 0, syncRAF = 0;
    const currentKey = () => (0, shared.routeKeyFor)(kind, kind === "pane" ? shared.current : shared.extCur);
    const active = () => {
      if (shared.view !== kind || view.hidden) return false;
      if (kind === "pane") return (0, shared.curMode)() === "chat";
      return $("#x-tail")?.hidden !== false && $("#x-mode-seg [data-x-mode=\"screen\"]")?.getAttribute("aria-selected") !== "true";
    };
    const sameQuery = (preview, indexed) => {
      const text = model.clean(indexed);
      if (preview === text) return true;
      return text.endsWith("…") && preview.startsWith(text.slice(0, -1).trimEnd());
    };
    function replyOf(msg) {
      let reply = "", sib = msg.nextElementSibling;
      while (sib) {
        const nextUser = sib.classList.contains("user") && sib.classList.contains("msg") ? sib : sib.querySelector(".msg.user");
        if (nextUser) break;
        const assistant = sib.classList.contains("assistant") ? sib : sib.querySelector(".msg.assistant");
        if (assistant) reply = model.clean(assistant.textContent);
        sib = sib.nextElementSibling;
      }
      return reply;
    }
    function mountedItems() {
      const msgs = [...thread.querySelectorAll(".msg.user")], used = new Set(), out = [];
      for (const msg of msgs) {
        const preview = model.clean(msg.textContent); if (!preview) continue;
        const query = state.indexed.find((q) => !used.has(q) && sameQuery(preview, q.text));
        if (query) used.add(query);
        out.push({ at: query?.at ?? null, query, target: msg, flash: msg, preview, earlier: false });
      }
      return out;
    }
    function resetIndex() {
      state.loading?.abort.abort(); state.indexed = []; state.attempted = false; state.loaded = false; state.loading = null; state.failed = false; state.showAll = false;
    }
    function refresh() {
      const key = currentKey(), opening = thread._earlier, generation = thread._generation || "";
      if (state.key !== key || state.opening !== opening || (state.generation && generation && state.generation !== generation)) resetIndex();
      state.key = key; state.opening = opening; state.generation = generation;
      const items = model.sessionItems(state.indexed, mountedItems(), (0, shared.earlierCursor)(thread));
      const sig = JSON.stringify([active(), document.documentElement.lang, items.map((it) => [it.at, it.preview, it.earlier])]);
      state.items = items;
      const restoring = !!state.pendingRestore;
      const pending = state.pendingRestore;
      if (pending) {
        state.pendingRestore = null;
        state.panelOpen = !!pending.panelOpen;
        state.showAll = !!pending.showAll;
        const wanted = pending.selectedPreview || pending.activePreview;
        const found = wanted ? items.find((it) => it.preview === wanted) : null;
        if (found) state.selected = found.query || found.target;
        if (state.panelOpen) {
          panel.hidden = false;
          queryButton.setAttribute("aria-expanded", "true");
          renderPanel();
          panel.scrollTop = pending.panelScrollTop || 0;
        }
      }
      if (sig !== state.renderSig) {
        const focused = dots.contains(document.activeElement) ? document.activeElement?.getAttribute("aria-label") : "";
        state.renderSig = sig;
        const parts = []; let separated = false;
        items.forEach((it, idx) => {
          if (!it.earlier && !separated && items.some((x) => x.earlier)) { parts.push(`<span class="tr-sep-hist" aria-hidden="true"></span>`); separated = true; }
          parts.push(`<button type="button" class="tr-dot${it.earlier ? " is-earlier" : ""}" data-query-idx="${idx}" aria-label="${esc(it.preview)}"><span class="tr-pip"></span></button>`);
        });
        dots.innerHTML = parts.join("");
        if (focused) [...dots.querySelectorAll(".tr-dot")].find((b) => b.getAttribute("aria-label") === focused)?.focus({ preventScroll: true });
      }
      rail.hidden = !active() || items.length < 2;
      queryButton.hidden = !active() || (items.length < 2 && (0, shared.earlierCursor)(thread) <= 0);
      if (!active()) closePanel();
      syncActive(restoring);
      if (state.panelOpen) renderPanel();
    }
    function syncActive(preserveSelected = false) {
      const s = scroller();
      if (!s) return;
      const gap = s.scrollHeight - s.scrollTop - s.clientHeight;
      jumpButton.hidden = !active() || gap <= 80;
      if (!state.items.length) return;
      const rect = s.getBoundingClientRect(), atBottom = gap <= 24;
      const shown = model.visibleIndexes(state.items, { top: rect.top, bottom: rect.bottom, threadBottom: thread.getBoundingClientRect().bottom }, atBottom);
      if (!preserveSelected && state.selected && !state.items.some((it, i) => shown.has(i) && (it.query === state.selected || it.target === state.selected))) state.selected = null;
      let best = state.items.findIndex((it) => it.target); if (best < 0) best = 0;
      const anchor = rect.top + rect.height * .34;
      state.items.forEach((it, i) => { const top = it.target?.getBoundingClientRect?.().top; if (top != null && top <= anchor) best = i; });
      if (atBottom) for (let i = state.items.length - 1; i >= 0; i--) if (state.items[i].target) { best = i; break; }
      state.active = best;
      dots.querySelectorAll(".tr-dot").forEach((btn) => {
        const idx = Number(btn.dataset.queryIdx), it = state.items[idx];
        btn.classList.toggle("is-visible", shown.has(idx)); btn.classList.toggle("is-selected", !!it && (it.query === state.selected || it.target === state.selected));
      });
    }
    const scheduleSync = () => { if (!syncRAF) syncRAF = requestAnimationFrame(() => { syncRAF = 0; syncActive(); }); };
    const scheduleRefresh = () => { if (!refreshRAF) refreshRAF = requestAnimationFrame(() => { refreshRAF = 0; refresh(); }); };

    async function startPrefetch(force = false) {
      if (!active() || state.loaded || state.loading || (state.attempted && !force)) return;
      const opening = thread._earlier, cursor = (0, shared.earlierCursor)(thread);
      if (!opening?.url) return;
      state.attempted = true; state.failed = false;
      if (!cursor) { state.loaded = true; refresh(); return; }
      const key = state.key, generation = thread._generation || "", abort = new AbortController();
      const job = { abort, promise: null }; state.loading = job;
      job.promise = (async () => {
        try {
          let url = opening.url(cursor) + "&queries=1";
          if (generation) url += "&generation=" + encodeURIComponent(generation);
          const response = await (0, shared.api)(url, { signal: abort.signal });
          if (state.key !== key || state.opening !== opening || abort.signal.aborted) return;
          if (generation && response.generation && response.generation !== generation) {
            state.indexed = []; state.failed = true; return;
          }
          state.indexed = model.queryIndex(response, (row) => !!window.collieWorkerInstructions?.parse(row?.text));
          state.loaded = true;
        } catch (err) {
          if (abort.signal.aborted) return;
          state.failed = true; if (err.status === 409) state.indexed = [];
          if (force) shared.toast?.(err.message || tx("rail.loadError", "历史提问加载失败，请重试"), "attn");
        } finally {
          if (state.loading === job) { state.loading = null; refresh(); }
        }
      })();
      return job.promise;
    }
    function reveal(idx) {
      const it = state.items[idx], s = scroller(); if (!it?.target?.isConnected || !s) return;
      const sr = s.getBoundingClientRect(), tr = it.target.getBoundingClientRect();
      s.scrollTo({ top: Math.max(0, s.scrollTop + tr.top - sr.top - 18), behavior: reduced() ? "auto" : "smooth" });
      state.selected = it.query || it.target; state.active = idx; shared.replayClass(it.flash || it.target, "flash"); syncActive();
    }
    async function jump(idx) {
      const target = state.items[idx];
      if (!target || state.jumping) return;
      if (target.target?.isConnected) { reveal(idx); return; }
      if (!target.query || !state.opening?.url) return;
      state.jumping = true;
      const key = state.key, opening = state.opening, query = target.query;
      try {
        for (let guard = 0; guard < 50 && active() && state.key === key && state.opening === opening; guard++) {
          const found = state.items.findIndex((it) => it.query === query && it.target?.isConnected);
          if (found >= 0) { reveal(found); return; }
          if (opening.failed || !opening.url || !(0, shared.earlierCursor)(thread)) break;
          if (opening.loading) { await new Promise((resolve) => setTimeout(resolve, 50)); continue; }
          const before = (0, shared.earlierCursor)(thread);
          await (0, shared.loadEarlier)(thread, opening);
          await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
          refresh();
          if ((0, shared.earlierCursor)(thread) === before && !opening.loading) break;
        }
      } finally { state.jumping = false; }
    }
    function captureState() {
      const selected = state.items.find((it) => it.query === state.selected || it.target === state.selected);
      return {
        key: state.key, panelOpen: state.panelOpen, showAll: state.showAll,
        activePreview: state.items[state.active]?.preview || "",
        selectedPreview: selected?.preview || "", panelScrollTop: panel.scrollTop,
      };
    }
    function restoreState(snapshot) {
      if (!snapshot || !active()) return;
      state.pendingRestore = snapshot;
      refresh();
    }
    function renderPanel() {
      const page = model.panelPage(state.items, state.showAll);
      const status = state.loading ? tx("common.loading", "加载中…") : state.failed ? tx("rail.loadError", "历史提问加载失败，请重试") : state.loaded ? tx("rail.indexed", "历史已索引") : "";
      const rows = [`<div class="qj-head"><span>${esc(tx("rail.queryNav", "提问导航"))} · ${esc(tx("rail.latestFirst", "最新在前 · 共 {n} 条", { n: state.items.length }))}</span><span>${esc(status)}</span></div>`];
      for (const it of page.rows) rows.push(`<button type="button" class="qj-item${it.idx === state.active ? " is-active" : ""}${it.earlier ? " is-earlier" : ""}" data-query-idx="${it.idx}"><span class="qj-num">${it.number}</span><span class="qj-txt">${esc(it.preview)}</span>${it.earlier ? `<span class="qj-badge">${esc(tx("rail.onDemand", "按需加载"))}</span>` : ""}</button>`);
      if (page.hidden) rows.push(`<button type="button" class="qj-more" data-query-more>${esc(tx("rail.expandEarlier", "展开更早的 {n} 条", { n: page.hidden }))}</button>`);
      if (state.loading) rows.push(`<div class="qj-loading">${esc(tx("rail.loading", "加载历史提问中…"))}</div>`);
      if (state.failed) rows.push(`<button type="button" class="qj-more" data-query-retry>${esc(tx("common.retry", "重试"))}</button>`);
      if (!state.items.length && !state.loading) rows.push(`<div class="qj-empty">${esc(tx("rail.noQuestions", "还没有提问"))}</div>`);
      const html = rows.join(""); if (panel._html === html) return;
      const scroll = panel.scrollTop; panel.innerHTML = panel._html = html; panel.scrollTop = scroll;
    }
    function closePanel() {
      state.panelOpen = false; panel.hidden = true; queryButton.setAttribute("aria-expanded", "false");
    }
    function positionTip(btn) {
      tip.hidden = false;
      const rr = rail.getBoundingClientRect(), br = btn.getBoundingClientRect(), h = tip.offsetHeight || 64, mid = br.top + br.height / 2 - rr.top;
      tip.style.top = `${Math.round(Math.max(h / 2, Math.min(rr.height - h / 2, mid)))}px`;
    }
    function showTip(btn) {
      if (!btn) return;
      clearTimeout(tipTimer);
      const idx = Number(btn.dataset.queryIdx), it = state.items[idx]; if (!it) return;
      const badge = `<span class="tr-tip-idx">${idx + 1}/${state.items.length}</span>`;
      const reply = it.target ? replyOf(it.target) : "";
      tip.innerHTML = reply
        ? `<div class="tr-tip-h"><span class="tr-tip-q">${esc(it.preview)}</span>${badge}</div><div class="tr-tip-body">${esc(reply)}</div>`
        : `<div class="tr-tip-h is-solo"><span class="tr-tip-body">${esc(it.preview)}</span>${badge}</div>${it.earlier ? `<div class="tr-tip-hint">${esc(tx("rail.earlierHint", "历史提问 · 点击按需加载并跳转"))}</div>` : ""}`;
      positionTip(btn);
    }
    dots.addEventListener("pointerenter", (ev) => { clearTimeout(tipTimer); if (ev.pointerType !== "touch") startPrefetch(); });
    dots.addEventListener("pointerover", (ev) => { if (ev.pointerType !== "touch") showTip(ev.target.closest("[data-query-idx]")); });
    dots.addEventListener("focusin", (ev) => { startPrefetch(); showTip(ev.target.closest("[data-query-idx]")); });
    tip.addEventListener("pointerenter", () => clearTimeout(tipTimer));
    rail.addEventListener("pointerleave", () => { tipTimer = setTimeout(() => { tip.hidden = true; }, 140); });
    dots.addEventListener("click", (ev) => { const b = ev.target.closest("[data-query-idx]"); if (b) jump(Number(b.dataset.queryIdx)); });
    queryButton.addEventListener("click", (ev) => {
      ev.stopPropagation(); state.panelOpen = !state.panelOpen;
      if (state.panelOpen) { startPrefetch(true); renderPanel(); }
      panel.hidden = !state.panelOpen; queryButton.setAttribute("aria-expanded", String(state.panelOpen));
    });
    panel.addEventListener("click", (ev) => {
      ev.stopPropagation();
      if (ev.target.closest("[data-query-more]")) { state.showAll = true; renderPanel(); return; }
      if (ev.target.closest("[data-query-retry]")) { startPrefetch(true); renderPanel(); return; }
      const b = ev.target.closest("[data-query-idx]"); if (b) { closePanel(); jump(Number(b.dataset.queryIdx)); }
    });
    jumpButton.addEventListener("click", () => {
      const s = scroller(); if (!s) return;
      s.scrollTo({ top: s.scrollHeight, behavior: reduced() ? "auto" : "smooth" }); jumpButton.hidden = true;
    });
    document.addEventListener("click", (ev) => { if (state.panelOpen && !panel.contains(ev.target) && !queryButton.contains(ev.target)) closePanel(); });
    document.addEventListener("keydown", (ev) => { if (ev.key === "Escape" && state.panelOpen && !shared.composing(ev)) { ev.preventDefault(); closePanel(); queryButton.focus(); } });
    scroller()?.addEventListener("scroll", scheduleSync, { passive: true });
    new MutationObserver(scheduleRefresh).observe(thread, { childList: true, subtree: true });
    new MutationObserver(scheduleRefresh).observe(view, { attributes: true, attributeFilter: ["hidden"] });
    if (kind === "pane") new MutationObserver(scheduleRefresh).observe($("#viewer"), { attributes: true, attributeFilter: ["data-mode"] });
    else {
      const tail = $("#x-tail"), modes = $("#x-mode-seg");
      if (tail) new MutationObserver(scheduleRefresh).observe(tail, { attributes: true, attributeFilter: ["hidden"] });
      if (modes) new MutationObserver(scheduleRefresh).observe(modes, { attributes: true, subtree: true, attributeFilter: ["aria-selected"] });
    }
    if (typeof ResizeObserver === "function") new ResizeObserver(scheduleSync).observe(scroller());
    addEventListener("resize", scheduleSync);
    controllers.set(kind, { capture: captureState, restore: restoreState });
    refresh();
  }

  function captureQueryRails() {
    return Object.fromEntries([...controllers].map(([kind, c]) => [kind, c.capture()]));
  }
  function restoreQueryRails(snapshot) {
    if (!snapshot) return;
    for (const [kind, c] of controllers) if (snapshot[kind]) c.restore(snapshot[kind]);
  }

  createController("pane", "#detail", "#thread");
  createController("ext", "#v-ext", "#x-thread");
});
