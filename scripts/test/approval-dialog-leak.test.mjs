import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-pane-thread-render.js", import.meta.url), "utf8");
const start = source.indexOf("  const CJK =");
const end = source.indexOf("  // A calm decision sheet", start);
assert.ok(start >= 0 && end > start, "readDialog source slice");
const context = vm.createContext({ console });
vm.runInContext(source.slice(start, end) + "\nglobalThis.readDialogForTest = readDialog;", context);
const readDialog = context.readDialogForTest;

test("dialog truncation removes tool output before indentation and title parsing", () => {
  const result = readDialog([
    "● Stop Task (task-9f2a?force=1)",
    "  ⎿  Stopped background task task-9f2a",
    "● Monitor (watch?all=1)",
    "  ⎿  Process exited",
    "Read 1 file (ctrl+o to expand)",
    "",
    "  ☐ Scope  ✔ Submit",
    "",
    "  Select the target scope for this update.",
    "",
    "    ./internal/collie/chat.go",
    "",
    "  Which files should we include?",
  ].join("\n"));
  assert.equal(result.q, "Which files should we include?");
  assert.equal(result.blocks.length, 2);
  assert.equal(result.blocks[0].code, false);
  assert.equal(result.blocks[0].text, "Select the target scope for this update.");
  assert.equal(result.blocks[1].code, true);
  assert.equal(result.blocks[1].text, "./internal/collie/chat.go");
  for (const block of result.blocks) {
    assert.doesNotMatch(block.text, /Stop Task|Monitor|Read 1 file|Scope/);
  }
});

test("dialog tab-only fallback never promotes prior output", () => {
  const result = readDialog([
    "● Stop Task (id=1?)",
    "  ⎿  Stopped",
    "  ← ☒ Step 1  ✔ Submit",
  ].join("\n"));
  assert.equal(result.q, "要继续吗？");
  assert.equal(result.blocks.some((block) => /Stop Task|Stopped/.test(block.text)), false);
});

test("dialog without tabs truncates after the last tool result", () => {
  const result = readDialog([
    "● Stop Task (id=42?quiet=1)",
    "  ⎿  Stopped task 42",
    "     exit status 0",
    "● Monitor",
    "  ⎿  Done",
    "Read 1 file (ctrl+o to expand)",
    "",
    "  Do you want to proceed with deployment?",
  ].join("\n"));
  assert.equal(result.q, "Do you want to proceed with deployment?");
  assert.equal(result.blocks.length, 0);
});

test("unrecognized tool output cannot become the dialog headline", () => {
  const result = readDialog("● CustomPluginSync --url=https://example.test/api?ok=1");
  assert.equal(result.q, "要继续吗？");
});

test("legitimate checkmark prose remains in the dialog", () => {
  const result = readDialog([
    "Changes ready to commit:",
    "✔ All unit tests passed",
    "Do you want to push?",
  ].join("\n"));
  assert.equal(result.q, "Do you want to push?");
  assert.equal(result.blocks.some((block) => block.text.includes("Changes ready to commit:")), true);
  assert.equal(result.blocks.some((block) => block.text.includes("All unit tests passed")), true);
});

test("a command keeps its own line breaks and spaces, and terminal wraps still reflow", () => {
  const read = (lines) => JSON.parse(JSON.stringify(readDialog(lines.join("\n"))));
  assert.deepEqual(read([" Bash command", "   echo", "   git push origin  main", " Do you want to proceed?"]),
    { q: "Do you want to proceed?", blocks: [{ code: false, text: "Bash command" }, { code: true, text: "echo\ngit push origin  main" }] });
  assert.deepEqual(read(["  $ echo", "  git push origin main", "", "  Would you like to run it?"]),
    { q: "Would you like to run it?", blocks: [{ code: false, text: "$ echo\ngit push origin main" }] });
  assert.deepEqual(read(["This tool wants to read every file under the", "folder and send a summary to you."]).blocks, []);
});
