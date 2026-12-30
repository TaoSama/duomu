/* Round trip from the device showing this page to the Hub in use, measured while
   the connection popover is open. /api/events only flows one way, so this asks
   the smallest endpoint, which also answers pages opened from another Hub. */
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get syncDeviceLatency() { return syncDeviceLatency; },
    get stopDeviceLatency() { return stopDeviceLatency; },
    get deviceLatencyHTML() { return deviceLatencyHTML; },
  };

  const PROBE_PATH = "/api/ha/probe";
  const SAMPLES = 3;
  const INTERVAL_MS = 5000;
  const TIMEOUT_MS = 5000;
  const t = (key) => globalThis.DuomuI18n?.t(key) ?? key;

  let hub = null;  // { id, url } while the popover is open; url is "" for this page's own Hub, null if unknown
  let ms;          // undefined: not measured yet, null: out of reach
  let round = null;
  let timer = 0;

  const text = () => ms === undefined ? "…" : ms === null ? "—" : `${ms}ms`;
  const label = () => `${t("haPop.deviceLatency")} ${text()}`;
  function deviceLatencyHTML() {
    return `<span data-device-latency role="img" title="${(0, shared.esc)(t("haPop.deviceLatency"))}" aria-label="${(0, shared.esc)(label())}">${text()}</span>`;
  }
  function show(next) {
    ms = next;
    const el = document.querySelector("#ha-pop [data-device-latency]");
    if (!el) return;
    el.textContent = text();
    el.setAttribute("aria-label", label());
  }

  async function roundTrip(signal) {
    const started = performance.now();
    const res = await fetch(hub.url + PROBE_PATH, {
      cache: "no-store", credentials: "same-origin",
      signal: AbortSignal.any([signal, AbortSignal.timeout(TIMEOUT_MS)]),
    });
    const took = performance.now() - started;
    await res.text(); // frees the connection for the next request
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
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
    show(next);
    timer = setTimeout(measure, INTERVAL_MS);
  }
  function pause() {
    clearTimeout(timer);
    round?.abort();
  }
  function resume() {
    pause();
    if (hub && hub.url !== null && !document.hidden) void measure();
  }

  function syncDeviceLatency(id, url) {
    if (hub?.id === id && hub.url === url) return;
    hub = { id, url };
    ms = url === null ? null : undefined;
    resume();
  }
  function stopDeviceLatency() {
    hub = null;
    pause();
  }
  document.addEventListener("visibilitychange", resume);
});
