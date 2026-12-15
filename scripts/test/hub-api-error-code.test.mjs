import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/app-hubs.js", import.meta.url), "utf8");

function loadApi(fetchImpl, auth = { version: 0, loginCalls: 0 }) {
  const shared = {
    noteBuild() {},
    get signOutVersion() { return auth.version; },
    showLogin() { auth.loginCalls++; auth.version++; },
  };
  const context = {
    console,
    fetch: fetchImpl,
    collieApp: {
      register(fn) {
        const gen = fn(shared);
        const bindings = gen.next().value;
        Object.defineProperties(shared, Object.getOwnPropertyDescriptors(bindings));
        gen.next();
      },
    },
  };
  vm.createContext(context);
  vm.runInContext(source, context, { filename: "app-hubs.js" });
  return shared.api;
}

function jsonResponse(status, body, contentType = "application/json") {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: { get: (name) => (name === "Content-Type" ? contentType : null) },
    json: async () => body,
  };
}

test("api error exposes status and maps backend error_code onto code", async () => {
  const api = loadApi(async () => jsonResponse(409, {
    error: "原会话正在运行",
    error_code: "interrupt_required",
  }));
  await assert.rejects(
    api("/api/handover/switch", { body: { source_type: "pane" } }),
    (err) => err.status === 409 && err.code === "interrupt_required" && /正在运行/.test(err.message),
  );
});

test("api keeps an explicit code field and still carries status", async () => {
  const api = loadApi(async () => jsonResponse(400, { error: "bad", code: "target_invalid" }));
  await assert.rejects(
    api("/api/handover/switch", { body: {} }),
    (err) => err.status === 400 && err.code === "target_invalid",
  );
});

test("api resolves parsed JSON on success", async () => {
  const api = loadApi(async () => jsonResponse(200, { pane_id: "h1:p1" }));
  const data = await api("/api/handover/switch", { body: {} });
  assert.deepEqual(data, { pane_id: "h1:p1" });
});

test("a late 401 from a previous auth generation cannot show login again", async () => {
  let releaseOld;
  const auth = { version: 0, loginCalls: 0 };
  const api = loadApi((path) => {
    if (path === "/api/super/settings") {
      return new Promise((resolve) => {
        releaseOld = () => resolve(jsonResponse(401, { error: "unauthorized" }));
      });
    }
    return Promise.resolve(jsonResponse(401, { error: "unauthorized" }));
  }, auth);

  const oldRequest = api("/api/super/settings");
  await assert.rejects(api("/api/state"), (err) => err.status === 401);
  assert.equal(auth.loginCalls, 1, "the current generation's 401 still opens login");
  assert.equal(auth.version, 1);

  releaseOld();
  await assert.rejects(oldRequest, (err) => err.status === 401);
  assert.equal(auth.loginCalls, 1, "session A's delayed 401 must not log session B out");

  await assert.rejects(api("/api/state"), (err) => err.status === 401);
  assert.equal(auth.loginCalls, 2, "a 401 from the current generation must still open login");
});

test("a gateway error without status text still says what failed", async () => {
  const api = loadApi(async () => ({ ...jsonResponse(504, null, "text/html"), json: async () => { throw new SyntaxError("<html>"); } }));
  await assert.rejects(api("/api/super/aside", { body: {} }), (err) => err.status === 504 && err.message === "HTTP 504");
});
