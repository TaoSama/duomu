// Topic composer destination preview (Plan A box-top strip + quote pill) and
// the beside topic/goal reader (borrows the run pane from app-reply-thread.js).
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get topicReaderEntries() { return reading?.kind === "topic" ? readerEntries : []; },
    get topicReaderName() { return reading?.kind === "topic" ? reading.name : ""; },
    get goalReaderOpen() { return !!reading; },
    get syncComposerTopic() { return syncComposerTopic; },
    get syncTopicReaderPlaceholder() { return syncTopicReaderPlaceholder; },
    get topicReaderPlaceholder() { return topicReaderPlaceholder; },
    get renderTopicReader() { return renderTopicReader; },
    get openTopic() { return openTopic; },
    get closeTopicReader() { return closeReader; },
    get chatTopicRevisionChanged() { return reloadTopicForRevision; },
  };

  const T = window.duomuTopics;
  const { esc } = shared;
  const PANE_CLOSE_MS = 360;
  const $ = (s, el) => (0, shared.$)(s, el);
  const rt = () => shared.topicRuntime;

  let reading = null, readerEntries = [], readerBase = [], readerLoaded = "", readerSig = "";
  let readerBefore = "", readerFloor = 0, loadingOlder = false, readerLoadGen = 0;
  let readerIdx = -1, readerTimer = 0, readerBackFocus = null, readerBackFromTaskPanel = false, pendingReaderClose = null;
  const readerShut = new Map();

  // ───────── Plan A composer destination preview (#super-topic-draft + #re-draft-topic)
  function chatQuotesTopic(quotes, r) {
    let found = "";
    for (const q of quotes || []) {
      if (q?.kind !== "chat" || !q.entry) continue;
      const t = q.topic || r.effectiveTopicForEntry(q.entry).topic || "";
      if (!t) continue;
      if (!found) found = t;
      else if (found !== t) return "";
    }
    return found;
  }
  function mainSendTarget(draft) {
    const r = rt(), filter = shared.topicFilter || "";
    const form = $("#super-composer");
    const opt = typeof shared.optWrite !== "undefined" && shared.optWrite?.scope === "main" ? shared.optWrite : null;
    if (opt) {
      const optQuotes = form?._optDraft?.()?.quotes || [];
      const optTopic = opt.topic || r.effectiveTopicForEntry(opt.entry).topic || chatQuotesTopic(optQuotes, r) || "";
      return { topic: optTopic, source: "opt", crossFilter: !!filter && optTopic !== filter, reply: null, reTopic: "", hasQuotes: optQuotes.length > 0 };
    }
    const curDraft = draft !== undefined
      ? draft
      : (typeof shared.superDraft === "function" && form?._selectDraft ? shared.superDraft() : null);
    const reply = curDraft?.reply || null;
    const quotes = curDraft?.quotes || [];
    const hasQuotes = quotes.length > 0;
    const reTopic = reply ? (reply.topic || r.effectiveTopicForEntry(reply.entry).topic || "") : "";
    if (reTopic) return { topic: reTopic, source: "quote", crossFilter: !!filter && reTopic !== filter, reply, reTopic, hasQuotes };
    const qTopic = chatQuotesTopic(quotes, r);
    if (qTopic) return { topic: qTopic, source: "quote", crossFilter: !!filter && qTopic !== filter, reply, reTopic: "", hasQuotes };
    if (filter) return { topic: filter, source: "filter", crossFilter: false, reply, reTopic: "", hasQuotes };
    return { topic: "", source: "none", crossFilter: false, reply, reTopic: "", hasQuotes };
  }
  function syncComposerTopic(draft) {
    const r = rt();
    if (!r) return;
    const strip = $("#super-topic-draft");
    const reTopicEl = $("#re-draft-topic");
    const input = $("#super-input");
    const filter = shared.topicFilter || "";
    const dest = mainSendTarget(draft);
    const reT = dest.reTopic ? (r.topics.get(dest.reTopic) || { name: dest.reTopic, color: r.savedColors?.get(dest.reTopic) || T.colorOf(dest.reTopic) }) : null;
    if (reTopicEl) {
      if (dest.reply && reT) {
        reTopicEl.hidden = false;
        reTopicEl.style.setProperty("--tc", `var(--topic-${reT.color})`);
        reTopicEl.title = reT.name;
        reTopicEl.innerHTML = `<span class="pt-dot"></span><span class="re-topic-t">${esc(reT.name)}</span>`;
      } else {
        reTopicEl.hidden = true;
        reTopicEl.innerHTML = "";
        reTopicEl.removeAttribute?.("title");
      }
    }
    const destT = dest.topic ? (r.topics.get(dest.topic) || { name: dest.topic, color: r.savedColors?.get(dest.topic) || T.colorOf(dest.topic) }) : null;
    const quoteOverrides = (dest.source === "quote" || dest.source === "opt") && (dest.crossFilter || !filter);
    if (strip) {
      if (destT) {
        strip.hidden = false;
        strip.style.setProperty("--tc", `var(--topic-${destT.color})`);
        const label = quoteOverrides
          ? r.tx("topic.sendWithQuote", "随引用发到「{name}」", { name: destT.name })
          : r.tx("topic.sendTo", "发到「{name}」", { name: destT.name });
        const hint = quoteOverrides ? `<span class="topic-draft-sub">${esc(r.tx("topic.quotePriority", "引用优先"))}</span>` : "";
        strip.innerHTML = `<span class="pt-dot"></span><span class="topic-draft-text">${esc(label)}</span>${hint}`;
      } else {
        strip.hidden = true;
        strip.innerHTML = "";
      }
    }
    if (input && dest.source !== "opt" && !dest.hasQuotes) {
      input.placeholder = destT
        ? (quoteOverrides
          ? r.tx("topic.placeholderQuote", "随引用发到「{name}」…", { name: destT.name })
          : r.tx("topic.placeholderSend", "发到「{name}」…", { name: destT.name }))
        : r.tx("collie.composerPlaceholder", "告诉 Duomu 你要做什么…");
    }
  }
  // Single source of truth for the topic reader input placeholder: a manually
  // closed topic warns that sending reopens it; every other state gets the
  // ordinary reply placeholder.
  function topicReaderPlaceholder(r, name) {
    const liveTopic = r?.topics?.get?.(name);
    return liveTopic?.state === "done" && liveTopic?.manual_closed
      ? r.tx("topic.closedReplyPlaceholder", "发送消息将重新打开此话题…")
      : r.tx("topic.replyPlaceholder", "回复「{name}」…", { name });
  }
  function syncTopicReaderPlaceholder() {
    if (reading?.kind !== "topic") return false;
    const runInput = $("#run-input"), r = rt();
    if (runInput && r) runInput.placeholder = topicReaderPlaceholder(r, reading.name);
    return true;
  }

  // ───────── reading a topic, or a goal file, beside the chat (borrows run pane)
  const pane = $("#run-view"), runBox = $("#run-thread"), runBody = $("#run-body");
  const lender = shared.lendRunPane({ isOpen: () => !!reading, dismiss: dismissReader, close: (h) => closeReader(h), sync: syncReader });
  const sameReader = (a, b) => !!a && !!b && a.kind === b.kind && a.name === b.name && (a.line || 0) === (b.line || 0);
  function openReader(req, fromHistory = false, { pushStep = false } = {}) {
    const r = rt();
    if (!r) return;
    shared.ensureGoalsLoaded?.();
    const taskPanel = $("#task-panel");
    if (!reading) {
      const ae = document.activeElement;
      readerBackFocus = ae && ae !== document.body && !pane.contains?.(ae) ? ae : null;
      readerBackFromTaskPanel = !!(readerBackFocus && taskPanel?.contains?.(readerBackFocus));
    }
    const yieldFile = !(0, shared.roomFor)("run");
    if (yieldFile) (0, shared.closeFilePane)();
    const wasPinned = shared.view !== "tasks" && !taskPanel.hidden && !!shared.taskDock?.pinned;
    const taskPopover = shared.view !== "tasks" && !taskPanel.hidden && !shared.taskDock?.pinned;
    const panelStep = taskPopover && !fromHistory && !!history.state?.taskPanel?.layer;
    if (taskPopover) shared.toggleTaskPanel(false);
    r.closePending();
    r.closeBar(false);
    if (!fromHistory) {
      pendingReaderClose?.finish();
      lender.stepReader(req, yieldFile, panelStep, { push: pushStep });
      readerShut.delete(history.state?.readerStart ?? shared.navCur);
    }
    readerIdx = history.state?.readerStart ?? shared.navCur;
    if (!shared.runOpen && !sameReader(req, reading)) {
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCloseRun?.();
      if (typeof shared.clearExpandedMsgActs === "function") (0, shared.clearExpandedMsgActs)("run-thread");
    }
    if (reading?.kind === "topic") $("#run-composer")?._saveDraft?.();
    lender.yieldRun(); clearTimeout(readerTimer);
    if (!sameReader(req, reading) && shared.selectionWithin?.(runBox)) getSelection().removeAllRanges();
    runBox._deferredThreadDraw = false;
    reading = req;
    const isTopic = req.kind === "topic";
    const runComposer = $("#run-composer");
    if (runComposer) {
      runComposer.hidden = !isTopic;
      if (isTopic) runComposer._selectDraft?.();
    }
    const runInput = $("#run-input");
    if (runInput) {
      if (!isTopic) {
        runInput.placeholder = r.tx("collie.replyPlaceholder", "回复…");
      } else {
        runInput.placeholder = topicReaderPlaceholder(r, req.name);
      }
    }
    lender.setWidth();
    pane.hidden = false; pane.classList.toggle("is-topic", isTopic);
    $("#app").classList.add("has-run"); runBody.scrollTop = 0;
    if (wasPinned && typeof shared.taskDock?.canRestore === "function" && !shared.taskDock.canRestore()) {
      shared.toggleTaskPanel(false);
    }
    const closeBtn = [...(pane.querySelectorAll?.("[data-run-close]") || [])].find((b) => b.offsetParent !== null) || pane.querySelector?.("[data-run-close]");
    closeBtn?.focus?.({ preventScroll: true });
    if (isTopic) drawTopic(req.name); else drawFile(req.name, req.line);
  }
  function dismissReader() {
    if (!reading) return;
    pendingReaderClose?.finish();
    const st = history.state || {}, index = readerIdx, req = reading;
    const delta = shared.navCur - index + 1;
    closeReader();
    const forgetReader = () => {
      readerShut.set(index, req);
      const current = history.state;
      if ((current?.readerStart ?? shared.navCur) === index && sameReader(current?.reader, req)) {
        history.replaceState({ ...current, reader: undefined, readerStart: undefined }, "");
      }
    };
    if (!st.reader || delta < 1 || st.leaderChat) { forgetReader(); return; }

    // Joint history can include steps taken inside a file iframe. Prefer the
    // preceding top-level entry and only preserve Forward after a real Back.
    const nav = window.navigation;
    const entries = nav?.canGoBack ? nav.entries() : null;
    const targetIdx = entries ? nav.currentEntry.index - delta : -1;
    const previous = entries && targetIdx >= 0 ? entries[targetIdx] : null;
    if (nav ? !previous?.sameDocument : history.length <= delta) { forgetReader(); return; }

    let timer = 0;
    const onBack = (event) => {
      if (event.state?.duomuIdx === index - 1) finish(true);
    };
    const finish = (traversed = false) => {
      if (pendingReaderClose !== pending) return;
      pendingReaderClose = null;
      clearTimeout(timer);
      if (!previous) window.removeEventListener("popstate", onBack);
      if (!traversed) forgetReader();
    };
    const pending = { index, req, finish };
    pendingReaderClose = pending;
    if (previous) {
      nav.traverseTo(previous.key).finished.then(
        () => finish(nav.currentEntry?.key === previous.key),
        (err) => {
          finish();
          if (err.name !== "AbortError") console.warn("关闭话题面板：", err);
        },
      );
    } else {
      // A child-frame Back can leave the app entry in place.
      window.addEventListener("popstate", onBack);
      timer = setTimeout(finish, PANE_CLOSE_MS);
      if (delta === 1) history.back();
      else history.go(-delta);
    }
  }
  function syncReader(st) {
    const req = st?.reader;
    if (!req || (req.kind !== "topic" && req.kind !== "file")) return false;
    const index = st.readerStart ?? shared.navCur;
    if (pendingReaderClose?.index === index && sameReader(req, pendingReaderClose.req)) return true;
    if (sameReader(req, readerShut.get(index))) {
      history.replaceState({ ...st, reader: undefined, readerStart: undefined, closedPane: true }, "");
      closeReader();
      return false;
    }
    if (!sameReader(req, reading)) openReader(req, true);
    readerIdx = st.readerStart ?? readerIdx;
    return true;
  }
  function closeReader(handover = false) {
    if (!reading) return;
    if (typeof shared.clearExpandedMsgActs === "function") (0, shared.clearExpandedMsgActs)("run-thread");
    if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCloseRun?.();
    if (reading.kind === "topic") $("#run-composer")?._saveDraft?.();
    if (shared.selectionWithin?.(runBox)) getSelection().removeAllRanges();
    runBox._deferredThreadDraw = false;
    runBox._redraw = null;
    reading = null; readerEntries = []; readerBase = []; readerLoaded = ""; readerSig = "";
    shared.syncPromptButtons?.();
    pane.classList.remove("is-topic");
    const runComposer = $("#run-composer");
    if (runComposer) runComposer.hidden = false;
    const runInput = $("#run-input"), r = rt();
    if (runInput && r) runInput.placeholder = r.tx("collie.replyPlaceholder", "回复…");
    const back = readerBackFocus, fromTaskPanel = readerBackFromTaskPanel;
    readerBackFocus = null; readerBackFromTaskPanel = false;
    if (handover) return;
    $("#app").classList.remove("has-run");
    if (back?.isConnected && back.offsetParent !== null) back.focus?.({ preventScroll: true });
    else if (fromTaskPanel) {
      const btn = $("#task-btn");
      if (btn?.offsetParent !== null) btn?.focus?.({ preventScroll: true });
    } else if (back && r?.bar && !r.bar.hidden) r.bar.querySelector?.("[data-ptx-bar-toggle]")?.focus?.({ preventScroll: true });
    clearTimeout(readerTimer);
    readerTimer = setTimeout(() => { if (lender.isBorrowed() || shared.runOpen) return; pane.hidden = true; runBox.innerHTML = ""; }, PANE_CLOSE_MS);
  }
  function readerAnchor() {
    const top = runBody.getBoundingClientRect().top;
    const row = [...runBox.querySelectorAll(":is(.msg, .event)[data-id]")]
      .find((el) => el.getBoundingClientRect().bottom > top);
    return row && { id: row.dataset.id, top: row.getBoundingClientRect().top };
  }
  const entryNumber = (id) => /^e\d+$/.test(id || "") ? Number(id.slice(1)) : 0;
  function renderTopicReader({ scrollBottom = false } = {}) {
    const r = rt();
    if (!r) return;
    if (reading?.kind === "file") {
      drawFile(reading.name, reading.line, { preserveScroll: true });
      return;
    }
    if (reading?.kind !== "topic" || readerLoaded !== reading.name) return;
    const name = reading.name;
    const live = r.chatEntries(), eff = T.effectiveTopics(live);
    const liveById = new Map(live.filter((e) => e?.id).map((e) => [e.id, e]));
    const merged = [], seenId = new Set(), seenClient = new Set();
    const record = (e) => {
      if (e.id) seenId.add(e.id);
      if (e.client_id) seenClient.add(e.client_id);
    };
    for (const base of readerBase) {
      const e = base?.id && liveById.has(base.id) ? liveById.get(base.id) : base;
      if (!e || e.removed || e.receipt?.state === "removed") continue;
      merged.push(e);
      record(e);
    }
    for (const e of live) {
      if (!e || e.removed || e.receipt?.state === "removed") continue;
      if (eff.get(e) !== name) continue;
      const n = entryNumber(e.id);
      if (n && n < readerFloor) continue;
      if ((e.id && seenId.has(e.id)) || (e.client_id && seenClient.has(e.client_id))) continue;
      merged.push(e);
      record(e);
    }
    readerEntries = merged;
    typeof shared.syncPromptButtons === "function" && shared.syncPromptButtons();
    const t = r.topics.get(name) || { name, color: r.savedColors?.get(name) || T.colorOf(name), state: "done", count: merged.length };
    const title = `${T.dot(t)}<span>${esc(t.name)}</span>`;
    if ($("#run-title").innerHTML !== title) $("#run-title").innerHTML = title;
    const runComposer = $("#run-composer");
    const runInput = $("#run-input");
    // Don't fight the option-compose flow: while a decision draft is linked,
    // app-opt-compose owns the "回复这条…" placeholder.
    if (runInput && !runComposer?._isOptLinked?.()) {
      runInput.placeholder = topicReaderPlaceholder(r, name);
    }
    if (t.scheduled) merged.sort(T.newestEntryFirst);
    const drawn = shared.drawn || {};
    const older = readerBefore
      ? `<button type="button" class="btn small" data-topic-older ${loadingOlder ? 'disabled aria-busy="true"' : ""}>${esc(r.tx("chat.loadOlder", "加载更早消息"))}</button>` : "";
    const html = T.topicMetaHTML(t, merged.length, r.okr, esc, r.topicRenames, r.topics) + (t.scheduled ? "" : older) + T.topicEntriesHTML(merged, {
      esc, hhmm: shared.hhmm, quoteLine: shared.quoteLine, talkHTML: shared.talkHTML,
      pinIds: drawn.pinIds, replyOpts: drawn.replyOpts, workerLinks: drawn.workerLinks,
      receiptHTML: typeof globalThis.duomuDeliveryReceipts !== "undefined" && typeof shared.receiptHTML === "function" ? shared.receiptHTML : null,
      allEntries: drawn.allEntries, showDates: t.scheduled,
    }) + (t.scheduled ? older : "");
    if (shared.selectionWithin?.(runBox) || readerSig && shared.pressedOn?.(runBox)) {
      runBox._deferredThreadDraw = true;
      runBox._redraw = () => renderTopicReader({ scrollBottom: false });
      return;
    }
    runBox._deferredThreadDraw = false;
    if (html === readerSig && !scrollBottom) return;
    const atBottom = runBody.scrollHeight - runBody.scrollTop - runBody.clientHeight <= (shared.AT_BOTTOM_PX || 40);
    const anchor = !scrollBottom && (t.scheduled || !atBottom) ? readerAnchor() : null;
    if (html !== readerSig) {
      readerSig = html;
      if (typeof shared.replaceThreadPreservingOptWrite === "function") shared.replaceThreadPreservingOptWrite(runBox, html, "run");
      else {
        window.duomuRichText.replaceThread(runBox, html);
        if (typeof shared.syncExpandedMsgActs === "function") (0, shared.syncExpandedMsgActs)(runBox);
      }
    }
    const row = anchor && runBox.querySelector(`:is(.msg, .event)[data-id="${CSS.escape(anchor.id)}"]`);
    if (row) {
      runBody.scrollTop += row.getBoundingClientRect().top - anchor.top;
    } else if (t.scheduled) {
      if (scrollBottom) runBody.scrollTop = 0;
    } else if (scrollBottom || atBottom) runBody.scrollTop = runBody.scrollHeight;
  }
  const topicURL = (name) => "/api/super/topic?name=" + encodeURIComponent(name);
  async function loadOlderTopicEntries() {
    if (!reading || !readerBefore || loadingOlder) return;
    const req = reading;
    const gen = readerLoadGen;
    const cursor = readerBefore;
    loadingOlder = true;
    renderTopicReader();
    try {
      const { entries, before } = await shared.api(topicURL(req.name) + "&before=" + encodeURIComponent(cursor));
      if (reading !== req || gen !== readerLoadGen) return;
      readerBase = [...(entries || []), ...readerBase];
      readerBefore = before && before !== cursor ? before : "";
      readerFloor = entryNumber(readerBefore);
    } catch (err) {
      if (reading === req && gen === readerLoadGen) shared.toast(rt().tx("task.readErr", "读取失败：{err}", { err: err.message || String(err) }), "attn");
    } finally {
      if (reading === req && gen === readerLoadGen) {
        loadingOlder = false;
        renderTopicReader();
      }
    }
  }
  async function drawTopic(name) {
    const r = rt();
    const gen = ++readerLoadGen;
    const refresh = readerLoaded === name;
    loadingOlder = false;
    if (!refresh) {
      readerBase = []; readerEntries = []; readerLoaded = ""; readerSig = "";
      readerBefore = ""; readerFloor = 0;
    }
    const req = reading;
    const t = r.topics.get(name) || { name, color: r.savedColors?.get(name) || T.colorOf(name), state: "done", count: 0 };
    const meta = (n) => T.topicMetaHTML(t, n, r.okr, esc, r.topicRenames, r.topics);
    $("#run-title").innerHTML = `${T.dot(t)}<span>${esc(t.name)}</span>`;
    if (!refresh) runBox.innerHTML = meta(t.count) + `<div class="tp-empty" role="status">${esc(globalThis.DuomuI18n?.t("common.loading") ?? "加载中…")}</div>`;
    let entries, color, before;
    try { ({ entries, color, before } = await shared.api(topicURL(name))); }
    catch (err) {
      if (reading === req && gen === readerLoadGen) {
        const message = r.tx("task.readErr", "读取失败：{err}", { err: err.message || String(err) });
        if (refresh) shared.toast(message, "attn");
        else runBox.innerHTML = meta(t.count) + `<div class="tp-empty" role="status">${esc(message)}</div>`;
      }
      return;
    }
    if (reading !== req || gen !== readerLoadGen) return;
    const valid = T.validColor ? T.validColor(color) : 0;
    if (valid && valid !== t.color) {
      r.savedColors?.set(name, valid);
      t.color = valid;
      $("#run-title").innerHTML = `${T.dot(t)}<span>${esc(t.name)}</span>`;
    }
    readerBase = Array.isArray(entries) ? entries : [];
    readerBefore = before || "";
    readerFloor = entryNumber(readerBefore);
    readerLoaded = name;
    renderTopicReader({ scrollBottom: !refresh });
  }
  function drawFile(name, line, { preserveScroll = false } = {}) {
    const r = rt();
    const title = `<span class="mono">${esc(name)}</span>`;
    if ($("#run-title").innerHTML !== title) $("#run-title").innerHTML = title;
    const html = T.sourceHTML(name, name === "okr.md" ? r.okr.text : r.okr.doneText, line, esc);
    if (html === readerSig && preserveScroll) return;
    const prevTop = preserveScroll ? runBody.scrollTop : 0;
    readerSig = html;
    runBox.innerHTML = html;
    if (preserveScroll) runBody.scrollTop = prevTop;
    else runBox.querySelector(".pt-src-l.on")?.scrollIntoView({ block: "center" });
  }
  const openTopic = (name) => rt()?.topics.has(name) && openReader({ kind: "topic", name });
  function reloadTopicForRevision() {
    if (reading?.kind === "topic") drawTopic(reading.name);
  }
  const openGoalFile = (name, line, opts) => openReader({ kind: "file", name, line }, false, opts);
  document.addEventListener("click", (ev) => {
    if (!rt()) return;
    const t = ev.target;
    const open = t.closest?.("[data-pt-open]");
    if (open) { ev.preventDefault(); ev.stopPropagation(); openTopic(open.dataset.ptOpen); return; }
    const line = t.closest?.("[data-pt-okr]");
    if (line) {
      ev.preventDefault(); ev.stopPropagation();
      openGoalFile("okr.md", Number(line.dataset.ptOkr), { pushStep: !!(reading?.kind === "topic" && line.closest?.("#run-view")) });
      return;
    }
    if (t.closest?.("[data-pt-okr-done]")) { ev.preventDefault(); ev.stopPropagation(); openGoalFile("okr-done.md", 0); return; }
    if (t.closest?.("#run-thread [data-topic-older]")) { loadOlderTopicEntries(); return; }
    const go = reading?.kind === "topic" && t.closest?.("#run-thread a.re[data-goto]");
    const hit = go && runBox.querySelector?.(`.msg[data-id="${CSS.escape(go.dataset.goto)}"]`);
    if (hit) { ev.preventDefault(); ev.stopPropagation(); runBody.scrollTop = (0, shared.centerTop)(runBody, hit); (0, shared.replayClass)(hit, "flash"); }
  }, true);
});
