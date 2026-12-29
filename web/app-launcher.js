duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get openLauncher() { return openLauncher; },
    get launchProjectKey() { return sheet?.open && launchDirMode ? activeProjectKey : ""; },
  };

  // ───────────────────────────── launcher
  const sheet = (0, shared.$)("#launch");
  const launchForm = (0, shared.$)("#launch-form");
  const launchNote = (0, shared.$)("#launch-note");
  const lockedDirField = (0, shared.$)("#l-locked-dir-field");
  const lockedDirName = (0, shared.$)("#l-locked-dir-name");
  const lockedDirMachine = (0, shared.$)("#l-locked-dir-machine");
  const lockedDirPath = (0, shared.$)("#l-locked-dir-path");
  const lockedDirEdit = (0, shared.$)("#l-locked-dir-edit");
  const machineField = (0, shared.$)("#l-machine-field");
  const cwdField = (0, shared.$)("#l-cwd-field");
  const cwdInput = (0, shared.$)("#l-cwd");
  const nameInput = (0, shared.$)("#l-name");
  let nameTouched = false;

  let launchModels, launchInfo, launchAliases, launchKey, launchOpen = 0, launchEdit = 0;
  let pickMachine = "";
  let launchDirMode = false, launchDirEditOpen = false;
  let activeProjectKey = "", activeProjectLabel = "", initialDirCwd = "", initialDirMachine = "";
  let launchReturnTarget = null, launchSubmitted = false, launchSubmitting = false, launchSubmittingKind = null;
  let launchOfflineErrorMachine = null;
  const launchKind = () => (0, shared.$)("input[name=kind]:checked")?.value;

  function isPickedMachineOnline(id) {
    const target = id || "";
    const list = shared.state?.machines || [];
    const m = list.find((x) => x.id === target);
    if (!m) return !target;
    if (typeof shared.machineUp === "function") return !!(0, shared.machineUp)(m);
    if (typeof shared.machineOnline === "function") return !!(0, shared.machineOnline)(target);
    return m.local ? shared.state?.ok !== false : !!m.online;
  }
  function machineKeepId(preserve = false) {
    return launchDirMode || launchSubmitting || preserve ? pickMachine : undefined;
  }
  function syncLaunchGoLabel() {
    const go = (0, shared.$)("#launch-go");
    if (!go) return;
    const shell = (launchSubmitting ? launchSubmittingKind : launchKind()) === "shell";
    if (launchSubmitting) {
      go.textContent = shell
        ? (globalThis.DuomuI18n?.t("launch.opening") ?? "打开中…")
        : (globalThis.DuomuI18n?.t("launch.starting") ?? "启动中…");
    } else {
      go.textContent = shell
        ? (globalThis.DuomuI18n?.t("launch.open") ?? "打开")
        : (globalThis.DuomuI18n?.t("menu.start") ?? "启动");
    }
  }
  function syncLaunchOfflineError() {
    const error = (0, shared.$)("#launch-error");
    if (!error) return;
    if (launchOfflineErrorMachine === null) return;
    if (isPickedMachineOnline(launchOfflineErrorMachine)) {
      launchOfflineErrorMachine = null;
      error.textContent = "";
      return;
    }
    const mName = typeof shared.machineName === "function"
      ? (shared.machineName)(launchOfflineErrorMachine)
      : (launchOfflineErrorMachine || (globalThis.DuomuI18n?.t("side.localMachine") ?? "本机"));
    error.textContent = globalThis.DuomuI18n?.t("launch.machineOffline", { name: mName })
      ?? `${mName} 当前离线，请等待上线或点「修改」切换电脑`;
  }

  function syncRecentActive() {
    const cur = cwdInput?.value?.trim() || "";
    for (const btn of (0, shared.$$)("#recent button[data-d]")) {
      btn.classList.toggle("on", btn.dataset.d === cur);
    }
  }
  function syncLockedDirBar() {
    if (!lockedDirField) return;
    if (lockedDirEdit) {
      lockedDirEdit.textContent = launchDirEditOpen
        ? (globalThis.DuomuI18n?.t("launch.lockDir") ?? "收起")
        : (globalThis.DuomuI18n?.t("launch.editDir") ?? "修改");
      lockedDirEdit.setAttribute("aria-expanded", String(launchDirEditOpen));
    }
    if (!launchDirMode) return;
    const rawCwd = cwdInput?.value?.trim() || "~";
    const sameOrigin = rawCwd === initialDirCwd && pickMachine === initialDirMachine;
    const displayLabel = (sameOrigin && activeProjectLabel)
      || (0, shared.base)?.(rawCwd)
      || rawCwd;
    const displayPath = typeof shared.tilde === "function" ? (0, shared.tilde)(rawCwd) : rawCwd;
    if (lockedDirName) lockedDirName.textContent = displayLabel;
    if (lockedDirPath) {
      lockedDirPath.textContent = displayPath;
      lockedDirPath.title = rawCwd;
    }
    if (lockedDirMachine) {
      const machines = shared.state?.machines || [];
      if (machines.length >= 2 || pickMachine) {
        const up = isPickedMachineOnline(pickMachine);
        const mName = typeof shared.machineName === "function"
          ? (0, shared.machineName)(pickMachine)
          : (pickMachine || (globalThis.DuomuI18n?.t("side.localMachine") ?? "本机"));
        const color = typeof shared.machineColor === "function" ? (0, shared.machineColor)(pickMachine) : "";
        lockedDirMachine.hidden = false;
        lockedDirMachine.className = "proj-machine" + (up ? "" : " offline");
        if (color) lockedDirMachine.style.setProperty("--mc", color);
        else lockedDirMachine.style.removeProperty("--mc");
        lockedDirMachine.title = mName;
        lockedDirMachine.innerHTML = `<span class="dot ${up ? "online" : "offline"}" aria-hidden="true"></span><span class="pm-name">${(0, shared.esc)(mName)}</span>`;
      } else {
        lockedDirMachine.hidden = true;
        lockedDirMachine.innerHTML = "";
      }
    }
  }
  function syncDirFieldsVisibility(preserveMachine = false) {
    if (launchNote) launchNote.hidden = launchDirMode;
    if (lockedDirField) lockedDirField.hidden = !launchDirMode;
    const showFull = !launchDirMode || launchDirEditOpen;
    if (cwdField) cwdField.hidden = !showFull;
    if (machineField) {
      const ms = (0, shared.machineChoices)(machineKeepId(preserveMachine), true);
      machineField.hidden = !showFull || ms.length < 2;
    }
  }
  function restoreLaunchFocus(ret) {
    if (!ret) return;
    let el = null;
    if (ret.kind === "proj-add" && ret.projId) {
      const escId = typeof CSS !== "undefined" && CSS.escape ? CSS.escape(ret.projId) : ret.projId;
      el = document.querySelector(`.proj-act-btn[data-proj-add="${escId}"]`);
      if (el && typeof getComputedStyle === "function" && getComputedStyle(el).display === "none") {
        el = document.querySelector(`details.group.proj[data-fold="p:${escId}"] > summary`);
      }
    } else if (ret.kind === "global") {
      el = (0, shared.$)("#new-btn");
    }
    el?.focus?.({ preventScroll: true });
  }

  function suggestName() {
    if (!nameTouched) nameInput.value = "";
    // A terminal needs only a computer and a folder.
    const shell = launchKind() === "shell";
    (0, shared.$$)("#launch .agent-only").forEach((f) => f.hidden = shell);
    syncLaunchGoLabel();
    if (!shell) refreshLaunchModels();
  }
  // Render model/effort/alias options synchronously from already-resolved info
  // (also safe during an in-flight submit because it preserves launchModels).
  function renderLaunchModelOptions(kind, info, aliases, useAliasEffort = false) {
    const mSel = (0, shared.$)("#l-model"), eSel = (0, shared.$)("#l-effort"), aSel = (0, shared.$)("#l-alias");
    if (!info) {
      mSel._html = mSel.innerHTML = `<option value="">${(0, shared.esc)(globalThis.DuomuI18n?.t("pane.defaultModel") ?? "默认模型")}</option>`;
      (0, shared.syncPick)(mSel);
      (0, shared.syncPick)(aSel);
      fillLaunchEfforts({}, eSel.value);
      return;
    }
    (0, shared.setModelRetry)(mSel, info, () => refreshLaunchModels(false, true));
    const list = (0, shared.aliasesOfKind)(aliases || [], kind), selected = (0, shared.keptAlias)(aliases || [], list, aSel.value);
    const a = list.find((x) => x.name === selected) || (selected ? { name: selected } : null);
    aSel.innerHTML = (0, shared.aliasOpts)(list, selected);
    aSel.value = selected;
    aSel.hidden = list.length === 0 && !selected;
    (0, shared.syncPick)(aSel);
    const effort = useAliasEffort ? a?.effort || "" : eSel.value;
    if ((0, shared.followAlias)(mSel, a, info)) {
      fillLaunchEfforts(info, effort, (0, shared.aliasRuns)(a), a?.effort, a);
      return;
    }
    const model = mSel.value, def = info.default ? (0, shared.modelName)(info.default) : "";
    const defModelLbl = globalThis.DuomuI18n?.t("pane.defaultModel") ?? "默认模型";
    const subDef = info.default ? (globalThis.DuomuI18n?.t("launch.nowIs", { id: info.default }) ?? ("现在是 " + info.default)) : (globalThis.DuomuI18n?.t("pane.agentOwn") ?? "agent 自己的设置");
    const defOptText = def ? (globalThis.DuomuI18n?.t("launch.defaultWith", { v: def }) ?? `默认（${def}）`) : (globalThis.DuomuI18n?.t("mach.default") ?? "默认");
    mSel._html = mSel.innerHTML = `<option value="" data-short="${(0, shared.esc)(defModelLbl)}" data-sub="${(0, shared.esc)(subDef)}">${(0, shared.esc)(defOptText)}</option>` +
      (info.models || []).map((m) => `<option value="${(0, shared.esc)(m.id)}" data-sub="${(0, shared.esc)((0, shared.modelName)(m.id) !== m.id ? m.id : "")}">${(0, shared.esc)((0, shared.modelName)(m.id))}</option>`).join("");
    mSel.value = (info.models || []).some((m) => m.id === model) ? model : "";
    fillLaunchEfforts(info, effort);
    (0, shared.syncPick)(mSel);
  }
  // Model and effort for a new agent: "" leaves it to that computer's settings.
  function refreshLaunchModels(useAliasEffort = false, refresh = false) {
    const kind = launchKind(), machine = pickMachine, key = kind + "@" + machine;
    const mSel = (0, shared.$)("#l-model"), eSel = (0, shared.$)("#l-effort"), aSel = (0, shared.$)("#l-alias");
    if (launchKey !== key) {
      launchKey = key;
      launchInfo = null;
      launchAliases = null;
      (0, shared.setModelRetry)(mSel, null);
      for (const sel of [mSel, eSel, aSel]) {
        sel._html = sel.innerHTML = "";
        sel.value = "";
      }
      aSel.hidden = true;
      (0, shared.followAlias)(mSel, null);
      renderLaunchModelOptions(kind, null, null, false);
    }
    const ready = Promise.all([(0, shared.modelsFor)(kind, machine, refresh), (0, shared.aliasesOn)(machine)]).then(([info, aliases]) => {
      if (launchModels !== ready || launchKind() !== kind || pickMachine !== machine) return;
      launchInfo = info;
      launchAliases = aliases;
      renderLaunchModelOptions(kind, info, aliases, useAliasEffort);
    });
    launchModels = ready;
    return ready;
  }
  (0, shared.$)("#l-alias").addEventListener("change", () => refreshLaunchModels(true));
  function fillLaunchEfforts(info, want, model = (0, shared.$)("#l-model").value, aliasEffort = "", alias = null) {
    const eSel = (0, shared.$)("#l-effort");
    const cur = (0, shared.modelOption)(info, model);
    const effs = (0, shared.effortsOf)(info, cur);
    const defE = (0, shared.defaultEffortOf)(info, cur, aliasEffort, alias);
    const inheritProfile = !defE && (0, shared.aliasUsesOtherCodexConfig)(alias);
    const defLbl = globalThis.DuomuI18n?.t("mach.default") ?? "默认";
    const agentDecides = inheritProfile
      ? (globalThis.DuomuI18n?.t("effort.inheritProfile") ?? "继承 profile")
      : (globalThis.DuomuI18n?.t("pane.agentDecides") ?? "agent 自己定");
    const defShort = shared.EFFORT_LABEL[defE] || defE || defLbl;
    const defText = globalThis.DuomuI18n?.t("launch.defaultWith", { v: shared.EFFORT_LABEL[defE] || defE || agentDecides }) ?? `默认（${shared.EFFORT_LABEL[defE] || defE || agentDecides}）`;
    eSel.innerHTML = `<option value="" data-short="${(0, shared.esc)(defShort)}">${(0, shared.esc)(defText)}</option>` +
      effs.map((e) => `<option value="${(0, shared.esc)(e)}" data-short="${(0, shared.esc)(shared.EFFORT_LABEL[e] || e)}">${(0, shared.esc)(shared.EFFORT_LABEL[e] || e)}</option>`).join("");
    eSel.value = effs.includes(want) ? want : "";
    eSel.hidden = effs.length === 0;
    (0, shared.syncPick)(eSel);
  }
  (0, shared.$)("#l-model").addEventListener("change", () => {
    if (launchInfo) fillLaunchEfforts(launchInfo, (0, shared.$)("#l-effort").value);
  });
  const recentKey = (machine = pickMachine) => "recentDirs" + (machine ? ":" + machine : "");
  // Other hubs' computers too: a session can be started there by hand.
  function renderMachinePick(allowReassign = true) {
    const ms = (0, shared.machineChoices)(machineKeepId(!allowReassign), true);
    if (machineField) machineField.hidden = (launchDirMode && !launchDirEditOpen) || ms.length < 2;
    if (allowReassign && !launchDirMode && !ms.some((m) => m.id === pickMachine)) pickMachine = ms[0]?.id || "";
    const sel = (0, shared.$)("#l-machine"), html = (0, shared.machineOptions)(ms, pickMachine);
    if (sel._html !== html) { sel._html = html; sel.innerHTML = html; }
    sel.value = pickMachine;
    (0, shared.syncPick)(sel);
    markKinds(!launchSubmitting);
  }
  // Agents the chosen computer doesn't have can't be picked.
  function markKinds(allowReassign = true) {
    const have = (shared.state.machines || []).find((m) => m.id === pickMachine)?.agents;
    for (const r of (0, shared.$$)("input[name=kind]")) {
      const k = (0, shared.shortKind)(r.value);
      const card = r.closest(".kind-card"), small = card.querySelector("small");
      small.dataset.cmd ||= small.textContent;
      const missing = Array.isArray(have) && k in shared.AGENT_LABEL && !have.includes(k);
      r.disabled = missing;
      card.classList.toggle("missing", missing);
      card.title = missing ? (globalThis.DuomuI18n?.t("launch.notInstalledOn", { agent: shared.AGENT_LABEL[k] }) ?? ("这台电脑上没装 " + shared.AGENT_LABEL[k])) : "";
      small.textContent = missing ? (globalThis.DuomuI18n?.t("launch.notInstalledShort") ?? "没装") : small.dataset.cmd;
    }
    if (allowReassign && (0, shared.$)("input[name=kind]:checked")?.disabled) {
      const first = (0, shared.$$)("input[name=kind]").find((r) => !r.disabled);
      if (first) { first.checked = true; first.dispatchEvent(new Event("change")); }
    }
  }
  function resetDir() {
    clearTimeout(browseTimer);
    const recent = shared.store.get(recentKey(), []);
    cwdInput.value = recent[0] || "~";
    (0, shared.$)("#recent").innerHTML = recent.slice(0, 6).map((d) => `<button type="button" data-d="${(0, shared.esc)(d)}">${(0, shared.esc)(d)}</button>`).join("");
    syncRecentActive();
    syncLockedDirBar();
    browse(cwdInput.value);
  }
  (0, shared.$)("#l-machine").addEventListener("change", (e) => {
    pickMachine = e.target.value;
    launchOfflineErrorMachine = null;
    (0, shared.$)("#launch-error").textContent = "";
    shared.store.set("machine", pickMachine);
    renderMachinePick();
    (0, shared.$)("#dirs").innerHTML = "";
    resetDir();
    suggestName();
  });
  lockedDirEdit?.addEventListener("click", () => {
    launchDirEditOpen = !launchDirEditOpen;
    if (launchDirEditOpen) renderMachinePick();
    syncLockedDirBar();
    syncDirFieldsVisibility();
    if (launchDirEditOpen) browse(cwdInput.value);
  });
  function openLauncher({ machine, prompt = "", cwd = "", projectKey = "", projectLabel = "", returnTarget = null } = {}) {
    shared.closeProjMore?.(false);
    shared.closeCtx?.();
    shared.closePick?.();
    launchOpen++;
    nameTouched = false;
    launchSubmitted = false;
    launchSubmitting = false;
    launchSubmittingKind = null;
    launchOfflineErrorMachine = null;
    launchDirMode = Boolean(projectKey && cwd);
    activeProjectKey = launchDirMode ? projectKey : "";
    activeProjectLabel = launchDirMode ? (projectLabel || "") : "";
    initialDirCwd = launchDirMode ? String(cwd) : "";
    initialDirMachine = launchDirMode ? (machine ?? "") : "";
    launchDirEditOpen = !launchDirMode;
    launchReturnTarget = returnTarget || { kind: "global" };
    (0, shared.$)("#launch-error").textContent = "";
    (0, shared.$)("#l-prompt").value = prompt;
    // The computer picked here last; never picked: the one work goes to by default.
    pickMachine = machine !== undefined ? machine : (shared.store.get("machine", null) ?? shared.targetDefault?.machine ?? "");
    renderMachinePick();
    const recent = shared.store.get(recentKey(), []);
    cwdInput.value = cwd || recent[0] || "~";
    (0, shared.$)("#recent").innerHTML = recent.slice(0, 6).map((d) => `<button type="button" data-d="${(0, shared.esc)(d)}">${(0, shared.esc)(d)}</button>`).join("");
    syncRecentActive();
    const radio = (0, shared.$)(`input[name=kind][value="${shared.store.get("kind", "claude")}"]`);
    if (radio && !radio.disabled) radio.checked = true;
    markKinds();
    if (prompt && (0, shared.$)("input[name=kind]:checked")?.value === "shell") {
      const agent = (0, shared.$$)("input[name=kind]").find((input) => input.value !== "shell" && !input.disabled);
      if (agent) agent.checked = true;
    }
    syncLockedDirBar();
    syncDirFieldsVisibility();
    suggestName();
    if (!launchDirMode || launchDirEditOpen) browse(cwdInput.value);
    if (!sheet.open) sheet.showModal();
    if (launchDirMode) shared.renderSessions?.();
    const focusRadio = (0, shared.$)("input[name=kind]:checked") || (0, shared.$)("#launch-go");
    focusRadio?.focus?.({ preventScroll: true });
    if (shared.prefs.notify() && "Notification" in window && Notification.permission === "default") Notification.requestPermission();
  }
  (0, shared.$)("#new-btn").addEventListener("click", () => openLauncher({ returnTarget: { kind: "global" } }));
  (0, shared.$$)("input[name=kind]").forEach((r) => r.addEventListener("change", suggestName));
  nameInput.addEventListener("input", () => { nameTouched = true; });
  (0, shared.$)("#recent").addEventListener("click", (e) => {
    const d = e.target.closest("button")?.dataset.d;
    if (d) { clearTimeout(browseTimer); cwdInput.value = d; syncRecentActive(); syncLockedDirBar(); browse(d); }
  });

  let browseTimer, browseSeq = 0;
  async function browse(p) {
    const seq = ++browseSeq;
    try {
      const r = await (0, shared.api)("/api/dirs?path=" + encodeURIComponent(p) + (pickMachine ? "&machine=" + encodeURIComponent(pickMachine) : ""));
      if (seq === browseSeq && p === cwdInput.value) (0, shared.$)("#dirs").innerHTML = r.dirs.map((d) => `<li data-d="${(0, shared.esc)(d)}">${(0, shared.esc)(d)}</li>`).join("");
    } catch { if (seq === browseSeq) (0, shared.$)("#dirs").innerHTML = ""; }
  }
  cwdInput.addEventListener("input", () => {
    syncRecentActive();
    syncLockedDirBar();
    clearTimeout(browseTimer);
    browseTimer = setTimeout(() => browse(cwdInput.value), 250);
  });
  (0, shared.$)("#dirs").addEventListener("click", (e) => {
    const d = e.target.closest("li")?.dataset.d;
    if (!d) return;
    clearTimeout(browseTimer);
    cwdInput.value = ((cwdInput.value.trim() || "~").replace(/\/+$/, "") || "~") + "/" + d;
    syncRecentActive();
    syncLockedDirBar();
    browse(cwdInput.value);
  });
  (0, shared.$)("#dir-up").addEventListener("click", () => {
    clearTimeout(browseTimer);
    const v = (cwdInput.value.trim() || "~").replace(/\/+$/, "");
    const up = v.includes("/") ? v.slice(0, v.lastIndexOf("/")) || "/" : "~";
    cwdInput.value = up;
    syncRecentActive();
    syncLockedDirBar();
    browse(up);
  });
  sheet.addEventListener("click", (e) => {
    if (e.target === sheet || e.target.closest('button[value="cancel"]')) sheet.close("cancel");
  });
  sheet.addEventListener("close", () => {
    const wasDir = launchDirMode;
    const submitted = launchSubmitted;
    const ret = launchReturnTarget;
    launchDirMode = false;
    launchDirEditOpen = false;
    activeProjectKey = "";
    activeProjectLabel = "";
    initialDirCwd = "";
    initialDirMachine = "";
    launchReturnTarget = null;
    launchSubmitted = false;
    launchSubmitting = false;
    launchSubmittingKind = null;
    launchOfflineErrorMachine = null;
    if (wasDir) shared.renderSessions?.();
    if (!submitted && ret) {
      if (typeof requestAnimationFrame === "function") requestAnimationFrame(() => restoreLaunchFocus(ret));
      else restoreLaunchFocus(ret);
    }
  });
  launchForm.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.target.tagName !== "INPUT") return;
    if ((0, shared.composing)?.(e) || e.isComposing) return;
    const go = (0, shared.$)("#launch-go");
    if (!go || go.disabled) return;
    e.preventDefault();
    if (typeof launchForm.requestSubmit === "function") launchForm.requestSubmit(go);
    else go.click();
  });
  launchForm.addEventListener("change", () => launchEdit++);
  globalThis.DuomuI18n?.onChange?.(() => {
    if (!sheet?.open) {
      launchKey = "";
      launchInfo = null;
      launchAliases = null;
      syncLockedDirBar();
      return;
    }
    if (launchSubmitting) {
      renderMachinePick(false);
      syncLockedDirBar();
      syncDirFieldsVisibility(true);
      syncLaunchGoLabel();
      syncLaunchOfflineError();
      const kind = launchKind();
      if (kind !== "shell") {
        const key = kind + "@" + pickMachine;
        renderLaunchModelOptions(kind, launchKey === key ? launchInfo : null, launchKey === key ? launchAliases : null, false);
      }
      return;
    }
    renderMachinePick(false);
    syncLockedDirBar();
    syncDirFieldsVisibility(true);
    syncLaunchOfflineError();
    suggestName();
  });
  (0, shared.$)("#launch-form").addEventListener("submit", async (e) => {
    if (e.submitter?.value !== "go") return;
    e.preventDefault();
    const kind = launchKind(), machine = pickMachine, shell = kind === "shell";
    const go = (0, shared.$)("#launch-go");
    if (go.disabled) return;
    if (!isPickedMachineOnline(machine)) {
      launchOfflineErrorMachine = machine;
      syncLockedDirBar();
      syncLaunchOfflineError();
      (0, shared.$)("#launch-error").scrollIntoView({ block: "nearest" });
      return;
    }
    launchOfflineErrorMachine = null;
    const body = { kind, cwd: cwdInput.value.trim(), machine, require_cwd: true };
    const opening = launchOpen, edit = launchEdit;
    go.disabled = true;
    (0, shared.busy)(go);
    launchSubmitting = true;
    launchSubmittingKind = kind;
    syncLaunchGoLabel();
    (0, shared.$)("#launch-error").textContent = "";
    try {
      if (!shell) {
        const alias = (0, shared.$)("#l-alias").value;
        const model = (0, shared.$)("#l-model").value, effort = (0, shared.$)("#l-effort").value;
        Object.assign(body, { name: nameInput.value.trim(), prompt: (0, shared.$)("#l-prompt").value, model: "", effort: "", alias: "" });
        if (alias || model || effort) {
          const ready = launchInfo?.error ? refreshLaunchModels(false, true) : launchModels;
          await ready;
          if (!sheet.open || opening !== launchOpen) return;
          if (edit !== launchEdit || ready !== launchModels || machine !== pickMachine || kind !== launchKind() ||
              body.cwd !== cwdInput.value.trim() || body.name !== nameInput.value.trim() || body.prompt !== (0, shared.$)("#l-prompt").value) {
            throw new Error(globalThis.DuomuI18n?.t("launch.optionsChanged") ?? "启动选项已更改，请确认后重新启动");
          }
          if (launchInfo.error) throw new Error(globalThis.DuomuI18n?.t("launch.verifyModelErr", { msg: launchInfo.error.message }) ?? ("无法核对这台电脑的模型和档位，请重试：" + launchInfo.error.message));
          if (alias !== (0, shared.$)("#l-alias").value || !alias && (model !== (0, shared.$)("#l-model").value || effort !== (0, shared.$)("#l-effort").value)) {
            throw new Error(globalThis.DuomuI18n?.t("launch.unavailableErr") ?? "所选模型或档位在这台电脑上不可用，请重新选择");
          }
          Object.assign(body, { model: (0, shared.$)("#l-model").value, effort: (0, shared.$)("#l-effort").value, alias });
        }
      }
      const hub = (0, shared.hubOf)(machine);
      const checkedHub = hub && !["", "~", "~/"].includes(body.cwd);
      const r = await (0, shared.api)(checkedHub ? "/api/agents/launch" : "/api/agents", {
        body, hub: hub || false, missingRouteMessage: checkedHub ? (globalThis.DuomuI18n?.t("launch.updateTargetHub") ?? "目标 Duomu 需要更新后才能核对启动目录") : "",
      });
      shared.store.set("kind", body.kind);
      if (body.cwd) {
        const key = recentKey(machine);
        shared.store.set(key, [body.cwd, ...shared.store.get(key, []).filter((d) => d !== body.cwd)].slice(0, 8));
      }
      launchSubmitted = true;
      sheet.close();
      if (typeof shared.closeMobileDrawer === "function") shared.closeMobileDrawer({ restoreFocus: false });
      if (r.warning) (0, shared.toast)(r.warning, "attn");
      location.hash = "#/p/" + encodeURIComponent(r.pane_id);
    } catch (err) {
      const error = (0, shared.$)("#launch-error");
      error.textContent = err.message;
      error.scrollIntoView({ block: "nearest" });
    } finally {
      go.disabled = false;
      (0, shared.busy)(go, false);
      launchSubmitting = false;
      launchSubmittingKind = null;
      syncLaunchGoLabel();
      if (sheet?.open) {
        renderMachinePick(false);
        syncLockedDirBar();
        syncDirFieldsVisibility(true);
        syncLaunchOfflineError();
        const curKind = launchKind();
        if (curKind !== "shell") {
          const curKey = curKind + "@" + pickMachine;
          if (launchKey === curKey && launchInfo) {
            renderLaunchModelOptions(curKind, launchInfo, launchAliases, false);
          } else {
            refreshLaunchModels();
          }
        }
      }
    }
  });

});
