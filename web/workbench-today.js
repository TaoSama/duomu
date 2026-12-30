(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const fmtCache = new Map();
  let lastTz = "";
  const readTzKey = () => {
    let iana = "";
    try { iana = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
    const winter = new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset();
    const summer = new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset();
    return `${iana}|${winter}|${summer}|${new Date().getTimezoneOffset()}`;
  };
  function getFmt(locale, key, options, tz = readTzKey()) {
    if (tz !== lastTz) { fmtCache.clear(); lastTz = tz; }
    const cacheKey = `${locale}|${key}`;
    let fmt = fmtCache.get(cacheKey);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(locale, options);
      fmtCache.set(cacheKey, fmt);
    }
    return fmt;
  }
  const timeFormat = (d, tz) => getFmt(globalThis.DuomuI18n?.locale?.() || "zh-CN", "hhmm", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }, tz).format(d);
  const busyStatuses = new Set(["starting", "working", "waiting", "compacting"]);

  function dayStart(now, offset) {
    return new Date(now.getFullYear(), now.getMonth(), now.getDate() + offset);
  }

  function dateText(date, tz) {
    if (globalThis.DuomuI18n?.isEn?.()) {
      return getFmt("en-US", "mdw", { month: "short", day: "numeric", weekday: "short" }, tz).format(date);
    }
    const wd = getFmt("zh-CN", "w", { weekday: "short" }, tz).format(date);
    return `${date.getMonth() + 1} 月 ${date.getDate()} 日 ${wd}`;
  }
  const shortDate = (date, tz) => globalThis.DuomuI18n?.isEn?.()
    ? getFmt("en-US", "md", { month: "short", day: "numeric" }, tz).format(date)
    : `${date.getMonth() + 1} 月 ${date.getDate()} 日`;

  const compact = (raw, max) => window.duomuWorkbenchText.line(raw, max);
  const { agendaItems, dayRows, outcomeItems } = window.duomuWorkbenchTodayData;
  const rowAnchorKey = (row) => row.key || (row.id ? `id:${row.id}` : `${row.kind}:${row.date.getTime()}:${row.title}`);

  function mount({ api, esc, ico, toast, snapshot, arrange, completedTasks, loadCompletedTasks, openTaskFile, capture }) {
    const { messagesPath } = window.duomuWorkbenchShell;
    let target = null, cfg = null, detail = "", day = 0, briefOpen = false, hideDone = true;
    let futureOpen = false, request = null, timerState = "loading", timers = [], lastHTML = "", clock = null;
    let dateRequest = null, dateAgenda = null;
    let files = [], filesRequest = null, filesState = "loading";
    let completionsFirst = false;
    let openPanels = new Set(), openSummaries = new Set();
    let lastDisplaySig = "", lastMinuteKey = -1;
    let agendaRoot = null, scrollEl = null, glanceEl = null, statusEl = null, triageEl = null;
    let lastScrollHTML = "", lastGlanceHTML = "";
    let pendingRestore = null, programmaticScrollActual = null, stickyFrame = 0, scrollResizeObserver = null;
    const dailyBrief = window.duomuWorkbenchTodayBrief?.createController?.({ api, toast, onChange: () => paint() }) || null;
    let lastBriefRev = null, lastBriefPendingSig = null, lastBriefLang = null, lastBriefDateKey = "";
    const hasDaySummarySupport = (state) => Number.isFinite(state?.day_summary_rev);
    const currentBriefDateKey = (now = new Date()) =>
      window.duomuWorkbenchTodayBrief?.dateKeyOf?.(dayStart(now, day)) || "";
    const formatBriefTime = (raw, tz) => {
      if (typeof raw === "string" && /^\d{1,2}:\d{2}$/.test(raw.trim())) return raw.trim();
      const d = raw instanceof Date ? raw : new Date(raw);
      return Number.isFinite(d.getTime()) ? timeFormat(d, tz) : String(raw || "");
    };
    const formatBriefFinalized = (raw, tz) => {
      const d = raw instanceof Date ? raw : new Date(raw);
      if (!Number.isFinite(d.getTime())) return String(raw || "");
      const datePart = globalThis.DuomuI18n?.isEn?.()
        ? getFmt("en-US", "md", { month: "short", day: "numeric" }, tz).format(d)
        : `${d.getMonth() + 1}月${d.getDate()}日`;
      return `${datePart} ${timeFormat(d, tz)}`;
    };

    const hasRealDOM = () => !!(target && typeof document?.createElement === "function" && typeof target.replaceChildren === "function");

    let deferredCapturePaint = false;
    const inlineCapture = capture && typeof window !== "undefined" && window.duomuWorkbenchTodayCapture?.mount
      ? window.duomuWorkbenchTodayCapture.mount({
          ...capture,
          esc,
          ico,
          onUpdate: () => paint(),
          onCompositionEnd: () => {
            if (!deferredCapturePaint) return;
            deferredCapturePaint = false;
            paint();
          },
        })
      : null;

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

    function rowHTML(row, longDate = false, tz) {
      const tag = row.tag || (row.kind === "alert" ? tx("inbox.alertBadge", "告警") : "");
      const selected = row.id === detail;
      const suggestion = row.suggestion ? `<span class="wb-agenda-suggestion">${ico("sparkles")}<span>${esc(row.suggestion)}</span>
        <a class="wb-agenda-action" href="${esc(row.actionHref || row.href)}"${row.attrs || ""} aria-label="${esc(row.action + " " + row.title)}">${row.action}</a>
      </span>` : "";
      return `<div class="wb-agenda-row is-${row.kind}${selected ? " is-selected" : ""}" data-wb-row-key="${esc(rowAnchorKey(row))}">
        <time datetime="${row.date.toISOString()}">${longDate ? `${row.date.getMonth() + 1}/${row.date.getDate()}` : timeFormat(row.date, tz)}</time>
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

    function timelineHTML(rows, now, tz) {
      const completed = rows.filter((row) => row.kind === "done").length;
      const visible = hideDone ? rows.filter((row) => row.kind !== "done") : rows;
      const cut = visible.findIndex((row) => row.date > now);
      const past = cut === -1 ? visible : visible.slice(0, cut);
      const future = cut === -1 ? [] : visible.slice(cut);
      const fold = hideDone && completed
        ? `<button type="button" class="wb-agenda-row is-done wb-agenda-fold" data-wb-agenda-done aria-expanded="false" aria-controls="wb-agenda-timeline-list">
             <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-row-body">${tx("wb.completedFold", "已完成 {n} 条", { n: completed })}</span>
           </button>`
        : "";
      const hasFutureDone = !hideDone && future.some((row) => row.kind === "done");
      const bottomFold = !hideDone && completed
        ? `<button type="button" class="wb-agenda-row is-done wb-agenda-fold" data-wb-agenda-done="bottom" aria-expanded="true" aria-controls="wb-agenda-timeline-list">
             <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-row-body">${tx("wb.showLess", "收起")}</span>
           </button>`
        : "";
      const marker = day === 0 ? `<div class="wb-agenda-now">
        <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-now-line">${tx("wb.nowMarker", "现在 {time}", { time: timeFormat(now, tz) })}</span>
      </div>` : "";
      return `<section aria-labelledby="wb-agenda-timeline">
        <div class="wb-agenda-section"><h2 id="wb-agenda-timeline">${tx("wb.timelineTitle", "时间线")}</h2>
          ${completed ? `<button type="button" data-wb-agenda-done aria-expanded="${!hideDone}" aria-controls="wb-agenda-timeline-list">${hideDone ? tx("wb.expandDone", "展开已完成") : tx("wb.collapseDone", "收起已完成")}</button>` : ""}
        </div>
        <div id="wb-agenda-timeline-list" class="wb-agenda-timeline">${past.map((row) => rowHTML(row, false, tz)).join("")}${fold}${!hasFutureDone ? bottomFold : ""}${marker}${future.map((row) => rowHTML(row, false, tz)).join("")}${hasFutureDone ? bottomFold : ""}</div>
        ${rows.length ? "" : `<p class="wb-agenda-empty">${tx("wb.emptyTimeline", "暂无这天的时间线条目")}</p>`}
      </section>`;
    }

    function activeCount(state) {
      return state.workers.filter((worker) => !worker.ended && busyStatuses.has(worker.status)).length;
    }

    function glanceData(state, pending) {
      const summaries = day === 0 && !detail ? state.moduleSummaries : null;
      const waitText = (wait) => wait === "error" ? tx("wb.readErr", "暂时无法读取") : wait === "none" ? "—" : "";
      const domain = arrange(cfg).map((group) => ({
        id: group.id, title: globalThis.DuomuI18n?.localizeWbGroupTitle?.(group) || group.title,
        rows: [state.readings?.[group.id], state.metrics?.[group.id], []].find(Array.isArray)
          .filter((reading) => typeof reading?.label === "string" && (reading.wait || typeof reading.value === "string" || Number.isFinite(reading.value)))
          .map((reading) => reading.wait ? { title: compact(reading.label, 26), value: waitText(reading.wait), wait: reading.wait, empty: true } : ({
            title: compact(reading.label, 26), value: compact(String(reading.value), 30),
            href: /^#\//.test(reading.href || "") ? reading.href : "",
            linkKey: Object.hasOwn(window.duomuWorkbench.LINKS, reading.linkKey) ? reading.linkKey : "",
            tone: reading.tone,
          }))
          .filter((reading) => reading.title && (reading.value || reading.wait)),
        summaries: summaries ? group.modules.flatMap((module) => {
          const summary = summaries[module.id];
          const wash = window.duomuWorkbenchCollage?.washName?.(module) || "";
          const wait = summary?.text ? "" : state.summaryWaits?.[module.id];
          if (!summary?.text && !wait) return [];
          return [{ title: globalThis.DuomuI18n?.localizeWbModuleTitle?.(module) || module.title, value: summary?.text || waitText(wait),
            empty: !!wait || summary.empty, summary: true, wash, wait, id: module.id }];
        }) : [],
      })).filter((group) => group.rows.length || group.summaries.length);
      const counts = [
        { duomuKey: "pending", title: tx("wb.glancePending", "待你确认"), value: tx("wb.glanceItems", "{n} 项", { n: pending }), href: duomuMainRoute.home },
        { duomuKey: "running", title: tx("wb.glanceRunning", "正在运行"), value: tx("wb.glanceItems", "{n} 项", { n: activeCount(state) }), href: duomuMainRoute.home },
      ];
      const collie = domain.find((group) => group.id === "collie");
      if (collie) {
        collie.rows.push(...counts.filter((count) => !collie.rows.some((reading) => reading.duomuKey === count.duomuKey || reading.title === count.title)));
      } else {
        domain.push({ id: "collie", title: "Duomu", rows: counts, summaries: [] });
      }
      return domain;
    }

    // On a phone a long summary keeps to its line until it is tapped, so that it
    // can arrive late without pushing the page down; updateMore finds those cut short.
    function readingHTML(row, mobile = false) {
      const tag = row.href ? "a" : "span";
      const swatch = row.wash && window.duomuWorkbenchCollage?.washStyle
        ? `<span class="wb-glance-swatch" style="${window.duomuWorkbenchCollage.washStyle(row.wash)}" aria-hidden="true"></span>`
        : "";
      const wide = !row.summary && String(row.value || "").length > 10;
      const fold = mobile && row.summary && !row.wait;
      const value = row.wait === "loading"
        ? `<span class="skel-line wb-agenda-wait" role="img" aria-label="${esc(tx("common.loading", "加载中…"))}"></span>`
        : `<span${row.empty ? ' class="muted"' : ""}${row.tone ? ` data-tone="${esc(row.tone)}"` : ""}>${esc(row.value)}</span>`;
      return `<${tag} class="wb-agenda-reading${row.summary ? " is-module-summary" : ""}${wide ? " is-wide-reading" : ""}${fold && openSummaries.has(row.id) ? " is-open" : ""}"${fold ? ` data-wb-summary="${esc(row.id)}" tabindex="-1"` : ""}${row.href ? ` href="${esc(row.href)}"` : ""}${row.linkKey ? ` data-wb-link="${esc(row.linkKey)}"` : ""}>
        <span>${swatch}${esc(row.title)}</span>${value}
      </${tag}>`;
    }

    function glanceInnerHTML(glance) {
      return glance.map((group) =>
        `<section><h2>${esc(group.title)}</h2>${[...group.rows, ...group.summaries].map((row) => readingHTML(row)).join("")}</section>`
      ).join("");
    }

    function glanceHTML(glance) {
      return `<aside class="wb-agenda-glance" aria-label="${esc(tx("wb.glanceAria", "一眼概览"))}">${glanceInnerHTML(glance)}</aside>`;
    }

    function mobileGlanceHTML(glance) {
      const collie = glance.find((group) => group.id === "collie");
      const representatives = glance.filter((group) => group !== collie && group.rows.length).map((group) =>
        group.rows.find((row) => row.tone === "warn" || row.tone === "bad") || group.rows.find((row) => !row.wait) || group.rows[0]
      ).slice(0, 3);
      const duomuRows = [["pending", tx("wb.glancePending", "待你确认")], ["running", tx("wb.glanceRunning", "正在运行")]].map(([k, title]) =>
        collie.rows.find((row) => row.duomuKey === k || row.title === title)
      ).filter(Boolean);
      const readings = [...representatives, ...duomuRows].slice(0, 4);
      return `<section class="wb-agenda-mobile-glance" aria-label="${esc(tx("wb.glanceAria", "一眼概览"))}">${[...readings, ...glance.flatMap((group) => group.summaries)].map((row) => readingHTML(row, true)).join("")}</section>`;
    }

    function briefHTML(rows, pending, now, future, state, agendaState, tz) {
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
        ? tx("wb.briefPending", "时间线有 {n} 件待你确认，最早的一件来自 {time}，可以先看 {link}", { n: needs.length, time: timeFormat(first.date, tz), link: shortLink(first) })
        : tx("wb.briefNoPending", "这天的时间线暂无待确认记录");
      const pendingSentence = least + (earlier ? tx("wb.briefEarlier", '，另有 <a href="{href}">{n} 件较早的事</a>待确认。', { n: earlier, href: duomuMainRoute.home }) : end);

      const scheduled = rows.filter((row) => row.kind === "event" && (row.sourceKind === "timer" || row.source === "定时") && row.date > now);
      const next = scheduled[0] || future.find((row) => row.kind === "event");
      const scheduleState = day === 1 ? agendaState : timerState;
      let scheduleSentence = scheduleState === "loading" ? tx("wb.briefTimersLoading", "正在读取定时安排。") : tx("wb.briefTimersErr", "暂时无法读取定时安排。");
      if (scheduleState === "ready") {
        if (scheduled.length) {
          scheduleSentence = day === 1
            ? tx("wb.briefTimersTomorrow", "明天有 {n} 项定时，最近的一项 {time} 触发：{link}。", { n: scheduled.length, time: timeFormat(next.date, tz), link: shortLink(next) })
            : tx("wb.briefTimersToday", "这天还有 {n} 项定时，最近的一项 {time} 触发：{link}。", { n: scheduled.length, time: timeFormat(next.date, tz), link: shortLink(next) });
        } else if (next) {
          scheduleSentence = tx("wb.briefNextTimer", "下一项定时是 {date} {time} 的 {link}。", { date: shortDate(next.date, tz), time: timeFormat(next.date, tz), link: shortLink(next) });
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
      const briefPaw = window.duomuWorkbenchCollage?.PAW_SVG ? window.duomuWorkbenchCollage.PAW_SVG(15) : "";
      const fallbackHTML = `<p tabindex="-1">${pendingSentence}<br>${scheduleSentence}${activitySentence ? "<br>" + activitySentence + end : ""}</p>
        <button type="button" data-wb-agenda-brief aria-expanded="${briefOpen}" hidden>${tx("common.more", "更多")}</button>`;
      const briefMod = window.duomuWorkbenchTodayBrief;
      if (briefMod && dailyBrief) {
        const key = currentBriefDateKey(now);
        const supported = hasDaySummarySupport(state);
        return briefMod.renderCard({
          day,
          briefPaw,
          title: briefTitles[day + 1],
          fallbackHTML,
          briefOpen,
          view: supported ? dailyBrief.getView(key, day) : null,
          supported,
          loading: supported && dailyBrief.isLoading(key, day),
          savedHeight: supported ? (dailyBrief.getSavedHeight?.(day) || 0) : 0,
          esc,
          ico,
          formatTime: (v) => formatBriefTime(v, tz),
          formatFinalized: (v) => formatBriefFinalized(v, tz),
        });
      }
      return `<section class="wb-agenda-brief${briefOpen ? " is-expanded" : ""}" aria-label="${esc(tx("wb.briefAria", "Duomu 概况"))}">
        <div class="wb-agenda-brief-label">${briefPaw}<span>${briefTitles[day + 1]}</span></div>
        ${fallbackHTML}
      </section>`;
    }

    function completedTasksHTML(summary, tz) {
      if (!summary) return "";
      const tasks = summary.tasks || [];
      const projectLabel = window.duomuTasks.projectLabels(tasks);
      const rows = tasks.map((task) => rowHTML({
        title: task.title, date: new Date(task.at), kind: "done", href: "#/auto",
        source: (task.projects || []).map(projectLabel).sort((a, b) => a.localeCompare(b)).join(" / "),
        attrs: ` data-wb-task-file="${esc(task.path)}"`,
      }, false, tz)).join("");
      const notice = summary.error ? tx("wb.readFail", "读取失败：{err}", { err: esc(summary.error) }) : summary.tasks ? tx("wb.completedEmpty", "今天还没有完成的任务") : tx("common.loading", "加载中…");
      return `<section class="wb-agenda-task-results" aria-labelledby="wb-agenda-task-heading">
        <a class="btn small wb-completed-back" href="#/wb" data-wb-home>${ico("chevron-left")}${tx("wb.pageToday", "今天")}</a>
        <div class="wb-agenda-section"><h2 id="wb-agenda-task-heading" tabindex="-1">${tx("wb.completedTitle", "今日完成的任务")}${summary.tasks ? " " + tasks.length : ""}</h2></div>
        ${rows ? `<div class="wb-agenda-timeline">${rows}</div>` : `<p class="wb-agenda-empty" role="status">${notice}</p>`}
      </section>`;
    }

    function listSig(list, pick) {
      if (!Array.isArray(list) || !list.length) return "0";
      let out = String(list.length);
      for (let i = 0; i < list.length; i++) out += "\x1f" + pick(list[i]);
      return out;
    }

    function displaySignature({ now, state, items }, rows, taskSummary, tz) {
      const visible = hideDone ? rows.filter((row) => row.kind !== "done") : rows;
      const cut = day === 0 ? visible.findIndex((row) => row.date > now) : -2;
      const start = dayStart(now, day);
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const date = dateAgenda?.from === start.getTime() && day !== 0 ? dateAgenda : null;
      return JSON.stringify([
        lang, tz, day, start.getTime(), detail, briefOpen, hideDone, futureOpen, completionsFirst,
        timerState, filesState, cut,
        dailyBrief ? dailyBrief.signature(currentBriefDateKey(now), day) : "",
        items.sig || "",
        date ? [
          date.from,
          date.state,
          listSig(date.rows, (r) => `${r?.id || ""}|${r?.key || ""}|${r?.kind || ""}|${r?.at || ""}|${r?.title || ""}|${r?.source || ""}|${r?.sourceKind || ""}|${r?.href || ""}|${r?.link || ""}|${r?.tag || ""}|${r?.suggestion || ""}|${r?.action || ""}|${r?.actionHref || ""}`),
        ] : null,
        [...openPanels].sort(),
        [...openSummaries].sort(),
        cfg?.groups?.map((g) => [g.id, g.title]),
        cfg?.modules?.map((m) => [m.id, m.title, m.group]),
        state.readings || state.metrics || null,
        day === 0 && !detail ? (state.moduleSummaries || null) : null,
        day === 0 && !detail ? (state.summaryWaits || null) : null,
        listSig(state.activity, (a) => `${a?.title || ""}|${a?.detail || ""}|${a?.statusLabel || ""}|${a?.at || ""}|${a?.href || ""}`),
        listSig(state.alerts, (a) => `${a?.id || ""}|${a?.sev || ""}|${a?.title || ""}|${a?.reason || ""}|${a?.muted ? 1 : 0}|${a?.canMute ? 1 : 0}|${a?.canDismiss ? 1 : 0}|${a?.since || ""}|${a?.entryId || ""}`),
        state.alertInlineSnoozeId || "",
        listSig(state.inboxAttention, (a) => `${a?.id || ""}|${a?.title || ""}|${a?.detail || ""}|${a?.tag || ""}|${a?.at || ""}|${a?.href || ""}`),
        state.inboxState || "",
        Number.isFinite(state.inbox?.unread) ? state.inbox.unread : null,
        listSig(state.sessionReplies, (r) => `${r?.id || ""}|${r?.pane || ""}|${r?.title || ""}|${r?.detail || ""}|${r?.href || ""}`),
        listSig(files, (f) => `${f?.name || ""}|${f?.closed_at || ""}|${f?.mod || ""}|${f?.detail || ""}|${f?.text || ""}`),
        taskSummary ? [
          taskSummary.error || "",
          taskSummary.tasks
            ? listSig(taskSummary.tasks, (t) => `${t?.path || ""}|${t?.title || ""}|${t?.at || ""}|${Array.isArray(t?.projects) ? t.projects.join(",") : ""}`)
            : "loading",
        ] : null,
      ]);
    }

    function buildSections({ now, state, items: { ordered, pending, active } }, rows, taskSummary, tz) {
      const start = dayStart(now, day), end = dayStart(now, day + 1);
      const date = dateAgenda?.from === start.getTime() && day !== 0 ? dateAgenda : null;
      const future = day === 0 ? ordered.filter((row) => row.date >= end && row.date < dayStart(now, 8)) : [];
      const glance = glanceData(state, active);
      const taskResults = completedTasksHTML(taskSummary, tz);
      const shownTasks = new Set(taskSummary?.tasks?.map((task) => task.path));
      const outcomeFiles = shownTasks.size ? files.filter((file) => !shownTasks.has(file.name)) : files;
      const needs = rows.filter((row) => row.kind === "need").length;
      const sub = needs ? tx("wb.subNeeds", "还有 {n} 件事需要你确认", { n: needs }) : [tx("wb.subYest", "昨天 · 已记录"), tx("wb.subToday", "今天 · 无待确认条目"), tx("wb.subTomorrow", "明天 · 已知安排")][day + 1];
      const scrollInner = `${daysHTML("wb-agenda-mobile-days")}
          <div class="wb-agenda-page">
            <header class="wb-agenda-head"><h1>${dateText(start, tz)}</h1>${daysHTML("wb-agenda-days")}
              <button type="button" class="icon-btn wb-icon-btn wb-agenda-search" data-wb-switch aria-label="${esc(tx("wb.searchOrRun", "搜索或执行"))}" aria-haspopup="dialog">${ico("search")}</button>
            </header>
            <p class="wb-agenda-sub">${sub}</p>
            ${day === 0 ? `${mobileGlanceHTML(glance)}${inlineCapture ? '<div class="wb-cap-slot" data-wb-cap-slot></div>' : `<a class="wb-agenda-capture" href="${duomuMainRoute.home}" aria-label="${esc(tx("wb.captureAria", "打开 Duomu 对话"))}">${ico("plus")}<span>${tx("wb.captureText", "记一笔、加个待办，或者问 Duomu")}</span></a>`}` : ""}
            ${taskResults}
            ${briefHTML(rows, active, now, future, state, date?.state || "loading", tz)}
            ${day === 0 ? window.duomuWorkbenchTodayStatus.render({ esc, ico, rows, pending, state, now, detail,
              outcomes: outcomeItems(state, outcomeFiles, start, end), filesState, openPanels, tz }) : ""}
            ${timelineHTML(rows, now, tz)}
            ${future.length ? `<section class="wb-agenda-later"${futureOpen ? ' data-open="1"' : ""}>
              <div id="wb-agenda-upcoming" class="wb-agenda-timeline"${futureOpen ? "" : " hidden"}>${futureOpen ? future.map((row) => rowHTML(row, true, tz)).join("") : ""}</div>
              <button type="button" class="wb-agenda-later-toggle" data-wb-agenda-later aria-expanded="${futureOpen}" aria-controls="wb-agenda-upcoming">
                <span>${futureOpen ? tx("wb.showLess", "收起") : tx("wb.laterCount", "明天及以后 {n} 项", { n: future.length })}</span>${ico("chevron-right")}
              </button>
            </section>` : ""}
          </div>`;
      return {
        scrollInner,
        glanceInner: glanceInnerHTML(glance),
        glanceAria: tx("wb.glanceAria", "一眼概览"),
        glanceFull: glanceHTML(glance),
        glanceWaiting: glance.some((group) => [...group.rows, ...group.summaries].some((row) => row.wait === "loading")),
        triageItem: detail ? pending.get(detail) : null,
      };
    }

    function syncStickyFolds() {
      const scroller = scrollEl || target?.querySelector(".wb-agenda-scroll");
      if (!scroller || typeof scroller.getBoundingClientRect !== "function") return;
      const toggles = [...scroller.querySelectorAll('.wb-today-more[data-open="1"] > .wb-today-more-toggle, .wb-agenda-later[data-open="1"] > .wb-agenda-later-toggle, .wb-agenda-fold[data-wb-agenda-done="bottom"]')];
      if (!toggles.length) return;
      const sr = scroller.getBoundingClientRect();
      const vvH = window.visualViewport?.height;
      const shortViewport = !sr || !Number.isFinite(sr.height) || sr.height <= 500
        || (Number.isFinite(vvH) && vvH > 0 && vvH <= 500)
        || (typeof window.matchMedia === "function" && window.matchMedia("(max-height: 500px)").matches);
      if (shortViewport) {
        for (const btn of toggles) {
          btn.classList.remove("is-sticky");
          btn.classList.remove("is-stuck");
        }
        return;
      }
      const candidates = [];
      for (const btn of toggles) {
        const container = btn.closest(".wb-today-more, .wb-agenda-later, .wb-agenda-timeline");
        const groupScope = btn.closest(".wb-today-attention-group, .wb-today-activity, .wb-today-outcomes, .wb-agenda-later, .wb-agenda-timeline") || container;
        if (!container || !groupScope) {
          btn.classList.remove("is-sticky");
          btn.classList.remove("is-stuck");
          continue;
        }
        const cr = container.getBoundingClientRect();
        const gr = groupScope.getBoundingClientRect();
        const br = btn.getBoundingClientRect();
        const btnH = br && br.height > 0 ? br.height : 44;
        const tall = gr.height > sr.height;
        const wouldStick = tall && cr.top < sr.bottom - btnH && cr.bottom > sr.bottom + 1;
        const visibleOverlap = Math.max(0, Math.min(cr.bottom, sr.bottom) - Math.max(cr.top, sr.top));
        candidates.push({ btn, tall, wouldStick, visibleOverlap });
      }
      const stuckCandidates = candidates.filter((c) => c.wouldStick);
      let activeStuck = null;
      if (stuckCandidates.length) {
        stuckCandidates.sort((a, b) => b.visibleOverlap - a.visibleOverlap);
        activeStuck = stuckCandidates[0];
      }
      for (const c of candidates) {
        const conflictsWithWinner = activeStuck && activeStuck !== c && c.wouldStick;
        const enableSticky = c.tall && !conflictsWithWinner;
        c.btn.classList.toggle("is-sticky", enableSticky);
        c.btn.classList.toggle("is-stuck", enableSticky && c === activeStuck);
      }
    }

    function scheduleStickySync() {
      if (stickyFrame) return;
      if (typeof window.requestAnimationFrame !== "function") {
        syncStickyFolds();
        return;
      }
      stickyFrame = window.requestAnimationFrame(() => {
        stickyFrame = 0;
        syncStickyFolds();
      });
    }

    function syncInlineControls() {
      for (const row of target?.querySelectorAll("[data-wb-summary]") || []) {
        const open = openSummaries.has(row.dataset.wbSummary), text = row.lastElementChild;
        const cut = open || text.scrollWidth > text.clientWidth;
        row.tabIndex = cut ? 0 : -1;
        for (const [name, value] of [["role", "button"], ["aria-expanded", String(open)]]) {
          if (cut) row.setAttribute(name, value);
          else row.removeAttribute(name);
        }
      }
      const button = target?.querySelector("[data-wb-agenda-brief]");
      if (button) {
        const text = button.previousElementSibling;
        button.hidden = briefOpen || text.scrollHeight <= text.clientHeight;
      }
      const briefCard = target?.querySelector(".wb-agenda-brief");
      if (briefCard && !briefCard.classList?.contains?.("is-brief-loading") && day !== 1 && hasDaySummarySupport(snapshot?.())) {
        const key = currentBriefDateKey();
        if (dailyBrief?.getView(key, day)) {
          const rect = briefCard.getBoundingClientRect?.();
          if (rect && Number.isFinite(rect.height) && rect.height > 40) {
            dailyBrief.rememberHeight?.(day, rect.height);
          }
        }
      }
    }

    function updateMore() {
      if (target) window.duomuWorkbenchTriage.sync(target);
      syncInlineControls();
      syncStickyFolds();
    }

    function handleViewportResize() {
      updateMore();
      scheduleStickySync();
    }

    function scrollState() {
      return [".wb-agenda-scroll", ".wb-agenda-glance", ".wb-triage", ".wb-agenda-mobile-glance"].map((selector) => {
        const node = target.querySelector(selector);
        return [selector, node?.scrollTop || 0, node?.scrollLeft || 0];
      });
    }

    function stickyDaysOffset(scroller, sr) {
      const days = scroller?.querySelector(".wb-agenda-mobile-days");
      if (!days || typeof days.getBoundingClientRect !== "function") return 0;
      const dr = days.getBoundingClientRect();
      if (!dr || !Number.isFinite(dr.height) || dr.height <= 0) return 0;
      return dr.top <= sr.top + 2 && dr.bottom > sr.top ? dr.bottom - sr.top : 0;
    }

    function captureScrollAnchor(scroller) {
      if (!scroller || scroller.scrollTop <= 0 || typeof scroller.getBoundingClientRect !== "function") return null;
      const sr = scroller.getBoundingClientRect();
      if (!sr || !Number.isFinite(sr.top)) return null;
      const effectiveTop = sr.top + stickyDaysOffset(scroller, sr);
      const rows = scroller.querySelectorAll("[data-wb-anchor-key], .wb-agenda-row[data-wb-row-key]");
      const anchors = [];
      for (const row of rows) {
        const rr = row.getBoundingClientRect();
        if (!rr || !Number.isFinite(rr.top) || rr.height <= 0) continue;
        if (rr.bottom > effectiveTop + 1 && rr.top < sr.bottom - 1) {
          const isRowKey = row.hasAttribute("data-wb-row-key");
          anchors.push({
            attr: isRowKey ? "data-wb-row-key" : "data-wb-anchor-key",
            key: isRowKey ? row.dataset.wbRowKey : row.dataset.wbAnchorKey,
            offset: rr.top - sr.top,
          });
        }
      }
      return anchors.length ? { anchors, oldScrollTop: scroller.scrollTop } : null;
    }

    function applyScrollAnchor(scroller, anchor, fallbackTop) {
      if (!scroller) return;
      if (anchor?.anchors?.length && typeof scroller.getBoundingClientRect === "function") {
        scroller.scrollTop = anchor.oldScrollTop;
        const sr = scroller.getBoundingClientRect();
        const deltas = [];
        for (const item of anchor.anchors) {
          const match = scroller.querySelector(`[${item.attr}="${CSS.escape(item.key)}"]`);
          if (!match) continue;
          const rr = match.getBoundingClientRect();
          if (!rr || !Number.isFinite(rr.top) || rr.height <= 0) continue;
          const d = (rr.top - sr.top) - item.offset;
          if (Number.isFinite(d)) deltas.push(d);
        }
        if (deltas.length) {
          deltas.sort((a, b) => a - b);
          const mid = deltas.length >> 1;
          const delta = deltas.length % 2 === 1
            ? deltas[mid]
            : (Math.abs(deltas[mid - 1]) <= Math.abs(deltas[mid]) ? deltas[mid - 1] : deltas[mid]);
          if (Number.isFinite(delta) && Math.abs(delta) > 0.5) {
            scroller.scrollTop = Math.max(0, Math.round(anchor.oldScrollTop + delta));
          }
          programmaticScrollActual = scroller.scrollTop;
          return;
        }
      }
      scroller.scrollTop = fallbackTop;
      programmaticScrollActual = scroller.scrollTop;
    }

    function alignCollapsedToggle(scroller, selector, oldBtnTop) {
      if (!scroller || !selector || typeof scroller.getBoundingClientRect !== "function") return;
      const btn = scroller.querySelector(selector);
      if (!btn || typeof btn.getBoundingClientRect !== "function") return;
      const sr = scroller.getBoundingClientRect();
      const br = btn.getBoundingClientRect();
      if (!sr || !br || !Number.isFinite(br.top) || br.height <= 0) return;
      const safeTop = sr.top + stickyDaysOffset(scroller, sr) + 12;
      const safeBottom = sr.bottom - 12;
      if (br.top >= safeTop && br.bottom <= safeBottom) return;
      const maxTop = Math.max(safeTop, safeBottom - br.height);
      const desiredTop = Math.min(Math.max(Number.isFinite(oldBtnTop) ? oldBtnTop : safeTop, safeTop), maxTop);
      const delta = br.top - desiredTop;
      if (Number.isFinite(delta) && Math.abs(delta) > 0.5) {
        scroller.scrollTop = Math.max(0, Math.round(scroller.scrollTop + delta));
        programmaticScrollActual = scroller.scrollTop;
      }
    }

    function preserveFocus(scope = target) {
      const active = document.activeElement;
      if (!active || !scope || !scope.contains(active)) return null;
      if (active.matches("[data-wb-agenda-day]")) {
        const nav = active.parentElement.className;
        return () => scope.querySelector(`.${nav} [data-wb-agenda-day="${day}"]`);
      }
      if (active.matches(".wb-agenda-search")) return () => scope.querySelector(".wb-agenda-search");
      if (active.id === "wb-agenda-task-heading") return () => scope.querySelector("#wb-agenda-task-heading");
      if (active.dataset.wbTaskFile) return () => scope.querySelector(`[data-wb-task-file="${CSS.escape(active.dataset.wbTaskFile)}"]`);
      if (active.matches("[data-wb-agenda-done]")) {
        const fromBottom = active.dataset.wbAgendaDone === "bottom" || active.classList.contains("wb-agenda-fold");
        return () => scope.querySelector(fromBottom ? ".wb-agenda-fold[data-wb-agenda-done]" : ".wb-agenda-section [data-wb-agenda-done]")
          || scope.querySelector("[data-wb-agenda-done]");
      }
      if (active.dataset.wbSummary) return () => scope.querySelector(`[data-wb-summary="${CSS.escape(active.dataset.wbSummary)}"]`);
      if (active.matches("[data-wb-agenda-later]")) return () => scope.querySelector("[data-wb-agenda-later]");
      if (active.matches("[data-wb-brief-refresh]")) return () => scope.querySelector("[data-wb-brief-refresh]");
      if (active.matches("[data-wb-brief-dismiss]")) return () => scope.querySelector("[data-wb-brief-dismiss]");
      if (active.dataset.wbMoreToggle) {
        const panel = active.dataset.wbMoreToggle;
        return () => scope.querySelector(`[data-wb-more-toggle="${CSS.escape(panel)}"]`);
      }
      if (!active.matches("a[href]")) return null;
      const href = active.getAttribute("href");
      const area = active.closest(".wb-today-grid, .wb-agenda-scroll, .wb-agenda-glance, .wb-triage, .wb-agenda-mobile-glance");
      if (!area) return null;
      const selector = "." + area.classList[0];
      const links = [...area.querySelectorAll("a[href]")].filter((link) => link.getAttribute("href") === href);
      const index = links.indexOf(active);
      return () => [...scope.querySelectorAll(`${selector} a[href]`)].filter((link) => link.getAttribute("href") === href)[index];
    }

    function applyPendingRestore() {
      if (!pendingRestore || !target) return;
      const scroller = scrollEl || target.querySelector(".wb-agenda-scroll");
      const glance = glanceEl || target.querySelector(".wb-agenda-glance");
      const mobileGlance = target.querySelector(".wb-agenda-mobile-glance");
      if (scroller && Number.isFinite(pendingRestore.scrollTop)) {
        scroller.scrollTop = pendingRestore.scrollTop;
        programmaticScrollActual = scroller.scrollTop;
      }
      if (glance && Number.isFinite(pendingRestore.glanceTop)) glance.scrollTop = pendingRestore.glanceTop;
      if (mobileGlance && Number.isFinite(pendingRestore.mobileGlanceLeft)) mobileGlance.scrollLeft = pendingRestore.mobileGlanceLeft;
    }

    function ensurePersistentShell(glanceAria) {
      if (agendaRoot && agendaRoot.parentNode === target && scrollEl && glanceEl) {
        agendaRoot.classList.toggle("is-detail", !!detail);
        if (glanceEl.getAttribute("aria-label") !== glanceAria) glanceEl.setAttribute("aria-label", glanceAria);
        return;
      }
      agendaRoot = document.createElement("div");
      agendaRoot.className = `wb-agenda${detail ? " is-detail" : ""}`;
      scrollEl = document.createElement("div");
      scrollEl.className = "wb-agenda-scroll";
      glanceEl = document.createElement("aside");
      glanceEl.className = "wb-agenda-glance";
      glanceEl.setAttribute("aria-label", glanceAria);
      // One announcement for every line still loading, outside what gets repainted.
      statusEl = document.createElement("p");
      statusEl.className = "visually-hidden";
      statusEl.setAttribute("role", "status");
      triageEl = null;
      lastScrollHTML = lastGlanceHTML = "";
      agendaRoot.append(scrollEl, glanceEl, statusEl);
      target.replaceChildren(agendaRoot);
      if (typeof ResizeObserver === "function") {
        scrollResizeObserver?.disconnect();
        scrollResizeObserver = new ResizeObserver(() => scheduleStickySync());
        scrollResizeObserver.observe(scrollEl);
      }
    }

    function paint({ resetDay = false, focusDetail = false, focusTasks = false, prepared, scrollAction = null } = {}) {
      if (!target) return;
      const prep = prepared || prepare();
      const { now, state, items: { ordered, pending } } = prep;
      const start = dayStart(now, day), end = dayStart(now, day + 1);
      const date = dateAgenda?.from === start.getTime() && day !== 0 ? dateAgenda : null;
      const rows = dayRows(ordered, date?.rows, start, end, day === 1);
      const taskSummary = completionsFirst && day === 0 && !detail ? completedTasks?.() : null;

      if (dailyBrief && day !== 1) {
        const rev = hasDaySummarySupport(state) ? state.day_summary_rev : null;
        const pendingKey = pending ? [...pending.keys()].sort().join("\x1f") : "";
        const curLang = globalThis.DuomuI18n?.getLang?.() || "zh";
        const dateKey = currentBriefDateKey(now);
        const revAppeared = rev !== null && lastBriefRev === null && !dailyBrief.getView(dateKey, day);
        const revChanged = rev !== null && lastBriefRev !== null && rev !== lastBriefRev;
        const pendingChanged = rev !== null && lastBriefPendingSig !== null && pendingKey !== lastBriefPendingSig;
        const langChanged = rev !== null && lastBriefLang !== null && curLang !== lastBriefLang;
        const dateChanged = rev !== null && lastBriefDateKey !== "" && dateKey !== lastBriefDateKey;
        lastBriefRev = rev;
        lastBriefPendingSig = pendingKey;
        lastBriefLang = curLang;
        lastBriefDateKey = dateKey;
        if (revAppeared || revChanged || pendingChanged || langChanged || dateChanged) {
          void dailyBrief.load(dateKey, day, { force: revChanged || pendingChanged || langChanged || dateChanged });
        }
      }

      const tz = readTzKey();
      const sig = displaySignature(prep, rows, taskSummary, tz);
      const minuteKey = Math.floor(now.getTime() / 60_000);
      if (sig === lastDisplaySig && !resetDay && !focusDetail && !focusTasks) {
        inlineCapture?.sync?.(state, tz);
        if (day !== 0 || minuteKey === lastMinuteKey) return;
        const nowLine = target.querySelector(".wb-agenda-now-line");
        if (nowLine) {
          nowLine.textContent = tx("wb.nowMarker", "现在 {time}", { time: timeFormat(now, tz) });
          lastMinuteKey = minuteKey;
          return;
        }
      }
      if (hasRealDOM() && inlineCapture?.isComposing?.() && !resetDay && !focusDetail && !focusTasks) {
        deferredCapturePaint = true;
        inlineCapture.sync?.(state, tz);
        return;
      }
      lastDisplaySig = sig;
      lastMinuteKey = minuteKey;

      const sections = buildSections(prep, rows, taskSummary, tz);

      if (hasRealDOM()) {
        ensurePersistentShell(sections.glanceAria);

        // 1) Update .wb-agenda-scroll independently without touching .wb-triage
        if (sections.scrollInner !== lastScrollHTML || resetDay) {
          const oldTop = scrollEl.scrollTop || 0;
          const oldMobileLeft = scrollEl.querySelector(".wb-agenda-mobile-glance")?.scrollLeft || 0;
          const anchor = !resetDay && !pendingRestore && !scrollAction ? captureScrollAnchor(scrollEl) : null;
          const focused = preserveFocus(scrollEl);
          inlineCapture?.beforeRepaint?.();
          scrollEl.innerHTML = lastScrollHTML = sections.scrollInner;
          inlineCapture?.attach?.(scrollEl.querySelector("[data-wb-cap-slot]"), state, tz);
          syncInlineControls();
          if (resetDay) {
            pendingRestore = null;
            scrollEl.scrollTop = 0;
            programmaticScrollActual = scrollEl.scrollTop;
          } else if (pendingRestore) {
            applyPendingRestore();
          } else if (scrollAction?.kind === "expand") {
            scrollEl.scrollTop = oldTop;
            programmaticScrollActual = scrollEl.scrollTop;
          } else if (scrollAction?.kind === "collapse") {
            scrollEl.scrollTop = oldTop;
            programmaticScrollActual = scrollEl.scrollTop;
            alignCollapsedToggle(scrollEl, scrollAction.selector, scrollAction.oldBtnTop);
          } else {
            applyScrollAnchor(scrollEl, anchor, oldTop);
          }
          const mobileGlance = scrollEl.querySelector(".wb-agenda-mobile-glance");
          if (mobileGlance && !pendingRestore) mobileGlance.scrollLeft = oldMobileLeft;
          if (!focusDetail && !focusTasks) focused?.()?.focus({ preventScroll: true });
        } else if (pendingRestore) {
          applyPendingRestore();
          inlineCapture?.sync?.(state, tz);
        } else {
          inlineCapture?.sync?.(state, tz);
        }

        // 2) Update .wb-agenda-glance independently
        if (sections.glanceInner !== lastGlanceHTML) {
          const oldTop = glanceEl.scrollTop || 0;
          const focused = preserveFocus(glanceEl);
          glanceEl.innerHTML = lastGlanceHTML = sections.glanceInner;
          glanceEl.scrollTop = pendingRestore && Number.isFinite(pendingRestore.glanceTop) ? pendingRestore.glanceTop : oldTop;
          if (!focusDetail && !focusTasks) focused?.()?.focus({ preventScroll: true });
        }

        const status = sections.glanceWaiting ? tx("common.loading", "加载中…") : "";
        if (statusEl.textContent !== status) statusEl.textContent = status;

        // 3) Update or patch .wb-triage in-place (preserving #wb-triage-draft node & IME!)
        if (detail) {
          if (!triageEl || triageEl.parentNode !== agendaRoot) {
            triageEl = document.createElement("section");
            triageEl.className = "wb-triage";
            triageEl.setAttribute("tabindex", "-1");
            triageEl.setAttribute("aria-labelledby", "wb-triage-title");
            agendaRoot.append(triageEl);
          }
          if (typeof window.duomuWorkbenchTriage.patch === "function") {
            window.duomuWorkbenchTriage.patch(triageEl, { esc, ico, item: sections.triageItem, tz });
          } else {
            triageEl.innerHTML = window.duomuWorkbenchTriage.render({ esc, ico, item: sections.triageItem, tz });
          }
        } else if (triageEl) {
          triageEl.remove();
          triageEl = null;
        }

        updateMore();
        if (focusDetail) triageEl?.focus({ preventScroll: true });
        else if (focusTasks) {
          const heading = scrollEl.querySelector("#wb-agenda-task-heading");
          scrollEl.querySelector(".wb-agenda-task-results")?.scrollIntoView({ block: "start" });
          heading?.focus({ preventScroll: true });
        }
        return;
      }

      // Fallback for minimal string-only DOM mocks in unit tests
      const html = `<div class="wb-agenda${detail ? " is-detail" : ""}">
        <div class="wb-agenda-scroll">${sections.scrollInner}</div>
        ${sections.glanceFull}
        ${detail ? window.duomuWorkbenchTriage.render({ esc, ico, item: sections.triageItem, tz }) : ""}
      </div>`;
      if (html === lastHTML && !resetDay) return;
      const offsets = scrollState();
      const focused = preserveFocus();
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
      for (const quote of target.querySelectorAll(".wb-triage details[data-wb-triage-quote]")) {
        quote.open = openQuotes.has(quote.dataset.wbTriageQuote);
      }
      for (const [selector, top, left] of offsets) {
        const node = target.querySelector(selector);
        if (!node) continue;
        if (!(resetDay && selector === ".wb-agenda-scroll")) node.scrollTop = top;
        node.scrollLeft = left;
      }
      if (pendingRestore) applyPendingRestore();
      updateMore();
      if (focusDetail) target.querySelector(".wb-triage")?.focus({ preventScroll: true });
      else if (focusTasks) {
        const heading = target.querySelector("#wb-agenda-task-heading");
        target.querySelector(".wb-agenda-task-results")?.scrollIntoView({ block: "start" });
        heading?.focus({ preventScroll: true });
      } else focused?.()?.focus({ preventScroll: true });
    }

    function handleScroll(event) {
      const scroller = scrollEl || target?.querySelector(".wb-agenda-scroll");
      if (!scroller || event.target !== scroller) return;
      scheduleStickySync();
      if (programmaticScrollActual !== null && Math.abs((scroller.scrollTop || 0) - programmaticScrollActual) <= 2) {
        return;
      }
      programmaticScrollActual = null;
      if (pendingRestore) pendingRestore = null;
    }
    function handleUserScrollIntent() {
      programmaticScrollActual = null;
      pendingRestore = null;
    }

    function toggleSummary(row) {
      const id = row.dataset.wbSummary;
      if (!openSummaries.delete(id)) openSummaries.add(id);
      paint();
    }

    function handleKeydown(event) {
      if (event.key !== "Enter" && event.key !== " ") return;
      const row = event.target.closest?.("[data-wb-summary][role=button]");
      if (!row) return;
      event.preventDefault();
      toggleSummary(row);
    }

    function handleClick(event) {
      const task = event.target.closest("[data-wb-task-file]");
      if (task && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) {
        event.preventDefault();
        openTaskFile(task.dataset.wbTaskFile);
        return;
      }
      const moreBtn = event.target.closest("[data-wb-more-toggle]");
      if (moreBtn) {
        const key = moreBtn.dataset.wbMoreToggle;
        const wasOpen = openPanels.has(key);
        const oldBtnTop = typeof moreBtn.getBoundingClientRect === "function" ? moreBtn.getBoundingClientRect().top : NaN;
        if (wasOpen) openPanels.delete(key);
        else openPanels.add(key);
        paint({
          scrollAction: wasOpen
            ? { kind: "collapse", selector: `[data-wb-more-toggle="${CSS.escape(key)}"]`, oldBtnTop }
            : { kind: "expand" },
        });
        return;
      }
      const nav = event.target.closest("[data-wb-agenda-day]");
      if (nav) {
        day = Number(nav.dataset.wbAgendaDay);
        briefOpen = false;
        pendingRestore = null;
        paint({ resetDay: true });
        loadDateAgenda();
        if (hasDaySummarySupport(snapshot?.())) dailyBrief?.load(currentBriefDateKey(), day);
        if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      } else if (event.target.closest("[data-wb-agenda-done]")) {
        const doneBtn = event.target.closest("[data-wb-agenda-done]");
        const wasExpanded = !hideDone;
        const fromBottom = doneBtn.dataset.wbAgendaDone === "bottom";
        const oldBtnTop = typeof doneBtn.getBoundingClientRect === "function" ? doneBtn.getBoundingClientRect().top : NaN;
        hideDone = !hideDone;
        paint({
          scrollAction: wasExpanded
            ? { kind: "collapse", selector: fromBottom ? ".wb-agenda-fold[data-wb-agenda-done]" : ".wb-agenda-section [data-wb-agenda-done]", oldBtnTop }
            : { kind: "expand" },
        });
      } else if (event.target.closest("[data-wb-agenda-later]")) {
        const laterBtn = event.target.closest("[data-wb-agenda-later]");
        const wasOpen = futureOpen;
        const oldBtnTop = typeof laterBtn.getBoundingClientRect === "function" ? laterBtn.getBoundingClientRect().top : NaN;
        futureOpen = !futureOpen;
        paint({
          scrollAction: wasOpen
            ? { kind: "collapse", selector: "[data-wb-agenda-later]", oldBtnTop }
            : { kind: "expand" },
        });
      } else if (event.target.closest("[data-wb-summary][role=button]")) {
        toggleSummary(event.target.closest("[data-wb-summary]"));
      } else if (event.target.closest("[data-wb-agenda-brief]")) {
        briefOpen = true;
        paint();
        target.querySelector(".wb-agenda-brief p")?.focus({ preventScroll: true });
      } else if (event.target.closest("[data-wb-brief-refresh]")) {
        void dailyBrief?.refresh(currentBriefDateKey(), day);
      } else if (event.target.closest("[data-wb-brief-dismiss]")) {
        const btn = event.target.closest("[data-wb-brief-dismiss]");
        void dailyBrief?.dismissHint(currentBriefDateKey(), day, btn.dataset.wbBriefDismiss || "unconfigured");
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
      if (pendingRestore) {
        applyPendingRestore();
        pendingRestore = null;
      }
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

    function captureState() {
      if (!target) return null;
      const scroller = scrollEl || target.querySelector(".wb-agenda-scroll");
      const glance = glanceEl || target.querySelector(".wb-agenda-glance");
      const mobileGlance = target.querySelector(".wb-agenda-mobile-glance");
      return {
        day,
        briefOpen,
        hideDone,
        futureOpen,
        openPanels: [...openPanels],
        scrollTop: scroller?.scrollTop || 0,
        glanceTop: glance?.scrollTop || 0,
        mobileGlanceLeft: mobileGlance?.scrollLeft || 0,
      };
    }

    function applyRestoreState(restore) {
      if (!restore) return;
      day = Number.isInteger(restore.day) ? restore.day : 0;
      briefOpen = !!restore.briefOpen;
      hideDone = restore.hideDone !== undefined ? !!restore.hideDone : true;
      futureOpen = !!restore.futureOpen;
      openPanels = new Set(Array.isArray(restore.openPanels) ? restore.openPanels : []);
      pendingRestore = restore;
      programmaticScrollActual = null;
    }

    function startClock() {
      clock = setInterval(() => {
        if (document.hidden) return;
        paint();
        loadTimers();
        loadDateAgenda();
        loadClosed();
        if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      }, 60_000);
    }

    // The phone keeps today's page while another tab is open. Only the plain
    // page is kept: other days and unfolded parts start over, as after hide().
    function park() {
      if (!target || detail || completionsFirst || day !== 0 || briefOpen || !hideDone || futureOpen) return false;
      clearInterval(clock);
      clock = null;
      return true;
    }
    function resume() {
      if (!target || clock) return;
      startClock();
      loadTimers();
      loadClosed();
      if (hasDaySummarySupport(snapshot?.())) dailyBrief?.load(currentBriefDateKey(), day);
    }

    function retryBriefIfStale(state = snapshot?.(), { minGapMs = 0 } = {}) {
      if (!target || !clock || document.hidden) return;
      if (day !== 1 && hasDaySummarySupport(state)) {
        void dailyBrief?.retryStale?.(currentBriefDateKey(), day, { minGapMs });
      }
    }
    function handleBriefOnline() { retryBriefIfStale(snapshot?.(), { minGapMs: 0 }); }
    function handleBriefVisibility() { if (!document.hidden) retryBriefIfStale(snapshot?.(), { minGapMs: 0 }); }

    function show(main, config, detailID = "", focusCompleted = false, prepared, restore = null) {
      if (target && target !== main) hide();
      const newTarget = !target;
      let restoredSameShell = false;
      if (newTarget) {
        target = main;
        target.addEventListener("click", handleClick);
        target.addEventListener("keydown", handleKeydown);
        target.addEventListener("scroll", handleScroll, { capture: true, passive: true });
        target.addEventListener("wheel", handleUserScrollIntent, { capture: true, passive: true });
        target.addEventListener("touchstart", handleUserScrollIntent, { capture: true, passive: true });
        target.addEventListener("pointerdown", handleUserScrollIntent, { capture: true, passive: true });
        window.addEventListener("resize", handleViewportResize);
        window.visualViewport?.addEventListener?.("resize", handleViewportResize);
        window.addEventListener?.("online", handleBriefOnline);
        document.addEventListener?.("visibilitychange", handleBriefVisibility);
        if (restore) applyRestoreState(restore);
        startClock();
      } else if (restore && !focusCompleted) {
        applyRestoreState(restore);
        restoredSameShell = true;
      }
      const focusDetail = !!detailID && detailID !== detail;
      const focusTasks = focusCompleted && !completionsFirst;
      completionsFirst = focusCompleted;
      if (focusTasks) { day = 0; pendingRestore = null; }
      cfg = config;
      detail = detailID;
      paint({ focusDetail, focusTasks, prepared });
      if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      if (newTarget) {
        loadTimers();
        loadClosed();
        if (hasDaySummarySupport(prepared?.state || snapshot?.())) dailyBrief?.load(currentBriefDateKey(), day);
        if (day !== 0) loadDateAgenda();
      } else if (restoredSameShell && day !== 0) {
        loadDateAgenda();
        if (hasDaySummarySupport(prepared?.state || snapshot?.())) dailyBrief?.load(currentBriefDateKey(), day);
      }
    }

    function hide() {
      request?.abort();
      request = null;
      dateRequest?.abort();
      dateRequest = dateAgenda = null;
      filesRequest?.abort();
      filesRequest = null;
      dailyBrief?.reset();
      lastBriefRev = lastBriefPendingSig = lastBriefLang = null;
      lastBriefDateKey = "";
      files = [];
      filesState = "loading";
      target?.removeEventListener("click", handleClick);
      target?.removeEventListener("keydown", handleKeydown);
      target?.removeEventListener("scroll", handleScroll, { capture: true, passive: true });
      target?.removeEventListener("wheel", handleUserScrollIntent, { capture: true, passive: true });
      target?.removeEventListener("touchstart", handleUserScrollIntent, { capture: true, passive: true });
      target?.removeEventListener("pointerdown", handleUserScrollIntent, { capture: true, passive: true });
      window.removeEventListener("resize", handleViewportResize);
      window.visualViewport?.removeEventListener?.("resize", handleViewportResize);
      scrollResizeObserver?.disconnect();
      scrollResizeObserver = null;
      if (stickyFrame && typeof window.cancelAnimationFrame === "function") window.cancelAnimationFrame(stickyFrame);
      stickyFrame = 0;
      window.removeEventListener?.("online", handleBriefOnline);
      document.removeEventListener?.("visibilitychange", handleBriefVisibility);
      clearInterval(clock);
      clock = null;
      inlineCapture?.detach?.();
      target = cfg = null;
      agendaRoot = scrollEl = glanceEl = statusEl = triageEl = null;
      lastHTML = lastScrollHTML = lastGlanceHTML = lastDisplaySig = detail = "";
      lastMinuteKey = -1;
      pendingRestore = null;
      programmaticScrollActual = null;
      completionsFirst = false;
      day = 0;
      briefOpen = false;
      hideDone = true;
      futureOpen = false;
      openPanels = new Set();
      openSummaries = new Set();
      timerState = "loading";
      timers = [];
    }

    return {
      show, hide, park, resume, prepare, captureState,
      prefetchBrief() {
        return dailyBrief && day !== 1 && hasDaySummarySupport(snapshot?.())
          ? dailyBrief.load(currentBriefDateKey(), day)
          : null;
      },
      invalidateBrief() {
        dailyBrief?.invalidate?.();
      },
      resetCapture() {
        inlineCapture?.reset?.();
      },
      reloadTimers() {
        if (!target) return;
        void loadTimers(true);
        if (day !== 0) void loadDateAgenda(true);
      },
      refresh(prepared) {
        paint({ prepared });
        retryBriefIfStale(prepared?.state || snapshot?.(), { minGapMs: 30_000 });
        if (target && completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
      },
    };
  }

  window.duomuWorkbenchToday = { mount };
})();
