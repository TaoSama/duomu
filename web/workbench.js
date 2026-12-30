// The workbench (工作台): pages the human pins, grouped in a navigation of
// its own. A web page is embedded when its site allows it, else it is a card
// that opens a new tab; a shortcut opens one of Duomu's own pages. Each
// module says what it gives agents: nothing, a read on demand, or a daily
// snapshot the dream turns into memory (workbench.go).
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  // Shortcut targets → [view, tab, i18nKey, zhLabel]; the hub keeps the same list (wbLinks).
  const LINK_DEFS = {
    "auto:inbox": ["auto", "inbox", "wb.linkAutoInbox", "自动化 · 收件箱"],
    "auto:events": ["auto", "events", "wb.linkAutoEvents", "自动化 · 事件"],
    "auto:timers": ["auto", "timers", "wb.linkAutoTimers", "自动化 · 定时"],
    "auto:memory": ["auto", "memory", "wb.linkAutoMemory", "自动化 · 记忆"],
    "auto:hooks": ["auto", "hooks", "wb.linkAutoHooks", "自动化 · 接入"],
    "devices:machines": ["devices", "machines", "wb.linkDevMachines", "设备 · 电脑"],
    "devices:connect": ["devices", "connect", "wb.linkDevConnect", "设备 · 连接"],
  };
  const LINKS = new Proxy(LINK_DEFS, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        const [view, tab, key, zh] = target[prop];
        return [view, tab, tx(key, zh)];
      }
      return target[prop];
    },
  });
  const SHARE_DEFS = {
    off: ["wb.shareOff", "不允许"],
    read: ["wb.shareRead", "需要时查看"],
    keep: ["wb.shareKeep", "每天存档"],
  };
  const SHARE = new Proxy(SHARE_DEFS, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return tx(target[prop][0], target[prop][1]);
      }
      return target[prop];
    },
  });
  const SHARE_HINT_DEFS = {
    off: ["wb.shareHintOff", "Duomu 看不到"],
    read: ["wb.shareHintRead", "你问到时，Duomu 会去看"],
    keep: ["wb.shareHintKeep", "每天存一份，重要的会记住"],
  };
  const shareHint = (k) => SHARE_HINT_DEFS[k] ? tx(SHARE_HINT_DEFS[k][0], SHARE_HINT_DEFS[k][1]) : "";
  const ID_RE = /^[a-z0-9][a-z0-9-]{0,31}$/;
  const FRAME_SANDBOX = "allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-downloads";
  const FRAME_ALLOW = "geolocation; clipboard-write; fullscreen";
  const DEFAULT_ICON = { web: "🌐", link: "↗" };
  const LINK_ICON = {
    "auto:inbox": "inbox",
    "auto:events": "zap",
    "auto:timers": "alarm-clock",
    "auto:memory": "brain",
    "auto:hooks": "webhook",
    "devices:machines": "monitor",
    "devices:connect": "smartphone",
  };
  // Legacy emojis saved by earlier defaultWBConfig() are drawn with Lucide
  // line icons so built-in shortcuts match the rest of the interface.
  const LEGACY_LINK_EMOJI = { "auto:inbox": "📥", "auto:timers": "⏰", "auto:memory": "🧠", "devices:machines": "🖥" };
  // arrange lists the groups in order, each with its modules in order.
  function arrange(cfg) {
    const groups = (cfg.groups || []).map((g) => ({ ...g, modules: [] }));
    const byId = new Map(groups.map((g) => [g.id, g]));
    for (const m of cfg.modules || []) (byId.get(m.group) || groups[0])?.modules.push(m);
    return groups;
  }

  // Keep companion modules in settings and resolve their direct links by
  // the original module ID. Remove only their duplicate navigation entries.
  function navigationConfig(cfg) {
    const modules = cfg.modules || [];
    const companions = new Set(modules.map((m) => m.open_web_id).filter(Boolean));
    const overview = modules.find((m) => m.kind === "extension" && m.extension === "homeassistant:overview" && !m.open_web_id);
    const titleKey = (m) => m.title.trim().toLowerCase();
    const sameTitleWeb = (m) => overview && m.kind === "web" && titleKey(m) === titleKey(overview);
    const needsKind = modules.some(sameTitleWeb);
    return { ...cfg, modules: modules.filter((m) => m.url !== "auto:inbox" && !companions.has(m.id))
      .map((m) => needsKind && (m === overview || sameTitleWeb(m)) ? { ...m, showKind: true } : m) };
  }

  // freeId makes an id for a new module or group from a URL's host or a
  // title, unused among taken.
  function freeId(seed, taken, fallback = "m") {
    let base = "";
    try { base = new URL(seed).hostname.split(".")[0]; } catch { base = String(seed || ""); }
    base = base.toLowerCase().replace(/[^a-z0-9-]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 24);
    if (!ID_RE.test(base)) base = fallback;
    let id = base, n = 2;
    while (taken.has(id)) id = `${base}-${n++}`;
    return id;
  }

  // shift moves module id one place within its group (dir -1 or 1).
  function shift(cfg, id, dir) {
    const mods = cfg.modules, i = mods.findIndex((m) => m.id === id);
    if (i < 0) return cfg;
    for (let j = i + dir; j >= 0 && j < mods.length; j += dir) {
      if (mods[j].group === mods[i].group) { [mods[i], mods[j]] = [mods[j], mods[i]]; break; }
    }
    return cfg;
  }

  const host = (u) => { try { return new URL(u).host; } catch { return ""; } };

  // A module's icon and destination, shared with surfaces that point back to
  // a module (the knowledge archive's sources).
  const ico = (name, fb = "") => window.duomuIcons?.svg(name) || fb;
  const isLegacyLinkIcon = (m) => m?.kind === "link" && (!m.icon || m.icon === LEGACY_LINK_EMOJI[m.url]);
  function moduleIcon(m, esc) {
    if (isLegacyLinkIcon(m)) return ico(LINK_ICON[m.url] || "layout-dashboard", esc(DEFAULT_ICON.link));
    if (!m.icon && m.kind === "extension") return ico("layout-dashboard", "▦");
    if (!m.icon && m.kind === "web") return ico("globe", esc(DEFAULT_ICON.web));
    return esc(m.icon || DEFAULT_ICON[m.kind] || "•");
  }
  const moduleHref = (m) => m.kind !== "link" ? "#/wb/" + encodeURIComponent(m.id)
    : m.url === "auto:inbox" ? window.duomuWorkbenchShell.messagesPath
      : window.duomuWorkbenchShell.hostedPages[m.url]?.path || "#/" + (LINKS[m.url]?.[0] || "collie");

  function mount(app) {
    const { toast, esc, ask, openLink } = app;
    const api = (path, options) => app.api(path, { ...options, hub: false });
    const busy = app.busy || (() => {});
    const goHome = app.goHome || ((replace) => { if (replace) location.replace("#/wb"); else location.hash = "#/wb"; });
    const $ = (s) => document.querySelector(s);
    let cfg = null, cur = "", seq = 0, frame = null, settingsModelCard = null, focusBriefModel = false, coldView, saving = false, loadErr = null;
    function renderLoadError(focusRetry = false) {
      const main = $("#wb-main");
      if (!main) return;
      const msg = loadErr && globalThis.DuomuI18n?.localizeServerText
        ? globalThis.DuomuI18n.localizeServerText(loadErr)
        : (loadErr || "");
      main._key = "";
      main.innerHTML = `<div class="card load-err"><div class="skel-err"><p class="ext-warn bad">${esc(msg)}</p><button type="button" class="btn small" data-wb-retry>${tx("auto.retry", "重试")}</button></div></div>`;
      if (focusRetry) main.querySelector("[data-wb-retry]")?.focus({ preventScroll: true });
    }
    let agendaRAF = 0, activeIdx = null, pendingScroll = null;
    let viewReady = false, userScrolled = false, programmaticScrollActual = null;
    const HERO_STORAGE_KEY = "duomu.wbHeroId";
    const readHeroId = () => { try { return localStorage.getItem(HERO_STORAGE_KEY) || ""; } catch { return ""; } };
    const writeHeroId = (id) => { try { if (id) localStorage.setItem(HERO_STORAGE_KEY, id); else localStorage.removeItem(HERO_STORAGE_KEY); } catch {} };
    const collageState = { groupFilter: "all", peekModId: "", heroId: readHeroId() };
    let collageActionPending = false;
    let collageActionController = null;
    let collageActionModId = "";
    function cancelCollageAction() {
      collageActionController?.abort();
      collageActionController = null;
      collageActionPending = false;
      collageActionModId = "";
      const dlg = $("#wb-confirm");
      if (dlg?.open) dlg.close();
    }
    const scrollByIdx = new Map();
    const scrollByRoute = new Map();
    const readTzKey = () => {
      let iana = "";
      try { iana = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
      const winter = new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset();
      const summer = new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset();
      return `${iana}|${winter}|${summer}|${new Date().getTimezoneOffset()}`;
    };
    const currentHistoryIdx = () => (typeof history !== "undefined" && typeof history?.state?.duomuIdx === "number" ? history.state.duomuIdx : null);
    function cancelAgendaRAF() {
      if (agendaRAF && typeof cancelAnimationFrame === "function") cancelAnimationFrame(agendaRAF);
      agendaRAF = 0;
    }
    function storeScrollSnapshot(snap) {
      if (!snap) return;
      if (activeIdx !== null) scrollByIdx.set(activeIdx, snap);
      scrollByRoute.set(snap.route, snap);
    }
    function saveCurrentScroll() {
      const main = $("#wb-main");
      if (!main || (!main._key && !main._wbPage)) return;
      if (cur === messagesPage) return;
      if (!viewReady || (!onAgenda() && pendingScroll && pendingScroll.route === cur && !userScrolled)) {
        if (pendingScroll && pendingScroll.route === cur) storeScrollSnapshot(pendingScroll);
        return;
      }
      const snap = onAgenda()
        ? { route: cur, agenda: agenda.captureState?.() || null }
        : { route: cur, scrollTop: main.scrollTop || 0 };
      storeScrollSnapshot(snap);
    }
    function resolveSavedScroll(id, explicitSaved) {
      if (explicitSaved && typeof explicitSaved === "object") return explicitSaved;
      const idx = currentHistoryIdx();
      if (idx !== null) {
        const byIdx = scrollByIdx.get(idx);
        if (byIdx && byIdx.route === id) return byIdx;
      }
      const byRoute = scrollByRoute.get(id);
      return byRoute && byRoute.route === id ? byRoute : null;
    }
    function applyPendingScroll(main) {
      if (!pendingScroll || !main || onAgenda() || userScrolled) return;
      if (!Number.isFinite(pendingScroll.scrollTop)) return;
      main.scrollTop = pendingScroll.scrollTop;
      programmaticScrollActual = main.scrollTop;
    }
    const wbMainEl = $("#wb-main");
    wbMainEl?.addEventListener?.("click", (e) => {
      const link = e.target?.closest?.("a[data-wb-brief-config]");
      if (link && String(link.getAttribute("href") || "").startsWith("#/wb/_/settings")) {
        focusBriefModel = true;
      }
    });
    const markUserScroll = () => {
      userScrolled = true;
      pendingScroll = null;
      programmaticScrollActual = null;
    };
    wbMainEl?.addEventListener?.("wheel", markUserScroll, { passive: true });
    wbMainEl?.addEventListener?.("touchstart", markUserScroll, { passive: true });
    wbMainEl?.addEventListener?.("pointerdown", markUserScroll, { passive: true });
    wbMainEl?.addEventListener?.("scroll", () => {
      const top = wbMainEl.scrollTop || 0;
      if (programmaticScrollActual !== null && Math.abs(top - programmaticScrollActual) <= 2) return;
      if (!viewReady && pendingScroll) return;
      markUserScroll();
    }, { passive: true });
    const { messagesPage, completedTasksPage, hostedPages, pages, shell } = window.duomuWorkbenchShell;
    const views = window.duomuWorkbenchViews.mount({ api, esc, ico, card: (id) => cards.get(id) });
    const switcher = $("#wb-switcher");
    $("#wb-switcher [data-wb-close-switcher]").innerHTML = ico("x");
    const canRead = (m) => m?.ext_view?.capabilities?.includes("read");
    const readable = (m) => !!(m?.feed || (canRead(m) && m.ext_view.state === "ready"));
    async function load() {
      cfg = await api("/api/wb");
      return cfg;
    }
    const mod = (id) => cfg?.modules.find((m) => m.id === id);
    const icon = (m) => moduleIcon(m, esc);
    const href = moduleHref;
    const linkAttr = (m) => m.kind === "link" && !href(m).startsWith("#/wb/") ? ` data-wb-link="${esc(m.url)}"` : "";
    const layout = shell({ $, esc, ico, icon, href, linkAttr, host, arrange, navigationConfig, share: SHARE, links: LINKS, states: views.states, canRead, readable });
    const detailID = () => cur.match(/^_\/item\/([a-z0-9-]+)$/)?.[1] || "";
    const onAgenda = () => !cur || !!detailID() || cur === completedTasksPage;
    // The page is drawn by the app beside this navigation, not in #wb-main.
    const isHosted = () => Object.values(hostedPages).some(({ page }) => page === cur);
    const isOverview = () => cur === "_/modules" || cur === "_/overview";
    const overviewSummaries = () => !cur || cur === completedTasksPage; // the overview has its cards
    const rawSnapshot = app.agenda || (() => ({}));
    const readouts = window.duomuWorkbenchReadouts.mount({
      api, snapshot: rawSnapshot, load: app.load, isToday: onAgenda, onChange: () => { if (cfg) render(); },
    });
    const cards = window.duomuWorkbenchCards.mount({
      api,
      onChange() {
        if (!cfg) return;
        if (isOverview()) render();
        else drawFrameFigures();
        views.redraw();
      },
    });
    // The figures above an embedded page. The frame below must not be
    // touched: it would load again.
    function drawFrameFigures() {
      const m = mod(cur), strip = $("#wb-main .wb-frame-figures");
      if (!m || !strip) return;
      const C = window.duomuWorkbenchCards, R = window.duomuWorkbenchReading, card = cards.get(m.id);
      const shown = card && card.state !== "unset" && card.state !== "loading";
      const html = shown ? R.figuresHTML(card.metrics, esc) + C.stateHTML(C.cardState(m, card, { here: true }), esc) : "";
      if (strip._html !== html) strip.innerHTML = strip._html = html;
      strip.hidden = !shown;
    }
    const syncCards = () => { if (isOverview() || mod(cur) && mod(cur).kind !== "link") void cards.open(); else cards.stop(); };
    const agendaInputs = () => ({ ...(app.agendaInputs || rawSnapshot)(), triageReview: review.state() });
    const inboxUnread = () => readouts.inboxUnread(app.inbox ? app.inbox() : rawSnapshot().inbox);
    const snapshot = () => {
      const state = { ...rawSnapshot(readouts.workerProgress()), triageReview: review.state() };
      return { ...state, ...readouts.project(cfg, state) };
    };
    const agendaAPI = (path, options) => path === "/api/super/timers" && app.load ? app.load("timers") : api(path, options);
    const agenda = window.duomuWorkbenchToday.mount({
      api: agendaAPI, esc, ico, toast, snapshot, arrange, href, linkAttr,
      completedTasks: app.completedTasks, loadCompletedTasks: app.loadCompletedTasks, openTaskFile: app.openTaskFile,
      capture: app.todayCapture || null, dialogCard: app.dialogCard,
    });
    const review = window.duomuWorkbenchTools.mount({
      api, $, esc, ico, toast, ask, busy, share: SHARE, viewport: app.narrowViewport,
      storage: app.review, decisions: app.decisions, item: (id) => agenda.prepare(agendaInputs(), false).items.pending.get(id),
      module: () => mod(cur), readable, route: () => cur, active: (id) => id === detailID(), goHome, refresh: runRefreshAgenda,
      read: (id, signal) => api(`/api/super/wb/read/${encodeURIComponent(id)}?human=1`, { signal }),
      send: (m, text) => api("/api/super/say", { body: { text: `来自工作台「${m.title}」的数据：\n\n${text}` } }),
      confirm: views.confirm,
    });
    function updateShell(m, todayCount, unread) {
      review.syncPage(readable(m) ? m : null);
      $("#v-wb").classList.toggle("wb-triage-open", !!detailID());
      layout.update(cfg, cur, m, { agenda: onAgenda(), todayCount, inboxUnread: unread });
    }
    // A module kept by the hub opens through a ticket (workbench_proxy.go):
    // the frame, or a new tab, gets its address when it opens.
    async function enterURL(m) { return (await api("/api/wb/enter", { body: { id: m.id } })).url; }
    async function openTab(m) {
      if (!m.hub_login) { window.open(m.url, "_blank", "noopener,noreferrer"); return; }
      const w = window.open("", "_blank"); // before the await, or it counts as a popup
      // Blocked: the module page has the button, and that button then opens the site right here.
      if (!w && cur !== m.id) { location.hash = moduleHref(m); return; }
      if (w) w.opener = null;
      try { (w || window).location = await enterURL(m); } catch (err) { w?.close(); toast(err.message, "attn"); }
    }

    function pageHTML(m) {
      if (m.embed === "iframe") return views.frameHTML(m, FRAME_SANDBOX, FRAME_ALLOW);
      let iana = "";
      try { iana = new Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch {}
      const tz = `${iana}|${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
      const locale = globalThis.DuomuI18n?.locale?.() || "";
      if (!pageHTML._fmt || pageHTML._locale !== locale || pageHTML._tz !== tz) {
        pageHTML._locale = locale;
        pageHTML._tz = tz;
        pageHTML._fmt = new Intl.DateTimeFormat(locale || undefined, {
          year: "numeric", month: "numeric", day: "numeric",
          hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
        });
      }
      const snap = m.snap_at ? tx("wb.lastSnap", "{time} 存过", { time: pageHTML._fmt.format(new Date(m.snap_at)) }) : "";
      return `<div class="wb-link-card">
        <div class="wb-web-icon">${icon(m)}</div><h1>${esc(m.title)}</h1>
        <p class="muted">${tx("wb.newTabCardDesc", "{host} 只能在新标签打开", { host: esc(host(m.url)) })}</p>
        <button type="button" class="btn primary" data-wb-open>${tx("wb.openInNewTabBtn", "在新标签打开")}</button>
        <div class="wb-frame-figures" hidden></div>
        <p class="muted wb-share-line">${tx("wb.shareColon", "允许 Duomu 查看：{share}", { share: SHARE[m.share] })}${snap ? " · " + esc(snap) : ""}${m.snap_err ? ` · <span class="wb-err">${esc(m.snap_err)}</span>` : ""}</p></div>`;
    }

    function render(prefetched = null) {
      const page = pages[cur], m = mod(cur);
      const today = onAgenda();
      if (!today && !page && (!m || m.kind === "link")) { goHome(true); return; }
      const overview = isOverview();
      const data = today || overview ? snapshot() : null;
      const prepared = agenda.prepare(data || agendaInputs(), today);
      updateShell(m, prepared.items.active, data ? data.inbox.unread : inboxUnread());
      const main = $("#wb-main");
      if (cur === messagesPage || isHosted()) {
        if (main._key !== cur) { unmountView(); main.replaceChildren(); main._key = cur; }
        return;
      }
      if (today) {
        let restoreAgenda = null;
        const routeChanged = main._key !== "agenda" || main._wbPage !== cur || main._wbIdx !== activeIdx;
        if (main._key !== "agenda") {
          unmountView();
          main._key = "agenda";
          main.scrollTop = 0;
        }
        if (routeChanged && pendingScroll?.agenda) {
          restoreAgenda = pendingScroll.agenda;
          pendingScroll = null;
        }
        main._wbPage = cur;
        main._wbIdx = activeIdx;
        viewReady = true;
        agenda.show(main, cfg && navigationConfig(cfg), detailID(), cur === completedTasksPage, prepared, restoreAgenda);
        return;
      }
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const tz = readTzKey();
      const daySummarySupported = Number.isFinite(agendaInputs().day_summary_rev);
      const key = m ? JSON.stringify([lang, tz, m]) : JSON.stringify([lang, tz, cur, cur === "_/settings" && daySummarySupported, cfg, overview && [collageState, data.linkFigures, data.collie, data.moduleViews, cards.all(), Math.floor(Date.now() / 60_000)]]);
      if (main._key === key) {
        if (cur === "_/settings" && focusBriefModel) {
          focusBriefModel = false;
          pendingScroll = null;
          main.scrollTop = 0;
          main.querySelector("#wb-brief-model-card")?.scrollIntoView?.({ block: "start" });
        } else if (viewReady && pendingScroll) {
          applyPendingScroll(main);
        }
        return;
      }
      const keepScroll = main._wbPage === cur && viewReady;
      const preservedTop = keepScroll ? main.scrollTop : 0;
      const sameOverviewRedraw = overview && keepScroll && main._wbPage === cur;
      if (collageActionController && (!overview || (collageActionModId && !mod(collageActionModId)))) {
        cancelCollageAction();
      }
      const draftBriefModel = (cur === "_/settings" && main._wbPage === "_/settings")
        ? settingsModelCard?.captureDraft?.() || null
        : null;
      if (!sameOverviewRedraw) unmountView();
      main._key = key;
      main._wbPage = cur;
      main._wbIdx = activeIdx;
      if (m?.kind === "extension") {
        viewReady = false;
        const routeForExt = cur;
        views.showExtension(m, main, prefetched, (state, view) => {
          if (cur !== routeForExt) return;
          if (state === "loading" && !view) {
            viewReady = false;
            return;
          }
          viewReady = true;
          if ((state === "ready" || !!view) && pendingScroll) {
            applyPendingScroll(main);
            if (typeof requestAnimationFrame === "function") requestAnimationFrame(() => applyPendingScroll(main));
          }
        });
        if (!viewReady && !pendingScroll) main.scrollTop = 0;
      } else {
        const controls = () => [...main.querySelectorAll("a, button")];
        const focused = sameOverviewRedraw ? controls().indexOf(document.activeElement) : -1;
        main.innerHTML = m ? pageHTML(m) : layout.pageHTML(cfg, cur, { ...(data || {}), collageState, cards: cards.get, daySummarySupported });
        if (focused >= 0) controls()[focused]?.focus({ preventScroll: true });
        if (cur === "_/settings" && daySummarySupported) {
          settingsModelCard = window.duomuWorkbenchTodayBrief?.mountModelCard?.(main, {
            api, toast, syncPick: app.syncPick, esc,
            initialDraft: draftBriefModel,
            onSaved: () => agenda.invalidateBrief?.(),
          }) || null;
        }
        if (m?.embed === "iframe") frame = views.mountFrame(main, m, enterURL, {
          fitButton: () => $("#wb-acts [data-wb-fit]"),
          menuButton: () => $("#wb-acts [data-menu]"),
          trackOverlay: app.trackOverlay, untrackOverlay: app.untrackOverlay,
        });
        if (m) drawFrameFigures();
        viewReady = true;
        if (cur === "_/settings" && focusBriefModel) {
          focusBriefModel = false;
          pendingScroll = null;
          main.scrollTop = 0;
          main.querySelector("#wb-brief-model-card")?.scrollIntoView?.({ block: "start" });
        } else if (pendingScroll) {
          applyPendingScroll(main);
          if (typeof requestAnimationFrame === "function") requestAnimationFrame(() => applyPendingScroll(main));
        } else if (keepScroll) {
          main.scrollTop = preservedTop;
        } else {
          main.scrollTop = 0;
        }
      }
    }
    function unmountView() {
      agenda.hide();
      frame?.close();
      frame = null;
      settingsModelCard?.destroy();
      settingsModelCard = null;
      views.hideExtension();
    }

    async function open(id, saved = null) {
      const rawId = id || "";
      const isBriefSettingsTarget = rawId.startsWith("_/settings#") || rawId.startsWith("_/settings?");
      const nextCur = isBriefSettingsTarget ? "_/settings" : rawId;
      if (isBriefSettingsTarget) focusBriefModel = true;
      if (nextCur !== cur) cancelCollageAction();
      if (switcher.open) switcher.close();
      add.close();
      review.closeSnooze();
      cancelAgendaRAF();
      saveCurrentScroll();
      const previous = cur;
      cur = nextCur;
      activeIdx = currentHistoryIdx();
      userScrolled = false;
      programmaticScrollActual = null;
      pendingScroll = focusBriefModel ? null : resolveSavedScroll(cur, saved);
      const mine = ++seq;
      const restoreRetryFocus = !!document.activeElement?.closest?.("#wb-main [data-wb-retry]");
      loadErr = null;
      coldView?.controller.abort();
      coldView = null;
      let prefetched;
      const renderedConfig = cfg && (onAgenda() || pages[cur] || mod(cur)) ? JSON.stringify(cfg) : null;
      if (renderedConfig !== null) render();
      else {
        viewReady = false;
        unmountView();
        updateShell(null, agenda.prepare(agendaInputs(), false).items.active, inboxUnread());
        $("#wb-main")._key = "";
        $("#wb-main").innerHTML = `<p class="panel-intro">${tx("wb.loading", "正在打开…")}</p>`;
        // Extension routes carry a distinct ID, so the view can load while
        // the list still resolves its title, permissions and navigation.
        if (/^ext-[a-f0-9]{28}$/.test(cur)) prefetched = coldView = views.prefetch(cur);
      }
      try {
        const briefPrefetch = onAgenda() ? agenda.prefetchBrief?.() : null;
        const next = await api("/api/wb");
        if (briefPrefetch) {
          await (typeof setTimeout === "function"
            ? Promise.race([briefPrefetch.catch(() => {}), new Promise((r) => setTimeout(r, 80))])
            : briefPrefetch.catch(() => {}));
        }
        if (mine === seq) {
          loadErr = null;
          cfg = next;
          syncCards();
          if (onAgenda() || isOverview()) readouts.open(isOverview() ? cfg : navigationConfig(cfg), overviewSummaries());
          else readouts.close();
          const use = prefetched && mod(cur)?.kind === "extension";
          if (!use) prefetched?.controller.abort();
          if (previous !== cur || renderedConfig !== JSON.stringify(next)) render(use ? prefetched : null);
        }
      } catch (err) {
        prefetched?.controller.abort();
        if (mine === seq) {
          loadErr = err?.message || "";
          review.syncPage(null);
          unmountView();
          if (isHosted()) toast(loadErr, "attn");
          else renderLoadError(restoreRetryFocus);
        }
      } finally {
        if (coldView === prefetched) coldView = null;
      }
    }
    function close() {
      cancelCollageAction();
      cancelAgendaRAF();
      saveCurrentScroll();
      seq++;
      cur = "";
      loadErr = null;
      activeIdx = null;
      pendingScroll = null;
      viewReady = false;
      userScrolled = false;
      programmaticScrollActual = null;
      coldView?.controller.abort();
      coldView = null;
      if (switcher.open) switcher.close();
      add.close();
      review.close();
      readouts.close();
      cards.stop();
      unmountView();
      const main = $("#wb-main");
      main.innerHTML = ""; main._key = ""; main._wbPage = ""; // let an embedded page go
    }

    // Leaves today's page drawn behind another phone tab; false when the page
    // is not in the plain state that can be kept.
    function park() {
      if (!cfg || cur || $("#wb-main")._key !== "agenda" || !agenda.park()) return false;
      cancelCollageAction();
      if (agendaRAF) runRefreshAgenda(); // due this frame, and the page is about to be kept as it is
      saveCurrentScroll();
      seq++;
      activeIdx = null;
      if (switcher.open) switcher.close();
      add.close();
      review.close();
      readouts.pause();
      cards.stop();
      return true;
    }
    function resume() {
      agenda.resume();
      return open("");
    }

    async function save(next, purge = [], redraw = true) {
      if (saving) throw new Error(tx("wb.savingBusy", "正在保存，稍等一下"));
      saving = true;
      try {
        cfg = await api("/api/wb", { body: { groups: next.groups, modules: next.modules, purge } });
        $("#wb-main")._key = "";
        if (redraw) render();
        syncCards(); // a new source is read at once
      } finally { saving = false; }
    }
    const clone = () => ({
      groups: cfg.groups.map((g) => ({ ...g })),
      modules: cfg.modules.map(({ has_token, cookies, snap_at, snap_err, ext_view, title_override, open_web_id, ...m }) =>
        m.kind === "extension" ? { ...m, title: title_override || "", icon: "" } : m),
    });
    const add = window.duomuWorkbenchAdd.mount({
      $, esc, ico, links: LINKS, config: () => cfg, clone, save, freeId, href, toast,
      editWeb: (group, resume) => editor.editModule(null, group, resume),
    });
    const editor = window.duomuWorkbenchEdit.mount({
      $, api, esc, ask, toast, busy, host, canRead, isLegacyLinkIcon,
      config: () => cfg, mod, clone, save, load, render, readCards: syncCards, goHome, freeId, shift,
      openAdd: (group, tab) => add.open(group, tab), cur: () => cur, shareHint,
    });

    async function groupMenu(gid) {
      const g = cfg.groups.find((x) => x.id === gid);
      const name = await ask({ title: tx("wb.groupPrompt", "分组名（清空则删除这个空分组）"), value: g.title, ok: tx("common.save", "保存") });
      if (name === null) return;
      const next = clone();
      if (!name.trim()) {
        if (next.modules.some((m) => m.group === gid)) { toast(tx("wb.groupNotEmpty", "分组里还有模块，先移走它们"), "attn"); return; }
        next.groups = next.groups.filter((x) => x.id !== gid);
      } else next.groups.find((x) => x.id === gid).title = name.trim();
      await save(next);
    }
    async function newGroup() {
      const name = await ask({ title: tx("wb.newGroupTitle", "新分组"), value: "", ok: tx("wb.create", "创建") });
      if (!name?.trim()) return;
      const next = clone();
      next.groups.push({ id: freeId(name, new Set(next.groups.map((g) => g.id)), "g"), title: name.trim() });
      await save(next);
    }

    const guard = (fn) => async (...a) => {
      try { await fn(...a); } catch (err) {
        toast(err.message, "attn");
      }
    };
    const openPalette = () => cfg && palette.open(layout.pickerHTML(cfg, cur, views.paletteActions()));
    const askDuomu = guard(review.openAssistant);
    // A question typed in the palette goes on as the assistant's unsent text.
    const askTyped = (query) => {
      void askDuomu(query);
      if (query) $("#wb-assistant-question").dispatchEvent(new Event("input", { bubbles: true }));
    };
    const palette = window.duomuWorkbenchTools.bindSearch(switcher, {
      enabled: () => !!cfg && !!$("#v-wb:not([hidden])"), open: openPalette,
      ask: askTyped,
      command(button, query) {
        const { wbCommand, wbCommandAction } = button.dataset;
        if (wbCommand === "ask") askTyped(query);
        else if (wbCommand === "add") add.open();
        else if (wbCommand === "module" && !views.paletteAction(wbCommandAction)) toast(tx("wb.actionUnavail", "这个操作现在不能用"), "attn");
      },
    });
    async function runCollageAction(button) {
      const modId = button.dataset.wbCollageMod;
      const actionId = button.dataset.wbCollageAction;
      const m = mod(modId);
      const dlg = $("#wb-confirm");
      if (!m || !actionId || button.disabled || collageActionPending || dlg?.open) return;
      const mySeq = seq;
      const myRoute = cur;
      const isStillValid = () => mySeq === seq && cur === myRoute && isOverview() && !$("#v-wb")?.hidden && !!mod(modId);
      const ctrl = new AbortController();
      collageActionController = ctrl;
      collageActionPending = true;
      collageActionModId = modId;
      busy(button, true);
      try {
        const path = `/api/wb/${encodeURIComponent(m.id)}`;
        const preview = await api(path + "/prepare", { body: { action: actionId }, signal: ctrl.signal });
        if (ctrl.signal.aborted || !isStillValid()) return;
        const confirmed = await views.confirm(preview.title, preview.detail, tx("wb.confirmExec", "确认执行"));
        if (!confirmed || ctrl.signal.aborted || !isStillValid()) return;
        const result = await api(path + "/execute", { body: { ticket: preview.ticket }, signal: ctrl.signal });
        if (ctrl.signal.aborted || !isStillValid()) return;
        if (result?.message) toast(result.message);
        await Promise.all([readouts.refreshModule?.(m.id), cards.refresh()]);
      } catch (err) {
        if (err?.name === "AbortError" || ctrl.signal.aborted || !isStillValid()) return;
        throw err;
      } finally {
        if (collageActionController === ctrl) {
          collageActionController = null;
          collageActionPending = false;
          collageActionModId = "";
        }
        busy(button, false);
      }
    }

    function revealPeekPanel() {
      const main = $("#wb-main");
      const panel = main?.querySelector("[data-wb-peek-panel]");
      if (!main || !panel) return;
      const mainRect = main.getBoundingClientRect();
      const panelRect = panel.getBoundingClientRect();
      if (panelRect.top < mainRect.top + 8) {
        main.scrollTop = Math.max(0, main.scrollTop + (panelRect.top - mainRect.top) - 12);
      } else if (panelRect.bottom > mainRect.bottom - 12) {
        const delta = panelRect.bottom - mainRect.bottom + 16;
        const maxDelta = Math.max(0, panelRect.top - mainRect.top - 12);
        main.scrollTop += Math.min(delta, maxDelta);
      }
      panel.focus?.({ preventScroll: true });
    }

    function cycleHero() {
      if (!cfg) return;
      const primary = (cfg.modules || []).filter((m) => {
        if (m.kind === "link") return false;
        if (collageState.groupFilter === "agent") return m.share !== "off";
        if (collageState.groupFilter !== "all") return m.group === collageState.groupFilter;
        return true;
      });
      if (primary.length < 2) return;
      const curIdx = Math.max(0, primary.findIndex((m) => m.id === collageState.heroId));
      const next = primary[(curIdx + 1) % primary.length];
      collageState.heroId = next.id;
      if (collageState.peekModId) collageState.peekModId = next.id;
      writeHeroId(next.id);
      render();
      if (collageState.peekModId) revealPeekPanel();
    }

    function handleClick(e) {
      if (e.target.closest("[data-ta-dismiss], [data-resource-dismiss], [data-ta-snooze-open], [data-ta-pick], [data-ta-snooze-cancel], [data-resource-mute], [data-ta-reconnect], [data-ta-router-restart]")) {
        app.onAlertAction?.(e);
        return;
      }
      if (e.target.closest("[data-wb-retry]")) { guard(() => open(cur))(); return; }
      if (e.target.closest("[data-wb-switch]")) { openPalette(); return; }
      const filterBtn = e.target.closest("[data-wb-filter-group]");
      if (filterBtn) {
        collageState.groupFilter = filterBtn.dataset.wbFilterGroup || "all";
        collageState.peekModId = "";
        render();
        return;
      }
      const peekBtn = e.target.closest("[data-wb-peek]");
      if (peekBtn) {
        const id = peekBtn.dataset.wbPeek || "";
        const opening = collageState.peekModId !== id && !!id;
        collageState.peekModId = opening ? id : "";
        render();
        if (opening) revealPeekPanel();
        return;
      }
      const pinBtn = e.target.closest("[data-wb-pin-hero]");
      if (pinBtn) {
        collageState.heroId = pinBtn.dataset.wbPinHero || "";
        if (collageState.peekModId) collageState.peekModId = collageState.heroId;
        writeHeroId(collageState.heroId);
        render();
        if (collageState.peekModId) revealPeekPanel();
        return;
      }
      if (e.target.closest("[data-wb-cycle-hero]")) {
        cycleHero();
        return;
      }
      const openModBtn = e.target.closest("[data-wb-open-mod]");
      if (openModBtn) {
        if (openModBtn.matches("a")) {
          if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
          e.preventDefault();
        }
        const target = mod(openModBtn.dataset.wbOpenMod);
        if (target?.kind === "web") openTab(target);
        return;
      }
      const collageAct = e.target.closest("[data-wb-collage-action]");
      if (collageAct) {
        guard(runCollageAction)(collageAct);
        return;
      }
      const collageAsk = e.target.closest("[data-wb-collage-ask]");
      if (collageAsk) {
        const m = mod(collageAsk.dataset.wbCollageAsk);
        askDuomu(m ? tx("wb.assistantSummarize", "总结一下{title}", { title: m.title }) : "");
        return;
      }
      const refreshOverview = e.target.closest("[data-wb-refresh-overview]");
      if (refreshOverview) {
        if (!refreshOverview.hasAttribute("aria-busy")) guard(async () => {
          busy(refreshOverview, true);
          try { await Promise.all([readouts.refreshAll?.(), cards.refresh()]); } finally { busy(refreshOverview, false); }
        })();
        return;
      }
      const cardRetry = e.target.closest("[data-wb-card-retry]");
      if (cardRetry) {
        if (!cardRetry.hasAttribute("aria-busy")) guard(async () => {
          busy(cardRetry, true);
          try { await cards.refresh(); } finally { busy(cardRetry, false); }
        })();
        return;
      }
      const addModule = e.target.closest("[data-wb-add-module]");
      if (addModule) { add.open(addModule.dataset.wbGroupTarget); return; }
      const refresh = e.target.closest("[data-wb-refresh-messages]");
      if (refresh) {
        if (!refresh.hasAttribute("aria-busy")) guard(async () => {
          busy(refresh, true);
          try { await app.refreshMessages(); } finally { busy(refresh, false); }
        })();
        return;
      }
      const triage = e.target.closest("[data-wb-triage-action]");
      if (triage) { guard(review.handleReview)(triage); return; }
      if (e.target.closest("[data-wb-assist]")) { guard(review.toggleAssistant)(); return; }
      const action = e.target.closest("[data-wb-action]");
      if (action) { views.action(action); return; }
      const home = e.target.closest("[data-wb-home]");
      if (home) {
        if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        goHome(false, home.hasAttribute("data-wb-module-back"));
        return;
      }
      if (e.target.closest("[data-wb-settings]")) {
        $("#wb-acts [data-menu][aria-expanded='true']")?.click();
        location.hash = "#/wb/_/settings";
        return;
      }
      const t = e.target.closest("[data-wb-link],[data-wb-exit],[data-wb-edit],[data-wb-group],[data-wb-newgroup],[data-wb-send],[data-wb-reload],[data-wb-open],[data-wb-fit],[data-wb-full],[data-wb-frame-help]");
      if (!t || (t.hasAttribute("data-wb-exit") && (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey))) return;
      e.preventDefault();
      if (t.getAttribute("aria-disabled") === "true") return;
      if (t.dataset.wbLink) openLink(LINKS[t.dataset.wbLink]);
      else if (t.hasAttribute("data-wb-exit")) app.exit();
      else if (t.dataset.wbEdit) editor.editModule(mod(t.dataset.wbEdit), "", false, t.dataset.wbField);
      else if (t.dataset.wbGroup) guard(groupMenu)(t.dataset.wbGroup);
      else if (t.hasAttribute("data-wb-newgroup")) guard(newGroup)();
      else if (t.hasAttribute("data-wb-send")) guard(review.sendCurrent)();
      else if (t.hasAttribute("data-wb-open")) {
        const current = mod(cur);
        const web = current?.kind === "web" ? current : mod(current?.open_web_id);
        if (web?.kind === "web") openTab(web);
      } else if (t.hasAttribute("data-wb-fit")) frame?.fit();
      else if (t.hasAttribute("data-wb-full")) frame?.fullscreen();
      else if (t.hasAttribute("data-wb-frame-help")) frame?.help();
      else if (t.hasAttribute("data-wb-reload")) {
        if (mod(cur)?.kind === "extension") views.reload();
        else frame?.reload();
      }
    }
    $("#v-wb").addEventListener("click", handleClick);
    switcher.addEventListener("click", handleClick);
    function reset() {
      close();
      agenda.resetCapture?.();
      scrollByIdx.clear();
      scrollByRoute.clear();
      cfg = null;
      cards.reset();
      views.clearCache();
    }
    function runRefreshAgenda() {
      cancelAgendaRAF();
      if (cfg && (isOverview() || cur === "_/settings")) { render(); return; }
      const today = onAgenda();
      const prepared = agenda.prepare(today ? snapshot() : agendaInputs(), today);
      layout.updateTodayCount(prepared.items.active);
      if (today) agenda.refresh(prepared);
    }
    function refreshAgenda() {
      if (typeof requestAnimationFrame !== "function") { runRefreshAgenda(); return; }
      if (agendaRAF) return;
      agendaRAF = requestAnimationFrame(() => {
        agendaRAF = 0;
        runRefreshAgenda();
      });
    }
    function refreshTimers() {
      readouts.refreshTimers?.();
      if (onAgenda()) agenda.reloadTimers?.();
      else if (cfg && isOverview()) render();
    }
    function refreshInboxCount() {
      layout.updateInboxCount(inboxUnread());
      if (onAgenda()) agenda.refresh();
    }
    function refreshForLang() {
      if (cfg) {
        const main = $("#wb-main");
        if (main) main._key = "";
        render();
        views.refreshLang?.();
        palette.refreshLang?.(layout.pickerHTML(cfg, cur, views.paletteActions()));
        const mySeq = seq;
        const myRoute = cur;
        if (!$("#v-wb")?.hidden) {
          void api("/api/wb").then((next) => {
            if (!next || mySeq !== seq || myRoute !== cur || $("#v-wb")?.hidden) return;
            cfg = next;
            const m = $("#wb-main");
            if (m) m._key = "";
            syncCards();
            if (onAgenda() || isOverview()) {
              void readouts.open(isOverview() ? cfg : navigationConfig(cfg), overviewSummaries(), { force: true });
            }
            render();
            palette.refreshLang?.(layout.pickerHTML(cfg, cur, views.paletteActions()));
          }).catch(() => {});
        }
      } else if (loadErr !== null && !$("#v-wb")?.hidden) {
        renderLoadError(!!document.activeElement?.closest?.("#wb-main [data-wb-retry]"));
      }
      editor.refreshLang?.();
      add.refreshLang?.();
      review.refreshLang?.();
    }
    return { open, close, park, resume, redraw: runRefreshAgenda, reset, clearAnswers: review.clearAnswers, current: () => cur, refreshAgenda, refreshTimers, refreshInboxCount, refreshForLang };
  }

  window.duomuWorkbench = { arrange, navigationConfig, freeId, shift, mount, moduleIcon, moduleHref, LINKS, SHARE };
})();
