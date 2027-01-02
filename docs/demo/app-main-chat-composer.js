duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get sendSuper() { return sendSuper; },
    get submitSuperSay() { return submitSuperSay; },
    get handOffOnce() { return handOffOnce; },
    get optBusy() { return optBusy; },
    get optWrite() { return optWrite; }, set optWrite(value) { optWrite = value; },
    get replaceThreadPreservingOptWrite() { return replaceThreadPreservingOptWrite; },
  };

  async function submitSuperSay(mine, renderOptions) {
    const typing = typeof shared.superTyping !== "undefined" ? shared.superTyping : null;
    mine.client_id ||= newClientID();
    mine.pending = true;
    // An earlier try without an answer may have arrived, whatever comes of this one.
    const unanswered = mine.receipt?.state === "unknown";
    let refusal = null;
    mine.receipt = { state: "sending" };
    const drawn = mine._drawnText === mine.text;
    delete mine._drawnText;
    if (!drawn) (0, shared.renderSuper)(renderOptions);
    try {
      const r = await (0, shared.api)("/api/super/say", {
        body: {
          ...mine.body,
          text: mine.text,
          client_id: mine.client_id,
          ...(typing ? { tab_id: typing.tabId } : {}),
          ...(typing && !mine.body.pick && typing.isUploading() ? { uploading: true } : {}),
        },
        signal: AbortSignal.timeout(60_000),
      });
      mine.id = r.entry;
      if (typeof r.text === "string") mine.text = r.text;
      if (r.topic) mine.topic = r.topic;
      mine.receipt = { state: "queued", received: new Date().toISOString() };
      if (mine._flashOnAck && mine.id) {
        mine._flashOnAck = false;
        if (typeof shared.flashEntry !== "undefined") shared.flashEntry = { id: mine.id, until: Date.now() + 1600 };
      }
    } catch (err) {
      mine.pending = false;
      const rawMsg = typeof err.message === "string" ? err.message.trim() : "";
      const decision = err.data?.decision;
      const settledId = mine.re?.entry || decision?.id || "";
      const isSettledMsg = rawMsg === "已经处理过了" || rawMsg === "这条确认已经处理";
      const quotedEntry = err.status === 409 && settledId && !decision && isSettledMsg
        ? ((typeof shared.chatEntries === "function" ? (0, shared.chatEntries)() : []).find((x) => x?.id === settledId)
          || (typeof shared.topicReaderEntries !== "undefined" && Array.isArray(shared.topicReaderEntries) ? shared.topicReaderEntries : []).find((x) => x?.id === settledId))
        : null;
      const isQuotedOptionCard = !!(quotedEntry && Array.isArray(quotedEntry.options) && quotedEntry.options.some((o) => typeof o === "string" && o.trim()));
      const isDecisionConflict = err.status === 409 && settledId && (
        decision ? ["done", "gone", "expired"].includes(decision.status) : isQuotedOptionCard
      );
      if (isDecisionConflict) {
        const idx = shared.pendingSays.indexOf(mine);
        if (idx >= 0) shared.pendingSays.splice(idx, 1);
        if (typeof shared.optSettledLocal !== "undefined" && shared.optSettledLocal?.set) {
          shared.optSettledLocal.set(settledId, decision || { id: settledId, status: "done" });
        }
        const localizedMsg = rawMsg
          ? (typeof globalThis.DuomuI18n?.localizeServerText === "function"
            ? globalThis.DuomuI18n.localizeServerText(rawMsg)
            : (isSettledMsg ? (globalThis.DuomuI18n?.t?.("dec.alreadySettled") ?? rawMsg) : rawMsg))
          : (globalThis.DuomuI18n?.t?.("dec.alreadySettled") ?? globalThis.DuomuI18n?.t?.("dec.done") ?? "已经处理过了");
        mine.receipt = { state: "conflict", reason: localizedMsg, finished: new Date().toISOString() };
        if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCardSettled?.(settledId);
        if (typeof shared.toast === "function") (0, shared.toast)(localizedMsg, "attn");
      } else {
        if (err.code === "ha_fenced") refusal = err; // turned away before anything was read
        const rejected = err.status >= 400 && err.status < 500 || err.code === "queue_write_failed" || (refusal && !unanswered);
        const localizedErr = typeof globalThis.DuomuI18n?.localizeServerText === "function" ? globalThis.DuomuI18n.localizeServerText(err.message) : err.message;
        mine.receipt = {
          state: rejected ? "failed" : "unknown", retry: true,
          reason: err.code === "queue_write_failed" ? (globalThis.DuomuI18n?.t("chat.errSave") ?? "Hub 没能保存这条消息") : rejected || refusal ? localizedErr : (globalThis.DuomuI18n?.t("chat.errNoAck") ?? "没有收到 Hub 的确认"),
          finished: new Date().toISOString(),
        };
      }
    }
    (0, shared.renderSide)();
    (0, shared.renderSuper)(renderOptions);
    if (mine.id && typeof shared.flashEntry !== "undefined" && shared.flashEntry?.id === mine.id && shared.flashEntry.until > Date.now()) {
      const hit = document.querySelector?.(`#super-thread .msg[data-id="${CSS.escape(mine.id)}"]`);
      if (hit && typeof shared.replayClass === "function") (0, shared.replayClass)(hit, "flash");
    }
    return refusal;
  }

  function newClientID() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
  }

  // Hands Duomu the message compose() makes for `from`, a place with a box of its own.
  // `content` is what the box holds: its words, its files, and a number that every edit
  // and every return to it changes. A try without an answer may have arrived, so while
  // content stays, the next try keeps its client_id, with the message made anew. When the
  // hub had it already, this says so and returns false: the click after that is a new one.
  const unansweredHandoffs = new Map();
  async function handOffOnce(from, content, compose, opts) {
    let say = unansweredHandoffs.get(from);
    if (say && (say.content.length !== content.length || say.content.some((part, i) => part !== content[i]))) {
      unansweredHandoffs.delete(from);
      say = null;
    }
    const text = await compose();
    say ||= { content, client_id: newClientID() };
    let ack;
    try {
      ack = await (0, shared.api)("/api/super/say", { ...opts, body: { text, client_id: say.client_id } });
    } catch (err) {
      const refused = err.status >= 400 && err.status < 500 && err.status !== 408;
      if (!refused) unansweredHandoffs.set(from, say); // an earlier try stays, whatever comes of this one
      throw err;
    }
    unansweredHandoffs.delete(from);
    if (!ack?.replayed) return true;
    (0, shared.toast)(globalThis.DuomuI18n?.t("inbox.alreadySent") ?? "上次已送到，没有重发");
    return false;
  }

  async function sendSuper(text, re, ready = text, restore = null, opts = {}) {
    const typing = typeof shared.superTyping !== "undefined" ? shared.superTyping : null;
    const withMentions = opts?.mentions === true;
    const mentionReady = withMentions && text.includes("@") && typeof shared.prepareMentionRefs === "function" ? (0, shared.prepareMentionRefs)(text) : null;
    const isPick = typeof opts === "boolean" ? opts : !!opts?.pick;
    const answer = typeof opts === "object" && opts !== null ? !!opts.answer : false;
    const explicitTopic = typeof opts === "object" && opts !== null ? (opts.topic || "") : "";
    const clearCrossTopic = typeof opts === "object" && opts !== null ? !!opts.clearCrossTopic : false;
    typing?.beforeSend(isPick);
    // The hub fills its defaults in.
    const t = (0, shared.targetNow)(), p = shared.target || {};
    const { model } = (0, shared.modelNow)(t);
    const asAnswer = !!(answer && re?.entry);
    const chatQuoteIds = !re?.topic ? (globalThis.duomuTopics?.chatQuoteEntryIDs?.(text) || []) : [];
    const needEntries = (re?.entry && !re?.topic) || chatQuoteIds.length > 0;
    const entries = needEntries && typeof shared.chatEntries === "function" ? (0, shared.chatEntries)() : [];
    const effTopics = entries.length ? globalThis.duomuTopics?.effectiveTopics?.(entries) : null;
    const entryTopic = (id) => {
      if (!id) return "";
      const hit = entries.find((x) => x.id === id);
      return hit ? (hit.topic || effTopics?.get(hit) || "") : "";
    };
    const reTopic = re?.topic || (re?.entry ? entryTopic(re.entry) : "");
    let quoteTopic = "";
    if (!reTopic && chatQuoteIds.length) {
      for (const qid of chatQuoteIds) {
        const qt = entryTopic(qid);
        if (!qt) continue;
        if (!quoteTopic) quoteTopic = qt;
        else if (quoteTopic !== qt) { quoteTopic = ""; break; }
      }
    }
    const topic = reTopic || quoteTopic || explicitTopic || "";
    const body = { re: re?.entry || "",
      ...(topic ? { topic } : {}),
      ...(asAnswer ? { answer: true } : {}),
      ...(isPick ? { pick: true } : {}),
      machine: "machine" in p ? (t.machine || "local") : "",
      kind: "kind" in p ? t.kind : "",
      model: "model" in p || "kind" in p ? model : "",
      effort: p.effort || "",
      ...("alias" in p || "kind" in p ? { alias: t.alias || "" } : {}) };
    const curFilter = typeof shared.topicFilter !== "undefined" ? shared.topicFilter : "";
    const crossCleared = !!(clearCrossTopic && curFilter && topic !== curFilter);
    if (crossCleared && typeof shared.clearTopicFilter === "function") shared.clearTopicFilter({ render: false });
    const quoteWithoutEntry = !!(re?.text && !re.entry);
    if (quoteWithoutEntry) {
      const addQuote = (value) => (0, shared.withQuotePrefix)(value, re);
      text = addQuote(text);
      ready = Promise.resolve(ready).then(addQuote);
    }
    const mine = { id: "", client_id: newClientID(), role: "user", text, at: new Date().toISOString(), pending: true, re: quoteWithoutEntry ? null : re, ...(topic ? { topic } : {}), ...(asAnswer ? { answer: true } : {}), ...(crossCleared ? { _flashOnAck: true } : {}), body, receipt: { state: "sending" } };
    if (!restore && shared.view === "collie") {
      const sc = (0, shared.viewScroller)("collie");
      const offBottom = !(0, shared.superAtBottom)(sc);
      if (offBottom) (0, shared.rememberSuperJumpBack)(sc);
      // Sending while unread rows stay above the fold: scroll down to confirm
      // delivery but keep the waterline, with a jump back to the first unread.
      if (offBottom && !shared.superRead.skippedUnread) {
        const water = shared.superRead.waterline((0, shared.chatEntries)());
        if (water.unread > 0) shared.superRead.holdSkipped(water.firstUnread, water.firstUnread);
      }
      if (typeof shared.unreadLoadPending !== "undefined") shared.unreadLoadPending = false;
      shared.jumpSeq++;
      shared.readPlacement++;
      shared.flashEntry = { id: "", until: 0 };
    }
    shared.pendingSays.push(mine);
    (0, shared.renderSide)();
    (0, shared.renderSuper)(restore ? { force: true, restore } : { force: true, scrollBottom: true });
    mine._drawnText = mine.text; // submitting it unchanged needs no second draw
    if (!restore) (0, shared.markSuperRead)();
    const takeBack = () => {
      const at = shared.pendingSays.indexOf(mine);
      if (at >= 0) shared.pendingSays.splice(at, 1);
      (0, shared.renderSide)();
      (0, shared.renderSuper)();
      typing?.afterAbort(isPick);
    };
    try {
      if (mentionReady) {
        const [message, mentions] = await Promise.all([ready, mentionReady]);
        mine.text = message;
        if (mentions.length) mine.body.mentions = mentions;
      } else {
        mine.text = await ready;
      }
    } catch (err) {
      takeBack();
      throw err;
    }
    typing?.beforeSubmit(isPick);
    const refusal = await submitSuperSay(mine, restore ? { restore } : undefined);
    // For sure not sent: the caller puts it back where it was written. Where it
    // cannot, the bubble stays as not sent, to go out again to its own topic.
    if (refusal) {
      refusal.kept = opts?.takesBack?.() === false;
      if (!refusal.kept) { takeBack(); throw refusal; }
    }
    typing?.afterSend(isPick);
    if (refusal) throw refusal;
    if (!restore) (0, shared.markSuperRead)();
    return mine;
  }

  // Per-entry in-flight option lock shared across #super-thread, #run-thread and DOM redraws.
  const optBusy = new Set();
  function syncOptBusyDOM(id, busy, fallbackGrp = null) {
    const groups = new Set();
    if (fallbackGrp && fallbackGrp.isConnected) groups.add(fallbackGrp);
    if (id && typeof document !== "undefined" && typeof document.querySelectorAll === "function") {
      const escId = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(id) : String(id).replace(/["\\]/g, "\\$&");
      for (const el of document.querySelectorAll(`#super-thread .reply-opts[data-entry="${escId}"], #run-thread .reply-opts[data-entry="${escId}"]`)) {
        groups.add(el);
      }
    }
    for (const el of groups) {
      if (busy) el.dataset.busy = "1";
      else delete el.dataset.busy;
      el.querySelectorAll("button").forEach((x) => { x.disabled = busy; });
    }
  }

  let optWrite = null;
  // Set while a draft-open waits for its auto-pick cancel, so a second click cannot race it.
  let optWriteOpening = false;
  function replaceThreadPreservingOptWrite(box, html, scope) {
    const focusedRow = document.activeElement?.closest(".reply-defer")?.closest(".say");
    window.duomuRichText.replaceThread(box, html, focusedRow?.parentElement === box ? {
      row: focusedRow, patch: shared.patchFocusedPinRow,
    } : null);
    if (typeof shared.syncExpandedMsgActs === "function") (0, shared.syncExpandedMsgActs)(box);
    if (typeof shared.optCompose !== "undefined") shared.optCompose?.syncAfterRender?.(scope);
  }

  async function onReplyOpt(ev) {
    const scope = ev.currentTarget?.id === "run-thread" ? "run" : "main";
    const toggle = ev.target.closest(".settled-opts-toggle[data-settled-toggle]");
    if (toggle) {
      ev.preventDefault();
      const id = toggle.dataset.settledToggle;
      const open = typeof shared.toggleSettledTray === "function" ? (0, shared.toggleSettledTray)(id, scope) : !toggle.closest(".settled-block")?.classList.contains("is-open");
      const block = toggle.closest(".settled-block");
      if (block) {
        block.classList.toggle("is-open", open);
        const wrap = block.querySelector(".settled-tray-wrap");
        if (wrap) wrap.setAttribute("aria-hidden", String(!open));
      }
      toggle.setAttribute("aria-expanded", String(open));
      const label = toggle.querySelector("span");
      if (label) {
        label.textContent = open
          ? (globalThis.DuomuI18n?.t("chat.settledHideOpts") ?? "收起备选")
          : (globalThis.DuomuI18n?.t("chat.settledShowOpts") ?? "查看全部选项");
      }
      return;
    }
    const defer = ev.target.closest("[data-defer-pending], [data-resume-pending]");
    if (defer) {
      const deferId = defer.dataset.deferPending || defer.dataset.resumePending;
      if (deferId && optBusy.has(deferId)) return;
      ev.preventDefault(); ev.stopPropagation(); await (0, shared.deferPending)(defer); return;
    }
    const dismiss = ev.target.closest(".reply-dismiss[data-reply-dismiss]");
    if (dismiss) {
      const disId = dismiss.dataset.replyDismiss;
      if (disId && optBusy.has(disId)) return;
      ev.preventDefault(); await (0, shared.dismissReplyReminder)(disId, scope); return;
    }
    const ack = ev.target.closest(".reply-ack[data-ack]");
    if (ack) {
      const ackId = ack.dataset.ack;
      if (ackId && optBusy.has(ackId)) return;
      ev.preventDefault(); (0, shared.dismissPending)(ackId); return;
    }
    const writeBtn = ev.target.closest("[data-opt-write]");
    if (writeBtn) {
      ev.preventDefault();
      const id = writeBtn.dataset.optWrite;
      if (optWrite?.sending || optWriteOpening || (id && optBusy.has(id))) return;
      // Cancel the countdown before the box opens: the Hub must not auto-fire while the user types.
      // A cancel that failed, or a card the Hub already settled, keeps the box shut.
      optWriteOpening = true;
      try {
        if (typeof shared.cancelAutoPickOnDraft === "function" && !(await (0, shared.cancelAutoPickOnDraft)(id))) return;
      } finally {
        optWriteOpening = false;
      }
      if (id && optBusy.has(id)) return;
      if (typeof shared.optCompose !== "undefined" && shared.optCompose?.link) { shared.optCompose.link(id, scope); return; }
      optWrite = optWrite?.entry === id && optWrite?.scope === scope ? null : { entry: id, scope, sending: false };
      (0, shared.renderSuper)({ force: true, preserve: true });
      return;
    }
    const b = ev.target.closest(".reply-opt[data-opt]");
    if (!b) return;
    const grp = b.closest(".reply-opts[data-entry]");
    const id = grp?.dataset.entry || "";
    if (!grp || grp.dataset.busy || (id && optBusy.has(id))) return;
    if (id) optBusy.add(id);
    syncOptBusyDOM(id, true, grp);
    const text = b.dataset.opt, delegate = !!b.dataset.delegate;
    if (typeof shared.optCompose !== "undefined") {
      shared.optCompose?.resetCollapsePad?.();
      shared.optCompose?.unlinkIfEntry?.(id, "preset");
    } else if (optWrite?.entry === id) optWrite = null;
    const sc = (0, shared.viewScroller)("collie");
    const restore = scope === "main" && shared.view === "collie" && !(0, shared.superAtBottom)(sc) ? {
      ...(0, shared.captureDuomuAnchor)(sc), scrollTop: sc.scrollTop, atBottom: false,
    } : null;
    if (restore) shared.readPlacement++;
    if ((0, shared.superDraft)().reply?.entry === id) (0, shared.setReply)(null);
    const e = (0, shared.chatEntries)().find((x) => x.id === id)
      || (scope === "run" && typeof shared.topicReaderEntries !== "undefined" ? shared.topicReaderEntries : []).find((x) => x.id === id);
    const optTopic = e?.topic || (scope === "run" && typeof shared.topicReaderName !== "undefined" ? shared.topicReaderName : "") || "";
    if (typeof shared.markJustSettled === "function") (0, shared.markJustSettled)(id);
    let sent = null;
    try {
      sent = await sendSuper(text, { entry: e ? e.id : id, who: "Duomu", text: e ? e.text : "", ...(optTopic ? { topic: optTopic } : {}) }, text, restore, { answer: delegate, pick: true });
      if (sent?.receipt?.state === "queued" && typeof shared.optCompose !== "undefined") {
        shared.optCompose?.onCardSettled?.(id);
      }
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      if (id) optBusy.delete(id);
      const keepLocked = sent?.receipt?.state === "queued" || sent?.receipt?.state === "unknown" || sent?.receipt?.state === "conflict";
      if (!keepLocked) syncOptBusyDOM(id, false, grp);
    }
  }
  (0, shared.$)("#super-thread").addEventListener("click", onReplyOpt);
  (0, shared.$)("#run-thread").addEventListener("click", onReplyOpt);

  (0, shared.$)("#pending-wrap").addEventListener("click", (ev) => {
    const defer = ev.target.closest("[data-defer-pending], [data-resume-pending]");
    if (defer) { ev.preventDefault(); ev.stopPropagation(); void shared.deferPending(defer); return; }
    if (ev.target.closest("[data-clear-all]")) { ev.preventDefault(); ev.stopPropagation(); if (typeof shared.openClearPendingSheet === "function") (0, shared.openClearPendingSheet)(); return; }
    const dis = ev.target.closest("[data-dismiss]");
    if (dis) { ev.preventDefault(); ev.stopPropagation(); (0, shared.dismissPending)(dis.dataset.dismiss); return; }
    const unpin = ev.target.closest("[data-unpin]");
    if (unpin) {
      ev.preventDefault(); ev.stopPropagation();
      if (typeof shared.leaderPinIntent === "function") void shared.leaderPinIntent(unpin.dataset.unpin, false);
      else (0, shared.togglePin)(unpin.dataset.unpin, false);
      return;
    }
    if (ev.target.closest("[data-toggle-pending]")) { ev.preventDefault(); shared.pendingOpen = !shared.pendingOpen; (0, shared.renderPendingBar)(); return; }
    const go = ev.target.closest("[data-goto-pending]");
    if (go) { ev.preventDefault(); (0, shared.jumpToEntry)(go.dataset.gotoPending); return; }
    const reply = ev.target.closest("a[data-goto-reply]");
    if (reply && !ev.ctrlKey && !ev.metaKey && !ev.shiftKey && !ev.altKey) {
      ev.preventDefault();
      shared.pendingOpen = false;
      (0, shared.renderPendingBar)();
      (0, shared.followHash)(reply.hash);
    }
  });
  document.addEventListener("click", (ev) => {
    if (shared.pendingOpen && !ev.composedPath().includes((0, shared.$)("#pending-wrap"))) { shared.pendingOpen = false; (0, shared.renderPendingBar)(); }
  });
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && !ev.defaultPrevented && shared.pendingOpen && !document.querySelector("dialog[open]")) {
      ev.preventDefault();
      shared.pendingOpen = false;
      (0, shared.renderPendingBar)();
      (0, shared.$)("#pending-bar")?.querySelector?.("[data-toggle-pending]")?.focus?.({ preventScroll: true });
    }
  });

  const clearSheet = (0, shared.$)("#clear-pending-sheet");
  if (clearSheet) {
    clearSheet.addEventListener("click", (ev) => {
      if (ev.target === clearSheet || ev.target.closest("#clear-pending-close") || ev.target.closest("#clear-pending-cancel")) {
        (0, shared.closeClearPendingSheet)();
        return;
      }
      if (ev.target.closest("#clear-pending-confirm")) {
        (0, shared.confirmClearPending)();
      }
    });
    clearSheet.addEventListener("change", (ev) => {
      const itemCb = ev.target.closest("input[data-clear-item]");
      if (itemCb) { (0, shared.toggleClearSheetItem)(itemCb.dataset.clearItem, itemCb.checked); return; }
      const grpCb = ev.target.closest("input[data-clear-group]");
      if (grpCb) { (0, shared.toggleClearSheetGroup)(grpCb.dataset.clearGroup, grpCb.checked); }
    });
  }

  (0, shared.$$)(".composer-editor textarea").forEach(shared.bindComposerLinkPreview);
  if (typeof shared.bindMention === "function") (0, shared.bindMention)((0, shared.$)("#super-input"));
  (0, shared.bindComposer)((0, shared.$)("#super-composer"), (0, shared.$)("#super-input"), async (draft, ready, owner, hasFiles, hasPastes, rawText, includeReply = true, restores = true) => {
    if (typeof shared.optCompose !== "undefined") shared.optCompose?.resetCollapsePad?.();
    const re = includeReply ? owner.reply : null;
    if (includeReply) {
      owner.reply = null;
      shared.drawReply(owner);
    }
    try {
      const topicNow = () => (typeof shared.topicFilter !== "undefined" ? shared.topicFilter : "");
      const sending = sendSuper(draft, re, ready, null, {
        topic: topicNow(), clearCrossTopic: true, mentions: true,
        takesBack: () => restores && !owner.reply && topicNow() === sentIn,
      });
      const sentIn = topicNow(); // the send itself may have left the topic
      const sent = await sending;
      // Only prompts the hub actually accepted enter the history; a rejected
      // send restores the draft instead.
      if (sent?.receipt?.state === "queued") shared.promptHistory?.record(rawText);
      if (hasPastes && sent?.receipt?.state === "failed" && re) {
        owner.reply ||= re;
        if ((0, shared.superDraft)() === owner) shared.drawReply(owner);
      }
      return sent;
    } catch (err) {
      if (err.kept) throw err;
      owner.reply ||= re;
      if ((0, shared.superDraft)() === owner) shared.drawReply(owner);
      throw err;
    }
  }, () => shared.sup?.router?.machine || "", null, () => { if (typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) return null; const t = (0, shared.targetNow)(); return (0, shared.slashCtx)(t.machine, t.kind, "", false); }, undefined, shared.drawReply);

});
