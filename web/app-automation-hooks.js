duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get refreshAutoForLang() { return refreshAutoForLang; },
    get snapshotSettingsForm() { return snapshotSettingsForm; },
    get restoreSettingsDraft() { return restoreSettingsDraft; },
    get drawAutoHooks() { return drawAutoHooks; },
    get openPromptButtonEditor() { return openPromptButtonEditor; },
  };

  let smCtrl = null, smFailoverCtrl = null, mtCtrl = null, pbCtrl = null;
  function getPbCtrl() {
    if (!pbCtrl && window.duomuPromptButtonsSettings) {
      pbCtrl = window.duomuPromptButtonsSettings.createController({
        api: (path, opts = {}) => (0, shared.api)(path, { ...opts, hub: false }),
        toast: (...a) => (0, shared.toast)(...a),
        busy: (...a) => (0, shared.busy)(...a),
        ask: (...a) => (0, shared.ask)(...a),
        trackOverlay: (...a) => shared.trackOverlay?.(...a),
        untrackOverlay: (...a) => shared.untrackOverlay?.(...a),
        onConfig: (cfg) => shared.applyPromptButtonsConfig?.(cfg),
        openFinder: () => shared.openPromptButtonFinder?.(),
        openPromptLibrary: () => {
          location.hash = duomuMainRoute.home;
          shared.route?.();
          setTimeout(() => {
            if (location.hash && location.hash !== duomuMainRoute.home) return;
            const form = (0, shared.$)("#super-composer");
            const input = (0, shared.$)("#super-input");
            if (!form || !input) return;
            shared.openPromptLibrary?.({
              form,
              input,
              owner: form._optDraft?.() || form._selectDraft?.() || null,
            });
          }, 60);
        },
      });
      shared.subscribePromptButtons?.((cfg, err) => pbCtrl?.syncFromShared?.(cfg, err));
    }
    return pbCtrl;
  }
  function openPromptButtonEditor(id) {
    const ctrl = getPbCtrl();
    if (!ctrl) return;
    const found = (ctrl.state.data?.items || window.duomuPromptButtons?.listItems?.() || []).find((x) => x.id === id);
    if (found) ctrl.openEditor(found);
  }
  function getSmCtrl() {
    if (!smCtrl && window.duomuSmallModel) {
      smCtrl = window.duomuSmallModel.createController({
        api: (...a) => (0, shared.api)(...a),
        toast: (...a) => (0, shared.toast)(...a),
        busy: (...a) => (0, shared.busy)(...a),
        ask: (...a) => (0, shared.ask)(...a),
        onChange: () => (0, shared.fetchAuto)("ext").catch(() => {}),
        onProviders: (opts) => getSmFailoverCtrl()?.providersChanged(opts),
      });
    }
    return smCtrl;
  }
  function getSmFailoverCtrl() {
    const providers = getSmCtrl()?.state;
    if (!smFailoverCtrl && providers && window.duomuSmallModelFailover) {
      smFailoverCtrl = window.duomuSmallModelFailover.createController({
        api: (...a) => (0, shared.api)(...a),
        toast: (...a) => (0, shared.toast)(...a),
        ask: (...a) => (0, shared.ask)(...a),
        enhance: (sel) => (0, shared.enhance)(sel),
        ico: (name) => (0, shared.ico)(name),
        providers: () => providers,
        reloadProviders: () => getSmCtrl().reloadProviders(),
        onRefs: (counts) => { providers.failoverRefCounts = counts; },
      });
    }
    return smFailoverCtrl;
  }
  // Message-rule editor context: write switch, group picker, and default emoji
  // from the reply settings.
  function mtContext(v, ext, groups) {
    return {
      noWrites: !!v?.setting?.no_writes,
      groups,
      defaultReaction: ext?.working_reaction || ext?.default_working_reaction || "",
    };
  }
  function getMtCtrl() {
    if (!mtCtrl && window.duomuMsgTriggers) {
      mtCtrl = window.duomuMsgTriggers.createController({
        api: (...a) => (0, shared.api)(...a),
        toast: (...a) => (0, shared.toast)(...a),
        busy: (...a) => (0, shared.busy)(...a),
        ask: (...a) => (0, shared.ask)(...a),
        setNoWrites: (noWrites) => (0, shared.extConfigure)("larkx", { no_writes: !!noWrites }, globalThis.DuomuI18n?.t("common.saved") ?? "已保存"),
      });
    }
    return mtCtrl;
  }

  function captureSelection(el) {
    let start = null, end = null, dir = "none";
    try {
      if (typeof el.selectionStart === "number" && typeof el.selectionEnd === "number") {
        start = el.selectionStart;
        end = el.selectionEnd;
        dir = el.selectionDirection || "none";
      }
    } catch {}
    return { scrollTop: el.scrollTop || 0, start, end, dir };
  }
  function restoreSelection(el, snap, focus = true) {
    if (!el || !snap) return;
    if (typeof snap.scrollTop === "number") el.scrollTop = snap.scrollTop;
    if (focus && typeof el.focus === "function") el.focus({ preventScroll: true });
    if (typeof snap.start === "number" && typeof snap.end === "number") {
      try { el.setSelectionRange(snap.start, snap.end, snap.dir); } catch {}
    }
  }

  function snapshotTimerForm(form) {
    const active = document.activeElement;
    let focus = null;
    if (active && form.contains?.(active)) {
      const clocks = [...form.querySelectorAll("[data-custom-clock]")];
      const idx = clocks.indexOf(active);
      if (idx >= 0) focus = { customClock: idx, ...captureSelection(active) };
      else if (active.name) focus = { name: active.name, ...captureSelection(active) };
    }
    return {
      editId: form.dataset.editId || "",
      editThread: form.dataset.editThread || "",
      editText: form.dataset.editText ?? "",
      editTitle: form.dataset.editTitle ?? "",
      editTarget: form.dataset.editTarget ?? "",
      editChannel: form.dataset.editChannel ?? "",
      editSchedule: form.dataset.editSchedule,
      preservedSpec: form.dataset.preservedSpec || "",
      scheduleTouched: form.dataset.scheduleTouched || "",
      mode: form.dataset.mode || "weekdays",
      clock: form.clock?.value ?? "",
      weeklyDays: [...form.querySelectorAll('.tm-days[data-days="weekly"] button.on')].map((b) => b.dataset.day),
      customDays: [...form.querySelectorAll('.tm-days[data-days="custom"] button.on')].map((b) => b.dataset.day),
      customClocks: [...form.querySelectorAll("[data-custom-clock]")].map((el) => el.value),
      everyN: form.every_n?.value ?? "",
      everyU: form.every_u?.value ?? "",
      at: form.at?.value ?? "",
      text: form.text?.value ?? "",
      title: form.title_text?.value ?? "",
      target: form.target?.value ?? "",
      targetLabel: form.target?.selectedOptions?.[0]?.textContent || "",
      channel: form.channel?.value ?? "",
      channelLabel: form.channel?.selectedOptions?.[0]?.textContent || "",
      channelHidden: form.channel?.closest?.("label")?.hidden,
      focus,
    };
  }
  function restoreTimerForm(body, form, snap) {
    if (!form || !snap) return;
    form.dataset.mode = snap.mode;
    if (form.clock) form.clock.value = snap.clock;
    (0, shared.setDayButtons)?.(form, "weekly", snap.weeklyDays);
    (0, shared.setDayButtons)?.(form, "custom", snap.customDays);
    (0, shared.renderCustomClocks)?.(form, snap.customClocks);
    if (form.every_n) form.every_n.value = snap.everyN;
    if (form.every_u) {
      form.every_u.value = snap.everyU;
      (0, shared.syncPick)?.(form.every_u);
    }
    if (form.at) form.at.value = snap.at;
    if (form.text) form.text.value = snap.text;
    if (form.title_text) form.title_text.value = snap.title;
    (0, shared.setTimerSelect)?.(form.target, snap.target, snap.targetLabel);
    if (form.channel) {
      const lbl = form.channel.closest?.("label");
      if (lbl && typeof snap.channelHidden === "boolean") lbl.hidden = snap.channelHidden;
      (0, shared.setTimerSelect)?.(form.channel, snap.channel, snap.channelLabel);
    }
    if (snap.editId) {
      shared.timerEditing = snap.editId;
      form.dataset.editId = snap.editId;
      form.dataset.editThread = snap.editThread;
      form.dataset.editText = snap.editText;
      form.dataset.editTitle = snap.editTitle;
      form.dataset.editTarget = snap.editTarget;
      form.dataset.editChannel = snap.editChannel;
      if (snap.editSchedule !== undefined) form.dataset.editSchedule = snap.editSchedule;
      if (snap.preservedSpec) form.dataset.preservedSpec = snap.preservedSpec;
      if (snap.scheduleTouched) form.dataset.scheduleTouched = snap.scheduleTouched;
      const head = form.closest?.(".card")?.querySelector?.(".card-h");
      if (head) head.innerHTML = (0, shared.cardTitle)("alarm-clock", globalThis.DuomuI18n?.t("tm.editTitle") ?? "编辑定时");
      const cancel = form.querySelector("[data-cancel-edit]");
      if (cancel) cancel.hidden = false;
      const submit = form.querySelector('button[type="submit"]');
      if (submit) submit.textContent = globalThis.DuomuI18n?.t("set.save") ?? "保存";
      body.querySelectorAll("li.row[data-timer-id]").forEach((el) => el.classList.toggle("is-editing", el.dataset.timerId === snap.editId));
    } else if (snap.scheduleTouched) {
      form.dataset.scheduleTouched = snap.scheduleTouched;
    }
    (0, shared.syncTimerForm)?.(form);
    if (snap.focus) {
      const target = typeof snap.focus.customClock === "number"
        ? form.querySelectorAll("[data-custom-clock]")[snap.focus.customClock]
        : form[snap.focus.name];
      restoreSelection(target, snap.focus, true);
    }
  }

  function snapshotSettingsForm(form, savedFailover, savedDispatchFailover) {
    const fields = [];
    for (const el of form.querySelectorAll("[name]")) {
      fields.push({
        name: el.name,
        tag: el.tagName,
        type: el.type,
        value: el.type === "checkbox" ? !!el.checked : el.value,
        label: el.tagName === "SELECT" ? (el.selectedOptions?.[0]?.textContent || "") : "",
      });
    }
    const adv = form.querySelector(".set-adv");
    const leaderBtn = form.querySelector("#leader-mode-switch");
    const leaderLimit = form.querySelector("#leader-max-children");
    const active = document.activeElement;
    let focus = null;
    if (active && form.contains?.(active) && (active.id || active.name)) {
      focus = { id: active.id || "", name: active.name || "", ...captureSelection(active) };
    }
    return {
      fields,
      failover: shared.routerFailoverValues?.(form, savedFailover),
      dispatchFailover: shared.dispatchFailoverValues?.(form, savedDispatchFailover),
      advOpen: !!adv?.open,
      leaderOn: leaderBtn ? leaderBtn.getAttribute("aria-checked") === "true" : null,
      leaderLimit: leaderLimit ? leaderLimit.value : null,
      focus,
    };
  }
  function restoreSettingsDraft(form, snap) {
    if (!form || !snap) return;
    for (const item of snap.fields) {
      const el = form[item.name] || form.querySelector(`[name="${item.name}"]`);
      if (!el) continue;
      if (item.type === "file") continue;
      if (item.type === "checkbox") {
        el.checked = !!item.value;
      } else if (el.tagName === "SELECT") {
        const val = String(item.value ?? "");
        if (val && ![...(el.options || [])].some((o) => o.value === val)) {
          const opt = document.createElement("option");
          opt.value = val;
          opt.textContent = item.label || val;
          el.appendChild(opt);
        }
        el.value = val;
        if (/_(alias|model|effort)$/.test(item.name)) el.dataset.value = val;
        (0, shared.syncPick)?.(el);
      } else {
        el.value = String(item.value ?? "");
      }
    }
    shared.restoreRouterFailoverDraft?.(form, snap.failover);
    shared.restoreDispatchFailoverDraft?.(form, snap.dispatchFailover);
    const adv = form.querySelector(".set-adv");
    if (adv) {
      adv.open = snap.advOpen;
      adv.hidden = !!form.router_alias?.value;
    }
    if (form.auto_archive && form.auto_archive_hours) {
      form.auto_archive_hours.disabled = !form.auto_archive.checked;
      (0, shared.syncPick)?.(form.auto_archive_hours);
    }
    const leaderBtn = form.querySelector("#leader-mode-switch");
    const leaderRow = form.querySelector("#leader-limit-row");
    const leaderLimit = form.querySelector("#leader-max-children");
    if (leaderBtn && snap.leaderOn !== null) {
      leaderBtn.setAttribute("aria-checked", String(snap.leaderOn));
      if (leaderRow) leaderRow.hidden = !snap.leaderOn;
      if (leaderLimit) {
        leaderLimit.disabled = !snap.leaderOn;
        if (snap.leaderLimit !== null) leaderLimit.value = snap.leaderLimit;
      }
    }
    if (snap.focus) {
      const target = (snap.focus.id && form.querySelector(`#${snap.focus.id}`))
        || (snap.focus.name && (form[snap.focus.name] || form.querySelector(`[name="${snap.focus.name}"]`)));
      restoreSelection(target, snap.focus, true);
    }
  }

  function hooksFieldKey(el, idx) {
    if (el.dataset.extConfig) return `cfg:${el.dataset.extConfig}`;
    if (el.hasAttribute("data-ext-proxy")) return "ext-proxy";
    if (el.hasAttribute("data-ext-machine")) return "ext-machine";
    if (el.id) return `id:${el.id}`;
    const form = el.closest("form, [data-bot-agent], [data-bot-profile], .ext-config");
    const scope = form?.id || (form?.hasAttribute("data-bot-agent") ? "bot-agent" : form?.hasAttribute("data-bot-profile") ? "bot-profile" : "");
    if (el.name) return `n:${scope}:${el.name}:${idx}`;
    return `i:${idx}`;
  }
  function snapshotHooksBody(body) {
    const controls = [...body.querySelectorAll("input, textarea, select")].filter((el) => !el.closest?.("#policies") && !el.closest?.("[data-ext-custom]"));
    const active = document.activeElement;
    let focus = null;
    const fields = controls.map((el, idx) => {
      const key = hooksFieldKey(el, idx);
      if (active === el) focus = { key, ...captureSelection(el) };
      if (el.tagName === "INPUT" && el.type === "file") {
        return { key, tag: el.tagName, type: "file", node: el };
      }
      return {
        key,
        tag: el.tagName,
        type: el.type,
        value: el.type === "checkbox" || el.type === "radio" ? !!el.checked : el.value,
        dataValue: el.dataset.value,
      };
    });
    const policiesEl = body.querySelector("#policies");
    const policies = policiesEl ? [...policiesEl.querySelectorAll(".policy")].map((row, rowIdx) => {
      const source = row.querySelector('[data-f="source"]');
      const action = row.querySelector('[data-f="action"]');
      const allow = row.querySelector('[data-f="allow"]');
      if (active === source) focus = { policyRow: rowIdx, policyField: "source", ...captureSelection(source) };
      else if (active === action) focus = { policyRow: rowIdx, policyField: "action", ...captureSelection(action) };
      else if (active === allow) focus = { policyRow: rowIdx, policyField: "allow", ...captureSelection(allow) };
      return {
        source: source?.value ?? "",
        action: action?.value ?? "candidate",
        allow: allow?.value ?? "",
      };
    }) : null;
    const dirtySelectors = [".ext-config", "[data-bot-profile]", "[data-bot-agent]", ".lark-bot-runtime"];
    const dirty = dirtySelectors.filter((sel) => body.querySelector(`${sel}.dirty`));
    const openDetails = [...body.querySelectorAll("details")]
      .map((d, idx) => (d.open ? (d.dataset.botSection || `idx:${idx}`) : null))
      .filter(Boolean);
    return { fields, policies, dirty, openDetails, focus, scrollTop: body.scrollTop || 0 };
  }
  function restoreHooksBody(body, snap) {
    if (!body || !snap) return;
    const controls = [...body.querySelectorAll("input, textarea, select")].filter((el) => !el.closest?.("#policies") && !el.closest?.("[data-ext-custom]"));
    const byKey = new Map(controls.map((el, idx) => [hooksFieldKey(el, idx), el]));
    for (const f of snap.fields) {
      const el = byKey.get(f.key);
      if (!el) continue;
      if (f.type === "file") {
        if (f.node && f.node !== el && f.node.files?.length) {
          f.node.disabled = el.disabled;
          el.replaceWith(f.node);
          byKey.set(f.key, f.node);
        }
        continue;
      }
      if (f.type === "checkbox" || f.type === "radio") el.checked = !!f.value;
      else if (el.tagName === "SELECT") {
        el.value = String(f.value ?? "");
        if (f.dataValue !== undefined) el.dataset.value = f.dataValue;
        (0, shared.syncPick)?.(el);
      } else el.value = String(f.value ?? "");
    }
    const policiesEl = body.querySelector("#policies");
    if (policiesEl && Array.isArray(snap.policies)) {
      policiesEl.innerHTML = snap.policies.map((p) => (0, shared.policyRow)({
        source: p.source,
        action: p.action,
        allow: [],
      })).join("");
      const rows = [...policiesEl.querySelectorAll(".policy")];
      rows.forEach((row, idx) => {
        const p = snap.policies[idx];
        const source = row.querySelector('[data-f="source"]');
        const action = row.querySelector('[data-f="action"]');
        const allow = row.querySelector('[data-f="allow"]');
        if (source) source.value = p.source;
        if (action) {
          action.value = p.action;
          (0, shared.syncPick)?.(action);
        }
        if (allow) allow.value = p.allow;
      });
    }
    for (const sel of snap.dirty) body.querySelector(sel)?.classList.add("dirty");
    for (const proxy of body.querySelectorAll("[data-ext-proxy-manual]")) {
      const dirty = proxy.value !== proxy.defaultValue;
      const section = proxy.closest(".lark-bot-runtime");
      if (!section) continue;
      section.classList.toggle("dirty", dirty);
      const action = section.querySelector("[data-ext-proxy-action]");
      if (action) action.hidden = !dirty;
    }
    const openSet = new Set(snap.openDetails);
    [...body.querySelectorAll("details")].forEach((d, idx) => {
      if (openSet.has(d.dataset.botSection || `idx:${idx}`)) d.open = true;
    });
    if (snap.focus) {
      const target = typeof snap.focus.policyRow === "number"
        ? body.querySelectorAll("#policies .policy")[snap.focus.policyRow]?.querySelector(`[data-f="${snap.focus.policyField}"]`)
        : byKey.get(snap.focus.key);
      restoreSelection(target, snap.focus, true);
    }
    (0, shared.markProgrammaticScroll)();
    body.scrollTop = snap.scrollTop;
  }

  // Re-render the active automation tab for a language change without
  // dropping unsaved memory, timer, or hooks/extension drafts.
  function refreshAutoForLang() {
    const body = (0, shared.$)("#auto-body");
    const tab = (0, shared.shownAutoTab)();
    if (tab === "memory" && shared.autoData.memory && body) {
      const edits = [...body.querySelectorAll(".mem-edit:not([hidden])")].map((form) => {
        const box = form.closest("[data-path]");
        const ta = form.querySelector("textarea");
        if (!box || !ta) return null;
        return {
          path: box.dataset.path,
          value: ta.value,
          focused: document.activeElement === ta,
          ...captureSelection(ta),
        };
      }).filter(Boolean);
      if (edits.length || shared.memEditing) {
        const open = new Set([...body.querySelectorAll("details[open]")].map((d) => d.dataset.path || d.querySelector("summary")?.textContent));
        const bodyScroll = body.scrollTop;
        const r = shared.autoData.memory;
        const sig = (0, shared.memSig)(r);
        body._memSig = sig;
        body.innerHTML = (0, shared.memHTML)(r, sig);
        body.querySelectorAll("details").forEach((d) => { d.open = open.has(d.dataset.path || d.querySelector("summary")?.textContent); });
        let restored = false;
        for (const ed of edits) {
          const box = [...body.querySelectorAll("[data-path]")].find((el) => el.dataset.path === ed.path);
          const form = box?.querySelector(".mem-edit");
          const ta = form?.querySelector("textarea");
          if (!box || !form || !ta) continue;
          if (box.tagName === "DETAILS") box.open = true;
          form.hidden = false;
          const viewEl = box.querySelector("[data-view]");
          const toolsEl = box.querySelector(".mem-tools");
          if (viewEl) viewEl.hidden = true;
          if (toolsEl) toolsEl.hidden = true;
          ta.value = ed.value;
          restoreSelection(ta, ed, ed.focused);
          restored = true;
        }
        shared.memEditing = restored;
        shared.memParked = null;
        (0, shared.markProgrammaticScroll)();
        body.scrollTop = bodyScroll;
        return;
      }
    }
    if (tab === "timers" && shared.autoData.timers && body) {
      const oldForm = body.querySelector("#timer-form");
      if (oldForm) {
        const snap = snapshotTimerForm(oldForm);
        const endedOpen = !!body.querySelector("details[data-ended-timers][open]");
        const bodyScroll = body.scrollTop;
        const r = shared.autoData.timers;
        body._sig = JSON.stringify([globalThis.DuomuI18n?.getLang?.() || "zh", r]);
        body.innerHTML = (0, shared.timersHTML)(r.timers || []);
        if (endedOpen) { const d = body.querySelector("details[data-ended-timers]"); if (d) d.open = true; }
        restoreTimerForm(body, body.querySelector("#timer-form"), snap);
        (0, shared.markProgrammaticScroll)();
        body.scrollTop = bodyScroll;
        return;
      }
    }
    if (tab === "hooks" && body) {
      const snap = snapshotHooksBody(body);
      body._sig = body._whSig = "";
      drawAutoHooks(body, shared.autoData.settings, null, true);
      restoreHooksBody(body, snap);
      return;
    }
    (0, shared.openAuto)(null, true);
  }

  function drawAutoHooks(body, r, restore, forceLang = false) {
    // 接入 is a list of extensions with the webhooks under it, as before;
    // each extension, the shared settings and the marketplaces have a page
    // of their own (#/auto/hooks/…). A page with something typed in, or a
    // picker open, is left alone.
    const sub = (0, shared.hooksSub)();
    const newPage = body._sub !== sub;
    if (!newPage && !forceLang && (body.querySelector("input:not(.switch):focus, textarea:focus, select:focus, [data-bot-agent].dirty, dialog.sheet-pulling") || shared.botWizard && (0, shared.$)("#imgedit[open]"))) { if (restore) (0, shared.restoreSimpleScroll)(body, restore); return; }
    const ext = shared.autoData.ext, match = /^ext\/lark-bot(?:\/([\w-]+))?$/.exec(sub);
    const id = match ? "lark-bot" : sub.startsWith("ext/") ? decodeURIComponent(sub.slice(4)) : "";
    const v = (ext?.extensions || []).find((entry) => entry.manifest.id === id);
    const bot = match && (v?.status?.bots?.find((b) => b.id === match[1]) || v?.status?.bots?.[0]);
    const personalView = match && (ext?.extensions || []).find((entry) => entry.manifest.id === "larkx");
    const alert = id && shared.sup?.resource_alerts?.find((a) => a.kind === "extension" && a.extension_id === id);
    const hState = {
      alertReason: alert && (globalThis.DuomuI18n?.extensionReason?.(alert.reason) ?? alert.reason),
      botID: match?.[1] || "",
      botWizard: match ? shared.botWizard : null,
      personal: bot ? { [bot.id]: shared.botPersonal.get(bot.id)?.data } : null,
      botAgentHTML: bot ? () => (0, shared.botAgentHTML)(bot, v) : null,
      personalAvailable: !!(personalView?.setting.enabled && personalView.proc?.state === "running" && personalView.status?.state === "ok"
        && personalView.status.account_id && personalView.manifest.contributes?.connector?.capabilities?.includes("bot_dm_text")),
      extLoading: !ext && !shared.autoErr.ext,
      extErr: shared.autoErr.ext || "",
      marketsLoading: !shared.autoData.markets && !shared.autoErr.markets,
      marketsErr: shared.autoErr.markets || "",
      settingsErr: shared.autoErr.settings || "",
      markets: shared.autoData.markets || null,
      marketChecking: !!shared.marketChecking,
      marketUpdatingAll: !!shared.marketUpdateAll,
      phaseOverlay: shared.marketPhaseOverlay || null,
    };
    if (!sub) {
      // The list redraws as extensions change; the webhook forms only
      // when their settings do, so rows added and not yet saved stay.
      if (newPage || !(0, shared.$)("#hooks-top")) { body.innerHTML = `<div id="hooks-top"></div><div id="hooks-wh"></div>`; body._sig = body._whSig = ""; }
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const sig = JSON.stringify([lang, shared.autoData.ext, shared.autoData.inbox, shared.autoData.markets, hState.extErr, hState.marketsErr]);
      const whSig = JSON.stringify([lang, r || null, hState.settingsErr]);
      if (sig !== body._sig) { body._sig = sig; (0, shared.$)("#hooks-top").innerHTML = duomuExt.hooksList(ext, shared.autoData.inbox, shared.autoData.markets, hState); }
      if (whSig !== body._whSig) {
        body._whSig = whSig;
        (0, shared.$)("#hooks-wh").innerHTML = `<h3 class="hooks-h">${globalThis.DuomuI18n?.t("auto.webhooksTitle") ?? "Webhook 与来源策略"}</h3>` + (r
          ? (0, shared.hooksHTML)(r)
          : hState.settingsErr
            ? `<div class="card"><div class="skel-err"><p class="ext-warn bad">${globalThis.DuomuI18n?.t("auto.loadConfigFail", { err: (0, shared.esc)(hState.settingsErr) }) ?? `读取配置失败：${(0, shared.esc)(hState.settingsErr)}`}</p><button type="button" class="btn small" data-auto-retry="settings">${globalThis.DuomuI18n?.t("auto.retry") ?? "重试"}</button></div></div>`
            : `<div class="card" aria-busy="true"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${globalThis.DuomuI18n?.t("auto.loadingWebhooks") ?? "正在读取 Webhook 与策略…"}</span></div></div>`);
      }
    } else {
      if (id && shared.signupAvatar?.id === id) hState.signupAvatarPreview = shared.signupAvatar.preview;
      if (bot && (!(0, shared.narrow)() || match[1]) && v.setting.enabled && v.proc?.state === "running" && bot.state === "ok") (0, shared.refreshBotPersonal)(bot.id);
      if (bot?.binding?.id && (!(0, shared.narrow)() || match[1]) && bot.state === "ok") (0, shared.refreshBotAgent)(bot);
      const larkGroups = id === "larkx"
        ? (shared.autoData.inbox?.convs || [])
          .filter((c) => c.ext === "larkx" && c.kind === "group")
          .map((c) => ({ id: c.chat || c.id, name: c.name || c.chat || c.id, muted: !!c.muted, bot: !!c.tags?.includes("bot") }))
        : [];
      const extConvs = id ? (shared.autoData.inbox?.convs || []).filter((c) => c.ext === id) : [];
      const extInboxSig = id === "github"
        ? [extConvs.length, extConvs.filter((c) => c.on).length, shared.autoData.inbox?.channels?.github || null]
        : id === "lark-bot"
          ? extConvs
          : [extConvs.length, extConvs.filter((c) => c.on).length];
      const extDeclarative = !!(v?.manifest?.runtime?.feature || (!v?.manifest?.runtime?.command && !v?.manifest?.runtime?.builtin && !v?.manifest?.contributes?.connector?.id));
      const extMachinesSig = extDeclarative && id !== "kb" ? null : (ext?.machines || null);
      const extCleanupSig = (!v || id === "github") ? (ext?.webhook_cleanup || null) : null;
      const extLoginSig = shared.extLogin?.id === id ? shared.extLogin : null;
      const logsOpen = !newPage && !!body.querySelector("details.ext-logs[open]");
      const extViewSig = v && !logsOpen && v.proc?.logs
        ? { ...v, proc: { ...v.proc, logs: v.proc.logs.length > 0 } }
        : (v || null);
      const marketsSig = shared.autoData.markets || null;
      const phaseOverlay = hState.phaseOverlay;
      const phaseSig = phaseOverlay && typeof phaseOverlay.forEach === "function"
        ? [...phaseOverlay.entries()].map(([pid, job]) => [pid, job?.phase || "", job?.to || ""])
        : null;
      const data = id ? [extViewSig, hState.alertReason, extMachinesSig, extCleanupSig, extInboxSig, extLoginSig, hState.extErr, hState.signupAvatarPreview, hState.botID, hState.botWizard, hState.personal, bot && shared.botAgents.get(bot.id)?.data, marketsSig, phaseSig]
        : sub === "reply" ? [ext?.trigger, ext?.default_trigger, ext?.footer, ext?.footer_color, ext?.badge_app, ext?.badge_name, ext?.default_footer, !!ext, hState.extErr, (ext?.extensions || []).find((v) => v.manifest?.id === "larkx")?.setting?.config?.self_mention]
        : sub === "markets" ? [shared.autoData.markets, hState.marketsErr, (ext?.extensions || []).map((v) => [v.manifest.id, v.manifest.icon_url, v.setting?.auto_update || ""]), hState.marketChecking ? 1 : 0, hState.marketUpdatingAll ? 1 : 0, phaseSig]
        : sub === "webhooks" ? [r || null, hState.settingsErr]
        : [ext, shared.autoData.inbox, shared.autoData.markets, hState.extErr, hState.marketsErr];
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const sig = JSON.stringify([lang, sub, data]);
      if (sig === body._sig && !newPage) {
        if (id === "larkx" && body.querySelector("#mt-panel-mount")) {
          getMtCtrl()?.updateContext?.(mtContext(v, ext, larkGroups));
        }
        if (restore) (0, shared.restoreSimpleScroll)(body, restore);
        return;
      }
      // Skip replacing #auto-body while the modal rule sheet is open; _sig is
      // left untouched so the next poll redraws once the modal closes.
      if (!newPage && !forceLang && body.querySelector("#mt-panel-mount dialog[open]")) {
        if (id === "larkx") getMtCtrl()?.updateContext?.(mtContext(v, ext, larkGroups));
        if (restore) (0, shared.restoreSimpleScroll)(body, restore);
        return;
      }
      body._sig = sig;
      const prevScroll = !newPage ? body.scrollTop : 0;
      const restoreView = !newPage ? globalThis.duomuViewState?.captureViewState(body, {
        scroll: [logsOpen ? "details.ext-logs pre" : null, ".lark-bot-wizard .sheet-body"].filter(Boolean),
        focusAttrs: ["data-bot-method", "data-bot-edit", "data-market-auto", "data-ext-auto", "data-ext-writes", "data-bot-personal", "data-ext-enable", "data-ext-disable", "data-sm-fb-key"],
      }) : null;
      const prevKBMount = !newPage && !forceLang ? body.querySelector("#kb-panel-mount") : null;
      const prevSmMount = !newPage && !forceLang ? body.querySelector("#sm-panel-mount") : null;
      const prevSmFailoverMount = !newPage && !forceLang ? body.querySelector("#sm-failover-mount") : null;
      const prevMtMount = !newPage && !forceLang ? body.querySelector("#mt-panel-mount") : null;
      const prevPbMount = !newPage && !forceLang ? body.querySelector("#pb-panel-mount") : null;
      if (body.querySelector("#sm-panel-mount")) getSmCtrl()?.syncDraft();
      if (body.querySelector("#mt-panel-mount")) getMtCtrl()?.syncDraft();
      const folds = match && !newPage ? new Set([...body.querySelectorAll("[data-bot-section][open]")].map((d) => d.dataset.botSection)) : null;
      // A skeleton/loading predecessor has no folds; keep the new template's
      // declared defaults (e.g. the notes section hosting the auto switch).
      const reconcileFolds = !!folds && !!body.querySelector("[data-bot-section]");
      const logFoldOpen = !newPage && !!body.querySelector("details[data-update-log-fold]")?.open;
      body.innerHTML = id ? duomuExt.extPage(v, ext, shared.extLogin, shared.autoData.inbox, hState)
        : sub === "reply" ? duomuExt.replyPage(ext, hState)
        : sub === "markets" ? duomuExt.marketsHTML(shared.autoData.markets, { loading: hState.marketsLoading, error: hState.marketsErr, ext, checking: hState.marketChecking, updatingAll: hState.marketUpdatingAll, phaseOverlay: hState.phaseOverlay })
        : sub === "webhooks" ? duomuExt.pageHead(globalThis.DuomuI18n?.t("auto.webhooksTitle") ?? "Webhook 与来源策略") + (r ? (0, shared.hooksHTML)(r) : hState.settingsErr ? `<div class="card"><div class="skel-err"><p class="ext-warn bad">${(0, shared.esc)(hState.settingsErr)}</p><button type="button" class="btn small" data-auto-retry="settings">${globalThis.DuomuI18n?.t("auto.retry") ?? "重试"}</button></div></div>` : `<div class="card" aria-busy="true"><div class="skel-status" role="status"><span class="spinner small" aria-hidden="true"></span><span>${globalThis.DuomuI18n?.t("auto.loading") ?? "正在读取…"}</span></div></div>`)
        : duomuExt.hooksList(ext, shared.autoData.inbox, shared.autoData.markets, hState);
      const replyForm = sub === "reply" && body.querySelector("#ext-settings-form");
      if (replyForm?.badge_on) {
        const larkx = ext.extensions.find((v) => v.manifest?.id === "larkx");
        globalThis.duomuExtBadge.bind(replyForm, { esc: shared.esc, sync: shared.syncPick,
          machine: duomuExt.machineName(ext.machines || [], larkx.setting?.machine),
          read: () => (0, shared.api)("/api/ext/badge") });
      }
      const marketForm = body.querySelector("#market-form");
      marketForm?.source_kind.addEventListener("change", () => {
        const isGit = marketForm.source_kind.value === "git";
        marketForm.repo.placeholder = isGit ? "git@git.example.com:team/repo.git" : "owner/name";
        marketForm.querySelector("[data-market-fetch-field]").hidden = !isGit;
        marketForm.querySelector("[data-market-token-field]").hidden = isGit;
      });
      if (reconcileFolds) body.querySelectorAll("[data-bot-section]").forEach((d) => { d.open = folds.has(d.dataset.botSection); });
      const logFold = body.querySelector("details[data-update-log-fold]");
      if (logFold && logFoldOpen) logFold.open = true;
      if (logsOpen) { const d = body.querySelector("details.ext-logs"); if (d) d.open = true; }
      const kbMount = body.querySelector("#kb-panel-mount");
      if (kbMount) {
        if (prevKBMount) kbMount.replaceWith(prevKBMount);
        void shared.mountKBSettingsPanel(prevKBMount || kbMount);
      }
      const smMount = body.querySelector("#sm-panel-mount");
      if (smMount) {
        if (prevSmMount) smMount.replaceWith(prevSmMount);
        else getSmCtrl()?.bind(smMount, { skipFetch: forceLang });
      }
      const smFailoverMount = body.querySelector("#sm-failover-mount");
      if (smFailoverMount) {
        if (prevSmFailoverMount) {
          smFailoverMount.replaceWith(prevSmFailoverMount);
          getSmFailoverCtrl()?.draw();
        } else getSmFailoverCtrl()?.bind(smFailoverMount, { skipFetch: forceLang });
      }
      const mtMount = body.querySelector("#mt-panel-mount");
      if (mtMount) {
        if (prevMtMount) {
          mtMount.replaceWith(prevMtMount);
          getMtCtrl()?.updateContext?.(mtContext(v, ext, larkGroups));
        } else {
          getMtCtrl()?.bind(mtMount, mtContext(v, ext, larkGroups), { skipFetch: forceLang });
        }
      }
      const pbMount = body.querySelector("#pb-panel-mount");
      if (pbMount) {
        if (prevPbMount) pbMount.replaceWith(prevPbMount);
        else getPbCtrl()?.bind(pbMount, { skipFetch: forceLang });
      }
      body.querySelector(".lark-bot-wizard")?.showModal();
      const agentForm = body.querySelector("[data-bot-agent]");
      if (agentForm) (0, shared.bindAgentSettings)(agentForm, "worker");
      if (match && newPage && (0, shared.narrow)() && match[1]) body.querySelector(".lark-bot-back")?.focus({ preventScroll: true });
      if (!newPage && !restore && prevScroll) { (0, shared.markProgrammaticScroll)(); body.scrollTop = prevScroll; }
      restoreView?.();
    }
    body._sub = sub;
    if (newPage) { (0, shared.markProgrammaticScroll)(); body.scrollTop = 0; requestAnimationFrame(() => { body.scrollTop = 0; }); } else if (restore) (0, shared.restoreSimpleScroll)(body, restore);
  }
});
