duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get hubsLoaded() { return hubsLoaded; }, set hubsLoaded(value) { hubsLoaded = value; },
    get hubs() { return hubs; }, set hubs(value) { hubs = value; },
    get remote() { return remote; },
    get tagged() { return tagged; },
    get hubSuffix() { return hubSuffix; },
    get hubOf() { return hubOf; },
    get untag() { return untag; },
    get routeReq() { return routeReq; },
    get tagIds() { return tagIds; },
    get api() { return api; },
    get dropEarly() { return dropEarly; },
    get openES() { return openES; },
    get paneURL() { return paneURL; },
  };

  // ───────────────────────────── other hubs
  // Hubs on networks that can't reach each other (a devbox, a cloud
  // computer, a Mac mini at home) can all be reached from this browser.
  // Their sessions join this sidebar with every id tagged "!<key>"; any
  // request that names a tagged id goes straight to that hub, with its token.
  let hubsLoaded;
  let hubs = [];              // [{ key, name, url, token }], kept on this hub
  const remote = new Map();   // key -> { state, ext, hist, online, es }
  const tagged = (v, k) => v?.endsWith("!" + k) ? v : (v || "") + "!" + k;
  const hubSuffix = (id) => id?.includes("!") ? id.slice(id.lastIndexOf("!")) : "";
  const hubMarks = (h) => ["!" + h.key, "%21" + h.key];
  const hubOf = (text) => hubs.find((h) => hubMarks(h).some((m) => text.includes(m))) || null;
  const untag = (text, h) => hubMarks(h).reduce((t, m) => t.split(m).join(""), text);
  function routeReq(path, body, hub) {
    const b = body === undefined ? undefined : JSON.stringify(body);
    // An explicit false keeps free-text requests on this hub.
    const h = hub === false ? null : hub || hubOf(path + (b || ""));
    if (!h) return { url: path, body: b, hub: null };
    return { url: h.url + untag(path, h), body: b && untag(b, h), hub: h };
  }
  // Ids in a remote hub's answers get its tag, so follow-up requests route back.
  function tagIds(v, k, depth = 0) {
    if (depth > 3 || !v || typeof v !== "object") return v;
    if (Array.isArray(v)) return v.map((x) => tagIds(x, k, depth + 1));
    const out = { ...v };
    for (const f of ["pane_id", "workspace_id", "pane"]) if (typeof out[f] === "string" && out[f]) out[f] = tagged(out[f], k);
    if (typeof out.machine === "string") out.machine = tagged(out.machine, k);
    for (const [f, x] of Object.entries(out)) if (x && typeof x === "object") out[f] = tagIds(x, k, depth + 1);
    return out;
  }
  // The page's head asks for boot's data before the scripts load (index.html).
  // Each answer serves one call; an old or failed one is asked for again.
  const EARLY_MAX_AGE_MS = 30000;
  function takeEarly(path, signal) {
    const early = globalThis.duomuEarlyAPI, hit = early.get(path);
    if (!hit) return null;
    early.delete(path);
    if (signal?.aborted || globalThis.performance.now() - hit.at > EARLY_MAX_AGE_MS) { hit.ctrl.abort(); return null; }
    signal?.addEventListener("abort", () => hit.ctrl.abort(), { once: true });
    return hit.res;
  }
  // Boot has asked for all it needs: what is left must not answer a later call.
  function dropEarly() {
    const early = globalThis.duomuEarlyAPI;
    if (!early) return;
    for (const { ctrl } of early.values()) ctrl.abort();
    early.close();
    globalThis.duomuEarlyAPI = null;
  }
  async function api(path, opts = {}) {
    const authVersion = typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0;
    const r = routeReq(path, opts.body, opts.hub);
    const headers = opts.body ? { "Content-Type": "application/json" } : {};
    // known: { tag, data } from the last answer. An unchanged one is not sent or parsed again.
    if (opts.known?.tag) headers["If-None-Match"] = opts.known.tag;
    if (r.hub) headers.Authorization = "Bearer " + r.hub.token;
    const method = opts.method || (opts.body ? "POST" : "GET"), now = () => globalThis.performance?.now?.() ?? Date.now(), started = now();
    const send = () => fetch(r.url, {
      method, headers, body: opts.upload ?? r.body, signal: opts.signal, keepalive: !!opts.keepalive,
      credentials: r.hub ? "omit" : "same-origin",
    });
    let res;
    try {
      const early = globalThis.duomuEarlyAPI && method === "GET" && !r.hub ? takeEarly(r.url, opts.signal) : null;
      res = await (early ? early.catch(send) : send());
    } catch (err) {
      if (err?.name === "AbortError") throw err;
      globalThis.duomuFeedbackDiagnostics?.recordAPI(path, method, 0, now() - started);
      // The browser's own wording is English and differs by engine. Callers tell
      // a lost connection by the TypeError itself, so only its text changes.
      if (err instanceof TypeError) err.message = globalThis.DuomuI18n?.t("hub.unreachable") ?? "连不上 hub，请检查网络后重试";
      throw err;
    }
    const unchanged = res.status === 304 && !!opts.known?.tag;
    if (!res.ok && !unchanged) globalThis.duomuFeedbackDiagnostics?.recordAPI(path, method, res.status, now() - started);
    if (!r.hub) (0, shared.noteBuild)(res.headers.get("X-Duomu-Web") || res.headers.get("X-Collie-Web"));
    // What was read before a sign-out must not reach the next account's page.
    const signedOut = () => method === "GET" && authVersion !== (typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0);
    if (unchanged) {
      if (signedOut()) throw new Error("signed out meanwhile");
      return opts.known.data;
    }
    let data = {};
    let badJSON = false;
    if (res.ok && opts.progress && res.headers.get("Content-Type")?.startsWith("application/x-ndjson")) {
      data = await readProgressFrames(res.body, opts.progress, opts.incomplete);
    } else if (res.status !== 204) {
      try { data = await res.json(); } catch (err) {
        // The headers came, the rest did not: that is a timeout or a lost line, not a bad answer.
        const cut = opts.signal?.aborted ? opts.signal.reason : res.ok && err instanceof TypeError ? err : null;
        if (cut) {
          if (cut.name !== "AbortError") globalThis.duomuFeedbackDiagnostics?.recordAPI(path, method, 0, now() - started);
          if (cut === err) err.message = globalThis.DuomuI18n?.t("hub.unreachable") ?? "连不上 hub，请检查网络后重试";
          throw cut;
        }
        badJSON = true;
      }
    }
    if (typeof opts.bootGen === "number" && typeof shared.authChanged === "function" && shared.authChanged()) throw new Error("the sign-in changed meanwhile"); // boot starts over
    if (res.status === 401) {
      const currentAuthVersion = typeof shared.signOutVersion === "number" ? shared.signOutVersion : 0;
      const staleBoot = !!opts.signal?.aborted ||
        (typeof opts.bootGen === "number" && typeof shared.bootGeneration === "number" && opts.bootGen !== shared.bootGeneration);
      // Only the session and boot generation that started this request may trigger the login transition.
      if (!r.hub && !staleBoot && authVersion === currentAuthVersion) (0, shared.showLogin)();
      throw Object.assign(new Error(r.hub ? (globalThis.DuomuI18n?.t("hub.unrecognized", { name: r.hub.name }) ?? `${r.hub.name} 不认这个浏览器了，在「设备」里重新添加它`) : "unauthorized"), { status: res.status });
    }
    if (!res.ok) {
      const missingRoute = !res.headers.get("Content-Type")?.startsWith("application/json") &&
        (res.status === 404 || res.status === 405);
      // HTTP/2 has no status text: a gateway's bare 502 still says what failed.
      const refused = data.code === "ha_fenced" && shared.writeRefused?.(data, !r.hub);
      throw Object.assign(new Error(refused || data.error || (missingRoute && opts.missingRouteMessage) || res.statusText || `HTTP ${res.status}`),
        { status: res.status, code: data.code || data.error_code, data });
    }
    if (badJSON) throw Object.assign(new Error("invalid JSON response"), { status: res.status });
    if (signedOut()) throw new Error("signed out meanwhile");
    const answer = r.hub ? tagIds(data, r.hub.key) : data;
    if (opts.known) Object.assign(opts.known, { tag: res.headers.get("ETag") || "", data: answer });
    return answer;
  }
  async function readProgressFrames(body, progress, incomplete = globalThis.DuomuI18n?.t("hub.incompleteHistory") ?? "会话记录没有读完，请重试") {
    const reader = body.pipeThrough(new TextDecoderStream()).getReader();
    let pending = "";
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) throw new Error(incomplete);
        const lines = (pending + value).split("\n");
        pending = lines.pop();
        for (const line of lines) {
          const frame = JSON.parse(line);
          if (frame.error) throw new Error(frame.error);
          if (!frame.progress) return frame;
          progress(frame.progress);
        }
      }
    } finally {
      reader.releaseLock();
    }
  }
  // EventSource can't set headers: a remote hub takes its token in the URL.
  function openES(path, hub) {
    const r = routeReq(path, undefined, hub);
    if (!r.hub) return new EventSource(path);
    return new EventSource(r.url + (r.url.includes("?") ? "&" : "?") + "access_token=" + encodeURIComponent(r.hub.token));
  }
  const paneURL = (id, rest) => `/api/panes/${encodeURIComponent(id)}/${rest}`;
});
