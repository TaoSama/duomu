import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  // ───────────────────────────── fullscreen image lightbox");
const end = app.indexOf('  document.addEventListener("click", (e) => {\n    const wide = e.target.closest("#fv-wide");', start);
assert.ok(start >= 0 && end > start, "lightbox section");
const thumbKeySource = app.match(/^  const thumbKey = .*;$/m);
assert.ok(thumbKeySource, "thumbnail cache key");
const zoomSource = readFileSync(new URL("../../web/image-zoom.js", import.meta.url), "utf8")
  .replace("}, reset, render, key, wheel", "}, get x() { return x; }, get y() { return y; }, zoomTo, reset, render, key, wheel");
const fileSource = app.slice(app.indexOf("  const IMG_EXT ="), app.indexOf("\n  }\n", app.indexOf("    } finally { ctl.abort(); }")) + 5);
const relativePathSource = app.slice(app.indexOf("  function relativeFilePath("), app.indexOf("  function renderFileMarkdown("));
const source = thumbKeySource[0] + "\n" + app.slice(start, end);

function el(props = {}) {
  const classes = new Set();
  const listeners = new Map();
  const attrs = new Map();
  return {
    hidden: false,
    disabled: false,
    style: {},
    dataset: {},
    textContent: "",
    open: false,
    offsetLeft: 0,
    offsetTop: 0,
    offsetWidth: 0,
    offsetHeight: 0,
    naturalWidth: 0,
    naturalHeight: 0,
    classList: {
      add: (...xs) => xs.forEach((x) => classes.add(x)),
      remove: (...xs) => xs.forEach((x) => classes.delete(x)),
      toggle: (x, v) => { const on = v === undefined ? !classes.has(x) : !!v; if (on) classes.add(x); else classes.delete(x); return on; },
      contains: (x) => classes.has(x),
    },
    setAttribute: (k, v) => attrs.set(k, String(v)),
    getAttribute: (k) => attrs.get(k) ?? null,
    removeAttribute: (k) => attrs.delete(k),
    hasAttribute: (k) => attrs.has(k),
    addEventListener: (t, fn) => listeners.set(t, [...(listeners.get(t) || []), fn]),
    emit(t, ev = {}) {
      for (const fn of listeners.get(t) || []) fn({ preventDefault() {}, target: this, ...ev });
    },
    setPointerCapture() {},
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 0, height: 0 }),
    ...props,
  };
}

