duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get devSeq() { return devSeq; }, set devSeq(value) { devSeq = value; },
    get lastDevicesAt() { return lastDevicesAt; }, set lastDevicesAt(value) { lastDevicesAt = value; },
    get deviceListRequest() { return deviceListRequest; }, set deviceListRequest(value) { deviceListRequest = value; },
    get browserCodeRequest() { return browserCodeRequest; }, set browserCodeRequest(value) { browserCodeRequest = value; },
    get browserCodeError() { return browserCodeError; }, set browserCodeError(value) { browserCodeError = value; },
    get deviceList() { return deviceList; },
    get loadDevices() { return loadDevices; },
    get copy() { return copy; },
  };

  let devSeq = 0, lastDevicesAt = 0, deviceListRequest, browserCodeRequest, browserCodeError = false;
  function deviceList() {
    if (!deviceListRequest) {
      const request = (0, shared.api)("/api/devices").then((r) => {
        if (deviceListRequest !== request) return deviceListRequest ?? r;
        (0, shared.syncUpdateNote)(r);
        return r;
      }).finally(() => {
        if (deviceListRequest === request) deviceListRequest = null;
      });
      deviceListRequest = request;
    }
    return deviceListRequest;
  }
  function browserCode() {
    if (shared.pairing.browser?.expires - Date.now() > 15000) return null;
    if (!browserCodeRequest) {
      const request = (0, shared.newCode)("browser").then(() => {
        if (browserCodeRequest === request) browserCodeError = false;
      }, (err) => {
        if (browserCodeRequest !== request || err.message === "unauthorized") return;
        browserCodeError = true;
        console.warn("loading device pairing code:", err);
      }).finally(() => {
        if (browserCodeRequest === request) browserCodeRequest = null;
      });
      browserCodeRequest = request;
    }
    return browserCodeRequest;
  }
  async function loadDevices(restore = null) {
    const seq = ++devSeq, tab = shared.devTab, body = (0, shared.$)("#devices-body");
    const listing = deviceList();
    const code = tab === "connect" ? browserCode() : null;
    if (tab === "connect" && typeof shared.loadHAStatus === "function") void shared.loadHAStatus();
    if (tab === "machines" && Date.now() - shared.sysmAt > 9000 && document.visibilityState !== "hidden" && typeof shared.pollSummary === "function") {
      void (0, shared.pollSummary)(() => (shared.lastDevices
        ? ["", ...shared.lastDevices.devices.filter((d) => d.kind === "machine" && d.online).map((d) => d.id)]
        : null));
    }
    if (tab === "machines" || tab === "stats") shared.maybeLoadStats?.(tab);
    const current = () => seq === devSeq && shared.view === "devices" && shared.devTab === tab;
    let r;
    try {
      r = await listing;
    } catch (err) {
      if (current()) (0, shared.drawDevicesBody)(body, `<div class="card load-err"><div class="skel-err"><p class="ext-warn bad">${(0, shared.esc)(err.message)}</p><button type="button" class="btn small" data-devices-retry>${globalThis.DuomuI18n?.t("auto.retry") ?? "重试"}</button></div></div>`);
      return;
    }
    if (!current()) return;
    shared.lastDevices = r;
    lastDevicesAt = Date.now();
    if (tab === "machines" && Date.now() - shared.sysmAt > 9000 && document.visibilityState !== "hidden") {
      const onlineIds = ["", ...r.devices.filter((d) => d.kind === "machine" && d.online).map((d) => d.id)];
      if (typeof shared.pollSummary === "function") void (0, shared.pollSummary)(onlineIds);
      else (0, shared.pollSysmon)(onlineIds);
    }
    const draw = () => {
      if (!current()) return;
      const keepOpen = (shared.pickOpen && shared.pickOpen.id === "dev-addr") || document.activeElement?.id === "dev-addr" || document.activeElement?.closest?.("#add-hub") || (typeof shared.isHaFormActive === "function" && shared.isHaFormActive());
      if (keepOpen) return;
      const typed = [...document.querySelectorAll("#add-hub input")].map((i) => i.value);
      (0, shared.drawDevicesBody)(body, shared.DEV_VIEW[tab](r), r);
      document.querySelectorAll("#add-hub input").forEach((i, n) => { i.value = typed[n] || ""; });
    };
    draw();
    if (restore) (0, shared.restoreSimpleScroll)(body, restore);
    if (code) {
      await code;
      draw();
    }
  }

  (0, shared.$)("#devices-body").addEventListener("change", (e) => {
    if (e.target.id === "dev-addr") { shared.devAddr = e.target.value; shared.store.set("pairAddr", shared.devAddr); e.target.blur(); loadDevices(); }
  });
  // Adding another hub: its phone link carries a one-time pairing code; trade
  // it for a token of its own (the cookie that link would set can't be used
  // from this page) and keep the token here, for every browser of this hub.
  (0, shared.$)("#devices-body").addEventListener("submit", async (e) => {
    if (e.target.id !== "add-hub") return;
    e.preventDefault();
    const f = e.target, btn = f.querySelector("button");
    let u;
    try { u = new URL(f.link.value.trim()); } catch { (0, shared.toast)(globalThis.DuomuI18n?.t("dev.badUrl") ?? "链接不对：要以 http:// 或 https:// 开头", "attn"); return; }
    const code = u.searchParams.get("pair");
    if (!code) { (0, shared.toast)(globalThis.DuomuI18n?.t("dev.noPairCode") ?? "链接里没有配对码（?pair=…），在那个 hub 的「设备 → 连接」里复制手机的链接", "attn"); return; }
    const url = (u.origin + u.pathname).replace(/\/+$/, "");
    if (url === location.origin) { (0, shared.toast)(globalThis.DuomuI18n?.t("dev.sameHub") ?? "这就是当前这个 hub", "attn"); return; }
    if (location.protocol === "https:" && u.protocol === "http:") { (0, shared.toast)(globalThis.DuomuI18n?.t("dev.mixedContent") ?? "这个页面是 https，浏览器不让它连 http 的 hub", "attn"); return; }
    btn.disabled = true;
    try {
      let res;
      try {
        res = await fetch(url + "/api/pair", { method: "POST", headers: { "Content-Type": "application/json" }, credentials: "omit",
          body: JSON.stringify({ code, kind: "browser", name: "hub " + location.host, want_token: true }) });
      } catch { throw new Error(globalThis.DuomuI18n?.t("dev.unreachable", { url }) ?? ("这个浏览器连不上 " + url + "（或者它还是旧版本，不允许跨站访问）")); }
      const d = await res.json().catch(() => ({}));
      if (!res.ok || !d.token) throw new Error(d.error || (res.ok ? (globalThis.DuomuI18n?.t("dev.oldHub") ?? "那个 hub 是旧版本，先升级到 v0.2.4") : res.statusText));
      const key = "h" + Math.random().toString(36).slice(2, 8);
      const name = f.name.value.trim().slice(0, 30) || u.hostname.split(".")[0];
      const next = [...shared.hubs, { key, name, url, token: d.token }];
      shared.hubs = (await (0, shared.api)("/api/hubs", { body: { hubs: next } })).hubs;
      f.reset();
      (0, shared.toast)(globalThis.DuomuI18n?.t("dev.hubAdded", { name }) ?? `已添加 ${name}`);
      await (0, shared.loadHubs)();
      setTimeout(shared.loadExternal, 1500);
      loadDevices();
    } catch (err) { (0, shared.toast)(err.message, "attn"); }
    finally { btn.disabled = false; }
  });
  (0, shared.$)("#devices-body").addEventListener("click", async (e) => {
    if (e.target.closest("[data-devices-retry]")) { void loadDevices(); return; }
    const b = e.target.closest("button");
    if (!b) return;
    try {
      if (b.dataset.copy) { await copy(b.dataset.copy); (0, shared.toast)(globalThis.DuomuI18n?.t("common.copied") ?? "已复制"); }
      else if (b.dataset.gotoStats !== undefined) {
        shared.statsFromDrawer = false;
        location.hash = "#/devices/stats";
      }
      else if (b.id === "retry-browser-code") {
        const hadFocus = document.activeElement === b;
        b.disabled = true;
        b.setAttribute("aria-busy", "true");
        try {
          await browserCode();
          if (!browserCodeError) await loadDevices();
        } finally {
          if (b.isConnected) {
            b.disabled = false;
            b.removeAttribute("aria-busy");
            if (hadFocus && (!document.activeElement || document.activeElement === document.body)) {
              b.focus({ preventScroll: true });
            }
          }
        }
      }
      else if (b.dataset.machineDetail !== undefined) await (0, shared.openMachineDetail)(b.dataset.machineDetail, b.dataset.machineOpenTab);
      else if (b.dataset.machineBack !== undefined) {
        if (history.state?.machine) history.back();
        else (0, shared.syncMachineDetail)();
      } else if (b.dataset.machineTab && b.dataset.machineTab !== shared.machineDetail.tab) await (0, shared.selectMachineTab)(b.dataset.machineTab);
      else if (b.dataset.diagCheck) (0, shared.expandDiagnostic)(b.dataset.diagCheck);
      else if (b.dataset.diagAct) {
        const ds = shared.diagnosticStates.get(shared.machineDetail.id);
        switch (b.dataset.diagAct) {
          case "run": await (0, shared.runMachineDiagnostics)(); break;
          case "stop": ds.run.abort(); break;
          case "copy": {
            const m = (0, shared.machineList)(shared.lastDevices).find((m) => m.id === shared.machineDetail.id);
            await copy(duomuDiagnostics.copyReport(m.name, ds.report)); (0, shared.toast)(globalThis.DuomuI18n?.t("dev.diagCopied") ?? "已复制自检结果");
            break;
          }
          case "command": await copy(duomuDiagnostics.verifyCommand); (0, shared.toast)(globalThis.DuomuI18n?.t("dev.cmdCopied") ?? "已复制核对命令"); break;
          case "proxy": (0, shared.expandDiagnostic)("proxy", true); break;
          case "disk": await (0, shared.selectMachineTab)("disk"); (0, shared.$)("#devices-body").scrollTop = 0; break;
        }
      } else if (b.dataset.mc !== undefined) {
        const id = b.dataset.mc;
        if (!shared.mcOpen.delete(id)) shared.mcOpen.add(id);
        if (shared.lastDevices) {
          const box = (0, shared.$)("#dev-machines");
          const restore = globalThis.duomuViewState?.captureViewState(box, { focusAttrs: ["data-mc"] });
          box.innerHTML = (0, shared.machineCards)(shared.lastDevices);
          restore?.();
        }
      } else if (b.id === "new-node-code") { await (0, shared.newCode)("machine"); loadDevices(); }
      else if (b.dataset.fleetUp === "start") shared.handleConnUpdateAction?.("update-all");
      else if (b.dataset.fleetUp === "retry") shared.handleConnUpdateAction?.("retry-failed");
      else if (b.dataset.fleetUp === "stop") shared.handleConnUpdateAction?.("update-done-dismiss");
      else if (b.dataset.update !== undefined) {
        const id = b.dataset.update;
        const hubNote = id ? "" : (globalThis.DuomuI18n?.t("dev.updateHubNote") ?? "（这是 hub，页面会短暂断开）");
        if (!(await (0, shared.ask)({
          title: globalThis.DuomuI18n?.t("dev.updateAskTitle", { name: b.dataset.name }) ?? `更新「${b.dataset.name}」上的 Duomu？`,
          ok: globalThis.DuomuI18n?.t("dev.updateAskOk") ?? "更新",
          text: globalThis.DuomuI18n?.t("dev.updateAskText", { hubNote }) ?? `它会下载新版并重启，大约十几秒连不上${hubNote}；里面的 agent 不受影响。`,
        }))) return;
        b.disabled = true; b.textContent = globalThis.DuomuI18n?.t("dev.updating") ?? "更新中…";
        const r = await (0, shared.api)("/api/update?" + new URLSearchParams(id ? { machine: id } : {}), { body: {} });
        if (!id && !r.latest) shared.notePlannedHubRestart?.();
        (0, shared.toast)(r.latest ? (globalThis.DuomuI18n?.t("dev.alreadyLatest") ?? "已经是最新版") : (globalThis.DuomuI18n?.t("dev.updatedRestarting", { ver: r.version }) ?? `已更新到 ${r.version}，正在重启`));
        setTimeout(() => { loadDevices(); (0, shared.checkUpdates)(); }, 12000);
      }
      else if (b.dataset.delHub) {
        if (!(await (0, shared.ask)({
          title: globalThis.DuomuI18n?.t("dev.delHubTitle", { name: b.dataset.name }) ?? `不再显示「${b.dataset.name}」的会话？`,
          text: globalThis.DuomuI18n?.t("dev.delHubText") ?? "那个 hub 本身不受影响。",
          ok: globalThis.DuomuI18n?.t("dev.delHubOk") ?? "不再显示",
        }))) return;
        shared.hubs = (await (0, shared.api)("/api/hubs", { body: { hubs: shared.hubs.filter((h) => h.key !== b.dataset.delHub) } })).hubs;
        await (0, shared.loadHubs)(); (0, shared.loadExternal)(); (0, shared.loadHistory)(); loadDevices();
      }
      else if (b.dataset.delDev) {
        if (!(await (0, shared.ask)({
          title: globalThis.DuomuI18n?.t("dev.delDevTitle", { name: b.dataset.name }) ?? `移除「${b.dataset.name}」？`,
          text: globalThis.DuomuI18n?.t("dev.delDevText") ?? "它需要重新配对才能再连进来。",
          ok: globalThis.DuomuI18n?.t("dev.delDevOk") ?? "移除", warn: true,
        }))) return;
        await (0, shared.api)(`/api/devices/${encodeURIComponent(b.dataset.delDev)}/delete`, { body: {} });
        shared.machineDisk.forget(b.dataset.delDev);
        shared.machineMonitor?.forget?.(b.dataset.delDev);
        shared.diagnosticStates.delete(b.dataset.delDev);
        loadDevices();
      }
    } catch (err) { (0, shared.toast)(err.message, "attn"); }
  });

  // Clipboard API needs a secure context; plain-http LAN addresses fall back.
  async function copy(text) {
    if (!await (0, shared.copyText)(text)) throw new Error(globalThis.DuomuI18n?.t("dev.copyFail") ?? "复制失败");
  }

});
