// Preserve omitted fields, enabled state, and next_run anchor during partial timer edits in the browser-only demo.
(() => {
  const demoFetch = window.fetch.bind(window);
  const stateOverrides = new Map();
  const patchTimer = (t) => {
    if (!t || !stateOverrides.has(t.id)) return t;
    const ov = stateOverrides.get(t.id);
    const out = { ...t, enabled: ov.enabled };
    if (ov.hasNext) out.next_run = ov.next_run;
    else delete out.next_run;
    return out;
  };

  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const path = url.pathname;
    const method = (init?.method || (typeof input === "object" && input?.method) || "GET").toUpperCase();

    if (path === "/api/super/timers" && method === "GET") {
      const res = await demoFetch(input, init);
      if (!res.ok || !stateOverrides.size) return res;
      const data = await res.json();
      if (Array.isArray(data.timers)) data.timers = data.timers.map(patchTimer);
      return Response.json(data, { status: res.status, headers: res.headers });
    }

    if (path === "/api/super/timers" && method === "POST" && init?.body) {
      const body = JSON.parse(init.body);
      const res = await demoFetch(input, init);
      if (!res.ok || !body.at) return res;
      const data = await res.json();
      const added = Array.isArray(data.timers) ? data.timers.at(-1) : null;
      if (added?.id) stateOverrides.set(added.id, { enabled: true, hasNext: true, next_run: body.at });
      if (Array.isArray(data.timers)) data.timers = data.timers.map(patchTimer);
      return Response.json(data, { status: res.status, headers: res.headers });
    }

    if (path.startsWith("/api/super/timers/") && method === "POST") {
      const rest = path.slice("/api/super/timers/".length);
      if (rest.endsWith("/delete")) {
        stateOverrides.delete(decodeURIComponent(rest.slice(0, -"/delete".length)));
        return demoFetch(input, init);
      }
      const id = decodeURIComponent(rest);
      const body = init?.body ? JSON.parse(init.body) : {};
      const listRes = await demoFetch("/api/super/timers");
      const listData = listRes.ok ? await listRes.json() : { timers: [] };
      const rawPrev = (listData.timers || []).find((x) => x.id === id);
      if (!rawPrev) return demoFetch(input, init);
      const prev = patchTimer(rawPrev);
      const hasPrevNext = Object.prototype.hasOwnProperty.call(prev, "next_run") && !!prev.next_run;
      const hasSpec = Object.prototype.hasOwnProperty.call(body, "spec");
      const merged = {
        spec: hasSpec ? body.spec : prev.spec,
        text: Object.prototype.hasOwnProperty.call(body, "text") ? body.text : prev.text,
        target: Object.prototype.hasOwnProperty.call(body, "target") ? body.target : (prev.target || ""),
        thread: Object.prototype.hasOwnProperty.call(body, "thread") ? body.thread : (prev.thread || ""),
      };
      if (Object.prototype.hasOwnProperty.call(body, "title")) merged.title = body.title;
      const res = await demoFetch(input, { ...init, body: JSON.stringify(merged) });
      if (!res.ok) return res;
      const updated = await res.json();
      if (!hasSpec) {
        stateOverrides.set(id, { enabled: !!prev.enabled, hasNext: hasPrevNext, next_run: prev.next_run });
      } else {
        const recompute = String(body.spec || "").trim() !== String(prev.spec || "").trim() || !prev.enabled || !hasPrevNext || !!body.at || !!body.timezone || body.tz_offset !== undefined;
        if (!recompute) {
          stateOverrides.set(id, { enabled: true, hasNext: true, next_run: prev.next_run });
        } else if (body.at) {
          stateOverrides.set(id, { enabled: true, hasNext: true, next_run: body.at });
        } else {
          stateOverrides.delete(id);
        }
      }
      return Response.json(patchTimer(updated), { status: res.status, headers: res.headers });
    }

    return demoFetch(input, init);
  };
})();
