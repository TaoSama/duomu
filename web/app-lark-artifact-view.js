/* Feishu artifact reader pure HTML builders. Every dynamic value is escaped
 * through collieLarkCore; XML body goes through the allow-list sanitizer and
 * is never assigned from raw markup. */
(() => {
  "use strict";
  const C = globalThis.collieLarkCore;
  if (!C) return;

  function createLarkView({ tx, svg }) {
    function kindLabel(tab) {
      return C.kindLabel(tab.format === "csv" ? "sheet" : tab.kind, tx) || tx("larkReader.kindDoc", "飞书文档");
    }

    function tabTitle(tab) {
      return tab.title || tab.response?.title || tab.response?.location?.sheet_title ||
        tx("larkReader.untitled", "飞书内容");
    }

    function tabsHTML(state) {
      if (state.keys.length < 1) return "";
      return state.keys.map((key) => {
        const tab = state.tabs.find((t) => t.key === key);
        if (!tab) return "";
        const active = key === state.activeKey;
        // The same Feishu artwork as the inbox and the chat's link cards.
        const icon = globalThis.collieLarkDocIcons?.svg(tab.kind || (tab.format === "csv" ? "sheet" : "docx")) || "";
        const label = tabTitle(tab);
        return `<span class="lk-tab${active ? " active" : ""}">
          <button type="button" class="lk-tab-name" role="tab" tabindex="${active ? "0" : "-1"}" aria-selected="${active}" data-lk-tab="${C.esc(key)}" title="${C.esc(label)}">${icon}<span class="lk-tab-label">${C.esc(label)}</span></button>
          <button type="button" class="lk-tab-x" data-lk-tab-x="${C.esc(key)}" aria-label="${C.esc(tx("larkReader.closeTab", "关闭标签 {name}", { name: label }))}">${svg("x")}</button>
        </span>`;
      }).join("");
    }

    function sheetHTML(tab) {
      const res = tab.response;
      const model = C.buildSheetModel(res);
      const selected = tab.cell || model.selected;
      const head = model.columns.map((col) => col.kind === "gap"
        ? `<th scope="col" class="lk-gap" title="${C.esc(col.title)}" aria-label="${C.esc(col.title)}">…</th>`
        : `<th scope="col" class="lk-coord">${C.esc(col.letter)}</th>`).join("");
      const body = model.rows.map((row) => {
        if (row.kind === "rowgap") {
          const span = model.columns.length + 1;
          return `<tr class="lk-rowgap"><td colspan="${span}">${C.esc(tx("larkReader.rowGap", "省略行 {range}", { range: row.label }))}</td></tr>`;
        }
        const cells = model.columns.map((col) => {
          if (col.kind === "gap") return `<td class="lk-gap" aria-label="${C.esc(col.title)}">…</td>`;
          const value = row.cells.get(col.letter) ?? "";
          const key = C.cellKey(col.letter, row.num);
          const isSel = key === selected;
          const numeric = value !== "" && !Number.isNaN(Number(String(value).replace(/,/g, "")));
          // A button-like cell rather than a <button>, so its text can be selected and quoted.
          return `<td><div role="button" tabindex="0" class="lk-cell${numeric ? " num" : ""}" id="lk-cell-${C.esc(key)}"
            data-lk-cell="${C.esc(key)}" aria-pressed="${isSel}" aria-label="${C.esc(`${key} ${value}`)}">${C.esc(value)}</div></td>`;
        }).join("");
        return `<tr><th scope="row" class="lk-coord">${row.num}</th>${cells}</tr>`;
      }).join("");
      const loc = res.location || {};
      const rangeText = loc.actual_range || loc.requested_range || "";
      const truncated = res.truncated
        ? `<p class="lk-truncated">${tx("larkReader.truncated", "内容较长，仅显示已返回的范围，请缩小分享范围后重新读取。")}</p>` : "";
      return `<section class="lk-sheet">
        <div class="lk-sheet-name"><span>${C.esc(loc.sheet_title || model.sheetTitle || tx("larkReader.sheet", "工作表"))}</span>
          <small>${C.esc(rangeText)} · ${tx("larkReader.readonly", "只读")}</small></div>
        <div class="lk-sheet-location"><strong class="lk-coord" data-lk-current-cell>${C.esc(selected || "—")}</strong>
          <small class="lk-coord" data-lk-cell-value></small></div>
        <div class="lk-grid-scroll" data-lk-grid>
          <table class="lk-grid" aria-label="${C.esc(loc.sheet_title || "sheet")}">
            <thead><tr><th aria-label="row"></th>${head}</tr></thead>
            <tbody>${body}</tbody>
          </table>
        </div></section>
        <p class="lk-sheet-note">${tx("larkReader.coordNote", "按分享中的真实行列坐标渲染，省略的列以间隔标记表示。")}</p>${truncated}`;
    }

    function docHTML(tab) {
      const res = tab.response;
      const embedBlocks = new Set();
      for (const child of res.embedded_sheets || []) {
        const block = child.location?.block_id || child.parent?.block_id;
        if (block) embedBlocks.add(block);
      }
      const html = C.xmlToSafeHTML(res.content, {
        icon: svg,
        t: (k, zh) => tx(k, zh),
        embedBlocks,
      });
      const truncated = res.truncated ? `<p class="lk-truncated">${tx("larkReader.truncated", "内容较长，仅显示已返回的范围。")}</p>` : "";
      return `<h1 class="lk-doc-title">${C.esc(tabTitle(tab))}</h1>
        <div class="lk-doc">${html}</div>${truncated}`;
    }

    function sourceBox(tab) {
      const src = tab.source;
      if (src?.kind === "message" && src.conv && src.messageId) {
        return `<section class="lk-source" aria-label="${C.esc(tx("larkReader.source", "来源"))}">
          <div class="lk-source-head">${svg("message-square-text")}<strong>${tx("larkReader.sourceMessage", "来源消息")}</strong></div>
          <button type="button" class="lk-source-btn" data-lk-source-jump>${svg("search")}${tx("larkReader.locateMessage", "在会话中定位来源消息")}</button>
          <p class="lk-source-status" data-lk-source-status role="status"></p></section>`;
      }
      return "";
    }

    function errorHTML(state, inline = false) {
      const err = state.error || {};
      const map = {
        401: ["larkReader.errLogin", "飞书授权已失效，请重新登录飞书后重试。"],
        403: ["larkReader.errForbidden", "当前飞书用户无权读取此内容。"],
        404: ["larkReader.errMissing", "飞书内容不存在或已删除。"],
        409: ["larkReader.errAuth", "飞书授权需要更新，请重新授权后重试。"],
      };
      const [k, zh] = map[err.status] || ["larkReader.errGeneric", "读取飞书内容失败，请稍后重试。"];
      return `<div class="lk-error${inline ? " lk-error-inline" : ""}" role="alert">
        <p>${C.esc(tx(k, zh))}</p>
        <p class="lk-error-msg">${C.esc(err.message || "")}</p>
        <button type="button" class="btn small" data-lk-retry>${C.esc(tx("common.retry", "重试"))}</button></div>`;
    }

    return { kindLabel, tabTitle, tabsHTML, sheetHTML, docHTML, sourceBox, errorHTML };
  }

  globalThis.collieLarkView = { createLarkView };
  if (typeof module !== "undefined" && module.exports) module.exports = globalThis.collieLarkView;
})();
