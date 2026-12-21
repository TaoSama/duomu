duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderShortcuts() { return renderShortcuts; },
    get refreshShortcutDialog() { return refreshShortcutDialog; },
    get closeShortcutDialog() { return closeShortcutDialog; },
  };

  const t = (key) => globalThis.DuomuI18n.t(key);
  const settingsBody = shared.$("#shortcuts-body");
  const dialog = shared.$("#shortcuts-dialog");
  const dialogBody = dialog.querySelector(".sheet-body");
  let mac = /Mac|iPhone|iPad/.test(navigator.platform);

  function groups() {
    const mod = mac ? "⌘" : "Ctrl";
    const shift = mac ? "⇧" : "Shift";
    const alt = mac ? "⌥" : "Alt";
    const options = (keys) => keys.map((key) => [key]);
    const select = [["↑"], ["↓"], ["Home"], ["End"]];
    const zoom = options(["+", "−", "0"]);
    return [
      ["search", "search", [
        ["mainSearch", [[mod, "K"]]],
        ["togglePalette", [[mod, "K"]]],
        ["openPalette", [["/"]]],
        ["globalSearch", [[shift, mod, "F"]]],
        ["sessionSearch", [[mod, "F"]]],
        ["searchResults", options(["↑", "↓", "Enter"]), " "],
        ["newTab", [[mod, t("shortcuts.click")]]],
      ]],
      ["chat", "messages-square", [
        ["send", [shared.prefs.sendKey() === "mod" ? [mod, "Enter"] : ["Enter"]]],
        ["newline", [[shift, "Enter"]]],
        ["history", options(["↑", "↓"])],
        ["slash", [["/"]]],
        ["mentions", [["@"]]],
        ["templates", [[":"]]],
        ["submit", [[mod, "Enter"]]],
        ["sendQuestion", [["Enter"]]],
      ]],
      ["media", "terminal", [
        ["terminalSend", [["Ctrl", "Enter"]]],
        ["agySend", [[alt, "M"]]],
        ["zoom", zoom],
        ["mapZoom", zoom],
        ["imageStep", options(["←", "→"])],
        ["imageHistory", [[mod, "Z"], mac ? [shift, mod, "Z"] : [mod, "Y"]], " / ", mac ? "imageHistory" : "imageHistoryWin"],
        ["messageMenu", [[shift, "F10"]]],
      ]],
      ["navigation", "panel-left", [
        ["dismiss", [["Esc"]]],
        ["resizeDock", options(["←", "→", "Home", "End", "Enter"]), " "],
        ["picker", select, " "],
        ["footerMenu", select, " "],
        ["heatmap", options(["←", "→", "↑", "↓"]), " "],
        ["mapNode", options(["←", "→"])],
        ["fileLine", options(["↑", "↓"])],
      ]],
    ];
  }

  function renderShortcuts(body) {
    const esc = shared.esc;
    const scrollTop = body.scrollTop;
    const focus = body.contains(document.activeElement) ? document.activeElement.dataset.shortcutPlatform : null;
    const platform = (id, label) => {
      const on = mac === (id === "mac");
      return `<button type="button" data-shortcut-platform="${id}" aria-pressed="${on}"${on ? ' class="on"' : ""}>${label}</button>`;
    };
    const keycaps = (keys) => `<span class="shortcut-combo">${keys.map((key) => `<kbd class="shortcut-key">${esc(key)}</kbd>`).join("<span>+</span>")}</span>`;
    const row = ([action, keys, separator = " / ", scope = action]) => `<li class="shortcut-row">
      <span class="shortcut-action">${esc(t("shortcuts." + action))}</span>
      <span class="shortcut-keys">${keys.map(keycaps).join(separator.trim() ? "<span>/</span>" : "")}</span>
      <span class="shortcut-scope">${esc(t("shortcuts." + scope + ".scope"))}</span>
    </li>`;
    body.innerHTML = `<div class="shortcut-board">
      <div class="seg shortcut-platform" role="group" aria-label="${esc(t("shortcuts.platform"))}">${platform("mac", "Mac (⌘)")}${platform("win", "Win / Linux (Ctrl)")}</div>
      <div class="shortcut-grid">${groups().map(([name, icon, rows]) => `<section class="card">
        <h3 class="card-h">${shared.cardTitle(icon, esc(t("shortcuts." + name)))}</h3>
        <ul>${rows.map(row).join("")}</ul>
      </section>`).join("")}</div>
    </div>`;
    if (focus) body.querySelector(`[data-shortcut-platform="${focus}"]`).focus({ preventScroll: true });
    body.scrollTop = scrollTop;
  }

  function refreshShortcutDialog() {
    if (dialog.open) renderShortcuts(dialogBody);
  }

  for (const body of [settingsBody, dialogBody]) body.addEventListener("click", (event) => {
    const platform = event.target.closest("[data-shortcut-platform]");
    if (!platform) return;
    mac = platform.dataset.shortcutPlatform === "mac";
    renderShortcuts(body);
    const other = body === settingsBody ? dialogBody : settingsBody;
    if (other.childElementCount) renderShortcuts(other);
  });

  function closeShortcutDialog() {
    if (dialog.open) dialog.close();
  }

  // Keep Escape local to the top modal. The native close restores prior focus.
  dialog.addEventListener("keydown", (event) => {
    if (event.key === "Escape") event.stopPropagation();
  });
  dialog.addEventListener("click", (event) => {
    if (event.target === dialog) closeShortcutDialog();
  });
  window.addEventListener("keydown", (event) => {
    // Shift can be needed to type '?' on a physical keyboard.
    if (event.key !== "?" || event.defaultPrevented || event.isComposing || event.repeat ||
        event.ctrlKey || event.altKey || event.metaKey || shared.$("#app").hidden) return;
    if (event.composedPath().some((el) => el.isContentEditable || el.matches?.("input, textarea, select, [role=textbox]"))) return;
    if (shared.$("dialog:modal") || [...shared.$$('[aria-modal="true"]')].some((el) => el.getClientRects().length > 0)) return;
    event.preventDefault();
    renderShortcuts(dialogBody);
    dialog.showModal();
    dialogBody.scrollTop = 0;
  });
});
