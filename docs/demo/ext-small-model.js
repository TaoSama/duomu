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

  function formatTestResultText(result) {
    if (!result) return "";
    if (result.ok) {
      if (typeof result.latency_ms === "number") {
        const replyPart = result.reply ? ` · ${result.reply}` : "";
        return tx("sm.testOk", { ms: result.latency_ms, reply: replyPart }, `连通成功 · ${result.latency_ms}ms${replyPart}`);
      }
      return result.text || "";
    }
    if (result.rawError != null) {
      const errText = result.rawError ? (globalThis.DuomuI18n?.localizeServerText?.(result.rawError) ?? result.rawError) : "error";
      return tx("sm.testFail", { err: errText }, `连通失败：${errText}`);
    }
    return result.text || "";
  }

  function renderPanel(state) {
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
      ? `<div class="mt-test-status ${state.testResult.ok ? "ok" : "bad"}" role="status">${esc(formatTestResultText(state.testResult))}</div>`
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
                <input type="password" autocomplete="new-password" data-sm-field="api_key" placeholder="${esc(keyPh)}">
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
    </section>`;
  }

  function createController(deps) {
    const state = {
      loaded: false,
      loading: false,
      providers: [],
      refCounts: {},
      failoverRefCounts: {},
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
    ];

    function draw() {
      if (!hostEl || !hostEl.isConnected) return;
      const html = renderPanel(state);
      // A key that is typed but not saved counts as a change, but stays out of the markup.
      const typedKey = state.draft?.api_key || "", drawn = `${html}\0${typedKey}`;
      if (hostEl._smHtml === drawn) return;
      const restore = globalThis.duomuViewState?.captureViewState(hostEl, {
        scroll: [".mt-msel-list"],
        focusAttrs: SM_FOCUS_ATTRS,
      });
      hostEl._smHtml = drawn;
      hostEl.innerHTML = html;
      const keyEl = hostEl.querySelector('[data-sm-field="api_key"]');
      if (keyEl) keyEl.value = typedKey;
      restore?.();
    }

    function adoptProviders(res) {
      state.providers = res.providers || [];
      state.refCounts = res.ref_counts || {};
      state.failoverRefCounts = res.failover_ref_counts || {};
    }
    // Reads the list again for the other cards. The form and what is typed in it stay.
    async function reloadProviders() {
      if (!state.loaded) return;
      const before = state.providers;
      const res = await deps.api("/api/ext/small-model/providers");
      // A save or removal made here meanwhile is newer than this answer.
      if (state.providers === before) adoptProviders(res);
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
        adoptProviders(res);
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
        deps.onProviders?.();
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
              }
              draw();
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
                state.testResult = { ok: true, latency_ms: res.latency_ms ?? 0, reply: res.reply || "" };
              } else {
                state.testResult = { ok: false, rawError: res.error || "" };
              }
              draw();
            } catch (err) {
              state.testResult = { ok: false, rawError: err.message || "error" };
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
              adoptProviders(res);
              state.draft = makeDraftProvider(res.provider);
              state.modelPickerOpen = false;
              state.modelSearch = "";
              state.fetchError = "";
              state.testResult = null;
              deps.toast(tx("sm.savedToast", null, "提供方已保存"));
              deps.onChange?.();
              deps.onProviders?.({ changed: true });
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
              adoptProviders(res);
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
              deps.onProviders?.({ changed: true });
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

    return { bind, refresh, reloadProviders, draw, syncDraft: syncDraftFromDOM, state };
  }

  window.duomuSmallModel = { PROTOCOLS, protoShort, makeDraftProvider, providerDisplayName, renderPanel, createController, machineOptionsHTML, resolveMachineOnLoad };
})();
