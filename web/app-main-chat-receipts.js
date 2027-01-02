duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get withQuotePrefix() { return withQuotePrefix; },
    get superDraft() { return superDraft; },
    get drawReply() { return drawReply; },
    get drawPaneReply() { return drawPaneReply; },
    get drawExtReply() { return drawExtReply; },
    get drawRunReply() { return drawRunReply; },
    get setReply() { return setReply; },
    get threadQuoteInfo() { return threadQuoteInfo; },
    get quoteIntoSession() { return quoteIntoSession; },
    get chatRowMessage() { return chatRowMessage; },
    get MSG_ACTION_IGNORE() { return MSG_ACTION_IGNORE; },
    get receiptHTML() { return receiptHTML; },
    get refreshReceiptDetail() { return refreshReceiptDetail; },
  };

  const QUOTE_MAX = 160;
  const reLine = (t) => (0, shared.plainLine)(t);
  const clipQuote = (t) => {
    const s = reLine(t).trim();
    return s.length > QUOTE_MAX ? s.slice(0, QUOTE_MAX - 1) + "…" : s;
  };
  const quoteActor = (name, fb = "") => {
    if (globalThis.duomuActor) return globalThis.duomuActor.display(name, fb);
    const v = String(name || "").trim();
    return !v ? fb : /^(?:collie|router|duomu)$/i.test(v) ? "Duomu" : v;
  };
  const withQuotePrefix = (text, re) => {
    if (!re || !re.text) return text;
    const who = quoteActor(re.who) || (globalThis.DuomuI18n?.t("chat.otherParty") ?? "对方");
    const head = `${globalThis.DuomuI18n?.t("chat.quotePrefix", { who }) ?? `> 引用 ${who}：`}${clipQuote(re.text)}`;
    return text.trim() ? `${head}\n\n${text}` : head;
  };
  const drawDraftQuote = (box, draft) => {
    if (!box) return;
    const reply = draft?.reply;
    box.hidden = !reply;
    if (reply) {
      (0, shared.$)(".re-who", box).textContent = quoteActor(reply.label || reply.who, "Duomu");
      (0, shared.$)(".re-t", box).textContent = reLine(reply.text);
    }
  };
  const superDraft = () => (0, shared.$)("#super-composer")._selectDraft();
  const drawReply = (draft) => {
    drawDraftQuote((0, shared.$)("#re-draft"), draft);
    if (typeof shared.syncComposerTopic === "function") shared.syncComposerTopic(draft);
  };
  const drawPaneReply = (draft) => drawDraftQuote((0, shared.$)("#pane-re-draft"), draft);
  const drawExtReply = (draft) => drawDraftQuote((0, shared.$)("#x-re-draft"), draft);
  const drawRunReply = (draft) => drawDraftQuote((0, shared.$)("#run-re-draft"), draft);
  const focusComposerInput = (input) => {
    if (!input) return;
    input.focus({ preventScroll: true });
    const end = input.value.length;
    try { input.setSelectionRange?.(end, end); } catch {}
  };
  const setReply = (e, { focus = true } = {}) => {
    if (e && typeof shared.focusRead !== "undefined") shared.focusRead?.exit?.({ reason: "quote", focus: false });
    if (e && typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) shared.optCompose.unlink("quote");
    const draft = superDraft();
    draft.reply = e ? {
      entry: e.id || e.entry || "",
      who: quoteActor(e.who) || (e.role === "user" ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : "Duomu"),
      ...(e.label ? { label: e.label } : {}),
      text: e.text,
      ...(e.topic ? { topic: e.topic } : {}),
    } : null;
    drawReply(draft);
    (0, shared.$)("#super-composer")._saveDraft();
    if (e && focus) focusComposerInput((0, shared.$)("#super-input"));
  };
  const setComposerReply = (formSel, boxSel, inputSel, q) => {
    if (q && formSel === "#run-composer" && typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("run")) shared.optCompose.unlink("quote");
    const draft = (0, shared.$)(formSel)._selectDraft();
    draft.reply = q ? { entry: q.entry || "", who: q.who || (globalThis.DuomuI18n?.t("chat.otherParty") ?? "对方"), text: q.text, ...(q.topic ? { topic: q.topic } : {}) } : null;
    drawDraftQuote((0, shared.$)(boxSel), draft);
    (0, shared.$)(formSel)._saveDraft();
    if (q) focusComposerInput((0, shared.$)(inputSel));
  };
  (0, shared.$)("#re-draft button").addEventListener("click", () => setReply(null));
  (0, shared.$)("#pane-re-draft button").addEventListener("click", () => setComposerReply("#composer", "#pane-re-draft", "#input", null));
  (0, shared.$)("#x-re-draft button").addEventListener("click", () => setComposerReply("#x-composer", "#x-re-draft", "#x-input", null));
  (0, shared.$)("#run-re-draft button").addEventListener("click", () => setComposerReply("#run-composer", "#run-re-draft", "#run-input", null));
  const resolveReplyTopic = (e, entries, inReader) => {
    if (!e && !inReader) return "";
    return e?.topic
      || (e && globalThis.duomuTopics?.effectiveTopics?.(entries).get(e))
      || (inReader && typeof shared.topicReaderName !== "undefined" ? shared.topicReaderName : "")
      || "";
  };
  const dismissNarrowReader = () => {
    if (typeof matchMedia === "function" && matchMedia("(max-width: 1000px)").matches) shared.dismissRun?.();
  };
  document.addEventListener("click", (ev) => {
    const b = ev.target.closest(".re-btn[data-re]");
    if (!b) return;
    const inReader = !!b.closest?.("#run-thread");
    const entries = (0, shared.chatEntries)();
    const readerList = typeof shared.topicReaderEntries !== "undefined" ? shared.topicReaderEntries : [];
    const e = entries.find((x) => x.id === b.dataset.re) || readerList.find((x) => x.id === b.dataset.re);
    if (!e) return;
    const topic = resolveReplyTopic(e, entries, inReader);
    if (inReader && !(0, shared.$)("#run-composer")?.hidden) {
      const who = quoteActor(e.who) || (e.role === "user" ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : "Duomu");
      setComposerReply("#run-composer", "#run-re-draft", "#run-input", { entry: e.id || "", who, text: e.text, ...(topic ? { topic } : {}) });
      return;
    }
    if (inReader) dismissNarrowReader();
    setReply(topic && !e.topic ? { ...e, topic } : e);
  });

  // Long-press a message in Duomu's own conversations: quote straight into the composer and focus it.
  const QUOTE_AGENT_NAME = { claude: "Claude", codex: "Codex", agy: "Antigravity", antigravity: "Antigravity" };
  function extractMsgText(msgEl) {
    const clone = msgEl.cloneNode(true);
    clone.querySelectorAll(".re, .msg-acts, .reply-opts, .settled-block, .reply-write, .run-more, .pin-ind, .thumbs, .att, .md-code-bar, [data-code-preview], .md-code-fold, .md-table-tools, .md-table-scroll-hint").forEach((n) => n.remove());
    return (clone.innerText || clone.textContent || "").trim();
  }
  function quoteInfoFor(msgEl, textOverride = null) {
    const th = msgEl.closest("#super-thread, #run-thread, #thread, #x-thread");
    if (!th) return null;
    if (th.id === "super-thread" || th.id === "run-thread") {
      const id = msgEl.dataset.id || "";
      const entries = (0, shared.chatEntries)();
      const e = id && entries.find((x) => x.id === id);
      const you = globalThis.DuomuI18n?.t("chat.you") ?? "你";
      const who = e ? (e.role === "user" ? you : "Duomu") : (msgEl.classList.contains("user") ? you : "Duomu");
      const text = textOverride || (e ? e.text : extractMsgText(msgEl));
      if (!text.trim()) return null;
      if (th.id === "run-thread") {
        const readerList = typeof shared.topicReaderEntries !== "undefined" ? shared.topicReaderEntries : [];
        const src = e || (id && readerList.find((x) => x.id === id)) || null;
        if ((0, shared.$)("#run-composer")?.hidden) {
          const readerName = typeof shared.topicReaderName !== "undefined" ? shared.topicReaderName : "";
          if (!readerName) return null;
          const topic = resolveReplyTopic(src, entries, true);
          return {
            input: (0, shared.$)("#super-input"),
            apply: () => {
              dismissNarrowReader();
              setReply({ id: src?.id || id, who, text: textOverride ?? src?.text ?? text, ...(topic ? { topic } : {}) });
            },
          };
        }
        const topic = resolveReplyTopic(src, entries, true);
        return { input: (0, shared.$)("#run-input"), apply: () => setComposerReply("#run-composer", "#run-re-draft", "#run-input", { entry: src?.id || id, who, text: textOverride ?? src?.text ?? text, ...(topic ? { topic } : {}) }) };
      }
      const topic = resolveReplyTopic(e, entries, false);
      return { input: (0, shared.$)("#super-input"), apply: () => setReply({ id: e?.id || "", who, text, ...(topic ? { topic } : {}) }) };
    }
    if (th.id === "x-thread") {
      if ((0, shared.$)("#x-composer")?.hidden) return null;
      const extItem = shared.ext.find((x) => x.id === shared.extCur);
      const agentWho = extItem ? (QUOTE_AGENT_NAME[extItem.kind] || extItem.name || "Agent") : "Agent";
      const who = msgEl.classList.contains("user") ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : agentWho;
      const text = textOverride || extractMsgText(msgEl);
      if (!text.trim()) return null;
      return { input: (0, shared.$)("#x-input"), apply: () => setComposerReply("#x-composer", "#x-re-draft", "#x-input", { who, text }) };
    }
    if (th.id === "thread") {
      const v = (0, shared.find)(shared.current);
      const agentWho = v ? (QUOTE_AGENT_NAME[v.kind] || (0, shared.title)(v) || "Agent") : "Agent";
      const who = msgEl.classList.contains("user") ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : agentWho;
      const text = textOverride || extractMsgText(msgEl);
      if (!text.trim()) return null;
      return { input: (0, shared.$)("#input"), apply: () => setComposerReply("#composer", "#pane-re-draft", "#input", { who, text }) };
    }
    return null;
  }
  // Selection quotes from external and managed sessions resolve to that view's
  // own reply-composer closure. Null means the view is not writable, so the
  // caller carries the fragment to the Duomu main composer.
  function threadQuoteInfo(msgEl, text) {
    return quoteInfoFor(msgEl, text);
  }
  // A quote written straight into a pane's or external session's own reply
  // composer, without a message to anchor it (a side chat's answer).
  function quoteIntoSession(kind, quote) {
    if (kind === "pane") setComposerReply("#composer", "#pane-re-draft", "#input", quote);
    else if (kind === "ext") setComposerReply("#x-composer", "#x-re-draft", "#x-input", quote);
  }
  const chatRowMessage = (target) => target?.closest(":is(#super-thread, #run-thread) > :is(.say, .mine)")?.querySelector(":scope > .msg");
  const MSG_ACTION_IGNORE = "a, button, input, textarea, select, summary, .thumb, .msg img, .md-code-copy, .reply-opt, .reply-opt-write, .reply-write, .reply-ack, .settled-block, .settled-opts-toggle, .re, .mine-footer, .msg-acts, .run-more, .ask-card, .rich-card figcaption, .rich-visual-note, .rich-canvas [data-note]";
  const MSG_HOLD_MS = 480;
  let msgHold = null;
  const dropMsgHold = () => { if (msgHold?.t) clearTimeout(msgHold.t); if (msgHold) msgHold.t = 0; };
  document.addEventListener("pointerdown", (ev) => {
    msgHold = null;
    if (!ev.isPrimary) return;
    if (ev.pointerType === "mouse" && ev.button !== 0) return;
    const isTouch = ev.pointerType === "touch";
    // Touch targeting can snap a press in a gap to a nearby image or button.
    const target = isTouch ? document.elementFromPoint(ev.clientX, ev.clientY) : ev.target;
    const msgEl = target?.closest(":is(#super-thread, #run-thread, #thread, #x-thread) .msg")
      || (isTouch && chatRowMessage(target));
    if (!msgEl || target.closest(MSG_ACTION_IGNORE)) return;
    // On touch, yield to native text selection on actual text lines in every
    // surface; only gaps and line spacing keep the whole-message long-press.
    // Mouse keeps the main-chat wrapper rule it always had.
    const onText = isTouch
      ? shared.chatTextAt(msgEl, ev.clientX, ev.clientY)
      : target.closest(".chat-quote-body");
    if (onText) return;
    if (window.getSelection?.()?.toString().trim()) return;
    const info = quoteInfoFor(msgEl);
    if (!info) return;
    const slop = isTouch ? 10 : 6;
    const sc = msgEl.closest(".viewer, .thread");
    const holdState = msgHold = { x: ev.clientX, y: ev.clientY, slop, isTouch, sc, scrollTop: sc ? sc.scrollTop : 0, fired: false, focusInput: null, t: 0 };
    holdState.t = setTimeout(() => {
      if (msgHold !== holdState) return;
      // A browser may select a nearby word after a hold that began in a gap.
      // Any surface with an active selection now owns the gesture.
      if (window.getSelection?.()?.toString().trim()) { msgHold = null; return; }
      holdState.fired = true;
      holdState.focusInput = info.input;
      if (isTouch) window.getSelection?.()?.removeAllRanges?.();
      info.apply();
    }, MSG_HOLD_MS);
  }, true);
  document.addEventListener("pointermove", (ev) => {
    if (msgHold && !msgHold.fired && Math.hypot(ev.clientX - msgHold.x, ev.clientY - msgHold.y) > msgHold.slop) {
      dropMsgHold(); msgHold = null;
    }
  }, true);
  document.addEventListener("pointerup", () => {
    const h = msgHold;
    dropMsgHold();
    if (h?.fired) setTimeout(() => { if (msgHold === h) msgHold = null; }, 80);
  }, true);
  document.addEventListener("pointercancel", () => { dropMsgHold(); msgHold = null; }, true);
  document.addEventListener("scroll", (ev) => {
    if (msgHold && !msgHold.fired && msgHold.sc && ev.target === msgHold.sc && Math.abs(ev.target.scrollTop - msgHold.scrollTop) > 8) {
      dropMsgHold(); msgHold = null;
    }
  }, true);
  document.addEventListener("touchend", (ev) => {
    if (!msgHold?.fired) return;
    ev.preventDefault();
    focusComposerInput(msgHold.focusInput);
  }, { capture: true, passive: false });
  document.addEventListener("click", (ev) => {
    if (msgHold?.fired) {
      ev.preventDefault();
      ev.stopPropagation();
      msgHold = null;
    }
  }, true);

  function receiptSession(e) {
    const r = duomuDeliveryReceipts.active?.(e)?.r || e.receipt;
    if (!r) return "";
    const target = r.target || shared.ROUTER;
    const pane = r.pane_id || (0, shared.paneOf)(target);
    if (pane && (0, shared.find)(pane)) return "#/p/" + encodeURIComponent(pane);
    const past = target === shared.ROUTER ? (0, shared.routerHist)(e.at) : (0, shared.workerHist)(target, e.at);
    return past ? "#/h/" + encodeURIComponent(past.id) : "";
  }
  const silentAck = (e) => !!(shared.sup.quiet_chat && e.silent_ack && e.receipt?.state === "delivered");
  const receiptHTML = (e) => duomuDeliveryReceipts.line(e, shared.esc, shared.hhmm, receiptSession(e), silentAck(e));
  const receiptDialog = (0, shared.$)("#receipt-dialog");
  const receiptDetailTime = (() => {
    let fmt, fmtTz = "";
    return (at) => {
      const d = new Date(at);
      if (isNaN(d)) return "Invalid Date";
      const tz = globalThis.window?.duomuTime?.localTimeZone?.() ?? new Intl.DateTimeFormat().resolvedOptions?.()?.timeZone ?? "";
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat(undefined, {
          hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
        });
      }
      return fmt.format(d);
    };
  })();
  const receiptActions = new Set();
  function receiptDetailSignature(entry) {
    const r = duomuDeliveryReceipts.active?.(entry)?.r || entry.receipt;
    const items = (entry.failed_items || []).map((it) => `${it.trigger_id}:${it.receipt?.state || ""}:${!!it.receipt?.retry}`).join(",");
    const lang = globalThis.DuomuI18n?.getLang?.() || "";
    return `${lang}:${!!entry.model_refused}:${!!entry.removed}:${entry.trigger_id || ""}:${entry.text || ""}:${r?.state}:${r?.reason || ""}:${!!r?.submitted}:${!!r?.confirmed}:${!!r?.retry}:${silentAck(entry)}:${items}`;
  }
  function showReceiptDetail(entry) {
    receiptDialog.dataset.entry = entry.id || entry.client_id;
    receiptDialog.dataset.signature = receiptDetailSignature(entry);
    duomuDeliveryReceipts.detail(receiptDialog, entry, shared.esc, receiptDetailTime, receiptSession(entry), silentAck(entry));
  }
  function refreshReceiptDetail(entries) {
    if (!receiptDialog.open) return;
    const id = receiptDialog.dataset.entry;
    const entry = entries.find((e) => e.id === id || e.client_id === id);
    if (entry && (entry.removed || entry.receipt?.state === "removed")) {
      receiptDialog.close?.();
      return;
    }
    if (entry?.receipt && receiptDetailSignature(entry) !== receiptDialog.dataset.signature) showReceiptDetail(entry);
  }
  async function onReceiptAction(ev) {
    const b = ev.target.closest("[data-receipt-action]");
    if (!b) return;
    const { receiptAction: action, receiptId: id, receiptTrigger: triggerId = "" } = b.dataset;
    const entry = id && (0, shared.chatEntries)().find((e) => (e.id || e.client_id) === id);
    if (action === "detail" && entry) {
      showReceiptDetail(entry);
      return;
    }
    if (action === "check" && entry) {
      const href = receiptSession(entry);
      if (href) {
        if (receiptDialog.open) receiptDialog.close();
        (0, shared.followHash)(href);
      }
      return;
    }
    const actionKey = triggerId ? `${id}:${triggerId}` : id;
    if (!entry && action !== "cancel-all" || receiptActions.has(actionKey)) return;
    receiptActions.add(actionKey);
    b.disabled = true;
    try {
      if (entry && !entry.id) {
        if (action === "delete") shared.pendingSays.splice(shared.pendingSays.indexOf(entry), 1);
        else {
          const refusal = await (0, shared.submitSuperSay)(entry);
          if (refusal) throw refusal;
        }
        (0, shared.renderSide)();
        (0, shared.renderSuper)();
      } else {
        const ids = action === "cancel-all" ? shared.sup.offline_receipts.map((r) => r.entry_id) : [id];
        const body = { action: action === "cancel-all" ? "cancel" : action, ids };
        if (triggerId && (action === "retry" || action === "resend")) body.trigger_id = triggerId;
        const res = await (0, shared.api)("/api/super/receipts", { body });
        const changed = new Map((res.receipts || []).map((r) => [r.entry_id, r]));
        (0, shared.updateHistoricalEntries)((e) => {
          const receipt = changed.get(e.id);
          if (!receipt) return e;
          if ((action === "retry" || action === "resend") && receipt.trigger_id &&
              !(0, shared.receiptAttemptIsNewer)(receipt, e)) return e;
          return { ...e, trigger_id: receipt.trigger_id || e.trigger_id, receipt };
        });
        (0, shared.renderSuper)();
      }
      if (receiptDialog.open) receiptDialog.close();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      b.disabled = false;
      receiptActions.delete(actionKey);
    }
  }
  for (const parent of [(0, shared.$)("#super-thread"), (0, shared.$)("#run-thread"), (0, shared.$)("#receipt-banner"), receiptDialog]) {
    parent?.addEventListener("click", onReceiptAction);
  }
  receiptDialog.addEventListener("click", (ev) => { if (ev.target === receiptDialog) receiptDialog.close(); });

});
