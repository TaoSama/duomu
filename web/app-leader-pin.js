collieApp.register(function* (shared) {
  "use strict";
  yield {
    get syncLeaderPins() { return syncLeaderPins; },
    get leaderPinViewChange() { return viewChange; },
    get leaderPinPrefOn() { return prefOn; },
    get setLeaderPinPref() { return setPref; },
    get leaderPinIntent() { return leaderPinIntent; },
    get leaderCardPinned() { return cardPinned; },
    get resetLeaderPins() { return resetLeaderPins; },
  };

  // Grace window before an auto-pinned completed/stopped card unpins itself.
  const AUTO_UNPIN_DELAY_MS = 8000;
  const RETRY_MIN_INTERVAL_MS = 2000;
  const MAX_PINNED = 200;
  const PREF_KEY = "leaderAutoPin";
  const ACTIVE_STATES = ["creating", "booting", "ready", "activating", "running", "uncertain", "stopping", "cleanup", "waiting_human"];
  const GRACE_TERMINAL_STATES = ["completed", "stopped"];

  const seenRuns = new Set();
  const autoOwned = new Set();
  const suppressRuns = new Set();
  const retryRuns = new Map();
  const unpinTimers = new Map();
  let baseline = true;

  const prefOn = () => shared.store.get(PREF_KEY, true);
  const runs = () => shared.sup?.leaders || [];
  const findRun = (id) => runs().find((run) => run.id === id);
  const runByCard = (cardId) => runs().find((run) => run.card === cardId);
  const isActive = (run) => ACTIVE_STATES.includes(run?.state);
  const isGraceTerminal = (run) => GRACE_TERMINAL_STATES.includes(run?.state);
  const gated = () => document.visibilityState === "visible" && shared.view === "collie";
  const autoCardIds = () => (shared.sup?.pinned || []).filter((p) => p?.auto && p.id).map((p) => p.id);
  const pinStillAuto = (cardId) => (shared.sup?.pinned || []).some((p) => p.id === cardId && p.auto);
  const cardPinned = (cardId) => !!cardId && (shared.activePinned?.() || []).some((p) => p.id === cardId);

  function setPref(on) {
    shared.store.set(PREF_KEY, !!on);
    if (!on) disableAutoPin();
  }

  function clearTimer(cardId) {
    const timer = unpinTimers.get(cardId);
    if (timer) {
      clearTimeout(timer);
      unpinTimers.delete(cardId);
    }
  }
  function clearAllTimers() {
    for (const timer of unpinTimers.values()) clearTimeout(timer);
    unpinTimers.clear();
  }

  async function postPin(body) {
    return shared.api("/api/super/pin", { body });
  }

  // Source-only request: membership stays unchanged, so it cannot reuse
  // togglePin's early return. Returns false after surfacing the failure.
  async function setPinSource(cardId, source) {
    try {
      await postPin({ id: cardId, pinned: true, source });
      return true;
    } catch (err) {
      shared.toast?.(err.message, "attn");
      return false;
    }
  }

  async function autoPin(run) {
    // A pin that already exists (a manual one, or an auto one owned elsewhere)
    // keeps its existing ownership: never send an auto request for it.
    if (!run?.card || cardPinned(run.card)) {
      retryRuns.delete(run.id);
      return;
    }
    // Mirror the hub's cap locally so a saturated set costs no request at all;
    // the backend remains the authority (its skipped response still works).
    if ((shared.sup?.pinned || []).length >= MAX_PINNED) {
      retryRuns.delete(run.id);
      console.warn("leader auto-pin skipped: pin cap reached", run.id);
      return;
    }
    try {
      const res = await postPin({ id: run.card, pinned: true, source: "auto" });
      retryRuns.delete(run.id);
      if (res?.skipped) {
        console.warn("leader auto-pin skipped: pin cap reached", run.id);
        return;
      }
      autoOwned.add(run.card);
      scheduleUnpin(findRun(run.id) || run);
    } catch (err) {
      retryRuns.set(run.id, Date.now());
      console.warn("leader auto-pin failed, will retry:", err);
    }
  }

  function processRetries() {
    const now = Date.now();
    for (const [runId, lastAt] of retryRuns) {
      const run = findRun(runId);
      if (!run || !isActive(run) || !prefOn() || suppressRuns.has(runId) || !run.card) {
        retryRuns.delete(runId);
        continue;
      }
      if (now - lastAt < RETRY_MIN_INTERVAL_MS) continue;
      retryRuns.set(runId, now);
      autoPin(run);
    }
  }

  function scheduleUnpin(run) {
    if (!gated() || !prefOn() || !run?.card || !isGraceTerminal(run) || !pinStillAuto(run.card)) return;
    clearTimer(run.card);
    unpinTimers.set(run.card, setTimeout(() => {
      unpinTimers.delete(run.card);
      const current = findRun(run.id);
      if (!current || !gated() || !isGraceTerminal(current) || !pinStillAuto(run.card)) return;
      suppressRuns.add(run.id);
      autoOwned.delete(run.card);
      shared.togglePin(run.card, false);
    }, AUTO_UNPIN_DELAY_MS));
  }

  function armVisibleTimers() {
    if (!gated() || !prefOn()) return;
    for (const cardId of autoCardIds()) {
      if (unpinTimers.has(cardId)) continue;
      const run = runByCard(cardId);
      if (run) scheduleUnpin(run);
    }
  }

  // Reconcile backend-authoritative auto pins: dropped ownership clears local
  // state, and a run missing from the leader snapshot means its data was truly
  // removed (the terminal-view trim keeps auto-pinned runs on purpose).
  function reconcile() {
    const live = new Set(autoCardIds());
    for (const cardId of [...autoOwned]) {
      if (!live.has(cardId)) {
        clearTimer(cardId);
        autoOwned.delete(cardId);
      }
    }
    for (const cardId of live) {
      autoOwned.add(cardId);
      if (!runByCard(cardId)) {
        clearTimer(cardId);
        autoOwned.delete(cardId);
        shared.togglePin(cardId, false);
      }
    }
  }

  function disableAutoPin() {
    clearAllTimers();
    autoOwned.clear();
    retryRuns.clear();
    // Membership stays; each auto pin becomes a globally retained manual pin.
    // A failed flip rolls local state back to the backend's ownership truth.
    for (const cardId of autoCardIds()) {
      void setPinSource(cardId, "manual").then((ok) => { if (!ok) reconcile(); });
    }
  }

  // Single entry point for the card button, pin bar X and expanded-list X.
  async function leaderPinIntent(cardId, next) {
    if (!cardId) return;
    const run = runByCard(cardId);
    const isLeaderPin = !!run || autoOwned.has(cardId) || pinStillAuto(cardId);
    if (!isLeaderPin) return shared.togglePin(cardId, next);
    clearTimer(cardId);
    autoOwned.delete(cardId);
    if (!next) {
      if (run) suppressRuns.add(run.id);
      return shared.togglePin(cardId, false);
    }
    if (cardPinned(cardId)) {
      // On failure the hub still owns it as auto: re-adopt ownership and arm
      // the grace timer again instead of leaving local and backend state split.
      if (!await setPinSource(cardId, "manual")) {
        reconcile();
        armVisibleTimers();
      }
      return;
    }
    await shared.togglePin(cardId, true);
  }

  // Sign-out / 401 transition: drop every in-memory marker so the next
  // authenticated boot baselines fresh instead of trusting stale run ids.
  function resetLeaderPins() {
    baseline = true;
    seenRuns.clear();
    autoOwned.clear();
    suppressRuns.clear();
    retryRuns.clear();
    clearAllTimers();
  }

  function syncLeaderPins(sup, { firstFrame = false } = {}) {
    if (!sup) return;
    if (firstFrame || baseline) {
      baseline = false;
      seenRuns.clear();
      for (const run of runs()) seenRuns.add(run.id);
      clearAllTimers();
    } else {
      for (const run of runs()) {
        if (seenRuns.has(run.id)) continue;
        seenRuns.add(run.id);
        // A run first seen already terminal needs no persistent card.
        if (prefOn() && !suppressRuns.has(run.id) && run.card && isActive(run)) {
          retryRuns.set(run.id, 0);
        }
      }
    }
    processRetries();
    reconcile();
    armVisibleTimers();
  }

  function viewChange(next) {
    if (next === "collie") armVisibleTimers();
    else clearAllTimers();
  }

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) clearAllTimers();
    else armVisibleTimers();
  });

  // Expanding a card while the grace timer is running gives the user a fresh window.
  document.addEventListener("toggle", (event) => {
    const id = event.target.dataset?.leaderCard;
    if (!id || !event.target.open) return;
    const run = findRun(id);
    if (run && isGraceTerminal(run)) scheduleUnpin(run);
  }, true);
});
