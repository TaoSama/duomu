duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get skeletonHTML() { return skeletonHTML; },
    get DIRECT_TIMEOUT_MS() { return DIRECT_TIMEOUT_MS; },
    get paneMachine() { return paneMachine; },
    get directOf() { return directOf; },
    get directOfMachine() { return directOfMachine; },
    get directAt() { return directAt; },
    get directURL() { return directURL; },
    get probeDirect() { return probeDirect; },
    get probeDirectMachine() { return probeDirectMachine; },
    get dropDirect() { return dropDirect; },
    get dropDirectMachine() { return dropDirectMachine; },
    get postPane() { return postPane; },
    get showRaw() { return showRaw; }, set showRaw(value) { showRaw = value; },
    get resetChat() { return resetChat; },
    get openChat() { return openChat; },
    get scroller() { return scroller; },
    get nearBottom() { return nearBottom; },
    get stick() { return stick; },
    get applyPatch() { return applyPatch; },
    get threadMsgs() { return threadMsgs; },
    get trackSend() { return trackSend; },
    get withSending() { return withSending; },
    get earlierCursor() { return earlierCursor; },
    get resetEarlier() { return resetEarlier; },
    get loadEarlier() { return loadEarlier; },
    get primeThread() { return primeThread; },
    get setThreadProgress() { return setThreadProgress; },
    get threadLoadError() { return threadLoadError; },
    get keepThread() { return keepThread; },
    get sameMessages() { return sameMessages; },
    get forgetAllThreads() { return forgetAllThreads; },
    get forgetClosedThreads() { return forgetClosedThreads; },
    get took() { return took; },
  };

  // ───────────────────────────── terminals straight from this computer
  // A pane on the computer this browser runs on can be reached at that
  // node's local port (direct.go) instead of through the hub: a keystroke
  // and its echo then stay on the machine. The hub offers it only to a
  // browser at the node's address. A rejected token goes through the hub.
  const DIRECT_RETRY_MS = 5 * 60e3, DIRECT_TIMEOUT_MS = 3000;
  const directs = new Map(); // machine → { base, token, until } | { until } (none for now) | a probe
  const paneMachine = (id) => !id || (0, shared.hubOf)(id) || !id.includes("@") ? "" : id.slice(id.lastIndexOf("@") + 1);
  function directOf(id) { return directOfMachine(paneMachine(id)); }
  function directOfMachine(m) {
    const d = directs.get(m);
    return d?.base && Date.now() < d.until ? d : null;
  }
  const directAt = (d, path) => `${d.base}${path}${path.includes("?") ? "&" : "?"}access_token=${encodeURIComponent(d.token)}`;
  const directURL = (d, id, rest) => directAt(d, `/api/panes/${encodeURIComponent(id.slice(0, id.lastIndexOf("@")))}/${rest}`);
  function probeDirect(id) { return probeDirectMachine(paneMachine(id)); }
  function probeDirectMachine(m) {
    const d = directs.get(m);
    if (!m) return Promise.resolve(null);
    if (d instanceof Promise) return d;
    if (d && Date.now() < d.until) return Promise.resolve(directOfMachine(m));
    const probe = (async () => {
      let got = null;
      try {
        const r = await (0, shared.api)("/api/direct", { body: { machine: m } });
        if (r.url && r.token && (await fetch(`${r.url}/api/hello?access_token=${encodeURIComponent(r.token)}`)).ok) {
          got = { base: r.url, token: r.token, until: Date.now() + Math.max(60, (r.ttl || 0) - 600) * 1000 };
        }
      } catch {} // not this computer, an older hub or node, or the browser won't: the hub's way
      directs.set(m, got || { until: Date.now() + DIRECT_RETRY_MS });
      return got;
    })();
    directs.set(m, probe);
    return probe;
  }
  // The node restarted (its tokens with it) or stopped: ask again soon.
  function dropDirect(id) { dropDirectMachine(paneMachine(id)); }
  function dropDirectMachine(m) {
    if (m && directs.get(m)?.base) directs.set(m, { until: Date.now() + 5000 });
  }
  async function postPane(id, kind, body, opts = {}) {
    const signal = opts.timeoutMs && typeof AbortSignal !== "undefined" && AbortSignal.timeout
      ? AbortSignal.timeout(opts.timeoutMs)
      : opts.signal;
    const d = directOf(id);
    if (d) {
      try {
        const res = await fetch(directURL(d, id, kind), {
          method: "POST", body: JSON.stringify(body), keepalive: !!opts.keepalive,
          signal: signal || AbortSignal.timeout(DIRECT_TIMEOUT_MS),
        });
        const data = await res.json().catch(() => ({}));
        if (res.ok) return data;
        if (res.status !== 401) throw Object.assign(new Error(data.error || res.statusText), { status: res.status, code: data.code, data });
      } catch (err) {
        if (!(err instanceof TypeError) && err.name !== "TimeoutError") throw err; // the node answered: a real error
        dropDirect(id);
        throw new Error(globalThis.DuomuI18n?.t("pane.directUncertain") ?? "无法确认终端已执行这次输入，请先检查终端", { cause: err });
      }
      dropDirect(id);
    }
    return (0, shared.api)((0, shared.paneURL)(id, kind), { body, signal, keepalive: !!opts.keepalive });
  }

  // ───────────────────────────── one agent: conversation
  let showRaw = false;
  function resetChat({ park = false } = {}) {
    const th = (0, shared.$)("#thread");
    window.duomuPaneStartup?.reset(th);
    resetEarlier(th, th._earlier?.url);
    if (park) shared.parkThread?.(th);
    th._threadKey = "";
    th.innerHTML = "";
    th.classList.remove("asking");
    const live = (0, shared.$)("#live");
    live.hidden = true;
    live.innerHTML = live._html = "";
    th._workerLive = th._plan = th._renderedMsgs = null;
    (0, shared.drawWorkerPlan)(th);
    th._sig = ""; th._msgs = null; th._blocks = null; th._restore = null; showRaw = false;
  }
  function openChat(id, restore = null) {
    const th = (0, shared.$)("#thread"), key = "p:" + id;
    resetEarlier(th, (c) => (0, shared.paneURL)(id, "earlier") + "?before=" + c);
    th._restore = restore && !restore.atBottom ? restore : null;
    const worker = () => (0, shared.workerAtPane)(id);
    const startup = window.duomuPaneStartup?.watch(th, {
      active: !!worker(),
      hasMessages: () => !!(th._msgs?.length || threadCache.get(key)?.msgs?.length),
      redraw: () => th._redraw?.(),
      screen: () => (0, shared.setMode)("screen"),
    }) || { update() {}, messages() {}, render() {} };
    const empty = () => {
      const w = worker();
      if (!w) return undefined;
      const status = th._workerStatus || w.status;
      if (status === "starting" || status === "shell" || status === "working") return globalThis.DuomuI18n?.t("pane.workerStarting") ?? "Worker 正在启动，正在等待会话记录…";
      if (status === "blocked" || status === "waiting") return globalThis.DuomuI18n?.t("pane.workerWaiting") ?? "Worker 正在等待确认";
      return globalThis.DuomuI18n?.t("pane.noTranscript") ?? "还没有会话记录。";
    };
    th._workerStatus = th._drawnWorkerStatus = th._workerLive = null;
    if (!th._msgs) primeThread(th, key, (0, shared.find)(id)?.machine || paneMachine(id) || (0, shared.hubOf)(id)?.name);
    const showPane = (msgs) => {
      startup.messages(msgs);
      keepThread(key, msgs, th._plan);
      (0, shared.drawThread)(withSending(key, msgs, th._workerLive?.queued), th, empty());
      startup.render();
    };
    const pane = (0, shared.openPaneStream)(() => ({ es: (0, shared.openES)((0, shared.paneURL)(id, "chat?patch=append" + (worker() ? "" : "&delegated=1"))) }), ({ listen, ready, retrying }) => {
      let received = false, unstructured = false, target;
      const drawn = () => { received = true; ready(); };
      // The server starts each connection with a reset before the snapshot.
      // Keep the previous frame until the snapshot can replace or extend it.
      listen("reset", () => { startup.update(""); if (received && !worker()) resetChat(); });
      listen("meta", (e) => {
        const meta = JSON.parse(e.data);
        unstructured = meta.structured === false;
        target = meta.target;
        if (meta.target) (0, shared.notePaneTarget)(id, "chat", meta.target, shared.stream);
        if (meta.status) th._workerStatus = meta.status;
      });
      listen("replay-progress", (e) => setThreadProgress(th, JSON.parse(e.data)));
      listen("startup", (e) => startup.update(JSON.parse(e.data).kind || ""));
      listen("load-error", (e) => { (0, shared.closeStream)(); threadLoadError(th, e); });
      listen("patch", (e) => {
        showPane(applyPatch(th, JSON.parse(e.data), retrying && !received));
        drawn();
      });
      listen("messages", (e) => { // an older computer
        resetEarlier(th, th._earlier?.url);
        th._msgs = null; th._plan = null;
        showPane(sameMessages(th._renderedMsgs || [], JSON.parse(e.data)));
        drawn();
      });
      const fallback = (text) => {
        if (worker()) {
          if (!received && !th._msgs && !threadCache.has(key)) showPane([]);
          drawn();
          return;
        }
        if (th._msgs) resetChat();
        (0, shared.drawFallback)(text);
        drawn();
      };
      listen("log", (e) => fallback(JSON.parse(e.data).text));
      listen("live", (e) => {
        const l = JSON.parse(e.data);
        typeof shared.delegated !== "undefined" && shared.delegated.signal(id, l.delegated_sig, target);
        th._workerStatus = l.status;
        if (!received && unstructured) fallback("");
        if (th._drawnWorkerStatus !== th._workerStatus) {
          th._drawnWorkerStatus = th._workerStatus;
          if (received) th._redraw?.();
        }
        const changedQueue = JSON.stringify(th._workerLive?.queued || []) !== JSON.stringify(l.queued || []);
        (0, shared.drawLive)(l);
        if (received && changedQueue) th._redraw?.();
        if (l.approval && l.approval_sig === undefined) (0, shared.refreshChatAsk)(id); // an older computer
      });
      listen("error", () => typeof shared.delegated !== "undefined" && shared.delegated.disconnected(id));
      listen("gone", () => { typeof shared.delegated !== "undefined" && shared.delegated.leave(); (0, shared.$)("#gone").hidden = false; if (!pane.answered) (0, shared.openRecordOf)(id); (0, shared.closeStream)(); });
    });
    th._redraw = () => {
      if (shared.stream === pane) {
        (0, shared.drawThread)(withSending(key, th._msgs ? threadMsgs(th) : threadCache.get(key)?.msgs || [], th._workerLive?.queued), th, empty());
        startup.render();
      }
    };
  }
  // Threads on a .viewer.chatbg scroll the viewer around them.
  const scroller = (el) => el.closest(".viewer.chatbg") || el;
  const nearBottom = (el) => { const s = scroller(el); return s.scrollHeight - s.scrollTop - s.clientHeight < 80; };
  const stick = (el, was) => {
    if (!was) return;
    const s = scroller(el);
    s.scrollTop = s.scrollHeight;
    requestAnimationFrame(() => { s.scrollTop = s.scrollHeight; }); // after images and code lay out
  };

  // A stream sends {base, from, msgs}: the first (and every reconnect) has
  // from === base and carries the whole view; later ones replace the
  // messages from position `from` on, and `base` moves when old ones fall off.
  function applyPatch(el, p, reconnecting = false) {
    let list = el._msgs, base = el._base;
    let drawn = list || el._renderedMsgs || [];
    const sameGeneration = p.generation && p.generation === el._generation;
    if (!list || el._generation !== p.generation || p.from === p.base || p.from < base || p.from > base + list.length) {
      const hasHistory = el._older || el._earlier?.loading;
      const join = reconnecting && sameGeneration && hasHistory && p.from === p.base ? reconnectOverlap(el, p) : -1;
      if (join < 0) resetEarlier(el, el._earlier?.url);
      if (join > 0) {
        if (!el._older) el._olderEarlier = el._liveEarlier; // keep an in-flight page's cursor
        el._older = (el._older || []).concat(list.slice(0, join));
        drawn = list.slice(join);
      }
      list = []; base = p.from;
    } else drawn = list.slice(p.from - base);
    list = list.slice(0, p.from - base);
    let appended;
    if (p.append_text && list.length) {
      const tail = list.at(-1);
      list[list.length - 1] = appended = { ...tail, text: (tail.text || "") + p.append_text };
    }
    list = list.concat(sameMessages(drawn, p.msgs));
    if (p.base > base) {
      if (el._older) el._older = el._older.concat(list.slice(0, p.base - base));
      list = list.slice(p.base - base); base = p.base;
    }
    el._msgs = list; el._base = base; el._generation = p.generation; el._liveEarlier = p.earlier || 0;
    el._plan = p.plan;
    // A single patch may grow an assistant message and also append a tool.
    const live = appended || list.at(-1);
    el._markdownStream = live?.kind === "assistant" && !live.turn_done && !live.turn_ms
      ? { message: live, id: JSON.stringify([p.generation, appended ? p.from - 1 : base + list.length - 1]) }
      : null;
    return threadMsgs(el);
  }
  // A snapshot repeats messages already on screen as new objects. Rows are
  // identified by their message object, so hand back the ones drawn before
  // for those that read the same, matching from the newest and in order.
  function sameMessages(drawn, msgs) {
    if (!drawn.length || !msgs.length) return msgs;
    const places = new Map();
    drawn.forEach((m, i) => {
      const key = JSON.stringify(m), at = places.get(key);
      if (at) at.push(i); else places.set(key, [i]);
    });
    const next = [...msgs];
    let limit = drawn.length;
    for (let i = next.length - 1; i >= 0; i--) {
      const at = places.get(JSON.stringify(next[i]));
      while (at?.length && at.at(-1) >= limit) at.pop();
      if (!at?.length) continue;
      limit = at.pop();
      next[i] = drawn[limit];
    }
    return next;
  }
  // Absolute positions can change when the server reopens the log from its tail.
  // Join at the byte cursor and matching messages, keeping the loaded prefix.
  function reconnectOverlap(el, p) {
    const before = el._msgs || [], after = p.msgs;
    const oldCursor = el._liveEarlier, newCursor = p.earlier || 0;
    if (!after.length || newCursor < oldCursor) return -1;
    // Tool results can arrive between snapshots. The call itself stays put.
    const key = (m) => m.kind === "tool" ? JSON.stringify([m.kind, m.name, m.input]) : JSON.stringify(m);
    const matchesAt = (start) => {
      const count = Math.min(before.length - start, after.length);
      return count > 0 && before.slice(start, start + count).every((m, i) => {
        const next = after[i];
        if (key(m) === key(next)) return true;
        return start + i === before.length - 1 && m.kind === "assistant" &&
          next.text?.startsWith(m.text || "") && key(m) === key({ ...next, text: m.text });
      });
    };
    if (newCursor === oldCursor) return matchesAt(0) ? 0 : -1;
    const matches = before.map((_, i) => i).slice(1).filter((i) => matchesAt(i));
    return matches.length === 1 ? matches[0] : -1;
  }
  // A thread's messages: the older ones loaded on request, then the live view.
  const threadMsgs = (el) => (el._older || []).concat(el._msgs || []);

  // What you sent shows at the end of its thread at once, dimmed, until the
  // agent's own record of it arrives (keyed "p:<pane>" or "x:<session>").
  // One whose record never matches (the agent rewrote it) goes once sent
  // and given time to show up.
  const SENDING_STALE_MS = 20000;
  const sendingByKey = new Map();
  const userCount = (msgs, t) => msgs.reduce((n, m) => n + (m.kind === "user" && (0, shared.normMsg)(m.text) === t ? 1 : 0), 0);
  function sendingThread(key) {
    if (shared.view === "pane" && key === "p:" + shared.current && (0, shared.curMode)() === "chat") return (0, shared.$)("#thread");
    if (shared.view === "ext" && key === "x:" + shared.extCur) return (0, shared.$)("#x-thread");
    return null;
  }
  function redrawSending(key, bottom) {
    const el = sendingThread(key);
    if (!el?._redraw) return;
    if (bottom) { el._restore = null; el._fresh = true; }
    el._redraw();
  }
  // The record it waits for is one more than those already there, and
  // than the same text still on its way.
  function setSendingText(mine, text) {
    const t = (0, shared.normMsg)(text), el = sendingThread(mine.key);
    mine.text = text;
    mine.base = userCount(el ? threadMsgs(el) : threadCache.get(mine.key)?.msgs || [], t)
      + (sendingByKey.get(mine.key) || []).filter((m) => m !== mine && (0, shared.normMsg)(m.text) === t).length;
    if (mine.qBase === undefined && (0, shared.find)(shared.current)?.kind === "codex") {
      mine.qBase = (el?._workerLive?.queued || []).map(shared.normMsg);
      mine.qPrev = mine.qBase.slice();
    }
  }
  function dropSending(mine) {
    const left = (sendingByKey.get(mine.key) || []).filter((m) => m !== mine);
    if (left.length) sendingByKey.set(mine.key, left); else sendingByKey.delete(mine.key);
    redrawSending(mine.key);
  }
  // Shows a message in thread `key` at once, then posts its final text.
  async function trackSend(key, draft, ready, post) {
    const mine = { key, sent: 0 };
    setSendingText(mine, draft);
    sendingByKey.set(key, (sendingByKey.get(key) || []).concat(mine));
    redrawSending(key, true);
    try {
      const text = await ready;
      setSendingText(mine, text);
      await post(text);
    } catch (err) {
      dropSending(mine);
      throw err;
    }
    mine.sent = Date.now();
    setTimeout(() => redrawSending(key), SENDING_STALE_MS + 100);
  }
  function withSending(key, msgs, queued = []) {
    const list = sendingByKey.get(key);
    if (!list) return msgs;
    const now = Date.now();
    const left = list.filter((m) => userCount(msgs, (0, shared.normMsg)(m.text)) <= m.base && !(m.sent && now - m.sent > SENDING_STALE_MS));
    if (left.length) sendingByKey.set(key, left); else sendingByKey.delete(key);
    const queuedText = queued.map(shared.normMsg);
    const kind = (0, shared.find)(shared.current)?.kind;
    if (kind !== "codex") {
      const consume = (i) => {
        if (i < 0) return true;
        queuedText.splice(i, 1);
        return false;
      };
      // Match complete messages first, so a preview cannot take their entries.
      let visible = left.filter((m) => consume(queuedText.indexOf((0, shared.normMsg)(m.text))));
      if (queuedText.length && (0, shared.isAgyKind)(kind)) {
        visible = visible.filter((m) => {
          const text = (0, shared.normMsg)(m.text);
          return consume(queuedText.findIndex((preview) => {
            const prefix = preview.replace(/(?:\.\.\.|…)$/, "").trimEnd();
            return prefix && prefix !== preview && text.startsWith(prefix);
          }));
        });
      }
      return visible.length ? msgs.concat(visible.map((m) => ({ kind: "user", text: m.text, sending: true }))) : msgs;
    }
    // Codex: retire pre-send queue baselines only on observed queue drops, and
    // mark baseline/used entries by position in the original queue array.
    const countOf = (arr) => {
      const counts = new Map();
      for (const s of arr) counts.set(s, (counts.get(s) || 0) + 1);
      return counts;
    };
    const curCounts = countOf(queuedText);
    for (const m of left) {
      if (!m.qBase?.length) continue;
      const prevCounts = countOf(m.qPrev || m.qBase);
      const baseCounts = countOf(m.qBase);
      const next = [];
      for (const [val, nBase] of baseCounts) {
        const nCur = curCounts.get(val) || 0;
        const dropped = Math.max(0, (prevCounts.get(val) || 0) - nCur);
        const keep = Math.min(Math.max(0, nBase - dropped), nCur);
        for (let i = 0; i < keep; i++) next.push(val);
      }
      m.qBase = next;
      m.qPrev = queuedText.slice();
    }
    const used = new Array(queuedText.length).fill(false);
    const availableFor = (m) => {
      const skip = m.qBase?.length ? m.qBase.slice() : null;
      const indices = [];
      for (let i = 0; i < queuedText.length; i++) {
        if (skip?.length) {
          const s = skip.indexOf(queuedText[i]);
          if (s >= 0) { skip.splice(s, 1); continue; }
        }
        if (!used[i]) indices.push(i);
      }
      return indices;
    };
    const claim = (i) => {
      if (i < 0) return true;
      used[i] = true;
      return false;
    };
    const compact = (s) => s.replace(/(?<=[\u3000-\u9fff\uff00-\uffef])\s+|\s+(?=[\u3000-\u9fff\uff00-\uffef])/g, "");
    const matchesPreview = (text, preview) => {
      const ctext = compact(text);
      const prefix = preview.replace(/(?:\.\.\.|…)$/, "").trimEnd();
      if (prefix && prefix !== preview) {
        return text.startsWith(prefix) || ctext.startsWith(compact(prefix));
      }
      return ctext === compact(preview);
    };
    // Match complete messages first, so a preview cannot take their entries.
    let visible = left.filter((m) => {
      const t = (0, shared.normMsg)(m.text);
      return claim(availableFor(m).find((i) => queuedText[i] === t) ?? -1);
    });
    if (queuedText.length) {
      visible = visible.filter((m) => {
        const t = (0, shared.normMsg)(m.text);
        return claim(availableFor(m).find((i) => matchesPreview(t, queuedText[i])) ?? -1);
      });
    }
    return visible.length ? msgs.concat(visible.map((m) => ({ kind: "user", text: m.text, sending: true }))) : msgs;
  }
  const earlierCursor = (el) => (el._older ? el._olderEarlier : el._liveEarlier) || 0;
  function resetEarlier(el, url) {
    el._earlier?.abort?.abort();
    if (el._earlier?.fillTimer) clearTimeout(el._earlier.fillTimer);
    if (el._loading) {
      clearTimeout(el._loading.timer);
      el._loading = null;
    }
    el._older = null; el._olderEarlier = 0; el._liveEarlier = 0; el._generation = undefined;
    // Each opening or replacement has its own state, even for the same URL.
    const earlier = el._earlier = { url, loading: false, failed: false };
    el._loadMore = url && (() => { earlier.failed = false; loadEarlier(el, earlier); });
    return earlier;
  }

  // Scrolled to the top of a conversation: fetch the page before the oldest
  // message shown, keeping the reader's place.
  async function loadEarlier(el, earlier = el._earlier) {
    if (!earlier?.url || earlier !== el._earlier || earlier.loading || earlier.failed) return;
    const cursor = earlierCursor(el);
    if (!cursor) return;
    const generation = el._generation;
    const matches = () => earlier === el._earlier && earlierCursor(el) === cursor;
    earlier.loading = true;
    el._redraw?.();
    try {
      const url = earlier.url(cursor) + (generation ? "&generation=" + encodeURIComponent(generation) : "");
      const r = await (0, shared.api)(url);
      if (matches() && (!generation || r.generation === generation)) {
        el._older = (r.messages || []).concat(el._older || []);
        el._olderEarlier = r.earlier > 0 && r.earlier < cursor ? r.earlier : 0;
      }
    } catch (err) {
      if (matches()) {
        if (err.code === "pane_agent_gone") {
          earlier.url = null;
          el._loadMore = null;
        } else {
          earlier.failed = true; // scrolling up tries again; nothing loops on its own
        }
        (0, shared.toast)(err.message, "attn");
      }
    } finally {
      earlier.loading = false;
      if (earlier === el._earlier) {
        const s = scroller(el), fromBottom = s.scrollHeight - s.scrollTop;
        el._redraw?.();
        if (!el._anchored) s.scrollTop = s.scrollHeight - fromBottom;
      }
    }
  }
  // Any conversation scrolled to its top brings in the page before: each
  // thread says how (_loadMore), this one listener notices.
  document.addEventListener("scroll", (ev) => {
    if (performance.now() < shared.programmaticScrollUntil) return;
    const s = ev.target;
    if (!(s instanceof Element) || !(s._loadMore || s.matches(".viewer.chatbg, #chat"))) return;
    if (s.scrollTop >= 40 || s.scrollHeight <= s.clientHeight + 100) return;
    const el = s._loadMore ? s : [...s.querySelectorAll(".thread")].find((t) => t._loadMore && (t.parentElement === s || scroller(t) === s));
    el?._loadMore();
  }, { capture: true, passive: true });

  document.addEventListener("click", (ev) => {
    ev.target.closest("[data-thread-older]")?.closest(".thread")?._loadMore?.();
  });

  // Opening a thread: what was on screen last time shows at once and the live
  // stream updates it; a thread never opened shows a skeleton of a
  // conversation, so nothing jumps when the messages land.
  const threadCache = new Map();
  const THREAD_PROGRESS_DELAY = 400;
  const SKELETON_PARTS = ["user", "a", "a short", "tools", "user short", "a", "a short"].map((c) => `<div class="sk ${c}"></div>`).join("");
  const skeletonHTML = () => `<div class="thread-skel" aria-label="${globalThis.DuomuI18n?.t("pane.readingAria") ?? "读取中"}">${SKELETON_PARTS}</div>`;
  function primeThread(el, key, machine) {
    shared.parkThread?.(el);
    el._threadKey = key;
    el._sig = ""; el._blocks = null; el._renderedMsgs = null; el._fresh = true;
    const got = key && threadCache.get(key);
    el._plan = got?.plan;
    (0, shared.drawWorkerPlan)(el, true);
    if (got) { shared.unparkThread?.(el, key); (0, shared.drawThread)(got.msgs, el); el._fresh = true; return; }
    el.innerHTML = skeletonHTML();
    const skeleton = el.firstElementChild;
    const loading = el._loading = {
      skeleton,
      text: machine ? (globalThis.DuomuI18n?.t("pane.loadingFrom", { machine: (0, shared.machineName)(machine) }) ?? `正在从 ${(0, shared.machineName)(machine)} 读取会话…`) : (globalThis.DuomuI18n?.t("pane.loadingSession") ?? "正在读取会话…"),
    };
    loading.timer = setTimeout(() => {
      if (el._loading !== loading || el.firstElementChild !== skeleton) return;
      const tip = loading.tip = document.createElement("div");
      tip.className = "thread-progress";
      tip.innerHTML = `<span class="ring" role="progressbar" aria-labelledby="${el.id}-progress-label"></span><span id="${el.id}-progress-label" role="status"></span><span class="pct" aria-hidden="true"></span>`;
      skeleton.prepend(tip);
      drawThreadProgress(loading);
    }, THREAD_PROGRESS_DELAY);
  }
  function setThreadProgress(el, progress) {
    const loading = el._loading;
    if (!loading || el.firstElementChild !== loading.skeleton) return;
    loading.text = globalThis.DuomuI18n?.t("pane.decompressCodex") ?? "正在解压 Codex 会话…";
    loading.percent = progress.total > 0 ? Math.min(100, Math.floor(progress.read * 100 / progress.total)) : null;
    if (loading.tip) drawThreadProgress(loading);
  }
  function drawThreadProgress({ tip, text, percent }) {
    const [ring, label, pct] = tip.children;
    if (label.textContent !== text) label.textContent = text;
    const known = percent != null;
    tip.classList.toggle("determinate", known);
    if (known) {
      ring.style.setProperty("--progress", percent + "%");
      ring.setAttribute("aria-valuenow", percent);
    } else {
      ring.removeAttribute("aria-valuenow");
    }
    pct.textContent = known ? percent + "%" : "";
  }
  function threadLoadError(el, ev) {
    el.innerHTML = `<div class="thread-empty">${(0, shared.esc)(JSON.parse(ev.data).error)}</div>`;
  }
  function keepThread(key, msgs, plan) {
    if (!key || !msgs) return;
    if (!msgs.length && !plan?.length) { threadCache.delete(key); return; }
    threadCache.delete(key);
    threadCache.set(key, { msgs: msgs.slice(-120), plan });
    while (threadCache.size > 20) threadCache.delete(threadCache.keys().next().value);
  }

  function forgetThreads(match) {
    for (const key of [...threadCache.keys()]) if (match(key)) threadCache.delete(key);
    shared.dropParkedThreads?.(match);
  }
  // Signed out: nothing read so far may show again, nor may a stream still
  // open bring it back. The next login opens its page anew.
  function forgetAllThreads() {
    forgetThreads(() => true);
    shared.stream?.close(); shared.stream = null;
    shared.extStream?.close(); shared.extStream = null;
    resetChat();
    const el = (0, shared.$)("#x-thread");
    (0, shared.$)("#thread")._measured = el._measured = null;
    resetEarlier(el, null);
    el.innerHTML = el._threadKey = el._sig = "";
    el._msgs = el._plan = el._blocks = el._renderedMsgs = el._blockMessages = el._restore = null;
  }
  // A closed session is forgotten once its computer, being online, no longer lists it.
  function forgetClosedThreads({ ok, agents = [], shells = [], machines = [] }) {
    if (!ok) return;
    const listed = new Set([...agents, ...shells].map((p) => p.pane_id));
    const online = new Set(machines.filter((m) => m.online).map((m) => m.id));
    forgetThreads((key) => {
      const id = key.startsWith("p:") && key.slice(2);
      return !!id && id !== shared.current && !listed.has(id) && !(0, shared.hubOf)(id) && online.has(paneMachine(id));
    });
  }

  document.addEventListener("click", async (ev) => {
    const b = ev.target.closest("[data-act=ask-reveal]");
    if (!b || !shared.extCur) return;
    b.disabled = true;
    try { await (0, shared.api)(`/api/external/${encodeURIComponent(shared.extCur)}/reveal`, { body: {} }); (0, shared.toast)(globalThis.DuomuI18n?.t("pane.revealedClaude") ?? "已在电脑上的 Claude 桌面版打开这个会话"); }
    catch (err) { (0, shared.toast)(err.message, "attn"); }
    finally { b.disabled = false; }
  });
  // An end-of-turn button sends its label without taking the draft or its files.
  document.addEventListener("click", (ev) => {
    const b = ev.target.closest("[data-act=ask-reply]");
    if (!b) return;
    const form = b.closest("section.view")?.querySelector("form.composer:not([hidden])");
    if (!form?._sendText) { (0, shared.toast)(globalThis.DuomuI18n?.t("pane.cantSendHere") ?? "这里没法发消息，去电脑上回答", "attn"); return; }
    b.disabled = true;
    form._sendText(b.dataset.text).finally(() => { b.disabled = false; });
  });
  // How long a turn took: "41s", "4m 41s", "1h 5m".
  const took = (ms) => {
    const t = Math.max(1, Math.round(ms / 1000)), h = Math.floor(t / 3600), m = Math.floor(t / 60) % 60;
    return h ? `${h}h ${m}m` : m ? `${m}m ${t % 60}s` : `${t}s`;
  };
});
