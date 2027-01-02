// The knowledge map's side panel for the topics view: the whole map (topics,
// points, sources, kinds), a topic or subtopic, or one knowledge point with
// its reason, day and sources. Ported from Persona (github.com/nwverse/persona
// v0.17.0, MIT License, Copyright (c) 2026 nwverse; web/vendor/kb-map-LICENSE.txt):
// web/src/views/knowledge/KnowledgeMap.tsx (Panel and its parts).
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get kbTopicsPanel() { return panel; },
  };

  const { esc, ico } = shared;
  const tt = (k, zh, v) => shared.kbHelpers.tt(k, zh, v);
  const M = () => globalThis.duomuKBMapLayout;
  const LIST_MAX = 12;

  const pill = (text, warn, strong) => `<span class="kb-badge${warn ? " p1" : ""}${strong ? " kbm-strong" : ""}">${esc(text)}</span>`;
  const points = (n) => tt("kb.mapPoints", "{count} 条", { count: n });

  const pointDayFmt = new Map();
  let pointDayTz = "";
  /** A point's day (YYYY-MM-DD) as a short date: month and day this year, with the year otherwise. */
  function pointDay(day, now = new Date()) {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
    if (!m) return day;
    const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]));
    const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
    if (tz !== pointDayTz) { pointDayFmt.clear(); pointDayTz = tz; }
    const lang = globalThis.DuomuI18n?.locale?.() || "zh-CN";
    const sameYear = d.getFullYear() === now.getFullYear();
    const key = `${lang}|${sameYear ? 1 : 0}`;
    let fmt = pointDayFmt.get(key);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(lang, sameYear ? { month: "short", day: "numeric" } : { year: "numeric", month: "short", day: "numeric" });
      pointDayFmt.set(key, fmt);
    }
    return fmt.format(d);
  }

  const callout = (title, body) => `<div class="kbm-callout"><b>${esc(title)}</b>${esc(body)}</div>`;
  const openButton = (id) => `<div class="kbm-open"><button type="button" class="btn small" data-kb-map-source="${esc(id)}">${ico("external-link")}<span>${esc(tt("kb.openArchive", "在知识库中打开"))}</span></button></div>`;
  const row = (n, icon, meta, sub) => `<button type="button" class="kbm-row${sub ? " kbm-sub" : ""}" data-kbm-reveal="${esc(n.id)}">${ico(icon)}<span>${esc(n.title)}</span>${meta ? `<span class="cnt">${esc(meta)}</span>` : ""}</button>`;

  function kindCounts(list) {
    const by = new Map();
    for (const p of list) by.set(p.point.kind, (by.get(p.point.kind) || 0) + 1);
    const known = M().POINT_KINDS.filter((k) => by.get(k));
    const other = [...by].filter(([k]) => !M().POINT_KINDS.includes(k)).reduce((n, [, v]) => n + v, 0);
    const label = (k, c) => tt("kb.mapKindCount", "{kind} {count}", { kind: M().pointKindLabel(k), count: c });
    return `<div class="kbm-kinds">${known.map((k) => pill(label(k, by.get(k)), M().pointWarns(k))).join("")}${other ? pill(label("", other)) : ""}</div>`;
  }

  function rootPanel(root) {
    const all = M().pointsUnder(root);
    const sources = new Set(all.flatMap((p) => (p.point.sources || []).map((s) => `${s.kind}/${s.id}`)));
    let topics = 0;
    M().walk(root, (n) => { if (n.open) topics++; });
    const kpi = (v, l) => `<div class="kbm-kpi"><b>${v}</b><span>${esc(l)}</span></div>`;
    return `<h2>${esc(tt("kb.mapTopicsTitle", "按主题整理的知识"))}</h2>
      <div class="kbm-kpis">${kpi(topics, tt("kb.mapKpiTopics", "主题"))}${kpi(all.length, tt("kb.mapKpiPoints", "知识点"))}${kpi(sources.size, tt("kb.mapKpiSources", "来源"))}</div>
      ${callout(tt("kb.mapAboutTitle", "视图说明"), tt("kb.mapTopicsAbout", ""))}
      ${kindCounts(all)}
      ${root.kids.map((k) => row(k, "lightbulb", points(Number(k.meta) || 0))).join("")}`;
  }

  function topicPanel(node, crumbs) {
    const list = M().pointsUnder(node);
    return `<h2>${esc(node.title)}</h2>
      <div class="kbm-crumbs">${esc(crumbs.join(" › ") || tt("kb.mapTopic", "主题"))}</div>
      ${node.body ? `<div class="kbm-gap">${callout(tt("kb.mapTopicAbout", "主题简介"), node.body)}</div>` : ""}
      ${kindCounts(list)}
      ${node.open ? openButton(node.open) : ""}
      ${node.kids.filter((k) => k.isTopic).map((k) => row(k, "book-open", points(Number(k.meta) || 0), true)).join("")}
      <ul class="kbm-points">${node.kids.filter((k) => k.point).map((k) => `<li>
        <button type="button" data-kbm-reveal="${esc(k.id)}">${pill(M().pointKindLabel(k.point.kind), M().pointWarns(k.point.kind))}${esc(k.title)}</button>
        ${k.point.why ? `<div class="kbm-why">${esc(k.point.why)}</div>` : ""}</li>`).join("")}</ul>`;
  }

  function pointPanel(node, crumbs) {
    const p = node.point, sources = M().pointSources(p, node.links);
    return `<div class="kbm-tags">${pill(M().pointKindLabel(p.kind), M().pointWarns(p.kind), true)}${p.when ? pill(tt("kb.mapConfirmed", "{day} 确认", { day: pointDay(p.when) })) : ""}</div>
      <h2 class="kbm-point-h">${esc(p.text)}</h2>
      <div class="kbm-crumbs kbm-crumbs-point">${esc(crumbs.join(" › "))}</div>
      ${p.why ? callout(p.kind === "pitfall" ? tt("kb.mapCause", "原因") : tt("kb.mapReason", "理由"), p.why) : ""}
      ${sources.length ? `<section><div class="kbm-section-h">${esc(tt("kb.mapFrom", "来自"))}<span>${sources.length}</span></div>
        <div class="kbm-sources">${sources.map((s) => `<button type="button" data-kb-map-source="${esc(s.id)}">${s.portrait ? shared.kbTileHTML({ kind: s.kind, title: s.name, portrait: s.portrait }, "sm") : ico(s.kind === "chat" ? "message-square-text" : "file-text")}<span>${esc(s.name)}</span>${ico("chevron-right")}</button>`).join("")}</div></section>` : ""}`;
  }

  function panel(node, root, parents) {
    const crumbs = [];
    for (let p = parents.get(node.id); p && p.kind !== "root"; p = parents.get(p.id)) crumbs.unshift(p.title);
    if (node.kind === "root") return rootPanel(root);
    if (node.point) return pointPanel(node, crumbs);
    if (node.isTopic) return topicPanel(node, crumbs);
    return `<h2>${esc(node.title)}</h2><div class="kbm-crumbs">${esc(crumbs.join(" › "))}</div>
      ${node.kids.slice(0, LIST_MAX).map((k) => row(k, "chevron-right", k.meta)).join("")}`;
  }
});