function makeLightbox({ stageW = 1280, stageH = 800, imgLeft = 171, imgTop = 66, imgW = 939, imgH = 704, natW = 1600, natH = 1200, isNarrow = false, machines = [], fetch } = {}) {
  let now = 1000, overlayRestore = null;
  const lightbox = el({
    showModal() { this.open = true; },
    close() { this.open = false; this.emit("close"); },
  });
  const lbStage = el({
    getBoundingClientRect: () => ({ left: 0, top: 0, width: stageW, height: stageH }),
  });
  const lbImg = el({
    offsetLeft: imgLeft, offsetTop: imgTop, offsetWidth: imgW, offsetHeight: imgH,
    naturalWidth: natW, naturalHeight: natH,
  });
  Object.defineProperty(lbImg, "src", {
    set(v) { this._src = v; if (v) this.onload?.(); },
    get() { return this._src || ""; },
  });
  const nodes = {
    "#lightbox": lightbox, "#lb-stage": lbStage, "#lb-img": lbImg,
    "#lb-name": el(), "#lb-count": el(), "#lb-meta": el(), "#lb-status": el(),
    "#lb-zoom": el(), "#lb-zoom-pct": el(), "#lb-open": el(), "#lb-dl": el(),
    "#lb-prev": el(), "#lb-next": el(), "#lb-close": el(), "#lb-edit": el(),
  };
  const doc = el({ activeElement: null, querySelector: () => null, querySelectorAll: () => [] });
  const ctx = vm.createContext({
    $: (s) => nodes[s] || null,
    document: doc,
    window: { CSS: { supports: () => false }, matchMedia: () => ({ matches: false }) },
    HTMLDialogElement: function HTMLDialogElement() {},
    performance: { now: () => now },
    requestAnimationFrame: (fn) => fn(),
    URL, AbortController, Blob, fetch, navigator: {}, CSS: { escape: String },
    state: { machines }, ext: [], IMG_FIXED: /$^/,
    fvCur: { path: "/docs/side/readme.md", machine: "" },
    rvCur: { path: "/docs/wide/readme.md", machine: "reader" },
    directOfMachine: () => false,
    hubOf: () => null,
    routeReq: (url) => ({ url }),
    thumbs: new Map(),
    thumbMeta: new Map(),
    narrow: () => isNarrow,
    view: "collie",
    viewScroller: () => null,
    trackOverlay(_overlay, restore) { overlayRestore = restore; }, untrackOverlay() {},
    markProgrammaticScroll() {},
    fmtSize: String,
    machineName: String,
  });
  ctx.HTMLDialogElement.prototype.closedBy = "any";
  vm.runInContext(zoomSource, ctx);
  ctx.duomuImageZoom = ctx.window.duomuImageZoom;
  vm.runInContext(
    fileSource + relativePathSource + source + "\nglobalThis.__lb = { collectGallery, markdownGallery, openLightbox, updateLightbox, zoomLbTo: lbZoom.zoomTo, get state() { return { scale: lbZoom.scale, x: lbZoom.x, y: lbZoom.y, idx: lbIdx }; } };",
    ctx,
  );
  const api = ctx.__lb;
  api.openLightbox([
    { url: "blob:one", alt: "one.png" },
    { url: "blob:two", alt: "two.png" },
  ], 0);
  const cx = imgLeft + imgW / 2, cy = imgTop + imgH / 2;
  const screenPoint = (fx, fy) => {
    const { scale, x, y } = api.state;
    return {
      x: cx + x + (fx - 0.5) * imgW * scale,
      y: cy + y + (fy - 0.5) * imgH * scale,
    };
  };
  return {
    lightbox, lbStage, lbImg, doc, api, screenPoint, nodes,
    restoreOverlay() { return overlayRestore?.(); },
    advance(ms) { now += ms; },
  };
}

test("wheel zoom on landscape and portrait keeps focal point fixed under cursor with no-anim", () => {
  for (const cfg of [
    { stageW: 1280, stageH: 800, imgLeft: 171, imgTop: 66, imgW: 939, imgH: 704 },
    { stageW: 1280, stageH: 800, imgLeft: 442, imgTop: 66, imgW: 396, imgH: 704, natW: 900, natH: 1600 },
  ]) {
    const lb = makeLightbox(cfg);
    const target = lb.screenPoint(0.75, 0.25);
    for (let i = 0; i < 6; i++) {
      lb.lightbox.emit("wheel", { clientX: target.x, clientY: target.y, deltaX: 0, deltaY: -120, deltaMode: 0, ctrlKey: false });
      assert.equal(lb.lightbox.classList.contains("no-anim"), true);
      const after = lb.screenPoint(0.75, 0.25);
      assert.ok(Math.abs(after.x - target.x) < 0.01, `driftX=${after.x - target.x}`);
      assert.ok(Math.abs(after.y - target.y) < 0.01, `driftY=${after.y - target.y}`);
    }
    for (let i = 0; i < 4; i++) {
      lb.lightbox.emit("wheel", { clientX: target.x, clientY: target.y, deltaX: 0, deltaY: 120, deltaMode: 0, ctrlKey: false });
      const after = lb.screenPoint(0.75, 0.25);
      assert.ok(Math.abs(after.x - target.x) < 0.01, `out driftX=${after.x - target.x}`);
      assert.ok(Math.abs(after.y - target.y) < 0.01, `out driftY=${after.y - target.y}`);
    }
  }
});

