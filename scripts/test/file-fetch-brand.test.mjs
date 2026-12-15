import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

function loadFileFetch(fetchImpl) {
  let shared;
  const context = {
    AbortController, AbortSignal, URLSearchParams, fetch: fetchImpl, window: {},
    duomuApp: { register(factory) {
      const mod = factory({ routeReq: (url) => ({ url }), hubOf: () => null, IMG_FIXED: /$^/, state: { machines: [] } });
      shared = mod.next().value;
      mod.next();
    } },
  };
  vm.runInNewContext(readFileSync(new URL("../../web/app-file-fetch.js", import.meta.url), "utf8"), context);
  return shared;
}

test("missing remote hub error names Duomu in both HTML preview and scoped file routes", async () => {
  const { fetchFile, fileReadRoute } = loadFileFetch(async () => {
    throw new Error("should not call fetch when remote hub is missing");
  });
  await assert.rejects(
    fetchFile("/example.html", "mac!removed", { reader: true }),
    { message: "找不到文件所在的 Duomu" },
  );
  assert.throws(
    () => fileReadRoute("path=%2Fnotes.md", "mac!removed", true),
    { message: "找不到文件所在的 Duomu" },
  );
});
