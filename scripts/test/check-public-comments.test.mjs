import assert from "node:assert/strict";
import test from "node:test";
import {
  findInternalTicketComments,
  formatViolation,
} from "../check-public-comments.mjs";

test("rejects 5+ digit internal message IDs in JS, CSS, Go, Kotlin, and Python comments", () => {
  const jsBad = [
    'const re = /data-sev="([^"]+)"/g;',
    "// regression guard for #t78336 and #t78340",
    "/* block comment referencing #t91150 */",
  ].join("\n");
  const jsHits = findInternalTicketComments(jsBad, "sample.mjs");
  assert.deepEqual(
    jsHits.map(({ line, ids }) => ({ line, ids })),
    [
      { line: 2, ids: ["#t78336", "#t78340"] },
      { line: 3, ids: ["#t91150"] },
    ],
  );
  assert.match(formatViolation(jsHits[0]), /describe the behavior or invariant directly.*REVIEW\.md/);

  const cssHits = findInternalTicketComments("/* compact pill height (#t91150) */\n.x { color: red; }\n", "sample.css");
  assert.equal(cssHits.length, 1);
  assert.deepEqual(cssHits[0].ids, ["#t91150"]);

  const pyHits = findInternalTicketComments('msg = "#t12345"\n# workaround for #t54321\n', "sample.py");
  assert.equal(pyHits.length, 1);
  assert.equal(pyHits[0].line, 2);
  assert.deepEqual(pyHits[0].ids, ["#t54321"]);
});

test("ignores wire-format string literals, short example IDs, and normal comments", () => {
  const jsValid = [
    'const wire = "[collie] 1 new event\\n\\n#t38703 · chat:main";',
    "const tpl = `event #t99999 in template literal`;",
    "// Explain the invariant directly without referencing an internal message ID.",
    "// Short synthetic IDs like #t4109 are allowed in protocol comments.",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(jsValid, "sample.js"), []);

  const goValid = [
    "package sample",
    "const raw = `// not a comment #t12345`",
    "// Keeps fleet totals stable across Hub restarts.",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(goValid, "sample.go"), []);
});
