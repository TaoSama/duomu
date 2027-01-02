import assert from "node:assert/strict";
import { mkdtemp, mkdir, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import {
  findInternalTicketComments,
  formatViolation,
  scanPublicComments,
} from "../check-public-comments.mjs";

test("rejects 5+ digit internal message IDs in JS, CSS, Go, Kotlin, Swift, and Python comments", () => {
  const jsBad = [
    'const re = /data-sev="([^"]+)"/g;',
    "// regression guard for #t78336 and #t78340",
    "/* block comment referencing #t91150 */",
    "const x = `ok ${/* #t55555 */ 1}`;",
  ].join("\n");
  const jsHits = findInternalTicketComments(jsBad, "sample.mjs");
  assert.deepEqual(
    jsHits.map(({ line, ids }) => ({ line, ids })),
    [
      { line: 2, ids: ["#t78336", "#t78340"] },
      { line: 3, ids: ["#t91150"] },
      { line: 4, ids: ["#t55555"] },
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

  const ktHits = findInternalTicketComments('// keep icon per #t23425\nval s = "ok"\n', "Sample.kt");
  assert.equal(ktHits.length, 1);
  assert.deepEqual(ktHits[0].ids, ["#t23425"]);
});

test("ignores wire-format string literals, multi-line strings, testdata, short IDs, and normal comments", async () => {
  const jsValid = [
    'const wire = "[collie] 1 new event\\n\\n#t38703 · chat:main";',
    'const cont = "first line \\',
    '// not a comment #t66666";',
    "const tpl = `first line\n// not a comment #t99999\n/* also not #t88888 */`;",
    "// Explain the invariant directly without referencing an internal message ID.",
    "// Short synthetic IDs like #t4109 are allowed in protocol comments.",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(jsValid, "sample.js"), []);

  const pyValid = [
    'doc = """',
    "#t12345 inside a triple-quoted string is not a comment",
    '"""',
    "doc2 = '''",
    "#t23456 inside single triple quotes",
    "'''",
    "# normal Python comment",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(pyValid, "sample.py"), []);

  const ktValid = [
    'val raw = """',
    "// #t12345 inside Kotlin raw multi-line string",
    "/* #t23456 inside Kotlin raw multi-line string */",
    '"""',
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(ktValid, "Sample.kt"), []);

  const swiftValid = [
    'let raw = """',
    "// #t12345 inside Swift multi-line string",
    '"""',
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(swiftValid, "Sample.swift"), []);

  const goValid = [
    "package sample",
    "const raw = `// not a comment #t12345\n/* #t23456 */`",
    "// Keeps fleet totals stable across Hub restarts.",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(goValid, "sample.go"), []);

  // Go testdata directories must be skipped.
  const tmp = await mkdtemp(path.join(os.tmpdir(), "public-comments-testdata-"));
  try {
    await mkdir(path.join(tmp, "pkg", "testdata"), { recursive: true });
    await writeFile(path.join(tmp, "pkg", "testdata", "fixture.go"), "// fixture #t98765\n");
    await writeFile(path.join(tmp, "pkg", "ok.go"), "// clean comment\n");
    const res = await scanPublicComments(tmp);
    assert.deepEqual(res.violations, []);
  } finally {
    await rm(tmp, { recursive: true, force: true });
  }
});
