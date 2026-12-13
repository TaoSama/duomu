// The knowledge map's topics view as data: topics → subtopics → knowledge
// points in a two-sided mind map, and its layout. Ported from Persona
// (github.com/nwverse/persona v0.17.0, MIT License, Copyright (c) 2026
// nwverse; web/vendor/kb-map-LICENSE.txt): web/src/lib/kb-map.ts (buildTopicMap, layout, links, moved),
// web/src/lib/kb-points.ts (groupPoints) and the text measuring of
// web/src/views/knowledge/KnowledgeMap.tsx. Pure apart from measuring text on
// a canvas; nothing here touches the page.
(() => {
  const tx = (k, zh, v) => globalThis.CollieI18n ? globalThis.CollieI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;

  // ── points ──────────────────────────────────────────
  const POINT_KINDS = ["concept", "decision", "practice", "pitfall", "fact", "question"];
  const KIND_LABEL = {
    concept: ["kb.pointConcept", "概念"], decision: ["kb.pointDecision", "决策"], practice: ["kb.pointPractice", "做法"],
    pitfall: ["kb.pointPitfall", "避坑"], fact: ["kb.pointFact", "事实"], question: ["kb.pointQuestion", "待定"],
  };
  /** A point's kind as a word; an unknown kind as "Point". */
  function pointKindLabel(k) {
    const l = KIND_LABEL[k];
    return l ? tx(l[0], l[1]) : tx("kb.pointPlain", "知识点");
  }
  /** Pitfalls and open questions are what to watch out for: they get the warning tone. */
  const pointWarns = (k) => k === "pitfall" || k === "question";

  /** A topic's points: the ones directly under the topic, then one group per subtopic in first-seen order. */
  function groupPoints(points) {
    const root = { path: [], points: [], groups: [] };
    for (const p of points || []) {
      if (!p?.text) continue;
      let g = root;
      for (const raw of p.path || []) {
        const name = typeof raw === "string" ? raw.trim() : "";
        if (!name) continue;
        let next = g.groups.find((x) => x.path[x.path.length - 1] === name);
        if (!next) g.groups.push((next = { path: [...g.path, name], points: [], groups: [] }));
        g = next;
      }
      g.points.push(p);
    }
    return root;
  }
  const groupSize = (g) => g.points.length + g.groups.reduce((n, x) => n + groupSize(x), 0);

  /** A point's sources the topic names (unknown ones are left out: no raw ids on the page). */
  function pointSources(p, links) {
    const seen = new Set(), out = [];
    for (const s of p.sources || []) {
      const e = (links || []).find((l) => l.kind === s.kind && l.id === s.id), key = `${s.kind}/${s.id}`;
      if (e && !seen.has(key)) { seen.add(key); out.push(e); }
    }
    return out;
  }

  // ── topic map ───────────────────────────────────────
  /** How much map height (px at 100%) what opens at first may add: about three views at the opening 65% zoom. */
  const OPEN_BUDGET = 3200;
  /** A row's height under an open branch: a subtopic or "Other" (28 + 12), a point (44 + 12). */
  const ROW = { other: 40, point: 56 };
  /** Topics with more loose points than this, beside subtopics, keep them under one closed "Other". */
  const LOOSE_SHOWN = 3;
  /** How many of the biggest topics open at first, at most. */
  const OPEN_TOPICS = 6;
  const TONES = ["accent", "green", "orange"];

  const rowsHeight = (kids) => kids.reduce((h, k) => h + (k.point ? ROW.point : ROW.other), 0);

  let seq = 0;
  const node = (title, kind, tone, kids = [], extra = {}) => ({ id: `m${++seq}`, title, kind, tone, kids, ...extra });

  const topicSize = (x) => groupSize(groupPoints(x.points));

  /** The root, one branch per topic (split between the sides by size), subtopics, points. At first the biggest
   * topics open onto their subtopics, every subtopic closed, as many as OPEN_BUDGET allows. */
  function buildTopicMap(topics) {
    seq = 0;
    widths.clear();
    const size = new Map(topics.map((x) => [x, topicSize(x)]));
    const order = [...topics].sort((a, b) => size.get(b) - size.get(a) || a.name.localeCompare(b.name));
    const pointNode = (p, tone, links) => node(p.text, "point", tone, [], { point: p, wrap: true, links });
    const group = (g, name, tone, depth, links, extra) => {
      const subs = g.groups.map((x) => group(x, x.path[x.path.length - 1], tone, depth + 1, links, {}));
      const points = g.points.map((p) => pointNode(p, tone, links));
      // Beside subtopics, a handful of loose points stay; more go under one closed "Other".
      const kids = subs.length && points.length > LOOSE_SHOWN
        ? [...subs, node(tx("kb.mapOther", "其他"), "topic", tone, points, { meta: String(points.length), isTopic: true, collapsed: true, body: tx("kb.mapOtherBody", "直接归属于「{topic}」、未划分至子主题的知识点", { topic: name }) })]
        : [...subs, ...points];
      return node(name, depth === 1 ? "branch" : "topic", tone, kids, { meta: String(groupSize(g)), isTopic: true, collapsed: depth > 1, ...extra });
    };
    const tops = order.map((x, i) => group(groupPoints(x.points), x.name, TONES[i % TONES.length], 1, x.links || [],
      { open: x.id, collapsed: true, icon: "light" }));
    // The biggest open first, at most OPEN_TOPICS, each only when what it shows fits in what is left of OPEN_BUDGET.
    let left = OPEN_BUDGET, opened = 0;
    for (const n of tops) {
      if (opened === OPEN_TOPICS || rowsHeight(n.kids) > left) continue;
      n.collapsed = false;
      opened++;
      left -= rowsHeight(n.kids);
    }
    // Fill the lighter side first, biggest topics first, so the two sides come out about as tall.
    const weight = { R: 0, L: 0 };
    order.forEach((x, i) => {
      const side = weight.R <= weight.L ? "R" : "L";
      tops[i].side = side;
      weight[side] += size.get(x) + 3;
    });
    return node(tx("kb.mapRoot", "知识"), "root", "accent", tops, { view: "topics", meta: tx("kb.mapRootSub", "按主题") });
  }

  function walk(n, f, parent = null, depth = 0) {
    f(n, parent, depth);
    for (const k of n.kids) walk(k, f, n, depth + 1);
  }
  /** Every point under a node, its subtopics included. */
  function pointsUnder(n) {
    const out = [];
    walk(n, (k) => { if (k.point) out.push(k); });
    return out;
  }

  // ── text measuring ──────────────────────────────────
  const ctx = typeof document !== "undefined" ? document.createElement("canvas")?.getContext?.("2d") : null;
  const widths = new Map();
  let family = "";
  function tw(s, px, weight = 400) {
    if (!family && typeof document !== "undefined" && typeof getComputedStyle === "function" && document.body) {
      family = getComputedStyle(document.body).fontFamily || "sans-serif";
    }
    const k = `${px}|${weight}|${s}`;
    let w = widths.get(k);
    if (w === undefined) {
      if (ctx) ctx.font = `${weight} ${px}px ${family || "sans-serif"}`;
      w = ctx ? ctx.measureText(s).width : s.length * px;
      widths.set(k, w);
    }
    return w;
  }
  function clip(s, px, weight, max) {
    if (tw(s, px, weight) <= max) return s;
    let out = s;
    while (out && tw(out + "…", px, weight) > max) out = out.slice(0, -1);
    return out + "…";
  }
  // What a line may break between: a run of spaces, one CJK character, or a word of anything else.
  const CJK = "\\p{Script=Han}\\p{Script=Hiragana}\\p{Script=Katakana}\\p{Script=Hangul}\\u3000-\\u303f\\uff00-\\uffef";
  const TOKENS = new RegExp(`\\s+|[${CJK}]|[^\\s${CJK}]+`, "gu");
  /** `s` in at most `lines` lines of `max` px, the last clipped with "…" when it does not fit. */
  function wrap(s, px, max, lines) {
    const out = [];
    let l = "";
    const full = () => out.length === lines;
    const put = (piece) => {
      if (l && tw(l + piece, px) > max) { out.push(l.trimEnd()); l = piece; } else l += piece;
    };
    for (const tok of s.match(TOKENS) || []) {
      if (full()) break;
      if (/^\s/.test(tok)) { if (l) l += tok; } else if (tw(tok, px) <= max) put(tok);
      else for (const ch of tok) { put(ch); if (full()) break; }
    }
    if (!full()) out.push(l.trimEnd());
    else out[lines - 1] = clip(out[lines - 1] + "…", px, 400, max);
    return out;
  }

  function measure(n) {
    switch (n.kind) {
      case "root": return { w: 108, h: 108, lines: [] };
      case "branch": return { w: 58 + tw(clip(n.title, 15, 650, 260), 15, 650) + 12 + tw(n.meta || "", 12, 600) + 16, h: 44, lines: [clip(n.title, 15, 650, 260)] };
      case "point": {
        const tag = tw(pointKindLabel(n.point.kind), 11, 600) + 14, ls = wrap(n.title, 12, 300, 4);
        return { w: 10 + tag + 8 + Math.max(...ls.map((l) => tw(l, 12))) + 12, h: Math.max(28, 10 + ls.length * 17), lines: ls };
      }
      default: {
        const s = clip(n.title, 12.5, 600, 220);
        return { w: 30 + tw(s, 12.5, 600) + (n.meta ? tw(n.meta, 11) + 12 : 0) + 14, h: 28, lines: [s] };
      }
    }
  }

  // ── layout ──────────────────────────────────────────
  /** Two-sided layout: the root in the middle, its children split by side, columns by depth, each parent centered
   * on its visible children. An open node taller than its children's block keeps its own room. */
  function layout(root, measureNode = measure) {
    const vis = (n) => (n.collapsed ? [] : n.kids);
    const boxes = new Map(), placed = [];
    const rootBox = measureNode(root, 0);
    boxes.set(root, rootBox);
    const sides = { R: { span: 0, cols: [], items: [] }, L: { span: 0, cols: [], items: [] } };
    for (const side of ["R", "L"]) {
      const tops = root.kids.filter((k) => (k.side || "R") === side);
      const maxW = [];
      const size = (n, d) => {
        const b = measureNode(n, d);
        boxes.set(n, b);
        maxW[d] = Math.max(maxW[d] ?? 0, b.w);
        vis(n).forEach((k) => size(k, d + 1));
      };
      tops.forEach((k) => size(k, 1));
      const cols = [0, rootBox.w / 2 + 70];
      for (let d = 1; d < maxW.length; d++) cols[d + 1] = cols[d] + (maxW[d] ?? 0) + (d === 1 ? 64 : 44);
      // `y`: where the next leaf goes; `gap`: the room the last leaf left below itself.
      let y = 0, gap = 0;
      const items = sides[side].items;
      const lay = (n, parent, d) => {
        const ks = vis(n), b = boxes.get(n);
        let cy;
        if (!ks.length) {
          cy = y + b.h / 2;
          gap = d <= 2 ? 12 : 6;
          y += b.h + gap;
        } else {
          const top = y, first = items.length;
          const ys = ks.map((k) => lay(k, n, d + 1));
          cy = (ys[0] + ys[ys.length - 1]) / 2;
          const above = top - (cy - b.h / 2);
          if (above > 0) {
            for (let i = first; i < items.length; i++) items[i].y += above;
            cy += above;
            y += above;
          }
          const below = cy + b.h / 2 - (y - gap);
          if (below > 0) y += below;
        }
        items.push({ node: n, parent, depth: d, side, x: cols[d], y: cy, box: b });
        return cy;
      };
      tops.forEach((k, i) => {
        if (i) y += 34;
        lay(k, root, 1);
      });
      sides[side].span = y;
      sides[side].cols = cols;
    }
    const deepest = (s) => sides[s].items.reduce((m, p) => Math.max(m, sides[s].cols[p.depth] + p.box.w), rootBox.w / 2);
    const left = deepest("L"), right = deepest("R");
    const span = Math.max(sides.R.span, sides.L.span, 320);
    const cx = left + 40, cy = span / 2 + 60;
    for (const side of ["R", "L"]) {
      const off = cy - sides[side].span / 2;
      for (const p of sides[side].items) {
        p.y += off;
        p.x = side === "R" ? cx + p.x : cx - p.x - p.box.w;
        placed.push(p);
      }
    }
    placed.unshift({ node: root, parent: null, depth: 0, side: "R", x: cx - rootBox.w / 2, y: cy, box: rootBox });
    return { placed, width: cx + right + 60, height: span + 120, cx, cy };
  }

  /** The layout moved as a whole by `s`, as the map draws it to keep a toggled node in place. */
  function moved(L, s) {
    if (!s.x && !s.y) return L;
    return { ...L, cx: L.cx + s.x, cy: L.cy + s.y, placed: L.placed.map((p) => ({ ...p, x: p.x + s.x, y: p.y + s.y })) };
  }

  /** Where a link leaves the root's middle (past its rim), and how far past a node's outer edge (beyond its toggle). */
  const ROOT_RIM = 42, LINK_GAP = 20;
  /** Each placed node's link: from its parent's middle height at its outer side to the node's inner side. */
  function links(L) {
    const at = new Map(L.placed.map((p) => [p.node, p]));
    return L.placed.flatMap((p) => {
      const a = p.parent && at.get(p.parent);
      if (!a) return [];
      const R = p.side === "R";
      const x1 = a.depth === 0 ? L.cx + (R ? ROOT_RIM : -ROOT_RIM) : R ? a.x + a.box.w + LINK_GAP : a.x - LINK_GAP;
      return [{ node: p.node, depth: p.depth, side: p.side, x1, y1: a.y, x2: R ? p.x : p.x + p.box.w, y2: p.y }];
    });
  }

  globalThis.collieKBMapLayout = {
    POINT_KINDS, pointKindLabel, pointWarns, groupPoints, pointSources, topicSize,
    buildTopicMap, walk, pointsUnder, tw, clip, wrap, measure, layout, moved, links,
  };
})();
