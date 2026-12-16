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

test("a document's owner row is drawn empty under the title only for a real document id", () => {
  const doc = (id) => view.docHTML({ key: "d", format: "xml", kind: "docx", response: {
    kind: "docx", format: "xml", url: "https://team.feishu.cn/docx/D1", content: '<title id="t">T</title><p id="p">x</p>', document_id: id } });
  assert.match(doc("Doc_1-a"), /<h1 class="lk-doc-title">T<\/h1><div class="lk-doc-meta" data-lk-doc-meta="Doc_1-a"><\/div>/);
  for (const bad of [undefined, "", 'x"><img', "a/b"]) assert.doesNotMatch(doc(bad), /lk-doc-meta/, String(bad));
});
