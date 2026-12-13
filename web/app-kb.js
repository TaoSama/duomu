collieApp.register(function* (shared) {
  "use strict";
  yield {
    get kbOn() { return kbOn; },
    get kbTabAvailable() { return kbTabAvailable; },
    get openKB() { return openKB; },
    get applyKB() { return applyKB; },
    get kbState() { return state; },
    get kbAPI() { return api; },
    get kbHelpers() { return helpers; },
    get kbNavigate() { return kbNavigate; },
    get kbSettingsCardHTML() { return kbSettingsCardHTML; },
    get loadKBSettingsCard() { return loadKBSettingsCard; },
    get hydrateKBSettings() { return hydrateKBSettings; },
    get postKBSettings() { return postKBSettings; },
    get acceptKBSettings() { return acceptKBSettings; },
    get hashWantsKBSettings() { return hashWantsSettings; },
    get refreshKBExperimentRow() { return refreshExperimentRow; },
  };

  const { esc } = shared;
  const tt = (key, fallback, vars) => globalThis.CollieI18n?.t(key, vars, fallback) ?? fallback;

  // Archive reads require explicit readiness. Offline and moving keep the tab
  // visible so it can explain why the archives are unavailable.
  function kbOn() {
    return shared.sup?.kb === true && !kbUnavailable();
  }

  function kbStatus() {
    return shared.sup?.kb_status || "off";
  }

  function kbUnavailable(status = kbStatus()) {
    return status === "offline" || status === "moving";
  }

  function kbTabAvailable() {
    return kbOn() || kbUnavailable();
  }

  const state = {
    entries: [],
    entriesLoaded: false,
    detail: new Map(),
    selectedId: "",
    // Set by cross-surface jumps (map → library): the id must survive even
    // when it is outside the currently loaded entry window or kind filter.
    explicitSelect: "",
    mobileDetail: false,
    view: "list", // list | map
    query: "",
    kindFilter: "all",
    scope: "all", // all | public
    search: { seq: 0, results: null, loading: false },
    trash: [],
    map: { mode: "topics", zoom: 1, selected: "root", collapsed: new Set(), sheet: false, snapshot: null, topics: null },
    settingsData: undefined,
    mapDirty: false,
  };

  const api = {
    async get(path) {
      return (0, shared.api)(path);
    },
    async post(path, body) {
      return (0, shared.api)(path, { body });
    },
    overview() { return this.get("/api/kb/overview"); },
    entries(kind) {
      const q = kind && kind !== "all" ? "?kind=" + encodeURIComponent(kind) : "";
      return this.get("/api/kb/entries" + q);
    },
    detail(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id)); },
    material(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/material"); },
    sources(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/sources"); },
    recoverSources(id, after = "") { return this.post("/api/kb/entries/" + encodeURIComponent(id) + "/sources/recover", { after }); },
    summary(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/summary"); },
    search(query, kind, scope) {
      const params = new URLSearchParams({ q: query });
      if (kind && kind !== "all") params.set("kind", kind);
      if (scope === "public") params.set("scope", "public");
      return this.get("/api/kb/search?" + params.toString());
    },
    trash() { return this.get("/api/kb/trash"); },
    moveToTrash(id) { return this.post("/api/kb/trash", { object_id: id }); },
    restore(id) { return this.post("/api/kb/trash/restore", { object_id: id }); },
    promote(objectID, kind, title) { return this.post("/api/kb/entries/promote", { object_id: objectID, kind, title }); },
    setPrivate(objectID, privateFlag) { return this.post("/api/kb/entries/private", { object_id: objectID, private: privateFlag }); },
    excludeLink(fromID, toID, relation) { return this.post("/api/kb/links/exclude", { from_id: fromID, to_id: toID, relation }); },
    reallowLink(fromID, toID, relation) { return this.post("/api/kb/links/reallow", { from_id: fromID, to_id: toID, relation }); },
    setParent(objectID, parentID) { return this.post("/api/kb/projects/parent", { object_id: objectID, parent_id: parentID }); },
    tree() { return this.get("/api/kb/tree"); },
    map() { return this.get("/api/kb/map"); },
    settings() { return this.get("/api/super/kb/settings"); },
    saveSettings(body) { return this.post("/api/super/kb/settings", body); },
    modelProviders() { return this.get("/api/ext/small-model/providers"); },
    moveLibrary(machine) { return this.post("/api/super/kb/machine", { machine }); },
    saveModel(body) { return this.post("/api/super/kb/model", body); },
    retryModel() { return this.post("/api/super/kb/model/retry", {}); },
    retry() { return this.post("/api/super/kb/retry", {}); },
    rules() { return this.get("/api/super/kb/rules"); },
    saveRules(version, rules) { return this.post("/api/super/kb/rules", { version, kb_rules: rules }); },
  };

  const KIND_META = {
    project: { key: "kb.kindProject", zh: "项目", icon: "folder", raw: false },
    topic: { key: "kb.kindTopic", zh: "主题", icon: "lightbulb", raw: false },
    chat: { key: "kb.kindChat", zh: "聊天", icon: "message-square-text", raw: true },
    doc: { key: "kb.kindDoc", zh: "文档", icon: "file-text", raw: true },
    person: { key: "kb.kindPerson", zh: "人物", icon: "user", raw: false },
  };
  const KIND_ORDER = ["project", "topic", "chat", "doc", "person"];

  function kindLabel(kind) {
    const meta = KIND_META[kind];
    return meta ? tt(meta.key, meta.zh) : kind;
  }

  function isRawKind(kind) {
    return !!KIND_META[kind]?.raw;
  }

  // Human-readable channel names for internal ext:<channel> source ids.
  const SOURCE_CHANNELS = {
    "ext:larkx": ["kb.sourceLarkx", "飞书"],
    "ext:wechat": ["kb.sourceWechat", "微信"],
  };
  function sourceLabel(source) {
    const hit = SOURCE_CHANNELS[source];
    if (hit) return tt(hit[0], hit[1]);
    if (source?.startsWith("ext:")) return tt("kb.sourceExt", "扩展");
    if (source?.startsWith("wb:")) return tt("kb.sourceWorkbench", "工作台");
    return source || "";
  }
  // Lightweight mirror of kbSafeID's common case (no length/hash branch): raw
  // protocol ids are normally short safe tokens, so equality is enough to tell
  // a bare ref title apart from a human display name.
  function safeIDLite(raw) {
    return String(raw ?? "").trim().replace(/[^a-zA-Z0-9-_]/g, (ch) =>
      ch === " " || ch === "/" || ch === ":" || ch === "." ? "-" : "").replace(/^[-_]+|[-_]+$/g, "");
  }
  function pathRefSegment(entry) {
    const m = /^(?:chats|docs)\/[^/]+\/([^/]+)\//.exec(entry?.path || "");
    return m ? m[1] : "";
  }
  // Raw chat/doc objects historically used the protocol ref as their title.
  // Detect that shape from the materialized path so the UI can substitute a
  // readable label instead of echoing the internal id.
  function isBareProtocolTitle(entry) {
    if (!entry || !isRawKind(entry.kind) || !entry.title) return false;
    const seg = pathRefSegment(entry);
    if (!seg) return false;
    return entry.title === seg || safeIDLite(entry.title) === seg;
  }
  // Human-readable title for any surface. A bare protocol id on a raw entry is
  // replaced by the channel (when provenance is available) plus its kind; new
  // ingest writes the real conversation name, which passes through unchanged.
  function entryDisplayTitle(entry, provenance = []) {
    if (!entry) return "";
    if (isBareProtocolTitle(entry)) {
      const src = provenance.find((p) => p.source);
      const channel = src ? sourceLabel(src.source) : "";
      const kind = kindLabel(entry.kind);
      return channel ? channel + " · " + kind : kind;
    }
    return entry.title || entry.object_id || "";
  }

  // Search hits carry the indexed meta ("ext:channel · ref") in `source`
  // instead of an object path, so adapt them through the same readable-name
  // rules: a raw hit whose title still equals its protocol ref is replaced by
  // "channel · kind", and the source line keeps the channel name only.
  function searchHitDisplay(hit) {
    if (!hit) return { title: "", source: "" };
    const meta = String(hit.source || "");
    const sep = meta.indexOf(" · ");
    const rawSource = sep >= 0 ? meta.slice(0, sep) : "";
    const ref = sep >= 0 ? meta.slice(sep + 3) : "";
    const channel = rawSource ? sourceLabel(rawSource) : "";
    const kind = kindLabel(hit.kind);
    let title = hit.title || hit.id || "";
    const bare = isRawKind(hit.kind) && ref &&
      (title === ref || safeIDLite(title) === safeIDLite(ref));
    if (bare) title = channel ? channel + " · " + kind : kind;
    return { title, source: channel || kind };
  }

  function highlight(text, q) {
    const safe = esc(text ?? "");
    const words = q?.trim().split(/\s+/).filter(Boolean).map((w) =>
      w.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
    if (!words?.length) return safe;
    return safe.replace(new RegExp("(" + words.join("|") + ")", "gi"), '<mark class="inbox-hl">$1</mark>');
  }

  // Pinned objects form the 重点 group; fading objects fold into 久未用.
  function groupEntries(entries) {
    const pinned = [], active = [], fading = [];
    for (const e of entries) {
      if (e.status === "fading") fading.push(e);
      else if (e.pinned) pinned.push(e);
      else active.push(e);
    }
    return { pinned, active, fading };
  }

  function kbAgo(unixSec) {
    if (!unixSec) return "";
    const diff = Date.now() / 1000 - unixSec;
    if (diff < 60) return tt("kb.updatedJustNow", "刚刚");
    if (diff < 3600) return Math.round(diff / 60) + " min";
    if (diff < 86400) return Math.round(diff / 3600) + " h";
    if (diff < 86400 * 7) return Math.round(diff / 86400) + " d";
    const d = new Date(unixSec * 1000);
    return (d.getMonth() + 1) + "-" + String(d.getDate()).padStart(2, "0");
  }

  let markdownRenderer = null;
  function renderMarkdown(text) {
    if (!text) return "";
    try {
      markdownRenderer ||= window.collieMarkdown?.createRenderer?.({ externalContent: false, detectCodeLang: () => null });
      if (markdownRenderer) return markdownRenderer(text);
    } catch (err) { /* fall through to preformatted */ }
    return "<p>" + esc(text).replace(/\n{2,}/g, "</p><p>").replace(/\n/g, "<br>") + "</p>";
  }

  function openSheet(id, innerHTML) {
    closeSheet();
    const dlg = document.createElement("dialog");
    dlg.className = "sheet kb-dialog";
    dlg.id = id;
    dlg.innerHTML = innerHTML;
    document.body.append(dlg);
    dlg.showModal();
    dlg.addEventListener("close", () => dlg.remove(), { once: true });
    globalThis.CollieI18n?.applyDOM(dlg);
    return dlg;
  }

  function closeSheet() {
    document.querySelectorAll("dialog.kb-dialog[open]").forEach((d) => d.close());
  }

  function hashWantsMap() {
    return /^#\/auto\/kb\/map\b/.test(location.hash);
  }

  // The settings sub-page is a third KB sub-view alongside library and map,
  // but unlike those two it is not gated on the engine switch.
  function hashWantsSettings() {
    return /^#\/auto\/kb\/settings\b/.test(location.hash);
  }

  // Internal KB navigation uses replaceState (no hashchange event), so moves
  // must redraw explicitly. popstate (browser back/forward) is the only case
  // the hash changes underneath us, and it also needs a redraw when the
  // list/map mode flips.
  async function kbNavigate(hash) {
    shared.replaceHash?.(hash);
    await openKB();
  }
  function onKBHistory() {
    if (shared.view !== "auto" || shared.autoTab !== "kb") return;
    if (hashWantsSettings()) {
      // Shared select menus add a same-hash history entry.
      if (!shared.$("#kb-settings-page")?.isConnected) void openKB();
      return;
    }
    if (!kbOn()) return;
    const wantsMap = hashWantsMap();
    if ((wantsMap ? "map" : "list") !== state.view) void openKB();
  }
  addEventListener("popstate", onKBHistory);
  addEventListener("hashchange", onKBHistory);

  let renderSeq = 0;
  function beginRender() {
    const seq = ++renderSeq;
    const hash = location.hash, view = shared.view, tab = shared.autoTab;
    return () => seq === renderSeq && hash === location.hash &&
      view === shared.view && tab === shared.autoTab;
  }

  // openKB is the single entry point used by the automation tab machinery.
  // The KB tab owns its data; the generic auto cache never calls /api/super/kb.
  // It only runs on tab entry and route changes (the KB tab starts no poll
  // timer), so a full render is cheap and never fights in-tab interactions.
  async function openKB() {
    const body = shared.$("#auto-body");
    if (!body) return;
    const isCurrent = beginRender();
    body.classList.add("kb-full");
    if (hashWantsSettings()) {
      try {
        await shared.renderKBSettingsPage?.();
      } catch (err) {
        if (!isCurrent()) return;
        body.innerHTML = `<div class="kb-empty"><div class="kb-empty-ico">${shared.ico("circle-alert")}</div>
          <h3>${esc(tt("kb.loadFailedTitle", "加载失败"))}</h3><p>${esc(err.message)}</p>
          <button type="button" class="btn small primary" data-kb-reload>${esc(tt("kb.retry", "重试"))}</button></div>`;
        body.querySelector("[data-kb-reload]")?.addEventListener("click", () => void openKB());
      }
      if (isCurrent()) globalThis.CollieI18n?.applyDOM(body);
      return;
    }
    if (kbUnavailable()) {
      body.innerHTML = `<div class="kb-empty" role="status">
        <p>${esc(statusMeta(kbStatus()).text)}</p>
        <button type="button" class="btn small" data-kb-unavailable-settings>${esc(tt("kb.expSettings", "设置"))}</button>
      </div>`;
      body.querySelector("[data-kb-unavailable-settings]")?.addEventListener("click", () => shared.openKBSettings?.("library"));
      return;
    }
    if (!kbOn()) return;
    const wantMap = hashWantsMap();
    state.view = wantMap ? "map" : "list";
    try {
      if (state.view === "map") {
        if (state.mapDirty) state.map.snapshot = state.map.topics = null;
        state.mapDirty = false;
        await (0, shared.renderKBMap)(isCurrent);
      } else await (0, shared.renderKBLibrary)(isCurrent);
    } catch (err) {
      if (!isCurrent()) return;
      body.innerHTML = `<div class="kb-empty"><div class="kb-empty-ico">${shared.ico("circle-alert")}</div>
        <h3>${esc(tt("kb.loadFailedTitle", "加载失败"))}</h3><p>${esc(err.message)}</p>
        <button type="button" class="btn small primary" data-kb-reload>${esc(tt("kb.retry", "重试"))}</button></div>`;
      body.querySelector("[data-kb-reload]")?.addEventListener("click", () => void openKB());
    }
    if (isCurrent()) globalThis.CollieI18n?.applyDOM(body);
  }

  // Fall back to the inbox if the feature is switched off while the library
  // or map is open. A placement outage keeps the tab and clears its data. The
  // settings sub-page stays mounted with the engine off; there a frame flip
  // only patches the highlight/banner, never rebuilds the rules draft. Frame
  // status changes (starting → on, on → stopping …) also drive repaints so
  // controls cannot stay stuck in a waiting state.
  let lastFrameOn = kbOn();
  let lastFrameStatus = kbStatus();
  let lastFrameRev = shared.sup?.kb_rev;
  function dropArchiveCaches() {
    state.entries = [];
    state.entriesLoaded = false;
    state.detail = new Map();
    state.trash = [];
    state.search = { seq: state.search.seq + 1, results: null, loading: false };
    state.map.topics = state.map.snapshot = null;
    shared.clearKBDetail?.();
    closeSheet();
  }

  function applyKB() {
    const on = kbOn();
    const flipped = on !== lastFrameOn;
    lastFrameOn = on;
    const status = kbStatus();
    const wasUnavailable = kbUnavailable(lastFrameStatus);
    const statusChanged = status !== lastFrameStatus;
    lastFrameStatus = status;
    if (statusChanged && (kbUnavailable(status) || wasUnavailable)) {
      // Invalidate in-flight library/map requests even if the tab is hidden.
      renderSeq++;
      dropArchiveCaches();
    }
    const rev = shared.sup?.kb_rev;
    if (rev !== lastFrameRev) {
      lastFrameRev = rev;
      state.entriesLoaded = false;
      state.mapDirty = true;
      state.detail.clear();
    }
    const btn = shared.$("#auto-tab-kb");
    if (btn) btn.hidden = !kbTabAvailable();
    if (shared.autoTab !== "kb") {
      if (statusChanged) refreshExperimentRow();
      return;
    }
    if (hashWantsSettings()) {
      if ((flipped || statusChanged) && shared.view === "auto") void shared.refreshKBSettingsPage?.();
      return;
    }
    if (on || kbUnavailable(status)) {
      if ((statusChanged || flipped) && (wasUnavailable || kbUnavailable(status)) && shared.view === "auto") {
        void openKB();
      }
      return;
    }
    shared.autoTab = "inbox";
    shared.store?.set("autoTab", "inbox");
    const body = shared.$("#auto-body");
    if (body) body.classList.remove("kb-full");
    if (shared.view === "auto") {
      location.hash = "#/auto";
      shared.openAuto?.();
    }
  }

  // ---- experiment row (automation → settings → experiment card) ----
  let settingsReq, settingsSeq = 0, acceptedSettingsSeq = 0;
  function statusMeta(status) {
    const map = {
      off: ["kb.statusOff", "已关闭", "off"],
      starting: ["kb.statusStarting", "启动中", "info"],
      on: ["kb.statusOn", "运行中", "ok"],
      error: ["kb.statusError", "出错", "bad"],
      stopping: ["kb.statusStopping", "关闭中", "info"],
      offline: ["kb.placementOffline", "知识库所在电脑离线", "attn"],
      moving: ["kb.placementMovingStatus", "正在迁移知识库", "info"],
    };
    const [key, zh, tone] = map[status] || map.off;
    return { text: tt(key, zh), tone };
  }

  // Slim experiment row rendered inside the shared experiment card. Stable
  // on/off states show no pill: the switch itself carries that state.
  function kbSettingsCardHTML(data) {
    state.settingsData = data ?? state.settingsData;
    const settings = data?.settings || {};
    const enabled = settings.enabled === true;
    const status = data?.status || "off";
    const busy = status === "starting" || status === "stopping" || status === "moving";
    const meta = statusMeta(status);
    const pill = busy || status === "error" || status === "offline"
      ? `<span class="pill ${meta.tone}">${esc(meta.text)}</span>` : "";
    const shortcuts = status === "on" ? `
          <div class="kb-set-status kb-exp-links">
            <button type="button" class="btn ghost small" id="kb-open-tab">${esc(tt("kb.openKb", "打开知识库"))}</button>
            <button type="button" class="btn ghost small" id="kb-open-map">${esc(tt("kb.openMapShort", "打开知识导图"))}</button>
          </div>` : "";
    return `<div class="kb-exp-divider" role="separator"></div>
      <div class="kb-exp-row" id="kb-exp-row" aria-labelledby="kb-exp-title">
        <div class="kb-exp-info">
          <h4 id="kb-exp-title">${shared.ico("library")}${esc(tt("kb.experimentTitle", "知识库"))}</h4>
          <p>${esc(tt("kb.experimentDesc", "开启后，Collie 按规则从聊天和文档中沉淀档案。"))}</p>
        </div>
        ${shortcuts}
        <div class="kb-exp-acts">
          ${pill}
          <button type="button" class="btn ghost small" id="kb-exp-settings">${esc(tt("kb.expSettings", "设置"))}</button>
          <button type="button" id="kb-switch" class="switch" role="switch"
            aria-checked="${enabled}" data-saved="${enabled}" data-version="${Number(settings.version) || 0}"
            aria-labelledby="kb-exp-title"${busy ? " disabled" : ""}></button>
        </div>
      </div>`;
  }

  function paintKBSettings(data) {
    const expMount = shared.$("#kb-exp-mount");
    if (expMount?.isConnected) expMount.innerHTML = kbSettingsCardHTML(data);
  }

  function acceptKBSettings(data, seq = ++settingsSeq) {
    if (seq >= acceptedSettingsSeq &&
        (!state.settingsData?.settings || Number(data?.settings?.version) >= Number(state.settingsData.settings.version))) {
      state.settingsData = data;
      acceptedSettingsSeq = seq;
    }
    return state.settingsData;
  }

  function loadKBSettingsCard({ fresh = false } = {}) {
    if (settingsReq && !fresh) return settingsReq;
    const seq = ++settingsSeq;
    const request = api.settings()
      .then((data) => acceptKBSettings(data, seq))
      .finally(() => { if (settingsReq === request) settingsReq = null; });
    settingsReq = request;
    return request;
  }

  async function hydrateKBSettings() {
    let data;
    try {
      data = await loadKBSettingsCard();
    } catch (err) {
      if (err.status === 401) return;
    }
    paintKBSettings(data);
  }

  // A POST echo is fresher than the last SSE frame (the engine flips to
  // starting/stopping before answering); otherwise the live frame wins.
  function refreshExperimentRow(echo) {
    const expMount = shared.$("#kb-exp-mount");
    if (!expMount?.isConnected) return;
    const data = echo ?? state.settingsData;
    if (!data) return void hydrateKBSettings();
    paintKBSettings({ ...data, status: echo?.status || kbStatus() });
  }

  // The settings document is replaced whole on the server, so every save
  // echoes the full document and only patches its own field. The engine
  // switch and auto-fade therefore cannot reset each other, and provider/model
  // survive every save. A 409 bubbles to the caller, which re-GETs and redraws.
  async function postKBSettings(patch) {
    const cur = state.settingsData?.settings || {};
    const payload = {
      enabled: cur.enabled === true,
      auto_fade: cur.auto_fade !== false,
      ...cur,
      ...patch,
      version: Number(cur.version) || 0,
    };
    const data = await api.saveSettings(payload);
    acceptKBSettings(data);
    return data;
  }

  // Experiment-row interactions live outside the KB tab, so they use their
  // own document-level delegation guarded by the row container.
  let rowDelegated = false;
  function bindExperimentRow() {
    if (rowDelegated) return;
    rowDelegated = true;
    document.addEventListener("click", async (ev) => {
      const row = ev.target.closest?.("#kb-exp-row");
      if (!row) return;
      const button = ev.target.closest("button");
      if (!button) return;
      if (button.id === "kb-exp-settings") {
        shared.openKBSettings?.("settings");
        return;
      }
      if (button.id === "kb-open-tab" || button.id === "kb-open-map") {
        const target = button.id === "kb-open-map" ? "#/auto/kb/map" : "#/auto/kb";
        shared.replaceHash?.(target);
        shared.route?.();
        return;
      }
      if (button.id !== "kb-switch" || button.disabled) return;
      const next = button.getAttribute("aria-checked") !== "true";
      const previous = button.getAttribute("aria-checked");
      button.setAttribute("aria-checked", String(next));
      button.disabled = true;
      try {
        const data = await postKBSettings({ enabled: next });
        shared.toast?.(next ? tt("kb.statusOn", "运行中") : tt("kb.statusOff", "已关闭"));
        // The echo carries the fresh starting/stopping status, so paint it
        // directly instead of waiting for the next SSE frame.
        refreshExperimentRow(data);
      } catch (err) {
        if (err.status !== 409) {
          button.setAttribute("aria-checked", previous);
          shared.toast?.(err.message, "attn");
          button.disabled = false;
          return;
        }
        shared.toast?.(err.message, "attn");
        try { await loadKBSettingsCard(); } catch { /* the row keeps its last document */ }
        refreshExperimentRow();
      }
      shared.invalidateSuperSettings?.();
      shared.loadAuto?.();
    });
  }
  bindExperimentRow();

  const helpers = {
    tt, KIND_META, KIND_ORDER, kindLabel, isRawKind, highlight, groupEntries, kbAgo,
    renderMarkdown, openSheet, closeSheet, api, state, kbStatus, statusMeta, beginRender, hashWantsMap,
    sourceLabel, isBareProtocolTitle, entryDisplayTitle, searchHitDisplay,
  };
});
