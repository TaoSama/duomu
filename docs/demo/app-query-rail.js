duomuApp.register(function* (shared) {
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
      restoreRunning: false, anchorHold: null,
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
    const viewerEl = kind === "pane" ? $("#viewer") : view.querySelector(":scope > .viewer");
    let tipTimer = 0, refreshRAF = 0, syncRAF = 0, lastBoundSig = "";
    let dotsTouching = false, dotsManualUntil = 0, lastAutoScrollTop = -1;
    let tipPointer = null, tipHeld = -1;
    function syncBounds() {
      if (!active() || !viewerEl) return;
      const vr = view.getBoundingClientRect(), cr = viewerEl.getBoundingClientRect();
      if (!vr.height) return;
      const inset = Math.min(8, Math.floor(cr.height * 0.08));
      const maxH = Math.max(0, Math.floor(cr.height - inset * 2));
      const mid = Math.round((cr.top - vr.top) + cr.height / 2);
      const tight = maxH < 24;
      const sig = `${mid}|${maxH}|${tight ? 1 : 0}`;
      if (sig === lastBoundSig) return;
      lastBoundSig = sig;
      rail.style.setProperty("--rail-bound-mid", `${mid}px`);
      rail.style.setProperty("--rail-bound-h", `${maxH}px`);
      rail.classList.toggle("is-cramped", tight);
      if (!tight) scheduleSync();
    }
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
    const itemAt = (it) => {
      const at = it?.query?.at ?? it?.at;
      return at == null || !Number.isFinite(Number(at)) ? null : Number(at);
    };
    const itemRef = (it, index) => it ? { at: itemAt(it), text: it.preview || "", index } : null;
    function findRef(items, ref) {
      if (!ref) return -1;
      if (ref.at != null) {
        const byAt = items.findIndex((it) => itemAt(it) === ref.at);
        if (byAt >= 0) return byAt;
      }
      const index = Number(ref.index);
      if (Number.isInteger(index) && items[index]?.preview === ref.text) return index;
      return items.findIndex((it) => it.preview === ref.text);
    }
    function readingAnchor() {
      const s = scroller();
      if (!s) return null;
      const top = s.getBoundingClientRect().top + 2;
      const index = state.items.findIndex((it) => it.target?.isConnected &&
        it.target.getBoundingClientRect().bottom > top);
      if (index < 0) return null;
      return {
        ...itemRef(state.items[index], index),
        offset: state.items[index].target.getBoundingClientRect().top - s.getBoundingClientRect().top,
      };
    }
    function replyOf(msg) {
      let row = msg;
      while (row.parentElement && row.parentElement !== thread) row = row.parentElement;
      let reply = "", sib = row.nextElementSibling;
      while (sib) {
        const nextUser = sib.classList.contains("user") && sib.classList.contains("msg") ? sib : sib.querySelector(".msg.user");
        if (nextUser) break;
        if (!sib.closest(".compaction")) {
          const assistant = sib.classList.contains("assistant") && sib.classList.contains("msg")
            ? sib
            : [...sib.querySelectorAll(".msg.assistant")].filter((el) => !el.closest(".compaction")).at(-1);
          if (assistant) reply = model.clean(assistant.textContent);
        }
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
      if (state.key !== key) { tipHeld = -1; tipPointer = null; tip.hidden = true; }
      if (state.key !== key || state.opening !== opening || (state.generation && generation && state.generation !== generation)) resetIndex();
      state.key = key; state.opening = opening; state.generation = generation;
      const prevItems = state.items, items = model.sessionItems(state.indexed, mountedItems(), (0, shared.earlierCursor)(thread));
      const sig = JSON.stringify([active(), document.documentElement.lang, items.map((it) => [it.at, it.preview, it.earlier])]);
      state.items = items;
      let pending = state.pendingRestore;
      if (pending && (!active() || pending.key !== key)) {
        state.pendingRestore = pending = null;
        state.anchorHold = null;
      }
      const restoring = !!pending;
      if (pending) {
        state.panelOpen = !!pending.panelOpen;
        state.showAll = !!pending.showAll;
        if (state.panelOpen) {
          panel.hidden = false;
          queryButton.setAttribute("aria-expanded", "true");
        }
      }
      let prevTipMid = null;
      if (sig !== state.renderSig) {
        const focused = dots.contains(document.activeElement) ? document.activeElement?.getAttribute("aria-label") : "";
        if (!tip.hidden && !focused) {
          prevTipMid = tip.getBoundingClientRect().top + (tip.offsetHeight || 64) / 2;
          const oldIdx = Number(tip.dataset.queryIdx), oldItem = prevItems[oldIdx];
          let newIdx = oldItem?.target ? items.findIndex((it) => it.target === oldItem.target) : -1;
          if (newIdx < 0 && oldItem) newIdx = findRef(items, itemRef(oldItem, oldIdx));
          if (newIdx >= 0) {
            tip.dataset.queryIdx = String(newIdx);
            const badge = tip.querySelector(".tr-tip-idx");
            if (badge) badge.textContent = `${newIdx + 1}/${items.length}`;
            if (tipPointer) tipHeld = newIdx;
          } else { tipHeld = -1; tip.hidden = true; prevTipMid = null; }
        }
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
      thread.classList.toggle("has-rail", !rail.hidden);
      queryButton.hidden = !active() || (items.length < 2 && (0, shared.earlierCursor)(thread) <= 0);
      if (!active()) closePanel();
      if (rail.hidden) { tipHeld = -1; tipPointer = null; tip.hidden = true; }
      syncBounds();
      if (prevTipMid != null && !rail.hidden && !tip.hidden) positionTipAt(prevTipMid);
      syncActive(restoring);
      if (state.panelOpen) renderPanel();
      applyAnchorHold();
      if (state.pendingRestore) void restorePending(state.pendingRestore);
    }
    function syncActive(preserveSelected = false) {
      const s = scroller();
      if (!s) return;
      const gap = s.scrollHeight - s.scrollTop - s.clientHeight;
      jumpButton.hidden = !active() || gap <= 80;
      if (!state.items.length) return;
      const rect = s.getBoundingClientRect(), atBottom = gap <= 24;
      // A row not laid out yet is measured whole: asking for a message inside lays it out.
      const boxes = state.items.map((it) => ({ target: it.target?.closest?.("[data-returning]") || it.target }));
      const shown = model.visibleIndexes(boxes, { top: rect.top, bottom: rect.bottom, threadBottom: thread.getBoundingClientRect().bottom }, atBottom);
      if (!preserveSelected && state.selected && !state.items.some((it, i) => shown.has(i) && (it.query === state.selected || it.target === state.selected))) state.selected = null;
      let best = state.items.findIndex((it) => it.target); if (best < 0) best = 0;
      const anchor = rect.top + rect.height * .34;
      boxes.forEach((it, i) => { const top = it.target?.getBoundingClientRect?.().top; if (top != null && top <= anchor) best = i; });
      if (atBottom) for (let i = state.items.length - 1; i >= 0; i--) if (state.items[i].target) { best = i; break; }
      state.active = best;
      let activeDot = null;
      dots.querySelectorAll(".tr-dot").forEach((btn) => {
        const idx = Number(btn.dataset.queryIdx), it = state.items[idx];
        btn.classList.toggle("is-visible", shown.has(idx)); btn.classList.toggle("is-selected", !!it && (it.query === state.selected || it.target === state.selected));
        if (idx === best) activeDot = btn;
      });
      if (activeDot && !rail.hidden && dots.scrollHeight > dots.clientHeight && !dotsTouching && Date.now() >= dotsManualUntil && !dots.matches(":hover")) {
        const dr = dots.getBoundingClientRect(), br = activeDot.getBoundingClientRect();
        if (dr.height > 0 && (br.top < dr.top + 4 || br.bottom > dr.bottom - 4)) {
          dots.scrollTop += (br.top + br.height / 2) - (dr.top + dr.height / 2);
          lastAutoScrollTop = dots.scrollTop;
        }
      }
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
          state.indexed = model.queryIndex(response, (row) => !!window.duomuWorkerInstructions?.parse(row?.text));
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
      cancelPendingRestore();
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
      const selectedIndex = state.items.findIndex((it) => it.query === state.selected || it.target === state.selected);
      const sc = scroller();
      return {
        key: state.key, panelOpen: state.panelOpen, showAll: state.showAll,
        panelScrollTop: panel.scrollTop, itemCount: state.items.length,
        selected: itemRef(state.items[selectedIndex], selectedIndex),
        active: itemRef(state.items[state.active], state.active), anchor: readingAnchor(),
        atBottom: !!sc && sc.scrollHeight - sc.scrollTop - sc.clientHeight <= 24,
        scrollTop: sc?.scrollTop || 0,
      };
    }
    function restoreState(snapshot) {
      if (!snapshot || (snapshot.key && snapshot.key !== currentKey()) || !active()) return;
      state.pendingRestore = snapshot;
      state.anchorHold = null;
      refresh();
    }
    const restoreFrames = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    function cancelPendingRestore() {
      state.pendingRestore = null;
      state.anchorHold = null;
    }
    function applyAnchorHold() {
      const hold = state.anchorHold;
      if (!hold) return;
      if (performance.now() > hold.until || !active()) { state.anchorHold = null; return; }
      const index = findRef(state.items, hold.ref), target = state.items[index]?.target;
      const sc = scroller();
      if (!target?.isConnected || !sc) return;
      const delta = target.getBoundingClientRect().top - sc.getBoundingClientRect().top - hold.offset;
      if (Math.abs(delta) >= .5) {
        (0, shared.markProgrammaticScroll)();
        sc.scrollTop += delta;
      }
    }
    function finishPendingRestore(snapshot) {
      if (state.pendingRestore !== snapshot) return;
      const selectedIndex = findRef(state.items, snapshot.selected);
      if (selectedIndex >= 0) {
        const item = state.items[selectedIndex];
        state.selected = item.query || item.target;
      }
      syncActive(true);
      const activeIndex = findRef(state.items, snapshot.active);
      if (activeIndex >= 0) state.active = activeIndex;
      state.panelOpen = !!snapshot.panelOpen;
      state.showAll = !!snapshot.showAll;
      renderPanel();
      if (state.panelOpen) {
        panel.hidden = false;
        queryButton.setAttribute("aria-expanded", "true");
        panel.scrollTop = snapshot.panelScrollTop || 0;
      }
      const anchorIndex = findRef(state.items, snapshot.anchor), target = state.items[anchorIndex]?.target;
      const sc = scroller();
      if (target?.isConnected && sc) {
        const top = sc.getBoundingClientRect().top;
        (0, shared.markProgrammaticScroll)();
        sc.scrollTop += target.getBoundingClientRect().top - top - (snapshot.anchor.offset || 0);
        state.anchorHold = { ref: snapshot.anchor, offset: snapshot.anchor.offset || 0, until: performance.now() + 1800 };
      } else if (!snapshot.atBottom && sc && typeof snapshot.scrollTop === "number") {
        (0, shared.markProgrammaticScroll)();
        sc.scrollTop = snapshot.scrollTop;
      }
      state.pendingRestore = null;
    }
    async function restorePending(snapshot) {
      if (state.restoreRunning) return;
      state.restoreRunning = true;
      const started = Date.now();
      const mine = () => state.pendingRestore === snapshot && active() && state.key === snapshot.key;
      // Opening an external session keeps the previous transcript in the DOM
      // until its first snapshot. Those nodes look like valid restore targets,
      // but the incoming snapshot is about to replace them.
      const awaitingSnapshot = () => kind === "ext" && !shared.extCur?.startsWith("h:") && thread._msgs == null;
      const wanted = () => [snapshot.anchor, snapshot.active, snapshot.selected].filter(Boolean);
      const missing = () => wanted().some((ref) => {
        const index = findRef(state.items, ref);
        return index < 0 || !state.items[index].target?.isConnected;
      });
      try {
        while (mine() && Date.now() - started < 20000) {
          const opening = thread._earlier;
          if (state.failed || opening?.failed) { state.pendingRestore = null; return; }
          const panelMissing = snapshot.panelOpen && (snapshot.itemCount || 0) > state.items.length && !state.loaded;
          if (!awaitingSnapshot() && !missing() && !panelMissing) { finishPendingRestore(snapshot); return; }
          const cursor = (0, shared.earlierCursor)(thread);
          if (!cursor || !opening?.url) { await shared.sleep(50); continue; }
          if (!state.loaded) {
            if (!state.loading && !state.attempted) void startPrefetch(true);
            await shared.sleep(50);
            continue;
          }
          if (opening.loading) { await shared.sleep(50); continue; }
          if (!awaitingSnapshot() && !missing()) { finishPendingRestore(snapshot); return; }
          const before = cursor;
          await (0, shared.loadEarlier)(thread, opening);
          await restoreFrames();
          refresh();
          if (!mine()) return;
          if ((0, shared.earlierCursor)(thread) === before && !opening.loading) break;
        }
        if (mine()) finishPendingRestore(snapshot);
      } catch (err) {
        if (mine()) {
          state.pendingRestore = null;
          state.anchorHold = null;
          state.failed = true;
          console.warn("restoring question history:", err);
          renderPanel();
        }
      } finally {
        state.restoreRunning = false;
        const next = state.pendingRestore;
        if (next && next !== snapshot) void restorePending(next);
      }
    }
    function renderPanel() {
      const page = model.panelPage(state.items, state.showAll);
      const collapsedHidden = state.showAll ? model.panelPage(state.items, false).hidden : page.hidden;
      const status = state.loading ? tx("common.loading", "加载中…") : state.failed ? tx("rail.loadError", "历史提问加载失败，请重试") : state.loaded ? tx("rail.indexed", "历史已索引") : "";
      const rows = [`<div class="qj-list" data-list-fold-container><div class="qj-head"><span>${esc(tx("rail.queryNav", "提问导航"))} · ${esc(tx("rail.latestFirst", "最新在前 · 共 {n} 条", { n: state.items.length }))}</span><span>${esc(status)}</span></div>`];
      for (const it of page.rows) rows.push(`<button type="button" class="qj-item${it.idx === state.active ? " is-active" : ""}${it.earlier ? " is-earlier" : ""}" data-query-idx="${it.idx}"><span class="qj-num">${it.number}</span><span class="qj-txt">${esc(it.preview)}</span>${it.earlier ? `<span class="qj-badge">${esc(tx("rail.onDemand", "按需加载"))}</span>` : ""}</button>`);
      if (page.hidden) rows.push(`<button type="button" class="qj-more" data-query-more data-list-fold-toggle aria-expanded="false">${esc(tx("rail.expandEarlier", "展开更早的 {n} 条", { n: page.hidden }))}</button>`);
      else if (state.showAll && collapsedHidden > 0) rows.push(`<button type="button" class="qj-more" data-query-more data-list-fold-toggle aria-expanded="true">${esc(tx("common.collapse", "收起"))}</button>`);
      if (state.loading) rows.push(`<div class="qj-loading">${esc(tx("rail.loading", "加载历史提问中…"))}</div>`);
      if (state.failed) rows.push(`<button type="button" class="qj-more" data-query-retry>${esc(tx("common.retry", "重试"))}</button>`);
      if (!state.items.length && !state.loading) rows.push(`<div class="qj-empty">${esc(tx("rail.noQuestions", "还没有提问"))}</div>`);
      rows.push("</div>");
      const html = rows.join(""); if (panel._html === html) return;
      const scroll = panel.scrollTop; panel.innerHTML = panel._html = html; panel.scrollTop = scroll;
      if (state.panelOpen) globalThis.duomuListFold?.attach(panel);
    }
    function closePanel() {
      state.panelOpen = false; panel.hidden = true; queryButton.setAttribute("aria-expanded", "false");
    }
    function dismissPanel() {
      // A manual close overrides the open state captured before a slow restore.
      if (state.pendingRestore) state.pendingRestore.panelOpen = false;
      closePanel();
    }
    function positionTipAt(viewportMid) {
      tip.hidden = false;
      const rr = rail.getBoundingClientRect(), h = tip.offsetHeight || 64;
      tip.style.top = `${Math.round(Math.max(h / 2, Math.min(rr.height - h / 2, viewportMid - rr.top)))}px`;
    }
    function positionTip(btn) {
      const br = btn.getBoundingClientRect();
      positionTipAt(br.top + br.height / 2);
    }
    function pointerMoved(ev) {
      return !tipPointer || ev.clientX !== tipPointer.x || ev.clientY !== tipPointer.y;
    }
    function showTip(btn) {
      if (!btn) return;
      clearTimeout(tipTimer);
      const idx = Number(btn.dataset.queryIdx), it = state.items[idx]; if (!it) return;
      tip.dataset.queryIdx = String(idx);
      const badge = `<span class="tr-tip-idx">${idx + 1}/${state.items.length}</span>`;
      const reply = it.target ? replyOf(it.target) : "";
      tip.innerHTML = reply
        ? `<div class="tr-tip-h"><span class="tr-tip-q">${esc(it.preview)}</span>${badge}</div><div class="tr-tip-body">${esc(reply)}</div>`
        : `<div class="tr-tip-h is-solo"><span class="tr-tip-body">${esc(it.preview)}</span>${badge}</div>${it.earlier ? `<div class="tr-tip-hint">${esc(tx("rail.earlierHint", "历史提问 · 点击按需加载并跳转"))}</div>` : ""}`;
      positionTip(btn);
    }
    dots.addEventListener("pointerenter", (ev) => { clearTimeout(tipTimer); if (ev.pointerType !== "touch") startPrefetch(); });
    dots.addEventListener("pointerover", (ev) => {
      if (ev.pointerType === "touch" || (tipHeld >= 0 && !pointerMoved(ev))) return;
      tipHeld = -1;
      tipPointer = { x: ev.clientX, y: ev.clientY };
      showTip(ev.target.closest("[data-query-idx]"));
    });
    dots.addEventListener("pointermove", (ev) => {
      if (ev.pointerType === "touch" || (tipHeld >= 0 && !pointerMoved(ev))) return;
      const wasHeld = tipHeld >= 0;
      tipHeld = -1;
      tipPointer = { x: ev.clientX, y: ev.clientY };
      if (wasHeld) showTip(ev.target.closest("[data-query-idx]"));
    });
    dots.addEventListener("focusin", (ev) => {
      if (dotsTouching && tipHeld >= 0) return;
      tipHeld = -1; tipPointer = null; startPrefetch(); showTip(ev.target.closest("[data-query-idx]"));
    });
    dots.addEventListener("wheel", (ev) => {
      dotsManualUntil = Date.now() + 1500;
      if (tipHeld < 0) return;
      tipHeld = -1;
      const b = ev.target.closest("[data-query-idx]");
      if (b) showTip(b);
      else tip.hidden = true;
    }, { passive: true });
    dots.addEventListener("pointerdown", () => { dotsTouching = true; dotsManualUntil = Date.now() + 1500; }, { passive: true });
    addEventListener("pointerup", () => { if (dotsTouching) { dotsTouching = false; dotsManualUntil = Date.now() + 1500; } }, { passive: true });
    addEventListener("pointercancel", () => { if (dotsTouching) { dotsTouching = false; dotsManualUntil = Date.now() + 1500; } }, { passive: true });
    dots.addEventListener("scroll", () => {
      if (lastAutoScrollTop >= 0 && Math.abs(dots.scrollTop - lastAutoScrollTop) <= 1) return;
      dotsManualUntil = Date.now() + 1500;
    }, { passive: true });
    tip.addEventListener("pointerenter", () => { clearTimeout(tipTimer); tipHeld = -1; tipPointer = null; });
    rail.addEventListener("pointerleave", () => { tipHeld = -1; tipPointer = null; tipTimer = setTimeout(() => { tip.hidden = true; }, 140); });
    dots.addEventListener("click", (ev) => {
      if (tipHeld >= 0) { jump(tipHeld); return; }
      const b = ev.target.closest("[data-query-idx]");
      if (b) jump(Number(b.dataset.queryIdx));
    });
    queryButton.addEventListener("click", (ev) => {
      ev.stopPropagation(); state.panelOpen = !state.panelOpen;
      cancelPendingRestore();
      if (state.panelOpen) { startPrefetch(true); renderPanel(); }
      panel.hidden = !state.panelOpen; queryButton.setAttribute("aria-expanded", String(state.panelOpen));
      if (state.panelOpen) globalThis.duomuListFold?.attach(panel);
    });
    panel.addEventListener("click", (ev) => {
      ev.stopPropagation();
      const moreBtn = ev.target.closest("[data-query-more]");
      if (moreBtn) {
        const collapsing = !!state.showAll;
        const oldBtnTop = typeof moreBtn.getBoundingClientRect === "function" ? moreBtn.getBoundingClientRect().top : NaN;
        state.showAll = !state.showAll;
        renderPanel();
        if (collapsing) {
          globalThis.duomuListFold?.alignCollapsedToggle(panel, "[data-query-more]", oldBtnTop, { focus: true });
        } else {
          globalThis.duomuListFold?.attach(panel);
          panel.querySelector("[data-query-more]")?.focus?.({ preventScroll: true });
        }
        return;
      }
      if (ev.target.closest("[data-query-retry]")) { startPrefetch(true); renderPanel(); return; }
      const b = ev.target.closest("[data-query-idx]"); if (b) { closePanel(); jump(Number(b.dataset.queryIdx)); }
    });
    jumpButton.addEventListener("click", () => {
      const s = scroller(); if (!s) return;
      s.scrollTo({ top: s.scrollHeight, behavior: reduced() ? "auto" : "smooth" }); jumpButton.hidden = true;
    });
    document.addEventListener("click", (ev) => { if (state.panelOpen && !panel.contains(ev.target) && !queryButton.contains(ev.target)) dismissPanel(); });
    document.addEventListener("keydown", (ev) => { if (ev.key === "Escape" && state.panelOpen && !shared.composing(ev)) { ev.preventDefault(); dismissPanel(); queryButton.focus(); } });
    scroller()?.addEventListener("scroll", scheduleSync, { passive: true });
    scroller()?.addEventListener("wheel", cancelPendingRestore, { passive: true });
    scroller()?.addEventListener("touchstart", cancelPendingRestore, { passive: true });
    scroller()?.addEventListener("keydown", (ev) => {
      if (["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "].includes(ev.key)) cancelPendingRestore();
    });
    panel.addEventListener("pointerdown", cancelPendingRestore, true);
    panel.addEventListener("wheel", cancelPendingRestore, { passive: true });
    new MutationObserver(scheduleRefresh).observe(thread, { childList: true, subtree: true });
    new MutationObserver(scheduleRefresh).observe(view, { attributes: true, attributeFilter: ["hidden"] });
    if (kind === "pane") new MutationObserver(scheduleRefresh).observe($("#viewer"), { attributes: true, attributeFilter: ["data-mode"] });
    else {
      const tail = $("#x-tail"), modes = $("#x-mode-seg");
      if (tail) new MutationObserver(scheduleRefresh).observe(tail, { attributes: true, attributeFilter: ["hidden"] });
      if (modes) new MutationObserver(scheduleRefresh).observe(modes, { attributes: true, subtree: true, attributeFilter: ["aria-selected"] });
    }
    if (typeof ResizeObserver === "function") {
      new ResizeObserver(scheduleSync).observe(scroller());
      const boundsRO = new ResizeObserver(syncBounds);
      for (const el of [view, viewerEl, header, view.querySelector(".composer")]) if (el) boundsRO.observe(el);
    }
    addEventListener("resize", () => { syncBounds(); scheduleSync(); });
    window.visualViewport?.addEventListener?.("resize", syncBounds);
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
