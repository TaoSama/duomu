duomuApp.register(function* (shared) {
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
  const tt = (key, fallback, vars) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback;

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
    body.querySelector("[data-kb-unavailable-settings]")?.addEventListener("click", () => shared.openKBSettings());
  }

  // Going offline keeps the tab visible, while switching off returns to inbox.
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
      if (statusChanged && shared.view === "auto" && shared.autoTab === "hooks") void shared.loadAuto?.();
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

  function kbPlacementHTML() {
    const picker = window.duomuExt.runtimeMachineSelect('id="kb-machine" disabled aria-describedby="kb-placement-desc"',
      "", tt("ext.runOn", "运行在"));
    return `<div id="kb-placement" class="set-row-group set-row-flush">
      <div class="set-row-head">
        <b class="set-row-head-title">${esc(tt("kb.runtimeMachine", "运行机器"))}</b>
        <div class="set-row-acts">
          <button type="button" class="btn small primary" id="kb-machine-move" disabled>${esc(tt("kb.moveLibrary", "迁移知识库"))}</button>
        </div>
      </div>
      <div class="set-row-meta">
        <div id="kb-placement-desc" class="kb-set-row-desc">
          ${esc(tt("kb.placementDescription", "知识库在所选电脑上采集、整理和检索，档案也保存在这台电脑。换电脑会迁移档案，迁移期间知识库暂不可用。"))}
        </div>
        <div id="kb-placement-status" class="kb-set-row-desc" role="status" hidden></div>
      </div>
      <div class="set-row-fields">
        ${picker}
      </div>
    </div>`;
  }

  const ownerIssues = new Map([
    ["status_unavailable", ["kb.ownerStatusUnavailable", "无法读取知识库任务状态，请检查运行电脑上的数据库"]],
    ["marker_missing", ["kb.ownerMarkerMissing", "未找到知识库运行目录或归属文件"]],
    ["marker_invalid", ["kb.ownerMarkerInvalid", "无法读取知识库归属文件"]],
    ["frozen", ["kb.ownerFrozen", "知识库已冻结，请核对迁移进度"]],
    ["catalog_missing", ["kb.ownerCatalogMissing", "知识库数据库缺失或为空"]],
    ["catalog_open", ["kb.ownerCatalogOpen", "无法打开知识库数据库，请检查存储和数据库版本"]],
    ["epoch_mismatch", ["kb.ownerEpochMismatch", "知识库归属文件与预期代次不符"]],
    ["recovery_conflict", ["kb.ownerBudgetConflict", "知识库恢复调用额度与运行电脑记录冲突，请核对恢复编号及已用次数"]],
  ]);

  function bindKBPlacement(root, data) {
    const machine = root.querySelector("#kb-machine");
    const move = root.querySelector("#kb-machine-move");
    const status = root.querySelector("#kb-placement-status");
    let draft, options, error = "", submitting = false;
    const current = () => data?.placement?.machine ?? data?.settings?.machine ?? "";
    const getPlacement = () => data?.placement || {};
    const machines = () => data?.machines || [];
    const name = (id) => id ? machines().find((entry) => entry.id === id)?.name || id : "hub";
    const selected = () => {
      const placement = getPlacement();
      if (placement.issue) return current();
      if (placement.state === "moving") return placement.target ?? current();
      return draft ?? placement.target ?? placement.legacy_target ?? current();
    };
    const ready = (id) => machines().some((entry) => entry.id === id && (entry.online || entry.local));

    function refresh(next) {
      data = next;
      const placement = getPlacement();
      const chosen = selected();
      const moveError = placement.state === "error" && (data?.status !== "error" || placement.target != null);
      const stays = chosen === current();
      const hasPendingMove = placement.target != null || Boolean(placement.legacy_target || (moveError && placement.error));
      const available = machines();
      const listed = available.some((entry) => entry.id === chosen);
      const html = window.duomuExt.machineOptions(listed || !chosen ? available :
        [...available, { id: chosen, name: chosen, online: false }], chosen, false);
      if (options !== html) machine.innerHTML = options = html;
      machine.value = chosen;
      const blocked = submitting || Boolean(placement.issue) || placement.state === "moving" || placement.state === "offline";
      machine.disabled = blocked || !available.length;
      move.disabled = blocked || (stays ? !hasPendingMove : !ready(chosen));
      const action = stays && hasPendingMove && !placement.issue
        ? moveError ? tt("kb.cancelLibraryMove", "取消迁移") : tt("kb.keepLibraryComputer", "保留当前电脑")
        : tt("kb.moveLibrary", "迁移知识库");
      if (move.textContent !== action) move.textContent = action;

      shared.enhance?.(machine);
      shared.syncPick?.(machine);
      if (machine._pick) {
        machine._pick.setAttribute("aria-label", tt("kb.runtimeMachineValue", "运行机器 {name}", { name: name(chosen) }));
        machine._pick.setAttribute("aria-describedby", "kb-placement-desc");
      }

      let text = error;
      if (!text && placement.issue) {
        const reason = ownerIssues.get(placement.issue);
        text = reason ? tt(...reason) : placement.error;
        if (reason) {
          text += " · " + tt("kb.ownerExpected", "请检查 {name} 上的第 {epoch} 代知识库", {
            name: name(current()), epoch: placement.epoch,
          });
        }
        if (placement.legacy_target && placement.legacy_target !== current()) {
          text += " · " + tt("kb.ownerLegacy", "旧设置指向 {name}，请先核对该电脑上的数据", { name: name(placement.legacy_target) });
        }
      } else if (!text && placement.state === "offline") {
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
      const warnings = [];
      if (placement.ha_warning) warnings.push(placement.ha_warning);
      if (data?.ingestion?.failed > 0) {
        warnings.push(tt("kb.ingestionFailed", "{n} 条内容入库失败，已停止自动重试。请检查 {name} 上的知识库存储。", {
          n: data.ingestion.failed, name: name(current()),
        }));
      }
      if (data?.ingestion?.retrying > 0) {
        warnings.push(tt("kb.ingestionRetrying", "{n} 条内容入库失败，正在重试", { n: data.ingestion.retrying }));
      }
      text = [text, ...warnings].filter(Boolean).join(" · ");
      if (status.textContent !== text) status.textContent = text;
      status.hidden = !text;
      status.classList.toggle("kb-set-err", Boolean(error || placement.issue || warnings.length) || moveError);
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
