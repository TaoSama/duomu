// Small-model integration UI (接入 → 小模型接入): explicit-protocol provider
// CRUD, model discovery, manual model entry, and connectivity testing.
(() => {
  "use strict";
  const tx = (key, vars, zh) => globalThis.DuomuI18n?.t(key, vars, zh)
    ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh);
  const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  const PROTOCOLS = [
    { value: "openai_chat", labelKey: "sm.protoOpenAIChat", labelZh: "OpenAI Chat Completions (/chat/completions)", shortKey: "sm.protoShortOpenAIChat", shortZh: "OpenAI Chat Completions" },
    { value: "openai_responses", labelKey: "sm.protoOpenAIResponses", labelZh: "OpenAI Responses (/responses)", shortKey: "sm.protoShortOpenAIResponses", shortZh: "OpenAI Responses" },
    { value: "anthropic_messages", labelKey: "sm.protoAnthropicMessages", labelZh: "Anthropic Messages (/messages)", shortKey: "sm.protoShortAnthropicMessages", shortZh: "Anthropic Messages" },
  ];

  // Older drafts persisted these labels as real names. Keep recognizing both
  // historical translations when reading them, without migrating stored data.
  const LEGACY_PROVIDER_NAME_VALUES = new Set(["自定义提供方", "Custom provider"]);

  function providerNameValue(value) {
    const name = String(value ?? "");
    return LEGACY_PROVIDER_NAME_VALUES.has(name.trim()) ? "" : name;
  }

  function providerDisplayName(provider) {
    return providerNameValue(provider?.name) || provider?.id || "";
  }

  function protoShort(proto) {
    const p = PROTOCOLS.find((x) => x.value === proto) || PROTOCOLS[0];
    return tx(p.shortKey, null, p.shortZh);
  }

  // Every computer picker draws through web/machines.js (order, online dot,
  // OS/arch subtitle, offline/default marks). The local fallback only keeps
  // standalone unit tests and older hosts without machines.js working.
  const HUB_FALLBACK = [{ id: "", name: "hub", local: true, online: true, agents: [] }];

  function machineList(machines) {
    return Array.isArray(machines) && machines.length ? machines : HUB_FALLBACK;
  }

  function machineOptionsHTML(machines, cur, def) {
    const list = machineList(machines);
    const id = cur || "";
    const M = window.duomuMachines;
    if (M && typeof M.choices === "function" && typeof M.options === "function") {
      const choices = M.choices(list, { keep: id });
      return M.options(choices, { cur: id, def });
    }
    return list.map((m) => {
      const mid = m.id || "";
      const name = m.local ? "hub" : (m.name || mid || "hub");
      return `<option value="${esc(mid)}"${mid === id ? " selected" : ""}>${esc(name)}</option>`;
    }).join("");
  }

  function machineKnown(machines, id) {
    return (machines || []).some((m) => (m.id || "") === id);
  }

  // First load follows the backend default; later refreshes keep the user's
  // choice when that machine is still offered. A vanished choice falls back.
  function resolveMachineOnLoad(current, defaultId, machines, initialized) {
    const fallback = typeof defaultId === "string" && machineKnown(machines, defaultId) ? defaultId : "";
    if (!initialized) return fallback;
    if (!current || machineKnown(machines, current)) return current || "";
    return fallback;
  }

  function makeDraftProvider(base) {
    if (base) {
      return {
        id: base.id || "",
        name: providerNameValue(base.name),
        protocol: base.protocol || "openai_chat",
        base_url: base.base_url || "",
        proxy_url: base.proxy_url || "",
        models: [...(base.models || [])],
        default_model: base.default_model || (base.models?.[0] || ""),
        has_api_key: !!base.has_api_key,
        api_key: "",
        clear_api_key: false,
        isNew: false,
      };
    }
    return {
      id: "",
      name: "",
      protocol: "openai_chat",
      base_url: "",
      proxy_url: "",
      models: [],
      default_model: "",
      has_api_key: false,
      api_key: "",
      clear_api_key: false,
      isNew: true,
    };
  }

  const MAX_FAILOVER_SLOTS = 3;
  const FAILOVER_BACKOFF_CHOICES = [5, 15, 30, 60];

  function defaultFailoverView() {
    return {
      policy: {
        version: 0,
        enabled: false,
        base_cooldown_minutes: 15,
        auto_restore: true,
        chain: [],
      },
      slots: [],
      active_takeovers: [],
      text_only_models: {},
    };
  }

  function normalizeFailoverView(raw) {
    const base = defaultFailoverView();
    if (!raw || typeof raw !== "object") return base;
    const pol = raw.policy && typeof raw.policy === "object" ? raw.policy : {};
    return {
      policy: {
        version: Number(pol.version || 0),
        enabled: !!pol.enabled,
        base_cooldown_minutes: Number(pol.base_cooldown_minutes || 15),
        auto_restore: pol.auto_restore !== undefined ? !!pol.auto_restore : true,
        chain: Array.isArray(pol.chain) ? pol.chain.map((s) => ({
          id: String(s.id || ""),
          enabled: !!s.enabled,
          provider_id: String(s.provider_id || ""),
          model: String(s.model || ""),
        })) : [],
      },
      slots: Array.isArray(raw.slots) ? raw.slots : [],
      active_takeovers: Array.isArray(raw.active_takeovers) ? raw.active_takeovers : [],
      text_only_models: raw.text_only_models && typeof raw.text_only_models === "object" ? raw.text_only_models : {},
    };
  }

  function recoveryDateLabel(value) {
    if (!value) return "";
    if (globalThis.duomuRouterRecovery?.recoveryDate) {
      return globalThis.duomuRouterRecovery.recoveryDate(value) || "";
    }
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return "";
    return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
  }

  function svgIcon(deps, name) {
    if (typeof deps?.ico === "function") return deps.ico(name) || "";
    if (typeof window.duomuIcons?.svg === "function") return window.duomuIcons.svg(name) || "";
    return "";
  }

  function pickDefaultModelForProvider(p) {
    if (!p) return "";
    const models = Array.isArray(p.models) ? p.models : [];
    if (p.default_model && (!models.length || models.includes(p.default_model))) return p.default_model;
    return models[0] || "";
  }

  function renderFailoverCard(state, deps) {
    const providers = state.providers || [];
    const fv = normalizeFailoverView(state.failover);
    const pol = fv.policy;
    const chain = pol.chain || [];
    if (!providers.length && !chain.length) return "";

    const provById = new Map(providers.map((p) => [p.id, p]));
    const slotViewById = new Map((fv.slots || []).map((s) => [s.id, s]));
    const probeById = state.failoverProbes || {};
    const textOnlyMap = fv.text_only_models || {};

    const providerOptsHTML = (selectedId) => {
      let html = providers.map((p) => {
        const ready = !!p.has_api_key;
        const selected = p.id === selectedId;
        const disabled = !ready && !selected;
        const badge = !ready ? ` data-badge="${esc(tx("sm.statusNoKey", null, "未设密钥"))}"` : "";
        return `<option value="${esc(p.id)}" data-dot="${ready ? "online" : "offline"}" data-sub="${esc(protoShort(p.protocol))}"${badge}${selected ? " selected" : ""}${disabled ? " disabled" : ""}>${esc(providerDisplayName(p))}</option>`;
      }).join("");
      if (selectedId && !provById.has(selectedId)) {
        html = `<option value="${esc(selectedId)}" data-dot="offline" data-badge="${esc(tx("sm.fbUnbound", null, "未绑定"))}" selected>${esc(selectedId)}</option>` + html;
      }
      return html;
    };

    const modelOptsHTML = (providerId, selectedModel) => {
      const p = provById.get(providerId);
      const models = Array.isArray(p?.models) ? p.models : [];
      const textOnlySet = new Set(Array.isArray(textOnlyMap[providerId]) ? textOnlyMap[providerId] : []);
      let html = models.map((m) => {
        const tags = [];
        if (m === p?.default_model) tags.push(tx("sm.defaultTag", null, "默认"));
        if (textOnlySet.has(m)) tags.push(tx("sm.fbTextOnly", null, "仅文本"));
        const badge = tags.length ? ` data-badge="${esc(tags.join(" · "))}"` : "";
        return `<option value="${esc(m)}"${badge}${m === selectedModel ? " selected" : ""}>${esc(m)}</option>`;
      }).join("");
      if (selectedModel && !models.includes(selectedModel)) {
        html = `<option value="${esc(selectedModel)}" data-badge="${esc(tx("sm.fbModelUnavailable", null, "模型不可用"))}" selected>${esc(selectedModel)}</option>` + html;
      }
      return html;
    };

    const slotStatusHTML = (slot) => {
      const probe = probeById[slot.id];
      const sv = slotViewById.get(slot.id);
      const p = provById.get(slot.provider_id);
      let status = sv?.status || "unknown";
      let cooldownEnd = sv?.cooldown_end || "";
      let errSummary = sv?.error_summary || "";
      if (!slot.enabled) {
        status = "disabled";
      } else if (!p) {
        status = "unbound";
      } else if (!p.has_api_key) {
        status = "no_key";
      } else if (Array.isArray(p.models) && p.models.length > 0 && !p.models.includes(slot.model)) {
        status = "model_unavailable";
      } else if (status !== "active" && probe && probe.provider_id === slot.provider_id && probe.model === slot.model) {
        status = probe.status || status;
        cooldownEnd = probe.cooldown_end || cooldownEnd;
        errSummary = probe.error_summary || errSummary;
      }
      const at = recoveryDateLabel(cooldownEnd);
      const labels = {
        active: tx("sm.fbActive", null, "接管中"),
        healthy: tx("sm.statusReady", null, "可用"),
        disabled: tx("fallback.disabled", null, "已停用"),
        limited: at ? tx("fallback.slotLimited", { at }, `冷却至 ${at}`) : tx("fallback.limited", null, "冷却中"),
        error: tx("fallback.checkFailed", null, "检测失败"),
        unbound: tx("sm.fbUnbound", null, "未绑定"),
        no_key: tx("sm.statusNoKey", null, "未设密钥"),
        model_unavailable: tx("sm.fbModelUnavailable", null, "模型不可用"),
        unknown: tx("fallback.slotUnknown", null, "未检测"),
      };
      const tones = {
        active: "ok",
        healthy: "ok",
        limited: "attn",
        error: "bad",
        unbound: "bad",
        no_key: "bad",
        model_unavailable: "bad",
      };
      const text = labels[status] || labels.unknown;
      const tone = tones[status];
      const tip = errSummary || (status === "limited" && at ? text : "");
      return `<span${tone ? ` class="pill ${tone}"` : ""}${tip ? ` title="${esc(tip)}"` : ""}>${esc(text)}</span>`;
    };

    const headers = [
      tx("fallback.order", null, "顺序"),
      tx("sm.fbProvider", null, "提供方"),
      tx("sm.fbModel", null, "模型"),
      tx("fallback.status", null, "状态"),
      tx("fallback.actions", null, "操作"),
    ];

    const rowsHTML = chain.map((slot, idx) => {
      const n = idx + 1;
      const provTitle = tx("sm.fbProvider", null, "提供方");
      const modelTitle = tx("sm.fbModel", null, "模型");
      return `<div class="fb-row${slot.enabled ? "" : " off"}" data-sm-fb-row="${esc(slot.id)}">
        <label class="fb-idx"><input type="checkbox" data-sm-fb-field="enabled" aria-label="${esc(tx("fallback.enable", { n }, `启用备用 #${n}`))}"${slot.enabled ? " checked" : ""}><span>#${n}</span></label>
        <label class="fb-cell"><span>${esc(provTitle)}</span><select data-sm-fb-field="provider_id" data-title="${esc(provTitle)}" aria-label="${esc(tx("fallback.slotField", { n, field: provTitle }, `备用 #${n} ${provTitle}`))}">${providerOptsHTML(slot.provider_id)}</select></label>
        <label class="fb-cell"><span>${esc(modelTitle)}</span><select data-sm-fb-field="model" data-title="${esc(modelTitle)}" aria-label="${esc(tx("fallback.slotField", { n, field: modelTitle }, `备用 #${n} ${modelTitle}`))}">${modelOptsHTML(slot.provider_id, slot.model)}</select></label>
        <div class="fb-status" data-sm-fb-status>${slotStatusHTML(slot)}</div>
        <div class="fb-ops">
          <button type="button" class="icon-btn" data-sm-fb-action="up" aria-label="${esc(tx("fallback.up", { n }, `上移备用 #${n}`))}"${idx === 0 ? " disabled" : ""}>${svgIcon(deps, "arrow-up")}</button>
          <button type="button" class="icon-btn" data-sm-fb-action="down" aria-label="${esc(tx("fallback.down", { n }, `下移备用 #${n}`))}"${idx === chain.length - 1 ? " disabled" : ""}>${svgIcon(deps, "arrow-down")}</button>
          <button type="button" class="icon-btn danger" data-sm-fb-action="remove" aria-label="${esc(tx("fallback.remove", { n }, `删除备用 #${n}`))}">${svgIcon(deps, "x")}</button>
        </div>
      </div>`;
    }).join("");

    const takeovers = fv.active_takeovers || [];
    const cooldownHTML = takeovers.map((tk) => {
      const pName = tk.primary_provider_name || providerDisplayName(provById.get(tk.primary_provider_id)) || tk.primary_provider_id;
      const bName = tk.backup_provider_name || providerDisplayName(provById.get(tk.backup_provider_id)) || tk.backup_provider_id;
      const primaryLabel = `${pName} / ${tk.primary_model}`;
      const backupLabel = `${bName} / ${tk.backup_model}`;
      const at = recoveryDateLabel(tk.cooldown_end);
      const isReady = tk.phase === "primary_ready";
      const lead = isReady
        ? tx("sm.fbTakeoverReady", { primary: primaryLabel }, `${primaryLabel} 冷却已结束`)
        : at
          ? tx("sm.fbTakeoverCooling", { primary: primaryLabel, at }, `${primaryLabel} 冷却至 ${at}`)
          : tx("sm.fbTakeoverCoolingNoAt", { primary: primaryLabel }, `${primaryLabel} 冷却中`);
      const detail = tx("sm.fbTakeoverBy", { n: tk.slot_number || 1, backup: backupLabel }, `当前由备用 #${tk.slot_number || 1}（${backupLabel}）接管`);
      const tip = tk.error_summary ? ` title="${esc(tk.error_summary)}"` : "";
      const actionBtn = isReady
        ? `<button type="button" class="btn small primary" data-sm-fb-restore data-sm-fb-pid="${esc(tk.primary_provider_id)}" data-sm-fb-model="${esc(tk.primary_model)}">${esc(tx("fallback.restore", null, "切回主通道"))}</button>`
        : `<button type="button" class="btn small" data-sm-fb-probe-primary data-sm-fb-pid="${esc(tk.primary_provider_id)}" data-sm-fb-model="${esc(tk.primary_model)}">${esc(tx("fallback.probe", null, "提前试探"))}</button>`;
      return `<div class="fb-cooldown" data-sm-fb-cooldown role="status">
        <div class="fb-bar-text"${tip}><span class="dot quota-cooling" aria-hidden="true"></span><span><strong>${esc(lead)}</strong> · ${esc(detail)}</span></div>
        <div class="fb-bar-actions">${actionBtn}</div>
      </div>`;
    }).join("");

    const baseMin = pol.base_cooldown_minutes || 15;
    const backoffChoices = [...new Set([...FAILOVER_BACKOFF_CHOICES, baseMin])].sort((a, b) => a - b);
    const backoffOpts = backoffChoices.map((n) =>
      `<option value="${n}"${n === baseMin ? " selected" : ""}>${esc(tx("fallback.backoffMinutes", { n }, `${n} 分钟起（封顶 24h）`))}</option>`
    ).join("");
    const afterOpts = [
      ["auto", tx("sm.fbAutoRestore", null, "自动试探切回")],
      ["prompt", tx("fallback.prompt", null, "仅提示，手动切回")],
    ].map(([val, label]) => `<option value="${val}"${(pol.auto_restore ? "auto" : "prompt") === val ? " selected" : ""}>${esc(label)}</option>`).join("");

    const hasReadyProv = providers.some((p) => p.has_api_key && Array.isArray(p.models) && p.models.length > 0);
    const canAdd = chain.length < MAX_FAILOVER_SLOTS && hasReadyProv;

    return `<section class="card set-sec fb-section" id="sm-failover-settings" data-sm-failover>
      <header class="set-head fb-head set-row-head">
        <label class="check"><input type="checkbox" data-sm-fb-enabled${pol.enabled ? " checked" : ""}><span>${esc(tx("sm.fbTitle", null, "备用通道"))}</span></label>
        <div class="fb-head-actions set-row-acts">
          <button type="button" class="btn small" data-sm-fb-action="check"${chain.length ? "" : " disabled"}>${esc(tx("fallback.check", null, "检测"))}</button>
          <button type="button" class="btn small" data-sm-fb-action="add"${canAdd ? "" : " disabled"}>${svgIcon(deps, "plus")}${esc(tx("fallback.add", null, "添加"))}</button>
        </div>
      </header>
      <div class="fb-cooldown-stack"${takeovers.length ? "" : " hidden"}>${cooldownHTML}</div>
      <div class="fb-list">
        <div class="fb-list-head" aria-hidden="true"${chain.length ? "" : " hidden"}>${headers.map((h) => `<span>${esc(h)}</span>`).join("")}</div>
        <div class="fb-chain">${rowsHTML}</div>
        <div class="fb-empty"${chain.length ? " hidden" : ""}>${esc(tx("fallback.empty", null, "未配置备用通道"))}</div>
      </div>
      <div class="set-grid set-row-fields set-row-divided fb-policy">
        <label class="set-row-field"><span class="set-row-key">${esc(tx("sm.fbBackoff", null, "主通道冷却"))}</span><span class="set-row-val"><select data-sm-fb-backoff data-title="${esc(tx("sm.fbBackoff", null, "主通道冷却"))}">${backoffOpts}</select></span></label>
        <label class="set-row-field"><span class="set-row-key">${esc(tx("sm.fbAfterCooldown", null, "冷却到期后"))}</span><span class="set-row-val"><select data-sm-fb-auto data-title="${esc(tx("sm.fbAfterCooldown", null, "冷却到期后"))}">${afterOpts}</select></span></label>
      </div>
    </section>`;
  }

  function syncExtStatusTakeoverNote(hostEl, state) {
    if (!hostEl || typeof document === "undefined") return;
    const statusBox = document.querySelector?.('.ext-card[data-ext="small-model"] .ext-status > div');
    if (!statusBox) return;
    const takeovers = state.failover?.active_takeovers || [];
    let note = statusBox.querySelector?.("[data-sm-ext-takeover-note]");
    if (!takeovers.length) {
      note?.remove?.();
      return;
    }
    const text = takeovers.length === 1
      ? tx("sm.fbExtTakeoverSub", {
        primary: `${takeovers[0].primary_provider_name || takeovers[0].primary_provider_id} / ${takeovers[0].primary_model}`,
        n: takeovers[0].slot_number || 1,
      }, `${takeovers[0].primary_provider_name || takeovers[0].primary_provider_id} / ${takeovers[0].primary_model} 冷却中 · 备用 #${takeovers[0].slot_number || 1} 接管`)
      : tx("sm.fbExtTakeoverSubMany", { count: takeovers.length }, `${takeovers.length} 个主模型冷却中 · 备用接管中`);
    if (!note) {
      note = document.createElement("span");
      note.className = "sm-ext-takeover-note";
      note.setAttribute("data-sm-ext-takeover-note", "");
      statusBox.appendChild(note);
    }
    if (note.textContent !== text) note.textContent = text;
  }

  function renderPanel(state, deps) {
    const providers = state.providers || [];
    const refCounts = state.refCounts || {};
    const draft = state.draft;
    const cardTitle = window.duomuIcons?.title
      ? window.duomuIcons.title("cpu", esc(tx("sm.providersTitle", null, "模型提供方")))
      : `<span class="h-t">${esc(tx("sm.providersTitle", null, "模型提供方"))}</span>`;

    if (!providers.length && !draft) {
      return `<section class="card mt-root" data-sm-root>
        <div class="card-h">
          ${cardTitle}
          <button type="button" class="btn primary small" data-sm-new>${esc(tx("sm.newProvider", null, "+ 新增提供方"))}</button>
        </div>
        <div class="mt-empty">
          <div>${esc(tx("sm.emptyProviders", null, "尚未配置小模型提供方，点击上方「新增提供方」开始。"))}</div>
          <button type="button" class="btn primary small" data-sm-new>${esc(tx("sm.newProvider", null, "+ 新增提供方"))}</button>
        </div>
      </section>`;
    }

    const listHTML = providers.map((p) => {
      const sel = draft && !draft.isNew && draft.id === p.id;
      const refs = Number(refCounts[p.id] || 0);
      const pill = p.has_api_key
        ? `<span class="pill ok">${esc(tx("sm.statusReady", null, "可用"))}</span>`
        : `<span class="pill off">${esc(tx("sm.statusNoKey", null, "未设密钥"))}</span>`;
      return `<button type="button" class="mt-split-item${sel ? " sel" : ""}" data-sm-pick="${esc(p.id)}">
        <span class="mt-si-top"><span class="mt-si-title">${esc(providerDisplayName(p))}</span>${pill}</span>
        <span class="mt-si-sub"><span>${esc(protoShort(p.protocol))}</span> · <span class="mt-num">${esc(tx("sm.refCount", { n: refs }, `${refs} 条规则引用`))}</span></span>
      </button>`;
    }).join("") + (draft?.isNew ? `<button type="button" class="mt-split-item sel" data-sm-pick="__new">
        <span class="mt-si-top"><span class="mt-si-title">${esc(draft.name || tx("sm.customProviderLabel", null, "自定义提供方"))}</span><span class="pill info">${esc(tx("mt.badgeNew", null, "新建"))}</span></span>
        <span class="mt-si-sub"><span>${esc(protoShort(draft.protocol))}</span></span>
      </button>` : "");

    const d = draft || makeDraftProvider(providers[0]);
    const draftKey = d.isNew ? "__new" : (d.id || "__new");
    const fetched = state.fetchedModelsByKey?.[draftKey] || [];
    const candidates = [...new Set([...(d.models || []), ...fetched])];
    const searchQ = String(state.modelSearch || "").trim().toLowerCase();
    const visibleCandidates = searchQ ? candidates.filter((m) => m.toLowerCase().includes(searchQ)) : candidates;
    const pickerOpen = !!state.modelPickerOpen;
    const protoOpts = PROTOCOLS.map((p) => `<option value="${esc(p.value)}" ${p.value === d.protocol ? "selected" : ""}>${esc(tx(p.labelKey, null, p.labelZh))}</option>`).join("");
    const triggerLabel = (d.models || []).length
      ? tx("sm.modelSelectedCount", { n: d.models.length }, `已勾选 ${d.models.length} 个模型`)
      : (fetched.length
        ? tx("sm.modelPickerFetchedPh", { n: fetched.length }, `勾选模型（已拉取 ${fetched.length} 个候选）`)
        : tx("sm.modelPickerPh", null, "勾选模型（先点右侧拉取）"));
    const optRowsHTML = visibleCandidates.length
      ? visibleCandidates.map((m) => {
        const checked = (d.models || []).includes(m);
        return `<button type="button" role="option" aria-selected="${checked}" class="mt-msel-opt${checked ? " on" : ""}" data-sm-model-opt="${esc(m)}">
          <span class="mt-msel-box" aria-hidden="true">${checked ? "✓" : ""}</span>
          <span class="mono mt-msel-name">${esc(m)}</span>
        </button>`;
      }).join("")
      : `<div class="mt-msel-empty">${esc(tx("sm.modelPickerEmpty", null, "暂无候选模型，可点击「拉取模型」或在下方手动添加"))}</div>`;
    const modelsHTML = (d.models || []).length
      ? d.models.map((m) => {
        const isDef = m === d.default_model;
        return `<span class="mt-model-chip${isDef ? " is-default" : ""}">
          <button type="button" class="mt-model-pick" data-sm-def-model="${esc(m)}">${esc(m)}${isDef ? ` <span class="mt-tag">${esc(tx("sm.defaultTag", null, "默认"))}</span>` : ""}</button>
          <button type="button" class="mt-model-rm" data-sm-rm-model="${esc(m)}" aria-label="${esc(tx("sm.removeModelAria", { model: m }, `移除模型 ${m}`))}">×</button>
        </span>`;
      }).join("")
      : `<span class="mt-step-hint">${esc(tx("sm.noModels", null, "尚未勾选模型，可拉取列表后勾选或手动添加（其他位置仅能选用已勾选模型）"))}</span>`;

    const fetchErrBox = state.fetchError
      ? `<div class="mt-test-status bad" role="alert" data-sm-fetch-error>${esc(state.fetchError)}</div>`
      : "";
    const testBox = state.testResult
      ? `<div class="mt-test-status ${state.testResult.ok ? "ok" : "bad"}" role="status">${esc(state.testResult.text)}</div>`
      : "";

    const keyPh = d.has_api_key && !d.clear_api_key
      ? tx("sm.keySavedPh", null, "已保存 · 留空保持不变")
      : tx("sm.keyUnsetPh", null, "输入 API Key（保存后不回显）");

    const machineOpts = machineOptionsHTML(state.machines, state.machine, state.defaultMachine);
    const machineLabel = tx("sm.machineLabel", null, "拉取 / 测试机器");
    const machineBlock = `<label class="mt-field">
              <span>${esc(machineLabel)}</span>
              <select data-sm-machine data-pick data-title="${esc(tx("sm.machinePickerTitle", null, "选择拉取与测试使用的电脑"))}" aria-label="${esc(machineLabel)}">${machineOpts}</select>
              <small class="mt-step-hint">${esc(tx("sm.machineHint", null, "只决定「拉取模型」和「连通测试」从哪台电脑发起；消息规则真正调用小模型时，跟随来源扩展已选的运行机器。"))}</small>
            </label>`;

    return `<section class="card mt-root" data-sm-root>
      <div class="card-h">
        ${cardTitle}
        <button type="button" class="btn primary small" data-sm-new>${esc(tx("sm.newProvider", null, "+ 新增提供方"))}</button>
      </div>
      <div class="mt-split-grid">
        <div class="mt-split-list">${listHTML}</div>
        <div class="mt-split-editor">
          <div class="mt-ed-head">
            <div class="mt-ed-title">${esc(d.name || tx("sm.customProviderLabel", null, "自定义提供方"))}</div>
            <span class="mt-tag">${esc(protoShort(d.protocol))}</span>
          </div>
          <div class="mt-grid-2">
            <label class="mt-field">
              <span>${esc(tx("sm.nameLabel", null, "提供方名称"))}</span>
              <input data-sm-field="name" value="${esc(d.name)}" placeholder="${esc(tx("sm.customProviderLabel", null, "自定义提供方"))}">
            </label>
            <label class="mt-field">
              <span>${esc(tx("sm.protoLabel", null, "协议类型"))}</span>
              <select data-sm-field="protocol">${protoOpts}</select>
            </label>
          </div>
          <div class="mt-grid-2">
            <label class="mt-field">
              <span>${esc(tx("sm.urlLabel", null, "Base URL"))}</span>
              <input class="mono" type="url" inputmode="url" autocomplete="off" autocapitalize="off" spellcheck="false" data-sm-field="base_url" value="${esc(d.base_url)}" placeholder="${esc(tx("sm.urlPh", null, "https://api.example.invalid/v1"))}">
            </label>
            <label class="mt-field">
              <span>${esc(tx("sm.keyLabel", null, "API Key"))}</span>
              <div class="mt-inline-row">
                <input type="password" autocomplete="new-password" data-sm-field="api_key" value="${esc(d.api_key || "")}" placeholder="${esc(keyPh)}">
                ${d.has_api_key && !d.clear_api_key ? `<button type="button" class="btn small danger" data-sm-clear-key>${esc(tx("sm.clearKey", null, "清除密钥"))}</button>` : ""}
              </div>
            </label>
          </div>
          <label class="mt-field">
            <span>${esc(tx("sm.proxyLabel", null, "网络代理（可选）"))}</span>
            <input class="mono" type="text" inputmode="url" autocomplete="off" autocapitalize="off" spellcheck="false" data-sm-field="proxy_url" value="${esc(d.proxy_url || "")}" placeholder="${esc(tx("sm.proxyPh", null, "留空跟随系统代理，填 direct 直连，或 http://127.0.0.1:7890"))}">
          </label>
          ${machineBlock}
          <div class="mt-step">
            <div class="mt-step-title">
              <span>${esc(tx("sm.modelsTitle", null, "模型"))}</span>
            </div>
            <div class="mt-inline-row mt-model-select-row">
              <div class="mt-msel" data-sm-model-picker>
                <button type="button" class="pick mt-msel-trigger" data-sm-model-toggle aria-haspopup="listbox" aria-expanded="${pickerOpen}" aria-label="${esc(tx("sm.modelPickerAria", null, "勾选可用模型（可多选）"))}">
                  <span class="pv"><span class="pt">${esc(triggerLabel)}</span></span>
                  <svg class="pc" viewBox="0 0 24 24"><path d="M7 10l5 5 5-5"/></svg>
                </button>
                <div class="mt-msel-pop" data-sm-model-pop role="listbox" aria-multiselectable="true" ${pickerOpen ? "" : "hidden"}>
                  ${candidates.length > 6 ? `<input class="mt-msel-search mono" data-sm-model-search value="${esc(state.modelSearch || "")}" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="${esc(tx("sm.modelSearchPh", null, "筛选模型名…"))}">` : ""}
                  <div class="mt-msel-list">${optRowsHTML}</div>
                </div>
              </div>
              <button type="button" class="btn small" data-sm-fetch-models>${esc(tx("sm.fetchModels", null, "拉取模型"))}</button>
            </div>
            ${fetchErrBox}
            <div class="mt-chip-list">${modelsHTML}</div>
            <div class="mt-inline-row">
              <label class="input-hit"><input class="mono" data-sm-add-model-input autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="${esc(tx("sm.addModelPh", null, "手动输入模型名，例如 gpt-luna-mini"))}"></label>
              <button type="button" class="btn small" data-sm-add-model>${esc(tx("sm.addModelBtn", null, "添加模型"))}</button>
            </div>
          </div>
          <div class="mt-safety-note">
            <span>${esc(tx("sm.safetyNote", null, "API Key 仅保存在本机且不回显；删除提供方后，引用它的规则会停用并标为未绑定。"))}</span>
          </div>
          ${testBox}
          <div class="mt-actions">
            <button type="button" class="btn primary small" data-sm-save>${esc(tx("sm.saveBtn", null, "保存提供方"))}</button>
            <button type="button" class="btn small" data-sm-test aria-label="${esc(tx("sm.testBtn", null, "连通测试"))}"><span class="narrow-hide">${esc(tx("sm.testBtn", null, "连通测试"))}</span><span class="narrow-only">${esc(tx("sm.testBtnShort", null, "连通测试"))}</span></button>
            ${!d.isNew && d.id ? `<button type="button" class="btn small danger" data-sm-del aria-label="${esc(tx("sm.delBtn", null, "删除提供方"))}"><span class="narrow-hide">${esc(tx("sm.delBtn", null, "删除提供方"))}</span><span class="narrow-only">${esc(tx("sm.delBtnShort", null, "删除提供方"))}</span></button>` : ""}
          </div>
        </div>
      </div>
    </section>${renderFailoverCard(state, deps)}`;
  }

  function createController(deps) {
    const state = {
      loaded: false,
      loading: false,
      providers: [],
      refCounts: {},
      failoverRefCounts: {},
      failover: defaultFailoverView(),
      failoverProbes: {},
      draft: null,
      fetchedModelsByKey: {},
      modelPickerOpen: false,
      modelSearch: "",
      fetchError: "",
      testResult: null,
      machines: [],
      defaultMachine: undefined,
      machine: "",
      machineInitialized: false,
    };
    let hostEl = null;

    function syncDraftFromDOM() {
      if (!hostEl || !state.draft) return;
      const nameEl = hostEl.querySelector('[data-sm-field="name"]');
      const protoEl = hostEl.querySelector('[data-sm-field="protocol"]');
      const urlEl = hostEl.querySelector('[data-sm-field="base_url"]');
      const proxyEl = hostEl.querySelector('[data-sm-field="proxy_url"]');
      const keyEl = hostEl.querySelector('[data-sm-field="api_key"]');
      if (nameEl) state.draft.name = nameEl.value;
      if (protoEl) state.draft.protocol = protoEl.value;
      if (urlEl) state.draft.base_url = urlEl.value;
      if (proxyEl) state.draft.proxy_url = proxyEl.value;
      if (keyEl) state.draft.api_key = keyEl.value;
    }

    const SM_FOCUS_ATTRS = [
      "data-sm-pick", "data-sm-model-opt", "data-sm-def-model", "data-sm-field",
      "data-sm-model-toggle", "data-sm-machine", "data-sm-clear-key", "data-sm-add-model", "data-sm-new",
      "data-sm-fb-enabled", "data-sm-fb-backoff", "data-sm-fb-auto", "data-sm-fb-action",
    ];

    function draw() {
      if (!hostEl || !hostEl.isConnected) return;
      const html = renderPanel(state, deps);
      if (hostEl._smHtml !== html) {
        const restore = globalThis.duomuViewState?.captureViewState(hostEl, {
          scroll: [".mt-msel-list"],
          focusAttrs: SM_FOCUS_ATTRS,
        });
        hostEl._smHtml = html;
        hostEl.innerHTML = html;
        if (typeof deps?.enhance === "function" && typeof hostEl.querySelectorAll === "function") {
          hostEl.querySelectorAll("select").forEach((sel) => deps.enhance(sel));
        }
        restore?.();
      }
      syncExtStatusTakeoverNote(hostEl, state);
    }

    let saveInFlight = false;
    let queuedSavePolicy = null;

    async function saveFailoverPolicy(nextPolicy) {
      if (saveInFlight) {
        queuedSavePolicy = nextPolicy;
        return;
      }
      saveInFlight = true;
      let current = nextPolicy;
      try {
        while (current) {
          const payload = {
            ...current,
            version: state.failover?.policy?.version ?? current.version,
          };
          queuedSavePolicy = null;
          try {
            const res = await deps.api("/api/ext/small-model/failover", { body: { policy: payload } });
            if (res?.failover) state.failover = normalizeFailoverView(res.failover);
            if (res?.failover_ref_counts) state.failoverRefCounts = res.failover_ref_counts;
            draw();
          } catch (err) {
            queuedSavePolicy = null;
            if (err?.status === 409 || err?.data?.code === "conflict") {
              if (err?.data?.failover) {
                state.failover = normalizeFailoverView(err.data.failover);
              } else {
                try {
                  const latest = await deps.api("/api/ext/small-model/failover");
                  if (latest?.failover) state.failover = normalizeFailoverView(latest.failover);
                } catch {}
              }
              deps.toast(tx("sm.fbConflictToast", null, "备用通道已在其他设备更新，已自动刷新"), "attn");
              draw();
              return;
            }
            deps.toast(err?.message || "保存失败", "attn");
            try {
              const latest = await deps.api("/api/ext/small-model/failover");
              if (latest?.failover) state.failover = normalizeFailoverView(latest.failover);
            } catch {}
            draw();
            return;
          }
          current = queuedSavePolicy;
        }
      } finally {
        saveInFlight = false;
      }
    }

    function nextFailoverPolicyCopy() {
      const pol = normalizeFailoverView(state.failover).policy;
      return {
        version: pol.version,
        enabled: pol.enabled,
        base_cooldown_minutes: pol.base_cooldown_minutes,
        auto_restore: pol.auto_restore,
        chain: (pol.chain || []).map((s) => ({ ...s })),
      };
    }

    function makeSlotId() {
      if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
        return "fb_" + Array.from(crypto.getRandomValues(new Uint32Array(2))).join("_");
      }
      return "fb_" + Date.now() + "_" + Math.floor(Math.random() * 1e6);
    }

    async function refresh(force = false) {
      if (state.loading) return;
      if (state.loaded && !force) {
        draw();
        return;
      }
      state.loading = true;
      try {
        const res = await deps.api("/api/ext/small-model/providers");
        state.providers = res.providers || [];
        state.refCounts = res.ref_counts || {};
        state.failoverRefCounts = res.failover_ref_counts || {};
        if (res.failover) state.failover = normalizeFailoverView(res.failover);
        state.machines = Array.isArray(res.machines) ? res.machines : [];
        state.defaultMachine = typeof res.default_machine === "string" ? res.default_machine : "";
        state.machine = resolveMachineOnLoad(state.machine, state.defaultMachine, state.machines, state.machineInitialized);
        state.machineInitialized = true;
        state.loaded = true;
        if (state.draft && !state.draft.isNew) {
          const found = state.providers.find((p) => p.id === state.draft.id);
          state.draft = found ? makeDraftProvider(found) : (state.providers[0] ? makeDraftProvider(state.providers[0]) : null);
        } else if (!state.draft && state.providers.length) {
          state.draft = makeDraftProvider(state.providers[0]);
        }
      } catch (err) {
        deps.toast(err.message, "attn");
      } finally {
        state.loading = false;
        draw();
      }
    }

    function bind(el, opts = {}) {
      if (!el) return;
      const sameHost = hostEl === el;
      hostEl = el;
      if (!sameHost) delete hostEl._smHtml;
      draw();
      if (!el._smWired) {
        el._smWired = true;
        const closePickerInPlace = () => {
          state.modelPickerOpen = false;
          const pop = hostEl?.querySelector?.("[data-sm-model-pop]");
          const trig = hostEl?.querySelector?.("[data-sm-model-toggle]");
          if (pop) pop.hidden = true;
          if (trig) trig.setAttribute("aria-expanded", "false");
          if (hostEl) delete hostEl._smHtml;
        };
        const closePickerIfOutside = (e) => {
          if (!state.modelPickerOpen || !hostEl || !hostEl.isConnected) return;
          if (!e.target?.closest?.("[data-sm-model-picker]")) {
            closePickerInPlace();
          }
        };
        const closePickerOnEsc = (e) => {
          if (e.key === "Escape" && state.modelPickerOpen && hostEl && hostEl.isConnected) {
            closePickerInPlace();
            hostEl.querySelector("[data-sm-model-toggle]")?.focus?.({ preventScroll: true });
          }
        };
        if (typeof document !== "undefined" && document.addEventListener) {
          document.addEventListener("mousedown", closePickerIfOutside);
          document.addEventListener("keydown", closePickerOnEsc);
        }
        el.addEventListener("input", (e) => {
          const searchEl = e.target.closest?.("[data-sm-model-search]");
          if (searchEl) {
            state.modelSearch = searchEl.value || "";
            const listEl = el.querySelector(".mt-msel-list");
            if (listEl && state.draft) {
              const draftKey = state.draft.isNew ? "__new" : (state.draft.id || "__new");
              const fetched = state.fetchedModelsByKey?.[draftKey] || [];
              const candidates = [...new Set([...(state.draft.models || []), ...fetched])];
              const q = state.modelSearch.trim().toLowerCase();
              const vis = q ? candidates.filter((m) => m.toLowerCase().includes(q)) : candidates;
              listEl.innerHTML = vis.length
                ? vis.map((m) => {
                  const checked = (state.draft.models || []).includes(m);
                  return `<button type="button" role="option" aria-selected="${checked}" class="mt-msel-opt${checked ? " on" : ""}" data-sm-model-opt="${esc(m)}">
                    <span class="mt-msel-box" aria-hidden="true">${checked ? "✓" : ""}</span>
                    <span class="mono mt-msel-name">${esc(m)}</span>
                  </button>`;
                }).join("")
                : `<div class="mt-msel-empty">${esc(tx("sm.modelPickerEmpty", null, "暂无候选模型，可点击「拉取模型」或在下方手动添加"))}</div>`;
              delete hostEl._smHtml;
            }
          }
        });
        el.addEventListener("change", (e) => {
          const fbEnabled = e.target.closest?.("[data-sm-fb-enabled]");
          if (fbEnabled) {
            const next = nextFailoverPolicyCopy();
            next.enabled = !!fbEnabled.checked;
            state.failover.policy = next;
            draw();
            void saveFailoverPolicy(next);
            return;
          }
          const fbBackoff = e.target.closest?.("[data-sm-fb-backoff]");
          if (fbBackoff) {
            const next = nextFailoverPolicyCopy();
            next.base_cooldown_minutes = Number(fbBackoff.value) || 15;
            state.failover.policy = next;
            draw();
            void saveFailoverPolicy(next);
            return;
          }
          const fbAuto = e.target.closest?.("[data-sm-fb-auto]");
          if (fbAuto) {
            const next = nextFailoverPolicyCopy();
            next.auto_restore = fbAuto.value === "auto";
            state.failover.policy = next;
            draw();
            void saveFailoverPolicy(next);
            return;
          }
          const fbField = e.target.closest?.("[data-sm-fb-field]");
          if (fbField) {
            const row = fbField.closest?.("[data-sm-fb-row]");
            const slotId = row?.dataset?.smFbRow;
            const next = nextFailoverPolicyCopy();
            const slot = next.chain.find((s) => s.id === slotId);
            if (!slot) return;
            const key = fbField.dataset.smFbField;
            if (key === "enabled") {
              slot.enabled = !!fbField.checked;
            } else if (key === "provider_id") {
              slot.provider_id = fbField.value || "";
              const prov = state.providers.find((p) => p.id === slot.provider_id);
              slot.model = pickDefaultModelForProvider(prov);
              delete state.failoverProbes[slot.id];
            } else if (key === "model") {
              slot.model = fbField.value || "";
              delete state.failoverProbes[slot.id];
            }
            state.failover.policy = next;
            draw();
            void saveFailoverPolicy(next);
            return;
          }
          const machineEl = e.target.closest?.("[data-sm-machine]");
          if (machineEl) {
            state.machine = machineEl.value || "";
            state.fetchError = "";
            state.testResult = null;
            draw();
            return;
          }
          const field = e.target.closest("[data-sm-field]");
          if (field && state.draft) {
            state.draft[field.dataset.smField] = field.value;
            if (field.dataset.smField === "protocol") {
              state.testResult = null;
              draw();
            }
          }
        });
        el.addEventListener("click", async (e) => {
          const btn = e.target.closest("button");
          if (!btn) return;
          if (btn.dataset?.smFbAction) {
            const action = btn.dataset.smFbAction;
            if (action === "check") {
              const pol = nextFailoverPolicyCopy();
              deps.busy(btn, true, tx("fallback.probing", null, "检测中…"));
              try {
                const res = await deps.api("/api/ext/small-model/failover/probe", {
                  body: { policy: pol, machine: state.machine || "" },
                });
                const map = {};
                for (const item of res?.chain || []) {
                  if (item?.id) map[item.id] = item;
                }
                state.failoverProbes = map;
                if (res?.failover) state.failover = normalizeFailoverView(res.failover);
                deps.toast(tx("fallback.checked", null, "检测完成"));
                draw();
              } catch (err) {
                deps.toast(err?.message || tx("fallback.checkFailed", null, "检测失败"), "attn");
              } finally {
                deps.busy(btn, false);
              }
              return;
            }
            if (action === "add") {
              const next = nextFailoverPolicyCopy();
              if (next.chain.length >= MAX_FAILOVER_SLOTS) return;
              const readyProvs = state.providers.filter((p) => p.has_api_key && Array.isArray(p.models) && p.models.length > 0);
              if (!readyProvs.length) {
                deps.toast(tx("sm.fbNoReadyProvider", null, "请先为至少一个提供方配置 API Key 和模型"), "attn");
                return;
              }
              const used = new Set(next.chain.map((s) => `${s.provider_id}\0${s.model}`));
              let chosenProv = readyProvs[0];
              let chosenModel = pickDefaultModelForProvider(chosenProv);
              outer: for (const p of readyProvs) {
                const ordered = [pickDefaultModelForProvider(p), ...p.models.filter((m) => m !== pickDefaultModelForProvider(p))];
                for (const m of ordered) {
                  if (m && !used.has(`${p.id}\0${m}`)) {
                    chosenProv = p;
                    chosenModel = m;
                    break outer;
                  }
                }
              }
              next.chain.push({
                id: makeSlotId(),
                enabled: true,
                provider_id: chosenProv.id,
                model: chosenModel,
              });
              state.failover.policy = next;
              draw();
              await saveFailoverPolicy(next);
              return;
            }
            const row = btn.closest?.("[data-sm-fb-row]");
            const slotId = row?.dataset?.smFbRow;
            const next = nextFailoverPolicyCopy();
            const idx = next.chain.findIndex((s) => s.id === slotId);
            if (idx < 0) return;
            if (action === "up" && idx > 0) {
              [next.chain[idx - 1], next.chain[idx]] = [next.chain[idx], next.chain[idx - 1]];
              state.failover.policy = next;
              draw();
              await saveFailoverPolicy(next);
              return;
            }
            if (action === "down" && idx < next.chain.length - 1) {
              [next.chain[idx], next.chain[idx + 1]] = [next.chain[idx + 1], next.chain[idx]];
              state.failover.policy = next;
              draw();
              await saveFailoverPolicy(next);
              return;
            }
            if (action === "remove") {
              const n = idx + 1;
              if (!await deps.ask({ title: tx("fallback.remove", { n }, `删除备用 #${n}`), warn: true })) return;
              next.chain.splice(idx, 1);
              delete state.failoverProbes[slotId];
              state.failover.policy = next;
              draw();
              await saveFailoverPolicy(next);
              return;
            }
          }
          if (btn.hasAttribute("data-sm-fb-probe-primary") || btn.hasAttribute("data-sm-fb-restore")) {
            const isRestore = btn.hasAttribute("data-sm-fb-restore");
            const pid = btn.dataset?.smFbPid || "";
            const model = btn.dataset?.smFbModel || "";
            if (!pid || !model) return;
            const endpoint = isRestore ? "/api/ext/small-model/failover/restore" : "/api/ext/small-model/failover/probe-primary";
            deps.busy(btn, true, tx("fallback.probing", null, "检测中…"));
            try {
              const res = await deps.api(endpoint, {
                body: { provider_id: pid, model, machine: state.machine || "" },
              });
              if (res?.failover) state.failover = normalizeFailoverView(res.failover);
              const prov = state.providers.find((p) => p.id === pid);
              const primaryLabel = `${providerDisplayName(prov) || pid} / ${model}`;
              if (res?.restored || res?.status === "healthy") {
                deps.toast(tx("sm.fbRestoredToast", { primary: primaryLabel }, `已切回主通道：${primaryLabel}`));
              } else if (res?.status === "limited") {
                const at = recoveryDateLabel(res.cooldown_end);
                deps.toast(at ? tx("fallback.primaryLimitedUntil", { at }, `主通道仍在冷却至 ${at}`) : tx("fallback.primaryLimited", null, "主通道仍在限流冷却中"), "attn");
              } else {
                deps.toast(res?.error_summary || tx("fallback.checkFailed", null, "检测失败"), "attn");
              }
              draw();
            } catch (err) {
              deps.toast(err?.message || tx("fallback.checkFailed", null, "检测失败"), "attn");
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-sm-model-toggle") && state.draft) {
            syncDraftFromDOM();
            state.modelPickerOpen = !state.modelPickerOpen;
            draw();
            if (state.modelPickerOpen) el.querySelector("[data-sm-model-search]")?.focus?.({ preventScroll: true });
            return;
          }
          if (btn.dataset.smModelOpt && state.draft) {
            syncDraftFromDOM();
            const m = btn.dataset.smModelOpt;
            const cur = state.draft.models || [];
            if (cur.includes(m)) {
              state.draft.models = cur.filter((x) => x !== m);
              if (state.draft.default_model === m) state.draft.default_model = state.draft.models[0] || "";
            } else {
              state.draft.models = [...cur, m];
              if (!state.draft.default_model) state.draft.default_model = m;
            }
            state.fetchError = "";
            state.testResult = null;
            state.modelPickerOpen = true;
            draw();
            return;
          }
          if (btn.hasAttribute("data-sm-new")) {
            syncDraftFromDOM();
            state.draft = makeDraftProvider(null);
            state.modelPickerOpen = false;
            state.modelSearch = "";
            state.fetchError = "";
            state.testResult = null;
            draw();
            el.querySelector('[data-sm-field="name"]')?.focus({ preventScroll: true });
            return;
          }
          if (btn.dataset.smPick) {
            syncDraftFromDOM();
            const pid = btn.dataset.smPick;
            if (pid !== "__new") {
              const found = state.providers.find((p) => p.id === pid);
              if (found) {
                state.draft = makeDraftProvider(found);
                state.modelPickerOpen = false;
                state.modelSearch = "";
                state.fetchError = "";
                state.testResult = null;
                draw();
              }
            }
            return;
          }
          if (btn.hasAttribute("data-sm-clear-key") && state.draft) {
            syncDraftFromDOM();
            state.draft.clear_api_key = true;
            state.draft.api_key = "";
            draw();
            return;
          }
          if (btn.dataset.smDefModel && state.draft) {
            syncDraftFromDOM();
            state.draft.default_model = btn.dataset.smDefModel;
            draw();
            return;
          }
          if (btn.dataset.smRmModel && state.draft) {
            syncDraftFromDOM();
            const m = btn.dataset.smRmModel;
            state.draft.models = (state.draft.models || []).filter((x) => x !== m);
            if (state.draft.default_model === m) state.draft.default_model = state.draft.models[0] || "";
            draw();
            return;
          }
          if (btn.hasAttribute("data-sm-add-model") && state.draft) {
            syncDraftFromDOM();
            const inp = el.querySelector("[data-sm-add-model-input]");
            const m = (inp?.value || "").trim();
            if (!m) return;
            if (!state.draft.models.includes(m)) state.draft.models.push(m);
            if (!state.draft.default_model) state.draft.default_model = m;
            state.fetchError = "";
            if (inp) inp.value = "";
            draw();
            return;
          }
          if (btn.hasAttribute("data-sm-fetch-models") && state.draft) {
            syncDraftFromDOM();
            const draftKey = state.draft.isNew ? "__new" : (state.draft.id || "__new");
            state.fetchError = "";
            deps.busy(btn, true, tx("sm.fetchingModels", null, "拉取中…"));
            try {
              const res = await deps.api("/api/ext/small-model/fetch-models", {
                body: {
                  provider_id: state.draft.isNew ? "" : state.draft.id,
                  machine: state.machine || "",
                  protocol: state.draft.protocol,
                  base_url: state.draft.base_url,
                  proxy_url: state.draft.proxy_url,
                  api_key: state.draft.api_key,
                },
              });
              const fetched = [...new Set((res.models || []).map((x) => String(x || "").trim()).filter(Boolean))];
              state.fetchedModelsByKey[draftKey] = fetched;
              if (!fetched.length) {
                const msg = tx("sm.fetchModelsEmpty", null, "接口返回空模型列表，可在下方手动添加");
                state.fetchError = msg;
                state.modelPickerOpen = false;
                deps.toast(msg, "attn");
              } else {
                state.modelSearch = "";
                state.modelPickerOpen = true;
                deps.toast(tx("sm.fetchModelsDone", { n: fetched.length }, `已拉取 ${fetched.length} 个候选模型，请在下拉列表中勾选`));
              }
              draw();
            } catch (err) {
              const msg = tx("sm.fetchModelsFail", { err: err.message }, `拉取模型失败：${err.message}。可在下方手动输入模型名。`);
              state.fetchError = msg;
              state.modelPickerOpen = false;
              deps.toast(err.message, "attn");
              draw();
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-sm-test") && state.draft) {
            syncDraftFromDOM();
            deps.busy(btn, true, tx("sm.testing", null, "测试中…"));
            try {
              const model = state.draft.default_model || state.draft.models?.[0] || "";
              const res = await deps.api("/api/ext/small-model/test", {
                body: {
                  provider_id: state.draft.isNew ? "" : state.draft.id,
                  machine: state.machine || "",
                  protocol: state.draft.protocol,
                  base_url: state.draft.base_url,
                  proxy_url: state.draft.proxy_url,
                  model,
                  api_key: state.draft.api_key,
                },
              });
              if (res.ok) {
                const replyPart = res.reply ? ` · ${res.reply}` : "";
                state.testResult = { ok: true, text: tx("sm.testOk", { ms: res.latency_ms ?? 0, reply: replyPart }, `连通成功 · ${res.latency_ms ?? 0}ms${replyPart}`) };
              } else {
                state.testResult = { ok: false, text: tx("sm.testFail", { err: res.error || "error" }, `连通失败：${res.error || "error"}`) };
              }
              draw();
            } catch (err) {
              state.testResult = { ok: false, text: tx("sm.testFail", { err: err.message }, `连通失败：${err.message}`) };
              draw();
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-sm-save") && state.draft) {
            syncDraftFromDOM();
            deps.busy(btn);
            try {
              const res = await deps.api("/api/ext/small-model/providers", {
                body: {
                  id: state.draft.isNew ? "" : state.draft.id,
                  name: state.draft.name,
                  protocol: state.draft.protocol,
                  base_url: state.draft.base_url,
                  proxy_url: state.draft.proxy_url,
                  models: state.draft.models,
                  default_model: state.draft.default_model,
                  api_key: state.draft.api_key,
                  clear_api_key: state.draft.clear_api_key,
                },
              });
              state.providers = res.providers || [];
              state.refCounts = res.ref_counts || {};
              if (res.failover_ref_counts) state.failoverRefCounts = res.failover_ref_counts;
              if (res.failover) state.failover = normalizeFailoverView(res.failover);
              state.draft = makeDraftProvider(res.provider);
              state.modelPickerOpen = false;
              state.modelSearch = "";
              state.fetchError = "";
              state.testResult = null;
              deps.toast(tx("sm.savedToast", null, "提供方已保存"));
              deps.onChange?.();
              draw();
            } catch (err) {
              deps.toast(err.message, "attn");
            } finally {
              deps.busy(btn, false);
            }
            return;
          }
          if (btn.hasAttribute("data-sm-del") && state.draft && !state.draft.isNew && state.draft.id) {
            const p = state.draft;
            const refs = Number(state.refCounts[p.id] || 0);
            const fbRefs = Number(state.failoverRefCounts[p.id] || 0);
            const delText = refs > 0 && fbRefs > 0
              ? tx("sm.delAskTextRefsAndFb", { rules: refs, fb: fbRefs }, `当前有 ${refs} 条消息回复规则和 ${fbRefs} 条备用通道引用此提供方。删除后它们将标为「未绑定」，不会静默切换其他网关。`)
              : refs > 0
                ? tx("sm.delAskTextRefs", { n: refs }, `当前有 ${refs} 条消息回复规则引用此提供方。删除后这些规则将显式标为「未绑定」并暂停判别，不会静默切换其他网关。`)
                : fbRefs > 0
                  ? tx("sm.delAskTextFb", { fb: fbRefs }, `当前有 ${fbRefs} 条备用通道引用此提供方。删除后对应备用槽位将标为「未绑定」，不会静默切换其他网关。`)
                  : tx("sm.delAskText", null, "将删除该提供方及其本地密钥。");
            const ok = await deps.ask({
              title: tx("sm.delAskTitle", { name: p.name || p.id }, `删除提供方「${p.name || p.id}」？`),
              text: delText,
              ok: tx("sm.delBtn", null, "删除提供方"),
              warn: true,
            });
            if (!ok) return;
            deps.busy(btn);
            try {
              const res = await deps.api(`/api/ext/small-model/providers/${encodeURIComponent(p.id)}/delete`, { body: {} });
              state.providers = res.providers || [];
              state.refCounts = res.ref_counts || {};
              if (res.failover_ref_counts) state.failoverRefCounts = res.failover_ref_counts;
              if (res.failover) state.failover = normalizeFailoverView(res.failover);
              state.draft = state.providers[0] ? makeDraftProvider(state.providers[0]) : null;
              state.testResult = null;
              const affRules = Number(res.affected_rules || 0);
              const affFb = Number(res.affected_failover_slots || 0);
              const delToast = affRules > 0 && affFb > 0
                ? tx("sm.deletedRefsAndFbToast", { rules: affRules, fb: affFb }, `已删除提供方：${affRules} 条规则、${affFb} 条备用通道已标为未绑定`)
                : affRules > 0
                  ? tx("sm.deletedRefsToast", { n: affRules }, `已删除提供方：${affRules} 条引用规则已标为未绑定`)
                  : affFb > 0
                    ? tx("sm.deletedFbToast", { fb: affFb }, `已删除提供方：${affFb} 条备用通道已标为未绑定`)
                    : tx("sm.deletedToast", null, "已删除提供方");
              deps.toast(delToast);
              deps.onChange?.();
              draw();
            } catch (err) {
              deps.toast(err.message, "attn");
            } finally {
              deps.busy(btn, false);
            }
          }
        });
      }
      if (!opts.skipFetch && (!sameHost || !state.loaded)) refresh(!state.loaded);
    }

    return { bind, refresh, draw, syncDraft: syncDraftFromDOM, state };
  }

  window.duomuSmallModel = { PROTOCOLS, protoShort, makeDraftProvider, providerDisplayName, renderPanel, createController, machineOptionsHTML, resolveMachineOnLoad };
})();
