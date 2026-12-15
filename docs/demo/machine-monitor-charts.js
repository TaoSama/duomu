(() => {
  "use strict";

  const tx = (k, zh, v) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? String(zh).replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;

  const RANGES = {
    "1h":  { span: 3600,       step: 10,   agg: false, stepZh: "10s（10s 原值档）",  stepEn: "10s (raw tier)" },
    "6h":  { span: 6 * 3600,   step: 60,   agg: true,  stepZh: "1m（10s+1m 聚合）",  stepEn: "1m (10s+1m rollup)" },
    "24h": { span: 24 * 3600,  step: 240,  agg: true,  stepZh: "4m（1m 档聚合）",    stepEn: "4m (1m rollup)" },
    "7d":  { span: 7 * 86400,  step: 1800, agg: true,  stepZh: "30m（1m 档聚合）",   stepEn: "30m (1m rollup)" },
    "30d": { span: 30 * 86400, step: 7200, agg: true,  stepZh: "2h（10m 档聚合）",   stepEn: "2h (10m rollup)" },
  };
  const RANGE_KEYS = ["1h", "6h", "24h", "7d", "30d"];

  const DEFAULT_WATERMARKS = {
    blackbox_mem_pct: 85,
    guard_mem_crit_pct: 92,
    guard_psi_crit: 15,
    guard_confirm_samples: 2,
    guard_load_warn_per_core: 1.5,
    guard_load_crit_per_core: 3.0,
  };

  function fmtDurationShort(sec) {
    const s = Number(sec) || 0;
    if (s <= 0) return "—";
    if (s % 86400 === 0) return `${s / 86400}d`;
    if (s % 3600 === 0) return `${s / 3600}h`;
    if (s % 60 === 0) return `${s / 60}m`;
    return `${s}s`;
  }

  function fmtTime(ts, mode = "hm") {
    if (!ts) return "—";
    const d = new Date(ts * 1000);
    const pad = (n) => String(n).padStart(2, "0");
    const md = `${d.getMonth() + 1}/${d.getDate()}`;
    const hm = `${pad(d.getHours())}:${pad(d.getMinutes())}`;
    const hms = `${hm}:${pad(d.getSeconds())}`;
    if (mode === "hms") return hms;
    if (mode === "md") return md;
    if (mode === "mdhm") return `${md} ${hm}`;
    if (mode === "mdhms") return `${md} ${hms}`;
    return hm;
  }

  function levelClass(v, warn, crit) {
    if (v == null || Number.isNaN(v)) return "";
    return v >= crit ? "bad" : v >= warn ? "warn" : "";
  }

  // Read-only memory guard critical threshold directly from backend watermarks.
  function guardCritPct(wm) {
    const v = Number(wm?.guard_mem_crit_pct ?? wm?.mem_crit_pct);
    return Number.isFinite(v) && v > 0 ? v : DEFAULT_WATERMARKS.guard_mem_crit_pct;
  }

  function fmtPctLabel(v) {
    const r = Math.round(v * 10) / 10;
    return Number.isInteger(r) ? String(r) : r.toFixed(1);
  }

  // Extract explicit gap intervals. When the backend supplies recorded intervals
  // in `apiGaps`, those exact bounds take precedence so 40-minute outages stay
  // visible across 7d/30d windows and offline tails match last_sample_at.
  function extractGaps(points, from, to, step, online, apiGaps) {
    const labelFor = (kind) => kind === "offline"
      ? tx("mon.gapOffline", "已离线 · 无数据")
      : (kind === "trailing" ? tx("mon.gapTrailing", "暂无新样本") : tx("mon.gapHistorical", "断联缺口"));

    if (Array.isArray(apiGaps)) {
      const out = [];
      for (const g of apiGaps) {
        if (!g) continue;
        const start = Number(g.from ?? g.start);
        const end = Number(g.to ?? g.end);
        const visStart = Math.max(from, start);
        const visEnd = Math.min(to, end);
        if (!(visEnd > visStart)) continue;
        const kind = g.kind || "historical";
        out.push({ start, end, visStart, visEnd, kind, label: labelFor(kind) });
      }
      out.sort((a, b) => a.visStart - b.visStart);
      return out;
    }

    const gaps = [];
    const alive = (points || []).filter((p) => !p.gap);
    if (!alive.length) return gaps;
    const breakThreshold = Math.max(step * 2.5, 30);

    let prevAlive = null;
    let sawGapSentinel = false;
    for (const p of (points || [])) {
      if (p.gap) {
        sawGapSentinel = true;
        continue;
      }
      if (prevAlive && (sawGapSentinel || (p.t - prevAlive.t > breakThreshold))) {
        if (p.t > prevAlive.t) {
          gaps.push({
            start: prevAlive.t, end: p.t,
            visStart: Math.max(from, prevAlive.t), visEnd: Math.min(to, p.t),
            kind: "historical", label: labelFor("historical"),
          });
        }
      }
      prevAlive = p;
      sawGapSentinel = false;
    }

    const lastAlive = alive[alive.length - 1];
    const trailingThreshold = Math.max(step * 3, 40);
    if (sawGapSentinel || (!online && to - lastAlive.t > Math.max(step, 30)) || (to - lastAlive.t > trailingThreshold)) {
      const kind = online ? "trailing" : "offline";
      gaps.push({
        start: lastAlive.t, end: to,
        visStart: Math.max(from, lastAlive.t), visEnd: to,
        kind, label: labelFor(kind),
      });
    }
    return gaps;
  }

  function clusterSnapshots(snapshots, xOf, isNarrowScreen) {
    if (!snapshots || !snapshots.length) return [];
    const minSepSvg = isNarrowScreen ? 60 : 32;
    const sorted = [...snapshots].sort((a, b) => a.t - b.t);
    const clusters = [];
    for (const sn of sorted) {
      const x = xOf(sn.t);
      const pct = sn.mem_total ? (sn.mem_used / sn.mem_total) * 100 : 0;
      const prev = clusters[clusters.length - 1];
      if (prev && Math.abs(x - prev.lastX) < minSepSvg) {
        prev.items.push(sn);
        prev.lastX = x;
        if (pct >= prev.peakPct) { prev.peakPct = pct; prev.peakSnap = sn; }
      } else {
        clusters.push({ items: [sn], firstX: x, lastX: x, peakPct: pct, peakSnap: sn });
      }
    }
    return clusters.map((c, idx) => ({
      key: c.items.map((s) => s.t).join("-"),
      idx,
      items: c.items,
      cx: (c.firstX + c.lastX) / 2,
      peakSnap: c.peakSnap,
      peakPct: c.peakPct,
    }));
  }

  function resolveHoverAt(points, gaps, from, to, frac) {
    const tSpan = Math.max(1, to - from);
    const hoverT = Math.round(from + frac * tSpan);

    for (const g of (gaps || [])) {
      const inExact = g.kind === "offline"
        ? (hoverT > g.visStart && hoverT <= g.visEnd)
        : (hoverT > g.visStart && hoverT < g.visEnd);
      if (inExact) return { t: hoverT, gap: true, gapInfo: g, point: { t: hoverT, gap: true } };
    }

    const inGap = (t) => (gaps || []).some((g) => t > g.start && t < g.end);
    let best = null, bestD = Infinity;
    for (const p of (points || [])) {
      if (p.gap || inGap(p.t)) continue;
      const d = Math.abs(p.t - hoverT);
      if (d < bestD) { bestD = d; best = p; }
    }
    if (!best) return { t: hoverT, gap: true, gapInfo: null, point: { t: hoverT, gap: true } };
    return { t: best.t, gap: false, gapInfo: null, point: best };
  }

  function getSelectedSnap(st, snapshots) {
    if (!snapshots || !snapshots.length) return null;
    if (st.selectedSnapT != null) {
      const found = snapshots.find((s) => s.t === st.selectedSnapT);
      if (found) return found;
    }
    return snapshots[snapshots.length - 1];
  }

  function buildChartConfigs(data, range, { esc, bytesText, rateText, pctText }) {
    const spec = RANGES[range] || RANGES["1h"];
    const agg = spec.agg;
    const wm = { ...DEFAULT_WATERMARKS, ...(data.watermarks || {}) };
    const cores = Math.max(1, Number(data.system?.cores) || 1);
    const alivePts = (data.points || []).filter((p) => !p.gap);
    const memTotal = alivePts.at(-1)?.mem_total || data.blackbox?.at(-1)?.mem_total || data.latest_blackbox?.mem_total || 0;
    const critPct = guardCritPct(wm);
    const bbPct = Number(wm.blackbox_mem_pct) || 85;
    const loadWarn = Number(wm.guard_load_warn_per_core ?? wm.load_warn_per_core) || 1.5;
    const loadCrit = Number(wm.guard_load_crit_per_core ?? wm.load_crit_per_core) || 3.0;
    const isEn = globalThis.DuomuI18n?.isEn?.();
    const stepLabel = isEn ? spec.stepEn : spec.stepZh;
    const snaps = data.blackbox || [];

    return [
      {
        id: "cpu", title: tx("mon.cpuTitle", "CPU 使用率"), color: "var(--c-cpu)", fixedMax: true, max: 100,
        series: [{ color: "var(--c-cpu)", read: (p) => p.cpu }],
        fmtY: (v) => Math.round(v) + "%",
        fmtHeader: (p) => {
          if (!p || p.gap || p.cpu == null) return { text: tx("mon.noData", "无数据"), cls: "muted" };
          const extra = agg && p.cpu_max != null && p.cpu_max > p.cpu + 1
            ? `<span class="mon-chart-peak">${tx("mon.peak", "峰")} ${pctText(p.cpu_max)}</span>` : "";
          return { html: `<span class="mon-chart-val ${levelClass(p.cpu_max ?? p.cpu, 75, 90)}">${(agg ? tx("mon.avgPrefix", "均 ") : "") + pctText(p.cpu)}</span>${extra}` };
        },
        footLeft: tx("mon.cpuFoot", "{cores} 核 · 步长 {step}", { cores, step: stepLabel }),
        footRight: agg ? tx("mon.aggFoot", "折线为桶均值 · 悬停含峰值") : tx("mon.scrubFoot", "悬停/拖动联动查时刻"),
      },
      {
        id: "mem", title: tx("mon.memTitle", "内存使用率"), color: "var(--c-mem)", fixedMax: true, max: 100,
        series: [{ color: "var(--c-mem)", read: (p) => p.mem_total ? (p.mem_used / p.mem_total) * 100 : null }],
        refs: [
          { v: bbPct, color: "var(--attn)", label: tx("mon.bbLine", "{pct}% 黑匣子采集线", { pct: fmtPctLabel(bbPct) }), align: "left", below: bbPct <= critPct },
          { v: critPct, color: "var(--danger)", label: tx("mon.guardMemLine", "约 {pct}% 护栏熔断参考", { pct: fmtPctLabel(critPct) }), align: "left", below: critPct < bbPct, soft: true },
        ],
        fmtY: (v) => Math.round(v) + "%",
        fmtHeader: (p) => {
          if (!p || p.gap || !p.mem_total) return { text: tx("mon.noData", "无数据"), cls: "muted" };
          const pct = (p.mem_used / p.mem_total) * 100;
          const maxPct = p.mem_max ? (p.mem_max / p.mem_total) * 100 : pct;
          const extra = agg && maxPct > pct + 0.8
            ? `<span class="mon-chart-peak">${tx("mon.peak", "峰")} ${pctText(maxPct)}</span>` : "";
          return { html: `<span class="mon-chart-val ${levelClass(maxPct, Math.min(bbPct, critPct), critPct)}">${(agg ? tx("mon.avgPrefix", "均 ") : "") + pctText(pct)}</span>${extra}` };
        },
        footLeft: (() => {
          const availBytes = Number(wm.guard_mem_crit_avail_bytes) || 0;
          const psi = wm.guard_psi_crit || 15;
          const n = wm.guard_confirm_samples || 2;
          if (memTotal && availBytes > 0) {
            return tx("mon.memFoot", "总内存 {total} · 护栏按可用 <{avail} 或 PSI≥{psi} 连 {n} 次确认（只读不告警）", { total: bytesText(memTotal), avail: bytesText(availBytes), psi, n });
          }
          if (memTotal) {
            return tx("mon.memFootPct", "总内存 {total} · 护栏按已用 ≥{pct}% 或 PSI≥{psi} 连 {n} 次确认（只读不告警）", { total: bytesText(memTotal), pct: fmtPctLabel(critPct), psi, n });
          }
          return tx("mon.memFootShort", "护栏按有效可用内存或 PSI≥{psi} 连 {n} 次确认（只读不告警）", { psi, n });
        })(),
        footRight: snaps.length
          ? tx("mon.bbCountFoot", "窗内 {n} 份 10s 原值快照", { n: snaps.length })
          : tx("mon.bbIdleFoot", "内存 ≥85% 自动采 Top 5"),
      },
      {
        id: "load", title: tx("mon.loadTitle", "1m 负载（每核）"), color: "var(--card-indigo)", fixedMax: false, minTop: 1.75,
        series: [{ color: "var(--card-indigo)", read: (p) => p.load != null ? p.load / cores : null }],
        refs: [
          { v: loadWarn, color: "var(--attn)", label: tx("mon.guardLoadWarn", "{v}/核 护栏预警", { v: loadWarn.toFixed(1) }), align: "left", below: false, soft: true },
          { v: loadCrit, color: "var(--danger)", label: tx("mon.guardLoadCrit", "{v}/核 护栏熔断", { v: loadCrit.toFixed(1) }), align: "left", below: false, soft: true },
        ],
        fmtY: (v) => v.toFixed(1),
        fmtHeader: (p) => {
          if (!p || p.gap || p.load == null) return { text: tx("mon.noData", "无数据"), cls: "muted" };
          const v = p.load / cores;
          const vMax = p.load_max != null ? p.load_max / cores : v;
          const extra = agg && vMax > v + 0.15
            ? `<span class="mon-chart-peak">${tx("mon.peak", "峰")} ${vMax.toFixed(2)}</span>` : "";
          return { html: `<span class="mon-chart-val ${levelClass(vMax, loadWarn, loadCrit)}">${(agg ? tx("mon.avgPrefix", "均 ") : "") + v.toFixed(2) + tx("mon.perCoreUnit", "/核")}</span>${extra}` };
        },
        footLeft: tx("mon.loadFootLeft", "按 {cores} 核归一化", { cores }),
        footRight: tx("mon.loadFootRight", "护栏默认 1.5/3.0 每核（连 2 次确认生效，只读不告警）"),
      },
      {
        id: "net", title: tx("mon.netTitle", "网络吞吐"), color: "var(--c-rx)", fixedMax: false, minTop: 256 * 1024,
        series: [
          { color: "var(--c-rx)", read: (p) => p.rx },
          { color: "var(--c-tx)", read: (p) => p.tx },
        ],
        fmtY: (v) => v === 0 ? "0" : bytesText(v).replace(" ", ""),
        fmtHeader: (p) => p && !p.gap && (p.rx != null || p.tx != null)
          ? { html: `<span class="mon-chart-legend"><span style="color:var(--c-rx)">↓ ${esc(rateText(p.rx))}</span><span style="color:var(--c-tx)">↑ ${esc(rateText(p.tx))}</span></span>` }
          : { text: tx("mon.noData", "无数据"), cls: "muted" },
        footLeft: tx("mon.netFootLeft", "物理网卡合计（排除虚拟口）"),
        footRight: tx("mon.netFootRight", "↓ 下行 · ↑ 上行"),
      },
    ];
  }

  // Lay out narrow gap marker buttons so adjacent gaps (and blackbox markers on
  // the memory chart) never overlap hit targets on desktop (24x20) or mobile
  // (44x44), while staying clamped inside the chart with zero horizontal overflow.
  function layoutGapMarkers(candidates, obstacles, isNarrowScreen) {
    const svgH = isNarrowScreen ? 126 : 148;
    const btnW = isNarrowScreen ? 44 : 24;
    const btnH = isNarrowScreen ? 44 : 20;
    const halfW = btnW / 2;
    const halfH = btnH / 2;
    const padX = 4;
    const padY = isNarrowScreen ? 2 : 4;
    const minEstW = isNarrowScreen ? 260 : 280;
    const startY = isNarrowScreen ? halfH : 12;

    const placed = (obstacles || []).map((ob) => {
      const ow = ob.halfW ?? halfW;
      const oh = ob.halfH ?? halfH;
      const ox = Math.max(ow, Math.min(minEstW - ow, (ob.leftPct / 100) * minEstW));
      return { x1: ox - ow, x2: ox + ow, y1: ob.yPx - oh, y2: ob.yPx + oh };
    });

    const stepX = btnW + padX;
    const shifts = [0];
    for (let k = 1; k <= 6; k++) {
      shifts.push(-k * stepX, k * stepX);
    }

    return (candidates || []).map((c) => {
      const baseX = Math.max(halfW, Math.min(minEstW - halfW, (c.leftPct / 100) * minEstW));
      let chosenX = baseX;
      let chosenY = startY;
      let chosenShift = 0;
      let found = false;

      for (const shiftPx of shifts) {
        const cx = baseX + shiftPx;
        if (shiftPx !== 0 && (cx < halfW || cx > minEstW - halfW)) continue;
        let cy = startY;
        let guard = 0;
        while (guard++ < 32) {
          let hit = null;
          for (const r of placed) {
            const xOverlap = !(cx + halfW + padX <= r.x1 || cx - halfW - padX >= r.x2);
            const yOverlap = !(cy + halfH + padY <= r.y1 || cy - halfH - padY >= r.y2);
            if (xOverlap && yOverlap) {
              if (!hit || r.y2 > hit.y2) hit = r;
            }
          }
          if (!hit) break;
          cy = Math.ceil(hit.y2 + padY + halfH);
          if (cy + halfH > svgH) break;
        }
        if (cy + halfH <= svgH) {
          chosenX = cx;
          chosenY = cy;
          chosenShift = shiftPx;
          found = true;
          break;
        }
      }
      if (!found) {
        chosenY = Math.max(halfH, svgH - halfH);
      }

      placed.push({ x1: chosenX - halfW, x2: chosenX + halfW, y1: chosenY - halfH, y2: chosenY + halfH });
      const baseClamp = `clamp(${halfW}px, ${c.leftPct.toFixed(2)}%, calc(100% - ${halfW}px))`;
      const leftCss = chosenShift === 0
        ? baseClamp
        : `clamp(${halfW}px, calc(${baseClamp} ${chosenShift < 0 ? "-" : "+"} ${Math.abs(chosenShift)}px), calc(100% - ${halfW}px))`;
      return {
        ...c,
        xEst: chosenX,
        yPx: chosenY,
        shiftPx: chosenShift,
        leftCss,
        topCss: `${chosenY}px`,
        box: { x1: chosenX - halfW, x2: chosenX + halfW, y1: chosenY - halfH, y2: chosenY + halfH },
      };
    });
  }

  function renderChartSVGAndMarkers(cfg, data, gaps, range, st, { esc, narrow, openClusterKey, renderedCharts }) {
    const pts = data.points || [];
    const snaps = data.blackbox || [];
    const from = data.from, to = data.to;
    const spec = RANGES[range] || RANGES["1h"];
    const wm = { ...DEFAULT_WATERMARKS, ...(data.watermarks || {}) };
    const W = 440, H = 148, PL = 42, PR = 10, PT = 10, PB = 22;
    const cw = W - PL - PR, ch = H - PT - PB;
    const tSpan = Math.max(1, to - from);
    const xOf = (t) => PL + ((t - from) / tSpan) * cw;

    let yMax = cfg.max || 100;
    if (!cfg.fixedMax) {
      let peak = cfg.minTop || 1;
      for (const p of pts) {
        if (p.gap) continue;
        for (const s of cfg.series) {
          const v = s.read(p);
          if (v != null && v > peak) peak = v;
        }
      }
      if (cfg.refs && cfg.id !== "load") {
        for (const r of cfg.refs) if (r.v > peak) peak = r.v * 1.1;
      } else if (cfg.id === "load" && peak >= 2.2 && peak < 3.2) {
        peak = 3.25;
      }
      yMax = peak * 1.12;
    }
    const yOf = (v) => PT + ch - (Math.max(0, Math.min(yMax, v)) / yMax) * ch;
    renderedCharts.push({ id: cfg.id, cfg, W, H, PL, PR, PT, PB, cw, ch, from, to, tSpan, yMax, xOf, yOf });

    const yTicks = cfg.fixedMax ? [0, 25, 50, 75, 100] : [0, yMax * 0.33, yMax * 0.66, yMax];
    const grid = yTicks.map((v) => {
      const y = yOf(v).toFixed(1);
      return `<line class="mon-grid-line" x1="${PL}" y1="${y}" x2="${W - PR}" y2="${y}"/>
        <text class="mon-axis-text" x="${PL - 6}" y="${(+y + 3.5).toFixed(1)}" text-anchor="end">${esc(cfg.fmtY(v))}</text>`;
    }).join("");

    const xFmt = (range === "7d" || range === "30d") ? "md" : (range === "24h" ? "mdhm" : "hm");
    const xMarks = [0, 0.33, 0.66, 1].map((f) => {
      const t = Math.round(from + tSpan * f);
      const anchor = f === 0 ? "start" : f === 1 ? "end" : "middle";
      return `<text class="mon-axis-text" x="${xOf(t).toFixed(1)}" y="${H - 4}" text-anchor="${anchor}">${esc(fmtTime(t, xFmt))}</text>`;
    }).join("");

    const isNarrowScreen = !!narrow();
    const svgCssH = isNarrowScreen ? 126 : 148;
    const bbClusters = (cfg.id === "mem" && snaps.length) ? clusterSnapshots(snaps, xOf, isNarrowScreen) : [];
    const bbHalf = isNarrowScreen ? 22 : 14;
    const gapObstacles = bbClusters.map((c) => ({
      leftPct: (c.cx / W) * 100,
      yPx: (yOf(c.peakPct) / H) * svgCssH,
      halfW: bbHalf,
      halfH: bbHalf,
    }));

    let gapRects = "", gapButtons = "";
    const narrowGapCandidates = [];
    gaps.forEach((g, gi) => {
      const rawX1 = xOf(g.visStart), rawX2 = xOf(g.visEnd);
      const drawW = Math.max(4, Math.max(0, rawX2 - rawX1));
      const drawX = g.kind === "offline" || g.kind === "trailing"
        ? Math.min(W - PR - drawW, rawX1)
        : Math.max(PL, Math.min(W - PR - drawW, (rawX1 + rawX2) / 2 - drawW / 2));
      gapRects += `<rect class="mon-gap-rect" data-gap-kind="${esc(g.kind)}" x="${drawX.toFixed(1)}" y="${PT}" width="${drawW.toFixed(1)}" height="${ch}"/>`;
      gapRects += `<line class="mon-gap-edge" x1="${drawX.toFixed(1)}" y1="${PT}" x2="${drawX.toFixed(1)}" y2="${(PT + ch).toFixed(1)}"/>`;
      if (drawW >= 46) {
        gapRects += `<text class="mon-gap-label" x="${(drawX + drawW / 2).toFixed(1)}" y="${(PT + ch / 2 + 3).toFixed(1)}" text-anchor="middle">${esc(g.label)}</text>`;
      } else {
        const mx = drawX + drawW / 2;
        if ((rawX2 - rawX1) < 12) {
          const gLabel = tx("mon.gapMarkerLabel", "{label}（{from}–{to}）", { label: g.label, from: fmtTime(g.start, "mdhm"), to: fmtTime(g.end, "mdhm") });
          narrowGapCandidates.push({ gi, g, mx, leftPct: (mx / W) * 100, gLabel });
        } else {
          gapRects += `<polygon points="${mx.toFixed(1)},${PT + 5} ${(mx - 3).toFixed(1)},${PT} ${(mx + 3).toFixed(1)},${PT}" fill="var(--fg-3)"/>`;
        }
      }
    });
    if (narrowGapCandidates.length) {
      const laidOut = layoutGapMarkers(narrowGapCandidates, gapObstacles, isNarrowScreen);
      for (const m of laidOut) {
        gapButtons += `<button type="button" class="mon-gap-marker" style="left:${m.leftCss};top:${m.topCss}" data-gap-idx="${m.gi}" data-gap-kind="${esc(m.g.kind)}" aria-label="${esc(m.gLabel)}" title="${esc(m.gLabel)}"><span class="mon-gap-marker-dot" aria-hidden="true"></span></button>`;
      }
    }

    let refs = "";
    if (cfg.refs) {
      for (const r of cfg.refs) {
        if (r.v > yMax * 0.99) continue;
        const y = yOf(r.v);
        const lx = r.align === "left" ? PL + 4 : W - PR - 2;
        const anchor = r.align === "left" ? "start" : "end";
        const ly = r.below ? y + 11 : y - 3;
        refs += `<line class="mon-ref-line ${r.soft ? "soft" : ""}" x1="${PL}" y1="${y.toFixed(1)}" x2="${W - PR}" y2="${y.toFixed(1)}" stroke="${r.color}"/>
          <text class="mon-ref-label" x="${lx}" y="${ly.toFixed(1)}" text-anchor="${anchor}" fill="${r.color}" opacity="${r.soft ? 0.78 : 1}">${esc(r.label)}</text>`;
      }
    }

    const inGap = (t) => gaps.some((g) => t > g.start && t < g.end);
    const crossesGap = (tPrev, tCur) => gaps.some((g) => tPrev < g.end && tCur > g.start);
    let defs = "", lines = "";
    cfg.series.forEach((s, si) => {
      const gid = `mon-g-${cfg.id}-${si}`;
      if (cfg.series.length === 1) {
        defs += `<linearGradient id="${gid}" x1="0" x2="0" y1="0" y2="1"><stop offset="0" stop-color="${s.color}" stop-opacity=".18"/><stop offset="1" stop-color="${s.color}" stop-opacity=".01"/></linearGradient>`;
      }
      const segs = [];
      let run = [], prevT = null;
      for (const p of pts) {
        const v = (p.gap || inGap(p.t)) ? null : s.read(p);
        if (v == null) {
          if (run.length) segs.push(run);
          run = [];
          prevT = null;
        } else {
          if (prevT != null && crossesGap(prevT, p.t)) {
            if (run.length) segs.push(run);
            run = [];
          }
          run.push([xOf(p.t), yOf(v)]);
          prevT = p.t;
        }
      }
      if (run.length) segs.push(run);
      for (const seg of segs) {
        if (seg.length === 1) {
          lines += `<circle cx="${seg[0][0].toFixed(1)}" cy="${seg[0][1].toFixed(1)}" r="2.2" fill="${s.color}"/>`;
          continue;
        }
        const poly = seg.map(([x, y]) => `${x.toFixed(1)},${y.toFixed(1)}`).join(" ");
        if (cfg.series.length === 1) {
          const base = (PT + ch).toFixed(1);
          lines += `<polygon points="${seg[0][0].toFixed(1)},${base} ${poly} ${seg[seg.length - 1][0].toFixed(1)},${base}" fill="url(#${gid})" stroke="none"/>`;
        }
        lines += `<polyline points="${poly}" fill="none" stroke="${s.color}" stroke-width="1.8" stroke-linejoin="round" stroke-linecap="round"/>`;
      }
    });

    let stems = "", markersHTML = "";
    if (cfg.id === "mem" && snaps.length) {
      const activeSnap = getSelectedSnap(st, snaps);
      const critPct = guardCritPct(wm);
      const clusters = bbClusters;
      if (spec.agg) {
        for (const c of clusters) {
          let near = null, nearD = Infinity;
          for (const p of pts) {
            if (p.gap || !p.mem_total) continue;
            const d = Math.abs(p.t - c.peakSnap.t);
            if (d < nearD) { nearD = d; near = p; }
          }
          if (near) {
            stems += `<line class="mon-stem" x1="${c.cx.toFixed(1)}" y1="${yOf(c.peakPct).toFixed(1)}" x2="${c.cx.toFixed(1)}" y2="${yOf((near.mem_used / near.mem_total) * 100).toFixed(1)}"/>`;
          }
        }
      }
      const buttons = clusters.map((c) => {
        const leftPct = ((c.cx / W) * 100).toFixed(2);
        const leftCss = `clamp(${bbHalf}px, ${leftPct}%, calc(100% - ${bbHalf}px))`;
        const topPct = ((yOf(c.peakPct) / H) * 100).toFixed(2);
        const isCrit = c.peakPct >= critPct;
        const isActive = activeSnap && c.items.some((s) => s.t === activeSnap.t);
        if (c.items.length === 1) {
          const sn = c.items[0];
          const label = tx("mon.bbDotLabel", "查看 {time} 黑匣子快照（内存 {pct}%）", { time: fmtTime(sn.t, "mdhms"), pct: c.peakPct.toFixed(1) });
          return `<button type="button" class="mon-bb-marker ${isCrit ? "crit" : ""} ${isActive ? "on" : ""}" style="left:${leftCss};top:${topPct}%" data-bb-t="${sn.t}" aria-label="${esc(label)}" title="${esc(label)}"><span class="mon-bb-marker-dot"></span></button>`;
        }
        const label = tx("mon.bbClusterLabel", "该区域有 {n} 份黑匣子快照（峰值 {pct}%），点击选择", { n: c.items.length, pct: c.peakPct.toFixed(1) });
        return `<button type="button" class="mon-bb-marker is-cluster ${isCrit ? "crit" : ""} ${isActive ? "on" : ""}" style="left:${leftCss};top:${topPct}%" data-cluster-key="${esc(c.key)}" aria-expanded="${openClusterKey === c.key}" aria-label="${esc(label)}" title="${esc(label)}"><span class="mon-bb-marker-badge">${c.items.length}</span></button>`;
      }).join("");

      let popover = "";
      if (openClusterKey) {
        const openC = clusters.find((c) => c.key === openClusterKey);
        if (openC) {
          const items = openC.items.map((sn) => {
            const pct = sn.mem_total ? (sn.mem_used / sn.mem_total) * 100 : 0;
            return `<button type="button" class="mon-cluster-item ${pct >= critPct ? "crit" : ""} ${activeSnap && sn.t === activeSnap.t ? "on" : ""}" data-bb-t="${sn.t}"><span><i></i>${esc(fmtTime(sn.t, "mdhms"))}</span><b>${pct.toFixed(1)}%</b></button>`;
          }).join("");
          popover = `<div class="mon-cluster-pop" role="dialog" aria-label="${esc(tx("mon.bbClusterAria", "选择聚合区域内的黑匣子快照"))}">
            <div class="mon-cluster-pop-h"><span>${esc(tx("mon.bbClusterHead", "该时段 {n} 份 10s 快照", { n: openC.items.length }))}</span><button type="button" class="mon-cluster-close" data-cluster-close aria-label="${esc(tx("common.close", "关闭"))}">×</button></div>
            ${items}
          </div>`;
        }
      }
      markersHTML = `<div class="mon-markers">${gapButtons}${buttons}</div>${popover}`;
    } else if (gapButtons) {
      markersHTML = `<div class="mon-markers">${gapButtons}</div>`;
    }

    const svg = `<svg class="mon-svg" data-chart-svg="${cfg.id}" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" role="img" aria-label="${esc(cfg.title)}">
      ${defs ? `<defs>${defs}</defs>` : ""}${grid}${gapRects}${refs}${lines}${stems}
      <g class="mon-hover-layer" data-hover-layer="${cfg.id}"></g>${xMarks}
    </svg>`;
    return svg + markersHTML;
  }

  globalThis.duomuMachineMonitorCharts = {
    tx, RANGES, RANGE_KEYS, DEFAULT_WATERMARKS,
    fmtDurationShort, fmtTime, levelClass, guardCritPct,
    extractGaps, clusterSnapshots, layoutGapMarkers, resolveHoverAt, getSelectedSnap,
    buildChartConfigs, renderChartSVGAndMarkers,
  };
})();
