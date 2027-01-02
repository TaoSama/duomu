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
    get patchSessionGroups() { return patchSessionGroups; },
    get renderTypedSearch() { return renderTypedSearch; },
    get flipGroup() { return flipGroup; },
    get sideHashSig() { return sideHashSig; },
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
  const SIDE_ROW_CACHE_MAX = 600;
  const sideRowCache = new Map();
  const sideHTMLSigCache = new Map();
  function sideHashSig(s) {
    const str = String(s || "");
    const cached = sideHTMLSigCache.get(str);
    if (cached !== undefined) return cached;
    let h1 = 0x811c9dc5, h2 = 5381;
    for (let i = 0; i < str.length; i++) {
      const c = str.charCodeAt(i);
      h1 = Math.imul(h1 ^ c, 0x01000193);
      h2 = (Math.imul(h2, 33) ^ c) | 0;
    }
    return str.length.toString(36) + ":" + (h1 >>> 0).toString(36) + ":" + (h2 >>> 0).toString(36);
  }
  function gitSigOf(git) {
    if (!git) return "";
    let s = `${git.branch || ""}|${git.detached || ""}|${git.worktree || ""}|${git.main_worktree ? 1 : 0}|${git.ahead || 0}|${git.behind || 0}|${git.dirty ? 1 : 0}|${git.conflicts ? 1 : 0}|${git.pr_url || ""}|${git.pr_number || ""}|${git.pr_state || ""}`;
    if (Array.isArray(git.prs) && git.prs.length) {
      for (const p of git.prs) {
        const ci = p?.ci;
        const ciSig = ci ? `${ci.state || ""}/${ci.failed ?? ""}/${ci.passed ?? ""}/${ci.total ?? ""}/${ci.stale ? 1 : 0}` : "";
        s += `;${p?.number || ""}:${p?.state || ""}:${p?.url || ""}:${p?.title || ""}:${p?.draft ? 1 : 0}:${p?.additions ?? ""}:${p?.deletions ?? ""}:${ciSig}`;
      }
    }
    return s;
  }
  function sideSessionHTML(row, { id, key, pinned, archived, href, attrs, active, canPin, tree, statusUnread = false, nameHTML, subHTML, unread = false }) {
    const query = shared.sideQuery?.trim() || "";
    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    let cacheKey = "";
    if (!tree && id) {
      cacheKey = `${lang}\0${query}\0${id}\0${key || ""}\0${pinned ? 1 : 0}${archived ? 1 : 0}${active ? 1 : 0}${canPin === false ? 0 : 1}${statusUnread ? 1 : 0}${unread ? 1 : 0}\0${href || ""}\0${attrs || ""}\0${nameHTML ?? ""}\0${subHTML ?? ""}\0${row.name || ""}\0${row.sub || ""}\0${row.subTime || ""}\0${row.glyph || ""}\0${row.dot || ""}\0${row.owned ? 1 : 0}${row.ended ? 1 : 0}${row.scheduled ? 1 : 0}\0${row.navIcon || ""}\0${gitSigOf(row.git)}`;
      const hit = sideRowCache.get(id);
      if (hit && hit.key === cacheKey) return hit.html;
    }
    const acts = rowActsHTML(id, key, pinned, archived, canPin, unread);
    // While searching, every row re-renders with its matched slices marked.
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
    const html = `<li class="${classes}">${item}${git}${acts}</li>`;
    if (cacheKey) {
      const sig = sideHashSig(html);
      if (sideRowCache.size >= SIDE_ROW_CACHE_MAX) sideRowCache.clear();
      if (sideHTMLSigCache.size >= SIDE_ROW_CACHE_MAX) sideHTMLSigCache.clear();
      sideRowCache.set(id, { key: cacheKey, html, sig });
      sideHTMLSigCache.set(html, sig);
    }
    return html;
  }
  function panePresentation(v, { includeMachine = true, workerByPane = null } = {}) {
    const where = includeMachine && (shared.state.machines || []).length > 1 ? machineName(v.machine) + " · " : "";
    const named = v.is_agent && !(0, shared.isLocalRouter)(v) && (!(0, shared.isWorker)(v.name) || (0, shared.byTopic)()) && v.name && !(0, shared.autoName)(v.name) && v.topic && v.topic !== v.name ? v.name + " · " : "";
    const sub = (0, shared.isLocalRouter)(v) ? (globalThis.DuomuI18n?.t("side.duomuBlocked") ?? "Duomu 停在一个对话框上")
      // In a linked worktree the badges name the checkout instead of its directory.
      : v.is_agent && v.git?.worktree && !v.git.main_worktree ? `${named}${shared.KIND_LABEL[v.kind] || v.kind}${where ? " · " + where.slice(0, -3) : ""}`
      : v.is_agent ? `${named}${shared.KIND_LABEL[v.kind] || v.kind} · ${where}${(0, shared.base)((0, shared.tilde)(v.work_dir || v.cwd))}` : where + (0, shared.tilde)(v.cwd);
    const name = v.is_agent ? (0, shared.title)(v) : (0, shared.termName)(v);
    const owned = isDuomuOwned(v) && !(0, shared.isLocalRouter)(v);
    const worker = v.is_agent
      ? (workerByPane ? workerByPane.get(v.pane_id) : shared.sup.workers.find((w) => (0, shared.workerOwnsPane)(w, v)))
      : null;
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

  const enShortDate = (() => {
    let fmt, fmtTz = "";
    return (d) => {
      if (isNaN(d)) return "Invalid Date";
      const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
      if (!fmt || fmtTz !== tz) {
        fmtTz = tz;
        fmt = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" });
      }
      return fmt.format(d);
    };
  })();
  // "09:00", "明天 09:00", "11月24日 09:00".
  function whenShort(at) {
    const d = new Date(at), hm = d.toTimeString().slice(0, 5);
    const days = Math.round((new Date(d).setHours(0, 0, 0, 0) - new Date().setHours(0, 0, 0, 0)) / 864e5);
    if (days === 0) return hm;
    if (days === 1) return globalThis.DuomuI18n?.t("side.tomorrowTime", { hm }) ?? ("明天 " + hm);
    if (globalThis.DuomuI18n?.isEn?.()) return enShortDate(d) + " " + hm;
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
    (0, shared.$)("#nav-prefs").classList.toggle("active", shared.view === "settings");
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

  const SIDE_FOCUS_ATTRS = [["data-row-act", "data-row"], "data-row", "data-rowmenu", "data-lifecycle-more", "data-proj-add", "data-proj-more", "data-proj-pin", "data-proj-archive", "data-leader-tree"];

  function migrateSessionPrOpen(oldLi, newLi) {
    const oldPr = oldLi?.querySelector?.("details.session-prs[open]");
    if (!oldPr) return;
    const newPr = newLi?.querySelector?.("details.session-prs");
    if (newPr) newPr.open = true;
  }

  function directChildrenByTag(parent, tag) {
    const out = [];
    for (const child of parent.children) {
      if (child.tagName === tag) out.push(child);
    }
    return out;
  }

  function stampListRows(ul, items) {
    if (!ul || !items) return;
    const kids = ul.children;
    for (let i = 0; i < items.length && i < kids.length; i++) {
      kids[i]._rowKey = items[i].key;
      kids[i]._rowSig = items[i].sig;
    }
  }

  function stampGroupNode(el, d) {
    if (!el || !d) return;
    el._groupSig = d.sig;
    el._summarySig = d.summarySig;
    el._archiveSig = d.archiveActionHTML;
    el._listSig = d.listClass ? d.listSig : "";
    el._derivedSig = d.derived ? d.derived.sig : "";
    el._projectsSig = d.projects ? d.projects.map((p) => p.fold + ":" + p.sig).join("\0") : "";
    for (const child of el.children) {
      if (child.tagName === "UL" && d.listItems) stampListRows(child, d.listItems);
      else if (child.tagName === "DETAILS" && child.classList.contains("derived-group") && d.derived) {
        child._summarySig = d.derived.summaryHTML;
        child._listSig = d.derived.listSig;
        child._drawnOpen = d.derived.open;
        const ul = directChildrenByTag(child, "UL")[0];
        if (ul) stampListRows(ul, d.derived.items);
      }
    }
    if (d.projects?.length) {
      const nested = [...el.children].filter((c) => c.tagName === "DETAILS" && c.classList.contains("group"));
      for (let i = 0; i < d.projects.length && i < nested.length; i++) {
        stampGroupNode(nested[i], d.projects[i]);
      }
    }
  }

  // A typed query replaces most of a long list. The part on screen is drawn at
  // once and complete; what is below it keeps its old rows for one more frame.
  // `room` counts down the pixels still to fill, by the least a row can take.
  const ROW_MIN = 48, LINE_MIN = 20;
  const whole = () => ({ left: Infinity });
  const fits = (room, items) => {
    let n = 0;
    for (; n < items.length && room.left > 0; n++) room.left -= items[n].key.startsWith("row:") ? ROW_MIN : LINE_MIN;
    return n;
  };
  // Puts the wanted nodes first, in order, and drops what stood between them.
  function placeFirst(parent, nodes, cursor, wanted) {
    for (const node of nodes) {
      while (cursor && cursor !== node && !wanted.has(cursor)) {
        const next = cursor.nextSibling;
        cursor.remove();
        cursor = next;
      }
      if (cursor === node) cursor = cursor.nextSibling;
      else parent.insertBefore(node, cursor);
    }
  }

  // False when only the rows that fit were drawn.
  function patchRowList(ul, all, doc, room = whole()) {
    const count = fits(room, all), items = count < all.length ? all.slice(0, count) : all;
    const previous = new Map();
    for (const li of ul.children) {
      const k = li._rowKey;
      if (k) previous.set(k, li);
    }
    const kept = new Set();
    const dirty = [];
    const dirtyIdx = [];
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      const existing = previous.get(item.key);
      if (existing && existing._rowSig === item.sig) {
        kept.add(existing);
      } else {
        dirty.push(item);
        dirtyIdx.push(i);
      }
    }
    let freshByIdx = null;
    if (dirty.length) {
      const tpl = doc.createElement("template");
      tpl.innerHTML = dirty.map((it) => it.html).join("");
      const parsed = [...tpl.content.children];
      if (parsed.length !== dirty.length) {
        ul.innerHTML = all.map((it) => it.html).join("");
        stampListRows(ul, all);
        return true;
      }
      freshByIdx = new Map();
      for (let d = 0; d < dirty.length; d++) {
        const fresh = parsed[d];
        fresh._rowKey = dirty[d].key;
        fresh._rowSig = dirty[d].sig;
        const existing = previous.get(dirty[d].key);
        if (existing) migrateSessionPrOpen(existing, fresh);
        freshByIdx.set(dirtyIdx[d], fresh);
      }
    }
    if (items !== all) {
      const later = all.slice(count).map((item) => previous.get(item.key));
      placeFirst(ul, items.map((item, i) => freshByIdx?.get(i) || previous.get(item.key)), ul.firstElementChild, new Set([...kept, ...later]));
      return false;
    }
    for (const li of [...ul.children]) {
      if (!kept.has(li)) li.remove();
    }
    let cursor = ul.firstChild;
    for (let i = 0; i < items.length; i++) {
      const item = items[i];
      const existing = previous.get(item.key);
      if (kept.has(existing)) {
        if (existing !== cursor) ul.insertBefore(existing, cursor);
        cursor = existing.nextSibling;
      } else {
        const fresh = freshByIdx.get(i);
        ul.insertBefore(fresh, cursor);
      }
    }
    return true;
  }

  // Clears what says a group is up to date, for one that is not all drawn.
  function markPartial(el) {
    el._groupSig = el._listSig = el._projectsSig = null;
    return false;
  }

  function patchGroupNode(el, d, doc, room = whole()) {
    room.left -= LINE_MIN;
    if (el.className !== d.cls) el.className = d.cls;
    if (el.dataset.dflt !== d.dflt) el.dataset.dflt = d.dflt;
    if (el.open !== d.open) el.open = d.open;
    if (d.offline) {
      if (el.dataset.machineOffline !== d.offline) el.dataset.machineOffline = d.offline;
    } else if (el.hasAttribute("data-machine-offline")) {
      el.removeAttribute("data-machine-offline");
    }

    let summary = null, archiveBtn = null, ul = null, derivedEl = null;
    for (const child of el.children) {
      if (!summary && child.tagName === "SUMMARY") summary = child;
      else if (!archiveBtn && child.tagName === "BUTTON" && child.classList.contains("archive-delete-action")) archiveBtn = child;
      else if (!ul && child.tagName === "UL") ul = child;
      else if (!derivedEl && child.tagName === "DETAILS" && child.classList.contains("derived-group")) derivedEl = child;
    }
    if (summary && el._summarySig !== d.summarySig) {
      if (d.summaryTitle) {
        if (summary.title !== d.summaryTitle) summary.title = d.summaryTitle;
      } else if (summary.hasAttribute("title")) {
        summary.removeAttribute("title");
      }
      summary.innerHTML = d.summaryHTML;
      el._summarySig = d.summarySig;
    }
    if (el._archiveSig !== d.archiveActionHTML) {
      if (!d.archiveActionHTML) {
        archiveBtn?.remove();
        archiveBtn = null;
      } else {
        const tpl = doc.createElement("template");
        tpl.innerHTML = d.archiveActionHTML;
        const freshBtn = tpl.content.firstElementChild;
        if (archiveBtn) archiveBtn.replaceWith(freshBtn);
        else if (summary) summary.after(freshBtn);
        else el.prepend(freshBtn);
        archiveBtn = freshBtn;
      }
      el._archiveSig = d.archiveActionHTML;
    }
    const wantListSig = d.listClass ? d.listSig : "";
    if (!d.listClass) {
      if (ul) { ul.remove(); ul = null; }
      el._listSig = "";
    } else if (el._listSig !== wantListSig || !ul) {
      if (!ul) {
        ul = doc.createElement("ul");
        ul.className = d.listClass;
        const after = archiveBtn || summary;
        if (after) after.after(ul);
        else el.append(ul);
      } else if (ul.className !== d.listClass) {
        ul.className = d.listClass;
      }
      if (!patchRowList(ul, d.listItems, doc, d.open ? room : undefined)) return markPartial(el);
      el._listSig = wantListSig;
    } else if (d.open) {
      fits(room, d.listItems);
    }
    const wantDerivedSig = d.derived ? d.derived.sig : "";
    if (!d.derived) {
      if (derivedEl) { derivedEl.remove(); derivedEl = null; }
      el._derivedSig = "";
    } else if (el._derivedSig !== wantDerivedSig || !derivedEl) {
      if (derivedEl && derivedEl.dataset.derived === d.derived.key) {
        if (derivedEl.open !== d.derived.open) derivedEl.open = d.derived.open;
        derivedEl._drawnOpen = d.derived.open;
        const dSum = directChildrenByTag(derivedEl, "SUMMARY")[0];
        if (dSum && derivedEl._summarySig !== d.derived.summaryHTML) {
          dSum.innerHTML = d.derived.summaryHTML;
          derivedEl._summarySig = d.derived.summaryHTML;
        }
        const dUl = directChildrenByTag(derivedEl, "UL")[0];
        if (dUl && derivedEl._listSig !== d.derived.listSig) {
          patchRowList(dUl, d.derived.items, doc);
          derivedEl._listSig = d.derived.listSig;
        }
      } else {
        const tpl = doc.createElement("template");
        tpl.innerHTML = d.derived.html();
        const freshDerived = tpl.content.firstElementChild;
        if (freshDerived) {
          freshDerived._summarySig = d.derived.summaryHTML;
          freshDerived._listSig = d.derived.listSig;
          freshDerived._drawnOpen = d.derived.open;
          const dUl = directChildrenByTag(freshDerived, "UL")[0];
          if (dUl) stampListRows(dUl, d.derived.items);
          if (derivedEl) derivedEl.replaceWith(freshDerived);
          else el.append(freshDerived);
          derivedEl = freshDerived;
        }
      }
      el._derivedSig = wantDerivedSig;
    }
    const wantProjectsSig = d.projects ? d.projects.map((p) => p.fold + ":" + p.sig).join("\0") : "";
    if (el._projectsSig !== wantProjectsSig) {
      if (!patchGroupChildren(el, d.projects || [], doc, { nested: true, room })) return markPartial(el);
      el._projectsSig = wantProjectsSig;
    }
    el._groupSig = d.sig;
    return true;
  }

  function patchGroupChildren(parent, descriptors, doc, { nested = false, room = whole() } = {}) {
    const prevByFold = new Map();
    for (const child of parent.children) {
      if (child.tagName === "DETAILS" && child.classList.contains("group") && child.dataset?.fold) {
        prevByFold.set(child.dataset.fold, child);
      }
    }
    const kept = new Set();
    const resolved = [];
    let complete = true;
    for (let i = 0; i < descriptors.length; i++) {
      const d = descriptors[i];
      if (room.left <= 0) { complete = false; break; }
      const existing = prevByFold.get(d.fold);
      if (existing) {
        kept.add(existing);
        if (existing._groupSig !== d.sig) complete = patchGroupNode(existing, d, doc, room);
        else useRoom(room, d);
        resolved[i] = existing;
      } else {
        const tpl = doc.createElement("template");
        tpl.innerHTML = d.html();
        const fresh = tpl.content.firstElementChild;
        if (fresh) stampGroupNode(fresh, d);
        useRoom(room, d);
        resolved[i] = fresh;
      }
    }
    const isGroup = (child) => child.tagName === "DETAILS" && child.classList.contains("group");
    if (!complete) {
      const later = descriptors.slice(resolved.length).map((d) => prevByFold.get(d.fold));
      placeFirst(parent, resolved.filter(Boolean), [...parent.children].find((child) => !nested || isGroup(child)) || null, new Set([...kept, ...later]));
      return false;
    }
    for (const child of [...parent.children]) {
      if (nested) {
        if (isGroup(child) && !kept.has(child)) child.remove();
      } else if (!kept.has(child)) {
        child.remove();
      }
    }
    let cursor = nested ? null : parent.firstChild;
    if (nested) {
      // Nested pinned projects sit after summary / archive button / list.
      for (const child of parent.children) {
        if (isGroup(child)) { cursor = child; break; }
      }
    }
    for (let i = 0; i < resolved.length; i++) {
      const node = resolved[i];
      if (!node) continue;
      if (node !== cursor) parent.insertBefore(node, cursor);
      cursor = node.nextSibling;
    }
    return true;
  }

  function useRoom(room, d) {
    room.left -= LINE_MIN;
    if (!d.open) return;
    fits(room, d.listItems);
    for (const project of d.projects || []) useRoom(room, project);
  }

  // After typing in the search box: what shows first, then, once the typing
  // pauses, the rest in short pieces, so that no key waits for more than one.
  // Scrolling needs all of it at once. Until the end the list keeps its height,
  // so the scrollbar moves once.
  const PAUSE_MS = 200, PIECE_MS = 5;
  let rest = null, typed = false;
  function renderTypedSearch() {
    typed = true;
    try { (0, shared.renderSessions)(); } finally { typed = false; }
  }
  function patchSessionGroups(box, descriptors) {
    if (typed) patchShownGroups(box, descriptors); else patchGroups(box, descriptors);
  }
  function patchShownGroups(box, descriptors) {
    const view = box.closest(".side-scroll");
    const left = view.getBoundingClientRect().bottom - box.getBoundingClientRect().top;
    // Multi-select acts on the rows that are in the list.
    if (view.scrollTop || document.hidden || left <= 0 || view.closest(".selecting")) { patchGroups(box, descriptors); return; }
    // One pixel to scroll at least, so that a swipe or the wheel gets hold of it.
    const was = rest?.was ?? Math.max(box.offsetHeight, left - parseFloat(getComputedStyle(view).paddingBottom) + 1), height = Math.max(was, left);
    if (patchGroups(box, descriptors, { left })) return;
    box.style.cssText = `height: ${height}px; margin-bottom: ${was - height}px; overflow-y: clip`;
    const mine = rest = { box, view, descriptors, was, step: left, left };
    view.addEventListener("scroll", drawAllRest, { once: true });
    requestAnimationFrame(() => setTimeout(drawRest, PAUSE_MS, mine));
  }
  function drawRest(mine) {
    if (mine !== rest) return;
    const until = performance.now() + PIECE_MS;
    do {
      mine.left += mine.step;
      if (patchGroupChildren(mine.box, mine.descriptors, mine.box.ownerDocument, { room: { left: mine.left } })) { drawAllRest(); return; }
    } while (performance.now() < until);
    setTimeout(drawRest, 0, mine);
  }
  function drawAllRest() {
    if (!rest) return;
    const { box, view, descriptors } = rest, top = view.scrollTop;
    patchGroups(box, descriptors);
    if (view.scrollTop !== top) view.scrollTop = top;
  }

  // False when only the groups that fit in `room` were drawn.
  function patchGroups(box, descriptors, room = undefined) {
    if (rest) {
      rest.view.removeEventListener("scroll", drawAllRest);
      rest = null;
      box.style.cssText = "";
    }
    const doc = box.ownerDocument;
    if (!doc) {
      box.innerHTML = descriptors.map((d) => d.html()).join("");
      return true;
    }
    const isEmpty = descriptors.length === 1 && descriptors[0].kind === "empty";
    if (isEmpty) {
      if (box._emptySig === descriptors[0].sig) return true;
      box._emptySig = descriptors[0].sig;
      box._groupsSig = "";
      box.innerHTML = descriptors[0].html();
      return true;
    }
    box._emptySig = "";
    const topSig = descriptors.map((d) => d.fold + ":" + d.sig).join("\0");
    if (box._groupsSig === topSig) return true;
    if (!box.childElementCount || !box.firstElementChild?.classList?.contains("group")) {
      box.innerHTML = descriptors.map((d) => d.html()).join("");
      const kids = box.children;
      for (let i = 0; i < descriptors.length && i < kids.length; i++) {
        stampGroupNode(kids[i], descriptors[i]);
      }
      box._groupsSig = topSig;
      return true;
    }
    const active = doc.activeElement;
    const restore = active && box.contains?.(active)
      ? globalThis.duomuViewState?.captureViewState(box, { focusAttrs: SIDE_FOCUS_ATTRS })
      : null;
    const complete = patchGroupChildren(box, descriptors, doc, { nested: false, room });
    box._groupsSig = complete ? topSig : null;
    if (restore && (!doc.activeElement || !box.contains?.(doc.activeElement))) restore();
    return complete;
  }

  // Folds or unfolds one group whose content is the same either way. The next
  // full render compares it again, not with what was drawn before the flip.
  function flipGroup(det) {
    drawAllRest();
    det.open = !det.open;
    const box = det.closest("#side-groups");
    for (let el = det; el !== box; el = el.parentElement) el._groupSig = el._projectsSig = null;
    box._groupsSig = null;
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
      } else if (next && current) {
        migrateSessionPrOpen(current, next);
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
    if (typeof shared.onConnUpdateStateFrame === "function") shared.onConnUpdateStateFrame();

    const waiting = shared.localState === shared.initialPaneState;
    const connSum = !waiting && multi && typeof shared.getFleetConnSummary === "function" ? shared.getFleetConnSummary() : null;
    const online = connSum ? connSum.activeTotal : machines.filter((m) => m.local ? shared.state.ok : m.online).length;
    const connEl = (0, shared.$)("#conn");
    const wantConn = waiting ? "conn" : connSum?.hasTransit ? "conn attn" : "conn " + (online ? "on" : "off");
    if (connEl && connEl.className !== wantConn) connEl.className = wantConn;
    const statusText = waiting ? (globalThis.DuomuI18n?.t("side.syncing") ?? "正在同步电脑…") : !online ? (globalThis.DuomuI18n?.t("side.herdrDown") ?? "herdr 不可用") : connSum ? connSum.footerFullText : multi ? (globalThis.DuomuI18n?.t("side.onlineComputers", { online, total: machines.length }) ?? `${online}/${machines.length} 台电脑在线`) : (globalThis.DuomuI18n?.t("side.agentCount", { n: shared.state.agents.length }) ?? `${shared.state.agents.length} 个 agent`);
    const status = (0, shared.$)("#herdr-status"), statusShort = (0, shared.$)("#herdr-status-short");
    const devicesLink = (0, shared.$)("#nav-devices");
    const writeFootStatus = (el, text, parts) => {
      if (!el) return;
      if (parts && parts.transit) {
        const html = `${(0, shared.esc)(parts.prefix)}<span class="foot-transit-part">${(0, shared.esc)(parts.transit)}</span>`;
        if (el.innerHTML !== html) el.innerHTML = html;
      } else if (el.textContent !== text || el.querySelector?.(".foot-transit-part")) {
        el.textContent = text;
      }
    };
    writeFootStatus(status, statusText, connSum?.isSplit ? connSum.footerFullParts : null);
    const wantShort = connSum && online ? connSum.footerShortText : multi && online ? (globalThis.DuomuI18n?.t("side.onlineShort", { online, total: machines.length }) ?? `${online}/${machines.length} 在线`) : statusText;
    writeFootStatus(statusShort, wantShort, connSum?.isSplit && online ? connSum.footerShortParts : null);
    const wantDevTitle = !shared.state.ok && shared.state.error ? shared.state.error : "";
    if (devicesLink && devicesLink.title !== wantDevTitle) devicesLink.title = wantDevTitle;
    if (devicesLink && typeof devicesLink.classList?.toggle === "function") {
      devicesLink.classList.toggle("is-attn", !!connSum?.hasTransit);
      devicesLink.classList.toggle("is-split", !!connSum?.isSplit);
    }
    if (typeof shared.syncHaFooterStatus === "function") shared.syncHaFooterStatus();
    if (typeof shared.syncFoldFooterPill === "function") shared.syncFoldFooterPill();
    if (typeof shared.renderHaPopover === "function") shared.renderHaPopover();
    const baseDocTitle = globalThis.__duomuDemo
      ? (globalThis.DuomuI18n?.t("demo.title", null, "Duomu 演示") ?? "Duomu 演示")
      : (globalThis.DuomuI18n?.t("app.title", null, "Duomu") ?? "Duomu");
    const wantDocTitle = blocked.length ? `(${blocked.length}) ${baseDocTitle}` : baseDocTitle;
    if (shared.view !== "file" && shared.view !== "wb" && !shared.hostedPage && document.title !== wantDocTitle) document.title = wantDocTitle;

    const r = shared.sup.router || {};
    const active = shared.sup.workers.filter((w) => !w.ended);
    const navSub = (0, shared.$)("#nav-duomu-sub");
    const routerSub = r.startup_cancelled && !r.alive
      ? (globalThis.DuomuI18n?.t("collie.startupCancelled") ?? "已暂停启动")
      : (0, shared.duomuStatus)(r.status, shared.quietRouterBackground(r));
    const wantNavSub = [routerSub, (0, shared.activeWorkerSummary)(active)].filter(Boolean).join(" · ");
    if (navSub && navSub.textContent !== wantNavSub) navSub.textContent = wantNavSub;
    // The next time Duomu set itself to look again, under 自动化 where its
    // timers are: "明天 09:00 再看：复查 paper_df…".
    const f = shared.sup.follow;
    const autoSub = (0, shared.$)("#nav-auto-sub");
    if (autoSub) {
      const wantAutoText = f?.next ? (globalThis.DuomuI18n?.t("side.followNext", { when: whenShort(f.next), text: f.next_text || "" }) ?? `${whenShort(f.next)} 再看：${f.next_text || ""}`) : (globalThis.DuomuI18n?.t("side.autoSub") ?? "收件箱 · 定时 · 接入");
      const wantAutoTitle = f?.next ? (globalThis.DuomuI18n?.t("side.followTitle", { text: f.next_text || "" }) ?? `Duomu 设的下一次跟进：${f.next_text || ""}（点开看进行中的任务）`) : "";
      if (autoSub.textContent !== wantAutoText) autoSub.textContent = wantAutoText;
      if (autoSub.title !== wantAutoTitle) autoSub.title = wantAutoTitle;
      const wantFollow = !!f?.next;
      if (typeof autoSub.classList?.contains !== "function" || autoSub.classList.contains("follow") !== wantFollow) autoSub.classList.toggle("follow", wantFollow);
    }
    const navDot = (0, shared.$)("#nav-duomu-dot");
    const wantDot = "dot " + (r.startup_cancelled && !r.alive ? "asleep" : (0, shared.duomuDot)(r.status));
    if (navDot && navDot.className !== wantDot) navDot.className = wantDot;
    const pend = (0, shared.activePending)();
    const pendCount = pend.length;
    const queuedCount = (0, shared.routerQueued)();
    const np = (0, shared.$)("#nav-pending");
    if (np) {
      const wantHidden = pendCount === 0;
      const wantText = formatNavBadgeCount(pendCount);
      const wantTitle = pendCount ? pendingBadgeTitle(pendCount) : "";
      if (np.hidden !== wantHidden) np.hidden = wantHidden;
      if (np.textContent !== wantText) np.textContent = wantText;
      if (np.title !== wantTitle) np.title = wantTitle;
      if (pendCount) {
        if (typeof np.getAttribute !== "function" || np.getAttribute("aria-label") !== wantTitle) np.setAttribute("aria-label", wantTitle);
      } else if (typeof np.hasAttribute !== "function" || np.hasAttribute("aria-label")) {
        np.removeAttribute("aria-label");
      }
    }
    const nq = (0, shared.$)("#nav-queue");
    if (nq) {
      const wantHidden = queuedCount === 0;
      const wantText = formatNavBadgeCount(queuedCount);
      const wantTitle = queuedCount ? queuedBadgeTitle(queuedCount) : "";
      if (nq.hidden !== wantHidden) nq.hidden = wantHidden;
      if (nq.textContent !== wantText) nq.textContent = wantText;
      if (nq.title !== wantTitle) nq.title = wantTitle;
      if (queuedCount) {
        if (typeof nq.getAttribute !== "function" || nq.getAttribute("aria-label") !== wantTitle) nq.setAttribute("aria-label", wantTitle);
      } else if (typeof nq.hasAttribute !== "function" || nq.hasAttribute("aria-label")) {
        nq.removeAttribute("aria-label");
      }
    }
    navBadgeState.pending = pendCount;
    navBadgeState.queued = queuedCount;
    renderNavDuomuTip();
    syncNavActive();
    (0, shared.renderSessions)();
    if (typeof shared.updateMobileBadges === "function") shared.updateMobileBadges();
    if (typeof shared.syncDockBadge === "function") shared.syncDockBadge();
    if (typeof shared.layOutClosedDrawer === "function") shared.layOutClosedDrawer();
  }

  // A column edge dragged with mouse, finger or pen. On unfolded screens,
  // wait for horizontal intent before capturing a touch and resizing.
  const GRIP_SLOP = 8, DOUBLE_TAP_MS = 300, DOUBLE_TAP_RADIUS = 12;
  function dragGrip(grip, { onStart, onMove, onEnd, onCancel, onDoubleTap }) {
    let lastTap = null;
    grip.addEventListener("pointerdown", (e) => {
      if (e.button !== 0 || !e.isPrimary || grip.classList.contains("on")) return;
      const bounds = onStart();
      if (bounds === null) return;
      const touch = bounds.compact && e.pointerType === "touch";
      const controller = new AbortController(), { signal } = controller;
      let axis = "", scroller, lastY = e.clientY, x, raf = 0, moved = false;
      function lock() {
        axis = "x";
        grip.setPointerCapture(e.pointerId);
        document.body.classList.add("dragging"); grip.classList.add("on");
      }
      if (!touch) { e.preventDefault(); lock(); }
      const apply = () => { raf = 0; moved = true; onMove(x, bounds); };
      function move(ev) {
        if (ev.pointerId !== e.pointerId) return;
        const dx = ev.clientX - e.clientX, dy = ev.clientY - e.clientY;
        if (!axis) {
          if (Math.max(Math.abs(dx), Math.abs(dy)) < GRIP_SLOP) return;
          lastTap = null;
          if (Math.abs(dx) > Math.abs(dy)) lock();
          else {
            axis = "y";
            // The grip is a sibling of both panes. Scroll the pane underneath.
            scroller = document.elementsFromPoint(e.clientX, e.clientY).find(el =>
              el.scrollHeight > el.clientHeight && /auto|scroll/.test(getComputedStyle(el).overflowY));
          }
        }
        if (axis === "y") {
          if (scroller) scroller.scrollTop += lastY - ev.clientY;
          lastY = ev.clientY;
          return;
        }
        x = bounds.compact ? bounds.width + dx : ev.clientX;
        raf ||= requestAnimationFrame(apply);
      }
      function finish(ev) {
        if (ev.pointerId != null && ev.pointerId !== e.pointerId) return;
        controller.abort();
        if (raf) cancelAnimationFrame(raf);
        const released = ev.type === "pointerup";
        if (!axis && released && onDoubleTap) {
          if (lastTap && ev.timeStamp - lastTap.timeStamp <= DOUBLE_TAP_MS &&
              Math.hypot(ev.clientX - lastTap.clientX, ev.clientY - lastTap.clientY) <= DOUBLE_TAP_RADIUS) {
            lastTap = null;
            onDoubleTap();
          } else lastTap = ev;
        } else lastTap = null;
        if (axis !== "x") return;
        try {
          if (!released && onCancel) onCancel(bounds);
          else if (x !== undefined) {
            if (raf) apply();
            onEnd(bounds);
          }
        } finally {
          document.body.classList.remove("dragging"); grip.classList.remove("on");
          if (grip.hasPointerCapture(e.pointerId)) grip.releasePointerCapture(e.pointerId);
          if (moved) shared.restoreOffscreen();
        }
      }
      grip.addEventListener("pointermove", move, { signal });
      for (const type of ["pointerup", "pointercancel", "lostpointercapture"]) {
        grip.addEventListener(type, finish, { signal });
      }
      if (onCancel) {
        window.addEventListener("resize", finish, { signal });
        window.addEventListener("blur", finish, { signal });
      }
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
    for (const el of [appLayout, (0, shared.$)(BESIDE[k])]) el?.style.setProperty("--" + k + "-w", width + "px");
    return width;
  }
  // The sidebar's edge drags wider or narrower (not on a phone, where the
  // sidebar is the whole screen); a double-click puts it back.
  const SIDE_MIN = 220, SIDE_MAX = 520;
  const sideMax = () => {
    return Math.max(SIDE_MIN, Math.min(SIDE_MAX, innerWidth - MAIN_MIN - besideW()));
  };
  function setSideW(w, max = sideMax()) {
    const val = w ? Math.round(Math.max(SIDE_MIN, Math.min(w, max))) + "px" : "";
    for (const el of [appLayout, (0, shared.$)("#task-panel")]) {
      if (!el) continue;
      if (val) el.style.setProperty("--side-set", val);
      else el.style.removeProperty("--side-set");
    }
  }
  const appLayout = (0, shared.$)("#app"), side = (0, shared.$)(".side");
  setSideW(shared.store.get("sideW", 0));
  addEventListener("resize", () => setSideW(shared.store.get("sideW", 0)));
  // Compact columns have their own CSS limits, including the safe area.
  const compactSide = () => !!getComputedStyle(appLayout).getPropertyValue("--compact-side-min");
  function setCompactSideW(w) {
    for (const el of [appLayout, (0, shared.$)("#task-panel")]) {
      if (!el) continue;
      if (w) el.style.setProperty("--compact-side-w", w + "px");
      else el.style.removeProperty("--compact-side-w");
    }
  }
  setCompactSideW(shared.store.get("compactSideW", 0));
  const sideGrip = (0, shared.$)("#side-grip");
  function restoreSideWidth({ compact }) {
    if (compact) setCompactSideW(shared.store.get("compactSideW", 0));
    else setSideW(shared.store.get("sideW", 0));
  }
  function resetSideWidth() {
    const compact = compactSide();
    shared.store.set(compact ? "compactSideW" : "sideW", 0);
    restoreSideWidth({ compact });
    (0, shared.fitTerm)();
  }
  dragGrip(sideGrip, {
    onStart: () => (0, shared.narrow)() ? null : { compact: compactSide(), width: side.offsetWidth, max: sideMax() },
    onMove: (x, { compact, max }) => compact ? setCompactSideW(Math.max(1, x)) : setSideW(Math.max(1, x), max),
    onCancel: restoreSideWidth,
    onDoubleTap: resetSideWidth,
    onEnd: ({ compact }) => {
      const width = side.offsetWidth;
      if (!width || compact !== compactSide() || (0, shared.narrow)()) return restoreSideWidth({ compact });
      if (compact) setCompactSideW(width);
      shared.store.set(compact ? "compactSideW" : "sideW", width);
      (0, shared.fitTerm)();
    },
  });
  sideGrip.addEventListener("dblclick", (e) => {
    if (!compactSide() || !e.sourceCapabilities?.firesTouchEvents) resetSideWidth();
  });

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
    const key = collapsed ? "side.expandList" : "side.collapseList";
    const label = globalThis.DuomuI18n?.t(key) ?? (collapsed ? "展开会话列表" : "收起会话列表");
    sidebarToggle.setAttribute("data-i18n-aria", key);
    sidebarToggle.setAttribute("data-i18n-tip", key);
    if (sidebarToggle.dataset) sidebarToggle.dataset.tip = label;
    else sidebarToggle.setAttribute?.("data-tip", label);
    sidebarToggle.removeAttribute?.("title");
    sidebarToggle.setAttribute("aria-label", label);
  }
  const coarsePointerMQ = typeof matchMedia === "function" ? matchMedia("(pointer: coarse)") : { matches: false };
  // Small touch tablets with a screen long edge of 1000 CSS px or less follow
  // the foldable rule too. The long edge is independent of rotation and window size.
  const COMPACT_SCREEN_MAX = 1000;
  const compactTouchScreen = () => coarsePointerMQ.matches &&
    Math.max(screen.width, screen.height) <= COMPACT_SCREEN_MAX;
  let temporarySidebar;
  let previousWidth = innerWidth;
  function syncSidebarCollapsed() {
    temporarySidebar = compactTouchScreen();
    const saved = temporarySidebar ? null : shared.store.get("sidebarCollapsed", null);
    setSidebarCollapsed(typeof saved === "boolean" ? saved : coarsePointerMQ.matches);
  }
  sidebarToggle.innerHTML = (0, shared.ico)("panel-left");
  syncSidebarCollapsed();
  coarsePointerMQ.addEventListener?.("change", syncSidebarCollapsed);
  addEventListener("resize", () => {
    const widthChanged = innerWidth !== previousWidth;
    previousWidth = innerWidth;
    if (temporarySidebar !== compactTouchScreen()) syncSidebarCollapsed();
    // Collapse on the outer screen before the next unfold can paint. Height
    // alone also changes with the keyboard and browser bars.
    else if (temporarySidebar && widthChanged && shared.narrow()) setSidebarCollapsed(true);
  });
  globalThis.DuomuI18n?.onChange?.(() => setSidebarCollapsed(appLayout.classList.contains("sidebar-collapsed")));
  sidebarToggle.addEventListener("click", () => {
    const collapsed = !appLayout.classList.contains("sidebar-collapsed");
    appLayout.classList.add("sidebar-toggling");
    setSidebarCollapsed(collapsed);
    if (!collapsed && shared.wideMQ.matches) fitExpandedSidebar();
    // Commit the new columns before restoring transitions for the panels.
    appLayout.offsetWidth;
    appLayout.classList.remove("sidebar-toggling");
    if (!temporarySidebar) shared.store.set("sidebarCollapsed", collapsed);
  });

});
