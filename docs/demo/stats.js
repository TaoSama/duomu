// Pure renderer for the Devices -> Stats tab (Token usage + Attention saved)
// and the compact Today Token shortcut card on Devices -> Computers.
// Side-effect-free string rendering so it is directly unit-testable in Node.
(() => {
  "use strict";

  const MODEL_COLORS = ["var(--tu-m1)", "var(--tu-m2)", "var(--tu-m3)", "var(--tu-m4)", "var(--tu-m5)"];
  const AGENT_LABELS = { codex: "Codex", antigravity: "Antigravity", claude: "Claude", gemini: "Gemini" };
  const PROJECT_TOP_LIMIT = 5;

  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const fmtTok = (n) => {
    if (n == null || !Number.isFinite(n) || n < 0) return "0";
    if (n < 1e3) return String(Math.round(n));
    if (n < 1e6) return (n / 1e3 >= 100 ? (n / 1e3).toFixed(0) : (n / 1e3).toFixed(1)) + "K";
    if (n < 1e9) return (n / 1e6 >= 100 ? (n / 1e6).toFixed(0) : (n / 1e6 >= 10 ? (n / 1e6).toFixed(1) : (n / 1e6).toFixed(2))) + "M";
    return (n / 1e9 >= 10 ? (n / 1e9).toFixed(1) : (n / 1e9).toFixed(2)) + "B";
  };

  const fmtPct = (v) => (!v || v <= 0 ? "0%" : v < 0.1 ? "<0.1%" : v < 10 ? v.toFixed(1) + "%" : Math.round(v) + "%");
  const fmtNum = (n) => Math.round(n || 0).toLocaleString("en-US");
  const fmtDur = (sec) => {
    if (sec == null || !Number.isFinite(sec)) return "样本不足";
    if (sec < 60) return `${Math.max(1, Math.round(sec))} 秒`;
    if (sec < 3600) return `${Math.round(sec / 60)} 分钟`;
    return `${(sec / 3600).toFixed(1)} 小时`;
  };

  const fmtHM = (nowHour) => {
    const clamped = Math.max(0, Math.min(23.99, Number(nowHour) || 0));
    const h = Math.floor(clamped);
    const m = Math.min(59, Math.round((clamped - h) * 60));
    return `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
  };

  const dayLabel = (dateStr, idx, total) => {
    if (idx === total - 1) return "今天";
    const parts = String(dateStr || "").split("-").map(Number);
    if (parts.length !== 3 || parts.some((x) => !Number.isFinite(x))) return String(dateStr || "");
    const [y, m, d] = parts;
    const wd = ["周日", "周一", "周二", "周三", "周四", "周五", "周六"][new Date(y, m - 1, d).getDay()];
    return `${m}月${d}日${wd}`;
  };

  const shortDay = (dateStr, idx, total) => {
    if (idx === total - 1) return "今天";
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
      text = "首日无基线 · 满 1 完整日后启用";
      shortText = "首日无基线";
    } else if (partial) {
      text = `覆盖不全（${online}/${total} 台在线）· 暂不与全量基线比较`;
      shortText = `部分覆盖 ${online}/${total}`;
      cls = "up";
    } else if (usualByNow <= 0) {
      text = "此时段平时无记录";
      shortText = "平时无记录";
    } else if (ahead > 3) {
      cls = "up";
      text = `↑ 比平时同刻多 ${ahead}%`;
      shortText = `比平时 ↑${ahead}%`;
    } else if (ahead < -3) {
      cls = "down";
      text = `↓ 比平时同刻少 ${Math.abs(ahead)}%`;
      shortText = `比平时 ↓${Math.abs(ahead)}%`;
    } else {
      text = "与平时同刻持平";
      shortText = "与平时持平";
    }
    return { hasBaseline, partial, canCompare, online, total, ahead, usualByNow, cls, text, shortText };
  }

  // Compact Today Token summary card placed inside Devices -> Computers tab.
  function renderTodayShortcut(todayData, opts = {}) {
    const icoFn = opts.ico;
    const loading = !!opts.loading && !todayData;
    const fallbackToday = Number(opts.fallbackToday) || 0;
    const fallbackPerMin = Number(opts.fallbackPerMin) || 0;

    if (loading) {
      return `<button type="button" class="mc-tok-summary" data-goto-stats aria-label="查看今日 Token 统计明细">
        <span class="mc-tok-main">
          <span class="mc-tok-ic">${icon("zap", icoFn)}</span>
          <span class="mc-tok-copy">
            <span class="mc-tok-top"><span class="mc-tok-lbl">今日 Token</span><span class="mc-tok-val">${fallbackToday > 0 ? fmtTok(fallbackToday) : "…"}</span></span>
            <span class="mc-tok-sub">正在读取今日用量汇总…</span>
          </span>
        </span>
        <span class="mc-tok-go"><span>查看明细</span>${icon("chevron-right", icoFn)}</span>
      </button>`;
    }

    const pace = todayData?.pace || {};
    const pm = paceMeta(pace);
    const todayVal = todayData ? (Number(pace.today) || 0) : fallbackToday;
    const perMin = todayData ? (Number(todayData.per_minute) || 0) : fallbackPerMin;
    const cacheHit = Number(todayData?.cache_hit) || 0;
    const requests = Number(todayData?.requests) || 0;

    const pillHtml = todayData && todayVal > 0
      ? `<span class="mc-tok-pill ${pm.cls}">${esc(pm.shortText)}</span>`
      : (pm.partial ? `<span class="mc-tok-pill up">${esc(pm.shortText)}</span>` : "");

    const subParts = [];
    if (!todayData) {
      subParts.push(todayVal > 0 ? `${fmtTok(perMin)}/分 · 点击查看完整统计` : "点击查看 Token 消耗与节省的注意力");
    } else if (todayVal === 0 && !pm.hasBaseline) {
      subParts.push("今日暂无 Token 记录 · 点击查看统计与注意力");
    } else {
      if (pm.canCompare && (pace.projected || 0) > 0) subParts.push(`预计全天 ≈ ${fmtTok(pace.projected)}`);
      else if (pm.partial) subParts.push(`仅在线 ${pm.online}/${pm.total} 台，暂不预测`);
      if (perMin > 0) subParts.push(`${fmtTok(perMin)}/分`);
      if (requests > 0 && cacheHit > 0) subParts.push(`缓存 ${cacheHit.toFixed(1)}%`);
      if (!subParts.length) subParts.push(`${fmtNum(requests)} 次请求 · 点击查看明细`);
    }

    return `<button type="button" class="mc-tok-summary" data-goto-stats aria-label="今日 Token ${esc(fmtTok(todayVal))}，点击查看统计明细">
      <span class="mc-tok-main">
        <span class="mc-tok-ic">${icon("zap", icoFn)}</span>
        <span class="mc-tok-copy">
          <span class="mc-tok-top">
            <span class="mc-tok-lbl">今日 Token</span>
            <span class="mc-tok-val">${fmtTok(todayVal)}</span>
            ${pillHtml}
          </span>
          <span class="mc-tok-sub">${esc(subParts.join(" · "))}</span>
        </span>
      </span>
      <span class="mc-tok-go"><span>查看明细</span>${icon("chevron-right", icoFn)}</span>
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
        <text class="tu-chart-lbl" x="${(W - padR).toFixed(1)}" y="${projTextY.toFixed(1)}" text-anchor="end" fill="var(--fg)" font-size="${fsLbl}" font-weight="600">预计 ${fmtTok(projected)}</text>
        <text class="tu-chart-lbl" x="${(W - padR).toFixed(1)}" y="${usualTextY.toFixed(1)}" text-anchor="end" fill="var(--t-meta)" font-size="${fsAxis}">平时 ${fmtTok(usualDay)}</text>`;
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
      else if (h === curHIdx) { kind = "now"; lbl = `${nowHM}（当前）`; tc = String(Math.round(todayVal)); uc = Math.round(usualByNow); }
      else if (showCompare && projByHour[h + 1] != null) { pc = String(Math.round(projByHour[h + 1])); }
      return `<rect class="tu-hit" x="${x1.toFixed(1)}" y="${padT}" width="${w.toFixed(1)}" height="${plotH}" fill="transparent" data-kind="${kind}" data-lbl="${esc(lbl)}" data-tc="${tc}" data-uc="${uc}" data-pc="${pc}"/>`;
    }).join("");

    const nowSummaryText = showCompare
      ? `${nowHM}（当前）累计 · 今日 ${fmtTok(todayVal)} / 平时同刻 ${fmtTok(usualByNow)}`
      : `${nowHM}（当前）累计 · 今日 ${fmtTok(todayVal)}`;
    const mobileTapOverlay = coarse
      ? `<button type="button" class="tu-chart-tap" id="tu-chart-tap" data-fk="chart-tap" aria-expanded="${!!ui.chartTipOpen}" aria-label="查看 ${nowHM} 累计与基线摘要"></button>`
      : "";

    return `<svg class="tu-chart-svg" viewBox="0 0 ${W} ${H}" role="img" aria-label="今日 24 小时 Token 累计与预计曲线">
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
      <text class="tu-chart-lbl" x="${nowLabelX.toFixed(1)}" y="${nowLabelY.toFixed(1)}" text-anchor="${nowLabelAnchor}" fill="var(--fg)" font-size="${fsLbl}" font-weight="600">现在 ${fmtTok(todayVal)}</text>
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
      <span>输入 <b>${fmtTok(inT)}</b></span>
      <span>输出 <b>${fmtTok(outT)}</b></span>
      <span>缓存读 <b>${fmtTok(cr)}</b></span>
      <span>缓存写 <b>${fmtTok(cw)}</b></span>
      <span>缓存命中 <b>${hit}</b></span>
      <span>请求 <b>${fmtNum(req)}</b></span>
    </div>`;
  }

  function renderProjectsTab(rg, ui, icoFn) {
    const projects = Array.isArray(rg?.projects) ? rg.projects : [];
    if (!projects.length || !(rg?.total > 0)) {
      return `<div class="st-empty-box"><b>所选时段暂无项目用量记录</b>运行中的 Agent 产生 Token 消耗后，这里会按 Git 仓库与工作目录自动归类展示。</div>`;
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
        return `<button type="button" class="tu-row-btn${sel ? " on" : ""}" data-tu-row="${esc(rk)}" data-fk="row:${esc(rk)}" aria-expanded="${sel}">
          <span class="tu-row-name">${rowIcon(p)}<span title="${esc(p.name)}">${esc(p.name)}</span></span>
          <span class="tu-row-bar"><i style="width:${bw.toFixed(1)}%;background:${color}"></i></span>
          <span class="tu-row-val">${fmtTok(p.total)}</span>
          <span class="tu-row-pct">${fmtPct(pct)}</span>
        </button>${sel ? renderRowDetail(p) : ""}`;
      }).join("");
      const moreBtn = hiddenCount > 0
        ? `<button type="button" class="tu-more-btn" data-tu-more="1" data-tu-group="${groupKey}" data-fk="more:${groupKey}" aria-expanded="false">显示其余 ${hiddenCount} 项</button>`
        : (expanded && list.length > PROJECT_TOP_LIMIT
          ? `<button type="button" class="tu-more-btn" data-tu-more="0" data-tu-group="${groupKey}" data-fk="more:${groupKey}" aria-expanded="true">收起其余项</button>`
          : "");
      return `<div class="tu-group-h">
          <span class="g-l"><span class="g-dot" style="background:${color}"></span>${title}</span>
          <span class="g-r"><span>${fmtTok(sum)}</span><span class="g-pct">${fmtPct(sum / total * 100)}</span></span>
        </div>
        <div class="tu-rows">${rowsHtml}${moreBtn}</div>`;
    };

    const barHtml = `<div class="tu-cat-bar" aria-label="开发与非开发占比">
      ${devSum > 0 ? `<span style="width:${(devSum / total * 100).toFixed(1)}%;background:var(--tu-dev)" title="开发 ${fmtPct(devSum / total * 100)}"></span>` : ""}
      ${othSum > 0 ? `<span style="width:${(othSum / total * 100).toFixed(1)}%;background:var(--tu-other)" title="非开发 ${fmtPct(othSum / total * 100)}"></span>` : ""}
      ${unkSum > 0 ? `<span style="width:${(unkSum / total * 100).toFixed(1)}%;background:var(--fg-4);opacity:.45" title="未归属 ${fmtPct(unkSum / total * 100)}"></span>` : ""}
    </div>`;

    return barHtml
      + drawGroup("dev", "开发", "var(--tu-dev)", devSum, devList)
      + drawGroup("other", "非开发", "var(--tu-other)", othSum, othList)
      + (unkSum > 0 ? drawGroup("unknown", "未归属", "var(--fg-4)", unkSum, unkList) : "");
  }

  function renderModelsTab(summaryData, rg, ui, opts) {
    const models = Array.isArray(rg?.models) ? rg.models : [];
    if (!models.length || !(rg?.total > 0)) {
      return `<div class="st-empty-box"><b>所选时段暂无模型用量记录</b>有调用记录后，这里会按模型展示分时段堆叠柱图与占比明细。</div>`;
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
        if (!other) other = { model: "其他模型", total: 0, in_tok: 0, out_tok: 0, cache_read: 0, cache_write: 0, req: 0, by_slot: {}, isOther: true };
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
          lbl = `<text x="${lx.toFixed(1)}" y="${H - 3}" text-anchor="${anchor}" fill="var(--t-meta)" font-size="${fsAxis}">${idx}时</text>`;
        }
      } else {
        const anchor = idx === 0 ? "start" : idx === slots.length - 1 ? "end" : "middle";
        const lx = idx === 0 ? Math.max(padX, x) : idx === slots.length - 1 ? Math.min(W - padX, x + barW) : x + barW / 2;
        lbl = `<text x="${lx.toFixed(1)}" y="${H - 3}" text-anchor="${anchor}" fill="var(--t-meta)" font-size="${fsAxis}">${shortDay(sk, idx, slots.length)}</text>`;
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

    return `<div class="tu-mchart"><svg viewBox="0 0 ${W} ${H}" role="img" aria-label="模型用量分布柱图">${bars}</svg></div>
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
    if (d.recorded === false) return `${lbl} ${String(h).padStart(2, "0")}:00 · 无记录`;
    const v = d.hours ? d.hours[h] : 0;
    return `${lbl} ${String(h).padStart(2, "0")}:00 · ${fmtTok(v || 0)}`;
  }

  function renderHeatmap(summaryData, todayData, ui, opts) {
    const days = Array.isArray(summaryData?.heatmap_7d) ? summaryData.heatmap_7d : [];
    if (!days.length) {
      return `<div class="tu-pane"><div class="tu-panel-bar"><span class="tu-panel-title">最近 7 天 · 每小时</span></div><div class="st-empty-box"><b>暂无热力图数据</b>产生用量后将按小时展示近 7 天活跃分布。</div></div>`;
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
        const tip = future
          ? `${lbl} ${String(h).padStart(2, "0")}:00（未到）`
          : nodata ? `${lbl} ${String(h).padStart(2, "0")}:00（无记录）`
          : `${lbl} ${String(h).padStart(2, "0")}:00 · ${fmtTok(v || 0)}`;
        const cls = `tu-hm-cell${future ? " future" : ""}${nodata ? " nodata" : ""}${isSel ? " sel" : ""}`;
        if (coarse) return `<span class="${cls}" data-lv="${lv}" data-hm-d="${di}" data-hm-h="${h}" aria-hidden="true"></span>`;
        const dis = future || nodata;
        return `<button type="button" class="${cls}" role="gridcell" tabindex="${isTab ? "0" : "-1"}" aria-selected="${isSel}" data-lv="${lv}" data-hm-d="${di}" data-hm-h="${h}" title="${esc(tip)}" aria-label="${esc(tip)}"${dis ? " disabled" : ""}></button>`;
      }).join("");
      return `<div class="tu-hm-day${isToday ? " today" : ""}${isUnrecDay ? " nodata" : ""}">${lbl}</div><div class="tu-hm-cells" role="row">${cells}</div>`;
    }).join("");

    const readoutText = selectedCell
      ? formatCellReadout(days, selectedCell.dIdx, selectedCell.h)
      : (coarse ? "用下方日期与时段查看具体用量" : "点击或用方向键查看具体时段");

    const pickD = recDays.includes(active.dIdx) ? active.dIdx : recDays[recDays.length - 1];
    const recPos = recDays.indexOf(pickD);
    const maxHForDay = pickD === days.length - 1 ? curH : 23;
    const pickH = Math.max(0, Math.min(active.h, maxHForDay));
    const dayOpts = days.map((d, di) => {
      const unrec = d.recorded === false;
      return `<option value="${di}"${di === pickD ? " selected" : ""}${unrec ? " disabled" : ""}>${esc(dayLabel(d.date, di, days.length))} · ${unrec ? "无记录" : fmtTok(d.total || 0)}</option>`;
    }).join("");
    const hourOpts = Array.from({ length: maxHForDay + 1 }, (_, h) => {
      const v = days[pickD]?.hours?.[h];
      return `<option value="${h}"${h === pickH ? " selected" : ""}>${String(h).padStart(2, "0")}:00 · ${days[pickD].recorded === false ? "无记录" : fmtTok(v || 0)}</option>`;
    }).join("");

    return `<div class="tu-pane">
      <div class="tu-panel-bar">
        <span class="tu-panel-title">最近 7 天 · 每小时</span>
        <span class="tu-sel-readout" id="tu-hm-readout" aria-live="polite" aria-atomic="true">${esc(readoutText)}</span>
      </div>
      <div class="tu-hm-grid${coarse ? " is-preview" : ""}" id="tu-hm-grid" role="${coarse ? "img" : "grid"}" aria-label="最近 7 天每小时 Token 热力图">${rows}</div>
      <div class="tu-hm-axis">
        <span></span>
        <div class="tu-hm-ticks"><span>0时</span><span>6时</span><span>12时</span><span>18时</span></div>
      </div>
      <div class="tu-hm-foot">
        ${hasMissing ? '<span class="tu-hm-swatch nodata"></span><span>无记录</span><span style="margin:0 4px;opacity:.4">·</span>' : ""}
        <span>少</span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-0)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-1)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-2)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-3)"></span>
        <span class="tu-hm-swatch" style="background:var(--tu-hm-4)"></span>
        <span>多</span>
      </div>
      <div class="tu-hm-picker" aria-label="按日期与时段查看热力图">
        <div class="tu-hm-pick-row">
          <button type="button" class="tu-hm-step" id="hm-prev-d" data-fk="hm-prev-d" aria-label="前一天"${recPos <= 0 ? " disabled" : ""}>${icon("chevron-left", icoFn)}</button>
          <select class="tu-hm-select" id="hm-sel-d" data-fk="hm-sel-d" aria-label="选择日期">${dayOpts}</select>
          <button type="button" class="tu-hm-step" id="hm-next-d" data-fk="hm-next-d" aria-label="后一天"${recPos >= recDays.length - 1 ? " disabled" : ""}>${icon("chevron-right", icoFn)}</button>
        </div>
        <div class="tu-hm-pick-row">
          <button type="button" class="tu-hm-step" id="hm-prev-h" data-fk="hm-prev-h" aria-label="上一小时"${pickH <= 0 ? " disabled" : ""}>${icon("chevron-left", icoFn)}</button>
          <select class="tu-hm-select" id="hm-sel-h" data-fk="hm-sel-h" aria-label="选择时段">${hourOpts}</select>
          <button type="button" class="tu-hm-step" id="hm-next-h" data-fk="hm-next-h" aria-label="下一小时"${pickH >= maxHForDay ? " disabled" : ""}>${icon("chevron-right", icoFn)}</button>
        </div>
      </div>
      <p class="tu-hm-note">每个方格代表你所在时区的 1 小时，颜色深浅按已记录非零时段的四分位排位着色${hasMissing ? "；虚线空框表示无记录（区别于 0 用量）" : ""}。</p>
    </div>`;
  }

  function renderTokenSection(data, ui, opts) {
    const icoFn = opts.ico;
    const todayData = data?.today;
    const summaryData = data?.summary;

    if (data?.tokenError && !todayData && !summaryData) {
      return `<section class="st-section" id="sec-token" aria-labelledby="sec-token-h">
        <div class="st-sec-head">
          <div class="st-sec-title-wrap">
            <h2 class="st-sec-title" id="sec-token-h">${icon("zap", icoFn)}<span>Token 用量</span></h2>
            <span class="st-sec-desc">今日消耗节奏与全天预计、近 7 天每小时分布，以及按项目与按模型归因</span>
          </div>
        </div>
        <div class="st-card"><div class="st-empty-box"><b>暂时无法读取 Token 统计</b>${esc(data.tokenError)}</div></div>
      </section>`;
    }

    if (!todayData || !summaryData) {
      return `<section class="st-section" id="sec-token" aria-labelledby="sec-token-h">
        <div class="st-sec-head">
          <div class="st-sec-title-wrap">
            <h2 class="st-sec-title" id="sec-token-h">${icon("zap", icoFn)}<span>Token 用量</span></h2>
            <span class="st-sec-desc">今日消耗节奏与全天预计、近 7 天每小时分布，以及按项目与按模型归因</span>
          </div>
        </div>
        <div class="st-card"><div class="st-empty-box" role="status">正在读取 Token 统计…</div></div>
      </section>`;
    }

    const pace = todayData.pace || {};
    const pm = paceMeta(pace);
    const baselineDays = Number(pace.baseline_days) || 0;
    const offlineNames = Array.isArray(pace.offline_machines) ? pace.offline_machines : [];
    const offlineNote = offlineNames.length
      ? `${offlineNames.join("、")} 离线，今日仅统计在线电脑（离线前已同步数据待重新上线后合并）`
      : "存在离线电脑，今日仅统计在线电脑（离线前已同步数据待重新上线后合并）";
    const updatedText = todayData.now ? `更新于 ${fmtHM(todayData.now_hour)}` : "";
    const chartCaption = !pm.hasBaseline
      ? "暂无完整历史日，仅显示今日累计"
      : pm.partial
        ? "存在离线节点导致覆盖范围与历史不一致，已暂停全量预测"
        : `灰虚线：近 ${baselineDays || 7} 个完整日均值 · 蓝虚线：今日 + 剩余均值`;

    const rg = summaryData.ranges?.[ui.range] || { total: 0, projects: [], models: [], agents: {} };
    const ag7 = summaryData.ranges?.["7d"]?.agents || {};
    const agentEntries = Object.entries(ag7).filter(([, v]) => v > 0).sort((a, b) => b[1] - a[1]);
    const agentSummaryHtml = agentEntries.length
      ? agentEntries.map(([k, v], i) => `<span>${i === 0 ? "7 天按 Agent：" : ""}${esc(AGENT_LABELS[k] || k)} <b>${fmtTok(v)}</b></span>`).join("")
      : `<span>7 天按 Agent：暂无记录</span>`;

    const requests = Number(todayData.requests) || 0;
    const perMin = Number(todayData.per_minute) || 0;
    const cacheHitText = requests > 0 ? `${(Number(todayData.cache_hit) || 0).toFixed(1)}%` : "—";

    return `<section class="st-section" id="sec-token" aria-labelledby="sec-token-h">
      <div class="st-sec-head">
        <div class="st-sec-title-wrap">
          <h2 class="st-sec-title" id="sec-token-h">
            ${icon("zap", icoFn)}
            <span>Token 用量</span>
            ${pm.partial ? `<span class="tag attn">部分覆盖 ${pm.online}/${pm.total}</span>` : ""}
          </h2>
          <span class="st-sec-desc">今日消耗节奏与全天预计、近 7 天每小时分布，以及按项目与按模型归因</span>
        </div>
        <div class="st-sec-right">
          <button type="button" class="tu-info-btn" id="tu-formula-btn" data-fk="formula" aria-expanded="${!!ui.formulaOpen}" aria-controls="tu-formula-box" title="查看基线与预测口径">
            ${icon("info", icoFn)}<span>口径</span>
          </button>
        </div>
      </div>

      <div class="tu-formula-box" id="tu-formula-box"${ui.formulaOpen ? "" : " hidden"}>
        <b>平时基线</b>：至少需要 1 个完整历史日（不含今天）；1–6 日按已有完整日均值计算，满 7 日后滚动取近 7 个完整日均值（当前有效样本：<b>${baselineDays} 个完整日</b>）。<br>
        <b>预计全天</b>：今日已用 + 基线剩余时段均值。跨机若存在离线节点致今日与历史覆盖电脑范围不一致，则隐藏偏差与全量预计，待上线补齐后恢复。
      </div>

      <div class="st-card">
        <div class="tu-hero">
          ${pm.partial ? `<div class="tu-coverage-warn" role="status">${icon("triangle-alert", icoFn)}<span>当前仅 <b>${pm.online}/${pm.total}</b> 台在线（${esc(offlineNote)}）。因覆盖范围与全量历史不一致，已隐藏同刻偏差与全量预计。</span></div>` : ""}

          <div class="tu-hero-kpi">
            <div class="tu-hero-nums">
              <div>
                <div class="tu-stat-lbl">${pm.partial ? `今日已用（仅在线 ${pm.online} 台）` : "今日已用"}</div>
                <div class="tu-stat-big">${fmtTok(pace.today || 0)}</div>
              </div>
              <div>
                <div class="tu-stat-lbl">预计全天</div>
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
            <span>${esc(updatedText)}</span>
          </div>

          <div class="tu-rt-grid">
            <div class="tu-rt-cell">
              <div class="tu-rt-val"><span class="tu-live-dot${perMin > 0 ? "" : " idle"}" aria-hidden="true"></span>${fmtTok(perMin)}</div>
              <div class="tu-rt-lbl">每分钟（采样）</div>
            </div>
            <div class="tu-rt-cell">
              <div class="tu-rt-val">${cacheHitText}</div>
              <div class="tu-rt-lbl">缓存命中</div>
            </div>
            <div class="tu-rt-cell">
              <div class="tu-rt-val">${fmtNum(requests)}</div>
              <div class="tu-rt-lbl">次请求</div>
            </div>
          </div>
        </div>

        <div class="tu-sub-bar">
          <div class="tu-sub-totals">
            <span>近 7 天 <b>${fmtTok(summaryData.total_7d || 0)}</b></span>
            <span>近 30 天 <b>${fmtTok(summaryData.total_30d || 0)}</b></span>
          </div>
          <div class="tu-sub-agents">${agentSummaryHtml}</div>
        </div>

        <div class="tu-split">
          <div class="tu-pane">
            <div class="tu-panel-bar">
              <div class="seg" role="tablist" aria-label="分布维度" data-tablist="dim">
                <button type="button" role="tab" tabindex="${ui.dim === "projects" ? "0" : "-1"}" aria-selected="${ui.dim === "projects"}" class="${ui.dim === "projects" ? "on" : ""}" data-tu-dim="projects" data-fk="dim:projects">按项目</button>
                <button type="button" role="tab" tabindex="${ui.dim === "models" ? "0" : "-1"}" aria-selected="${ui.dim === "models"}" class="${ui.dim === "models" ? "on" : ""}" data-tu-dim="models" data-fk="dim:models">按模型</button>
              </div>
              <div class="seg" role="tablist" aria-label="统计范围" data-tablist="range">
                <button type="button" role="tab" tabindex="${ui.range === "1d" ? "0" : "-1"}" aria-selected="${ui.range === "1d"}" class="${ui.range === "1d" ? "on" : ""}" data-tu-range="1d" data-fk="range:1d">今天</button>
                <button type="button" role="tab" tabindex="${ui.range === "3d" ? "0" : "-1"}" aria-selected="${ui.range === "3d"}" class="${ui.range === "3d" ? "on" : ""}" data-tu-range="3d" data-fk="range:3d">近 3 天</button>
                <button type="button" role="tab" tabindex="${ui.range === "7d" ? "0" : "-1"}" aria-selected="${ui.range === "7d"}" class="${ui.range === "7d" ? "on" : ""}" data-tu-range="7d" data-fk="range:7d">近 7 天</button>
              </div>
            </div>
            ${ui.dim === "projects" ? renderProjectsTab(rg, ui, icoFn) : renderModelsTab(summaryData, rg, ui, opts)}
          </div>

          ${renderHeatmap(summaryData, todayData, ui, opts)}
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
      bodyHtml = `<div class="st-empty-box"><b>暂时无法读取注意力汇总</b>${esc(attErr)}</div>`;
    } else if (!a) {
      bodyHtml = `<div class="st-empty-box" role="status">正在读取近 ${days} 天注意力统计…</div>`;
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
          <b>近 ${days} 天暂无免打扰与决策记录</b>
          当 Duomu 在后台静默代答终端确认、安静消化回执或完成任务结案后，这里会自动汇总帮你省下的打扰次数与你的响应节奏。
        </div>` : `
        <div class="att-lead">
          <div class="att-lead-main">
            <span class="att-lead-num">${fmtNum(handled)} 次</span>
            <span class="att-lead-copy">近 ${days} 天 Duomu 帮你免打扰（静默代答 <b>${dialogs}</b> 次 · 安静回执 <b>${acks}</b> 次）</span>
          </div>
          <span class="att-ratio-pill${savedPct == null ? " muted-pill" : ""}">${savedPct == null ? "暂无交互" : `挡掉 ${savedPct}% 无需打扰`}</span>
        </div>

        <div class="att-bar-wrap">
          <div class="att-bar" aria-label="Duomu 免打扰与需你决策占比">
            ${dialogs > 0 ? `<span style="width:${(dialogs / Math.max(1, totalTouch) * 100).toFixed(1)}%;background:var(--ok)" title="静默代答 ${dialogs} 次"></span>` : ""}
            ${acks > 0 ? `<span style="width:${(acks / Math.max(1, totalTouch) * 100).toFixed(1)}%;background:var(--card-turquoise)" title="安静回执 ${acks} 次"></span>` : ""}
            ${decisions > 0 ? `<span style="width:${(decisions / Math.max(1, totalTouch) * 100).toFixed(1)}%;background:var(--attn)" title="需要你决策 ${decisions} 项"></span>` : ""}
          </div>
          <div class="att-bar-legend">
            <span><i class="att-dot" style="background:var(--ok)"></i>静默代答 <b>${dialogs}</b></span>
            <span><i class="att-dot" style="background:var(--card-turquoise)"></i>安静回执 <b>${acks}</b></span>
            <span><i class="att-dot" style="background:var(--attn)"></i>需要你决策 <b>${decisions}</b></span>
          </div>
        </div>

        <div class="att-grid">
          <div class="att-cell">
            <div class="att-k">替你处理</div>
            <div class="att-v">${fmtNum(handled)}</div>
            <div class="att-d">Duomu 代答的终端确认 ${dialogs} · 安静回执 ${acks}</div>
          </div>
          <div class="att-cell">
            <div class="att-k">需要你决策</div>
            <div class="att-v">${fmtNum(decisions)}</div>
            <div class="att-d">发给你的选项 / 确认 / 终端审批</div>
          </div>
          <div class="att-cell">
            <div class="att-k">已结案任务</div>
            <div class="att-v">${fmtNum(closed)}</div>
            <div class="att-d">窗口内正常完成的任务数</div>
          </div>
          <div class="att-cell">
            <div class="att-k">你的响应中位</div>
            <div class="att-v${lowSamples ? " is-empty" : ""}">${lowSamples ? "样本不足" : fmtDur(a.response_median_sec)}</div>
            <div class="att-d">${lowSamples ? `仅 ${samples} 次可计时响应（满 3 次计算）` : `基于 ${samples} 次可计时响应`}</div>
          </div>
        </div>`;
    }

    return `<section class="st-section" id="sec-attention" aria-labelledby="sec-attention-h">
      <div class="st-sec-head">
        <div class="st-sec-title-wrap">
          <h2 class="st-sec-title" id="sec-attention-h">
            ${icon("shield-check", icoFn)}
            <span>节省的注意力</span>
          </h2>
          <span class="st-sec-desc">Duomu 替你挡了多少打扰、省了多少注意力（直接聚合现有对话与任务记录）</span>
        </div>
        <div class="st-sec-right">
          <button type="button" class="tu-info-btn" id="att-formula-btn" data-fk="att-formula" aria-expanded="${!!ui.attFormulaOpen}" aria-controls="att-formula-box" title="查看免打扰统计口径">
            ${icon("info", icoFn)}<span>口径</span>
          </button>
          <div class="seg" role="tablist" aria-label="注意力统计窗口" data-tablist="attDays">
            <button type="button" role="tab" tabindex="${days === 7 ? "0" : "-1"}" aria-selected="${days === 7}" class="${days === 7 ? "on" : ""}" data-att-days="7" data-fk="att:7">近 7 天</button>
            <button type="button" role="tab" tabindex="${days === 30 ? "0" : "-1"}" aria-selected="${days === 30}" class="${days === 30 ? "on" : ""}" data-att-days="30" data-fk="att:30">近 30 天</button>
          </div>
        </div>
      </div>

      <div class="tu-formula-box" id="att-formula-box"${ui.attFormulaOpen ? "" : " hidden"}>
        <b>帮你免打扰（替你处理）</b>：含 Duomu 自动代答的终端确认，以及标记为安静回执、无需打扰你的消息；不以 28 秒宽限作为计数条件。<br>
        <b>响应中位</b>：仅统计窗口内有明确回复/点选时间戳的响应（排除无时间戳的忽略操作）；满 3 条样本后计算中位数，避免小样本失真。
      </div>

      <div class="st-card">
        ${bodyHtml}
        <div class="att-foot">
          <span class="att-foot-l">统计窗口：近 ${days} 天 · 聚合现有对话与任务记录，不额外采集内容。</span>
          <a class="att-foot-link" href="#/auto/events/logs?cat=saved&amp;days=${days}">${globalThis.DuomuI18n?.t("stats.viewFacts") ?? "查看事实记录"} →</a>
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
          <h1 class="st-page-title" id="stats-page-title" tabindex="-1">统计</h1>
          <p class="st-page-sub">查看 Token 消耗与 Duomu 帮你免打扰的情况</p>
        </div>
      </div>
      ${renderTokenSection(data, state, opts)}
      ${renderAttentionSection(data, state, opts)}
    </div>`;
  }

  window.duomuStats = {
    renderPage,
    renderTodayShortcut,
    formatCellReadout,
    recordedDayIndices,
    fmtTok,
    fmtDur,
    fmtHM,
    paceMeta,
  };
})();
