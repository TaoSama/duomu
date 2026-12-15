(() => {
  "use strict";

  const C = globalThis.duomuMachineMonitorCharts;
  const { tx, DEFAULT_WATERMARKS, fmtDurationShort, fmtTime, guardCritPct, getSelectedSnap } = C;

  function fmtPctLabel(v) {
    const r = Math.round(v * 10) / 10;
    return Number.isInteger(r) ? String(r) : r.toFixed(1);
  }

  function renderBlackboxHTML(data, range, st, { esc, ico, bytesText }) {
    const alivePts = (data.points || []).filter((p) => !p.gap);
    const snaps = data.blackbox || [];
    const latestGlobal = data.latest_blackbox || null;
    const snap = getSelectedSnap(st, snaps);
    const wm = { ...DEFAULT_WATERMARKS, ...(data.watermarks || {}) };
    const critPct = guardCritPct(wm);
    const bbPct = Number(wm.blackbox_mem_pct) || 85;
    const cores = Math.max(1, Number(data.system?.cores) || 1);
    const showDate = range !== "1h" && range !== "6h";
    const retMax = fmtDurationShort(data.retention?.ten_min_seconds || 30 * 86400);

    if (snap) {
      const snapPct = snap.mem_total ? (snap.mem_used / snap.mem_total) * 100 : 0;
      const isCrit = snapPct >= critPct;
      const procs = snap.procs || [];
      const topSum = procs.reduce((acc, p) => acc + (p.rss || 0), 0);
      const picks = snaps.map((sn) => {
        const pct = sn.mem_total ? (sn.mem_used / sn.mem_total) * 100 : 0;
        const label = showDate ? fmtTime(sn.t, "mdhms") : fmtTime(sn.t, "hms");
        return `<button type="button" class="mon-bb-pick ${pct >= critPct ? "crit" : ""} ${sn.t === snap.t ? "on" : ""}" data-bb-t="${sn.t}"><i></i>${esc(label)} · ${pct.toFixed(1)}%</button>`;
      }).join("");
      const rows = procs.map((p, idx) => {
        const share = snap.mem_total ? (p.rss / snap.mem_total) * 100 : 0;
        const barW = Math.min(100, Math.max(1.5, share));
        const bCls = share >= 35 ? "bad" : share >= 15 ? "warn" : "";
        return `<li class="mon-proc-row">
          <span class="mon-proc-rank">#${idx + 1}</span>
          <div class="mon-proc-name"><b>${esc(p.name || "unknown")}</b><span>PID ${p.pid}</span></div>
          <div class="mon-proc-bar" aria-hidden="true"><i class="${bCls}" style="width:${barW.toFixed(1)}%"></i></div>
          <span class="mon-proc-rss" data-pct="${share.toFixed(1)}%">${esc(bytesText(p.rss))}</span>
          <span class="mon-proc-pct">${share.toFixed(1)}%</span>
        </li>`;
      }).join("");
      return `
        <div class="mon-bb-head">
          <div class="mon-bb-title-wrap">
            <span class="mon-bb-ic ${isCrit ? "hot" : "warn"}">${ico("triangle-alert")}</span>
            <div class="mon-bb-h">
              <h3>${esc(tx("mon.bbTitle", "黑匣子 · 高内存 Top 5 进程快照"))} <span class="pill ${isCrit ? "bad" : "attn"}">${esc(isCrit ? tx("mon.bbCrit", "≥{pct}% 临界", { pct: fmtPctLabel(critPct) }) : tx("mon.bbWarn", "≥{pct}% 采集", { pct: fmtPctLabel(bbPct) }))}</span></h3>
              <p>${esc(tx("mon.bbDesc", "内存 ≥85% 时随 10s 原值样本落 Hub 独立库，断联或重启后仍可回看"))}</p>
            </div>
          </div>
          <div class="mon-bb-picks" role="group" aria-label="${esc(tx("mon.bbPickAria", "切换快照时刻"))}">${picks}</div>
        </div>
        <div class="mon-bb-meta">
          <span>${esc(tx("mon.bbAt", "采集时刻"))} <b>${esc(fmtTime(snap.t, "mdhms"))}</b></span>
          <span>${esc(tx("mon.bbMem", "整机内存（10s 原值）"))} <b>${esc(bytesText(snap.mem_used))} / ${esc(bytesText(snap.mem_total))} (${snapPct.toFixed(1)}%)</b></span>
          ${snap.load != null ? `<span>${esc(tx("mon.bbLoad", "1m 负载"))} <b>${(snap.load / cores).toFixed(2)}${esc(tx("mon.perCoreUnit", "/核"))}</b></span>` : ""}
          <span>${esc(tx("mon.bbTopSum", "Top 5 合计"))} <b>${esc(bytesText(topSum))} (${snap.mem_total ? ((topSum / snap.mem_total) * 100).toFixed(1) : "0.0"}%)</b></span>
        </div>
        <ol class="mon-proc-list">${rows}</ol>`;
    }

    if (alivePts.length === 0) {
      const canJumpAnchor = !!latestGlobal && !data.anchored;
      const hint = latestGlobal
        ? tx("mon.bbEmptyWithLatest", "当前 {range} 窗口无样本；最近一次黑匣子快照记录于 {time}（内存 {pct}%）。", {
            range, time: fmtTime(latestGlobal.t, "mdhms"),
            pct: latestGlobal.mem_total ? ((latestGlobal.mem_used / latestGlobal.mem_total) * 100).toFixed(1) : "—",
          })
        : tx("mon.bbEmptyNoSnap", "当前 {range} 窗口内没有样本记录。", { range });
      return `
        <div class="mon-bb-head">
          <div class="mon-bb-title-wrap">
            <span class="mon-bb-ic">${ico("shield-check")}</span>
            <div class="mon-bb-h">
              <h3>${esc(tx("mon.bbTitle", "黑匣子 · 高内存 Top 5 进程快照"))} <span class="pill off">${esc(tx("mon.emptyWindowPill", "当前窗口无样本"))}</span></h3>
              <p>${esc(tx("mon.bbRetentionHint", "内存 ≥85% 时随样本落库，保留期随最长保留档（当前 {d}）", { d: retMax }))}</p>
            </div>
          </div>
        </div>
        <div class="mon-bb-empty">
          <span>${esc(hint)}</span>
          ${canJumpAnchor ? `<button type="button" class="btn small primary" data-mon-anchor="last">${esc(tx("mon.jump24hSnap", "切到 24h 查看断联前快照"))}</button>` : ""}
        </div>`;
    }

    const memPcts = alivePts.filter((p) => p.mem_total > 0).map((p) => ((p.mem_max || p.mem_used) / p.mem_total) * 100);
    const peakMem = memPcts.length ? Math.max(...memPcts) : 0;
    return `
      <div class="mon-bb-head">
        <div class="mon-bb-title-wrap">
          <span class="mon-bb-ic">${ico("shield-check")}</span>
          <div class="mon-bb-h">
            <h3>${esc(tx("mon.bbTitle", "黑匣子 · 高内存 Top 5 进程快照"))} <span class="pill ok">${esc(tx("mon.bbStandby", "待命"))}</span></h3>
            <p>${esc(tx("mon.bbStandbyDesc", "内存 ≥85% 时自动随样本记录 Top 5 进程（按 RSS 降序）"))}</p>
          </div>
        </div>
      </div>
      <div class="mon-bb-empty">
        <span>${esc(tx("mon.bbNoTrigger", "当前 {range} 窗口内存峰值 {pct}%，未触及 {line}% 采集线，暂无黑匣子记录。", { range, pct: peakMem.toFixed(1), line: fmtPctLabel(bbPct) }))}</span>
        <span class="pill plain off">${esc(tx("mon.bbKeepPill", "保留随最长档（{d}）", { d: retMax }))}</span>
      </div>`;
  }

  C.renderBlackboxHTML = renderBlackboxHTML;
})();
