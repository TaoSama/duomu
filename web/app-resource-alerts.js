duomuApp.register(function* (shared) {
  "use strict";
  yield { get renderResourceAlerts() { return renderResourceAlerts; } };

  let resourceAlertSignature = "";
  const resourceAlertT = (key, zh, vars) => (0, shared.tx)(key, zh, vars);

  function renderResourceAlerts() {
    const bar = (0, shared.$)("#resource-alert-bar");
    if (!bar) return;
    const alerts = Array.isArray(shared.sup.resource_alerts) ? shared.sup.resource_alerts : [];
    const signature = JSON.stringify([alerts, globalThis.DuomuI18n?.getLang?.() || "zh"]);
    if (signature === resourceAlertSignature) return;
    resourceAlertSignature = signature;
    if (!alerts.length) {
      bar.hidden = true;
      bar.replaceChildren();
      shared.taskDock?.syncPanel?.();
      return;
    }
    const muted = alerts.every((alert) => alert.muted_until && Date.parse(alert.muted_until) > Date.now());
    const machineCount = new Set(alerts.map((alert) => alert.machine_id || alert.machine)).size;
    const title = machineCount > 1
      ? resourceAlertT("alert.many", "{n} 台电脑需要处理", { n: machineCount })
      : alerts[0].summary;
    const reason = alerts.map((alert) => alert.reason).filter(Boolean).join("；");
    const hasSmallModel = alerts.some((alert) => alert.kind === "small_model_fail");
    const switchModelAction = hasSmallModel
      ? `<a class="btn small ghost" href="#/auto/hooks/ext/small-model">${resourceAlertT("alert.switchModel", "去换模型")}</a>`
      : "";
    bar.innerHTML = `${shared.ico("triangle-alert")}<div class="resource-alert-text"><strong>${(0, shared.esc)(title)}</strong>${reason ? `<span>${(0, shared.esc)(reason)}</span>` : ""}</div>
      <div class="resource-alert-actions">${switchModelAction}<a class="btn small ghost" href="#/auto/events/logs?cat=alert">${resourceAlertT("alert.viewLogs", "查看日志")}</a>
        <button type="button" class="btn small ghost" data-resource-mute${muted ? " disabled" : ""}>${resourceAlertT(muted ? "alert.muted" : (alerts.length > 1 ? "alert.muteAll" : "alert.mute"), muted ? "已静音 2h" : (alerts.length > 1 ? "全部静音 2h" : "暂时静音 2h"))}</button></div>`;
    bar.hidden = false;
    shared.taskDock?.syncPanel?.();
  }

  (0, shared.$)("#resource-alert-bar").addEventListener("click", async (event) => {
    const button = event.target.closest("[data-resource-mute]");
    if (!button) return;
    const alerts = Array.isArray(shared.sup.resource_alerts) ? shared.sup.resource_alerts : [];
    if (!alerts.length) return;
    (0, shared.busy)(button, true);
    try {
      const results = await Promise.all(alerts.map((alert) => (0, shared.api)("/api/super/resource-alert/mute", {
        body: { machine_id: alert.machine_id, kind: alert.kind },
      })));
      shared.sup.resource_alerts = alerts.map((alert, index) => ({ ...alert, muted_until: results[index].muted_until }));
      resourceAlertSignature = "";
      renderResourceAlerts();
    } catch (err) {
      (0, shared.toast)(err.message);
      resourceAlertSignature = "";
      renderResourceAlerts();
    } finally {
      (0, shared.busy)(button, false);
    }
  });
});
