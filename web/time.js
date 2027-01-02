// Shared RFC 3339 nanosecond timestamp parser and comparator for sorting.
// Matches Go time.Time and Android java.time.Instant ordering across offsets
// and sub-millisecond fractional digits.
(() => {
  "use strict";

  const RFC3339_RE = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/i;

  function parseExact(value) {
    if (!value) return null;
    const s = String(value).trim();
    const m = RFC3339_RE.exec(s);
    if (m) {
      const year = +m[1];
      if (year < 1970) return null;
      let ms = Date.UTC(year, +m[2] - 1, +m[3], +m[4], +m[5], +m[6]);
      if (!Number.isFinite(ms)) return null;
      const tz = m[8];
      if (tz !== "Z" && tz !== "z") {
        const sign = tz[0] === "-" ? -1 : 1;
        ms -= sign * (+tz.slice(1, 3) * 60 + +tz.slice(4, 6)) * 60_000;
      }
      const sec = Math.trunc(ms / 1000);
      const ns = +(m[7] || "").slice(0, 9).padEnd(9, "0");
      if (sec < 0 || (sec === 0 && ns === 0)) return null;
      return [sec, ns];
    }
    const ms = Date.parse(s);
    if (!Number.isFinite(ms) || ms <= 0) return null;
    const sec = Math.floor(ms / 1000);
    return [sec, (ms - sec * 1000) * 1_000_000];
  }

  function compareExact(a, b) {
    const ta = parseExact(a), tb = parseExact(b);
    if (!ta && !tb) return 0;
    if (!ta) return -1;
    if (!tb) return 1;
    return ta[0] !== tb[0] ? ta[0] - tb[0] : ta[1] - tb[1];
  }

  function maxExact(a, b) {
    if (!parseExact(b)) return parseExact(a) ? a : "";
    if (!parseExact(a)) return b;
    return compareExact(b, a) > 0 ? b : a;
  }

  const LONG_TIMER_SEC = 30 * 60;
  const ACTIVE_BUSY_STATUSES = new Set(["working", "compacting", "starting"]);
  const pad2 = (n) => String(Math.max(0, Math.floor(n))).padStart(2, "0");
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;

  function parseMs(value) {
    const exact = parseExact(value);
    return exact ? exact[0] * 1000 + Math.floor(exact[1] / 1_000_000) : 0;
  }

  const DAY_RE = /^(\d{4})-(\d{2})-(\d{2})$/;
  const DAY_NAMES = [["common.yesterday", "昨天"], ["common.twoDaysAgo", "前天"], ["common.threeDaysAgo", "三天前"]];
  const ZH_DAY_DIGITS = ["", "", "", "", "四", "五", "六", "七", "八", "九", "十"];
  const zoneDayFmt = new Map();

  let cachedTz = "";
  let cachedTzAt = -Infinity;
  // localTimeZone caches the host IANA time zone name for up to one second so
  // batch rendering reads Intl.DateTimeFormat().resolvedOptions() at most once.
  function localTimeZone() {
    const now = Date.now();
    if (now >= cachedTzAt && now - cachedTzAt < 1000) return cachedTz;
    try { cachedTz = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch { cachedTz = ""; }
    cachedTzAt = now;
    return cachedTz;
  }

  const dayLabelFmt = new Map();
  // dayLabel names a calendar day ("2026-12-29") by how long ago it is where
  // the person is: 昨天, 前天, 三天前. Any other day is written as a date.
  function dayLabel(day, nowMs = Date.now()) {
    const m = DAY_RE.exec(String(day || ""));
    const utc = m ? Date.UTC(+m[1], +m[2] - 1, +m[3]) : NaN;
    if (!m || new Date(utc).toISOString().slice(0, 10) !== m[0]) return "";
    const now = new Date(nowMs);
    const ago = Math.round((Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()) - utc) / 86_400_000);
    const name = DAY_NAMES[ago - 1];
    if (name) return tx(...name);
    const loc = globalThis.DuomuI18n?.locale?.() || "zh-CN";
    const sameYear = +m[1] === now.getFullYear();
    const key = `${loc}|${sameYear ? 1 : 0}`;
    let fmt = dayLabelFmt.get(key);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(loc, {
        ...(sameYear ? {} : { year: "numeric" }), month: "short", day: "numeric", timeZone: "UTC",
      });
      dayLabelFmt.set(key, fmt);
    }
    return fmt.format(utc);
  }

  function todayUtcInZone(nowMs, tz) {
    const zone = String(tz || "").trim();
    if (!zone || zone === "Local") return NaN;
    const off = /^([+-])(\d{2}):(\d{2})$/.exec(zone);
    if (off) {
      const sign = off[1] === "-" ? -1 : 1;
      const d = new Date(nowMs + sign * (+off[2] * 60 + +off[3]) * 60_000);
      return Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate());
    }
    if (zone === "Z" || zone === "UTC") {
      const d = new Date(nowMs);
      return Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate());
    }
    try {
      let fmt = zoneDayFmt.get(zone);
      if (!fmt) {
        fmt = new Intl.DateTimeFormat("en-CA", { timeZone: zone, year: "numeric", month: "2-digit", day: "2-digit" });
        zoneDayFmt.set(zone, fmt);
      }
      const parts = fmt.formatToParts(nowMs);
      const y = +parts.find((x) => x.type === "year")?.value;
      const m = +parts.find((x) => x.type === "month")?.value;
      const d = +parts.find((x) => x.type === "day")?.value;
      if (y && m && d) return Date.UTC(y, m - 1, d);
    } catch {}
    return NaN;
  }

  // relativeDayLabel names a calendar day ("2026-12-29") strictly as a relative
  // day (昨天, 前天, 三天前, 四天前, ...) in the explicit source time zone tz,
  // never as a calendar date and never guessing from the browser's zone when tz
  // is missing or invalid. Used for daily electricity readings.
  function relativeDayLabel(day, nowMs = Date.now(), tz = "") {
    const m = DAY_RE.exec(String(day || ""));
    const utc = m ? Date.UTC(+m[1], +m[2] - 1, +m[3]) : NaN;
    if (!m || new Date(utc).toISOString().slice(0, 10) !== m[0]) return "";
    const today = todayUtcInZone(nowMs, tz);
    if (!Number.isFinite(today)) return "";
    const ago = Math.round((today - utc) / 86_400_000);
    if (ago < 0) return "";
    if (ago === 0) return tx("common.today", "今天");
    const name = DAY_NAMES[ago - 1];
    if (name) return tx(...name);
    if (ago <= 10) {
      const n = globalThis.DuomuI18n?.isEn?.() ? ago : ZH_DAY_DIGITS[ago];
      return tx("wb.agoDayExact", "{n}天前", { n });
    }
    return tx("wb.agoDay", "{n} 天前", { n: ago });
  }

  // readingDay finds the day a reading counts, which an extension writes at
  // the end of the row's detail: "数据日期 · 2026-12-29". "" when it has none.
  function readingDay(detail) {
    const day = String(detail || "").split("·").at(-1).trim();
    return DAY_RE.test(day) ? day : "";
  }

  function formatStopwatch(totalSec) {
    const s = Math.max(0, Math.floor(totalSec));
    const h = Math.floor(s / 3600);
    const m = Math.floor((s % 3600) / 60);
    const sec = s % 60;
    if (h >= 24) return `${Math.floor(h / 24)}d ${pad2(h % 24)}h`;
    return h > 0 ? `${h}:${pad2(m)}:${pad2(sec)}` : `${pad2(m)}:${pad2(sec)}`;
  }

  function formatCoarse(totalSec) {
    const m = Math.floor(Math.max(0, totalSec) / 60);
    if (m < 60) return `${Math.max(1, m)}m`;
    const h = Math.floor(m / 60);
    const remM = m % 60;
    if (h >= 24) {
      const d = Math.floor(h / 24);
      const remH = h % 24;
      return remH ? `${d}d ${remH}h` : `${d}d`;
    }
    return remM ? `${h}h ${remM}m` : `${h}h`;
  }

  function elapsedSec(since, nowMs = Date.now()) {
    const ms = parseMs(since);
    return ms > 0 ? Math.max(0, Math.floor((nowMs - ms) / 1000)) : -1;
  }

  function isActiveBusyStatus(status) {
    return ACTIVE_BUSY_STATUSES.has(status);
  }

  function serverWorkerStatus(w) {
    return w.status === "blocked" && w.quiet_ask ? "working" : w.status;
  }

  function hasActiveBusyWorker(workers, statusOf) {
    for (const w of workers || []) {
      if (!w || w.ended) continue;
      const st = typeof statusOf === "function" ? statusOf(w) : serverWorkerStatus(w);
      if (ACTIVE_BUSY_STATUSES.has(st)) return true;
    }
    return false;
  }

  // Earliest busy_since among actively executing workers (working/compacting/starting,
  // including quiet_ask). Idle/done/blocked/ended workers are excluded. Legacy workers
  // already active on the hub without busy_since fall back to created_at.
  function earliestBusyInfo(workers, statusOf) {
    let since = "", fallback = false;
    for (const w of workers || []) {
      if (!w || w.ended) continue;
      const st = typeof statusOf === "function" ? statusOf(w) : serverWorkerStatus(w);
      if (!ACTIVE_BUSY_STATUSES.has(st)) continue;
      let cand = w.busy_since || "", fb = false;
      if (!cand && ACTIVE_BUSY_STATUSES.has(serverWorkerStatus(w))) {
        cand = w.created_at || "";
        fb = true;
      }
      if (!parseExact(cand)) continue;
      const cmp = since ? compareExact(cand, since) : -1;
      if (cmp < 0) { since = cand; fallback = fb; }
      else if (cmp === 0 && !fb) fallback = false;
    }
    return { since, fallback };
  }

  function earliestBusySince(workers, statusOf) {
    return earliestBusyInfo(workers, statusOf).since;
  }

  function formatStartClock(since, withSeconds = true) {
    const ms = parseMs(since);
    if (!ms) return "";
    const d = new Date(ms);
    return withSeconds
      ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`
      : `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  }

  function timerTitle(kind, since, fallback = false) {
    const at = formatStartClock(since, kind === "stopwatch");
    if (!at) return "";
    if (kind === "wait") return tx("task.timerWaitSince", "等待始于 {at}", { at });
    return fallback
      ? tx("task.timerStartFallback", "存续始于 {at}（Worker 建于此时）", { at })
      : tx("task.timerStart", "开始于 {at}", { at });
  }

  function formatTimerText(kind, sec) {
    if (sec < 0) return "";
    return kind === "wait"
      ? tx("task.timerWaited", "已等 {dur}", { dur: formatCoarse(sec) })
      : formatStopwatch(sec);
  }

  function timerGroupHTML(pillHTML, { kind, since, fallback = false, nowMs = null, esc = String } = {}) {
    if (!since || !parseExact(since)) return pillHTML;
    const isWait = kind === "wait";
    let text = "", longCls = "";
    if (typeof nowMs === "number") {
      const sec = elapsedSec(since, nowMs);
      if (sec >= 0) {
        text = formatTimerText(kind, sec);
        if (!isWait && sec >= LONG_TIMER_SEC) longCls = " is-long";
      }
    }
    const tip = timerTitle(kind, since, fallback);
    const titleAttr = tip ? ` title="${esc(tip)}"` : "";
    const cls = `tm-num tm-b-readout${isWait ? " is-wait" : ""}${longCls}`;
    return `<span class="tm-b-group"${titleAttr}><time class="${cls}" datetime="${esc(since)}" data-timer-since="${esc(since)}" data-timer-kind="${isWait ? "wait" : "stopwatch"}">${esc(text)}</time>${pillHTML}</span>`;
  }

  let timerInterval = 0;

  function visibleTimerRoots() {
    if (typeof document === "undefined") return [];
    const roots = [];
    const taskPanel = document.getElementById("task-panel");
    if (taskPanel && !taskPanel.hidden) roots.push(taskPanel);
    const barPanel = document.querySelector("#ptx-bar:not([hidden]) .ptx-bar-panel");
    if (barPanel) roots.push(barPanel);
    return roots;
  }

  function collectTimerNodes(roots) {
    const nodes = [];
    for (const r of roots) {
      if (typeof r?.querySelectorAll === "function") nodes.push(...r.querySelectorAll("[data-timer-since]"));
    }
    return nodes;
  }

  function updateNodes(nodes, nowMs) {
    for (const el of nodes) {
      const since = el.dataset.timerSince || "";
      const kind = el.dataset.timerKind || "stopwatch";
      const sec = elapsedSec(since, nowMs);
      if (sec < 0) continue;
      const next = formatTimerText(kind, sec);
      if (el.textContent !== next) el.textContent = next;
      if (kind === "stopwatch") el.classList.toggle("is-long", sec >= LONG_TIMER_SEC);
    }
    return nodes.length;
  }

  function tickTimers(root = null, nowMs = Date.now()) {
    return updateNodes(collectTimerNodes(root ? [root] : visibleTimerRoots()), nowMs);
  }

  function stopTimers() {
    if (timerInterval) {
      clearInterval(timerInterval);
      timerInterval = 0;
    }
  }

  function syncTimers(root = null) {
    const nowMs = Date.now();
    const visibleRoots = typeof document !== "undefined" && !document.hidden ? visibleTimerRoots() : [];
    const visible = collectTimerNodes(visibleRoots);
    if (!visible.length) {
      if (root && !visibleRoots.includes(root)) updateNodes(collectTimerNodes([root]), nowMs);
      stopTimers();
      return;
    }
    const coveredByVisible = (el) => visibleRoots.some((r) =>
      r === el ||
      (typeof r.contains === "function" && r.contains(el)) ||
      (typeof el.contains === "function" && el.contains(r)),
    );
    if (root && !coveredByVisible(root)) {
      const seen = new Set(visible);
      for (const el of collectTimerNodes([root])) {
        if (!seen.has(el)) visible.push(el);
      }
    }
    updateNodes(visible, nowMs);
    if (!timerInterval) {
      timerInterval = setInterval(() => {
        if (document.hidden || tickTimers(null) === 0) stopTimers();
      }, 1000);
    }
  }

  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", () => {
      if (document.hidden) stopTimers();
      else syncTimers();
    });
  }

  window.duomuTime = {
    parseExact, compareExact, maxExact,
    parseMs, localTimeZone, dayLabel, relativeDayLabel, readingDay, formatStopwatch, formatCoarse, elapsedSec,
    isActiveBusyStatus, hasActiveBusyWorker, earliestBusyInfo, earliestBusySince,
    formatTimerText, timerTitle, timerGroupHTML,
    tickTimers, syncTimers, stopTimers,
  };
})();
