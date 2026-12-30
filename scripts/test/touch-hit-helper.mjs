// Shared helper for browser tests verifying compact visible control geometry
// paired with real elementFromPoint touch hit-area measurement (>= 44px).
// Never trusts computed ::after/::before dimensions alone when clipped by an
// ancestor overflow/scroll container or occluded by a neighboring control.
export function measureTouchHit(el) {
  if (!el) return null;
  const r = el.getBoundingClientRect();
  let cssHitW = r.width;
  let cssHitH = r.height;
  for (const pseudo of ["::after", "::before"]) {
    const cs = getComputedStyle(el, pseudo);
    if (cs.content && cs.content !== "none" && cs.position === "absolute" && cs.pointerEvents !== "none") {
      const pw = parseFloat(cs.width) || 0;
      const ph = parseFloat(cs.height) || 0;
      if (pw > cssHitW) cssHitW = pw;
      if (ph > cssHitH) cssHitH = ph;
    }
  }
  const cx = r.left + r.width / 2;
  const cy = r.top + r.height / 2;
  const inViewport = r.width > 0 && r.height > 0
    && cx >= 0 && cx < window.innerWidth
    && cy >= 0 && cy < window.innerHeight;
  // Nothing takes taps until a point is seen to land on the control.
  let hitW = 0;
  let hitH = 0;
  let clipped = true;
  if (inViewport) {
    const owns = (x, y) => {
      if (x < 0 || y < 0 || x >= window.innerWidth || y >= window.innerHeight) return false;
      const hit = document.elementFromPoint(x, y);
      return !!hit && (hit === el || el.contains(hit));
    };
    if (owns(cx, cy)) {
      const maxPad = 24;
      let topY = cy;
      for (let y = Math.floor(cy); y >= Math.max(0, Math.floor(r.top - maxPad)); y--) {
        if (owns(cx, y)) topY = y;
        else if (y < r.top) break;
      }
      let botY = cy;
      for (let y = Math.ceil(cy); y <= Math.min(window.innerHeight - 1, Math.ceil(r.bottom + maxPad)); y++) {
        if (owns(cx, y)) botY = y;
        else if (y > r.bottom) break;
      }
      let leftX = cx;
      for (let x = Math.floor(cx); x >= Math.max(0, Math.floor(r.left - maxPad)); x--) {
        if (owns(x, cy)) leftX = x;
        else if (x < r.left) break;
      }
      let rightX = cx;
      for (let x = Math.ceil(cx); x <= Math.min(window.innerWidth - 1, Math.ceil(r.right + maxPad)); x++) {
        if (owns(x, cy)) rightX = x;
        else if (x > r.right) break;
      }
      hitH = botY - topY + 1;
      hitW = rightX - leftX + 1;
      clipped = hitH + 1 < cssHitH || hitW + 1 < cssHitW;
    }
  }
  return {
    w: Math.round(r.width * 10) / 10,
    h: Math.round(r.height * 10) / 10,
    hitW: Math.round(hitW * 10) / 10,
    hitH: Math.round(hitH * 10) / 10,
    cssHitW: Math.round(cssHitW * 10) / 10,
    cssHitH: Math.round(cssHitH * 10) / 10,
    clipped,
  };
}

// Evaluate on the title/action row with a deliberately long title.
export function measureBannerRow(row) {
  const label = row.querySelector(".banner-label");
  const style = getComputedStyle(label);
  const buttons = [...row.querySelectorAll("button")];
  const boxes = buttons.map(button => button.getBoundingClientRect());
  const edgesHit = buttons.every((button, i) => {
    const r = boxes[i];
    const y = r.top + r.height / 2;
    return [r.left + 1, r.right - 1].every(x => button.contains(document.elementFromPoint(x, y)));
  });
  return {
    ellipsis: label.scrollWidth > label.clientWidth && style.textOverflow === "ellipsis" &&
      style.overflowX === "hidden" && style.whiteSpace === "nowrap",
    oneRow: boxes.every(r => Math.abs(r.top - boxes[0].top) < 1 && r.height === 32),
    separate: edgesHit && boxes.every((r, i) => r.right <= innerWidth && (!i || r.left >= boxes[i - 1].right)),
  };
}
