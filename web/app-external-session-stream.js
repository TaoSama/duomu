duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get extSoonN() { return extSoonN; }, set extSoonN(value) { extSoonN = value; },
    get extWorking() { return extWorking; },
    get renderExtHead() { return renderExtHead; },
    get closeExt() { return closeExt; },
  };

  let extSoonT = null, extSoonN = 0;
  function extSoon() {
    if (extSoonT || extSoonN >= 15) return;
    extSoonN++;
    extSoonT = setTimeout(() => { extSoonT = null; if (shared.view === "ext") (0, shared.loadExternal)(); }, 1500);
  }
  function extWorking(gone, { redraw = true } = {}) {
    const box = (0, shared.$)("#x-working");
    const th = (0, shared.$)("#x-thread");
    const exited = !!gone || !!th?._extGone;
    const e = !exited && !shared.extCur?.startsWith("h:") && shared.ext.find((x) => x.id === shared.extCur);
    const st = exited ? "gone" : (e && e.live ? e.status : "");
    const prevSt = th?._extStatus || "";
    if (th) {
      if (gone) th._extGone = true;
      th._extStatus = st;
    }
    if (redraw && th && st !== prevSt && th._renderedMsgs) th._redraw?.();
    const text = {
      working: e && e.send_via === "headless" ? (globalThis.DuomuI18n?.t("ext.workingHeadless") ?? "正在原地运行…") : (globalThis.DuomuI18n?.t("ext.workingIn", { app: (e && e.app ? (globalThis.DuomuI18n?.localizeServerText?.(e.app) ?? e.app) : "") || (globalThis.DuomuI18n?.t("ext.workingThere") ?? "那边") }) ?? `${e && e.app || "那边"}里还在跑…`),
      blocked: globalThis.DuomuI18n?.t("ext.workingBlocked") ?? "在等你在电脑上确认",
    }[st] || "";
    const prev = box.hidden ? "" : box.textContent;
    if (!text) { box.hidden = true; th?.classList.remove("has-working"); return; }
    if (text === prev) return;
    const was = (0, shared.nearBottom)(th);
    box.className = "working-row " + st;
    box.innerHTML = `<span class="dot ${st}"></span>${(0, shared.esc)(text)}`;
    box.hidden = false;
    th.classList.add("has-working");
    (0, shared.stick)(th, was);
  }
  function extSendHint(e) {
    if (e.send_via === "headless") return globalThis.DuomuI18n?.t("ext.hintHeadless") ?? "原地继续此会话（不迁入 herdr）";
    if (e.send_via === "queue-cli") return globalThis.DuomuI18n?.t("ext.hintCodexBg") ?? "经 Codex 后台送达";
    if (e.kind === "agy") return globalThis.DuomuI18n?.t("ext.hintAgy") ?? "经 Antigravity 送达";
    if (e.app === "Codex 桌面版") return globalThis.DuomuI18n?.t("ext.hintCodexApp") ?? "经 Codex App 送达";
    if (e.kind === "codex") return globalThis.DuomuI18n?.t("ext.hintCodexBg") ?? "经 Codex 后台送达";
    return globalThis.DuomuI18n?.t("ext.hintInbox") ?? "经会话收件箱送达";
  }
  const extEffort = new Map(); // ext id -> chosen per-turn thinking effort ("" = keep current)
  let extChipKey = "", extChipSeq = 0;
  async function renderExtChips(e) {
    const box = (0, shared.$)("#x-chips"), mSel = (0, shared.$)("#x-model"), eSel = (0, shared.$)("#x-effort");
    const show = !!(e && e.can_send && (e.surface === "cli" || e.kind === "codex" || e.send_via === "headless"));
    if (!show) {
      extChipKey = "";
      box.hidden = mSel.hidden = eSel.hidden = true;
      return;
    }
    const picked = extEffort.get(e.id) || "";
    const key = [e.id, e.kind, e.machine || "", e.model || "", e.effort || "", e.send_via || "", e.live ? 1 : 0, e.status || "", picked, shared.modelGen, globalThis.DuomuI18n?.getLang?.() || "zh"].join("|");
    if (extChipKey === key) return;
    extChipKey = key;
    const seq = ++extChipSeq;
    const info = e.hub ? {} : await (0, shared.modelsFor)(e.kind, e.machine || "");
    if (seq !== extChipSeq) return;
    const model = e.model || info.default || "";
    const option = (0, shared.modelOption)(info, model);
    const curEffort = (0, shared.observedEffortOf)(e.effort);
    const effs = (0, shared.effortsOf)(info, option);
    mSel.hidden = !model;
    if (model) {
      mSel.innerHTML = `<span class="pv"><span class="pt">${(0, shared.esc)((0, shared.modelName)(model))}</span></span>`;
      mSel.title = globalThis.DuomuI18n?.t("ext.modelReadOnly") ?? "外部 CLI 会话不支持修改模型";
    }
    const fixed = e.kind === "claude" && e.send_via !== "headless"
      ? (globalThis.DuomuI18n?.t("ext.effortFixedClaude") ?? "这个 Claude 活会话仅通过收件箱接入，请在它的终端切换思考强度")
      : e.kind === "agy" && e.send_via !== "headless"
      ? (globalThis.DuomuI18n?.t("ext.effortFixedAgy") ?? "Antigravity 桌面版不支持从这里改思考强度")
      : e.kind === "codex" && e.live && e.status === "working"
      ? (globalThis.DuomuI18n?.t("ext.effortFixedCodexBusy") ?? "正在运行中，等这轮停下来再改思考强度")
      : !effs.length ? (globalThis.DuomuI18n?.t("ext.effortFixedUnsupported") ?? "当前模型不支持调整思考强度") : "";
    const keepTxt = globalThis.DuomuI18n?.t("ext.effortKeep") ?? "保持当前";
    const defTxt = globalThis.DuomuI18n?.t("mach.default") ?? "默认";
    const effOpt = (lv, short, sub = "") => `<option value="${(0, shared.esc)(lv)}" data-short="${(0, shared.esc)(short)}"${sub ? ` data-sub="${(0, shared.esc)(sub)}"` : ""}>${(0, shared.esc)(lv ? (shared.EFFORT_LABEL[lv] || lv) : (globalThis.DuomuI18n?.t("launch.defaultWith", { v: shared.EFFORT_LABEL[curEffort] || curEffort || keepTxt }) ?? `默认（${shared.EFFORT_LABEL[curEffort] || curEffort || keepTxt}）`))}</option>`;
    eSel.innerHTML = effOpt("", shared.EFFORT_LABEL[curEffort] || curEffort || defTxt, e.effort ? (globalThis.DuomuI18n?.t("ext.effortSessionCur") ?? "会话当前") : (globalThis.DuomuI18n?.t("ext.effortAgentDef") ?? "agent 默认"))
      + effs.map((lv) => effOpt(lv, shared.EFFORT_LABEL[lv] || lv, lv)).join("");
    eSel.hidden = !effs.length && !fixed;
    eSel.disabled = !!fixed;
    eSel.value = !fixed && effs.includes(picked) ? picked : "";
    eSel.title = fixed || (globalThis.DuomuI18n?.t("ext.effortPerTurn") ?? "调整思考强度（只作用于本次发送，不改全局默认）");
    (0, shared.syncPick)(eSel);
    eSel._pick?.classList.toggle("changed", !fixed && !!eSel.value);
    box.hidden = mSel.hidden && eSel.hidden;
  }
  (0, shared.$)("#x-effort").addEventListener("change", (ev) => {
    if (!shared.extCur) return;
    const v = ev.target.value;
    if (v) extEffort.set(shared.extCur, v); else extEffort.delete(shared.extCur);
    ev.target._pick?.classList.toggle("changed", !!v);
  });
  function renderExtHead(gone, disconnected = false) {
    typeof shared.syncPromptButtons === "function" && shared.syncPromptButtons();
    (0, shared.$)("#x-composer")._selectDraft();
    extWorking(gone);
    if (typeof shared.delegated !== "undefined" && !disconnected) {
      shared.delegated.external(shared.ext.find((x) => x.id === shared.extCur), gone);
    }
    if (shared.extCur?.startsWith("h:")) {
      (0, shared.$)("#x-stop").hidden = true;
      // History transcripts are read-only; never keep a writable composer left
      // over from a previously opened live external session.
      (0, shared.$)("#x-composer").hidden = true;
      renderExtChips(null);
      return (0, shared.renderHistHead)(shared.extCur.slice(2));
    }
    (0, shared.$)("#x-tag").textContent = globalThis.DuomuI18n?.t("ext.readOnly") ?? "只读";
    (0, shared.$)("#x-forget").hidden = true;
    (0, shared.$)("#x-stop").hidden = true;
    (0, shared.$)("#x-stop").disabled = false;
    (0, shared.$)("#x-stop").textContent = globalThis.DuomuI18n?.t("ext.stop") ?? "停止";
    (0, shared.$)("#x-takeover").textContent = globalThis.DuomuI18n?.t("ext.takeover") ?? "在 herdr 里接管";
    (0, shared.$)("#x-takeover").className = "btn primary small";
    (0, shared.$)("#x-composer").hidden = true;
    (0, shared.$)("#x-input").placeholder = globalThis.DuomuI18n?.t("ext.inputPlaceholder") ?? "发消息给它，它会在原来的窗口里接着做…";
    const e = shared.ext.find((x) => x.id === shared.extCur);
    if (!e) {
      renderExtChips(null);
      (0, shared.renderSessionCwd)("x-cwd", "");
      (0, shared.$)("#x-status").textContent = gone ? (globalThis.DuomuI18n?.t("ext.exited") ?? "已退出") : (globalThis.DuomuI18n?.t("ext.connecting") ?? "正在连接那台电脑…");
      (0, shared.$)("#x-status").className = "status " + (gone ? "ended" : "unknown");
      (0, shared.$)("#x-takeover").disabled = true;
      if (!gone) extSoon();
      return;
    }
    const app = (e.app ? (globalThis.DuomuI18n?.localizeServerText?.(e.app) ?? e.app) : "") || (globalThis.DuomuI18n?.t("ext.otherTerm") ?? "另一个终端");
    (0, shared.$)("#x-name").textContent = (0, shared.extName)(e);
    (0, shared.$)("#x-kind").textContent = shared.KIND_LABEL[e.kind] || e.kind;
    (0, shared.$)("#x-status").textContent = gone ? (globalThis.DuomuI18n?.t("ext.exited") ?? "已退出") : (globalThis.DuomuI18n?.t("ext.runningIn", { app }) ?? `正在运行 · ${app}`);
    (0, shared.$)("#x-status").className = "status " + (gone ? "ended" : "unknown");
    (0, shared.renderSessionCwd)("x-cwd", (e.machine ? (0, shared.machineName)(e.machine) + " · " : "") + (0, shared.tilde)(e.cwd), e.cwd);
    const inPlace = e.send_via === "headless" || e.send_via === "queue-cli";
    if (!e.live && !gone) {
      // A resting desktop or CLI conversation that is not running right now.
      (0, shared.$)("#x-tag").textContent = e.can_send ? (globalThis.DuomuI18n?.t("ext.chatReady") ?? "可对话") : (globalThis.DuomuI18n?.t("ext.readOnly") ?? "只读");
      (0, shared.$)("#x-status").textContent = globalThis.DuomuI18n?.t("ext.lastActive", { ago: (0, shared.ago)(e.updated || e.started), app }) ?? `上次活动 ${(0, shared.ago)(e.updated || e.started)} · ${app}`;
      (0, shared.$)("#x-status").className = "status ended";
      (0, shared.$)("#x-takeover").hidden = !e.can_take_over;
      (0, shared.$)("#x-takeover").disabled = false;
      (0, shared.$)("#x-takeover").textContent = globalThis.DuomuI18n?.t("ext.continueHerdr") ?? "在 herdr 里继续";
      (0, shared.$)("#x-takeover").className = e.can_send ? "btn small" : "btn primary small";
      (0, shared.$)("#x-composer").hidden = !e.can_send;
      renderExtChips(e.can_send ? e : null);
      if (e.can_send) {
        (0, shared.$)("#x-input")._slashPrefetch?.();
        (0, shared.$)("#x-input").placeholder = inPlace ? (globalThis.DuomuI18n?.t("ext.inputInPlace") ?? "发消息原地继续这个会话，不迁入 herdr…") : (globalThis.DuomuI18n?.t("ext.inputPlaceholder") ?? "发消息给它，它会在原来的窗口里接着做…");
        (0, shared.$)("#x-hint").textContent = extSendHint(e);
      }
      (0, shared.$)("#x-note").textContent = e.can_send ? ""
        : (e.read_only || "") + (e.can_take_over ? (globalThis.DuomuI18n?.t("ext.noteCanContinue") ?? "。也可以在 herdr 里用同一个会话继续，之后就能在这里对话。") : "");
      return;
    }
    (0, shared.$)("#x-takeover").hidden = !e.can_take_over;
    (0, shared.$)("#x-stop").hidden = gone || !e.can_stop;
    const via = e.alias ? (globalThis.DuomuI18n?.t("ext.viaAlias", { alias: e.alias }) ?? `用 alias ${e.alias} `) : "";
    (0, shared.$)("#x-note").textContent = gone ? (globalThis.DuomuI18n?.t("ext.noteGone") ?? "这个进程已经退出了。")
      : !e.can_take_over ? (globalThis.DuomuI18n?.t("ext.noteCantTakeover", { app }) ?? `它跑在 ${app} 里，无法确认这个进程对应的会话，只能查看。`)
      : (globalThis.DuomuI18n?.t("ext.noteTakeover", { app, via }) ?? `它跑在 ${app} 里，Duomu 只能看，不能往里面打字。接管会先结束那边的进程（相当于按 Ctrl-C），再在 herdr 里${via}接着同一个会话继续，之后就能在这里和它对话。`);
    (0, shared.$)("#x-takeover").disabled = !!gone || !e.can_take_over;
    if (e.status && !gone) {
      const liveStMap = {
        working: globalThis.DuomuI18n?.t("ext.liveStatus.working") ?? "正在跑",
        waiting: globalThis.DuomuI18n?.t("ext.liveStatus.waiting") ?? "在等后台任务",
        idle: globalThis.DuomuI18n?.t("ext.liveStatus.idle") ?? "空闲，等你发话",
        blocked: globalThis.DuomuI18n?.t("ext.liveStatus.blocked") ?? "等电脑那边确认",
      };
      (0, shared.$)("#x-status").textContent = `${liveStMap[e.status] || (globalThis.DuomuI18n?.t("side.running") ?? "正在运行")} · ${app}`;
      (0, shared.$)("#x-status").className = "status " + e.status;
    }
    if (e.can_send && !gone) {
      // It takes messages where it runs: no need to take it over.
      (0, shared.$)("#x-tag").textContent = globalThis.DuomuI18n?.t("ext.chatReady") ?? "可对话";
      (0, shared.$)("#x-composer").hidden = false;
      renderExtChips(e);
      (0, shared.$)("#x-input")._slashPrefetch?.();
      (0, shared.$)("#x-input").placeholder = e.send_via === "headless" ? (globalThis.DuomuI18n?.t("ext.inputQueued") ?? "发消息排队继续这个会话…") : (globalThis.DuomuI18n?.t("ext.inputPlaceholder") ?? "发消息给它，它会在原来的窗口里接着做…");
      (0, shared.$)("#x-takeover").className = "btn small";
      (0, shared.$)("#x-hint").textContent = extSendHint(e);
      (0, shared.$)("#x-note").textContent = "";
    } else {
      renderExtChips(null);
      if (!gone && e.read_only && e.session) {
        (0, shared.$)("#x-note").textContent = e.read_only + (e.can_take_over ? (globalThis.DuomuI18n?.t("ext.noteTakeoverShort") ?? "。接管会先结束那边的进程（相当于按 Ctrl-C），再在 herdr 里接着同一个会话继续。") : "");
      }
    }
  }
  (0, shared.bindComposer)((0, shared.$)("#x-composer"), (0, shared.$)("#x-input"), async (draft, ready, owner, _files, _pastes, _raw, includeReply = true) => {
    const e = shared.ext.find((x) => x.id === shared.extCur);
    if (!e) throw new Error(globalThis.DuomuI18n?.t("ext.sessionEndedErr") ?? "这个会话已经结束了");
    typeof shared.promptExternalEvent === "function" && shared.promptExternalEvent("send");
    const eSel = (0, shared.$)("#x-effort");
    const effort = eSel && !eSel.hidden && !eSel.disabled ? eSel.value : "";
    const re = includeReply ? owner?.reply : null;
    if (re) { owner.reply = null; (0, shared.drawExtReply)(owner); }
    const shown = re ? (0, shared.withQuotePrefix)(draft, re) : draft;
    const sendReady = re ? Promise.resolve(ready).then((t) => (0, shared.withQuotePrefix)(t, re)) : ready;
    try {
      await (0, shared.trackSend)("x:" + e.id, shown, sendReady, async (text) => {
        const body = effort ? { text, effort } : { text };
        const r = await (0, shared.api)(`/api/external/${encodeURIComponent(e.id)}/send`, { body });
        if (r.note) (0, shared.toast)(r.note, "attn");
        (0, shared.loadExternal)();
      });
    } catch (err) {
      if (re) {
        owner.reply ||= re;
        if ((0, shared.$)("#x-composer")._selectDraft?.() === owner) (0, shared.drawExtReply)(owner);
      }
      throw err;
    }
  }, () => { // files go to the computer it runs on (through its hub, if another)
    const e = shared.ext.find((x) => x.id === shared.extCur);
    return (0, shared.extDraftMachine)(e, shared.extCur);
  }, null, () => {
    const e = shared.ext.find((x) => x.id === shared.extCur);
    return e ? (0, shared.slashCtx)((0, shared.extDraftMachine)(e), e.kind, e.cwd, false) : null;
  }, () => shared.extCur, (d) => (0, shared.drawExtReply)(d));
  function closeExt() {
    shared.extStream?.close(); shared.extStream = null;
    (0, shared.resetEarlier)((0, shared.$)("#x-thread"), null);
    (0, shared.resetTailView)();
  }
  (0, shared.$)(".side-scroll").addEventListener("click", (ev) => {
    const v = ev.target.closest("[data-view]"), k = ev.target.closest("[data-kind]");
    const det = ev.target.closest("summary")?.parentElement, fold = det?.dataset.fold;
    if (v) { shared.sideView = v.dataset.view; shared.store.set("sideView", shared.sideView); }
    // A kind is on or off: tapping it again shows every kind.
    else if (k) { shared.sideKind = k.dataset.kind === shared.sideKind ? "" : k.dataset.kind; shared.store.set("sideKind", shared.sideKind); }
    else if (fold) {
      // Re-rendered on every update: the open state lives here, not in the
      // DOM; only what differs from the default is kept.
      ev.preventDefault();
      const folded = det.open;
      const group = fold.replace(/^status:/, "");
      const lifecyclePage = group === "stopped" || group === "archived";
      // A fold made while searching lasts only as long as the search; the
      // archive pages keep their saved fold, as they do while drawn.
      if (shared.sideQuery?.trim() && !lifecyclePage) shared.searchFold[fold] = folded;
      else {
        if (folded === (det.dataset.dflt === "1")) delete shared.sideFold[fold]; else shared.sideFold[fold] = folded;
        shared.store.set("sideFold", shared.sideFold);
      }
      if (!folded && lifecyclePage) (0, shared.loadLifecycle)(group);
      // A project holds the same rows open or folded.
      if (det.classList?.contains("proj")) {
        (0, shared.flipGroup)(det);
        shared.syncSideSelect();
        det.firstElementChild.focus({ preventScroll: true });
        return;
      }
    } else if (ev.target.closest("[data-archive-delete]")) {
      (0, shared.deleteArchivedSession)(null, ev.target.closest("[data-archive-delete]")).catch((err) => (0, shared.toast)(err.message, "attn"));
      return;
    } else if (ev.target.closest("[data-lifecycle-more]")) {
      ev.preventDefault();
      (0, shared.loadLifecycle)(ev.target.closest("[data-lifecycle-more]").dataset.lifecycleMore, true);
      return;
    } else if (ev.target.closest("[data-act=ext-more]")) {
      ev.preventDefault();
      const moreBtn = ev.target.closest("[data-act=ext-more]");
      const collapsing = !!shared.extAll;
      const moreFold = moreBtn.closest?.("[data-fold]")?.dataset?.fold || "";
      const oldBtnTop = typeof moreBtn.getBoundingClientRect === "function" ? moreBtn.getBoundingClientRect().top : NaN;
      shared.extAll = !shared.extAll; shared.store.set("extAll", shared.extAll);
      (0, shared.renderSessions)();
      if (moreFold && typeof CSS !== "undefined" && CSS.escape) {
        const box = (0, shared.$)("#side-groups");
        const scroller = globalThis.duomuListFold?.findScroller(box);
        const sel = `[data-fold="${CSS.escape(moreFold)}"] [data-act="ext-more"]`;
        if (collapsing && scroller) {
          globalThis.duomuListFold.alignCollapsedToggle(scroller, sel, oldBtnTop, { focus: true });
        } else {
          box?.querySelector?.(sel)?.focus?.({ preventScroll: true });
        }
      }
      return;
    } else return;
    if (v || k) (0, shared.loadVisibleLifecycle)();
    (0, shared.renderSessions)();
    if (fold && typeof CSS !== "undefined" && CSS.escape) {
      (0, shared.$)(`[data-fold="${CSS.escape(fold)}"] > summary`)?.focus?.({ preventScroll: true });
    }
  });
});
