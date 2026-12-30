(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  const loc = () => globalThis.DuomuI18n?.locale?.() || "zh-CN";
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
  const STATE_DEFS = {
    offline: ["wb.extOffline", "扩展离线，暂时无法加载"],
    disabled: ["wb.extDisabled", "扩展已停用，可在「接入」重新开启"],
    unavailable: ["wb.extUnavail", "扩展视图当前不可用"],
    incompatible: ["wb.extIncompat", "此视图需要更新 Duomu 后查看"],
  };
  const states = new Proxy(STATE_DEFS, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return tx(target[prop][0], target[prop][1]);
      }
      return undefined;
    },
  });
  const number = new Intl.NumberFormat(undefined, { maximumFractionDigits: 2 }).format;
  const canvasWidth = 960;
  const frameTimeoutMs = 12_000;

  function mount({ api, esc, ico = () => "" }) {
    const cache = new Map();
    const viewCacheMs = 30_000;
    const cachedView = (id) => {
      const stored = cache.get(id);
      if (stored && stored.until > Date.now()) return stored.view;
      cache.delete(id);
    };
    let current = null, actionPending = false, summaryOpen = false, relabelConfirm;
    const dialog = document.querySelector("#wb-confirm");

    // wording returns [title, button label]; it is asked again when the language changes.
    function confirmWith(wording, text) {
      if (dialog.open) return Promise.resolve(false);
      relabelConfirm = () => {
        [dialog.querySelector("h3").textContent, dialog.querySelector('[value="ok"]').textContent] = wording();
      };
      relabelConfirm();
      dialog.querySelector(".wb-confirm-detail").textContent = text;
      dialog.returnValue = "";
      dialog.showModal();
      return new Promise((resolve) => dialog.addEventListener("close", () => resolve(dialog.returnValue === "ok"), { once: true }));
    }
    const confirm = (title, text, label) => confirmWith(() => [title, label], text);

    // Shows the summary that will be sent; an aborted signal closes the question unanswered.
    async function confirmSummary(text, signal) {
      if (signal.aborted || dialog.open) return false;
      const answer = confirmWith(() => [tx("wb.sendSummaryAsk", "发送摘要给 Duomu？"), tx("wb.assistantShare", "发送摘要")], text);
      const cancel = () => dialog.close("cancel");
      signal.addEventListener("abort", cancel, { once: true });
      summaryOpen = true;
      try { return await answer && !signal.aborted; }
      finally { summaryOpen = false; signal.removeEventListener("abort", cancel); }
    }

    function rowHTML(row, ready) {
      const tone = row.tone ? ` data-tone="${esc(row.tone)}"` : "";
      const value = row.value ? `<span class="wb-ext-reading${row.kind === "metric" ? " wb-metric" : ""}"${tone}>${esc(row.value)}</span>` : "";
      const action = row.action ? `<button class="btn small" type="button" data-wb-action="${esc(row.action.id)}" ${ready && !row.action.disabled ? "" : "disabled"}>${esc(row.action.label)}</button>` : "";
      return `<div class="wb-ext-row">
        <div><div class="wb-ext-label"${value ? "" : tone}>${esc(row.label)}</div>
          ${row.detail ? `<div class="wb-ext-detail">${esc(row.detail)}</div>` : ""}</div>
        ${value || action ? `<div class="wb-ext-value">${value}${action}</div>` : ""}
        ${trendHTML(row.trend)}</div>`;
    }

    function viewHTML(m, view, state, announce, report, failure) {
      const ready = state === "ready";
      const refreshing = state === "loading" && !!view && !failure;
      const sections = (view?.sections || []).map((sec) => `<section class="wb-ext-section">
        ${sec.title ? `<h2>${esc(sec.title)}</h2>` : ""}
        ${(sec.rows || []).map((row) => rowHTML(row, ready)).join("")}</section>`).join("");
      const source = [];
      if (view?.updated_at) {
        const at = new Date(view.updated_at);
        if (Number.isFinite(at.getTime())) {
          const locale = loc();
          const tz = readTzKey();
          const full = getFmt(locale, "full", { year: "numeric", month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" }, tz).format(at);
          const display = at.toDateString() === new Date().toDateString()
            ? getFmt(locale, "hhmm", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }, tz).format(at)
            : full;
          source.push(`${tx("wb.extDataTime", "数据时间 ")}<time datetime="${esc(view.updated_at)}" title="${esc(full)}">${esc(display)}</time>`);
        }
      }
      const note = refreshing ? view.status : ready ? announce : "";
      if (note && note !== tx("wb.extOnline", "扩展在线") && note !== "扩展在线") source.push(esc(note));
      return `<div class="wb-ext" data-state="${state}" tabindex="-1">
        <header class="wb-ext-head">
          ${m.title ? `<h1 class="wb-ext-title">${esc(m.title)}</h1>` : ""}
          ${source.length ? `<p class="wb-ext-source">${source.join(" · ")}</p>` : ""}
          ${refreshing ? `<span class="wb-ext-refreshing" role="status"><span class="spinner small" aria-hidden="true"></span><span class="visually-hidden">${esc(announce)}</span></span>` : ""}
        </header>
        ${ready || refreshing ? "" : `<div class="wb-ext-status wb-module-notice" tabindex="-1">
          <div class="wb-module-notice-copy" role="status">
            ${state === "loading" ? `<span class="spinner small${failure ? " is-retrying" : ""}" aria-hidden="true"></span>` : ico("circle-alert")}
            <div>${failure ? `<span class="visually-hidden">${esc(announce)}</span>` : ""}<strong>${esc(failure || announce)}</strong>${view ? `<p>${tx("wb.extShowingCached", "当前显示上次读取的数据。")}</p>` : ""}</div>
          </div>
          ${state === "error" || failure ? `<button type="button" class="btn small" data-wb-reload${failure ? ' aria-disabled="true"' : ""}>${ico("refresh-cw")}${tx("common.retry", "重试")}</button>` : ""}
        </div>`}
        <p class="wb-action-result" role="status" ${report ? "" : "hidden"}>${esc(report)}</p>
        ${view?.summary ? `<p class="wb-ext-summary">${esc(view.summary)}</p>` : ""}
        ${sections}</div>`;
    }

    function trendHTML(points) {
      if (!points?.length) return "";
      const scale = Math.max(...points.map(Math.abs), 1);
      const normalized = points.map((n) => n / scale);
      const min = Math.min(...normalized), span = Math.max(...normalized) - min;
      const coords = normalized.map((n, i) => `${(i * 118 / Math.max(1, normalized.length - 1) + 1).toFixed(1)},${(31 - ((span ? (n - min) / span : 0.5) * 30)).toFixed(1)}`);
      return `<div class="wb-trend"><svg viewBox="0 0 120 32" aria-hidden="true"><polyline points="${coords.join(" ")}" fill="none" stroke="currentColor" stroke-width="2"/></svg>
        <details><summary>${tx("wb.extTrend", "趋势数值")}</summary><p>${esc(points.map(number).join(" · "))}</p></details></div>`;
    }

    const extensionPath = (id) => `/api/wb/${encodeURIComponent(id)}`;
    function prefetch(id) {
      const controller = new AbortController();
      const result = api(extensionPath(id) + "/render", { signal: controller.signal }).then(
        (view) => ({ view }), (error) => ({ error }));
      return { controller, result };
    }

    async function refresh(entry, replace = false, prefetched = null) {
      if (entry.request && !replace) return;
      entry.request?.abort();
      const request = prefetched?.controller || new AbortController();
      entry.request = request;
      try {
        let got;
        if (prefetched) {
          const { view, error } = await prefetched.result;
          if (error) throw error;
          got = view;
        } else {
          got = await api(entry.path + "/render", { signal: request.signal });
        }
        if (entry !== current || entry.request !== request) return;
        const ready = got.state === "ready";
        if (ready && !entry.m.sensitive) cache.set(entry.m.id, { view: got.view, until: Date.now() + viewCacheMs });
        else if (got.state !== "offline" || entry.m.sensitive) cache.delete(entry.m.id);
        const view = ready ? got.view : cachedView(entry.m.id);
        const status = ready ? view?.status || tx("wb.extOnline", "扩展在线") : states[got.state] || states.unavailable;
        draw(entry, view, ready ? "ready" : "error", status);
      } catch (err) {
        if (entry === current && entry.request === request) draw(entry, cachedView(entry.m.id), "error", err.message);
      } finally {
        if (entry.request === request) entry.request = null;
      }
    }

    // A retry keeps the failure it answers on screen until it is settled.
    function draw(entry, view, state, status, failure = "") {
      entry.view = view;
      entry.state = state;
      entry.status = status;
      entry.actions = state === "ready" ? (view?.sections || []).flatMap(({ rows }) =>
        (rows || []).filter(({ action }) => action && !action.disabled).map((row) => ({
          id: row.action.id, title: row.label ? `${row.action.label} · ${row.label}` : row.action.label, module: entry.m.title,
        }))) : [];
      const html = viewHTML(entry.m, view, state, status, entry.report, failure);
      if (entry.html === html) return;
      const focus = entry.main.contains(document.activeElement) ? document.activeElement : null;
      entry.html = html;
      entry.main.innerHTML = html;
      if (focus?.dataset.wbAction) findAction(entry, focus.dataset.wbAction)?.focus({ preventScroll: true });
      if (focus?.closest(".wb-ext-status")) {
        const target = entry.main.querySelector("[data-wb-reload]") ||
          entry.main.querySelector(".wb-ext-status") || entry.main.querySelector(".wb-ext");
        target?.focus({ preventScroll: true });
      }
      entry.onRender?.(state, entry.view);
    }

    const findAction = (entry, id, enabled = false) => [...entry.main.querySelectorAll("[data-wb-action]")]
      .find((button) => button.dataset.wbAction === id && (!enabled || !button.disabled));

    function setReport(entry, message) {
      entry.report = message;
      const result = entry.main.querySelector(".wb-action-result");
      result.textContent = message;
      result.hidden = !message;
    }

    function reloadView() {
      if (!current) return;
      setReport(current, "");
      if (current.state === "error") draw(current, current.view, "loading", tx("wb.extReloading", "正在重新加载扩展视图…"), current.status);
      return refresh(current, true);
    }

    function actionResult(entry, message) {
      if (entry !== current) return;
      setReport(entry, message);
      return refresh(entry, true);
    }

    async function action(button) {
      const entry = current;
      if (!entry || button.disabled || actionPending || dialog.open) return;
      const action = button.dataset.wbAction;
      actionPending = true;
      button.setAttribute("aria-busy", "true");
      try {
        const preview = await api(entry.path + "/prepare", { body: { action } });
        if (entry !== current || !(await confirm(preview.title, preview.detail, tx("wb.confirmExec", "确认执行"))) || entry !== current) return;
        const result = await api(entry.path + "/execute", { body: { ticket: preview.ticket } });
        await actionResult(entry, result.message);
      } catch (err) {
        await actionResult(entry, err.message);
      } finally {
        actionPending = false;
        button.removeAttribute("aria-busy");
        if (entry === current) findAction(entry, action, true)?.focus({ preventScroll: true });
      }
    }

    function paletteAction(id) {
      if (current?.actions.some((item) => item.id === id)) {
        const button = findAction(current, id, true);
        if (button) return action(button);
      }
    }

    function showExtension(m, main, prefetched = null, onRender = null) {
      const entry = { m, main, path: extensionPath(m.id), report: "", onRender };
      current = entry;
      if (m.sensitive || ["disabled", "unavailable"].includes(m.ext_view?.state)) cache.delete(m.id);
      const unavailable = states[m.ext_view?.state];
      draw(entry, cachedView(m.id), unavailable ? "error" : "loading", unavailable || tx("wb.extLoading", "正在加载扩展视图…"));
      refresh(entry, false, prefetched);
      entry.poll = setInterval(() => { if (!document.hidden && !actionPending && !dialog.open) refresh(entry); }, 15000);
    }

    function hideExtension() {
      if (dialog.open && !summaryOpen) dialog.close(); // a redraw hides the view too; the panel closes its own question
      if (!current) return;
      const old = current;
      current = null;
      clearInterval(old.poll);
      old.request?.abort();
    }

    function frameHTML(m, sandbox, allow) {
      const url = new URL(m.url);
      const address = url.host + (url.pathname === "/" ? "" : url.pathname);
      return `<div class="wb-frame-page" data-state="loading">
        <button type="button" class="btn small wb-frame-exit" data-wb-full hidden>${ico("x")}${tx("wb.frameExitFull", "退出全屏")}</button>
        <div class="wb-frame-source wb-mobile-only">${ico("globe")}<span title="${esc(address)}">${esc(address)}</span>
          <span>${m.hub_login ? tx("wb.frameHubLogin", "共享登录") : tx("wb.frameBrowserLogin", "浏览器登录")}</span></div>
        <div class="wb-frame-area">
          <iframe class="wb-frame" sandbox="${sandbox}" allow="${allow}" referrerpolicy="no-referrer" title="${esc(m.title)}"></iframe>
          <div class="wb-link-card wb-frame-loading" role="status" tabindex="-1">
            <span class="spinner" aria-hidden="true"></span><span>${tx("wb.frameLoading", "正在加载网页…")}</span>
          </div>
          <div class="wb-link-card wb-frame-fallback" tabindex="-1" hidden>
            <div class="wb-web-icon">${ico("circle-alert")}</div><h3>${tx("wb.frameFallbackTitle", "未能确认网页已加载")}</h3>
            <p class="muted" role="status"></p>
            <div class="wb-frame-links"><button type="button" class="btn primary" data-wb-reload>${tx("wb.frameReload", "重新加载")}</button>
              <button type="button" class="btn" data-wb-open>${tx("wb.embedTab", "新标签打开")}</button>
              <button type="button" class="btn" data-wb-show-frame hidden>${tx("wb.frameShowAnyway", "仍然显示页面")}</button>
              ${m.hub_login ? `<a class="btn" href="${esc(m.url)}" target="_blank" rel="noopener noreferrer">${tx("wb.frameOpenOrigin", "打开原站")}</a>` : ""}</div>
          </div>
        </div>
      </div>`;
    }

    function mountFrame(main, m, enterURL, { fitButton, menuButton, trackOverlay, untrackOverlay }) {
      const page = main.querySelector(".wb-frame-page");
      const frame = page.querySelector("iframe"), area = frame.parentElement;
      const loading = page.querySelector(".wb-frame-loading");
      const fallback = page.querySelector(".wb-frame-fallback");
      const exit = page.querySelector(".wb-frame-exit");
      const showFrame = fallback.querySelector("[data-wb-show-frame]");
      let timer, diagnosis, attempt = 0, navigated = false, loaded = false, fitted = false;
      function resize() {
        const width = area.clientWidth;
        if (!width) return;
        const layoutWidth = Math.max(canvasWidth, width);
        const scale = width / layoutWidth;
        frame.style.width = fitted ? layoutWidth + "px" : "";
        frame.style.height = fitted ? area.clientHeight / scale + "px" : "";
        frame.style.transform = fitted ? `scale(${scale})` : "";
      }
      const observer = new ResizeObserver(resize);
      observer.observe(area);

      function setState(state) {
        const restoreFocus = loading === document.activeElement || fallback.contains(document.activeElement);
        page.dataset.state = state;
        loading.hidden = state !== "loading";
        fallback.hidden = state !== "error";
        frame.hidden = state === "error";
        frame.inert = state !== "ready";
        if (restoreFocus) {
          const target = state === "loading" ? loading : state === "error" ? fallback : frame;
          target.focus({ preventScroll: true });
        }
      }

      function showFallback(message) {
        clearTimeout(timer);
        fallback.querySelector("p").textContent = message;
        showFrame.hidden = !frame.hasAttribute("src");
        setState("error");
      }

      async function diagnose(message) {
        showFallback(message);
        if (m.hub_login || !frame.hasAttribute("src")) return;
        diagnosis?.abort();
        const request = new AbortController();
        diagnosis = request;
        try {
          const p = await api("/api/wb/probe", { body: { url: m.url }, signal: request.signal });
          if (diagnosis === request && p.embed === "tab" && /^(CSP|X-Frame-Options)/.test(p.reason)) {
            fallback.querySelector("p").textContent = tx("wb.frameProbePrefix", "Hub 匿名检测：{reason}", { reason: p.reason });
          }
        } catch (err) {
          if (diagnosis === request) fallback.querySelector("p").textContent = tx("wb.frameProbeFail", "{msg} Hub 暂时无法检测。", { msg: message });
        } finally {
          if (diagnosis === request) diagnosis = null;
        }
      }

      function stopDiagnosis() {
        diagnosis?.abort();
        diagnosis = null;
      }

      async function reload() {
        const mine = ++attempt;
        stopDiagnosis();
        clearTimeout(timer);
        setState("loading");
        navigated = false;
        loaded = false;
        try {
          if (!m.hub_login && location.protocol === "https:" && new URL(m.url).protocol === "http:") {
            showFallback(tx("wb.frameHttpOnly", "此网页使用 HTTP，请在新标签打开。"));
            return;
          }
          const url = m.hub_login ? await enterURL(m) : m.url;
          if (!page.isConnected || mine !== attempt) return;
          timer = setTimeout(() => diagnose(tx("wb.frameTimeout", "等待超时。可以重试或打开原网页检查连接。")), frameTimeoutMs);
          navigated = true;
          frame.src = url;
        } catch (err) {
          if (page.isConnected && mine === attempt) showFallback(err.message);
        }
      }
      frame.addEventListener("load", () => {
        // Some blocked cross-origin pages also fire load.
        if (navigated) {
          loaded = true;
          clearTimeout(timer);
          if (page.dataset.state === "loading") setState("ready");
          else if (page.dataset.state === "error") showFrame.hidden = false;
        }
      });
      frame.addEventListener("error", () => {
        if (navigated) showFallback(tx("wb.frameError", "可在新标签检查网站是否能打开。"));
      });
      function setFullscreen(on) {
        if (!page.isConnected) return false;
        page.classList.toggle("wb-fullscreen", on);
        exit.hidden = !on;
        resize();
        (on ? exit : menuButton())?.focus({ preventScroll: true });
        return true;
      }

      function fullscreen() {
        const on = !page.classList.contains("wb-fullscreen");
        // Close the shared menu before registering its replacement. The
        // ordinary document click runs after the workbench's action handler.
        const opener = menuButton();
        if (on && opener?.getAttribute("aria-expanded") === "true") opener.click();
        if (!setFullscreen(on)) return;
        if (on) trackOverlay?.(page, () => setFullscreen(true), () => setFullscreen(false));
        else untrackOverlay?.(page);
      }
      page.addEventListener("click", (e) => {
        if (e.target.closest("button") === showFrame) {
          stopDiagnosis();
          setState("ready");
          frame.focus();
        }
      });
      function escape(event) {
        if (event.key !== "Escape" || !page.classList.contains("wb-fullscreen") || document.querySelector("dialog[open]")) return;
        event.preventDefault();
        fullscreen();
      }
      document.addEventListener("keydown", escape);
      reload();
      return {
        reload, fullscreen,
        fit() {
          fitted = !fitted;
          fitButton()?.setAttribute("aria-pressed", String(fitted));
          resize();
        },
        help() {
          diagnose(loaded ? tx("wb.frameHelpLoaded", "检查网络或登录状态，也可以在新标签打开。") : tx("wb.frameHelpPending", "正在等待网页响应，可以重试或在新标签打开。"));
        },
        close() {
          attempt++;
          untrackOverlay?.(page);
          stopDiagnosis();
          clearTimeout(timer);
          observer.disconnect();
          document.removeEventListener("keydown", escape);
        },
      };
    }

    function refreshLang() {
      if (dialog?.open) relabelConfirm?.();
      if (!current) return;
      const st = current.state === "ready" ? (current.view?.status || tx("wb.extOnline", "扩展在线")) : (states[current.m.ext_view?.state] || tx("wb.extLoading", "正在加载扩展视图…"));
      current.html = "";
      draw(current, current.view, current.state, st);
    }

    return { states, confirm, confirmSummary, showExtension, hideExtension, prefetch, clearCache: () => cache.clear(), reload: reloadView,
      action, paletteActions: () => actionPending ? [] : current?.actions || [], paletteAction, frameHTML, mountFrame, refreshLang };
  }

  window.duomuWorkbenchViews = { mount };
})();
