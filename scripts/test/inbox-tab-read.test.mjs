// What the phone's inbox tab reads ahead of its first tap.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-inbox-tab.js", import.meta.url), "utf8");

test("reading ahead asks only for what the page does not have yet", async () => {
  for (const [autoData, expected] of [[{}, ["ext", "inbox"]], [{ inbox: {} }, ["ext"]], [{ ext: {}, inbox: {} }, []]]) {
    const asked = [];
    let methods;
    const shared = { autoData, fetchAuto: async (src) => { asked.push(src); }, tabShell: { register: (_, m) => { methods = m; } } };
    vm.runInNewContext(source, { duomuApp: { register(init) { [...init(shared)]; } }, console });
    await methods.read();
    assert.deepEqual(asked, expected);
  }
});
