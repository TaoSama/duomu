duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openDevices() { return openDevices; },
    get newCode() { return newCode; },
    get left() { return left; },
    get INSTALL() { return INSTALL; },
    get cmpVer() { return cmpVer; },
    get isOld() { return isOld; },
    get checkUpdates() { return checkUpdates; },
    get syncUpdateNote() { return syncUpdateNote; },
    get verTag() { return verTag; },
    get updateRow() { return updateRow; },
    get versionBar() { return versionBar; },
    get fleetUp() { return fleetUp; }, set fleetUp(value) { fleetUp = value; },
    get fleetUpBar() { return fleetUpBar; },
    get drawFleetUp() { return drawFleetUp; },
    get startFleetUp() { return startFleetUp; },
    get runFleetUp() { return runFleetUp; },
  };

  function openDevices(restore = null) {
    if (!(shared.devTab in shared.DEV_VIEW)) shared.store.set("devTab", shared.devTab = "connect"); // a tab merged into 连接
    if (shared.devTab !== "machines") {
      shared.machineDetail = null;
      shared.machineDisk.detach();
      shared.machineMonitor?.detach?.();
    }
    (0, shared.markTab)("#dev-tabs", shared.devTab);
    shared.syncStatsReturnButton?.();
    clearInterval(shared.devTimer);
    const body = (0, shared.$)("#devices-body");
    if (shared.devTab === "stats") {
      (0, shared.drawDevicesBody)(body, shared.DEV_VIEW.stats(shared.lastDevices), shared.lastDevices);
      shared.maybeLoadStats?.("stats");
    } else if (shared.lastDevices && Date.now() - shared.lastDevicesAt < shared.DEVICE_PREVIEW_MS) {
      (0, shared.drawDevicesBody)(body, shared.DEV_VIEW[shared.devTab](shared.lastDevices), shared.lastDevices);
    } else {
      const skelRow = '<div class="row skel-row" aria-hidden="true"><span class="skel-box sm"></span><div class="skel-lines"><span class="skel-line"></span><span class="skel-line short"></span></div><span class="right"><span class="skel-pill"></span></span></div>';
      const label = globalThis.DuomuI18n?.t("dev.loading") ?? "正在读取设备…";
      (0, shared.drawDevicesBody)(body, `<div class="card" aria-busy="true"><div class="card-h"><span>${label}</span><span class="spinner small" role="status" aria-label="${label}"></span></div><div class="rows">${skelRow.repeat(4)}</div></div>`);
    }
    if (restore) (0, shared.restoreSimpleScroll)(body, restore);
    (0, shared.loadDevices)(restore);
    shared.devTimer = setInterval(() => {
      if (document.hidden) return; // background tabs stop polling until visible again
      (0, shared.loadDevices)();
    }, 5000);
  }

  async function newCode(kind) {
    const active = shared.pairing;
    const r = await (0, shared.api)("/api/pair/new", { body: { kind } });
    if (shared.pairing === active) shared.pairing[kind] = { code: r.code, expires: new Date(r.expires).getTime() };
    return r;
  }

  const left = (p) => { const s = Math.max(0, Math.round((p.expires - Date.now()) / 1000)); return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`; };

  // A newer release: the footer says so, the devices page says where and how.
  const INSTALL = "curl -fsSL https://duomu.taoai.site/install.sh | sh -s --";
  // cmpVer orders dotted version numbers: <0, 0 or >0.
  const cmpVer = (x, y) => {
    const a = String(x).split(".").map(Number), b = String(y).split(".").map(Number);
    for (let i = 0; i < Math.max(a.length, b.length); i++) if ((a[i] || 0) !== (b[i] || 0)) return (a[i] || 0) - (b[i] || 0);
    return 0;
  };
  const RELEASE = /^v\d+\.\d+\.\d+$/;
  const isOld = (have, latest) => RELEASE.test(have || "") && RELEASE.test(latest || "") && cmpVer(have.slice(1), latest.slice(1)) < 0;
  const versionFoot = (0, shared.$)(".foot-devices");
  const versionAnchor = (0, shared.$)("#nav-devices");
  const versionTip = (0, shared.$)("#version-tip");
  const versionTipDelay = 300;
  const versionCacheMs = 60 * 1000;
  let versionTimer, versionCache, versionCachedAt = 0;
  let versionHovered = false, versionFocused = false, versionDismissed = false;

  const versionTipWanted = () => !shared.touchMQ.matches && !versionDismissed && (versionHovered || versionFocused);
  function hideVersionTip() {
    clearTimeout(versionTimer);
    versionTip.hidden = true;
    versionAnchor.removeAttribute("aria-describedby");
  }
  function renderVersionTip({ have, latest, outdated }) {
    const number = (v) => `<span class="mono">${(0, shared.esc)(v || "—")}</span>`;
    if (have && have === latest && !outdated.length) return `<span>${globalThis.DuomuI18n?.t("dev.upToDate") ?? "已是最新"}</span> ${number(have)}`;
    const old = isOld(have, latest);
    return `<span class="version-tip-version">${globalThis.DuomuI18n?.t("dev.verCur") ?? "当前"} ${number(have)}</span>
      <span aria-hidden="true">${old ? "→" : "·"}</span>
      <span class="version-tip-version">${globalThis.DuomuI18n?.t("dev.verLatest") ?? "最新"} ${number(latest)}</span>
      ${outdated.length ? `<span class="version-tip-new">${globalThis.DuomuI18n?.t("dev.verNew") ?? "有新版"}</span>` : ""}`;
  }
  async function showVersionTip() {
    if (!versionTipWanted()) return;
    try {
      if (!versionCache || Date.now() - versionCachedAt >= versionCacheMs) {
        await (0, shared.deviceList)();
      }
      if (!versionTipWanted() || !(versionCache?.have || versionCache?.latest)) return;
      versionTip.innerHTML = renderVersionTip(versionCache);
      versionTip.hidden = false;
      versionAnchor.setAttribute("aria-describedby", versionTip.id);
    } catch (error) {
      hideVersionTip();
      console.warn("Could not read the computer versions", error);
    }
  }
  versionFoot.addEventListener("pointerenter", (e) => {
    if (shared.touchMQ.matches || e.pointerType === "touch") return;
    versionHovered = true;
    if (!versionFocused) versionDismissed = false;
    clearTimeout(versionTimer);
    versionTimer = setTimeout(showVersionTip, versionTipDelay);
  });
  versionFoot.addEventListener("pointerleave", () => {
    versionHovered = false;
    if (!versionFocused) hideVersionTip();
  });
  const updateBtn = (0, shared.$)("#update-note");
  for (const el of [versionAnchor, updateBtn]) {
    if (!el) continue;
    el.addEventListener("focus", () => {
      if (!el.matches(":focus-visible")) return;
      versionFocused = true;
      versionDismissed = false;
      clearTimeout(versionTimer);
      showVersionTip();
    });
    el.addEventListener("blur", () => {
      versionFocused = false;
      if (!versionHovered) hideVersionTip();
    });
  }
  versionAnchor.addEventListener("click", () => {
    versionDismissed = true;
    hideVersionTip();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || !versionTipWanted()) return;
    versionDismissed = true;
    hideVersionTip();
  });
  shared.touchMQ.addEventListener("change", (e) => {
    if (!e.matches) return;
    versionHovered = versionFocused = false;
    hideVersionTip();
  });
  const outdatedMachines = (r) => (0, shared.machineList)(r).filter((m) => m.online && isOld(m.version, r.latest));
  function syncUpdateNote(r) {
    const outdated = outdatedMachines(r).map((m) => m.name);
    versionCache = { have: r.hub?.version, latest: r.latest, outdated };
    versionCachedAt = Date.now();
    const n = (0, shared.$)("#update-note");
    n.hidden = !outdated.length;
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    n.title = outdated.length ? (globalThis.DuomuI18n?.t("dev.updateNoteTitle", { ver: r.latest, names: outdated.join(sep) }) ?? `Duomu ${r.latest} 已发布，可以更新：${outdated.join("、")}（看「设备」页）`) : "";
    if (!versionTip.hidden) versionTip.innerHTML = renderVersionTip(versionCache);
    if (typeof shared.syncConnUpdateFooterUI === "function") shared.syncConnUpdateFooterUI();
  }

  async function checkUpdates(refresh = false) {
    if (refresh) {
      versionCachedAt = 0;
      shared.deviceListRequest = null;
    }
    try {
      await (0, shared.deviceList)();
    } catch (error) {
      if (error.message !== "unauthorized") console.warn("Could not check for updates", error);
    }
  }
  setInterval(checkUpdates, 30 * 60 * 1000);
  // 有新版 opens the connection popover where Variant A 全部更新 lives.
  (0, shared.$)("#update-note").addEventListener("click", (e) => {
    e.stopPropagation();
    if (typeof shared.openHaPopover === "function") {
      shared.openHaPopover(e.currentTarget);
      return;
    }
    shared.devTab = "machines"; shared.store.set("devTab", shared.devTab);
    shared.scrollByRoute.delete("devices:machines");
    location.hash = "#/devices/machines";
  });
  const verTag = (have, latest, cmd) => !have ? "" : isOld(have, latest)
    ? `<span class="tag attn" title="${(0, shared.esc)(globalThis.DuomuI18n?.t("dev.verCmdTitle", { cmd }) ?? ("更新：" + cmd))}">${(0, shared.esc)(have)} → ${(0, shared.esc)(latest)}</span>` : `<span>${(0, shared.esc)(have)}</span>`;
  const updateRow = (have, latest, cmd, note, id, name) => isOld(have, latest)
    ? `<div class="update-cmd"><p class="pair-hint">${(0, shared.esc)(globalThis.DuomuI18n?.t("dev.updateAvailable", { ver: latest }) ?? `有新版本 ${latest}。`)}<button class="btn small primary" data-update="${(0, shared.esc)(id)}" data-name="${(0, shared.esc)(name)}">${(0, shared.esc)(globalThis.DuomuI18n?.t("dev.updateTo", { ver: latest }) ?? `更新到 ${latest}`)}</button></p><p class="pair-hint muted">${globalThis.DuomuI18n?.t("dev.updateManual", { note: note ? (globalThis.DuomuI18n?.isEn?.() ? " (" + (0, shared.esc)(note) + ")" : "（" + (0, shared.esc)(note) + "）") : "" }) ?? `点了没反应的话，在这台电脑上运行${note ? "（" + (0, shared.esc)(note) + "）" : ""}：`}</p><div class="code"><span>${(0, shared.esc)(cmd)}</span><button class="icon-btn" data-copy="${(0, shared.esc)(cmd)}" title="${globalThis.DuomuI18n?.t("common.copy") ?? "复制"}"><svg viewBox="0 0 24 24"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg></button></div></div>` : "";

  const versionBar = (r) => {
    const have = r.hub?.version || "", latest = r.latest || "";
    return `<div class="mc-ver-bar"><span>${globalThis.DuomuI18n?.t("dev.curVersion") ?? "当前版本"}<span class="mono">${(0, shared.esc)(have || "—")}</span></span><span>${globalThis.DuomuI18n?.t("dev.latestVersion") ?? "最新版本"}<span class="mono">${(0, shared.esc)(latest || "—")}</span></span>${isOld(have, latest) ? `<span class="pill attn">${globalThis.DuomuI18n?.t("dev.hasNewVer") ?? "有新版本"}</span>` : ""}</div>`;
  };

  // Update all: every computer behind the latest release, one at a time and
  // the hub last (its restart drops this page for a moment). Each has to come
  // back on the new release before the next one starts; a failure stops there
  // and 重试 picks up from it.
  const FLEET_UP_WAIT_MS = 3 * 60 * 1000, FLEET_UP_POLL_MS = 3000;
  let fleetUp = null; // { latest, order: [{ id, name, local }], i, error }
  let fleetUpBusy = false; // checking, asking or updating: one run at a time
  function fleetUpBar(r) {
    const f = fleetUp;
    if (fleetUpBusy && !f) return `<div class="fleet-up"><p class="pair-hint">${globalThis.DuomuI18n?.t("dev.checkingLatest") ?? "正在查最新版本…"}</p></div>`;
    if (f) {
      const m = f.order[f.i];
      const text = f.error
        ? (globalThis.DuomuI18n?.t("dev.fleetFailed", { name: (0, shared.esc)(m.name), err: (0, shared.esc)(f.error) }) ?? `更新 ${(0, shared.esc)(m.name)} 没成功：${(0, shared.esc)(f.error)}`)
        : (globalThis.DuomuI18n?.t("dev.fleetUpdating", { name: (0, shared.esc)(m.name), i: f.i + 1, total: f.order.length, ver: (0, shared.esc)(f.latest), local: m.local ? (globalThis.DuomuI18n?.t("dev.fleetLocalDisconnect") ?? "页面会断开一会儿") : "" }) ?? `正在更新 ${(0, shared.esc)(m.name)}（${f.i + 1}/${f.order.length}）到 ${(0, shared.esc)(f.latest)}…${m.local ? "页面会断开一会儿" : ""}`);
      return `<div class="fleet-up${f.error ? " failed" : ""}"><p class="pair-hint">${text}</p>${f.error && !fleetUpBusy
        ? `<button class="btn small primary" data-fleet-up="retry">${globalThis.DuomuI18n?.t("dev.fleetRetry") ?? "重试"}</button><button class="btn small ghost" data-fleet-up="stop">${globalThis.DuomuI18n?.t("dev.fleetStop") ?? "算了"}</button>` : ""}</div>`;
    }
    const old = outdatedMachines(r);
    if (!old.length) return "";
    const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
    return `<div class="fleet-up"><p class="pair-hint">${globalThis.DuomuI18n?.t("dev.fleetReady", { n: old.length, ver: (0, shared.esc)(r.latest), names: (0, shared.esc)(old.map((m) => m.name).join(sep)) }) ?? `${old.length} 台电脑可以更新到 ${(0, shared.esc)(r.latest)}：${(0, shared.esc)(old.map((m) => m.name).join("、"))}`}</p>
      <button class="btn small primary" data-fleet-up="start">${globalThis.DuomuI18n?.t("dev.fleetStart") ?? "全部更新"}</button></div>`;
  }
  function drawFleetUp() {
    if (shared.view !== "devices" || shared.devTab !== "machines" || !shared.lastDevices) return;
    (0, shared.drawDevicesBody)((0, shared.$)("#devices-body"), shared.DEV_VIEW.machines(shared.lastDevices), shared.lastDevices);
  }
  async function startFleetUp() {
    if (fleetUpBusy) return;
    fleetUpBusy = true; drawFleetUp();
    try {
      const v = await (0, shared.api)("/api/version?refresh=1");
      const behind = (v.machines || []).filter((m) => m.outdated);
      if (!behind.length) { (0, shared.toast)(globalThis.DuomuI18n?.t("dev.fleetAllLatest") ?? "都已经是最新版"); (0, shared.loadDevices)(); checkUpdates(); return; }
      const order = [...behind.filter((m) => !m.local), ...behind.filter((m) => m.local)];
      const hub = order.some((m) => m.local);
      const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "、";
      const hubNote = hub ? (globalThis.DuomuI18n?.t("dev.fleetAskHubNote") ?? "；hub 放在最后，那时页面会短暂断开") : "";
      if (!(await (0, shared.ask)({
        title: globalThis.DuomuI18n?.t("dev.fleetAskTitle", { n: order.length, ver: v.latest }) ?? `把 ${order.length} 台电脑更新到 ${v.latest}？`,
        ok: globalThis.DuomuI18n?.t("dev.fleetStart") ?? "全部更新",
        text: globalThis.DuomuI18n?.t("dev.fleetAskText", { names: order.map((m) => m.name).join(sep), hubNote }) ?? `一台一台来：${order.map((m) => m.name).join("、")}。每台下载新版后重启，十几秒连不上，里面的 agent 不受影响${hubNote}。`,
      }))) return;
      fleetUp = { latest: v.latest, order, i: 0, error: "" };
      await updateFleet();
    } finally {
      fleetUpBusy = false; drawFleetUp();
    }
  }
  async function runFleetUp() {
    if (fleetUpBusy || !fleetUp) return;
    fleetUpBusy = true;
    try { await updateFleet(); } finally { fleetUpBusy = false; drawFleetUp(); }
  }
  async function updateFleet() {
    const f = fleetUp;
    f.error = "";
    for (; f.i < f.order.length; f.i++) {
      const m = f.order[f.i];
      drawFleetUp();
      try {
        const r = await (0, shared.api)("/api/update?" + new URLSearchParams(m.local ? {} : { machine: m.id }), { body: {} });
        if (!r.latest) {
          if (m.local) shared.notePlannedHubRestart?.();
          await backOnRelease(m, f.latest);
        }
      } catch (err) {
        f.error = err.message;
        drawFleetUp();
        (0, shared.toast)(globalThis.DuomuI18n?.t("dev.fleetToastFail", { name: m.name }) ?? `更新 ${m.name} 没成功`, "attn");
        return;
      }
    }
    fleetUp = null;
    (0, shared.toast)(globalThis.DuomuI18n?.t("dev.fleetToastDone", { ver: f.latest }) ?? `全部更新到 ${f.latest}`);
    (0, shared.loadDevices)(); checkUpdates();
  }
  // backOnRelease waits for m to answer again, running latest.
  async function backOnRelease(m, latest) {
    for (const until = Date.now() + FLEET_UP_WAIT_MS; Date.now() < until;) {
      await (0, shared.sleep)(FLEET_UP_POLL_MS);
      try {
        const v = await (0, shared.api)("/api/version");
        // A hub on a release from before machines were listed says only its own.
        const now = v.machines ? v.machines.find((x) => x.id === m.id) : m.local && { online: true, version: v.version };
        if (now?.online && now.version === latest) return;
      } catch (err) {
        if (err.message === "unauthorized") throw err;
      } // else the hub itself restarting
    }
    throw new Error(globalThis.DuomuI18n?.t("dev.fleetTimeout", { mins: FLEET_UP_WAIT_MS / 60000 }) ?? `${FLEET_UP_WAIT_MS / 60000} 分钟内没回到新版本，展开它的卡片看看`);
  }

  // Returning to a backgrounded tab refreshes devices immediately instead of
  // waiting for the next 5-second tick; the timer only lives on the devices view.
  document.addEventListener("visibilitychange", () => {
    if (document.hidden || shared.view !== "devices" || !shared.devTimer) return;
    (0, shared.loadDevices)();
  });

});
