// Pure renderer for the Devices -> Stats tab (Token usage + Attention saved)
// and the compact Today Token shortcut card on Devices -> Computers.
// Side-effect-free string rendering so it is directly unit-testable in Node.
(() => {
  "use strict";

  const MODEL_COLORS = ["var(--tu-m1)", "var(--tu-m2)", "var(--tu-m3)", "var(--tu-m4)", "var(--tu-m5)"];
  const AGENT_LABELS = { codex: "Codex", antigravity: "Antigravity", claude: "Claude", gemini: "Gemini" };
  const PROJECT_TOP_LIMIT = 5;
  const EN_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  const WD_ZH = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"];

  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const tx = (key, zh, vars) => (
    globalThis.DuomuI18n
      ? globalThis.DuomuI18n.t(key, vars, zh)
      : (vars ? zh.replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh)
  );
  const locServer = (s) => (
    s && globalThis.DuomuI18n?.localizeServerText
      ? globalThis.DuomuI18n.localizeServerText(s)
      : String(s ?? "")
  );
  const isEn = () => !!globalThis.DuomuI18n?.isEn?.();

  const fmtTok = (n) => {
    if (n == null || !Number.isFinite(n) || n < 0) return "0";
    if (n < 1e3) return String(Math.round(n));
    if (n < 1e6) return (n / 1e3 >= 100 ? (n / 1e3).toFixed(0) : (n / 1e3).toFixed(1)) + "K";
    if (n < 1e9) return (n / 1e6 >= 100 ? (n / 1e6).toFixed(0) : (n / 1e6 >= 10 ? (n / 1e6).toFixed(1) : (n / 1e6).toFixed(2))) + "M";
    return (n / 1e9 >= 10 ? (n / 1e9).toFixed(1) : (n / 1e9).toFixed(2)) + "B";
  };

  const NUM_FMT = new Intl.NumberFormat("en-US");
  const fmtPct = (v) => (!v || v <= 0 ? "0%" : v < 0.1 ? "<0.1%" : v < 10 ? v.toFixed(1) + "%" : Math.round(v) + "%");
  const fmtNum = (n) => NUM_FMT.format(Math.round(n || 0));
  const fmtDur = (sec) => {
    if (sec == null || !Number.isFinite(sec)) return tx("stats.lowSamples", "样本不足");
    if (sec < 60) return tx("stats.sec", "{n} 秒", { n: Math.max(1, Math.round(sec)) });
    if (sec < 3600) return tx("stats.min", "{n} 分钟", { n: Math.round(sec / 60) });
    return tx("stats.hour", "{n} 小时", { n: (sec / 3600).toFixed(1) });
  };

  const fmtHM = (nowHour) => {
    const clamped = Math.max(0, Math.min(23.99, Number(nowHour) || 0));
    const h = Math.floor(clamped);
    const m = Math.min(59, Math.round((clamped - h) * 60));
    return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
  };

  const dayLabel = (dateStr, idx, total) => {
    if (idx === total - 1) return tx("stats.today", "今天");
    const parts = String(dateStr || "").split("-").map(Number);
    if (parts.length !== 3 || parts.some((x) => !Number.isFinite(x))) return String(dateStr || "");
    const [y, m, d] = parts;
    const wdIdx = new Date(y, m - 1, d).getDay();
    const wd = tx(`stats.wd${wdIdx}`, WD_ZH[wdIdx]);
    const month = isEn() ? (EN_MONTHS[m - 1] || String(m)) : String(m);
    return tx("stats.date", "{m}月{d}日{wd}", { m: month, d, wd });
  };

  const shortDay = (dateStr, idx, total) => {
    if (idx === total - 1) return tx("stats.today", "今天");
    const parts = String(dateStr || "").split("-").map(Number);
    if (parts.length !== 3) return String(dateStr || "");
    return `${parts[1]}/${parts[2]}`;
  };

  const icon = (name, icoFn) => {
    if (typeof icoFn === "function") return icoFn(name);
    if (typeof window !== "undefined" && window.duomuIcons?.svg) return window.duomuIcons.svg(name);
    return "";
  };

  function paceMeta(pace) {
    const p = pace || {};
    const hasBaseline = !!p.has_baseline;
    const partial = !!p.partial_coverage;
    const online = p.online_machines || 1;
    const total = p.total_machines || online;
    const canCompare = hasBaseline && !partial && p.can_compare !== false;
    const ahead = Number(p.ahead_pct) || 0;
    const usualByNow = Number(p.usual_by_now) || 0;

    let cls = "flat", text = "", shortText = "";
    if (!hasBaseline) {
      text = tx("stats.pace.firstDay", "首日无基线 · 满 1 完整日后启用");
      shortText = tx("stats.pace.firstDayShort", "首日无基线");
    } else if (partial) {
      text = tx("stats.pace.partial", "覆盖不全（{on}/{total} 台在线）· 暂不与全量基线比较", { on: online, total });
      shortText = tx("stats.pace.partialShort", "部分覆盖 {on}/{total}", { on: online, total });
      cls = "up";
    } else if (usualByNow <= 0) {
      text = tx("stats.pace.noUsual", "此时段平时无记录");
      shortText = tx("stats.pace.noUsualShort", "平时无记录");
    } else if (ahead > 3) {
      cls = "up";
      text = tx("stats.pace.above", "↑ 比平时同刻多 {n}%", { n: ahead });
      shortText = tx("stats.pace.aboveShort", "比平时 ↑{n}%", { n: ahead });
    } else if (ahead < -3) {
      cls = "down";
      text = tx("stats.pace.below", "↓ 比平时同刻少 {n}%", { n: Math.abs(ahead) });
      shortText = tx("stats.pace.belowShort", "比平时 ↓{n}%", { n: Math.abs(ahead) });
    } else {
      text = tx("stats.pace.same", "与平时同刻持平");
      shortText = tx("stats.pace.sameShort", "与平时持平");
    }
    return { hasBaseline, partial, canCompare, online, total, ahead, usualByNow, cls, text, shortText };
  }

  function todayFigures(todayData, pm) {
    const pace = todayData.pace || {}, perMin = Number(todayData.per_minute) || 0;
    const cacheHit = Number(todayData.cache_hit) || 0, requests = Number(todayData.requests) || 0;
    const parts = [];
    if (pm.canCompare && (pace.projected || 0) > 0) parts.push(tx("stats.card.projected", "预计全天 ≈ {n}", { n: fmtTok(pace.projected) }));
    else if (pm.partial) parts.push(tx("stats.card.partial", "仅在线 {on}/{total} 台，暂不预测", { on: pm.online, total: pm.total }));
    if (perMin > 0) parts.push(tx("stats.card.rate", "{n}/分", { n: fmtTok(perMin) }));
    if (requests > 0 && cacheHit > 0) parts.push(tx("stats.card.cache", "缓存 {n}%", { n: cacheHit.toFixed(1) }));
    if (!parts.length) parts.push(tx("stats.card.requests", "{n} 次请求 · 点击查看明细", { n: fmtNum(requests) }));
    return parts;
  }

  // Compact Today Token summary card placed inside Devices -> Computers tab.
  function renderTodayShortcut(todayData, opts = {}) {
    const icoFn = opts.ico;
    const loading = !!opts.loading && !todayData;
    const fallbackToday = Number(opts.fallbackToday) || 0;
    const fallbackPerMin = Number(opts.fallbackPerMin) || 0;

    if (loading) {
      // Phones wrap the figures, so there stats.css swaps .mc-tok-wait for bars
      // (.mc-tok-ph) that wrap the same way; wider screens keep one line.
      const { today } = placeholderUsage(), pm = paceMeta(today.pace);
      const swap = (wait, ph) => `<span class="mc-tok-wait">${wait}</span><span class="mc-tok-ph" aria-hidden="true">${esc(ph)}</span>`;
      return `<button type="button" class="mc-tok-summary" data-goto-stats aria-label="${esc(tx("stats.card.aria", "查看今日 Token 统计明细"))}">
        <span class="mc-tok-main">
          <span class="mc-tok-ic">${icon("zap", icoFn)}</span>
          <span class="mc-tok-copy">
            <span class="mc-tok-top"><span class="mc-tok-lbl">${esc(tx("stats.card.title", "今日 Token"))}</span><span class="mc-tok-val">${fallbackToday > 0 ? fmtTok(fallbackToday) : swap("…", fmtTok(today.pace.today))}</span><span class="mc-tok-pill mc-tok-ph" aria-hidden="true">${esc(pm.shortText)}</span></span>
            <span class="mc-tok-sub">${swap(esc(tx("stats.card.loading", "正在读取今日用量汇总…")), todayFigures(today, pm).join(" · "))}</span>
          </span>
        </span>
        <span class="mc-tok-go"><span>${esc(tx("stats.card.details", "查看明细"))}</span>${icon("chevron-right", icoFn)}</span>
      </button>`;
    }

    const pace = todayData?.pace || {};
    const pm = paceMeta(pace);
    const todayVal = todayData ? (Number(pace.today) || 0) : fallbackToday;

    const pillHtml = todayData && todayVal > 0
      ? `<span class="mc-tok-pill ${pm.cls}">${esc(pm.shortText)}</span>`
      : (pm.partial ? `<span class="mc-tok-pill up">${esc(pm.shortText)}</span>` : "");

    const subParts = [];
    if (!todayData) {
      subParts.push(todayVal > 0 ? tx("stats.card.rateMore", "{n}/分 · 点击查看完整统计", { n: fmtTok(fallbackPerMin) }) : tx("stats.card.more", "点击查看 Token 消耗与节省的注意力"));
    } else if (todayVal === 0 && !pm.hasBaseline) {
      subParts.push(tx("stats.card.empty", "今日暂无 Token 记录 · 点击查看统计与注意力"));
    } else {
      subParts.push(...todayFigures(todayData, pm));
    }

    return `<button type="button" class="mc-tok-summary" data-goto-stats aria-label="${esc(tx("stats.card.ariaValue", "今日 Token {n}，点击查看统计明细", { n: fmtTok(todayVal) }))}">
      <span class="mc-tok-main">
        <span class="mc-tok-ic">${icon("zap", icoFn)}</span>
        <span class="mc-tok-copy">
          <span class="mc-tok-top">
            <span class="mc-tok-lbl">${esc(tx("stats.card.title", "今日 Token"))}</span>
            <span class="mc-tok-val">${fmtTok(todayVal)}</span>
            ${pillHtml}
          </span>
          <span class="mc-tok-sub">${esc(subParts.join(" · "))}</span>
        </span>
      </span>
      <span class="mc-tok-go"><span>${esc(tx("stats.card.details", "查看明细"))}</span>${icon("chevron-right", icoFn)}</span>
    </button>`;
  }

  function buildForecastSVG(todayData, ui, opts) {
    const narrow = !!opts.narrow;
    const coarse = !!opts.coarse;
    const pace = todayData.pace || {};
    const pm = paceMeta(pace);
    const todayHours = Array.isArray(todayData.today_hours) ? todayData.today_hours : new Array(24).fill(0);
    const usualHours = Array.isArray(pace.usual_hours) ? pace.usual_hours : new Array(24).fill(0);
    const todayVal = Number(pace.today) || 0;
    const usualByNow = Number(pace.usual_by_now) || 0;
    const usualDay = Number(pace.usual_day) || 0;
    const projected = Number(pace.projected) || 0;

    const W = narrow ? 336 : 680;
    const H = narrow ? 148 : 168;
    const padL = 6, padR = 6, padT = narrow ? 28 : 24, padB = 22;
    const plotW = W - padL - padR, plotH = H - padT - padB;
    const fsLbl = narrow ? 11.5 : 12;
    const fsAxis = narrow ? 11 : 12;
    const nowH = Math.min(23.95, Math.max(0.1, Number(todayData.now_hour) || 0.1));
    const nowHM = fmtHM(nowH);
    const curHIdx = Math.floor(nowH);

    const usualCum = [0];
    for (let h = 0; h < 24; h++) usualCum.push(usualCum[h] + (Number(usualHours[h]) || 0));

    const todayPts = [{ x: 0, v: 0 }];
    let acc = 0;
    for (let h = 0; h < curHIdx; h++) {
      acc += Number(todayHours[h]) || 0;
      todayPts.push({ x: h + 1, v: acc });
    }
    todayPts.push({ x: nowH, v: todayVal });

    const showCompare = pm.canCompare;
    const projPts = [{ x: nowH, v: todayVal }];
    const projByHour = new Array(25).fill(null);
    if (showCompare) {
      const remTotal = Math.max(0, projected - todayVal);
      const remUsual = Math.max(1, usualDay - usualByNow);
      let remAcc = 0;
      const curRemPart = (Number(usualHours[curHIdx]) || 0) * (1 - (nowH - curHIdx));
      if (curHIdx + 1 <= 24) {
        remAcc += curRemPart;
        const v = todayVal + remTotal * Math.min(1, remAcc / remUsual);
        projPts.push({ x: curHIdx + 1, v });
        projByHour[curHIdx + 1] = v;
      }
      for (let h = curHIdx + 1; h < 24; h++) {
        remAcc += Number(usualHours[h]) || 0;
        const v = todayVal + remTotal * Math.min(1, remAcc / remUsual);
        projPts.push({ x: h + 1, v });
        projByHour[h + 1] = v;
      }
    }

    const maxV = Math.max(1, showCompare ? projected : 0, showCompare ? usualDay : 0, todayVal) * 1.18;
    const sx = (h) => padL + (h / 24) * plotW;
    const sy = (v) => padT + plotH - (v / maxV) * plotH;

    const usualLine = usualCum.map((v, h) => `${sx(h).toFixed(1)},${sy(v).toFixed(1)}`).join(" ");
    const todayLine = todayPts.map((p) => `${sx(p.x).toFixed(1)},${sy(p.v).toFixed(1)}`).join(" ");
    const todayArea = `${sx(0).toFixed(1)},${sy(0).toFixed(1)} ${todayLine} ${sx(nowH).toFixed(1)},${sy(0).toFixed(1)}`;
    const projLine = projPts.map((p) => `${sx(p.x).toFixed(1)},${sy(p.v).toFixed(1)}`).join(" ");

    const nowX = sx(nowH), nowY = sy(todayVal);
    const midY = (padT + plotH * 0.5).toFixed(1);
    const ticks = [0, 6, 12, 18, 24].map((h) => {
      const anchor = h === 0 ? "start" : h === 24 ? "end" : "middle";
      return `<text x="${sx(h).toFixed(1)}" y="${H - 4}" text-anchor="${anchor}" fill="var(--t-meta)" font-size="${fsAxis}">${h}:00</text>`;
    }).join("");

    let endLabels = "";
    if (showCompare) {
      const projEndY = sy(projected);
      const usualEndY = sy(usualDay);
      let projTextY, usualTextY;
      if (projected >= usualDay) {
        projTextY = Math.max(15, projEndY - 10);
        usualTextY = Math.min(padT + plotH - 4, Math.max(usualEndY + (narrow ? 19 : 17), projTextY + (narrow ? 21 : 18)));
      } else {
        usualTextY = Math.max(15, usualEndY - 10);
        projTextY = Math.min(padT + plotH - 4, Math.max(projEndY + (narrow ? 19 : 17), usualTextY + (narrow ? 21 : 18)));
      }
      endLabels = `
        <polyline points="${usualLine}" fill="none" stroke="var(--fg-4)" stroke-width="1.4" stroke-dasharray="2.5 3.5"/>
        <polyline points="${projLine}" fill="none" stroke="var(--c-cpu)" stroke-width="1.8" stroke-dasharray="4 4" stroke-opacity="0.88"/>
        <circle cx="${sx(24).toFixed(1)}" cy="${projEndY.toFixed(1)}" r="3.8" fill="var(--bg)" stroke="var(--c-cpu)" stroke-width="2"/>
        <text class="tu-chart-lbl" x="${(W - padR).toFixed(1)}" y="${projTextY.toFixed(1)}" text-anchor="end" fill="var(--fg)" font-size="${fsLbl}" font-weight="600">${esc(tx("stats.chart.projected", "预计 {n}", { n: fmtTok(projected) }))}</text>
        <text class="tu-chart-lbl" x="${(W - padR).toFixed(1)}" y="${usualTextY.toFixed(1)}" text-anchor="end" fill="var(--t-meta)" font-size="${fsAxis}">${esc(tx("stats.chart.usual", "平时 {n}", { n: fmtTok(usualDay) }))}</text>`;
    }

    const rightReserve = showCompare ? (narrow ? 108 : 148) : 44;
    let nowLabelAnchor = "middle";
    let nowLabelX = Math.min(W - padR - rightReserve, Math.max(46, nowX));
    if (narrow) {
      if (nowX >= W * 0.42) {
        nowLabelAnchor = "end";
        nowLabelX = Math.min(W - padR - rightReserve + 28, Math.max(92, nowX - 4));
      } else {
        nowLabelAnchor = "start";
        nowLabelX = Math.max(padL, nowX - 6);
      }
    }
    const nowLabelY = Math.max(15, nowY - (narrow ? 12 : 10));

    const hitRects = coarse ? "" : Array.from({ length: 24 }, (_, h) => {
      const x1 = sx(h), w = sx(h + 1) - x1;
      let kind = "future", lbl = `${String(h + 1).padStart(2, "0")}:00`, tc = "", uc = Math.round(usualCum[h + 1]), pc = "";
      if (h < curHIdx) { kind = "past"; tc = String(Math.round(todayPts[h + 1].v)); }
      else if (h === curHIdx) { kind = "now"; lbl = nowHM; tc = String(Math.round(todayVal)); uc = Math.round(usualByNow); }
      else if (showCompare && projByHour[h + 1] != null) { pc = String(Math.round(projByHour[h + 1])); }
      return `<rect class="tu-hit" x="${x1.toFixed(1)}" y="${padT}" width="${w.toFixed(1)}" height="${plotH}" fill="transparent" data-kind="${kind}" data-lbl="${esc(lbl)}" data-tc="${tc}" data-uc="${uc}" data-pc="${pc}"/>`;
    }).join("");

    const nowSummaryText = showCompare
      ? tx("stats.chart.tipNowUsual", "{t}（当前）累计 · 今日 {n} / 平时同刻 {u}", { t: nowHM, n: fmtTok(todayVal), u: fmtTok(usualByNow) })
      : tx("stats.chart.tipNow", "{t}（当前）累计 · 今日 {n}", { t: nowHM, n: fmtTok(todayVal) });
    const mobileTapOverlay = coarse
      ? `<button type="button" class="tu-chart-tap" id="tu-chart-tap" data-fk="chart-tap" aria-expanded="${!!ui.chartTipOpen}" aria-label="${esc(tx("stats.chart.tapAria", "查看 {t} 累计与基线摘要", { t: nowHM }))}"></button>`
      : "";

    return `<svg class="tu-chart-svg" viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(tx("stats.chart.aria", "今日 24 小时 Token 累计与预计曲线"))}">
      <defs>
        <linearGradient id="tu-grad" x1="0" x2="0" y1="0" y2="1">
          <stop offset="0%" stop-color="var(--c-cpu)" stop-opacity="0.22"/>
          <stop offset="100%" stop-color="var(--c-cpu)" stop-opacity="0.01"/>
        </linearGradient>
      </defs>
      <line x1="${padL}" y1="${midY}" x2="${W - padR}" y2="${midY}" stroke="var(--line)" stroke-width="1"/>
      <line x1="${padL}" y1="${(padT + plotH).toFixed(1)}" x2="${W - padR}" y2="${(padT + plotH).toFixed(1)}" stroke="var(--line)" stroke-width="1"/>
      <line x1="${nowX.toFixed(1)}" y1="${nowY.toFixed(1)}" x2="${nowX.toFixed(1)}" y2="${(padT + plotH).toFixed(1)}" stroke="var(--c-cpu)" stroke-opacity="0.28" stroke-width="1"/>
      <polygon points="${todayArea}" fill="url(#tu-grad)" stroke="none"/>
      <polyline points="${todayLine}" fill="none" stroke="var(--c-cpu)" stroke-width="2.2"/>
      ${endLabels}
      <circle cx="${nowX.toFixed(1)}" cy="${nowY.toFixed(1)}" r="4" fill="var(--c-cpu)" stroke="var(--bg)" stroke-width="2"/>
      <text class="tu-chart-lbl" x="${nowLabelX.toFixed(1)}" y="${nowLabelY.toFixed(1)}" text-anchor="${nowLabelAnchor}" fill="var(--fg)" font-size="${fsLbl}" font-weight="600">${esc(tx("stats.chart.now", "现在 {n}", { n: fmtTok(todayVal) }))}</text>
      ${ticks}
      ${hitRects}
    </svg>${mobileTapOverlay}<div class="tu-chart-tip${coarse && ui.chartTipOpen ? " show" : ""}" id="tu-chart-tip" aria-live="polite">${coarse && ui.chartTipOpen ? esc(nowSummaryText) : ""}</div>`;
  }

  function renderRowDetail(item) {
    const inT = Number(item.in_tok) || 0;
    const outT = Number(item.out_tok) || 0;
    const cr = Number(item.cache_read) || 0;
    const cw = Number(item.cache_write) || 0;
    const req = Number(item.req) || 0;
    const cin = inT + cr + cw;
    const hit = cin > 0 ? (cr * 100 / cin).toFixed(1) + "%" : "—";
    return `<div class="tu-row-detail">
      <span>${esc(tx("stats.by.in", "输入"))} <b>${fmtTok(inT)}</b></span>
      <span>${esc(tx("stats.by.out", "输出"))} <b>${fmtTok(outT)}</b></span>
      <span>${esc(tx("stats.by.cacheRead", "缓存读"))} <b>${fmtTok(cr)}</b></span>
      <span>${esc(tx("stats.by.cacheWrite", "缓存写"))} <b>${fmtTok(cw)}</b></span>
      <span>${esc(tx("stats.tok.cacheHit", "缓存命中"))} <b>${hit}</b></span>
      <span>${esc(tx("stats.by.req", "请求"))} <b>${fmtNum(req)}</b></span>
    </div>`;
  }

  function renderProjectsTab(rg, ui, icoFn) {
    const projects = Array.isArray(rg?.projects) ? rg.projects : [];
    if (!projects.length || !(rg?.total > 0)) {
      return `<div class="st-empty-box"><b>${esc(tx("stats.by.noProject", "所选时段暂无项目用量记录"))}</b>${esc(tx("stats.by.noProjectSub", "运行中的 Agent 产生 Token 消耗后，这里会按 Git 仓库与工作目录自动归类展示。"))}</div>`;
    }
    const total = Math.max(1, rg.total);
    const devList = projects.filter((p) => p.place === "dev");
    const othList = projects.filter((p) => p.place === "other");
    const unkList = projects.filter((p) => p.place !== "dev" && p.place !== "other");
    const devSum = devList.reduce((a, b) => a + (b.total || 0), 0);
    const othSum = othList.reduce((a, b) => a + (b.total || 0), 0);
    const unkSum = unkList.reduce((a, b) => a + (b.total || 0), 0);
    const maxRow = Math.max(1, ...projects.map((p) => p.total || 0));

    const rowIcon = (p) => {
      if (p.place === "dev") return icon("git-branch", icoFn);
      if (p.key === "temp") return icon("clock", icoFn);
      return icon("folder", icoFn);
    };

    const projectName = (p) => {
      if (p?.key === "home") return tx("stats.by.projHome", "主目录");
      if (p?.key === "temp") return tx("stats.by.projTemp", "临时目录");
      if (p?.key === "unknown") return tx("stats.by.projUnknown", "未知");
      return String(p?.name || p?.key || "");
    };

    const drawGroup = (groupKey, title, color, sum, list) => {
      if (!list.length) return "";
      const expanded = !!(ui.expandedGroups?.[groupKey] ?? (groupKey === "other" && ui.showAllOther));
      const limit = expanded ? list.length : PROJECT_TOP_LIMIT;
      const shown = list.slice(0, limit);
      const hiddenCount = list.length - shown.length;
      const rowsHtml = shown.map((p) => {
        const pct = (p.total / total) * 100;
        const bw = Math.max(2, (p.total / maxRow) * 100);
        const rk = "p:" + p.key;
        const sel = ui.selectedRow === rk;
        const pname = projectName(p);
        return `<button type="button" class="tu-row-btn${sel ? " on" : ""}" data-tu-row="${esc(rk)}" data-fk="row:${esc(rk)}" aria-expanded="${sel}">
          <span class="tu-row-name">${rowIcon(p)}<span title="${esc(pname)}">${esc(pname)}</span></span>
          <span class="tu-row-bar"><i style="width:${bw.toFixed(1)}%;background:${color}"></i></span>
          <span class="tu-row-val">${fmtTok(p.total)}</span>
          <span class="tu-row-pct">${fmtPct(pct)}</span>
        </button>${sel ? renderRowDetail(p) : ""}`;
      }).join("");
      const moreBtn = hiddenCount > 0
        ? `<button type="button" class="tu-more-btn" data-list-fold-toggle data-tu-more="1" data-tu-group="${groupKey}" data-fk="more:${groupKey}" aria-expanded="false">${esc(tx("stats.by.showMore", "显示其余 {n} 项", { n: hiddenCount }))}</button>`
        : (expanded && list.length > PROJECT_TOP_LIMIT
          ? `<button type="button" class="tu-more-btn" data-list-fold-toggle data-tu-more="0" data-tu-group="${groupKey}" data-fk="more:${groupKey}" aria-expanded="true">${esc(tx("stats.by.showLess", "收起其余项"))}</button>`
          : "");
      return `<div class="tu-group-h">
          <span class="g-l"><span class="g-dot" style="background:${color}"></span>${esc(title)}</span>
          <span class="g-r"><span>${fmtTok(sum)}</span><span class="g-pct">${fmtPct(sum / total * 100)}</span></span>
        </div>
        <div class="tu-rows" data-list-fold-container>${rowsHtml}${moreBtn}</div>`;
    };

    const devLbl = tx("stats.by.dev", "开发");
    const otherLbl = tx("stats.by.other", "非开发");
    const unkLbl = tx("stats.by.unknown", "未归属");
    const barHtml = `<div class="tu-cat-bar" aria-label="${esc(tx("stats.by.shareAria", "开发与非开发占比"))}">
      ${devSum > 0 ? `<span style="width:${(devSum / total * 100).toFixed(1)}%;background:var(--tu-dev)" title="${esc(devLbl)} ${fmtPct(devSum / total * 100)}"></span>` : ""}
      ${othSum > 0 ? `<span style="width:${(othSum / total * 100).toFixed(1)}%;background:var(--tu-other)" title="${esc(otherLbl)} ${fmtPct(othSum / total * 100)}"></span>` : ""}
      ${unkSum > 0 ? `<span style="width:${(unkSum / total * 100).toFixed(1)}%;background:var(--fg-4);opacity:.45" title="${esc(unkLbl)} ${fmtPct(unkSum / total * 100)}"></span>` : ""}
    </div>`;

    return barHtml
      + drawGroup("dev", devLbl, "var(--tu-dev)", devSum, devList)
      + drawGroup("other", otherLbl, "var(--tu-other)", othSum, othList)
      + (unkSum > 0 ? drawGroup("unknown", unkLbl, "var(--fg-4)", unkSum, unkList) : "");
  }

  function renderModelsTab(summaryData, rg, ui, opts) {
    const models = Array.isArray(rg?.models) ? rg.models : [];
    if (!models.length || !(rg?.total > 0)) {
      return `<div class="st-empty-box"><b>${esc(tx("stats.by.noModel", "所选时段暂无模型用量记录"))}</b>${esc(tx("stats.by.noModelSub", "有调用记录后，这里会按模型展示分时段堆叠柱图与占比明细。"))}</div>`;
    }
    const topModels = Array.isArray(summaryData?.top_models) && summaryData.top_models.length
      ? summaryData.top_models.slice(0, 5)
      : models.slice(0, 5).map((m) => m.model);
    const modelColor = (name) => {
      const idx = topModels.indexOf(name);
      return idx >= 0 ? MODEL_COLORS[idx] : "var(--tu-m-other)";
    };

    const total = Math.max(1, rg.total);
    const heatmap = Array.isArray(summaryData?.heatmap_7d) ? summaryData.heatmap_7d : [];
    const is1d = ui.range === "1d";
    const slots = is1d
      ? Array.from({ length: 24 }, (_, i) => String(i))
      : (ui.range === "3d" ? heatmap.slice(-3).map((d) => d.date) : heatmap.map((d) => d.date));

    const shown = [];
    let other = null;
    for (const m of models) {
      if (topModels.includes(m.model)) shown.push(m);
      else {
        if (!other) other = { model: tx("stats.by.otherModel", "其他模型"), total: 0, in_tok: 0, out_tok: 0, cache_read: 0, cache_write: 0, req: 0, by_slot: {}, isOther: true };
        other.total += m.total || 0;
        other.in_tok += m.in_tok || 0;
        other.out_tok += m.out_tok || 0;
        other.cache_read += m.cache_read || 0;
        other.cache_write += m.cache_write || 0;
        other.req += m.req || 0;
        for (const [k, v] of Object.entries(m.by_slot || {})) other.by_slot[k] = (other.by_slot[k] || 0) + v;
      }
    }
    if (other) shown.push(other);

    const narrow = !!opts.narrow;
    const W = narrow ? 320 : 420, H = 82, padX = 8, padB = 18, plotW = W - padX * 2, plotH = H - padB - 4;
    const fsAxis = narrow ? 10.5 : 11;
    const slotTotals = slots.map((sk) => shown.reduce((s, m) => s + ((m.by_slot && m.by_slot[sk]) || 0), 0));
    const maxSlot = Math.max(1, ...slotTotals);
    const step = slots.length ? plotW / slots.length : plotW;
    const barW = Math.max(4, step * (is1d ? 0.68 : 0.46));
    const bars = slots.map((sk, idx) => {
      const x = padX + idx * step + (step - barW) / 2;
      let yCursor = plotH + 4;
      const segs = shown.map((m) => {
        const v = (m.by_slot && m.by_slot[sk]) || 0;
        if (v <= 0) return "";
        const h = Math.max(1.4, (v / maxSlot) * plotH);
        yCursor -= h;
        return `<rect x="${x.toFixed(1)}" y="${yCursor.toFixed(1)}" width="${barW.toFixed(1)}" height="${h.toFixed(1)}" rx="1.5" fill="${m.isOther ? "var(--tu-m-other)" : modelColor(m.model)}"/>`;
      }).join("");
      let lbl = "";
      if (is1d) {
        if (idx % 6 === 0) {
          const anchor = idx === 0 ? "start" : "middle";
          const lx = idx === 0 ? padX : x + barW / 2;
          lbl = `<text x="${lx.toFixed(1)}" y="${H - 3}" text-anchor="${anchor}" fill="var(--t-meta)" font-size="${fsAxis}">${esc(tx("stats.by.hour", "{h}时", { h: idx }))}</text>`;
        }
      } else {
        const anchor = idx === 0 ? "start" : idx === slots.length - 1 ? "end" : "middle";
        const lx = idx === 0 ? Math.max(padX, x) : idx === slots.length - 1 ? Math.min(W - padX, x + barW) : x + barW / 2;
        lbl = `<text x="${lx.toFixed(1)}" y="${H - 3}" text-anchor="${anchor}" fill="var(--t-meta)" font-size="${fsAxis}">${esc(shortDay(sk, idx, slots.length))}</text>`;
      }
      return segs + lbl;
    }).join("");

    const maxRow = Math.max(1, ...shown.map((m) => m.total || 0));
    const rowsHtml = shown.map((m) => {
      const col = m.isOther ? "var(--tu-m-other)" : modelColor(m.model);
      const pct = (m.total / total) * 100;
      const bw = Math.max(2, (m.total / maxRow) * 100);
      const key = "m:" + m.model;
      const sel = ui.selectedRow === key;
      return `<button type="button" class="tu-row-btn${sel ? " on" : ""}" data-tu-row="${esc(key)}" data-fk="row:${esc(key)}" aria-expanded="${sel}">
        <span class="tu-row-name"><span class="m-dot" style="background:${col}"></span><span title="${esc(m.model)}">${esc(m.model)}</span></span>
        <span class="tu-row-bar"><i style="width:${bw.toFixed(1)}%;background:${col}"></i></span>
        <span class="tu-row-val">${fmtTok(m.total)}</span>
        <span class="tu-row-pct">${fmtPct(pct)}</span>
      </button>${sel ? renderRowDetail(m) : ""}`;
    }).join("");

    return `<div class="tu-mchart"><svg viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(tx("stats.by.modelAria", "模型用量分布柱图"))}">${bars}</svg></div>
      <div class="tu-rows">${rowsHtml}</div>`;
  }

  function recordedDayIndices(days) {
    const out = [];
    days.forEach((d, i) => { if (d.recorded !== false) out.push(i); });
    return out.length ? out : [Math.max(0, days.length - 1)];
  }

  function formatCellReadout(days, dIdx, h) {
    const d = days[dIdx];
    if (!d) return "";
    const lbl = dayLabel(d.date, dIdx, days.length);
    if (d.recorded === false) return `${lbl} ${String(h).padStart(2, "0")}:00 · ${tx("stats.noRecord", "无记录")}`;
    const v = d.hours ? d.hours[h] : 0;
    return `${lbl} ${String(h).padStart(2, "0")}:00 · ${fmtTok(v || 0)}`;
  }

  function renderHeatmap(summaryData, todayData, ui, opts, hold) {
    const days = Array.isArray(summaryData?.heatmap_7d) ? summaryData.heatmap_7d : [];
    if (!days.length) {
      return `<div class="tu-pane"><div class="tu-panel-bar"><span class="tu-panel-title">${esc(tx("stats.hm.title", "最近 7 天 · 每小时"))}</span></div><div class="st-empty-box"><b>${esc(tx("stats.hm.empty", "暂无热力图数据"))}</b>${esc(tx("stats.hm.emptySub", "产生用量后将按小时展示近 7 天活跃分布。"))}</div></div>`;
    }
    const nowHour = Number(todayData?.now_hour ?? summaryData?.now_hour ?? new Date().getHours());
    const curH = Math.max(0, Math.min(23, Math.floor(nowHour)));
    const coarse = !!opts.coarse;
    const icoFn = opts.ico;
    const recDays = recordedDayIndices(days);
    const hasMissing = recDays.length < days.length;

    let hmFocus = ui.hmFocus && recDays.includes(ui.hmFocus.dIdx)
      ? ui.hmFocus
      : { dIdx: recDays[recDays.length - 1], h: curH };
    let selectedCell = ui.selectedCell && recDays.includes(ui.selectedCell.dIdx) ? ui.selectedCell : null;

    const nonZero = [];
    days.forEach((d, di) => {
      if (d.recorded === false) return;
      (d.hours || []).forEach((v, h) => {
        if (di === days.length - 1 && h > curH) return;
        if (v > 0) nonZero.push(v);
      });
    });
    nonZero.sort((a, b) => a - b);
    const levelOf = (v) => {
      if (v == null || v <= 0 || !nonZero.length) return 0;
      let lo = 0, hi = nonZero.length;
      while (lo < hi) { const mid = (lo + hi) >> 1; if (nonZero[mid] <= v) lo = mid + 1; else hi = mid; }
      return Math.max(1, Math.min(4, Math.ceil((4 * lo) / nonZero.length)));
    };

    const active = selectedCell || hmFocus;
    const rows = days.map((d, di) => {
      const isToday = di === days.length - 1;
      const isUnrecDay = d.recorded === false;
      const lbl = dayLabel(d.date, di, days.length);
      const hours = Array.isArray(d.hours) && d.hours.length === 24 ? d.hours : new Array(24).fill(0);
      const cells = hours.map((v, h) => {
        const future = isToday && h > curH;
        const nodata = !future && isUnrecDay;
        const lv = (future || nodata) ? 0 : levelOf(v);
        const isSel = !future && !nodata && !!(selectedCell && selectedCell.dIdx === di && selectedCell.h === h);
        const isTab = !future && !nodata && active.dIdx === di && active.h === h;
        const hhmm = `${String(h).padStart(2, "0")}:00`;
        const tip = future
          ? tx("stats.hm.cellFuture", "{day} {t}（未到）", { day: lbl, t: hhmm })
          : nodata ? tx("stats.hm.cellNone", "{day} {t}（无记录）", { day: lbl, t: hhmm })
          : `${lbl} ${hhmm} · ${fmtTok(v || 0)}`;
        const cls = `tu-hm-cell${future ? " future" : ""}${nodata ? " nodata" : ""}${isSel ? " sel" : ""}`;
        if (coarse) return `<span class="${cls}" data-lv="${lv}" data-hm-d="${di}" data-hm-h="${h}" aria-hidden="true"></span>`;
        const dis = future || nodata;
        return `<button type="button" class="${cls}" role="gridcell" tabindex="${isTab ? "0" : "-1"}" aria-selected="${isSel}" data-lv="${lv}" data-hm-d="${di}" data-hm-h="${h}" title="${esc(tip)}" aria-label="${esc(tip)}"${dis ? " disabled" : ""}></button>`;
      }).join("");
      return `<div class="tu-hm-day${isToday ? " today" : ""}${isUnrecDay ? " nodata" : ""}">${esc(lbl)}</div><div class="tu-hm-cells" role="row">${cells}</div>`;
    }).join("");

    const readoutText = selectedCell
      ? formatCellReadout(days, selectedCell.dIdx, selectedCell.h)
      : (coarse ? tx("stats.hm.pickBelow", "用下方日期与时段查看具体用量") : tx("stats.hm.pickHere", "点击或用方向键查看具体时段"));

    const pickD = recDays.includes(active.dIdx) ? active.dIdx : recDays[recDays.length - 1];
    const recPos = recDays.indexOf(pickD);
    const maxHForDay = pickD === days.length - 1 ? curH : 23;
    const pickH = Math.max(0, Math.min(active.h, maxHForDay));
    const noRecText = tx("stats.noRecord", "无记录");
    const dayOpts = days.map((d, di) => {
      const unrec = d.recorded === false;
      return `<option value="${di}"${di === pickD ? " selected" : ""}${unrec ? " disabled" : ""}>${esc(dayLabel(d.date, di, days.length))} · ${unrec ? esc(noRecText) : fmtTok(d.total || 0)}</option>`;
    }).join("");
    const hourOpts = Array.from({ length: maxHForDay + 1 }, (_, h) => {
      const v = days[pickD]?.hours?.[h];
      return `<option value="${h}"${h === pickH ? " selected" : ""}>${String(h).padStart(2, "0")}:00 · ${days[pickD].recorded === false ? esc(noRecText) : fmtTok(v || 0)}</option>`;
    }).join("");

    return `<div class="tu-pane"${hold}>
      <div class="tu-panel-bar">
        <span class="tu-panel-title">${esc(tx("stats.hm.title", "最近 7 天 · 每小时"))}</span>
        <span class="tu-sel-readout" id="tu-hm-readout" aria-live="polite" aria-atomic="true">${esc(readoutText)}</span>
      </div>
      <div class="tu-hm-grid${coarse ? " is-preview" : ""}" id="tu-hm-grid" role="${coarse ? "img" : "grid"}" aria-label="${esc(tx("stats.hm.aria", "最近 7 天每小时 Token 热力图"))}">${rows}</div>
      <div class="tu-hm-axis">
        <span></span>
        <div class="tu-hm-ticks">${[0, 6, 12, 18].map((h) => `<span>${esc(tx("stats.by.hour", "{h}时", { h }))}</span>`).join("")}</div>
      </div>
      <div class="tu-hm-foot">
        ${hasMissing ? `<span class="tu-hm-swatch nodata"></span><span>${esc(noRecText)}</span><span style="margin:0 4px;opacity:.4">·</span>` : ""}
        <span>${esc(tx("stats.hm.less", "少"))}</span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-0)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-1)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-2)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-3)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-4)"></span>
        <span>${esc(tx("stats.hm.more", "多"))}</span>
      </div>
      <div class="tu-hm-picker" aria-label="${esc(tx("stats.hm.pickerAria", "按日期与时段查看热力图"))}">
        <div class="tu-hm-pick-row">
          <button type="button" class="tu-hm-step" id="hm-prev-d" data-fk="hm-prev-d" aria-label="${esc(tx("stats.hm.prevDay", "前一天"))}"${recPos <= 0 ? " disabled" : ""}>${icon("chevron-left", icoFn)}</button>
          <select class="tu-hm-select" id="hm-sel-d" data-fk="hm-sel-d" aria-label="${esc(tx("stats.hm.day", "选择日期"))}">${dayOpts}</select>
          <button type="button" class="tu-hm-step" id="hm-next-d" data-fk="hm-next-d" aria-label="${esc(tx("stats.hm.nextDay", "后一天"))}"${recPos >= recDays.length - 1 ? " disabled" : ""}>${icon("chevron-right", icoFn)}</button>
        </div>
        <div class="tu-hm-pick-row">
          <button type="button" class="tu-hm-step" id="hm-prev-h" data-fk="hm-prev-h" aria-label="${esc(tx("stats.hm.prevHour", "上一小时"))}"${pickH <= 0 ? " disabled" : ""}>${icon("chevron-left", icoFn)}</button>
          <select class="tu-hm-select" id="hm-sel-h" data-fk="hm-sel-h" aria-label="${esc(tx("stats.hm.hour", "选择时段"))}">${hourOpts}</select>
          <button type="button" class="tu-hm-step" id="hm-next-h" data-fk="hm-next-h" aria-label="${esc(tx("stats.hm.nextHour", "下一小时"))}"${pickH >= maxHForDay ? " disabled" : ""}>${icon("chevron-right", icoFn)}</button>
        </div>
      </div>
      <p class="tu-hm-note">${esc(hasMissing ? tx("stats.hm.noteMissing", "每个方格代表你所在时区的 1 小时，颜色深浅按已记录非零时段的四分位排位着色；虚线空框表示无记录（区别于 0 用量）。") : tx("stats.hm.note", "每个方格代表你所在时区的 1 小时，颜色深浅按已记录非零时段的四分位排位着色。"))}</p>
    </div>`;
  }

  // Figures to draw the token card with while the real ones are read. The real
  // template lays them out, so every line keeps its place; .st-loading in
  // stats.css shows them as bars.
  function placeholderUsage() {
    const n = 188e6, hours = new Array(24).fill(0), now = new Date();
    const heatmap = hours.slice(0, 7).map((_, i) => {
      const d = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 6 + i);
      return { date: [d.getFullYear(), d.getMonth() + 1, d.getDate()].map((v) => String(v).padStart(2, "0")).join("-"), total: 0, recorded: true, hours };
    });
    const range = {
      total: 3 * n,
      projects: ["dev", "dev", "other"].map((place, i) => ({ key: "p" + i, name: "project", place, total: n })),
      models: [0, 1, 2].map((i) => ({ model: "model-" + i, total: n, by_slot: {} })),
      agents: { claude: n, codex: n },
    };
    return {
      today: { now: 1, now_hour: 0, requests: 188, per_minute: 188e3, cache_hit: 88.8,
        pace: { today: n, projected: n, usual_by_now: n, ahead_pct: 18, has_baseline: true, baseline_days: 7 } },
      summary: { total_7d: n, total_30d: n, heatmap_7d: heatmap, ranges: { "1d": range, "3d": range, "7d": range } },
    };
  }

  function renderTokenSection(data, ui, opts) {
    const icoFn = opts.ico;
    let todayData = data?.today;
    let summaryData = data?.summary;
    const tokTitle = esc(tx("stats.tok.title", "Token 用量"));
    const tokDesc = esc(tx("stats.tok.desc", "今日消耗节奏与全天预计、近 7 天每小时分布，以及按项目与按模型归因"));

    if (data?.tokenError && !todayData && !summaryData) {
      return `<section class="st-section" id="sec-token" aria-labelledby="sec-token-h">
        <div class="st-sec-head">
          <div class="st-sec-title-wrap">
            <h2 class="st-sec-title" id="sec-token-h">${icon("zap", icoFn)}<span>${tokTitle}</span></h2>
            <span class="st-sec-desc">${tokDesc}</span>
          </div>
        </div>
        <div class="st-card"><div class="skel-err"><p class="ext-warn bad"><b>${esc(tx("stats.tok.failed", "暂时无法读取 Token 统计"))}</b>${esc(locServer(data.tokenError))}</p><button type="button" class="btn small" data-stats-retry>${esc(tx("auto.retry", "重试"))}</button></div></div>
      </section>`;
    }

    const loading = !todayData || !summaryData;
    if (loading) {
      ({ today: todayData, summary: summaryData } = placeholderUsage());
      ui = { ...ui, selectedRow: null, selectedCell: null, hmFocus: null, chartTipOpen: false };
    }

    // Placeholder figures are out of reach. What to show them by can be chosen already.
    const hold = loading ? " inert" : "";

    const pace = todayData.pace || {};
    const pm = paceMeta(pace);
    const baselineDays = Number(pace.baseline_days) || 0;
    const offlineNames = Array.isArray(pace.offline_machines) ? pace.offline_machines : [];
    const coverage = !loading && globalThis.duomuInlineNotice?.("token-coverage", pm.partial ? [pm.online, pm.total, [...offlineNames].sort()] : null);
    const offlineNote = offlineNames.length
      ? tx("stats.tok.offlineNames", "{names} 离线，今日仅统计在线电脑（离线前已同步数据待重新上线后合并）", { names: offlineNames.join(isEn() ? ", " : "、") })
      : tx("stats.tok.offlineSome", "存在离线电脑，今日仅统计在线电脑（离线前已同步数据待重新上线后合并）");
    const updatedText = todayData.now ? tx("stats.tok.updated", "更新于 {t}", { t: `<span class="tu-clock">${fmtHM(todayData.now_hour)}</span>` }) : "";
    const chartCaption = !pm.hasBaseline
      ? tx("stats.tok.legendFirst", "暂无完整历史日，仅显示今日累计")
      : pm.partial
        ? tx("stats.tok.legendPartial", "存在离线节点导致覆盖范围与历史不一致，已暂停全量预测")
        : tx("stats.tok.legend", "灰虚线：近 {n} 个完整日均值 · 蓝虚线：今日 + 剩余均值", { n: baselineDays || 7 });

    const rg = summaryData.ranges?.[ui.range] || { total: 0, projects: [], models: [], agents: {} };
    const ag7 = summaryData.ranges?.["7d"]?.agents || {};
    const agentEntries = Object.entries(ag7).filter(([, v]) => v > 0).sort((a, b) => b[1] - a[1]);
    const agentSummaryHtml = agentEntries.length
      ? agentEntries.map(([k, v], i) => `<span>${i === 0 ? esc(tx("stats.tok.byAgent", "7 天按 Agent：")) : ""}${esc(AGENT_LABELS[k] || k)} <b>${fmtTok(v)}</b></span>`).join("")
      : `<span>${esc(tx("stats.tok.byAgentNone", "7 天按 Agent：暂无记录"))}</span>`;

    const requests = Number(todayData.requests) || 0;
    const perMin = Number(todayData.per_minute) || 0;
    const cacheHitText = requests > 0 ? `${(Number(todayData.cache_hit) || 0).toFixed(1)}%` : "—";

    return `<section class="st-section${loading ? " st-loading" : ""}" id="sec-token" aria-labelledby="sec-token-h"${loading ? ' aria-busy="true"' : ""}>
      <div class="st-sec-head">
        <div class="st-sec-title-wrap">
          <h2 class="st-sec-title" id="sec-token-h">
            ${icon("zap", icoFn)}
            <span>${tokTitle}</span>
            ${pm.partial ? `<span class="tag attn">${esc(tx("stats.pace.partialShort", "部分覆盖 {on}/{total}", { on: pm.online, total: pm.total }))}</span>` : ""}
          </h2>
          <span class="st-sec-desc">${tokDesc}</span>
        </div>
        <div class="st-sec-right">
          <button type="button" class="tu-info-btn" id="tu-formula-btn" data-fk="formula" aria-expanded="${!!ui.formulaOpen}" aria-controls="tu-formula-box" title="${esc(tx("stats.tok.methodTip", "查看基线与预测口径"))}">
            ${icon("info", icoFn)}<span>${esc(tx("stats.method", "口径"))}</span>
          </button>
        </div>
      </div>

      <div class="tu-formula-box" id="tu-formula-box"${ui.formulaOpen ? "" : " hidden"}>
        ${tx("stats.tok.methodBaseline", "<b>平时基线</b>：至少需要 1 个完整历史日（不含今天）；1–6 日按已有完整日均值计算，满 7 日后滚动取近 7 个完整日均值（当前有效样本：<b>{n} 个完整日</b>）。", { n: baselineDays })}<br>
        ${tx("stats.tok.methodProjected", "<b>预计全天</b>：今日已用 + 基线剩余时段均值。跨机若存在离线节点致今日与历史覆盖电脑范围不一致，则隐藏偏差与全量预计，待上线补齐后恢复。")}
      </div>

      ${loading ? `<span class="visually-hidden" role="status">${esc(tx("stats.tok.loading", "正在读取 Token 统计…"))}</span>` : ""}<div class="st-card">
        <div class="tu-hero"${hold}>
          ${pm.partial && !coverage?.hidden ? `<div class="tu-coverage-warn" role="status" data-inline-notice>${icon("triangle-alert", icoFn)}<span>${tx("stats.tok.warnPartial", "当前仅 <b>{on}/{total}</b> 台在线（{note}）。因覆盖范围与全量历史不一致，已隐藏同刻偏差与全量预计。", { on: pm.online, total: pm.total, note: esc(offlineNote) })}</span>${coverage?.button || ""}</div>` : ""}

          <div class="tu-hero-kpi">
            <div class="tu-hero-nums">
              <div>
                <div class="tu-stat-lbl">${esc(pm.partial ? tx("stats.tok.usedPartial", "今日已用（仅在线 {n} 台）", { n: pm.online }) : tx("stats.tok.used", "今日已用"))}</div>
                <div class="tu-stat-big">${fmtTok(pace.today || 0)}</div>
              </div>
              <div>
                <div class="tu-stat-lbl">${esc(tx("stats.tok.projected", "预计全天"))}</div>
                <div class="tu-stat-proj">${pm.canCompare ? `≈ ${fmtTok(pace.projected || 0)}` : "—"}</div>
              </div>
            </div>
            <span class="tu-pace-pill ${pm.cls}">${esc(pm.text)}</span>
          </div>

          <div class="tu-chart-box" id="tu-chart-box">
            ${buildForecastSVG(todayData, ui, opts)}
          </div>
          <div class="tu-chart-foot">
            <span>${esc(chartCaption)}</span>
            <span>${updatedText}</span>
          </div>

          <div class="tu-rt-grid">
            <div class="tu-rt-cell">
              <div class="tu-rt-val"><span class="tu-live-dot${perMin > 0 ? "" : " idle"}" aria-hidden="true"></span>${fmtTok(perMin)}</div>
              <div class="tu-rt-lbl">${esc(tx("stats.tok.perMin", "每分钟（采样）"))}</div>
            </div>
            <div class="tu-rt-cell">
              <div class="tu-rt-val">${cacheHitText}</div>
              <div class="tu-rt-lbl">${esc(tx("stats.tok.cacheHit", "缓存命中"))}</div>
            </div>
            <div class="tu-rt-cell">
              <div class="tu-rt-val">${fmtNum(requests)}</div>
              <div class="tu-rt-lbl">${esc(tx("stats.tok.requests", "次请求"))}</div>
            </div>
          </div>
        </div>

        <div class="tu-sub-bar"${hold}>
          <div class="tu-sub-totals">
            <span>${esc(tx("stats.lastDays", "近 {n} 天", { n: 7 }))} <b>${fmtTok(summaryData.total_7d || 0)}</b></span>
            <span>${esc(tx("stats.lastDays", "近 {n} 天", { n: 30 }))} <b>${fmtTok(summaryData.total_30d || 0)}</b></span>
          </div>
          <div class="tu-sub-agents">${agentSummaryHtml}</div>
        </div>

        <div class="tu-split">
          <div class="tu-pane">
            <div class="tu-panel-bar">
              <div class="seg" role="tablist" aria-label="${esc(tx("stats.by.dimAria", "分布维度"))}" data-tablist="dim">
                <button type="button" role="tab" tabindex="${ui.dim === "projects" ? "0" : "-1"}" aria-selected="${ui.dim === "projects"}" class="${ui.dim === "projects" ? "on" : ""}" data-tu-dim="projects" data-fk="dim:projects">${esc(tx("stats.by.project", "按项目"))}</button>
                <button type="button" role="tab" tabindex="${ui.dim === "models" ? "0" : "-1"}" aria-selected="${ui.dim === "models"}" class="${ui.dim === "models" ? "on" : ""}" data-tu-dim="models" data-fk="dim:models">${esc(tx("stats.by.model", "按模型"))}</button>
              </div>
              <div class="seg" role="tablist" aria-label="${esc(tx("stats.by.rangeAria", "统计范围"))}" data-tablist="range">
                <button type="button" role="tab" tabindex="${ui.range === "1d" ? "0" : "-1"}" aria-selected="${ui.range === "1d"}" class="${ui.range === "1d" ? "on" : ""}" data-tu-range="1d" data-fk="range:1d">${esc(tx("stats.today", "今天"))}</button>
                <button type="button" role="tab" tabindex="${ui.range === "3d" ? "0" : "-1"}" aria-selected="${ui.range === "3d"}" class="${ui.range === "3d" ? "on" : ""}" data-tu-range="3d" data-fk="range:3d">${esc(tx("stats.lastDays", "近 {n} 天", { n: 3 }))}</button>
                <button type="button" role="tab" tabindex="${ui.range === "7d" ? "0" : "-1"}" aria-selected="${ui.range === "7d"}" class="${ui.range === "7d" ? "on" : ""}" data-tu-range="7d" data-fk="range:7d">${esc(tx("stats.lastDays", "近 {n} 天", { n: 7 }))}</button>
              </div>
            </div>
            <div${hold}>${ui.dim === "projects" ? renderProjectsTab(rg, ui, icoFn) : renderModelsTab(summaryData, rg, ui, opts)}</div>
          </div>

          ${renderHeatmap(summaryData, todayData, ui, opts, hold)}
        </div>
      </div>
    </section>`;
  }

  function renderAttentionSection(data, ui, opts) {
    const icoFn = opts.ico;
    const days = ui.attDays === 30 ? 30 : 7;
    const a = data?.attention?.[days];
    const attErr = data?.attentionError;

    let bodyHtml;
    if (attErr && !a) {
      bodyHtml = `<div class="skel-err"><p class="ext-warn bad"><b>${esc(tx("stats.att.failed", "暂时无法读取注意力汇总"))}</b>${esc(locServer(attErr))}</p><button type="button" class="btn small" data-stats-retry>${esc(tx("auto.retry", "重试"))}</button></div>`;
    } else if (!a) {
      bodyHtml = `<div class="st-skel-att" role="status" aria-label="${esc(tx("stats.att.loading", "正在读取近 {n} 天注意力统计…", { n: days }))}"><div class="st-skel-att-kpis" aria-hidden="true"><span class="skel-line"></span><span class="skel-line"></span><span class="skel-line"></span></div><div class="st-skel-att-rows" aria-hidden="true"><span class="skel-line"></span><span class="skel-line short"></span></div></div>`;
    } else {
      const handled = Number(a.collie_handled) || 0;
      const dialogs = Number(a.collie_dialogs) || 0;
      const acks = Number(a.silent_acks) || 0;
      const decisions = Number(a.human_decisions) || 0;
      const closed = Number(a.closed_tasks) || 0;
      const samples = Number(a.response_samples) || 0;
      const totalTouch = handled + decisions;
      const savedPct = totalTouch > 0 ? Math.round((handled * 100) / totalTouch) : null;
      const isEmpty = totalTouch === 0 && closed === 0 && samples === 0;
      const lowSamples = samples < 3;

      bodyHtml = isEmpty ? `
        <div class="st-empty-box">
          <b>${esc(tx("stats.att.empty", "近 {n} 天暂无免打扰与决策记录", { n: days }))}</b>
          ${esc(tx("stats.att.emptySub", "当 Duomu 在后台静默代答终端确认、安静消化回执或完成任务结案后，这里会自动汇总帮你省下的打扰次数与你的响应节奏。"))}
        </div>` : `
        <div class="att-lead">
          <div class="att-lead-main">
            <span class="att-lead-num">${esc(tx("stats.att.times", "{n} 次", { n: fmtNum(handled) }))}</span>
            <span class="att-lead-copy">${tx("stats.att.lead", "近 {n} 天 Duomu 帮你免打扰（静默代答 <b>{a}</b> 次 · 安静回执 <b>{b}</b> 次）", { n: days, a: dialogs, b: acks })}</span>
          </div>
          <span class="att-ratio-pill${savedPct == null ? " muted-pill" : ""}">${esc(savedPct == null ? tx("stats.att.none", "暂无交互") : tx("stats.att.saved", "挡掉 {n}% 无需打扰", { n: savedPct }))}</span>
        </div>

        <div class="att-bar-wrap">
          <div class="att-bar" aria-label="${esc(tx("stats.att.shareAria", "Duomu 免打扰与需你决策占比"))}">
            ${dialogs > 0 ? `<span style="width:${(dialogs / Math.max(1, totalTouch) * 100).toFixed(1)}%;background:var(--ok)" title="${esc(tx("stats.att.quietN", "静默代答 {n} 次", { n: dialogs }))}"></span>` : ""}
            ${acks > 0 ? `<span style="width:${(acks / Math.max(1, totalTouch) * 100).toFixed(1)}%;background:var(--card-turquoise)" title="${esc(tx("stats.att.receiptsN", "安静回执 {n} 次", { n: acks }))}"></span>` : ""}
            ${decisions > 0 ? `<span style="width:${(decisions / Math.max(1, totalTouch) * 100).toFixed(1)}%;background:var(--attn)" title="${esc(tx("stats.att.decideN", "需要你决策 {n} 项", { n: decisions }))}"></span>` : ""}
          </div>
          <div class="att-bar-legend">
            <span><i class="att-dot" style="background:var(--ok)"></i>${esc(tx("stats.att.quiet", "静默代答"))} <b>${dialogs}</b></span>
            <span><i class="att-dot" style="background:var(--card-turquoise)"></i>${esc(tx("stats.att.receipts", "安静回执"))} <b>${acks}</b></span>
            <span><i class="att-dot" style="background:var(--attn)"></i>${esc(tx("stats.att.decide", "需要你决策"))} <b>${decisions}</b></span>
          </div>
        </div>

        <div class="att-grid">
          <div class="att-cell">
            <div class="att-k">${esc(tx("stats.att.handled", "替你处理"))}</div>
            <div class="att-v">${fmtNum(handled)}</div>
            <div class="att-d">${esc(tx("stats.att.handledSub", "Duomu 代答的终端确认 {a} · 安静回执 {b}", { a: dialogs, b: acks }))}</div>
          </div>
          <div class="att-cell">
            <div class="att-k">${esc(tx("stats.att.decide", "需要你决策"))}</div>
            <div class="att-v">${fmtNum(decisions)}</div>
            <div class="att-d">${esc(tx("stats.att.decideSub", "发给你的选项 / 确认 / 终端审批"))}</div>
          </div>
          <div class="att-cell">
            <div class="att-k">${esc(tx("stats.att.closed", "已结案任务"))}</div>
            <div class="att-v">${fmtNum(closed)}</div>
            <div class="att-d">${esc(tx("stats.att.closedSub", "窗口内正常完成的任务数"))}</div>
          </div>
          <div class="att-cell">
            <div class="att-k">${esc(tx("stats.att.median", "你的响应中位"))}</div>
            <div class="att-v${lowSamples ? " is-empty" : ""}">${esc(lowSamples ? tx("stats.lowSamples", "样本不足") : fmtDur(a.response_median_sec))}</div>
            <div class="att-d">${esc(lowSamples ? tx("stats.att.medianLow", "仅 {n} 次可计时响应（满 3 次计算）", { n: samples }) : tx("stats.att.medianSub", "基于 {n} 次可计时响应", { n: samples }))}</div>
          </div>
        </div>`;
    }

    return `<section class="st-section" id="sec-attention" aria-labelledby="sec-attention-h">
      <div class="st-sec-head">
        <div class="st-sec-title-wrap">
          <h2 class="st-sec-title" id="sec-attention-h">
            ${icon("shield-check", icoFn)}
            <span>${esc(tx("stats.att.title", "节省的注意力"))}</span>
          </h2>
          <span class="st-sec-desc">${esc(tx("stats.att.desc", "Duomu 替你挡了多少打扰、省了多少注意力（直接聚合现有对话与任务记录）"))}</span>
        </div>
        <div class="st-sec-right">
          <button type="button" class="tu-info-btn" id="att-formula-btn" data-fk="att-formula" aria-expanded="${!!ui.attFormulaOpen}" aria-controls="att-formula-box" title="${esc(tx("stats.att.methodTip", "查看免打扰统计口径"))}">
            ${icon("info", icoFn)}<span>${esc(tx("stats.method", "口径"))}</span>
          </button>
          <div class="seg" role="tablist" aria-label="${esc(tx("stats.att.windowAria", "注意力统计窗口"))}" data-tablist="attDays">
            <button type="button" role="tab" tabindex="${days === 7 ? "0" : "-1"}" aria-selected="${days === 7}" class="${days === 7 ? "on" : ""}" data-att-days="7" data-fk="att:7">${esc(tx("stats.lastDays", "近 {n} 天", { n: 7 }))}</button>
            <button type="button" role="tab" tabindex="${days === 30 ? "0" : "-1"}" aria-selected="${days === 30}" class="${days === 30 ? "on" : ""}" data-att-days="30" data-fk="att:30">${esc(tx("stats.lastDays", "近 {n} 天", { n: 30 }))}</button>
          </div>
        </div>
      </div>

      <div class="tu-formula-box" id="att-formula-box"${ui.attFormulaOpen ? "" : " hidden"}>
        ${tx("stats.att.methodHandled", "<b>帮你免打扰（替你处理）</b>：含 Duomu 自动代答的终端确认，以及标记为安静回执、无需打扰你的消息；不以 28 秒宽限作为计数条件。")}<br>
        ${tx("stats.att.methodMedian", "<b>响应中位</b>：仅统计窗口内有明确回复/点选时间戳的响应（排除无时间戳的忽略操作）；满 3 条样本后计算中位数，避免小样本失真。")}
      </div>

      <div class="st-card">
        ${bodyHtml}
        <div class="att-foot">
          <span class="att-foot-l">${esc(tx("stats.att.foot", "统计窗口：近 {n} 天 · 聚合现有对话与任务记录，不额外采集内容。", { n: days }))}</span>
          <a class="att-foot-link" href="#/auto/events/logs?cat=saved&amp;days=${days}">${esc(tx("stats.viewFacts", "查看事实记录"))} →</a>
        </div>
      </div>
    </section>`;
  }

  function renderPage(data, ui = {}, opts = {}) {
    const expandedGroups = {
      dev: !!(ui.expandedGroups?.dev ?? ui.showAllDev),
      other: !!(ui.expandedGroups?.other ?? ui.showAllOther),
      unknown: !!(ui.expandedGroups?.unknown ?? ui.showAllUnknown),
    };
    const state = {
      dim: ui.dim === "models" ? "models" : "projects",
      range: ["1d", "3d", "7d"].includes(ui.range) ? ui.range : "7d",
      attDays: ui.attDays === 30 ? 30 : 7,
      formulaOpen: !!ui.formulaOpen,
      attFormulaOpen: !!ui.attFormulaOpen,
      showAllOther: expandedGroups.other,
      expandedGroups,
      selectedRow: ui.selectedRow || null,
      selectedCell: ui.selectedCell || null,
      hmFocus: ui.hmFocus || null,
      chartTipOpen: !!ui.chartTipOpen,
    };
    return `<div class="st-page">
      <div class="st-page-head">
        <div>
          <h1 class="st-page-title" id="stats-page-title" tabindex="-1">${esc(tx("stats.title", "统计"))}</h1>
          <p class="st-page-sub">${esc(tx("stats.sub", "查看 Token 消耗与 Duomu 帮你免打扰的情况"))}</p>
        </div>
      </div>
      ${renderTokenSection(data, state, opts)}
      ${renderAttentionSection(data, state, opts)}
    </div>`;
  }

  // New figures arrive on their own, also between a press and its release, and a
  // press is only a click if its button is still there. So a redraw leaves the
  // tab buttons and what holds them in the page, and replaces everything else.
  const KEPT = ".seg, .seg > button";
  const isKept = (node) => node.nodeType === 1 && (node.matches(KEPT) || !!node.querySelector(KEPT));
  const keptKey = (el) => el.id || el.dataset.fk || el.dataset.tablist || el.classList[0];
  function patchKept(live, next) {
    for (const { name } of [...live.attributes]) if (!next.hasAttribute(name)) live.removeAttribute(name);
    for (const { name, value } of next.attributes) if (live.getAttribute(name) !== value) live.setAttribute(name, value);
    if (live.isEqualNode(next)) return;
    const kept = new Map([...live.children].filter(isKept).map((el) => [keptKey(el), el]));
    let at = live.firstChild;
    const dropUntil = (end) => { while (at !== end) { const node = at; at = at.nextSibling; node.remove(); } };
    for (const node of [...next.childNodes]) {
      const mine = isKept(node) && kept.get(keptKey(node));
      if (!mine) { live.insertBefore(node, at); continue; }
      dropUntil(mine);
      patchKept(mine, node);
      at = mine.nextSibling;
    }
    dropUntil(null);
  }
  // Puts html in body; bindStatsContainer has to run after it.
  function drawPage(body, html) {
    const template = document.createElement("template");
    template.innerHTML = html;
    const live = body.querySelector(".st-page"), next = template.content.querySelector(".st-page");
    if (live && next) { patchKept(live, next); live._statsBound = false; }
    else body.innerHTML = html;
    body._html = html;
  }

  window.duomuStats = {
    renderPage,
    drawPage,
    renderTodayShortcut,
    formatCellReadout,
    recordedDayIndices,
    fmtTok,
    fmtDur,
    fmtHM,
    paceMeta,
  };
})();
