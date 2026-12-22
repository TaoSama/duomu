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
    const group = (title, values) => `<h3>${title}</h3><div class="inline-emoji-grid">${[...values].map(({ label, url }) =>
      `<button type="button" data-emoji-label="${esc(label)}" aria-label="${esc(label)}" data-tip="${esc(label)}">${icon(label, url, null, { decorative: true })}</button>`).join("")}</div>`;
    return group(tx("lark.recentEmoji", "常用表情"), recent) + group(tx("lark.allEmoji", "全部表情"), items.values());
  }

  function place(picker, trigger, input, viewport) {
    const rect = trigger.getBoundingClientRect();
    const x = viewport?.offsetLeft || 0, y = viewport?.offsetTop || 0;
    const width = viewport?.width || window.innerWidth, height = viewport?.height || window.innerHeight;
    const aboveInput = input.getBoundingClientRect().top;
    const above = aboveInput - y - 16, below = y + height - rect.bottom - 16;
    const openAbove = above >= Math.min(260, below);
    picker.style.maxHeight = `${Math.max(0, openAbove ? above : below)}px`;
    picker.style.maxWidth = `${width - 16}px`;
    picker.style.left = `${Math.max(x + 8, Math.min(rect.left, x + width - picker.offsetWidth - 8))}px`;
    picker.style.top = `${openAbove ? aboveInput - picker.offsetHeight - 8 : rect.bottom + 8}px`;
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
    const input = picker?.closest(".conv-dock")?.querySelector("textarea");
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
