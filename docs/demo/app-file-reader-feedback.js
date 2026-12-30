duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openWideFile() { return openWideFile; },
    get feedbackOrigin() { return feedbackOrigin; }, set feedbackOrigin(value) { feedbackOrigin = value; },
    get feedbackTarget() { return feedbackTarget; }, set feedbackTarget(value) { feedbackTarget = value; },
    get keepFeedbackFile() { return keepFeedbackFile; }, set keepFeedbackFile(value) { keepFeedbackFile = value; },
    get wideFeedback() { return wideFeedback; }, set wideFeedback(value) { wideFeedback = value; },
    get paneDraftMachine() { return paneDraftMachine; },
    get extDraftMachine() { return extDraftMachine; },
    get feedbackContext() { return feedbackContext; },
    get mainChatTarget() { return mainChatTarget; },
    get describeFeedback() { return describeFeedback; },
    get drawFeedback() { return drawFeedback; },
    get feedbackFileLink() { return feedbackFileLink; },
    get closeFeedbackMenu() { return closeFeedbackMenu; },
    get quoteSelection() { return quoteSelection; },
    get readQuoteFile() { return readQuoteFile; },
    get initQuoteFile() { return initQuoteFile; },
    get bindQuoteRoot() { return bindQuoteRoot; },
    get quoteDrafts() { return quoteDrafts; },
  };

  async function openWideFile(rawQuery, restore = null) {
    const q = new URLSearchParams(String(rawQuery || "").replace(/^\?/, ""));
    const path = (q.get("path") || "").trim();
    const machineHint = (q.get("machine") || "").trim(), isHTML = shared.HTML_EXT.test(path);
    const fallback = q.get("fallback") === "1";
    const sameMachine = fallback || q.get("same") === "1";
    const wantDiff = q.get("diff") === "1";
    const body = (0, shared.$)("#rv-body"), sc = (0, shared.$)("#rv-scroller"), seq = ++shared.wideSeq;
    (0, shared.abortWideFileLoad)();
    quoteSelection.clear();
    shared.rvCur = null;
    wideFeedback = { from: q.get("from"), target: q.get("feedback") };
    body.classList.remove("is-code");
    (0, shared.syncFileBar)("rv", {});
    if (!path) {
      const wideTitle = globalThis.DuomuI18n?.t("reader.wideTitle") ?? "文件阅读";
      (0, shared.$)("#rv-name").textContent = wideTitle;
      (0, shared.$)("#rv-path").textContent = "";
      document.title = `${wideTitle} · Duomu`;
      body.innerHTML = `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.missingPath") ?? "缺少文件路径参数。"}</p>`;
      return;
    }
    const name = path.split("/").pop() || path;
    (0, shared.$)("#rv-name").textContent = name;
    (0, shared.$)("#rv-path").textContent = (machineHint ? (0, shared.machineName)(machineHint) + " · " : "") + path;
    document.title = `${name} · Duomu`;
    body.innerHTML = `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.loading") ?? "读取中…"}</p>`;
    const fixed = !fallback && (sameMachine || (q.has("machine") && (isHTML || wideFeedback.from)));
    const tries = fallback ? (0, shared.fileTries)(machineHint) : fixed ? [machineHint] : [...new Set([machineHint, ...(0, shared.fileTries)()])];
    let f = null, ctl = null;
    try {
      if (machineHint.includes("!")) await shared.hubsLoaded;
      if (seq !== shared.wideSeq || shared.view !== "file") return;
      ctl = (0, shared.startWideFileLoad)();
      f = await (0, shared.findFile)(path, tries, { sameMachine, preferFirst: fallback, cacheReader: true, searchOffline: !fixed, signal: ctl.signal });
    } catch (e) {
      if (seq === shared.wideSeq && shared.view === "file" && !ctl?.signal.aborted) body.innerHTML = `<p class="fv-note">${(0, shared.esc)(e.message)}</p>`;
      return;
    } finally {
      if (ctl) (0, shared.clearWideFileLoad)(ctl);
    }
    if (seq !== shared.wideSeq || shared.view !== "file") return;
    if (!f) { body.innerHTML = `<p class="fv-note">${tries.length > 1 ? (globalThis.DuomuI18n?.t("reader.notFoundMulti") ?? "在各台电脑上都没找到这个文件。") : (globalThis.DuomuI18n?.t("reader.notFoundSingle") ?? "在这台电脑上都没找到这个文件。")}</p>`; return; }
    const where = (shared.state.machines || []).length > 1 || f.machine ? (0, shared.machineName)(f.machine) + " · " : "";
    (0, shared.$)("#rv-path").textContent = (f.cached ? (globalThis.DuomuI18n?.t("reader.cachedPrefix") ?? "缓存内容 · ") : "") + where + f.path + (f.size == null ? "" : " · " + (0, shared.fmtSize)(f.size));
    if (shared.wideFileUrl) URL.revokeObjectURL(shared.wideFileUrl), shared.wideFileUrl = "";
    const canDl = f.size == null || f.size <= shared.FILE_DL_MAX;
    shared.rvCur = { reqPath: path, path: f.path, machine: f.machine || "", kind: f.kind, size: f.size, blob: f.blob, rawText: "", truncated: false };
    if (f.oversized) {
      (0, shared.syncFileBar)("rv", { langLabel: "HTML", downloadable: canDl });
      body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.htmlTooLarge") ?? "HTML 文件超过 20 MB，无法预览。"}</p>`;
      return;
    }
    if (isHTML) {
      const cur = shared.rvCur, { text, version } = await readQuoteFile(f);
      if (seq !== shared.wideSeq || shared.view !== "file") return;
      initQuoteFile(cur, f, body, text, version, "rv");
      (0, shared.syncFileBar)("rv", { langLabel: "HTML", downloadable: canDl });
      (0, shared.renderHTMLFile)(body, text, cur, f.previewURL);
      drawFeedback();
      return;
    }
    if (f.kind === "image") {
      (0, shared.syncFileBar)("rv", { downloadable: canDl });
      const ext = path.split(".").pop().toLowerCase();
      shared.wideFileUrl = URL.createObjectURL(new Blob([f.blob], { type: shared.IMG_TYPE[ext] || "image/" + ext }));
      body.innerHTML = `<div class="rv-img"><img src="${shared.wideFileUrl}" alt="${(0, shared.esc)(name)}" data-wide-img="${(0, shared.esc)(path)}"></div>`;
      if (restore) (0, shared.restoreSimpleScroll)(sc, restore); else sc.scrollTop = 0;
      return;
    }
    if (f.kind !== "text") {
      (0, shared.syncFileBar)("rv", { downloadable: canDl });
      const tooBig = f.size > 20 << 20 ? (globalThis.DuomuI18n?.t("reader.tooBigPart") ?? "，也太大了") : "";
      const canDlPart = canDl ? (globalThis.DuomuI18n?.t("reader.canDlPart") ?? "（可点右上角下载原件）") : "";
      body.innerHTML = `<p class="fv-note">${globalThis.DuomuI18n?.t("reader.notText", { tooBig, canDl: canDlPart }) ?? `这个文件不是文本${tooBig}，没法在这里预览${canDlPart}。`}</p>`;
      return;
    }
    const cur = shared.rvCur, { text, version } = await readQuoteFile(f);
    if (seq !== shared.wideSeq || shared.view !== "file") return;
    initQuoteFile(cur, f, body, text, version, "rv");
    const truncated = f.size > f.blob.size;
    shared.rvCur.rawText = text;
    shared.rvCur.truncated = truncated;
    shared.rvCur.canDl = canDl;
    shared.rvCur.sameMachine = sameMachine;
    shared.rvCur.isMarkdown = shared.MD_EXT.test(path);
    const cut = truncated ? `<p class="fv-note muted">${globalThis.DuomuI18n?.t("reader.wideTruncated", { size: (0, shared.fmtSize)(f.size) }) ?? `文件有 ${(0, shared.fmtSize)(f.size)}，这里只显示前 1 MB（点右上角下载可获取完整原件）。`}</p>` : "";
    const rows = { allRows: !!restore, onFull: () => { if (shared.rvCur === cur && cur.root?.isConnected) bindQuoteRoot(cur, "rv"); } };
    if (shared.rvCur.isMarkdown) {
      shared.rvCur.langLabel = "Markdown";
      (0, shared.syncFileBar)("rv", { langLabel: "Markdown", copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyMd") ?? "复制 Markdown 源码", copyKey: "reader.copyMd", downloadable: canDl });
      shared.drawDocument(body, (html) => `<article class="msg assistant rv-md" id="rv-code-src">${html}</article>${cut}`, (0, shared.renderFileMarkdown)(text, cur), "rv-code-src", rows);
    } else {
      const lang = (0, shared.renderCodeBody)(body, path, text, cut, "rv-code-src", true, rows);
      shared.rvCur.langLabel = lang ? lang.label : "";
      (0, shared.syncFileBar)("rv", { langLabel: shared.rvCur.langLabel, copyable: true, copyTitle: globalThis.DuomuI18n?.t("reader.copyAll") ?? "复制全文", copyKey: "reader.copyAll", downloadable: canDl, wrapable: true });
    }
    bindQuoteRoot(cur, "rv");
    if (restore) (0, shared.restoreSimpleScroll)(sc, restore);
    else { (0, shared.markProgrammaticScroll)(); sc.scrollTop = sc.scrollLeft = 0; }
    if (!f.cached && typeof shared.probeFileDiff === "function") {
      (0, shared.probeFileDiff)("rv", cur, seq, { autoOpen: wantDiff, restore: wantDiff ? restore : null });
    }
  }
  // The file panel retains the conversation that opened it. Only quote cards
  // move when the feedback destination changes.
  let feedbackOrigin = "", feedbackTarget = "", keepFeedbackFile = false, wideFeedback, closeFeedbackToast;
  const feedbackTab = [...crypto.getRandomValues(new Uint32Array(4))].map((n) => n.toString(16).padStart(8, "0")).join("");
  const paneDraftMachine = (id = "") => {
    const at = id.lastIndexOf("@");
    return at >= 0 ? id.slice(at + 1) : (0, shared.hubSuffix)(id);
  };
  const extDraftMachine = (e, id) => e
    ? e.machine || (0, shared.hubSuffix)(e.id)
    : shared.knownShareTargets.find((row) => row.src === "ext" && row.id === id)?.machine || (0, shared.hubSuffix)(id);
  function feedbackContext(form) {
    if (form?.id === "run-composer") return "run:" + shared.runOpen?.root;
    if (form?.id === "composer" || (!form && shared.view === "pane")) return shared.current ? "p:" + shared.current : "collie";
    if (form?.id === "x-composer" || (!form && shared.view === "ext" && !(0, shared.$)("#x-composer").hidden)) return "x:" + shared.extCur;
    return "collie";
  }
  const mainChatTarget = () => ({
    id: "collie", name: globalThis.DuomuI18n?.t("qt.mainChatName") ?? "和 Duomu 对话", sub: globalThis.DuomuI18n?.t("qt.mainChatSub") ?? "Duomu 主聊天", hash: duomuMainRoute.home,
    form: (0, shared.$)("#super-composer"), scope: "", node: shared.sup?.router?.machine || "",
  });
  function describeFeedback(id) {
    if (id === "collie") return mainChatTarget();
    const key = id.slice(id.indexOf(":") + 1);
    if (id.startsWith("run:")) {
      const run = shared.runs.threads.get(key);
      if (run) return { id, name: globalThis.DuomuI18n?.t("qt.thisRun") ?? "这串回复", sub: globalThis.DuomuI18n?.t("qt.mainChatName") ?? "和 Duomu 对话", hash: duomuMainRoute.home, form: (0, shared.$)("#run-composer"), scope: key, node: shared.sup?.router?.machine || "" };
    }
    if (id.startsWith("p:")) {
      const agent = (0, shared.find)(key);
      if (agent?.is_agent || (agent && feedbackOrigin === id)) return { id, name: agent.is_agent ? (0, shared.title)(agent) : (0, shared.termName)(agent), sub: `${shared.KIND_LABEL[agent.kind] || agent.kind || (globalThis.DuomuI18n?.t("status.shell") ?? "终端")} · ${(0, shared.machineName)(agent.machine)} · ${(0, shared.tilde)(agent.cwd)}`,
        hash: "#/p/" + encodeURIComponent(key), form: (0, shared.$)("#composer"), scope: key, node: paneDraftMachine(key), glyph: (0, shared.glyph)(agent) };
    }
    if (id.startsWith("x:")) {
      const session = shared.ext.find((e) => e.id === key && e.can_send);
      if (session) return { id, name: (0, shared.extName)(session), sub: `${shared.KIND_LABEL[session.kind] || session.kind} · ${(0, shared.machineName)(session.machine)} · ${(0, shared.tilde)(session.cwd)}`,
        hash: "#/x/" + encodeURIComponent(key), form: (0, shared.$)("#x-composer"), scope: key, node: extDraftMachine(session) };
    }
    return null;
  }
  async function prepareFeedback(...ids) {
    if (ids.some((id) => id === "collie" || id.startsWith("run:"))) await (0, shared.loadTargetDefault)();
  }
  const feedbackDraft = (t) => t?.form?._optDraft?.() || t?.form._draftFor(t.scope, t.node);
  const quoteTargetRow = document.createElement("div"), quoteTargetMenu = document.createElement("div");
  quoteTargetRow.className = "qt-row";
  quoteTargetRow.hidden = true;
  const brandIcon = () => typeof document !== "undefined" && document.documentElement?.dataset?.theme === "dark" ? "icon-dark.svg" : "icon.svg";
  quoteTargetRow.innerHTML = `<span data-i18n="qt.sendTo">${globalThis.DuomuI18n?.t("qt.sendTo") ?? "意见发到"}</span><button type="button" class="qt-to" aria-haspopup="dialog" aria-expanded="false"><img src="${brandIcon()}" alt="" hidden><span></span>${(0, shared.ico)("chevron-down")}</button><span class="qt-n"></span>`;
  // Below the body, next to the composer: showing it must not push the text being selected.
  (0, shared.$)("#fv-body").after(quoteTargetRow);
  quoteTargetMenu.className = "qt-menu";
  quoteTargetMenu.hidden = true;
  quoteTargetMenu.setAttribute("role", "dialog");
  quoteTargetMenu.setAttribute("data-i18n-aria", "qt.menuAria");
  quoteTargetMenu.setAttribute("aria-label", globalThis.DuomuI18n?.t("qt.menuAria") ?? "意见发到哪个会话");
  document.body.append(quoteTargetMenu);

  function drawFeedback() {
    const t = describeFeedback(feedbackTarget);
    const list = (feedbackDraft(t)?.quotes || []).filter((q) => q.kind !== "chat");
    if (quoteSelection.pending()) closeFeedbackToast?.();
    const cur = shared.fvCur;
    const seen = cur?.version && (0, shared.$)("#app").classList.contains("has-file");
    quoteTargetRow.hidden = !seen || (!list.length && quoteSelection.pending()?.cur !== cur);
    // Mobile bottom overlays (selection bar, toast, menu) lift above the row while it shows.
    (0, shared.$)("#app").classList.toggle("has-qt-row", !quoteTargetRow.hidden);
    if (!seen) return;
    const currentCount = list.filter((q) => shared.fileQuotes.fileKey(q) === shared.fileQuotes.fileKey(cur)).length;
    (0, shared.$)(".qt-to img", quoteTargetRow).hidden = t?.id !== "collie";
    (0, shared.$)(".qt-to span", quoteTargetRow).textContent = t?.name || (globalThis.DuomuI18n?.t("qt.chooseSession") ?? "选择会话");
    const totalPart = list.length > currentCount ? (globalThis.DuomuI18n?.t("qt.quotedTotal", { n: list.length }) ?? `（共 ${list.length} 段）`) : "";
    (0, shared.$)(".qt-n", quoteTargetRow).innerHTML = list.length ? (globalThis.DuomuI18n?.t("qt.quotedCount", { cur: currentCount, total: totalPart }) ?? `已引用 <b>${currentCount}</b> 段${totalPart}`) : "";
    if (cur.kind !== "lark") (0, shared.$)("#fv-wide").href = feedbackFileLink(cur.reqPath, cur.machine, cur.sameMachine, Boolean(cur.diffOn));
    shared.fileQuotes.mark(cur, list);
  }
  const feedbackFileLink = (path, machine, sameMachine = false, diff = false) => (0, shared.wideFileHash)(path, machine,
    feedbackTarget ? { from: feedbackTab, target: feedbackTarget } : null, sameMachine, false, diff);

  function closeFeedbackMenu(focus = false) {
    quoteTargetMenu.hidden = true;
    (0, shared.untrackOverlay)(quoteTargetMenu);
    (0, shared.$)(".qt-to", quoteTargetRow).setAttribute("aria-expanded", "false");
    if (focus) (0, shared.$)(".qt-to", quoteTargetRow).focus({ preventScroll: true });
  }
  function openFeedbackMenu() {
    const anchor = (0, shared.$)(".qt-to", quoteTargetRow);
    if (!anchor.getClientRects().length) return false;
    closeFeedbackToast?.();
    const ids = new Set([feedbackOrigin, "collie", ...shared.state.agents.filter((a) => !(0, shared.isLocalRouter)(a)).map((a) => "p:" + a.pane_id)]);
    const choices = [...ids].filter(Boolean).map(describeFeedback).filter(Boolean);
    quoteTargetMenu.innerHTML = `<h5>${globalThis.DuomuI18n?.t("qt.menuAria") ?? "意见发到哪个会话"}</h5>` + choices.map((t) => `
      <button type="button" class="item" data-feedback="${(0, shared.esc)(t.id)}" aria-pressed="${t.id === feedbackTarget}">
        <span class="glyph">${t.id === "collie" ? `<img src="${brandIcon()}" alt="">` : t.glyph || (0, shared.ico)("message-square-text")}</span>
        <span class="body"><span class="name">${(0, shared.esc)(t.name)}</span><span class="sub">${(0, shared.esc)(t.sub)}</span></span>
        <span class="tick">${(0, shared.ico)("check")}</span>
      </button>`).join("") + `<p>${globalThis.DuomuI18n?.t("qt.menuNote") ?? "已引用的段落会移到选中的会话。原有文字和附件留在各自的草稿里。"}</p>`;
    quoteTargetMenu.hidden = false;
    const r = anchor.getBoundingClientRect();
    anchor.setAttribute("aria-expanded", "true");
    quoteTargetMenu.style.left = Math.max(8, Math.min(r.left, innerWidth - quoteTargetMenu.offsetWidth - 8)) + "px";
    quoteTargetMenu.style.top = Math.max(8, r.top - quoteTargetMenu.offsetHeight - 6) + "px";
    ((0, shared.$)('[aria-pressed="true"]', quoteTargetMenu) || (0, shared.$)("button", quoteTargetMenu))?.focus({ preventScroll: true });
    (0, shared.trackOverlay)(quoteTargetMenu, openFeedbackMenu, closeFeedbackMenu);
  }
  (0, shared.$)(".qt-to", quoteTargetRow).addEventListener("click", () => {
    if (quoteTargetMenu.hidden) openFeedbackMenu();
    else closeFeedbackMenu(true);
  });
  quoteTargetMenu.addEventListener("click", async (e) => {
    const nextId = e.target.closest("[data-feedback]")?.dataset.feedback;
    if (!nextId) return;
    if (nextId === feedbackTarget) { closeFeedbackMenu(true); return; }
    const seq = shared.fileSeq, previous = feedbackTarget, menuState = history.state;
    const current = () => !quoteTargetMenu.hidden && history.state === menuState && seq === shared.fileSeq && feedbackTarget === previous;
    await prepareFeedback(previous, nextId);
    if (!current()) return;
    const prev = describeFeedback(previous), next = describeFeedback(nextId);
    if (!next) { closeFeedbackMenu(true); return; }
    const from = feedbackDraft(prev), to = feedbackDraft(next);
    await Promise.all([from?.loading, to?.loading]);
    if (!current()) return;
    const moved = (from?.quotes || []).filter((q) => q.kind !== "chat");
    if (moved.length) {
      to.quotes = to.quotes.concat(moved);
      from.quotes = from.quotes.filter((q) => q.kind === "chat");
      prev.form._refreshQuotes(from);
      next.form._refreshQuotes(to);
    }
    feedbackTarget = nextId;
    drawFeedback();
    const narrow = (0, shared.narrow)();
    const replaceMenu = moved.length && !narrow && location.hash !== next.hash;
    if (!replaceMenu) closeFeedbackMenu(true);
    if (moved.length) {
      if (!narrow) focusFeedback(next, undefined, replaceMenu);
      const movedMsg = globalThis.DuomuI18n?.t("qt.movedTo", { name: next.name }) ?? `引用改发到「${next.name}」`;
      if (narrow) showFeedbackToast(movedMsg, next, moved.at(-1).id);
      else (0, shared.toast)(movedMsg);
    }
  });
  document.addEventListener("pointerdown", (e) => {
    if (!e.target.closest(".qt-menu, .qt-to")) closeFeedbackMenu();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && !quoteTargetMenu.hidden) { e.preventDefault(); closeFeedbackMenu(true); }
  });

  function focusFeedback(t, id, replaceMenu = false) {
    if ((0, shared.narrow)() && (0, shared.$)("#app").classList.contains("has-file")) {
      // Keep the existing file history entry so back and forward still work.
      if (location.hash === t.hash && (!t.id.startsWith("run:") || t.scope === shared.runOpen?.root) && history.state?.file) {
        addEventListener("popstate", () => t.form._refreshQuotes(feedbackDraft(t), id), { once: true });
        (0, shared.dismissFile)();
        return;
      }
      (0, shared.closeFilePane)();
    }
    if (location.hash !== t.hash) {
      (0, shared.discardForwardFiles)();
      const duomuIdx = shared.navCur + (replaceMenu ? 0 : 1);
      const file = (0, shared.$)("#app").classList.contains("has-file") && (0, shared.carryFilePane)(duomuIdx);
      history[replaceMenu ? "replaceState" : "pushState"]({ duomuIdx, duomuPrev: shared.navHash, ...(file && { file }) }, "", t.hash);
      keepFeedbackFile = !!file;
      try { (0, shared.route)(); } finally { keepFeedbackFile = false; }
    }
    if (t.id.startsWith("run:") && shared.runOpen?.root !== t.scope) (0, shared.openRun)(t.scope, "", false, { keepFile: true });
    if (t.form.id === "composer" && (0, shared.curMode)() !== "chat") (0, shared.setMode)("chat");
    t.form._refreshQuotes(feedbackDraft(t), id);
  }
  function showFeedbackToast(message, t, id) {
    closeFeedbackToast?.();
    closeFeedbackToast = (0, shared.toast)(message, "", { nearFile: true, action: { label: globalThis.DuomuI18n?.t("qt.backToWrite") ?? "回去写意见", onClick: () => focusFeedback(t, id) } });
  }

  const targetKind = (id = "") => id === "collie" ? "super" : id.startsWith("run:") ? "topic" : id.startsWith("p:") ? "pane" : id.startsWith("x:") ? "ext" : "super";
  function addFeedback(q, t, fromWide = false, { focusQuoteNote = true } = {}) {
    const draft = feedbackDraft(t);
    q.id = [...crypto.getRandomValues(new Uint32Array(2))].map((n) => n.toString(16)).join("-");
    draft.quotes.push(q);
    t.form._refreshQuotes(draft);
    if (t.form.id === "super-composer") t.form._revealQuote(q.id);
    drawFeedback();
    if (!focusQuoteNote) {
      if (!fromWide) focusFeedback(t);
      return;
    }
    if ((0, shared.narrow)() || fromWide) showFeedbackToast(globalThis.DuomuI18n?.t("qt.addedToast", { where: shared.fileQuotes.where(q), name: t.name }) ?? `已引用${shared.fileQuotes.where(q)} · 发到「${t.name}」`, t, q.id);
    else focusFeedback(t, q.id);
  }
  const sendFeedback = shared.fileQuotes.relay(feedbackTab, async (q, id, until, meta) => {
    if (!shared.booted || (0, shared.$)("#app").hidden || shared.view === "file" || typeof id !== "string" || !shared.fileQuotes.validQuote(q)) return false;
    await prepareFeedback(id);
    if (Date.now() >= until || (0, shared.$)("#app").hidden || shared.view === "file") return false;
    const t = describeFeedback(id);
    if (!t) return false;
    const draft = feedbackDraft(t);
    await draft?.loading;
    if (Date.now() >= until || (0, shared.$)("#app").hidden || shared.view === "file") return false;
    const draftText = typeof meta?.draftText === "string" ? meta.draftText.trim() : "";
    addFeedback(q, t, true, { focusQuoteNote: !draftText });
    if (draftText) {
      const appendText = (cur, next) => globalThis.duomuPromptLibrary?.append
        ? globalThis.duomuPromptLibrary.append(cur, next)
        : (cur ? `${cur}\n${next}` : next);
      const input = t.form?.querySelector?.("textarea");
      const activeDraft = t.form?._optDraft?.() || t.form?._selectDraft?.();
      if (input && activeDraft === draft && !input.disabled && !input.readOnly) {
        input.value = appendText(input.value, draftText);
        input.dispatchEvent(new Event("input", { bubbles: true }));
        if (t.form.getClientRects().length) {
          input.focus({ preventScroll: true });
          const end = input.value.length;
          try { input.setSelectionRange?.(end, end); } catch {}
        }
      } else if (draft) {
        draft.text = appendText(draft.text || "", draftText);
        t.form._refreshQuotes(draft);
      }
      if (!t.form.getClientRects().length) {
        showFeedbackToast(globalThis.DuomuI18n?.t("qt.addedToast", { where: shared.fileQuotes.where(q), name: t.name }) ?? `已引用${shared.fileQuotes.where(q)} · 发到「${t.name}」`, t, q.id);
      }
    }
    return true;
  });
  const copySelection = async (text, message) => { await (0, shared.copy)(text); (0, shared.toast)(message); };
  const quoteSelection = shared.fileQuotes.bindSelection({
    current: () => shared.view === "file" ? shared.rvCur : (0, shared.$)("#app").classList.contains("has-file") ? shared.fvCur : null,
    getView: () => shared.view, copy: copySelection, changed: drawFeedback, icon: shared.ico,
    promptAction: async (id, text, fileQuote, from) => {
      if (typeof shared.promptAction !== "function") return;
      const pb = window.duomuPromptButtons;
      const item = pb?.item?.(id);
      if (!item || !item.enabled) return;
      const mode = pb?.modeForSurface?.(id, "selection") || pb?.modeOf?.(id);
      if (mode === "preview" || !fileQuote) return shared.promptAction(id, text);
      if (from === "file") {
        const kind = targetKind(wideFeedback?.target || "collie");
        const inst = pb?.instruction?.(id, kind) || "";
        const fields = pb?.fieldsOf?.(id) || [];
        const hasFields = (mode === "fill" || fields.length > 0) && (globalThis.duomuPromptLibrary?.fields?.(inst)?.length || 0) > 0;
        const deliverWide = async (resolvedInst) => {
          const delivered = await sendFeedback(wideFeedback.from, wideFeedback.target, { ...fileQuote }, resolvedInst ? { draftText: resolvedInst } : undefined);
          if (delivered) (0, shared.toast)(globalThis.DuomuI18n?.t("qt.sentToOrigTab") ?? "已引用到原标签页的输入框");
          else {
            const formatted = shared.fileQuotes.format([fileQuote], resolvedInst);
            const copiedMsg = globalThis.DuomuI18n?.t("qt.copiedWithSource") ?? "已复制带出处的引用";
            try { await copySelection(formatted, copiedMsg); }
            catch (err) {
              (0, shared.toast)(err.message, "attn", { action: { label: globalThis.DuomuI18n?.t("qt.copyWithSource") ?? "复制带出处的引用", onClick: () => copySelection(formatted, copiedMsg) } });
            }
          }
        };
        if (hasFields && typeof shared.openBuiltinPromptFill === "function") {
          shared.openBuiltinPromptFill(
            { form: document.body, input: document.createElement("textarea") },
            inst,
            {
              title: pb?.label?.(id) || id,
              fields,
              onConfirm: (resolved) => { void deliverWide(resolved); },
            },
          );
          return;
        }
        await deliverWide(inst);
        return;
      }
      const seq = shared.fileSeq, targetId = feedbackTarget;
      await prepareFeedback(targetId);
      if (seq !== shared.fileSeq || feedbackTarget !== targetId) return;
      const t = describeFeedback(targetId);
      if (!t) throw new Error(globalThis.DuomuI18n?.t("qt.chooseTargetErr") ?? "请选择意见发到哪个会话");
      const kind = targetKind(t.id);
      return shared.promptAction(id, text, kind, null, null, null, {
        targetForm: t.form,
        nativeQuote: async () => {
          addFeedback({ ...fileQuote }, t, false, { focusQuoteNote: false });
          return true;
        },
      });
    },
    add: async (q, from) => {
      if (from === "file") {
        const delivered = await sendFeedback(wideFeedback.from, wideFeedback.target, q);
        if (delivered) (0, shared.toast)(globalThis.DuomuI18n?.t("qt.sentToOrigTab") ?? "已引用到原标签页的输入框");
        else {
          const text = shared.fileQuotes.format([q]);
          const copiedMsg = globalThis.DuomuI18n?.t("qt.copiedWithSource") ?? "已复制带出处的引用";
          try { await copySelection(text, copiedMsg); }
          catch (err) {
            (0, shared.toast)(err.message, "attn", { action: { label: globalThis.DuomuI18n?.t("qt.copyWithSource") ?? "复制带出处的引用", onClick: () => copySelection(text, copiedMsg) } });
          }
        }
        return;
      }
      const seq = shared.fileSeq, id = feedbackTarget;
      await prepareFeedback(id);
      if (seq !== shared.fileSeq || feedbackTarget !== id) return;
      const t = describeFeedback(id);
      if (!t) throw new Error(globalThis.DuomuI18n?.t("qt.chooseTargetErr") ?? "请选择意见发到哪个会话");
      addFeedback(q, t);
    },
  });

  const quoteVersion = (f) => /^[0-9a-f]{7}$/.test(f.version) ? f.version : shared.fileQuotes.version(f.blob);
  async function readQuoteFile(f) {
    if (!f.blob) return { text: "", version: "" };
    const [text, version] = await Promise.all([f.blob.text(), Promise.resolve().then(() => quoteVersion(f)).catch((err) => {
      console.warn("读取文件版本：", err);
      return "";
    })]);
    return { text, version };
  }
  function initQuoteFile(cur, f, body, text, version, prefix) {
    const partial = Boolean(f.blob && f.size > f.blob.size);
    Object.assign(cur, { version, partial, body, source: f.kind === "html" ? text : "", node: (0, shared.machineName)(cur.machine), at: new Date().toISOString(),
      onError: (err) => (0, shared.toast)(err.message, "attn") });
    cur.setVersion = (next) => {
      if (!next) return;
      cur.version = next;
      const meta = (0, shared.$)("#" + prefix + "-path");
      const label = (0, shared.$)(".fv-ver", meta);
      if (label) label.textContent = shared.fileQuotes.versionLabel(cur);
      else meta.append(" · ", Object.assign(document.createElement("span"), { className: "fv-ver", textContent: shared.fileQuotes.versionLabel(cur) }));
      (0, shared.updateFeedbackVersion)(cur, next);
    };
    cur.setVersion(version);
  }
  function bindQuoteRoot(cur, prefix) {
    cur.root = (0, shared.$)("#" + prefix + "-code-src");
    cur.code = cur.body.classList.contains("is-code");
    if (cur.code) cur.lines = shared.fileQuotes.codeLineTexts(cur.root);
    drawFeedback();
  }
  const quoteDrafts = function* () {
    for (const form of (0, shared.$$)("form.composer")) {
      for (const draft of form._quoteDrafts?.() || []) {
        if (draft.quotes.length) yield { form, draft };
      }
    }
  };
});
