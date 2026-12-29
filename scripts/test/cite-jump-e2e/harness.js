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
  // Cross-hub tests boot with ?e2e_hubs=1 so /api/hubs advertises a remote hub
  // whose tagged machine ids ("node-a!hub-a", "!hub-a") route back to it.
  const remoteHubs = new URLSearchParams(location.search).has("e2e_hubs")
    ? [{ key: "hub-a", name: "Hub A", url: "http://hub-a.test", token: "tok-a" }]
    : [];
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
      // The hub always sends a read cursor; default to everything read.
      read: state.read || buildRead(state.entries.at(-1)?.id || ""),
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
      agents: state.agents,
      machines: [
        { id: "", name: "hub", local: true, online: true, hub: true },
        { id: "devnode", name: "devnode", local: false, online: false, hub: false },
        { id: "dup-one", name: "dup", local: false, online: true, hub: false },
        { id: "dup-two", name: "dup", local: false, online: true, hub: false },
        // node-a was renamed away from "old-box"; node-b now owns that display name.
        { id: "node-a", name: "new-name", local: false, online: true, hub: false },
        { id: "node-b", name: "old-box", local: false, online: true, hub: false },
      ],
      shells: [], ok: true,
    };
  }
  // The remote hub's own untagged fleet; tagState() in app-auth-state adds the !hub-a tags.
  function remotePaneState() {
    return {
      agents: [],
      machines: [
        { id: "", name: "hub-a-host", local: true, online: true },
        { id: "node-a", name: "remote-box", local: false, online: true },
      ],
      shells: [], ok: true,
    };
  }
  // Citation e2e file scenarios, switched via __e2e.setFileScenario.
  let fileScenario = "match";
  let fileCalls = 0, directoryCalls = 0;
  const fileURLs = [];
  const FILE_LINES = [
    "package main",
    "",
    "func main() {",
    "\tfmt.Println(\"line 4\")",
    "\tfmt.Println(\"line 5\")",
    "\tfmt.Println(\"line 6\")",
    "\treturn",
    "}",
    "",
    "func helper() string {",
    "\treturn \"ok\"",
    "}",
  ];
  const LONG_LINES = Array.from({ length: 120 }, (_, i) => `line ${i + 1}`);
  const MD_LINES = ["# Doc", "", "See [the other file](other.md) for details.", "", "More text."];
  const fileResponse = (version, kind = "text", { text = FILE_LINES.join("\n") + "\n", path = "/tmp/cite-sample.go", truncated = false } = {}) =>
    new Response(text, { status: 200, headers: {
      "content-type": "text/plain",
      "X-File-Kind": kind,
      "X-File-Version": version,
      "X-File-Size": String(truncated ? new Blob([text]).size + 1024 * 1024 : new Blob([text]).size),
      "X-File-Path": path,
    } });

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
        if (this.url.includes("/api/events")) {
          const isRemote = remoteHubs.some((h) => this.url.startsWith(h.url));
          this.emit("state", isRemote ? remotePaneState() : paneState());
        }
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
    // Remote-hub requests carry a fake test origin; answer them from the same
    // deterministic handler so tagged-id routing can be asserted end to end.
    if (url.host !== location.host && !remoteHubs.some((h) => url.host === new URL(h.url).host)) {
      return Promise.reject(new TypeError("network error"));
    }
    const method = (init.method || "GET").toUpperCase();
    const body = init.body ? JSON.parse(init.body) : {};
    if (p === "/api/session") return json({ ok: true });
    if (p === "/api/hubs") return json({ hubs: remoteHubs });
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
    if (p === "/api/super/seen" || p === "/api/super/typing" || p === "/api/super/pin" ||
        p === "/api/super/dismiss" || p === "/api/super/decide") return json({ ok: true });
    if (p === "/api/ext/header-status") return json({ slots: [] });
    if (p === "/api/super/lark-artifact/read" && /\/sheets\//.test(body.url)) {
      return json({ kind: "sheet", format: "csv", url: body.url, browser_url: body.url, title: "排期",
        content: "[row=1] 任务,负责人\n[row=2] 设计,小王\n[row=3] 开发,小李", row_indices: [1, 2, 3], col_indices: ["A", "B"],
        location: { sheet_title: "Sheet1", actual_range: "A1:B3" } });
    }
    if (p === "/api/super/lark-artifact/read") {
      return json({ kind: "docx", format: "xml", url: body.url, browser_url: body.url + "?lk_jump_to_browser=true", title: "Doc", revision_id: 3,
        content: "<h1 id=\"h1\">飞书正文</h1><p id=\"p1\">第一段</p>", location: {} });
    }
    if (p === "/api/file/directory") { directoryCalls++; return json({ entries: [] }); }
    if (p === "/api/file") {
      fileCalls++;
      fileURLs.push(url.href);
      if (fileScenario === "lost") return json({ error: "在这台电脑上都没找到这个文件。" }, 404);
      if (fileScenario === "offline") return Promise.reject(new TypeError("Failed to fetch"));
      if (fileScenario === "directory") return Promise.resolve(fileResponse("3f9a1c2", "directory"));
      if (fileScenario === "binary") return Promise.resolve(fileResponse("3f9a1c2", "download"));
      if (fileScenario === "truncated") {
        return Promise.resolve(fileResponse("3f9a1c2", "text", { text: LONG_LINES.join("\n") + "\n", truncated: true }));
      }
      if (fileScenario === "markdown") {
        if (!url.search.includes("doc.md")) return Promise.resolve(fileResponse("3f9a1c2", "text", { text: "other file\n", path: "/tmp/other.md" }));
        return Promise.resolve(fileResponse("3f9a1c2", "text", { text: MD_LINES.join("\n") + "\n", path: "/tmp/doc.md" }));
      }
      return Promise.resolve(fileResponse(fileScenario === "updated" ? "8ab44d0" : "3f9a1c2"));
    }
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
    setFileScenario: (name) => { fileScenario = name; fileCalls = 0; directoryCalls = 0; fileURLs.length = 0; },
    fileCounters: () => ({ fileCalls, directoryCalls }),
    fileURLs: () => [...fileURLs],
    // A quote header exactly like file-quotes.js format() emits on send.
    quoteText(node = "hub", { machine = node === "hub" ? "" : node, proven = true, a = 4, b = 6, path = "/tmp/cite-sample.go" } = {}) {
      const range = a === b ? `第 ${a} 行` : `第 ${a}–${b} 行`;
      const provenance = proven ? ` · 机器 ${machine || "本机"}` : "";
      return `[引用 1] ${node}:${path} · ${range} · 版本 3f9a1c2${provenance}（12:00 读取）\n> fmt.Println("line 4")\n> fmt.Println("line 5")\n> fmt.Println("line 6")\n意见：核对这三行`;
    },
    // Legacy headers carry only a display name and no stable machine id.
    legacyQuoteText(node = "hub") {
      return this.quoteText(node, { proven: false });
    },
    async nextFrame() {
      for (let i = 0; i < 3; i++) await new Promise((r) => requestAnimationFrame(r));
      await new Promise((r) => setTimeout(r, 30));
    },
  };
})();
