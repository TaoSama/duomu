duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get AUTO_PICK_PRESETS() { return AUTO_PICK_PRESETS; },
    get DEFAULT_AUTO_PICK_SECONDS() { return DEFAULT_AUTO_PICK_SECONDS; },
    get autoPickPresetLabel() { return autoPickPresetLabel; },
    get autoPickSettingsOptions() { return autoPickSettingsOptions; },
    get formatAutoPickRemaining() { return formatAutoPickRemaining; },
    get parseAutoPickDeadline() { return parseAutoPickDeadline; },
    get autoPickModel() { return autoPickModel; },
    get autoPickCountdownHTML() { return autoPickCountdownHTML; },
    get renderAutoPickSettled() { return renderAutoPickSettled; },
    get cancelAutoPick() { return cancelAutoPick; },
    get correctAutoPick() { return correctAutoPick; },
    get requestAutoPickCancel() { return requestAutoPickCancel; },
    get cancelAutoPickOnDraft() { return cancelAutoPickOnDraft; },
    get tickAutoPickCountdowns() { return tickAutoPickCountdowns; },
  };

  // Hub-validated tiers; 0 disables the feature. Keep in sync with the backend enum.
  const AUTO_PICK_PRESETS = [0, 180, 300, 600, 900, 1800, 3600, 7200, 10800, 18000, 43200, 86400];
  const DEFAULT_AUTO_PICK_SECONDS = 900;
  const CHOICE_CLIP = 60;
  const TICK_MS = 1000;

  // Successful local overrides apply immediately; the SSE snapshot reconciles them.
  const cancelledLocal = new Set();
  const correctionLocal = new Map();
  const correctOpen = new Set();
  const actionBusy = new Set();
  const crossedNotified = new Set();
  let tickScheduled = false;

  const t = (key, fallback) => globalThis.DuomuI18n?.t?.(key) ?? fallback;
  const esc = (s) => (0, shared.esc)(s);

  const CLOCK_SVG = '<svg class="auto-clock-ico" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>';
  const CHECK_SVG = '<svg class="settled-pill-ico" viewBox="0 0 24 24" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg>';
  const PENCIL_SVG = '<svg class="settled-pill-ico" viewBox="0 0 24 24" aria-hidden="true"><g transform="translate(0 0.5)"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4Z"/></g></svg>';
  const CHEV_SVG = '<svg class="settled-chev" viewBox="0 0 24 24" aria-hidden="true"><path d="M6 9l6 6 6-6"/></svg>';

  function clipChoice(raw, max = CHOICE_CLIP) {
    const chars = Array.from(String(raw || ""));
    return chars.length > max ? chars.slice(0, max - 1).join("") + "…" : String(raw || "");
  }

  // Deadline accepts RFC3339 strings, epoch milliseconds and epoch seconds.
  function parseAutoPickDeadline(value) {
    if (value == null || value === "") return null;
    if (typeof value === "number" && Number.isFinite(value)) return value < 1e12 ? value * 1000 : value;
    if (typeof value === "string") {
      const s = value.trim();
      if (!s) return null;
      if (/^-?\d+$/.test(s)) {
        const n = Number(s);
        return Number.isFinite(n) ? (Math.abs(n) < 1e12 ? n * 1000 : n) : null;
      }
      const ms = Date.parse(s);
      return Number.isFinite(ms) ? ms : null;
    }
    return null;
  }

  // MM:SS below one hour, H:MM:SS from one hour on. Never shows a negative value.
  function formatAutoPickRemaining(ms) {
    const total = Math.max(0, Math.ceil(Number(ms) / 1000 || 0));
    const h = Math.floor(total / 3600);
    const m = Math.floor((total % 3600) / 60);
    const s = total % 60;
    const mm = String(m).padStart(2, "0");
    const ss = String(s).padStart(2, "0");
    return h > 0 ? `${h}:${mm}:${ss}` : `${mm}:${ss}`;
  }

  function autoPickPresetLabel(seconds) {
    const v = Number(seconds) || 0;
    if (v === 0) return t("set.autoPickOff", "关闭");
    if (v < 3600) return t("set.autoPickMinN", "{n} 分钟").replace("{n}", String(v / 60));
    const hours = v / 3600;
    return t("set.autoPickHourN", "{n} 小时").replace("{n}", String(hours));
  }

  function autoPickSettingsOptions(current) {
    const cur = Number.isFinite(Number(current)) ? Number(current) : DEFAULT_AUTO_PICK_SECONDS;
    // An unknown persisted value is still shown as selected instead of silently resetting.
    const tiers = AUTO_PICK_PRESETS.includes(cur) ? AUTO_PICK_PRESETS : [cur, ...AUTO_PICK_PRESETS];
    return tiers.map((v) => `<option value="${v}"${v === cur ? " selected" : ""}>${esc(autoPickPresetLabel(v))}</option>`).join("");
  }

  // Normalize Entry.auto_pick plus the pending snapshot's absolute deadline.
  // Returns null for cards without the field (older Hub / older client data).
  function autoPickModel(entry, pendingItem, now = Date.now()) {
    const ap = entry?.auto_pick;
    if (!ap || typeof ap !== "object") return null;
    const id = entry?.id || "";
    const local = correctionLocal.get(id);
    const effective = local ? { ...ap, correction: local } : ap;
    if (cancelledLocal.has(id)) return { state: "cancelled", id, choice: effective.choice || "" };
    if (effective.state === "fired") {
      return {
        state: "fired", id,
        choice: String(effective.choice || ""),
        settledAt: effective.settled_at || "",
        invalidatedAt: effective.invalidated_at || "",
        correction: effective.correction && typeof effective.correction === "object"
          ? { choice: String(effective.correction.choice || ""), at: effective.correction.at || "" }
          : null,
      };
    }
    if (effective.state === "cancelled") return { state: "cancelled", id, choice: String(effective.choice || "") };
    if (effective.state !== "scheduled") return null;
    if (shared.sup?.livePending && ((pendingItem && !pendingItem.auto_pick) ||
        shared.sup.pinned?.some((p) => p?.id === id && p.deferred))) {
      return { state: "cancelled", id, choice: String(effective.choice || "") };
    }
    const deadline = parseAutoPickDeadline(pendingItem?.auto_pick?.deadline)
      ?? parseAutoPickDeadline(effective.deadline);
    const remainingMs = deadline == null ? null : deadline - now;
    return {
      state: deadline == null || remainingMs > 0 ? "scheduled" : "waiting",
      id,
      choice: String(effective.choice || ""),
      deadline,
      remainingMs,
    };
  }

  function autoPickCountdownHTML(model) {
    if (!model || (model.state !== "scheduled" && model.state !== "waiting")) return "";
    const id = esc(model.id);
    if (model.state === "waiting") {
      return `<div class="auto-line is-waiting" role="status" data-auto-entry="${id}">`
        + `${CLOCK_SVG}<span class="countdown" data-auto-countdown>00:00</span>`
        + `<span class="auto-wait-text">${esc(t("chat.autoPickWaiting", "· 等待 Hub 结算"))}</span></div>`
        + `<p class="auto-note">${esc(t("chat.autoPickWaitingNote", "倒计时已到，尚未收到服务端结果；仍以 Hub 终态为准。"))}</p>`;
    }
    const remain = model.remainingMs == null ? null : formatAutoPickRemaining(model.remainingMs);
    const deadlineAttr = model.deadline == null ? "" : ` data-auto-deadline="${model.deadline}"`;
    // The {time} token is replaced with the live-updated span; its content is
    // generated from the numeric formatter, never from user text.
    const timeSpan = `<span class="countdown" data-auto-countdown>${esc(remain || "--:--")}</span>`;
    const phrase = t("chat.autoPickScheduledTime", "{time} 后按推荐执行").replace("{time}", timeSpan);
    const cancelLabel = esc(t("chat.autoPickCancel", "取消代选"));
    return `<div class="auto-line" data-auto-entry="${id}"${deadlineAttr}>`
      + `${CLOCK_SVG}`
      + `<span class="auto-time-phrase">${phrase}</span>`
      + `<button type="button" class="auto-link-btn auto-pick-cancel" data-auto-pick-cancel="${id}">${cancelLabel}</button>`
      + `</div>`;
  }

  function renderAutoPickSettled({ e, model, opts = [], scope = "main", trayOpen, fmtTime } = {}) {
    if (!model || model.state !== "fired") return "";
    const id = esc(e?.id || model.id || "");
    const choice = model.choice || "";
    const clipped = clipChoice(choice);
    const titleAttr = clipped !== choice ? ` title="${esc(choice)}"` : "";
    const timeText = typeof fmtTime === "function" ? fmtTime(model.settledAt) : "";
    const isOpen = !!trayOpen?.has(`${scope}:${e?.id}`);
    const corrKey = `${scope}:${e?.id}`;
    const canCorrect = !model.invalidatedAt;
    const corrOpenState = canCorrect && correctOpen.has(corrKey);
    const showOptsLabel = esc(t("chat.settledShowOpts", "查看全部选项"));
    const hideOptsLabel = esc(t("chat.settledHideOpts", "收起备选"));
    const correctLabel = esc(t("chat.autoPickCorrect", "改选"));
    const autoPrefix = esc(t("chat.autoPickSettledPrefix", "已按推荐自动选择："));
    const chips = opts.map((o) => {
      const picked = o === choice;
      return `<span class="ro-opt${picked ? " is-picked" : ""}">${picked ? CHECK_SVG : ""}${esc(o)}</span>`;
    }).join("");
    const correctOpts = opts.map((o) => `<button type="button" class="auto-correct-opt" data-auto-correct-opt data-auto-correct-id="${id}" data-auto-correct-choice="${esc(o)}">${esc(o)}</button>`).join("");
    const correction = model.correction;
    const corrChoice = correction?.choice || "";
    const corrClipped = clipChoice(corrChoice);
    const corrTime = correction?.at && typeof fmtTime === "function" ? fmtTime(correction.at) : "";
    const corrPrefix = esc(t("chat.autoPickCorrectedPrefix", "已改选为："));
    const corrHTML = correction && corrChoice ? `<div class="auto-correction-line">`
      + `<span class="settled-pill is-custom is-correction" title="${esc(corrChoice)}">${PENCIL_SVG}<span class="settled-pill-txt">${corrPrefix}${esc(corrClipped)}</span></span>`
      + `<span class="settled-meta">${corrTime ? `<span class="settled-time">${esc(corrTime)}</span><span class="settled-dot" aria-hidden="true">·</span>` : ""}<span class="auto-by">${esc(t("chat.autoPickByYou", "你"))}</span></span>`
      + `</div>` : "";
    const note = esc(t("chat.autoPickCorrectNote", "改选会向 Duomu 发出纠正请求；已经执行的部分须回读结果后处理，原自动选择仍保留在上方。"));
    return `<div class="settled-block is-auto${isOpen ? " is-open" : ""}${corrOpenState ? " is-correct-open" : ""}" data-settled-record="${id}" data-settled-kind="auto">`
      + `<div class="settled-line">`
      + `<span class="settled-pill is-opt is-auto"${titleAttr}>${CHECK_SVG}<span class="settled-pill-txt">${autoPrefix}${esc(clipped)}</span></span>`
      + `<span class="settled-meta">`
      + (timeText ? `<span class="settled-time">${esc(timeText)}</span><span class="settled-dot" aria-hidden="true">·</span>` : "")
      + `<span class="auto-by">Duomu</span>`
      + `<button type="button" class="settled-opts-toggle" data-settled-toggle="${id}" aria-expanded="${isOpen}"><span>${isOpen ? hideOptsLabel : showOptsLabel}</span>${CHEV_SVG}</button>`
      + (canCorrect ? `<button type="button" class="auto-link-btn auto-correct-toggle" data-auto-correct-toggle="${id}" aria-expanded="${corrOpenState}">${correctLabel}</button>` : "")
      + `</span>`
      + `</div>`
      + corrHTML
      + `<div class="settled-tray-wrap" aria-hidden="${!isOpen}"><div class="settled-tray-inner"><div class="settled-tray" aria-label="${esc(t("chat.settledTrayAria", "原全部备选项（只读）"))}"><div class="settled-tray-chips">${chips}</div></div></div></div>`
      + (canCorrect ? `<div class="auto-correct-wrap" aria-hidden="${!corrOpenState}"><div class="auto-correct-tray"><div class="auto-correct-title">${esc(t("chat.autoPickCorrectTitle", "选择新的选项，Duomu 会按纠正请求处理"))}</div><div class="auto-correct-opts">${correctOpts}</div></div></div>`
        + `<p class="auto-note">${note}</p>` : "")
      + `</div>`;
  }

  // A second caller (cancel button, then "write my own") joins the request in
  // flight, so neither goes on before the Hub has answered.
  const cancelInFlight = new Map();
  function requestAutoPickCancel(id, opts) {
    if (!id || cancelledLocal.has(id)) return Promise.resolve(true);
    if (!cancelInFlight.has(id)) {
      cancelInFlight.set(id, sendAutoPickCancel(id, opts).finally(() => cancelInFlight.delete(id)));
    }
    return cancelInFlight.get(id);
  }

  async function sendAutoPickCancel(id, { announce = true } = {}) {
    try {
      await (0, shared.api)("/api/super/auto-pick/cancel", { body: { id } });
      cancelledLocal.add(id);
      crossedNotified.delete(id);
      if (typeof shared.renderSuper === "function") shared.renderSuper({ preserve: true });
      if (announce) (0, shared.toast)(t("chat.autoPickCancelledToast", "已取消代选，这张卡继续等你选择"));
      return true;
    } catch (err) {
      if (err?.status === 409) {
        const msg = err.message ? (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message) : "";
        (0, shared.toast)(msg || t("chat.autoPickSettledConflict", "已经自动选择，无法取消；可以改选"), "attn");
        if (typeof shared.renderSuper === "function") shared.renderSuper({ preserve: true });
      } else {
        const msg = err?.message ? (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message) : "";
        (0, shared.toast)(msg || t("chat.autoPickCancelFailed", "取消代选失败，请重试"), "attn");
      }
      return false;
    }
  }

  async function cancelAutoPick(id, btn) {
    if (btn) { btn.disabled = true; }
    try {
      return await requestAutoPickCancel(id, { announce: true });
    } finally {
      if (btn && btn.isConnected) btn.disabled = false;
    }
  }

  async function correctAutoPick(id, choice, btn, scope = "main") {
    if (!id || !choice) return false;
    const key = "correct:" + id;
    if (actionBusy.has(key)) return false;
    actionBusy.add(key);
    const group = btn?.closest?.(".auto-correct-tray");
    const buttons = group ? [...group.querySelectorAll("button")] : [];
    buttons.forEach((b) => { b.disabled = true; });
    try {
      const res = await (0, shared.api)("/api/super/auto-pick/correct", { body: { id, choice } });
      const at = res?.correction?.at || res?.entry?.auto_pick?.correction?.at || new Date().toISOString();
      correctionLocal.set(id, { choice, at });
      correctOpen.delete(`${scope}:${id}`);
      if (typeof shared.renderSuper === "function") shared.renderSuper({ preserve: true });
      (0, shared.toast)(t("chat.autoPickCorrectedToast", "已提交改选，Duomu 会按新选择处理"));
      return true;
    } catch (err) {
      const msg = err?.message ? (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message) : "";
      (0, shared.toast)(msg || t("chat.autoPickCorrectFailed", "改选失败，请重试"), "attn");
      return false;
    } finally {
      actionBusy.delete(key);
      buttons.forEach((b) => { b.disabled = false; });
    }
  }

  function toggleCorrectPanel(id, scope, btn) {
    const key = `${scope}:${id}`;
    const open = !correctOpen.has(key);
    if (open) correctOpen.add(key); else correctOpen.delete(key);
    const block = btn?.closest?.(".settled-block");
    if (block) {
      block.classList.toggle("is-correct-open", open);
      const panel = block.querySelector(".auto-correct-wrap");
      if (panel) panel.setAttribute("aria-hidden", String(!open));
      btn.setAttribute("aria-expanded", String(open));
    }
    return open;
  }

  // Opening the write box is an explicit takeover: cancel a live countdown so
  // the Hub never auto-fires while the user is typing. Resolves true when the
  // box may open: the countdown was cancelled, or there was none to cancel.
  async function cancelAutoPickOnDraft(id) {
    if (!id || cancelledLocal.has(id)) return true;
    const entries = typeof shared.chatEntries === "function" ? (0, shared.chatEntries)() : [];
    const entry = entries.find((x) => x?.id === id)
      || (typeof shared.topicReaderEntries !== "undefined" ? shared.topicReaderEntries : []).find((x) => x?.id === id);
    const pending = typeof shared.activePending === "function"
      ? (0, shared.activePending)().find((p) => p?.id === id)
      : null;
    const model = autoPickModel(entry, pending, Date.now());
    if (!model || (model.state !== "scheduled" && model.state !== "waiting")) return true;
    return requestAutoPickCancel(id, { announce: false });
  }

  function onAutoPickClick(ev) {
    const target = ev.target;
    if (!target?.closest) return;
    const scope = ev.currentTarget?.id === "run-thread" ? "run" : "main";
    const cancelBtn = target.closest("[data-auto-pick-cancel]");
    if (cancelBtn) {
      ev.preventDefault();
      void cancelAutoPick(cancelBtn.dataset.autoPickCancel, cancelBtn);
      return;
    }
    const toggleBtn = target.closest("[data-auto-correct-toggle]");
    if (toggleBtn) {
      ev.preventDefault();
      toggleCorrectPanel(toggleBtn.dataset.autoCorrectToggle, scope, toggleBtn);
      return;
    }
    const optBtn = target.closest("[data-auto-correct-opt]");
    if (optBtn) {
      ev.preventDefault();
      void correctAutoPick(optBtn.dataset.autoCorrectId, optBtn.dataset.autoCorrectChoice, optBtn, scope);
    }
  }

  function scheduleCrossedRender() {
    if (tickScheduled || typeof shared.renderSuper !== "function") return;
    tickScheduled = true;
    setTimeout(() => {
      tickScheduled = false;
      if (typeof shared.renderSuper === "function") shared.renderSuper({ preserve: true });
    }, 0);
  }

  // Update only the numeric text every second; a crossing re-renders once into the waiting state.
  function tickAutoPickCountdowns() {
    const lines = typeof document !== "undefined" ? document.querySelectorAll("[data-auto-deadline]") : [];
    if (!lines.length) return;
    const now = Date.now();
    for (const line of lines) {
      const deadline = parseAutoPickDeadline(line.dataset.autoDeadline);
      const span = line.querySelector("[data-auto-countdown]");
      if (deadline != null && span) span.textContent = formatAutoPickRemaining(deadline - now);
      if (deadline != null && deadline - now <= 0) {
        const id = line.dataset.autoEntry || "";
        if (id && !crossedNotified.has(id)) {
          crossedNotified.add(id);
          scheduleCrossedRender();
        }
      }
    }
  }

  const mainThread = typeof shared.$ === "function" ? shared.$("#super-thread") : null;
  const runThread = typeof shared.$ === "function" ? shared.$("#run-thread") : null;
  mainThread?.addEventListener?.("click", onAutoPickClick);
  runThread?.addEventListener?.("click", onAutoPickClick);
  if (typeof setInterval === "function") setInterval(tickAutoPickCountdowns, TICK_MS);
});
