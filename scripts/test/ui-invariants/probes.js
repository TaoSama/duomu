// Runs inside the page. Every probe reads real geometry and hit testing, knows
// nothing about individual pages, and returns [{ rule, el, detail }].
window.__ui = (() => {
  const CONTROL = "button, a[href], input, select, textarea, summary, [role=button], [role=tab], [role=menuitem], [role=switch], [role=option]";
  const PANEL = "dialog, [role=dialog], [role=menu], [role=listbox], [popover], .menu, #task-panel";
  const TOL = 1.5;
  const DOT_MAX = 16;
  const round = (n) => Math.round(n * 10) / 10;
  const area = (r) => Math.max(0, r.right - r.left) * Math.max(0, r.bottom - r.top);
  const cut = (a, b) => ({
    left: Math.max(a.left, b.left), top: Math.max(a.top, b.top),
    right: Math.min(a.right, b.right), bottom: Math.min(a.bottom, b.bottom),
  });
  const show = (r) => `${round(r.left)},${round(r.top)} ${round(r.right - r.left)}×${round(r.bottom - r.top)}`;
  const viewport = () => ({ left: 0, top: 0, right: innerWidth, bottom: innerHeight });
  const visible = (el) => el.checkVisibility({ opacityProperty: true, visibilityProperty: true, contentVisibilityAuto: true })
    && area(el.getBoundingClientRect()) > 0;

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

  // The surface under test: the panel just opened, else the top modal dialog, else the page.
  let panelEl = null;
  function layer() {
    if (panelEl?.isConnected && visible(panelEl)) return panelEl;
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

  function texts(root) {
    const out = [];
    const walk = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const checked = new Map();
    for (let n = walk.nextNode(); n; n = walk.nextNode()) {
      const text = n.data.trim();
      const el = n.parentElement;
      if (!text || !el || el.closest("svg, script, style, template, .xterm, iframe, [aria-hidden=true], [inert]")) continue;
      if (!checked.has(el)) checked.set(el, visible(el));
      if (!checked.get(el)) continue;
      const range = document.createRange();
      range.selectNodeContents(n);
      const rects = [...range.getClientRects()].filter((r) => r.width > 0.5 && r.height > 0.5);
      if (rects.length) out.push({ el, text, rects });
    }
    return out;
  }
  const controls = (root) => [...root.querySelectorAll(CONTROL)].filter((el) => visible(el) && !el.closest("svg, [aria-hidden=true], [inert]"));

  const alpha = (c) => (c === "transparent" ? 0 : Number(/rgba\(.*,\s*([\d.]+)\)/.exec(c)?.[1] ?? /\/\s*([\d.]+)\)/.exec(c)?.[1] ?? 1));
  const paints = (el) => {
    const cs = getComputedStyle(el);
    return alpha(cs.backgroundColor) > 0.3 || cs.backgroundImage !== "none" || /^(IMG|VIDEO|CANVAS|IFRAME|INPUT|TEXTAREA)$/.test(el.tagName) || !!el.closest("svg")
      || [...el.childNodes].some((n) => n.nodeType === 3 && n.data.trim());
  };
  const share = (a, b, sel) => a.closest(sel) && a.closest(sel) === b.closest(sel);
  // A list row is often one big link with its own small tags and buttons on top.
  const related = (hit, el) => hit.contains(el) || el.contains(hit) || share(hit, el, "label")
    || (share(hit, el, "li") && area(hit.getBoundingClientRect()) < area(el.getBoundingClientRect()) / 2);
  // The painted element covering a point of `el`, if it belongs to something else.
  function coveredAt(el, x, y, needsPaint) {
    for (const hit of document.elementsFromPoint(x, y)) {
      if (related(hit, el)) return null;
      if (needsPaint && !(paints(hit) && visible(hit))) continue;
      // An opened panel may lie over the page; a banner, toast or button may not.
      const panel = hit.closest(PANEL);
      return panel && !panel.contains(el) ? null : hit;
    }
    return null;
  }
  const points = (r) => {
    const y = (r.top + r.bottom) / 2, w = r.right - r.left;
    return [[r.left + w / 2, y], [r.left + w / 5, y], [r.right - w / 5, y]];
  };
  function covering(el, rects, needsPaint) {
    for (const rect of rects()) {
      const r = seen(el, rect, needsPaint);
      if (r.right - r.left < 3 || r.bottom - r.top < 3) continue;
      for (const [x, y] of points(r)) {
        const by = coveredAt(el, x, y, needsPaint);
        if (by) return by;
      }
    }
    return null;
  }

  // 1. Nothing covers a control or a line of text once it is scrolled into view.
  function occlusion() {
    // Paint order includes elements that let taps through.
    const all = document.createElement("style");
    all.textContent = "* { pointer-events: auto !important; }";
    const root = layer(), out = [];
    const items = [
      ...controls(root).filter((el) => getComputedStyle(el).pointerEvents !== "none")
        .map((el) => ({ el, rects: () => [el.getBoundingClientRect()], paint: false, kind: "control" })),
      ...texts(root).map((t) => ({
        el: t.el, paint: true, kind: "text", text: t.text,
        rects: () => [...(() => { const r = document.createRange(); r.selectNodeContents(t.el); return r.getClientRects(); })()].filter((r) => r.width > 1).slice(0, 4),
      })),
    ];
    for (const it of items) {
      if (it.paint && !all.isConnected) document.head.append(all);
      let by = covering(it.el, it.rects, it.paint);
      if (!by) continue;
      const boxes = scrollers(it.el).map((box) => [box, box.scrollTop, box.scrollLeft]);
      // Scrolling content may pass under a bar; it must be readable somewhere.
      for (const block of boxes.length ? ["center", "end", "start"] : []) {
        it.el.scrollIntoView({ block, inline: "center", behavior: "instant" });
        if (!(by = covering(it.el, it.rects, it.paint))) break;
      }
      for (const [box, top, left] of boxes) box.scrollTo({ top, left, behavior: "instant" });
      if (by) out.push({ rule: "occlusion", el: name(it.el), detail: `${it.kind} "${(it.text || label(it.el)).slice(0, 30)}" covered by ${name(by)}` });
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
        const sx = scrolls(p, cs, "x"), sy = scrolls(p, cs, "y");
        const lostX = (r.right - r.left) - (next.right - next.left), lostY = (r.bottom - r.top) - (next.bottom - next.top);
        const ellipsis = cs.textOverflow === "ellipsis" || cs.webkitLineClamp !== "none";
        if (area(next) === 0) return;
        if (!sx && !ellipsis && lostX > TOL) return void out.push({ rule: "clipped-x", el: name(el), detail: `${what} loses ${round(lostX)}px in ${name(p)}` });
        if (!sy && lostY > Math.max(TOL, (r.bottom - r.top) * 0.25)) return void out.push({ rule: "clipped-y", el: name(el), detail: `${what} loses ${round(lostY)}px in ${name(p)}` });
        if (sx || sy || ellipsis) return;
        r = next;
      }
      const lost = Math.max(view.left - r.left, r.right - view.right);
      if (lost > TOL && area(cut(r, view)) > 0) out.push({ rule: "clipped-x", el: name(el), detail: `${what} is ${round(lost)}px outside the screen` });
    };
    for (const t of texts(root)) for (const r of t.rects.slice(0, 6)) check(t.el, r, `"${t.text.slice(0, 30)}"`, true);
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
  function options() {
    const out = [];
    for (const el of layer().querySelectorAll("*")) {
      const all = [...el.children].filter((c) => c.matches(CONTROL) && visible(c) && getComputedStyle(c).display !== "inline");
      if (all.length < 2 || el.closest("[aria-hidden=true], [inert]")) continue;
      const lost = all.filter((o) => {
        let r = o.getBoundingClientRect();
        for (const [p, cs] of clippers(o)) {
          const next = cut(r, innerBox(p)), sx = scrolls(p, cs, "x"), sy = scrolls(p, cs, "y");
          if (area(next) === 0) return p === el && sy && cs.flexWrap === "wrap" || !(sx || sy);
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
    // A selector is one row. A deliberate grid fills its rows evenly; a wrapped one leaves a rest.
    for (const el of root.querySelectorAll("*")) {
      const options = [...el.children].filter((c) => c.matches("button, [role=tab], [role=radio], label") && visible(c));
      if (options.length < 3 || !options.some((o) => o.matches(".on, .active, [aria-pressed=true], [aria-selected=true], [aria-checked=true]"))) continue;
      const counts = [];
      let bottom = -Infinity;
      for (const r of options.map((o) => o.getBoundingClientRect())) {
        if (r.top >= bottom - 1) { counts.push(0); bottom = r.bottom; }
        counts[counts.length - 1]++;
      }
      if (counts.length > 1 && counts[0] > 1 && counts.at(-1) < counts[0]) out.push({ rule: "row-wrapped", el: name(el), detail: `${options.length} options take ${counts.join("+")}` });
    }
    return out;
  }

  // 5. The surface shows something: readable text or controls inside the screen.
  function ink() {
    const main = [...document.querySelectorAll("dialog:modal, .view:not([hidden]), #task-panel:not([hidden])")].filter(visible).pop() || document.body;
    const chars = texts(main).reduce((sum, t) => sum + (t.rects.some((r) => area(cut(r, viewport())) > 4) ? t.text.length : 0), 0);
    return { el: name(main), chars };
  }

  // Newly shown surfaces after a tap, whatever they are built from.
  function surfaces() {
    return [...document.body.querySelectorAll("*")].filter((el) => {
      const cs = getComputedStyle(el);
      if (!/fixed|absolute/.test(cs.position) && !el.matches("dialog[open]")) return false;
      const r = el.getBoundingClientRect();
      return r.width >= 80 && r.height >= 60 && !el.closest("svg, [aria-hidden=true]") && visible(el) && area(cut(r, viewport())) > 0
        && (el.querySelector(CONTROL) || el.innerText?.trim());
    });
  }
  const shape = () => `${location.hash} ${document.querySelectorAll("dialog[open]").length} ${document.getElementsByTagName("*").length}`;
  let before = { surfaces: new Set(), shape: "" };
  function tap(key) {
    const found = triggers().find((t) => t.key === key);
    if (!found) return false;
    panelEl = null;
    before = { surfaces: new Set(surfaces()), shape: shape() };
    document.querySelector(`[data-ui-t="${found.index}"]`).click();
    return true;
  }
  function opened() {
    const fresh = surfaces().filter((el) => !before.surfaces.has(el));
    const panel = panelEl = fresh.find((el) => el.matches("dialog:modal")) || fresh[0] || null;
    return { hash: location.hash, panel: panel ? name(panel) : "", changed: !!panel || shape() !== before.shape };
  }
  function triggerKey(el) {
    const data = [...el.attributes].map((a) => a.name).filter((n) => n.startsWith("data-") && !n.startsWith("data-i18n")).sort().join(",");
    return `${el.tagName}|${el.id}|${[...el.classList].sort().join(".")}|${data}|${el.closest("section[id], dialog, aside, nav, header, .card")?.id || ""}`;
  }
  const triggers = () => {
    let n = 0;
    panelEl = null;
    return controls(layer()).filter((el) => el.matches("button, summary, [role=button], [role=tab]") && !el.disabled).map((el) => {
      el.dataset.uiT = String(n);
      return { index: n++, key: triggerKey(el).replace("data-ui-t", ""), name: name(el), label: label(el) };
    });
  };
  const routes = () => [...new Set([...document.querySelectorAll('a[href^="#/"]')].map((a) => a.getAttribute("href")))];
  const audit = () => {
    const all = [...occlusion(), ...clipping(), ...options(), ...squeezed()];
    return [...new Map(all.map((v) => [`${v.rule}|${v.el}|${v.detail}`, v])).values()];
  };
  return { name, label, visible, layer, occlusion, clipping, options, squeezed, ink, surfaces, triggers, tap, opened, reset: () => { panelEl = null; }, routes, audit };
})();
