/* Round trip from the device showing this page to the Hub in use, measured while
   a place that shows it is on screen. /api/events only flows one way, so this asks
   the smallest endpoint, which also answers pages opened from another Hub. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get deviceLatencyHTML() { return deviceLatencyHTML; },
  };

  const PROBE_PATH = "/api/ha/probe";
  const SAMPLES = 3;
  const INTERVAL_MS = 5000;
  const TIMEOUT_MS = 5000;
  const SLOT = "[data-device-latency]";
  const t = (key) => globalThis.DuomuI18n?.t(key) ?? key;

  let hub = null;  // { id, url }: url is "" for this page's own Hub, null if unknown
  let ms;          // undefined: not measured yet, null: out of reach
  let round = null;
  let timer = 0;
  const onScreen = new Map();
  const isOnScreen = () => [...onScreen.values()].includes(true);
  let watcher = null;
  function seen(entries) {
    for (const { target, isIntersecting } of entries) if (onScreen.has(target)) onScreen.set(target, isIntersecting);
    update();
  }

  // The slot stays empty in the markup: the Devices page redraws whenever its markup changes.
  function deviceLatencyHTML(id, url) {
    if (hub?.id !== id || hub.url !== url) {
      stop();
      hub = { id, url };
    }
    queueMicrotask(watch); // once the caller has put the slot in the page
    return `<span data-device-latency role="img" title="${(0, shared.esc)(t("haPop.deviceLatency"))}"></span>`;
  }
  function watch() {
    const shown = isOnScreen(); // a redraw keeps the round going until the watcher reports
    watcher ??= new IntersectionObserver(seen);
    watcher.disconnect();
    onScreen.clear();
    for (const el of document.querySelectorAll(SLOT)) {
      onScreen.set(el, shown);
      watcher.observe(el);
    }
    paint();
    if (!onScreen.size) update();
  }
  function paint() {
    const text = hub.url === null || ms === null ? "—" : ms === undefined ? "…" : `${ms}ms`;
    for (const el of onScreen.keys()) {
      el.textContent = text;
      el.setAttribute("aria-label", `${t("haPop.deviceLatency")} ${text}`);
    }
  }

  async function roundTrip(signal) {
    const started = performance.now();
    const res = await fetch(hub.url.replace(/\/+$/, "") + PROBE_PATH, {
      cache: "no-store", credentials: "same-origin", redirect: "error",
      signal: AbortSignal.any([signal, AbortSignal.timeout(TIMEOUT_MS)]),
    });
    const took = performance.now() - started;
    // A proxy's sign-in page can answer in the Hub's place. Reading it all also frees the connection.
    const { ok } = await res.json();
    if (!res.ok || ok !== true) throw new Error(`not a Hub's answer: HTTP ${res.status}`);
    return took;
  }

  async function measure() {
    const { signal } = round = new AbortController();
    let next = null;
    try {
      await roundTrip(signal); // may include connecting and the TLS handshake
      const took = [];
      while (took.length < SAMPLES) took.push(await roundTrip(signal));
      took.sort((a, b) => a - b);
      next = Math.max(1, Math.round(took[SAMPLES >> 1]));
    } catch (err) {
      if (!signal.aborted) console.debug("measuring the round trip to the Hub:", err);
    }
    if (signal.aborted) return;
    ms = next;
    paint();
    timer = setTimeout(measure, INTERVAL_MS);
  }
  function stop() {
    clearTimeout(timer);
    round?.abort();
    round = null;
    ms = undefined;
  }
  function update() {
    if (document.hidden || hub?.url === null || !isOnScreen()) {
      stop();
      if (hub) paint();
    } else if (!round) void measure();
  }
  document.addEventListener("visibilitychange", update);
});
