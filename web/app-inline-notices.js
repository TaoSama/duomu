// Inline notices are local to the current page. Polls can redraw the same
// notice, but a different incident or a new visit should show it again.
(() => {
  "use strict";
  const dismissed = new Map();
  window.addEventListener("hashchange", () => dismissed.clear());
  document.addEventListener("click", (event) => {
    const button = event.target.closest("[data-notice-close]");
    if (!button) return;
    const banner = button.closest("[data-inline-notice]");
    if (!banner) return;
    event.stopPropagation();
    dismissed.set(button.dataset.noticeClose, button.dataset.noticeState);
    banner.hidden = true;
  }, true);

  globalThis.duomuInlineNotice = (id, state) => {
    const signature = JSON.stringify(state);
    if (dismissed.get(id) !== signature) dismissed.delete(id);
    const { esc } = window.duomuMarkdown;
    const label = esc(DuomuI18n.t("alert.dismissNotice"));
    return {
      hidden: dismissed.has(id),
      button: `<button type="button" class="icon-btn" data-notice-close="${esc(id)}" data-notice-state="${esc(signature)}" aria-label="${label}" title="${label}">${window.duomuIcons.svg("x")}</button>`,
    };
  };
})();
