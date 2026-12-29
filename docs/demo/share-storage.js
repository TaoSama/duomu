// Shared by the page and the service worker. Files stay on this device
// until the user chooses a conversation and confirms.
(() => {
  "use strict";

  const MAX_MB = 25; // maxUpload in internal/duomu/upload.go
  const MAX_BYTES = MAX_MB * 1024 * 1024;
  const LIFETIME = 30 * 60 * 1000;
  const DRAFT_AGE = 14 * 24 * 60 * 60 * 1000;
  const ORPHAN_GRACE = 24 * 60 * 60 * 1000;
  const DRAFT_COUNT = 50, DRAFT_BYTES = 250 * 1024 * 1024;
  let opening;

  function open() {
    if (opening) return opening;
    const attempt = new Promise((resolve, reject) => {
      const request = indexedDB.open("collie-compose", 3);
      request.onupgradeneeded = (event) => {
        const db = request.result;
        if (event.oldVersion === 0) {
          db.createObjectStore("shares").createIndex("expires", "expires");
          db.createObjectStore("draftFiles");
        }
        db.createObjectStore("draftParts");
        if (event.oldVersion >= 2) return;
        const index = db.createObjectStore("draftIndex");
        db.createObjectStore("composeSession");
        // Remove this migration after the first release with persisted drafts.
        // It preserves drafts from builds that used the first share schema.
        if (event.oldVersion === 1) {
          const drafts = request.transaction.objectStore("draftFiles");
          onResult(drafts.openCursor(), function migrate(cursor) {
            if (!cursor) return;
            if (!cursor.value.at) {
              const key = draftKey(...JSON.parse(cursor.key));
              const record = { ...emptyDraft(), ...cursor.value, key, at: Date.now() };
              record.files = record.files.map((file) => ({ ...file, id: newID(), stamp: newID() }));
              if (key !== cursor.key) cursor.delete();
              drafts.put(record, key);
              index.put(draftMeta(record), key);
            }
            cursor.continue();
          });
        }
      };
      request.onsuccess = () => {
        const db = request.result;
        const reset = () => { if (opening === attempt) opening = null; };
        db.onclose = reset;
        db.onversionchange = () => { reset(); db.close(); };
        resolve(db);
      };
      request.onerror = () => reject(request.error);
    }).catch((err) => { if (opening === attempt) opening = null; throw err; });
    return opening = attempt;
  }

  async function transaction(names, mode, run) {
    const used = open();
    let db = await used, tx;
    try {
      tx = db.transaction(names, mode);
    } catch (err) {
      if (err.name !== "InvalidStateError") throw err;
      db.close();
      if (opening === used) opening = null;
      db = await open();
      tx = db.transaction(names, mode);
    }
    return new Promise((resolve, reject) => {
      let result;
      tx.oncomplete = () => resolve(result);
      tx.onabort = () => reject(tx.error || new Error(globalThis.DuomuI18n?.t("share.storageAborted") ?? "本机存储操作中断"));
      run((name) => tx.objectStore(name), (value) => { result = value; });
    });
  }

  const onResult = (request, callback) => { request.onsuccess = () => callback(request.result); };
  const single = (name, mode, run) => transaction(name, mode, (store, finish) => {
    const request = run(store(name));
    if (request) onResult(request, finish);
  });
  const epoch = () => single("composeSession", "readonly", (s) => s.get("epoch")).then((value) => value || 0);
  // What is stored belongs to one session: a page holding another one, from
  // before it was cleared for somebody else, neither reads nor writes it.
  const inSession = (stores, session, run, mode = "readwrite") =>
    transaction([...stores, "composeSession"], mode, (store, finish) => {
      onResult(store("composeSession").get("epoch"), (value) => {
        if ((value || 0) === session) run(store, finish);
      });
    });

  const prune = () => single("shares", "readwrite", (store) => {
    const request = store.index("expires").openCursor(IDBKeyRange.upperBound(Date.now()));
    request.onsuccess = () => {
      const cursor = request.result;
      if (cursor) { cursor.delete(); cursor.continue(); }
    };
  });
  const putShare = (id, record, session) => inSession(["shares"], session, (store, finish) => {
    onResult(store("shares").put(record, id), () => finish(true));
  });
  const updateShare = (id, record) => single("shares", "readwrite", (s) => {
    const request = s.getKey(id);
    request.onsuccess = () => { if (request.result && record.expires > Date.now()) s.put(record, id); };
  });
  const deleteShare = (id) => single("shares", "readwrite", (s) => s.delete(id));
  // Without a session: for the sign-in form, which only says a share is waiting.
  async function getShare(id, consume = false, session) {
    const mode = consume ? "readwrite" : "readonly";
    const read = (store, finish) => {
      const s = store("shares");
      onResult(s.get(id), (item) => {
        if (consume && item) s.delete(id);
        finish(item);
      });
    };
    const record = await (session === undefined ? transaction("shares", mode, read) : inSession(["shares"], session, read, mode));
    return record?.expires > Date.now() ? record : null;
  }

  function shareItems(form) {
    const items = [];
    for (const file of form.getAll("files")) {
      if (typeof file === "string" || !file.name) continue;
      const kind = file.type.startsWith("image/") ? "image" : file.type === "application/pdf" || /\.pdf$/i.test(file.name) ? "pdf" : "file";
      const big = file.size > MAX_BYTES;
      items.push({ kind, name: file.name, size: file.size, big, ...(big ? {} : { file }) });
    }
    const value = (k) => {
      const v = form.get(k);
      return typeof v === "string" ? v.trim() : "";
    };
    const title = value("title"), text = value("text"), url = value("url");
    // Some Android apps put the link in EXTRA_TEXT, including Chrome.
    const isLink = (s) => /^https?:\/\/[^\s]+$/i.test(s);
    if (text) items.push({ kind: isLink(text) ? "link" : "text", text });
    if (url && url !== text) items.push({ kind: "link", text: url });
    if (!text && !url && !items.length && title) items.push({ kind: "text", text: title });
    return items;
  }

  function untangleMachine(machine) {
    const at = machine.lastIndexOf("!");
    if (at < 0) return machine;
    const suffix = machine.slice(at);
    while (machine.endsWith(suffix + suffix)) machine = machine.slice(0, -suffix.length);
    return machine;
  }
  const draftKey = (composer, scope, machine) => JSON.stringify([composer, scope, untangleMachine(machine)]);
  const newID = () => Array.from(crypto.getRandomValues(new Uint32Array(4)), (n) => n.toString(36)).join("-");
  const emptyDraft = () => ({ text: "", reply: null, files: [], quotes: [], pastes: [] });
  const hasDraft = (record) => !!(record.text || record.reply || record.files.length || record.quotes?.length || record.pastes?.length);
  const sameQuote = (a, b) => JSON.stringify(a) === JSON.stringify(b);
  const draftQuotesDiffer = (before, after) => before.length !== after.length ||
    after.some((quote, i) => !sameQuote(before[i], quote));
  const samePaste = (a, b) => a?.id === b?.id && a?.text === b?.text;
  const draftPastesDiffer = (before = [], after = []) => before.length !== after.length ||
    after.some((paste, i) => !samePaste(before[i], paste));
  const draftMeta = (record) => {
    const bytes = record.text.length * 2 + (record.reply?.text?.length || 0) * 2
      + (record.quotes?.length ? JSON.stringify(record.quotes).length * 2 : 0)
      + (record.pastes?.length ? JSON.stringify(record.pastes).length * 2 : 0)
      + record.files.reduce((n, f) => n + f.file.size + (f.orig?.file.size || 0), 0);
    return { key: record.key, at: record.at, text: !!(record.text.trim() || record.pastes?.some((p) => p.text?.trim())), bytes };
  };
  const readIndex = (session, run) => inSession(["draftIndex"], session, (store, finish) => onResult(run(store("draftIndex")), finish), "readonly");
  const draftIndex = (session) => readIndex(session, (s) => s.getAll()).then((entries) => entries || []);
  const getDraftMeta = (key, session) => readIndex(session, (s) => s.get(key));
  const PART_FIELDS = ["files", "pastes"];
  const DRAFT_CONTENT_STORES = ["draftFiles", "draftParts"];
  const DRAFT_STORES = [...DRAFT_CONTENT_STORES, "draftIndex"];
  const partKey = (key, field) => [key, field];
  const draftFilesDiffer = (before, after) => before.length !== after.length ||
    after.some((f, i) => f.id !== before[i]?.id || f.stamp !== before[i]?.stamp);
  const partDiffers = { files: draftFilesDiffer, pastes: draftPastesDiffer };

  function readDraft(store, key, done) {
    onResult(store("draftFiles").get(key), (record) => {
      if (!record?.parts?.length) { done(record); return; }
      let pending = record.parts.length;
      const parts = store("draftParts");
      for (const field of record.parts) {
        onResult(parts.get(partKey(key, field)), (value) => {
          record[field] = value;
          if (--pending === 0) done(record);
        });
      }
    });
  }
  const getDraft = (key, session) => inSession(DRAFT_CONTENT_STORES, session, (store, finish) => readDraft(store, key, finish), "readonly");
  // A failed or partial session list can omit an active conversation.
  // Track absence within this page's observations and reset on reappearance.
  function orphanDeadline(missingSince, key, missing, now) {
    if (!missing) { missingSince.delete(key); return 0; }
    const since = missingSince.get(key) ?? now;
    missingSince.set(key, since);
    return since + ORPHAN_GRACE;
  }
  function expiredDrafts(index, canRemove, now = Date.now()) {
    let bytes = index.reduce((total, draft) => total + draft.bytes, 0), count = index.length;
    return index.filter((draft) => canRemove(draft.key)).sort((a, b) => a.at - b.at).filter((draft) => {
      if (draft.at >= now - DRAFT_AGE && count <= DRAFT_COUNT && bytes <= DRAFT_BYTES) return false;
      count--;
      bytes -= draft.bytes;
      return true;
    });
  }
  const pruneDrafts = (canRemove, session) => inSession(DRAFT_STORES, session, (store, finish) => {
    onResult(store("draftIndex").getAll(), (index) => {
      const removed = expiredDrafts(index, canRemove);
      for (const { key } of removed) {
        store("draftIndex").delete(key);
        store("draftFiles").delete(key);
        for (const field of PART_FIELDS) store("draftParts").delete(partKey(key, field));
      }
      finish(removed.map(({ key }) => key));
    });
  }).then((removed) => removed || []);

  // Apply the local text edit to the latest committed draft. Disjoint edits
  // (including two appends) survive. On an overlapping replacement keep the
  // other tab's text and retain this tab's insertion.
  function mergeText(before, after, current) {
    if (before === current) return after;
    if (after === current) return current;
    let start = 0, end = 0;
    while (start < before.length && start < after.length && before[start] === after[start]) start++;
    while (end < before.length - start && end < after.length - start &&
           before[before.length - end - 1] === after[after.length - end - 1]) end++;
    const removed = before.slice(start, before.length - end);
    const inserted = after.slice(start, after.length - end);
    if (current.startsWith(before)) {
      const at = start === before.length && inserted.startsWith("\n\n") ? current.length : start;
      return current.slice(0, at) + inserted + current.slice(at + removed.length);
    }
    if (removed && current.startsWith(removed, start)) return current.slice(0, start) + inserted + current.slice(start + removed.length);
    return inserted ? [current, inserted.trimStart()].filter(Boolean).join("\n\n") : current;
  }

  function patchDraft(current, before, next, filesChanged) {
    const files = new Map(current.files.map((f) => [f.id, f]));
    if (filesChanged) {
      const was = new Map(before.files.map((f) => [f.id, f]));
      for (const f of next.files) {
        const old = was.get(f.id);
        const latest = files.get(f.id);
        if (!old || (latest && old.stamp !== f.stamp && latest.stamp === old.stamp)) files.set(f.id, f);
        was.delete(f.id);
      }
      for (const id of was.keys()) files.delete(id);
    }
    const quotes = new Map((current.quotes || []).map((q) => [q.id, q]));
    const previousQuotes = new Map((before.quotes || []).map((q) => [q.id, q]));
    for (const quote of next.quotes || []) {
      const old = previousQuotes.get(quote.id), latest = quotes.get(quote.id);
      if (!old) quotes.set(quote.id, quote);
      else if (latest && !sameQuote(old, quote)) {
        const changed = Object.entries(quote).filter(([key, value]) => old[key] !== value);
        quotes.set(quote.id, { ...latest, ...Object.fromEntries(changed) });
      }
      previousQuotes.delete(quote.id);
    }
    for (const id of previousQuotes.keys()) quotes.delete(id);
    const pastes = new Map((current.pastes || []).map((p) => [p.id, p]));
    const previousPastes = new Map((before.pastes || []).map((p) => [p.id, p]));
    for (const paste of next.pastes || []) {
      const old = previousPastes.get(paste.id), latest = pastes.get(paste.id);
      if (!old) pastes.set(paste.id, paste);
      else if (latest && !samePaste(old, paste)) {
        pastes.set(paste.id, { ...latest, text: paste.text });
      }
      previousPastes.delete(paste.id);
    }
    for (const id of previousPastes.keys()) pastes.delete(id);
    return {
      text: before.text === next.text ? current.text : mergeText(before.text, next.text, current.text),
      reply: before.reply === next.reply ? current.reply : next.reply,
      files: [...files.values()],
      quotes: [...quotes.values()],
      pastes: [...pastes.values()],
    };
  }
  function writeDraft(key, session, before, next, filesChanged, legacy = false) {
    return inSession(DRAFT_STORES, session, (store, finish) => {
      const drafts = store("draftFiles"), index = store("draftIndex"), parts = store("draftParts");
      readDraft(store, key, (previous) => {
        const current = previous || emptyDraft();
        const draft = legacy && current.text ? current : patchDraft(current, before, next, filesChanged);
        const has = hasDraft(draft);
        const { files, pastes = [], ...body } = draft;
        const payload = { files, pastes };
        const storedParts = PART_FIELDS.filter((field) => payload[field].length);
        for (const field of PART_FIELDS) {
          const present = current.parts?.includes(field);
          if (payload[field].length) {
            if (!present || partDiffers[field](current[field], payload[field])) parts.put(payload[field], partKey(key, field));
          } else if (present) parts.delete(partKey(key, field));
        }
        const at = Date.now();
        const meta = has ? draftMeta({ ...draft, key, at }) : null;
        if (has) {
          drafts.put({ ...body, key, at, files: [], pastes: [], parts: storedParts }, key);
          index.put(meta, key);
        } else {
          drafts.delete(key);
          index.delete(key);
        }
        finish({ ...body, files, pastes, meta });
      });
    });
  }
  // "owner" is the account all this belongs to, NOBODY once it was cleared, and
  // UNKNOWN when the hub did not say. It changes only together with the clearing:
  // one that was cut short leaves the old owner, whom nobody else matches.
  // It is missing only in a database no build with owners has opened yet.
  // SHARES_CLEARED: signing out keeps the drafts for their owner, but not the
  // shares. One received since waits for whoever signs in next.
  const NOBODY = "", UNKNOWN = null, SHARES_CLEARED = "sharesCleared";
  function clearFor(store, names, owner, epoch) {
    const session = store("composeSession");
    for (const name of names) store(name).clear();
    session.put(epoch, "epoch");
    session.put(owner, "owner");
    session.delete(SHARES_CLEARED);
  }
  const ALL_STORES = ["shares", ...DRAFT_STORES, "composeSession"];
  const clear = () => transaction(ALL_STORES, "readwrite", (store) => {
    onResult(store("composeSession").get("epoch"), (value) => clearFor(store, ["shares", ...DRAFT_STORES], NOBODY, (value || 0) + 1));
  });
  const signOut = () => transaction(["shares", "composeSession"], "readwrite", (store) => {
    store("shares").clear();
    store("composeSession").put(true, SHARES_CLEARED);
  });
  // Opens the drafts for an account and returns the session to use them with.
  // Drafts that are not known to be its own are cleared first; if that fails so
  // does this. It writes nothing for the owner, so a full disk keeps the drafts.
  // adopt: this account may take over, once, what has never had an owner.
  const claim = (account, adopt = false) => transaction(ALL_STORES, "readwrite", (store, finish) => {
    const session = store("composeSession");
    onResult(session.get("epoch"), (value) => {
      const epoch = value || 0;
      onResult(session.get("owner"), (owner) => onResult(session.get(SHARES_CLEARED), (sharesCleared) => {
        const adopted = account && adopt && owner === undefined;
        if (adopted) session.put(account, "owner");
        if (adopted || account && owner === account) {
          if (sharesCleared) session.delete(SHARES_CLEARED);
          finish(epoch);
          return;
        }
        clearFor(store, owner === NOBODY || sharesCleared ? DRAFT_STORES : ["shares", ...DRAFT_STORES], account || UNKNOWN, epoch + 1);
        finish(epoch + 1);
      }));
    });
  });

  globalThis.duomuShareStorage = {
    MAX_MB, LIFETIME, shareItems, prune, putShare, getShare, updateShare, deleteShare, epoch, clear, signOut, claim,
    draftKey, untangleMachine, newID, emptyDraft, hasDraft, draftFilesDiffer, draftQuotesDiffer, draftPastesDiffer, draftIndex, draftMeta, getDraftMeta, getDraft, writeDraft, pruneDrafts, expiredDrafts, orphanDeadline, mergeText, patchDraft,
  };
})();
