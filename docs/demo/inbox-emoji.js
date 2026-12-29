// Inline emoji shared by the Feishu chat and document reply composers.
(() => {
  const esc = (value) => window.duomuMarkdown.esc(value);
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const proxyURL = (url) => typeof url === "string" && url.startsWith("/api/inbox/avatar?");
  const labels = new WeakMap();

  function byLabel(lark) {
    if (!labels.has(lark)) {
      const map = new Map();
      for (const item of lark.emoji || []) {
        if (item.label && !map.has(item.label)) map.set(item.label, item);
      }
      labels.set(lark, map);
    }
    return labels.get(lark);
  }

  function icon(label, url, lark, { decorative = false } = {}) {
    if (lark && !proxyURL(url)) url = byLabel(lark).get(label)?.url;
    const token = esc(`[${label}]`);
    const fallback = `<span class="im-emoji-alt">${token}</span>`;
    return proxyURL(url)
      ? `<img class="im-emoji" src="${esc(url)}" alt="${decorative ? "" : token}"${decorative ? "" : ` title="${esc(label)}"`} loading="lazy" decoding="async">${fallback}`
      : fallback;
  }

  function text(value, lark, renderText = esc) {
    const source = String(value ?? "");
    if (!lark || !source.includes("[")) return renderText(value);
    const catalog = byLabel(lark);
    // Skip fenced and inline code when displaying plain text and previews.
    const tokens = /^ {0,3}(`{3,}|~{3,})[^\n]*(?:\n[\s\S]*?)?(?:\n {0,3}\1[ 	]*(?=\n|$)|(?![\s\S]))|(`+)[^\n]*?\2|\[([^\[\]\r\n]+)\]/gm;
    let at = 0, html = "";
    for (const match of source.matchAll(tokens)) {
      const emoji = catalog.get(match[3]);
      if (!proxyURL(emoji?.url)) continue;
      html += renderText(source.slice(at, match.index)) + icon(emoji.label, emoji.url);
      at = match.index + match[0].length;
    }
    return html + renderText(source.slice(at));
  }

  const button = (lark, disabled = false) => {
    const label = esc(tx("lark.insertEmoji", "插入表情"));
    return `<button type="button" class="icon-btn" data-inline-emoji aria-label="${label}" data-tip="${label}" aria-haspopup="dialog" aria-expanded="false"${disabled || !lark?.emoji?.length ? " disabled" : ""}>${window.duomuIcons.svg("smile")}</button>`;
  };

  function panel(lark) {
    const items = byLabel(lark), keys = new Map([...items.values()].map((item) => [item.key, item]));
    const recent = [...new Set([...(lark.recent_emoji || []), ...keys.keys()])]
      .filter((key) => keys.has(key)).slice(0, 6).map((key) => keys.get(key));
    const buttons = (values) => [...values].map(({ label, url }) =>
      `<button type="button" data-emoji-label="${esc(label)}" aria-label="${esc(label)}" data-tip="${esc(label)}">${icon(label, url, null, { decorative: true })}</button>`).join("");
    const recentHTML = recent.length
      ? `<h3>${tx("lark.recentEmoji", "常用表情")}</h3><div class="inline-emoji-grid inline-emoji-recent">${buttons(recent)}</div>`
      : "";
    return `${recentHTML}<h3>${tx("lark.allEmoji", "全部表情")}</h3><div class="inline-emoji-all-wrap"><div class="inline-emoji-all"><div class="inline-emoji-grid">${buttons(items.values())}</div></div></div>`;
  }

  function syncFade(picker) {
    const scroller = picker?.querySelector?.(".inline-emoji-all");
    const wrap = scroller?.parentElement;
    if (!scroller || !wrap) return;
    const more = scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop > 2;
    wrap.dataset.moreBottom = more ? "true" : "false";
  }

  function place(picker, trigger, input, viewport) {
    const rect = trigger.getBoundingClientRect();
    const cssVH = Number.parseFloat(document.documentElement?.style?.getPropertyValue?.("--vh"));
    const cssVTop = Number.parseFloat(document.documentElement?.style?.getPropertyValue?.("--vtop"));
    const x = viewport?.offsetLeft || 0;
    const y = viewport?.offsetTop || (Number.isFinite(cssVTop) && cssVTop >= 0 ? cssVTop : 0);
    const width = viewport?.width || window.innerWidth;
    let height = viewport?.height || window.innerHeight;
    if (Number.isFinite(cssVH) && cssVH > 0) height = Math.min(height, cssVH);
    const pad = 8;
    const maxH = Math.max(0, height - pad * 2);
    const aboveInput = input.getBoundingClientRect().top;
    const above = Math.max(0, Math.min(aboveInput, y + height) - y - pad * 2);
    const below = Math.max(0, y + height - Math.max(rect.bottom, y) - pad * 2);
    const openAbove = above >= Math.min(260, below);
    const side = openAbove ? above : below;
    const avail = Math.min(maxH, side < 160 ? Math.max(side, Math.min(maxH, 240)) : side);
    picker.style.maxHeight = `${avail}px`;
    picker.style.maxWidth = `${Math.max(0, width - pad * 2)}px`;
    picker.style.left = `${Math.max(x + pad, Math.min(rect.left, x + width - (picker.offsetWidth || 0) - pad))}px`;
    const desiredTop = openAbove ? aboveInput - (picker.offsetHeight || 0) - pad : rect.bottom + pad;
    const top = Math.max(y + pad, Math.min(desiredTop, y + height - (picker.offsetHeight || 0) - pad));
    picker.style.top = `${top}px`;
    syncFade(picker);
  }

  function open(trigger, input, lark) {
    const picker = document.createElement("div");
    picker.className = "inline-emoji-picker";
    picker.setAttribute("popover", "auto");
    picker.setAttribute("role", "dialog");
    picker.setAttribute("aria-label", tx("lark.insertEmoji", "插入表情"));
    picker.innerHTML = panel(lark);
    trigger.after(picker);
    trigger.popoverTargetElement = picker;
    picker.showPopover({ source: trigger });
    trigger.setAttribute("aria-expanded", "true");
    place(picker, trigger, input, window.visualViewport);
    picker.querySelector?.(".inline-emoji-all")?.addEventListener?.("scroll", () => syncFade(picker), { passive: true });
    picker.addEventListener("beforetoggle", (event) => {
      if (event.newState === "closed" && trigger.popoverTargetElement === picker) {
        trigger.setAttribute("aria-expanded", "false");
      }
    });
    picker.addEventListener("toggle", (event) => {
      if (event.newState !== "closed") return;
      if (trigger.popoverTargetElement === picker) trigger.popoverTargetElement = null;
      picker.remove();
    });
    picker.addEventListener("pointerdown", (event) => {
      if (event.target.closest("[data-emoji-label]")) event.preventDefault();
    });
    picker.addEventListener("click", (event) => {
      const item = event.target.closest("[data-emoji-label]");
      if (!item) return;
      input.setRangeText(`[${item.dataset.emojiLabel}]`, input.selectionStart, input.selectionEnd, "end");
      input.focus({ preventScroll: true });
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    picker.querySelector("button")?.focus({ preventScroll: true });
  }

  function click(trigger, lark, input, event) {
    if (!trigger.hasAttribute("data-inline-emoji") || !lark?.emoji?.length || !input || input.disabled) return false;
    // Keep native light-dismiss aware of the trigger while toggling here.
    event.preventDefault();
    const picker = trigger.popoverTargetElement;
    if (picker?.matches(".inline-emoji-picker:popover-open")) picker.hidePopover();
    else open(trigger, input, lark);
    return true;
  }

  function reposition() {
    const picker = document.querySelector(".inline-emoji-picker:popover-open");
    const input = picker?.closest(".conv-cbox, .conv-dock")?.querySelector("textarea");
    if (input) place(picker, picker.previousElementSibling, input, window.visualViewport);
  }
  window.addEventListener("resize", reposition);
  window.visualViewport?.addEventListener("resize", reposition);
  window.visualViewport?.addEventListener("scroll", reposition);

  document.addEventListener("error", (event) => {
    if (event.target.matches?.("img.im-emoji")) event.target.classList.add("failed");
  }, true);
  window.duomuInboxEmoji = { text, icon, button, click };
})();