test("a backdrop tap keeps the modal open through pointerup and consumes the click", () => {
  for (const pointerType of ["touch", "mouse"]) {
    const lb = makeLightbox();
    lb.lightbox.getAnimations = () => [];
    const point = { pointerId: 1, pointerType, button: 0, clientX: 25, clientY: 45 };
    let stopped = false;
    const click = { stopPropagation() { stopped = true; } };

    lb.lbStage.emit("pointerdown", point);
    lb.lbStage.emit("pointermove", { ...point, clientX: 35 });
    lb.lbStage.emit("pointerup", { ...point, clientX: 35 });
    lb.lbStage.emit("click", click);
    assert.equal(lb.lightbox.open, true);
    assert.equal(stopped, false);

    lb.lbStage.emit("pointerdown", point);
    lb.lbStage.emit("pointerup", point);
    assert.equal(lb.lightbox.open, true);
    lb.lbStage.emit("click", click);
    assert.equal(lb.lightbox.open, false);
    assert.equal(stopped, true);
  }
});

test("2-finger pinch tracks midpoint pan and hands off remaining finger without jumping", () => {
  const lb = makeLightbox({ stageW: 390, stageH: 844, imgLeft: 16, imgTop: 305, imgW: 358, imgH: 269, isNarrow: true });
  const startPt = lb.screenPoint(0.25, 0.25);
  lb.lbStage.emit("pointerdown", { pointerId: 1, pointerType: "touch", clientX: startPt.x - 20, clientY: startPt.y, target: lb.lbImg });
  lb.lbStage.emit("pointerdown", { pointerId: 2, pointerType: "touch", clientX: startPt.x + 20, clientY: startPt.y, target: lb.lbImg });
  // Spread 2.5x while shifting midpoint (+35, +40)
  const midX = startPt.x + 35, midY = startPt.y + 40;
  lb.lbStage.emit("pointermove", { pointerId: 1, pointerType: "touch", clientX: midX - 50, clientY: midY });
  lb.lbStage.emit("pointermove", { pointerId: 2, pointerType: "touch", clientX: midX + 50, clientY: midY });
  assert.ok(Math.abs(lb.api.state.scale - 2.5) < 0.01);
  const afterPinch = lb.screenPoint(0.25, 0.25);
  assert.ok(Math.abs(afterPinch.x - midX) < 0.1, `pinch driftX=${afterPinch.x - midX}`);
  assert.ok(Math.abs(afterPinch.y - midY) < 0.1, `pinch driftY=${afterPinch.y - midY}`);

  // Lift finger 2, pan with finger 1 by (+20, -15), then lift finger 1 (must stay zoomed)
  lb.lbStage.emit("pointerup", { pointerId: 2, pointerType: "touch", clientX: midX + 50, clientY: midY });
  lb.lbStage.emit("pointermove", { pointerId: 1, pointerType: "touch", clientX: midX - 30, clientY: midY - 15 });
  const afterHandoff = lb.screenPoint(0.25, 0.25);
  assert.ok(Math.abs(afterHandoff.x - (midX + 20)) < 0.1);
  assert.ok(Math.abs(afterHandoff.y - (midY - 15)) < 0.1);
  lb.lbStage.emit("pointerup", { pointerId: 1, pointerType: "touch", clientX: midX - 30, clientY: midY - 15 });
  assert.ok(lb.api.state.scale > 2);
});

test("touch double-tap toggles zoom at tap point; mouse single-click toggles zoom at click point", () => {
  const lb = makeLightbox({ stageW: 390, stageH: 844, imgLeft: 16, imgTop: 305, imgW: 358, imgH: 269, isNarrow: true });
  const pt = lb.screenPoint(0.25, 0.25);
  // First touch tap does not zoom
  lb.lbStage.emit("pointerdown", { pointerId: 1, pointerType: "touch", clientX: pt.x, clientY: pt.y, target: lb.lbImg });
  lb.lbStage.emit("pointerup", { pointerId: 1, pointerType: "touch", clientX: pt.x, clientY: pt.y, target: lb.lbImg });
  assert.equal(lb.api.state.scale, 1);
  // Second touch tap within 320ms zooms in at pt (animated: no-anim off)
  lb.advance(120);
  lb.lbStage.emit("pointerdown", { pointerId: 2, pointerType: "touch", clientX: pt.x, clientY: pt.y, target: lb.lbImg });
  lb.lbStage.emit("pointerup", { pointerId: 2, pointerType: "touch", clientX: pt.x, clientY: pt.y, target: lb.lbImg });
  assert.ok(lb.api.state.scale > 1.5);
  assert.equal(lb.lightbox.classList.contains("no-anim"), false);
  const after = lb.screenPoint(0.25, 0.25);
  assert.ok(Math.abs(after.x - pt.x) < 0.1);
  assert.ok(Math.abs(after.y - pt.y) < 0.1);

  // Mouse single click zooms back out
  lb.lbStage.emit("pointerdown", { pointerId: 3, pointerType: "mouse", button: 0, clientX: pt.x, clientY: pt.y, target: lb.lbImg });
  lb.lbStage.emit("pointerup", { pointerId: 3, pointerType: "mouse", button: 0, clientX: pt.x, clientY: pt.y, target: lb.lbImg });
  assert.equal(lb.api.state.scale, 1);
});

