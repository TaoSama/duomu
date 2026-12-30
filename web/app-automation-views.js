duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openWorkbenchInbox() { return openWorkbenchInbox; },
    get closeWorkbenchInbox() { return closeWorkbenchInbox; },
    get openAuto() { return openAuto; },
    get loadAuto() { return loadAuto; },
    get drawAuto() { return drawAuto; },
    get drawParkedInbox() { return drawParkedInbox; },
    get resumeInbox() { return resumeInbox; },
    get timersVersionChanged() { return timersVersionChanged; },
    get leaderSettingsHTML() { return leaderSettingsHTML; },
    get focusLeaderSettings() { return focusLeaderSettings; },
    get leaderSettingsDraft() { return leaderSettingsDraft; },
    get saveLeaderSettings() { return saveLeaderSettings; },
  };

  let guideDraft = "";
  const leaderLimit = { min: 1, max: 20, default: 6 };

  function leaderSettingsHTML(settings = {}) {
    const enabled = settings.experimental_leader_mode === true;
    return `<section class="card set-sec" id="leader-mode-settings" aria-labelledby="leader-settings-title">
      <header><h4 id="leader-settings-title">${shared.ico("settings-2")}${globalThis.DuomuI18n?.t("leader.title") ?? "实验性功能"}</h4></header>
      <div class="leader-set-switch"><span id="leader-switch-label">${globalThis.DuomuI18n?.t("leader.mode") ?? "Leader 模式"}</span>
        <button type="button" id="leader-mode-switch" class="switch" role="switch"
          aria-checked="${enabled}" data-saved="${enabled}" data-version="${Number(settings.version) || 0}"
          aria-labelledby="leader-switch-label" aria-describedby="leader-syntax" aria-controls="leader-limit-row"></button></div>
      <div id="leader-limit-row" ${enabled ? "" : "hidden"}>
        <label for="leader-max-children"><span id="leader-limit-label">${globalThis.DuomuI18n?.t("leader.maxChildren") ?? "单任务并发上限"}</span><small id="leader-limit-help">${globalThis.DuomuI18n?.t("leader.maxHelp", { def: leaderLimit.default }) ?? `单个 Leader 同时运行的子会话数量，默认 ${leaderLimit.default}。新任务使用保存后的上限。`}</small></label>
        <input id="leader-max-children" type="number" min="${leaderLimit.min}" max="${leaderLimit.max}" step="1" inputmode="numeric"
          value="${Number(settings.experimental_leader_max_children) || leaderLimit.default}" ${enabled ? "" : "disabled"} aria-labelledby="leader-limit-label" aria-describedby="leader-limit-help">
      </div>
      <div id="leader-syntax">
        <p>${globalThis.DuomuI18n?.t("leader.syntaxRule") ?? "默认沿用「派活 Agent」与电脑；可在命令后加启动配置名，或直接指定电脑（如 <code>/goal 在 laptop 执行构建检查</code>）。"}</p>
        <div class="leader-syntax-row">${globalThis.DuomuI18n?.t("leader.syntaxGoal") ?? "<code>/goal 任务</code><span>围绕目标持续推进，按需派子会话直到验收</span>"}</div>
        <div class="leader-syntax-row">${globalThis.DuomuI18n?.t("leader.syntaxLoop") ?? "<code>/loop 任务</code><span>按周期自动重复执行（Antigravity 转为 <code>/schedule</code>）</span>"}</div>
        <div class="leader-syntax-row">${globalThis.DuomuI18n?.t("leader.syntaxUltra") ?? "<code>/ultracode 任务</code><span>调用 Claude 原生工作流并行编排</span>"}</div>
      </div>
    </section>`;
  }

  function focusLeaderSettings() {
    if (!guideDraft) return;
    const section = shared.$("#leader-mode-settings");
    if (!section) return;
    section.classList.add("leader-settings-target");
    section.scrollIntoView({ block: "center", behavior: "instant" });
    section.querySelector("button").focus({ preventScroll: true });
  }

  function leaderSettingsDraft(section) {
    const button = section?.querySelector("#leader-mode-switch"), limit = section?.querySelector("#leader-max-children");
    if (!button || !limit) return { dirty: false, valid: true };
    const enabled = button.getAttribute("aria-checked") === "true";
    const savedEnabled = button.dataset.saved === "true";
    const savedLimit = Number(limit.defaultValue);
    const value = enabled ? limit.valueAsNumber : savedLimit;
    if (enabled && (!Number.isInteger(value) || value < leaderLimit.min || value > leaderLimit.max)) {
      return { dirty: true, valid: false, error: globalThis.DuomuI18n?.t("leader.limitErr", { min: leaderLimit.min, max: leaderLimit.max }) ?? `单任务并发上限须为 ${leaderLimit.min} 至 ${leaderLimit.max} 的整数`, button, limit };
    }
    return { dirty: enabled !== savedEnabled || (enabled && value !== savedLimit), valid: true, enabled, value, button, limit };
  }

  async function saveLeaderSettings(section, draft = leaderSettingsDraft(section)) {
    if (!draft.dirty) return false;
    const { button, limit, enabled, value } = draft;
    button.disabled = true;
    limit.readOnly = true;
    try {
      const data = await shared.api("/api/super/leader-mode", { body: {
        experimental_leader_mode: enabled, experimental_leader_max_children: value,
        version: Number(button.dataset.version),
      } });
      shared.invalidateSuperSettings();
      if (shared.autoData?.settings) shared.autoData.settings.leader_mode = data;
      button.setAttribute("aria-checked", String(data.experimental_leader_mode));
      button.dataset.saved = String(data.experimental_leader_mode);
      button.dataset.version = String(data.version);
      limit.value = limit.defaultValue = String(data.experimental_leader_max_children ?? value);
      section.querySelector("#leader-limit-row").hidden = !data.experimental_leader_mode;
      limit.disabled = !data.experimental_leader_mode;
      section.classList.remove("leader-settings-target");
      if (guideDraft && data.experimental_leader_mode) {
        const input = shared.$("#super-input");
        if (!input.value.trim()) {
          input.value = guideDraft;
          input.dispatchEvent(new Event("input", { bubbles: true }));
        }
        guideDraft = "";
      }
      return true;
    } catch (err) {
      if (err.status === 409) {
        limit.value = limit.defaultValue;
        shared.invalidateSuperSettings();
        shared.loadDuomuSettings();
      }
      throw err;
    } finally {
      button.disabled = false;
      limit.readOnly = false;
    }
  }

  document.addEventListener("click", (event) => {
    const button = event.target.closest("button");
    if (!button) return;
    if (button.id === "leader-mode-switch") {
      if (button.disabled) return;
      const next = button.getAttribute("aria-checked") !== "true";
      button.setAttribute("aria-checked", String(next));
      const section = button.closest("section");
      const row = section?.querySelector("#leader-limit-row");
      const limit = section?.querySelector("#leader-max-children");
      if (row) row.hidden = !next;
      if (limit) limit.disabled = !next;
    } else if (button.dataset.leaderGuide) {
      const entry = shared.chatEntries().find((entry) => entry.id === button.dataset.leaderGuide);
      if (!entry) return;
      guideDraft = entry.text;
      (0, shared.followHash)("#/settings/duomu");
    }
  });

  function openWorkbenchInbox(restore) {
    const body = (0, shared.$)("#auto-body"), host = (0, shared.$)("#wb-messages");
    if (body._memSig && !shared.memEditing) shared.memParked = { sig: body._memSig, nodes: [...body.childNodes] };
    if (host.hidden) {
      shared.wbInboxChannel = shared.wbMessages.channel;
      shared.wbInboxFilter = "need";
      shared.wbInboxSearchOpen = false;
      shared.inboxQuery = "";
      shared.wbInboxSelectFirst = !shared.inboxCur && !(0, shared.narrow)();
      body._sig = body._dsig = body._memSig = "";
      host.append(body);
      host.hidden = false;
    }
    (0, shared.$)("#wb-main").hidden = true;
    (0, shared.updateWorkbenchInboxHeader)(shared.inboxList.present(shared.autoData.inbox));
    openAuto(restore);
    (0, shared.syncInboxConv)();
  }
  function closeWorkbenchInbox() {
    clearInterval(shared.autoTimer);
    shared.inboxPreload.stop();
    shared.inboxJumpBack = null;
    shared.wbInboxSelectFirst = false;
    if (shared.inboxPreviewSelection) (0, shared.closeInboxConv)(true, false);
    (0, shared.resetInboxReads)();
    shared.inboxLark.close();
    shared.inboxSearchRequest?.abort();
    clearTimeout(shared.inboxSearchTimer);
    shared.inboxSearchTimer = null;
    const body = (0, shared.$)("#auto-body");
    body._sig = body._dsig = body._place = "";
    body._inboxSearchSig = null;
    window.duomuInboxDocs?.release(body.querySelector(".doc-card"));
    body.replaceChildren();
    (0, shared.$)("#v-auto").append(body);
    (0, shared.$)("#wb-messages").hidden = true;
    (0, shared.$)("#wb-main").hidden = false;
    (0, shared.$)("#v-wb").classList.remove("inbox-detail-open");
  }

  // Warm the other tabs when opening automation outside the inbox.
  function openAuto(restore = null, all = false) {
    const body = (0, shared.$)("#auto-body");
    const link = (0, shared.inboxLink)(shared.current || "", { extension: true }), embedded = (0, shared.workbenchInbox)();
    if (link && !shared.activeInboxLink) (0, shared.openInboxLink)(link);
    const tab = (0, shared.shownAutoTab)();
    if (tab !== "timers" && typeof shared.closeTimerHistory === "function") shared.closeTimerHistory({ silent: true });
    if (tab !== "hooks" || (0, shared.hooksSub)() !== "ext/kb") shared.stopKBSettingsPoll?.();
    // The KB tab opts the shared body into edge-to-edge layout; every other
    // tab restores the standard centered reading column.
    body.classList?.toggle?.("kb-full", tab === "kb");
    if (tab !== "kb") globalThis.duomuListFold?.detachInside?.(body);
    if (shared.botWizard && !(0, shared.botSettingsOpen)()) (0, shared.closeBotWizard)();
    // The memory tab's nodes are kept while another tab is open: parsing
    // them again is the slowest part of a switch.
    if (body._memSig && !shared.memEditing) shared.memParked = { sig: body._memSig, nodes: [...body.childNodes] };
    shared.memEditing = false;
    body._memSig = "";
    // The inbox is still in the page after a visit to another view; other tabs replace it.
    if (tab !== "inbox" || !(0, shared.$)("#auto-body #inbox-rows")) body._sig = "";
    if (!embedded) (0, shared.markTab)("#auto-tabs", shared.autoTab);
    (0, shared.syncInboxChrome)();
    clearInterval(shared.autoTimer);
    if (tab === "events" && shared.eventsSub === "logs") {
      (0, shared.activityLogsOpen)(restore);
      shared.autoTimer = setInterval(() => (0, shared.activityLogsLoad)(), 4000);
      return;
    }
    if (tab === "kb") {
      // The KB tab owns its data loading; skip the generic auto cache flow.
      drawAuto(null, restore);
      return;
    }
    const sources = (0, shared.autoSources)(tab, (0, shared.hooksSub)()), cached = shared.autoData[sources[0]];
    const missingFile = tab === "memory" && shared.memReveal && !cached?.files?.some((file) => file.name === shared.memReveal);
    const have = missingFile ? null : cached;
    if (tab !== "inbox" || !have) window.duomuInboxDocs?.release(body.querySelector(".doc-card"));
    if (tab === "memory" && have && shared.memParked?.sig === (0, shared.memSig)(have)) {
      body.replaceChildren(...shared.memParked.nodes);
      body._memSig = shared.memParked.sig;
      if (restore) (0, shared.restoreSimpleScroll)(body, restore);
      (0, shared.revealMem)();
    } else if (have || tab === "hooks") drawAuto(have, restore);
    // An open conversation, the GitHub channel and the workbench are laid out differently.
    else if (tab === "inbox" && !embedded && !shared.inboxCur && shared.inboxChannel !== "github") body.innerHTML = duomuExt.inboxSkeletonHTML(shared.inboxChannel);
    else body.innerHTML = `<div class="card" aria-busy="true"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${globalThis.DuomuI18n?.t("auto.loading") ?? "正在读取…"}</span></div></div>`;
    const loaded = loadAuto(have ? null : restore);
    if (all && tab !== "inbox") {
      for (const k of new Set(Object.values(shared.AUTO_API))) if (!sources.includes(k)) (0, shared.fetchAuto)(k).catch(() => {});
      if (shared.autoData.memory) (window.requestIdleCallback || setTimeout)(() => (0, shared.memHTML)(shared.autoData.memory));
    }
    if (tab === "inbox" || tab === "events" || tab === "hooks") shared.autoTimer = setInterval(() => loadAuto(), tab === "hooks" ? 3000 : 4000);
    loadLogos(loaded, embedded);
    if (tab === "memory") shared.autoTimer = setInterval(() => { if (!shared.memEditing) loadAuto(); }, 5000);
  }

  function loadLogos(loaded, embedded) {
    // Events may reference an extension with no inbox conversation.
    const logoTab = () => embedded ? (0, shared.workbenchInbox)() : shared.view === "auto" && ((0, shared.inboxOpen)() || shared.autoTab === "events");
    const logosLoaded = () => shared.autoData.ext || ((0, shared.shownAutoTab)() === "inbox" &&
      shared.autoData.inbox?.icon_urls && (window.duomuLarkReader?.extensionKnown() ?? true));
    if (logoTab() && !logosLoaded()) loaded.then(() => {
      const source = shared.AUTO_API[(0, shared.shownAutoTab)()];
      if (!logoTab() || logosLoaded() || shared.autoErr[source] || !shared.autoData[source]) return;
      (0, shared.fetchAuto)("ext").then(() => {
        if (!logoTab() || shared.AUTO_API[(0, shared.shownAutoTab)()] !== source || shared.autoErr[source] || !shared.autoData[source]) return;
        (0, shared.$)("#auto-body")._sig = "";
        drawAuto(shared.autoData[source], null, true);
      }, (err) => console.debug("loading extension icons:", err.message));
    });
  }

  // The parked phone inbox (app-tab-shell.js): draw what is known without
  // opening the page. False when it has to be opened in full instead.
  let drawingParked = false;
  function drawParkedInbox() {
    const body = (0, shared.$)("#auto-body"), r = shared.autoData.inbox;
    if (!r || shared.inboxCur || (0, shared.workbenchInbox)() || (0, shared.selectedInboxChannel)() === "github") return false;
    if (!body.querySelector("#inbox-rows")) {
      // Another page of this view was here.
      body._sig = body._dsig = body._memSig = "";
      body.classList.remove("kb-full");
    }
    drawingParked = true;
    try { drawAuto(r, null, true); } finally { drawingParked = false; }
    return !!body.querySelector("#inbox-rows");
  }
  function resumeInbox() {
    (0, shared.markTab)("#auto-tabs", shared.autoTab);
    clearInterval(shared.autoTimer);
    const loaded = loadAuto();
    shared.autoTimer = setInterval(() => loadAuto(), 4000);
    loadLogos(loaded, false);
    return loaded;
  }

  async function loadAuto(restore = null, opts = {}) {
    const tab = (0, shared.shownAutoTab)(), sub = (0, shared.hooksSub)(), embedded = (0, shared.workbenchInbox)();
    if (tab === "events" && shared.eventsSub === "logs") return (0, shared.activityLogsLoad)();
    if (tab === "kb") return (0, shared.openKB)?.();
    const sources = (0, shared.autoSources)(tab, sub);
    // A sign-in can still be waiting for its extension even on another 接入 page.
    if (tab === "hooks" && shared.extLogin?.waiting && !sources.includes("ext")) sources.push("ext");
    const stillOpen = () => embedded ? (0, shared.workbenchInbox)() && !(0, shared.$)("#wb-messages").hidden : shared.view === "auto" && (0, shared.shownAutoTab)() === tab
      && (0, shared.hooksSub)() === sub;
    const redrawHooks = (rest = null) => {
      if (!stillOpen()) return;
      (0, shared.resumeLogin)();
      if ((0, shared.$)("#auto-body .ext-config.dirty, #auto-body [data-bot-profile].dirty, #auto-body [data-bot-agent].dirty, #auto-body [data-ext-proxy]:focus, #auto-body .lark-bot-runtime.dirty") ||
          (shared.botWizard && (0, shared.$)("#imgedit[open]"))) return;
      drawAuto(shared.autoData[sources[0]], rest);
    };
    if (tab === "hooks" && !sub && !shared.autoData.markets && !shared.autoInflight.markets) {
      (0, shared.fetchAuto)("markets").catch(() => {}).finally(() => redrawHooks());
    }
    try {
      const requests = sources.map((src, i) => {
        const request = (0, shared.fetchAuto)(src);
        if (tab === "hooks") {
          return request.catch(() => shared.autoData[src]).finally(() => redrawHooks());
        }
        return i > 0 ? request.catch(() => shared.autoData[src]) : request;
      });
      if (tab === "inbox") {
        if (shared.inboxCur) (0, shared.loadConv)().then(() => {
          if (stillOpen()) drawAuto(shared.autoData.inbox, null, true, true);
        });
        if (!(0, shared.showGitHubInbox)() && !shared.inboxSearchTimer && !shared.inboxSearchRequest) (0, shared.refreshInboxSearch)();
      }
      if (tab === "timers") (0, shared.fetchAuto)("inbox").then(() => {
        if (stillOpen()) (0, shared.updateTimerChannels)();
      }, (err) => console.debug("loading timer channels:", err.message));
      const [r] = await Promise.all(requests);
      if (!stillOpen()) return;
      if (tab === "hooks") {
        redrawHooks(restore);
        return;
      }
      drawAuto(tab === "inbox" ? shared.autoData.inbox : r, restore, true);
      if (tab === "inbox") {
        shared.inboxList.retrySeen(shared.inboxCur);
        (0, shared.scheduleInboxReads)();
      }
      if (tab === "timers") (0, shared.updateTimerChannels)();
    } catch (err) {
      if (stillOpen()) {
        const body = (0, shared.$)("#auto-body");
        const hasTimerForm = tab === "timers" && !!body.querySelector("#timer-form");
        const region = hasTimerForm ? body.querySelector("#tm-list-region") : null;
        if (hasTimerForm && region) {
          body._sig = "";
          const retryHtml = `<div class="skel-err"><p class="ext-warn bad">${(0, shared.esc)(err.message)}</p><button type="button" class="btn small" data-auto-retry="${(0, shared.esc)(sources[0])}">${globalThis.DuomuI18n?.t("auto.retry") ?? "重试"}</button></div>`;
          if (opts.background) {
            let banner = region.querySelector("[data-tm-refresh-err]");
            if (!banner && typeof document !== "undefined" && document.createElement) {
              banner = document.createElement("div");
              banner.className = "card";
              banner.setAttribute("data-tm-refresh-err", "1");
              region.prepend?.(banner);
            }
            if (banner) banner.innerHTML = retryHtml;
          } else {
            region.innerHTML = `<div class="card">${retryHtml}</div>`;
          }
          return;
        }
        body._sig = body._dsig = body._whSig = body._memSig = "";
        window.duomuInboxDocs?.release(body.querySelector(".doc-card"));
        body.innerHTML = `<div class="card load-err"><div class="skel-err"><p class="ext-warn bad">${(0, shared.esc)(err.message)}</p><button type="button" class="btn small" data-auto-retry="${(0, shared.esc)(sources[0])}">${globalThis.DuomuI18n?.t("auto.retry") ?? "重试"}</button></div></div>`;
      }
    }
  }
  function timersVersionChanged() {
    if (typeof shared.invalidateAuto === "function") shared.invalidateAuto("timers");
    else delete shared.autoData.timers;
    if (shared.view === "wb") {
      if (typeof shared.workbench?.refreshTimers === "function") shared.workbench.refreshTimers();
      else shared.workbench?.refreshAgenda?.();
    }
    shared.tabShell?.recheck();
    if (shared.view === "auto" && (0, shared.shownAutoTab)() === "timers") {
      void loadAuto(null, { background: true });
    }
    if (shared.view === "more" && typeof shared.ensureMoreCounts === "function") {
      shared.ensureMoreCounts();
    }
  }

  // drawAuto shows r in the open tab, keeping the scroll and which folds are
  // open. Tabs with forms are left alone when the answer hasn't changed.
  function revealInboxChannel(body) {
    for (const on of body.querySelectorAll(".inbox-chs .on")) {
      const row = on.parentElement;
      if (row.scrollWidth > row.clientWidth) row.scrollLeft = Math.max(0, on.offsetLeft - row.offsetLeft - 8);
    }
  }

  // The list answer is large and unchanged most of the time: serialize each one once.
  const inboxTexts = new WeakMap();
  function inboxText(r) {
    if (!r) return "";
    let text = inboxTexts.get(r);
    if (text === undefined) inboxTexts.set(r, text = JSON.stringify(r));
    return text;
  }

  function drawAuto(r, restore = null, fromPoll = false, inboxDetailOnly = false, keepInboxAnchor = false) {
    const body = (0, shared.$)("#auto-body"), tab = drawingParked ? "inbox" : (0, shared.shownAutoTab)();
    if (tab === "inbox" && !drawingParked && !(0, shared.inboxOpen)()) { shared.tabShell?.parkedStale("inbox"); return; }
    if (tab === "kb") {
      body._sig = body._dsig = body._memSig = "";
      (0, shared.openKB)?.();
      return;
    }
    const bodyTop = () => !restore && body.clientHeight > 0 ? { scrollTop: body.scrollTop, atBottom: body.scrollHeight - body.scrollTop - body.clientHeight <= shared.AT_BOTTOM_PX } : null;
    // Reading it lays out the page, so the inbox waits until it knows it will redraw.
    let keepTop = tab === "inbox" ? null : bodyTop();
    const applyAfter = () => {
      if (restore) (0, shared.restoreSimpleScroll)(body, restore);
      else if (keepTop && !keepTop.atBottom) { (0, shared.markProgrammaticScroll)(); body.scrollTop = keepTop.scrollTop; }
    };
    if (tab === "events") {
      if (shared.eventsSub === "logs") { (0, shared.activityLogsDraw)(restore); return; }
      const lark = r.lark_threads || {};
      const links = new Map(shared.eventsSub === "threads" ? (r.threads || []).filter((th) => Object.hasOwn(lark, th.id)).map((th) => [
        th.id, (th.subscribers || []).map((name) => (0, shared.workerHref)(shared.sup.workers.find((w) => w.name === name) || { name, created_at: th.last_at })),
      ]) : []);
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const sig = JSON.stringify([lang, r, shared.eventsSub, shared.larkThreadOpen, [...links], (shared.autoData.inbox?.convs || []).filter((c) => c.ext === "wechat").map((c) => [c.id, c.name])]);
      if (sig === body._sig) { if (restore) (0, shared.restoreSimpleScroll)(body, restore); return; }
      body._sig = sig;
      const seg = (0, shared.eventsSegHTML)();
      const focused = document.activeElement;
      const focusedSub = focused?.dataset?.eventsSub;
      const thread = focused?.closest("[data-thread-row]")?.dataset.threadRow;
      const focusedLink = focused?.getAttribute("href");
      const focusedButton = focused?.matches("[data-thread-delete]") ? "[data-thread-delete]" : ".lark-thread-toggle";
      body.innerHTML = seg + (shared.eventsSub === "threads" ? (0, shared.threadsHTML)(r.threads || [], r.counts || {}, lark, links) : (0, shared.inboxHTML)(r.triggers || []));
      applyAfter();
      if (focusedSub) {
        body.querySelector(`[data-events-sub="${CSS.escape(focusedSub)}"]`)?.focus({ preventScroll: true });
      } else if (thread) {
        const row = body.querySelector(`[data-thread-row="${CSS.escape(thread)}"]`);
        const selector = focusedLink ? `a[href="${CSS.escape(focusedLink)}"]` : focusedButton;
        row?.querySelector(selector)?.focus({ preventScroll: true });
      }
    } else if (tab === "inbox") {
      if ((0, shared.workbenchInbox)()) {
        const shown = shared.inboxList.present(r);
        shared.wbInboxFilter = shared.wbMessages.filterFor(shown, shared.wbInboxFilter, shared.wbInboxChannel);
        (0, shared.updateWorkbenchInboxHeader)(shown);
        shared.workbench.refreshInboxCount();
        (0, shared.selectWorkbenchInboxFirst)(shown);
      }
      const channel = (0, shared.selectedInboxChannel)(), sub = (0, shared.selectedInboxFilter)(channel);
      if ((0, shared.showGitHubInbox)() && r?.channels?.github) {
        if (fromPoll && shared.mobileSendTapActive?.() && shared.mobileSendTapActive((0, shared.$)("#inbox-detail"))) return;
        body._sig = body._dsig = "";
        window.duomuInboxDocs?.release(body.querySelector(".doc-card"));
        const channels = duomuExt.githubChannels(r, shared.inboxHelpOpen, (0, shared.workbenchInbox)());
        if (shared.githubInbox.draw(r.channels.github, channels, fromPoll)) revealInboxChannel(body);
        shared.inboxFilters.mount();
        (0, shared.syncInboxChrome)();
        if (typeof shared.syncPromptButtons === "function") shared.syncPromptButtons();
        return;
      }
      r = shared.inboxList.present(r);
      (0, shared.syncInboxChrome)();
      // Do not clobber active typing in the search bar or bottom composer on background poll.
      const active = document.activeElement;
      const typingSearch = active?.matches?.("[data-inbox-search]");
      const typingDock = fromPoll && active?.matches?.("[data-conv-input], [data-conv-draft-text], [data-doc-input]");
      const interactingCard = !!(active?.closest?.(".im-card") || shared.pickOpen?.closest?.(".im-card"));
      const attachInInbox = !!(shared.attachOpen && (0, shared.$)("#inbox-detail")?.contains(shared.attachOpen.btn));
      const uploadingInbox = !!(shared.inboxCur && (0, shared.selectInboxFiles)().files.some((f) => !f.path && !f.err));
      const lockDock = typingDock || interactingCard || attachInInbox || uploadingInbox || shared.inboxLark.interacting()
        || !!(shared.mobileSendTapActive?.() && shared.mobileSendTapActive((0, shared.$)("#inbox-detail")));
      const dOpts = (0, shared.inboxDetailOpts)();
      if (lockDock && keepInboxAnchor && body._conv === shared.inboxCur && !dOpts.older?.loading) {
        // Finish the loading indicator while leaving the focused card or composer mounted.
        const busy = body.querySelector(".conv-msgs [data-inbox-older][aria-busy=true]");
        if (busy) {
          const topicFeed = busy.closest(".lark-topic-feed");
          busy.parentElement.outerHTML = duomuExt.inboxHistoryHTML(dOpts.older, topicFeed);
        }
      }
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const sig = JSON.stringify([lang, shared.narrow?.(), new Date().toDateString(), duomuExt.learned?.(), channel, sub, shared.inboxQuery, shared.inboxHelpOpen]) + inboxText(r);
      const dsig = JSON.stringify([lang, shared.inboxCur, shared.inboxDetail, r?.trigger, dOpts]);
      if (typingSearch && sig !== (body._inboxSearchSig ?? body._sig) && !shared.inboxList.tracking()) {
        (0, shared.drawInboxSearchRows)(r, true);
        body._inboxSearchSig = sig;
      }
      const redrawList = !inboxDetailOnly && (sig !== body._sig || body._inboxSearchSig != null) && !typingSearch && !lockDock && !shared.inboxList.tracking() && !shared.inboxFilters.dragging();
      const detailToRedraw = dsig !== body._dsig && !lockDock && (0, shared.$)("#inbox-detail");
      const noteShown = () => { if (body._dsig === dsig) (0, shared.noteInboxShown)(shared.inboxDetail); };
      if (!redrawList && !detailToRedraw) { noteShown(); if (restore) (0, shared.restoreSimpleScroll)(body, restore); return; }
      // On one column the conversation covers the list: reading the list then would lay it out only to hide it.
      if (!(shared.inboxCur && shared.inboxCur !== body._conv && (0, shared.inboxOneColumn)())) keepTop = bodyTop();
      const msgs = shared.inboxCur === body._conv ? body.querySelector(".conv-msgs") : null;
      const previousScroll = {
        atBottom: msgs && !keepInboxAnchor && (0, shared.inboxBottomDistance)(msgs) <= 48,
        position: (0, shared.captureInboxMessagePosition)(msgs),
        keepAnchor: keepInboxAnchor,
      };
      if (redrawList) {
        // The list keeps its place while it shows the same channel, filter and query.
        const place = JSON.stringify([channel, sub, shared.inboxQuery]);
        const keepPosition = body._place === place;
        const focusedRow = active?.closest(".inbox-row");
        const focusedAction = active?.dataset.inboxRowAct;
        const focusedChannel = active?.dataset?.inboxChannel;
        const focusedHelp = active?.hasAttribute?.("data-inbox-help");
        const neighbor = focusedRow?.parentElement.nextElementSibling || focusedRow?.parentElement.previousElementSibling;
        body._sig = sig; body._inboxSearchSig = null; body._place = place;
        const listHTML = duomuExt.inboxHTML(r, shared.inboxCur, shared.inboxDetail, channel, sub, {
          query: shared.inboxQuery, matches: shared.inboxSearchMatches, helpOpen: shared.inboxHelpOpen, detailOpts: dOpts, workbench: (0, shared.workbenchInbox)(),
          part: shared.inboxWindow?.draw(r, channel, sub),
        });
        const filterPosition = shared.inboxFilters.capture();
        if (!duomuInboxHistory.patchList(body, listHTML, keepPosition)) body._dsig = dsig;
        shared.inboxWindow?.mounted();
        shared.inboxFilters.mount(filterPosition);
        const list = body.querySelector(".inbox-list");
        if (focusedRow && document.activeElement !== active) {
          const findRow = (id) => list?.querySelector(`[data-conv="${CSS.escape(id)}"]`);
          const row = findRow(focusedRow.dataset.conv);
          const next = neighbor?.querySelector(".inbox-row");
          const target = row?.querySelector(`[data-inbox-row-act="${focusedAction}"]`) || row?.querySelector(".inbox-open")
            || (next && findRow(next.dataset.conv)?.querySelector(".inbox-open")) || body.querySelector(".inbox-chip.on, .inbox-ch.on");
          target?.focus({ preventScroll: true });
        } else if (focusedChannel && document.activeElement !== active) {
          body.querySelector(`[data-inbox-channel="${CSS.escape(focusedChannel)}"]`)?.focus({ preventScroll: true });
        } else if (focusedHelp && document.activeElement !== active) {
          body.querySelector("[data-inbox-help]")?.focus({ preventScroll: true });
        }
        if (!keepPosition) revealInboxChannel(body);
      } else {
        // Selecting a row only changes the selection and detail. Keep the list
        // nodes so opening a conversation does not reparse every other row.
        body.querySelector(".inbox-split")?.classList.toggle("has-cur", !!shared.inboxCur);
        const selected = body.querySelector(".inbox-row.sel");
        if (selected?.dataset.conv !== shared.inboxCur) {
          selected?.classList.remove("sel");
          body.querySelector(`#inbox-rows [data-conv="${CSS.escape(shared.inboxCur)}"]`)?.classList.add("sel");
        }
      }
      if (detailToRedraw?.isConnected) {
        duomuInboxHistory.patchDetail(detailToRedraw, duomuExt.detailHTML(shared.inboxCur, shared.inboxDetail, r?.trigger, dOpts), body._conv === shared.inboxCur);
        body._dsig = dsig;
      }
      body._conv = shared.inboxCur;
      const m2 = body.querySelector(".conv-msgs");
      if (m2) {
        (0, shared.placeInboxMessages)(m2, dOpts, previousScroll);
        (0, shared.restoreInboxTopicFocus)(m2);
        (0, shared.bindConvMsgs)();
        if (msgs === m2 && active?.hasAttribute("data-conv-jump-bottom") && !active.isConnected) {
          (0, shared.syncConvJumps)();
          m2.parentElement.querySelector("[data-conv-jump-bottom]:not([hidden])")?.focus({ preventScroll: true });
        }
      }
      if (typeof shared.updateMobileBadges === "function") shared.updateMobileBadges();
      if (drawingParked) return;
      if (typeof shared.syncToastPos === "function") shared.syncToastPos();
      noteShown();
      (0, shared.bindInboxComposer)();
      (0, shared.scheduleInboxReads)();
      shared.inboxPreload.look();
      (0, shared.syncInboxDraftProgress)();
      if (typeof shared.syncPromptButtons === "function") shared.syncPromptButtons();
      applyAfter();
    } else if (tab === "hooks") {
      (0, shared.drawAutoHooks)(body, r, restore);
    } else if (tab === "memory") {
      if (shared.memEditing) return;
      // A focused search box may be mid IME composition: a poll-driven full
      // redraw would destroy the input node. Search results are driven by
      // their own fetch, so leave the body alone until focus leaves.
      if (fromPoll && shared.memSearchInputFocused?.()) return;
      const sig = (0, shared.memSig)(r);
      if (sig !== body._memSig) {
        const open = new Set([...body.querySelectorAll("details[open]")].map((d) => d.dataset.path || d.querySelector("summary")?.textContent));
        const first = !body._memSig;
        // Re-arm the completed-task latch on the real poll entry before render
        // so a changed done signature drops the stale full=1 snapshot.
        (0, shared.rearmDoneGroup)?.(r);
        body._memSig = sig; body.innerHTML = (0, shared.memHTML)(r, sig);
        if (!first) body.querySelectorAll("details").forEach((d) => d.open = open.has(d.dataset.path || d.querySelector("summary")?.textContent));
        applyAfter();
        // An expanded done group whose latch was re-armed reloads via single-flight.
        void (0, shared.reloadOpenDoneGroup)?.(r);
      } else if (restore) {
        (0, shared.restoreSimpleScroll)(body, restore);
      }
      (0, shared.revealMem)(fromPoll);
    } else {
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const sig = JSON.stringify([lang, r]);
      if (sig === body._sig) { if (restore) (0, shared.restoreSimpleScroll)(body, restore); return; }
      body._sig = sig;
      const ts = r.timers || [];
      if (fromPoll && body.querySelector("#timer-form") && body.querySelector("#tm-list-region") && shared.patchTimersList?.(ts)) {
        applyAfter();
        return;
      }
      const endedOpen = !!body.querySelector("details[data-ended-timers][open]");
      body.innerHTML = (0, shared.timersHTML)(ts);
      if (endedOpen) { const d = body.querySelector("details[data-ended-timers]"); if (d) d.open = true; }
      applyAfter();
    }
  }

});
