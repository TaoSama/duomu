duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get withFiles() { return withFiles; },
    get imagesIn() { return imagesIn; },
    get plainLine() { return plainLine; },
    get userText() { return userText; },
    get draftStorage() { return draftStorage; },
    get openDraftSession() { return openDraftSession; },
    get saveDrafts() { return saveDrafts; },
    get draftSession() { return draftSession; }, set draftSession(value) { draftSession = value; },
    get retryDraftSession() { return retryDraftSession; },
    get draftsSignedOut() { return draftsSignedOut; }, set draftsSignedOut(value) { draftsSignedOut = value; },
    get signOutVersion() { return signOutVersion; }, set signOutVersion(value) { signOutVersion = value; },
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
    get claimStagedDrafts() { return claimStagedDrafts; },
    get stageDrafts() { return stageDrafts; },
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
  const openDraftSession = () => (0, shared.openDrafts)().catch((err) => { console.warn("opening local drafts:", err); return null; });
  let draftSession = openDraftSession(), draftsSignedOut = false, signOutVersion = 0;
  const retryDraftSession = async (sessionPromise) => {
    const session = await sessionPromise;
    if (session != null || draftsSignedOut) return session;
    if (draftSession === sessionPromise) draftSession = openDraftSession();
    return draftSession;
  };
  // Signing out waits for what was typed last. Bounded: a database that does not
  // answer must not keep the account signed in on this page.
  var composerSaves; // composers may bind before this line runs
  const saveDrafts = () => Promise.race([Promise.all((composerSaves || []).flatMap((saveAll) => saveAll())), (0, shared.sleep)(DRAFT_RESTORE_WAIT)]);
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
        const session = await draftSession;
        if (session == null) return;
        const protectedKeys = new Set(justSavedDrafts);
        justSavedDrafts.clear();
        const now = Date.now();
        nextDraftPrune = Infinity;
        const removed = await draftStorage.pruneDrafts((key) => {
          const missing = !document.hidden && !protectedKeys.has(key) && !justSavedDrafts.has(key) && draftMissingFromLists(key);
          const due = draftStorage.orphanDeadline(missingSince, key, missing, now);
          if (due > now) nextDraftPrune = Math.min(nextDraftPrune, due);
          return due !== 0 && due <= now;
        }, session);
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
      const session = await draftSession;
      const entries = session == null ? [] : await draftStorage.draftIndex(session);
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
      const session = await draftSession;
      if (session == null) return;
      const next = meta === undefined ? await draftStorage.getDraftMeta(key, session) : meta;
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

  // What is stored: the messages with cards or attachments that are not out yet,
  // then what is in the composer. A reload gives all of it back.
  function storedDraft(draft) {
    const own = snapshotDraft(draft);
    if (!draft.sending.length) return own;
    const all = [...draft.sending, own];
    return {
      ...own, reply: all.findLast((d) => d.reply)?.reply || null, text: all.map((d) => d.text).filter(Boolean).join("\n\n"),
      quotes: all.flatMap((d) => d.quotes), pastes: all.flatMap((d) => d.pastes), files: all.flatMap((d) => d.files),
    };
  }

  const { draftFilesDiffer } = draftStorage;
  const sameDraftReply = (a, b) => a?.entry === b?.entry && a?.who === b?.who && a?.label === b?.label && a?.text === b?.text;

  // IndexedDB does not finish a write while the page goes away. What is typed but
  // not saved yet is staged in localStorage instead, under the account it belongs
  // to, and joins the saved draft once the hub confirms that account.
  // Key: duomu.draft-staged.<tab>.<draft>
  const STAGED = "draft-staged.";
  const stagedTab = STAGED + draftStorage.newID() + ".";
  const SEND_CUT_OFF_WAIT = 500;
  const claiming = new Map(), liveStaged = new Set(); // staged by a draft that is still open here
  var stagingComposers; // the main chat binds its composer before this runs
  const stageDrafts = () => { for (const composer of stagingComposers || []) composer.stage(); };
  const putBack = (name, entry) => { if (draftOwner() === entry.account) shared.store.set(name, entry); };
  globalThis.addEventListener?.("pagehide", () => { for (const [name, entry] of claiming) putBack(name, entry); });
  const draftOwner = () => (typeof shared.draftOwner === "function" ? (0, shared.draftOwner)() : "");
  const validStaged = (e) => typeof e?.key === "string" && typeof e.text === "string" && typeof e.from === "string" &&
    Array.isArray(e.seen) && Array.isArray(e.pastes);
  async function replayStaged(entry, session) {
    const empty = draftStorage.emptyDraft();
    const stored = (await draftStorage.getDraft(entry.key, session))?.text || "";
    // One of this page's own saves may have gone through after all.
    const own = stored === entry.text || entry.seen.includes(stored);
    const before = own || !entry.from ? stored : entry.from;
    const text = own || entry.from ? entry.text : [stored, entry.text].filter(Boolean).join("\n\n");
    return draftStorage.writeDraft(entry.key, session, { ...empty, text: before }, { ...empty, text, pastes: entry.pastes }, false);
  }
  async function claimStagedDrafts() {
    const account = draftOwner();
    if (!account || draftsSignedOut) return;
    await legacyDrafts;
    const session = await retryDraftSession(draftSession);
    if (session == null) return;
    const entries = shared.store.keys(STAGED).filter((name) => !liveStaged.has(name))
      .map((name) => [name, shared.store.get(name)]).sort(([, a], [, b]) => (a?.at || 0) - (b?.at || 0));
    for (const [name, entry] of entries) {
      if (draftsSignedOut || draftOwner() !== account) return;
      if (!validStaged(entry) || entry.account !== account) { shared.store.del(name); continue; }
      if (shared.store.get(name) == null) continue; // another tab took it
      claiming.set(name, entry);
      shared.store.del(name);
      try {
        const record = await replayStaged(entry, session);
        if (!record) throw new Error("the drafts were cleared meanwhile");
        if (updateDraftIndex(entry.key, record.meta)) shared.sharePicker?.refresh();
        for (const composer of stagingComposers || []) composer.reload(entry.key);
        (0, shared.notifyDraftChange)(entry.key, false, record.meta);
      } catch (err) {
        console.warn("restoring staged draft:", err);
        putBack(name, entry);
      } finally { claiming.delete(name); }
    }
  }

  function bindComposer(form, input, send, machine, onEmpty, slashOf, scope = () => "", onSelect) {
    const drafts = new Map();
    const keyOf = (id, node) => draftStorage.draftKey(form.id, id, node);
    let active;
    // Android keyboards compose every word, so composed text is saved on the usual timers. It is only
    // not staged: that would bring half-typed pinyin back sooner. Nothing else writes to the box meanwhile.
    let composing = false, onComposed = [];
    const endComposing = () => {
      composing = false;
      for (const done of onComposed.splice(0)) done();
    };
    // Browsers drop the composition then, without a compositionend.
    const setInput = (text) => { input.value = text; endComposing(); };
    const draw = (draft) => {
      if (draft !== active || form._isOptLinked?.()) return;
      const textChanged = input.value !== draft.text;
      if (textChanged) setInput(draft.text);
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
      draft.baseline = storedDraft(draft);
      draft.needsSync = false;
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
    const letGo = (draft) => {
      draft.staged = null;
      liveStaged.delete(stagedTab + draft.key);
    };
    const unstage = (draft) => {
      if (!draft.staged) return;
      letGo(draft);
      shared.store.del(stagedTab + draft.key);
    };
    const busy = (draft) => draft.pending > 0 || (composing && draft === active);
    const readInput = (draft) => {
      if (active === draft && !form._isOptLinked?.() && input.value !== draft.text) draft.text = input.value;
    };
    // Returns false when there is nothing to stage or no way to: then the ordinary save has to do.
    const stage = (draft) => {
      if (draftsSignedOut || draft.revoked || (composing && draft === active)) return false;
      readInput(draft);
      const { baseline } = draft, now = storedDraft(draft), { text } = now;
      const pastes = now.pastes.filter((p) => !baseline.pastes.some((q) => q.id === p.id && q.text === p.text));
      const typed = text !== baseline.text && text;
      if (!typed && !pastes.length) return false;
      const account = draftOwner();
      if (!account) return false;
      const entry = { key: draft.key, account, at: Date.now(), text, pastes, from: baseline.text, seen: draft.inFlight ? draft.saves : [baseline.text] };
      if (!shared.store.set(stagedTab + draft.key, entry)) return false;
      liveStaged.add(stagedTab + draft.key);
      draft.staged = { text, pastes, version: draft.version };
      return true;
    };
    const save = (draft) => {
      cancelDeferredSave(draft);
      readInput(draft);
      if (draft.staged && !draft.inFlight && shared.store.get(stagedTab + draft.key) == null) {
        // Another tab has put the staged text into the saved draft.
        const { text, pastes } = draft.staged;
        const kept = draft.baseline.pastes.filter((p) => !pastes.some((q) => q.id === p.id));
        draft.baseline = { ...draft.baseline, text, pastes: kept.concat(pastes) };
        letGo(draft);
      }
      const compare = draft.inFlight ? draft.queued : draft.baseline;
      const next = storedDraft(draft);
      if (draftsSignedOut || draft.revoked) return draft.writing;
      if (!draftDiffers(compare, next)) {
        if (!draft.inFlight) unstage(draft);
        return draft.writing;
      }
      const version = ++draft.version, sessionPromise = draftSession;
      if (!draft.inFlight) draft.saves = [draft.baseline.text];
      draft.saves.push(next.text);
      draft.queued = next;
      draft.inFlight++;
      draft.writing = draft.writing.then(async () => {
        let session = await sessionPromise;
        if (session == null && !draft.revoked) session = await retryDraftSession(sessionPromise);
        // After signing out too: the drafts stay with their account, see claim.
        if (draft.revoked) return;
        // Without storage the edit is still unsaved: reload must keep it, not restore the stored copy.
        if (session == null) { draft.saveFailed = true; return; }
        const before = draft.baseline;
        const filesChanged = draftFilesDiffer(before.files, next.files);
        const record = await draftStorage.writeDraft(draft.key, session, before, next, filesChanged);
        if (!record || draftsSignedOut || draft.revoked) return;
        draft.saveFailed = false;
        draft.baseline = next;
        if (draft.staged?.version <= version) unstage(draft);
        if (updateDraftIndex(draft.key, record.meta)) shared.sharePicker?.refresh();
        if (busy(draft)) draft.needsSync ||= draft.pending > 0 || draftDiffers(record, next);
        else if (draft.version === version) apply(draft, record, false);
        (0, shared.notifyDraftChange)(draft.key, false, record.meta);
        if (filesChanged && next.files.length || !draftStorage.hasDraft(before)) scheduleDraftPrune(draft.key);
      }).catch((err) => {
        draft.saveFailed = true;
        console.warn("saving draft:", err);
      }).finally(() => {
        draft.inFlight--;
        if (!draft.inFlight && draft.saveWhenReady) save(draft);
      });
      return draft.writing;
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
        else {
          save(draft);
          if (!draft.inFlight) syncLater(draft); // a save brings the stored copy along
        }
      }, Math.min(DRAFT_SAVE_DELAY, Math.max(0, deadline - now)));
    };
    const syncLater = (draft) => {
      if (busy(draft) || !draft.needsSync || draft.revoked) return;
      draft.needsSync = false;
      draft.loading = reload(draft);
    };
    const flushDeferred = (draft) => {
      if (draft && hasDeferredSave(draft)) save(draft);
    };
    (composerSaves ||= []).push(() => [...drafts.values()].map((draft) => (draft === active || hasDeferredSave(draft) ? save(draft) : draft.writing)));
    const reload = (draft, resume = false) => {
      flushDeferred(draft);
      const version = draft.version, submits = draft.submits;
      const ready = draft.writing.then(async () => {
        await legacyDrafts;
        if (draft.saveFailed && !draft.revoked && draftDiffers(draft.baseline, storedDraft(draft))) {
          await save(draft);
          return;
        }
        const session = await retryDraftSession(draftSession);
        if (session == null) return;
        const record = await draftStorage.getDraft(draft.key, session);
        if (busy(draft)) { draft.needsSync = true; return; }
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
          inFlight: 0, queued: null, saveFailed: false, saves: [], staged: null, sending: [],
        };
        draft.baseline = storedDraft(draft);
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
    const reloadStored = (key) => {
      const draft = drafts.get(key);
      if (draft) draft.loading = reload(draft);
    };
    (stagingComposers ||= []).push({ reload: reloadStored, stage: () => { for (const draft of drafts.values()) stage(draft); } });
    (0, shared.onDraftChange)(({ key, indexOnly }) => {
      if (indexOnly) return;
      if (key == null) {
        for (const draft of drafts.values()) {
          stage(draft); // for the same account; refused once another one has signed in
          letGo(draft);
          draft.revoked = true;
          cancelDeferredSave(draft);
          apply(draft, draftStorage.emptyDraft(), false);
        }
        drafts.clear();
        active = null;
        return;
      }
      reloadStored(key);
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
    form._revealQuote = (id) => {
      if (form.id === "super-composer" && typeof shared.focusRead !== "undefined") shared.focusRead?.exit?.({ reason: "quote", focus: false });
      return quoteBox.reveal(id);
    };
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
    input.addEventListener("input", (e) => {
      if (e.isComposing === false) endComposing();
      if (!form._isOptLinked?.()) {
        const draft = selectDraft();
        draft.text = input.value;
        scheduleSave(draft);
      }
      (0, shared.grow)(input);
    });
    input.addEventListener("compositionstart", () => { composing = true; });
    input.addEventListener("compositionend", () => {
      endComposing();
      if (active && !hasDeferredSave(active)) syncLater(active); // else the save does it
    });
    input.addEventListener("blur", () => flushDeferred(active));
    // A staged draft keeps its timer: a page that lives on saves it as usual.
    const leave = () => { for (const draft of drafts.values()) if (!stage(draft)) flushDeferred(draft); };
    document.addEventListener("visibilitychange", () => { if (document.hidden) leave(); });
    globalThis.addEventListener?.("pagehide", leave);
    const hint = () => { input.enterKeyHint = shared.touchMQ.matches ? "enter" : "send"; };
    hint(); shared.touchMQ.addEventListener("change", hint);
    input.addEventListener("keydown", (e) => {
      if ((0, shared.isSendKey)(e)) { e.preventDefault(); form.requestSubmit(); }
    });
    const release = (owner, held) => { owner.sending = owner.sending.filter((d) => d !== held); };
    // Show the message at once, then wait for earlier sends to this destination
    // and for these files. Only the same draft can take a failed message back.
    const restoreDraft = async (owner, text, files, quotes, pastes, held) => {
      // Writing into the box would break off the word being composed. Until then the message is stored as unsent.
      if (composing && owner === active) {
        if (!held) {
          held = { text, reply: null, files, quotes, pastes };
          owner.sending = [...owner.sending, held];
          save(owner);
        }
        await new Promise((resolve) => onComposed.push(resolve));
      }
      release(owner, held);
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
        setInput(owner.text);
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
    const queue = (owner, text, files, restore, quotes = [], pastes = [], includeReply = true, held = null) => {
      for (const f of files) inflightFiles.add(f);
      const hasPastes = pastes.length > 0;
      const bodyText = globalThis.duomuPasteCards ? globalThis.duomuPasteCards.format(pastes, text) : text;
      const message = shared.fileQuotes.format(quotes, bodyText, { preserveExtra: hasPastes });
      const ready = owner.last.then(() => withFiles(fileBox, files, message, owner, hasPastes));
      const shown = withLocalFiles(message, files, hasPastes);
      const deliver = async () => {
        // The last arg is the raw textarea text: envelopes (quotes, paste
        // cards, local attachment paths) must not enter prompt history.
        const sent = send(shown.text, ready, owner, files.length > 0, hasPastes, text, includeReply, restore);
        save(owner);
        return sent;
      };
      owner.pending++;
      owner.last = Promise.all([ready, deliver()]).then(async ([, sent]) => {
        // A reload cuts the request off, which looks the same: let the page go first, with the draft.
        if (held && sent?.receipt?.state === "unknown") await (0, shared.sleep)(SEND_CUT_OFF_WAIT);
        if (restore && hasPastes && sent?.receipt?.state === "failed") {
          restoreDraft(owner, text, files, quotes, pastes, held).catch((err) => console.warn("restoring unsent draft:", err));
          return;
        }
        release(owner, held);
        if (held) save(owner);
        if (files.length) files.forEach(fileBox.release);
      }, (err) => {
        if (err.kept) { // its bubble has it
          release(owner, held);
          if (held) save(owner);
          if (files.length) files.forEach(fileBox.release);
        } else if (restore) restoreDraft(owner, text, files, quotes, pastes, held).catch((restoreErr) => console.warn("restoring unsent draft:", restoreErr));
        (0, shared.toast)(err.message, "attn", err.toastOpts);
      }).finally(() => {
        for (const f of files) inflightFiles.delete(f);
        owner.pending--;
        syncLater(owner);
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
      cancelDeferredSave(owner);
      // Cards and attachments take time to go out: they stay stored until then.
      const held = pastes.length || files.length ? { ...snapshotDraft(owner), text } : null;
      if (held) owner.sending = [...owner.sending, held];
      unstage(owner);
      owner.submits++;
      owner.text = owner.restored = "";
      setInput("");
      owner.files = [];
      owner.quotes = [];
      owner.pastes = [];
      pasteBox?.resetExpanded?.();
      save(owner);
      (0, shared.grow)(input);
      fileBox?.draw();
      quoteBox.draw(owner);
      pasteBox?.draw(owner);
      if (quotes.length) (0, shared.drawFeedback)();
      return queue(owner, text, files, true, quotes, pastes, true, held);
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
          if (err?.code === "codex_resume_picker" || err?.message?.includes("codex_resume_picker")) {
            throw new Error(globalThis.DuomuI18n?.t("pane.codexResumePicker") ?? "Codex 正在会话恢复列表，请先在终端里选择要恢复的会话");
          }
          if (err?.code === "codex_panel_open" || err?.message?.includes("codex_panel_open")) {
            const raw = (err.message || "").replace(/^codex_panel_open:\s*/, "").trim();
            const fallback = globalThis.DuomuI18n?.t("pane.codexPanelOpen") ?? "Codex 终端当前被面板挡住且未能自动关闭，请先在终端关闭后再发";
            throw new Error(raw.startsWith("Codex ") ? (globalThis.DuomuI18n?.localizeServerText?.(raw) ?? raw) : fallback);
          }
          if (err?.code === "codex_draft_present" || err?.message?.includes("codex_draft_present")) {
            throw new Error(globalThis.DuomuI18n?.t("pane.codexDraftPresent") ?? "Codex 终端输入框里已有未发送的草稿，已保留草稿未发送，请先在终端处理");
          }
          if (err?.code === "codex_panel_manual" || err?.message?.includes("codex_panel_manual")) {
            const raw = err.message.replace(/^codex_panel_manual:\s*/, "");
            throw new Error(globalThis.DuomuI18n?.localizeServerText?.(raw) ?? raw);
          }
          throw new Error(err.message.includes("blocked")
            ? (globalThis.DuomuI18n?.t("pane.agentBlocked") ?? "agent 正在等你确认，先处理上面的确认卡片")
            : (globalThis.DuomuI18n?.localizeServerText?.(err.message) ?? err.message));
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