test("horizontal touch swipe & trackpad wheel switch slides only at 1x, never while zoomed", () => {
  const lb = makeLightbox();
  // Touch left swipe at 1x -> next slide (idx 1)
  lb.lbStage.emit("pointerdown", { pointerId: 1, pointerType: "touch", clientX: 300, clientY: 400, target: lb.lbImg });
  lb.lbStage.emit("pointermove", { pointerId: 1, pointerType: "touch", clientX: 180, clientY: 402 });
  lb.lbStage.emit("pointerup", { pointerId: 1, pointerType: "touch", clientX: 180, clientY: 402 });
  assert.equal(lb.api.state.idx, 1);

  // Trackpad horizontal wheel right swipe (deltaX < 0) -> prev slide (idx 0), inertia ignored
  lb.lightbox.emit("wheel", { clientX: 640, clientY: 400, deltaX: -40, deltaY: 0, deltaMode: 0, ctrlKey: false });
  lb.lightbox.emit("wheel", { clientX: 640, clientY: 400, deltaX: -40, deltaY: 0, deltaMode: 0, ctrlKey: false });
  assert.equal(lb.api.state.idx, 0);
  lb.advance(100);
  lb.lightbox.emit("wheel", { clientX: 640, clientY: 400, deltaX: -80, deltaY: 0, deltaMode: 0, ctrlKey: false });
  assert.equal(lb.api.state.idx, 0, "inertia during cooldown must not double-switch");

  // Zoom in, then both touch drag and horizontal wheel must NOT switch slides
  lb.api.zoomLbTo(2.5, 640, 418, true);
  lb.advance(600);
  lb.lightbox.emit("wheel", { clientX: 640, clientY: 400, deltaX: 120, deltaY: 0, deltaMode: 0, ctrlKey: false });
  assert.equal(lb.api.state.idx, 0);
  lb.lbStage.emit("pointerdown", { pointerId: 2, pointerType: "touch", clientX: 300, clientY: 400, target: lb.lbImg });
  lb.lbStage.emit("pointermove", { pointerId: 2, pointerType: "touch", clientX: 100, clientY: 400 });
  lb.lbStage.emit("pointerup", { pointerId: 2, pointerType: "touch", clientX: 100, clientY: 400 });
  assert.equal(lb.api.state.idx, 0);
});

test("keyboard +/- scales pan proportionally around screen center", () => {
  const lb = makeLightbox();
  const pt = lb.screenPoint(0.75, 0.25);
  lb.api.zoomLbTo(2, pt.x, pt.y, true);
  // Remember what image point is currently at the image's untransformed center (cx, cy)
  const midBefore = {
    u: -lb.api.state.x / lb.api.state.scale,
    v: -lb.api.state.y / lb.api.state.scale,
  };
  lb.doc.emit("keydown", { key: "+" });
  const midAfter = {
    u: -lb.api.state.x / lb.api.state.scale,
    v: -lb.api.state.y / lb.api.state.scale,
  };
  assert.ok(Math.abs(midAfter.u - midBefore.u) < 0.01);
  assert.ok(Math.abs(midAfter.v - midBefore.v) < 0.01);
});

