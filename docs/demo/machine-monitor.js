(() => {
  "use strict";

  const C = globalThis.duomuMachineMonitorCharts;
  const {
    tx, RANGES, RANGE_KEYS, DEFAULT_WATERMARKS,
    fmtDurationShort, fmtTime, levelClass, guardCritPct,
    extractGaps, clusterSnapshots, resolveHoverAt,
    buildChartConfigs, renderChartSVGAndMarkers, renderBlackboxHTML,
  } = C;

  function mount({ api, esc, ico, narrow, bytesText, rateText, pctText, unseen = () => false }) {
    const machineStates = new Map(); // id -> { range, anchor, selectedSnapT, cache, loading, error }
    let panel = null;
    let machine = null;
    let hover = null;
    let openClusterKey = null;
    let renderedCharts = [];
    let renderedData = null;
    let fetchCtrl = null;
    let refreshTimer = null;
    let resizeNarrow = narrow();
    let pendingFocusKey = null;
    let pendingScrollTop = null;

    function stateOf(id, online) {
      let st = machineStates.get(id);
      if (!st) {
        st = { range: online ? "1h" : "24h", anchor: "", selectedSnapT: null, cache: new Map(), loading: false, error: null };
        machineStates.set(id, st);
      }
      return st;
    }

    const cacheKeyOf = (st) => `${st.range}:${st.anchor || ""}`;

    function stopTimer() {
      if (refreshTimer) { clearInterval(refreshTimer); refreshTimer = null; }
    }

    function startTimer() {
      stopTimer();
      if (!panel || !machine) return;
      const st = stateOf(machine.id, machine.online);
      const ms = st.range === "1h" ? 10000 : 60000;
      refreshTimer = setInterval(() => {
        if (!panel || !machine || document.visibilityState !== "visible") return;
        void loadHistory(true);
      }, ms);
    }

    function onVisibility() {
      if (panel && machine && document.visibilityState === "visible") void loadHistory(true);
    }

    function onResize() {
      const nowNarrow = narrow();
      if (nowNarrow !== resizeNarrow) {
        resizeNarrow = nowNarrow;
        if (panel && renderedData) {
          openClusterKey = null;
          draw();
        }
      }
    }

    function captureFocusKey() {
      const el = document.activeElement;
      if (!el || !panel || !panel.contains(el)) return null;
      if (el.id) return "#" + el.id;
      if (el.dataset.monRange && el.closest(".mon-bar")) return `.mon-bar [data-mon-range="${el.dataset.monRange}"]`;
      if (el.dataset.monAnchor) return `[data-mon-anchor="${el.dataset.monAnchor}"]`;
      if (el.hasAttribute("data-mon-clear-scrub")) return "[data-mon-clear-scrub]";
      if (el.hasAttribute("data-cluster-close")) return "[data-cluster-close]";
      if (el.dataset.gapIdx !== undefined) return `[data-gap-idx="${el.dataset.gapIdx}"]`;
      if (el.dataset.bbT && el.closest(".mon-bb")) return `.mon-bb [data-bb-t="${el.dataset.bbT}"]`;
      if (el.dataset.bbT && el.closest(".mon-markers")) return `.mon-markers [data-bb-t="${el.dataset.bbT}"]`;
      if (el.dataset.clusterKey) return `[data-cluster-key="${el.dataset.clusterKey}"]`;
      return null;
    }

    function restoreFocus(selector) {
      if (!selector || !panel) return;
      const el = panel.querySelector(selector);
      if (el && typeof el.focus === "function") el.focus({ preventScroll: true });
    }

    async function loadHistory(silent = false) {
      if (!panel || !machine) return;
      const id = machine.id;
      const st = stateOf(id, machine.online);
      const key = cacheKeyOf(st);
      if (fetchCtrl) fetchCtrl.abort();
      const ctrl = new AbortController();
      fetchCtrl = ctrl;

      if (!silent && !st.cache.has(key)) {
        st.loading = true;
        st.error = null;
        draw();
      }
      try {
        const q = new URLSearchParams({ machine: id, range: st.range });
        if (st.anchor) q.set("anchor", st.anchor);
        const resp = await api("/api/metrics/history?" + q.toString(), { signal: ctrl.signal });
        if (fetchCtrl !== ctrl || !panel || machine?.id !== id) return;
        st.cache.set(key, resp);
        st.loading = false;
        st.error = null;
        draw();
      } catch (err) {
        if (ctrl.signal.aborted || fetchCtrl !== ctrl) return;
        st.loading = false;
        st.error = err?.message || tx("mon.loadFailed", "读取监控历史失败");
        if (!silent || !st.cache.has(key)) draw();
      }
    }

    function updateHoverUI() {
      if (!panel || !renderedData) return;
      const data = renderedData;
      const st = stateOf(machine.id, machine.online);
      const range = st.range;
      const spec = RANGES[range] || RANGES["1h"];
      const wm = { ...DEFAULT_WATERMARKS, ...(data.watermarks || {}) };
      const cores = Math.max(1, Number(data.system?.cores) || 1);
      const alivePts = (data.points || []).filter((p) => !p.gap);
      const hasHover = hover != null;
      const activePt = hasHover ? hover.point : (alivePts[alivePts.length - 1] || null);
      const isGap = !activePt || !!activePt.gap;

      const pill = panel.querySelector("[data-mon-scrub-pill]");
      const pillText = panel.querySelector("[data-mon-scrub-text]");
      if (pill && pillText) {
        if (hasHover) {
          const fmt = range === "1h" ? "hms" : (range === "6h" ? "hm" : "mdhm");
          const suffix = hover.gap
            ? (hover.gapInfo?.kind === "offline" ? tx("mon.scrubOffline", "（已离线无数据）") : tx("mon.scrubGap", "（断联无数据）"))
            : (spec.agg ? tx("mon.scrubAgg", "（桶聚合）") : "");
          pillText.textContent = tx("mon.scrubAt", "时刻 {time}{suffix}", { time: fmtTime(hover.t, fmt), suffix });
          pill.hidden = false;
        } else {
          pill.hidden = true;
        }
      }

      const setKPI = (id, val, cls, detail) => {
        const vEl = panel.querySelector(`[data-kpi-v="${id}"]`);
        const dEl = panel.querySelector(`[data-kpi-d="${id}"]`);
        if (vEl) { vEl.textContent = val; vEl.className = "mon-kpi-v" + (cls ? " " + cls : ""); }
        if (dEl && detail !== undefined) dEl.textContent = detail;
      };

      if (isGap) {
        const gapDesc = hasHover && hover.gapInfo
          ? `${fmtTime(hover.gapInfo.start, "mdhm")}–${fmtTime(hover.gapInfo.end, "mdhm")} ${tx("mon.noSamples", "无样本")}`
          : tx("mon.emptyWindowPill", "当前窗口无样本");
        const noData = tx("mon.noData", "无数据");
        setKPI("cpu", noData, "muted", gapDesc);
        setKPI("mem", noData, "muted", hasHover ? tx("mon.gapAtMoment", "该时刻断联") : "—");
        setKPI("load", noData, "muted", hasHover ? tx("mon.gapAtMoment", "该时刻断联") : "—");
        setKPI("net", noData, "muted", hasHover ? tx("mon.gapAtMoment", "该时刻断联") : "—");
      } else {
        const memPct = activePt.mem_total ? (activePt.mem_used / activePt.mem_total) * 100 : null;
        const critPct = guardCritPct(wm);
        const bbPct = Number(wm.blackbox_mem_pct) || 85;
        const loadWarn = Number(wm.guard_load_warn_per_core ?? wm.load_warn_per_core) || 1.5;
        const loadCrit = Number(wm.guard_load_crit_per_core ?? wm.load_crit_per_core) || 3.0;
        const loadPer = activePt.load != null ? activePt.load / cores : null;
        const prefix = spec.agg ? tx("mon.avgPrefix", "均 ") : "";
        setKPI("cpu", prefix + pctText(activePt.cpu), levelClass(activePt.cpu_max ?? activePt.cpu, 75, 90),
          `${cores} ${tx("mon.coresUnit", "核")} · ${data.online ? tx("mon.sampleTime", "样本时间 {t}", { t: fmtTime(activePt.t, "hms") }) : tx("mon.preDeathSample", "断联前样本")}`);
        setKPI("mem", prefix + pctText(memPct), levelClass(activePt.mem_max ? (activePt.mem_max / activePt.mem_total) * 100 : memPct, Math.min(bbPct, critPct), critPct),
          activePt.mem_total ? `${bytesText(activePt.mem_used)} / ${bytesText(activePt.mem_total)}` : "—");
        setKPI("load", loadPer == null ? "—" : prefix + loadPer.toFixed(2) + tx("mon.perCoreUnit", "/核"),
          levelClass(activePt.load_max != null ? activePt.load_max / cores : loadPer, loadWarn, loadCrit),
          tx("mon.rawLoad", "原始 load1 {v}", { v: activePt.load == null ? "—" : activePt.load.toFixed(2) }));
        setKPI("net", `↓ ${rateText(activePt.rx)}`, "", `↑ ${rateText(activePt.tx)}`);
      }

      for (const c of renderedCharts) {
        const hdr = panel.querySelector(`[data-chart-val="${c.id}"]`);
        if (hdr) {
          const res = c.cfg.fmtHeader(activePt);
          hdr.innerHTML = res.html || `<span class="mon-chart-val ${res.cls || ""}">${esc(res.text)}</span>`;
        }
        const layer = panel.querySelector(`[data-hover-layer="${c.id}"]`);
        if (!layer) continue;
        if (!hasHover) { layer.innerHTML = ""; continue; }
        const cx = c.xOf(hover.t).toFixed(1);
        let svg = `<line class="mon-crosshair" x1="${cx}" y1="${c.PT}" x2="${cx}" y2="${c.PT + c.ch}"/>`;
        if (!hover.gap) {
          for (const s of c.cfg.series) {
            const v = s.read(hover.point);
            if (v != null) svg += `<circle cx="${cx}" cy="${c.yOf(v).toFixed(1)}" r="3.6" fill="${s.color}" stroke="var(--bg)" stroke-width="1.5"/>`;
          }
        }
        layer.innerHTML = svg;
      }
    }

    function draw(explicitFocus = null) {
      if (!panel || !machine) return;
      const focusKey = explicitFocus !== null ? explicitFocus : (captureFocusKey() || pendingFocusKey);
      const st = stateOf(machine.id, machine.online);
      const range = st.range;
      const data = st.cache.get(cacheKeyOf(st));

      if (!data) {
        pendingFocusKey = focusKey || null;
        const scroller = panel.closest?.("#devices-body");
        if (scroller && pendingScrollTop === null) pendingScrollTop = scroller.scrollTop;
        if (st.error) {
          panel.innerHTML = `<div class="mon-card"><div class="mon-empty-window"><b>${esc(tx("mon.loadFailed", "读取监控历史失败"))}</b><p>${esc(st.error)}</p><div class="mon-empty-acts"><button type="button" class="btn small primary" data-mon-retry>${esc(tx("mon.retry", "重试"))}</button></div></div></div>`;
        } else {
          panel.innerHTML = `<div class="mon-card"><div class="mon-loading">${esc(tx("mon.loading", "正在读取历史曲线…"))}</div></div>`;
        }
        const retryBtn = panel.querySelector("[data-mon-retry]");
        if (retryBtn) retryBtn.onclick = () => { void loadHistory(false); };
        return;
      }

      renderedData = data;
      renderedCharts = [];
      const spec = RANGES[range] || RANGES["1h"];
      const pts = data.points || [];
      const alivePts = pts.filter((p) => !p.gap);
      const gaps = extractGaps(pts, data.from, data.to, data.step || spec.step, data.online, data.gaps);
      const online = !!data.online;
      const hidden = !online && unseen(machine);
      if (hidden) for (const g of gaps) if (g.kind === "offline") Object.assign(g, { kind: "trailing", label: tx("mon.gapTrailing", "暂无新样本") });
      const anchored = !!data.anchored;
      const lastSampleAt = data.last_sample_at || (alivePts.at(-1)?.t || 0);
      const lastSnapOrPt = data.blackbox?.at(-1) || data.latest_blackbox || alivePts.at(-1);
      const lastMemPct = lastSnapOrPt?.mem_total ? ((lastSnapOrPt.mem_used / lastSnapOrPt.mem_total) * 100).toFixed(1) : null;

      let bannerAct = "";
      if (alivePts.length === 0 && lastSampleAt && !anchored) {
        bannerAct = `<button type="button" class="btn small primary" data-mon-anchor="last">${esc(tx("mon.viewPreDeath24h", "查看断联前 24h"))}</button>`;
      } else if (anchored && alivePts.length > 0) {
        bannerAct = `<span class="pill off plain">${esc(tx("mon.anchored24hPill", "断联前 24h 回放"))}</span>`;
      } else if (alivePts.length > 0 && range !== "24h") {
        bannerAct = `<button type="button" class="btn small" data-mon-range="24h">${esc(tx("mon.switch24h", "切到 24h"))}</button>`;
      } else if (alivePts.length > 0) {
        bannerAct = `<span class="pill off plain">${esc(tx("mon.has24hPreDeath", "24h 窗含断联前曲线"))}</span>`;
      } else {
        bannerAct = `<span class="pill off plain">${esc(tx("mon.expiredWindowPill", "断联样本已超保留期"))}</span>`;
      }

      const notice = globalThis.duomuInlineNotice?.("monitor:" + machine.id, [online, hidden, lastSampleAt]);
      const offlineBanner = !online && !notice?.hidden ? `
        <div class="mon-banner" data-inline-notice role="status">
          <span class="mon-banner-ic">${ico("wifi-off")}</span>
          <div class="mon-banner-t">
            <b>${esc(machine.name)} ${esc(hidden ? tx("ha.unseen", "看不到") : tx("mon.offlineTitle", "已离线"))}${lastSampleAt ? ` · ${esc(tx("mon.lastSample", "最后样本 {t}", { t: fmtTime(lastSampleAt, "mdhms") }))}${lastMemPct ? `（${esc(tx("mc.mem", "内存"))} ${lastMemPct}%）` : ""}` : ""}</b>
            <span>${esc(tx("mon.offlineDesc", "当前窗口右端为 {to}；数据持久化于 Hub 独立 metrics.db", { to: fmtTime(data.to, "mdhm") }))}</span>
          </div>
          <div class="mon-banner-acts">${bannerAct}${notice?.button || ""}</div>
        </div>` : "";

      const ret = data.retention || {};
      const retNote = tx("mon.retentionNote", "分级保留（可配置）：10s 原值 {r1} · 1m 聚合 {r2} · 10m 聚合 {r3}", {
        r1: fmtDurationShort(ret.raw_seconds || 3600),
        r2: fmtDurationShort(ret.one_min_seconds || 7 * 86400),
        r3: fmtDurationShort(ret.ten_min_seconds || 30 * 86400),
      });

      const statusLine = online
        ? tx("mon.onlineStatus", "样本时间 {t} · 每 10s 落库", { t: fmtTime(lastSampleAt || data.to, "mdhms") })
        : (anchored
          ? tx("mon.anchoredStatus", "断联前回放 · 窗口右端 {t}", { t: fmtTime(data.to, "mdhm") })
          : hidden
            ? tx("mon.unseenStatus", "看不到 · 窗口右端 {t}", { t: fmtTime(data.to, "mdhm") })
            : tx("mon.offlineStatus", "离线态 · 窗口右端 {t}", { t: fmtTime(data.to, "mdhm") }));

      const rangeSeg = RANGE_KEYS.map((r) =>
        `<button type="button" class="${range === r ? "on" : ""}" data-mon-range="${r}">${r}</button>`
      ).join("");

      const chartConfigs = buildChartConfigs(data, range, { esc, bytesText, rateText, pctText });
      const chartsArea = alivePts.length === 0 ? `
        <div class="mon-empty-window">
          <b>${esc(tx("mon.emptyWindowTitle", "当前 {range} 窗口内无样本", { range }))}</b>
          <p>${esc(lastSampleAt
            ? (anchored
              ? tx("mon.emptyWindowExpired", "该机器最近一次样本记录于 {t}，对应时段的曲线数据已超出当前保留期。", { t: fmtTime(lastSampleAt, "mdhms") })
              : tx("mon.emptyWindowDesc", "该机器最近一次样本记录于 {t}，当前 {range} 无新数据。切换到断联前 24h 或更长时间范围即可回看历史曲线与黑匣子。", { t: fmtTime(lastSampleAt, "mdhms"), range }))
            : tx("mon.emptyWindowNever", "尚未采集到该机器的持久化样本，等待后台每 10s 采样落库。"))}</p>
          ${lastSampleAt && !anchored ? `<div class="mon-empty-acts">
            <button type="button" class="btn small primary" data-mon-anchor="last">${esc(tx("mon.viewPreDeath24h", "查看断联前 24h"))}</button>
            <button type="button" class="btn small" data-mon-range="7d">${esc(tx("mon.jumpRange", "查看近 {r}", { r: "7d" }))}</button>
            <button type="button" class="btn small" data-mon-range="30d">${esc(tx("mon.jumpRange", "查看近 {r}", { r: "30d" }))}</button>
          </div>` : ""}
        </div>` : `
        <div class="mon-charts-wrap">
          <span class="mon-scrub-pill" data-mon-scrub-pill hidden><span data-mon-scrub-text></span><button type="button" class="mon-scrub-clear" data-mon-clear-scrub aria-label="${esc(tx("mon.clearScrub", "清除时间点"))}">×</button></span>
          <div class="mon-charts">
            ${chartConfigs.map((c) => `
              <div class="mon-chart">
                <div class="mon-chart-h">
                  <span class="mon-chart-title"><i class="mon-dot" style="background:${c.color}"></i>${esc(c.title)}</span>
                  <span data-chart-val="${c.id}"></span>
                </div>
                <div class="mon-svg-wrap" data-chart-wrap="${c.id}">
                  ${renderChartSVGAndMarkers(c, data, gaps, range, st, { esc, narrow, openClusterKey, renderedCharts })}
                </div>
                <div class="mon-chart-foot"><span>${esc(c.footLeft)}</span><span>${esc(c.footRight)}</span></div>
              </div>`).join("")}
          </div>
        </div>`;

      panel.innerHTML = `
        <div class="mon">
          ${offlineBanner}
          <div class="mon-card">
            <div class="mon-bar">
              <div class="mon-bar-left">
                <span class="mon-status-text">${esc(statusLine)}</span>
                <span class="mon-retention-note">${esc(retNote)}</span>
              </div>
              <div class="mon-bar-right">
                <div class="seg" role="group" aria-label="${esc(tx("mon.rangeAria", "时间范围"))}">${rangeSeg}</div>
              </div>
            </div>
            <div class="mon-kpis">
              <div class="mon-kpi"><div class="mon-kpi-l"><i class="mon-dot" style="background:var(--c-cpu)"></i>CPU</div><div class="mon-kpi-v" data-kpi-v="cpu">—</div><div class="mon-kpi-d" data-kpi-d="cpu"></div></div>
              <div class="mon-kpi"><div class="mon-kpi-l"><i class="mon-dot" style="background:var(--c-mem)"></i>${esc(tx("mc.mem", "内存"))}</div><div class="mon-kpi-v" data-kpi-v="mem">—</div><div class="mon-kpi-d" data-kpi-d="mem"></div></div>
              <div class="mon-kpi"><div class="mon-kpi-l"><i class="mon-dot" style="background:var(--card-indigo)"></i>${esc(tx("mon.loadShort", "1m 负载"))}</div><div class="mon-kpi-v" data-kpi-v="load">—</div><div class="mon-kpi-d" data-kpi-d="load"></div></div>
              <div class="mon-kpi"><div class="mon-kpi-l"><i class="mon-dot" style="background:var(--c-rx)"></i>${esc(tx("mc.net", "网络"))}</div><div class="mon-kpi-v" data-kpi-v="net">—</div><div class="mon-kpi-d" data-kpi-d="net"></div></div>
            </div>
            ${chartsArea}
          </div>
          <section class="mon-bb" aria-label="${esc(tx("mon.bbTitle", "黑匣子 · 高内存 Top 5 进程快照"))}">${renderBlackboxHTML(data, range, st, { esc, ico, bytesText })}</section>
        </div>`;

      bindPanelEvents(data, gaps);
      updateHoverUI();
      if (pendingScrollTop !== null) {
        const scroller = panel.closest?.("#devices-body");
        if (scroller && pendingScrollTop > 0) scroller.scrollTop = pendingScrollTop;
        pendingScrollTop = null;
      }
      pendingFocusKey = null;
      restoreFocus(focusKey);
    }

    function bindPanelEvents(data, gaps) {
      if (!panel || !machine) return;
      const st = stateOf(machine.id, machine.online);

      panel.querySelectorAll("[data-mon-range]").forEach((b) => {
        b.onclick = () => {
          const nextR = b.dataset.monRange;
          if (!RANGES[nextR]) return;
          st.range = nextR;
          st.anchor = "";
          hover = null;
          openClusterKey = null;
          startTimer();
          draw(`.mon-bar [data-mon-range="${nextR}"]`);
          void loadHistory(false);
        };
      });

      panel.querySelectorAll("[data-mon-anchor]").forEach((b) => {
        b.onclick = () => {
          st.range = "24h";
          st.anchor = b.dataset.monAnchor || "last";
          hover = null;
          openClusterKey = null;
          startTimer();
          draw(`.mon-bar [data-mon-range="24h"]`);
          void loadHistory(false);
        };
      });

      const retryBtn = panel.querySelector("[data-mon-retry]");
      if (retryBtn) retryBtn.onclick = () => { void loadHistory(false); };

      const clearBtn = panel.querySelector("[data-mon-clear-scrub]");
      if (clearBtn) clearBtn.onclick = () => { hover = null; updateHoverUI(); };

      panel.querySelectorAll("[data-bb-t]").forEach((el) => {
        el.onpointerdown = (e) => { e.stopPropagation(); };
        el.onclick = (e) => {
          e.stopPropagation();
          const ts = Number(el.dataset.bbT);
          const clusterKey = el.closest("[data-cluster-pop]")?.dataset.clusterPop || openClusterKey;
          const focusSel = el.closest(".mon-bb")
            ? `.mon-bb [data-bb-t="${ts}"]`
            : el.closest(".mon-cluster-item") && clusterKey
              ? `[data-cluster-key="${clusterKey}"]`
              : `.mon-markers [data-bb-t="${ts}"]`;
          st.selectedSnapT = ts;
          openClusterKey = null;
          draw(focusSel);
        };
      });

      panel.querySelectorAll("[data-cluster-key]").forEach((el) => {
        el.onpointerdown = (e) => { e.stopPropagation(); };
        el.onclick = (e) => {
          e.stopPropagation();
          const k = el.dataset.clusterKey;
          hover = null;
          openClusterKey = openClusterKey === k ? null : k;
          draw(openClusterKey ? ".mon-cluster-pop .mon-cluster-item" : `[data-cluster-key="${k}"]`);
        };
      });

      const closePop = panel.querySelector("[data-cluster-close]");
      if (closePop) {
        closePop.onpointerdown = (e) => { e.stopPropagation(); };
        closePop.onclick = (e) => {
          e.stopPropagation();
          const k = openClusterKey;
          openClusterKey = null;
          draw(k ? `[data-cluster-key="${k}"]` : null);
        };
      }

      panel.querySelectorAll("[data-gap-idx]").forEach((el) => {
        el.onpointerdown = (e) => { e.stopPropagation(); };
        el.onclick = (e) => {
          e.stopPropagation();
          const g = gaps[Number(el.dataset.gapIdx)];
          if (!g) return;
          const midT = Math.round((g.visStart + g.visEnd) / 2);
          hover = { t: midT, gap: true, gapInfo: g, point: { t: midT, gap: true } };
          updateHoverUI();
        };
      });

      panel.querySelectorAll("[data-chart-wrap]").forEach((wrap) => {
        const pickAt = (clientX) => {
          const rect = wrap.getBoundingClientRect();
          if (!rect.width) return;
          const rel = (clientX - rect.left) / rect.width;
          const frac = Math.max(0, Math.min(1, (rel * 440 - 42) / (440 - 52)));
          hover = resolveHoverAt(data.points || [], gaps, data.from, data.to, frac);
          updateHoverUI();
        };
        wrap.onpointermove = (e) => {
          if (e.target.closest?.(".mon-markers, .mon-bb-marker, .mon-gap-marker, .mon-cluster-pop")) return;
          if (e.pointerType === "mouse" || e.buttons) pickAt(e.clientX);
        };
        wrap.onpointerdown = (e) => {
          if (e.target.closest?.("[data-bb-t], [data-cluster-key], [data-gap-idx], .mon-cluster-pop")) return;
          pickAt(e.clientX);
        };
        wrap.onpointerleave = (e) => {
          if (e.pointerType === "mouse" && hover != null) {
            hover = null;
            updateHoverUI();
          }
        };
      });
    }

    function attach(targetPanel, nextMachine) {
      const samePanel = panel === targetPanel && machine?.id === nextMachine?.id;
      panel = targetPanel;
      machine = nextMachine;
      if (!samePanel) {
        hover = null;
        openClusterKey = null;
        document.removeEventListener("visibilitychange", onVisibility);
        window.removeEventListener("resize", onResize);
        document.addEventListener("visibilitychange", onVisibility);
        window.addEventListener("resize", onResize);
        resizeNarrow = narrow();
        startTimer();
        draw();
        void loadHistory(false);
      } else if (renderedData) {
        draw();
      }
    }

    function detach() {
      stopTimer();
      if (fetchCtrl) { fetchCtrl.abort(); fetchCtrl = null; }
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("resize", onResize);
      panel = null;
      machine = null;
      hover = null;
      openClusterKey = null;
      renderedData = null;
      renderedCharts = [];
      pendingFocusKey = null;
      pendingScrollTop = null;
    }

    function forget(id) {
      machineStates.delete(id);
    }

    return { attach, detach, forget };
  }

  globalThis.duomuMachineMonitor = {
    mount,
    clusterSnapshots,
    extractGaps,
    resolveHoverAt,
    fmtDurationShort,
    guardCritPct,
  };
})();
