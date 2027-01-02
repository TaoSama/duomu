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

test("rejects 5+ digit internal message IDs in comment lines and block comments across supported languages", () => {
  const jsBad = [
    'const re = /data-sev="([^"]+)"/g;',
    "// regression guard for #t78336 and #t78340",
    "/* block comment referencing #t91150 */",
    "/*",
    " * multi-line block comment for #t55555",
    " */",
  ].join("\n");
  const jsHits = findInternalTicketComments(jsBad, "sample.mjs");
  assert.deepEqual(
    jsHits.map(({ line, ids }) => ({ line, ids })),
    [
      { line: 2, ids: ["#t78336", "#t78340"] },
      { line: 3, ids: ["#t91150"] },
      { line: 5, ids: ["#t55555"] },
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

  const ktHits = findInternalTicketComments("/**\n * keep icon per #t23425\n */\nval s = \"ok\"\n", "Sample.kt");
  assert.equal(ktHits.length, 1);
  assert.equal(ktHits[0].line, 2);
  assert.deepEqual(ktHits[0].ids, ["#t23425"]);
});

test("ignores regexes in templates, string literals, trailing code-line text, testdata, short IDs, and normal comments", async () => {
  const jsValid = [
    "const msg = `result: ${url.replace(/^\\//, \"\")} #t123456`;",
    'const wire = "[collie] 1 new event\\n\\n#t38703 · chat:main";',
    "const tpl = `[collie] 1 new event\n\n#t38703 · chat:main`;",
    '/* note */ const wireAfterBlock = "#t99999";',
    "const x = 1; // trailing inline comments after code are intentionally not checked (#t77777)",
    "// Explain the invariant directly without referencing an internal message ID.",
    "// Short synthetic IDs like #t4109 are allowed in protocol comments.",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(jsValid, "sample.js"), []);

  const goValid = [
    "package sample",
    "const wire = `[collie] 1 new event\n\n#t38703 · chat:main`",
    "// Keeps fleet totals stable across Hub restarts.",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(goValid, "sample.go"), []);

  const pyValid = [
    'msg = "#t12345 inside a Python string"',
    "# normal Python comment",
  ].join("\n");
  assert.deepEqual(findInternalTicketComments(pyValid, "sample.py"), []);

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
