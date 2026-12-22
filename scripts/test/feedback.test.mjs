import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import { readAppSource } from "./app-source.cjs";

const read = (name) => readFileSync(new URL(`../../web/${name}`, import.meta.url), "utf8");

function diagnosticsEnvironment(ua = "Mozilla/5.0 Chrome/149.0.0.0 Safari/537.36 Linux") {
  const listeners = {};
  const context = {
    console, Date, navigator: { userAgent: ua }, location: { hash: "#/collie?access_token=route-secret" },
    innerWidth: 390, innerHeight: 844,
    document: { documentElement: { dataset: { theme: "dark", skin: "linear" } } },
    addEventListener: (name, fn) => { listeners[name] = fn; },
  };
  vm.createContext(context);
  vm.runInContext(read("feedback-diagnostics.js"), context);
  return { diagnostics: context.duomuFeedbackDiagnostics, listeners, context };
}

test("feedback entries, dialog, scripts, and icon are wired once", () => {
  const html = read("index.html");
  assert.match(html, /id="feedback-menu"/);
  assert.match(html, /id="feedback-dialog"/);
  assert.match(html, /id="feedback-menu"[^>]*data-feedback-open/);
  assert.ok(html.indexOf("/feedback-diagnostics.js") < html.indexOf("/app-modules.js"));
  assert.ok(html.indexOf("/app-feedback.js") < html.indexOf("/app.js"));
  assert.ok(html.indexOf("/i18n-feedback.js") < html.indexOf("/app-feedback.js"));
  const shell = read("shell-views.js");
  assert.match(shell, /class="foot-menu-item" role="menuitem" id="feedback-side"[^>]*data-feedback-open/);
  // It lives in the footer "more" menu, after hard reload and before the divider and sign-out.
  const footActions = shell.slice(shell.indexOf('class="foot-actions"'), shell.indexOf('id="foot-menu"'));
  assert.doesNotMatch(footActions, /feedback-side/);
  const order = ['id="menu-hard-reload"', 'id="feedback-side"', "<hr>", 'id="logout"'].map((m) => shell.indexOf(m));
  assert.ok(order.every((i, k) => i > 0 && (k === 0 || i > order[k - 1])), String(order));

  const context = { window: {} };
  vm.runInNewContext(read("icons.js"), context);
  const svg = context.window.duomuIcons.svg("message-square-warning");
  assert.match(svg, /M21 15a2 2 0 0 1-2 2H7l-4 4/);
  assert.match(svg, /M12 7v2/);
  assert.match(svg, /M12 13h\.01/);
});

