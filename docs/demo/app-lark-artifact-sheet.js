/* Feishu spreadsheet look for the reader's grid: column widths, row heights,
 * merges and frozen rows from the hub's sheet_style.layout, and each cell's
 * fill, ink, weight, alignment, dropdown chips, @mentions and links from
 * sheet_style.cells, with note corners and the filter buttons on the first
 * row of sheet_style.filter. Pure helpers; loaded after app-lark-artifact-core.js. */
(() => {
  "use strict";
  const C = globalThis.collieLarkCore;
  if (!C) return;
  const { esc, colToNum, numToCol, safeHref } = C;

  // Feishu's default column width and the bounds the reader accepts.
  const DEFAULT_COL_PX = 100;
  const COLOR = /^(#[0-9a-f]{3,8}|rgba?\(\s*\d{1,3}\s*,\s*\d{1,3}\s*,\s*\d{1,3}\s*(,\s*(0|1|0?\.\d+)\s*)?\))$/i;
  const color = (v) => (typeof v === "string" && COLOR.test(v.trim()) ? v.trim() : "");
  const px = (v, lo, hi) => {
    const n = Number(v);
    return Number.isFinite(n) && n >= lo && n <= hi ? Math.round(n) : 0;
  };

  // "A:C" → [1, 3]; "4:5" → [4, 5].
  function span(text, letters) {
    const [a, b = a] = String(text || "").split(":");
    const f = letters ? colToNum : (x) => Number.parseInt(x, 10) || 0;
    const from = f(a), to = f(b);
    return from > 0 && to >= from ? [from, Math.min(to, from + 20000)] : null;
  }
  function a1(cell) {
    const m = /^([A-Z]{1,3})(\d{1,7})$/i.exec(String(cell || "").trim());
    return m ? { col: colToNum(m[1]), row: Number(m[2]) } : null;
  }

  function sheetLook(res) {
    const style = res?.sheet_style || {};
    const layout = style.layout || {};
    const colWidths = new Map(), rowHeights = new Map(), merges = new Map(), covered = new Set();
    for (const w of Array.isArray(layout.column_widths) ? layout.column_widths : []) {
      const range = span(w.cols, true), width = px(w.width, 1, 4000);
      if (range && width) for (let c = range[0]; c <= range[1]; c++) colWidths.set(c, width);
    }
    for (const h of Array.isArray(layout.row_heights) ? layout.row_heights : []) {
      const range = span(h.rows, false), height = h.type === "custom" ? px(h.height, 1, 4000) : 0;
      if (range && height) for (let r = range[0]; r <= range[1]; r++) rowHeights.set(r, height);
    }
    for (const m of Array.isArray(layout.merged_cells) ? layout.merged_cells : []) {
      const [from, to] = String(m?.range || "").split(":");
      const a = a1(from), b = a1(to || from);
      if (!a || !b || b.col < a.col || b.row < a.row) continue;
      merges.set(`${numToCol(a.col)}${a.row}`, { colspan: b.col - a.col + 1, rowspan: b.row - a.row + 1 });
      for (let r = a.row; r <= b.row; r++) {
        for (let c = a.col; c <= b.col; c++) if (r !== a.row || c !== a.col) covered.add(`${numToCol(c)}${r}`);
      }
    }
    const cells = new Map();
    for (const range of Array.isArray(style.cells?.ranges) ? style.cells.ranges : []) {
      const rows = Array.isArray(range.row_indices) ? range.row_indices : [];
      const cols = Array.isArray(range.col_indices) ? range.col_indices : [];
      (Array.isArray(range.cells) ? range.cells : []).forEach((line, i) => {
        if (!Array.isArray(line)) return;
        line.forEach((cell, j) => {
          const letter = String(cols[j] || "").toUpperCase(), row = Number(rows[i]);
          if (/^[A-Z]{1,3}$/.test(letter) && row > 0 && cell && typeof cell === "object") cells.set(`${letter}${row}`, cell);
        });
      });
    }
    // Feishu draws a filter button in each header cell of the filter range.
    const [fa, fb] = String(style.filter || "").split(":");
    const fromCell = a1(fa), toCell = a1(fb);
    const filterRow = fromCell && toCell && toCell.col >= fromCell.col ? fromCell : null;
    return {
      styled: colWidths.size > 0 || cells.size > 0,
      filtered: (letter, row) => !!filterRow && row === filterRow.row &&
        colToNum(letter) >= filterRow.col && colToNum(letter) <= toCell.col,
      frozenRows: px(layout.frozen_rows, 1, 50),
      colWidth: (letter) => colWidths.get(colToNum(letter)) || DEFAULT_COL_PX,
      rowHeight: (row) => rowHeights.get(row) || 0,
      merge: (key) => merges.get(key) || null,
      covered: (key) => covered.has(key),
      cell: (key) => cells.get(key) || null,
    };
  }

  // Inline style and classes for one cell's own look.
  function cellLook(st) {
    if (!st) return { cls: "", style: "" };
    const cls = [], style = [];
    const bg = color(st.bg), fg = color(st.fc);
    if (bg) { cls.push("lk-tint"); style.push(`--lk-bg:${bg}`); }
    if (fg) { cls.push("lk-ink"); style.push(`--lk-fg:${fg}`); }
    if (st.b) cls.push("lk-bold");
    if (st.it) cls.push("lk-italic");
    if (/underline/.test(st.td || "")) cls.push("lk-underline");
    if (/line-through|strike/.test(st.td || "")) cls.push("lk-strike");
    if (st.nt) cls.push("lk-noted"); // the cell has a note: Feishu's corner mark
    if (["left", "center", "right"].includes(st.ha)) style.push(`text-align:${st.ha}`);
    if (["top", "middle", "bottom"].includes(st.va)) style.push(`vertical-align:${st.va}`);
    return { cls: cls.join(" "), style: style.join(";") };
  }

  // A cell's text with its dropdown chips, @mentions and links.
  function cellContent(value, st) {
    const text = String(value ?? "");
    if (Array.isArray(st?.dv)) {
      const chips = st.dv.filter((d) => Array.isArray(d) && d[0]).map((d) => {
        const bg = color(d[1]);
        return `<span class="lk-chip"${bg ? ` style="--lk-bg:${bg}"` : ""}>${esc(d[0])}</span>`;
      }).join("");
      return `<span class="lk-chips">${chips}</span><span class="lk-caret" aria-hidden="true"></span>`;
    }
    const segs = Array.isArray(st?.rt) ? st.rt.filter((r) => Array.isArray(r) && r[1]) : [];
    if (!segs.length) return esc(text);
    let out = "", rest = text;
    for (const [type, seg, link] of segs) {
      const at = rest.indexOf(seg);
      if (at < 0) continue;
      out += esc(rest.slice(0, at));
      const href = type === "link" ? (safeHref(link) || (/^mailto:[^\s<>"]+$/i.test(link || "") ? link : "")) : "";
      out += type === "mention" ? `<span class="lk-at">${esc(seg)}</span>`
        : href ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">${esc(seg)}</a>` : esc(seg);
      rest = rest.slice(at + seg.length);
    }
    return out + esc(rest);
  }

  Object.assign(C, { sheetLook, sheetCellLook: cellLook, sheetCellContent: cellContent });
})();
