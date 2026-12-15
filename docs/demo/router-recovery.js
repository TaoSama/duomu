/* Router recovery presentation shared by the main chat and the topic reader.
   Hub-side recoverable notices all carry the SWITCH_RETRY_MARKER hint (see
   formatRouterErrorNotice in internal/collie); keeping the marker check and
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

  window.duomuRouterRecovery = {
    SWITCH_RETRY_MARKER,
    hasSwitchRetryHint,
    switchRetryButton,
    linkEventText,
    recoveryEventRow,
  };
})();
