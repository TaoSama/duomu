/* Feishu artifact reader pure HTML builders. Every dynamic value is escaped
 * through duomuLarkCore; XML body goes through the allow-list sanitizer and
 * is never assigned from raw markup. */
(() => {
  "use strict";
  const C = globalThis.duomuLarkCore;
  if (!C) return;

  function createLarkView({ tx, svg }) {
    function kindLabel(tab) {
      return C.kindLabel(tab.format === "csv" ? "sheet" : tab.kind, tx) || tx("larkReader.kindDoc", "飞书文档");
    }

    function readableSheetTitle(title, id) {
      return title && title !== id ? title : "";
    }

    function tabTitle(tab) {
      const res = tab.response;
      const loc = res?.location;
      if (tab.kind === "sheet" || tab.format === "csv") {
        return [tab.title, res?.title].find((title) => title && title !== loc?.sheet_id) ||
          readableSheetTitle(loc?.sheet_title, loc?.sheet_id) || tx("larkReader.sheet", "工作表");
      }
      return tab.title || res?.title || C.docTitle?.(res?.content) || tx("larkReader.untitled", "飞书内容");
    }

    function tabSubtitle(tab) {
      const sheet = readableSheetTitle(tab.response?.location?.sheet_title, tab.response?.location?.sheet_id);
      return kindLabel(tab) + (sheet ? ` · ${sheet}` : "");
    }

    function tabsHTML(state) {
      if (state.keys.length < 1) return "";
      return state.keys.map((key) => {
        const tab = state.tabs.find((t) => t.key === key);
        if (!tab) return "";
        const active = key === state.activeKey;
        // The same Feishu artwork as the inbox and the chat's link cards.
        const icon = globalThis.duomuLarkDocIcons?.svg(tab.kind || (tab.format === "csv" ? "sheet" : "docx")) || "";
        const label = tabTitle(tab);
        return `<span class="lk-tab${active ? " active" : ""}">
          <button type="button" class="lk-tab-name" role="tab" tabindex="${active ? "0" : "-1"}" aria-selected="${active}" data-lk-tab="${C.esc(key)}" title="${C.esc(label)}">${icon}<span class="lk-tab-label">${C.esc(label)}</span></button>
          <button type="button" class="lk-tab-x" data-lk-tab-x="${C.esc(key)}" aria-label="${C.esc(tx("larkReader.closeTab", "关闭标签 {name}", { name: label }))}">${svg("x")}</button>
        </span>`;
      }).join("");
    }

    // Without the sheet module (or its data) the grid falls back to plain cells.
    const plainLook = { styled: false, frozenRows: 0, colWidth: () => 100, rowHeight: () => 0,
      merge: () => null, covered: () => false, cell: () => null, filtered: () => false };

    function sheetTabsHTML(res) {
      const sheets = (Array.isArray(res.sheets) ? res.sheets : []).map((sheet) => ({
        ...sheet,
        title: readableSheetTitle(sheet.title, sheet.id) || tx("larkReader.sheet", "工作表"),
      }));
      const current = res.location?.sheet_id || "";
      return globalThis.duomuSheetGrid.sheetTabsHTML(sheets, current, { esc: C.esc });
    }

    function sheetHTML(tab, embedBlock = "") {
      const res = tab.response;
      const model = C.buildSheetModel(res);
      const look = C.sheetLook ? C.sheetLook(res) : plainLook;
      const selected = tab.cell || model.selected;
      const cols = model.columns.map((col) => (col.kind === "gap" ? 34 : look.colWidth(col.letter)));
      const colgroup = `<colgroup><col style="width:46px">${cols.map((w) => `<col style="width:${w}px">`).join("")}</colgroup>`;
      const tableWidth = 46 + cols.reduce((a, b) => a + b, 0);
      const head = model.columns.map((col) => col.kind === "gap"
        ? `<th scope="col" class="lk-gap" title="${C.esc(col.title)}" aria-label="${C.esc(col.title)}">…</th>`
        : `<th scope="col" class="lk-coord">${C.esc(col.letter)}</th>`).join("");
      const body = model.rows.map((row) => {
        if (row.kind === "rowgap") {
          const span = model.columns.length + 1;
          return `<tr class="lk-rowgap"><td colspan="${span}">${C.esc(tx("larkReader.rowGap", "省略行 {range}", { range: row.label }))}</td></tr>`;
        }
        const height = look.rowHeight(row.num);
        const frozen = row.num <= look.frozenRows && row.num === 1 ? " lk-frozen" : "";
        const cells = model.columns.map((col) => {
          if (col.kind === "gap") return `<td class="lk-gap" aria-label="${C.esc(col.title)}">…</td>`;
          const key = C.cellKey(col.letter, row.num);
          if (look.covered(key)) return "";
          const value = row.cells.get(col.letter) ?? "";
          const isSel = key === selected;
          const st = look.cell(key);
          const numeric = value !== "" && !Number.isNaN(Number(String(value).replace(/,/g, "")));
          const own = C.sheetCellLook ? C.sheetCellLook(st) : { cls: "", style: "" };
          const filtered = look.filtered(col.letter, row.num);
          if (filtered) own.cls = `${own.cls} lk-filtered`.trim();
          const merge = look.merge(key);
          const spans = merge ? `${merge.colspan > 1 ? ` colspan="${merge.colspan}"` : ""}${merge.rowspan > 1 ? ` rowspan="${merge.rowspan}"` : ""}` : "";
          const content = C.sheetCellContent ? C.sheetCellContent(value, st) : C.esc(value);
          const clip = height ? ` style="max-height:${height}px"` : "";
          // A button-like cell rather than a <button>, so its text can be selected and quoted.
          return `<td${spans}${own.cls ? ` class="${own.cls}"` : ""}${own.style ? ` style="${own.style}"` : ""}><div role="button" tabindex="0" class="lk-cell${numeric && !st?.ha ? " num" : ""}" ${embedBlock ? "" : `id="lk-cell-${C.esc(key)}"`}
            data-lk-cell="${C.esc(key)}" aria-pressed="${isSel}" aria-label="${C.esc(`${key} ${value}`)}"${clip}>${content}</div>${filtered ? `<span class="lk-filter-btn" aria-hidden="true"></span>` : ""}</td>`;
        }).join("");
        return `<tr class="${frozen.trim()}"${height ? ` style="height:${height}px"` : ""}><th scope="row" class="lk-coord">${row.num}</th>${cells}</tr>`;
      }).join("");
      const loc = res.location || {};
      const rangeText = loc.actual_range || loc.requested_range || "";
      const sheetTitle = readableSheetTitle(loc?.sheet_title, loc?.sheet_id) || tx("larkReader.sheet", "工作表");
      const expand = embedBlock
        ? `<button type="button" class="btn small lk-embed-open" data-lk-embed-open="${C.esc(embedBlock)}">${C.esc(tx("larkReader.embedOpen", "展开表格"))}</button>`
        : "";
      const truncated = res.truncated
        ? `<p class="lk-truncated">${tx("larkReader.truncated", "内容较长，仅显示已返回的范围，请缩小分享范围后重新读取。")}</p>` : "";
      return `<section class="lk-sheet${look.styled ? " lk-sheet-styled" : ""}">
        <div class="lk-sheet-name"><span>${C.esc(sheetTitle)}</span>
          <small>${C.esc(rangeText)} · ${tx("larkReader.readonly", "只读")}</small>${expand}</div>
        ${embedBlock ? "" : sheetTabsHTML(res)}
        <div class="lk-sheet-location"><strong class="lk-coord" data-lk-current-cell>${C.esc(selected || "—")}</strong>
          <small class="lk-coord" data-lk-cell-value></small></div>
        <div class="lk-grid-scroll" data-lk-grid${embedBlock ? ` tabindex="0" role="region" aria-label="${C.esc(sheetTitle)}"` : ""}>
          <table class="lk-grid" style="width:${tableWidth}px" aria-label="${C.esc(sheetTitle)}">
            ${colgroup}<thead><tr><th aria-label="row"></th>${head}</tr></thead>
            <tbody>${body}</tbody>
          </table>
        </div></section>
        ${embedBlock ? "" : `<p class="lk-sheet-note">${tx("larkReader.coordNote", "按分享中的真实行列坐标渲染，省略的列以间隔标记表示。")}</p>`}${truncated}`;
    }

    // Images and whiteboards come through the hub, which only serves media
    // from documents it has read.
    const mediaURL = (token, type) =>
      `/api/super/lark-artifact/media?type=${encodeURIComponent(type)}&token=${encodeURIComponent(token)}`;

    function tocHTML(outline) {
      if (outline.length < 2) return "";
      const top = Math.min(...outline.map((h) => h.level));
      const items = outline.map((h) => `<li style="--lk-toc-depth:${Math.min(h.level - top, 4)}">` +
        `<button type="button" data-lk-toc="${C.esc(h.id)}" title="${C.esc(h.text)}">${C.esc(h.text)}</button></li>`).join("");
      const label = C.esc(tx("larkReader.toc", "目录"));
      // The side outline shows when the reader is wide; narrow readers fold it.
      return `<nav class="lk-toc lk-toc-side" aria-label="${label}"><ol>${items}</ol></nav>` +
        `<details class="lk-toc lk-toc-fold"><summary>${label}</summary><ol>${items}</ol></details>`;
    }

    // Owner and last change under the title, filled in by the lookup; the
    // row keeps its height while empty so the body does not move.
    function docMetaHTML(res) {
      if (!/^[A-Za-z0-9_-]{1,128}$/.test(res.document_id || "")) return "";
      const rev = Number.isFinite(Number(res.revision_id)) ? Math.max(0, Math.trunc(Number(res.revision_id))) : 0;
      const revAttr = rev > 0 ? ` data-lk-doc-rev="${rev}"` : "";
      return `<div class="lk-doc-meta" data-lk-doc-meta="${C.esc(res.document_id)}"${revAttr}></div>`;
    }

    function docHTML(tab) {
      const res = tab.response;
      const embedBlocks = new Map();
      for (const child of res.embedded_sheets || []) {
        const block = child.location?.block_id || child.parent?.block_id;
        if (block) embedBlocks.set(block, child);
      }
      let host = "";
      try { host = new URL(res.url || "").hostname; } catch { host = ""; }
      const html = C.xmlToSafeHTML(res.content, {
        icon: svg,
        t: (k, zh) => tx(k, zh),
        embeddedSheet(block) {
          const child = embedBlocks.get(block);
          return child ? sheetHTML({ response: child }, block) : "";
        },
        htmlBlocks: res.html_blocks,
        tableMeta: res.table_meta,
        host,
        docURL: res.browser_url || res.url || "",
        media: mediaURL,
      });
      const title = C.docTitle(res.content) || tabTitle(tab);
      const truncated = res.truncated ? `<p class="lk-truncated">${tx("larkReader.truncated", "内容较长，仅显示已返回的范围。")}</p>` : "";
      return `<div class="lk-doc-layout">${tocHTML(C.docOutline(res.content))}
        <article class="lk-doc-main"><h1 class="lk-doc-title">${C.esc(title)}</h1>${docMetaHTML(res)}
        <div class="lk-doc">${html}</div>${truncated}</article></div>`;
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

    const TECHNICAL_ERR = /^(?:read[- ]failed|bad-response|failed to fetch|load failed|networkerror\b.*|invalid json response|http \d{3}|bad gateway|service unavailable|gateway timeout|internal server error|forbidden|not found|unauthorized|conflict)$/i;
    const normCopy = (text) => String(text || "").trim().replace(/[。.!！]+$/, "");

    function formatUserDesc(key, zh, userName) {
      const marker = "__LK_USER__";
      const templ = String(tx(key, zh, { user: marker })).replace("{user}", marker);
      return C.esc(templ).replace(marker, `<strong>${C.esc(userName)}</strong>`);
    }

    function permErrorHTML(err, inline) {
      const pa = err.permissionApply || {};
      const form = err.permForm || { perm: "view", remark: "", submitting: false, reapplying: false, error: "" };
      const applied = pa.applied && !form.reapplying ? pa.applied : null;
      const userName = String(pa.user_name || "").trim();
      const shareMeta = C.requestShareMeta?.(err.request);
      const urls = shareMeta ? C.resolveShareURLs(null, shareMeta) : null;
      const openURL = urls && C.isLarkURL(urls.browser || urls.url || "") ? (urls.browser || urls.url) : "";
      const openBtn = openURL
        ? `<a class="btn small" href="${C.esc(openURL)}" target="_blank" rel="noopener noreferrer" data-lk-error-open>${svg("external-link")}<span>${C.esc(tx("larkReader.openInLark", "在飞书中打开"))}</span></a>`
        : "";
      const desc = applied
        ? (userName
          ? formatUserDesc("larkReader.noPermAppliedDescUser", "当前飞书账号为 {user}，已向文档所有者提交权限申请", userName)
          : C.esc(tx("larkReader.noPermAppliedDescAnon", "已向文档所有者提交权限申请")))
        : (userName
          ? formatUserDesc("larkReader.noPermDescUser", "当前飞书账号为 {user}，你可以向文档所有者申请权限", userName)
          : C.esc(tx("larkReader.noPermDescAnon", "当前飞书用户无权读取此内容，你可以向文档所有者申请权限")));
      let cardHTML = "";
      let footHTML = "";
      if (applied) {
        const permDone = applied.perm === "edit"
          ? tx("larkReader.permAppliedEdit", "已申请编辑权限")
          : tx("larkReader.permAppliedView", "已申请阅读权限");
        const remarkRow = applied.remark
          ? `<p class="lk-perm-done-remark">${C.esc(tx("larkReader.permAppliedRemark", "备注：{remark}", { remark: applied.remark }))}</p>`
          : "";
        cardHTML = `<div class="lk-perm-card">
          <div class="lk-perm-done-head">${svg("circle-check")}<span>${C.esc(permDone)}</span></div>
          ${remarkRow}
          <p class="lk-perm-done-hint">${C.esc(tx("larkReader.permAppliedHint", "审批通过后，点击下方重试即可在阅读器中打开。"))}</p>
          <button type="button" class="btn primary block" data-lk-retry>${C.esc(tx("common.retry", "重试"))}</button>
        </div>`;
        footHTML = `<button type="button" class="btn small" data-lk-perm-reapply>${C.esc(tx("larkReader.permReapply", "再次申请"))}</button>${openBtn}`;
      } else {
        const perm = form.perm === "edit" ? "edit" : "view";
        const busy = !!form.submitting;
        const dis = busy ? " disabled" : "";
        const errRow = form.error ? `<p class="lk-perm-err" role="alert">${C.esc(form.error)}</p>` : "";
        cardHTML = `<div class="lk-perm-card">
          <div class="lk-perm-level">
            <label class="lk-perm-label" for="lk-perm-select">${C.esc(tx("larkReader.permApplyPrefix", "申请"))}</label>
            <select id="lk-perm-select" class="lk-perm-select" data-lk-perm-select${dis}>
              <option value="view"${perm === "view" ? " selected" : ""}>${C.esc(tx("larkReader.permView", "阅读权限"))}</option>
              <option value="edit"${perm === "edit" ? " selected" : ""}>${C.esc(tx("larkReader.permEdit", "编辑权限"))}</option>
            </select>
          </div>
          <input type="text" class="lk-perm-remark" data-lk-perm-remark maxlength="200" autocomplete="off"
            placeholder="${C.esc(tx("larkReader.permRemarkPlaceholder", "添加备注（选填）"))}" value="${C.esc(form.remark || "")}"${dis}>
          ${errRow}
          <button type="button" class="btn primary block" data-lk-perm-submit${busy ? ' disabled aria-busy="true"' : ""}>${C.esc(busy ? tx("larkReader.permSubmitting", "申请中…") : tx("larkReader.permSubmit", "申请"))}</button>
        </div>`;
        footHTML = `<button type="button" class="btn small" data-lk-retry>${C.esc(tx("common.retry", "重试"))}</button>${openBtn}`;
      }
      return `<div class="lk-error lk-perm${inline ? " lk-error-inline" : ""}" role="${applied ? "status" : "alert"}">
        <div class="lk-perm-ico" aria-hidden="true">${svg("lock")}</div>
        <p class="lk-perm-title">${C.esc(tx("larkReader.noPermTitle", "没有权限访问"))}</p>
        <p class="lk-perm-desc">${desc}</p>
        ${cardHTML}
        <div class="lk-perm-foot">${footHTML}</div>
      </div>`;
    }

    function errorHTML(state, inline = false) {
      const err = state.error || {};
      if (err.status === 403 && (err.code === "permission_denied" || err.permissionApply?.supported)) {
        return permErrorHTML(err, inline);
      }
      const map = {
        401: ["larkReader.errLogin", "飞书登录已失效", "larkReader.errLoginHint", "请在运行飞书扩展的电脑上重新登录飞书后再试。", false],
        403: ["larkReader.errForbidden", "当前飞书用户无权读取此内容", "larkReader.errForbiddenHint", "可在飞书中打开此内容并申请查看权限，获批后再试。", true],
        404: ["larkReader.errMissing", "飞书内容不存在或已删除", "larkReader.errMissingHint", "文档可能已删除、移动或链接已失效，可在飞书中核对原链接。", true],
        409: ["larkReader.errAuth", "飞书授权需要更新", "larkReader.errAuthHint", "请在运行飞书扩展的电脑上重新完成飞书用户授权后再试。", false],
        413: ["larkReader.errTooLarge", "飞书内容过大，无法一次读取", "larkReader.errTooLargeHint", "可缩小分享范围后重试，或直接在飞书中打开查看。", true],
        422: ["larkReader.errUnsupported", "暂不支持在阅读器中读取此链接", "larkReader.errUnsupportedHint", "可直接在飞书中打开查看原内容。", true],
        503: ["larkReader.errUnavailable", "飞书内容暂时无法读取", "larkReader.errUnavailableHint", "也可直接在飞书中打开查看。", false],
      };
      const [titleKey, titleZh, hintKey, hintZh, openPrimary] = map[err.status] ||
        ["larkReader.errGeneric", "读取飞书内容失败", "larkReader.errGenericHint", "请稍后重试，或直接在飞书中打开查看。", false];
      const title = tx(titleKey, titleZh);
      const hint = tx(hintKey, hintZh);
      const rawMsg = String(err.message || "").trim();
      const showDetail = rawMsg && !TECHNICAL_ERR.test(rawMsg) &&
        normCopy(rawMsg) !== normCopy(title) && normCopy(rawMsg) !== normCopy(hint);
      const shareMeta = C.requestShareMeta?.(err.request);
      const urls = shareMeta ? C.resolveShareURLs(null, shareMeta) : null;
      const openURL = urls && C.isLarkURL(urls.browser || urls.url || "") ? (urls.browser || urls.url) : "";
      const openBtn = openURL
        ? `<a class="btn small${openPrimary ? " primary" : ""}" href="${C.esc(openURL)}" target="_blank" rel="noopener noreferrer" data-lk-error-open>${svg("external-link")}<span>${C.esc(tx("larkReader.openInLark", "在飞书中打开"))}</span></a>`
        : "";
      const retryBtn = `<button type="button" class="btn small" data-lk-retry>${C.esc(tx("common.retry", "重试"))}</button>`;
      const actions = openPrimary ? openBtn + retryBtn : retryBtn + openBtn;
      const bodyCopy = showDetail
        ? `<p class="lk-error-msg">${C.esc(rawMsg)}</p><p class="lk-error-hint">${C.esc(hint)}</p>`
        : `<p class="lk-error-msg">${C.esc(hint)}</p>`;
      return `<div class="lk-error${inline ? " lk-error-inline" : ""}" role="alert">
        <p class="lk-error-title">${C.esc(title)}</p>
        ${bodyCopy}
        <div class="lk-error-actions">${actions}</div></div>`;
    }

    return { kindLabel, tabTitle, tabSubtitle, tabsHTML, sheetHTML, docHTML, sourceBox, errorHTML };
  }

  globalThis.duomuLarkView = { createLarkView };
  if (typeof module !== "undefined" && module.exports) module.exports = globalThis.duomuLarkView;
})();
