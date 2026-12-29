duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get withFiles() { return withFiles; },
    get imagesIn() { return imagesIn; },
    get plainLine() { return plainLine; },
    get userText() { return userText; },
    get draftStorage() { return draftStorage; },
    get openDraftSession() { return openDraftSession; },
    get draftSession() { return draftSession; }, set draftSession(value) { draftSession = value; },
    get draftsSignedOut() { return draftsSignedOut; }, set draftsSignedOut(value) { draftsSignedOut = value; },
    get signOutVersion() { return signOutVersion; }, set signOutVersion(value) { signOutVersion = value; },
    get sessionPrincipalKnown() { return sessionPrincipalKnown; }, set sessionPrincipalKnown(value) { sessionPrincipalKnown = !!value; },
    get onDraftAuthReady() { return onDraftAuthReady; },
    get suspendDraftsForAuth() { return suspendDraftsForAuth; },
    get legacyDrafts() { return legacyDrafts; },
    get draftIndex() { return draftIndex; }, set draftIndex(value) { draftIndex = value; },
    get draftNotice() { return draftNotice; }, set draftNotice(value) { draftNotice = value; },
    get draftSources() { return draftSources; }, set draftSources(value) { draftSources = value; },
    get nextDraftPrune() { return nextDraftPrune; }, set nextDraftPrune(value) { nextDraftPrune = value; },
    get missingSince() { return missingSince; },
    get scheduleDraftPrune() { return scheduleDraftPrune; },
    get draftMissingFromLists() { return draftMissingFromLists; },
    get syncDraftIndex() { return syncDraftIndex; },
    get receiveDraftIndexChange() { return receiveDraftIndexChange; },
    get bindComposer() { return bindComposer; },
  };

  function withLocalFiles(text, files, preserve = false) {
    if (!files.length) return { text, local: [] };
    const local = [];
    const ps = files.map((f) => {
      if (f.path) return f.path;
      const p = `${shared.LOCAL_PATH}${Math.random().toString(16).slice(2, 8).padEnd(6, "0")}-${f.name}`;
      if (f.thumb) {
        shared.thumbs.set(p, f.thumb);
        shared.thumbMeta.set(p, { size: f.size, machine: "", path: p, thumb: false });
        local.push(p);
      }
      return p;
    });
    return { text: attachText(text, ps, preserve), local };
  }
  const forgetLocal = (ps) => ps.forEach((p) => { shared.thumbs.delete(p); shared.thumbMeta.delete(p); });
  const attachText = (text, paths, preserve = false) =>
    (text.trim() ? (preserve ? text : text.trim()) + "\n\n" : "") + "附件：\n" + paths.join("\n");
  async function withFiles(fileBox, files, text, owner, preserve = false) {
    if (!files.length) return text;
    await fileBox.ready(files, owner);
    if (files.some((f) => f.err)) throw new Error(globalThis.DuomuI18n?.t("pane.filesFailed") ?? "有文件没传上去，点 ↻ 重传或移除后再发");
    return attachText(text, files.map((f) => f.path), preserve);
  }
  // Bare image paths also get thumbnails. Markdown links keep their own
  // machine scope and are opened through the link.
  const IMG_PATH = /(?:^|[\s(（`"'：:，、,;；>])((?:~|\/)[^\s`"'()（）<>，、,;；]*\.(?:png|jpe?g|gif|webp|svg))(?=$|[\s)）`"'，。、,;；!?！？])/gim;
  function imagesIn(t) {
    const clean = String(t || "").replace(/```[\s\S]*?```/g, " ").replace(/!?\[[^\]\n]*\]\([^)\n]+\)/g, " ");
    const ps = [...new Set([...clean.matchAll(IMG_PATH)].map((m) => m[1]))].slice(0, 6);
    return ps.length ? `<span class="thumbs">${ps.map(shared.thumbBtn).join("")}</span>` : "";
  }
  // Markdown as one plain line, for quotes: no marks, list dashes or breaks.
  const plainLine = (t) => (t || "").split("\n").map((l) => l.replace(/^\s*(?:[-*+]|\d+\.|#+|>)\s+/, "").trim()).filter(Boolean).join(" ")
    .replace(/\\([!"#$%&'()*+,\-.\/:;<=>?@\[\\\]^_`{|}~])/g, "$1")
    .replace(/\*\*|__|`/g, "").replace(/\[([^\]]*)\]\([^)]*\)/g, "$1");
  function userBody(text, mentionRefs = null) {
    const plain = (value) => {
      // Keep generated anchors out of file and image matching. Escaped text cannot contain HTML comments.
      const links = [];
      const escaped = (0, shared.replaceBareLinks)((0, shared.esc)(value), (html) => `<!--${links.push(html) - 1}-->`, true);
    const files = escaped.replace(shared.FILE_RE, (_, pre, p) => `${pre}<a ${(0, shared.fileLinkAttrs)((0, shared.unesc)(p), p, globalThis.DuomuI18n?.t("pane.openFileTitle") ?? "打开这个文件")}>${p}</a>`);
      return (0, shared.withImages)(files).replace(/<!--(\d+)-->/g, (_, i) => links[i]);
    };
    return mentionRefs !== null && typeof shared.mentionRenderText === "function" ? (0, shared.mentionRenderText)(text, plain, mentionRefs) : plain(text);
  }
  // A user message's attachments: images as thumbnails, other files by name
  // (not server paths).
  const QUOTE_PREFIX_RE = /^> (?:引用 ([^：\n]{1,40})：|Quoting ([^:\n]{1,40}): )([^\n]+)(?:\n\n|\n|$)/;
  function userText(t, selectable = false, mentionEcho = false) {
    let quote = "";
    const qm = QUOTE_PREFIX_RE.exec(t);
    if (qm) {
      quote = (0, shared.quoteLine)({ who: qm[1] || qm[2], text: qm[3] });
      t = t.slice(qm[0].length);
    }
    const mentions = typeof shared.mentionParseSent === "function" ? (0, shared.mentionParseSent)(t) : { text: t, refs: null };
    t = mentions.text;
    const file = shared.fileQuotes.renderSent(t);
    t = file.text;
    quote += file.html;
    const i = t.lastIndexOf("附件：\n");
    const refs = mentionEcho ? mentions.refs : null;
    const body = (s) => selectable ? `<div class="chat-quote-body">${userBody(s, refs)}</div>` : userBody(s, refs);
    if (i < 0) return quote + body(t);
    const paths = t.slice(i + 4).split("\n").map((p) => p.trim()).filter(Boolean);
    const imgs = paths.filter((p) => shared.IMG_EXT.test(p)), rest = paths.filter((p) => !shared.IMG_EXT.test(p));
    const name = (p) => p.split("/").pop().replace(/^[0-9a-f]{6}-/, "");
    return quote + body(t.slice(0, i).trimEnd())
      + (imgs.length ? `<span class="thumbs">${imgs.map(shared.thumbBtn).join("")}</span>` : "")
      + (rest.length ? `<span class="att">${rest.map((p) => `<a ${(0, shared.fileLinkAttrs)(p, (0, shared.esc)(p), (0, shared.esc)(p))}>📎 ${(0, shared.esc)(name(p))}</a>`).join("")}</span>` : "");
  }

  const draftStorage = duomuShareStorage;
  // Only the submit's restore wait is bounded; logout cleanup and draft writes keep their own lifetime.
  const DRAFT_RESTORE_WAIT = 5000, DRAFT_SAVE_DELAY = 250, DRAFT_SAVE_MAX_DELAY = 1000;
  const DRAFT_PENDING_PREFIX = "duomu.draft-pending.", DRAFT_EPOCH_KEY = "duomu.draft-epoch";
  const draftTabID = draftStorage.newID();
  const draftTabOpenedAt = Date.now();
  const hasWebStorage = () => typeof localStorage === "object" && localStorage !== null &&
    typeof localStorage.getItem === "function" && typeof localStorage.setItem === "function" && typeof localStorage.removeItem === "function";
  const removeStorageItem = (name, label) => {
    if (!hasWebStorage()) return;
    try { localStorage.removeItem(name); } catch (err) { console.warn(label + ":", err); }
  };
  let sessionPrincipalKnown = false, lastDraftPrincipal = null;
  var draftControllers;
  const hasPrincipalReady = () => sessionPrincipalKnown === true;
  const currentPrincipal = () => (typeof shared.sessionPrincipal === "string" ? shared.sessionPrincipal : "");
  const appHidden = () => !!(typeof shared.$ === "function" && (0, shared.$)("#app")?.hidden);
  let draftEpoch = null, draftEpochSeq = 0;
  const openDraftSession = () => {
    const seq = ++draftEpochSeq;
    draftEpoch = null;
    return draftStorage.epoch().then((value) => {
      if (seq === draftEpochSeq && !draftsSignedOut) {
        draftEpoch = value;
        if (hasWebStorage()) {
          try { localStorage.setItem(DRAFT_EPOCH_KEY, String(value)); }
          catch (err) { console.warn("caching draft epoch:", err); }
        }
      }
      return value;
    }).catch((err) => { console.warn("opening local drafts:", err); return null; });
  };
  let draftSession = openDraftSession(), draftsSignedOut = false, signOutVersion = 0;
  const retryDraftSession = async (sessionPromise) => {
    const session = await sessionPromise;
    if (session != null || draftsSignedOut) return session;
    if (draftSession === sessionPromise) draftSession = openDraftSession();
    return draftSession;
  };
  const currentDraftEpoch = () => {
    if (draftEpoch != null) return draftEpoch;
    if (hasWebStorage()) {
      try {
        const raw = localStorage.getItem(DRAFT_EPOCH_KEY);
        if (raw != null && /^\d+$/.test(raw)) return Number(raw);
      } catch (err) {
        console.warn("reading cached draft epoch:", err);
      }
    }
    return 0;
  };
  const stagedDraftKey = (key) => `${DRAFT_PENDING_PREFIX}${draftTabID}:${key}`;
  const clearStagedDraft = (key) => removeStorageItem(stagedDraftKey(key), "clearing staged draft");
  const clearOwnStagedDrafts = () => {
    if (!hasWebStorage()) return;
    const prefix = `${DRAFT_PENDING_PREFIX}${draftTabID}:`;
    try {
      for (const name of Object.keys(localStorage)) {
        if (name.startsWith(prefix)) removeStorageItem(name, "clearing tab staged draft");
      }
    } catch (err) {
      console.warn("listing tab staged drafts:", err);
    }
  };
  const writeStagedDraft = (key, payload) => {
    if (!hasWebStorage()) return;
    try { localStorage.setItem(stagedDraftKey(key), JSON.stringify(payload)); } catch (err) { console.warn("staging draft:", err); }
  };
  const isValidPendingQuote = (q) => !!q && typeof q === "object" && !Array.isArray(q) && typeof q.id === "string";
  const isValidPendingPaste = (p) => !!p && typeof p === "object" && !Array.isArray(p) && typeof p.id === "string" && typeof p.text === "string";
  const isValidPendingReply = (r) => r === null || (typeof r === "object" && !Array.isArray(r));
  const isValidPendingState = (s) => !!s && typeof s === "object" && !Array.isArray(s) &&
    typeof s.text === "string" &&
    isValidPendingReply(s.reply) &&
    Array.isArray(s.quotes) && s.quotes.every(isValidPendingQuote) &&
    Array.isArray(s.pastes) && s.pastes.every(isValidPendingPaste);
  const isValidPendingPatch = (p) => !!p && typeof p === "object" && !Array.isArray(p) &&
    (p.patchId === undefined || typeof p.patchId === "string") &&
    isValidPendingState(p.before) && isValidPendingState(p.next);
  const isValidPendingEntry = (entry) => !!entry && typeof entry === "object" && !Array.isArray(entry) &&
    typeof entry.key === "string" &&
    typeof entry.tab === "string" &&
    typeof entry.epoch === "number" && Number.isFinite(entry.epoch) &&
    typeof entry.principal === "string" &&
    (entry.at === undefined || (typeof entry.at === "number" && Number.isFinite(entry.at))) &&
    (entry.openedAt === undefined || (typeof entry.openedAt === "number" && Number.isFinite(entry.openedAt))) &&
    Array.isArray(entry.patches) && entry.patches.every(isValidPendingPatch);
  const startsFromEmptyText = (entry) => entry.patches.length > 0 && entry.patches[0].before.text === "";
  let pendingDrain = Promise.resolve();
  function drainPendingDrafts(onlyKey = null) {
    if (!hasWebStorage() || draftsSignedOut || !hasPrincipalReady()) return Promise.resolve(new Set());
    const run = pendingDrain.then(async () => {
      const replayedKeys = new Set();
      if (draftsSignedOut || !hasPrincipalReady()) return replayedKeys;
      const items = [];
      try {
        for (const name of Object.keys(localStorage)) {
          if (!name.startsWith(DRAFT_PENDING_PREFIX)) continue;
          const raw = localStorage.getItem(name);
          if (!raw) { removeStorageItem(name, "removing empty staged draft"); continue; }
          let entry;
          try {
            entry = JSON.parse(raw);
          } catch (err) {
            console.warn("dropping malformed staged draft:", name, err);
            removeStorageItem(name, "removing malformed staged draft");
            continue;
          }
          if (!isValidPendingEntry(entry)) {
            console.warn("dropping invalid staged draft:", name);
            removeStorageItem(name, "removing invalid staged draft");
            continue;
          }
          if (entry.tab === draftTabID) continue;
          if (onlyKey && entry.key !== onlyKey) continue;
          items.push({ name, entry });
        }
      } catch (err) {
        console.warn("reading staged drafts:", err);
        return replayedKeys;
      }
      if (!items.length) return replayedKeys;
      items.sort((a, b) => (a.entry.at || 0) - (b.entry.at || 0));
      const sessionPromise = draftSession;
      let session = await sessionPromise;
      if (session == null && !draftsSignedOut) session = await retryDraftSession(sessionPromise);
      if (session == null || draftsSignedOut || !hasPrincipalReady()) return replayedKeys;
      const empty = draftStorage.emptyDraft();
      const principal = currentPrincipal();
      const eligible = [];
      for (const item of items) {
        const { name, entry } = item;
        if (draftsSignedOut || !hasPrincipalReady()) return replayedKeys;
        if (entry.principal !== principal) {
          removeStorageItem(name, "removing staged draft for another account");
          continue;
        }
        if (entry.epoch !== session) {
          removeStorageItem(name, "removing stale-epoch staged draft");
          continue;
        }
        const safePatches = entry.patches.filter(isNonDestructivePatch);
        if (!safePatches.length) {
          removeStorageItem(name, "removing non-additive staged draft");
          continue;
        }
        eligible.push({ name, entry, safePatches });
      }
      // Collapse sequential offline rewrites (e.g. IndexedDB unavailable across
      // consecutive reloads) so only the latest rewrite replays instead of
      // concatenating superseded versions. Truly concurrent tabs (whose
      // openedAt precedes the earlier tab's leave time) both remain and merge.
      const latestByKey = new Map();
      const toReplay = [];
      for (const item of eligible) {
        const prev = latestByKey.get(item.entry.key);
        if (prev &&
            typeof item.entry.openedAt === "number" &&
            typeof prev.entry.at === "number" &&
            item.entry.openedAt >= prev.entry.at &&
            startsFromEmptyText(prev.entry) &&
            startsFromEmptyText(item.entry)) {
          const prevIdx = toReplay.indexOf(prev);
          if (prevIdx >= 0) toReplay.splice(prevIdx, 1);
          removeStorageItem(prev.name, "removing superseded offline staged draft");
        }
        latestByKey.set(item.entry.key, item);
        toReplay.push(item);
      }
      let changed = false;
      for (const { name, entry, safePatches } of toReplay) {
        if (draftsSignedOut || !hasPrincipalReady()) return replayedKeys;
        try {
          let committed = true, lastMeta;
          for (const patch of safePatches) {
            const record = await draftStorage.writeDraft(
              entry.key,
              entry.epoch,
              { ...empty, ...patch.before, files: [] },
              { ...empty, ...patch.next, files: [] },
              false,
              false,
              patch.patchId || "",
            );
            if (!record) { committed = false; break; }
            lastMeta = record.meta;
          }
          if (!committed) {
            removeStorageItem(name, "removing rejected staged draft");
            continue;
          }
          removeStorageItem(name, "removing applied staged draft");
          replayedKeys.add(entry.key);
          if (lastMeta !== undefined) {
            changed = updateDraftIndex(entry.key, lastMeta) || changed;
            (0, shared.notifyDraftChange)(entry.key, false, lastMeta);
          }
        } catch (err) {
          console.warn("replaying staged draft:", name, err);
          if (err instanceof TypeError || err instanceof RangeError) {
            removeStorageItem(name, "removing broken staged draft");
          }
        }
      }
      if (changed) shared.sharePicker?.refresh();
      return replayedKeys;
    }).catch((err) => {
      console.warn("recovering staged drafts:", err);
      return new Set();
    });
    pendingDrain = run;
    return run;
  }
  function suspendDraftsForAuth() {
    sessionPrincipalKnown = false;
    clearOwnStagedDrafts();
    for (const ctrl of draftControllers || []) ctrl.suspend();
  }
  function onDraftAuthReady(principal) {
    const nextPrincipal = typeof principal === "string" ? principal : "";
    const switched = lastDraftPrincipal != null && lastDraftPrincipal !== nextPrincipal;
    lastDraftPrincipal = nextPrincipal;
    sessionPrincipalKnown = true;
    if (switched) {
      clearOwnStagedDrafts();
      for (const ctrl of draftControllers || []) ctrl.onAuthSwitch();
    }
    return drainPendingDrafts().then((replayedKeys) => {
      if (replayedKeys && replayedKeys.size) {
        for (const ctrl of draftControllers || []) ctrl.reloadKeys(replayedKeys);
      }
      if (switched || (replayedKeys && replayedKeys.size)) {
        return syncDraftIndex().then(() => shared.sharePicker?.refresh());
      }
    }).catch((err) => console.warn("syncing authenticated drafts:", err));
  }
  // Keep text from preview builds through the first persisted-drafts release.
  async function migrateDraftText() {
    const session = await draftSession;
    if (session == null) return;
    const prefix = "duomu.draft.";
    for (const name of Object.keys(localStorage)) {
      if (!name.startsWith(prefix)) continue;
      const oldKey = name.slice(prefix.length), key = draftStorage.draftKey(...JSON.parse(oldKey));
      const saved = shared.store.get("draft." + oldKey);
      const empty = draftStorage.emptyDraft();
      if (saved && !await draftStorage.writeDraft(key, session, empty, { ...empty, ...saved }, false, true)) return;
      shared.store.del("draft." + oldKey);
    }
  }
  const legacyDrafts = migrateDraftText().catch((err) => console.warn("migrating local drafts:", err));
  let draftIndex = new Map(), draftNotice = 0, indexChanges;
  let draftPruneTimer, draftSources = "", nextDraftPrune = Infinity;
  const missingSince = new Map();
  const justSavedDrafts = new Set();
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) { scheduleDraftPrune(); return; }
    missingSince.clear();
    nextDraftPrune = Infinity;
  });
  function scheduleDraftPrune(key) {
    if (key) justSavedDrafts.add(key);
    if (draftPruneTimer || document.hidden || (0, shared.$)("#app").hidden || !shared.localShareStateReady) return;
    draftPruneTimer = setTimeout(async () => {
      draftPruneTimer = null;
      if ((0, shared.$)("#app").hidden) return;
      try {
        await legacyDrafts;
        const protectedKeys = new Set(justSavedDrafts);
        justSavedDrafts.clear();
        const now = Date.now();
        nextDraftPrune = Infinity;
        const removed = await draftStorage.pruneDrafts((key) => {
          const missing = !document.hidden && !protectedKeys.has(key) && !justSavedDrafts.has(key) && draftMissingFromLists(key);
          const due = draftStorage.orphanDeadline(missingSince, key, missing, now);
          if (due > now) nextDraftPrune = Math.min(nextDraftPrune, due);
          return due !== 0 && due <= now;
        });
        let refresh = false;
        for (const key of removed) {
          missingSince.delete(key);
          refresh = updateDraftIndex(key, null) || refresh;
          (0, shared.notifyDraftChange)(key, true, null);
        }
        if (refresh) shared.sharePicker.refresh();
      } catch (err) { console.warn("clearing expired drafts:", err); }
    }, 250);
  }
  function draftMissingFromLists(key) {
    const [form, id, node] = JSON.parse(key);
    if (!id || !["composer", "x-composer"].includes(form) || (0, shared.shareHostDown)(node)) return false;
    if (node && !shared.state.machines?.some((m) => m.id === node)) return false;
    if (id === (form === "composer" ? shared.current : shared.extCur)) return false;
    const hub = shared.remote.get((0, shared.hubSuffix)(node).slice(1));
    if (form === "composer") return !(0, shared.find)(id) && ((0, shared.hubSuffix)(node) ? !!hub?.online : shared.localState.ok === true);
    return !shared.ext.some((e) => e.id === id) && ((0, shared.hubSuffix)(node) ? !!hub?.extReady : shared.localExtReady);
  }
  function setDraftMeta(index, key, meta) {
    if (meta) index.set(key, meta);
    else index.delete(key);
  }
  function updateDraftIndex(key, meta) {
    const previous = draftIndex.get(key);
    setDraftMeta(draftIndex, key, meta);
    indexChanges?.set(key, meta);
    return !!previous !== !!meta || previous?.text !== meta?.text;
  }
  async function syncDraftIndex() {
    const notice = ++draftNotice, changes = indexChanges = new Map();
    try {
      await drainPendingDrafts();
      const entries = await draftStorage.draftIndex();
      if (notice !== draftNotice) return;
      draftIndex = new Map(entries.map((record) => [record.key, record]));
      for (const [key, meta] of changes) setDraftMeta(draftIndex, key, meta);
    } catch (err) {
      console.warn("reading draft index:", err);
    } finally {
      if (indexChanges === changes) indexChanges = null;
    }
  }
  async function receiveDraftIndexChange({ key, meta }) {
    if (draftsSignedOut) return;
    // Pages still running an older build may send key-only notifications.
    if (!key) { await syncDraftIndex(); shared.sharePicker.refresh(); return; }
    const auth = signOutVersion;
    try {
      const next = meta === undefined ? await draftStorage.getDraftMeta(key) : meta;
      if (!draftsSignedOut && auth === signOutVersion && updateDraftIndex(key, next)) shared.sharePicker.refresh();
    } catch (err) { console.warn("reading draft metadata:", err); }
  }
  const fileSnapshot = ({ file, name, size, path, uploadedAt }) => ({ file, name, size, path, uploadedAt });
  const snapshotDraft = (draft) => ({
    text: draft.text, reply: draft.reply,
    quotes: draft.quotes.map((q) => ({ ...q })),
    pastes: (draft.pastes || []).map((p) => ({ id: p.id, text: p.text })),
    files: draft.files.map((f) => ({
      ...fileSnapshot(f), id: f.id, stamp: f.stamp, err: f.err, edits: f.edits, orig: f.orig && fileSnapshot(f.orig),
    })),
  });

  const { draftFilesDiffer } = draftStorage;
  const sameDraftReply = (a, b) => a?.entry === b?.entry && a?.who === b?.who && a?.label === b?.label && a?.text === b?.text;

  const pendingPayload = (draft) => ({
    text: draft.text,
    reply: draft.reply,
    quotes: draft.quotes.map((q) => ({ ...q })),
    pastes: (draft.pastes || []).map((p) => ({ id: p.id, text: p.text })),
  });
  const hasPendingContent = (p) => !!(p?.text || p?.reply || p?.quotes?.length || p?.pastes?.length);
  const pendingDiffers = (a, b) => a.text !== b.text || !sameDraftReply(a.reply, b.reply) ||
    draftStorage.draftQuotesDiffer(a.quotes, b.quotes) || draftStorage.draftPastesDiffer(a.pastes || [], b.pastes || []);
  // Synchronous staging is strictly additive/non-destructive: it may recover
  // unsaved updates, but must never delete an existing draft, card, quote, reply,
  // or attachment (deletions only commit through IndexedDB after confirmation).
  const isNonDestructivePatch = (patch) => {
    if (!patch?.before || !patch?.next) return false;
    if (!pendingDiffers(patch.before, patch.next)) return false;
    if (!hasPendingContent(patch.next)) return false;
    if (patch.before.text && !patch.next.text) return false;
    if (patch.before.reply && !patch.next.reply) return false;
    const nextQuoteIds = new Set((patch.next.quotes || []).map((q) => q.id));
    if ((patch.before.quotes || []).some((q) => !nextQuoteIds.has(q.id))) return false;
    const nextPasteIds = new Set((patch.next.pastes || []).map((p) => p.id));
    if ((patch.before.pastes || []).some((p) => !nextPasteIds.has(p.id))) return false;
    return true;
  };

  function bindComposer(form, input, send, machine, onEmpty, slashOf, scope = () => "", onSelect) {
    const drafts = new Map();
    const keyOf = (id, node) => draftStorage.draftKey(form.id, id, node);
    let active;
    const draw = (draft) => {
      if (draft !== active || form._isOptLinked?.()) return;
      const textChanged = input.value !== draft.text;
      if (textChanged) input.value = draft.text;
      (0, shared.grow)(input);
      if (textChanged) form._resetPromptColon?.();
      fileBox?.draw();
      onSelect?.(draft);
      quoteBox.draw(draft);
      pasteBox?.draw(draft);
    };
    const draftDiffers = (a, b) => a.text !== b.text || !sameDraftReply(a.reply, b.reply) ||
      draftFilesDiffer(a.files, b.files) || draftStorage.draftQuotesDiffer(a.quotes, b.quotes) ||
      draftStorage.draftPastesDiffer(a.pastes || [], b.pastes || []);
    const apply = (draft, record, resume) => {
      const filesChanged = draftFilesDiffer(draft.files, record.files);
      const quotes = record.quotes || [], quotesChanged = draftStorage.draftQuotesDiffer(draft.quotes, quotes);
      const pastes = record.pastes || [], pastesChanged = draftStorage.draftPastesDiffer(draft.pastes || [], pastes);
      const changed = draft.text !== record.text || !sameDraftReply(draft.reply, record.reply) || filesChanged || quotesChanged || pastesChanged;
      draft.text = record.text;
      draft.reply = record.reply;
      if (quotesChanged) draft.quotes = quotes;
      if (pastesChanged) draft.pastes = pastes;
      if (filesChanged) fileBox?.restore(draft, record.files, resume);
      draft.baseline = snapshotDraft(draft);
      if (changed) draw(draft);
      if (quotesChanged) (0, shared.drawFeedback)();
    };
    const hasDeferredSave = (draft) => draft.saveTimer != null || draft.saveWhenReady;
    const cancelDeferredSave = (draft) => {
      clearTimeout(draft.saveTimer);
      draft.saveTimer = null;
      draft.saveDeadline = null;
      draft.saveWhenReady = false;
    };
    const save = (draft) => {
      cancelDeferredSave(draft);
      if (active === draft && !form._isOptLinked?.() && input.value !== draft.text) draft.text = input.value;
      const compare = draft.inFlight ? draft.queued : draft.baseline;
      const next = snapshotDraft(draft);
      if (draftsSignedOut || draft.revoked || !draftDiffers(compare, next)) {
        if (!draft.inFlight && !draft.revoked && !draftsSignedOut && !pendingDiffers(draft.baseline, next)) {
          draft.deferredPatchId = null;
          draft.deferredNext = null;
          clearStagedDraft(draft.key);
        }
        return draft.writing;
      }
      const version = ++draft.version, sessionPromise = draftSession;
      const nextPending = pendingPayload(next);
      const patchId = draft.deferredPatchId && draft.deferredNext && !pendingDiffers(draft.deferredNext, nextPending)
        ? draft.deferredPatchId
        : draftStorage.newID();
      draft.deferredPatchId = null;
      draft.deferredNext = null;
      const patchEntry = { patchId, before: pendingPayload(compare), next: nextPending };
      const hasPendingDiff = pendingDiffers(patchEntry.before, patchEntry.next);
      const keepForStage = hasPendingDiff && isNonDestructivePatch(patchEntry);
      draft.queued = next;
      draft.inFlight++;
      if (keepForStage) {
        draft.inflightPatches.push(patchEntry);
      } else if (hasPendingDiff) {
        draft.inflightPatches.length = 0;
        clearStagedDraft(draft.key);
      }
      draft.writing = draft.writing.then(async () => {
        let session = await sessionPromise;
        if (session == null && !draft.revoked) session = await retryDraftSession(sessionPromise);
        if (draftsSignedOut || draft.revoked) return;
        // Without storage the edit is still unsaved: reload must keep it, not restore the stored copy.
        if (session == null) { draft.saveFailed = true; return; }
        const before = draft.baseline;
        const filesChanged = draftFilesDiffer(before.files, next.files);
        const record = await draftStorage.writeDraft(draft.key, session, before, next, filesChanged, false, patchId);
        if (!record || draftsSignedOut || draft.revoked) return;
        draft.saveFailed = false;
        draft.baseline = next;
        if (updateDraftIndex(draft.key, record.meta)) shared.sharePicker?.refresh();
        if (draft.version === version && !draft.pending) apply(draft, record, false);
        else if (draft.pending) draft.needsSync = true;
        (0, shared.notifyDraftChange)(draft.key, false, record.meta);
        if (filesChanged && next.files.length || !draftStorage.hasDraft(before)) scheduleDraftPrune(draft.key);
      }).catch((err) => {
        draft.saveFailed = true;
        console.warn("saving draft:", err);
      }).finally(() => {
        draft.inFlight--;
        const idx = draft.inflightPatches.indexOf(patchEntry);
        if (idx >= 0) draft.inflightPatches.splice(idx, 1);
        if (!draft.inFlight && draft.saveWhenReady) save(draft);
        else if (!draft.inFlight && !hasDeferredSave(draft) && !draft.saveFailed && !draft.revoked && !draftsSignedOut) {
          const cur = snapshotDraft(draft);
          if (!pendingDiffers(draft.baseline, cur)) {
            clearStagedDraft(draft.key);
          }
        }
      });
      return draft.writing;
    };
    const stagePendingDraft = (draft) => {
      if (!draft || draftsSignedOut || draft.revoked || !hasPrincipalReady() || appHidden()) return;
      const patches = draft.inflightPatches.filter(isNonDestructivePatch);
      if (!draft.pending) {
        if (active === draft && !form._isOptLinked?.() && input.value !== draft.text) draft.text = input.value;
        const tailCompare = draft.inFlight ? draft.queued : draft.baseline;
        const tailSnap = snapshotDraft(draft);
        const tailBefore = pendingPayload(tailCompare);
        const tailNext = pendingPayload(tailSnap);
        const tailCandidate = { before: tailBefore, next: tailNext };
        if (pendingDiffers(tailBefore, tailNext)) {
          if (isNonDestructivePatch(tailCandidate)) {
            if (!draft.deferredPatchId || !draft.deferredNext || pendingDiffers(draft.deferredNext, tailNext)) {
              draft.deferredPatchId = draftStorage.newID();
              draft.deferredNext = tailNext;
            }
            patches.push({
              patchId: draft.deferredPatchId,
              before: tailBefore,
              next: tailNext,
            });
          } else if (!hasPendingContent(tailNext)) {
            clearStagedDraft(draft.key);
            return;
          }
        }
      }
      if (!patches.length) {
        clearStagedDraft(draft.key);
        return;
      }
      writeStagedDraft(draft.key, {
        key: draft.key,
        tab: draftTabID,
        epoch: currentDraftEpoch(),
        principal: currentPrincipal(),
        openedAt: draftTabOpenedAt,
        at: Date.now(),
        patches,
      });
    };
    const flushOnLeave = () => {
      if (draftsSignedOut || !hasPrincipalReady() || appHidden()) return;
      for (const draft of drafts.values()) {
        if (draft.revoked) continue;
        stagePendingDraft(draft);
        if (hasDeferredSave(draft) && !draft.pending) save(draft);
      }
    };
    const scheduleSave = (draft) => {
      if (draftsSignedOut || draft.revoked) return;
      const now = Date.now();
      const deadline = draft.saveDeadline ?? now + DRAFT_SAVE_MAX_DELAY;
      cancelDeferredSave(draft);
      draft.saveDeadline = deadline;
      draft.version++;
      draft.saveTimer = setTimeout(() => {
        draft.saveTimer = null;
        if (draft.inFlight) draft.saveWhenReady = true;
        else save(draft);
      }, Math.min(DRAFT_SAVE_DELAY, Math.max(0, deadline - now)));
    };
    const flushDeferred = (draft) => {
      if (draft && hasDeferredSave(draft)) save(draft);
    };
    const reload = (draft, resume = false) => {
      flushDeferred(draft);
      const version = draft.version, submits = draft.submits;
      const ready = draft.writing.then(async () => {
        await legacyDrafts;
        await drainPendingDrafts(draft.key);
        if (draft.saveFailed && !draft.revoked && draftDiffers(draft.baseline, snapshotDraft(draft))) {
          await save(draft);
          return;
        }
        const record = await draftStorage.getDraft(draft.key);
        if (draft.pending) { draft.needsSync = true; return; }
        if (version !== draft.version || submits !== draft.submits || draft.revoked || (!record && resume)) return;
        apply(draft, record || draftStorage.emptyDraft(), resume);
      }).catch((err) => console.warn("restoring draft:", err)).finally(() => {
        if (draft.loading === ready) draft.loading = null;
      });
      return ready;
    };
    const draftFor = form._draftFor = (id, node) => {
      const key = keyOf(id, node);
      if (!drafts.has(key)) {
        const draft = {
          key, machine: node, hub: (0, shared.hubOf)(node), text: active ? "" : input.value, reply: null, files: [], quotes: [], pastes: [],
          restored: "", pending: 0, last: Promise.resolve(), writing: Promise.resolve(), submits: 0, version: 0,
          inFlight: 0, queued: null, saveFailed: false, inflightPatches: [], deferredPatchId: null, deferredNext: null,
        };
        draft.baseline = snapshotDraft(draft);
        drafts.set(key, draft);
        draft.loading = reload(draft, true);
      }
      return drafts.get(key);
    };
    const selectDraft = form._selectDraft = () => {
      const node = machine?.() || "", next = draftFor(scope(), node);
      if (active === next) { active.hub = (0, shared.hubOf)(node); return active; }
      flushDeferred(active);
      if (active && !form._isOptLinked?.() && active.text !== input.value) save(active);
      active = next;
      form._resetPromptColon?.();
      if (!active.loading) active.loading = reload(active);
      active.hub = (0, shared.hubOf)(node);
      draw(active);
      return active;
    };
    const activeDraft = () => {
      const opt = form._optDraft?.();
      if (opt) {
        const node = machine?.() || "";
        opt.machine = node;
        opt.hub = (0, shared.hubOf)?.(node) || null;
        return opt;
      }
      return selectDraft();
    };
    const saveAny = (draft) => (draft?._isOpt ? form._onOptDraftChanged?.(draft) : save(draft));
    const fileBox = machine && (0, shared.bindFiles)(
      form,
      activeDraft,
      () => activeDraft()?.files || [],
      () => { if (form._isOptLinked?.()) form._onOptDraftChanged?.(); },
      saveAny,
    );
    const revokeAllDrafts = () => {
      for (const draft of drafts.values()) {
        draft.revoked = true;
        cancelDeferredSave(draft);
        draft.inflightPatches.length = 0;
        draft.deferredPatchId = null;
        draft.deferredNext = null;
        apply(draft, draftStorage.emptyDraft(), false);
      }
      drafts.clear();
      active = null;
    };
    (draftControllers ||= new Set()).add({
      suspend() {
        for (const draft of drafts.values()) cancelDeferredSave(draft);
      },
      onAuthSwitch() {
        revokeAllDrafts();
      },
      reloadKeys(keys) {
        for (const key of keys) {
          const draft = drafts.get(key);
          if (draft && !draft.revoked) draft.loading = reload(draft);
        }
      },
    });
    (0, shared.onDraftChange)(({ key, indexOnly }) => {
      if (indexOnly) return;
      if (key == null) {
        draftEpoch = null;
        draftEpochSeq++;
        clearOwnStagedDrafts();
        revokeAllDrafts();
        return;
      }
      const draft = drafts.get(key);
      if (draft) draft.loading = reload(draft);
    });
    const quoteBox = shared.fileQuotes.bindDraft(form, input, activeDraft, {
      narrowMQ: shared.narrowMQ,
      name: () => (0, shared.describeFeedback)((0, shared.feedbackContext)(form))?.name || (globalThis.DuomuI18n?.t("pane.currentSession") ?? "当前会话"),
      changed: () => {
        (0, shared.drawFeedback)();
        if (form.id === "super-composer") shared.syncComposerTopic?.(activeDraft());
      },
      save: saveAny, toast:shared.toast, open: (q) => (0, shared.openFile)(q.path, false, { machine: q.machine, origin: (0, shared.feedbackContext)(form) }),
    });
    const pasteBox = globalThis.duomuPasteCards?.bindDraft(form, input, selectDraft, {
      save,
      saveEdit: scheduleSave,
      grow: shared.grow,
      newID: () => draftStorage.newID(),
    });
    form._quoteDrafts = () => [...drafts.values(), ...(form._optQuoteDrafts?.() || [])];
    form._revealQuote = quoteBox.reveal;
    form._refreshQuotes = (draft, focus) => {
      saveAny(draft);
      const current = form._optDraft?.() || active;
      if (draft !== current) return false;
      quoteBox.draw(current);
      if (form.id === "super-composer") shared.syncComposerTopic?.(current);
      if (focus) quoteBox.focus(focus);
      return true;
    };
    form._syncOptDraft = () => {
      const opt = form._optDraft?.();
      if (!opt) return;
      form._resetPromptColon?.();
      fileBox?.draw();
      quoteBox.draw(opt);
      if (form.id === "super-composer") shared.syncComposerTopic?.();
    };
    form._releaseOptFiles = (files) => {
      if (!fileBox || !Array.isArray(files)) return;
      for (const f of files) fileBox.release(f);
    };
    form._redrawNormalDraft = () => { if (active) draw(active); };
    form._saveDraft = () => {
      const draft = selectDraft();
      if (!form._isOptLinked?.()) draft.text = input.value;
      save(draft);
    };
    form._draftInfo = (id, node) => {
      const key = keyOf(id, node), draft = drafts.get(key);
      const stored = draftIndex.get(key);
      const text = !!draft?.text.trim() || !!draft?.pastes?.some((p) => p.text?.trim()) || !!stored?.text;
      return { text, any: text || !!draft?.reply || !!draft?.files.length || !!draft?.quotes.length || !!draft?.pastes?.length || !!stored };
    };
    form._appendShare = async (text, files, node, stillVisible) => {
      const auth = shared.signOutVersion;
      const draft = selectDraft();
      await draft.loading;
      await save(draft);
      const session = await draftSession;
      const epoch = session != null ? await draftStorage.epoch() : null;
      // Delivery gap follow-up needs the visible editor. System shares have an explicit destination.
      if (auth !== shared.signOutVersion || draft.revoked || draftsSignedOut || draft.machine !== node || session !== epoch ||
          (stillVisible && (draft !== active || form._isOptLinked?.() || !stillVisible()))) {
        throw new Error(globalThis.DuomuI18n?.t("pane.shareChanged") ?? "分享会话已变更");
      }
      const before = draft.text, submits = draft.submits;
      const suffix = text ? (before ? "\n\n" : "") + text : "";
      const setText = (value) => { draft.text = value; draw(draft); };
      if (suffix) setText(before + suffix);
      const { added, saved } = fileBox.add(files, draft);
      // Reveal the appended lines without focusing the editor or opening the keyboard.
      if (suffix && draft === active && !form._isOptLinked?.()) input.scrollTop = input.scrollHeight;
      const ids = new Set(added.map((f) => f.id));
      const undo = async () => {
        if (auth !== shared.signOutVersion || draft.revoked || draft.submits !== submits) return false;
        // Answering a pending question borrows the input from the ordinary draft.
        const value = draft === active && !form._isOptLinked?.() ? input.value : draft.text;
        const at = suffix ? duomuShare.undoPosition(value, before.length, suffix) : -1;
        const removed = draft.files.filter((f) => ids.has(f.id));
        if (at < 0 && !removed.length) return false;
        if (at >= 0) setText(value.slice(0, at) + value.slice(at + suffix.length));
        removed.forEach(fileBox.release);
        draft.files = draft.files.filter((f) => !ids.has(f.id));
        draw(draft);
        await save(draft);
        return true;
      };
      return { saved, undo };
    };
    const inflightFiles = new Set();
    form._prepareOptSend = (rawText, files = [], quotes = [], owner = null) => {
      const trimmed = String(rawText || "").trim();
      const message = quotes.length ? shared.fileQuotes.format(quotes, trimmed) : trimmed;
      if (!files.length) {
        return {
          shownText: message,
          ready: message,
          hasFiles: false,
          finish() {},
        };
      }
      for (const f of files) inflightFiles.add(f);
      const shown = withLocalFiles(message, files, false);
      const ready = withFiles(fileBox, files, message, owner, false);
      let done = false;
      return {
        shownText: shown.text,
        ready,
        hasFiles: true,
        finish(keepFiles = false) {
          if (done) return;
          done = true;
          for (const f of files) inflightFiles.delete(f);
          forgetLocal(shown.local);
          if (!keepFiles && fileBox) files.forEach(fileBox.release);
        },
      };
    };
    form._hasDraft = () => [...drafts.values()].some((draft) =>
      (draft !== active && draft.text.trim()) || draft.files.length || draft.pending || draft.reply || draft.quotes.length || draft.pastes?.length)
      || !!(form._optHasDraft?.());
    form._activeFiles = () => [...(active?.files || []), ...(form._optDraft?.()?.files || []), ...inflightFiles];
    if (slashOf) input._slashPrefetch = (0, shared.bindSlash)(input, slashOf);
    if (typeof shared.bindPromptColon === "function") (0, shared.bindPromptColon)(form, input, selectDraft);
    input.addEventListener("input", () => {
      if (form._isOptLinked?.()) { (0, shared.grow)(input); return; }
      const draft = selectDraft();
      draft.text = input.value;
      scheduleSave(draft);
      (0, shared.grow)(input);
    });
    input.addEventListener("blur", () => flushDeferred(active));
    document.addEventListener("visibilitychange", () => { if (document.hidden) flushOnLeave(); });
    globalThis.addEventListener?.("pagehide", () => flushOnLeave());
    globalThis.addEventListener?.("beforeunload", () => flushOnLeave());
    const hint = () => { input.enterKeyHint = shared.touchMQ.matches ? "enter" : "send"; };
    hint(); shared.touchMQ.addEventListener("change", hint);
    input.addEventListener("keydown", (e) => {
      if ((0, shared.isSendKey)(e)) { e.preventDefault(); form.requestSubmit(); }
    });
    // Show the message at once, then wait for earlier sends to this destination
    // and for these files. Only the same draft can take a failed message back.
    const restoreDraft = async (owner, text, files, quotes, pastes) => {
      if (owner.revoked) return;
      const value = owner === active ? input.value : owner.text;
      const head = value.startsWith(owner.restored) ? owner.restored : "";
      const tail = value.slice(head.length).replace(/^\n/, "");
      owner.restored = head ? (text ? head + "\n" + text : head) : text;
      owner.text = owner.restored ? (tail.trim() ? owner.restored + "\n" + tail : owner.restored) : value;
      owner.files = files.concat(owner.files);
      owner.quotes = quotes.concat(owner.quotes);
      owner.pastes = pastes.concat(owner.pastes || []);
      if (owner === active) {
        input.value = owner.text;
        (0, shared.grow)(input);
        form._resetPromptColon?.();
        fileBox?.draw();
        quoteBox.draw(owner);
        pasteBox?.draw(owner);
      }
      const saved = save(owner);
      if (quotes.length) (0, shared.drawFeedback)();
      return saved;
    };
    const queue = (owner, text, files, restore, quotes = [], pastes = [], includeReply = true) => {
      for (const f of files) inflightFiles.add(f);
      const hasPastes = pastes.length > 0;
      const bodyText = globalThis.duomuPasteCards ? globalThis.duomuPasteCards.format(pastes, text) : text;
      const message = shared.fileQuotes.format(quotes, bodyText, { preserveExtra: hasPastes });
      const ready = owner.last.then(() => withFiles(fileBox, files, message, owner, hasPastes));
      const shown = withLocalFiles(message, files, hasPastes);
      const deliver = async () => {
        // The last arg is the raw textarea text: envelopes (quotes, paste
        // cards, local attachment paths) must not enter prompt history.
        const sent = send(shown.text, ready, owner, files.length > 0, hasPastes, text, includeReply);
        if (!hasPastes) save(owner);
        return sent;
      };
      owner.pending++;
      owner.last = Promise.all([ready, deliver()]).then(([, sent]) => {
        if (restore && hasPastes && sent?.receipt?.state === "failed") {
          restoreDraft(owner, text, files, quotes, pastes).catch((err) => console.warn("restoring unsent draft:", err));
          return;
        }
        if (hasPastes) save(owner);
        if (files.length) files.forEach(fileBox.release);
      }, (err) => {
        if (restore) restoreDraft(owner, text, files, quotes, pastes).catch((restoreErr) => console.warn("restoring unsent draft:", restoreErr));
        (0, shared.toast)(err.message, "attn", err.toastOpts);
      }).finally(() => {
        for (const f of files) inflightFiles.delete(f);
        owner.pending--;
        if (!owner.pending && owner.needsSync && !owner.revoked) {
          owner.needsSync = false;
          owner.loading = reload(owner);
        }
        forgetLocal(shown.local);
      });
      return owner.last;
    };
    form._sendText = (text, { includeReply = true } = {}) => queue(selectDraft(), text, [], false, [], [], includeReply);
    let awaitingSubmit = false;
    form.addEventListener("submit", async (e) => {
      if (form._onOptSubmit?.(e)) return;
      e.preventDefault();
      if (awaitingSubmit) return;
      const owner = selectDraft();
      if (owner.loading) {
        const before = snapshotDraft(owner), text = input.value;
        awaitingSubmit = true;
        let timer, expired = false;
        const deadline = new Promise((resolve) => {
          timer = setTimeout(() => { expired = true; resolve(); }, DRAFT_RESTORE_WAIT);
        });
        try {
          while (owner.loading && !expired) await Promise.race([owner.loading, deadline]);
        } finally {
          clearTimeout(timer);
          awaitingSubmit = false;
        }
        if (active !== owner || draftsSignedOut || owner.revoked) return;
        if (text !== input.value || draftFilesDiffer(before.files, owner.files) ||
            !sameDraftReply(before.reply, owner.reply) || draftStorage.draftQuotesDiffer(before.quotes, owner.quotes) ||
            draftStorage.draftPastesDiffer(before.pastes || [], owner.pastes || [])) {
          (0, shared.toast)(globalThis.DuomuI18n?.t("pane.draftUpdated") ?? "草稿已更新，请确认后再发");
          return;
        }
      }
      if (active !== owner || draftsSignedOut || owner.revoked) return;
      const text = input.value, files = owner.files, quotes = owner.quotes, pastes = owner.pastes || [];
      const hasPasteText = pastes.some((p) => p.text.trim());
      if (!text.trim() && !hasPasteText && !files.length && !quotes.length) { onEmpty?.(); return; }
      if (pastes.length && hasDeferredSave(owner)) {
        // Persist any unsaved typing/card edits before clearing in-memory state,
        // so refreshing mid-upload or mid-request retains the latest paste draft.
        save(owner);
      }
      cancelDeferredSave(owner);
      owner.deferredPatchId = null;
      owner.deferredNext = null;
      if (!pastes.length) {
        owner.inflightPatches.length = 0;
        clearStagedDraft(owner.key);
      } else if (!owner.inFlight) {
        clearStagedDraft(owner.key);
      }
      owner.submits++;
      input.value = owner.text = owner.restored = "";
      owner.files = [];
      owner.quotes = [];
      owner.pastes = [];
      pasteBox?.resetExpanded?.();
      if (!pastes.length) save(owner);
      (0, shared.grow)(input);
      fileBox?.draw();
      quoteBox.draw(owner);
      pasteBox?.draw(owner);
      if (quotes.length) (0, shared.drawFeedback)();
      return queue(owner, text, files, true, quotes, pastes);
    });
  }

  bindComposer((0, shared.$)("#composer"), (0, shared.$)("#input"), async (draft, ready, owner, _files, _pastes, _raw, includeReply = true) => {
    const id = shared.current;
    if (!id) throw new Error(globalThis.DuomuI18n?.t("pane.noSession") ?? "没有选中会话");
    // What the page shows now, not when the attachments finish uploading.
    const expect = (0, shared.paneExpect)(id);
    typeof shared.promptPaneSend === "function" && shared.promptPaneSend(id);
    const re = includeReply ? owner?.reply : null;
    if (re) { owner.reply = null; (0, shared.drawPaneReply)(owner); }
    const shown = re ? (0, shared.withQuotePrefix)(draft, re) : draft;
    const sendReady = re ? Promise.resolve(ready).then((t) => (0, shared.withQuotePrefix)(t, re)) : ready;
    try {
      await (0, shared.trackSend)("p:" + id, shown, sendReady, async (text) => {
        try {
          await (0, shared.api)((0, shared.paneURL)(id, "submit"), { body: { text, expect } });
        } catch (err) {
          const changed = (0, shared.paneChangedError)(err, id, "draft");
          if (changed) throw changed;
          throw new Error(err.message.includes("blocked") ? (globalThis.DuomuI18n?.t("pane.agentBlocked") ?? "agent 正在等你确认，先处理上面的确认卡片") : err.message);
        }
      });
    } catch (err) {
      if (typeof shared.promptPaneSend === "function") shared.promptPaneSend(id, false);
      if (re) {
        owner.reply ||= re;
        if ((0, shared.$)("#composer")._selectDraft?.() === owner) (0, shared.drawPaneReply)(owner);
      }
      throw err;
    }
  }, () => (0, shared.paneDraftMachine)(shared.current || ""), () => (0, shared.sendKeys)(["enter"]), () => {
    const v = (0, shared.find)(shared.current);
    return v?.is_agent ? (0, shared.slashCtx)(v.machine, v.kind, v.cwd, true) : null;
  }, () => shared.current, (d) => (0, shared.drawPaneReply)(d));

});
