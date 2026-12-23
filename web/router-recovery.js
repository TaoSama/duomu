/* Router recovery presentation shared by the main chat and the topic reader.
   Hub-side recoverable notices all carry the SWITCH_RETRY_MARKER hint (see
   formatRouterErrorNotice in internal/duomu); keeping the marker check and
   button markup in one place means a copy change cannot silently drop the
   action on one surface. Loaded before topics.js and the app modules. */
(() => {
  "use strict";
  // Mirrors the hint embedded in every formatRouterErrorNotice branch; the Go
  // contract test TestRouterErrorNoticesCarrySwitchHint locks the other side.
  const SWITCH_RETRY_MARKER = "换 Agent 重试";

  function hasSwitchRetryHint(event) {
    const text = event?.text;
    return event?.tone === "error" && typeof text === "string" && text.includes(SWITCH_RETRY_MARKER);
  }

  function switchRetryButton(esc) {
    const label = globalThis.DuomuI18n?.t("chat.switchRetry") ?? SWITCH_RETRY_MARKER;
    return `<div class="router-recovery-actions">`
      + `<button type="button" class="btn small ghost" data-router-picker="recovery">${esc(label)}</button></div>`;
  }

  // Preserve the row's original terminal/history anchor on the text; the
  // recovery button stays outside it because interactive controls cannot nest
  // inside links.
  function linkEventText(tag, textHTML) {
    return tag.startsWith("a ") ? `<${tag} class="event-link">${textHTML}</a>` : textHTML;
  }

  // Full event row for a recoverable router failure. Returns "" for ordinary
  // events so callers keep their default rendering untouched.
  function recoveryEventRow({ event, tag, contents, anchor, text, esc }) {
    if (!hasSwitchRetryHint(event)) return "";
    return `<div class="event error" ${anchor}>${contents}`
      + `<div>${linkEventText(tag, text)}${switchRetryButton(esc)}</div></div>`;
  }

  const t = (key, vars) => globalThis.DuomuI18n.t(`fallback.${key}`, vars);

  function recoveryDate(value) {
    const date = new Date(value || 0);
    if (!(date.getTime() > 0)) return "";
    const pad = (n) => String(n).padStart(2, "0");
    const year = date.getFullYear() === new Date().getFullYear() ? "" : date.getFullYear() + "-";
    return `${year}${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`;
  }

  function targetName(target, labels) {
    return [labels[target?.kind] || target?.kind, target?.alias || target?.model].filter(Boolean).join(" · ");
  }

  function backupName(fallback, labels) {
    const backup = t("backup", { n: fallback.current_slot_number || 1 });
    const name = targetName(fallback.current, labels);
    return name ? t("backupChannel", { backup, name }) : backup;
  }

  function actionButton(esc, action, label, classes = "", id = "", entryID = "", skipProbe = false) {
    return `<button type="button" class="btn small${classes ? " " + classes : ""}" data-fallback-action="${action}"`
      + (id ? ` data-fallback-id="${esc(id)}"` : "")
      + (entryID ? ` data-fallback-entry="${esc(entryID)}"` : "")
      + (skipProbe ? ` data-fallback-skip-probe="true"` : "")
      + `>${esc(label)}</button>`;
  }

  function failoverBar(fallback, { esc, ico, labels }) {
    const phase = fallback?.phase;
    if (!phase || (phase === "same_alias_active" && fallback.same_alias_banner_dismiss)) return null;
    const button = (...args) => actionButton(esc, ...args);
    const probe = (style = "ghost ta-biz") => button("probe-primary", t("probe"), style);
    const skipProbe = !!fallback.primary_probe_unsupported;
    const skipRestore = (style = "ghost ta-biz") => button("restore", t("skipProbeRestore"), style, "", "", true);
    const at = recoveryDate(fallback.primary_cooldown_end);
    if (phase === "rotating_same_alias" || phase === "same_alias_active") {
      const rotating = phase === "rotating_same_alias";
      const max = fallback.same_alias_max;
      const count = max === -1
        ? t("countUnlimited", { n: fallback.same_alias_total_rotations || 1 })
        : t("countFinite", { n: fallback.same_alias_attempts || 1, max: max || 1 });
      const spare = fallback.first_spare;
      const actions = [
        !rotating && spare?.id ? button("recover", t("useBackup", { n: spare.number || 1 }), "ghost ta-biz", spare.id) : "",
      ];
      return {
        sev: "info", tone: "info", dot: rotating ? "working" : "done", dismissible: !rotating,
        text: t(rotating ? "rotating" : "rotated", { count }), actions,
      };
    }
    if (phase === "switching") return { sev: "info", tone: "info", dot: "working", dismissible: false, text: t("switching"), actions: [] };
    if (phase === "primary_ready" && !recoveryDate(fallback.ready_dismissed_at)) {
      const primary = targetName(fallback.primary, labels);
      return {
        sev: "info", tone: "ready", dot: "online", dismissible: false,
        text: primary ? t("ready", { primary }) : t("readyNoTarget"),
        actions: [skipProbe ? skipRestore("ghost ta-biz") : button("restore", t("probeRestore"), "ghost ta-biz"), button("dismiss", t("continue"), "ghost ta-biz")],
      };
    }
    if (phase === "active" || phase === "primary_ready") {
      const backup = backupName(fallback, labels);
      const cooling = phase === "active" && at;
      return {
        sev: "info", tone: cooling ? "active" : "neutral", dot: cooling ? "quota-cooling" : "idle", dismissible: false,
        text: cooling ? t("active", { backup, at }) : t("activeNoDate", { backup }),
        actions: skipProbe ? [skipRestore("ghost ta-biz")] : [probe("ghost ta-biz"), button("restore", t("restore"), "ghost ta-biz")],
      };
    }
    if (phase === "exhausted") {
      const recoveryAt = recoveryDate(fallback.recent_recovery_at);
      return {
        sev: "fatal", tone: "danger", dot: "error", dismissible: false,
        text: recoveryAt ? t("exhaustedUntil", { at: recoveryAt }) : t("exhausted"),
        actions: [
          `<button type="button" class="btn small ghost danger ta-biz" data-router-settings data-fallback-settings-link>${esc(t("settings"))}</button>`,
          skipProbe ? skipRestore("primary danger") : probe("primary danger"),
        ],
      };
    }
    return null;
  }

  function quotaCard(event, fallback, esc) {
    if (event.tone !== "quota-switch") return "";
    const current = fallback?.phase === "exhausted" && fallback.recovery_entry_id === event.id;
    const options = current && Array.isArray(event.switch_options) ? event.switch_options : [];
    const at = current ? recoveryDate(fallback.recent_recovery_at) : "";
    const content = esc(event.text && event.text !== "主会话所有可用通道已耗尽" ? event.text : t("exhausted"));
    const timing = at ? ` <span class="quota-recovery-time">${esc(t("nextRecovery", { at }))}</span>` : "";
    const selected = event.switch_options?.find((option) => option.id === event.switch_choice)?.label;
    const settled = selected ? `<div class="quota-recovery-choice">${esc(t("choice", { label: selected }))}</div>` : "";
    const actions = options.filter((option) => option.id && option.label)
      .map((option) => actionButton(esc, "recover", option.label, "reply-opt", option.id, event.id)).join("");
    const picker = current
      ? `<button type="button" class="btn small reply-opt" data-router-picker="recovery">${esc(globalThis.DuomuI18n.t("chat.switchRetry"))}</button>`
      : "";
    const icon = globalThis.document?.documentElement.dataset.theme === "dark" ? "icon-dark.svg" : "icon.svg";
    return `<div class="say quota-switch-card" data-id="${esc(event.id)}"><span class="avatar"><img src="${icon}" alt=""></span><div class="msg">${content}${timing}`
      + (current ? `<div class="reply-opts">${actions}${picker}</div>` : settled) + "</div></div>";
  }

  window.duomuRouterRecovery = {
    SWITCH_RETRY_MARKER,
    hasSwitchRetryHint,
    switchRetryButton,
    linkEventText,
    recoveryEventRow,
    recoveryDate,
    backupName,
    failoverBar,
    quotaCard,
  };
})();
