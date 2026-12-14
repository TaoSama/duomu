/* Generic "Switch Agent" handover for herdr panes (managed workers included),
   external sessions and history details. It reuses the shared #router-picker
   sheet opened by app-menus.js and only owns source resolution plus the
   interrupt-confirm / submit state machine. */
collieApp.register(function* (shared) {
  "use strict";
  yield {
    get handoverSourceForPane() { return handoverSourceForPane; },
    get handoverSourceForExternal() { return handoverSourceForExternal; },
    get handoverSourceForHistory() { return handoverSourceForHistory; },
    get isHandoverRunning() { return isHandoverRunning; },
    get buildHandoverBody() { return buildHandoverBody; },
    get interruptRequiredError() { return interruptRequiredError; },
    get sourceChangedError() { return sourceChangedError; },
    get submitHandoverPicker() { return submitHandoverPicker; },
    get syncPaneHandoverEntry() { return syncPaneHandoverEntry; },
    get resolveHandoverSource() { return resolveHandoverSource; },
  };

  const tx = (key, params, fallback) => globalThis.CollieI18n?.t(key, params) ?? fallback;
  // A turn is live and interruptible in these states; the backend is the
  // authority and answers 409 interrupt_required when our snapshot is stale.
  // compacting is a running turn everywhere else in the UI too.
  const RUNNING_STATUSES = new Set(["working", "compacting", "blocked", "waiting", "starting"]);

  function isHandoverRunning(status) {
    return RUNNING_STATUSES.has(String(status || "").toLowerCase());
  }

  function normalizeKind(kind) {
    const short = typeof shared.shortKind === "function" ? shared.shortKind(kind || "") : (kind || "");
    return typeof shared.aliasKind === "function" ? shared.aliasKind(short) : short;
  }

  function firstModel(pane, worker) {
    const run = pane?.run || worker?.run || [];
    return pane?.launch_model || pane?.model || run[0] || worker?.launch_model || "";
  }
  function firstEffort(pane, worker) {
    const run = pane?.run || worker?.run || [];
    return pane?.launch_effort || pane?.effort || run[1] || worker?.launch_effort || "";
  }

  // A pane (ordinary herdr agent or a Collie-managed worker pane). Plain
  // shells and the Collie Router itself are excluded: the Router keeps its
  // dedicated switch flow in the Collie header.
  function handoverSourceForPane(id) {
    if (!id) return null;
    const pane = typeof shared.find === "function" ? shared.find(id) : null;
    const worker = typeof shared.workerAtPane === "function" ? shared.workerAtPane(id, pane) : null;
    if (!pane && !worker) return null;
    const v = pane || worker;
    if (!pane?.is_agent && !worker) return null;
    if (typeof shared.isLocalRouter === "function" && shared.isLocalRouter(v)) return null;
    return {
      source_type: "pane",
      source_id: id,
      kind: normalizeKind(v.kind || worker?.kind),
      machine: v.machine || (typeof shared.paneMachine === "function" ? shared.paneMachine(id) : "") || "",
      alias: v.alias || worker?.alias || "",
      model: firstModel(pane, worker),
      effort: firstEffort(pane, worker),
      cwd: v.cwd || "",
      running: isHandoverRunning(pane?.status) || isHandoverRunning(worker?.status),
    };
  }

  function handoverSourceForExternal(id) {
    if (!id) return null;
    const e = (shared.ext || []).find((row) => row.id === id);
    if (!e) return null;
    return {
      source_type: "external",
      source_id: id,
      kind: normalizeKind(e.kind),
      machine: e.machine || "",
      alias: e.alias || "",
      model: e.model || "",
      effort: e.effort || "",
      cwd: e.cwd || "",
      running: isHandoverRunning(e.status) || (e.can_stop && e.send_via === "headless"),
    };
  }

  function handoverSourceForHistory(hid) {
    if (!hid) return null;
    const h = typeof shared.historyEntry === "function" ? shared.historyEntry(hid) : null;
    if (!h) return null;
    return {
      source_type: "history",
      source_id: hid,
      kind: normalizeKind(h.kind),
      machine: h.machine || "",
      alias: h.alias || "",
      model: h.model || "",
      effort: h.effort || "",
      cwd: h.cwd || "",
      // History is read-only and already ended; never interrupts.
      running: false,
    };
  }

  function resolveHandoverSource(kind) {
    if (kind === "pane") return handoverSourceForPane(shared.current);
    const cur = shared.extCur || "";
    if (cur.startsWith("h:")) return handoverSourceForHistory(cur.slice(2));
    return handoverSourceForExternal(cur);
  }

  // Wire contract of POST /api/handover/switch. The internal descriptor keeps
  // source_type; the wire field is source_kind / target_*.
  function buildHandoverBody(source, selection, note, interruptConfirmed) {
    // An empty target machine is an explicit choice of the hub's own computer
    // (the picker's "" option), not "inherit the source machine". Only an
    // absent selection falls back to the source.
    const targetMachine = selection.machine ?? source.machine ?? "";
    return {
      source_kind: source.source_type,
      source_id: source.source_id,
      source_machine: source.machine || "",
      target_kind: selection.kind || source.kind || "",
      target_machine: targetMachine,
      alias: selection.alias || "",
      model: selection.model || "",
      effort: selection.effort || "",
      note: String(note || "").trim(),
      interrupt_confirmed: !!interruptConfirmed,
    };
  }

  // shared.api maps a backend error_code onto err.code (see app-hubs.js); keep
  // the raw field too so a direct throw/fake is recognized in tests.
  const conflictError = (err, code) => !!err && err.status === 409 && (err.code === code || err.error_code === code);
  const sourceChangedError = (err) => conflictError(err, "source_changed");
  const interruptRequiredError = (err) => conflictError(err, "interrupt_required");

  async function confirmInterrupt() {
    const ok = await shared.ask({
      title: tx("handover.confirmTitle", null, "中断当前轮次并切换？"),
      text: tx("handover.confirmText", null, "原会话正在运行。切换会中断当前这轮，随后关闭原会话并启动新 Agent。旧对话仍可翻看。"),
      ok: tx("handover.confirmOk", null, "中断并切换"),
      warn: true,
    });
    return ok === true;
  }

  // The submit state machine. host bridges the shared sheet:
  // { form, selection, source, errorEl, setBusy, close, reopen }.
  // Returns { ok, cancelled } so callers/tests can follow the outcome.
  async function submitHandoverPicker(host) {
    const { form, selection, source, errorEl } = host;
    const noteEl = form?.elements?.handover_note;
    const note = noteEl ? noteEl.value : "";
    const showError = (message) => {
      if (errorEl) { errorEl.textContent = message; errorEl.hidden = false; }
    };
    const fail = (err) => {
      host.reopen?.();
      // The session moved on since the preview: offer a refresh in place.
      if (sourceChangedError(err)) form?._handoverPreview?.markStale();
      showError(err?.message || String(err));
      host.setBusy?.(false);
      return { ok: false, error: err };
    };
    if (!source?.source_id) {
      showError(tx("handover.sourceMissing", null, "找不到这个会话，请刷新列表后重试"));
      host.setBusy?.(false);
      return { ok: false, error: new Error("missing source") };
    }
    // The kept goal and turns from the preview; checked again here because the
    // button state can lag a programmatic change.
    const preview = form?._handoverPreview;
    const picked = preview ? preview.selection() : null;
    if (preview && (!picked || !preview.canSubmit())) {
      showError(picked ? tx("handover.previewNothing", null, "请至少保留首轮目标、一轮对话或补充说明")
        : tx("handover.previewWait", null, "请等交接内容读取完成后再交接"));
      host.setBusy?.(false);
      return { cancelled: true };
    }
    const body = (confirmed) => ({ ...buildHandoverBody(source, selection, note, confirmed), ...(picked ? { selection: picked } : {}) });

    // Frontend already knows the source is busy: confirm before any request.
    let confirmed = false;
    if (source.running) {
      host.close?.();
      if (!(await confirmInterrupt())) {
        host.reopen?.();
        return { cancelled: true };
      }
      confirmed = true;
    }

    host.setBusy?.(true);
    let result;
    try {
      result = await shared.api("/api/handover/switch", {
        body: body(confirmed),
      });
    } catch (err) {
      // Stale running state: the 409 carries no side effect, so ask once and
      // retry with interrupt_confirmed. A request that already carried the
      // confirmation and still 409s is surfaced, never re-prompted in a loop.
      if (!interruptRequiredError(err) || confirmed) {
        return fail(err);
      }
      host.setBusy?.(false);
      host.close?.();
      if (!(await confirmInterrupt())) {
        host.reopen?.();
        return { cancelled: true };
      }
      confirmed = true;
      host.setBusy?.(true);
      try {
        result = await shared.api("/api/handover/switch", {
          body: body(true),
        });
      } catch (err2) {
        return fail(err2);
      }
    }

    host.close?.();
    const paneId = result?.pane_id || "";
    const warning = String(result?.warning || "");
    if (warning) (0, shared.toast)(warning, "attn");
    else (0, shared.toast)(tx("handover.done", null, "已交接，正在新 Agent 中继续"));
    if (paneId) {
      location.hash = "#/p/" + encodeURIComponent(paneId);
    } else if (!warning) {
      (0, shared.toast)(tx("handover.navigateFailed", null, "交接已提交，但打开新会话失败，请从列表进入"), "attn");
    }
    return { ok: true, result };
  }

  // The pane ··· item only exists for non-shell agent panes; renderHead runs
  // whenever the pane data is (re)drawn, so keep its visibility in sync.
  function syncPaneHandoverEntry() {
    const btn = document.querySelector?.('[data-handover-open="pane"]');
    if (!btn) return;
    const source = handoverSourceForPane(shared.current);
    btn.hidden = !source;
  }

  document.addEventListener("click", (e) => {
    const btn = e.target.closest?.("[data-handover-open]");
    if (!btn) return;
    const source = resolveHandoverSource(btn.dataset.handoverOpen);
    if (!source) {
      (0, shared.toast)(tx("handover.sourceMissing", null, "找不到这个会话，请刷新列表后重试"), "attn");
      return;
    }
    (0, shared.openHandoverPicker)(source, btn).catch((err) => (0, shared.toast)(err.message, "attn"));
  });
});
