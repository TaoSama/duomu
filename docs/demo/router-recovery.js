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

  function coolingTime(iso, now = Date.now()) {
    const ms = Date.parse(iso || "");
    if (!Number.isFinite(ms)) return "";
    const date = new Date(ms);
    const ref = new Date(now);
    const pad = (n) => String(n).padStart(2, "0");
    const hm = `${pad(date.getHours())}:${pad(date.getMinutes())}`;
    if (date.getFullYear() === ref.getFullYear() && date.getMonth() === ref.getMonth() && date.getDate() === ref.getDate()) {
      return hm;
    }
    const year = date.getFullYear() === ref.getFullYear() ? "" : `${date.getFullYear()}-`;
    return `${year}${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${hm}`;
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

  function failoverBar(fallback, { esc, ico, labels, narrow = false }) {
    const phase = fallback?.phase;
    if (!phase || (phase === "same_alias_active" && fallback.same_alias_banner_dismiss)) return null;
    const button = (...args) => actionButton(esc, ...args);
    const label = (key, vars) => t(narrow ? key + "Short" : key, vars);
    const probe = (style = "ghost ta-biz") => button("probe-primary", label("probe"), style);
    const skipProbe = !!fallback.primary_probe_unsupported;
    const skipRestore = (style = "ghost ta-biz") => button("restore", label("skipProbeRestore"), style, "", "", true);
    const at = recoveryDate(fallback.primary_cooldown_end);
    if (phase === "rotating_same_alias" || phase === "same_alias_active") {
      const rotating = phase === "rotating_same_alias";
      const max = fallback.same_alias_max;
      const n = max === -1 ? fallback.same_alias_total_rotations || 1 : fallback.same_alias_attempts || 1;
      const count = max === -1
        ? t("countUnlimited", { n })
        : t("countFinite", { n, max: max || 1 });
      const spare = fallback.first_spare;
      const actions = [
        !rotating && spare?.id ? button("recover", label("useBackup", { n: spare.number || 1 }), "ghost ta-biz", spare.id) : "",
      ];
      return {
        sev: "info", tone: "info", dot: rotating ? "working" : "done", dismissible: !rotating,
        shortText: t(rotating ? "rotatingShort" : "rotatedShort", { count: n + "/" + (max === -1 ? "∞" : max || 1) }),
        text: t(rotating ? "rotating" : "rotated", { count }), actions,
      };
    }
    if (phase === "switching") return { sev: "info", tone: "info", dot: "working", dismissible: false, text: t("switching"), actions: [] };
    if (phase === "primary_ready" && !recoveryDate(fallback.ready_dismissed_at)) {
      const primary = targetName(fallback.primary, labels);
      return {
        sev: "info", tone: "ready", dot: "online", dismissible: false,
        shortText: t("readyShort"),
        text: primary ? t("ready", { primary }) : t("readyNoTarget"),
        actions: [skipProbe ? skipRestore("ghost ta-biz") : button("restore", label("probeRestore"), "ghost ta-biz"), button("dismiss", label("continue"), "ghost ta-biz")],
      };
    }
    if (phase === "active" || phase === "primary_ready") {
      const backup = backupName(fallback, labels);
      const cooling = phase === "active" && at;
      return {
        sev: "info", tone: cooling ? "active" : "neutral", dot: cooling ? "quota-cooling" : "idle", dismissible: false,
        shortText: t("backup", { n: fallback.current_slot_number || 1 }),
        text: cooling ? t("active", { backup, at }) : t("activeNoDate", { backup }),
        actions: skipProbe ? [skipRestore("ghost ta-biz")] : [probe("ghost ta-biz"), button("restore", label("restore"), "ghost ta-biz", "", "", true)],
      };
    }
    if (phase === "exhausted") {
      const recoveryAt = recoveryDate(fallback.recent_recovery_at);
      return {
        sev: "fatal", tone: "danger", dot: "error", dismissible: false,
        shortText: t("noQuota"),
        text: recoveryAt ? t("exhaustedUntil", { at: recoveryAt }) : t("exhausted"),
        actions: [
          `<button type="button" class="btn small ghost danger ta-biz" data-router-settings data-fallback-settings-link>${esc(label("settings"))}</button>`,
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

  function convShortKind(k) {
    return k === "antigravity" ? "agy" : String(k || "");
  }

  function convTargetKey(target) {
    if (!target || !target.kind) return "";
    const alias = String(target.alias || "").trim();
    const model = alias ? "" : String(target.model || "");
    return [convShortKind(target.kind), String(target.machine || ""), alias, model].join("|");
  }

  function convTargetName(target, labels = {}, machineName) {
    const kind = labels[target?.kind] || labels[convShortKind(target?.kind)] || target?.kind || "";
    const detail = target?.alias || target?.model || "";
    const machine = target?.machine && typeof machineName === "function" ? machineName(target.machine) : (target?.machine || "");
    return [kind, detail, machine].filter(Boolean).join(" · ");
  }

  function convRetryButton({ worker = "", trigger = "", ext = "", conv = "", esc, ico, classes = "reply-ack reply-retry", compact = false }) {
    if (!trigger) return "";
    const label = globalThis.DuomuI18n?.t("conv.retryChannel") ?? "换通道重试";
    const shortLabel = globalThis.DuomuI18n?.t("conv.retryChannelShort") ?? "换通道";
    const swap = typeof ico === "function" ? ico("arrow-left-right") : "";
    const chev = typeof ico === "function" ? ico("chevron-down") : "";
    const extAttr = ext ? ` data-ext="${esc(ext)}"` : "";
    const convAttr = conv ? ` data-conv="${esc(conv)}"` : "";
    const textHTML = compact
      ? `<span class="lbl-full">${esc(label)}</span><span class="lbl-short" aria-hidden="true">${esc(shortLabel)}</span>`
      : `<span>${esc(label)}</span>`;
    return `<button type="button" class="${classes}" data-conv-retry-menu="${esc(worker)}" data-trigger="${esc(trigger)}"${extAttr}${convAttr} title="${esc(label)}" aria-label="${esc(label)}" aria-haspopup="listbox" aria-expanded="false">${swap}${textHTML}${chev}</button>`;
  }

  function convRetryInlineButton({ event, esc, ico }) {
    const trigger = event?.retry_trigger;
    if (!trigger) return "";
    const worker = event?.role === "collie" ? (event.ref || "") : "";
    const ext = event?.retry_ext || "";
    const conv = event?.retry_conv || "";
    return convRetryButton({ worker, trigger, ext, conv, esc, ico, classes: "reply-ack reply-retry", compact: true });
  }

  function convRetryActions({ event, esc, ico }) {
    const trigger = event?.retry_trigger;
    if (!trigger) return "";
    const worker = event?.role === "collie" ? (event.ref || "") : "";
    const ext = event?.retry_ext || "";
    const conv = event?.retry_conv || "";
    return `<div class="router-recovery-actions conv-retry-actions">${convRetryButton({ worker, trigger, ext, conv, esc, ico })}</div>`;
  }

  function convRetryEventRow({ event, tag, contents, anchor, text, workerState = "", esc, ico }) {
    if (!event?.retry_trigger) return "";
    return `<div class="event error" ${anchor}>${contents}`
      + `<div>${linkEventText(tag, text)}${workerState}${convRetryActions({ event, esc, ico })}</div></div>`;
  }

  function convTargetTitle(target, labels = {}) {
    const alias = String(target?.alias || "").trim();
    if (alias) return alias;
    const model = String(target?.model || "").trim();
    if (model) return model;
    return labels[target?.kind] || labels[convShortKind(target?.kind)] || target?.kind || "";
  }

  function convRetryOptions({ sup, worker, ext = "", conv = "", labels = {}, machineName, now = Date.now() }) {
    const tr = (key, vars, fallback) => globalThis.DuomuI18n?.t
      ? globalThis.DuomuI18n.t(key, vars, fallback)
      : fallback;
    const df = sup?.dispatch_fallback || null;
    const fb = sup?.router?.fallback || null;
    const router = sup?.router || null;
    const convId = conv || worker?.conv || "";
    const baseConvId = convId ? String(convId).split("#")[0] : "";
    const extId = ext || (baseConvId ? baseConvId.split(":")[0] : "");
    const dispatch = (convId && sup?.conv_dispatch?.[convId])
      || (baseConvId && sup?.conv_dispatch?.[baseConvId])
      || (extId && sup?.conv_dispatch?.[extId])
      || df?.primary
      || sup?.worker_default
      || null;
    const workerKey = worker ? convTargetKey({
      kind: worker.kind,
      machine: worker.machine,
      alias: worker.alias,
      model: Array.isArray(worker.run) ? worker.run[0] : worker.model,
    }) : "";
    const machineOf = (target) => {
      if (!target?.machine) return "";
      return typeof machineName === "function" ? (machineName(target.machine) || target.machine) : target.machine;
    };
    const items = [];
    const seenIds = new Set();
    const pushItem = (item) => {
      if (!item || !item.id || seenIds.has(item.id)) return;
      seenIds.add(item.id);
      items.push(item);
    };
    const coolBadge = (raw) => {
      const end = raw ? Date.parse(raw) : 0;
      if (!(end > now)) return { cooling: false, text: "" };
      const at = coolingTime(raw, now);
      return {
        cooling: true,
        text: tr("conv.channelCooling", { at }, `冷却至 ${at}`),
      };
    };

    const dispatchKey = dispatch?.kind ? convTargetKey(dispatch) : "";
    const dfPrimaryKey = df?.primary?.kind ? convTargetKey(df.primary) : "";
    const dispatchCoolRaw = (dispatchKey && df?.cooldowns?.[dispatchKey])
      || (dfPrimaryKey && dfPrimaryKey === dispatchKey ? (df?.primary_cooldown_end || df?.primary_cooldown_until || "") : "");

    // Prefer backend-provided authoritative retry_channels; synthesize the same
    // shape only when an older snapshot or unit fixture omits retry_channels.
    let channels;
    let isConfigured;
    if (Array.isArray(df?.retry_channels)) {
      channels = df.retry_channels;
      isConfigured = Boolean(df.configured);
    } else {
      const dispatchSlots = df?.enabled && Array.isArray(df.slots)
        ? df.slots.filter((s) => s && s.id && s.enabled !== false)
        : [];
      isConfigured = typeof df?.configured === "boolean" ? df.configured : dispatchSlots.length > 0;
      channels = [];
      if (isConfigured) {
        if (dispatch?.kind) channels.push({ id: "default", role: "default", ...dispatch, cooldown_end: dispatchCoolRaw });
        for (let i = 0; i < dispatchSlots.length; i++) {
          const s = dispatchSlots[i];
          channels.push({ ...s, role: "dispatch_backup", number: s.number || i + 1 });
        }
      } else {
        const activePhase = fb?.phase === "active" || fb?.phase === "primary_ready";
        if (activePhase && fb?.current?.kind) {
          channels.push({ id: "active", role: "active", number: fb.current_slot_number || 1, ...fb.current });
        }
        if (dispatch?.kind) channels.push({ id: "default", role: "default", ...dispatch, cooldown_end: dispatchCoolRaw });
        const primaryTarget = fb?.primary?.kind ? fb.primary : (router?.kind ? {
          kind: router.kind,
          machine: router.machine || "",
          alias: router.alias || "",
          model: router.launch_model || router.model || "",
        } : null);
        if (primaryTarget) {
          channels.push({ id: "primary", role: "primary", ...primaryTarget, cooldown_end: fb?.primary_cooldown_end || "" });
        }
        const legacySlots = Array.isArray(fb?.slots) ? fb.slots : [];
        for (let i = 0; i < legacySlots.length; i++) {
          const s = legacySlots[i];
          if (!s?.id || s.enabled === false) continue;
          if (activePhase && fb.current_slot_id === s.id) continue;
          channels.push({
            ...s,
            role: "router_backup",
            number: s.number || i + 1,
            cooldown_end: s.status === "limited" ? (s.cooldown_end || s.cooldown_until || "") : "",
          });
        }
      }
    }

    let backupCount = 0;
    for (const ch of channels) {
      if (!ch?.id) continue;
      if (ch.role === "default") {
        const t = dispatch?.kind ? dispatch : ch;
        if (!t?.kind) continue;
        const key = convTargetKey(t);
        const isCur = Boolean(key && key === workerKey);
        const coolRaw = (key && df?.cooldowns?.[key])
          || (key && dfPrimaryKey && key === dfPrimaryKey ? (ch.cooldown_end || ch.cooldown_until || dispatchCoolRaw) : "");
        const cool = coolBadge(coolRaw);
        const name = convTargetName(t, labels, machineName);
        pushItem({
          id: "default",
          glyph: convShortKind(t.kind),
          title: convTargetTitle(t, labels),
          label: tr("conv.channelDispatch", { name }, `派活通道 · ${name}`),
          sub: [tr("conv.roleDispatch", null, "派活通道"), machineOf(t)].filter(Boolean).join(" · "),
          badge: cool.cooling ? cool.text : (isCur ? tr("conv.badgeCurrentNew", null, "当前·新会话") : ""),
          badgeTone: cool.cooling ? "attn" : "",
          current: isCur,
          cooling: cool.cooling,
          key,
        });
        continue;
      }
      if (ch.role === "active") {
        backupCount++;
        const num = ch.number || 1;
        const name = convTargetName(ch, labels, machineName);
        const backup = tr("fallback.backup", { n: num }, `备用 #${num}`);
        const shown = globalThis.DuomuI18n?.isEn?.()
          ? (name ? `${backup} (${name})` : backup)
          : (name ? `${backup}（${name}）` : backup);
        const key = convTargetKey(ch);
        const isCur = Boolean(key && key === workerKey);
        pushItem({
          id: ch.id,
          glyph: convShortKind(ch.kind),
          title: convTargetTitle(ch, labels),
          label: tr("conv.channelActive", { name: shown }, `当前活跃 · ${shown}`),
          sub: [tr("conv.roleActive", null, "当前活跃"), backup, machineOf(ch)].filter(Boolean).join(" · "),
          badge: isCur ? tr("conv.badgeCurrentNew", null, "当前·新会话") : "",
          badgeTone: "",
          current: isCur,
          cooling: false,
          key,
        });
        continue;
      }
      if (ch.role === "primary") {
        const key = convTargetKey(ch);
        if (dispatchKey && key === dispatchKey) continue;
        const isCur = Boolean(key && key === workerKey);
        const cool = coolBadge(ch.cooldown_end || ch.cooldown_until || "");
        const name = convTargetName(ch, labels, machineName);
        pushItem({
          id: ch.id,
          glyph: convShortKind(ch.kind),
          title: convTargetTitle(ch, labels),
          label: tr("conv.channelPrimary", { name }, `主通道 · ${name}`),
          sub: [tr("conv.rolePrimary", null, "主通道"), machineOf(ch)].filter(Boolean).join(" · "),
          badge: cool.cooling ? cool.text : (isCur ? tr("conv.badgeCurrentNew", null, "当前·新会话") : ""),
          badgeTone: cool.cooling ? "attn" : "",
          current: isCur,
          cooling: cool.cooling,
          key,
        });
        continue;
      }
      if (ch.role === "dispatch_backup" || ch.role === "router_backup") {
        backupCount++;
        const num = ch.number || backupCount;
        const key = convTargetKey(ch);
        const isCur = Boolean(key && key === workerKey);
        const cool = coolBadge(ch.cooldown_end || ch.cooldown_until || "");
        let badge = "";
        let badgeTone = "";
        if (cool.cooling) {
          badge = cool.text;
          badgeTone = "attn";
        } else if (isCur) {
          badge = tr("conv.badgeCurrentNew", null, "当前·新会话");
        } else if (ch.status === "healthy") {
          badge = tr("conv.channelHealthy", null, "可用");
          badgeTone = "ok";
        }
        const isDispatchSlot = ch.role === "dispatch_backup";
        const role = isDispatchSlot
          ? tr("conv.roleDispatchBackup", { n: num }, `派活备用 #${num}`)
          : tr("conv.roleBackup", { n: num }, `备用 #${num}`);
        const name = ch.kind ? convTargetName(ch, labels, machineName) : (ch.label || ch.id);
        const label = isDispatchSlot
          ? tr("conv.channelDispatchBackup", { n: num, name }, `派活备用 #${num} · ${name}`)
          : tr("conv.channelBackup", { n: num, name }, `备用 #${num} · ${name}`);
        pushItem({
          id: ch.id,
          glyph: convShortKind(ch.kind),
          title: convTargetTitle(ch, labels) || ch.label || ch.id,
          label,
          sub: [role, machineOf(ch)].filter(Boolean).join(" · "),
          badge,
          badgeTone,
          current: isCur,
          cooling: cool.cooling,
          key,
        });
      }
    }

    if (!isConfigured && backupCount === 0) {
      const settingsLabel = tr("conv.channelSettings", null, "配置备用通道…");
      pushItem({
        id: "__settings__",
        title: settingsLabel,
        label: settingsLabel,
        sub: "",
        isSettings: true,
      });
    }
    return items;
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
    convRetryButton,
    convRetryInlineButton,
    convRetryActions,
    convRetryEventRow,
    convRetryOptions,
  };
})();
