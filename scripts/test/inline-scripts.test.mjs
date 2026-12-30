// Browser suites open the page with its scripts already inside it. These keep
// that page the same as the one people get: same scripts, same order, same text.
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { CLEAR, pageWithScripts } from "./inline-scripts.mjs";

const dirOf = (rel) => fileURLToPath(new URL(rel, import.meta.url));
const webDir = dirOf("../../web/"), demoDir = dirOf("../../docs/demo/"), demoSources = dirOf("../demo/");
const read = (dir, name) => readFileSync(path.join(dir, name), "utf8");
const scriptsOf = (html) => [...html.matchAll(/<script src="([^"]+)"><\/script>/g)].map(([, src]) => src.replace(/^\//, ""));

// Turns the page back into the original, checking the text of each script on the way.
function restore(html, dir) {
  const names = [];
  const page = html.replace(/<script data-from="([^"]+)">((?:(?!<\/script>)[^])*)<\/script>/g, (_, src, text) => {
    assert.ok(text === `${read(dir, src)}${CLEAR}//# sourceURL=${src}\n`, `${src} differs from its file`);
    names.push(src);
    return `<script src="${src}"></script>`;
  });
  return { page, names };
}

for (const [name, dir] of [["the app", webDir], ["the demo", demoDir]]) {
  test(`${name}: the page with scripts inside has every script in the original order`, () => {
    const original = read(dir, "index.html"), { page, names } = restore(pageWithScripts(dir), dir);
    assert.deepEqual(scriptsOf(page), scriptsOf(original));
    assert.ok(page === original, "only the script tags may change");
    assert.ok(names.length > 0.9 * scriptsOf(original).length, `only ${names.length} scripts are inside the page`);
  });
}

test("the demo runs the app's scripts in the app's order, plus its own data", () => {
  const app = scriptsOf(read(webDir, "index.html"));
  const extra = scriptsOf(read(demoDir, "index.html")).filter((name) => !app.includes(name));
  for (const name of extra) assert.doesNotThrow(() => read(demoSources, name), `${name} is not in the app and not demo data`);
  assert.deepEqual(scriptsOf(read(demoDir, "index.html")).filter((name) => !extra.includes(name)), app);
});

test("scripts that suites replace, or that cannot sit inside a page, stay separate", (t) => {
  const dir = mkdtempSync(path.join(tmpdir(), "duomu-inline-"));
  t.after(() => rmSync(dir, { recursive: true }));
  const files = {
    "a.js": "const a = 1;", "demo.js": "1;", "close.js": "x = '</script>';", "comment.js": "x = '<!--';",
    "where.js": "document.currentScript.src;", "b.js": "const price = '$&$1';",
  };
  for (const [name, source] of Object.entries(files)) writeFileSync(path.join(dir, name), source);
  const tags = Object.keys(files).map((name) => `<script src="/${name}"></script>`);
  writeFileSync(path.join(dir, "index.html"), `<body>${tags.join("\n")}</body>`);
  assert.deepEqual(scriptsOf(pageWithScripts(dir)), ["demo.js", "close.js", "comment.js", "where.js"]);
  assert.deepEqual(restore(pageWithScripts(dir), dir).names, ["/a.js", "/b.js"]);
});

test("a script the page names but the folder lacks is an error", (t) => {
  const dir = mkdtempSync(path.join(tmpdir(), "duomu-inline-"));
  t.after(() => rmSync(dir, { recursive: true }));
  writeFileSync(path.join(dir, "index.html"), '<script src="gone.js"></script>');
  assert.throws(() => pageWithScripts(dir), { code: "ENOENT" });
});