test("the gallery follows message order and opens the clicked occurrence of a repeated attachment", () => {
  const lb = makeLightbox();
  const thread = { querySelectorAll: () => [first, linked, second, repeated, avatar] };
  const firstMessage = { closest: () => thread };
  const nextMessage = { closest: () => thread };
  const image = (message, path, link = false) => {
    const node = el({
      dataset: link ? { path } : { img: path },
      matches: () => link,
      closest: (selector) => selector === ".msg" ? message : null,
    });
    if (!link) node.classList.add("thumb");
    return node;
  };
  const first = image(firstMessage, "/one.png");
  const linked = image(firstMessage, "/two.png", true);
  const second = image(firstMessage, "/two.png");
  const repeated = image(nextMessage, "/one.png");
  const avatar = image(null, "/avatar.png");
  const { items, index } = lb.api.collectGallery(repeated, { path: "/one.png" });
  assert.deepEqual(Array.from(items, (item) => item.path), ["/one.png", "/two.png", "/one.png"]);
  assert.equal(index, 2);
});

test("file images with the same path on different machines keep separate slides", () => {
  const lb = makeLightbox();
  const scope = { closest: () => null, querySelectorAll: () => [local, node] };
  const image = (machine) => {
    const item = el({ dataset: { img: "/docs/shot.png", imgMachine: machine },
      closest: (selector) => selector === ".msg" ? scope : null });
    item.classList.add("thumb");
    return item;
  };
  const local = image(""), node = image("devbox");
  const { items, index } = lb.api.collectGallery(node, { path: "/docs/shot.png", machine: "devbox" });
  assert.deepEqual(Array.from(items, (item) => item.machine), ["", "devbox"]);
  assert.equal(index, 1);
});

test("Markdown readers collect embedded images and image links in document order", () => {
  const { api } = makeLightbox({ machines: [{ id: "remote", name: "devbox" }] });
  for (const [readerClass, dir, machine] of [["fv-md", "side", ""], ["rv-md", "wide", "reader"]]) {
    const entries = [];
    const scope = el({ querySelectorAll: () => entries, contains: (entry) => entries.includes(entry) });
    scope.classList.add(readerClass);
    const entry = (selector, props) => {
      const node = el({
        matches: (value) => value === selector,
        closest: (value) => value === ".fv-md, .rv-md" ? scope : value.split(", ").includes(selector) ? node : null,
        ...props,
      });
      entries.push(node);
      return node;
    };
    const embedded = entry(".thumb[data-img]", { dataset: { img: "/docs/photo.png", imgMachine: machine } });
    embedded.classList.add("thumb");
    const remote = entry("a.fpath[data-path]", { dataset: { path: "/docs/photo.png", fileMachine: "devbox" } });
    const ordinary = entry("a.fpath[data-relative-file]", { dataset: { relativeFile: "details.md" } });
    const absoluteNonImage = entry("a.fpath[data-path]", { dataset: { path: "/docs/details.md" } });
    const relative = entry("a.fpath[data-relative-file]", { dataset: { relativeFile: "images/diagram.svg" } });
    const absoluteImage = entry("a.fpath[data-path]", { dataset: { path: "/docs/screenshot.jpg" } });
    const httpNonImage = entry('a[href^="http" i]', {
      tagName: "A", protocol: "https:", pathname: "/redirect", href: "https://example.test/redirect?next=a.png",
    });
    const httpImage = entry('a[href^="http" i]', {
      tagName: "A", protocol: "https:", pathname: "/chart.webp", href: "https://example.test/chart.webp?v=1#preview",
    });
    const child = { closest: (selector) => embedded.closest(selector) };
    const expected = [
      ["/docs/photo.png", machine], ["/docs/photo.png", "remote"],
      [`/docs/${dir}/images/diagram.svg`, machine], ["/docs/screenshot.jpg", machine], [httpImage.href, undefined],
    ];
    for (const [target, selected] of [[child, 0], [remote, 1], [relative, 2], [absoluteImage, 3], [httpImage, 4]]) {
      const { items, index } = api.markdownGallery(target, scope);
      assert.deepEqual(Array.from(items, (item) => [item.path || item.url, item.machine]), expected);
      assert.equal(index, selected);
    }
    assert.equal(api.markdownGallery(ordinary, scope), undefined);
    assert.equal(api.markdownGallery(absoluteNonImage, scope), undefined);
    assert.equal(api.markdownGallery(httpNonImage, scope), undefined);
  }
});

