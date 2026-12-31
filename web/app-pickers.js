duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get pickPop() { return pickPop; },
    get pickOpen() { return pickOpen; }, set pickOpen(value) { pickOpen = value; },
    get syncPick() { return syncPick; },
    get enhance() { return enhance; },
    get openPick() { return openPick; },
    get rebindPick() { return rebindPick; },
    get closePick() { return closePick; },
    get syncToastPos() { return syncToastPos; },
    get toast() { return toast; },
  };

  // ───────────────────────────── pickers
  // Every <select> keeps its value (forms read it as before) but shows a quiet
  // button and a menu that matches the app; on a phone the menu is a sheet.
  // Options may carry data-glyph (agent icon), data-dot (status) and data-sub.
  // A <select> may carry data-icon (Lucide icon name) for its button only.
  const pickPop = document.createElement("div");
  pickPop.id = "pick-pop";
  pickPop.className = "pick-pop"; pickPop.hidden = true; pickPop.setAttribute("role", "listbox");
  const pickBack = document.createElement("div");
  pickBack.className = "pick-back"; pickBack.hidden = true;
  document.body.append(pickBack, pickPop);
  let pickOpen = null;
  let pickOpenedAt = 0;
  let pickLangRedraw = false;
  const optIcon = (o) => o.dataset.glyph ? `<span class="pi">${shared.GLYPHS[o.dataset.glyph] || ""}</span>`
    : o.dataset.dot ? `<span class="pi"><span class="dot ${(0, shared.esc)(o.dataset.dot)}"></span></span>` : "";
  const selIcon = (sel) => {
    const svg = sel.dataset.icon ? (0, shared.ico)(sel.dataset.icon) : "";
    return svg ? `<span class="pi">${svg}</span>` : "";
  };
  function syncPick(sel) {
    const b = sel._pick;
    if (!b) return;
    const value = b.querySelector(".pv");
    if (!value) return;
    const o = sel.selectedOptions[0];
    const label = o ? (o.dataset.short || o.textContent) : "";
    let shown = sel._pickDisplayHTML;
    if (shown === undefined || shown === null) {
      const meta = o?.dataset?.meta ? `<span class="pm">${(0, shared.esc)(o.dataset.meta)}</span>` : "";
      shown = o ? (optIcon(o) || selIcon(sel)) + `<span class="pt">${(0, shared.esc)(label)}</span>${meta}` : "";
    }
    if (value._html !== shown) value.innerHTML = value._html = shown;
    b.classList.toggle("queued", !!sel._pickQueued);
    b.disabled = sel.disabled;
    b.hidden = sel.hidden;
    if (sel.title) b.title = sel.title;
    const prefix = sel.getAttribute?.("aria-label") || sel.dataset.title || (sel.dataset.icon ? sel.title : "");
    if (prefix) {
      const sep = globalThis.DuomuI18n?.isEn?.() ? ": " : "：";
      b.setAttribute("aria-label", label ? `${prefix}${sep}${label}` : prefix);
    } else {
      b.removeAttribute("aria-label");
    }
  }
  let typeBuf = "", typeTimer = null, typeTarget = null;
  function matchTypeahead(target, key, items, startIndex, labelOf) {
    const ch = key.toLowerCase();
    const repeat = typeTarget === target && typeBuf.length === 1 && typeBuf === ch;
    typeBuf = typeTarget === target && !repeat ? typeBuf + ch : ch;
    typeTarget = target;
    clearTimeout(typeTimer);
    typeTimer = setTimeout(() => { typeBuf = ""; typeTarget = null; }, 600);
    typeTimer?.unref?.();
    const n = items.length;
    if (!n) return -1;
    const search = (prefix, offset) => {
      for (let k = 0; k < n; k++) {
        const idx = (offset + k) % n;
        if (labelOf(items[idx]).startsWith(prefix)) return idx;
      }
      return -1;
    };
    const from = startIndex >= 0 ? (repeat ? (startIndex + 1) % n : startIndex) : 0;
    let found = search(typeBuf, from);
    if (found < 0 && typeBuf.length > 1) {
      typeBuf = ch;
      found = search(ch, startIndex >= 0 ? (startIndex + 1) % n : 0);
    }
    return found;
  }
  const isOptionDisabled = (o) => !o || !!o.disabled || Boolean(o.parentElement?.tagName === "OPTGROUP" && o.parentElement.disabled) || Boolean(o.closest?.("optgroup[disabled]"));
  function commitPickIndex(sel, index) {
    if (sel.disabled || index < 0 || index >= sel.options.length || isOptionDisabled(sel.options[index])) return false;
    if (sel.selectedIndex === index && !sel._allowReselect) return false;
    sel.selectedIndex = index;
    syncPick(sel);
    sel.dispatchEvent(new Event("input", { bubbles: true }));
    sel.dispatchEvent(new Event("change", { bubbles: true }));
    return true;
  }
  function enhance(sel) {
    if (sel._pick || "native" in sel.dataset) return;
    const b = document.createElement("button");
    b.type = "button";
    b.className = "pick" + (sel.dataset.pick ? " " + sel.dataset.pick : "");
    if (sel.title) b.title = sel.title;
    b.setAttribute("aria-haspopup", "listbox");
    b.setAttribute("aria-expanded", "false");
    b.innerHTML = `<span class="pv"></span><svg class="pc" viewBox="0 0 24 24"><path d="M7 10l5 5 5-5"/></svg>`;
    sel._pick = b;
    sel.classList.add("picked");
    sel.tabIndex = -1;
    sel.setAttribute("aria-hidden", "true");
    sel.after(b);
    sel.addEventListener("focus", () => b.focus({ preventScroll: true }));
    b.addEventListener("click", (e) => { e.preventDefault(); e.stopPropagation(); pickOpen === sel ? closePick() : openPick(sel); });
    b.addEventListener("keydown", (e) => {
      if (pickOpen === sel || sel.disabled) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); openPick(sel); return; }
      const enabled = [...sel.options].filter((o) => !isOptionDisabled(o));
      if (!enabled.length) return;
      if (e.key === "Home") { e.preventDefault(); commitPickIndex(sel, enabled[0].index); }
      else if (e.key === "End") { e.preventDefault(); commitPickIndex(sel, enabled[enabled.length - 1].index); }
      else if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey && e.key !== " ") {
        e.preventDefault();
        const cur = enabled.findIndex((o) => o.index === sel.selectedIndex);
        const found = matchTypeahead(b, e.key, enabled, cur, (o) => (o.textContent || "").trim().toLowerCase());
        if (found >= 0) commitPickIndex(sel, enabled[found].index);
      }
    });
    syncPick(sel);
  }
  // A select marked data-drill opens one level at a time: its groups first,
  // then the picked group's options under a row that leads back. A group may
  // carry data-glyph and data-sub like an option; an option's data-sec heads
  // the run of options that share it.
  const CHEVRON_NEXT = `<svg class="ck pn" viewBox="0 0 24 24"><path d="M9 6l6 6-6 6"/></svg>`;
  function openPick(sel, group) {
    if (!sel.isConnected) return false;
    if (sel._pick?.isConnected === false) {
      sel._rebindPick?.();
      if (sel._pick?.isConnected === false) {
        if (pickOpen === sel) closePick(false);
        return false;
      }
    }
    if (pickOpen !== sel) closePick();
    (0, shared.closeAttach)();
    pickOpen = sel;
    pickOpenedAt = Date.now();
    pickLangRedraw = false;
    const drill = "drill" in sel.dataset;
    sel._group = drill ? group ?? null : null;
    // A modal <dialog> sits in the top layer, above any z-index: the menu has
    // to live inside it to show.
    const host = sel.closest("dialog[open]") || document.body;
    if (pickPop.parentNode !== host) host.append(pickBack, pickPop);
    renderPick(sel);
    const sheet = (0, shared.narrow)();
    pickPop.classList.toggle("sheet", sheet);
    pickBack.hidden = !sheet;
    pickPop.hidden = false;
    sel._pick.setAttribute("aria-expanded", "true");
    if (sheet) {
      pickPop.style.cssText = "";
    } else {
      const r = sel._pick.getBoundingClientRect();
      const rich = [...sel.options].some((o) => o.dataset.sub);
      pickPop.style.minWidth = Math.max(r.width, rich ? 180 : 108) + "px";
      const w = pickPop.offsetWidth, h = pickPop.offsetHeight;
      const left = Math.min(Math.max(8, r.left), innerWidth - w - 8);
      const below = innerHeight - r.bottom - 8;
      const top = below >= h + 6 || below > r.top ? r.bottom + 6 : r.top - h - 6;
      pickPop.style.left = left + "px";
      pickPop.style.top = Math.max(8, top) + "px";
    }
    focusPickOption();
    (0, shared.$)(".po.on", pickPop)?.scrollIntoView({ block: "nearest" });
    const target = sel._pickTarget ??= { select: sel };
    if (!sel.closest("[data-pick-local]")) (0, shared.trackOverlay)(pickPop, () => openPick(target.select, target.select._group), closePick);
  }
  function rebindPick(sel) {
    if (!sel || sel.disabled) { closePick(); return; }
    if (pickOpen !== sel) keepPickThroughLangRedraw();
    const scrollTop = pickPop.scrollTop;
    enhance(sel);
    // Keep the original overlay entry pointing at the live select.
    sel._pickTarget = pickOpen._pickTarget;
    sel._pickTarget.select = sel;
    sel._group = pickOpen._group;
    pickOpen = sel;
    sel._pick.setAttribute("aria-expanded", "true");
    renderPick(sel);
    focusPickOption();
    pickPop.scrollTop = scrollTop;
  }
  function keepPickThroughLangRedraw() {
    if (pickPop.classList.contains("sheet")) return;
    // Redraw scroll events arrive before the next frame, even on a slow page.
    pickOpenedAt = 0;
    pickLangRedraw = true;
    requestAnimationFrame(() => { pickLangRedraw = false; });
  }
  function focusPickOption() {
    ((0, shared.$)(".po.on:not([disabled])", pickPop) || (0, shared.$)(".po:not([disabled]):not([data-back])", pickPop) || (0, shared.$)(".po", pickPop))?.focus({ preventScroll: true });
  }
  function renderPick(sel) {
    const drill = "drill" in sel.dataset;
    // Options without an icon keep its place when others have one, so the names line up.
    const iconGap = [...sel.options].some((o) => o.dataset.glyph || o.dataset.dot) ? `<span class="pi"></span>` : "";
    const curVal = sel._pickCurrentValue;
    const badges = sel._pickBadges;
    const row = (o) => {
      const isCur = curVal !== undefined ? o.value === curVal : o.selected;
      const badge = badges?.get(o.value);
      const dataBadge = !badge && o.dataset.badge ? { text: o.dataset.badge, tone: o.dataset.badgeTone || "" } : null;
      const cls = `po${isCur ? " on" : ""}${o.dataset.muted ? " muted" : ""}${badge?.cls ? " " + badge.cls : ""}`;
      const badgeHTML = badge
        ? `<span class="opt-badge">${(0, shared.esc)(badge.text)}</span>`
        : dataBadge
          ? `<span class="opt-badge${dataBadge.tone ? " " + (0, shared.esc)(dataBadge.tone) : ""}">${(0, shared.esc)(dataBadge.text)}</span>`
          : "";
      return `<button type="button" class="${cls}" role="option" aria-selected="${isCur}" data-i="${o.index}" ${isOptionDisabled(o) ? "disabled" : ""}${o.title ? ` title="${(0, shared.esc)(o.title)}"` : ""}>
      ${optIcon(o) || iconGap}<span class="pl"><span>${(0, shared.esc)(o.textContent)}</span>${o.dataset.sub ? `<small>${(0, shared.esc)(o.dataset.sub)}</small>` : ""}</span>
      ${badgeHTML}<svg class="ck" viewBox="0 0 24 24"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></button>`;
    };
    const headerTitle = sel._pickHeader || sel.dataset.title;
    let html = headerTitle && sel._group === null ? `<div class="ph">${(0, shared.esc)(headerTitle)}</div>` : "";
    const groups = [...sel.children].filter((c) => c.tagName === "OPTGROUP");
    if (drill && sel._group !== null && groups[sel._group]?.disabled) sel._group = null;
    if (drill && sel._group === null) {
      html += groups.map((g, gi) => `<button type="button" class="po${g.contains(sel.selectedOptions[0]) ? " on" : ""}" data-g="${gi}" aria-haspopup="listbox" ${g.disabled ? "disabled" : ""}>
        ${optIcon(g) || iconGap}<span class="pl"><span>${(0, shared.esc)(g.label)}</span>${g.dataset.sub ? `<small>${(0, shared.esc)(g.dataset.sub)}</small>` : ""}</span>${CHEVRON_NEXT}</button>`).join("");
    } else if (drill) {
      const g = groups[sel._group];
      html += `<button type="button" class="po pk" data-back><span class="pi"><svg viewBox="0 0 24 24"><path d="M15 18l-6-6 6-6"/></svg></span><span class="pl"><span>${(0, shared.esc)(g.label)}</span></span></button>`;
      let sec;
      for (const o of g.children) {
        if (o.dataset.sec && o.dataset.sec !== sec) html += `<div class="ph">${(0, shared.esc)(o.dataset.sec)}</div>`;
        sec = o.dataset.sec;
        html += row(o);
      }
    } else {
      for (const c of sel.children) {
        html += c.tagName === "OPTGROUP" ? `<div class="ph">${(0, shared.esc)(c.label)}</div>` + [...c.children].map(row).join("") : row(c);
      }
    }
    if (sel._modelRetry) {
      const retryTitle = globalThis.DuomuI18n?.t("pick.retryModels") ?? "重试加载模型";
      const cachedNote = globalThis.DuomuI18n?.t("pick.retryCached") ?? "正显示上次可用的模型";
      const emptyNote = globalThis.DuomuI18n?.t("pick.retryEmpty") ?? "没读到模型列表";
      const MODEL_ERR_FALLBACK = {
        auth_required: "未登录或凭据不可用，请重新登录",
        network_error: "网络或代理连接失败，请检查代理配置",
        not_installed: "未找到对应的 Agent CLI",
        command_failed: "模型探测命令执行失败",
      };
      const code = sel._modelRetry.errorCode;
      const errNote = code && Object.prototype.hasOwnProperty.call(MODEL_ERR_FALLBACK, code)
        ? (globalThis.DuomuI18n?.t("pick.modelErr." + code) ?? MODEL_ERR_FALLBACK[code])
        : "";
      const sub = errNote
        ? (sel._modelRetry.hasModels ? `${errNote} · ${cachedNote}` : errNote)
        : (sel._modelRetry.hasModels ? cachedNote : emptyNote);
      html += `<button type="button" class="po" role="option" aria-selected="false" data-model-retry>
        <span class="pl"><span>${(0, shared.esc)(retryTitle)}</span><small>${(0, shared.esc)(sub)}</small></span></button>`;
    }
    pickPop.innerHTML = html;
  }
  function closePick(refocus) {
    if (!pickOpen) {
      if (pickPop.hidden && pickPop.innerHTML) pickPop.innerHTML = "";
      return;
    }
    const sel = pickOpen;
    pickOpen = null;
    pickPop.hidden = true;
    pickPop.innerHTML = "";
    pickBack.hidden = true;
    sel._pick.setAttribute("aria-expanded", "false");
    (0, shared.untrackOverlay)(pickPop);
    if (refocus) sel._pick.focus({ preventScroll: true });
  }
  globalThis.DuomuI18n?.onChange?.(() => {
    if (pickOpen && pickOpen.isConnected) {
      const keep = pickOpen._onLangChange?.();
      if (keep === false || pickOpen._pick?.isConnected === false) closePick(false);
      else {
        openPick(pickOpen, pickOpen._group);
        if (pickOpen?._openScrollGraceMs) keepPickThroughLangRedraw();
      }
    } else if (pickPop.hidden) pickPop.innerHTML = "";
    (0, shared.$$)("select.picked").forEach(syncPick);
  });
  pickPop.addEventListener("click", async (e) => {
    const o = e.target.closest(".po");
    if (!o || o.disabled || !pickOpen) return;
    const sel = pickOpen;
    if (o.dataset.g !== undefined || o.hasAttribute("data-back")) {
      openPick(sel, o.hasAttribute("data-back") ? null : +o.dataset.g);
      return;
    }
    if (o.hasAttribute("data-model-retry")) {
      if (!sel._modelRetry) return;
      o.disabled = true;
      o.querySelector(".pl > span").textContent = globalThis.DuomuI18n?.t("pick.loadingModels") ?? "正在加载模型…";
      await sel._modelRetry.load();
      if (pickOpen === sel) {
        if (sel.isConnected && !sel.hidden && !sel.disabled) openPick(sel, sel._group);
        else closePick();
      }
      return;
    }
    closePick(true);
    // By position: a placeholder may share its value with a real option.
    commitPickIndex(sel, +o.dataset.i);
  });
  pickPop.addEventListener("keydown", (e) => {
    const items = (0, shared.$$)(".po:not([disabled])", pickPop);
    const i = items.indexOf(document.activeElement);
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      items[(i + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus();
    } else if (e.key === "Home") {
      e.preventDefault();
      items[0]?.focus();
      items[0]?.scrollIntoView?.({ block: "nearest" });
    } else if (e.key === "End") {
      e.preventDefault();
      items[items.length - 1]?.focus();
      items[items.length - 1]?.scrollIntoView?.({ block: "nearest" });
    } else if (e.key === "ArrowLeft" && pickOpen?._group != null) { e.preventDefault(); openPick(pickOpen, null); }
    else if (e.key === "ArrowRight" && document.activeElement?.dataset.g !== undefined) { e.preventDefault(); document.activeElement.click(); }
    else if (e.key === "Escape") { e.preventDefault(); closePick(true); }
    else if (e.key === "Tab") { closePick(true); }
    else if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey && e.key !== " ") {
      e.preventDefault();
      const found = matchTypeahead(pickPop, e.key, items, i, (it) => (it.querySelector(".pl > span")?.textContent || it.textContent || "").trim().toLowerCase());
      if (found >= 0) {
        items[found].focus();
        items[found].scrollIntoView?.({ block: "nearest" });
      }
    }
  });
  pickBack.addEventListener("click", () => closePick());
  document.addEventListener("mousedown", (e) => {
    if (pickOpen && !pickPop.contains(e.target) && !pickOpen._pick.contains(e.target)) closePick();
  });
  addEventListener("resize", () => closePick());
  document.addEventListener("scroll", (e) => {
    if (!pickOpen || pickOpen.closest("[data-pick-local]") || pickPop.classList.contains("sheet") || pickPop.contains(e.target)) return;
    if (pickLangRedraw) return;
    if (pickOpen._openScrollGraceMs && Date.now() - pickOpenedAt < pickOpen._openScrollGraceMs) return;
    closePick();
  }, true);
  document.addEventListener("change", (e) => { if (e.target.tagName === "SELECT") syncPick(e.target); });
  new MutationObserver((ms) => {
    for (const m of ms) {
      for (const n of m.addedNodes) {
        if (n.nodeType !== 1) continue;
        if (n.tagName === "SELECT") enhance(n); else n.querySelectorAll?.("select").forEach(enhance);
      }
      const s = m.target.closest?.("select");
      if (s) syncPick(s);
    }
  }).observe(document.body, { childList: true, subtree: true });
  (0, shared.$$)("select").forEach(enhance);


  function syncToastPos() {
    const host = (0, shared.$)("#toasts");
    // toast() places the host itself, so an empty one must not force a layout.
    if (!host?.firstElementChild) return;
    let bottom = 0, centerX = null, maxW = null;
    if ((0, shared.narrow)()) {
      const sel = document.body.classList.contains("show-main")
        ? ".view:not([hidden]) .composer, .runpane.open .composer, .view:not([hidden]) .keys, #mob-tabbar"
        : ".side-foot";
      for (const el of (0, shared.$$)(sel)) {
        if (!el.offsetParent) continue;
        const r = el.getBoundingClientRect();
        if (r.height > 0 && r.top < innerHeight) bottom = Math.max(bottom, Math.round(innerHeight - r.top));
      }
    } else {
      let mainComp = null;
      for (const el of (0, shared.$$)(".view:not([hidden]) .composer, .runpane.open .composer")) {
        if (!el.offsetParent) continue;
        const r = el.getBoundingClientRect();
        if (r.height <= 0 || r.top >= innerHeight) continue;
        bottom = Math.max(bottom, Math.round(innerHeight - r.top));
        if (!mainComp && !el.closest(".runpane")) mainComp = r;
      }
      const area = mainComp || (!(0, shared.$)("#app")?.hidden ? (0, shared.$)(".main")?.getBoundingClientRect() : null);
      if (area && area.width > 0) {
        centerX = Math.round(area.left + area.width / 2);
        maxW = Math.max(288, Math.round(area.width - 32));
      }
    }
    const jump = (0, shared.$)(".view:not([hidden]) #super-jump");
    if (jump && !jump.hidden && jump.offsetParent && (!(0, shared.narrow)() || document.body.classList.contains("show-main"))) {
      const jr = jump.getBoundingClientRect();
      if (jr.height > 0 && jr.top < innerHeight) bottom = Math.max(bottom, Math.round(innerHeight - jr.top));
    }
    if (bottom > 0) host.style.setProperty("--toast-bottom", `${bottom + 12}px`);
    else host.style.removeProperty("--toast-bottom");
    if (centerX != null) host.style.setProperty("--toast-x", `${centerX}px`);
    else host.style.removeProperty("--toast-x");
    if (maxW != null) host.style.setProperty("--toast-max", `${maxW}px`);
    else host.style.removeProperty("--toast-max");

    const deferToasts = (0, shared.$$)(".pending-defer-toast", host);
    if (deferToasts.length) {
      const list = (0, shared.$)("#pending-list");
      const top = list?.offsetParent ? list.getBoundingClientRect().top : innerHeight;
      const offset = Math.max(0, innerHeight - top + 8 - (bottom > 0 ? bottom + 12 : 24));
      for (const toast of deferToasts) toast.style.bottom = offset ? `${offset}px` : "";
    }
  }

  function toast(msg, kind = "", { action, ms, nearFile, getText } = {}) {
    if (kind === "attn" && shared.refusedToast) {
      const refused = shared.refusedToast(msg);
      msg = refused.text;
      action ??= refused.action;
    }
    const t = document.createElement("div");
    t.className = ["toast", kind, action ? "has-act" : "", nearFile ? "for-file" : ""].filter(Boolean).join(" ");
    let timer = null;
    const close = () => { clearTimeout(timer); t.remove(); };
    if (action) {
      const span = document.createElement("span");
      span.className = "toast-msg";
      span.textContent = msg;
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "toast-act";
      btn.textContent = action.label;
      btn.addEventListener("click", () => {
        close();
        Promise.resolve(action.onClick()).catch((err) => toast(err.message, "attn"));
      }, { once: true });
      t._refreshLang = () => {
        if (typeof getText === "function") span.textContent = getText();
        if (typeof action.getLabel === "function") btn.textContent = action.getLabel();
      };
      t.append(span, btn);
    } else {
      t.textContent = msg;
      if (typeof getText === "function") t._refreshLang = () => { t.textContent = getText(); };
    }
    (0, shared.$)("#toasts").append(t);
    syncToastPos();
    timer = setTimeout(close, ms ?? (action ? 6000 : kind === "attn" ? 5000 : 2600));
    return close;
  }
  globalThis.DuomuI18n?.onChange?.(() => {
    for (const el of (0, shared.$$)("#toasts .toast")) el._refreshLang?.();
  });

});
