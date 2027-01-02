// The workbench's built-in pages have a path segment reserved outside module IDs.
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const fmtCache = new Map();
  let lastTz = "";
  const readTzKey = () => {
    let iana = "";
    try { iana = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
    const winter = new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset();
    const summer = new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset();
    return `${iana}|${winter}|${summer}|${new Date().getTimezoneOffset()}`;
  };
  function getFmt(locale, key, options, tz = readTzKey()) {
    if (tz !== lastTz) { fmtCache.clear(); lastTz = tz; }
    const cacheKey = `${locale}|${key}`;
    let fmt = fmtCache.get(cacheKey);
    if (!fmt) {
      fmt = new Intl.DateTimeFormat(locale, options);
      fmtCache.set(cacheKey, fmt);
    }
    return fmt;
  }
  const modTitle = (m) => globalThis.DuomuI18n?.localizeWbModuleTitle ? globalThis.DuomuI18n.localizeWbModuleTitle(m) : (m?.title || "");
  const grpTitle = (g) => globalThis.DuomuI18n?.localizeWbGroupTitle ? globalThis.DuomuI18n.localizeWbGroupTitle(g) : (g?.title || "");
  const messagesPage = "_/messages";
  const messagesPath = "#/wb/" + messagesPage;
  const inboxPath = "#/auto/inbox";
  // Duomu pages shown beside the workbench's own navigation: the route and
  // address inside the workbench, and the address of the same page outside it.
  const hostedPages = {
    "auto:timers": { page: "_/timers", path: "#/wb/_/timers", source: "#/auto/timers" },
    "auto:memory": { page: "_/memory", path: "#/wb/_/memory", source: "#/auto/memory" },
    "devices:machines": { page: "_/machines", path: "#/wb/_/machines", source: "#/devices/machines" },
  };
  const hostedAt = (path) => Object.values(hostedPages).find((hosted) => hosted.path === path) || null;
  const opens = (m, cur) => cur === m.id || (m.kind === "link" && !!cur && hostedPages[m.url]?.page === cur);
  const PAGE_DEFS = Object.assign(Object.create(null), {
    "": ["wb.pageToday", "今天"],
    "_/modules": ["wb.pageOverview", "概览"],
    "_/overview": ["wb.pageOverview", "概览"],
    "_/settings": ["wb.pageSettings", "设置"],
    [messagesPage]: ["wb.pageMessages", "消息"],
    "_/timers": ["auto.tabTimers", "定时"],
    "_/memory": ["auto.tabMemory", "记忆"],
    "_/machines": ["dev.tabMachines", "电脑"],
  });
  const pages = new Proxy(PAGE_DEFS, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return tx(target[prop][0], target[prop][1]);
      }
      return undefined;
    },
  });
  const modulesPath = "#/wb/_/modules";
  const settingsPath = "#/wb/_/settings";
  const homePath = "#/wb";
  const completedTasksPage = "_/completed/all";
  const completedTasksPath = homePath + "/" + completedTasksPage;

  function moduleReading(m, metric) {
    const { label, kind } = metric;
    const value = String(metric.value);
    if (m.kind === "link" && m.url === "auto:timers") {
      return value === "0"
        ? tx("wb.timersTodayZero", "今天没有定时")
        : tx("wb.timersTodayCount", "今天 {n} 项定时", { n: value });
    }
    const completeCount = /^\d[\d,.]*\s*(?:个|条|项|件|次|处|台|盏|笔)\s*\p{L}/u.test(value);
    return kind === "metric" && label && label !== m.title && !value.includes(label) && !completeCount
      ? `${label} ${value}` : value;
  }

  // The page an extension's data belongs to: the one the hub matched by address,
  // else the only web module with exactly the extension's title, unless it has a
  // web address of its own (open_web_first).
  function webCompanion(modules, ext) {
    if (ext?.kind !== "extension") return undefined;
    if (ext.open_web_id || ext.open_web_first) return modules.find((m) => m.id === ext.open_web_id);
    const named = (kind) => modules.filter((m) => m.kind === kind && m.title && m.title === ext.title);
    const webs = named("web");
    return webs.length === 1 && named("extension").length === 1 && !modules.some((m) => m.open_web_id === webs[0].id) ? webs[0] : undefined;
  }

  function shell({ $, esc, ico, icon, href, linkAttr, host, arrange, navigationConfig, share, links, states, canRead, readable }) {
    const currentAttr = (selected) => selected ? ' aria-current="page"' : "";
    const action = (attr, label, name) =>
      `<button type="button" class="icon-btn wb-icon-btn" ${attr} title="${esc(label)}" aria-label="${esc(label)}">${ico(name)}</button>`;
    const keyboardHint = `<kbd class="wb-key">${/Mac|iPhone|iPad/.test(globalThis.navigator?.platform || "") ? "⌘K" : "Ctrl K"}</kbd>`;
    const chevron = `<span class="wb-chevron">${ico("chevron-right")}</span>`;
    const openAdd = () => `<button type="button" class="btn wb-add" data-wb-add-module>${ico("plus")}${tx("wb.addModule", "添加模块")}</button>`;

    $("#wb-nav").addEventListener("pointerdown", (e) => {
      if (e.pointerType !== "touch") return;
      $("#wb-nav .wb-group-touched")?.classList.remove("wb-group-touched");
      e.target.closest(".wb-group")?.classList.add("wb-group-touched");
    });

    function routeLink(target, title, glyph, selected, attrs = "", extra = "") {
      return `<a class="wb-item${selected ? " on" : ""}"${currentAttr(selected)} href="${target}" ${attrs}><span class="wb-ico">${ico(glyph)}</span><span>${title}</span>${extra}</a>`;
    }

    const moduleKind = (m) => m.showKind ? ` <small class="wb-module-meta">${m.kind === "extension" ? tx("wb.kindReadings", "数据") : tx("wb.srcWeb", "网页")}</small>` : "";

    // A page kept out of the workbench opens its site from the navigation. With
    // shared sign-in the address needs a ticket, so a plain click asks for one
    // (workbench.js) and the browser's own new-tab gestures open the module page.
    function navTarget(m) {
      const direct = m.kind === "web" && m.embed !== "iframe" && /^https?:\/\//i.test(m.url) && host(m.url);
      if (!direct) return `href="${href(m)}"${linkAttr(m)}`;
      return `href="${esc(m.hub_login ? href(m) : m.url)}" target="_blank" rel="noopener noreferrer"${m.hub_login ? ` data-wb-open-mod="${esc(m.id)}"` : ""}`;
    }

    // The row of a pair takes its look from m; its name may open the page instead.
    function navModule(m, cur, web) {
      const label = modTitle(m), named = web && m.open_web_first ? web : m;
      const collage = window.duomuWorkbenchCollage;
      const iconHTML = m.kind !== "link" && collage
        ? `<span class="wb-nav-swatch" style="${collage.washStyle(m)}">${icon(m)}</span>`
        : `<span class="wb-ico wb-module-icon">${icon(m)}</span>`;
      return `<a class="wb-item${opens(m, cur) || (web && cur === web.id) ? " on" : ""}"${currentAttr(opens(named, cur))} ${navTarget(named)} title="${esc(label)}">
        ${iconHTML}<span>${esc(label)}${moduleKind(m)}</span>
        ${navDot(web ? [m, web] : [m])}
        ${m.kind === "web" && m.embed !== "iframe" ? `<span class="wb-out" aria-hidden="true">${ico("external-link")}</span>` : ""}
      </a>`;
    }

    // One dot for the modules behind a row: a failure in either is what it shows.
    function navDot(modules) {
      const shared = modules.filter((m) => m.share !== "off");
      const m = shared.find((x) => x.snap_err) || shared[0];
      if (!m) return "";
      const title = m.snap_err ? tx("wb.snapFailed", "存档没成功") : tx("wb.shareColon", "允许 Duomu 查看：{share}", { share: share[m.share] });
      return `<span class="wb-dot${m.snap_err ? " err" : ""}" title="${esc(title)}"></span>`;
    }

    // An extension's data and its web page share a row: the name opens the data
    // and the link beside it opens the page, or the other way round once the
    // extension has a web address of its own (open_web_first).
    function navPair(m, web, cur) {
      const [other, verb, glyph] = m.open_web_first
        ? [m, tx("wb.kindReadings", "数据"), "arrow-up-right"]
        : [web, tx("wb.openWeb", "打开网页"), web.embed === "iframe" ? "arrow-up-right" : "external-link"];
      const label = `${verb} · ${modTitle(other)}`;
      return `<div class="wb-nav-pair">${navModule({ ...m, showKind: false }, cur, web)}
        <a class="wb-pair-open"${currentAttr(cur === other.id)} ${navTarget(other)} title="${esc(label)}" aria-label="${esc(label)}">${ico(glyph)}</a></div>`;
    }

    const messageEntry = (cur, total) =>
      routeLink(messagesPath, tx("wb.pageMessages", "消息"), "message-square-text", cur === messagesPage, "", inboxCount(total));

    function moduleList(groups, cur, modules) {
      const webs = new Map(modules.map((m) => [m.id, webCompanion(modules, m)]).filter(([, web]) => web));
      const paired = new Set([...webs.values()].map((web) => web.id));
      const row = (m) => webs.has(m.id) ? navPair(m, webs.get(m.id), cur) : navModule(m, cur);
      return groups.map((group) => {
        const gTitle = grpTitle(group);
        const add = action(`data-wb-add-module data-wb-group-target="${esc(group.id)}"`, tx("wb.addToGroup", "添加到{title}", { title: gTitle }), "plus");
        return `<section>
          <div class="wb-group"><h2>${esc(gTitle)}</h2>${add}</div>
          ${group.modules.filter((m) => !paired.has(m.id)).map(row).join("")}
        </section>`;
      }).join("");
    }

    function pickerHTML(cfg, cur, actions) {
      // Both halves of a pair can be found; the inbox shortcut is the Messages jump.
      const groups = arrange({ ...cfg, modules: (cfg.modules || []).filter((m) => m.url !== "auto:inbox") });
      const results = (id, title, rows) => `<section data-wb-search-group aria-labelledby="wb-commands-${id}">
        <h2 id="wb-commands-${id}">${title}</h2>${rows.join("")}</section>`;
      const row = (title, note, search = `${title} ${note}`.trim()) =>
        `class="wb-command-row" data-wb-search-result="${esc(search)}"><span>${esc(title)}</span>${note ? `<small>${esc(note)}</small>` : ""}`;
      const command = ({ id, title, note = "", action = "" }) =>
        `<button type="button" data-wb-command="${id}"${action ? ` data-wb-command-action="${esc(action)}"` : ""} ${row(title, note)}</button>`;
      const jump = (url, title, note, attr = "", search) =>
        `<a href="${url}"${attr} ${row(title, note, search)}</a>`;
      return results("actions", tx("wb.cmdActions", "动作"), [
        ...actions.map(({ id, title, module }) => command({ id: "module", action: id, title, note: module })),
        command({ id: "ask", title: tx("wb.cmdAsk", "问 Duomu…"), note: tx("wb.cmdAssistant", "助手") }),
        command({ id: "add", title: tx("wb.addModule", "添加模块") }),
      ]) + results("jumps", tx("wb.cmdJumps", "跳转"), [
        jump(homePath, tx("wb.cmdHome", "工作台首页"), tx("wb.pageToday", "今天"), currentAttr(cur === "") + " data-wb-home"),
        jump(messagesPath, tx("wb.pageMessages", "消息"), "", currentAttr(cur === messagesPage)),
        jump(modulesPath, tx("wb.pageOverview", "概览"), "", currentAttr(isOverview(cur))),
        jump(settingsPath, tx("wb.pageSettings", "设置"), "", currentAttr(cur === "_/settings")),
        ...groups.flatMap((g) => {
          const gTitle = grpTitle(g);
          return g.modules.map((m) => {
            const mTitle = modTitle(m);
            return jump(href(m), mTitle, gTitle, currentAttr(opens(m, cur)) + linkAttr(m), [...new Set([mTitle, m.title, gTitle, g.title, moduleMeta(m)])].filter(Boolean).join(" "));
          });
        }),
      ]) + `<p class="wb-command-empty" data-wb-search-empty hidden>${tx("wb.cmdEmpty", "没有匹配，回车编辑要问 Duomu 的问题")}</p>`;
    }

    const isToday = (cur) => !cur || cur === completedTasksPage || cur.startsWith("_/item/");
    const isOverview = (cur) => cur === "_/modules" || cur === "_/overview";
    const inboxCount = (total) => `<span class="wb-nav-count" data-wb-inbox-count${total > 0 ? "" : " hidden"}>${total > 0 ? Number(total) : ""}</span>`;
    function navHTML(cfg, cur, options) {
      return `<button type="button" class="wb-item" data-wb-switch ${cfg ? "" : "disabled"}><span class="wb-ico">${ico("search")}</span><span>${tx("wb.search", "搜索")}</span>${keyboardHint}</button>
        ${routeLink(homePath, tx("wb.pageToday", "今天"), "sun", isToday(cur), "data-wb-home", `<span class="wb-nav-count" data-wb-today-count ${options.todayCount ? "" : "hidden"}>${options.todayCount || ""}</span>`)}
        ${messageEntry(cur, options.inboxUnread)}
        ${routeLink(modulesPath, tx("wb.pageOverview", "概览"), "layout-dashboard", isOverview(cur))}
        ${cfg ? moduleList(arrange(navigationConfig(cfg)), cur, cfg.modules) : ""}`;
    }

    function moduleMeta(m) {
      if (m.kind === "link") return links[m.url]?.[2] || tx("wb.srcLink", "Duomu 页面");
      if (m.kind === "extension") return tx("wb.srcExt", "来自扩展");
      return `${tx("wb.srcWeb", "网页")} · ${host(m.url)}`;
    }

    function moduleStatus(m, settings, metric) {
      if (!settings) {
        if (metric?.value == null) return "";
        return `<span class="wb-module-status" data-tone="${esc(metric.tone || "")}">${esc(moduleReading(m, metric))}</span>`;
      }
      if (m.kind === "link") return "";
      const status = [];
      if (m.share !== "off" || (settings && (m.kind === "web" || canRead(m)))) status.push(`<span title="${esc(tx("wb.shareLabel", "允许 Duomu 查看"))}">${share[m.share]}</span>`);
      if (m.sensitive) status.push(`<span>${tx("wb.sensitiveShort", "隐私")}</span>`);
      if (m.hub_login) status.push(`<span>${tx("wb.hubLoginBadge", "共用登录")}</span>`);
      if (m.snap_err) status.push(`<span class="wb-err" title="${esc(m.snap_err)}">${tx("wb.snapFailed", "存档没成功")}</span>`);
      const state = states[m.ext_view?.state];
      if (state) status.push(`<span title="${esc(state)}">${esc(state.split(/[，—]/)[0])}</span>`);
      return status.length ? `<span class="wb-module-status">${status.join("")}</span>` : "";
    }

    function groupHTML(group, settings, moduleMetrics) {
      const gTitle = grpTitle(group);
      const rows = group.modules.map((m) => {
        const mTitle = modTitle(m);
        const label = `<span class="wb-ico wb-module-icon">${icon(m)}</span>
          <span class="wb-module-copy"><span class="wb-module-title">${esc(mTitle)}${moduleKind(m)}</span>
          ${settings ? `<span class="wb-module-meta">${esc(moduleMeta(m))}</span>` : ""}</span>
          ${moduleStatus(m, settings, moduleMetrics?.[m.id])}${chevron}`;
        return settings
          ? `<button type="button" class="wb-module" data-wb-edit="${esc(m.id)}" aria-label="${esc(tx("wb.setModuleAria", "设置 {title}", { title: mTitle }))}">${label}</button>`
          : `<a class="wb-module" href="${href(m)}"${linkAttr(m)}>${label}</a>`;
      }).join("");
      return `<section class="wb-sec"><div class="wb-sec-h"><h2>${esc(gTitle)}</h2>
        ${settings ? action(`data-wb-group="${esc(group.id)}"`, tx("wb.manageGroupAria", "管理分组 {title}", { title: gTitle }), "ellipsis") : ""}</div>
        <div class="wb-module-list">${rows || `<p class="wb-empty">${tx("wb.emptyModules", "还没有模块")}</p>`}</div>
      </section>`;
    }

    const internalHref = (value) => typeof value === "string" && value.startsWith("#/") ? esc(value) : "";
    function readingHTML(metric, contents, plainTag) {
      const url = internalHref(metric.href);
      const tone = `data-tone="${esc(metric.tone || "")}"`;
      const shortcut = Object.hasOwn(links, metric.linkKey) ? ` data-wb-link="${esc(metric.linkKey)}"` : "";
      return url ? `<a ${tone} href="${url}"${shortcut}>${contents}</a>` : `<${plainTag} ${tone}>${contents}</${plainTag}>`;
    }

    function metricHTML(metric) {
      return readingHTML(metric, `<b>${esc(metric.value)}</b><span>${esc(metric.label)}</span>`, "div");
    }

    function duomuStatusHTML(state) {
      const { pending, running, href } = state || {};
      const sep = globalThis.DuomuI18n?.isEn?.() ? ", " : "，";
      const status = [
        Number.isFinite(running) ? tx("wb.duomuRunning", "正在处理 {n} 项", { n: running }) : "",
        Number.isFinite(pending) ? tx("wb.duomuPending", "待你确认 {n} 项", { n: pending }) : "",
      ].filter(Boolean).join(sep);
      if (!status) return "";
      return `<div class="wb-duomu-status"><span class="wb-duomu-pulse" aria-hidden="true"></span>
        <span>${tx("wb.duomuStatus", "Duomu {status}", { status })}</span><a href="${internalHref(href) || homePath}">${tx("wb.view", "查看")}${chevron}</a></div>`;
    }

    function formatOverviewDate() {
      const now = new Date();
      const tz = readTzKey();
      const isEn = globalThis.DuomuI18n?.isEn?.();
      return isEn
        ? getFmt("en-US", "mdw", { month: "short", day: "numeric", weekday: "short" }, tz).format(now)
        : `${now.getMonth() + 1} 月 ${now.getDate()} 日 · ${getFmt("zh-CN", "w", { weekday: "short" }, tz).format(now)}`;
    }

    function overviewHTML(groups, title, options) {
      const date = formatOverviewDate();
      if (window.duomuWorkbenchCollage?.renderOverview) {
        return window.duomuWorkbenchCollage.renderOverview({
          groups,
          title,
          dateText: date,
          options,
          state: options.collageState || {},
          esc,
          ico,
          icon,
          href,
          linkAttr,
          modTitle,
          grpTitle,
          duomuStatusHTML,
        });
      }
      const isEn = globalThis.DuomuI18n?.isEn?.();
      const sep = isEn ? ", " : "，", end = isEn ? "." : "。";
      return `<div class="wb-page wb-overview"><header class="wb-page-heading"><p class="wb-date">${date}</p><h1>${title}</h1></header>
        ${groups.map((group) => {
          const summaries = group.modules.flatMap((m) => {
            const summary = options.moduleSummaries?.[m.id];
            const text = window.duomuWorkbenchReading?.summaryText ? window.duomuWorkbenchReading.summaryText(summary) : summary?.text;
            return text && !summary.empty && !options.moduleMetrics?.[m.id]
              ? [{ kind: "status", label: modTitle(m), value: text, href: href(m) }] : [];
          });
          const readings = [...(options.metrics?.[group.id] || []), ...summaries];
          const unavailable = group.modules.filter((m) => m.kind === "extension" && states[m.ext_view?.state]).length;
          const failed = group.modules.filter((m) => m.snap_err).length;
          const status = [
            ...readings.slice(0, 3).map((reading) => readingHTML(reading, esc(`${reading.label} ${reading.value}`), "span")),
            unavailable ? tx("wb.extUnavailCount", "{n} 个扩展视图暂不可用", { n: unavailable }) : "",
            failed ? tx("wb.snapFailCount", "{n} 个快照失败", { n: failed }) : "",
          ].filter(Boolean).join(sep);
          const metrics = readings.filter((reading) => reading.kind !== "status").slice(0, 3);
          return `<section class="wb-glance"><h2>${esc(grpTitle(group))}</h2><div>
            <p class="wb-glance-lede${status ? "" : " wb-glance-empty"}">${status || tx("wb.noStatusUpdate", "暂无状态更新")}${end}</p>
            ${metrics.length ? `<div class="wb-glance-stats">${metrics.map(metricHTML).join("")}</div>` : ""}
          </div></section>`;
        }).join("") || `<p class="wb-empty">${tx("wb.emptyGroups", "还没有分组")}</p>`}
        ${duomuStatusHTML(options.collie)}</div>`;
    }

    function pageHTML(cfg, cur, options = {}) {
      if (cur === "_/settings") return `<div class="wb-page wb-manage">
        <header class="wb-page-heading"><h1>${tx("wb.pageSettings", "设置")}</h1>${openAdd()}</header>
        ${options.daySummarySupported ? (window.duomuWorkbenchTodayBrief?.modelCardHTML?.({ esc, ico }) || "") : ""}
        ${arrange(cfg).map((group) => groupHTML(group, true)).join("") || `<p class="wb-empty">${tx("wb.emptyGroups", "还没有分组")}</p>`}
        <div class="wb-foot"><button type="button" class="btn ghost" data-wb-newgroup>${ico("plus")}${tx("wb.newGroup", "新建分组")}</button></div>
      </div>`;
      if (window.duomuWorkbenchCollage?.renderOverview) {
        return overviewHTML(arrange(cfg), cur === "_/modules" ? tx("wb.pageOverview", "概览") : pages[cur], options);
      }
      const groups = arrange(navigationConfig(cfg));
      if (cur !== "_/modules") return overviewHTML(groups, pages[cur], options);
      const moduleMetrics = { ...options.moduleMetrics };
      for (const group of groups) for (const { id } of group.modules) {
        const summary = options.moduleSummaries?.[id];
        const text = window.duomuWorkbenchReading?.summaryText ? window.duomuWorkbenchReading.summaryText(summary) : summary?.text;
        if (text && !summary.empty && !moduleMetrics[id]) moduleMetrics[id] = { kind: "status", value: text };
      }
      return `${overviewHTML(groups, tx("wb.pageOverview", "概览"), options)}
        <div class="wb-page wb-mobile-modules wb-mobile-only">
          ${groups.map((group) => groupHTML(group, false, moduleMetrics)).join("")}
        </div>`;
    }

    function head(m, cur, cfg) {
      const wbTitle = tx("wb.title", "工作台");
      const title = esc(modTitle(m) || pages[cur] || wbTitle);
      $("#wb-name").innerHTML =
        `${cur ? `<a class="wb-crumb wb-desktop-only" href="#/wb" data-wb-home title="${esc(tx("wb.backHome", "回到工作台首页"))}">${wbTitle}</a>` : `<span class="wb-crumb wb-desktop-only">${wbTitle}</span>`}
          <span class="wb-sep wb-desktop-only" aria-hidden="true">/</span><span class="wb-cur wb-desktop-only">${title}</span>
          <span class="wb-cur wb-mobile-only"${m ? "" : ' role="heading" aria-level="1"'}>${title}</span>${cfg && isOverview(cur) ? `<span class="wb-mobile-only wb-head-date">${formatOverviewDate()}</span>` : ""}`;
      const web = m?.kind === "web";
      $("#wb-meta").textContent = web ? [host(m.url), m.hub_login && tx("wb.hubLoginMeta", "共用登录")].filter(Boolean).join(" · ") : "";
      const searchLabel = tx("wb.searchOrRun", "搜索或执行");
      const search = cfg ? `<button type="button" class="icon-btn wb-search" data-wb-switch aria-label="${esc(searchLabel)}" title="${esc(searchLabel)}" aria-haspopup="dialog">${ico("search")}<span>${searchLabel}</span>${keyboardHint}</button>` : "";
      const refresh = m?.embed === "iframe" || m?.kind === "extension";
      const opensWeb = web || (cfg && webCompanion(cfg.modules, m));
      const openLabel = web ? tx("wb.openInNewTab", "在新标签打开") : tx("wb.openWeb", "打开网页");
      const refreshLabel = tx("common.refresh", "刷新");
      const tool = (attrs, label) => `<button type="button" ${attrs}>${esc(label)}</button>`;
      const assistant = readable(m) ? `<button type="button" class="icon-btn wb-assist" data-wb-assist aria-label="${esc(tx("wb.askDuomu", "问 Duomu"))}" aria-haspopup="dialog" aria-controls="wb-assistant" aria-expanded="${$("#wb-assistant").open === true}">${ico("sparkles")}<span>${tx("wb.askDuomu", "问 Duomu")}</span></button>` : "";
      const menu = (label, content, mobile = false) => `<div class="menu-wrap${mobile ? " wb-mobile-only" : ""}">
        ${action('data-menu="wb-more-menu" aria-controls="wb-more-menu" aria-expanded="false"', label, "ellipsis")}
        <div class="menu" id="wb-more-menu" data-escape-menu hidden>${content}</div></div>`;
      const moduleActions = m ? `
        ${m.embed === "iframe" ? tool('data-wb-fit aria-pressed="false"', tx("wb.frameFit", "缩放到合适")) +
          tool("data-wb-full", tx("wb.frameFull", "全屏")) + tool("data-wb-frame-help", tx("wb.frameHelp", "打不开？")) : ""}
        ${refresh ? tool(web ? 'class="wb-mobile-only" data-wb-reload' : "data-wb-reload", refreshLabel) : ""}
        ${opensWeb ? tool('class="wb-mobile-only" data-wb-open', openLabel) : ""}
        ${tool(`data-wb-edit="${esc(m.id)}"`, tx("wb.pageSettings", "设置"))}` : "";
      $("#wb-acts").innerHTML = m ? `<div class="wb-head-tools wb-desktop-only">
        ${(web || canRead(m)) && m.share !== "off" ? `<button type="button" class="btn ghost wb-share" data-wb-edit="${esc(m.id)}">${tx("wb.agentReadable", "Duomu 可查看")}</button>` : ""}
        ${web ? action("data-wb-open", openLabel, "external-link")
          : opensWeb ? `<button type="button" class="icon-btn wb-open-web" data-wb-open title="${esc(openLabel)}" aria-label="${esc(openLabel)}">${ico("external-link")}<span>${esc(openLabel)}</span></button>` : ""}
        ${refresh && web ? action("data-wb-reload", refreshLabel, "refresh-cw") : ""}
        </div>${menu(tx("wb.moduleActions", "模块操作"), moduleActions)}${assistant}`
        : cur === messagesPage ? ""
        : `${search}${cfg && cur === "_/modules" ? `
          <span class="wb-mobile-only">${action("data-wb-refresh-overview", tx("common.refresh", "刷新"), "refresh-cw")}</span>
          <span class="wb-mobile-only">${action("data-wb-add-module", tx("wb.addModule", "添加模块"), "plus")}</span>
          ${menu(tx("common.more", "更多"), tool('data-wb-settings', tx("wb.pageSettings", "设置")), true)}` : ""}`;
    }

    function syncDocTitle(m, cur) {
      if (typeof document === "undefined" || typeof document.title !== "string") return;
      if ($("#v-wb")?.hidden) return; // drawn ahead of time or parked behind another tab
      const base = typeof window !== "undefined" && window.__duomuDemo
        ? tx("demo.title", "Duomu 演示")
        : tx("app.title", "Duomu");
      const wbTitle = tx("wb.title", "工作台");
      const sub = modTitle(m) || pages[cur] || wbTitle;
      const next = sub && sub !== wbTitle ? `${sub} · ${wbTitle} · ${base}` : `${wbTitle} · ${base}`;
      if (document.title !== next) document.title = next;
    }

    let shellKey;
    function update(cfg, cur, m, options = {}) {
      syncDocTitle(m, cur);
      const key = JSON.stringify([globalThis.DuomuI18n?.getLang?.() || "zh", cfg, cur, options.agenda, isOverview(cur) && formatOverviewDate()]);
      if (key === shellKey) {
        updateTodayCount(options.todayCount);
        updateInboxCount(options.inboxUnread);
        return;
      }
      shellKey = key;
      const view = $("#v-wb");
      view.classList.toggle("wb-agenda-open", !!options.agenda);
      view.classList.toggle("wb-messages-open", cur === messagesPage);
      view.classList.toggle("wb-on-page", !!m);
      view.classList.toggle("wb-settings", cur === "_/settings");
      view.classList.toggle("wb-overview-route", cur === "_/overview");
      const brandMark = $("#v-wb .wb-brand .wb-mark");
      if (brandMark && window.duomuWorkbenchCollage?.PAW_SVG && brandMark.dataset.paw !== "1") {
        brandMark.dataset.paw = "1";
        brandMark.innerHTML = window.duomuWorkbenchCollage.PAW_SVG(18);
      }
      $("#wb-nav").innerHTML = navHTML(cfg, cur, options);
      $("#wb-side-foot").innerHTML = routeLink(settingsPath, tx("wb.pageSettings", "设置"), "settings-2", cur === "_/settings");
      $("#wb-tabs").innerHTML = routeLink(homePath, tx("wb.pageToday", "今天"), "sun", isToday(cur), "data-wb-home") +
        messageEntry(cur, options.inboxUnread) +
        routeLink(modulesPath, tx("wb.pageModules", "模块"), "layout-dashboard", !!m || isOverview(cur) || cur === "_/settings") +
        routeLink(duomuMainRoute.home, "Duomu", "wb-duomu", false, "data-wb-exit");
      head(m, cur, cfg);
    }

    function updateTodayCount(total) {
      const badge = $("#wb-nav [data-wb-today-count]");
      if (badge) setCount(badge, total);
    }

    function setCount(badge, total) {
      const text = total ? String(total) : "";
      if (badge.textContent !== text) badge.textContent = text;
      if (badge.hidden !== !total) badge.hidden = !total;
    }

    function updateInboxCount(unread) {
      for (const badge of document.querySelectorAll("#v-wb [data-wb-inbox-count]")) setCount(badge, unread);
    }

    return { update, updateTodayCount, updateInboxCount, pickerHTML, pageHTML };
  }

  // Finds rows in the search dialog that pickerHTML draws.
  function bindSearch(switcher, { enabled, open, ask, command }) {
    const query = switcher.querySelector("#wb-module-query"), body = switcher.querySelector("#wb-mobile-nav");
    let visible = [], selected = 0;
    function highlight(index, scroll = false) {
      visible[selected]?.classList.remove("is-current");
      selected = index;
      visible[selected]?.classList.add("is-current");
      if (scroll) visible[selected]?.scrollIntoView({ block: "nearest" });
    }
    function filter() {
      const text = query.value.trim().toLocaleLowerCase();
      for (const result of visible) result.classList.remove("is-current");
      visible = [];
      for (const result of body.querySelectorAll("[data-wb-search-result]")) {
        result.hidden = !result.dataset.wbSearchResult.toLocaleLowerCase().includes(text);
        if (!result.hidden) visible.push(result);
      }
      for (const group of switcher.querySelectorAll("[data-wb-search-group]")) {
        group.hidden = !group.querySelector("[data-wb-search-result]:not([hidden])");
      }
      body.querySelector("[data-wb-search-empty]").hidden = visible.length > 0;
      highlight(0);
      body.scrollTop = 0;
    }
    query.addEventListener("input", filter);
    query.addEventListener("keydown", (e) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        if (!visible.length) return;
        e.preventDefault();
        highlight((selected + (e.key === "ArrowDown" ? 1 : -1) + visible.length) % visible.length, true);
      } else if (e.key === "Enter") {
        e.preventDefault();
        if (visible.length) visible[selected].click();
        else if (query.value.trim()) {
          switcher.close();
          ask(query.value.trim());
        }
      }
    });
    switcher.addEventListener("click", (e) => {
      if (e.target === switcher || e.target.closest("[data-wb-close-switcher]")) { switcher.close(); return; }
      const row = e.target.closest("[data-wb-search-result]");
      if (!row || e.button || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
      switcher.close();
      if (row.hasAttribute("data-wb-command")) command(row, query.value.trim());
    });
    document.addEventListener("keydown", (e) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.repeat || e.altKey || !enabled()) return;
      const cmd = !e.shiftKey && (e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k";
      if (cmd && switcher.open) { e.preventDefault(); switcher.close(); return; }
      if (document.querySelector("dialog:modal")) return;
      const typing = document.activeElement?.closest('input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"]');
      if (!cmd && (e.key !== "/" || e.metaKey || e.ctrlKey || typing)) return;
      e.preventDefault();
      open();
    });
    return {
      open(html) { if (switcher.open) return; body.innerHTML = html; query.value = ""; filter(); switcher.showModal(); query.focus(); },
      refreshLang(html) { if (!switcher.open) return; body.innerHTML = html; filter(); },
    };
  }

  window.duomuWorkbenchShell = { inboxPath, messagesPage, messagesPath, completedTasksPage, completedTasksPath, modulesPath, hostedPages, hostedAt, pages, shell, webCompanion, bindSearch };
})();
