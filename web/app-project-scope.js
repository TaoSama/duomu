duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openScopeSettings() { return openScopeSettings; },
    get closeScopeSettings() { return closeScopeSettings; },
    get refreshScopeProjects() { return refreshScopeProjects; },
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
  let editingProject = "";
  let renderedNames = [];
  let sheetReturnFocus = null;
  let sheetCurrentKey = "";
  let sheetFallbackCwd = "";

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

  function inferUnambiguousTopicProject(topicLow) {
    const seen = new Map();
    const observe = (cwd) => {
      if (!cwd) return;
      const b = shared.base?.(shared.repoOf?.(cwd) || cwd);
      if (b) seen.set(b.toLowerCase(), b);
    };
    for (const w of (shared.sup?.workers || [])) {
      if (String(w?.topic || "").trim().toLowerCase() === topicLow) observe(w.cwd);
    }
    for (const e of (shared.sup?.entries || [])) {
      if (String(e?.topic || "").trim().toLowerCase() === topicLow) observe(e.cwd);
    }
    return seen.size === 1 ? [...seen.values()][0] : "";
  }

  function explicitProjectContext() {
    // 1. Active topic filter linked to a project (explicit config first, else unambiguous observed cwd).
    const tf = typeof shared.topicFilter === "string" ? shared.topicFilter.trim() : "";
    if (tf) {
      const low = tf.toLowerCase();
      const hit = (scopeData?.topics || []).find((x) => String(x.name || "").toLowerCase() === low);
      if (hit?.effective?.project) return hit.effective.project;
      if (hit?.project) return hit.project;
      const inferred = inferUnambiguousTopicProject(low);
      if (inferred) return inferred;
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
    const tf = typeof shared.topicFilter === "string" ? shared.topicFilter.trim() : "";
    if (tf) {
      const low = tf.toLowerCase();
      const hit = (scopeData?.topics || []).find((x) => String(x.name || "").toLowerCase() === low);
      if (hit) {
        const proj = hit.effective?.project || hit.project || inferUnambiguousTopicProject(low);
        if (!proj) return false;
        if (hit.config && typeof hit.config.strict_project_scope === "boolean") {
          return hit.config.strict_project_scope;
        }
        if (hit.effective && typeof hit.effective.strict_project_scope === "boolean") {
          return hit.effective.strict_project_scope;
        }
        return isProjectStrict(proj);
      }
    }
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

  // Sidebar roots are per machine, but saved scopes are keyed only by name.
  // Keep the full API response for the sheet, topic picker and search.
  function settingsProjects(names) {
    const projects = scopeData.projects || [];
    const known = new Map(projects.map((p) => [p.key, p]));
    const visible = new Map();
    for (const name of names) {
      const key = "project:" + name.toLowerCase();
      if (visible.has(key)) {
        visible.get(key).shared = true;
        continue;
      }
      visible.set(key, { ...(known.get(key) || syntheticItemForKey("project:" + name)) });
    }
    const linked = new Set((scopeData.topics || []).map((topic) => topic.config?.project?.toLowerCase()));
    for (const p of projects) {
      if (!visible.has(p.key) && (p.config || linked.has(p.name.toLowerCase()))) visible.set(p.key, p);
    }
    if (editingProject && !visible.has(editingProject)) {
      visible.set(editingProject, known.get(editingProject) || syntheticItemForKey(editingProject));
    }
    return [...visible.values()];
  }

  function refreshScopeProjects() {
    if (!settingsActive || !scopeData) return;
    const names = shared.allProjectNames();
    if (names.length === renderedNames.length && names.every((name, i) => name === renderedNames[i])) return;
    const body = (0, shared.$)("#scopes-settings-body");
    const list = body?.querySelector("[data-scope-projects]");
    if (!list) return;
    renderedNames = names;
    const projects = settingsProjects(names);
    if (!selectedKey || (selectedKey.startsWith("project:") && !projects.some((p) => p.key === selectedKey))) {
      const draft = captureContainerDraft(body);
      renderSettingsPage();
      restoreContainerDraft(body, draft);
      return;
    }
    // A background session change must not replace an active editor or IME.
    body.querySelector("[data-scope-project-count]").textContent = projects.length;
    list.innerHTML = projectRowsHTML(projects);
  }

  function syntheticItemForKey(rawKey, fallbackCwd = "") {
    const colon = rawKey.indexOf(":");
    const kind = colon > 0 ? rawKey.slice(0, colon) : "project";
    const name = colon > 0 ? rawKey.slice(colon + 1) : rawKey;
    const key = `${kind}:${name.toLowerCase()}`;
    return {
      key,
      kind,
      name,
      project: kind === "project" ? name : "",
      cwd: fallbackCwd || "",
      config: null,
      effective: {
        key,
        kind,
        name,
        project: kind === "project" ? name : "",
        cwd: fallbackCwd || "",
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
        ? t("scopes.noteFtsShort", { size: kb }, `${kb} · 可按关键词召回`)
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
      return { text: t("scopes.noteOverLimit", { size: kb }, `超出 2 KB (${kb}) · 开启自动召回后按关键词匹配`), warn: true };
    }
    if (note.mode === "direct_truncated") {
      return { text: t("scopes.noteDirectTrim", { size: kb }, `可直接使用 (${kb} · 按 1.5 KB 预算截断)`), warn: false };
    }
    return { text: t("scopes.noteDirect", { size: kb }, `可直接使用 (${kb})`), warn: false };
  }

  function strictInheritOptionLabel(linkedProj) {
    const proj = String(linkedProj || "").trim();
    if (!proj) return t("scopes.strictModeInheritUnlinked", undefined, "继承（未关联项目 · 关闭）");
    return isProjectStrict(proj)
      ? t("scopes.strictModeInheritOn", undefined, "继承项目（当前：开启）")
      : t("scopes.strictModeInheritOff", undefined, "继承项目（当前：关闭）");
  }

  function strictDescText() {
    return t("scopes.strictDesc", undefined, "仅在当前项目范围内检索与召回历史对话、任务和记忆，不混入其他项目");
  }

  function syncTopicStrictInheritOption(form) {
    if (!form || form.dataset.scopeKind !== "topic") return;
    const modeSel = form.elements.strict_project_scope_mode;
    if (!modeSel) return;
    const linkedProj = form.elements.project?.value || "";
    const inheritOpt = modeSel.querySelector('option[value=""]');
    if (inheritOpt) inheritOpt.textContent = strictInheritOptionLabel(linkedProj);
    shared.syncPick?.(modeSel);
  }

  function editorFootHTML(item, { compact = false, formId = "" } = {}) {
    if (!item) return "";
    const cfg = item.config || {};
    const ownInst = typeof cfg.instructions === "string" ? cfg.instructions : "";
    const over = utf8Bytes(ownInst) > MAX_BYTES();
    const hasOwn = !!item.config;
    const formAttr = formId ? ` form="${esc(formId)}"` : "";
    return `<div class="scopes-form-foot">
        ${hasOwn ? `<button type="button" class="btn small warn" data-scope-clear="${esc(item.key)}">${esc(t("scopes.clearConfig", undefined, "清空配置"))}</button>` : "<span></span>"}
        <div class="scopes-form-foot-right">
          ${compact ? `<button type="button" class="btn small" data-scope-sheet-cancel>${esc(t("common.cancel", undefined, "取消"))}</button>` : ""}
          <button type="submit"${formAttr} class="btn primary small" data-scope-save${over ? " disabled" : ""}>${esc(t("set.save", undefined, "保存"))}</button>
        </div>
      </div>`;
  }

  function editorFormHTML(item, { compact = false, formId = "", omitFoot = false } = {}) {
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
    const strictVal = !!eff.strict_project_scope;
    const topicStrictMode = cfg.strict_project_scope === true ? "on" : cfg.strict_project_scope === false ? "off" : "";
    const cwdVal = cfg.cwd ?? item.cwd ?? "";
    const hasOwn = !!item.config;
    const projects = (scopeData?.projects || []).map((p) => p.name);
    const linkedProj = cfg.project || item.project || eff.project || "";
    const projOpts = [`<option value="">${esc(t("scopes.noParentProject", undefined, "不关联项目"))}</option>`]
      .concat(projects.map((p) => `<option value="${esc(p)}"${p.toLowerCase() === linkedProj.toLowerCase() ? " selected" : ""}>${esc(p)}</option>`))
      .join("");

    const inheritHint = isTopic && linkedProj
      ? `<div class="scopes-inherit-note">${esc(eff.instructions_source === "topic"
        ? t("scopes.inheritOverrideHint", { project: linkedProj }, `当前覆盖项目「${linkedProj}」指令；清空后恢复继承。`)
        : t("scopes.inheritFallbackHint", { project: linkedProj }, `已关联项目「${linkedProj}」，未填项自动继承。`))}</div>`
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

    const strictControlHTML = isTopic
      ? `<div class="scopes-pref-row scopes-pref-tri set-row">
        <div class="set-row-main">
          <label class="set-row-title" for="scope-strict-${compact ? "sheet" : "page"}">${esc(t("scopes.strictTitle", undefined, "严格项目隔离"))}</label>
          <div class="set-row-ctrl">
            <select id="scope-strict-${compact ? "sheet" : "page"}" name="strict_project_scope_mode" aria-label="${esc(t("scopes.strictTitle", undefined, "严格项目隔离"))}">
              <option value=""${topicStrictMode === "" ? " selected" : ""}>${esc(strictInheritOptionLabel(linkedProj))}</option>
              <option value="on"${topicStrictMode === "on" ? " selected" : ""}>${esc(t("scopes.strictModeOn", undefined, "开启（覆盖项目）"))}</option>
              <option value="off"${topicStrictMode === "off" ? " selected" : ""}>${esc(t("scopes.strictModeOff", undefined, "关闭（覆盖项目）"))}</option>
            </select>
          </div>
        </div>
        <small class="set-row-desc" data-scope-strict-desc>${esc(strictDescText())}</small>
      </div>`
      : `<div class="scopes-pref-row set-row">
        <div class="set-row-main">
          <span class="set-row-title">${esc(t("scopes.strictTitle", undefined, "严格项目隔离"))}</span>
          <div class="set-row-ctrl">
            <input type="checkbox" class="switch" role="switch" name="strict_project_scope"${strictVal ? " checked" : ""} aria-label="${esc(t("scopes.strictTitle", undefined, "严格项目隔离"))}">
          </div>
        </div>
        <small class="set-row-desc" data-scope-strict-desc>${esc(strictDescText())}</small>
      </div>`;

    return `<form${formId ? ` id="${esc(formId)}"` : ""} class="scopes-form" data-scope-form data-scope-key="${esc(item.key)}" data-scope-kind="${esc(item.kind)}" data-scope-name="${esc(item.name)}">
      ${!compact ? `<div class="scopes-editor-head">
        <div>
          <h3 class="scopes-editor-title">
            <span>${esc(item.name)}</span>
            <span class="pill plain">${esc(isTopic ? t("scopes.kindTopic", undefined, "话题") : t("scopes.kindProject", undefined, "项目"))}</span>
          </h3>
          ${inheritHint}
        </div>
      </div>` : inheritHint}
      ${isTopic ? `<div class="scopes-field set-row-field">
        <label class="scopes-field-label set-row-key" for="scope-parent-${compact ? "sheet" : "page"}">${esc(t("scopes.parentProject", undefined, "所属项目"))}</label>
        <div class="set-row-val"><select id="scope-parent-${compact ? "sheet" : "page"}" name="project">${projOpts}</select></div>
      </div>` : ""}
      <div class="scopes-field">
        <label class="scopes-field-label" for="scope-cwd-${compact ? "sheet" : "page"}">${esc(t("scopes.defaultCwd", undefined, "默认工作目录"))}</label>
        <label class="input-hit"><input type="text" id="scope-cwd-${compact ? "sheet" : "page"}" name="cwd" value="${esc(cwdVal)}" placeholder="${esc(t("scopes.cwdPlaceholder", undefined, "例如 ~/Workspaces/my-project"))}" autocomplete="off" spellcheck="false"></label>
      </div>
      <div class="scopes-field">
        <div class="scopes-field-head">
          <label class="scopes-field-label" for="scope-inst-${compact ? "sheet" : "page"}">${esc(t("scopes.instructions", undefined, "常驻指令"))}</label>
          <span class="scopes-byte-counter${over ? " is-over" : ""}" data-scope-bytes>${bytes} / ${maxB} B</span>
        </div>
        <textarea id="scope-inst-${compact ? "sheet" : "page"}" name="instructions" spellcheck="false" placeholder="${esc(isTopic
          ? t("scopes.topicInstPlaceholder", undefined, "输入本话题补充指令…")
          : t("scopes.projInstPlaceholder", undefined, "例如：分页固定双键排序、提交前运行单测…"))}">${esc(ownInst)}</textarea>
        <p class="scopes-field-err" data-scope-err${over ? "" : " hidden"}>${over ? esc(t("scopes.errOverLimit", { max: maxB }, `常驻指令超过 ${maxB} 字节上限`)) : ""}</p>
      </div>
      ${strictControlHTML}
      ${noteHTML}
      ${omitFoot ? "" : editorFootHTML(item, { compact })}
    </form>`;
  }

  function projectRowsHTML(projects) {
    // Note: project rows strictly never render topic Mark done / Reopen actions.
    return projects.length
      ? projects.map((p) => {
        const isOn = selectedKey === p.key;
        const badge = p.shared ? `<span class="pill plain">${esc(t("scopes.shared", undefined, "共用"))}</span>` : "";
        const lock = p.effective?.strict_project_scope
          ? `<span class="scopes-lock-ico" title="${esc(t("scopes.strictBadge", undefined, "严格隔离"))}" aria-label="${esc(t("scopes.strictBadge", undefined, "严格隔离"))}">${ico("lock")}</span>`
          : "";
        return `<button type="button" class="scopes-item${isOn ? " is-active" : ""}" data-scope-select="${esc(p.key)}"${isOn ? ' aria-current="true"' : ""}>
          <span class="scopes-item-ico" aria-hidden="true">${shared.FOLDER_SVG || ico("folder")}</span>
          <span class="scopes-item-main">
            <span class="scopes-item-title-row"><span class="scopes-item-name">${esc(p.name)}</span>${badge}${lock}</span>
            <span class="scopes-item-sub">${esc(projectSubtitle(p))}</span>
          </span>
        </button>`;
      }).join("")
      : `<div class="empty-row">${esc(t("scopes.noProjects", undefined, "还没有项目配置"))}</div>`;
  }

  function renderSettingsPage() {
    const body = (0, shared.$)("#scopes-settings-body");
    if (!body || body.hidden) return;
    if (!scopeData) {
      body.innerHTML = `<div class="card" aria-busy="true"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${esc(t("auto.loading", undefined, "加载中…"))}</span></div></div>`;
      return;
    }
    renderedNames = shared.allProjectNames();
    const projects = settingsProjects(renderedNames);
    const topics = scopeData.topics || [];
    const active = projects.find((p) => p.key === selectedKey) || topics.find((t) => t.key === selectedKey)
      || projects[0] || topics[0];
    selectedKey = active?.key || "";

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
          <div class="scopes-group-head"><span>${esc(t("scopes.groupProjects", undefined, "项目"))}</span><span data-scope-project-count>${projects.length}</span></div>
          <div class="card">
            <div class="scopes-group-list" role="list" data-scope-projects>${projectRowsHTML(projects)}</div>
            <form class="scopes-add-row" data-scope-add-project>
              <label class="input-hit"><input type="text" name="project_name" placeholder="${esc(t("scopes.addProjectPh", undefined, "输入项目名新增…"))}" aria-label="${esc(t("scopes.addProjectPh", undefined, "输入项目名新增…"))}" autocomplete="off" spellcheck="false"></label>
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
    if (preferredKey) {
      selectedKey = preferredKey;
      editingProject = preferredKey.startsWith("project:") ? preferredKey : "";
    }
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
    editingProject = "";
  }

  function captureContainerDraft(container) {
    if (!container) return null;
    const draft = { form: null, addProject: null, focus: null };
    const form = container.querySelector("[data-scope-form]");
    if (form) {
      draft.form = {
        key: form.dataset.scopeKey || "",
        cwd: form.elements.cwd ? form.elements.cwd.value : undefined,
        instructions: form.elements.instructions ? form.elements.instructions.value : undefined,
        project: form.elements.project ? form.elements.project.value : undefined,
        strictMode: form.elements.strict_project_scope_mode ? form.elements.strict_project_scope_mode.value : undefined,
        strictChecked: form.elements.strict_project_scope ? !!form.elements.strict_project_scope.checked : undefined,
      };
    }
    const addInput = container.querySelector("[data-scope-add-project] input[name='project_name']");
    if (addInput) draft.addProject = addInput.value;
    const ae = document.activeElement;
    if (ae && container.contains(ae)) {
      draft.focus = {
        id: ae.id || "",
        name: ae.getAttribute?.("name") || "",
        inAdd: !!ae.closest?.("[data-scope-add-project]"),
        selStart: typeof ae.selectionStart === "number" ? ae.selectionStart : null,
        selEnd: typeof ae.selectionEnd === "number" ? ae.selectionEnd : null,
      };
    }
    return draft;
  }

  function restoreContainerDraft(container, draft) {
    if (!container || !draft) return;
    const form = container.querySelector("[data-scope-form]");
    if (form && draft.form && (form.dataset.scopeKey || "") === draft.form.key) {
      if (draft.form.project !== undefined && form.elements.project) {
        form.elements.project.value = draft.form.project;
        shared.syncPick?.(form.elements.project);
      }
      if (draft.form.cwd !== undefined && form.elements.cwd) {
        form.elements.cwd.value = draft.form.cwd;
      }
      if (draft.form.instructions !== undefined && form.elements.instructions) {
        form.elements.instructions.value = draft.form.instructions;
        syncFormByteCounter(form.elements.instructions);
      }
      if (draft.form.strictMode !== undefined && form.elements.strict_project_scope_mode) {
        form.elements.strict_project_scope_mode.value = draft.form.strictMode;
        shared.syncPick?.(form.elements.strict_project_scope_mode);
      }
      if (draft.form.strictChecked !== undefined && form.elements.strict_project_scope) {
        form.elements.strict_project_scope.checked = draft.form.strictChecked;
      }
      syncTopicStrictInheritOption(form);
    }
    if (draft.addProject != null) {
      const addInput = container.querySelector("[data-scope-add-project] input[name='project_name']");
      if (addInput) addInput.value = draft.addProject;
    }
    if (draft.focus) {
      let target = null;
      if (draft.focus.id) target = container.querySelector(`#${globalThis.CSS?.escape ? CSS.escape(draft.focus.id) : draft.focus.id}`);
      if (!target && draft.focus.inAdd) target = container.querySelector("[data-scope-add-project] input[name='project_name']");
      if (!target && draft.focus.name) target = container.querySelector(`[data-scope-form] [name="${draft.focus.name}"]`);
      if (target && typeof target.focus === "function") {
        target.focus({ preventScroll: true });
        if (draft.focus.selStart != null && typeof target.setSelectionRange === "function") {
          try { target.setSelectionRange(draft.focus.selStart, draft.focus.selEnd ?? draft.focus.selStart); } catch { /* ignore */ }
        }
      }
    }
  }

  function refreshScopeSettingsForLang() {
    if (settingsActive && shared.view === "settings" && shared.current === "scopes") {
      const body = (0, shared.$)("#scopes-settings-body");
      const draft = captureContainerDraft(body);
      renderSettingsPage();
      restoreContainerDraft(body, draft);
    }
    if (sheetDialog.open) {
      const draft = captureContainerDraft(sheetDialog);
      renderScopeSheet();
      restoreContainerDraft(sheetDialog, draft);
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
    if (typeof openerEl === "string" && openerEl.trim()) return openerEl.trim();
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
    const rawTarget = sheetReturnFocus;
    sheetReturnFocus = null;
    const target = typeof rawTarget === "string" ? document.querySelector(rawTarget) : rawTarget;
    if (target && target.isConnected && target.getClientRects?.().length) {
      target.focus({ preventScroll: true });
      return;
    }
    const fallback = (0, shared.$)('[data-menu="duomu-menu"]') || (0, shared.$)("#task-btn") || (0, shared.$)("#super-input");
    if (fallback?.isConnected) fallback.focus({ preventScroll: true });
  }

  sheetDialog.addEventListener("close", () => {
    if (shared.pickOpen && sheetDialog.contains(shared.pickOpen)) (0, shared.closePick)?.();
    sheetDialog.innerHTML = "";
    sheetFallbackCwd = "";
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

  // Pointer focus must not scroll: the control would move away before the click lands.
  function revealSheetField() {
    const body = sheetDialog.querySelector(".scope-sheet-body"), field = document.activeElement;
    if (!body?.contains(field) || !field.matches?.(":focus-visible")) return;
    const b = body.getBoundingClientRect(), r = field.getBoundingClientRect();
    const pad = Math.max(0, Math.min(12, (b.height - r.height) / 2));
    if (r.bottom > b.bottom - pad && r.height <= b.height) body.scrollTop += Math.ceil(r.bottom - (b.bottom - pad));
    else if (r.top < b.top + pad || r.height > b.height) body.scrollTop -= Math.ceil(b.top + pad - r.top);
  }
  sheetDialog.addEventListener("focusin", revealSheetField);
  if (typeof ResizeObserver === "function") new ResizeObserver(revealSheetField).observe(sheetDialog); // The keyboard resizes the sheet after focus.

  function renderScopeSheet() {
    const items = allScopeItems();
    const cur = findScopeItem(sheetCurrentKey) || (sheetCurrentKey ? syntheticItemForKey(sheetCurrentKey, sheetFallbackCwd) : items[0] || null);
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
        ${editorFormHTML(cur, { compact: true, formId: "scope-sheet-form", omitFoot: true })}
      </div>
      ${editorFootHTML(cur, { compact: true, formId: "scope-sheet-form" })}`;
    sheetDialog.querySelectorAll("select").forEach((sel) => {
      shared.enhance?.(sel);
      shared.syncPick?.(sel);
    });
    shared.resetSheetEdits?.(sheetDialog); // Drawn from what is saved.
  }

  async function openScopeSheet(scopeKey = "", openerEl = null, opts = null) {
    sheetReturnFocus = resolvePersistentReturnFocus(openerEl || document.activeElement);
    sheetFallbackCwd = typeof opts?.cwd === "string" ? opts.cwd : "";
    // Close any open dropdown menus so focus & Escape are clean.
    shared.closeMenus?.();
    shared.closeProjMore?.(false);
    shared.closeCtx?.(false);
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

  function saveButtonForForm(form) {
    return form.querySelector("[data-scope-save]")
      || (form.id ? document.querySelector(`[data-scope-save][form="${globalThis.CSS?.escape ? CSS.escape(form.id) : form.id}"]`) : null);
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
    const saveBtn = saveButtonForForm(form);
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
    let strictVal;
    if (kind === "topic") {
      const mode = form.elements.strict_project_scope_mode?.value || "";
      strictVal = mode === "on" ? true : mode === "off" ? false : null;
    } else {
      strictVal = !!form.elements.strict_project_scope?.checked;
    }
    const saveBtn = saveButtonForForm(form);
    if (saveBtn) { saveBtn.disabled = true; shared.busy?.(saveBtn); }
    try {
      await (0, shared.api)("/api/super/project-scopes", {
        body: {
          key,
          kind,
          name,
          project,
          cwd,
          instructions,
          strict_project_scope: strictVal,
        },
      });
      await ensureProjectScopesLoaded(true);
      if (editingProject === key) editingProject = "";
      (0, shared.toast)(t("scopes.saved", undefined, "已保存配置"));
      shared.renderSessions?.();
      shared.renderSuper?.();
      if (settingsActive) renderSettingsPage();
      if (sheetDialog.open) closeScopeSheet();
    } catch (err) {
      (0, shared.toast)(err.message, "attn");
    } finally {
      if (saveBtn?.isConnected) { saveBtn.disabled = false; shared.busy?.(saveBtn, false); }
    }
  }

  async function handleScopeClear(key, trigger) {
    const item = findScopeItem(key);
    const label = item?.name || key;
    const ok = await (0, shared.ask)?.({
      title: t("scopes.clearConfirmTitle", { name: label }, `清空「${label}」的配置？`),
      text: t("scopes.clearConfirmBody", undefined, "清空后将移除常驻指令与隔离设置，不会删除已有的记忆笔记文件。"),
      ok: t("scopes.clearConfig", undefined, "清空配置"),
      warn: true,
    });
    if (!ok) return;
    if (trigger) trigger.disabled = true;
    try {
      await (0, shared.api)("/api/super/project-scopes/delete", { body: { key } });
      await ensureProjectScopesLoaded(true);
      if (editingProject === key) editingProject = "";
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
    if (settingsActive && selectedKey.startsWith("project:") && e.target.closest?.("#scopes-settings-body [data-scope-form]")) {
      editingProject = selectedKey;
    }
    if (e.target.matches?.("[data-scope-form] textarea[name='instructions']")) {
      syncFormByteCounter(e.target);
    }
  });

  document.addEventListener("change", (e) => {
    if (e.target.matches?.("[data-scope-sheet-select]")) {
      sheetCurrentKey = e.target.value;
      renderScopeSheet();
      return;
    }
    if (e.target.matches?.("[data-scope-form] select[name='project'], [data-scope-form] select[name='strict_project_scope_mode']")) {
      syncTopicStrictInheritOption(e.target.closest("[data-scope-form]"));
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
      editingProject = key;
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
      shared.closeMenus?.();
      if (fromKey) {
        selectedKey = fromKey;
        editingProject = fromKey.startsWith("project:") ? fromKey : "";
      }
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
      if (editingProject !== selectedKey) editingProject = "";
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
