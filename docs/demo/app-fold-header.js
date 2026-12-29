// Foldable expanded split-view header fitter (600px-760px coarse touch):
// - Active only while the sidebar is expanded (collapsed state stays identical to baseline).
// - Drops trailing header badges whole before mid-word clipping and restores them as room returns.
// - Keeps #v-duomu meta single-line: drops model -> workers -> idle -> restart
//   hint -> context before problem states (exhausted / delivery paused / error).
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
  const MIN_VISIBLE_CHARS = 5;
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
    head.querySelector(".d-meta")?.removeAttribute("data-hdr-meta-tight");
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

  function textTooNarrow(el, minChars, fallbackPx) {
    if (!el || !isVisible(el)) return false;
    const text = el.textContent.trim();
    if (!text) return false;
    if (el.scrollWidth <= el.clientWidth + 1) return false;
    if (typeof document.createTreeWalker !== "function" || typeof document.createRange !== "function") {
      return el.clientWidth < Math.min(el.scrollWidth, fallbackPx) - 0.5;
    }
    const node = document.createTreeWalker(el, NodeFilter.SHOW_TEXT).nextNode();
    if (!node) return el.clientWidth < Math.min(el.scrollWidth, fallbackPx) - 0.5;
    const chars = [...node.data];
    const target = Math.min(chars.length, minChars);
    let off = 0;
    for (let i = 0; i < target; i++) off += chars[i].length;
    const range = document.createRange();
    range.setStart(node, 0);
    range.setEnd(node, off);
    return el.clientWidth < range.getBoundingClientRect().width - 0.5;
  }

  function nameOverflows(head, nameEl, badges) {
    const nameRect = nameEl.getBoundingClientRect();
    if (nameRect.width <= 0) return false;
    if (nameEl.scrollWidth > nameEl.clientWidth + 1) return true;
    const titleSpan = nameEl.firstElementChild;
    if (titleSpan && head.parentElement?.id !== "v-duomu") {
      const minW = Math.min(titleSpan.scrollWidth, MIN_SESSION_TITLE_W);
      if (titleSpan.clientWidth < minW - 0.5 || textTooNarrow(titleSpan, MIN_VISIBLE_CHARS, MIN_SESSION_TITLE_W)) return true;
    }
    for (const badge of badges) {
      if (badge.hasAttribute("data-hdr-fit-hide")) continue;
      const br = badge.getBoundingClientRect();
      if (badge.scrollWidth > badge.clientWidth + 1 || br.right > nameRect.right + 0.5) return true;
    }
    return false;
  }

  function metaOverflows(meta, checkChildClip = false) {
    const mr = meta.getBoundingClientRect();
    if (mr.width <= 0) return false;
    if (meta.scrollWidth > meta.clientWidth + 1) return true;
    for (const child of meta.children) {
      if (!isVisible(child) || !child.textContent.trim()) continue;
      const cr = child.getBoundingClientRect();
      if ((checkChildClip && child.scrollWidth > child.clientWidth + 1) || cr.right > mr.right + 0.5) return true;
    }
    return false;
  }

  function routerStatusKind(el) {
    if (!el) return "normal";
    const text = el.textContent.trim();
    if (!text) return "normal";
    const t = (key, fb) => globalThis.DuomuI18n?.t?.(key) ?? fb;
    const normalSet = new Set([
      t("status.idle", "空闲"), "空闲", "Idle",
      t("collie.asleep", "休眠中"), "休眠中", "Asleep",
      t("collie.starting", "正在唤醒"), "正在唤醒", "Waking up",
      t("collie.background", "后台处理中"), "后台处理中", "Working in background",
      t("chat.wrappingUp", "在收尾"), "在收尾", "Wrapping up",
      t("chat.waitingHandover", "等待交接"), "等待交接", "Waiting for handover",
      t("fallback.switchingShort", "切换中"), "切换中", "Switching",
    ]);
    if (normalSet.has(text)) return "normal";
    const problemSet = new Set([
      t("fallback.exhaustedShort", "已耗尽"), "已耗尽", "Quota exhausted",
      t("collie.failed", "出错了"), "出错了", "Error",
      t("collie.blocked", "等你确认"), "等你确认", "Needs approval",
      t("collie.startupCancelled", "已暂停启动"), "已暂停启动", "Startup paused",
    ]);
    if (problemSet.has(text)) return "problem";
    if (el.classList.contains("error") || el.classList.contains("failed") || el.classList.contains("blocked")) return "problem";
    if (el.querySelector(".dot.error, .dot.failed, .dot.blocked")) return "problem";
    return "normal";
  }

  function routerQueueKind(el) {
    if (!el) return "workers";
    const text = el.textContent.trim();
    if (!text) return "workers";
    const paused = globalThis.DuomuI18n?.t?.("chat.paused");
    if (text === paused || text === "已暂停投递" || text === "Delivery paused") return "paused";
    if (/排队|\bqueued\b/i.test(text)) return "queued";
    return "workers";
  }

  function fitDuomuMeta(head) {
    const meta = head.querySelector(".d-meta");
    if (!meta) return;
    meta.removeAttribute("data-hdr-meta-tight");
    const model = meta.querySelector("#router-model");
    const queue = meta.querySelector("#router-queue");
    const status = meta.querySelector("#router-status");
    const apply = meta.querySelector("#router-apply");
    const ctx = meta.querySelector("#router-ctx");
    const ctxLabel = meta.querySelector("#router-ctx .ctx-l");
    const qKind = routerQueueKind(queue);
    const sKind = routerStatusKind(status);
    // Drop order: model -> worker count -> idle/normal status -> restart hint
    // -> context label -> context % -> queued count -> paused delivery -> error status.
    const dropOrder = [
      model,
      qKind === "workers" ? queue : null,
      sKind === "normal" ? status : null,
      apply,
      ctxLabel,
      ctx,
      qKind === "queued" ? queue : null,
      qKind === "paused" ? queue : null,
      sKind === "problem" ? status : null,
    ].filter(Boolean);
    const problemEls = new Set([
      qKind === "paused" ? queue : null,
      sKind === "problem" ? status : null,
    ].filter(Boolean));
    for (const el of dropOrder) {
      if (!metaOverflows(meta, true)) break;
      if (!isVisible(el) || !el.textContent.trim()) continue;
      if (problemEls.has(el) && !meta.hasAttribute("data-hdr-meta-tight")) {
        meta.setAttribute("data-hdr-meta-tight", "");
        if (!metaOverflows(meta, true)) break;
      }
      if (el.parentElement === meta) {
        const remaining = [...meta.children].some((c) => c !== el && isVisible(c) && c.textContent.trim());
        if (!remaining) break;
      }
      el.setAttribute("data-hdr-fit-hide", "");
    }
    if (meta.hasAttribute("data-hdr-meta-tight")) {
      const visibleCount = [...meta.children].filter((c) => isVisible(c) && c.textContent.trim()).length;
      if (visibleCount <= 1) meta.removeAttribute("data-hdr-meta-tight");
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
      if (textTooNarrow(cwd, MIN_VISIBLE_CHARS, MIN_CWD_W)) return true;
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

  function fitExtMeta(head) {
    const meta = head.querySelector(".d-meta");
    if (!meta) return;
    const cwd = meta.querySelector("#x-cwd");
    if (cwd && isVisible(cwd) && (metaOverflows(meta) || textTooNarrow(cwd, MIN_VISIBLE_CHARS, MIN_CWD_W))) {
      cwd.setAttribute("data-hdr-fit-hide", "");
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
    else if (viewId === "v-ext") fitExtMeta(head);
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
