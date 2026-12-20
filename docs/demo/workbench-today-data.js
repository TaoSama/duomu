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

  function decisionItem(pending, entry) {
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
      source: terminal ? tx("wb.srcSessionConfirm", "Duomu · 会话确认") : task ? tx("wb.srcTaskConfirm", "Duomu · 任务确认") : tx("wb.srcPending", "Duomu · 待确认"),
      suggestion: pending.options?.length || entry?.ask?.choices?.length ? tx("wb.sugChoose", "需要你在原决策里选择") : tx("wb.sugReview", "需要你查看原决策"),
      tag: tx("wb.glancePending", "待你确认"),
      body: entry?.text?.trim() === title ? "" : entry?.text || "",
      quote,
      options: pending.options || entry?.ask?.choices || [],
      context,
      href: "#/d/" + encodeURIComponent(id),
    };
  }

  function agendaItems(snapshot, timers, now = new Date(), timeline = true) {
    const entries = new Map(snapshot.entries.filter((entry) => !entry.removed).map((entry) => [entry.id, entry]));
    const workers = new Map(snapshot.workers.filter((worker) => !worker.ended).map((worker) => [worker.name, worker]));
    const pending = new Map(snapshot.pending.map((item) => [item.id, decisionItem(item, entries.get(item.id))]));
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
          pending.set(entry.id, decisionItem(entry, entry));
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
        rows.push({ at: entry.at, title: titleLine(entry.text), source: refLabel || tx("wb.srcEvent", "Duomu · 事件"), kind: "alert", href: "#/collie?entry=" + encodeURIComponent(entry.id), suggestion: tx("wb.sugAlert", "从对话查看异常记录"), action: tx("wb.view", "查看") });
      }
    }
    for (const timer of timeline ? timers : []) {
      const base = { title: timer.title || titleLine(timer.text), href: "#/auto", attrs: ' data-wb-link="auto:timers"' };
      if (timer.last_run) rows.push({ ...base, at: timer.last_run, sourceKind: "timer_done", source: tx("wb.srcTimerDone", "定时 · 已触发"), kind: "done" });
      if (timer.enabled && !timer.paused && timer.next_run) {
        rows.push({ ...base, at: timer.next_run, kind: "event", sourceKind: "timer", source: tx("wb.srcTimer", "定时"),
          suggestion: tx("wb.sugTimer", "在定时页查看执行安排"), action: tx("wb.view", "查看") });
      }
    }
    let active = 0;
    for (const item of pending.values()) {
      const review = snapshot.triageReview?.[item.id];
      if (review?.state === "done" && Number.isFinite(review.at) && review.at > 0) {
        item.review = review;
        if (timeline) rows.push({ id: item.id, key: "decision:" + item.id, title: item.title, at: review.at, kind: "done", source: tx("wb.srcTriaged", "{source} · 已整理", { source: item.source }), href: itemPath(item.id) });
      } else if (review?.state === "snoozed" && Number.isFinite(review.at) && review.at > 0) {
        const later = review.at > now.getTime();
        if (later) item.review = review;
        else active++;
        if (timeline) rows.push({ ...item, at: review.at, kind: later ? "snoozed" : "need", tag: later ? tx("wb.tagSnoozed", "稍后") : item.tag,
          href: itemPath(item.id), actionHref: item.href, action: tx("common.open", "打开") });
      } else {
        active++;
        if (timeline) rows.push({ ...item, href: itemPath(item.id), actionHref: item.href, action: tx("common.open", "打开") });
      }
    }
    if (!timeline) return { ordered: [], pending, active };
    const ordered = rows.map((row) => ({ ...row, date: new Date(row.at) }))
      .filter((row) => row.title && Number.isFinite(row.date.getTime()))
      .sort((a, b) => a.date - b.date);
    return { ordered, pending, active };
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

  function outcomeItems(state, files, start, end) {
    const within = (at) => { const date = new Date(at); return date >= start && date < end; };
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
      const first = compact(lines[0], 140);
      const released = releaseTag(first);
      const concluded = /^(?:结论|验收结果|验证结果|排查结果)[：:]|^已查明/.test(first);
      const worker = report ? workers.get(entry.ref) : null;
      const lastReport = worker?.status === "done" && reports.get(entry.ref) === entry.id &&
        new Date(entry.at) >= new Date(worker.created_at);
      if (!released && !concluded && !lastReport) continue;
      const tag = released || (concluded ? tx("wb.tagConclusion", "结论") : tx("wb.tagReport", "任务回报"));
      const outcomeKind = released ? "release" : concluded ? "conclusion" : "report";
      items.push({ title: first, detail: compact(lines[1], 135), at: entry.at, outcomeKind, tag,
        icon: released ? "package" : concluded ? "list-checks" : "circle-check",
        href: "#/collie?entry=" + encodeURIComponent(entry.id) });
    }
    return items.filter((item) => item.title).sort((a, b) => new Date(b.at) - new Date(a.at));
  }

  window.duomuWorkbenchTodayData = { agendaItems, dayRows, outcomeItems, itemPath };
})();
// Example agenda and module summaries for the offline demo.
(() => {
  const fetchDemo = window.fetch.bind(window);
  const json = (data) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });

  window.fetch = (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname.endsWith("/api/wb/home-summaries") && url.searchParams.get("source") === "feed") {
      return Promise.resolve(json({ summaries: {
        books: { text: "阅读笔记 · " + new Date().toISOString().slice(0, 10) },
        ledger: { text: "共 12 条记录" },
      } }));
    }
    if (!url.pathname.endsWith("/api/wb/agenda")) return fetchDemo(input, init);

    const from = new Date(url.searchParams.get("from"));
    const at = (hour) => {
      const date = new Date(from);
      date.setHours(hour);
      return date.toISOString();
    };
    const history = url.searchParams.get("mode") === "history";
    const rows = history ? [
      { title: "验收浅色与深色主题", kind: "done", source: "任务 · 已结案", at: at(10), href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md" },
      { title: "核对订单列表回归结果", kind: "done", source: "Leader · 已完成", at: at(14), href: "#/collie" },
    ] : [
      { title: "复查订单分页回归结果", kind: "event", source: "定时", link: "auto:timers", at: at(9), href: "#/auto" },
      { title: "跟进构建缓存验证", kind: "event", source: "任务跟进", at: at(15), href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md" },
    ];
    return Promise.resolve(json({ rows }));
  };
})();
