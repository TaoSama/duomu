// Persistent daily brief rendering & API controller for the Today page's
// .wb-agenda-brief card (contract: /api/wb/day-summary, /refresh, /dismiss).
// Keeps the existing .wb-agenda-brief-label title row pixel-identical to
// briefHTML() and isolates all daily-summary states from workbench-today.js.
(() => {
  const tx = (k, zh, vars) =>
    globalThis.DuomuI18n?.t(k, vars, zh) ??
    (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);

  const SMALL_MODEL_HREF = "#/auto/hooks/ext/small-model";
  const WB_SETTINGS_MODEL_HREF = "#/wb/_/settings#wb-brief-model-card";
  const VALID_STATES = new Set(["none", "writing", "ready", "final", "quiet", "unconfigured", "failed"]);
  const LEADING_PUNCT_RE = /^[，。、；：！？.,;:!?）)]/;
  const POINT_OTHER_HREF_RE = /^(?:#\/auto\/memory\?file=[^#\s]+|#\/d\/[^#\s]+)$/;
  const FALLBACK_ENTRY_HREF_RE = /^#\/(?:collie|duomu)\?entry=(e\d+)$/;
  const NOTICE_HREF_RE = /^(?:#\/auto\/hooks\/ext\/small-model|#\/wb\/_\/settings(?:[#?][^\s]*)?)$/;
  const MAX_CACHED_VIEWS = 7;
  const MAX_CACHED_HEIGHTS = 12;

  const currentLang = () => (globalThis.DuomuI18n?.getLang?.() === "en" ? "en" : "zh");

  function safePointHref(href) {
    const s = String(href || "").trim();
    if (!s) return "";
    if (POINT_OTHER_HREF_RE.test(s)) return s;
    const mr = globalThis.duomuMainRoute;
    if (mr && typeof mr.canonical === "function" && typeof mr.entryLink?.test === "function") {
      const canon = mr.canonical(s);
      return mr.entryLink.test(canon) ? canon : "";
    }
    return FALLBACK_ENTRY_HREF_RE.test(s) ? s : "";
  }

  function storageKey() {
    let path = "/";
    try { path = globalThis.location?.pathname || "/"; } catch {}
    return `duomu.wbDayBrief.v1:${path}`;
  }

  function readStore() {
    try {
      const raw = globalThis.localStorage?.getItem?.(storageKey());
      if (!raw) return { views: {}, heights: {} };
      const parsed = JSON.parse(raw);
      return {
        views: parsed && typeof parsed.views === "object" && parsed.views ? parsed.views : {},
        heights: parsed && typeof parsed.heights === "object" && parsed.heights ? parsed.heights : {},
      };
    } catch {
      return { views: {}, heights: {} };
    }
  }

  function writeStore(data) {
    try {
      globalThis.localStorage?.setItem?.(storageKey(), JSON.stringify(data));
    } catch {}
  }

  function widthBucket() {
    const w = Number(globalThis.innerWidth);
    if (!Number.isFinite(w) || w <= 0) return "0";
    return String(Math.round(w / 40) * 40);
  }

  function cleanPersistableView(view) {
    if (!isValidPayload(view) || view.state === "writing") return null;
    const copy = { ...view };
    delete copy._refreshError;
    return copy;
  }

  function safeNoticeHref(href) {
    const s = String(href || "").trim();
    return NOTICE_HREF_RE.test(s) ? s : "";
  }

  function dateKeyOf(date) {
    const y = date.getFullYear();
    const m = String(date.getMonth() + 1).padStart(2, "0");
    const d = String(date.getDate()).padStart(2, "0");
    return `${y}-${m}-${d}`;
  }

  function kindPrefix(kind) {
    if (kind === "done") return tx("wb.briefKindDone", "已结案：");
    if (kind === "doing") return tx("wb.briefKindDoing", "推进中：");
    if (kind === "blocked") return tx("wb.briefKindBlocked", "卡住：");
    if (kind === "decide") return tx("wb.briefKindDecide", "待拍板：");
    return "";
  }

  const DECISION_TITLE_MAX = 56; // as in the "waiting for you" list
  const SENTENCE_END_RE = /[。！？]|[!?](?=\s|\p{Script=Han})/gu;
  const CLAUSE_END_RE = /[，、；;]|,(?=\s)/gu;
  const BRACKETS = ["()", "（）", "「」", "《》", "【】", "“”"];
  const readsWhole = (s) => /[\p{L}\p{N}]/u.test(s) && BRACKETS.every(([open, close]) => s.split(open).length === s.split(close).length);

  // The name the "waiting for you" list gives it. One too long for that list
  // ends with a whole sentence, or after a clause and "…", so that "no, unless…"
  // never reads as a plain no.
  function decisionTitle(raw) {
    const text = window.duomuWorkbenchText;
    const short = text.title(raw, DECISION_TITLE_MAX);
    if (!short) return tx("wb.waitConfirm", "等待确认");
    const clipped = short !== text.title(raw, Infinity) || short.endsWith(" …"); // by the list, or by the hub
    if (!clipped) return short;
    const room = short.slice(0, -1).trimEnd();
    const heads = (re) => [...room.matchAll(re)].map((m) => room.slice(0, m.index + 1)).filter((s) => readsWhole(s));
    const sentence = heads(SENTENCE_END_RE)[0];
    if (sentence) return sentence.replace(/。$/, "");
    const clause = heads(CLAUSE_END_RE).at(-1);
    return clause ? clause.slice(0, -1) + "…" : short;
  }

  function renderPointHTML(point, esc) {
    if (!point || typeof point !== "object") return "";
    const raw = String(point.title || "").trim();
    const title = point.kind === "decide" ? decisionTitle(raw) : raw;
    const href = safePointHref(point.href);
    const tail = String(point.text || "").trim();
    if (!title && !tail) return "";
    const prefix = kindPrefix(point.kind);
    const linkHTML = title
      ? (href ? `<a href="${esc(href)}">${esc(title)}</a>` : esc(title))
      : "";
    const sep = linkHTML && tail && !LEADING_PUNCT_RE.test(tail) ? " " : "";
    return `<li>${prefix ? esc(prefix) : ""}${linkHTML}${sep}${esc(tail)}</li>`;
  }

  function hasSummaryContent(summary) {
    return !!(summary && typeof summary === "object" && (
      String(summary.text || "").trim() ||
      (Array.isArray(summary.points) && summary.points.length > 0)
    ));
  }

  function renderSummaryBodyHTML(summary, esc) {
    const lead = String(summary?.text || "").trim();
    const items = Array.isArray(summary?.points)
      ? summary.points.map((p) => renderPointHTML(p, esc)).filter(Boolean).slice(0, 4)
      : [];
    return `<div class="wb-brief-body">${lead ? `<p tabindex="-1">${esc(lead)}</p>` : ""}${items.length ? `<ul class="wb-brief-list">${items.join("")}</ul>` : ""}</div>`;
  }

  function isValidPayload(raw) {
    return !!(raw && typeof raw === "object" && typeof raw.state === "string" && VALID_STATES.has(raw.state));
  }

  function renderCard({ day, briefPaw, title, fallbackHTML, briefOpen, view, supported = false, loading = false, savedHeight = 0, esc, ico, formatTime, formatFinalized }) {
    const aria = esc(tx("wb.briefAria", "Duomu 概况"));
    const labelHTML = `<div class="wb-agenda-brief-label">${briefPaw}<span>${title}</span></div>`;

    // Tomorrow or unloaded/unsupported backend -> exact legacy brief card
    if (day === 1 || !view || !isValidPayload(view)) {
      if (day !== 1 && supported && loading) {
        const h = Number.isFinite(savedHeight) && savedHeight > 40 ? Math.round(savedHeight * 100) / 100 : 0;
        const lines = h > 0 && h < 105
          ? `<span class="skel-line" style="width:58%"></span>`
          : h > 0 && h < 150
            ? `<span class="skel-line" style="width:84%"></span><span class="skel-line" style="width:60%"></span>`
            : `<span class="skel-line" style="width:90%"></span><span class="skel-line" style="width:74%"></span><span class="skel-line" style="width:62%"></span>`;
        const styleAttr = h > 0 ? ` style="min-height:${h}px"` : "";
        return `<section class="wb-agenda-brief is-brief-loading"${styleAttr} aria-label="${aria}">
          ${labelHTML}
          <div class="wb-brief-loading${h > 0 ? " is-sized" : ""}" role="status" aria-label="${esc(tx("wb.briefGeneratingAria", "正在生成简报"))}">
            ${lines}
          </div>
        </section>`;
      }
      return `<section class="wb-agenda-brief${briefOpen ? " is-expanded" : ""}" aria-label="${aria}">
        ${labelHTML}
        ${fallbackHTML}
      </section>`;
    }

    const state = view.state;
    const summary = hasSummaryContent(view.summary) ? view.summary : null;
    const notice = view.notice && typeof view.notice === "object" && view.notice.kind ? view.notice : null;
    const canRefresh = day === 0 && !!view.can_refresh && state !== "final";
    const refreshError = typeof view._refreshError === "string" ? view._refreshError.trim() : "";

    const incident = refreshError ? ["refresh", refreshError]
      : notice?.kind === "failed" ? ["failed", notice.code, notice.text, notice.href] : null;
    const dismissal = state === "writing" || (loading && !incident) ? null
      : globalThis.duomuInlineNotice?.("wb-brief:" + (view.date || day), incident);

    const refreshBtn = (accent = false, label = null) => canRefresh
      ? `<button type="button" class="wb-brief-foot-btn${accent ? " is-accent" : ""}" data-wb-brief-refresh>${ico("refresh-cw")}<span>${esc(label || tx("wb.briefRefresh", "更新"))}</span></button>`
      : "";

    // Rule from api.md: body depends strictly on whether `summary` exists.
    let body = "";
    let usesFallback = false;
    let emptyErrorInRow = false;
    if (summary) {
      body = renderSummaryBodyHTML(summary, esc);
    } else if (state === "writing") {
      // Keep single-row height identical to `none` to prevent height jumps.
      body = `<div class="wb-brief-state-row"><span class="wb-brief-stamp is-busy"><span class="wb-brief-dot" aria-hidden="true"></span><span>${esc(tx("wb.briefUpdating", "正在更新…"))}</span></span></div>`;
    } else if (state === "none") {
      if (day === 0) {
        if (refreshError && !dismissal?.hidden) {
          emptyErrorInRow = true;
          body = `<div class="wb-brief-state-row" data-inline-notice>
            <span class="wb-brief-foot-txt is-err">${esc(refreshError)}</span>
            ${refreshBtn(true, tx("common.retry", "重试"))}${dismissal?.button || ""}
          </div>`;
        } else {
          body = `<div class="wb-brief-state-row">
            <span>${esc(tx("wb.briefTodayEmpty", "今天还没有生成简报"))}</span>
            ${refreshBtn(true)}
          </div>`;
        }
      } else {
        body = fallbackHTML;
        usesFallback = true;
      }
    } else if (state === "quiet") {
      body = `<div class="wb-brief-body"><p class="wb-brief-muted">${esc(tx("wb.briefQuiet", "这天没有新进展。"))}</p></div>`;
    } else {
      // unconfigured or failed with no previous summary: keep current template brief
      body = fallbackHTML;
      usesFallback = true;
    }

    // Quiet single-line bottom metadata / notice / error / action row (fixed min-height)
    let foot = "";
    if (state === "writing") {
      foot = summary
        ? `<div class="wb-brief-foot"><span class="wb-brief-stamp is-busy"><span class="wb-brief-dot" aria-hidden="true"></span><span>${esc(tx("wb.briefUpdating", "正在更新…"))}</span></span></div>`
        : "";
    } else if (refreshError && !emptyErrorInRow && !dismissal?.hidden) {
      foot = `<div class="wb-brief-foot${usesFallback ? " is-hint" : ""}" data-inline-notice>
        <span class="wb-brief-foot-txt is-err">${esc(refreshError)}</span>
        ${refreshBtn(false, tx("common.retry", "重试"))}${dismissal?.button || ""}
      </div>`;
    } else if (notice && notice.kind === "unconfigured") {
      const rawHref = safeNoticeHref(notice.href);
      const isPickModel = notice.code === "no_model" || rawHref.startsWith("#/wb/_/settings");
      const href = rawHref || (isPickModel ? WB_SETTINGS_MODEL_HREF : SMALL_MODEL_HREF);
      const hintText = String(notice.text || "").trim() || (isPickModel
        ? tx("wb.briefPickModelHint", "选好小模型后，可自动写简报")
        : tx("wb.briefNoModelHint", "配置小模型后，可自动写简报"));
      const linkLabel = isPickModel
        ? tx("wb.briefGoSelect", "去选择")
        : tx("wb.briefGoConfig", "去配置");
      foot = `<div class="wb-brief-foot${usesFallback ? " is-hint" : ""}">
        <span class="wb-brief-foot-txt">${esc(hintText)}</span>
        <span class="wb-brief-foot-acts">
          <a class="wb-brief-foot-link" href="${esc(href)}" data-wb-brief-config>${esc(linkLabel)}</a>
          <button type="button" class="wb-brief-foot-dismiss" data-wb-brief-dismiss="unconfigured" aria-label="${esc(tx("wb.briefDismissAria", "关闭提醒"))}">${ico("x")}</button>
        </span>
      </div>`;
    } else if (notice?.kind === "failed" && !dismissal?.hidden) {
      const href = safeNoticeHref(notice.href) || SMALL_MODEL_HREF;
      const reason = String(notice.text || "").trim() || tx("wb.briefModelUnavail", "小模型暂不可用");
      const prefix = summary?.at
        ? tx("wb.briefAsOf", "截至 {time}", { time: formatTime(summary.at) }) + " · "
        : "";
      foot = `<div class="wb-brief-foot${usesFallback ? " is-hint" : ""}" data-inline-notice>
        <span class="wb-brief-foot-txt">${esc(prefix + reason)}</span>
        <a class="wb-brief-foot-link" href="${esc(href)}" data-wb-brief-config>${esc(tx("wb.briefGoFix", "去处理"))}</a>
        ${dismissal?.button || ""}
      </div>`;
    } else if (state === "final") {
      const at = view.finalized_at || summary?.at;
      if (at) {
        const stamp = tx("wb.briefFinalizedAt", "定稿于 {time}", { time: formatFinalized(at) });
        foot = `<div class="wb-brief-foot"><span class="wb-brief-stamp">${esc(stamp)}</span></div>`;
      }
    } else if (state === "quiet") {
      const at = view.finalized_at || summary?.at;
      const stamp = at
        ? (view.finalized_at
          ? tx("wb.briefFinalizedAt", "定稿于 {time}", { time: formatFinalized(at) })
          : tx("wb.briefAsOf", "截至 {time}", { time: formatTime(at) }))
        : "";
      if (stamp || canRefresh) {
        foot = `<div class="wb-brief-foot">${stamp ? `<span class="wb-brief-stamp">${esc(stamp)}</span>` : "<span></span>"}${refreshBtn(false)}</div>`;
      }
    } else if (state === "none" && !summary) {
      foot = "";
    } else {
      // ready, or unconfigured/failed after notice was dismissed
      const stamp = summary?.at ? tx("wb.briefAsOf", "截至 {time}", { time: formatTime(summary.at) }) : "";
      if (stamp || canRefresh) {
        foot = `<div class="wb-brief-foot">${stamp ? `<span class="wb-brief-stamp">${esc(stamp)}</span>` : "<span></span>"}${refreshBtn(false)}</div>`;
      }
    }

    return `<section class="wb-agenda-brief${usesFallback && briefOpen ? " is-expanded" : ""}" aria-label="${aria}">
      ${labelHTML}
      ${body}
      ${foot}
    </section>`;
  }

  function createController({ api, onChange, toast }) {
    const byDate = new Map();
    const controllers = new Map();
    const inflightLang = new Map();
    const seqByDate = new Map();
    const loadingDates = new Set();
    const staleDates = new Set();
    const prevBeforeWriting = new Map();
    const lastRetryAt = new Map();
    const pendingRetry = new Map();

    const nextSeq = (dateKey) => {
      const n = (seqByDate.get(dateKey) || 0) + 1;
      seqByDate.set(dateKey, n);
      return n;
    };

    function persistView(dateKey, view) {
      const clean = cleanPersistableView(view);
      if (!dateKey || !clean) return;
      const store = readStore();
      store.views[dateKey] = { lang: currentLang(), at: Date.now(), view: clean };
      const entries = Object.entries(store.views)
        .sort((a, b) => (Number(b[1]?.at) || 0) - (Number(a[1]?.at) || 0))
        .slice(0, MAX_CACHED_VIEWS);
      store.views = Object.fromEntries(entries);
      writeStore(store);
    }

    function clearPersistedViews() {
      const store = readStore();
      if (!Object.keys(store.views).length) return;
      store.views = {};
      writeStore(store);
    }

    function hydrateView(dateKey) {
      if (!dateKey) return null;
      const entry = readStore().views[dateKey];
      if (!entry || !isValidPayload(entry.view) || entry.view.state === "writing") return null;
      if (entry.view.notice && entry.lang && entry.lang !== currentLang()) return null;
      return entry.view;
    }

    function rememberHeight(day, height) {
      if (day === 1 || !Number.isFinite(height) || height <= 40 || height > 1200) return;
      const rounded = Math.round(height * 100) / 100;
      const bucket = widthBucket();
      const dayKey = `${bucket}:${day}`;
      const anyKey = `${bucket}:any`;
      const store = readStore();
      if (
        Math.abs((Number(store.heights[dayKey]) || 0) - rounded) < 0.5 &&
        Math.abs((Number(store.heights[anyKey]) || 0) - rounded) < 0.5
      ) return;
      store.heights[dayKey] = rounded;
      store.heights[anyKey] = rounded;
      const keys = Object.keys(store.heights);
      if (keys.length > MAX_CACHED_HEIGHTS) {
        for (const k of keys.slice(0, keys.length - MAX_CACHED_HEIGHTS)) delete store.heights[k];
      }
      writeStore(store);
    }

    function getSavedHeight(day) {
      if (day === 1) return 0;
      const bucket = widthBucket();
      const heights = readStore().heights;
      const exact = Number(heights[`${bucket}:${day}`]);
      if (Number.isFinite(exact) && exact > 40) return exact;
      const fallback = Number(heights[`${bucket}:any`]);
      return Number.isFinite(fallback) && fallback > 40 ? fallback : 0;
    }

    function abortGet(dateKey) {
      const ctrl = controllers.get(dateKey);
      if (ctrl) {
        ctrl.abort();
        controllers.delete(dateKey);
        inflightLang.delete(dateKey);
      }
      loadingDates.delete(dateKey);
    }

    function getView(dateKey, day) {
      if (day === 1 || !dateKey) return null;
      if (byDate.has(dateKey)) return byDate.get(dateKey) || null;
      const hydrated = hydrateView(dateKey);
      if (hydrated) {
        byDate.set(dateKey, hydrated);
        return hydrated;
      }
      return null;
    }

    function isLoading(dateKey, day) {
      return day !== 1 && !!dateKey && loadingDates.has(dateKey);
    }

    function needsRetry(dateKey, day) {
      return day !== 1 && !!dateKey && staleDates.has(dateKey);
    }

    function exitWriting(dateKey, day, msg) {
      const cur = byDate.get(dateKey);
      if (!cur || cur.state !== "writing") return false;
      const savedPrev = prevBeforeWriting.get(dateKey);
      prevBeforeWriting.delete(dateKey);
      const restored = savedPrev || {
        ...cur,
        state: hasSummaryContent(cur.summary) ? "ready" : "none",
        can_refresh: day === 0,
      };
      if (typeof toast === "function") {
        byDate.set(dateKey, { ...restored, _refreshError: "" });
        if (msg) toast(msg, "attn");
      } else {
        byDate.set(dateKey, { ...restored, _refreshError: msg || "" });
      }
      return true;
    }

    function signature(dateKey, day) {
      const v = getView(dateKey, day);
      if (!v) return isLoading(dateKey, day) ? `loading:${getSavedHeight(day)}` : "";
      return JSON.stringify([
        v.date || "",
        v.state || "",
        v.summary || null,
        v.finalized_at || "",
        v.notice || null,
        !!v.can_refresh,
        v._refreshError || "",
      ]);
    }

    async function load(dateKey, day, { force = false } = {}) {
      if (day === 1 || !dateKey || typeof api !== "function") return null;
      const lang = currentLang();
      if (!force && controllers.has(dateKey) && inflightLang.get(dateKey) === lang) return null;
      abortGet(dateKey);
      const seq = nextSeq(dateKey);
      const ctrl = new AbortController();
      controllers.set(dateKey, ctrl);
      inflightLang.set(dateKey, lang);
      const hadView = !!getView(dateKey, day);
      if (!hadView) {
        loadingDates.add(dateKey);
        onChange?.();
      }
      const query = new URLSearchParams({ date: dateKey, lang });
      let committed = false;
      try {
        const raw = await api("/api/wb/day-summary?" + query, { signal: ctrl.signal });
        if (seqByDate.get(dateKey) !== seq || controllers.get(dateKey) !== ctrl) return null;
        if (isValidPayload(raw)) {
          loadingDates.delete(dateKey);
          staleDates.delete(dateKey);
          prevBeforeWriting.delete(dateKey);
          lastRetryAt.delete(dateKey);
          pendingRetry.delete(dateKey);
          byDate.set(dateKey, raw);
          persistView(dateKey, raw);
          committed = true;
          onChange?.();
          return raw;
        }
      } catch (err) {
        if (seqByDate.get(dateKey) !== seq || controllers.get(dateKey) !== ctrl || ctrl.signal.aborted) return null;
        const msg = err?.data?.error || err?.message || tx("wb.briefErrNoPrev", "简报生成失败");
        if (err?.status === 404 || err?.status === 409) {
          if (exitWriting(dateKey, day, err?.status === 409 ? msg : "")) {
            committed = true;
            onChange?.();
          }
        } else {
          console.warn("reading daily brief:", err);
          staleDates.add(dateKey);
          if (exitWriting(dateKey, day, msg)) {
            committed = true;
            onChange?.();
          }
        }
      } finally {
        if (controllers.get(dateKey) === ctrl) {
          controllers.delete(dateKey);
          inflightLang.delete(dateKey);
          const wasLoading = loadingDates.delete(dateKey);
          if (wasLoading && !committed && seqByDate.get(dateKey) === seq) onChange?.();
          const queued = pendingRetry.get(dateKey);
          pendingRetry.delete(dateKey);
          if (queued && staleDates.has(dateKey)) {
            void retryStale(dateKey, queued.day, { minGapMs: queued.minGapMs });
          }
        }
      }
      return null;
    }

    async function retryStale(dateKey, day, { minGapMs = 0 } = {}) {
      if (!needsRetry(dateKey, day)) return null;
      if (controllers.has(dateKey)) {
        const prev = pendingRetry.get(dateKey);
        const nextGap = prev ? Math.min(prev.minGapMs, minGapMs) : minGapMs;
        pendingRetry.set(dateKey, { day, minGapMs: nextGap });
        return null;
      }
      const now = Date.now();
      if (minGapMs > 0 && now - (lastRetryAt.get(dateKey) || 0) < minGapMs) return null;
      lastRetryAt.set(dateKey, now);
      return load(dateKey, day, { force: false });
    }

    async function refresh(dateKey, day) {
      if (day !== 0 || !dateKey || typeof api !== "function") return null;
      const prev = getView(dateKey, day);
      if (prev?.state === "writing") return null;
      abortGet(dateKey);
      const seq = nextSeq(dateKey);
      const lang = currentLang();
      prevBeforeWriting.set(dateKey, prev ? { ...prev, _refreshError: "" } : null);
      byDate.set(dateKey, {
        ...(prev || { date: dateKey, summary: null, finalized_at: null, notice: null, can_refresh: true }),
        state: "writing",
        _refreshError: "",
      });
      onChange?.();
      try {
        const next = await api("/api/wb/day-summary/refresh", {
          method: "POST",
          body: { date: dateKey, lang },
        });
        if (seqByDate.get(dateKey) !== seq) return null;
        prevBeforeWriting.delete(dateKey);
        if (isValidPayload(next)) {
          staleDates.delete(dateKey);
          lastRetryAt.delete(dateKey);
          pendingRetry.delete(dateKey);
          byDate.set(dateKey, next);
          persistView(dateKey, next);
          onChange?.();
          return next;
        }
      } catch (err) {
        if (seqByDate.get(dateKey) !== seq) return null;
        prevBeforeWriting.delete(dateKey);
        const code = err?.data?.code || "";
        const msg = err?.data?.error
          || (code === "read_only" ? tx("wb.briefErrReadOnly", "当前站点只读，请到主站点更新") : "")
          || err?.message
          || tx("wb.briefErrNoPrev", "简报生成失败");
        const fallback = prev || { date: dateKey, state: "none", summary: null, finalized_at: null, notice: null, can_refresh: true };
        if (typeof toast === "function") {
          byDate.set(dateKey, { ...fallback, _refreshError: "" });
          onChange?.();
          toast(msg, "attn");
        } else {
          byDate.set(dateKey, { ...fallback, _refreshError: msg });
          onChange?.();
        }
        if (err?.status === 409 && code !== "read_only") void load(dateKey, day, { force: true });
      }
      return null;
    }

    async function dismissHint(dateKey, day, kind = "unconfigured") {
      if (!dateKey || typeof api !== "function") return null;
      abortGet(dateKey);
      const seq = nextSeq(dateKey);
      const prev = getView(dateKey, day);
      const lang = currentLang();
      if (prev?.notice && prev.notice.kind === kind) {
        const nextLocal = { ...prev, notice: null };
        byDate.set(dateKey, nextLocal);
        persistView(dateKey, nextLocal);
        onChange?.();
      }
      try {
        const next = await api("/api/wb/day-summary/dismiss", {
          method: "POST",
          body: { date: dateKey, lang, kind },
        });
        if (seqByDate.get(dateKey) !== seq) return null;
        if (isValidPayload(next)) {
          staleDates.delete(dateKey);
          lastRetryAt.delete(dateKey);
          pendingRetry.delete(dateKey);
          byDate.set(dateKey, next);
          persistView(dateKey, next);
          onChange?.();
          return next;
        }
      } catch (err) {
        if (seqByDate.get(dateKey) !== seq) return null;
        console.warn("dismissing daily brief notice:", err);
        if (prev) {
          byDate.set(dateKey, prev);
          persistView(dateKey, prev);
          onChange?.();
        }
      }
      return null;
    }

    function reset() {
      for (const ctrl of controllers.values()) ctrl.abort();
      controllers.clear();
      inflightLang.clear();
      loadingDates.clear();
      pendingRetry.clear();
    }

    function invalidate() {
      for (const key of new Set([...byDate.keys(), ...controllers.keys(), ...seqByDate.keys(), ...staleDates.keys()])) {
        nextSeq(key);
      }
      reset();
      byDate.clear();
      staleDates.clear();
      prevBeforeWriting.clear();
      lastRetryAt.clear();
      clearPersistedViews();
    }

    return {
      getView,
      isLoading,
      needsRetry,
      retryStale,
      rememberHeight,
      getSavedHeight,
      signature,
      load,
      refresh,
      dismissHint,
      reset,
      invalidate,
    };
  }

  function modelCardHTML({ esc, ico }) {
    return `<section class="card set-sec wb-brief-model-card" id="wb-brief-model-card">
      <header><div><h4>${ico("cpu")}${esc(tx("wb.briefModelTitle", "今日简报"))}</h4></div></header>
      <div class="set-grid set-row-fields set-row-divided">
        <label class="set-row-field"><span class="set-row-key" id="wb-brief-provider-label">${esc(tx("wb.briefModelProvider", "提供方"))}</span><span class="set-row-val"><select id="wb-brief-provider" disabled></select></span></label>
        <label class="set-row-field"><span class="set-row-key" id="wb-brief-model-label">${esc(tx("wb.briefModelName", "模型"))}</span><span class="set-row-val"><select id="wb-brief-model" disabled></select></span></label>
      </div>
      <div class="kb-set-status set-row-field">
        <span class="kb-model-status" role="status"></span>
        <span class="set-row-acts">
          <button type="button" class="btn small" id="wb-brief-model-retry" hidden>${esc(tx("common.retry", "重试"))}</button>
          <button type="button" class="btn small primary" id="wb-brief-model-save" disabled>${esc(tx("common.save", "保存"))}</button>
        </span>
      </div>
    </section>`;
  }

  function mountModelCard(root, { api, toast, syncPick, esc, onSaved, initialDraft = null } = {}) {
    const card = root?.querySelector?.("#wb-brief-model-card");
    if (!card || typeof api !== "function") return null;
    const provider = card.querySelector("#wb-brief-provider");
    const model = card.querySelector("#wb-brief-model");
    const save = card.querySelector("#wb-brief-model-save");
    const retry = card.querySelector("#wb-brief-model-retry");
    const status = card.querySelector(".kb-model-status");
    if (!provider || !model || !save || !status) return null;

    let active = true;
    const abortCtrl = typeof AbortController === "function" ? new AbortController() : null;
    const live = () => active && card.isConnected;
    let providers = [];
    let saved = { provider_id: "", model: "" };
    let serverState = "unset";
    let serverCode = "";
    let loading = true;
    let saving = false;
    let edited = Boolean(initialDraft?.edited);
    let draftProvider = edited ? String(initialDraft.provider_id || "") : "";
    let draftModel = edited ? String(initialDraft.model || "") : "";
    let loadError = "";
    let saveError = "";
    let providerOptions = "";
    let modelOptions = "";

    const option = (value, label, disabled = false) =>
      `<option value="${esc(value)}"${disabled ? " disabled" : ""}>${esc(label)}</option>`;
    const unavailable = (value) => tx("wb.briefModelUnavailable", "{name}（已失效）", { name: value });
    const removedProviderLabel = () => tx("wb.briefModelRemovedProvider", "原提供方（已失效）");
    const providerLabel = (entry) =>
      window.duomuSmallModel?.providerDisplayName?.(entry) || entry.name || entry.id;
    const modelsFor = (id) => {
      const entry = providers.find((p) => p.id === id);
      return Array.isArray(entry?.models) ? entry.models : [];
    };

    function applyPayload(res) {
      providers = Array.isArray(res?.providers) ? res.providers : [];
      saved = {
        provider_id: String(res?.provider_id || ""),
        model: String(res?.model || ""),
      };
      serverState = typeof res?.state === "string" ? res.state : (saved.provider_id && saved.model ? "ready" : "unset");
      serverCode = typeof res?.code === "string" ? res.code : "";
    }

    function isSavedInvalid() {
      if (serverState === "unavailable") return true;
      if (!saved.provider_id && !saved.model) return false;
      const entry = providers.find((p) => p.id === saved.provider_id);
      if (!entry) return true;
      return !Array.isArray(entry.models) || !entry.models.includes(saved.model);
    }

    function drawChoices(id, name) {
      const choices = modelsFor(id);
      const providerMissing = Boolean(id && !providers.some((p) => p.id === id));
      const modelMissing = Boolean(name && !choices.includes(name));

      const nextProviderHTML = option("", tx("wb.briefModelPickProvider", "选择提供方")) +
        providers.map((entry) => option(entry.id, providerLabel(entry))).join("") +
        (providerMissing ? option(id, removedProviderLabel(), true) : "");
      if (providerOptions !== nextProviderHTML) {
        provider.innerHTML = providerOptions = nextProviderHTML;
      }
      if (provider.value !== id) provider.value = id;
      provider.disabled = saving || loading || (!providers.length && !id);

      const nextModelHTML = option("", tx("wb.briefModelPick", "选择模型")) +
        choices.map((value) => option(value, value)).join("") +
        (modelMissing ? option(name, unavailable(name), true) : "");
      if (modelOptions !== nextModelHTML) {
        model.innerHTML = modelOptions = nextModelHTML;
      }
      if (model.value !== name) model.value = name;
      model.disabled = saving || loading || !choices.length;

      for (const select of [provider, model]) {
        const pick = select._pick;
        if (pick) {
          const valEl = pick.querySelector(".pv");
          if (valEl) {
            valEl.id = select.id + "-value";
            pick.setAttribute("aria-labelledby", select.id + "-label " + valEl.id);
          }
        }
        syncPick?.(select);
      }

      const dirty = id !== saved.provider_id || name !== saved.model;
      const isClear = !id && !name;
      const isValidPick = Boolean(id && name && !providerMissing && choices.includes(name));
      save.disabled = saving || loading || !dirty || (!isClear && !isValidPick);
      if (retry) {
        retry.hidden = !loadError;
        retry.disabled = loading || saving;
      }
    }

    function drawStatus() {
      const id = provider.value || "";
      const name = model.value || "";
      const choices = modelsFor(id);
      const dirty = id !== saved.provider_id || name !== saved.model;
      const needsSmallModelPage = !loading && !loadError && !dirty &&
        (serverCode === "off" || serverCode === "no_provider" || serverCode === "no_key");
      const showingInvalid = !loading && !loadError && !dirty && isSavedInvalid();

      let html = "";
      let isErr = false;
      if (saveError) {
        html = esc(saveError);
        isErr = true;
      } else if (loadError) {
        html = esc(loadError);
        isErr = true;
      } else if (loading) {
        html = "";
      } else if (needsSmallModelPage) {
        const msg = serverCode === "off"
          ? tx("wb.briefModelCodeOff", "小模型未开启")
          : serverCode === "no_key"
            ? tx("wb.briefModelCodeNoKey", "尚未填写小模型密钥")
            : tx("wb.briefModelCodeNoProvider", "尚未添加小模型提供方");
        html = `${esc(msg)}<a class="wb-brief-model-ext" href="${SMALL_MODEL_HREF}">${esc(tx("wb.briefModelGoSmallModel", "去小模型页"))}</a>`;
        isErr = serverState === "unavailable";
      } else if (showingInvalid) {
        html = esc(tx("wb.briefModelInvalid", "已选模型已失效，请重新选择"));
        isErr = true;
      } else if (!providers.length && !saved.provider_id) {
        html = esc(tx("wb.briefModelNoProviders", "请先在「接入 → 小模型」添加提供方并勾选模型"));
      } else if (id && !choices.length && providers.some((p) => p.id === id)) {
        html = esc(tx("wb.briefModelNoChoices", "当前提供方暂无已勾选模型"));
      } else if (dirty) {
        if (!id && !name) html = esc(tx("wb.briefModelClearPending", "保存后将清除已选模型"));
        else if (id && !name) html = esc(tx("wb.briefModelPickNeeded", "请选择模型"));
        else html = esc(tx("wb.briefModelUnsaved", "已选好 · 点保存生效"));
      } else if (serverState === "ready" || (saved.provider_id && saved.model)) {
        html = esc(tx("wb.briefModelReady", "已就绪"));
      } else {
        html = esc(tx("wb.briefModelUnselected", "未选择小模型"));
      }

      if (status._html !== html) {
        status.innerHTML = status._html = html;
      }
      status.classList.toggle("kb-set-err", isErr);
    }

    function refresh() {
      const nextProv = edited ? draftProvider : saved.provider_id;
      const nextMod = edited ? draftModel : saved.model;
      drawChoices(nextProv, nextMod);
      drawStatus();
    }

    async function loadModel() {
      const res = await api("/api/wb/day-summary/model", { signal: abortCtrl?.signal });
      if (!live()) return;
      applyPayload(res);
    }

    async function init() {
      loading = true;
      loadError = "";
      refresh();
      try {
        await loadModel();
      } catch (err) {
        if (!live() || abortCtrl?.signal?.aborted) return;
        if (err?.status === 404 || err?.status === 409) {
          card.hidden = true;
          return;
        }
        loadError = err?.data?.error || err?.message || tx("wb.briefModelUnavail", "小模型暂不可用");
      } finally {
        loading = false;
        if (live()) refresh();
      }
    }

    async function submit() {
      if (saving || loading) return;
      const selection = { provider_id: provider.value || "", model: model.value || "" };
      saving = true;
      saveError = "";
      refresh();
      try {
        const res = await api("/api/wb/day-summary/model", {
          method: "POST",
          body: selection,
          signal: abortCtrl?.signal,
        });
        if (!live()) return;
        applyPayload(res && typeof res === "object" && "provider_id" in res ? res : { ...selection, providers });
        edited = false;
        draftProvider = "";
        draftModel = "";
        toast?.(tx("wb.briefModelSaved", "已保存"));
        onSaved?.(saved);
      } catch (err) {
        if (!live() || abortCtrl?.signal?.aborted) return;
        saveError = err?.data?.error || err?.message || tx("wb.briefModelUnavail", "小模型暂不可用");
        try { await loadModel(); } catch {}
      } finally {
        saving = false;
        if (live()) refresh();
      }
    }

    provider.addEventListener("change", () => {
      edited = true;
      draftProvider = provider.value || "";
      draftModel = "";
      saveError = "";
      drawChoices(draftProvider, draftModel);
      drawStatus();
    });
    model.addEventListener("change", () => {
      edited = true;
      draftProvider = provider.value || "";
      draftModel = model.value || "";
      saveError = "";
      refresh();
    });
    save.addEventListener("click", () => { void submit(); });
    retry?.addEventListener("click", () => { void init(); });

    void init();

    return {
      captureDraft() {
        return edited ? { edited: true, provider_id: draftProvider, model: draftModel } : null;
      },
      destroy() {
        active = false;
        abortCtrl?.abort();
      },
    };
  }

  window.duomuWorkbenchTodayBrief = {
    SMALL_MODEL_HREF,
    WB_SETTINGS_MODEL_HREF,
    dateKeyOf,
    isValidPayload,
    renderCard,
    createController,
    modelCardHTML,
    mountModelCard,
  };
})();
