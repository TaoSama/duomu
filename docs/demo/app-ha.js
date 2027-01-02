duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get haStatus() { return haStatus; },
    get loadHAStatus() { return loadHAStatus; },
    get askHASwitch() { return askHASwitch; },
    get applyHAStatus() { return applyHAStatus; },
    get renderHaCardHTML() { return renderHaCardHTML; },
    get renderHaPopover() { return renderHaPopover; },
    get placeHaPopMenu() { return placeHaPopMenu; },
    get openHaPopover() { return openHaPopover; },
    get closeHaPopover() { return closeHaPopover; },
    get syncHaFooterStatus() { return syncHaFooterStatus; },
    get renderHaTopAlert() { return renderHaTopAlert; },
    get renderHaRecoveryShell() { return renderHaRecoveryShell; },
    get setHaOutageActive() { return setHaOutageActive; },
    get isHaFormActive() { return isHaFormActive; },
    get haMachinesChanged() { return haMachinesChanged; },
    get machineUnseen() { return machineUnseen; },
    get fleetUnseen() { return fleetUnseen; },
    get writeRefused() { return writeRefused; },
    get refusedToast() { return refusedToast; },
  };

  const CACHE_KEY = "duomu.ha.lastSnapshot";
  const t = (key, vars, fallback) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback ?? key;
  const esc = (v) => (0, shared.esc)(v);
  const ico = (name) => (0, shared.ico)(name);

  let haStatus = null;
  let switchRequested = false;
  const preparing = (st) => st?.failover?.state === "preparing" || (switchRequested && st?.sys !== "switching");
  let haFetchInFlight = null;
  let popOpen = false;
  let lastPopTrigger = null;
  const haSheetMQ = typeof matchMedia === "function"
    ? matchMedia("(max-width: 599.98px), (max-height: 500px) and (pointer: coarse)")
    : { matches: false };
  let probingHealth = false;
  let popMenuHTML = ""; // rewritten only on change, so a redraw does not swallow a press
  let verifyingRouter = false;
  let coldSnapping = false;
  const openFolds = new Set(); // user-expanded sections in #ha-connect-card; preserved across refresh
  const dismissedAutoFolds = new Map(); // fold key -> issue signature explicitly collapsed by user
  let outageActive = false;
  let outageSince = 0;
  let outageAttempt = 1;
  let outageTimer = null;
  let outagePromoting = false;
  let outagePromotedURL = "";
  let outagePromoteErr = "";

  const warmForm = {
    open: false,
    mode: "add", // "add" | "edit"
    editId: "",
    name: "",
    url: "",
    probeState: "idle", // "idle" | "probing" | "ok" | "fail"
    probeUrl: "",
    probeMs: 0,
    probeEpoch: 0,
    probeAbort: null,
  };

  function readCachedHA() {
    try {
      const raw = localStorage.getItem(CACHE_KEY);
      return raw ? JSON.parse(raw) : null;
    } catch { return null; }
  }

  function writeCachedHA(st) {
    if (!st) return;
    try {
      localStorage.setItem(CACHE_KEY, JSON.stringify({
        mode: st.mode,
        grace_min: st.grace_min,
        primary: st.primary,
        active_warm_id: st.active_warm_id,
        warm_standbys: st.warm_standbys,
        cold: st.cold,
        cold_recovery: st.cold_recovery,
        outage_promote_token: st.outage_promote_token || "",
        standby_url: st.standby_url || "",
        has_arbiter: !!st.has_arbiter,
      }));
    } catch {}
  }

  function fallbackHAStatus(devResp) {
    const dev = devResp || shared.lastDevices;
    const hubName = dev?.hub?.name || shared.state?.machines?.find((m) => m.local)?.name || "hub";
    const addr = dev?.addresses?.[0] || location.origin;
    const machines = dev?.devices
      ? dev.devices.filter((d) => d.kind === "machine").map((d) => ({
          id: d.id, name: d.name, os: d.os || "", online: !!d.online, latency_ms: 0, free_gb: 0, version: d.version || "",
        }))
      : (shared.state?.machines || []).filter((m) => !m.local).map((m) => ({
          id: m.id, name: m.name, os: m.os || "", online: !!m.online, latency_ms: 0, free_gb: 0, version: m.version || "",
        }));
    return {
      mode: "single",
      sys: "single",
      role: "primary",
      primary: {
        name: hubName,
        url: addr,
        host: hostOfUrl(addr),
        online: true,
        version: dev?.hub?.version || "",
        latest: dev?.latest || "",
      },
      warm_standbys: [],
      active_warm_id: "",
      grace_min: 10,
      lease: { epoch: 1, holder: hubName, holder_id: "primary" },
      failover: { state: "idle" },
      cold: { machine_id: "", schedule: "daily", backup_dir: "~/.duomu-cold-backup", history: {} },
      machines,
      command_template: buildStandbyCmd(addr, ""),
      cold_recovery: { primary_name: hubName, primary_host: hostOfUrl(addr), backup_dir: "~/.duomu-cold-backup" },
    };
  }

  function effectiveStatus(devResp) {
    return haStatus || fallbackHAStatus(devResp);
  }

  function normalizeWarmUrl(raw) {
    const s = String(raw || "").trim();
    if (!s) return null;
    let u;
    try { u = new URL(s); } catch { return null; }
    if (u.protocol !== "http:" && u.protocol !== "https:") return null;
    if (!u.hostname || u.username || u.password) return null;
    const cleanPath = u.pathname.replace(/\/+$/, "");
    const cleanUrl = `${u.protocol}//${u.host}${cleanPath}`;
    return { cleanUrl, host: u.host };
  }

  function hostOfUrl(raw) {
    try { return new URL(String(raw || "").trim()).host || String(raw || ""); }
    catch { return String(raw || ""); }
  }

  function buildStandbyCmd(primaryUrl, advertiseUrl) {
    const p = String(primaryUrl || "").trim() || location.origin;
    const a = normalizeWarmUrl(advertiseUrl)?.cleanUrl || "https://standby.example.com";
    return `duomu --standby --primary ${p} --advertise ${a} --ha-token <HA_PEER_TOKEN>`;
  }

  function formatOS(os) {
    const s = String(os || "");
    if (!s) return "";
    const en = !!globalThis.DuomuI18n?.isEn?.();
    const [sys, arch] = s.split("/");
    const sysLabel = sys === "darwin" ? "macOS" : sys === "linux" ? "Linux" : sys === "windows" ? "Windows" : sys;
    const archLabel = arch === "arm64" ? (sys === "darwin" ? (en ? "Apple Silicon" : "Apple 芯片") : "ARM64")
      : arch === "amd64" ? "x86_64" : (arch || "");
    return archLabel ? `${sysLabel} · ${archLabel}` : sysLabel;
  }

  function formatBytes(n) {
    const v = Number(n) || 0;
    if (v <= 0) return "—";
    if (v >= 1024 * 1024 * 1024) return `${(v / (1024 * 1024 * 1024)).toFixed(1)} GB`;
    if (v >= 1024 * 1024) return `${Math.max(1, Math.round(v / (1024 * 1024)))} MB`;
    return `${Math.max(1, Math.round(v / 1024))} KB`;
  }

  function formatColdWhen(iso, overdue) {
    if (!iso) return t("ha.coldNever");
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return t("ha.coldNever");
    const now = new Date();
    const diffMs = now.getTime() - d.getTime();
    const hm = `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
    let whenStr;
    if (diffMs < 120_000) {
      whenStr = t("ha.coldJustNow");
    } else if (d.toDateString() === now.toDateString()) {
      whenStr = t("ha.coldTodayAt", { hm });
    } else {
      const days = Math.max(1, Math.floor(diffMs / 86_400_000));
      whenStr = t("ha.coldDaysAgoAt", { days, hm });
    }
    return overdue ? whenStr + t("ha.coldOverdueSuffix") : whenStr;
  }

  function isColdOverdue(st) {
    const cold = st?.cold;
    if (!cold?.machine_id || !cold.last_ok_at) return false;
    if (typeof cold.overdue === "boolean") {
      // Also dynamically verify against schedule so local transitions match backend
      const ts = new Date(cold.last_ok_at).getTime();
      if (!Number.isNaN(ts)) {
        const win = cold.schedule === "weekly" ? 7 * 86_400_000 : 86_400_000;
        return Date.now() - ts > win;
      }
      return cold.overdue;
    }
    return false;
  }

  function activeWarmOf(st) {
    if (!st?.active_warm_id) return null;
    return (st.warm_standbys || []).find((w) => w.id === st.active_warm_id) || null;
  }

  function isWarmLocked(st) {
    return preparing(st) || st?.sys === "switching" || st?.sys === "standby" || (st?.lease?.holder_id && st.lease.holder_id !== "primary");
  }

  // A hub that stopped writing has let its computers go. They join the other
  // hub, and this one cannot tell which of them are online there.
  const fleetUnseen = (st = haStatus) => st?.mode === "ha" && st.role === "fenced";
  const machineUnseen = (m) => fleetUnseen() && !(m.hub || m.local || !m.id);
  const onOtherHub = (st) => st?.sys === "standby" && fleetUnseen(st);
  // The hub that took over does not answer this one.
  const otherHubGone = (st) => drillRunning(st) && st.drill.retry_ms > 0;

  // ───────────────────────────── A write this hub refused (code ha_fenced)
  const REFUSED_RAW = "hub is fenced or in standby mode; writes are only accepted on the active primary"; // haLeaseGate
  let refused = null; // { text, url } as last shown
  function describeRefusal({ role, lease }) {
    if (role === "standby") return { text: t("ha.refusedStandby"), url: "" };
    // The refusal may know of a switch that the status read before it was still in.
    const switching = haStatus?.sys === "switching" && haStatus.lease?.epoch === lease?.epoch;
    if (role !== "fenced" || switching || !lease?.holder_id || lease.holder_id === "primary") {
      return { text: t("ha.refusedPaused"), url: "" };
    }
    return { text: t("ha.refusedFenced", { standby: lease.holder }), url: normalizeWarmUrl(lease.holder_url || haStatus?.standby_url)?.cleanUrl || "" };
  }
  function writeRefused(data, here) {
    refused = describeRefusal(data);
    if (here) void loadHAStatus({ force: true });
    return refused.text;
  }
  // Uploads do not go through api(), so their error still has the hub's wording.
  function refusedToast(msg) {
    let text = String(msg ?? "");
    if (text.includes(REFUSED_RAW)) text = text.replace(REFUSED_RAW, writeRefused(haStatus || {}, true));
    if (!refused?.url || !text.includes(refused.text)) return { text };
    const { url } = refused;
    return { text, action: { label: t("ha.btnOpenStandby"), onClick: () => openHub(url) } };
  }
  function openHub(url) { window.open(url, "_blank", "noopener"); }

  function invalidateWarmProbe() {
    if (warmForm.probeAbort) {
      try { warmForm.probeAbort.abort(); } catch {}
      warmForm.probeAbort = null;
    }
    warmForm.probeEpoch += 1;
    warmForm.probeState = "idle";
    warmForm.probeUrl = "";
    warmForm.probeMs = 0;
  }

  function isHaFormActive() {
    return warmForm.open
      || (shared.pickOpen && (shared.pickOpen.id === "ha-warm-select" || shared.pickOpen.id === "ha-cold-select"))
      || !!document.activeElement?.closest?.("#ha-warm-form");
  }

  function isValidHAStatus(data) {
    if (!data || typeof data !== "object" || Array.isArray(data)) return false;
    if (data.error) return false;
    if (data.mode !== "single" && data.mode !== "ha") return false;
    if (data.role !== "primary" && data.role !== "standby" && data.role !== "fenced" && data.role !== "unknown") return false;
    if (!data.primary || typeof data.primary !== "object" || Array.isArray(data.primary)) return false;
    return true;
  }

  async function loadHAStatus(opts = {}) {
    if (haFetchInFlight && !opts.force && !opts.throwOnError) return haFetchInFlight;
    const qs = opts.refresh ? "?refresh=1" : "";
    const req = (0, shared.api)("/api/ha/status" + qs).then((data) => {
      if (!isValidHAStatus(data)) {
        if (opts.throwOnError) {
          const msg = (data && typeof data === "object" && !Array.isArray(data) && typeof data.error === "string" && data.error.trim())
            ? data.error.trim()
            : "";
          throw Object.assign(new Error(msg || "invalid HA status"), msg ? { data } : {});
        }
        return haStatus;
      }
      haStatus = data;
      writeCachedHA(data);
      syncHaUI();
      return data;
    }).catch((err) => {
      if (opts.throwOnError) throw err;
      return haStatus;
    }).finally(() => {
      if (haFetchInFlight === req) haFetchInFlight = null;
    });
    if (!opts.throwOnError) haFetchInFlight = req;
    return req;
  }

  // Computers leaving or joining may be a switch.
  function haMachinesChanged() {
    if (haStatus?.mode === "ha") void loadHAStatus({ force: true });
  }

  function applyHAStatus(next) {
    if (!next) return;
    haStatus = next;
    writeCachedHA(next);
    syncHaUI();
  }

  let footerSys = "", drawnUnseen = false;
  function syncHaUI() {
    // Back to normal the sidebar writes the footer text again, over the one set here.
    if (haStatus?.sys !== footerSys && (haStatus?.sys === "healthy" || haStatus?.sys === "single")) shared.renderSide?.();
    footerSys = haStatus?.sys;
    if (drawnUnseen !== fleetUnseen()) {
      drawnUnseen = fleetUnseen();
      if (shared.view === "devices" && shared.devTab === "machines") void shared.loadDevices?.();
    }
    syncHaFooterStatus();
    renderHaTopAlert();
    if (popOpen) renderHaPopover();
    if (shared.view === "devices" && shared.devTab === "connect" && !isHaFormActive()) {
      rerenderHaCardInPlace();
    }
    if (outageActive) renderHaRecoveryShell();
  }

  function rerenderHaCardInPlace() {
    const existing = (0, shared.$)("#ha-connect-card");
    if (!existing) return;
    const prevFocus = document.activeElement;
    const hadFocus = Boolean(prevFocus && existing.contains?.(prevFocus));
    const prevFold = hadFocus ? prevFocus.dataset?.haFold : "";
    const prevId = hadFocus ? prevFocus.id : "";
    const html = renderHaCardHTML(shared.lastDevices);
    const tpl = document.createElement("template");
    tpl.innerHTML = html.trim();
    const next = tpl.content.firstElementChild;
    if (!next) return;
    existing.replaceWith(next);
    next.querySelectorAll("select").forEach((s) => shared.enhance?.(s));
    if (hadFocus) {
      const restore = (prevFold && next.querySelector?.(`[data-ha-fold="${prevFold}"]`))
        || (prevId && next.querySelector?.(`#${prevId}`));
      if (restore && !restore.disabled) {
        try { restore.focus({ preventScroll: true }); } catch {}
      }
    }
  }

  // ───────────────────────────── Devices → Connect Hub & Failover Card
  // A switch that failed without a confirmation which hub may take writes,
  // or a local load/config/auto-failover gate keeping writes disabled.
  const hasHaAlert = (st) => Boolean(st?.boot_load_error || st?.config_lost || st?.role === "unknown" || st?.auto_wait_reason);
  const isUnfinished = (st) => (st?.sys === "switching" && st?.failover?.state === "uncertain") || hasHaAlert(st);
  const primaryStarts = (st) => st.failover?.action === "failback" && !isUnfinished(st);
  function haAlertTitle(st) {
    if (st?.boot_load_error) return t("ha.alertBootLoadTitle");
    if (st?.config_lost || st?.role === "unknown") return t("ha.waitTitle");
    if (st?.auto_wait_reason) return t("ha.alertAutoWaitTitle");
    return t("ha.unfinishedTitle");
  }
  function haAlertText(st) {
    if (st?.boot_load_error) return t("ha.alertBootLoad");
    if (st?.config_lost || st?.role === "unknown") return t("ha.waitConfig");
    if (st?.auto_wait_reason) return t("ha.alertAutoWait");
    return "";
  }
  function localizeHaError(st, raw) {
    const s = String(raw || "").trim();
    if (!s) return "";
    const low = s.toLowerCase();
    if (st?.boot_load_error || low.includes("database failed to load") || low.includes("installed database") || low.includes("database closed during snapshot swap")) {
      return t("ha.alertBootLoad");
    }
    if (low.includes("standby instance changed") || low.includes("standby identity changed")) {
      return t("ha.errPeerIdentityChanged");
    }
    if (low.includes("lacks persistent instance identity") || low.includes("lacks peer instance identity")) {
      return t("ha.errPeerMissingIdentity");
    }
    if (low.includes("cannot prove its ha role") || low.includes("local switch record is missing or unreadable")) {
      return t("ha.errPeerRecordLost");
    }
    if (low.includes("promote was already sent") || low.includes("cannot prove it was not rolled back") || low.includes("promotion outcome unknown")) {
      return t("ha.errPromoteUncertain");
    }
    if (low.includes("may have promoted") || low.includes("later stepped down")) {
      return t("ha.errPeerSteppedDown");
    }
    if (low.includes("does not fit what is known here") || low.includes("stale epoch") || low.includes("confirmed epoch") || low.includes("settled_op=") || low.includes("does not match failback handover") || low.includes("is already primary at epoch")) {
      return t("ha.errPeerStateMismatch");
    }
    if (st?.config_lost || low.includes("ha_local_state.json") || low.includes("record of the standby is missing")) {
      return t("ha.waitConfig");
    }
    if (st?.auto_wait_reason || low.includes("auto-promote")) {
      return t("ha.alertAutoWait");
    }
    if (low.includes("unfinished failover transition")) {
      return t("ha.errUnfinishedTransition");
    }
    if (low.includes("failover outcome uncertain") || low.includes("primary remains fenced")) {
      return t("ha.errPromoteUncertain");
    }
    if (
      /https?:\/\//i.test(s) ||
      /\b(post|put|get|head|delete)\s+"[^"]+"/i.test(s) ||
      /\b(eof|unexpected eof|connection refused|connection reset|broken pipe|context deadline exceeded|i\/o timeout|no such host|network is unreachable|dial tcp|tls:|returned http 5\d\d|peer .* returned http)\b/i.test(low)
    ) {
      return t("ha.errPeerUnreachable");
    }
    if (st?.failover?.standby_role === "unknown" || st?.role === "unknown") {
      return t("ha.errPeerStateMismatch");
    }
    return s
      .replace(/\s*\(op\s+[a-z0-9_-]+\)/gi, "")
      .replace(/\s*\("[^"]*"\s*!=\s*"[^"]*"\)/g, "")
      .replace(/\b[0-9a-f]{16,}\b/gi, "")
      .replace(/\s{2,}/g, " ")
      .trim();
  }
  function unfinishedText(st) {
    const alert = haAlertText(st);
    if (alert) return alert;
    const names = { primary: st.primary?.name || "hub", standby: activeWarmOf(st)?.name || "standby" };
    const role = st.failover?.standby_role;
    const state = role === "standby" ? t("ha.unfinishedBothStopped", names)
      : role === "primary" ? t("ha.unfinishedStandbyWrites", names)
      : t("ha.unfinishedUnknown", names);
    return t("ha.unfinishedHint", { state });
  }
  const unfinishedActs = (st) => (st.failover?.actions || []).map((action) =>
    action === "failback" ? ["ask-failback", t("ha.btnBackPrimary")] : ["ask-switch", t("ha.btnSwitchAgain")]);
  // Why the primary does not take writes since its restart.
  function bootWaitText(st) {
    const { reason, standby, owner } = st.boot_wait;
    const key = { old: "ha.waitOld", owned: "ha.waitOwned", refused: "ha.waitRefused", config: "ha.waitConfig", unknown: "ha.waitConfig" }[reason] || "ha.waitUnreachable";
    return t(key, { standby: standby || "standby", owner });
  }
  const actButton = ([act, label]) => `<button type="button" class="btn small" data-ha-act="${act}">${esc(label)}</button>`;
  // What the row of the standby says about it during a switch.
  function switchingStandbyText(st) {
    if (isUnfinished(st)) {
      const role = st.failover?.standby_role;
      return role === "standby" ? t("ha.statusFenced") : role === "primary" ? t("ha.roleActive") : t("ha.statusUnknown");
    }
    return st.failover?.action === "failback" ? t("ha.statusFenced") : t("ha.pillSwitching", { n: st.failover?.step || 1 });
  }

  // The database is on its way to the other hub, and nothing has stopped yet.
  const isCopying = (st) => preparing(st) && st.sys !== "switching";
  const drillRunning = (st) => !!shared.drillRunning?.(st);
  // No other switch can start.
  const switchUnderWay = (st) => drillRunning(st) || isCopying(st);
  function renderStepsHTML(st, acts = "") {
    const drill = shared.drillHTML?.(st, acts);
    if (drill) return drill;
    if (st.sys !== "switching" && !isCopying(st) && !hasHaAlert(st)) return "";
    const fo = st.failover || {};
    if (isUnfinished(st)) {
      const mainLine = unfinishedText(st);
      const extra = hasHaAlert(st) ? "" : localizeHaError(st, fo.error);
      const lines = [mainLine, extra && extra !== mainLine ? extra : ""].filter(Boolean);
      return `<div class="ha-steps">${lines
        .map((line) => `<div class="ha-step">${ico("triangle-alert")}<span>${esc(line)}</span></div>`).join("")}</div>`;
    }
    const step = isCopying(st) ? 1 : fo.step || 1;
    const online = (st.machines || []).filter((m) => m.online).length;
    const shownNodes = step >= 4 ? (fo.reconnected_nodes ?? online) : 0;
    const items = [
      isCopying(st) ? t("haStep.copying") : t("haStep.1", { from: fo.from_name || st.primary?.name || "hub" }),
      t("haStep.2"),
      t("haStep.3", { to: fo.to_name || activeWarmOf(st)?.name || "standby" }),
      t("haStep.4", { n: shownNodes, online }),
    ];
    return `<div class="ha-steps">${items.map((label, idx) => {
      const n = idx + 1;
      const cls = n < step ? "done" : n === step ? "active" : "pending";
      const ic = cls === "done" ? ico("check") : cls === "active" ? ico("loader-circle") : ico("circle");
      return `<div class="ha-step ${cls}">${ic}<span>${esc(label)}</span></div>`;
    }).join("")}</div>`;
  }

  function renderWarmFormHTML(st) {
    if (!warmForm.open) return "";
    const isEdit = warmForm.mode === "edit";
    const locked = isEdit && isWarmLocked(st) && warmForm.editId === st.active_warm_id;
    const cmd = buildStandbyCmd(st.primary?.url, warmForm.url);
    const curParsed = normalizeWarmUrl(warmForm.url)?.cleanUrl || "";
    const probeMatches = Boolean(curParsed && curParsed === warmForm.probeUrl);
    let probeTag = "";
    if (probeMatches && warmForm.probeState === "ok") {
      probeTag = `<span class="ha-kv ok" id="warm-probe-res">${esc(t("ha.warmProbeOk", { ms: warmForm.probeMs }))}</span>`;
    } else if (probeMatches && warmForm.probeState === "fail") {
      probeTag = `<span class="ha-kv bad" id="warm-probe-res">${esc(t("ha.warmProbeFail"))}</span>`;
    }
    const copyTitle = t("common.copy");
    const standbyName = activeWarmOf(st)?.name || warmForm.name || "";
    return `
      <div class="ha-form" id="ha-warm-form">
        <div class="ha-form-head">
          <b>${esc(isEdit ? t("ha.warmEditTitle", { name: warmForm.name || standbyName }) : t("ha.warmAddTitle"))}</b>
          ${probeTag}
        </div>
        <div class="ha-form-grid">
          <label>
            <span>${esc(t("ha.warmNameLabel"))}</span>
            <input type="text" id="warm-form-name" name="warmName" value="${esc(warmForm.name)}" placeholder="${esc(t("ha.warmNamePh"))}" autocomplete="off" ${locked ? "disabled" : ""}>
          </label>
          <label>
            <span>${esc(t("ha.warmUrlLabel"))}</span>
            <input type="url" id="warm-form-url" name="warmUrl" value="${esc(warmForm.url)}" placeholder="${esc(t("ha.warmUrlPh"))}" autocomplete="off" spellcheck="false" ${locked ? "disabled" : ""}>
          </label>
        </div>
        <div class="ha-form-cmd">
          <span class="ha-form-cmd-label">${esc(t("ha.warmCmdLabel"))}</span>
          <div class="code big">
            <span id="warm-cmd-text">${esc(cmd)}</span>
            <button type="button" class="icon-btn" id="warm-cmd-copy" data-copy="${esc(cmd)}" aria-label="${esc(copyTitle)}" title="${esc(copyTitle)}">${ico("copy")}</button>
          </div>
        </div>
        <div class="ha-form-foot">
          <div class="ha-form-left">
            <button type="button" class="btn small" id="warm-probe-btn" data-ha-act="warm-form-probe" ${warmForm.probeState === "probing" ? 'disabled aria-busy="true"' : ""}>${esc(warmForm.probeState === "probing" ? t("ha.probing") : t("ha.btnProbe"))}</button>
            ${isEdit && !locked ? `<button type="button" class="btn small danger" id="warm-del-btn" data-ha-act="ask-del-warm">${esc(t("common.delete"))}</button>` : ""}
            ${locked ? `<span class="ha-kv">${esc(t("ha.formDisableLocked", { standby: standbyName, primary: st.primary?.name || "hub" }))}</span>` : ""}
          </div>
          <div class="ha-form-acts">
            <button type="button" class="btn small ghost" data-ha-act="close-warm-form">${esc(t("common.cancel"))}</button>
            <button type="button" class="btn primary small" id="warm-save-btn" data-ha-act="submit-warm-form" ${locked ? "disabled" : ""}>${esc(isEdit ? t("common.save") : t("ha.warmSaveEnable"))}</button>
          </div>
        </div>
      </div>`;
  }

  function renderWarmSelectHTML(st) {
    const curWarm = activeWarmOf(st);
    const isLagging = st.sys === "lagging";
    const isStandby = st.sys === "standby";
    const lagThreshold = st.lag_threshold_sec > 0 ? st.lag_threshold_sec : 180;
    const opts = [
      `<option value="" data-dot="offline" data-sub="${esc(t("ha.warmOffSub"))}" ${!curWarm ? "selected" : ""}>${esc(t("ha.disabled"))}</option>`,
      ...(st.warm_standbys || []).map((s) => {
        const isSel = !!(curWarm && curWarm.id === s.id);
        const unsynced = s.synced === false || (s.sync_lag_sec ?? 0) < 0;
        const lagging = (isSel && isLagging) || !s.reachable || unsynced || s.sync_lag_sec > lagThreshold;
        const dot = !s.reachable ? "bad" : lagging ? "attn" : "online";
        const host = hostOfUrl(s.url);
        const syncPart = !s.reachable
          ? t("ha.statusUnreachable")
          : isSel && isStandby
            ? t("ha.statusStandbyActiveNoMs")
            : unsynced
              ? t("ha.statusUnsyncedNoMs")
              : lagging
                ? t("ha.statusSyncLagNoMs", { sec: Math.max(1, s.sync_lag_sec || 0) })
                : t("ha.statusSyncOkNoMs", { sec: Math.max(0, s.sync_lag_sec || 0) });
        const badge = s.reachable && s.latency_ms > 0 ? `${s.latency_ms}ms` : t("ha.statusUnreachable");
        const badgeTone = !s.reachable || lagging ? "attn" : "ok";
        return `<option value="${esc(s.id)}" data-dot="${dot}" data-sub="${esc(`${host} · ${syncPart}`)}" data-meta="${esc(badge)}" data-badge="${esc(badge)}" data-badge-tone="${badgeTone}" ${isSel ? "selected" : ""}>${esc(s.name)}</option>`;
      }),
    ].join("");
    return `<select id="ha-warm-select" data-pick="compact" data-title="${esc(t("ha.warmPickTitle"))}" aria-label="${esc(t("ha.warmTitle"))}" ${isWarmLocked(st) ? "disabled" : ""}>${opts}</select>`;
  }

  function renderColdSelectHTML(st) {
    const coldId = st.cold?.machine_id || "";
    const isSwitching = st.sys === "switching";
    const machines = st.machines || [];
    const opts = [
      `<option value="" data-dot="offline" data-sub="${esc(t("ha.coldOffSub"))}" ${!coldId ? "selected" : ""}>${esc(t("ha.disabled"))}</option>`,
      ...machines.map((m) => {
        const isSel = coldId === m.id;
        const dot = m.online ? "online" : "offline";
        const lat = m.online && m.latency_ms > 0 ? `${m.latency_ms}ms` : m.online ? t("dev.online") : t("dev.offline");
        const osPart = formatOS(m.os);
        const sub = osPart ? `${osPart} · ${lat}` : lat;
        const badgeAttr = m.free_gb > 0 ? ` data-badge="${esc(t("ha.coldFreeGb", { gb: m.free_gb }))}"` : "";
        return `<option value="${esc(m.id)}" data-dot="${dot}" data-sub="${esc(sub)}" data-meta="${esc(lat)}"${badgeAttr} ${isSel ? "selected" : ""}>${esc(m.name)}</option>`;
      }),
    ].join("");
    return `<select id="ha-cold-select" data-pick="compact" data-title="${esc(t("ha.coldPickTitle"))}" aria-label="${esc(t("ha.coldRowTitle"))}" ${isSwitching ? "disabled" : ""}>${opts}</select>`;
  }

  function canVerifyRouter(st) {
    return st?.role === "primary" && !isWarmLocked(st) && !st.lease?.fenced && Boolean(st.router?.read_only || (st.router?.error && st.warm_standbys?.length));
  }

  async function verifyRouter() {
    if (verifyingRouter || !canVerifyRouter(haStatus)) return;
    const wasReadOnly = Boolean(haStatus?.router?.read_only);
    verifyingRouter = true;
    syncHaUI();
    const verify = body => (0, shared.api)("/api/ha/router/verify", { method: "POST", body });
    try {
      let result;
      try {
        result = await verify({});
      } catch (err) {
        const archive = err.status === 409 && err.data?.archive;
        if (!archive) throw err;
        const ok = await (0, shared.ask)({
          title: t("ha.archiveTitle"), text: t("ha.archiveText", { path: archive }),
          ok: t("ha.archiveOK"), warn: true,
        });
        if (!ok) return;
        result = await verify({ confirm_archive: archive });
      }
      applyHAStatus(result.status);
      (0, shared.toast)(t(wasReadOnly ? "ha.routerRestored" : "ha.routerSyncRestored"));
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
      await loadHAStatus({ force: true });
    } finally {
      verifyingRouter = false;
      syncHaUI();
    }
  }

  function routerIssueParts(router, { expectReadOnly = false, checkLag = false, lagThreshold = 180 } = {}) {
    if (!router || typeof router.supported !== "boolean") return null;
    const unsupported = !router.supported;
    const unverified = Boolean(router.supported && !router.verified);
    const unexpectedReadOnly = Boolean(router.supported && !expectReadOnly && router.read_only);
    const lagUnknown = Boolean(router.supported && checkLag && Number.isFinite(router.lag_sec) && router.lag_sec < 0);
    const lagOver = Boolean(router.supported && checkLag && Number.isFinite(router.lag_sec) && router.lag_sec > lagThreshold);
    const err = String(router.error || "").trim();
    return {
      unsupported,
      unverified,
      unexpectedReadOnly,
      lagUnknown,
      lagOver,
      err,
      any: unsupported || unverified || unexpectedReadOnly || lagUnknown || lagOver || Boolean(err),
    };
  }

  // Each connection gets a new local port; without it a repeated network error stays the same issue.
  const issueErrorKey = (err) => String(err || "").replace(/:\d+->/g, "->");

  function isRouterIssue(router, opts = {}) {
    return Boolean(routerIssueParts(router, opts)?.any);
  }

  function renderRouterStatus(router, { standby = false, expectReadOnly = standby, checkLag = standby, primaryRouter = null, lagThreshold = 180, forceWarn = false, hidden = false } = {}) {
    if (!router || typeof router.supported !== "boolean") return "";
    const warn = forceWarn || isRouterIssue(router, { expectReadOnly, checkLag, lagThreshold });
    const sameGenFiles = Boolean(
      standby
      && !warn
      && primaryRouter
      && primaryRouter.supported
      && router.supported
      && router.epoch > 0 && router.seq > 0
      && router.epoch === primaryRouter.epoch
      && router.seq === primaryRouter.seq
      && Number.isInteger(router.files) && router.files === primaryRouter.files
    );
    const parts = ["Router"];
    if (router.read_only) parts.push(t("ha.routerReadOnly"));
    if (!router.supported) {
      parts.push(t("ha.routerUnsupported"));
    } else {
      parts.push(router.verified ? t("ha.routerVerified") : t("ha.routerUnverified"));
      if (!sameGenFiles) {
        if (router.epoch > 0 && router.seq > 0) {
          parts.push(t("ha.routerGeneration", { epoch: router.epoch, seq: router.seq }));
        }
        if (Number.isInteger(router.files) && router.files >= 0) parts.push(t("ha.routerFiles", { n: router.files }));
      }
      parts.push(Number.isFinite(router.lag_sec) && router.lag_sec >= 0
        ? t("ha.routerLag", { sec: router.lag_sec })
        : t("ha.routerLagUnknown"));
    }
    if (router.error) parts.push(router.error);
    return `<div class="ha-subline ha-kv ha-router-status${warn ? " attn" : ""}"${hidden ? " hidden" : ""}>${esc(parts.join(" · "))}</div>`;
  }

  // The active standby is the Hub in use after a switch, so the round trip belongs on its row.
  function hubLatencyHTML(st) {
    const url = st.sys === "standby"
      ? (st.role === "primary" ? "" : activeWarmOf(st)?.url || null)
      : (st.role === "standby" ? st.primary?.url || null : "");
    // The configured address may redirect; the page's own has already proved to work.
    const own = url && hostOfUrl(url) === location.host;
    return (0, shared.deviceLatencyHTML)(st.lease?.holder_id || "primary", own ? "" : url);
  }

  function renderHaCardHTML(devResp) {
    const st = effectiveStatus(devResp);
    const warm = activeWarmOf(st);
    const coldId = st.cold?.machine_id || "";
    const coldMachine = coldId ? (st.machines || []).find((m) => m.id === coldId) : null;
    const isSingle = !warm && !coldId;
    const isSwitching = st.sys === "switching";
    const isStandby = st.sys === "standby";
    const isLagging = st.sys === "lagging";
    const lagThreshold = st.lag_threshold_sec > 0 ? st.lag_threshold_sec : 180;
    const pName = st.primary?.name || "hub";
    const pHost = st.primary?.host || hostOfUrl(st.primary?.url || location.origin);
    const sbName = warm?.name || "";

    const alert = hasHaAlert(st);
    let headerPill = "";
    if (alert) headerPill = `<span class="pill attn">${esc(haAlertTitle(st))}</span>`;
    else if (isSingle) headerPill = `<span class="pill plain off">${esc(t("ha.singleMode"))}</span>`;
    else if (warm && isLagging) headerPill = `<span class="pill attn">${esc(t("ha.pillLag"))}</span>`;
    else if (warm && isStandby) headerPill = `<span class="pill attn">${esc(t(otherHubGone(st) ? "haBanner.unreachableTitle" : "ha.pillStandby", { standby: sbName }))}</span>`;
    else if (warm && isUnfinished(st)) headerPill = `<span class="pill attn">${esc(t("ha.unfinishedTitle"))}</span>`;
    else if (warm && isSwitching) headerPill = `<span class="pill info busy">${esc(t("ha.pillSwitching", { n: st.failover?.step || 1 }))}</span>`;

    const headerAction = !warm
      ? (isUnfinished(st) ? unfinishedActs(st).map(actButton).join("") : "")
      : switchUnderWay(st)
        ? `<button type="button" class="btn small" disabled aria-busy="true">${esc(t(drillRunning(st) ? "haDrill.running" : "ha.preparing"))}</button>`
      : isStandby
        ? `<button type="button" class="btn small" data-ha-act="ask-failback">${esc(t("ha.btnBackPrimary"))}</button>`
        : isUnfinished(st) ? unfinishedActs(st).map(actButton).join("")
        : isSwitching
          ? `<button type="button" class="btn small" disabled aria-busy="true">${esc(t("ha.pillSwitching", { n: st.failover?.step || 1 }))}</button>`
          : `<button type="button" class="btn small" data-ha-act="ask-drill">${esc(t("ha.btnDrill"))}</button>`;

    const primaryDot = alert ? "offline" : isSwitching ? (primaryStarts(st) ? "working" : "offline") : "online";
    const primaryRole = isSingle ? t("ha.singleMode") : isStandby ? t("ha.roleRecovered") : t("ha.rolePrimary");
    const primaryRight = alert
      ? `<span class="ha-kv attn">${esc(t(st.role === "unknown" || st.config_lost ? "ha.statusUnknown" : "ha.statusFenced"))}</span>`
      : isSwitching
      ? (primaryStarts(st)
          ? `<span class="ha-kv info">${esc(t("ha.pillSwitching", { n: st.failover?.step || 1 }))}</span>`
          : `<span class="ha-kv">${esc(t("ha.statusFenced"))}</span>`)
      : isStandby
        ? `<span class="ha-kv">${esc(t("ha.statusPrimaryStandby", { latency: "—" }))}</span>`
        : `<span class="ha-kv ok">${t("ha.statusOnline", { latency: hubLatencyHTML(st) })}</span>`;

    const primaryExpectReadOnly = isStandby || isSwitching || st.role === "fenced" || st.role === "standby" || Boolean(st.lease?.fenced);
    const showPrimaryRouter = Boolean(
      (st.mode !== "single" || warm || st.router?.read_only || st.router?.error)
      && st.router && typeof st.router.supported === "boolean"
    );
    const primaryRouterParts = showPrimaryRouter
      ? routerIssueParts(st.router, { expectReadOnly: primaryExpectReadOnly, checkLag: false, lagThreshold })
      : null;
    const primaryAutoOpen = Boolean(primaryRouterParts?.any);
    const primarySiteId = String(st.primary?.id || st.primary?.url || pName || "");
    const primaryIssueSig = primaryAutoOpen
      ? JSON.stringify([
          primarySiteId,
          primaryRouterParts.unsupported,
          primaryRouterParts.unverified,
          primaryRouterParts.unexpectedReadOnly,
          issueErrorKey(primaryRouterParts.err),
        ])
      : "";
    if (!primaryAutoOpen || dismissedAutoFolds.get("primary") !== primaryIssueSig) {
      dismissedAutoFolds.delete("primary");
    }
    const primaryOpen = (primaryAutoOpen && dismissedAutoFolds.get("primary") !== primaryIssueSig) || openFolds.has("primary");
    const primaryHostHTML = showPrimaryRouter
      ? `<div class="text mono"><button type="button" class="ha-fold-btn is-sub" data-ha-fold="primary"${primaryIssueSig ? ` data-ha-issue-sig="${esc(primaryIssueSig)}"` : ""} aria-expanded="${primaryOpen}"><span class="mono${primaryAutoOpen ? " ha-kv attn" : ""}">${esc(pHost)}</span>${ico("chevron-down")}</button></div>`
      : `<div class="text mono">${esc(pHost)}</div>`;
    const primaryRouterHTML = showPrimaryRouter
      ? renderRouterStatus(st.router, { standby: false, expectReadOnly: primaryExpectReadOnly, checkLag: false, lagThreshold, hidden: !primaryOpen })
      : "";

    const warmUnsynced = !!(warm && (warm.synced === false || (warm.sync_lag_sec ?? 0) < 0));
    const warmUnreachable = Boolean(warm && !isSwitching && !warm.reachable);
    const warmLastError = String(warm?.last_error || "").trim();
    const warmLagging = Boolean(warm && !isSwitching && !isStandby && (isLagging || warmUnsynced || (warm.sync_lag_sec ?? 0) > lagThreshold));
    const warmSyncIssue = Boolean(warm && !isSwitching && (warmUnreachable || warmLagging || Boolean(warmLastError)));
    const warmExpectReadOnly = !isStandby;
    const warmRouterParts = routerIssueParts(warm?.router, { expectReadOnly: warmExpectReadOnly, checkLag: !isStandby, lagThreshold });
    const warmRouterIssue = Boolean(warmRouterParts?.any);
    const warmAutoOpen = warmSyncIssue || warmRouterIssue;
    const warmSiteId = String(warm?.id || warm?.url || warm?.name || "");
    const warmIssueSig = warmAutoOpen
      ? JSON.stringify([
          warmSiteId,
          warmUnreachable,
          warmUnsynced,
          warmLagging,
          issueErrorKey(warmLastError),
          Boolean(warmRouterParts?.unsupported),
          Boolean(warmRouterParts?.unverified),
          Boolean(warmRouterParts?.unexpectedReadOnly),
          Boolean(warmRouterParts?.lagUnknown),
          Boolean(warmRouterParts?.lagOver),
          issueErrorKey(warmRouterParts?.err),
        ])
      : "";
    if (!warmAutoOpen || dismissedAutoFolds.get("warm") !== warmIssueSig) {
      dismissedAutoFolds.delete("warm");
    }
    const warmOpen = (warmAutoOpen && dismissedAutoFolds.get("warm") !== warmIssueSig) || openFolds.has("warm");
    const warmStatusHTML = !warm ? ""
      : isSwitching
        ? esc(switchingStandbyText(st))
        : !warm.reachable
          ? esc(t("ha.statusUnreachable"))
          : isStandby
            ? t("ha.statusStandbyActive", { latency: hubLatencyHTML(st) })
            : esc(
                warmUnsynced ? t("ha.statusUnsyncedNoMs")
                : warmLagging ? t("ha.statusSyncLagNoMs", { sec: warm.sync_lag_sec || 0 })
                : t("ha.statusSyncOkNoMs", { sec: warm.sync_lag_sec || 0 })
              );
    const warmSubline = warm
      ? `<div class="ha-subline"><button type="button" class="ha-fold-btn is-sub" data-ha-fold="warm"${warmIssueSig ? ` data-ha-issue-sig="${esc(warmIssueSig)}"` : ""} aria-expanded="${warmOpen}"><span class="mono">${esc(hostOfUrl(warm.url))}</span><span>·</span><span class="ha-kv ${warmAutoOpen ? "attn" : isStandby ? "ok" : ""}">${warmStatusHTML}</span>${ico("chevron-down")}</button></div>`
      : "";
    const warmHealthText = !warm ? ""
      : warmUnreachable
        ? `${t("ha.healthTitle")} · ${t("haBanner.unreachableReason")}${warmLastError ? ` · ${warmLastError}` : ""}`
        : warmLagging
          ? `${t("ha.healthTitle")} · ${t("ha.healthLagVal")}${warmLastError ? ` · ${warmLastError}` : ""}`
          : warmLastError
            ? `${t("ha.healthTitle")} · ${warmLastError}`
            : `${t("ha.healthTitle")} · ${t("ha.healthOkVal")}`;
    const warmHealthDetail = warm
      ? `<div class="ha-subline ha-kv ha-health-detail${warmSyncIssue ? " attn" : ""}"${warmOpen ? "" : " hidden"}>${esc(warmHealthText)}</div>`
      : "";
    const warmRouterStatus = renderRouterStatus(warm?.router, {
      standby: true,
      expectReadOnly: warmExpectReadOnly,
      checkLag: !isStandby,
      primaryRouter: st.router,
      lagThreshold,
      forceWarn: warmSyncIssue,
      hidden: !warmOpen,
    });
    const healthBtnHTML = warm
      ? `<button type="button" class="btn small" id="ha-health-btn" data-ha-act="health-check" ${probingHealth || isSwitching ? "disabled" : ""}${probingHealth ? ' aria-busy="true"' : ""}>${esc(probingHealth ? t("ha.checking") : (isLagging ? t("ha.btnCatchup") : t("ha.btnCheck")))}</button>`
      : "";

    const graceMin = st.grace_min ?? 10;
    const graceDesc = graceMin === 0 ? t("ha.graceDescManual") : t("ha.graceDescAuto", { min: graceMin });
    const graceOpen = openFolds.has("grace");
    const leaseText = isUnfinished(st) ? t("ha.statusUnknown") : isSwitching
      ? t("ha.leaseMoving", { to: st.failover?.to_name || sbName })
      : t("ha.leaseHeld", { epoch: st.lease?.epoch || 1, holder: st.lease?.holder || pName });

    const coldName = coldMachine?.name || st.cold?.machine_name || "";
    const coldTitle = coldId && coldName ? t("ha.coldRowTitleNamed", { cold: coldName }) : t("ha.coldRowTitle");
    const coldOpen = openFolds.has("cold");
    const overdue = isColdOverdue(st);
    const coldLastText = st.cold?.last_ok_at
      ? t(overdue ? "ha.coldLastOkOverdue" : "ha.coldLastOk", {
          when: formatColdWhen(st.cold.last_ok_at, false),
          size: formatBytes(st.cold.size_bytes),
        })
      : t("ha.coldNever");
    const coldMetaLine = coldId
      ? `<div class="ha-cold-meta"><div class="ha-cold-meta-inner"><span>${esc(st.cold?.schedule === "weekly" ? t("ha.coldTargetWeekly") : t("ha.coldTargetDaily"))}</span><span class="ha-kv${overdue ? " attn" : ""}" id="ha-cold-last-status">${esc(coldLastText)}</span></div></div>`
      : "";

    return `
      <div class="card" id="ha-connect-card">
        <div class="card-h${warm && isUnfinished(st) ? " unfinished" : ""}">
          <span class="ha-card-h-l">${(0, shared.cardTitle)(isSingle ? "server" : "shield-check", isSingle ? t("ha.cardSingle") : t("ha.cardTitle"))}${headerPill}</span>
          <span class="ha-card-h-acts">${headerAction}</span>
        </div>
        <ul class="rows">
          <li class="row dev-row">
            <span class="dot ${primaryDot}"></span>
            <div>
              <div class="meta"><b>${esc(pName)}</b><span class="tag">${esc(primaryRole)}</span></div>
              ${primaryHostHTML}
              ${primaryRouterHTML}
              ${canVerifyRouter(st) ? `<button type="button" class="btn small" data-ha-act="verify-router"${verifyingRouter ? ' disabled aria-busy="true"' : ""}>${esc(verifyingRouter ? t("ha.checking") : t("ha.verifyRouter"))}</button>` : ""}
            </div>
            <div class="ha-node-end">${primaryRight}</div>
          </li>
        </ul>
        ${renderStepsHTML(st)}

        <div class="pref set-row-group" id="ha-warm-row">
          <div class="pl">
            <b class="set-row-head-title">${esc(t("ha.warmTitle"))}</b>
            ${warmSubline}
            ${warmHealthDetail}
            ${warmRouterStatus}
          </div>
          <div class="ha-pref-val">
            <div class="ha-pick-wrap">
              <div class="set-row-field${warm ? " is-merged" : ""}">
                <span class="set-row-key">${esc(t("ha.warmStandbyLabel"))}</span>
                <div class="set-row-val${warm ? " ha-warm-val-merged" : ""}">${renderWarmSelectHTML(st)}${healthBtnHTML}</div>
              </div>
              <div class="set-row-acts">
                <button type="button" class="btn small" id="ha-add-warm-btn" data-ha-act="open-warm-add" ${isSwitching ? "disabled" : ""}>${esc(t("ha.btnAddWarm"))}</button>
                ${warm ? `<button type="button" class="btn small ghost" id="ha-edit-warm-btn" data-ha-act="open-warm-edit" ${isSwitching ? "disabled" : ""}>${esc(t("common.edit"))}</button>` : ""}
              </div>
            </div>
          </div>
        </div>
        ${renderWarmFormHTML(st)}

        ${warm ? `
        <div class="pref set-row set-row-has-seg" id="ha-grace-row">
          <div class="pl">
            <button type="button" class="ha-fold-btn is-title set-row-title" data-ha-fold="grace" aria-expanded="${graceOpen}"><span>${esc(t("ha.graceTitle"))}</span>${ico("chevron-down")}</button>
            <small class="set-row-desc"${graceOpen ? "" : " hidden"}>${esc(graceDesc)}</small>
          </div>
          <div class="ha-pref-val set-row-ctrl">
            <div class="seg" role="radiogroup" id="ha-grace-seg" aria-label="${esc(t("ha.graceTitle"))}">
              <button type="button" role="radio" data-ha-grace="0" aria-checked="${graceMin === 0}" class="${graceMin === 0 ? "on" : ""}" ${isSwitching ? "disabled" : ""}>${esc(t("ha.graceManual"))}</button>
              <button type="button" role="radio" data-ha-grace="5" aria-checked="${graceMin === 5}" class="${graceMin === 5 ? "on" : ""}" ${isSwitching ? "disabled" : ""}>${esc(t("ha.grace5"))}</button>
              <button type="button" role="radio" data-ha-grace="10" aria-checked="${graceMin === 10}" class="${graceMin === 10 ? "on" : ""}" ${isSwitching ? "disabled" : ""}>${esc(t("ha.grace10"))}</button>
              <button type="button" role="radio" data-ha-grace="15" aria-checked="${graceMin === 15}" class="${graceMin === 15 ? "on" : ""}" ${isSwitching ? "disabled" : ""}>${esc(t("ha.grace15"))}</button>
            </div>
          </div>
        </div>` : ""}

        <div class="pref set-row-group" id="ha-cold-row">
          <div class="pl">
            <button type="button" class="ha-fold-btn is-title set-row-head-title" data-ha-fold="cold" aria-expanded="${coldOpen}"><span>${esc(coldTitle)}</span>${ico("chevron-down")}</button>
            <small${coldOpen ? "" : " hidden"}>${esc(t("ha.coldDesc"))}</small>
            ${coldMetaLine}
          </div>
          <div class="ha-pref-val">
            <div class="ha-pick-wrap">
              <div class="set-row-field">
                <span class="set-row-key">${esc(t("ha.coldSaveTo"))}</span>
                <div class="set-row-val">${renderColdSelectHTML(st)}</div>
              </div>
              ${coldId ? `<div class="set-row-field set-row-has-seg">
                <span class="set-row-key">${esc(t("ha.coldHowOften"))}</span>
                <div class="set-row-val">
                  <div class="seg" role="radiogroup" id="ha-cold-seg" aria-label="${esc(coldTitle)}">
                    <button type="button" role="radio" data-ha-cold-sched="daily" aria-checked="${st.cold?.schedule !== "weekly"}" class="${st.cold?.schedule !== "weekly" ? "on" : ""}" ${isSwitching ? "disabled" : ""}>${esc(t("ha.coldDailyOpt"))}</button>
                    <button type="button" role="radio" data-ha-cold-sched="weekly" aria-checked="${st.cold?.schedule === "weekly"}" class="${st.cold?.schedule === "weekly" ? "on" : ""}" ${isSwitching ? "disabled" : ""}>${esc(t("ha.coldWeeklyOpt"))}</button>
                  </div>
                </div>
              </div>
              <div class="set-row-acts">
                <button type="button" class="btn small" id="ha-cold-snap-btn" data-ha-act="cold-snap" ${coldSnapping || isSwitching ? "disabled" : ""}${coldSnapping ? ' aria-busy="true"' : ""}>${esc(coldSnapping ? t("ha.coldSnapping") : t("ha.coldSnapBtn"))}</button>
              </div>` : ""}
            </div>
          </div>
        </div>

        ${warm ? `
        <div class="ha-lease-foot" id="ha-lease-row">
          <span>${esc(t("ha.leaseTitle"))}</span>
          <span class="ha-kv mono">${esc(leaseText)}</span>
        </div>` : ""}
      </div>`;
  }

  let popModeWaitObserver = null;

  function otherOpenDialogAbove(pop) {
    if (typeof document === "undefined") return null;
    for (const d of document.querySelectorAll("dialog[open]")) {
      if (d === pop) continue;
      try { if (d.matches(":modal")) return d; } catch {}
    }
    return null;
  }

  function clearPopModeWait() {
    if (!popModeWaitObserver) return;
    popModeWaitObserver.disconnect();
    popModeWaitObserver = null;
  }

  function deferHaPopDialogMode(pop) {
    if (popModeWaitObserver || typeof MutationObserver !== "function" || typeof document === "undefined") return;
    const flush = () => {
      if (!popOpen) { clearPopModeWait(); return; }
      const curPop = (0, shared.$)("#ha-pop") || pop;
      if (otherOpenDialogAbove(curPop)) return;
      clearPopModeWait();
      syncHaPopDialogMode(curPop, (0, shared.$)("#ha-pop-scrim"));
    };
    popModeWaitObserver = new MutationObserver(flush);
    popModeWaitObserver.observe(document.documentElement, {
      subtree: true,
      attributes: true,
      attributeFilter: ["open"],
      childList: true,
    });
  }

  function syncHaPopDialogMode(pop, scrim) {
    if (!pop) return;
    if (!popOpen) {
      clearPopModeWait();
      if (pop.open && typeof pop.close === "function") pop.close();
      pop.hidden = true;
      if (scrim) scrim.hidden = true;
      return;
    }
    pop.hidden = false;
    const wantModal = Boolean(haSheetMQ.matches);
    const isDialog = pop.tagName === "DIALOG" && typeof pop.showModal === "function";
    if (!isDialog) {
      if (scrim) scrim.hidden = false;
      return;
    }
    let isModal = false;
    try { isModal = pop.open && pop.matches(":modal"); } catch {}
    // Defer switching #ha-pop between modal/non-modal while another modal dialog
    // sits above it, so #ha-pop never leaps over the confirmation dialog in the top layer.
    if (pop.open && wantModal !== isModal && otherOpenDialogAbove(pop)) {
      deferHaPopDialogMode(pop);
      return;
    }
    clearPopModeWait();
    if (wantModal) {
      if (scrim) scrim.hidden = true;
      if (pop.open && !isModal) pop.close();
      if (!pop.open) pop.showModal();
    } else {
      if (scrim) scrim.hidden = false;
      const beforeShow = document.activeElement;
      const restoreOutsideFocus = beforeShow && beforeShow !== document.body && !pop.contains(beforeShow);
      if (pop.open && isModal) pop.close();
      if (!pop.open && typeof pop.show === "function") {
        pop.show();
        // Keep desktop keyboard focus on the opener (e.g. #nav-devices) so Enter toggles cleanly, matching main.
        if (restoreOutsideFocus && document.activeElement !== beforeShow && beforeShow.isConnected) {
          try { beforeShow.focus({ preventScroll: true }); } catch {}
        }
      }
    }
  }

  // The menu sits beside the popover's body, which is redrawn while the menu is open.
  const popMenu = () => (0, shared.$)("#ha-pop-menu");
  const popMenuOpen = () => popMenu()?.hidden === false;
  function placeHaPopMenu() {
    const pop = (0, shared.$)("#ha-pop"), more = (0, shared.$)("#ha-pop-more"), menu = popMenu();
    if (!more || !popMenuOpen()) return;
    const gap = 4, p = pop.getBoundingClientRect(), b = more.getBoundingClientRect(), icon = more.firstElementChild.getBoundingClientRect();
    const height = menu.offsetHeight, room = pop.clientHeight;
    const below = b.bottom - p.top - pop.clientTop + gap;
    const above = b.top - p.top - pop.clientTop - gap - height;
    menu.style.right = `${p.right - pop.clientLeft - icon.right}px`;
    menu.style.top = `${below + height + gap <= room ? below : Math.max(gap, above)}px`;
  }
  (0, shared.$)("#ha-pop-body")?.addEventListener("scroll", () => {
    if (!popMenuOpen()) return;
    if (popMenu().contains(document.activeElement)) (0, shared.$)("#ha-pop-more")?.focus({ preventScroll: true });
    (0, shared.closeMenus)();
  });
  window.addEventListener("resize", placeHaPopMenu);

  // ───────────────────────────── Bottom-Left 3-Section Connection Popover
  function renderHaPopover() {
    const pop = (0, shared.$)("#ha-pop");
    const scrim = (0, shared.$)("#ha-pop-scrim");
    if (!pop || !scrim) return;
    if (!popOpen) {
      syncHaPopDialogMode(pop, scrim);
      return;
    }

    const prevFocus = document.activeElement;
    const wasInPop = !!(prevFocus && pop.contains(prevFocus));
    const prevAct = wasInPop ? prevFocus.dataset?.haAct : null;
    const prevId = wasInPop ? prevFocus.id : null;

    syncHaPopDialogMode(pop, scrim);

    const st = effectiveStatus();
    const warm = activeWarmOf(st);
    const coldId = st.cold?.machine_id || "";
    const coldMachine = coldId ? (st.machines || []).find((m) => m.id === coldId) : null;
    const showStandbySec = Boolean(warm || coldId);
    const isSwitching = st.sys === "switching";
    const isStandby = st.sys === "standby";
    const isLagging = st.sys === "lagging";
    const machines = st.machines || [];
    const sseMachines = Array.isArray(shared.state?.machines) ? shared.state.machines : [];
    const sseById = new Map(sseMachines.map((m) => [m.local ? "" : String(m.id || ""), m]));
    const connModel = globalThis.duomuConnState;
    const connSum = typeof shared.getFleetConnSummary === "function" ? shared.getFleetConnSummary(st) : null;
    const on = connSum ? connSum.activeTotal : (machines.filter((m) => m.online).length + (st.primary?.online !== false ? 1 : 0));
    const total = connSum ? connSum.total : (machines.length + 1);
    const unseen = fleetUnseen(st);
    const ratioText = connSum ? connSum.popoverRatioText : t("haPop.onlineRatio", { on, total });
    const pName = st.primary?.name || "hub";
    const pHost = st.primary?.host || hostOfUrl(st.primary?.url || location.origin);
    const latencyHTML = hubLatencyHTML(st);
    const pLive = sseById.get("");
    const pBaseFallback = {
      online: st.primary?.online !== false && shared.state?.ok !== false,
      conn_state: st.primary?.conn_state || pLive?.conn_state || "",
    };
    const pConnState = typeof shared.getMachineConnState === "function"
      ? shared.getMachineConnState("", pBaseFallback)
      : (connModel ? connModel.normalizeConnState(pBaseFallback) : (pBaseFallback.online ? "online" : "offline"));
    const pRollout = shared.isFleetRolloutActive?.() ? shared.getActiveRolloutItem?.("") : null;

    // Section 1: Primary Hub
    let pDot = isSwitching ? (primaryStarts(st) ? "working" : "offline") : "online";
    if (!isSwitching && !isStandby) {
      if (pRollout?.status === "failed") pDot = "bad";
      else if (pRollout?.status === "done") pDot = "online";
      else pDot = shared.connDotClass ? shared.connDotClass(pConnState, "online") : "online";
    }
    const pRole = !showStandbySec ? t("ha.singleMode") : isStandby ? t("ha.roleRecovered") : t("ha.rolePrimary");
    const pRightHTML = isSwitching
      ? esc(primaryStarts(st) ? t("ha.pillSwitching", { n: st.failover?.step || 1 }) : t("ha.statusFenced"))
      : isStandby
        ? "—"
        : typeof shared.renderConnRightHTML === "function"
          ? shared.renderConnRightHTML("", pConnState, 0, true, latencyHTML)
          : latencyHTML;
    const pRightCls = isSwitching && primaryStarts(st) ? "info" : "";
    const pErrHTML = !isSwitching && !isStandby && typeof shared.renderConnSubErrorHTML === "function"
      ? shared.renderConnSubErrorHTML("", true)
      : "";

    const primarySec = `
      <div class="ha-pop-sec" id="ha-pop-sec-primary">
        <div class="ha-pop-sec-head">
          <span>${esc(t("haPop.secPrimary"))}</span>
          ${total > 0 && !unseen ? `<span class="ha-pop-sec-meta" data-pop-ratio data-conn-cat="${esc(connSum?.category || "online")}" data-conn-transit="${connSum?.transit || 0}">${esc(ratioText)}</span>` : ""}
        </div>
        <div class="ha-pop-hub-row" data-pop-primary>
          <div class="ha-pop-hub-l">
            <span class="dot ${pDot}"></span>
            <div class="ha-pop-hub-text">
              <div class="ha-pop-hub-title"><b>${esc(pName)}</b><span class="tag">${esc(pRole)}</span></div>
              <small class="mono">${esc(pHost)}</small>
              ${pErrHTML}
            </div>
          </div>
          <span class="ha-pop-hub-r${pRightCls ? " " + pRightCls : ""}">${pRightHTML}</span>
        </div>
      </div>`;

    // Section 2: Standby Hubs (Warm + Cold) — automatically collapsed in Single Hub mode
    let standbySec = "", menuHTML = "", busyText = "";
    const menuItem = (act, label, busy) => `<button type="button" class="foot-menu-item" role="menuitem" data-ha-act="${act}"${busy ? ' aria-busy="true" disabled' : ""}>${esc(label)}</button>`;
    if (showStandbySec) {
      const graceMin = st.grace_min ?? 10;
      const graceMeta = warm ? (graceMin === 0 ? t("ha.graceManual") : t("ha.graceShortAuto", { min: graceMin })) : "";
      let warmRow = "";
      if (warm) {
        const wRi = shared.isFleetRolloutActive?.() ? shared.getActiveRolloutItem?.(warm.id) : null;
        const wUpd = Boolean(wRi && wRi.status !== "up_to_date" && wRi.status !== "skipped");
        const gone = otherHubGone(st), runs = isStandby && !gone;
        const wDot = gone ? "bad" : wUpd
          ? (wRi.status === "failed" ? "bad" : wRi.status === "done" ? "online" : (shared.connDotClass?.(wRi.status, "online") || "online"))
          : (isUnfinished(st) ? (st.failover.standby_role === "primary" ? "online" : "attn") : isSwitching ? (st.failover?.action === "failback" ? "offline" : "working") : !warm.reachable ? "bad" : isLagging ? "attn" : "online");
        const wRole = runs ? t("ha.roleActive") : t("ha.roleStandby");
        const wUnsynced = warm.synced === false || (warm.sync_lag_sec ?? 0) < 0;
        const wSub = gone ? t("haDrill.unreachable") : isSwitching
          ? switchingStandbyText(st)
          : runs ? t("ha.statusStandbyActiveNoMs")
          : !warm.reachable ? t("ha.statusUnreachable")
          : wUnsynced ? t("ha.statusUnsyncedNoMs")
          : isLagging ? t("ha.statusSyncLagNoMs", { sec: warm.sync_lag_sec || 0 })
          : t("ha.statusSyncOkNoMs", { sec: warm.sync_lag_sec || 0 });
        const wRightHTML = gone ? "" : wUpd && typeof shared.renderConnRightHTML === "function"
          ? shared.renderConnRightHTML(warm.id, wRi.status === "restarting" ? "restarting" : (warm.reachable ? "online" : "offline"), warm.latency_ms, false, runs ? latencyHTML : "")
          : runs ? latencyHTML
          : (isSwitching ? "" : esc(warm.reachable && warm.latency_ms > 0 ? `${warm.latency_ms}ms` : t("ha.statusUnreachable")));
        const wRightCls = wUpd || runs ? "" : !warm.reachable ? "bad" : isLagging ? "attn" : "";
        warmRow = `
          <div class="ha-pop-hub-row" id="ha-pop-warm-row" data-pop-warm="${esc(warm.id)}">
            <div class="ha-pop-hub-l">
              <span class="dot ${wDot}"></span>
              <div class="ha-pop-hub-text">
                <div class="ha-pop-hub-title"><b>${esc(warm.name)}</b><span class="tag">${esc(wRole)}</span></div>
                <small class="${gone || !warm.reachable ? "bad" : isLagging ? "attn" : ""}">${esc(wSub)}</small>
              </div>
            </div>
            ${wRightHTML ? `<span class="ha-pop-hub-r ${wRightCls}">${wRightHTML}</span>` : ""}
          </div>`;
      }

      let coldRow = "";
      if (coldId) {
        const cName = coldMachine?.name || st.cold?.machine_name || coldId;
        const cOnline = coldMachine ? coldMachine.online : !!st.cold?.online;
        const cMs = coldMachine ? coldMachine.latency_ms : (st.cold?.latency_ms || 0);
        const overdue = isColdOverdue(st);
        const cWhen = formatColdWhen(st.cold?.last_ok_at, overdue);
        coldRow = `
          <div class="ha-pop-hub-row" id="ha-pop-cold-row">
            <div class="ha-pop-hub-l">
              <span class="dot ${cOnline ? "idle" : "offline"}"></span>
              <div class="ha-pop-hub-text">
                <div class="ha-pop-hub-title"><b>${esc(cName)}</b><span class="tag">${esc(t("ha.roleCold"))}</span></div>
                <small class="${overdue ? "attn" : ""}">${esc(t("haPop.coldLast", { when: cWhen }))}</small>
              </div>
            </div>
            <span class="ha-pop-hub-r${!cOnline ? " off" : ""}">${esc(cOnline && cMs > 0 ? `${cMs}ms` : cOnline ? t("dev.online") : unseen ? t("ha.unseen") : t("dev.offline"))}</span>
          </div>`;
      }

      if (preparing(st) && !drillRunning(st)) {
        busyText = t("ha.preparing");
      } else if (warm && isUnfinished(st)) {
        menuHTML = unfinishedActs(st).map(([act, label]) => menuItem(act, label)).join("");
      } else if (!isSwitching) {
        if (warm) {
          busyText = probingHealth ? t("ha.checking") : "";
          menuHTML = menuItem("health-check", busyText || (isLagging ? t("ha.btnCatchup") : t("ha.btnCheck")), probingHealth)
            + (onOtherHub(st) && st.standby_url ? menuItem("open-standby", t("ha.btnOpenStandby")) : "")
            + (switchUnderWay(st) ? ""
              : isStandby ? menuItem("ask-failback", t("ha.btnBackPrimary"))
              : menuItem("ask-drill", t("ha.btnDrill")) + menuItem("ask-switch", t("ha.btnSwitch")));
        } else if (coldId) {
          busyText = coldSnapping ? t("ha.coldSnapping") : "";
          menuHTML = menuItem("cold-snap", busyText || t("ha.coldSnapBtn"), coldSnapping);
        }
      }
      const headText = busyText || graceMeta;
      const more = menuHTML
        ? `<button type="button" class="icon-btn hs-ref" id="ha-pop-more" data-menu="ha-pop-menu" aria-haspopup="menu" aria-expanded="${popMenuOpen()}" aria-controls="ha-pop-menu" title="${esc(t("common.more"))}" aria-label="${esc(t("common.more"))}">${ico("ellipsis")}</button>`
        : "";

      standbySec = `
        <hr class="ha-pop-divider" data-divider="standby">
        <div class="ha-pop-sec" id="ha-pop-sec-standby">
          <div class="ha-pop-sec-head">
            <span>${esc(t("haPop.secStandby"))}</span>
            <span class="hs-ph-r">${headText ? `<span class="ha-pop-sec-meta">${esc(headText)}</span>` : ""}${more}</span>
          </div>
          ${warmRow}
          ${coldRow}
          ${renderStepsHTML(st, actButton(["ask-failback", t("ha.btnBackPrimary")]))}
        </div>`;
    }

    // Section 3: Connected Working Machines Real-Time Latency (strictly working machines, never standby VPS)
    const machineRows = machines.length
      ? `<ul class="ha-pop-machines">${machines.map((m) => {
          const sse = sseById.get(String(m.id || ""));
          const mFallback = {
            online: sse ? Boolean(sse.online) : Boolean(m.online),
            conn_state: sse?.conn_state || m.conn_state || "",
          };
          const mConn = unseen ? "offline" : typeof shared.getMachineConnState === "function"
            ? shared.getMachineConnState(m.id, mFallback)
            : (connModel ? connModel.normalizeConnState(mFallback) : (m.online ? "online" : "offline"));
          const ri = shared.isFleetRolloutActive?.() ? shared.getActiveRolloutItem?.(m.id) : null;
          let mDot = shared.connDotClass ? shared.connDotClass(mConn, m.online ? "online" : "offline") : (m.online ? "online" : "offline");
          if (ri?.status === "failed") mDot = "bad";
          else if (ri?.status === "done") mDot = "online";
          const mOff = mConn === "offline";
          const mRight = unseen && !ri ? esc(t("ha.unseen"))
            : typeof shared.renderConnRightHTML === "function"
            ? shared.renderConnRightHTML(m.id, mConn, m.latency_ms, false)
            : esc(m.online ? (m.latency_ms > 0 ? `${m.latency_ms}ms` : t("dev.online")) : t("dev.offline"));
          const mErrHTML = typeof shared.renderConnSubErrorHTML === "function"
            ? shared.renderConnSubErrorHTML(m.id, false)
            : "";
          const routerTag = m.is_router ? `<span class="ha-pop-m-name-tag">${esc(t("ha.roleRouter"))}</span>` : "";
          return `
          <li class="ha-pop-m-row${mOff ? " off" : ""}${mErrHTML ? " has-err" : ""}" data-pop-machine="${esc(m.id)}" data-conn-state="${esc(mConn)}">
            <span class="ha-pop-m-l"><span class="dot ${mDot}"></span><span class="ha-pop-m-name">${esc(m.name)}</span>${routerTag}</span>
            <span class="ha-pop-m-ms">${mRight}</span>
            ${mErrHTML}
          </li>`;
        }).join("")}</ul>`
      : `<div class="ha-pop-empty">${esc(t("haPop.noMachines"))}</div>`;

    const machinesSec = `
      <hr class="ha-pop-divider" data-divider="machines">
      <div class="ha-pop-sec" id="ha-pop-sec-machines">
        <div class="ha-pop-sec-head"><span>${esc(t("haPop.secMachines"))}</span></div>
        ${machineRows}
      </div>`;

    const bodyEl = (0, shared.$)("#ha-pop-body");
    if (bodyEl) bodyEl.innerHTML = primarySec + standbySec + machinesSec;
    const menu = popMenu();
    if (menu && menuHTML !== popMenuHTML) menu.innerHTML = popMenuHTML = menuHTML;
    if (popMenuOpen()) {
      if (menuHTML) placeHaPopMenu();
      else (0, shared.closeMenus)();
    }

    const footEl = (0, shared.$)("#ha-pop-foot");
    const updNoteEl = (0, shared.$)("#update-note");
    const hasUpdate = Boolean(updNoteEl && !updNoteEl.hidden && !updNoteEl.classList.contains("is-updating") && !updNoteEl.classList.contains("is-failed") && !updNoteEl.classList.contains("is-done"));
    if (footEl && typeof shared.renderHaPopFooterHTML === "function") {
      const footView = shared.renderHaPopFooterHTML(st, hasUpdate);
      footEl.classList.toggle("is-progress", Boolean(footView.progress));
      footEl.innerHTML = footView.html;
    } else {
      const verEl = (0, shared.$)("#ha-pop-ver");
      if (verEl) {
        const verText = st.primary?.version || shared.lastDevices?.hub?.version || "";
        verEl.innerHTML = `<span>${esc(verText)}</span>${hasUpdate ? `<button type="button" class="ha-pop-ver-new" data-ha-act="pop-goto-machines">${esc(t("side.updateNote"))}</button>` : ""}`;
      }
    }

    // Focus preservation (R1 P2-2): never steal keyboard focus if user Tabbed to another live control inside #ha-pop
    if (otherOpenDialogAbove(pop)) return;
    const cur = document.activeElement;
    const lostFocus = !cur || cur === document.body || !pop.contains(cur);
    if (wasInPop && prevFocus !== pop) {
      let nextTarget = null;
      if (prevId) nextTarget = pop.querySelector(`#${CSS.escape(prevId)}:not([disabled])`);
      if (!nextTarget && prevAct) nextTarget = pop.querySelector(`[data-ha-act="${prevAct}"]:not([disabled])`);
      if (nextTarget) {
        if (nextTarget !== document.activeElement) {
          try { nextTarget.focus({ preventScroll: true }); } catch {}
        }
        return;
      }
    }
    if (wasInPop || lostFocus) {
      const first = pop.querySelector('button:not([disabled]), [href], [tabindex]:not([tabindex="-1"])') || pop;
      try { first.focus({ preventScroll: true }); } catch {}
    }
  }

  function openHaPopover(triggerEl) {
    lastPopTrigger = triggerEl || (0, shared.$)("#nav-devices");
    popOpen = true;
    const tip = (0, shared.$)("#version-tip");
    if (tip) tip.hidden = true;
    syncHaFooterStatus();
    renderHaPopover();
    void loadHAStatus({ refresh: true, force: true });
    if (typeof shared.trackOverlay === "function") {
      shared.trackOverlay((0, shared.$)("#ha-pop"), () => renderHaPopover(), () => closeHaPopover(false));
    }
  }

  function closeHaPopover(restoreFocus = false) {
    if (!popOpen) return;
    if (popMenuOpen()) (0, shared.closeMenus)();
    popOpen = false;
    const pop = (0, shared.$)("#ha-pop");
    const scrim = (0, shared.$)("#ha-pop-scrim");
    syncHaPopDialogMode(pop, scrim);
    if (typeof shared.untrackOverlay === "function" && pop) shared.untrackOverlay(pop);
    syncHaFooterStatus();
    if (restoreFocus && lastPopTrigger) {
      try { lastPopTrigger.focus({ preventScroll: true }); } catch {}
    }
  }

  const haPopEl = (0, shared.$)("#ha-pop");
  if (haPopEl) {
    let popBackdropDown = false;
    haPopEl.addEventListener("cancel", (e) => {
      e.preventDefault();
      if (popMenuOpen()) (0, shared.closeMenus)();
      else closeHaPopover(true);
    });
    haPopEl.addEventListener("pointerdown", (e) => {
      if (!haSheetMQ.matches || e.target !== haPopEl) { popBackdropDown = false; return; }
      const r = haPopEl.getBoundingClientRect();
      popBackdropDown = e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    });
    haPopEl.addEventListener("click", (e) => {
      if (!haSheetMQ.matches || e.target !== haPopEl || popMenuOpen()) return;
      const r = haPopEl.getBoundingClientRect();
      const outside = e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
      if (outside && (popBackdropDown || e.detail === 0)) closeHaPopover(true);
      popBackdropDown = false;
    });
    haPopEl.addEventListener("close", () => {
      // Dialog "close" fires asynchronously after pop.close(); during a breakpoint
      // modal <-> non-modal switch the dialog is already re-opened synchronously.
      if (popOpen && !haPopEl.open) closeHaPopover(true);
    });
  }
  haSheetMQ.addEventListener?.("change", () => {
    if (!popOpen) return;
    syncHaPopDialogMode((0, shared.$)("#ha-pop"), (0, shared.$)("#ha-pop-scrim"));
  });

  // ───────────────────────────── Footer Status & Top Alert Bar
  function syncHaFooterStatus() {
    const anchor = (0, shared.$)("#nav-devices");
    const dot = (0, shared.$)("#conn");
    const text = (0, shared.$)("#herdr-status");
    const shortText = (0, shared.$)("#herdr-status-short");
    if (!anchor || !dot) return;
    anchor.setAttribute("aria-haspopup", "dialog");
    anchor.setAttribute("aria-expanded", String(popOpen));
    anchor.classList.toggle("active", popOpen || shared.view === "devices");
    anchor.classList.remove("is-bad", "is-info");

    const st = haStatus;
    if (!outageActive && (!st || (!hasHaAlert(st) && (st.mode === "single" || st.sys === "healthy" || st.sys === "single")))) {
      if (typeof shared.syncConnUpdateFooterUI === "function") shared.syncConnUpdateFooterUI();
      return;
    }
    anchor.classList.remove("is-attn");

    const machines = st?.machines || [];
    const on = machines.filter((m) => m.online).length;
    const total = machines.length;
    const warm = st ? activeWarmOf(st) : null;
    const sbName = warm?.name || "";

    if (outageActive) {
      dot.className = "conn bad";
      anchor.classList.add("is-bad");
      if (text) text.textContent = t("haFoot.down");
      if (shortText) shortText.textContent = t("haFoot.downShort");
    } else if (st.sys === "lagging") {
      dot.className = "conn off";
      anchor.classList.add("is-attn");
      if (text) text.textContent = t("haFoot.lagging", { on, total });
      if (shortText) shortText.textContent = t("haFoot.laggingShort");
    } else if (isUnfinished(st)) {
      dot.className = "conn off";
      anchor.classList.add("is-attn");
      if (text) text.textContent = t("ha.unfinishedTitle");
      if (shortText) shortText.textContent = t("haFoot.unfinishedShort");
    } else if (st.sys === "switching") {
      dot.className = "conn info";
      anchor.classList.add("is-info");
      if (text) text.textContent = t("haFoot.switchingTo", { to: st.failover?.to_name || sbName });
      if (shortText) shortText.textContent = t("haFoot.switchingShort");
    } else if (st.sys === "standby") {
      dot.className = "conn off";
      anchor.classList.add("is-attn");
      if (text) text.textContent = onOtherHub(st) ? t("ha.pillStandby", { standby: sbName }) : t("haFoot.standby", { standby: sbName, on, total });
      if (shortText) shortText.textContent = t("haFoot.standbyShort", { standby: sbName });
    }
    if (typeof shared.syncFoldFooterPill === "function") shared.syncFoldFooterPill();
  }

  const openStandbyBtn = (st) => st.standby_url ? actButton(["open-standby", t("ha.btnOpenStandby")]) : "";
  function standbyRowHTML(st, acts, cls = "") {
    const warm = activeWarmOf(st);
    const on = (st.machines || []).filter((m) => m.online).length;
    const total = (st.machines || []).length;
    const reason = shared.drillShort?.(st)
      || (onOtherHub(st) ? t("haBanner.readOnlyHere") : t("haBanner.standbyReason", { on, total, ms: warm?.latency_ms || 1 }));
    const line = drillRunning(st) ? " data-drill-short" : "";
    return `<div class="ha-ta-row warn${cls}">
        <span class="ha-ta-ico">${ico("triangle-alert")}</span>
        <div class="ha-ta-main">
          <span class="ha-ta-title">${esc(t("haBanner.standbyTitle", { standby: warm?.name || st.lease?.holder || "" }))}</span>
          <span class="ha-ta-reason"${line}>${esc(reason)}</span>
        </div>
        <div class="ha-ta-acts">${acts}</div>
      </div>`;
  }

  shared.narrowMQ?.addEventListener("change", renderHaTopAlert);
  function renderHaTopAlert() {
    const st = haStatus;
    if (!st) return;
    const alert = (0, shared.$)("#ha-router-alert");
    if (alert) {
      const away = onOtherHub(st);
      const incident = away ? ["away", st.active_warm_id, st.lease?.epoch]
        : canVerifyRouter(st) ? ["router", st.router.read_only, st.router.error] : null;
      const notice = globalThis.duomuInlineNotice?.("ha-router", incident);
      const closeBtn = notice?.button || "";
      alert.hidden = !incident || notice?.hidden;
      const narrow = shared.narrow?.();
      alert.innerHTML = alert.hidden ? "" : away ? standbyRowHTML(st, openStandbyBtn(st) + closeBtn) : `<div class="ha-ta-row warn">
        <span class="ha-ta-ico">${ico("triangle-alert")}</span>
        ${narrow ? '<button type="button" class="ha-ta-main banner-detail touch-hit"><span class="banner-label">' : '<div class="ha-ta-main">'}
          <span class="ha-ta-title">${esc(t(st.router.read_only ? "ha.routerAlert" : "ha.routerSyncAlert"))}</span>
          ${st.router.error ? `<span class="ha-ta-reason">${esc(st.router.error)}</span>` : ""}
        ${narrow ? "</span></button>" : "</div>"}
        <div class="ha-ta-acts">
          <button type="button" class="btn small" data-ha-act="pop-goto-connect">${esc(t("haBanner.gotoConnect"))}</button>
          ${closeBtn}
        </div>
      </div>`;
    }
    const slot = (0, shared.$)("#dev-top-alert");
    if (!slot) return;
    const warm = activeWarmOf(st);
    if (warm && preparing(st) && !drillRunning(st)) {
      slot.innerHTML = `<div class="ha-ta-row info" role="status">
        <span class="ha-ta-ico">${ico("loader-circle")}</span>
        <div class="ha-ta-main"><span class="ha-ta-title">${esc(t("ha.preparingWritable"))}</span></div>
      </div>`;
      slot.hidden = false;
      return;
    }
    let blocked = null;
    if (st?.boot_load_error) blocked = ["ha.alertBootLoadTitle", t("ha.alertBootLoad"), " unfinished"];
    else if (st?.boot_wait) blocked = ["ha.waitTitle", bootWaitText(st), " unfinished"];
    else if (st?.config_lost || st?.role === "unknown") blocked = ["ha.waitTitle", t("ha.waitConfig"), " unfinished"];
    else if (st?.auto_wait_reason) blocked = ["ha.alertAutoWaitTitle", t("ha.alertAutoWait"), " unfinished"];
    else if (st?.sys === "healthy" && warm && st.votes?.on && st.votes.blocked) {
      const voter = (st.machines || []).find((m) => m.id === st.votes.machine_id)?.name || st.votes.machine_id;
      blocked = ["ha.blockedTitle", t(st.votes.blocked === "address" ? "ha.blockedAddress" : "ha.blockedVoter", { voter, standby: warm.name }), ""];
    }
    const incident = blocked || (warm && ["lagging", "switching", "standby"].includes(st.sys))
      ? [st.sys, st.active_warm_id, st.lease?.epoch, st.boot_wait?.reason, st.boot_load_error, st.config_lost, st.role, st.auto_wait_reason,
        st.votes?.blocked, st.votes?.machine_id,
        st.failover?.state, st.failover?.action, st.failover?.standby_role, st.failover?.standby_old, st.failover?.step,
        warm?.reachable, warm?.synced] : null;
    const notice = globalThis.duomuInlineNotice?.("ha-devices", incident);
    if (!incident || notice?.hidden) {
      slot.innerHTML = "";
      slot.hidden = true;
      return;
    }
    const closeBtn = notice?.button || "";
    if (blocked) {
      const [title, reason, cls] = blocked;
      slot.innerHTML = `<div class="ha-ta-row warn${cls}">
        <span class="ha-ta-ico">${ico("triangle-alert")}</span>
        <div class="ha-ta-main">
          <span class="ha-ta-title">${esc(t(title))}</span>
          <span class="ha-ta-reason">${esc(reason)}</span>
        </div>
        <div class="ha-ta-acts">${closeBtn}</div>
      </div>`;
      slot.hidden = false;
      return;
    }
    let html = "";
    if (st.sys === "lagging") {
      const lagThreshold = st.lag_threshold_sec > 0 ? st.lag_threshold_sec : 180;
      const isUnsynced = warm.synced === false || (warm.sync_lag_sec ?? 0) < 0;
      const lagSec = warm.sync_lag_sec ?? 0;
      const lagTitle = !warm.reachable
        ? t("haBanner.unreachableTitle", { standby: warm.name })
        : isUnsynced
          ? t("haBanner.unsyncedTitle", { standby: warm.name })
          : t("haBanner.lagTitle", { standby: warm.name, sec: lagSec });
      const lagReason = !warm.reachable
        ? t("haBanner.unreachableReason")
        : !isUnsynced && lagSec > lagThreshold
          ? t("haBanner.lagReason", { threshold: lagThreshold })
          : "";
      html = `<div class="ha-ta-row warn">
        <span class="ha-ta-ico">${ico("triangle-alert")}</span>
        <div class="ha-ta-main">
          <span class="ha-ta-title">${esc(lagTitle)}</span>
          ${lagReason ? `<span class="ha-ta-reason">${esc(lagReason)}</span>` : ""}
        </div>
        <div class="ha-ta-acts">
          <button type="button" class="btn small" data-ha-act="health-check"${probingHealth ? ' aria-busy="true" disabled' : ""}>${esc(probingHealth ? t("ha.checking") : t("ha.btnCatchup"))}</button>
          ${closeBtn}
        </div>
      </div>`;
    } else if (isUnfinished(st)) {
      html = `<div class="ha-ta-row warn unfinished">
        <span class="ha-ta-ico">${ico("triangle-alert")}</span>
        <div class="ha-ta-main">
          <span class="ha-ta-title">${esc(t("ha.unfinishedTitle"))}</span>
          <span class="ha-ta-reason">${esc(unfinishedText(st))}</span>
        </div>
        <div class="ha-ta-acts">${unfinishedActs(st).map(actButton).join("")}${closeBtn}</div>
      </div>`;
    } else if (st.sys === "switching") {
      const step = st.failover?.step || 1;
      const title = drillRunning(st) ? shared.drillLine(st)
        : t("haBanner.switchingTitle", { to: st.failover?.to_name || warm.name, phase: t(`haPhase.${step}`) });
      html = `<div class="ha-ta-row info">
        <span class="ha-ta-ico">${ico("loader-circle")}</span>
        <div class="ha-ta-main">
          <span class="ha-ta-title">${esc(title)}</span>
        </div>
        <div class="ha-ta-acts">
          <button type="button" class="btn small" data-ha-act="open-pop">${esc(t("haBanner.viewProgress"))}</button>
          ${closeBtn}
        </div>
      </div>`;
    } else if (st.sys === "standby") {
      html = standbyRowHTML(st, (onOtherHub(st) ? openStandbyBtn(st) : "") + (switchUnderWay(st) ? "" : actButton(["ask-failback", t("ha.btnBackPrimary")]) + closeBtn), " standby");
    }
    slot.innerHTML = html;
    slot.hidden = !html;
  }

  // ───────────────────────────── Outage Recovery Shell (with 4-step Cold Backup Guide)
  function fmtClock(sec) {
    const s = Math.max(0, Math.floor(sec));
    return `${String(Math.floor(s / 60)).padStart(2, "0")}:${String(s % 60).padStart(2, "0")}`;
  }

  function setHaOutageActive(active) {
    const next = !!active;
    if (next === outageActive) return;
    const cached = haStatus || readCachedHA();
    if (next && (!cached || cached.mode !== "ha")) return;
    outageActive = next;
    if (outageActive) {
      outageSince = Date.now();
      outageAttempt = 1;
      outagePromotedURL = "";
      outagePromoteErr = "";
      clearInterval(outageTimer);
      outageTimer = setInterval(() => {
        if (!outageActive) return;
        outageAttempt += 1;
        renderHaRecoveryShell();
      }, 5000);
    } else {
      clearInterval(outageTimer);
      outageTimer = null;
      outagePromoting = false;
      outagePromotedURL = "";
      outagePromoteErr = "";
    }
    renderHaRecoveryShell();
    if (outageActive) syncHaFooterStatus(); else shared.renderSide?.();
  }

  function renderHaRecoveryShell() {
    const shell = (0, shared.$)("#ha-recovery-shell");
    if (!shell) return;
    if (!outageActive) {
      shell.hidden = true;
      shell.innerHTML = "";
      return;
    }
    const st = haStatus || readCachedHA();
    if (!st || st.mode !== "ha") {
      shell.hidden = true;
      shell.innerHTML = "";
      return;
    }
    const warm = activeWarmOf(st);
    const cold = st.cold || {};
    const pName = st.primary?.name || st.cold_recovery?.primary_name || "hub";
    const pHost = st.primary?.host || st.cold_recovery?.primary_host || hostOfUrl(location.origin);
    const sbName = warm?.name || st.cold_recovery?.standby_name || "";
    const sbHost = warm ? hostOfUrl(warm.url) : (st.cold_recovery?.standby_host || "");
    const graceMin = st.grace_min ?? 10;
    const elapsedSec = Math.max(0, Math.floor((Date.now() - outageSince) / 1000));
    const clock = fmtClock(elapsedSec);
    const thresholdSec = graceMin * 60;
    const pct = thresholdSec > 0 ? Math.min(100, Math.max(8, Math.round((elapsedSec / thresholdSec) * 100))) : 35;
    const acquiring = graceMin > 0 && elapsedSec >= thresholdSec;
    const coldName = cold.machine_name || st.cold_recovery?.cold_machine || "";
    const overdue = isColdOverdue(st);
    const coldWhen = formatColdWhen(cold.last_ok_at, overdue);

    const descText = acquiring
      ? t("haRec.descWarmAcquiring", { min: graceMin, standby: sbName })
      : graceMin > 0
        ? t("haRec.descWarmAuto", { min: graceMin })
        : t("haRec.descWarmManual", { standby: sbName });

    const standbyPart = sbName ? t("haRec.coldStep1Standby", { standby: sbName }) : "";
    const chev = ico("chevron-down");
    const warmWasOpen = !!shell.querySelector("#ha-rec-warm-guide[open]");
    const coldWasOpen = !!shell.querySelector("#ha-rec-cold-guide[open]");

    shell.hidden = false;
    shell.innerHTML = `
      <div class="ha-recovery-panel">
        <div class="boot-logo" aria-hidden="true">
          <svg viewBox="0 0 64 64" focusable="false" aria-hidden="true">
            <path d="M 11.28 21.24 C 13.78 20.23 16.89 22.08 18.23 25.38 C 19.56 28.69 18.61 32.18 16.11 33.19 C 13.61 34.21 10.50 32.35 9.16 29.05 C 7.83 25.75 8.78 22.25 11.28 21.24 Z"/>
            <path d="M 24.40 10.54 C 27.19 10.15 29.87 12.83 30.39 16.52 C 30.91 20.22 29.07 23.53 26.28 23.93 C 23.50 24.32 20.82 21.64 20.30 17.94 C 19.78 14.24 21.62 10.93 24.40 10.54 Z"/>
            <path class="boot-logo-coral" d="M 39.60 10.54 C 42.38 10.93 44.22 14.24 43.70 17.94 C 43.18 21.64 40.50 24.32 37.72 23.93 C 34.93 23.53 33.09 20.22 33.61 16.52 C 34.13 12.83 36.81 10.15 39.60 10.54 Z"/>
            <path d="M 52.72 21.24 C 55.22 22.25 56.17 25.75 54.84 29.05 C 53.50 32.35 50.39 34.21 47.89 33.19 C 45.39 32.18 44.44 28.69 45.77 25.38 C 47.11 22.08 50.22 20.23 52.72 21.24 Z"/>
            <path d="M 32.00 30.75 C 39.70 30.75 46.98 36.99 46.98 44.27 C 46.98 49.26 43.23 52.38 38.66 52.38 C 35.95 52.38 34.08 50.93 32.00 50.93 C 29.92 50.93 28.05 52.38 25.34 52.38 C 20.77 52.38 17.02 49.26 17.02 44.27 C 17.02 36.99 24.30 30.75 32.00 30.75 Z"/>
          </svg>
        </div>
        <div class="ha-recovery-head">
          <h2>${esc(t("haRec.title", { primary: pName }))}</h2>
          <p>${esc(descText)}</p>
        </div>
        <div class="ha-rec-progress">
          <div class="ha-rec-progress-top">
            <span>${esc(t("haRec.autoRetry", { attempt: outageAttempt, clock }))}</span>
            <span class="muted">${esc(acquiring ? t("haRec.graceReached", { min: graceMin }) : graceMin > 0 ? t("haRec.graceWindow", { min: graceMin }) : t("haRec.manualModeTag"))}</span>
          </div>
          <div class="ha-rec-progress-bar"><i style="width:${pct}%"></i></div>
        </div>
        <div class="ha-recovery-card">
          <div class="ha-recovery-row">
            <span class="ha-recovery-row-l">
              <span class="dot bad"></span>
              <span class="ha-recovery-row-l-text">
                <span class="ha-recovery-row-l-name">${esc(pName)}</span>
                <span class="ha-recovery-row-l-host">${esc(pHost)}</span>
              </span>
            </span>
            <span class="ha-recovery-row-r bad">${esc(t("haRec.primaryTimeout", { clock }))}</span>
          </div>
          ${warm ? `
          <div class="ha-recovery-row">
            <span class="ha-recovery-row-l">
              <span class="dot ${acquiring ? "working" : "offline"}"></span>
              <span class="ha-recovery-row-l-text">
                <span class="ha-recovery-row-l-name">${esc(sbName)}</span>
                <span class="ha-recovery-row-l-host">${esc(sbHost)}</span>
              </span>
            </span>
            <span class="ha-recovery-row-r attn">${esc(acquiring ? t("haRec.standbyAcquiring") : t("haRec.standbyWarm", { sec: warm.sync_lag_sec || 0 }))}</span>
          </div>` : ""}
          ${coldName ? `
          <div class="ha-recovery-row">
            <span class="ha-recovery-row-l">
              <span class="dot idle"></span>
              <span class="ha-recovery-row-l-text">
                <span class="ha-recovery-row-l-name">${esc(coldName)}</span>
                <span class="ha-recovery-row-l-host">${esc(cold.backup_dir || "~/.duomu-cold-backup")}</span>
              </span>
            </span>
            <span class="ha-recovery-row-r${overdue ? " attn" : ""}">${esc(t("haRec.coldStatus", { when: coldWhen }))}</span>
          </div>` : ""}
        </div>
        <div class="ha-recovery-actions">
          ${outagePromoteErr ? `<p class="ha-kv bad" id="ha-rec-promote-err">${esc(outagePromoteErr)}</p>` : ""}
          ${outagePromotedURL ? `<p class="ha-kv ok" id="ha-rec-promoted-ok">${esc(t("haRec.promotedDone", { standby: sbName }))}</p>` : ""}
          <div class="ha-recovery-actions-row">
            ${outagePromotedURL
              ? `<a class="btn primary" id="ha-rec-open-standby" href="${esc(outagePromotedURL)}" rel="noopener">${esc(t("haRec.btnLocalStandby", { standby: sbName }))}</a>`
              : warm
                ? `<button type="button" class="btn primary danger" data-ha-act="rec-promote"${outagePromoting ? ' disabled aria-busy="true"' : ""}>${esc(outagePromoting ? t("haRec.btnPromoteBusy") : t("haRec.btnPromote"))}</button>`
                : ""}
            <button type="button" class="btn" data-ha-act="rec-retry">${esc(t("haRec.btnRetryPrimary"))}</button>
          </div>
          ${warm ? `
          <details class="ha-rec-manual" id="ha-rec-warm-guide"${warmWasOpen ? " open" : ""}>
            <summary><span>${esc(t("haRec.warmSummary"))}</span>${chev}</summary>
            <div class="ha-rec-guide-body">
              <ol class="ha-rec-guide-list">
                <li>${esc(t("haRec.warmStep1", { primary: pName }))}</li>
                <li>${esc(t("haRec.warmStep2", { standby: sbName }))}</li>
                <li>${esc(t("haRec.warmStep3", { host: sbHost }))}</li>
              </ol>
            </div>
          </details>` : ""}
          ${coldName ? `
          <details class="ha-rec-manual" id="ha-rec-cold-guide"${coldWasOpen ? " open" : ""}>
            <summary><span>${esc(t("haRec.coldSummary", { cold: coldName, when: coldWhen }))}</span>${chev}</summary>
            <div class="ha-rec-guide-body">
              <ol class="ha-rec-guide-list">
                <li>${esc(t("haRec.coldStep1", { primary: pName, standbyPart }))}</li>
                <li>${esc(t("haRec.coldStep2", { cold: coldName }))}</li>
                <li>${esc(t("haRec.coldStep3"))}</li>
                <li>${esc(t("haRec.coldStep4", { host: pHost }))}</li>
              </ol>
            </div>
          </details>` : ""}
        </div>
      </div>`;
  }

  // ───────────────────────────── Actions
  async function runWarmFormProbe() {
    const parsed = normalizeWarmUrl(warmForm.url);
    if (!parsed) {
      (0, shared.toast)(t("ha.warmNeedUrl"), "attn");
      return;
    }
    invalidateWarmProbe();
    const epoch = warmForm.probeEpoch;
    const ctrl = new AbortController();
    warmForm.probeAbort = ctrl;
    warmForm.probeState = "probing";
    warmForm.probeUrl = parsed.cleanUrl;
    rerenderHaCardInPlace();

    try {
      const res = await (0, shared.api)("/api/ha/warm/probe", {
        body: { url: parsed.cleanUrl },
        signal: ctrl.signal,
      });
      if (epoch !== warmForm.probeEpoch || normalizeWarmUrl(warmForm.url)?.cleanUrl !== parsed.cleanUrl) return;
      if (res.reachable) {
        warmForm.probeState = "ok";
        warmForm.probeMs = res.latency_ms || 1;
        (0, shared.toast)(t("ha.warmProbeOk", { ms: warmForm.probeMs }));
      } else {
        warmForm.probeState = "fail";
        (0, shared.toast)(t("ha.warmProbeFail"), "attn");
      }
      rerenderHaCardInPlace();
    } catch (err) {
      if (ctrl.signal.aborted || epoch !== warmForm.probeEpoch) return;
      warmForm.probeState = "fail";
      (0, shared.toast)(err.message || t("ha.warmProbeFail"), "attn");
      rerenderHaCardInPlace();
    }
  }

  function classifyWarmSaveError(err) {
    const msg = String(err?.message || "").trim();
    const code = String(err?.code || err?.data?.code || "").trim();
    if (err?.data?.owner) return t("ha.warmSaveErrOwned", { owner: err.data.owner });
    if (code === "standby_old") return t("ha.warmSaveErrOld");
    if (code === "ha_fenced" || /\bfenced\b/i.test(msg)) {
      return t("ha.warmSaveErrFenced");
    }
    if (code === "ha_peer_auth" || /standby peer authentication|HA peer token|peer token/i.test(msg)) {
      return t("ha.warmSaveErrAuth");
    }
    if (/must use https:\/\/|plaintext http:\/\//i.test(msg)) {
      return t("ha.warmSaveErrHttps");
    }
    if (code === "ha_lease_unavailable" || /exclusive HA lease arbiter|lease arbiter|arbiter unavailable/i.test(msg)) {
      return t("ha.warmSaveErrArbiter");
    }
    if (err?.status === 409) {
      if (/changed concurrently|stale/i.test(msg)) return t("ha.warmSaveErrStale");
      if (/holds active lease|fail back/i.test(msg)) return t("ha.warmSaveErrLeaseLocked");
      if (msg) return t("ha.warmSaveErrOther", { err: msg });
      return t("ha.warmSaveErrConflict");
    }
    if (msg) return t("ha.warmSaveErrOther", { err: msg });
    return t("ha.warmSaveFailed");
  }

  // changeWarm sends a change of the standby in use. If the old one cannot
  // confirm that it will not take over, a person has to: null when they do not.
  async function changeWarm(send) {
    try {
      return await send({});
    } catch (err) {
      if (err?.data?.code !== "old_standby") throw err;
      const standby = err.data.standby;
      const ok = await (0, shared.ask)({
        title: t("haConfirm.oldStandbyTitle", { standby }),
        text: t("haConfirm.textOldStandby", { standby }),
        ok: t("haConfirm.okOldStandby"),
        warn: true,
      });
      return ok ? send({ old_standby_off: true }) : null;
    }
  }

  async function submitWarmForm() {
    const st = effectiveStatus();
    const name = String(warmForm.name || "").trim();
    if (!name) {
      (0, shared.toast)(t("ha.warmNeedName"), "attn");
      return;
    }
    const parsed = normalizeWarmUrl(warmForm.url);
    if (!parsed) {
      (0, shared.toast)(t("ha.warmNeedUrl"), "attn");
      return;
    }
    if (warmForm.probeState === "probing") {
      (0, shared.toast)(t("ha.warmProbeWait"), "attn");
      return;
    }
    if (warmForm.probeState === "fail" && warmForm.probeUrl === parsed.cleanUrl) {
      (0, shared.toast)(t("ha.warmProbeBlockSave"), "attn");
      return;
    }
    const dup = (st.warm_standbys || []).find((w) => w.id !== warmForm.editId && w.name.toLowerCase() === name.toLowerCase());
    if (dup) {
      (0, shared.toast)(t("ha.warmDupName", { name }), "attn");
      return;
    }
    const btn = (0, shared.$)("#warm-save-btn");
    if (btn) { btn.disabled = true; btn.setAttribute("aria-busy", "true"); }
    try {
      const isEdit = warmForm.mode === "edit" && warmForm.editId;
      const editId = warmForm.editId;
      const res = await changeWarm((off) => isEdit
        ? (0, shared.api)(`/api/ha/warm/${encodeURIComponent(editId)}`, { method: "PUT", body: { name, url: parsed.cleanUrl, ...off } })
        : (0, shared.api)("/api/ha/warm", { method: "POST", body: { name, url: parsed.cleanUrl, enable: true, ...off } }));
      if (!res) return;
      invalidateWarmProbe();
      warmForm.open = false;
      applyHAStatus(res.status);
      rerenderHaCardInPlace();
      if (isEdit) (0, shared.toast)(t("ha.warmUpdatedToast", { name }));
      else (0, shared.toast)(t("ha.warmSavedToast", { name, ms: res.standby?.latency_ms || 1 }));
    } catch (err) {
      if (err?.status === 401) return;
      const isProbeFail = err?.status === 422 || err?.data?.reachable === false;
      if (isProbeFail) {
        warmForm.probeState = "fail";
        warmForm.probeUrl = parsed.cleanUrl;
        rerenderHaCardInPlace();
        (0, shared.toast)(t("ha.warmProbeBlockSave"), "attn");
      } else {
        (0, shared.toast)(classifyWarmSaveError(err), "attn");
      }
    } finally {
      if (btn && btn.isConnected) { btn.disabled = false; btn.removeAttribute("aria-busy"); }
    }
  }

  async function runHealthCheck() {
    if (probingHealth) return;
    const st = effectiveStatus();
    const wasLagging = st.sys === "lagging";
    const wasStandby = st.sys === "standby";
    probingHealth = true;
    syncHaUI();
    try {
      const res = await (0, shared.api)("/api/ha/health-check", { method: "POST", body: {} });
      probingHealth = false;
      applyHAStatus(res.status);
      const warm = activeWarmOf(res.status);
      if (wasLagging) (0, shared.toast)(t("ha.catchupToast", { sec: warm?.sync_lag_sec || 0, ms: warm?.latency_ms || 1 }));
      else if (wasStandby) (0, shared.toast)(t("ha.probeStandbyToast", { standby: warm?.name || "", ms: warm?.latency_ms || 1, primary: res.status?.primary?.name || "hub" }));
      else (0, shared.toast)(t("ha.probeOkToast", { standby: warm?.name || "", ms: warm?.latency_ms || 1, sec: warm?.sync_lag_sec || 0 }));
    } catch (err) {
      probingHealth = false;
      syncHaUI();
      (0, shared.toast)(err.message || t("ha.warmProbeFail"), "attn");
    }
  }

  // Dedicated out-of-band isolation confirmation modal (used ONLY when no
  // exclusive lease arbiter is configured so out_of_band_fenced:true can NEVER
  // be constructed from a generic cutover confirmation).
  function ensureOobDialog() {
    let dlg = document.querySelector("#ha-oob-dlg");
    if (!dlg) {
      dlg = document.createElement("dialog");
      dlg.id = "ha-oob-dlg";
      dlg.className = "sheet ha-oob-sheet";
      dlg.setAttribute("aria-labelledby", "ha-oob-title");
      document.body.append(dlg);
    }
    return dlg;
  }

  function clearClosedOobDialog() {
    const dlg = document.querySelector("#ha-oob-dlg");
    if (dlg && !dlg.open) dlg.innerHTML = "";
  }

  function askOutOfBandIsolation({ primary, standby }) {
    const dlg = ensureOobDialog();
    if (dlg.open) dlg.close("");
    dlg.innerHTML = `
      <form method="dialog">
        <header class="sheet-head">
          <h3 id="ha-oob-title">${esc(t("haOob.title"))}</h3>
        </header>
        <div class="sheet-body ha-oob-body">
          <p class="ha-oob-desc">${esc(t("haOob.desc", { primary, standby }))}</p>
          <label class="ha-oob-check" for="ha-oob-check">
            <input type="checkbox" id="ha-oob-check">
            <span>${esc(t("haOob.check", { primary }))}</span>
          </label>
        </div>
        <footer class="sheet-foot ha-oob-foot">
          <button type="button" class="btn" id="ha-oob-cancel" data-ha-oob-cancel>${esc(t("common.cancel"))}</button>
          <button type="submit" class="btn primary danger" id="ha-oob-ok" value="ok" disabled>${esc(t("haOob.ok", { standby }))}</button>
        </footer>
      </form>`;
    const chk = dlg.querySelector("#ha-oob-check");
    const okBtn = dlg.querySelector("#ha-oob-ok");
    const cancelBtn = dlg.querySelector("#ha-oob-cancel");
    chk.addEventListener("change", () => {
      okBtn.disabled = !chk.checked;
    });
    cancelBtn.addEventListener("click", () => dlg.close(""));
    dlg.returnValue = "";
    dlg.showModal();
    chk.focus({ preventScroll: true });
    return new Promise((resolve) => {
      const onBackdrop = (e) => {
        if (e.target === dlg) dlg.close("");
      };
      dlg.addEventListener("click", onBackdrop);
      dlg.addEventListener("close", () => {
        dlg.removeEventListener("click", onBackdrop);
        const attested = dlg.returnValue === "ok" && !!chk.checked;
        dlg.innerHTML = "";
        resolve(attested ? { confirmed: true, out_of_band_fenced: true } : null);
      }, { once: true });
    });
  }

  async function askHASwitch(options) {
    const ok = await (0, shared.ask)(options);
    // A redraw under the dialog may have replaced the original menu button.
    if (!ok && popOpen) (0, shared.$)("#ha-pop-more")?.focus({ preventScroll: true });
    return ok;
  }

  async function runFailoverAction(action) {
    const st = effectiveStatus();
    const warm = activeWarmOf(st);
    const pName = st.primary?.name || "hub";
    const sbName = warm?.name || "";
    if (action !== "promote" && (switchRequested || switchUnderWay(st))) return;
    if (action === "drill" && st.sys === "lagging") {
      (0, shared.toast)(t("ha.needCatchup", { standby: sbName }), "attn");
      return;
    }
    const isBack = action === "failback";
    const isPromote = action === "promote";
    const cached = haStatus || readCachedHA() || st;
    const hasArbiter = !!cached?.has_arbiter;
    let outOfBandFenced = false;

    const standbyBase = String(warm?.url || cached?.standby_url || "").replace(/\/+$/, "");
    const askStandby = async (path, body) => {
      const outageTok = String(cached?.outage_promote_token || "");
      const resp = await fetch(standbyBase + path, {
        method: "POST",
        credentials: "omit",
        headers: {
          "Content-Type": "application/json",
          ...(outageTok ? { "X-Duomu-Outage-Token": outageTok } : {}),
        },
        body: JSON.stringify(body),
      });
      const data = await resp.json().catch(() => ({}));
      if (resp.ok && data.ok) return data;
      const err = new Error(data.wait_sec ? t("haRec.promoteWait", { standby: sbName, sec: data.wait_sec })
        : data.code === "stale_ticket" ? t("haRec.promoteChanged", { standby: sbName })
        : data.code === "unpaired" ? t("haRec.promoteUnpaired", { standby: sbName })
        : data.error || `HTTP ${resp.status}`);
      err.status = resp.status;
      throw err;
    };
    let ticket = "";
    if (isPromote) {
      // What is confirmed below holds for the standby as it is now.
      try {
        if (!standbyBase) throw new Error(t("haRec.promoteNoStandby"));
        ticket = (await askStandby("/api/ha/outage-ticket", {})).ticket;
      } catch (err) {
        if (err.status !== 404 && err.status !== 405) { // an older standby has no tickets
          outagePromoteErr = err.message;
          renderHaRecoveryShell();
          (0, shared.toast)(err.message, "attn");
          return;
        }
      }
      if (hasArbiter) {
        const ok = await (0, shared.ask)({
          title: t("haConfirm.promoteTitle", { standby: sbName }),
          text: t("haConfirm.textPromoteArbiter", { primary: pName, standby: sbName }),
          ok: t("haConfirm.okPromote"),
          warn: true,
        });
        if (!ok) return;
      } else {
        const oob = await askOutOfBandIsolation({ primary: pName, standby: sbName });
        if (!oob || oob.out_of_band_fenced !== true) return;
        outOfBandFenced = true;
      }
    } else {
      const ok = await askHASwitch({
        title: isBack ? t("haConfirm.backPrimaryTitle", { primary: pName })
          : t("haConfirm.switchTitle"),
        text: (isBack ? (st.sys === "standby" ? t("haConfirm.textBackPrimary", { primary: pName, standby: sbName }) : "") + t("haConfirm.textSwitch")
          : t("haConfirm.textToStandby")) + (shared.uploadNote?.() || ""),
        ok: isBack ? t("haConfirm.okBackPrimary")
          : t("haConfirm.okToStandby"),
        warn: true,
      });
      if (!ok) return;
    }

    if (isPromote) {
      outagePromoting = true;
      outagePromoteErr = "";
      renderHaRecoveryShell();
    }
    try {
      if (isPromote) {
        let data = await askStandby("/api/ha/outage-promote", {
          action: "promote", ticket, ...(outOfBandFenced ? { out_of_band_fenced: true } : {}),
        });
        if (data.restarting && data.op_id) {
          const opId = data.op_id;
          const deadline = Date.now() + 25_000;
          let ticket2 = "";
          let lastErr = null;
          while (Date.now() < deadline) {
            await new Promise((r) => (globalThis.setTimeout ? globalThis.setTimeout(r, 300) : r()));
            try {
              const tr = await askStandby("/api/ha/outage-ticket", {});
              if (tr?.ticket) {
                ticket2 = tr.ticket;
                break;
              }
            } catch (err) {
              lastErr = err;
              if (err.status && err.status !== 503 && err.status < 500) throw err;
            }
          }
          if (!ticket2) throw (lastErr || new Error(t("ha.warmProbeFail")));
          data = await askStandby("/api/ha/outage-promote", {
            action: "promote", ticket: ticket2, op_id: opId, ...(outOfBandFenced ? { out_of_band_fenced: true } : {}),
          });
        }
        outagePromoting = false;
        outagePromotedURL = data.standby_url || standbyBase;
        renderHaRecoveryShell();
        (0, shared.toast)(t("haRec.promotedDone", { standby: sbName }));
        return;
      }
      if (switchRequested || preparing(haStatus)) return;
      switchRequested = true;
      syncHaUI();
      (0, shared.toast)(t(isUnfinished(st) ? "ha.preparing" : "ha.preparingWritable"));
      const opId = (globalThis.crypto?.randomUUID?.() || `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`);
      let res = null;
      let pollOpId = "";
      try {
        res = await (0, shared.api)("/api/ha/failover", { method: "POST", body: { action, keep_alive: true, op_id: opId } });
      } catch (err) {
        if (isBack && !err?.status) {
          pollOpId = opId;
        } else {
          throw err;
        }
      }
      if (res) {
        if (!res.ok) throw new Error(res.prepare_error ? t("ha.prepareFailed", { reason: res.prepare_error }) : localizeHaError(haStatus, res.error));
        if (res.restarting) pollOpId = res.op_id || opId;
      }
      let finalStatus = res?.status;
      if (pollOpId) {
        const deadline = Date.now() + 25_000;
        let lastErr = null;
        let lastStatus = null;
        while (Date.now() < deadline) {
          await new Promise((r) => (globalThis.setTimeout ? globalThis.setTimeout(r, 300) : r()));
          let cur;
          try {
            cur = await loadHAStatus({ force: true, throwOnError: true });
          } catch (err) {
            if (err?.status && err.status !== 503 && err.status < 500) throw err;
            lastErr = err;
            continue;
          }
          lastStatus = cur;
          if (hasHaAlert(cur)) {
            applyHAStatus(cur);
            throw new Error(haAlertText(cur) || t("ha.switchFailed"));
          }
          const op = cur?.last_op;
          if (op && op.id === pollOpId) {
            if (op.state === "restarting") continue;
            if (op.state === "done") {
              finalStatus = cur;
              break;
            }
            applyHAStatus(cur);
            throw new Error(localizeHaError(cur, op.error || cur?.failover?.error) || t("ha.switchFailed"));
          }
          // Never treat a different op_id or an unconfirmed primary role as
          // success for pollOpId; keep waiting for pollOpId's terminal state.
        }
        if (!finalStatus) {
          if (lastStatus) applyHAStatus(lastStatus);
          throw (lastErr || new Error(t("ha.switchUnconfirmed")));
        }
      }
      switchRequested = false;
      outagePromoting = false;
      applyHAStatus(finalStatus);
      const fo = finalStatus?.failover || {};
      const on = typeof fo.reconnected_nodes === "number"
        ? fo.reconnected_nodes
        : (finalStatus?.machines || []).filter((m) => m.online).length;
      const total = typeof fo.total_nodes === "number" && fo.total_nodes > 0
        ? fo.total_nodes
        : (finalStatus?.machines || []).length;
      (0, shared.toast)(isBack
        ? t("haToast.switchedPrimary", { primary: pName, on, total })
        : t("haToast.switchedStandby", { standby: sbName, on, total }));
    } catch (err) {
      outagePromoting = false;
      if (!isPromote) {
        switchRequested = false;
        syncHaUI();
        void loadHAStatus({ force: true });
      }
      const msg = localizeHaError(haStatus, err?.message) || t("ha.switchFailed");
      if (isPromote) {
        outagePromoteErr = msg || t("ha.warmProbeFail");
        renderHaRecoveryShell();
      }
      (0, shared.toast)(msg, "attn");
    }
  }

  async function runColdSnapshot() {
    if (coldSnapping) return;
    const st = effectiveStatus();
    const coldId = st.cold?.machine_id;
    const coldMachine = (st.machines || []).find((m) => m.id === coldId);
    const coldName = coldMachine?.name || st.cold?.machine_name || coldId;
    if (coldMachine && !coldMachine.online) {
      (0, shared.toast)(t("ha.coldOfflineToast", { cold: coldName }), "attn");
      return;
    }
    coldSnapping = true;
    syncHaUI();
    try {
      const res = await (0, shared.api)("/api/ha/cold/snapshot", { method: "POST", body: {} });
      coldSnapping = false;
      applyHAStatus(res.status);
      (0, shared.toast)(t("ha.coldSnapToast", { cold: coldName, size: formatBytes(res.status?.cold?.size_bytes) }));
    } catch (err) {
      coldSnapping = false;
      syncHaUI();
      (0, shared.toast)(err.message, "attn");
    }
  }

  // ───────────────────────────── Event Delegation
  (0, shared.$)("#nav-devices")?.addEventListener("click", (e) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    if (popOpen) closeHaPopover(true);
    else openHaPopover(e.currentTarget);
  });

  document.addEventListener("input", (e) => {
    if (e.target.id === "warm-form-name") {
      warmForm.name = e.target.value;
    } else if (e.target.id === "warm-form-url") {
      warmForm.url = e.target.value;
      invalidateWarmProbe();
      const cmd = buildStandbyCmd(effectiveStatus().primary?.url, e.target.value);
      const cmdSpan = (0, shared.$)("#warm-cmd-text");
      const cmdCopy = (0, shared.$)("#warm-cmd-copy");
      if (cmdSpan) cmdSpan.textContent = cmd;
      if (cmdCopy) cmdCopy.dataset.copy = cmd;
      const probeRes = (0, shared.$)("#warm-probe-res");
      if (probeRes) probeRes.remove();
      const probeBtn = (0, shared.$)("#warm-probe-btn");
      if (probeBtn) {
        probeBtn.disabled = false;
        probeBtn.removeAttribute("aria-busy");
        probeBtn.textContent = t("ha.btnProbe");
      }
    }
  });

  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && popOpen && !popMenuOpen() && !otherOpenDialogAbove((0, shared.$)("#ha-pop"))) {
      e.preventDefault();
      closeHaPopover(true);
      return;
    }
    if (e.key === "Enter" && e.target.closest?.("#ha-warm-form") && e.target.tagName === "INPUT") {
      e.preventDefault();
      void submitWarmForm();
    }
  });

  document.addEventListener("change", async (e) => {
    if (e.target.id === "ha-warm-select") {
      const nextId = e.target.value;
      try {
        const res = await changeWarm((off) => (0, shared.api)("/api/ha/warm/active", { method: "PUT", body: { id: nextId, ...off } }));
        if (!res) { rerenderHaCardInPlace(); return; }
        invalidateWarmProbe();
        warmForm.open = false;
        applyHAStatus(res.status);
        rerenderHaCardInPlace();
        if (!nextId) (0, shared.toast)(t("ha.warmDisabledToast"));
        else {
          const w = activeWarmOf(res.status);
          (0, shared.toast)(t("ha.warmSwitchedToast", { name: w?.name || nextId, ms: w?.latency_ms || 1 }));
        }
      } catch (err) {
        (0, shared.toast)(err.message, "attn");
        rerenderHaCardInPlace();
      }
    } else if (e.target.id === "ha-cold-select") {
      const nextId = e.target.value;
      const st = effectiveStatus();
      try {
        const res = await (0, shared.api)("/api/ha/cold", { method: "PUT", body: { machine_id: nextId, schedule: st.cold?.schedule || "daily" } });
        applyHAStatus(res.status);
        rerenderHaCardInPlace();
        if (!nextId) (0, shared.toast)(t("ha.coldDisabledToast"));
        else (0, shared.toast)(t("ha.coldSwitchedToast", { cold: res.status?.cold?.machine_name || nextId }));
      } catch (err) {
        (0, shared.toast)(err.message, "attn");
        rerenderHaCardInPlace();
      }
    }
  });

  document.addEventListener("click", async (e) => {
    const foldBtn = e.target.closest("[data-ha-fold]");
    if (foldBtn) {
      const key = foldBtn.dataset.haFold;
      if (key) {
        const isOpen = foldBtn.getAttribute("aria-expanded") === "true";
        const issueSig = foldBtn.dataset.haIssueSig || "";
        if (isOpen) {
          openFolds.delete(key);
          if (issueSig) dismissedAutoFolds.set(key, issueSig);
        } else {
          dismissedAutoFolds.delete(key);
          openFolds.add(key);
        }
        rerenderHaCardInPlace();
      }
      return;
    }

    const graceBtn = e.target.closest("[data-ha-grace]");
    if (graceBtn) {
      const min = Number(graceBtn.dataset.haGrace);
      try {
        const res = await (0, shared.api)("/api/ha/grace", { method: "PUT", body: { grace_min: min } });
        applyHAStatus(res.status);
        rerenderHaCardInPlace();
        (0, shared.toast)(min === 0 ? t("ha.graceToastManual") : t("ha.graceToastAuto", { min }));
      } catch (err) {
        if (err.code === "no_votes") await loadHAStatus({ force: true }); // it is on manual now
        rerenderHaCardInPlace();
        (0, shared.toast)(err.code === "no_votes" ? t("ha.graceNoVotes") : err.message, "attn");
      }
      return;
    }

    const schedBtn = e.target.closest("[data-ha-cold-sched]");
    if (schedBtn) {
      const sched = schedBtn.dataset.haColdSched;
      const st = effectiveStatus();
      try {
        const res = await (0, shared.api)("/api/ha/cold", { method: "PUT", body: { machine_id: st.cold?.machine_id || "", schedule: sched } });
        applyHAStatus(res.status);
        rerenderHaCardInPlace();
        const modeLabel = sched === "weekly" ? t("ha.coldWeeklyOpt") : t("ha.coldDailyOpt");
        (0, shared.toast)(t("ha.coldScheduleToast", { cold: res.status?.cold?.machine_name || "", mode: modeLabel }));
      } catch (err) { (0, shared.toast)(err.message, "attn"); }
      return;
    }

    const actEl = e.target.closest("[data-ha-act]");
    if (!actEl) return;
    const act = actEl.dataset.haAct;
    if (popMenuOpen()) {
      if (actEl.id === "ha-pop-scrim") return; // this click only closes the menu
      (0, shared.closeMenus)();
    }
    if (shared.handleConnUpdateAction?.(act, actEl)) return;
    const st = effectiveStatus();

    switch (act) {
      case "close-pop":
        closeHaPopover(true);
        break;
      case "open-pop":
        openHaPopover(actEl);
        break;
      case "pop-goto-connect":
        closeHaPopover(false);
        shared.devTab = "connect";
        shared.store?.set?.("devTab", "connect");
        location.hash = "#/devices/connect";
        break;
      case "pop-goto-machines":
        closeHaPopover(false);
        shared.devTab = "machines";
        shared.store?.set?.("devTab", "machines");
        location.hash = "#/devices/machines";
        break;
      case "open-warm-add":
        invalidateWarmProbe();
        warmForm.open = true;
        warmForm.mode = "add";
        warmForm.editId = "";
        warmForm.name = "";
        warmForm.url = "";
        rerenderHaCardInPlace();
        (0, shared.$)("#warm-form-name")?.focus();
        break;
      case "open-warm-edit": {
        const cur = activeWarmOf(st);
        if (!cur) break;
        invalidateWarmProbe();
        warmForm.open = true;
        warmForm.mode = "edit";
        warmForm.editId = cur.id;
        warmForm.name = cur.name;
        warmForm.url = cur.url;
        warmForm.probeState = cur.reachable ? "ok" : "fail";
        warmForm.probeUrl = normalizeWarmUrl(cur.url)?.cleanUrl || "";
        warmForm.probeMs = cur.latency_ms || 0;
        rerenderHaCardInPlace();
        (0, shared.$)("#warm-form-name")?.focus();
        break;
      }
      case "close-warm-form":
        invalidateWarmProbe();
        warmForm.open = false;
        rerenderHaCardInPlace();
        break;
      case "warm-form-probe":
        void runWarmFormProbe();
        break;
      case "submit-warm-form":
        void submitWarmForm();
        break;
      case "ask-del-warm": {
        const target = (st.warm_standbys || []).find((w) => w.id === warmForm.editId);
        if (!target) break;
        const ok = await (0, shared.ask)({
          title: t("haConfirm.delWarmTitle", { name: target.name }),
          text: t("haConfirm.textDelWarm", { primary: st.primary?.name || "hub" }),
          ok: t("haConfirm.okDelWarm"),
          warn: true,
        });
        if (!ok) break;
        try {
          const res = await changeWarm((off) => (0, shared.api)(
            `/api/ha/warm/${encodeURIComponent(target.id)}${off.old_standby_off ? "?old_standby_off=1" : ""}`, { method: "DELETE" }));
          if (!res) break;
          invalidateWarmProbe();
          warmForm.open = false;
          applyHAStatus(res.status);
          rerenderHaCardInPlace();
          (0, shared.toast)(t("ha.warmDeletedToast", { name: target.name }));
        } catch (err) { (0, shared.toast)(err.message, "attn"); }
        break;
      }
      case "verify-router":
        void verifyRouter();
        break;
      case "health-check":
        void runHealthCheck();
        break;
      case "ask-drill":
      case "ask-switch":
        if (st.sys === "lagging") (0, shared.toast)(t("ha.needCatchup", { standby: activeWarmOf(st)?.name || "" }), "attn");
        else void (act === "ask-drill" ? shared.startDrill() : runFailoverAction("drill"));
        break;
      case "close-drill":
        shared.closeDrill();
        break;
      case "ask-failback":
        void runFailoverAction("failback");
        break;
      case "open-standby":
        openHub(normalizeWarmUrl(st.standby_url)?.cleanUrl);
        break;
      case "cold-snap":
        void runColdSnapshot();
        break;
      case "rec-promote":
        void runFailoverAction("promote");
        break;
      case "rec-retry": {
        const retryBtn = actEl;
        if (retryBtn) { retryBtn.disabled = true; retryBtn.setAttribute("aria-busy", "true"); }
        try {
          const res = await loadHAStatus({ refresh: true, force: true, throwOnError: true });
          if (isValidHAStatus(res)) setHaOutageActive(false);
        } catch (err) {
          const pName = effectiveStatus().primary?.name || "hub";
          const serverMsg = typeof err?.data?.error === "string" ? err.data.error.trim() : "";
          (0, shared.toast)(serverMsg || t("haRec.retryFailed", { primary: pName }), "attn");
        } finally {
          if (retryBtn && retryBtn.isConnected) {
            retryBtn.disabled = false;
            retryBtn.removeAttribute("aria-busy");
          }
        }
        break;
      }
    }
  });

  globalThis.DuomuI18n?.onChange?.(() => {
    clearClosedOobDialog();
    syncHaFooterStatus();
    renderHaTopAlert();
    if (popOpen) renderHaPopover();
    if (shared.view === "devices" && shared.devTab === "connect") rerenderHaCardInPlace();
    if (outageActive) renderHaRecoveryShell();
  });

  window.addEventListener("duomu:ha-outage", (e) => {
    setHaOutageActive(!!e.detail?.active);
  });

  // Periodic background refresh of HA status & latency when visible
  setInterval(() => {
    if (document.hidden) return;
    // Away from normal a page has to notice the way back by itself.
    if (switchRequested || preparing(haStatus) || popOpen || (haStatus?.mode === "ha" && haStatus.sys !== "healthy") || canVerifyRouter(haStatus) || (shared.view === "devices" && shared.devTab === "connect")) {
      void loadHAStatus();
    }
  }, 15_000);
});
