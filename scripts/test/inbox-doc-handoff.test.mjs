import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "./page-vm.mjs";

test("confirming a document handoff sends the selected notification source ID", async () => {
  const handlers = new Map(), requests = [], toasts = [];
  const window = {
    addEventListener() {},
    duomuMarkdown: { esc: (text) => String(text ?? "") },
    duomuIcons: { svg: () => "" },
  };
  const dialog = {
    returnValue: "confirm",
    querySelectorAll: () => [],
    addEventListener(name, handler) { handlers.set("dialog:" + name, handler); },
    showModal() {},
    remove() {},
  };
  const document = {
    body: { append() {} },
    querySelector: () => null,
    createElement: () => dialog,
    addEventListener(name, handler) { handlers.set(name, handler); },
  };
  const context = vm.createContext({ window, document, URL, clearTimeout, setTimeout: (fn, delay) => setTimeout(fn, delay).unref(), CSS: { escape: String } });
  for (const file of ["inbox-emoji.js", "lark-doc-icons.js", "inbox-docs.js", "inbox-history.js"]) {
    vm.runInContext(readFileSync(new URL("../../web/" + file, import.meta.url), "utf8"), context);
  }
  const id = "larkx:doc:sample";
  const docs = window.duomuInboxDocs;
  docs.bind(async (_url, { body }) => { requests.push(body); return {}; }, () => {}, (text) => toasts.push(text));
  docs.render({
    conv: { id, name: "Sample document" },
    doc: { result: { status: "unsupported" } },
    msgs: [{ id: "doc:row-id", text: "Review this", doc_notice: { id: "source-id", kind: "comment" } }],
  });
  const click = (dataset) => {
    const button = { dataset, closest: () => ({ dataset: { docCard: id } }) };
    return handlers.get("click")({ target: { closest: () => button } });
  };
  await click({ docMode: "collie" });
  const handingOff = click({ docAction: "handoff" });
  handlers.get("dialog:close")();
  await handingOff;
  assert.equal(requests.length, 1);
  assert.equal(requests[0].action, "handoff");
  assert.equal(requests[0].comment, "");
  assert.equal(requests[0].notice, "source-id");
  assert.deepEqual(toasts, ["已交办给 Duomu"]);
});
