duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderHead() { return renderHead; },
    get renderSessionChips() { return renderSessionChips; },
    get defaultMode() { return defaultMode; },
    get paneMode() { return paneMode; },
    get rememberPaneMode() { return rememberPaneMode; },
    get stream() { return stream; }, set stream(value) { stream = value; },
    get term() { return term; }, set term(value) { term = value; },
    get size() { return size; }, set size(value) { size = value; },
    get prevScreenLines() { return prevScreenLines; }, set prevScreenLines(value) { prevScreenLines = value; },
    get sseScreenLines() { return sseScreenLines; }, set sseScreenLines(value) { sseScreenLines = value; },
    get pendingScreen() { return pendingScreen; }, set pendingScreen(value) { pendingScreen = value; },
    get screenFresh() { return screenFresh; }, set screenFresh(value) { screenFresh = value; },
    get screenWheel() { return screenWheel; }, set screenWheel(value) { screenWheel = value; },
    get screenKind() { return screenKind; }, set screenKind(value) { screenKind = value; },
    get screenCursor() { return screenCursor; }, set screenCursor(value) { screenCursor = value; },
    get screenCache() { return screenCache; },
    get scrollSyncTimer() { return scrollSyncTimer; }, set scrollSyncTimer(value) { scrollSyncTimer = value; },
    get topProbeTimer() { return topProbeTimer; }, set topProbeTimer(value) { topProbeTimer = value; },
    get pageUpBusy() { return pageUpBusy; }, set pageUpBusy(value) { pageUpBusy = value; },
    get homeFollowups() { return homeFollowups; }, set homeFollowups(value) { homeFollowups = value; },
    get homeFollowupBusy() { return homeFollowupBusy; }, set homeFollowupBusy(value) { homeFollowupBusy = value; },
    get lastSseSeq() { return lastSseSeq; }, set lastSseSeq(value) { lastSseSeq = value; },
    get lastScreenRevision() { return lastScreenRevision; }, set lastScreenRevision(value) { lastScreenRevision = value; },
    get wheelGen() { return wheelGen; }, set wheelGen(value) { wheelGen = value; },
    get pendingScrollPerf() { return pendingScrollPerf; }, set pendingScrollPerf(value) { pendingScrollPerf = value; },
    get lastWheelRtt() { return lastWheelRtt; }, set lastWheelRtt(value) { lastWheelRtt = value; },
    get screenPrependGen() { return screenPrependGen; }, set screenPrependGen(value) { screenPrependGen = value; },
    get wheelUp() { return wheelUp; },
    get wheelOut() { return wheelOut; },
    get cancelScreenScrollTimers() { return cancelScreenScrollTimers; },
    get setScreenWheel() { return setScreenWheel; },
    get recordScreenPerf() { return recordScreenPerf; },
    get curMode() { return curMode; },
    get applyMode() { return applyMode; },
    get setMode() { return setMode; },
    get screenNearBottom() { return screenNearBottom; },
    get hideJump() { return hideJump; },
    get resetScreen() { return resetScreen; },
    get loadTermScript() { return loadTermScript; },
    get ensureTerm() { return ensureTerm; },
  };

  // ───────────────────────────── one agent: header
  // CTX_WARN_PCT: a session this full is close to compacting.
  const CTX_WARN_PCT = 80;
  shared.narrowMQ?.addEventListener?.("change", () => {
    if (!(0, shared.$)("#worker-error").hidden) renderHead();
  });
  function renderHead() {
    typeof shared.syncPromptButtons === "function" && shared.syncPromptButtons();
    const pane = (0, shared.find)(shared.current);
    let worker = (0, shared.workerAtPane)(shared.current, pane);
    if (!worker && !pane && shared.current) {
      worker = shared.sup.workers.find((w) => w.pane_id === shared.current && (w.died_mid_turn || (w.ended && w.conv && w.status === "error" && w.failed_trigger)));
    }
    (0, shared.$)('#more-menu [data-act="stop-worker"]').hidden = !worker?.created_at || !!worker?.ended;
    const v = pane || (worker && { ...worker, status: worker.status || "starting" });
    typeof shared.delegated !== "undefined" && shared.delegated.pane();
    if (!v) {
      const errorBox = (0, shared.$)("#worker-error");
      if (errorBox) {
        errorBox.hidden = true;
        errorBox._dismissed = "";
      }
      return;
    }
    (0, shared.markSeen)(v);
    (0, shared.$)("#d-name").textContent = (0, shared.isLocalRouter)(v) ? (globalThis.DuomuI18n?.t("pane.duomuTerm") ?? "Duomu 的终端") : v.is_agent ? (0, shared.title)(v) : (worker?.name || (0, shared.termName)(v));
    (0, shared.$)("#d-name").title = v.is_agent && v.name && !(0, shared.isLocalRouter)(v) ? (globalThis.DuomuI18n?.t("pane.nameTitle", { name: v.name }) ?? `名字：${v.name}`) : "";
    const kind = v.kind || worker?.kind;
    const queueButton = (0, shared.$)("[data-queue-send]");
    queueButton.hidden = !pane?.is_agent || !(0, shared.queueSendKeys)(kind);
    const agyQueue = (0, shared.isAgyKind)(kind);
    queueButton.textContent = agyQueue ? "Alt+M" : "Ctrl+↵";
    const queueLabel = agyQueue ? (globalThis.DuomuI18n?.t("pane.queueToggle") ?? "切换排队或立即发送") : (globalThis.DuomuI18n?.t("pane.queueSendAria") ?? "立即发送排队消息");
    queueButton.title = (agyQueue ? "Alt+M" : "Ctrl+Enter") + (globalThis.DuomuI18n?.isEn?.() ? ": " : "：") + queueLabel;
    queueButton.setAttribute("aria-label", queueLabel);
    const kindLabel = shared.KIND_LABEL[kind] || kind || "";
    (0, shared.$)("#d-kind").textContent = kindLabel;
    const role = worker ? (globalThis.DuomuI18n?.t("side.byDuomu") ?? "Duomu 派出") : "";
    (0, shared.$)("#d-worker").hidden = !role;
    (0, shared.$)("#d-worker").textContent = role;
    const status = worker ? (0, shared.workerStatus)(worker, pane) : v.status;
    const st = (0, shared.$)("#d-status");
    st.className = "status " + status;
    st.innerHTML = `<span class="dot ${(0, shared.esc)(status)}"></span>${(0, shared.esc)(shared.STATUS_LABEL[status] || status)}`;
    const errorBox = (0, shared.$)("#worker-error");
    const errorText = worker && status === "error" ? String(worker.last_error || "").trim() : "";
    const canConvRetry = !!(worker && status === "error" && worker.conv && worker.failed_trigger);
    const incident = errorText || canConvRetry
      ? JSON.stringify([shared.current, worker.created_at, worker.failed_trigger, worker.error_retries, errorText]) : "";
    if (errorBox._dismissed !== incident) errorBox._dismissed = "";
    errorBox.hidden = !incident || errorBox._dismissed === incident;
    if (!errorBox.hidden) {
      const dismiss = (0, shared.$)("#worker-error-dismiss");
      dismiss.innerHTML = (0, shared.ico)("x");
      dismiss.onclick = () => {
        errorBox._dismissed = incident;
        errorBox.hidden = true;
      };
      const retries = Number(worker.error_retries) || 0;
      const retryLabel = retries === 1
        ? (globalThis.DuomuI18n?.t("pane.errorRetryOne") ?? "自动重试 1 次后仍失败")
        : retries > 1 ? (globalThis.DuomuI18n?.t("pane.errorRetryMany", { n: retries }) ?? `自动重试 ${retries} 次后仍失败`) : "";
      const title = (0, shared.esc)([shared.STATUS_LABEL[status] || status, retryLabel].filter(Boolean).join(" · "));
      const narrow = shared.narrow();
      (0, shared.$)("#worker-error-title").innerHTML = narrow
        ? `<button type="button" class="banner-detail touch-hit"><span class="banner-label">${title}</span></button>`
        : title;
      const errPre = (0, shared.$)("#worker-error-text");
      errPre.textContent = errorText;
      errPre.hidden = !errorText;
      const copyWrap = (0, shared.$)("#worker-error-copy")?.closest?.(".fv-copy");
      if (copyWrap) copyWrap.hidden = !errorText;
      const retryBtn = (0, shared.$)("#worker-error-retry");
      if (retryBtn) {
        retryBtn.hidden = !canConvRetry;
        if (canConvRetry) {
          retryBtn.dataset.convRetryMenu = worker.name || "";
          retryBtn.dataset.trigger = worker.failed_trigger;
          retryBtn.dataset.ext = worker.conv ? String(worker.conv).split(":")[0] : "";
          retryBtn.dataset.conv = worker.conv || "";
          const label = globalThis.DuomuI18n?.t("conv.retryChannel") ?? "换通道重试";
          const visibleLabel = narrow ? globalThis.DuomuI18n?.t("conv.retryChannelShort") ?? label : label;
          retryBtn.setAttribute("aria-label", label);
          retryBtn.innerHTML = `${(0, shared.ico)("arrow-left-right")}<span>${(0, shared.esc)(visibleLabel)}</span>${(0, shared.ico)("chevron-down")}`;
        }
      }
    }
    // With more than one computer, say which one it runs on; its own home
    // folder shortens to ~ (big Linux boxes keep homes outside /home).
    const ms = shared.state.machines || [];
    const home = ms.find((m) => m.id === (v.machine || ""))?.home;
    const cwd = home && (v.cwd || "").startsWith(home) ? "~" + v.cwd.slice(home.length) : (0, shared.tilde)(v.cwd);
    (0, shared.renderSessionCwd)("d-cwd", (ms.length > 1 ? (0, shared.machineName)(v.machine) + " · " : "") + cwd, v.cwd);
    const u = v.context, pct = u?.window ? Math.floor(u.used * 100 / u.window) : 0;
    const dcx = (0, shared.$)("#d-ctx");
    const dcxHTML = u?.used && u.window ? (0, shared.ctxHTML)(pct, u.used, u.window) : "";
    if (dcx._html !== dcxHTML) { dcx.innerHTML = dcx._html = dcxHTML; dcx.title = dcx.textContent; }
    dcx.classList.toggle("warn", pct >= CTX_WARN_PCT);
    renderSessionChips(v);
    (0, shared.syncPaneHandoverEntry)?.();
    if (shared.view === "pane") (0, shared.maybeRefreshHeaderStatus)();
    // The pane may have shown up before the page knew what it is (a fresh
    // terminal): once it does, switch to the view that fits.
    if (shared.view === "pane" && stream && (0, shared.$)("#viewer").dataset.mode !== curMode()) { (0, shared.closeStream)(); (0, shared.resetChat)(); resetScreen(); (0, shared.openStream)(); }
    (0, shared.$)("#input")._slashPrefetch?.();
    (0, shared.$)("#input").placeholder = (0, shared.isLocalRouter)(v) ? (globalThis.DuomuI18n?.t("pane.inputDuomu") ?? "直接在 Duomu 的终端里输入…") : (v.is_agent || worker) ? (globalThis.DuomuI18n?.t("pane.inputAgent", { kind: kindLabel || "Agent" }) ?? `给 ${kindLabel || "Agent"} 发消息…`) : (globalThis.DuomuI18n?.t("pane.inputShell") ?? "输入命令…");
  }

  // Claude's effort picker applies to the current session. Its model chip
  // stays read-only. Codex can switch both through /model.
  const CODEX_INLINE_MODEL = "0.164"; // codex's /model takes a model and --reasoning from here on
  const SWITCH_OK = new Set(["idle", "done", "unknown"]); // a command typed mid-turn would be read as a message
  const VERSIONS_KEEP_MS = 10 * 60e3;
  const agentVers = new Map(); // machine → { t, p: its agents' versions }
  function agentVersions(machine) {
    const have = shared.sysm.get(machine)?.r?.versions;
    if (have) return have;
    const at = agentVers.get(machine);
    if (at && Date.now() - at.t < VERSIONS_KEEP_MS) return at.p;
    const p = (0, shared.api)(`/api/sysmon?machine=${encodeURIComponent(machine)}&since=${Math.ceil(Date.now() / 1000)}`)
      .then((r) => r.versions || {}, () => { agentVers.delete(machine); return {}; });
    agentVers.set(machine, { t: Date.now(), p });
    return p;
  }
  // sess: what the chips show and for which pane; fixed says why they can't
  // change whatever the agent is doing.
  let sess = null, sessSeq = 0, sessBusy = false;
  const queuedNotes = new Map(); // pane_id → adapted effort note
  const seenSwitchFailures = new Map();
  const seenPending = new Map(); // pane_id → { kind, model, effort, target }

  const txPane = (key, fallback, vars) => globalThis.DuomuI18n?.t(key, vars) ?? fallback.replace(/\{(\w+)\}/g, (_, k) => vars?.[k] ?? "");
  const describeSwitchTarget = (kind, model, effort, curModel, curEffort) => {
    const parts = [];
    if (kind !== "claude" && model && model !== curModel) parts.push((0, shared.modelName)(model));
    if (effort && effort !== curEffort) {
      const effLabel = shared.EFFORT_LABEL[effort] || effort;
      parts.push((globalThis.DuomuI18n?.t("chat.effortPrefix") ?? "思考 ") + effLabel);
    }
    if (!parts.length) {
      if (kind !== "claude" && model) parts.push((0, shared.modelName)(model));
      if (effort) parts.push((globalThis.DuomuI18n?.t("chat.effortPrefix") ?? "思考 ") + (shared.EFFORT_LABEL[effort] || effort));
    }
    return parts.join(" · ");
  };

  function renderQueueBar(pane, status, pending) {
    const bar = (0, shared.$)("#pane-model-queue-bar");
    if (!bar) return;
    if (!pending || !sess?.pane || sess.pane !== pane) {
      bar.hidden = true;
      bar.innerHTML = "";
      bar.classList?.remove?.("attn");
      return;
    }
    const blocked = status === "blocked";
    const target = describeSwitchTarget(sess.kind, pending.model, pending.effort, sess.model, sess.effort);
    const tag = blocked ? txPane("pane.queueDeferredTag", "已顺延") : txPane("pane.queueTag", "下轮生效");
    const adapted = queuedNotes.get(pane) || "";
    const sub = adapted || (blocked ? txPane("pane.queueBlockedNote", "（待确认处理后自动执行）") : txPane("pane.queueAutoNote", "（当前回合完成后自动执行）"));
    const body = txPane("pane.queueWillSwitch", "将切换至 {target}", { target: `<strong>${(0, shared.esc)(target)}</strong>` });
    const cancelLabel = globalThis.DuomuI18n?.t("common.cancel") ?? "取消";
    bar.classList?.toggle?.("attn", blocked);
    bar.innerHTML = `<span class="bar-ico">${(0, shared.ico)("clock")}</span><span class="bar-text"><span class="bar-tag">${(0, shared.esc)(tag)}</span>${body}<span class="bar-sub">${(0, shared.esc)(sub)}</span></span><button type="button" class="bar-close" data-cancel-model-queue>${(0, shared.esc)(cancelLabel)}</button>`;
    bar.hidden = false;
  }

  async function renderSessionChips(v, refresh = false) {
    const kSel = (0, shared.$)("#p-kind"), aSel = (0, shared.$)("#p-alias"), mSel = (0, shared.$)("#p-model"), eSel = (0, shared.$)("#p-effort");
    const w = (0, shared.isWorker)(v.name) ? shared.sup.workers.find((x) => x.name === v.name && !x.ended) : null;
    const run = v.run || w?.run || ["", ""];
    const ps = v.pending_switch || null;
    const prevPending = seenPending.get(v.pane_id);
    const failure = v.switch_failure;
    if (failure && !ps && seenSwitchFailures.get(v.pane_id) !== failure.generation) {
      seenSwitchFailures.set(v.pane_id, failure.generation);
      (0, shared.toast)(txPane("pane.queueFailed", "未能切换思考强度：{reason}", { reason: failure.reason }), "attn");
    } else if (!failure) {
      seenSwitchFailures.delete(v.pane_id);
    }
    if (ps) {
      seenPending.set(v.pane_id, {
        kind: (0, shared.shortKind)(v.kind),
        model: ps.model || "",
        effort: ps.effort || "",
        target: describeSwitchTarget((0, shared.shortKind)(v.kind), ps.model, ps.effort, run[0] || "", run[1] || ""),
      });
    } else if (prevPending) {
      seenPending.delete(v.pane_id);
      queuedNotes.delete(v.pane_id);
      const matched = prevPending.kind === "claude"
        ? (prevPending.effort && run[1] === prevPending.effort)
        : ((!prevPending.model || run[0] === prevPending.model) && (!prevPending.effort || run[1] === prevPending.effort));
      if (!failure && matched && prevPending.target) {
        (0, shared.toast)(txPane("pane.queueApplied", "已切换至 {target}", { target: prevPending.target }));
      }
    }
    const kind = (0, shared.shortKind)(v.kind), machine = v.machine || "", remote = !!(0, shared.hubOf)(v.pane_id);
    const show = v.is_agent && !(0, shared.isLocalRouter)(v) && shared.AGENT_KINDS.some(([k]) => k === kind);
    const alias = show ? w?.alias || "" : ""; // a task Duomu started through an alias
    const pSig = ps ? `${ps.model || ""}:${ps.effort || ""}` : "";
    const key = show ? [v.pane_id, kind, machine, alias, ...run, pSig, shared.modelGen, globalThis.DuomuI18n?.getLang?.() || "zh"].join("|") : "";
    if (sess?.key === key && !refresh) return lockSession();
    const seq = ++sessSeq;
    const samePane = sess?.pane === v.pane_id;
    sess = { key };
    kSel.hidden = mSel.hidden = eSel.hidden = !show;
    aSel.hidden = !alias;
    aSel.innerHTML = alias ? `<span class="pv"><span class="pt">${(0, shared.esc)(alias)}</span></span>` : "";
    if (!refresh && !samePane) {
      (0, shared.setModelRetry)(mSel, null);
      mSel.disabled = eSel.disabled = true;
      mSel._pickDisplayHTML = eSel._pickDisplayHTML = null;
      mSel._pickQueued = eSel._pickQueued = false;
      for (const s of [mSel, eSel]) (0, shared.syncPick)(s);
    }
    if (!show) { renderQueueBar(null, "", null); return; }
    kSel.innerHTML = `<span class="pv"><span class="pi">${shared.GLYPHS[kind] || shared.GLYPHS.agent}</span><span class="pt">${(0, shared.esc)(shared.KIND_LABEL[kind] || kind)}</span></span>`;
    const [info, vers] = await Promise.all([remote ? {} : (0, shared.modelsFor)(kind, machine, refresh), kind === "codex" && !remote ? agentVersions(machine) : {}]);
    if (seq !== sessSeq) return;
    (0, shared.setModelRetry)(mSel, info, () => renderSessionChips(v, true));
    const own = !run[0], model = run[0] || info.default || "";
    const effort = (0, shared.observedEffortOf)(run[1]);
    const targetModel = ps?.model || model;
    const target = (0, shared.modelOption)(info, targetModel);
    const targetEffort = ps ? ps.effort || (target?.efforts?.includes(effort) ? effort : "") : effort;
    const list = [...(info.models || [])];
    if (model && !list.some((m) => m.id === model)) list.unshift({ id: model });
    if (targetModel && !list.some((m) => m.id === targetModel)) list.push({ id: targetModel });
    const defModelLbl = globalThis.DuomuI18n?.t("pane.defaultModel") ?? "默认模型";
    const agentOwnLbl = globalThis.DuomuI18n?.t("pane.agentOwn") ?? "agent 自己的设置";
    const agentDecidesLbl = globalThis.DuomuI18n?.t("pane.agentDecides") ?? "agent 自己定";
    const defLbl = globalThis.DuomuI18n?.t("mach.default") ?? "默认";
    mSel.innerHTML = (model ? "" : `<option value="" data-short="${(0, shared.esc)(defModelLbl)}" disabled>${(0, shared.esc)(agentOwnLbl)}</option>`)
      + list.map((m) => `<option value="${(0, shared.esc)(m.id)}" data-short="${(0, shared.esc)((0, shared.modelName)(m.id))}" data-sub="${(0, shared.esc)([(0, shared.modelName)(m.id) !== m.id ? m.id : "", m.id === model && own ? agentOwnLbl : ""].filter(Boolean).join(" · "))}">${(0, shared.esc)((0, shared.modelName)(m.id))}</option>`).join("");
    const effs = (0, shared.effortsOf)(info, target);
    const effOpt = (e, extra = "") => `<option value="${(0, shared.esc)(e)}" data-short="${(0, shared.esc)(shared.EFFORT_LABEL[e] || e || defLbl)}" ${extra}>${(0, shared.esc)(shared.EFFORT_LABEL[e] || e || agentDecidesLbl)}</option>`;
    const visibleEffort = target?.efforts && !effs.includes(targetEffort) ? "" : targetEffort;
    eSel.innerHTML = (effs.includes(visibleEffort) ? "" : effOpt(visibleEffort, "disabled"))
      + effs.map((e) => effOpt(e, `data-sub="${(0, shared.esc)(e)}"`)).join("");
    mSel.value = targetModel; eSel.value = visibleEffort;
    eSel.hidden = !effs.length;
    const tipEffort = run[1] ? ((globalThis.DuomuI18n?.isEn?.() ? ", " : "，") + (globalThis.DuomuI18n?.t("chat.effortPrefix") ?? "思考 ") + (shared.EFFORT_LABEL[run[1]] || run[1])) : "";
    sess = { key, pane: v.pane_id, kind, machine, model, effort: run[1], pending: ps, tip: own ? agentOwnLbl : (0, shared.modelName)(run[0]) + tipEffort,
      fixed: kind === "agy" ? (globalThis.DuomuI18n?.t("pane.agyModelFixed") ?? "Antigravity 在会话里换模型或思考强度会改掉以后新会话的默认，这里只显示")
        : remote ? (globalThis.DuomuI18n?.t("pane.remoteModelFixed") ?? "另一个 hub 上的会话，到那边去换")
        : kind === "codex" && (0, shared.cmpVer)(vers.codex || "0", CODEX_INLINE_MODEL) < 0 ? (globalThis.DuomuI18n?.t("pane.codexVerFixed", { min: CODEX_INLINE_MODEL, cur: vers.codex || (globalThis.DuomuI18n?.t("pane.unknownVer") ?? "未知版本") }) ?? `Codex ${CODEX_INLINE_MODEL} 起才能在会话里直接换，这台是 ${vers.codex || "未知版本"}`) : "",
      missing: !list.length };
    lockSession();
  }

  function isBusyQueueStatus(kind, status) {
    const claude = kind === "claude";
    if (status === "blocked") return false;
    return !(SWITCH_OK.has(status) && (!claude || status !== "unknown"));
  }

  // The chips stay interactive while working (queueing for the next turn boundary),
  // and stay locked while blocked on confirmation or read-only.
  function lockSession() {
    const mSel = (0, shared.$)("#p-model"), eSel = (0, shared.$)("#p-effort");
    if (!sess?.pane) return;
    const live = (0, shared.find)(sess.pane);
    const claude = sess.kind === "claude", status = live?.status;
    const pending = live?.pending_switch || sess.pending || null;
    sess.pending = pending;
    const blocked = status === "blocked";
    const busyQueue = !sess.fixed && !sessBusy && !blocked && isBusyQueueStatus(sess.kind, status);
    const why = sess.fixed || (sessBusy ? (globalThis.DuomuI18n?.t("pane.switching") ?? "正在换…")
      : blocked ? (globalThis.DuomuI18n?.t("pane.finishConfirmFirst") ?? "请先处理会话里的待确认事项")
      : "");
    const noList = globalThis.DuomuI18n?.t("pane.noModelList") ?? "没读到模型列表";
    const modelWhy = claude ? (globalThis.DuomuI18n?.t("pane.claudeModelReadOnly") ?? "Claude 模型在这里仅显示") : why || (sess.missing && !mSel._modelRetry ? noList : "");
    const modelTitle = modelWhy || (busyQueue ? txPane("pane.busyQueueModelTip", "会话忙碌中，选中后下轮自动生效") : (globalThis.DuomuI18n?.t("pane.modelTitleCur", { tip: sess.tip }) ?? `换这个会话的模型（现在用的：${sess.tip}）`));
    const effortTitle = why || (sess.missing ? noList : "") || (busyQueue ? txPane("pane.busyQueueEffortTip", "会话忙碌中，选中后下轮自动生效") : (claude ? (globalThis.DuomuI18n?.t("pane.effortTitleClaude") ?? "切换思考强度，仅对当前会话生效") : (globalThis.DuomuI18n?.t("pane.effortTitle") ?? "换这个会话的思考强度")));
    const inhibitedEffort = !!why || sess.missing;

    const modelChanged = !claude && !!(pending?.model && pending.model !== sess.model);
    const effortChanged = !!(pending?.effort && pending.effort !== (sess.effort || ""));
    const curLabel = txPane("pane.optCurrent", "当前");
    const queuedLabel = txPane("pane.optQueued", "下轮生效");
    const busyHeader = busyQueue ? txPane("pane.busyQueueTitle", "会话忙碌中 · 选中后下轮自动生效") : "";

    mSel._pickHeader = busyHeader;
    eSel._pickHeader = busyHeader;
    mSel._pickCurrentValue = busyQueue || pending ? sess.model : undefined;
    eSel._pickCurrentValue = busyQueue || pending ? (sess.effort || "") : undefined;
    mSel._allowReselect = !!pending;
    eSel._allowReselect = !!pending;

    const mBadges = new Map();
    if (busyQueue || pending) {
      if (sess.model) mBadges.set(sess.model, { cls: "", text: curLabel });
      if (modelChanged) mBadges.set(pending.model, { cls: "queued-opt", text: queuedLabel });
    }
    const eBadges = new Map();
    if (busyQueue || pending) {
      if (sess.effort) eBadges.set(sess.effort, { cls: "", text: curLabel });
      if (effortChanged) eBadges.set(pending.effort, { cls: "queued-opt", text: queuedLabel });
    }
    mSel._pickBadges = mBadges.size ? mBadges : null;
    eSel._pickBadges = eBadges.size ? eBadges : null;

    mSel._pickQueued = modelChanged;
    eSel._pickQueued = effortChanged;
    mSel._pickDisplayHTML = modelChanged
      ? `<span class="q-dot" aria-hidden="true"></span><span class="pt"><span class="q-cur">${(0, shared.esc)((0, shared.modelName)(sess.model))}</span><span class="q-arrow">→</span>${(0, shared.esc)((0, shared.modelName)(pending.model))}</span>`
      : null;
    eSel._pickDisplayHTML = effortChanged
      ? `<span class="pi">${(0, shared.ico)("gauge")}</span><span class="pt"><span class="q-cur">${(0, shared.esc)(shared.EFFORT_LABEL[sess.effort] || sess.effort || "")}</span><span class="q-arrow">→</span>${(0, shared.esc)(shared.EFFORT_LABEL[pending.effort] || pending.effort)}</span>`
      : null;

    mSel.disabled = !!modelWhy; eSel.disabled = inhibitedEffort;
    mSel.title = modelTitle; eSel.title = effortTitle;
    for (const s of [mSel, eSel]) (0, shared.syncPick)(s);
    renderQueueBar(sess.pane, status, pending);
  }

  async function cancelQueuedSwitch(pane, quiet = false) {
    if (!pane || sessBusy) return;
    sessBusy = true; lockSession();
    try {
      await (0, shared.api)((0, shared.paneURL)(pane, "model/pending"), { method: "DELETE", hub: false });
      const v = (0, shared.find)(pane);
      if (v) delete v.pending_switch;
      if (sess?.pane === pane) sess.pending = null;
      seenPending.delete(pane);
      queuedNotes.delete(pane);
      if (!quiet) (0, shared.toast)(txPane("pane.queueCancelled", "已取消下轮切换"));
    } catch (err) {
      (0, shared.toast)(err.message, "attn", err.toastOpts);
    } finally {
      sessBusy = false;
      const v = (0, shared.find)(shared.current);
      if (v) await renderSessionChips(v);
    }
  }

  async function switchSession(change) {
    const s = sess;
    if (!s?.pane || sessBusy) return;
    const live = (0, shared.find)(s.pane);
    const status = live?.status;
    const busyQueue = isBusyQueueStatus(s.kind, status);
    const pending = live?.pending_switch || s.pending || null;
    const baseModel = pending?.model || s.model;
    const baseEffort = pending?.effort || s.effort;
    const to = { model: change.model ?? baseModel, effort: change.effort ?? baseEffort };
    let adaptedNote = "";
    // A new model may not have the old level; its own default then.
    if (change.model && change.effort == null && to.effort) {
      const info = await (0, shared.modelsFor)(s.kind, s.machine);
      const target = (0, shared.modelOption)(info, to.model);
      if (target?.efforts?.length && !target.efforts.includes(to.effort)) {
        to.effort = (0, shared.defaultEffortOf)(info, target, to.effort);
        const effLabel = shared.EFFORT_LABEL[to.effort] || to.effort;
        adaptedNote = txPane("pane.queueAdaptedNote", "（思考强度已自动适配为 {effort}）", { effort: effLabel });
      }
    }
    if (busyQueue && to.model === s.model && (to.effort || "") === (s.effort || "")) {
      if (pending) {
        await cancelQueuedSwitch(s.pane, true);
        (0, shared.toast)(txPane("pane.queueCleared", "已恢复当前配置，无需排队"));
      }
      return;
    }
    sessBusy = true; lockSession();
    try {
      const result = await (0, shared.postPaneChecked)(s.pane, (0, shared.paneURL)(s.pane, "model"), {
        kind: s.kind, ...to, from: [s.model, s.effort || ""], queue: busyQueue,
      }, "sent");
      const v = (0, shared.find)(s.pane);
      if (result.queued) {
        const ps = result.pending_switch || { kind: s.kind, model: to.model, effort: to.effort, from: [s.model, s.effort || ""] };
        if (v) v.pending_switch = ps;
        if (adaptedNote) queuedNotes.set(s.pane, adaptedNote);
        else queuedNotes.delete(s.pane);
        const target = describeSwitchTarget(s.kind, ps.model, ps.effort, s.model, s.effort);
        seenPending.set(s.pane, { kind: s.kind, model: ps.model, effort: ps.effort, target });
        (0, shared.toast)(txPane("pane.queueToast", "已排队：下轮自动切换至 {target}", { target }));
        return;
      }
      if (v) delete v.pending_switch;
      seenPending.delete(s.pane);
      queuedNotes.delete(s.pane);
      if (s.kind === "claude") {
        if (v) v.run = [v.run?.[0] || "", result.effort];
        (0, shared.toast)(globalThis.DuomuI18n?.t("pane.switchedEffort", { effort: shared.EFFORT_LABEL[result.effort] || result.effort }) ?? `当前会话的思考强度已切到 ${shared.EFFORT_LABEL[result.effort] || result.effort}`);
        return;
      }
      if (v) v.run = [to.model, to.effort];
      const effPart = to.effort ? (globalThis.DuomuI18n?.t("pane.switchedEffortPart", { effort: shared.EFFORT_LABEL[to.effort] || to.effort }) ?? (" · 思考 " + (shared.EFFORT_LABEL[to.effort] || to.effort))) : "";
      (0, shared.toast)(globalThis.DuomuI18n?.t("pane.switchedModel", { model: (0, shared.modelName)(to.model), effort: effPart }) ?? `已在会话里切到 ${(0, shared.modelName)(to.model)}${effPart}`);
    } catch (err) {
      (0, shared.toast)(err.message, "attn", err.toastOpts);
      if (sess === s) sess = { key: "" }; // show what it was again
    } finally {
      sessBusy = false;
      const v = (0, shared.find)(shared.current);
      if (v) await renderSessionChips(v);
    }
  }
  (0, shared.$)("#p-model").addEventListener("change", (e) => switchSession({ model: e.target.value }));
  (0, shared.$)("#p-effort").addEventListener("change", (e) => switchSession({ effort: e.target.value }));
  (0, shared.$)("#pane-model-queue-bar")?.addEventListener("click", (e) => {
    if (e.target.closest("[data-cancel-model-queue]") && sess?.pane) void cancelQueuedSwitch(sess.pane);
  });

  // ───────────────────────────── one agent: streams
  const defaultMode = () => shared.store.get("mode2", "chat");
  const PANE_MODE_LIMIT = 200;
  const paneModes = () => new Map(shared.store.get("paneModes", []));
  const paneMode = (pane) => paneModes().get(pane) || ((0, shared.workerAtPane)(pane) || !(0, shared.find)(pane) ? "chat" : defaultMode());
  function rememberPaneMode(pane, mode) {
    const modes = paneModes();
    const choice = mode || modes.get(pane);
    if (!choice) return;
    modes.delete(pane);
    modes.set(pane, choice);
    shared.store.set("paneModes", [...modes].slice(-PANE_MODE_LIMIT));
  }
  function migratePaneModes() {
    const prefix = "duomu.paneMode:";
    try {
      const keys = Object.keys(localStorage).filter((key) => key.startsWith(prefix));
      if (!keys.length) return;
      const old = new Map();
      for (const key of keys) {
        const pane = key.slice(prefix.length), mode = shared.store.get(key.slice("duomu.".length));
        if (pane && pane !== "null" && ["chat", "screen", "log"].includes(mode)) old.set(pane, mode);
      }
      for (const [pane, mode] of paneModes()) {
        old.delete(pane);
        old.set(pane, mode);
      }
      localStorage.setItem("duomu.paneModes", JSON.stringify([...old].slice(-PANE_MODE_LIMIT)));
      for (const key of keys) localStorage.removeItem(key);
    } catch (err) { console.warn("migrating pane view preferences:", err); }
  }
  migratePaneModes();
  let stream = null;
  let term = null;
  let size = { cols: 0, rows: 0 };
  let prevScreenLines = null;
  let sseScreenLines = null;
  let pendingScreen = null;
  let screenFresh = true;
  let screenWheel = false; // the frame says: hand the wheel to the program (paneWheel)
  let screenKind = "";
  let screenCursor = false;
  const screenCache = window.duomuScreenCache.createScreenCache();
  let scrollSyncTimer = null;
  let topProbeTimer = null;
  let pageUpBusy = false;
  let homeFollowups = 0;
  let homeFollowupBusy = false;
  let lastSseSeq = 0, lastScreenRevision = 0;
  let wheelGen = 0;
  let pendingScrollPerf = null;
  let lastWheelRtt = 80;
  let screenPrependGen = 0;
  const screenPerfLog = (window.__duomuScreenPerf = []);
  const wheelUp = window.duomuWheel.tracker(); // how far that turned the program's view up
  // Wheel reports go out BURST at a time, strictly one request in flight
  // (wheel.js sender), without waiting behind unrelated sendChain work. Upward
  // wheel sends ask the server to return the updated frame inline as a compact
  // diff (wait: true, diff: true, base_seq) so cold misses over remote hubs
  // finish in 1 RTT and fit in a single TCP segment.
  const wheelOut = window.duomuWheel.sender((pane, text) => {
    const isUp = text.includes("\x1b[<64;");
    const genBefore = screenPrependGen;
    const wg = wheelGen;
    const tSent = performance.now();
    return (0, shared.postScreenText)(pane, text, isUp)
      .then((frame) => {
        const rtt = performance.now() - tSent;
        lastWheelRtt = lastWheelRtt * 0.6 + rtt * 0.4;
        if (wg !== wheelGen || pane !== shared.current || curMode() !== "screen") return;
        if (frame) (0, shared.paintScreenFrame)(frame);
        if (isUp && screenPrependGen === genBefore) {
          (0, shared.armTopProbe)(Math.max(400, Math.round(lastWheelRtt * 1.5 + 220)));
        }
      })
      .catch((e) => { if (e?.name !== "TimeoutError" && e?.name !== "AbortError") (0, shared.toast)(e.message); });
  });
  function cancelScreenScrollTimers() {
    wheelGen++;
    clearTimeout(scrollSyncTimer); scrollSyncTimer = null;
    clearTimeout(topProbeTimer); topProbeTimer = null;
    pendingScrollPerf = null;
    pageUpBusy = false;
    homeFollowups = 0;
    homeFollowupBusy = false;
  }
  function setScreenWheel(on) {
    const want = !!on;
    const v = (0, shared.$)("#viewer");
    if (want) v.dataset.wheel = "1"; else delete v.dataset.wheel;
    if (screenWheel !== want) {
      screenWheel = want;
      (0, shared.fitTerm)();
    }
  }
  function recordScreenPerf(entry) {
    screenPerfLog.push(entry);
    if (screenPerfLog.length > 80) screenPerfLog.shift();
  }

  // A plain shell has no conversation to show, so it opens on the screen.
  const isShell = () => {
    const v = (0, shared.find)(shared.current);
    return !!v && !v.is_agent && v.status !== "starting" && !(0, shared.workerAtPane)(shared.current, v);
  };
  let shellMode = null; // a shell's own pick; never overwrites the agent default
  const curMode = () => {
    const fallback = defaultMode();
    if (shared.view !== "pane" || !shared.current) return fallback;
    return isShell() ? (shellMode || (fallback === "chat" ? "screen" : fallback)) : paneMode(shared.current);
  };
  function applyMode() {
    const m = curMode();
    (0, shared.$)("#viewer").dataset.mode = m;
    (0, shared.$)("#detail").classList.toggle("chat-mode", m === "chat");
    (0, shared.$)("#detail").classList.toggle("shell", isShell());
    if (m === "chat") hideJump();
    typeof shared.delegated !== "undefined" && shared.delegated.pane();
    (0, shared.$$)("#mode-seg button").forEach((b) => {
      b.classList.toggle("on", b.dataset.mode === m);
      if (b.dataset.mode === "chat") b.hidden = isShell();
    });
  }
  function setMode(m) {
    if (shared.view !== "pane" || !shared.current) return;
    if (isShell()) shellMode = m; else rememberPaneMode(shared.current, m);
    applyMode();
    (0, shared.closeStream)(); (0, shared.resetChat)(); resetScreen(); (0, shared.openStream)();
  }
  (0, shared.$$)("#mode-seg button").forEach((b) => b.addEventListener("click", () => setMode(b.dataset.mode)));

  const screenNearBottom = () => {
    const el = (0, shared.$)("#screen");
    return el.scrollHeight - el.scrollTop - el.clientHeight < 40;
  };
  function hideJump() {
    const j = (0, shared.$)("#jump");
    if (j.hidden) return;
    const hadFocus = document.activeElement === j;
    j.hidden = true;
    if (hadFocus) (curMode() === "screen" ? (0, shared.$)("#screen") : (0, shared.$)("#log"))?.focus({ preventScroll: true });
  }
  function resetScreen() {
    prevScreenLines = null;
    sseScreenLines = null;
    lastSseSeq = lastScreenRevision = 0;
    pendingScreen = null;
    (0, shared.setTermLook)(null);
    screenFresh = true;
    screenKind = "";
    screenCursor = false;
    setScreenWheel(false);
    cancelScreenScrollTimers();
    screenCache.reset();
    size = { cols: 0, rows: 0 };
    const sb = (0, shared.$)("#screen-sb");
    if (sb) sb.hidden = true;
    hideJump();
    if (term) {
      term.reset();
      (0, shared.$)("#screen").scrollTop = 0;
      (0, shared.$)("#screen").scrollLeft = 0;
    }
  }

  let termScript;
  function loadTermScript() {
    if (!termScript) {
      termScript = new Promise((resolve, reject) => {
        const script = document.createElement("script");
        script.src = "vendor/xterm.js";
        const failed = () => {
          script.remove();
          reject(new Error(globalThis.DuomuI18n?.t("pane.termLoadFailed") ?? "终端组件加载失败"));
        };
        script.onload = () => window.Terminal ? resolve() : failed();
        script.onerror = failed;
        document.head.append(script);
      }).catch((err) => {
        termScript = null;
        throw err;
      });
    }
    return termScript;
  }
  function handleQueueShortcut(e) {
    if (e.type !== "keydown" || e.isComposing || e.shiftKey || e.metaKey || curMode() !== "screen") return true;
    const ctrlEnter = e.ctrlKey && !e.altKey && e.key === "Enter";
    // Option+M can be reported as µ on macOS. Use the physical key there.
    const agyAltM = e.altKey && !e.ctrlKey && (e.code === "KeyM" || e.key.toLowerCase() === "m") &&
      (0, shared.isAgyKind)((0, shared.find)(shared.current)?.kind);
    if (!(ctrlEnter || agyAltM) || !(0, shared.sendQueued)()) return true;
    e.preventDefault();
    return false;
  }
  function ensureTerm() {
    if (term || !window.Terminal) return;
    const css = getComputedStyle(document.documentElement);
    term = new Terminal({
      cols: 120, rows: 40, fontFamily: css.getPropertyValue("--mono"), fontSize: 13, lineHeight: 1.15,
      // The pane's cursor (marked in the frame): blinking while you type
      // into it, an outline otherwise.
      cursorBlink: true, cursorStyle: "block", cursorInactiveStyle: "outline",
      scrollback: 0, allowTransparency: true, theme: (0, shared.termTheme)(),
    });
    // Native #screen handles 2D scrolling: never translate wheel into Up/Down
    // arrow keys (\x1b[A/\x1b[B) or let xterm cancel horizontal touch pans.
    term.attachCustomWheelEventHandler(() => false);
    (0, shared.$)("#screen").addEventListener("touchmove", (e) => e.stopPropagation(), { capture: true, passive: true });
    (0, shared.forwardScroll)();
    term.open((0, shared.$)("#screen"));
    term.attachCustomKeyEventHandler(handleQueueShortcut);
    term.onData((d) => { (0, shared.noteScreenActivity)(); (0, shared.typeIntoPane)(d); });
    term.onSelectionChange(() => {
      if (!term.hasSelection() && pendingScreen && curMode() === "screen") {
        const p = pendingScreen;
        pendingScreen = null;
        (0, shared.paintScreenFrame)(p);
      }
    });
    // The terminal is the input: tap or click it and type. (A drag that
    // selected text, or scrolled the screen sideways, isn't a tap.)
    (0, shared.$)("#screen").addEventListener("click", () => { if (!term.hasSelection()) term.focus(); });
    for (const ev of ["pointerdown", "touchstart", "wheel", "keydown"]) {
      (0, shared.$)("#screen").addEventListener(ev, shared.noteScreenActivity, { passive: true });
    }
    term.textarea?.setAttribute("enterkeyhint", "enter");
    term.textarea?.addEventListener("focus", () => { (0, shared.$)("#viewer").classList.add("typing"); (0, shared.noteScreenActivity)(); });
    term.textarea?.addEventListener("blur", () => (0, shared.$)("#viewer").classList.remove("typing"));
    addEventListener("collie:theme", () => {
      term.options.theme = (0, shared.termTheme)();
      term.options.fontFamily = getComputedStyle(document.documentElement).getPropertyValue("--mono");
      (0, shared.fitTerm)();
      (0, shared.scheduleScreenResize)();
    });
    if (typeof ResizeObserver !== "undefined") {
      new ResizeObserver(() => {
        if (curMode() === "screen") { (0, shared.fitTerm)(); (0, shared.scheduleScreenResize)(); }
      }).observe((0, shared.$)("#screen"));
    }
    document.fonts?.ready?.then(() => {
      if (curMode() === "screen") { (0, shared.fitTerm)(); (0, shared.scheduleScreenResize)(); }
    });
  }
});