test("message feedback follows share-image and precedes the timestamp", () => {
  const app = readAppSource();
  const start = app.indexOf("  const ICON_COPY");
  const end = app.indexOf("  // What a message answers", start);
  assert.ok(start >= 0 && end > start);
  const context = {
    esc: String, sepTime: () => "17:12", ico: (name) => `[${name}]`, ICON_PIN: "[pin]",
    DuomuI18n: { t: (key) => key },
  };
  const html = vm.runInNewContext(app.slice(start, end) + '\nmsgActs({ id: "e123" }, "2026-12-10T17:12:00Z", false)', context);
  const markers = ["data-copy=", "data-re=", "data-pin=", "data-share-card=", "data-feedback-entry=", '<span class="t">'];
  const positions = markers.map((marker) => html.indexOf(marker));
  assert.ok(positions.every((position) => position >= 0), html);
  assert.deepEqual(positions, [...positions].sort((a, b) => a - b));
  assert.doesNotMatch(html, /data-feedback="/);
  assert.match(html, /\[message-square-warning\]/);
});

test("side-session action rows reuse copy, quote-to-main, share, feedback and time without pin", () => {
  const app = readAppSource();
  const start = app.indexOf("  const ICON_COPY");
  const end = app.indexOf("  // What a message answers", start);
  assert.ok(start >= 0 && end > start);
  const context = {
    esc: String, sepTime: () => "22:38", ico: (name) => `[${name}]`, ICON_PIN: "[pin]",
    DuomuI18n: { t: (_key, _p, fb) => fb || _key },
  };
  const { assistantHTML, userHTML } = vm.runInNewContext(
    app.slice(start, end) + '\n({ assistantHTML: sideMsgActs("nm:7", { user: false, at: 1765809480000, done: false }), userHTML: sideMsgActs("nm:6", { user: true, at: 1765809480000, done: true }) })',
    context,
  );
  const assistantMarkers = ["data-copy=", "data-quote-main=", "re-dest", "data-share-card=", "data-feedback-entry=", '<span class="t">'];
  const assistantPos = assistantMarkers.map((m) => assistantHTML.indexOf(m));
  assert.ok(assistantPos.every((p) => p >= 0), assistantHTML);
  assert.deepEqual(assistantPos, [...assistantPos].sort((a, b) => a - b));
  assert.doesNotMatch(assistantHTML, /data-pin=/);
  assert.doesNotMatch(assistantHTML, /re-dest-tip/);
  assert.match(assistantHTML, /data-quote-main="nm:7" data-tip=/);
  assert.match(assistantHTML, /\[arrow-up-right\]/);
  assert.match(assistantHTML, /\[message-square-warning\]/);

  const userMarkers = ['<span class="t">', "data-copy=", "data-quote-main="];
  const userPos = userMarkers.map((m) => userHTML.indexOf(m));
  assert.ok(userPos.every((p) => p >= 0), userHTML);
  assert.deepEqual(userPos, [...userPos].sort((a, b) => a - b));
  assert.doesNotMatch(userHTML, /data-pin=|data-share-card=|data-feedback-entry=/);
  assert.match(userHTML, /\[check\]/);
});

test("diagnostics uses a closed whitelist, bounded workers, and no route query", () => {
  const { diagnostics } = diagnosticsEnvironment();
  for (let i = 0; i < 7; i++) diagnostics.recordAPI(`/api/example?token=secret-${i}`, "post", 500 + i, 12.4);
  diagnostics.recordException({ name: "TypeError", message: "bad value", stack: "private-stack-frame" }, {
    filename: "https://example.test/static/app.js?token=source-secret", lineno: 42,
  });
  const result = diagnostics.collect({
    webBuild: "build-1",
    state: { ok: true, machines: [
      { id: "", local: true, version: "v1.2.3" },
      { id: "node", online: true },
      { id: "offline", online: false },
    ] },
    sup: {
      router: { kind: "claude", status: "idle", context: 23 },
      workers: Array.from({ length: 10 }, (_, i) => ({ name: `worker-${i}`, kind: "codex", status: "working" })),
    },
    workerStatus: (w) => w.status,
  });
  assert.deepEqual(Object.keys(result).sort(), ["errors", "online_nodes", "route", "router", "skin", "theme", "user_agent", "version", "viewport", "workers"]);
  assert.equal(result.route, "#/collie");
  assert.equal(result.viewport, "390×844");
  assert.equal(result.version, "Web build-1 · Hub v1.2.3");
  assert.equal(result.online_nodes, 2);
  assert.equal(result.router, "claude · idle · ctx 23%");
  assert.equal(result.workers.length, 8);
  assert.equal(result.errors.length, 5);
  assert.match(result.errors[0], /TypeError: bad value @ app\.js:42/);
  assert.match(result.errors[1], /→ 506/);
  assert.ok(!result.errors.some((line) => /→ 50[01]\b/.test(line)), "oldest errors should leave the five-item ring");
  const serialized = JSON.stringify(result);
  for (const forbidden of ["route-secret", "source-secret", "private-stack-frame", "secret-0", "secret-1", "?token="]) {
    assert.ok(!serialized.includes(forbidden), `${forbidden} leaked in ${serialized}`);
  }
  assert.ok(serialized.includes("?token=") === false, "query strings must never be retained");
});

test("successful authentication can clear pre-login diagnostic probes", () => {
  const { diagnostics } = diagnosticsEnvironment();
  for (const path of ["/api/hubs", "/api/state", "/api/session", "/api/super"]) diagnostics.recordAPI(path, "GET", 401, 4);
  assert.equal(diagnostics.collect().errors.length, 4);
  diagnostics.clear();
  assert.equal(diagnostics.collect().errors.length, 0);
  const auth = read("app-auth-state.js");
  assert.equal((auth.match(/duomuFeedbackDiagnostics\?\.clear\(\)/g) || []).length, 2, "login and pair must clear before the authenticated boot");
  assert.doesNotMatch(read("app.js"), /duomuFeedbackDiagnostics\?\.clear\(\)/, "authenticated boot failures must remain available for feedback");
});

test("diagnostic redaction removes credentials without dropping API metadata", () => {
  const { diagnostics } = diagnosticsEnvironment();
  const clean = diagnostics.sanitize("Authorization: Bearer bearer-secret\nAuthorization: Basic Zm9vOmJhcg==\nCookie: one=cookie-secret; two=cookie-secret\nhttps://user:pass@example.test/private\nPOST /api/super/say?access_token=query-secret → 500 (8ms)");
  assert.match(clean, /POST \/api\/super\/say → 500 \(8ms\)/);
  for (const secret of ["bearer-secret", "cookie-secret", "query-secret", "access_token=", "Zm9vOmJhcg==", "user:pass"]) assert.ok(!clean.includes(secret), clean);
  assert.ok(!/[\r\n\t]/.test(clean), clean);
  const { diagnostics: safari } = diagnosticsEnvironment("Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Mobile/15E148 Safari/604.1");
  assert.match(safari.userAgentSummary(), /^Safari 18\.2 · iOS 18\.2$/);
});

test("feedback submission keeps retry id, router-scoped screenshot, and existing option flow", () => {
  const source = read("app-feedback.js");
  assert.match(source, /feedbackClientID = duomuShareStorage\.newID\(\)/);
  assert.match(source, /client_id: feedbackClientID/);
  assert.match(source, /"\/api\/super\/feedback", \{\s+hub: false,/);
  assert.match(source, /query\.set\("machine", machine\)/);
  assert.match(source, /screenshot_machine: screenshot\.machine/);
  assert.match(source, /SCREENSHOT_TYPES\.has\(file\?\.type\)/);
  assert.match(source, /pending\.uploaded \|\| await uploadScreenshot/);
  assert.match(source, /shared\.plainLine/);
  assert.match(source, /\{ id: result\.entry \}/);
  assert.match(source, /if \(err\.message === "unauthorized"\)/);
  assert.doesNotMatch(source, /err\.status === 401/);
  assert.match(source, /form\.requestSubmit\(\)/);
  assert.doesNotMatch(source, /github|issue create/i);
  const hubs = read("app-hubs.js");
  assert.match(hubs, /err\?\.name === "AbortError"/);
  assert.doesNotMatch(hubs, /(?<![.\w])performance\.now\(\)/);
  assert.match(hubs, /recordAPI\(path, method, res\.status/);
  assert.match(hubs, /recordAPI\(path, method, 0/);
  const go = readFileSync(new URL("../../internal/duomu/feedback.go", import.meta.url), "utf8");
  assert.match(go, /--opt "提交 issue" --opt "修改后提交" --opt "不提交"/);
  assert.match(go, /clientID := clip\(body\.ClientID/);
});

test("diagnostics skips benign browser ResizeObserver loop notifications and reports real errors", () => {
  const { diagnostics, listeners } = diagnosticsEnvironment();
  const event = { error: null, filename: "", lineno: 0 };
  const message = "ResizeObserver loop completed with undelivered notifications.";
  listeners.error({ ...event, message });
  listeners.error({ ...event, message: "ResizeObserver loop limit exceeded" });
  assert.equal(diagnostics.collect().errors.length, 0);

  listeners.error({ ...event, message, error: new Error(message) });
  listeners.error({ ...event, message: "Script error." });
  const errors = diagnostics.collect().errors;
  assert.equal(errors.length, 2);
  assert.ok(errors[0].endsWith("Error: Script error."));
  assert.ok(errors[1].endsWith("Error: " + message));
});

test("header status ResizeObserver defers layout checks to a single animation frame", () => {
  const source = read("app-header-status.js");
  assert.match(source, /new ResizeObserver\(\(\) => \{\s*if \(fitFrame\) return;\s*fitFrame = requestAnimationFrame\(\(\) => \{\s*fitFrame = 0;\s*fitHeaderStatus\(\);/);
});
