import { readAppSource } from "./app-source.cjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import vm from "node:vm";

const app = readAppSource();
const section = (start, end) => app.slice(app.indexOf(start), app.indexOf(end, app.indexOf(start)));
const secretStep = (step, label, error = "") => ({ step: { kind: "secret", step, label, error } });
const done = { step: { done: true } };

function fixture(responses, signupAvatar = null) {
  const requests = [], toasts = [], timers = [];
  let submitHandler, pending, draws = 0, reloads = 0;
  const context = {
    autoData: { settings: {}, ext: { extensions: [
      { manifest: { id: "demo", contributes: { connector: { capabilities: ["signup_avatar"] } } } },
    ] } },
    signupAvatar,
    URL: { revokeObjectURL() {} },
    duomuExt: { usesSecretLogin: () => false },
    view: "auto",
    autoTab: "hooks",
    extLogin: null,
    busy() {},
    $: (selector) => selector === "#auto-body" ? { addEventListener: (_event, handler) => { submitHandler = handler; } } : null,
    api: async (path, { body, upload }) => {
      requests.push(upload ? { path, upload } : { path, body: { ...body } });
      assert.ok(responses.length, "unexpected login request");
      const response = responses.shift();
      if (response instanceof Error) throw response;
      return response;
    },
    fetchAuto: async () => {},
    drawAuto: () => { draws++; },
    loadAuto: () => { reloads++; },
    toast: (...args) => toasts.push(args),
    setTimeout: (run, delay) => timers.push({ run, delay }),
  };
  const login = vm.runInNewContext([
    section('  $("#auto-body").addEventListener("submit"', "  // ───────────────────────────── extensions"),
    section("  function setSignupAvatar(", "  const inboxReplies"),
    "extLoginStep",
  ].join("\n"), context);
  context.extLoginStep = (...args) => { pending = login(...args); return pending; };

  return {
    requests, toasts, timers,
    get state() { return context.extLogin; },
    get signupAvatar() { return context.signupAvatar; },
    get draws() { return draws; },
    get reloads() { return reloads; },
    start() {
      context.extLogin = { id: "demo", until: Date.now() + 120_000 };
      return login("demo", "");
    },
    async submit(step, value) {
      const form = {
        hasAttribute: (name) => name === "data-ext-secret",
        closest: () => ({ dataset: { ext: "demo" } }),
        dataset: { extSecret: step },
        secret: { value },
        querySelector: () => ({ focus() {} }),
      };
      await submitHandler({ target: form, preventDefault() {} });
      assert.equal(form.secret.value, "");
      await pending;
    },
    async tick(delay) {
      const timer = timers.shift();
      assert.equal(timer?.delay, delay);
      timer.run();
      await pending;
    },
  };
}

test("an initial secret step stays open without polling or a success toast", async () => {
  const f = fixture([secretStep("app-id", "App ID")]);
  await f.start();
  assert.equal(f.state.kind, "secret");
  assert.equal(f.state.label, "App ID");
  assert.equal(f.state.step, "app-id");
  assert.equal(f.draws, 1);
  assert.deepEqual(f.toasts, []);
  assert.deepEqual(f.timers, []);
});

test("secret submissions advance silently, show extension errors and finish on done", async () => {
  const f = fixture([
    secretStep("app-id", "App ID"),
    secretStep("app-secret", "App Secret"),
    { step: { kind: "secret", step: "code", label: "配对验证码" } },
    secretStep("code", "配对验证码", "验证码错误"),
    done,
  ]);
  await f.start();
  await f.submit("app-id", "fixture-id");
  assert.equal(f.state.step, "app-secret");
  assert.equal(f.state.label, "App Secret");
  assert.equal(f.state.error, "");
  await f.submit("app-secret", "fixture-secret");
  assert.equal(f.state.step, "code");
  assert.equal(f.state.error, undefined);
  await f.submit("code", "000000");
  assert.equal(f.state.step, "code");
  assert.equal(f.state.error, "验证码错误");
  assert.deepEqual(f.toasts, []);
  await f.submit("code", "111111");
  assert.equal(f.state, null);
  assert.deepEqual(f.toasts, [["已登录"]]);
  assert.deepEqual(f.timers, []);
  assert.deepEqual(f.requests, [
    { path: "/api/ext/demo/login", body: { step: "" } },
    { path: "/api/ext/demo/login", body: { step: "app-id", secret: "fixture-id" } },
    { path: "/api/ext/demo/login", body: { step: "app-secret", secret: "fixture-secret" } },
    { path: "/api/ext/demo/login", body: { step: "code", secret: "000000" } },
    { path: "/api/ext/demo/login", body: { step: "code", secret: "111111" } },
  ]);
});

