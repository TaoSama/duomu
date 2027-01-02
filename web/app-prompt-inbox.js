duomuApp.register(function* (shared) {
  "use strict";
  yield {};

  const model = window.duomuPromptButtons;
  const bar = document.createElement("div");
  bar.className = "qbar prompt-inbox-selection";
  bar.hidden = true;
  bar.setAttribute("role", "toolbar");
  bar.setAttribute("aria-label", window.DuomuI18n?.t("chat.quoteBarAria") ?? "选中的原文");
  document.body.append(bar);
  const readable = ".conv-bubble, .gh-body .msg, .gh-tl-body";
  const cardOf = (el) => el?.closest(".conv-card, .doc-card");
  let pending, timer;
  const coarseMQ = typeof matchMedia === "function" ? matchMedia("(pointer: coarse)") : null;
  const hoverNoneMQ = typeof matchMedia === "function" ? matchMedia("(hover: none)") : null;
  let lastPointerType = "";
  const shouldDock = () => {
    if (lastPointerType === "touch") return true;
    if (lastPointerType === "mouse") return false;
    return (coarseMQ || hoverNoneMQ) ? !!(coarseMQ?.matches || hoverNoneMQ?.matches) : !!shared.narrow?.();
  };
  document.addEventListener("pointerdown", (e) => {
    if (e.isPrimary && e.button === 0 && e.pointerType && e.target?.closest?.(readable)) {
      lastPointerType = e.pointerType;
    }
  }, true);
  document.addEventListener("touchstart", (e) => {
    if (e.target?.closest?.(readable)) lastPointerType = "touch";
  }, { capture: true, passive: true });
  const hide = () => { pending = null; bar.hidden = true; bar.classList.remove("is-docked"); };

  document.addEventListener("selectionchange", () => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      const selection = getSelection();
      if (!shared.promptButtonsOn?.() || !selection?.rangeCount || selection.isCollapsed) return hide();
      const range = selection.getRangeAt(0);
      const start = range.startContainer.parentElement?.closest(readable);
      if (!start || !start.contains(range.endContainer) || start.closest("[hidden]")) return hide();
      const text = selection.toString();
      if (!text.trim()) return hide();
      const card = cardOf(start);
      const input = card?.querySelector("[data-conv-draft-text], [data-conv-input], [data-gh-input], [data-doc-input]");
      pending = { text, input: input?.disabled ? null : input };
      bar.innerHTML = model.buttons(model.selectionActions("inbox"), "selection");
      const docked = shouldDock();
      bar.classList.toggle("is-docked", docked);
      bar.hidden = false;
      const rect = range.getBoundingClientRect();
      const box = bar.getBoundingClientRect();
      const gap = 8;
      if (docked) {
        const dockEl = input?.closest(".conv-dock") || card;
        const dockRect = dockEl?.getBoundingClientRect();
        const inputTop = input?.closest(".conv-dock")?.getBoundingClientRect().top || innerHeight;
        bar.style.left = Math.round(dockRect ? Math.max(gap, dockRect.left + gap) : gap) + "px";
        bar.style.width = Math.round(dockRect ? Math.max(120, dockRect.width - 2 * gap) : innerWidth - 2 * gap) + "px";
        bar.style.top = "";
        bar.style.setProperty("--prompt-inbox-bottom", Math.max(gap, innerHeight - inputTop + gap) + "px");
      } else {
        bar.style.width = "";
        bar.style.removeProperty("--prompt-inbox-bottom");
        bar.style.left = Math.max(gap, Math.min(rect.left, innerWidth - box.width - gap)) + "px";
        bar.style.top = (rect.top >= box.height + gap ? rect.top - box.height - gap : rect.bottom + gap) + "px";
      }
    }, 90);
  });

  document.addEventListener("scroll", (event) => { if (!bar.contains(event.target)) hide(); }, true);
  addEventListener("hashchange", hide);
  bar.addEventListener("mousedown", (event) => event.preventDefault());
  bar.addEventListener("click", (event) => {
    const id = event.target.closest("[data-prompt-button]")?.dataset.promptButton;
    if (!pending || !id) return;
    const { text, input } = pending;
    hide();
    getSelection().removeAllRanges();
    void shared.promptAction(id, text, "super", input).catch((err) => shared.toast(err.message, "attn"));
  });
});
