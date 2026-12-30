// Injected before any app script: mocks fetch + EventSource for the main
// conversation and exposes a deterministic control surface on window.__e2e.
(() => {
  "use strict";
  const listeners = { open: [], message: [], error: [] };
  const state = {
    entries: [],
    read: null,
    workers: [],
    pending: [],
    pinned: [],
    inboxPending: [],
    agents: [],
    router: { status: "idle", kind: "claude", alive: true, used: 0 },
    topics: [],
    olderByEdge: {},
    olderMore: false,
  };
  const seq = { n: 0 };
  // Tests can force the next /api/super/read echo to keep an unread count,
  // proving a local-progress echo must not flip the jump button state.
  let readEcho = null;
  const iso = (min = 0) => new Date(Date.now() - min * 60000).toISOString();

  function talkEntry(role, text, extra = {}) {
    return { id: "e" + (++seq.n), role, thread: "chat:main", text, at: iso(extra.ago || 0), ...extra };
  }

  function buildRead(cursorId, firstUnread, unread, latest) {
    return { id: cursorId, latest: latest || cursorId, first_unread: firstUnread || "", unread: unread || 0 };
  }

  function sup() {
    return {
      entries: state.entries,
      read: state.read,
      workers: state.workers,
      pending: state.pending,
      pinned: state.pinned,
      inbox_pending: state.inboxPending,
      agents: state.agents,
      router: state.router,
      topics: state.topics,
      earlier: state.olderMore,
      queued: 0, queued_router: 0, paused: false, workbench: false,
      supFreshness: Date.now(),
    };
  }
  function paneState() {
    return {
      agents: state.agents, machines: [], shells: [], ok: true,
    };
  }

  class FakeES {
    static instances = [];
    constructor(url) {
      this.url = String(url); this.readyState = 0;
      this.onopen = null; this.onerror = null; this.onmessage = null;
      this.ls = {}; this._listeners = new Map();
      FakeES.instances.push(this);
      queueMicrotask(() => {
        this.readyState = 1;
        this.onopen?.({ type: "open" });
        if (this.url.includes("/api/events")) this.emit("state", paneState());
        this.emit("super", sup());
      });
    }
    addEventListener(kind, fn) {
      if (!this._listeners.has(kind)) this._listeners.set(kind, new Set());
      this._listeners.get(kind).add(fn);
    }
    removeEventListener(kind, fn) { this._listeners.get(kind)?.delete(fn); }
    emit(kind, data) {
      const ev = { type: kind, data: JSON.stringify(data) };
      this._listeners.get(kind)?.forEach((fn) => fn(ev));
      if (kind === "message") this.onmessage?.(ev);
    }
    close() { this.readyState = 2; }
  }
  FakeES.CONNECTING = 0; FakeES.OPEN = 1; FakeES.CLOSED = 2;
  window.EventSource = FakeES;
  window.__e2eES = FakeES;

  const json = (data, status = 200) =>
    Promise.resolve(new Response(JSON.stringify(data), { status, headers: { "content-type": "application/json" } }));

  window.fetch = async (input, init = {}) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.origin);
    const p = url.pathname;
    const method = (init.method || "GET").toUpperCase();
    const body = init.body ? JSON.parse(init.body) : {};
    if (p === "/api/session") return json({ ok: true });
    if (p === "/api/state") return json(paneState());
    if (p === "/api/super") return json(sup());
    if (p === "/api/super/settings") return json({ settings: {} });
    if (p === "/api/super/aliases") return json({ machines: [], aliases: [] });
    if (p === "/api/super/read") {
      // Echo an authoritative snapshot for the persisted cursor.
      const id = body.id || state.read?.id;
      const latest = state.read?.latest || id;
      if (readEcho) state.read = { id, latest, ...readEcho };
      else state.read = { id, latest, first_unread: "", unread: 0 };
      return json(state.read);
    }
    if (p === "/api/super/earlier") {
      const params = new URLSearchParams(url.search);
      const edge = params.get("before") || params.get("around") || params.get("after") || "";
      const older = state.olderByEdge[edge] || [];
      return json({
        entries: older,
        before: older.length ? older[0].id : "",
        after: "",
        more: state.olderResponseMore || false,
        newer: false,
      });
    }
    if (p === "/api/super/say") {
      const entry = talkEntry("user", body.text || "", { client_id: body.client_id });
      state.entries = [...state.entries, entry];
      state.read = buildRead(entry.id);
      pushSuper();
      return json({ ok: true, entry: entry.id, text: entry.text });
    }
    if (p === "/api/super/search") {
      const q = (url.searchParams.get("q") || "").toLowerCase();
      const matched = state.entries
        .filter((e) => !q || String(e.text || "").toLowerCase().includes(q) || e.id.toLowerCase() === q)
        .map((e) => ({ id: e.id, role: e.role, text: e.text, snippet: e.text, at: e.at, topic: e.topic || "" }));
      return json({ results: matched, total: matched.length, has_more: false });
    }
    if (p === "/api/super/seen" || p === "/api/super/typing" || p === "/api/super/pin" ||
        p === "/api/super/dismiss" || p === "/api/super/decide") return json({ ok: true });
    if (p === "/api/ext/header-status") return json({ slots: [] });
    if (method === "POST") return json({ ok: true });
    return json({});
  };

  function pushSuper() {
    for (const es of FakeES.instances) es.emit("super", sup());
  }

  // Deterministic async-height injection: grow an element above the anchor.
  function grow(selector, px) {
    const el = document.querySelector(selector);
    if (!el) return false;
    el.style.minHeight = (el.offsetHeight + px) + "px";
    return true;
  }

  const dom = {
    scroller: () => document.querySelector("#v-duomu .viewer.chatbg"),
    msgEl: (id) => document.querySelector(`#super-thread .msg[data-id="${id}"]`),
    metrics(id) {
      const sc = dom.scroller(), el = dom.msgEl(id);
      return {
        scrollTop: Math.round(sc.scrollTop * 10) / 10,
        top: el ? Math.round(el.getBoundingClientRect().top * 10) / 10 : null,
        connected: el ? el.isConnected : false,
      };
    },
    viewport() { const s = dom.scroller(); return { h: s.clientHeight, sh: s.scrollHeight }; },
    seedConversation(n = 40, unreadFrom = 0) {
      const list = [];
      for (let i = 1; i <= n; i++) {
        const role = i % 2 ? "user" : "collie";
        list.push(talkEntry(role,
          "条目 e" + i + "：" + "用于撑起滚动高度的正文内容，需要超过一行才能形成稳定的卡片高度。".repeat(2),
          { ago: (n - i) * 2 }));
      }
      state.entries = list;
      if (unreadFrom && unreadFrom <= n) {
        const first = list[unreadFrom - 1];
        state.read = buildRead(list[unreadFrom - 2]?.id || first.id, first.id, n - unreadFrom + 1, list[n - 1].id);
      } else {
        state.read = buildRead(list[n - 1].id);
      }
      pushSuper();
      return list.map((x) => x.id);
    },
    insertSpacerAbove(id, px) {
      const targetRow = dom.msgEl(id)?.closest("#super-thread > *");
      if (!targetRow) return false;
      const spacer = document.createElement("div");
      spacer.id = "async-spacer";
      spacer.style.cssText = "height:" + px + "px;line-height:0;font-size:0;margin:0;padding:0;border:0;";
      document.querySelector("#super-thread").insertBefore(spacer, targetRow);
      return true;
    },
    setSpacer(px) { const s = document.querySelector("#async-spacer"); if (s) s.style.height = px + "px"; },
    // Configure a history page served for /api/super/earlier?before=<edge>.
    seedOlderPage(edge, olderEntries, { more = false } = {}) {
      // While the page is unloaded, advertise that older history exists so the
      // app's canLoadOlder gate opens; the response's more:false closes it.
      state.olderMore = true;
      state.olderByEdge[edge] = olderEntries;
      state.olderResponseMore = more;
      pushSuper();
    },
    // Realistic Mermaid/image growth: a canvas inside an existing managed card
    // above the anchor expands 0 -> px. The row node itself is always reused.
    growInside(entryId, px) {
      const host = dom.msgEl(entryId);
      if (!host) return false;
      let canvas = host.querySelector(".e2e-canvas");
      if (!canvas) {
        canvas = document.createElement("div");
        canvas.className = "e2e-canvas";
        canvas.style.cssText = "height:0;overflow:hidden;";
        host.prepend(canvas);
      }
      canvas.style.height = px + "px";
      return true;
    },
    // A real sandboxed iframe inside a managed row: detaching the row through
    // a fragment (the r1 regression) would reload it and bump the counter.
    injectProbeIframe(entryId) {
      const host = dom.msgEl(entryId);
      if (!host) return false;
      let frame = host.querySelector("iframe.e2e-probe-frame");
      if (frame) return true;
      frame = document.createElement("iframe");
      frame.className = "e2e-probe-frame";
      frame.srcdoc = "<body>probe</body>";
      window.__e2eProbe = { loads: 0, frame };
      frame.addEventListener("load", () => { window.__e2eProbe.loads++; });
      host.append(frame);
      return true;
    },
  };

  window.__e2e = {
    iso, talkEntry, buildRead, sup,
    setEntries(list) { state.entries = list; pushSuper(); },
    setRead(read) { state.read = read; pushSuper(); },
    setReadEcho(echo) { readEcho = echo; },
    setWorkers(workers) { state.workers = workers; state.agents = workers.map((w) => ({
      pane_id: w.pane_id, name: w.name, status: w.ended ? "idle" : (w.status || "working"), kind: w.kind || "claude", cwd: w.cwd || "", quiet_ask: false, ask_muted: false,
    })); pushSuper(); },
    push: pushSuper,
    grow,
    dom,
    raw: state,
    async nextFrame() {
      for (let i = 0; i < 3; i++) await new Promise((r) => requestAnimationFrame(r));
      await new Promise((r) => setTimeout(r, 30));
    },
  };
})();
