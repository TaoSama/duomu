duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderSuper() { return renderSuper; },
    get renderBackgroundChat() { return renderBackgroundChat; },
    get drawnSup() { return drawnSup; },
    get toggleCrewStrip() { return toggleCrewStrip; },
    get syncCrewStripVisibility() { return syncCrewStripVisibility; },
  };

  function replyOptsIn(allEntries, optWrite = null, optDraftOf = null, settledState = null) {
    const DELEGATE_LABEL = globalThis.DuomuI18n?.t("chat.delegate") ?? "交给 Duomu";
    const DELEGATE_OPT_DUP_RE = /(?:交给\s*(?:duomu|collie)|就决定交给你了|决定交给你|全权交给你|交给你(?:了|吧|办|来定|决定|来决定|判断|来判断|处理|安排|拿主意|看着办|定)|^(?:那|好|行|直接|还是)?交给你$|你来定|由你(?:来定|定|决定|来决定|判断|拿主意|做主|来做主)|你看着办|你看着定|看着办|你来判断|你判断|你来决定|你决定|你拿主意|你拍板|你来做主|你做主|都?听你的|听你安排|随你(?:定|决定|便)?|\b(?:you\s+(?:decide|choose|pick|handle\s+it|make\s+the\s+call)|your\s+(?:call|choice|judgment|discretion)|up\s+to\s+you|leave\s+it\s+to\s+you|dealer'?s\s+choice|whatever\s+you\s+(?:think|prefer|recommend))\b)/i;
    const normalizeOpt = (raw) => String(raw || "")
      .replace(/[*_`~]/g, "")
      .trim()
      .replace(/^[「『"'\[\(（【]+|[」』"'\])）】.。!！?？:：;；…~～]+$/g, "")
      .replace(/\s+/g, " ")
      .trim()
      .toLowerCase();
    const canDelegate = (opts) => opts.length >= 2 && !opts.some((o) => DELEGATE_OPT_DUP_RE.test(normalizeOpt(o)));
    const clipDraft = (s, max = 16) => {
      const clean = String(s || "").replace(/\s+/g, " ").trim();
      return clean.length > max ? clean.slice(0, max) + "…" : clean;
    };
    const settledHumanText = (raw) => {
      let t = String(raw || "");
      const cut = t.indexOf("\n\n[The human picked");
      if (cut >= 0) t = t.slice(0, cut);
      const att = t.lastIndexOf("附件：\n");
      if (att >= 0) t = (t.slice(0, att).trim() + " 📎").trim();
      return t.replace(/\s+/g, " ").trim();
    };
    const clipSettled = (s, max = 60) => {
      const chars = Array.from(String(s || ""));
      return chars.length > max ? chars.slice(0, max - 1).join("") + "…" : String(s || "");
    };
    const PAW_SVG = '<svg class="reply-delegate-paw" viewBox="0 0 24 24" aria-hidden="true"><g transform="rotate(-16 12 12)"><ellipse cx="4.1" cy="11.5" rx="2.1" ry="2.55" transform="rotate(-16 4.1 11.5)"/><ellipse cx="8.7" cy="6.2" rx="2.1" ry="2.65" transform="rotate(-6 8.7 6.2)"/><ellipse cx="15.3" cy="6.2" rx="2.1" ry="2.65" transform="rotate(6 15.3 6.2)"/><ellipse cx="19.9" cy="11.5" rx="2.1" ry="2.55" transform="rotate(16 19.9 11.5)"/><path d="M12 11.5c2.6 0 5.3 2.4 5.6 5.1.25 2.1-1.25 3.6-3.4 3.6h-4.4c-2.15 0-3.65-1.5-3.4-3.6.3-2.7 3-5.1 5.6-5.1Z"/></g></svg>';
    const PEN_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg>';
    const SETTLED_CHECK_SVG = '<svg class="settled-pill-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>';
    // Brand paw for a chosen option: ink pads in currentColor, one coral toe via .settled-paw-coral.
    // Geometry is the 64-unit Duomu mark used by the app icon and share cards.
    const SETTLED_PAW_SVG = '<svg class="settled-paw-ico" viewBox="0 0 64 64" aria-hidden="true">'
      + '<path d="M 11.28 21.24 C 13.78 20.23 16.89 22.08 18.23 25.38 C 19.56 28.69 18.61 32.18 16.11 33.19 C 13.61 34.21 10.50 32.35 9.16 29.05 C 7.83 25.75 8.78 22.25 11.28 21.24 Z" fill="currentColor"/>'
      + '<path d="M 24.40 10.54 C 27.19 10.15 29.87 12.83 30.39 16.52 C 30.91 20.22 29.07 23.53 26.28 23.93 C 23.50 24.32 20.82 21.64 20.30 17.94 C 19.78 14.24 21.62 10.93 24.40 10.54 Z" fill="currentColor"/>'
      + '<path d="M 52.72 21.24 C 55.22 22.25 56.17 25.75 54.84 29.05 C 53.50 32.35 50.39 34.21 47.89 33.19 C 45.39 32.18 44.44 28.69 45.77 25.38 C 47.11 22.08 50.22 20.23 52.72 21.24 Z" fill="currentColor"/>'
      + '<path d="M 32.00 30.75 C 39.70 30.75 46.98 36.99 46.98 44.27 C 46.98 49.26 43.23 52.38 38.66 52.38 C 35.95 52.38 34.08 50.93 32.00 50.93 C 29.92 50.93 28.05 52.38 25.34 52.38 C 20.77 52.38 17.02 49.26 17.02 44.27 C 17.02 36.99 24.30 30.75 32.00 30.75 Z" fill="currentColor"/>'
      + '<path class="settled-paw-coral" d="M 39.60 10.54 C 42.38 10.93 44.22 14.24 43.70 17.94 C 43.18 21.64 40.50 24.32 37.72 23.93 C 34.93 23.53 33.09 20.22 33.61 16.52 C 34.13 12.83 36.81 10.15 39.60 10.54 Z"/>'
      + '</svg>';
    const SETTLED_PENCIL_SVG = '<svg class="settled-pill-ico" viewBox="0 0 24 24" aria-hidden="true"><g transform="translate(0 0.5)"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4Z"/></g></svg>';
    const SETTLED_CHEV_SVG = '<svg class="settled-chev" viewBox="0 0 24 24" aria-hidden="true"><path d="M6 9l6 6 6-6"/></svg>';
    const DISMISS_SVG = '<svg class="settled-pill-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M7 7l10 10M17 7L7 17"/></svg>';
    const trayOpen = settledState?.trayOpen;
    const dismissedAtMap = settledState?.dismissedAt;
    const justSettledMap = settledState?.justSettled;
    const fmtTime = (at) => (at && typeof shared.hhmm === "function" ? (0, shared.hhmm)(at) : "");
    const replyDismissRecord = (id) => {
      const record = dismissedAtMap?.get(id);
      return record?.kind === "reply" ? record : null;
    };
    const phoneText = (text, short) => `<span class="narrow-hide">${(0, shared.esc)(text)}</span><span class="narrow-only">${(0, shared.esc)(short)}</span>`;
    const dismissButtonHTML = (id) => {
      const label = globalThis.DuomuI18n?.t("chat.clearHintOpt") ?? "忽略提醒（不代做选择）";
      const aria = globalThis.DuomuI18n?.t("chat.replyDismissAria") ?? "忽略这条回复提醒，不代做选择";
      const text = globalThis.DuomuI18n?.t("chat.dismiss") ?? "忽略";
      return `<button type="button" class="reply-dismiss" data-reply-dismiss="${(0, shared.esc)(id)}" title="${(0, shared.esc)(label)}" aria-label="${(0, shared.esc)(aria)}">${DISMISS_SVG}<span class="reply-dismiss-txt">${(0, shared.esc)(text)}</span></button>`;
    };
    const pendById = new Map((0, shared.activePending)(true).map((p) => [p.id, p]));
    const deferredIDs = new Set((shared.sup.pinned || []).filter((p) => p.deferred).map((p) => p.id));
    // Pre-index candidate user replies by target entry id once (O(N)) instead of
    // slicing allEntries for every option/check entry (O(N^2)).
    const repliesByTarget = new Map();
    const allEntrySet = new Set();
    for (let i = 0; i < allEntries.length; i++) {
      const next = allEntries[i];
      allEntrySet.add(next);
      const targetId = next?.re?.entry;
      if (!targetId || next.role !== "user" || next.removed || next.receipt?.state === "failed") continue;
      let list = repliesByTarget.get(targetId);
      if (!list) repliesByTarget.set(targetId, list = []);
      list.push({ idx: i, entry: next });
    }
    // Include in-flight/unacknowledged optimistic sends even when viewing a history window
    // (where chatEntries() returns historyWindow.entries without pendingSays).
    for (const next of (typeof shared.pendingSays !== "undefined" && Array.isArray(shared.pendingSays) ? shared.pendingSays : [])) {
      const targetId = next?.re?.entry;
      if (!targetId || next.role !== "user" || next.removed || next.receipt?.state === "failed") continue;
      if (!next.pending && next.receipt?.state !== "unknown") continue;
      if (allEntrySet.has(next)) continue;
      let list = repliesByTarget.get(targetId);
      if (!list) repliesByTarget.set(targetId, list = []);
      list.push({ idx: Number.MAX_SAFE_INTEGER, entry: next });
    }
    const findSettledReply = (idx, id, options) => {
      if (!id) return null;
      const list = repliesByTarget.get(id);
      if (!list) return null;
      const start = idx >= 0 ? idx + 1 : 0;
      for (let i = 0; i < list.length; i++) {
        const item = list[i];
        if (item.idx >= start && shared.answersPending(item.entry, id, options)) return item.entry;
      }
      return null;
    };
    const settledLocalOf = (id) => (id && typeof shared.optSettledLocal !== "undefined" ? shared.optSettledLocal?.get?.(id) || null : null);
    const entryPending = (idx, id, options) => {
      if (!id) return false;
      if (settledLocalOf(id)) return false;
      if (deferredIDs.has(id)) return !shared.dismissedLocal.has(id) && !findSettledReply(idx, id, options);
      if (shared.sup.hasPending) return pendById.has(id);
      if (shared.dismissedLocal.has(id) || replyDismissRecord(id)) return false;
      return !findSettledReply(idx, id, options);
    };
    const renderSettledOpt = (e, opts, ans, scope, dismissed = false) => {
      const fullText = dismissed ? (globalThis.DuomuI18n?.t("chat.dismissed") ?? "已忽略") : settledHumanText(ans.text);
      if (!fullText) return "";
      const rawTrim = dismissed ? "" : String(ans.text || "").trim();
      const pickedOpt = dismissed ? "" : opts.find((o) => o.trim() === rawTrim || settledHumanText(o) === fullText) || "";
      const isCustom = !dismissed && !pickedOpt;
      const displayFull = pickedOpt || fullText;
      const clipped = clipSettled(displayFull, 60);
      const titleAttr = !dismissed && (isCustom || clipped !== displayFull) ? ` title="${(0, shared.esc)(displayFull)}"` : "";
      const isOpen = !!trayOpen?.has(`${scope}:${e.id}`);
      const pulseCls = justSettledMap?.has(e.id) ? " just-settled" : "";
      const timeText = fmtTime(ans.at);
      const showOptsLabel = globalThis.DuomuI18n?.t("chat.settledShowOpts") ?? "查看全部选项";
      const hideOptsLabel = globalThis.DuomuI18n?.t("chat.settledHideOpts") ?? "收起备选";
      const trayAria = globalThis.DuomuI18n?.t("chat.settledTrayAria") ?? "原全部备选项（只读）";
      const customNote = globalThis.DuomuI18n?.t("chat.settledCustomNote") ?? "未点预设按钮，已按上方自由回复处理";
      const trayOpts = dismissed ? [...opts, globalThis.DuomuI18n?.t("chat.writeOwn") ?? "自己写",
        ...(canDelegate(opts) ? [DELEGATE_LABEL] : [])] : opts;
      const trayChipsHTML = trayOpts.map((o) => {
        const picked = !dismissed && !isCustom && o === pickedOpt;
        return `<span class="ro-opt${picked ? " is-picked" : ""}">${picked ? SETTLED_PAW_SVG : ""}${(0, shared.esc)(o)}</span>`;
      }).join("");
      const timeHTML = timeText
        ? `<span class="settled-time">${(0, shared.esc)(timeText)}</span><span class="settled-dot" aria-hidden="true">·</span>`
        : "";
      const kind = dismissed ? "dismissed" : isCustom ? "custom" : "opt";
      const pillClass = dismissed ? "is-dismissed" : isCustom ? "is-custom" : "is-opt";
      const pillIcon = dismissed ? DISMISS_SVG : isCustom ? SETTLED_PENCIL_SVG : SETTLED_PAW_SVG;
      return `<div class="settled-block${isOpen ? " is-open" : ""}"${dismissed ? ' tabindex="-1"' : ""} data-settled-record="${(0, shared.esc)(e.id)}" data-settled-kind="${kind}">`
        + `<div class="settled-line">`
        + `<span class="settled-pill ${pillClass}${pulseCls}"${titleAttr}>${pillIcon}<span class="settled-pill-txt">${(0, shared.esc)(clipped)}</span></span>`
        + `<span class="settled-meta">${timeHTML}<button type="button" class="settled-opts-toggle" data-settled-toggle="${(0, shared.esc)(e.id)}" aria-expanded="${isOpen}"><span>${(0, shared.esc)(isOpen ? hideOptsLabel : showOptsLabel)}</span>${SETTLED_CHEV_SVG}</button></span>`
        + `</div>`
        + `<div class="settled-tray-wrap" aria-hidden="${!isOpen}"><div class="settled-tray-inner"><div class="settled-tray" aria-label="${(0, shared.esc)(trayAria)}"><div class="settled-tray-chips">${trayChipsHTML}</div>${isCustom ? `<div class="settled-tray-note">${(0, shared.esc)(customNote)}</div>` : ""}</div></div></div>`
        + `</div>`;
    };
    const renderSettledCheck = (e, ans) => {
      const pulseCls = justSettledMap?.has(e.id) ? " just-settled" : "";
      const replyText = ans ? settledHumanText(ans.text) : "";
      if (replyText) {
        const clipped = clipSettled(replyText, 60);
        const timeText = fmtTime(ans.at);
        return `<div class="settled-block" data-settled-record="${(0, shared.esc)(e.id)}" data-settled-kind="custom">`
          + `<div class="settled-line">`
          + `<span class="settled-pill is-custom${pulseCls}" title="${(0, shared.esc)(replyText)}">${SETTLED_PENCIL_SVG}<span class="settled-pill-txt">${(0, shared.esc)(clipped)}</span></span>`
          + (timeText ? `<span class="settled-meta"><span class="settled-time">${(0, shared.esc)(timeText)}</span></span>` : "")
          + `</div></div>`;
      }
      const dismissedRecord = dismissedAtMap?.get(e.id);
      const dismissedReplyAt = replyDismissRecord(e.id)?.at || "";
      const isDismissed = !!dismissedReplyAt;
      const dismissedAckAt = typeof dismissedRecord === "string" ? dismissedRecord : "";
      const ackLabel = isDismissed
        ? (globalThis.DuomuI18n?.t("chat.dismissed") ?? "已忽略")
        : (globalThis.DuomuI18n?.t("chat.ack") ?? "已看");
      const timeText = fmtTime(ans?.at || dismissedReplyAt || dismissedAckAt);
      return `<div class="settled-block"${isDismissed ? ' tabindex="-1"' : ""} data-settled-record="${(0, shared.esc)(e.id)}" data-settled-kind="${isDismissed ? "dismissed" : "check"}">`
        + `<div class="settled-line${isDismissed ? "" : " is-check"}">`
        + `<span class="settled-pill ${isDismissed ? "is-dismissed" : "is-check"}${pulseCls}">${isDismissed ? DISMISS_SVG : SETTLED_CHECK_SVG}<span class="settled-pill-txt">${(0, shared.esc)(ackLabel)}</span></span>`
        + (timeText ? `<span class="settled-meta"><span class="settled-time">${(0, shared.esc)(timeText)}</span></span>` : "")
        + `</div></div>`;
    };
    const replyOpts = (e, idx, scope = "main") => {
      if (e.ask || e.removed) return "";
      if (e.inbox_reminder?.draft && typeof shared.draftSendState === "function" && ["sent", "replaced"].includes((0, shared.draftSendState)(e))) return "";
      const deferred = deferredIDs.has(e.id);
      const deferBtn = typeof shared.deferPinButton === "function" ? (0, shared.deferPinButton)(e.id, deferred, false, "pin") : "";
      const opts = Array.isArray(e.options) ? e.options.filter((o) => typeof o === "string" && o.trim()) : [];
      if (opts.length) {
        const autoPick = !deferred && typeof shared.autoPickModel === "function"
          ? (0, shared.autoPickModel)(e, pendById.get(e.id), Date.now())
          : null;
        if (autoPick?.state === "fired" && typeof shared.renderAutoPickSettled === "function") {
          return (0, shared.renderAutoPickSettled)({ e, model: autoPick, opts, scope, trayOpen: settledState?.trayOpen, fmtTime });
        }
        if (!entryPending(idx, e.id, opts)) {
          const ans = findSettledReply(idx, e.id, opts);
          if (ans) return renderSettledOpt(e, opts, ans, scope);
          const localDecision = settledLocalOf(e.id);
          if (localDecision) {
            const la = localDecision.answer;
            if (la?.dismissed) return renderSettledOpt(e, opts, { at: la.at || "" }, scope, true);
            if (la?.choice) return renderSettledOpt(e, opts, { text: la.choice, at: la.at || "" }, scope);
            if (localDecision.status === "expired") return "";
            return renderSettledOpt(e, opts, { text: globalThis.DuomuI18n?.t("dec.done") ?? "已处理", at: la?.at || "" }, scope);
          }
          const dismissedAt = replyDismissRecord(e.id)?.at || "";
          return dismissedAt ? renderSettledOpt(e, opts, { at: dismissedAt }, scope, true) : "";
        }
        const requireChoice = ["leader-decision", "dream-skill"].includes(e.tone) || !!pendById.get(e.id)?.require_choice;
        const isBusy = typeof shared.optBusy !== "undefined" && !!shared.optBusy?.has?.(e.id);
        const disAttr = isBusy ? " disabled" : "";
        const open = !requireChoice && optWrite?.entry === e.id && optWrite?.scope === scope;
        const savedDraft = !open && !requireChoice && typeof optDraftOf === "function" ? String(optDraftOf(e.id) || "").trim() : "";
        const writeOwn = phoneText(globalThis.DuomuI18n?.t("chat.writeOwn") ?? "自己写", globalThis.DuomuI18n?.t("chat.writeOwnShort") ?? "自己写");
        const writeBody = savedDraft
          ? `<span class="draft-dot" aria-hidden="true"></span>${writeOwn}<span class="draft-preview">· ${(0, shared.esc)(clipDraft(savedDraft))}</span>`
          : writeOwn;
        const writeBtn = requireChoice ? "" : `<button type="button" class="reply-opt-write${savedDraft ? " has-draft" : ""}" data-opt-write="${(0, shared.esc)(e.id)}" aria-expanded="${open}"${disAttr}>${PEN_SVG}${writeBody}</button>`;
        const delegateBtn = requireChoice || !canDelegate(opts) ? ""
          : `<button type="button" class="reply-opt reply-opt-delegate" data-opt="${(0, shared.esc)(DELEGATE_LABEL)}" data-delegate="1" title="${(0, shared.esc)(DELEGATE_LABEL)}"${disAttr}>${PAW_SVG}${phoneText(DELEGATE_LABEL, globalThis.DuomuI18n?.t("chat.delegateShort") ?? DELEGATE_LABEL)}</button>`;
        const dismissBtn = requireChoice ? "" : (isBusy ? dismissButtonHTML(e.id).replace("<button ", "<button disabled ") : dismissButtonHTML(e.id));
        const busyDeferBtn = isBusy && deferBtn ? deferBtn.replace("<button ", "<button disabled ") : deferBtn;
        const optsHTML = `<div class="reply-opts" data-entry="${(0, shared.esc)(e.id)}"${isBusy ? ' data-busy="1"' : ""}>${opts.map((o) =>
          `<button type="button" class="reply-opt" data-opt="${(0, shared.esc)(o)}"${disAttr}>${(0, shared.esc)(o)}</button>`).join("")}<span class="reply-more">${writeBtn}${delegateBtn}${dismissBtn}${busyDeferBtn}</span></div>`;
        const autoPickLine = autoPick && (autoPick.state === "scheduled" || autoPick.state === "waiting") && typeof shared.autoPickCountdownHTML === "function"
          ? (0, shared.autoPickCountdownHTML)(autoPick)
          : "";
        return optsHTML + autoPickLine;
      }
      if (e.check && e.id) {
        if (entryPending(idx, e.id, opts)) {
          const retryBtn = e.retry_trigger
            ? (globalThis.duomuRouterRecovery?.convRetryInlineButton?.({ event: e, esc: shared.esc, ico: shared.ico }) ?? "")
            : "";
          const rowCls = retryBtn ? "reply-opts reply-check has-retry" : "reply-opts reply-check";
          const checkDeferBtn = retryBtn && typeof shared.deferPinButton === "function"
            ? (0, shared.deferPinButton)(e.id, deferred, false, true)
            : deferBtn;
          return `<div class="${rowCls}" data-entry="${(0, shared.esc)(e.id)}"><button type="button" class="reply-ack" data-ack="${(0, shared.esc)(e.id)}"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.ack") ?? "已看")}</button>${retryBtn}${dismissButtonHTML(e.id)}${checkDeferBtn}</div>`;
        }
        return renderSettledCheck(e, findSettledReply(idx, e.id, opts));
      }
      return "";
    };
    return replyOpts;
  }
  let drawnSup = null; // the snapshot the thread was last drawn from
  function renderBackgroundChat(opts) {
    (0, shared.drawBehindFile)(drawLiveChat, opts);
  }
  function drawLiveChat(opts) {
    if (shared.view === "collie") renderSuper(opts); else shared.tabShell?.parkedStale("chat");
  }
  function renderSuper(opts) {
    typeof shared.syncPromptButtons === "function" && shared.syncPromptButtons();
    (0, shared.discardCoveredDraw)(drawLiveChat);
    shared.renderRouterFailover?.();
    renderSuperMain(opts);
    (0, shared.renderRun)();
    (0, shared.syncTopicDecor)?.({ skipTaskPanel: true });
    if (typeof shared.renderTaskPanel === "function") (0, shared.renderTaskPanel)();
    (0, shared.renderResourceAlerts)();
  }
  function routerRecoveryActions(problem = false) {
    return `<div class="router-recovery-actions">
      ${problem ? `<button type="button" class="btn small ghost" data-act="router-restart">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.retryStart") ?? "重试启动")}</button>
      <button type="button" class="btn small ghost" data-router-picker="recovery">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.switchRetry") ?? "换 Agent 重试")}</button>
      <button type="button" class="btn small ghost" data-act="router-open">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.viewTerm") ?? "查看终端")}</button>` : ""}
      <button type="button" class="btn small ghost" data-router-devices>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.checkDevices") ?? "检查设备")}</button>
      <button type="button" class="btn small ghost" data-router-settings>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.agentSettings") ?? "Agent 设置")}</button>
    </div>`;
  }
  function renderRouterOnboarding(r) {
    if (r.alive || r.problem) return "";
    const pick = globalThis.DuomuI18n?.t("chat.pickAgentStart") ?? "选择 Agent 启动";
    return `<section class="router-onboarding" aria-label="${(0, shared.esc)(pick)}">
      <button type="button" class="btn" data-router-picker="start">${(0, shared.esc)(pick)}</button>
      ${routerRecoveryActions()}
    </section>`;
  }
  function renderRouterError(problem) {
    return `<div class="event error"><span class="dot failed"></span><span></span>
      <div>${(0, shared.esc)(problem)}${routerRecoveryActions(true)}</div></div>`;
  }
  const crewStrip = (0, shared.$)("#crew");
  const crewStripBox = crewStrip?.closest?.(".crew-strip") || crewStrip?.parentElement || null;
  const crewStripKey = () => "crewStrip." + ((0, shared.isMobileDevice)() ? "mobile" : "desktop");
  const crewStripShown = (key = crewStripKey()) => shared.store.get(key, key === "crewStrip.desktop") !== false;
  function syncCrewOverflow() {
    if (!crewStrip || crewStripBox?.hidden || typeof crewStrip.toggleAttribute !== "function") return;
    const { clientWidth, scrollWidth, scrollLeft } = crewStrip;
    crewStrip.toggleAttribute("data-more", clientWidth > 0 && scrollWidth - clientWidth - scrollLeft > 1);
  }
  function syncCrewStripVisibility() {
    const show = crewStripShown();
    if (crewStripBox) crewStripBox.hidden = !show;
    const btn = (0, shared.$)('#duomu-menu [data-act="crew-strip"]');
    if (btn?.setAttribute) btn.setAttribute("aria-checked", String(show));
    if (show) syncCrewOverflow();
  }
  function toggleCrewStrip() {
    const key = crewStripKey();
    shared.store.set(key, !crewStripShown(key));
    syncCrewStripVisibility();
  }
  crewStrip.addEventListener("scroll", syncCrewOverflow, { passive: true });
  crewStrip.addEventListener("click", (ev) => {
    if (!ev.target?.closest?.("[data-crew-external-toggle]")) return;
    (0, shared.toggleCrewExternal)();
    renderSuper();
  });
  if (typeof ResizeObserver === "function") new ResizeObserver(syncCrewOverflow).observe(crewStrip);
  document.fonts?.ready.then(syncCrewOverflow);
  shared.touchMQ?.addEventListener?.("change", syncCrewStripVisibility);
  addEventListener("storage", (ev) => {
    if (!ev.key || ev.key === "duomu.crewStrip.desktop" || ev.key === "duomu.crewStrip.mobile") {
      syncCrewStripVisibility();
    }
  });
  syncCrewStripVisibility();
  function tailDuomuId(entries) {
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i];
      if (e?.role === "collie" && !e.removed && e.id) return e.id;
    }
    return "";
  }
  function lastTalkId(entries) {
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i];
      if (e?.id && !e.removed && (e.role === "user" || e.role === "collie")) return e.id;
    }
    return "";
  }
  function rowHashSig(html) {
    const s = String(html || "");
    let h1 = 0x811c9dc5, h2 = 0x9e3779b1;
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i);
      h1 = Math.imul(h1 ^ c, 0x01000193);
      h2 = Math.imul(h2 ^ (c + i), 0x85ebca6b);
    }
    return s.length + ":" + (h1 >>> 0).toString(36) + ":" + (h2 >>> 0).toString(36);
  }
  const talkRowCache = new Map();
  function entryFilesSig(files) {
    if (!files?.length) return "";
    let out = "";
    for (let i = 0; i < files.length; i++) {
      const f = files[i];
      if (!f) continue;
      if (f.url) out += "u|" + f.url + "|" + (f.name || "") + "|" + (f.title || "") + "|" + (f.kind || "") + "\n";
      else out += "f|" + (f.name || "") + "|" + (f.path || "") + "|" + (f.machine || "") + "|" + (f.machine ? (0, shared.machineName)(f.machine) : "") + "|" + (f.fallback ? 1 : 0) + "\n";
    }
    return out;
  }
  function workerLinksSig(links) {
    if (!links?.length) return "";
    let out = "";
    for (let i = 0; i < links.length; i++) out += links[i][0] + "=" + links[i][1] + "\n";
    return out;
  }
  function syncPauseMenuLabel() {
    const paused = !!shared.sup?.paused;
    const label = paused
      ? (globalThis.DuomuI18n?.t("collie.menuResume") ?? "恢复投递")
      : (globalThis.DuomuI18n?.t("collie.menuPause") ?? "暂停投递");
    const iconName = paused ? "play" : "pause";
    (0, shared.$$)('[data-act="pause"]').forEach((b) => {
      (b.querySelector?.("[data-menu-label]") || b).textContent = label;
      if (b._pauseIcon === iconName || typeof shared.ico !== "function") return;
      const slot = b.querySelector?.("svg.ico, [data-menu-icon]");
      const next = (0, shared.ico)(iconName);
      if (slot && next) {
        slot.outerHTML = next;
        b._pauseIcon = iconName;
      }
    });
  }
  function renderSuperMain(opts) {
    if (shared.holdChatQuoteRender(opts)) return;
    drawnSup = shared.sup;
    const force = opts === true || !!opts?.force;
    const forceBottom = !!opts?.scrollBottom;
    const wasReadingHistory = shared.readingHistory;
    if (forceBottom) (0, shared.leaveHistory)();
    const restore = opts?.restore || null;
    const box = (0, shared.$)("#super-thread"), wk = (0, shared.$)("#super-working"), crew = crewStrip;
    const scroller = box.parentElement;
    const nearBottom = () => scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight <= shared.AT_BOTTOM_PX;
    const allEntries = (0, shared.chatEntries)();
    const read = shared.superRead.read;
    const water = shared.superRead.waterline(allEntries);
    const unread = water.unread;
    const controller = shared.mainChatScroll;
    const stickBottom = forceBottom ||
      !opts?.preserve && !wasReadingHistory && !controller.jumpPinned && !unread && nearBottom();
    const jumping = shared.flashEntry.until > Date.now();
    // Only a genuinely new tail Duomu message on an already-live, caught-up
    // view reveals its start. Cold loads (empty drawn set), history-window
    // sends and explicit bottom jumps keep the normal bottom snap instead.
    const prevTail = tailDuomuId(shared.drawn.allEntries);
    const nextTail = tailDuomuId(allEntries);
    const wasLive = shared.drawn.allEntries.length > 0 && !wasReadingHistory;
    const revealTailId = stickBottom && !jumping && wasLive && (!forceBottom || !!opts?.background)
      && lastTalkId(allEntries) === nextTail && nextTail && nextTail !== prevTail
      ? nextTail : "";
    const wasWorking = !wk.hidden, prevBusy = wasWorking ? wk.textContent : "", prevCrew = crew._html || "";
    const r = shared.sup.router || {};
    (0, shared.$)("#router-kind").textContent = shared.KIND_LABEL[r.kind] || r.kind || "";
    (0, shared.$$)('[data-router-picker="switch"]').forEach((b) => { b.disabled = !!r.handover; });
    // Where it runs, once there is more than one computer to run on.
    const where = (0, shared.$)("#router-where"), on = (shared.state.machines || []).length > 1 ? (0, shared.machineName)(r.machine) : "";
    const tags = [on, r.alias && "alias " + r.alias].filter(Boolean), whereText = tags.join("|");
    const whereKey = whereText + "|" + (globalThis.DuomuI18n?.getLang?.() || "zh");
    if (where._key !== whereKey) {
      where._key = whereKey;
      where.hidden = !whereText;
      where.innerHTML = tags.map((t) => `<span class="kind">${(0, shared.esc)(t)}</span>`).join("");
      const detail = [on && (globalThis.DuomuI18n?.t("chat.whereOn", { name: on }) ?? ("跑在 " + on + " 上")), r.alias && (globalThis.DuomuI18n?.t("chat.whereAlias", { alias: r.alias }) ?? ("用 alias " + r.alias + " 启动"))].filter(Boolean).join(globalThis.DuomuI18n?.isEn?.() ? ", " : "，");
      where.title = whereText ? (globalThis.DuomuI18n?.t("chat.whereTitle", { detail }) ?? `Duomu 自己${detail}（自动化 → 设置 → Duomu 自己）`) : "";
    }
    const st = (0, shared.$)("#router-status");
    const background = shared.quietRouterBackground(r);
    const startupPaused = Boolean(r.startup_cancelled && !r.alive);
    const failoverPhase = r.fallback?.phase;
    const failoverStatus = startupPaused ? ""
      : failoverPhase === "exhausted" ? "error"
        : failoverPhase === "rotating_same_alias" || failoverPhase === "switching" ? "working" : "";
    st.className = "status " + (failoverStatus || (startupPaused ? "asleep" : (0, shared.duomuDot)(r.status)));
    const statusHTML = failoverStatus
      ? `<span class="dot ${failoverStatus}"></span>${(0, shared.esc)(globalThis.DuomuI18n.t(failoverStatus === "error" ? "fallback.exhaustedShort" : "fallback.switchingShort"))}`
      : startupPaused
        ? `<span class="dot asleep"></span>${(0, shared.esc)(globalThis.DuomuI18n?.t("collie.startupCancelled") ?? "已暂停启动")}`
        : `<span class="dot ${(0, shared.esc)((0, shared.duomuDot)(r.status))}"></span>${(0, shared.esc)(r.switch_to ? (globalThis.DuomuI18n?.t("chat.waitingHandover") ?? "等待交接") : r.replied && !background ? (globalThis.DuomuI18n?.t("chat.wrappingUp") ?? "在收尾") : (0, shared.duomuStatus)(r.status, background))}`;
    if (st._html !== statusHTML) st.innerHTML = st._html = statusHTML;
    // While Duomu is busy, say so where the answer will appear, as the
    // other agents' sessions do; the header keeps the resting states.
    const busy = failoverStatus || r.replied || background || (shared.sup.quiet_chat && r.status === "dreaming") ? null : {
      working: globalThis.DuomuI18n?.t("chat.busy.working") ?? "Duomu 在想…",
      compacting: globalThis.DuomuI18n?.t("chat.busy.compacting") ?? "Duomu 正在压缩上下文…",
      starting: globalThis.DuomuI18n?.t("chat.busy.starting") ?? "Duomu 正在醒来…",
      blocked: globalThis.DuomuI18n?.t("chat.busy.blocked") ?? "Duomu 在等你在电脑上确认",
      dreaming: globalThis.DuomuI18n?.t("chat.busy.dreaming") ?? "Duomu 在做梦，整理完记忆会自己醒来",
    }[r.status];
    st.hidden = !!busy;
    if (busy) {
      // In Duomu's own column, where its next message will be.
      wk.className = "working-row say " + (r.status === "working" ? "working" : (0, shared.duomuDot)(r.status));
      const iconSrc = typeof document !== "undefined" && document.documentElement?.dataset?.theme === "dark" ? "/icon-dark.svg" : "/icon.svg";
      if (busy !== prevBusy) wk.innerHTML = `<span class="avatar"><img src="${iconSrc}" alt=""></span><span class="wk-t">${(0, shared.esc)(busy)}</span>`;
    }
    wk.hidden = !busy;
    box.classList.toggle("has-working", !!busy);
    const active = shared.sup.workers.filter((w) => !w.ended);
    (0, shared.$)("#router-queue").textContent = (0, shared.routerQueueSummary)(active);
    const cx = (0, shared.$)("#router-ctx");
    const cxHTML = r.handover ? (0, shared.esc)(globalThis.DuomuI18n?.t("chat.handoverCtx") ?? "正在交接记忆…") : r.alive && r.used && r.window ? (0, shared.ctxHTML)(r.context || 0, r.used, r.window) : "";
    if (cx._html !== cxHTML) cx.innerHTML = cx._html = cxHTML;
    cx.classList.toggle("warn", !!r.handover || (r.rotate_at > 0 && r.context >= r.rotate_at - 10));
    cx.title = r.rotate_at > 0 ? (globalThis.DuomuI18n?.t("chat.ctxTitleRotate", { pct: r.rotate_at }) ?? `用到 ${r.rotate_at}% 时，Duomu 会把要记住的事写进 memory/，然后换一个新会话`) : (globalThis.DuomuI18n?.t("chat.ctxTitleOff") ?? "自动换会话已关闭（自动化 → 设置）");
    (0, shared.renderRouterModel)(r);
    syncPauseMenuLabel();

    if (shared.view === "collie") (0, shared.renderTarget)();
    const crewWorkers = shared.sup.workers.filter((w) => !w.ended || w.died_mid_turn || (w.conv && w.status === "error" && w.failed_trigger));
    const crewHTML = (0, shared.crewStripHTML)(crewWorkers);
    if (crewHTML !== prevCrew) {
      const prevScrollLeft = crew.scrollLeft || 0;
      const prevMax = Math.max(0, (crew.scrollWidth || 0) - (crew.clientWidth || 0));
      const wasAtRightEdge = prevMax > 0 && (prevMax - prevScrollLeft) <= 2;
      crew.innerHTML = crew._html = crewHTML;
      const nextMax = Math.max(0, (crew.scrollWidth || 0) - (crew.clientWidth || 0));
      crew.scrollLeft = wasAtRightEdge ? nextMax : prevScrollLeft;
      syncCrewOverflow();
    }
    const banner = (0, shared.$)("#receipt-banner");
    const bannerHTML = duomuDeliveryReceipts.banner(shared.sup.offline_receipts || [], shared.esc);
    if (banner._html !== bannerHTML) banner.innerHTML = banner._html = bannerHTML;
    banner.hidden = !bannerHTML;

    const KEYS = shared.chatRowKeys;
    const rows = [];
    const push = (html, key, flags = {}) => rows.push({ key, sig: flags.sig || rowHashSig(html), html, ...flags });
    const seenTalkKeys = new Set();
    const emptyChat = !allEntries.length;
    const quotaPaused = failoverPhase === "exhausted" || startupPaused;
    let unreadDivider = false;
    let recoveryShown = false;
    if (emptyChat) {
      const i1 = globalThis.DuomuI18n?.t("chat.idea1Prompt") ?? "看一下 ~/agent-workspace 里最近改动最多的三个项目，各派一个 agent 检查有没有失败的测试，最后给我一句话总结。";
      const i2 = globalThis.DuomuI18n?.t("chat.idea2Prompt") ?? "每天早上 9 点帮我看一下各个任务的进展，有卡住的就告诉我。";
      const i3 = globalThis.DuomuI18n?.t("chat.idea3Prompt") ?? "以后 GitHub 上有人评论 @duomu 的 issue，就派一个 agent 去复现，确认后告诉我。";
      const iconSrc = typeof document !== "undefined" && document.documentElement?.dataset?.theme === "dark" ? "/icon-dark.svg" : "/icon.svg";
      push(`<div class="hello"><img src="${iconSrc}" alt="">
        <h3>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.helloTitle") ?? "一个入口，管一群 agent")}</h3>
        <p>${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.helloDesc") ?? "把事情告诉 Duomu。它会理解上下文、拆好活，交给 Claude、Codex 或 Antigravity 在你的机器上并行去做，只在需要你决定或验收时出声。")}</p>
        ${quotaPaused ? "" : renderRouterOnboarding(r)}<div class="ideas">
          <button data-idea="${(0, shared.esc)(i1)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.idea1Label") ?? "并行检查三个项目的测试")}</button>
          <button data-idea="${(0, shared.esc)(i2)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.idea2Label") ?? "每天 9 点汇报进展")}</button>
          <button data-idea="${(0, shared.esc)(i3)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.idea3Label") ?? "把 GitHub 评论变成任务")}</button>
        </div></div>`, KEYS.hello);
    } else {
      let prev = "", lastAt = 0;
      // What a reply is about shows as a quoted line, unless it is plain
      // from what is right above: the first answer to your last message, or
      // a word on the worker whose line it follows.
      let lastUser = "", sinceUser = 0, lastEvent = "", lastDuomu = "", sinceDuomu = 0;
      (0, shared.refreshReceiptDetail)(allEntries);
      const routerError = r.problem && !quotaPaused && allEntries.findLast((e) => e.role === "event" && e.ref === shared.ROUTER && e.tone === "error" && !e.removed && e.receipt?.state !== "removed");
      shared.runs = duomuThreads.group(allEntries, shared.talkKey);
      if (typeof shared.topicFilter !== "undefined" && shared.topicFilter) {
        const eff = globalThis.duomuTopics?.effectiveTopics?.(allEntries);
        for (const e of allEntries) {
          if ((eff ? eff.get(e) : e.topic) === shared.topicFilter) shared.runs.folded.delete((0, shared.talkKey)(e));
        }
      }
      if (unread) {
        // Keep both sides of the waterline reachable when a reply run is folded.
        shared.runs.folded.delete(read.id);
        shared.runs.folded.delete(read.first_unread);
        shared.runs.folded.delete(water.firstUnread);
      }
      if (restore?.anchorId) shared.runs.folded.delete(restore.anchorId);
      if (shared.superJumpBack?.anchorId) shared.runs.folded.delete(shared.superJumpBack.anchorId);
      if (controller.jumpPinId) shared.runs.folded.delete(controller.jumpPinId);
      const pinIds = new Set((0, shared.activePinned)().filter((p) => !p.deferred || p.regular).map((p) => p.id));
      const replyOpts = replyOptsIn(
        allEntries,
        shared.optWrite,
        typeof shared.optCompose !== "undefined" ? shared.optCompose?.draftOf : null,
        { trayOpen: shared.settledTrayOpen, dismissedAt: shared.dismissedAt, justSettled: shared.justSettled },
      );
      const workerLinks = (0, shared.chatWorkerLinks)();
      shared.drawn = { allEntries, pinIds, replyOpts, workerLinks };
      const stashedEntryIDs = typeof shared.notifyStashEntryIDs === "function" ? (0, shared.notifyStashEntryIDs)() : new Set();
      const stashedByMessage = new Map();
      for (const entry of allEntries) {
        if (!entry.stashed_with || !entry.text) continue;
        const attached = stashedByMessage.get(entry.stashed_with) || [];
        attached.push(entry);
        stashedByMessage.set(entry.stashed_with, attached);
      }
      const visibleEntries = allEntries.filter((e) => {
        if (e.removed || e.receipt?.state === "removed") return false;
        if (e.stashed_with || stashedEntryIDs.has(e.id)) return false;
        if (e.ref === shared.ROUTER && e.tone === "info" && e.role !== "user" && e.role !== "collie") return false;
        if (e.role === "event" && (0, shared.workerChatter)(e)) return false;
        if (shared.runs.folded.has((0, shared.talkKey)(e))) return false;
        return true;
      });
      const visibleSet = new Set(visibleEntries);
      // Refresh topic state before rows are built: on a cold load or when a
      // new topic arrives, topicRuntime would otherwise still be empty and
      // the first paint would miss topic headers and color washes.
      (0, shared.refreshTopics)?.();
      const topicDecor = (0, shared.computeTopicDecorations)(visibleEntries);
      const quote = (e) => {
        const q = e.re;
        if (!q) return "";
        if (e.role !== "user") {
          if (q.entry && q.entry === lastUser && !sinceUser) return "";
          if (q.entry && q.entry === lastDuomu && !sinceDuomu) return "";
          if (q.worker && q.worker === lastEvent) return "";
        }
        const pane = q.worker && (0, shared.paneOf)(q.worker), past = q.worker && !pane ? (0, shared.workerHist)(q.worker, e.at) : null;
        const attr = q.entry ? `href="#" data-goto="${(0, shared.esc)(q.entry)}"` : pane ? `href="#/p/${encodeURIComponent(pane)}"` : past ? `href="#/h/${encodeURIComponent(past.id)}"` : "";
        return (0, shared.quoteLine)(q, attr);
      };
      const rowKeyOf = (e, fallbackIdx) => {
        if (e.id) return e.role === "event" ? KEYS.evt(e.id) : KEYS.msg(e.id);
        return KEYS.pending(e.client_id || e._k || ("p" + fallbackIdx));
      };
      const renderLang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const renderTheme = typeof document !== "undefined" ? (document.documentElement?.dataset?.theme || "light") : "light";
      const todayStr = new Date().toDateString();
      const bookmarkBtn = typeof shared.bookmarkActBtn === "function" ? shared.bookmarkActBtn : null;
      const workersByName = new Map();
      for (const w of shared.sup.workers || []) {
        if (!w?.name) continue;
        let list = workersByName.get(w.name);
        if (!list) workersByName.set(w.name, list = []);
        list.push({ w, createdMs: +new Date(w.created_at) });
      }
      let pendingIdx = 0;
      for (let ei = 0; ei < allEntries.length; ei++) {
        const e = allEntries[ei];
        if (!visibleSet.has(e)) continue;
        // Keep links to archived Router sessions, including older rows that
        // use a timestamp instead of an explicit h:<id> reference.
        const talk = e.role === "user" || e.role === "collie";
        const hid = talk ? "" : e.ref?.startsWith("h:") ? e.ref.slice(2)
          : (!e.ref && (e.text?.includes("换了一个新会话") || (e.text?.includes("睡一会儿") && e.text?.includes("做梦"))) ? (0, shared.routerHist)(e.at)?.id : "");
        if (shared.sup.quiet_chat && !hid && e.id !== shared.quietChatReveal && shared.quietChatEvent(e)) continue;
        // A quiet line with the time when the talk picks up again after a
        // while (or on a new day); hovering a message shows its exact time.
        const at = +new Date(e.at) || 0;
        // A new day always gets its line, even before an event (whose own
        // time has no date); talk after a pause gets one too.
        const newDay = at && lastAt && new Date(at).toDateString() !== new Date(lastAt).toDateString();
        if (at && (newDay || (talk && (!lastAt || at - lastAt > 10 * 60e3)))) {
          push(`<div class="time-sep">${(0, shared.esc)((0, shared.sepTime)(at))}</div>`,
            KEYS.sepBefore(rowKeyOf(e, pendingIdx)));
          prev = "";
        }
        if (at) lastAt = at;
        if (!unreadDivider && talk && e.id && unread &&
            duomuChatUnread.atOrAfter(e.id, water.firstUnread)) {
          unreadDivider = true;
          push(`<div class="super-unread-separator" id="super-unread-separator">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.unreadSep") ?? "未读消息")} <b>${unread}</b></div>`,
            KEYS.unread);
        }
        const decor = topicDecor.get(e) || null;
        if (decor?.start) {
          const t = shared.topicRuntime?.topics?.get(decor.topic);
          if (t) {
            const tc = `var(--topic-${t.color})`;
            const segId = e.id || e.client_id || e._k || ("p" + pendingIdx);
            push(`<div class="pt-seg" style="--tc:${tc}"><button type="button" class="pt-badge" data-pt-open="${(0, shared.esc)(decor.topic)}"><span>${(0, shared.esc)(decor.topic)}</span></button></div>`,
              KEYS.ptSeg(decor.topic, segId), { ptSeg: decor.topic });
          }
        }
        const quotaCard = globalThis.duomuRouterRecovery?.quotaCard(e, r.fallback, shared.esc);
        if (quotaCard) {
          push(quotaCard, rowKeyOf(e, pendingIdx++), decor ? { ptTopic: decor.topic, ptEnd: decor.end || null } : {});
          prev = "";
          continue;
        }
        const pinned = !!(e.id && pinIds.has(e.id));
        const leaderCard = shared.leaderCardHTML(e);
        if (leaderCard) {
          push(leaderCard, "leader:" + (e.id || rowKeyOf(e, pendingIdx++)),
            decor ? { ptTopic: decor.topic, ptEnd: decor.end || null } : {});
          prev = "";
          continue;
        }
        const cont = e.role === "collie" && prev === "collie";
        prev = e.role;
        if (e.role === "user") {
          const rk = rowKeyOf(e, pendingIdx++);
          const qHTML = quote(e);
          const moreHTML = (0, shared.runMore)(e);
          const recHTML = (0, shared.receiptHTML)(e);
          const attHTML = typeof shared.notifyStashContextHTML === "function" ? (0, shared.notifyStashContextHTML)(e, stashedByMessage.get(e.id)) : "";
          const bmHTML = e.id && bookmarkBtn ? bookmarkBtn(e.id) : "";
          const depKey = "u\0" + renderLang + "\0" + renderTheme + "\0" + todayStr
            + "\0" + (e.id || "") + "\0" + (e.at || "") + "\0" + (e.receipt?.state === "sending" ? 1 : 0)
            + "\0" + (pinned ? 1 : 0) + "\0" + qHTML + "\0" + moreHTML + "\0" + recHTML + "\0" + attHTML + "\0" + bmHTML
            + "\0" + (e.text || "");
          seenTalkKeys.add(rk);
          let cached = talkRowCache.get(rk);
          if (!cached || cached.depKey !== depKey) {
            const html = (0, shared.talkHTML)(e, { mentionEcho: true, selectable: true, quote: qHTML, pinned, more: moreHTML, receipt: recHTML, attached: attHTML });
            cached = { depKey, html, sig: rowHashSig(html) };
            talkRowCache.set(rk, cached);
          }
          push(cached.html, rk, decor ? { sig: cached.sig, ptTopic: decor.topic, ptEnd: decor.end || null } : { sig: cached.sig });
          lastUser = e.id; sinceUser = 0; lastEvent = ""; sinceDuomu++;
        } else if (e.role === "collie") {
          const rk = rowKeyOf(e, pendingIdx++);
          const qHTML = quote(e);
          const baseOpts = replyOpts(e, ei);
          const hasInlineRetry = baseOpts.includes("data-conv-retry-menu=");
          const optsHTML = baseOpts + (e.retry_trigger && !hasInlineRetry
            ? (globalThis.duomuRouterRecovery?.convRetryActions?.({ event: e, esc: shared.esc, ico: shared.ico }) ?? "")
            : "");
          const wLinks = workerLinks(e);
          const moreHTML = (0, shared.runMore)(e);
          const bmHTML = e.id && bookmarkBtn ? bookmarkBtn(e.id) : "";
          const rem = e.inbox_reminder;
          const remKey = rem ? (rem.href || "") + "|" + (rem.draft ? 1 : 0) + "|" + (typeof shared.draftSendSig === "function" ? (0, shared.draftSendSig)(e) : "") : "";
          const recallKey = e.auto_recall ? JSON.stringify(e.auto_recall) : "";
          const depKey = "c\0" + renderLang + "\0" + renderTheme + "\0" + todayStr
            + "\0" + (e.id || "") + "\0" + (e.at || "") + "\0" + (e.cwd || "") + "\0" + (e.machine || "")
            + "\0" + (cont ? 1 : 0) + "\0" + (pinned ? 1 : 0)
            + "\0" + qHTML + "\0" + optsHTML + "\0" + workerLinksSig(wLinks) + "\0" + moreHTML + "\0" + bmHTML
            + "\0" + remKey + "\0" + recallKey + "\0" + (e.retry_trigger || "") + "\0" + entryFilesSig(e.files) + "\0" + (e.text || "");
          seenTalkKeys.add(rk);
          let cached = talkRowCache.get(rk);
          if (!cached || cached.depKey !== depKey) {
            const html = (0, shared.talkHTML)(e, { selectable: true, quote: qHTML, cont, pinned, opts: optsHTML, workers: wLinks, more: moreHTML });
            cached = { depKey, html, sig: rowHashSig(html) };
            talkRowCache.set(rk, cached);
          }
          push(cached.html, rk, decor ? { sig: cached.sig, ptTopic: decor.topic, ptEnd: decor.end || null } : { sig: cached.sig });
          sinceUser++; lastEvent = ""; lastDuomu = e.id; sinceDuomu = 0;
        } else {
          lastEvent = e.ref || "";
          // Report rows carry a frozen source snapshot. Their navigation is
          // generation-safe: exact live pane id or an exact name+created_at
          // history match; never fall back to same-name/time heuristics.
          const rs = e.report_source && typeof e.report_source === "object" ? e.report_source : null;
          const rsTarget = rs && globalThis.duomuReportSource
            ? globalThis.duomuReportSource.resolve(rs, { findPane: (id) => (0, shared.find)(id), hist: shared.hist || [] })
            : null;
          const past = rs
            ? (rsTarget && rsTarget.kind === "history" ? { id: rsTarget.id } : null)
            : !hid && !e.pane_id && !e.launch_failure && e.ref && e.ref !== shared.ROUTER ? (0, shared.workerHist)(e.ref, e.at) : null;
          const pane = rs
            ? (rsTarget && rsTarget.kind === "pane" ? rsTarget.id : null)
            : e.pane_id ? (0, shared.find)(e.pane_id)?.pane_id : !hid && !past && !e.launch_failure && e.ref ? (0, shared.paneOf)(e.ref) : null;
          const quotaRotation = hid && e.text === "已在同通道换新会话接续";
          const hTitle = quotaRotation ? globalThis.DuomuI18n.t("fallback.rotationHistory") : e.text?.includes("做梦") ? (globalThis.DuomuI18n?.t("chat.histDreamTitle") ?? "翻看做梦前的对话") : (globalThis.DuomuI18n?.t("chat.histHandoverTitle") ?? "翻看交接前的对话");
          const srcTitle = (globalThis.DuomuI18n?.t("chat.viewSource") ?? "查看原会话");
          const tag = hid ? `a href="#/h/${encodeURIComponent(hid)}" title="${(0, shared.esc)(hTitle)}"`
            : past ? `a href="#/h/${encodeURIComponent(past.id)}" title="${(0, shared.esc)(rs ? srcTitle : globalThis.DuomuI18n?.t("chat.histFullTitle") ?? "看它的完整记录")}"`
            : pane ? `a href="#/p/${encodeURIComponent(pane)}"${e.pane_id || rs ? ` title="${(0, shared.esc)(srcTitle)}"` : ""}` : "div";
          // A spawn line spins only while that worker is still at it; history stays still.
          let w = null;
          if (e.tone === "spawn" && e.ref) {
            const candidates = workersByName.get(e.ref);
            if (candidates) {
              const evMs = +new Date(e.receipt?.received || e.at);
              for (let ci = 0; ci < candidates.length; ci++) {
                if (candidates[ci].createdMs <= evMs) { w = candidates[ci].w; break; }
              }
            }
          }
          const busy = w && (0, shared.workerBusy)(w);
          const st = w && (0, shared.workerStatus)(w);
          const stuck = w && !w.ended && st === "blocked";
          const tone = e.tone === "spawn" ? (st === "failed" ? "failed" : busy || stuck ? st : "unknown")
            : { blocked: "blocked", done: "done", error: "failed" }[e.tone] || "unknown";
          // A spawn line carries its worker's state, in place of a line per change.
          const state = w ? (st === "failed" ? (globalThis.DuomuI18n?.t("chat.wstate.failed") ?? "失败") : w.ended ? (globalThis.DuomuI18n?.t("chat.wstate.ended") ?? "已结束") : st === "compacting" || st === "waiting" ? shared.STATUS_LABEL[st] : busy ? (globalThis.DuomuI18n?.t("chat.wstate.running") ?? "还在跑") : stuck ? (globalThis.DuomuI18n?.t("chat.wstate.blocked") ?? "等你确认") : "") : "";
          const contents = `<span class="dot ${tone}"></span><span class="when">${(0, shared.hhmm)(e.at)}</span>`;
          const evText = globalThis.DuomuI18n?.localizeEventText?.(e.text) ?? e.text;
          const originHTML = rs ? globalThis.duomuReportSource?.originHTML(rs, (s) => (0, shared.esc)(s)) ?? "" : "";
          const text = `<span${originHTML ? ' class="report-source-body"' : ""}>${(0, shared.esc)(evText)}${(e.pane_id || rs) && pane ? (0, shared.esc)(globalThis.DuomuI18n?.t("chat.viewSourceArrow") ?? " · 查看原会话 →") : ""}${originHTML}</span>`;
          const workerState = state ? `<span class="wstate">${state}</span>` : "";
          const receipt = (0, shared.receiptHTML)(e);
          const anchor = `data-id="${(0, shared.esc)(e.id)}"`;
          if (e === routerError || receipt) {
            const topic = tag.startsWith("a ") ? `<${tag} class="event-link">${text}</a>` : text;
            if (e === routerError) {
              recoveryShown = true;
              push(`<div class="event error" ${anchor}>${contents}<div>${topic}${workerState}${receipt}${routerRecoveryActions(true)}</div></div>`,
                KEYS.evt(e.id), decor ? { ptTopic: decor.topic, ptEnd: decor.end || null } : {});
            } else {
              push(`<div class="event has-receipt" ${anchor}>${contents}<div class="event-delivery">${topic}${workerState}${receipt}</div></div>`,
                KEYS.evt(e.id), decor ? { ptTopic: decor.topic, ptEnd: decor.end || null } : {});
            }
          } else {
            // Recoverable router failures keep their original terminal/history
            // anchor on the text; the shared helper places the recovery button
            // outside the link and falls back to "" for ordinary events.
            const recoveryRow = globalThis.duomuRouterRecovery?.recoveryEventRow(
              { event: e, tag, contents, anchor, text, esc: shared.esc })
              || globalThis.duomuRouterRecovery?.convRetryEventRow?.(
                { event: e, tag, contents, anchor, text, workerState, esc: shared.esc, ico: shared.ico })
              || "";
            if (recoveryRow) {
              push(recoveryRow, KEYS.evt(e.id), decor ? { ptTopic: decor.topic, ptEnd: decor.end || null } : {});
            } else {
              push(`<${tag} class="event ${e.tone === "error" ? "error" : ""}${originHTML ? " has-source" : ""}${workerState ? " has-state" : ""}" ${anchor}>${contents}${text}${workerState}</${tag.split(" ")[0]}>`,
                KEYS.evt(e.id), decor ? { ptTopic: decor.topic, ptEnd: decor.end || null } : {});
            }
          }
        }
      }
    }
    if (r.problem && !quotaPaused && !recoveryShown) push(renderRouterError(r.problem), KEYS.routerError);
    // Everything waiting on the human, in one place, answerable right here.
    if (typeof shared.pruneSuperAsks === "function") (0, shared.pruneSuperAsks)(shared.state.agents);
    const needs = shared.state.agents.filter((a) => a.status === "blocked" && !a.quiet_ask && !a.ask_muted && !(typeof shared.mutedAsksLocal !== "undefined" && shared.mutedAsksLocal?.has(a.pane_id)));
    const mutedNeeds = shared.state.agents.filter((a) => a.status === "blocked" && !a.quiet_ask && (a.ask_muted || (typeof shared.mutedAsksLocal !== "undefined" && shared.mutedAsksLocal?.has(a.pane_id))));
    const needItems = needs.map((a) => {
      const got = shared.superAsks.get(a.pane_id);
      if (!got || Date.now() - got.at > 4000) (0, shared.loadSuperAsk)(a.pane_id);
      if (got?.a) return (0, shared.superAskHTML)(got.a, a, got.sig);
      // Its dialog is still being read: a stand-in now would be swapped for the card a moment later.
      if (got?.a === undefined) return "";
      return `<a class="need" href="#/p/${encodeURIComponent(a.pane_id)}">
      <span class="dot blocked"></span>
      <span class="body"><div class="name">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.needsTitle", { name: (0, shared.title)(a) }) ?? `${(0, shared.title)(a)} 等你确认`)}</div>${(0, shared.approvalMarkHTML)()}<div class="sub${(0, shared.isLocalRouter)(a) ? "" : " path"}">${(0, shared.esc)((0, shared.isLocalRouter)(a) ? (globalThis.DuomuI18n?.t("chat.needsLocalSub") ?? "它停在一个对话框上，处理后才能继续") : (shared.KIND_LABEL[a.kind] || a.kind) + " · " + (0, shared.tilde)(a.cwd))}</div></span>
      <span class="go">${(0, shared.esc)(globalThis.DuomuI18n?.t("chat.needsGo") ?? "处理 →")}</span></a>`;
    }).join("");
    const mutedText = globalThis.DuomuI18n?.t("chat.askMutedText") ?? "权限审批仍在终端等待 · 已收起提醒（未自动批准）";
    const mutedExpand = globalThis.DuomuI18n?.t("chat.askMutedExpand") ?? "展开处理";
    const mutedItems = mutedNeeds.map((a) => `<div class="ask-muted-bar" data-muted-pane="${(0, shared.esc)(a.pane_id)}">
      <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M18 8a6 0 0 0-9.3-5M6 8c0 7-3 9-3 9h14M13.73 21a2 2 0 0 1-3.46 0M2 2l20 20"/></svg>
      <span class="muted-text"><b>${(0, shared.esc)((0, shared.title)(a))}</b> ${(0, shared.esc)(mutedText)}</span>
      <button type="button" class="btn small" data-unmute-ask="${(0, shared.esc)(a.pane_id)}">${(0, shared.esc)(mutedExpand)}</button>
    </div>`).join("");
    if (needItems || mutedItems) {
      push(`<div class="needs">${needItems}${mutedItems}</div>`, KEYS.needs);
    }
    if (typeof shared.renderNotifyStash === "function") (0, shared.renderNotifyStash)();
    (0, shared.renderPendingBar)({ jump: false }); // the jump button follows once the rows are in
    if (talkRowCache.size > seenTalkKeys.size) {
      for (const k of talkRowCache.keys()) if (!seenTalkKeys.has(k)) talkRowCache.delete(k);
    }
    const olderHTML = (0, shared.olderPagerHTML)(), newerHTML = (0, shared.newerPagerHTML)();
    if (newerHTML) rows.push({ key: KEYS.pagerNewer, sig: rowHashSig(newerHTML), html: newerHTML });
    if (olderHTML) rows.unshift({ key: KEYS.pagerOlder, sig: rowHashSig(olderHTML), html: olderHTML });
    const busyChanged = (busy || "") !== prevBusy, crewChanged = !crewStripBox?.hidden && crewHTML !== prevCrew;
    // Topic attributes (data-pt-topic / pt-seg / pt-end) can change without
    // the row HTML changing; include them so the keyed patch refreshes them.
    const sig = rows.map((row) => row.key + " " + row.sig +
      "|" + (row.ptTopic || "") + "|" + (row.ptSeg || "") + "|" + (row.ptEnd ? 1 : 0)).join("\n");
    let changed = true;
    if (sig !== shared.superSig || force) {
      shared.superSig = sig;
      // Decision cards already on screen should not rise again on a redraw.
      const had = needs.length ? new Set([...box.querySelectorAll(".ask[data-pane]")].map((x) => x.dataset.pane)) : null;
      changed = (0, shared.patchThreadRows)(box, rows);
      if (typeof shared.syncExpandedMsgActs === "function") (0, shared.syncExpandedMsgActs)(box);
      if (typeof shared.syncDraftSends === "function") (0, shared.syncDraftSends)(box);
      if (needs.length && typeof shared.syncApprovalContexts === "function") (0, shared.syncApprovalContexts)(box);
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.syncAfterRender?.("main");
      if (had?.size) {
        for (const x of box.querySelectorAll(".ask[data-pane]")) if (had.has(x.dataset.pane)) x.classList.add("still");
      }
      const flashing = shared.flashEntry.until > Date.now() ? shared.flashEntry.id : "";
      for (const msg of box.querySelectorAll(":is(.msg, .event).flash")) {
        if (msg.dataset.id !== flashing) msg.classList.remove("flash");
      }
      if (flashing) box.querySelector((0, shared.chatEntrySelector)(flashing))?.classList.add("flash");
    } else if (!busyChanged && !crewChanged) {
      changed = false;
    }
    if (changed) {
      if (restore) controller.restoreSnapshot(restore);
      else controller.handleRender({ followBottom: stickBottom, revealTopId: revealTailId, explicit: forceBottom && !opts?.background });
    }
    if (typeof shared.focusRead !== "undefined") shared.focusRead?.syncData?.(allEntries);
    (0, shared.updateSuperJump)();
  }
  (0, shared.$)("#super-thread")._loadMore = () => !shared.mainChatScroll.navigating && !shared.olderFailedBefore && (0, shared.canLoadOlder)() && (0, shared.loadOlder)();
  {
    const sc = (0, shared.$)("#super-thread")?.parentElement;
    shared.mainChatScroll?.start();
    // Scroll-driven paging, progressive read and jump state live behind the
    // controller: while a deterministic navigation runs, none of them fire.
    shared.mainChatScroll?.addFrameListener((programmatic) => {
      (0, shared.updateSuperJump)();
      // Programmatic writes (reconcile, snapshot restore, follow-bottom,
      // navigation) must never advance the read cursor, release a held
      // unread anchor or trigger paging: those react to real user scrolling.
      if (programmatic) return;
      if (shared.chatSelectionActive()) return;
      if (shared.mainChatScroll.navigating) return;
      if (!shared.superJumping && shared.readingHistory && sc.scrollHeight - sc.scrollTop - sc.clientHeight < 40) (0, shared.loadNewer)();
      if (sc.scrollTop >= 40 && sc.scrollTop <= sc.clientHeight && sc.scrollHeight > sc.clientHeight * 2) (0, shared.prefetchOlder)();
      if (shared.superRead.skippedUnread) {
        if ((0, shared.reachedSkippedAnchor)(sc)) {
          shared.superRead.clearSkipped();
          if (typeof shared.unreadLoadPending !== "undefined") shared.unreadLoadPending = false;
          (0, shared.updateSuperJump)();
        }
        return;
      }
      (0, shared.advanceReadByScroll)(sc);
    });
    addEventListener("resize", shared.updateSuperJump);
    globalThis.DuomuI18n?.onChange?.(shared.updateSuperJump);
    globalThis.DuomuI18n?.onChange?.(syncPauseMenuLabel);
    (0, shared.$)("#super-jump")?.addEventListener("click", async () => {
      if (typeof shared.optCompose !== "undefined") shared.optCompose?.resetCollapsePad?.();
      if (!sc || shared.mainChatScroll.navigating) return;
      const backTop = (0, shared.superJumpBackTop)(sc);
      const stage = (0, shared.superJumpStage)(sc, backTop);
      const token = shared.mainChatScroll.beginNavigation("jump:" + stage);
      const current = () => shared.mainChatScroll.valid(token) && shared.view === "collie";
      const smooth = !matchMedia("(prefers-reduced-motion: reduce)").matches;
      shared.superJumping = { stage, pointsUp: (0, shared.superJumpPointsUp)(sc, stage) };
      // land() closes the navigation, which makes current() false; record the
      // settlement before landing so read-marking and scroll capture still run.
      let settled = false;
      let markRead = false;
      try {
        if (stage === "unread-return" || stage === "unread") {
          const held = shared.superRead.skippedUnread;
          const id = stage === "unread-return"
            ? (held?.unreadFirstId || shared.superRead.read.first_unread)
            : shared.superRead.read.first_unread;
          const loaded = await (0, shared.loadSuperReadAnchor)(id, current);
          const divider = (0, shared.$)("#super-unread-separator");
          if (loaded !== false && divider && current() && (!shared.olderFailedBefore || (0, shared.superMessage)(id))) {
            // Clear the held waterline only once the jump actually lands, so a
            // failed or interrupted history load keeps the protected anchor.
            if (stage === "unread-return") shared.superRead.clearSkipped();
            shared.superRead.jump();
            const dividerTop = () => {
              const latest = (0, shared.$)("#super-unread-separator");
              if (!latest) return sc.scrollTop;
              return sc.scrollTop + latest.getBoundingClientRect().top - sc.getBoundingClientRect().top - 16;
            };
            const res = await shared.mainChatScroll.scrollToTarget(token, {
              top: dividerTop(),
              behavior: smooth ? "smooth" : "auto",
              resolveTop: dividerTop,
            });
            if (res.cancelled || !current()) return;
            const latestDivider = (0, shared.$)("#super-unread-separator");
            if (current() && latestDivider) (0, shared.replayClass)(latestDivider, "pulse");
            const anchorMsg = (0, shared.superMessage)(id);
            settled = shared.mainChatScroll.land(token, {
              mode: "anchor",
              id,
              viewportY: anchorMsg ? anchorMsg.getBoundingClientRect().top : undefined,
            });
            markRead = stage === "unread";
          } else {
            shared.mainChatScroll.cancelNavigation(token);
          }
        } else if (stage === "return") {
          settled = await (0, shared.returnToSuperRead)(sc, backTop, current, smooth, token);
          if (!settled) return;
        } else {
          if (!(0, shared.superAtBottom)(sc)) (0, shared.rememberSuperJumpBack)(sc);
          if (shared.readingHistory) (0, shared.renderSuper)({ scrollBottom: true });
          const res = await shared.mainChatScroll.scrollToTarget(token, {
            top: sc.scrollHeight,
            behavior: smooth ? "smooth" : "auto",
            resolveTop: () => sc.scrollHeight,
          });
          if (res.cancelled || !current()) return;
          settled = shared.mainChatScroll.land(token, { mode: "bottom" });
          markRead = true;
        }
        if (settled) {
          if (typeof shared.unreadLoadPending !== "undefined") shared.unreadLoadPending = false;
          // An unread jump that clamps to the end lands on the latest row, so
          // it can mark everything read; an unread-return jump heads back up.
          if (markRead) (0, shared.markSuperRead)();
          (0, shared.captureViewScroll)("collie", null, shared.navCur);
        }
      } finally {
        shared.mainChatScroll.cancelNavigation(token);
        shared.superJumping = null;
        (0, shared.updateSuperJump)();
      }
    });
  }

  // Models and thinking efforts each agent offers, per computer.
});
