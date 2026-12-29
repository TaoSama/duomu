// The knowledge map's topics view: the topic → subtopic → point mind map
// (kb-map-layout.js) drawn as SVG, with pinch / ctrl+wheel zoom, drag to pan,
// tap to select, double tap or the round toggle to open and close (the node
// toggled stays put on screen), and the side panel (app-kb-map-panel.js).
// Drawing and interaction ported from Persona (github.com/nwverse/persona
// v0.17.0, MIT License, Copyright (c) 2026 nwverse; web/vendor/kb-map-LICENSE.txt):
// web/src/views/knowledge/KnowledgeMap.tsx.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderKBTopics() { return renderKBTopics; },
    get kbTopicsZoom() { return zoomButton; },
    get kbTopicsReset() { return reset; },
  };

  const { esc } = shared;
  const h = () => shared.kbHelpers;
  const M = () => globalThis.duomuKBMapLayout;
  // Branch tones on Duomu tokens: the three rotating branch colors, and a tint toward the surface.
  const TONE = { accent: "var(--info)", green: "var(--ok)", orange: "var(--attn)" };
  const tint = (c, p) => `color-mix(in srgb, ${c} ${p}%, var(--bg))`;
  const ZMIN = 0.3, ZMAX = 2.5, ZFLOOR = 0.05, STEP = 1.25, WHEEL_MAX = 25, DRAG = 4, TAP_SLOP = 10, TAP_LONG = 500, FIRST_MIN = 0.65, EDGE = 12;

  // One view at a time: the tree it draws (folding lives on its nodes), the layout, the shift that keeps a toggled
  // node in place, the zoom, the selected node.
  const view = { data: null, root: null, L: null, at: new Map(), shift: { x: 0, y: 0 }, zoom: 1, sel: "", fitted: false, byId: new Map(), parents: new Map() };
  let bound = false;

  const host = () => shared.$("#kb-map-canvas");
  const inner = () => shared.$("#kb-map-inner");

  // One of loading, failed (app-kb-map.js shows the error and a retry), empty, or the map; the zoom control and the
  // panel only come with a map.
  async function renderKBTopics(isCurrent) {
    const st = h().state;
    let topics = st.map.topics;
    if (!topics) {
      const el = inner();
      if (el) el.innerHTML = `<div class="kb-empty" role="status"><p>${esc(h().tt("common.loading", "加载中…"))}</p></div>`;
      const data = await h().api.map();
      if (!isCurrent()) return;
      topics = data.topics || [];
      if (!data.partial) st.map.topics = topics;
    }
    if (view.data !== topics) {
      view.data = topics;
      view.root = view.data.length ? M().buildTopicMap(view.data) : null;
      Object.assign(view, { L: null, shift: { x: 0, y: 0 }, zoom: 1, sel: "", fitted: false });
      index();
    } else view.fitted = false;
    bind();
    if (!view.root) {
      const el = inner();
      if (el) el.innerHTML = `<div class="kb-empty"><div class="kb-empty-ico">${shared.ico("lightbulb")}</div>
        <h3>${esc(h().tt("kb.mapTopicsEmpty", "暂无主题"))}</h3><p>${esc(h().tt("kb.mapTopicsEmptyBody", ""))}</p></div>`;
      return;
    }
    for (const sel of [".kb-map-zoom", "#kb-map-inspector"]) { const el = shared.$(sel); if (el) el.hidden = false; }
    relayout();
    draw();
    panel();
    firstFit();
  }

  /** The next render rebuilds the map: unselected, folded as at first, fitted around the root. */
  function reset() {
    view.data = null;
  }

  function index() {
    view.byId = new Map();
    view.parents = new Map();
    if (view.root) M().walk(view.root, (n, p) => { view.byId.set(n.id, n); view.parents.set(n.id, p); });
  }

  /** A new layout, moved so the node `keep` (its drawn place before the change) stays where it was. */
  function relayout(keep) {
    view.L = M().layout(view.root);
    view.at = new Map(view.L.placed.map((x) => [x.node.id, x]));
    const p = keep && view.at.get(keep.id);
    if (p) view.shift = { x: keep.x - p.x, y: keep.y - p.y };
  }

  // Nothing picked means the root.
  const isSel = (id) => id === (view.sel || view.root.id);

  const drawnOf = (id) => {
    const p = view.at?.get(id);
    return p ? { id, x: p.x + view.shift.x, y: p.y + view.shift.y } : null;
  };

  function ribbon(x1, y1, x2, y2, w1, w2) {
    const m = (x1 + x2) / 2;
    return `M${x1},${y1 - w1 / 2} C${m},${y1 - w1 / 2} ${m},${y2 - w2 / 2} ${x2},${y2 - w2 / 2} L${x2},${y2 + w2 / 2} C${m},${y2 + w2 / 2} ${m},${y1 + w1 / 2} ${x1},${y1 + w1 / 2} Z`;
  }

  // An icon inside the drawing: the Lucide paths scaled from their 24-unit box.
  function icon(name, x, y, size, stroke, color) {
    const paths = (globalThis.duomuIcons?.svg(name) || "").replace(/^<svg[^>]*>|<\/svg>$/g, "");
    return `<g class="kbm-ico" transform="translate(${x},${y}) scale(${size / 24})" color="${color}" fill="none" stroke="currentColor" stroke-width="${stroke}" stroke-linecap="round" stroke-linejoin="round">${paths}</g>`;
  }

  function spoken(n) {
    if (n.point) return `${M().pointKindLabel(n.point.kind)}: ${n.title}`;
    return n.meta ? `${n.title} · ${n.meta}` : n.title;
  }

  /** The selection ring: around the root's disc, or around a box. */
  function ring(n, p) {
    const { w, h: ht } = p.box;
    return n.kind === "root"
      ? `<circle class="kbm-ring" cx="${w / 2}" cy="${ht / 2}" r="58" fill="none" stroke="var(--info)" stroke-width="2.2"/>`
      : `<rect class="kbm-ring" x="-3" y="-3" width="${w + 6}" height="${ht + 6}" rx="${ht / 2 + 3}" fill="none" stroke="var(--fg)" stroke-width="2.2"/>`;
  }

  function shape(n, p, selected) {
    const { w, h: ht } = p.box, c = TONE[n.tone];
    const sel = selected ? ring(n, p) : "";
    switch (n.kind) {
      case "root":
        return `<circle cx="${w / 2}" cy="${ht / 2}" r="62" fill="none" stroke="var(--fg)" stroke-opacity=".1" stroke-width="8"/>
          <circle cx="${w / 2}" cy="${ht / 2}" r="54" fill="var(--fg)"/>
          ${icon("lightbulb", w / 2 - 11, ht / 2 - 36, 22, 2, "var(--bg)")}
          <text x="${w / 2}" y="${ht / 2 + 7}" text-anchor="middle" font-size="17" font-weight="650" fill="var(--bg)">${esc(M().clip(n.title, 17, 650, 96))}</text>
          <text x="${w / 2}" y="${ht / 2 + 25}" text-anchor="middle" font-size="11" fill="var(--bg)" fill-opacity=".7">${esc(n.meta)}</text>${sel}`;
      case "branch":
        return `<rect width="${w}" height="${ht}" rx="22" fill="${c}"/>
          <circle cx="22" cy="${ht / 2}" r="14" fill="var(--bg)" fill-opacity=".22"/>
          ${icon("lightbulb", 13, ht / 2 - 9, 18, 2.2, "var(--bg)")}
          <text x="44" y="${ht / 2 + 5.5}" font-size="15" font-weight="650" fill="var(--bg)">${esc(p.box.lines[0])}</text>
          <text x="${w - 16}" y="${ht / 2 + 4.5}" text-anchor="end" font-size="12" font-weight="600" fill="var(--bg)" fill-opacity=".85">${esc(n.meta)}</text>${sel}`;
      case "point": {
        const label = M().pointKindLabel(n.point.kind), tag = M().tw(label, 11, 600) + 14, warn = M().pointWarns(n.point.kind);
        return `<rect width="${w}" height="${ht}" rx="8" fill="var(--bg)" stroke="var(--line)"/>
          <rect x="8" y="6" width="${tag}" height="16" rx="8" fill="${warn ? "var(--attn-soft)" : tint(c, 14)}"/>
          <text x="${8 + tag / 2}" y="17.6" text-anchor="middle" font-size="11" font-weight="600" fill="${warn ? "var(--attn)" : "var(--fg-2)"}">${esc(label)}</text>
          ${p.box.lines.map((l, i) => `<text x="${8 + tag + 8}" y="${18.5 + i * 17}" font-size="12" fill="var(--fg)">${esc(l)}</text>`).join("")}${sel}`;
      }
      default:
        return `<rect width="${w}" height="${ht}" rx="14" fill="${tint(c, 13)}"/>
          ${icon(n.icon === "light" ? "lightbulb" : "book-open", 9, ht / 2 - 7, 14, 2, c)}
          <text x="28" y="${ht / 2 + 4.3}" font-size="12.5" font-weight="600" fill="var(--fg)">${esc(p.box.lines[0])}</text>
          ${n.meta ? `<text x="${w - 12}" y="${ht / 2 + 4}" text-anchor="end" font-size="11" fill="var(--fg-3)">${esc(n.meta)}</text>` : ""}${sel}`;
    }
  }

  function drawing() {
    const L = M().moved(view.L, view.shift), t = h().tt;
    const edges = M().links(L).map(({ node: n, depth: d, x1, y1, x2, y2 }) => {
      const w1 = d === 1 ? 12 : d === 2 ? 4.5 : 2.2, w2 = d === 1 ? 5 : d === 2 ? 2 : 1.1;
      return `<path class="kbm-edge" data-kbm-edge="${n.id}" d="${ribbon(x1, y1, x2, y2, w1, w2)}" fill="${TONE[n.tone]}" fill-opacity="${d === 1 ? 0.85 : d === 2 ? 0.5 : 0.35}"/>`;
    });
    const nodes = [];
    for (const p of L.placed) {
      // Nothing picked means the root: its panel shows and it draws as selected.
      const n = p.node, sel = isSel(n.id);
      const expanded = n.kids.length && p.depth > 0 ? ` aria-expanded="${!n.collapsed}"` : "";
      nodes.push(`<g class="kbm-node" data-kbm-node="${n.id}" role="button" tabindex="0" aria-label="${esc(spoken(n))}" aria-pressed="${sel}"${expanded} style="transform:translate(${p.x}px,${p.y - p.box.h / 2}px)"><g>${shape(n, p, sel)}</g></g>`);
      if (n.kids.length && p.depth > 0) {
        const R = p.side === "R", lab = n.collapsed ? `+${n.kids.length}` : "−";
        const r = n.collapsed ? Math.max(9, M().tw(lab, 10, 650) / 2 + 5) : 8;
        const tx = R ? p.x + p.box.w + 11 : p.x - 11;
        const label = t(n.collapsed ? "kb.mapExpand" : "kb.mapCollapse", n.collapsed ? "展开「{name}」" : "收起「{name}」", { name: n.title });
        nodes.push(`<g class="kbm-toggle" data-kbm-toggle="${n.id}" role="button" aria-label="${esc(label)}" style="transform:translate(${tx}px,${p.y}px)">
          <rect class="kbm-toggle-hit" x="${-r - 6}" y="-15" width="${2 * r + 12}" height="30" fill="transparent" style="--kbm-hw:${r + 6}px"/>
          <rect x="${-r}" y="-9" width="${2 * r}" height="18" rx="9" fill="${n.collapsed ? TONE[n.tone] : "var(--bg)"}" stroke="${TONE[n.tone]}" stroke-width="1.3"/>
          <text y="3.6" text-anchor="middle" font-size="10" font-weight="650" fill="${n.collapsed ? "var(--bg)" : TONE[n.tone]}">${lab}</text></g>`);
      }
    }
    return edges.join("") + nodes.join("");
  }

  const keyOf = (g) => ["node", "toggle", "edge"].map((k) => g.getAttribute(`data-kbm-${k}`) && `${k}:${g.getAttribute(`data-kbm-${k}`)}`).find(Boolean);

  // Draws the map. Nodes and links that were already on screen slide from where they were (transform and path `d`
  // transitions, kept off under reduced motion), as when a branch opens or closes. A focused node keeps the focus.
  function draw() {
    const el = inner(), L = view.L;
    if (!el || !L) return;
    const focused = document.activeElement?.closest?.("#kb-map-inner [data-kbm-node]")?.dataset.kbmNode;
    const before = new Map();
    for (const g of el.querySelectorAll?.("[data-kbm-node],[data-kbm-toggle],[data-kbm-edge]") || []) {
      before.set(keyOf(g), g.style?.transform || g.getAttribute("d"));
    }
    el.classList?.add("kbm-pad");
    el.innerHTML = `<svg data-map="" class="kbm-svg" role="group" aria-label="${esc(h().tt("kb.mapLabel", "思维导图：{name}", { name: view.root.title }))}"
      style="--kbm-zoom:${view.zoom};width:${L.width * view.zoom}px;height:${L.height * view.zoom}px" viewBox="${view.shift.x} ${view.shift.y} ${L.width} ${L.height}" overflow="visible">${drawing()}</svg>`;
    if (focused) el.querySelector?.(`[data-kbm-node="${focused}"]`)?.focus?.({ preventScroll: true });
    if (!before.size) return;
    const moving = [];
    for (const g of el.querySelectorAll?.("[data-kbm-node],[data-kbm-toggle],[data-kbm-edge]") || []) {
      const edge = g.getAttribute("data-kbm-edge");
      const old = before.get(keyOf(g));
      if (!old) continue;
      if (edge) {
        const next = g.getAttribute("d");
        if (old === next) continue;
        g.style.d = `path("${old}")`;
        moving.push(() => { g.style.d = `path("${next}")`; });
      } else {
        const next = g.style.transform;
        if (old === next) continue;
        g.style.transform = old;
        moving.push(() => { g.style.transform = next; });
      }
    }
    if (!moving.length) return;
    void el.getBoundingClientRect?.();
    moving.forEach((f) => f());
  }

  // ── zoom and pan ────────────────────────────────────
  const fits = () => {
    const el = host();
    return el && view.L ? Math.min((el.clientWidth - 24) / view.L.width, (el.clientHeight - 24) / view.L.height) : 1;
  };
  const floor = () => Math.max(ZFLOOR, Math.min(ZMIN, fits()));
  /** Where the map starts inside the host's scrolled content. */
  function origin(el) {
    const r = el.getBoundingClientRect(), m = el.querySelector("svg[data-map]")?.getBoundingClientRect() ?? r;
    return { px: m.left - r.left + el.scrollLeft, py: m.top - r.top + el.scrollTop };
  }
  /** Zooms to `next` keeping the map point under (clientX, clientY) (the view's middle by default) where it is; with
   *  `at`, map point `at` goes to the view's middle. Only the drawing is resized; the layout stays. */
  function zoomAt(next, clientX, clientY, at) {
    const el = host();
    if (!el || !view.L) return;
    const z = Math.min(ZMAX, Math.max(Math.min(floor(), view.zoom), next));
    const r = el.getBoundingClientRect(), o = origin(el);
    let a;
    if (at) a = { x: el.clientWidth / 2, y: el.clientHeight / 2, mx: at.mx, my: at.my };
    else {
      if (Math.abs(z - view.zoom) < 0.001) return;
      const x = (clientX ?? r.left + el.clientWidth / 2) - r.left, y = (clientY ?? r.top + el.clientHeight / 2) - r.top;
      a = { x, y, mx: (el.scrollLeft + x - o.px) / view.zoom, my: (el.scrollTop + y - o.py) / view.zoom };
    }
    setZoom(z);
    el.scrollLeft = o.px + a.mx * z - a.x;
    el.scrollTop = o.py + a.my * z - a.y;
  }
  function setZoom(z) {
    view.zoom = z;
    const svg = inner()?.querySelector?.("svg[data-map]");
    if (svg && view.L) {
      svg.style.setProperty?.("--kbm-zoom", String(z));
      svg.style.width = `${view.L.width * z}px`;
      svg.style.height = `${view.L.height * z}px`;
    }
    const label = shared.$("#kb-zoom-label");
    if (label) label.textContent = `${Math.round(z * 100)}%`;
  }
  const fitAll = () => view.L && zoomAt(Math.min(1, fits()), undefined, undefined, { mx: view.L.width / 2, my: view.L.height / 2 });
  function zoomButton(action) {
    if (action === "in") zoomAt(view.zoom * STEP);
    else if (action === "out") zoomAt(view.zoom / STEP);
    else fitAll();
  }
  // First paint: shrink to fit (not below 65%), then center on the root.
  function firstFit() {
    const el = host();
    if (!el || view.fitted || !view.L || !el.clientWidth) return;
    view.fitted = true;
    setZoom(Math.max(FIRST_MIN, Math.min(1, (el.clientWidth - 24) / view.L.width, (el.clientHeight - 24) / view.L.height)));
    const o = origin(el);
    let left = o.px + (view.L.cx - view.shift.x) * view.zoom - el.clientWidth / 2;
    // On a small touch screen, do not leave one side blank while the other is cut off.
    if (shared.touchMQ?.matches) {
      const start = o.px - EDGE, spare = view.L.width * view.zoom + EDGE * 2 - el.clientWidth;
      left = spare > 0 ? Math.min(Math.max(left, start), start + spare) : start + spare / 2;
    }
    el.scrollLeft = left;
    el.scrollTop = o.py + (view.L.cy - view.shift.y) * view.zoom - el.clientHeight / 2;
  }

  // ── selection and folding ───────────────────────────
  function toggle(id) {
    const n = view.byId.get(id), el = host();
    if (!n?.kids.length) return;
    const keep = drawnOf(id), before = view.shift;
    n.collapsed = !n.collapsed;
    relayout(keep);
    draw();
    if (el) {
      el.scrollLeft -= (view.shift.x - before.x) * view.zoom;
      el.scrollTop -= (view.shift.y - before.y) * view.zoom;
    }
  }
  // Picking moves the selection ring and nothing else: the node clicked stays in the document, so a double click
  // still reaches it, and the focus stays put.
  function select(id) {
    const was = view.sel || view.root.id;
    view.sel = id;
    if (id !== was) for (const nid of [was, id]) {
      const g = inner()?.querySelector?.(`[data-kbm-node="${nid}"]`), p = view.at.get(nid);
      if (!g || !p) continue;
      const on = isSel(nid);
      g.setAttribute("aria-pressed", String(on));
      g.querySelector?.(".kbm-ring")?.remove();
      if (on) g.firstElementChild?.insertAdjacentHTML?.("beforeend", ring(p.node, p));
    }
    panel();
  }
  /** Opened from the side panel: its branch opens, and the map brings it to the middle. */
  function reveal(id) {
    const n = view.byId.get(id);
    if (!n) return;
    for (let p = view.parents.get(id); p; p = view.parents.get(p.id)) p.collapsed = false;
    view.sel = id;
    relayout(drawnOf(id));
    draw();
    panel();
    const el = host(), p = view.at.get(id);
    if (!el || !p) return;
    const o = origin(el);
    el.scrollTo?.({ left: o.px + (p.x + p.box.w / 2) * view.zoom - el.clientWidth / 2, top: o.py + p.y * view.zoom - el.clientHeight / 2,
      behavior: matchMedia?.("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
  }
  function panel() {
    const aside = shared.$("#kb-map-inspector");
    if (!aside || !view.root) return;
    aside.classList?.add("kbm-panel");
    aside.innerHTML = shared.kbTopicsPanel(view.byId.get(view.sel) || view.root, view.root, view.parents);
  }

  /** Nearest toggle whose transparent hit target covers (x, y). */
  function nearestToggle(under, x, y, fallback = null) {
    const dist = (g) => {
      const r = (g.querySelector("rect:not(.kbm-toggle-hit)") || g).getBoundingClientRect();
      return Math.hypot(r.left + r.width / 2 - x, r.top + r.height / 2 - y);
    };
    const near = under.filter((e) => e.classList?.contains("kbm-toggle-hit"))
      .map((e) => { const g = e.closest("#kb-map-inner [data-kbm-toggle]"); return [g, g ? dist(g) : Infinity]; })
      .reduce((a, b) => (b[1] < a[1] ? b : a), [fallback, Infinity]);
    return near[0] ? { tg: near[0] } : {};
  }

  /** The node whose shape is under the point. A picked node's ring does not count: it reaches past the shape, into
   *  the toggle's target. */
  const nodeUnder = (under) => under.map((e) => (e.classList?.contains("kbm-ring") ? null : e.closest?.("#kb-map-inner [data-kbm-node]"))).find(Boolean);

  /** What a click hit. On a phone the toggles' transparent targets outgrow their buttons (app-kb-map.css): a tap on a
   *  toggle's button toggles it, a tap on a node's shape picks the node, and elsewhere where targets overlap the
   *  toggle whose button is nearest wins. Touch taps resolve this at pointerdown so browser touch-adjustment and
   *  mid-animation slides cannot shift the click onto another node. */
  function target(ev, point) {
    if (point && document.elementsFromPoint) {
      const under = document.elementsFromPoint(point.x, point.y);
      const vis = under.find((e) => {
        const g = e.closest?.("#kb-map-inner [data-kbm-toggle]");
        return g && e !== g && !e.classList?.contains("kbm-toggle-hit");
      });
      if (vis) return { tg: vis.closest("#kb-map-inner [data-kbm-toggle]") };
      const nd = nodeUnder(under);
      if (nd) return { nd };
      return nearestToggle(under, point.x, point.y);
    }
    const tg = ev.target?.closest?.("#kb-map-inner [data-kbm-toggle]");
    if (!tg) return { nd: ev.target?.closest?.("#kb-map-inner [data-kbm-node]") };
    if (!ev.target.classList?.contains("kbm-toggle-hit") || !document.elementsFromPoint || ev.clientX == null) return { tg };
    const under = document.elementsFromPoint(ev.clientX, ev.clientY);
    const nd = nodeUnder(under);
    if (nd) return { nd };
    return nearestToggle(under, ev.clientX, ev.clientY, tg);
  }

  function bind() {
    if (bound) return;
    bound = true;
    const live = () => h().hashWantsMap() && h().state.map.mode === "topics" && view.root && shared.$("#kb-map-canvas");
    let drag = null, swallow = false;
    const touches = new Map();
    let pinch = null, tap = null, tapClick = null, multiTouch = false, rejectTimer = 0;
    const rejectTap = () => { tapClick = false; clearTimeout(rejectTimer); rejectTimer = setTimeout(() => { if (tapClick === false) tapClick = null; }, 400); };
    const spread = () => { const [a, b] = [...touches.values()]; return { d: Math.hypot(a.x - b.x, a.y - b.y), mx: (a.x + b.x) / 2, my: (a.y + b.y) / 2 }; };
    const shifted = (ev, el) => Math.hypot(ev.clientX - tap.x, ev.clientY - tap.y) >= TAP_SLOP
      || (el && Math.hypot(el.scrollLeft - tap.sx, el.scrollTop - tap.sy) >= DRAG);
    const inHost = (ev) => live() && ev.target?.closest?.("#kb-map-canvas");
    document.addEventListener("click", (ev) => {
      if (!live()) return;
      const onCanvas = !!ev.target?.closest?.("#kb-map-canvas");
      if (swallow && onCanvas) { swallow = false; ev.stopPropagation(); ev.preventDefault(); return; }
      let hit = null;
      if (onCanvas && (!ev.pointerType || ev.pointerType === "touch") && ev.detail !== 0) {
        if (multiTouch || touches.size > 0) { ev.stopPropagation(); ev.preventDefault(); return; }
        if (tapClick !== null) {
          hit = tapClick;
          tapClick = null;
          clearTimeout(rejectTimer);
          if (!hit) { ev.stopPropagation(); ev.preventDefault(); return; }
        }
      }
      const { tg, nd } = hit || target(ev);
      if (hit?.node && view.at.get(hit.node.id)?.node !== hit.node) { ev.stopPropagation(); return; }
      if (tg) { ev.stopPropagation(); toggle(tg.dataset.kbmToggle); return; }
      if (nd) { ev.stopPropagation(); select(nd.dataset.kbmNode); return; }
      const open = ev.target?.closest?.("#kb-map-inspector [data-kbm-reveal]");
      if (open) { ev.stopPropagation(); reveal(open.dataset.kbmReveal); }
    }, true);
    document.addEventListener("dblclick", (ev) => {
      const nd = live() && ev.target?.closest?.("#kb-map-inner [data-kbm-node]");
      if (nd) toggle(nd.dataset.kbmNode);
    });
    document.addEventListener("keydown", (ev) => {
      const nd = live() && ev.target?.closest?.("#kb-map-inner [data-kbm-node]");
      if (!nd) return;
      const n = view.byId.get(nd.dataset.kbmNode);
      if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); select(n.id); return; }
      if (n.kids.length && ((ev.key === "ArrowRight" && n.collapsed) || (ev.key === "ArrowLeft" && !n.collapsed))) { ev.preventDefault(); toggle(n.id); return; }
      // + / = zooms in a step around the focused node, - / _ out, 0 fits; ⌘/Ctrl combinations stay the browser's.
      if (ev.metaKey || ev.ctrlKey || ev.altKey) return;
      const step = ev.key === "+" || ev.key === "=" ? STEP : ev.key === "-" || ev.key === "_" ? 1 / STEP : ev.key === "0" ? 0 : null;
      if (step === null) return;
      ev.preventDefault();
      if (!step) { fitAll(); return; }
      const el = host(), r = nd.getBoundingClientRect(), v = el.getBoundingClientRect();
      zoomAt(view.zoom * step, Math.min(Math.max(r.left + r.width / 2, v.left), v.left + el.clientWidth), Math.min(Math.max(r.top + r.height / 2, v.top), v.top + el.clientHeight));
    });
    document.addEventListener("wheel", (ev) => {
      if (!inHost(ev) || (!ev.ctrlKey && !ev.metaKey)) return;
      ev.preventDefault();
      const dy = ev.deltaY * (ev.deltaMode === 1 ? 16 : ev.deltaMode === 2 ? 400 : 1);
      zoomAt(view.zoom * Math.exp(-Math.max(-WHEEL_MAX, Math.min(WHEEL_MAX, dy)) * 0.01), ev.clientX, ev.clientY);
    }, { passive: false });
    let base = 1;
    document.addEventListener("gesturestart", (ev) => { if (inHost(ev)) { ev.preventDefault(); base = view.zoom; } });
    document.addEventListener("gesturechange", (ev) => { if (inHost(ev)) { ev.preventDefault(); zoomAt(base * ev.scale, ev.clientX, ev.clientY); } });
    // A mouse press that moves past DRAG pans the map and swallows its click; touch pans by itself (touch-action),
    // two fingers pinch.
    document.addEventListener("pointerdown", (ev) => {
      if (ev.pointerType !== "touch") {
        tap = null; tapClick = null; multiTouch = false;
        const el = ev.pointerType === "mouse" && inHost(ev) && host();
        if (!el) return;
        const r = el.getBoundingClientRect();
        if (ev.button === 0 && ev.clientX - r.left < el.clientWidth && ev.clientY - r.top < el.clientHeight) drag = { id: ev.pointerId, x: ev.clientX, y: ev.clientY, sx: el.scrollLeft, sy: el.scrollTop, moved: false };
        return;
      }
      const el = inHost(ev) && host();
      if (!el) {
        if (touches.size > 0) { multiTouch = true; tap = null; }
        else tapClick = null;
        return;
      }
      if (touches.size === 0) { multiTouch = false; tapClick = null; }
      touches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
      if (touches.size === 1 && !multiTouch) {
        tap = { id: ev.pointerId, x: ev.clientX, y: ev.clientY, sx: el.scrollLeft, sy: el.scrollTop, at: ev.timeStamp || Date.now(), moved: false, hit: target(ev, { x: ev.clientX, y: ev.clientY }) };
        const g = tap.hit.tg || tap.hit.nd;
        if (g) tap.hit.node = view.byId.get(g.dataset.kbmToggle || g.dataset.kbmNode);
      } else {
        multiTouch = true;
        tap = null;
        if (touches.size === 2) pinch = { d: spread().d || 1, z: view.zoom };
      }
    });
    document.addEventListener("pointermove", (ev) => {
      if (!drag && !touches.has(ev.pointerId)) return;
      const el = host();
      if (drag && ev.pointerId === drag.id && el) {
        const dx = ev.clientX - drag.x, dy = ev.clientY - drag.y;
        if (!drag.moved && Math.hypot(dx, dy) < DRAG) return;
        if (!drag.moved) { drag.moved = true; el.setPointerCapture?.(ev.pointerId); el.classList?.add("kbm-grabbing"); }
        el.scrollLeft = drag.sx - dx;
        el.scrollTop = drag.sy - dy;
        return;
      }
      if (!touches.has(ev.pointerId)) return;
      touches.set(ev.pointerId, { x: ev.clientX, y: ev.clientY });
      if (tap && ev.pointerId === tap.id && !tap.moved && shifted(ev, el)) tap.moved = true;
      if (pinch && touches.size === 2) { const s = spread(); zoomAt(pinch.z * (s.d / pinch.d), s.mx, s.my); }
    });
    const up = (ev) => {
      if (drag && ev.pointerId === drag.id) {
        if (drag.moved && ev.type === "pointerup") { swallow = true; setTimeout(() => { swallow = false; }, 0); }
        host()?.classList?.remove("kbm-grabbing");
        drag = null;
        return;
      }
      if (!touches.has(ev.pointerId)) return;
      touches.delete(ev.pointerId);
      if (touches.size < 2) pinch = null;
      if (tap && ev.pointerId === tap.id) {
        const moved = tap.moved || shifted(ev, host());
        const longPress = (ev.timeStamp || Date.now()) - tap.at >= TAP_LONG;
        if (ev.type === "pointerup" && !multiTouch && !moved && !longPress) { clearTimeout(rejectTimer); tapClick = tap.hit; }
        else rejectTap();
        tap = null;
      } else if (touches.size === 0 && multiTouch) {
        rejectTap();
      }
      if (touches.size === 0) multiTouch = false;
    };
    document.addEventListener("pointerup", up);
    document.addEventListener("pointercancel", up);
  }
});
