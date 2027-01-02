duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get optCompose() { return optCompose; },
  };

  const STORAGE_KEY = "duomu.optComposeDrafts.v1";
  const QUOTES_STORAGE_KEY = "duomu.optComposeQuotes.v1";
  const tx = (key, zh) => globalThis.DuomuI18n?.t(key) ?? zh;
  const txf = (key, zh, vars) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(key, vars, zh)
    : String(zh).replace(/\{(\w+)\}/g, (_, k) => vars?.[k] ?? "");
  const drafts = new Map();
  const optDrafts = new Map();
  const cursors = new Map();
  let suspendedSearch = null;
  let collapsePadPx = 0;
  let suppressPinUntil = 0;
  let composingIME = false;
  let downInfo = null;
  const scopeEpoch = { main: 0, run: 0 };

  function ensureOptDraft(entryId) {
    if (!entryId) return null;
    let d = optDrafts.get(entryId);
    if (!d) {
      d = { entry: entryId, _isOpt: true, files: [], quotes: [], machine: "", hub: null };
      optDrafts.set(entryId, d);
    }
    return d;
  }

  function loadDrafts() {
    try {
      const raw = window.sessionStorage?.getItem(STORAGE_KEY);
      if (raw) {
        const obj = JSON.parse(raw);
        if (obj && typeof obj === "object") {
          for (const [k, v] of Object.entries(obj)) {
            if (typeof v === "string" && v.trim()) drafts.set(k, v);
          }
        }
      }
      const rawQuotes = window.sessionStorage?.getItem(QUOTES_STORAGE_KEY);
      if (rawQuotes) {
        const qObj = JSON.parse(rawQuotes);
        if (qObj && typeof qObj === "object") {
          for (const [k, list] of Object.entries(qObj)) {
            if (Array.isArray(list) && list.length) {
              const valid = list.filter((q) => q && typeof q === "object" && typeof q.text === "string");
              if (valid.length) ensureOptDraft(k).quotes = valid;
            }
          }
        }
      }
    } catch {}
  }

  function persistDrafts() {
    try {
      const obj = {};
      for (const [k, v] of drafts) {
        if (typeof v === "string" && v.trim()) obj[k] = v;
      }
      if (Object.keys(obj).length) window.sessionStorage?.setItem(STORAGE_KEY, JSON.stringify(obj));
      else window.sessionStorage?.removeItem(STORAGE_KEY);
    } catch {}
  }

  function persistQuotes() {
    try {
      const obj = {};
      for (const [k, d] of optDrafts) {
        if (d.quotes?.length) obj[k] = d.quotes.map((q) => ({ ...q }));
      }
      if (Object.keys(obj).length) window.sessionStorage?.setItem(QUOTES_STORAGE_KEY, JSON.stringify(obj));
      else window.sessionStorage?.removeItem(QUOTES_STORAGE_KEY);
    } catch {}
  }

  function releaseFilesList(files) {
    if (!Array.isArray(files) || !files.length) return;
    const fn = scopeEls("main").form?._releaseOptFiles || scopeEls("run").form?._releaseOptFiles;
    if (fn) fn(files);
  }

  function deleteOptDraft(entryId, { releaseFiles = true } = {}) {
    if (!entryId) return false;
    const hadText = drafts.delete(entryId);
    const d = optDrafts.get(entryId);
    const hadQuotes = !!d?.quotes?.length;
    const hadFiles = !!d?.files?.length;
    if (d) {
      if (releaseFiles && hadFiles) releaseFilesList(d.files);
      optDrafts.delete(entryId);
    }
    const hadCursor = cursors.delete(entryId);
    if (hadText) persistDrafts();
    if (hadQuotes) {
      persistQuotes();
      (0, shared.drawFeedback)?.();
    }
    return hadText || hadQuotes || hadFiles || hadCursor;
  }

  function hasDraftContent(entryId, rawText) {
    if (String(rawText || "").trim()) return true;
    const d = optDrafts.get(entryId);
    return !!(d && (d.files.length || d.quotes.length));
  }

  function draftSummaryOf(id) {
    if (!id) return "";
    const text = drafts.get(id);
    if (typeof text === "string" && text.trim()) return text;
    const d = optDrafts.get(id);
    if (!d) return "";
    const parts = [];
    if (d.quotes.length) parts.push(txf("qt.count", "{n} 段引用", { n: d.quotes.length }));
    if (d.files.length) parts.push(txf("chat.optDraftFiles", "{n} 个附件", { n: d.files.length }));
    return parts.join(" · ");
  }

  loadDrafts();

  function scopeEls(scope) {
    const run = scope === "run";
    const form = (0, shared.$)(run ? "#run-composer" : "#super-composer");
    const thread = (0, shared.$)(run ? "#run-thread" : "#super-thread");
    const p = run ? "#run-opt-link-" : "#opt-link-";
    return {
      scope: run ? "run" : "main",
      form,
      cbox: form?.querySelector?.(".cbox") || null,
      input: (0, shared.$)(run ? "#run-input" : "#super-input"),
      bar: (0, shared.$)(p + "bar"),
      target: (0, shared.$)(p + "target"),
      text: (0, shared.$)(p + "text"),
      close: (0, shared.$)(p + "close"),
      send: form?.querySelector?.(".send") || null,
      thread,
      scroller: run ? (0, shared.$)("#run-body") : (thread?.parentElement || null),
      pad: run ? null : (0, shared.$)("#thread-collapse-pad"),
    };
  }

  function entryQuote(entryId, scope) {
    const entries = typeof shared.chatEntries === "function" ? shared.chatEntries() : [];
    const reader = scope === "run" && typeof shared.topicReaderEntries !== "undefined" ? shared.topicReaderEntries : [];
    const e = entries.find((x) => x.id === entryId) || reader.find((x) => x.id === entryId);
    const topic = e?.topic || (scope === "run" && typeof shared.topicReaderName !== "undefined" ? shared.topicReaderName : "") || "";
    const raw = e?.text || "";
    const summary = typeof shared.plainLine === "function" ? shared.plainLine(raw) : raw.replace(/\s+/g, " ").trim();
    return {
      entry: e ? e.id : entryId,
      who: "Duomu",
      text: raw,
      summary: summary || raw,
      ...(topic ? { topic } : {}),
    };
  }

  function setCollapsePad(px) {
    const pad = (0, shared.$)("#thread-collapse-pad");
    collapsePadPx = Math.max(0, Math.ceil(px || 0));
    if (pad) pad.style.height = collapsePadPx + "px";
  }

  function syncComposerUI(scope) {
    const els = scopeEls(scope);
    if (!els.form || !els.input) return;
    const cur = shared.optWrite?.scope === scope ? shared.optWrite : null;
    els.cbox?.classList.toggle("linked", !!cur);
    if (els.bar) els.bar.hidden = !cur;
    if (cur) {
      if (els.text) els.text.textContent = cur.summary || cur.text || "";
      const hasQuotes = !!optDrafts.get(cur.entry)?.quotes?.length;
      if (!hasQuotes) els.input.placeholder = tx("chat.writePlaceholder", "回复这条…");
      els.input.setAttribute("aria-label", tx("chat.writeOwn", "自己写"));
      if (els.send) els.send.disabled = !!cur.sending || !hasDraftContent(cur.entry, els.input.value);
    } else {
      if (scope !== "run" || !(typeof shared.syncTopicReaderPlaceholder === "function" && shared.syncTopicReaderPlaceholder())) {
        els.input.placeholder = scope === "run" ? tx("collie.replyPlaceholder", "回复…") : tx("collie.composerPlaceholder", "告诉 Duomu 你要做什么…");
      }
      els.input.removeAttribute("aria-label");
      if (els.send) els.send.disabled = false;
    }
    if (scope === "main" && typeof shared.syncComposerTopic === "function") shared.syncComposerTopic();
  }

  function saveLinkedDraft() {
    const cur = shared.optWrite;
    if (!cur) return;
    const { input } = scopeEls(cur.scope);
    if (!input) return;
    const val = input.value;
    if (val.trim()) drafts.set(cur.entry, val);
    else drafts.delete(cur.entry);
    try { cursors.set(cur.entry, [input.selectionStart, input.selectionEnd]); } catch {}
    persistDrafts();
  }

  function focusInput(input, entryId) {
    if (!input) return;
    input.focus({ preventScroll: true });
    const saved = entryId ? cursors.get(entryId) : null;
    const len = input.value.length;
    try {
      if (saved) input.setSelectionRange(Math.min(saved[0], len), Math.min(saved[1], len));
      else input.setSelectionRange(len, len);
    } catch {}
  }

  function ensureCardVisible(entryId, scope) {
    if (scope === "main") {
      shared.mainChatScroll?.requestReveal(entryId);
      return !!shared.mainChatScroll;
    }
    const { thread, scroller } = scopeEls(scope);
    if (!thread || !scroller || scroller.clientHeight <= 0) return false;
    const msg = thread.querySelector(`.msg[data-id="${CSS.escape(entryId)}"]`);
    if (!msg) return false;
    const stem = msg.querySelector(".chat-quote-body") || msg;
    const vRect = scroller.getBoundingClientRect();
    const rRect = msg.getBoundingClientRect();
    const mRect = stem.getBoundingClientRect();
    const pad = 10;
    let delta = 0;
    if (rRect.height > vRect.height - pad * 2 || mRect.top < vRect.top + pad) {
      delta = mRect.top - (vRect.top + pad);
    } else if (rRect.bottom > vRect.bottom - pad) {
      const wantDown = rRect.bottom - (vRect.bottom - pad);
      const maxDown = Math.max(0, mRect.top - (vRect.top + pad));
      delta = Math.min(wantDown, maxDown);
    }
    if (Math.abs(delta) > 0.5) scroller.scrollTop = Math.max(0, scroller.scrollTop + delta);
    return true;
  }

  function link(entryId, rawScope = "main") {
    if (!entryId || shared.optWrite?.sending) return;
    const scope = rawScope === "run" && !(0, shared.$)("#run-composer")?.hidden ? "run" : "main";
    if (shared.optWrite?.entry === entryId && shared.optWrite?.scope === scope) {
      if (scope === "main" && typeof shared.focusRead !== "undefined" && shared.focusRead?.active) {
        const els = scopeEls(scope);
        shared.focusRead.exit({ reason: "opt-write", focus: false });
        if (els.input) focusInput(els.input, entryId);
        ensureCardVisible(entryId, scope);
        return;
      }
      unlink("toggle");
      return;
    }
    const prev = shared.optWrite;
    if (prev) {
      saveLinkedDraft();
      if (prev.scope !== scope) {
        unlink("switch", { restoreSearch: true, rerender: false, preserveScroll: false, skipSave: true });
      }
    }
    const els = scopeEls(scope);
    if (!els.form || !els.input) return;
    if (!prev || prev.scope !== scope) {
      els.form._selectDraft?.();
      els.form._saveDraft?.();
      (0, shared.closeAttach)?.();
      if (scope === "main") {
        shared.pendingOpen = false;
        setCollapsePad(0);
        const snap = (0, shared.suspendSuperSearch)?.();
        if (snap) suspendedSearch = snap;
      }
    }
    scopeEpoch[scope]++;
    const quote = entryQuote(entryId, scope);
    ensureOptDraft(entryId);
    shared.optWrite = { ...quote, scope, sending: false };
    els.input.value = drafts.get(entryId) || "";
    if (scope === "main" && typeof shared.focusRead !== "undefined") shared.focusRead?.exit?.({ reason: "opt-write", focus: false });
    syncComposerUI(scope);
    els.form._syncOptDraft?.();
    (0, shared.drawFeedback)?.();
    (0, shared.grow)?.(els.input);
    els.input._slashPrefetch?.();
    (0, shared.renderSuper)?.({ force: true, preserve: true });
    focusInput(els.input, entryId);
    ensureCardVisible(entryId, scope);
    (0, shared.updateSuperJump)?.();
  }

  function unlink(reason = "close", { restoreSearch = true, rerender = true, preserveScroll = true, skipSave = false } = {}) {
    const prev = shared.optWrite;
    if (!prev) return;
    const els = scopeEls(prev.scope);
    if (!skipSave) saveLinkedDraft();

    const sc = prev.scope === "main" ? els.scroller : null;
    const hasSc = !!(sc && sc.clientHeight > 0);
    const lockScroll = !!(preserveScroll && hasSc);
    const prevTop = hasSc ? sc.scrollTop : 0;
    // Container top edge before any mutation: restoring the suspended search
    // bar pushes the viewer downward, which is a geometric shift distinct
    // from a scrollTop change.
    const prevScTop = hasSc ? sc.getBoundingClientRect().top : 0;
    const prevSnap = lockScroll ? shared.mainChatScroll?.captureSnapshot?.() : null;

    (0, shared.closeAttach)?.();
    shared.optWrite = null;
    syncComposerUI(prev.scope);
    if (els.form?._redrawNormalDraft) els.form._redrawNormalDraft();
    else if (els.input) { els.input.value = ""; (0, shared.grow)?.(els.input); }
    (0, shared.drawFeedback)?.();

    let restoredSearch = false;
    if (prev.scope === "main") {
      const snap = suspendedSearch;
      suspendedSearch = null;
      if (restoreSearch && snap) { (0, shared.restoreSuperSearch)?.(snap); restoredSearch = true; }
    }

    if (rerender) (0, shared.renderSuper)?.({ force: true, preserve: true });

    if (lockScroll) {
      // dTop is the container top-edge shift (search-bar restore), not the
      // scrollTop delta: the same scrollTop now renders dTop pixels lower.
      const dTop = sc.getBoundingClientRect().top - prevScTop;
      const targetTop = Math.max(0, prevTop + dTop);
      const naturalMax = Math.max(0, (sc.scrollHeight - collapsePadPx) - sc.clientHeight);
      const neededPad = Math.max(0, targetTop - naturalMax);
      setCollapsePad(neededPad);
      if (prevSnap) {
        // The snapshot offset was measured against the old container top;
        // shift it by dTop so the anchored card lands on the same viewport Y.
        if (dTop && prevSnap.anchorId) prevSnap.anchorOffset -= dTop;
        shared.mainChatScroll?.restoreSnapshot(prevSnap);
      } else if (targetTop !== sc.scrollTop) {
        shared.mainChatScroll?.adjustBy?.(targetTop - sc.scrollTop);
      }
      const cs = typeof getComputedStyle === "function" ? getComputedStyle(sc) : null;
      const vPad = cs ? (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0) : 0;
      sc._pinH = Math.max(0, sc.clientHeight - vPad);
      sc._pinTop = sc.getBoundingClientRect().top;
      suppressPinUntil = (typeof performance !== "undefined" ? performance.now() : Date.now()) + 150;
    } else if (hasSc && restoredSearch) {
      // Without a scroll lock the search-bar restore still moves the edge:
      // compensate directly instead of merely re-settling the mode.
      const dTop = sc.getBoundingClientRect().top - prevScTop;
      if (dTop) shared.mainChatScroll?.adjustBy?.(dTop);
      shared.mainChatScroll?.settle?.();
    }

    (0, shared.updateSuperJump)?.();

    if (reason === "esc") {
      const btn = els.thread?.querySelector(`.reply-opt-write[data-opt-write="${CSS.escape(prev.entry)}"]`);
      btn?.focus?.({ preventScroll: true });
    } else if (reason === "outside" || reason === "close" || reason === "toggle") {
      if (document.activeElement === els.input) els.input?.blur?.();
    }
  }

  function jumpToLinkedCard(scope) {
    const cur = shared.optWrite;
    if (!cur || cur.scope !== scope) return;
    const els = scopeEls(scope);
    const msg = els.thread?.querySelector(`.msg[data-id="${CSS.escape(cur.entry)}"]`);
    if (msg) {
      ensureCardVisible(cur.entry, scope);
      (0, shared.replayClass)?.(msg, "flash");
      (0, shared.updateSuperJump)?.();
    } else if (scope === "main") {
      (0, shared.jumpToEntry)?.(cur.entry);
    }
  }

  async function submit(scope) {
    const cur = shared.optWrite;
    if (!cur || cur.scope !== scope || cur.sending) return false;
    const els = scopeEls(scope);
    const rawVal = els.input?.value || "";
    const text = rawVal.trim();
    const savedId = cur.entry;
    if (!hasDraftContent(savedId, rawVal)) return true;
    if (shared.optBusy?.has?.(savedId)) return false;

    cur.sending = true;
    shared.optBusy?.add?.(savedId);
    syncComposerUI(scope);
    const grp = els.thread?.querySelector(`.reply-opts[data-entry="${CSS.escape(savedId)}"]`);
    if (grp) {
      grp.dataset.busy = "1";
      grp.querySelectorAll("button").forEach((b) => { b.disabled = true; });
    }

    const optDraft = ensureOptDraft(savedId);
    const files = [...(optDraft?.files || [])];
    const quotes = (optDraft?.quotes || []).map((q) => ({ ...q }));
    if (optDraft) {
      optDraft.files = [];
      optDraft.quotes = [];
    }
    if (quotes.length) persistQuotes();

    const runCtx = () => (typeof shared.topicReaderName !== "undefined" && shared.topicReaderName ? "topic:" + shared.topicReaderName : (shared.runOpen?.root ? "run:" + shared.runOpen.root : ""));
    const replyKey = (r) => (r ? `${r.entry || ""}\0${r.text || ""}` : "");
    const draftRev = () => {
      const d = els.form?._selectDraft?.();
      return d ? `${d.submits ?? 0}\0${d.version ?? 0}\0${replyKey(d.reply)}\0${d.files?.length ?? 0}\0${d.quotes?.length ?? 0}` : "";
    };
    const originCtx = scope === "run" ? runCtx() : "main";
    const quote = { entry: savedId, who: "Duomu", text: cur.text, ...(cur.topic ? { topic: cur.topic } : {}) };
    setCollapsePad(0);
    if (text) drafts.set(savedId, rawVal);
    else drafts.delete(savedId);
    persistDrafts();
    if (scope === "main" && (0, shared.superDraft)?.().reply?.entry === savedId) (0, shared.setReply)?.(null);

    const payload = els.form?._prepareOptSend
      ? els.form._prepareOptSend(rawVal, files, quotes, optDraft)
      : (() => {
          const msg = quotes.length && shared.fileQuotes?.format ? shared.fileQuotes.format(quotes, text) : text;
          return { shownText: msg, ready: msg, hasFiles: false, finish() {} };
        })();

    unlink("send", { restoreSearch: true, rerender: false, preserveScroll: false, skipSave: true });
    const originEpoch = scopeEpoch[scope];
    const originVal = els.input?.value ?? "";
    const originDraft = draftRev();
    const restoreOptDraft = () => {
      if (text) drafts.set(savedId, rawVal);
      else drafts.delete(savedId);
      persistDrafts();
      if (files.length || quotes.length) {
        const d = ensureOptDraft(savedId);
        d.files = files.concat(d.files);
        d.quotes = quotes.concat(d.quotes);
        persistQuotes();
      }
      if (quotes.length) (0, shared.drawFeedback)?.();
    };
    const restoreFailed = () => {
      payload.finish(true);
      restoreOptDraft();
      const sameCtx = scopeEpoch[scope] === originEpoch
        && (scope === "run" ? !!originCtx && runCtx() === originCtx && !els.form?.hidden : shared.view === undefined || shared.view === "collie")
        && (els.input?.value ?? "") === originVal
        && draftRev() === originDraft;
      if (!shared.optWrite && sameCtx) link(savedId, scope);
    };

    const prevUnsettled = new Set((shared.pendingSays || []).filter((m) => m.receipt?.state === "failed" || m.receipt?.state === "unknown"));
    if (typeof shared.markJustSettled === "function") (0, shared.markJustSettled)(savedId);
    try {
      const sent = await (0, shared.sendSuper)(payload.shownText, quote, payload.ready, null, { answer: true, pick: true, clearCrossTopic: scope === "main" });
      const tracked = sent || (shared.pendingSays || []).find((m) => !prevUnsettled.has(m) && m.re?.entry === savedId && m.answer && (m.text === payload.shownText || m.text === text));
      const state = tracked?.receipt?.state;
      if (state === "failed") {
        shared.optBusy?.delete?.(savedId);
        restoreFailed();
        const curGrp = els.thread?.querySelector(`.reply-opts[data-entry="${CSS.escape(savedId)}"]`) || grp;
        if (curGrp?.isConnected) {
          delete curGrp.dataset.busy;
          curGrp.querySelectorAll("button").forEach((b) => { b.disabled = false; });
        }
      } else if (state === "conflict") {
        payload.finish(false);
        deleteOptDraft(savedId, { releaseFiles: false });
      } else if (state === "unknown") {
        const live = livePendingList();
        const settled = !!live && !live.some((p) => p?.id === savedId);
        if (settled) {
          payload.finish(false);
          deleteOptDraft(savedId, { releaseFiles: false });
        } else {
          payload.finish(true);
          restoreOptDraft();
          (0, shared.renderSuper)?.({ force: true, preserve: true });
        }
      } else {
        payload.finish(false);
        deleteOptDraft(savedId, { releaseFiles: false });
      }
    } catch (err) {
      shared.optBusy?.delete?.(savedId);
      const curGrp = els.thread?.querySelector(`.reply-opts[data-entry="${CSS.escape(savedId)}"]`) || grp;
      if (curGrp?.isConnected) {
        delete curGrp.dataset.busy;
        curGrp.querySelectorAll("button").forEach((b) => { b.disabled = false; });
      }
      restoreFailed();
      (0, shared.toast)?.(err.message, "attn");
    } finally {
      shared.optBusy?.delete?.(savedId);
    }
    return true;
  }

  const livePendingList = () => (shared.sup?.livePending ? [...(shared.sup.pending || []), ...(shared.sup.other_pending || []), ...(shared.sup.pinned || []).filter((p) => p?.deferred)] : null);

  function reconcileServerPending(list) {
    const pending = Array.isArray(list) ? list : livePendingList();
    if (!Array.isArray(pending) || (!drafts.size && !optDrafts.size && !cursors.size)) return;
    const live = new Set(pending.map((p) => p?.id).filter(Boolean));
    let changed = false;
    let quotesChanged = false;
    for (const id of [...drafts.keys()]) if (!live.has(id)) { drafts.delete(id); cursors.delete(id); changed = true; }
    for (const [id, d] of [...optDrafts.entries()]) {
      if (!live.has(id)) {
        if (d.files?.length) releaseFilesList(d.files);
        if (d.quotes?.length) quotesChanged = true;
        optDrafts.delete(id);
        cursors.delete(id);
      }
    }
    for (const id of [...cursors.keys()]) if (!live.has(id)) cursors.delete(id);
    if (changed) persistDrafts();
    if (quotesChanged) {
      persistQuotes();
      (0, shared.drawFeedback)?.();
    }
    if (shared.optWrite && !shared.optWrite.sending && !live.has(shared.optWrite.entry)) {
      unlink("settled", { restoreSearch: true, rerender: false, preserveScroll: false, skipSave: true });
    }
  }

  function syncAfterRender(scope) {
    reconcileServerPending();
    const cur = shared.optWrite;
    if (!cur || cur.scope !== scope || cur.sending) return;
    const els = scopeEls(scope);
    const stillOpen = !!els.thread?.querySelector(`.reply-opt-write[data-opt-write="${CSS.escape(cur.entry)}"]`);
    if (!stillOpen) {
      const live = livePendingList();
      const stillPending = live
        ? live.some((p) => p?.id === cur.entry)
        : (shared.sup?.hasPending ? true : (typeof shared.activePending === "function" && shared.activePending().some((p) => p.id === cur.entry)));
      if (!stillPending) {
        deleteOptDraft(cur.entry);
        unlink("settled", { restoreSearch: true, rerender: false, preserveScroll: false, skipSave: true });
        return;
      }
    }
    syncComposerUI(scope);
  }

  function unlinkIfEntry(entryId, reason = "preset") {
    if (entryId && shared.optWrite?.entry === entryId) {
      unlink(reason, { restoreSearch: true, rerender: false, preserveScroll: false });
    }
  }

  function onCardSettled(entryId) {
    if (!entryId) return;
    deleteOptDraft(entryId);
    if (shared.optWrite?.entry === entryId) {
      unlink("settled", { restoreSearch: true, rerender: false, preserveScroll: false, skipSave: true });
    }
  }

  function bindScope(scope) {
    const els = scopeEls(scope);
    if (!els.form || !els.input) return;
    let lastOptSubmitEv = null;
    els.form._isOptLinked = () => shared.optWrite?.scope === scope;
    els.form._optDraft = () => (shared.optWrite?.scope === scope ? ensureOptDraft(shared.optWrite.entry) : null);
    els.form._optQuoteDrafts = () => [...optDrafts.values()].filter((d) => d.quotes.length);
    els.form._optHasDraft = () => [...optDrafts.values()].some((d) => d.files.length || d.quotes.length);
    els.form._onOptDraftChanged = () => {
      persistQuotes();
      if (shared.optWrite?.scope === scope && els.send) {
        els.send.disabled = !!shared.optWrite.sending || !hasDraftContent(shared.optWrite.entry, els.input.value);
      }
    };
    els.form._onOptSubmit = (ev) => {
      if (shared.optWrite?.scope !== scope) return false;
      ev.preventDefault();
      lastOptSubmitEv = ev;
      void submit(scope);
      return true;
    };
    els.form.addEventListener("submit", (ev) => {
      if (ev === lastOptSubmitEv) return;
      if (shared.optWrite?.scope !== scope) scopeEpoch[scope]++;
    });
    els.close?.addEventListener("click", (ev) => { ev.preventDefault(); unlink("close"); });
    els.target?.addEventListener("click", (ev) => { ev.preventDefault(); jumpToLinkedCard(scope); });
    els.input.addEventListener("compositionstart", () => { composingIME = true; });
    els.input.addEventListener("compositionend", () => { composingIME = false; });
    els.input.addEventListener("input", () => {
      if (shared.optWrite?.scope !== scope) { scopeEpoch[scope]++; return; }
      saveLinkedDraft();
      if (els.send) els.send.disabled = !!shared.optWrite.sending || !hasDraftContent(shared.optWrite.entry, els.input.value);
    });
    els.form.addEventListener("keydown", (ev) => {
      if (shared.optWrite?.scope !== scope || composingIME || (0, shared.composing)?.(ev)) return;
      if (ev.key === "Escape") {
        if (shared.attachOpen || shared.pickOpen || shared.pendingOpen || document.querySelector("dialog[open]")) return;
        ev.preventDefault();
        ev.stopPropagation();
        unlink("esc");
      }
    });
  }

  bindScope("main");
  bindScope("run");

  const mainScroller = (0, shared.$)("#super-thread")?.parentElement;
  mainScroller?.addEventListener("scroll", () => {
    if (collapsePadPx <= 0) return;
    const naturalMax = Math.max(0, (mainScroller.scrollHeight - collapsePadPx) - mainScroller.clientHeight);
    if (mainScroller.scrollTop <= naturalMax) setCollapsePad(0);
  }, { passive: true });

  const IGNORE_OUTSIDE = ".reply-opt, .reply-opt-write, .reply-ack, .reply-dismiss, .settled-opts-toggle, .super-jump, .re-btn, .msg-acts, .chat-quote-bar, .qbar, #file-view, a.fpath, .qt-menu, .bm-pop, .toasts, .d-head, .super-search, .attach-menu, .pick-pop, #task-panel, #duomu-menu, #ptx-bar, dialog";

  document.addEventListener("pointerdown", (ev) => {
    if (!shared.optWrite) { downInfo = null; return; }
    const { form } = scopeEls(shared.optWrite.scope);
    downInfo = {
      x: ev.clientX,
      y: ev.clientY,
      insideComposer: !!form?.contains(ev.target),
      insideControl: !!ev.target?.closest?.(IGNORE_OUTSIDE),
    };
  }, true);

  document.addEventListener("click", (ev) => {
    const cur = shared.optWrite;
    if (!cur || cur.sending || composingIME) return;
    const { form } = scopeEls(cur.scope);
    if (form?.contains(ev.target)) return;
    if (ev.target?.closest?.(IGNORE_OUTSIDE)) return;
    if (ev.composedPath?.().some((n) => n === form || n?.matches?.(IGNORE_OUTSIDE))) return;
    if (window.getSelection?.()?.toString().trim()) return;
    if (downInfo) {
      if (downInfo.insideComposer || downInfo.insideControl) return;
      if (Math.abs(ev.clientX - downInfo.x) > 10 || Math.abs(ev.clientY - downInfo.y) > 10) return;
    }
    unlink("outside");
  });

  document.addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape" || !shared.optWrite || shared.optWrite.sending || composingIME || (0, shared.composing)?.(ev)) return;
    if (shared.attachOpen || shared.pickOpen || shared.pendingOpen || document.querySelector("dialog[open]")) return;
    const { form } = scopeEls(shared.optWrite.scope);
    if (form?.contains(ev.target)) return;
    ev.preventDefault();
    ev.stopPropagation();
    unlink("esc");
  });

  (0, shared.onDraftChange)?.(({ key }) => {
    if (key != null) return;
    scopeEpoch.main++;
    scopeEpoch.run++;
    for (const d of optDrafts.values()) if (d.files?.length) releaseFilesList(d.files);
    drafts.clear();
    optDrafts.clear();
    cursors.clear();
    persistDrafts();
    persistQuotes();
    suspendedSearch = null;
    setCollapsePad(0);
    if (shared.optWrite) unlink("signout", { restoreSearch: false, rerender: false, preserveScroll: false, skipSave: true });
  });

  globalThis.DuomuI18n?.onChange?.(() => {
    if (shared.optWrite) syncComposerUI(shared.optWrite.scope);
  });

  const optCompose = {
    isLinked: (scope) => (scope ? shared.optWrite?.scope === scope : !!shared.optWrite),
    draftOf: draftSummaryOf,
    link,
    unlink,
    submit,
    syncAfterRender,
    reconcileServerPending,
    unlinkIfEntry,
    onCardSettled,
    onPresetPick: (id) => unlinkIfEntry(id, "preset"),
    collapsePad: () => collapsePadPx,
    resetCollapsePad: () => setCollapsePad(0),
    suppressesPin: () => (typeof performance !== "undefined" ? performance.now() : Date.now()) < suppressPinUntil,
    ensureLinkedVisible: (scope = "main") => {
      if (shared.optWrite?.scope === scope) ensureCardVisible(shared.optWrite.entry, scope);
    },
    onViewportResize: () => {
      if (shared.optWrite) ensureCardVisible(shared.optWrite.entry, shared.optWrite.scope);
    },
    onLeaveDuomu: () => {
      scopeEpoch.main++;
      setCollapsePad(0);
      suspendedSearch = null;
      if (shared.optWrite) unlink("leave", { restoreSearch: false, rerender: false, preserveScroll: false });
    },
    onCloseRun: () => {
      scopeEpoch.run++;
      if (shared.optWrite?.scope === "run") unlink("close", { restoreSearch: false, rerender: false, preserveScroll: false });
    },
  };
});
