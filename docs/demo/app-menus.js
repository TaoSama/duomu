duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openHandoverPicker() { return openHandoverPicker; },
    get closeMenus() { return closeMenus; },
  };

  // ───────────────────────────── menus
  const haPopMenu = (0, shared.$)("#ha-pop-menu");
  function setMenu(menu, open) {
    if (menu.hidden !== open) return;
    menu.hidden = !open;
    const opener = (0, shared.$)(`[data-menu="${menu.id}"]`);
    opener?.setAttribute("aria-expanded", String(open));
    if (open && menu === haPopMenu) (0, shared.placeHaPopMenu)();
    if (open) (0, shared.trackOverlay)(menu, () => menu.closest("dialog:not([open])") ? false : setMenu(menu, true), () => setMenu(menu, false));
    else (0, shared.untrackOverlay)(menu);
  }
  const closeMenus = () => (0, shared.$$)(".menu").forEach((menu) => setMenu(menu, false));
  // Give focus back to the opener before the item runs, so a dialog it opens returns there on close.
  document.addEventListener("click", (e) => {
    const menu = e.target?.closest?.(".menu button, .menu a")?.closest(".menu[id]");
    if (menu) (0, shared.$)(`[data-menu="${menu.id}"]`)?.focus({ preventScroll: true });
  }, true);
  // iOS sends no click for a tap on something without a listener, so tapping blank header space would not close a menu.
  (0, shared.$)("#app")?.addEventListener("click", () => {});
  document.addEventListener("click", (e) => {
    const opener = e.target.closest("[data-menu]");
    (0, shared.$$)(".menu").forEach((m) => setMenu(m, opener?.dataset.menu === m.id && m.hidden));
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || e.defaultPrevented || (0, shared.$)("dialog[open]")) return;
    const menu = (0, shared.$)(".menu[id]:not([hidden])");
    if (!menu) return;
    e.preventDefault();
    setMenu(menu, false);
    (0, shared.$)(`[data-menu="${menu.id}"]`)?.focus({ preventScroll: true });
  });
  for (const el of (0, shared.$$)("[data-menu-icon]")) el.outerHTML = shared.ico(el.dataset.menuIcon);
  const footMenu = (0, shared.$)("#foot-menu");
  const footMore = (0, shared.$)("#foot-more");
  document.addEventListener("keydown", (e) => {
    const menu = [haPopMenu, footMenu].find((m) => m && !m.hidden);
    if (!menu) return;
    if (e.key === "Escape") {
      e.preventDefault();
      setMenu(menu, false);
      (0, shared.$)(`[data-menu="${menu.id}"]`)?.focus({ preventScroll: true });
      return;
    }
    const items = [...menu.querySelectorAll('[role="menuitem"]:not([disabled])')].filter((el) => el.offsetParent !== null);
    if (!items.length) return;
    const current = items.indexOf(document.activeElement);
    let next;
    if (e.key === "ArrowDown") next = (current + 1) % items.length;
    else if (e.key === "ArrowUp") next = current < 0 ? items.length - 1 : (current - 1 + items.length) % items.length;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = items.length - 1;
    else return;
    e.preventDefault();
    items[next].focus({ preventScroll: true });
  });
  document.addEventListener("click", (e) => {
    if (e.target.closest("#menu-hard-reload")) void (0, shared.hardReload)();
  });
  const sideFoot = (0, shared.$)(".side-foot");
  let focusedChangelog = null;
  const changelogFocusRO = typeof ResizeObserver === "function" ? new ResizeObserver(() => {
    if (!focusedChangelog || focusedChangelog.offsetParent !== null) return;
    const el = focusedChangelog;
    focusedChangelog = null;
    changelogFocusRO.disconnect();
    if (el.id === "menu-fold-changelog" && footMenu.hidden) return;
    const cur = document.activeElement;
    if (cur && cur !== el && cur !== document.body && cur !== document.documentElement) return;
    const target = el.id === "menu-fold-changelog"
      ? [...footMenu.querySelectorAll('[role="menuitem"]')].find((item) => item.offsetParent !== null)
      : footMore;
    target?.focus({ preventScroll: true });
  }) : null;
  document.addEventListener("focusin", (e) => {
    const el = e.target;
    if ((el?.id === "menu-fold-changelog" || el?.id === "nav-changelog") && sideFoot && changelogFocusRO) {
      focusedChangelog = el;
      changelogFocusRO.observe(sideFoot);
    } else if (focusedChangelog) {
      focusedChangelog = null;
      changelogFocusRO?.disconnect();
    }
  });
  document.addEventListener("focusout", (e) => {
    if (e.target === focusedChangelog && e.target.offsetParent !== null) {
      focusedChangelog = null;
      changelogFocusRO?.disconnect();
    }
  });

  const routerPicker = (0, shared.$)("#router-picker");
  const routerPickerForm = (0, shared.$)("#router-picker-form");
  const routerPickerGo = (0, shared.$)("#router-picker-go");
  let routerPickerSubmitting = false;
  let routerPickerOpener;
  // Handover mode reuses the same sheet; pickerHandover carries the source.
  let pickerHandover = null;
  routerPicker.addEventListener("close", () => {
    if (shared.pickOpen?.closest("#router-picker")) (0, shared.closePick)();
    if (routerPickerOpener?.isConnected) routerPickerOpener.focus({ preventScroll: true });
  });

  function prepareRouterKind(select, machine) {
    const device = shared.state.machines?.find((m) => m.id === machine);
    for (const option of select.options) {
      const note = device && !(0, shared.machineUp)(device) ? (globalThis.DuomuI18n?.t("menu.offline") ?? "电脑离线")
        : Array.isArray(device?.agents) && !device.agents.includes((0, shared.shortKind)(option.value)) ? (globalThis.DuomuI18n?.t("menu.notInstalled") ?? "未安装") : "";
      option.disabled = !!note;
      option.dataset.sub = note;
    }
    const before = select.value;
    if (select.selectedOptions[0]?.disabled) {
      const firstAvailable = [...select.options].find((option) => !option.disabled);
      if (firstAvailable) select.value = firstAvailable.value;
    }
    (0, shared.syncPick)(select);
    return select.value !== before;
  }

  function routerPickerSelection(form) {
    const { router_kind: kind, router_machine: machine, router_alias: alias, router_model: model, router_effort: effort } = form.elements;
    return {
      kind: kind.value, machine: machine.value, alias: alias.value,
      model: alias.value || model.disabled || model.value === "__custom" ? "" : model.value,
      effort: effort.disabled ? "" : effort.value,
    };
  }

  function routerPickerSame(router, selected) {
    return router.alive && (0, shared.shortKind)(selected.kind) === (0, shared.shortKind)(router.kind)
      && selected.machine === (router.machine || "") && selected.alias === (router.alias || "")
      && selected.model === (router.launch_model || "") && selected.effort === (router.launch_effort || "");
  }

  function routerPickerLabel(router, mode, selected) {
    if (!router.alive) return mode === "recovery" ? (globalThis.DuomuI18n?.t("chat.retryStart") ?? "重试启动") : (globalThis.DuomuI18n?.t("menu.start") ?? "启动");
    if (mode === "recovery" && router.problem) return globalThis.DuomuI18n?.t("menu.switchRetrySession") ?? "换会话重试";
    return !router.pending && mode === "switch" && routerPickerSame(router, selected) ? (globalThis.DuomuI18n?.t("menu.handoverNew") ?? "交接并换新会话") : (globalThis.DuomuI18n?.t("menu.handoverSwitch") ?? "交接并切换");
  }

  function setPickerError(message) {
    const error = (0, shared.$)("#router-picker-error");
    error.textContent = message || "";
    error.hidden = !message;
  }

  async function openRouterPicker(opener) {
    if (routerPicker.open || routerPickerSubmitting) return;
    pickerHandover = null;
    routerPickerForm._handover = false;
    (0, shared.resetHandoverPreview)(routerPickerForm);
    const mode = opener.dataset.routerPicker;
    routerPickerOpener = mode === "switch" && opener.closest("#duomu-menu") ? (0, shared.$)('[data-menu="duomu-menu"]') : opener;
    const router = shared.sup.router || {};
    const currentMachine = router.machine || "";
    const currentKind = (0, shared.aliasKind)((0, shared.shortKind)(router.kind || "claude"));
    // Every way to change Duomu's agent (the menu, the composer, an error's
    // retry) names it alike; only starting a stopped Duomu reads differently.
    const title = mode === "start" ? (globalThis.DuomuI18n?.t("chat.pickAgentStart") ?? "选择 Agent 启动") : (globalThis.DuomuI18n?.t("collie.switchMain") ?? "切换 Duomu 的 Agent");
    (0, shared.$)("#router-picker-title").textContent = title;
    const note = !router.alive ? (globalThis.DuomuI18n?.t("menu.noteNotAlive") ?? "Duomu 会按所选选项启动，并读取已有的记忆。")
      : mode === "recovery" && router.problem ? (globalThis.DuomuI18n?.t("menu.noteRecovery") ?? "Duomu 会同步已有记忆，再按所选选项开启新会话。旧对话仍可翻看。")
      : (globalThis.DuomuI18n?.t("menu.noteSwitch") ?? "当前会话先写入记忆，再按所选选项开启新会话。旧对话仍可翻看。");
    (0, shared.$)("#router-picker-note").textContent = note + (router.alive && router.pending
      ? (globalThis.DuomuI18n?.t("menu.notePending") ?? " 有已保存的设置尚未生效，请点「重启后生效」或选择不同的配置。") : "");
    (0, shared.$)("#router-picker-fields").innerHTML = `
      ${(0, shared.agentKindHTML)("router", currentKind, globalThis.DuomuI18n?.t("menu.duomuAgent") ?? "Duomu 自己用的 agent")}
      ${(0, shared.modelPick)("router", router.launch_model, router.launch_effort, router.alias)}
      ${(0, shared.many)(currentMachine) ? (0, shared.routerMachineField)(currentMachine) : `<input type="hidden" name="router_machine" value="${(0, shared.esc)(currentMachine)}">`}`;
    (0, shared.$$)("#router-picker-fields select").forEach(shared.enhance);
    const kind = routerPickerForm.elements.router_kind;
    let loading = true;
    const selectionChanged = () => {
      if (!kind.isConnected) return;
      const selected = routerPickerSelection(routerPickerForm);
      routerPickerGo.textContent = routerPickerLabel(router, mode, selected);
      routerPickerGo.disabled = loading || routerPickerSubmitting || !!kind.selectedOptions[0]?.disabled
        || (router.pending && routerPickerSame(router, selected));
    };
    routerPickerForm.onchange = selectionChanged;
    selectionChanged();
    setPickerError("");
    routerPicker.showModal();
    await (0, shared.bindAgentSettings)(routerPickerForm, "router", {
      prepareKind: prepareRouterKind,
      selectionChanged,
      loading(active) {
        if (active) setPickerError("");
        loading = active;
        selectionChanged();
      },
      onError: (err) => setPickerError(err.message),
    });
  }

  // Generic handover switch for herdr panes, external and history sessions:
  // the same sheet and cascading pickers, plus an optional note. The Router
  // keeps openRouterPicker above with its own copy and endpoint.
  async function openHandoverPicker(source, opener) {
    if (routerPicker.open || routerPickerSubmitting || !source) return;
    pickerHandover = source;
    routerPickerForm._handover = true;
    routerPickerOpener = opener?.closest?.(".menu-wrap")?.querySelector?.("[data-menu]") || opener;
    (0, shared.$)("#router-picker-title").textContent = globalThis.DuomuI18n?.t("collie.menuSwitchAgent") ?? "切换 Agent";
    (0, shared.$)("#router-picker-note").textContent = globalThis.DuomuI18n?.t("handover.note")
      ?? "当前会话先整理首轮目标与近期上下文，再按所选选项开启新会话。旧对话仍可翻看。";
    const currentKind = (0, shared.aliasKind)((0, shared.shortKind)(source.kind || "claude"));
    const currentMachine = source.machine || "";
    const machineHint = globalThis.DuomuI18n?.t("handover.machineHint") ?? "在所选电脑上沿用当前工作目录。";
    (0, shared.$)("#router-picker-fields").innerHTML = `
      ${(0, shared.agentKindHTML)("router", currentKind, globalThis.DuomuI18n?.t("menu.duomuAgent") ?? "Agent")}
      ${(0, shared.modelPick)("router", source.model || "", source.effort || "", source.alias || "")}
      ${(0, shared.many)(currentMachine)
        ? (0, shared.routerMachineField)(currentMachine, machineHint)
        : `<input type="hidden" name="router_machine" value="${(0, shared.esc)(currentMachine)}">`}
      ${(0, shared.handoverPreviewHTML)()}
      <label class="span2 handover-note-field">
        <span>${(0, shared.esc)(globalThis.DuomuI18n?.t("handover.noteLabel") ?? "补充说明")} <span class="muted">${(0, shared.esc)(globalThis.DuomuI18n?.t("common.optional") ?? "可选")}</span></span>
        <textarea name="handover_note" rows="3" maxlength="4000" placeholder="${(0, shared.esc)(globalThis.DuomuI18n?.t("handover.notePlaceholder") ?? "例如：优先保留现有实现，先补失败用例")}"></textarea>
      </label>`;
    (0, shared.$$)("#router-picker-fields select").forEach(shared.enhance);
    const kind = routerPickerForm.elements.router_kind;
    let loading = true;
    // Step 1 picks the agent, step 2 confirms what it receives (app-handover-preview.js).
    const selectionChanged = () => {
      if (!kind.isConnected) return;
      const preview = routerPickerForm._handoverPreview;
      routerPickerGo.textContent = preview?.step === 1 ? (globalThis.DuomuI18n?.t("handover.next") ?? "下一步")
        : (globalThis.DuomuI18n?.t("menu.handoverSwitch") ?? "交接并切换");
      routerPickerGo.disabled = loading || routerPickerSubmitting || !!kind.selectedOptions[0]?.disabled || !preview?.canSubmit();
    };
    (0, shared.startHandoverPreview)(routerPickerForm, source, { onChange: selectionChanged });
    routerPickerForm.onchange = selectionChanged;
    selectionChanged();
    setPickerError("");
    routerPicker.showModal();
    await (0, shared.bindAgentSettings)(routerPickerForm, "router", {
      prepareKind: prepareRouterKind,
      selectionChanged,
      loading(active) {
        if (active) setPickerError("");
        loading = active;
        selectionChanged();
      },
      onError: (err) => setPickerError(err.message),
    });
  }

  routerPickerForm.addEventListener("submit", async (e) => {
    const preview = routerPickerForm._handover === true ? routerPickerForm._handoverPreview : null;
    // In the handover's second step the footer's cancel goes back a step.
    if (preview && e.submitter?.hasAttribute("data-handover-back")) {
      e.preventDefault();
      preview.goStep(1);
      return;
    }
    if (e.submitter?.value === "cancel") return;
    e.preventDefault();
    if (routerPickerGo.disabled || routerPickerSubmitting) return;
    const selection = routerPickerSelection(routerPickerForm);
    if (preview?.step === 1) {
      preview.goStep(2);
      return;
    }
    if (routerPickerForm._handover === true) {
      let restoreEdits;
      routerPickerSubmitting = true;
      try {
        await (0, shared.submitHandoverPicker)({
          form: routerPickerForm,
          selection,
          source: pickerHandover,
          errorEl: (0, shared.$)("#router-picker-error"),
          setBusy(busy) { routerPickerGo.disabled = busy; (0, shared.busy)(routerPickerGo, busy); },
          close() { if (routerPicker.open) { restoreEdits = (0, shared.holdSheetEdits)(routerPicker); routerPicker.close(); } },
          reopen() { if (!routerPicker.open) { routerPicker.showModal(); restoreEdits?.(); } routerPickerGo.focus({ preventScroll: true }); },
        });
      } finally {
        routerPickerSubmitting = false;
        (0, shared.busy)(routerPickerGo, false);
        routerPickerForm.onchange?.();
      }
      return;
    }
    const body = { ...selection, confirm: true };
    routerPickerSubmitting = true;
    routerPickerGo.disabled = true;
    (0, shared.busy)(routerPickerGo);
    try {
      const result = await (0, shared.api)("/api/super/router/switch-agent", { body });
      routerPicker.close();
      (0, shared.toast)(result.waiting ? (globalThis.DuomuI18n?.t("menu.switchWaiting") ?? "当前轮次完成后会自动交接并切换") : result.handover ? (globalThis.DuomuI18n?.t("menu.switchHandover") ?? "已请求交接，完成后切换") : (globalThis.DuomuI18n?.t("menu.startingDuomu") ?? "正在启动 Duomu"));
    } catch (err) {
      const error = (0, shared.$)("#router-picker-error");
      error.hidden = false;
      error.textContent = err.message;
    } finally {
      routerPickerSubmitting = false;
      (0, shared.busy)(routerPickerGo, false);
      routerPickerForm.onchange();
    }
  });

  document.addEventListener("click", (e) => {
    if (e.target.closest("[data-router-devices]")) location.hash = "#/devices";
    if (e.target.closest("[data-router-settings]")) (0, shared.followHash)("#/settings/duomu");
    const opener = e.target.closest("[data-router-picker]");
    if (opener && !opener.disabled) openRouterPicker(opener).catch((err) => (0, shared.toast)(err.message, "attn"));
  });

  document.addEventListener("click", async (e) => {
    const action = e.target.closest("[data-act]");
    const act = action?.dataset.act;
    if (!act) return;
    const v = (0, shared.find)(shared.current);
    try {
      if (act === "interrupt") (0, shared.sendKeys)(["ctrl+c"]);
      if (act === "stop-worker") {
        const pane = shared.current;
        const worker = (0, shared.workerAtPane)(pane, v);
        if (!worker?.created_at || action.disabled) return;
        action.disabled = true;
        try {
          const label = globalThis.DuomuI18n?.t("pane.stopSession") ?? "停止会话";
          const i18n = globalThis.DuomuI18n;
          if (!(await (0, shared.ask)({
            title: i18n?.t("pane.stopSessionTitle") ?? "停止这个会话？",
            text: i18n?.t("pane.stopSessionText") ?? "当前任务和发给这个会话的排队消息将取消。",
            ok: label, warn: true,
          }))) return;
          await (0, shared.api)("/api/super/stop", { body: { worker: worker.name, created_at: worker.created_at }, hub: false });
          (0, shared.toast)(i18n?.t("ext.stopped") ?? "已停止");
          if (shared.view === "pane" && shared.current === pane) (0, shared.goBack)(true);
        } finally {
          action.disabled = false;
        }
      }
      if (act === "copy" && v) { await (0, shared.copy)(v.pane_id); (0, shared.toast)(globalThis.DuomuI18n?.t("ctx.copied", { id: v.pane_id }) ?? ("已复制 " + v.pane_id)); }
      if (act === "shell-here" && v) {
        const r = await (0, shared.api)("/api/agents", { body: { kind: "shell", cwd: v.cwd, machine: v.machine || "" } });
        location.hash = "#/p/" + encodeURIComponent(r.pane_id);
      }
      if (act === "close" && v) {
        const ws = v.workspace_label || v.workspace_id;
        if (!(await (0, shared.ask)({ title: globalThis.DuomuI18n?.t("menu.closeWsTitle", { name: ws }) ?? `关闭工作区「${ws}」？`, text: globalThis.DuomuI18n?.t("menu.closeWsText") ?? "里面的进程会被结束。", ok: globalThis.DuomuI18n?.t("common.close") ?? "关闭", warn: true }))) return;
        await (0, shared.postPaneChecked)(v.pane_id, `/api/workspaces/${encodeURIComponent(v.workspace_id)}/close`, { pane: v.pane_id }, "close");
        shared.state = { ...shared.state, agents: shared.state.agents.filter((a) => a.workspace_id !== v.workspace_id), shells: shared.state.shells.filter((a) => a.workspace_id !== v.workspace_id) };
        if (shared.store.get("last") === location.hash) shared.store.set("last", duomuMainRoute.home);
        (0, shared.goBack)(true);
      }
      if (act === "router-open") {
        const p = (0, shared.routerPane)();
        if (p) location.hash = "#/p/" + encodeURIComponent(p); else (0, shared.toast)(globalThis.DuomuI18n?.t("menu.duomuSleeping") ?? "Duomu 还在休眠；发一条消息就会唤醒它");
      }
      if (act === "router-restart" || act === "router-restart-with-handover") {
        const handover = act === "router-restart-with-handover";
        const force = !handover && !!e.target.closest("#duomu-menu");
        const text = handover ? (globalThis.DuomuI18n?.t("menu.restartHandoverText") ?? "当前会话会先整理记忆，重启后应用已保存的启动设置。")
          : force ? (globalThis.DuomuI18n?.t("menu.restartForceText") ?? "不会让当前会话交接记忆，直接关闭终端重开（仅卡死或异常时用）。会读取磁盘上已有的记忆，排队消息不会丢。")
          : (globalThis.DuomuI18n?.t("menu.restartNormalText") ?? "它会读自己的记忆恢复上下文，排队的消息不会丢。");
        if (!(await (0, shared.ask)({ title: force ? (globalThis.DuomuI18n?.t("menu.restartForceTitle") ?? "强制重启 Duomu？") : (globalThis.DuomuI18n?.t("menu.restartTitle") ?? "重启 Duomu？"), text, ok: force ? (globalThis.DuomuI18n?.t("menu.restartForceOk") ?? "强制重启") : (globalThis.DuomuI18n?.t("menu.restartOk") ?? "重启"), warn: force }))) return;
        const path = handover ? "/api/super/router/restart-with-handover" : "/api/super/router/restart";
        const result = await (0, shared.api)(path, { method: "POST", body: {} });
        (0, shared.toast)(result.waiting ? (globalThis.DuomuI18n?.t("menu.restartWaiting") ?? "当前轮次完成后会自动交接并重启") : result.handover ? (globalThis.DuomuI18n?.t("menu.restartHandover") ?? "已请求交接，完成后重启") : (globalThis.DuomuI18n?.t("menu.restarting") ?? "Duomu 正在重启"));
      }
      if (act === "pause") {
        const cur = (await (0, shared.api)("/api/super/settings")).settings;
        await (0, shared.api)("/api/super/settings", { body: { settings: { ...cur, paused: !cur.paused } } });
        (0, shared.invalidateSuperSettings)();
        (0, shared.fetchAuto)("settings").catch((err) => console.debug("refreshing settings:", err.message));
        (0, shared.toast)(cur.paused ? (globalThis.DuomuI18n?.t("menu.resumedDelivery") ?? "已恢复投递") : (globalThis.DuomuI18n?.t("chat.paused") ?? "已暂停投递"));
      }
      if (act === "auto") location.hash = "#/auto";
      if (act === "crew-strip") (0, shared.toggleCrewStrip)();
    } catch (err) { (0, shared.toast)(err.message, "attn", err.toastOpts); }
  });

  // ───────────────────────────── dedicated conv channel retry picker (reuses .pick-pop)
  let convRetrySelect = null;
  let convRetryCtx = null;
  function ensureConvRetrySelect() {
    if (convRetrySelect?.isConnected) return convRetrySelect;
    convRetrySelect = document.createElement("select");
    convRetrySelect.id = "conv-retry-select";
    convRetrySelect.dataset.native = "";
    convRetrySelect.hidden = true;
    convRetrySelect._allowReselect = true;
    convRetrySelect._openScrollGraceMs = 150;
    convRetrySelect.addEventListener("change", () => {
      const opt = convRetrySelect.selectedOptions[0];
      const ctx = convRetryCtx;
      const btn = convRetrySelect._pick;
      convRetryCtx = null;
      if (!opt) return;
      if (opt.dataset.settings === "1") {
        location.hash = "#/auto/settings";
        return;
      }
      runConvRetry(ctx, btn, opt.value, opt.dataset.label || opt.textContent || opt.value);
    });
    document.body.append(convRetrySelect);
    return convRetrySelect;
  }
  function fillConvRetrySelect(sel, opener) {
    const trigger = opener.dataset.trigger || "";
    const workerName = opener.dataset.convRetryMenu || "";
    if (!trigger) return false;
    const worker = workerName ? shared.sup?.workers?.find((w) => w.name === workerName) : null;
    const conv = opener.dataset.conv || worker?.conv || "";
    const ext = opener.dataset.ext || (conv ? String(conv).split(":")[0] : "");
    const items = globalThis.duomuRouterRecovery?.convRetryOptions?.({
      sup: shared.sup,
      worker,
      ext,
      conv,
      labels: shared.KIND_LABEL || {},
      machineName: (id) => (0, shared.machineName)(id),
    }) || [];
    if (!items.length) return false;
    const currentItem = items.find((it) => it.current);
    sel._pickHeader = globalThis.DuomuI18n?.t("conv.retryChannel") ?? "换通道重试";
    sel._pickCurrentValue = currentItem ? currentItem.id : "";
    sel.innerHTML = items.map((it) => {
      const attrs = [
        `value="${(0, shared.esc)(it.id)}"`,
        it.glyph ? `data-glyph="${(0, shared.esc)(it.glyph)}"` : "",
        it.sub ? `data-sub="${(0, shared.esc)(it.sub)}"` : "",
        it.badge ? `data-badge="${(0, shared.esc)(it.badge)}"` : "",
        it.badgeTone ? `data-badge-tone="${(0, shared.esc)(it.badgeTone)}"` : "",
        it.cooling ? 'data-muted="1"' : "",
        it.isSettings ? 'data-settings="1"' : "",
        it.label ? `data-label="${(0, shared.esc)(it.label)}"` : "",
        it.current ? "selected" : "",
      ].filter(Boolean).join(" ");
      return `<option ${attrs}>${(0, shared.esc)(it.title || it.label || it.id)}</option>`;
    }).join("");
    return true;
  }
  function findConvRetryOpener(anchor) {
    if (!anchor) return null;
    const sameKey = (el) => el && el.isConnected && !el.hidden
      && (el.dataset.trigger || "") === anchor.trigger
      && (el.dataset.convRetryMenu || "") === anchor.worker
      && (!anchor.conv || !el.dataset.conv || el.dataset.conv === anchor.conv);
    if (anchor.id) {
      const byID = document.getElementById(anchor.id);
      if (sameKey(byID)) return byID;
    }
    const all = [...document.querySelectorAll("[data-conv-retry-menu]")].filter(sameKey);
    if (!all.length) return null;
    if (anchor.inCrew) {
      const inCrew = all.find((el) => Boolean(el.closest("#crew")));
      if (inCrew) return inCrew;
    }
    if (anchor.entryId) {
      const inEntry = all.find((el) => (el.closest("[data-id]")?.dataset?.id || el.closest("[data-entry]")?.dataset?.entry || "") === anchor.entryId);
      if (inEntry) return inEntry;
    }
    return all[0];
  }
  function openConvRetryMenu(opener) {
    const sel = ensureConvRetrySelect();
    if (shared.pickOpen === sel && sel._pick === opener) {
      (0, shared.closePick)(false);
      return;
    }
    const trigger = opener.dataset.trigger || "";
    const workerName = opener.dataset.convRetryMenu || "";
    if (!fillConvRetrySelect(sel, opener)) return;
    const anchor = {
      id: opener.id || "",
      inCrew: Boolean(opener.closest?.("#crew")),
      entryId: opener.closest?.("[data-id]")?.dataset?.id || opener.closest?.("[data-entry]")?.dataset?.entry || "",
      trigger,
      worker: workerName,
      conv: opener.dataset.conv || "",
    };
    const rebind = () => {
      const live = sel._pick?.isConnected && !sel._pick.hidden ? sel._pick : findConvRetryOpener(anchor);
      if (!live) return null;
      sel._pick = live;
      return live;
    };
    sel._pick = opener;
    sel._rebindPick = () => Boolean(rebind());
    sel._onLangChange = () => {
      const live = rebind();
      if (!live) return false;
      return fillConvRetrySelect(sel, live);
    };
    convRetryCtx = { trigger, worker: workerName };
    (0, shared.openPick)(sel);
  }
  async function runConvRetry(ctx, btn, channelID, label) {
    if (!ctx?.trigger || !channelID) return;
    if (btn?.isConnected) (0, shared.busy)(btn, true);
    try {
      const res = await (0, shared.api)("/api/super/conv/retry-channel", {
        method: "POST",
        body: { trigger_id: ctx.trigger, worker: ctx.worker || "", channel_id: channelID },
      });
      for (const w of shared.sup?.workers || []) {
        if (!w) continue;
        if ((ctx.worker && w.name === ctx.worker) || (ctx.trigger && w.failed_trigger === ctx.trigger)) {
          w.failed_trigger = "";
          w.last_error = "";
          w.recovery = "";
          if (!w.ended && w.status === "error") w.status = "starting";
        }
      }
      if (shared.view === "pane") shared.renderHead?.();
      if (shared.view === "collie") shared.renderSuper?.(); else shared.tabShell?.parkedStale("chat");
      if (res?.answer_sent) {
        (0, shared.toast)(globalThis.DuomuI18n?.t("conv.retryAnswerSent") ?? "回答已经写好，已直接发回");
        return;
      }
      const shown = res?.channel || label;
      (0, shared.toast)(globalThis.DuomuI18n?.t("conv.retryStarted", { channel: shown }) ?? `已切至 ${shown} 重试`);
    } catch (err) {
      const isOldRunning = err?.code === "old_session_still_running" || err?.message === "旧会话还在运行，先停掉它再重试";
      if (isOldRunning) {
        const data = err?.data || {};
        const wName = String(data.worker || ctx.worker || "").trim();
        const wObj = wName ? (shared.sup?.workers || []).find((x) => x && x.name === wName) : null;
        const paneId = String(data.pane_id || (wName ? (0, shared.paneOf)?.(wName) : "") || wObj?.pane_id || "").trim();
        const historyId = String(data.history_id || wObj?.history_id || "").trim();
        const targetHash = paneId ? "#/p/" + encodeURIComponent(paneId) : historyId ? "#/h/" + encodeURIComponent(historyId) : "";
        const getMsg = () => globalThis.DuomuI18n?.t("conv.retryOldSessionRunning") ?? "旧会话还在运行，先停掉它再重试";
        const getAct = () => globalThis.DuomuI18n?.t("conv.retryOpenOldSession") ?? "打开旧会话";
        (0, shared.toast)(getMsg(), "attn", {
          ms: 8000,
          getText: getMsg,
          ...(targetHash ? {
            action: {
              label: getAct(),
              getLabel: getAct,
              onClick: () => { location.hash = targetHash; },
            },
          } : {}),
        });
        return;
      }
      const fallbackMsg = err?.status === 409
        ? (globalThis.DuomuI18n?.t("conv.retryAlreadyAnswered") ?? "该请求已发出或正在发送答复，无法重复重试")
        : (globalThis.DuomuI18n?.t("conv.retryFailed") ?? "换通道重试失败");
      const localized = err?.message
        ? (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message)
        : "";
      (0, shared.toast)(localized || fallbackMsg, "attn");
    } finally {
      if (btn?.isConnected) (0, shared.busy)(btn, false);
    }
  }
  document.addEventListener("click", (e) => {
    const opener = e.target.closest("[data-conv-retry-menu]");
    if (!opener) return;
    e.preventDefault();
    e.stopPropagation();
    openConvRetryMenu(opener);
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const opener = e.target.closest?.("[data-conv-retry-menu]");
    if (!opener || shared.pickOpen) return;
    e.preventDefault();
    openConvRetryMenu(opener);
  });

  // Touch tap outside any open popup menu closes the menu without triggering
  // controls underneath (including Send on pointerup); mouse, keyboard and
  // scroll gestures keep their desktop/native behavior unchanged.
  function openTouchMenus() {
    const list = [];
    for (const m of (0, shared.$$)(".menu")) {
      if (!m || m.hidden) continue;
      if (m.id) {
        list.push({ el: m, close: () => setMenu(m, false), closeOnScroll: false });
      } else if (typeof m._touchClose === "function") {
        list.push({ el: m, close: m._touchClose, closeOnScroll: !!m._closeOnScroll });
      } else if (m.classList?.contains?.("kb-more-menu")) {
        list.push({
          el: m,
          close: () => {
            m.dispatchEvent?.(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
            if (m.isConnected) m.remove?.();
          },
          closeOnScroll: false,
        });
      }
    }
    const ctxPop = (0, shared.$)("#ctx-pop");
    if (ctxPop && !ctxPop.hidden && !ctxPop.classList?.contains?.("center")) {
      list.push({ el: ctxPop, close: () => shared.closeCtx?.(false), closeOnScroll: false });
    }
    const projMore = (0, shared.$)("#proj-more-pop");
    if (projMore && !projMore.hidden && !projMore.classList?.contains?.("sheet")) {
      list.push({ el: projMore, close: () => shared.closeProjMore?.(false), closeOnScroll: false });
    }
    return list;
  }

  const TOUCH_DISMISS_SLOP = 10;
  let touchDismiss = null;
  let swallowTouchClick = null;

  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("pointerdown", (e) => {
      swallowTouchClick = null;
      touchDismiss = null;
      if (e.pointerType !== "touch" || e.isPrimary === false) return;
      const menus = openTouchMenus();
      if (!menus.length) return;
      const target = e.target;
      const outside = menus.filter((m) => !m.el.contains?.(target));
      if (!outside.length) return;
      touchDismiss = {
        pointerId: e.pointerId,
        x: e.clientX,
        y: e.clientY,
        moved: false,
        menus: outside,
      };
      // Block document-capture pointerdown handlers (mobile send-tap, sidebar
      // hold, bookmark pointerdown) without preventDefault() so native touch
      // scrolling still starts smoothly if the user drags instead of tapping.
      e.stopPropagation();
    }, true);

    window.addEventListener("pointermove", (e) => {
      if (!touchDismiss || e.pointerId !== touchDismiss.pointerId) return;
      if (!touchDismiss.moved && Math.hypot(e.clientX - touchDismiss.x, e.clientY - touchDismiss.y) > TOUCH_DISMISS_SLOP) {
        touchDismiss.moved = true;
        for (const m of touchDismiss.menus) {
          if (m.closeOnScroll) m.close();
        }
      }
    }, { capture: true, passive: true });

    window.addEventListener("pointercancel", (e) => {
      if (!touchDismiss || e.pointerId !== touchDismiss.pointerId) return;
      const td = touchDismiss;
      touchDismiss = null;
      for (const m of td.menus) {
        if (m.closeOnScroll) m.close();
      }
    }, true);

    window.addEventListener("pointerup", (e) => {
      if (!touchDismiss || e.pointerId !== touchDismiss.pointerId) return;
      const td = touchDismiss;
      touchDismiss = null;
      if (td.moved) {
        // Finger drifted past TOUCH_DISMISS_SLOP (e.g. 11-14px) where the
        // browser may still classify the gesture as a tap rather than a scroll.
        // Leave pointerup/scroll untouched, but if a synthetic click follows,
        // swallow it and close the menu instead of activating controls beneath.
        swallowTouchClick = { x: e.clientX, y: e.clientY, until: Date.now() + 600, menus: td.menus };
        return;
      }
      e.preventDefault();
      e.stopPropagation();
      for (const m of td.menus) m.close();
      swallowTouchClick = { x: e.clientX, y: e.clientY, until: Date.now() + 600 };
    }, true);

    window.addEventListener("mousedown", (e) => {
      if (!swallowTouchClick) return;
      if (Date.now() > swallowTouchClick.until) { swallowTouchClick = null; return; }
      e.preventDefault();
      e.stopPropagation();
      if (swallowTouchClick.menus) {
        const menus = swallowTouchClick.menus;
        swallowTouchClick.menus = null;
        for (const m of menus) m.close();
      }
    }, true);

    window.addEventListener("click", (e) => {
      if (!swallowTouchClick) return;
      const sc = swallowTouchClick;
      const active = Date.now() <= sc.until;
      swallowTouchClick = null;
      if (!active || e.detail === 0) return;
      e.preventDefault();
      e.stopPropagation();
      if (sc.menus) {
        for (const m of sc.menus) m.close();
      }
    }, true);
  }

});
