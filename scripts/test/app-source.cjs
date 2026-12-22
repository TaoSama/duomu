const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");

function readAppFiles() {
  const root = join(__dirname, "../../web");
  const page = readFileSync(join(root, "index.html"), "utf8");
  const names = [...page.matchAll(/<script src="\/(app(?:-[^"]+)?\.js)"><\/script>/g)]
    .map(([, name]) => name);
  assert.equal(names[0], "app-modules.js");
  assert.equal(names.at(-1), "app.js");
  return names.map((name) => ({ name, source: readFileSync(join(root, name), "utf8") }));
}

function readAppSource() {
  const body = readAppFiles().slice(1)
    // Standalone IIFE modules (no duomuApp.register body) are not woven into
    // the app harness; load them through their own tests instead.
    .filter(({ source }) => source.includes("duomuApp.register"))
    .map(({ name, source }) => {
    const start = source.indexOf("\n\n");
    const end = source.lastIndexOf("\n});");
    assert.ok(start >= 0 && end > start, `expected module body in ${name}`);
    // Text-based tests run snippets with fake locals. Adapt shared bindings to
    // those locals while leaving the app statements and assertions in place.
    return source.slice(start + 2, end + 1)
      .replace(/([$\w]+):shared\.\1(?![$\w])/g, "$1")
      .replace(/\(0, shared\.([$\w]+)\)(?=\s*(?:\(|\?\.|\x60))/g, "$1")
      .replace(/\bshared\.([$\w]+)/g, "$1");
  }).join("");
  return '(() => {\n  "use strict";\n\n' + body + '})();\n';
}
function modelEffortHelpers(source) {
  const start = source.indexOf("  const modelOption =");
  const end = source.indexOf("  // Launcher aliases", start);
  assert.ok(start >= 0 && end > start);
  return source.slice(start, end);
}

module.exports = { readAppFiles, readAppSource, modelEffortHelpers };
