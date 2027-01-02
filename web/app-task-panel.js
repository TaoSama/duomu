duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get taskAuthenticated() { return taskAuthenticated; }, set taskAuthenticated(value) { taskAuthenticated = value; },
    get taskCompletions() { return taskCompletions; },
    get taskPanel() { return taskPanel; },
    get taskDelivery() { return taskDelivery; },
    get memReveal() { return memReveal; }, set memReveal(value) { memReveal = value; },
    get openTaskFile() { return openTaskFile; },
    get revealMem() { return revealMem; },
    get renderTaskPanel() { return renderTaskPanel; },
    get prefetchTasks() { return prefetchTasks; },
    get findDeliveryTitle() { return findDeliveryTitle; },
    get taskMemoryChanged() { return taskMemoryChanged; },
    get tasksVersionChanged() { return tasksVersionChanged; },
    get resetTaskPanel() { return resetTaskPanel; },
    get toggleTaskPanel() { return toggleTaskPanel; },
    get syncTaskPopover() { return syncTaskPopover; },
    get activeTaskRows() { return activeTaskRows; },
    get taskStateLabel() { return taskStateLabel; },
    get loadTasks() { return loadTasks; },
    get taskErr() { return taskErr; },
    get captureTaskView() { return captureTaskView; },
    get restoreTaskView() { return restoreTaskView; },
    get syncTaskPanel() { return syncTaskPanel; },
    get taskPanelLayer() { return taskPanelLayer; },
    get openTaskLeader() { return openTaskLeader; },
    get openLeaderChat() { return openLeaderChat; },
    get dismissTaskPanel() { return dismissTaskPanel; },
    get selectTaskTab() { return selectTaskTab; },
    get tasksPage() { return tasksPage; },
  };

  // ───────────────────────────── task view: Duomu's open tasks, one per
  // memory/tasks/*.md, with the workers on each, floating beside the chat.
  // TASK_REFRESH_MS: how stale the task files may get while the panel is open.
  const TASK_REFRESH_MS = 10e3;
  let taskFiles = null, taskAt = 0, taskFreshness = 0, taskErr = "", taskLoad = null, taskAuthenticated = false;
  let taskFollowup = {}, taskFollowupDeliveries = {}, taskTimezone = "", taskReminderEdit = null;
  let taskTab = "topics", taskScrollRestore = 0, taskPanelLayer = 0;
  const foldedTaskGroups = new Set();
  const taskParseCache = window.duomuTasks.parseCache();
  function workbenchCompletionsVisible() {
    if (shared.view !== "wb" || shared.sup?.workbench !== true) return false;
    const completedPage = window.duomuWorkbenchShell?.completedTasksPage || "_/completed/all";
    const cur = typeof shared.workbench?.current === "function" ? shared.workbench.current() : shared.current;
    return cur === completedPage;
  }
  const taskCompletions = window.duomuTasks.completionSource(shared.api, TASK_REFRESH_MS, () => {
    renderTaskPanel();
    if (shared.view === "wb" && shared.sup.workbench === true) shared.workbench.refreshAgenda();
  }, () => taskAuthenticated && (
    (!taskPanel.hidden && !shared.taskDock?.collapsed && !taskPanel.hasAttribute?.("data-collapsed")) ||
    (typeof document !== "undefined" && !!document.getElementById?.("quickview-dialog")?.open) ||
    workbenchCompletionsVisible()
  ));
  const taskBtn = (0, shared.$)("#task-btn"), taskPanel = (0, shared.$)("#task-panel"), taskReminder = (0, shared.$)("#task-reminder");
  const taskDelivery = duomuTaskDelivery.create(taskPanel, { api:shared.api, busy:shared.busy, esc:shared.esc, openPR: (path, pr) => (0, shared.openDeliveryPR)(path, pr),
    openDiff: (path, change) => (0, shared.openDeliveryDiff)(path, change),
    openArtifact: (path, machine) => (0, shared.openFile)(path, false, { machine, inPane: true }),
    fileHref: (path, machine) => (0, shared.wideFileHash)(path, machine, null, true), reopenPanel: (snapshot = {}) => syncTaskPanel(snapshot),
    async draftGap(text, { closeForDraft } = {}) {
      const auth = shared.signOutVersion;
      const t = (key, zh) => globalThis.DuomuI18n?.t(key, undefined, zh) ?? zh;
      try {
        await shared.loadTargetDefault?.();
        if (auth !== shared.signOutVersion) return;
        const target = shared.mainChatTarget?.();
        if (!target?.form?._appendShare) {
          shared.toast?.(t("deliv.draftUnavailable", "主会话还没准备好，请稍后再试"), "attn");
          return;
        }
        const existingDraft = target.form._optDraft?.() || target.form._draftFor?.(target.scope, target.node);
        const hadDraft = Boolean(existingDraft?.text?.length);
        const popsTaskPanel = Boolean(history.state?.delivery?.start === shared.navCur && !history.state?.leaderChat && !shared.taskDock.pinned);
        if (closeForDraft?.() === false) return;
        if (!shared.taskDock.pinned && !taskPanel.hidden && !popsTaskPanel) dismissTaskPanel();
        if (shared.view !== "collie") {
          shared.replaceHash?.(duomuMainRoute.home);
          shared.route?.();
        }
        const inChat = () => auth === shared.signOutVersion && shared.view === "collie";
        if (!inChat()) return;
        const { saved, undo } = await target.form._appendShare(text, [], target.node, inChat);
        await saved;
        if (!inChat()) return;
        if (!shared.narrow()) shared.$("#super-input")?.focus({ preventScroll: true });
        const msg = hadDraft ? t("deliv.draftAppended", "已追加到现有草稿末尾，尚未发送")
          : t("deliv.draftInserted", "已放入主会话草稿，尚未发送");
        shared.toast?.(msg, "", { action: {
          label: t("deliv.draftUndo", "撤销"),
          onClick: async () => {
            if (auth !== shared.signOutVersion) return;
            const undone = await undo();
            if (auth === shared.signOutVersion) {
              shared.toast?.(undone ? t("share.undone", "已撤销") : t("deliv.draftUndoEdited", "草稿已变化，未撤销"));
            }
          },
        } });
      } catch (err) {
        if (auth === shared.signOutVersion) shared.toast?.(err?.message || t("deliv.draftUnavailable", "主会话还没准备好，请稍后再试"), "attn");
      }
    },
  });
  // Use live decisions and workers before the file's newest entry.
  const TASK_STATE = {
    wait: ["task.st.wait", "等你", "blocked"],
    work: ["task.st.work", "在做", "working"],
    ship: ["task.st.ship", "待上线", "online"],
    idle: ["task.st.idle", "空闲", "idle"],
    done: ["task.st.done", "已完成", "done"],
  };
  const taskStateLabel = (k) => {
    const s = TASK_STATE[k];
    return s ? (globalThis.DuomuI18n?.t(s[0]) ?? s[1]) : "";
  };
  const TASK_ORDER = ["wait", "work", "ship", "idle", ""];
  function activeTaskRows() {
    const pendingList = (0, shared.activePending)();
    const pendingIds = new Set(pendingList.map((p) => p.id));
    const pend = new Set(pendingList.map((p) => p.task));
    const pendingById = new Map(pendingList.filter((p) => p?.id).map((p) => [p.id, p]));
    const pendingByTask = new Map();
    for (const p of pendingList) {
      if (!p?.task || !p.at) continue;
      const cur = pendingByTask.get(p.task);
      if (!cur || (window.duomuTime ? window.duomuTime.compareExact(p.at, cur) < 0 : p.at < cur)) pendingByTask.set(p.task, p.at);
    }
    const tasksFresh = typeof taskFreshness === "number" ? taskFreshness : 0;
    const supFresh = typeof shared.supFreshness === "number" ? shared.supFreshness : 0;
    const pendingAuthoritative = supFresh > 0 && (!tasksFresh || supFresh >= tasksFresh);
    const allWorkers = typeof shared.sup !== "undefined" ? shared.sup?.workers : null;
    const workerIndex = Array.isArray(allWorkers) && window.duomuTasks.indexWorkers
      ? window.duomuTasks.indexWorkers(allWorkers) : null;
    return (taskFiles || []).filter(shared.isOpenTask).map((f) => {
      const t = taskParseCache.get(f.name, f.text);
      const followup = taskFollowup[f.name];
      const textWorkers = followup?.worker ? null : (0, shared.taskWorkers)(f.text, workerIndex);
      const rawDecision = followup?.decision || "";
      const activeDecision = window.duomuTasks.activeTaskDecision(followup, pendingIds, pendingAuthoritative);
      const hasSettledDecision = Boolean((followup?.waiting && followup.last_decision) || (rawDecision && !activeDecision));
      const ws = window.duomuTasks.boundTaskWorkers(followup, allWorkers ?? textWorkers, textWorkers, workerIndex);
      // Ended workers remain visible as session links, but never make the
      // task look active.
      const liveWs = ws.filter((w) => !w.ended);
      const needsHuman = Boolean(activeDecision || liveWs.some((w) => (0, shared.workerStatus)(w) === "blocked"));
      const state = needsHuman || liveWs.some((w) => (0, shared.workerStatus)(w) === "blocked" || pend.has(w.name)) ? "wait" : liveWs.some(shared.workerBusy) ? "work"
        : t.phase === "ask" && !hasSettledDecision ? "wait" : t.phase === "ship" ? "ship" : liveWs.length ? "idle" : "";
      const busyInfo = window.duomuTime?.earliestBusyInfo?.(liveWs, shared.workerStatus) || { since: "", fallback: false };
      const hasBusyWorker = Boolean(window.duomuTime?.hasActiveBusyWorker?.(liveWs, shared.workerStatus));
      let pendingAt = activeDecision ? (pendingById.get(activeDecision)?.at || "") : "";
      if (!pendingAt) {
        for (const w of liveWs) {
          const at = pendingByTask.get(w.name) || "";
          if (at && (!pendingAt || (window.duomuTime ? window.duomuTime.compareExact(at, pendingAt) < 0 : at < pendingAt))) pendingAt = at;
        }
      }
      return { f, t, ws, state, needsHuman, activeDecision, busySince: busyInfo.since, busyFallback: busyInfo.fallback, hasBusyWorker, pendingAt, followup, projects: f.projects };
    }).sort(window.duomuTasks.compareActiveTasks);
  }
  function buildTaskPanel() {
    const { controlsHTML, pinHTML, pinHintHTML } = shared.taskDock;
    const detail = shared.leaderDetailHTML(controlsHTML(true), pinHintHTML);
    if (detail) return { html: detail, headerInnerHTML: "", contentHTML: "", list: null, tab: taskTab, isLeaderDetail: true, bookmarkParts: null };
    const tasks = activeTaskRows();
    const activeLeaders = typeof shared.leaderTaskItems === "function" ? shared.leaderTaskItems("active") : [];
    const doneLeaders = typeof shared.leaderTaskItems === "function" ? shared.leaderTaskItems("done") : [];
    const row = ({ f, t, ws, state, activeDecision, busySince, busyFallback, hasBusyWorker, pendingAt, followup }, projectNames) => {
      const st = TASK_STATE[state];
      const pill = st ? `<span class="tp-st ${state}"><span class="dot ${st[2]}"></span>${(0, shared.esc)(taskStateLabel(state))}</span>` : "";
      const statusHTML = !pill || !window.duomuTime?.timerGroupHTML ? pill
        : state === "work" && busySince ? window.duomuTime.timerGroupHTML(pill, { kind: "stopwatch", since: busySince, fallback: busyFallback, esc: shared.esc })
        : state === "wait" && !hasBusyWorker && pendingAt ? window.duomuTime.timerGroupHTML(pill, { kind: "wait", since: pendingAt, esc: shared.esc })
        : pill;
      const sum = t.next ? [globalThis.DuomuI18n?.t("task.next") ?? "下一步", t.next] : t.goal ? [globalThis.DuomuI18n?.t("task.goal") ?? "目标", t.goal] : null;
      const meta = t.title !== t.slug ? `<span class="tp-slug mono">${(0, shared.esc)(t.slug)}</span>` : "";
      return `<div class="tp-item" data-task="${(0, shared.esc)(f.name)}">
        <div class="tp-overview"><div class="tp-top"><div class="tp-name">${(0, shared.esc)(t.title)}</div>${statusHTML}</div>
        ${projectNames.length ? `<div class="tp-project-name">${projectNames.map(shared.esc).join(" / ")}</div>` : ""}
        ${sum ? `<div class="tp-sum"><span class="tp-k">${(0, shared.esc)(sum[0])}</span>${(0, shared.esc)(sum[1])}</div>` : ""}
        ${meta || ws.length ? `<div class="tp-foot">${meta}${ws.map(taskChipHTML).join("")}</div>` : ""}</div>
        <div class="tp-follow">${taskFollowupHTML(followup, f.name, activeDecision)}</div></div>`;
    };
    const done = taskCompletions.snapshot();
    const doneCount = (done?.tasks?.length ?? 0) + doneLeaders.length;
    const leaderTallyState = (run) => ["uncertain", "waiting_human"].includes(run.state) ? "wait" : "work";
    const tally = TASK_ORDER.filter((k) => TASK_STATE[k] && k !== "idle")
      .map((k) => [k, tasks.filter((x) => x.state === k).length + activeLeaders.filter((run) => leaderTallyState(run) === k).length])
      .filter(([, n]) => n);
    if (doneCount) tally.push(["done", doneCount]);
    const topicsEnabled = typeof shared.sup === "undefined" || shared.sup?.topics_goals !== false;
    const topics = topicsEnabled && typeof shared.taskTopics === "function"
      ? (0, shared.taskTopics)({ countOnly: taskTab !== "topics" }) : null;
    const hasTopics = topics !== null && topics !== false;
    const bookmarks = typeof shared.taskBookmarks === "function"
      ? (0, shared.taskBookmarks)({ countOnly: taskTab !== "bookmarks" }) : null;
    const hasBookmarks = bookmarks !== null && bookmarks !== false;
    if (taskTab === "topics" && !hasTopics) taskTab = "active";
    if (taskTab === "bookmarks" && !hasBookmarks) taskTab = "active";
    const goals = (0, shared.taskGoals)({ countOnly: taskTab !== "goals" });
    const isDone = taskTab === "done";
    const activeTabCount = taskFiles ? tasks.length + activeLeaders.length : null;
    const doneTabCount = done?.tasks ? done.tasks.length + doneLeaders.length : null;
    const headerInnerHTML = `<div class="tp-h"><span class="tp-title">${(0, shared.esc)(globalThis.DuomuI18n?.t("collie.tasksLabel") ?? "任务")}</span>${pinHTML}${tally.length ? `<span class="tp-tally">${tally.map(([k, n]) => `<span class="${k}">${n} ${(0, shared.esc)(taskStateLabel(k))}</span>`).join("")}</span>` : ""}${controlsHTML()}</div>
      ${pinHintHTML}
      ${window.duomuTasks.tabsHTML(taskTab, activeTabCount, doneTabCount, goals, topics, bookmarks)}
      ${taskTab === "active" ? `<div class="tp-columns"><span>${(0, shared.esc)(globalThis.DuomuI18n?.t("task.colProgress") ?? "任务与进度")}</span><span>${(0, shared.esc)(globalThis.DuomuI18n?.t("task.colFollow") ?? "跟进与交付")}</span></div>` : ""}`;
    const header = `<div class="tp-header">
      ${headerInnerHTML}
    </div>`;
    // { before, groups, after }, see duomuTasks.patchList.
    const activeList = () => {
      const before = shared.leaderListHTML(false, activeLeaders);
      if (!taskFiles) return { before, groups: [], after: `<div class="tp-empty" role="status">${taskErr ? (0, shared.esc)(globalThis.DuomuI18n?.t("task.readErr", { err: taskErr }) ?? ("读取失败：" + taskErr)) : (0, shared.esc)(globalThis.DuomuI18n?.t("common.loading") ?? "加载中…")}</div>` };
      const groups = window.duomuTasks.groupParts(tasks, taskTab, foldedTaskGroups, row, shared.esc, { lazyFold: true });
      return { before, groups, after: (groups.length || activeLeaders.length ? "" : `<div class="tp-empty">${(0, shared.esc)(globalThis.DuomuI18n?.t("task.empty") ?? "没有进行中的任务")}<span>${(0, shared.esc)(globalThis.DuomuI18n?.t("task.emptySub") ?? "Duomu 接下的活会列在这里，一件事一条。")}</span></div>`) +
        `<button type="button" class="tp-more" data-task-memory="">${(0, shared.esc)(globalThis.DuomuI18n?.t("task.viewAllMem") ?? "在「记忆」里查看全部，包括已完成的")}</button>` };
    };
    const doneList = () => {
      const link = shared.sup.workbench === true ? `<a class="tp-workbench" href="${window.duomuWorkbenchShell.completedTasksPath}">${(0, shared.esc)(globalThis.DuomuI18n?.t("task.viewWorkbench") ?? "在工作台「今天」查看")}${(0, shared.ico)("arrow-up-right")}</a>` : "";
      const delivery = duomuTaskDelivery.action();
      const doneTasks = [...(done?.tasks || [])].sort(window.duomuTasks.compareCompletedTasks);
      const groups = window.duomuTasks.groupParts(doneTasks, taskTab, foldedTaskGroups,
        (item, projects) => window.duomuTasks.doneRow(item, projects, shared.esc, delivery), shared.esc, { lazyFold: true });
      const notice = done?.error ? (0, shared.esc)(globalThis.DuomuI18n?.t("task.readErr", { err: done.error }) ?? ("读取失败：" + done.error)) : done ? (0, shared.esc)(globalThis.DuomuI18n?.t("task.doneEmpty") ?? "今天还没有完成的任务") : (0, shared.esc)(globalThis.DuomuI18n?.t("common.loading") ?? "加载中…");
      return { before: shared.leaderListHTML(true, doneLeaders) + link, groups, after: groups.length || (done && !done.error && doneLeaders.length) ? "" : `<div class="tp-empty" role="status">${notice}</div>` };
    };
    const plain = taskTab === "goals" ? goals.html : taskTab === "topics" && hasTopics ? topics.html : taskTab === "bookmarks" && hasBookmarks ? bookmarks.html : null;
    const list = plain === null ? { tab: taskTab, ...(isDone ? doneList() : activeList()) } : null;
    const tab = taskTab;
    const contentHTML = (limit) => list ? window.duomuTasks.listHTML(list, limit) : plain;
    const pageHTML = (limit) => header + `<div id="tp-content" role="tabpanel" aria-labelledby="tp-tab-${tab}">${contentHTML(limit)}</div>`;
    return { get html() { return pageHTML(); }, pageHTML, headerInnerHTML, get contentHTML() { return contentHTML(); }, contentAt: contentHTML, list, tab, isLeaderDetail: false, bookmarkParts: taskTab === "bookmarks" && hasBookmarks ? (bookmarks.parts || null) : null };
  }
  function taskPanelHTML(opts) {
    const built = buildTaskPanel();
    taskPanelHTML._last = built;
    // A grouped list is compared row by row, without joining it first.
    return opts?.lazy && built.list ? null : built.html;
  }
  function taskFollowupHTML(f, path, activeDecision) {
    const delivery = duomuTaskDelivery.action();
    const memory = window.duomuTasks.memoryAction(path, shared.esc,
      globalThis.DuomuI18n?.t("task.openInMem", { name: path }) ?? `在记忆里打开 ${path}`);
    if (!f) return `<div class="tp-followup">${(0, shared.esc)(globalThis.DuomuI18n?.t("task.followupNone") ?? "待补跟进")}</div><div class="tp-actions">${delivery}${memory}</div>`;
    const ownerRaw = String(f.owner || "").trim();
    const owner = globalThis.duomuActor ? globalThis.duomuActor.display(ownerRaw, "Duomu") : (!ownerRaw || /^(?:collie|router|duomu)$/i.test(ownerRaw) ? "Duomu" : ownerRaw);
    const decision = activeDecision === undefined ? (f.decision || "") : activeDecision;
    const state = {
      review: globalThis.DuomuI18n?.t("task.followupReview", { owner }) ?? `${owner} 核查中`,
      stalled: globalThis.DuomuI18n?.t("task.followupStalled", { owner }) ?? `${owner} 核查中 · 疑似卡住`,
      offline: globalThis.DuomuI18n?.t("task.followupOffline", { owner }) ?? `${owner} 跟进 · 离线待核`,
      waiting: decision ? (globalThis.DuomuI18n?.t("task.followupWait") ?? "等你处理") : (globalThis.DuomuI18n?.t("task.followupOwner", { owner }) ?? `${owner} 跟进`),
    };
    const question = decision || (f.waiting && f.last_decision) || f.decision;
    // The server encodes the time with the Hub's offset. Keep its wall time.
    const when = f.next_at?.slice(0, 16).replace("T", " ");
    const whenText = when ? (f.status === "waiting" && decision
      ? (globalThis.DuomuI18n?.t("task.remindAgain", { when }) ?? `${when} 再提醒`)
      : (globalThis.DuomuI18n?.t("task.checkAgain", { when }) ?? `${when} 再查`)) : "";
    const line = [state[f.status] || (globalThis.DuomuI18n?.t("task.followupOwner", { owner }) ?? `${owner} 跟进`), whenText, f.detail].filter(Boolean);
    return `<div class="tp-followup">${(0, shared.esc)(line.join(" · "))}</div>
      ${taskFollowupDeliveriesHTML(path)}
      <div class="tp-actions">
        ${question ? `<button type="button" class="chip tp-chip" data-task-decision="${(0, shared.esc)(question)}">${(0, shared.esc)(decision ? (globalThis.DuomuI18n?.t("task.openQuestion") ?? "打开原问题") : (globalThis.DuomuI18n?.t("task.viewQuestion") ?? "查看原问题"))}</button>` : ""}
        <button type="button" class="chip tp-chip" data-task-remind>${(0, shared.esc)(globalThis.DuomuI18n?.t("task.changeRemind") ?? "改提醒时间")}</button>${delivery}${memory}
      </div>`;
  }
  // Delivery state projected onto this task: the scheduled review handed to
  // Duomu, and nudges sent to workers (duomu send --task). Reuses the chat
  // receipt visual language; the rows have no actions because some have no
  // chat entry of their own.
  function taskFollowupDeliveriesHTML(path) {
    const rows = taskFollowupDeliveries[path];
    if (!Array.isArray(rows) || !rows.length || !window.duomuDeliveryReceipts) return "";
    const kindLabel = (kind) => kind === "review"
      ? (globalThis.DuomuI18n?.t("task.reviewNudge") ?? "核查")
      : (globalThis.DuomuI18n?.t("task.nudge") ?? "催办");
    // The timestamp follows the latest delivery milestone, not queue time.
    // A late confirmation after an unknown receipt can land after finished,
    // so the two settle timestamps compete on actual time before falling back.
    const later = (a, b) => (!a || !b ? (a || b || "") : (Date.parse(a) > Date.parse(b) ? a : b));
    const stateAt = (r) => later(r.finished, r.confirmed) || r.started || r.received || "";
    const items = rows.map((d) => {
      const r = d.receipt;
      if (!r?.state) return "";
      const at = stateAt(r) ? `<time class="tp-delivery-time">${(0, shared.esc)(shared.hhmm(stateAt(r)))}</time>` : "";
      const targetRaw = String(d.target || "").trim();
      const targetShown = globalThis.duomuActor ? globalThis.duomuActor.display(targetRaw, "Duomu") : (!targetRaw || /^(?:collie|router|duomu)$/i.test(targetRaw) ? "Duomu" : targetRaw);
      return `<div class="tp-delivery" data-delivery-trigger="${(0, shared.esc)(d.trigger_id || "")}"><span class="tp-delivery-where">${(0, shared.esc)(kindLabel(d.kind))} · ${(0, shared.esc)(targetShown)}</span>${window.duomuDeliveryReceipts.status(r.state, at)}</div>`;
    }).join("");
    return items ? `<div class="tp-deliveries">${items}</div>` : "";
  }
  function taskWorkerCIHTML(ci) {
    if (!ci) return "";
    const esc = shared.esc;
    if (ci.stale) return `<span class="tp-ci unknown"><span>${esc(ci.label)}</span></span>`;
    if (ci.state === "ok") return `<span class="tp-ci ok">${(0, shared.ico)("circle-check")}<span>${esc(ci.label)}</span></span>`;
    if (ci.state === "running") return `<span class="tp-ci running"><span class="ci-pulse" aria-hidden="true"></span><span>${esc(ci.label)}</span></span>`;
    if (ci.state === "fail") return `<span class="tp-ci fail">${(0, shared.ico)("circle-x")}<span>${esc(ci.label)}</span></span>`;
    return `<span class="tp-ci unknown"><span>${esc(ci.label)}</span></span>`;
  }
  // A worker on a task by the name the file uses, with read-only machine/PR/CI/diff metadata.
  function taskChipHTML(w) {
    const label = (0, shared.workerLabel)(w);
    const eng = shared.workerEngMeta?.(w);
    if (!eng) {
      return (0, shared.workerLinkHTML)(w, { cls: "chip tp-chip", name: w.name, more: label !== w.name ? label : "" });
    }
    const esc = shared.esc;
    const chip = (0, shared.workerLinkHTML)(w, { cls: "chip tp-chip", name: w.name, more: "" });
    const parts = [];
    if (eng.machine) {
      parts.push(`<span class="tp-wmach">${(0, shared.ico)(eng.machIcon || "server")}<span>${esc(eng.machine)}</span></span>`);
    }
    if (eng.pr) {
      const draftTag = eng.pr.state === "draft" ? " " + (globalThis.DuomuI18n?.t("pr.draft") ?? "草稿") : "";
      const tip = [eng.pr.title, eng.ci?.label, eng.hasDiff ? `+${eng.add} -${eng.del}` : ""].filter(Boolean).join(" · ");
      parts.push(`<a class="tp-pr-link git-pr-${esc(eng.pr.state)}" href="${esc(eng.pr.url)}" target="_blank" rel="noopener" title="${esc(tip || `#${eng.pr.number}`)}">${(0, shared.ico)(eng.pr.icon)}#${esc(eng.pr.number)}${esc(draftTag)}</a>`);
    }
    if (eng.ci) parts.push(taskWorkerCIHTML(eng.ci));
    if (eng.hasDiff) parts.push(`<span class="tp-diff"><span class="add">+${eng.add}</span><span class="del">-${eng.del}</span></span>`);
    return `<div class="tp-worker-row">${chip}<span class="tp-wmeta">${parts.join('<span class="tp-wmeta-sep" aria-hidden="true">·</span>')}</span></div>`;
  }
  // 自动化 › 记忆, scrolled to a task file and unfolded (or at the top).
  let memReveal = "";
  function taskPanelSnapshot() {
    return { tab: taskTab, folded: [...foldedTaskGroups], scrollTop: taskPanel.scrollTop, layer: taskPanelLayer };
  }
  function captureTaskView() {
    return taskPanel.hidden ? null : { tab: taskTab, folded: [...foldedTaskGroups], scrollTop: taskPanel.scrollTop };
  }
  function restoreTaskView(snapshot) {
    if (!snapshot) return;
    if (taskPanel.hidden) toggleTaskPanel(true);
    taskTab = ["topics", "active", "done", "goals", "bookmarks"].includes(snapshot.tab) ? snapshot.tab : "active";
    foldedTaskGroups.clear();
    for (const key of snapshot.folded || []) foldedTaskGroups.add(key);
    taskScrollRestore = snapshot.scrollTop || 0;
    renderTaskPanel();
  }
  function openTaskFile(path, fromPanel = false) {
    const panelState = fromPanel ? taskPanelSnapshot() : null;
    toggleTaskPanel(false);
    shared.scrollByRoute.delete("auto:memory");
    if (panelState) {
      // Attach the panel to the chat entry that Back will return to.
      history.replaceState({ ...history.state, taskPanel: panelState }, "");
      location.hash = (0, shared.memoryHash)(path);
      return;
    }
    memReveal = path;
    shared.autoTab = "memory"; shared.store.set("autoTab", shared.autoTab);
    if (location.hash !== "#/auto") location.hash = "#/auto";
    else { (0, shared.markProgrammaticScroll)(); (0, shared.$)("#auto-body").scrollTop = 0; (0, shared.openAuto)(); }
  }
  // The archive may have appeared after the cached memory snapshot.
  function revealMem(fresh = false) {
    const path = memReveal;
    // Keep d an element or null: an empty path must not collapse to "", which
    // has no dataset and would throw before the early return.
    const d = path ? (0, shared.$)("#auto-body").querySelector(`details[data-path="${CSS.escape(path)}"]`) : null;
    if ((!d && window.duomuTasks.donePath(path)) || d?.dataset.lazy) {
      // Summary mode omits this body; the lazy loader fetches it and reopens
      // the card on redraw.
      void shared.ensureMemPath?.(path);
      memReveal = "";
      return;
    }
    memReveal = "";
    if (!d) return;
    const group = d.parentElement.closest("details");
    if (group) group.open = true;
    d.open = true;
    (0, shared.markProgrammaticScroll)();
    d.scrollIntoView({ block: "start" });
    d.querySelector("summary").focus({ preventScroll: true });
  }
  function renderTaskPanel() {
    // The parked #/tasks page is brought up to date in idle time (tasksPage).
    const parked = typeof shared.tabShell !== "undefined" && tasksParked();
    if (parked && !tasksPage.drawing) { markTasksStale(); return; }
    if (!parked && (taskPanel.hidden || shared.taskDock?.collapsed || taskPanel.hasAttribute?.("data-collapsed"))) return;
    const focused = document.activeElement;
    const bmInputFocused = focused?.id === "bm-panel-q";
    if (bmInputFocused && shared.bmInputComposing) return;
    taskPanelHTML._last = null;
    const html = taskPanelHTML({ lazy: true });
    const built = taskPanelHTML._last || null;
    if (built?.list) drawTaskList(built, focused);
    else if (taskPanel._html !== html) {
      taskRows.tab = "";
      const tab = focused?.dataset.taskTab, group = focused?.dataset.taskGroup, control = focused?.dataset.taskControl;
      const topicFilter = focused?.dataset?.ptxFilter;
      const bmSelStart = bmInputFocused ? focused.selectionStart : null;
      const bmSelEnd = bmInputFocused ? focused.selectionEnd : null;
      const restoreFocus = (inHeader, inContent) => {
        const selector = inHeader && tab ? `#tp-tab-${tab}`
          : inHeader && control ? `[data-task-control="${control}"]`
          : inContent && group ? `[data-task-group="${CSS.escape(group)}"]`
          : inContent && topicFilter !== undefined ? `[data-ptx-filter="${CSS.escape(topicFilter)}"]` : "";
        const refocus = selector ? taskPanel.querySelector(selector) : null;
        if (refocus) refocus.focus({ preventScroll: true });
        // The 全部对话 row disappears once its filter clears; keep keyboard place on the list or tab.
        else if (inContent && topicFilter !== undefined)
          (taskPanel.querySelector(".pt-row") || taskPanel.querySelector("[data-task-tab]"))?.focus({ preventScroll: true });
      };
      if (bmInputFocused && taskTab === "bookmarks" && typeof shared.patchBookmarkPanel === "function" && shared.patchBookmarkPanel(taskPanel, built?.bookmarkParts || null)) {
        if (built && !built.isLeaderDetail && taskPanel._headerHTML !== built.headerInnerHTML) {
          const hdr = taskPanel.querySelector?.(".tp-header");
          if (hdr) {
            drawTaskHeader(hdr, built.headerInnerHTML);
            if (typeof shared.syncBookmarkTabUI === "function") shared.syncBookmarkTabUI(taskPanel, { revealTab: true });
          }
          taskPanel._headerHTML = built.headerInnerHTML;
        }
        taskPanel._html = html;
        if (built) taskPanel._contentHTML = built.contentHTML;
      } else {
        const hdr = built && !built.isLeaderDetail && taskPanel._html ? taskPanel.querySelector?.(".tp-header") : null;
        const contentEl = hdr ? taskPanel.querySelector?.("#tp-content") : null;
        const headerChanged = !built || taskPanel._headerHTML !== built.headerInnerHTML;
        const contentChanged = !built || taskPanel._contentHTML !== built.contentHTML;
        if (hdr && contentEl && (headerChanged || contentChanged)) {
          if (contentChanged) {
            contentEl.innerHTML = built.contentHTML;
            contentEl.setAttribute?.("aria-labelledby", "tp-tab-" + built.tab);
            taskPanel._contentHTML = built.contentHTML;
            if (typeof window !== "undefined") window.duomuTime?.syncTimers?.(contentEl);
          }
          const tabsKept = headerChanged && drawTaskHeader(hdr, built.headerInnerHTML);
          taskPanel._headerHTML = built.headerInnerHTML;
          taskPanel._html = html;
          if (headerChanged || built.tab === "bookmarks") syncTaskTabs(tabsKept && built.tab !== "bookmarks", headerChanged);
          restoreFocus(headerChanged, contentChanged);
        } else {
          const segScroll = taskPanel.querySelector?.(".tp-tabs .seg")?.scrollLeft || 0;
          taskPanel.innerHTML = taskPanel._html = html;
          taskPanel._headerHTML = built && !built.isLeaderDetail ? built.headerInnerHTML : "";
          taskPanel._contentHTML = built && !built.isLeaderDetail ? built.contentHTML : "";
          if (typeof window !== "undefined") window.duomuTime?.syncTimers?.(taskPanel);
          shared.taskDock.syncControls();
          const nextSeg = taskPanel.querySelector?.(".tp-tabs .seg");
          if (segScroll && nextSeg) {
            if (typeof nextSeg.scrollTo === "function") nextSeg.scrollTo({ left: segScroll, behavior: "instant" });
            else nextSeg.scrollLeft = segScroll;
          }
          if (typeof shared.syncBookmarkTabUI === "function") shared.syncBookmarkTabUI(taskPanel, { revealTab: true });
          if (bmInputFocused) {
            const nextIn = taskPanel.querySelector("#bm-panel-q");
            if (nextIn) {
              nextIn.focus({ preventScroll: true });
              if (bmSelStart != null) nextIn.setSelectionRange(bmSelStart, bmSelEnd ?? bmSelStart);
            }
          } else {
            restoreFocus(true, true);
          }
        }
      }
    } else if (typeof window !== "undefined") {
      window.duomuTime?.syncTimers?.();
    }
    if (parked) return;
    // A restored panel may show a loading state until its tab's data arrives.
    if (taskScrollRestore && (taskTab === "done" ? taskCompletions.snapshot() : taskTab === "active" ? taskFiles : true)) {
      taskPanel.scrollTop = taskScrollRestore;
      taskScrollRestore = 0;
    }
    if (Date.now() - taskAt >= TASK_REFRESH_MS) loadTasks();
    if (taskAuthenticated) taskCompletions.refresh();
    if (typeof shared.updateMobileBadges === "function") shared.updateMobileBadges();
  }
  // Redraw the title and tab row, keeping the tab row's sideways scroll.
  // True: the tab row stayed in place and only its counts were updated.
  function drawTaskHeader(hdr, html) {
    if (patchTaskHeader(hdr, html)) return true;
    const segScroll = hdr.querySelector?.(".tp-tabs .seg")?.scrollLeft || 0;
    hdr.innerHTML = html;
    shared.taskDock.syncControls();
    const nextSeg = hdr.querySelector?.(".tp-tabs .seg");
    if (segScroll && nextSeg) {
      if (typeof nextSeg.scrollTo === "function") nextSeg.scrollTo({ left: segScroll, behavior: "instant" });
      else nextSeg.scrollLeft = segScroll;
    }
    return false;
  }
  // Same tabs, same selection, same language: no scroll position to read back,
  // which would lay out the page in the middle of a switch.
  function patchTaskHeader(hdr, html) {
    const next = document.createElement?.("template");
    if (!next?.content || !hdr.querySelectorAll) return false;
    next.innerHTML = html;
    const shape = (root) => [root.querySelector(".tp-tabs .seg")?.getAttribute("aria-label"),
      ...[...root.querySelectorAll("[data-task-tab]")].map((b) => b.id + b.getAttribute("aria-selected"))].join("|");
    const title = hdr.querySelector(".tp-h"), nextTitle = next.content.querySelector(".tp-h");
    if (!title || !nextTitle || shape(hdr) !== shape(next.content)) return false;
    title.replaceWith(nextTitle);
    const tabs = hdr.querySelectorAll("[data-task-tab]");
    next.content.querySelectorAll("[data-task-tab]").forEach((b, i) => { if (tabs[i].textContent !== b.textContent) tabs[i].textContent = b.textContent; });
    shared.taskDock.syncControls();
    return true;
  }
  // Measures the tab row. Counts alone can wait until the page is on screen.
  function syncTaskTabs(later, revealTab) {
    if (typeof shared.syncBookmarkTabUI !== "function") return;
    if (later && shared.view === "tasks" && typeof shared.tabShell !== "undefined") shared.tabShell.afterPaint(() => shared.syncBookmarkTabUI(taskPanel));
    else shared.syncBookmarkTabUI(taskPanel, { revealTab });
  }
  // A long list draws its first rows at once and the rest in later tasks,
  // below the fold: a phone shows about four rows, a docked panel about eight.
  const FIRST_ROWS = 12, MORE_ROWS = 40, ROWS_AHEAD = 5; // ROWS_AHEAD: screens
  const taskRows = { tab: "", limit: FIRST_ROWS, list: null, filling: false };
  // 进行中 and 今日完成: replace the rows that changed and leave the rest.
  function drawTaskList(built, focused) {
    const T = window.duomuTasks, { list } = built;
    if (taskRows.tab !== list.tab) { taskRows.tab = list.tab; taskRows.limit = FIRST_ROWS; }
    // A saved scroll position may lie below the first rows.
    if (taskScrollRestore) taskRows.limit = Infinity;
    const { taskTab: tab, taskGroup: group, taskControl: control } = focused?.dataset || {};
    const hdr = taskPanel._html ? taskPanel.querySelector?.(".tp-header") : null;
    let box = hdr ? taskPanel.querySelector?.("#tp-content") : null;
    let headerChanged = false, tabsKept = false, changed = false;
    if (box) {
      headerChanged = taskPanel._headerHTML !== built.headerInnerHTML;
      if (headerChanged) tabsKept = drawTaskHeader(hdr, built.headerInnerHTML);
      changed = T.patchList(box, list, taskRows.limit);
      if (changed === null) {
        box.innerHTML = built.contentAt(taskRows.limit);
        T.bindList(box, list, taskRows.limit);
        box.setAttribute("aria-labelledby", "tp-tab-" + list.tab);
        changed = true;
      }
      taskPanel._html = "list";
    } else {
      const html = built.pageHTML(taskRows.limit);
      if (taskPanel._html !== html) {
        headerChanged = changed = true;
        taskPanel.innerHTML = taskPanel._html = html;
        shared.taskDock.syncControls();
        box = taskPanel.querySelector?.("#tp-content");
        T.bindList(box, list, taskRows.limit);
      }
    }
    taskPanel._headerHTML = built.headerInnerHTML;
    taskPanel._contentHTML = null;
    window.duomuTime?.syncTimers?.(changed ? box || taskPanel : null);
    if (headerChanged) syncTaskTabs(tabsKept, true);
    // Only a replaced control lost its focus.
    const selector = headerChanged && tab ? `#tp-tab-${tab}`
      : headerChanged && control ? `[data-task-control="${control}"]`
      : changed && group ? `[data-task-group="${CSS.escape(group)}"]` : "";
    if (selector && document.activeElement !== focused) taskPanel.querySelector(selector)?.focus({ preventScroll: true });
    fillTaskRows(list);
  }
  // Draw the rows a long list still lacks, a few at a time after each frame.
  // On #/tasks only as far as a few screens below the reader; scrolling asks
  // for more, so a parked page does not hold hundreds of rows.
  function fillTaskRows(list) {
    taskRows.list = list;
    const total = window.duomuTasks.listRows(list);
    if (total && taskRows.limit >= total) { taskRows.limit = Infinity; return; }
    if (taskRows.filling || !total) return;
    taskRows.filling = true;
    requestAnimationFrame(() => setTimeout(() => {
      taskRows.filling = false;
      const box = taskPanel.querySelector("#tp-content");
      // Hidden or on another tab: the next draw of this list picks it up.
      if (taskPanel.hidden || taskTab !== taskRows.tab || box?._list?.tab !== taskRows.tab) return;
      if (shared.view === "tasks" && taskPanel.scrollHeight - taskPanel.scrollTop > ROWS_AHEAD * taskPanel.clientHeight) return;
      taskRows.limit += MORE_ROWS;
      if (window.duomuTasks.patchList(box, taskRows.list, taskRows.limit)) window.duomuTime?.syncTimers?.(box);
      fillTaskRows(taskRows.list);
    }, 0));
  }
  setInterval(renderTaskPanel, TASK_REFRESH_MS);
  function prefetchTasks() {
    if (taskAuthenticated && (shared.view === "collie" || shared.view === "tasks" || shared.view === "today") && Date.now() - taskAt >= TASK_REFRESH_MS) loadTasks();
  }
  async function findDeliveryTitle(path) {
    let file;
    if (window.duomuTasks.donePath(path)) {
      const { files } = await (0, shared.api)("/api/super/memory?area=closed-tasks", { signal: AbortSignal.timeout(TASK_REFRESH_MS) });
      file = files.find((f) => f.name === path);
    } else if ((0, shared.isOpenTask)({ name: path })) {
      if (taskLoad || taskErr || Date.now() - taskAt >= TASK_REFRESH_MS) await loadTasks();
      if (taskErr) throw new Error(taskErr);
      file = taskFiles?.find((f) => f.name === path);
    }
    return file && taskParseCache.get(file.name, file.text).title;
  }
  function clearTaskSnapshot() {
    taskParseCache.clear();
    loadTasks._gen = (loadTasks._gen || 0) + 1;
    loadTasks._ctrl?.abort();
    loadTasks._ctrl = null;
    loadTasks._pending = false;
    taskLoad = taskFiles = null;
    taskFollowup = {};
    taskFollowupDeliveries = {};
    taskAt = 0;
    taskFreshness = 0;
    taskTimezone = taskErr = "";
  }
  function taskMemoryChanged(path) {
    if (window.duomuTasks.donePath(path)) {
      taskCompletions.clear();
      renderTaskPanel();
      return;
    }
    if (!(0, shared.isOpenTask)({ name: path })) return;
    if (!taskPanel.hidden && taskPanel.scrollTop > 0) taskScrollRestore = taskPanel.scrollTop;
    taskCompletions.clear();
    clearTaskSnapshot();
    prefetchTasks();
    renderTaskPanel();
  }
  function tasksVersionChanged() {
    if (!taskAuthenticated) return;
    const panelVisible = !taskPanel.hidden && !shared.taskDock?.collapsed && !taskPanel.hasAttribute?.("data-collapsed");
    const quickviewOpen = typeof document !== "undefined" && !!document.getElementById?.("quickview-dialog")?.open;
    if (panelVisible || quickviewOpen) {
      loadTasks(true, { coalesce: true });
      taskCompletions.refresh(true, { coalesce: true });
      return;
    }
    loadTasks._gen = (loadTasks._gen || 0) + 1;
    loadTasks._pending = false;
    taskAt = 0;
    taskFreshness = 0;
    if (workbenchCompletionsVisible()) taskCompletions.refresh(true, { coalesce: true });
    else taskCompletions.invalidate?.();
    if (tasksParked()) markTasksStale();
    shared.tabShell?.parkedStale("today");
  }
  function resetTaskPanel() {
    taskAuthenticated = false;
    (0, shared.clearDeliveryLink)(true);
    taskDelivery.reset();
    taskCompletions.clear();
    clearTaskSnapshot();
    if (typeof shared.resetGoals === "function") (0, shared.resetGoals)();
    taskPanel.innerHTML = taskPanel._html = taskPanel._headerHTML = taskPanel._contentHTML = "";
    taskReminderEdit = null;
    if (taskReminder.open) taskReminder.close();
    toggleTaskPanel(false);
    tasksPage.reset();
  }
  function loadTasks(force = false, opts = null) {
    if (taskLoad) {
      if (!force) {
        if ((loadTasks._gen || 0) !== (loadTasks._reqGen || 0)) loadTasks._pending = true;
        return taskLoad;
      }
      if (opts?.coalesce) {
        loadTasks._pending = true;
        return taskLoad;
      }
      loadTasks._pending = false;
      loadTasks._ctrl?.abort();
      loadTasks._ctrl = null;
    }
    // A reminder write needs a fresh read even if an older refresh is in flight.
    const reqGen = loadTasks._reqGen = loadTasks._gen || 0;
    const reqFreshness = typeof shared.nextFreshness === "function" ? shared.nextFreshness() : Date.now();
    const ctrl = typeof AbortController === "function" ? new AbortController() : null;
    const timeoutSignal = typeof AbortSignal?.timeout === "function" ? AbortSignal.timeout(TASK_REFRESH_MS) : null;
    let signal = timeoutSignal || ctrl?.signal;
    if (ctrl && timeoutSignal) {
      if (typeof AbortSignal?.any === "function") {
        signal = AbortSignal.any([ctrl.signal, timeoutSignal]);
      } else {
        timeoutSignal.addEventListener("abort", () => ctrl.abort(timeoutSignal.reason), { once: true });
        signal = ctrl.signal;
      }
    }
    loadTasks._ctrl = ctrl;
    const request = (0, shared.api)("/api/super/memory?area=tasks", { signal }).then((data) => {
      if (taskLoad !== request) return;
      signal?.throwIfAborted?.();
      taskFiles = data.files || [];
      taskParseCache.retain(taskFiles);
      taskFollowup = data.followup || {};
      taskFollowupDeliveries = data.followup_deliveries || {};
      taskTimezone = data.timezone || "";
      taskFreshness = (loadTasks._gen || 0) === reqGen ? reqFreshness : 0;
      taskErr = "";
    }).catch((err) => {
      if (taskLoad === request) taskErr = err.message;
    }).finally(() => {
      if (taskLoad !== request) return;
      taskLoad = null;
      if (loadTasks._ctrl === ctrl) loadTasks._ctrl = null;
      const stale = (loadTasks._gen || 0) !== reqGen;
      const wantTrailing = Boolean(loadTasks._pending);
      loadTasks._pending = false;
      taskAt = (stale || wantTrailing) ? 0 : Date.now();
      if (stale) taskFreshness = 0;
      if (wantTrailing) {
        const panelVisible = typeof taskPanel !== "undefined" && !taskPanel.hidden && !shared.taskDock?.collapsed && !taskPanel.hasAttribute?.("data-collapsed");
        const quickviewOpen = typeof document !== "undefined" && !!document.getElementById?.("quickview-dialog")?.open;
        if (taskAuthenticated && (panelVisible || quickviewOpen)) {
          loadTasks(true);
        } else {
          taskAt = 0;
          taskFreshness = 0;
        }
      }
      renderTaskPanel();
    });
    taskLoad = request;
    return request;
  }
  function editTaskReminder(path) {
    const f = taskFollowup[path];
    if (!f) return;
    taskReminderEdit = { path, version: f.version };
    const offset = f.next_at?.match(/(Z|[+-][0-9]{2}:[0-9]{2})$/)?.[0];
    const zone = taskTimezone && taskTimezone !== "Local" ? taskTimezone : offset && `UTC${offset === "Z" ? "" : offset}`;
    (0, shared.$)("#task-reminder-zone").textContent = zone ? (globalThis.DuomuI18n?.t("task.hubTimeZone", { zone }) ?? `Hub 时间 · ${zone}`) : (globalThis.DuomuI18n?.t("task.hubTime") ?? "Hub 时间");
    (0, shared.$)("#task-reminder-at").value = f.next_at?.slice(0, 16) || "";
    (0, shared.$)("#task-reminder-error").hidden = true;
    taskReminder.showModal();
  }
  taskReminder.querySelector("form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const submit = (0, shared.$)("#task-reminder-save"), error = (0, shared.$)("#task-reminder-error"), edit = taskReminderEdit;
    if (!edit || submit.disabled) return;
    const local_at = (0, shared.$)("#task-reminder-at").value;
    submit.disabled = true;
    error.hidden = true;
    (0, shared.busy)(submit);
    try {
      await (0, shared.api)("/api/super/task/remind", { hub: false, body: { ...edit, local_at } });
      await loadTasks(true);
      if (taskReminderEdit === edit) taskReminder.close();
    } catch (err) {
      if (err.status === 409) {
        await loadTasks(true);
        if (taskReminderEdit === edit) taskReminder.close();
        (0, shared.toast)(globalThis.DuomuI18n?.t("task.remindConflict") ?? "提醒时间已有更新，请按最新时间再改", "attn");
      } else if (taskReminderEdit === edit && taskReminder.open) {
        error.textContent = err.message;
        error.hidden = false;
      } else (0, shared.toast)(err.message, "attn");
    } finally {
      submit.disabled = false;
      (0, shared.busy)(submit, false);
    }
  });
  taskReminder.querySelector("[data-task-remind-cancel]").addEventListener("click", () => taskReminder.close());
  taskReminder.addEventListener("close", () => {
    if (taskReminder.open || !taskReminderEdit) return;
    const { path } = taskReminderEdit;
    taskReminderEdit = null;
    if (!taskPanel.hidden) taskPanel.querySelector(`[data-task="${CSS.escape(path)}"] [data-task-remind]`)?.focus({ preventScroll: true });
  });
  function syncTaskPanel(snapshot) {
    const changed = (0, shared.setLeaderDetail)(snapshot?.leader);
    toggleTaskPanel(!!snapshot || shared.taskDock.canRestore(), snapshot);
    if (snapshot && changed && !snapshot.leader) taskPanel.scrollTop = snapshot.scrollTop || 0;
  }
  function toggleTaskPanel(open, snapshot) {
    const opening = open && taskPanel.hidden;
    const asPage = shared.view === "tasks" && taskPanel.parentElement?.id === "v-tasks-host";
    if (asPage && !open && !taskPanel.hidden) tasksPage.left = captureTaskView();
    if (asPage && opening) snapshot ??= tasksPage.left;
    else if (opening && typeof shared.homeTaskPanel === "function") shared.homeTaskPanel();
    taskPanel.hidden = !open;
    if (!open && shared.view === "collie" && history.state?.taskPanel) {
      const state = { ...history.state };
      delete state.taskPanel;
      history.replaceState(state, "");
    }
    if (!open) {
      taskPanelLayer = 0;
      taskScrollRestore = 0;
      // A Leader's detail covered the page: its list is drawn again from the top.
      if ((0, shared.setLeaderDetail)() && asPage && tasksPage.left) {
        tasksPage.left.scrollTop = taskPanel.scrollTop = 0;
        tasksPage.stale = true;
      }
    }
    if (snapshot) taskPanelLayer = snapshot.layer || 0;
    if (opening) {
      const topicsOn = (typeof shared.sup === "undefined" || shared.sup?.topics_goals !== false) && typeof shared.taskTopics === "function";
      const nextTab = snapshot?.tab ?? (topicsOn ? "topics" : "active");
      taskPanel.scrollTop = 0;
      taskScrollRestore = snapshot?.scrollTop ?? 0;
      taskTab = nextTab === "topics" && !topicsOn ? "active" : nextTab;
      foldedTaskGroups.clear();
      for (const key of snapshot?.folded ?? []) foldedTaskGroups.add(key);
    }
    shared.taskDock.syncPanel();
    if (open) {
      if (taskErr) taskAt = 0;
      if (opening && typeof shared.retryFailedGoals === "function") (0, shared.retryFailedGoals)();
      renderTaskPanel();
      if (opening && typeof shared.syncTabRail === "function") shared.syncTabRail({ reveal: true });
    } else if (typeof window !== "undefined") {
      window.duomuTime?.syncTimers?.();
    }
  }
  // #/tasks as a root tab of the phone (docs/runbook/web-perf.md). Its page
  // keeps the rows, sub-tab, folds and scroll position while parked.
  // stale: something changed since the parked rows were drawn.
  const tasksParked = () => !!shared.tabShell?.isParked("tasks");
  function markTasksStale() {
    tasksPage.stale = true;
    shared.tabShell.parkedStale("tasks");
  }
  function drawParkedTasks() {
    tasksPage.drawing = true;
    try { renderTaskPanel(); } finally { tasksPage.drawing = false; }
    tasksPage.stale = false;
  }
  const tasksPage = {
    left: null, stale: false, drawing: false, readAt: 0, retry: 0,
    inputs: () => [shared.sup, shared.state, taskFiles, taskFollowup, taskCompletions.snapshot(), shared.topicFilter],
    async read() {
      await Promise.all([Date.now() - taskAt >= TASK_REFRESH_MS ? loadTasks() : null, taskCompletions.refresh()]);
    },
    show({ stale }) {
      taskPanel.hidden = false;
      shared.taskDock.syncPanel();
      if (taskErr) taskAt = 0; // read again at once, as when the panel opens
      const retryGoals = typeof shared.retryFailedGoals === "function" ? (0, shared.retryFailedGoals)() : false;
      // Never show rows known to be out of date, not even for one frame.
      if (stale || tasksPage.stale || retryGoals) renderTaskPanel();
      tasksPage.stale = false;
    },
    async refresh({ parked }) {
      if (!parked) { renderTaskPanel(); return; }
      // Changed task files are read again before the tap, not on every change.
      if (!taskAt) {
        const wait = tasksPage.readAt + TASK_REFRESH_MS - Date.now();
        clearTimeout(tasksPage.retry);
        if (wait > 0) tasksPage.retry = setTimeout(() => shared.tabShell.parkedStale("tasks"), wait);
        else {
          tasksPage.readAt = Date.now();
          await Promise.all([loadTasks(), taskCompletions.refresh()]);
        }
      }
      if (tasksParked()) drawParkedTasks();
    },
    reset() {
      if (tasksPage.retry) clearTimeout(tasksPage.retry);
      tasksPage.retry = 0;
      tasksPage.left = null;
      tasksPage.readAt = 0;
      tasksPage.stale = false;
      taskRows.tab = "";
      foldedTaskGroups.clear();
      taskTab = "topics";
    },
  };
  // One column keeps its own task step; pinned, the panel is part of the page.
  function syncTaskPopover() {
    const over = !taskPanel.hidden && shared.view === "collie" && !shared.narrow?.() && !shared.taskDock.pinned;
    shared.syncBackLayer?.(taskPanel, over, () => toggleTaskPanel(false));
  }
  function openTaskPanel() {
    toggleTaskPanel(true);
    if (!(0, shared.narrow)()) return;
    taskPanelLayer = shared.navCur + 1;
    (0, shared.layerStep)({ taskPanel: taskPanelSnapshot() });
  }
  function dismissTaskPanel(after) {
    // On #/tasks the panel is the page: closing it would leave a blank view.
    if (shared.view === "tasks") { after?.(); return; }
    if (taskPanelLayer && history.state?.taskPanel?.layer === taskPanelLayer) {
      if (after) addEventListener("popstate", after, { once: true });
      const delta = taskPanelLayer - shared.navCur - 1;
      // The panel may have been opened on mobile before the window became wide.
      if (shared.taskDock.pinned) toggleTaskPanel(false);
      history.go(delta);
    } else {
      toggleTaskPanel(false);
      after?.();
    }
  }
  function openTaskLeader(id) {
    if (taskPanel.hidden) openTaskPanel();
    else if (shared.taskDock.pinned) shared.taskDock.syncPanel();
    if (taskPanelLayer) {
      const snapshot = taskPanelSnapshot();
      history.replaceState({ ...history.state, taskPanel: snapshot }, "");
      (0, shared.layerStep)({ taskPanel: { ...snapshot, leader: id } });
    }
    (0, shared.setLeaderDetail)(id);
    renderTaskPanel();
  }
  function openLeaderChat(hash) {
    // Collapse the mobile list/detail steps before opening the conversation.
    // Its single history entry is then the only Back destination for pages
    // opened from that conversation; Forward still restores the latest page.
    dismissTaskPanel(() => {
      (0, shared.closeFilePane)();
      (0, shared.closeRun)();
      const leaderState = { leaderChat: true, leaderChatHash: hash };
      if (location.hash === hash) (0, shared.replaceHash)(hash, { ...leaderState, duomuPrev: history.state?.duomuPrev }, [], true);
      else (0, shared.pushHash)(hash, leaderState, true);
      (0, shared.route)();
    });
  }
  taskBtn.addEventListener("click", () => {
    if (shared.taskDock.pinned) shared.taskDock.focusPinned();
    else if (taskPanel.hidden) openTaskPanel();
    else dismissTaskPanel();
  });
  function selectTaskTab(tab) {
    taskTab = tab;
    taskScrollRestore = 0;
    taskPanel.scrollTop = 0;
    renderTaskPanel();
    const selected = (0, shared.$)("#tp-tab-" + taskTab);
    selected?.focus({ preventScroll: true });
    // Narrow pinned docks and EN mobile panels can clip a tab; bring it back cleanly.
    if (typeof shared.syncTabRail === "function") {
      shared.syncTabRail({ reveal: true });
      requestAnimationFrame(() => shared.syncTabRail({ reveal: true }));
    } else {
      selected?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
    }
  }
  taskPanel.addEventListener("scroll", () => { if (taskRows.list && taskRows.limit < Infinity) fillTaskRows(taskRows.list); }, { passive: true });
  taskPanel.addEventListener("keydown", (e) => {
    if (!e.target.matches("[data-task-tab]") || !["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) return;
    e.preventDefault();
    const tabs = [...taskPanel.querySelectorAll("[data-task-tab]")].map((b) => b.dataset.taskTab);
    const at = tabs.indexOf(taskTab), step = e.key === "ArrowLeft" ? -1 : 1;
    selectTaskTab(e.key === "Home" ? tabs[0] : e.key === "End" ? tabs.at(-1) : tabs[(at + step + tabs.length) % tabs.length]);
  });
  taskPanel.addEventListener("click", (e) => {
    const control = e.target.closest("[data-task-control]");
    if (control) {
      e.stopPropagation();
      shared.taskDock.activate(control.dataset.taskControl);
      return;
    }
    const tab = e.target.closest("[data-task-tab]");
    const group = e.target.closest("[data-task-group]");
    if (tab || group) {
      // Rendering replaces the clicked control before the outside-click handler.
      e.stopPropagation();
      if (tab) selectTaskTab(tab.dataset.taskTab);
      else {
        const key = group.dataset.taskGroup;
        if (foldedTaskGroups.has(key)) foldedTaskGroups.delete(key);
        else foldedTaskGroups.add(key);
        renderTaskPanel();
        taskPanel.querySelector(`[data-task-group="${CSS.escape(key)}"]`)?.focus({ preventScroll: true });
      }
      return;
    }
    const topicFilterBtn = e.target.closest("[data-ptx-filter]");
    if (topicFilterBtn) {
      e.stopPropagation();
      const name = topicFilterBtn.dataset.ptxFilter || "";
      const go = () => {
        if (shared.view === "tasks") {
          location.hash = duomuMainRoute.home;
          requestAnimationFrame(() => { if (typeof shared.selectTopicFilter === "function") (0, shared.selectTopicFilter)(name, true); });
          return;
        }
        if (typeof shared.selectTopicFilter === "function") (0, shared.selectTopicFilter)(name, true);
      };
      if (shared.view === "tasks" || shared.taskDock.pinned) go();
      else dismissTaskPanel(go);
      return;
    }
    const decision = e.target.closest("[data-task-decision]");
    if (decision) {
      const go = () => void (0, shared.followDecision)(encodeURIComponent(decision.dataset.taskDecision));
      if (shared.taskDock.pinned) go();
      else dismissTaskPanel(go);
      return;
    }
    const memory = e.target.closest("[data-task-memory]");
    if (memory) {
      openTaskFile(memory.dataset.taskMemory, true);
      return;
    }
    const item = !e.target.closest("a") && e.target.closest("[data-task]");
    if (!item) return;
    if (e.target.closest("[data-task-delivery]")) {
      const path = item.dataset.task;
      const followup = taskFollowup[path];
      const reportText = String(followup?.evidence || followup?.detail || "").trim();
      (0, shared.openTaskDelivery)(path, item.querySelector(".tp-name").textContent, taskPanelSnapshot(), reportText ? { reportText } : undefined);
    } else if (e.target.closest("[data-task-remind]")) editTaskReminder(item.dataset.task);
  });
  function closeTaskOnOutsideClick(e) {
    if (shared.view === "tasks" || taskPanel.hidden || shared.taskDock.pinned || e.target.closest("#task-delivery")) return;
    const link = e.target.closest("#task-panel a[href]");
    if (e.target.closest(".task-wrap") && !link) return;
    // That dialog has its own step above the panel's; stepping back here would take both.
    if (shared.inSteppedDialog?.(e.target)) return;
    if (!taskPanelLayer) { toggleTaskPanel(false); return; }
    // A link leaves this task step available to Back.
    if (link) return;
    const panelIdx = shared.navCur, layer = taskPanelLayer;
    setTimeout(() => {
      // Another handler for the click may have opened a different step.
      if (history.state?.duomuIdx === panelIdx && history.state.taskPanel?.layer === layer) dismissTaskPanel();
    }, 0);
  }
  document.addEventListener("click", closeTaskOnOutsideClick);
  document.addEventListener("keydown", (e) => {
    if (shared.view !== "tasks" && e.key === "Escape" && !taskPanel.hidden && !shared.taskDock.pinned && !(0, shared.$)("dialog[open]") && !(0, shared.composing)(e)) {
      const hadFocus = taskPanel.contains(document.activeElement);
      dismissTaskPanel();
      if (hadFocus) (0, shared.$)("#task-btn")?.focus({ preventScroll: true });
    }
  });

});
