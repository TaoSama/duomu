duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get bindTabs() { return bindTabs; },
    get markTab() { return markTab; },
    get autoTab() { return autoTab; },
    set autoTab(value) {
      if (value !== "inbox") shared.inboxPreload?.stop();
      autoTab = value;
    },
    get eventsSub() { return eventsSub; }, set eventsSub(value) { eventsSub = value; },
    get autoTimer() { return autoTimer; }, set autoTimer(value) { autoTimer = value; },
    get larkThreadOpen() { return larkThreadOpen; }, set larkThreadOpen(value) { larkThreadOpen = value; },
    get inboxCur() { return inboxCur; }, set inboxCur(value) { inboxCur = value; },
    get inboxDetail() { return inboxDetail; }, set inboxDetail(value) { inboxDetail = value; },
    get inboxLoadError() { return inboxLoadError; }, set inboxLoadError(value) { inboxLoadError = value; },
    get inboxLoadSlow() { return inboxLoadSlow; }, set inboxLoadSlow(value) { inboxLoadSlow = value; },
    get inboxPreview() { return inboxPreview; }, set inboxPreview(value) { inboxPreview = value; },
    get extLogin() { return extLogin; }, set extLogin(value) { extLogin = value; },
    get inboxPreviewSelection() { return inboxPreviewSelection; }, set inboxPreviewSelection(value) { inboxPreviewSelection = value; },
    get botWizard() { return botWizard; }, set botWizard(value) { botWizard = value; },
    get botPersonal() { return botPersonal; },
    get botAgents() { return botAgents; },
    get signupAvatar() { return signupAvatar; }, set signupAvatar(value) { signupAvatar = value; },
    get inboxDetails() { return inboxDetails; },
    get inboxOlder() { return inboxOlder; }, set inboxOlder(value) { inboxOlder = value; },
    get inboxQuery() { return inboxQuery; }, set inboxQuery(value) { inboxQuery = value; },
    get inboxHelpOpen() { return inboxHelpOpen; }, set inboxHelpOpen(value) { inboxHelpOpen = value; },
    get inboxCfgOpen() { return inboxCfgOpen; }, set inboxCfgOpen(value) { inboxCfgOpen = value; },
    get inboxSearchTimer() { return inboxSearchTimer; }, set inboxSearchTimer(value) { inboxSearchTimer = value; },
    get inboxSearchRequest() { return inboxSearchRequest; }, set inboxSearchRequest(value) { inboxSearchRequest = value; },
    get inboxSearchMatches() { return inboxSearchMatches; }, set inboxSearchMatches(value) { inboxSearchMatches = value; },
    get inboxMode() { return inboxMode; },
    set inboxMode(value) {
      inboxMode = value;
      inboxEditorRevisions.mode = ++inboxEditorRevision;
    },
    get inboxDraft() { return inboxDraft; },
    get inboxWireText() { return inboxWireText; },
    set inboxDraft(value) {
      if (value?.reminderId && !value.loading && value.reminderId === inboxDraft?.reminderId && value.text !== inboxDraft.text) {
        if (typeof shared.editReminderDraft === "function") (0, shared.editReminderDraft)(value.reminderId, inboxWireText(value.conv, "aiDraft", value.text));
      }
      inboxDraft = value;
      inboxEditorRevisions.aiDraft = ++inboxEditorRevision;
    },
    get inboxAiFooter() { return inboxAiFooter; }, set inboxAiFooter(value) { inboxAiFooter = !!value; },
    get inboxAiFooterManual() { return inboxAiFooterManual; }, set inboxAiFooterManual(value) { inboxAiFooterManual = !!value; },
    get inboxInput() { return inboxInput; },
    set inboxInput(value) {
      inboxHandoffEdit = {};
      inboxEditorRevisions.reply = ++inboxEditorRevision;
      if (value !== inboxInput) inboxEditorRevisions.rewritten = inboxEditorRevision; // unless typedInboxInput knows better
      inboxInput = value;
    },
    get inboxHandoffEdit() { return inboxHandoffEdit; },
    get inboxEditorRevisions() { return inboxEditorRevisions; },
    get inboxSentBanner() { return inboxSentBanner; }, set inboxSentBanner(value) { inboxSentBanner = value; },
    get inboxModePicked() { return inboxModePicked; }, set inboxModePicked(value) { inboxModePicked = value; },
    get inboxUnread() { return inboxUnread; }, set inboxUnread(value) { inboxUnread = value; },
    get inboxNeedBottom() { return inboxNeedBottom; }, set inboxNeedBottom(value) { inboxNeedBottom = value; },
    get inboxNeedTop() { return inboxNeedTop; }, set inboxNeedTop(value) { inboxNeedTop = value; },
    get inboxTopicContext() { return inboxTopicContext; }, set inboxTopicContext(value) { inboxTopicContext = value; },
    get inboxJumpBack() { return inboxJumpBack; }, set inboxJumpBack(value) { inboxJumpBack = value; },
    get inboxJumping() { return inboxJumping; },
    get inboxParentScroll() { return inboxParentScroll; }, set inboxParentScroll(value) { inboxParentScroll = value; },
    get inboxTopicFocus() { return inboxTopicFocus; }, set inboxTopicFocus(value) { inboxTopicFocus = value; },
    get inboxFilterFocus() { return inboxFilterFocus; }, set inboxFilterFocus(value) { inboxFilterFocus = value; },
    get inboxFilterScrolls() { return inboxFilterScrolls; },
    get inboxTopicDrafts() { return inboxTopicDrafts; },
    get inboxChannel() { return inboxChannel; }, set inboxChannel(value) { inboxChannel = value; },
    get inboxSubs() { return inboxSubs; }, set inboxSubs(value) { inboxSubs = value; },
    get wbMessagesPage() { return wbMessagesPage; },
    get legacyInboxPath() { return legacyInboxPath; },
    get wbMessages() { return wbMessages; },
    get workbenchInbox() { return workbenchInbox; },
    get inboxOpen() { return inboxOpen; },
    get shownAutoTab() { return shownAutoTab; },
    get wbInboxChannel() { return wbInboxChannel; }, set wbInboxChannel(value) { wbInboxChannel = value; },
    get wbInboxFilter() { return wbInboxFilter; }, set wbInboxFilter(value) { wbInboxFilter = value; },
    get wbInboxSelectFirst() { return wbInboxSelectFirst; }, set wbInboxSelectFirst(value) { wbInboxSelectFirst = value; },
    get wbInboxSearchOpen() { return wbInboxSearchOpen; }, set wbInboxSearchOpen(value) { wbInboxSearchOpen = value; },
    get selectedInboxChannel() { return selectedInboxChannel; },
    get selectedInboxFilter() { return selectedInboxFilter; },
    get workbenchNeedsAttention() { return workbenchNeedsAttention; },
    get inboxControls() { return inboxControls; },
    get shownInboxConvs() { return shownInboxConvs; },
    get inboxFilters() { return inboxFilters; },
    get wbInboxFilters() { return wbInboxFilters; },
    get wbFilterMenu() { return wbFilterMenu; },
    get inboxList() { return inboxList; },
    get scheduleInboxReads() { return scheduleInboxReads; },
    get resetInboxReads() { return resetInboxReads; },
    get inboxReadSnapshot() { return inboxReadSnapshot; },
    get engageInboxPreview() { return engageInboxPreview; },
    get showGitHubInbox() { return showGitHubInbox; },
    get githubInbox() { return githubInbox; },
    get inboxFileBox() { return inboxFileBox; }, set inboxFileBox(value) { inboxFileBox = value; },
    get inboxLark() { return inboxLark; },
    get inboxReferenceOnly() { return inboxReferenceOnly; },
    get inboxImageError() { return inboxImageError; },
    get selectInboxFiles() { return selectInboxFiles; },
    get bindInboxComposer() { return bindInboxComposer; },
    get syncInboxChrome() { return syncInboxChrome; },
  };

  // ───────────────────────────── tabs in a page
  // Picking a tab keeps where the last one was scrolled and opens the new one
  // where it was left; get/set hold which tab is open.
  function bindTabs(bar, page, body, get, set, open) {
    (0, shared.$)(bar).addEventListener("click", (e) => {
      const t = e.target.closest("button")?.dataset.tab;
      if (!t || t === get() || e.defaultPrevented) return;
      if (shared.view === page) (0, shared.captureViewScroll)(page, null, shared.navCur);
      set(t);
      const saved = shared.scrollByRoute.get(page + ":" + t) || null;
      if (!saved) { (0, shared.markProgrammaticScroll)(); (0, shared.$)(body).scrollTop = 0; }
      open(saved);
    });
  }
  const markTab = (bar, cur) => (0, shared.$$)(bar + " button[data-tab]").forEach((b) => b.classList.toggle("on", b.dataset.tab === cur));

  // ───────────────────────────── automation view
  // 事件 holds what were two tabs (the trigger log and threads); the old
  // names open it at the right part.
  let autoTab = shared.store.get("autoTab", "inbox");
  if (autoTab === "settings") shared.store.set("autoTab", autoTab = "inbox");
  let eventsSub = shared.store.get("eventsSub", "events");
  if (!["events", "threads", "logs"].includes(eventsSub)) eventsSub = "events";
  if (autoTab === "threads") { autoTab = "events"; eventsSub = "threads"; shared.store.set("autoTab", autoTab); }
  let autoTimer;
  let larkThreadOpen = null;
  // 收件箱: the open conversation, its messages, search, composer and unread anchor; 接入: a sign-in.
  let inboxCur = "", inboxDetail = null, inboxPreview = null, extLogin = null;
  let inboxPreviewSelection = false;
  let inboxLoadError = "", inboxLoadSlow = false; // why the open conversation has nothing to show, or not yet
  let botWizard = null;
  const botPersonal = new Map(), botAgents = new Map();
  let signupAvatar = null;
  // Conversations read before, by id, oldest first. Only in this page's memory: gone on reload and sign-out.
  const inboxDetails = new Map();
  let inboxOlder = null;
  let inboxQuery = "", inboxHelpOpen = false, inboxCfgOpen = false;
  let inboxSearchTimer, inboxSearchRequest, inboxSearchMatches = new Set();
  // What sending the editor's text would put on the wire: picked @mentions as tags.
  function inboxWireText(id, editor, text) {
    const conv = shared.inboxDetail?.conv;
    return conv?.id === id && conv.ext === "larkx" && conv.kind === "group" && globalThis.duomuInboxMention?.serialize
      ? globalThis.duomuInboxMention.serialize(id, editor, text) : text.trim();
  }
  let inboxMode = "reply", inboxDraft = null, inboxInput = "", inboxSentBanner = "", inboxAiFooter = true, inboxAiFooterManual = false;
  let inboxHandoffEdit = {};
  let inboxEditorRevision = 0, inboxEditorRevisions = { reply: 0, aiDraft: 0 };
  let inboxModePicked = false;
  let inboxUnread = null; // { conv, anchorId, count, jump } captured when opening a chat with unread messages
  let inboxNeedBottom = false, inboxNeedTop = false, inboxTopicContext = "";
  let inboxJumpBack = null;
  const inboxJumping = new WeakMap();
  let inboxParentScroll = null, inboxTopicFocus = null, inboxFilterFocus = "";
  const inboxFilterScrolls = new Map();
  const inboxTopicDrafts = new Map();
  function switchInboxTopic(threadID) {
    if (threadID === inboxTopicContext) return;
    if (typeof shared.clearEmptyInboxDraft === "function") (0, shared.clearEmptyInboxDraft)(inboxCur);
    const draft = inboxDraft?.loading ? (inboxDraft.text ? { ...inboxDraft, loading: false } : null) : inboxDraft;
    const mentions = inboxCur ? globalThis.duomuInboxMention?.snapshot?.(inboxCur) || null : null;
    if (mentions) {
      if (!inboxInput) delete mentions.reply;
      if (!draft) delete mentions.aiDraft;
    }
    const savedMentions = mentions && Object.keys(mentions).length ? mentions : null;
    inboxTopicDrafts.set(inboxTopicContext, { input: inboxInput, draft, aiFooter: inboxAiFooter, aiFooterManual: inboxAiFooterManual, mentions: savedMentions, revisions: inboxEditorRevisions });
    shared.inboxDraftSeq++;
    const next = inboxTopicDrafts.get(threadID);
    inboxInput = next?.input || "";
    inboxDraft = next?.draft || null;
    inboxAiFooter = next?.aiFooter ?? true;
    inboxAiFooterManual = !!next?.aiFooterManual;
    inboxEditorRevisions = next?.revisions || { reply: ++inboxEditorRevision, aiDraft: ++inboxEditorRevision };
    inboxHandoffEdit = {};
    inboxTopicContext = threadID;
    inboxJumpBack = null;
    if (inboxCur) {
      if (next?.mentions) globalThis.duomuInboxMention?.restore?.(inboxCur, next.mentions);
      else globalThis.duomuInboxMention?.clear?.(inboxCur);
    }
  }
  // 收件箱's channel (飞书, 微信 …, or 已交给 AI) and each channel's filter, kept.
  let inboxChannel = shared.store.get("inboxChannel", ""), inboxSubs = shared.store.get("inboxSubs", {});
  const { messagesPage: wbMessagesPage, inboxPath: legacyInboxPath } = window.duomuWorkbenchShell;
  const wbMessages = window.duomuWorkbenchMessages;
  const workbenchInbox = () => shared.view === "wb" && shared.current === wbMessagesPage;
  const inboxOpen = () => workbenchInbox() ? !(0, shared.$)("#wb-messages").hidden
    : shared.view === "auto" && autoTab === "inbox";
  const shownAutoTab = () => workbenchInbox() ? "inbox" : autoTab;
  let wbInboxChannel = wbMessages.channel, wbInboxFilter = "need", wbInboxSelectFirst = false;
  let wbInboxSearchOpen = false;
  const selectedInboxChannel = () => workbenchInbox() ? wbInboxChannel : inboxChannel;
  const selectedInboxFilter = (channel = selectedInboxChannel()) => workbenchInbox() ? wbInboxFilter : inboxSubs[channel];
  const workbenchNeedsAttention = () => workbenchInbox() && wbInboxChannel === wbMessages.channel && wbInboxFilter === "need";
  const inboxControls = () => workbenchInbox() ? (0, shared.$)("#wb-messages-overview") : (0, shared.$)("#auto-body");
  const shownInboxConvs = (r, channel = selectedInboxChannel()) =>
    duomuExt.inboxShown(r, channel, selectedInboxFilter(channel), inboxQuery, inboxSearchMatches, workbenchInbox());
  async function commitInboxConv(id, change) {
    if (shared.autoInflight.inbox) {
      try { await shared.autoInflight.inbox; } catch (err) { console.debug("Inbox refresh:", err.message); }
    }
    const r = shared.autoData.inbox;
    if (r?.convs) shared.autoData.inbox = { ...r, convs: r.convs.map((c) => c.id === id ? change(c) : c) };
    if (shared.view === "wb" || shared.hostedPage) shared.workbench.refreshInboxCount();
    shared.tabShell?.recheck();
  }
  const inboxFilters = duomuInboxFilters.bind((0, shared.$)("#auto-body"), shared.narrow);
  const wbInboxFilters = duomuInboxFilters.bind((0, shared.$)("#wb-messages-overview"), shared.narrow);
  const wbFilterMenu = duomuInboxFilters.bindMenu((0, shared.$)("#wb-messages-overview"), "wb-messages-filter-menu", () => {
    if (shared.autoData.inbox) (0, shared.updateWorkbenchInboxHeader)(shared.inboxList.present(shared.autoData.inbox), true);
  });
  const inboxList = duomuInboxList.bind((0, shared.$)("#auto-body"), {
    data: () => shared.autoData.inbox, api:shared.api, toast:shared.toast,
    active: () => inboxOpen() ? inboxCur : "",
    draw: (fromPoll = false) => {
      if (inboxOpen()) (0, shared.drawAuto)(shared.autoData.inbox, null, fromPoll);
      else if (typeof shared.updateMobileBadges === "function") shared.updateMobileBadges();
    },
    commit: commitInboxConv,
  });
  // While someone types, a newer answer waits to be drawn: of its messages only
  // those that read the same on the screen can have been seen.
  function drawnOf(shown, latest) {
    if (shown.msgs === latest.msgs) return latest;
    const drawn = new Map((shown.msgs || []).map((m) => [m.id, m]));
    const reads = (m) => JSON.stringify([m.text, m.view]);
    return { ...latest, msgs: (latest.msgs || []).filter((m) => drawn.has(m.id) && reads(drawn.get(m.id)) === reads(m)) };
  }
  // Everything that tells the source how far someone read goes through here. A
  // kept copy is not what the conversation holds now, so it counts for nothing,
  // and neither does the answer to the read until it is drawn over that copy.
  function inboxReadView() {
    const shown = shared.inboxShown;
    if (!shown || shown.kept || shown.ahead || shown.history_unavailable) return null;
    if (!inboxOpen() || inboxPreviewSelection || inboxLark.interacting() || !inboxCur || inboxDetail?.history_unavailable || !inboxDetail?.history?.read) return null;
    const list = (0, shared.$)("#inbox-detail .conv-msgs");
    return list ? { detail: drawnOf(shown, inboxDetail), list } : null;
  }
  async function writeInboxRead(id, message, seenIds = [], seenOnly = false) {
    const body = { id, message_id: message.id, position: message.inbox_position };
    if (Array.isArray(seenIds) && seenIds.length) body.seen_ids = seenIds;
    if (seenOnly) {
      await (0, shared.api)("/api/inbox/read-seen", { body });
      return {};
    }
    const { conv } = await (0, shared.api)("/api/inbox/read-through", { body });
    const apply = (current) => duomuInboxReadProgress.apply(current, conv);
    if (inboxDetail?.conv.id === id) {
      inboxDetail = { ...inboxDetail, conv: apply(inboxDetail.conv) };
      (0, shared.refreshInboxUnread)(inboxDetail);
      (0, shared.resolveInboxUnread)(inboxDetail);
    }
    await commitInboxConv(id, (current) => duomuInboxReadProgress.apply(current, conv, false));
    if (inboxOpen()) {
      const listed = inboxList.present(shared.autoData.inbox)?.convs?.find((c) => c.id === id);
      const listChanged = listed && !listed.unread && !message.inbox_position.stream.startsWith("r:");
      if (listChanged) (0, shared.drawAuto)(shared.autoData.inbox, null, true);
      else {
        if (listed) duomuExt.syncInboxUnreadBadge((0, shared.$)("#auto-body"), listed);
        if (id === inboxCur) (0, shared.drawAuto)(shared.autoData.inbox, null, true, true);
      }
    }
    return conv;
  }
  const inboxReadProgress = duomuInboxReadProgress.bind({ current: inboxReadView, write: writeInboxRead, notify: shared.toast });
  const inboxCommentProgress = duomuInboxReadProgress.bind({
    current: () => {
      const view = inboxReadView();
      if (!view) return null;
      const { topicRoot, topicMsgs } = inboxLark.opts();
      const source = topicMsgs?.find((m) => m.id === (topicRoot?.source_id || topicRoot?.id))?.comment_boundary;
      const conv = view.detail.conv;
      if (!source || source.account !== conv.read_source?.account) return null;
      return { list: view.list, detail: { conv: { id: conv.id, read_source: source, read_through: conv.read_topics?.[source.stream] }, msgs: topicMsgs } };
    },
    write: writeInboxRead, notify: shared.toast,
  });
  function scheduleInboxReads() {
    inboxReadProgress.schedule();
    inboxCommentProgress.schedule();
  }
  function resetInboxReads() {
    inboxReadProgress.reset();
    inboxCommentProgress.reset();
  }
  function inboxReadSnapshot(id, replyTo = "") {
    if (!id || id !== inboxCur || inboxTopicContext || inboxPreviewSelection) return null;
    return inboxReadProgress.snapshot(replyTo);
  }
  function engageInboxPreview() {
    if (!inboxPreviewSelection) return;
    inboxPreviewSelection = false;
    if ((0, shared.openingReadsAll)(shared.inboxShown)) inboxList.seen(inboxCur);
    scheduleInboxReads();
  }
  const showGitHubInbox = () => inboxOpen() && selectedInboxChannel() === "github" && !!shared.autoData.inbox?.channels?.github;
  const githubInbox = duomuGitHubInbox.bind((0, shared.$)("#auto-body"), {
    api:shared.api, esc:shared.esc, shortTime: duomuExt.shortTime, toast:shared.toast, busy:shared.busy, ask:shared.ask, active: showGitHubInbox,
    redraw: () => { if (showGitHubInbox()) (0, shared.drawAuto)(shared.autoData.inbox); },
    refresh: async () => { await (0, shared.loadAuto)(); },
    refreshRead: async (login, items) => {
      if (shared.autoInflight.inbox) {
        try { await shared.autoInflight.inbox; } catch (err) { console.debug("Inbox refresh:", err.message); }
      }
      const inbox = shared.autoData.inbox, github = inbox?.channels?.github;
      if (items.length && github?.view?.login === login) {
        const reads = new Map(items.map((it) => [it.id, it]));
        const view = { ...github.view, items: github.view.items.map((it) => {
          const read = reads.get(it.id);
          return read && read.version === it.version && read.read_generation === it.read_generation ? { ...it, unread: false } : it;
        }) };
        shared.autoData.inbox = { ...inbox, channels: { ...inbox.channels, github: { ...github, view } } };
        if (showGitHubInbox()) (0, shared.drawAuto)(shared.autoData.inbox);
      }
      const updated = await (0, shared.fetchAuto)("inbox");
      if (showGitHubInbox()) (0, shared.drawAuto)(updated);
    },
    leaveLink: shared.leaveInboxLink,
    useDraft: shared.markInboxReminderUsed,
    editDraft: (id, text, rev) => (0, shared.editReminderDraft)(id, text, rev),
    draftClaim: (id, text, rev) => (0, shared.reminderClaim)(id, text, rev),
    draftState: (id) => (0, shared.reminderDraftState)?.(id) || null,
    handOffOnce: (...args) => (0, shared.handOffOnce)(...args),
  });
  const inboxFileDrafts = new Map();
  let inboxFileBox = null;
  duomuInboxLark.init(shared.esc);
  globalThis.duomuInboxMention?.attach((0, shared.$)("#auto-body"), {
    detail: () => inboxOpen() ? inboxDetail : null,
    action: (body) => (0, shared.api)("/api/inbox/lark-action", { body }),
  });
  window.duomuInboxProfile?.bind((0, shared.$)("#auto-body"), {
    narrowMQ: shared.narrowMQ,
    esc: shared.esc,
    read: async (body) => (await (0, shared.api)("/api/inbox/lark-action", { body: { ...body, action: "get_user_profile" } })).profile,
    copy: (...args) => (0, shared.copyText)(...args),
    openDM: (id) => (0, shared.openInboxConv)(id),
  });
  const inboxLark = duomuInboxLark.bind((0, shared.$)("#auto-body"), {
    detail: () => inboxOpen() ? inboxDetail : null,
    convs: () => shared.autoData.inbox?.convs || [],
    draw: () => { if (inboxOpen()) (0, shared.drawAuto)(shared.autoData.inbox); },
    menuSnapshot: () => history.state?.inboxMenu,
    menuStep: (inboxMenu, replace) => {
      if (replace && history.state?.inboxMenu) history.replaceState({ ...history.state, inboxMenu }, "");
      else (0, shared.layerStep)({ inboxMenu });
    },
    menuBack: () => {
      if (!history.state?.inboxMenu) return;
      const done = new Promise((resolve) => addEventListener("popstate", resolve, { once: true }));
      history.back();
      return done;
    },
    action: (body) => (0, shared.api)("/api/inbox/lark-action", { body }),
    narrow:shared.narrow,
    reload: async () => {
      inboxDetails.delete(inboxCur);
      shared.inboxLoading = null;
      await (0, shared.loadConv)();
      if (inboxOpen()) (0, shared.drawAuto)(shared.autoData.inbox);
    },
    replyMode: () => { inboxMode = "reply"; },
    topicScroll: (previous, next) => {
      inboxJumpBack = null;
      inboxFilterScrolls.set(previous, (0, shared.captureInboxMessagePosition)((0, shared.$)("#inbox-detail .lark-topic-feed")));
      inboxParentScroll = inboxFilterScrolls.get(next) || null;
      inboxFilterFocus = next;
      inboxNeedBottom = true;
    },
    topicChanged: (threadID, fromHistory, rootID, opener) => {
      if (threadID && !inboxTopicContext) {
        inboxParentScroll = (0, shared.captureInboxMessagePosition)((0, shared.$)("#inbox-detail .conv-msgs"));
        inboxTopicFocus = { id: rootID, opener };
      }
      switchInboxTopic(threadID);
      inboxNeedTop = !!threadID;
      inboxNeedBottom = !threadID;
      if (threadID && !fromHistory && (0, shared.inboxTakesStep)()) (0, shared.layerStep)({ inboxTopic: threadID });
    },
    topicBack: (threadID) => {
      if (shared.activeInboxLink?.topic && threadID && threadID === shared.activeInboxLink.topicThread) {
        (0, shared.leaveInboxLink)();
        return false;
      }
      if (!threadID || !(0, shared.inboxTakesStep)() || history.state?.inboxTopic !== threadID || shared.navCur <= 0) return false;
      history.back();
      return true;
    },
    busy:shared.busy, toast:shared.toast, copy: shared.copyText,
    readThrough: (message) => (message.inbox_position.stream.startsWith("r:") ? inboxCommentProgress : inboxReadProgress).through(message),
  });
  function inboxReferenceOnly() {
    return inboxMode === "ai" && inboxDetail?.conv?.send_media === "none";
  }
  function selectInboxFiles() {
    const forDuomu = inboxMode === "collie";
    const machine = forDuomu ? shared.sup?.router?.machine || "" : "";
    const key = `${inboxCur}:${inboxTopicContext}:${forDuomu ? "collie:" + machine : inboxReferenceOnly() ? "reference" : "ext"}`;
    let d = inboxFileDrafts.get(key);
    if (!d) {
      d = { key, machine, hub: forDuomu ? (0, shared.hubOf)(machine) : null, files: [] };
      inboxFileDrafts.set(key, d);
    }
    return d;
  }
  function inboxImageError(files) {
    const image = /^(image\/(png|jpeg|gif|webp))$/i;
    const extension = /\.(png|jpe?g|gif|webp)$/i;
    const unsupported = files.find(({file, name}) =>
      !image.test(file?.type || "") && !(extension.test(name) && (!file?.type || file.type === "application/octet-stream")));
    if (!unsupported) return "";
    return unsupported.file?.type?.startsWith("image/")
      ? (globalThis.DuomuI18n?.t("inbox.larkImgOnly") ?? "飞书仅支持 PNG、JPEG、GIF 和 WebP 图片")
      : (globalThis.DuomuI18n?.t("inbox.larkNoOtherFiles") ?? "飞书扩展目前支持文字和图片，暂不支持发送其他文件");
  }
  function syncInboxMediaWarn() {
    const box = (0, shared.$)("#inbox-detail .conv-cbox");
    const warn = box?.querySelector("[data-conv-media-warn]");
    if (!warn) return;
    const files = inboxCur ? selectInboxFiles().files : [];
    const unsupported = files.length > 0 && box.dataset.sendMedia === "none";
    const reference = files.length > 0 && inboxReferenceOnly();
    const imageError = box.dataset.sendMedia === "images" ? inboxImageError(files) : "";
    warn.hidden = !unsupported && !reference && !imageError;
    if (reference) {
      warn.textContent = (globalThis.DuomuI18n?.t("inbox.filesRefOnly") ?? "附件仅供 AI 起草参考，确认时只发送文字");
    } else if (unsupported) {
      const c = inboxDetail?.conv;
      const ch = globalThis.DuomuI18n?.localizeExtLabel?.(c?.ext, c?.label) || c?.label || (globalThis.DuomuI18n?.t("inbox.thisExt") ?? "该扩展");
      warn.textContent = (globalThis.DuomuI18n?.t("inbox.filesUnsupported", { ch }) ?? "{ch}扩展目前只发文字，图片或文件暂不能直接发回{ch}（可切到「发给 Duomu」携带附件分析）".replace(/\{(\w+)\}/g, (_, k) => ({ ch })[k] ?? ""));
    } else {
      warn.textContent = imageError;
    }
  }
  function bindInboxComposer() {
    (0, shared.syncInboxSending)();
    const box = (0, shared.$)("#inbox-detail .conv-cbox");
    if (!box) { inboxFileBox = null; return; }
    if (!box._filesBound) {
      box._filesBound = true;
      box._fileBox = (0, shared.bindFiles)(box, selectInboxFiles, () => selectInboxFiles().files, syncInboxMediaWarn);
    }
    inboxFileBox = box._fileBox;
    inboxFileBox.draw();
  }
  function syncInboxChrome() {
    const opened = inboxOpen() && !!(showGitHubInbox() ? githubInbox.current() : inboxCur);
    (0, shared.$)("#v-auto")?.classList.toggle("inbox-detail-open", !workbenchInbox() && opened);
    (0, shared.$)("#v-wb")?.classList.toggle("inbox-detail-open", workbenchInbox() && opened);
    document.body.classList.toggle("conv-detail-open", opened);
  }
});
