// Foldable expanded split-view header fitter (600px-760px coarse touch):
// - Active only while the sidebar is expanded (collapsed state stays identical to baseline).
// - Drops trailing header badges whole before mid-word clipping and restores them as room returns.
// - Keeps #v-duomu meta single-line while preserving #router-ctx ("上下文 XX%") highest priority.
// - Prevents #detail #d-ctx token count (.ctx-n, e.g. "214k / 272k") from slicing mid-text.
// - Protects #detail / #v-ext titles when a mode segmented control would crush them.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get fitFoldHeaders() { return fitAll; },
  };

  const FOLD_HEADER_QUERY = "(min-width: 600px) and (max-width: 760px) and (min-height: 501px) and (pointer: coarse)";
  const MIN_SESSION_TITLE_W = 72;
  const MIN_SEG_ROW_TITLE_W = 110;
  const MIN_CWD_W = 36;
  const HEAD_SELECTORS = ["#v-duomu > .d-head", "#v-ext > .d-head", "#detail > .d-head"];

  const app = (0, shared.$)("#app");
  const foldMQ = typeof matchMedia === "function" ? matchMedia(FOLD_HEADER_QUERY) : { matches: false };
  let fitting = false;
  let frame = 0;

  function isVisible(el) {
    if (!el || el.hidden) return false;
    const cs = getComputedStyle(el);
    return cs.display !== "none" && cs.visibility !== "hidden";
  }

  function isExpandedFold() {
    return Boolean(foldMQ.matches && app && !app.classList.contains("sidebar-collapsed"));
  }

  function clearHead(head) {
    head.removeAttribute("data-hdr-seg-wrap");
    head.querySelectorAll("[data-hdr-fit-hide]").forEach((el) => el.removeAttribute("data-hdr-fit-hide"));
  }

  function syncSegWrap(head) {
    const viewId = head.parentElement?.id;
    if (viewId !== "detail" && viewId !== "v-ext") {
      head.removeAttribute("data-hdr-seg-wrap");
      return;
    }
    const seg = head.querySelector(":scope > .seg");
    if (!seg || !isVisible(seg)) {
      head.removeAttribute("data-hdr-seg-wrap");
      return;
    }
    const cs = getComputedStyle(head);
    const padL = parseFloat(cs.paddingLeft) || 0;
    const padR = parseFloat(cs.paddingRight) || 0;
    const gap = parseFloat(cs.columnGap) || 0;
    const innerW = head.clientWidth - padL - padR;
    let fixedW = 0;
    let topCount = 0;
    for (const child of head.children) {
      if (child.classList.contains("d-title") || child.hasAttribute("data-hdr-slots") || child.classList.contains("cwd-tip")) continue;
      if (!isVisible(child)) continue;
      const ccs = getComputedStyle(child);
      const ml = parseFloat(ccs.marginLeft) || 0;
      const mr = child === seg ? 0 : (parseFloat(ccs.marginRight) || 0);
      fixedW += child.offsetWidth + ml + mr;
      topCount++;
    }
    const projectedTitleW = innerW - fixedW - gap * topCount;
    head.toggleAttribute("data-hdr-seg-wrap", projectedTitleW < MIN_SEG_ROW_TITLE_W);
  }

  function collectBadges(head) {
    const nameEl = head.querySelector(".d-name");
    if (!nameEl) return { nameEl: null, badges: [], where: null };
    if (head.parentElement?.id === "v-duomu") {
      const where = nameEl.querySelector("#router-where");
      const kind = nameEl.querySelector("#router-kind");
      const list = [];
      if (kind && !kind.hidden && kind.textContent.trim()) list.push(kind);
      if (where && !where.hidden) {
        for (const chip of where.querySelectorAll(":scope > .kind")) {
          if (!chip.hidden && chip.textContent.trim()) list.push(chip);
        }
      }
      return { nameEl, badges: list, where };
    }
    const list = [...nameEl.querySelectorAll(":scope > .kind, :scope > .tag")].filter(
      (el) => !el.hidden && el.textContent.trim() && isVisible(el),
    );
    return { nameEl, badges: list, where: null };
  }

  function nameOverflows(head, nameEl, badges) {
    const nameRect = nameEl.getBoundingClientRect();
    if (nameRect.width <= 0) return false;
    if (nameEl.scrollWidth > nameEl.clientWidth + 1) return true;
    const titleSpan = nameEl.firstElementChild;
    if (titleSpan && head.parentElement?.id !== "v-duomu") {
      const fontSize = parseFloat(getComputedStyle(titleSpan).fontSize) || 15;
      const minW = Math.min(titleSpan.scrollWidth, Math.max(MIN_SESSION_TITLE_W, Math.ceil(fontSize * 5) + 8));
      if (titleSpan.clientWidth < minW - 0.5) return true;
    }
    for (const badge of badges) {
      if (badge.hasAttribute("data-hdr-fit-hide")) continue;
      const br = badge.getBoundingClientRect();
      if (badge.scrollWidth > badge.clientWidth + 1 || br.right > nameRect.right + 0.5) return true;
    }
    return false;
  }

  function metaOverflows(meta) {
    const mr = meta.getBoundingClientRect();
    if (mr.width <= 0) return false;
    if (meta.scrollWidth > meta.clientWidth + 1) return true;
    for (const child of meta.children) {
      if (!isVisible(child) || !child.textContent.trim()) continue;
      const cr = child.getBoundingClientRect();
      if (cr.right > mr.right + 0.5) return true;
    }
    return false;
  }

  function fitDuomuMeta(head) {
    const meta = head.querySelector(".d-meta");
    if (!meta) return;
    // Drop lowest-priority items first so #router-ctx ("上下文 XX%") stays visible last.
    const dropOrder = [
      meta.querySelector("#router-model"),
      meta.querySelector("#router-queue"),
      meta.querySelector("#router-status"),
      meta.querySelector("#router-ctx .ctx-l"),
      meta.querySelector("#router-apply"),
      meta.querySelector("#router-ctx"),
    ].filter(Boolean);
    for (const el of dropOrder) {
      if (!metaOverflows(meta)) break;
      if (!isVisible(el) || !el.textContent.trim()) continue;
      el.setAttribute("data-hdr-fit-hide", "");
    }
  }

  function fitDetailMeta(head) {
    const meta = head.querySelector(".d-meta");
    if (!meta) return;
    const ctx = meta.querySelector("#d-ctx");
    const cwd = meta.querySelector("#d-cwd");
    const detailOverflows = () => {
      if (metaOverflows(meta)) return true;
      if (ctx && isVisible(ctx) && ctx.scrollWidth > ctx.clientWidth + 1) return true;
      if (cwd && isVisible(cwd) && cwd.textContent.trim()) {
        const minCwd = Math.min(cwd.scrollWidth, MIN_CWD_W);
        if (cwd.clientWidth < minCwd - 0.5) return true;
      }
      return false;
    };
    const dropOrder = [
      meta.querySelector("#d-ctx .ctx-n"),
      cwd,
      meta.querySelector("#d-ctx .ctx-l"),
      ctx,
    ].filter(Boolean);
    for (const el of dropOrder) {
      if (!detailOverflows()) break;
      if (!isVisible(el) || !el.textContent.trim()) continue;
      el.setAttribute("data-hdr-fit-hide", "");
    }
  }

  function fitHead(head) {
    if (!head) return;
    if (!isExpandedFold()) {
      clearHead(head);
      return;
    }
    const view = head.closest(".view");
    if (!view || view.hidden || head.clientWidth <= 0) return;

    syncSegWrap(head);

    head.querySelectorAll("[data-hdr-fit-hide]").forEach((el) => el.removeAttribute("data-hdr-fit-hide"));

    const { nameEl, badges, where } = collectBadges(head);
    if (nameEl && badges.length) {
      for (let i = badges.length - 1; i >= 0; i--) {
        if (!nameOverflows(head, nameEl, badges)) break;
        badges[i].setAttribute("data-hdr-fit-hide", "");
        if (where && where.contains(badges[i])) {
          const remaining = [...where.querySelectorAll(":scope > .kind")].some(
            (el) => !el.hidden && !el.hasAttribute("data-hdr-fit-hide") && el.textContent.trim(),
          );
          if (!remaining) where.setAttribute("data-hdr-fit-hide", "");
        }
      }
    }

    const viewId = head.parentElement?.id;
    if (viewId === "v-duomu") fitDuomuMeta(head);
    else if (viewId === "detail") fitDetailMeta(head);
  }

  function fitAll() {
    if (fitting) return;
    fitting = true;
    try {
      for (const sel of HEAD_SELECTORS) {
        const head = (0, shared.$)(sel);
        if (head) fitHead(head);
      }
    } finally {
      fitting = false;
    }
  }

  function scheduleFit() {
    if (frame) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      fitAll();
    });
  }

  const heads = HEAD_SELECTORS.map((sel) => (0, shared.$)(sel)).filter(Boolean);
  if (typeof ResizeObserver === "function" && heads.length) {
    const ro = new ResizeObserver((entries) => {
      if (fitting) return;
      fitting = true;
      try {
        for (const entry of entries) fitHead(entry.target);
      } finally {
        fitting = false;
      }
    });
    for (const head of heads) ro.observe(head);
  }

  if (typeof MutationObserver === "function" && heads.length) {
    const mo = new MutationObserver(() => fitAll());
    if (app) mo.observe(app, { attributes: true, attributeFilter: ["class"] });
    for (const head of heads) {
      const view = head.closest(".view");
      if (view) mo.observe(view, { attributes: true, attributeFilter: ["hidden"] });
      mo.observe(head, { childList: true, attributes: true, subtree: true, attributeFilter: ["hidden"] });
      for (const part of [head.querySelector(".d-name"), head.querySelector(".d-meta")]) {
        if (part) {
          mo.observe(part, { childList: true, characterData: true, subtree: true, attributes: true, attributeFilter: ["hidden", "class"] });
        }
      }
    }
  }

  foldMQ.addEventListener?.("change", fitAll);
  globalThis.DuomuI18n?.onChange?.(scheduleFit);
  document.fonts?.ready?.then(scheduleFit);
  fitAll();
  scheduleFit();
});
