collieApp.register(function* (shared) {
  "use strict";
  yield {
    get renderKBMap() { return renderKBMap; },
    get kbComputeLayout() { return computeLayout; },
  };

  const { esc, ico } = shared;
  const h = () => shared.kbHelpers;
  let delegated = false;
  const COL_STEP = 220;
  const ROW_H = 64;
  const HUB_R = 52;
  const ROOT_W = 176;
  const NODE_W = 160;
  const BOX_H = 40;
  const NODE_HIT_H = 44;
  const TOGGLE_HIT_R = 16;

  // computeLayout builds two tidy trees growing right and left from a virtual
  // hub at the origin. Post-order DFS hands each leaf the next slot, a parent
  // centers on its children, then each side is shifted so its block is
  // vertically centered on the hub. Collapsed parents keep their edge but hide
  // the subtree.
  function computeLayout(allNodes, adjacency, collapsed, mode) {
    const kind = mode === "topics" ? "topic" : "project";
    const nodes = allNodes.filter((n) => n.kind === kind);
    const ids = new Set(nodes.map((n) => n.id));
    const kidsOf = (id) => (adjacency[id] || []).filter((c) => ids.has(c) && !collapsed.has(id));
    const roots = nodes.filter((n) => !n.parent_id || !ids.has(n.parent_id));
    const placed = new Map();

    const placeSide = (sideRoots, side) => {
      let slot = 0;
      const dfs = (id, depth) => {
        const kids = kidsOf(id);
        const childYs = [];
        for (const kid of kids) childYs.push(dfs(kid, depth + 1));
        const y = childYs.length ? childYs.reduce((a, b) => a + b, 0) / childYs.length : slot++ * ROW_H;
        const w = depth === 0 ? ROOT_W : NODE_W;
        const x = side === 1
          ? HUB_R + 40 + depth * COL_STEP
          : -(HUB_R + 40 + depth * COL_STEP) - w;
        placed.set(id, { id, x, y, w, h: BOX_H, depth, side });
        return y;
      };
      for (const r of sideRoots) dfs(r.id, 0);
      const ys = [...placed.values()].filter((p) => p.side === side).map((p) => p.y);
      if (!ys.length) return;
      const shift = -(Math.min(...ys) + Math.max(...ys)) / 2;
      for (const p of placed.values()) if (p.side === side) p.y += shift;
    };

    const rightRoots = roots.filter((_, i) => i % 2 === 0);
    const leftRoots = roots.filter((_, i) => i % 2 === 1);
    placeSide(rightRoots, 1);
    placeSide(leftRoots, -1);

    const edges = [];
    for (const r of roots) edges.push({ hub: true, to: r.id });
    for (const n of nodes) {
      for (const c of kidsOf(n.id)) edges.push({ from: n.id, to: c });
    }
    const rects = [...placed.values()];
    const minX = Math.min(-HUB_R, ...rects.map((p) => p.x));
    const maxX = Math.max(HUB_R, ...rects.map((p) => p.x + p.w));
    const minY = Math.min(-HUB_R, ...rects.map((p) => p.y));
    const maxY = Math.max(HUB_R, ...rects.map((p) => p.y + p.h));
    const pad = 60;
    return {
      nodes: placed,
      edges,
      roots: roots.map((r) => r.id),
      // Full per-mode node set, independent of collapse state: toggle markers
      // and callers use it to decide whether a parent still has children after
      // its subtree leaves the placed set.
      ids,
      width: maxX - minX + pad * 2,
      height: maxY - minY + pad * 2,
      offsetX: -minX + pad,
      offsetY: -minY + pad,
      hub: { x: -minX + pad, y: -minY + pad },
      visible: nodes,
    };
  }

  const loadFailed = (err, retry) => `<div class="kb-empty"><div class="kb-empty-ico">${ico("circle-alert")}</div><h3>${esc(h().tt("kb.loadFailedTitle", "加载失败"))}</h3><p>${esc(err.message)}</p>${retry ? `<button type="button" class="btn small" data-kb-map-retry="">${esc(h().tt("kb.retry", "重试"))}</button>` : ""}</div>`;

  function curve(x1, y1, x2, y2, tone, width = 2) {
    const mx = (x1 + x2) / 2;
    return `<path class="mm-edge" d="M${x1},${y1} C${mx},${y1} ${mx},${y2} ${x2},${y2}" stroke="var(${tone})" stroke-width="${width}"/>`;
  }

  async function renderKBMap(isCurrent = h().beginRender()) {
    const st = h().state;
    const body = shared.$("#auto-body");
    body.classList.add("kb-full");
    const topics = st.map.mode === "topics";
    const zoom = `<div class="kb-map-zoom"${topics ? " hidden" : ""}>
            <button type="button" class="icon-btn" id="kb-z-out" aria-label="${esc(h().tt("kb.zoomOut", "缩小"))}">${ico("minus")}</button>
            <span id="kb-zoom-label">${Math.round(st.map.zoom * 100)}%</span>
            <button type="button" class="icon-btn" id="kb-z-in" aria-label="${esc(h().tt("kb.zoomIn", "放大"))}">${ico("plus")}</button>
            <button type="button" class="icon-btn" id="kb-z-fit" aria-label="${esc(h().tt("kb.zoomFit", "适配全屏"))}">${ico("maximize-2")}</button>
          </div>`;
    const canvasInner = `<div class="kb-map-canvas-inner" id="kb-map-inner"></div>`;
    // The topics map pans inside its scroller, so its zoom control sits beside the scroller, and it and the panel show
    // once a map is drawn; the project tree keeps the control inside.
    const main = topics
      ? `<div class="kb-map-stage"><div class="kb-map-canvas-wrap kbm-host" id="kb-map-canvas">${canvasInner}</div>${zoom}</div>`
      : `<div class="kb-map-canvas-wrap" id="kb-map-canvas">${canvasInner}
          ${zoom}
        </div>`;
    const sameMode = body._kbMapMode === st.map.mode;
    const prevCanvas = sameMode ? shared.$("#kb-map-canvas") : null;
    const prevCanvasScroll = prevCanvas ? { left: prevCanvas.scrollLeft, top: prevCanvas.scrollTop } : null;
    const prevInspScroll = sameMode ? (shared.$("#kb-map-inspector")?.scrollTop || 0) : 0;
    const active = document.activeElement;
    let focusSel = "";
    if (active && body.contains?.(active)) {
      if (active.dataset?.kbMapMode) focusSel = `[data-kb-map-mode="${CSS.escape(st.map.mode)}"]`;
      else if (active.id && /^kb-z-(in|out|fit)$/.test(active.id)) focusSel = `#${active.id}`;
    }
    body._kbMapMode = st.map.mode;
    body.innerHTML = `<div class="kb-map-shell">
      <div class="kb-map-bar">
        <button type="button" class="btn small ghost" id="kb-map-back">${ico("chevron-left")}<span>${esc(h().tt("kb.backToLibrary", "返回档案库"))}</span></button>
        <h2>${esc(h().tt("kb.mapTitle", "知识导图"))}</h2>
        <span class="kb-map-sub">${esc(h().tt(st.map.mode === "topics" ? "kb.mapTopicsSub" : "kb.mapTreeSub", ""))}</span>
        <span style="flex:1"></span>
        <div class="seg" role="radiogroup" aria-label="${esc(h().tt("kb.mapTitle", "知识导图"))}">
          ${["topics", "tree"].map((m) => `<button type="button" role="radio" aria-checked="${st.map.mode === m}" tabindex="${st.map.mode === m ? 0 : -1}" class="${st.map.mode === m ? "on" : ""}" data-kb-map-mode="${m}">${esc(h().tt(m === "topics" ? "kb.mapViewTopics" : "kb.mapViewTree", m === "topics" ? "知识主题" : "项目树"))}</button>`).join("")}
        </div>
      </div>
      <div class="kb-map-main">
        ${main}
        <aside class="kb-map-inspector ${!topics && st.map.sheet ? "mobile-open" : ""}" id="kb-map-inspector"${topics ? " hidden" : ""}></aside>
      </div></div>`;

    if (topics) {
      // Back and the view switch work while the map loads.
      bindDelegated();
      if (focusSel) body.querySelector?.(focusSel)?.focus?.({ preventScroll: true });
      try {
        await shared.renderKBTopics(isCurrent);
      } catch (err) {
        if (!isCurrent()) return;
        const inner = shared.$("#kb-map-inner");
        if (inner) inner.innerHTML = loadFailed(err, true);
      }
      return;
    }
    if (!st.map.snapshot) {
      try {
        const data = await h().api.tree();
        if (!isCurrent()) return;
        st.map.snapshot = { nodes: data.nodes || [], tree: data.tree || {} };
      } catch (err) {
        if (!isCurrent()) return;
        const inner = shared.$("#kb-map-inner");
        if (!inner) return;
        inner.innerHTML = loadFailed(err);
        bindDelegated();
        return;
      }
    }
    drawCanvas();
    await drawInspector();
    if (isCurrent()) {
      if (prevCanvasScroll) {
        const nextCanvas = shared.$("#kb-map-canvas");
        if (nextCanvas) { nextCanvas.scrollLeft = prevCanvasScroll.left; nextCanvas.scrollTop = prevCanvasScroll.top; }
      }
      if (prevInspScroll) {
        const nextInsp = shared.$("#kb-map-inspector");
        if (nextInsp) nextInsp.scrollTop = prevInspScroll;
      }
      if (focusSel) body.querySelector?.(focusSel)?.focus?.({ preventScroll: true });
      bindDelegated();
    }
  }

  function drawCanvas() {
    const st = h().state;
    const inner = shared.$("#kb-map-inner");
    if (!inner || !st.map.snapshot) return;
    const { nodes, tree } = st.map.snapshot;
    const layout = computeLayout(nodes, tree, st.map.collapsed, st.map.mode);
    st.map._layout = layout;
    if (!layout.visible.length) {
      inner.innerHTML = `<div class="kb-empty">${ico("network")}<h3>${esc(h().tt("kb.mapEmpty", "还没有可展开的项目或知识主题。"))}</h3></div>`;
      return;
    }
    const byID = new Map(nodes.map((n) => [n.id, n]));
    let edges = "";
    for (const e of layout.edges) {
      if (e.hub) {
        const b = layout.nodes.get(e.to);
        if (!b) continue;
        const x2 = b.x + (b.side === 1 ? 0 : b.w);
        edges += curve(layout.hub.x + (b.side === 1 ? HUB_R : -HUB_R), layout.hub.y,
          x2 + layout.offsetX, b.y + layout.offsetY + b.h / 2, "--info", 2);
        continue;
      }
      const a = layout.nodes.get(e.from), b = layout.nodes.get(e.to);
      if (!a || !b) continue;
      const x1 = a.x + (b.x > a.x ? a.w : 0), x2 = b.x + (b.x > a.x ? 0 : b.w);
      edges += curve(x1 + layout.offsetX, a.y + layout.offsetY + a.h / 2, x2 + layout.offsetX, b.y + layout.offsetY + b.h / 2, "--info", 2);
    }
    let boxes = "";
    for (const p of layout.nodes.values()) {
      const n = byID.get(p.id);
      const selected = st.map.selected === p.id;
      const tone = n.kind === "topic" ? "--info" : "--ok";
      boxes += `<g class="mm-node" data-kb-map-select="${esc(p.id)}" transform="translate(${p.x + layout.offsetX},${p.y + layout.offsetY})">
        <rect x="0" y="${(BOX_H - NODE_HIT_H) / 2}" width="${p.w}" height="${NODE_HIT_H}" fill="transparent" stroke="none"/>
        <rect class="mm-box" width="${p.w}" height="${p.h}" rx="11" stroke-width="${selected ? 2 : 1}" stroke="${selected ? "var(--fg)" : `var(${tone})`}"/>
        <text x="13" y="24" font-size="13" font-weight="600" fill="var(--fg)">${esc(n.title || p.id)}</text>
      </g>`;
      // Decide on the un-collapsed per-mode node set: once a parent is
      // collapsed its children leave layout.nodes, which would remove the
      // toggle itself and make the subtree impossible to expand again.
      const kids = (tree[p.id] || []).filter((c) => layout.ids.has(c));
      if (kids.length) {
        const isCollapsed = st.map.collapsed.has(p.id);
        const tx = p.x + layout.offsetX + (p.side === 1 ? p.w + 10 : -10);
        const ty = p.y + layout.offsetY + p.h / 2;
        boxes += `<g class="mm-toggle" data-kb-map-toggle="${esc(p.id)}" transform="translate(${tx},${ty})">
          <circle class="mm-toggle-hit" r="${TOGGLE_HIT_R}" fill="transparent" stroke="none"/>
          <circle r="9" fill="${isCollapsed ? "var(--info)" : "var(--bg)"}" stroke="var(--info)" stroke-width="1.4"/>
          <text y="3.5" text-anchor="middle" font-size="10" font-weight="600" fill="${isCollapsed ? "var(--on-info)" : "var(--info)"}">${isCollapsed ? "+" + kids.length : "−"}</text></g>`;
      }
    }
    const hubSelected = st.map.selected === "root";
    boxes += `<g class="mm-node" data-kb-map-select="root" transform="translate(${layout.hub.x},${layout.hub.y})">
      <circle class="mm-root" r="${HUB_R}" stroke="${hubSelected ? "var(--info)" : "none"}" stroke-width="3"/>
      <text class="mm-root-text" y="-4" text-anchor="middle" font-size="15" font-weight="600">${esc(h().tt(st.map.mode === "topics" ? "kb.mapViewTopics" : "kb.mapViewTree", ""))}</text>
      <text class="mm-root-text" y="17" text-anchor="middle" font-size="11" fill-opacity=".78">${layout.visible.length}</text></g>`;
    // --mm-zoom lets the touch hit circle compensate for the whole-SVG scale
    // so its on-screen diameter stays at the 44px minimum after zooming/fit.
    inner.innerHTML = `<svg viewBox="0 0 ${layout.width} ${layout.height}" style="--mm-zoom:${st.map.zoom};width:${Math.round(layout.width * st.map.zoom)}px;height:${Math.round(layout.height * st.map.zoom)}px">${edges}${boxes}</svg>`;
  }

  async function drawInspector() {
    const st = h().state;
    const host = shared.$("#kb-map-inspector");
    if (!host || !st.map.snapshot) return;
    // The inspector is a bottom sheet on phones; keep its open class in sync
    // with the selection even when only the inner HTML is re-rendered.
    const sheetOpen = st.map.sheet && st.map.selected !== "root" && !!st.map.selected;
    host.classList?.[sheetOpen ? "add" : "remove"]?.("mobile-open");
    const { nodes, tree } = st.map.snapshot;
    const t = h().tt;
    if (st.map.selected === "root" || !st.map.selected) {
      const kind = st.map.mode === "topics" ? "topic" : "project";
      const count = nodes.filter((n) => n.kind === kind).length;
      host.innerHTML = `<div style="display:flex;justify-content:flex-end">
          <button type="button" class="icon-btn kb-map-sheet-close" id="kb-sheet-close" aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button></div>
        <h3>${esc(t(st.map.mode === "topics" ? "kb.mapViewTopics" : "kb.mapViewTree", ""))}</h3>
        <div class="kb-kpi-grid"><div class="kb-kpi-box"><b>${count}</b><span>${esc(t(st.map.mode === "topics" ? "kb.mapKpiTopics" : "kb.mapKpiProjects", ""))}</span></div>
          <div class="kb-kpi-box"><b>${st.map._layout?.edges.length ?? 0}</b><span>${esc(t("kb.mapKpiEdges", "连线"))}</span></div></div>
        <div class="kb-map-callout"><b>${esc(t("kb.mapTitle", "知识导图"))}</b>${esc(t(st.map.mode === "topics" ? "kb.mapTopicsHint" : "kb.mapTreeHint", ""))}</div>
        ${nodes.filter((n) => n.kind === kind).slice(0, 12).map((n) => `<button type="button" class="kb-map-list-btn" data-kb-map-select="${esc(n.id)}">${ico(n.kind === "topic" ? "lightbulb" : "folder")}<span>${esc(n.title || n.id)}</span></button>`).join("")}`;
      return;
    }
    const node = nodes.find((n) => n.id === st.map.selected);
    if (!node) return;
    const projects = nodes.filter((n) => n.kind === "project");
    const children = (tree[node.id] || []).map((c) => nodes.find((n) => n.id === c)).filter(Boolean);
    const parent = projects.find((p) => p.id === node.parent_id);
    host.innerHTML = `
      <div style="display:flex;align-items:center;justify-content:space-between;gap:8px">
        <span class="muted" style="font-size:var(--fs-small)">${parent ? esc(parent.title) + " › " : ""}${esc(h().kindLabel(node.kind))}</span>
        <button type="button" class="icon-btn kb-map-sheet-close" id="kb-sheet-close" aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button>
      </div>
      <h3>${esc(node.title || node.id)}</h3>
      <p style="margin:0 0 14px;font-size:var(--fs-meta);line-height:1.6;color:var(--t-secondary)">${esc(h().kbAgo(node.updated_at))}</p>
      ${st.map.mode === "tree" ? `<div class="kb-field" style="margin-bottom:14px">
        <label for="kb-reparent">${esc(t("kb.parentLabel", "父项目（调整层级）"))}</label>
        <select id="kb-reparent">
          <option value="">${esc(t("kb.parentRoot", "顶层项目（无父节点）"))}</option>
          ${projects.filter((p) => p.id !== node.id).map((p) => `<option value="${esc(p.id)}" ${p.id === node.parent_id ? "selected" : ""}>${esc(p.title || p.id)}</option>`).join("")}
        </select></div>` : ""}
      ${children.length ? `<div class="kb-mem-h"><span>${esc(t("kb.childrenTitle", "子项目"))}<span class="muted">${children.length}</span></span></div>
        <div>${children.map((c) => `<button type="button" class="kb-map-list-btn" data-kb-map-select="${esc(c.id)}">${ico(c.kind === "topic" ? "lightbulb" : "folder")}<span>${esc(c.title || c.id)}</span></button>`).join("")}</div>` : ""}
      <div data-kb-map-sources></div>
      <div style="margin-top:14px"><button type="button" class="btn small primary" id="kb-map-open">${ico("arrow-up-right")}<span>${esc(t("kb.openArchive", "在知识库中打开"))}</span></button></div>`;
    const sourceSlot = host.querySelector?.("[data-kb-map-sources]");
    if (!sourceSlot) return;
    try {
      const data = await h().api.sources(node.id);
      if (!sourceSlot.isConnected || !data.sources?.length) return;
      sourceSlot.innerHTML = `<details class="kb-material">
        <summary>${esc(t("kb.sectionSources", "来源"))} <span class="muted">${data.sources.length}</span></summary>
        ${data.sources.map((source) => `<button type="button" class="kb-map-list-btn" data-kb-map-source="${esc(source.id)}">${ico("link")}<span>${esc(source.title)}</span></button>
          ${source.evidence ? `<blockquote class="kb-source-evidence">${esc(source.evidence)}</blockquote>` : ""}`).join("")}</details>`;
    } catch (err) {
      if (sourceSlot.isConnected) sourceSlot.textContent = err.message;
    }
  }

  function fitZoom() {
    const st = h().state;
    const wrap = shared.$("#kb-map-canvas");
    const layout = st.map._layout;
    if (!wrap || !layout) { st.map.zoom = 1; return; }
    const availW = Math.max(120, wrap.clientWidth - 48);
    const availH = Math.max(120, wrap.clientHeight - 48);
    st.map.zoom = Math.min(1.6, Math.max(0.6, Math.min(availW / layout.width, availH / layout.height)));
  }

  /** Shows another view: the one shown stays as it is; a new one starts unselected, folded and fitted. */
  async function pickMode(mode) {
    const st = h().state;
    if (mode === st.map.mode) return;
    st.map.mode = mode;
    st.map.selected = "root";
    st.map.collapsed = new Set();
    shared.kbTopicsReset();
    await renderKBMap();
  }

  // The canvas and inspector rebuild their innerHTML on every selection, so
  // listeners live once on document and dispatch through data attributes.
  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    document.addEventListener("click", (ev) => {
      if (!h().hashWantsMap() || !shared.$("#kb-map-canvas")) return;
      const st = h().state;
      const toggle = ev.target.closest?.("[data-kb-map-toggle]");
      if (toggle && toggle.closest("#kb-map-inner")) {
        ev.stopPropagation();
        const id = toggle.dataset.kbMapToggle;
        if (st.map.collapsed.has(id)) st.map.collapsed.delete(id);
        else st.map.collapsed.add(id);
        drawCanvas();
        return;
      }
      const canvasPick = ev.target.closest?.("#kb-map-inner [data-kb-map-select]");
      if (canvasPick) {
        st.map.selected = canvasPick.dataset.kbMapSelect;
        // On phones the inspector is a bottom sheet that must rise for any node.
        st.map.sheet = true;
        drawCanvas();
        void drawInspector();
        return;
      }
      const inspectorPick = ev.target.closest?.("#kb-map-inspector [data-kb-map-select]");
      if (inspectorPick) {
        st.map.selected = inspectorPick.dataset.kbMapSelect;
        st.map.sheet = true;
        drawCanvas();
        void drawInspector();
        return;
      }
      const b = ev.target.closest("button");
      if (!b) return;
      if (b.id === "kb-sheet-close") {
        st.map.sheet = false;
        void renderKBMap();
      } else if (b.id === "kb-map-back") {
        st.map.sheet = false;
        void shared.kbNavigate?.("#/auto/kb");
      } else if (b.dataset.kbMapMode) {
        pickMode(b.dataset.kbMapMode).catch((err) => shared.toast?.(err.message, "attn"));
      } else if (b.hasAttribute?.("data-kb-map-retry")) {
        void renderKBMap();
      } else if (st.map.mode === "topics" && /^kb-z-(in|out|fit)$/.test(b.id)) {
        shared.kbTopicsZoom(b.id.slice(5));
      } else if (b.id === "kb-z-in") {
        st.map.zoom = Math.min(1.6, +(st.map.zoom + 0.15).toFixed(2));
        void renderKBMap();
      } else if (b.id === "kb-z-out") {
        st.map.zoom = Math.max(0.6, +(st.map.zoom - 0.15).toFixed(2));
        void renderKBMap();
      } else if (b.id === "kb-z-fit") {
        fitZoom();
        void renderKBMap();
      } else if (b.id === "kb-map-open" || b.dataset.kbMapSource) {
        const id = b.dataset.kbMapSource || st.map.selected;
        if (!id || id === "root") return;
        // Clear any leftover search so the library list matches the archive
        // opened here instead of showing a stale query with zero matching rows.
        st.selectedId = id;
        st.explicitSelect = id;
        st.mobileDetail = true;
        st.query = "";
        st.search.results = null;
        st.search.loading = false;
        void shared.kbNavigate?.("#/auto/kb");
      }
    });
    // The view switch is a radio group: arrows, Home and End move the pick and the focus.
    document.addEventListener("keydown", (ev) => {
      const radio = h().hashWantsMap() && ev.target?.closest?.(".kb-map-bar [data-kb-map-mode]");
      if (!radio) return;
      const modes = ["topics", "tree"], i = modes.indexOf(radio.dataset.kbMapMode), k = ev.key;
      const j = k === "ArrowRight" || k === "ArrowDown" ? (i + 1) % modes.length : k === "ArrowLeft" || k === "ArrowUp" ? (i - 1 + modes.length) % modes.length
        : k === "Home" ? 0 : k === "End" ? modes.length - 1 : -1;
      if (j < 0) return;
      ev.preventDefault();
      pickMode(modes[j]).then(() => shared.$(`.kb-map-bar [data-kb-map-mode="${modes[j]}"]`)?.focus?.(), (err) => shared.toast?.(err.message, "attn"));
    });
    document.addEventListener("change", (ev) => {
      if (!h().hashWantsMap() || !shared.$("#kb-map-canvas")) return;
      const reparent = ev.target.closest?.("#kb-reparent");
      if (!reparent) return;
      const st = h().state;
      const t = h().tt;
      const node = st.map.snapshot?.nodes.find((n) => n.id === st.map.selected);
      if (!node) return;
      const prev = node.parent_id || "";
      void (async () => {
        try {
          await h().api.setParent(node.id, reparent.value);
          node.parent_id = reparent.value;
          st.map.snapshot = null;
          shared.toast?.(t("kb.parentChanged", "已调整父项目", { title: node.title || node.id }), "", {
            action: { label: t("kb.undo", "撤销"), onClick: async () => {
              await h().api.setParent(node.id, prev);
              st.map.snapshot = null;
              if (h().hashWantsMap()) await renderKBMap();
            } },
          });
          const data = await h().api.tree();
          st.map.snapshot = { nodes: data.nodes || [], tree: data.tree || {} };
          drawCanvas();
        } catch (err) {
          shared.toast?.(err.message, "attn");
          reparent.value = prev;
        }
      })();
    });
  }
});
