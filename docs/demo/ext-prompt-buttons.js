// Built-in prompt-buttons extension settings panel (接入 → 快捷按钮).
(() => {
  "use strict";

  const tx = (key, vars, zh) => {
    const val = globalThis.DuomuI18n?.t(key, vars, zh);
    if (val && val !== key) return val;
    return vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh;
  };
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
  const ico = (name, cls = "") => window.duomuIcons?.svg(name, cls) || "";
  const isEn = () => !!globalThis.DuomuI18n?.isEn?.();
  const isComposerDock = (d) => d === "top" || d === "tools" || d === "left" || d === "right";

  const TONES = [
    { id: "analysis", key: "pb.toneAnalysis", zh: "雾靛蓝 · 分析" },
    { id: "language", key: "pb.toneLanguage", zh: "鼠尾草绿 · 语言" },
    { id: "review", key: "pb.toneReview", zh: "琥珀棕 · 复核" },
    { id: "error", key: "pb.toneError", zh: "珊瑚红 · 排错" },
  ];

  const ICON_CHOICES = [
    "layers", "layout-list", "file-diff", "bug", "lightbulb", "languages",
    "arrow-left-right", "shield-check", "play", "book-open", "pen-line", "shield-alert",
    "message-square-reply", "list-checks", "git-pull-request", "sparkles", "clipboard-list",
    "file-code", "terminal", "folder-root", "globe", "pencil", "presentation",
    "scroll-text", "text-search", "clock", "circle-check", "zap", "brain", "bot",
  ];

  function displayLabel(item) {
    if (!item) return "";
    if (window.duomuPromptButtons?.displayLabel) return window.duomuPromptButtons.displayLabel(item);
    return isEn() ? (item.label_en || item.label || item.id) : (item.label || item.label_en || item.id);
  }

  function displayPromptText(item, kind) {
    if (!item) return "";
    return window.duomuPromptButtons?.displayPrompt?.(item, kind) ?? (kind && kind !== "super" && item.prompt_single ? item.prompt_single : (item.prompt || ""));
  }

  function modePill(mode) {
    if (mode === "preview") return tx("pb.modePreview", null, "独立预览");
    if (mode === "fill") return tx("pb.modeFill", null, "填空草稿");
    if (mode === "send") return tx("pb.modeSend", null, "直接发送");
    return tx("pb.modeDraft", null, "写入草稿");
  }

  function dockLabelText(dock) {
    switch (dock) {
      case "top": return tx("pb.mountDock", null, "输入框");
      case "tools": return tx("pb.mountDockTools", null, "工具栏");
      case "left": return tx("pb.mountDockLeft", null, "输入框左");
      case "right": return tx("pb.mountDockRight", null, "输入框右");
      case "finder": return tx("pb.mountDockFinder", null, "仅快捷面板");
      default: return "";
    }
  }

  function mountSummary(item) {
    const m = item.mounts || {};
    const tags = [];
    if (m.dock && m.dock !== "none") {
      const dockTxt = dockLabelText(m.dock);
      const scope = m.session_scope === "main" ? tx("pb.mountMain", null, "主会话")
        : m.session_scope === "single" ? tx("pb.mountSingle", null, "单会话")
        : m.session_scope === "dev" ? tx("pb.mountDev", null, "开发会话")
        : m.session_scope === "aside" ? tx("pb.mountAside", null, "侧边聊天")
        : "";
      tags.push(scope ? `${dockTxt} · ${scope}` : dockTxt);
    }
    if (m.message) tags.push(tx("pb.mountMessage", null, "AI 消息"));
    if (m.selection) tags.push(tx("pb.mountSelection", null, "划词"));
    if (m.code) tags.push(tx("pb.mountCode", null, "代码块"));
    if (m.inbox) {
      const inboxMap = {
        ai: tx("pb.mountInboxAi", null, "AI 帮回"),
        duomu: tx("pb.mountInboxDuomu", null, "发给 Duomu"),
        github: "GitHub",
      };
      tags.push(inboxMap[m.inbox] || tx("pb.mountInbox", null, "收件箱"));
    }
    if (item.when === "error") tags.push(tx("pb.whenError", null, "仅出错态"));
    if (item.when === "working") tags.push(tx("pb.whenWorking", null, "仅运行中"));
    if (item.when === "done") tags.push(tx("pb.whenDone", null, "仅完成后"));
    if (item.when === "hook") tags.push(item.match ? `${tx("pb.whenHook", null, "标记触发")}:${item.match}` : tx("pb.whenHook", null, "标记触发"));
    return tags;
  }

  function groupOfBuiltin(item) {
    const m = item.mounts || {};
    if (isComposerDock(m.dock) || m.dock === "finder") return "composer";
    if (m.message) return "message";
    if (m.inbox) return "inbox";
    return "context";
  }

  function renderRow(item, idx, total) {
    const name = displayLabel(item);
    const fullPrompt = displayPromptText(item);
    const snippet = String(fullPrompt).replace(/\s+/g, " ").trim();
    const mounts = mountSummary(item);
    const orderControls = `<span class="pb-order-btns">
      <button type="button" class="icon-btn" data-pb-move="up" data-pb-id="${esc(item.id)}" ${idx === 0 ? "disabled" : ""} aria-label="${esc(tx("pb.moveUp", null, "上移"))}" title="${esc(tx("pb.moveUp", null, "上移"))}">${ico("chevron-up")}</button>
      <button type="button" class="icon-btn" data-pb-move="down" data-pb-id="${esc(item.id)}" ${idx >= total - 1 ? "disabled" : ""} aria-label="${esc(tx("pb.moveDown", null, "下移"))}" title="${esc(tx("pb.moveDown", null, "下移"))}">${ico("chevron-down")}</button>
    </span>`;
    return `<div class="pb-row${item.enabled ? "" : " is-off"}" data-pb-item="${esc(item.id)}" draggable="true">
      <span class="pb-ico" data-prompt-tone="${esc(item.tone || "analysis")}">${ico(item.icon || "sparkles")}</span>
      <div class="pb-row-main">
        <div class="pb-row-top">
          <span class="pb-row-name" title="${esc(name)}">${esc(name)}</span>
          <span class="pill plain" title="${esc(modePill(item.mode))}">${esc(modePill(item.mode))}</span>
          ${mounts.map((t, i) => `<span class="pill plain pb-mount${i ? " pb-mount-rest" : ""}" title="${esc(t)}">${esc(t)}</span>`).join("")}
          ${mounts.length > 1 ? `<span class="pill plain pb-mount-count" title="${esc(mounts.join(" · "))}">+${mounts.length - 1}</span>` : ""}
          ${item.builtin && item.modified ? `<span class="pill info">${esc(tx("pb.modified", null, "已修改"))}</span>` : ""}
        </div>
        <div class="pb-row-snippet" title="${esc(fullPrompt)}">${esc(snippet)}</div>
      </div>
      <div class="pb-row-acts">
        ${orderControls}
        ${item.builtin && item.modified ? `<button type="button" class="btn ghost small" data-pb-reset-one="${esc(item.id)}" aria-label="${esc(tx("pb.resetOne", null, "还原默认"))}">${ico("undo-2", "narrow-only")}<span class="narrow-hide">${esc(tx("pb.resetOne", null, "还原默认"))}</span></button>` : ""}
        <button type="button" class="btn ghost small" data-pb-edit="${esc(item.id)}">${esc(tx("pb.editBtn", null, "编辑"))}</button>
        ${!item.builtin ? `<button type="button" class="btn ghost small danger" data-pb-delete="${esc(item.id)}" aria-label="${esc(tx("pb.deleteBtn", null, "删除"))}">${ico("trash-2", "narrow-only")}<span class="narrow-hide">${esc(tx("pb.deleteBtn", null, "删除"))}</span></button>` : ""}
        <input type="checkbox" class="switch" role="switch" data-pb-toggle="${esc(item.id)}" aria-label="${esc(name)}"${item.enabled ? " checked" : ""}>
      </div>
    </div>`;
  }

  function renderPanel(state) {
    if (state.error && !state.data) {
      return `<div class="card"><div class="form"><p class="ext-warn bad">${esc(tx("pb.loadError", { err: state.error }, "读取快捷按钮配置失败：" + state.error))}</p>
        <div class="form-actions"><button type="button" class="btn small" data-pb-retry>${esc(tx("common.retry", null, "重试"))}</button></div></div></div>`;
    }
    const data = state.data;
    if (!data) {
      return `<div class="card" aria-busy="true"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${esc(tx("common.loading", null, "正在读取…"))}</span></div></div>`;
    }

    const items = data.items || [];
    const builtins = items.filter((it) => it.builtin);
    const customs = items.filter((it) => !it.builtin);
    const enabledBuiltins = builtins.filter((it) => it.enabled).length;
    const defaultsEnabled = data.defaults_enabled !== false;
    const anyModified = builtins.some((it) => it.modified || !it.enabled) || !defaultsEnabled;
    const customLimit = data.custom_limit || 32;
    const anyCustomOn = customs.some((it) => it.enabled);
    const anyCustomOff = customs.some((it) => !it.enabled);

    const groups = [
      { id: "composer", title: tx("pb.groupComposer", null, "输入框停靠位"), list: [] },
      { id: "message", title: tx("pb.groupMessage", null, "AI 消息底栏"), list: [] },
      { id: "context", title: tx("pb.groupContext", null, "划词与代码块"), list: [] },
      { id: "inbox", title: tx("pb.groupInbox", null, "外部收件箱"), list: [] },
    ];
    const groupMap = new Map(groups.map((g) => [g.id, g]));
    for (const it of builtins) {
      groupMap.get(groupOfBuiltin(it)).list.push(it);
    }

    const defaultsBody = groups.filter((g) => g.list.length).map((g) => `<div class="pb-group">
      <div class="pb-group-h"><span>${esc(g.title)}</span><span>${g.list.length}</span></div>
      <div class="pb-list">${g.list.map((it, idx) => renderRow(it, idx, g.list.length)).join("")}</div>
    </div>`).join("");

    const customBody = customs.length
      ? `<div class="pb-list">${customs.map((it, idx) => renderRow(it, idx, customs.length)).join("")}</div>`
      : `<div class="empty-row">${esc(tx("pb.customEmpty", null, "还没有自定义快捷按钮，可点右上角「新增按钮」创建，或从下方进阶模板库一键添加。"))}</div>`;

    const starters = data.starters || [];
    const starterCats = [];
    const catMap = new Map();
    for (const st of starters) {
      const cat = isEn() ? (st.category_en || st.category) : st.category;
      if (!catMap.has(cat)) {
        const bucket = { name: cat, list: [] };
        catMap.set(cat, bucket);
        starterCats.push(bucket);
      }
      catMap.get(cat).list.push(st);
    }
    const startersBody = starterCats.map((cat) => `<div class="pb-group">
      <div class="pb-group-h"><span>${esc(cat.name)}</span><span>${cat.list.length}</span></div>
      <div class="pb-list">${cat.list.map((st) => {
        const tpl = st.template || {};
        const name = isEn() ? (tpl.label_en || tpl.label) : tpl.label;
        const summary = isEn() ? (st.summary_en || st.summary) : st.summary;
        const mounts = mountSummary(tpl);
        const capReached = customs.length >= customLimit;
        return `<div class="pb-row" data-pb-starter="${esc(st.id)}">
          <span class="pb-ico" data-prompt-tone="${esc(tpl.tone || "analysis")}">${ico(tpl.icon || "sparkles")}</span>
          <div class="pb-row-main">
            <div class="pb-row-top">
              <span class="pb-row-name" title="${esc(name)}">${esc(name)}</span>
              <span class="pill plain">${esc(modePill(tpl.mode))}</span>
              ${mounts.map((t) => `<span class="pill plain">${esc(t)}</span>`).join("")}
            </div>
            <div class="pb-row-snippet" title="${esc(displayPromptText(tpl))}">${esc(summary)}</div>
          </div>
          <div class="pb-row-acts">
            ${st.added
              ? `<span class="pill ok">${esc(tx("pb.starterAdded", null, "已添加"))}</span>`
              : `<button type="button" class="btn ghost small" data-pb-add-starter-paused="${esc(st.id)}"${capReached ? " disabled" : ""}>${esc(tx("pb.starterAddPaused", null, "添加但不启用"))}</button>
                 <button type="button" class="btn small" data-pb-add-starter="${esc(st.id)}"${capReached ? " disabled" : ""}>${esc(tx("pb.starterAdd", null, "立即启用"))}</button>`}
          </div>
        </div>`;
      }).join("")}</div>
    </div>`).join("");

    const rawEngine = String(data.preview_engine || "").trim();
    const previewEngine = rawEngine === "small-model" ? "small-model" : (rawEngine === "auto" ? "auto" : "");
    const ps = data.preview_status || { small_model_enabled: false, active_engine: "router", fallback_reason: "", providers: [] };
    const savedModel = String(data.preview_model || "").trim();
    const readyProviders = (ps.providers || []).filter((p) =>
      p.has_api_key && (
        String(p.default_model || "").trim() !== "" ||
        (Array.isArray(p.models) && p.models.length > 0) ||
        (p.id === data.preview_provider_id && savedModel !== "")
      ));
    const smallModelActive = ps.active_engine === "small-model" && !ps.fallback_reason;
    const chosenProvider = readyProviders.find((p) => p.id === data.preview_provider_id) || null;
    const providerModels = chosenProvider && Array.isArray(chosenProvider.models)
      ? chosenProvider.models.map((m) => String(m || "").trim()).filter(Boolean)
      : [];
    const savedModelStale = !!(chosenProvider && savedModel && providerModels.length > 0 && !providerModels.includes(savedModel));
    const effectiveModel = chosenProvider
      ? (savedModelStale
        ? (String(chosenProvider.default_model || "").trim() || providerModels[0] || "")
        : savedModel)
      : "";
    const modelOptions = chosenProvider
      ? (providerModels.length > 0 ? providerModels : (savedModel ? [savedModel] : []))
      : [];
    const selectedModel = savedModelStale
      ? (modelOptions.includes(effectiveModel) ? effectiveModel : "")
      : savedModel;
    const fallbackDisabled = ps.fallback_reason === "small_model_disabled" || !ps.small_model_enabled;

    const smallModelDetail = previewEngine === "small-model"
      ? (smallModelActive
        ? `<div class="pb-pref-sub set-row-fields set-row-divided">
            <label class="set-row-field"><span class="set-row-key">${esc(tx("pb.previewProviderLabel", null, "指定提供方"))}</span>
              <span class="set-row-val"><select data-pb-pref="preview_provider_id">
                <option value="">${esc(tx("pb.previewAutoProvider", null, "自动选择首个可用提供方"))}</option>
                ${readyProviders.map((p) => `<option value="${esc(p.id)}"${p.id === data.preview_provider_id ? " selected" : ""}>${esc(p.name || p.id)}</option>`).join("")}
              </select></span>
            </label>
            ${chosenProvider && modelOptions.length ? `<label class="set-row-field"><span class="set-row-key">${esc(tx("pb.previewModelLabel", null, "指定模型"))}</span>
              <span class="set-row-val"><select data-pb-pref="preview_model">
                <option value="">${esc(tx("pb.previewAutoModel", null, "使用提供方默认模型"))}</option>
                ${modelOptions.map((m) => `<option value="${esc(m)}"${m === selectedModel ? " selected" : ""}>${esc(m)}</option>`).join("")}
              </select></span>
            </label>` : ""}
            ${savedModelStale && effectiveModel
              ? `<p class="pb-pref-note full">${esc(tx("pb.previewModelStaleFallback", { saved: savedModel, effective: effectiveModel }, `原选模型「${savedModel}」已不在提供方列表中，当前将回退使用 ${effectiveModel}。`))}</p>`
              : ""}
          </div>`
        : `<div class="pb-pref-sub">
            <span class="pill attn">${esc(tx("pb.previewStatusFallback", null, "回退调度模型"))}</span>
            <p class="pb-pref-note">${esc(fallbackDisabled
              ? tx("pb.previewFallbackDisabled", null, "小模型扩展未开启，预览时将自动回退调度模型。")
              : tx("pb.previewFallbackUnconfigured", null, "尚未配置可用小模型（需填写密钥与模型），预览时将自动回退调度模型。"))}</p>
            <a class="btn small ghost" href="#/auto/hooks/ext/small-model">${esc(tx("pb.previewGoSmallModel", null, "前往配置小模型"))}</a>
          </div>`)
      : (previewEngine === "auto"
        ? `<div class="pb-pref-sub">
            <span class="pill ${smallModelActive ? "ok" : "plain"}">${esc(smallModelActive
              ? tx("pb.previewStatusSmallReady", null, "小模型可用")
              : tx("pb.previewStatusFallback", null, "回退调度模型"))}</span>
            <p class="pb-pref-note">${esc(smallModelActive
              ? tx("pb.previewAutoReady", null, "预览将优先使用小模型加速，失败时自动回退调度模型。")
              : (fallbackDisabled
                ? tx("pb.previewAutoFallbackDisabled", null, "小模型扩展未开启，预览将自动使用调度模型。")
                : tx("pb.previewAutoFallback", null, "尚未配置可用小模型（需填写密钥与模型），预览将自动使用调度模型。")))}</p>
            ${!smallModelActive ? `<a class="btn small ghost" href="#/auto/hooks/ext/small-model">${esc(tx("pb.previewGoSmallModel", null, "前往配置小模型"))}</a>` : ""}
          </div>`
        : "");

    const loadBanner = data.load_error
      ? `<div class="card"><div class="form"><p class="ext-warn bad">${esc(data.load_error)}</p>
          <div class="form-actions">
            <button type="button" class="btn small" data-pb-import-open>${esc(tx("pb.importBtn", null, "导入 JSON"))}</button>
            <button type="button" class="btn ghost small" data-pb-reset-all>${esc(tx("pb.resetAll", null, "全部还原默认"))}</button>
          </div></div></div>`
      : "";

    const errBanner = state.error && state.data
      ? `<div class="card"><div class="form"><p class="ext-warn bad">${esc(tx("pb.loadError", { err: state.error }, "读取快捷按钮配置失败：" + state.error))}</p>
          <div class="form-actions"><button type="button" class="btn small" data-pb-retry>${esc(tx("common.retry", null, "重试"))}</button></div></div></div>`
      : "";

    return `<div class="pb-root" data-pb-root>
      ${loadBanner}${errBanner}
      <section class="card" data-pb-defaults-card>
        <div class="card-h">
          <div class="pb-h-meta">
            <span class="pb-h-title">${esc(tx("pb.defaultsTitle", null, "内置默认按钮"))}</span>
            <span class="pill plain">${esc(tx("pb.enabledCount", { on: enabledBuiltins, total: builtins.length }, `已开启 ${enabledBuiltins}/${builtins.length}`))}</span>
          </div>
          <div class="pb-h-acts">
            <button type="button" class="btn ghost small" data-pb-defaults-toggle="${defaultsEnabled ? "off" : "on"}">${esc(defaultsEnabled ? tx("pb.hideDefaults", null, "隐藏未改默认") : tx("pb.showDefaults", null, "恢复未改默认"))}</button>
            ${anyModified ? `<button type="button" class="btn ghost small" data-pb-reset-all aria-label="${esc(tx("pb.resetAll", null, "全部还原默认"))}">${ico("undo-2", "narrow-only")}<span class="narrow-hide">${esc(tx("pb.resetAll", null, "全部还原默认"))}</span></button>` : ""}
            <button type="button" class="btn ghost small" data-pb-export aria-label="${esc(tx("pb.exportBtn", null, "导出 JSON"))}">${ico("download", "narrow-only")}<span class="narrow-hide">${esc(tx("pb.exportBtn", null, "导出 JSON"))}</span></button>
            <button type="button" class="btn ghost small" data-pb-import-open aria-label="${esc(tx("pb.importBtn", null, "导入 JSON"))}">${ico("upload", "narrow-only")}<span class="narrow-hide">${esc(tx("pb.importBtn", null, "导入 JSON"))}</span></button>
          </div>
        </div>
        ${defaultsBody}
      </section>

      <section class="card" data-pb-custom-card>
        <div class="card-h">
          <div class="pb-h-meta">
            <span class="pb-h-title">${esc(tx("pb.customTitle", null, "自定义快捷按钮"))}</span>
            <span class="pill plain">${customs.length} / ${customLimit}</span>
          </div>
          <div class="pb-h-acts">
            ${anyCustomOff ? `<button type="button" class="btn ghost small" data-pb-batch-custom="on">${esc(tx("pb.batchEnableCustom", null, "全部启用"))}</button>` : ""}
            ${anyCustomOn ? `<button type="button" class="btn ghost small" data-pb-batch-custom="off">${esc(tx("pb.batchPauseCustom", null, "全部暂停"))}</button>` : ""}
            <button type="button" class="btn ghost small" data-pb-describe-open${customs.length >= customLimit ? " disabled" : ""}>${esc(tx("pb.describeBtn", null, "按描述生成"))}</button>
            <button type="button" class="btn primary small" data-pb-new${customs.length >= customLimit ? " disabled" : ""}>${ico("plus")}<span>${esc(tx("pb.newBtn", null, "新增按钮"))}</span></button>
          </div>
        </div>
        ${customBody}
      </section>

      <section class="card" data-pb-starters-card>
        <details class="pb-starters-fold" data-pb-starters-fold${state.startersOpen ? " open" : ""}>
          <summary class="card-h">
            <div class="pb-h-meta">
              <span class="pb-h-title">${esc(tx("pb.startersTitle", null, "进阶场景模板库"))}</span>
              <span class="pill plain">${esc(tx("pb.itemCount", { n: starters.length }, `${starters.length} 项`))}</span>
            </div>
            ${ico("chevron-down", "pb-fold-chev")}
          </summary>
          ${startersBody}
        </details>
      </section>

      <section class="card" data-pb-prefs-card>
        <div class="card-h">
          <span class="pb-h-title">${esc(tx("pb.prefsTitle", null, "预览与入口"))}</span>
        </div>
        <div class="pb-pref-row set-row set-row-has-seg">
          <div class="pb-pref-label">
            <b class="set-row-title">${esc(tx("pb.previewEngineLabel", null, "预览所用模型"))}</b>
            <small class="set-row-desc">${esc(tx("pb.previewDataHint", null, "预览仅发送当前选中或指定内容，按所选模式路由；仅在明确选择「自动优选」或「小模型扩展」时使用小模型，不可用时安全回退调度模型。"))}</small>
          </div>
          <div class="pb-pref-ctrl set-row-ctrl">
            <div class="seg" role="group" aria-label="${esc(tx("pb.previewEngineLabel", null, "预览所用模型"))}">
              <button type="button" class="${previewEngine === "" ? "on" : ""}" data-pb-engine="">${esc(tx("pb.previewEngineRouter", null, "跟随调度模型"))}</button>
              <button type="button" class="${previewEngine === "auto" ? "on" : ""}" data-pb-engine="auto">${esc(tx("pb.previewEngineAuto", null, "自动优选"))}</button>
              <button type="button" class="${previewEngine === "small-model" ? "on" : ""}" data-pb-engine="small-model">${esc(tx("pb.previewEngineSmall", null, "小模型扩展"))}</button>
            </div>
          </div>
        </div>
        ${smallModelDetail}
        <div class="pb-pref-row set-row set-row-wrap">
          <div class="pb-pref-label">
            <b class="set-row-title">${esc(tx("pb.quickEntriesLabel", null, "快捷入口"))}</b>
          </div>
          <div class="pb-pref-ctrl set-row-ctrl">
            <button type="button" class="btn ghost small" data-pb-open-finder>${esc(tx("pb.openFinderBtn", null, "快捷按钮面板"))}<kbd class="pb-kbd">Ctrl+.</kbd></button>
            <button type="button" class="btn ghost small" data-pb-open-library>${esc(tx("pb.openLibraryBtn", null, "常用提示词库"))}<kbd class="pb-kbd">:</kbd></button>
          </div>
        </div>
      </section>
    </div>`;
  }

  function extractFieldNames(prompt) {
    const names = [];
    const seen = new Set();
    const re = /\{\{\?([^\r\n{}]+?)\}\}/g;
    let m;
    while ((m = re.exec(String(prompt || ""))) !== null) {
      const name = m[1].trim();
      if (name && !seen.has(name)) {
        seen.add(name);
        names.push(name);
      }
    }
    return names;
  }

  function makeDraft(item) {
    const src = item || {};
    const m = src.mounts || {};
    const dock = !item ? "top" : (["none", "top", "tools", "left", "right", "finder"].includes(m.dock) ? m.dock : "none");
    const inbox = m.inbox === "reply" ? "ai" : (m.inbox || "");
    const rawLabel = src.label || "";
    const rawPrompt = src.prompt || "";
    const rawSingle = src.prompt_single || "";
    const rawFields = Array.isArray(src.fields) ? src.fields.map((f) => ({ ...f, options: Array.isArray(f.options) ? [...f.options] : [] })) : [];
    const shownLabel = item && isEn() ? displayLabel(item) : rawLabel;
    const shownPrompt = item && isEn() ? displayPromptText(item, "super") : rawPrompt;
    const shownSingle = item && isEn() && rawSingle ? displayPromptText(item, "pane") : rawSingle;
    const localizedFields = item && isEn() ? (window.duomuPromptButtons?.displayFields?.(item) || rawFields) : rawFields;
    const shownFields = Array.isArray(localizedFields)
      ? localizedFields.map((f) => ({ ...f, options: Array.isArray(f.options) ? [...f.options] : [] }))
      : [];
    const enOrig = item && isEn() ? {
      label: shownLabel !== rawLabel ? { raw: rawLabel, shown: shownLabel } : null,
      prompt: shownPrompt !== rawPrompt ? { raw: rawPrompt, shown: shownPrompt } : null,
      prompt_single: shownSingle !== rawSingle ? { raw: rawSingle, shown: shownSingle } : null,
      fields: shownPrompt !== rawPrompt ? { raw: rawFields, shown: shownFields } : null,
    } : null;
    return {
      id: src.id || "",
      builtin_id: src.builtin_id || "",
      starter_id: src.starter_id || "",
      builtin: !!src.builtin,
      modified: !!src.modified,
      enabled: src.enabled !== false,
      rank: src.rank || 0,
      label: shownLabel,
      label_en: src.label_en || "",
      show_label: !!src.show_label,
      prompt: shownPrompt,
      prompt_single: shownSingle,
      icon: src.icon || "sparkles",
      tone: src.tone || "analysis",
      mode: src.mode || "draft",
      input_source: src.input_source || "",
      inbox_mode: src.inbox_mode || "",
      confirm_target: src.confirm_target || "",
      mounts: {
        dock,
        session_scope: m.session_scope || "",
        message: !!m.message,
        selection: !!m.selection,
        selection_in: Array.isArray(m.selection_in) && m.selection_in.length ? [...m.selection_in] : ["chat", "doc", "file"],
        code: !!m.code,
        inbox,
      },
      when: src.when || "",
      match: src.match || "",
      follow: src.follow || "",
      fields: shownFields,
      ...(item ? { _enOrig: enOrig } : {}),
    };
  }

  function canonicalFields(list) {
    return (Array.isArray(list) ? list : []).map((f) => {
      const type = f?.type === "textarea" || f?.type === "select" ? f.type : "text";
      const options = type === "select" && Array.isArray(f?.options)
        ? f.options.map((o) => String(o || "").trim()).filter(Boolean)
        : [];
      const defRaw = String(f?.default || "").trim();
      const def = type === "select"
        ? (options.includes(defRaw) ? defRaw : (options[0] || ""))
        : defRaw;
      return {
        name: String(f?.name || "").trim(),
        type,
        options,
        default: def,
        optional: !!f?.optional,
      };
    });
  }

  function buildSavePayload(cur) {
    const payload = { ...cur, mounts: { ...(cur.mounts || {}) }, fields: Array.isArray(cur.fields) ? cur.fields.map((f) => ({ ...f, options: Array.isArray(f.options) ? [...f.options] : [] })) : [] };
    const orig = cur._enOrig;
    delete payload._enOrig;
    if (!orig) return payload;
    if (orig.label) {
      if (String(payload.label || "").trim() === String(orig.label.shown || "").trim()) {
        payload.label = orig.label.raw;
      } else {
        payload.label_en = String(payload.label || "").trim();
      }
    }
    if (orig.prompt && String(payload.prompt || "").trim() === String(orig.prompt.shown || "").trim()) {
      payload.prompt = orig.prompt.raw;
      if (orig.fields) {
        const curCanon = canonicalFields(payload.fields);
        const shownCanon = canonicalFields(orig.fields.shown);
        if (JSON.stringify(curCanon) === JSON.stringify(shownCanon)) {
          payload.fields = orig.fields.raw;
        } else {
          const rawNames = extractFieldNames(orig.prompt.raw);
          const rawByName = new Map((orig.fields.raw || []).map((f) => [f.name, f]));
          if (rawNames.length && curCanon.length >= rawNames.length && rawNames.every((_, i) => curCanon[i]?.name === shownCanon[i]?.name)) {
            payload.fields = rawNames.map((rawName, i) => {
              const f = curCanon[i];
              const rawF = rawByName.get(rawName) || orig.fields.raw[i];
              const shownF = shownCanon[i];
              const mapped = { ...f, name: rawName };
              if (f.type === "select" && rawF?.type === "select" && Array.isArray(rawF.options) &&
                  JSON.stringify(f.options) === JSON.stringify(shownF.options)) {
                mapped.options = [...rawF.options];
                const idx = shownF.options.indexOf(f.default);
                if (idx >= 0 && rawF.options[idx]) mapped.default = rawF.options[idx];
              }
              return mapped;
            });
          }
        }
      }
    }
    if (orig.prompt_single && String(payload.prompt_single || "").trim() === String(orig.prompt_single.shown || "").trim()) {
      payload.prompt_single = orig.prompt_single.raw;
    }
    return payload;
  }

  function renderEditorHTML(draft, errText, knownTokens = []) {
    const isEdit = !!(draft.id || draft.builtin);
    const title = isEdit ? tx("pb.editorEditTitle", null, "编辑快捷按钮") : tx("pb.editorNewTitle", null, "新增快捷按钮");
    const fieldNames = extractFieldNames(draft.prompt);
    const specMap = new Map((draft.fields || []).map((f) => [f.name, f]));
    const paramsHTML = fieldNames.length ? `<div class="pb-field">
      <label>${esc(tx("pb.fieldParamsTitle", null, "填空参数配置"))}</label>
      <div class="pb-params-list">${fieldNames.map((fname, idx) => {
        const spec = specMap.get(fname) || { name: fname, type: "text", options: [], default: "", optional: false };
        const opts = Array.isArray(spec.options) ? spec.options.filter(Boolean) : [];
        const isSelect = spec.type === "select";
        const defChoice = isSelect && opts.includes(spec.default) ? spec.default : (opts[0] || "");
        return `<div class="pb-param-row${isSelect ? " has-def-select" : ""}" data-pb-param="${esc(fname)}">
          <span class="pb-param-name">${esc(fname)}</span>
          <select data-pb-param-type="${idx}">
            <option value="text"${spec.type !== "textarea" && !isSelect ? " selected" : ""}>${esc(tx("pb.paramTypeText", null, "单行文本"))}</option>
            <option value="textarea"${spec.type === "textarea" ? " selected" : ""}>${esc(tx("pb.paramTypeTextarea", null, "多行文本"))}</option>
            <option value="select"${isSelect ? " selected" : ""}>${esc(tx("pb.paramTypeSelect", null, "下拉选项"))}</option>
          </select>
          ${isSelect
            ? `<input type="text" data-pb-param-opts="${idx}" value="${esc(opts.join(", "))}" placeholder="${esc(tx("pb.paramOptionsPh", null, "选项用逗号分隔，如：自然简洁,正式礼貌"))}">
               <select data-pb-param-def="${idx}" aria-label="${esc(tx("pb.paramDefaultOpt", null, "默认选项"))}">
                 ${opts.length ? opts.map((o) => `<option value="${esc(o)}"${o === defChoice ? " selected" : ""}>${esc(o)}</option>`).join("") : `<option value="">${esc(tx("pb.paramDefaultOpt", null, "默认选项"))}</option>`}
               </select>`
            : `<input type="text" data-pb-param-def="${idx}" value="${esc(spec.default || "")}" placeholder="${esc(tx("pb.paramDefaultPh", null, "默认值（选填）"))}">`}
          <label class="pb-check-row"><input type="checkbox" data-pb-param-opt="${idx}"${spec.optional ? " checked" : ""}><span>${esc(tx("pb.paramOptional", null, "选填"))}</span></label>
        </div>`;
      }).join("")}</div>
    </div>` : "";

    const selIn = new Set(draft.mounts.selection_in || []);
    const dockIsComposer = isComposerDock(draft.mounts.dock);
    const hasCtxMount = draft.mounts.message || draft.mounts.selection || draft.mounts.code || !!draft.mounts.inbox;
    const needInputSource = draft.mode === "preview" && dockIsComposer && !hasCtxMount;
    const sendForbidden = draft.mounts.selection || !!draft.mounts.inbox;
    const liveWarn = window.duomuPromptButtons?.validateButton?.(draft) || "";

    return `<div class="sheet-handle" aria-hidden="true"></div>
      <header class="sheet-head">
        <h3>${esc(title)}</h3>
        <button type="button" class="icon-btn" data-pb-ed-close aria-label="${esc(tx("common.close", null, "关闭"))}" title="${esc(tx("common.close", null, "关闭"))}">${ico("x")}</button>
      </header>
      <div class="sheet-body pb-editor-body">
        <div class="pb-grid-2">
          <div class="pb-field">
            <label for="pb-ed-label">${esc(tx("pb.fieldName", null, "按钮名称"))}</label>
            <input id="pb-ed-label" type="text" maxlength="60" data-pb-ed-field="label" value="${esc(draft.label)}" placeholder="${esc(tx("pb.fieldNamePh", null, "例如：总结周报、查 SQL 风险"))}">
          </div>
          <div class="pb-field">
            <label>${esc(tx("pb.fieldMode", null, "点击动作"))}</label>
            <div class="seg" role="group">
              <button type="button" class="${draft.mode === "preview" ? "on" : ""}" data-pb-ed-mode="preview">${esc(tx("pb.modePreview", null, "独立预览"))}</button>
              <button type="button" class="${draft.mode === "draft" ? "on" : ""}" data-pb-ed-mode="draft">${esc(tx("pb.modeDraft", null, "写入草稿"))}</button>
              <button type="button" class="${draft.mode === "fill" ? "on" : ""}" data-pb-ed-mode="fill">${esc(tx("pb.modeFill", null, "填空草稿"))}</button>
              <button type="button" class="${draft.mode === "send" ? "on" : ""}" data-pb-ed-mode="send"${sendForbidden ? " disabled" : ""}>${esc(tx("pb.modeSend", null, "直接发送"))}</button>
            </div>
          </div>
        </div>

        <div class="pb-field">
          <label>${esc(tx("pb.fieldTone", null, "莫兰迪语义色"))}</label>
          <div class="pb-tone-row">${TONES.map((t) => `<button type="button" class="pb-tone-btn${draft.tone === t.id ? " on" : ""}" data-prompt-tone="${t.id}" data-pb-ed-tone="${t.id}"><span class="pb-tone-dot"></span><span>${esc(tx(t.key, null, t.zh))}</span></button>`).join("")}</div>
        </div>

        <div class="pb-field">
          <label>${esc(tx("pb.fieldIcon", null, "图标"))}</label>
          <div class="pb-icon-grid" data-prompt-tone="${esc(draft.tone)}">${ICON_CHOICES.map((name) => `<button type="button" class="pb-icon-opt${draft.icon === name ? " on" : ""}" data-pb-ed-icon="${name}" title="${name}" aria-label="${name}" aria-pressed="${draft.icon === name}">${ico(name)}</button>`).join("")}</div>
        </div>

        <div class="pb-field">
          <div class="pb-field-head">
            <label for="pb-ed-prompt">${esc(tx("pb.fieldPrompt", null, "提示词内容"))}</label>
            <button type="button" class="btn ghost small" data-pb-ed-insert-field>${esc(tx("pb.insertField", null, "＋ 插入填空"))}</button>
          </div>
          <textarea id="pb-ed-prompt" rows="6" maxlength="4000" data-pb-ed-field="prompt" placeholder="${esc(tx("pb.fieldPromptPh", null, "写下点击按钮后发送或预览的提示词，可用 {{?字段名}} 插入填空"))}">${esc(draft.prompt)}</textarea>
        </div>

        ${draft.builtin_id === "summary" ? `<div class="pb-field">
          <label for="pb-ed-prompt-single">${esc(tx("pb.fieldPromptSingle", null, "单会话提示词（Agent / 外部 / 单话题）"))}</label>
          <textarea id="pb-ed-prompt-single" rows="5" maxlength="4000" data-pb-ed-field="prompt_single">${esc(draft.prompt_single)}</textarea>
        </div>` : ""}

        ${paramsHTML}

        <div class="pb-field">
          <label>${esc(tx("pb.fieldMounts", null, "挂载位置"))}</label>
          <div class="pb-mounts-box">
            <div class="pb-grid-2">
              <div class="pb-field">
                <label for="pb-ed-dock">${esc(tx("pb.dockLabel", null, "输入框停靠位"))}</label>
                <select id="pb-ed-dock" data-pb-ed-dock>
                  <option value="none"${draft.mounts.dock === "none" ? " selected" : ""}>${esc(tx("pb.dockNone", null, "不挂输入框"))}</option>
                  <option value="top"${draft.mounts.dock === "top" ? " selected" : ""}>${esc(tx("pb.dockTop", null, "输入框顶栏"))}</option>
                  <option value="tools"${draft.mounts.dock === "tools" ? " selected" : ""}>${esc(tx("pb.dockTools", null, "输入框工具栏"))}</option>
                  <option value="left"${draft.mounts.dock === "left" ? " selected" : ""}>${esc(tx("pb.dockLeft", null, "输入框左侧"))}</option>
                  <option value="right"${draft.mounts.dock === "right" ? " selected" : ""}>${esc(tx("pb.dockRight", null, "输入框右侧"))}</option>
                  <option value="finder"${draft.mounts.dock === "finder" ? " selected" : ""}>${esc(tx("pb.dockFinder", null, "仅快捷面板 (Ctrl+.)"))}</option>
                </select>
              </div>
              ${dockIsComposer ? `<div class="pb-field">
                <label for="pb-ed-scope">${esc(tx("pb.scopeLabel", null, "会话范围"))}</label>
                <select id="pb-ed-scope" data-pb-ed-scope>
                  <option value=""${!draft.mounts.session_scope ? " selected" : ""}>${esc(tx("pb.scopeAll", null, "全部会话"))}</option>
                  <option value="main"${draft.mounts.session_scope === "main" ? " selected" : ""}>${esc(tx("pb.scopeMain", null, "仅主会话"))}</option>
                  <option value="single"${draft.mounts.session_scope === "single" ? " selected" : ""}>${esc(tx("pb.scopeSingle", null, "仅单会话（Agent / 外部 / 话题）"))}</option>
                  <option value="dev"${draft.mounts.session_scope === "dev" ? " selected" : ""}>${esc(tx("pb.scopeDev", null, "仅开发会话（Agent / 本地代码会话）"))}</option>
                  <option value="aside"${draft.mounts.session_scope === "aside" ? " selected" : ""}>${esc(tx("pb.scopeAside", null, "仅侧边聊天"))}</option>
                </select>
              </div>` : ""}
            </div>
            ${dockIsComposer ? `<div class="pb-check-row">
              <label><input type="checkbox" data-pb-ed-show-label${draft.show_label ? " checked" : ""}><span>${esc(tx("pb.showLabelOpt", null, "按钮旁显示名称"))}</span></label>
            </div>` : ""}
            ${needInputSource || (draft.mode === "preview" && dockIsComposer) ? `<div class="pb-field">
              <label for="pb-ed-input-source">${esc(tx("pb.inputSourceLabel", null, "预览输入来源"))}</label>
              <select id="pb-ed-input-source" data-pb-ed-input-source>
                <option value=""${!draft.input_source ? " selected" : ""}>${esc(tx("pb.inputSourceNone", null, "请选择来源"))}</option>
                <option value="draft"${draft.input_source === "draft" ? " selected" : ""}>${esc(tx("pb.inputSourceDraft", null, "当前输入框草稿"))}</option>
                <option value="latest"${draft.input_source === "latest" ? " selected" : ""}>${esc(tx("pb.inputSourceLatest", null, "当前会话最新回复"))}</option>
              </select>
            </div>` : ""}
            <div class="pb-check-row">
              <label><input type="checkbox" data-pb-ed-mount="message"${draft.mounts.message ? " checked" : ""}><span>${esc(tx("pb.mountMsgOpt", null, "AI 消息底栏"))}</span></label>
            </div>
            <div class="pb-check-row">
              <label><input type="checkbox" data-pb-ed-mount="selection"${draft.mounts.selection ? " checked" : ""}><span>${esc(tx("pb.mountSelOpt", null, "划词浮条"))}</span></label>
            </div>
            ${draft.mounts.selection ? `<div class="pb-sub-opts">
              ${[["chat", "pb.selChat", "对话"], ["doc", "pb.selDoc", "文档"], ["file", "pb.selFile", "文件"], ["inbox", "pb.selInbox", "外部收件箱"]].map(([k, i18nK, zh]) =>
                `<label class="pb-check-row"><input type="checkbox" data-pb-ed-sel-in="${k}"${selIn.has(k) ? " checked" : ""}><span>${esc(tx(i18nK, null, zh))}</span></label>`).join("")}
            </div>` : ""}
            <div class="pb-check-row">
              <label><input type="checkbox" data-pb-ed-mount="code"${draft.mounts.code ? " checked" : ""}><span>${esc(tx("pb.mountCodeOpt", null, "代码块顶栏"))}</span></label>
            </div>
            <div class="pb-grid-2">
              <div class="pb-field">
                <label for="pb-ed-inbox">${esc(tx("pb.mountInboxOpt", null, "外部收件箱挂载"))}</label>
                <select id="pb-ed-inbox" data-pb-ed-inbox>
                  <option value=""${!draft.mounts.inbox ? " selected" : ""}>${esc(tx("pb.inboxNone", null, "不挂载"))}</option>
                  <option value="ai"${draft.mounts.inbox === "ai" ? " selected" : ""}>${esc(tx("pb.inboxAi", null, "飞书 / 微信「AI 帮回」芯片"))}</option>
                  <option value="duomu"${draft.mounts.inbox === "duomu" ? " selected" : ""}>${esc(tx("pb.inboxDuomu", null, "飞书 / 微信「发给 Duomu」芯片"))}</option>
                  <option value="github"${draft.mounts.inbox === "github" ? " selected" : ""}>${esc(tx("pb.inboxGithub", null, "GitHub「发给 Duomu」"))}</option>
                </select>
              </div>
              <div class="pb-field">
                <label for="pb-ed-when">${esc(tx("pb.fieldWhen", null, "显示时机"))}</label>
                <select id="pb-ed-when" data-pb-ed-when>
                  <option value=""${!draft.when ? " selected" : ""}>${esc(tx("pb.whenAlways", null, "始终显示"))}</option>
                  <option value="error"${draft.when === "error" ? " selected" : ""}>${esc(tx("pb.whenErrorOpt", null, "仅出错态显示"))}</option>
                  <option value="working"${draft.when === "working" ? " selected" : ""}>${esc(tx("pb.whenWorkingOpt", null, "仅运行中显示"))}</option>
                  <option value="done"${draft.when === "done" ? " selected" : ""}>${esc(tx("pb.whenDoneOpt", null, "仅完成后显示"))}</option>
                  <option value="hook"${draft.when === "hook" ? " selected" : ""}>${esc(tx("pb.whenHookOpt", null, "匹配结果标记时显示"))}</option>
                </select>
              </div>
            </div>
            ${draft.mounts.inbox === "ai" || draft.mounts.inbox === "duomu" ? `<div class="pb-field">
              <label for="pb-ed-inbox-mode">${esc(tx("pb.inboxModeLabel", null, "收件箱点击动作"))}</label>
              <select id="pb-ed-inbox-mode" data-pb-ed-inbox-mode>
                <option value=""${!draft.inbox_mode ? " selected" : ""}>${esc(tx("pb.inboxModeDefault", null, "跟随主动作"))}</option>
                <option value="draft"${draft.inbox_mode === "draft" ? " selected" : ""}>${esc(tx("pb.modeDraft", null, "写入草稿"))}</option>
                <option value="preview"${draft.inbox_mode === "preview" ? " selected" : ""}>${esc(tx("pb.modePreview", null, "独立预览"))}</option>
              </select>
            </div>` : ""}
            ${draft.when === "hook" ? `<div class="pb-field">
              <input type="text" list="pb-known-markers" data-pb-ed-field="match" value="${esc(draft.match)}" placeholder="${esc(tx("pb.fieldMatchPh", null, "匹配标记，例如 plan.ready 或 brief.ready"))}">
              <datalist id="pb-known-markers">${knownTokens.map((tok) => `<option value="${esc(tok)}">`).join("")}</datalist>
            </div>` : ""}
            <div class="pb-field">
              <label for="pb-ed-follow">${esc(tx("pb.fieldFollow", null, "输出联动标记（选填）"))}</label>
              <input id="pb-ed-follow" type="text" data-pb-ed-field="follow" value="${esc(draft.follow)}" placeholder="${esc(tx("pb.fieldFollowPh", null, "例如 plan.ready 或 custom.done，供下游按钮触发"))}">
            </div>
          </div>
        </div>
        ${errText || liveWarn ? `<p class="form-error" role="alert">${esc(errText || liveWarn)}</p>` : ""}
      </div>
      <footer class="sheet-foot pb-sheet-foot">
        <div class="pb-sheet-foot-l">
          ${draft.builtin && draft.modified ? `<button type="button" class="btn ghost small" data-pb-ed-reset>${esc(tx("pb.resetOne", null, "还原默认"))}</button>` : ""}
          ${!draft.builtin && draft.id ? `<button type="button" class="btn danger small" data-pb-ed-delete>${esc(tx("pb.deleteBtn", null, "删除"))}</button>` : ""}
        </div>
        <div class="pb-sheet-foot-r">
          <button type="button" class="btn small ghost" data-pb-ed-close>${esc(tx("common.cancel", null, "取消"))}</button>
          <button type="button" class="btn small primary" data-pb-ed-save data-sheet-save${liveWarn ? " disabled" : ""}>${esc(tx("common.save", null, "保存"))}</button>
        </div>
      </footer>`;
  }

  function createController(deps) {
    const state = {
      data: null,
      loading: false,
      error: "",
      startersOpen: false,
    };
    let hostEl = null;
    let editorDlg = null;
    let importDlg = null;
    let describeDlg = null;
    let draft = null;
    let editorErr = "";
    let describedItem = null;
    let draggedId = "";

    function applyData(res, fromShared = false) {
      if (!res || !Array.isArray(res.items)) return;
      if (state.data && typeof state.data.revision === "number" && typeof res.revision === "number" && res.revision < state.data.revision) {
        return; // Reject stale revision
      }
      state.data = res;
      state.error = "";
      if (!fromShared) deps.onConfig?.(res);
      draw();
    }

    function syncFromShared(cfg, err = "") {
      if (cfg) {
        applyData(cfg, true);
      } else if (err) {
        state.error = err;
        draw();
      }
    }

    function draw() {
      if (!hostEl || !hostEl.isConnected) return;
      const html = renderPanel(state);
      if (hostEl._pbHtml === html) return;
      const restore = globalThis.duomuViewState?.captureViewState(hostEl, {
        focusAttrs: ["data-pb-toggle", "data-pb-edit", "data-pb-engine", "data-pb-pref", "data-pb-add-starter"],
      });
      hostEl._pbHtml = html;
      hostEl.innerHTML = html;
      restore?.();
    }

    async function refresh(force = false) {
      if (state.loading) return;
      if (state.data && !force) {
        draw();
        return;
      }
      state.loading = true;
      try {
        const res = await deps.api("/api/prompt-buttons");
        applyData(res);
      } catch (err) {
        state.error = err.message || String(err);
        draw();
      } finally {
        state.loading = false;
      }
    }

    async function mutate(payload, btn = null) {
      if (btn) deps.busy?.(btn, true);
      try {
        const body = state.data?.revision != null ? { expected_revision: state.data.revision, ...payload } : payload;
        const res = await deps.api("/api/prompt-buttons", { body });
        applyData(res);
        return res;
      } catch (err) {
        if (err.status === 409) {
          if (err.data?.view) applyData(err.data.view);
          else await refresh(true);
        }
        throw err;
      } finally {
        if (btn) deps.busy?.(btn, false);
      }
    }

    function knownFollowTokens() {
      const set = new Set(["plan.ready", "brief.ready"]);
      for (const it of (state.data?.items || [])) {
        if (it.follow) set.add(it.follow);
        if (it.match) set.add(it.match);
      }
      return [...set];
    }

    function ensureEditor() {
      if (editorDlg) return editorDlg;
      editorDlg = document.createElement("dialog");
      editorDlg.className = "sheet pb-editor-sheet";
      document.body.append(editorDlg);
      editorDlg.addEventListener("close", () => deps.untrackOverlay?.(editorDlg));
      editorDlg.addEventListener("cancel", (e) => { e.preventDefault(); editorDlg.close(); });
      editorDlg.addEventListener("input", (e) => {
        if (!draft) return;
        const f = e.target.closest("[data-pb-ed-field]");
        if (f) {
          const key = f.dataset.pbEdField;
          const prevFields = key === "prompt" ? extractFieldNames(draft.prompt).join("\0") : "";
          draft[key] = f.value;
          editorErr = "";
          if (key === "prompt" && extractFieldNames(draft.prompt).join("\0") !== prevFields) {
            syncDraftFieldsFromPrompt();
            renderEditor(true);
            return;
          }
          updateEditorValidationState();
          return;
        }
        const optsInput = e.target.closest("[data-pb-param-opts]");
        if (optsInput) {
          const idx = optsInput.dataset.pbParamOpts;
          syncParamsFromDOM();
          const defSel = editorDlg.querySelector(`[data-pb-param-def="${idx}"]`);
          const spec = draft.fields[Number(idx)];
          if (defSel && spec) {
            const opts = spec.options || [];
            const chosen = opts.includes(spec.default) ? spec.default : (opts[0] || "");
            spec.default = chosen;
            defSel.innerHTML = opts.length
              ? opts.map((o) => `<option value="${esc(o)}"${o === chosen ? " selected" : ""}>${esc(o)}</option>`).join("")
              : `<option value="">${esc(tx("pb.paramDefaultOpt", null, "默认选项"))}</option>`;
            defSel.dispatchEvent(new Event("change", { bubbles: true }));
          }
          updateEditorValidationState();
          return;
        }
        syncParamsFromDOM();
        updateEditorValidationState();
      });
      editorDlg.addEventListener("change", (e) => {
        if (!draft) return;
        const dockSel = e.target.closest("[data-pb-ed-dock]");
        if (dockSel) {
          draft.mounts.dock = dockSel.value;
          if (!isComposerDock(draft.mounts.dock)) draft.show_label = false;
          renderEditor();
          return;
        }
        const showLab = e.target.closest("[data-pb-ed-show-label]");
        if (showLab) { draft.show_label = !!showLab.checked; return; }
        const inSrc = e.target.closest("[data-pb-ed-input-source]");
        if (inSrc) { draft.input_source = inSrc.value; renderEditor(); return; }
        const inboxMode = e.target.closest("[data-pb-ed-inbox-mode]");
        if (inboxMode) { draft.inbox_mode = inboxMode.value; return; }
        const m = e.target.closest("[data-pb-ed-mount]");
        if (m) {
          draft.mounts[m.dataset.pbEdMount] = m.checked;
          if (draft.mode === "send" && (draft.mounts.selection || draft.mounts.inbox)) draft.mode = "draft";
          renderEditor();
          return;
        }
        const sel = e.target.closest("[data-pb-ed-sel-in]");
        if (sel) {
          const set = new Set(draft.mounts.selection_in || []);
          if (sel.checked) set.add(sel.dataset.pbEdSelIn);
          else set.delete(sel.dataset.pbEdSelIn);
          draft.mounts.selection_in = [...set];
          return;
        }
        const scope = e.target.closest("[data-pb-ed-scope]");
        if (scope) { draft.mounts.session_scope = scope.value; return; }
        const inbox = e.target.closest("[data-pb-ed-inbox]");
        if (inbox) {
          draft.mounts.inbox = inbox.value;
          if (draft.mode === "send" && draft.mounts.inbox) draft.mode = "draft";
          renderEditor();
          return;
        }
        const when = e.target.closest("[data-pb-ed-when]");
        if (when) { draft.when = when.value; renderEditor(); return; }
        if (e.target.closest("[data-pb-param-type]")) {
          syncParamsFromDOM();
          renderEditor();
          return;
        }
        syncParamsFromDOM();
        updateEditorValidationState();
      });
      editorDlg.addEventListener("click", async (e) => {
        if (e.target === editorDlg) return editorDlg.close();
        const btn = e.target.closest("button");
        if (!btn || !draft) return;
        if (btn.hasAttribute("data-pb-ed-close")) return editorDlg.close();
        if (btn.dataset.pbEdMode) {
          draft.mode = btn.dataset.pbEdMode;
          if (draft.mode === "preview" && isComposerDock(draft.mounts.dock) && !draft.mounts.message && !draft.mounts.selection && !draft.mounts.code && !draft.mounts.inbox && !draft.input_source) {
            draft.input_source = "draft";
          }
          renderEditor();
          return;
        }
        if (btn.dataset.pbEdTone) { draft.tone = btn.dataset.pbEdTone; renderEditor(); return; }
        if (btn.dataset.pbEdIcon) { draft.icon = btn.dataset.pbEdIcon; renderEditor(); return; }
        if (btn.hasAttribute("data-pb-ed-insert-field")) {
          const ta = editorDlg.querySelector("#pb-ed-prompt");
          if (!ta) return;
          const existing = new Set(extractFieldNames(ta.value));
          const base = isEn() ? "field" : "字段";
          let name = base, n = 2;
          while (existing.has(name)) name = `${base}${n++}`;
          const start = ta.selectionStart ?? ta.value.length;
          const end = ta.selectionEnd ?? start;
          ta.setRangeText(`{{?${name}}}`, start, end, "end");
          draft.prompt = ta.value;
          syncDraftFieldsFromPrompt();
          renderEditor();
          editorDlg.querySelector("#pb-ed-prompt")?.focus();
          return;
        }
        if (btn.hasAttribute("data-pb-ed-reset") && draft.builtin_id) {
          try {
            await mutate({ action: "reset", id: draft.builtin_id }, btn);
            editorDlg.close();
            deps.toast(tx("pb.resetDone", null, "已还原为默认配置"));
          } catch (err) {
            editorErr = err.message;
            renderEditor();
          }
          return;
        }
        if (btn.hasAttribute("data-pb-ed-delete") && draft.id && !draft.builtin) {
          const ok = await deps.ask({
            title: tx("pb.deleteTitle", { name: draft.label || draft.id }, `删除快捷按钮「${draft.label || draft.id}」？`),
            text: tx("pb.deleteText", null, "删除后将从各挂载位置移除，无法撤销。"),
            ok: tx("pb.deleteBtn", null, "删除"),
            warn: true,
          });
          if (!ok) return;
          try {
            await mutate({ action: "delete", id: draft.id }, btn);
            editorDlg.close();
            deps.toast(tx("pb.deleted", null, "已删除快捷按钮"));
          } catch (err) {
            editorErr = err.message;
            renderEditor();
          }
          return;
        }
        if (btn.hasAttribute("data-pb-ed-save")) {
          syncParamsFromDOM();
          const warn = window.duomuPromptButtons?.validateButton?.(draft) || "";
          if (warn) {
            editorErr = warn;
            renderEditor();
            return;
          }
          try {
            await mutate({ action: "save", item: buildSavePayload(draft) }, btn);
            editorDlg.close();
            deps.toast(tx("pb.saved", null, "已保存快捷按钮"));
          } catch (err) {
            editorErr = err.message;
            renderEditor();
          }
        }
      });
      return editorDlg;
    }

    function updateEditorValidationState() {
      if (!editorDlg || !draft) return;
      const warn = window.duomuPromptButtons?.validateButton?.(draft) || "";
      const saveBtn = editorDlg.querySelector("[data-pb-ed-save]");
      if (saveBtn) saveBtn.disabled = !!warn;
      let errNode = editorDlg.querySelector(".pb-editor-body .form-error");
      const msg = editorErr || warn;
      if (msg) {
        if (!errNode) {
          errNode = document.createElement("p");
          errNode.className = "form-error";
          errNode.setAttribute("role", "alert");
          editorDlg.querySelector(".pb-editor-body")?.append(errNode);
        }
        errNode.textContent = msg;
      } else if (errNode) {
        errNode.remove();
      }
    }

    function syncDraftFieldsFromPrompt() {
      if (!draft) return;
      const names = extractFieldNames(draft.prompt);
      const byName = new Map((draft.fields || []).map((f) => [f.name, f]));
      draft.fields = names.map((name) => byName.get(name) || { name, type: "text", options: [], default: "", optional: false });
    }

    function syncParamsFromDOM() {
      if (!editorDlg || !draft) return;
      const rows = [...editorDlg.querySelectorAll("[data-pb-param]")];
      draft.fields = rows.map((row, idx) => {
        const name = row.dataset.pbParam;
        const type = row.querySelector(`[data-pb-param-type="${idx}"]`)?.value || "text";
        const optsRaw = row.querySelector(`[data-pb-param-opts="${idx}"]`)?.value || "";
        const defVal = row.querySelector(`[data-pb-param-def="${idx}"]`)?.value || "";
        const optional = !!row.querySelector(`[data-pb-param-opt="${idx}"]`)?.checked;
        const options = type === "select" ? optsRaw.split(/[,，]/).map((s) => s.trim()).filter(Boolean) : [];
        const resolvedDefault = type === "select"
          ? (options.includes(defVal.trim()) ? defVal.trim() : (options[0] || ""))
          : defVal.trim();
        return { name, type, options, default: resolvedDefault, optional };
      });
    }

    function renderEditor(preservePromptFocus = false) {
      if (!editorDlg || !draft) return;
      const ta = preservePromptFocus ? editorDlg.querySelector("#pb-ed-prompt") : null;
      const selStart = ta?.selectionStart;
      const selEnd = ta?.selectionEnd;
      editorDlg.innerHTML = renderEditorHTML(draft, editorErr, knownFollowTokens());
      if (preservePromptFocus && typeof selStart === "number") {
        const next = editorDlg.querySelector("#pb-ed-prompt");
        if (next) {
          next.focus({ preventScroll: true });
          try { next.setSelectionRange(selStart, selEnd); } catch {}
        }
      }
    }

    function openEditor(item) {
      const dlg = ensureEditor();
      draft = makeDraft(item);
      syncDraftFieldsFromPrompt();
      editorErr = "";
      renderEditor();
      if (!dlg.open) {
        dlg.showModal();
        deps.trackOverlay?.(dlg, null, () => dlg.close());
      }
      setTimeout(() => dlg.querySelector("#pb-ed-label")?.focus({ preventScroll: true }), 0);
    }

    // ───────────────────────────── Describe-to-configure dialog (P1-2)
    function ensureDescribeDialog() {
      if (describeDlg) return describeDlg;
      describeDlg = document.createElement("dialog");
      describeDlg.className = "sheet pb-import-sheet";
      document.body.append(describeDlg);
      describeDlg.addEventListener("close", () => deps.untrackOverlay?.(describeDlg));
      describeDlg.addEventListener("cancel", (e) => { e.preventDefault(); describeDlg.close(); });
      describeDlg.addEventListener("click", async (e) => {
        if (e.target === describeDlg) return describeDlg.close();
        const btn = e.target.closest("button");
        if (!btn) return;
        if (btn.hasAttribute("data-pb-desc-close")) return describeDlg.close();
        const errEl = describeDlg.querySelector("[data-pb-desc-err]");
        if (btn.hasAttribute("data-pb-desc-local") || btn.hasAttribute("data-pb-desc-ai")) {
          const text = (describeDlg.querySelector("[data-pb-desc-text]")?.value || "").trim();
          if (!text) {
            if (errEl) { errEl.textContent = tx("pb.describePh", null, "请先输入你想配置的快捷按钮描述"); errEl.hidden = false; }
            return;
          }
          if (errEl) errEl.hidden = true;
          deps.busy?.(btn, true);
          try {
            const res = await deps.api("/api/prompt-buttons", {
              body: { action: "suggest", description: text, use_ai: btn.hasAttribute("data-pb-desc-ai") },
            });
            describedItem = res.item || null;
            renderDescribePreview();
          } catch (err) {
            if (errEl) { errEl.textContent = err.message; errEl.hidden = false; }
          } finally {
            deps.busy?.(btn, false);
          }
          return;
        }
        if (btn.hasAttribute("data-pb-desc-edit") && describedItem) {
          const picked = describedItem;
          const carryEdits = globalThis.duomuSheetGuard?.holdSheetEdits(describeDlg);
          describeDlg.close();
          openEditor(picked);
          carryEdits?.(editorDlg);
          return;
        }
        if (btn.hasAttribute("data-pb-desc-apply") && describedItem) {
          try {
            const beforeIds = new Set((state.data?.items || []).map((x) => x.id));
            const res = await mutate({ action: "save", item: describedItem }, btn);
            const created = (res.items || []).find((x) => !x.builtin && !beforeIds.has(x.id));
            const name = describedItem.label;
            describeDlg.close();
            deps.toast(
              tx("pb.describeApplied", { name }, `已根据描述添加「${name}」`),
              "",
              created ? {
                ms: 5000,
                action: {
                  label: tx("pb.undo", null, "撤销"),
                  onClick: async () => {
                    try {
                      await mutate({ action: "delete", id: created.id });
                      deps.toast(tx("pb.undone", null, "已撤销"));
                    } catch (err) {
                      deps.toast(err.message, "attn");
                    }
                  },
                },
              } : undefined,
            );
          } catch (err) {
            if (errEl) { errEl.textContent = err.message; errEl.hidden = false; }
          }
        }
      });
      return describeDlg;
    }

    function renderDescribePreview() {
      if (!describeDlg) return;
      const box = describeDlg.querySelector("[data-pb-desc-preview]");
      const foot = describeDlg.querySelector("[data-pb-desc-apply-row]");
      if (!box || !foot) return;
      if (!describedItem) {
        box.hidden = true;
        foot.hidden = true;
        return;
      }
      const mounts = mountSummary(describedItem);
      box.innerHTML = `<div class="pb-row-top">
          <span class="pb-ico" data-prompt-tone="${esc(describedItem.tone || "analysis")}">${ico(describedItem.icon || "sparkles")}</span>
          <span class="pb-row-name">${esc(describedItem.label)}</span>
          <span class="pill plain">${esc(modePill(describedItem.mode))}</span>
          ${mounts.map((t) => `<span class="pill plain">${esc(t)}</span>`).join("")}
        </div>
        <pre>${esc(describedItem.prompt)}</pre>`;
      box.hidden = false;
      foot.hidden = false;
    }

    function openDescribe() {
      const dlg = ensureDescribeDialog();
      describedItem = null;
      dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
        <header class="sheet-head">
          <h3>${esc(tx("pb.describeTitle", null, "按描述生成快捷按钮"))}</h3>
          <button type="button" class="icon-btn" data-pb-desc-close aria-label="${esc(tx("common.close", null, "关闭"))}">${ico("x")}</button>
        </header>
        <div class="sheet-body pb-editor-body">
          <div class="pb-field">
            <textarea rows="4" maxlength="600" data-pb-desc-text placeholder="${esc(tx("pb.describePh", null, "例如：在代码块顶栏加一个预览按钮，用来检查 SQL 性能并给出索引建议…"))}"></textarea>
          </div>
          <div class="pb-h-acts">
            <button type="button" class="btn small" data-pb-desc-local>${esc(tx("pb.describeLocal", null, "本地生成"))}</button>
            <button type="button" class="btn ghost small" data-pb-desc-ai>${esc(tx("pb.describeAI", null, "AI 优化"))}</button>
          </div>
          <div class="pb-describe-preview" data-pb-desc-preview hidden></div>
          <p class="form-error" data-pb-desc-err role="alert" hidden></p>
        </div>
        <footer class="sheet-foot">
          <button type="button" class="btn small ghost" data-pb-desc-close>${esc(tx("common.cancel", null, "取消"))}</button>
          <span class="pb-h-acts" data-pb-desc-apply-row hidden>
            <button type="button" class="btn small ghost" data-pb-desc-edit>${esc(tx("pb.describeEdit", null, "打开编辑"))}</button>
            <button type="button" class="btn small primary" data-pb-desc-apply data-sheet-save>${esc(tx("pb.describeApply", null, "直接添加"))}</button>
          </span>
        </footer>`;
      if (!dlg.open) {
        dlg.showModal();
        deps.trackOverlay?.(dlg, null, () => dlg.close());
      }
      setTimeout(() => dlg.querySelector("[data-pb-desc-text]")?.focus({ preventScroll: true }), 0);
    }

    // ───────────────────────────── Strict Import Dialog (P0-1)
    function ensureImportDialog() {
      if (importDlg) return importDlg;
      importDlg = document.createElement("dialog");
      importDlg.className = "sheet pb-import-sheet";
      document.body.append(importDlg);
      importDlg.addEventListener("close", () => deps.untrackOverlay?.(importDlg));
      importDlg.addEventListener("cancel", (e) => { e.preventDefault(); importDlg.close(); });
      importDlg.addEventListener("change", (e) => {
        const fileInput = e.target.closest("[data-pb-import-file]");
        const file = fileInput?.files?.[0];
        if (!file) return;
        const reader = new FileReader();
        reader.onload = () => {
          const ta = importDlg.querySelector("[data-pb-import-text]");
          if (ta) ta.value = String(reader.result || "");
        };
        reader.readAsText(file);
      });
      importDlg.addEventListener("click", async (e) => {
        if (e.target === importDlg) return importDlg.close();
        const btn = e.target.closest("button");
        if (!btn) return;
        if (btn.hasAttribute("data-pb-import-close")) return importDlg.close();
        if (btn.hasAttribute("data-pb-import-pick")) {
          importDlg.querySelector("[data-pb-import-file]")?.click();
          return;
        }
        if (btn.hasAttribute("data-pb-import-submit")) {
          const raw = (importDlg.querySelector("[data-pb-import-text]")?.value || "").trim();
          const pauseImported = !!importDlg.querySelector("[data-pb-import-pause]")?.checked;
          const errEl = importDlg.querySelector("[data-pb-import-err]");
          let parsed;
          try {
            parsed = JSON.parse(raw);
            if (
              !parsed || typeof parsed !== "object" ||
              parsed.format !== "duomu-prompt-buttons" ||
              parsed.version !== 1 ||
              !Array.isArray(parsed.items)
            ) {
              throw new Error("bad");
            }
          } catch {
            if (errEl) { errEl.textContent = tx("pb.importInvalid", null, "JSON 格式不正确：需要有效的 duomu-prompt-buttons v1 导出文件"); errEl.hidden = false; }
            return;
          }
          if (errEl) errEl.hidden = true;
          const hasExisting = (state.data?.custom_count || 0) > 0 || (state.data?.items || []).some((x) => x.builtin && x.modified);
          if (hasExisting) {
            const ok = await deps.ask({
              title: tx("pb.importConfirmTitle", null, "确认替换当前快捷按钮配置？"),
              text: tx("pb.importConfirmText", { n: parsed.items.length }, `即将导入 ${parsed.items.length} 条配置记录，并覆盖当前已修改的默认按钮、自定义按钮与预览设置。`),
              ok: tx("pb.importSubmit", null, "确认导入"),
              warn: true,
            });
            if (!ok) return;
          }
          try {
            await mutate({ action: "import", config: parsed, pause_imported: pauseImported }, btn);
            importDlg.close();
            deps.toast(tx("pb.importDone", null, "已导入配置"));
          } catch (err) {
            if (errEl) { errEl.textContent = err.message; errEl.hidden = false; }
          }
        }
      });
      return importDlg;
    }

    function openImport() {
      const dlg = ensureImportDialog();
      dlg.innerHTML = `<div class="sheet-handle" aria-hidden="true"></div>
        <header class="sheet-head">
          <h3>${esc(tx("pb.importTitle", null, "导入快捷按钮配置"))}</h3>
          <button type="button" class="icon-btn" data-pb-import-close aria-label="${esc(tx("common.close", null, "关闭"))}">${ico("x")}</button>
        </header>
        <div class="sheet-body pb-editor-body">
          <div class="pb-field">
            <input type="file" accept="application/json,.json" data-pb-import-file hidden>
            <button type="button" class="btn small" data-pb-import-pick>${esc(tx("pb.importPickFile", null, "选择 JSON 文件"))}</button>
          </div>
          <div class="pb-field">
            <textarea rows="8" class="mono" data-pb-import-text placeholder="${esc(tx("pb.importPlaceholder", null, "粘贴导出的 JSON 配置，或点击上方选择文件…"))}"></textarea>
          </div>
          <label class="pb-check-row"><input type="checkbox" data-pb-import-pause checked><span>${esc(tx("pb.importPause", null, "导入的自定义按钮先保持暂停"))}</span></label>
          <p class="ext-warn">${esc(tx("pb.importReplaceWarn", null, "导入会替换当前全部默认按钮覆盖、自定义按钮与预览设置，且无法撤销。"))}</p>
          <p class="form-error" data-pb-import-err role="alert" hidden></p>
        </div>
        <footer class="sheet-foot">
          <button type="button" class="btn small ghost" data-pb-import-close>${esc(tx("common.cancel", null, "取消"))}</button>
          <button type="button" class="btn small primary" data-pb-import-submit data-sheet-save>${esc(tx("pb.importSubmit", null, "确认导入"))}</button>
        </footer>`;
      if (!dlg.open) {
        dlg.showModal();
        deps.trackOverlay?.(dlg, null, () => dlg.close());
      }
    }

    async function exportConfig(btn) {
      deps.busy?.(btn, true);
      try {
        const data = await deps.api("/api/prompt-buttons?export=1");
        const text = JSON.stringify(data, null, 2) + "\n";
        const blob = new Blob([text], { type: "application/json" });
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = "duomu-prompt-buttons.json";
        document.body.append(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(url), 1000);
        deps.toast(tx("pb.exported", null, "已导出快捷按钮配置"));
      } catch (err) {
        deps.toast(err.message, "attn");
      } finally {
        deps.busy?.(btn, false);
      }
    }

    function bind(el, opts = {}) {
      if (!el) return;
      const sameHost = hostEl === el;
      hostEl = el;
      if (!sameHost) delete hostEl._pbHtml;
      draw();
      if (!el._pbWired) {
        el._pbWired = true;
        el.addEventListener("toggle", (e) => {
          if (e.target.matches?.("[data-pb-starters-fold]")) state.startersOpen = !!e.target.open;
        }, true);
        // Drag-and-drop full-list reordering (P1-2)
        el.addEventListener("dragstart", (e) => {
          const row = e.target.closest(".pb-row[data-pb-item]");
          if (!row) return;
          draggedId = row.dataset.pbItem;
          row.classList.add("is-dragging");
          if (e.dataTransfer) {
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("text/plain", draggedId);
          }
        });
        el.addEventListener("dragover", (e) => {
          const row = e.target.closest(".pb-row[data-pb-item]");
          if (!row || !draggedId || row.dataset.pbItem === draggedId) return;
          e.preventDefault();
          for (const r of el.querySelectorAll(".pb-row.is-drop-target")) r.classList.remove("is-drop-target");
          row.classList.add("is-drop-target");
        });
        el.addEventListener("dragend", () => {
          draggedId = "";
          for (const r of el.querySelectorAll(".pb-row.is-dragging, .pb-row.is-drop-target")) {
            r.classList.remove("is-dragging", "is-drop-target");
          }
        });
        el.addEventListener("drop", async (e) => {
          const row = e.target.closest(".pb-row[data-pb-item]");
          const fromId = draggedId || e.dataTransfer?.getData("text/plain") || "";
          draggedId = "";
          for (const r of el.querySelectorAll(".pb-row.is-dragging, .pb-row.is-drop-target")) {
            r.classList.remove("is-dragging", "is-drop-target");
          }
          if (!row || !fromId || row.dataset.pbItem === fromId) return;
          e.preventDefault();
          const ids = (state.data?.items || []).map((x) => x.id);
          const fromIdx = ids.indexOf(fromId);
          const toIdx = ids.indexOf(row.dataset.pbItem);
          if (fromIdx < 0 || toIdx < 0) return;
          ids.splice(fromIdx, 1);
          ids.splice(toIdx, 0, fromId);
          try {
            await mutate({ action: "reorder", ids });
          } catch (err) {
            deps.toast(err.message, "attn");
          }
        });
        el.addEventListener("change", async (e) => {
          const sw = e.target.closest("[data-pb-toggle]");
          if (sw) {
            const id = sw.dataset.pbToggle;
            const next = !!sw.checked;
            const item = (state.data?.items || []).find((x) => x.id === id);
            sw.disabled = true;
            try {
              await mutate({ action: "toggle", id, enabled: next });
              deps.toast(next
                ? tx("pb.toggledOn", { name: displayLabel(item) }, `已开启「${displayLabel(item)}」`)
                : tx("pb.toggledOff", { name: displayLabel(item) }, `已停用「${displayLabel(item)}」`));
            } catch (err) {
              sw.checked = !next;
              deps.toast(err.message, "attn");
            } finally {
              sw.disabled = false;
            }
            return;
          }
          const pref = e.target.closest("[data-pb-pref]");
          if (pref) {
            const key = pref.dataset.pbPref;
            const payload = { action: "set_prefs", [key]: pref.value };
            if (key === "preview_provider_id") payload.preview_model = "";
            try {
              await mutate(payload);
              deps.toast(tx("pb.previewSaved", null, "预览设置已保存"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
          }
        });
        el.addEventListener("click", async (e) => {
          const btn = e.target.closest("button");
          if (!btn) return;
          if (btn.hasAttribute("data-pb-retry")) return void refresh(true);
          if (btn.hasAttribute("data-pb-new")) return openEditor(null);
          if (btn.hasAttribute("data-pb-describe-open")) return openDescribe();
          if (btn.hasAttribute("data-pb-export")) return void exportConfig(btn);
          if (btn.hasAttribute("data-pb-import-open")) return openImport();
          if (btn.hasAttribute("data-pb-open-finder")) return void deps.openFinder?.();
          if (btn.hasAttribute("data-pb-open-library")) return void deps.openPromptLibrary?.();
          if (btn.dataset.pbDefaultsToggle) {
            const enable = btn.dataset.pbDefaultsToggle === "on";
            try {
              await mutate({ action: "set_prefs", defaults_enabled: enable }, btn);
              deps.toast(enable
                ? tx("pb.defaultsShownToast", null, "已恢复未修改的默认按钮")
                : tx("pb.defaultsHiddenToast", null, "已隐藏未修改的默认按钮"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.dataset.pbBatchCustom) {
            const enable = btn.dataset.pbBatchCustom === "on";
            try {
              await mutate({ action: "batch_toggle", scope: "custom", enabled: enable }, btn);
              deps.toast(tx("pb.batchDone", null, "已批量更新自定义按钮"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.dataset.pbEdit) {
            const found = (state.data?.items || []).find((x) => x.id === btn.dataset.pbEdit);
            if (found) openEditor(found);
            return;
          }
          if (btn.dataset.pbResetOne) {
            try {
              await mutate({ action: "reset", id: btn.dataset.pbResetOne }, btn);
              deps.toast(tx("pb.resetDone", null, "已还原为默认配置"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.hasAttribute("data-pb-reset-all")) {
            const ok = await deps.ask({
              title: tx("pb.resetAllTitle", null, "还原全部内置默认按钮？"),
              text: tx("pb.resetAllText", null, "将恢复全部 15 个内置默认按钮的开关、提示词、图标和挂载位，不会删除你新建的自定义按钮。"),
              ok: tx("pb.resetAll", null, "全部还原默认"),
              warn: true,
            });
            if (!ok) return;
            try {
              await mutate({ action: "reset" }, btn);
              deps.toast(tx("pb.resetAllDone", null, "已还原全部内置默认按钮"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.dataset.pbDelete) {
            const item = (state.data?.items || []).find((x) => x.id === btn.dataset.pbDelete);
            const ok = await deps.ask({
              title: tx("pb.deleteTitle", { name: displayLabel(item) }, `删除快捷按钮「${displayLabel(item)}」？`),
              text: tx("pb.deleteText", null, "删除后将从各挂载位置移除，无法撤销。"),
              ok: tx("pb.deleteBtn", null, "删除"),
              warn: true,
            });
            if (!ok) return;
            try {
              await mutate({ action: "delete", id: btn.dataset.pbDelete }, btn);
              deps.toast(tx("pb.deleted", null, "已删除快捷按钮"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.dataset.pbAddStarter || btn.dataset.pbAddStarterPaused) {
            const sid = btn.dataset.pbAddStarter || btn.dataset.pbAddStarterPaused;
            const enabled = !!btn.dataset.pbAddStarter;
            const st = (state.data?.starters || []).find((x) => x.id === sid);
            try {
              await mutate({ action: "add_starter", starter_id: sid, enabled }, btn);
              const name = st?.template ? (isEn() ? (st.template.label_en || st.template.label) : st.template.label) : sid;
              deps.toast(enabled
                ? tx("pb.starterAddedToast", { name }, `已添加「${name}」到自定义快捷按钮`)
                : tx("pb.starterAddedPausedToast", { name }, `已添加「${name}」（未启用）`));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.hasAttribute("data-pb-engine")) {
            const engine = btn.dataset.pbEngine;
            const curRaw = String(state.data?.preview_engine || "").trim();
            const curNorm = curRaw === "router" ? "" : curRaw;
            if (curNorm === engine) return;
            try {
              await mutate({ action: "set_prefs", preview_engine: engine }, btn);
              deps.toast(tx("pb.previewSaved", null, "预览设置已保存"));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.dataset.pbMove && btn.dataset.pbId) {
            const dir = btn.dataset.pbMove === "up" ? -1 : 1;
            const id = btn.dataset.pbId;
            const items = state.data?.items || [];
            const target = items.find((x) => x.id === id);
            if (!target) return;
            const peerGroup = target.builtin
              ? items.filter((x) => x.builtin && groupOfBuiltin(x) === groupOfBuiltin(target))
              : items.filter((x) => !x.builtin);
            const gIdx = peerGroup.findIndex((x) => x.id === id);
            const swapIdx = gIdx + dir;
            if (gIdx < 0 || swapIdx < 0 || swapIdx >= peerGroup.length) return;
            const peerId = peerGroup[swapIdx].id;
            const ids = items.map((x) => x.id);
            const a = ids.indexOf(id), b = ids.indexOf(peerId);
            if (a < 0 || b < 0) return;
            [ids[a], ids[b]] = [ids[b], ids[a]];
            try {
              await mutate({ action: "reorder", ids }, btn);
            } catch (err) {
              deps.toast(err.message, "attn");
            }
          }
        });
      }
      if (!opts.skipFetch && (!sameHost || !state.data)) void refresh(!state.data);
    }

    return { bind, refresh, draw, openEditor, syncFromShared, state };
  }

  window.duomuPromptButtonsSettings = { TONES, ICON_CHOICES, renderPanel, createController };
})();
