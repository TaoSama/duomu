(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const timeFormat = (d) => new Intl.DateTimeFormat(globalThis.DuomuI18n?.locale?.() || "zh-CN", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(d);
  const busyStatuses = new Set(["starting", "working", "waiting", "compacting"]);

  function dayStart(now, offset) {
    return new Date(now.getFullYear(), now.getMonth(), now.getDate() + offset);
  }

  function dateText(date) {
    if (globalThis.DuomuI18n?.isEn?.()) {
      return new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", weekday: "short" }).format(date);
    }
    const wd = new Intl.DateTimeFormat("zh-CN", { weekday: "short" }).format(date);
    return `${date.getMonth() + 1} 月 ${date.getDate()} 日 ${wd}`;
  }
  const shortDate = (date) => globalThis.DuomuI18n?.isEn?.()
    ? new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" }).format(date)
    : `${date.getMonth() + 1} 月 ${date.getDate()} 日`;

  const compact = (raw, max) => window.duomuWorkbenchText.line(raw, max);
  const { agendaItems, dayRows, outcomeItems } = window.duomuWorkbenchTodayData;

  function mount({ api, esc, ico, snapshot, arrange, completedTasks, loadCompletedTasks, openTaskFile }) {
    const { messagesPath } = window.duomuWorkbenchShell;
    let target = null, cfg = null, detail = "", day = 0, briefOpen = false, hideDone = true;
    let futureOpen = false, request = null, timerState = "loading", timers = [], lastHTML = "", clock = null;
    let dateRequest = null, dateAgenda = null;
    let files = [], filesRequest = null, filesState = "loading";
    let completionsFirst = false;
    function prepare(state = snapshot() || {}, timeline = true) {
      state = { ...state, pending: state.pending || [], entries: state.entries || [], workers: state.workers || [] };
      const now = new Date();
      return { state, now, items: agendaItems(state, state.timers || timers, now, timeline) };
    }

    function daysHTML(className) {
      const labels = [tx("common.yesterday", "昨天"), tx("common.today", "今天"), tx("common.tomorrow", "明天")];
      return `<nav class="${className}" aria-label="${esc(tx("wb.pickDateAria", "选择日期"))}">${labels.map((label, i) =>
        `<button type="button" data-wb-agenda-day="${i - 1}" aria-label="${esc(label)}" aria-pressed="${day === i - 1}">${label}</button>`
      ).join("")}</nav>`;
    }

    function rowHTML(row, longDate = false) {
      const tag = row.tag || (row.kind === "alert" ? tx("inbox.alertBadge", "告警") : "");
      const selected = row.id === detail;
      const suggestion = row.suggestion ? `<span class="wb-agenda-suggestion">${ico("sparkles")}<span>${esc(row.suggestion)}</span>
        <a class="wb-agenda-action" href="${esc(row.actionHref || row.href)}"${row.attrs || ""} aria-label="${esc(row.action + " " + row.title)}">${row.action}</a>
      </span>` : "";
      return `<div class="wb-agenda-row is-${row.kind}${selected ? " is-selected" : ""}">
        <time datetime="${row.date.toISOString()}">${longDate ? `${row.date.getMonth() + 1}/${row.date.getDate()}` : timeFormat(row.date)}</time>
        <span class="wb-agenda-rail" aria-hidden="true"></span>
        <div class="wb-agenda-row-body">
          <div class="wb-agenda-row-title">
            <a class="wb-agenda-row-link" href="${esc(row.href)}"${row.attrs || ""}${selected ? ' aria-current="true"' : ""}>${esc(row.title)}</a>
            ${tag ? `<span class="wb-agenda-tag">${esc(tag)}</span>` : ""}
          </div>
          <span class="wb-agenda-source">${esc(row.source)}</span>${suggestion}
        </div>
      </div>`;
    }

    function timelineHTML(rows, now) {
      const completed = rows.filter((row) => row.kind === "done").length;
      const visible = hideDone ? rows.filter((row) => row.kind !== "done") : rows;
      const cut = visible.findIndex((row) => row.date > now);
      const past = cut === -1 ? visible : visible.slice(0, cut);
      const future = cut === -1 ? [] : visible.slice(cut);
      const fold = hideDone && completed
        ? `<button type="button" class="wb-agenda-row is-done wb-agenda-fold" data-wb-agenda-done aria-expanded="false">
             <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-row-body">${tx("wb.completedFold", "已完成 {n} 条", { n: completed })}</span>
           </button>`
        : "";
      const marker = day === 0 ? `<div class="wb-agenda-now">
        <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-now-line">${tx("wb.nowMarker", "现在 {time}", { time: timeFormat(now) })}</span>
      </div>` : "";
      return `<section aria-labelledby="wb-agenda-timeline">
        <div class="wb-agenda-section"><h2 id="wb-agenda-timeline">${tx("wb.timelineTitle", "时间线")}</h2>
          ${completed ? `<button type="button" data-wb-agenda-done aria-expanded="${!hideDone}">${hideDone ? tx("wb.expandDone", "展开已完成") : tx("wb.collapseDone", "收起已完成")}</button>` : ""}
        </div>
        <div class="wb-agenda-timeline">${past.map((row) => rowHTML(row)).join("")}${fold}${marker}${future.map((row) => rowHTML(row)).join("")}</div>
        ${rows.length ? "" : `<p class="wb-agenda-empty">${tx("wb.emptyTimeline", "暂无这天的时间线条目")}</p>`}
      </section>`;
    }

    function activeCount(state) {
      return state.workers.filter((worker) => !worker.ended && busyStatuses.has(worker.status)).length;
    }

    function glanceData(state, pending) {
      const summaries = day === 0 && !detail ? state.moduleSummaries : null;
      const domain = arrange(cfg).map((group) => ({
        id: group.id, title: globalThis.DuomuI18n?.localizeWbGroupTitle?.(group) || group.title,
        rows: (Array.isArray(state.metrics?.[group.id]) ? state.metrics[group.id] : [])
          .filter((reading) => typeof reading?.label === "string" && (typeof reading.value === "string" || Number.isFinite(reading.value)))
          .map((reading) => ({
            title: compact(reading.label, 26), value: compact(String(reading.value), 30),
            href: /^#\//.test(reading.href || "") ? reading.href : "",
            linkKey: Object.hasOwn(window.duomuWorkbench.LINKS, reading.linkKey) ? reading.linkKey : "",
            tone: reading.tone,
          }))
          .filter((reading) => reading.title && reading.value),
        summaries: summaries ? group.modules.flatMap((module) => {
          const summary = summaries[module.id];
          return summary?.text ? [{ title: globalThis.DuomuI18n?.localizeWbModuleTitle?.(module) || module.title, value: summary.text, empty: summary.empty, summary: true }] : [];
        }) : [],
      })).filter((group) => group.rows.length || group.summaries.length);
      const counts = [
        { duomuKey: "pending", title: tx("wb.glancePending", "待你确认"), value: tx("wb.glanceItems", "{n} 项", { n: pending }), href: "#/collie" },
        { duomuKey: "running", title: tx("wb.glanceRunning", "正在运行"), value: tx("wb.glanceItems", "{n} 项", { n: activeCount(state) }), href: "#/collie" },
      ];
      const collie = domain.find((group) => group.id === "collie");
      if (collie) {
        collie.rows.push(...counts.filter((count) => !collie.rows.some((reading) => reading.duomuKey === count.duomuKey || reading.title === count.title)));
      } else {
        domain.push({ id: "collie", title: "Duomu", rows: counts, summaries: [] });
      }
      return domain;
    }

    function readingHTML(row) {
      const tag = row.href ? "a" : "span";
      return `<${tag} class="wb-agenda-reading${row.summary ? " is-module-summary" : ""}"${row.href ? ` href="${esc(row.href)}"` : ""}${row.linkKey ? ` data-wb-link="${esc(row.linkKey)}"` : ""}>
        <span>${esc(row.title)}</span><span${row.empty ? ' class="muted"' : ""}${row.tone ? ` data-tone="${esc(row.tone)}"` : ""}>${esc(row.value)}</span>
      </${tag}>`;
    }

    function glanceHTML(glance) {
      return `<aside class="wb-agenda-glance" aria-label="${esc(tx("wb.glanceAria", "一眼概览"))}">${glance.map((group) =>
        `<section><h2>${esc(group.title)}</h2>${[...group.rows, ...group.summaries].map(readingHTML).join("")}</section>`
      ).join("")}</aside>`;
    }

    function mobileGlanceHTML(glance) {
      const collie = glance.find((group) => group.id === "collie");
      const representatives = glance.filter((group) => group !== collie && group.rows.length).map((group) =>
        group.rows.find((row) => row.tone === "warn" || row.tone === "bad") || group.rows[0]
      ).slice(0, 3);
      const duomuRows = [["pending", tx("wb.glancePending", "待你确认")], ["running", tx("wb.glanceRunning", "正在运行")]].map(([k, title]) =>
        collie.rows.find((row) => row.duomuKey === k || row.title === title)
      ).filter(Boolean);
      const readings = [...representatives, ...duomuRows].slice(0, 4);
      return `<section class="wb-agenda-mobile-glance" aria-label="${esc(tx("wb.glanceAria", "一眼概览"))}">${[...readings, ...glance.flatMap((group) => group.summaries)].map(readingHTML).join("")}</section>`;
    }

    function briefHTML(rows, pending, now, future, state, agendaState) {
      const isEn = globalThis.DuomuI18n?.isEn?.();
      const end = isEn ? "." : "。", comma = isEn ? ", " : "，";
      const needs = rows.filter((row) => row.kind === "need");
      const first = needs[0];
      const earlier = day === 0 ? Math.max(0, pending - needs.length) : 0;
      const shortLink = (row) => {
        const label = window.duomuWorkbenchText.briefTitle(row.title) || (row.kind === "event" ? tx("wb.briefViewTimer", "查看定时") : tx("wb.briefViewPending", "查看待确认事项"));
        return `<a href="${esc(row.href)}"${row.attrs || ""}>${esc(label)}</a>`;
      };
      const least = first
        ? tx("wb.briefPending", "时间线有 {n} 件待你确认，最早的一件来自 {time}，可以先看 {link}", { n: needs.length, time: timeFormat(first.date), link: shortLink(first) })
        : tx("wb.briefNoPending", "这天的时间线暂无待确认记录");
      const pendingSentence = least + (earlier ? tx("wb.briefEarlier", '，另有 <a href="#/collie">{n} 件较早的事</a>待确认。', { n: earlier }) : end);

      const scheduled = rows.filter((row) => row.kind === "event" && (row.sourceKind === "timer" || row.source === "定时") && row.date > now);
      const next = scheduled[0] || future.find((row) => row.kind === "event");
      const scheduleState = day === 1 ? agendaState : timerState;
      let scheduleSentence = scheduleState === "loading" ? tx("wb.briefTimersLoading", "正在读取定时安排。") : tx("wb.briefTimersErr", "暂时无法读取定时安排。");
      if (scheduleState === "ready") {
        if (scheduled.length) {
          scheduleSentence = day === 1
            ? tx("wb.briefTimersTomorrow", "明天有 {n} 项定时，最近的一项 {time} 触发：{link}。", { n: scheduled.length, time: timeFormat(next.date), link: shortLink(next) })
            : tx("wb.briefTimersToday", "这天还有 {n} 项定时，最近的一项 {time} 触发：{link}。", { n: scheduled.length, time: timeFormat(next.date), link: shortLink(next) });
        } else if (next) {
          scheduleSentence = tx("wb.briefNextTimer", "下一项定时是 {date} {time} 的 {link}。", { date: shortDate(next.date), time: timeFormat(next.date), link: shortLink(next) });
        } else {
          scheduleSentence = rows.some((row) => row.sourceKind === "timer_done" || row.source === "定时 · 已触发")
            ? tx("wb.briefTimerRan", "已有定时触发，时间线里可以查看记录。")
            : tx("wb.briefNoTimers", "这天的时间线暂无后续定时安排。");
        }
      }

      const alerts = rows.filter((row) => row.kind === "alert").length;
      const live = day === 0;
      const hasInboxCount = live && Number.isFinite(state.inbox?.unread);
      const currentWork = live ? tx("wb.briefRunning", "Duomu 当前有 {n} 项任务在运行", { n: activeCount(state) }) : "";
      const unread = hasInboxCount ? tx("wb.briefUnread", '<a href="{href}">消息</a>有 {n} 个未读会话', { href: messagesPath, n: state.inbox.unread }) : "";
      const done = rows.filter((row) => row.kind === "done" && row.sourceKind !== "timer_done" && row.source !== "定时 · 已触发").length;
      const followups = rows.filter((row) => row.kind === "event" && (row.sourceKind === "followup" || row.source === "任务跟进")).length;
      const daySummary = day === -1
        ? (agendaState === "loading" ? tx("wb.briefYestLoading", "正在读取昨日完成记录") : agendaState === "error" ? tx("wb.briefYestErr", "暂时无法读取昨日完成记录") : tx("wb.briefYestDone", "完成 {n} 项任务或确认", { n: done }))
        : day === 1 && followups ? tx("wb.briefFollowups", "另有 {n} 项任务跟进", { n: followups }) : "";
      const activitySentence = [daySummary, currentWork, unread, alerts ? tx("wb.briefAlerts", "时间线记录了 {n} 条运行异常", { n: alerts }) : ""].filter(Boolean).join(comma);
      const briefTitles = [tx("wb.briefYesterday", "Duomu · 昨日简报"), tx("wb.briefToday", "Duomu · 今日简报"), tx("wb.briefTomorrow", "Duomu · 明日简报")];
      return `<section class="wb-agenda-brief${briefOpen ? " is-expanded" : ""}" aria-label="${esc(tx("wb.briefAria", "Duomu 概况"))}">
        <div class="wb-agenda-brief-label">${briefTitles[day + 1]}</div>
        <p tabindex="-1">${pendingSentence}<br>${scheduleSentence}${activitySentence ? "<br>" + activitySentence + end : ""}</p>
        <button type="button" data-wb-agenda-brief aria-expanded="${briefOpen}" hidden>${tx("common.more", "更多")}</button>
      </section>`;
    }

    function completedTasksHTML(summary) {
      if (!summary) return "";
      const tasks = summary.tasks || [];
      const projectLabel = window.duomuTasks.projectLabels(tasks);
      const rows = tasks.map((task) => rowHTML({
        title: task.title, date: new Date(task.at), kind: "done", href: "#/auto",
        source: (task.projects || []).map(projectLabel).sort((a, b) => a.localeCompare(b)).join(" / "),
        attrs: ` data-wb-task-file="${esc(task.path)}"`,
      })).join("");
      const notice = summary.error ? tx("wb.readFail", "读取失败：{err}", { err: esc(summary.error) }) : summary.tasks ? tx("wb.completedEmpty", "今天还没有完成的任务") : tx("common.loading", "加载中…");
      return `<section class="wb-agenda-task-results" aria-labelledby="wb-agenda-task-heading">
        <a class="btn small wb-completed-back" href="#/wb" data-wb-home>${ico("chevron-left")}${tx("wb.pageToday", "今天")}</a>
        <div class="wb-agenda-section"><h2 id="wb-agenda-task-heading" tabindex="-1">${tx("wb.completedTitle", "今日完成的任务")}${summary.tasks ? " " + tasks.length : ""}</h2></div>
        ${rows ? `<div class="wb-agenda-timeline">${rows}</div>` : `<p class="wb-agenda-empty" role="status">${notice}</p>`}
      </section>`;
    }

    function content({ now, state, items: { ordered, pending, active } }) {
      const start = dayStart(now, day), end = dayStart(now, day + 1);
      const date = dateAgenda?.from === start.getTime() && day !== 0 ? dateAgenda : null;
      const rows = dayRows(ordered, date?.rows, start, end, day === 1);
      const future = day === 0 ? ordered.filter((row) => row.date >= end && row.date < dayStart(now, 8)) : [];
      const glance = glanceData(state, active);
      const taskSummary = completionsFirst && day === 0 && !detail ? completedTasks?.() : null;
      const taskResults = completedTasksHTML(taskSummary);
      const shownTasks = new Set(taskSummary?.tasks?.map((task) => task.path));
      const outcomeFiles = shownTasks.size ? files.filter((file) => !shownTasks.has(file.name)) : files;
      const needs = rows.filter((row) => row.kind === "need").length;
      const sub = needs ? tx("wb.subNeeds", "还有 {n} 件事需要你确认", { n: needs }) : [tx("wb.subYest", "昨天 · 已记录"), tx("wb.subToday", "今天 · 无待确认条目"), tx("wb.subTomorrow", "明天 · 已知安排")][day + 1];
      return `<div class="wb-agenda${detail ? " is-detail" : ""}">
        <div class="wb-agenda-scroll">
          ${daysHTML("wb-agenda-mobile-days")}
          <div class="wb-agenda-page">
            <header class="wb-agenda-head"><h1>${dateText(start)}</h1>${daysHTML("wb-agenda-days")}
              <button type="button" class="icon-btn wb-icon-btn wb-agenda-search" data-wb-switch aria-label="${esc(tx("wb.searchOrRun", "搜索或执行"))}" aria-haspopup="dialog">${ico("search")}</button>
            </header>
            <p class="wb-agenda-sub">${sub}</p>
            ${day === 0 ? `${mobileGlanceHTML(glance)}<a class="wb-agenda-capture" href="#/collie" aria-label="${esc(tx("wb.captureAria", "打开 Duomu 对话"))}">${ico("plus")}<span>${tx("wb.captureText", "记一笔、加个待办，或者问 Duomu")}</span></a>` : ""}
            ${taskResults}
            ${briefHTML(rows, active, now, future, state, date?.state || "loading")}
            ${day === 0 ? window.duomuWorkbenchTodayStatus.render({ esc, ico, rows, pending, state, now, detail,
              outcomes: outcomeItems(state, outcomeFiles, start, end), filesState }) : ""}
            ${timelineHTML(rows, now)}
            ${future.length ? `<section class="wb-agenda-later">
              <button type="button" class="wb-agenda-later-toggle" data-wb-agenda-later aria-expanded="${futureOpen}" aria-controls="wb-agenda-upcoming">
                ${tx("wb.laterCount", "明天及以后 {n} 项", { n: future.length })}${ico("chevron-right")}
              </button>
              <div id="wb-agenda-upcoming" class="wb-agenda-timeline"${futureOpen ? "" : " hidden"}>${futureOpen ? future.map((row) => rowHTML(row, true)).join("") : ""}</div>
            </section>` : ""}
          </div>
        </div>
        ${glanceHTML(glance)}
        ${detail ? window.duomuWorkbenchTriage.render({ esc, ico, item: pending.get(detail) }) : ""}
      </div>`;
    }

    function updateMore() {
      if (target) window.duomuWorkbenchTriage.sync(target);
      const button = target?.querySelector("[data-wb-agenda-brief]");
      if (!button) return;
      const text = button.previousElementSibling;
      button.hidden = briefOpen || text.scrollHeight <= text.clientHeight;
    }

    function scrollState() {
      return [".wb-agenda-scroll", ".wb-agenda-glance", ".wb-triage", ".wb-agenda-mobile-glance"].map((selector) => {
        const node = target.querySelector(selector);
        return [selector, node?.scrollTop || 0, node?.scrollLeft || 0];
      });
    }

    function preserveFocus() {
      const active = document.activeElement;
      if (!active || !target.contains(active)) return null;
      if (active.matches("[data-wb-agenda-day]")) {
        const nav = active.parentElement.className;
        return () => target.querySelector(`.${nav} [data-wb-agenda-day="${day}"]`);
      }
      if (active.matches(".wb-agenda-search")) return () => target.querySelector(".wb-agenda-search");
      if (active.id === "wb-agenda-task-heading") return () => target.querySelector("#wb-agenda-task-heading");
      if (active.dataset.wbTaskFile) return () => target.querySelector(`[data-wb-task-file="${CSS.escape(active.dataset.wbTaskFile)}"]`);
      if (active.matches("[data-wb-agenda-done]")) return () => target.querySelector("[data-wb-agenda-done]");
      if (active.matches("[data-wb-agenda-later]")) return () => target.querySelector("[data-wb-agenda-later]");
      if (active.matches("[data-wb-agenda-panel] > summary")) {
        const panel = active.parentElement.dataset.wbAgendaPanel;
        return () => target.querySelector(`[data-wb-agenda-panel="${panel}"] > summary`);
      }
      if (!active.matches("a[href]")) return null;
      const href = active.getAttribute("href");
      const area = active.closest(".wb-today-grid, .wb-agenda-scroll, .wb-agenda-glance, .wb-triage, .wb-agenda-mobile-glance");
      if (!area) return null;
      const selector = "." + area.classList[0];
      const links = [...area.querySelectorAll("a[href]")].filter((link) => link.getAttribute("href") === href);
      const index = links.indexOf(active);
      return () => [...target.querySelectorAll(`${selector} a[href]`)].filter((link) => link.getAttribute("href") === href)[index];
    }

    function paint({ resetDay = false, focusDetail = false, focusTasks = false, prepared } = {}) {
      if (!target) return;
      const html = content(prepared || prepare());
      if (html === lastHTML) return;
      const offsets = scrollState();
      const focused = preserveFocus();
      const openPanels = new Set([...target.querySelectorAll("[data-wb-agenda-panel][open]")].map((node) => node.dataset.wbAgendaPanel));
      const openQuotes = new Set([...target.querySelectorAll(".wb-triage details[open][data-wb-triage-quote]")].map((node) => node.dataset.wbTriageQuote));
      const draft = target.querySelector("#wb-triage-draft[data-item]");
      const draftActive = draft && document.activeElement === draft;
      target.innerHTML = lastHTML = html;
      const replacement = target.querySelector("#wb-triage-draft[data-item]");
      if (draft && replacement?.dataset.item === draft.dataset.item && draft.value !== draft.defaultValue) {
        replacement.value = draft.value;
      }
      if (draftActive && replacement?.dataset.item === draft.dataset.item) {
        replacement.focus({ preventScroll: true });
        replacement.setSelectionRange(draft.selectionStart, draft.selectionEnd, draft.selectionDirection);
      }
      for (const panel of target.querySelectorAll("[data-wb-agenda-panel]")) {
        panel.open = openPanels.has(panel.dataset.wbAgendaPanel);
      }
      for (const quote of target.querySelectorAll(".wb-triage details[data-wb-triage-quote]")) {
        quote.open = openQuotes.has(quote.dataset.wbTriageQuote);
      }
      for (const [selector, top, left] of offsets) {
        const node = target.querySelector(selector);
        if (!node) continue;
        if (!(resetDay && selector === ".wb-agenda-scroll")) node.scrollTop = top;
        node.scrollLeft = left;
      }
      updateMore();
      if (focusDetail) target.querySelector(".wb-triage")?.focus({ preventScroll: true });
      else if (focusTasks) {
        const heading = target.querySelector("#wb-agenda-task-heading");
        target.querySelector(".wb-agenda-task-results")?.scrollIntoView({ block: "start" });
        heading?.focus({ preventScroll: true });
      } else focused?.()?.focus({ preventScroll: true });
    }

    function handleClick(event) {
      const task = event.target.closest("[data-wb-task-file]");
      if (task && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
        event.preventDefault();
        openTaskFile(task.dataset.wbTaskFile);
        return;
      }
      const nav = event.target.closest("[data-wb-agenda-day]");
      if (nav) {
        day = Number(nav.dataset.wbAgendaDay);
        briefOpen = false;
        paint({ resetDay: true });
        loadDateAgenda();
        if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      } else if (event.target.closest("[data-wb-agenda-done]")) {
        hideDone = !hideDone;
        paint();
      } else if (event.target.closest("[data-wb-agenda-later]")) {
        futureOpen = !futureOpen;
        paint();
      } else if (event.target.closest("[data-wb-agenda-brief]")) {
        briefOpen = true;
        paint();
        target.querySelector(".wb-agenda-brief p")?.focus({ preventScroll: true });
      }
    }

    async function loadTimers(force = false) {
      if (request && !force) return;
      if (force && request) {
        request.abort();
        request = null;
      }
      const controller = request = new AbortController();
      try {
        const data = await api("/api/super/timers", { signal: controller.signal });
        if (request !== controller) return;
        timers = data.timers || [];
        timerState = "ready";
      } catch (err) {
        if (request !== controller || controller.signal.aborted) return;
        console.warn("reading workbench timers:", err);
        timerState = "error";
      } finally {
        if (request === controller) request = null;
      }
      paint();
    }

    async function loadDateAgenda(force = false) {
      if (day === 0) {
        dateRequest?.abort();
        dateRequest = null;
        return;
      }
      const now = new Date(), start = dayStart(now, day), end = dayStart(now, day + 1);
      const from = start.getTime();
      if (dateRequest && dateAgenda?.from === from && !force) return;
      dateRequest?.abort();
      const controller = dateRequest = new AbortController();
      if (dateAgenda?.from !== from) dateAgenda = { from, state: "loading" };
      const query = new URLSearchParams({ mode: day < 0 ? "history" : "plan", from: start.toISOString(), to: end.toISOString() });
      try {
        const data = await api("/api/wb/agenda?" + query, { signal: controller.signal });
        if (dateRequest !== controller) return;
        dateAgenda = { from, rows: data.rows || [], state: "ready" };
      } catch (err) {
        if (dateRequest !== controller || controller.signal.aborted) return;
        console.warn("reading workbench date agenda:", err);
        if (dateAgenda.state !== "ready") dateAgenda = { from, state: "error" };
      } finally {
        if (dateRequest === controller) dateRequest = null;
      }
      paint();
    }

    async function loadClosed() {
      if (filesRequest) return;
      const controller = filesRequest = new AbortController();
      try {
        const data = await api("/api/super/memory?area=closed-tasks", { signal: controller.signal });
        if (filesRequest !== controller) return;
        files = data.files || [];
        filesState = "ready";
      } catch (err) {
        if (filesRequest !== controller || controller.signal.aborted) return;
        console.warn("reading closed workbench tasks:", err);
        filesState = "error";
      } finally {
        if (filesRequest === controller) filesRequest = null;
      }
      paint();
    }

    function show(main, config, detailID = "", focusCompleted = false, prepared) {
      if (target && target !== main) hide();
      const newTarget = !target;
      if (newTarget) {
        target = main;
        target.addEventListener("click", handleClick);
        window.addEventListener("resize", updateMore);
        clock = setInterval(() => {
          if (document.hidden) return;
          paint();
          loadTimers();
          loadDateAgenda();
          loadClosed();
          if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
        }, 60_000);
      }
      const focusDetail = !!detailID && detailID !== detail;
      const focusTasks = focusCompleted && !completionsFirst;
      completionsFirst = focusCompleted;
      if (focusTasks) day = 0;
      cfg = config;
      detail = detailID;
      paint({ focusDetail, focusTasks, prepared });
      if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      if (newTarget) {
        loadTimers();
        loadClosed();
      }
    }

    function hide() {
      request?.abort();
      request = null;
      dateRequest?.abort();
      dateRequest = dateAgenda = null;
      filesRequest?.abort();
      filesRequest = null;
      files = [];
      filesState = "loading";
      target?.removeEventListener("click", handleClick);
      window.removeEventListener("resize", updateMore);
      clearInterval(clock);
      clock = null;
      target = cfg = null;
      lastHTML = detail = "";
      completionsFirst = false;
      day = 0;
      briefOpen = false;
      hideDone = true;
      futureOpen = false;
      timerState = "loading";
      timers = [];
    }

    return {
      show, hide, prepare,
      reloadTimers() {
        if (!target) return;
        void loadTimers(true);
        if (day !== 0) void loadDateAgenda(true);
      },
      refresh(prepared) {
        paint({ prepared });
        if (target && completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      },
    };
  }

  window.duomuWorkbenchToday = { mount };
})();
