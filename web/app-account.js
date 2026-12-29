duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get claimAccount() { return claimAccount; },
    get clearLocalData() { return clearLocalData; },
  };

  // Whose sign-in this page's data and drafts belong to: the hub's id for it,
  // from /api/session. Signing in again as the same one keeps the page, and
  // with it what is being typed; another one starts from an empty page.
  let account = shared.store.get("account", "");

  // What this browser keeps of an account, as signing out removes it.
  async function clearLocalData() {
    shared.workbench.clearAnswers();
    shared.draftsSignedOut = true;
    shared.signOutVersion++;
    (0, shared.$)("#app").hidden = true; // nothing left for pagehide to save
    await (0, shared.dropSnap)(true);
    try {
      for (const k of Object.keys(localStorage)) if (k.startsWith("duomu.draft.") || k.startsWith("duomu.aside.") || k === "duomu.metricsSummary.v1" || k.startsWith("collie.draft.") || k.startsWith("collie.aside.") || k === "collie.metricsSummary.v1") localStorage.removeItem(k);
    } catch (err) { console.warn("clearing draft text:", err); }
    for (const k of ["share-targets", "share-recent", "account"]) shared.store.del(k);
    await shared.draftStorage.clear().catch((err) => console.warn("clearing local shares and drafts:", err));
  }

  // boot asks this before it shows anything the new sign-in loaded; false means
  // the page is being loaded again. again: this page has shown an account before.
  function claimAccount(session, again) {
    const next = session?.account || "", stored = shared.store.get("account", "");
    const same = next ? account === next || (!account && !again) : !again;
    if (same) {
      if (next && next !== stored) keepAccount(next);
      account = next || account;
      return true;
    }
    (0, shared.$)("#app").hidden = true;
    shared.draftsSignedOut = true; // this page saves no more of them
    (0, shared.setBootScreen)("loading");
    // Another tab may have cleared up already: what is stored is the new account's.
    const cleared = next && next === stored ? Promise.resolve() : clearLocalData();
    void cleared.then(() => {
      if (next) keepAccount(next);
      location.reload();
    });
    return false;
  }
  // With storage full, an old id left behind would clear the new account's drafts.
  function keepAccount(id) {
    if (!shared.store.set("account", id)) shared.store.del("account");
  }
});
