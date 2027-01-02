duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get holdChatQuoteRender() { return holdRender; },
    get chatSelectionActive() { return chatSelectionActive; },
    get chatTextAt() { return chatTextAt; },
    get selectionWithin() { return selectionWithin; },
    get flushHeldDraw() { return flushHeldDraw; },
    get syncChatQuoteBar() { return () => syncQuoteBarText(); },
  };

  const app = document.querySelector("#app");
  const excluded = "button, summary, input, textarea, select, .reply-write, .settled-block, .rich-card, .md-code-bar, .md-code-fold, .md-table-tools, .thumbs, .att";
  const selectionGap = 108;
  const pointerTimeout = 5000;
  const bar = document.createElement("div");
  bar.className = "qbar chat-quote-bar";
  bar.hidden = true;
  bar.setAttribute("role", "toolbar");
  let lastSurface = null;
  const syncQuoteBarText = (kind = lastSurface?.kind) => {
    bar.setAttribute("aria-label", globalThis.DuomuI18n?.t("chat.quoteBarAria") ?? "选中的原文");
    const qEsc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
    const action = (attrs, icon, key, fallback) => {
      const label = qEsc(globalThis.DuomuI18n?.t(key) ?? fallback);
      return `<button type="button" ${attrs} aria-label="${label}" data-tip="${label}" data-tip-icon-only>${shared.ico(icon)}<span>${label}</span></button>`;
    };
    const toMain = kind && kind !== "super"
      ? action("data-quote-to-collie", "arrow-up-right", "chat.quoteToMain", "引用到 Duomu 主会话") : "";
    // Main chat and topic rows both carry a durable entry ID.
    const bmSave = globalThis.DuomuI18n?.t("bm.save") ?? "存为书签";
    const bmShort = globalThis.DuomuI18n?.t("bm.saveShort") ?? "书签";
    const bookmark = !kind || kind === "super" || kind === "topic"
      ? `<button type="button" data-bm-selection aria-label="${qEsc(bmSave)}" data-tip="${qEsc(bmSave)}" data-tip-icon-only>${shared.ico("bookmark-plus")}<span class="bm-sel-long">${qEsc(bmSave)}</span><span class="bm-sel-short">${qEsc(bmShort)}</span></button>`
      : "";
    const copy = action("data-copy-fragment", "copy", "common.copy", "复制");
    const quote = action('class="q-main"', "quote", "chat.quoteToInput", "引用到输入框");
    const aside = action("data-aside", "message-circle", "aside.open", "侧边聊天");
    const shortcuts = window.duomuPromptButtons;
    bar.innerHTML = copy + quote + toMain + bookmark + aside
      + (shortcuts?.buttons(shortcuts.selectionActions(kind), "selection") || "");
  };
  syncQuoteBarText();
  // onChange emits a {pref, lang} detail; wrap it so the detail object is
  // never mistaken for a surface kind.
  globalThis.DuomuI18n?.onChange?.(() => syncQuoteBarText());
  document.body.append(bar);
  let pending = null;
  let timer;
  let touch;
  let press;
  let gestureTimer;
  let dismissClick = false;
  let skippedRender;
  const coarseMQ = typeof matchMedia === "function" ? matchMedia("(pointer: coarse)") : null;
  const hoverNoneMQ = typeof matchMedia === "function" ? matchMedia("(hover: none)") : null;
  let lastPointerType = "";
  const isTouchDefault = () => (coarseMQ || hoverNoneMQ)
    ? !!(coarseMQ?.matches || hoverNoneMQ?.matches)
    : !!shared.narrow?.();
  function shouldDockBar() {
    if (lastPointerType === "touch") return true;
    if (lastPointerType === "mouse") return false;
    return isTouchDefault();
  }
  // Touch browsers send a compatibility click after pointerup. A bar action
  // can switch views (quote to Duomu) and tear the bar down, so that click
  // would hit whatever occupies the same point in the new view and navigate
  // somewhere unintended. Remember the release point and swallow that click.
  const GHOST_CLICK_MS = 500;
  const GHOST_CLICK_SLOP = 25;
  let ghostClick = null;
  const element = (node) => node?.nodeType === Node.ELEMENT_NODE ? node : node?.parentElement;

  // One bar for every readable conversation surface. The main chat keeps its
  // own selectable wrapper and chip composer; external and managed sessions
  // quote at the message boundary and reuse their reply composer.
  const SURFACES = [
    { kind: "super", threadSel: "#super-thread", formSel: "#super-composer", selectable: ".chat-quote-body" },
    { kind: "topic", threadSel: "#run-thread", formSel: "#run-composer", selectable: ".chat-quote-body" },
    { kind: "ext", threadSel: "#x-thread", formSel: "#x-composer", selectable: ".msg" },
    { kind: "pane", threadSel: "#thread", formSel: "#composer", selectable: ".msg" },
  ];
  // Visibility rule lives here once; the pane thread scrolls itself while the
  // other two scroll their .viewer.chatbg, so resolve the scroller per surface.
  function* visibleSurfaces() {
    for (const item of SURFACES) {
      if (item.kind === "topic" && !shared.topicReaderName) continue;
      const thread = document.querySelector(item.threadSel);
      if (thread && !thread.closest("[hidden]")) {
        yield { ...item, thread, form: document.querySelector(item.formSel), scroller: shared.scroller(thread) };
      }
    }
  }
  const activeSurface = () => visibleSurfaces().next().value ?? null;
  const surfaceOf = (node) => {
    for (const surface of visibleSurfaces()) if (surface.thread.contains(node)) return surface;
    return null;
  };

  // Redraws ask about the selection all the time, and with nothing selected
  // every read of it lays the page out first. Once found empty it stays so
  // until the browser reports a change.
  let nothingSelected = false;
  for (const type of ["selectstart", "selectionchange"]) document.addEventListener(type, () => { nothingSelected = false; }, true);
  function currentSelection() {
    if (nothingSelected) return null;
    const selection = getSelection();
    nothingSelected = selection?.type === "None";
    return nothingSelected ? null : selection;
  }
  const isCollapsed = (selection) => selection.type ? selection.type !== "Range" : selection.isCollapsed;

  // Whether a non-collapsed selection currently lives inside el. drawThread
  // uses the same predicate so the redraw-suspension rule stays in one place.
  function selectionWithin(el) {
    const selection = currentSelection();
    return !!el && !!selection && !isCollapsed(selection) && el.contains(selection.anchorNode) && el.contains(selection.focusNode);
  }

  function selectionRange() {
    const selection = currentSelection();
    if (!selection?.rangeCount || isCollapsed(selection)) return null;
    const surface = surfaceOf(selection.anchorNode);
    if (!surface) return null;
    const range = selection.getRangeAt(0);
    const body = element(range.startContainer)?.closest(surface.selectable);
    return body && surface.thread.contains(body) && body.contains(range.endContainer)
      ? { selection, range, body, surface } : null;
  }

  // Main-chat semantics stay exact: other modules ask about #super-thread only.
  function chatSelectionActive() {
    return selectionWithin(document.querySelector("#super-thread"));
  }

  // Hit the actual text line boxes, not the message or paragraph box: the
  // gutter, bubble padding and line ends still use the whole-message hold.
  // The main chat wraps text in .chat-quote-body; other surfaces' .msg is the
  // selectable container itself, so fall back to it there.
  function chatTextAt(message, x, y) {
    const body = message.querySelector(".chat-quote-body") || message;
    const caret = document.caretPositionFromPoint
      ? document.caretPositionFromPoint(x, y)
      : document.caretRangeFromPoint?.(x, y);
    const node = caret?.offsetNode ?? caret?.startContainer;
    if (!node || !body.contains(node)) return false;
    const offset = caret.offset ?? caret.startOffset;
    const nodes = node.nodeType === Node.TEXT_NODE ? [node] : [node.childNodes[offset - 1], node.childNodes[offset]];
    const range = new Range();
    const margin = 8;
    return nodes.some((text) => {
      if (text?.nodeType !== Node.TEXT_NODE) return false;
      range.selectNodeContents(text);
      return Array.from(range.getClientRects()).some((r) =>
        x >= r.left - margin && x <= r.right + margin && y >= r.top - margin && y <= r.bottom + margin);
    });
  }

  function activeView(surface = activeSurface()) {
    if (!surface) return false;
    return !(surface.kind === "super" && shared.narrow() && app.classList.contains("has-file"));
  }

  // Render suspension only ever guarded the main chat's renderSuper; keep that
  // scope exact. Other surfaces protect their DOM via the drawThread gate.
  function holdingSelection() {
    const surface = surfaceOf(currentSelection()?.anchorNode) || activeSurface();
    if (!surface || surface.kind !== "super") return false;
    if (shared.narrow() && app.classList.contains("has-file")) return false;
    return touch?.kind === "super" || press?.kind === "super" || chatSelectionActive();
  }

  function holdRender(opts) {
    if (opts === true || opts?.force || (opts?.scrollBottom && !opts.background)) {
      skippedRender = undefined;
      if (pending?.surface.kind === "super" || holdingSelection()) abandonSelection();
      return false;
    }
    if (!holdingSelection() && !pressed("#super-thread")) return false;
    skippedRender = { ...skippedRender, ...opts };
    return true;
  }

  function flushRender() {
    if (!skippedRender || holdingSelection() || pressed("#super-thread")) return;
    const opts = skippedRender;
    skippedRender = undefined;
    if (shared.view === "collie") shared.renderSuper(opts); else shared.tabShell?.parkedStale("chat");
  }

  function resetGesture() {
    touch = null;
    press = null;
    clearTimeout(gestureTimer);
  }

  function expireGesture() {
    resetGesture();
    read();
    flushRender();
  }

  function abandonSelection() {
    resetGesture();
    dismissClick = false;
    // A hidden view keeps its DOM selection until it is removed explicitly;
    // check every surface, not just the one currently visible.
    const selection = currentSelection();
    if (selection && !isCollapsed(selection) && selection.anchorNode) {
      const anchor = selection.anchorNode;
      if (SURFACES.some((item) => document.querySelector(item.threadSel)?.contains(anchor))) {
        selection.removeAllRanges();
      }
    }
    clear();
    flushRender();
  }

  // Reading the selection lays out the whole page. With no quote bar up and no
  // finger down, a phone tab switch checks it once the new page is on screen.
  let selectionSeq = 0, leftWith = -1;
  function abandonOnRoute() {
    if (pending || press || touch || !shared.isMobile5Tab?.()) { abandonSelection(); return; }
    const queued = leftWith >= 0;
    leftWith = selectionSeq;
    if (queued) return;
    shared.tabShell.afterPaint(() => {
      const unchanged = leftWith === selectionSeq;
      leftWith = -1;
      // Text picked on the new page meanwhile stays; the old page's does not.
      if (unchanged || element(getSelection()?.anchorNode)?.closest(".view[hidden]")) abandonSelection();
    });
  }

  function showMode(mode) {
    bar.hidden = !mode;
    const docked = mode === "above" || mode === "dock" || mode === "top" || mode === "focus-bottom";
    bar.classList.toggle("is-docked", docked);
    // clear() nulls pending first; lastSurface keeps the reset reachable so the
    // dock/above/clearance classes never linger after a selection ends.
    const surface = pending?.surface || lastSurface;
    if (!surface) return;
    const { form, thread } = surface;
    if (mode !== "above" && form._promptQuoteSpace) {
      form.style?.removeProperty?.("--prompt-quote-space");
      form._promptQuoteSpace = false;
    }
    if (mode !== "focus-bottom" && form._focusQuoteLift) {
      form.style?.removeProperty?.("--focus-quote-lift");
      form._focusQuoteLift = false;
    }
    form.classList.toggle("chat-quote-dock", mode === "dock");
    form.classList.toggle("chat-quote-above", mode === "above");
    form.classList.toggle("chat-quote-focus-dock", mode === "focus-bottom");
    thread.classList.toggle("chat-quote-clearance", mode === "dock");
  }

  const pressed = (thread) => typeof shared.pressedOn === "function" &&
    (0, shared.pressedOn)(typeof thread === "string" ? document.querySelector(thread) : thread);

  // Once a press is over: draw what it kept waiting.
  function flushHeldDraw(thread) {
    if (thread.id === "super-thread") flushRender();
    else if (!selectionWithin(thread)) flushDeferredThreadDraw(thread);
  }

  function flushDeferredThreadDraw(thread) {
    if (thread?._deferredThreadDraw && !pressed(thread)) {
      thread._deferredThreadDraw = false;
      thread._redraw?.();
    }
  }

  function clear() {
    const thread = pending?.surface.thread;
    pending = null;
    showMode("");
    flushDeferredThreadDraw(thread);
    requestAnimationFrame(flushRender);
  }

  function position() {
    if (!pending || press) return;
    if (!pending.body.isConnected || !activeView(surfaceOf(pending.body))) {
      clear();
      return;
    }
    const surface = pending.surface;
    const scroller = surface.scroller;
    const r = pending.range.getBoundingClientRect();
    const clip = scroller.getBoundingClientRect();
    const viewport = window.visualViewport;
    const gap = 8;
    const visibleTop = Math.max(clip.top, viewport?.offsetTop || 0);
    const visibleBottom = Math.min(clip.bottom, viewport ? viewport.height + viewport.offsetTop : innerHeight);
    if (!r.height || r.bottom <= visibleTop || r.top >= visibleBottom) {
      if (pending.mobileMode === "above") bar.hidden = true;
      else showMode("");
      return;
    }
    bar.style.minHeight = "";
    bar.style.maxWidth = "";
    if (pending.docked) {
      // Keep the native handles and menu clear around a bottom-edge selection.
      // The other side of the reading area is the fallback when it has room.
      const cbox = surface.form.querySelector(".cbox");
      const cboxRect = cbox.getBoundingClientRect();
      // Read-only, history, and text-only focus-read sessions hide the composer:
      // its box has zero geometry, so dock/above would collapse to the top-left.
      const formHidden = cboxRect.width === 0 && cboxRect.height === 0;
      const focusRestore = formHidden && surface.kind === "super"
        && document.querySelector("#v-duomu.is-focus-read #focus-restore-btn:not([hidden])");
      const restoreRect = focusRestore?.getBoundingClientRect?.();
      const inFocusRead = !!(restoreRect && restoreRect.width > 0 && restoreRect.height > 0);
      if (pending.mobileMode && ((pending.mobileMode === "focus-bottom") !== inFocusRead)) {
        pending.mobileMode = "";
      }
      if (!pending.mobileMode) {
        if (inFocusRead) {
          pending.mobileMode = "focus-bottom";
        } else {
          const draftSpace = surface.form.classList.contains("chat-quote-above")
            ? (typeof getComputedStyle === "function" ? parseFloat(getComputedStyle(cbox).marginTop) : 0) || 0 : 0;
          const low = r.bottom > visibleBottom + draftSpace - selectionGap && r.top - visibleTop >= selectionGap;
          const keepInput = (typeof shared.promptButtonsOn === "function" && shared.promptButtonsOn());
          const aboveH = (typeof getComputedStyle === "function" && parseFloat(getComputedStyle(cbox).getPropertyValue("--quote-above-h"))) || 140;
          pending.mobileMode = (formHidden || (low && !keepInput)) ? "top" : keepInput || cboxRect.height > aboveH ? "above" : "dock";
        }
      }
      const mode = pending.mobileMode;
      showMode(mode);
      if (mode === "focus-bottom") {
        // Dock at the bottom matching the composer column while staying clear
        // of the round exit button and lifting #super-jump above the toolbar.
        const sidePad = 12;
        const viewEl = surface.form.parentElement || scroller;
        const viewRect = viewEl.getBoundingClientRect();
        const colW = (typeof getComputedStyle === "function"
          && parseFloat(getComputedStyle(surface.form).getPropertyValue("--col"))) || 780;
        const colInset = Math.max(sidePad, (viewRect.width - colW - 2 * sidePad) / 2);
        const colLeft = Math.max(clip.left + sidePad, viewRect.left + colInset);
        const maxRight = restoreRect.left - sidePad;
        const width = Math.max(120, Math.min(viewRect.right - colInset, maxRight) - colLeft);
        bar.style.left = Math.round(colLeft) + "px";
        bar.style.width = Math.round(width) + "px";
        const barH = Math.ceil(bar.getBoundingClientRect().height);
        const bottomEdge = Math.min(visibleBottom - 4, restoreRect.bottom + Math.max(0, Math.round((barH - restoreRect.height) / 2)));
        const top = Math.max(visibleTop + gap, bottomEdge - barH);
        bar.style.top = Math.round(top) + "px";
        const lift = Math.max(0, Math.ceil(restoreRect.bottom - top + gap));
        surface.form.style?.setProperty?.("--focus-quote-lift", lift + "px");
        surface.form._focusQuoteLift = true;
        return;
      }
      bar.style.left = (mode === "top" ? clip.left + gap : cboxRect.left) + "px";
      bar.style.width = (mode === "top" ? clip.width - 2 * gap : cboxRect.width) + "px";
      if (mode === "top") bar.style.top = visibleTop + gap + "px";
      else if (mode === "above") {
        const height = Math.ceil(bar.getBoundingClientRect().height);
        if (surface.form.style?.setProperty) {
          surface.form.style.setProperty("--prompt-quote-space", (height + gap + 4) + "px");
          surface.form._promptQuoteSpace = true;
        }
        const liveCbox = surface.form.querySelector(".cbox").getBoundingClientRect();
        bar.style.top = (liveCbox.top - height - gap / 2 - 2) + "px";
      } else {
        // Keep the composer footprint when it fits and grow upwards for extra rows.
        bar.style.minHeight = cboxRect.height + "px";
        bar.style.top = Math.max(visibleTop + gap, cboxRect.bottom - bar.getBoundingClientRect().height) + "px";
      }
      return;
    }
    showMode("desktop");
    bar.style.width = "";
    bar.style.maxWidth = Math.max(0, clip.width - 2 * gap) + "px";
    const center = (r.left + r.right) / 2;
    const minLeft = clip.left + gap;
    const maxLeft = clip.right - bar.offsetWidth - gap;
    const above = r.top - bar.offsetHeight - gap;
    bar.style.left = Math.max(minLeft, Math.min(center - bar.offsetWidth / 2, maxLeft)) + "px";
    bar.style.top = (above >= visibleTop ? above : Math.min(r.bottom + gap, visibleBottom - bar.offsetHeight - gap)) + "px";
  }

  function read(reposition = true) {
    if (press) return;
    const picked = selectionRange();
    if (!picked || !activeView(picked.surface)) return clear();
    const { selection, range, body, surface } = picked;
    const text = selection.toString();
    if (!text.trim() || [...body.querySelectorAll(excluded)].some((node) => range.intersectsNode(node))) return clear();
    const docked = shouldDockBar();
    if (surface.kind === "super") {
      const entry = shared.chatEntries().find((item) => item.id === body.closest(".msg")?.dataset.id);
      if (!entry) return clear();
      pending = {
        surface, body, range: range.cloneRange(), mobileMode: "", docked,
        quote: { kind: "chat", entry: entry.id, who: entry.role === "user" ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : "Duomu", at: entry.at, text, note: "" },
      };
    } else {
      const entry = surface.kind === "topic" && body.closest(".msg");
      const quote = entry ? {
        entry: entry.dataset.id, topic: shared.topicReaderName, text,
        who: entry.classList.contains("user") ? globalThis.DuomuI18n?.t("chat.you") ?? "你" : "Duomu",
      } : { text };
      pending = { surface, body, range: range.cloneRange(), mobileMode: "", docked, quote };
    }
    // Rebuild the buttons only when the surface kind changes; rewriting innerHTML
    // on every read would detach the button a pointer press is landing on.
    if (lastSurface?.kind !== surface.kind) syncQuoteBarText(surface.kind);
    lastSurface = surface;
    if (reposition) position();
  }

  // External and managed surfaces carry only the message element; super is null.
  function pressMsgEl() {
    return pending && pending.surface.kind !== "super" ? pending.body.closest(".msg") : null;
  }

  async function apply(button, quote, msgEl) {
    if (button.dataset?.promptButton) {
      const kind = pending?.surface.kind || lastSurface?.kind;
      const info = msgEl ? (shared.threadQuoteInfo?.(msgEl, quote.text) || null) : null;
      const nativeQuote = msgEl
        ? async (_targetForm, fallback) => {
          if (!fallback && info?.apply) {
            info.apply();
            return true;
          }
          if (quote.topic) {
            shared.setReply?.({ id: quote.entry, who: quote.who, text: quote.text, topic: quote.topic }, { focus: false });
            return true;
          }
          if (shared.setReply) {
            shared.setReply({ who: quote.who || "", text: quote.text }, { focus: false });
            return true;
          }
          return false;
        }
        : async (targetForm) => {
          const form = targetForm || document.querySelector("#super-composer");
          const optDraft = form?._optDraft?.();
          if (optDraft) {
            if (form.closest("[hidden]")) return false;
            const q = { ...quote, id: duomuShareStorage.newID() };
            optDraft.quotes.push(q);
            form._refreshQuotes(optDraft);
            form._revealQuote(q.id);
            return true;
          }
          const draft = form?._selectDraft?.();
          if (!draft) return false;
          if (draft.loading) await draft.loading;
          if (form._selectDraft() !== draft || form.closest("[hidden]")) return false;
          const q = { ...quote, id: duomuShareStorage.newID() };
          draft.quotes.push(q);
          form._refreshQuotes(draft);
          form._revealQuote(q.id);
          return true;
        };
      getSelection().removeAllRanges();
      clear();
      try { await shared.promptAction(button.dataset.promptButton, quote.text, kind, null, null, null, { nativeQuote }); }
      catch (err) { shared.toast(err.message, "attn"); }
      return;
    }
    if (button.hasAttribute("data-copy-fragment")) {
      getSelection().removeAllRanges();
      clear();
      const ok = await shared.copyText(quote.text);
      shared.toast(ok ? (globalThis.DuomuI18n?.t("chat.copiedSelection") ?? "已复制选中的文字") : (globalThis.DuomuI18n?.t("chat.copyFailed") ?? "复制失败"), ok ? "" : "attn");
      return;
    }
    if (button.hasAttribute("data-bm-selection")) {
      const text = String(quote.text || "").trim();
      const entryId = quote.entry || "";
      const topic = quote.topic || "";
      getSelection().removeAllRanges();
      clear();
      if (text) {
        void shared.createBookmark?.({ entryId, content: text, topic, selectionMode: "excerpt", anchor: text.slice(0, 60) });
      }
      return;
    }
    if (button.hasAttribute("data-aside")) {
      const kind = lastSurface?.kind === "topic" ? "super" : lastSurface?.kind;
      getSelection().removeAllRanges();
      clear();
      shared.openAside?.({ text: quote.text, kind });
      return;
    }
    if (button.hasAttribute("data-quote-to-collie")) {
      getSelection().removeAllRanges();
      clear();
      if (quote.topic) {
        if (shared.narrow() || matchMedia("(max-width: 1000px)").matches) shared.dismissRun?.();
        shared.setReply?.({ id: quote.entry, who: quote.who, text: quote.text, topic: quote.topic });
      } else shared.quoteSelectionToDuomu?.(quote.text);
      return;
    }
    if (msgEl) {
      // Capture the reply closure before clear() flushes a deferred transcript
      // redraw (which detaches the message), but only run it after clear() drops
      // the mobile dock class so the composer is visible when it focuses input.
      const info = shared.threadQuoteInfo?.(msgEl, quote.text) || null;
      getSelection().removeAllRanges();
      clear();
      // Read-only external and history sessions cannot receive input: carry the
      // selection into the Duomu main composer instead.
      if (info) info.apply();
      else shared.quoteSelectionToDuomu?.(quote.text);
      return;
    }
    getSelection().removeAllRanges();
    clear();
    const form = document.querySelector("#super-composer");
    const wasFocusRead = typeof shared.focusRead !== "undefined" && !!shared.focusRead?.active;
    const optDraft = form._optDraft?.();
    if (optDraft) {
      if (form.closest("[hidden]")) return;
      quote.id = duomuShareStorage.newID();
      optDraft.quotes.push(quote);
      form._refreshQuotes(optDraft);
      form._revealQuote(quote.id);
      if (wasFocusRead) form.querySelector("#super-input, textarea")?.focus({ preventScroll: true });
      else if (!shared.narrow()) form.querySelector(`[data-id="${quote.id}"]`)?.focus({ preventScroll: true });
      return;
    }
    const draft = form._selectDraft();
    if (draft.loading) await draft.loading;
    if (form._selectDraft() !== draft || form.closest("[hidden]")) return;
    quote.id = duomuShareStorage.newID();
    draft.quotes.push(quote);
    form._refreshQuotes(draft);
    form._revealQuote(quote.id);
    if (wasFocusRead) form.querySelector("#super-input, textarea")?.focus({ preventScroll: true });
    else if (!shared.narrow()) form.querySelector(`[data-id="${quote.id}"]`)?.focus({ preventScroll: true });
  }

  function snapshotPress(event, button) {
    return { id: event.pointerId, kind: pending.surface.kind, button, quote: pending.quote, msgEl: pressMsgEl() };
  }

  document.addEventListener("selectionchange", () => {
    selectionSeq++;
    clearTimeout(timer);
    timer = setTimeout(read, 90);
    for (const item of SURFACES) {
      const thread = document.querySelector(item.threadSel);
      if (thread?._deferredThreadDraw && !selectionWithin(thread)) flushDeferredThreadDraw(thread);
    }
    if (!chatSelectionActive()) requestAnimationFrame(flushRender);
  });
  document.addEventListener("pointerdown", (event) => {
    if (!event.isPrimary || event.button !== 0) return;
    resetGesture();
    dismissClick = false;
    const button = event.target.closest(".chat-quote-bar button");
    if (button) {
      // Snapshot before a tap can collapse the browser selection. Keep this
      // button in place for the full press, including a long hold.
      if (selectionRange()) read(false);
      if (pending && !bar.hidden) {
        press = snapshotPress(event, button);
        gestureTimer = setTimeout(expireGesture, pointerTimeout);
        event.preventDefault();
        return;
      }
    }
    const surface = surfaceOf(event.target);
    if (surface) {
      if (event.pointerType) lastPointerType = event.pointerType;
      if (!event.target.closest(excluded)) {
        const selection = currentSelection();
        dismissClick = !!(selection?.rangeCount && !isCollapsed(selection) && selection.getRangeAt(0).intersectsNode(surface.thread));
      }
      if (event.pointerType === "touch") {
        touch = { id: event.pointerId, kind: surface.kind };
        gestureTimer = setTimeout(expireGesture, pointerTimeout);
      }
    }
    requestAnimationFrame(flushRender);
  }, true);
  document.addEventListener("touchstart", (event) => {
    if (surfaceOf(event.target)) lastPointerType = "touch";
  }, { capture: true, passive: true });
  document.addEventListener("pointerup", (event) => {
    if (press?.id === event.pointerId) {
      const { button, quote, msgEl } = press;
      resetGesture();
      if (button.contains(document.elementFromPoint(event.clientX, event.clientY))) {
        event.preventDefault();
        // Arm the swallow only for touch: mouse/pen compatibility clicks keep
        // the bar mounted at the same point, while a touch tap that navigates
        // leaves the next click targeting a different view.
        if (event.pointerType === "touch") {
          ghostClick = { x: event.clientX, y: event.clientY, until: performance.now() + GHOST_CLICK_MS };
        }
        void apply(button, quote, msgEl);
      } else expireGesture();
    }
    if (touch?.id === event.pointerId) {
      resetGesture();
      requestAnimationFrame(flushRender);
    }
  }, true);
  // Document capture reaches this before the target control's own handlers.
  // The window capture guard above it either returns early when the target
  // sits outside a thread, or stops propagation itself; either way a
  // post-navigation click at the release point cannot trigger a navigation.
  document.addEventListener("click", (event) => {
    if (!ghostClick) return;
    const armed = ghostClick;
    ghostClick = null;
    const samePoint = Math.abs(event.clientX - armed.x) <= GHOST_CLICK_SLOP
      && Math.abs(event.clientY - armed.y) <= GHOST_CLICK_SLOP;
    if (performance.now() <= armed.until && samePoint) {
      event.preventDefault();
      event.stopImmediatePropagation();
    }
  }, true);
  document.addEventListener("pointercancel", (event) => {
    if (press?.id === event.pointerId) expireGesture();
    if (touch?.id === event.pointerId) {
      resetGesture();
      setTimeout(flushRender, 120);
    }
  }, true);
  // Capture above the document listeners for links and show-time.
  window.addEventListener("click", (event) => {
    const surface = surfaceOf(event.target);
    if (!surface || event.target.closest(excluded)) return;
    const picked = selectionRange();
    if (!dismissClick && !(picked && event.target.closest(`${picked.surface.selectable} a`))) return;
    dismissClick = false;
    event.preventDefault();
    event.stopImmediatePropagation();
  }, true);
  bar.addEventListener("contextmenu", (event) => event.preventDefault());
  bar.addEventListener("click", (event) => {
    // Native pointer activation is handled once on release. Keyboard and
    // assistive activation still use the button's synthesized click.
    const button = event.target.closest("button");
    if (event.detail === 0 && !event.pointerType && button && pending) {
      void apply(button, pending.quote, pressMsgEl());
    }
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || !pending) return;
    getSelection().removeAllRanges();
    clear();
  });
  for (const item of SURFACES) {
    const thread = document.querySelector(item.threadSel);
    if (!thread) continue;
    shared.scroller(thread).addEventListener("scroll", position, { passive: true });
    new MutationObserver(position).observe(thread, { childList: true });
    const form = document.querySelector(item.formSel);
    const cbox = form?.querySelector(".cbox");
    if (form) new ResizeObserver(position).observe(form);
    if (cbox) new ResizeObserver(position).observe(cbox);
  }
  addEventListener("resize", () => requestAnimationFrame(position));
  window.visualViewport?.addEventListener("resize", () => requestAnimationFrame(position));
  window.visualViewport?.addEventListener("scroll", position);
  new MutationObserver(position).observe(app, { attributeFilter: ["class"] });

  addEventListener("blur", abandonSelection);
  addEventListener("hashchange", abandonOnRoute);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) abandonSelection();
  });

  document.addEventListener("click", (event) => {
    const link = event.target.closest("[data-chat-source]");
    if (!link) return;
    event.preventDefault();
    shared.jumpToEntry(link.dataset.chatSource).catch((error) => shared.toast(error.message, "attn"));
  });
});
