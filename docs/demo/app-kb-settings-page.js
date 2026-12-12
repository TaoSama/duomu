collieApp.register(function* (shared) {
  "use strict";
  yield {
    get openKBSettings() { return openKBSettings; },
    get renderKBSettingsPage() { return renderKBSettingsPage; },
    get refreshKBSettingsPage() { return refreshKBSettingsPage; },
    get kbTabHighlight() { return kbTabHighlight; },
    get scrollToExperimentCard() { return scrollToExperimentCard; },
    get kbSettingsBack() { return goBack; },
  };

  const { esc, ico } = shared;
  const tt = (key, fallback, vars) => globalThis.CollieI18n?.t(key, vars, fallback) ?? fallback;
  const SETTINGS_HASH = /^#\/auto\/kb\/settings\b/;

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
  async function renderKBSettingsPage() {
    const body = shared.$("#auto-body");
    if (!body) return;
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
          <div id="kb-rules-mount"></div>
        </div>
      </div>
    </div>`;
    globalThis.CollieI18n?.applyDOM(body);
    bindDelegated();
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
    // A full re-render may have swapped the root while the GET was in flight.
    if (!root.isConnected) return;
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
