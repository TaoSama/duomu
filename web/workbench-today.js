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
  const GLANCE_COLD_TIMEOUT_MS = 4000;

  function supersededExtensionKeys(cfg) {
    const webKeys = new Set();
    const modules = Array.isArray(cfg?.modules) ? cfg.modules : [];
    const exts = Array.isArray(cfg?.extensions) ? cfg.extensions : [];
    const byName = new Map();
    for (const ext of exts) {
      if (!ext?.capabilities?.includes("render")) continue;
      const name = String(ext.extension || ext.name || "").trim().toLowerCase();
      if (!name) continue;
      const list = byName.get(name) || [];
      list.push(ext);
      byName.set(name, list);
    }
    for (const m of modules) {
      if (m.kind !== "web") continue;
      const matches = byName.get(String(m.title || "").trim().toLowerCase());
      if (matches && matches.length === 1 && matches[0].key) webKeys.add(matches[0].key);
    }
    return webKeys;
  }

  function expectedSummarySource(module, cfg, webKeys) {
    if (!module) return "";
    if (module.kind === "extension" && module.ext_view?.state === "ready" && module.ext_view.capabilities?.includes("render")) {
      if (webKeys?.has(module.extension)) return "";
      return "extension";
    }
    if (module.kind === "web" && module.open_web_id) return "extension";
    if (module.kind === "web" && Array.isArray(cfg?.extensions)) {
      const titleLower = String(module.title || "").trim().toLowerCase();
      const matches = cfg.extensions.filter((ext) =>
        ext?.capabilities?.includes("render") && String(ext.extension || ext.name || "").trim().toLowerCase() === titleLower);
      if (matches.length === 1) return "extension";
    }
    if (module.kind === "web" && module.feed && (module.share === "read" || module.share === "keep")) {
      return "feed";
    }
    return "";
  }

  function mount({ api, esc, ico, snapshot, arrange, completedTasks, loadCompletedTasks, openTaskFile }) {
    const { messagesPath } = window.duomuWorkbenchShell;
    let target = null, cfg = null, detail = "", day = 0, briefOpen = false, hideDone = true;
    let futureOpen = false, request = null, timerState = "loading", timerRefreshErr = false, timers = [], lastHTML = "", clock = null;
    let dateRequest = null, dateAgenda = null;
    let files = [], filesRequest = null, filesState = "loading", filesRefreshErr = false;
    let glanceColdTimer = null, glanceColdTimedOut = false;
    let inboxColdTimer = null, inboxColdTimedOut = false;
    let completionsFirst = false;
    let openPanels = new Set();
    let lastDisplaySig = "", lastMinuteKey = -1;
    let agendaRoot = null, scrollEl = null, glanceEl = null, triageEl = null;
    let lastScrollHTML = "", lastGlanceHTML = "";
    let pendingRestore = null, programmaticScrollActual = null;

    const hasRealDOM = () => !!(target && typeof document?.createElement === "function" && typeof target.replaceChildren === "function");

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
        ? `<button type="button" class="wb-agenda-row is-done wb-agenda-fold" data-wb-agenda-done aria-expanded="false">
             <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-row-body">${tx("wb.completedFold", "已完成 {n} 条", { n: completed })}</span>
           </button>`
        : "";
      const marker = day === 0 ? `<div class="wb-agenda-now">
        <span></span><span class="wb-agenda-rail" aria-hidden="true"></span><span class="wb-agenda-now-line">${tx("wb.nowMarker", "现在 {time}", { time: timeFormat(now, tz) })}</span>
      </div>` : "";
      return `<section aria-labelledby="wb-agenda-timeline">
        <div class="wb-agenda-section"><h2 id="wb-agenda-timeline">${tx("wb.timelineTitle", "时间线")}</h2>
          ${completed ? `<button type="button" data-wb-agenda-done aria-expanded="${!hideDone}">${hideDone ? tx("wb.expandDone", "展开已完成") : tx("wb.collapseDone", "收起已完成")}</button>` : ""}
        </div>
        <div class="wb-agenda-timeline">${past.map((row) => rowHTML(row, false, tz)).join("")}${fold}${marker}${future.map((row) => rowHTML(row, false, tz)).join("")}</div>
        ${rows.length ? "" : `<p class="wb-agenda-empty">${tx("wb.emptyTimeline", "暂无这天的时间线条目")}</p>`}
      </section>`;
    }

    function activeCount(state) {
      return state.workers.filter((worker) => !worker.ended && busyStatuses.has(worker.status)).length;
    }

    function glanceData(state, pending) {
      const summaries = day === 0 && !detail ? state.moduleSummaries : null;
      const summaryState = day === 0 && !detail ? state.summaryState : null;
      const webKeys = supersededExtensionKeys(cfg);
      const domain = arrange(cfg).map((group) => {
        const rows = (Array.isArray(state.metrics?.[group.id]) ? state.metrics[group.id] : [])
          .filter((reading) => typeof reading?.label === "string" && (reading.loading || typeof reading.value === "string" || Number.isFinite(reading.value)))
          .map((reading) => ({
            title: compact(reading.label, 26),
            value: reading.loading ? "" : compact(String(reading.value), 30),
            href: reading.loading ? "" : (/^#\//.test(reading.href || "") ? reading.href : ""),
            linkKey: reading.loading ? "" : (Object.hasOwn(window.duomuWorkbench.LINKS, reading.linkKey) ? reading.linkKey : ""),
            tone: reading.tone,
            empty: !!reading.empty,
            loading: !!reading.loading,
          }))
          .filter((reading) => reading.title && (reading.loading || reading.value));

        const modSummaries = summaries ? group.modules.flatMap((module) => {
          const summary = summaries[module.id];
          const wash = window.duomuWorkbenchCollage?.washName?.(module) || "";
          const title = globalThis.DuomuI18n?.localizeWbModuleTitle?.(module) || module.title;
          if (summary?.text) {
            return [{ title, value: summary.text, empty: summary.empty, summary: true, wash }];
          }
          if (!summaryState) return [];
          const src = expectedSummarySource(module, cfg, webKeys);
          if (!src) return [];
          const st = summaryState[src];
          if (st === "loading") {
            return [{ title, value: "", summary: true, loading: true, wash }];
          }
          if (st === "error") {
            return [{ title, value: tx("wb.summaryErr", "暂时无法读取"), empty: true, summary: true, wash }];
          }
          if (st === "ready") {
            // Backend intentionally omitted this module (e.g. unreadable feed);
            // keep a neutral dash so we never assert "no records" or collapse upward.
            return [{ title, value: "—", empty: true, summary: true, wash }];
          }
          return [];
        }) : [];
        return {
          id: group.id,
          title: globalThis.DuomuI18n?.localizeWbGroupTitle?.(group) || group.title,
          rows,
          summaries: modSummaries,
        };
      }).filter((group) => group.rows.length || group.summaries.length);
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
      const swatch = row.wash && window.duomuWorkbenchCollage?.washStyle
        ? `<span class="wb-glance-swatch" style="${window.duomuWorkbenchCollage.washStyle(row.wash)}" aria-hidden="true"></span>`
        : "";
      if (row.loading) {
        return `<span class="wb-agenda-reading${row.summary ? " is-module-summary" : ""} is-loading" aria-busy="true">
        <span>${swatch}${esc(row.title)}</span><span class="skel-line wb-skel-inline" aria-hidden="true"></span>
      </span>`;
      }
      const tag = row.href ? "a" : "span";
      return `<${tag} class="wb-agenda-reading${row.summary ? " is-module-summary" : ""}"${row.href ? ` href="${esc(row.href)}"` : ""}${row.linkKey ? ` data-wb-link="${esc(row.linkKey)}"` : ""}>
        <span>${swatch}${esc(row.title)}</span><span${row.empty ? ' class="muted"' : ""}${row.tone ? ` data-tone="${esc(row.tone)}"` : ""}${row.summary ? ` title="${esc(row.value)}"` : ""}>${esc(row.value)}</span>
      </${tag}>`;
    }

    function shouldHoldColdGlance(state) {
      if (day !== 0 || detail || glanceColdTimedOut || state?.readoutsSettled) return false;
      return state?.summaryState?.extension === "loading" ||
        state?.summaryState?.feed === "loading" ||
        (Array.isArray(state?.nativePending) && state.nativePending.length > 0) ||
        (Array.isArray(state?.sourcePending) && state.sourcePending.length > 0);
    }

    function syncColdGlanceTimer(holding) {
      if (holding) {
        if (!glanceColdTimer && typeof setTimeout === "function") {
          glanceColdTimer = setTimeout(() => {
            glanceColdTimer = null;
            glanceColdTimedOut = true;
            paint();
          }, GLANCE_COLD_TIMEOUT_MS);
        }
      } else if (glanceColdTimer) {
        if (typeof clearTimeout === "function") clearTimeout(glanceColdTimer);
        glanceColdTimer = null;
      }
    }

    function shouldHoldInboxBelow(state) {
      return day === 0 && !detail && state?.inboxState === "loading" && !inboxColdTimedOut;
    }

    function syncInboxColdTimer(holding) {
      if (holding) {
        if (!inboxColdTimer && typeof setTimeout === "function") {
          inboxColdTimer = setTimeout(() => {
            inboxColdTimer = null;
            inboxColdTimedOut = true;
            paint();
          }, GLANCE_COLD_TIMEOUT_MS);
        }
      } else if (inboxColdTimer) {
        if (typeof clearTimeout === "function") clearTimeout(inboxColdTimer);
        inboxColdTimer = null;
      }
    }

    function glanceSkeletonHTML(glance) {
      const groups = glance.length ? glance : [{ rows: [1, 2, 3], summaries: [] }, { rows: [1, 2], summaries: [] }];
      return `<div class="wb-glance-skel" aria-busy="true">${groups.map((group) => {
        const count = Math.max(2, Math.min(5, (group.rows?.length || 0) + (group.summaries?.length || 0)));
        return `<div class="wb-glance-skel-group">
          <span class="skel-line wb-glance-skel-head" aria-hidden="true"></span>
          ${`<div class="wb-glance-skel-row" aria-hidden="true"><span class="skel-line"></span><span class="skel-line short"></span></div>`.repeat(count)}
        </div>`;
      }).join("")}</div>`;
    }

    function glanceInnerHTML(glance, holdCold = false) {
      if (holdCold) return glanceSkeletonHTML(glance);
      return glance.map((group) =>
        `<section><h2>${esc(group.title)}</h2>${[...group.rows, ...group.summaries].map(readingHTML).join("")}</section>`
      ).join("");
    }

    function glanceHTML(glance, holdCold = false) {
      return `<aside class="wb-agenda-glance" aria-label="${esc(tx("wb.glanceAria", "一眼概览"))}">${glanceInnerHTML(glance, holdCold)}</aside>`;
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
      const pendingSentence = least + (earlier ? tx("wb.briefEarlier", '，另有 <a href="#/collie">{n} 件较早的事</a>待确认。', { n: earlier }) : end);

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
        if (day !== 1 && timerRefreshErr) {
          scheduleSentence += tx("wb.briefTimersStale", "（最新定时暂时无法刷新）");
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
      return `<section class="wb-agenda-brief${briefOpen ? " is-expanded" : ""}" aria-label="${esc(tx("wb.briefAria", "Duomu 概况"))}">
        <div class="wb-agenda-brief-label">${briefPaw}<span>${briefTitles[day + 1]}</span></div>
        <p tabindex="-1">${pendingSentence}<br>${scheduleSentence}${activitySentence ? "<br>" + activitySentence + end : ""}</p>
        <button type="button" data-wb-agenda-brief aria-expanded="${briefOpen}" hidden>${tx("common.more", "更多")}</button>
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
        timerState, timerRefreshErr, filesState, filesRefreshErr, cut,
        items.sig || "",
        date ? [
          date.from,
          date.state,
          listSig(date.rows, (r) => `${r?.id || ""}|${r?.key || ""}|${r?.kind || ""}|${r?.at || ""}|${r?.title || ""}|${r?.source || ""}|${r?.sourceKind || ""}|${r?.href || ""}|${r?.link || ""}|${r?.tag || ""}|${r?.suggestion || ""}|${r?.action || ""}|${r?.actionHref || ""}`),
        ] : null,
        [...openPanels].sort(),
        cfg?.groups?.map((g) => [g.id, g.title]),
        cfg?.modules?.map((m) => [m.id, m.title, m.group]),
        state.metrics || null,
        day === 0 && !detail ? (state.moduleSummaries || null) : null,
        day === 0 && !detail ? (state.summaryState || null) : null,
        state.nativePending || null,
        state.nativeFailed || null,
        state.sourcePending || null,
        shouldHoldColdGlance(state),
        shouldHoldInboxBelow(state),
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
      const holdColdGlance = shouldHoldColdGlance(state);
      syncColdGlanceTimer(holdColdGlance);
      const holdInboxBelow = shouldHoldInboxBelow(state);
      syncInboxColdTimer(holdInboxBelow);
      const scrollInner = `${daysHTML("wb-agenda-mobile-days")}
          <div class="wb-agenda-page">
            <header class="wb-agenda-head"><h1>${dateText(start, tz)}</h1>${daysHTML("wb-agenda-days")}
              <button type="button" class="icon-btn wb-icon-btn wb-agenda-search" data-wb-switch aria-label="${esc(tx("wb.searchOrRun", "搜索或执行"))}" aria-haspopup="dialog">${ico("search")}</button>
            </header>
            <p class="wb-agenda-sub">${sub}</p>
            ${day === 0 ? `${mobileGlanceHTML(glance)}<a class="wb-agenda-capture" href="#/collie" aria-label="${esc(tx("wb.captureAria", "打开 Duomu 对话"))}">${ico("plus")}<span>${tx("wb.captureText", "记一笔、加个待办，或者问 Duomu")}</span></a>` : ""}
            ${taskResults}
            ${briefHTML(rows, active, now, future, state, date?.state || "loading", tz)}
            ${day === 0 ? window.duomuWorkbenchTodayStatus.render({ esc, ico, rows, pending, state, now, detail,
              outcomes: outcomeItems(state, outcomeFiles, start, end), filesState, filesRefreshErr, holdInboxBelow, openPanels, tz }) : ""}
            ${holdInboxBelow ? "" : timelineHTML(rows, now, tz)}
            ${!holdInboxBelow && future.length ? `<section class="wb-agenda-later">
              <button type="button" class="wb-agenda-later-toggle" data-wb-agenda-later aria-expanded="${futureOpen}" aria-controls="wb-agenda-upcoming">
                ${tx("wb.laterCount", "明天及以后 {n} 项", { n: future.length })}${ico("chevron-right")}
              </button>
              <div id="wb-agenda-upcoming" class="wb-agenda-timeline"${futureOpen ? "" : " hidden"}>${futureOpen ? future.map((row) => rowHTML(row, true, tz)).join("") : ""}</div>
            </section>` : ""}
          </div>`;
      return {
        scrollInner,
        glanceInner: glanceInnerHTML(glance, holdColdGlance),
        glanceAria: tx("wb.glanceAria", "一眼概览"),
        glanceFull: glanceHTML(glance, holdColdGlance),
        triageItem: detail ? pending.get(detail) : null,
      };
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

    function captureScrollAnchor(scroller) {
      if (!scroller || scroller.scrollTop <= 0 || typeof scroller.getBoundingClientRect !== "function") return null;
      const sr = scroller.getBoundingClientRect();
      if (!sr || !Number.isFinite(sr.top)) return null;
      const rows = scroller.querySelectorAll(".wb-agenda-row[data-wb-row-key]");
      for (const row of rows) {
        const rr = row.getBoundingClientRect();
        if (rr && Number.isFinite(rr.top) && rr.bottom > sr.top + 1) {
          return { key: row.dataset.wbRowKey, offset: rr.top - sr.top, oldScrollTop: scroller.scrollTop };
        }
      }
      return null;
    }

    function applyScrollAnchor(scroller, anchor, fallbackTop) {
      if (!scroller) return;
      if (anchor && typeof scroller.getBoundingClientRect === "function") {
        scroller.scrollTop = anchor.oldScrollTop;
        const match = scroller.querySelector(`.wb-agenda-row[data-wb-row-key="${CSS.escape(anchor.key)}"]`);
        if (match) {
          const sr = scroller.getBoundingClientRect();
          const rr = match.getBoundingClientRect();
          const delta = (rr.top - sr.top) - anchor.offset;
          if (Number.isFinite(delta) && Math.abs(delta) > 0.5) {
            scroller.scrollTop = Math.max(0, Math.round(anchor.oldScrollTop + delta));
            programmaticScrollActual = scroller.scrollTop;
            return;
          }
        }
      }
      scroller.scrollTop = fallbackTop;
      programmaticScrollActual = scroller.scrollTop;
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
      if (active.matches("[data-wb-agenda-done]")) return () => scope.querySelector("[data-wb-agenda-done]");
      if (active.matches("[data-wb-agenda-later]")) return () => scope.querySelector("[data-wb-agenda-later]");
      if (active.matches("[data-wb-agenda-panel] > summary")) {
        const panel = active.parentElement.dataset.wbAgendaPanel;
        return () => scope.querySelector(`[data-wb-agenda-panel="${panel}"] > summary`);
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
      triageEl = null;
      lastScrollHTML = lastGlanceHTML = "";
      agendaRoot.append(scrollEl, glanceEl);
      target.replaceChildren(agendaRoot);
    }

    function paint({ resetDay = false, focusDetail = false, focusTasks = false, prepared } = {}) {
      if (!target) return;
      const prep = prepared || prepare();
      const { now, state, items: { ordered } } = prep;
      const start = dayStart(now, day), end = dayStart(now, day + 1);
      const date = dateAgenda?.from === start.getTime() && day !== 0 ? dateAgenda : null;
      const rows = dayRows(ordered, date?.rows, start, end, day === 1);
      const taskSummary = completionsFirst && day === 0 && !detail ? completedTasks?.() : null;

      const tz = readTzKey();
      const sig = displaySignature(prep, rows, taskSummary, tz);
      const minuteKey = Math.floor(now.getTime() / 60_000);
      if (sig === lastDisplaySig && !resetDay && !focusDetail && !focusTasks) {
        if (day !== 0 || minuteKey === lastMinuteKey) return;
        const nowLine = target.querySelector(".wb-agenda-now-line");
        if (nowLine) {
          nowLine.textContent = tx("wb.nowMarker", "现在 {time}", { time: timeFormat(now, tz) });
          lastMinuteKey = minuteKey;
          return;
        }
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
          const anchor = !resetDay && !pendingRestore ? captureScrollAnchor(scrollEl) : null;
          const focused = preserveFocus(scrollEl);
          scrollEl.innerHTML = lastScrollHTML = sections.scrollInner;
          for (const panel of scrollEl.querySelectorAll("[data-wb-agenda-panel]")) {
            panel.open = openPanels.has(panel.dataset.wbAgendaPanel);
          }
          if (resetDay) {
            pendingRestore = null;
            scrollEl.scrollTop = 0;
            programmaticScrollActual = scrollEl.scrollTop;
          } else if (pendingRestore) {
            applyPendingRestore();
          } else {
            applyScrollAnchor(scrollEl, anchor, oldTop);
          }
          const mobileGlance = scrollEl.querySelector(".wb-agenda-mobile-glance");
          if (mobileGlance && !pendingRestore) mobileGlance.scrollLeft = oldMobileLeft;
          if (!focusDetail && !focusTasks) focused?.()?.focus({ preventScroll: true });
        } else if (pendingRestore) {
          applyPendingRestore();
        }

        // 2) Update .wb-agenda-glance independently
        if (sections.glanceInner !== lastGlanceHTML) {
          const oldTop = glanceEl.scrollTop || 0;
          const focused = preserveFocus(glanceEl);
          glanceEl.innerHTML = lastGlanceHTML = sections.glanceInner;
          glanceEl.scrollTop = pendingRestore && Number.isFinite(pendingRestore.glanceTop) ? pendingRestore.glanceTop : oldTop;
          if (!focusDetail && !focusTasks) focused?.()?.focus({ preventScroll: true });
        }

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
      if (pendingRestore) applyPendingRestore();
      updateMore();
      if (focusDetail) target.querySelector(".wb-triage")?.focus({ preventScroll: true });
      else if (focusTasks) {
        const heading = target.querySelector("#wb-agenda-task-heading");
        target.querySelector(".wb-agenda-task-results")?.scrollIntoView({ block: "start" });
        heading?.focus({ preventScroll: true });
      } else focused?.()?.focus({ preventScroll: true });
    }

    function handleToggle(event) {
      const panel = event.target?.dataset?.wbAgendaPanel;
      if (!panel) return;
      if (event.target.open) openPanels.add(panel);
      else openPanels.delete(panel);
      paint();
    }

    function handleScroll(event) {
      const scroller = scrollEl || target?.querySelector(".wb-agenda-scroll");
      if (!scroller || event.target !== scroller) return;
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
        pendingRestore = null;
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
        timerRefreshErr = false;
      } catch (err) {
        if (request !== controller || controller.signal.aborted) return;
        console.warn("reading workbench timers:", err);
        if (timerState !== "ready") timerState = "error";
        else timerRefreshErr = true;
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
        filesRefreshErr = false;
      } catch (err) {
        if (filesRequest !== controller || controller.signal.aborted) return;
        console.warn("reading closed workbench tasks:", err);
        if (filesState !== "ready") filesState = "error";
        else filesRefreshErr = true;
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

    function show(main, config, detailID = "", focusCompleted = false, prepared, restore = null) {
      if (target && target !== main) hide();
      const newTarget = !target;
      let restoredSameShell = false;
      if (newTarget) {
        target = main;
        target.addEventListener("click", handleClick);
        target.addEventListener("toggle", handleToggle, true);
        target.addEventListener("scroll", handleScroll, { capture: true, passive: true });
        target.addEventListener("wheel", handleUserScrollIntent, { capture: true, passive: true });
        target.addEventListener("touchstart", handleUserScrollIntent, { capture: true, passive: true });
        target.addEventListener("pointerdown", handleUserScrollIntent, { capture: true, passive: true });
        window.addEventListener("resize", updateMore);
        if (restore) applyRestoreState(restore);
        clock = setInterval(() => {
          if (document.hidden) return;
          paint();
          loadTimers();
          loadDateAgenda();
          loadClosed();
          if (completionsFirst && day === 0 && !detail) loadCompletedTasks?.();
        }, 60_000);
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
        if (day !== 0) loadDateAgenda();
      } else if (restoredSameShell && day !== 0) {
        loadDateAgenda();
      }
    }

    function hide() {
      request?.abort();
      request = null;
      dateRequest?.abort();
      dateRequest = dateAgenda = null;
      filesRequest?.abort();
      filesRequest = null;
      target?.removeEventListener("click", handleClick);
      target?.removeEventListener("toggle", handleToggle, true);
      target?.removeEventListener("scroll", handleScroll, { capture: true, passive: true });
      target?.removeEventListener("wheel", handleUserScrollIntent, { capture: true, passive: true });
      target?.removeEventListener("touchstart", handleUserScrollIntent, { capture: true, passive: true });
      target?.removeEventListener("pointerdown", handleUserScrollIntent, { capture: true, passive: true });
      window.removeEventListener("resize", updateMore);
      clearInterval(clock);
      clock = null;
      if (glanceColdTimer) {
        if (typeof clearTimeout === "function") clearTimeout(glanceColdTimer);
        glanceColdTimer = null;
      }
      glanceColdTimedOut = false;
      if (inboxColdTimer) {
        if (typeof clearTimeout === "function") clearTimeout(inboxColdTimer);
        inboxColdTimer = null;
      }
      inboxColdTimedOut = false;
      timers = [];
      timerState = "loading";
      timerRefreshErr = false;
      files = [];
      filesState = "loading";
      filesRefreshErr = false;
      target = cfg = null;
      agendaRoot = scrollEl = glanceEl = triageEl = null;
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
    }

    return {
      show, hide, prepare, captureState,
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
