import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const repoRoot = new URL("../../", import.meta.url);
const readRepo = (rel) => readFileSync(new URL(rel, repoRoot), "utf8");

function extractPreviewTail() {
  const src = readRepo("internal/duomu/preview.go");
  const match = src.match(/const\s+end\s*=\s*`([^`]*)<\/script>/);
  assert.ok(match, "expected writePreviewReader end script literal in internal/duomu/preview.go");
  return match[1];
}

function collectWebExports() {
  const exports = new Set();
  const webDir = new URL("web/", repoRoot);
  for (const name of readdirSync(webDir)) {
    if (!name.endsWith(".js")) continue;
    const src = readFileSync(new URL(name, webDir), "utf8");
    for (const match of src.matchAll(/\b(?:window|globalThis|self)\.([A-Za-z_$][A-Za-z0-9_$]*)\s*=(?!=)/g)) {
      exports.add(match[1]);
    }
  }
  return exports;
}

function runPreviewBootstrap({ embedded }) {
  const htmlSelection = readRepo("web/html-selection.js");
  const tail = extractPreviewTail();
  const originalSrcdoc = "<!doctype html><h1>Report</h1>";
  let replacedWith = null;
  const posted = [];
  const frame = {
    srcdoc: "",
    getAttribute(attr) {
      return attr === "srcdoc" ? originalSrcdoc : null;
    },
  };
  const content = {
    querySelector(sel) {
      return sel === "iframe" ? frame : null;
    },
  };
  const template = {
    dataset: { version: "a1b2c3d" },
    content,
    replaceWith(node) {
      replacedWith = node;
    },
  };

  const sandbox = {
    document: {
      querySelector(sel) {
        return sel === "template[data-version]" ? template : null;
      },
    },
    addEventListener() {},
  };
  sandbox.window = sandbox;
  sandbox.self = sandbox;
  sandbox.globalThis = sandbox;
  if (embedded) {
    sandbox.name = "collie-file-pane";
    sandbox.parent = {
      postMessage(msg) {
        posted.push({ ...msg });
      },
    };
  } else {
    sandbox.parent = sandbox;
  }

  vm.runInNewContext(`${htmlSelection}\n${tail}`, sandbox);
  return { frame, content, replacedWith, posted };
}

test("preview.go inline bootstrap executes against web/html-selection.js without ReferenceError", () => {
  const standalone = runPreviewBootstrap({ embedded: false });
  assert.equal(standalone.replacedWith, standalone.content, "standalone preview must expand <template>");
  assert.match(standalone.frame.srcdoc, /<h1>Report<\/h1>/);
  assert.match(standalone.frame.srcdoc, /prepareSandbox/);

  const embedded = runPreviewBootstrap({ embedded: true });
  assert.equal(embedded.replacedWith, embedded.content, "embedded preview must expand <template>");
  assert.match(embedded.frame.srcdoc, /<h1>Report<\/h1>/);
  assert.match(embedded.frame.srcdoc, /reportSelection/);
  assert.deepEqual(embedded.posted, [{ type: "collie-file-version", version: "a1b2c3d" }]);
});

test("preview.go script globals exist in web/*.js and no stale collie window globals remain", () => {
  const webExports = collectWebExports();
  const tail = extractPreviewTail();
  const calls = [...tail.matchAll(/\b([A-Za-z_$][A-Za-z0-9_$]*)\.[A-Za-z_$][A-Za-z0-9_$]*\s*\(/g)].map((m) => m[1]);
  assert.ok(calls.length > 0, `expected at least one global call in preview tail: ${tail}`);
  for (const name of calls) {
    assert.ok(webExports.has(name), `preview.go references global "${name}" which is not exported by web/*.js`);
  }

  const staleWindowGlobal = /\b(?:window|globalThis|self)\.(?:collie[A-Z]|__collie|Collie[A-Z])[A-Za-z0-9_$]*/;
  const webDir = new URL("web/", repoRoot);
  for (const name of readdirSync(webDir)) {
    if (!name.endsWith(".js") && !name.endsWith(".html")) continue;
    const src = readFileSync(new URL(name, webDir), "utf8");
    const hit = src.match(staleWindowGlobal);
    assert.equal(hit, null, `stale collie window global in web/${name}: ${hit?.[0]}`);
  }

  const goDir = new URL("internal/duomu/", repoRoot);
  for (const name of readdirSync(goDir)) {
    if (!name.endsWith(".go") || name.endsWith("_test.go")) continue;
    const src = readFileSync(new URL(name, goDir), "utf8");
    for (const scriptMatch of src.matchAll(/<script[^>]*>([\s\S]*?)<\/script>/g)) {
      const stale = scriptMatch[1].match(/\b(?:collie[A-Z]|__collie|Collie[A-Z])[A-Za-z0-9_$]*/);
      assert.equal(stale, null, `stale collie JS identifier in internal/duomu/${name}: ${stale?.[0]}`);
    }
  }
});
