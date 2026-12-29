duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get routerFailoverPrimaryHTML() { return primaryHTML; },
    get routerFailoverSettingsHTML() { return settingsHTML; },
    get routerFailoverValues() { return values; },
    get bindRouterFailoverSettings() { return bindSettings; },
    get restoreRouterFailoverDraft() { return restoreDraft; },
    get renderRouterFailover() { return render; },
    get focusRouterFailoverSettings() { return focusSettings; },
  };

  const MAX_SLOTS = 3, DEFAULT_POOL_RETRIES = 2, poolRetries = [1, 2, 3, -1];
  const t = (key, vars) => globalThis.DuomuI18n.t(`fallback.${key}`, vars);
  const esc = (value) => shared.esc(value);
  const icon = (name) => shared.ico(name);
  const current = () => shared.sup.router?.fallback;
  const sectionOf = (form) => form.querySelector("#router-failover-settings");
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

  function retryOptions(n, choices) {
    return opts(choices.map((value) => [value, t(value === 0 ? "retryOff" : value === -1 ? "retryUnlimited" : "retryCount", { n: value })]), n);
  }

  function primaryHTML(policy = {}) {
    const isPool = policy.primary_account_mode === "pool";
    return `<div class="srow-field-wrap"><label class="srow-field"><span class="srow-key">${esc(t("primaryAccount"))}</span><span class="srow-val"><select data-fallback-primary-mode name="failover_primary_mode" data-pick="compact" data-title="${esc(t("primaryAccount"))}">
        ${opts([["single", t("single")], ["pool", t("pool")]], isPool ? "pool" : "single")}
      </select></span></label><small class="srow-desc" data-fallback-primary-hint hidden>${esc(t("spotPool"))}</small></div>
      <label class="srow-field"><span class="srow-key">${esc(t("retries"))}</span><span class="srow-val"><select data-fallback-primary-retry name="failover_primary_retry" data-pick="compact" data-title="${esc(t("retries"))}"${isPool ? "" : " disabled"}>
        ${retryOptions(retryValue(policy.primary_same_alias_retries, isPool), isPool ? poolRetries : [0])}
      </select></span></label>`;
  }

  function slotHTML(slot, index) {
    const { id, kind, alias = "", machine = "", enabled } = slot;
    const number = index + 1;
    const value = retryValue(slot.same_alias_max_retries, slot.account_mode === "pool");
    const label = (key) => esc(t(key, { n: number }));
    const action = (key, ico, disabled, danger = false) =>
      `<button type="button" class="icon-btn${danger ? " danger" : ""}" data-slot-action="${key}" aria-label="${label(key)}"${disabled ? " disabled" : ""}>${icon(ico)}</button>`;
    const computer = globalThis.DuomuI18n.t("set.computer");
    const field = (name, title, html) => `<label class="fb-cell"><span>${esc(title)}</span>
      <select data-slot-field="${name}" data-title="${esc(title)}" aria-label="${esc(t("slotField", { n: number, field: title }))}">${html}</select></label>`;
    return `<div class="fb-row${enabled ? "" : " off"}" data-slot-id="${esc(id)}" data-initial="${esc(JSON.stringify(slot))}">
      <label class="fb-idx"><input type="checkbox" data-slot-field="enabled" aria-label="${label("enable")}"${checked(enabled)}><span>#${number}</span></label>
      ${field("kind", "Agent", kindOpts(kind))}
      ${field("alias", "Alias", shared.aliasOpts([], alias))}
      ${field("machine", computer, shared.machineOptions(shared.machineChoices(machine), machine))}
      ${field("retry", t("retries"), retryOptions(value, [0, ...poolRetries]))}
      <div class="fb-status" data-slot-status></div>
      <div class="fb-ops">${action("up", "arrow-up", index === 0)}${action("down", "arrow-down", false)}${action("remove", "x", false, true)}</div>
    </div>`;
  }

  function settingsHTML(policy = {}) {
    const base = policy.base_cooldown_minutes || 15;
    const choices = [...new Set([15, 30, 60, base])].sort((a, b) => a - b);
    const chain = policy.chain || [];
    const headers = [t("order"), "Agent", "Alias", globalThis.DuomuI18n.t("set.computer"), t("retries"), t("status"), t("actions")];
    return `<section class="card set-sec" id="router-failover-settings">
      <header class="set-head fb-head srow-head">
        <label class="check"><input type="checkbox" name="failover_enabled"${checked(policy.enabled)}><span>${esc(t("title"))}</span></label>
        <div class="fb-head-actions srow-acts">
          <button type="button" class="btn small" data-slot-action="check">${esc(t("check"))}</button>
          <button type="button" class="btn small" data-slot-action="add"${chain.length >= MAX_SLOTS ? " disabled" : ""}>${icon("plus")}${esc(t("add"))}</button>
        </div>
      </header>
      <div class="fb-cooldown" data-fallback-cooldown role="status" hidden></div>
      <div class="fb-list">
        <div class="fb-list-head" aria-hidden="true">${headers.map((header) => `<span>${esc(header)}</span>`).join("")}</div>
        <div class="fb-chain">${chain.map(slotHTML).join("")}</div>
        <div class="fb-empty"${chain.length ? " hidden" : ""}>${esc(t("empty"))}</div>
      </div>
      <div class="srow-fields srow-divided fb-policy">
        <label class="srow-field"><span class="srow-key">${esc(t("backoff"))}</span><span class="srow-val"><select name="failover_base_cooldown" data-pick="compact" data-title="${esc(t("backoff"))}">${opts(choices.map((n) => [n, t("backoffMinutes", { n })]), base)}</select></span></label>
        <label class="srow-field"><span class="srow-key">${esc(t("afterCooldown"))}</span><span class="srow-val"><select name="failover_auto_restore" data-pick="compact" data-title="${esc(t("afterCooldown"))}">
          ${opts([["prompt", t("prompt")], ["auto", t("auto")]], policy.auto_restore ? "auto" : "prompt")}
        </select></span></label>
      </div>
    </section>`;
  }

  const getSlot = (row, field) => row.querySelector(`[data-slot-field="${field}"]`);
  const focusControl = (el) => (el?._pick || el)?.focus();
  function slotValues(row) {
    const initial = JSON.parse(row.dataset.initial);
    const kind = getSlot(row, "kind").value;
    const alias = getSlot(row, "alias").value;
    const machine = getSlot(row, "machine").value;
    const retries = +getSlot(row, "retry").value;
    const account_mode = poolRetries.includes(retries) ? "pool" : "single";
    const sameTarget = kind === initial.kind && alias === (initial.alias || "");
    const config = sameTarget ? { effort: initial.effort, ...(!alias && { model: initial.model, args: initial.args }) } : {};
    return {
      id: row.dataset.slotId, enabled: getSlot(row, "enabled").checked, kind, alias, machine,
      ...config, account_mode, same_alias_max_retries: retryValue(retries, account_mode === "pool"),
    };
  }

  function values(form, saved = {}) {
    const section = sectionOf(form);
    if (!section) return undefined;
    const primaryMode = form.failover_primary_mode.value;
    return {
      enabled: form.failover_enabled.checked,
      primary_account_mode: primaryMode,
      primary_same_alias_retries: retryValue(+form.failover_primary_retry.value, primaryMode === "pool"),
      base_cooldown_minutes: +form.failover_base_cooldown.value,
      respect_reset: saved.respect_reset ?? true,
      max_cooldown_hours: saved.max_cooldown_hours || 168,
      auto_restore: form.failover_auto_restore.value === "auto",
      chain: [...section.querySelectorAll(".fb-row")].map(slotValues),
    };
  }

  function restoreDraft(form, draft) {
    if (!draft) return;
    const section = sectionOf(form);
    const retry = form.failover_primary_retry;
    form.failover_primary_mode.value = draft.primary_account_mode;
    shared.syncPick?.(form.failover_primary_mode);
    syncPrimaryRetry(form, draft.primary_same_alias_retries);
    retry.value = draft.primary_same_alias_retries;
    shared.syncPick?.(retry);
    shared.syncPick?.(form.failover_base_cooldown);
    shared.syncPick?.(form.failover_auto_restore);
    section.querySelector(".fb-chain").innerHTML = draft.chain.map(slotHTML).join("");
  }

  function syncPrimaryRetry(form, preferred) {
    const picker = form.failover_primary_retry;
    const previous = +picker.value;
    if (poolRetries.includes(previous)) picker.dataset.poolRetry = previous;
    const isPool = form.failover_primary_mode.value === "pool";
    picker.disabled = !isPool;
    picker.innerHTML = retryOptions(retryValue(preferred ?? +picker.dataset.poolRetry, isPool), isPool ? poolRetries : [0]);
    shared.syncPick?.(picker);
  }

  async function refreshSlotAliases(row, keep) {
    const kind = getSlot(row, "kind").value;
    const machine = getSlot(row, "machine").value;
    const select = getSlot(row, "alias");
    const selected = select.value;
    const generation = select._aliasGen = (select._aliasGen || 0) + 1;
    const list = await shared.aliasesOn(machine);
    if (!row.isConnected || select._aliasGen !== generation) return;
    const matching = shared.aliasesOfKind(list, kind);
    const want = keep ? selected : shared.keptAlias(list, matching, selected);
    select.innerHTML = shared.aliasOpts(matching, want);
    select.value = want;
    select.title = select.selectedOptions?.[0]?.textContent || "";
    row._aliasSuggestsPool = matching.some((alias) => alias.name === want && alias.base_url);
    shared.syncPick?.(select);
    renderSlotStatus(row);
  }

  function renderSlotStatus(row) {
    const slot = slotValues(row), fallback = current();
    const run = fallback?.current;
    const initial = JSON.parse(row.dataset.initial);
    const configured = slot.kind === initial.kind && slot.alias === (initial.alias || "") && slot.machine === (initial.machine || "");
    const poolStatus = configured && fallback?.slots?.find((item) => item.id === slot.id);
    const probe = row._probe || poolStatus;
    const matches = run && run.kind === slot.kind && (run.alias || "") === slot.alias && (run.machine || "") === slot.machine;
    const state = !slot.enabled ? "disabled" : fallback?.current_slot_id === slot.id && matches && fallback.phase !== "exhausted"
      ? "active" : probe?.status || "unknown";
    const at = date(probe?.cooldown_end);
    const label = {
      active: t("enabled"), disabled: t("disabled"), healthy: t("healthy"), error: t("checkFailed"),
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
      const fieldTitles = { kind: "Agent", alias: "Alias", machine: globalThis.DuomuI18n.t("set.computer"), retry: t("retries") };
      for (const name of ["kind", "alias", "machine", "retry"]) {
        const sel = getSlot(row, name);
        if (!sel) continue;
        sel.setAttribute("aria-label", t("slotField", { n, field: fieldTitles[name] }));
        if (sel.selectedOptions?.[0]) sel.title = sel.selectedOptions[0].textContent || "";
        shared.syncPick?.(sel);
      }
      renderSlotStatus(row);
    });
    renderSettingsCooldown(section, rows);
  }

  function bindSettings(form, draft) {
    const section = sectionOf(form);
    if (!section) return;
    const chain = section.querySelector(".fb-chain");
    const primaryHint = form.querySelector("[data-fallback-primary-hint]");
    let primarySuggest = false;
    let primaryProbeSuggest = false;
    const showPrimaryHint = () => {
      const fallback = current();
      const primary = fallback?.primary;
      const bound = fallback?.suggest_pool && shared.aliasKind(primary?.kind) === form.router_kind.value &&
        (primary.alias || "") === form.router_alias.value && (primary.machine || "") === (form.router_machine?.value || "");
      primaryHint.hidden = form.failover_primary_mode.value === "pool" || !(primarySuggest || primaryProbeSuggest || bound);
    };
    section._showPrimaryHint = showPrimaryHint;
    const refreshPrimary = async () => {
      const machine = form.router_machine?.value || "", name = form.router_alias.value;
      const all = await shared.aliasesOn(machine);
      if (!form.isConnected || machine !== (form.router_machine?.value || "") || name !== form.router_alias.value) return;
      primarySuggest = all.some((alias) => alias.name === name && alias.base_url);
      showPrimaryHint();
    };
    form.failover_primary_mode.addEventListener("change", () => {
      syncPrimaryRetry(form);
      showPrimaryHint();
    });
    form.addEventListener("change", (event) => {
      if (["router_kind", "router_machine", "router_alias"].includes(event.target.name)) {
        primaryProbeSuggest = false;
        refreshPrimary();
      }
      if (event.target === form.failover_enabled) render();
    });
    chain.addEventListener("change", (event) => {
      const row = event.target.closest(".fb-row");
      if (!row) return;
      row._probe = null;
      const field = event.target.dataset.slotField;
      if (field === "kind" || field === "alias" || field === "machine") {
        row._aliasSuggestsPool = false;
        void refreshSlotAliases(row, field === "alias");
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
          const result = await shared.api("/api/super/router/fallback/probe", { body: { settings } });
          if (!form.isConnected || JSON.stringify(settings) !== JSON.stringify(draft())) return;
          primaryProbeSuggest = !!result.primary?.suggest_pool;
          showPrimaryHint();
          const byID = new Map((result.chain || []).map((entry) => [entry.id, entry]));
          chain.querySelectorAll(".fb-row").forEach((row) => {
            row._probe = byID.get(row.dataset.slotId);
          });
          shared.toast(probeMessage(result.primary) || t("checked"), result.primary?.status === "error" ? "attn" : "");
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
        const id = "fb_" + crypto.getRandomValues(new Uint32Array(2)).join("_");
        chain.insertAdjacentHTML("beforeend", slotHTML({ id, kind: form.router_kind.value === "codex" ? "claude" : "codex", enabled: true }, chain.children.length));
        const row = chain.lastElementChild;
        row.querySelectorAll("select").forEach((sel) => shared.enhance?.(sel));
        void refreshSlotAliases(row, true);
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
      form._updateSettingsActions();
    });
    syncRows(section);
    void refreshPrimary();
    chain.querySelectorAll(".fb-row").forEach((row) => { void refreshSlotAliases(row, true); });
    render();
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

  function render() {
    shared.renderResourceAlerts?.();
    const section = shared.$("#router-failover-settings");
    if (!section) return;
    section._showPrimaryHint?.();
    renderSettingsCooldown(section);
    section.querySelectorAll(".fb-row").forEach(renderSlotStatus);
  }

  function renderSettingsCooldown(section, rows = [...section.querySelectorAll(".fb-row")]) {
    const fallback = current();
    const localizedHint = fallback?.reset_hint ? (globalThis.DuomuI18n?.localizeAlertText?.(fallback.reset_hint) ?? fallback.reset_hint) : "";
    const hint = localizedHint ? t("primaryResetHint", { hint: localizedHint }) : "";
    const at = date(fallback?.primary_cooldown_end);
    const cooling = fallback?.phase === "active" && (at || hint);
    const index = cooling ? rows.findIndex((row) => row.dataset.slotId === fallback.current_slot_id && getSlot(row, "enabled").checked) : -1;
    updateBar(section.querySelector("[data-fallback-cooldown]"), cooling ? {
      tone: "active", dot: "quota-cooling", hint, at,
      text: at ? t("coolingLabel", { at }) : t("cooling"),
      detail: index >= 0
        ? t("onBackup", { backup: backup({ ...fallback, current_slot_number: index + 1 }) })
        : t("noSelectedBackup"),
      actions: [fallback.primary_probe_unsupported
        ? `<button type="button" class="btn small primary" data-fallback-action="restore" data-fallback-skip-probe="true">${esc(t("skipProbeRestore"))}</button>`
        : `<button type="button" class="btn small" data-fallback-action="probe-primary">${esc(t("probe"))}</button>`],
    } : null, true);
  }

  function probeMessage(result, { keepBackup = false } = {}) {
    if (result?.status === "healthy") return t("primaryHealthy");
    if (result?.status === "unsupported") return t("primarySkipProbe");
    if (result?.status === "error") {
      if (result.reason_code === "complex_alias") return t(keepBackup ? "complexAliasKeepBackup" : "complexAlias");
      return result.reason || t("checkFailed");
    }
    if (result?.status !== "limited") return "";
    const at = date(result.cooldown_end);
    return at ? t("primaryLimitedUntil", { at }) : t("primaryLimited");
  }

  let actionInFlight = false;
  let focusNext = false;
  function focusSettings() {
    if (!focusNext) return;
    const section = shared.$("#router-failover-settings");
    if (!section) return;
    focusNext = false;
    section.scrollIntoView({ block: "start" });
    section.querySelector("input").focus({ preventScroll: true });
  }

  document.addEventListener("click", async (event) => {
    if (event.target.closest("[data-fallback-settings-link]")) focusNext = true;
    const button = event.target.closest("[data-fallback-action]");
    if (!button || button.disabled || actionInFlight) return;
    let action = button.dataset.fallbackAction;
    let skipProbe = action === "restore" && button.dataset.fallbackSkipProbe === "true";
    const { phase, switch_gen: generation, primary } = current() || {};
    const primaryKey = JSON.stringify(primary || null);
    const body = action === "recover" ? {
      id: button.dataset.fallbackId, entry_id: button.dataset.fallbackEntry, switch_gen: generation,
    } : skipProbe ? {
      skip_probe: true, switch_gen: generation, primary,
    } : {};
    const label = button.textContent;
    const probing = action === "probe-primary" || action === "restore";
    actionInFlight = true;
    shared.busy(button, true, probing ? t("probing") : undefined);
    try {
      let result = await shared.api(`/api/super/router/fallback/${action}`, { body });
      if (action === "dismiss") return;
      const sameState = () => current()?.phase === phase && current()?.switch_gen === generation
        && JSON.stringify(current()?.primary || null) === primaryKey;
      const sameOutage = () => phase === "exhausted" && sameState();
      if (action === "probe-primary" && result.status === "healthy" && sameOutage()) {
        if (await shared.ask({ title: t("restoreAsk"), ok: t("restore") }) && sameOutage()) {
          action = "restore";
          result = await shared.api("/api/super/router/fallback/restore", { body: {} });
        }
      } else if ((action === "probe-primary" || (action === "restore" && !skipProbe)) && result.status === "unsupported" && sameState()) {
        if (await shared.ask({ title: t("skipProbeRestoreAsk"), ok: t("skipProbeRestore"), compact: true }) && sameState()) {
          action = "restore";
          skipProbe = true;
          result = await shared.api("/api/super/router/fallback/restore", {
            body: { skip_probe: true, switch_gen: generation, primary },
          });
        } else {
          return;
        }
      }
      const keepBackup = ["active", "primary_ready"].includes(current()?.phase);
      const restored = action === "restore" && (result.status === "healthy" || (result.status === "unsupported" && skipProbe));
      const message = action === "recover" ? t("switchRequested")
        : restored ? t("restoreRequested") : probeMessage(result, { keepBackup });
      if (message) shared.toast(message, ["limited", "error"].includes(result.status) ? "attn" : "");
    } catch (err) {
      const keepBackup = ["active", "primary_ready"].includes(current()?.phase);
      shared.toast(probeMessage(err.data, { keepBackup }) || err.message, "attn");
    } finally {
      shared.busy(button, false, probing ? label : undefined);
      actionInFlight = false;
    }
  });
});
