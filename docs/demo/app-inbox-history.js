duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get convName() { return convName; },
    get wechatThreadName() { return wechatThreadName; },
    get resolveInboxUnread() { return resolveInboxUnread; },
    get refreshInboxUnread() { return refreshInboxUnread; },
    get maybeLoadInboxOlder() { return maybeLoadInboxOlder; },
    get loadInboxOlder() { return loadInboxOlder; },
    get jumpToInboxUnread() { return jumpToInboxUnread; },
    get highlightInboxMessage() { return highlightInboxMessage; },
    get inboxLoading() { return inboxLoading; }, set inboxLoading(value) { inboxLoading = value; },
    get expireClosedInboxConvs() { return expireClosedInboxConvs; },
    get forgetClosedInboxConvs() { return forgetClosedInboxConvs; },
    get invalidateInboxConvs() { return invalidateInboxConvs; },
    get loadConv() { return loadConv; },
    get preloadInboxConv() { return preloadInboxConv; },
    get inboxConvReading() { return inboxConvReading; },
    get openingReadsAll() { return openingReadsAll; },
    get retryInboxConv() { return retryInboxConv; },
    get setConv() { return setConv; },
    get extConfigure() { return extConfigure; },
    get refreshExtAvatar() { return refreshExtAvatar; },
    get clearInboxDetails() { return clearInboxDetails; },
    get forgetInboxExtension() { return forgetInboxExtension; },
    get forgetInboxAccount() { return forgetInboxAccount; },
    get hooksSub() { return hooksSub; },
    get botSettingsOpen() { return botSettingsOpen; },
    get refreshBotAgent() { return refreshBotAgent; },
    get botAgentHTML() { return botAgentHTML; },
    get saveBotAgent() { return saveBotAgent; },
  };

  // ───────────────────────────── extensions: 收件箱 and the 接入 cards
  const convName = (thread) => {
    const c = (shared.autoData.inbox?.convs || []).find((x) => "ext:" + x.id === thread);
    const label = c ? (globalThis.DuomuI18n?.localizeExtLabel?.(c.ext, c.label) || c.label) : "";
    return c ? `${label} · ${c.name || c.chat}` : thread.replace(/^ext:/, "");
  };
  const wechatThreadName = (thread) => thread?.startsWith("ext:wechat:") ? convName(thread) : thread;
  function resolveInboxUnread(detail, entering = false) {
    const u = shared.inboxUnread;
    if (!detail || !u || u.conv !== shared.inboxCur) return;
    if (!u.anchorId && detail.history) {
      u.anchorId = duomuInboxHistory.firstUnread(detail, u);
      u.exact = !!u.anchorId;
      if (entering && !u.exact) u.jump = false;
    } else if (!u.anchorId && entering) {
      const msgs = detail.lark?.topic_mode ? (detail.msgs || []).filter(duomuInboxLark.isRoot) : (detail.msgs || []);
      u.anchorId = msgs[Math.max(0, msgs.length - u.count)]?.id || "";
    }
    const { id, more } = duomuInboxHistory.unreadMention(detail, u, shared.inboxOlder?.next);
    u.mentionId = id || "";
    u.mentionMore = !!more;
  }
  function refreshInboxUnread(detail) {
    const u = shared.inboxUnread, source = detail.conv.read_source, through = detail.conv.read_through;
    if (!u?.exact || u.conv !== detail.conv.id || !source) return;
    const point = detail.msgs?.find((m) => m.id === u.anchorId)?.inbox_position;
    const covered = Math.max(source.badge, through?.stream === source.stream ? through.badge : 0);
    if (point?.stream !== source.stream || point.badge > covered) return;
    u.count = detail.conv.unread || 0;
    u.anchorId = u.count ? duomuInboxHistory.firstUnread(detail, {
      appUnread: detail.conv.app_unread, base: detail.conv.read_base,
    }) : "";
    u.jump = false;
  }
  const INBOX_HISTORY_TIMEOUT_MS = 14_000;
  const inboxLang = () => globalThis.DuomuI18n?.getLang?.() ?? "zh";
  const localizedLarkConv = (id) => id?.startsWith("larkx:") && !id.startsWith("larkx:doc:");
  const inboxConvURL = (id, lang) => "/api/inbox/conv?id=" + encodeURIComponent(id) + (lang ? "&lang=" + lang : "");
  const inboxHistoryURL = (id, before) => inboxConvURL(id, localizedLarkConv(id) ? inboxLang() : "") + "&before=" + encodeURIComponent(before);
  function maybeLoadInboxOlder(list) {
    if (!shared.inboxCur || !shared.inboxOlder?.next || shared.inboxOlder.loading || shared.inboxOlder.error) return;
    const more = list.querySelector("[data-inbox-older]");
    if (!more) return;
    if (list.scrollTop <= 1) {
      loadInboxOlder();
      return;
    }
    const button = more.getBoundingClientRect(), viewport = list.getBoundingClientRect();
    if (button.bottom >= viewport.top - list.clientHeight && button.top <= viewport.bottom + list.clientHeight) {
      shared.inboxOlderPrefetch.prime(inboxHistoryURL(shared.inboxCur, shared.inboxOlder.next));
    }
  }
  async function loadInboxOlder() {
    const history = shared.inboxOlder, id = shared.inboxCur;
    if (!history?.next || !shared.inboxDetail) return;
    if (history.loading) {
      // A locator may reach this while a scroll-triggered page read is in flight.
      // Wait for that page instead of treating the unchanged cursor as stuck.
      if (history.loadPromise) await history.loadPromise;
      return;
    }
    history.loading = true;
    history.paged = true;
    history.pages = duomuInboxHistory.merge(history.pages, shared.inboxDetail.msgs || []);
    history.error = "";
    (0, shared.drawAuto)(shared.autoData.inbox, null, true, false, true);
    const request = (async () => {
      try {
        const url = inboxHistoryURL(id, history.next), primed = shared.inboxOlderPrefetch.get(url);
        let page = primed && await primed;
        if (shared.inboxCur !== id || shared.inboxOlder !== history) return;
        if (!page) {
          page = await (0, shared.api)(url, { signal: AbortSignal.timeout(INBOX_HISTORY_TIMEOUT_MS) });
          if (shared.inboxCur !== id || shared.inboxOlder !== history) return;
        }
        history.next = page.history?.next || "";
        const older = duomuInboxHistory.applyReceipts(page.msgs || [], page.history);
        history.pages = duomuInboxHistory.merge(older, history.pages);
        shared.inboxDetail = { ...shared.inboxDetail, msgs: history.pages };
        resolveInboxUnread(shared.inboxDetail);
        if (page.history?.preview_pending) refreshOlderPreviews(id, history, url, older);
      } catch (err) {
        if (shared.inboxOlder === history) {
          history.error = err.message || (globalThis.DuomuI18n?.t("inbox.loadOlderFail") ?? "暂时无法加载更早的消息");
          if (err.code === "history_cursor" || err.status === 409) history.next = "";
        }
      } finally {
        history.loading = false;
        history.loadPromise = null;
        if (shared.inboxOlder === history && (0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, true, false, true);
      }
    })();
    history.loadPromise = request;
    await request;
  }
  async function jumpToInboxUnread(button) {
    const u = shared.inboxUnread;
    if (!u || u.mentionLoading) return;
    const wantsMention = button.hasAttribute("data-conv-jump-mention");
    const searching = wantsMention && u.mentionMore;
    if (searching) {
      u.mentionLoading = true;
      try {
        while (shared.inboxUnread === u && u.mentionMore && shared.inboxOlder?.next && !shared.inboxOlder.loading) {
          const cursor = shared.inboxOlder.next;
          await loadInboxOlder();
          if (shared.inboxOlder?.error || shared.inboxOlder?.next === cursor) break;
        }
      } finally {
        u.mentionLoading = false;
      }
      if (shared.inboxUnread !== u || shared.inboxTopicContext || !(0, shared.inboxOpen)()) return;
      resolveInboxUnread(shared.inboxDetail);
    }
    const mentionSelector = wantsMention && !u.mentionMore && u.mentionId ? `[data-msg-id="${CSS.escape(u.mentionId)}"]` : "";
    const hasMention = mentionSelector && (0, shared.$)("#inbox-detail .conv-msgs")?.querySelector(mentionSelector);
    if (hasMention) {
      u.mentionVisited = true;
      u.mentionId = "";
    }
    if (searching || hasMention) {
      (0, shared.drawAuto)(shared.autoData.inbox, null, true, true, true);
      if (u.mentionMore) { (0, shared.syncConvJumps)(); return; }
    }
    const msgs = (0, shared.$)("#inbox-detail .conv-msgs");
    const anchor = (hasMention && msgs?.querySelector(mentionSelector)) || msgs?.querySelector("[data-unread-anchor]");
    if (!anchor) return;
    const firstMsg = anchor.matches("[data-msg-id]") ? anchor : anchor.nextElementSibling;
    highlightInboxMessage(msgs, anchor, firstMsg);
    if (hasMention) {
      (0, shared.syncConvJumps)();
      if (button === document.activeElement || document.activeElement === document.body) {
        const next = (0, shared.$)("#inbox-detail [data-conv-jump-unread]:not([hidden])") ||
          (0, shared.$)("#inbox-detail [data-conv-jump-bottom]:not([hidden])");
        next?.focus({ preventScroll: true });
      }
    }
  }
  function highlightInboxMessage(msgs, anchor, row = anchor) {
    msgs.scrollTo({ top: (0, shared.inboxUnreadTop)(msgs, anchor),
      behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "instant" : "smooth" });
    if (row) { row.classList.add("flash"); setTimeout(() => row.classList.remove("flash"), 1600); }
    setTimeout(shared.syncConvJumps, 360);
  }
  async function refreshOlderPreviews(id, history, url, messages) {
    const originals = new Map(messages.map((m) => [m.id, m]));
    const active = () => shared.inboxCur === id && shared.inboxOlder === history && shared.inboxDetail?.conv?.id === id;
    for (const delay of [1000, 2000, 4000, 8000, 15000, 30000]) {
      await (0, shared.sleep)(delay);
      if (!active()) return;
      try {
        const page = await (0, shared.api)(url);
        if (!active()) return;
        const refreshed = new Map((page.msgs || []).filter((m) => m.view?.kind === "post").map((m) => [m.id, m.view]));
        let changed = false;
        history.pages = history.pages.map((m) => {
          const fresh = refreshed.get(m.id);
          const original = originals.get(m.id);
          // A receipt can replace the row while leaving its preview unchanged.
          if (!original || original.view !== m.view || !fresh || JSON.stringify(m.view) === JSON.stringify(fresh)) return m;
          const row = { ...m, view: fresh };
          originals.set(m.id, row);
          changed = true;
          return row;
        });
        if (changed) {
          shared.inboxDetail = { ...shared.inboxDetail, msgs: history.pages };
          if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, true, false, true);
        }
        if (!page.history?.preview_pending) return;
      } catch (err) {
        if (err.code === "history_cursor" || err.status === 409) return;
        console.debug("refreshing older link previews:", err.message);
      }
    }
  }
  // A first read takes about 3 s and up to 8 s when the line between the hub and
  // the extension's computer is bad (docs/pitfall/web-latency.md). Giving one up
  // early sends its answer over that line twice, so the first try outlasts the
  // hub's own limit (inboxOpenWait, 12 s); the extension still has the answer
  // for the second. A line that is down fails at once, not after these.
  const INBOX_CONV_TRY_MS = [14_000, 8000];
  const INBOX_CONV_RETRY_MS = 300;
  const INBOX_CONV_SLOW_MS = 5000;
  const INBOX_CONV_REFRESH_MS = 14_000;
  const retryableRead = (err) => !err.status || err.status >= 500 || err.status === 429;
  const readErrorText = (err) => err.name === "TimeoutError"
    ? (globalThis.DuomuI18n?.t("inbox.loadConvTimeout") ?? "读取会话超时") : err.message;
  // Nothing of the conversation is on screen. One that is really empty was read, and stays.
  const inboxConvBlank = () => !shared.inboxDetail || !!shared.inboxDetail.history_unavailable && !shared.inboxDetail.msgs?.length;
  // Extensions, by account, that did not answer in time. The hub hears of it with
  // the next read of the same one, and lets fewer reads go ahead of it.
  const timedOut = new Set();
  const inboxLine = (url) => {
    const id = decodeURIComponent(url.match(/[?&]id=([^&]*)/)?.[1] || "");
    return id.split(":", 1)[0] + "\n" + ((0, shared.inboxAccount)(id) || "");
  };
  async function readConv(url, options, retry, tries = [INBOX_CONV_REFRESH_MS]) {
    const line = inboxLine(url), after = timedOut.delete(line) ? "&timed_out=1" : "";
    const limit = AbortSignal.timeout(tries[0]);
    const started = Date.now();
    try {
      const d = await (0, shared.api)(url + after, { ...options, signal: AbortSignal.any?.([options.signal, limit]) ?? limit });
      const elapsed = Date.now() - started;
      if (elapsed >= INBOX_CONV_SLOW_MS) globalThis.duomuFeedbackDiagnostics?.recordAPI(url, options.method || "GET", "slow", elapsed);
      if (d.history_unavailable && !d.history_connecting && !d.msgs?.length && inboxConvBlank()) {
        throw new Error(globalThis.DuomuI18n?.t("inbox.larkHistUnavail") ?? "暂时无法从飞书读取最近消息");
      }
      return d;
    } catch (err) {
      if (err.name === "TimeoutError") timedOut.add(line);
      if (tries.length < 2 || !retryableRead(err) || !retry()) throw err;
      await (0, shared.sleep)(INBOX_CONV_RETRY_MS);
      if (!retry()) throw err;
      return { ...await readConv(url, options, retry, tries.slice(1)), retried: true };
    }
  }
  // Without a read boundary, opening a conversation marks all of it read. That
  // takes messages on screen, and an answer that came at once: after a second
  // try nobody can say the reader was still looking. A kept copy is no answer.
  const openingReadsAll = (d) => !!d?.msgs?.length && !d.retried && !d.kept && d.conv.kind !== "doc" && !d.history_unavailable &&
    (!d.history?.read || !d.conv.read_source);
  let inboxLoading = null;
  const inboxConvReading = () => !!inboxLoading;
  let inboxConvEpoch = 0;
  const inboxConvVersions = new Map();
  function invalidateInboxConvs(ids) {
    const next = ++inboxConvEpoch;
    let invalidatedLoadingCur = false;
    for (const id of ids || []) {
      inboxConvVersions.set(id, next);
      shared.inboxDetails?.delete?.(id);
      if (inboxLoading?.id === id) {
        inboxLoading = null;
        if (id === shared.inboxCur) invalidatedLoadingCur = true;
      }
    }
    return invalidatedLoadingCur;
  }
  const KEPT_CONVS = 30, KEPT_CHARS = 4_000_000;
  // A chat Duomu does not handle, opened or read ahead, stays in this page's
  // memory for a few minutes, and nowhere else.
  const CLOSED_KEEP_MS = 5 * 60_000;
  let closedTimer = 0;
  function expireClosedInboxConvs() {
    clearTimeout(closedTimer);
    closedTimer = 0;
    let oldest = -1;
    for (const [id, entry] of shared.inboxDetails) {
      if (entry.detail.conv.on) continue;
      const age = Date.now() - entry.at;
      if (age >= CLOSED_KEEP_MS) shared.inboxDetails.delete(id);
      else oldest = Math.max(oldest, age);
    }
    if (oldest >= 0) closedTimer = setTimeout(expireClosedInboxConvs, CLOSED_KEEP_MS - oldest);
  }
  // account: who was signed in when the read began.
  function keepInboxDetail(id, detail, sourceName, account) {
    const kept = shared.inboxDetails;
    kept.delete(id);
    // The answer may be from before the switch was turned, or another account signed in.
    if (account !== (0, shared.inboxAccount)(id) || !!detail.conv.on !== !!(listed(id) || detail.conv).on) return;
    kept.set(id, { detail, sourceName, account, at: Date.now(), chars: JSON.stringify(detail).length });
    let chars = 0;
    for (const entry of kept.values()) chars += entry.chars;
    for (const [oldest, entry] of kept) {
      if (kept.size <= KEPT_CONVS && chars <= KEPT_CHARS) break;
      kept.delete(oldest);
      chars -= entry.chars;
    }
    if (!detail.conv.on && !closedTimer) expireClosedInboxConvs();
  }
  function forgetInboxConv(id) {
    shared.inboxDetails.delete(id);
    shared.inboxPreload.drop(id);
  }
  // The list just read may say that a chat was switched off, here or on another device.
  function forgetClosedInboxConvs(convs) {
    for (const { id, on } of convs || []) {
      if (!on && shared.inboxDetails.get(id)?.detail.conv.on) shared.inboxDetails.delete(id);
    }
    shared.inboxPreload.recheck();
  }
  const listed = (id) => shared.autoData.inbox?.convs?.find((conv) => conv.id === id);
  const listName = (id) => listed(id)?.name;
  // Reads a conversation nobody has opened. The hub answers without taking note
  // of it, and nothing but the kept copy changes here.
  async function preloadInboxConv(id, signal) {
    const lang = localizedLarkConv(id) ? inboxLang() : "", version = inboxConvVersions.get(id) || 0, account = (0, shared.inboxAccount)(id);
    const d = await (0, shared.api)(inboxConvURL(id, lang) + "&prefetch=1", { signal });
    if (d.history_unavailable) throw new Error("history unavailable"); // it pauses, as after any failure
    if (signal.aborted || d.conv?.id !== id || (inboxConvVersions.get(id) || 0) !== version ||
        (lang && lang !== inboxLang())) return;
    d.msgs = duomuInboxHistory.applyReceipts(d.msgs || [], d.history);
    if (lang) d.inboxLang = lang;
    d.ahead = true; // until a real read replaces it
    keepInboxDetail(id, d, lang ? listName(id) : undefined, account);
  }
  // 重试: the read under way is given up, and what the new one brings came of a second try.
  function retryInboxConv() {
    const given = inboxLoading;
    inboxLoading = null;
    given?.controller?.abort();
    shared.inboxLoadError = "";
    shared.inboxLoadSlow = false;
    (0, shared.drawAuto)(shared.autoData.inbox);
    return loadConv(true, false, true);
  }
  // Resolves to what this read brought, or to false when it failed or another
  // took its place. What is already on screen stays there; with nothing to
  // show, the page says why and offers a retry.
  function loadConv(preview = false, openDoc = false, retried = false) {
    const id = shared.inboxCur;
    if (!id) return Promise.resolve(false);
    const lang = localizedLarkConv(id) ? inboxLang() : "";
    const version = inboxConvVersions.get(id) || 0;
    if (inboxLoading?.id === id && inboxLoading.lang === lang && inboxLoading.version === version && (!openDoc || inboxLoading.openDoc)) return inboxLoading.promise;
    const sourceName = lang ? listName(id) : undefined, account = (0, shared.inboxAccount)(id);
    const request = { id, openDoc, lang, version, controller: new AbortController() };
    const { signal } = request.controller;
    const stale = () => id !== shared.inboxCur || inboxLoading !== request || (inboxConvVersions.get(id) || 0) !== version;
    inboxLoading = request;
    const url = inboxConvURL(id, lang);
    const waiting = inboxConvBlank() && !shared.inboxLoadError;
    const slow = waiting && setTimeout(() => {
      if (stale() || shared.inboxDetail) return;
      shared.inboxLoadSlow = true;
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, true, true);
    }, INBOX_CONV_SLOW_MS);
    shared.inboxPreload.drop(id); // from here on only this read may keep what it brings
    const fresh = openDoc
      ? readConv(url.replace("/conv?", "/conv/open?"), { method: "POST", signal }, () => false, waiting ? INBOX_CONV_TRY_MS.slice(0, 1) : undefined)
      : readConv(url, { signal }, () => !stale(), waiting ? INBOX_CONV_TRY_MS : undefined);
    // The list preview paints immediately. A small local window can arrive
    // next while the history request waits for the extension.
    if (preview && !shared.inboxDetail && (!shared.inboxPreview || shared.inboxPreview.conv.on)) {
      (0, shared.api)(url + "&preview=1").then((d) => {
        if (stale() || shared.inboxDetail || !d.local_preview || d.conv?.id !== id) return;
        shared.inboxPreview = d;
        if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, true, true);
      }).catch((err) => console.debug("loading local inbox preview:", err.message));
    }
    request.promise = fresh.then(async (d) => {
      if (stale()) return false;
      if (retried) d.retried = true;
      if (d.conv?.id !== id) {
        if (d.conv?.kind !== "doc" || d.requested !== id) throw new Error((globalThis.DuomuI18n?.t("inbox.loadConvFail") ?? "读取会话失败"));
        d.conv = { ...d.conv, id };
      }
      const prev = shared.inboxDetail;
      if (d.history_unavailable && prev?.conv?.id === id && (!lang || lang === prev.inboxLang) && (!prev.history_unavailable || prev.history_loaded)) {
        d = {
          ...d,
          msgs: duomuInboxHistory.merge(prev.msgs || [], d.msgs || []),
          history: prev.history,
          lark: prev.lark,
          outbox: d.outbox ?? prev.outbox,
          history_loaded: true,
          // Still the messages of a copy, whatever this answer added.
          ...(prev.kept && { kept: true }),
          ...(prev.ahead && { ahead: true }),
        };
      }
      if (!!shared.inboxDetail?.lark?.topic_mode !== !!d.lark?.topic_mode) {
        shared.inboxNeedBottom = true;
      }
      d.msgs = duomuInboxHistory.applyReceipts(d.msgs || [], d.history);
      if (lang) d.inboxLang = lang;
      shared.inboxDetails.delete(id);
      if (!d.history_unavailable || d.history_loaded) { // a kept window reopens with the failure still shown
        keepInboxDetail(id, d, sourceName, account);
      }
      if (!shared.inboxOlder?.paged && !shared.inboxOlder?.loading && !d.history_unavailable && shared.inboxOlder?.next !== d.history?.next) {
        shared.inboxOlderPrefetch.cancel();
        shared.inboxOlder = d.history ? { ...d.history, pages: [] } : null;
      } else if (shared.inboxOlder?.paged) {
        const shown = shared.inboxDetail?.msgs;
        if (shared.inboxOlder.pages !== shown) shared.inboxOlder.pages = duomuInboxHistory.merge(shared.inboxOlder.pages, shown || []);
        shared.inboxOlder.pages = duomuInboxHistory.merge(shared.inboxOlder.pages, d.msgs || []);
        shared.inboxOlder.pages = duomuInboxHistory.applyReceipts(shared.inboxOlder.pages, d.history);
        d = { ...d, msgs: shared.inboxOlder.pages };
      }
      shared.inboxDetail = d;
      shared.inboxPreview = null;
      shared.inboxLoadError = "";
      refreshInboxUnread(d);
      resolveInboxUnread(d);
      await shared.inboxLark.refreshTopic();
      await shared.inboxLark.refreshReply?.();
      return stale() ? false : d;
    }).catch((err) => {
      if (stale()) return false;
      if (err.status === 404) {
        shared.inboxDetails.delete(id);
        shared.inboxCur = ""; shared.inboxDetail = shared.inboxPreview = null; shared.inboxLark.reset(); (0, shared.toast)(err.message, "attn");
        if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox);
        return false;
      }
      if (inboxConvBlank()) {
        if (shared.inboxDetail) shared.inboxPreview = { conv: shared.inboxDetail.conv };
        shared.inboxDetail = null;
        shared.inboxLoadError = readErrorText(err);
      } else {
        console.debug("refreshing conversation:", err.message);
        // The list already shows something newer than this copy, or nobody has read
        // the chat since it was read ahead and an edit or a recall may be missing: say so.
        if (shared.inboxDetail.behind || shared.inboxDetail.ahead) shared.inboxDetail = { ...shared.inboxDetail, history_unavailable: true, history_loaded: true };
      }
      return false;
    }).finally(() => {
      clearTimeout(slow);
      if (inboxLoading !== request) return;
      inboxLoading = null;
      shared.inboxLoadSlow = false;
      shared.inboxPreload.look();
    });
    return request.promise;
  }
  async function setConv(body) {
    const id = shared.inboxCur;
    try {
      await (0, shared.api)("/api/inbox/conv", { body: { id, ...body } });
      forgetInboxConv(id);
      if (id === shared.inboxCur) {
        inboxLoading?.controller?.abort();
        inboxLoading = null;
      }
      await Promise.all([id === shared.inboxCur && loadConv(), (0, shared.fetchAuto)("inbox")]);
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, id !== shared.inboxCur);
    } catch (err) { (0, shared.toast)(err.message, "attn"); }
  }
  async function extConfigure(id, body, done) {
    try {
      const result = id === "kb" && typeof body.enabled === "boolean"
        ? await shared.configureKBEnabled(body.enabled)
        : await (0, shared.api)("/api/ext/" + encodeURIComponent(id), { body });
      if (id === "prompt-buttons" && typeof body.enabled === "boolean") typeof shared.setPromptButtonsEnabled === "function" && shared.setPromptButtonsEnabled(result.setting.enabled);
      clearInboxDetails(id);
      if (body.enabled === false && result.webhook_cleanup?.length) (0, shared.toast)((globalThis.DuomuI18n?.t("ext.disabledGhCleanup") ?? "已关闭，部分 GitHub Webhook 待手动清理"), "attn");
      else if (done) (0, shared.toast)(done);
      await Promise.all([(0, shared.fetchAuto)("ext"), (0, shared.fetchAuto)("inbox").catch(() => {})]);
      if (shared.inboxDetail?.conv?.ext === id) { inboxLoading = null; loadConv().catch(() => {}); }
      (0, shared.fetchHeaderStatus)({ fresh: true });
      if (shared.view === "auto" && shared.autoTab === "hooks") (0, shared.drawAuto)(shared.autoData.settings);
      return true;
    } catch (err) { (0, shared.toast)(globalThis.DuomuI18n?.localizeServerError?.(err) ?? err.message, "attn"); return false; }
  }
  async function refreshExtAvatar(id) {
    clearInboxDetails(id);
    await Promise.all([(0, shared.fetchAuto)("ext"), (0, shared.fetchAuto)("inbox").catch(() => {})]);
    if (shared.inboxDetail?.conv?.ext === id) { inboxLoading = null; await loadConv().catch(() => {}); }
    if (shared.view !== "auto" || shared.autoTab !== "hooks") return;
    const dirty = (0, shared.$)("#auto-body .ext-config.dirty");
    if (dirty) {
      const v = (shared.autoData.ext?.extensions || []).find((x) => x.manifest.id === id);
      const box = dirty.querySelector(".ext-avatar");
      if (v && box) box.outerHTML = duomuExt.wechatAvatarField(v);
      return;
    }
    (0, shared.drawAuto)(shared.autoData.settings);
  }
  function clearInboxDetails(ext) {
    shared.inboxPreload.stop();
    for (const [id, cached] of shared.inboxDetails) {
      if (cached.detail.conv.ext === ext) shared.inboxDetails.delete(id);
    }
  }
  let activeInboxLang = inboxLang();
  globalThis.DuomuI18n?.onChange?.(({ lang }) => {
    if (lang === activeInboxLang) return;
    activeInboxLang = lang;
    clearInboxDetails("larkx");
    const id = shared.inboxCur;
    if (!localizedLarkConv(id)) return;
    if (inboxLoading?.id === id && inboxLoading.lang !== lang) inboxLoading = null;
    shared.inboxOlderPrefetch.cancel();
    shared.inboxOlder = null;
    shared.inboxPreview = null;
    if (!(0, shared.inboxOpen)()) {
      shared.inboxDetail = null;
      return;
    }
    return loadConv().then(() => {
      if (shared.inboxCur === id && activeInboxLang === lang && (0, shared.inboxOpen)()) {
        const active = globalThis.document?.activeElement;
        const composer = active?.matches?.("#inbox-detail [data-conv-draft-text], #inbox-detail [data-conv-input]") ? active : null;
        const sel = composer ? [composer.selectionStart, composer.selectionEnd] : null;
        const attr = composer?.hasAttribute("data-conv-draft-text") ? "[data-conv-draft-text]" : composer ? "[data-conv-input]" : "";
        if (composer && attr === "[data-conv-draft-text]" && shared.inboxDraft && shared.inboxDraft.text !== composer.value) {
          shared.inboxDraft = { ...shared.inboxDraft, text: composer.value };
        } else if (composer && attr === "[data-conv-input]" && shared.inboxInput !== composer.value) {
          shared.inboxInput = composer.value;
        }
        (0, shared.drawAuto)(shared.autoData.inbox, null, false, true);
        if (attr) {
          const next = (0, shared.$)(`#inbox-detail ${attr}`);
          if (next) {
            next.focus({ preventScroll: true });
            if (sel && sel[0] != null) next.setSelectionRange(sel[0], sel[1]);
          }
        }
      }
    });
  });
  function forgetInboxAccount(switched = false) {
    shared.inboxPreload.stop();
    // Chats too: both accounts may be in the same one.
    for (const id of [...shared.inboxDetails.keys()]) if (id.startsWith("larkx:")) shared.inboxDetails.delete(id);
    window.duomuInboxDocs?.clear();
    if (inboxLoading?.id.startsWith("larkx:")) {
      inboxLoading.controller?.abort();
      inboxLoading = null;
    }
    if (shared.inboxCur.startsWith(switched ? "larkx:" : "larkx:doc:")) (0, shared.closeInboxConv)(true, false);
  }
  function forgetInboxExtension(ext) {
    clearInboxDetails(ext);
    if (ext === "larkx") forgetInboxAccount();
    if (inboxLoading?.id.startsWith(ext + ":")) inboxLoading = null;
    if (shared.inboxCur.startsWith(ext + ":")) (0, shared.closeInboxConv)(true);
  }
  // The 接入 page open: "" the list, ext/<id>, reply, markets or webhooks.
  const hooksSub = () => (shared.current && shared.current.startsWith("hooks/") ? shared.current.slice(6) : "");
  const botSettingsOpen = () => shared.view === "auto" && shared.autoTab === "hooks" && /^ext\/lark-bot(?:\/|$)/.test(hooksSub());
  const botAgentPath = "/api/ext/lark-bot/agent";
  function refreshBotAgent(bot) {
    const id = bot.id, binding = bot.binding.id;
    if (shared.botAgents.get(id)?.binding === binding) return;
    const entry = { binding };
    shared.botAgents.set(id, entry);
    (0, shared.api)(`${botAgentPath}?bot_id=${encodeURIComponent(id)}`).then((data) => {
      entry.data = data;
    }, (err) => {
      entry.data = { error: err.message };
    }).finally(() => {
      if (botSettingsOpen() && shared.botAgents.get(id) === entry) (0, shared.drawAuto)(shared.autoData.settings);
    });
  }
  function botAgentHTML(bot, view) {
    const entry = shared.botAgents.get(bot.id);
    const data = entry?.binding === bot.binding?.id ? entry?.data : null;
    const head = `<header><h4>${(globalThis.DuomuI18n?.t("bot.agentTitle") ?? "专属 Agent")}</h4><p>${(globalThis.DuomuI18n?.t("bot.agentDesc") ?? "启用后，这只机器人的请求由专属 Agent 处理，各会话保留自己的上下文。更改启动配置后，新请求会开始新会话。")}</p></header>`;
    if (!view.setting.enabled || view.proc?.state !== "running" || !bot.binding?.id || bot.state !== "ok") {
      return `<section class="set-sec lark-bot-agent">${head}<p class="ext-desc">${(globalThis.DuomuI18n?.t("bot.agentNeedConn") ?? "连接机器人后可配置。")}</p></section>`;
    }
    if (!data || data.error) {
      return `<section class="set-sec lark-bot-agent">${head}<p class="ext-desc" role="status">${(0, shared.esc)(data?.error || (globalThis.DuomuI18n?.t("bot.agentLoading") ?? "正在读取配置…"))}</p>
        ${data?.error ? `<div><button type="button" class="btn small" data-bot-agent-retry="${(0, shared.esc)(bot.id)}">${(globalThis.DuomuI18n?.t("common.retry") ?? "重试")}</button></div>` : ""}</section>`;
    }
    return `<form class="set-sec lark-bot-agent" data-bot-agent="${(0, shared.esc)(bot.id)}" data-binding="${(0, shared.esc)(data.binding)}">
      ${head}
      <label class="check"><input type="checkbox" name="enabled" ${data.enabled ? "checked" : ""}>${(globalThis.DuomuI18n?.t("bot.agentEnable") ?? "为此机器人配置专属 Agent")}</label>
      ${(0, shared.workerAgentFields)(data, { showMachine: true, machineTitle: (globalThis.DuomuI18n?.t("bot.agentMachineTitle") ?? "Agent 在哪台电脑上运行") })}
      <p class="ext-desc">${(globalThis.DuomuI18n?.t("bot.agentDirNote") ?? "目录同时用于本人私聊与群聊。群聊沿用同一套启动参数与权限模式，Alias 原样生效，安全约束由提示词承担。")}</p>
      <label class="check"><input type="checkbox" name="limit_to_cwd" ${data.limit_to_cwd ? "checked" : ""}><span>${(globalThis.DuomuI18n?.t("bot.agentLimitCwd") ?? "提示 Agent 只访问工作目录")}
        <small>${(globalThis.DuomuI18n?.t("bot.agentLimitCwdHint") ?? "这条提示只约束 Agent 的行为。实际文件权限取决于运行环境。")}</small></span></label>
      <label>${(globalThis.DuomuI18n?.t("bot.agentExtraInstr") ?? "附加指令")}<textarea name="instructions" rows="2" maxlength="2000">${(0, shared.esc)(data.instructions || "")}</textarea></label>
      <div class="form-actions"><button class="btn primary small">${(globalThis.DuomuI18n?.t("common.save") ?? "保存")}</button></div>
    </form>`;
  }
  async function saveBotAgent(form) {
    const button = form.querySelector('button[type="submit"], .form-actions button');
    if (button.hasAttribute("aria-busy")) return;
    const id = form.dataset.botAgent, entry = shared.botAgents.get(id);
    const body = {
      ...(0, shared.workerAgentValues)(form, entry?.data || {}),
      bot_id: id, binding: form.dataset.binding, enabled: form.enabled.checked,
      limit_to_cwd: form.limit_to_cwd.checked, instructions: form.instructions.value,
    };
    let editedWhileSaving = false;
    const markEdited = () => { editedWhileSaving = true; };
    form.addEventListener("input", markEdited);
    (0, shared.busy)(button, true, (globalThis.DuomuI18n?.t("common.saving") ?? "保存中…"));
    try {
      const data = await (0, shared.api)(botAgentPath, { body });
      if (entry && shared.botAgents.get(id) === entry) entry.data = data;
      if (!editedWhileSaving) {
        form.classList.remove("dirty");
        if (form.isConnected && botSettingsOpen()) (0, shared.drawAuto)(shared.autoData.settings);
      }
      (0, shared.toast)((globalThis.DuomuI18n?.t("bot.agentSaved") ?? "已保存专属 Agent 配置"));
    } finally {
      form.removeEventListener("input", markEdited);
      (0, shared.busy)(button, false, (globalThis.DuomuI18n?.t("common.save") ?? "保存"));
    }
  }
});
