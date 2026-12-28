duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openScopeSettings() { return openScopeSettings; },
    get closeScopeSettings() { return closeScopeSettings; },
    get refreshScopeSettingsForLang() { return refreshScopeSettingsForLang; },
    get openScopeSheet() { return openScopeSheet; },
    get closeScopeSheet() { return closeScopeSheet; },
    get ensureProjectScopesLoaded() { return ensureProjectScopesLoaded; },
    get projectScopeData() { return projectScopeData; },
    get isProjectStrict() { return isProjectStrict; },
    get strictProjectsList() { return strictProjectsList; },
    get knownProjectNames() { return knownProjectNames; },
    get activeProjectForSearch() { return activeProjectForSearch; },
    get defaultStrictSearchEnabled() { return defaultStrictSearchEnabled; },
    get autoRecallPillHTML() { return autoRecallPillHTML; },
    get autoRecallDetailsForEntry() { return autoRecallDetailsForEntry; },
  };

  const t = (key, vars, fallback) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback ?? key;
  const esc = (s) => (0, shared.esc)(s);
  const ico = (name) => (0, shared.ico)(name);
  const encoder = typeof TextEncoder !== "undefined" ? new TextEncoder() : null;
  const utf8Bytes = (s) => encoder ? encoder.encode(String(s || "")).length : String(s || "").length;

  let scopeData = null;
  let scopeLoading = null;
  let selectedKey = "";
  let settingsActive = false;
  let sheetReturnFocus = null;
  let sheetCurrentKey = "";

  const MAX_BYTES = () => scopeData?.max_instructions_bytes || 2048;

  function projectScopeData() {
    return scopeData;
  }

  function strictProjectsList() {
    const out = new Set();
    for (const p of (shared.sup?.strict_projects || [])) {
      if (p) out.add(String(p).toLowerCase());
    }
    for (const p of (scopeData?.projects || [])) {
      if (p?.effective?.strict_project_scope) out.add(String(p.name).toLowerCase());
    }
    return [...out];
  }

  function isProjectStrict(projectName) {
    const name = String(projectName || "").trim().toLowerCase();
    if (!name) return false;
    if ((shared.sup?.strict_projects || []).some((p) => String(p).toLowerCase() === name)) return true;
    return !!(scopeData?.projects || []).some((p) => String(p.name).toLowerCase() === name && p?.effective?.strict_project_scope);
  }

  function knownProjectNames() {
    const map = new Map();
    const add = (name) => {
      const clean = String(name || "").trim();
      if (!clean) return;
      const low = clean.toLowerCase();
      if (!map.has(low)) map.set(low, clean);
    };
    for (const p of (scopeData?.projects || [])) add(p?.name);
    for (const p of (shared.sup?.strict_projects || [])) add(p);
    for (const row of (shared.sideAllRows || [])) {
      const lbl = typeof shared.projectLabelOf === "function" ? shared.projectLabelOf(row) : "";
      if (lbl && lbl !== t("side.grp.other", undefined, "其他")) add(lbl);
    }
    return [...map.values()].sort((a, b) => a.localeCompare(b));
  }

  function explicitProjectContext() {
    // 1. Active topic filter linked to a project (via loaded config or workers/entries).
    const tf = typeof shared.topicFilter === "string" ? shared.topicFilter.trim() : "";
    if (tf) {
      const low = tf.toLowerCase();
      const hit = (scopeData?.topics || []).find((x) => String(x.name || "").toLowerCase() === low);
      if (hit?.project) return hit.project;
      const w = (shared.sup?.workers || []).find((x) => String(x?.topic || "").trim().toLowerCase() === low && x.cwd);
      if (w?.cwd) {
        const b = shared.base?.(shared.repoOf?.(w.cwd) || w.cwd);
        if (b) return b;
      }
      const e = (shared.sup?.entries || []).find((x) => String(x?.topic || "").trim().toLowerCase() === low && x.cwd);
      if (e?.cwd) {
        const b = shared.base?.(shared.repoOf?.(e.cwd) || e.cwd);
        if (b) return b;
      }
    }
    // 2. Currently viewing a pane/external session with a known repo/cwd.
    if (shared.view === "pane" && shared.current) {
      const p = shared.find?.(shared.current);
      if (p?.cwd) {
        const b = shared.base?.(shared.repoOf?.(p.cwd) || p.cwd);
        if (b) return b;
      }
    }
    return "";
  }

  function activeProjectForSearch() {
    const explicit = explicitProjectContext();
    if (explicit) return explicit;
    // Offer the first strict project (or first known project) as the one-click toggle target.
    const strict = (shared.sup?.strict_projects || [])[0]
      || (scopeData?.projects || []).find((p) => p?.effective?.strict_project_scope)?.name;
    if (strict) return strict;
    return knownProjectNames()[0] || "";
  }

  function defaultStrictSearchEnabled() {
    const explicit = explicitProjectContext();
    return !!(explicit && isProjectStrict(explicit));
  }

  async function ensureProjectScopesLoaded(force = false) {
    if (!force && scopeData) return scopeData;
    if (scopeLoading && !force) return scopeLoading;
    const req = (0, shared.api)("/api/super/project-scopes")
      .then((res) => {
        scopeData = res || { projects: [], topics: [], max_instructions_bytes: 2048 };
        // Keep snapshot strict_projects synchronized for sidebar lock icons.
        if (shared.sup) {
          shared.sup.strict_projects = (scopeData.projects || [])
            .filter((p) => p?.effective?.strict_project_scope)
            .map((p) => p.name);
        }
        return scopeData;
      })
      .finally(() => {
        if (scopeLoading === req) scopeLoading = null;
      });
    scopeLoading = req;
    return req;
  }

  function allScopeItems() {
    const projects = Array.isArray(scopeData?.projects) ? scopeData.projects : [];
    const topics = Array.isArray(scopeData?.topics) ? scopeData.topics : [];
    return [...projects, ...topics];
  }

  function findScopeItem(key) {
    if (!key) return null;
    const low = String(key).toLowerCase();
    return allScopeItems().find((it) => String(it.key || "").toLowerCase() === low) || null;
  }

  function ensureSelection(preferredKey = "") {
    if (preferredKey) {
      const hit = findScopeItem(preferredKey);
      if (hit) { selectedKey = hit.key; return hit; }
      // Allow opening a brand-new topic/project key that is not yet in list.
      if (/^(project|topic):.+/.test(preferredKey)) {
        selectedKey = preferredKey;
        return syntheticItemForKey(preferredKey);
      }
    }
    const cur = findScopeItem(selectedKey);
    if (cur) return cur;
    const first = allScopeItems()[0] || null;
    selectedKey = first ? first.key : "";
    return first;
  }

  function syntheticItemForKey(rawKey) {
    const colon = rawKey.indexOf(":");
    const kind = colon > 0 ? rawKey.slice(0, colon) : "project";
    const name = colon > 0 ? rawKey.slice(colon + 1) : rawKey;
    const key = `${kind}:${name.toLowerCase()}`;
    return {
      key,
      kind,
      name,
      project: kind === "project" ? name : "",
      cwd: "",
      config: null,
      effective: {
        key,
        kind,
        name,
        project: kind === "project" ? name : "",
        cwd: "",
        instructions: "",
        instructions_source: "",
        strict_project_scope: false,
        strict_source: "",
        has_own_config: false,
      },
      note: kind === "project" ? { project: name, path: `notes/${name}.md`, exists: false, size_bytes: 0, mode: "missing" } : null,
    };
  }

  function topicSubtitle(item) {
    const proj = item.project || item.effective?.project || "";
    const hasOwn = !!(item.config && (item.config.instructions || item.config.cwd || item.config.strict_project_scope != null));
    if (proj) {
      return hasOwn
        ? t("scopes.subOverride", { project: proj }, `覆盖 ${proj}`)
        : t("scopes.subInherit", { project: proj }, `继承 ${proj}`);
    }
    return hasOwn ? t("scopes.subConfigured", undefined, "已配置") : t("scopes.subUnlinked", undefined, "未关联项目");
  }

  function projectSubtitle(item) {
    const parts = [];
    if (item.cwd) parts.push(item.cwd);
    if (item.note?.exists) {
      const kb = (item.note.size_bytes / 1024).toFixed(1) + " KB";
      parts.push(item.note.mode === "fts_only"
        ? t("scopes.noteFtsShort", { size: kb }, `${kb} · 关键词召回`)
        : t("scopes.noteDirectShort", { size: kb }, `${kb} · 可直注`));
    }
    return parts.join(" · ") || t("scopes.subDefault", undefined, "默认");
  }

  function noteStatusLabel(note) {
    if (!note || !note.exists || note.mode === "missing") {
      return { text: t("scopes.noteMissing", undefined, "未创建"), warn: false };
    }
    const kb = (note.size_bytes / 1024).toFixed(1) + " KB";
    if (note.mode === "fts_only") {
      return { text: t("scopes.noteOverLimit", { size: kb }, `超出 2 KB (${kb}) · 走关键词召回`), warn: true };
    }
    if (note.mode === "direct_truncated") {
      return { text: t("scopes.noteDirectTrim", { size: kb }, `可直接使用 (${kb} · 按 1.5 KB 预算截断)`), warn: false };
    }
    return { text: t("scopes.noteDirect", { size: kb }, `可直接使用 (${kb})`), warn: false };
  }

  function editorFormHTML(item, { compact = false } = {}) {
    if (!item) {
      return `<div class="card scopes-editor-card"><div class="empty-row">${esc(t("scopes.emptySelect", undefined, "在左侧选择一个项目或话题，或先添加新项目。"))}</div></div>`;
    }
    const isTopic = item.kind === "topic";
    const cfg = item.config || {};
    const eff = item.effective || {};
    const ownInst = typeof cfg.instructions === "string" ? cfg.instructions : "";
    const bytes = utf8Bytes(ownInst);
    const maxB = MAX_BYTES();
    const over = bytes > maxB;
    const strictVal = isTopic
      ? (cfg.strict_project_scope != null ? !!cfg.strict_project_scope : !!eff.strict_project_scope)
      : !!eff.strict_project_scope;
    const strictInherited = isTopic && cfg.strict_project_scope == null && !!eff.strict_project_scope;
    const cwdVal = cfg.cwd ?? item.cwd ?? "";
    const hasOwn = !!item.config;
    const projects = (scopeData?.projects || []).map((p) => p.name);
    const linkedProj = cfg.project || item.project || eff.project || "";
    const projOpts = [`<option value="">${esc(t("scopes.noParentProject", undefined, "不关联项目"))}</option>`]
      .concat(projects.map((p) => `<option value="${esc(p)}"${p.toLowerCase() === linkedProj.toLowerCase() ? " selected" : ""}>${esc(p)}</option>`))
      .join("");

    const inheritHint = isTopic && linkedProj
      ? `<div class="scopes-inherit-note">${esc(eff.instructions_source === "topic"
        ? t("scopes.inheritOverrideHint", { project: linkedProj }, `当前由本话题覆盖项目「${linkedProj}」的常驻指令；清空后将回退到项目指令。`)
        : t("scopes.inheritFallbackHint", { project: linkedProj }, `留空时自动继承项目「${linkedProj}」的常驻指令与隔离设置。`))}</div>`
      : "";

    let noteHTML = "";
    if (!isTopic && item.note) {
      const ns = noteStatusLabel(item.note);
      const pathText = `memory/${item.note.path || `notes/${item.name}.md`}`;
      noteHTML = `<div class="scopes-note-box">
        <div class="scopes-note-head">
          <span class="scopes-note-path">${esc(pathText)}</span>
          <span class="scopes-note-status${ns.warn ? " is-warn" : ""}">${esc(ns.text)}</span>
        </div>
        ${item.note.preview ? `<p class="scopes-note-preview">${esc(item.note.preview)}</p>` : ""}
        <div class="scopes-note-acts">
          ${item.note.exists
            ? `<button type="button" class="btn small" data-scope-open-note="${esc(item.note.path)}">${esc(t("scopes.openInMemory", undefined, "在记忆中编辑"))}</button>`
            : `<button type="button" class="btn small" data-scope-create-note="${esc(item.name)}">${esc(t("scopes.createNote", undefined, "创建项目小档案"))}</button>`}
        </div>
      </div>`;
    }

    return `<form class="scopes-form" data-scope-form data-scope-key="${esc(item.key)}" data-scope-kind="${esc(item.kind)}" data-scope-name="${esc(item.name)}">
      ${!compact ? `<div class="scopes-editor-head">
        <div>
          <h3 class="scopes-editor-title">
            <span>${esc(item.name)}</span>
            <span class="pill plain">${esc(isTopic ? t("scopes.kindTopic", undefined, "话题") : t("scopes.kindProject", undefined, "项目"))}</span>
          </h3>
          ${inheritHint}
        </div>
      </div>` : inheritHint}
      ${isTopic ? `<div class="scopes-field">
        <label class="scopes-field-label" for="scope-parent-${compact ? "sheet" : "page"}">${esc(t("scopes.parentProject", undefined, "所属项目"))}</label>
        <select id="scope-parent-${compact ? "sheet" : "page"}" name="project">${projOpts}</select>
      </div>` : ""}
      <div class="scopes-field">
        <label class="scopes-field-label" for="scope-cwd-${compact ? "sheet" : "page"}">${esc(t("scopes.defaultCwd", undefined, "默认工作目录"))}</label>
        <input type="text" id="scope-cwd-${compact ? "sheet" : "page"}" name="cwd" value="${esc(cwdVal)}" placeholder="${esc(t("scopes.cwdPlaceholder", undefined, "例如 ~/Workspaces/my-project"))}" autocomplete="off" spellcheck="false">
      </div>
      <div class="scopes-field">
        <div class="scopes-field-head">
          <label class="scopes-field-label" for="scope-inst-${compact ? "sheet" : "page"}">${esc(t("scopes.instructions", undefined, "常驻指令"))}</label>
          <span class="scopes-byte-counter${over ? " is-over" : ""}" data-scope-bytes>${bytes} / ${maxB} B</span>
        </div>
        <textarea id="scope-inst-${compact ? "sheet" : "page"}" name="instructions" spellcheck="false" placeholder="${esc(isTopic
          ? t("scopes.topicInstPlaceholder", undefined, "留空则继承所属项目的常驻指令…")
          : t("scopes.projInstPlaceholder", undefined, "每次对话自动注入的项目约定与约束（≤ 2048 字节）…"))}">${esc(ownInst)}</textarea>
        <p class="scopes-field-err" data-scope-err${over ? "" : " hidden"}>${over ? esc(t("scopes.errOverLimit", { max: maxB }, `常驻指令超过 ${maxB} 字节上限`)) : ""}</p>
      </div>
      <div class="scopes-pref-row">
        <div class="scopes-pref-copy">
          <strong>${esc(t("scopes.strictTitle", undefined, "严格项目隔离"))}</strong>
          <span>${esc(strictInherited
            ? t("scopes.strictInheritedDesc", { project: linkedProj }, `继承自项目「${linkedProj}」：仅在当前项目范围内检索对话、任务与记忆`)
            : t("scopes.strictDesc", undefined, "仅在当前项目范围内检索与召回历史对话、任务和记忆，不混入其他项目"))}</span>
        </div>
        <input type="checkbox" class="switch" role="switch" name="strict_project_scope"${strictVal ? " checked" : ""} aria-label="${esc(t("scopes.strictTitle", undefined, "严格项目隔离"))}">
      </div>
      ${noteHTML}
      <div class="scopes-form-foot">
        ${hasOwn ? `<button type="button" class="btn small warn" data-scope-clear="${esc(item.key)}">${esc(t("scopes.clearConfig", undefined, "清空配置"))}</button>` : "<span></span>"}
        <div class="scopes-form-foot-right">
          ${compact ? `<button type="button" class="btn small" data-scope-sheet-cancel>${esc(t("common.cancel", undefined, "取消"))}</button>` : ""}
          <button type="submit" class="btn primary small" data-scope-save${over ? " disabled" : ""}>${esc(t("set.save", undefined, "保存"))}</button>
        </div>
      </div>
    </form>`;
  }

  function renderSettingsPage() {
    const body = (0, shared.$)("#scopes-settings-body");
    if (!body || body.hidden) return;
    if (!scopeData) {
      body.innerHTML = `<div class="card" aria-busy="true"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${esc(t("auto.loading", undefined, "加载中…"))}</span></div></div>`;
      return;
    }
    const projects = scopeData.projects || [];
    const topics = scopeData.topics || [];
    const active = ensureSelection();

    // Note: project rows strictly never render topic Mark done / Reopen actions.
    const projRows = projects.length
      ? projects.map((p) => {
        const isOn = active && active.key === p.key;
        const lock = p.effective?.strict_project_scope
          ? `<span class="scopes-lock-ico" title="${esc(t("scopes.strictBadge", undefined, "严格隔离"))}" aria-label="${esc(t("scopes.strictBadge", undefined, "严格隔离"))}">${ico("lock")}</span>`
          : "";
        return `<button type="button" class="scopes-item${isOn ? " is-active" : ""}" data-scope-select="${esc(p.key)}"${isOn ? ' aria-current="true"' : ""}>
          <span class="scopes-item-ico" aria-hidden="true">${shared.FOLDER_SVG || ico("folder")}</span>
          <span class="scopes-item-main">
            <span class="scopes-item-title-row"><span class="scopes-item-name">${esc(p.name)}</span>${lock}</span>
            <span class="scopes-item-sub">${esc(projectSubtitle(p))}</span>
          </span>
        </button>`;
      }).join("")
      : `<div class="empty-row">${esc(t("scopes.noProjects", undefined, "还没有项目配置"))}</div>`;

    const topicRows = topics.length
      ? topics.map((tp) => {
        const isOn = active && active.key === tp.key;
        const color = globalThis.duomuTopics?.colorOf ? globalThis.duomuTopics.colorOf(tp.name) : 1;
        return `<button type="button" class="scopes-item${isOn ? " is-active" : ""}" data-scope-select="${esc(tp.key)}"${isOn ? ' aria-current="true"' : ""}>
          <span class="scopes-item-ico" aria-hidden="true"><span class="pt-dot" style="--tc:var(--topic-${color})"></span></span>
          <span class="scopes-item-main">
            <span class="scopes-item-title-row"><span class="scopes-item-name">${esc(tp.name)}</span></span>
            <span class="scopes-item-sub">${esc(topicSubtitle(tp))}</span>
          </span>
        </button>`;
      }).join("")
      : `<div class="empty-row">${esc(t("scopes.noTopics", undefined, "还没有话题"))}</div>`;

    body.innerHTML = `<div class="scopes-grid">
      <div class="scopes-list-col">
        <div>
          <div class="scopes-group-head"><span>${esc(t("scopes.groupProjects", undefined, "项目"))}</span><span>${projects.length}</span></div>
          <div class="card">
            <div class="scopes-group-list" role="list">${projRows}</div>
            <form class="scopes-add-row" data-scope-add-project>
              <input type="text" name="project_name" placeholder="${esc(t("scopes.addProjectPh", undefined, "输入项目名新增…"))}" aria-label="${esc(t("scopes.addProjectPh", undefined, "输入项目名新增…"))}" autocomplete="off" spellcheck="false">
              <button type="submit" class="btn small">${esc(t("scopes.addProjectBtn", undefined, "添加"))}</button>
            </form>
          </div>
        </div>
        <div>
          <div class="scopes-group-head"><span>${esc(t("scopes.groupTopics", undefined, "话题"))}</span><span>${topics.length}</span></div>
          <div class="card"><div class="scopes-group-list" role="list">${topicRows}</div></div>
        </div>
      </div>
      <div class="scopes-editor-col">
        <div class="card scopes-editor-card">${editorFormHTML(active, { compact: false })}</div>
      </div>
    </div>`;

    body.querySelectorAll("select").forEach((sel) => {
      shared.enhance?.(sel);
      shared.syncPick?.(sel);
    });
  }

  async function openScopeSettings(restore, preferredKey = "") {
    settingsActive = true;
    if (preferredKey) selectedKey = preferredKey;
    renderSettingsPage();
    try {
      await ensureProjectScopesLoaded(true);
      if (!settingsActive) return;
      renderSettingsPage();
      if (restore) shared.restoreSimpleScroll?.((0, shared.$)("#scopes-settings-body"), restore);
    } catch (err) {
      if (!settingsActive) return;
      const body = (0, shared.$)("#scopes-settings-body");
      if (body) {
        body.innerHTML = `<div class="card"><div class="skel-err"><p class="ext-warn bad">${esc(err.message)}</p><button type="button" class="btn small" data-scope-retry>${esc(t("auto.retry", undefined, "重试"))}</button></div></div>`;
      }
    }
  }

  function closeScopeSettings() {
    settingsActive = false;
  }

  function refreshScopeSettingsForLang() {
    if (settingsActive && shared.view === "settings" && shared.current === "scopes") {
      renderSettingsPage();
    }
    if (sheetDialog.open) {
      renderScopeSheet();
    }
  }

  // ── Quick Scope Sheet (<dialog class="sheet scope-sheet">) ──
  const sheetDialog = document.createElement("dialog");
  sheetDialog.id = "scope-sheet";
  sheetDialog.className = "sheet scope-sheet";
  sheetDialog.dataset.pickLocal = "";
  sheetDialog.setAttribute("aria-labelledby", "scope-sheet-title");
  document.body.append(sheetDialog);

  function resolvePersistentReturnFocus(openerEl) {
    if (!openerEl || typeof openerEl.closest !== "function") {
      return (0, shared.$)('[data-menu="duomu-menu"]') || (0, shared.$)("#super-input");
    }
    if (openerEl.closest("#duomu-menu")) return (0, shared.$)('[data-menu="duomu-menu"]');
    if (openerEl.closest("#foot-menu")) return (0, shared.$)("#foot-more");
    if (openerEl.closest("#task-panel") && !shared.taskDock?.pinned) return (0, shared.$)("#task-btn");
    if (openerEl.closest("#mem-cite-pop")) return document.querySelector(".mem-cite[aria-expanded='true']") || (0, shared.$)("#super-input");
    if (openerEl.isConnected) return openerEl;
    return (0, shared.$)('[data-menu="duomu-menu"]') || (0, shared.$)("#super-input");
  }

  function restoreSheetFocus() {
    if (!sheetReturnFocus) return;
    const target = sheetReturnFocus;
    sheetReturnFocus = null;
    if (target && target.isConnected && target.getClientRects?.().length) {
      target.focus({ preventScroll: true });
      return;
    }
    const fallback = (0, shared.$)('[data-menu="duomu-menu"]') || (0, shared.$)("#task-btn") || (0, shared.$)("#super-input");
    if (fallback?.isConnected) fallback.focus({ preventScroll: true });
  }

  sheetDialog.addEventListener("close", () => {
    if (shared.pickOpen && sheetDialog.contains(shared.pickOpen)) (0, shared.closePick)?.();
    restoreSheetFocus();
  });

  sheetDialog.addEventListener("cancel", (e) => {
    e.preventDefault();
    if (shared.pickOpen && sheetDialog.contains(shared.pickOpen)) {
      (0, shared.closePick)?.(true);
      return;
    }
    closeScopeSheet();
  });

  sheetDialog.addEventListener("click", (e) => {
    if (e.target === sheetDialog) closeScopeSheet();
  });

  function renderScopeSheet() {
    const items = allScopeItems();
    const cur = findScopeItem(sheetCurrentKey) || (sheetCurrentKey ? syntheticItemForKey(sheetCurrentKey) : items[0] || null);
    if (cur) sheetCurrentKey = cur.key;
    const options = [];
    if (cur && !items.some((x) => x.key === cur.key)) {
      options.push(`<option value="${esc(cur.key)}" selected>${esc((cur.kind === "topic" ? t("scopes.kindTopic", undefined, "话题") : t("scopes.kindProject", undefined, "项目")) + " · " + cur.name)}</option>`);
    }
    for (const it of items) {
      const prefix = it.kind === "topic" ? t("scopes.kindTopic", undefined, "话题") : t("scopes.kindProject", undefined, "项目");
      options.push(`<option value="${esc(it.key)}"${cur && it.key === cur.key ? " selected" : ""}>${esc(`${prefix} · ${it.name}`)}</option>`);
    }
    sheetDialog.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="scope-sheet-head">
        <h3 id="scope-sheet-title">${esc(t("scopes.sheetTitle", undefined, "项目与话题配置"))}</h3>
        <div class="scope-sheet-head-acts">
          <button type="button" class="btn small ghost" data-scope-manage-all>${esc(t("scopes.allSettings", undefined, "全部设置"))}</button>
          <button type="button" class="icon-btn" data-scope-sheet-cancel aria-label="${esc(t("common.close", undefined, "关闭"))}" title="${esc(t("common.close", undefined, "关闭"))}">${ico("x")}</button>
        </div>
      </header>
      <div class="scope-sheet-body">
        ${options.length ? `<div class="scopes-field">
          <label class="scopes-field-label" for="scope-sheet-select">${esc(t("scopes.selectScope", undefined, "配置对象"))}</label>
          <select id="scope-sheet-select" data-scope-sheet-select>${options.join("")}</select>
        </div>` : ""}
        ${editorFormHTML(cur, { compact: true })}
      </div>`;
    sheetDialog.querySelectorAll("select").forEach((sel) => {
      shared.enhance?.(sel);
      shared.syncPick?.(sel);
    });
  }

  async function openScopeSheet(scopeKey = "", openerEl = null) {
    sheetReturnFocus = resolvePersistentReturnFocus(openerEl || document.activeElement);
    // Close any open dropdown menus so focus & Escape are clean.
    (0, shared.$$)(".menu").forEach((m) => { m.hidden = true; });
    if (scopeKey) {
      sheetCurrentKey = scopeKey;
    } else {
      const tf = typeof shared.topicFilter === "string" ? shared.topicFilter : "";
      const activeProj = activeProjectForSearch();
      sheetCurrentKey = tf ? `topic:${tf.toLowerCase()}` : (activeProj ? `project:${activeProj.toLowerCase()}` : "");
    }
    if (!sheetDialog.open) {
      sheetDialog.innerHTML = `<div class="scope-sheet-body"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${esc(t("auto.loading", undefined, "加载中…"))}</span></div></div>`;
      sheetDialog.showModal();
    }
    try {
      await ensureProjectScopesLoaded(true);
      if (!sheetDialog.open) return;
      renderScopeSheet();
      const firstInput = sheetDialog.querySelector("textarea, input[type='text'], button");
      firstInput?.focus({ preventScroll: true });
    } catch (err) {
      if (!sheetDialog.open) return;
      sheetDialog.innerHTML = `<div class="scope-sheet-body"><p class="ext-warn bad">${esc(err.message)}</p><button type="button" class="btn small" data-scope-sheet-cancel>${esc(t("common.close", undefined, "关闭"))}</button></div>`;
    }
  }

  function closeScopeSheet() {
    if (sheetDialog.open) {
      sheetDialog.close();
      restoreSheetFocus();
    }
  }

  // ── Form handlers (shared between Settings page & Quick Scope Sheet) ──
  function syncFormByteCounter(textarea) {
    const form = textarea.closest("[data-scope-form]");
    if (!form) return;
    const bytes = utf8Bytes(textarea.value);
    const maxB = MAX_BYTES();
    const over = bytes > maxB;
    const counter = form.querySelector("[data-scope-bytes]");
    if (counter) {
      counter.textContent = `${bytes} / ${maxB} B`;
      counter.classList.toggle("is-over", over);
    }
    const errEl = form.querySelector("[data-scope-err]");
    if (errEl) {
      errEl.hidden = !over;
      errEl.textContent = over ? t("scopes.errOverLimit", { max: maxB }, `常驻指令超过 ${maxB} 字节上限`) : "";
    }
    const saveBtn = form.querySelector("[data-scope-save]");
    if (saveBtn) saveBtn.disabled = over;
  }

  async function handleScopeSave(form) {
    const key = form.dataset.scopeKey || "";
    const kind = form.dataset.scopeKind || "project";
    const name = form.dataset.scopeName || "";
    const instructions = form.elements.instructions?.value || "";
    const maxB = MAX_BYTES();
    if (utf8Bytes(instructions) > maxB) {
      syncFormByteCounter(form.elements.instructions);
      return;
    }
    const cwd = form.elements.cwd?.value?.trim() || "";
    const project = kind === "topic" ? (form.elements.project?.value || "") : name;
    const strictChecked = !!form.elements.strict_project_scope?.checked;
    const saveBtn = form.querySelector("[data-scope-save]");
    if (saveBtn) saveBtn.disabled = true;
    try {
      await (0, shared.api)("/api/super/project-scopes", {
        body: {
          key,
          kind,
          name,
          project,
          cwd,
          instructions,
          strict_project_scope: strictChecked,
        },
      });
      await ensureProjectScopesLoaded(true);
      (0, shared.toast)(t("scopes.saved", undefined, "已保存配置"));
      shared.renderSessions?.();
      shared.renderSuper?.();
      if (settingsActive) renderSettingsPage();
      if (sheetDialog.open) closeScopeSheet();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      if (saveBtn?.isConnected) saveBtn.disabled = false;
    }
  }

  async function handleScopeClear(key, trigger) {
    const item = findScopeItem(key);
    const label = item?.name || key;
    const ok = await (0, shared.ask)?.({
      title: t("scopes.clearConfirmTitle", { name: label }, `清空「${label}」的配置？`),
      body: t("scopes.clearConfirmBody", undefined, "清空后将移除常驻指令与隔离设置，不会删除已有的记忆笔记文件。"),
      ok: t("scopes.clearConfig", undefined, "清空配置"),
      warn: true,
    });
    if (!ok) return;
    if (trigger) trigger.disabled = true;
    try {
      await (0, shared.api)("/api/super/project-scopes/delete", { body: { key } });
      await ensureProjectScopesLoaded(true);
      (0, shared.toast)(t("scopes.cleared", undefined, "已清空配置"));
      shared.renderSessions?.();
      shared.renderSuper?.();
      if (settingsActive) renderSettingsPage();
      if (sheetDialog.open) renderScopeSheet();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      if (trigger?.isConnected) trigger.disabled = false;
    }
  }

  async function handleCreateNote(projectName, trigger) {
    if (trigger) trigger.disabled = true;
    try {
      await (0, shared.api)("/api/super/project-scopes/note", { body: { project: projectName, text: "" } });
      await ensureProjectScopesLoaded(true);
      (0, shared.toast)(t("scopes.noteCreated", { project: projectName }, `已创建 memory/notes/${projectName}.md`));
      if (settingsActive) renderSettingsPage();
      if (sheetDialog.open) renderScopeSheet();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      if (trigger?.isConnected) trigger.disabled = false;
    }
  }

  // ── Global delegated listeners ──
  document.addEventListener("input", (e) => {
    if (e.target.matches?.("[data-scope-form] textarea[name='instructions']")) {
      syncFormByteCounter(e.target);
    }
  });

  document.addEventListener("change", (e) => {
    if (e.target.matches?.("[data-scope-sheet-select]")) {
      sheetCurrentKey = e.target.value;
      renderScopeSheet();
    }
  });

  document.addEventListener("submit", (e) => {
    const scopeForm = e.target.closest?.("[data-scope-form]");
    if (scopeForm) {
      e.preventDefault();
      void handleScopeSave(scopeForm);
      return;
    }
    const addForm = e.target.closest?.("[data-scope-add-project]");
    if (addForm) {
      e.preventDefault();
      const raw = addForm.elements.project_name?.value?.trim() || "";
      if (!raw || /[\\/]/.test(raw) || raw === "." || raw === "..") {
        (0, shared.toast)(t("scopes.invalidProjectName", undefined, "请输入有效的项目名"), "attn");
        return;
      }
      const key = `project:${raw.toLowerCase()}`;
      if (!findScopeItem(key)) {
        scopeData.projects = [...(scopeData.projects || []), syntheticItemForKey(key)];
      }
      selectedKey = key;
      addForm.reset();
      renderSettingsPage();
    }
  });

  document.addEventListener("click", (e) => {
    const openBtn = e.target.closest?.("[data-scope-sheet-open]");
    if (openBtn) {
      e.preventDefault();
      e.stopPropagation();
      const key = openBtn.dataset.scopeSheetOpen || "";
      if (openBtn.closest("#task-panel") && !shared.taskDock?.pinned) {
        shared.dismissTaskPanel?.(() => void openScopeSheet(key, (0, shared.$)("#task-btn")));
        return;
      }
      void openScopeSheet(key, openBtn);
      return;
    }
    const manageBtn = e.target.closest?.("[data-scope-manage-all]");
    if (manageBtn) {
      e.preventDefault();
      e.stopPropagation();
      const fromKey = sheetDialog.open ? sheetCurrentKey : "";
      if (sheetDialog.open) {
        sheetReturnFocus = null;
        sheetDialog.close();
      }
      (0, shared.$$)(".menu").forEach((m) => { m.hidden = true; });
      if (fromKey) selectedKey = fromKey;
      const go = () => {
        if (location.hash === "#/settings/scopes") shared.route?.();
        else location.hash = "#/settings/scopes";
      };
      if (manageBtn.closest("#task-panel") && !shared.taskDock?.pinned) {
        shared.dismissTaskPanel?.(go);
      } else {
        go();
      }
      return;
    }
    const selectBtn = e.target.closest?.("[data-scope-select]");
    if (selectBtn) {
      selectedKey = selectBtn.dataset.scopeSelect || "";
      renderSettingsPage();
      return;
    }
    const clearBtn = e.target.closest?.("[data-scope-clear]");
    if (clearBtn) {
      e.preventDefault();
      void handleScopeClear(clearBtn.dataset.scopeClear, clearBtn);
      return;
    }
    const cancelBtn = e.target.closest?.("[data-scope-sheet-cancel]");
    if (cancelBtn) {
      e.preventDefault();
      closeScopeSheet();
      return;
    }
    const retryBtn = e.target.closest?.("[data-scope-retry]");
    if (retryBtn) {
      e.preventDefault();
      void openScopeSettings();
      return;
    }
    const createNoteBtn = e.target.closest?.("[data-scope-create-note]");
    if (createNoteBtn) {
      e.preventDefault();
      void handleCreateNote(createNoteBtn.dataset.scopeCreateNote, createNoteBtn);
      return;
    }
    const openNoteBtn = e.target.closest?.("[data-scope-open-note]");
    if (openNoteBtn) {
      e.preventDefault();
      const rel = openNoteBtn.dataset.scopeOpenNote;
      if (sheetDialog.open) {
        sheetReturnFocus = null;
        sheetDialog.close();
      }
      if (rel) shared.openTaskFile?.(rel);
    }
  });

  // ── Assistant message auto-recall citation pill & popover data ──
  function autoRecallPillHTML(entry) {
    const meta = entry?.auto_recall;
    if (!meta || !Array.isArray(meta.hits) || !meta.hits.length) return "";
    const modeLabel = meta.mode === "direct"
      ? t("memCite.autoRecallDirectPill", { project: meta.project || t("scopes.kindProject", undefined, "项目") }, `小档案 · ${meta.project || "项目"}`)
      : meta.mode === "direct+fts"
        ? t("memCite.autoRecallMixedPill", { project: meta.project || t("memCite.label", undefined, "记忆"), n: meta.hits.length }, `记忆 · ${meta.project || "项目"} (${meta.hits.length})`)
        : t("memCite.autoRecallFtsPill", { n: meta.hits.length }, `记忆召回 · ${meta.hits.length} 条`);
    const lock = meta.strict ? `<span class="mem-cite-strict-ico" aria-hidden="true">${ico("lock")}</span>` : "";
    return `<button type="button" class="mem-cite" data-auto-recall-entry="${esc(entry.id || "")}" aria-haspopup="dialog" aria-expanded="false" title="${esc(modeLabel)}">${ico("book-open")}<span>${esc(modeLabel)}</span>${lock}</button>`;
  }

  function autoRecallDetailsForEntry(entryId) {
    if (!entryId) return null;
    const entries = typeof shared.chatEntries === "function" ? shared.chatEntries() : (shared.sup?.entries || []);
    const entry = entries.find((e) => e?.id === entryId);
    const meta = entry?.auto_recall;
    if (!meta || !Array.isArray(meta.hits) || !meta.hits.length) return null;
    const title = meta.mode === "direct"
      ? t("memCite.autoRecallDirectTitle", undefined, "项目小档案直注")
      : meta.mode === "direct+fts"
        ? t("memCite.autoRecallMixedTitle", undefined, "小档案直注 + 关键词召回")
        : t("memCite.autoRecallFtsTitle", undefined, "关键词记忆召回");
    const scopeLine = meta.project
      ? (meta.strict
        ? t("memCite.scopeStrict", { project: meta.project }, `仅限项目「${meta.project}」· 严格隔离`)
        : t("memCite.scopeLoose", { project: meta.project }, `项目「${meta.project}」· 允许跨项目召回`))
      : t("memCite.scopeGlobal", undefined, "全局记忆召回");
    const kindLabel = (k) => {
      if (k === "direct") return t("memCite.hitDirect", undefined, "直注");
      if (k === "same_project") return t("memCite.hitSameProject", undefined, "同项目");
      if (k === "cross_project") return t("memCite.hitCrossProject", undefined, "跨项目");
      return t("memCite.hitMemory", undefined, "记忆");
    };
    return {
      title,
      scopeLine,
      project: meta.project || "",
      strict: !!meta.strict,
      firstPath: meta.hits[0]?.path || "",
      excerpt: meta.excerpt || meta.hits[0]?.snippet || "",
      hits: meta.hits.map((h) => ({
        path: h.path,
        tag: kindLabel(h.kind),
        snippet: h.snippet || "",
      })),
    };
  }

  globalThis.DuomuI18n?.onChange?.(() => {
    refreshScopeSettingsForLang();
  });
});
