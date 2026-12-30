// Inline emoji shared by the Feishu chat and document reply composers.
(() => {
  const esc = (value) => window.duomuMarkdown.esc(value);
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const proxyURL = (url) => typeof url === "string" && url.startsWith("/api/inbox/avatar?");
  const coarsePointer = () => typeof window.matchMedia === "function" && window.matchMedia("(pointer: coarse)").matches;
  const touchPointer = (event) => event?.pointerType === "touch" || (event?.pointerType !== "mouse" && coarsePointer());
  const saveDataEnabled = () => typeof navigator !== "undefined" && Boolean(navigator.connection?.saveData);
  const hasFailed = (picker) => Boolean(picker?.querySelector?.("img.im-emoji.failed"));
  const EAGER_ALL_COUNT = 36, HYDRATE_MARGIN = 120, WARM_DELAY_MS = 100, PRELOAD_CONCURRENCY = 4;
  const INBOX_PRELOAD_DELAY_MS = 1500, INBOX_PRELOAD_TIMEOUT_MS = 5000, WARM_POOL_MAX = 48;
  const DBLCLICK_GUARD_MS = 380, DBLCLICK_GUARD_PX = 12;

  const labels = new WeakMap(), warmedURLs = new Set(), warmPool = new Map();
  const inboxPreloadTried = new Set(), preloadInflight = new Map();
  let cachedPicker = null, activePicker = null, lastPick = null;
  let warmTimer = 0, warmFrame = 0, warmEpoch = 0;
  let preloadEpoch = 0, preloadTimer = 0, preloadFrame = 0, preloadAbort = null, preloadPending = false;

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

  function icon(label, url, lark, { decorative = false, eager = false } = {}) {
    if (lark && !proxyURL(url)) url = byLabel(lark).get(label)?.url;
    const token = esc(`[${label}]`);
    const fallback = `<span class="im-emoji-alt">${token}</span>`;
    return proxyURL(url)
      ? `<img class="im-emoji" src="${esc(url)}" alt="${decorative ? "" : token}"${decorative ? "" : ` title="${esc(label)}"`}${eager ? "" : ' loading="lazy"'} decoding="async">${fallback}`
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

  function firstScreenItems(lark) {
    const items = byLabel(lark), keys = new Map([...items.values()].map((item) => [item.key, item]));
    const recent = [...new Set([...(lark.recent_emoji || []), ...keys.keys()])]
      .filter((key) => keys.has(key)).slice(0, 6).map((key) => keys.get(key));
    const all = [...items.values()];
    return { recent, all };
  }

  function cancelWarm() {
    warmEpoch++;
    if (warmTimer && typeof clearTimeout === "function") clearTimeout(warmTimer);
    if (warmFrame && typeof cancelAnimationFrame === "function") cancelAnimationFrame(warmFrame);
    warmTimer = 0;
    warmFrame = 0;
  }

  function stopPreload() {
    preloadEpoch++;
    if (preloadTimer && typeof clearTimeout === "function") clearTimeout(preloadTimer);
    if (preloadFrame && typeof cancelAnimationFrame === "function") cancelAnimationFrame(preloadFrame);
    preloadTimer = preloadFrame = 0;
    if (preloadAbort) { preloadAbort.abort(); preloadAbort = null; }
    preloadPending = false;
    for (const [img, url] of preloadInflight) {
      img.onload = img.onerror = null;
      img.src = "";
      warmedURLs.delete(url);
    }
    preloadInflight.clear();
  }

  function keepWarmImage(url, img) {
    if (warmPool.size >= WARM_POOL_MAX && !warmPool.has(url)) warmPool.delete(warmPool.keys().next().value);
    warmPool.set(url, img);
  }

  function warmURLs(urls, { concurrency = PRELOAD_CONCURRENCY, abortable = false, isActive = null, epoch = 0 } = {}) {
    if (typeof Image !== "function" || saveDataEnabled()) return;
    const queue = [], seen = new Set();
    for (const url of urls || []) {
      if (!proxyURL(url) || warmedURLs.has(url) || seen.has(url)) continue;
      seen.add(url);
      queue.push(url);
      if (queue.length >= EAGER_ALL_COUNT + 6) break;
    }
    if (!queue.length) return;
    const scheduleDecode = (img) => {
      if (typeof img.decode !== "function") return;
      const run = () => img.decode().catch(() => {});
      if (typeof requestIdleCallback === "function") requestIdleCallback(run, { timeout: 1000 });
      else run();
    };
    let cursor = 0, inflight = 0;
    const stillAllowed = () => {
      if (!abortable) return epoch === warmEpoch && !activePicker;
      if (epoch !== preloadEpoch) return false;
      if (isActive && !isActive()) { stopPreload(); return false; }
      return true;
    };
    const pump = () => {
      while (inflight < concurrency && cursor < queue.length) {
        if (!stillAllowed()) return;
        const url = queue[cursor++];
        if (warmedURLs.has(url)) continue;
        warmedURLs.add(url);
        inflight++;
        const img = new Image();
        img.decoding = "async";
        if ("fetchPriority" in img) img.fetchPriority = "low";
        if (abortable) preloadInflight.set(img, url);
        img.onload = () => { if (abortable) preloadInflight.delete(img); inflight--; keepWarmImage(url, img); scheduleDecode(img); pump(); };
        img.onerror = () => { if (abortable) preloadInflight.delete(img); inflight--; warmedURLs.delete(url); warmPool.delete(url); pump(); };
        img.src = url;
      }
    };
    pump();
  }

  function scheduleWarm(lark) {
    if (typeof Image !== "function" || saveDataEnabled() || !lark?.emoji?.length) return;
    const { recent, all } = firstScreenItems(lark), urls = [], seen = new Set();
    for (const item of [...recent, ...all.slice(0, EAGER_ALL_COUNT)]) {
      if (!proxyURL(item?.url) || warmedURLs.has(item.url) || seen.has(item.url)) continue;
      seen.add(item.url);
      urls.push(item.url);
    }
    if (!urls.length) return;
    cancelWarm();
    const epoch = warmEpoch;
    const run = () => { warmTimer = warmFrame = 0; if (epoch === warmEpoch && !activePicker) warmURLs(urls, { concurrency: PRELOAD_CONCURRENCY, abortable: false, epoch }); };
    const later = () => { warmFrame = 0; if (typeof setTimeout === "function") warmTimer = setTimeout(run, WARM_DELAY_MS); else run(); };
    if (typeof requestAnimationFrame === "function") warmFrame = requestAnimationFrame(() => { warmFrame = requestAnimationFrame(later); });
    else later();
  }

  function preloadInbox(account = "", isActive = null) {
    if (saveDataEnabled() || typeof fetch !== "function" || typeof Image !== "function" || (isActive && !isActive())) return;
    const key = String(account || "");
    if (inboxPreloadTried.has(key) || preloadPending || preloadTimer || preloadFrame) return;
    const epoch = preloadEpoch;
    const runFetch = () => {
      preloadTimer = 0;
      if (epoch !== preloadEpoch || (isActive && !isActive()) || inboxPreloadTried.has(key)) return;
      inboxPreloadTried.add(key);
      preloadPending = true;
      const ctrl = typeof AbortController === "function" ? new AbortController() : null;
      preloadAbort = ctrl;
      const timeoutId = ctrl && typeof setTimeout === "function" ? setTimeout(() => ctrl.abort(), INBOX_PRELOAD_TIMEOUT_MS) : 0;
      const finish = () => { if (timeoutId && typeof clearTimeout === "function") clearTimeout(timeoutId); if (preloadAbort === ctrl) preloadAbort = null; preloadPending = false; };
      fetch("/api/inbox/emoji-preload", { credentials: "same-origin", priority: "low", ...(ctrl ? { signal: ctrl.signal } : {}) })
        .then((res) => (res.ok ? res.json() : null))
        .then((data) => {
          finish();
          if (epoch !== preloadEpoch || (isActive && !isActive())) return;
          const urls = Array.isArray(data?.urls) ? data.urls.filter(proxyURL) : [];
          if (urls.length) warmURLs(urls, { concurrency: PRELOAD_CONCURRENCY, abortable: true, isActive, epoch });
        })
        .catch(finish);
    };
    const arm = () => { preloadFrame = 0; if (epoch !== preloadEpoch || (isActive && !isActive())) return; if (typeof setTimeout === "function") preloadTimer = setTimeout(runFetch, INBOX_PRELOAD_DELAY_MS); else runFetch(); };
    if (typeof requestAnimationFrame === "function") preloadFrame = requestAnimationFrame(() => { preloadFrame = requestAnimationFrame(arm); });
    else arm();
  }

  const button = (lark, disabled = false) => {
    if (!disabled && lark?.emoji?.length) scheduleWarm(lark);
    const label = esc(tx("lark.insertEmoji", "插入表情"));
    return `<button type="button" class="icon-btn" data-inline-emoji aria-label="${label}" data-tip="${label}" aria-haspopup="dialog" aria-expanded="false"${disabled || !lark?.emoji?.length ? " disabled" : ""}>${window.duomuIcons.svg("smile")}</button>`;
  };

  function catalogSignature(lark) {
    const emoji = lark?.emoji || [];
    const recent = lark?.recent_emoji || [];
    let sig = `${tx("lark.recentEmoji", "常用表情")}\0${tx("lark.allEmoji", "全部表情")}\0${recent.join(",")}`;
    for (const item of emoji) sig += `\0${item?.key || ""}\x1f${item?.label || ""}\x1f${item?.url || ""}`;
    return sig;
  }

  const eagerButton = ({ label, url }) =>
    `<button type="button" data-emoji-label="${esc(label)}" aria-label="${esc(label)}" data-tip="${esc(label)}">${icon(label, url, null, { decorative: true, eager: true })}</button>`;

  const deferredButton = (item) => {
    if (!proxyURL(item.url)) return eagerButton(item);
    const label = esc(item.label);
    return `<button type="button" data-emoji-label="${label}" data-emoji-src="${esc(item.url)}" aria-label="${label}" data-tip="${label}"></button>`;
  };

  function panel(lark, deferTail) {
    const { recent, all } = firstScreenItems(lark);
    const head = all.slice(0, EAGER_ALL_COUNT);
    const tail = all.slice(EAGER_ALL_COUNT);
    const allButtons = head.map(eagerButton).join("") + (deferTail ? "" : tail.map(deferredButton).join(""));
    const recentHTML = recent.length
      ? `<h3>${tx("lark.recentEmoji", "常用表情")}</h3><div class="inline-emoji-grid inline-emoji-recent">${recent.map(eagerButton).join("")}</div>`
      : "";
    return {
      html: `${recentHTML}<h3>${tx("lark.allEmoji", "全部表情")}</h3><div class="inline-emoji-all-wrap"${tail.length ? ' data-more-bottom="true"' : ""}><div class="inline-emoji-all"><div class="inline-emoji-grid">${allButtons}</div></div></div>`,
      tail: deferTail ? tail : [],
    };
  }

  function hydrateButton(btn) {
    const src = btn?.dataset?.emojiSrc;
    if (!src) return;
    delete btn.dataset.emojiSrc;
    btn.innerHTML = icon(btn.dataset.emojiLabel || "", src, null, { decorative: true, eager: true });
    warmedURLs.add(src);
  }

  function hydrateVisible(picker) {
    const scroller = picker?.querySelector?.(".inline-emoji-all");
    if (!scroller || typeof scroller.getBoundingClientRect !== "function") return;
    const pending = scroller.querySelectorAll?.("button[data-emoji-src]");
    if (!pending?.length) return;
    const sr = scroller.getBoundingClientRect();
    const top = sr.top - HYDRATE_MARGIN;
    const bottom = sr.bottom + HYDRATE_MARGIN;
    for (const btn of pending) {
      const r = btn.getBoundingClientRect();
      if (r.bottom >= top && r.top <= bottom) hydrateButton(btn);
    }
  }

  function appendTail(picker) {
    const tail = picker?._tail;
    if (!tail?.length) return;
    picker._tail = null;
    const scroller = picker.querySelector?.(".inline-emoji-all");
    const grid = scroller?.querySelector?.(".inline-emoji-grid");
    if (!grid || typeof grid.insertAdjacentHTML !== "function") return;
    const startIdx = grid.children.length;
    grid.insertAdjacentHTML("beforeend", tail.map(deferredButton).join(""));
    if (picker._observer) {
      for (let i = startIdx; i < grid.children.length; i++) {
        const btn = grid.children[i];
        if (btn.hasAttribute?.("data-emoji-src")) picker._observer.observe(btn);
      }
    }
    syncFade(picker);
  }

  function syncFade(picker) {
    const scroller = picker?.querySelector?.(".inline-emoji-all");
    const wrap = scroller?.parentElement;
    if (!scroller || !wrap) return;
    const more = !!picker._tail?.length || (scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop > 2);
    wrap.dataset.moreBottom = more ? "true" : "false";
  }

  function place(picker, trigger, input, viewport, preRead) {
    const rect = preRead?.rect || trigger.getBoundingClientRect();
    const aboveInput = preRead ? preRead.aboveInput : input.getBoundingClientRect().top;
    const cssVH = Number.parseFloat(document.documentElement?.style?.getPropertyValue?.("--vh"));
    const cssVTop = Number.parseFloat(document.documentElement?.style?.getPropertyValue?.("--vtop"));
    const x = viewport?.offsetLeft || 0;
    const y = viewport?.offsetTop || (Number.isFinite(cssVTop) && cssVTop >= 0 ? cssVTop : 0);
    const width = viewport?.width || window.innerWidth;
    let height = viewport?.height || window.innerHeight;
    if (Number.isFinite(cssVH) && cssVH > 0) height = Math.min(height, cssVH);
    const pad = 8;
    const maxH = Math.max(0, height - pad * 2);
    const above = Math.max(0, Math.min(aboveInput, y + height) - y - pad * 2);
    const below = Math.max(0, y + height - Math.max(rect.bottom, y) - pad * 2);
    const openAbove = above >= Math.min(260, below);
    const side = openAbove ? above : below;
    const avail = Math.min(maxH, side < 160 ? Math.max(side, Math.min(maxH, 240)) : side);
    const nextMaxH = `${avail}px`;
    const nextMaxW = `${Math.max(0, width - pad * 2)}px`;
    if (picker.style.maxHeight !== nextMaxH) picker.style.maxHeight = nextMaxH;
    if (picker.style.maxWidth !== nextMaxW) picker.style.maxWidth = nextMaxW;
    // Batch all layout reads in a single pass before writing position & fade state.
    const pw = picker.offsetWidth || 0;
    const ph = picker.offsetHeight || 0;
    const scroller = picker.querySelector?.(".inline-emoji-all");
    const wrap = scroller?.parentElement;
    const more = !!picker._tail?.length || (scroller ? scroller.scrollHeight - scroller.clientHeight - scroller.scrollTop > 2 : false);
    picker.style.left = `${Math.max(x + pad, Math.min(rect.left, x + width - pw - pad))}px`;
    const desiredTop = openAbove ? aboveInput - ph - pad : rect.bottom + pad;
    const top = Math.max(y + pad, Math.min(desiredTop, y + height - ph - pad));
    picker.style.top = `${top}px`;
    if (wrap) wrap.dataset.moreBottom = more ? "true" : "false";
  }

  function discardPicker(picker) {
    if (!picker) return;
    picker._observer?.disconnect?.();
    picker.remove();
  }

  function createPicker(lark, sig) {
    const picker = document.createElement("div");
    picker.className = "inline-emoji-picker";
    picker.setAttribute("popover", "auto");
    picker.setAttribute("role", "dialog");
    picker.setAttribute("aria-label", tx("lark.insertEmoji", "插入表情"));
    const deferTail = typeof requestAnimationFrame === "function";
    const built = panel(lark, deferTail);
    picker.innerHTML = built.html;
    picker._sig = sig;
    picker._tail = built.tail;
    picker._state = null;

    const scroller = picker.querySelector?.(".inline-emoji-all");
    if (scroller) {
      scroller.addEventListener?.("scroll", () => {
        if (picker._tail?.length) appendTail(picker);
        syncFade(picker);
        hydrateVisible(picker);
      }, { passive: true });
      if (typeof IntersectionObserver === "function") {
        const observer = new IntersectionObserver((entries) => {
          for (const entry of entries) {
            if (!entry.isIntersecting) continue;
            hydrateButton(entry.target);
            observer.unobserve(entry.target);
          }
        }, { root: scroller, rootMargin: "0px" });
        for (const btn of scroller.querySelectorAll?.("button[data-emoji-src]") || []) observer.observe(btn);
        picker._observer = observer;
      }
    }

    picker.addEventListener("beforetoggle", (event) => {
      const state = picker._state;
      if (event.newState === "closed" && state && state.trigger.popoverTargetElement === picker) {
        state.trigger.setAttribute("aria-expanded", "false");
      }
    });
    picker.addEventListener("toggle", (event) => {
      if (event.newState !== "closed") return;
      const state = picker._state;
      const stillCurrent = activePicker === picker || !activePicker;
      const reusable = Boolean(picker._sig && stillCurrent && !hasFailed(picker));
      const keepMounted = Boolean(reusable && state?.trigger?.isConnected);
      if (state && state.trigger.popoverTargetElement === picker) state.trigger.popoverTargetElement = null;
      picker._state = null;
      if (activePicker === picker) activePicker = null;
      if (reusable) {
        if (cachedPicker && cachedPicker !== picker) discardPicker(cachedPicker);
        cachedPicker = picker;
        // Keep the closed popover attached to its trigger so reopening skips DOM re-attachment and full style recalc.
        if (!keepMounted) picker.remove();
      } else {
        if (cachedPicker === picker) cachedPicker = null;
        discardPicker(picker);
      }
    });
    picker.addEventListener("pointerdown", (event) => {
      if (touchPointer(event) && event.target.closest("[data-emoji-label]")) event.preventDefault();
    });
    picker.addEventListener("click", (event) => {
      const item = event.target.closest("[data-emoji-label]");
      const state = picker._state;
      if (!item || !state) return;
      const { input, hadInputFocus } = state;
      const start = input.selectionStart ?? input.value.length;
      const end = input.selectionEnd ?? start;
      if (!coarsePointer() && event.detail > 0 && Number.isFinite(event.clientX) && Number.isFinite(event.clientY)) {
        lastPick = { at: Date.now(), x: event.clientX, y: event.clientY };
      }
      input.setRangeText(`[${item.dataset.emojiLabel}]`, start, end, "end");
      input.dispatchEvent(new Event("input", { bubbles: true }));
      if (picker.matches(".inline-emoji-picker:popover-open")) picker.hidePopover();
      if (hadInputFocus || !coarsePointer()) {
        if (document.activeElement !== input) input.focus({ preventScroll: true });
      }
    });
    return picker;
  }

  function open(trigger, input, lark, event) {
    const sig = catalogSignature(lark);
    const hadInputFocus = document.activeElement === input;
    const fromKeyboard = event?.detail === 0;
    const preRead = {
      rect: trigger.getBoundingClientRect(),
      aboveInput: input.getBoundingClientRect().top,
    };
    let picker;
    if (cachedPicker && cachedPicker._sig === sig && !cachedPicker._state && !hasFailed(cachedPicker)) {
      picker = cachedPicker;
      cachedPicker = null;
    } else {
      if (cachedPicker && !cachedPicker._state) {
        discardPicker(cachedPicker);
        cachedPicker = null;
      }
      picker = createPicker(lark, sig);
    }
    picker._state = { trigger, input, hadInputFocus };
    activePicker = picker;
    const alreadyInPlace = Boolean(picker.isConnected && picker.previousElementSibling === trigger);
    if (!alreadyInPlace) trigger.after(picker);
    trigger.popoverTargetElement = picker;
    picker.showPopover({ source: trigger });
    trigger.setAttribute("aria-expanded", "true");
    const scroller = picker.querySelector?.(".inline-emoji-all");
    if (scroller && scroller.scrollTop) scroller.scrollTop = 0;
    place(picker, trigger, input, window.visualViewport, preRead);
    if (picker._tail?.length && typeof requestAnimationFrame === "function") {
      requestAnimationFrame(() => appendTail(picker));
    }
    if (fromKeyboard || !coarsePointer()) {
      picker.querySelector("button")?.focus({ preventScroll: true });
    }
  }

  function click(trigger, lark, input, event) {
    if (!trigger.hasAttribute("data-inline-emoji") || !lark?.emoji?.length || !input || input.disabled) return false;
    // Keep native light-dismiss aware of the trigger while toggling here.
    event.preventDefault();
    const picker = trigger.popoverTargetElement;
    if (picker?.matches(".inline-emoji-picker:popover-open")) picker.hidePopover();
    else open(trigger, input, lark, event);
    return true;
  }

  function swallowDoubleClickBleed(event) {
    if (!lastPick) return;
    if (Date.now() - lastPick.at > DBLCLICK_GUARD_MS) {
      lastPick = null;
      return;
    }
    if (event.target?.closest?.("[data-inline-emoji], textarea, input")) {
      lastPick = null;
      return;
    }
    if (!Number.isFinite(event.clientX) || !Number.isFinite(event.clientY)) return;
    if (Math.hypot(event.clientX - lastPick.x, event.clientY - lastPick.y) <= DBLCLICK_GUARD_PX) {
      event.preventDefault();
      event.stopPropagation();
      if (event.type === "dblclick") lastPick = null;
    }
  }

  function reposition() {
    const picker = document.querySelector(".inline-emoji-picker:popover-open");
    const state = picker?._state;
    const trigger = state?.trigger || picker?.previousElementSibling;
    const input = state?.input || picker?.closest(".conv-cbox, .conv-dock")?.querySelector("textarea");
    if (input && trigger) place(picker, trigger, input, window.visualViewport);
  }
  window.addEventListener("resize", reposition);
  window.visualViewport?.addEventListener("resize", reposition);
  window.visualViewport?.addEventListener("scroll", reposition);

  document.addEventListener("pointerdown", (event) => {
    swallowDoubleClickBleed(event);
    if (event.defaultPrevented) return;
    if (touchPointer(event) && event.target.closest?.("[data-inline-emoji]")) event.preventDefault();
  }, true);
  document.addEventListener("mousedown", swallowDoubleClickBleed, true);
  document.addEventListener("click", swallowDoubleClickBleed, true);
  document.addEventListener("dblclick", swallowDoubleClickBleed, true);
  document.addEventListener("error", (event) => {
    if (!event.target.matches?.("img.im-emoji")) return;
    event.target.classList.add("failed");
    const src = event.target.getAttribute?.("src");
    if (src) {
      warmedURLs.delete(src);
      warmPool.delete(src);
    }
  }, true);
  window.duomuInboxEmoji = { text, icon, button, click, preloadInbox, stopPreload };
})();
