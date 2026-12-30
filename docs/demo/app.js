duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get dropSnap() { return dropSnap; },
    get knownShareTargets() { return knownShareTargets; }, set knownShareTargets(value) { knownShareTargets = value; },
    get shareHostDown() { return shareHostDown; },
    get rememberShareTargets() { return rememberShareTargets; },
    get sharePicker() { return sharePicker; },
    get boot() { return boot; },
    get bootGeneration() { return bootSeq; },
    get retryBoot() { return retryBoot; },
    get resumeBoot() { return resumeBoot; },
    get cancelBootRetry() { return cancelBootRetry; },
  };

  // ───────────────────────────── viewport (mobile keyboard)
  // The app fills the visible area: its height shrinks above the keyboard, and
  // it follows the visible area when the browser scrolls the page for it.
  const isDuomuViewer = (el) => el.matches("#v-duomu > .viewer");
  const translatedApp = matchMedia("(pointer: coarse)");
  let viewportState, viewportScheduled = false;
  function setVH() {
    const v = window.visualViewport;
    const height = v?.height ?? innerHeight;
    const top = Math.max(0, v?.offsetTop ?? 0);
    const width = innerWidth;
    const active = typeof document !== "undefined" ? document.activeElement : null;
    const editing = !!active && active !== document.body && active !== document.documentElement && (
      active.isContentEditable
      || (active.tagName === "TEXTAREA" && !active.readOnly && !active.disabled)
      || (active.tagName === "INPUT" && !active.readOnly && !active.disabled && !["button", "submit", "reset", "checkbox", "radio", "file", "range", "color", "hidden"].includes((active.type || "text").toLowerCase()))
    );
    const maxHForW = setVH._maxH || (setVH._maxH = new Map());
    const wKey = Math.round(width);
    // Track baseline full height per width so Android resizes-content keyboard shrink
    // is distinguished from a non-editing short viewport.
    if (!editing || !maxHForW.has(wKey) || height > maxHForW.get(wKey)) {
      maxHForW.set(wKey, Math.max(maxHForW.get(wKey) || 0, innerHeight, height));
    }
    // Pinch zoom also shrinks the visual viewport.
    const vvShrink = !!v && v.scale < 1.05 && innerHeight - height > 120;
    const layoutShrink = editing && (!v || v.scale < 1.05) && maxHForW.has(wKey) && maxHForW.get(wKey) - height > 120;
    const kb = editing ? (vvShrink || layoutShrink) : vvShrink;
    const previous = viewportState;
    if (previous?.height === height && previous.top === top && previous.width === width && previous.kb === kb) return;
    viewportState = { height, top, width, kb };

    const root = document.documentElement;
    if (previous?.height !== height) root.style.setProperty("--vh", height + "px");
    if (previous?.top !== top) root.style.setProperty("--vtop", top + "px");
    const kbChanged = previous?.kb !== kb;
    if (kbChanged) root.classList.toggle("kb-open", kb);
    if ((kbChanged ? kb : editing && previous?.height !== height) && active?.closest?.(".auto-body, .composer, dialog")) {
      requestAnimationFrame(() => active.scrollIntoView?.({ block: "nearest" }));
    }
    shared.mainChatScroll?.viewportChanged();
    // Size changes pin chat and terminal scrollers through the resize observers.
    // Only visible overlays need to read geometry after the viewport write.
    shared.optCompose?.onViewportResize?.();
    if (shared.$("#toasts")?.childElementCount) shared.syncToastPos();
    if (shared.attachOpen) shared.positionAttach();
  }
  function scheduleVH() {
    if (viewportScheduled) return;
    viewportScheduled = true;
    requestAnimationFrame(() => {
      viewportScheduled = false;
      setVH();
    });
  }
  window.visualViewport?.addEventListener("resize", scheduleVH);
  window.visualViewport?.addEventListener("scroll", scheduleVH);
  addEventListener("resize", scheduleVH);
  document.addEventListener?.("focusin", scheduleVH);
  document.addEventListener?.("focusout", scheduleVH);
  setVH();

  // A keyboard or a growing composer can shrink the scroller. Compare the
  // scroller's top edge relative to the translated app and batch scroll writes.
  const pinObs = new ResizeObserver((entries) => {
    const shift = translatedApp.matches ? viewportState.top : 0;
    const writes = [];
    for (const { target: el, contentRect: r } of entries) {
      const isDuomu = isDuomuViewer(el);
      if (isDuomu) continue; // mainChatScroll owns every main-chat scroll write
      const was = el._pinH, wasTop = el._pinTop;
      const top = r.height > 0 ? el.getBoundingClientRect().top - shift : null;
      el._pinH = r.height;
      el._pinTop = top;
      if (!(was > 0 && r.height > 0) || shared.optCompose?.suppressesPin?.()) continue;
      const { scrollHeight, scrollTop } = el;
      // A resize can land before the scroll event that updates _atBottom.
      const atBottom = el._atBottom || scrollHeight - scrollTop - was <= shared.AT_BOTTOM_PX;
      if (atBottom) {
        if (r.height < was) writes.push([el, scrollHeight, false]);
      } else if (wasTop != null && top !== wasTop) {
        writes.push([el, Math.max(0, scrollTop + top - wasTop), true]);
      }
    }
    for (const [el, top, preserve] of writes) {
      if (preserve) shared.markProgrammaticScroll();
      el.scrollTop = top;
    }
  });
  (0, shared.$$)(".viewer, #log, #screen").forEach((el) => {
    el._atBottom = true;
    el.addEventListener("scroll", () => { el._atBottom = el.scrollHeight - el.scrollTop - el.clientHeight <= shared.AT_BOTTOM_PX; }, { passive: true });
    pinObs.observe(el);
  });
  // iOS only shrinks visualViewport when the keyboard opens. Dragging past a
  // scroller's edge then pans that viewport and shakes the fixed chrome. While
  // kb-open, cancel the over-edge move only once every scrollable ancestor on
  // the gesture chain is at its edge; an ancestor that can still scroll keeps
  // the normal chaining. The main Duomu viewer is owned by mainChatScroll and
  // is excluded.
  const KB_EDGE_LOCK_PX = 8;
  const KB_EDGE_AT_PX = 1;
  function kbEdgeIsScrollable(el) {
    if (!el) return false;
    // Older WebKit can report a Text node (nodeType 3) as the event target;
    // getComputedStyle on it throws, so skip non-elements. The chain walk
    // continues through parentElement, which Text nodes also have.
    if (typeof el.nodeType === "number" && el.nodeType !== 1) return false;
    if (typeof getComputedStyle !== "function") return false;
    const overflowY = getComputedStyle(el).overflowY;
    return overflowY === "auto" || overflowY === "scroll";
  }
  function kbEdgeCanMove(el, direction) {
    if (!kbEdgeIsScrollable(el)) return false;
    if (direction < 0) return el.scrollTop > KB_EDGE_AT_PX;
    return el.scrollHeight - el.scrollTop - el.clientHeight > KB_EDGE_AT_PX;
  }
  // Whether no scrollable element between the touch target and root can still
  // consume the gesture in `direction` (-1 toward top, +1 toward bottom).
  function kbEdgeChainExhausted(target, root, direction) {
    let node = target;
    let sawScroller = false;
    while (node && node !== root) {
      if (kbEdgeIsScrollable(node)) {
        sawScroller = true;
        if (kbEdgeCanMove(node, direction)) return false;
      }
      node = node.parentElement;
    }
    if (root && kbEdgeIsScrollable(root)) {
      sawScroller = true;
      if (kbEdgeCanMove(root, direction)) return false;
    }
    return sawScroller;
  }
  function installKeyboardEdgeGuard() {
    const keyboardOpen = () => document.documentElement.classList.contains("kb-open");
    // #screen stays a root even though, once xterm mounts, ensureTerm installs a
    // capture-phase touchmove stopper on it: that stopPropagation truncates this
    // bubble-phase guard for terminal gestures, which are then owned by the
    // terminal's own capture scroll handler and native scrolling plus
    // overscroll-behavior. Before xterm mounts (lazy vendor script or a failed
    // load) the stopper is absent and #screen is still a possible edge surface.
    const roots = (0, shared.$$)(".viewer, #log, #screen")
      .filter((el) => !(el.closest && el.closest("#v-duomu")));
    for (const root of roots) {
      let x0 = 0, y0 = 0, axis = null;
      root.addEventListener("touchstart", (e) => {
        if (e.touches.length !== 1) { axis = "x"; return; }
        ({ clientX: x0, clientY: y0 } = e.touches[0]);
        axis = null;
      }, { passive: true });
      root.addEventListener("touchmove", (e) => {
        if (!keyboardOpen() || e.touches.length !== 1 || axis === "x") return;
        const touch = e.touches[0];
        if (!axis) {
          if (Math.hypot(touch.clientX - x0, touch.clientY - y0) < KB_EDGE_LOCK_PX) return;
          axis = Math.abs(touch.clientY - y0) > Math.abs(touch.clientX - x0) ? "y" : "x";
          if (axis === "x") return;
        }
        const dy = y0 - touch.clientY;
        y0 = touch.clientY;
        if (!dy) return;
        const direction = dy > 0 ? 1 : -1;
        if (kbEdgeChainExhausted(e.target, root, direction) && e.cancelable) e.preventDefault();
      }, { passive: false });
    }
  }
  installKeyboardEdgeGuard();
  const toastObs = new ResizeObserver(() => {
    if ((0, shared.$)("#toasts")?.childElementCount) (0, shared.syncToastPos)();
  });
  (0, shared.$$)(".composer, .main, .side-foot").forEach((el) => toastObs.observe(el));

  // ───────────────────────────── boot
  function stripLarkJumpParams() {
    if (!location.search) return;
    const q = new URLSearchParams(location.search);
    let dirty = false;
    for (const k of ["lk_mobile_jump_to_browser", "lk_jump_to_browser"]) {
      if (q.has(k)) { q.delete(k); dirty = true; }
    }
    if (!dirty) return;
    const rest = q.toString();
    history.replaceState(history.state, "", location.pathname + (rest ? "?" + rest : "") + location.hash);
  }
  // ───────────────────────────── launch snapshot
  // What this device showed last (sidebar, the Duomu conversation), so a
  // launch draws it at once while the hub, a few hundred milliseconds away,
  // fills in what changed. Only a signed-in page writes it; signing out or
  // being turned away drops it, along with the service worker's copy of the
  // app (sw.js) on sign-out. Other hubs' tokens are not kept.
  // Bump SNAP_VERSION when what saveSnap stores changes shape.
  const SNAP_KEY = "snap", SNAP_VERSION = 1, SNAP_ENTRIES = 80;
  const validPaneState = (s) => !!s && typeof s === "object" && Array.isArray(s.agents) && Array.isArray(s.shells);
  function saveSnap() {
    if (!shared.booted || (typeof shared.authChanged === "function" && shared.authChanged()) || (0, shared.$)("#app").hidden || shared.localState === shared.initialPaneState || !validPaneState(shared.localState)) return;
    const entries = shared.sup.entries.slice(-SNAP_ENTRIES);
    shared.store.set(SNAP_KEY, { v: SNAP_VERSION,
      sup: { ...shared.sup, read: shared.superRead.read, entries, earlier: shared.sup.earlier || entries.length < shared.sup.entries.length },
      local: shared.localState, remote: [...shared.remote].map(([k, r]) => [k, r.state]), ext:shared.ext, hist:shared.hist, marks:shared.marks, auto: shared.autoData });
  }
  function loadSnap() {
    const v = shared.store.get(SNAP_KEY, null);
    // Once accounts have ids, a snapshot without one may be somebody else's.
    const ownerless = !shared.store.get("account", "") && !!shared.store.get("drafts-adopter", "");
    if (v?.v !== SNAP_VERSION || !validPaneState(v.local) || ownerless) {
      if (v != null) shared.store.del(SNAP_KEY);
      return false;
    }
    shared.sup = (0, shared.normSup)(v.sup && typeof v.sup === "object" ? v.sup : {}, { live: false });
    shared.superRead.receive(shared.sup.read);
    (0, shared.$)("#nav-wb").hidden = !(0, shared.wbOn)();
    for (const [k, st] of Array.isArray(v.remote) ? v.remote : []) if (validPaneState(st)) shared.remote.set(k, { state: st });
    (0, shared.setLocalState)(v.local);
    shared.ext = Array.isArray(v.ext) ? v.ext : []; shared.hist = Array.isArray(v.hist) ? v.hist : [];
    shared.marks = v.marks && typeof v.marks === "object" ? v.marks : {};
    shared.autoData = v.auto && typeof v.auto === "object" ? v.auto : {};
    duomuExt.learn(shared.autoData.ext);
    duomuExt.learn(shared.autoData.inbox);
    return true;
  }
  async function dropSnap(all) {
    shared.store.del(SNAP_KEY);
    (0, shared.clearOfflineCache)();
    shared.olderPrefetch.cancel();
    shared.inboxOlderPrefetch.cancel();
    shared.devSeq++;
    shared.lastDevices = shared.deviceListRequest = shared.browserCodeRequest = null;
    shared.browserCodeError = false;
    shared.pairing = { browser: null, machine: null };
    if ((0, shared.workbenchInbox)() && !(0, shared.$)("#wb-messages").hidden) {
      (0, shared.closeInboxConv)(true, false);
      (0, shared.closeWorkbenchInbox)();
      (0, shared.$)("#wb-messages-overview").replaceChildren();
      (0, shared.$)("#wb-messages-overview")._markup = "";
    }
    shared.workbench.reset();
    shared.inboxPreload.reset();
    shared.inboxDetails.clear();
    shared.inboxLoading = null;
    shared.inboxDetail = shared.inboxPreview = null;
    (0, shared.invalidateAuto)("inbox");
    shared.inboxWindow?.reset();
    if (!("caches" in window)) return;
    try {
      for (const k of await caches.keys()) if (all ? (k.startsWith("duomu-") || k.startsWith("collie-")) : (k === shared.IMG_CACHE || k === "collie-img")) await caches.delete(k);
    } catch (err) { console.warn("clearing the app cache:", err); }
  }
  document.addEventListener("visibilitychange", () => { if (document.hidden) saveSnap(); });
  addEventListener("pagehide", saveSnap);
  function showApp() {
    cancelBootRetry();
    bootState = "done";
    bootRetryAttempt = 0;
    (0, shared.setBootScreen)?.("hidden");
    (0, shared.setLoginError)?.(null);
    (0, shared.$)("#login").hidden = true;
    (0, shared.$)("#app").hidden = false;
    (0, shared.applySendShortcut)();
    (0, shared.applyMode)();
    shared.booted = false;
    if (shared.activeInboxLink) (0, shared.endInboxLink)();
    shared.view = undefined;
    // Give a fresh delivery link a chat page to return to. A phone opened
    // straight into another view gets the session list underneath, or the
    // module list when that view is open inside the workbench.
    const deep = location.hash;
    const delivery = duomuTaskDelivery.deliveryLink.test(deep);
    if ((delivery || (0, shared.narrow)()) && typeof history.state?.duomuIdx !== "number" && deep.length > 2) {
      const parent = delivery ? duomuMainRoute.home : shared.hostedRoute(deep) ? window.duomuWorkbenchShell.modulesPath : "#/";
      // A page inside Integrations goes back to Integrations first.
      const steps = [parent, ...(deep.startsWith("#/auto/hooks/") ? ["#/auto/hooks"] : []), (0, shared.normHash)(deep)];
      history.replaceState({ duomuIdx: 0 }, "", parent);
      shared.navTrail.clear();
      steps.forEach((hash, i) => {
        if (i) history.pushState({ duomuIdx: i, duomuPrev: steps[i - 1] }, "", i === steps.length - 1 ? deep : hash);
        shared.navTrail.set(i, hash);
      });
      shared.navCur = steps.length - 1;
      shared.navHash = steps.at(-1);
    }
    (0, shared.route)();
    (0, shared.renderSessions)();
    if (typeof shared.renderResourceAlerts === "function") shared.renderResourceAlerts();
    if (typeof shared.syncDockBadge === "function") shared.syncDockBadge({ force: true });
    shared.booted = true;
  }
  // The installed app (index.html links the manifest; the demo doesn't).
  let swRegistered = false;
  function registerSW() {
    if (swRegistered || !("serviceWorker" in navigator) || !isSecureContext || !(0, shared.$)('link[rel="manifest"]')) return;
    swRegistered = true;
    const sw = navigator.serviceWorker;
    let controller = sw.controller;
    sw.addEventListener("message", (e) => {
      if (e.data?.type === "web-build" && e.source === sw.controller && e.source?.state === "activated") {
        (0, shared.noteControllerBuild)(e.source, e.data.build);
      }
    });
    sw.addEventListener("controllerchange", () => {
      const worker = sw.controller;
      if (!worker || worker === controller) return;
      const replacedController = !!controller;
      controller = worker;
      const offer = () => {
        if (worker !== controller || worker.state !== "activated") return;
        worker.postMessage({ type: "get-web-build" });
        if (replacedController) (0, shared.offerReload)();
      };
      if (worker.state === "activated") offer();
      else worker.addEventListener("statechange", offer, { once: true });
    });
    // Defer build offers while the browser reports its existing registration.
    (0, shared.setSWRegistration)(undefined);
    sw.register("/sw.js").then((registration) => {
      (0, shared.setSWRegistration)(registration || null);
      // An existing registration can be reused without checking the network.
      if (registration?.active) return registration.update();
    }, (err) => {
      (0, shared.setSWRegistration)(null);
      throw err;
    }).catch((err) => console.warn("service worker:", err));
  }

  // Offline hosts stop returning their panes. Keep their last known rows in
  // the picker so a missing connection is visible and can explain itself.
  let knownShareTargets = shared.store.get("share-targets", []);
  let knownShareTargetsJSON = JSON.stringify(knownShareTargets);
  const shareHostDown = (id) => {
    const m = (shared.state.machines || []).find((x) => x.id === id);
    return m ? m.online === false || (m.local && shared.state.ok === false)
      : (0, shared.hubSuffix)(id) ? !shared.remote.get((0, shared.hubSuffix)(id).slice(1))?.online : !id && shared.state.ok === false;
  };
  function rememberShareTargets(rows) {
    if ((0, shared.$)("#app").hidden) return;
    const external = new Map(shared.ext.map((e) => [e.id, e]));
    const eligible = rows.filter((r) => r.kind && r.src !== "hist" &&
      (r.src === "pane" || external.get(r.id)?.can_send || shareHostDown(r.machine)));
    const fresh = eligible.map(({ id, src, name, kind, machine, cwd, projectDir, projectPath, surface, bucket, human, rank, t, pinned, presentation }) =>
      ({ id, src, name, kind, machine, cwd, projectDir, projectPath, surface, bucket, human, rank, pinned, t: Number(t) || 0, worker: presentation.owned }));
    const loaded = (r) => {
      const hub = (0, shared.hubSuffix)(r.machine).slice(1), remoteHub = shared.remote.get(hub);
      if (!hub) return r.src === "ext" ? shared.localExtReady : shared.localShareStateReady;
      return r.src === "ext" ? remoteHub?.extReady : remoteHub?.online;
    };
    const present = new Set(fresh.map((r) => r.src + ":" + r.id));
    const retained = knownShareTargets.filter((r) => {
      const hub = (0, shared.hubSuffix)(r.machine).slice(1);
      if (hub && shared.shareHubsReady && !shared.hubs.some((h) => h.key === hub)) return false;
      return !present.has(r.src + ":" + r.id) && (!loaded(r) || shareHostDown(r.machine));
    });
    const combined = [...fresh, ...retained];
    const combinedJSON = JSON.stringify(combined);
    if (combinedJSON !== knownShareTargetsJSON) {
      knownShareTargets = combined;
      knownShareTargetsJSON = combinedJSON;
      shared.store.set("share-targets", combined);
    }
  }
  const shareForm = (row) => (0, shared.$)(row.src === "pane" ? "#composer" : "#x-composer");
  const shareTargetLive = (row) => row.src === "ext" ? shared.ext.some((e) => e.id === row.id && e.can_send) : !!(0, shared.find)(row.id);
  const shareGroups = () => {
    const main = (0, shared.mainChatTarget)();
    const mainGroup = { rows: [{
      src: "collie", name: main.name, href: main.hash, sub: main.sub,
      draft: main.form._draftInfo(main.scope, main.node),
    }] };
    const sendable = new Set(shared.ext.filter((e) => e.can_send).map((e) => e.id));
    const panes = new Set([...shared.state.agents, ...shared.state.shells].map((a) => a.pane_id));
    const targets = knownShareTargets.filter((row) => shareHostDown(row.machine) ||
      (row.src === "ext" ? sendable : panes).has(row.id));
    const groups = (0, shared.sideGroups)(targets, "all").map((g) => ({
      ...g, rows: g.rows.map((r) => {
        const computer = (0, shared.machineName)(r.machine), kind = shared.KIND_LABEL[r.kind] || r.kind;
        const home = (shared.state.machines || []).find((m) => m.id === r.machine)?.home;
        const displayDir = home && r.cwd?.startsWith(home + "/") ? "~" + r.cwd.slice(home.length) : (0, shared.tilde)(r.cwd);
        return {
          ...r, computer, kind, displayDir, project: g.label, offline: shareHostDown(r.machine),
          href: "#/" + (r.src === "pane" ? "p/" : "x/") + encodeURIComponent(r.id),
          presentation: shared.sideByRow.get(r.id)?.presentation,
          draft: shareForm(r)._draftInfo(r.id, r.machine),
        };
      }),
    }));
    return [mainGroup, ...groups];
  };
  const openShareTarget = async (row, text, files) => {
    if (row.src === "collie") await (0, shared.loadTargetDefault)();
    else if (shareHostDown(row.machine) || !shareTargetLive(row)) throw new Error(globalThis.DuomuI18n?.t("share.targetChanged") ?? "分享会话已变更");
    (0, shared.replaceHash)(row.href);
    (0, shared.route)();
    if (row.src === "pane" && (0, shared.curMode)() !== "chat") (0, shared.setMode)("chat");
    if (row.src === "collie" && typeof shared.optCompose !== "undefined" && shared.optCompose?.isLinked?.("main")) shared.optCompose.unlink("share");
    const { form, node } = row.src === "collie" ? (0, shared.mainChatTarget)() : { form: shareForm(row), node: row.machine };
    const merged = await form._appendShare(text, files, node);
    const box = (0, shared.$)(".cbox", form);
    box.classList.add("sh-merged");
    if (files.length) (0, shared.$$)(".files .file", form).slice(-files.length).forEach((f) => f.classList.add("sh-new"));
    setTimeout(() => box.classList.remove("sh-merged"), 1600);
    return merged;
  };
  function shareRowHTML(row, { selected, unavailable, same, nameHTML, sub, end }) {
    const presentation = row.src === "collie"
      ? { name: row.name, navIcon: (0, shared.$)("#nav-duomu .nav-ico").outerHTML }
      : row.presentation || { name: row.name, owned: row.worker, glyph: (0, shared.sessionGlyph)((0, shared.shortKind)(row.kind), row.surface) };
    const attrs = ` data-share-target="${(0, shared.esc)(row.href)}" aria-pressed="${selected}"${unavailable ? ' aria-disabled="true"' : ""}${same ? " data-same-name" : ""}`;
    return (0, shared.sessionRowHTML)(presentation, { attrs, active: selected, nameHTML, sub, end });
  }
  const sharePicker = duomuShare.createPicker({
    dialog: (0, shared.$)("#share-sheet"), esc:shared.esc, ico:shared.ico, fmtSize:shared.fmtSize, groups: shareGroups, renderRow: shareRowHTML, groupTitle: shared.sessionGroupTitle,
    defaultTarget: duomuMainRoute.home,
    draftSession: () => shared.draftSession,
    recent: () => shared.store.get("share-recent", shared.store.get("last", "")),
    openTarget: openShareTarget, toast:shared.toast, leave: () => { (0, shared.replaceHash)((0, shared.narrow)() ? "#/" : duomuMainRoute.home); if (!(0, shared.$)("#app").hidden) (0, shared.route)(); },
  });

  (0, shared.onDraftChange)((change) => {
    if (change.key == null) {
      shared.workbench.clearAnswers();
      shared.draftsSignedOut = true;
      shared.signOutVersion++;
      shared.draftNotice++;
      shared.draftIndex.clear();
      shared.missingSince.clear();
      shared.nextDraftPrune = Infinity;
      knownShareTargets = [];
      knownShareTargetsJSON = "[]";
      (0, shared.$)("#app").hidden = true;
      sharePicker.clear();
      (0, shared.resetHeaderStatus)?.();
      (0, shared.showLogin)();
    } else void (0, shared.receiveDraftIndexChange)(change);
  });

  let bootSeq = 0, bootState = "idle", bootRetryTimer = 0, bootRetryAttempt = 0, bootAttemptCtrl = null;
  const BOOT_RETRY_DELAYS = [1500, 3000, 6000, 12000, 20000];
  const BOOT_SESSION_TIMEOUT_MS = 8000;
  const BOOT_STEP_TIMEOUT_MS = 6000;
  let booting = false;
  globalThis.addEventListener?.("storage", (e) => {
    if (e.key === "duomu.auth-gen" && booting && (0, shared.$)("#login").hidden) shared.startOver();
  });
  function abortBootAttempt() {
    if (bootAttemptCtrl) {
      bootAttemptCtrl.abort();
      bootAttemptCtrl = null;
    }
  }
  function cancelBootRetry() {
    if (bootRetryTimer) {
      clearTimeout(bootRetryTimer);
      bootRetryTimer = 0;
    }
  }
  function scheduleBootRetry(reason) {
    cancelBootRetry();
    const offline = typeof navigator !== "undefined" && navigator.onLine === false;
    if (offline) {
      bootState = "offline";
      if (typeof shared.setBootScreen === "function") (0, shared.setBootScreen)("offline", reason);
      return;
    }
    if (bootRetryAttempt < BOOT_RETRY_DELAYS.length) {
      const delay = BOOT_RETRY_DELAYS[bootRetryAttempt++];
      bootState = "retrying";
      if (typeof shared.setBootScreen === "function") (0, shared.setBootScreen)("retrying", reason);
      bootRetryTimer = setTimeout(() => {
        bootRetryTimer = 0;
        if (bootState === "retrying") boot();
      }, delay);
      return;
    }
    bootState = "failed";
    if (typeof shared.setBootScreen === "function") (0, shared.setBootScreen)("failed", reason);
  }
  function retryBoot() {
    cancelBootRetry();
    bootRetryAttempt = 0;
    return boot();
  }
  function resumeBoot() {
    if (bootState === "loading") return true;
    if (bootState === "retrying" || bootState === "offline" || bootState === "failed") {
      cancelBootRetry();
      bootRetryAttempt = 0;
      boot();
      return true;
    }
    return false;
  }

  async function boot() {
    const signing = shared.signOutVersion;
    // All this run asks for and draws belongs to the sign-in of this moment.
    if (globalThis.duomuEarlyAPI?.stale()) (0, shared.dropEarly)();
    if (typeof shared.holdAuthGen === "function") shared.holdAuthGen();
    const runId = typeof bootSeq === "number" ? ++bootSeq : 0;
    const stillCurrent = () => signing === shared.signOutVersion && (typeof bootSeq !== "number" || runId === bootSeq) &&
      !(typeof shared.startOver === "function" && shared.startOver());
    if (typeof cancelBootRetry === "function") cancelBootRetry();
    if (typeof abortBootAttempt === "function") abortBootAttempt();
    const attemptCtrl = typeof AbortController === "function" ? new AbortController() : null;
    if (typeof bootAttemptCtrl !== "undefined") bootAttemptCtrl = attemptCtrl;
    const abortAttempt = () => {
      attemptCtrl?.abort();
      if (typeof bootAttemptCtrl !== "undefined" && bootAttemptCtrl === attemptCtrl) bootAttemptCtrl = null;
    };
    const confirmAccount = (session) => {
      shared.sessionPrincipal = session?.principal || "";
      if (typeof shared.reconcileAuthPrincipal === "function") (0, shared.reconcileAuthPrincipal)(shared.sessionPrincipal);
      if (typeof shared.claimStagedDrafts === "function") {
        (0, shared.claimStagedDrafts)().catch((err) => console.warn("restoring staged drafts:", err));
      }
      globalThis.duomuXfer?.sweepDownloadCache?.({ principal: shared.sessionPrincipal });
    };
    registerSW();
    shared.draftStorage.prune().catch((err) => console.warn("clearing expired shares:", err));
    shared.legacyDrafts.then(shared.syncDraftIndex).then(() => sharePicker.refresh()).catch((err) => console.warn("refreshing share drafts:", err));
    stripLarkJumpParams();
    const q = new URLSearchParams(location.search);
    const t = q.get("t"), code = q.get("pair");
    if (t || code) {
      shared.store.del(SNAP_KEY); // somebody else may be signing in
      try { if (code) await (0, shared.pair)(code); else await (0, shared.login)(t); }
      catch (err) { if (code) (0, shared.setLoginError)({ kind: "pair", raw: err.message }); }
      q.delete("t"); q.delete("pair");
      const rest = q.toString();
      history.replaceState(history.state, "", location.pathname + (rest ? "?" + rest : "") + location.hash);
    }
    if (!stillCurrent()) return;
    if (typeof booting !== "undefined") booting = true;
    // A decision entry can scroll the chat before the live history replaces
    // the snapshot, leaving the jump at a stale offset or the read position.
    const hash = location.hash;
    // Signing in again on a page that has shown an account: nothing goes back on
    // the screen, not even its drafts, until the hub says who this is.
    const again = typeof shared.booted !== "undefined" && !!shared.booted;
    const canUseSnap = !again && !shared.draftsSignedOut && !t && !code;
    const fromSnap = canUseSnap && !shared.duomuEntryLink.test(hash) &&
      !/^#\/d\/e\d+$/.test(hash) && !duomuTaskDelivery.deliveryLink.test(hash) && loadSnap();
    if (!fromSnap) {
      if (typeof bootState !== "undefined") bootState = "loading";
      if (typeof shared.setBootScreen === "function") (0, shared.setBootScreen)("loading");
    }
    const bootReqOpts = attemptCtrl
      ? (runId ? { signal: attemptCtrl.signal, bootGen: runId } : { signal: attemptCtrl.signal })
      : (runId ? { bootGen: runId } : undefined);
    shared.hubsLoaded = (0, shared.loadHubs)(bootReqOpts);
    if (typeof shared.loadHAStatus === "function") void shared.loadHAStatus();
    if (fromSnap) {
      if (typeof shared.trustAccount === "function") shared.trustAccount();
      showApp();
    }
    const launchRead = shared.superRead.read, launchPlacement = shared.readPlacement, launchJump = shared.jumpSeq;
    const initialHash = location.hash;
    const compactStartup = !fromSnap && ["", "#/", duomuMainRoute.home].includes(initialHash);
    const startingState = shared.localState;
    const startingFreshness = typeof shared.supFreshness === "number" ? shared.supFreshness : 0;
    let startupContentShown = false;
    const stateRequest = (0, shared.api)("/api/state", bootReqOpts).then((data) => {
      if (!stillCurrent() || shared.localState !== startingState) return;
      shared.localShareStateReady = true;
      (0, shared.setLocalState)(data);
      if (!startupContentShown || (0, shared.$)("#app").hidden) return;
      (0, shared.renderSide)();
      if (shared.view === "pane") (0, shared.renderHead)();
      if (shared.view === "collie") (0, shared.renderSuper)(); else shared.tabShell?.parkedStale("chat");
    }).catch((err) => { if (err?.name !== "AbortError") console.warn("loading startup device state:", err); });
    let sesTid = 0;
    if (!fromSnap && attemptCtrl && typeof BOOT_SESSION_TIMEOUT_MS === "number") {
      sesTid = setTimeout(() => abortAttempt(), BOOT_SESSION_TIMEOUT_MS);
    }
    const sesPromise = (0, shared.api)("/api/session", bootReqOpts);
    const suPromise = (0, shared.api)("/api/super?workers=summary" + (compactStartup ? "&startup=1" : ""), bootReqOpts);
    if (typeof shared.dropEarly === "function") shared.dropEarly();
    const suSettled = suPromise.then(
      (value) => ({ status: "fulfilled", value }),
      (reason) => ({ status: "rejected", reason }),
    );
    let ses;
    try { ses = { status: "fulfilled", value: await sesPromise }; }
    catch (reason) { ses = { status: "rejected", reason }; }
    finally { if (sesTid && typeof clearTimeout === "function") clearTimeout(sesTid); }
    if (!stillCurrent()) { abortAttempt(); return; }
    // Turned away (the login form is up), or no hub and nothing to show yet.
    if (ses.status === "rejected" && ses.reason?.message === "unauthorized") {
      abortAttempt();
      shared.sessionPrincipal = "";
      globalThis.duomuXfer?.sweepDownloadCache?.({ all: true });
      if (typeof bootState !== "undefined") bootState = "login";
      if (typeof shared.setBootScreen === "function") (0, shared.setBootScreen)("hidden");
      return;
    }
    if (ses.status === "fulfilled" && typeof shared.claimAccount === "function" && !shared.claimAccount(ses.value, again)) {
      abortAttempt();
      return;
    }
    const offlineSnap = ses.status === "rejected" && !fromSnap && canUseSnap && loadSnap();
    if (offlineSnap && typeof shared.trustAccount === "function") shared.trustAccount();
    if (ses.status === "rejected" && !fromSnap && !offlineSnap) {
      abortAttempt();
      if (typeof scheduleBootRetry === "function") scheduleBootRetry(ses.reason);
      return;
    }
    if (ses.status === "fulfilled") {
      if (shared.draftsSignedOut) {
        shared.draftSession = (0, shared.openDraftSession)();
        shared.draftsSignedOut = false;
      }
      confirmAccount(ses.value);
    }
    const needSuperBeforeShow = shared.duomuEntryLink.test(initialHash) || /^#\/d\/e\d+$/.test(initialHash) || duomuTaskDelivery.deliveryLink.test(initialHash);
    const waitWithCap = (promise) => {
      if (typeof BOOT_STEP_TIMEOUT_MS !== "number") return promise;
      let tid = 0;
      return Promise.race([
        promise.finally(() => { if (tid && typeof clearTimeout === "function") clearTimeout(tid); }),
        new Promise((resolve) => { tid = setTimeout(() => resolve({ status: "timeout" }), BOOT_STEP_TIMEOUT_MS); }),
      ]);
    };
    const su = ses.status === "rejected" ? await suSettled : await waitWithCap(suSettled);
    if (!stillCurrent()) return;
    shared.taskAuthenticated = ses.status === "fulfilled";
    if (ses.status === "fulfilled" && typeof shared.refreshMobileQuickview === "function") shared.refreshMobileQuickview();
    if (ses.status === "fulfilled" && typeof shared.syncMobile5Tab === "function") shared.syncMobile5Tab();
    // Authenticated now: the history module deliberately skipped its request
    // at module load (an unauthenticated GET would 401 and fight the login
    // flow), so this is the first safe moment to fetch the shared history.
    if (ses.status === "fulfilled") (0, shared.promptHistory)?.load?.();
    if (ses.status === "fulfilled" && typeof shared.preloadPromptLibrary === "function") (0, shared.preloadPromptLibrary)();
    if (ses.status === "fulfilled" && typeof shared.loadBookmarks === "function") shared.loadBookmarks(true);
    const applySuper = (value) => {
      const prevSup = shared.sup;
      const prevUnread = shared.superRead.unread;
      const prevAboveBottom = typeof shared.viewerAboveBottom === "function" ? shared.viewerAboveBottom() : false;
      shared.sup = (0, shared.normSup)(value, { reconcileHistory: false });
      typeof shared.setPromptButtonsEnabled === "function" && shared.setPromptButtonsEnabled(undefined);
      typeof shared.promptButtonsRevSeen === "function" && shared.promptButtonsRevSeen(shared.sup.prompt_buttons_rev);
      if (typeof shared.markSupFresh === "function") shared.markSupFresh();
      shared.superRead.receive(shared.sup.read);
      const historyChanged = typeof shared.syncHistoryWithLive === "function"
        && !!(0, shared.syncHistoryWithLive)(prevSup, { live: !compactStartup, fromSnap, prevUnread, prevAboveBottom });
      (0, shared.applyWorkbench)();
      shared.syncLeaderPins?.(shared.sup, { firstFrame: true });
      if (typeof shared.renderResourceAlerts === "function") shared.renderResourceAlerts();
      if (typeof shared.syncDockBadge === "function") shared.syncDockBadge({ force: true });
      return historyChanged;
    };
    let joinedLive = false;
    if (su.status === "fulfilled") joinedLive = applySuper(su.value);
    else if (su.status === "timeout") {
      suSettled.then((late) => {
        if (late.status !== "fulfilled" || !stillCurrent()) return;
        if (typeof shared.supFreshness === "number" && shared.supFreshness !== startingFreshness) return;
        const lateJoined = applySuper(late.value);
        if (!(0, shared.$)("#app").hidden) {
          if (needSuperBeforeShow && location.hash === initialHash) (0, shared.route)();
          (0, shared.renderSide)();
          if (shared.view === "collie") (0, shared.renderSuper)(lateJoined ? { preserve: true } : undefined); else shared.tabShell?.parkedStale("chat");
        }
      });
    }
    const earlyChat = !fromSnap && initialHash === duomuMainRoute.home && location.hash === initialHash && su.status === "fulfilled";
    if (earlyChat || offlineSnap) showApp();
    if (fromSnap) {
      if (duomuTaskDelivery.deliveryLink.test(location.hash)) (0, shared.route)();
      (0, shared.renderSide)();
      if (shared.view === "collie") {
        const freshPosition = (launchRead?.id !== shared.superRead.read?.id || launchRead?.first_unread !== shared.superRead.read?.first_unread)
          && launchPlacement === shared.readPlacement && launchJump === shared.jumpSeq;
        if (shared.readOpenPending || freshPosition) (0, shared.openSuperRead)();
        else (0, shared.renderSuper)(joinedLive ? { preserve: true } : undefined);
      }
      if (shared.view === "pane") (0, shared.renderHead)();
    }
    startupContentShown = fromSnap || earlyChat || offlineSnap;
    (0, shared.prefetchTasks)();
    if (!startupContentShown) {
      await waitWithCap(stateRequest);
      if (!stillCurrent()) return;
      showApp();
      startupContentShown = true;
    }
    if (typeof bootState !== "undefined") bootState = "done";
    if (typeof booting !== "undefined") booting = false;
    // A session on another hub opened before that hub's address was known.
    shared.hubsLoaded.then(() => {
      if (!stillCurrent()) return;
      if (shared.view === "pane" && (0, shared.hubOf)(shared.current || "")) { shared.current = null; (0, shared.route)(); }
      else if (shared.view === "ext" && (0, shared.hubOf)(shared.extCur || "")) { shared.extCur = null; (0, shared.route)(); }
    });
    shared.taskDock.restoreSavedPin();
    (0, shared.scheduleDraftPrune)();
    sharePicker.auth(ses.status === "fulfilled" || (0, shared.$)("#login").hidden);
    (0, shared.connect)();
    (0, shared.loadExternal)();
    (0, shared.fetchHeaderStatus)();
    clearInterval(shared.extTimer);
    (0, shared.loadHistory)();
    // The hub answers the list from its own copy, so this is cheap.
    let tick = 0, accountKnown = ses.status === "fulfilled", askingAccount = false;
    shared.extTimer = setInterval(() => {
      (0, shared.loadExternal)();
      // The page opened from its snapshot without an answer: ask again who this is.
      if (!accountKnown && !askingAccount && !document.hidden && stillCurrent()) {
        askingAccount = true;
        (0, shared.api)("/api/session", { signal: AbortSignal.timeout?.(BOOT_SESSION_TIMEOUT_MS) }).then((session) => {
          if (!stillCurrent()) return;
          accountKnown = true;
          if (typeof shared.claimAccount === "function" && !shared.claimAccount(session, false)) return;
          confirmAccount(session);
        }).catch((err) => console.warn("asking for the account again:", err)).finally(() => { askingAccount = false; });
      }
      if (++tick % 3 === 0) (0, shared.loadHistory)();
      if (Date.now() >= shared.nextDraftPrune) (0, shared.scheduleDraftPrune)();
    }, 3000);
    offerLocalApp();
    (0, shared.syncPush)();
    setTimeout(saveSnap, 5000);
    void shared.tabShell?.warm();
  }

  // On a computer that serves Duomu at 127.0.0.1 (a node, or the hub's own
  // machine), offer to switch there: Chrome installs and opens it as an app
  // only on a secure origin, which the LAN address is not.
  async function offerLocalApp() {
    const local = ["127.0.0.1", "localhost", "[::1]"].includes(location.hostname);
    if (local || !matchMedia("(pointer: fine)").matches || shared.store.get("local-app-off", false)) return;
    let r;
    try { r = await (0, shared.api)("/api/local-app"); } catch { return; }
    if (!r.url) return;
    (0, shared.$)("#local-app").hidden = false;
    (0, shared.$)("#local-app-open").title = r.url;
    (0, shared.$)("#local-app-open").onclick = async (e) => {
      e.preventDefault();
      try {
        // A one-time code signs the new address in, like scanning a QR code.
        const p = await (0, shared.api)("/api/pair/new", { body: { kind: "browser" } });
        location.href = `${r.url}/?pair=${encodeURIComponent(p.code)}${duomuMainRoute.compatible(location.hash)}`;
      } catch (err) { (0, shared.toast)(err.message, "attn"); }
    };
    (0, shared.$)("#local-app-x").onclick = () => { shared.store.set("local-app-off", true); (0, shared.$)("#local-app").hidden = true; };
  }
  boot();
});
duomuApp.start();
