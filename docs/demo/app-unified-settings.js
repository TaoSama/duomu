duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openSettings() { return openSettings; },
    get closeSettings() { return closeSettings; },
    get loadDuomuSettings() { return loadDuomuSettings; },
    get refreshSettingsForLang() { return refreshSettingsForLang; },
  };

  const t = (key, vars) => globalThis.DuomuI18n.t(key, vars);
  const bodies = {
    general: shared.$("#prefs-body"),
    duomu: shared.$("#duomu-settings-body"),
    scopes: shared.$("#scopes-settings-body"),
    shortcuts: shared.$("#shortcuts-body"),
  };
  const body = bodies.duomu;
  let data, lark, loadVersion = 0;

  function closeSettings() {
    loadVersion++;
    data = lark = null;
    body.replaceChildren();
    shared.closeScopeSettings?.();
  }

  function openSettings(tab, restore) {
    for (const link of shared.$$("#settings-tabs a")) {
      if (link.dataset.settingsTab === tab) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    }
    for (const [key, panel] of Object.entries(bodies)) panel.hidden = key !== tab;
    shared.$("#settings-local-scope").hidden = tab !== "general";
    if (tab !== "scopes") shared.closeScopeSettings?.();
    if (tab === "general") shared.renderPrefs(restore);
    if (tab === "shortcuts") shared.renderShortcuts(bodies.shortcuts);
    if (tab === "scopes") {
      void shared.openScopeSettings?.(restore);
      return;
    }
    if (tab === "duomu") {
      if (!data) { void loadDuomuSettings(restore); return; }
    }
    if (restore && tab !== "general") shared.restoreSimpleScroll(bodies[tab], restore);
    if (tab === "duomu") focusSection();
  }

  function showLarkWho() {
    const el = body.querySelector("#lark-who");
    if (!el || !lark) return;
    el.textContent = lark.ready
      ? t("auto.larkSendTo", { who: lark.who || t("auto.larkFallbackWho") })
      : t("auto.larkUnavailable");
  }

  function drawDuomuSettings(applyDraft) {
    const rendered = data;
    body.innerHTML = shared.settingsHTML(rendered);
    const form = body.querySelector("#settings-form");
    shared.bindSettings(form, rendered.settings, applyDraft, (saved) => { rendered.settings = saved; });
    showLarkWho();
  }

  function focusSection() {
    if (body.hidden) return;
    shared.focusLeaderSettings();
    shared.focusRouterFailoverSettings();
  }

  async function loadDuomuSettings(restore) {
    if (shared.view !== "settings") return;
    const version = ++loadVersion;
    if (!data) {
      // The first card's own classes, so its fields hold the places of the real ones.
      const field = '<div class="skel-field set-row-field"><span class="skel-line"></span><span class="skel-box"></span></div>';
      body.innerHTML = `<div class="settings"><section class="card set-sec" aria-busy="true"><header><h4 role="status"><span class="spinner small" aria-hidden="true"></span>${t("auto.loading")}</h4></header><div class="set-grid four set-row-fields set-row-divided skel-grid" aria-hidden="true">${field.repeat(4)}</div></section></div>`;
    }
    try {
      const result = await shared.fetchAuto("settings");
      if (version !== loadVersion) return;
      data = result;
      drawDuomuSettings();
      if (restore && !body.hidden) shared.restoreSimpleScroll(body, restore);
      focusSection();
    } catch (err) {
      if (version !== loadVersion) return;
      if (data) shared.toast(err.message, "attn");
      else body.innerHTML = `<div class="card"><div class="skel-err"><p class="ext-warn bad">${shared.esc(err.message)}</p><button type="button" class="btn small" data-settings-retry>${t("auto.retry")}</button></div></div>`;
      return;
    }
    try {
      const status = await shared.api("/api/super/lark?fresh");
      if (version === loadVersion) { lark = status; showLarkWho(); }
    } catch (err) {
      if (version === loadVersion) { lark = { ready: false }; showLarkWho(); }
      console.debug("reading notification status:", err.message);
    }
  }

  function refreshSettingsForLang() {
    if (shared.current === "general") shared.renderPrefs();
    if (shared.current === "scopes") shared.refreshScopeSettingsForLang?.();
    if (shared.current === "shortcuts") shared.renderShortcuts(bodies.shortcuts);
    if (!data) {
      if (shared.current === "duomu") void loadDuomuSettings();
      return;
    }
    const draft = shared.snapshotSettingsForm(body.querySelector("#settings-form"), data.settings.router_failover, data.settings.dispatch_failover);
    const scrollTop = body.scrollTop;
    // Leader saves update the shared cache independently of the main form.
    data.leader_mode = shared.autoData?.settings?.leader_mode ?? data.leader_mode;
    drawDuomuSettings((form) => shared.restoreSettingsDraft(form, draft));
    shared.markProgrammaticScroll();
    body.scrollTop = scrollTop;
  }

  body.addEventListener("click", async (event) => {
    if (event.target.closest("[data-settings-retry]")) { void loadDuomuSettings(); return; }
    const button = event.target.closest('[data-act="alias-refresh"]');
    if (!button) return;
    const form = button.closest("#settings-form");
    button.disabled = true;
    button.textContent = t("set.aliasRefreshing");
    try {
      await shared.renderAliasList(true);
      if (!form.isConnected) return;
      for (const who of ["router", "worker"]) {
        if (await shared.fillAliases(form, who)) await shared.fillModels(form, who);
      }
    } catch (err) {
      shared.toast(err.message, "attn");
    } finally {
      button.disabled = false;
      button.textContent = t("set.aliasRefresh");
    }
  });
});