test("first and last slides hold at the edge and a dragged image resists then snaps back", () => {
  const lb = makeLightbox();
  const { "#lb-prev": prev, "#lb-next": next } = lb.nodes;
  const swipeOutward = (dx) => {
    const at = { pointerId: 1, pointerType: "touch", clientX: 300, clientY: 400 };
    const moved = { ...at, clientX: at.clientX + dx };
    lb.lbStage.emit("pointerdown", { ...at, target: lb.lbImg });
    lb.lbStage.emit("pointermove", moved);
    lb.lbStage.emit("lostpointercapture", { ...moved, target: lb.lbImg });
    assert.equal(lb.lbImg.style.transform, `translate3d(${(dx * 0.23).toFixed(1)}px, 0, 0)`);
    lb.lbStage.emit("pointerup", moved);
    assert.equal(lb.lbImg.style.transform, "");
    assert.equal(lb.lightbox.classList.contains("no-anim"), false);
  };
  assert.equal(prev.getAttribute("aria-disabled"), "true");
  prev.emit("click");
  lb.doc.emit("keydown", { key: "ArrowLeft" });
  swipeOutward(100);
  assert.equal(lb.api.state.idx, 0);

  next.emit("click");
  assert.equal(lb.api.state.idx, 1);
  assert.equal(next.getAttribute("aria-disabled"), "true");
  next.emit("click");
  lb.doc.emit("keydown", { key: "ArrowRight" });
  lb.lightbox.emit("wheel", { deltaX: 80, deltaY: 0, deltaMode: 0 });
  swipeOutward(-100);
  assert.equal(lb.api.state.idx, 1);
});

test("an expired pointer cancels pan or swipe without disabling animations", () => {
  for (const zoomed of [false, true]) {
    const lb = makeLightbox();
    if (zoomed) lb.api.zoomLbTo(2, 640, 418, true);
    const baseTransform = lb.lbImg.style.transform;
    const from = { pointerId: 1, pointerType: "touch", clientX: 300, clientY: 400, target: lb.lbImg };
    const to = { ...from, clientX: 180 };
    let captures = 0;
    lb.lbStage.setPointerCapture = () => {
      captures++;
      throw new DOMException("Pointer is no longer active", "NotFoundError");
    };
    lb.lbStage.emit("pointerdown", from);
    lb.lbStage.emit("pointermove", to);
    lb.lbStage.emit("pointerup", to);
    assert.equal(captures, 1);
    assert.equal(lb.lbImg.style.transform, baseTransform);
    assert.equal(lb.lightbox.classList.contains("no-anim"), false);
    assert.equal(lb.lightbox.classList.contains("is-dragging"), false);
    assert.equal(lb.api.state.idx, 0);
  }
});

test("losing stage capture cancels the swipe after inheriting capture from the image", () => {
  const lb = makeLightbox();
  const from = { pointerId: 1, pointerType: "touch", clientX: 300, clientY: 400, target: lb.lbImg };
  const to = { ...from, clientX: 180 };
  lb.lbStage.emit("pointerdown", from);
  lb.lbStage.emit("pointermove", to);
  lb.lbStage.emit("lostpointercapture", to);
  assert.equal(lb.lbImg.style.transform, "translate3d(-120.0px, 0, 0)");
  lb.lbStage.emit("lostpointercapture", { ...to, target: lb.lbStage });
  lb.lbStage.emit("pointerup", to);
  assert.equal(lb.lbImg.style.transform, "");
  assert.equal(lb.lightbox.classList.contains("no-anim"), false);
  assert.equal(lb.api.state.idx, 0);
});

