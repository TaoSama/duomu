// How the workbench writes a reading: the number and its unit, the day it
// counts or how old it is. The overview, module pages and any other page draw
// a module's figures with this.
(() => {
  "use strict";
  const { dayLabel, relativeDayLabel, readingDay } = window.duomuTime;
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const locale = () => globalThis.DuomuI18n?.locale?.() || "zh-CN";
  const numFmtCache = new Map();
  const NUM_OPTS = {
    sci: { notation: "scientific", maximumSignificantDigits: 3 },
    small: { maximumSignificantDigits: 2 },
    std: { maximumFractionDigits: 2 },
    compact: { notation: "compact", maximumFractionDigits: 1 },
  };
  function getNumFmt(kind) {
    const loc = locale();
    const key = `${loc}|${kind}`;
    let fmt = numFmtCache.get(key);
    if (!fmt) {
      fmt = new Intl.NumberFormat(loc, NUM_OPTS[kind]);
      numFmtCache.set(key, fmt);
    }
    return fmt;
  }
  const MINUTE = 60_000, HOUR = 60 * MINUTE, DAY = 24 * HOUR;
  const STALE_AFTER = 6 * HOUR;
  const COMPACT_FROM = 100_000, HUGE = 1e15, TINY = 1e-6; // beyond them a number is written as a power of ten
  const CARD_FIGURES = 6;
  const TIMESTAMP = /(?:[^\s·]+\s*·\s*)?(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[-+]\d\d:\d\d))/;
  const NO_VALUE = /^(?:|-|—|暂无|暂无数据|不可用|unknown|unavailable)$/i;
  const ELECTRIC_LABEL = /用电|耗电|电量|电表|\belectricity\b|\bdaily\s+power\b/i;
  const ELECTRIC_DATED = /用电|耗电|电量|电表|\belectricity\b|\bdaily\s+power\b|\bpower\b/i;
  const ELECTRIC_UNIT = /(?:^|\s|\d)(?:[kmg]?wh|度)(?:\s|$)/i;

  function zoneOf(timestamp) {
    const m = /(Z|[+-]\d{2}:\d{2})$/i.exec(String(timestamp || "").trim());
    if (!m) return "";
    return m[1].toUpperCase() === "Z" ? "UTC" : m[1];
  }

  function sourceZoneOf(obj, fallback) {
    const explicit = String(obj?.time_zone || "").trim();
    if (explicit) return explicit;
    const fromSource = zoneOf(obj?.source_at || obj?.updated_at);
    if (fromSource) return fromSource;
    const fromAt = zoneOf(obj?.at);
    if (fromAt && fromAt !== "UTC") return fromAt;
    if (fallback) return sourceZoneOf(fallback);
    return "";
  }

  function ownElectricity(m, date) {
    if (!m) return false;
    if (ELECTRIC_UNIT.test(String(m.value || ""))) return true;
    const label = String(m.label || "");
    return date ? ELECTRIC_DATED.test(label) : ELECTRIC_LABEL.test(label);
  }

  function isElectricityMetric(m, peers) {
    if (!m) return false;
    const date = m.date || (m.detail ? rowTime(m.detail).date : "");
    if (ownElectricity(m, date)) return true;
    if (!date || !Array.isArray(peers) || !peers.length) return false;
    const series = seriesName({ ...m, date });
    return peers.some((p) => {
      if (!p) return false;
      const pd = p.date || (p.detail ? rowTime(p.detail).date : "");
      return pd && seriesName({ ...p, date: pd }) === series && ownElectricity(p, pd);
    });
  }

  function ago(at, now = Date.now()) {
    const ms = now - Date.parse(at);
    if (!Number.isFinite(ms)) return "";
    if (ms < MINUTE) return tx("wb.agoNow", "刚刚");
    if (ms < HOUR) return tx("wb.agoMin", "{n} 分钟前", { n: Math.floor(ms / MINUTE) });
    if (ms < DAY) return tx("wb.agoHour", "{n} 小时前", { n: Math.floor(ms / HOUR) });
    return tx("wb.agoDay", "{n} 天前", { n: Math.floor(ms / DAY) });
  }

  // splitValue separates the number to draw large from its unit:
  // "11.50 kWh" is 11.5 and kWh, "3 / 5 本" is 3 / 5 and 本.
  function splitValue(value) {
    const text = String(value ?? "").trim();
    const match = /^([-+]?\d[\d,]*(?:\.\d+)?(?:[eE][-+]?\d+)?)(\s*\/\s*\d[\d,]*(?:\.\d+)?)?\s*(.*)$/.exec(text);
    if (!match || /^[-:.]\d/.test(match[3])) return { number: text, unit: "" }; // a time or a version is no number
    const [, head, of = "", unit] = match;
    const n = Number(head.replaceAll(",", ""));
    if (of) return { number: head + of, unit };
    const size = Math.abs(n);
    if (size && (size < TINY || size >= HUGE)) return { number: getNumFmt("sci").format(n), unit };
    if (size && size < 0.01) return { number: getNumFmt("small").format(n), unit };
    if (size < COMPACT_FROM) return { number: getNumFmt("std").format(n), unit };
    const parts = getNumFmt("compact").formatToParts(n);
    const scale = parts.filter((part) => part.type === "compact").map((part) => part.value).join("");
    return { number: parts.filter((part) => part.type !== "compact").map((part) => part.value).join("").trim(), unit: [scale, unit].filter(Boolean).join(" ") };
  }

  // rowTime takes the day or the timestamp an extension writes into a row's
  // detail out of it; the rest of the detail stays.
  function rowTime(detail) {
    const day = readingDay(detail);
    if (day) return { detail: detail.split("·").slice(0, -2).join("·").trim(), at: "", date: day };
    const match = TIMESTAMP.exec(detail || "");
    if (!match || !Number.isFinite(Date.parse(match[1]))) return { detail: detail || "", at: "", date: "" };
    return { detail: detail.replace(match[0], "").replace(/^\s*·\s*|\s*·\s*$/g, ""), at: match[1], date: "" };
  }

  // seriesName drops the number that told a source's days apart ("Power 1",
  // "Power 2"): beside the day it says nothing.
  const seriesName = (m) => m.date ? String(m.label).replace(/\s*\d+$/, "") || m.label : m.label;
  const figureLabel = (m) => m.key === "records" ? tx("wb.figRecords", "记录") : seriesName(m);

  // figureText is a reading in one line, for a list.
  function figureText(value) {
    const { number, unit } = figureParts(value);
    return [number, unit].filter(Boolean).join(" ");
  }
  const isMissing = (value) => NO_VALUE.test(String(value ?? "").trim());
  const figureParts = (value) => isMissing(value) ? { number: tx("wb.figNoData", "暂无数据"), unit: "" } : splitValue(value);

  // describeReading is the single shared resolver for a reading's label,
  // calendar day, pending/missing state, and formatted number/unit across
  // Today, Overview, Preview and Module pages. Daily electricity readings always
  // compute relative days in the source's time zone and never fall back to a
  // calendar date; all other modules keep the general dayLabel rules.
  function describeReading(m, now = Date.now(), { tz = "", peers } = {}) {
    const parsed = m?.detail ? rowTime(m.detail) : null;
    const date = m?.date || parsed?.date || "";
    const at = m?.at || parsed?.at || "";
    const detail = parsed ? parsed.detail : "";
    const label = figureLabel({ ...m, date });
    const electric = isElectricityMetric(m, peers);
    const day = date ? (electric && relativeDayLabel ? relativeDayLabel(date, now, tz) : dayLabel(date, now)) : "";
    const missing = isMissing(m?.value);
    const { number, unit } = figureParts(m?.value);
    const text = [number, unit].filter(Boolean).join(" ");
    return { label, date, day, at, detail, missing, number, unit, text, electric };
  }

  // readingSummary writes one or more readings for a compact summary line
  // (Today glance): dated electricity readings show relative days in the
  // source's time zone and reader's language; undated readings never guess a
  // day and keep trailing label digits apart from numbers.
  function readingSummary(metrics, now = Date.now(), { tz = "" } = {}) {
    const list = Array.isArray(metrics) ? metrics : metrics ? [metrics] : [];
    if (!list.length) return "";
    const parts = list.map((m) => describeReading(m, now, { tz, peers: list }));
    if (parts.length === 1) {
      const r = parts[0];
      if (r.day) {
        return tx("wb.figSummaryDated", "{label}（{day}）{value}", { label: r.label, day: r.day, value: r.text });
      }
      const sep = /\d$/.test(r.label) && /^[-+]?\d/.test(r.text) ? " · " : " ";
      return `${r.label}${sep}${r.text}`;
    }
    const items = parts.map((r) => r.day
      ? tx("wb.figSummaryItem", "{day} {value}", { day: r.day, value: r.text })
      : r.text
    ).join(" · ");
    return tx("wb.figSummarySeries", "{label}（{items}）", { label: parts[0].label, items });
  }

  function summaryText(summary, now = Date.now()) {
    if (!summary) return "";
    const list = summary.metrics?.length ? summary.metrics : summary.metric ? [summary.metric] : null;
    if (!list) return summary.text || "";
    const metric = readingSummary(list, now, { tz: sourceZoneOf(summary) });
    return [summary.state, metric].filter(Boolean).join(" · ");
  }

  function sparkSVG(points) {
    const nums = (points || []).map(Number).filter(Number.isFinite);
    if (nums.length < 2) return "";
    const min = Math.min(...nums), span = Math.max(...nums) - min;
    const at = nums.map((n, i) => `${(i * 94 / (nums.length - 1) + 1).toFixed(1)},${(span ? 21 - (n - min) / span * 18 : 12).toFixed(1)}`);
    return `<svg class="wb-fig-spark" viewBox="0 0 96 24" preserveAspectRatio="none" aria-hidden="true"><polyline points="${at.join(" ")}" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" vector-effect="non-scaling-stroke"/></svg>`;
  }

  const isZero = (m) => /^[-+]?0+(?:\.0+)?(?!\d|\.|:|\s*\/)/.test(String(m.value ?? "").trim());

  // The words over a number. A daily figure goes by its day, and only the
  // first of a series spells out what is counted; another one its source has
  // not touched for an hour says so, in the warning colour once it is hours old.
  function headHTML(r, prev, esc, now) {
    const label = esc(r.label);
    if (r.day) {
      const again = prev?.date && prev.label === r.label;
      return `<span${again ? ' class="visually-hidden"' : ""}>${label}</span><span>${esc(r.day)}</span>`;
    }
    const age = r.at ? now - Date.parse(r.at) : 0;
    return `<span>${label}</span>${age >= HOUR ? `<small${age >= STALE_AFTER ? ' class="is-stale"' : ""}>${esc(ago(r.at, now))}</small>` : ""}`;
  }

  // figuresHTML draws figures: {label, value, tone?, at?, date?, trend?}. A
  // value that has not arrived is said in words, never as 0. previous is the
  // figure drawn just before these, when they are drawn one by one.
  function figuresHTML(metrics, esc, { max = CARD_FIGURES, now = Date.now(), previous, tz = "", peers } = {}) {
    const shown = (metrics || []).slice(0, max);
    if (!shown.length) return "";
    const ctxPeers = peers || (previous ? [previous, ...shown] : shown);
    const resolved = shown.map((m) => describeReading(m, now, { tz, peers: ctxPeers }));
    const prev0 = previous ? describeReading(previous, now, { tz, peers: ctxPeers }) : null;
    return `<dl class="wb-figs" data-count="${shown.length}"${shown.length > 1 && shown.every(isZero) ? " data-zero" : ""}>${shown.map((m, i) => {
      const r = resolved[i];
      return `<div class="wb-fig${r.date ? " is-dated" : ""}">
        <dt>${headHTML(r, i > 0 ? resolved[i - 1] : prev0, esc, now)}</dt>
        <dd${m.tone ? ` data-tone="${esc(m.tone)}"` : ""}${r.missing ? ' class="is-missing"' : ""}><b>${esc(r.number)}</b>${r.unit ? `<span>${esc(r.unit)}</span>` : ""}</dd>
        ${sparkSVG(m.trend)}</div>`;
    }).join("")}</dl>`;
  }

  window.duomuWorkbenchReading = { ago, splitValue, sparkSVG, rowTime, figureLabel, figureText, isMissing, zoneOf, sourceZoneOf, isElectricityMetric, describeReading, readingSummary, summaryText, figuresHTML, CARD_FIGURES };
})();
