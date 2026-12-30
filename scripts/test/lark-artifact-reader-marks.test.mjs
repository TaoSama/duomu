// The reader's marks drawn from what the hub looks up: the sheet filter's
// header buttons, note corners and the empty owner row under a title.
import { test } from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const C = require("../../web/app-lark-artifact-core.js");
for (const name of ["app-sheet-grid.js", "app-lark-artifact-doc.js", "app-lark-artifact-sheet.js"]) require(`../../web/${name}`);
const V = require("../../web/app-lark-artifact-view.js");
const view = V.createLarkView({ tx: (k, zh) => zh, svg: () => "" });

function sheetResponse(over = {}) {
  return {
    artifact: "a", share: "s", kind: "sheet", format: "csv", url: "https://team.feishu.cn/sheets/sht1?sheet=tab1",
    title: "T", content: "[row=1] a,b,c\n[row=2] d,e,f", row_indices: [1, 2], col_indices: ["A", "B", "C"],
    location: { sheet_id: "tab1", actual_range: "A1:C2" }, ...over,
  };
}
test("sheet look marks the filter's header cells and noted cells", () => {
  const style = (filter) => ({
    layout: {},
    cells: { ranges: [{ row_indices: [1, 2], col_indices: ["A", "B", "C"], cells: [[{}, {}, {}], [{ nt: 1 }, {}, {}]] }] },
    filter,
  });
  const look = C.sheetLook({ ...sheetResponse(), sheet_style: style("B1:C9") });
  assert.deepEqual(["A1", "B1", "C1", "D1", "B2"].filter((k) => look.filtered(k[0], Number(k.slice(1)))), ["B1", "C1"]);
  for (const bad of ["", "x;y", "C1:B9"]) {
    assert.equal(C.sheetLook({ ...sheetResponse(), sheet_style: style(bad) }).filtered("B", 1), false, bad);
  }
  assert.match(C.sheetCellLook({ nt: 1 }).cls, /\blk-noted\b/);
  assert.doesNotMatch(C.sheetCellLook({ b: 1 }).cls, /lk-noted/);

  const html = view.sheetHTML({ key: "s", format: "csv", kind: "sheet", response: { ...sheetResponse(), sheet_style: style("B1:C9") } });
  assert.equal(html.match(/class="lk-filter-btn"/g)?.length, 2);
  assert.match(html, /<td class="[^"]*\blk-noted\b[^"]*"[^>]*><div[^>]*data-lk-cell="A2"/);
});

test("sheet look merges multi-range cell styles beyond row 200 for mentions, links and alignment", () => {
  const totalRows = 1200;
  const rows = [];
  const rowIndices = [];
  for (let r = 1; r <= totalRows; r++) {
    rows.push(`[row=${r}] @Member${r},Max,handle${r},site${r}.example.com`);
    rowIndices.push(r);
  }
  const makeRange = (start, end) => {
    const rIdx = [];
    const cells = [];
    for (let r = start; r <= end; r++) {
      rIdx.push(r);
      cells.push([
        { ha: "center", va: "middle", rt: [["mention", `@Member${r}`, null]] },
        { ha: "center", va: "middle" },
        { ha: "center", va: "middle" },
        { ha: "center", va: "middle", rt: [["link", `site${r}.example.com`, `https://site${r}.example.com`]] },
      ]);
    }
    return { actual_range: `A${start}:D${end}`, row_indices: rIdx, col_indices: ["A", "B", "C", "D"], cells };
  };
  const ranges = [];
  for (let start = 1; start <= totalRows; start += 200) ranges.push(makeRange(start, Math.min(totalRows, start + 199)));
  const res = sheetResponse({
    content: rows.join("\n"),
    row_indices: rowIndices,
    col_indices: ["A", "B", "C", "D"],
    location: { sheet_id: "tab1", actual_range: `A1:D${totalRows}` },
    sheet_style: { layout: { column_widths: [{ cols: "A:D", width: 140 }] }, cells: { has_more: false, ranges } },
  });
  const look = C.sheetLook(res);
  for (const rowNum of [1, 200, 201, 215, 650, 1200]) {
    assert.equal(look.cell(`A${rowNum}`)?.ha, "center", `A${rowNum} alignment`);
    assert.deepEqual(look.cell(`A${rowNum}`)?.rt, [["mention", `@Member${rowNum}`, null]], `A${rowNum} mention`);
    assert.deepEqual(look.cell(`D${rowNum}`)?.rt, [["link", `site${rowNum}.example.com`, `https://site${rowNum}.example.com`]], `D${rowNum} link`);
  }
  const html = view.sheetHTML({ key: "s", format: "csv", kind: "sheet", response: res });
  assert.match(html, /style="text-align:center;vertical-align:middle"><div[^>]*data-lk-cell="A201"[^>]*><span class="lk-at">@Member201<\/span>/);
  assert.match(html, /style="text-align:center;vertical-align:middle"><div[^>]*data-lk-cell="D201"[^>]*><a href="https:\/\/site201\.example\.com\/"[^>]*>site201\.example\.com<\/a>/);
  assert.match(html, /style="text-align:center;vertical-align:middle"><div[^>]*data-lk-cell="A1200"[^>]*><span class="lk-at">@Member1200<\/span>/);
});

test("a document's owner row is drawn empty under the title only for a real document id", () => {
  const doc = (id, revision_id) => view.docHTML({ key: "d", format: "xml", kind: "docx", response: {
    kind: "docx", format: "xml", url: "https://team.feishu.cn/docx/D1", content: '<title id="t">T</title><p id="p">x</p>', document_id: id, revision_id } });
  assert.match(doc("Doc_1-a"), /<h1 class="lk-doc-title">T<\/h1><div class="lk-doc-meta" data-lk-doc-meta="Doc_1-a"><\/div>/);
  assert.match(doc("Doc_1-a", 42), /<h1 class="lk-doc-title">T<\/h1><div class="lk-doc-meta" data-lk-doc-meta="Doc_1-a" data-lk-doc-rev="42"><\/div>/);
  for (const bad of [undefined, "", 'x"><img', "a/b"]) assert.doesNotMatch(doc(bad), /lk-doc-meta/, String(bad));
});
