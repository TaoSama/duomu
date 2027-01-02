// Topics and goals (话题与目标), the pure part: what the browser reads out
// of memory/okr.md and the hub's topic list, and the markup it draws from
// them. app-topics.js puts it on the page while the hub setting is on.
(() => {
  "use strict";
  const tx = (k, zh, v) => globalThis.DuomuI18n ? globalThis.DuomuI18n.t(k, v, zh)
    : v ? zh.replace(/\{(\w+)\}/g, (_, m) => v[m] ?? "") : zh;
  const COLORS = 12;
  const STATE_LABEL = new Proxy({ pending: "待拍板", doing: "进行中", done: "已完成" }, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return tx("topic.st." + prop, target[prop]);
      }
      return target[prop];
    },
  });
  // How full an unfinished key result's ring is when it gives no number.
  const RING = { doing: 0.55, ready: 0.3 };
  const CUE_MAX = 8;
  const SUMMARY_MAX = 64;
  let runDateFmt = {}, runDateTz = "";
  const formatRunDate = (en, d) => {
    if (isNaN(d)) return "Invalid Date";
    const tz = globalThis.window?.duomuTime?.localTimeZone?.() ?? new Intl.DateTimeFormat().resolvedOptions?.()?.timeZone ?? "";
    if (tz !== runDateTz) { runDateFmt = {}; runDateTz = tz; }
    const key = en ? "en" : "zh";
    const fmt = runDateFmt[key] || (runDateFmt[key] = new Intl.DateTimeFormat(en ? "en" : "zh-CN", { dateStyle: "medium" }));
    return fmt.format(d);
  };

  // The color a topic's name hashes to (the hub's FNV-1a), used as fallback
  // when no hub-persisted color is available.
  function colorOf(name) {
    let h = 0x811c9dc5;
    for (const b of new TextEncoder().encode(String(name))) h = Math.imul(h ^ b, 0x01000193) >>> 0;
    return (h % COLORS) + 1;
  }
  function validColor(c) {
    const n = Number(c);
    return Number.isInteger(n) && n >= 1 && n <= COLORS ? n : 0;
  }
  function savedColorOf(savedColors, name) {
    if (!savedColors || !name) return 0;
    const raw = typeof savedColors.get === "function" ? savedColors.get(name) : savedColors[name];
    return validColor(raw);
  }
  function resolveColor(color, name, savedColors) {
    return validColor(color) || savedColorOf(savedColors, name) || colorOf(name);
  }

  // Progress parsing rule (prefer showing no percentage over a wrong one):
  // 1. Strip URLs and calendar dates (YYYY/M/D, M/D/YYYY, and M/D next to date cues).
  // 2. Split detail into clauses and inspect each non-negative % or n/m (m > 0)
  //    using only the local text since the previous number in that clause:
  //    - Hard bounds/targets (以下/以内/以上/降到/压到/提升到/目标/under/below/at least/…)
  //      and bare 达到/reach without a progress cue are targets, never progress.
  //    - A token next to a progress cue (进度/进展/已完成/完成/推进/目前/当前/progress/done/completed)
  //      counts as explicit progress.
  // 3. Priority: explicit progress wins; unstarted [ ] without explicit progress
  //    stays unset (0); otherwise on [~], n/m wins over bare %; else null.
  const SHORT_DATE_BEFORE_RE = /(?:截止|日期|于|在|\b(?:on|by|before|until|due|since|from))\s*$/i;
  const SHORT_DATE_AFTER_RE = /^\s*(?:前|底|截止|日|号|上线|发布|交付|到期)/;
  const IMMEDIATE_PROG_RE = /(?:进度|进展|已完成|progress|done|completed?)\s*[:：=]?\s*$/i;
  const PROGRESS_CUE_RE = /(?:进度|进展|已完成|完成|推进|目前|当前|\b(?:progress|done|completed?|current(?:ly)?)\b)/i;
  const PROGRESS_AFTER_RE = /^\s*(?:已完成|完成|\b(?:done|completed?)\b)/i;
  const HARD_TARGET_BEFORE_RE = /(?:降到|压到|降至|降为|提升到|提高到|控制在|保持在|不超过|不低于|低于|高于|小于|大于|少于|超过|至少|最多|目标|阈值|[<>≤≥]=?|\b(?:under|below|above|over|within|at\s+least|at\s+most|less\s+than|more\s+than|up\s+to|target|goal)\b)/i;
  const HARD_TARGET_AFTER_RE = /^\s*(?:以下|以内|以上|目标|阈值)/;
  const SOFT_TARGET_BEFORE_RE = /(?:达到|\breach(?:ed|ing)?\b)/i;
  const PROGRESS_TOKEN_RE = /(?<![\d.,])(-?)(\d+(?:,\d{3})*(?:\.\d+)?)\s*%|(?<!\d\.)(?<![\d/])(-?)(\d+)\s*\/\s*(-?\d+)(?![\d/])(?!\.\d)/g;

  function parseProgress(detail, status) {
    const clean = String(detail || "")
      .replace(/https?:\/\/\S+/gi, " ")
      .replace(/(?<!\d)(?:\d{4}\/\d{1,2}\/\d{1,2}|\d{1,2}\/\d{1,2}\/\d{2,4})(?!\d)/g, " ")
      .replace(/(?<!\d\.)(?<![\d/])(\d{1,2})\s*\/\s*(\d{1,2})(?![\d/])(?!\.\d)/g, (m, a, b, off, s) => {
        const mo = Number(a), dy = Number(b);
        if (mo < 1 || mo > 12 || dy < 1 || dy > 31) return m;
        const pre = s.slice(Math.max(0, off - 16), off);
        const post = s.slice(off + m.length, off + m.length + 12);
        if (IMMEDIATE_PROG_RE.test(pre)) return m;
        return SHORT_DATE_BEFORE_RE.test(pre) || SHORT_DATE_AFTER_RE.test(post) ? " " : m;
      });
    let explicitPct = null, barePct = null, explicitFrac = null, bareFrac = null;
    for (const clause of clean.split(/[，;；。!！?\n]|(?<!\d)\.(?!\d)|,(?!\d{3}(?!\d))/)) {
      let prevEnd = 0;
      for (const m of clause.matchAll(PROGRESS_TOKEN_RE)) {
        const before = clause.slice(prevEnd, m.index);
        const after = clause.slice(m.index + m[0].length);
        prevEnd = m.index + m[0].length;
        if (m[2] !== undefined) {
          if (m[1]) continue;
          const v = Number(m[2].replace(/,/g, ""));
          if (!Number.isFinite(v)) continue;
          const hasProg = PROGRESS_CUE_RE.test(before) || PROGRESS_AFTER_RE.test(after);
          if (HARD_TARGET_BEFORE_RE.test(before) || HARD_TARGET_AFTER_RE.test(after)) continue;
          if (SOFT_TARGET_BEFORE_RE.test(before) && !hasProg) continue;
          const val = Math.min(1, v / 100);
          if (hasProg) { if (explicitPct === null) explicitPct = val; }
          else if (barePct === null) barePct = val;
        } else {
          if (m[3]) continue;
          const num = Number(m[4]), den = Number(m[5]);
          if (den <= 0) continue;
          const hasProg = PROGRESS_CUE_RE.test(before) || PROGRESS_AFTER_RE.test(after);
          const val = Math.min(1, num / den);
          if (hasProg) { if (explicitFrac === null) explicitFrac = val; }
          else if (bareFrac === null) bareFrac = val;
        }
      }
    }
    if (explicitPct !== null) return explicitPct;
    if (explicitFrac !== null) return explicitFrac;
    if (status === "todo") return null;
    if (bareFrac !== null) return bareFrac;
    if (barePct !== null) return barePct;
    return null;
  }

  function buildOKRItem(title, detail, status, line, topic, extraTrig = "") {
    const trig = (detail.match(/触发[:：]\s*(.+)$/) || [])[1] || extraTrig || "";
    const state = status === "done" ? "done" : status === "doing" ? "doing"
      : /已就绪|可启动|ready/i.test(trig || detail) ? "ready" : /待确认|待拍板|拍板/.test(detail) ? "confirm" : "waiting";
    const parsedProgress = state === "done" ? 1 : parseProgress(detail, status);
    const progress = parsedProgress ?? (RING[state] || 0);
    const trimmedTrig = trig.trim();
    const withoutParen = trimmedTrig.replace(/[（(].*$/, "").trim();
    const shortTrig = withoutParen || trimmedTrig.replace(/^[（(]+|[）)]+$/g, "").trim();
    const cue = {
      done: tx("topic.cue.done", "已完成"),
      doing: tx("topic.cue.doing", "推进中"),
      ready: tx("topic.cue.ready", "条件已就绪"),
      confirm: tx("topic.cue.confirm", "待确认"),
    }[state] || (shortTrig.length > CUE_MAX ? shortTrig.slice(0, CUE_MAX) + "…" : shortTrig);
    return { title, detail, status, state, progress, cue, line, topic };
  }

  // memory/okr.md: a "## " heading per objective, "- [ ] / [~] / [x]" lines
  // for its key results, "**title**：detail", "触发：condition", and a link to
  // a topic as "（话题：name）" at the end.
  function parseOKR(md) {
    const objs = [];
    let cur = null, last = null, line = 0;
    for (const raw of String(md || "").split(/\r?\n/)) {
      line++;
      const t = raw.trim();
      if (/^#{2,3}\s/.test(t)) { cur = { title: t.replace(/^#+\s*/, ""), line, items: [] }; objs.push(cur); last = null; continue; }
      const m = raw.match(/^\s*[-*+]\s+`?\[([ xX~/])\]`?\s+(.+)$/);
      if (m && cur) {
        const status = /x/i.test(m[1]) ? "done" : /[~/]/.test(m[1]) ? "doing" : "todo";
        let topic = "";
        const body = m[2].replace(/[（(]话题[:：]\s*(.+?)[）)]\s*$/, (_, n) => { topic = n.trim(); return ""; }).trim();
        const bm = body.match(/^\*\*(.+?)\*\*(?:\s*[:：]\s*(.*))?$/);
        let title, detail;
        if (bm) {
          title = bm[1].trim();
          detail = (bm[2] || "").trim();
        } else {
          // Split unbolded lines on fullwidth "：" or ASCII ":" that is not a URL scheme (://) or time (14:30).
          const cm = body.match(/^(.+?)(?:：|(?<!\d):(?!\/\/)|:(?=\s|$))\s*(.*)$/);
          title = (cm ? cm[1] : body).trim();
          detail = (cm ? cm[2] : "").trim();
        }
        const item = buildOKRItem(title, detail, status, line, topic);
        cur.items.push(item);
        last = item;
        continue;
      }
      if (last && cur) {
        const tm = raw.match(/^(?:\s+(?:[-*+]\s+)?|\s*)触发[:：]\s*(.+)$/);
        if (tm) {
          const updated = buildOKRItem(last.title, last.detail, last.status, last.line, last.topic, tm[1].trim());
          Object.assign(last, updated);
          continue;
        }
      }
      last = null;
    }
    const rank = { doing: 0, ready: 1, confirm: 2, waiting: 2, done: 3 };
    for (const o of objs) {
      o.items.sort((a, b) => rank[a.state] - rank[b.state] || a.line - b.line);
      o.done = o.items.filter((i) => i.status === "done").length;
    }
    const kept = objs.filter((o) => o.items.length);
    return { objs: kept, open: kept.reduce((s, o) => s + o.items.length - o.done, 0) };
  }

  function resolveGoalTopic(name, topics, topicRenames) {
    if (!name || !topics) return null;
    const direct = topics.get(name);
    if (direct) return direct;
    const mapped = topicRenames && typeof topicRenames === "object" ? topicRenames[name] : "";
    return mapped ? (topics.get(mapped) || null) : null;
  }

  const isChatEntry = (e) => !!e && (!e.role || e.role === "user" || e.role === "collie");
  const fallbackMs = (ts) => { const ms = Date.parse(ts || ""); return Number.isFinite(ms) && ms > 0 ? ms : 0; };
  const compareExactTime = (a, b) => window.duomuTime ? window.duomuTime.compareExact(a, b) : (fallbackMs(a) - fallbackMs(b));
  const maxTime = (a, b) => window.duomuTime ? window.duomuTime.maxExact(a, b) : (compareExactTime(b, a) > 0 ? b : a);
  const topicTimeStr = (t) => t?.last_chat_at || t?.latest || "";
  const compareTopicName = (a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0);

  const CHAIN_MAX_HOPS = 12;
  const isTalk = (e) => e && (e.role === "user" || e.role === "collie");
  const FILE_QUOTE_HEADER_RE = /^\[引用 \d+\] [^\r\n]+ · (?:第 \d+(?:–\d+)? 行|「[^\r\n]+」一节) · 版本 [0-9a-f]{7}(?:（预览）)?(?: · 机器 [^\r\n（]+)?（[^\r\n]+ 读取）\r?\n/;
  const CHAT_QUOTE_HEADER_RE = /^\[引用 \d+\] 聊天消息 ([a-zA-Z0-9_-]+) · [^\r\n]+ · [^\r\n]+\r?\n/;
  const QUOTE_BODY_RE = /^(?:> [^\r\n]*(?:\r?\n|$))+/;
  const QUOTE_NOTE_RE = /^意见：[^\r\n]*(?:\r?\n|$)/;

  // Extract deduplicated chat entry IDs from leading quote blocks formatted by
  // file-quotes.js (matching renderSent).
  function chatQuoteEntryIDs(text) {
    let rest = String(text || "");
    if (!rest.startsWith("[引用 ")) return [];
    const ids = [], seen = new Set();
    while (rest) {
      const chat = CHAT_QUOTE_HEADER_RE.exec(rest);
      const h = chat || FILE_QUOTE_HEADER_RE.exec(rest);
      if (!h) break;
      const raw = QUOTE_BODY_RE.exec(rest.slice(h[0].length));
      if (!raw) break;
      if (chat && !seen.has(chat[1])) {
        seen.add(chat[1]);
        ids.push(chat[1]);
      }
      rest = rest.slice(h[0].length + raw[0].length);
      const note = QUOTE_NOTE_RE.exec(rest);
      if (note) rest = rest.slice(note[0].length);
      rest = rest.replace(/^\r?\n/, "");
    }
    return ids;
  }

  // Resolve each loaded entry's effective topic: explicit topic wins; an
  // untagged talk entry inherits along unambiguous re.entry quote chains or
  // leading chat fragment quotes so option picks and quoted replies stay
  // joined with their topic.
  function effectiveTopics(entries) {
    const list = entries || [];
    const byId = new Map(), eff = new Map();
    for (const e of list) {
      if (!e || e.removed) continue;
      if (e.id) byId.set(e.id, e);
      eff.set(e, e.topic || "");
    }
    const inheritUp = () => {
      for (let pass = 0; pass < CHAIN_MAX_HOPS; pass++) {
        let changed = false;
        for (const e of list) {
          if (!isTalk(e) || e.removed || eff.get(e)) continue;
          const seen = new Set(e.id ? [e.id] : []);
          let cur = e.re?.entry || "";
          let resolved = "";
          for (let hop = 0; hop < CHAIN_MAX_HOPS && cur && !seen.has(cur); hop++) {
            seen.add(cur);
            const p = byId.get(cur);
            if (!p || p.removed) break;
            const t = eff.get(p);
            if (t) { resolved = t; break; }
            cur = p.re?.entry || "";
          }
          if (!resolved && e.role === "user") {
            const qIds = chatQuoteEntryIDs(e.text);
            if (qIds.length) {
              let found = "";
              for (const qid of qIds) {
                const p = byId.get(qid);
                const t = p && !p.removed ? eff.get(p) : "";
                if (!t) continue;
                if (!found) found = t;
                else if (found !== t) { found = ""; break; }
              }
              resolved = found;
            }
          }
          if (resolved) { eff.set(e, resolved); changed = true; }
        }
        if (!changed) break;
      }
    };
    inheritUp();
    // Backfill untagged ancestors when all quoting replies share one topic.
    const kidsOf = new Map();
    for (const e of list) {
      const pid = isTalk(e) && !e.removed ? e.re?.entry : "";
      if (!pid) continue;
      if (!kidsOf.has(pid)) kidsOf.set(pid, []);
      kidsOf.get(pid).push(e);
    }
    for (let hop = 0; hop < CHAIN_MAX_HOPS; hop++) {
      let changed = false;
      for (const e of list) {
        if (!isTalk(e) || e.removed || !e.id || eff.get(e)) continue;
        const kids = kidsOf.get(e.id);
        if (!kids?.length) continue;
        let found = "";
        for (const c of kids) {
          const ct = eff.get(c);
          if (!ct) continue;
          if (!found) found = ct;
          else if (found !== ct) { found = ""; break; }
        }
        if (found) { eff.set(e, found); changed = true; }
      }
      if (!changed) break;
    }
    inheritUp();
    return eff;
  }

  // The topics the chat shows: the hub's list, plus older ones the loaded
  // history carries. Each knows the entries of it that are loaded.
  function buildTopics(views, entries, { pending, activePending, workers, workerStatus, savedColors } = {}) {
    const topics = new Map();
    const eff = effectiveTopics(entries);
    for (const v of views || []) {
      const lastChatAt = v.last_chat_at || v.latest || "";
      const vPending = Array.isArray(v.pending_ids) ? v.pending_ids.filter(Boolean)
        : v.pending_id ? [v.pending_id] : [];
      const waitingTimerNextRun = validTime(v.waiting_timer_next_run) ? String(v.waiting_timer_next_run) : "";
      topics.set(v.name, {
        ...v,
        color: resolveColor(v.color, v.name, savedColors),
        last_chat_at: lastChatAt,
        latest: lastChatAt,
        done_at: v.done_at || "",
        busy_since: v.busy_since || "",
        busy_since_fallback: Boolean(v.busy_since_fallback),
        has_waiting_timer: Boolean(v.has_waiting_timer),
        waiting_timer_next_run: waitingTimerNextRun,
        pendingIds: vPending,
        pendingId: v.pending_id || vPending.at(-1) || "",
        pendingAt: "",
        ids: [],
        latestEntry: null,
        latestChatEntry: null,
      });
    }
    for (const e of entries || []) {
      const name = eff.get(e);
      if (!name || e.removed) continue;
      const chat = isChatEntry(e);
      let t = topics.get(name);
      if (!t) {
        const lastChatAt = chat ? (e.at || "") : "";
        t = {
          name,
          color: resolveColor(0, name, savedColors),
          state: "done",
          count: 0,
          latest: lastChatAt,
          last_chat_at: lastChatAt,
          done_at: "",
          busy_since: "",
          busy_since_fallback: false,
          has_waiting_timer: false,
          waiting_timer_next_run: "",
          pendingIds: [],
          pendingId: "",
          pendingAt: "",
          ids: [],
          latestEntry: null,
          latestChatEntry: null,
          old: true,
        };
        topics.set(name, t);
      }
      const key = e.id || e._k || "";
      if (key && !t.ids.includes(key)) t.ids.push(key);
      if (!t.latestEntry || compareExactTime(e.at, t.latestEntry.at) >= 0) t.latestEntry = e;
      if (chat) {
        const nextChatAt = maxTime(t.last_chat_at, e.at || "");
        t.last_chat_at = nextChatAt;
        t.latest = nextChatAt;
        if (!t.latestChatEntry || compareExactTime(e.at, t.latestChatEntry.at) >= 0) t.latestChatEntry = e;
      }
      if (t.old) t.count = t.ids.length;
    }
    if (Array.isArray(pending) || Array.isArray(activePending)) {
      const serverById = new Map((pending || []).filter((p) => p?.id).map((p) => [p.id, p]));
      const activeById = new Map((activePending || []).filter((p) => p?.id).map((p) => [p.id, p]));
      for (const t of topics.values()) {
        const known = [];
        const addKnown = (id) => { if (id && !known.includes(id)) known.push(id); };
        for (const id of t.pendingIds || []) addKnown(id);
        for (const id of t.ids) if (serverById.has(id) || activeById.has(id)) addKnown(id);
        const live = known.filter((id) => activeById.has(id));
        t.pendingIds = live;
        t.pendingId = live.at(-1) || "";
        let waitSince = "";
        for (const id of live) {
          const at = activeById.get(id)?.at || serverById.get(id)?.at || "";
          if (at && (!waitSince || compareExactTime(at, waitSince) < 0)) waitSince = at;
        }
        t.pendingAt = waitSince;
        if (t.state === "pending" && !t.pendingId && known.some((id) => serverById.has(id))) {
          t.state = "doing";
        }
      }
    }
    if (Array.isArray(workers) && window.duomuTime?.earliestBusyInfo) {
      const byTopic = new Map();
      for (const w of workers) {
        if (!w || !w.topic || w.ended) continue;
        if (!byTopic.has(w.topic)) byTopic.set(w.topic, []);
        byTopic.get(w.topic).push(w);
      }
      for (const t of topics.values()) {
        const list = byTopic.get(t.name);
        if (!list) continue;
        t.hasBusyWorker = window.duomuTime.hasActiveBusyWorker(list, workerStatus);
        const busy = window.duomuTime.earliestBusyInfo(list, workerStatus);
        t.busy_since = busy.since;
        t.busy_since_fallback = busy.fallback;
      }
    }
    return topics;
  }
  // Waiting on the human first, then by latest real conversation time, then name.
  const activeTopics = (topics, filter = "") => [...topics.values()]
    .filter((t) => t.state !== "done" || (!!filter && t.name === filter))
    .sort((a, b) => (a.state === "pending" ? 0 : 1) - (b.state === "pending" ? 0 : 1)
      || compareExactTime(topicTimeStr(b), topicTimeStr(a))
      || compareTopicName(a, b));
  const newestTopicFirst = (a, b) => compareExactTime(topicTimeStr(b), topicTimeStr(a)) || compareTopicName(a, b);
  const doneTopics = (topics) => [...topics.values()].filter((t) => t.state === "done").sort(newestTopicFirst);
  const newestEntryFirst = (a, b) => compareExactTime(b.at, a.at);
  const summary = (e) => String(e?.text || "").replace(/\*\*|`/g, "").split("\n")[0].slice(0, SUMMARY_MAX);

  // Markup. esc escapes text for HTML.
  const tone = (t) => `style="--tc:var(--topic-${validColor(t?.color) || 1})"`;
  const dot = (t) => `<span class="pt-dot" ${tone(t)}></span>`;
  const cue = (t) => `<span class="pt-cue${t.state === "pending" ? " is-pending" : ""}">${STATE_LABEL[t.state] || ""}</span>`;
  function ring(it) {
    if (it.state === "done") return `<svg class="pt-ring is-done" viewBox="0 0 12 12" aria-hidden="true"><circle cx="6" cy="6" r="5.4"/><path d="M3.7 6.1l1.5 1.5 3.1-3.2"/></svg>`;
    const r = 4.6, c = 2 * Math.PI * r;
    return `<svg class="pt-ring is-${it.state}" viewBox="0 0 12 12" aria-hidden="true"><circle class="tr" cx="6" cy="6" r="${r}"/><circle class="fl" cx="6" cy="6" r="${r}" stroke-dasharray="${(c * it.progress).toFixed(2)} ${c.toFixed(2)}"/></svg>`;
  }

  // The task panel's 目标 tab: an objective a group, its key results with a
  // ring; one linked to a topic opens the topic, the others their line in okr.md.
  function goalsHTML(okr, topics, esc, topicRenames = null) {
    if (okr.error) return `<div class="tp-empty" role="status">${esc(tx("task.readErr", "读取失败：{err}", { err: okr.error }))}</div>`;
    if (!okr.loaded) return `<div class="tp-empty" role="status">${esc(tx("common.loading", "加载中…"))}</div>`;
    const objs = okr.objs || [];
    const viewOkr = esc(tx("topic.viewOkr", "在 okr.md 中查看"));
    const cueMap = { done: tx("topic.cue.done", "已完成"), doing: tx("topic.cue.doing", "推进中"), ready: tx("topic.cue.ready", "条件已就绪"), confirm: tx("topic.cue.confirm", "待确认") };
    const groups = objs.map((o) => `<section class="ptg-obj"><div class="ptg-h"><button type="button" class="ptg-t" data-pt-okr="${o.line}" title="${viewOkr}"><span class="ptg-t-txt">${esc(o.title)}</span></button><small>${o.done}/${o.items.length}</small></div>${o.items.map((it) => {
      const t = resolveGoalTopic(it.topic, topics, topicRenames);
      const act = t ? `data-pt-open="${esc(t.name)}" title="${esc(tx("topic.readTopic", "读话题「{name}」", { name: t.name }))}"` : `data-pt-okr="${it.line}" title="${viewOkr}"`;
      const cueText = cueMap[it.state] || it.cue;
      return `<button type="button" class="ptg-kr is-${it.state}" ${act}>${ring(it)}<span class="ptg-kr-t">${esc(it.title)}</span>${t ? dot(t) : ""}<span class="pt-cue${it.state === "confirm" ? " is-pending" : ""}">${esc(cueText)}</span></button>`;
    }).join("")}</section>`).join("");
    const empty = groups ? "" : `<div class="tp-empty">${esc(tx("topic.empty", "还没有目标"))}<span>${esc(tx("topic.emptySub", "Duomu 会把你定的目标记在 memory/okr.md，一个目标一组。"))}</span></div>`;
    const footParts = [];
    if (okr.exists) footParts.push(`<button type="button" data-pt-okr="1" class="mono">okr.md</button>`);
    if (okr.doneExists) footParts.push(`<button type="button" data-pt-okr-done class="pt-link">${esc(tx("topic.archived", "已归档"))} <span class="mono">okr-done.md</span></button>`);
    const foot = footParts.length ? `<div class="ptg-foot">${footParts.join('<span aria-hidden="true">·</span>')}</div>` : "";
    return `<div class="ptg">${groups}${empty}${foot}</div>`;
  }

  const EN_MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  const pad2 = (n) => String(n).padStart(2, "0");
  function validTime(at) {
    if (!at) return null;
    const d = new Date(at);
    return Number.isNaN(d.getTime()) || d.getFullYear() <= 2000 ? null : d;
  }
  function defaultDoneTime(at) {
    const d = validTime(at);
    if (!d) return "";
    const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
    const now = new Date(), y = new Date(now);
    y.setDate(y.getDate() - 1);
    if (d.toDateString() === now.toDateString()) return hm;
    if (d.getFullYear() === now.getFullYear() && d.toDateString() === y.toDateString()) {
      return `${tx("common.yesterday", "昨天")} ${hm}`;
    }
    const sameYear = d.getFullYear() === now.getFullYear();
    const day = globalThis.DuomuI18n?.isEn?.()
      ? `${EN_MONTHS[d.getMonth()]} ${d.getDate()}${sameYear ? "" : `, ${d.getFullYear()}`}`
      : `${sameYear ? "" : d.getFullYear() + "年"}${d.getMonth() + 1}月${d.getDate()}日`;
    return `${day} ${hm}`;
  }

  // The bar above the composer: active topic chips, or completed chips with
  // dashed borders when nothing is active; the full list folds under 话题 N.
  const icon = (name) => window.duomuIcons.svg(name);
  function topicListHTML(topics, { filter = "", formatTime = null, nowMs = null } = {}, esc) {
    if (!topics.size) return "";
    const act = activeTopics(topics).filter((t) => !t.scheduled);
    const hist = [...topics.values()].filter((t) => t.state === "done" && !t.scheduled)
      .sort((a, b) => compareExactTime(b.done_at, a.done_at) || newestTopicFirst(a, b));
    const scheduled = [...topics.values()].filter((t) => t.scheduled).sort(newestTopicFirst);
    const fmtTime = typeof formatTime === "function" ? formatTime : defaultDoneTime;
    const statusPill = (t) => {
      if (t.state === "pending") {
        const pill = `<span class="tp-st wait"><span class="dot blocked"></span>${esc(tx("task.st.wait", "等你"))}</span>`;
        const hasBusy = t.hasBusyWorker ?? Boolean(t.busy_since);
        if (!hasBusy && t.pendingAt && window.duomuTime?.timerGroupHTML) {
          return window.duomuTime.timerGroupHTML(pill, { kind: "wait", since: t.pendingAt, nowMs, esc });
        }
        return pill;
      }
      if (t.state === "doing") {
        const pill = `<span class="tp-st work"><span class="dot working"></span>${esc(tx("task.st.work", "在做"))}</span>`;
        if (t.busy_since && window.duomuTime?.timerGroupHTML) {
          return window.duomuTime.timerGroupHTML(pill, { kind: "stopwatch", since: t.busy_since, fallback: Boolean(t.busy_since_fallback), nowMs, esc });
        }
        const waitingAt = t.has_waiting_timer && validTime(t.waiting_timer_next_run) ? t.waiting_timer_next_run : "";
        if (waitingAt) {
          const label = fmtTime(waitingAt);
          if (label) {
            const title = tx("topic.nextWake", "下次唤醒 {time}", { time: label });
            return `${pill}<time class="tp-time pt-wait-time" datetime="${esc(waitingAt)}" title="${esc(title)}">→ ${esc(label)}</time>`;
          }
        }
        return pill;
      }
      const at = (t.scheduled ? topicTimeStr(t) : t.done_at) || "";
      if (!validTime(at)) return "";
      const label = fmtTime(at);
      return label ? `<time class="tp-time pt-row-time" datetime="${esc(at)}">${esc(label)}</time>` : "";
    };
    // A finished topic is mostly out of the chat window: read it in the panel.
    // The row stays one button; the manual close action is its sibling inside
    // the wrap so the markup never nests interactive elements.
    const row = (t) => {
      const isCur = filter === t.name;
      const check = isCur ? `<span class="pt-row-check" aria-hidden="true">${icon("check")}</span>` : "";
      const tailBody = `${statusPill(t)}${check}`;
      const tail = tailBody ? `<span class="pt-row-tail">${tailBody}</span>` : "";
      // Reopen is only meaningful for a human-closed topic; a naturally
      // completed topic shows no action button at all.
      let act = "";
      if (t.state === "done" && t.manual_closed) {
        act = `<button type="button" class="pt-row-act" data-pt-reopen="${esc(t.name)}" title="${esc(tx("topic.reopen", "重新打开"))}" aria-label="${esc(tx("topic.reopenAria", "重新打开 {name}", { name: t.name }))}"><span class="ico" aria-hidden="true">${icon("undo-2")}</span></button>`;
      } else if (t.state !== "done") {
        act = `<button type="button" class="pt-row-act" data-pt-close="${esc(t.name)}" title="${esc(tx("topic.markDone", "标记已完成"))}" aria-label="${esc(tx("topic.markDoneAria", "标记已完成 {name}", { name: t.name }))}"><span class="ico" aria-hidden="true">${icon("circle-check")}</span></button>`;
      }
      const action = t.scheduled || t.state === "done" ? "data-pt-open" : "data-ptx-filter";
      const preview = t.scheduled ? "" : `<span class="pt-row-sub">${esc(summary(t.latestChatEntry || t.latestEntry))}</span>`;
      const cfg = `<button type="button" class="btn small pt-row-cfg" data-scope-sheet-open="topic:${esc(t.name)}" title="${esc(tx("topic.configAria", "配置话题 {name}", { name: t.name }))}" aria-label="${esc(tx("topic.configAria", "配置话题 {name}", { name: t.name }))}">${esc(tx("topic.config", "配置"))}</button>`;
      return `<div class="pt-row-wrap"><button type="button" class="pt-row${isCur ? " is-active" : ""}" ${action}="${esc(t.name)}">${dot(t)}<span class="pt-row-main"><span class="pt-row-title" title="${esc(t.name)}">${esc(t.name)}</span>${preview}</span>${tail}</button>${act}${cfg}</div>`;
    };
    const waitCount = act.filter((x) => x.state === "pending").length;
    const workCount = act.filter((x) => x.state === "doing").length;
    const tallyParts = [];
    if (waitCount) tallyParts.push(`<span class="wait">${waitCount} ${esc(tx("task.st.wait", "等你"))}</span>`);
    if (workCount) tallyParts.push(`<span>${workCount} ${esc(tx("task.st.work", "在做"))}</span>`);
    const activeTally = tallyParts.length ? `<span class="ptx-bar-tally">${tallyParts.join("")}</span>` : "";
    const sec = (label, list, tally = "") => list.length ? `<div class="ptx-bar-sec"><div class="ptx-bar-sh"><span>${esc(label)}</span><small>${list.length}</small>${tally}</div>${list.map(row).join("")}</div>` : "";
    const allTop = filter ? `<div class="pt-row-all"><button type="button" class="pt-row" data-ptx-filter=""><span class="pt-row-main"><span class="pt-row-title">${esc(tx("topic.allChats", "全部对话"))}</span><span class="pt-row-sub">${esc(tx("topic.allChatsSub", "显示主聊天里的全部消息与话题色卡"))}</span></span><span class="pt-cue">${esc(tx("topic.backToAll", "返回全量"))}</span></button></div>` : "";
    return `${allTop}${sec(tx("task.tabActive", "进行中"), act, activeTally)}${sec(tx("topic.scheduled", "周期任务"), scheduled)}${sec(STATE_LABEL.done, hist)}`;
  }
  function topicsTabHTML(topics, opts, esc) {
    const body = topicListHTML(topics, opts, esc);
    const manage = `<button type="button" class="tp-more" data-scope-manage-all>${esc(tx("scopes.manageAll", "管理全部项目与话题"))}</button>`;
    if (!body) {
      return `<div class="tp-empty">${esc(tx("topic.listEmpty", "还没有话题"))}<span>${esc(tx("topic.listEmptySub", "和 Duomu 聊起的事情会按话题整理在这里。"))}</span></div>${manage}`;
    }
    return `<div class="ptt">${body}</div>${manage}`;
  }
  function orderBarChips(list, filter) {
    if (!filter || list.length < 2) return list;
    const idx = list.findIndex((t) => t.name === filter);
    return idx > 0 ? [list[idx], ...list.slice(0, idx), ...list.slice(idx + 1)] : list;
  }
  function barHTML(topics, { filter = "", open = false, washes = true, shown = 0, formatTime = null, nowMs = null }, esc) {
    if (!topics.size) return "";
    const current = activeTopics(topics, filter);
    const doneOnly = !current.some((t) => t.state !== "done");
    const chips = orderBarChips(doneOnly ? doneTopics(topics) : current, filter);
    const chip = (t) => {
      const on = filter === t.name;
      const xMark = on ? `<span class="ptx-chip-x" aria-hidden="true">${icon("x")}</span>` : "";
      const aria = on ? tx("topic.chipClear", "{name}，再次点击返回全部", { name: t.name }) : t.name;
      return `<button type="button" class="ptx-chip${doneOnly ? " is-done" : ""}${on ? " on" : ""}" data-ptx-filter="${esc(t.name)}" ${tone(t)} aria-pressed="${on}" aria-label="${esc(aria)}"><span class="ptx-pill"><span class="pt-dot" aria-hidden="true"></span><span>${esc(t.name)}</span>${xMark}</span></button>`;
    };
    const t = filter && topics.get(filter);
    let noteClose = "";
    if (t) {
      if (t.state === "done" && t.manual_closed) {
        noteClose = `<button type="button" class="pt-link pt-close-link" data-pt-reopen="${esc(t.name)}"><span class="ico" aria-hidden="true">${icon("undo-2")}</span><span>${esc(tx("topic.reopen", "重新打开"))}</span></button>`;
      } else if (t.state !== "done") {
        noteClose = `<button type="button" class="pt-link pt-close-link" data-pt-close="${esc(t.name)}"><span class="ico" aria-hidden="true">${icon("circle-check")}</span><span>${esc(tx("topic.markDone", "标记已完成"))}</span></button>`;
      }
    }
    const noteCfg = t ? `<button type="button" class="pt-link" data-scope-sheet-open="topic:${esc(t.name)}">${esc(tx("topic.config", "配置"))}</button>` : "";
    const note = t ? `<div class="ptx-bar-note" ${tone(t)}><span class="ptx-bar-note-main">${dot(t)}<span class="ptx-bar-note-t">${esc(tx("topic.onlyViewing", "只看「{name}」· {n} 条", { name: t.name, n: shown }))}</span></span><span class="ptx-bar-note-acts"><button type="button" class="pt-link" data-pt-open="${esc(t.name)}">${esc(tx("topic.readInPanel", "在面板里读"))}</button>${noteCfg}${noteClose}</span></div>` : "";
    const panel = open ? `<div class="ptx-bar-panel" role="region" aria-label="${esc(tx("topic.allTopicsLabel", "全部话题"))}">${topicListHTML(topics, { filter, formatTime, nowMs }, esc)}</div>` : "";
    const eyeLbl = esc(washes ? tx("topic.hideWash", "隐藏话题底色") : tx("topic.showWash", "显示话题底色"));
    const moreAria = esc(tx("topic.allTopicsAria", "全部话题（共 {n} 个）", { n: topics.size }));
    return `${panel}${note}<div class="ptx-bar-row${doneOnly ? " done-only" : ""}${filter ? " has-filter" : ""}"><div class="ptx-chips">${chips.map(chip).join("")}</div><button type="button" class="ptx-eye${washes ? "" : " off"}" data-ptx-eye aria-pressed="${!washes}" title="${eyeLbl}" aria-label="${eyeLbl}"><span class="ptx-ico-pill">${icon(washes ? "droplet" : "droplet-off")}</span></button><button type="button" class="ptx-more" data-ptx-bar-toggle aria-expanded="${open}" aria-label="${moreAria}"><span class="ptx-ico-pill"><span>${esc(tx("topic.topicsCount", "话题 {n}", { n: topics.size }))}</span>${icon(open ? "chevron-down" : "chevron-up")}</span></button></div>`;
  }

  // A file in memory as read-only source lines, the given one marked.
  function sourceHTML(name, text, line, esc) {
    const extra = name === "okr.md" ? tx("topic.sourceNoteOkr", " · 完成超过 3 天的条目由 Dream 归档") : "";
    const note = esc(tx("topic.sourceNote", "memory/{name} · Duomu 维护，人可以直接改{extra}", { name, extra }));
    const lines = String(text || "").split(/\r?\n/).map((l, i) => `<span class="pt-src-l${i + 1 === line ? " on" : ""}" data-n="${i + 1}">${esc(l) || " "}</span>`).join("");
    return `<div class="pt-run-meta">${note}</div><pre class="pt-src">${lines}</pre>`;
  }
  // Topic reader header metadata and message rows (pure markup).
  function topicMetaHTML(t, n, okr, esc, topicRenames = null, topics = null) {
    const goal = okr?.objs?.flatMap((o) => o.items.map((it) => ({ o, it }))).find((x) => {
      if (!x.it.topic) return false;
      if (x.it.topic === t.name) return true;
      return !topics?.has?.(x.it.topic) && topicRenames?.[x.it.topic] === t.name;
    });
    const link = goal ? ` · <button type="button" class="pt-link" data-pt-okr="${goal.it.line}">${esc(goal.o.title.replace(/\s*·.*$/, ""))} · ${esc(goal.it.title)}</button>` : "";
    const status = t.scheduled && t.state === "done" ? "" : `${cue(t)} · `;
    const worker = t.worker ? `<span class="mono">${esc(t.worker)}</span> · ` : "";
    return `<div class="pt-run-meta">${status}${worker}${esc(tx("topic.countItems", "{n} 条", { n }))}${link}</div>`;
  }
  function topicEntriesHTML(entries, { esc, hhmm, quoteLine, talkHTML, pinIds, replyOpts, workerLinks, receiptHTML, allEntries, showDates }) {
    let html = "", prevId = "", day = "";
    const optList = allEntries || entries || [];
    for (const e of entries || []) {
      const at = showDates && validTime(e.at);
      if (at && at.toDateString() !== day) {
        day = at.toDateString();
        html += `<time class="pt-run-date" datetime="${esc(e.at)}">${esc(formatRunDate(!!globalThis.DuomuI18n?.isEn?.(), at))}</time>`;
      }
      if (e.role === "event") {
        const toneCls = { blocked: "blocked", done: "done", error: "failed" }[e.tone] || "unknown";
        const recovery = globalThis.duomuRouterRecovery;
        const switchAction = recovery?.hasSwitchRetryHint(e) ? recovery.switchRetryButton(esc) : "";
        const origin = globalThis.duomuReportSource?.originHTML(e.report_source, esc) ?? "";
        const body = switchAction
          ? `<div><span>${esc(e.text)}</span>${switchAction}${origin}</div>`
          : `<span${origin ? ' class="report-source-body"' : ""}>${esc(e.text)}${origin}</span>`;
        html += `<div class="event${origin ? " has-source" : ""}" data-id="${esc(e.id)}"><span class="dot ${toneCls}"></span><span class="when">${hhmm(e.at)}</span>${body}</div>`;
        prevId = e.id || "";
        continue;
      }
      const pid = e.re?.entry || "";
      const attr = pid ? `href="#" data-goto="${esc(pid)}"` : "";
      const quote = e.re && (!pid || pid !== prevId) ? quoteLine(e.re, attr) : "";
      const pinned = !!(pinIds && e.id && pinIds.has(e.id));
      const optIdx = optList.indexOf(e);
      const opts = replyOpts && e.role === "collie" && (e.options?.length || e.check) ? replyOpts(e, optIdx >= 0 ? optIdx : (entries || []).indexOf(e), "run") : "";
      const workers = workerLinks && e.role === "collie" ? workerLinks(e) : [];
      const receipt = receiptHTML && e.role === "user" ? receiptHTML(e) : "";
      const extra = {};
      if (pinned) extra.pinned = true;
      if (opts) extra.opts = opts;
      if (workers.length) extra.workers = workers;
      if (receipt) extra.receipt = receipt;
      html += talkHTML(e, { quote, selectable: true, ...extra });
      prevId = e.id || "";
    }
    return html || `<div class="tp-empty">${esc(tx("topic.noMessages", "这个话题还没有消息"))}</div>`;
  }

  window.duomuTopics = { COLORS, STATE_LABEL, colorOf, validColor, parseOKR, chatQuoteEntryIDs, effectiveTopics, buildTopics, activeTopics, doneTopics, newestEntryFirst, summary, dot, cue, goalsHTML, topicsTabHTML, barHTML, sourceHTML, topicMetaHTML, topicEntriesHTML };
})();
