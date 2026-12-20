duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get lastSideRow() { return lastSideRow; }, set lastSideRow(value) { lastSideRow = value; },
    get sessionRowHTML() { return sessionRowHTML; },
    get sideSessionHTML() { return sideSessionHTML; },
    get panePresentation() { return panePresentation; },
    get machineName() { return machineName; },
    get machineUp() { return machineUp; },
    get machineChoices() { return machineChoices; },
    get machineOptions() { return machineOptions; },
    get isDuomuOwned() { return isDuomuOwned; },
    get renderSide() { return renderSide; },
    get scheduleRouteSidebar() { return scheduleRouteSidebar; },
    get replaceSessionGroups() { return replaceSessionGroups; },
    get dragGrip() { return dragGrip; },
    get besideW() { return besideW; },
    get besideMax() { return besideMax; },
    get setBesideW() { return setBesideW; },
    get roomFor() { return roomFor; },
    get sidebarToggle() { return sidebarToggle; },
  };

  // ───────────────────────────── sidebar
  let lastSideRow = "";
  const schedIco = (on) => on ? `<span class="row-slot sched-ico" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("side.hasTimer") ?? "有定时任务")}">${duomuIcons.svg("clock")}</span>` : "";
  const itemEnd = (dot, scheduled) => {
    const slots = (dot ? `<span class="row-slot">${dot}</span>` : "") + schedIco(scheduled);
    return slots ? `<span class="item-end">${slots}</span>` : "";
  };
  const rowActsHTML = (id, key, pinned, archived, canPin = true, unread = false) => {
    if (!key) return "";
    const pinLbl = pinned ? (globalThis.DuomuI18n?.t("side.unpin") ?? "取消置顶") : (globalThis.DuomuI18n?.t("side.pin") ?? "置顶");
    const archLbl = archived ? (globalThis.DuomuI18n?.t("side.unarchive") ?? "取消归档") : (globalThis.DuomuI18n?.t("side.archive") ?? "归档");
    const readLbl = globalThis.DuomuI18n?.t("ctx.markRead") ?? "标记为已读";
    const readBtn = unread ? `<button type="button" class="row-act read-act" data-row-act="read" data-row="${(0, shared.esc)(id)}" title="${(0, shared.esc)(readLbl)}" aria-label="${(0, shared.esc)(readLbl)}">${duomuIcons.svg("check-check")}</button>` : "";
    const pinBtn = archived || !canPin ? "" : `<button type="button" class="row-act pin-act${pinned ? " on" : ""}" data-row-act="pin" data-row="${(0, shared.esc)(id)}" title="${(0, shared.esc)(pinLbl)}" aria-label="${(0, shared.esc)(pinLbl)}" aria-pressed="${pinned ? "true" : "false"}">${shared.ICON_PIN}</button>`;
    const archBtn = `<button type="button" class="row-act arch-act" data-row-act="archive" data-row="${(0, shared.esc)(id)}" title="${(0, shared.esc)(archLbl)}" aria-label="${(0, shared.esc)(archLbl)}">${shared.CTX_ICONS.archive}</button>`;
    return `<span class="row-acts">${readBtn}${pinBtn}${archBtn}</span>`;
  };
  // A Duomu-sent row ends its subtitle with when it was sent (subTime). That
  // time stays whole at the end and the text before it gives way first.
  const splitSubTime = (row, sub = row.sub) => {
    const tail = row.subTime ? " · " + row.subTime : "";
    return tail && String(sub ?? "").endsWith(tail) ? [String(sub).slice(0, -tail.length), tail] : null;
  };
  function sessionRowHTML(row, { href, attrs = "", active, nameHTML = (0, shared.esc)(row.name), sub = row.sub, subHTML = "", end = itemEnd(row.dot, row.scheduled), statusUnread = false, gitLine = false }) {
    const byDuomu = globalThis.DuomuI18n?.t("side.byDuomu") ?? "Duomu 派出";
    const name = row.owned ? `<span class="nm">${nameHTML}</span><span class="by-duomu">${(0, shared.esc)(byDuomu)}</span>` : nameHTML;
    const tag = href ? "a" : "button";
    const gitTitle = gitLine ? "\n" + [
      "worktree " + row.git.worktree,
      row.git.detached ? "detached HEAD · " + row.git.detached : row.git.branch,
    ].join("\n") : "";
    const classes = `${row.navIcon ? "nav-item" : "item"}${gitLine ? " item-with-git" : ""}${row.ended ? " ended" : ""}${active ? " active" : ""}${statusUnread ? " status-unread" : ""}`;
    return `<${tag} class="${classes}"${attrs} ${href ? `href="${(0, shared.esc)(href)}"` : 'type="button"'} title="${(0, shared.esc)(row.name + gitTitle)}">
      ${row.navIcon || `<span class="glyph">${row.glyph}</span>`}
      <span class="body"><div class="name">${name}</div>${subLineHTML(row, sub, subHTML)}</span>
      ${end}</${tag}>`;
  }
  function subLineHTML(row, sub, subHTML) {
    const split = splitSubTime(row, sub);
    if (!split) return `<div class="sub">${subHTML || (0, shared.esc)(sub)}</div>`;
    return `<div class="sub sub-timed"><span class="sub-lead">${subHTML || (0, shared.esc)(split[0])}</span><span class="sub-time">${(0, shared.esc)(split[1])}</span></div>`;
  }
  function sideSessionHTML(row, { id, key, pinned, archived, href, attrs, active, canPin, tree, statusUnread = false, nameHTML, subHTML, unread = false }) {
    const acts = rowActsHTML(id, key, pinned, archived, canPin, unread);
    // While searching, every row re-renders with its matched slices marked.
    const query = shared.sideQuery?.trim();
    const highlightedName = nameHTML ?? (query ? (0, shared.highlightSide)(row.name) : undefined);
    const worktree = row.git ? (0, shared.sessionWorktreeHTML)(row.git) : "";
    const lead = query || worktree ? splitSubTime(row)?.[0] ?? row.sub : "";
    const leadHTML = query ? (0, shared.highlightSide)(lead) : worktree ? (0, shared.esc)(lead) : undefined;
    // A worktree named unlike its branch leads the subtitle (app-sidebar-git.js).
    const highlightedSub = subHTML ?? (worktree ? worktree + (lead ? " · " + leadHTML : "") : leadHTML);
    const git = row.git ? (0, shared.sessionGitHTML)(row.git) : "";
    // A leader's parent row reads like any Duomu-sent row: the badge on the
    // name line, the sent time at the end of the subtitle.
    const item = sessionRowHTML(row, { href, attrs, active, statusUnread, gitLine: !!git, nameHTML: highlightedName, subHTML: highlightedSub });
    const classes = `${acts || git ? "srow" : ""}${git ? " srow-with-git" : ""}${pinned ? " is-pinned" : ""}`;
    if (tree) return `<li class="leader-parent"><div class="${classes} leader-parent-line">${item}${git}${acts}${tree.toggle}</div>${tree.list}</li>`;
    return `<li class="${classes}">${item}${git}${acts}</li>`;
  }
  function panePresentation(v, { includeMachine = true } = {}) {
    const where = includeMachine && (shared.state.machines || []).length > 1 ? machineName(v.machine) + " · " : "";
    const named = v.is_agent && !(0, shared.isLocalRouter)(v) && (!(0, shared.isWorker)(v.name) || (0, shared.byTopic)()) && v.name && !(0, shared.autoName)(v.name) && v.topic && v.topic !== v.name ? v.name + " · " : "";
    const sub = (0, shared.isLocalRouter)(v) ? (globalThis.DuomuI18n?.t("side.duomuBlocked") ?? "Duomu 停在一个对话框上")
      // In a linked worktree the badges name the checkout instead of its directory.
      : v.is_agent && v.git?.worktree && !v.git.main_worktree ? `${named}${shared.KIND_LABEL[v.kind] || v.kind}${where ? " · " + where.slice(0, -3) : ""}`
      : v.is_agent ? `${named}${shared.KIND_LABEL[v.kind] || v.kind} · ${where}${(0, shared.base)((0, shared.tilde)(v.work_dir || v.cwd))}` : where + (0, shared.tilde)(v.cwd);
    const name = v.is_agent ? (0, shared.title)(v) : (0, shared.termName)(v);
    const owned = isDuomuOwned(v) && !(0, shared.isLocalRouter)(v);
    const worker = v.is_agent && shared.sup.workers.find((w) => (0, shared.workerOwnsPane)(w, v));
    const effectiveStatus = worker ? (0, shared.workerStatus)(worker, v) : (v.status === "blocked" && !v.quiet_ask && (v.ask_muted || shared.mutedAsksLocal?.has(v.pane_id)) ? "muted-wait" : v.status);
    // Automatic retries stay quiet in the sidebar; terminal errors still surface.
    const status = effectiveStatus === "retrying" ? "working" : effectiveStatus;
    const mutedSide = globalThis.DuomuI18n?.t("chat.askMutedSide") ?? "权限等待（已收起提醒）";
    const label = status === "muted-wait" ? mutedSide : (shared.STATUS_LABEL[status] || status);
    const dot = `<span class="dot ${(0, shared.esc)(status)}" title="${(0, shared.esc)(label)}"></span>`;
    const sentAgo = owned ? (0, shared.ago)(worker?.created_at) : "";
    const shownSub = [status === "muted-wait" || (0, shared.recoveryStatus)(status) ? label + " · " + sub : sub, sentAgo].filter(Boolean).join(" · ");
    return { name, sub: shownSub, subTime: sentAgo || undefined, glyph: (0, shared.glyph)(v), owned, dot, git: v.is_agent ? v.git : undefined, scheduled: v.scheduled };
  }

  const localMachineLabel = () => globalThis.DuomuI18n?.t("side.localMachine") ?? "本机";
  const machineName = (id) => (shared.state.machines || []).find((m) => m.id === (id || ""))?.name || id || localMachineLabel();
  // Every computer picker offers and draws its list the same way (machines.js).
  duomuMachines.init({ esc:shared.esc });
  const machineUp = (m) => m.local ? shared.state.ok !== false : !!m.online;
  const machineChoices = (keep, others) => duomuMachines.choices(shared.state.machines || [{ id: "", name: localMachineLabel(), local: true }], { keep, others, isUp: machineUp });
  const machineOptions = (list, cur, def) => duomuMachines.options(list, { cur, def, isUp: machineUp });
  const isDuomuOwned = (v) => (0, shared.isLocalRouter)(v) || (0, shared.isWorker)(v.name);

  // "09:00", "明天 09:00", "11月24日 09:00".
  function whenShort(at) {
    const d = new Date(at), hm = d.toTimeString().slice(0, 5);
    const days = Math.round((new Date(d).setHours(0, 0, 0, 0) - new Date().setHours(0, 0, 0, 0)) / 864e5);
    if (days === 0) return hm;
    if (days === 1) return globalThis.DuomuI18n?.t("side.tomorrowTime", { hm }) ?? ("明天 " + hm);
    if (globalThis.DuomuI18n?.isEn?.()) return d.toLocaleDateString("en-US", { month: "short", day: "numeric" }) + " " + hm;
    return `${d.getMonth() + 1}月${d.getDate()}日 ${hm}`;
  }
  const NAV_BADGE_CAP = 99;
  const NAV_LONGPRESS_MS = 450;
  const NAV_LONGPRESS_MOVE_PX = 10;
  const NAV_CLICK_SUPPRESS_FALLBACK_MS = 900;
  const formatNavBadgeCount = (n) => {
    const count = Math.max(0, Math.floor(Number(n) || 0));
    if (count <= 0) return "";
    return count > NAV_BADGE_CAP ? `${NAV_BADGE_CAP}+` : String(count);
  };
  const pendingBadgeTitle = (n) => globalThis.DuomuI18n?.t("side.pendingTitle", { n }) ?? `${n} 条待你确认`;
  const queuedBadgeTitle = (n) => globalThis.DuomuI18n?.t("side.queuedTitle", { n }) ?? `${n} 条事件排队中`;
  const pendingTipSubText = () => globalThis.DuomuI18n?.t("side.pendingTipSub") ?? "点行进入对话";
  const queuedTipSubText = () => globalThis.DuomuI18n?.t("side.queuedTipSub") ?? "等待 Duomu 处理";
  const badgeTipFootText = () => globalThis.DuomuI18n?.t("side.badgeTipFoot") ?? "长按查看徽标含义 · 轻点整行进入对话";

  const navBadgeState = { pending: 0, queued: 0, mode: "", focus: "" };
  // One touch gesture at a time. `fired` flips true once the 450ms timer elapses;
  // the click synthesized on pointerup is then suppressed no matter how long the
  // finger stayed down, and consumed by that single click (or the fallback timer).
  let navLp = null;
  let navClickSuppressed = false;
  let navSuppressFallback = 0;

  function renderNavDuomuTip() {
    const row = (0, shared.$)("#nav-duomu");
    const tip = (0, shared.$)("#nav-duomu-tip");
    if (!tip) return;
    const { pending, queued, mode, focus } = navBadgeState;
    if (!mode) {
      tip.hidden = true;
      tip.classList.remove("longpress");
      tip.innerHTML = "";
      row?.removeAttribute("aria-describedby");
      return;
    }
    const rows = [];
    if (mode === "hover") {
      // Desktop hover matches the approved mockup: bold exact sentence plus a
      // grey hint, no repeated badge pill, rendered above the row.
      const hoverLine = (n, title, sub) =>
        `<span class="nav-badge-tip-hover"><strong>${(0, shared.esc)(title)}</strong><span class="tip-sub">${(0, shared.esc)(sub)}</span></span>`;
      if (focus === "row") {
        if (pending > 0) rows.push(hoverLine(pending, pendingBadgeTitle(pending), pendingTipSubText()));
        if (queued > 0) rows.push(hoverLine(queued, queuedBadgeTitle(queued), queuedTipSubText()));
      } else if (focus === "pending" && pending > 0) {
        rows.push(hoverLine(pending, pendingBadgeTitle(pending), pendingTipSubText()));
      } else if (focus === "queued" && queued > 0) {
        rows.push(hoverLine(queued, queuedBadgeTitle(queued), queuedTipSubText()));
      }
    } else if (mode === "longpress") {
      if (pending > 0) {
        rows.push(`<div class="nav-badge-tip-row"><span class="count-pill attn">${formatNavBadgeCount(pending)}</span><span>${(0, shared.esc)(pendingBadgeTitle(pending))}</span></div>`);
      }
      if (queued > 0) {
        rows.push(`<div class="nav-badge-tip-row"><span class="count-pill">${formatNavBadgeCount(queued)}</span><span>${(0, shared.esc)(queuedBadgeTitle(queued))}</span></div>`);
      }
      if (rows.length) {
        rows.push(`<div class="nav-badge-tip-foot">${(0, shared.esc)(badgeTipFootText())}</div>`);
      }
    }
    if (!rows.length) {
      navBadgeState.mode = "";
      navBadgeState.focus = "";
      tip.hidden = true;
      tip.classList.remove("longpress");
      tip.innerHTML = "";
      row?.removeAttribute("aria-describedby");
      return;
    }
    tip.classList.toggle("longpress", mode === "longpress");
    tip.innerHTML = rows.join("");
    tip.hidden = false;
    if (tip.id) row?.setAttribute("aria-describedby", tip.id);
  }

  function hideNavDuomuTip(onlyMode = "") {
    if (onlyMode && navBadgeState.mode !== onlyMode) return;
    navBadgeState.mode = "";
    navBadgeState.focus = "";
    renderNavDuomuTip();
  }

  function bindNavDuomuBadges() {
    const row = (0, shared.$)("#nav-duomu");
    const np = (0, shared.$)("#nav-pending");
    const nq = (0, shared.$)("#nav-queue");
    const tip = (0, shared.$)("#nav-duomu-tip");
    if (!row || !tip) return;
    const isTouch = (e) => shared.touchMQ?.matches || e.pointerType === "touch";
    const bindHover = (el, kind) => {
      if (!el) return;
      el.addEventListener("pointerenter", (e) => {
        if (isTouch(e)) return;
        navBadgeState.mode = "hover";
        navBadgeState.focus = kind;
        renderNavDuomuTip();
      });
      el.addEventListener("pointerleave", () => hideNavDuomuTip("hover"));
    };
    bindHover(np, "pending");
    bindHover(nq, "queued");
    // Keyboard focus gets both meanings at once; touch devices use long-press instead.
    row.addEventListener("focus", () => {
      if (shared.touchMQ?.matches) return;
      navBadgeState.mode = "hover";
      navBadgeState.focus = "row";
      renderNavDuomuTip();
    });
    row.addEventListener("blur", () => hideNavDuomuTip("hover"));

    const clearLpTimer = () => {
      if (navLp?.timer) {
        clearTimeout(navLp.timer);
        navLp.timer = 0;
      }
    };
    const cancelLongPress = () => {
      clearLpTimer();
      navLp = null;
    };
    row.addEventListener("pointerdown", (e) => {
      if (!isTouch(e)) return;
      navClickSuppressed = false;
      clearTimeout(navSuppressFallback);
      if (navBadgeState.pending <= 0 && navBadgeState.queued <= 0) return;
      cancelLongPress();
      const gesture = { fired: false, startX: e.clientX, startY: e.clientY, timer: 0 };
      navLp = gesture;
      gesture.timer = setTimeout(() => {
        gesture.timer = 0;
        gesture.fired = true;
        navBadgeState.mode = "longpress";
        navBadgeState.focus = "";
        renderNavDuomuTip();
      }, NAV_LONGPRESS_MS);
    });
    row.addEventListener("pointermove", (e) => {
      if (!navLp || navLp.fired || !navLp.timer) return;
      if (Math.hypot(e.clientX - navLp.startX, e.clientY - navLp.startY) > NAV_LONGPRESS_MOVE_PX) cancelLongPress();
    });
    row.addEventListener("pointerup", (e) => {
      if (!navLp) return;
      const fired = navLp.fired;
      cancelLongPress();
      if (!fired) return;
      // Stop synthesized compatibility mouse events; the click that still
      // follows is consumed by the suppression flag below.
      e.preventDefault();
      navClickSuppressed = true;
      clearTimeout(navSuppressFallback);
      // Safety net only: real browsers always deliver the click after pointerup.
      navSuppressFallback = setTimeout(() => { navClickSuppressed = false; }, NAV_CLICK_SUPPRESS_FALLBACK_MS);
    });
    row.addEventListener("pointercancel", cancelLongPress);
    row.addEventListener("contextmenu", (e) => {
      if (navLp?.fired || navBadgeState.mode === "longpress") e.preventDefault();
    });
    row.addEventListener("click", (e) => {
      if (navClickSuppressed) {
        navClickSuppressed = false;
        clearTimeout(navSuppressFallback);
        e.preventDefault();
        return;
      }
      hideNavDuomuTip();
    });
    tip.addEventListener("click", () => hideNavDuomuTip("longpress"));
    document.addEventListener("pointerdown", (e) => {
      if (navBadgeState.mode !== "longpress") return;
      if (!e.target?.closest?.(".nav-duomu-wrap")) {
        cancelLongPress();
        hideNavDuomuTip("longpress");
      }
    });
    document.addEventListener("keydown", (e) => {
      if (e.key === "Escape") hideNavDuomuTip();
    });
    globalThis.addEventListener?.("hashchange", () => hideNavDuomuTip());
    globalThis.DuomuI18n?.onChange?.(() => renderNavDuomuTip());
  }
  bindNavDuomuBadges();

  function syncNavActive() {
    (0, shared.$)("#nav-duomu").classList.toggle("active", shared.view === "collie");
    (0, shared.$)("#nav-auto").classList.toggle("active", shared.view === "auto");
    (0, shared.$)("#nav-devices").classList.toggle("active", shared.view === "devices");
    (0, shared.$)("#nav-machines").classList.toggle("on", shared.view === "devices" && shared.devTab === "machines");
    (0, shared.$)("#nav-prefs").classList.toggle("active", shared.view === "prefs");
    (0, shared.$)("#nav-changelog").classList.toggle("on", shared.view === "changelog");
    (0, shared.$)("#nav-wb").classList.toggle("active", shared.view === "wb");
  }

  // Update selection before a regroup. The destination can paint while the
  // sidebar still shows the same projects and status buckets.
  let sideFrame = 0;
  function scheduleRouteSidebar(id) {
    syncNavActive();
    const groups = (0, shared.$)("#side-groups");
    for (const row of groups?.querySelectorAll?.(".item[data-row].active") || []) row.classList.remove("active");
    if (id) {
      for (const row of groups?.querySelectorAll?.(`.item[data-row="${CSS.escape(id)}"]`) || []) row.classList.add("active");
    }
    if (sideFrame) return;
    sideFrame = requestAnimationFrame(() => {
      sideFrame = setTimeout(() => {
        sideFrame = 0;
        renderSide();
      }, 0);
    });
  }

  function replaceSessionGroups(box, html) {
    const doc = box.ownerDocument;
    if (!doc || !box.childElementCount) {
      box.innerHTML = html;
      return;
    }
    const template = doc.createElement("template");
    template.innerHTML = html;
    const previous = new Map();
    for (const item of box.querySelectorAll(".item[data-row]")) {
      const row = item.closest("li");
      if (row && !row.classList.contains("leader-parent")) previous.set(item.dataset.row, row);
    }
    const restore = globalThis.duomuViewState?.captureViewState(box, { focusAttrs: [["data-row-act", "data-row"], "data-row", "data-rowmenu", "data-lifecycle-more"] });
    for (const item of template.content.querySelectorAll(".item[data-row]")) {
      const next = item.closest("li"), current = previous.get(item.dataset.row);
      if (next && current?.isEqualNode(next)) {
        next.replaceWith(current);
        previous.delete(item.dataset.row);
      }
    }
    box.replaceChildren(template.content);
    restore?.();
  }

  function renderSide() {
    (0, shared.discardCoveredDraw)(renderSide);
    const blocked = shared.state.agents.filter((a) => a.status === "blocked" && !a.quiet_ask && !a.ask_muted && !shared.mutedAsksLocal?.has(a.pane_id));
    const machines = (shared.state.machines || [{ id: "", name: localMachineLabel(), local: true, online: shared.state.ok }]);
    const multi = machines.length > 1;

    const online = machines.filter((m) => m.local ? shared.state.ok : m.online).length;
    const waiting = shared.localState === shared.initialPaneState;
    (0, shared.$)("#conn").className = waiting ? "conn" : "conn " + (online ? "on" : "off");
    const statusText = waiting ? (globalThis.DuomuI18n?.t("side.syncing") ?? "正在同步电脑…") : !online ? (globalThis.DuomuI18n?.t("side.herdrDown") ?? "herdr 不可用") : multi ? (globalThis.DuomuI18n?.t("side.onlineComputers", { online, total: machines.length }) ?? `${online}/${machines.length} 台电脑在线`) : (globalThis.DuomuI18n?.t("side.agentCount", { n: shared.state.agents.length }) ?? `${shared.state.agents.length} 个 agent`);
    const status = (0, shared.$)("#herdr-status"), statusShort = (0, shared.$)("#herdr-status-short");
    const devicesLink = (0, shared.$)("#nav-devices");
    status.textContent = statusText;
    statusShort.textContent = multi && online ? (globalThis.DuomuI18n?.t("side.onlineShort", { online, total: machines.length }) ?? `${online}/${machines.length} 在线`) : statusText;
    devicesLink.title = !shared.state.ok && shared.state.error ? shared.state.error : "";
    if (shared.view !== "file") document.title = blocked.length ? `(${blocked.length}) Duomu` : "Duomu";

    const r = shared.sup.router || {};
    const active = shared.sup.workers.filter((w) => !w.ended);
    (0, shared.$)("#nav-duomu-sub").textContent = [(0, shared.duomuStatus)(r.status, shared.quietRouterBackground(r)), (0, shared.activeWorkerSummary)(active)].filter(Boolean).join(" · ");
    // The next time Duomu set itself to look again, under 自动化 where its
    // timers are: "明天 09:00 再看：复查 paper_df…".
    const f = shared.sup.follow;
    (0, shared.$)("#nav-auto-sub").textContent = f?.next ? (globalThis.DuomuI18n?.t("side.followNext", { when: whenShort(f.next), text: f.next_text || "" }) ?? `${whenShort(f.next)} 再看：${f.next_text || ""}`) : (globalThis.DuomuI18n?.t("side.autoSub") ?? "收件箱 · 定时 · 接入");
    (0, shared.$)("#nav-auto-sub").title = f?.next ? (globalThis.DuomuI18n?.t("side.followTitle", { text: f.next_text || "" }) ?? `Duomu 设的下一次跟进：${f.next_text || ""}（点开看进行中的任务）`) : "";
    (0, shared.$)("#nav-auto-sub").classList.toggle("follow", !!f?.next);
    (0, shared.$)("#nav-duomu-dot").className = "dot " + (0, shared.duomuDot)(r.status);
    const pend = (0, shared.activePending)();
    const pendCount = pend.length;
    const queuedCount = Math.max(0, Math.floor(Number(shared.sup.queued) || 0));
    const np = (0, shared.$)("#nav-pending");
    if (np) {
      np.hidden = pendCount === 0;
      np.textContent = formatNavBadgeCount(pendCount);
      np.title = pendCount ? pendingBadgeTitle(pendCount) : "";
      if (pendCount) np.setAttribute("aria-label", pendingBadgeTitle(pendCount));
      else np.removeAttribute("aria-label");
    }
    const nq = (0, shared.$)("#nav-queue");
    if (nq) {
      nq.hidden = queuedCount === 0;
      nq.textContent = formatNavBadgeCount(queuedCount);
      nq.title = queuedCount ? queuedBadgeTitle(queuedCount) : "";
      if (queuedCount) nq.setAttribute("aria-label", queuedBadgeTitle(queuedCount));
      else nq.removeAttribute("aria-label");
    }
    navBadgeState.pending = pendCount;
    navBadgeState.queued = queuedCount;
    renderNavDuomuTip();
    syncNavActive();
    (0, shared.renderSessions)();
  }

  // A column edge dragged with mouse, finger or pen. onStart measures the
  // layout once (reading it while the width changes would reflow on every
  // move); onMove gets x and that, at most once a frame; onEnd runs once the
  // pointer lets go (or the system takes it away).
  function dragGrip(grip, { onStart, onMove, onEnd }) {
    grip.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || grip.classList.contains("on")) return;
      const bounds = onStart();
      if (bounds === null) return;
      e.preventDefault();
      grip.setPointerCapture(e.pointerId);
      document.body.classList.add("dragging"); grip.classList.add("on");
      let x = null, raf = 0, moved = false;
      const apply = () => { raf = 0; if (x !== null) { moved = true; onMove(x, bounds); } };
      const move = (ev) => { if (ev.pointerId !== e.pointerId) return; x = ev.clientX; raf ||= requestAnimationFrame(apply); };
      grip.addEventListener("pointermove", move);
      grip.addEventListener("lostpointercapture", () => {
        grip.removeEventListener("pointermove", move);
        if (raf) cancelAnimationFrame(raf), apply();
        document.body.classList.remove("dragging"); grip.classList.remove("on");
        if (moved) onEnd();
      }, { once: true });
    });
  }
  // The conversation keeps at least this much beside the sidebar and a file.
  const MAIN_MIN = 420;
  // Each panel beside the conversation needs at least this much space.
  const BESIDE_MIN = 360;
  // The inner panes keep their target widths while the grid columns animate.
  const BESIDE = { file: "#file-view .fv-inner", run: "#run-view .run-inner", transcript: "#transcript-view .tr-inner" };
  const panelW = (k) => appLayout.classList.contains("has-" + k) ? ((0, shared.$)(BESIDE[k])?.offsetWidth || 0) : 0;
  const besideW = (but) => Object.keys(BESIDE).reduce((w, k) => w + (k === but ? 0 : panelW(k)), 0);
  const besideMax = (k) => innerWidth - side.offsetWidth - MAIN_MIN - besideW(k);
  // Opening one: the other closes if the conversation would be left too narrow.
  const roomFor = (k) => !shared.wideMQ.matches || besideMax(k) >= BESIDE_MIN;
  function setBesideW(k, w, max = besideMax(k)) {
    const width = Math.round(Math.max(BESIDE_MIN, Math.min(w, max)));
    document.documentElement.style.setProperty("--" + k + "-w", width + "px");
    return width;
  }
  // The sidebar's edge drags wider or narrower (not on a phone, where the
  // sidebar is the whole screen); a double-click puts it back.
  const SIDE_MIN = 220, SIDE_MAX = 520;
  const sideMax = () => {
    return Math.max(SIDE_MIN, Math.min(SIDE_MAX, innerWidth - MAIN_MIN - besideW()));
  };
  function setSideW(w, max = sideMax()) {
    const root = document.documentElement.style;
    if (!w) return root.removeProperty("--side-w");
    root.setProperty("--side-w", Math.round(Math.max(SIDE_MIN, Math.min(w, max))) + "px");
  }
  const appLayout = (0, shared.$)("#app"), side = (0, shared.$)(".side");
  setSideW(shared.store.get("sideW", 0));
  addEventListener("resize", () => setSideW(shared.store.get("sideW", 0)));
  let sideDragW = 0;
  dragGrip((0, shared.$)("#side-grip"), {
    onStart: () => (0, shared.narrow)() ? null : sideMax(),
    onMove: (x, max) => { sideDragW = Math.round(Math.max(SIDE_MIN, Math.min(x, max))); setSideW(sideDragW, max); },
    onEnd: () => { shared.store.set("sideW", sideDragW); (0, shared.fitTerm)(); },
  });
  (0, shared.$)("#side-grip").addEventListener("dblclick", () => { shared.store.set("sideW", 0); setSideW(0); (0, shared.fitTerm)(); });

  const sidebarToggle = (0, shared.$)(".sidebar-toggle");
  function fitExpandedSidebar() {
    // Restore the saved width first, then leave room for the open panels.
    setSideW(shared.store.get("sideW", 0), SIDE_MAX);
    const file = panelW("file");
    let run = panelW("run");
    if (file && run && innerWidth < SIDE_MIN + MAIN_MIN + 2 * BESIDE_MIN) {
      (0, shared.dismissRun)();
      // If dismissal goes through history.back(), clear the column now.
      (0, shared.closeRun)();
      run = 0;
    }
    const panelMin = (file ? BESIDE_MIN : 0) + (run ? BESIDE_MIN : 0);
    const maxSide = innerWidth - MAIN_MIN - panelMin;
    if (side.offsetWidth > maxSide) setSideW(side.offsetWidth, maxSide);
    if (file) setBesideW("file", file, innerWidth - side.offsetWidth - MAIN_MIN - (run ? BESIDE_MIN : 0));
    if (run) setBesideW("run", run);
  }
  function setSidebarCollapsed(collapsed) {
    appLayout.classList.toggle("sidebar-collapsed", collapsed);
    sidebarToggle.setAttribute("aria-expanded", String(!collapsed));
    sidebarToggle.title = collapsed ? (globalThis.DuomuI18n?.t("side.expandList") ?? "展开会话列表") : (globalThis.DuomuI18n?.t("side.collapseList") ?? "收起会话列表");
    sidebarToggle.setAttribute("aria-label", sidebarToggle.title);
  }
  sidebarToggle.innerHTML = (0, shared.ico)("panel-left");
  setSidebarCollapsed(shared.store.get("sidebarCollapsed", false) === true);
  globalThis.DuomuI18n?.onChange?.(() => setSidebarCollapsed(appLayout.classList.contains("sidebar-collapsed")));
  sidebarToggle.addEventListener("click", () => {
    const collapsed = !appLayout.classList.contains("sidebar-collapsed");
    appLayout.classList.add("sidebar-toggling");
    setSidebarCollapsed(collapsed);
    if (!collapsed && shared.wideMQ.matches) fitExpandedSidebar();
    // Commit the new columns before restoring transitions for the panels.
    appLayout.offsetWidth;
    appLayout.classList.remove("sidebar-toggling");
    shared.store.set("sidebarCollapsed", collapsed);
  });

});
