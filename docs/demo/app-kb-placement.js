collieApp.register(function* (shared) {
  "use strict";
  yield {
    get kbUnavailable() { return kbUnavailable; },
    get kbTabAvailable() { return kbTabAvailable; },
    get applyKB() { return applyKB; },
    get renderKBUnavailable() { return renderKBUnavailable; },
    get kbPlacementHTML() { return kbPlacementHTML; },
    get bindKBPlacement() { return bindKBPlacement; },
  };

  const { esc } = shared;
  const tt = (key, fallback, vars) => globalThis.CollieI18n?.t(key, vars, fallback) ?? fallback;

  function kbUnavailable(status = shared.kbHelpers.kbStatus()) {
    return status === "offline" || status === "moving";
  }

  function kbTabAvailable() {
    return shared.kbOn() || kbUnavailable();
  }

  function renderKBUnavailable(body) {
    const { kbStatus, statusMeta } = shared.kbHelpers;
    body.innerHTML = `<div class="kb-empty" role="status">
      <p>${esc(statusMeta(kbStatus()).text)}</p>
      <button type="button" class="btn small" data-kb-unavailable-settings>${esc(tt("kb.expSettings", "设置"))}</button>
    </div>`;
    body.querySelector("[data-kb-unavailable-settings]")?.addEventListener("click", () => shared.openKBSettings?.("library"));
  }

  // Fall back to the inbox if the feature is switched off while the library
  // or map is open. A placement outage keeps the tab and clears its data. The
  // settings sub-page stays mounted with the engine off; there a frame flip
  // only patches the highlight/banner, never rebuilds the rules draft. Frame
  // status changes (starting → on, on → stopping …) also drive repaints so
  // controls cannot stay stuck in a waiting state.
  let lastFrameOn = shared.kbOn();
  let lastFrameStatus = shared.kbHelpers.kbStatus();
  let lastFrameRev = shared.sup?.kb_rev;
  function dropArchiveCaches(state) {
    state.entries = [];
    state.entriesLoaded = false;
    state.detail = new Map();
    state.trash = [];
    state.search = { seq: state.search.seq + 1, results: null, loading: false };
    state.map.topics = state.map.snapshot = null;
    shared.clearKBDetail?.();
    shared.kbHelpers.closeSheet();
  }

  function applyKB() {
    const state = shared.kbState;
    const on = shared.kbOn();
    const flipped = on !== lastFrameOn;
    lastFrameOn = on;
    const status = shared.kbHelpers.kbStatus();
    const wasUnavailable = kbUnavailable(lastFrameStatus);
    const statusChanged = status !== lastFrameStatus;
    lastFrameStatus = status;
    if (statusChanged && (kbUnavailable(status) || wasUnavailable)) {
      // Invalidate in-flight library/map requests even if the tab is hidden.
      shared.kbHelpers.invalidateRender();
      dropArchiveCaches(state);
    }
    const rev = shared.sup?.kb_rev;
    if (rev !== lastFrameRev) {
      lastFrameRev = rev;
      state.entriesLoaded = false;
      state.mapDirty = true;
      state.detail.clear();
    }
    const btn = shared.$("#auto-tab-kb");
    if (btn) btn.hidden = !kbTabAvailable();
    if (shared.autoTab !== "kb") {
      if (statusChanged) shared.refreshKBExperimentRow();
      return;
    }
    if (shared.hashWantsKBSettings()) {
      if ((flipped || statusChanged) && shared.view === "auto") void shared.refreshKBSettingsPage?.();
      return;
    }
    if (on || kbUnavailable(status)) {
      if ((statusChanged || flipped) && (wasUnavailable || kbUnavailable(status)) && shared.view === "auto") {
        void shared.openKB();
      }
      return;
    }
    shared.autoTab = "inbox";
    shared.store?.set("autoTab", "inbox");
    const body = shared.$("#auto-body");
    if (body) body.classList.remove("kb-full");
    if (shared.view === "auto") {
      location.hash = "#/auto";
      shared.openAuto?.();
    }
  }

  function showsEngineError(data) {
    return data?.status === "error" && data.placement?.target == null;
  }

  function kbPlacementHTML(data) {
    const engineError = showsEngineError(data);
    const engineMessage = engineError ? data.status_error || "" : "";
    const picker = window.collieExt.runtimeMachineSelect('id="kb-machine" disabled aria-describedby="kb-placement-desc"',
      "", tt("kb.runtimeMachine", "运行机器"));
    return `<div id="kb-placement">
      <div class="kb-set-status" id="kb-engine-error"${engineError ? "" : " hidden"}>
        <small class="kb-set-err" id="kb-engine-error-text"${engineMessage ? "" : " hidden"}>${esc(engineMessage)}</small>
        <button type="button" class="btn small" id="kb-retry">${esc(tt("kb.retry", "重试"))}</button>
      </div>
      <div class="kb-set-status">${picker}
        <button type="button" class="btn small primary" id="kb-machine-move" disabled>${esc(tt("kb.moveLibrary", "迁移知识库"))}</button>
      </div>
      <div id="kb-placement-desc" class="kb-set-row-desc">
        ${esc(tt("kb.placementDescription", "知识库在所选电脑上采集、整理和检索，档案也保存在这台电脑。换电脑会迁移档案，迁移期间知识库暂不可用。"))}
      </div>
      <div id="kb-placement-status" class="kb-set-row-desc" role="status" hidden></div>
    </div>`;
  }

  function bindKBPlacement(root, data) {
    const machine = root.querySelector("#kb-machine");
    const move = root.querySelector("#kb-machine-move");
    const status = root.querySelector("#kb-placement-status");
    const engineRow = root.querySelector("#kb-engine-error");
    const engineMessage = root.querySelector("#kb-engine-error-text");
    let draft, options, error = "", submitting = false;
    const current = () => data?.placement?.machine ?? data?.settings?.machine ?? "";
    const getPlacement = () => data?.placement || {};
    const machines = () => data?.machines || [];
    const name = (id) => id ? machines().find((entry) => entry.id === id)?.name || id : "hub";
    const selected = () => {
      const placement = getPlacement();
      if (placement.state === "moving") return placement.target ?? current();
      return draft ?? placement.target ?? placement.legacy_target ?? current();
    };
    const ready = (id) => machines().some((entry) => entry.id === id && (entry.online || entry.local));

    function refresh(next) {
      data = next;
      const placement = getPlacement();
      const chosen = selected();
      const engineError = showsEngineError(data);
      const moveError = placement.state === "error" && !engineError;
      const stays = chosen === current();
      const hasPendingMove = placement.target != null || Boolean(placement.legacy_target || (moveError && placement.error));
      const available = machines();
      const listed = available.some((entry) => entry.id === chosen);
      const html = window.collieExt.machineOptions(listed || !chosen ? available :
        [...available, { id: chosen, name: chosen, online: false }], chosen, false);
      if (options !== html) machine.innerHTML = options = html;
      machine.value = chosen;
      const blocked = submitting || placement.state === "moving" || placement.state === "offline";
      machine.disabled = blocked || !available.length;
      move.disabled = blocked || (stays ? !hasPendingMove : !ready(chosen));
      const action = stays && hasPendingMove
        ? moveError ? tt("kb.cancelLibraryMove", "取消迁移") : tt("kb.keepLibraryComputer", "保留当前电脑")
        : tt("kb.moveLibrary", "迁移知识库");
      if (move.textContent !== action) move.textContent = action;

      engineRow.hidden = !engineError;
      const engineText = engineError ? data.status_error || placement.error || "" : "";
      if (engineMessage.textContent !== engineText) engineMessage.textContent = engineText;
      engineMessage.hidden = !engineText;
      shared.enhance?.(machine);
      shared.syncPick?.(machine);
      if (machine._pick) {
        machine._pick.setAttribute("aria-label", tt("kb.runtimeMachineValue", "运行机器 {name}", { name: name(chosen) }));
        machine._pick.setAttribute("aria-describedby", "kb-placement-desc");
      }

      let text = error;
      if (!text && placement.state === "offline") {
        text = tt("kb.placementOffline", "知识库所在电脑离线");
      } else if (!text && placement.state === "moving") {
        text = tt("kb.placementMoving", "正在迁移到 {name}", { name: name(chosen) });
      } else if (!text && moveError) {
        text = placement.error || tt("kb.placementMoveFailed", "迁移失败，可重试");
      } else if (!text && chosen !== current()) {
        text = ready(chosen)
          ? tt("kb.placementCurrent", "当前运行在 {name}", { name: name(current()) })
          : tt("kb.placementTargetOffline", "等待目标电脑上线");
      }
      if (placement.source_gaps > 0) {
        const gap = tt("kb.placementSourceGaps", "有 {n} 条来源超过留存或积压上限，未能归档", { n: placement.source_gaps });
        text = text ? `${text} · ${gap}` : gap;
      }
      if (status.textContent !== text) status.textContent = text;
      status.hidden = !text;
      status.classList.toggle("kb-set-err", Boolean(error) || moveError);
    }

    machine.addEventListener("change", () => {
      draft = machine.value;
      error = "";
      refresh(data);
    });
    move.addEventListener("click", async () => {
      if (move.disabled) return;
      submitting = true;
      error = "";
      const target = selected();
      shared.busy?.(move);
      refresh(data);
      try {
        const result = await shared.kbAPI.moveLibrary(target);
        data = shared.acceptKBSettings(result);
        draft = undefined;
      } catch (err) {
        error = err.message;
        try {
          data = await shared.loadKBSettingsCard({ fresh: true });
        } catch {
          // Keep the explicit migration error visible until the next refresh.
          data = shared.kbState.settingsData || data;
        }
      } finally {
        submitting = false;
        if (root.isConnected) {
          shared.busy?.(move, false);
          refresh(data);
        }
      }
    });
    refresh(data);
    return refresh;
  }
});
