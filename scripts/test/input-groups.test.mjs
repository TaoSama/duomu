import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { inputGroupSuite } from "./input-groups-suite.mjs";

const markup = {
  "app-activity-logs.js": "log-search-wrap",
  "app-bookmarks.js": "inbox-search bm-search",
  "app-kb-library.js": "inbox-search kb-search",
  "app-memory-events-timers.js": "mem-search",
  "app-prompt-library.js": "prompt-search",
  "app-timers.js": "tm-clock-item",
  "app-thread-rail.js": "input-group",
  "ext-inbox.js": "inbox-search",
  "inbox-github.js": "inbox-search",
  "index.html": "input-group",
  "shell-dialogs.js": "sh-search",
  "app-global-search.js": "search-field",
  "shell-views.js": "side-search-field",
};
const readWeb = (file) => readFile(new URL("../../web/" + file, import.meta.url), "utf8");

test("composite input markup uses the shared field and standalone input states exclude its children", async () => {
  for (const [file, classes] of Object.entries(markup)) {
    const source = await readWeb(file);
    for (const name of [classes].flat()) {
      const classList = name === "input-group" ? name : name + " input-group";
      assert.match(source, new RegExp(`class="${classList}"[^>]*>[\\s\\S]*?<input`), file);
    }
  }
  const css = await readWeb("app.css");
  const inner = css.match(/\.input-group > input \{([^}]+)\}/)?.[1];
  assert.ok(inner);
  for (const rule of ["border: 0", "border-radius: 0", "background: transparent", "box-shadow: none", "outline: none"]) {
    assert.ok(inner.includes(rule), rule);
  }
  for (const state of ["hover", "focus", "user-invalid"]) {
    assert.match(css, new RegExp(`^input:where\\(:not\\([^\\n]*\\.input-group > input\\)\\)[^,\\n]*:${state},`, "m"));
  }
  assert.match(css, /\.input-group:focus-within \{[^}]*border-color:[^}]*box-shadow:/);
});

inputGroupSuite(false);
