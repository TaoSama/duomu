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

  // How this device shows things, and what tells its tabs apart: all that
  // outlives an account. Any other key goes with it, so a new one is safe until
  // it is listed here.
  const DEVICE_KEYS = new Set(["theme", "skin", "text", "lang", "sendKey", "notify", "showReadOnly", "leaderAutoPin", "dockBadge", "mobilePlatform", "fold", "mode2",
    "sideW", "compactSideW", "sidebarCollapsed", "sideView", "sideKind", "extAll", "fileW", "runW", "taskDockWidth", "taskDockPinned", "term-overview", "code-wrap",
    "topicWashes", "crewStrip.mobile", "crewStrip.desktop", "local-app-off", "autoTab", "devTab", "eventsSub", "stats.dim", "stats.range", "stats.attDays", "kind",
    "auth-gen", "header-status-auth-gen", "drafts-adopter"]);
  const DEVICE_PREFIX = "header-status-auth-pending.";

  // How the account arranged its sidebar and where it starts sessions. Signing
  // out keeps it for the same account; it goes when another one signs in, or one
  // that cannot be told to be the same.
  const LAYOUT_ACCOUNT = "layout-account";
  const LAYOUT_KEYS = new Set(["sideProjects", "sideFold", "sideDerivedOpen", "sideLeaderFold", "recentDirs"]);
  const isLayout = (k) => LAYOUT_KEYS.has(k) || k.startsWith("recentDirs:");
  const layoutKeys = () => shared.store.keys().filter(isLayout);
  // The sidebar's modules read theirs as they load, after this one: another tab
  // may have replaced what is stored since.
  let loadedLayout = { owner: shared.store.get(LAYOUT_ACCOUNT, ""), any: layoutKeys().length > 0 };
  // adopting: an older build kept no id, see NO_ADOPTER.
  const layoutIsForeign = ({ owner, any }, next, adopting) => any && !adopting && (!next || owner !== next);
  function clearLayout() {
    for (const k of layoutKeys()) shared.store.del(k);
    shared.store.del(LAYOUT_ACCOUNT);
  }
  function keepLayoutAccount(id) {
    if (shared.store.get(LAYOUT_ACCOUNT, "") !== id) {
      shared.store.del(LAYOUT_ACCOUNT); // never the previous one's, if this fails
      if (!shared.store.set(LAYOUT_ACCOUNT, id)) clearLayout();
    }
    loadedLayout = { owner: id, any: true };
  }

  // Before anything that can fail or be cut short.
  function clearLocalText() {
    for (const k of shared.store.keys()) {
      if (!DEVICE_KEYS.has(k) && !k.startsWith(DEVICE_PREFIX) && !isLayout(k) && k !== LAYOUT_ACCOUNT) shared.store.del(k);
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

  // What this browser keeps of an account, as signing out removes it: all but
  // the layout, which claimAccount judges. This is the one place for it, whoever
  // finds that the account is over.
  async function clearLocalData() {
    shared.workbench.clearAnswers();
    shared.draftsSignedOut = true;
    shared.signOutVersion++;
    (0, shared.$)("#app").hidden = true; // nothing left for pagehide to save
    shared.forgetAccount?.(); // its streams would store more
    shared.forgetAllThreads?.();
    (0, shared.resetHeaderStatus)?.();
    clearLocalText();
    clearTabText();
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
    const foreignTab = tabTextIsForeign(next);
    if (foreignTab) clearTabText(); // read already: load the page again
    const storedLayout = { owner: shared.store.get(LAYOUT_ACCOUNT, ""), any: layoutKeys().length > 0 };
    const foreignLayout = layoutIsForeign(storedLayout, next, unowned);
    if (foreignLayout) clearLayout();
    if (foreignTab || foreignLayout || layoutIsForeign(loadedLayout, next, unowned) || (again ? !next || next !== before : before && next !== before)) {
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
    if (next) {
      keepTabAccount(next);
      keepLayoutAccount(next);
    }
    account = next;
    known();
    if (again) shared.draftSession = (0, shared.openDraftSession)();
    return true;
  }
});
