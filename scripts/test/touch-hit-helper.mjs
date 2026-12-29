// Shared helper for browser tests verifying compact visible control geometry
// paired with invisible ::after / ::before touch hit-area expansion (>= 44px).
export function measureTouchHit(el) {
  if (!el) return null;
  const r = el.getBoundingClientRect();
  let hitW = r.width;
  let hitH = r.height;
  for (const pseudo of ["::after", "::before"]) {
    const cs = getComputedStyle(el, pseudo);
    if (cs.content && cs.content !== "none" && cs.position === "absolute" && cs.pointerEvents !== "none") {
      const pw = parseFloat(cs.width) || 0;
      const ph = parseFloat(cs.height) || 0;
      if (pw > hitW) hitW = pw;
      if (ph > hitH) hitH = ph;
    }
  }
  return {
    w: Math.round(r.width * 10) / 10,
    h: Math.round(r.height * 10) / 10,
    hitW: Math.round(hitW * 10) / 10,
    hitH: Math.round(hitH * 10) / 10,
  };
}
