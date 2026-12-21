duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get extMessageRow() { return extMessageRow; },
    get quoteSelectionToDuomu() { return quoteSelectionToDuomu; },
    get quoteMessageToMain() { return quoteMessageToMain; },
    get isQuotedToMain() { return isQuotedToMain; },
    get completedExternalSessions() { return completedExternalSessions; },
    get notifyExternalCompletions() { return notifyExternalCompletions; },
    get showExternalResult() { return showExternalResult; },
    get revealExternalResultInThread() { return revealExternalResultInThread; },
  };

  const tx = (key, params, fallback) => globalThis.DuomuI18n?.t(key, params) ?? fallback;
  const externalName = (item, fallback = "") => {
    const name = item ? (0, shared.extName)(item) : "";
    return name || item?.id || item?.session || fallback;
  };
  const externalKey = (item) => item.session
    ? (0, shared.markKey)(item.machine || "", item.kind || "", item.session)
    : [item.hub || "", item.machine || "", item.kind || "", item.id].join("|");

  const QUOTE_DONE_MS = 2200;
  const quotedDone = new Map(); // virtualId -> timer id
  const isQuotedToMain = (id) => !!id && quotedDone.has(id);

  // Side-session messages (worker, external, history) share one wrapper and
  // reuse the main chat's action bar without pin.
  function extMessageRow(msg, index, className, body, virtualId = "", opts = {}) {
    const user = msg.kind === "user";
    const at = msg.at ? (+new Date(msg.at) || 0) : 0;
    let actions = "";
    if (virtualId) {
      if (typeof shared.sideMsgActs === "function") {
        actions = (0, shared.sideMsgActs)(virtualId, { user, at, text: msg.text, done: isQuotedToMain(virtualId) });
      } else if (!user && typeof shared.nonMainShare?.shareActHTML === "function") {
        const share = (0, shared.nonMainShare.shareActHTML)(msg);
        if (share) actions = `<div class="msg-acts">${share}</div>`;
      }
    }
    const dataId = virtualId ? ` data-id="${(0, shared.esc)(virtualId)}"` : "";
    const dataExt = opts?.ext === false ? "" : ` data-x-msg="${index}"`;
    const locAttr = msg.loc ? ` data-loc-at="${msg.loc.at}" data-loc-part="${msg.loc.part || 0}"` : "";
    const fullAt = at && typeof shared.fullTime === "function" ? (0, shared.fullTime)(at) : "";
    const tip = fullAt ? ` title="${(0, shared.esc)(fullAt)}"` : "";
    return `<div class="ext-msg-wrap${user ? " is-user" : ""}"><div class="${className}"${dataExt}${dataId}${locAttr}${tip}>${body}</div>${actions}</div>`;
  }

  function cleanWho(raw) {
    const clean = (0, shared.plainLine)(raw).replace(/[：:]/g, " ").replace(/\s+/g, " ").trim();
    return clean.length > 40 ? clean.slice(0, 39) + "…" : clean;
  }
  function sourceWho(name) {
    return cleanWho(tx("ext.quoteSource", { name }, `外部会话 · ${name}`));
  }
  function externalQuoteWho(item) {
    return sourceWho(externalName(item));
  }
  function paneQuoteWho() {
    const v = shared.find?.(shared.current);
    const name = v ? (shared.title?.(v) || v.name || shared.KIND_LABEL?.[v.kind] || v.kind || "") : "";
    // A separate template without the {name} slot avoids a dangling separator
    // ("终端会话 ·") when no title can be resolved.
    if (!name) return tx("ext.quoteSourcePaneGeneric", null, "终端会话");
    return cleanWho(tx("ext.quoteSourcePane", { name }, `终端会话 · ${name}`));
  }

  function completedExternalSessions(previous, next) {
    const before = new Map(previous.map((item) => [externalKey(item), item]));
    const owned = typeof shared.duomuExternalSessionSet === "function" ? (0, shared.duomuExternalSessionSet)() : null;
    const isDuomu = typeof shared.isDuomuExternal === "function" ? (0, shared.isDuomuExternal) : null;
    return next.filter((item) => {
      if (isDuomu && isDuomu(item, owned)) return false;
      const beforeStatus = before.get(externalKey(item))?.status;
      return item.status === "idle" && (beforeStatus === "working" || beforeStatus === "waiting");
    });
  }

  let completionPrimed = false;
  function notifyExternalCompletions(previous, next) {
    const completed = completedExternalSessions(previous, next);
    if (!completionPrimed) {
      completionPrimed = true;
      return completed;
    }
    for (const item of completed) {
      const name = externalName(item);
      (0, shared.toast)(tx("ext.completed", { name }, `外部会话「${name}」已完成本轮`), "", {
        action: {
          label: tx("ext.viewResult", null, "查看结果 →"),
          onClick: () => Promise.resolve().then(() => showExternalResult(item.id)),
        },
      });
    }
    return completed;
  }

  function gotoDuomu() {
    if (shared.view !== "collie") {
      location.hash = "#/collie";
      (0, shared.route)();
    }
  }
  function extSourceWho() {
    const cur = shared.extCur || "";
    if (cur.startsWith("h:")) {
      // Prefer the same canonical name the history header uses; fall back to a
      // generic, identifier-free label when the record is gone.
      const hist = shared.historyEntry?.(cur.slice(2));
      const name = hist
        ? (shared.histName?.(hist) || (0, shared.extName)(hist))
        : tx("hist.endedTitle", null, "已结束的会话");
      return sourceWho(name);
    }
    return externalQuoteWho(shared.ext.find((row) => row.id === cur) || { id: cur });
  }
  function sessionQuoteSource(session) {
    return (0, shared.nonMainShare.sessionSourceLabels)(session?.name || "");
  }
  function setQuoteDoneVisual(button, done) {
    if (!button) return;
    button.classList.toggle("done", done);
    const svg = button.querySelector(":scope > svg");
    if (done) {
      if (svg) svg.outerHTML = (0, shared.ico)("check");
      button.querySelector(":scope > .re-dest")?.remove();
    } else {
      if (svg && shared.ICON_QUOTE) svg.outerHTML = shared.ICON_QUOTE;
      if (!button.querySelector(":scope > .re-dest")) {
        const target = button.querySelector(":scope > svg");
        target?.insertAdjacentHTML("afterend", `<span class="re-dest" aria-hidden="true">${(0, shared.ico)("arrow-up-right")}</span>`);
      }
    }
  }
  // Keep the quote destination tooltip below the action row unless the bottom
  // viewport edge leaves too little room, in which case place it beside the
  // button so it never obscures the message body.
  function positionQuoteTip(event) {
    const btn = event.target?.closest?.(".re-to-main");
    if (!btn || btn.classList.contains("done")) return;
    const scroller = btn.closest("#thread") || btn.closest(".viewer");
    const limit = scroller ? Math.min(window.innerHeight || Infinity, scroller.getBoundingClientRect().bottom) : (window.innerHeight || Infinity);
    const spaceBelow = limit - btn.getBoundingClientRect().bottom;
    btn.classList.toggle("tip-side", spaceBelow < 72);
  }
  document.addEventListener("pointerover", positionQuoteTip);
  document.addEventListener("focusin", positionQuoteTip);
  // Action-bar quote on a non-main message: stage it in the main Duomu
  // composer without leaving the current session, flip the button to a check,
  // and offer a toast jump.
  function quoteMessageToMain(msg, session, button, virtualId = "") {
    const text = String(msg?.text || "").trim();
    if (!text) return;
    const { who, label } = sessionQuoteSource(session);
    (0, shared.setReply)({ who, label, text }, { focus: false });
    if (virtualId) {
      clearTimeout(quotedDone.get(virtualId));
      setQuoteDoneVisual(button, true);
      const timer = setTimeout(() => {
        quotedDone.delete(virtualId);
        const current = document.querySelector?.(`.re-to-main[data-quote-main="${virtualId}"]`) || button;
        setQuoteDoneVisual(current, false);
      }, QUOTE_DONE_MS);
      quotedDone.set(virtualId, timer);
    }
    (0, shared.toast)(tx("msg.quotedToMainToast", null, "已引用到主会话"), "", {
      action: {
        label: tx("msg.quotedToMainGo", null, "前往 →"),
        onClick: () => {
          gotoDuomu();
          const input = (0, shared.$)("#super-input");
          if (input) {
            input.focus({ preventScroll: true });
            const end = input.value.length;
            try { input.setSelectionRange?.(end, end); } catch {}
          }
        },
      },
    });
  }
  // Non-main surfaces carry the selection to the main Duomu composer,
  // naming the session it came from; label prefixes that name (a side chat).
  function quoteSelectionToDuomu(text, label = "") {
    const source = shared.view === "pane" ? paneQuoteWho() : extSourceWho();
    const who = label ? `${label} · ${source}` : source;
    gotoDuomu();
    (0, shared.setReply)({ who, text });
  }

  const RESULT_WAIT_MS = 10000, REVEAL_MS = 1600;
  let pendingResult = null, activeReveal = null;
  const resultHash = (id) => "#/x/" + encodeURIComponent(id);

  function resultMissing(id) {
    const item = shared.ext.find((row) => row.id === id), name = externalName(item, id);
    (0, shared.toast)(tx("ext.noResult", { name }, `外部会话「${name}」没有找到结论消息`), "attn");
  }

  function clearPendingResult() {
    if (pendingResult?.timer) clearTimeout(pendingResult.timer);
    pendingResult = null;
  }

  function resultRows(el) {
    if (!Array.isArray(el?._renderedMsgs)) return [];
    return Array.from(el.querySelectorAll(":scope > .ext-msg-wrap > .msg.assistant"), (node) => {
      const index = Number(node.dataset.xMsg);
      return { node, wrap: node.closest(".ext-msg-wrap"), msg: el._renderedMsgs[index] };
    });
  }

  function activeResultRow(el, active) {
    const rows = resultRows(el);
    for (let i = rows.length - 1; i >= 0; i--) if (rows[i].msg?.text === active.text) return rows[i];
    return null;
  }

  function paintResult(row, replay) {
    row.wrap?.classList.add("acts-show");
    if (replay || !row.node.classList.contains("flash")) (0, shared.replayClass)(row.node, "flash");
  }

  function clearActiveReveal() {
    if (!activeReveal) return;
    clearTimeout(activeReveal.timer);
    const row = activeResultRow((0, shared.$)("#x-thread"), activeReveal);
    if (row) {
      row.wrap?.classList.remove("acts-show");
      row.node.classList.remove("flash");
    }
    activeReveal = null;
  }

  function showExternalResult(id) {
    const item = shared.ext.find((row) => row.id === id);
    if (!item) throw new Error(tx("ext.noResult", { name: id }, `外部会话「${id}」没有找到结论消息`));
    clearPendingResult();
    clearActiveReveal();
    const pending = { id, sourceUpdated: item.source_updated || "" };
    pending.timer = setTimeout(() => {
      if (pendingResult !== pending) return;
      pendingResult = null;
      resultMissing(id);
    }, RESULT_WAIT_MS);
    pendingResult = pending;
    if (shared.view === "ext" && shared.extCur === id) {
      revealExternalResultInThread(id, (0, shared.$)("#x-thread"));
      return;
    }
    location.hash = resultHash(id);
    (0, shared.route)();
  }

  function revealExternalResultInThread(id, el) {
    if (shared.view !== "ext" || shared.extCur !== id) return false;
    if (!pendingResult) {
      if (!activeReveal || activeReveal.id !== id) return false;
      const row = activeResultRow(el, activeReveal);
      if (row) paintResult(row, false);
      return !!row;
    }
    if (pendingResult.id !== id || !Array.isArray(el?._renderedMsgs)) return false;
    const wanted = Date.parse(pendingResult.sourceUpdated || "");
    const actual = Date.parse(el._sourceUpdated || "");
    const sourceReady = !pendingResult.sourceUpdated || Number.isFinite(wanted) && Number.isFinite(actual) && actual >= wanted;
    if (!sourceReady) return false;
    const target = resultRows(el).at(-1);
    if (!target) {
      clearPendingResult();
      resultMissing(id);
      return true;
    }
    if (!target.msg || !(target.msg.turn_ms || target.msg.turn_done)) return false;
    clearPendingResult();
    activeReveal = { id, text: target.msg.text, timer: setTimeout(clearActiveReveal, REVEAL_MS) };
    el._restore = null;
    paintResult(target, true);
    target.node.scrollIntoView({
      behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth",
      block: "center",
    });
    return true;
  }

  window.addEventListener("hashchange", () => {
    if (pendingResult && location.hash !== resultHash(pendingResult.id)) clearPendingResult();
    if (activeReveal && location.hash !== resultHash(activeReveal.id)) clearActiveReveal();
  });
});
