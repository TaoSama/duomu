duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get refreshMainRail() { return refresh; },
    get captureMainRail() { return captureMainRail; },
    get restoreMainRail() { return restoreMainRail; },
  };

  const model = shared.threadRailModel;
  const $ = (s, el) => (0, shared.$)(s, el);
  const tx = (key, fallback, vars) => shared.tx(key, fallback, vars), esc = shared.esc, ico = shared.ico;
  const view = $("#v-duomu"), viewer = $("#v-duomu > .viewer"), thread = $("#super-thread");
  if (!view || !viewer || !thread) return;
  const make = (tag, className, id) => Object.assign(document.createElement(tag), { className, id });
  const state = {
    items: [], groups: [], active: 0, selected: -1, searchOpen: false,
    lockUntil: 0,
    ready: false, washes: null, filter: null, wasVisible: null, topicSig: "", lang: "",
  };
  const rail = make("nav", "thread-rail", "collie-rail");
  rail.setAttribute("aria-label", tx("rail.nav", "对话导航"));
  rail.innerHTML = `<div class="tr-tools" id="collie-rail-tools"><button type="button" class="tr-tool" data-rail-search></button><button type="button" class="tr-tool" data-rail-eye></button></div><div class="tr-dots" id="collie-rail-dots"></div><div class="tr-tip" id="collie-rail-tip" hidden></div>`;
  const dots = rail.querySelector("#collie-rail-dots"), tip = rail.querySelector("#collie-rail-tip"), tools = rail.querySelector("#collie-rail-tools");
  const scrub = make("div", "mobile-topic-scrub", "mobile-topic-scrub");
  scrub.setAttribute("aria-hidden", "true"); scrub.hidden = true;
  scrub.innerHTML = `<div class="mts-bar" id="mts-bar"></div><div class="mts-preview" id="mts-preview" hidden></div>`;
  view.append(rail, scrub);
  const scrubBar = scrub.querySelector("#mts-bar"), scrubTip = scrub.querySelector("#mts-preview");
  let tipTimer = 0, syncRAF = 0, scrubbing = false, scrubIdx = -1, pendingSelectedKey = "";
  let dotsTouching = false, dotsManualUntil = 0, lastAutoScrollTop = -1;
  const reduced = () => matchMedia("(prefers-reduced-motion: reduce)").matches;
  const visible = () => shared.view === "collie" && !view.hidden;
  const colorOf = (name) => {
    const color = shared.topicByName?.(name)?.color || shared.topicRuntime?.savedColors.get(name) || window.duomuTopics?.colorOf(name);
    return color ? `var(--topic-${color})` : "var(--fg-3)";
  };
  const textOf = (row) => model.clean(row?.querySelector(".msg")?.textContent || row?.textContent);
  const itemKey = (it) => it?.flash?.dataset.id || it?.target?.dataset.id || `${it?.topic || ""}\0${it?.preview || ""}`;

  function collect() {
    const kids = [...thread.children].filter((el) => !el.classList.contains("pt-hide")), out = [];
    for (let i = 0; i < kids.length; i++) {
      const el = kids[i];
      if (shared.topicWashes && el.classList.contains("pt-seg")) {
        const topic = el.dataset.ptSeg || "", next = kids[i + 1], msg = next?.querySelector?.(".msg");
        out.push({ target: el, flash: msg || el, topic, color: colorOf(topic), preview: textOf(next) || topic });
        if (next?.classList.contains("mine")) i++;
        continue;
      }
      if (!el.classList.contains("mine")) continue;
      const topic = el.dataset.ptTopic || "", preview = textOf(el);
      if (!preview) continue;
      out.push({ target: el, flash: el.querySelector(".msg") || el, topic, color: topic ? colorOf(topic) : "", preview });
    }
    return out;
  }

  function replyOf(el) {
    let reply = "";
    for (let sib = el.nextElementSibling; sib; sib = sib.nextElementSibling) {
      if (sib.classList.contains("pt-hide")) continue;
      if (sib.classList.contains("mine")) break;
      if (sib.classList.contains("say")) reply = textOf(sib) || reply;
    }
    return reply;
  }

  let lastToolsSig = "", lastDotsHTML = "", lastActiveScrub = -1, lastBoundSig = "";
  function syncBounds() {
    if (!visible()) return;
    const vr = view.getBoundingClientRect(), cr = viewer.getBoundingClientRect();
    if (!vr.height) return;
    const topEdge = cr.top;
    let bottomEdge = cr.bottom;
    for (const sel of ["#pending-list:not([hidden])", "#notify-stash-list:not([hidden])"]) {
      const overlay = view.querySelector(sel);
      if (!overlay) continue;
      const or = overlay.getBoundingClientRect();
      if (or.height > 0 && or.top < bottomEdge) bottomEdge = Math.max(topEdge, or.top);
    }
    const avail = Math.max(0, bottomEdge - topEdge);
    const inset = Math.min(8, Math.floor(avail * 0.08));
    const maxH = Math.max(0, Math.floor(avail - inset * 2));
    const mid = Math.round((topEdge - vr.top) + avail / 2);
    const toolsH = Math.ceil(tools.getBoundingClientRect().height) || 58;
    const minDotsH = 24;
    const hideDots = maxH < toolsH + 4 + minDotsH;
    const tightRail = maxH < toolsH;
    const tightScrub = maxH < minDotsH;
    const sig = `${mid}|${maxH}|${hideDots ? 1 : 0}|${tightRail ? 1 : 0}|${tightScrub ? 1 : 0}`;
    if (sig === lastBoundSig) return;
    lastBoundSig = sig;
    for (const el of [rail, scrub]) {
      el.style.setProperty("--rail-bound-mid", `${mid}px`);
      el.style.setProperty("--rail-bound-h", `${maxH}px`);
    }
    if (dots.hidden !== hideDots) dots.hidden = hideDots;
    rail.classList.toggle("is-cramped", tightRail);
    scrub.classList.toggle("is-cramped", tightScrub);
    if (!hideDots) scheduleSync();
  }
  function syncTools() {
    const lang = document.documentElement.lang || "";
    const sig = `${state.searchOpen ? 1 : 0}|${shared.topicWashes ? 1 : 0}|${lang}`;
    if (sig === lastToolsSig) return;
    lastToolsSig = sig;
    const search = tools.querySelector("[data-rail-search]"), eye = tools.querySelector("[data-rail-eye]");
    search.className = `tr-tool${state.searchOpen ? " on" : ""}`;
    search.setAttribute("aria-expanded", String(state.searchOpen)); search.setAttribute("aria-label", tx("rail.search", "搜索话题"));
    search.title = tx("rail.search", "搜索话题"); search.innerHTML = ico("search");
    const label = tx(shared.topicWashes ? "topic.hideWash" : "topic.showWash", shared.topicWashes ? "隐藏话题底色" : "显示话题底色");
    eye.className = `tr-tool${shared.topicWashes ? "" : " off"}`; eye.setAttribute("aria-pressed", String(!shared.topicWashes));
    eye.setAttribute("aria-label", label); eye.title = label; eye.innerHTML = ico(shared.topicWashes ? "droplet" : "droplet-off");
  }

  function patchScrubBar(items) {
    const want = items.length;
    while (scrubBar.children.length > want) scrubBar.lastElementChild.remove();
    for (let i = 0; i < want; i++) {
      const tc = items[i].color || "var(--fg-3)";
      let seg = scrubBar.children[i];
      if (!seg) {
        seg = document.createElement("span");
        seg.className = "mts-seg";
        seg.style.setProperty("--tc", tc);
        seg._tc = tc;
        scrubBar.append(seg);
      } else if (seg._tc !== tc) {
        seg.style.setProperty("--tc", tc);
        seg._tc = tc;
      }
    }
    if (lastActiveScrub >= want) lastActiveScrub = -1;
  }

  function refresh() {
    const items = collect(), shown = visible(), topicSig = [...(shared.topicRuntime?.topics.values() || [])].map((t) => `${t.name}:${t.color}:${t.state}:${t.count}:${t.latest}`).join("|");
    const unchanged = state.ready && state.washes === shared.topicWashes && state.filter === shared.topicFilter &&
      state.wasVisible === shown && state.topicSig === topicSig && state.lang === document.documentElement.lang &&
      state.items.length === items.length && state.items.every((it, i) => it.target === items[i].target && it.preview === items[i].preview && it.topic === items[i].topic && it.color === items[i].color);
    if (unchanged && !pendingSelectedKey) { scheduleSync(true); return; }
    const selectedKey = itemKey(state.items[state.selected]);
    Object.assign(state, { items, ready: true, washes: shared.topicWashes, filter: shared.topicFilter, wasVisible: shown, topicSig, lang: document.documentElement.lang });
    state.selected = selectedKey ? items.findIndex((it) => itemKey(it) === selectedKey)
      : pendingSelectedKey ? items.findIndex((it) => itemKey(it) === pendingSelectedKey) : -1;
    if (state.selected >= 0) pendingSelectedKey = "";
    state.groups = shared.topicWashes ? model.groupMain(state.items, tx("rail.other", "其他提问")) : [];
    const grouped = shared.topicWashes, hasRail = grouped ? state.groups.length > 0 : state.items.length >= 2;
    const hideRail = !shown || !hasRail, hideScrub = !shown || state.items.length < 2;
    if (rail.hidden !== hideRail) rail.hidden = hideRail;
    if (scrub.hidden !== hideScrub) scrub.hidden = hideScrub;
    thread.classList.toggle("has-rail", !hideRail);
    thread.classList.toggle("has-scrub", !hideScrub);
    const nextDotsHTML = grouped ? state.groups.map((g, i) => {
      const last = g.entries.at(-1);
      return `<button type="button" class="tr-dot${g.topic ? " is-topic" : ""}" data-rail-group="${i}" data-rail-idx="${last.idx}" style="--dot-c:${g.color}" aria-label="${esc(g.label)} (${g.entries.length})"><span class="tr-pip"></span></button>`;
    }).join("") : state.items.map((it, i) => `<button type="button" class="tr-dot" data-rail-idx="${i}" aria-label="${esc(it.preview)}"><span class="tr-pip"></span></button>`).join("");
    if (nextDotsHTML !== lastDotsHTML) {
      dots.innerHTML = lastDotsHTML = nextDotsHTML;
    }
    patchScrubBar(state.items);
    syncTools(); syncBounds(); scheduleSync(true);
    if (state.searchOpen) renderSearch(tip.querySelector(".tr-search-in")?.value || "");
  }

  let syncForce = false;
  function syncActive(force = false) {
    if (!state.items.length) return;
    if (!force && Date.now() < state.lockUntil) return;
    const rect = viewer.getBoundingClientRect(), atBottom = viewer.scrollHeight - viewer.scrollTop - viewer.clientHeight <= 24;
    const shown = model.visibleIndexes(state.items, { top: rect.top, bottom: rect.bottom, threadBottom: thread.getBoundingClientRect().bottom }, atBottom);
    if (state.selected >= 0 && !shown.has(state.selected)) state.selected = -1;
    let best = 0;
    if (atBottom) {
      best = state.items.length - 1;
    } else {
      const anchor = rect.top + rect.height * .34;
      let lo = 0, hi = state.items.length - 1;
      while (lo <= hi) {
        const mid = (lo + hi) >> 1;
        const top = state.items[mid].target?.getBoundingClientRect?.().top;
        if (top != null && top <= anchor) { best = mid; lo = mid + 1; }
        else hi = mid - 1;
      }
    }
    state.active = best;
    const dotNodes = dots.children;
    let activeDot = null;
    for (let i = 0; i < dotNodes.length; i++) {
      const btn = dotNodes[i];
      if (!btn.classList.contains("tr-dot")) continue;
      let wantVis = false, wantSel = false;
      if (shared.topicWashes) {
        const g = state.groups[i];
        wantVis = !!g?.entries.some((e) => shown.has(e.idx));
        wantSel = !!g?.entries.some((e) => e.idx === state.selected);
        if (!activeDot && g?.entries.some((e) => e.idx === best)) activeDot = btn;
      } else {
        wantVis = shown.has(i);
        wantSel = i === state.selected;
        if (i === best) activeDot = btn;
      }
      if (btn.classList.contains("is-visible") !== wantVis) btn.classList.toggle("is-visible", wantVis);
      if (btn.classList.contains("is-selected") !== wantSel) btn.classList.toggle("is-selected", wantSel);
    }
    if (activeDot && !dots.hidden && dots.scrollHeight > dots.clientHeight && !dotsTouching && Date.now() >= dotsManualUntil && !dots.matches(":hover")) {
      const dr = dots.getBoundingClientRect(), br = activeDot.getBoundingClientRect();
      if (dr.height > 0 && (br.top < dr.top + 4 || br.bottom > dr.bottom - 4)) {
        dots.scrollTop += (br.top + br.height / 2) - (dr.top + dr.height / 2);
        lastAutoScrollTop = dots.scrollTop;
      }
    }
    if (lastActiveScrub !== best) {
      if (lastActiveScrub >= 0 && scrubBar.children[lastActiveScrub]) scrubBar.children[lastActiveScrub].classList.remove("is-active");
      if (scrubBar.children[best]) scrubBar.children[best].classList.add("is-active");
      lastActiveScrub = best;
    }
  }
  const scheduleSync = (force = false) => {
    if (force) syncForce = true;
    if (!syncRAF) syncRAF = requestAnimationFrame(() => { syncRAF = 0; const f = syncForce; syncForce = false; syncActive(f); });
  };

  function positionTip(btn) {
    tip.hidden = false;
    const rr = rail.getBoundingClientRect(), br = btn.getBoundingClientRect(), h = tip.offsetHeight || 64;
    const mid = br.top + br.height / 2 - rr.top;
    tip.style.top = `${Math.round(Math.max(h / 2, Math.min(rr.height - h / 2, mid)))}px`;
  }
  function soloTip(idx) {
    const it = state.items[idx]; if (!it) return false;
    tip.classList.remove("is-group", "is-search");
    const badge = `<span class="tr-tip-idx">${idx + 1}/${state.items.length}</span>`;
    const reply = replyOf(it.target);
    tip.innerHTML = reply
      ? `<div class="tr-tip-h"><span class="tr-tip-q">${esc(it.preview)}</span>${badge}</div><div class="tr-tip-body">${esc(reply)}</div>`
      : `<div class="tr-tip-h is-solo"><span class="tr-tip-body">${esc(it.preview)}</span>${badge}</div>`;
    return true;
  }
  function showTip(btn) {
    if (state.searchOpen || !btn?.dataset) return;
    clearTimeout(tipTimer);
    if (shared.topicWashes) {
      const g = state.groups[Number(btn.dataset.railGroup)]; if (!g) return;
      tip.classList.add("is-group"); tip.classList.remove("is-search");
      const filter = g.topic ? `<button type="button" class="tr-tip-filt${shared.topicFilter === g.topic ? " on" : ""}" data-rail-filter="${esc(g.topic)}">${esc(tx(shared.topicFilter === g.topic ? "topic.backToAll" : "rail.onlyTopic", shared.topicFilter === g.topic ? "返回全量" : "只看此话题"))}</button>` : "";
      const rows = [...g.entries].reverse().map((e) => `<button type="button" class="tr-tip-item${e.idx === state.active ? " is-active" : ""}" data-rail-idx="${e.idx}"><span class="tr-tip-n">${e.idx + 1}</span><span class="tr-tip-t">${esc(e.preview)}</span></button>`).join("");
      tip.innerHTML = `<div class="tr-tip-h"><span class="pt-dot" style="--tc:${g.color}"></span><span class="tr-tip-topic">${esc(g.label)}</span><span class="tr-tip-idx">${g.entries.length}</span>${filter}</div><div class="tr-tip-list">${rows}</div>`;
    } else if (!soloTip(Number(btn.dataset.railIdx))) return;
    positionTip(btn);
  }

  function renderSearch(raw) {
    const list = tip.querySelector(".tr-search-list"); if (!list) return;
    const q = model.clean(raw).toLowerCase(), seen = new Set(), rows = [];
    for (const g of model.groupMain(state.items, tx("rail.other", "其他提问"))) {
      if (g.topic) seen.add(g.topic);
      const hit = q ? [...g.entries].reverse().find((e) => e.preview.toLowerCase().includes(q)) : g.entries.at(-1);
      if (q && !g.label.toLowerCase().includes(q) && !hit) continue;
      const target = hit || g.entries.at(-1); if (!target) continue;
      const filter = g.topic ? `<button type="button" class="tr-tip-filt" data-rail-filter="${esc(g.topic)}">${esc(tx("rail.only", "只看"))}</button>` : "";
      rows.push(`<div class="tr-tip-row"><button type="button" class="tr-tip-item" data-rail-idx="${target.idx}"><span class="pt-dot" style="--tc:${g.color}"></span><span class="tr-tip-t"><strong>${esc(g.label)}</strong> · ${esc(target.preview)}</span></button>${filter}</div>`);
    }
    for (const t of shared.topicRuntime?.topics.values() || []) {
      if (seen.has(t.name) || (q && !t.name.toLowerCase().includes(q))) continue;
      rows.push(`<div class="tr-tip-row"><button type="button" class="tr-tip-item" data-rail-open="${esc(t.name)}"><span class="pt-dot" style="--tc:${colorOf(t.name)}"></span><span class="tr-tip-t"><strong>${esc(t.name)}</strong></span></button></div>`);
    }
    list.innerHTML = rows.join("") || `<div class="tr-search-empty">${esc(tx("rail.searchEmpty", "没有匹配的话题"))}</div>`;
  }
  function closeSearch() {
    if (!state.searchOpen) return;
    state.searchOpen = false; tip.hidden = true; tip.classList.remove("is-search"); syncTools();
  }
  function openSearch(focus = true) {
    clearTimeout(tipTimer); state.searchOpen = true; syncTools();
    tip.classList.add("is-group", "is-search");
    tip.innerHTML = `<div class="tr-search-head"><div class="input-group"><input type="search" class="tr-search-in native-search-clear" placeholder="${esc(tx("rail.searchPlaceholder", "搜索话题或提问…"))}" aria-label="${esc(tx("rail.searchPlaceholder", "搜索话题或提问…"))}"></div></div><div class="tr-tip-list tr-search-list"></div>`;
    tip.hidden = false; renderSearch(""); if (focus) tip.querySelector(".tr-search-in")?.focus({ preventScroll: true });
  }
  function captureMainRail() {
    const query = tip.querySelector(".tr-search-in")?.value || "";
    return { selectedKey: state.selected >= 0 ? itemKey(state.items[state.selected]) : "", searchOpen: state.searchOpen, searchQuery: query };
  }
  function restoreMainRail(snapshot) {
    if (!snapshot) return;
    pendingSelectedKey = snapshot.selectedKey || "";
    if (snapshot.searchOpen) {
      if (!state.searchOpen) openSearch(false);
      const input = tip.querySelector(".tr-search-in");
      if (input) input.value = snapshot.searchQuery || "";
      renderSearch(snapshot.searchQuery || "");
    } else if (state.searchOpen) closeSearch();
    refresh();
  }

  async function jump(idx) {
    const it = state.items[idx]; if (!it?.target?.isConnected || !visible()) return;
    closeSearch(); tip.hidden = true;
    state.lockUntil = Date.now() + (reduced() ? 60 : 450);
    const controller = shared.mainChatScroll, landingEl = it.flash?.dataset.id ? it.flash : it.target, id = landingEl.dataset.id || "";
    if (controller) {
      const token = controller.beginNavigation("rail", id);
      try {
        const result = await controller.scrollToTarget(token, { el: it.target, align: "top", behavior: reduced() ? "auto" : "smooth" });
        if (result.cancelled || !visible()) return;
        if (id) controller.land(token, { mode: "anchor", id, viewportY: landingEl.getBoundingClientRect().top });
      } finally { controller.cancelNavigation(token); }
    } else it.target.scrollIntoView({ block: "start", behavior: reduced() ? "auto" : "smooth" });
    state.selected = idx; state.active = idx; shared.replayClass(it.flash || it.target, "flash"); syncActive(true);
    shared.captureViewScroll?.("collie", null, shared.navCur);
  }
  function filterTopic(name) { shared.selectTopicFilter?.(name); }

  dots.addEventListener("pointerover", (ev) => { if (ev.pointerType !== "touch") showTip(ev.target.closest("[data-rail-idx]") || {}); });
  dots.addEventListener("focusin", (ev) => showTip(ev.target.closest("[data-rail-idx]") || {}));
  dots.addEventListener("pointerenter", () => clearTimeout(tipTimer));
  dots.addEventListener("wheel", () => { dotsManualUntil = Date.now() + 1500; }, { passive: true });
  dots.addEventListener("pointerdown", () => { dotsTouching = true; dotsManualUntil = Date.now() + 1500; }, { passive: true });
  addEventListener("pointerup", () => { if (dotsTouching) { dotsTouching = false; dotsManualUntil = Date.now() + 1500; } }, { passive: true });
  addEventListener("pointercancel", () => { if (dotsTouching) { dotsTouching = false; dotsManualUntil = Date.now() + 1500; } }, { passive: true });
  dots.addEventListener("scroll", () => {
    if (lastAutoScrollTop >= 0 && Math.abs(dots.scrollTop - lastAutoScrollTop) <= 1) return;
    dotsManualUntil = Date.now() + 1500;
  }, { passive: true });
  tip.addEventListener("pointerenter", () => clearTimeout(tipTimer));
  rail.addEventListener("pointerleave", () => { if (!state.searchOpen) tipTimer = setTimeout(() => { tip.hidden = true; }, 140); });
  tools.addEventListener("pointerenter", () => { if (!state.searchOpen) { clearTimeout(tipTimer); tip.hidden = true; } });
  tools.addEventListener("focusin", () => { if (!state.searchOpen) { clearTimeout(tipTimer); tip.hidden = true; } });
  tools.addEventListener("click", (ev) => {
    ev.stopPropagation();
    if (ev.target.closest("[data-rail-search]")) state.searchOpen ? closeSearch() : openSearch();
    if (ev.target.closest("[data-rail-eye]")) shared.toggleTopicWashes?.();
  });
  dots.addEventListener("click", (ev) => { const b = ev.target.closest("[data-rail-idx]"); if (b) jump(Number(b.dataset.railIdx)); });
  dots.addEventListener("dblclick", (ev) => {
    const b = ev.target.closest("[data-rail-group]"); if (!b || !shared.topicWashes) return;
    const g = state.groups[Number(b.dataset.railGroup)]; if (g?.topic) { ev.preventDefault(); tip.hidden = true; filterTopic(g.topic); }
  });
  tip.addEventListener("input", (ev) => { if (ev.target.classList.contains("tr-search-in")) renderSearch(ev.target.value); });
  tip.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && state.searchOpen) { ev.preventDefault(); closeSearch(); }
    if (ev.key === "Enter" && ev.target.classList.contains("tr-search-in")) { const first = tip.querySelector(".tr-tip-item"); if (first) { ev.preventDefault(); first.click(); } }
  });
  tip.addEventListener("click", (ev) => {
    const filter = ev.target.closest("[data-rail-filter]"), open = ev.target.closest("[data-rail-open]"), to = ev.target.closest("[data-rail-idx]");
    if (filter) { closeSearch(); filterTopic(filter.dataset.railFilter); }
    else if (open) { closeSearch(); shared.openTopic?.(open.dataset.railOpen); }
    else if (to) jump(Number(to.dataset.railIdx));
  });
  function scrubAt(clientY) {
    const rect = scrubBar.getBoundingClientRect(); if (!rect.height || !state.items.length) return;
    scrubIdx = Math.floor(Math.max(0, Math.min(.9999, (clientY - rect.top) / rect.height)) * state.items.length);
    const it = state.items[scrubIdx]; if (!it) return;
    scrubTip.hidden = false;
    scrubTip.innerHTML = `<span class="pt-dot" style="--tc:${it.color || "var(--fg-3)"}"></span><span class="mts-name">${esc(it.topic || `#${scrubIdx + 1}`)}</span><span class="mts-sub">${esc(it.preview)}</span>`;
    if (lastActiveScrub !== scrubIdx) {
      if (lastActiveScrub >= 0 && scrubBar.children[lastActiveScrub]) scrubBar.children[lastActiveScrub].classList.remove("is-active");
      if (scrubBar.children[scrubIdx]) scrubBar.children[scrubIdx].classList.add("is-active");
      lastActiveScrub = scrubIdx;
    }
  }
  function endScrub() {
    if (!scrubbing) return;
    scrubbing = false; scrub.classList.remove("is-scrubbing"); scrubTip.hidden = true;
    if (scrubIdx >= 0) jump(scrubIdx); scrubIdx = -1;
  }
  scrub.addEventListener("pointerdown", (ev) => { ev.preventDefault(); scrubbing = true; scrub.setPointerCapture?.(ev.pointerId); scrub.classList.add("is-scrubbing"); scrubAt(ev.clientY); });
  scrub.addEventListener("pointermove", (ev) => { if (scrubbing) scrubAt(ev.clientY); });
  scrub.addEventListener("pointerup", endScrub); scrub.addEventListener("pointercancel", endScrub);
  viewer.addEventListener("scroll", scheduleSync, { passive: true });
  document.addEventListener("click", (ev) => {
    if (state.searchOpen && !rail.contains(ev.target)) closeSearch();
  });
  shared.narrowMQ?.addEventListener?.("change", () => { closeSearch(); refresh(); });
  if (typeof ResizeObserver === "function") {
    const boundsRO = new ResizeObserver(syncBounds);
    for (const el of [view, viewer, view.querySelector(".d-head"), view.querySelector("#super-composer"), view.querySelector("#pending-list"), view.querySelector("#notify-stash-list")]) {
      if (el) boundsRO.observe(el);
    }
  }
  if (typeof MutationObserver === "function") {
    const boundsMO = new MutationObserver(syncBounds);
    for (const el of [view, view.querySelector("#pending-list"), view.querySelector("#notify-stash-list")]) {
      if (el) boundsMO.observe(el, { attributes: true, attributeFilter: ["hidden"] });
    }
  }
  addEventListener("resize", () => { syncBounds(); scheduleSync(); });
  window.visualViewport?.addEventListener?.("resize", syncBounds);
  refresh();
});
