// Runs inside the page. Every probe reads real geometry and hit testing, knows
// nothing about individual pages, and returns [{ rule, el, detail }].
window.__ui = (() => {
  const CONTROL = "button, a[href], input, select, textarea, summary, [role=button], [role=tab], [role=menuitem], [role=switch], [role=option]";
  // An opened panel says what it is; anything else that covers the page is a defect.
  const PANEL = "dialog, [role=dialog], [role=menu], [role=listbox], [popover]";
  const TOL = 1.5;
  const END_ITEMS = 6;
  const DOT_MAX = 16;
  // Neighbours may share this much along an edge: a few pixels at the end of a wide
  // row or field cost nothing, the same few off its height do.
  const TAP_EDGE = 3;
  const TAP_SIDE = 8;
  const TAP_STEP_X = 8;
  const TAP_STEP_Y = 4;
  const round = (n) => Math.round(n * 10) / 10;
  const area = (r) => Math.max(0, r.right - r.left) * Math.max(0, r.bottom - r.top);
  const cut = (a, b) => ({
    left: Math.max(a.left, b.left), top: Math.max(a.top, b.top),
    right: Math.min(a.right, b.right), bottom: Math.min(a.bottom, b.bottom),
  });
  const show = (r) => `${round(r.left)},${round(r.top)} ${round(r.right - r.left)}×${round(r.bottom - r.top)}`;
  const viewport = () => ({ left: 0, top: 0, right: innerWidth, bottom: innerHeight });
  // Text for screen readers only is boxed into a pixel or clipped to nothing.
  const readerOnly = (el) => { const r = el.getBoundingClientRect(); return r.width <= 1 || r.height <= 1 || getComputedStyle(el).clipPath === "inset(50%)"; };
  const visible = (el) => el.checkVisibility({ opacityProperty: true, visibilityProperty: true, contentVisibilityAuto: true }) && !readerOnly(el);

  function name(el) {
    const one = (e) => {
      if (e.id) return `#${e.id}`;
      const cls = [...e.classList].filter((c) => !/^(on|open|active|sel|busy|unread|current)$/.test(c)).slice(0, 2);
      return e.tagName.toLowerCase() + cls.map((c) => `.${c}`).join("");
    };
    const parts = [one(el)];
    for (let p = el.parentElement; p && p !== document.body && !parts[0].startsWith("#") && parts.length < 3; p = p.parentElement) parts.unshift(one(p));
    return parts.join(" > ");
  }
  const label = (el) => (el.getAttribute("aria-label") || el.innerText || el.title || "").trim().replace(/\s+/g, " ").slice(0, 40);

  // The surface a user can act on: the top modal dialog, or the page.
  function layer() {
    const modals = [...document.querySelectorAll("dialog:modal")].filter(visible);
    return modals[modals.length - 1] || document.body;
  }

  // Ancestors that really clip this element, following containing blocks.
  function clippers(el, own = false) {
    const out = [];
    const self = getComputedStyle(el);
    let pos = self.position;
    if (own && self.display !== "inline" && (self.overflowX !== "visible" || self.overflowY !== "visible")) out.push([el, self]);
    for (let p = el.parentElement; p && p !== document.documentElement; p = p.parentElement) {
      const cs = getComputedStyle(p);
      const holds = cs.transform !== "none" || /paint|layout|strict|content/.test(cs.contain) || cs.filter !== "none";
      if (pos === "fixed" && !holds) continue;
      if (pos === "absolute" && cs.position === "static" && !holds) continue;
      if (cs.overflowX !== "visible" || cs.overflowY !== "visible" || /paint|strict|content/.test(cs.contain)) out.push([p, cs]);
      if (el.matches(":modal") || p.matches(":modal")) break;
      pos = cs.position;
    }
    return out;
  }
  function innerBox(el) {
    const r = el.getBoundingClientRect();
    return { left: r.left + el.clientLeft, top: r.top + el.clientTop, right: r.left + el.clientLeft + el.clientWidth, bottom: r.top + el.clientTop + el.clientHeight };
  }
  const scrolls = (el, cs, axis) => axis === "x"
    ? /auto|scroll/.test(cs.overflowX) && el.scrollWidth > el.clientWidth + 1
    : /auto|scroll/.test(cs.overflowY) && el.scrollHeight > el.clientHeight + 1;
  const scrollers = (el) => clippers(el).filter(([p, cs]) => scrolls(p, cs, "y") || scrolls(p, cs, "x")).map(([p]) => p);
  function seen(el, rect, own) {
    let r = cut(rect, viewport());
    for (const [p] of clippers(el, own)) r = cut(r, innerBox(p));
    return r;
  }

  // Each line of text as its letters fill it. The font's own box is taller than the
  // letters and differs by font, so it would look cut in any tight line.
  function lines(node, size) {
    const range = document.createRange();
    range.selectNodeContents(node);
    return [...range.getClientRects()].filter((r) => r.width > 0.5 && r.height > 0.5).map((r) => {
      const trim = Math.max(0, r.height - size) / 2;
      return { left: r.left, right: r.right, top: r.top + trim, bottom: r.bottom - trim };
    });
  }
  function texts(root) {
    const out = [], sizes = new Map();
    const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let n = walk.nextNode(); n; n = walk.nextNode()) {
      const text = n.data.trim(), el = n.parentElement;
      if (!text || !el || el.closest("svg, script, style, template, .xterm, iframe, [aria-hidden=true], [inert]")) continue;
      if (!sizes.has(el)) sizes.set(el, visible(el) ? parseFloat(getComputedStyle(el).fontSize) : 0);
      const size = sizes.get(el);
      if (!size) continue;
      const rects = lines(n, size);
      if (rects.length) out.push({ el, node: n, size, text, rects });
    }
    return out;
  }
  const controls = (root) => [...root.querySelectorAll(CONTROL)].filter((el) => visible(el) && !el.closest("svg, [aria-hidden=true], [inert]"));

  const alpha = (c) => (c === "transparent" ? 0 : Number(/rgba\(.*,\s*([\d.]+)\)/.exec(c)?.[1] ?? /\/\s*([\d.]+)\)/.exec(c)?.[1] ?? 1));
  const near = (r, x, y) => x >= r.left - 1 && x <= r.right + 1 && y >= r.top - 1 && y <= r.bottom + 1;
  // Whether `el` puts something visible at the point. A see-through button counts
  // where its icon, label or border is, not over its enlarged touch area.
  function paintsAt(el, x, y) {
    const cs = getComputedStyle(el);
    if (alpha(cs.backgroundColor) > 0.3 || cs.backgroundImage !== "none" || /^(IMG|VIDEO|CANVAS|IFRAME|INPUT|TEXTAREA)$/.test(el.tagName) || el.closest("svg")) return true;
    if (el.matches(CONTROL) && near(el.getBoundingClientRect(), x, y)) {
      if (parseFloat(cs.borderTopWidth) > 0 && alpha(cs.borderTopColor) > 0.1) return true;
      if ([...el.querySelectorAll("svg, img")].some((icon) => near(icon.getBoundingClientRect(), x, y))) return true;
    }
    return [...el.childNodes].some((n) => n.nodeType === 3 && n.data.trim() && lines(n, parseFloat(cs.fontSize)).some((r) => near(r, x, y)));
  }
  const related = (hit, el) => hit.contains(el) || el.contains(hit) || (hit.closest("label") && hit.closest("label") === el.closest("label"));
  // What covers a point of `el`, if it belongs to something else.
  function coveredAt(el, x, y, needsPaint) {
    const hits = document.elementsFromPoint(x, y);
    // The corner of a round button is not part of it: whatever shows there covers nothing.
    if (!hits.some((hit) => el.contains(hit))) return null;
    for (const hit of hits) {
      if (related(hit, el)) return null;
      if (needsPaint && !(visible(hit) && paintsAt(hit, x, y))) continue;
      const panel = hit.closest(PANEL);
      return panel && !panel.contains(el) ? null : hit;
    }
    return null;
  }
  // Only controls and lifted elements can end up over something else.
  const coverers = () => [...document.body.querySelectorAll("*")].filter((el) => {
    if (el.closest("svg") && el.tagName !== "svg") return false;
    const cs = getComputedStyle(el);
    return (el.matches(CONTROL) || cs.position !== "static" || cs.transform !== "none") && visible(el);
  });
  // What covers one box of an item: a line of its text, or the control itself.
  function covering(it, rect, over) {
    const r = seen(it.el, rect, it.paint);
    if (r.right - r.left < 3 || r.bottom - r.top < 3) return null;
    for (const o of over) {
      const c = cut(r, o.getBoundingClientRect());
      const w = c.right - c.left, h = c.bottom - c.top;
      if (w < 3 || h < 3 || related(o, it.el)) continue;
      // Losing a sliver of a large touch area is fine, losing letters is not.
      if (!it.paint && w * h < area(r) / 4) continue;
      const by = [[c.left + w / 2, c.top + h / 2], [c.left + Math.min(4, w / 2), c.top + h / 2], [c.right - Math.min(4, w / 2), c.top + h / 2]]
        .map(([x, y]) => coveredAt(it.el, x, y, it.paint)).find((hit) => hit && o.contains(hit));
      if (by) return by;
    }
    return null;
  }
  // The same after scrolling that box to the middle, the end and the start of its list.
  function coveredAnywhere(it, index, over) {
    const boxes = scrollers(it.el).map((box) => [box, box.scrollTop, box.scrollLeft]);
    let by = covering(it, it.rects()[index], over);
    for (const block of by && boxes.length ? ["center", "end", "start"] : []) {
      it.el.scrollIntoView({ block, inline: "center", behavior: "instant" });
      const [box] = boxes[0], r = it.rects()[index], view = innerBox(box), half = (r.bottom - r.top) / 2;
      const target = { center: (view.top + view.bottom) / 2, end: view.bottom - half, start: view.top + half }[block];
      box.scrollBy({ top: r.top + half - target, behavior: "instant" });
      if (!(by = covering(it, it.rects()[index], over))) break;
    }
    for (const [box, top, left] of boxes) box.scrollTo({ top, left, behavior: "instant" });
    return by;
  }

  // 1. Nothing covers a control or a line of text once it is scrolled into view,
  // and the end of every list can be scrolled clear of the bars around it.
  function occlusion() {
    const root = layer(), out = [], reported = new Set();
    const over = coverers();
    const all = document.createElement("style");
    all.textContent = "* { pointer-events: auto !important; }"; // paint order includes what lets taps through
    const items = [
      ...controls(root).filter((el) => getComputedStyle(el).pointerEvents !== "none")
        .map((el) => ({ el, rects: () => [el.getBoundingClientRect()], paint: false, kind: "control", text: label(el) })),
      ...texts(root).map((t) => ({ el: t.el, rects: () => lines(t.node, t.size), paint: true, kind: "text", text: t.text })),
    ];
    const check = (list) => {
      for (const it of list) {
        if (reported.has(it)) continue;
        if (it.paint !== all.isConnected) it.paint ? document.head.append(all) : all.remove();
        // Scrolling can hide a control, such as the button that jumps to the end.
        if (!visible(it.el) || !it.paint && getComputedStyle(it.el).pointerEvents === "none") continue;
        const by = it.rects().map((rect, i) => covering(it, rect, over) && coveredAnywhere(it, i, over)).find(Boolean);
        if (!by) continue;
        reported.add(it);
        out.push({ rule: "occlusion", el: name(it.el), detail: `${it.kind} "${it.text.slice(0, 30)}" covered by ${name(by)}` });
      }
    };
    check(items);
    for (const box of new Set(items.flatMap((it) => scrollers(it.el)))) {
      if (box.scrollHeight <= box.clientHeight + 1) continue;
      const last = items.filter((it) => box.contains(it.el)).slice(-END_ITEMS);
      const boxes = [box, ...scrollers(box)].map((b) => [b, b.scrollTop, b.scrollLeft]);
      last.at(-1)?.el.scrollIntoView({ block: "end", behavior: "instant" });
      box.scrollTo({ top: box.scrollHeight, behavior: "instant" });
      check(last);
      for (const it of last) {
        const whole = it.rects().at(-1);
        if (whole && !reported.has(it) && cut(whole, viewport()).bottom < whole.bottom - (whole.bottom - whole.top) / 4)
          out.push({ rule: "end-unreachable", el: name(it.el), detail: `${it.kind} "${it.text.slice(0, 30)}" stays below the screen at the end of ${name(box)}` });
      }
      for (const [b, top, left] of boxes) b.scrollTo({ top, left, behavior: "instant" });
    }
    all.remove();
    return out;
  }

  // 2. Text, dots and boxes are not cut by an ancestor that cannot scroll.
  function clipping() {
    const root = layer(), out = [], view = viewport();
    const doc = document.documentElement;
    if (Math.max(doc.scrollWidth, document.body.scrollWidth) > innerWidth + 1) out.push({ rule: "page-overflow", el: "html", detail: `${doc.scrollWidth} > ${innerWidth}` });
    // A page area that scrolls down must not also slide sideways; strips, code and drawn maps may.
    for (const el of root.querySelectorAll("*")) {
      if (el.scrollWidth <= el.clientWidth + 1 || el.clientWidth < innerWidth * 0.5 || el.clientHeight < innerHeight * 0.4 || el.matches("[class*=canvas]") || el.closest("pre, .xterm, [aria-hidden=true]")) continue;
      const cs = getComputedStyle(el);
      if (/auto|scroll/.test(cs.overflowX) && /auto|scroll/.test(cs.overflowY) && visible(el)) out.push({ rule: "page-overflow", el: name(el), detail: `${el.scrollWidth} > ${el.clientWidth}` });
    }
    const check = (el, rect, what, own = false) => {
      let r = rect;
      for (const [p, cs] of clippers(el, own)) {
        if (p.contains(root) && p !== root) break;
        const box = innerBox(p), next = cut(r, box);
        if (readerOnly(p)) return;
        const sx = scrolls(p, cs, "x"), sy = scrolls(p, cs, "y");
        const lostX = (r.right - r.left) - (next.right - next.left), lostY = (r.bottom - r.top) - (next.bottom - next.top);
        const ellipsis = cs.textOverflow === "ellipsis" || cs.webkitLineClamp !== "none";
        if (next.right - next.left < 1 || next.bottom - next.top < (r.bottom - r.top) * 0.15) return;
        if (!sx && !ellipsis && lostX > TOL) return void out.push({ rule: "clipped-x", el: name(el), detail: `${what} loses ${round(lostX)}px in ${name(p)}` });
        if (!sy && lostY > Math.max(TOL, (r.bottom - r.top) * 0.25)) return void out.push({ rule: "clipped-y", el: name(el), detail: `${what} loses ${round(lostY)}px in ${name(p)}` });
        if (sx || sy || ellipsis) return;
        r = next;
      }
      const lost = Math.max(view.left - r.left, r.right - view.right);
      if (lost > TOL && area(cut(r, view)) > 0) out.push({ rule: "clipped-x", el: name(el), detail: `${what} is ${round(lost)}px outside the screen` });
    };
    for (const t of texts(root)) for (const r of t.rects) check(t.el, r, `"${t.text.slice(0, 30)}"`, true);
    for (const el of root.querySelectorAll("*")) {
      const r = el.getBoundingClientRect();
      const small = r.width > 2 && r.width <= DOT_MAX && r.height > 2 && r.height <= DOT_MAX;
      if (small && !el.closest("svg") && visible(el) && alpha(getComputedStyle(el).backgroundColor) > 0.3) check(el, r, "dot");
    }
    for (const el of controls(root)) if (getComputedStyle(el).display !== "inline") check(el, el.getBoundingClientRect(), `control "${label(el)}"`);
    return out;
  }

  // 3. Every option of a group is on show or can be scrolled to. Wrapped rows that
  // only scroll inside their own strip count as hidden: nothing hints at them.
  const optionsOf = (group) => [...group.children].filter(visible)
    .map((c) => (c.matches(CONTROL) ? c : c.querySelectorAll(CONTROL).length === 1 ? c.querySelector(CONTROL) : null))
    .filter((c) => c && visible(c) && getComputedStyle(c).display !== "inline");
  function options() {
    const out = [];
    for (const el of layer().querySelectorAll("*")) {
      const all = optionsOf(el);
      if (all.length < 2 || el.closest("[aria-hidden=true], [inert]")) continue;
      const lost = all.filter((o) => {
        let r = o.getBoundingClientRect();
        for (const [p, cs] of clippers(o)) {
          const next = cut(r, innerBox(p)), sx = scrolls(p, cs, "x"), sy = scrolls(p, cs, "y");
          if (area(next) === 0) return !(sx || sy) || sy && p.clientHeight < innerHeight * 0.3 && getComputedStyle(el).flexWrap === "wrap";
          if (sx || sy) return false;
          r = next;
        }
        return false;
      });
      if (lost.length && lost.length < all.length) out.push({ rule: "option-hidden", el: name(el), detail: `${lost.length} of ${all.length} cannot be seen: "${lost.slice(0, 3).map(label).join('", "')}"` });
    }
    return out;
  }

  // 4. Short labels keep their words: no "A…" and no wrapped chips or numbers.
  function squeezed() {
    const root = layer(), out = [];
    for (const { el, text, rects } of texts(root)) {
      const chip = el.closest("button, [role=tab], .pill, .badge, .chip, .seg");
      const lines = new Set(rects.map((r) => Math.round(r.top / 4))).size;
      if (chip && el.children.length === 0 && lines > 1 && text.length <= 28 && getComputedStyle(el).webkitLineClamp === "none" && el.getBoundingClientRect().width < innerWidth * 0.5)
        out.push({ rule: "label-wrapped", el: name(el), detail: `"${text}" takes ${lines} lines in ${round(el.getBoundingClientRect().width)}px` });
      if (/^[\d.,:%/+\-$¥]+\s?[a-zA-Z%]{0,3}$/.test(text) && lines > 1) out.push({ rule: "number-wrapped", el: name(el), detail: `"${text}"` });
    }
    for (const el of root.querySelectorAll("*")) {
      const cs = getComputedStyle(el);
      if (cs.textOverflow !== "ellipsis" || cs.overflowX === "visible" || el.clientHeight < 4 || el.closest("[aria-hidden=true]")) continue;
      const text = el.innerText?.trim();
      if (text && el.scrollWidth > el.clientWidth + 1 && el.clientWidth < parseFloat(cs.fontSize) * 2.6 && el.checkVisibility({ opacityProperty: true, visibilityProperty: true }))
        out.push({ rule: "label-crushed", el: name(el), detail: `"${text.slice(0, 30)}" shows ${el.clientWidth}px of ${el.scrollWidth}px` });
    }
    // A selector is one row, or a grid of equal cells in even rows. Anything else ran out of width.
    for (const el of root.querySelectorAll("*")) {
      const options = optionsOf(el).filter((o) => !o.matches("input, select, textarea, [role=switch]"));
      if (options.length < 3 || !options.some((o) => o.matches(".on, .active, [aria-pressed=true], [aria-selected=true], [aria-checked=true]"))) continue;
      const counts = [];
      let bottom = -Infinity;
      for (const r of options.map((o) => o.getBoundingClientRect())) {
        if (r.top >= bottom - 1) { counts.push(0); bottom = r.bottom; }
        counts[counts.length - 1]++;
      }
      const widths = options.map((o) => o.getBoundingClientRect().width);
      const grid = Math.max(...widths) - Math.min(...widths) < 2 && counts.every((n) => n === counts[0]);
      if (counts.length > 1 && counts[0] > 1 && !grid) out.push({ rule: "row-wrapped", el: name(el), detail: `${options.length} options take ${counts.join("+")}` });
    }
    return out;
  }

  // 5. The page shows something below its header.
  function ink() {
    const wide = (el) => el.getBoundingClientRect().width > innerWidth * 0.9;
    const main = [...document.querySelectorAll("dialog:modal, .view:not([hidden]), #task-panel:not([hidden])")].filter(visible).pop()
      || [...document.querySelectorAll(".side")].find((el) => visible(el) && wide(el));
    if (!main) return { el: "", chars: 0 };
    const chars = texts(main).filter((t) => { const head = t.el.closest(".d-head"); return !head || !main.contains(head); })
      .reduce((sum, t) => sum + (t.rects.some((r) => area(seen(t.el, r, true)) > 4) ? t.text.length : 0), 0);
    return { el: name(main), chars };
  }

  // 6. A tap on what a control shows goes to that control, not to the enlarged touch
  // area of its neighbour. A control drawn inside a row may take taps from that row.
  function tapStolen(el) {
    const rect = el.getBoundingClientRect(), r = seen(el, rect);
    const along = (from, to, edge, step) => {
      const a = from + edge, b = to - edge, n = Math.max(1, Math.ceil((b - a) / step));
      return b < a ? [] : Array.from({ length: n + 1 }, (_, i) => a + (b - a) * i / n);
    };
    const ys = along(r.top, r.bottom, TAP_EDGE, TAP_STEP_Y), side = Math.max(TAP_EDGE, Math.min(TAP_SIDE, rect.width / 8)), stolen = new Set();
    for (const x of along(r.left, r.right, side, TAP_STEP_X)) for (const y of ys) {
      const hits = document.elementsFromPoint(x, y), by = hits[0]?.closest(CONTROL);
      if (!by || related(hits[0], el) || related(by, el)) continue;
      // Under a panel or a bar the control is not on show here, so nobody aims at it.
      const shown = hits.find((hit) => !by.contains(hit) && (el.contains(hit) || visible(hit) && alpha(getComputedStyle(hit).backgroundColor) > 0.3));
      if (!shown || !el.contains(shown)) continue;
      const own = by.getBoundingClientRect();
      if (near(own, x, y) || near(rect, (own.left + own.right) / 2, (own.top + own.bottom) / 2)) continue;
      stolen.add(by);
    }
    return stolen;
  }
  function taps() {
    const out = [];
    for (const el of controls(layer())) {
      if (getComputedStyle(el).pointerEvents === "none") continue;
      let stolen = tapStolen(el);
      // A row that can scroll clear of a bar is only passing under it.
      const boxes = scrollers(el);
      if (stolen.size && boxes.length) {
        const saved = boxes.map((box) => [box, box.scrollTop, box.scrollLeft]);
        el.scrollIntoView({ block: "center", inline: "center", behavior: "instant" });
        stolen = tapStolen(el);
        for (const [box, top, left] of saved) box.scrollTo({ top, left, behavior: "instant" });
      }
      for (const by of stolen) out.push({ rule: "tap-stolen", el: name(el), detail: `a tap on "${label(el)}" lands on ${name(by)} "${label(by)}"` });
    }
    return out;
  }

  // Buttons that open something in place: menus, trays, folded sections.
  const CLOSED = "[aria-expanded=false], [aria-haspopup]:not([aria-expanded=true]), summary";
  const closed = () => [...document.querySelectorAll(CLOSED)].filter((el) => visible(el) && !el.closest("svg, [aria-hidden=true], [inert]"));
  const openers = () => [...new Set(closed().map(name))];
  function open(which) {
    const el = closed().find((e) => name(e) === which);
    el?.scrollIntoView({ block: "center", behavior: "instant" });
    el?.click();
    return Boolean(el);
  }

  const routes = () => [...new Set([...document.querySelectorAll('a[href^="#/"]')].map((a) => a.getAttribute("href")))];
  const audit = () => {
    const all = [...occlusion(), ...clipping(), ...options(), ...squeezed(), ...taps()];
    return [...new Map(all.map((v) => [`${v.rule}|${v.el}|${v.detail}`, v])).values()];
  };
  return { name, options, taps, openers, open, ink, routes, audit };
})();
