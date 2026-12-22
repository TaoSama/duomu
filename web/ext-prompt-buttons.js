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
    if (isEn()) return item.label_en && !item.modified ? item.label_en : (item.label || item.label_en || item.id);
    return item.label || item.label_en || item.id;
  }

  function modePill(mode) {
    if (mode === "preview") return tx("pb.modePreview", null, "独立预览");
    if (mode === "fill") return tx("pb.modeFill", null, "填空草稿");
    if (mode === "send") return tx("pb.modeSend", null, "直接发送");
    return tx("pb.modeDraft", null, "写入草稿");
  }

  function mountSummary(item) {
    const m = item.mounts || {};
    const tags = [];
    if (m.dock === "top") {
      const scope = m.session_scope === "main" ? tx("pb.mountMain", null, "主会话")
        : m.session_scope === "single" ? tx("pb.mountSingle", null, "单会话")
        : m.session_scope === "dev" ? tx("pb.mountDev", null, "开发会话")
        : "";
      tags.push(scope ? `${tx("pb.mountDock", null, "输入框")} · ${scope}` : tx("pb.mountDock", null, "输入框"));
    }
    if (m.message) tags.push(tx("pb.mountMessage", null, "AI 消息"));
    if (m.selection) tags.push(tx("pb.mountSelection", null, "划词"));
    if (m.code) tags.push(tx("pb.mountCode", null, "代码块"));
    if (m.inbox) {
      const inboxMap = {
        reply: tx("pb.mountInbox", null, "收件箱"),
        duomu: tx("pb.mountInbox", null, "收件箱"),
        github: "GitHub",
      };
      tags.push(inboxMap[m.inbox] || tx("pb.mountInbox", null, "收件箱"));
    }
    if (item.when === "error") tags.push(tx("pb.whenError", null, "仅出错态"));
    if (item.when === "hook") tags.push(item.match ? `${tx("pb.whenHook", null, "标记触发")}:${item.match}` : tx("pb.whenHook", null, "标记触发"));
    return tags;
  }

  function groupOfBuiltin(item) {
    const m = item.mounts || {};
    if (m.dock === "top") return "composer";
    if (m.message) return "message";
    if (m.inbox) return "inbox";
    return "context";
  }

  function renderRow(item, idx, total) {
    const name = displayLabel(item);
    const snippet = String(item.prompt || "").replace(/\s+/g, " ").trim();
    const mounts = mountSummary(item);
    const orderControls = `<span class="pb-order-btns">
      <button type="button" class="pb-order-btn" data-pb-move="up" data-pb-id="${esc(item.id)}" ${idx === 0 ? "disabled" : ""} aria-label="${esc(tx("pb.moveUp", null, "上移"))}" title="${esc(tx("pb.moveUp", null, "上移"))}">${ico("chevron-up")}</button>
      <button type="button" class="pb-order-btn" data-pb-move="down" data-pb-id="${esc(item.id)}" ${idx >= total - 1 ? "disabled" : ""} aria-label="${esc(tx("pb.moveDown", null, "下移"))}" title="${esc(tx("pb.moveDown", null, "下移"))}">${ico("chevron-down")}</button>
    </span>`;
    return `<div class="pb-row${item.enabled ? "" : " is-off"}" data-pb-item="${esc(item.id)}">
      <span class="pb-ico" data-prompt-tone="${esc(item.tone || "analysis")}">${ico(item.icon || "sparkles")}</span>
      <div class="pb-row-main">
        <div class="pb-row-top">
          <span class="pb-row-name">${esc(name)}</span>
          <span class="pill plain">${esc(modePill(item.mode))}</span>
          ${mounts.map((t) => `<span class="pill plain">${esc(t)}</span>`).join("")}
          ${item.builtin && item.modified ? `<span class="pill info">${esc(tx("pb.modified", null, "已修改"))}</span>` : ""}
        </div>
        <div class="pb-row-snippet" title="${esc(item.prompt || "")}">${esc(snippet)}</div>
      </div>
      <div class="pb-row-acts">
        ${orderControls}
        ${item.builtin && item.modified ? `<button type="button" class="btn ghost small" data-pb-reset-one="${esc(item.id)}">${esc(tx("pb.resetOne", null, "还原默认"))}</button>` : ""}
        <button type="button" class="btn ghost small" data-pb-edit="${esc(item.id)}">${esc(tx("pb.editBtn", null, "编辑"))}</button>
        ${!item.builtin ? `<button type="button" class="btn ghost small danger" data-pb-delete="${esc(item.id)}">${esc(tx("pb.deleteBtn", null, "删除"))}</button>` : ""}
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
    const anyModified = builtins.some((it) => it.modified || !it.enabled);
    const customLimit = data.custom_limit || 32;

    const groups = [
      { id: "composer", title: tx("pb.groupComposer", null, "输入框顶栏"), list: [] },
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
        return `<div class="pb-row" data-pb-starter="${esc(st.id)}">
          <span class="pb-ico" data-prompt-tone="${esc(tpl.tone || "analysis")}">${ico(tpl.icon || "sparkles")}</span>
          <div class="pb-row-main">
            <div class="pb-row-top">
              <span class="pb-row-name">${esc(name)}</span>
              <span class="pill plain">${esc(modePill(tpl.mode))}</span>
              ${mounts.map((t) => `<span class="pill plain">${esc(t)}</span>`).join("")}
            </div>
            <div class="pb-row-snippet" title="${esc(tpl.prompt || "")}">${esc(summary)}</div>
          </div>
          <div class="pb-row-acts">
            ${st.added
              ? `<span class="pill ok">${esc(tx("pb.starterAdded", null, "已添加"))}</span>`
              : `<button type="button" class="btn small" data-pb-add-starter="${esc(st.id)}"${customs.length >= customLimit ? " disabled" : ""}>${esc(tx("pb.starterAdd", null, "添加"))}</button>`}
          </div>
        </div>`;
      }).join("")}</div>
    </div>`).join("");

    const previewEngine = data.preview_engine === "small-model" ? "small-model" : "";
    const ps = data.preview_status || { small_model_enabled: false, providers: [] };
    const readyProviders = (ps.providers || []).filter((p) => p.has_api_key);
    const chosenProvider = readyProviders.find((p) => p.id === data.preview_provider_id) || null;
    const modelOptions = chosenProvider?.models || [];

    const smallModelDetail = previewEngine === "small-model"
      ? (ps.small_model_enabled && readyProviders.length
        ? `<div class="pb-pref-sub">
            <label><span>${esc(tx("pb.previewProviderLabel", null, "指定提供方"))}</span>
              <select data-pb-pref="preview_provider_id">
                <option value="">${esc(tx("pb.previewAutoProvider", null, "自动选择首个可用提供方"))}</option>
                ${readyProviders.map((p) => `<option value="${esc(p.id)}"${p.id === data.preview_provider_id ? " selected" : ""}>${esc(p.name || p.id)}</option>`).join("")}
              </select>
            </label>
            ${chosenProvider && modelOptions.length ? `<label><span>${esc(tx("pb.previewModelLabel", null, "指定模型"))}</span>
              <select data-pb-pref="preview_model">
                <option value="">${esc(tx("pb.previewAutoModel", null, "使用提供方默认模型"))}</option>
                ${modelOptions.map((m) => `<option value="${esc(m)}"${m === data.preview_model ? " selected" : ""}>${esc(m)}</option>`).join("")}
              </select>
            </label>` : ""}
          </div>`
        : `<div class="pb-pref-sub">
            <span class="pill attn">${esc(ps.small_model_enabled
              ? tx("pb.previewFallbackUnconfigured", null, "尚未配置可用小模型密钥，预览时将自动回退调度模型。")
              : tx("pb.previewFallbackDisabled", null, "小模型扩展未开启，预览时将自动回退调度模型。"))}</span>
            <a class="btn small ghost" href="#/auto/hooks/ext/small-model">${esc(tx("pb.previewGoSmallModel", null, "前往配置小模型"))}</a>
          </div>`)
      : "";

    return `<div class="pb-root" data-pb-root>
      <section class="card" data-pb-defaults-card>
        <div class="card-h">
          <div class="pb-h-meta">
            ${window.duomuIcons?.title ? window.duomuIcons.title("layout-list", esc(tx("pb.defaultsTitle", null, "内置默认按钮"))) : esc(tx("pb.defaultsTitle", null, "内置默认按钮"))}
            <span class="pill plain">${esc(tx("pb.enabledCount", { on: enabledBuiltins, total: builtins.length }, `已开启 ${enabledBuiltins}/${builtins.length}`))}</span>
          </div>
          <div class="pb-h-acts">
            ${anyModified ? `<button type="button" class="btn ghost small" data-pb-reset-all>${esc(tx("pb.resetAll", null, "全部还原默认"))}</button>` : ""}
            <button type="button" class="btn ghost small" data-pb-export>${esc(tx("pb.exportBtn", null, "导出 JSON"))}</button>
            <button type="button" class="btn ghost small" data-pb-import-open>${esc(tx("pb.importBtn", null, "导入 JSON"))}</button>
          </div>
        </div>
        ${defaultsBody}
      </section>

      <section class="card" data-pb-custom-card>
        <div class="card-h">
          <div class="pb-h-meta">
            ${window.duomuIcons?.title ? window.duomuIcons.title("sparkles", esc(tx("pb.customTitle", null, "自定义快捷按钮"))) : esc(tx("pb.customTitle", null, "自定义快捷按钮"))}
            <span class="pill plain">${customs.length} / ${customLimit}</span>
          </div>
          <div class="pb-h-acts">
            <button type="button" class="btn primary small" data-pb-new${customs.length >= customLimit ? " disabled" : ""}>${ico("plus")}<span>${esc(tx("pb.newBtn", null, "新增按钮"))}</span></button>
          </div>
        </div>
        ${customBody}
      </section>

      <section class="card" data-pb-starters-card>
        <details class="pb-starters-fold" data-pb-starters-fold${state.startersOpen ? " open" : ""}>
          <summary class="card-h">
            <div class="pb-h-meta">
              ${window.duomuIcons?.title ? window.duomuIcons.title("library", esc(tx("pb.startersTitle", null, "进阶场景模板库"))) : esc(tx("pb.startersTitle", null, "进阶场景模板库"))}
              <span class="pill plain">${esc(tx("pb.itemCount", { n: starters.length }, `${starters.length} 项`))}</span>
            </div>
            ${ico("chevron-down", "pb-fold-chev")}
          </summary>
          ${startersBody}
        </details>
      </section>

      <section class="card" data-pb-prefs-card>
        <div class="card-h">
          ${window.duomuIcons?.title ? window.duomuIcons.title("sliders-horizontal", esc(tx("pb.prefsTitle", null, "预览与联动设置"))) : esc(tx("pb.prefsTitle", null, "预览与联动设置"))}
        </div>
        <div class="pb-pref-row">
          <div class="pb-pref-label">
            <b>${esc(tx("pb.previewEngineLabel", null, "预览所用模型"))}</b>
          </div>
          <div class="pb-pref-ctrl">
            <div class="seg" role="group" aria-label="${esc(tx("pb.previewEngineLabel", null, "预览所用模型"))}">
              <button type="button" class="${previewEngine === "" ? "on" : ""}" data-pb-engine="">${esc(tx("pb.previewEngineRouter", null, "跟随调度模型"))}</button>
              <button type="button" class="${previewEngine === "small-model" ? "on" : ""}" data-pb-engine="small-model">${esc(tx("pb.previewEngineSmall", null, "小模型扩展"))}</button>
            </div>
          </div>
        </div>
        ${smallModelDetail}
        <div class="pb-pref-row">
          <div class="pb-pref-label">
            <b>${esc(tx("pb.quickFinderLabel", null, "快捷键与提示词库"))}</b>
            <small>${esc(tx("pb.quickFinderHint", null, "按 Ctrl + . 或 ⌘ + . 可随时呼出快捷按钮面板；输入框输入 : 仍可使用常用提示词模板。"))}</small>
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
    if (!item) {
      return {
        id: "",
        builtin_id: "",
        builtin: false,
        modified: false,
        enabled: true,
        rank: 0,
        label: "",
        label_en: "",
        prompt: "",
        prompt_single: "",
        icon: "sparkles",
        tone: "analysis",
        mode: "draft",
        mounts: { dock: "top", session_scope: "", message: false, selection: false, selection_in: ["chat", "doc", "file"], code: false, inbox: "" },
        when: "",
        match: "",
        follow: "",
        fields: [],
      };
    }
    const m = item.mounts || {};
    return {
      id: item.id || "",
      builtin_id: item.builtin_id || "",
      builtin: !!item.builtin,
      modified: !!item.modified,
      enabled: item.enabled !== false,
      rank: item.rank || 0,
      label: item.label || "",
      label_en: item.label_en || "",
      prompt: item.prompt || "",
      prompt_single: item.prompt_single || "",
      icon: item.icon || "sparkles",
      tone: item.tone || "analysis",
      mode: item.mode || "draft",
      mounts: {
        dock: m.dock === "top" ? "top" : "none",
        session_scope: m.session_scope || "",
        message: !!m.message,
        selection: !!m.selection,
        selection_in: Array.isArray(m.selection_in) && m.selection_in.length ? [...m.selection_in] : ["chat", "doc", "file"],
        code: !!m.code,
        inbox: m.inbox || "",
      },
      when: item.when || "",
      match: item.match || "",
      follow: item.follow || "",
      fields: Array.isArray(item.fields) ? item.fields.map((f) => ({ ...f, options: Array.isArray(f.options) ? [...f.options] : [] })) : [],
    };
  }

  function renderEditorHTML(draft, errText) {
    const isEdit = !!(draft.id || draft.builtin);
    const title = isEdit ? tx("pb.editorEditTitle", null, "编辑快捷按钮") : tx("pb.editorNewTitle", null, "新增快捷按钮");
    const fieldNames = extractFieldNames(draft.prompt);
    const specMap = new Map((draft.fields || []).map((f) => [f.name, f]));
    const paramsHTML = fieldNames.length ? `<div class="pb-field">
      <label>${esc(tx("pb.fieldParamsTitle", null, "填空参数配置"))}</label>
      <div class="pb-params-list">${fieldNames.map((fname, idx) => {
        const spec = specMap.get(fname) || { name: fname, type: "text", options: [], default: "", optional: false };
        return `<div class="pb-param-row" data-pb-param="${esc(fname)}">
          <span class="pb-param-name">${esc(fname)}</span>
          <select data-pb-param-type="${idx}">
            <option value="text"${spec.type !== "textarea" && spec.type !== "select" ? " selected" : ""}>${esc(tx("pb.paramTypeText", null, "单行文本"))}</option>
            <option value="textarea"${spec.type === "textarea" ? " selected" : ""}>${esc(tx("pb.paramTypeTextarea", null, "多行文本"))}</option>
            <option value="select"${spec.type === "select" ? " selected" : ""}>${esc(tx("pb.paramTypeSelect", null, "下拉选项"))}</option>
          </select>
          ${spec.type === "select"
            ? `<input type="text" data-pb-param-opts="${idx}" value="${esc((spec.options || []).join(", "))}" placeholder="${esc(tx("pb.paramOptionsPh", null, "选项用逗号分隔，如：自然简洁,正式礼貌"))}">`
            : `<input type="text" data-pb-param-def="${idx}" value="${esc(spec.default || "")}" placeholder="${esc(tx("pb.paramDefaultPh", null, "默认值（选填）"))}">`}
          <label class="pb-check-row"><input type="checkbox" data-pb-param-opt="${idx}"${spec.optional ? " checked" : ""}><span>${esc(tx("pb.paramOptional", null, "选填"))}</span></label>
        </div>`;
      }).join("")}</div>
    </div>` : "";

    const selIn = new Set(draft.mounts.selection_in || []);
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
              <button type="button" class="${draft.mode === "send" ? "on" : ""}" data-pb-ed-mode="send">${esc(tx("pb.modeSend", null, "直接发送"))}</button>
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
            <div class="pb-check-row">
              <label><input type="checkbox" data-pb-ed-mount="dock"${draft.mounts.dock === "top" ? " checked" : ""}><span>${esc(tx("pb.mountDockOpt", null, "输入框顶栏"))}</span></label>
            </div>
            ${draft.mounts.dock === "top" ? `<div class="pb-sub-opts">
              <select data-pb-ed-scope aria-label="${esc(tx("pb.scopeLabel", null, "会话范围"))}">
                <option value=""${!draft.mounts.session_scope ? " selected" : ""}>${esc(tx("pb.scopeAll", null, "全部会话"))}</option>
                <option value="main"${draft.mounts.session_scope === "main" ? " selected" : ""}>${esc(tx("pb.scopeMain", null, "仅主会话"))}</option>
                <option value="single"${draft.mounts.session_scope === "single" ? " selected" : ""}>${esc(tx("pb.scopeSingle", null, "仅单会话（Agent / 外部 / 话题）"))}</option>
                <option value="dev"${draft.mounts.session_scope === "dev" ? " selected" : ""}>${esc(tx("pb.scopeDev", null, "仅开发会话（Agent / 本地代码会话）"))}</option>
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
                  <option value="reply"${draft.mounts.inbox === "reply" ? " selected" : ""}>${esc(tx("pb.inboxReply", null, "飞书 / 微信直接回复栏"))}</option>
                  <option value="duomu"${draft.mounts.inbox === "duomu" ? " selected" : ""}>${esc(tx("pb.inboxDuomu", null, "飞书 / 微信「发给 Duomu」芯片"))}</option>
                  <option value="github"${draft.mounts.inbox === "github" ? " selected" : ""}>${esc(tx("pb.inboxGithub", null, "GitHub「发给 Duomu」"))}</option>
                </select>
              </div>
              <div class="pb-field">
                <label for="pb-ed-when">${esc(tx("pb.fieldWhen", null, "显示时机"))}</label>
                <select id="pb-ed-when" data-pb-ed-when>
                  <option value=""${!draft.when ? " selected" : ""}>${esc(tx("pb.whenAlways", null, "始终显示"))}</option>
                  <option value="error"${draft.when === "error" ? " selected" : ""}>${esc(tx("pb.whenErrorOpt", null, "仅出错态显示"))}</option>
                  <option value="hook"${draft.when === "hook" ? " selected" : ""}>${esc(tx("pb.whenHookOpt", null, "匹配结果标记时显示"))}</option>
                </select>
              </div>
            </div>
            ${draft.when === "hook" ? `<div class="pb-field">
              <input type="text" data-pb-ed-field="match" value="${esc(draft.match)}" placeholder="${esc(tx("pb.fieldMatchPh", null, "结果标记，例如 plan.ready"))}">
            </div>` : ""}
          </div>
        </div>
        ${errText ? `<p class="form-error" role="alert">${esc(errText)}</p>` : ""}
      </div>
      <footer class="sheet-foot pb-sheet-foot">
        <div class="pb-sheet-foot-l">
          ${draft.builtin && draft.modified ? `<button type="button" class="btn ghost small" data-pb-ed-reset>${esc(tx("pb.resetOne", null, "还原默认"))}</button>` : ""}
          ${!draft.builtin && draft.id ? `<button type="button" class="btn danger small" data-pb-ed-delete>${esc(tx("pb.deleteBtn", null, "删除"))}</button>` : ""}
        </div>
        <div class="pb-sheet-foot-r">
          <button type="button" class="btn small ghost" data-pb-ed-close>${esc(tx("common.cancel", null, "取消"))}</button>
          <button type="button" class="btn small primary" data-pb-ed-save>${esc(tx("common.save", null, "保存"))}</button>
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
    let draft = null;
    let editorErr = "";

    function applyData(res) {
      state.data = res;
      state.error = "";
      deps.onConfig?.(res);
      draw();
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
          await refresh(true);
        }
        throw err;
      } finally {
        if (btn) deps.busy?.(btn, false);
      }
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
          }
          return;
        }
        syncParamsFromDOM();
      });
      editorDlg.addEventListener("change", (e) => {
        if (!draft) return;
        const m = e.target.closest("[data-pb-ed-mount]");
        if (m) {
          const key = m.dataset.pbEdMount;
          if (key === "dock") draft.mounts.dock = m.checked ? "top" : "none";
          else draft.mounts[key] = m.checked;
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
        if (inbox) { draft.mounts.inbox = inbox.value; return; }
        const when = e.target.closest("[data-pb-ed-when]");
        if (when) { draft.when = when.value; renderEditor(); return; }
        if (e.target.closest("[data-pb-param-type]")) {
          syncParamsFromDOM();
          renderEditor();
          return;
        }
        syncParamsFromDOM();
      });
      editorDlg.addEventListener("click", async (e) => {
        if (e.target === editorDlg) return editorDlg.close();
        const btn = e.target.closest("button");
        if (!btn || !draft) return;
        if (btn.hasAttribute("data-pb-ed-close")) return editorDlg.close();
        if (btn.dataset.pbEdMode) { draft.mode = btn.dataset.pbEdMode; renderEditor(); return; }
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
          try {
            await mutate({ action: "save", item: draft }, btn);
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

    function syncDraftFieldsFromPrompt() {
      if (!draft) return;
      const names = extractFieldNames(draft.prompt);
      const byName = new Map((draft.fields || []).map((f) => [f.name, f]));
      draft.fields = names.map((name) => byName.get(name) || { name, type: "text", options: [], default: "", optional: false });
    }

    function syncParamsFromDOM() {
      if (!editorDlg || !draft) return;
      const rows = [...editorDlg.querySelectorAll("[data-pb-param]")];
      if (!rows.length) {
        draft.fields = [];
        return;
      }
      draft.fields = rows.map((row, idx) => {
        const name = row.dataset.pbParam;
        const type = row.querySelector(`[data-pb-param-type="${idx}"]`)?.value || "text";
        const optsRaw = row.querySelector(`[data-pb-param-opts="${idx}"]`)?.value || "";
        const defVal = row.querySelector(`[data-pb-param-def="${idx}"]`)?.value || "";
        const optional = !!row.querySelector(`[data-pb-param-opt="${idx}"]`)?.checked;
        const options = type === "select" ? optsRaw.split(/[,，]/).map((s) => s.trim()).filter(Boolean) : [];
        return { name, type, options, default: type === "select" ? (options[0] || "") : defVal.trim(), optional };
      });
    }

    function renderEditor(preservePromptFocus = false) {
      if (!editorDlg || !draft) return;
      const ta = preservePromptFocus ? editorDlg.querySelector("#pb-ed-prompt") : null;
      const selStart = ta?.selectionStart;
      const selEnd = ta?.selectionEnd;
      editorDlg.innerHTML = renderEditorHTML(draft, editorErr);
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
            if (!parsed || typeof parsed !== "object" || !Array.isArray(parsed.items)) throw new Error("bad");
          } catch {
            if (errEl) { errEl.textContent = tx("pb.importInvalid", null, "JSON 格式不正确或缺少有效配置"); errEl.hidden = false; }
            return;
          }
          if (errEl) errEl.hidden = true;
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
          <p class="form-error" data-pb-import-err role="alert" hidden></p>
        </div>
        <footer class="sheet-foot">
          <button type="button" class="btn small ghost" data-pb-import-close>${esc(tx("common.cancel", null, "取消"))}</button>
          <button type="button" class="btn small primary" data-pb-import-submit>${esc(tx("pb.importSubmit", null, "确认导入"))}</button>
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
          if (btn.hasAttribute("data-pb-export")) return void exportConfig(btn);
          if (btn.hasAttribute("data-pb-import-open")) return openImport();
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
              text: tx("pb.resetAllText", null, "将恢复全部 16 个内置默认按钮的开关、提示词、图标和挂载位，不会删除你新建的自定义按钮。"),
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
          if (btn.dataset.pbAddStarter) {
            const st = (state.data?.starters || []).find((x) => x.id === btn.dataset.pbAddStarter);
            try {
              await mutate({ action: "add_starter", starter_id: btn.dataset.pbAddStarter, enabled: true }, btn);
              const name = st?.template ? (isEn() ? (st.template.label_en || st.template.label) : st.template.label) : btn.dataset.pbAddStarter;
              deps.toast(tx("pb.starterAddedToast", { name }, `已添加「${name}」到自定义快捷按钮`));
            } catch (err) {
              deps.toast(err.message, "attn");
            }
            return;
          }
          if (btn.hasAttribute("data-pb-engine")) {
            const engine = btn.dataset.pbEngine;
            if ((state.data?.preview_engine || "") === engine) return;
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

    return { bind, refresh, draw, openEditor, state };
  }

  window.duomuPromptButtonsSettings = { TONES, ICON_CHOICES, renderPanel, createController };
})();
