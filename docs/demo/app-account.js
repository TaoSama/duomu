duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get claimAccount() { return claimAccount; },
    get trustAccount() { return trustAccount; },
    get openDrafts() { return openDrafts; },
    get draftOwner() { return draftOwner; },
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

  // How this device shows things, and what tells its tabs apart: all that
  // outlives an account. Any other key goes with it, so a new one is safe until
  // it is listed here.
  const DEVICE_KEYS = new Set(["theme", "skin", "text", "lang", "sendKey", "notify", "showReadOnly", "leaderAutoPin", "dockBadge", "mobilePlatform", "fold", "mode2",
    "sideW", "compactSideW", "sidebarCollapsed", "sideView", "sideKind", "extAll", "fileW", "runW", "taskDockWidth", "taskDockPinned", "term-overview", "code-wrap",
    "topicWashes", "crewStrip.mobile", "crewStrip.desktop", "local-app-off", "autoTab", "devTab", "eventsSub", "stats.dim", "stats.range", "stats.attDays", "kind",
    "auth-gen", "header-status-auth-gen", "drafts-adopter"]);
  const DEVICE_PREFIX = "header-status-auth-pending.";

  // How the account arranged its sidebar, where it starts sessions, and unsent
  // composer text ("draft.", and any "draft-" key that holds some for a while).
  // Signing out keeps these for the same account; they go when another one signs
  // in, or one that cannot be told to be the same.
  const KEPT_ACCOUNT = "kept-account";
  const LAYOUT_KEYS = new Set(["sideProjects", "sideFold", "sideDerivedOpen", "sideLeaderFold", "recentDirs"]);
  const isKept = (k) => LAYOUT_KEYS.has(k) || k.startsWith("recentDirs:") || /^draft[.-]/.test(k);
  const keptKeys = () => shared.store.keys().filter(isKept);
  // The sidebar's modules read theirs as they load, after this one: another tab
  // may have replaced what is stored since.
  let loadedKept = { owner: shared.store.get(KEPT_ACCOUNT, ""), any: keptKeys().length > 0 };
  // adopting: an older build kept no id, see NO_ADOPTER.
  const keptIsForeign = ({ owner, any }, next, adopting) => any && !adopting && (!next || owner !== next);
  function clearKept() {
    for (const k of keptKeys()) shared.store.del(k);
    shared.store.del(KEPT_ACCOUNT);
  }
  function ownKept(id) {
    if (shared.store.get(KEPT_ACCOUNT, "") !== id) {
      shared.store.del(KEPT_ACCOUNT); // never the previous one's, if this fails
      if (!shared.store.set(KEPT_ACCOUNT, id)) clearKept();
    }
    loadedKept = { owner: id, any: true };
  }

  // Whose unsent text this page may put in localStorage: its own account's, and
  // nobody's once another one has signed in from any tab.
  const draftOwner = () => (account && shared.store.get(KEPT_ACCOUNT, "") === account ? account : "");

  // Before anything that can fail or be cut short.
  function clearLocalText() {
    for (const k of shared.store.keys()) {
      if (!DEVICE_KEYS.has(k) && !k.startsWith(DEVICE_PREFIX) && !isKept(k) && k !== KEPT_ACCOUNT) shared.store.del(k);
    }
  }

  // sessionStorage is this tab's own: when another tab clears up, what this one
  // keeps stays behind. So it holds its own id.
  const TAB_ACCOUNT = "duomu.account";
  const tabKeys = () => { try { return Object.keys(sessionStorage).filter((k) => k.startsWith("duomu.")); } catch { return []; } };
  function clearTabText() {
    for (const k of tabKeys()) sessionStorage.removeItem(k);
  }
  function tabTextIsForeign(next) {
    if (!tabKeys().some((k) => k !== TAB_ACCOUNT)) return false;
    const owner = sessionStorage.getItem(TAB_ACCOUNT), adopter = shared.store.get("drafts-adopter", "");
    return !next || (owner ? owner !== next : !!adopter && adopter !== next);
  }
  function keepTabAccount(id) {
    try { sessionStorage.setItem(TAB_ACCOUNT, id); }
    catch (err) { console.warn("keeping this tab's account:", err); clearTabText(); }
  }

  // This page is over for its account: it shows and stores nothing more of it.
  function closePage() {
    (0, shared.$)("#app").hidden = true; // nothing left for pagehide to save
    shared.draftsSignedOut = true;
    shared.forgetAccount?.(); // its streams would store more
  }

  // What this browser keeps of an account. Signing out leaves isKept and the
  // stored drafts, which claimAccount and the draft database judge at the next
  // sign-in; another account leaves nothing. This is the one place for it,
  // whoever finds that the account is over. next: whose sign-in it is now ("" if
  // the hub does not say); left out when signing out.
  async function clearLocalData(next) {
    const switched = next !== undefined;
    const saved = switched ? null : (0, shared.saveDrafts)?.(); // while they still can be
    closePage();
    shared.workbench.clearAnswers();
    shared.signOutVersion++;
    shared.forgetAllThreads?.();
    (0, shared.resetHeaderStatus)?.();
    if (switched) (0, shared.changeAuthGen)(); // other tabs still open store no snapshot
    clearLocalText();
    if (switched) clearKept();
    clearTabText();
    shared.sessionPrincipal = "";
    await globalThis.duomuXfer?.sweepDownloadCache?.({ all: true }).catch(() => {});
    await (0, shared.dropSnap)(true);
    await saved;
    // Another tab may be through already: claim leaves what the new account has.
    await (switched ? shared.draftStorage.claim(next) : shared.draftStorage.signOut()).catch((err) => console.warn("clearing local shares and drafts:", err));
  }

  // boot asks this before it shows anything the new sign-in loaded; false means
  // the page is being loaded again. again: this page has shown an account before.
  function claimAccount(session, again) {
    const next = session?.account || "", stored = shared.store.get("account", "");
    const before = account || (again ? "" : stored);
    const unowned = !!next && !before && !stored && !shared.store.get("drafts-adopter", "");
    const foreignTab = tabTextIsForeign(next);
    if (foreignTab) clearTabText(); // read already: load the page again
    const storedKept = { owner: shared.store.get(KEPT_ACCOUNT, ""), any: keptKeys().length > 0 };
    const foreignKept = keptIsForeign(storedKept, next, unowned);
    if (foreignKept) clearKept();
    if (foreignTab || foreignKept || keptIsForeign(loadedKept, next, unowned) || (again ? !next || next !== before : before && next !== before)) {
      closePage();
      (0, shared.setBootScreen)("loading");
      // Another tab may have cleared up already: what is stored is the new account's.
      // Text without an owner is left to the page that loads, which adopts it.
      const cleared = unowned || (next && next === stored) ? Promise.resolve() : clearLocalData(next);
      // The page that loads claims what is left, so a failed clearing stays closed.
      void cleared.then(() => location.reload());
      return false;
    }
    if (!next || next !== stored) {
      if (!unowned || !shared.store.set("drafts-adopter", next)) clearLocalText();
      if (next) shared.store.set("account", next);
      else shared.store.set("drafts-adopter", NO_ADOPTER);
    }
    if (next) {
      keepTabAccount(next);
      ownKept(next);
    }
    account = next;
    known();
    if (again) shared.draftSession = (0, shared.openDraftSession)();
    return true;
  }

  // Another tab signed this account out, or found another one signed in, and
  // cleared up. Left open, this page would store its account's data again.
  globalThis.addEventListener?.("storage", (e) => {
    if (e.key !== "duomu.account" || !account || shared.store.get("account", "") === account) return;
    // For the same account's next sign-in; refused if it is another one's by now.
    if (typeof shared.stageDrafts === "function") (0, shared.stageDrafts)();
    closePage();
    clearTabText();
    location.reload();
  });
});
