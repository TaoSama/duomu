duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderStatsPage() { return renderStatsPage; },
    get todayTokenShortcutHTML() { return todayTokenShortcutHTML; },
    get loadStats() { return loadStats; },
    get maybeLoadStats() { return maybeLoadStats; },
    get bindStatsContainer() { return bindStatsContainer; },
    get syncStatsReturnButton() { return syncStatsReturnButton; },
    get statsFromDrawer() { return statsFromDrawer; }, set statsFromDrawer(v) { statsFromDrawer = !!v; },
  };

  const STATS_CACHE_MS = 15_000;
  const STATS_SWR_KEY = "duomu.statsCache.v1";
  const STATS_SWR_TTL_MS = 30 * 60 * 1000;
  let statsFromDrawer = false;
  let statsReqSeq = 0;
  const tx = (key, zh, vars) => (
    globalThis.DuomuI18n
      ? globalThis.DuomuI18n.t(key, vars, zh)
      : (vars ? zh.replace(/\{(\w+)\}/g, (_, k) => vars[k] ?? "") : zh)
  );

  const readStatsAuthGen = () => {
    const v = shared.store?.get?.("header-status-auth-gen", "");
    return typeof v === "string" && v ? v : "0";
  };
  const isStatsAuthSwitching = () => !!shared.hsCache?.isAuthSwitching?.(shared.store);
  let statsAuthGen = readStatsAuthGen();
  const loadStatsCache = () => {
    if (isStatsAuthSwitching()) return null;
    try {
      const raw = localStorage.getItem(STATS_SWR_KEY);
      if (!raw) return null;
      const p = JSON.parse(raw);
      if (!p || p.authGen !== readStatsAuthGen()) {
        localStorage.removeItem(STATS_SWR_KEY);
        return null;
      }
      if (!Number.isFinite(p.savedAt) || Date.now() - p.savedAt > STATS_SWR_TTL_MS || p.savedAt > Date.now() + 60e3) {
        localStorage.removeItem(STATS_SWR_KEY);
        return null;
      }
      return p;
    } catch { return null; }
  };
  const saveStatsCache = () => {
    if (isStatsAuthSwitching()) return;
    try {
      localStorage.setItem(STATS_SWR_KEY, JSON.stringify({
        authGen: readStatsAuthGen(),
        savedAt: Date.now(),
        today: statsData.today,
        summary: statsData.summary,
        attention: statsData.attention,
      }));
    } catch {}
  };
  function syncStatsAuth() {
    const gen = readStatsAuthGen();
    if (gen === statsAuthGen) return;
    statsAuthGen = gen;
    statsData.today = statsData.summary = null;
    statsData.attention = { 7: null, 30: null };
    statsData.todayAt = statsData.summaryAt = 0;
    statsData.attentionAt = { 7: 0, 30: 0 };
    const next = loadStatsCache();
    if (next) {
      statsData.today = next.today || null;
      statsData.summary = next.summary || null;
      statsData.attention = { 7: next.attention?.[7] || null, 30: next.attention?.[30] || null };
    }
  }

  const cachedStats = loadStatsCache();
  const statsData = {
    today: cachedStats?.today || null,
    summary: cachedStats?.summary || null,
    attention: {
      7: cachedStats?.attention?.[7] || null,
      30: cachedStats?.attention?.[30] || null,
    },
    todayAt: 0,
    summaryAt: 0,
    attentionAt: { 7: 0, 30: 0 },
    loadingToday: false,
    tokenError: "",
    tokenErrorKey: "",
    attentionError: "",
    attentionErrorKey: "",
  };

  const statsUI = {
    dim: shared.store.get("stats.dim", "projects") === "models" ? "models" : "projects",
    range: ["1d", "3d", "7d"].includes(shared.store.get("stats.range", "7d")) ? shared.store.get("stats.range", "7d") : "7d",
    attDays: shared.store.get("stats.attDays", 7) === 30 ? 30 : 7,
    formulaOpen: false,
    attFormulaOpen: false,
    showAllOther: false,
    expandedGroups: { dev: false, other: false, unknown: false },
    selectedRow: null,
    selectedCell: null,
    hmFocus: null,
    chartTipOpen: false,
  };

  const isCoarse = () => shared.touchMQ.matches || (0, shared.narrow)();

  function statsOpts() {
    return {
      narrow: (0, shared.narrow)(),
      coarse: isCoarse(),
      ico: shared.ico,
    };
  }

  function sumSysmonToday() {
    let today = 0, perMin = 0;
    for (const st of shared.sysm.values()) {
      const tk = st?.r?.tokens;
      if (!tk) continue;
      today += Number(tk.today) || 0;
      perMin += Number(tk.per_minute) || 0;
    }
    return { today, perMin };
  }

  function todayTokenShortcutHTML() {
    if (!window.duomuStats) return "";
    const fb = sumSysmonToday();
    return window.duomuStats.renderTodayShortcut(statsData.today, {
      ico: shared.ico,
      loading: statsData.loadingToday && !statsData.today,
      fallbackToday: fb.today,
      fallbackPerMin: fb.perMin,
    });
  }

  const localizeErr = (msg) => (
    msg && globalThis.DuomuI18n?.localizeServerText
      ? globalThis.DuomuI18n.localizeServerText(msg)
      : (msg || "")
  );

  function renderStatsPage() {
    syncStatsAuth();
    if (!window.duomuStats) return "";
    const tokenError = localizeErr(statsData.tokenError) || (statsData.tokenErrorKey
      ? tx(statsData.tokenErrorKey, statsData.tokenErrorKey === "stats.tok.failSummary" ? "无法读取用量明细" : "无法读取今日用量")
      : "");
    const attentionError = localizeErr(statsData.attentionError) || (statsData.attentionErrorKey
      ? tx(statsData.attentionErrorKey, "无法读取注意力汇总")
      : "");
    return window.duomuStats.renderPage({ ...statsData, tokenError, attentionError }, statsUI, statsOpts());
  }

  function syncStatsReturnButton() {
    const btn = (0, shared.$)("#stats-return-chat");
    if (!btn) return;
    const show = shared.view === "devices" && shared.devTab === "stats" && (statsFromDrawer || !!history.state?.fromDrawer);
    btn.hidden = !show;
  }

  function redrawStats(restoreFocusKey) {
    if (shared.view !== "devices" || shared.devTab !== "stats") return;
    const body = (0, shared.$)("#devices-body");
    if (!body) return;
    const prevFk = restoreFocusKey ?? (document.activeElement?.closest?.("#devices-body [data-fk]")?.dataset?.fk || null);
    const keepScroll = body.scrollTop;
    const html = renderStatsPage();
    if (body._html !== html) body.innerHTML = body._html = html;
    if (keepScroll > 0) body.scrollTop = keepScroll;
    bindStatsContainer(body);
    syncStatsReturnButton();
    if (prevFk) {
      const el = body.querySelector(`[data-fk="${CSS.escape(prevFk)}"]`);
      if (el && el.offsetParent !== null) el.focus({ preventScroll: true });
    }
  }

  function redrawComputersShortcut() {
    if (shared.view !== "devices" || shared.devTab !== "machines" || shared.machineDetail) return;
    const body = (0, shared.$)("#devices-body");
    if (!body) return;
    const existing = body.querySelector(".mc-tok-summary");
    if (!existing) return;
    const tpl = document.createElement("template");
    tpl.innerHTML = todayTokenShortcutHTML();
    const next = tpl.content.firstElementChild;
    if (next && existing.outerHTML !== next.outerHTML) {
      existing.replaceWith(next);
      body._html = body.innerHTML;
    }
  }

  async function fetchToday(force = false) {
    const now = Date.now();
    if (!force && statsData.today && now - statsData.todayAt < STATS_CACHE_MS) return;
    statsData.loadingToday = true;
    try {
      const r = await (0, shared.api)("/api/usage/today");
      statsData.today = r;
      statsData.todayAt = Date.now();
      statsData.tokenError = "";
      statsData.tokenErrorKey = "";
      saveStatsCache();
    } catch (err) {
      if (err.message === "unauthorized") throw err;
      statsData.tokenError = err.message || "";
      statsData.tokenErrorKey = err.message ? "" : "stats.tok.failToday";
    } finally {
      statsData.loadingToday = false;
    }
  }

  async function fetchSummary(force = false) {
    const now = Date.now();
    if (!force && statsData.summary && now - statsData.summaryAt < STATS_CACHE_MS) return;
    try {
      const r = await (0, shared.api)("/api/usage/summary");
      statsData.summary = r;
      statsData.summaryAt = Date.now();
      statsData.tokenError = "";
      statsData.tokenErrorKey = "";
      saveStatsCache();
    } catch (err) {
      if (err.message === "unauthorized") throw err;
      statsData.tokenError = err.message || "";
      statsData.tokenErrorKey = err.message ? "" : "stats.tok.failSummary";
    }
  }

  async function fetchAttention(days, force = false) {
    const d = days === 30 ? 30 : 7;
    const now = Date.now();
    if (!force && statsData.attention[d] && now - (statsData.attentionAt[d] || 0) < STATS_CACHE_MS) return;
    try {
      const r = await (0, shared.api)(`/api/super/attention-summary?days=${d}`);
      statsData.attention[d] = r;
      statsData.attentionAt[d] = Date.now();
      statsData.attentionError = "";
      statsData.attentionErrorKey = "";
      saveStatsCache();
    } catch (err) {
      if (err.message === "unauthorized") throw err;
      statsData.attentionError = err.message || "";
      statsData.attentionErrorKey = err.message ? "" : "stats.att.failLoad";
    }
  }

  async function loadStats(force = false) {
    const seq = ++statsReqSeq;
    syncStatsReturnButton();
    const days = statsUI.attDays;
    await Promise.allSettled([
      fetchToday(force),
      fetchSummary(force),
      fetchAttention(days, force),
    ]);
    if (seq !== statsReqSeq) return;
    if (shared.view === "devices" && shared.devTab === "stats") redrawStats();
    else if (shared.view === "devices" && shared.devTab === "machines") redrawComputersShortcut();
  }

  function maybeLoadStats(tab) {
    if (tab === "stats") {
      void loadStats(false);
    } else if (tab === "machines") {
      void fetchToday(false).then(() => redrawComputersShortcut()).catch(() => {});
    }
  }

  function updateHeatmapSelectionInPlace(body, dIdx, h, moveFocus) {
    const days = statsData.summary?.heatmap_7d;
    if (!Array.isArray(days) || !days.length) return;
    const recDays = window.duomuStats.recordedDayIndices(days);
    const maxD = days.length - 1;
    const nowHour = Number(statsData.today?.now_hour ?? statsData.summary?.now_hour ?? new Date().getHours());
    const curH = Math.max(0, Math.min(23, Math.floor(nowHour)));
    if (!recDays.includes(dIdx)) dIdx = recDays[recDays.length - 1];
    const maxH = dIdx === maxD ? curH : 23;
    h = Math.max(0, Math.min(maxH, h));
    statsUI.hmFocus = { dIdx, h };
    statsUI.selectedCell = { dIdx, h };

    const grid = body.querySelector("#tu-hm-grid");
    if (grid) {
      grid.querySelectorAll(".tu-hm-cell").forEach((el) => {
        const isMatch = Number(el.dataset.hmD) === dIdx && Number(el.dataset.hmH) === h;
        el.classList.toggle("sel", isMatch);
        if (el.tagName === "BUTTON" && !el.disabled) {
          el.setAttribute("tabindex", isMatch ? "0" : "-1");
          el.setAttribute("aria-selected", isMatch ? "true" : "false");
          if (isMatch && moveFocus) el.focus({ preventScroll: true });
        }
      });
    }
    const readout = body.querySelector("#tu-hm-readout");
    if (readout) readout.textContent = window.duomuStats.formatCellReadout(days, dIdx, h);

    const recPos = recDays.indexOf(dIdx);
    const selD = body.querySelector("#hm-sel-d");
    const selH = body.querySelector("#hm-sel-h");
    if (selD) selD.value = String(dIdx);
    if (selH) {
      const noRec = tx("stats.noRecord", "无记录");
      selH.innerHTML = Array.from({ length: maxH + 1 }, (_, hr) => {
        const v = days[dIdx]?.hours?.[hr];
        return `<option value="${hr}">${String(hr).padStart(2, "0")}:00 · ${days[dIdx].recorded === false ? noRec : window.duomuStats.fmtTok(v || 0)}</option>`;
      }).join("");
      selH.value = String(h);
    }
    const prevD = body.querySelector("#hm-prev-d");
    const nextD = body.querySelector("#hm-next-d");
    const prevH = body.querySelector("#hm-prev-h");
    const nextH = body.querySelector("#hm-next-h");
    if (prevD) prevD.disabled = recPos <= 0;
    if (nextD) nextD.disabled = recPos >= recDays.length - 1;
    if (prevH) prevH.disabled = h <= 0;
    if (nextH) nextH.disabled = h >= maxH;
  }

  function clearHeatmapSelectionInPlace(body) {
    statsUI.selectedCell = null;
    const grid = body.querySelector("#tu-hm-grid");
    if (grid) {
      grid.querySelectorAll(".tu-hm-cell.sel").forEach((el) => {
        el.classList.remove("sel");
        if (el.tagName === "BUTTON") el.setAttribute("aria-selected", "false");
      });
    }
    const readout = body.querySelector("#tu-hm-readout");
    if (readout) readout.textContent = isCoarse() ? tx("stats.hm.pickBelow", "用下方日期与时段查看具体用量") : tx("stats.hm.pickHere", "点击或用方向键查看具体时段");
  }

  function bindStatsContainer(body) {
    const page = body?.querySelector?.(".st-page");
    if (!page || page._statsBound) return;
    page._statsBound = true;
    body.querySelectorAll("[data-stats-retry]").forEach((b) => { b.onclick = () => void loadStats(true); });

    const fBtn = body.querySelector("#tu-formula-btn");
    if (fBtn) fBtn.onclick = () => { statsUI.formulaOpen = !statsUI.formulaOpen; redrawStats("formula"); };
    const afBtn = body.querySelector("#att-formula-btn");
    if (afBtn) afBtn.onclick = () => { statsUI.attFormulaOpen = !statsUI.attFormulaOpen; redrawStats("att-formula"); };

    body.querySelectorAll("[data-tu-dim]").forEach((b) => {
      b.onclick = () => {
        statsUI.dim = b.dataset.tuDim === "models" ? "models" : "projects";
        statsUI.selectedRow = null;
        shared.store.set("stats.dim", statsUI.dim);
        redrawStats("dim:" + statsUI.dim);
      };
    });
    body.querySelectorAll("[data-tu-range]").forEach((b) => {
      b.onclick = () => {
        if (!["1d", "3d", "7d"].includes(b.dataset.tuRange)) return;
        statsUI.range = b.dataset.tuRange;
        statsUI.selectedRow = null;
        shared.store.set("stats.range", statsUI.range);
        redrawStats("range:" + statsUI.range);
      };
    });
    body.querySelectorAll("[data-att-days]").forEach((b) => {
      b.onclick = () => {
        const days = Number(b.dataset.attDays) === 30 ? 30 : 7;
        const keepScroll = body.scrollTop;
        statsUI.attDays = days;
        shared.store.set("stats.attDays", days);
        redrawStats("att:" + days);
        void fetchAttention(days, false).then(() => {
          redrawStats("att:" + days);
          if (keepScroll > 0 && shared.view === "devices" && shared.devTab === "stats" && body.scrollTop < keepScroll) {
            (0, shared.markProgrammaticScroll)();
            body.scrollTop = keepScroll;
          }
        });
      };
    });
    body.querySelectorAll("[data-tablist]").forEach((tl) => {
      tl.onkeydown = (e) => {
        const tabs = [...tl.querySelectorAll('[role="tab"]')];
        const curIdx = tabs.indexOf(document.activeElement);
        if (curIdx < 0) return;
        let nextIdx = -1;
        if (e.key === "ArrowRight") nextIdx = (curIdx + 1) % tabs.length;
        else if (e.key === "ArrowLeft") nextIdx = (curIdx - 1 + tabs.length) % tabs.length;
        else if (e.key === "Home") nextIdx = 0;
        else if (e.key === "End") nextIdx = tabs.length - 1;
        else return;
        e.preventDefault();
        tabs[nextIdx].click();
      };
    });

    body.querySelectorAll("[data-tu-row]").forEach((b) => {
      b.onclick = () => {
        const k = b.dataset.tuRow;
        statsUI.selectedRow = statsUI.selectedRow === k ? null : k;
        redrawStats("row:" + k);
      };
    });
    body.querySelectorAll("[data-tu-more]").forEach((b) => {
      b.onclick = () => {
        const grp = b.dataset.tuGroup || "other";
        const expand = b.dataset.tuMore === "1";
        statsUI.expandedGroups = { ...statsUI.expandedGroups, [grp]: expand };
        if (grp === "other") statsUI.showAllOther = expand;
        redrawStats("more:" + grp);
      };
    });

    const days = statsData.summary?.heatmap_7d || [];
    const grid = body.querySelector("#tu-hm-grid");
    if (grid && !isCoarse() && days.length) {
      grid.onclick = (e) => {
        const cell = e.target.closest("button.tu-hm-cell");
        if (!cell || cell.disabled) return;
        const dIdx = Number(cell.dataset.hmD), h = Number(cell.dataset.hmH);
        if (statsUI.selectedCell && statsUI.selectedCell.dIdx === dIdx && statsUI.selectedCell.h === h) {
          clearHeatmapSelectionInPlace(body);
        } else {
          updateHeatmapSelectionInPlace(body, dIdx, h, true);
        }
      };
      grid.onkeydown = (e) => {
        const cell = e.target.closest("button.tu-hm-cell");
        if (!cell) return;
        const recDays = window.duomuStats.recordedDayIndices(days);
        const maxD = days.length - 1;
        const nowHour = Number(statsData.today?.now_hour ?? statsData.summary?.now_hour ?? new Date().getHours());
        const curH = Math.max(0, Math.min(23, Math.floor(nowHour)));
        let dIdx = Number(cell.dataset.hmD), h = Number(cell.dataset.hmH);
        if (e.key === "Escape") { e.preventDefault(); clearHeatmapSelectionInPlace(body); return; }
        const recPos = recDays.indexOf(dIdx);
        if (e.key === "ArrowLeft") h = Math.max(0, h - 1);
        else if (e.key === "ArrowRight") h = Math.min(dIdx === maxD ? curH : 23, h + 1);
        else if (e.key === "ArrowUp") dIdx = recDays[Math.max(0, recPos - 1)];
        else if (e.key === "ArrowDown") { dIdx = recDays[Math.min(recDays.length - 1, recPos + 1)]; if (dIdx === maxD && h > curH) h = curH; }
        else if (e.key === "Home") h = 0;
        else if (e.key === "End") h = dIdx === maxD ? curH : 23;
        else return;
        e.preventDefault();
        updateHeatmapSelectionInPlace(body, dIdx, h, true);
      };
    }

    if (days.length) {
      const recDays = window.duomuStats.recordedDayIndices(days);
      const nowHour = Number(statsData.today?.now_hour ?? statsData.summary?.now_hour ?? new Date().getHours());
      const curH = Math.max(0, Math.min(23, Math.floor(nowHour)));
      const curPick = () => statsUI.selectedCell || statsUI.hmFocus || { dIdx: recDays[recDays.length - 1], h: curH };
      const selD = body.querySelector("#hm-sel-d");
      const selH = body.querySelector("#hm-sel-h");
      const prevD = body.querySelector("#hm-prev-d");
      const nextD = body.querySelector("#hm-next-d");
      const prevH = body.querySelector("#hm-prev-h");
      const nextH = body.querySelector("#hm-next-h");
      if (selD) selD.onchange = () => updateHeatmapSelectionInPlace(body, Number(selD.value), curPick().h, false);
      if (selH) selH.onchange = () => updateHeatmapSelectionInPlace(body, curPick().dIdx, Number(selH.value), false);
      if (prevD) prevD.onclick = () => { const pos = recDays.indexOf(curPick().dIdx); if (pos > 0) updateHeatmapSelectionInPlace(body, recDays[pos - 1], curPick().h, false); };
      if (nextD) nextD.onclick = () => { const pos = recDays.indexOf(curPick().dIdx); if (pos >= 0 && pos < recDays.length - 1) updateHeatmapSelectionInPlace(body, recDays[pos + 1], curPick().h, false); };
      if (prevH) prevH.onclick = () => updateHeatmapSelectionInPlace(body, curPick().dIdx, curPick().h - 1, false);
      if (nextH) nextH.onclick = () => updateHeatmapSelectionInPlace(body, curPick().dIdx, curPick().h + 1, false);
    }

    const tip = body.querySelector("#tu-chart-tip");
    const box = body.querySelector("#tu-chart-box");
    const tapBtn = body.querySelector("#tu-chart-tap");
    const todayData = statsData.today;
    if (todayData && tip) {
      const pace = todayData.pace || {};
      const pm = window.duomuStats.paceMeta(pace);
      const nowHM = window.duomuStats.fmtHM(todayData.now_hour);
      if (tapBtn) {
        tapBtn.onclick = () => {
          statsUI.chartTipOpen = !statsUI.chartTipOpen;
          tip.textContent = pm.canCompare
            ? tx("stats.chart.tipNowUsual", "{t}（当前）累计 · 今日 {n} / 平时同刻 {u}", { t: nowHM, n: window.duomuStats.fmtTok(pace.today || 0), u: window.duomuStats.fmtTok(pace.usual_by_now || 0) })
            : tx("stats.chart.tipNow", "{t}（当前）累计 · 今日 {n}", { t: nowHM, n: window.duomuStats.fmtTok(pace.today || 0) });
          tip.classList.toggle("show", statsUI.chartTipOpen);
          tapBtn.setAttribute("aria-expanded", String(statsUI.chartTipOpen));
        };
      } else if (box) {
        box.querySelectorAll(".tu-hit").forEach((r) => {
          r.onmouseenter = () => {
            const kind = r.dataset.kind, lbl = r.dataset.lbl;
            const tc = r.dataset.tc, uc = Number(r.dataset.uc), pc = r.dataset.pc;
            if (kind === "now") {
              tip.textContent = pm.canCompare
                ? tx("stats.chart.tipNowUsual", "{t}（当前）累计 · 今日 {n} / 平时同刻 {u}", { t: lbl, n: window.duomuStats.fmtTok(Number(tc)), u: window.duomuStats.fmtTok(uc) })
                : tx("stats.chart.tipNow", "{t}（当前）累计 · 今日 {n}", { t: lbl, n: window.duomuStats.fmtTok(Number(tc)) });
            } else if (kind === "past") {
              tip.textContent = pm.canCompare
                ? tx("stats.chart.tipUsual", "{t} 累计 · 今日 {n} / 平时 {u}", { t: lbl, n: window.duomuStats.fmtTok(Number(tc)), u: window.duomuStats.fmtTok(uc) })
                : tx("stats.chart.tip", "{t} 累计 · 今日 {n}", { t: lbl, n: window.duomuStats.fmtTok(Number(tc)) });
            } else if (pc !== "") {
              tip.textContent = tx("stats.chart.tipProjected", "{t} 预计累计 · 预计 {n} / 平时 {u}", { t: lbl, n: window.duomuStats.fmtTok(Number(pc)), u: window.duomuStats.fmtTok(uc) });
            } else {
              tip.textContent = pm.canCompare
                ? tx("stats.chart.tipOnlyUsual", "{t} 平时累计 {u}", { t: lbl, u: window.duomuStats.fmtTok(uc) })
                : tx("stats.chart.future", "{t}（未到）", { t: lbl });
            }
            tip.classList.add("show");
          };
        });
        box.onmouseleave = () => tip.classList.remove("show");
      }
    }
  }

  const returnBtn = (0, shared.$)("#stats-return-chat");
  if (returnBtn) {
    returnBtn.addEventListener("click", () => {
      statsFromDrawer = false;
      if (shared.navCur > 0 && history.state?.fromDrawer) {
        history.back();
        return;
      }
      location.hash = "#/collie";
    });
  }

  shared.narrowMQ.addEventListener("change", () => {
    if (shared.view === "devices" && shared.devTab === "stats") redrawStats();
  });

  function refreshForLang() {
    if (shared.view === "devices" && shared.devTab === "stats") redrawStats();
    else if (shared.view === "devices" && shared.devTab === "machines") redrawComputersShortcut();
  }
  globalThis.DuomuI18n?.onChange?.(refreshForLang);
  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("duomu:lang", refreshForLang);
  }
  (0, shared.$)("#logout")?.addEventListener("click", () => {
    try { localStorage.removeItem(STATS_SWR_KEY); } catch {}
    statsData.today = statsData.summary = null;
    statsData.attention = { 7: null, 30: null };
  });
});
