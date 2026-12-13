collieApp.register(function* (shared) {
  "use strict";
  yield {
    get openKBSettings() { return openKBSettings; },
    get renderKBSettingsPage() { return renderKBSettingsPage; },
    get refreshKBSettingsPage() { return refreshKBSettingsPage; },
    get stopKBSettingsPoll() { return stopKBSettingsPoll; },
    get kbTabHighlight() { return kbTabHighlight; },
    get scrollToExperimentCard() { return scrollToExperimentCard; },
    get kbSettingsBack() { return goBack; },
  };

  const { esc, ico } = shared;
  const tt = (key, fallback, vars) => globalThis.CollieI18n?.t(key, vars, fallback) ?? fallback;
  const SETTINGS_HASH = /^#\/auto\/kb\/settings\b/;
  const SETTINGS_POLL_INTERVAL_MS = 2500;

  function hashWantsSettings() {
    return SETTINGS_HASH.test(location.hash);
  }

  // Render state (shared.autoTab === "kb") never changes on this sub-page; the
  // highlight is a separate derived value so the engine-off sub-page can keep
  // rendering while the visible 设置 tab gets the marker.
  function kbTabHighlight() {
    if (shared.autoTab !== "kb") return shared.autoTab;
    if (shared.kbOn()) return "kb";
    return hashWantsSettings() ? "settings" : "kb";
  }

  // Entry always pushes a real history entry carrying its return source.
  // @param {"settings"|"library"|"direct"} source
  function openKBSettings(source) {
    if (hashWantsSettings()) return;
    const state = { kbSettingsReturn: source || "direct" };
    if (shared.pushHash) shared.pushHash("#/auto/kb/settings", state);
    else location.hash = "#/auto/kb/settings";
    shared.route?.();
  }

  // The back button navigates explicitly from the source recorded on this
  // history entry; it never guesses via history.back(). While the engine is
  // off nothing may land on the gated library.
  function backTarget() {
    const source = history.state?.kbSettingsReturn || "direct";
    if (source === "settings" || !shared.kbOn()) {
      return { hash: "#/auto/settings", label: tt("kb.backToSettings", "返回设置") };
    }
    return { hash: "#/auto/kb", label: tt("kb.backToLibrary", "返回档案库") };
  }

  // Steady on carries no colored pill: the engine state is already expressed
  // by the visible tab and the experiment-row switch, mirroring the row's own
  // rule. Off/starting/stopping/error keep their single status point here.
  // The live frame is the authoritative status; the GET document can lag a
  // frame flip by one poll, so it only fills in when no frame is present.
  function statusPillHTML(data) {
    const status = shared.sup?.kb_status || data?.status || "off";
    if (status === "on") return "";
    const meta = shared.kbHelpers.statusMeta(status);
    return `<span class="pill ${meta.tone}" id="kb-sets-pill">${esc(meta.text)}</span>`;
  }

  let backPending = false;
  function goBack() {
    if (backPending) return;
    const target = backTarget();
    if (target.hash === "#/auto/settings") shared.kbReturnScroll = true;
    // The sub-page always pushes its own history entry. When the entry below
    // it is the recorded parent, pop it instead of pushing a third entry:
    // otherwise the system back gesture reopens the just-left sub-page.
    if (shared.prevHistoryHash?.() === target.hash) {
      backPending = true;
      history.back();
    } else if (shared.replaceHash) {
      // No matching parent (deep link / rewritten history), or the engine went
      // off and the gated library can no longer be the target. Replace the
      // sub-page entry itself rather than pushing over it, so browser back can
      // never reopen a sub-page that was just taken away by the gate.
      shared.replaceHash(target.hash);
      shared.route?.();
    } else {
      location.hash = target.hash;
    }
  }

  // Consumed by the settings tab after the back navigation paints it.
  function scrollToExperimentCard() {
    const section = shared.$("#leader-mode-settings");
    if (!section) return;
    section.classList.add("leader-settings-target");
    section.scrollIntoView({ block: "center", behavior: "instant" });
  }

  function offBannerHTML() {
    return `<div class="kb-sets-off" id="kb-sets-off">
      ${ico("circle-alert")}
      <span>${esc(tt("kb.offBanner", "知识库引擎当前关闭：规则仍可编辑与保存；在「自动化 › 设置 › 实验性功能」开启后开始采集。"))}</span>
    </div>`;
  }

  function generalCardHTML(data) {
    const status = data?.status || "off";
    const errorRow = status === "error" ? `<div class="kb-set-status">
      ${data?.status_error ? `<small class="kb-set-err">${esc(data.status_error)}</small>` : ""}
      <button type="button" class="btn small" id="kb-retry">${esc(tt("kb.retry", "重试"))}</button>
    </div>` : "";
    return `<section class="card set-sec" id="kb-sets-general">
      <header><div><h4>${ico("sliders-horizontal")}${esc(tt("kb.settingsGeneral", "通用"))}</h4>
        <p>${esc(tt("kb.settingsGeneralDesc", "引擎开关在「自动化 › 设置 › 实验性功能」统一管理。"))}</p></div></header>
      ${errorRow}
      <div class="kb-set-row">
        <div class="kb-set-row-info">
          <div class="kb-set-row-title">${esc(tt("kb.autoFade", "自动淡出久未用条目"))}</div>
          <div class="kb-set-row-desc">${esc(tt("kb.autoFadeDesc", "超过 60 天未被检索或引用的档案自动收纳进「久未用」折叠区。"))}</div>
        </div>
        <button type="button" id="kb-auto-fade" class="switch" role="switch"
          aria-checked="${data?.settings?.auto_fade !== false}"
          aria-label="${esc(tt("kb.autoFade", "自动淡出久未用条目"))}"></button>
      </div>
    </section>`;
  }

  // Each full render takes a sequence number. A settings GET that resolves
  // after the user navigated away is discarded instead of overwriting the
  // now-current view.
  let renderSeq = 0;

  // Lifecycle of the model-card poll loop. Leaving the auto view hides the
  // card without disconnecting it, so navigation must stop the loop
  // explicitly; a detached card root (full re-render / tab switch) is the
  // backstop. Either way, a GET that settles after the stop is dropped and
  // can neither touch the document nor schedule another tick.
  let activeModelPoll = null;
  function stopKBSettingsPoll() {
    activeModelPoll?.stop();
    activeModelPoll = null;
  }

  async function renderKBSettingsPage() {
    const body = shared.$("#auto-body");
    if (!body) return;
    stopKBSettingsPoll();
    backPending = false;
    const seq = ++renderSeq;
    let data;
    try {
      data = await shared.loadKBSettingsCard();
    } catch (err) {
      if (err.status === 401) throw err;
      data = shared.kbState?.settingsData;
    }
    if (seq !== renderSeq || !hashWantsSettings() ||
      shared.view !== "auto" || shared.autoTab !== "kb") return;
    const target = backTarget();
    body.classList.add("kb-full");
    body.innerHTML = `<div class="kb-map-shell kb-sets-shell" id="kb-settings-page">
      <div class="kb-map-bar kb-sets-bar">
        <button type="button" class="btn small ghost" id="kb-sets-back">${ico("chevron-left")}<span id="kb-sets-back-label">${esc(target.label)}</span></button>
        <h2>${esc(tt("kb.settingsTitle", "知识库设置"))}</h2>
        <span style="flex:1"></span>
        <span id="kb-sets-pill-slot">${statusPillHTML(data)}</span>
      </div>
      <div class="kb-sets-scroll">
        <div class="kb-sets-inner">
          ${shared.kbOn() ? "" : offBannerHTML()}
          ${generalCardHTML(data)}
          ${modelCardHTML()}
          <div id="kb-rules-mount"></div>
        </div>
      </div>
    </div>`;
    globalThis.CollieI18n?.applyDOM(body);
    bindDelegated();
    const model = body.querySelector?.("#kb-model-card");
    if (model) void hydrateModelCard(model, data);
    await shared.hydrateKBRules?.(shared.$("#kb-rules-mount"));
  }

  // Frame-driven patch while the sub-page stays open: an engine on/off flip
  // changes only the tab highlight, the off banner, the status pill, the back
  // label and the auto-fade switch. The rules mount (and any unsaved draft) is
  // deliberately left untouched, and the settings GET reuses the in-flight
  // cache instead of racing the rules doc.
  // While an auto-fade save is in flight, a frame-driven patch must not
  // replace its optimistic value with a pre-POST document or re-enable it.
  let fadeSaving = false;
  async function refreshKBSettingsPage() {
    const root = shared.$("#kb-settings-page");
    if (!root?.isConnected) return;
    shared.markTab?.("#auto-tabs", kbTabHighlight());
    let data = shared.kbState?.settingsData;
    try {
      data = await shared.loadKBSettingsCard();
    } catch { /* keep the last document; the next visit retries anyway */ }
    // A full re-render may have swapped the root while the GET was in flight,
    // and leaving the auto view only hides the still-connected card. A frame
    // document settling after either change must not patch the hidden tree.
    if (!root.isConnected || shared.view !== "auto" || !hashWantsSettings()) return;
    const inner = root.querySelector(".kb-sets-inner");
    const banner = inner?.querySelector("#kb-sets-off");
    if (inner && !shared.kbOn() && !banner) inner.insertAdjacentHTML("afterbegin", offBannerHTML());
    else if (banner && shared.kbOn()) banner.remove();
    const pillSlot = root.querySelector("#kb-sets-pill-slot");
    if (pillSlot) pillSlot.innerHTML = statusPillHTML(data);
    const backLabel = shared.$("#kb-sets-back-label");
    if (backLabel) backLabel.textContent = backTarget().label;
    // A 409 on the auto-fade save lands here: adopt the server document so the
    // switch reflects the winning value and becomes operable again.
    const fade = shared.$("#kb-auto-fade");
    if (fade && data?.settings && !fadeSaving) {
      fade.setAttribute("aria-checked", String(data.settings.auto_fade !== false));
      fade.disabled = false;
    }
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
      <div class="set-grid">
        <label><span id="kb-model-provider-label">${esc(tt("kb.modelProvider", "提供方"))}</span><select id="kb-model-provider" disabled></select></label>
        <label><span id="kb-model-name-label">${esc(tt("kb.modelName", "模型"))}</span><select id="kb-model-name" disabled></select></label>
      </div>
      ${window.collieExt.runtimeMachineSelect('id="kb-model-machine" disabled')}
      <div class="kb-set-status">
        <span class="kb-model-status" role="status"></span>
        <button type="button" class="btn small" id="kb-model-retry" hidden>${esc(tt("kb.retry", "重试"))}</button>
        <button type="button" class="btn small primary" id="kb-model-save" disabled>${esc(tt("kb.saveModel", "保存模型"))}</button>
      </div>
    </section>`;
  }

  async function hydrateModelCard(root, data) {
    const api = shared.kbAPI;
    const pollController = { active: true, timer: 0, stop() { this.active = false; clearTimeout(this.timer); } };
    activeModelPoll = pollController;
    const live = () => pollController.active && root.isConnected;
    const provider = root.querySelector("#kb-model-provider");
    const model = root.querySelector("#kb-model-name");
    const machine = root.querySelector("#kb-model-machine");
    const save = root.querySelector("#kb-model-save");
    const retry = root.querySelector("#kb-model-retry");
    const status = root.querySelector(".kb-model-status");
    let providers = [], loadingProviders = false, saving = false, error = "", pollError = "";
    let providersLoaded = false;
    let cfg = data?.settings || {};
    let editing = false, editVersion = cfg.version;
    let providerOptions, modelOptions, machineOptions;
    const option = (value, label, disabled = false) =>
      `<option value="${esc(value)}"${disabled ? " disabled" : ""}>${esc(label)}</option>`;
    const unavailable = (value) => tt("kb.modelUnavailableOption", "{name}（已失效）", { name: value });
    const modelsFor = (id) => providers.find((entry) => entry.id === id)?.models || [];

    function drawChoices(id, name) {
      const chosen = editing ? machine.value : cfg.machine || "";
      const machines = data?.machines || [];
      const listed = machines.some((entry) => entry.id === chosen);
      const options = window.collieExt.machineOptions(listed || !chosen ? machines :
        [...machines, { id: chosen, name: chosen, online: false }], chosen, false);
      if (machineOptions !== options) machine.innerHTML = machineOptions = options;
      machine.value = chosen;
      machine.disabled = saving || !machines.length;
      shared.syncPick?.(machine);
      const choices = modelsFor(id);
      const providerHTML = option("", tt("kb.modelPickProvider", "选择提供方")) +
        providers.map((entry) => option(entry.id, window.collieSmallModel?.providerDisplayName?.(entry) || entry.name || entry.id)).join("") +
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
        (id === (cfg.provider_id || "") && name === (cfg.model || "") && chosen === (cfg.machine || ""));
    }

    function drawStatus(current) {
      const generation = current?.generation || {};
      const key = generation.state || "unbound";
      const labels = {
        paused: ["kb.generationPaused", "整理已暂停"],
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
      const generationText = tt(...(labels[key] || labels.unbound), { n: generation.pending || 0 });
      const text = error || (key === "paused" ? generationText :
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
      drawChoices(editing ? provider.value : cfg.provider_id || "", editing ? model.value : cfg.model || "");
      drawStatus(current);
    }

    async function submit(retryFailed) {
      if (saving) return;
      const version = editing ? editVersion : cfg.version;
      const selection = { version, provider_id: provider.value, model: model.value, machine: machine.value };
      saving = true;
      error = "";
      refresh(data);
      try {
        data = shared.acceptKBSettings(await (retryFailed ? api.retryModel() : api.saveModel(selection)));
        editing = false;
        if (!retryFailed) shared.toast?.(tt("kb.saved", "已保存"));
      } catch (err) {
        error = err.message;
        try {
          data = await shared.loadKBSettingsCard({ fresh: err.status === 409 });
          if (err.status === 409) editVersion = data?.settings?.version;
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
      if (!editing) editVersion = cfg.version;
      editing = true;
      error = "";
      drawChoices(provider.value, "");
      drawStatus(data);
    });
    for (const field of [model, machine]) field.addEventListener("change", () => {
      if (!editing) editVersion = cfg.version;
      editing = true;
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
            data = shared.acceptKBSettings(current);
            refresh(data);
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

  let delegated = false;
  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    document.addEventListener("click", async (ev) => {
      const root = shared.$("#kb-settings-page");
      if (!root || !root.contains(ev.target)) return;
      const button = ev.target.closest("button");
      if (!button) return;
      if (button.id === "kb-sets-back") {
        goBack();
      } else if (button.id === "kb-retry") {
        button.disabled = true;
        try {
          await shared.kbAPI.retry();
          shared.toast?.(tt("kb.statusStarting", "启动中"));
          shared.invalidateSuperSettings?.();
          shared.loadAuto?.();
        } catch (err) {
          shared.toast?.(err.message, "attn");
          button.disabled = false;
        }
      } else if (button.id === "kb-auto-fade") {
        if (button.disabled) return;
        const next = button.getAttribute("aria-checked") !== "true";
        const previous = button.getAttribute("aria-checked");
        button.setAttribute("aria-checked", String(next));
        button.disabled = true;
        fadeSaving = true;
        try {
          const data = await shared.postKBSettings({ auto_fade: next });
          button.setAttribute("aria-checked", String(data.settings.auto_fade !== false));
          shared.toast?.(tt("kb.saved", "已保存"));
        } catch (err) {
          button.setAttribute("aria-checked", previous);
          shared.toast?.(err.message, "attn");
          if (err.status === 409) {
            // Release the in-flight guard so the light patch can adopt the
            // freshly fetched server document on this same switch.
            fadeSaving = false;
            await shared.refreshKBSettingsPage?.();
          }
        } finally {
          fadeSaving = false;
          if (button.isConnected) button.disabled = false;
        }
      }
    });
  }
});
