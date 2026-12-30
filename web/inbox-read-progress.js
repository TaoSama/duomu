// Record uninterrupted visible progress through the source's badged rows.
(() => {
  const READ_DWELL_MS = 300;

  function visibleThrough(rows, from) {
    let candidate;
    const sorted = [...rows].sort((a, b) => a.inbox_position.position - b.inbox_position.position);
    for (const row of sorted) {
      const point = row.inbox_position;
      if (point.badge < from.badge || (from.position != null && point.position <= from.position)) continue;
      if (from.position == null || point.position !== from.position + 1) {
        // An unbadged row can share the badge of an earlier, unseen message.
        if (row.badgeStartsHere === false || point.badge === from.badge) continue;
        if (point.badge !== from.badge + 1) break;
      }
      candidate = row;
      from = point;
    }
    return candidate;
  }

  function sourceUnread(source, point, lastBadge = source.last_badge) {
    const badge = Math.max(source.badge, point?.badge ?? source.badge);
    const count = Math.max(0, lastBadge - badge);
    if (source.last_position == null) return count;
    const position = Math.max(source.position, point?.position ?? source.position);
    return Math.min(count, Math.max(0, source.last_position - position));
  }

  function newer(point, before) {
    return !before || point.badge > before.badge || point.badge === before.badge && point.position >= before.position;
  }

  function apply(conv, saved, includeTopics = true) {
    const previous = conv.read_source, received = saved.read_source;
    if (!received || previous && (previous.account !== received.account || previous.stream !== received.stream)) return conv;
    const useReceived = !previous || previous.sample_source === received.sample_source &&
      received.sampled_ms > previous.sampled_ms && conv.last_at === saved.last_at;
    const source = useReceived ? received : previous;

    if (includeTopics && saved.read_topics) {
      const readTopics = { ...conv.read_topics };
      for (const [stream, point] of Object.entries(saved.read_topics)) {
        if (newer(point, readTopics[stream])) readTopics[stream] = point;
      }
      conv = { ...conv, read_topics: readTopics };
    }
    const point = saved.read_through;
    if (!point || point.stream !== source.stream || !newer(point, conv.read_through)) {
      return conv;
    }
    const appUnread = (useReceived ? saved.app_unread : conv.app_unread) || 0;
    const tail = source.last_badge ?? source.badge + appUnread;
    const base = Math.min(appUnread, sourceUnread(source, null, tail) - sourceUnread(source, point, tail));
    return { ...conv, app_unread: appUnread, read_source: source, read_through: point, read_base: base,
      unread: appUnread - base, at_me: appUnread > base && conv.at_me };
  }

  const RAW_MSG_ID = /^\d+$/;

  function isSyncablePeerMessage(m) {
    if (!m || m.mine || m.owner) return false;
    const kind = m.view?.kind;
    if (kind === "recalled" || kind === "system") return false;
    if (m.thread_id && m.root_id !== m.id) return false;
    return RAW_MSG_ID.test(String(m.id || ""));
  }

  function seenMessageIds(rows, from, throughPos = null) {
    const out = [];
    const seen = new Set();
    const sorted = [...rows]
      .filter((row) => row?.inbox_position?.stream === "m")
      .sort((a, b) => a.inbox_position.position - b.inbox_position.position);
    for (const row of sorted) {
      const point = row.inbox_position;
      if (from) {
        if (from.position != null && point.position <= from.position) continue;
        if (from.position == null && point.badge <= from.badge) continue;
      }
      if (throughPos != null && point.position > throughPos) break;
      if (!isSyncablePeerMessage(row)) continue;
      const id = String(row.id);
      if (seen.has(id)) continue;
      seen.add(id);
      out.push(id);
    }
    return out;
  }

  function bind({ current, write, notify }) {
    let session, timer;

    function active() {
      const state = current();
      if (!state?.detail?.conv.read_source) return null;
      if (document.visibilityState !== "visible" || !document.hasFocus()) return null;
      const { id, read_source: source } = state.detail.conv;
      const key = JSON.stringify([id, source.account, source.stream]);
      if (!session || session.key !== key) session = { key, seen: new Map(), reportedIds: new Set(), ack: null, pending: null };
      return state;
    }

    function currentFrom(detail, reading) {
      const boundary = detail.conv.read_source;
      let from = boundary;
      for (const point of [detail.conv.read_through, reading.ack]) {
        if (point?.stream === boundary.stream && newer(point, from)) from = point;
      }
      if (from !== boundary && from.position < 0) from = { ...from, position: null };
      return { boundary, from };
    }

    function collectVisible(state, reading, from, boundary) {
      const { detail, list } = state;
      const box = list?.getBoundingClientRect?.();
      if (!box?.height) return [];
      const messages = new Map((detail.msgs || []).map((m) => [m.id, m]));
      const positions = new Map((detail.msgs || [])
        .map((m) => m.inbox_position).filter((p) => p?.stream === boundary.stream)
        .map((p) => [p.position, p.badge]));
      positions.set(boundary.position, boundary.badge);
      const visibleNow = [];
      for (const row of list.children) {
        const m = messages.get(row.dataset.msgId), pos = m?.inbox_position;
        if (!m) continue;
        const rect = row.getBoundingClientRect();
        const visible = Math.min(box.bottom, rect.bottom) - Math.max(box.top, rect.top);
        if (!rect.height || visible < Math.min(64, rect.height) * .75) continue;
        visibleNow.push(m);
        if (!pos?.proof || pos.stream !== boundary.stream || pos.badge < from.badge || pos.position <= (from.position ?? -1)) continue;
        const badgeStartsHere = pos.badged || positions.get(pos.position - 1) < pos.badge;
        if (badgeStartsHere || boundary.last_position != null) {
          reading.seen.set(pos.position, { ...m, badgeStartsHere });
        }
      }
      return visibleNow;
    }

    function submit(message, state, explicit, seenIds = [], seenOnly = false) {
      const reading = session;
      if (reading.pending || !message?.inbox_position?.proof) return;
      reading.pending = write(state.detail.conv.id, message, seenIds, seenOnly).then((res) => {
        for (const id of seenIds) reading.reportedIds.add(id);
        const source = state.detail.conv.read_source;
        const through = source.stream.startsWith("r:") ? res?.read_topics?.[source.stream] : res?.read_through;
        if (!seenOnly && through?.stream === source.stream && newer(through, reading.ack)) reading.ack = through;
      }).catch((err) => {
        if (explicit) notify(err.message, "attn");
        else console.debug("Inbox read progress:", err.message);
      }).finally(() => { reading.pending = null; });
      return reading.pending;
    }

    function collectSeenIds(visibleNow, candidate, from, reading, skipReported) {
      const ids = [];
      const seen = new Set();
      const add = (id) => {
        const s = String(id || "");
        if (RAW_MSG_ID.test(s) && (!skipReported || !reading.reportedIds.has(s)) && !seen.has(s)) {
          seen.add(s);
          ids.push(s);
        }
      };
      if (candidate) {
        for (const id of seenMessageIds(reading.seen.values(), from, candidate.inbox_position.position)) add(id);
      }
      for (const m of visibleNow) {
        if (m.inbox_position?.stream === "m" && isSyncablePeerMessage(m)) add(m.id);
      }
      return { ids, add };
    }

    function check() {
      const state = active();
      if (!state) return;
      const { boundary, from } = currentFrom(state.detail, session);
      for (const [position, message] of session.seen) {
        if (position <= (from.position ?? -1) || message.inbox_position.badge < from.badge) session.seen.delete(position);
      }
      const visibleNow = collectVisible(state, session, from, boundary);
      const candidate = sourceUnread(boundary, from) ? visibleThrough(session.seen.values(), from) : null;
      const advances = !!(candidate && sourceUnread(boundary, candidate.inbox_position) < sourceUnread(boundary, from));
      const newSeenIds = boundary.stream === "m"
        ? collectSeenIds(visibleNow, advances ? candidate : null, from, session, true).ids
        : [];
      const target = advances
        ? candidate
        : (newSeenIds.length ? [...visibleNow].reverse().find((m) => m.inbox_position?.stream === "m" && m.inbox_position?.proof) : null);
      if (target) {
        if (session.pending) void session.pending.then(() => schedule());
        else void submit(target, state, false, newSeenIds, !advances);
      }
    }

    function schedule() {
      clearTimeout(timer);
      if (active()) timer = setTimeout(check, READ_DWELL_MS);
    }

    async function through(message) {
      const state = active();
      if (!state) return;
      const currentSession = session;
      if (currentSession.pending) await currentSession.pending;
      const nextState = active();
      if (nextState && session === currentSession) {
        const { boundary, from } = currentFrom(nextState.detail, currentSession);
        collectVisible(nextState, currentSession, from, boundary);
        let seenIds = [];
        if (boundary.stream === "m" && message?.inbox_position?.stream === "m") {
          seenIds = seenMessageIds(currentSession.seen.values(), from, message.inbox_position.position);
          if (isSyncablePeerMessage(message) && !seenIds.includes(String(message.id))) {
            seenIds.push(String(message.id));
          }
        }
        await submit(message, nextState, true, seenIds, false);
      }
    }

    function snapshot(replyTo = "") {
      const state = active();
      if (!state || state.detail.conv.read_source?.stream !== "m") return null;
      const { boundary, from } = currentFrom(state.detail, session);
      const visibleNow = collectVisible(state, session, from, boundary);
      const candidate = sourceUnread(boundary, from) ? visibleThrough(session.seen.values(), from) : null;
      const { ids, add } = collectSeenIds(visibleNow, candidate, from, session, false);
      if (RAW_MSG_ID.test(String(replyTo || ""))) {
        const target = (state.detail.msgs || []).find((m) => String(m.id) === String(replyTo));
        if (!target || isSyncablePeerMessage(target)) add(replyTo);
      }
      return {
        message: candidate && sourceUnread(boundary, candidate.inbox_position) < sourceUnread(boundary, from) ? candidate : null,
        seenIds: ids,
      };
    }

    document.addEventListener("visibilitychange", schedule);
    window.addEventListener("focus", schedule);
    return { schedule, through, snapshot, reset: () => { clearTimeout(timer); session = null; } };
  }

  window.duomuInboxReadProgress = { bind, apply, visibleThrough, seenMessageIds };
})();