test("reader zoom leaves single clicks at 1x and routes 1x swipes only", () => {
  const root = el(), stage = el(), image = el({ offsetWidth: 300, offsetHeight: 200, naturalWidth: 900 });
  const button = el(), percent = el(), moves = [];
  const ctx = vm.createContext({ window: { matchMedia: () => ({ matches: true }) }, performance: { now: () => 1000 } });
  vm.runInContext(zoomSource, ctx);
  const zoom = ctx.window.duomuImageZoom.create({ root, stage, image, button, percent, narrow: () => true,
    canSwipe: () => true, canGo: () => true, onSwipe: (dir) => moves.push(dir) });
  function drag(dx, dy) {
    const mouse = { pointerId: 1, pointerType: "mouse", button: 0, target: image };
    stage.emit("pointerdown", { ...mouse, clientX: 100, clientY: 100 });
    if (dx || dy) stage.emit("pointermove", { ...mouse, clientX: 100 + dx, clientY: 100 + dy });
    stage.emit("pointerup", { ...mouse, clientX: 100 + dx, clientY: 100 + dy });
  }
  drag(0, 0);
  assert.equal(zoom.scale, 1);
  drag(0, 0);
  assert.equal(zoom.scale, 3);
  drag(100, 0);
  assert.ok(zoom.x > 0);
  assert.deepEqual(moves, []);
  button.emit("click");
  assert.equal(percent.textContent, "1x");
  drag(100, 85);
  drag(100, 0);
  drag(-100, 0);
  assert.deepEqual(moves, [-1, 1]);
});

test("lightbox retries other online machines only after a preferred image is missing", async () => {
  for (const [status, fallback, expected, winner] of [
    [200, true, ["origin"], "origin"],
    [404, true, ["origin", "", "other"], "other"],
    [404, false, ["origin"], undefined],
  ]) {
    const requests = [];
    const lb = makeLightbox({
      machines: [{ id: "origin", online: true }, { id: "other", online: true }, { id: "offline" }],
      fetch: async (url) => {
        const machine = new URL(url, "https://local.example").searchParams.get("machine") || "";
        requests.push(machine);
        if (machine !== winner) return new Response(null, { status });
        return new Response("image", { headers: { "X-File-Kind": "image", "X-File-Size": "5" } });
      },
    });
    lb.api.openLightbox([{ path: "/work/chart.png", machine: "origin", fallback }]);
    await new Promise(setImmediate);
    assert.deepEqual(requests, expected);
    if (winner) {
      assert.match(lb.nodes["#lb-meta"].textContent, new RegExp(winner));
      assert.equal(lb.lbImg.hidden, false);
    } else {
      assert.equal(lb.lbImg.hidden, true);
    }
    lb.lightbox.close();
  }
});

test("lightbox pagination preserves the current slide and ignores stale galleries", () => {
  const lb = makeLightbox();
  const initial = [{ url: "blob:first" }, { url: "blob:second" }];
  lb.api.openLightbox(initial, 0);
  lb.nodes["#lb-next"].emit("click");
  const shown = lb.lbImg.src;
  lb.api.updateLightbox(initial, [...initial.map((item) => ({ ...item })), { url: "blob:third" }]);
  assert.equal(lb.api.state.idx, 1);
  assert.equal(lb.lbImg.src, shown);
  assert.equal(lb.nodes["#lb-count"].textContent, "2 / 3");

  lb.api.openLightbox([{ url: "blob:other" }], 0);
  const other = lb.lbImg.src;
  lb.api.updateLightbox(initial, [...initial, { url: "blob:stale" }]);
  assert.equal(lb.lbImg.src, other);
  assert.equal(lb.api.state.idx, 0);
});

test("lightbox history restores the expanded gallery at the selected slide", () => {
  const lb = makeLightbox();
  const initial = [{ url: "blob:first" }];
  lb.api.openLightbox(initial, 0);
  const expanded = [...initial.map((item) => ({ ...item })), { url: "blob:second" }];
  lb.api.updateLightbox(initial, expanded);
  lb.nodes["#lb-next"].emit("click");
  assert.equal(lb.lbImg.src, "blob:second");

  lb.lightbox.close();
  lb.lbImg.hidden = true;
  lb.lbImg.src = "";
  lb.restoreOverlay();
  assert.equal(lb.lightbox.open, true);
  assert.equal(lb.api.state.idx, 1);
  assert.equal(lb.lbImg.hidden, false);
  assert.equal(lb.lbImg.src, "blob:second");
  assert.equal(lb.nodes["#lb-count"].textContent, "2 / 2");
});

