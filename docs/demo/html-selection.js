(() => {
  "use strict";

  const MAX = 16000;
  function matchHTML(source, selected, heading = "") {
    const lines = source.split(/\r\n?|\n/);
    const normalize = (s) => s.replace(/<[^>]*>/g, "").replace(/\s+/g, " ").trim();
    const first = selected.split("\n").find((s) => s.trim())?.trim().replace(/\s+/g, " ") || "";
    const probe = first.slice(0, 32);
    if (!probe) return { a: 0, b: 0 };
    const candidates = [];
    let section = "";
    lines.forEach((line, i) => {
      if (/<h[1-6]\b/i.test(line)) section = normalize(line);
      if (normalize(line).includes(probe)) candidates.push({ i, section });
    });
    const inSection = heading && candidates.filter((c) => c.section === heading);
    const found = inSection?.length === 1 ? inSection[0] : candidates.length === 1 ? candidates[0] : null;
    if (!found) return { a: 0, b: 0 };
    const last = selected.trim().split("\n").at(-1).trim().replace(/\s+/g, " ");
    const endProbe = last.slice(-32);
    const end = lines.findIndex((line, i) => i >= found.i && normalize(line).includes(endProbe));
    return { a: found.i + 1, b: end < 0 ? found.i + 1 : end + 1 };
  }

  function reportSelection(max, singleFile) {
    let timer;
    function report() {
      const selection = getSelection(), text = selection?.toString().trim().slice(0, max);
      const target = singleFile ? parent.parent : parent;
      if (!text || !selection.rangeCount) { target.postMessage({ type: "collie-file-selection", selection: null }, "*"); return; }
      const range = selection.getRangeAt(0), rect = range.getBoundingClientRect();
      for (let el = range.commonAncestorContainer.nodeType === 1 ? range.commonAncestorContainer : range.commonAncestorContainer.parentElement; el && el !== document.body; el = el.parentElement) {
        const { overflowY } = getComputedStyle(el);
        if (!/^(auto|scroll|hidden|clip)$/.test(overflowY)) continue;
        const bounds = el.getBoundingClientRect();
        if (rect.bottom <= bounds.top || rect.top >= bounds.bottom) {
          target.postMessage({ type: "collie-file-selection", selection: null }, "*");
          return;
        }
      }
      let heading = "";
      for (const h of document.querySelectorAll("h1,h2,h3,h4,h5,h6")) {
        if (h.contains(selection.anchorNode) || h.compareDocumentPosition(selection.anchorNode) & Node.DOCUMENT_POSITION_FOLLOWING) {
          heading = h.textContent.trim().slice(0, 180);
        } else break;
      }
      target.postMessage({ type: "collie-file-selection", selection: { text, heading,
        left: rect.left, top: rect.top, right: rect.right, bottom: rect.bottom } }, "*");
    }
    document.addEventListener("selectionchange", () => { clearTimeout(timer); timer = setTimeout(report, 90); });
    document.addEventListener("scroll", report, { capture: true, passive: true });
  }

  function bindSwipe(root, canGo, navigate, blocked = () => false) {
    const threshold = 52;
    const direction = (dx) => dx < 0 ? 1 : -1;
    const horizontal = (dx, dy) => Math.abs(dx) > Math.abs(dy) * 1.4;
    function canScroll(target, dx) {
      for (let el = target; el; el = el.parentElement) {
        if (el.tagName === "IFRAME") return true;
        const width = el.scrollWidth - el.clientWidth;
        const style = getComputedStyle(el);
        if (width > 1 && (el === document.scrollingElement || /^(auto|scroll)$/.test(style.overflowX))) {
          const left = style.direction === "rtl" ? -width : 0;
          const right = style.direction === "rtl" ? 0 : width;
          if (dx > 0 ? el.scrollLeft > left + 1 : el.scrollLeft < right - 1) return true;
        }
        if (el === root) break;
      }
      return false;
    }

    let touch;
    root.addEventListener("touchstart", (ev) => {
      if (ev.defaultPrevented || ev.touches.length !== 1 || blocked(ev.target, ev)) { touch = null; return; }
      const { clientX: x, clientY: y } = ev.touches[0];
      touch = { x, y, dir: 0 };
    }, { passive: true });
    root.addEventListener("touchmove", (ev) => {
      if (!touch) return;
      if (ev.defaultPrevented || (touch.dir && !canGo(touch.dir))) { touch = null; return; }
      const dx = ev.touches[0].clientX - touch.x, dy = ev.touches[0].clientY - touch.y;
      if (!touch.dir) {
        if (Math.hypot(dx, dy) < 8) return;
        const dir = direction(dx);
        if (!ev.cancelable || !horizontal(dx, dy) || canScroll(ev.target, dx) || !canGo(dir)) { touch = null; return; }
        touch.dir = dir;
      }
      if (ev.cancelable) ev.preventDefault();
    }, { passive: false });
    root.addEventListener("touchend", (ev) => {
      const swipe = touch;
      touch = null;
      if (ev.defaultPrevented || !swipe?.dir || !canGo(swipe.dir)) return;
      const dx = ev.changedTouches[0].clientX - swipe.x, dy = ev.changedTouches[0].clientY - swipe.y;
      if (direction(dx) === swipe.dir && Math.abs(dx) > threshold && horizontal(dx, dy)) navigate(swipe.dir);
    });
    root.addEventListener("touchcancel", () => { touch = null; });

    let wheelAt = -Infinity, wheelX = 0, wheelClaimed = null;
    root.addEventListener("wheel", (ev) => {
      const dx = ev.deltaX * (ev.deltaMode === 1 ? 16 : 1);
      const dy = ev.deltaY * (ev.deltaMode === 1 ? 16 : 1);
      if (ev.defaultPrevented || blocked(ev.target, ev) || !horizontal(dx, dy) || ev.ctrlKey) return;
      const now = performance.now();
      if (now - wheelAt > 160) { wheelX = 0; wheelClaimed = null; }
      wheelAt = now;
      if (wheelClaimed === null) {
        wheelClaimed = !canScroll(ev.target, -dx) && canGo(direction(-dx));
      }
      if (!wheelClaimed || !canGo(direction(-dx))) return;
      ev.preventDefault();
      if (!Number.isFinite(wheelX)) return;
      wheelX += dx;
      if (Math.abs(wheelX) > threshold) {
        navigate(direction(-wheelX));
        wheelX = NaN;
      }
    }, { passive: false });
  }

  function scopedImage(raw, source) {
    const scope = new URL(source);
    const prefix = scope.pathname.split("/", 3).join("/") + "/";
    if (!prefix.startsWith("/preview/") || typeof raw !== "string") return null;
    let url;
    try { url = new URL(raw, scope); }
    catch (err) { if (!(err instanceof TypeError)) throw err; return null; }
    return url.origin === scope.origin && url.pathname.startsWith(prefix) &&
      /\.(png|jpe?g|gif|webp|svg|bmp|ico)$/i.test(url.pathname) ? url : null;
  }

  function reportInteractions(bind, resolveImage, singleFile) {
    const target = singleFile ? parent.parent : parent;
    let back = false, forward = false;
    addEventListener("message", (e) => {
      if (e.source !== target || e.data?.type !== "collie-file-swipe-state") return;
      back = e.data.back === true;
      forward = e.data.forward === true;
    });
    bind(document, (direction) => direction === -1 ? back : forward,
      (direction) => target.postMessage({ type: "collie-file-swipe", direction }, "*"),
      (el) => Boolean(el.closest("input, textarea, select, [contenteditable], button")));
    target.postMessage({ type: "collie-file-swipe-ready" }, "*");
    if (singleFile) return;
    document.addEventListener("click", (e) => {
      if (e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return;
      const link = e.target.closest("a[href]:not([download])");
      if (!(link instanceof HTMLAnchorElement)) return;
      const url = resolveImage(link.href, document.baseURI);
      if (!url) return;
      e.preventDefault();
      target.postMessage({ type: "collie-file-image", url: url.href }, "*");
    });
  }

  function prepareSandbox() {
    // An opaque document cannot use service workers. Older self-contained
    // reports expect reading the unavailable API to return undefined.
    try { void navigator.serviceWorker; }
    catch (err) {
      if (err.name !== "SecurityError") throw err;
      Object.defineProperty(navigator, "serviceWorker", { value: undefined });
    }
    // srcdoc inherits a base for resources but has an about: URL. Use
    // the inherited base for URL resolution and keep fragment history local.
    const srcdoc = "about:srcdoc";
    if (location.href === srcdoc || location.href.startsWith(srcdoc + "#")) {
      // Let the report handle the click first, including delegated handlers.
      addEventListener("click", (e) => {
        if (e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return;
        const link = e.target.closest?.("a[href], area[href]");
        if (!link || link.hasAttribute("target") || link.hasAttribute("download")) return;
        const hash = link.getAttribute("href");
        if (!hash?.startsWith("#")) return;
        e.preventDefault();
        location.hash = hash;
      });
      for (const method of ["replaceState", "pushState"]) {
        const update = history[method].bind(history);
        history[method] = (state, title, url) => update(state, title,
          typeof url === "string" && url.startsWith("#") ? srcdoc + url : url);
      }
      window.URL = new Proxy(URL, {
        construct(target, args, newTarget) {
          if (typeof args[1] === "string" && (args[1] === srcdoc || args[1].startsWith(srcdoc + "#"))) args[1] = document.baseURI;
          return Reflect.construct(target, args, newTarget);
        },
      });
    }
  }

  function reportDocument(source, selection = "") {
    const boot = `<script>(${prepareSandbox.toString()})();<\/script>`;
    const doctype = source.match(/^\s*(?:<!--[\s\S]*?-->\s*)*<!doctype[^>]*>/i)?.[0].length || 0;
    return source.slice(0, doctype) + boot + source.slice(doctype) + selection;
  }

  const bridge = (singleFile, pane, selection = true) => !pane && !selection ? "" : "<script>" +
    (selection ? `(${reportSelection.toString()})(${MAX}, ${singleFile});` : "") +
    (pane ? `(${reportInteractions.toString()})(${bindSwipe.toString()}, ${scopedImage.toString()}, ${singleFile});` : "") +
    "<\/script>";
  const validSelection = (s) => s && typeof s.text === "string" && s.text.trim() && s.text.length <= MAX &&
    [s.left, s.top, s.right, s.bottom].every(Number.isFinite);
  const headingOf = (s) => typeof s.heading === "string" ? s.heading.slice(0, 180).replace(/[\r\n]+/g, " ") : "";

  // The scoped reader runs in an opaque origin as well. Only it can see
  // both its child frame and the original srcdoc used for source matching.
  function startScopedReader() {
    const template = document.querySelector("template[data-version]");
    const frame = template.content.querySelector("iframe");
    const source = frame.getAttribute("srcdoc");
    const version = template.dataset.version;
    if (parent !== self) {
      const pane = window.name === "collie-file-pane";
      addEventListener("message", (e) => {
        if (pane && e.source === parent && e.data?.type === "collie-file-swipe-state") {
          frame.contentWindow?.postMessage({ type: "collie-file-swipe-state",
            back: e.data.back === true, forward: e.data.forward === true }, "*");
          return;
        }
        if (e.source !== frame.contentWindow || e.origin !== "null") return;
        if (pane && e.data?.type === "collie-file-swipe-ready") {
          parent.postMessage({ type: "collie-file-swipe-ready" }, "*");
          return;
        }
        if (e.data?.type === "collie-file-swipe" && (e.data.direction === -1 || e.data.direction === 1)) {
          parent.postMessage({ type: "collie-file-swipe", direction: e.data.direction }, "*");
          return;
        }
        if (e.data?.type === "collie-file-image" && typeof e.data.url === "string") {
          parent.postMessage({ type: "collie-file-image", url: e.data.url }, "*");
          return;
        }
        if (e.data?.type !== "collie-file-selection") return;
        const s = e.data.selection;
        if (s && !validSelection(s)) return;
        const heading = s ? headingOf(s) : "";
        const selection = s ? { text: s.text, heading, left: s.left, top: s.top, right: s.right, bottom: s.bottom,
          ...matchHTML(source, s.text, heading) } : null;
        parent.postMessage({ type: "collie-file-selection", selection }, "*");
      });
      parent.postMessage({ type: "collie-file-version", version }, "*");
      frame.srcdoc = reportDocument(source, bridge(false, pane));
    } else frame.srcdoc = reportDocument(source);
    template.replaceWith(template.content);
  }

  window.duomuHTMLSelection = { bindSwipe, bridge, headingOf, matchHTML, reportDocument, scopedImage, startScopedReader, validSelection };
})();
