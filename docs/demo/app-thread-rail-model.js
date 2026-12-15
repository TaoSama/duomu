/* Pure data shaping for conversation rails; the DOM adapters stay in app-*.js. */
duomuApp.register(function* (shared) {
  "use strict";
  yield { get threadRailModel() { return model; } };
  const clean = (value) => String(value || "").replace(/\s+/g, " ").trim();
  const PANEL_PAGE_SIZE = 30;

  function groupMain(items, looseLabel = "其他提问") {
    const byTopic = new Map(), loose = [];
    items.forEach((item, idx) => {
      const entry = { ...item, idx };
      if (!item.topic) { loose.push(entry); return; }
      if (!byTopic.has(item.topic)) byTopic.set(item.topic, {
        key: item.topic, topic: item.topic, label: item.topic,
        color: item.color || "var(--fg-3)", entries: [],
      });
      byTopic.get(item.topic).entries.push(entry);
    });
    const groups = [...byTopic.values()];
    if (loose.length) groups.push({ key: "__loose__", topic: "", label: looseLabel, color: "var(--fg-3)", entries: loose });
    return groups;
  }

  function queryIndex(response, isInternal) {
    const direct = Array.isArray(response?.queries);
    const source = direct ? response.queries
      : Array.isArray(response?.messages) ? response.messages.filter((m) => m?.kind === "user") : [];
    const seen = new Set(), out = [];
    for (const row of source) {
      const value = row?.at, rawAt = value == null || value === "" ? NaN : Number(value), validAt = Number.isFinite(rawAt) && rawAt >= 0;
      const at = validAt ? rawAt : null, text = clean(row?.text);
      if (!text || (!direct && typeof isInternal === "function" && isInternal(row))) continue;
      if ((direct && !validAt) || (validAt && seen.has(at))) continue;
      if (validAt) seen.add(at);
      out.push({ at, text });
    }
    return direct ? out.sort((a, b) => a.at - b.at) : out;
  }

  function sessionItems(indexed, mounted, before) {
    const cursor = Number(before), mountedQueries = new Set(mounted.map((item) => item.query).filter(Boolean));
    const earlier = Number.isFinite(cursor) && cursor > 0
      ? indexed.filter((q) => (q.at == null || q.at < cursor) && !mountedQueries.has(q)).map((q) => ({
        at: q.at, query: q, target: null, flash: null, preview: q.text, reply: "", earlier: true,
      })) : [];
    const mountedAt = new Set(mounted.map((item) => item.at == null ? null : Number(item.at)).filter((at) => at != null && Number.isFinite(at) && at >= 0));
    return [...earlier.filter((item) => !mountedAt.has(item.at)), ...mounted];
  }

  function panelPage(items, showAll = false) {
    const rows = [];
    const count = showAll ? items.length : Math.min(items.length, PANEL_PAGE_SIZE);
    for (let i = items.length - 1; i >= 0 && rows.length < count; i--) {
      rows.push({ ...items[i], idx: i, number: i + 1 });
    }
    return { rows, hidden: Math.max(0, items.length - rows.length) };
  }

  function visibleIndexes(items, viewport, atBottom = false) {
    const visible = new Set(), tops = items.map((item) => item.target?.getBoundingClientRect?.()?.top ?? null);
    for (let i = 0; i < items.length; i++) {
      if (tops[i] == null) continue;
      let bottom = viewport.threadBottom;
      for (let j = i + 1; j < items.length; j++) {
        if (tops[j] != null) { bottom = tops[j]; break; }
      }
      if (bottom > viewport.top + 8 && tops[i] < viewport.bottom - 8) visible.add(i);
    }
    if (atBottom) {
      for (let i = items.length - 1; i >= 0; i--) {
        if (items[i].target) { visible.add(i); break; }
      }
    }
    return visible;
  }

  const model = { clean, groupMain, queryIndex, sessionItems, panelPage, visibleIndexes };
});
