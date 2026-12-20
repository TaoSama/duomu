// Preserve omitted fields, enabled state, and next_run anchor during partial timer edits in the browser-only demo.
(() => {
  const demoFetch = window.fetch.bind(window);
  const stateOverrides = new Map();
  const agoISO = (min) => new Date(Date.now() - min * 60_000).toISOString();
  const historyStore = new Map([
    ["tm1", [
      { id: 1004, timer_id: "tm1", fired_at: agoISO(1), duration_ms: 0, status: "running", summary: "正在汇总进行中的任务进展与待确认项…", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
      { id: 1003, timer_id: "tm1", fired_at: agoISO(60 * 24), duration_ms: 14200, status: "ok", summary: "已巡检 4 项进行中任务，无阻塞项。", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
      { id: 1002, timer_id: "tm1", fired_at: agoISO(60 * 48), duration_ms: 21500, status: "failed", summary: "拉取构建节点状态超时，其余任务检查正常。", error_line: "ssh build-node-02: dial tcp 192.0.2.22:22: i/o timeout", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
      { id: 1001, timer_id: "tm1", fired_at: agoISO(60 * 72), duration_ms: 11800, status: "ok", summary: "已整理 3 项待跟进进展并汇总到主对话。", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
    ]],
    ["tm4", [
      { id: 2002, timer_id: "tm4", fired_at: agoISO(60 * 18), duration_ms: 18400, status: "ok", summary: "周中回归用例全部通过，无新增失败项。", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
      { id: 2001, timer_id: "tm4", fired_at: agoISO(60 * 96), duration_ms: 16900, status: "ok", summary: "发版前测试回归核对完成，校验结果一致。", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
    ]],
    ["tm5", [
      { id: 2502, timer_id: "tm5", fired_at: agoISO(60 * 10), duration_ms: 22100, status: "failed", summary: "同步 3 台节点时 dev-node-02 连接超时，其余 2 台检查正常。", error_line: "ssh dev-node-02: dial tcp 192.0.2.19:22: i/o timeout", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
      { id: 2501, timer_id: "tm5", fired_at: agoISO(60 * 22), duration_ms: 17600, status: "ok", summary: "3 台在线节点同步完成，磁盘最高占用 64%，无需清理。", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
    ]],
    ["tm3", [
      { id: 3001, timer_id: "tm3", fired_at: agoISO(50), duration_ms: 24300, status: "ok", summary: "已生成发布验收摘要，所有检查项均通过。", error_line: "", worker_or_thread_ref: "chat:main", ref_label: "Duomu" },
    ]],
  ]);
  const patchTimer = (t) => {
    if (!t || !stateOverrides.has(t.id)) return t;
    const ov = stateOverrides.get(t.id);
    const out = { ...t, enabled: ov.enabled };
    if (ov.hasNext) out.next_run = ov.next_run;
    else delete out.next_run;
    if (ov.paused !== undefined) out.paused = ov.paused;
    if (ov.paused && ov.paused_at) out.paused_at = ov.paused_at;
    else if (ov.paused === false) delete out.paused_at;
    return out;
  };
  const summarize = (list) => {
    let active = 0, paused = 0, closed = 0;
    for (const item of list) {
      if (!item.enabled) closed++;
      else if (item.paused) paused++;
      else active++;
    }
    return { total: list.length, active, paused, closed };
  };

  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    const path = url.pathname;
    const method = (init?.method || (typeof input === "object" && input?.method) || "GET").toUpperCase();

    if (path === "/api/super/timers" && method === "GET") {
      const res = await demoFetch(input, init);
      if (!res.ok || !stateOverrides.size) return res;
      const data = await res.json();
      if (Array.isArray(data.timers)) {
        data.timers = data.timers.map(patchTimer);
        data.summary = summarize(data.timers);
      }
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

    if (path.startsWith("/api/super/timers/") && path.endsWith("/history") && method === "GET") {
      const id = decodeURIComponent(path.slice("/api/super/timers/".length, -"/history".length));
      const listRes = await demoFetch("/api/super/timers");
      const listData = listRes.ok ? await listRes.json() : { timers: [] };
      const exists = (listData.timers || []).some((x) => x.id === id);
      if (!exists) return Response.json({ error: "no timer " + id }, { status: 404 });
      const statusFilter = url.searchParams.get("status") || "";
      const allRuns = (historyStore.get(id) || []).slice(0, 20);
      const counts = {
        total: allRuns.length,
        running: allRuns.filter((r) => r.status === "running").length,
        ok: allRuns.filter((r) => r.status === "ok").length,
        failed: allRuns.filter((r) => r.status === "failed").length,
      };
      const runs = statusFilter ? allRuns.filter((r) => r.status === statusFilter) : allRuns;
      return Response.json({ timer_id: id, retention: { max_runs: 20, max_days: 30 }, counts, runs });
    }

    if (path.startsWith("/api/super/timers/") && method === "POST") {
      const rest = path.slice("/api/super/timers/".length);
      if (rest.endsWith("/delete")) {
        const delId = decodeURIComponent(rest.slice(0, -"/delete".length));
        stateOverrides.delete(delId);
        historyStore.delete(delId);
        return demoFetch(input, init);
      }
      if (rest.endsWith("/pause")) {
        const pauseId = decodeURIComponent(rest.slice(0, -"/pause".length));
        const res = await demoFetch(input, init);
        if (!res.ok) return res;
        const pausedTimer = await res.json();
        const prev = stateOverrides.get(pauseId);
        const hasNext = prev ? prev.hasNext : (Object.prototype.hasOwnProperty.call(pausedTimer, "next_run") && !!pausedTimer.next_run);
        const nextRun = prev ? prev.next_run : pausedTimer.next_run;
        stateOverrides.set(pauseId, { enabled: !!pausedTimer.enabled, hasNext, next_run: nextRun, paused: true, paused_at: pausedTimer.paused_at || new Date().toISOString() });
        return Response.json(patchTimer(pausedTimer), { status: res.status, headers: res.headers });
      }
      if (rest.endsWith("/resume")) {
        const resumeId = decodeURIComponent(rest.slice(0, -"/resume".length));
        const res = await demoFetch(input, init);
        if (!res.ok) return res;
        const resumedTimer = await res.json();
        stateOverrides.set(resumeId, { enabled: !!resumedTimer.enabled, hasNext: !!resumedTimer.next_run, next_run: resumedTimer.next_run, paused: false });
        return Response.json(patchTimer(resumedTimer), { status: res.status, headers: res.headers });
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
        stateOverrides.set(id, { enabled: !!prev.enabled, hasNext: hasPrevNext, next_run: prev.next_run, paused: !!prev.paused, paused_at: prev.paused_at });
      } else {
        const recompute = String(body.spec || "").trim() !== String(prev.spec || "").trim() || !prev.enabled || !hasPrevNext || !!body.at || !!body.timezone || body.tz_offset !== undefined;
        if (!recompute) {
          stateOverrides.set(id, { enabled: true, hasNext: true, next_run: prev.next_run, paused: !!prev.paused, paused_at: prev.paused_at });
        } else if (body.at) {
          stateOverrides.set(id, { enabled: true, hasNext: true, next_run: body.at, paused: !!prev.paused, paused_at: prev.paused_at });
        } else if (prev.paused) {
          stateOverrides.set(id, { enabled: true, hasNext: !!updated.next_run, next_run: updated.next_run, paused: true, paused_at: prev.paused_at });
        } else {
          stateOverrides.delete(id);
        }
      }
      return Response.json(patchTimer(updated), { status: res.status, headers: res.headers });
    }

    return demoFetch(input, init);
  };
})();
