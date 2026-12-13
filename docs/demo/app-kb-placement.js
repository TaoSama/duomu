collieApp.register(function* (shared) {
  "use strict";
  yield {
    get kbPlacementHTML() { return kbPlacementHTML; },
    get bindKBPlacement() { return bindKBPlacement; },
  };

  const { esc } = shared;
  const tt = (key, fallback, vars) => globalThis.CollieI18n?.t(key, vars, fallback) ?? fallback;

  function kbPlacementHTML() {
    const picker = window.collieExt.runtimeMachineSelect('id="kb-machine" disabled aria-describedby="kb-placement-desc"',
      "", tt("kb.runtimeMachine", "运行机器"));
    return `<div id="kb-placement">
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
      const available = machines();
      const listed = available.some((entry) => entry.id === chosen);
      const html = window.collieExt.machineOptions(listed || !chosen ? available :
        [...available, { id: chosen, name: chosen, online: false }], chosen, false);
      if (options !== html) machine.innerHTML = options = html;
      machine.value = chosen;
      const blocked = submitting || placement.state === "moving" || placement.state === "offline";
      machine.disabled = blocked || !available.length;
      move.disabled = blocked || chosen === current() || !ready(chosen);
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
      } else if (!text && placement.state === "error") {
        text = placement.error || tt("kb.placementMoveFailed", "迁移失败，可重试");
      } else if (!text && chosen !== current()) {
        text = ready(chosen)
          ? tt("kb.placementCurrent", "当前运行在 {name}", { name: name(current()) })
          : tt("kb.placementTargetOffline", "等待目标电脑上线");
      }
      if (status.textContent !== text) status.textContent = text;
      status.hidden = !text;
      status.classList.toggle("kb-set-err", Boolean(error) || placement.state === "error");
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
