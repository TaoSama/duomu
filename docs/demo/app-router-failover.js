duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get routerFailoverPrimaryHTML() { return routerSection.primaryHTML; },
    get routerFailoverSettingsHTML() { return routerSection.settingsHTML; },
    get routerFailoverValues() { return routerSection.values; },
    get bindRouterFailoverSettings() { return routerSection.bindSettings; },
    get restoreRouterFailoverDraft() { return routerSection.restoreDraft; },
    get dispatchFailoverPrimaryHTML() { return dispatchSection.primaryHTML; },
    get dispatchFailoverSettingsHTML() { return dispatchSection.settingsHTML; },
    get dispatchFailoverValues() { return dispatchSection.values; },
    get bindDispatchFailoverSettings() { return dispatchSection.bindSettings; },
    get restoreDispatchFailoverDraft() { return dispatchSection.restoreDraft; },
    get renderRouterFailover() { return render; },
    get refillFailoverModels() { return refillModels; },
    get focusRouterFailoverSettings() { return focusSettings; },
    get focusDispatchFailoverNext() { return focusDispatchNext; },
  };

  const MAX_SLOTS = 3, DEFAULT_POOL_RETRIES = 2, poolRetries = [1, 2, 3, -1];
  const t = (key, vars) => globalThis.DuomuI18n.t(`fallback.${key}`, vars);
  const esc = (value) => shared.esc(value);
  const icon = (name) => shared.ico(name);
  const date = (value) => globalThis.duomuRouterRecovery.recoveryDate(value);
  const agentKinds = () => shared.AGENT_KINDS.map(([kind, label]) => [shared.aliasKind(kind), label]);
  const kindGlyph = (kind) => kind === "antigravity" ? "agy" : kind;
  const backup = (fallback) => globalThis.duomuRouterRecovery.backupName(fallback, Object.fromEntries(agentKinds()));
  const opts = (items, selected) => items.map(([value, label]) =>
    `<option value="${esc(value)}"${value === selected ? " selected" : ""}>${esc(label)}</option>`).join("");
  const kindOpts = (selected) => agentKinds().map(([value, label]) =>
    `<option value="${esc(value)}" data-glyph="${esc(kindGlyph(value))}"${value === selected ? " selected" : ""}>${esc(label)}</option>`).join("");
  const checked = (state) => state ? " checked" : "";
  const retryValue = (retry, isPool) => isPool ? (poolRetries.includes(retry) ? retry : DEFAULT_POOL_RETRIES) : 0;
  const getSlot = (row, field) => row.querySelector(`[data-slot-field="${field}"]`);
  const focusControl = (el) => (el?._pick || el)?.focus();
  globalThis.DuomuI18n?.onChange?.(() => {
    const old = shared.pickOpen;
    if (!old || old.isConnected) return;
    if (old.hasAttribute("data-fallback-primary-retry")) {
      shared.rebindPick(document.getElementById("settings-form")?.elements.namedItem(old.name));
    } else if (old.dataset.slotField) {
      const section = document.getElementById(old.closest(".fb-section")?.id);
      const live = section?.querySelector(`.fb-row[data-slot-id="${CSS.escape(old.closest(".fb-row").dataset.slotId)}"]`);
      shared.rebindPick(live && getSlot(live, old.dataset.slotField));
    }
  });

  const modelTitle = () => globalThis.DuomuI18n.t("set.model");

  // Why a check failed, in words that fit a status pill; "" when it is anything else.
  const knownProbeError = (result) => result?.reason_code === "model_unavailable" ? t("modelUnavailable") : "";

  function retryOptions(n, choices) {
    return opts(choices.map((value) => [value, t(value === 0 ? "retryOff" : value === -1 ? "retryUnlimited" : "retryCount", { n: value })]), n);
  }

  function slotHTML(slot, index) {
    const { id, kind, alias = "", model = "", machine = "", enabled } = slot;
    const number = index + 1;
    const value = retryValue(slot.same_alias_max_retries, slot.account_mode === "pool");
    const label = (key) => esc(t(key, { n: number }));
    const action = (key, ico, disabled, danger = false) =>
      `<button type="button" class="icon-btn${danger ? " danger" : ""}" data-slot-action="${key}" aria-label="${label(key)}"${disabled ? " disabled" : ""}>${icon(ico)}</button>`;
    const computer = globalThis.DuomuI18n.t("set.computer");
    const field = (name, title, html, attrs = "") => `<label class="fb-cell"><span>${esc(title)}</span>
      <select data-slot-field="${name}"${attrs} data-title="${esc(title)}" aria-label="${esc(t("slotField", { n: number, field: title }))}">${html}</select></label>`;
    return `<div class="fb-row${enabled ? "" : " off"}" data-slot-id="${esc(id)}" data-initial="${esc(JSON.stringify(slot))}">
      <label class="fb-idx"><input type="checkbox" data-slot-field="enabled" aria-label="${label("enable")}"${checked(enabled)}><span>#${number}</span></label>
      ${field("kind", "Agent", kindOpts(kind))}
      ${field("alias", "Alias", shared.aliasOpts([], alias))}
      ${field("model", modelTitle(), opts([[model, model || globalThis.DuomuI18n.t("set.default")]], model), ` data-value="${esc(model)}"${alias ? " disabled" : ""}`)}
      ${field("machine", computer, shared.machineOptions(shared.machineChoices(machine), machine))}
      ${field("retry", t("retries"), retryOptions(value, [0, ...poolRetries]))}
      <div class="fb-status" data-slot-status></div>
      <div class="fb-ops">${action("up", "arrow-up", index === 0)}${action("down", "arrow-down", false)}${action("remove", "x", false, true)}</div>
    </div>`;
  }

  function slotValues(row) {
    const initial = JSON.parse(row.dataset.initial);
    const kind = getSlot(row, "kind").value;
    const alias = getSlot(row, "alias").value;
    const machine = getSlot(row, "machine").value;
    const retries = +getSlot(row, "retry").value;
    const account_mode = poolRetries.includes(retries) ? "pool" : "single";
    const modelSel = getSlot(row, "model");
    const model = modelSel.dataset.value ?? modelSel.value; // data-value until the list is in
    const sameTarget = kind === initial.kind && alias === (initial.alias || "");
    // The effort is not shown here, so it only stays with the model it was saved for.
    const sameModel = alias || model === (initial.model || "");
    const config = {
      ...(sameTarget && { ...(sameModel && { effort: initial.effort }), ...(!alias && { args: initial.args }) }),
      ...(!alias && model && { model }),
    };
    return {
      id: row.dataset.slotId, enabled: getSlot(row, "enabled").checked, kind, alias, machine,
      ...config, account_mode, same_alias_max_retries: retryValue(retries, account_mode === "pool"),
    };
  }

  function updateBar(el, view, settings = false) {
    if (!el) return;
    el.hidden = !view;
    el.dataset.tone = view?.tone || "";
    const text = settings && view ? `<strong>${esc(view.text)}</strong> · ${esc(view.detail)}` : esc(view?.text || "");
    const title = view?.hint && view.at ? ` title="${esc(view.hint)}"` : "";
    const hint = view?.hint && !view.at ? ` · ${esc(view.hint)}` : "";
    const html = !view ? "" : `<div class="fb-bar-text"${title}><span class="dot ${view.dot}" aria-hidden="true"></span><span>${text}${hint}</span></div>
      ${view.actions.some(Boolean) ? `<div class="fb-bar-actions">${view.actions.join("")}</div>` : ""}`;
    if (html !== el._html) {
      el.innerHTML = el._html = html;
      if (!settings) shared.taskDock?.syncPanel?.();
    }
  }

  function probeMessage(result, { keepBackup = false, dispatch = false } = {}) {
    if (result?.status === "healthy") return t(dispatch ? "dispatchPrimaryHealthy" : "primaryHealthy");
    if (result?.status === "unsupported") return t(dispatch ? "dispatchPrimarySkipProbe" : "primarySkipProbe");
    if (result?.status === "error") {
      if (result.reason_code === "complex_alias") return t(keepBackup ? "complexAliasKeepBackup" : "complexAlias");
      return knownProbeError(result) || result.reason || t("checkFailed");
    }
    if (result?.status !== "limited") return "";
    const at = date(result.cooldown_end || result.cooldown_until);
    if (dispatch) return at ? t("dispatchPrimaryLimitedUntil", { at }) : t("dispatchPrimaryLimited");
    return at ? t("primaryLimitedUntil", { at }) : t("primaryLimited");
  }

  function createFailoverSection({ sectionId, fieldPrefix, titleKey, primaryAccountKey, primaryHintAttr, probePath, getSnapshot, primaryFields, hasAutoRestore, hasCooldownBar, slotIdPrefix, isDispatch = false }) {
    const enabledName = `${fieldPrefix}_enabled`, modeName = `${fieldPrefix}_primary_mode`, retryName = `${fieldPrefix}_primary_retry`;
    const cooldownName = `${fieldPrefix}_base_cooldown`, autoRestoreName = `${fieldPrefix}_auto_restore`;
    const sectionOf = (form) => form.querySelector(`#${sectionId}`);

    function primaryHTML(policy = {}) {
      const isPool = policy.primary_account_mode === "pool";
      return `<div class="set-row-field-wrap"><label class="set-row-field"><span class="set-row-key">${esc(t(primaryAccountKey))}</span><span class="set-row-val"><select data-fallback-primary-mode name="${modeName}" data-title="${esc(t(primaryAccountKey))}">
        ${opts([["single", t("single")], ["pool", t("pool")]], isPool ? "pool" : "single")}
      </select></span></label><small class="set-row-desc" ${primaryHintAttr} hidden>${esc(t("spotPool"))}</small></div>
      <label class="set-row-field"><span class="set-row-key">${esc(t("retries"))}</span><span class="set-row-val"><select data-fallback-primary-retry name="${retryName}" data-title="${esc(t("retries"))}"${isPool ? "" : " disabled"}>
        ${retryOptions(retryValue(policy.primary_same_alias_retries, isPool), isPool ? poolRetries : [0])}
      </select></span></label>`;
    }

    function settingsHTML(policy = {}) {
      const base = policy.base_cooldown_minutes || 15;
      const choices = [...new Set([15, 30, 60, base])].sort((a, b) => a - b);
      const chain = policy.chain || [];
      const headers = [t("order"), "Agent", "Alias", modelTitle(), globalThis.DuomuI18n.t("set.computer"), t("retries"), t("actions")];
      const cooldownBar = hasCooldownBar ? '<div class="fb-cooldown" data-fallback-cooldown data-inline-notice role="status" hidden></div>' : "";
      const autoRestoreField = hasAutoRestore
        ? `<label class="set-row-field"><span class="set-row-key">${esc(t("afterCooldown"))}</span><span class="set-row-val"><select name="${autoRestoreName}" data-title="${esc(t("afterCooldown"))}">
          ${opts([["prompt", t("prompt")], ["auto", t("auto")]], policy.auto_restore ? "auto" : "prompt")}
        </select></span></label>`
        : "";
      return `<section class="card set-sec fb-section" id="${sectionId}">
      <header class="set-head fb-head set-row-head">
        <label class="check"><input type="checkbox" name="${enabledName}"${checked(policy.enabled)}><span>${esc(t(titleKey))}</span></label>
        <div class="fb-head-actions set-row-acts">
          <button type="button" class="btn small" data-slot-action="check">${esc(t("check"))}</button>
          <button type="button" class="btn small" data-slot-action="add"${chain.length >= MAX_SLOTS ? " disabled" : ""}>${icon("plus")}${esc(t("add"))}</button>
        </div>
      </header>
      ${cooldownBar}
      <div class="fb-list fb-agents">
        <div class="fb-list-head" aria-hidden="true">${headers.map((header) => `<span>${esc(header)}</span>`).join("")}</div>
        <div class="fb-chain">${chain.map(slotHTML).join("")}</div>
        <div class="fb-empty"${chain.length ? " hidden" : ""}>${esc(t("empty"))}</div>
      </div>
      <div class="set-grid set-row-fields set-row-divided fb-policy">
        <label class="set-row-field"><span class="set-row-key">${esc(t("backoff"))}</span><span class="set-row-val"><select name="${cooldownName}" data-title="${esc(t("backoff"))}">${opts(choices.map((n) => [n, t("backoffMinutes", { n })]), base)}</select></span></label>
        ${autoRestoreField}
      </div>
    </section>`;
    }

    function values(form, saved = {}) {
      const section = sectionOf(form);
      if (!section) return undefined;
      const primaryMode = form[modeName].value;
      const out = {
        enabled: form[enabledName].checked,
        primary_account_mode: primaryMode,
        primary_same_alias_retries: retryValue(+form[retryName].value, primaryMode === "pool"),
        base_cooldown_minutes: +form[cooldownName].value,
        respect_reset: saved.respect_reset ?? true,
        max_cooldown_hours: saved.max_cooldown_hours || 168,
        chain: [...section.querySelectorAll(".fb-row")].map(slotValues),
      };
      if (hasAutoRestore) out.auto_restore = form[autoRestoreName].value === "auto";
      return out;
    }

    function syncPrimaryRetry(form, preferred) {
      const picker = form[retryName];
      const previous = +picker.value;
      if (poolRetries.includes(previous)) picker.dataset.poolRetry = previous;
      const isPool = form[modeName].value === "pool";
      picker.disabled = !isPool;
      picker.innerHTML = retryOptions(retryValue(preferred ?? +picker.dataset.poolRetry, isPool), isPool ? poolRetries : [0]);
      shared.syncPick?.(picker);
    }

    function restoreDraft(form, draft) {
      if (!draft) return;
      const section = sectionOf(form);
      if (!section || !form[modeName] || !form[retryName]) return;
      const retry = form[retryName];
      form[modeName].value = draft.primary_account_mode;
      shared.syncPick?.(form[modeName]);
      syncPrimaryRetry(form, draft.primary_same_alias_retries);
      retry.value = draft.primary_same_alias_retries;
      shared.syncPick?.(retry);
      shared.syncPick?.(form[cooldownName]);
      if (hasAutoRestore && form[autoRestoreName]) shared.syncPick?.(form[autoRestoreName]);
      section.querySelector(".fb-chain").innerHTML = draft.chain.map(slotHTML).join("");
    }

    async function refreshSlot(row, field) {
      const model = getSlot(row, "model");
      model._seq = (model._seq || 0) + 1; // a list still on its way is for the old choice
      if (field) shared.setModelRetry(model, null);
      if (field === "kind" || (field === "alias" && getSlot(row, "alias").value)) model.dataset.value = "";
      if (await refreshSlotAliases(row, !field || field === "alias")) await fillSlotModel(row);
    }

    async function fillSlotModel(row, refresh = false) {
      const model = getSlot(row, "model");
      const filled = await shared.fillModelPicker(model, {
        kind: getSlot(row, "kind").value, machine: getSlot(row, "machine").value, alias: getSlot(row, "alias").value, refresh,
        reload: () => fillSlotModel(row, true),
        changed: () => {
          row._probe = null;
          syncRows(row.closest(".fb-section"));
          row.closest("form")._updateSettingsActions?.();
        },
      });
      if (!filled || !row.isConnected) return;
      syncRows(row.closest(".fb-section"));
      if (shared.pickOpen === model) shared.rebindPick(model);
    }

    // Whether the row still wants these aliases once they are in.
    async function refreshSlotAliases(row, keep) {
      const kind = getSlot(row, "kind").value;
      const machine = getSlot(row, "machine").value;
      const select = getSlot(row, "alias");
      const selected = select.value;
      const generation = select._aliasGen = (select._aliasGen || 0) + 1;
      const list = await shared.aliasesOn(machine);
      if (!row.isConnected || select._aliasGen !== generation) return false;
      const matching = shared.aliasesOfKind(list, kind);
      const want = keep ? selected : shared.keptAlias(list, matching, selected);
      select.innerHTML = shared.aliasOpts(matching, want);
      select.value = want;
      select.title = select.selectedOptions?.[0]?.textContent || "";
      row._aliasSuggestsPool = matching.some((alias) => alias.name === want && alias.base_url);
      shared.syncPick?.(select);
      if (shared.pickOpen === select) shared.rebindPick(select);
      renderSlotStatus(row);
      return true;
    }

    function renderSlotStatus(row) {
      const slot = slotValues(row), fallback = getSnapshot();
      const run = fallback?.current;
      const initial = JSON.parse(row.dataset.initial);
      const configured = slot.kind === initial.kind && slot.alias === (initial.alias || "") && slot.machine === (initial.machine || "") &&
        (slot.alias || (slot.model || "") === (initial.model || ""));
      const poolStatus = configured && fallback?.slots?.find((item) => item.id === slot.id);
      const probe = row._probe || poolStatus;
      const matches = !isDispatch && run && run.kind === slot.kind && (run.alias || "") === slot.alias && (run.machine || "") === slot.machine &&
        (slot.alias || (run.model || "") === (slot.model || ""));
      const state = !slot.enabled ? "disabled"
        : (!isDispatch && fallback?.current_slot_id === slot.id && matches && fallback.phase !== "exhausted")
          ? "active"
          : probe?.status || "unknown";
      const at = date(probe?.cooldown_end || probe?.cooldown_until);
      const label = {
        active: t("enabled"), disabled: t("disabled"), healthy: t("healthy"), error: knownProbeError(probe) || t("checkFailed"),
        unsupported: t("skipProbe"),
        limited: at ? t("slotLimited", { at }) : t("limited"), unknown: t("slotUnknown"),
      }[state] || t("slotUnknown");
      const tone = { active: "ok", healthy: "ok", limited: "attn", error: "bad", unsupported: "plain" }[state];
      const suggest = slot.account_mode === "single" && (row._aliasSuggestsPool || probe?.suggest_pool);
      const status = row.querySelector("[data-slot-status]");
      const datedLimit = state === "limited" && at;
      const html = `<span${tone ? ` class="pill ${tone}"` : ""}${datedLimit ? ` title="${esc(label)}" aria-label="${esc(label)}"` : ""}>${esc(datedLimit ? at : label)}</span>${suggest ? `<small>${esc(t("spotPool"))}</small>` : ""}`;
      if (status._html !== html) status.innerHTML = status._html = html;
    }

    function renderCooldownBar(section, rows = [...section.querySelectorAll(".fb-row")]) {
      if (!hasCooldownBar) return;
      const fallback = getSnapshot();
      const localizedHint = fallback?.reset_hint ? (globalThis.DuomuI18n?.localizeAlertText?.(fallback.reset_hint) ?? fallback.reset_hint) : "";
      const hint = localizedHint ? t("primaryResetHint", { hint: localizedHint }) : "";
      const at = date(fallback?.primary_cooldown_end);
      const cooling = fallback?.phase === "active" && (at || hint);
      const index = cooling ? rows.findIndex((row) => row.dataset.slotId === fallback.current_slot_id && getSlot(row, "enabled").checked) : -1;
      const notice = fallback && globalThis.duomuInlineNotice?.("router-cooldown", cooling
        ? [fallback.switch_gen, fallback.current_slot_id, fallback.primary_cooldown_end, fallback.reset_hint] : null);
      updateBar(section.querySelector("[data-fallback-cooldown]"), cooling && !notice?.hidden ? {
        tone: "active", dot: "quota-cooling", hint, at,
        text: at ? t("coolingLabel", { at }) : t("cooling"),
        detail: index >= 0
          ? t("onBackup", { backup: backup({ ...fallback, current_slot_number: index + 1 }) })
          : t("noSelectedBackup"),
        actions: [fallback.primary_probe_unsupported
          ? `<button type="button" class="btn small primary" data-fallback-action="restore" data-fallback-skip-probe="true">${esc(t("skipProbeRestore"))}</button>`
          : `<button type="button" class="btn small" data-fallback-action="probe-primary">${esc(t("probe"))}</button>`, notice?.button || ""],
      } : null, true);
    }

    function syncRows(section) {
      const rows = [...section.querySelectorAll(".fb-row")];
      section.querySelector(".fb-empty").hidden = rows.length > 0;
      section.querySelector(".fb-list-head").hidden = rows.length === 0;
      section.querySelector('[data-slot-action="add"]').disabled = rows.length >= MAX_SLOTS;
      rows.forEach((row, index) => {
        const n = index + 1;
        row.classList.toggle("off", !getSlot(row, "enabled").checked);
        row.querySelector(".fb-idx span").textContent = `#${n}`;
        getSlot(row, "enabled").setAttribute("aria-label", t("enable", { n }));
        for (const action of ["up", "down", "remove"]) {
          const button = row.querySelector(`[data-slot-action="${action}"]`);
          button.setAttribute("aria-label", t(action, { n }));
          button.disabled = (action === "up" && index === 0) || (action === "down" && index === rows.length - 1);
        }
        for (const name of ["kind", "alias", "model", "machine", "retry"]) {
          const sel = getSlot(row, name);
          sel.setAttribute("aria-label", t("slotField", { n, field: sel.dataset.title }));
          if (!sel.disabled && sel.selectedOptions?.[0]) sel.title = sel.selectedOptions[0].textContent || "";
          shared.syncPick?.(sel);
        }
        renderSlotStatus(row);
      });
      renderCooldownBar(section, rows);
    }

    function bindSettings(form, draft) {
      const section = sectionOf(form);
      if (!section) return;
      const chain = section.querySelector(".fb-chain");
      const primaryHint = form.querySelector(`[${primaryHintAttr}]`);
      let primarySuggest = false;
      let primaryProbeSuggest = false;
      const watchedPrimary = [primaryFields.kind, primaryFields.machine, primaryFields.alias];
      const showPrimaryHint = () => {
        if (!primaryHint) return;
        const fallback = getSnapshot();
        const primary = fallback?.primary;
        const bound = !isDispatch && fallback?.suggest_pool && shared.aliasKind(primary?.kind) === form[primaryFields.kind]?.value &&
          (primary.alias || "") === (form[primaryFields.alias]?.value || "") && (primary.machine || "") === (form[primaryFields.machine]?.value || "");
        primaryHint.hidden = form[modeName].value === "pool" || !(primarySuggest || primaryProbeSuggest || bound);
      };
      section._showPrimaryHint = showPrimaryHint;
      const refreshPrimary = async () => {
        const machine = form[primaryFields.machine]?.value || "", name = form[primaryFields.alias]?.value || "";
        const all = await shared.aliasesOn(machine);
        if (!form.isConnected || machine !== (form[primaryFields.machine]?.value || "") || name !== (form[primaryFields.alias]?.value || "")) return;
        primarySuggest = all.some((alias) => alias.name === name && alias.base_url);
        showPrimaryHint();
      };
      form[modeName].addEventListener("change", () => {
        syncPrimaryRetry(form);
        showPrimaryHint();
      });
      form.addEventListener("change", (event) => {
        if (watchedPrimary.includes(event.target.name)) {
          primaryProbeSuggest = false;
          refreshPrimary();
        }
        if (event.target === form[enabledName]) renderSection();
      });
      chain.addEventListener("change", (event) => {
        const row = event.target.closest(".fb-row");
        if (!row) return;
        row._probe = null;
        const field = event.target.dataset.slotField;
        if (field === "kind" || field === "alias" || field === "machine") {
          row._aliasSuggestsPool = false;
          void refreshSlot(row, field);
        }
        syncRows(section);
      });
      section.addEventListener("click", async (event) => {
        const button = event.target.closest("[data-slot-action]");
        if (!button || button.disabled || button.getAttribute("aria-busy") === "true") return;
        const action = button.dataset.slotAction;
        if (action === "check") {
          if (!form.reportValidity()) return;
          const settings = draft();
          shared.busy(button);
          try {
            const result = await shared.api(probePath, { body: { settings } });
            if (!form.isConnected || JSON.stringify(settings) !== JSON.stringify(draft())) return;
            primaryProbeSuggest = !!result.primary?.suggest_pool;
            showPrimaryHint();
            const byID = new Map((result.chain || []).map((entry) => [entry.id, entry]));
            chain.querySelectorAll(".fb-row").forEach((row) => {
              row._probe = byID.get(row.dataset.slotId);
            });
            shared.toast(probeMessage(result.primary, { dispatch: isDispatch }) || t("checked"), result.primary?.status === "error" ? "attn" : "");
          } catch (err) {
            shared.toast(err.message, "attn");
          } finally {
            shared.busy(button, false);
            syncRows(section);
          }
          return;
        }
        let focusTarget = null;
        if (action === "add") {
          const id = slotIdPrefix + crypto.getRandomValues(new Uint32Array(2)).join("_");
          const defaultKind = form[primaryFields.kind]?.value === "codex" ? "claude" : "codex";
          chain.insertAdjacentHTML("beforeend", slotHTML({ id, kind: defaultKind, enabled: true }, chain.children.length));
          const row = chain.lastElementChild;
          row.querySelectorAll("select").forEach((sel) => shared.enhance?.(sel));
          void refreshSlot(row);
          focusTarget = getSlot(row, "kind");
        } else {
          const row = button.closest(".fb-row");
          if (action === "remove") {
            const n = [...chain.children].indexOf(row) + 1;
            if (!await shared.ask({ title: t("remove", { n }), warn: true })) return;
            const next = row.nextElementSibling || row.previousElementSibling;
            row.remove();
            focusTarget = next ? getSlot(next, "kind") : section.querySelector('[data-slot-action="add"]');
          }
          if (action === "up") chain.insertBefore(row, row.previousElementSibling);
          if (action === "down") chain.insertBefore(row.nextElementSibling, row);
          if (action !== "remove") focusTarget = getSlot(row, "enabled");
        }
        syncRows(section);
        focusControl(focusTarget);
        form._updateSettingsActions?.();
      });
      syncRows(section);
      void refreshPrimary();
      chain.querySelectorAll(".fb-row").forEach((row) => { void refreshSlot(row); });
      renderSection();
    }

    function refillModels() {
      document.querySelectorAll(`#${sectionId} .fb-row`).forEach((row) => {
        if (!getSlot(row, "model")._pick?.classList.contains("editing")) void fillSlotModel(row);
      });
    }

    function renderSection() {
      const section = shared.$(`#${sectionId}`);
      if (!section) return;
      section._showPrimaryHint?.();
      renderCooldownBar(section);
      section.querySelectorAll(".fb-row").forEach(renderSlotStatus);
    }

    return { primaryHTML, settingsHTML, values, bindSettings, restoreDraft, renderSection, refillModels };
  }

  const routerSection = createFailoverSection({
    sectionId: "router-failover-settings", fieldPrefix: "failover", titleKey: "title", primaryAccountKey: "primaryAccount",
    primaryHintAttr: "data-fallback-primary-hint", probePath: "/api/super/router/fallback/probe",
    getSnapshot: () => shared.sup.router?.fallback,
    primaryFields: { kind: "router_kind", alias: "router_alias", machine: "router_machine" },
    hasAutoRestore: true, hasCooldownBar: true, slotIdPrefix: "fb_",
  });

  const dispatchSection = createFailoverSection({
    sectionId: "dispatch-failover-settings", fieldPrefix: "dispatch_failover", titleKey: "dispatchTitle", primaryAccountKey: "dispatchAccount",
    primaryHintAttr: "data-dispatch-fallback-primary-hint", probePath: "/api/super/dispatch/fallback/probe",
    getSnapshot: () => shared.sup.dispatch_fallback,
    primaryFields: { kind: "worker_kind", alias: "worker_alias", machine: "worker_machine" },
    hasAutoRestore: false, hasCooldownBar: false, slotIdPrefix: "dfb_", isDispatch: true,
  });

  function render() {
    shared.renderResourceAlerts?.();
    routerSection.renderSection();
    dispatchSection.renderSection();
  }

  function refillModels() {
    routerSection.refillModels();
    dispatchSection.refillModels();
  }

  let actionInFlight = null;
  let focusTargetId = "";
  function focusDispatchNext() {
    focusTargetId = "dispatch-failover-settings";
  }
  function focusSettings() {
    if (!focusTargetId) return;
    const section = shared.$(`#${focusTargetId}`);
    if (!section) return;
    focusTargetId = "";
    section.scrollIntoView({ block: "start" });
    section.querySelector("input")?.focus({ preventScroll: true });
  }

  const current = () => shared.sup.router?.fallback;
  document.addEventListener("click", async (event) => {
    if (event.target.closest("[data-fallback-settings-link]")) focusTargetId = "router-failover-settings";
    if (event.target.closest("[data-dispatch-fallback-settings-link]")) focusTargetId = "dispatch-failover-settings";
    const button = event.target.closest("[data-fallback-action]");
    if (!button || button.disabled) return;
    let action = button.dataset.fallbackAction;
    let skipProbe = action === "restore" && button.dataset.fallbackSkipProbe === "true";
    // A manual restore supersedes a pending probe, including its late toast or confirmation.
    if (actionInFlight && !(skipProbe && actionInFlight.action === "probe-primary")) return;
    const request = { action };
    const { phase, switch_gen: generation, primary } = current() || {};
    const primaryKey = JSON.stringify(primary || null);
    const directBody = { skip_probe: true, switch_gen: generation, primary };
    const body = action === "recover" ? {
      id: button.dataset.fallbackId, entry_id: button.dataset.fallbackEntry, switch_gen: generation,
    } : skipProbe ? directBody : {};
    const label = button.textContent;
    const probing = action === "probe-primary" || (action === "restore" && !skipProbe);
    actionInFlight = request;
    shared.busy(button, true, probing ? t("probing") : undefined);
    try {
      let result = await shared.api(`/api/super/router/fallback/${action}`, { body });
      if (actionInFlight !== request || action === "dismiss") return;
      const sameState = () => actionInFlight === request && current()?.phase === phase && current()?.switch_gen === generation
        && JSON.stringify(current()?.primary || null) === primaryKey;
      const sameOutage = () => phase === "exhausted" && sameState();
      if (action === "probe-primary" && result.status === "healthy" && sameOutage()) {
        if (await shared.ask({ title: t("restoreAsk"), ok: t("restore") }) && sameOutage()) {
          action = "restore";
          skipProbe = true;
          result = await shared.api("/api/super/router/fallback/restore", { body: directBody });
        }
      } else if ((action === "probe-primary" || (action === "restore" && !skipProbe)) && result.status === "unsupported" && sameState()) {
        if (await shared.ask({ title: t("skipProbeRestoreAsk"), ok: t("skipProbeRestore"), compact: true }) && sameState()) {
          action = "restore";
          skipProbe = true;
          result = await shared.api("/api/super/router/fallback/restore", { body: directBody });
        } else {
          return;
        }
      }
      if (actionInFlight !== request) return;
      const keepBackup = ["active", "primary_ready"].includes(current()?.phase);
      const restored = action === "restore" && (result.status === "healthy" || (["unsupported", "requested"].includes(result.status) && skipProbe));
      const message = action === "recover" ? t("switchRequested")
        : restored ? t("restoreRequested") : probeMessage(result, { keepBackup });
      if (message) shared.toast(message, ["limited", "error"].includes(result.status) ? "attn" : "");
    } catch (err) {
      if (actionInFlight !== request) return;
      const keepBackup = ["active", "primary_ready"].includes(current()?.phase);
      shared.toast(probeMessage(err.data, { keepBackup }) || err.message, "attn");
    } finally {
      shared.busy(button, false, probing ? label : undefined);
      if (actionInFlight === request) actionInFlight = null;
    }
  });
});
