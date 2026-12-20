/* Bounded, credential-free diagnostics for the feedback dialog. */
(() => {
  "use strict";
  const MAX_ERRORS = 5;
  const errors = [];
  const secret = /(authorization|token|secret|password|passwd|api[_-]?key|access[_-]?key|private[_-]?key|令牌|密码|凭证)(\s*[:=：]\s*)(?:Bearer\s+)?("[^"]*"|'[^']*'|[^\s,;，；]+)/gi;
  const cookie = /(?:cookie|set-cookie)\s*[:=]\s*[^\r\n]+/gi;
  const authorization = /(authorization\s*[:=：]\s*)[^\r\n]+/gi;
  const userinfo = /(https?:\/\/)[^\s/@:]+:[^\s/@]+@/gi;
  const bearer = /\bBearer\s+[A-Za-z0-9._~+/=-]+/gi;
  const query = /(https?:\/\/[^\s?]+|\/api\/[^\s?]+|#\/[^\s?]+)\?[^\s]+/g;
  const clip = (value, limit) => {
    const text = String(value ?? "").trim();
    return text.length <= limit ? text : text.slice(0, limit) + "…";
  };
  function sanitize(value, limit = 500) {
    const text = String(value ?? "").replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f]/g, "").trim()
      .replace(cookie, "[REDACTED COOKIE]")
      .replace(authorization, "$1[REDACTED]")
      .replace(/[\n\t]+/g, " ")
      .replace(query, "$1")
      .replace(userinfo, "$1[REDACTED]@")
      .replace(bearer, "Bearer [REDACTED]")
      .replace(secret, "$1$2[REDACTED]");
    return clip(text, limit);
  }
  function record(text, at = Date.now()) {
    const clean = sanitize(text);
    if (!clean) return;
    errors.unshift({ at, text: clean });
    errors.length = Math.min(errors.length, MAX_ERRORS);
  }
  function recordException(reason, event = {}) {
    const error = reason && typeof reason === "object" ? reason : {};
    const message = error.message || event.message || (typeof reason === "string" ? reason : "Unknown error");
    const name = error.name || "Error";
    const filename = String(event.filename || "").split("?")[0].split("/").pop();
    const source = filename ? ` @ ${filename}:${event.lineno || 0}` : "";
    record(`${name}: ${message}${source}`);
  }
  function recordAPI(path, method, status, elapsed) {
    const endpoint = sanitize(String(path || "").split("?")[0], 300);
    const ms = Number.isFinite(elapsed) ? ` (${Math.max(0, Math.round(elapsed))}ms)` : "";
    record(`${String(method || "GET").toUpperCase()} ${endpoint} → ${status || "NETWORK"}${ms}`);
  }
  function clear() { errors.length = 0; }
  if (typeof globalThis.addEventListener === "function") {
    globalThis.addEventListener("error", (event) => {
      if (!event.error && /^ResizeObserver loop (?:completed with undelivered notifications\.?|limit exceeded)$/i.test(String(event.message || "").trim())) return;
      if (event.message || event.error) recordException(event.error, event);
    });
    globalThis.addEventListener("unhandledrejection", (event) => recordException(event.reason));
  }
  function userAgentSummary() {
    const ua = navigator.userAgent || "";
    const match = ua.match(/(?:Edg|OPR|Chrome|Firefox|Version)\/([\d.]+)/);
    const browserName = match?.[0].split("/")[0];
    const browser = match ? `${{ Edg: "Edge", OPR: "Opera", Version: "Safari" }[browserName] || browserName} ${match[1]}` : /Safari\//.test(ua) ? "Safari" : "Unknown browser";
    const os = /Android ([\d.]+)/.exec(ua)?.[0]
      || (/iPhone|iPad/.test(ua) ? `iOS ${/OS ([\d_]+)/.exec(ua)?.[1]?.replaceAll("_", ".") || "unknown"}` : "")
      || (/Windows NT ([\d.]+)/.exec(ua)?.[0] || "")
      || (/Mac OS X ([\d_]+)/.exec(ua)?.[0]?.replaceAll("_", ".") || "")
      || (/Linux/.test(ua) ? "Linux" : "Unknown OS");
    return sanitize(`${browser} · ${os}`, 240);
  }
  function collect({ state = {}, sup = {}, webBuild = "", workerStatus } = {}) {
    const machines = Array.isArray(state.machines) ? state.machines : [];
    const online = machines.filter((m) => m.local ? state.ok : m.online).length;
    const hub = machines.find((m) => m.hub || m.local || !m.id) || {};
    const router = sup.router || {};
    const workers = (Array.isArray(sup.workers) ? sup.workers : []).filter((w) => !w.ended).slice(0, 8)
      .map((w) => `${w.name || "worker"} · ${w.kind || "agent"} · ${workerStatus ? workerStatus(w) : w.status || "active"}`);
    return {
      route: sanitize(String(location.hash || "#/").split("?")[0], 300),
      viewport: `${innerWidth}×${innerHeight}`,
      theme: document.documentElement?.dataset.theme || "light",
      skin: document.documentElement?.dataset.skin || "default",
      version: sanitize([webBuild && `Web ${webBuild}`, hub.version && `Hub ${hub.version}`].filter(Boolean).join(" · "), 160),
      user_agent: userAgentSummary(),
      online_nodes: online,
      router: sanitize([router.kind || "unknown", router.status || "unknown", router.context != null && `ctx ${router.context}%`].filter(Boolean).join(" · "), 300),
      workers: workers.map((w) => sanitize(w, 200)),
      errors: errors.map((item) => `${new Date(item.at).toISOString()} ${item.text}`),
    };
  }
  globalThis.duomuFeedbackDiagnostics = { sanitize, record, recordException, recordAPI, clear, collect, userAgentSummary };
})();
