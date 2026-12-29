duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get claimAccount() { return claimAccount; },
    get trustAccount() { return trustAccount; },
    get openDrafts() { return openDrafts; },
    get clearLocalData() { return clearLocalData; },
  };

  // Whose sign-in this page's data and drafts belong to: the hub's id for it,
  // from /api/session. Signing in again as the same one keeps the page, and
  // with it what is being typed; another one starts from an empty page.
  // One rule for what this browser stored: it is shown only when the id it was
  // stored under is there and is this one. Anything else is cleared first. The
  // draft database keeps that id itself (claim in share-storage.js); "account"
  // in localStorage speaks for the text kept there.
  // Text from builds that kept no id is taken over once, by the first account
  // the hub names. "drafts-adopter" records which one before it tries: when that
  // fails, the next account must not get the text instead.
  const NO_ADOPTER = "-"; // the hub named nobody: what is kept from now on is not old
  let account = "", known;
  const accountKnown = new Promise((resolve) => { known = resolve; });

  // The drafts stay closed until it is known whose they may be, and when
  // clearing somebody else's did not go through.
  const openDrafts = () => accountKnown.then(() => shared.draftStorage.claim(account, !!account && shared.store.get("drafts-adopter", "") === account));

  // The snapshot is on the screen, before the hub has answered: its account's
  // drafts may be too. Signing in removes the snapshot.
  function trustAccount() {
    const stored = shared.store.get("account", "");
    if (!stored || account) return;
    account = stored;
    known();
  }

  // Before anything that can fail or be cut short.
  function clearLocalText() {
    try {
      for (const k of Object.keys(localStorage)) if (k.startsWith("duomu.draft.") || k.startsWith("duomu.aside.") || k === "duomu.metricsSummary.v1" || k.startsWith("collie.draft.") || k.startsWith("collie.aside.") || k === "collie.metricsSummary.v1") localStorage.removeItem(k);
    } catch (err) { console.warn("clearing draft text:", err); }
    for (const k of ["share-targets", "share-recent", "account"]) shared.store.del(k);
  }

  // What this browser keeps of an account, as signing out removes it.
  async function clearLocalData() {
    shared.workbench.clearAnswers();
    shared.draftsSignedOut = true;
    shared.signOutVersion++;
    (0, shared.$)("#app").hidden = true; // nothing left for pagehide to save
    shared.forgetAllThreads?.();
    clearLocalText();
    shared.sessionPrincipal = "";
    await globalThis.duomuXfer?.sweepDownloadCache?.({ all: true }).catch(() => {});
    await (0, shared.dropSnap)(true);
    await shared.draftStorage.clear().catch((err) => console.warn("clearing local shares and drafts:", err));
  }

  // boot asks this before it shows anything the new sign-in loaded; false means
  // the page is being loaded again. again: this page has shown an account before.
  function claimAccount(session, again) {
    const next = session?.account || "", stored = shared.store.get("account", "");
    const before = account || (again ? "" : stored);
    const unowned = !!next && !before && !stored && !shared.store.get("drafts-adopter", "");
    if (again ? !next || next !== before : before && next !== before) {
      (0, shared.$)("#app").hidden = true;
      shared.draftsSignedOut = true; // this page saves no more of them
      (0, shared.setBootScreen)("loading");
      // Another tab may have cleared up already: what is stored is the new account's.
      // Text without an owner is left to the page that loads, which adopts it.
      const cleared = unowned || (next && next === stored) ? Promise.resolve() : clearLocalData();
      // The page that loads claims what is left, so a failed clearing stays closed.
      void cleared.then(() => location.reload());
      return false;
    }
    if (!next || next !== stored) {
      if (!unowned || !shared.store.set("drafts-adopter", next)) clearLocalText();
      if (next) shared.store.set("account", next);
      else shared.store.set("drafts-adopter", NO_ADOPTER);
    }
    account = next;
    known();
    if (again) shared.draftSession = (0, shared.openDraftSession)();
    return true;
  }
});
