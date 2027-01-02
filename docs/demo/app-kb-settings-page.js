duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openKBSettings() { return openKBSettings; },
    get mountKBSettingsPanel() { return mountKBSettingsPanel; },
    get stopKBSettingsPoll() { return stopKBSettingsPoll; },
  };

  const { esc, ico } = shared;
  const tt = (key, fallback, vars) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback;
  const SETTINGS_HASH = "#/auto/hooks/ext/kb";
  const SETTINGS_POLL_INTERVAL_MS = 2500;

  function openKBSettings() {
    if (location.hash === SETTINGS_HASH) return;
    shared.pushHash(SETTINGS_HASH);
    shared.route();
  }

  function generalCardHTML(data) {
    return `<section class="card set-sec" id="kb-sets-general">
      <header><div><h4>${ico("sliders-horizontal")}${esc(tt("kb.settingsGeneral", "通用"))}</h4></div></header>
      ${shared.kbPlacementHTML()}
      <div class="kb-set-row set-row set-row-flush">
        <div class="set-row-main">
          <b class="set-row-title">${esc(tt("kb.autoFade", "自动淡出久未用条目"))}</b>
          <div class="set-row-ctrl">
            <button type="button" id="kb-auto-fade" class="switch" role="switch"
              aria-checked="${data?.settings?.auto_fade !== false}"
              aria-label="${esc(tt("kb.autoFade", "自动淡出久未用条目"))}"></button>
          </div>
        </div>
        <small class="set-row-desc">${esc(tt("kb.autoFadeDesc", "超过 60 天未被检索或引用的档案自动收纳进「久未用」折叠区。"))}</small>
      </div>
    </section>`;
  }

  let activeMount, activeModelPoll;
  function stopKBSettingsPoll() {
    activeModelPoll?.stop();
    activeModelPoll = null;
    shared.stopKBGroupPoll?.();
    activeMount = null;
  }

  async function mountKBSettingsPanel(mount) {
    if (mount === activeMount) return;
    stopKBSettingsPoll();
    activeMount = mount;
    const live = () => activeMount === mount && mount.isConnected;
    let data;
    try {
      data = await shared.loadKBSettingsCard();
    } catch (err) {
      if (!live()) return;
      mount.innerHTML = `<div class="card set-sec"><p class="ext-warn" role="alert">${esc(err.message)}</p>
        <button type="button" class="btn small">${esc(tt("kb.retry", "重试"))}</button></div>`;
      mount.querySelector("button").addEventListener("click", () => {
        stopKBSettingsPoll();
        void mountKBSettingsPanel(mount);
      });
      return;
    }
    if (!live()) return;
    mount.innerHTML = `${generalCardHTML(data)}
      ${modelCardHTML()}
      ${shared.kbGroupCardHTML()}
      <div id="kb-rules-mount"></div>`;
    globalThis.DuomuI18n?.applyDOM(mount);
    const refreshPlacement = shared.bindKBPlacement(mount.querySelector("#kb-placement"), data);
    const fade = mount.querySelector("#kb-auto-fade");
    function refreshSettings(current) {
      if (!live()) return;
      refreshPlacement(current);
      if (!fade.disabled) fade.setAttribute("aria-checked", String(current?.settings?.auto_fade !== false));
    }
    fade.addEventListener("click", async () => {
      const previous = fade.getAttribute("aria-checked");
      const next = previous !== "true";
      fade.setAttribute("aria-checked", String(next));
      fade.disabled = true;
      try {
        data = await shared.postKBSettings({ auto_fade: next });
        shared.toast?.(tt("kb.saved", "已保存"));
      } catch (err) {
        shared.toast?.(err.message, "attn");
        fade.setAttribute("aria-checked", previous);
        if (err.status === 409) {
          try {
            data = await shared.loadKBSettingsCard({ fresh: true });
          } catch (loadErr) {
            shared.toast?.(loadErr.message, "attn");
          }
        }
      } finally {
        fade.disabled = false;
        refreshSettings(data);
      }
    });
    refreshSettings(data);
    void hydrateModelCard(mount.querySelector("#kb-model-card"), data, refreshSettings);
    void shared.hydrateKBGroupCard(mount.querySelector("#kb-group-card"));
    await shared.hydrateKBRules(mount.querySelector("#kb-rules-mount"));
  }

  const generationErrors = new Map([
    ["unauthorized", ["kb.generationFailureUnauthorized", "模型服务身份验证失败"]],
    ["forbidden", ["kb.generationFailureForbidden", "模型服务拒绝访问"]],
    ["rate_limited", ["kb.generationFailureRateLimited", "模型服务限流"]],
    ["machine_offline", ["kb.generationFailureMachineOffline", "运行整理的电脑离线"]],
    ["timeout", ["kb.generationFailureTimeout", "请求超时"]],
    ["network_error", ["kb.generationFailureNetwork", "与模型服务的网络连接失败"]],
    ["model_not_found", ["kb.generationFailureModelNotFound", "模型不存在"]],
    ["upstream_not_found", ["kb.generationFailureUpstreamNotFound", "模型服务地址或资源不存在"]],
    ["upstream_http_error", ["kb.generationFailureUpstreamHTTP", "模型服务返回错误"]],
    ["invalid_json", ["kb.generationFailureInvalidJSON", "模型服务返回的 JSON 无效"]],
    ["invalid_result", ["kb.generationFailureInvalidResult", "模型结果未通过校验"]],
    ["project_refresh_invalid_fields", ["kb.projectRefreshInvalidFields", "模型返回的项目字段格式不正确"]],
    ["project_refresh_empty_summary", ["kb.projectRefreshEmptySummary", "模型返回的项目摘要为空"]],
  ]);

  function recentGenerationFailure(generation) {
    const { last_error_code: code, last_error_at: at, last_error_http_status: httpStatus } = generation;
    if (!code || !Number.isSafeInteger(at) || at <= 0) return "";
    let reason = tt(...(generationErrors.get(code) || ["kb.generationFailureUnknown", "原因未记录"]));
    if (Number.isInteger(httpStatus) && httpStatus >= 400 && httpStatus <= 599) {
      reason = tt("kb.generationFailureHTTP", "{reason}（HTTP {status}）", { reason, status: httpStatus });
    }
    return " · " + tt("kb.generationRecentFailure", "最近一次整理失败 · {reason} · {time}", {
      reason, time: shared.fullTime(at * 1000),
    });
  }

  function modelCardHTML() {
    return `<section class="card set-sec" id="kb-model-card">
      <header><div><h4>${ico("cpu")}${esc(tt("kb.secModel", "整理模型"))}</h4>
        <p>${esc(tt("kb.modelDisclosure", "保存后，符合采集规则的档案内容将发送给所选提供方，用于生成摘要、知识主题和项目。"))}</p></div></header>
      <div class="set-grid set-row-fields set-row-divided">
        <label class="set-row-field"><span class="set-row-key" id="kb-model-provider-label">${esc(tt("kb.modelProvider", "提供方"))}</span><span class="set-row-val"><select id="kb-model-provider" disabled></select></span></label>
        <label class="set-row-field"><span class="set-row-key" id="kb-model-name-label">${esc(tt("kb.modelName", "模型"))}</span><span class="set-row-val"><select id="kb-model-name" disabled></select></span></label>
      </div>
      <div class="kb-set-status set-row-field">
        <span class="kb-model-status" role="status"></span>
        <span class="set-row-acts">
          <button type="button" class="btn small" id="kb-model-retry" hidden>${esc(tt("kb.retry", "重试"))}</button>
          <button type="button" class="btn small primary" id="kb-model-save" disabled>${esc(tt("kb.saveModel", "保存模型"))}</button>
        </span>
      </div>
    </section>`;
  }

  async function hydrateModelCard(root, data, updatePlacement) {
    const api = shared.kbAPI;
    const pollController = { active: true, timer: 0, stop() { this.active = false; clearTimeout(this.timer); } };
    activeModelPoll = pollController;
    const live = () => pollController.active && root.isConnected;
    const provider = root.querySelector("#kb-model-provider");
    const model = root.querySelector("#kb-model-name");
    const save = root.querySelector("#kb-model-save");
    const retry = root.querySelector("#kb-model-retry");
    const status = root.querySelector(".kb-model-status");
    let providers = [], loadingProviders = false, saving = false, error = "", pollError = "";
    let providersLoaded = false;
    let cfg = data?.settings || {};
    let editSettings;
    let providerOptions, modelOptions;
    const option = (value, label, disabled = false) =>
      `<option value="${esc(value)}"${disabled ? " disabled" : ""}>${esc(label)}</option>`;
    const unavailable = (value) => tt("kb.modelUnavailableOption", "{name}（已失效）", { name: value });
    const modelsFor = (id) => providers.find((entry) => entry.id === id)?.models || [];

    function drawChoices(id, name) {
      const choices = modelsFor(id);
      const providerHTML = option("", tt("kb.modelPickProvider", "选择提供方")) +
        providers.map((entry) => option(entry.id, window.duomuSmallModel?.providerDisplayName?.(entry) || entry.name || entry.id)).join("") +
        (id && !providers.some((entry) => entry.id === id) ? option(id, unavailable(id), true) : "");
      if (providerOptions !== providerHTML) {
        provider.innerHTML = providerOptions = providerHTML;
      }
      if (provider.value !== id) provider.value = id;
      provider.disabled = saving || loadingProviders || (!providers.length && !id);
      const modelHTML = option("", tt("kb.modelPick", "选择模型")) + choices.map((value) => option(value, value)).join("") +
        (name && !choices.includes(name) ? option(name, unavailable(name), true) : "");
      if (modelOptions !== modelHTML) {
        model.innerHTML = modelOptions = modelHTML;
      }
      if (model.value !== name) model.value = name;
      model.disabled = saving || loadingProviders || !choices.length;
      for (const select of [provider, model]) {
        const pick = select._pick;
        if (pick) {
          const value = pick.querySelector(".pv");
          value.id = select.id + "-value";
          pick.setAttribute("aria-labelledby", select.id + "-label " + value.id);
        }
        shared.syncPick?.(select);
      }
      save.disabled = saving || loadingProviders ||
        (id && !choices.includes(name)) ||
        (id === (cfg.provider_id || "") && name === (cfg.model || ""));
    }

    function drawStatus(current) {
      const placement = current?.placement?.state;
      const generation = current?.generation?.state !== "unknown" && (placement === "offline" || placement === "moving")
        ? { state: "paused" } : current?.generation || {};
      const key = generation.state || "unbound";
      const labels = {
        paused: ["kb.generationPaused", "整理已暂停"],
        unknown: ["kb.generationUnknown", "暂时无法读取入库和整理任务状态"],
        unbound: ["kb.generationUnbound", "未配置整理模型"],
        invalid: ["kb.generationInvalid", "已保存的模型不可用，请重新选择"],
        ready: ["kb.generationReady", "整理已就绪"],
        pending: ["kb.generationPending", "待整理任务 {n} 项"],
        running: ["kb.generationRunning", "正在整理"],
        error: ["kb.generationError", "整理遇到错误，可重试"],
      };
      const last = generation.last_run_at
        ? " · " + tt("kb.generationLast", "上次完成于 {time}", { time: shared.fullTime(generation.last_run_at * 1000) }) : "";
      const hint = !providers.length && !loadingProviders ? tt("kb.modelNoProviders", "请先在「接入」中添加小模型提供方并勾选模型") :
        provider.value && !modelsFor(provider.value).length && key !== "invalid"
          ? tt("kb.modelNoChoices", "当前提供方暂无已勾选模型") : "";
      const generationText = generation.warning_since && key === "error"
        ? tt("kb.generationDegraded", "整理持续失败，仍在接收新消息")
        : tt(...(labels[key] || labels.unbound), { n: generation.pending || 0 });
      const text = error || (key === "paused" || key === "unknown" ? generationText :
        pollError || (key === "invalid" || key === "error" ? generationText : hint || generationText) +
          last + recentGenerationFailure(generation));
      if (status.textContent !== text) status.textContent = text;
      status.classList.toggle("kb-set-err", Boolean(error || (key !== "paused" && pollError)) || key === "error" || key === "invalid");
      retry.hidden = key !== "error";
      retry.disabled = saving;
    }

    async function loadProviders() {
      loadingProviders = true;
      try {
        providers = (await api.modelProviders()).providers || [];
        providersLoaded = true;
        pollError = "";
      } catch (err) {
        providersLoaded = false;
        pollError = err.message;
      } finally {
        loadingProviders = false;
      }
    }

    function refresh(current) {
      if (current?.settings) cfg = current.settings;
      drawChoices(editSettings ? provider.value : cfg.provider_id || "", editSettings ? model.value : cfg.model || "");
      drawStatus(current);
    }

    async function submit(retryFailed) {
      if (saving) return;
      const base = editSettings || cfg;
      const selection = { provider_id: provider.value, model: model.value };
      saving = true;
      error = "";
      refresh(data);
      try {
        const latest = await shared.kbSettingsForWrite();
        // A change to the switch can advance the version while a selection
        // is being edited. Keep the conflict if the saved selection changed.
        const version = latest && latest.provider_id === base.provider_id && latest.model === base.model
          ? latest.version : base.version;
        data = shared.acceptKBSettings(await (retryFailed ? api.retryModel() : api.saveModel({ ...selection, version })));
        editSettings = undefined;
        if (!retryFailed) shared.toast?.(tt("kb.saved", "已保存"));
      } catch (err) {
        error = err.message;
        try {
          data = await shared.loadKBSettingsCard({ fresh: err.status === 409 });
          if (err.status === 409) editSettings = data?.settings || editSettings;
        } catch (loadErr) {
          error += " · " + loadErr.message;
        }
        await loadProviders();
      } finally {
        saving = false;
        refresh(data);
      }
    }
    provider.addEventListener("change", () => {
      editSettings ??= cfg;
      error = "";
      drawChoices(provider.value, "");
      drawStatus(data);
    });
    model.addEventListener("change", () => {
      editSettings ??= cfg;
      error = "";
      refresh(data);
    });
    save.addEventListener("click", () => submit(false));
    retry.addEventListener("click", () => submit(true));
    await loadProviders();
    // The route can leave while the provider list is in flight: stop here
    // before the first tick exists, so neither a dead-card refresh nor an
    // untracked timer can outlive stopKBSettingsPoll().
    if (!live()) return;
    refresh(data);
    async function poll() {
      if (!live()) return;
      if (!saving) {
        try {
          const current = await shared.loadKBSettingsCard();
          // The route may leave while the GET is in flight: drop the stale
          // document instead of painting or restarting the loop.
          if (!live()) return;
          if (!providersLoaded || (current?.generation?.state === "invalid" && data?.generation?.state !== "invalid")) {
            await loadProviders();
            if (!live()) return;
          } else pollError = "";
          if (!saving) {
            data = shared.kbState.settingsData;
            refresh(data);
            updatePlacement?.(data);
          }
        } catch (err) {
          if (!live()) return;
          if (!saving) { pollError = err.message; drawStatus(data); }
        }
      }
      if (live()) pollController.timer = setTimeout(poll, SETTINGS_POLL_INTERVAL_MS);
    }
    pollController.timer = setTimeout(poll, SETTINGS_POLL_INTERVAL_MS);
  }

});
