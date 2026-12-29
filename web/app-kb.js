duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get kbOn() { return kbOn; },
    get openKB() { return openKB; },
    get kbState() { return state; },
    get kbAPI() { return api; },
    get kbHelpers() { return helpers; },
    get kbNavigate() { return kbNavigate; },
    get loadKBSettingsCard() { return loadKBSettingsCard; },
    get configureKBEnabled() { return configureKBEnabled; },
    get kbSettingsForWrite() { return kbSettingsForWrite; },
    get postKBSettings() { return postKBSettings; },
    get acceptKBSettings() { return acceptKBSettings; },
  };

  const { esc } = shared;
  const tt = (key, fallback, vars) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback;

  // Archive reads require explicit readiness. Offline and moving keep the tab
  // visible so it can explain why the archives are unavailable.
  function kbOn() {
    return shared.sup?.kb === true && !shared.kbUnavailable();
  }

  function kbStatus() {
    return shared.sup?.kb_status || "off";
  }

  const state = {
    entries: [],
    entriesTotal: 0,
    entriesHasMore: false,
    entriesLoadingMore: false,
    entriesLoaded: false,
    counts: null,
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
    entries(kind, { offset = 0, limit = 40 } = {}) {
      const params = new URLSearchParams();
      if (kind && kind !== "all") params.set("kind", kind);
      if (offset > 0) params.set("offset", String(offset));
      if (limit && limit !== 40) params.set("limit", String(limit));
      const qs = params.toString();
      return this.get("/api/kb/entries" + (qs ? "?" + qs : ""));
    },
    detail(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id)); },
    timeline(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/timeline"); },
    material(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/material"); },
    sources(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/sources"); },
    recoverSources(id, after = "") { return this.post("/api/kb/entries/" + encodeURIComponent(id) + "/sources/recover", { after }); },
    summary(id) { return this.get("/api/kb/entries/" + encodeURIComponent(id) + "/summary"); },
    search(query, kind, scope, signal) {
      const params = new URLSearchParams({ q: query });
      if (kind && kind !== "all") params.set("kind", kind);
      if (scope === "public") params.set("scope", "public");
      return (0, shared.api)("/api/kb/search?" + params.toString(), { signal });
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

  function toISO(ts) {
    if (!ts) return "";
    if (typeof ts === "string") return Date.parse(ts) > 0 ? ts : "";
    const ms = ts > 1e12 ? ts : ts * 1000;
    return ms > 0 ? new Date(ms).toISOString() : "";
  }

  // Reuse inbox's shortTime/fullTime helpers so timestamps match the rest of the app.
  function formatTime(ts) {
    const iso = toISO(ts);
    if (!iso) return "";
    if (globalThis.duomuExt?.shortTime) return globalThis.duomuExt.shortTime(iso);
    return kbAgo(typeof ts === "number" ? ts : Date.parse(iso) / 1000);
  }

  function formatFullTime(ts) {
    const iso = toISO(ts);
    if (!iso) return "";
    return shared.fullTime ? shared.fullTime(iso) : iso;
  }

  function projectStatusMeta(st) {
    switch (st) {
      case "active": return { text: tt("kb.statusActive", "进行中"), pill: "info", badge: "info" };
      case "paused": return { text: tt("kb.statusPaused", "已暂停"), pill: "attn", badge: "p1" };
      case "done": return { text: tt("kb.statusDone", "已完成"), pill: "ok", badge: "ok" };
      default: return null;
    }
  }

  function importanceTone(imp) {
    switch (imp) {
      case "P0": return { tile: "t-p0", badge: "p0" };
      case "P1": return { tile: "t-p1", badge: "p1" };
      case "P2": return { tile: "t-p2", badge: "" };
      default: return { tile: "", badge: "" };
    }
  }

  let markdownRenderer = null;
  function renderMarkdown(text) {
    if (!text) return "";
    try {
      markdownRenderer ||= window.duomuMarkdown?.createRenderer?.({ externalContent: false, detectCodeLang: () => null });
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
    globalThis.DuomuI18n?.applyDOM(dlg);
    return dlg;
  }

  function closeSheet() {
    document.querySelectorAll("dialog.kb-dialog[open]").forEach((d) => d.close());
  }

  function hashWantsMap() {
    return /^#\/auto\/kb\/map\b/.test(location.hash);
  }

  // Internal KB navigation uses replaceState (no hashchange event), so moves
  // must redraw explicitly. popstate (browser back/forward) is the only case
  // the hash changes underneath us, and it also needs a redraw when the
  // list/map mode flips.
  async function kbNavigate(hash) {
    // The map is a page below the library, so Back returns to the library.
    if (hash === "#/auto/kb/map" && location.hash !== hash) { location.hash = hash; return; }
    if (hashWantsMap() && history.state?.duomuPrev === hash) { history.back(); return; }
    shared.replaceHash?.(hash);
    await openKB();
  }
  function onKBHistory() {
    if (shared.view !== "auto" || shared.autoTab !== "kb") return;
    if (!kbOn()) return;
    const wantsMap = hashWantsMap();
    if ((wantsMap ? "map" : "list") !== state.view) void openKB();
  }
  addEventListener("popstate", onKBHistory);
  addEventListener("hashchange", onKBHistory);

  let renderSeq = 0;
  function invalidateRender() { renderSeq++; }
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
    if (shared.kbUnavailable()) {
      shared.renderKBUnavailable(body);
      return;
    }
    if (!kbOn()) return;
    const wantMap = hashWantsMap();
    state.view = wantMap ? "map" : "list";
    if (!body.querySelector?.(".kb-shell, .kb-map-shell")) {
      body.innerHTML = `<div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${esc(tt("auto.loading", "正在读取…"))}</span></div>`;
    }
    if (!window.duomuLarkReader?.extensionKnown?.() && shared.fetchAuto) {
      try {
        const extensions = shared.autoData?.ext?.extensions ?? (await (0, shared.fetchAuto)("ext"))?.extensions;
        window.duomuLarkReader?.applyExtensionState(extensions);
      } catch (err) {
        console.debug("loading archive source icons:", err.message);
      }
      if (!isCurrent()) return;
    }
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
    if (isCurrent()) globalThis.DuomuI18n?.applyDOM(body);
  }

  // Settings documents are shared by the extension panel and its controls.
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

  let settingsToggle;
  function configureKBEnabled(enabled) {
    const toggle = async () => {
      const result = await api.post("/api/ext/kb", { enabled });
      await loadKBSettingsCard({ fresh: true }).catch(() => {});
      return result;
    };
    const request = (settingsToggle ?? Promise.resolve()).then(toggle, toggle);
    const pending = request.finally(() => {
      if (settingsToggle === pending) settingsToggle = null;
    });
    settingsToggle = pending;
    return pending;
  }

  async function kbSettingsForWrite() {
    // An extension switch increments the same configuration version used by
    // the fade and model controls, even when their DOM is kept mounted.
    while (settingsToggle) await settingsToggle.catch(() => {});
    return state.settingsData?.settings;
  }

  // The settings document is replaced whole on the server, so every save
  // echoes the full document and only patches its own field. The engine
  // switch and auto-fade therefore cannot reset each other, and provider/model
  // survive every save. A 409 bubbles to the caller, which re-GETs and redraws.
  async function postKBSettings(patch) {
    const cur = await kbSettingsForWrite() || {};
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

  const helpers = {
    tt, KIND_META, KIND_ORDER, kindLabel, isRawKind, highlight, groupEntries, kbAgo,
    formatTime, formatFullTime, projectStatusMeta, importanceTone,
    renderMarkdown, openSheet, closeSheet, api, state, kbStatus, statusMeta, beginRender, invalidateRender, hashWantsMap,
    sourceLabel, isBareProtocolTitle, entryDisplayTitle, searchHitDisplay,
  };
});
