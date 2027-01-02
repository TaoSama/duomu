// The one-click failover drill: its question, how far it is and how it ended.
duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get drillRunning() { return drillRunning; },
    get drillLine() { return drillLine; },
    get drillShort() { return drillShort; },
    get drillHTML() { return drillHTML; },
    get startDrill() { return startDrill; },
    get closeDrill() { return closeDrill; },
    get uploadNote() { return uploadNote; },
  };

  const t = (key, vars) => globalThis.DuomuI18n?.t(key, vars) ?? key;
  const esc = (v) => (0, shared.esc)(v);
  const ico = (name) => (0, shared.ico)(name);

  const RUNBOOK = "https://github.com/TaoSama/duomu/blob/main/docs/runbook/ha-router.md#unclear-switch";
  const RETRY_LIMIT = 15 * 60_000; // the hub's limit for one transfer, after which it retries slowly
  const SHOW_RESULT = 24 * 3600_000;
  const POLL = 2000;
  const CLOSED_KEY = "duomu.ha.drillClosed";

  const drillRunning = (st = shared.haStatus) => !!st?.drill && st.drill.stage !== "done" && st.drill.stage !== "stopped";
  // A status is as old as its last poll.
  let readAt = 0, readStatus = null;
  function age(st) {
    if (st !== readStatus) { readStatus = st; readAt = Date.now(); }
    return Date.now() - readAt;
  }
  const secs = (ms) => Math.max(1, Math.round(ms / 1000));
  const left = (st, key) => st.drill[key] ? Math.max(0, secs(st.drill[key] - age(st))) : 0;
  const stopped = (ms) => (ms / 1000).toFixed(1);
  const reason = (d) => t(`haDrill.why.${d.reason}`, { n: d.missing });

  // The step it is at, 0 to 4.
  function stepOf(st) {
    const { stage } = st.drill;
    if (stage === "go") return st.sys === "switching" ? 1 : 0;
    if (stage === "check") return 2;
    // It leaves when the standby's data has been copied, which can take longer than it stays.
    if (stage === "stay" || (stage === "back" && st.sys !== "switching")) return 3;
    return 4;
  }
  function stepText(st, n) {
    if (n !== 3) return t(`haDrill.step.${n}`);
    const s = left(st, "stay_ms");
    return s > 1 ? t("haDrill.step.3", { n: s }) : t("haDrill.step.soon");
  }
  // One sentence for where it is or how it ended.
  function drillLine(st = shared.haStatus) {
    const d = st?.drill;
    if (!d) return "";
    if (drillRunning(st)) {
      if (!d.retry_ms) return stepText(st, stepOf(st));
      const ms = d.retry_ms + age(st), min = Math.floor(ms / 60_000);
      const time = min ? t("haDrill.min", { n: min }) : t("haDrill.sec", { n: secs(ms) });
      return t(ms > RETRY_LIMIT ? "haDrill.retryLong" : "haDrill.retry", { time });
    }
    if (d.stage === "stopped") return d.reason === "unclear" ? t("haDrill.unclear") : t("haDrill.stopped", { reason: reason(d) });
    if (!d.went) return t("haDrill.notStarted", { reason: reason(d) });
    return d.reason ? t("haDrill.failed", { reason: reason(d) })
      : t("haDrill.passed", { a: stopped(d.go_ms || 0), b: stopped(d.back_ms || 0) });
  }

  // The same for a bar of a line or two; the rest is where drillHTML is.
  function drillShort(st = shared.haStatus) {
    if (st?.drill?.stage === "stopped") return t("haDrill.stoppedShort");
    return st?.drill?.retry_ms ? t("haDrill.retryShort") : drillLine(st);
  }

  const leftText = (st) => { const n = left(st, "left_ms"); return n > 1 ? t("haDrill.left", { n }) : ""; };
  const step = (cls, icon, html) => `<div class="ha-step ${cls}">${ico(icon)}<span>${html}</span></div>`;
  // acts is the way back, for where the text sends people to it.
  function drillHTML(st, acts = "") {
    const d = st?.drill;
    if (!d) return "";
    if (drillRunning(st)) {
      const now = stepOf(st);
      const steps = d.retry_ms ? step("attn", "triangle-alert", `<span data-drill-line>${esc(drillLine(st))}</span>`)
        : [0, 1, 2, 3, 4].map((n) => n < now ? step("done", "check", esc(t(`haDrill.did.${n}`)))
          : n > now ? step("pending", "circle", esc(t(`haDrill.did.${n}`)))
          : step("active", "loader-circle", `<span data-drill-line>${esc(stepText(st, n))}</span>`)).join("");
      return `<div class="ha-steps" id="ha-drill">${steps}<div class="ha-drill-left" data-drill-left>${esc(leftText(st))}</div></div>`;
    }
    const open = d.stage === "stopped";
    if (!open && (Date.now() - Date.parse(d.ended_at) > SHOW_RESULT || closedDrill() === d.started_at)) return "";
    const bad = open || !!d.reason;
    const link = d.reason === "unclear" ? ` <a class="ha-drill-doc" href="${RUNBOOK}" target="_blank" rel="noopener">${esc(t("haDrill.runbook"))}</a>` : "";
    const close = open ? "" : `<button type="button" class="icon-btn" data-ha-act="close-drill" title="${esc(t("common.close"))}" aria-label="${esc(t("common.close"))}">${ico("x")}</button>`;
    return `<div class="ha-steps ha-drill-end" id="ha-drill">${step(bad ? "attn" : "done", bad ? "triangle-alert" : "check", esc(drillLine(st)) + link)}${close}${open && !link && acts ? `<div class="ha-drill-acts">${acts}</div>` : ""}</div>`;
  }
  const closedDrill = () => { try { return localStorage.getItem(CLOSED_KEY); } catch { return ""; } };
  function closeDrill() {
    try { localStorage.setItem(CLOSED_KEY, shared.haStatus?.drill?.started_at || ""); } catch { /* shown again on the next page */ }
    shared.applyHAStatus(shared.haStatus); // draws it again
  }

  const uploadNote = () => globalThis.duomuXfer?.active?.() ? "\n" + t("haConfirm.uploads") : "";

  async function startDrill() {
    const ok = await shared.askHASwitch({
      title: t("haDrill.title"), text: t("haDrill.ask") + uploadNote(), ok: t("haDrill.ok"), warn: true,
    });
    if (!ok) return;
    try {
      shared.applyHAStatus((await (0, shared.api)("/api/ha/drill", { method: "POST", body: {} })).status);
    } catch (err) {
      const why = err?.data?.code === "drill_refused" ? err.data.reason : "";
      (0, shared.toast)(why ? t("haDrill.notStarted", { reason: reason({ reason: why }) }) : err.message, "attn");
      void shared.loadHAStatus({ force: true });
    }
  }

  // While something is under way the page follows it closely and counts down in between.
  let wasRunning = false, polledAt = 0;
  setInterval(() => {
    const st = shared.haStatus, running = drillRunning(st);
    if (wasRunning && !running && st?.drill) (0, shared.toast)(drillLine(st), st.drill.reason ? "attn" : undefined);
    wasRunning = running;
    if (running) {
      for (const el of document.querySelectorAll("[data-drill-line]")) el.textContent = drillLine(st);
      for (const el of document.querySelectorAll("[data-drill-short]")) el.textContent = drillShort(st);
      for (const el of document.querySelectorAll("[data-drill-left]")) el.textContent = leftText(st);
    }
    // A standby that does not answer may take hours, for which the slow poll in app-ha.js is enough.
    if (document.hidden || !((running && !st.drill.retry_ms) || st?.failover?.state === "preparing" || (st?.sys === "switching" && st.failover?.state !== "uncertain"))) return;
    if (Date.now() - polledAt < POLL) return;
    polledAt = Date.now();
    void shared.loadHAStatus();
  }, 1000);
});
