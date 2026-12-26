(() => {
  "use strict";
  const data = window.duomuPromptButtonsData || {};
  const DEFAULT_PRESETS = data.DEFAULT_PRESETS || [];
  const STARTER_EN = data.STARTER_EN || {};
  const RETIRED_BUILTIN_IDS = data.RETIRED_BUILTIN_IDS || new Set(["reply"]);

  const escAttr = (value) => String(value ?? "").replace(/[&<>"']/g, (ch) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[ch]));

  const defaultById = new Map(DEFAULT_PRESETS.map((item) => [item.id, item]));
  const presets = Object.fromEntries(DEFAULT_PRESETS.map((item) => [item.id, {
    icon: item.icon,
    tone: item.tone,
    label: [item.label, item.label_en],
    mode: item.mode,
  }]));

  const cloneItem = (item) => ({
    ...item,
    mounts: {
      ...(item.mounts || {}),
      ...(Array.isArray(item.mounts?.selection_in) ? { selection_in: [...item.mounts.selection_in] } : {}),
    },
    fields: Array.isArray(item.fields)
      ? item.fields.map((f) => ({ ...f, ...(Array.isArray(f.options) ? { options: [...f.options] } : {}) }))
      : [],
  });

  let runtimeConfig = {
    version: 1,
    revision: 0,
    preview_engine: "",
    preview_provider_id: "",
    preview_model: "",
    defaults_enabled: true,
    items: DEFAULT_PRESETS.map(cloneItem),
    starters: [],
    preview_status: { small_model_enabled: false, active_engine: "router", providers: [] },
    custom_count: 0,
    custom_limit: 32,
  };
  let runtimeById = new Map(runtimeConfig.items.map((item) => [item.id, item]));

  function applyConfig(cfg) {
    if (!cfg || !Array.isArray(cfg.items)) return runtimeConfig;
    const normalized = cfg.items
      .filter((raw) => !(raw && raw.builtin_id && RETIRED_BUILTIN_IDS.has(raw.builtin_id)))
      .map((raw) => {
        const def = raw.builtin_id ? defaultById.get(raw.builtin_id) : defaultById.get(raw.id);
        const merged = def ? { ...cloneItem(def), ...cloneItem(raw), builtin: true, builtin_id: def.id, id: def.id } : cloneItem(raw);
        if (def && !merged.label_en) merged.label_en = def.label_en;
        if (def && !merged.prompt_en && def.prompt_en) merged.prompt_en = def.prompt_en;
        if (def && !merged.prompt_single && def.prompt_single) merged.prompt_single = def.prompt_single;
        if (def && !merged.prompt_single_en && def.prompt_single_en) merged.prompt_single_en = def.prompt_single_en;
        return merged;
      });
    normalized.sort((a, b) => (a.rank || 0) - (b.rank || 0) || String(a.id).localeCompare(String(b.id)));
    runtimeConfig = {
      ...runtimeConfig,
      ...cfg,
      items: normalized,
    };
    runtimeById = new Map(normalized.map((item) => [item.id, item]));
    return runtimeConfig;
  }

  const isComposerDock = (dock) => dock === "top" || dock === "tools" || dock === "left" || dock === "right";
  const TOKEN_RE = /^[a-z0-9][a-z0-9._-]{0,39}$/;

  const getConfig = () => runtimeConfig;
  const listItems = () => runtimeConfig.items;
  const item = (id) => runtimeById.get(id) || defaultById.get(id) || null;

  function starterMeta(it) {
    const sid = it?.starter_id;
    if (!sid) return null;
    const stEn = STARTER_EN[sid];
    if (!stEn) return null;
    const liveTpl = (runtimeConfig.starters || []).find((s) => s.id === sid)?.template || null;
    return { stEn, liveTpl };
  }

  function matchesStarterPrompt(it, meta) {
    if (!it || !meta) return false;
    const p = String(it.prompt || "").trim();
    return p === String(meta.stEn.prompt_zh || "").trim()
      || (!!meta.liveTpl?.prompt && p === String(meta.liveTpl.prompt).trim());
  }

  function matchesStarterLabel(it, meta) {
    if (!it || !meta) return false;
    const l = String(it.label || "").trim();
    return l === String(meta.stEn.label_zh || "").trim()
      || (!!meta.liveTpl?.label && l === String(meta.liveTpl.label).trim());
  }

  const cloneField = (f) => ({ ...f, ...(Array.isArray(f?.options) ? { options: [...f.options] } : {}) });

  function mergeLocalizedField(rawF, enF, zhF) {
    const type = rawF.type === "textarea" || rawF.type === "select" ? rawF.type : "text";
    const out = { name: enF.name, type, optional: Boolean(rawF.optional) };
    const defRaw = String(rawF.default || "").trim();
    if (type === "select") {
      const rawOpts = Array.isArray(rawF.options) ? rawF.options.map((o) => String(o || "").trim()).filter(Boolean) : [];
      const zhOpts = zhF?.type === "select" && Array.isArray(zhF.options) ? zhF.options : [];
      const enOpts = enF.type === "select" && Array.isArray(enF.options) ? enF.options : [];
      if (rawOpts.length && zhOpts.length && zhOpts.length === enOpts.length && rawOpts.every((o) => zhOpts.includes(o))) {
        out.options = rawOpts.map((o) => enOpts[zhOpts.indexOf(o)]);
        const defIdx = zhOpts.indexOf(defRaw);
        out.default = defIdx >= 0 ? enOpts[defIdx] : defRaw;
      } else {
        out.options = rawOpts;
        out.default = defRaw;
      }
    } else if (defRaw) {
      out.default = zhF?.default && enF.default && defRaw === zhF.default ? enF.default : defRaw;
    }
    return out;
  }

  function mergeLocalizedFields(savedFields, enFields, zhFields) {
    const saved = Array.isArray(savedFields) ? savedFields : [];
    if (!saved.length) return enFields.map(cloneField);
    const byName = new Map(saved.map((f) => [String(f?.name || "").trim(), f]));
    const sameLen = saved.length === enFields.length;
    return enFields.map((enF, i) => {
      const zhF = zhFields?.[i];
      const rawF = (zhF?.name && byName.get(zhF.name)) || byName.get(enF.name) || (sameLen ? saved[i] : null);
      return rawF ? mergeLocalizedField(rawF, enF, zhF) : cloneField(enF);
    });
  }

  function displayFields(it) {
    if (!it) return [];
    const isEn = !!window.DuomuI18n?.isEn?.();
    const def = it.builtin_id ? defaultById.get(it.builtin_id) : null;
    if (isEn && def?.fields_en && it.prompt === def.prompt) {
      return mergeLocalizedFields(it.fields, def.fields_en, def.fields);
    }
    const meta = starterMeta(it);
    if (isEn && meta?.stEn?.fields_en && matchesStarterPrompt(it, meta)) {
      return mergeLocalizedFields(it.fields, meta.stEn.fields_en, meta.stEn.fields_zh || meta.liveTpl?.fields);
    }
    return it.fields || [];
  }

  const fieldsOf = (id) => displayFields(item(id));
  const modeOf = (id) => item(id)?.mode || presets[id]?.mode || "draft";
  const modeForSurface = (id, surface) => {
    const it = item(id);
    if (!it) return "draft";
    if (surface === "inbox" && it.inbox_mode) return it.inbox_mode;
    return it.mode || "draft";
  };

  function validateButton(it) {
    const isEn = !!window.DuomuI18n?.isEn?.();
    const msg = (zh, en) => (isEn ? en : zh);
    if (!it || !String(it.label || "").trim()) return msg("按钮名称不能为空", "Button name is required");
    if (!String(it.prompt || "").trim()) return msg("提示词内容不能为空", "Prompt template is required");
    const m = it.mounts || {};
    const dock = m.dock || "none";
    const hasAny = dock !== "none" || !!m.message || !!m.selection || !!m.code || !!m.inbox;
    if (!hasAny) return msg("至少需要选择一个挂载位置（或选择「仅快捷面板」）", "Choose at least one mount surface (or Finder only)");
    if (it.mode === "send" && (m.selection || m.inbox)) {
      return msg("划词与外部收件箱不支持「直接发送」，请改为写入草稿或独立预览", "Selection and external inbox do not support direct send — use Draft or Preview instead");
    }
    const hasCtxMount = !!m.message || !!m.selection || !!m.code || !!m.inbox;
    if (it.mode === "preview" && isComposerDock(dock) && !hasCtxMount && !it.input_source) {
      return msg("输入框按钮使用「独立预览」时，必须指定预览输入来源（当前草稿或最新回复）", "Composer preview buttons require an input source (current draft or latest reply)");
    }
    if (it.when === "hook") {
      if (!String(it.match || "").trim() || !TOKEN_RE.test(String(it.match).trim())) {
        return msg("按结果标记显示时必须填写合法标记（如 plan.ready）", "Enter a valid match marker (e.g. plan.ready)");
      }
      if (!m.message) return msg("按结果标记显示仅支持挂载在「AI 消息底栏」", "Marker-triggered buttons are supported only on AI message footers");
    }
    if ((it.when === "error" || it.when === "working" || it.when === "done") && !isComposerDock(dock)) {
      return msg("按会话状态（出错/运行中/完成）显示时必须挂载到输入框停靠位", "State-triggered buttons (error/working/done) must mount on a composer dock");
    }
    if (it.follow && !TOKEN_RE.test(String(it.follow).trim())) {
      return msg("输出标记格式不合法（仅允许小写字母、数字、点、横线和下划线）", "Invalid chain marker format (use lowercase letters, digits, dots, hyphens, or underscores)");
    }
    for (const f of (it.fields || [])) {
      if (f.type === "select") {
        const opts = Array.isArray(f.options) ? f.options.map((x) => String(x || "").trim()).filter(Boolean) : [];
        if (!opts.length) return msg(`下拉字段「${f.name}」至少需要一个选项`, `Dropdown field "${f.name}" needs at least one option`);
        if (f.default && !opts.includes(f.default)) return msg(`下拉字段「${f.name}」的默认值不在选项列表中`, `Default value for "${f.name}" is not in its options list`);
      }
    }
    return "";
  }

  function displayLabel(it) {
    if (!it) return "";
    if (window.DuomuI18n?.isEn?.()) {
      const def = it.builtin_id ? defaultById.get(it.builtin_id) : null;
      if (def) {
        if (it.label !== def.label) return it.label;
        return it.label_en || def.label_en || it.label;
      }
      const meta = starterMeta(it);
      if (meta) {
        if (matchesStarterLabel(it, meta)) return it.label_en || meta.stEn.label_en || it.label;
        return it.label || it.label_en || it.id || "";
      }
      return it.label_en || it.label || it.id || "";
    }
    return it.label || it.label_en || it.id || "";
  }

  function label(id) {
    const it = item(id);
    if (!it) return String(id || "");
    return displayLabel(it) || String(id || "");
  }

  function displayPrompt(it, kind) {
    if (!it) return "";
    const useSingle = !!(it.prompt_single && kind && kind !== "super");
    let text = useSingle ? it.prompt_single : (it.prompt || "");
    const isEn = !!window.DuomuI18n?.isEn?.();
    if (!isEn) return text;
    const def = it.builtin_id ? defaultById.get(it.builtin_id) : null;
    if (def) {
      if (useSingle && def.prompt_single_en && text === def.prompt_single) return def.prompt_single_en;
      if (!useSingle && def.prompt_en && text === def.prompt) return def.prompt_en;
      return text;
    }
    const meta = starterMeta(it);
    if (meta && !useSingle && meta.stEn.prompt_en && matchesStarterPrompt(it, meta)) {
      return meta.stEn.prompt_en;
    }
    return text;
  }

  function instruction(id, kind) {
    const it = item(id);
    if (!it) return "";
    let text = displayPrompt(it, kind);
    if (it.follow && TOKEN_RE.test(it.follow)) {
      const marker = `<!-- duomu:${it.follow} -->`;
      if (!text.includes(marker) && !(it.builtin_id === "summary" && it.follow === "brief.ready" && kind && kind !== "super")) {
        const suffix = window.DuomuI18n?.isEn?.()
          ? `\nWhen complete, end your reply with a standalone line: ${marker}`
          : `\n完成后请在末尾单独一行加上 ${marker}。`;
        text = text.trimEnd() + suffix;
      }
    }
    return text;
  }

  function lastTurnToolFailed(msgs) {
    if (!Array.isArray(msgs) || !msgs.length) return false;
    for (let i = msgs.length - 1; i >= 0; i--) {
      const m = msgs[i];
      if (!m) continue;
      if (m.kind === "user") break;
      if (m.kind === "tool") return Boolean(m.error || m.tool_failure);
    }
    return false;
  }

  function failed(kind, { entries = [], router, status, outcome = "", external = false, error = false, msgs = null } = {}) {
    if (kind === "pane") {
      if (status === "error" || status === "failed") return true;
      if (status === "blocked" || status === "working") return false;
      return outcome === "error" || outcome === "blocked" || lastTurnToolFailed(msgs);
    }
    if (kind === "ext") return Boolean(external) || lastTurnToolFailed(msgs);
    if (kind === "aside") return Boolean(error);
    if (kind === "super" && router?.status === "working") return false;
    const latest = entries.findLast((e) => !e.removed && ["user", "collie", "assistant", "event"].includes(e.role));
    if (latest?.role === "user" && ["sending", "queued", "working"].includes(latest.receipt?.state)) return false;
    return (kind === "super" && !!router?.problem)
      || (latest?.role === "event" && latest.tone === "error")
      || latest?.receipt?.state === "failed";
  }

  function externalError(previous, event, detail) {
    switch (event) {
      case "run-error":
      case "disconnected": return true;
      case "load-error": return detail?.retrying ? previous : true;
      case "messages":
      case "send": return false;
      default: return previous;
    }
  }

  function inOpenFence(before) {
    let fence = "";
    for (const line of before.split("\n")) {
      const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
      if (!m) continue;
      if (!fence) fence = m[1];
      else if (m[1].startsWith(fence) && !m[2].trim()) fence = "";
    }
    return Boolean(fence);
  }

  function stripMarker(text, markerName = "plan.ready") {
    const raw = String(text ?? "");
    const marker = `<!-- duomu:${markerName} -->`;
    const clean = raw.trimEnd();
    if (!clean.endsWith("\n" + marker) && clean !== marker) return raw;
    const before = clean.slice(0, -marker.length).trimEnd();
    return inOpenFence(before) ? raw : before;
  }

  const ANY_MARKER_RE = /(?:^|\n)<!-- duomu:([a-z0-9][a-z0-9._-]{0,39}) -->$/;
  function stripAllMarkers(text) {
    let cur = String(text ?? "");
    for (let guard = 0; guard < 4; guard++) {
      const clean = cur.trimEnd();
      const m = ANY_MARKER_RE.exec(clean);
      if (!m) break;
      const before = clean.slice(0, clean.length - m[0].length).trimEnd();
      if (inOpenFence(before)) break;
      cur = before;
    }
    return cur;
  }

  const stripPlanMarker = (text) => stripMarker(text, "plan.ready");
  const hasMarker = (text, markerName) => {
    if (!markerName || !TOKEN_RE.test(markerName)) return false;
    const raw = String(text ?? "").trimEnd();
    const target = `<!-- duomu:${markerName} -->`;
    let cur = raw;
    for (let guard = 0; guard < 4; guard++) {
      const m = ANY_MARKER_RE.exec(cur);
      if (!m) return false;
      const before = cur.slice(0, cur.length - m[0].length).trimEnd();
      if (inOpenFence(before)) return false;
      if (`<!-- duomu:${m[1]} -->` === target) return true;
      cur = before;
    }
    return false;
  };

  function composerActions(kind, error, development = kind === "pane", opts = {}) {
    const dock = opts.dock || "top";
    const runState = opts.runState || "";
    const isSingle = kind === "topic" || kind === "pane" || kind === "ext";
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled) return false;
      if ((it.mounts?.dock || "none") !== dock) return false;
      if (it.when === "hook") return false;
      if (it.when === "error" && !error) return false;
      if (it.when === "working" && runState !== "working") return false;
      if (it.when === "done" && runState !== "done") return false;
      const scope = it.mounts?.session_scope || "";
      if (scope === "main" && kind !== "super") return false;
      if (scope === "single" && !isSingle) return false;
      if (scope === "dev" && !development) return false;
      if (scope === "aside" && kind !== "aside") return false;
      if (scope === "inbox") return false;
      if (kind === "aside" && scope !== "aside" && it.when !== "error") return false;
      return true;
    }).map((it) => it.id);
  }

  function messageActions(text) {
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled || !it.mounts?.message) return false;
      if (it.when === "error" || it.when === "working" || it.when === "done") return false;
      if (it.when === "hook") return hasMarker(text, it.match);
      return true;
    }).map((it) => it.id);
  }

  function selectionActions(surface) {
    const mapped = surface === "doc" ? "doc" : surface === "file" ? "file" : surface === "inbox" ? "inbox" : "chat";
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled || !it.mounts?.selection) return false;
      if (it.when) return false;
      const allowed = it.mounts?.selection_in;
      if (!Array.isArray(allowed) || !allowed.length) return mapped !== "inbox";
      return allowed.includes(mapped);
    }).map((it) => it.id);
  }

  function codeActions() {
    return runtimeConfig.items.filter((it) => it.enabled && it.mounts?.code && !it.when).map((it) => it.id);
  }

  function inboxActions(channelMode) {
    if (channelMode === "reply") return [];
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled || it.when) return false;
      const target = it.mounts?.inbox || "";
      if (channelMode === "github") return target === "github" || (it.id === "tasks" && target === "duomu");
      return target === channelMode;
    }).map((it) => it.id);
  }

  function inboxChips(mode, enabled = true) {
    const isEn = !!window.DuomuI18n?.isEn?.();
    if (mode === "ai") {
      const base = [
        { attr: "data-conv-ai-quick", value: "先回复收到，告知我会跟进", label: isEn ? "Acknowledge" : "先回收到" },
        { attr: "data-conv-ai-quick", value: "说明正在排查，有进展同步", label: isEn ? "Share progress" : "同步进展" },
        { attr: "data-conv-ai-quick", value: "礼貌说明改期到明天下午", label: isEn ? "Reschedule" : "礼貌改期" },
      ];
      if (!enabled) return base;
      const extChips = inboxActions("ai").map((id) => ({
        promptId: id,
        label: label(id),
        tone: item(id)?.tone || "language",
        icon: item(id)?.icon || "",
      }));
      return [...extChips, ...base];
    }
    if (mode === "duomu") {
      const base = [
        { attr: "data-conv-duomu-quick", value: "帮我总结这个会话的重点结论和待办", label: isEn ? "Summarize" : "总结要点" },
        { attr: "data-conv-duomu-quick", value: "根据会话里提到的报错和需求，帮我查一下相关代码", label: isEn ? "Check code" : "查相关代码" },
      ];
      if (!enabled) {
        return [...base, { attr: "data-conv-duomu-quick", value: "把会话里需要我处理的事情列个清单", label: isEn ? "Extract to-dos" : "提取待办" }];
      }
      const extChips = inboxActions("duomu").map((id) => ({
        promptId: id,
        label: label(id),
        tone: item(id)?.tone || "analysis",
        icon: item(id)?.icon || "",
      }));
      return [...base, ...extChips];
    }
    return [];
  }

  const quoteDraft = (text, quote) => quote
    ? quote.split(/\r?\n/).map((line) => "> " + line).join("\n") + "\n\n" + text : text;

  function buttons(ids, group, opts = {}) {
    const valid = (Array.isArray(ids) ? ids : []).filter((id) => !!item(id));
    if (!valid.length) return "";
    const isDockLike = group === "dock" || group === "tools" || group === "left" || group === "right";
    const dockSlot = group === "dock" ? "top" : isDockLike ? group : "";
    const surfaceAttr = opts?.surface ? ` data-prompt-surface="${escAttr(opts.surface)}"` : "";
    const canDrag = isDockLike && !opts?.surface && opts?.draggable !== false;
    const slotAttr = dockSlot && !opts?.surface ? ` data-prompt-dock-slot="${escAttr(dockSlot)}"` : "";
    return `<span class="prompt-buttons prompt-buttons-${escAttr(group)}"${slotAttr} title="">${valid.map((id) => {
      const it = item(id);
      const icon = it.icon || "sparkles";
      const tone = it.tone || "analysis";
      const title = escAttr(label(id));
      const showLab = isDockLike && !!it.show_label;
      const tipAttr = !showLab ? ` data-tip="${title}" data-prompt-tip="${title}"` : "";
      const labHtml = showLab ? `<span class="pb-btn-lab">${title}</span>` : "";
      const dragAttr = canDrag ? ` draggable="true" data-prompt-dock="${escAttr(it.mounts?.dock || dockSlot)}"` : "";
      return `<button type="button"${showLab ? ' class="has-label"' : ""} data-prompt-button="${escAttr(id)}" data-prompt-tone="${escAttr(tone)}"${surfaceAttr}${dragAttr} aria-label="${title}"${tipAttr}>${window.duomuIcons?.svg(icon) || ""}${labHtml}</button>`;
    }).join("")}</span>`;
  }

  window.duomuPromptButtons = {
    DEFAULT_PRESETS,
    STARTER_EN,
    presets,
    applyConfig,
    getConfig,
    listItems,
    item,
    fieldsOf,
    displayFields,
    modeOf,
    modeForSurface,
    isComposerDock,
    validateButton,
    lastTurnToolFailed,
    label,
    displayLabel,
    displayPrompt,
    instruction,
    failed,
    externalError,
    composerActions,
    messageActions,
    selectionActions,
    codeActions,
    inboxActions,
    inboxChips,
    buttons,
    stripPlanMarker,
    stripAllMarkers,
    stripMarker,
    hasMarker,
    quoteDraft,
  };
})();
