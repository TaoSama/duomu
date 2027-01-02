duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get runMore() { return runMore; },
    get openRun() { return openRun; },
    get dismissRun() { return dismissRun; },
    get syncRun() { return syncRun; },
    get closeRun() { return closeRun; },
    get renderRun() { return renderRun; },
    get lendRunPane() { return lendRunPane; },
    get md() { return md; },
  };

  // ───────────────────────────── a run of replies, beside the chat
  // Wide screens: a column right of the conversation, its width dragged and
  // remembered. Narrow ones: full screen, sliding in from the right.
  const runPane = (0, shared.$)("#run-view"), runBody = (0, shared.$)("#run-body"), runBox = (0, shared.$)("#run-thread"), runInput = (0, shared.$)("#run-input");
  const RUN_W = 420;
  const ICON_RUN = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M7 4v8a4 4 0 0 0 4 4h8"/><path d="M15 12l4 4-4 4"/></svg>`;
  // Under a run's latest message in the chat: how many replies, and the way in.
  function runMore(e) {
    const r = shared.runs.lastOf.get((0, shared.talkKey)(e));
    const t = r && shared.runs.threads.get(r);
    if (!t) return "";
    const on = shared.runOpen?.root === r;
    return `<button type="button" class="run-more${on ? " on" : ""}" data-run="${(0, shared.esc)(r)}" aria-expanded="${on}">${ICON_RUN}<span>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.replyCount", { n: t.items.length }) ?? `${t.items.length} 条回复`)}</span>${shared.ICON_MORE}</button>`;
  }
  // The chat's buttons follow which run is open, without redrawing the chat.
  const markRunMore = () => {
    for (const b of (0, shared.$$)("#super-thread .run-more")) {
      const on = b.dataset.run === shared.runOpen?.root;
      b.classList.toggle("on", on);
      b.setAttribute("aria-expanded", String(on));
    }
  };
  const runWho = (e) => e.stub ? (globalThis.duomuActor ? globalThis.duomuActor.display(e.who) : (/^(?:collie|router|duomu)$/i.test(String(e.who || "").trim()) ? "Duomu" : String(e.who || "").trim())) : e.role === "user" ? (globalThis.DuomuI18n?.t("chat.you") ?? "你") : "Duomu";
  // Each entry carrying the run keeps its opening index, even when a file
  // adds more steps. runShut marks an opening whose run was closed by hand.
  let runTimer = 0, runSig = "", runIdx = -1, runShut = -1;
  const RUN_CLOSE_MS = 360;
  let pendingPaneBack;
  // Open, a run is a step in history of its own: back (a phone's swipe, the
  // browser's button) closes it and stays in the chat. fromHistory: that
  // step is the one being returned to, so none is added.
  function openRun(root, focus = "", fromHistory = false, { keepFile = false } = {}) {
    const t = shared.runs.threads.get(root);
    if (!t) return false;
    const yieldFile = !(0, shared.roomFor)("run");
    if (yieldFile) {
      if (keepFile && (0, shared.$)("#app").classList.contains("has-file")) return false;
      (0, shared.closeFilePane)();
    }
    const borrower = activeBorrower();
    const lent = !!borrower;
    if (lent) borrower.close(true);
    else if (shared.runOpen?.root !== root) {
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCloseRun?.();
      if (typeof shared.clearExpandedMsgActs === "function") (0, shared.clearExpandedMsgActs)("run-thread");
    }
    if (!fromHistory) {
      pendingPaneBack?.finish();
      if (lent && history.state?.reader) {
        history.replaceState({ ...history.state, reader: undefined, readerStart: undefined, run: root, runStart: history.state.readerStart ?? shared.navCur, ...(yieldFile && { file: undefined }) }, "");
      } else if ((shared.runOpen || lent) && history.state?.run) {
        history.replaceState({ ...history.state, run: root, runStart: shared.navCur, ...(yieldFile && { file: undefined }) }, "");
      } else (0, shared.layerStep)({ run: root, runStart: shared.navCur + 1 });
      runShut = -1;
    }
    runIdx = history.state?.runStart ?? shared.navCur;
    clearTimeout(runTimer);
    shared.runOpen = { root, anchor: focus || (0, shared.talkKey)(t.latest) };
    (0, shared.setBesideW)("run", shared.store.get("runW", 0) || RUN_W);
    if (runPane.hidden) { runPane.hidden = false; runSig = ""; runPane.offsetWidth; }
    (0, shared.$)("#app").classList.add("has-run");
    const ri = (0, shared.$)("#run-input");
    if (ri) ri.placeholder = globalThis.DuomuI18n?.t("collie.replyPlaceholder") ?? "回复…";
    (0, shared.$)("#run-composer")._selectDraft();
    markRunMore();
    renderRun({ focus, bottom: !focus });
    if (!shared.touchMQ.matches) runInput.focus({ preventScroll: true });
    return true;
  }
  // Readers share the pane, but only one can own it at a time.
  const borrowers = [];
  const activeBorrower = () => borrowers.find((reader) => reader.isOpen());
  function lendRunPane(reader) {
    borrowers.push(reader);
    return {
      yieldRun() {
        for (const other of borrowers) {
          if (other !== reader && other.isOpen()) other.close(true);
        }
        clearTimeout(runTimer);
        runSig = ""; // the borrower will replace the run's DOM
        if (!shared.runOpen) return;
        shared.optCompose?.onCloseRun?.();
        shared.clearExpandedMsgActs?.("run-thread");
        shared.runOpen = null;
        markRunMore();
      },
      isBorrowed: () => !!activeBorrower(),
      stepReader,
      dismissPaneStep,
      setWidth: () => (0, shared.setBesideW)("run", shared.store.get("runW", 0) || RUN_W),
    };
  }
  function stepReader(req, yieldFile, panelStep, { push = false } = {}) {
    pendingPaneBack?.finish();
    const st = history.state || {};
    const fileGone = yieldFile ? { file: undefined } : {};
    if ((shared.runOpen || activeBorrower()) && (st.run || st.reader)) {
      const next = { ...fileGone, run: undefined, runStart: undefined,
        reader: req, readerStart: st.readerStart ?? st.runStart ?? shared.navCur };
      if (push) (0, shared.layerStep)(next);
      else history.replaceState({ ...st, ...next }, "");
    } else if (panelStep) {
      history.replaceState({ ...st, ...fileGone, reader: req, readerStart: shared.navCur }, "");
    } else (0, shared.layerStep)({ reader: req, readerStart: shared.navCur + 1 });
  }
  // Joint history includes iframe steps. Prefer the top-level entry when
  // possible and keep Forward working when the traversal reaches its parent.
  function dismissPaneStep(index, forget) {
    pendingPaneBack?.finish();
    if (shared.navCur !== index || history.state?.leaderChat) { forget(); return; }
    const nav = window.navigation;
    if (!nav) {
      if (index <= 0 || history.length <= 1) forget();
      else backFromPane(index, forget);
      return;
    }
    const entry = nav.currentEntry;
    const previous = entry && nav.entries()[entry.index - 1];
    if (!previous?.sameDocument) {
      forget();
      return;
    }
    nav.traverseTo(previous.key).finished.catch((err) => {
      if (nav.currentEntry?.key === entry.key && !shared.runOpen && !activeBorrower()) forget();
      if (err.name !== "AbortError") console.warn("关闭阅读面板：", err);
    });
  }

  function backFromPane(index, forget) {
    let timer;
    const onBack = (event) => {
      if (event.state?.duomuIdx === index - 1 || shared.navCur !== index) finish(true);
    };
    const finish = (traversed = false) => {
      if (pendingPaneBack !== pending) return;
      pendingPaneBack = null;
      if (timer !== undefined) {
        clearTimeout(timer);
        window.removeEventListener("popstate", onBack);
      }
      if (!traversed && shared.navCur === index) forget();
    };
    const pending = pendingPaneBack = { index, finish };
    history.back();
    if (shared.navCur !== index) { finish(true); return; }
    // Back returns before popstate in the browser. Child-frame steps can
    // consume it without a top-level popstate, so retire the reader on timeout.
    window.addEventListener("popstate", onBack);
    timer = setTimeout(finish, RUN_CLOSE_MS);
  }

  function dismissRun() {
    const borrower = activeBorrower();
    if (borrower) { borrower.dismiss(); return; }
    if (!shared.runOpen) return;
    const index = runIdx;
    closeRun();
    if (!history.state?.run) { runShut = index; return; }
    dismissPaneStep(index, () => {
      runShut = index;
      if (history.state?.run) clearRunStep();
    });
  }
  function clearRunStep(closed = false) {
    history.replaceState({ ...history.state, run: undefined, runStart: undefined, ...(closed && { closedPane: true }) }, "");
  }
  // After going back or forward in the chat: the run that step has open.
  function syncRun() {
    if (pendingPaneBack?.index === shared.navCur) return;
    if (borrowers.some((reader) => reader.sync?.(history.state))) return;
    const r = history.state?.run;
    if (!r) { closeRun(); return; }
    if ((history.state.runStart ?? shared.navCur) === runShut) {
      clearRunStep(true);
      closeRun();
      return;
    }
    if (shared.runOpen?.root === r) {
      runIdx = history.state.runStart ?? runIdx;
      return;
    }
    // Gone (e.g. reloaded before the chat came in): the step is the chat's.
    if (!openRun(r, "", true)) clearRunStep();
  }
  function closeRun() {
    if (typeof shared.optCompose !== "undefined") shared.optCompose?.onCloseRun?.();
    activeBorrower()?.close(); // leaving the chat, or making room: the reader goes too
    if (!shared.runOpen) return;
    if (typeof shared.clearExpandedMsgActs === "function") (0, shared.clearExpandedMsgActs)("run-thread");
    shared.runOpen = null;
    (0, shared.$)("#app").classList.remove("has-run");
    markRunMore();
    clearTimeout(runTimer);
    runTimer = setTimeout(() => { runPane.hidden = true; runBox.innerHTML = runSig = ""; }, RUN_CLOSE_MS);
  }
  // Redrawn with the chat, from what the chat was drawn from.
  function renderRun(o = {}) {
    if (!shared.runOpen) return;
    const root = shared.runs.member.get(shared.runOpen.anchor) || shared.runOpen.root, t = shared.runs.threads.get(root);
    if (!t) { closeRun(); return; }
    if (shared.runOpen.root !== root) { shared.runOpen.root = root; (0, shared.$)("#run-composer")._selectDraft(); markRunMore(); }
    const { allEntries, pinIds, replyOpts, workerLinks } = shared.drawn;
    let html = "", prevKey = "", prevRole = "";
    for (const e of [t.root, ...t.items]) {
      if (e.stub) {
        html += (0, shared.quoteLine)(e);
        prevKey = e.id; prevRole = "";
        continue;
      }
      // Its quote only when it answers something other than the line above.
      const p = t.parentOf(e);
      const quote = p && p !== prevKey ? (0, shared.quoteLine)(e.re, `href="#" data-goto="${(0, shared.esc)(p)}"`) : "";
      const opts = e.role === "collie" && (e.options?.length || e.check) ? replyOpts(e, allEntries.indexOf(e), "run") : "";
      html += (0, shared.talkHTML)(e, { quote, cont: e.role === "collie" && prevRole === "collie", pinned: !!(e.id && pinIds.has(e.id)), opts, workers: e.role === "collie" ? workerLinks(e) : [] });
      prevKey = (0, shared.talkKey)(e); prevRole = e.role;
    }
    if (html === runSig && !o.focus && !o.bottom) return;
    const atBottom = runBody.scrollHeight - runBody.scrollTop - runBody.clientHeight <= shared.AT_BOTTOM_PX;
    if (html !== runSig) (0, shared.replaceThreadPreservingOptWrite)(runBox, runSig = html, "run");
    if (typeof shared.syncDraftSends === "function") (0, shared.syncDraftSends)(runBox);
    (0, shared.$)("#run-title").textContent = (t.root.stub ? (0, shared.plainLine)(t.root.text) : (0, shared.clientPinSummary)(t.root)) || runWho(t.root);
    const hit = o.focus && runBox.querySelector(`.msg[data-id="${CSS.escape(o.focus)}"]`);
    if (hit) {
      runBody.scrollTop = (0, shared.centerTop)(runBody, hit);
      (0, shared.replayClass)(hit, "flash");
    } else if (o.bottom || atBottom) {
      runBody.scrollTop = runBody.scrollHeight;
    }
  }
  document.addEventListener("click", (e) => {
    const b = e.target.closest("#super-thread [data-run]");
    if (b) { e.preventDefault(); shared.runOpen?.root === b.dataset.run ? dismissRun() : openRun(b.dataset.run); }
  });
  runPane.addEventListener("click", (e) => { if (e.target.closest("[data-run-close]")) dismissRun(); });
  // Esc closes what is on top: a file beside it, a list or a dialog goes first.
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !(shared.runOpen || activeBorrower()) || (0, shared.composing)(e) || (0, shared.$)("#app").classList.contains("has-file")) return;
    const taskPopoverOpen = !shared.taskPanel.hidden && !shared.taskDock.pinned;
    const topicListOnTop = !(typeof matchMedia === "function" && matchMedia("(max-width: 1000px)").matches) && !!document.querySelector("#ptx-bar:not([hidden]) .ptx-bar-panel");
    if ((typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("run")) || shared.pendingOpen || taskPopoverOpen || shared.hdrStatus.openId || topicListOnTop || document.querySelector("dialog[open]")) return;
    e.preventDefault?.();
    dismissRun();
  });
  let runDragW = 0;
  (0, shared.dragGrip)((0, shared.$)("#run-grip"), {
    onStart: () => (0, shared.besideMax)("run"),
    onMove: (x, max) => { runDragW = (0, shared.setBesideW)("run", innerWidth - (0, shared.besideW)("run") - x, max); },
    onEnd: () => shared.store.set("runW", runDragW),
  });
  // Your reply goes on the chosen quote, or the run's latest message (or current topic when reading one).
  (0, shared.bindComposer)((0, shared.$)("#run-composer"), runInput, async (draft, ready, owner, hasFiles, hasPastes, _raw, includeReply = true, restores = true) => {
    const takesBack = () => restores && !owner.reply;
    const topicName = typeof shared.topicReaderName !== "undefined" ? shared.topicReaderName : "";
    if (topicName) {
      const picked = includeReply ? owner?.reply : null;
      if (picked) { owner.reply = null; (0, shared.drawRunReply)(owner); }
      const re = picked ? { ...picked, topic: picked.topic || topicName } : null;
      try {
        const sending = (0, shared.sendSuper)(draft, re, ready, null, { topic: topicName, takesBack });
        runBody.scrollTop = runBody.scrollHeight;
        const sent = await sending;
        if (hasPastes && sent?.receipt?.state === "failed" && picked) {
          owner.reply ||= picked;
          if ((0, shared.$)("#run-composer")._selectDraft?.() === owner) (0, shared.drawRunReply)(owner);
        }
        return sent;
      } catch (err) {
        if (picked && !err.kept) {
          owner.reply ||= picked;
          if ((0, shared.$)("#run-composer")._selectDraft?.() === owner) (0, shared.drawRunReply)(owner);
        }
        throw err;
      }
    }
    const t = shared.runOpen && shared.runs.threads.get(shared.runOpen.root);
    if (!t) throw new Error(globalThis.DuomuI18n?.t("chat.runClosed") ?? "这串回复已经关上了");
    const picked = owner?.reply;
    if (picked) { owner.reply = null; (0, shared.drawRunReply)(owner); }
    const last = [...t.items].reverse().find((x) => x.id) || t.root;
    const re = picked || { entry: last.id, who: last.stub ? last.who : runWho(last), text: last.text };
    try {
      const sent = await (0, shared.sendSuper)(draft, re, ready, null, { takesBack });
      if (hasPastes && sent?.receipt?.state === "failed" && picked) {
        owner.reply ||= picked;
        if ((0, shared.$)("#run-composer")._selectDraft?.() === owner) (0, shared.drawRunReply)(owner);
      }
      return sent;
    } catch (err) {
      if (picked && !err.kept) {
        owner.reply ||= picked;
        if ((0, shared.$)("#run-composer")._selectDraft?.() === owner) (0, shared.drawRunReply)(owner);
      }
      throw err;
    }
  }, () => shared.sup?.router?.machine || "", null, null, () => {
    const topicName = typeof shared.topicReaderName !== "undefined" ? shared.topicReaderName : "";
    return topicName ? "topic:" + topicName : (shared.runOpen?.root || "");
  }, (d) => (0, shared.drawRunReply)(d));

  const md = (0, shared.createRenderer)({
    fileLinkAttrs:shared.fileLinkAttrs, filePattern: shared.FILE_RE, imagePattern: shared.IMG_EXT, thumbnailURL: (path, machine) => shared.thumbs.get((0, shared.thumbKey)(path, machine)),
    detectCodeLang:shared.detectCodeLang, highlightCode:shared.highlightCode,
  });

});