test("a single secret submission can complete login immediately", async () => {
  const f = fixture([secretStep("key", "密钥"), done]);
  await f.start();
  await f.submit("key", "fixture-key");
  assert.equal(f.state, null);
  assert.deepEqual(f.toasts, [["已登录"]]);
});

test("QR polling displays errors and resumes after a verification code", async () => {
  const f = fixture([
    { qr: "fixture-qr", step: { kind: "qr", step: "scan", url: "https://example.test/verify", interval: 3, error: "请重新扫码" } },
    secretStep("code", "手机验证码"),
    { step: { kind: "qr", step: "confirm" } },
    { step: { kind: "qr", step: "confirm", interval: 1 } },
    done,
  ]);
  await f.start();
  assert.equal(f.state.img, "fixture-qr");
  assert.equal(f.state.url, "https://example.test/verify");
  assert.equal(f.state.error, "请重新扫码");
  await f.tick(3000);
  assert.equal(f.state.step, "code");
  assert.deepEqual(f.timers, []);
  await f.submit("code", "111111");
  assert.equal(f.state.kind, "qr");
  assert.equal(f.state.img, "fixture-qr");
  assert.deepEqual(f.requests.slice(1).map(({ body }) => body), [
    { step: "scan" },
    { step: "code", secret: "111111" },
    { step: "confirm" },
  ]);
  await f.tick(1000);
  assert.equal(f.state.done, true);
  assert.deepEqual(f.toasts, [["已登录"]]);
  await f.tick(2500);
  assert.equal(f.state, null);
  assert.equal(f.reloads, 1);
});

test("a login request error is shown without reporting success", async () => {
  const f = fixture([new Error("登录不可用")]);
  await f.start();
  assert.equal(f.state.error, "登录不可用");
  assert.deepEqual(f.toasts, []);
  assert.deepEqual(f.timers, []);
});

test("login retries on not_ready regardless of the message", async () => {
  const f = fixture([Object.assign(new Error("connector is busy"), { code: "not_ready" }), secretStep("key", "密钥")]);
  await f.start();
  assert.equal(f.state.waiting, true);
  await f.tick(5000);
  assert.equal(f.state.kind, "secret");
  assert.equal(f.requests.length, 2);
  const other = fixture([new Error("接入操作进行中")]);
  await other.start();
  assert.equal(other.state.error, "接入操作进行中");
  assert.deepEqual(other.timers, []);
});

test("uploaded signup avatars are sent only on the first step and cleared once the app is created", async () => {
  const blob = new Blob(["fixture"]);
  const f = fixture([
    { qr: "fixture-qr", step: { kind: "qr", step: "scan", interval: 3 } },
    { step: { kind: "qr", step: "scan", interval: 1, registration_complete: true } },
    done,
  ], { id: "demo", blob, preview: "blob:fixture" });
  await f.start();
  assert.deepEqual(f.requests, [{ path: "/api/ext/demo/login-avatar", upload: blob }]);
  assert.equal(f.state.uploadedAvatar, true);
  await f.tick(3000);
  assert.deepEqual(f.requests[1], { path: "/api/ext/demo/login", body: { step: "scan" } });
  assert.equal(f.state.registrationComplete, true);
  assert.equal(f.state.uploadedAvatar, false);
  assert.equal(f.signupAvatar, null);
  await f.tick(1000);
  assert.equal(f.state.done, true);
});
