duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get sysm() { return sysm; },
    get mcOpen() { return mcOpen; },
    get sysmAt() { return sysmAt; }, set sysmAt(value) { sysmAt = value; },
    get lastDevices() { return lastDevices; }, set lastDevices(value) { lastDevices = value; },
    get machineDisk() { return machineDisk; },
    get machineMonitor() { return machineMonitor; },
    get pollSysmon() { return pollSysmon; },
    get pollSummary() { return pollSummary; },
    get machineList() { return machineList; },
    get machineCards() { return machineCards; },
    get machineDetail() { return machineDetail; }, set machineDetail(value) { machineDetail = value; },
    get diagnosticStates() { return diagnosticStates; },
    get drawDevicesBody() { return drawDevicesBody; },
    get openMachineDetail() { return openMachineDetail; },
    get syncMachineDetail() { return syncMachineDetail; },
    get selectMachineTab() { return selectMachineTab; },
    get expandDiagnostic() { return expandDiagnostic; },
    get runMachineDiagnostics() { return runMachineDiagnostics; },
    get DEV_VIEW() { return DEV_VIEW; },
    get DEVICE_PREVIEW_MS() { return DEVICE_PREVIEW_MS; },
  };

  // ───────────────────────────── computer cards
  // Each computer's CPU, memory, network, tokens and disk over the last hour,
  // as its duomu samples them (GET /api/sysmon, routed to the computer).
  // Only the samples after the last one held are asked for again.
  const SYS_SPAN = 3600; // seconds a card draws
  const SYS_ASK_MS = 8000; // a computer slower than this keeps its last report
  const SUMMARY_CACHE_KEY = "duomu.metricsSummary.v1";
  const sysm = new Map(); // machine id ("" for the hub's own) → { r, samples, key, html, blackboxCount, lastSampleAt }
  const mcOpen = new Set(); // cards with their details open
  let sysmAt = 0, lastDevices = null, summaryRequest = null, summarySupported = true;
  const MACHINE_ICON = '<svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/></svg>';
  const num = (v, d) => (v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(Math.min(d, 1)) : v.toFixed(d));
  const UNITS = ["B", "KB", "MB", "GB", "TB", "PB"];
  const unitOf = (n) => Math.max(0, Math.min(UNITS.length - 1, Math.floor(Math.log(Math.max(n, 1)) / Math.log(1024))));
  const inUnit = (n, u) => num(n / 1024 ** u, 2);
  const bytesText = (n) => n == null ? "—" : `${inUnit(n, unitOf(n))} ${UNITS[unitOf(n)]}`;
  // "8.48 / 124 GB"; units apart when they differ ("757 GB / 5.04 TB").
  const ofText = (used, total) => {
    if (!total) return "";
    const u = unitOf(total);
    return unitOf(used) === u ? `${inUnit(used, u)} / ${inUnit(total, u)} ${UNITS[u]}` : `${bytesText(used)} / ${bytesText(total)}`;
  };
  const diskSize = (bytes) => bytesText(bytes).replace(/\.(\d*?)0+ /, (_, fraction) => (fraction ? "." + fraction : "") + " ");
  const machineDisk = window.duomuMachineDisk.mount({
    api:shared.api, esc:shared.esc, ico:shared.ico, narrow:shared.narrow, when:shared.when, fullTime:shared.fullTime, copy:shared.copy, toast:shared.toast, install: shared.INSTALL, size: diskSize,
    launch(machine, entry, size) {
      (0, shared.openLauncher)({
        machine: machine.id,
        prompt: globalThis.DuomuI18n?.t("mc.diskCleanPrompt", { path: JSON.stringify(entry.path), size }) ?? `看一下 ${JSON.stringify(entry.path)}（${size}）能不能安全清理。先列出其中占用最大的内容、它们属于哪个项目以及清理建议，等我在会话里确认后再动手。路径仅作为文件名使用。`,
      });
    },
  });
  const rateText = (n) => n == null ? "—" : bytesText(n) + "/s";
  const pctText = (v) => v == null ? "—" : v.toFixed(1) + "%";
  const tokText = (n) => n < 1e3 ? String(Math.round(n)) : n < 1e6 ? num(n / 1e3, 1) + "K" : n < 1e9 ? num(n / 1e6, 1) + "M" : num(n / 1e9, 2) + "B";
  const level = (v, warn, bad) => v == null ? "" : v >= bad ? "bad" : v >= warn ? "warn" : "";
  const machineMonitor = window.duomuMachineMonitor?.mount({
    api: shared.api, esc: shared.esc, ico: shared.ico, narrow: shared.narrow,
    bytesText, rateText, pctText,
  }) || { attach() {}, detach() {}, forget() {} };

  function applySummaryEntry(entry) {
    if (!entry || typeof entry !== "object") return;
    const id = entry.id || "";
    const pts = (Array.isArray(entry.spark) ? entry.spark : []).filter((p) => p && !p.gap);
    if (entry.latest && (!pts.length || entry.latest.t > pts.at(-1).t)) pts.push(entry.latest);
    const cur = sysm.get(id) || { samples: [] };
    cur.samples = pts;
    cur.lastSampleAt = entry.last_sample_at || pts.at(-1)?.t || 0;
    cur.blackboxCount = entry.blackbox_count_24h || 0;
    const dts = [];
    for (let i = 1; i < pts.length; i++) { const dt = pts[i].t - pts[i - 1].t; if (dt > 0) dts.push(dt); }
    dts.sort((a, b) => a - b);
    const every = dts.length ? Math.max(10, dts[Math.floor(dts.length / 2)]) : 60;
    cur.r = { system: entry.system || {}, disks: entry.disks || [], versions: entry.versions || {}, tokens: entry.tokens || null, every };
    cur.key = null;
    sysm.set(id, cur);
  }

  function hydrateSummaryCache() {
    try {
      const parsed = JSON.parse(localStorage.getItem(SUMMARY_CACHE_KEY) || "null");
      if (Array.isArray(parsed?.machines)) parsed.machines.forEach(applySummaryEntry);
    } catch {}
  }

  function persistSummaryCache(data) {
    try {
      if (!Array.isArray(data?.machines)) return;
      const machines = data.machines.map((m) => ({
        id: m.id || "", online: !!m.online, last_sample_at: m.last_sample_at || 0, blackbox_count_24h: m.blackbox_count_24h || 0,
        system: m.system || {}, latest: m.latest || null, disks: m.disks || [], versions: m.versions || {},
        tokens: m.tokens || null, spark: Array.isArray(m.spark) ? m.spark.slice(-60) : [],
      }));
      localStorage.setItem(SUMMARY_CACHE_KEY, JSON.stringify({ at: data.at || Math.floor(Date.now() / 1000), machines }));
    } catch {}
  }

  hydrateSummaryCache();

  // A line per series over the last hour; a gap in the samples breaks it.
  let sparkSeq = 0;
  function spark(points, series, top, end, every, emptyText) {
    const W = 160, H = 40;
    const runs = series.map((sr) => {
      const out = []; let run = [], prev = null;
      for (const p of points) {
        const v = sr.read(p);
        if (v == null || (prev != null && p.t - prev > every * 2.5)) { if (run.length) out.push(run); run = []; }
        if (v != null) run.push({ t: p.t, v });
        prev = v == null ? null : p.t;
      }
      if (run.length) out.push(run);
      return out.filter((r) => r.length > 1);
    });
    if (!runs.some((r) => r.length)) return `<div class="mc-wait">${emptyText || (globalThis.DuomuI18n?.t("mc.sampling") ?? "采样中…")}</div>`;
    const max = Math.max(top, ...runs.flat(2).map((p) => p.v));
    const x = (t) => (((t - (end - SYS_SPAN)) / SYS_SPAN) * W).toFixed(1);
    const y = (v) => (H - 2 - (Math.max(0, v) / max) * (H - 4)).toFixed(1);
    const id = "mcf" + ++sparkSeq, wash = series.length === 1;
    const defs = wash ? `<defs><linearGradient id="${id}" x1="0" x2="0" y1="0" y2="1"><stop offset="0" stop-color="${series[0].color}" stop-opacity=".14"/><stop offset="1" stop-color="${series[0].color}" stop-opacity="0"/></linearGradient></defs>` : "";
    const body = runs.map((rs, i) => rs.map((r) => {
      const line = r.map((p) => `${x(p.t)},${y(p.v)}`).join(" ");
      return (wash ? `<polygon points="${x(r[0].t)},${H} ${line} ${x(r[r.length - 1].t)},${H}" fill="url(#${id})"/>` : "")
        + `<polyline points="${line}" fill="none" stroke="${series[i].color}"/>`;
    }).join("")).join("");
    return `<svg class="mc-spark" viewBox="0 0 ${W} ${H}" preserveAspectRatio="none" aria-hidden="true">${defs}${body}</svg>`;
  }

  async function pollSummary(fallbackIDs) {
    if (!summarySupported) {
      const ids = typeof fallbackIDs === "function" ? fallbackIDs() : fallbackIDs;
      if (ids?.length) return pollSysmon(ids);
      return;
    }
    if (summaryRequest) return summaryRequest;
    sysmAt = Date.now();
    const req = (async () => {
      try {
        const data = await (0, shared.api)("/api/metrics/summary", { signal: AbortSignal.timeout(SYS_ASK_MS) });
        if (!data || !Array.isArray(data.machines)) throw new Error("bad_summary");
        const seen = new Set();
        for (const m of data.machines) {
          seen.add(m.id || "");
          applySummaryEntry(m);
        }
        for (const id of [...sysm.keys()]) if (!seen.has(id)) sysm.delete(id);
        const ids = typeof fallbackIDs === "function" ? fallbackIDs() : fallbackIDs;
        for (const id of (ids || [])) {
          if (!sysm.has(id)) sysm.set(id, { samples: [], settled: true, failed: false });
          else { const cur = sysm.get(id); cur.settled = true; cur.failed = false; }
        }
        persistSummaryCache(data);
        const box = (0, shared.$)("#dev-machines");
        if (box && lastDevices && shared.view === "devices" && !machineDetail) box.innerHTML = machineCards(lastDevices);
        else if (machineDetail?.tab === "disk") (0, shared.drawFleetUp)();
      } catch (err) {
        if (err?.status === 404 || err?.status === 503) {
          summarySupported = false;
          const ids = typeof fallbackIDs === "function" ? fallbackIDs() : fallbackIDs;
          if (ids?.length) return pollSysmon(ids);
        }
        const ids = typeof fallbackIDs === "function" ? fallbackIDs() : fallbackIDs;
        for (const id of (ids || [])) {
          const cur = sysm.get(id) || { samples: [] };
          cur.settled = true;
          cur.failed = true;
          sysm.set(id, cur);
        }
        const box = (0, shared.$)("#dev-machines");
        if (box && lastDevices && shared.view === "devices" && !machineDetail) box.innerHTML = machineCards(lastDevices);
      } finally {
        if (summaryRequest === req) summaryRequest = null;
      }
    })();
    summaryRequest = req;
    return req;
  }

  // Asked at most every 9 s (each ask ends within SYS_ASK_MS, so they never
  // pile up); a computer that doesn't answer keeps what it said last, and one
  // whose duomu is too old to say anything shows no figures.
  async function pollSysmon(ids) {
    sysmAt = Date.now();
    for (const id of sysm.keys()) if (!ids.includes(id)) sysm.delete(id);
    await Promise.all(ids.map(async (id) => {
      const cur = sysm.get(id) || { samples: [] };
      sysm.set(id, cur);
      try {
        const r = await (0, shared.api)(`/api/sysmon?machine=${encodeURIComponent(id)}&since=${cur.samples.at(-1)?.t || 0}`, { signal: AbortSignal.timeout(SYS_ASK_MS) });
        const end = r.samples.at(-1)?.t || cur.samples.at(-1)?.t || 0;
        cur.samples = [...cur.samples, ...r.samples].filter((p) => p.t > end - SYS_SPAN);
        cur.r = r;
        cur.failed = false;
        cur.settled = true;
      } catch (err) {
        cur.failed = true;
        cur.settled = true;
        if (err.name !== "TimeoutError") cur.r = null;
      }
    }));
    const box = (0, shared.$)("#dev-machines");
    if (box && lastDevices && shared.view === "devices") box.innerHTML = machineCards(lastDevices);
    else if (machineDetail?.tab === "disk") (0, shared.drawFleetUp)();
  }

  function metricsSkeletonHTML() {
    const skelCell = (label) => `<div class="mc-cell"><div class="mc-l"><span>${label}</span></div>
      <div class="mc-v"><span class="skel-line mc-skel-v"></span></div>
      <div class="mc-d"><span class="skel-line short mc-skel-d"></span></div>
      <div class="mc-spark mc-spark-skel"></div></div>`;
    return `<div class="mc-grid mc-grid-skel" aria-hidden="true">
      ${skelCell("CPU")}
      ${skelCell(globalThis.DuomuI18n?.t("mc.mem") ?? "内存")}
      ${skelCell(globalThis.DuomuI18n?.t("mc.net") ?? "网络")}
      ${skelCell("Token")}
    </div>
    <div class="mc-disk mc-disk-skel" aria-hidden="true">
      <span class="mc-l">${globalThis.DuomuI18n?.t("mc.disk") ?? "磁盘"}</span>
      <span class="mc-bar"></span>
      <span class="skel-line short mc-skel-dv"></span>
    </div>`;
  }

  function metricsEmptyHTML(failed) {
    const note = failed
      ? (globalThis.DuomuI18n?.t("mc.loadFail") ?? "暂时无法读取监控")
      : (globalThis.DuomuI18n?.t("mc.noRecord") ?? "暂无监控数据");
    const cell = (label) => `<div class="mc-cell"><div class="mc-l"><span>${label}</span></div>
      <div class="mc-v muted">—</div>
      <div class="mc-d">${note}</div>
      <div class="mc-wait"></div></div>`;
    return `<div class="mc-grid mc-grid-empty">
      ${cell("CPU")}
      ${cell(globalThis.DuomuI18n?.t("mc.mem") ?? "内存")}
      ${cell(globalThis.DuomuI18n?.t("mc.net") ?? "网络")}
      ${cell("Token")}
    </div>
    <div class="mc-disk mc-disk-empty">
      <span class="mc-l">${globalThis.DuomuI18n?.t("mc.disk") ?? "磁盘"}</span>
      <span class="mc-bar"></span>
      <span class="muted">—</span>
    </div>`;
  }

  // Drawn again only when a new sample or minute of tokens came.
  function metricsHTML(m) {
    const st = sysm.get(m.id), r = st?.r;
    if (!r || !st.samples.length) {
      if (!m.online) return "";
      return st?.settled ? metricsEmptyHTML(!!st.failed) : metricsSkeletonHTML();
    }
    const key = `${globalThis.DuomuI18n?.getLang?.() || "zh"}:${m.online ? 1 : 0}:${st.samples.at(-1)?.t}:${r.tokens?.minute}:${r.tokens?.today}`;
    if (st.key !== key) st.key = key, st.html = drawMetrics(m, st, r);
    return st.html;
  }
  function drawMetrics(m, st, r) {
    const id = m.id;
    const pts = st.samples, last = pts.at(-1) || {}, end = last.t || Date.now() / 1000, every = r.every || 10;
    const mem = last.mem_total ? (last.mem_used / last.mem_total) * 100 : null;
    const disk = last.disk_total ? (last.disk_used / last.disk_total) * 100 : null;
    const memPct = (p) => (p.mem_total ? (p.mem_used / p.mem_total) * 100 : null);
    const tk = r.tokens || null;
    const tokPts = (tk?.recent || []).map((v, i, a) => ({ t: (tk.minute || end) - (a.length - 1 - i) * 60, v }));
    const tokEmpty = !m.online ? (globalThis.DuomuI18n?.t("mc.noRecord") ?? "无记录") : undefined;
    const preTag = !m.online ? `<span class="mc-l-tag">${globalThis.DuomuI18n?.t("mc.preDeathTag") ?? "断联前"}</span>` : "";
    const cell = (label, value, detail, chart, cls = "", tag = "") => `<div class="mc-cell"><div class="mc-l${tag ? " mc-l-row" : ""}"><span>${label}</span>${tag}</div>
      <div class="mc-v ${cls}">${value}</div><div class="mc-d">${detail}</div>${chart}</div>`;
    const disks = (r.disks || []).map((d) => `${d.mount} ${ofText(d.used, d.total)}`).join("\n");
    const openMonLabel = globalThis.DuomuI18n?.t("mc.openMonitorAria", { name: m.name }) ?? `打开 ${m.name} 监控详情`;
    const tokDetail = tk ? (globalThis.DuomuI18n?.t("mc.tokToday", { n: tokText(tk.today || 0) }) ?? `今天 ${tokText(tk.today || 0)}`) : (m.online ? "" : (globalThis.DuomuI18n?.t("mc.noRecord") ?? "无记录"));
    return `<button type="button" class="mc-grid mc-grid-btn" data-machine-detail="${(0, shared.esc)(id)}" data-machine-open-tab="monitor" aria-label="${(0, shared.esc)(openMonLabel)}">
      ${cell("CPU", pctText(last.cpu), last.load == null ? "" : (globalThis.DuomuI18n?.t("mc.load", { val: num(last.load, 2) }) ?? ("负载 " + num(last.load, 2))), spark(pts, [{ color: "var(--c-cpu)", read: (p) => p.cpu }], 100, end, every), level(last.cpu, 75, 90), preTag)}
      ${cell(globalThis.DuomuI18n?.t("mc.mem") ?? "内存", pctText(mem), ofText(last.mem_used, last.mem_total), spark(pts, [{ color: "var(--c-mem)", read: memPct }], 100, end, every), level(mem, 85, 92), preTag)}
      ${cell(globalThis.DuomuI18n?.t("mc.net") ?? "网络", `<span class="c-rx">↓</span> ${rateText(last.rx)}`, `<span class="c-tx">↑</span> ${rateText(last.tx)}`,
        spark(pts, [{ color: "var(--c-rx)", read: (p) => p.rx }, { color: "var(--c-tx)", read: (p) => p.tx }], 1, end, every))}
      ${cell("Token", tk ? (globalThis.DuomuI18n?.t("mc.tokPerMin", { n: tokText(tk.per_minute || 0) }) ?? `${tokText(tk.per_minute || 0)}/分`) : "—", tokDetail, spark(tokPts, [{ color: "var(--c-cpu)", read: (p) => p.v }], 1, (tk?.minute || end) + 60, 60, tokEmpty), "", tokPts.length ? preTag : "")}
    </button>
    ${disk == null ? "" : `<button type="button" class="mc-disk" data-machine-detail="${(0, shared.esc)(id)}" data-machine-open-tab="disk" title="${(0, shared.esc)(disks)}"><span class="mc-l">${globalThis.DuomuI18n?.t("mc.disk") ?? "磁盘"}</span>
      <span class="mc-bar"><i class="${level(disk, 80, 90)}" style="width:${disk.toFixed(1)}%"></i></span>
      <span class="mc-dv ${level(disk, 80, 90)}">${pctText(disk)}</span><span class="mc-d">${ofText(last.disk_used, last.disk_total)}</span>
      <span class="mc-disk-link">${globalThis.DuomuI18n?.t("mc.diskUsage") ?? "去向"}${(0, shared.ico)("chevron-right")}</span></button>`}`;
  }

  // What a computer is and has: the details under its card.
  function detailsHTML(m, latest) {
    const r = sysm.get(m.id)?.r, sys = r?.system || {}, ver = r?.versions || {};
    const row = (k, v) => v ? `<div class="mc-kv"><span>${k}</span><span>${v}</span></div>` : "";
    const up = sys.boot ? Math.floor((Date.now() / 1000 - sys.boot) / 86400) : null;
    const agents = shared.AGENT_KINDS.map(([k, label]) => !Array.isArray(m.agents) ? "" : m.agents.includes(k)
      ? `<span>${(0, shared.esc)(label)} ${(0, shared.esc)(ver[k] || "")}</span>` : `<span class="tag attn" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("mc.missingAgentTitle", { cmd: k }) ?? `找不到 ${k} 命令：装一个，再重连这台电脑`)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("mc.missingAgent", { label }) ?? `没装 ${label}`)}</span>`).join("");
    const cmd = shared.INSTALL + (m.hub ? " hub" : " node");
    return `<div class="mc-more">
      ${row(globalThis.DuomuI18n?.t("mc.sys") ?? "系统", (0, shared.esc)([sys.os || m.os, sys.kernel].filter(Boolean).join(" · ")))}
      ${row(globalThis.DuomuI18n?.t("mc.model") ?? "型号", (0, shared.esc)(sys.model || ""))}
      ${row("CPU", (0, shared.esc)([sys.cpu, (sys.cores || m.cores) ? (globalThis.DuomuI18n?.t("mc.cores", { n: sys.cores || m.cores }) ?? ((sys.cores || m.cores) + " 核")) : ""].filter(Boolean).join(" · ")))}
      ${row(globalThis.DuomuI18n?.t("mc.concurrency") ?? "并发上限", m.workers_limit > 0 ? (0, shared.esc)(m.workers_limit_custom ? (globalThis.DuomuI18n?.t("mc.concurrencyCustom", { running: m.workers_running || 0, limit: m.workers_limit }) ?? `运行中 ${m.workers_running || 0}/${m.workers_limit}（已自定义上限）`) : (globalThis.DuomuI18n?.t("mc.concurrencyAuto", { running: m.workers_running || 0, limit: m.workers_limit }) ?? `运行中 ${m.workers_running || 0}/${m.workers_limit}（默认按 2× CPU 核心数）`)) : "")}
      ${row(globalThis.DuomuI18n?.t("mc.guard") ?? "资源防护", m.online && m.guard && m.guard !== "ok" ? (0, shared.esc)(m.guard_reason || (m.guard === "critical" ? (globalThis.DuomuI18n?.t("mc.guardCrit") ?? "已熔断") : (globalThis.DuomuI18n?.t("mc.guardWarn") ?? "资源预警"))) : "")}
      ${row(globalThis.DuomuI18n?.t("mc.boot") ?? "开机", up == null ? "" : (globalThis.DuomuI18n?.t("mc.uptime", { time: (0, shared.when)(sys.boot * 1000), days: up }) ?? `${(0, shared.when)(sys.boot * 1000)}（已运行 ${up} 天）`))}
      ${row(globalThis.DuomuI18n?.t("mc.disk") ?? "磁盘", [...(r?.disks || []).map((d) => `<span class="mono">${(0, shared.esc)(d.mount)}</span> ${ofText(d.used, d.total)}`),
        `<button type="button" class="mc-disk-link" data-machine-detail="${(0, shared.esc)(m.id)}" data-machine-open-tab="disk">${globalThis.DuomuI18n?.t("mc.diskUsageFull") ?? "磁盘去向"}${(0, shared.ico)("chevron-right")}</button>`].join("<br>"))}
      ${row("Agent", `<span class="mc-tags">${agents}</span>`)}
      ${row("herdr", m.online ? (0, shared.esc)(ver.herdr || (globalThis.DuomuI18n?.t("mc.herdrMissing") ?? "没检测到")) : "")}
      ${row("Duomu", `<span class="mc-tags">${(0, shared.verTag)(m.version, latest, cmd)}</span>`)}
      ${row(globalThis.DuomuI18n?.t("mc.dir") ?? "目录", m.home ? `<span class="mono">${(0, shared.esc)((0, shared.tilde)(m.home))}</span>` : "")}
      ${(0, shared.updateRow)(m.version, latest, cmd, m.hub ? (globalThis.DuomuI18n?.t("mc.hubArgsNote") ?? "装 hub 时加过 --url 等参数的话照样带上") : "", m.id, m.name)}
      ${m.hub ? "" : `<div class="mc-acts"><button class="btn small danger" data-del-dev="${(0, shared.esc)(m.id)}" data-name="${(0, shared.esc)(m.name)}">${globalThis.DuomuI18n?.t("mc.removeMachine") ?? "移除这台电脑"}</button></div>`}
    </div>`;
  }

  function machineCard(m, latest) {
    const st = sysm.get(m.id), r = st?.r, sys = r?.system || {}, ver = r?.versions || {};
    const sub = [sys.os || m.os, sys.cpu].filter(Boolean).join(" · ");
    const mine = shared.state.agents.filter((a) => (a.machine || "") === m.id && !(0, shared.isLocalRouter)(a));
    const busy = mine.filter((a) => (shared.RANK[a.status] ?? 3) <= 1).length;
    const busyText = busy ? (globalThis.DuomuI18n?.t("mc.agentBusy", { n: busy }) ?? `，${busy} 个在工作`) : "";
    const agentTitle = mine.length ? (globalThis.DuomuI18n?.t("mc.agentCount", { n: mine.length, busy: busyText }) ?? `${mine.length} 个 Agent${busyText}`) : (globalThis.DuomuI18n?.t("mc.noAgents") ?? "没有 Agent");
    const said = !m.online ? (globalThis.DuomuI18n?.t("mc.offlineLast", { time: (0, shared.when)(m.last_seen) }) ?? `离线 · 上次 ${(0, shared.when)(m.last_seen)}`) : agentTitle;
    const quota = m.online && m.workers_limit > 0 ? (globalThis.DuomuI18n?.t("mc.workersQuota", { running: m.workers_running || 0, limit: m.workers_limit }) ?? `运行中 ${m.workers_running || 0}/${m.workers_limit}`) : "";
    const guardTag = !m.online ? "" : m.guard === "critical" ? `<span class="tag bad" title="${(0, shared.esc)(m.guard_reason || "")}">${globalThis.DuomuI18n?.t("mc.guardCrit") ?? "已熔断"}</span>` : m.guard === "warning" ? `<span class="tag attn" title="${(0, shared.esc)(m.guard_reason || "")}">${globalThis.DuomuI18n?.t("mc.guardWarn") ?? "资源预警"}</span>` : "";
    const shown = [...shared.AGENT_KINDS.map(([k]) => k), "herdr"].filter((k) => ver[k]).map((k) => `${k} ${ver[k]}`);
    const open = mcOpen.has(m.id);
    const bbTag = !m.online && st?.blackboxCount > 0 ? `<span class="tag bad">${globalThis.DuomuI18n?.t("mc.preDeathTop5") ?? "死前 Top 5 已留存"}</span>` : "";
    const badge = shared.connBadgeInfo ? shared.connBadgeInfo(m) : { cls: "", text: m.online ? (globalThis.DuomuI18n?.t("dev.online") ?? "在线") : (globalThis.DuomuI18n?.t("dev.offline") ?? "离线") };
    const isTransit = badge.cls === "is-restarting" || badge.cls === "is-reconnecting";
    return `<section class="mc ${m.online || isTransit ? "" : "off"}">
      <header class="mc-h"><span class="mc-ic">${MACHINE_ICON}</span><div class="mc-t">
        <div class="mc-n"><b>${(0, shared.esc)(m.name)}</b>${m.hub ? '<span class="tag">hub</span>' : ""}<span class="mc-on${badge.cls ? " " + badge.cls : ""}"><i></i>${(0, shared.esc)(badge.text)}</span>${guardTag}${bbTag}${(0, shared.isOld)(m.version, latest) ? `<span class="tag attn">${globalThis.DuomuI18n?.t("mc.updatable") ?? "可更新"}</span>` : ""}</div>
        <p class="mc-sub" title="${(0, shared.esc)(sub)}">${(0, shared.esc)(sub)}</p></div></header>
      ${metricsHTML(m)}
      ${open ? detailsHTML(m, latest) : ""}
      <footer class="mc-f"><span class="mc-stat"><span>${said}</span>${quota ? `<span class="mc-quota">${quota}</span>` : ""}</span><span class="mc-ver" title="${(0, shared.esc)(shown.join(" · "))}">${shown.map((v) => `<span>${(0, shared.esc)(v)}</span>`).join("")}</span>
        <button type="button" class="mc-open-mon" data-machine-detail="${(0, shared.esc)(m.id)}" data-machine-open-tab="monitor">${(0, shared.ico)("cpu")}${globalThis.DuomuI18n?.t("mc.monitor") ?? "监控"}</button>
        <button type="button" class="mc-diag" data-machine-detail="${(0, shared.esc)(m.id)}" data-machine-open-tab="diag">${(0, shared.ico)("list-checks")}${globalThis.DuomuI18n?.t("mc.diag") ?? "自检"}</button>
        <button type="button" class="mc-tg" data-mc="${(0, shared.esc)(m.id)}" aria-expanded="${open}">${open ? (globalThis.DuomuI18n?.t("mc.collapse") ?? "收起") : (globalThis.DuomuI18n?.t("mc.details") ?? "详情")}<svg viewBox="0 0 24 24"><path d="M9 6l6 6-6 6"/></svg></button></footer>
    </section>`;
  }

  const machineList = (r) => duomuMachines.order([...r.devices.filter((d) => d.kind === "machine"),
    { id: "", name: r.hub.name, hub: true, online: true, conn_state: r.hub.conn_state, version: r.hub.version, agents: r.hub.agents, home: r.hub.home,
      cores: r.hub.cores, workers_running: r.hub.workers_running, workers_limit: r.hub.workers_limit,
      workers_limit_custom: r.hub.workers_limit_custom, guard: r.hub.guard, guard_reason: r.hub.guard_reason }], (m) => m.hub);
  function machineCards(r) {
    for (const id of mcOpen) if (id && !r.devices.some((d) => d.id === id)) mcOpen.delete(id);
    return machineList(r).map((m) => machineCard(m, r.latest)).join("");
  }

  // The same detail shell hosts the disk and diagnostics tabs.
  let machineDetail = null;
  const diagnosticStates = new Map();
  function machineDetailHTML(r) {
    const m = machineList(r).find((m) => m.id === machineDetail?.id);
    if (!m) return "";
    const st = sysm.get(m.id), sys = st?.r?.system || {}, sample = st?.samples.at(-1);
    const sub = [sys.os || m.os, sys.cpu, sample?.mem_total && (globalThis.DuomuI18n?.t("mc.memSub", { size: diskSize(sample.mem_total) }) ?? (diskSize(sample.mem_total) + " 内存"))].filter(Boolean).join(" · ");
    const tab = machineDetail.tab, ds = diagnosticStates.get(m.id);
    const tabs = [
      ["monitor", globalThis.DuomuI18n?.t("mc.monitor") ?? "监控"],
      ["disk", globalThis.DuomuI18n?.t("mc.disk") ?? "磁盘"],
      ["diag", globalThis.DuomuI18n?.t("mc.diag") ?? "自检"],
    ].map(([key, label]) =>
      `<button type="button" role="tab" id="mx-tab-${key}" aria-controls="mx-body" class="${key === tab ? "on" : ""}" aria-selected="${key === tab}" data-machine-tab="${key}">${label}</button>`).join("");
    const badge = shared.connBadgeInfo ? shared.connBadgeInfo(m) : { cls: "", text: m.online ? (globalThis.DuomuI18n?.t("dev.online") ?? "在线") : (globalThis.DuomuI18n?.t("dev.offline") ?? "离线") };
    const isTransit = badge.cls === "is-restarting" || badge.cls === "is-reconnecting";
    return `<section id="mx" class="mx ${m.online || isTransit ? "" : "off"}">
      <div class="mx-top"><button type="button" class="mx-back" data-machine-back>${(0, shared.ico)("chevron-left")}${globalThis.DuomuI18n?.t("mc.allMachines") ?? "全部电脑"}</button></div>
      <header class="mx-head"><span class="mc-ic">${(0, shared.ico)("laptop")}</span><div class="mx-t">
        <div class="mx-n"><b>${(0, shared.esc)(m.name)}</b>${m.hub ? '<span class="tag">hub</span>' : ""}<span class="mc-on${badge.cls ? " " + badge.cls : ""}"><i></i>${(0, shared.esc)(badge.text)}</span></div>
        <p class="mx-sub">${(0, shared.esc)(sub)}</p></div><div class="seg mx-seg" role="tablist" aria-label="${globalThis.DuomuI18n?.t("mc.thisMachine") ?? "这台电脑"}">${tabs}</div></header>
      <div id="mx-body" data-machine-panel="${tab}" role="tabpanel" aria-labelledby="mx-tab-${tab}">${tab === "disk" || tab === "monitor"
        ? ""
        : duomuDiagnostics.render(m, { ...ds, old: m.diagnostics === false || ds?.oldVersion === m.version && ds?.old }, { esc:shared.esc, bytesText, updateCmd: shared.INSTALL + (m.hub ? " hub" : " node") })}</div></section>`;
  }

  const DEVICES_FOCUS_ATTRS = ["#id", "data-fk", "data-machine-tab", "data-diag-act", "data-diag-check", "data-mc", "data-copy"];

  function drawDevicesBody(body, html, r) {
    const changed = body._html !== html;
    if (changed) {
      const restore = globalThis.duomuViewState?.captureViewState(body, { focusAttrs: DEVICES_FOCUS_ATTRS });
      body.innerHTML = body._html = html;
      restore?.();
    }
    const diskPanel = body.querySelector('[data-machine-panel="disk"]');
    if (diskPanel) {
      const machine = machineList(r).find((m) => m.id === machineDetail.id);
      machineDisk.attach(diskPanel, machine, sysm.get(machine.id)?.samples.at(-1));
    } else machineDisk.detach();
    const monPanel = body.querySelector('[data-machine-panel="monitor"]');
    if (monPanel) {
      const machine = machineList(r).find((m) => m.id === machineDetail.id);
      machineMonitor.attach(monPanel, machine);
    } else machineMonitor.detach();
    const stPage = body.querySelector(".st-page");
    if (stPage && (changed || !stPage._statsBound)) shared.bindStatsContainer?.(body);
  }

  const diagnosticsURL = (id) => "/api/diagnostics?" + new URLSearchParams({ machine: id });
  function openMachineDetail(id, tab = "diag", fromHistory = false) {
    const body = (0, shared.$)("#devices-body");
    if (!fromHistory) (0, shared.layerStep)({ machine: { id, tab } });
    machineDetail = { id, tab, scrollTop: body.scrollTop };
    (0, shared.markProgrammaticScroll)();
    body.scrollTop = 0;
    return selectMachineTab(tab);
  }

  function syncMachineDetail(snapshot) {
    if (snapshot) {
      if (machineDetail?.id !== snapshot.id) void openMachineDetail(snapshot.id, snapshot.tab, true);
      else if (machineDetail.tab !== snapshot.tab) void selectMachineTab(snapshot.tab);
    } else if (machineDetail) {
      const { scrollTop } = machineDetail;
      machineDetail = null;
      (0, shared.drawFleetUp)();
      (0, shared.$)("#devices-body").scrollTop = scrollTop;
    }
  }

  async function selectMachineTab(tab) {
    machineDetail.tab = tab;
    if (history.state?.machine && history.state.machine.tab !== tab) {
      history.replaceState({ ...history.state, machine: { id: machineDetail.id, tab } }, "");
    }
    if (tab === "disk" || tab === "monitor") {
      (0, shared.drawFleetUp)();
      document.getElementById(`mx-tab-${tab}`)?.focus?.({ preventScroll: true });
      return;
    }
    const { id } = machineDetail;
    let ds = diagnosticStates.get(id);
    if (!ds) {
      ds = { open: new Set(), partial: [], loading: true };
      diagnosticStates.set(id, ds);
    } else if (ds.run || ds.loading) {
      (0, shared.drawFleetUp)();
      document.getElementById(`mx-tab-${tab}`)?.focus?.({ preventScroll: true });
      return;
    } else {
      ds.loading = true;
      ds.report = null;
    }
    (0, shared.drawFleetUp)();
    document.getElementById(`mx-tab-${tab}`)?.focus?.({ preventScroll: true });
    try { ds.report = await (0, shared.api)(diagnosticsURL(id)); }
    catch (err) { (0, shared.toast)(err.message, "attn"); }
    finally { ds.loading = false; (0, shared.drawFleetUp)(); }
  }

  function expandDiagnostic(id, force = false) {
    const { open } = diagnosticStates.get(machineDetail.id);
    const row = (0, shared.$)(`[data-diag-check="${id}"]`);
    if (!row || row.disabled) return;
    const expanded = force || !open.has(id);
    if (expanded) open.add(id);
    else open.delete(id);
    row.setAttribute("aria-expanded", expanded);
    (0, shared.$)(`#dg-${id}`).hidden = !expanded;
    if (force) { row.focus({ preventScroll: true }); row.scrollIntoView({ block: "nearest" }); }
  }

  async function runMachineDiagnostics() {
    const id = machineDetail.id, ds = diagnosticStates.get(id);
    if (ds.run || ds.loading) return;
    const m = machineList(lastDevices).find((m) => m.id === id);
    if (!m?.online) return;
    ds.run = new AbortController();
    ds.partial = [];
    const { signal } = ds.run;
    (0, shared.drawFleetUp)();
    try {
      ds.report = await (0, shared.api)(diagnosticsURL(id), {
        method: "POST", signal, incomplete: globalThis.DuomuI18n?.t("mc.diagIncomplete") ?? "自检没有测完，请重试",
        progress(c) { ds.partial.push(c); (0, shared.drawFleetUp)(); },
      });
      ds.old = false;
    } catch (err) {
      if (err.code === "old_node") { ds.old = true; ds.oldVersion = m.version; }
      else if (err.code === "offline") await (0, shared.loadDevices)();
      else if (!signal.aborted) (0, shared.toast)(err.message, "attn");
    } finally {
      ds.run = null;
      (0, shared.drawFleetUp)();
    }
  }

  // What each tab shows, from /api/devices (the hubs tab needs none: other
  // hubs are this browser's own list).
  const DEV_VIEW = {
    machines: (r) => machineDetailHTML(r) || `${(0, shared.versionBar)(r)}${(0, shared.fleetUpBar)(r)}${shared.todayTokenShortcutHTML ? (0, shared.todayTokenShortcutHTML)() : ""}<div class="mc-list" id="dev-machines">${machineCards(r)}</div>`,
    connect: (r) => devPairing(r) + devHubs() + devBrowsers(r),
    stats: () => (shared.renderStatsPage ? (0, shared.renderStatsPage)() : ""),
  };
  function devBrowsers(r) {
      const browsers = r.devices.filter((d) => d.kind !== "machine");
      return `
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("smartphone", globalThis.DuomuI18n?.t("dev.browsersTitle") ?? "手机和浏览器")}</div><ul class="rows">
        ${browsers.length ? browsers.map((d) => `<li class="row dev-row">
          <span class="dev-ico">${(0, shared.ico)(/iphone|ipad|android|手机|mobile/i.test(d.name) ? "smartphone" : "monitor")}</span>
          <div><div class="meta"><b>${(0, shared.esc)(d.name)}</b>${d.current ? `<span class="tag">${globalThis.DuomuI18n?.t("dev.current") ?? "当前"}</span>` : ""}<span>${globalThis.DuomuI18n?.t("dev.lastSeen", { time: (0, shared.when)(d.last_seen) }) ?? `最近 ${(0, shared.when)(d.last_seen)}`}</span></div></div>
          <button class="btn small danger" data-del-dev="${(0, shared.esc)(d.id)}" data-name="${(0, shared.esc)(d.name)}">${globalThis.DuomuI18n?.t("dev.delDevOk") ?? "移除"}</button></li>`).join("")
        : `<li class="empty-row with-ico">${(0, shared.ico)("smartphone")}<div>${globalThis.DuomuI18n?.t("dev.noBrowsers") ?? "还没有配对过的手机。用访问令牌登录的浏览器不在这里列出。"}</div></li>`}
      </ul></div>`;
  }
  const devHubs = () => `
      <div class="card"><div class="card-h">${(0, shared.cardTitle)("server", globalThis.DuomuI18n?.t("dev.otherHubs") ?? "其他 hub")}</div><p class="pair-hint">${globalThis.DuomuI18n?.t("dev.otherHubsHint") ?? "别的网络里的 Duomu hub（云电脑、家里的电脑）。和这台 hub 不通也没关系：只要这个浏览器能打开它，它的会话就会出现在侧栏里。"}</p>
        <ul class="rows">${shared.hubs.map((h) => { const on = shared.remote.get(h.key)?.online; return `<li class="row dev-row">
          <span class="dot ${on ? "online" : "offline"}"></span>
          <div><div class="meta"><b>${(0, shared.esc)(h.name)}</b><span>${on ? (globalThis.DuomuI18n?.t("dev.online") ?? "在线") : (globalThis.DuomuI18n?.t("dev.cantReach") ?? "连不上")}</span></div><div class="text mono">${(0, shared.esc)(h.url)}</div></div>
          <button class="btn small danger" data-del-hub="${(0, shared.esc)(h.key)}" data-name="${(0, shared.esc)(h.name)}">${globalThis.DuomuI18n?.t("dev.delDevOk") ?? "移除"}</button></li>`; }).join("")}
        </ul>
        <form id="add-hub" class="hub-add">
          <input name="link" required autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("dev.addHubLinkPh") ?? "粘贴那个 hub「设备 → 连接」里手机的链接")}">
          <input name="name" autocomplete="off" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("dev.addHubNamePh") ?? "叫它什么（可选）")}">
          <button class="btn primary small">${globalThis.DuomuI18n?.t("dev.add") ?? "添加"}</button>
        </form>
        <p class="pair-hint muted">${globalThis.DuomuI18n?.t("dev.hubMinVer") ?? "那个 hub 也要是 v0.2.4 以后的版本。"}</p>
      </div>`;
  function devPairing(r) {
      const addrs = r.addresses || [];
      const selectedAddr = addrs.includes(shared.devAddr) ? shared.devAddr : "";
      const nodeAddr = selectedAddr || addrs[0] || location.origin;
      const phoneAddr = selectedAddr || r.pairing_https_address || nodeAddr;
      const fresh = (k) => shared.pairing[k] && shared.pairing[k].expires - Date.now() > 15000;
      const pb = fresh("browser") ? shared.pairing.browser : null;
      const phoneURL = pb ? `${phoneAddr}/?pair=${pb.code}` : "";
      const pm = fresh("machine") ? shared.pairing.machine : null;
      const nodeCmd = pm ? `duomu node --hub ${nodeAddr} --code ${pm.code}` : "";
      const installCmd = pm ? `${shared.INSTALL} node --hub ${nodeAddr} --code ${pm.code}` : "";
      const addrSel = addrs.length > 1 ? `<label class="addr-pick">${globalThis.DuomuI18n?.t("dev.useAddr") ?? "用这个地址"}<select id="dev-addr" data-pick="compact">${addrs.map((a) => `<option ${a === phoneAddr ? "selected" : ""}>${(0, shared.esc)(a)}</option>`).join("")}</select></label>` : "";
      const copyTitle = globalThis.DuomuI18n?.t("common.copy") ?? "复制";
      return `
      <p class="panel-intro">${globalThis.DuomuI18n?.t("dev.pairIntro") ?? "Duomu 适合放在一台常开的开发机上当 hub：手机、平板和浏览器只连 hub；你的 Mac 等电脑运行 <code>duomu node</code> 主动连上来，hub 就能在上面开 agent、看对话、处理确认。不用开端口，也不需要 SSH。"}</p>

      ${typeof shared.renderHaCardHTML === "function" ? shared.renderHaCardHTML(r) : ""}

      <div class="pair-grid">
        <div class="card pair-card">
          <div class="card-h">${(0, shared.cardTitle)("smartphone", globalThis.DuomuI18n?.t("dev.pairPhone") ?? "连接手机或平板")}</div>
          <div class="qr-wrap">${pb ? `<img class="qr" alt="${globalThis.DuomuI18n?.t("dev.qrAlt") ?? "配对二维码"}" src="demo-qr.png?text=${encodeURIComponent(phoneURL)}">`
            : shared.browserCodeError ? `<button class="btn small" id="retry-browser-code">${globalThis.DuomuI18n?.t("dev.qrRetry") ?? "生成失败，重试"}</button>` : `<span role="status">${globalThis.DuomuI18n?.t("dev.qrLoading") ?? "正在生成二维码…"}</span>`}</div>
          <p class="pair-hint">${globalThis.DuomuI18n?.t("dev.qrHint") ?? "用相机扫一下，在浏览器里打开即可，之后可「添加到主屏幕」。"}${pb ? (globalThis.DuomuI18n?.isEn?.() ? " " : "") + (globalThis.DuomuI18n?.t("dev.validOnce", { left: (0, shared.left)(pb) }) ?? `<b>${(0, shared.left)(pb)}</b> 内有效，只能用一次。`) : ""}</p>
          <div class="code"><span>${(0, shared.esc)(phoneURL)}</span><button class="icon-btn" data-copy="${(0, shared.esc)(phoneURL)}" title="${copyTitle}"${pb ? "" : " disabled"}><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg></button></div>
          ${addrSel}
        </div>

        <div class="card pair-card">
          <div class="card-h">${(0, shared.cardTitle)("laptop", globalThis.DuomuI18n?.t("dev.pairMachine") ?? "连接一台电脑")}</div>
          <p class="pair-hint">${globalThis.DuomuI18n?.t("dev.pairMachineHint") ?? "在要加入的电脑上运行以下命令。脚本会安装 Duomu 发布版并启动后台服务。"}</p>
          ${pm ? `<div class="code big"><span>${(0, shared.esc)(installCmd)}</span><button class="icon-btn" data-copy="${(0, shared.esc)(installCmd)}" title="${copyTitle}"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg></button></div>
               <p class="pair-hint">${globalThis.DuomuI18n?.t("dev.alreadyInstalled") ?? "已经装了 duomu 的话："}</p>
               <div class="code"><span>${(0, shared.esc)(nodeCmd)}</span><button class="icon-btn" data-copy="${(0, shared.esc)(nodeCmd)}" title="${copyTitle}"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg></button></div>
               <p class="pair-hint">${globalThis.DuomuI18n?.t("dev.nodeValidOnce", { left: (0, shared.left)(pm) }) ?? `<b>${(0, shared.left)(pm)}</b> 内有效，只能用一次。之后它会自动重连。`}</p>`
             : `<button class="btn primary small" id="new-node-code">${globalThis.DuomuI18n?.t("dev.genNodeCmd") ?? "生成连接命令"}</button>`}
          <p class="pair-hint muted">${globalThis.DuomuI18n?.t("dev.nodeNetHint") ?? "需要这台电脑能访问上面的地址（同一内网或 VPN）。"}</p>
        </div>
      </div>`;
  }

  const DEVICE_PREVIEW_MS = 30_000;
});
