duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get $() { return $; },
    get $$() { return $$; },
    get tx() { return tx; },
    get refreshAllForLang() { return refreshAllForLang; },
    get store() { return store; },
    get onDraftChange() { return onDraftChange; },
    get notifyDraftChange() { return notifyDraftChange; },
    get narrowMQ() { return narrowMQ; },
    get shortMQ() { return shortMQ; },
    get narrow() { return narrow; },
    get wideMQ() { return wideMQ; },
    get touchMQ() { return touchMQ; },
    get isMobileDevice() { return isMobileDevice; },
    get AGENT_LABEL() { return AGENT_LABEL; },
    get ctxHTML() { return ctxHTML; },
    get composing() { return composing; },
    get createRenderer() { return createRenderer; },
    get esc() { return esc; },
    get unesc() { return unesc; },
    get inboxLink() { return inboxLink; },
    get replaceBareLinks() { return replaceBareLinks; },
    get replaceBareURLs() { return replaceBareURLs; },
    get reEsc() { return reEsc; },
    get normMsg() { return normMsg; },
    get replayClass() { return replayClass; },
    get tilde() { return tilde; },
    get hhmm() { return hhmm; },
    get calendarDate() { return calendarDate; },
    get sepTime() { return sepTime; },
    get fullTime() { return fullTime; },
    get when() { return when; },
    get GLYPHS() { return GLYPHS; },
    get AGENT_KINDS() { return AGENT_KINDS; },
    get shortKind() { return shortKind; },
    get KIND_LABEL() { return KIND_LABEL; },
    get STATUS_LABEL() { return STATUS_LABEL; },
    get ROUTER() { return ROUTER; },
    get isLocalRouter() { return isLocalRouter; },
    get isRouterHistory() { return isRouterHistory; },
    get SOURCE_LABEL() { return SOURCE_LABEL; },
    get ico() { return ico; },
    get cardTitle() { return cardTitle; },
    get fileQuotes() { return fileQuotes; },
    get sourceMark() { return sourceMark; },
    get duomuStatus() { return duomuStatus; },
    get quietRouterBackground() { return quietRouterBackground; },
    get duomuDot() { return duomuDot; },
    get sessionGlyph() { return sessionGlyph; },
    get glyph() { return glyph; },
    get sleep() { return sleep; },
    get noteBuild() { return noteBuild; },
    get webBuild() { return webBuild; },
    get noteControllerBuild() { return noteControllerBuild; },
    get offerReload() { return offerReload; },
    get hardReload() { return hardReload; },
    get setSWRegistration() { return setSWRegistration; },
  };

  const $ = (s, el = document) => el.querySelector(s);
  const $$ = (s, el = document) => [...el.querySelectorAll(s)];
  const tx = (key, zh, vars) => globalThis.DuomuI18n
    ? globalThis.DuomuI18n.t(key, vars, zh)
    : vars ? String(zh).replace(/\{(\w+)\}/g, (_, k) => (vars[k] ?? "")) : zh;
  const STORAGE_PREFIX = "duomu.";
  const LEGACY_STORAGE_PREFIX = "collie.";
  (function migrateBrowserStorage() {
    for (const st of [globalThis.localStorage, globalThis.sessionStorage]) {
      if (!st) continue;
      try {
        for (const k of Object.keys(st)) {
          if (!k.startsWith(LEGACY_STORAGE_PREFIX)) continue;
          const nk = STORAGE_PREFIX + k.slice(LEGACY_STORAGE_PREFIX.length);
          if (st.getItem(nk) === null) st.setItem(nk, st.getItem(k));
          st.removeItem(k);
        }
      } catch {}
    }
  })();
  const store = {
    get(k, d) { try { const v = localStorage.getItem("duomu." + k); return v == null ? d : JSON.parse(v); } catch { return d; } },
    set(k, v) { try { localStorage.setItem("duomu." + k, JSON.stringify(v)); return true; } catch { return false; } },
    del(k) { try { localStorage.removeItem("duomu." + k); } catch {} },
    keys(prefix = "") {
      try {
        const full = "duomu." + prefix;
        return Object.keys(localStorage).filter((k) => k.startsWith(full)).map((k) => k.slice("duomu.".length));
      } catch { return []; }
    },
  };
  const DRAFT_CHANGE = "compose-change";
  const draftChannel = window.BroadcastChannel ? new BroadcastChannel("duomu-drafts") : null;
  function onDraftChange(listener) {
    if (draftChannel) draftChannel.addEventListener("message", (e) => listener(e.data));
    else addEventListener("storage", (e) => {
      if (e.key === "duomu." + DRAFT_CHANGE && e.newValue) listener(JSON.parse(e.newValue));
    });
  }
  function notifyDraftChange(key, indexOnly = false, meta) {
    const change = { key, indexOnly, meta };
    if (draftChannel) draftChannel.postMessage(change);
    else store.set(DRAFT_CHANGE, { ...change, id: shared.draftStorage.newID() });
  }
  // One column: phones, including a phone held sideways (too short for two).
  // The same queries guard the phone layout in app.css.
  const narrowMQ = matchMedia("(max-width: 599.98px), (max-height: 500px) and (pointer: coarse)");
  const shortMQ = matchMedia("(max-height: 500px) and (pointer: coarse)");
  const narrow = () => narrowMQ.matches;
  // Wide enough for panels beside the conversation, not over it (app.css).
  const wideMQ = matchMedia("(min-width: 1001px)");
  // A touch screen with no hover: a phone or tablet, where Enter in a message
  // box makes a new line and the send button sends.
  const touchMQ = matchMedia("(hover: none) and (pointer: coarse)");
  // Device class for per-endpoint UI preferences, independent of viewport size or zoom.
  function isMobileDevice() {
    if (navigator.userAgentData?.mobile === true) return true;
    const ua = navigator.userAgent || "";
    if (/Android|iPhone|iPad|iPod|Mobile/i.test(ua)) return true;
    if (/Macintosh/.test(ua) && (navigator.maxTouchPoints || 0) > 1) return true;
    return touchMQ.matches;
  }
  const AGENT_LABEL = { claude: "Claude Code", codex: "Codex", agy: "Antigravity" };
  // "上下文 12% · 120k / 1000k": how full a session's context window is. A
  // phone header drops the token counts (.ctx-n), the narrowest the label too.
  const fmtTokens = (n) => Math.round(n / 1000) + "k";
  const ctxHTML = (pct, used, window) => `<span class="ctx-l">${globalThis.DuomuI18n?.t("ctx.label") ?? "上下文 "}</span>${+pct}%` + (used && window ? `<span class="ctx-n"> · ${fmtTokens(used)} / ${fmtTokens(window)}</span>` : "");
  // An Enter or Escape that belongs to the input method, not the page.
  const composing = (e) => e.isComposing || e.keyCode === 229;
  const { createRenderer, esc, unesc, inboxLink, replaceBareLinks, replaceBareURLs } = window.duomuMarkdown;
  const reEsc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const normMsg = (t) => String(t || "").replace(/\s+/g, " ").trim();
  // Start a one-shot animation class again, even if it is still on.
  const replayClass = (el, cls) => { el.classList.remove(cls); void el.offsetWidth; el.classList.add(cls); };
  const tilde = (p) => (p || "").replace(/^\/Users\/[^/]+|^\/home\/[^/]+/, "~");
  // Built once: toLocale*String with options makes a formatter per call.
  const HHMM = new Intl.DateTimeFormat([], { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const FULL_TIME = new Intl.DateTimeFormat([], { year: "numeric", month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
  const MONTH_DAY = new Intl.DateTimeFormat([], { month: "numeric", day: "numeric" });
  const EN_SHORT_DATE = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" });
  const EN_SHORT_DATE_YEAR = new Intl.DateTimeFormat("en-US", { year: "numeric", month: "short", day: "numeric" });
  const hhmm = (t) => { const d = new Date(t); return isNaN(d) ? "" : HHMM.format(d); };
  const calendarDate = (d, now) => {
    if (globalThis.DuomuI18n?.isEn?.()) {
      return d.getFullYear() === now.getFullYear() ? EN_SHORT_DATE.format(d) : EN_SHORT_DATE_YEAR.format(d);
    }
    return (d.getFullYear() === now.getFullYear() ? "" : d.getFullYear() + "年") + `${d.getMonth() + 1}月${d.getDate()}日`;
  };
  // 21:52 today, 昨天 18:30 / Yesterday 18:30, 11月18日 18:30 / Nov 18 18:30 before that.
  const sepTime = (t) => {
    const d = new Date(t), now = new Date(), y = new Date(now);
    if (isNaN(d)) return "";
    y.setDate(y.getDate() - 1);
    if (d.toDateString() === now.toDateString()) return hhmm(t);
    const label = d.getFullYear() === now.getFullYear() && d.toDateString() === y.toDateString()
      ? (globalThis.DuomuI18n?.t("common.yesterday") ?? "昨天") : calendarDate(d, now);
    return label + " " + hhmm(t);
  };
  const fullTime = (t) => { const d = new Date(t); return isNaN(d) ? "" : FULL_TIME.format(d); };
  const when = (t) => {
    const d = new Date(t); if (isNaN(d)) return "";
    const today = new Date().toDateString() === d.toDateString();
    return today ? hhmm(t) : MONTH_DAY.format(d) + " " + hhmm(t);
  };

  // ───────────────────────────── icons & labels
  // Claude and Codex show their makers' marks, unchanged, only to say which
  // agent a row is; the marks stay their owners' trademarks. Claude: Simple
  // Icons `claude.svg` (CC0 for the file) in Anthropic's coral. Codex: the
  // OpenAI Blossom, openai/openai-cookbook `chatgpt-blossom-black.svg`, drawn
  // in the text color so it dims with the row like the line icons.
  // Antigravity: the mark from antigravity.google `favicon.svg` without its
  // backdrop circle, as an image so its masks and filters keep their own ids.
  const GLYPHS = {
    claude: '<svg viewBox="0 0 24 24"><path fill="#D97757" stroke="none" d="m4.7144 15.9555 4.7174-2.6471.079-.2307-.079-.1275h-.2307l-.7893-.0486-2.6956-.0729-2.3375-.0971-2.2646-.1214-.5707-.1215-.5343-.7042.0546-.3522.4797-.3218.686.0608 1.5179.1032 2.2767.1578 1.6514.0972 2.4468.255h.3886l.0546-.1579-.1336-.0971-.1032-.0972L6.973 9.8356l-2.55-1.6879-1.3356-.9714-.7225-.4918-.3643-.4614-.1578-1.0078.6557-.7225.8803.0607.2246.0607.8925.686 1.9064 1.4754 2.4893 1.8336.3643.3035.1457-.1032.0182-.0728-.164-.2733-1.3539-2.4467-1.445-2.4893-.6435-1.032-.17-.6194c-.0607-.255-.1032-.4674-.1032-.7285L6.287.1335 6.6997 0l.9957.1336.419.3642.6192 1.4147 1.0018 2.2282 1.5543 3.0296.4553.8985.2429.8318.091.255h.1579v-.1457l.1275-1.706.2368-2.0947.2307-2.6957.0789-.7589.3764-.9107.7468-.4918.5828.2793.4797.686-.0668.4433-.2853 1.8517-.5586 2.9021-.3643 1.9429h.2125l.2429-.2429.9835-1.3053 1.6514-2.0643.7286-.8196.85-.9046.5464-.4311h1.0321l.759 1.1293-.34 1.1657-1.0625 1.3478-.8804 1.1414-1.2628 1.7-.7893 1.36.0729.1093.1882-.0183 2.8535-.607 1.5421-.2794 1.8396-.3157.8318.3886.091.3946-.3278.8075-1.967.4857-2.3072.4614-3.4364.8136-.0425.0304.0486.0607 1.5482.1457.6618.0364h1.621l3.0175.2247.7892.522.4736.6376-.079.4857-1.2142.6193-1.6393-.3886-3.825-.9107-1.3113-.3279h-.1822v.1093l1.0929 1.0686 2.0035 1.8092 2.5075 2.3314.1275.5768-.3218.4554-.34-.0486-2.2039-1.6575-.85-.7468-1.9246-1.621h-.1275v.17l.4432.6496 2.3436 3.5214.1214 1.0807-.17.3521-.6071.2125-.6679-.1214-1.3721-1.9246L14.38 17.959l-1.1414-1.9428-.1397.079-.674 7.2552-.3156.3703-.7286.2793-.6071-.4614-.3218-.7468.3218-1.4753.3886-1.9246.3157-1.53.2853-1.9004.17-.6314-.0121-.0425-.1397.0182-1.4328 1.9672-2.1796 2.9446-1.7243 1.8456-.4128.164-.7164-.3704.0667-.6618.4008-.5889 2.386-3.0357 1.4389-1.882.929-1.0868-.0062-.1579h-.0546l-6.3385 4.1164-1.1293.1457-.4857-.4554.0608-.7467.2307-.2429 1.9064-1.3114Z"/></svg>',
    codex: '<svg viewBox="179 179 358 358"><path fill="currentColor" stroke="none" d="M508.749 317.399C516.777 287.314 508.991 253.884 485.389 230.282C461.788 206.681 428.36 198.895 398.273 206.923C376.231 184.928 343.39 174.956 311.148 183.596C278.906 192.234 255.45 217.292 247.36 247.361C217.291 255.451 192.233 278.91 183.595 311.149C174.957 343.391 184.927 376.232 206.924 398.274C198.896 428.359 206.683 461.789 230.284 485.391C253.885 508.992 287.313 516.779 317.401 508.75C339.442 530.745 372.286 540.717 404.525 532.079C436.767 523.441 460.223 498.384 468.313 468.315C498.383 460.224 523.44 436.766 532.078 404.526C540.716 372.285 530.747 339.443 508.749 317.402V317.399ZM470.899 244.776C486.892 260.77 493.488 282.601 490.687 303.412L415.577 260.046C412.411 258.218 408.509 258.218 405.345 260.046L317.401 310.82V277.526C317.401 275.191 318.652 273.005 320.676 271.837L387.644 233.174C414.178 218.353 448.346 222.223 470.901 244.776H470.899ZM357.837 311.144L398.275 334.491V381.185L357.837 404.532L317.398 381.185V334.491L357.837 311.144ZM264.776 269.693C265.207 239.305 285.644 211.649 316.453 203.393C338.3 197.54 360.505 202.744 377.127 215.573L302.014 258.937C298.848 260.764 296.898 264.144 296.898 267.798V369.346L268.065 352.699C266.043 351.531 264.776 349.353 264.776 347.017V269.691V269.693ZM203.391 316.454C209.244 294.608 224.854 277.978 244.276 269.999V356.73C244.276 360.384 246.226 363.763 249.392 365.591L337.337 416.365L308.503 433.013C306.481 434.181 303.961 434.188 301.939 433.02L234.971 394.357C208.868 378.789 195.138 347.261 203.391 316.454ZM244.775 470.9C228.781 454.906 222.186 433.075 224.986 412.264L300.096 455.63C303.263 457.457 307.164 457.457 310.328 455.63L398.273 404.856V438.149C398.273 440.485 397.022 442.671 394.997 443.839L328.029 482.502C301.495 497.322 267.327 493.452 244.772 470.9H244.775ZM450.897 445.982C450.466 476.371 430.029 504.027 399.22 512.283C377.373 518.136 355.168 512.932 338.547 500.102L413.659 456.738C416.826 454.911 418.775 451.532 418.775 447.877V346.329L447.609 362.977C449.631 364.145 450.897 366.323 450.897 368.659V445.985V445.982ZM512.282 399.221C506.429 421.068 490.819 437.697 471.397 445.676V358.946C471.397 355.292 469.448 351.912 466.281 350.085L378.336 299.311L407.17 282.663C409.192 281.495 411.712 281.487 413.734 282.655L480.702 321.318C506.805 336.887 520.536 368.415 512.282 399.221Z"/></svg>',
    agy: '<svg viewBox="0 0 24 24"><image href="data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjExLjUgMTMuMiA4OCA4OCIgZmlsbD0ibm9uZSI+PGc+PHBhdGggZD0iTTg5LjY5OTIgOTMuNjk1Qzk0LjM2NTkgOTcuMTk1IDEwMS4zNjYgOTQuODYxNyA5NC45NDkyIDg4LjQ0NUM3NS42OTkyIDY5Ljc3ODMgNzkuNzgyNSAxOC40NDUgNTUuODY1OSAxOC40NDVDMzEuOTQ5MiAxOC40NDUgMzYuMDMyNSA2OS43NzgzIDE2Ljc4MjUgODguNDQ1QzkuNzgyNTEgOTUuNDQ1IDE3LjM2NTggOTcuMTk1IDIyLjAzMjUgOTMuNjk1QzQwLjExNTkgODEuNDQ1IDM4Ljk0OTIgNTkuODYxNyA1NS44NjU5IDU5Ljg2MTdDNzIuNzgyNSA1OS44NjE3IDcxLjYxNTkgODEuNDQ1IDg5LjY5OTIgOTMuNjk1WiIgZmlsbD0iIzMxODZGRiIvPjxtYXNrIGlkPSJhZ19mYXZfbSIgc3R5bGU9Im1hc2stdHlwZTphbHBoYSIgbWFza1VuaXRzPSJ1c2VyU3BhY2VPblVzZSIgeD0iMTMiIHk9IjE4IiB3aWR0aD0iODUiIGhlaWdodD0iNzgiPjxwYXRoIGQ9Ik04OS42OTkyIDkzLjY5NUM5NC4zNjU5IDk3LjE5NSAxMDEuMzY2IDk0Ljg2MTcgOTQuOTQ5MiA4OC40NDVDNzUuNjk5MiA2OS43NzgzIDc5Ljc4MjUgMTguNDQ1IDU1Ljg2NTkgMTguNDQ1QzMxLjk0OTIgMTguNDQ1IDM2LjAzMjUgNjkuNzc4MyAxNi43ODI1IDg4LjQ0NUM5Ljc4MjUxIDk1LjQ0NSAxNy4zNjU4IDk3LjE5NSAyMi4wMzI1IDkzLjY5NUM0MC4xMTU5IDgxLjQ0NSAzOC45NDkyIDU5Ljg2MTcgNTUuODY1OSA1OS44NjE3QzcyLjc4MjUgNTkuODYxNyA3MS42MTU5IDgxLjQ0NSA4OS42OTkyIDkzLjY5NVoiIGZpbGw9ImJsYWNrIi8+PC9tYXNrPjxnIG1hc2s9InVybCgjYWdfZmF2X20pIj48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2YwKSI+PGVsbGlwc2UgY3g9IjIyLjc4NzMiIGN5PSIyNi44MDk4IiByeD0iMjIuNzg3MyIgcnk9IjI2LjgwOTgiIHRyYW5zZm9ybT0ibWF0cml4KC0wLjExMjc4NCAwLjk5MzYyIC0wLjk5MzYyIC0wLjExMjc4MSA2Ni4yNDczIC0xNS41MzQ0KSIgZmlsbD0iI0ZGRTQzMiIvPjwvZz48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2YxKSI+PGVsbGlwc2UgY3g9Ijk2LjQ5MSIgY3k9IjM1LjEyMzEiIHJ4PSIyOS41MDA3IiByeT0iMzAuMTQ5MiIgdHJhbnNmb3JtPSJyb3RhdGUoNzYuOTI0MyA5Ni40OTEgMzUuMTIzMSkiIGZpbGw9IiNGQzQxM0QiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mMikiPjxlbGxpcHNlIGN4PSI5LjAyOTg4IiBjeT0iNDEuNjY0NyIgcng9IjMwLjgzMiIgcnk9IjM5Ljk0MTciIHRyYW5zZm9ybT0icm90YXRlKDc0LjEyNTcgOS4wMjk4OCA0MS42NjQ3KSIgZmlsbD0iIzAwQjk1QyIvPjwvZz48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2YzKSI+PGVsbGlwc2UgY3g9IjExLjIyMTIiIGN5PSI0Mi44OTE1IiByeD0iMzAuMjIiIHJ5PSIzMy4yNjk1IiB0cmFuc2Zvcm09InJvdGF0ZSg0NS42MDY1IDExLjIyMTIgNDIuODkxNSkiIGZpbGw9IiMwMEI5NUMiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mNCkiPjxlbGxpcHNlIGN4PSI3NS43NTQ2IiBjeT0iMTA0LjgyMiIgcng9IjI5LjAxNzciIHJ5PSIyNy45NDMiIHRyYW5zZm9ybT0icm90YXRlKDc2LjkyNDMgNzUuNzU0NiAxMDQuODIyKSIgZmlsbD0iIzMxODZGRiIvPjwvZz48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2Y1KSI+PGVsbGlwc2UgY3g9IjMzLjU2NjEiIGN5PSIzNS40MDQzIiByeD0iMzMuNTY2MSIgcnk9IjM1LjQwNDMiIHRyYW5zZm9ybT0ibWF0cml4KC0wLjQwOTUzOSAwLjkxMjI5MyAtMC45MTIyOTQgLTAuNDA5NTM3IDEwMS4yNSAtMTUuMTY3NCkiIGZpbGw9IiNGQkJDMDQiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mNikiPjxwYXRoIGQ9Ik0yLjU2ODAyIDE0OS42OTVDLTE1LjgxMTYgMTQyLjQ4IDE1LjU5ODcgODMuMTE2MyAyMy40MDkzIDYzLjIyMDNDMzEuMjIgNDMuMzI0NCA1Mi40NTE0IDMzLjA0NDcgNzAuODMxIDQwLjI2Qzg5LjIxMDcgNDcuNDc1MyAxMTAuOTk2IDg3LjIxNjIgMTAzLjE4NSAxMDcuMTEyQzk1LjM3NDIgMTI3LjAwOCAyMC45NDc3IDE1Ni45MSAyLjU2ODAyIDE0OS42OTVaIiBmaWxsPSIjMzE4NkZGIi8+PC9nPjxnIGZpbHRlcj0idXJsKCNhZ19mYXZfZjcpIj48cGF0aCBkPSJNMTEzLjkzNCA3NS44MDc5QzEwOS4wMTMgODEuNTUwOSA5Ni4xNzI0IDc4LjYyMjQgODUuMjUzIDY5LjI2NjdDNzQuMzMzNSA1OS45MTEgNjkuNDcwNCA0Ny42NzExIDc0LjM5MSA0MS45MjhDNzkuMzExNiAzNi4xODUgOTIuMTUyNSAzOS4xMTM2IDEwMy4wNzIgNDguNDY5MkMxMTMuOTkxIDU3LjgyNDkgMTE4Ljg1NSA3MC4wNjQ4IDExMy45MzQgNzUuODA3OVoiIGZpbGw9IiM3NDlCRkYiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mOCkiPjxlbGxpcHNlIGN4PSI5Mi42MTEiIGN5PSIyMy43OTYyIiByeD0iNDQuMjQxMSIgcnk9IjI3LjUwMTYiIHRyYW5zZm9ybT0icm90YXRlKDM0LjA3NjMgOTIuNjExIDIzLjc5NjIpIiBmaWxsPSIjRkM0MTNEIi8+PC9nPjxnIGZpbHRlcj0idXJsKCNhZ19mYXZfZjkpIj48ZWxsaXBzZSBjeD0iMjMuNDk0OSIgY3k9IjI5LjU4ODciIHJ4PSIyMy43MDcxIiByeT0iMTMuNzg2OSIgdHJhbnNmb3JtPSJyb3RhdGUoMTEyLjUxNiAyMy40OTQ5IDI5LjU4ODcpIiBmaWxsPSIjRkZFRTQ4Ii8+PC9nPjwvZz48L2c+PGRlZnM+PGZpbHRlciBpZD0iYWdfZmF2X2YwIiB4PSIyLjQ5MzQ4IiB5PSItMjYuNTQyMyIgd2lkdGg9IjY5LjA4OTkiIGhlaWdodD0iNjEuMjUyNSIgZmlsdGVyVW5pdHM9InVzZXJTcGFjZU9uVXNlIiBjb2xvci1pbnRlcnBvbGF0aW9uLWZpbHRlcnM9InNSR0IiPjxmZUdhdXNzaWFuQmx1ciBzdGREZXZpYXRpb249IjMuODkwMzQiLz48L2ZpbHRlcj48ZmlsdGVyIGlkPSJhZ19mYXZfZjEiIHg9IjI4Ljc1MjQiIHk9Ii0zMi4wMzMzIiB3aWR0aD0iMTM1LjQ3NyIgaGVpZ2h0PSIxMzQuMzEzIiBmaWx0ZXJVbml0cz0idXNlclNwYWNlT25Vc2UiIGNvbG9yLWludGVycG9sYXRpb24tZmlsdGVycz0ic1JHQiI+PGZlR2F1c3NpYW5CbHVyIHN0ZERldmlhdGlvbj0iMTguODA3OCIvPjwvZmlsdGVyPjxmaWx0ZXIgaWQ9ImFnX2Zhdl9mMiIgeD0iLTYyLjI4ODQiIHk9Ii0yMS45MjUzIiB3aWR0aD0iMTQyLjYzNyIgaGVpZ2h0PSIxMjcuMTgiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSIxNS45ODg0Ii8+PC9maWx0ZXI+PGZpbHRlciBpZD0iYWdfZmF2X2YzIiB4PSItNTIuNTY5NyIgeT0iLTIwLjgzNDYiIHdpZHRoPSIxMjcuNTgyIiBoZWlnaHQ9IjEyNy40NTIiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSIxNS45ODg0Ii8+PC9maWx0ZXI+PGZpbHRlciBpZD0iYWdfZmF2X2Y0IiB4PSIxNy4zNjE5IiB5PSI0NS40NjQ2IiB3aWR0aD0iMTE2Ljc4NiIgaGVpZ2h0PSIxMTguNzE1IiBmaWx0ZXJVbml0cz0idXNlclNwYWNlT25Vc2UiIGNvbG9yLWludGVycG9sYXRpb24tZmlsdGVycz0ic1JHQiI+PGZlR2F1c3NpYW5CbHVyIHN0ZERldmlhdGlvbj0iMTUuMTkzNyIvPjwvZmlsdGVyPjxmaWx0ZXIgaWQ9ImFnX2Zhdl9mNSIgeD0iLTcuNDQ3NjUiIHk9Ii02MC40NzM3IiB3aWR0aD0iMTI1LjMwMyIgaGVpZ2h0PSIxMjIuODU4IiBmaWx0ZXJVbml0cz0idXNlclNwYWNlT25Vc2UiIGNvbG9yLWludGVycG9sYXRpb24tZmlsdGVycz0ic1JHQiI+PGZlR2F1c3NpYW5CbHVyIHN0ZERldmlhdGlvbj0iMTMuNzY5OCIvPjwvZmlsdGVyPjxmaWx0ZXIgaWQ9ImFnX2Zhdl9mNiIgeD0iLTI3LjcwODYiIHk9IjEzLjM1OTciIHdpZHRoPSIxNTcuMTE5IiBoZWlnaHQ9IjE2Mi4wMjkiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSIxMi4yOTciLz48L2ZpbHRlcj48ZmlsdGVyIGlkPSJhZ19mYXZfZjciIHg9IjUwLjQ2MzgiIHk9IjE2Ljk4MSIgd2lkdGg9Ijg3LjM5NzMiIGhlaWdodD0iODMuNzczOCIgZmlsdGVyVW5pdHM9InVzZXJTcGFjZU9uVXNlIiBjb2xvci1pbnRlcnBvbGF0aW9uLWZpbHRlcnM9InNSR0IiPjxmZUdhdXNzaWFuQmx1ciBzdGREZXZpYXRpb249IjExLjAwMzYiLz48L2ZpbHRlcj48ZmlsdGVyIGlkPSJhZ19mYXZfZjgiIHg9IjM0LjI2MDQiIHk9Ii0yOC40NTciIHdpZHRoPSIxMTYuNzAxIiBoZWlnaHQ9IjEwNC41MDYiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSI5LjI5Mzg1Ii8+PC9maWx0ZXI+PGZpbHRlciBpZD0iYWdfZmF2X2Y5IiB4PSItMTUuMTUyMiIgeT0iLTE1Ljk0OTMiIHdpZHRoPSI3Ny4yOTQxIiBoZWlnaHQ9IjkxLjA3NiIgZmlsdGVyVW5pdHM9InVzZXJTcGFjZU9uVXNlIiBjb2xvci1pbnRlcnBvbGF0aW9uLWZpbHRlcnM9InNSR0IiPjxmZUdhdXNzaWFuQmx1ciBzdGREZXZpYXRpb249IjExLjUwMjciLz48L2ZpbHRlcj48L2RlZnM+PC9zdmc+" width="24" height="24"/></svg>',
    agent: '<svg viewBox="0 0 32 32"><circle cx="16" cy="16" r="10"/><path d="M12 15h.01M20 15h.01M12 20c2.4 1.8 5.6 1.8 8 0"/></svg>',
    shell: '<svg viewBox="0 0 32 32"><rect x="4" y="6" width="24" height="20" rx="3"/><path d="M9 13l4 3-4 3M15 20h7"/></svg>',
    get collie() {
      const src = typeof document !== "undefined" && document.documentElement?.dataset?.theme === "dark" ? "/icon-dark.svg" : "/icon.svg";
      return `<img src="${src}" alt="" style="width:20px;height:20px">`;
    },
  };
  // The agents Duomu starts, as the pickers name them; settings call agy
  // "antigravity".
  const AGENT_KINDS = [["claude", "Claude"], ["codex", "Codex"], ["agy", "Antigravity"]];
  const shortKind = (k) => (k === "antigravity" ? "agy" : k || "");
  const KIND_LABEL = { claude: "claude", codex: "codex", agy: "antigravity", antigravity: "antigravity" };
  const liveLabels = (prefix, zh) => new Proxy(zh, {
    get(target, prop) {
      if (typeof prop === "string" && Object.prototype.hasOwnProperty.call(target, prop)) {
        return globalThis.DuomuI18n?.t(prefix + prop) ?? target[prop];
      }
      return target[prop];
    },
  });
  const STATUS_ZH = {
    idle: "空闲", working: "工作中", compacting: "正在压缩上下文", waiting: "在等后台任务", blocked: "等你确认", done: "已完成", unknown: "运行中", shell: "终端",
    asleep: "休眠中", starting: "启动中", gone: "已退出", failed: "启动失败", retrying: "重试中", error: "运行出错",
  };
  const STATUS_LABEL = liveLabels("status.", STATUS_ZH);
  const ROUTER = "collie";
  const isDuomuActor = (name) => {
    const v = String(name || "").trim().toLowerCase();
    return v === ROUTER || v === "router" || v === "duomu";
  };
  const displayActor = (name, fallback = "") => {
    const v = String(name || "").trim();
    if (!v) return fallback;
    return isDuomuActor(v) ? "Duomu" : v;
  };
  globalThis.duomuActor = { isDuomu: isDuomuActor, display: displayActor };
  const isLocalRouter = (a) => a.is_router && !a.hub;
  const isRouterHistory = (h) => h.is_router ?? (h.name === ROUTER);
  // Duomu is one conversation to the human; the session behind it is an
  // implementation detail. "done" just means a turn ended: it is idle.
  const COLLIE_STATUS_ZH = { asleep: "休眠中", starting: "正在唤醒", working: "在想…", compacting: "正在压缩上下文", blocked: "等你确认", failed: "出错了", dreaming: "在做梦…" };
  const SOURCE_ZH = { worker: "派出的 agent", chat: "对话", timer: "定时", system: "Duomu" };
  const SOURCE_LABEL = liveLabels("source.", SOURCE_ZH);
  const SOURCE_ICON = { worker: "bot", chat: "message-circle", timer: "alarm-clock", system: "bot" };
  const { svg: ico, title: cardTitle } = duomuIcons;
  const fileQuotes = window.duomuFileQuotes;
  // Where an event came from: an extension's logo, or a line icon (a webhook by default).
  const sourceMark = (s) => (s?.startsWith("ext:") && duomuExt.logo(s.slice(4))) || ico(SOURCE_ICON[s] || "webhook");
  const quietRouterBackground = (r) => shared.sup.quiet_chat && !r.human_turn &&
    (r.status === "working" || r.status === "compacting");
  const duomuStatus = (s, background = false) => background
    ? (globalThis.DuomuI18n?.t("collie.background") ?? "后台处理中")
    : Object.prototype.hasOwnProperty.call(COLLIE_STATUS_ZH, s)
      ? (globalThis.DuomuI18n?.t("collie." + s) ?? COLLIE_STATUS_ZH[s])
      : (globalThis.DuomuI18n?.t("status.idle") ?? "空闲");
  const duomuDot = (s) => (s === "done" || s === "unknown" ? "idle" : s === "dreaming" ? "starting" : s || "asleep");
  // A session's Claude, Codex or Antigravity mark carries a </> badge when it
  // runs on the command line, none in the desktop app or when its record
  // doesn't say.
  const CLI_BADGE = '<span class="cli-badge" aria-hidden="true"><svg viewBox="0 0 12 12"><path d="M3.6 3.6 1.4 6l2.2 2.4M8.4 3.6 10.6 6 8.4 8.4M6.9 2.6 5.1 9.4"/></svg></span>';
  const sessionGlyph = (kind, surface) => (GLYPHS[kind] || GLYPHS.agent) + (surface === "cli" && (kind === "claude" || kind === "codex" || kind === "agy") ? CLI_BADGE : "");
  // herdr runs the agents' command lines.
  const glyph = (v) => isLocalRouter(v) ? GLYPHS.collie : !v.is_agent ? GLYPHS.shell : sessionGlyph(v.kind, "cli");

  // ───────────────────────────── api
  // An open page may outlive its build. When a service worker controls it,
  // build headers trigger an update check and the new controller offers the reload.
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  let webBuild = null;
  let latestWebBuild = null;
  let controllerBuild = null;
  let touched = false;
  let swRegistration = null;
  let swUpdatePending = false;
  addEventListener("pointerdown", () => { touched = true; }, true);
  addEventListener("keydown", () => { touched = true; }, true);
  document.addEventListener("visibilitychange", () => { if (document.hidden) touched = false; });
  // A release must never reload hidden windows: an installed app keeps several
  // background windows alive, and a simultaneous reload of all of them floods
  // the hub with discovery requests. Remember that an offer was suppressed and
  // replay it when the window comes back to the front (once per suppression).
  let reloadDeferredWhileHidden = false;
  const WAITING_SKIP_DELAY_MS = 200;
  const WAITING_SKIP_MAX_ATTEMPTS = 12;
  let waitingTimer = 0;
  let waitingWorker = null;
  let waitingAttempts = 0;
  let watchedRegistration = null;
  let watchedInstalling = null;
  function clearWaitingRetry() {
    if (waitingTimer) {
      clearTimeout(waitingTimer);
      waitingTimer = 0;
    }
    waitingWorker = null;
    waitingAttempts = 0;
  }
  function scheduleWaitingRetry() {
    if (waitingTimer || waitingAttempts >= WAITING_SKIP_MAX_ATTEMPTS) return;
    waitingTimer = setTimeout(() => {
      waitingTimer = 0;
      promoteWaitingSW(true, true);
    }, WAITING_SKIP_DELAY_MS);
  }
  // Chromium can leave a newly installed worker stuck in registration.waiting
  // if a page fetch arrives while the active worker is stopping during
  // install-time skipWaiting(). Reconcile from registration.waiting state.
  function promoteWaitingSW(immediate = false, fromTimer = false) {
    const waiting = swRegistration?.waiting;
    if (!waiting || waiting.state !== "installed") {
      clearWaitingRetry();
      return false;
    }
    if (waiting !== waitingWorker) {
      clearWaitingRetry();
      waitingWorker = waiting;
      waiting.addEventListener?.("statechange", () => {
        if (waiting === waitingWorker && waiting.state !== "installed") clearWaitingRetry();
      });
    }
    if (immediate && (fromTimer || !waitingTimer)) {
      if (!fromTimer) waitingAttempts = 0;
      waitingAttempts += 1;
      waiting.postMessage?.({ type: "skip-waiting" });
    }
    scheduleWaitingRetry();
    return true;
  }
  function watchInstallingSW(worker) {
    if (!worker || worker === watchedInstalling) return;
    watchedInstalling = worker;
    if (worker.state === "installed") { promoteWaitingSW(false); return; }
    worker.addEventListener?.("statechange", () => {
      if (worker.state === "installed") promoteWaitingSW(false);
    });
  }
  function watchSWRegistration(registration) {
    if (!registration || registration === watchedRegistration) return;
    watchedRegistration = registration;
    registration.addEventListener?.("updatefound", () => {
      watchInstallingSW(registration.installing);
      if (registration.waiting) promoteWaitingSW(false);
    });
    watchInstallingSW(registration.installing);
    if (registration.waiting) promoteWaitingSW(true);
  }
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) return;
    if (reloadDeferredWhileHidden) {
      reloadDeferredWhileHidden = false;
      offerReload();
    }
    promoteWaitingSW(true);
  });
  function noteBuild(v) {
    if (!v) return;
    if (v === webBuild && latestWebBuild !== v) {
      globalThis.duomuInlineNotice?.("web-update", null);
      document.getElementById("update-bar")?.dispatchEvent(new Event("noticeclose"));
    }
    latestWebBuild = v;
    if (webBuild === null) { webBuild = v; return; }
    if (v === webBuild || swRegistration === undefined) return;
    if (offerControllerBuild()) return;
    if (swRegistration?.waiting) { promoteWaitingSW(true); return; }
    if (!navigator.serviceWorker?.controller && !swRegistration?.active) {
      if (!swRegistration?.installing) offerReload();
      return;
    }
    if (!swRegistration?.active || swUpdatePending || swRegistration.installing) return;
    swUpdatePending = true;
    swRegistration.update().catch((err) => console.warn("service worker:", err))
      .finally(() => { swUpdatePending = false; });
  }
  function noteControllerBuild(worker, build) {
    controllerBuild = { worker, build };
    offerControllerBuild();
  }
  function offerControllerBuild() {
    // A bypassed tab can learn about the release before or after the new
    // worker claims it. Match the reported build to the current controller.
    if (!controllerBuild || latestWebBuild === webBuild || controllerBuild.build !== latestWebBuild ||
        controllerBuild.worker !== navigator.serviceWorker.controller) return false;
    offerReload();
    return true;
  }
  function setSWRegistration(registration) {
    swRegistration = registration;
    if (!registration) {
      clearWaitingRetry();
      watchedRegistration = null;
      watchedInstalling = null;
    } else {
      watchSWRegistration(registration);
    }
    if (registration !== undefined && !registration?.active) noteBuild(latestWebBuild);
  }
  function offerReload() {
    if (reloading || document.getElementById("update-bar")) return;
    if (document.hidden) { reloadDeferredWhileHidden = true; return; }
    const notice = globalThis.duomuInlineNotice?.("web-update", latestWebBuild || "pending");
    if (notice?.hidden) return;
    const hasDraft = $$("form.composer").some((form) => form._hasDraft?.());
    if (!touched && !shared.fleetUp && !hasDraft && !$$("textarea").some((t) => t.value.trim())) { reloadToLatest(); return; }
    const bar = document.createElement("div");
    bar.id = "update-bar";
    bar.setAttribute("data-inline-notice", "");
    labelUpdateBar(bar, notice);
    bar.addEventListener("noticeclose", () => {
      bar.remove();
      document.body.classList.remove("has-update");
    });
    document.body.append(bar);
    document.body.classList.add("has-update");
  }
  function labelUpdateBar(bar, notice = globalThis.duomuInlineNotice?.("web-update", latestWebBuild || "pending")) {
    const label = globalThis.DuomuI18n?.t("common.updateAvailableBar") ?? "Duomu 有新版本，点这里刷新";
    bar.innerHTML = `<button type="button" class="update-reload">${esc(label)}</button>${notice?.button || ""}`;
    bar.firstElementChild.onclick = reloadToLatest;
  }
  let reloading = false;
  const HARD_RELOAD_CHECK_TIMEOUT_MS = 2500;
  function reloadToLatest() {
    if (reloading) return;
    reloading = true;
    location.reload();
  }

  async function hardReload() {
    if (reloading) return;
    reloading = true;
    const overlay = document.getElementById("hard-reload-overlay");
    if (overlay) overlay.hidden = false;
    try {
      if (globalThis.caches) {
        const keys = await globalThis.caches.keys();
        await Promise.all(keys.filter((key) => key.startsWith("duomu-shell-") || key.startsWith("collie-shell-")).map((key) => globalThis.caches.delete(key)));
      }
    } catch (err) { console.warn("clearing static caches:", err); }
    try {
      if (swRegistration?.active) {
        await Promise.race([swRegistration.update(), sleep(HARD_RELOAD_CHECK_TIMEOUT_MS)]);
      }
    } catch (err) { console.warn("checking for a service worker update:", err); }
    location.reload();
  }

  function refreshAllForLang() {
    globalThis.DuomuI18n?.applyDOM?.();
    const clearCache = (sel, props) => {
      const el = $(sel);
      if (!el) return;
      for (const p of props) el[p] = "";
    };
    clearCache("#auto-body", ["_sig", "_dsig", "_whSig", "_memSig", "_html"]);
    clearCache("#devices-body", ["_html", "_sig"]);
    clearCache("#side-groups", ["_html"]);
    clearCache("#side-view", ["_html"]);
    clearCache("#side-only", ["_html"]);
    clearCache("#task-panel", ["_html"]);
    clearCache("#super-thread", ["_sig", "_html"]);
    clearCache("#thread", ["_sig", "_html"]);
    clearCache("#x-thread", ["_sig", "_html"]);
    clearCache("#live", ["_html"]);
    clearCache("#pane-plan", ["_html"]);
    clearCache("#x-plan", ["_html"]);
    clearCache("#router-ctx", ["_html"]);
    clearCache("#crew", ["_html"]);
    clearCache("#d-ctx", ["_html"]);
    clearCache("#receipt-banner", ["_html"]);
    clearCache("#ptx-bar", ["_html"]);
    clearCache("#wb-messages-overview", ["_markup"]);
    clearCache("#wb-main", ["_key"]);
    $$("[data-hdr-slots]").forEach((el) => { el._html = ""; });
    $$("select").forEach((sel) => { sel._html = ""; shared.syncPick?.(sel); });
    const bar = document.getElementById("update-bar");
    if (bar) labelUpdateBar(bar);
    const toggle = shared.sidebarToggle;
    if (toggle) {
      const collapsed = $("#app")?.classList.contains("sidebar-collapsed");
      const key = collapsed ? "side.expandList" : "side.collapseList";
      const label = globalThis.DuomuI18n?.t(key) ?? (collapsed ? "展开会话列表" : "收起会话列表");
      toggle.setAttribute?.("data-i18n-aria", key);
      toggle.setAttribute?.("data-i18n-tip", key);
      if (toggle.dataset) toggle.dataset.tip = label;
      else toggle.setAttribute?.("data-tip", label);
      toggle.removeAttribute?.("title");
      toggle.setAttribute("aria-label", label);
    }
    shared.applySendShortcut?.();
    if ($("#app")?.hidden) return;
    shared.renderSide?.();
    shared.renderTaskPanel?.();
    shared.renderTopicReader?.();
    shared.renderHeaderStatus?.();
    shared.renderResourceAlerts?.();
    shared.refreshShortcutDialog?.();
    if (shared.view === "settings") shared.refreshSettingsForLang?.();
    else if (shared.view === "changelog") shared.renderChangelog?.();
    else if (shared.view === "devices") shared.openDevices?.();
    else if (shared.view === "auto") (shared.refreshAutoForLang || shared.openAuto)?.(null, true);
    else if (shared.view === "collie") {
      shared.renderSuper?.({ force: true });
      shared.renderTarget?.(true);
      shared.syncTopicDecor?.();
    } else if (shared.view === "pane") {
      shared.renderHead?.();
      $("#thread")?._redraw?.();
      shared.redrawLive?.();
    } else if (shared.view === "ext") {
      shared.renderExtHead?.();
      $("#x-thread")?._redraw?.();
    } else if (shared.view === "wb") {
      shared.workbench?.refreshForLang?.();
      if (shared.workbenchInbox?.()) {
        shared.updateWorkbenchInboxHeader?.(shared.inboxList?.present?.(shared.autoData.inbox));
        if (shared.autoData.inbox) shared.drawAuto?.(shared.autoData.inbox, null, false);
      }
    }
    if (shared.hostedPage) shared.workbench?.refreshForLang?.();
    shared.sharePicker?.refresh?.();
    shared.githubInbox?.refreshSettingsLang?.();
    if (typeof shared.refreshMobile5TabForLang === "function") shared.refreshMobile5TabForLang();
  }
  globalThis.DuomuI18n?.onChange?.(() => refreshAllForLang());
});
