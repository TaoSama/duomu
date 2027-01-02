duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openInboxConv() { return openInboxConv; },
    get inboxShown() { return inboxShown; },
    get noteInboxShown() { return noteInboxShown; },
    get inboxAccount() { return inboxAccount; },
    get showKeptConv() { return showKeptConv; },
    get inboxOneColumn() { return inboxOneColumn; },
    get inboxTakesStep() { return inboxTakesStep; },
    get clearEmptyInboxDraft() { return clearEmptyInboxDraft; },
    get closeInboxConv() { return closeInboxConv; },
    get syncInboxConv() { return syncInboxConv; },
    get inboxDraftSeq() { return inboxDraftSeq; }, set inboxDraftSeq(value) { inboxDraftSeq = value; },
    get syncInboxDraftProgress() { return syncInboxDraftProgress; },
    get generateInboxDraft() { return generateInboxDraft; },
    get AUTO_API() { return AUTO_API; },
    get autoData() { return autoData; }, set autoData(value) { autoData = value; },
    get autoErr() { return autoErr; },
    get autoInflight() { return autoInflight; },
    get autoSources() { return autoSources; },
    get invalidateAuto() { return invalidateAuto; },
    get fetchAuto() { return fetchAuto; },
    get activeInboxLink() { return activeInboxLink; }, set activeInboxLink(value) { activeInboxLink = value; },
    get endInboxLink() { return endInboxLink; },
    get leaveInboxLink() { return leaveInboxLink; },
    get markInboxReminderUsed() { return markInboxReminderUsed; },
    get openInboxLink() { return openInboxLink; },
    get updateWorkbenchInboxHeader() { return updateWorkbenchInboxHeader; },
    get selectWorkbenchInboxFirst() { return selectWorkbenchInboxFirst; },
    get advanceAfterInboxAction() { return advanceAfterInboxAction; },
    get handleInboxToolbar() { return handleInboxToolbar; },
  };

  const openDocLink = window.duomuInboxDocs?.bind(
    (...args) => (0, shared.api)(...args),
    markInboxReminderUsed,
    (...args) => (0, shared.toast)(...args),
    () => typeof shared.syncPromptButtons === "function" && shared.syncPromptButtons(),
    (id, text) => (0, shared.editReminderDraft)(id, text),
    (id, text) => (0, shared.reminderClaim)(id, text),
  );

  let inboxOpenSeq = 0;
  // Up to this width a conversation covers the list (inbox-message.css), so on touch Back returns to the list.
  const oneColumnMQ = typeof matchMedia === "function" ? matchMedia("(max-width: 960px)") : null;
  const inboxOneColumn = () => (0, shared.narrow)() || !!oneColumnMQ?.matches;
  const touchOneColumnMQ = typeof matchMedia === "function" ? matchMedia("(max-width: 960px) and (hover: none) and (pointer: coarse)") : null;
  const inboxTakesStep = () => (0, shared.narrow)() || !!touchOneColumnMQ?.matches;

  const KEPT_FRESH_MS = 5 * 60_000;
  // Whose copy of a chat this is: the same one may be in both accounts.
  const inboxAccount = (id) => id.startsWith("larkx:") ? inboxDocAccount ?? autoData.inbox?.channel_sync?.larkx?.account_key : undefined;
  // Shows what was last read of a conversation, however old: opening it reads it again.
  function showKeptConv(id, conv = shared.inboxList.present(autoData.inbox)?.convs?.find((x) => x.id === id)) {
    shared.inboxOlder = null;
    (0, shared.expireClosedInboxConvs)(); // a page that was frozen ran no timers
    const kept = shared.inboxDetails.get(id), previous = kept?.detail.conv;
    if (!previous || !conv || kept.account !== inboxAccount(id) || !!previous.on !== !!conv.on || !!previous.owner !== !!conv.owner) return false;
    // Both endpoints expose the same conversation fields. Use the entire
    // list row so optional fields that disappeared cannot survive a reopen.
    // Keep a name localized by Feishu while the source list name matches.
    const localizedName = kept.detail.inboxLang && kept.sourceName === conv.name && previous.name !== conv.name ? previous.name : "";
    const current = localizedName || previous.read_topics
      ? { ...conv, ...(localizedName && { name: localizedName }), ...(previous.read_topics && { read_topics: previous.read_topics }) }
      : conv;
    // An old copy may miss an edit or a recall that leaves the list as it was.
    const behind = previous.last_at !== conv.last_at || previous.preview !== conv.preview || Date.now() - kept.at > KEPT_FRESH_MS;
    shared.inboxDetail = { ...kept.detail, kept: true, conv: current, ...(behind && { behind }) };
    if (shared.inboxDetail.history) shared.inboxOlder = { ...shared.inboxDetail.history, pages: [] };
    return true;
  }

  // The detail whose messages are on screen: while someone types, a newer one waits.
  let inboxShown = null, onShown = null;
  function noteInboxShown(detail) {
    inboxShown = detail;
    const then = onShown;
    onShown = null;
    then?.();
  }

  function openInboxConv(id, pushStep = true, preview = false) {
    const seq = ++inboxOpenSeq;
    const active = () => seq === inboxOpenSeq && shared.inboxCur === id && (0, shared.inboxOpen)();
    shared.inboxList.cancelRead(id);
    shared.inboxPreviewSelection = preview;
    const prevConv = shared.inboxList.forOpen(shared.inboxList.present(autoData.inbox)?.convs?.find((x) => x.id === id));
    const hadUnread = prevConv?.unread > 0 ? prevConv.unread : 0;
    const prevId = shared.inboxCur;
    const switching = id !== prevId;
    shared.inboxCur = id;
    shared.inboxCfgOpen = false;
    shared.inboxSentBanner = "";
    shared.inboxLoadError = "";
    shared.inboxLoadSlow = false;
    if (switching) {
      if (prevId) globalThis.duomuInboxMention?.clear?.(prevId);
      globalThis.duomuInboxMention?.clear?.(id);
      shared.inboxJumpBack = null;
      shared.inboxPreload.stop();
      shared.inboxDetail = inboxShown = onShown = null;
      showKeptConv(id, prevConv);
      shared.inboxPreview = !shared.inboxDetail && prevConv ? { conv: prevConv } : null;
      inboxDraftSeq++;
      shared.inboxInput = "";
      shared.inboxDraft = null;
      shared.inboxAiFooter = true;
      shared.inboxAiFooterManual = false;
      shared.inboxUnread = hadUnread > 0 ? { conv: id, anchorId: "", count: hadUnread, jump: true,
        appUnread: prevConv.app_unread, base: prevConv.read_base, atMe: !!prevConv.at_me } : null;
      shared.inboxLark.reset(id);
      (0, shared.resetInboxReads)();
      shared.inboxOlderPrefetch.cancel();
      shared.inboxTopicDrafts.clear();
      shared.inboxTopicContext = "";
      shared.inboxParentScroll = shared.inboxTopicFocus = null;
      shared.inboxFilterFocus = "";
      shared.inboxFilterScrolls.clear();
      shared.inboxNeedTop = false;
      shared.inboxNeedBottom = true;
      if (!shared.inboxModePicked) shared.inboxMode = (0, shared.workbenchInbox)() && prevConv && shared.wbMessages.alert(prevConv) ? "collie" : "reply";
      if (shared.inboxMode === "ai" && prevConv && (prevConv.owner || prevConv.ext === "wechat" || prevConv.send_as === "bot")) {
        shared.inboxMode = "reply";
      }
    }
    const stepConv = history.state?.inboxConv;
    if (pushStep && stepConv !== id) {
      if (inboxTakesStep()) (0, shared.layerStep)({ inboxConv: id });
      // Unfolded, both columns show: the step opened while folded follows the selection.
      else if (stepConv) history.replaceState({ ...history.state, inboxConv: id, inboxTopic: undefined }, "");
    }
    const legacySeen = !preview && prevConv && prevConv.ext !== "larkx";
    if (legacySeen) shared.inboxList.seen(id);
    (0, shared.drawAuto)(autoData.inbox);
    if (switching && typeof shared.syncPromptButtons === "function") shared.syncPromptButtons();
    const openDoc = !preview && (!prevConv || prevConv.kind === "doc");
    // Only what this opening itself read, once it is on screen and with the page
    // in view. Coming back to the page reads again: newer messages may be there by then.
    const markRead = (read) => {
      if (!active() || shared.inboxPreviewSelection || legacySeen || !(0, shared.openingReadsAll)(read)) return;
      if (document.hidden) document.addEventListener("visibilitychange", () => { if (active()) void readAgain(); }, { once: true });
      else if (inboxShown === read) shared.inboxList.seen(id);
      else onShown = () => markRead(inboxShown);
    };
    const readAgain = async () => {
      const read = await (0, shared.loadConv)();
      if (read && active()) (0, shared.drawAuto)(autoData.inbox, null, true);
      markRead(read);
    };
    return (0, shared.loadConv)(!activeInboxLink?.topic, openDoc).then(async (loaded) => {
      if (!active()) return;
      if (loaded === false) {
        (0, shared.drawAuto)(autoData.inbox, null, true);
        return;
      }
      (0, shared.resolveInboxUnread)(shared.inboxDetail, true);
      if (openDoc && shared.inboxDetail?.conv.kind === "doc") {
        void fetchAuto("inbox").then(() => {
          if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(autoData.inbox, null, true);
        }).catch((err) => console.debug("Inbox refresh:", err.message));
      }
      if (inboxTakesStep() && history.state?.inboxTopic && !activeInboxLink?.topic) shared.inboxLark.syncTopic(history.state.inboxTopic);
      (0, shared.drawAuto)(autoData.inbox, null, true);
      markRead(loaded);
      if (history.state?.inboxMenu) shared.inboxLark.syncMenu(history.state.inboxMenu);
      const target = shared.inboxDetail?.conv.latest_topic;
      if (!target || !pushStep || preview || activeInboxLink) return;
      const context = shared.inboxTopicContext;
      const keptContext = () => active() && shared.inboxTopicContext === context;
      try {
        const opened = await shared.inboxLark.openLinkedTopic(target.root_id, keptContext, target, false);
        if (!opened || !active() || shared.inboxTopicContext !== target.thread_id) return;
        const list = (0, shared.$)("#inbox-detail .conv-msgs");
        const comment = list?.querySelector(`[data-msg-id="${CSS.escape(target.message_id)}"]`);
        if (comment) (0, shared.highlightInboxMessage)(list, comment);
      } catch (err) {
        if (keptContext()) (0, shared.toast)(err.message, "attn");
      }
    });
  }
  function clearEmptyInboxDraft(id = shared.inboxCur) {
    if (!shared.inboxDraft || shared.inboxDraft.loading || shared.inboxDraft.text) return false;
    const cleared = shared.inboxDraft;
    shared.inboxDraft = null;
    if (cleared.source === "reminder") {
      if (typeof shared.discardReminderDraft === "function") (0, shared.discardReminderDraft)(cleared.reminderId);
      shared.inboxAiFooter = true;
      shared.inboxAiFooterManual = false;
      if (activeInboxLink?.prefilled && (!cleared.reminderId || activeInboxLink.draft === cleared.reminderId)) {
        activeInboxLink.prefilled = false;
      }
    }
    if (id) globalThis.duomuInboxMention?.clear?.(id, "aiDraft");
    return true;
  }
  function refreshInboxAfterBlur(e) {
    const control = e.target.closest(".conv-dock, .im-card");
    if (!control || control.contains(e.relatedTarget)) return;
    const id = shared.inboxCur;
    requestAnimationFrame(() => {
      if (id && id === shared.inboxCur && (0, shared.inboxOpen)()) {
        if (typeof document === "undefined" || !document.activeElement?.closest?.(".conv-dock")) clearEmptyInboxDraft(id);
        (0, shared.drawAuto)(autoData.inbox, null, true);
      }
    });
  }
  (0, shared.$)("#auto-body").addEventListener("focusout", refreshInboxAfterBlur);
  function closeInboxConv(fromHistory = false, redraw = true) {
    if (!shared.inboxCur) return;
    if (!fromHistory && inboxTakesStep() && history.state?.inboxConv === shared.inboxCur && shared.navCur > 0) {
      history.back();
      return;
    }
    const prevId = shared.inboxCur;
    inboxOpenSeq++;
    inboxDraftSeq++;
    inboxShown = onShown = null;
    shared.inboxPreviewSelection = false;
    shared.inboxJumpBack = null;
    shared.inboxCur = ""; shared.inboxDetail = shared.inboxPreview = null; shared.inboxCfgOpen = false; shared.inboxSentBanner = ""; shared.inboxDraft = null; shared.inboxInput = ""; shared.inboxAiFooter = true; shared.inboxAiFooterManual = false;
    if (prevId) globalThis.duomuInboxMention?.clear?.(prevId);
    shared.inboxLark.reset();
    (0, shared.resetInboxReads)();
    shared.inboxOlderPrefetch.cancel();
    shared.inboxOlder = null;
    shared.inboxTopicDrafts.clear();
    shared.inboxTopicContext = "";
    shared.inboxParentScroll = shared.inboxTopicFocus = null;
    shared.inboxFilterFocus = "";
    shared.inboxFilterScrolls.clear();
    (0, shared.syncInboxChrome)();
    if (redraw && (0, shared.inboxOpen)()) (0, shared.drawAuto)(autoData.inbox);
    if (typeof shared.syncPromptButtons === "function") shared.syncPromptButtons();
  }
  function syncInboxConv() {
    if (activeInboxLink) {
      if (inboxTakesStep()) shared.inboxLark.syncTopic(history.state?.inboxTopic || activeInboxLink.topicThread || "");
      return;
    }
    if (!inboxTakesStep() || !(0, shared.inboxOpen)()) return;
    const want = history.state?.inboxConv || "";
    if (!want && shared.inboxCur) closeInboxConv(true);
    else if (want && want !== shared.inboxCur) openInboxConv(want, false);
    else if (want) shared.inboxLark.syncTopic(history.state?.inboxTopic || "");
  }
  let inboxDraftSeq = 0;
  const draftDeliveryLabel = (k) => ({
    submitting: (globalThis.DuomuI18n?.t("inbox.draftSubmitting") ?? "正在提交起草请求"),
    queued: (globalThis.DuomuI18n?.t("inbox.draftQueued") ?? "等待投递"),
    delivered: (globalThis.DuomuI18n?.t("inbox.draftDelivered") ?? "已交给 AI，等待草稿"),
    failed: (globalThis.DuomuI18n?.t("inbox.draftFailed") ?? "未能确认投递"),
    ignored: (globalThis.DuomuI18n?.t("inbox.draftIgnored") ?? "请求未继续投递"),
  })[k];
  function syncInboxDraftProgress() {
    const draft = shared.inboxDraft;
    if (!draft?.loading || draft.conv !== shared.inboxCur) return;
    const label = draftDeliveryLabel(draft.deliveryStatus);
    const stage = (0, shared.$)("#inbox-detail [data-draft-stage]");
    const elapsed = (0, shared.$)("#inbox-detail [data-draft-elapsed]");
    const title = label || (draft.text ? (globalThis.DuomuI18n?.t("inbox.rewriting") ?? "改写中…") : (globalThis.DuomuI18n?.t("inbox.drafting") ?? "正在起草回复…"));
    const wait = (globalThis.DuomuI18n?.t("inbox.draftElapsed", { s: Math.floor((performance.now() - draft.startedAt) / 1000) }) ?? "已等待 {s} 秒".replace(/\{(\w+)\}/g, (_, k) => ({ s: Math.floor((performance.now() - draft.startedAt) / 1000) })[k] ?? ""));
    if (stage && stage.textContent !== title) stage.textContent = title;
    if (elapsed && elapsed.textContent !== wait) elapsed.textContent = wait;
  }
  async function generateInboxDraft(hint, tone) {
    const id = shared.inboxCur;
    if (!id) return;
    if (!tone && typeof clearEmptyInboxDraft === "function") clearEmptyInboxDraft(id);
    const seq = ++inboxDraftSeq;
    const current = () => inboxDraftSeq === seq && shared.inboxCur === id;
    const previous = shared.inboxDraft?.conv === id ? shared.inboxDraft : null;
    const previousText = previous?.text || "";
    const currentDraft = tone && tone !== "regenerate" ? previousText : "";
    const reminderMeta = { source: previous?.source, reminderId: previous?.reminderId };
    const draftFiles = (0, shared.selectInboxFiles)().files;
    let filePaths = [];
    if (draftFiles.length && shared.inboxFileBox) {
      try {
        await shared.inboxFileBox.ready(draftFiles);
        if (!current()) return;
        if (draftFiles.some((f) => f.err)) { (0, shared.toast)((globalThis.DuomuI18n?.t("inbox.uploadDraftFailErr") ?? "有附件没传上去，点 ↻ 重传或移除后再起草"), "attn"); return; }
        filePaths = draftFiles.map((f) => f.path).filter(Boolean);
      } catch (err) { if (current()) (0, shared.toast)(err.message, "attn"); return; }
    }
    const curConv = shared.inboxDetail?.conv;
    const latestDraft = shared.inboxDraft?.conv === id ? shared.inboxDraft : null;
    const footerEl = typeof shared.$ === "function" ? (0, shared.$)("#inbox-detail [data-conv-draft-footer]") : null;
    const keepFooter = curConv?.no_footer || curConv?.owner
      ? false
      : footerEl
        ? !!footerEl.checked
        : latestDraft
          ? !!latestDraft.footer
          : shared.inboxAiFooter !== false;
    const keepFooterManual = latestDraft ? !!latestDraft.footerManual : !!shared.inboxAiFooterManual;
    const startedAt = performance.now();
    const draft = { conv: id, text: tone ? previousText : "", loading: true, footer: keepFooter, footerManual: keepFooterManual, startedAt, deliveryStatus: "submitting", ...reminderMeta };
    const active = () => current() && shared.inboxDraft === draft;
    const restoreDraft = (via) => {
      const text = draft.text || previousText;
      shared.inboxDraft = text ? { conv: id, text, loading: false, footer: draft.footer, footerManual: draft.footerManual, via: via || previous?.via, ...reminderMeta } : null;
      if (!text) globalThis.duomuInboxMention?.clear?.(id, "aiDraft");
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(autoData.inbox);
    };
    shared.inboxDraft = draft;
    if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(autoData.inbox);
    const clock = setInterval(() => {
      if (active()) syncInboxDraftProgress();
      else clearInterval(clock);
    }, 250);
    try {
      let res = await (0, shared.api)("/api/inbox/draft", { body: { id, hint, tone, current_draft: currentDraft, files: filePaths } });
      while (res.status === "pending" && res.id) {
        if (!active()) return;
        draft.deliveryStatus = res.delivery_status;
        syncInboxDraftProgress();
        await new Promise((r) => setTimeout(r, 1000));
        if (!active()) return;
        res = await (0, shared.api)("/api/inbox/draft?id=" + encodeURIComponent(res.id));
      }
      if (!active()) return;
      if (res.status === "error" || res.error) {
        restoreDraft(res.via);
        (0, shared.toast)(res.error || (globalThis.DuomuI18n?.t("inbox.draftFail") ?? "起草失败"), "attn");
        return;
      }
      shared.inboxDraft = { conv: id, id: res.id || "", text: res.draft || "", loading: false, footer: draft.footer, footerManual: draft.footerManual, via: res.via || "", ...reminderMeta };
      globalThis.duomuInboxMention?.clear?.(id, "aiDraft");
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(autoData.inbox);
    } catch (err) {
      if (!active()) return;
      restoreDraft();
      (0, shared.toast)(err.message, "attn");
    } finally {
      clearInterval(clock);
    }
  }
  // A chat's picture that won't load leaves the icon under it.
  document.addEventListener("error", (e) => { if (e.target.classList?.contains("inbox-pic")) e.target.remove(); }, true);
  document.addEventListener("scroll", (e) => {
    const el = e.target;
    if (!el.classList?.contains("inbox-list")) return;
    el.classList.add("scrolling");
    clearTimeout(el._idle);
    el._idle = setTimeout(() => el.classList.remove("scrolling"), shared.INBOX_SCROLLBAR_MS);
  }, true);
  duomuExt.init({ esc:shared.esc, hhmm:shared.hhmm, calendarDate:shared.calendarDate, fullTime:shared.fullTime, ago: (t) => (typeof shared.ago === "function" ? shared.ago(t) : ""), md: (t) => (0, shared.md)(t), workerHref: (n) => { const p = (0, shared.paneOf)(n); return p ? `#/p/${encodeURIComponent(p)}` : ""; } });
  shared.$('#auto-tabs [data-tab="settings"]').addEventListener("click", (event) => {
    event.preventDefault();
    (0, shared.followHash)("#/settings/duomu");
  });
  (0, shared.bindTabs)("#auto-tabs", "auto", "#auto-body", () => shared.autoTab, (t) => {
    shared.autoTab = t; shared.store.set("autoTab", t);
    shared.memReveal = "";
    if (activeInboxLink) endInboxLink();
    if (shared.current) { shared.current = null; (0, shared.replaceHash)("#/auto"); shared.store.set("last", "#/auto"); } // leaving an automation subpage
    if (typeof shared.syncPromptButtons === "function") shared.syncPromptButtons();
  }, (saved) => (0, shared.openAuto)(saved));

  // The follow-up line under 自动化 opens the open tasks (top of 记忆).
  (0, shared.$)("#nav-auto-sub").addEventListener("click", () => { if (shared.sup.follow?.next) (0, shared.openTaskFile)(""); });

  // Each tab draws from the last answer to its request at once; the request
  // only refreshes it. The answers ride in the startup snapshot.
  const AUTO_API = { inbox: "inbox", events: "triggers", timers: "timers", memory: "memory", hooks: "settings" };
  const AUTO_PATH = { inbox: "/api/inbox", ext: "/api/ext", markets: "/api/ext-markets" };
  let autoData = {}, autoErr = {};
  const autoInflight = {};
  let inboxDocAccount, signedInAccount; // the last is kept while signed out
  let inboxKnown = { authVersion: -1 };
  function invalidateAuto(src) {
    const autoVersion = autoInflight._ver || (autoInflight._ver = {});
    autoVersion[src] = (autoVersion[src] || 0) + 1;
    delete autoData[src];
    delete autoInflight[src];
    if (src === "inbox") inboxKnown = { authVersion: -1 };
  }
  function autoSources(tab, sub) {
    if (tab === "events") return ["triggers", "inbox"];
    if (tab === "kb") return [];
    if (tab !== "hooks") return [AUTO_API[tab]];
    if (sub.startsWith("ext/")) return ["ext", "inbox", "markets"];
    if (sub === "reply") return ["ext"];
    if (sub === "markets") return autoData.ext ? ["markets"] : ["markets", "ext"];
    if (sub === "webhooks") return ["settings"];
    return ["settings", "ext", "inbox"];
  }
  // A forced request replaces the one in flight, so others wait on it: sent
  // down a dead connection it would never be answered and hold them all up.
  const INBOX_FORCE_MS = 15000;
  function fetchAuto(src, opts = {}) {
    const autoVersion = autoInflight._ver || (autoInflight._ver = {});
    const autoStartedVersion = autoInflight._started || (autoInflight._started = {});
    const authVersion = typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0;
    if (opts.force) autoVersion[src] = (autoVersion[src] || 0) + 1;
    const reqVersion = autoVersion[src] || 0;
    if (!opts.force && autoInflight[src]?.authVersion === authVersion && autoInflight[src]?.reqVersion === reqVersion) {
      return autoInflight[src];
    }
    if (autoInflight[src]) delete autoInflight[src];
    autoStartedVersion[src] = Math.max(autoStartedVersion[src] || 0, reqVersion);
    if (src === "inbox" && inboxKnown.authVersion !== authVersion) inboxKnown = { authVersion };
    const request = src === "settings" ? (0, shared.readSuperSettings)()
      : src === "inbox" ? (0, shared.api)(AUTO_PATH.inbox, { known: inboxKnown, signal: opts.force ? AbortSignal.timeout(INBOX_FORCE_MS) : undefined }) : (0, shared.api)(AUTO_PATH[src] || "/api/super/" + src);
    const authChanged = () => authVersion !== (typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0);
    const superseded = () => (autoVersion[src] || 0) !== reqVersion || autoInflight[src] !== p;
    const p = request.then((r) => {
      if (authChanged() && autoInflight[src] === p) return autoData[src];
      if (superseded()) {
        if (autoInflight[src] && autoInflight[src] !== p) return autoInflight[src];
        if ((autoStartedVersion[src] || 0) < (autoVersion[src] || 0) && !authChanged()) return fetchAuto(src);
        return autoData[src];
      }
      if (src === "inbox") {
        const status = r.channel_sync?.larkx;
        const account = status?.state === "login" ? "" : status?.account_key;
        inboxDocAccount ??= autoData.inbox?.channel_sync?.larkx?.account_key;
        signedInAccount ??= inboxDocAccount;
        if (account !== undefined) {
          if (inboxDocAccount !== undefined && inboxDocAccount !== account) {
            // Signed out, the open chat stays; signed in as someone else, it does not.
            (0, shared.forgetInboxAccount)(!!account && !!signedInAccount && account !== signedInAccount);
          }
          inboxDocAccount = account;
          signedInAccount = account || signedInAccount;
        }
      }
      const changed = autoData[src] !== r, recovered = !!autoErr[src];
      autoData[src] = r;
      if (src === "inbox" && changed) (0, shared.forgetClosedInboxConvs)(r.convs);
      if (src === "settings" && r?.settings && typeof shared.applyMobileQuickviewSetting === "function") {
        shared.applyMobileQuickviewSetting(!!r.settings.mobile_quickview, authVersion);
      }
      if (src === "ext") window.duomuLarkReader?.applyExtensionState?.(r.extensions);
      delete autoErr[src];
      if (src === "ext" || src === "inbox") duomuExt.learn(r);
      if (src === "inbox" && (changed || recovered) && (shared.view === "wb" || shared.hostedPage)) shared.workbench.refreshInboxCount();
      if ((src === "inbox" || src === "timers" || src === "ext") && typeof shared.updateMobileBadges === "function") shared.updateMobileBadges();
      if (changed && (src === "inbox" || src === "timers" || src === "ext")) shared.tabShell?.recheck();
      if (src === "memory") (window.requestIdleCallback || setTimeout)(() => (0, shared.memHTML)(r));
      return r;
    }, (err) => {
      if (authChanged() && autoInflight[src] === p) return autoData[src];
      if (superseded()) {
        if (autoInflight[src] && autoInflight[src] !== p) return autoInflight[src];
        if ((autoStartedVersion[src] || 0) < (autoVersion[src] || 0) && !authChanged()) return fetchAuto(src);
        return autoData[src];
      }
      autoErr[src] = err?.message || (globalThis.DuomuI18n?.t("inbox.loadFailed") ?? "加载失败");
      if (src === "inbox" && (shared.view === "wb" || shared.hostedPage)) shared.workbench.refreshInboxCount();
      throw err;
    }).finally(() => {
      if (autoInflight[src] === p) delete autoInflight[src];
    });
    // The generation is checked when the response arrives, even without a replacement request.
    p.authVersion = authVersion;
    p.reqVersion = reqVersion;
    autoInflight[src] = p;
    return p;
  }

  let activeInboxLink = null;

  function endInboxLink() {
    activeInboxLink = null;
    shared.githubInbox.endLink();
    closeInboxConv(true);
  }

  function leaveInboxLink() {
    if (!activeInboxLink) return;
    activeInboxLink = null;
    shared.githubInbox.endLink();
    shared.current = null;
    (0, shared.replaceHash)("#/auto");
  }

  const usedInboxReminders = () => shared.store.get("usedInboxReminders", []);
  function markInboxReminderUsed(id) {
    const used = usedInboxReminders();
    if (!used.includes(id)) shared.store.set("usedInboxReminders", [...used, id].slice(-300));
  }

  const LINK_WAIT_MS = 500;
  async function openInboxLink(link) {
    activeInboxLink = link;
    shared.store.set("autoTab", shared.autoTab = "inbox");
    shared.store.set("inboxChannel", shared.inboxChannel = link.channel);
    shared.inboxQuery = "";
    shared.inboxSubs = { ...shared.inboxSubs, [link.channel]: "" };
    const github = link.channel === "github", conv = `${link.channel}:${link.id}`;
    const active = () => activeInboxLink === link;
    let linkedDoc = false, loaded = null;
    if (github) {
      closeInboxConv(true);
      shared.githubInbox.openLink(link.id);
    } else {
      if (link.topic) closeInboxConv(true);
      shared.inboxMode = "reply";
      loaded = openInboxConv(conv, false);
      if (link.topic) {
        link.topicError = "";
        link.topicReady = false;
        link.topicThread = "";
        link.targetMessageId = "";
        try {
          await loaded;
          // A failed read is tried again by the poll or the reader; the target opens after it.
          while (active() && shared.inboxCur === conv && !shared.inboxDetail) await (0, shared.sleep)(LINK_WAIT_MS);
          if (!active() || shared.inboxCur !== conv) return;
          if (shared.inboxDetail?.conv.kind === "doc") {
            linkedDoc = await openDocLink(shared.inboxDetail, link.topic);
            if (!linkedDoc || !active()) return;
          } else {
            const resolved = shared.inboxLark.openLinkedTarget
              ? await shared.inboxLark.openLinkedTarget(link.topic, active)
              : (await shared.inboxLark.openLinkedTopic(link.topic, active)) ? { kind: "topic", thread: shared.inboxTopicContext } : null;
            if (!resolved) {
              const notFound = shared.inboxDetail?.conv?.kind === "group" && !shared.inboxDetail?.lark?.topic_mode
                ? (globalThis.DuomuI18n?.t("inbox.targetNotFound") ?? "找不到这条飞书消息或话题")
                : (globalThis.DuomuI18n?.t("inbox.topicNotFound") ?? "找不到这个飞书话题");
              throw new Error(notFound);
            }
            if (!active()) return;
            link.topicReady = true;
            link.topicThread = resolved.kind === "topic" ? (resolved.thread || shared.inboxTopicContext) : "";
            link.targetMessageId = resolved.kind === "message" ? (resolved.message?.id || "") : (resolved.messageId || "");
            (0, shared.drawAuto)(autoData.inbox);
            if (link.targetMessageId) {
              const list = (0, shared.$)("#inbox-detail .conv-msgs");
              const row = list?.querySelector(`[data-msg-id="${CSS.escape(link.targetMessageId)}"]`);
              if (row) (0, shared.highlightInboxMessage)(list, row);
            }
          }
        } catch (err) {
          if (active()) {
            link.topicError = err.message;
            (0, shared.drawAuto)(autoData.inbox);
          }
          return;
        }
      }
    }
    if (!link.draft || usedInboxReminders().includes(link.draft)) return;
    const seq = inboxDraftSeq;
    try {
      if (typeof shared.flushReminderDrafts === "function") await (0, shared.flushReminderDrafts)(link.draft);
      const res = await (0, shared.api)("/api/inbox/reminder?id=" + link.draft, { hub: false });
      if (!active() || usedInboxReminders().includes(link.draft)) return;
      if (["sending", "sent", "uncertain", "replaced"].includes(res.send?.state)) { markInboxReminderUsed(link.draft); return; }
      if (res.href !== link.href || !res.draft) throw new Error((globalThis.DuomuI18n?.t("inbox.reminderNotFound") ?? "找不到这个收件箱链接对应的草稿"));
      if (loaded) {
        await loaded;
        if (!active() || shared.inboxCur !== conv || inboxDraftSeq !== seq) return;
      }
      if (github) shared.githubInbox.prefillLink(res.draft, link.draft, res.text_rev || 0);
      else if (linkedDoc && shared.inboxCur === conv && inboxDraftSeq === seq &&
          window.duomuInboxDocs.prefill(shared.inboxDetail, res.draft, link.draft)) link.prefilled = true;
      else if (!linkedDoc && shared.inboxCur === conv && shared.inboxTopicContext === (link.topicThread || "") &&
          inboxDraftSeq === seq && shared.inboxMode !== "collie" && !shared.inboxInput && !link.edited &&
          (!shared.inboxDraft || (shared.inboxDraft.source === "reminder" && shared.inboxDraft.reminderId === link.draft))) {
        const targetConv = shared.inboxDetail?.conv?.id === conv ? shared.inboxDetail.conv : shared.inboxList.present(autoData.inbox)?.convs?.find((c) => c.id === conv);
        const hasAI = targetConv && window.duomuExtConv.sendProfile(targetConv).hasAI;
        const ruleFooter = !!(res.watch_rule_id && !res.watch_no_ai_footer);
        shared.inboxAiFooter = true;
        shared.inboxAiFooterManual = false;
        if (hasAI) {
          shared.inboxMode = "ai";
          shared.inboxDraft = { conv, text: res.draft, loading: false, footer: ruleFooter, footerManual: false, via: "Duomu", source: "reminder", reminderId: link.draft };
          globalThis.duomuInboxMention?.clear?.(conv, "aiDraft");
        } else {
          shared.inboxMode = "reply";
          shared.inboxInput = res.draft;
          globalThis.duomuInboxMention?.clear?.(conv, "reply");
        }
        link.prefilled = true;
        (0, shared.drawAuto)(autoData.inbox);
      } else {
        (0, shared.toast)((globalThis.DuomuI18n?.t("inbox.composerChanged") ?? "回复框已变化，草稿未填入。可从聊天再次打开草稿。"), "attn");
      }
      if ((github || link.prefilled) && typeof shared.noteReminderDraft === "function") (0, shared.noteReminderDraft)(link.draft, res);
    } catch (err) {
      if (active() && err.message !== "unauthorized") (0, shared.toast)(err.message, "attn");
    }
  }

  // filtersOnly: a new width moves only the filters, so a search being typed keeps its field, focus and keyboard.
  function updateWorkbenchInboxHeader(r, filtersOnly = false) {
    const el = (0, shared.$)("#wb-messages-overview");
    const html = shared.wbMessages.header(r, shared.wbInboxFilter, { esc:shared.esc, when: shared.fullTime }, {
      scope: shared.wbInboxChannel, query: shared.inboxQuery, matches: shared.inboxSearchMatches, helpOpen: shared.inboxHelpOpen,
      searchOpen: shared.wbInboxSearchOpen, compact: shared.wbFilterMenu.compact(),
    });
    if (filtersOnly) {
      const next = document.createElement("template"), filters = ".wb-messages-filters, .inbox-filter-rail";
      next.innerHTML = html;
      const saved = shared.wbInboxFilters.capture();
      el.querySelector(filters)?.replaceWith(next.content.querySelector(filters));
      shared.wbInboxFilters.mount(saved);
      el._markup = ""; // the rest is drawn with the next update
      return;
    }
    if (el._markup === html || el.querySelector(".wb-messages-menu:not([hidden])") || shared.wbInboxFilters.dragging() || el.querySelector("[data-inbox-search]:focus")) return;
    const saved = shared.wbInboxFilters.capture();
    const focusedMenu = el.contains(document.activeElement) && document.activeElement.dataset.menu;
    el.innerHTML = el._markup = html;
    shared.wbInboxFilters.mount(saved);
    if (focusedMenu) el.querySelector(`[data-menu="${focusedMenu}"]`)?.focus({ preventScroll: true });
  }
  function selectWorkbenchInboxFirst(r) {
    if (!shared.wbInboxSelectFirst || !r) return;
    shared.wbInboxSelectFirst = false;
    if (inboxOneColumn()) return;
    const first = (0, shared.shownInboxConvs)(r)[0];
    if (first && !shared.inboxCur && !(0, shared.showGitHubInbox)()) void openInboxConv(first.id, false, true);
  }
  function advanceAfterInboxAction(id) {
    if (!(0, shared.workbenchNeedsAttention)() || shared.inboxCur !== id) return;
    const r = shared.inboxList.present(autoData.inbox);
    const shown = (0, shared.shownInboxConvs)(r);
    if (shown.some((c) => c.id === id)) return; // e.g. a newer message arrived while sending
    shared.wbInboxSelectFirst = !(0, shared.narrow)();
    closeInboxConv();
  }
  function chooseInboxChannel(channel) {
    if ((0, shared.workbenchInbox)()) shared.wbInboxChannel = channel;
    else { shared.inboxChannel = channel; shared.store.set("inboxChannel", channel); }
    const r = shared.inboxList.present(autoData.inbox);
    if ((0, shared.workbenchInbox)()) shared.wbInboxFilter = shared.wbMessages.filterFor(r, shared.wbInboxFilter, channel);
    const shown = (0, shared.shownInboxConvs)(r, channel);
    if (shared.inboxCur && ((0, shared.showGitHubInbox)() || !shown.some((c) => c.id === shared.inboxCur))) closeInboxConv(true, false);
    (0, shared.drawAuto)(r);
  }
  function toggleWorkbenchInboxSearch() {
    shared.wbInboxSearchOpen = !shared.wbInboxSearchOpen;
    const root = (0, shared.inboxControls)();
    if (!shared.wbInboxSearchOpen) {
      root.querySelector("[data-inbox-search]").blur();
      (0, shared.setInboxQuery)("");
    }
    (0, shared.drawAuto)(autoData.inbox);
    root.querySelector(shared.wbInboxSearchOpen ? "[data-inbox-search]" : "[data-wb-inbox-search-toggle]").focus();
  }
  function clearInboxSearch() {
    (0, shared.setInboxQuery)("");
    const input = (0, shared.inboxControls)().querySelector("[data-inbox-search]");
    if (input) { input.value = ""; input.blur(); }
    (0, shared.$)("#auto-body")._sig = "";
    (0, shared.drawAuto)(autoData.inbox);
  }
  async function markInboxShownRead(button) {
    const r = shared.inboxList.present(autoData.inbox);
    const convs = (0, shared.shownInboxConvs)(r).filter((c) => c.unread > 0);
    const back = [...new Set(convs.filter((c) => c.kind === "doc" ? r?.doc_read_back : r?.read_back?.[c.ext]).map((c) => globalThis.DuomuI18n?.localizeExtLabel?.(c.ext, c.label) || c.label))];
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    if (back.length && !(await (0, shared.ask)({
      title: (globalThis.DuomuI18n?.t("inbox.readAllAskTitle", { n: convs.length }) ?? "把 {n} 个会话标为已读？".replace(/\{(\w+)\}/g, (_, k) => ({ n: convs.length })[k] ?? "")),
      text: (globalThis.DuomuI18n?.t("inbox.readAllAskText", { channels: back.join(sep) }) ?? "{channels}里也会标为已读（接入里开着「同步为已读」）。".replace(/\{(\w+)\}/g, (_, k) => ({ channels: back.join(sep) })[k] ?? "")),
      ok: (globalThis.DuomuI18n?.t("inbox.readAll") ?? "全部已读"),
    }))) return;
    const ids = convs.map((c) => c.id);
    if (!ids.length) return;
    if (typeof shared.inboxList?.cancelRead === "function") {
      for (const id of ids) shared.inboxList.cancelRead(id);
    }
    const commitReadAll = async ({ silentDoneToast = false, ids: targetIds = ids, ifCurrentById = null } = {}) => {
      if (!targetIds.length) return;
      const invalidatedBefore = typeof shared.invalidateInboxConvs === "function" ? (0, shared.invalidateInboxConvs)(targetIds) : false;
      (0, shared.busy)(button);
      try {
        const body = ifCurrentById ? { ids: targetIds, if_current_by_id: ifCurrentById } : { ids: targetIds };
        const res = await (0, shared.api)("/api/inbox/read-all", { body });
        if (!silentDoneToast || res?.local_only > 0) {
          const msg = res?.local_only > 0
            ? (globalThis.DuomuI18n?.t("inbox.readAllDoneLocalOnly", { n: res.read, local: res.local_only }) ?? `${res.read} 个会话已读（其中 ${res.local_only} 个仅在 Duomu 已读）`)
            : (globalThis.DuomuI18n?.t("inbox.readAllDone", { n: res.read }) ?? "{n} 个会话已读".replace(/\{(\w+)\}/g, (_, k) => ({ n: res.read })[k] ?? ""));
          (0, shared.toast)(msg);
        }
      } catch (err) {
        const d = err?.data;
        if (d?.sync_failed > 0 && d?.read > 0) {
          const msg = d.local_only > 0
            ? (globalThis.DuomuI18n?.t("inbox.readAllPartialLocalOnly", { n: d.read, failed: d.sync_failed, local: d.local_only }) ?? `${d.read} 个会话已在 Duomu 已读，${d.sync_failed} 个同步失败，${d.local_only} 个仅在 Duomu 已读`)
            : (globalThis.DuomuI18n?.t("inbox.readAllPartial", { n: d.read, failed: d.sync_failed }) ?? `${d.read} 个会话已在 Duomu 已读，${d.sync_failed} 个未能同步`);
          (0, shared.toast)(msg, "attn");
        } else {
          (0, shared.toast)(err.message, "attn");
        }
      }
      const invalidatedAfter = typeof shared.invalidateInboxConvs === "function" ? (0, shared.invalidateInboxConvs)(targetIds) : false;
      await fetchAuto("inbox", { force: true }).catch(() => {});
      if (typeof shared.inboxDetails === "object" && shared.inboxDetails?.delete) {
        for (const id of targetIds) shared.inboxDetails.delete(id);
      }
      if (typeof shared.inboxCur === "string" && shared.inboxCur && targetIds.includes(shared.inboxCur)) {
        const latest = autoData.inbox?.convs?.find((c) => c.id === shared.inboxCur);
        if (latest) {
          const latestUnread = latest.unread || 0;
          const latestAppUnread = latest.app_unread || 0;
          const latestReadBase = latest.read_base || 0;
          const mergeReadConv = (conv) => ({
            ...conv,
            unread: latestUnread,
            at_me: !!latest.at_me,
            app_unread: latestAppUnread,
            read_base: latestReadBase,
            ...(latest.read_source !== undefined && { read_source: latest.read_source }),
            ...(latest.read_through !== undefined && { read_through: latest.read_through }),
          });
          if (typeof shared.inboxDetail === "object" && shared.inboxDetail?.conv?.id === shared.inboxCur) {
            shared.inboxDetail = { ...shared.inboxDetail, conv: mergeReadConv(shared.inboxDetail.conv) };
          }
          if (typeof shared.inboxPreview === "object" && shared.inboxPreview?.conv?.id === shared.inboxCur) {
            shared.inboxPreview = { ...shared.inboxPreview, conv: mergeReadConv(shared.inboxPreview.conv) };
          }
          if (typeof shared.inboxUnread !== "undefined" && shared.inboxUnread?.conv === shared.inboxCur) {
            if (!latestUnread) {
              shared.inboxUnread = null;
            } else {
              shared.inboxUnread = {
                conv: shared.inboxCur,
                anchorId: "",
                count: latestUnread,
                jump: false,
                appUnread: latestAppUnread,
                base: latestReadBase,
                atMe: !!latest.at_me,
              };
              if (typeof shared.resolveInboxUnread === "function" && typeof shared.inboxDetail === "object" && shared.inboxDetail?.conv?.id === shared.inboxCur) {
                (0, shared.resolveInboxUnread)(shared.inboxDetail);
              }
            }
          }
          if (typeof shared.resetInboxReads === "function") (0, shared.resetInboxReads)();
        }
        if ((invalidatedBefore || invalidatedAfter) && !(typeof shared.inboxDetail === "object" && shared.inboxDetail?.conv?.id === shared.inboxCur) && typeof shared.loadConv === "function") {
          void (0, shared.loadConv)().then(() => {
            if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(autoData.inbox, null, true);
          }).catch(() => {});
        }
      }
      if ((0, shared.inboxOpen)()) {
        (0, shared.drawAuto)(autoData.inbox);
        if (typeof shared.syncConvJumps === "function") (0, shared.syncConvJumps)();
      }
      (0, shared.busy)(button, false);
    };
    if (typeof shared.inboxList?.queueReadAll === "function") {
      const prevDetail = (typeof shared.inboxDetail === "object" && shared.inboxDetail?.conv && ids.includes(shared.inboxDetail.conv.id))
        ? { conv: { ...shared.inboxDetail.conv }, unread: shared.inboxUnread ? { ...shared.inboxUnread } : null }
        : null;
      if (prevDetail) {
        shared.inboxDetail = { ...shared.inboxDetail, conv: { ...shared.inboxDetail.conv, unread: 0, at_me: false } };
        shared.inboxUnread = null;
      }
      shared.inboxList.queueReadAll(convs, ({ ids: targetIds, if_current_by_id } = {}) => commitReadAll({
        silentDoneToast: true,
        ids: Array.isArray(targetIds) ? targetIds : ids,
        ifCurrentById: if_current_by_id || null,
      }), {
        getText: () => globalThis.DuomuI18n?.t("inbox.readAllDone", { n: convs.length }) ?? `${convs.length} 个会话已读`,
        onUndo: () => {
          if (prevDetail && typeof shared.inboxDetail === "object" && shared.inboxDetail?.conv?.id === prevDetail.conv.id) {
            shared.inboxDetail = { ...shared.inboxDetail, conv: prevDetail.conv };
            shared.inboxUnread = prevDetail.unread;
          }
        },
      });
      return;
    }
    await commitReadAll();
  }
  function handleInboxToolbar(button) {
    if (button.hasAttribute("data-inbox-help")) {
      shared.inboxHelpOpen = !shared.inboxHelpOpen;
      (0, shared.drawAuto)(autoData.inbox);
    } else if (button.hasAttribute("data-inbox-search-clear")) clearInboxSearch();
    else if (button.dataset.inboxChannel != null) {
      leaveInboxLink();
      chooseInboxChannel(button.dataset.inboxChannel);
    } else if (button.hasAttribute("data-inbox-read-all")) void markInboxShownRead(button);
    else return false;
    return true;
  }
  const wbInboxOverview = (0, shared.$)("#wb-messages-overview");
  wbInboxOverview.addEventListener("click", (e) => {
    const button = e.target.closest("button");
    if (!button) return;
    if (button.dataset.wbInboxFilter) {
      shared.wbFilterMenu.close();
      shared.wbInboxFilter = button.dataset.wbInboxFilter;
      shared.wbInboxSelectFirst = !(0, shared.narrow)();
      chooseInboxChannel(shared.wbInboxChannel);
      return;
    }
    if (button.hasAttribute("data-wb-inbox-search-toggle")) { toggleWorkbenchInboxSearch(); return; }
    const menu = button.closest("#wb-messages-menu");
    const opener = () => wbInboxOverview.querySelector('[data-menu="wb-messages-menu"]');
    if (menu && !menu.hidden) opener().click();
    handleInboxToolbar(button);
    if (menu && !button.matches("[data-wb-switch], [data-inbox-read-all]")) opener()?.focus({ preventScroll: true });
  });
  wbInboxOverview.addEventListener("input", (e) => {
    if (e.target.matches("[data-inbox-search]")) (0, shared.setInboxQuery)(e.target.value);
  });
  wbInboxOverview.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !e.target.matches("[data-inbox-search]")) return;
    e.preventDefault();
    toggleWorkbenchInboxSearch();
  });
});