test("collectGallery excludes inbox reaction emojis, inline emojis, button images and avatars", () => {
  const lb = makeLightbox();
  const makeImg = (url, alt, selectors = []) => {
    const node = el({
      tagName: "IMG",
      currentSrc: url,
      dataset: {},
      matches: () => false,
      closest: (sel) => {
        if (sel === ".msg") return msg;
        if (selectors.some((s) => sel.split(/\s*,\s*/).includes(s))) return node;
        return null;
      },
    });
    if (alt) node.setAttribute("alt", alt);
    return node;
  };
  const inlineEmoji = makeImg("/api/inbox/avatar?src=emoji1", "[赞]", [".im-emoji"]);
  const photo = makeImg("/api/inbox/media?id=photo1", "附图");
  const reactionEmoji = makeImg("/api/inbox/avatar?src=emoji2", "", ["button", ".lark-inbox-emoji"]);
  const forwardAvatar = makeImg("/api/inbox/avatar?src=ava1", "", ["button", ".inbox-pic"]);
  const msg = {
    closest: () => null,
    querySelectorAll: () => [inlineEmoji, photo, reactionEmoji, forwardAvatar],
  };

  const { items, index } = lb.api.collectGallery(photo, { url: photo.currentSrc, alt: "附图" });
  assert.deepEqual(Array.from(items, (item) => item.url), ["/api/inbox/media?id=photo1"]);
  assert.equal(index, 0);
});

test("clicking inbox reaction emojis, inline emojis, button images or avatars inside .msg does not open the lightbox", () => {
  const clickStart = app.indexOf('  document.addEventListener("click", (e) => {\n    const wide = e.target.closest("#fv-wide");', start);
  const clickEnd = app.indexOf("  // Wide screens: a panel to the right of the conversation", clickStart);
  assert.ok(clickStart >= 0 && clickEnd > clickStart, "raw image click handler section");
  const rawIgnoreSource = app.match(/^  const RAW_IMG_IGNORE = .*;$/m);
  assert.ok(rawIgnoreSource, "RAW_IMG_IGNORE declaration");

  const doc = el();
  const opened = [];
  const ctx = vm.createContext({
    document: doc,
    window: {},
    navigator: {},
    matchMedia: () => ({ matches: false }),
    location: { hash: "" },
    openLightbox: (items, index) => opened.push({ items, index }),
    collectGallery: (_el, fallback) => ({ items: [fallback], index: 0 }),
    markdownGallery: () => null,
    thumbItem: () => ({}),
    fileLinkTarget: () => ({}),
    IMG_EXT: /\.(?:png|jpg)$/i,
    view: "auto",
  });
  vm.runInContext(rawIgnoreSource[0] + "\n" + app.slice(clickStart, clickEnd), ctx);

  const clickImg = (url, alt, extraClosest = []) => {
    const img = el({
      tagName: "IMG",
      currentSrc: url,
      dataset: {},
      closest(sel) {
        const parts = sel.split(/\s*,\s*/);
        if (parts.includes(".msg img")) return img;
        if (extraClosest.some((s) => parts.includes(s))) return img;
        return null;
      },
    });
    if (alt) img.setAttribute("alt", alt);
    doc.emit("click", { target: img, button: 0 });
  };

  clickImg("/api/inbox/avatar?src=thumbsup", "", ["button", ".lark-inbox-emoji"]);
  clickImg("/api/inbox/avatar?src=heart", "", ["button", ".lark-inbox-emoji"]);
  clickImg("/api/inbox/avatar?src=inline", "[赞]", [".im-emoji"]);
  clickImg("/api/inbox/avatar?src=ava", "", ["button", ".inbox-pic"]);
  assert.equal(opened.length, 0);

  clickImg("/api/inbox/media?id=photo1", "真实图片");
  assert.equal(opened.length, 1);
  assert.equal(opened[0].items[0].url, "/api/inbox/media?id=photo1");
});
