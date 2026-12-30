(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const titleLine = (raw, max) => window.duomuWorkbenchText.title(raw, max);
  const compact = (raw, max) => window.duomuWorkbenchText.line(raw, max);
  const itemPath = (id) => "#/wb/_/item/" + encodeURIComponent(id);
  const isDuomuActor = (s) => /^(?:collie|router|duomu)$/i.test(String(s || "").trim());
  const displayActor = (s, fb = "") => {
    const v = String(s || "").trim();
    return !v ? fb : isDuomuActor(v) ? "Duomu" : v;
  };

  const decisionAction = (item) => item.options.length ? tx("wb.briefGoSelect", "去选择") : tx("wb.view", "查看");

  // Handing an item to Duomu is a chat message naming its id, so every device
  // sees it from the shared history. The item itself stays open.
  const handoffPrefix = "请接手工作台事项「";
  const handoffText = (title, id, request) => `${handoffPrefix}${title}」（待确认 ${id}）。\n\n${request}`;
  function handoffs(entries) {
    const at = new Map();
    for (const entry of entries) {
      if (entry.role !== "user" || !entry.text?.startsWith(handoffPrefix)) continue;
      const id = /」（待确认 ([a-z0-9-]+)）。/.exec(entry.text)?.[1];
      if (id) at.set(id, entry.at);
    }
    return at;
  }

  function decisionItem(pending, entry, handedAt) {
    const id = pending.id;
    const terminal = !!entry?.ask;
    const task = displayActor(pending.task || entry?.ref);
    const rawTitle = titleLine(pending.summary || entry?.text);
    const title = rawTitle || tx("wb.waitConfirm", "等待确认");
    const canonicalTitle = rawTitle || "等待确认";
    const quote = entry?.re?.text ? { who: displayActor(entry.re.who), text: entry.re.text } : null;
    const context = task ? [{ label: tx("wb.taskLabel", "任务"), text: task }] : [];
    return {
      id, key: "decision:" + id, title, canonicalTitle, at: pending.at, kind: "need", pane: entry?.ask?.pane, isWorker: terminal,
      check: !!pending.check, requireChoice: !!pending.require_choice,
      snoozeHere: terminal || !!pending.require_choice, expiresAt: pending.expires_at, unsent: pending.unsent || "", handedAt,
      source: terminal ? tx("wb.srcSessionConfirm", "Duomu · 会话确认") : task ? tx("wb.srcTaskConfirm", "Duomu · 任务确认") : tx("wb.srcPending", "Duomu · 待确认"),
      tag: tx("wb.glancePending", "待你确认"),
      body: entry?.text?.trim() === title ? "" : entry?.text || "",
      quote,
      options: pending.options || entry?.ask?.choices || [],
      context,
      href: "#/d/" + encodeURIComponent(id),
    };
  }

  function arrayFingerprint(list, pick) {
    if (!Array.isArray(list) || !list.length) return "0";
    let out = String(list.length);
    for (let i = 0; i < list.length; i++) out += "\x1f" + pick(list[i]);
    return out;
  }

  function reviewFingerprint(reviewMap) {
    if (!reviewMap || typeof reviewMap !== "object") return "";
    const keys = Object.keys(reviewMap);
    if (!keys.length) return "";
    keys.sort();
    let out = "";
    for (let i = 0; i < keys.length; i++) {
      const k = keys[i], r = reviewMap[k];
      out += k + ":" + (r?.state || "") + ":" + (r?.at || 0) + (r?.due ? ":due" : "") + ":" + (r?.here?.at || 0) + "\x1f";
    }
    return out;
  }

  function textTag(s) {
    if (typeof s !== "string" || !s) return "0";
    let h = 2166136261;
    for (let i = 0; i < s.length; i++) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return s.length + ":" + (h >>> 0).toString(36);
  }
  const listHash = (arr) => (Array.isArray(arr) && arr.length ? arrayFingerprint(arr, textTag) : "0");
  const pendingSigOf = (list) => arrayFingerprint(list, (p) => `${p?.id || ""}|${p?.at || ""}|${p?.task || ""}|${textTag(p?.summary)}|${listHash(p?.options)}|${p?.unsent || ""}|${p?.require_choice ? 1 : 0}|${p?.expires_at || ""}`);
  const entriesSigOf = (list) => arrayFingerprint(list, (e) => `${e?.id || ""}|${e?.removed ? 1 : 0}|${e?.role || ""}|${e?.tone || ""}|${e?.ref || ""}|${e?.at || ""}|${e?.ask?.pane || ""}|${e?.ask?.done?.at || ""}|${listHash(e?.ask?.choices)}|${e?.re?.entry || ""}|${textTag(e?.re?.who)}|${textTag(e?.re?.text)}|${listHash(e?.options)}|${e?.check ? 1 : 0}|${textTag(e?.text)}`);
  const workersSigOf = (list) => arrayFingerprint(list, (w) => `${w?.name || ""}|${w?.ended ? 1 : 0}|${w?.status || ""}|${w?.created_at || ""}`);
  const timersSigOf = (list) => arrayFingerprint(list, (t) => `${t?.id || ""}|${t?.enabled ? 1 : 0}|${t?.paused ? 1 : 0}|${t?.last_run || ""}|${t?.next_run || ""}|${t?.title || ""}|${textTag(t?.text)}`);
  const filesSigOf = (list) => arrayFingerprint(list, (f) => `${f?.name || ""}|${f?.closed_at || ""}|${f?.mod || ""}|${textTag(f?.detail)}|${textTag(f?.text)}`);

  let agendaCache = null;

  function agendaItems(snapshot, timers, now = new Date(), timeline = true) {
    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    const nowMs = now instanceof Date ? now.getTime() : Number(now);
    const sig = [
      lang,
      timeline ? "1" : "0",
      pendingSigOf(snapshot.pending),
      entriesSigOf(snapshot.entries),
      workersSigOf(snapshot.workers),
      timeline ? timersSigOf(timers) : "",
      reviewFingerprint(snapshot.triageReview),
    ].join("\x1e");
    if (
      agendaCache &&
      agendaCache.sig === sig &&
      nowMs >= agendaCache.minValidNowMs &&
      (agendaCache.nextSnoozeAt === 0 || nowMs < agendaCache.nextSnoozeAt)
    ) {
      return agendaCache.result;
    }

    const entries = new Map(snapshot.entries.filter((entry) => !entry.removed).map((entry) => [entry.id, entry]));
    const workers = new Map(snapshot.workers.filter((worker) => !worker.ended).map((worker) => [worker.name, worker]));
    const handed = handoffs(entries.values());
    const pending = new Map(snapshot.pending.map((item) => [item.id, decisionItem(item, entries.get(item.id), handed.get(item.id))]));
    const terminalPanes = new Set();
    const handled = new Set();
    const rows = [];
    for (const entry of [...entries.values()].reverse()) {
      if (entry.ask) {
        const current = !terminalPanes.has(entry.ask.pane);
        terminalPanes.add(entry.ask.pane);
        if (entry.ask.done?.at) {
          if (timeline) rows.push({
            key: "decision:" + entry.id, at: entry.ask.done.at, title: titleLine(entry.text), source: tx("wb.srcSessionDone", "会话确认"), kind: "done",
            href: "#/d/" + encodeURIComponent(entry.id),
          });
        } else if (current && workers.get(entry.ref)?.status === "blocked" && !pending.has(entry.id)) {
          pending.set(entry.id, decisionItem(entry, entry, handed.get(entry.id)));
        }
      } else if (!timeline) {
        continue;
      } else if (entry.role === "user" && entry.re?.entry && !pending.has(entry.re.entry)) {
        const original = entries.get(entry.re.entry);
        if ((original?.options?.length || original?.check) && !handled.has(original.id)) {
          handled.add(original.id);
          rows.push({
            key: "decision:" + original.id, at: entry.at, title: titleLine(original.text), source: tx("wb.srcReplied", "Duomu · 已回复"), kind: "done",
            href: "#/d/" + encodeURIComponent(original.id),
          });
        }
      } else if (entry.role === "event" && entry.tone === "error") {
        const refLabel = isDuomuActor(entry.ref) ? "" : compact(entry.ref, 28);
        rows.push({ key: "alert:" + entry.id, at: entry.at, title: titleLine(entry.text), source: refLabel || tx("wb.srcEvent", "Duomu · 事件"), kind: "alert", href: duomuMainRoute.entry(entry.id), action: tx("wb.view", "查看") });
      }
    }
    for (const timer of timeline ? timers : []) {
      const base = { title: timer.title || titleLine(timer.text), href: "#/auto", attrs: ' data-wb-link="auto:timers"' };
      if (timer.last_run) rows.push({ ...base, key: timer.id ? "timer-done:" + timer.id + ":" + timer.last_run : undefined, at: timer.last_run, sourceKind: "timer_done", source: tx("wb.srcTimerDone", "定时 · 已触发"), kind: "done" });
      if (timer.enabled && !timer.paused && timer.next_run) {
        rows.push({ ...base, key: timer.id ? "timer:" + timer.id + ":" + timer.next_run : undefined, at: timer.next_run, kind: "event", sourceKind: "timer", source: tx("wb.srcTimer", "定时"),
          action: tx("wb.view", "查看") });
      }
    }
    let active = 0;
    let nextSnoozeAt = 0;
    let maxExpiredSnoozeAt = -Infinity;
    for (const item of pending.values()) {
      const review = window.duomuWorkbenchSnooze.markOf(snapshot.triageReview, item.id, item.snoozeHere);
      if (review?.state === "snoozed" && Number.isFinite(review.at) && review.at > 0) {
        const later = window.duomuWorkbenchSnooze.isLater(review, nowMs);
        if (later) {
          item.review = review;
          if (!nextSnoozeAt || review.at < nextSnoozeAt) nextSnoozeAt = review.at;
        } else {
          active++;
          if (!review.due && review.at > maxExpiredSnoozeAt) maxExpiredSnoozeAt = review.at;
        }
        if (timeline) rows.push({ ...item, at: review.at, kind: later ? "snoozed" : "need", tag: later ? tx("wb.tagSnoozed", "稍后") : item.tag,
          href: itemPath(item.id), actionHref: item.href, action: decisionAction(item) });
      } else {
        active++;
        if (timeline) rows.push({ ...item, href: itemPath(item.id), actionHref: item.href, action: decisionAction(item) });
      }
    }
    const result = !timeline
      ? { ordered: [], pending, active, sig }
      : {
          ordered: rows.map((row) => ({ ...row, date: new Date(row.at) }))
            .filter((row) => row.title && Number.isFinite(row.date.getTime()))
            .sort((a, b) => a.date - b.date),
          pending,
          active,
          sig,
        };
    agendaCache = { sig, nextSnoozeAt, minValidNowMs: maxExpiredSnoozeAt, result };
    return result;
  }

  function dayRows(ordered, extra, start, end, isPlan) {
    const includes = (row) => row.date >= start && row.date < end;
    const added = (extra || []).map((row) => ({
      ...row, title: titleLine(row.title), date: new Date(row.at),
      attrs: row.link === "auto:timers" ? ' data-wb-link="auto:timers"' : "",
    })).filter((row) => row.title && includes(row));
    const keys = new Set(added.map((row) => row.key).filter(Boolean));
    const local = ordered.filter((row) => includes(row) && !keys.has(row.key) &&
      !(isPlan && extra && row.kind === "event" && (row.sourceKind === "timer" || row.source === "定时")));
    return [...local, ...added].sort((a, b) => a.date - b.date);
  }

  function releaseTag(text) {
    const firstClause = text.split(/[，,。；;！]/, 1)[0];
    if (/测试环境|开发环境|预发|灰度|试运行|\bstaging\b/i.test(firstClause)) return "";
    const action = (/^(?:版本\s*)?v?\d+\.\d+[\w.-]*\s*已(?:正式)?(上线|发布|发版|部署)/.exec(firstClause)
      || /^已(?:正式)?(上线|发布|发版|部署)\s*(?:版本\s*)?v?\d+\.\d+/.exec(firstClause))?.[1];
    if (action === "上线" || (action === "部署" && /生产/.test(firstClause))) return tx("wb.tagLive", "已上线");
    return action === "发布" || action === "发版" ? tx("wb.tagReleased", "已发布") : "";
  }

  // The hub cuts long messages with "…": keep the sentences that are whole.
  const wholeSentences = (line) => {
    const text = String(line ?? "").trim();
    return /…$/.test(text) ? /^.*[。；！？]|^.*[.;!?](?=\s)/.exec(text)?.[0] || "" : text;
  };

  let outcomeCache = null;

  function outcomeItems(state, files, start, end) {
    const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
    const startMs = start.getTime(), endMs = end.getTime();
    const sig = [
      lang, startMs, endMs,
      filesSigOf(files),
      pendingSigOf(state.pending),
      workersSigOf(state.workers),
      entriesSigOf(state.entries),
    ].join("\x1e");
    if (outcomeCache && outcomeCache.sig === sig) return outcomeCache.result;
    const within = (at) => { const ms = Date.parse(at); return ms >= startMs && ms < endMs; };
    const items = files.filter((file) => within(file.closed_at || file.mod)).map((file) => {
      const lines = String(file.text ?? "").split("\n").map((line) => line.trim()).filter(Boolean);
      const heading = lines.find((line) => /^#\s/.test(line));
      const task = file.name.split("/").at(-1).replace(/\.md$/, "");
      return { title: compact(heading || task, 72), detail: compact(file.detail || (lines.at(-1) === heading ? "" : lines.at(-1)), 135),
        at: file.closed_at || file.mod, outcomeKind: "closed", tag: tx("wb.tagClosed", "已结案"), icon: "circle-check", href: "#/auto/memory?file=" + encodeURIComponent(file.name) };
    });
    const pending = new Set(state.pending.map((item) => item.id));
    const workers = new Map(state.workers.map((worker) => [worker.name, worker]));
    const isReport = (entry) => entry.role === "event" && entry.tone === "done" && entry.ref &&
      String(entry.text ?? "").startsWith(entry.ref + " 回报：");
    const reports = new Map(state.entries.filter((entry) => !entry.removed && isReport(entry)).map((entry) => [entry.ref, entry.id]));
    for (const entry of state.entries) {
      if (entry.removed || !within(entry.at) || pending.has(entry.id)) continue;
      const report = isReport(entry);
      if (!report && entry.role !== "collie") continue;
      const text = String(entry.text ?? "");
      const lines = (report ? text.slice(entry.ref.length + " 回报：".length) : text).split("\n").filter((line) => line.trim());
      // "结论：" alone on its line introduces the conclusion below it.
      if (lines.length > 1 && /^[^，。]{0,8}(?:结论|结果)[：:]$/.test(compact(lines[0]))) lines.splice(0, 2, compact(lines[0]) + compact(lines[1]));
      const first = compact(lines[0], 140);
      const released = releaseTag(first);
      const concluded = /^(?:结论|验收结果|验证结果|排查结果)[：:]|^已查明/.test(first);
      const worker = report ? workers.get(entry.ref) : null;
      const lastReport = worker?.status === "done" && reports.get(entry.ref) === entry.id &&
        new Date(entry.at) >= new Date(worker.created_at);
      if (!released && !concluded && !lastReport) continue;
      const tag = released || (concluded ? tx("wb.tagConclusion", "结论") : tx("wb.tagReport", "任务回报"));
      const outcomeKind = released ? "release" : concluded ? "conclusion" : "report";
      items.push({ title: first, detail: compact(wholeSentences(lines[1]), 135), at: entry.at, outcomeKind, tag,
        icon: released ? "package" : concluded ? "list-checks" : "circle-check",
        href: duomuMainRoute.entry(entry.id) });
    }
    const result = items.filter((item) => item.title).sort((a, b) => new Date(b.at) - new Date(a.at));
    outcomeCache = { sig, result };
    return result;
  }

  window.duomuWorkbenchTodayData = { agendaItems, dayRows, outcomeItems, itemPath, handoffText };
})();
// Example agenda, module summaries, and daily brief fixtures for the offline demo.
(() => {
  const fetchDemo = window.fetch.bind(window);
  const json = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });

  const pad2 = (n) => String(n).padStart(2, "0");
  const localDateKey = (d) => `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;

  const dismissedKinds = new Set();
  let refreshedTodayAt = null;
  let demoDaySummaryRev = 1;
  const initBriefModelParam = () => new URLSearchParams(location.search).get("wbBriefModel") || "";
  const isOldHubDemo = () => new URLSearchParams(location.search).get("wbOldHub") === "1";
  let demoBriefModel = (() => {
    const mode = initBriefModelParam();
    if (mode === "selected") return { provider_id: "sm_demo_fast", model: "GPT-6 Luna" };
    if (mode === "invalid") return { provider_id: "sm_removed", model: "old-lite-v1" };
    if (mode === "invalid_model") return { provider_id: "sm_demo_fast", model: "removed-model" };
    return { provider_id: "", model: "" };
  })();
  let demoBriefModelTouched = false;

  function demoBriefPayload(dateStr, lang) {
    const isEn = lang === "en";
    const now = new Date();
    const todayKey = localDateKey(now);
    const isToday = dateStr === todayKey;
    const finalizedDate = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 4, 0, 0);
    const defaultTodayAt = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 14, 15, 0);

    const todaySummary = isEn ? {
      lang: "en",
      at: (refreshedTodayAt || defaultTodayAt).toISOString(),
      text: "Wrapped up light and dark theme verification this morning; afternoon focus is on order pagination checks and build cache follow-up.",
      points: [
        { kind: "done", title: "Light and dark theme verification", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "passed visual regression." },
        { kind: "doing", title: "Order pagination regression", href: "#/collie?entry=e9001", text: "rechecking cursor boundaries." },
        { kind: "decide", title: "Confirm release rollout window", href: "#/d/e109", text: "" },
      ],
    } : {
      lang: "zh",
      at: (refreshedTodayAt || defaultTodayAt).toISOString(),
      text: "上午完成了浅色与深色主题验收，下午重心在订单分页回归复查与构建缓存验证。",
      points: [
        { kind: "done", title: "浅色与深色主题验收", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "已通过视觉回归。" },
        { kind: "doing", title: "订单分页回归复查", href: "#/collie?entry=e9001", text: "正在核对游标边界。" },
        { kind: "decide", title: "确认今晚发布放量窗口", href: "#/d/e109", text: "" },
      ],
    };

    const yestSummary = isEn ? {
      lang: "en",
      at: finalizedDate.toISOString(),
      text: "Finished theme polish and order list regression review; all recorded tasks closed.",
      points: [
        { kind: "done", title: "Light and dark theme fix", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "merged and verified." },
        { kind: "done", title: "Order list regression review", href: "#/collie?entry=e9003", text: "confirmed clean across viewports." },
        { kind: "done", title: "Build cache baseline check", href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md", text: "archived summary notes." },
      ],
    } : {
      lang: "zh",
      at: finalizedDate.toISOString(),
      text: "昨天完成主题细节打磨与订单列表回归复查，当日事项已全部闭环。",
      points: [
        { kind: "done", title: "浅色与深色主题修复", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "已合入并验收通过。" },
        { kind: "done", title: "订单列表回归复查", href: "#/collie?entry=e9003", text: "多端检查无异常。" },
        { kind: "done", title: "构建缓存基线核对", href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md", text: "已归档记录。" },
      ],
    };

    if (!isToday) {
      return {
        date: dateStr,
        state: "final",
        summary: yestSummary,
        finalized_at: finalizedDate.toISOString(),
        notice: null,
        can_refresh: false,
      };
    }

    const demoState = new URLSearchParams(location.search).get("wbBriefState") || "";
    if (demoState === "none") {
      return { date: dateStr, state: "none", summary: null, finalized_at: null, notice: null, can_refresh: true };
    }
    if (demoState === "writing") {
      return { date: dateStr, state: "writing", summary: null, finalized_at: null, notice: null, can_refresh: true };
    }
    if (demoState === "quiet") {
      return { date: dateStr, state: "quiet", summary: null, finalized_at: finalizedDate.toISOString(), notice: null, can_refresh: false };
    }
    if (demoState === "no_model" && !(demoBriefModel.provider_id && demoBriefModel.model)) {
      const notice = dismissedKinds.has("unconfigured") ? null : {
        kind: "unconfigured",
        code: "no_model",
        text: isEn ? "Choose a small model for auto briefs" : "选好小模型后，可自动写简报",
        href: "#/wb/_/settings#wb-brief-model-card",
      };
      return { date: dateStr, state: "unconfigured", summary: null, finalized_at: null, notice, can_refresh: false };
    }
    if (demoState === "unconfigured" && !demoBriefModelTouched) {
      const notice = dismissedKinds.has("unconfigured") ? null : {
        kind: "unconfigured",
        code: "off",
        text: isEn ? "Set up Small Model for auto briefs" : "配置小模型后，可自动写简报",
        href: "#/auto/hooks/ext/small-model",
      };
      return { date: dateStr, state: "unconfigured", summary: null, finalized_at: null, notice, can_refresh: false };
    }
    if (demoState === "failed") {
      const notice = dismissedKinds.has("failed") ? null : {
        kind: "failed",
        code: "balance",
        text: isEn ? "Small Model quota reached" : "小模型额度已用完",
        href: "#/auto/hooks/ext/small-model",
      };
      return { date: dateStr, state: "failed", summary: todaySummary, finalized_at: null, notice, can_refresh: true };
    }

    return {
      date: dateStr,
      state: "ready",
      summary: todaySummary,
      finalized_at: null,
      notice: null,
      can_refresh: true,
    };
  }

  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname === "/api/super" && (!init?.method || init.method === "GET")) {
      const res = await fetchDemo(input, init);
      if (isOldHubDemo() || !res.ok) return res;
      try {
        const data = await res.json();
        return json({ ...data, day_summary_rev: demoDaySummaryRev }, res.status);
      } catch {
        return res;
      }
    }
    if (url.pathname.endsWith("/api/wb/home-summaries") && url.searchParams.get("source") === "feed") {
      const isEn = !!window.DuomuI18n?.isEn?.();
      return json({ summaries: {
        books: { text: isEn ? "5 notes · 2 archived this week" : "5 条便签 · 近 7 天新增" },
        ledger: { text: isEn ? "12 entries · 2 renewals due" : "共 12 条记录 · 2 项近期续费" },
      } });
    }
    if (isOldHubDemo() && url.pathname.startsWith("/api/wb/day-summary")) {
      return json({ error: "not found" }, 404);
    }
    if (url.pathname.endsWith("/api/wb/day-summary/model")) {
      const mode = initBriefModelParam();
      const demoProviders = mode === "single"
        ? [{ id: "sm_demo_fast", name: "轻量网关（演示）", models: ["GPT-6 Luna"] }]
        : (mode === "off" || mode === "no_key")
          ? []
          : [
              { id: "sm_demo_fast", name: "轻量网关（演示）", models: ["GPT-6 Luna", "DeepSeek V4.1 Flash", "豆包 2.1 lite"] },
              { id: "sm_demo_alt", name: "备用推理网关（演示）", models: ["DeepSeek V4.1 Flash", "豆包 2.1 lite"] },
            ];
      const buildModelPayload = () => {
        if (mode === "off" || mode === "no_key") {
          return { provider_id: "", model: "", state: "unset", code: mode, providers: [] };
        }
        const { provider_id, model } = demoBriefModel;
        if (!provider_id && !model) {
          return { provider_id: "", model: "", state: "unset", code: "no_model", providers: demoProviders };
        }
        const prov = demoProviders.find((p) => p.id === provider_id);
        const valid = Boolean(prov && prov.models.includes(model));
        return {
          provider_id,
          model,
          state: valid ? "ready" : "unavailable",
          code: valid ? "" : "no_model",
          providers: demoProviders,
        };
      };
      if (init?.method === "POST") {
        let body = {};
        try { body = JSON.parse(init?.body || "{}"); } catch {}
        const pid = String(body.provider_id || "").trim();
        const model = String(body.model || "").trim();
        if ((pid && !model) || (!pid && model)) {
          return json({ error: "提供方和模型需同时选择或同时清空" }, 400);
        }
        if (pid && model) {
          const prov = demoProviders.find((p) => p.id === pid);
          if (!prov || !prov.models.includes(model)) {
            return json({ error: "所选提供方或模型不在可用列表中" }, 400);
          }
        }
        demoBriefModel = { provider_id: pid, model };
        demoBriefModelTouched = Boolean(pid && model);
        demoDaySummaryRev++;
        return json(buildModelPayload());
      }
      return json(buildModelPayload());
    }
    if (url.pathname.endsWith("/api/wb/day-summary")) {
      const dateStr = url.searchParams.get("date") || localDateKey(new Date());
      const lang = url.searchParams.get("lang") || (window.DuomuI18n?.isEn?.() ? "en" : "zh");
      return json(demoBriefPayload(dateStr, lang));
    }
    if (url.pathname.endsWith("/api/wb/day-summary/refresh")) {
      let body = {};
      try { body = JSON.parse(init?.body || "{}"); } catch {}
      const dateStr = body.date || localDateKey(new Date());
      const lang = body.lang || (window.DuomuI18n?.isEn?.() ? "en" : "zh");
      refreshedTodayAt = new Date();
      return json(demoBriefPayload(dateStr, lang));
    }
    if (url.pathname.endsWith("/api/wb/day-summary/dismiss")) {
      let body = {};
      try { body = JSON.parse(init?.body || "{}"); } catch {}
      if (body.kind) dismissedKinds.add(body.kind);
      const dateStr = body.date || localDateKey(new Date());
      const lang = body.lang || (window.DuomuI18n?.isEn?.() ? "en" : "zh");
      return json(demoBriefPayload(dateStr, lang));
    }
    if (!url.pathname.endsWith("/api/wb/agenda")) return fetchDemo(input, init);

    const from = new Date(url.searchParams.get("from"));
    const at = (hour) => {
      const date = new Date(from);
      date.setHours(hour);
      return date.toISOString();
    };
    const isEn = !!window.DuomuI18n?.isEn?.();
    const history = url.searchParams.get("mode") === "history";
    const rows = history ? [
      { title: isEn ? "Verify light and dark themes" : "验收浅色与深色主题", kind: "done", source: isEn ? "Task · Done" : "任务 · 已结案", at: at(10), href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md" },
      { title: isEn ? "Review order list regression" : "核对订单列表回归结果", kind: "done", source: isEn ? "Leader · Done" : "Leader · 已完成", at: at(14), href: "#/duomu" },
    ] : [
      { title: isEn ? "Recheck order pagination regression" : "复查订单分页回归结果", kind: "event", source: isEn ? "Timer" : "定时", sourceKind: "timer", link: "auto:timers", at: at(9), href: "#/auto" },
      { title: isEn ? "Follow up on build cache check" : "跟进构建缓存验证", kind: "event", source: isEn ? "Task follow-up" : "任务跟进", sourceKind: "followup", at: at(15), href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md" },
    ];
    return json({ rows });
  };
})();
