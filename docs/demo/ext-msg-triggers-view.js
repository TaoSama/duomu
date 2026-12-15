// Rendering & data-shaping view layer for minimal message trigger rules (接入 → 飞书).
// Plan A: one compact card on the settings page, single-rule sheet dialog for
// editing and the bound filter-records ledger.
(() => {
  "use strict";
  const tx = (key, vars, zh) => globalThis.CollieI18n?.t(key, vars, zh)
    ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const icon = (name, cls = "") => window.collieIcons?.svg ? window.collieIcons.svg(name, cls) : "";

  function cardTitle(iconName, text) {
    return window.collieIcons?.title ? window.collieIcons.title(iconName, esc(text)) : `<span class="h-t">${esc(text)}</span>`;
  }

  function protoShort(proto) {
    return window.collieSmallModel?.protoShort ? window.collieSmallModel.protoShort(proto) : (proto || "");
  }

  function providerDisplayName(provider) {
    return window.collieSmallModel?.providerDisplayName
      ? window.collieSmallModel.providerDisplayName(provider)
      : (provider.name || provider.id || "");
  }

  function formatHitTime(ms) {
    const n = Number(ms || 0);
    if (!n) return "—";
    const d = new Date(n);
    const now = new Date();
    const hh = String(d.getHours()).padStart(2, "0");
    const mm = String(d.getMinutes()).padStart(2, "0");
    if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) {
      return `${hh}:${mm}`;
    }
    return `${d.getMonth() + 1}/${d.getDate()} ${hh}:${mm}`;
  }

  function isDirectFilterMode(mode) {
    return mode === "exact" || mode === "regex" || mode === "reaction_count";
  }

  const reactionTriggerDefaultKey = "THUMBSUP";
  const reactionMinCountDefault = 3;

  function parseReactionMinCount(value) {
    const raw = String(value ?? "").trim();
    if (!/^\d+$/.test(raw)) return null;
    const n = Number(raw);
    return Number.isSafeInteger(n) && n >= 1 ? n : null;
  }

  function parseReactionReactors(value) {
    const items = Array.isArray(value)
      ? value
      : String(value ?? "").split(/[\n,，、]+/);
    const out = [];
    for (const item of items) {
      const s = String(item ?? "").trim();
      if (s && !out.includes(s)) out.push(s);
    }
    return out;
  }

  const batchDefaultQuiet = 3;
  const batchDefaultMaxWait = 10;
  const batchMinSeconds = 1;
  const batchMaxSeconds = 3600;

  function parseBatchSeconds(value) {
    const raw = String(value ?? "").trim().replace(/s$/, "");
    if (!/^\d+$/.test(raw)) return null;
    const n = Number(raw);
    return Number.isInteger(n) && n >= batchMinSeconds && n <= batchMaxSeconds ? n : null;
  }

  function batchSeconds(value, fallback) {
    return parseBatchSeconds(value) ?? fallback;
  }

  // Reply quota: a rolling window the hub accepts from 1 second to 7 days.
  const quotaDefaultWindow = 86400;
  const quotaDefaultMax = 20;
  const quotaMaxWindow = 7 * 86400;
  const quotaWindowChoices = [3600, 86400, quotaMaxWindow];

  function parseQuotaWindow(value) {
    const raw = String(value ?? "").trim().replace(/s$/, "");
    if (!/^\d+$/.test(raw)) return null;
    const n = Number(raw);
    return n >= 1 && n <= quotaMaxWindow ? n : null;
  }

  function parseQuotaMax(value) {
    const raw = String(value ?? "").trim();
    const n = Number(raw);
    return /^\d+$/.test(raw) && Number.isSafeInteger(n) && n >= 1 ? n : null;
  }

  function quotaWindowLabel(seconds) {
    if (seconds % 86400 === 0 && seconds > 86400) return tx("mt.quotaDays", { n: seconds / 86400 }, `${seconds / 86400} 天`);
    if (seconds % 3600 === 0) return tx("mt.quotaHours", { n: seconds / 3600 }, `${seconds / 3600} 小时`);
    if (seconds % 60 === 0) return tx("mt.quotaMinutes", { n: seconds / 60 }, `${seconds / 60} 分钟`);
    return tx("mt.quotaSeconds", { n: seconds }, `${seconds} 秒`);
  }

  function quotaSummary(draft) {
    const max = parseQuotaMax(draft.quota_max);
    const window = parseQuotaWindow(draft.quota_window);
    if (max === null || window === null) {
      return tx("mt.quotaSummaryInvalid", null, "最多回复须为不小于 1 的整数。");
    }
    const span = quotaWindowLabel(window);
    return tx("mt.quotaSummary", { span, max }, `最近 ${span}内（滚动计算）最多回复 ${max} 次，超限后跳过并记入命中记录，额度恢复后继续。`);
  }

  function ruleToDraft(rule, providers = []) {
    if (!rule) {
      const first = providers[0];
      return {
        id: "",
        isNew: true,
        name: "",
        enabled: true,
        scopes: { dm: true, group: false, all_groups: false, at_me: false },
        chats: [],
        include_bot: false,
        include_muted: false,
        include_topic_groups: false,
        provider_id: first ? first.id : "",
        model: first ? (first.default_model || first.models?.[0] || "") : "",
        filter_mode: "llm",
        filter_exact: "",
        filter_pattern: "",
        filter_prompt: "",
        reaction_trigger_key: reactionTriggerDefaultKey,
        reaction_min_count: reactionMinCountDefault,
        reaction_reactor_min_count: "",
        reaction_reactors: "",
        exec_mode: "llm",
        llm_prompt: "",
        fixed_reply: "",
        reaction_key: "",
        reply_mode: "approval",
        include_ai_footer: true,
        batch_mode: "off",
        batch_quiet: batchDefaultQuiet,
        batch_max_wait: batchDefaultMaxWait,
        quota_mode: "off",
        quota_window: quotaDefaultWindow,
        quota_max: quotaDefaultMax,
      };
    }
    const f = rule.filter || {};
    const scopesArr = Array.isArray(f.scopes) && f.scopes.length
      ? f.scopes
      : (f.scope === "dm" ? ["dm"] : f.scope === "group" ? ["group"] : f.scope === "all_groups" ? ["all_groups"] : []);
    const sem = rule.semantic || {};
    const filterMode = isDirectFilterMode(sem.filter_mode) ? sem.filter_mode : "llm";
    const isDirect = isDirectFilterMode(filterMode);
    return {
      id: rule.id || "",
      isNew: false,
      name: rule.name || "",
      enabled: rule.enabled !== false,
      persistedEnabled: rule.enabled !== false,
      scopes: {
        dm: scopesArr.includes("dm"),
        group: scopesArr.includes("group"),
        all_groups: scopesArr.includes("all_groups"),
        at_me: !!f.at_me,
      },
      chats: [...(f.chats || [])],
      include_bot: !!f.include_bot,
      include_muted: !!f.include_muted,
      include_topic_groups: !!f.include_topic_groups,
      provider_id: isDirect ? "" : (sem.provider_id || ""),
      model: isDirect ? "" : (sem.model || ""),
      filter_mode: filterMode,
      filter_exact: sem.filter_exact || "",
      filter_pattern: sem.filter_pattern || "",
      filter_prompt: isDirect ? "" : (sem.filter_prompt || ""),
      reaction_trigger_key: sem.reaction_trigger_key || reactionTriggerDefaultKey,
      reaction_min_count: parseReactionMinCount(sem.reaction_min_count) ?? reactionMinCountDefault,
      reaction_reactor_min_count: parseReactionMinCount(sem.reaction_reactor_min_count) ?? "",
      reaction_reactors: Array.isArray(sem.reaction_reactors) ? sem.reaction_reactors.join("\n") : "",
      exec_mode: execModeOf(sem.exec_mode),
      llm_prompt: sem.llm_prompt || "",
      fixed_reply: sem.fixed_reply || "",
      reaction_key: sem.reaction_key || "",
      reply_mode: sem.reply_mode === "auto" ? "auto" : "approval",
      include_ai_footer: sem.include_ai_footer !== false,
      batch_mode: rule.wake_policy?.batch?.mode === "quiet" ? "quiet" : "off",
      batch_quiet: batchSeconds(rule.wake_policy?.batch?.quiet, batchDefaultQuiet),
      batch_max_wait: batchSeconds(rule.wake_policy?.batch?.max_wait, batchDefaultMaxWait),
      quota_mode: rule.wake_policy?.quota?.max > 0 ? "limit" : "off",
      quota_window: parseQuotaWindow(rule.wake_policy?.quota?.window) ?? quotaDefaultWindow,
      quota_max: rule.wake_policy?.quota?.max > 0 ? rule.wake_policy.quota.max : quotaDefaultMax,
    };
  }

  function draftToPayload(draft, channel = "larkx") {
    const scopes = [];
    if (draft.scopes?.dm) scopes.push("dm");
    if (draft.scopes?.all_groups) scopes.push("all_groups");
    else if (draft.scopes?.group) scopes.push("group");
    // A reaction is not a reply, so it never batches or counts toward a quota.
    const isReaction = draft.exec_mode === "reaction";
    const batchMode = !isReaction && draft.batch_mode === "quiet" ? "quiet" : "off";
    const batchQuiet = String(draft.batch_quiet ?? "").trim();
    const batchMaxWait = String(draft.batch_max_wait ?? "").trim();
    const semantic = {
      exec_mode: execModeOf(draft.exec_mode),
      llm_prompt: String(draft.llm_prompt || "").trim(),
      fixed_reply: String(draft.fixed_reply || "").trim(),
      reply_mode: draft.reply_mode === "auto" ? "auto" : "approval",
      include_ai_footer: draft.include_ai_footer !== false,
    };
    // An empty key follows the working reaction setting at hit time.
    if (semantic.exec_mode === "reaction" && draft.reaction_key) semantic.reaction_key = draft.reaction_key;
    if (draft.filter_mode === "exact") {
      semantic.filter_mode = "exact";
      semantic.filter_exact = String(draft.filter_exact || "").trim();
    } else if (draft.filter_mode === "regex") {
      semantic.filter_mode = "regex";
      semantic.filter_pattern = String(draft.filter_pattern || "").trim();
    } else if (draft.filter_mode === "reaction_count") {
      semantic.filter_mode = "reaction_count";
      semantic.reaction_trigger_key = String(draft.reaction_trigger_key || "").trim();
      semantic.reaction_min_count = parseReactionMinCount(draft.reaction_min_count) ?? 0;
      const reactors = parseReactionReactors(draft.reaction_reactors);
      if (reactors.length) semantic.reaction_reactors = reactors;
      if (String(draft.reaction_reactor_min_count ?? "").trim() !== "") {
        semantic.reaction_reactor_min_count = parseReactionMinCount(draft.reaction_reactor_min_count) ?? 0;
      }
    } else {
      semantic.provider_id = String(draft.provider_id || "").trim();
      semantic.model = String(draft.model || "").trim();
      semantic.filter_prompt = String(draft.filter_prompt || "").trim();
    }
    const payload = {
      kind: "rule",
      name: String(draft.name || "").trim(),
      enabled: !!draft.enabled,
      action: "semantic",
      filter: {
        channel,
        scopes,
        chats: draft.scopes?.group && !draft.scopes?.all_groups ? [...(draft.chats || [])] : [],
        at_me: !!draft.scopes?.at_me,
        ...(draft.include_bot ? { include_bot: true } : {}),
        ...(draft.include_muted && (!draft.scopes?.all_groups || draft.scopes?.dm) ? { include_muted: true } : {}),
        ...(draft.scopes?.all_groups && draft.include_topic_groups ? { include_topic_groups: true } : {}),
      },
      semantic,
      wake_policy: {
        batch: {
          mode: batchMode,
          ...(batchMode === "quiet" ? {
            quiet: `${batchQuiet}s`,
            max_wait: `${batchMaxWait}s`,
          } : {}),
        },
        ...(!isReaction && draft.quota_mode === "limit" ? {
          quota: {
            max: parseQuotaMax(draft.quota_max) ?? 0,
            window: `${String(draft.quota_window ?? "").trim()}s`,
          },
        } : {}),
      },
    };
    // A once rule disables itself after its first accepted hit. Omitting an
    // unchanged enabled state keeps a routine edit from looking like a stop.
    if (!draft.isNew && draft.persistedEnabled === payload.enabled) delete payload.enabled;
    return payload;
  }

  function validatePayload(payload, providers) {
    if (!payload.name) return tx("mt.errNameRequired", null, "请填写规则名称");
    const scopes = payload.filter?.scopes || [];
    if (!scopes.length) return tx("mt.errScopeRequired", null, "请至少选择一个作用会话范围（私聊、指定群聊或所有群）");
    if (scopes.includes("group") && scopes.includes("all_groups")) {
      return tx("mt.errGroupScopeConflict", null, "「指定群聊」与「所有群」不能同时选择");
    }
    if (scopes.includes("group") && !(payload.filter?.chats || []).length) {
      return tx("mt.errGroupsRequired", null, "选择「指定群聊」时请至少勾选一个群聊");
    }
    if (payload.semantic?.filter_mode === "exact") {
      if (!String(payload.semantic?.filter_exact || "").trim()) {
        return tx("mt.errExactRequired", null, "请填写完全匹配内容");
      }
    } else if (payload.semantic?.filter_mode === "regex") {
      // Only the empty check runs in the browser: JS RegExp uses a different
      // dialect than Go/RE2 (e.g. (?P<name>...) groups), so syntax validation
      // is authoritative on the hub and its save error is shown inline.
      const pat = String(payload.semantic?.filter_pattern || "").trim();
      if (!pat) return tx("mt.errRegexRequired", null, "请填写正则表达式");
    } else if (payload.semantic?.filter_mode === "reaction_count") {
      if (!String(payload.semantic?.reaction_trigger_key || "").trim()) {
        return tx("mt.errReactionTriggerKeyRequired", null, "请选择监听的飞书表情");
      }
      if (!Number.isSafeInteger(payload.semantic?.reaction_min_count) || payload.semantic.reaction_min_count < 1) {
        return tx("mt.errReactionMinCount", null, "触发总人数须为不小于 1 的整数");
      }
      if (payload.semantic?.reaction_reactor_min_count !== undefined) {
        const listMin = payload.semantic.reaction_reactor_min_count;
        if (!Number.isSafeInteger(listMin) || listMin < 1) {
          return tx("mt.errReactionReactorMinCount", null, "名单内至少人数须为不小于 1 的整数");
        }
        if (!(payload.semantic?.reaction_reactors || []).length) {
          return tx("mt.errReactionReactorMinNeedList", null, "未填写限定成员名单时不能设置名单内至少人数");
        }
        if (listMin > payload.semantic.reaction_min_count) {
          return tx("mt.errReactionReactorMinExceedsTotal", null, "名单内至少人数不能大于触发总人数");
        }
      }
    } else if (!payload.semantic?.filter_prompt) {
      return tx("mt.errFilterPromptRequired", null, "请填写小模型判别提示词");
    }
    if (payload.semantic?.exec_mode === "fixed" && !payload.semantic?.fixed_reply) {
      return tx("mt.errFixedReplyRequired", null, "请填写固定回复内容");
    }
    if (payload.wake_policy?.batch?.mode === "quiet") {
      const quiet = parseBatchSeconds(payload.wake_policy.batch.quiet);
      const maxWait = parseBatchSeconds(payload.wake_policy.batch.max_wait);
      if (quiet === null || maxWait === null) {
        return tx("mt.errBatchSeconds", null, "安静等待和最长等待须为 1–3600 的整数秒");
      }
      if (quiet > maxWait) {
        return tx("mt.errBatchMaxWait", null, "最长等待至少等于安静时长");
      }
    }
    const quota = payload.wake_policy?.quota;
    if (quota && (!Number.isSafeInteger(quota.max) || quota.max < 1 || parseQuotaWindow(quota.window) === null)) {
      return tx("mt.errQuota", null, "回复额度须填写不小于 1 的整数次数，时间范围为 1 秒到 7 天");
    }
    if (isDirectFilterMode(payload.semantic?.filter_mode)) return "";
    if (Array.isArray(providers) && payload.semantic?.provider_id) {
      const prov = providers.find((p) => p.id === payload.semantic.provider_id);
      if (prov) {
        const checked = prov.models || [];
        if (!checked.length) {
          return tx("mt.errNoCheckedModels", null, "当前小模型提供方尚未勾选可用模型，请先在「小模型接入」中勾选并保存");
        }
        if (!payload.semantic.model || !checked.includes(payload.semantic.model)) {
          return tx("mt.errModelNotAllowed", null, "请只选择当前小模型提供方已勾选的模型");
        }
      }
    }
    return "";
  }

  function scopeSummary(rule) {
    const f = rule?.filter || {};
    const scopes = Array.isArray(f.scopes) && f.scopes.length
      ? f.scopes
      : (f.scope ? [f.scope] : []);
    const parts = [];
    if (scopes.includes("dm")) parts.push(tx("mt.scopeDm", null, "私聊"));
    if (scopes.includes("all_groups")) {
      parts.push(f.include_topic_groups
        ? tx("mt.scopeAllGroupsWithTopics", null, "所有群（含话题群）")
        : tx("mt.scopeAllGroups", null, "所有群"));
    } else if (scopes.includes("group")) {
      parts.push(tx("mt.scopeGroupsCount", { n: (f.chats || []).length }, `${(f.chats || []).length}个群`));
    }
    if (f.at_me) parts.push(tx("mt.scopeAtOnly", null, "仅 @我"));
    return parts.join(" · ") || tx("mt.scopeNone", null, "未选范围");
  }

  // Drafts flatten filter.scopes into a boolean object, so the sheet subbar
  // cannot reuse scopeSummary (which reads rule.filter).
  function draftScopeText(d) {
    const parts = [];
    if (d.scopes?.dm) parts.push(tx("mt.scopeDm", null, "私聊"));
    if (d.scopes?.all_groups) {
      parts.push(d.include_topic_groups
        ? tx("mt.scopeAllGroupsWithTopics", null, "所有群（含话题群）")
        : tx("mt.scopeAllGroups", null, "所有群"));
    } else if (d.scopes?.group) {
      parts.push(tx("mt.scopeGroupsCount", { n: (d.chats || []).length }, `${(d.chats || []).length}个群`));
    }
    if (d.scopes?.at_me) parts.push(tx("mt.scopeAtOnly", null, "仅 @我"));
    return parts.join(" · ") || tx("mt.scopeNone", null, "未选范围");
  }

  // Drafts carry semantic settings directly, so the same helper serves rows and sheets.
  function ruleModelState(ruleLike, providers) {
    const sem = ruleLike?.semantic || {
      provider_id: ruleLike?.provider_id,
      model: ruleLike?.model,
    };
    const prov = providers.find((p) => p.id === sem.provider_id) || null;
    const checked = prov ? [...(prov.models || [])] : [];
    return {
      prov,
      checked,
      unbound: !prov,
      noCheckedModels: !!prov && checked.length === 0,
      modelNotChecked: !!(prov && checked.length > 0 && sem.model && !checked.includes(sem.model)),
    };
  }

  function readinessPill(reason) {
    if (!reason) return "";
    const key = {
      small_model_disabled: "mt.pillSmOff",
      filter_prompt_missing: "mt.pillNoFilter",
      model_unavailable: "mt.pillModelUnavailable",
    }[reason] || "mt.pillModelUnavailable";
    const fallback = {
      small_model_disabled: "模型关闭",
      filter_prompt_missing: "判别词缺失",
      model_unavailable: "缺少可用模型",
    }[reason] || "缺少可用模型";
    return `<span class="pill attn">${esc(tx(key, null, fallback))}</span>`;
  }

  function isDirectRule(ruleLike) {
    const sem = ruleLike?.semantic || ruleLike || {};
    return isDirectFilterMode(sem.filter_mode) || isDirectFilterMode(ruleLike?.filter_mode);
  }

  function renderStatusPill(ruleLike, providers, smEnabled, readinessReason) {
    if (isDirectRule(ruleLike)) {
      return ruleLike.enabled === false
        ? `<span class="pill off">${esc(tx("mt.pillPaused", null, "暂停"))}</span>`
        : "";
    }
    if (readinessReason) return readinessPill(readinessReason);
    const ms = ruleModelState(ruleLike, providers);
    if (ms.unbound) return `<span class="pill bad">${esc(tx("mt.pillUnbound", null, "未绑定"))}</span>`;
    if (!smEnabled) return `<span class="pill attn">${esc(tx("mt.pillSmOff", null, "模型关闭"))}</span>`;
    if (ms.noCheckedModels) return `<span class="pill attn">${esc(tx("mt.pillNoModel", null, "模型未勾选"))}</span>`;
    if (ms.modelNotChecked) return `<span class="pill attn">${esc(tx("mt.pillModelInvalid", null, "模型失效"))}</span>`;
    if (ruleLike.enabled === false) {
      return `<span class="pill off">${esc(tx("mt.pillPaused", null, "暂停"))}</span>`;
    }
    return "";
  }

  function execModeOf(mode) {
    return mode === "fixed" || mode === "reaction" ? mode : "llm";
  }

  // A reaction rule has no reply strategy; its tag names the action instead.
  function replyModeLabel(sem) {
    if (sem.exec_mode === "reaction") return tx("mt.execModeReaction", null, "回表情");
    return sem.reply_mode === "auto" ? tx("mt.modeAutoShort", null, "自动回复") : tx("mt.modeApprovalShort", null, "人工审批");
  }

  function metaTagsHTML(ruleLike) {
    const sem = ruleLike.semantic || ruleLike;
    const filterTag = sem.filter_mode === "exact"
      ? `<span class="mt-tag">${esc(tx("mt.filterModeExact", null, "完全匹配"))}</span>`
      : sem.filter_mode === "reaction_count"
        ? `<span class="mt-tag">${esc(tx("mt.filterModeReactionCount", null, "表情计数"))}</span>`
        : (isDirectRule(ruleLike) ? `<span class="mt-tag">${esc(tx("mt.filterRegexTag", null, "正则匹配"))}</span>` : "");
    const modeTag = `<span class="mt-tag">${esc(replyModeLabel(sem))}</span>`;
    const fixedTag = sem.exec_mode === "fixed"
      ? `<span class="mt-tag">${esc(tx("mt.execModeFixed", null, "固定回复"))}</span>`
      : "";
    const footerTag = sem.exec_mode !== "reaction" && sem.include_ai_footer === false
      ? `<span class="mt-tag">${esc(tx("mt.noFooterTag", null, "无 AI 尾标"))}</span>`
      : "";
    return `${filterTag}${modeTag}${fixedTag}${footerTag}<span>${esc(scopeSummary(ruleLike))}</span>`;
  }

  function metaTagsText(ruleLike) {
    const sem = ruleLike.semantic || ruleLike;
    const parts = [];
    if (sem.filter_mode === "exact") parts.push(tx("mt.filterModeExact", null, "完全匹配"));
    else if (sem.filter_mode === "reaction_count") parts.push(tx("mt.filterModeReactionCount", null, "表情计数"));
    else if (isDirectRule(ruleLike)) parts.push(tx("mt.filterRegexTag", null, "正则匹配"));
    parts.push(replyModeLabel(sem));
    if (sem.exec_mode === "fixed") parts.push(tx("mt.execModeFixed", null, "固定回复"));
    if (sem.exec_mode !== "reaction" && sem.include_ai_footer === false) parts.push(tx("mt.noFooterTag", null, "无 AI 尾标"));
    const scope = draftScopeText(ruleLike);
    if (scope) parts.push(scope);
    return parts.join(" · ");
  }

  function renderWarningBanners(state) {
    const rules = state.rules || [];
    const providers = state.providers || [];
    const banners = [];
    const llmRules = rules.filter((r) => !isDirectRule(r));
    if (!state.smEnabled && llmRules.length) {
      banners.push(`<div class="mt-banner-warn" role="alert">${esc(tx("mt.warnSmOff", null, "「小模型接入」总开关已关闭：所有规则暂停小模型判别，不会唤醒大模型。"))}</div>`);
    }
    const nameOf = (r) => r.name || tx("mt.unnamedRule", null, "未命名规则");
    const unbound = llmRules.filter((r) => ruleModelState(r, providers).unbound);
    if (unbound.length) {
      banners.push(`<div class="mt-banner-warn" role="alert">${esc(tx("mt.bannerUnbound", { n: unbound.length, names: unbound.map(nameOf).join("、") }, `有 ${unbound.length} 条规则未绑定有效小模型提供方（${unbound.map(nameOf).join("、")}），Collie 不会静默切换其他网关，请进入编辑重新绑定。`))}</div>`);
    }
    const modelIssue = rules.filter((r) => {
      if (isDirectRule(r)) return false;
      const ms = ruleModelState(r, providers);
      return !ms.unbound && (ms.noCheckedModels || ms.modelNotChecked);
    });
    if (modelIssue.length) {
      banners.push(`<div class="mt-banner-warn" role="alert">${esc(tx("mt.bannerModelIssue", { n: modelIssue.length, names: modelIssue.map(nameOf).join("、") }, `有 ${modelIssue.length} 条规则的判别模型未勾选或已失效（${modelIssue.map(nameOf).join("、")}），请重新选择已勾选模型后再保存。`))}</div>`);
    }
    // Group unrunnable rules by the actual readiness reason so a disabled
    // switch is not mistaken for a missing model (the global switch-off banner
    // already covers that group) and a missing filter prompt gets its own hint.
    const byReason = (reason) => rules.filter((r) => state.readiness?.[r.id] === reason);
    const noFilterRules = byReason("filter_prompt_missing");
    if (noFilterRules.length) {
      banners.push(`<div class="mt-banner-warn" role="alert">${esc(tx("mt.bannerNoFilter", { n: noFilterRules.length, names: noFilterRules.map(nameOf).join("、") }, `有 ${noFilterRules.length} 条规则缺少判别提示词（${noFilterRules.map(nameOf).join("、")}），消息命中时不会执行也不会消耗规则，请补全判别提示词后再启用。`))}</div>`);
    }
    const unavailable = byReason("model_unavailable");
    if (unavailable.length) {
      banners.push(`<div class="mt-banner-warn" role="alert">${esc(tx("mt.bannerModelUnavailable", { n: unavailable.length, names: unavailable.map(nameOf).join("、") }, `有 ${unavailable.length} 条规则缺少可用模型（${unavailable.map(nameOf).join("、")}），消息命中时不会执行也不会消耗规则，请重新绑定后再启用。`))}</div>`);
    }
    return banners.join("");
  }

  function renderStatsStrip(state) {
    const tot = state.totalStats || { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0, saved_pct: 0 };
    const consumed = Number(tot.consumed || 0);
    const matched = Number(tot.matched || 0);
    const savedPct = consumed > 0 ? Number(tot.saved_pct ?? ((1 - matched / consumed) * 100)) : 0;
    const savedStr = savedPct.toFixed(1);
    const cell = (label, key, val, note = "") => `<div class="mt-stat-cell">
      <span class="mt-stat-label">${esc(label)}</span>
      <span class="mt-stat-val-wrap"><span class="mt-stat-val mt-num" data-mt-kpi="${key}">${val}</span>${note}</span>
    </div>`;
    return `<div class="mt-stats-strip">
      ${cell(tx("mt.kpiConsumed", null, "消费消息数"), "consumed", consumed)}
      ${cell(tx("mt.kpiHit", null, "命中数"), "matched", matched,
        `<span class="mt-stat-note mt-num">${esc(consumed > 0 ? tx("mt.savedPct", { pct: savedStr }, `省 ${savedStr}%`) : tx("mt.noMessages", null, "暂无消息"))}</span>`)}
      ${cell(tx("mt.kpiAuto", null, "自动回复数"), "auto_replied", Number(tot.auto_replied || 0))}
      ${cell(tx("mt.kpiManual", null, "人工审批回复数"), "manual_replied", Number(tot.manual_replied || 0))}
    </div>`;
  }

  function renderWindowSeg(state) {
    const win = state.window || "7d";
    return `<div class="seg" role="tablist" aria-label="${esc(tx("mt.winAria", null, "统计时间范围"))}">
      <button type="button" role="tab" aria-selected="${win === "today"}" class="${win === "today" ? "on" : ""}" data-mt-win="today">${esc(tx("mt.winToday", null, "今日"))}</button>
      <button type="button" role="tab" aria-selected="${win === "7d"}" class="${win === "7d" ? "on" : ""}" data-mt-win="7d">${esc(tx("mt.win7d", null, "近 7 天"))}</button>
      <button type="button" role="tab" aria-selected="${win === "all"}" class="${win === "all" ? "on" : ""}" data-mt-win="all">${esc(tx("mt.winAll", null, "累计"))}</button>
    </div>`;
  }

  function renderRuleRow(rule, state) {
    const st = state.stats?.[rule.id] || { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0 };
    const metric = (label, key, val) => `<span class="mt-num">${esc(label)}<b data-mt-row-metric="${key}">${Number(val || 0)}</b></span>`;
    return `<div class="mt-rule-row${rule.enabled === false ? " paused" : ""}">
      <button type="button" class="mt-rule-row-main" data-mt-open="${esc(rule.id)}" data-mt-tab="config">
        <span class="mt-rule-top">
          <span class="mt-rule-name">${esc(rule.name || tx("mt.unnamedRule", null, "未命名规则"))}</span>
          ${renderStatusPill(rule, state.providers || [], !!state.smEnabled, state.readiness?.[rule.id])}
        </span>
        <span class="mt-rule-sub">${metaTagsHTML(rule)}</span>
      </button>
      <span class="mt-row-metrics">
        ${metric(tx("mt.miniConsumed", null, "消费"), "consumed", st.consumed)}
        ${metric(tx("mt.miniHit", null, "命中"), "matched", st.matched)}
        ${metric(tx("mt.miniAuto", null, "自动"), "auto_replied", st.auto_replied)}
        ${metric(tx("mt.miniManual", null, "审批"), "manual_replied", st.manual_replied)}
      </span>
      <span class="mt-row-ops">
        <button type="button" class="btn small ghost" data-mt-logs="${esc(rule.id)}">${icon("file-text", "mt-ico")}<span>${esc(tx("mt.filterRecords", null, "过滤记录"))}</span></button>
        <button type="button" class="btn small" data-mt-open="${esc(rule.id)}" data-mt-tab="config">${esc(tx("mt.edit", null, "编辑"))}</button>
        <button type="button" class="switch" data-mt-inline="${esc(rule.id)}" role="switch" aria-checked="${rule.enabled !== false}" aria-label="${esc(tx("mt.ruleSwitchAria", null, "启用或暂停当前规则"))}"></button>
      </span>
    </div>`;
  }

  function renderCompactCard(state) {
    const rules = state.rules || [];
    return `<section class="card mt-root" data-mt-rules>
      <div class="card-h">
        ${cardTitle("filter", tx("mt.rulesTitleCompact", null, "消息回复规则"))}
        <div class="mt-head-tools">
          ${renderWindowSeg(state)}
          <a class="btn small ghost" href="#/auto/hooks/ext/small-model">${esc(tx("mt.manageSm", null, "管理小模型"))}</a>
          <button type="button" class="btn small primary" data-mt-new>${esc(tx("mt.newRule", null, "+ 新建规则"))}</button>
        </div>
      </div>
      ${renderWarningBanners(state)}
      ${renderStatsStrip(state)}
      ${rules.length
        ? `<div class="mt-rule-list">${rules.map((r) => renderRuleRow(r, state)).join("")}</div>`
        : `<div class="mt-empty">
            <div>${esc(tx("mt.emptyRules", null, "尚未配置消息回复规则。点击「新建规则」用小模型低成本过滤噪音，命中后再唤醒 Collie。"))}</div>
            <button type="button" class="btn small primary" data-mt-new>${esc(tx("mt.newRule", null, "+ 新建规则"))}</button>
          </div>`}
    </section>`;
  }

  function reactionTriggerFieldHTML(d) {
    const chosen = d.reaction_trigger_key || reactionTriggerDefaultKey;
    const field = globalThis.collieFeishuEmoji?.field({
      value: chosen,
      esc, chevron: icon("chevron-down"), name: "reaction_trigger_key",
      label: tx("mt.reactionTriggerKeyLabel", null, "监听表情"),
      gridLabel: tx("mt.reactionTriggerGrid", null, "选择要监听的飞书表情"),
    }) || "";
    return `<div class="mt-reaction mt-reaction-trigger">${field}</div>`;
  }

  function reactionFieldHTML(d, state) {
    const fallback = state.defaultReaction || globalThis.collieFeishuEmoji?.defaultKey || "OnIt";
    const hint = d.reaction_key
      ? tx("mt.reactionHintChosen", null, "命中后以你的身份给这条飞书消息加这个表情，0 次大模型调用。")
      : tx("mt.reactionHintDefault", { key: fallback }, `未单独选择时沿用「唤起与回复」里的回应表情（当前 ${fallback}），0 次大模型调用。`);
    const field = globalThis.collieFeishuEmoji?.field({
      value: d.reaction_key || fallback,
      esc, chevron: icon("chevron-down"), name: "reaction_key",
      label: tx("mt.reactionLabel", null, "表情"),
      hint,
      gridLabel: tx("mt.reactionGrid", null, "飞书回应表情"),
    }) || "";
    return `<div class="mt-reaction">${field}</div>`;
  }

  function renderConfigBody(d, state) {
    const providers = state.providers || [];
    const allowWrite = !state.feishuNoWrites;
    const isReaction = d.exec_mode === "reaction";
    const findProv = (id) => providers.find((p) => p.id === id) || null;
    const prov = findProv(d.provider_id);
    const warnText = !state.smEnabled
      ? tx("mt.warnSmOff", null, "「小模型接入」总开关已关闭：所有规则暂停小模型判别，不会唤醒大模型。")
      : (!prov ? tx("mt.warnUnbound", null, "该规则绑定的小模型提供方已被删除或未选择（未绑定），Collie 不会静默切换其他网关，请重新选择提供方。") : "");

    const chatPicker = globalThis.collieMsgTriggerChats?.pickerHTML(d, state) || "";

    const provOpts = [];
    if (!providers.length) {
      provOpts.push(`<option value="" selected>${esc(tx("mt.providerNoneOpt", null, "请先配置小模型提供方"))}</option>`);
    } else {
      if (!prov) provOpts.push(`<option value="" selected>${esc(tx("mt.providerUnboundOpt", null, "未绑定提供方"))}</option>`);
      for (const p of providers) {
        provOpts.push(`<option value="${esc(p.id)}" ${p.id === d.provider_id ? "selected" : ""}>${esc(providerDisplayName(p))}（${esc(protoShort(p.protocol))}）</option>`);
      }
    }
    const checkedModels = prov ? [...(prov.models || [])] : [];
    const modelNotChecked = !!(prov && checkedModels.length > 0 && d.model && !checkedModels.includes(d.model));
    const modelWarnText = prov && !checkedModels.length
      ? tx("mt.warnNoCheckedModels", null, "当前提供方尚未勾选可用模型，请先在「小模型接入」中勾选并保存。")
      : (modelNotChecked
        ? tx("mt.warnModelUnchecked", { model: d.model }, `当前规则原选模型「${d.model}」已不在提供方已勾选列表中，请重新选择一个已勾选模型后再保存。`)
        : "");
    let modelOpts = "";
    if (!prov) {
      modelOpts = `<option value="" selected disabled>${esc(tx("mt.modelNeedProviderOpt", null, "请先选择小模型提供方"))}</option>`;
    } else if (!checkedModels.length) {
      modelOpts = `<option value="" selected disabled>${esc(tx("mt.modelNoneOpt", null, "请先在小模型接入中勾选模型"))}</option>`;
    } else {
      const staleOpt = modelNotChecked
        ? `<option value="${esc(d.model)}" selected disabled>${esc(tx("mt.modelInvalidOpt", { model: d.model }, `${d.model}（未勾选，需重选）`))}</option>`
        : "";
      modelOpts = staleOpt + checkedModels.map((m) => `<option value="${esc(m)}" ${m === d.model ? "selected" : ""}>${esc(m)}</option>`).join("");
    }
    const modelSelectDisabled = !prov || !checkedModels.length;
    const batchQuietOn = d.batch_mode === "quiet";
    const quotaOn = d.quota_mode === "limit";
    const quotaWindow = parseQuotaWindow(d.quota_window) ?? quotaDefaultWindow;
    const quotaWindows = quotaWindowChoices.includes(quotaWindow) ? quotaWindowChoices : [...quotaWindowChoices, quotaWindow].sort((a, b) => a - b);

    return `<div class="mt-sheet-config">
      ${warnText && !isDirectFilterMode(d.filter_mode) ? `<div class="mt-warn-box" role="alert">${esc(warnText)}</div>` : ""}

      <div class="mt-step" data-mt-step="scope">
        <div class="mt-step-title">
          <span>${esc(tx("mt.step1Title", null, "规则名称与作用会话范围"))}</span>
          <span class="mt-step-hint">${esc(tx("mt.step1Hint", null, "未选中的群与会话零扫描、零调用"))}</span>
        </div>
        <label class="mt-field">
          <span>${esc(tx("mt.ruleNameLabel", null, "规则名称"))}</span>
          <input data-mt-field="name" value="${esc(d.name)}" placeholder="${esc(tx("mt.ruleNamePh", null, "例如：群聊咨询过滤"))}">
        </label>
        <div class="mt-chip-list">
          <button type="button" class="mt-pick-chip${d.scopes.dm ? " on" : ""}" data-mt-scope="dm">${esc(tx("mt.scopeDm", null, "私聊"))}</button>
          <button type="button" class="mt-pick-chip${d.scopes.group ? " on" : ""}" data-mt-scope="group">${esc(tx("mt.scopeGroups", null, "指定群聊"))}</button>
          <button type="button" class="mt-pick-chip${d.scopes.all_groups ? " on" : ""}" data-mt-scope="all_groups">${esc(tx("mt.scopeAllGroups", null, "所有群"))}</button>
          <button type="button" class="mt-pick-chip${d.scopes.at_me ? " on" : ""}" data-mt-scope="at_me">${esc(tx("mt.scopeAtOnly", null, "仅 @我"))}</button>
        </div>
        <div ${d.scopes.group && !d.scopes.all_groups ? "" : "hidden"}>${chatPicker}</div>
        <div class="mt-opt-checks">
          <span class="mt-step-hint">${esc(d.scopes.all_groups
            ? (d.scopes.dm
              ? tx("mt.allGroupsDmExcludeHint", null, "所有群自动排除免打扰与折叠群；默认跳过机器人、免打扰私聊与话题群")
              : tx("mt.allGroupsExcludeHint", null, "所有群自动排除免打扰与折叠群；默认跳过机器人与话题群"))
            : tx("mt.defaultExcludeHint", null, "默认跳过机器人会话与免打扰会话"))}</span>
          <div class="mt-opt-check-row">
            <label class="mt-check"><input type="checkbox" data-mt-opt="include_bot"${d.include_bot ? " checked" : ""}><span>${esc(tx("mt.includeBotLabel", null, "包含机器人会话"))}</span></label>
            ${!d.scopes.all_groups || d.scopes.dm ? `<label class="mt-check"><input type="checkbox" data-mt-opt="include_muted"${d.include_muted ? " checked" : ""}><span>${esc(d.scopes.all_groups ? tx("mt.includeMutedDmLabel", null, "包含免打扰私聊") : tx("mt.includeMutedLabel", null, "包含免打扰会话"))}</span></label>` : ""}
            ${d.scopes.all_groups ? `<label class="mt-check"><input type="checkbox" data-mt-opt="include_topic_groups"${d.include_topic_groups ? " checked" : ""}><span>${esc(tx("mt.includeTopicGroupsLabel", null, "包含话题群"))}</span></label>` : ""}
          </div>
        </div>
      </div>

      <div class="mt-step" data-mt-step="filter">
        <div class="mt-step-title">
          <span>${esc(d.filter_mode === "exact"
            ? tx("mt.step2TitleExact", null, "完全匹配（不调用小模型）")
            : d.filter_mode === "regex"
              ? tx("mt.step2TitleRegex", null, "正则表达式匹配（不调用小模型）")
              : d.filter_mode === "reaction_count"
                ? tx("mt.step2TitleReactionCount", null, "按表情计数触发（不调用小模型）")
                : tx("mt.step2Title", null, "小模型判别提示词"))}</span>
          <div class="seg" role="tablist" aria-label="${esc(tx("mt.filterModeAria", null, "消息判别方式"))}">
            <button type="button" role="tab" aria-selected="${d.filter_mode === "llm"}" class="${d.filter_mode === "llm" ? "on" : ""}" data-mt-filter-mode="llm">${esc(tx("mt.filterModeLlm", null, "小模型判别"))}</button>
            <button type="button" role="tab" aria-selected="${d.filter_mode === "exact"}" class="${d.filter_mode === "exact" ? "on" : ""}" data-mt-filter-mode="exact">${esc(tx("mt.filterModeExact", null, "完全匹配"))}</button>
            <button type="button" role="tab" aria-selected="${d.filter_mode === "regex"}" class="${d.filter_mode === "regex" ? "on" : ""}" data-mt-filter-mode="regex">${esc(tx("mt.filterModeRegex", null, "正则匹配"))}</button>
            <button type="button" role="tab" aria-selected="${d.filter_mode === "reaction_count"}" class="${d.filter_mode === "reaction_count" ? "on" : ""}" data-mt-filter-mode="reaction_count">${esc(tx("mt.filterModeReactionCount", null, "表情计数"))}</button>
          </div>
        </div>
        ${d.filter_mode === "exact"
          ? `<div class="mt-step-hint">${esc(tx("mt.filterExactHint", null, "0 次模型调用：每行填写一条完整消息，正文去首尾空白后逐字匹配（自动忽略群聊前置 @提及）。"))}</div>
             <label class="mt-field">
               <span>${esc(tx("mt.filterExactLabel", null, "完整消息（每行一条）"))}</span>
               <textarea data-mt-field="filter_exact" rows="3" placeholder="${esc(tx("mt.filterExactPh", null, "每行一条，例如：查询设备 ID"))}" autocorrect="off" autocapitalize="off" spellcheck="false">${esc(d.filter_exact)}</textarea>
             </label>`
          : d.filter_mode === "regex"
            ? `<div class="mt-step-hint">${esc(tx("mt.filterRegexHint", null, "0 次模型调用：用 Go/RE2 正则匹配消息正文（自动忽略群聊前置 @提及），命中即触发下方执行。"))}</div>
               <label class="mt-field">
                 <span>${esc(tx("mt.filterRegexLabel", null, "正则表达式"))}</span>
                 <input data-mt-field="filter_pattern" value="${esc(d.filter_pattern || "")}" placeholder="${esc(tx("mt.filterRegexPh", null, "^/(help|ping)(\\s|$)"))}" autocorrect="off" autocapitalize="off" spellcheck="false">
               </label>`
            : d.filter_mode === "reaction_count"
              ? `<div class="mt-step-hint">${esc(tx("mt.filterReactionCountHint", null, "0 次模型调用：当消息收到指定飞书表情达到设定人数时触发，每条消息最多触发一次。"))}</div>
                 ${reactionTriggerFieldHTML(d)}
                 <div class="mt-grid-2">
                   <label class="mt-field">
                     <span>${esc(tx("mt.reactionMinCountLabel", null, "触发总人数（达到或超过）"))}</span>
                     <input type="number" inputmode="numeric" min="1" step="1" required data-mt-field="reaction_min_count" value="${esc(d.reaction_min_count)}">
                   </label>
                   <label class="mt-field">
                     <span>${esc(tx("mt.reactionReactorMinCountLabel", null, "名单内至少人数（选填）"))}</span>
                     <input type="number" inputmode="numeric" min="1" step="1" data-mt-field="reaction_reactor_min_count" value="${esc(d.reaction_reactor_min_count ?? "")}" placeholder="${esc(tx("mt.reactionReactorMinCountPh", null, "留空同总人数"))}">
                   </label>
                 </div>
                 <label class="mt-field">
                   <span>${esc(tx("mt.reactionReactorsLabel", null, "限定成员名单（可选，每行一人，留空不限）"))}</span>
                   <textarea data-mt-field="reaction_reactors" rows="3" placeholder="${esc(tx("mt.reactionReactorsPh", null, "填写姓名或用户 ID，每行一个；留空则统计所有人"))}" autocorrect="off" autocapitalize="off" spellcheck="false">${esc(d.reaction_reactors || "")}</textarea>
                 </label>`
              : `<div class="mt-grid-2">
                 <label class="mt-field"><span>${esc(tx("mt.providerLabel", null, "小模型提供方"))}</span><select data-mt-field="provider_id">${provOpts.join("")}</select></label>
                 <label class="mt-field"><span>${esc(tx("mt.modelLabel", null, "判别模型"))}</span><select data-mt-field="model"${modelSelectDisabled ? " disabled" : ""}>${modelOpts}</select></label>
               </div>
               ${modelWarnText ? `<div class="mt-warn-box" role="alert" data-mt-model-warn>${esc(modelWarnText)}</div>` : ""}
               <label class="mt-field">
                 <span>${esc(tx("mt.filterPromptLabel", null, "判别说明（自然语言）"))}</span>
                 <textarea data-mt-field="filter_prompt" rows="3" placeholder="${esc(tx("mt.filterPromptPh", null, "告诉小模型哪些消息值得叫醒 Collie，其余一律跳过…"))}">${esc(d.filter_prompt)}</textarea>
               </label>`}
      </div>

      <div class="mt-step" data-mt-step="llm">
        <div class="mt-step-title">
          <span>${esc(d.exec_mode === "fixed"
            ? tx("mt.step3TitleFixed", null, "固定回复内容（不调用大模型）")
            : d.exec_mode === "reaction"
              ? tx("mt.step3TitleReaction", null, "回表情（不调用大模型）")
              : tx("mt.step3Title", null, "大模型提示词（命中后直接交给 Collie 执行）"))}</span>
          <div class="seg" role="tablist" aria-label="${esc(tx("mt.execModeAria", null, "命中后的执行方式"))}">
            <button type="button" role="tab" aria-selected="${d.exec_mode === "llm"}" class="${d.exec_mode === "llm" ? "on" : ""}" data-mt-exec-mode="llm">${esc(tx("mt.execModeLlm", null, "大模型执行"))}</button>
            <button type="button" role="tab" aria-selected="${d.exec_mode === "fixed"}" class="${d.exec_mode === "fixed" ? "on" : ""}" data-mt-exec-mode="fixed">${esc(tx("mt.execModeFixed", null, "固定回复"))}</button>
            <button type="button" role="tab" aria-selected="${d.exec_mode === "reaction"}" class="${d.exec_mode === "reaction" ? "on" : ""}" data-mt-exec-mode="reaction">${esc(tx("mt.execModeReaction", null, "回表情"))}</button>
          </div>
        </div>
        ${d.exec_mode === "reaction" ? reactionFieldHTML(d, state) : d.exec_mode === "fixed"
          ? `<div class="mt-step-hint">${esc(d.filter_mode === "exact"
              ? tx("mt.fixedReplyHintExact", null, "完全匹配命中后直接发送或生成此固定文本草稿，全程 0 次模型调用。")
              : d.filter_mode === "regex"
                ? tx("mt.fixedReplyHintRegex", null, "正则命中后直接发送或生成此固定文本草稿，全程 0 次模型调用。")
                : d.filter_mode === "reaction_count"
                  ? tx("mt.fixedReplyHintReactionCount", null, "表情计数命中后直接发送或生成此固定文本草稿，全程 0 次模型调用。")
                  : tx("mt.fixedReplyHint", null, "小模型判别命中后直接发送或生成此固定文本草稿，全程 0 次大模型调用。"))}</div>
             <label class="mt-field">
               <textarea data-mt-field="fixed_reply" rows="4" placeholder="${esc(d.filter_mode === "exact"
                 ? tx("mt.fixedReplyPhExact", null, "输入完全匹配命中后要发送或起草的固定回复内容…")
                 : d.filter_mode === "regex"
                   ? tx("mt.fixedReplyPhRegex", null, "输入正则命中后要发送或起草的固定回复内容…")
                   : d.filter_mode === "reaction_count"
                     ? tx("mt.fixedReplyPhReactionCount", null, "输入表情计数命中后要发送或起草的固定回复内容…")
                     : tx("mt.fixedReplyPh", null, "输入小模型命中后要发送或起草的固定回复内容…"))}">${esc(d.fixed_reply)}</textarea>
             </label>`
          : `<div class="mt-prompt-tip">
               <span>${esc(tx("mt.step3TipBefore", null, "可直接写自然语言步骤或读取本地文件，如"))}</span>
               <span class="mt-code-pill">memory/notes/guide.md</span>
               <span>${esc(tx("mt.step3TipAfter", null, "— 命中后连同消息上下文一起交给 Collie 执行"))}</span>
             </div>
             <label class="mt-field">
               <textarea class="mt-prompt-llm" data-mt-field="llm_prompt" rows="5" placeholder="${esc(tx("mt.llmPromptPh", null, "例如：先读取 memory/notes/guide.md，按最新规则整理答复并核对注意事项…"))}">${esc(d.llm_prompt)}</textarea>
             </label>`}
      </div>

      ${isReaction ? "" : `<div class="mt-step" data-mt-step="batch">
        <div class="mt-step-title">
          <span>${esc(tx("mt.batchTitle", null, "命中后如何处理"))}</span>
          ${batchQuietOn ? `<span class="mt-step-hint">${esc(tx("mt.batchHint", null, "每条消息单独判断，命中后合并回复"))}</span>` : ""}
        </div>
        <div class="seg" role="group" aria-label="${esc(tx("mt.batchModeAria", null, "消息处理节奏"))}">
          <button type="button" aria-pressed="${!batchQuietOn}" class="${!batchQuietOn ? "on" : ""}" data-mt-batch-mode="off">${esc(tx("mt.batchOff", null, "逐条（默认）"))}</button>
          <button type="button" aria-pressed="${batchQuietOn}" class="${batchQuietOn ? "on" : ""}" data-mt-batch-mode="quiet">${esc(tx("mt.batchQuiet", null, "等安静后合并"))}</button>
        </div>
        <div class="mt-step-hint">${esc(batchQuietOn
          ? tx("mt.batchQuietDesc", null, "同一会话连续命中会重新计时；安静到达设定时长后处理，持续连发最迟在最长等待时合并。")
          : tx("mt.batchOffDesc", null, "每条命中单独处理、单独回复。"))}</div>
        ${batchQuietOn ? `<div class="mt-grid-2 mt-batch-fields">
          <label class="mt-field"><span>${esc(tx("mt.batchQuietLabel", null, "安静等待（秒）"))}</span><input type="number" inputmode="numeric" min="${batchMinSeconds}" max="${batchMaxSeconds}" step="1" required data-mt-field="batch_quiet" value="${esc(d.batch_quiet)}"></label>
          <label class="mt-field"><span>${esc(tx("mt.batchMaxWaitLabel", null, "最长等待（秒）"))}</span><input type="number" inputmode="numeric" min="${batchMinSeconds}" max="${batchMaxSeconds}" step="1" required data-mt-field="batch_max_wait" value="${esc(d.batch_max_wait)}"></label>
        </div>
        <div class="mt-step-hint">${esc(tx("mt.batchScopeHint", null, "须为 1–3600 的整数秒，且最长等待不短于安静等待；不同私聊、群聊和话题不会混在一起。"))}</div>` : ""}
      </div>

      <div class="mt-step" data-mt-step="quota">
        <div class="mt-step-title">
          <span>${esc(tx("mt.quotaTitle", null, "回复额度"))}</span>
          <span class="mt-step-hint">${esc(tx("mt.quotaHint", null, "按实际发出的回复计，合并后的一条算 1 次"))}</span>
        </div>
        <div class="seg" role="group" aria-label="${esc(tx("mt.quotaModeAria", null, "回复额度"))}">
          <button type="button" aria-pressed="${!quotaOn}" class="${!quotaOn ? "on" : ""}" data-mt-quota-mode="off">${esc(tx("mt.quotaOff", null, "不限（默认）"))}</button>
          <button type="button" aria-pressed="${quotaOn}" class="${quotaOn ? "on" : ""}" data-mt-quota-mode="limit">${esc(tx("mt.quotaLimit", null, "限制次数"))}</button>
        </div>
        ${quotaOn ? `<div class="mt-grid-2 mt-batch-fields">
          <label class="mt-field"><span>${esc(tx("mt.quotaWindowLabel", null, "最近多长时间"))}</span><select data-mt-field="quota_window">${quotaWindows.map((w) => `<option value="${w}" ${w === quotaWindow ? "selected" : ""}>${esc(quotaWindowLabel(w))}</option>`).join("")}</select></label>
          <label class="mt-field"><span>${esc(tx("mt.quotaMaxLabel", null, "最多回复（次）"))}</span><input type="number" inputmode="numeric" min="1" step="1" required data-mt-field="quota_max" value="${esc(d.quota_max)}"></label>
        </div>
        <div class="mt-step-hint" data-mt-quota-summary>${esc(quotaSummary(d))}</div>` : ""}
      </div>`}

      <div class="mt-step" data-mt-step="reply">
        <div class="mt-step-title">
          <span>${esc(tx("mt.step4Title", null, "回复策略"))}</span>
          <span class="mt-step-hint">${esc(isReaction
            ? tx("mt.step4HintReaction", null, "命中后直接回表情，受下方两个开关约束")
            : tx("mt.step4Hint", null, "二选一，受飞书安全边界约束"))}</span>
        </div>
        ${isReaction ? `<div class="mt-safety-note">
          <span>${esc(state.ruleReactionOn
            ? tx("mt.reactionSwitchOn", null, "「规则回表情」已开启：命中后以你的身份给这条飞书消息加表情，不发文字。")
            : tx("mt.reactionSwitchOff", null, "「规则回表情」已关闭（默认）：命中只记录，不回表情。"))}</span>
          <button type="button" class="switch" data-mt-toggle-reaction role="switch" aria-checked="${!!state.ruleReactionOn}" aria-label="${esc(tx("mt.reactionSwitchAria", null, "允许消息回复规则回表情"))}"></button>
        </div>` : `<div class="mt-mode-grid">
          <button type="button" class="mt-mode-card${d.reply_mode === "approval" ? " on" : ""}" data-mt-mode="approval">
            <span class="mt-mode-top"><span>${esc(tx("mt.modeApprovalTitle", null, "人工审批回复"))}</span><span class="mt-tag">${esc(tx("mt.modeApprovalBadge", null, "推荐"))}</span></span>
            <span class="mt-mode-desc">${esc(d.exec_mode === "fixed"
              ? (d.filter_mode === "exact"
                ? tx("mt.modeApprovalDescFixedExact", null, "完全匹配命中后直接生成上述固定文本草稿，进收件箱 / 提醒卡等你点确认后再发出（全程 0 次模型调用）。")
                : d.filter_mode === "regex"
                  ? tx("mt.modeApprovalDescFixedRegex", null, "正则命中后直接生成上述固定文本草稿，进收件箱 / 提醒卡等你点确认后再发出（全程 0 次模型调用）。")
                  : d.filter_mode === "reaction_count"
                    ? tx("mt.modeApprovalDescFixedReactionCount", null, "表情计数命中后直接生成上述固定文本草稿，进收件箱 / 提醒卡等你点确认后再发出（全程 0 次模型调用）。")
                    : tx("mt.modeApprovalDescFixed", null, "小模型命中后直接生成上述固定文本草稿，进收件箱 / 提醒卡等你点确认后再发出（0 次大模型调用）。"))
              : tx("mt.modeApprovalDesc", null, "Collie 执行大模型提示词并起草回复，进收件箱 / 提醒卡等你点确认后再发出。"))}</span>
          </button>
          <button type="button" class="mt-mode-card${d.reply_mode === "auto" ? " on" : ""}" data-mt-mode="auto">
            <span class="mt-mode-top"><span>${esc(tx("mt.modeAutoTitle", null, "允许自动回复"))}</span><span class="mt-tag">${esc(tx("mt.modeAutoBadge", null, "免确认直发"))}</span></span>
            <span class="mt-mode-desc">${esc(d.exec_mode === "fixed"
              ? (d.filter_mode === "exact"
                ? tx("mt.modeAutoDescFixedExact", null, "完全匹配命中后直接发出上述固定文本（全程 0 次模型调用）；写开关关闭时自动降级为人工审批草稿。")
                : d.filter_mode === "regex"
                  ? tx("mt.modeAutoDescFixedRegex", null, "正则命中后直接发出上述固定文本（全程 0 次模型调用）；写开关关闭时自动降级为人工审批草稿。")
                  : d.filter_mode === "reaction_count"
                    ? tx("mt.modeAutoDescFixedReactionCount", null, "表情计数命中后直接发出上述固定文本（全程 0 次模型调用）；写开关关闭时自动降级为人工审批草稿。")
                    : tx("mt.modeAutoDescFixed", null, "小模型命中后直接发出上述固定文本（0 次大模型调用）；写开关关闭时自动降级为人工审批草稿。"))
              : tx("mt.modeAutoDesc", null, "Collie 按大模型提示词直接回复发出；遇到写开关关闭或高风险变更自动回退为人工审批。"))}</span>
          </button>
        </div>
        <div class="mt-safety-note" data-mt-footer-row>
          <span><b>${esc(tx("mt.footerToggleTitle", null, "附带 AI 尾标"))}</b> · ${esc(d.include_ai_footer !== false
            ? tx("mt.footerToggleOn", null, "开启：经本规则发出的自动回复与人工审批回复，均附带默认 AI 代答尾标。")
            : tx("mt.footerToggleOff", null, "关闭：经本规则发出的自动回复和人工审批回复，均不附加 AI / Collie 尾标。"))}</span>
          <button type="button" class="switch" data-mt-toggle-footer role="switch" aria-checked="${d.include_ai_footer !== false}" aria-label="${esc(tx("mt.footerSwitchAria", null, "是否带 AI 尾标"))}"></button>
        </div>`}
        <div class="mt-safety-note">
          <span>${esc(isReaction
            ? (allowWrite
              ? tx("mt.safetyWritesOnReaction", null, "飞书安全边界：当前「允许写入」已开启，回表情规则可以给消息加表情。")
              : tx("mt.safetyWritesOffReaction", null, "飞书安全边界：「允许写入」已关闭 — 回表情规则命中只记录跳过，不加表情，也不生成草稿。"))
            : allowWrite
            ? tx("mt.safetyWritesOn", null, "飞书安全边界：当前「允许写入」已开启，允许自动回复策略生效；外发内容仍受凭证防泄露校验保护。")
            : tx("mt.safetyWritesOff", null, "飞书安全边界：「允许写入」已关闭 — 自动回复规则将自动降级为人工审批草稿，不会未经确认对外发送。"))}</span>
          <button type="button" class="switch" data-mt-toggle-writes role="switch" aria-checked="${allowWrite}" aria-label="${esc(tx("mt.safetySwitchAria", null, "允许飞书写入操作"))}"></button>
        </div>
      </div>
    </div>`;
  }

  function renderHitsPane(state) {
    const d = state.draft;
    const isDirect = isDirectFilterMode(d?.filter_mode);
    const isExact = d?.filter_mode === "exact";
    const isReactionCount = d?.filter_mode === "reaction_count";
    const filter = state.logFilter || "all";
    const hits = state.hits || [];
    const st = state.stats?.[d.id] || { consumed: 0, matched: 0, auto_replied: 0, manual_replied: 0 };
    const metric = (label, val) => `<span class="mt-num">${esc(label)}<b>${Number(val || 0)}</b></span>`;
    const rowsHTML = state.hitsLoading
      ? `<div class="mt-empty">${esc(tx("mt.logsLoading", null, "正在读取明细…"))}</div>`
      : (!hits.length
        ? `<div class="mt-empty">${esc(tx("mt.logsEmpty", null, "当前筛选下暂无记录。"))}</div>`
        : hits.map((item) => {
          const ms = Number(item.latency_ms || 0);
          const vTag = item.verdict === "hit"
            ? `<span class="mt-tag info mt-num">${esc(isExact
              ? tx("mt.verdictHitExact", { ms }, `完全匹配命中 · ${ms}ms`)
              : isReactionCount
                ? tx("mt.verdictHitReactionCount", { ms }, `表情计数命中 · ${ms}ms`)
                : isDirect
                  ? tx("mt.verdictHitRegex", { ms }, `正则命中 · ${ms}ms`)
                  : tx("mt.verdictHit", { ms }, `小模型命中 · ${ms}ms`))}</span>`
            : item.verdict === "error"
              ? `<span class="mt-tag bad mt-num">${esc(tx("mt.verdictErr", { ms }, `判别异常 · ${ms}ms`))}</span>`
              : `<span class="mt-tag mt-num">${esc(isDirect
                ? tx("mt.verdictSkipRegex", { ms }, `未命中跳过 · ${ms}ms`)
                : tx("mt.verdictSkip", { ms }, `噪音跳过 · ${ms}ms`))}</span>`;
          const rTag = item.reply_kind === "cancelled_disabled"
            ? `<span class="mt-tag attn">${esc(tx("mt.replyCancelledDisabled", null, "规则已停用，未执行"))}</span>`
            : item.reply_kind === "cancelled_expired"
              ? `<span class="mt-tag attn">${esc(tx("mt.replyCancelledExpired", null, "规则已过期，未执行"))}</span>`
              : item.reply_kind === "cancelled_execution_changed"
              ? `<span class="mt-tag attn">${esc(tx("mt.replyCancelledChanged", null, "执行策略已变更，未执行"))}</span>`
              : item.reply_kind === "quota_exceeded"
              ? `<span class="mt-tag attn">${esc(tx("mt.replyQuotaExceeded", null, "已达回复额度，未执行"))}</span>`
              : item.reply_kind === "auto"
                ? `<span class="mt-tag ok">${esc(tx("mt.replyAuto", null, "自动回复已发"))}</span>`
                : item.reply_kind === "approved"
                  ? `<span class="mt-tag attn">${esc(tx("mt.replyApproved", null, "人工审批已发"))}</span>`
                  : item.verdict === "hit"
                    ? `<span class="mt-tag">${esc(tx("mt.replyPending", null, "等待回复"))}</span>`
                    : `<span class="mt-tag">${esc(tx("mt.replySkipped", null, "未唤醒大模型"))}</span>`;
          return `<div class="mt-log-row">
            <div class="mt-log-time mt-num">${esc(formatHitTime(item.created_at))}</div>
            <div class="mt-log-main">
              <div class="mt-log-src">${esc(item.source_label || "—")}</div>
              <div class="mt-log-msg">${esc(item.msg_preview || "—")}</div>
              ${item.summary ? `<div class="mt-log-note">${esc(item.summary)}</div>` : ""}
            </div>
            <div class="mt-log-right">${vTag}${rTag}</div>
          </div>`;
        }).join(""));

    return `<div class="mt-hits-pane">
      <div class="mt-log-toolbar">
        <div class="mt-log-summary">
          <span>${esc(tx("mt.ruleStats", null, "本规则统计："))}</span>
          ${metric(tx("mt.miniConsumed", null, "消费"), st.consumed)}
          ${metric(tx("mt.miniHit", null, "命中"), st.matched)}
          ${metric(tx("mt.miniAuto", null, "自动"), st.auto_replied)}
          ${metric(tx("mt.miniManual", null, "审批"), st.manual_replied)}
        </div>
        <div class="seg" role="tablist" aria-label="${esc(tx("mt.logFilterAria", null, "过滤记录筛选"))}">
          <button type="button" role="tab" aria-selected="${filter === "all"}" class="${filter === "all" ? "on" : ""}" data-mt-lf="all">${esc(tx("mt.logFilterAll", null, "全部"))}</button>
          <button type="button" role="tab" aria-selected="${filter === "hit"}" class="${filter === "hit" ? "on" : ""}" data-mt-lf="hit">${esc(tx("mt.logFilterHit", null, "仅命中"))}</button>
          <button type="button" role="tab" aria-selected="${filter === "skip"}" class="${filter === "skip" ? "on" : ""}" data-mt-lf="skip">${esc(tx("mt.logFilterSkip", null, "噪音跳过"))}</button>
        </div>
      </div>
      <div class="mt-log-list">${rowsHTML}</div>
      <div class="mt-log-foot-note">${esc(tx("mt.logsFoot", { name: d.name || tx("mt.unnamedRule", null, "未命名规则") }, `仅展示绑定到「${d.name || "未命名规则"}」的最近 50 条过滤记录（保留 14 天）`))}</div>
    </div>`;
  }

  function renderRuleSheet(state) {
    const d = state.draft;
    const modal = state.modal;
    if (!d || !modal) return "";
    const tab = modal.tab === "logs" && !d.isNew ? "logs" : "config";
    const title = d.isNew ? tx("mt.newRuleSheetTitle", null, "新建消息回复规则") : (d.name || tx("mt.unnamedRule", null, "未命名规则"));
    const tabBar = d.isNew ? "" : `<div class="mt-sheet-subbar">
      <div class="seg" role="tablist" aria-label="${esc(tx("mt.tabConfig", null, "规则配置"))}">
        <button type="button" role="tab" aria-selected="${tab === "config"}" class="${tab === "config" ? "on" : ""}" data-mt-tab="config">${esc(tx("mt.tabConfig", null, "规则配置"))}</button>
        <button type="button" role="tab" aria-selected="${tab === "logs"}" class="${tab === "logs" ? "on" : ""}" data-mt-tab="logs">${state.hitsLoaded
          ? esc(tx("mt.tabLogs", { n: state.hits.length }, `过滤记录（${state.hits.length}）`))
          : esc(tx("mt.tabLogsPlain", null, "过滤记录"))}</button>
      </div>
      <span class="mt-step-hint">${esc(metaTagsText(d))}</span>
    </div>`;
    const notice = state.sheetNotice?.text
      ? `<div class="mt-sheet-notice ${state.sheetNotice.kind === "ok" ? "ok" : "attn"}" role="alert" data-mt-notice>
          <span>${esc(state.sheetNotice.text)}</span>
        </div>`
      : "";
    const dirtyNote = `<span class="mt-dirty-note" data-mt-dirty-note${state.draftDirty ? "" : " hidden"}>${esc(tx("mt.dirtyNote", null, "有未保存修改"))}</span>`;
    const foot = tab === "logs"
      ? `<div class="mt-sheet-foot">
          <div class="mt-sheet-foot-group">${dirtyNote}</div>
          <div class="mt-sheet-foot-group">
            <button type="button" class="btn small" data-mt-tab="config">${esc(tx("mt.editThisRule", null, "编辑此规则"))}</button>
            <button type="button" class="btn small primary" data-mt-sheet-close>${esc(tx("mt.done", null, "完成"))}</button>
          </div>
        </div>`
      : `<div class="mt-sheet-foot">
          <div class="mt-sheet-foot-group">
            ${!d.isNew && d.id ? `<button type="button" class="btn small danger" data-mt-del>${esc(tx("mt.delRuleBtn", null, "删除规则"))}</button>` : ""}
            ${dirtyNote}
          </div>
          <div class="mt-sheet-foot-group">
            <button type="button" class="btn small" data-mt-sheet-close>${esc(tx("mt.cancel", null, "取消"))}</button>
            <button type="button" class="btn small primary" data-mt-save>${esc(tx("mt.saveRuleBtn", null, "保存规则"))}</button>
          </div>
        </div>`;

    return `<div class="sheet-handle" aria-hidden="true"></div>
      <div class="mt-sheet-head">
        <div class="mt-sheet-title">
          ${icon("filter", "mt-ico")}
          <h3 id="mt-sheet-title">${esc(title)}</h3>
          ${d.isNew ? "" : renderStatusPill(d, state.providers || [], !!state.smEnabled, state.readiness?.[d.id])}
        </div>
        <div class="mt-sheet-head-right">
          <span class="mt-step-hint">${esc(d.enabled ? tx("mt.pillEnabledFull", null, "已启用") : tx("mt.pillPausedFull", null, "已暂停"))}</span>
          <button type="button" class="switch" data-mt-toggle-enabled role="switch" aria-checked="${d.enabled}" aria-label="${esc(tx("mt.ruleSwitchAria", null, "启用或暂停当前规则"))}"></button>
          <button type="button" class="icon-btn" data-mt-sheet-close aria-label="${esc(tx("mt.closeSheet", null, "关闭弹窗"))}">${icon("x", "mt-ico")}</button>
        </div>
      </div>
      ${tabBar}
      <div class="sheet-body mt-sheet-body">${tab === "logs" ? renderHitsPane(state) : renderConfigBody(d, state)}</div>
      ${notice}
      ${foot}`;
  }

  function renderAll(state) {
    return `<div data-mt-slot="card">${renderCompactCard(state)}</div>
      <dialog class="sheet mt-sheet" data-mt-sheet aria-modal="true" aria-labelledby="mt-sheet-title">${renderRuleSheet(state)}</dialog>`;
  }

  window.collieMsgTriggersView = {
    ruleToDraft,
    draftToPayload,
    validatePayload,
    quotaSummary,
    scopeSummary,
    ruleModelState,
    renderCompactCard,
    renderConfigBody,
    renderHitsPane,
    renderRuleSheet,
    renderAll,
  };
})();
