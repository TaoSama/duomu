collieApp.register(function* (shared) {
  "use strict";
  yield {
    get validTimestamp() { return validTimestamp; },
    get statusIsBlocked() { return statusIsBlocked; },
    get statusIsIdle() { return statusIsIdle; },
    get statusSubKind() { return statusSubKind; },
    get statusBucket() { return statusBucket; },
    get statusLeaderState() { return statusLeaderState; },
    get resolveStatusSortTime() { return resolveStatusSortTime; },
    get compareStatusRows() { return compareStatusRows; },
    get workspaceSortNum() { return workspaceSortNum; },
    get compareStatusAttnRows() { return compareStatusAttnRows; },
    get mergedCountHTML() { return mergedCountHTML; },
  };

  const RUNNING_STATES = new Set(["working", "compacting", "waiting", "starting"]);
  const SUB_ORDER = { unread: 0, running: 1, idle: 2 };
  const SRC_ORDER = { pane: 0, ext: 1, hist: 2 };
  const cmpLex = (a, b) => (a < b ? -1 : a > b ? 1 : 0);

  function validTimestamp(v) {
    if (v == null || v === "" || v === 0) return 0;
    if (typeof v === "number") return Number.isFinite(v) && v > 0 ? v : 0;
    const ms = Date.parse(v);
    return Number.isFinite(ms) && ms > 0 ? ms : 0;
  }

  function rawStateOf(r) {
    return r.rawStatus ?? r.status ?? "";
  }

  // Priority in the status view:
  //   blocked > running (strictly beats manual unread) > unread > idle > recent/term.
  function statusIsBlocked(r) {
    if (!r || r.bucket === "term") return false;
    if (r.src === "ext") return !!(r.live && rawStateOf(r) === "blocked");
    return !r.quietAsk && (rawStateOf(r) === "blocked" || r.bucket === "attn");
  }

  function statusIsRunning(r) {
    if (!r || r.bucket === "term" || statusIsBlocked(r)) return false;
    if (r.quietAsk) return true;
    const raw = rawStateOf(r);
    if (r.src === "ext") return !!(r.live && (RUNNING_STATES.has(raw) || raw === ""));
    if (r.src === "hist") return false;
    if (RUNNING_STATES.has(raw)) return true;
    return !raw && r.bucket === "going";
  }

  function statusIsUnread(r) {
    if (!r || r.bucket === "term" || statusIsBlocked(r) || statusIsRunning(r)) return false;
    const raw = rawStateOf(r);
    if (raw === "done") return true;
    if (r.mark?.unread) return true;
    return !raw && r.bucket === "done";
  }

  function statusIsIdle(r) {
    if (!r || r.bucket === "term" || statusIsBlocked(r) || statusIsRunning(r) || statusIsUnread(r)) return false;
    return r.bucket === "idle";
  }

  function statusSubKind(r) {
    if (statusIsBlocked(r)) return "blocked";
    if (statusIsRunning(r)) return "running";
    if (statusIsUnread(r)) return "unread";
    if (statusIsIdle(r)) return "idle";
    return "";
  }

  function statusBucket(r) {
    if (!r) return "recent";
    if (r.bucket === "term") return "term";
    if (statusIsBlocked(r)) return "attn";
    if (statusIsRunning(r) || statusIsUnread(r) || statusIsIdle(r)) return "going";
    return r.bucket === "going" || r.bucket === "done" ? "recent" : (r.bucket || "recent");
  }

  function statusLeaderState(r) {
    if (statusIsBlocked(r)) return "attn";
    if (r.pinned || r.fresh) return "pinned";
    const sub = statusSubKind(r);
    if (sub === "running" || sub === "unread" || sub === "idle") return "going:" + sub;
    return statusBucket(r);
  }

  // Stable event time for status view ordering without streaming jitter.
  // Never reads streaming `updated`, `mark.at`, or SSE arrival time.
  function statusTimeValue(v) {
    if (v == null || v === "" || v === 0) return "";
    if (typeof v === "number") return Number.isFinite(v) && v > 0 ? new Date(v).toISOString() : "";
    if (v instanceof Date) return Number.isFinite(v.getTime()) && v.getTime() > 0 ? v.toISOString() : "";
    const s = String(v).trim();
    if (!s) return "";
    if (globalThis.collieTime?.parseExact) return globalThis.collieTime.parseExact(s) ? s : "";
    return validTimestamp(s) > 0 ? s : "";
  }

  function resolveStatusSortTimeStr(r) {
    const sub = statusSubKind(r);
    if (sub === "unread") {
      return statusTimeValue(r.doneSince)
        || statusTimeValue(r.mark?.unread_at)
        || statusTimeValue(r.endedAt)
        || statusTimeValue(r.humanAt)
        || statusTimeValue(r.startedAt)
        || "";
    }
    if (sub === "running" || sub === "blocked") {
      return statusTimeValue(r.humanAt)
        || statusTimeValue(r.startedAt)
        || "";
    }
    return statusTimeValue(r.endedAt)
      || statusTimeValue(r.humanAt)
      || statusTimeValue(r.startedAt)
      || "";
  }

  function resolveStatusSortTime(r) {
    return validTimestamp(resolveStatusSortTimeStr(r));
  }

  function compareStatusTimeDesc(a, b) {
    const ta = resolveStatusSortTimeStr(a), tb = resolveStatusSortTimeStr(b);
    const ha = ta ? 1 : 0, hb = tb ? 1 : 0;
    if (ha !== hb) return hb - ha;
    if (!ha) return 0;
    if (globalThis.collieTime?.compareExact) return globalThis.collieTime.compareExact(tb, ta);
    return validTimestamp(tb) - validTimestamp(ta);
  }

  function workspaceSortNum(r) {
    if (r.src !== "pane") return Infinity;
    if (typeof r.wsNum === "number" && Number.isFinite(r.wsNum)) return r.wsNum;
    const m = String(r.ws || "").match(/^w(\d+)(?:@|$)/);
    return m ? Number(m[1]) : Infinity;
  }

  function compareStatusTie(a, b) {
    const mc = cmpLex(String(a.machine || ""), String(b.machine || ""));
    if (mc !== 0) return mc;
    const sa = SRC_ORDER[a.src] ?? 9, sb = SRC_ORDER[b.src] ?? 9;
    if (sa !== sb) return sa - sb;
    const wa = workspaceSortNum(a), wb = workspaceSortNum(b);
    if (wa !== wb) return wa < wb ? -1 : 1;
    return cmpLex(String(a.id || ""), String(b.id || ""));
  }

  function compareStatusRows(a, b) {
    const ra = SUB_ORDER[statusSubKind(a)] ?? 3;
    const rb = SUB_ORDER[statusSubKind(b)] ?? 3;
    if (ra !== rb) return ra - rb;
    const tc = compareStatusTimeDesc(a, b);
    if (tc !== 0) return tc;
    return compareStatusTie(a, b);
  }

  function compareStatusAttnRows(a, b) {
    const pinDiff = (b.pinned ? 1 : 0) - (a.pinned ? 1 : 0);
    if (pinDiff !== 0) return pinDiff;
    const tc = compareStatusTimeDesc(a, b);
    if (tc !== 0) return tc;
    return compareStatusTie(a, b);
  }

  function mergedCountHTML(rows) {
    let unread = 0, running = 0, idle = 0;
    for (const r of rows) {
      const sub = statusSubKind(r);
      if (sub === "unread") unread++;
      else if (sub === "running") running++;
      else if (sub === "idle") idle++;
    }
    const parts = [];
    if (unread) {
      const label = globalThis.CollieI18n?.t("side.dualUnread", { n: unread }) ?? `${unread} 未看`;
      parts.push(`<span class="cd-unread">${(0, shared.esc)(label)}</span>`);
    }
    if (running) {
      const label = globalThis.CollieI18n?.t("side.dualRunning", { n: running }) ?? `${running} 在跑`;
      parts.push(`<span class="cd-run">${(0, shared.esc)(label)}</span>`);
    }
    if (idle) {
      const label = globalThis.CollieI18n?.t("side.dualIdle", { n: idle }) ?? `${idle} 空闲`;
      parts.push(`<span class="cd-idle">${(0, shared.esc)(label)}</span>`);
    }
    if (!parts.length) return "";
    return `<span class="count count-dual">${parts.join('<span class="cd-sep" aria-hidden="true">·</span>')}</span>`;
  }
});
