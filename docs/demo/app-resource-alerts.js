duomuApp.register(function* (shared) {
  "use strict";
  yield { get renderResourceAlerts() { return renderResourceAlerts; } };

  let resourceAlertSignature = "";
  const resourceAlertT = (key, zh, vars) => (0, shared.tx)(key, zh, vars);
  const resourceAlerts = () => Array.isArray(shared.sup.resource_alerts) ? shared.sup.resource_alerts : [];

  function renderResourceAlert(alert) {
    const esc = shared.esc;
    const summary = esc(alert.summary);
    const label = esc(resourceAlertT("alert.dismissLabel", "关闭告警：{summary}", { summary: alert.summary }));
    const title = esc(resourceAlertT("alert.dismiss", "关闭告警"));
    return `<div class="resource-alert-row">${shared.ico("triangle-alert")}
      <div class="resource-alert-text"><strong>${summary}</strong>${alert.reason ? `<span>${esc(alert.reason)}</span>` : ""}</div>
      <button type="button" class="icon-btn" data-resource-dismiss="${esc(alert.dismiss_id)}" aria-label="${label}" title="${title}">${shared.ico("x")}</button>
    </div>`;
  }

  function renderResourceAlerts() {
    const bar = (0, shared.$)("#resource-alert-bar");
    if (!bar) return;
    const alerts = resourceAlerts();
    const visible = alerts.filter((alert) => !alert.dismissed);
    const signature = JSON.stringify([alerts, globalThis.DuomuI18n?.getLang?.() || "zh"]);
    if (signature === resourceAlertSignature) return;
    resourceAlertSignature = signature;
    if (!visible.length) {
      bar.hidden = true;
      bar.replaceChildren();
      shared.taskDock?.syncPanel?.();
      return;
    }
    const muted = alerts.every((alert) => alert.muted_until && Date.parse(alert.muted_until) > Date.now());
    const hasSmallModel = visible.some((alert) => alert.kind === "small_model_fail");
    const switchModelAction = hasSmallModel
      ? `<a class="btn small ghost" href="#/auto/hooks/ext/small-model">${resourceAlertT("alert.switchModel", "去换模型")}</a>`
      : "";
    bar.innerHTML = `<div class="resource-alert-list">${visible.map(renderResourceAlert).join("")}</div>
      <div class="resource-alert-actions">${switchModelAction}<a class="btn small ghost" href="#/auto/events/logs?cat=alert">${resourceAlertT("alert.viewLogs", "查看日志")}</a>
        <button type="button" class="btn small ghost" data-resource-mute${muted ? " disabled" : ""}>${resourceAlertT(muted ? "alert.muted" : (alerts.length > 1 ? "alert.muteAll" : "alert.mute"), muted ? "已静音 2h" : (alerts.length > 1 ? "全部静音 2h" : "暂时静音 2h"))}</button></div>`;
    bar.hidden = false;
    shared.taskDock?.syncPanel?.();
  }

  (0, shared.$)("#resource-alert-bar").addEventListener("click", async (event) => {
    const close = event.target.closest("[data-resource-dismiss]");
    if (close) {
      if (close.getAttribute("aria-busy") === "true") return;
      (0, shared.busy)(close, true);
      try {
        // The hub broadcasts the committed state to every tab, including this one.
        await (0, shared.api)("/api/super/resource-alert/dismiss", { body: { id: close.dataset.resourceDismiss } });
      } catch (err) {
        (0, shared.toast)(err.message);
      } finally {
        (0, shared.busy)(close, false);
      }
      return;
    }
    const button = event.target.closest("[data-resource-mute]");
    if (!button) return;
    const alerts = resourceAlerts();
    if (!alerts.length) return;
    (0, shared.busy)(button, true);
    try {
      const results = await Promise.all(alerts.map((alert) => (0, shared.api)("/api/super/resource-alert/mute", {
        body: { machine_id: alert.machine_id, kind: alert.kind },
      })));
      const muteTimes = new Map(alerts.map((alert, index) => [alert.dismiss_id || alert.id, results[index].muted_until]));
      shared.sup.resource_alerts = resourceAlerts().map((alert) => {
        const until = muteTimes.get(alert.dismiss_id || alert.id);
        return until ? { ...alert, muted_until: until } : alert;
      });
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
