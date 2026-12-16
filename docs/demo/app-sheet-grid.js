/* Shared spreadsheet tabs, plain grid HTML, and keyboard focus restoration
 * used by both the attachment preview reader (XLSX/CSV) and the Feishu
 * artifact reader. */
(() => {
  "use strict";

  function defaultEsc(value) {
    return String(value == null ? "" : value).replace(/[&<>"']/g, (ch) => ({
      "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
    })[ch]);
  }

  function numToCol(n) {
    let cur = Number(n) || 0, out = "";
    while (cur > 0) {
      const rem = (cur - 1) % 26;
      out = String.fromCharCode(65 + rem) + out;
      cur = Math.floor((cur - 1) / 26);
    }
    return out;
  }

  function sheetTabsHTML(sheets, activeId, { ariaLabel = "", esc = defaultEsc } = {}) {
    const list = Array.isArray(sheets) ? sheets : [];
    if (list.length < 2) return "";
    const cur = String(activeId ?? "");
    const labelAttr = ariaLabel ? ` aria-label="${esc(ariaLabel)}"` : "";
    return `<div class="lk-sheet-tabs" role="tablist"${labelAttr}>${list.map((sh) => {
      const id = String(sh?.id ?? "");
      const on = id === cur;
      const title = sh?.title || id;
      return `<button type="button" role="tab" aria-selected="${on}" class="lk-sheet-tab${on ? " active" : ""}"${on ? "" : ` data-lk-sheet="${esc(id)}"`}>${esc(title)}</button>`;
    }).join("")}</div>`;
  }

  function plainSheetGridHTML(sheet, { emptyNote = "", esc = defaultEsc } = {}) {
    const rows = Array.isArray(sheet?.rows) ? sheet.rows : [];
    const maxCols = rows.reduce((m, r) => Math.max(m, Array.isArray(r) ? r.length : 0), 0);
    if (!rows.length || !maxCols) {
      return `<p class="fv-note muted">${esc(emptyNote)}</p>`;
    }
    const cols = `<colgroup><col style="width:44px">${Array.from({ length: maxCols }, () => `<col style="width:136px">`).join("")}</colgroup>`;
    const thead = `<thead><tr><th></th>${Array.from({ length: maxCols }, (_, c) => `<th>${numToCol(c + 1)}</th>`).join("")}</tr></thead>`;
    const tbody = `<tbody>${rows.map((row, r) => {
      const cells = Array.from({ length: maxCols }, (_, c) => {
        const val = String((row && row[c]) ?? "");
        const num = val !== "" && /^-?\d+(?:,\d{3})*(?:\.\d+)?%?$/.test(val.trim());
        return `<td><div class="lk-cell${num ? " num" : ""}">${esc(val)}</div></td>`;
      }).join("");
      return `<tr><th class="lk-coord">${r + 1}</th>${cells}</tr>`;
    }).join("")}</tbody>`;
    const width = 44 + maxCols * 136;
    return `<div class="lk-grid-scroll"><table class="lk-grid" style="width:${width}px" aria-label="${esc(sheet.name || "Sheet")}">${cols}${thead}${tbody}</table></div>`;
  }

  function hasSheetTabFocus(container, doc = globalThis.document) {
    const active = doc?.activeElement;
    if (!active || !container || (typeof container.contains === "function" && !container.contains(active))) {
      return false;
    }
    return !!(active.closest?.(".lk-sheet-tab") || active.dataset?.lkSheet || active.classList?.contains?.("lk-sheet-tab"));
  }

  function restoreSheetTabFocus(container, hadFocus) {
    if (!hadFocus || !container) return false;
    const activeTab = container.querySelector?.('.lk-sheet-tab.active[role="tab"]');
    if (activeTab && typeof activeTab.focus === "function") {
      activeTab.focus({ preventScroll: true });
      return true;
    }
    return false;
  }

  function handleSheetTabKeydown(event, container, onSelect) {
    if (!event || !container || typeof onSelect !== "function") return false;
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return false;
    const tab = event.target?.closest?.('.lk-sheet-tab[role="tab"]');
    if (!tab || (typeof container.contains === "function" && !container.contains(tab))) return false;
    const tabs = [...(container.querySelectorAll?.('.lk-sheet-tab[role="tab"]') || [])];
    if (tabs.length < 2) return false;
    const idx = tabs.indexOf(tab);
    if (idx < 0) return false;
    event.preventDefault();
    const nextIdx = event.key === "Home" ? 0
      : event.key === "End" ? tabs.length - 1
        : (idx + (event.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
    if (nextIdx === idx) return true;
    const nextTab = tabs[nextIdx];
    const nextId = nextTab?.getAttribute?.("data-lk-sheet") ?? nextTab?.dataset?.lkSheet ?? "";
    if (nextId !== "") onSelect(nextId);
    return true;
  }

  function bindSheetTabs(container, onSelect) {
    if (!container || typeof onSelect !== "function") return;
    const tabs = container.querySelectorAll?.('.lk-sheet-tab[role="tab"]') || [];
    for (const btn of tabs) {
      const id = btn.getAttribute?.("data-lk-sheet") ?? btn.dataset?.lkSheet ?? "";
      if (id !== "") {
        btn.addEventListener?.("click", () => onSelect(id));
      }
      btn.addEventListener?.("keydown", (event) => handleSheetTabKeydown(event, container, onSelect));
    }
  }

  const api = {
    numToCol,
    sheetTabsHTML,
    plainSheetGridHTML,
    hasSheetTabFocus,
    restoreSheetTabFocus,
    handleSheetTabKeydown,
    bindSheetTabs,
  };
  globalThis.duomuSheetGrid = api;
  if (typeof module === "object" && module.exports) module.exports = api;
})();
