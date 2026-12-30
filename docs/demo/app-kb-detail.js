duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get renderKBDetail() { return renderKBDetail; },
    get clearKBDetail() { return clearKBDetail; },
    get openKBTrash() { return openTrash; },
    get kbAskDuomu() { return askDuomu; },
  };

  const { esc, ico } = shared;
  const h = () => shared.kbHelpers;
  let delegated = false;
  let detailSeq = 0;
  const titleCache = new Map();

  function clearKBDetail() {
    detailSeq++;
    titleCache.clear();
  }

  function emptyOn404(fallback) {
    return (err) => {
      if (err.status === 404) return fallback;
      throw err;
    };
  }

  async function loadDetail(id, seq) {
    const detail = h().state.detail;
    const cached = detail.get(id);
    if (cached && !cached.partial) return cached;
    const [data, summaryRes] = await Promise.all([
      h().api.detail(id),
      h().api.summary(id).catch(emptyOn404({ summary: "" })),
    ]);
    const entry = data.entry || {};
    let timeline = [];
    if (entry.kind === "project") {
      const tl = await h().api.timeline(id).catch(emptyOn404({ entries: [] }));
      timeline = (tl?.entries || []).map((row) => ({ ...row, portrait: tl?.portraits?.[row.source_id] }));
    }
    const bundle = {
      entry: { ...entry, portrait: data.portraits?.[entry.object_id] },
      meta: data.meta || {},
      item: data.item || null,
      documentSource: data.document_source || null,
      topic: data.topic || null,
      timeline,
      provenance: withSendTimes(data.provenance),
      links: (data.links || []).map((link) => ({ ...link, portrait: data.portraits?.[link.target_id] })),
      summary: summaryRes.summary || "",
      notes: data.notes || "",
      partial: Boolean(data.partial),
      _tlExpanded: Boolean(cached?._tlExpanded),
      _peopleExpanded: Boolean(cached?._peopleExpanded),
    };
    if (seq === detailSeq && detail === h().state.detail) {
      detail.set(id, bundle);
      titleCache.set(id, bundle.entry.title || id);
    }
    return bundle;
  }

  async function resolveTitle(id) {
    if (titleCache.has(id)) return titleCache.get(id);
    const local = h().state.entries.find((e) => e.object_id === id);
    if (local) { titleCache.set(id, local.title || id); return local.title || id; }
    const detail = h().state.detail;
    try {
      const data = await h().api.detail(id);
      const title = data.entry?.title || id;
      if (detail === h().state.detail) titleCache.set(id, title);
      return title;
    } catch {
      return id;
    }
  }

  // Go writes an unknown send time as year 1; such a line has no time to show.
  function withSendTimes(provenance) {
    for (const p of provenance || []) {
      if (p.msg && !(Date.parse(p.msg.at) > 0)) delete p.msg.at;
    }
    return provenance || [];
  }

  // A provenance row names an inbox conversation; draw it with the inbox's own
  // avatar, name and link. Without a stored conversation only the channel is
  // known, and the row stays unlinked instead of guessing a target.
  function sourceConv(p) {
    if (p.conv) return p.conv.kind ? p.conv : { ...p.conv, kind: "group" };
    const ext = p.source?.startsWith("ext:") ? p.source.slice(4) : "";
    return ext ? { ext, kind: "group" } : null;
  }

  function sourcePreview(c, m) {
    if (!m) return "";
    const text = c?.ext === "larkx" ? duomuInboxLarkRender.summary(m) : shared.normMsg(m.text);
    const sender = m.mine ? h().tt("inbox.you", "你") : m.sender_name || "";
    return text && sender ? sender + "：" + text : text;
  }

  // A workbench snapshot points back to its module with the workbench's own
  // icon, title and link; a module since removed keeps a readable label.
  function moduleRowHTML(p, q) {
    const m = p.module;
    const name = m?.title || h().sourceLabel(p.source);
    const href = m ? duomuWorkbench.moduleHref(m) : "";
    const tag = href ? "a" : "div";
    return `<${tag} class="kb-src-row"${href ? ` href="${esc(href)}"` : ""}>
      <span class="inbox-ava wb-ico wb-module-icon">${m ? duomuWorkbench.moduleIcon(m, esc) : ico("layout-dashboard")}</span>
      <div class="kb-src-body"><div class="kb-src-head"><span class="kb-src-name">${h().highlight(name, q)}</span></div>
        ${m ? `<div class="kb-src-ref">${esc(h().sourceLabel(p.source))}</div>` : ""}</div>
    </${tag}>`;
  }

  function sourceRowHTML(p, q, badge = "") {
    if (p.source?.startsWith("wb:")) return moduleRowHTML(p, q);
    const c = sourceConv(p);
    const channel = h().sourceLabel(p.source);
    const m = p.msg;
    const name = c?.name || c?.chat || channel || "—";
    const preview = sourcePreview(c, m);
    const href = (!badge && p.href) || (c?.id?.startsWith(c.ext + ":") ? shared.inboxPendingHref(c) : "");
    const tag = href ? "a" : "div";
    return `<${tag} class="kb-src-row"${href ? ` href="${esc(href)}"` : ""}>
      ${c ? duomuExt.avatar(c, channel) : ico("link")}
      <div class="kb-src-body">
        <div class="kb-src-head"><span class="kb-src-name">${h().highlight(name, q)}</span>
          ${badge ? `<span class="kb-badge">${esc(badge)}</span>` : ""}
          ${m?.at ? `<time class="inbox-time" title="${esc(shared.fullTime(m.at))}">${esc(duomuExt.shortTime(m.at))}</time>` : ""}</div>
        ${preview ? `<div class="kb-src-ref">${h().highlight(preview, q)}</div>` : ""}
      </div>
    </${tag}>`;
  }

  function sourcesCardHTML(sources, q) {
    const groups = [];
    const byKey = new Map();
    for (const p of sources) {
      const convKey = p.conv?.id || p.ref || "";
      const key = `${p.source || ""}\0${convKey}`;
      if (byKey.has(key)) {
        byKey.get(key).items.push(p);
      } else {
        const g = { key, items: [p] };
        byKey.set(key, g);
        groups.push(g);
      }
    }
    return groups.map((g) => {
      if (g.items.length === 1) {
        const row = sourceRowHTML(g.items[0], q);
        if (!g.items[0].msg) return row;
        return `<div class="kb-src-group">${row}${sourceMessagesHTML(g.items, h().tt("kb.archivedMaterial", "原始档案摘录"))}</div>`;
      }
      const latest = g.items[g.items.length - 1];
      if (latest.source?.startsWith("wb:")) return g.items.map((p) => moduleRowHTML(p, q)).join("");
      if (!g.items.some((item) => sourcePreview(sourceConv(item), item.msg))) {
        const best = g.items.find((item) => item.conv?.id && !item.conv.id.startsWith("ext-")) || g.items[0];
        return sourceRowHTML(best, q);
      }
      const countLabel = h().tt("kb.sourceMsgsCount", "{n} 条消息", { n: g.items.length });
      return `<div class="kb-src-group">${sourceRowHTML(latest, q, countLabel)}${sourceMessagesHTML(g.items, countLabel)}</div>`;
    }).join("");
  }

  function sourceMessagesHTML(sources, label) {
    const messages = materialMessagesHTML(sources);
    return messages ? `<details class="kb-src-more">
      <summary>${esc(label)}${ico("chevron-right", "chev")}</summary>
      ${messages}
    </details>` : "";
  }

  // The archived lines as the inbox thread draws them, conversation by
  // conversation in archive order.
  function materialMessagesHTML(sources) {
    const groups = [];
    for (const p of sources) {
      const c = p.msg && sourceConv(p);
      if (!c) continue;
      const last = groups.at(-1);
      const msg = { ...p.msg, readerLinks: p.reader_links };
      if (last?.ref === p.ref) last.msgs.push(msg);
      else groups.push({ ref: p.ref, c, msgs: [msg] });
    }
    if (!groups.length) return "";
    return `<ul class="conv-msgs kb-material-msgs">${groups.map((g) => duomuExt.archivedMessagesHTML(g.c, g.msgs)).join("")}</ul>`;
  }

  function askDraftText(title, summary) {
    const t = h().tt;
    const head = t("kb.askDraftTitle", "请参考知识库档案「{title}」：", { title });
    if (summary) return head + "\n\n" + summary.slice(0, 800);
    return head + "\n" + t("kb.askDraftTail", "结合它回答我接下来的问题。");
  }

  // Leave the archive with its summary prefilled into the main chat draft.
  async function askDuomu(bundle) {
    const st = h().state;
    const t = h().tt;
    const entry = bundle?.entry || {};
    const title = h().entryDisplayTitle(entry, bundle?.provenance) || st.selectedId || "";
    shared.replaceHash?.(duomuMainRoute.home);
    shared.route?.();
    if (shared.loadTargetDefault) {
      try { await shared.loadTargetDefault(); } catch { /* the composer can still be opened lazily */ }
    }
    const target = shared.mainChatTarget?.();
    try {
      if (target?.form?._appendShare) await target.form._appendShare(askDraftText(title, bundle?.summary || ""), [], target.node);
    } catch (err) {
      shared.toast?.(err.message, "attn");
      return;
    }
    shared.toast?.(t("kb.askCarried", "已带上「{title}」摘要转到「和 Duomu 对话」", { title }));
  }

  function renderOffline(q) {
    const col = shared.$("#kb-detail-col");
    if (!col) return;
    globalThis.duomuListFold?.detachInside?.(col);
    col.innerHTML = `<div class="kb-detail-bar"><span class="kb-detail-kind">${esc(h().tt("kb.detailEmpty", "档案详情"))}</span></div>
      <div class="kb-empty" style="flex:1"><div class="kb-empty-ico">${ico("library")}</div>
      <h3>${esc(h().tt("kb.detailEmpty", "暂无可预览档案"))}</h3><p>${esc(h().tt("kb.detailEmptyDesc", "选择任意档案查看摘要、来源与关联。"))}</p></div>`;
  }

  const EMPTY_SECTION_RE = /^(?:(?:原因[：:]\s*)?(?:无|无记录|暂无|none|n\/a|—|-|–)[。.]?)$/i;
  const EMPTY_REASON_LINE_RE = /^\s*(?:[-*]\s+)?原因[：:]\s*(?:无记录|无|暂无|none)[。.]?\s*$/i;
  const PERSON_META_LINE_RE = /^重要级\s*P[0-3]\b/;
  const RAW_CITE_RE = /\[((?:ext-[A-Za-z0-9_-]+|auto-(?:project|topic|person|item)-[A-Za-z0-9_-]+))\]/g;
  const RAW_PATH_PAREN_RE = /[（(]\s*(?:projects|chats|docs|topics|people)\/(?:auto-[a-z]+-|ext-)[A-Za-z0-9_./-]+(?:[，,][^）)]*)?[）)]/g;

  function resolveKnownTitle(id, bundle) {
    for (const l of bundle.links || []) {
      const tid = l.target_id || l.to;
      if (tid === id && l.title) return l.title;
    }
    const local = h().state.entries.find((x) => x.object_id === id);
    if (local?.title) return local.title;
    return "";
  }

  function scrubSummaryText(text, bundle) {
    if (!text) return "";
    let s = text.replace(RAW_PATH_PAREN_RE, "");
    s = s.replace(RAW_CITE_RE, (_, id) => {
      const name = resolveKnownTitle(id, bundle);
      return name ? ` · ${name}` : "";
    });
    return s;
  }

  function renderSummaryCard(summary, bundle) {
    if (!summary || !summary.trim()) return "";
    const t = h().tt;
    // Split on H2 sections so empty sections ("无" / "无记录" / "None") fold into one quiet line.
    const cleaned = scrubSummaryText(summary, bundle);
    const lines = cleaned.split("\n");
    const intro = [];
    const sections = [];
    let cur = null;
    for (const line of lines) {
      const m = /^##\s+(.+)$/.exec(line);
      if (m) {
        cur = { heading: m[1].trim(), lines: [] };
        sections.push(cur);
      } else if (cur) {
        cur.lines.push(line);
      } else {
        intro.push(line);
      }
    }
    if (!sections.length) {
      return `<div class="kb-mem-h"><span>${esc(t("kb.sectionSummary", "档案摘要"))}</span></div>
        <div class="card"><div class="kb-prose">${h().renderMarkdown(cleaned)}</div></div>`;
    }
    const kept = [];
    const folded = [];
    const isPerson = bundle.entry?.kind === "person";
    const hasActiveLinks = (bundle.links || []).some((l) => l.state !== "excluded");
    const titleH1 = "# " + (bundle.entry?.title || "");
    const oneLine = (bundle.meta?.one_line || bundle.entry?.one_line || "").trim();
    const filteredIntro = intro.filter((line) => {
      const s = line.trim();
      if (!s || s === titleH1 || EMPTY_REASON_LINE_RE.test(s)) return false;
      if (isPerson && (s === oneLine || PERSON_META_LINE_RE.test(s))) return false;
      return true;
    }).join("\n").trim();
    if (filteredIntro) kept.push(filteredIntro);
    for (const sec of sections) {
      // Person header and links section already render projects and chats.
      if (isPerson && hasActiveLinks && (sec.heading === "项目" || sec.heading === "会话")) continue;
      const body = sec.lines.filter((l) => !EMPTY_REASON_LINE_RE.test(l)).join("\n").trim();
      const plain = body.replace(/^[-*]\s+/, "").trim();
      if (!plain || EMPTY_SECTION_RE.test(plain)) {
        folded.push(sec.heading);
      } else {
        kept.push(`## ${sec.heading}\n${body}`);
      }
    }
    if (!kept.length && !folded.length) return "";
    return `<div class="kb-mem-h"><span>${esc(t("kb.sectionSummary", "档案摘要"))}</span></div>
      <div class="card">
        ${kept.length ? `<div class="kb-prose">${h().renderMarkdown(kept.join("\n\n"))}</div>` : ""}
        ${folded.length ? `<div class="kb-folded">${esc(t("kb.unmentioned", "未提及：{items}", { items: folded.join("、") }))}</div>` : ""}
      </div>`;
  }

  function renderFacts(e, meta, item) {
    const t = h().tt;
    const rows = [];
    if (meta?.goal) rows.push([t("kb.factGoal", "目标"), esc(meta.goal)]);
    if (meta?.my_role) rows.push([t("kb.factRole", "我的角色"), esc(meta.my_role)]);
    if (meta?.keywords?.length) rows.push([t("kb.factKeywords", "关键词"), esc(meta.keywords.join(" · "))]);
    if (item?.where_name) rows.push([t("kb.factWhere", "来源会话"), esc(item.where_name)]);
    if (!rows.length) return "";
    return `<dl class="kb-facts">${rows.map(([k, v]) => `<div class="kb-fact"><dt class="kb-fact-k">${esc(k)}</dt><dd class="kb-fact-v">${v}</dd></div>`).join("")}</dl>`;
  }

  function renderTimeline(timeline, expanded) {
    if (!timeline?.length) return "";
    const t = h().tt;
    const LIMIT = 4;
    const shown = expanded ? timeline : timeline.slice(0, LIMIT);
    const rem = timeline.length - shown.length;
    const rows = shown.map((row) => {
      const shortT = h().formatTime(row.created_at);
      const fullT = h().formatFullTime(row.created_at);
      const srcHTML = row.source_name
        ? (row.source_id
          ? `<button type="button" class="kb-cite" data-kb-open-link="${esc(row.source_id)}">${row.portrait ? shared.kbTileHTML({ kind: row.source_kind, title: row.source_name, source: row.source_ext ? "ext:" + row.source_ext : "", portrait: row.portrait }, "sm") : ""}<span class="kb-cite-name">${esc(row.source_name)}</span></button>`
          : `<span class="kb-cite"><span class="kb-cite-name">${esc(row.source_name)}</span></span>`)
        : "";
      return `<div class="kb-tl-row">
        <time class="kb-tl-time"${fullT ? ` title="${esc(fullT)}"` : ""}>${esc(shortT || "—")}</time>
        <span class="kb-tl-dot" aria-hidden="true"></span>
        <div class="kb-tl-body">
          <div class="kb-tl-text">${esc(row.entry_text)}</div>
          ${srcHTML ? `<div class="kb-tl-src">${srcHTML}</div>` : ""}
        </div>
      </div>`;
    }).join("");
    const toggle = timeline.length > LIMIT
      ? `<button type="button" class="kb-tl-more" data-kb-tl-toggle data-list-fold-toggle aria-expanded="${expanded ? "true" : "false"}">${esc(rem > 0 ? t("kb.timelineMore", "展开其余 {n} 条", { n: rem }) : t("kb.timelineLess", "收起时间线"))}</button>`
      : "";
    return `<div class="kb-mem-h"><span>${esc(t("kb.sectionTimeline", "项目时间线"))}<span class="muted">${timeline.length}</span></span></div>
      <div class="card kb-tl" data-list-fold-container>${rows}${toggle}</div>`;
  }

  function renderTopicPoints(topic, q) {
    const layout = globalThis.duomuKBMapLayout;
    if (!topic?.points?.length || !layout) return "";
    const t = h().tt;
    const root = layout.groupPoints(topic.points);
    const renderPoint = (p) => {
      const warn = layout.pointWarns(p.kind);
      const badgeCls = warn ? "p1" : (p.kind === "decision" || p.kind === "practice" ? "info" : "");
      const srcs = layout.pointSources(p, topic.links || []);
      const metaParts = [];
      if (p.when) metaParts.push(`<span>${esc(p.when)}</span>`);
      for (const s of srcs) {
        metaParts.push(`<button type="button" class="kb-cite" data-kb-open-link="${esc(s.id)}">${s.portrait ? shared.kbTileHTML({ kind: s.kind, title: s.name, portrait: s.portrait }, "sm") : ""}<span class="kb-cite-name">${esc(s.name)}</span></button>`);
      }
      return `<div class="kb-pt">
        <span class="kb-badge ${badgeCls}">${esc(layout.pointKindLabel(p.kind))}</span>
        <div class="kb-pt-body">
          <div class="kb-pt-text">${h().highlight(p.text, q)}</div>
          ${p.why ? `<div class="kb-pt-why">${esc(p.why)}</div>` : ""}
          ${metaParts.length ? `<div class="kb-pt-meta">${metaParts.join("")}</div>` : ""}
        </div>
      </div>`;
    };
    const renderGroup = (g) => {
      const parts = [];
      if (g.path.length) parts.push(`<div class="kb-pt-group-h">${esc(g.path.join(" › "))}</div>`);
      for (const p of g.points) parts.push(renderPoint(p));
      for (const sub of g.groups) parts.push(renderGroup(sub));
      return parts.join("");
    };
    return `<div class="kb-mem-h"><span>${esc(t("kb.sectionPoints", "知识点"))}<span class="muted">${topic.points.length}</span></span></div>
      <div class="card kb-pts">${renderGroup(root)}</div>`;
  }

  function safeExternalURL(raw) {
    try {
      const u = new URL(raw);
      return u.protocol === "https:" || u.protocol === "http:" ? u.href : "";
    } catch { return ""; }
  }

  function archiveDocumentCard(url, title, source) {
    const ref = globalThis.duomuLarkCore?.larkDocRef(url, { includeBitable: true });
    if (!ref) return "";
    const attrs = source?.reader_links?.[ref.canonical] ? ` data-conv-id="${esc(source.conv)}" data-msg-id="${esc(source.message_id)}" data-kb-reader-links="${esc(JSON.stringify(source.reader_links))}"` : "";
    const view = { kind: "post", nodes: [{ kind: "link-card", tone: ref.kind, text: title, url }] };
    return `<div class="kb-document-card"${attrs}>${duomuInboxMessage.render(view)}</div>`;
  }

  async function renderKBDetail(id, q = "", currentBundle) {
    const seq = ++detailSeq;
    const col = shared.$("#kb-detail-col");
    if (!col) return;
    if (!id) return renderOffline(q);
    // Error panels also carry navigation, so bind before the first await.
    bindDelegated();
    // The previous archive stays visible until the new one is ready. Disable
    // actions tied to the rendered entry, but keep navigation back to the list.
    const sameId = col._kbId === id;
    const focusSel = sameId
      ? globalThis.duomuViewState?.captureFocus(col, ["data-kb-visibility", "data-kb-unlink", "data-kb-reallow", "data-kb-more", "data-kb-ask"])
      : "";
    col.querySelectorAll?.("[data-kb-unlink],[data-kb-reallow],[data-kb-visibility],[data-kb-promote],[data-kb-more],[data-kb-ask],[data-kb-tl-toggle],[data-kb-people-toggle],[data-kb-detail-retry]")
      .forEach((b) => { b.disabled = true; });
    let bundle;
    try {
      bundle = currentBundle ?? await loadDetail(id, seq);
      if (seq !== detailSeq) return;
    } catch (err) {
      if (seq !== detailSeq) return;
      globalThis.duomuListFold?.detachInside?.(col);
      col.innerHTML = `<div class="kb-detail-bar">
        <button type="button" class="icon-btn back-btn" data-kb-back aria-label="${esc(h().tt("kb.backToList", "返回列表"))}" title="${esc(h().tt("kb.backToList", "返回列表"))}">${ico("chevron-left")}</button>
        <span class="kb-detail-kind">${esc(h().tt("kb.detailEmpty", "档案详情"))}</span></div>
        <div class="kb-empty" style="flex:1"><div class="kb-empty-ico">${ico("circle-alert")}</div>
        <h3>${esc(h().tt("kb.loadFailedTitle", "加载失败"))}</h3><p>${esc(err.message)}</p>
        <button type="button" class="btn small" data-kb-detail-retry>${esc(h().tt("kb.retry", "重试"))}</button></div>`;
      return;
    }
    const e = bundle.entry;
    const meta = bundle.meta || {};
    const item = bundle.item || null;
    const t = h().tt;
    const isRaw = h().isRawKind(e.kind);
    const activeLinks = bundle.links.filter((l) => l.state !== "excluded");
    const excludedLinks = bundle.links.filter((l) => l.state === "excluded");
    const linksHTML = await renderLinks(activeLinks, false, id, q, Boolean(bundle._peopleExpanded));
    if (seq !== detailSeq) return;
    const excludedHTML = await renderLinks(excludedLinks, true, id, q, true);
    if (seq !== detailSeq) return;
    const sources = bundle.provenance;
    const materialMessages = isRaw ? materialMessagesHTML(sources) : "";
    const restoreScroll = sameId ? globalThis.duomuViewState?.captureViewState(col, { scroll: [".kb-detail-scroll"] }) : null;
    col._kbId = id;

    const statusMeta = e.kind === "project" ? h().projectStatusMeta(meta.project_status || e.project_status) : null;
    const importance = meta.importance || e.importance || "";
    const impTone = h().importanceTone(importance);
    const projectKind = meta.project_kind || e.project_kind || "";
    const relevance = Number(meta.relevance ?? e.relevance) || 0;
    const oneLine = meta.one_line || e.one_line || meta.note || e.note || "";
    const tags = meta.tags?.length ? meta.tags : (e.tags || []);
    const shortT = h().formatTime(e.updated_at);
    const fullT = h().formatFullTime(e.updated_at);
    const extURL = item?.canonical_url ? safeExternalURL(item.canonical_url) : "";
    const documentCard = extURL ? archiveDocumentCard(extURL, e.title, bundle.documentSource) : "";
    const hasTopicPoints = e.kind === "topic" && bundle.topic?.points?.length > 0;

    globalThis.duomuListFold?.detachInside?.(col);
    col.innerHTML = `
      <div class="kb-detail-bar">
        <button type="button" class="icon-btn back-btn" data-kb-back aria-label="${esc(t("kb.backToList", "返回列表"))}" title="${esc(t("kb.backToList", "返回列表"))}">${ico("chevron-left")}</button>
        <span class="kb-detail-kind">${esc(h().kindLabel(e.kind))}</span>
        <button type="button" class="icon-btn" data-kb-more aria-label="${esc(t("kb.more", "更多操作"))}" title="${esc(t("kb.more", "更多操作"))}">${ico("ellipsis")}</button>
      </div>
      <div class="kb-detail-scroll"><div class="kb-detail-inner">
        <div class="kb-d-head">
          ${shared.kbTileHTML({ ...e, kind: e.kind, importance }, "lg")}
          <div style="flex:1;min-width:0">
            <h1 class="kb-d-title">${esc(h().entryDisplayTitle(e, bundle.provenance))}</h1>
            <div class="kb-d-pills">
              ${statusMeta ? `<span class="pill ${statusMeta.pill}">${esc(statusMeta.text)}</span>` : ""}
              ${importance === "P0" || importance === "P1" ? `<span class="kb-badge ${impTone.badge}">${esc(importance)}</span>` : ""}
              ${e.kind === "project" && projectKind ? `<span class="pill plain">${esc(projectKind === "long" ? t("kb.kindLong", "长期") : t("kb.kindShort", "短期"))}</span>` : ""}
              ${relevance > 0 ? `<span class="pill plain">${esc(t("kb.relevance", "与我相关 {n}", { n: relevance }))}</span>` : ""}
              ${e.pinned ? `<span class="kb-badge">${esc(t("kb.pinnedFlag", "重点"))}</span>` : ""}
              ${isRaw
                ? `<span class="pill plain">${ico("lock")} ${esc(t("kb.privateOnly", "仅自己"))}</span>`
                : `<span class="pill ${e.private ? "plain" : "ok"}">${e.private ? ico("lock") + " " + esc(t("kb.privateOnly", "仅自己")) : ico("globe") + " " + esc(t("kb.publicFlag", "已公开"))}</span>`}
              ${e.status === "fading" ? `<span class="pill attn">${esc(t("kb.staleFlag", "久未用"))}</span>` : ""}
              ${shortT ? `<span class="pill plain"${fullT ? ` title="${esc(fullT)}"` : ""}>${esc(t("kb.updatedAt", "更新于 {when}", { when: shortT }))}</span>` : ""}
            </div>
          </div>
        </div>
        ${oneLine ? `<p class="kb-d-one">${esc(oneLine)}</p>` : ""}
        ${renderFacts(e, meta, item)}
        ${tags.length ? `<div class="kb-d-tags">${tags.map((tag) => `<span class="kb-badge">#${esc(tag)}</span>`).join("")}</div>` : ""}
        <div class="kb-d-actions">
          <button type="button" class="btn primary small" data-kb-ask>${ico("bot")}<span>${esc(t("kb.askDuomu", "问 Duomu"))}</span></button>
          ${isRaw
            ? `<button type="button" class="btn small" data-kb-promote="${esc(e.object_id)}">${ico("lightbulb")}<span>${esc(t("kb.promote", "提炼为档案…"))}</span></button>`
            : `<button type="button" class="btn small" data-kb-visibility="${esc(e.object_id)}" data-private="${e.private ? "false" : "true"}">${e.private ? ico("globe") : ico("lock")}<span>${e.private ? esc(t("kb.makePublic", "公开到索引")) : esc(t("kb.makePrivate", "设为仅自己"))}</span></button>`}
          ${extURL && !documentCard ? `<a class="btn small ghost" href="${esc(extURL)}" target="_blank" rel="noopener noreferrer">${ico("external-link")}<span>${esc(t("kb.openExternal", "打开原文档"))}</span></a>` : ""}
        </div>
        ${documentCard}
        ${isRaw ? `<div class="kb-notice">${ico("lock")}<span>${esc(t("kb.rawNotice", "原始材料默认仅自己可见。"))}</span></div>` : ""}
        ${renderTimeline(bundle.timeline, Boolean(bundle._tlExpanded))}
        ${hasTopicPoints ? renderTopicPoints(bundle.topic, q) : renderSummaryCard(bundle.summary, bundle)}
        ${bundle.notes ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionNotes", "笔记"))}</span></div>
          <div class="card"><div class="kb-prose kb-material-text">${esc(bundle.notes)}</div></div>` : ""}
        ${isRaw ? `<details class="kb-material"${materialMessages ? ` data-loaded="true"` : ""}>
          <summary>${esc(t("kb.archivedMaterial", "原始档案摘录"))}</summary>
          ${materialMessages || `<div class="kb-material-text"></div>`}
        </details>` : ""}
        ${sources.length ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionSources", "来源"))}<span class="muted">${sources.length}</span></span></div>
          <div class="card" data-kb-sources>${sourcesCardHTML(sources, q)}</div>` : ""}
        ${linksHTML ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionLinks", "来源与关联"))}<span class="muted">${activeLinks.length}</span></span></div>${linksHTML}` : ""}
        ${excludedHTML ? `<div class="kb-mem-h"><span>${esc(t("kb.sectionExcluded", "已移除的关联"))}<span class="muted">${excludedLinks.length}</span></span></div><div class="card">${excludedHTML}</div>` : ""}
      </div></div>`;
    restoreScroll?.();
    if (focusSel) col.querySelector?.(focusSel)?.focus?.({ preventScroll: true });
    const detailScroller = col.querySelector?.(".kb-detail-scroll");
    if (detailScroller) globalThis.duomuListFold?.attach(detailScroller);
    const material = col.querySelector?.("details.kb-material");
    material?.addEventListener("toggle", async () => {
      if (!material.open) return;
      if (bundle.provenance.some((p) => p.recoverable)) void recoverOriginals(id, bundle, material, seq, q);
      if (material.dataset.loaded) return;
      material.dataset.loaded = "true";
      const text = material.querySelector(".kb-material-text");
      const snapshot = sources.some((p) => p.module);
      try {
        const body = (await h().api.material(id)).material;
        // A workbench snapshot is the Markdown its module feeds to agents.
        if (body && snapshot) { text.className = "kb-prose"; text.innerHTML = h().renderMarkdown(body); }
        else text.textContent = body || t("kb.empty", "暂无内容");
      } catch (err) {
        text.textContent = err.message;
        delete material.dataset.loaded;
      }
    });
  }

  // Feishu lines kept only as text are read back once, when the excerpt is
  // first opened, batch by batch; the archived text stays until a matching
  // original arrives.
  async function recoverOriginals(id, bundle, material, seq, q) {
    if (bundle.recovering) return;
    bundle.recovering = true;
    let recovered = 0, after = "";
    try {
      do {
        const res = await h().api.recoverSources(id, after);
        if (res.recovered) { recovered += res.recovered; bundle.provenance = withSendTimes(res.provenance); }
        after = res.next || "";
      } while (after);
    } catch {
      // A failed read leaves the archived text on screen, as designed.
    } finally {
      bundle.recovering = false;
      for (const p of bundle.provenance) p.recoverable = false;
    }
    if (!recovered || seq !== detailSeq) return;
    const list = material.querySelector(".kb-material-msgs");
    if (list) list.outerHTML = materialMessagesHTML(bundle.provenance);
    const card = shared.$("#kb-detail-col")?.querySelector("[data-kb-sources]");
    if (card) card.innerHTML = sourcesCardHTML(bundle.provenance, q);
  }

  const REL_GROUP_ORDER = [
    ["project", "kb.relProjects", "相关项目"],
    ["chat", "kb.relChats", "相关会话"],
    ["doc", "kb.relDocs", "相关文档"],
    ["topic", "kb.relTopics", "相关主题"],
    ["person", "kb.relPeople", "相关人员"],
  ];

  async function renderLinks(links, excluded, currentID, q, peopleExpanded = false) {
    if (!links.length) return "";
    const resolved = await Promise.all(links.map(async (l) => {
      const targetID = l.target_id || l.to;
      const fromID = l.from || currentID;
      const toID = l.to || targetID;
      const local = h().state.entries.find((x) => x.object_id === targetID);
      const title = l.title || (await resolveTitle(targetID));
      const kind = l.kind || local?.kind || "";
      return {
        ...l,
        targetID,
        fromID,
        toID,
        title,
        kind,
        oneLine: l.one_line || local?.one_line || "",
        source: l.source || local?.source || "",
        chatKind: l.chat_kind || local?.chat_kind || "",
        importance: l.importance || local?.importance || "",
        portrait: l.portrait || local?.portrait,
      };
    }));
    if (excluded) {
      return resolved.map((l) => `<div class="kb-rel-row" style="padding:8px 14px;gap:10px">
        ${shared.kbTileHTML({ kind: l.kind || "doc", title: l.title, source: l.source, chat_kind: l.chatKind, importance: l.importance, portrait: l.portrait }, "sm")}
        <span class="kb-rel-info"><div class="kb-rel-name muted">${esc(l.title)}</div><div class="kb-rel-sub">${esc(h().tt("kb.excludedHint", "自动整理不会再重新建立这条关联"))}</div></span>
        <button type="button" class="btn small" data-kb-reallow="${esc(l.toID)}" data-kb-from="${esc(l.fromID)}" data-relation="${esc(l.relation)}">${esc(h().tt("kb.reallow", "重新允许"))}</button>
      </div>`).join("");
    }
    const t = h().tt;
    const byKind = new Map();
    for (const l of resolved) {
      const k = l.kind || "other";
      if (!byKind.has(k)) byKind.set(k, []);
      byKind.get(k).push(l);
    }
    const sections = [];
    const renderRow = (l) => {
      const sub = l.oneLine || (l.kind ? h().kindLabel(l.kind) : "");
      return `<div class="kb-rel-row">
        <button type="button" class="kb-rel-open" data-kb-open-link="${esc(l.targetID)}">
          ${shared.kbTileHTML({ kind: l.kind || "doc", title: l.title, source: l.source, chat_kind: l.chatKind, importance: l.importance, portrait: l.portrait }, "sm")}
          <span class="kb-rel-info"><div class="kb-rel-name">${h().highlight(l.title, q)}</div>${sub ? `<div class="kb-rel-sub">${esc(sub)}</div>` : ""}</span>
          ${ico("chevron-right")}
        </button>
        <button type="button" class="icon-btn kb-rel-rm" data-kb-unlink="${esc(l.toID)}" data-kb-from="${esc(l.fromID)}" data-relation="${esc(l.relation)}" title="${esc(t("kb.unlink", "解除关联"))}" aria-label="${esc(t("kb.unlink", "解除关联"))}">${ico("x")}</button>
      </div>`;
    };
    const renderPeopleGroup = (items, label) => {
      const LIMIT = 12;
      const shown = peopleExpanded ? items : items.slice(0, LIMIT);
      const chips = shown.map((l) => `<span class="kb-person">
        <button type="button" class="kb-person-open" data-kb-open-link="${esc(l.targetID)}">
          ${shared.kbTileHTML({ kind: "person", title: l.title, source: l.source, portrait: l.portrait }, "sm")}
          <span class="kb-person-name">${h().highlight(l.title, q)}</span>
        </button>
        <button type="button" class="kb-person-rm" data-kb-unlink="${esc(l.toID)}" data-kb-from="${esc(l.fromID)}" data-relation="${esc(l.relation)}" title="${esc(t("kb.unlink", "解除关联"))}" aria-label="${esc(t("kb.unlink", "解除关联"))}">${ico("x")}</button>
      </span>`).join("");
      const more = items.length > LIMIT
        ? `<button type="button" class="kb-tl-more" data-kb-people-toggle data-list-fold-toggle aria-expanded="${peopleExpanded ? "true" : "false"}">${esc(peopleExpanded ? t("kb.peopleLess", "收起人员") : t("kb.peopleMore", "查看全部 {n} 人", { n: items.length }))}</button>`
        : "";
      return `<div class="card kb-rel-group" data-list-fold-container>
        <div class="kb-rel-group-h"><span>${esc(label)}</span><span class="muted">${items.length}</span></div>
        <div class="kb-people">${chips}</div>${more}
      </div>`;
    };
    const seenKinds = new Set();
    for (const [k, i18nKey, zh] of REL_GROUP_ORDER) {
      const items = byKind.get(k);
      if (!items?.length) continue;
      seenKinds.add(k);
      const label = t(i18nKey, zh);
      if (k === "person") {
        sections.push(renderPeopleGroup(items, label));
      } else {
        sections.push(`<div class="card kb-rel-group">
          <div class="kb-rel-group-h"><span>${esc(label)}</span><span class="muted">${items.length}</span></div>
          ${items.map(renderRow).join("")}
        </div>`);
      }
    }
    for (const [k, items] of byKind.entries()) {
      if (seenKinds.has(k) || !items.length) continue;
      sections.push(`<div class="card kb-rel-group">${items.map(renderRow).join("")}</div>`);
    }
    return sections.join("");
  }

  function openMore(anchor, entry) {
    const rect = anchor.getBoundingClientRect();
    const menu = document.createElement("div");
    menu.className = "menu kb-more-menu";
    menu.style.position = "fixed";
    menu.style.top = Math.min(rect.bottom + 6, innerHeight - 120) + "px";
    menu.style.left = Math.max(12, Math.min(rect.left - 150, innerWidth - 220)) + "px";
    menu.innerHTML = `
      <button type="button" data-kb-menu-map>${ico("network")}<span>${esc(h().tt("kb.openInMap", "在知识导图中查看"))}</span></button>
      <button type="button" class="danger" data-kb-menu-delete>${ico("trash-2")}<span>${esc(h().tt("kb.moveToTrash", "移入回收站…"))}</span></button>`;
    document.body.append(menu);
    const away = (ev) => { if (!menu.contains(ev.target)) close(); };
    const onKey = (ev) => {
      if (ev.key !== "Escape" || ev.defaultPrevented || document.querySelector("dialog[open]")) return;
      ev.preventDefault();
      close(true);
    };
    const close = (refocus = false) => {
      if (!menu.isConnected) return;
      menu.remove();
      shared.untrackOverlay?.(menu);
      document.removeEventListener("click", away);
      document.removeEventListener("keydown", onKey);
      if (refocus && anchor.isConnected) anchor.focus({ preventScroll: true });
    };
    shared.trackOverlay?.(menu, null, () => close(true));
    document.addEventListener("keydown", onKey);
    setTimeout(() => { if (menu.isConnected) document.addEventListener("click", away); }, 0);
    menu.querySelector("[data-kb-menu-map]").addEventListener("click", () => {
      close();
      h().state.map.mode = entry.kind === "topic" ? "topics" : "tree";
      h().state.map.selected = entry.object_id;
      void shared.kbNavigate?.("#/auto/kb/map");
    });
    menu.querySelector("[data-kb-menu-delete]").addEventListener("click", () => { close(true); void confirmDelete(entry); });
  }

  function openPromote(source) {
    let targetKind = "topic";
    const t = h().tt;
    const dlg = h().openSheet("kb-promote-dialog", `
      <div class="sheet-head"><h3>${esc(t("kb.promoteTitle", "提炼为结构化档案"))}</h3>
        <button type="button" class="icon-btn" data-kb-sheet-close aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button></div>
      <div class="sheet-body">
        <p class="muted" style="margin:0;font-size:var(--fs-meta)">${esc(t("kb.promoteSource", "来源：{title}", { title: source.title || source.object_id }))}</p>
        <div class="kb-field"><label>${esc(t("kb.promoteTarget", "目标类型"))}</label>
          <div class="seg" role="tablist" aria-label="${esc(t("kb.promoteTarget", "目标类型"))}">
            <button type="button" class="on" data-promote-kind="topic">${esc(t("kb.promoteTopic", "知识主题"))}</button>
            <button type="button" data-promote-kind="project">${esc(t("kb.promoteProject", "项目"))}</button>
            <button type="button" data-promote-kind="person">${esc(t("kb.promotePerson", "人物"))}</button>
          </div></div>
        <div class="kb-field"><label for="kb-promote-title">${esc(t("kb.promoteArchiveTitle", "派生档案标题"))}</label>
          <input type="text" id="kb-promote-title" value="${esc(source.title || "")}"></div>
      </div>
      <div class="sheet-foot"><button type="button" class="btn small ghost" data-kb-sheet-close>${esc(t("kb.close", "关闭"))}</button>
        <button type="button" class="btn small primary" id="kb-promote-go" data-sheet-save>${esc(t("kb.promoteGo", "生成档案"))}</button></div>`);
    dlg.querySelectorAll("[data-promote-kind]").forEach((b) => b.addEventListener("click", () => {
      targetKind = b.dataset.promoteKind;
      dlg.querySelectorAll("[data-promote-kind]").forEach((x) => x.classList.toggle("on", x === b));
    }));
    dlg.querySelector("#kb-promote-go").addEventListener("click", async (e) => {
      const go = e.currentTarget, title = dlg.querySelector("#kb-promote-title").value.trim();
      shared.busy?.(go);
      try {
        const data = await h().api.promote(source.object_id, targetKind, title);
        h().state.detail.clear();
        h().state.entriesLoaded = false;
        dlg.close();
        shared.toast?.(t("kb.promoted", "已生成派生档案，默认仅自己可见"));
        await shared.refreshKBEntries();
        await shared.refreshKBListAfterMutation?.();
        if (data?.entry?.object_id) {
          h().state.selectedId = data.entry.object_id;
          h().state.mobileDetail = true;
          await renderKBDetail(data.entry.object_id, "");
        }
      } catch (err) {
        shared.toast?.(err.message, "attn");
      } finally {
        shared.busy?.(go, false);
      }
    });
  }

  async function confirmDelete(entry) {
    const t = h().tt;
    const ok = await shared.ask?.({
      title: t("kb.deleteTitle", "移入回收站？"),
      text: t("kb.deleteText", "关联的原始会话、文档与人物均会保留。", { title: entry.title || entry.object_id }),
      ok: t("kb.deleteOk", "移入回收站"),
      warn: true,
    });
    if (!ok) return;
    try {
      await h().api.moveToTrash(entry.object_id);
      h().state.detail.delete(entry.object_id);
      h().state.entriesLoaded = false;
      // The selected archive is gone: allow refresh to settle on a neighbor,
      // then re-run an active search so the trashed row leaves the result list.
      await shared.refreshKBEntries();
      await shared.refreshKBListAfterMutation?.();
      shared.toast?.(t("kb.trashedToast", "已移入回收站", { title: entry.title || entry.object_id }), "", {
        action: { label: t("kb.undo", "撤销"), onClick: async () => {
          await h().api.restore(entry.object_id);
          h().state.entriesLoaded = false;
          await shared.refreshKBEntries({ preserveSelection: true });
          await shared.refreshKBListAfterMutation?.();
          shared.toast?.(t("kb.undone", "已恢复", { title: entry.title || entry.object_id }));
        } },
      });
      const next = h().state.selectedId;
      await renderKBDetail(next, "");
    } catch (err) {
      shared.toast?.(err.message, "attn");
    }
  }

  async function openTrash() {
    const detail = h().state.detail;
    const t = h().tt;
    let items = [];
    try {
      const data = await h().api.trash();
      if (detail !== h().state.detail) return;
      items = data.entries || [];
    } catch (err) {
      shared.toast?.(err.message, "attn");
      return;
    }
    const rows = items.map((it) => `<div class="kb-trash-row">
      ${shared.kbTileHTML(it, "sm")}
      <div style="flex:1;min-width:0">
        <div style="font-size:var(--fs-meta);font-weight:var(--fw-medium);overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${esc(it.title || it.object_id)}</div>
        <div class="muted" style="font-size:var(--fs-small)">${esc(h().kindLabel(it.kind))} · ${esc(h().kbAgo(it.deleted_at || it.updated_at))}</div>
      </div>
      <button type="button" class="btn small" data-kb-restore="${esc(it.object_id)}">${esc(t("kb.restore", "恢复"))}</button>
    </div>`).join("");
    h().openSheet("kb-trash-dialog", `
      <div class="sheet-head"><h3>${esc(t("kb.trashTitle", "回收站（{n}）", { n: items.length }))}</h3>
        <button type="button" class="icon-btn" data-kb-sheet-close aria-label="${esc(t("kb.close", "关闭"))}">${ico("x")}</button></div>
      <div class="sheet-body">
        <p class="muted" style="margin:0 0 10px;font-size:var(--fs-small)">${esc(t("kb.trashHint", "恢复后重新回到档案列表与索引。"))}</p>
        ${items.length ? `<div class="card kb-trash-list">${rows}</div>`
          : `<div class="kb-empty" style="padding:28px 12px"><div class="kb-empty-ico">${ico("trash-2")}</div><h3>${esc(t("kb.trashEmptyTitle", "回收站是空的"))}</h3><p>${esc(t("kb.trashEmptyDesc", "被移除的档案会先留在这里。"))}</p></div>`}
      </div>
      <div class="sheet-foot"><button type="button" class="btn small" data-kb-sheet-close>${esc(t("kb.close", "关闭"))}</button></div>`);
  }

  function bindDelegated() {
    if (delegated) return;
    delegated = true;
    document.addEventListener("click", async (ev) => {
      if (!shared.$("#auto-body.kb-full") && !ev.target.closest?.("dialog.kb-dialog")) return;
      const b = ev.target.closest("button");
      if (!b) return;
      const thread = b.closest?.(".kb-material-msgs");
      if (thread && b.hasAttribute("data-lark-forward-view")) {
        const row = b.closest("[data-kb-forward]");
        if (row) duomuInboxLark.showArchivedForward(JSON.parse(row.dataset.kbForward), b, row);
        return;
      }
      if (thread && b.dataset.convJumpQuote) {
        const conv = b.closest("[data-conv-id]")?.dataset.convId || "";
        const selector = `[data-conv-id="${CSS.escape(conv)}"][data-msg-id="${CSS.escape(b.dataset.convJumpQuote)}"]`;
        const row = thread.querySelector(selector);
        row?.scrollIntoView({ block: "center" });
        return;
      }
      if (thread && b.hasAttribute("data-kb-locate-message")) {
        const row = b.closest("[data-conv-id]");
        try {
          const topic = b.dataset.kbTopicRoot ? { root: b.dataset.kbTopicRoot, thread: b.dataset.kbTopicThread } : null;
          const target = await shared.locateInboxMessage(row.dataset.convId, row.dataset.msgId, topic);
          if (target) target.scrollIntoView({ block: "center" });
          else shared.toast?.(h().tt("larkReader.sourceMissing", "找不到这条来源消息。"), "attn");
        } catch {
          shared.toast?.(h().tt("larkReader.sourceUnavailable", "来源消息未加载或暂不可定位。"), "attn");
        }
        return;
      }
      const st = h().state;
      if (b.dataset.kbSheetClose !== undefined) { h().closeSheet(); return; }
      if (b.id === "kb-detail-back" || b.dataset.kbBack !== undefined) {
        st.mobileDetail = false;
        shared.$("#kb-shell")?.classList.remove("mobile-detail");
        return;
      }
      if (b.dataset.kbDetailRetry !== undefined) {
        b.disabled = true;
        await renderKBDetail(st.selectedId, st.query.trim());
        return;
      }
      if (b.dataset.kbOpenLink) {
        st.selectedId = b.dataset.kbOpenLink;
        st.mobileDetail = true;
        shared.$("#kb-shell")?.classList.add("mobile-detail");
        await renderKBDetail(st.selectedId, st.query.trim());
        return;
      }
      if (b.dataset.kbRestore) {
        const ok = await shared.ask?.({ title: h().tt("kb.restoreConfirm", "确认恢复这个档案？"), ok: h().tt("kb.restore", "恢复") });
        if (!ok) return;
        b.disabled = true;
        try {
          await h().api.restore(b.dataset.kbRestore);
          h().state.entriesLoaded = false;
          h().closeSheet();
          await shared.refreshKBEntries({ preserveSelection: true });
          await shared.refreshKBListAfterMutation?.();
          shared.toast?.(h().tt("kb.saved", "已恢复"));
        } catch (err) {
          shared.toast?.(err.message, "attn");
          b.disabled = false;
        }
        return;
      }
      if (b.dataset.kbTlToggle !== undefined) {
        const bundle = st.detail.get(st.selectedId);
        if (bundle) {
          const collapsing = Boolean(bundle._tlExpanded);
          const oldBtnTop = typeof b.getBoundingClientRect === "function" ? b.getBoundingClientRect().top : NaN;
          bundle._tlExpanded = !bundle._tlExpanded;
          await renderKBDetail(st.selectedId, st.query.trim(), bundle);
          const scroller = shared.$("#kb-detail-col")?.querySelector?.(".kb-detail-scroll");
          if (collapsing && scroller) {
            globalThis.duomuListFold?.alignCollapsedToggle(scroller, "[data-kb-tl-toggle]", oldBtnTop, { focus: true });
          } else {
            scroller?.querySelector?.("[data-kb-tl-toggle]")?.focus?.({ preventScroll: true });
          }
        }
        return;
      }
      if (b.dataset.kbPeopleToggle !== undefined) {
        const bundle = st.detail.get(st.selectedId);
        if (bundle) {
          const collapsing = Boolean(bundle._peopleExpanded);
          const oldBtnTop = typeof b.getBoundingClientRect === "function" ? b.getBoundingClientRect().top : NaN;
          bundle._peopleExpanded = !bundle._peopleExpanded;
          await renderKBDetail(st.selectedId, st.query.trim(), bundle);
          const scroller = shared.$("#kb-detail-col")?.querySelector?.(".kb-detail-scroll");
          if (collapsing && scroller) {
            globalThis.duomuListFold?.alignCollapsedToggle(scroller, "[data-kb-people-toggle]", oldBtnTop, { focus: true });
          } else {
            scroller?.querySelector?.("[data-kb-people-toggle]")?.focus?.({ preventScroll: true });
          }
        }
        return;
      }
      const { kbUnlink, kbReallow, kbFrom: fromID } = b.dataset;
      const toID = kbUnlink || kbReallow;
      if (toID) {
        try {
          const relation = b.dataset.relation || "related";
          if (kbUnlink) await h().api.excludeLink(fromID, toID, relation);
          else await h().api.reallowLink(fromID, toID, relation);
          st.detail.delete(fromID);
          st.detail.delete(toID);
          if (st.selectedId === fromID || st.selectedId === toID) await renderKBDetail(st.selectedId, st.query.trim());
          if (kbUnlink) shared.toast?.(h().tt("kb.saved", "已保存"));
        } catch (err) { shared.toast?.(err.message, "attn"); }
        return;
      }
      if (b.dataset.kbVisibility) {
        b.disabled = true;
        try {
          await h().api.setPrivate(b.dataset.kbVisibility, b.dataset.private === "true");
          st.detail.delete(b.dataset.kbVisibility);
          st.entriesLoaded = false;
          // Keep the archive being edited selected even outside the filter/window.
          await shared.refreshKBEntries({ preserveSelection: true });
          await shared.refreshKBListAfterMutation?.();
          await renderKBDetail(b.dataset.kbVisibility, st.query.trim());
          shared.toast?.(h().tt("kb.saved", "已保存"));
        } catch (err) {
          shared.toast?.(err.message, "attn");
          b.disabled = false;
        }
        return;
      }
      if (b.dataset.kbPromote) {
        const bundle = st.detail.get(b.dataset.kbPromote);
        if (bundle) openPromote(bundle.entry);
        return;
      }
      if (b.dataset.kbAsk !== undefined) {
        await askDuomu(st.detail.get(st.selectedId));
        return;
      }
      if (b.dataset.kbMore !== undefined) {
        const bundle = st.detail.get(st.selectedId);
        if (bundle) openMore(b, bundle.entry);
      }
    });
  }
});
