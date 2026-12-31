duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get fillModels() { return fillModels; },
    get fillModelPicker() { return fillModelPicker; },
    get fillAliases() { return fillAliases; },
    get bindSettings() { return bindSettings; },
    get bindAgentSettings() { return bindAgentSettings; },
    get renderAliasList() { return renderAliasList; },
    get modelPick() { return modelPick; },
    get many() { return many; },
    get agentKindHTML() { return agentKindHTML; },
    get workerAgentFields() { return workerAgentFields; },
    get workerAgentValues() { return workerAgentValues; },
    get routerMachineField() { return routerMachineField; },
    get settingsHTML() { return settingsHTML; },
  };

  // ───────────────────────────── settings: grouped by what they are about
  // Fills a model picker from what that agent offers there: an alias's own
  // model, else the list to pick from. Null when it was filled again meanwhile.
  async function fillModelPicker(modelSel, { kind, machine, alias, refresh = false, reload, changed }) {
    const want = modelSel.dataset.value ?? modelSel.value;
    const seq = modelSel._seq = (modelSel._seq || 0) + 1;
    const [info, a] = await Promise.all([(0, shared.modelsFor)(kind, machine, refresh), (0, shared.aliasNamed)(machine, alias)]);
    if (seq !== modelSel._seq) return null;
    (0, shared.setModelRetry)(modelSel, info, reload);
    const list = [...(info.models || [])];
    if (want && !list.some((m) => m.id === want)) list.unshift({ id: want });
    const sub = (m) => [(0, shared.modelName)(m.id) !== m.id ? m.id : "", m.note && m.note !== m.id && !(m.label && m.note.startsWith(m.label)) ? m.note : ""].filter(Boolean).join(" · ");
    delete modelSel.dataset.value;
    if (!(0, shared.followAlias)(modelSel, a, info)) {
      const html = `<option value="" data-sub="${(0, shared.esc)(info.default ? (globalThis.DuomuI18n?.t("set.nowIs", { val: (0, shared.modelName)(info.default) }) ?? ("现在是 " + (0, shared.modelName)(info.default))) : (globalThis.DuomuI18n?.t("set.useAgentDefault") ?? "用 agent 自己的设置"))}">${globalThis.DuomuI18n?.t("set.default") ?? "默认"}</option>`
        + list.map((m) => `<option value="${(0, shared.esc)(m.id)}" data-sub="${(0, shared.esc)(sub(m))}" ${m.id === want ? "selected" : ""}>${(0, shared.esc)((0, shared.modelName)(m.id))}</option>`).join("")
        + `<option value="__custom" data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.customModelSub") ?? "输入列表里没有的模型名")}">${globalThis.DuomuI18n?.t("set.otherModel") ?? "其他…"}</option>`;
      if (modelSel._html !== html) { modelSel._html = modelSel.innerHTML = html; }
      modelSel.value = want;
      (0, shared.syncPick)(modelSel);
    }
    let prev = modelSel.value;
    const onchange = modelSel.onchange = () => {
      if (modelSel.value !== "__custom") { prev = modelSel.value; changed(); return; }
      modelSel.value = prev;
      customModel(modelSel, (v) => {
        // The list may have been refilled (agent or computer changed) meanwhile.
        if (!v || modelSel.onchange !== onchange) return;
        if (![...modelSel.options].some((o) => o.value === v)) modelSel.add(new Option(v, v), 1);
        modelSel.value = prev = v;
        (0, shared.syncPick)(modelSel);
        changed();
      });
    };
    return { info, a };
  }
  const formMachine = (form, who) => (form[who + "_machine"] ? form[who + "_machine"].value : "");
  // Fills a model picker and its effort picker from what that agent offers.
  async function fillModels(form, who, refresh = false, selectionChanged = form._updateSettingsActions) {
    const modelSel = form[who + "_model"], effSel = form[who + "_effort"];
    const filled = await fillModelPicker(modelSel, {
      kind: form[who + "_kind"].value, machine: formMachine(form, who), alias: form[who + "_alias"]?.value, refresh,
      reload: () => fillModels(form, who, true, selectionChanged), changed: () => fillEffort(),
    });
    if (!filled) return;
    const { info, a } = filled;
    const fillEffort = (keepCurrent = false) => {
      const m = (0, shared.modelOption)(info, a ? (0, shared.aliasRuns)(a) : modelSel.value);
      const cur = effSel.dataset.value ?? effSel.value;
      let effs = (0, shared.effortsOf)(info, m);
      if (form.id === "settings-form" && keepCurrent && m?.efforts == null && cur && !effs.includes(cur)) {
        effs = [...effs, cur];
      }
      const def = (0, shared.defaultEffortOf)(info, m, a?.effort, a);
      const inheritProfile = !def && (0, shared.aliasUsesOtherCodexConfig)(a);
      const label = shared.EFFORT_LABEL[def] || def;
      const sub = def
        ? (globalThis.DuomuI18n?.t("set.nowIs", { val: label }) ?? ("现在是 " + label))
        : (inheritProfile
          ? (globalThis.DuomuI18n?.t("effort.inheritProfile") ?? "继承 profile")
          : (globalThis.DuomuI18n?.t("set.useAgentDefault") ?? "用 agent 自己的设置"));
      effSel.innerHTML = `<option value="" data-sub="${(0, shared.esc)(sub)}">${globalThis.DuomuI18n?.t("set.default") ?? "默认"}</option>`
        + effs.map((e) => `<option value="${(0, shared.esc)(e)}" data-sub="${(0, shared.esc)(e)}" ${e === cur ? "selected" : ""}>${(0, shared.esc)(shared.EFFORT_LABEL[e] || e)}</option>`).join("");
      delete effSel.dataset.value;
      effSel.disabled = effs.length === 0;
      selectionChanged?.();
    };
    fillEffort(true);
  }
  // A model name typed in place of the picker, styled like it: Enter keeps
  // it, Esc or leaving it empty goes back to the list.
  function customModel(sel, done) {
    const b = sel._pick, input = document.createElement("input");
    input.className = "pick-input";
    input.placeholder = globalThis.DuomuI18n?.t("set.customModelPh") ?? "模型名，照 --model 参数写";
    input.autocomplete = "off"; input.spellcheck = false;
    input.setAttribute("autocapitalize", "off");
    b.classList.add("editing");
    b.after(input);
    input.focus();
    input.addEventListener("keydown", (e) => {
      if (e.key !== "Enter" && e.key !== "Escape") return;
      e.preventDefault(); e.stopPropagation();
      if (e.key === "Escape") input.value = "";
      input.blur();
    });
    input.addEventListener("blur", () => {
      input.remove();
      b.classList.remove("editing");
      done(input.value.trim());
      b.focus({ preventScroll: true });
    });
  }
  async function fillAliases(form, who, all = null) {
    const sel = form[who + "_alias"], machine = formMachine(form, who);
    const kind = form[who + "_kind"].value;
    const want = sel.dataset.value ?? sel.value;
    all ??= await (0, shared.aliasesOn)(machine);
    if (machine !== formMachine(form, who) || kind !== form[who + "_kind"].value) return;
    const list = (0, shared.aliasesOfKind)(all, kind);
    const selection = (0, shared.keptAlias)(all, list, want);
    sel.innerHTML = (0, shared.aliasOpts)(list, selection);
    delete sel.dataset.value;
    (0, shared.syncPick)(sel);
    showRouterArgs(form);
    return selection !== want;
  }
  // An alias brings its own arguments: Duomu's extra ones apply only without one.
  const showRouterArgs = (form) => { const adv = form.querySelector(".set-adv"); if (adv) adv.hidden = !!form.router_alias.value; };
  const setT = (k, d) => globalThis.DuomuI18n?.t(k) ?? d;
  const autoApproveHint = (autoCmd, paused) => !autoCmd
    ? setT("set.autoApproveOffHint", " · 已关闭，命令与权限申请将停下来等你确认")
    : paused ? setT("set.autoApprovePausedHint", " · 「暂停投递」开启时会一并暂停") : "";
  function syncAutoApproveHint(form) {
    const hint = form.querySelector("#auto-cmd-hint");
    if (!hint) return;
    const text = autoApproveHint(!!form.auto_approve_command?.checked, !!form.paused?.checked);
    Object.assign(hint, { hidden: !text, textContent: text });
  }
  function settingsValues(f, cur) {
    return {
      router_kind: f.router_kind.value, router_args: f.router_alias.value ? [] : f.router_args.value.split(/\s+/).filter(Boolean),
      router_machine: f.router_machine ? f.router_machine.value : (cur.router_machine || ""),
      router_model: f.router_model.value === "__custom" ? "" : f.router_model.value, router_effort: f.router_effort.value,
      router_alias: f.router_alias.value,
      ...(f.failover_enabled ? { router_failover: shared.routerFailoverValues(f, cur.router_failover) } : {}),
      ...(f.dispatch_failover_enabled ? { dispatch_failover: shared.dispatchFailoverValues(f, cur.dispatch_failover) } : {}),
      ...workerAgentValues(f, cur),
      reply_chars: +f.reply_chars.value, quiet_chat: f.quiet_chat.checked, notify_stash: f.notify_stash.checked,
      mobile_quickview: f.mobile_quickview.checked, stall_minutes: +f.stall_minutes.value,
      rotate_pct: +f.rotate_pct.value, dream_at: f.dream_at.value, auto_memory_recall: !!f.auto_memory_recall?.checked,
      notify_webhook: f.notify_webhook.value.trim(), notify_lark: f.notify_lark.checked, notify_level: f.notify_level.value, paused: f.paused.checked,
      ask_permissions: !f.bypass.checked, auto_approve_command: !!f.auto_approve_command?.checked, worker_title: f.worker_title.value,
      auto_archive: f.auto_archive.checked, auto_archive_hours: +f.auto_archive_hours.value,
      auto_pick_seconds: +f.auto_pick_seconds.value,
    };
  }
  function routerSettingsChanged(s, cur) {
    return s.router_kind !== cur.router_kind || s.router_machine !== (cur.router_machine || "") ||
      s.router_model !== (cur.router_model || "") || s.router_effort !== (cur.router_effort || "") ||
      s.router_alias !== (cur.router_alias || "") || s.router_args.join(" ") !== (cur.router_args || []).join(" ") ||
      s.ask_permissions !== !!cur.ask_permissions;
  }
  function bindSettings(form, saved, applyDraft, onSaved) {
    if (!form || form._bound) return;
    form._bound = true;
    const [secondary, primary] = form.querySelectorAll(".set-actions button");
    const values = () => settingsValues(form, saved);
    let baseline = values();
    applyDraft?.(form);
    const updateActions = form._updateSettingsActions = () => {
      syncAutoApproveHint(form);
      const relaunch = routerSettingsChanged(values(), saved);
      secondary.textContent = relaunch ? (globalThis.DuomuI18n?.t("set.saveOnly") ?? "仅保存") : (globalThis.DuomuI18n?.t("set.restartDuomu") ?? "重启 Duomu");
      primary.textContent = relaunch ? (globalThis.DuomuI18n?.t("set.saveAndRestart") ?? "保存并重启") : (globalThis.DuomuI18n?.t("set.save") ?? "保存");
    };
    const apply = async (submit) => {
      if (primary.disabled) return;
      const draft = values();
      const relaunch = routerSettingsChanged(draft, saved);
      const restart = submit ? relaunch : !relaunch;
      const changes = Object.fromEntries(Object.entries(draft).filter(([key, value]) => JSON.stringify(value) !== JSON.stringify(baseline[key])));
      const leaderSection = form.querySelector("#leader-mode-settings");
      const leader = leaderSection ? (0, shared.leaderSettingsDraft)(leaderSection) : { dirty: false, valid: true };
      const saveMain = (submit && !leader.dirty) || relaunch || Object.keys(changes).length > 0;
      const save = saveMain || leader.dirty;
      if (save) {
        if (!leader.valid) {
          (0, shared.toast)(leader.error, "attn");
          leader.limit.value = leader.limit.defaultValue;
          return;
        }
        if (!form.reportValidity()) return;
      }
      primary.disabled = secondary.disabled = true;
      try {
        if (restart && !(await (0, shared.ask)({
          title: globalThis.DuomuI18n?.t("set.restartTitle") ?? "重启 Duomu？",
          text: globalThis.DuomuI18n?.t("set.restartText") ?? "当前会话会先整理记忆，重启后应用已保存的启动设置。",
          ok: relaunch ? (globalThis.DuomuI18n?.t("set.saveAndRestart") ?? "保存并重启") : (globalThis.DuomuI18n?.t("set.restartOk") ?? "重启"),
        }))) return;
        if (leader.dirty) await (0, shared.saveLeaderSettings)(leaderSection, leader);
        if (saveMain) {
          const cur = (await (0, shared.api)("/api/super/settings")).settings;
          const authVersion = typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0;
          const result = await (0, shared.api)("/api/super/settings", { body: { settings: { ...cur, ...changes } } });
          saved = result.settings;
          onSaved?.(saved);
          baseline = draft;
          if (typeof shared.applyMobileQuickviewSetting === "function") shared.applyMobileQuickviewSetting(!!result.settings.mobile_quickview, authVersion);
          (0, shared.invalidateSuperSettings)();
          (0, shared.renderTarget)(true);
          (0, shared.fetchAuto)("settings").catch(() => {});
        }
        if (save && !restart) (0, shared.toast)(relaunch ? (globalThis.DuomuI18n?.t("set.savedNeedRestart") ?? "已保存。Duomu 自己的启动设置在重启 Duomu 后生效") : (globalThis.DuomuI18n?.t("set.saved") ?? "已保存"));
        if (restart) {
          const result = await (0, shared.api)("/api/super/router/restart-with-handover", { body: {} });
          (0, shared.toast)(result.waiting ? (globalThis.DuomuI18n?.t("set.restartWaiting") ?? "当前轮次完成后会自动交接并重启") : result.handover ? (globalThis.DuomuI18n?.t("set.restartHandover") ?? "已请求交接，完成后重启") : (globalThis.DuomuI18n?.t("set.restarting") ?? "Duomu 正在重启"));
        }
      } catch (err) { (0, shared.toast)(err.message, "attn"); }
      finally {
        primary.disabled = secondary.disabled = false;
        updateActions();
      }
    };
    form.addEventListener("input", updateActions);
    form.addEventListener("change", updateActions);
    form.addEventListener("submit", (e) => { e.preventDefault(); apply(true); });
    secondary.addEventListener("click", () => apply(false));
    updateActions();
    for (const who of ["router", "worker"]) bindAgentSettings(form, who);
    if (form.failover_enabled) shared.bindRouterFailoverSettings(form, () => ({ ...saved, ...values() }));
    if (form.dispatch_failover_enabled) shared.bindDispatchFailoverSettings(form, () => ({ ...saved, ...values() }));
    form.auto_archive.addEventListener("change", () => {
      form.auto_archive_hours.disabled = !form.auto_archive.checked;
      (0, shared.syncPick)(form.auto_archive_hours);
    });
    renderAliasList().catch((err) => (0, shared.toast)(err.message, "attn"));
  }
  function bindAgentSettings(form, who, { loading, onError, prepareKind, selectionChanged } = {}) {
    const { [who + "_kind"]: kind, [who + "_alias"]: alias, [who + "_model"]: model,
      [who + "_effort"]: effort, [who + "_machine"]: machine } = form.elements;
    let generation = 0;
    const refresh = async (field) => {
      const current = ++generation;
      const device = formMachine(form, who);
      model._seq = (model._seq || 0) + 1;
      if (field) (0, shared.setModelRetry)(model, null);
      loading?.(true);
      try {
        if (prepareKind?.(kind, device)) {
          alias.dataset.value = "";
          model.dataset.value = effort.dataset.value = "";
        }
        const info = await (0, shared.loadAliases)(false, field === "machine" || (!field && !!loading));
        if (generation !== current || !kind.isConnected) return;
        const all = info.machines.find((m) => m.id === device)?.aliases || [];
        if (field === "kind") model.dataset.value = effort.dataset.value = "";
        if (field === "alias") {
          const a = all.find((x) => x.name === alias.value);
          if (a) {
            kind.value = (0, shared.aliasKind)(a.kind);
            (0, shared.syncPick)(kind);
            model.dataset.value = "";
            effort.dataset.value = a.effort || "";
          }
          showRouterArgs(form);
        } else {
          await fillAliases(form, who, all);
        }
        if (generation === current && kind.isConnected) await fillModels(form, who, false, selectionChanged);
      } catch (err) {
        if (onError) onError(err);
        else (0, shared.toast)(err.message, "attn");
      } finally {
        if (generation === current && kind.isConnected) loading?.(false);
      }
    };
    kind.addEventListener("change", () => refresh("kind"));
    alias.addEventListener("change", () => refresh("alias"));
    machine?.addEventListener("change", () => refresh("machine"));
    return refresh();
  }
  // Every alias found, by the rc file it came from.
  async function renderAliasList(fresh) {
    const info = await (0, shared.loadAliases)(fresh), box = (0, shared.$)("#alias-list");
    if (!box) return;
    const name = (id) => info.machines.find((m) => m.id === id)?.name || id;
    const stale = (rc) => info.machines.filter((m) => m.stale && (m.rc || "") === rc)
      .map((m) => `<span class="tag attn" title="${(0, shared.esc)(m.error || "")}">${(0, shared.esc)(globalThis.DuomuI18n?.t("set.aliasStale", { name: m.name }) ?? `${m.name} 未更新`)}</span>`).join("");
    const groups = new Map();
    for (const a of info.aliases) groups.set(a.rc, [...(groups.get(a.rc) || []), a]);
    for (const m of info.machines) if (m.stale && m.rc && !groups.has(m.rc)) groups.set(m.rc, []);
    const row = (a) => `<li class="row alias-row" title="${(0, shared.esc)(a.command)}">
      <span class="pi">${shared.GLYPHS[a.kind] || ""}</span>
      <div><div class="meta"><b>${(0, shared.esc)(a.name)}</b><span class="mono">${(0, shared.esc)([shared.KIND_LABEL[a.kind] || a.kind, ...(0, shared.aliasPins)(a)].filter(Boolean).join(" · "))}</span></div>
        ${a.base_url ? `<div class="text mono">${(0, shared.esc)(a.base_url)}</div>` : ""}</div>
      <span class="right">${a.machines.map((id) => (0, shared.esc)(name(id))).join(" · ")}</span></li>`;
    const orphan = stale("");
    box.innerHTML = (orphan ? `<div class="alias-stale">${orphan}</div>` : "")
      + ([...groups].map(([rc, list]) => `<div class="alias-group"><h5>${globalThis.DuomuI18n?.t("set.aliasFrom", { rc: (0, shared.esc)(rc) }) ?? `来自 ${(0, shared.esc)(rc)}`} <span class="count">${list.length}</span>${stale(rc)}</h5>
        <ul class="rows">${list.map(row).join("") || `<li class="empty-row">${globalThis.DuomuI18n?.t("set.aliasLastMiss") ?? "上次没读到"}</li>`}</ul></div>`).join("")
      || `<p class="muted alias-empty">${globalThis.DuomuI18n?.t("set.aliasEmpty") ?? "没在任何电脑的 shell 配置里找到启动 claude、codex 或 agy 的 alias。"}</p>`);
  }

  const kindOpts = (v) => [["claude", "Claude", "claude"], ["codex", "Codex", "codex"], ["antigravity", "Antigravity", "agy"]].map(([k, l, g]) => `<option value="${k}" data-glyph="${g}" ${v === k ? "selected" : ""}>${l}</option>`).join("");
  // Keep shared exported helpers unchanged for out-of-scope callers (switch-agent modal, Feishu bot form).
  const modelPick = (who, model, effort, alias) => `
        <label>Alias<select name="${who}_alias" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.aliasPickTitle") ?? "用哪个 alias 启动")}" data-value="${(0, shared.esc)(alias || "")}"><option value="${(0, shared.esc)(alias || "")}" selected>${(0, shared.esc)(alias || "-")}</option></select></label>
        <label>${globalThis.DuomuI18n?.t("set.model") ?? "模型"}<select name="${who}_model" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.model") ?? "模型")}" data-value="${(0, shared.esc)(model || "")}"><option value="${(0, shared.esc)(model || "")}" selected>${(0, shared.esc)(model || (globalThis.DuomuI18n?.t("set.default") ?? "默认"))}</option></select></label>
        <label>${globalThis.DuomuI18n?.t("set.effort") ?? "思考强度"}<select name="${who}_effort" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.effort") ?? "思考强度")}" data-value="${(0, shared.esc)(effort || "")}"><option value="${(0, shared.esc)(effort || "")}" selected>${(0, shared.esc)(shared.EFFORT_LABEL[effort] || effort || (globalThis.DuomuI18n?.t("set.default") ?? "默认"))}</option></select></label>`;
  const many = (cur) => (0, shared.machineChoices)(cur || "").length > 1;
  const machinePick = (name, cur, title) => `<select name="${name}" data-title="${title}">${(0, shared.machineOptions)((0, shared.machineChoices)(cur || ""), cur || "")}</select>`;
  function agentKindHTML(who, kind, title) {
    return `<label>Agent<select name="${who}_kind" data-title="${title}">${kindOpts(kind)}</select></label>`;
  }
  function workerAgentFields(s, { showMachine = many(s.worker_machine), machineTitle = globalThis.DuomuI18n?.t("set.workerMachineTitle") ?? "派活默认在哪台电脑" } = {}) {
    return `<div class="set-grid four">
        ${agentKindHTML("worker", s.worker_kind, "Agent")}
        ${modelPick("worker", s.worker_model, s.worker_effort, s.worker_alias)}
      </div>
      <div class="set-grid three">
        ${showMachine ? `<label>${globalThis.DuomuI18n?.t("set.computer") ?? "电脑"}${machinePick("worker_machine", s.worker_machine, machineTitle)}</label>` : ""}
        <label class="${showMachine ? "span2" : "span3"}">${globalThis.DuomuI18n?.t("set.dir") ?? "目录"}<input name="worker_cwd" class="mono" value="${(0, shared.esc)((0, shared.tilde)(s.worker_cwd))}" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
      </div>`;
  }
  function workerAgentValues(f, cur) {
    return {
      worker_kind: f.worker_kind.value, worker_alias: f.worker_alias.value,
      worker_model: f.worker_model.value === "__custom" ? "" : f.worker_model.value,
      worker_effort: f.worker_effort.value, worker_cwd: f.worker_cwd.value,
      worker_machine: f.worker_machine ? f.worker_machine.value : (cur.worker_machine || ""),
    };
  }

  const routerMachineField = (machine, hint) => `<label>${globalThis.DuomuI18n?.t("set.computer") ?? "电脑"}${machinePick("router_machine", machine, globalThis.DuomuI18n?.t("set.routerMachineTitle") ?? "Duomu 自己在哪台电脑上运行")}<small>${(0, shared.esc)(hint || (globalThis.DuomuI18n?.t("set.routerMachineHint") ?? "连不上模型时可换电脑，记忆会自动同步。"))}</small></label>`;

  // Settings-page-only row helpers (used exclusively in Settings -> Duomu).
  // Keep desktop .set-grid classes on the same DOM so desktop renders multi-column while mobile switches to 1-item-per-row via CSS.
  const settingsMachinePick = (name, cur, title) => `<select name="${name}" data-title="${title}">${(0, shared.machineOptions)((0, shared.machineChoices)(cur || ""), cur || "")}</select>`;
  const settingsAgentKindHTML = (who, kind, title) => `<label class="set-row-field"><span class="set-row-key">Agent</span><span class="set-row-val"><select name="${who}_kind" data-title="${title}">${kindOpts(kind)}</select></span></label>`;
  const settingsModelPick = (who, model, effort, alias) => `
        <label class="set-row-field"><span class="set-row-key">Alias</span><span class="set-row-val"><select name="${who}_alias" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.aliasPickTitle") ?? "用哪个 alias 启动")}" data-value="${(0, shared.esc)(alias || "")}"><option value="${(0, shared.esc)(alias || "")}" selected>${(0, shared.esc)(alias || "-")}</option></select></span></label>
        <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.model") ?? "模型"}</span><span class="set-row-val"><select name="${who}_model" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.model") ?? "模型")}" data-value="${(0, shared.esc)(model || "")}"><option value="${(0, shared.esc)(model || "")}" selected>${(0, shared.esc)(model || (globalThis.DuomuI18n?.t("set.default") ?? "默认"))}</option></select></span></label>
        <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.effort") ?? "思考强度"}</span><span class="set-row-val"><select name="${who}_effort" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.effort") ?? "思考强度")}" data-value="${(0, shared.esc)(effort || "")}"><option value="${(0, shared.esc)(effort || "")}" selected>${(0, shared.esc)(shared.EFFORT_LABEL[effort] || effort || (globalThis.DuomuI18n?.t("set.default") ?? "默认"))}</option></select></span></label>`;
  const settingsRouterMachineField = (machine, hint) => `<div class="set-row-field-wrap"><label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.computer") ?? "电脑"}</span><span class="set-row-val">${settingsMachinePick("router_machine", machine, globalThis.DuomuI18n?.t("set.routerMachineTitle") ?? "Duomu 自己在哪台电脑上运行")}</span></label><small class="set-row-desc">${(0, shared.esc)(hint || (globalThis.DuomuI18n?.t("set.routerMachineHint") ?? "连不上模型时可换电脑，记忆会自动同步。"))}</small></div>`;
  const settingsWorkerAgentFields = (s, { showMachine = many(s.worker_machine), machineTitle = globalThis.DuomuI18n?.t("set.workerMachineTitle") ?? "派活默认在哪台电脑" } = {}) => `<div class="set-grid four set-row-fields set-row-divided">
        ${settingsAgentKindHTML("worker", s.worker_kind, "Agent")}
        ${settingsModelPick("worker", s.worker_model, s.worker_effort, s.worker_alias)}
      </div>
      <div class="set-grid three set-row-fields set-row-divided">
        ${showMachine ? `<label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.computer") ?? "电脑"}</span><span class="set-row-val">${settingsMachinePick("worker_machine", s.worker_machine, machineTitle)}</span></label>` : ""}
        <label class="${showMachine ? "span2" : "span3"} set-row-stack"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.dir") ?? "目录"}</span><input name="worker_cwd" class="mono" value="${(0, shared.esc)((0, shared.tilde)(s.worker_cwd))}" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
      </div>`;

  function settingsHTML(r) {
    const s = r.settings, autoCmd = s.auto_approve_command !== false, autoHint = autoApproveHint(autoCmd, !!s.paused);
    const hasRouterMachine = many(s.router_machine);
    return `<div class="settings"><form class="settings" id="settings-form">
      <section class="card set-sec router-settings">
        <header><h4>${(0, shared.ico)("bot")}${globalThis.DuomuI18n?.t("set.routerTitle") ?? "Duomu 自己"}</h4></header>
        <div class="set-grid four set-row-fields set-row-divided">
          ${settingsAgentKindHTML("router", s.router_kind, globalThis.DuomuI18n?.t("set.routerKindTitle") ?? "Duomu 自己用的 agent")}
          ${settingsModelPick("router", s.router_model, s.router_effort, s.router_alias)}
        </div>
        <div class="set-grid${hasRouterMachine ? " three" : ""} fb-primary set-row-fields set-row-divided">
          ${hasRouterMachine ? settingsRouterMachineField(s.router_machine) : ""}
          ${shared.routerFailoverPrimaryHTML?.(s.router_failover) || ""}
        </div>
        <details class="set-adv" ${(s.router_args || []).length ? "open" : ""} ${s.router_alias ? "hidden" : ""}><summary>${globalThis.DuomuI18n?.t("set.moreArgs") ?? "更多启动参数"}</summary>
          <label><input name="router_args" class="mono" value="${(0, shared.esc)((s.router_args || []).join(" "))}" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.moreArgsPh") ?? "例如 --permission-mode plan")}" autocorrect="off" autocapitalize="off" spellcheck="false"><small>${globalThis.DuomuI18n?.t("set.moreArgsHint") ?? "原样加在启动命令后面，一般不用填"}</small></label>
        </details>
      </section>

      ${shared.routerFailoverSettingsHTML?.(s.router_failover) || ""}

      <section class="card set-sec">
        <header><h4>${(0, shared.ico)("send")}${globalThis.DuomuI18n?.t("set.workerTitle") ?? "派活默认"}</h4><p>${globalThis.DuomuI18n?.t("set.workerDesc") ?? "Duomu 派 agent 干活时默认这样启动；你说「用 Codex…」「在 Mac 上…」时它会自己换。"}</p></header>
        ${settingsWorkerAgentFields(s)}
        <div class="set-grid fb-primary set-row-fields set-row-divided">
          ${shared.dispatchFailoverPrimaryHTML?.(s.dispatch_failover) || ""}
        </div>
      </section>

      ${shared.dispatchFailoverSettingsHTML?.(s.dispatch_failover) || ""}

      <section class="card set-sec">
        <header><h4>${(0, shared.ico)("brain")}${globalThis.DuomuI18n?.t("set.memTitle") ?? "记忆与会话"}</h4><p>${globalThis.DuomuI18n?.t("set.memDesc") ?? "Duomu 换新会话时会带上已有记忆，并在晚上回顾当天的对话。"}</p></header>
        <div class="set-grid set-row-fields set-row-divided">
          <div class="set-row-field-wrap">
            <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.rotateLabel") ?? "上下文用到多少时换新会话"}</span><span class="set-row-val"><select name="rotate_pct" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.rotateLabel") ?? "上下文用到多少时换新会话")}">${[50, 60, 70, 80, -1].map((p) => `<option value="${p}" ${(s.rotate_pct || 60) === p ? "selected" : ""}>${p < 0 ? (globalThis.DuomuI18n?.t("set.never") ?? "从不") : p + "%"}</option>`).join("")}</select></span></label>
            <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.rotateHint") ?? "窗口大小按 agent 自己的设置算"}</small>
          </div>
          <div class="set-row-field-wrap">
            <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.dreamLabel") ?? "每晚做梦"}</span><span class="set-row-val"><select name="dream_at" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.dreamLabel") ?? "每晚做梦")}">${["02:00", "04:00", "06:00", "off"].map((t) => `<option value="${t}" ${(s.dream_at || "04:00") === t ? "selected" : ""}>${t === "off" ? (globalThis.DuomuI18n?.t("set.dreamOff") ?? "不做") : t}</option>`).join("")}</select></span></label>
            <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.dreamHint") ?? "当天没有新对话就跳过"}</small>
          </div>
        </div>
        <label class="check"><input type="checkbox" class="switch" role="switch" name="auto_memory_recall" ${s.auto_memory_recall ? "checked" : ""}> ${setT("set.autoMemoryRecall", "自动召回记忆（默认关闭）：随消息附带项目小档案和关键词匹配的记忆")}</label>
      </section>

      <section class="card set-sec">
        <header><h4>${(0, shared.ico)("bell")}${globalThis.DuomuI18n?.t("set.notifyTitle") ?? "通知"}</h4></header>
        <div class="set-grid set-row-fields set-row-divided">
          <label class="check span3"><input type="checkbox" name="notify_lark" ${s.notify_lark ? "checked" : ""}><span>${globalThis.DuomuI18n?.t("set.notifyLark") ?? "通过飞书机器人通知我"}<small id="lark-who" class="muted">${globalThis.DuomuI18n?.t("set.notifyLarkChecking") ?? "· 正在检查通知状态…"}</small></span></label>
          <div class="set-row-field-wrap">
            <label class="set-row-stack"><span class="set-row-key">Webhook</span><input name="notify_webhook" value="${(0, shared.esc)(s.notify_webhook || "")}" placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/…" autocorrect="off" autocapitalize="off" spellcheck="false"></label>
            <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.webhookHint") ?? "飞书 / Lark 机器人或 Slack"}</small>
          </div>
          <div class="set-row-field-wrap">
            <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.notifyWhen") ?? "什么时候推送"}</span><span class="set-row-val"><select name="notify_level" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.notifyWhen") ?? "什么时候推送")}"><option value="quiet" ${s.notify_level === "quiet" ? "selected" : ""} data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.notifyQuietSub") ?? "卡住、要你确认、出错")}">${globalThis.DuomuI18n?.t("set.notifyQuiet") ?? "只在需要你时"}</option><option value="normal" ${s.notify_level === "normal" ? "selected" : ""} data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.notifyNormalSub") ?? "外加 Duomu 的回复，比如做完事的汇报")}">${globalThis.DuomuI18n?.t("set.notifyNormal") ?? "也推送 Duomu 的回复"}</option></select></span></label>
            <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.notifyActiveHint") ?? "你正开着 Duomu 的网页时不推"}</small>
          </div>
        </div>
      </section>

      <section class="card set-sec">
        <header><h4>${globalThis.DuomuI18n?.t("set.otherTitle") ?? "其他"}</h4></header>
        <div class="set-grid set-row-fields set-row-divided">
          <div class="set-row-field-wrap">
            <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.replyChars") ?? "聊天回复长度"}</span><span class="set-row-val"><input name="reply_chars" type="number" min="40" step="20" value="${s.reply_chars || 200}"></span></label>
            <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.replyCharsHint") ?? "Duomu 平时每条回复大约多少字（英文按词算）；你要详细时它会写长"}</small>
          </div>
          <div class="set-row-field-wrap">
            <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.stallMin") ?? "多久没进展算卡住"}</span><span class="set-row-val"><input name="stall_minutes" type="number" min="0" value="${s.stall_minutes}"></span></label>
            <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.stallMinHint") ?? "分钟；0 表示不检查"}</small>
          </div>
          <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.workerDisplay") ?? "Duomu 派出的会话显示"}</span><span class="set-row-val"><select name="worker_title" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.workerDisplay") ?? "Duomu 派出的会话显示")}"><option value="topic" ${s.worker_title !== "name" ? "selected" : ""} data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.workerTopicSub") ?? "agent 给会话起的标题，还没有时显示名字")}">${globalThis.DuomuI18n?.t("set.workerTopic") ?? "标题"}</option><option value="name" ${s.worker_title === "name" ? "selected" : ""} data-sub="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.workerNameSub") ?? "Duomu 派活时起的名字")}">${globalThis.DuomuI18n?.t("set.workerName") ?? "名字"}</option></select></span></label>
          <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.autoArchiveHours") ?? "自动归档时长"}</span><span class="set-row-val"><select name="auto_archive_hours" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.autoArchiveHours") ?? "自动归档时长")}" ${s.auto_archive ? "" : "disabled"}>${[1, 6, 12, 24, 48, 72, 168].map((hours) => `<option value="${hours}" ${hours === (s.auto_archive_hours || 24) ? "selected" : ""}>${hours === 168 ? (globalThis.DuomuI18n?.t("set.days7") ?? "7 天") : (globalThis.DuomuI18n?.t("set.hoursN", { n: hours }) ?? (hours + " 小时"))}</option>`).join("")}</select></span></label>
        </div>
        <label class="check"><input type="checkbox" name="auto_archive" ${s.auto_archive ? "checked" : ""}> ${globalThis.DuomuI18n?.t("set.autoArchive") ?? "自动归档已停止的会话"}</label>
        <div class="set-row-field-wrap auto-pick-setting">
          <label class="set-row-field"><span class="set-row-key">${globalThis.DuomuI18n?.t("set.autoPickSeconds") ?? "推荐项倒计时代选"}</span><span class="set-row-val"><select name="auto_pick_seconds" data-pick="compact" data-title="${(0, shared.esc)(globalThis.DuomuI18n?.t("set.autoPickSeconds") ?? "推荐项倒计时代选")}">${typeof shared.autoPickSettingsOptions === "function" ? shared.autoPickSettingsOptions(s.auto_pick_seconds) : ""}</select></span></label>
          <small class="set-row-desc">${globalThis.DuomuI18n?.t("set.autoPickSecondsHint") ?? "只用于 Duomu 明确标为可代选、可撤回的推荐项；手动回答或开始自己写会取消。修改时长只影响新卡片，关闭会取消所有待代选。"}</small>
        </div>
        <label class="check"><input type="checkbox" name="bypass" ${s.ask_permissions ? "" : "checked"}><span>${setT("set.bypass", "跳过权限确认：Duomu 和它派出的 agent 直接跑命令、改文件，不停下来问你（重启 Duomu、新派的 agent 生效）")}</span></label>
        <label class="check"><input type="checkbox" name="auto_approve_command" ${autoCmd ? "checked" : ""}><span>${setT("set.autoApproveCmd", "自动同意权限申请（Yes and always allow）：agent 弹出命令或权限申请时自动选择 Yes and always allow，同时自动跳过升级提示并安静记录到「事件」；普通提问选择题和登录弹窗仍留给你确认（默认开启，保存后立即生效）")}<small class="muted" id="auto-cmd-hint" ${autoHint ? "" : "hidden"}>${autoHint}</small></span></label>
        <label class="check"><input type="checkbox" name="quiet_chat" ${s.quiet_chat ? "checked" : ""}> ${globalThis.DuomuI18n?.t("set.quietChat") ?? "安静回执：显示「已记下」，减少聊天里的后台状态和回报"}</label>
        <label class="check"><input type="checkbox" name="notify_stash" ${s.notify_stash ? "checked" : ""}> ${globalThis.DuomuI18n?.t("set.notifyStash") ?? "后台通知暂存：普通后台进度先放在输入框上方，下次发消息时一起带入（默认关闭）"}</label>
        <label class="check"><input type="checkbox" name="mobile_quickview" ${s.mobile_quickview ? "checked" : ""}> ${globalThis.DuomuI18n?.t("set.mobileQuickview") ?? "手机速览：在手机和平板的会话列表「+」旁显示速览入口，集中查看待处理、任务进展和已启用扩展（默认关闭，桌面不显示）"}</label>
        <label class="check"><input type="checkbox" name="paused" ${s.paused ? "checked" : ""}> ${globalThis.DuomuI18n?.t("set.paused") ?? "暂停投递：事件照收，先不交给 agent"}</label>
      </section>

      ${shared.leaderSettingsHTML(r.leader_mode)}
      <section class="card set-sec">
        <header class="set-head"><div><h4>${globalThis.DuomuI18n?.t("set.aliasTitle") ?? "启动 alias"}</h4><p>${globalThis.DuomuI18n?.t("set.aliasDesc") ?? "每台电脑 shell 配置里启动 claude、codex、agy 的 alias。上面选了 alias，就在那台电脑的 shell 里用它启动，带上它设的地址、密钥和模型。"}</p></div>
          <button type="button" class="btn small" data-act="alias-refresh">${globalThis.DuomuI18n?.t("set.aliasRefresh") ?? "重新读取"}</button></header>
        <div id="alias-list" class="alias-list"><p class="muted alias-empty">${globalThis.DuomuI18n?.t("set.aliasLoading") ?? "正在读取各台电脑的 alias…"}</p></div>
      </section>
      <div class="set-actions"><button type="button" class="btn small">${globalThis.DuomuI18n?.t("set.restartDuomu") ?? "重启 Duomu"}</button><span class="grow"></span><button class="btn primary small">${globalThis.DuomuI18n?.t("set.save") ?? "保存"}</button></div>
    </form>
    </div>`;
  }

  document.addEventListener("error", (e) => {
    if (!e.target.matches?.(".im-figure > .im-image")) return;
    e.target.hidden = true;
    e.target.nextElementSibling.hidden = false;
  }, true);
  (0, shared.$)("#auto-body").addEventListener("submit", async (e) => {
    e.preventDefault();
    const f = e.target;
    if (f.hasAttribute("data-bot-profile")) {
      const btn = f.querySelector("button");
      if (btn.disabled) return;
      const data = new FormData(f);
      const name = String(data.get("name") || "").trim(), avatar = data.get("avatar");
      if (!name && !avatar?.size) { (0, shared.toast)("请填写机器人名称或选择头像", "attn"); return; }
      if (avatar?.size > 2 * 1024 * 1024) { (0, shared.toast)("头像不能超过 2 MiB", "attn"); return; }
      if (!avatar?.size) data.delete("avatar");
      const id = f.closest("[data-ext]").dataset.ext;
      f.classList.add("dirty");
      const controls = f.querySelectorAll("input, button");
      controls.forEach((control) => { control.disabled = true; });
      (0, shared.busy)(btn, true, "保存中…");
      try {
        const res = await fetch(`/api/ext/${encodeURIComponent(id)}/bot-profile`, { method: "POST", body: data, credentials: "same-origin" });
        if (res.status === 401) { (0, shared.showLogin)(); throw new Error("登录已过期"); }
        const result = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(result.error || res.statusText);
        f.reset();
        f.classList.remove("dirty");
        (0, shared.toast)("资料已保存，请到飞书开放平台提交发布");
        if (data.has("bot_id")) await (0, shared.refreshExtAvatar)(id);
      } catch (err) { (0, shared.toast)(err.message, "attn"); }
      finally {
        (0, shared.busy)(btn, false, "保存资料");
        controls.forEach((control) => { control.disabled = false; });
      }
      return;
    }
    try {
      if (f.hasAttribute("data-bot-wizard-form")) {
        const v = (shared.autoData.ext?.extensions || []).find((x) => x.manifest.id === "lark-bot");
        if (shared.botWizard && v?.setting.enabled && !shared.extLogin) {
          const config = { ...shared.botWizard.config };
          if (!shared.botWizard.reconnect && config.login_method === "create") config.app_id = "";
          shared.extLogin = { id: "lark-bot", botID: shared.botWizard.id, config, until: Date.now() + 120_000, waiting: true };
          f.querySelector("button.primary").focus({ preventScroll: true });
          (0, shared.drawAuto)(shared.autoData.settings);
          (0, shared.extLoginStep)("lark-bot", "");
        }
      } else if (f.hasAttribute("data-bot-agent")) {
        await (0, shared.saveBotAgent)(f);
      } else if (f.hasAttribute("data-bot-personal-form")) {
        await (0, shared.setBotPersonal)(f.dataset.botPersonalForm, "begin", f.conversation.value, f.querySelector("button"));
      } else if (f.id === "timer-form") {
        const r = (0, shared.timerSpec)(f);
        if (r.err) { (0, shared.toast)(r.err, "attn"); return; }
        const text = f.text.value.trim();
        if (!text) { (0, shared.toast)(globalThis.DuomuI18n?.t("tm.needText") ?? "请填写「说什么」", "attn"); return; }
        const editId = f.dataset.editId || "";
        if (editId) {
          const body = (0, shared.timerUpdatePayload)(f, r);
          if (!Object.keys(body).length) {
            (0, shared.resetTimerForm)(f);
            return;
          }
          let saving = body;
          for (;;) {
            try {
              await (0, shared.api)(`/api/super/timers/${encodeURIComponent(editId)}`, { body: saving });
              break;
            } catch (err) {
              if (err.status === 404) {
                (0, shared.toast)(globalThis.DuomuI18n?.t("tm.deletedElsewhere") ?? "这条定时已被删除", "attn");
                (0, shared.resetTimerForm)(f);
                shared.invalidateAuto?.("timers");
                (0, shared.loadAuto)(null, { background: true });
                return;
              }
              if (err.code !== "timer_changed") throw err;
              saving = await (0, shared.resolveTimerConflict)(f, err.data, saving);
              if (!saving) return;
            }
          }
          (0, shared.resetTimerForm)(f);
          (0, shared.toast)(globalThis.DuomuI18n?.t("tm.saved", { spec: (0, shared.describeSpec)(r.spec) }) ?? `已保存：${(0, shared.describeSpec)(r.spec)}`);
        } else {
          const body = { spec: r.spec, text: f.text.value, title: f.title_text?.value.trim() || "", target: f.target.value, owner: "you", thread: f.channel?.value || "", ...(0, shared.timerTimezoneFields)(f) };
          if (r.at) body.at = r.at;
          await (0, shared.api)("/api/super/timers", { body });
          (0, shared.resetTimerForm)(f);
          (0, shared.toast)(globalThis.DuomuI18n?.t("tm.added", { spec: (0, shared.describeSpec)(r.spec) }) ?? `已添加：${(0, shared.describeSpec)(r.spec)}`);
        }
        shared.invalidateAuto?.("timers");
        (0, shared.loadAuto)(null, { background: true });
      } else if (f.id === "market-form") {
        const btn = f.querySelector("button.primary"); (0, shared.busy)(btn);
        try {
          const isGit = f.source_kind.value === "git";
          const body = { repo: f.repo.value, ref: f.ref.value };
          if (isGit) body.fetch_machine = f.fetch_machine.value;
          else body.token = f.token.value;
          shared.autoData.markets = await (0, shared.api)("/api/ext-markets", { body });
          f.reset();
          f.source_kind.dispatchEvent(new Event("change"));
          (0, shared.toast)("市场已添加");
        } catch (err) { (0, shared.toast)(err.message, "attn"); await (0, shared.fetchAuto)("markets").catch(() => {}); }
        (0, shared.busy)(btn, false);
        (0, shared.drawAuto)(shared.autoData.settings);
      } else if (f.hasAttribute("data-ext-secret")) {
        const id = f.closest("[data-ext]").dataset.ext;
        if (shared.extLogin?.id === id && shared.extLogin.botID) {
          const btn = f.querySelector("button:not([type=button])");
          if (btn.disabled) return;
          const secret = f.secret.value;
          f.secret.value = "";
          btn.focus({ preventScroll: true });
          (0, shared.busy)(btn);
          try { await (0, shared.extLoginStep)(id, f.dataset.extSecret, secret); }
          finally { (0, shared.busy)(btn, false); }
        } else {
          const r = await (0, shared.api)(`/api/ext/${encodeURIComponent(id)}/login`, { body: { step: f.dataset.extSecret, secret: f.secret.value } });
          f.secret.value = "";
          const st = r.step || {};
          if (st.done) { shared.extLogin = null; (0, shared.toast)("已登录"); }
          else if (st.kind === "secret") shared.extLogin = { id, kind: st.kind, label: st.label, step: st.step, hint: st.hint, error: st.error };
          // Taken, the sign-in goes on (WeChat: the phone's number, then the scan is confirmed).
          else { shared.extLogin = { id, kind: st.kind, step: st.step, url: st.url, img: r.qr || shared.extLogin?.img, hint: st.hint, error: st.error }; (0, shared.extLoginStep)(id, st.step); return; }
          await (0, shared.fetchAuto)("ext").catch(() => {});
          (0, shared.drawAuto)(shared.autoData.settings);
        }
      } else if (f.id === "ext-settings-form") {
        const reaction = f.querySelector('input[name="working_reaction"]'), save = f.querySelector(".form-actions .btn");
        const badge = globalThis.duomuExtBadge?.value(f) || {}, badgeLeft = globalThis.duomuExtBadge?.checking(f);
        (0, shared.busy)(save); // checking the app takes a few seconds
        try { await (0, shared.api)("/api/ext/settings", { body: { trigger: f.trigger.value, other_trigger_enabled: f.other_trigger_enabled.checked, other_trigger: f.other_trigger.value, footer: f.footer.value, footer_color: f.footer_color.value, ...(reaction ? { working_reaction: reaction.value } : {}), ...badge } }); }
        finally { (0, shared.busy)(save, false); }
        if (f.self_mention) {
          const ok = await (0, shared.extConfigure)("larkx", { config: { self_mention: f.self_mention.checked }, merge_config: true });
          if (!ok) return;
        }
        (0, shared.toast)(badgeLeft ? globalThis.DuomuI18n?.t("ext.badgeLeft") ?? "其他设置已保存；角标发送正在检查，没有改动，请稍后再保存" : "已保存");
        (0, shared.fetchAuto)("ext").catch(() => {});
      } else if (f.classList.contains("mem-edit")) {
        const path = f.closest("[data-path]").dataset.path;
        await (0, shared.api)("/api/super/memory", { body: { path, text: f.text.value } });
        shared.invalidateMemText?.(path);
        (0, shared.taskMemoryChanged)(path);
        (0, shared.goalsChanged)(path);
        shared.memEditing = false;
        (0, shared.toast)(globalThis.DuomuI18n?.t("set.saved") ?? "已保存");
        (0, shared.loadAuto)();
      }
    } catch (err) { (0, shared.toast)(err.message, "attn"); }
  });

});
