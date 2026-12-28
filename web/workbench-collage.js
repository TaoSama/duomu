// Fused-v3 Bento Collage rendering & pastel wash helpers for Workbench.
// Renders all configured user modules (web, extension, link) with soft pastel
// accents while keeping Duomu's active theme & skin surface colors intact.
(() => {
  "use strict";
  const tx = (k, zh, vars) =>
    globalThis.DuomuI18n?.t(k, vars, zh) ??
    (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);

  const WASHES = ["blue", "teal", "lavender", "rose", "mint", "sand"];
  const ART_CYCLE = ["books", "peaks", "notes", "router", "sneaker", "wallet", "luggage"];

  const PAW_SVG = (size = 18) =>
    `<svg class="wb-paw" style="width:${size}px;height:${size}px" viewBox="0 0 64 64" aria-hidden="true">` +
    '<path d="M 11.28 21.24 C 13.78 20.23 16.89 22.08 18.23 25.38 C 19.56 28.69 18.61 32.18 16.11 33.19 C 13.61 34.21 10.50 32.35 9.16 29.05 C 7.83 25.75 8.78 22.25 11.28 21.24 Z" fill="currentColor"/>' +
    '<path d="M 24.40 10.54 C 27.19 10.15 29.87 12.83 30.39 16.52 C 30.91 20.22 29.07 23.53 26.28 23.93 C 23.50 24.32 20.82 21.64 20.30 17.94 C 19.78 14.24 21.62 10.93 24.40 10.54 Z" fill="currentColor"/>' +
    '<path d="M 39.60 10.54 C 42.38 10.93 44.22 14.24 43.70 17.94 C 43.18 21.64 40.50 24.32 37.72 23.93 C 34.93 23.53 33.09 20.22 33.61 16.52 C 34.13 12.83 36.81 10.15 39.60 10.54 Z" fill="var(--brand-coral)"/>' +
    '<path d="M 52.72 21.24 C 55.22 22.25 56.17 25.75 54.84 29.05 C 53.50 32.35 50.39 34.21 47.89 33.19 C 45.39 32.18 44.44 28.69 45.77 25.38 C 47.11 22.08 50.22 20.23 52.72 21.24 Z" fill="currentColor"/>' +
    '<path d="M 32.00 30.75 C 39.70 30.75 46.98 36.99 46.98 44.27 C 46.98 49.26 43.23 52.38 38.66 52.38 C 35.95 52.38 34.08 50.93 32.00 50.93 C 29.92 50.93 28.05 52.38 25.34 52.38 C 20.77 52.38 17.02 49.26 17.02 44.27 C 17.02 36.99 24.30 30.75 32.00 30.75 Z" fill="currentColor"/>' +
    "</svg>";

  function hashKey(str) {
    let h = 2166136261;
    const s = String(str || "");
    for (let i = 0; i < s.length; i++) {
      h ^= s.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return h >>> 0;
  }

  function matchSemantic(text) {
    if (/note|idea|memo|jot|draft|灵感|速记|便签|笔记|备忘/.test(text)) return { wash: "lavender", art: "notes" };
    if (/router|proxy|wifi|gateway|network|dns|vpn|路由|代理|网络|网关/.test(text)) return { wash: "rose", art: "router" };
    if (/book|read|书|阅读|读书|wiki|doc|知识/.test(text)) return { wash: "blue", art: "books" };
    if (/ledger|bill|pay|money|finance|cost|账|订阅|消费|预算/.test(text)) return { wash: "sand", art: "wallet" };
    if (/sport|run|workout|health|fitness|运动|健身|打卡|步数/.test(text)) return { wash: "mint", art: "sneaker" };
    if (/trip|travel|pack|flight|hotel|出行|旅行|清单|行程/.test(text)) return { wash: "lavender", art: "luggage" };
    if (/sprint|milestone|project|home|ha|monitor|grafana|board|项目|里程碑|家居|面板|监控/.test(text)) {
      return { wash: "teal", art: "peaks" };
    }
    return null;
  }

  function semanticVisual(m, index = 0) {
    const titleHit = matchSemantic(String(m?.title || "").toLowerCase());
    if (titleHit) return titleHit;
    const fallbackHit = matchSemantic(`${m?.id || ""} ${m?.url || ""} ${m?.extension || ""}`.toLowerCase());
    if (fallbackHit) return fallbackHit;
    const idx = m?.id ? hashKey(m.id) % WASHES.length : index % WASHES.length;
    return { wash: WASHES[idx], art: ART_CYCLE[idx % ART_CYCLE.length] };
  }

  function washName(m, index = 0) {
    return semanticVisual(m, index).wash;
  }

  function washStyle(m, index = 0) {
    const w = typeof m === "string" ? m : washName(m, index);
    return `--tile-bg:var(--wb-wash-${w});--tile-ink:var(--wb-wash-${w}-ink);--tile-sticker:var(--wb-wash-${w}-sticker);--tile-on:var(--wb-wash-${w}-on)`;
  }

  function spotArt(kind) {
    const pieces = {
      books: '<g transform="translate(2 4)">' +
        '<g transform="rotate(-3 65 86)"><rect fill="#23575d" x="12" y="78" width="104" height="20" rx="5"/><path fill="#fff5da" d="M21 82h87v12H21a6 6 0 0 1 0-12"/><path stroke="#d1b691" stroke-width="1.5" d="M36 86h66m-50 4h50"/><path fill="#c58441" d="M78 82h8v20l-4-3.5-4 3.5z"/></g>' +
        '<g transform="rotate(3 58 66)"><rect fill="#d97045" x="18" y="56" width="98" height="20" rx="4"/><path fill="#fff3d3" d="M20 60h78q5 6 0 12H20z"/><path fill="#b24231" d="M108 56v20h-5V56"/></g>' +
        '<g transform="rotate(-11 56 49)"><path fill="#437e92" d="M12 40h88v17H12a8.5 8.5 0 0 1 0-17"/><path fill="#fff7df" d="M22 43h74v11H22a5.5 5.5 0 0 1 0-11"/><path fill="#f6cb63" d="M15 40h5v17h-5z"/></g>' +
        '<path fill="none" stroke="#bf7337" stroke-width="4.5" d="M92 14c22-7 22 20 0 15"/><path fill="#f0b549" d="M60 11h37q0 30-17 31T60 11"/><ellipse cx="78.5" cy="11" rx="18.5" ry="4" fill="#fff2ca"/><ellipse cx="79" cy="12" rx="15.5" ry="2.6" fill="#744830"/>' +
        "</g>",
      sneaker: '<g transform="translate(2 4)">' +
        '<ellipse cx="70" cy="92" rx="54" ry="5" fill="#534127" opacity=".16"/>' +
        '<g transform="rotate(-13 66 60)"><path d="M19 35Q21 28 26 32L41 44Q52 47 61 32L75 25 85 47Q94 54 121 65Q129 67 130 78L123 85 13 83Q7 76 12 64Z" fill="#ec7348"/><path fill="#a63425" d="M19 38L37 54 14 66zM63 34l12-9 10 22-5 3z"/><path fill="#fff5d5" d="M10 72q31-7 49 0 33 7 71-2 5 11-6 15H17q-11-2-7-13"/><path fill="#26423d" d="M12 83q73 4 118-4-1 8-11 10H19z"/><path fill="none" stroke="#fff2da" stroke-width="4" stroke-linecap="round" d="M64 40l12-5m-6 11 11-5m-5 11 10-5"/></g>' +
        '<path fill="none" stroke="#ae6536" stroke-width="2.8" stroke-linecap="round" d="M22 24H8m24-9H19M13 34H5"/>' +
        "</g>",
      notes: '<g transform="translate(0 4)">' +
        '<g transform="rotate(-11 64 64)"><path fill="#ae6951" d="M32 18h78v78H32z"/><path fill="#fff7d6" d="M28 15h78v78H28z"/><path stroke="#d8ae88" stroke-width="2" d="M41 42h49M41 55h49M41 68h36M41 80h43"/><path d="M37 8v16M53 8v16M68 8v16M84 8v16M99 8v16" stroke="#413b41" stroke-width="4.5" stroke-linecap="round"/><path fill="none" stroke="#d77c52" stroke-width="3" d="M41 58c24-33 44-18 16 7-18 16-11-16 21-12"/></g>' +
        '<g transform="rotate(38 100 52)"><rect x="94" y="2" width="14" height="74" rx="3" fill="#bf472f"/><path fill="#ec9745" d="M94 13h7v63h-7z"/><path fill="#f1c890" d="M94 76h14l-7 20z"/><path fill="#3a3841" d="m98 87 3 9 3-9z"/><path fill="#3e554c" d="M94 10h14v6H94z"/></g>' +
        "</g>",
      router: '<g transform="translate(4 6)">' +
        '<ellipse cx="66" cy="96" rx="48" ry="5" fill="#4f2930" opacity=".15"/>' +
        '<path d="M38 56 L30 22" stroke="#413b41" stroke-width="5" stroke-linecap="round"/>' +
        '<path d="M94 56 L102 22" stroke="#413b41" stroke-width="5" stroke-linecap="round"/>' +
        '<circle cx="30" cy="20" r="4.5" fill="#d96b52"/>' +
        '<circle cx="102" cy="20" r="4.5" fill="#d96b52"/>' +
        '<path d="M48 24 Q66 10 84 24" fill="none" stroke="#c85f52" stroke-width="3.2" stroke-linecap="round"/>' +
        '<path d="M55 34 Q66 25 77 34" fill="none" stroke="#e49a54" stroke-width="3" stroke-linecap="round"/>' +
        '<rect x="18" y="54" width="96" height="34" rx="10" fill="#9a4552"/>' +
        '<rect x="16" y="50" width="96" height="32" rx="10" fill="#fff5e0"/>' +
        '<rect x="16" y="66" width="96" height="16" rx="8" fill="#d6786b"/>' +
        '<circle cx="34" cy="74" r="3.6" fill="#3a8d6e"/>' +
        '<circle cx="48" cy="74" r="3.6" fill="#f3c456"/>' +
        '<circle cx="62" cy="74" r="3.6" fill="#fff5e0"/>' +
        '<rect x="80" y="71" width="20" height="6" rx="3" fill="#4f2930" opacity=".45"/>' +
        "</g>",
      wallet: '<g transform="translate(0 2)">' +
        '<g transform="rotate(10 66 64)"><rect x="26" y="14" width="90" height="60" rx="10" fill="#82604b"/><path d="M26 26h90v11H26" fill="#553934"/></g>' +
        '<g transform="rotate(-10 66 64)"><rect x="16" y="35" width="102" height="64" rx="11" fill="#286252"/><path fill="#579381" d="M42 35h62q-41 19-36 64H22q-14-22 20-64"/><rect x="26" y="49" width="18" height="13" rx="4" fill="#f3cb71"/><path stroke="#dcf1d6" stroke-width="2.6" stroke-dasharray="9 4" d="M28 81h54"/></g>' +
        '<circle cx="107" cy="82" r="21" fill="#bc7625"/><circle cx="104" cy="79" r="20" fill="#f3ba47"/><circle cx="104" cy="79" r="14" fill="none" stroke="#cc8327" stroke-width="2"/>' +
        "</g>",
      luggage: '<g transform="translate(0 2)">' +
        '<ellipse cx="70" cy="105" rx="44" ry="4" fill="#292343" opacity=".15"/>' +
        '<g transform="rotate(8 70 60)"><path d="M52 33V17q0-8 8-8h18q8 0 8 8v16" fill="none" stroke="#51436c" stroke-width="5.5"/><rect x="33" y="84" width="10" height="17" rx="5" fill="#353049"/><rect x="91" y="84" width="10" height="17" rx="5" fill="#353049"/><rect x="20" y="27" width="98" height="66" rx="14" fill="#55438c"/><rect x="18" y="24" width="96" height="64" rx="14" fill="#977abf"/><path fill="#625197" d="M34 24h9v64h-9zm53 0h9v64h-9z"/><path fill="#f9c96b" d="M32 45h13v11H32zm53 0h13v11H85z"/></g>' +
        "</g>",
      peaks: '<g transform="translate(0 4)">' +
        '<circle cx="92" cy="43" r="24" fill="#eebc5e"/>' +
        '<path fill="#7ba59d" d="m6 96 38-54 38 54z"/><path fill="#376e73" d="m34 96 42-66 50 66z"/><path fill="#24505b" d="M76 30 64 96h62z"/>' +
        '<path fill="#fff4d9" d="m61 54 15-24 19 26-14-7-4 9-6-9z"/><path d="M75 30V7" stroke="#344451" stroke-width="2.8"/><path fill="#d65436" d="M77 7q9-4 22 1l-5 6 7 6q-11-3-24 0z"/>' +
        '<path fill="none" stroke="#e2b860" stroke-width="2.8" stroke-dasharray="4 4" d="M22 96q34-17 46-15t6-16"/>' +
        "</g>",
    };
    const body = pieces[kind] || pieces.peaks;
    return `<svg class="wb-tile-art" viewBox="0 0 140 116" aria-hidden="true">${body}</svg>`;
  }

  function sparkSvg(points) {
    if (!Array.isArray(points) || points.length < 2) return "";
    const nums = points.filter((n) => Number.isFinite(Number(n))).map(Number);
    if (nums.length < 2) return "";
    const min = Math.min(...nums), max = Math.max(...nums), span = Math.max(max - min, 1);
    const pts = nums.map((n, i) => [
      Number(((i * 62) / Math.max(1, nums.length - 1) + 3).toFixed(1)),
      Number((19 - ((n - min) / span) * 14).toFixed(1)),
    ]);
    const coords = pts.map(([x, y]) => `${x},${y}`).join(" ");
    const first = pts[0], last = pts[pts.length - 1];
    const area = `${first[0]},22 ${coords} ${last[0]},22`;
    return `<svg class="wb-spark" viewBox="0 0 70 24" aria-hidden="true">` +
      `<polygon points="${area}" fill="currentColor" opacity="0.11"/>` +
      `<polyline points="${coords}" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>` +
      `<circle cx="${last[0]}" cy="${last[1]}" r="2.3" fill="currentColor"/></svg>`;
  }

  function parseProgress(text) {
    const s = String(text || "");
    const frac = s.match(/(\d+(?:\.\d+)?)\s*\/\s*(\d+(?:\.\d+)?)/);
    if (frac) {
      const a = Number(frac[1]), b = Number(frac[2]);
      if (b > 0 && a >= 0) return Math.min(100, Math.max(6, Math.round((a / b) * 100)));
    }
    const pct = s.match(/(\d+(?:\.\d+)?)\s*%/);
    if (pct) {
      const p = Number(pct[1]);
      if (Number.isFinite(p)) return Math.min(100, Math.max(6, Math.round(p)));
    }
    return null;
  }

  function formatStamp(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (!Number.isFinite(d.getTime())) return "";
    const locale = globalThis.DuomuI18n?.locale?.() || "zh-CN";
    try {
      const now = new Date();
      if (d.toDateString() === now.toDateString()) {
        return new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(d);
      }
      return new Intl.DateTimeFormat(locale, { month: "numeric", day: "numeric" }).format(d);
    } catch {
      return "";
    }
  }

  function extractModuleCardData(m, options) {
    const view = options.moduleViews?.[m.id] || null;
    const metric = options.moduleMetrics?.[m.id] || null;
    const summary = options.moduleSummaries?.[m.id] || null;
    const allRows = (view?.sections || []).flatMap((sec) => sec.rows || []);
    const firstActionRow = m.kind === "extension" && m.ext_view?.state === "ready"
      ? allRows.find((r) => r?.action && !r.action.disabled)
      : null;
    const trendRow = allRows.find((r) => Array.isArray(r?.trend) && r.trend.length >= 2);
    const metricRow = allRows.find((r) => r?.kind === "metric" && r?.value) || allRows.find((r) => r?.value);

    let headline = "";
    let sub = "";
    let countText = "";

    if (view) {
      headline = metricRow
        ? (metricRow.label && !String(metricRow.value).includes(metricRow.label)
          ? `${metricRow.label} · ${metricRow.value}`
          : String(metricRow.value))
        : (view.summary || metric?.value || "");
      sub = view.summary && view.summary !== headline
        ? view.summary
        : (metricRow?.detail || (allRows[1]?.label ? `${allRows[1].label}${allRows[1].value ? " · " + allRows[1].value : ""}` : ""));
      countText = metric?.value ? String(metric.value) : (metricRow?.value ? String(metricRow.value) : "");
    } else if (metric?.value != null) {
      headline = String(metric.value);
      sub = summary?.text && summary.text !== headline ? summary.text : (m.kind === "web" ? options.host(m.url) : "");
      countText = String(metric.value);
    } else if (summary?.text && !summary.empty) {
      headline = summary.text;
      sub = m.kind === "web" ? options.host(m.url) : "";
      countText = formatStamp(m.snap_at) || "";
    } else {
      headline = m.kind === "web"
        ? (options.host(m.url) || tx("wb.srcWeb", "网页"))
        : (options.states?.[m.ext_view?.state]?.split(/[，—]/)[0] || tx("wb.srcExt", "扩展视图"));
      sub = summary?.text || (m.kind === "web"
        ? (m.embed === "iframe" ? tx("wb.embedIframe", "嵌在工作台里") : tx("wb.embedTab", "新标签打开"))
        : tx("wb.noStatusUpdate", "暂无状态更新"));
      countText = formatStamp(m.snap_at) || "";
    }

    const updatedAt = formatStamp(view?.updated_at || m.snap_at);
    const progress = parseProgress(countText) ?? parseProgress(headline) ?? parseProgress(sub);
    return {
      view,
      rows: allRows,
      headline,
      sub,
      countText,
      updatedAt,
      progress,
      trend: trendRow?.trend || null,
      firstAction: firstActionRow ? { id: firstActionRow.action.id, label: firstActionRow.action.label, rowLabel: firstActionRow.label } : null,
      hasErr: !!(m.snap_err || (m.kind === "extension" && options.states?.[m.ext_view?.state])),
      errLabel: m.snap_err ? tx("wb.snapFailed", "快照失败") : (options.states?.[m.ext_view?.state]?.split(/[，—]/)[0] || ""),
    };
  }

  function renderOverview({
    groups,
    title,
    dateText,
    options = {},
    state = {},
    esc,
    ico,
    icon,
    href,
    linkAttr,
    host,
    share,
    links,
    states,
    modTitle,
    grpTitle,
    moduleReading,
    duomuStatusHTML,
  }) {
    const allMods = groups.flatMap((g) => g.modules.map((m) => ({ ...m, _groupId: g.id, _groupTitle: grpTitle(g) })));
    const primaryMods = allMods.filter((m) => m.kind !== "link");
    const linkMods = allMods.filter((m) => m.kind === "link");

    const activeFilter = state.groupFilter || "all";
    const filterValid = activeFilter === "all" || activeFilter === "agent" ||
      groups.some((g) => g.id === activeFilter && g.modules.some((m) => m.kind !== "link"));
    const curFilter = filterValid ? activeFilter : "all";

    const filtered = primaryMods.filter((m) => {
      if (curFilter === "all") return true;
      if (curFilter === "agent") return m.share !== "off";
      return m._groupId === curFilter;
    });

    const heroId = state.heroId && filtered.some((m) => m.id === state.heroId)
      ? state.heroId
      : (filtered[0]?.id || "");

    const ordered = heroId
      ? [filtered.find((m) => m.id === heroId), ...filtered.filter((m) => m.id !== heroId)].filter(Boolean)
      : filtered;

    const peekId = state.peekModId && ordered.some((m) => m.id === state.peekModId) ? state.peekModId : "";
    const agentCount = primaryMods.filter((m) => m.share !== "off").length;
    const primaryGroups = groups.filter((g) => g.modules.some((m) => m.kind !== "link"));

    const filterChipsHTML = primaryMods.length > 0 ? `<div class="wb-filter-row" role="group" aria-label="${esc(tx("wb.filterGroupsAria", "按分组筛选"))}">
      <button type="button" class="wb-chip${curFilter === "all" ? " on" : ""}" data-wb-filter-group="all" aria-pressed="${curFilter === "all"}">${esc(tx("wb.filterAll", "全部"))} <span class="wb-chip-cnt">${primaryMods.length}</span></button>
      ${primaryGroups.map((g) => {
        const cnt = g.modules.filter((m) => m.kind !== "link").length;
        const on = curFilter === g.id;
        return `<button type="button" class="wb-chip${on ? " on" : ""}" data-wb-filter-group="${esc(g.id)}" aria-pressed="${on}">${esc(grpTitle(g))} <span class="wb-chip-cnt">${cnt}</span></button>`;
      }).join("")}
      ${agentCount > 0 ? `<button type="button" class="wb-chip${curFilter === "agent" ? " on" : ""}" data-wb-filter-group="agent" aria-pressed="${curFilter === "agent"}">${esc(tx("wb.agentReadable", "Agent 可读"))} <span class="wb-chip-cnt">${agentCount}</span></button>` : ""}
    </div>` : "";

    const ctxOpts = { ...options, host, states };

    let peekHTML = "";
    if (peekId) {
      const pm = ordered.find((x) => x.id === peekId);
      if (pm) {
        const vis = semanticVisual(pm, ordered.indexOf(pm));
        const card = extractModuleCardData(pm, ctxOpts);
        const pmTitle = modTitle(pm);
        const canAct = pm.kind === "extension" && pm.ext_view?.state === "ready";
        const peekRows = card.rows.length
          ? card.rows.slice(0, 3).map((r) => `<div class="wb-peek-item">
              <div class="wb-peek-item-copy">
                <div class="wb-peek-item-title">${esc(r.label)}</div>
                ${r.detail ? `<div class="wb-peek-item-sub">${esc(r.detail)}</div>` : ""}
              </div>
              <div class="wb-peek-item-right">
                ${r.value ? `<span class="wb-ext-reading" data-tone="${esc(r.tone || "")}">${esc(r.value)}</span>` : ""}
                ${r.action ? `<button type="button" class="btn small" data-wb-collage-action="${esc(r.action.id)}" data-wb-collage-mod="${esc(pm.id)}" ${!canAct || r.action.disabled ? "disabled" : ""}>${esc(r.action.label)}</button>` : ""}
              </div>
            </div>`).join("")
          : `<div class="wb-peek-item">
              <div class="wb-peek-item-copy">
                <div class="wb-peek-item-title">${esc(card.headline || pmTitle)}</div>
                ${card.sub ? `<div class="wb-peek-item-sub">${esc(card.sub)}</div>` : ""}
              </div>
              <div class="wb-peek-item-right">
                <span class="wb-tile-badge sticker">${esc(share[pm.share] || "")}</span>
              </div>
            </div>`;
        peekHTML = `<section class="wb-peek-panel" tabindex="-1" style="${washStyle(vis.wash)}" aria-label="${esc(pmTitle)}" data-wb-peek-panel="${esc(pm.id)}">
          <div class="wb-peek-head">
            <span class="wb-tile-name"><span class="wb-tile-ico-chip">${icon(pm)}</span><span>${esc(pmTitle)}</span>${card.countText ? `<span class="wb-tile-badge sticker">${esc(card.countText)}</span>` : ""}</span>
            <button type="button" class="wb-sticker-btn" data-wb-peek="${esc(pm.id)}">${ico("x")}<span>${esc(tx("wb.peekClose", "收起快览"))}</span></button>
          </div>
          <div class="wb-peek-rows">${peekRows}</div>
          <div class="wb-peek-foot">
            <a class="wb-sticker-btn solid" href="${href(pm)}"${linkAttr(pm)}>${ico("chevron-right")}<span>${esc(tx("wb.openDetail", "打开详情"))}</span></a>
            ${pm.id !== heroId ? `<button type="button" class="wb-sticker-btn" data-wb-pin-hero="${esc(pm.id)}">${ico("pin")}<span>${esc(tx("wb.pinAsHero", "设为主卡"))}</span></button>` : ""}
            <button type="button" class="wb-sticker-btn" data-wb-collage-ask="${esc(pm.id)}">${PAW_SVG(14)}<span>${esc(tx("wb.askDuomu", "问 Duomu"))}</span></button>
          </div>
        </section>`;
      }
    }

    const tilesHTML = ordered.map((m, idx) => {
      const vis = semanticVisual(m, idx);
      const card = extractModuleCardData(m, ctxOpts);
      const isHero = idx === 0;
      const isRow1 = idx === 1;
      const isTall = idx === 2 && ordered.length >= 4;
      const isLastSpan = idx === ordered.length - 1 && ordered.length === 6;
      const isPeeked = peekId === m.id;
      const mTitle = modTitle(m);
      const shareText = share[m.share] || "";
      const badgeClass = m.share !== "off" ? "wb-tile-badge sticker" : "wb-tile-badge";
      const badges = `${m.sensitive ? `<span class="wb-tile-badge lock" title="${esc(tx("wb.sensitiveShort", "敏感"))}">${ico("lock")}</span>` : ""}` +
        `${card.hasErr ? `<span class="wb-tile-badge err">${esc(card.errLabel)}</span>` : `<span class="${badgeClass}">${esc(shareText)}</span>`}`;

      if (isHero) {
        return `<article class="wb-tile is-hero${isPeeked ? " is-peeked" : ""}" style="${washStyle(vis.wash)}" data-wb-tile="${esc(m.id)}" data-wb-wash="${esc(vis.wash)}">
          <a class="wb-tile-hit" href="${href(m)}"${linkAttr(m)}>
            <div class="wb-tile-top">
              <span class="wb-tile-name"><span class="wb-tile-ico-chip">${icon(m)}</span><span>${esc(mTitle)}</span></span>
              <span class="wb-tile-badges">${badges}</span>
            </div>
            <div class="wb-tile-body">
              <div class="wb-tile-headline">${esc(card.headline || mTitle)}</div>
              ${card.sub ? `<div class="wb-tile-sub">${esc(card.sub)}</div>` : ""}
            </div>
            ${(card.progress !== null || card.countText || card.trend || card.updatedAt) ? `<div class="wb-tile-meter-row">
              ${card.progress !== null ? `<span class="wb-meter"><i style="width:${card.progress}%"></i></span>` : ""}
              ${card.countText ? `<span class="wb-tile-count">${esc(card.countText)}</span>` : (card.updatedAt ? `<span class="wb-tile-count">${esc(card.updatedAt)}</span>` : "")}
              ${card.trend ? sparkSvg(card.trend) : ""}
            </div>` : ""}
          </a>
          <div class="wb-tile-hero-acts">
            <button type="button" class="wb-sticker-btn" data-wb-peek="${esc(m.id)}" aria-expanded="${isPeeked}">${ico(isPeeked ? "x" : "eye")}<span>${esc(isPeeked ? tx("wb.peekClose", "收起快览") : tx("wb.peekOpen", "展开快览"))}</span></button>
            ${card.firstAction
              ? `<button type="button" class="wb-sticker-btn solid" data-wb-collage-action="${esc(card.firstAction.id)}" data-wb-collage-mod="${esc(m.id)}">${ico("check")}<span>${esc(card.firstAction.label)}</span></button>`
              : (m.kind === "web" && m.embed !== "iframe"
                ? `<button type="button" class="wb-sticker-btn solid" data-wb-open-mod="${esc(m.id)}">${ico("external-link")}<span>${esc(tx("wb.embedTab", "新标签打开"))}</span></button>`
                : "")}
          </div>
          ${spotArt(vis.art)}
        </article>${peekHTML}`;
      }

      return `<a class="wb-tile${isRow1 ? " is-row1" : ""}${isTall ? " is-tall" : ""}${isLastSpan ? " is-span-4" : ""}${isPeeked ? " is-peeked" : ""}" style="${washStyle(vis.wash)}" href="${href(m)}"${linkAttr(m)} data-wb-tile="${esc(m.id)}" data-wb-wash="${esc(vis.wash)}">
        <div class="wb-tile-top">
          <span class="wb-tile-name"><span class="wb-tile-ico-chip">${icon(m)}</span><span>${esc(mTitle)}</span></span>
          <span class="wb-tile-badges">${badges}</span>
        </div>
        <div class="wb-tile-body">
          <div class="wb-tile-headline">${esc(card.headline || mTitle)}</div>
          ${card.sub ? `<div class="wb-tile-sub">${esc(card.sub)}</div>` : ""}
        </div>
        <div class="wb-tile-meter-row">
          <span class="${badgeClass}">${esc(shareText)}</span>
          ${card.updatedAt ? `<span class="wb-tile-count">${esc(card.updatedAt)}</span>` : ""}
        </div>
        ${spotArt(vis.art)}
      </a>`;
    }).join("");

    const dockHTML = ordered.length ? `<div class="wb-bento-dock">
      ${ordered.length > 1 ? `<button type="button" class="wb-quick-btn" data-wb-cycle-hero>${ico("pin")}<span>${esc(tx("wb.pinHero", "置顶主卡"))}</span></button>` : ""}
      <button type="button" class="wb-quick-btn${peekId ? " is-active" : ""}" data-wb-peek="${esc(peekId || ordered[0].id)}" aria-expanded="${!!peekId}">${ico("eye")}<span>${esc(peekId ? tx("wb.peekClose", "收起快览") : tx("wb.peekOpen", "展开快览"))}</span></button>
      <button type="button" class="wb-quick-btn primary" data-wb-collage-ask="">${PAW_SVG(16)}<span>${esc(tx("wb.askDuomu", "问 Duomu"))}</span></button>
    </div>` : "";

    const shortcutHues = ["sand", "teal", "blue", "lavender", "mint", "rose"];
    const shortcutsHTML = linkMods.length ? `<div class="wb-shortcuts-row">
      ${linkMods.map((m, i) => {
        const hue = shortcutHues[i % shortcutHues.length];
        const metric = options.moduleMetrics?.[m.id];
        const reading = metric?.value != null ? moduleReading(m, metric) : "";
        const mTitle = modTitle(m);
        const subLabel = links[m.url]?.[2] || tx("wb.srcLink", "Duomu 页面");
        return `<a class="wb-shortcut-card" style="${washStyle(hue)}" href="${href(m)}"${linkAttr(m)} data-wb-shortcut="${esc(m.id)}">
          <span class="wb-shortcut-l">
            <span class="wb-shortcut-ico">${icon(m)}</span>
            <span class="wb-shortcut-copy"><span class="wb-shortcut-title">${esc(mTitle)}</span><span class="wb-shortcut-meta">${esc(subLabel)}</span></span>
          </span>
          ${reading ? `<span class="wb-shortcut-val" data-tone="${esc(metric?.tone || "")}">${esc(reading)}</span>` : `<span class="wb-chevron">${ico("chevron-right")}</span>`}
        </a>`;
      }).join("")}
    </div>` : "";

    const bentoHTML = ordered.length
      ? `<div class="wb-bento">${tilesHTML}</div>`
      : `<div class="wb-empty-box">
          ${ico("layout-dashboard")}
          <strong>${esc(tx("wb.emptyModules", "还没有模块"))}</strong>
          <button type="button" class="btn primary" data-wb-add-module>${ico("plus")}<span>${esc(tx("wb.addModule", "添加模块"))}</span></button>
        </div>`;

    return `<div class="wb-page wb-collage-page">
      <div class="wb-hero-bar">
        <div class="wb-hero-h">
          <h1 class="wb-desktop-only">${esc(title)}</h1>
          <span class="wb-hero-date">${esc(dateText)}</span>
        </div>
        <div class="wb-hero-tools">
          <button type="button" class="btn small" data-wb-refresh-overview>${ico("refresh-cw")}<span>${esc(tx("common.refresh", "刷新"))}</span></button>
          <button type="button" class="btn small primary" data-wb-add-module>${ico("plus")}<span>${esc(tx("wb.addModule", "添加模块"))}</span></button>
        </div>
      </div>
      ${filterChipsHTML}
      ${bentoHTML}
      ${dockHTML}
      ${shortcutsHTML}
      ${duomuStatusHTML(options.collie)}
    </div>`;
  }

  window.duomuWorkbenchCollage = {
    WASHES,
    PAW_SVG,
    semanticVisual,
    washName,
    washStyle,
    spotArt,
    sparkSvg,
    extractModuleCardData,
    renderOverview,
  };
})();
