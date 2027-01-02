// Inline quick-capture for the Today page ("就地长高" / inline grow).
// Reuses the live main-chat message pipeline (sendSuper / submitSuperSay /
// pendingSays / entries / uploads / reply-opts / draftStorage).
(() => {
  const tx = (k, zh, vars) => globalThis.DuomuI18n?.t(k, vars, zh) ?? (vars ? String(zh).replace(/\{(\w+)\}/g, (_, n) => vars[n] ?? "") : zh);
  // Uses `draft-` prefix (matches app-account.js isKept without colliding with legacy `duomu.draft.` migration).
  const DRAFT_KEY = "duomu.draft-wb-capture";
  const TURN_KEY = "duomu.wbTodayCaptureTurn";
  const CLAMP_THRESHOLD_PX = 118; // ~5 lines at 14px * 1.6 line-height
  const IME_POST_GUARD_MS = 40;
  const REPLY_REDRAW_RETRY_MS = 100;
  const DRAFT_RESTORE_WAIT_MS = 5000; // same bound as the main composer's submit
  const REREAD_PAUSE_MS = 500; // also keeps a double click from counting as the second press
  const UPLOAD_TRUST_MS = 12 * 3600 * 1000; // older uploads may be gone from the hub

  function splitAttachmentText(raw) {
    const text = String(raw || "");
    const marker = "\n\n附件：\n";
    const idx = text.lastIndexOf(marker);
    if (idx >= 0) {
      const paths = text.slice(idx + marker.length).split("\n").map((s) => s.trim()).filter(Boolean);
      return { body: text.slice(0, idx), paths };
    }
    if (text.startsWith("附件：\n")) {
      const paths = text.slice("附件：\n".length).split("\n").map((s) => s.trim()).filter(Boolean);
      return { body: "", paths };
    }
    return { body: text, paths: [] };
  }

  function fileNameFromPath(p) {
    return String(p || "").split("/").pop().replace(/^[0-9a-f]{6}-/, "") || "file";
  }

  const captureTimeFmt = new Map();
  let captureTimeTz = "";
  function fmtTime(iso, tz) {
    if (!iso) return "";
    const d = new Date(iso);
    if (!Number.isFinite(d.getTime())) return "";
    try {
      const curTz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
      if (curTz !== captureTimeTz) { captureTimeFmt.clear(); captureTimeTz = curTz; }
      const locale = globalThis.DuomuI18n?.locale?.() || "zh-CN";
      let fmt = captureTimeFmt.get(locale);
      if (!fmt) {
        fmt = new Intl.DateTimeFormat(locale, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
        captureTimeFmt.set(locale, fmt);
      }
      return fmt.format(d);
    } catch {
      return `${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
    }
  }

  function fmtSize(bytes) {
    const n = Number(bytes) || 0;
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${Math.round(n / 1024)} KB`;
    return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  }

  // Find the user message for our active inline capture across confirmed entries
  // and optimistic/failed pendingSays (matched by entryId or client_id).
  function resolveRootEntry(turn, entries, pendingSays) {
    if (!turn) return null;
    const list = Array.isArray(entries) ? entries : [];
    const pending = Array.isArray(pendingSays) ? pendingSays : [];
    const isConfirmed = (e) => e && !e.removed && !e.pending && e.receipt?.state !== "failed" && e.receipt?.state !== "unknown";
    if (turn.entryId) {
      const confirmed = list.find((e) => isConfirmed(e) && e.id === turn.entryId);
      if (confirmed) return { entry: confirmed, pending: null };
    }
    if (turn.clientId) {
      const confirmed = list.find((e) => isConfirmed(e) && e.id && e.client_id === turn.clientId);
      if (confirmed) return { entry: confirmed, pending: null };
      const p = pending.find((e) => e && e.client_id === turn.clientId);
      if (p) return { entry: p, pending: p };
    }
    if (turn.entryId) {
      const p = pending.find((e) => e && e.id === turn.entryId);
      if (p) return { entry: p, pending: p };
    }
    return null;
  }

  // Strictly match replies belonging to our sent user message (and follow-up
  // option picks chained to those replies). Checks explicit `re.entry` first,
  // then falls back to backend-attributed `turn_reply_to` (only when `re` is absent).
  // Never pulls in unrelated concurrent replies or proactive/timer broadcasts.
  // Also reports `hasNewerUnattributedReply` so legacy hubs / old data stop spinning.
  function matchExchangeReplies(entries, rootId, pendingSays, optSettledLocal) {
    const replies = [];
    const settledMap = new Map(); // replyId -> { choice, entry }
    let hasNewerUnattributedReply = false;
    if (!rootId) return { replies, settledMap, hasNewerUnattributedReply };

    const list = Array.isArray(entries) ? entries : [];
    const pending = Array.isArray(pendingSays) ? pendingSays : [];
    const chain = new Set([rootId]);
    const userAnswersByTarget = new Map();

    const recordUserAnswer = (item) => {
      const targetId = item?.re?.entry;
      if (!targetId || item.role !== "user" || item.removed || item.receipt?.state === "failed") return;
      let arr = userAnswersByTarget.get(targetId);
      if (!arr) userAnswersByTarget.set(targetId, arr = []);
      arr.push(item);
    };

    let sawRoot = false;
    for (let i = 0; i < list.length; i++) {
      const e = list[i];
      if (!e || e.removed) continue;
      if (e.id === rootId) sawRoot = true;
      recordUserAnswer(e);
      if (e.role === "collie") {
        const reEntry = e.re?.entry || "";
        const attributedTarget = e.re ? reEntry : (e.turn_reply_to || "");
        if (attributedTarget && chain.has(attributedTarget)) {
          replies.push(e);
          if (e.id) chain.add(e.id);
        } else if (sawRoot && !e.re && !e.turn_reply_to && !e.inbox_reminder) {
          hasNewerUnattributedReply = true;
        }
      } else if (e.role === "user" && e.re?.entry && chain.has(e.re.entry)) {
        if (e.id) chain.add(e.id);
      }
    }

    for (let i = 0; i < pending.length; i++) {
      const p = pending[i];
      if (!p || p.removed || p.role !== "user" || p.receipt?.state === "failed") continue;
      if (!p.pending && p.receipt?.state !== "unknown") continue;
      recordUserAnswer(p);
    }

    for (const r of replies) {
      if (!r.id) continue;
      const opts = Array.isArray(r.options) ? r.options.map((o) => String(o || "").trim()).filter(Boolean) : [];
      if (!opts.length && !r.check) continue;
      const localSettled = optSettledLocal?.get?.(r.id);
      if (localSettled) {
        settledMap.set(r.id, { choice: localSettled.choice || localSettled.text || "", entry: null });
        continue;
      }
      if (r.auto_pick?.state === "picked" && r.auto_pick.choice) {
        settledMap.set(r.id, { choice: r.auto_pick.choice, entry: null });
        continue;
      }
      const answers = userAnswersByTarget.get(r.id) || [];
      for (const ans of answers) {
        const clean = String(ans.text || "").trim();
        if (ans.answer || !opts.length || opts.includes(clean)) {
          settledMap.set(r.id, { choice: clean, entry: ans });
          break;
        }
      }
    }

    return { replies, settledMap, hasNewerUnattributedReply };
  }

  function isSettledOption(replyEntry, settledMap, pendingSet) {
    if (!replyEntry?.id) return false;
    if (settledMap.has(replyEntry.id)) return true;
    const opts = Array.isArray(replyEntry.options) ? replyEntry.options.filter((o) => typeof o === "string" && o.trim()) : [];
    if (!opts.length && !replyEntry.check) return false;
    // If the hub pending list is populated and no longer includes this entry, treat as settled.
    if (pendingSet && !pendingSet.has(replyEntry.id)) {
      if (replyEntry.auto_pick?.state === "picked") return true;
    }
    return false;
  }

  function readStorage(storage, key) {
    try {
      const raw = storage?.getItem?.(key);
      return raw ? JSON.parse(raw) : null;
    } catch { return null; }
  }

  function writeStorage(storage, key, value) {
    try {
      if (value == null) storage?.removeItem?.(key);
      else storage?.setItem?.(key, JSON.stringify(value));
      return true;
    } catch (err) {
      console.warn("keeping the capture draft:", err);
      return false;
    }
  }

  const joinText = (head, tail) => (head && tail.trim() ? `${head}\n${tail}` : head || tail);
  const attachmentText = (text, paths) => (paths.length ? `${text ? `${text}\n\n` : ""}附件：\n${paths.join("\n")}` : text);
  const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const newClientId = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");

  function mount(deps) {
    const {
      esc, ico, toast,
      sendSuper, submitSuperSay, pendingSays, chatEntries,
      createFileBox, withFiles, getUploadTarget,
      optBusy, optSettledLocal, markJustSettled,
      cancelAutoPickOnDraft, dismissPending, renderMarkdown,
      draftStorage: draftStorageDirect, getDraftStorage, getDraftSession,
      onUpdate, onCompositionEnd, sendTapActive,
    } = deps;

    const getStorage = () => (typeof getDraftStorage === "function" ? getDraftStorage() : draftStorageDirect) || globalThis.duomuShareStorage || null;
    const saved = readStorage(globalThis.sessionStorage, TURN_KEY);
    const getIdbKey = () => getStorage()?.draftKey?.("wb-today-capture", "", "") || "";
    let fileSeq = 0;
    const makeId = () => {
      const st = getStorage();
      return typeof st?.newID === "function" ? st.newID() : `f${++fileSeq}`;
    };

    // Unsent content is always in one place that survives a reload: the draft
    // (text in localStorage, files in IndexedDB) until the message is ready to
    // go out, then the turn or the outbox with its client_id (sessionStorage).
    let draft = "";
    const fileDraft = { machine: "", hub: null, files: [] };
    let held = null; // { text, files } taken by Send, still part of the stored draft
    let epoch = 0; // changes when the account is signed out
    let hydrated = false, filesLoaded = false;
    let filesUnread = false; // the draft has attachments that are not read yet, and Send has not said so
    let textBaseline = "", filesBaseline = [], filesRev = "";
    let filesQueue = Promise.resolve();
    let needsSync = false;
    const turns = new Map(); // client_id -> message sent from here
    const sentFiles = new Set(); // already in a message, whatever the stored draft still says
    const customDrafts = new Map(Object.entries(saved?.custom || {})); // reply id -> { text, turn }: own answer being written

    let fileBox = null;
    // Attachments go where Duomu itself runs, as in the main chat.
    function syncUploadTarget() {
      const router = latestState?.router;
      if (router && typeof router.machine === "string") {
        fileDraft.machine = router.machine === "local" ? "" : router.machine;
        fileDraft.hub = null;
        return;
      }
      const t = typeof getUploadTarget === "function" ? getUploadTarget() : null;
      if (!t) return;
      fileDraft.machine = t.machine || "";
      fileDraft.hub = t.hub || null;
    }
    function ensureFileBox() {
      if (fileBox) return fileBox;
      if (typeof createFileBox === "function") {
        fileBox = createFileBox(
          () => { syncUploadTarget(); return fileDraft; },
          () => renderFilesList(),
          () => persistDraft(),
        );
      }
      return fileBox;
    }
    let mode = "idle";
    let activeTurn = null;

    let expandedReplies = new Set(); // reply ids manually expanded via "展开全文"
    let writingOptEntryId = "";
    let submitting = false;
    let composing = false;
    let onComposed = [];
    let deferredReplyRender = false;
    let lastCompEnd = 0;
    let lastReplySig = "";
    let lastShellMode = "";
    let lastLang = "";
    let savedFocus = null;
    let savedBodyScrollTop = 0;
    let latestState = null;
    let latestTz = "";

    let root = null;
    let fileInput = null;
    let vpResizeBound = false;

    const hasContent = () => Boolean(draft.trim() || fileDraft.files.length);
    const busy = () => submitting || composing || !!held;
    const storedText = () => (held ? joinText(held.text, draft) : draft);
    const storedFiles = () => [...(held?.files || []), ...fileDraft.files];
    const readDraftRecord = () => readStorage(globalThis.localStorage, DRAFT_KEY) || {};
    const writeDraftRecord = (text, rev) => writeStorage(globalThis.localStorage, DRAFT_KEY, text || rev ? { text, rev } : null);

    // Other tabs edit the same draft: apply this tab's edit to what is stored now.
    function saveText() {
      const record = readDraftRecord(), current = record.text || "", next = storedText();
      const merge = getStorage()?.mergeText;
      const merged = merge ? merge(textBaseline, next, current) : next;
      if (merged !== current && !writeDraftRecord(merged, record.rev || "")) return;
      textBaseline = next;
      if (merged !== next) needsSync = true;
      syncLater();
    }

    const fileRecord = (f) => ({
      id: String(f.id), stamp: String(f.stamp || f.id), name: f.name, size: Number(f.size) || 0,
      path: f.path || "", uploadedAt: Number(f.uploadedAt) || 0, err: f.err || "", machine: f.machine || "",
      file: f.file || new Blob([]), ...(f.file ? {} : { noFile: true }),
    });

    // Reads and writes of the stored files, one after another.
    function queueFiles(job) {
      const st = getStorage(), key = getIdbKey(), era = epoch;
      if (!st?.writeDraft || !key || typeof getDraftSession !== "function") {
        filesLoaded = true;
        return filesQueue;
      }
      filesQueue = filesQueue.then(async () => {
        const session = await getDraftSession();
        if (session == null || era !== epoch) return;
        await job(st, key, session, () => era !== epoch);
      }).catch((err) => console.warn("keeping the capture attachments:", err));
      return filesQueue;
    }

    function saveFiles() {
      return queueFiles(async (st, key, session, over) => {
        const next = storedFiles().map(fileRecord);
        if (!st.draftFilesDiffer(filesBaseline, next)) return;
        const empty = st.emptyDraft();
        const record = await st.writeDraft(key, session, { ...empty, files: filesBaseline }, { ...empty, files: next }, true);
        if (!record || over()) return;
        filesBaseline = next;
        filesRev = record.files.length ? makeId() : "";
        writeDraftRecord(readDraftRecord().text || "", filesRev);
        if (st.draftFilesDiffer(record.files, next)) {
          filesRev = null; // another tab's files are in there too
          needsSync = true;
          syncLater();
        }
      });
    }

    function persistDraft() {
      saveText();
      saveFiles();
    }

    // first: this page has just opened, so uploads that were cut off go on.
    function loadFiles(first = false) {
      filesUnread = !!readDraftRecord().rev;
      return queueFiles(async (st, key, session, over) => {
        const record = await st.getDraft(key, session);
        if (over()) return;
        filesUnread = false;
        if (held) { filesRev = null; needsSync = true; return; }
        const stored = record?.files || [];
        const here = new Set(fileDraft.files.map((f) => f.id));
        const known = new Set(filesBaseline.map((f) => f.id));
        const kept = stored.filter((f) => !sentFiles.has(f.id) && (here.has(f.id) || !known.has(f.id)));
        const ids = new Set(kept.map((f) => f.id));
        const added = fileDraft.files.filter((f) => !ids.has(f.id) && !known.has(f.id));
        const fb = ensureFileBox();
        if (!fb) return;
        syncUploadTarget();
        fb.restore(fileDraft, [...kept, ...added], false);
        for (const f of fileDraft.files) {
          const was = kept.find((x) => x.id === f.id);
          if (was && !here.has(f.id)) f.machine = was.machine || "";
          if (f.noFile) f.file = null;
        }
        filesBaseline = stored;
        if (kept.length !== stored.length) saveFiles();
        if (first) for (const f of fileDraft.files) if (!f.path && !f.err && !f.done) void fb.ready([f], fileDraft);
        if (first && mode === "idle" && fileDraft.files.length) mode = "editing";
        if (root && lastShellMode !== mode) renderShell(false);
        else renderFilesList();
      }).then(() => { if (first) filesLoaded = true; });
    }

    // Take over what another tab stored, unless something here is under way.
    function syncLater() {
      if (!needsSync || busy() || !hydrated) return;
      needsSync = false;
      const { text = "", rev = "" } = readDraftRecord();
      if (text !== textBaseline) {
        textBaseline = text;
        draft = text;
        const ta = root?.querySelector("[data-wb-cap-input]");
        if (ta) { ta.value = draft; autoSizeTextarea(ta); }
        syncSendButton();
      }
      if (rev !== filesRev) {
        filesRev = rev;
        loadFiles();
      }
    }

    function hydrate() {
      if (hydrated) return;
      hydrated = true;
      const record = readDraftRecord();
      draft = textBaseline = record.text || "";
      filesRev = record.rev || "";
      if (mode === "idle" && draft) mode = "editing";
      loadFiles(true);
    }

    // After a failure the content goes back in front of what was typed since.
    // Writing into the box would break off a word being composed, so wait for it;
    // until then it is still stored as held.
    async function putBack(text, files) {
      const era = epoch;
      if (composing) await new Promise((resolve) => onComposed.push(resolve));
      if (era !== epoch) return;
      const ta = root?.querySelector("[data-wb-cap-input]");
      if (ta) draft = ta.value;
      const caret = ta && document.activeElement === ta ? ta.value.length - ta.selectionEnd : null;
      held = null;
      draft = joinText(text, draft);
      for (const f of files) f.stamp = makeId();
      // Stored files keep the order they were added in: these now come after the ones put back.
      if (files.length) for (const f of fileDraft.files) f.id = makeId();
      fileDraft.files = [...files, ...fileDraft.files];
      persistDraft();
      return () => {
        const box = root?.querySelector("[data-wb-cap-input]");
        if (box && caret !== null) box.setSelectionRange(box.value.length - caret, box.value.length - caret);
      };
    }

    const endComposing = () => {
      composing = false;
      for (const done of onComposed.splice(0)) done();
      syncLater();
    };

    const savedAttachments = (list) => (Array.isArray(list) ? list : [])
      .map(({ id, name, size, path, uploadedAt, machine }) => ({ id, name, size, path, uploadedAt, machine }));

    const savedTurn = (turn) => ({
      clientId: turn.clientId, entryId: turn.entryId, text: turn.text, at: turn.at, attachments: savedAttachments(turn.attachments),
    });

    // Messages the hub has not confirmed. The main chat only keeps them in memory.
    function unconfirmed() {
      return currentPendingSays().filter((p) => p && !p.id && turns.get(p.client_id)?.committed);
    }

    function persistTurn() {
      // A turn still waiting for its files is in the draft; keep the one before it.
      const turn = activeTurn && !activeTurn.committed ? activeTurn.previous : activeTurn;
      const pending = unconfirmed();
      // A send can commit before it joins pendingSays. Once settled, only
      // unconfirmed messages need the original files for editing and retry.
      if (!submitting && turns.size) {
        const keep = new Set(pending.map((p) => p.client_id));
        for (const [id, sent] of turns) {
          if (keep.has(id) || (sent === activeTurn && !sent.entryId)) continue;
          for (const attachment of sent.attachments) attachment.file = null;
          turns.delete(id);
        }
      }
      const outbox = pending.map((p) => ({
        clientId: p.client_id, text: p.text, at: p.at, body: p.body, re: p.re || null,
        answer: !!p.answer, topic: p.topic || "", state: p.receipt?.state || "", reason: p.receipt?.reason || "",
        option: !!turns.get(p.client_id).option, attachments: savedAttachments(turns.get(p.client_id).attachments),
      }));
      const custom = Object.fromEntries([...customDrafts].filter(([, d]) => d.text).map(([id, d]) => [id, { text: d.text, turn: savedTurn(d.turn) }]));
      const record = {
        turn: mode === "expanded" && turn ? savedTurn(turn) : null,
        outbox, custom,
      };
      writeStorage(globalThis.sessionStorage, TURN_KEY, record.turn || outbox.length || Object.keys(custom).length ? record : null);
    }

    // The same client_id goes out again, so a message that did arrive is not sent twice.
    function queueUnconfirmed(m) {
      const failed = m.state === "failed";
      const mine = {
        id: "", client_id: m.clientId, role: "user", text: m.text || "", at: m.at || new Date().toISOString(),
        pending: false, re: m.re || null, body: m.body || { re: m.re?.entry || "" },
        ...(m.answer ? { answer: true } : {}), ...(m.topic ? { topic: m.topic } : {}),
        receipt: {
          state: failed ? "failed" : "unknown", retry: true, finished: m.at,
          reason: (failed && m.reason) || tx("chat.errNoAck", "没有收到 Hub 的确认"),
        },
      };
      currentPendingSays().push(mine);
      return mine;
    }

    function restoreTurns() {
      const noteFiles = (list) => { for (const a of list || []) if (a?.id) sentFiles.add(a.id); };
      for (const m of Array.isArray(saved?.outbox) ? saved.outbox : []) {
        if (!m?.clientId) continue;
        noteFiles(m.attachments);
        turns.set(m.clientId, { clientId: m.clientId, entryId: "", text: m.text || "", at: m.at || "", attachments: m.attachments || [], option: !!m.option, committed: true });
        queueUnconfirmed(m);
      }
      const t = saved?.turn;
      if (!t || !(t.clientId || t.entryId)) return;
      noteFiles(t.attachments);
      activeTurn = turns.get(t.clientId) || { clientId: t.clientId || "", entryId: t.entryId || "", text: t.text || "", at: t.at || "", attachments: t.attachments || [], committed: true };
      if (t.clientId) turns.set(t.clientId, activeTurn);
      mode = "expanded";
    }

    function currentEntries(state) {
      const fromChat = typeof chatEntries === "function" ? chatEntries() : null;
      if (Array.isArray(fromChat) && fromChat.length) return fromChat;
      return Array.isArray(state?.entries) ? state.entries : [];
    }

    function currentPendingSays() {
      const list = typeof pendingSays === "function" ? pendingSays() : [];
      return Array.isArray(list) ? list : [];
    }

    function ensureVisibleAboveKeyboard() {
      if (!root || !root.isConnected) return;
      const active = document.activeElement;
      if (!active || !root.contains(active) || !active.matches("textarea, input")) return;
      if (typeof root.scrollIntoView === "function") {
        root.scrollIntoView({ block: "nearest", inline: "nearest" });
      }
    }

    function bindViewportListener() {
      if (vpResizeBound || typeof window === "undefined") return;
      vpResizeBound = true;
      window.visualViewport?.addEventListener?.("resize", ensureVisibleAboveKeyboard);
    }

    function autoSizeTextarea(ta) {
      if (!ta) return;
      ta.style.height = "auto";
      const h = Math.max(21, Math.min(96, ta.scrollHeight || 21));
      ta.style.height = h + "px";
      ta.closest(".wb-cap-bar")?.classList.toggle("is-multiline", h > 28 || ta.value.includes("\n"));
    }

    const canSend = () => !submitting && hasContent() && !fileDraft.files.some((f) => !f.path && !f.err && f.abort);

    function syncSendButton() {
      if (!root) return;
      const btn = root.querySelector("[data-wb-cap-send]");
      if (!btn) return;
      btn.disabled = !canSend();
    }

    function renderFilesList() {
      if (!root) return;
      const host = root.querySelector("[data-wb-cap-files]");
      if (!host) return;
      if (!fileDraft.files.length) {
        host.hidden = true;
        host.innerHTML = "";
        syncSendButton();
        return;
      }
      host.hidden = false;
      const rmAria = esc(tx("wb.capRemoveFileAria", "移除附件"));
      const retryAria = esc(tx("wb.capRetryUploadAria", "重传附件"));
      host.innerHTML = fileDraft.files.map((f) => {
        const status = f.err
          ? tx("wb.capUploadFailed", "上传失败")
          : f.path
            ? fmtSize(f.size)
            : (f.progress > 0 && f.progress < 100 ? `${f.progress}%` : tx("wb.capUploading", "上传中"));
        const iconPart = f.thumb
          ? `<img src="${esc(f.thumb)}" alt="">`
          : ico("file-text");
        return `<span class="file ${f.err ? "err" : f.path ? "" : "busy"}" title="${esc(f.err || f.name)}">
          ${iconPart}
          <span class="fn">${esc(f.name)}</span>
          <span class="fs">${esc(status)}</span>
          ${f.err ? `<button type="button" data-wb-cap-file-retry="${esc(f.id)}" aria-label="${retryAria}">${ico("rotate-cw")}</button>` : ""}
          <button type="button" data-wb-cap-file-rm="${esc(f.id)}" aria-label="${rmAria}">${ico("x")}</button>
        </span>`;
      }).join("");
      syncSendButton();
    }

    function addSelectedFiles(fileList) {
      const incoming = Array.from(fileList || []);
      if (!incoming.length) return;
      if (mode === "idle") {
        mode = "editing";
        renderShell(true);
      }
      syncUploadTarget();
      const fb = ensureFileBox();
      if (fb) {
        fb.add(incoming, fileDraft);
        return;
      }
      for (const file of incoming) {
        fileDraft.files.push({
          id: makeId(),
          stamp: makeId(),
          file,
          name: file.name || "file",
          size: file.size || 0,
          path: "",
          uploadedAt: 0,
          restored: false,
          verifyErr: false,
          progress: 0,
          err: tx("wb.capUploadFailed", "上传失败"),
          abort: null,
          thumb: "",
        });
      }
      renderFilesList();
      persistDraft();
    }

    function clearFiles() {
      const fb = ensureFileBox();
      for (const f of storedFiles()) {
        if (fb) {
          fb.release(f);
        } else {
          f.abort?.abort();
          if (f.thumb && typeof URL?.revokeObjectURL === "function") {
            try { URL.revokeObjectURL(f.thumb); } catch {}
          }
        }
      }
      fileDraft.files = [];
    }

    function renderReplyContentHTML(text) {
      if (typeof renderMarkdown === "function") {
        try {
          return `<div class="wb-cap-md md">${renderMarkdown(text || "")}</div>`;
        } catch {}
      }
      return `<p class="wb-cap-reply-text">${esc(text || "")}</p>`;
    }

    function replyOptionsHTML(reply, settledMap, pendingSet) {
      if (!reply?.id) return "";
      const opts = Array.isArray(reply.options) ? reply.options.map((o) => String(o || "").trim()).filter(Boolean) : [];
      if (!opts.length && !reply.check) return "";

      const settled = settledMap.get(reply.id);
      if (settled || isSettledOption(reply, settledMap, pendingSet)) {
        const label = settled?.choice
          ? tx("wb.capSettled", "已选：{choice}", { choice: settled.choice })
          : tx("wb.capSettledDone", "已处理");
        return `<div class="wb-cap-settled">${ico("check")}<span>${esc(label)}</span></div>`;
      }

      const busy = !!optBusy?.has?.(reply.id);
      const dis = busy ? " disabled" : "";

      if (opts.length) {
        const buttons = opts.map((o) =>
          `<button type="button" class="reply-opt" data-wb-cap-opt="${esc(o)}" data-entry="${esc(reply.id)}"${dis}>${esc(o)}</button>`
        ).join("");
        const writeOpen = writingOptEntryId === reply.id;
        const written = customDrafts.get(reply.id)?.text || "";
        const writeLabel = tx("chat.writeOwn", "自己写");
        const writeBtn = `<button type="button" class="reply-opt-write" data-wb-cap-write="${esc(reply.id)}" aria-expanded="${writeOpen ? "true" : "false"}"${dis}>${ico("pencil")}<span>${esc(writeLabel)}</span></button>`;
        const customBox = writeOpen
          ? `<form class="wb-cap-custom-form" data-wb-cap-custom-form="${esc(reply.id)}">
              <div class="wb-cap-bar wb-cap-bar-nested">
                <div class="wb-cap-bar-row">
                  <textarea class="wb-cap-input" data-wb-cap-custom-input rows="1" placeholder="${esc(tx("wb.capCustomPlaceholder", "输入回复…"))}">${esc(written)}</textarea>
                  <button type="submit" class="send has-circle" data-wb-cap-custom-send${written.trim() ? "" : " disabled"} aria-label="${esc(tx("wb.capSendAria", "发送"))}"><span class="send-circle">${ico("arrow-up")}</span></button>
                </div>
              </div>
            </form>`
          : "";
        return `<div class="reply-opts wb-cap-opts" data-entry="${esc(reply.id)}"${busy ? ' data-busy="1"' : ""}>${buttons}${writeBtn}</div>${customBox}`;
      }

      if (reply.check) {
        return `<div class="reply-opts reply-check wb-cap-opts" data-entry="${esc(reply.id)}">
          <button type="button" class="reply-ack" data-wb-cap-ack="${esc(reply.id)}"${dis}>${ico("check")}<span>${esc(tx("chat.ack", "已看"))}</span></button>
        </div>`;
      }
      return "";
    }

    function applyLongReplyClamps() {
      if (!root) return;
      const blocks = root.querySelectorAll("[data-wb-cap-reply-block]");
      for (const block of blocks) {
        const id = block.dataset.wbCapReplyBlock;
        const textWrap = block.querySelector("[data-wb-cap-reply-body]");
        const btn = block.querySelector("[data-wb-cap-expand]");
        if (!textWrap || !btn) continue;
        const isOpen = expandedReplies.has(id);
        textWrap.classList.remove("is-clamped");
        const tall = textWrap.scrollHeight > CLAMP_THRESHOLD_PX;
        if (!tall) {
          btn.hidden = true;
          continue;
        }
        textWrap.classList.toggle("is-clamped", !isOpen);
        btn.hidden = false;
        btn.textContent = isOpen
          ? tx("wb.capCollapseText", "收起全文")
          : tx("wb.capExpand", "展开全文");
        btn.setAttribute("aria-expanded", String(isOpen));
      }
    }

    function renderReplyRegion(state, tz) {
      if (!root || mode !== "expanded" || !activeTurn) return;
      if (composing) {
        deferredReplyRender = true;
        return;
      }
      const region = root.querySelector("[data-wb-cap-reply-region]");
      if (sendTapActive?.(region)) {
        // Send was tapped in this box and its word is still to come: redraw after that.
        if (!deferredReplyRender) setTimeout(() => {
          if (!deferredReplyRender) return;
          deferredReplyRender = false;
          renderReplyRegion(latestState, latestTz);
        }, REPLY_REDRAW_RETRY_MS);
        deferredReplyRender = true;
        return;
      }
      deferredReplyRender = false;
      if (!region) return;

      const entries = currentEntries(state);
      const pendingList = currentPendingSays();
      const resolved = resolveRootEntry(activeTurn, entries, pendingList);
      if (resolved?.entry?.id && resolved.entry.id !== activeTurn.entryId) {
        activeTurn.entryId = resolved.entry.id;
        persistTurn();
      }
      // If a turn is no longer in entries or in-memory pendingSays after reload (and not actively submitting),
      // surface it as delivery-unconfirmed (`unknown`) so the user can idempotently retry instead of spinning forever.
      const fallbackState = submitting ? "sending" : (activeTurn.entryId ? "delivered" : "unknown");
      const rootEntry = resolved?.entry || {
        id: activeTurn.entryId,
        client_id: activeTurn.clientId,
        text: activeTurn.text,
        at: activeTurn.at,
        receipt: { state: fallbackState },
      };

      const pendingSet = new Set((state?.pending || []).map((p) => p?.id).filter(Boolean));
      const { replies, settledMap, hasNewerUnattributedReply } = matchExchangeReplies(entries, rootEntry.id, pendingList, optSettledLocal);
      const rState = rootEntry.receipt?.state || (resolved?.pending?.pending ? "sending" : "");
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";

      const sig = JSON.stringify([
        lang,
        rootEntry.id || "",
        rootEntry.client_id || "",
        rootEntry.text || "",
        rState,
        rootEntry.receipt?.reason || "",
        hasNewerUnattributedReply,
        replies.map((r) => [
          r.id, r.text, r.at, r.options, r.check,
          r.auto_pick?.state || "",
          settledMap.get(r.id)?.choice || "",
          !!optBusy?.has?.(r.id),
        ]),
        [...expandedReplies].sort(),
        writingOptEntryId,
      ]);

      if (sig === lastReplySig) return;
      lastReplySig = sig;

      const prevBody = region.querySelector("[data-wb-cap-body]");
      const prevScrollTop = (prevBody && prevBody.scrollTop > 0) ? prevBody.scrollTop : savedBodyScrollTop;

      const parsed = splitAttachmentText(rootEntry.text || activeTurn.text || "");
      const attNames = parsed.paths.map((p) => {
        const hit = (activeTurn.attachments || []).find((a) => a.path === p);
        return hit?.name || fileNameFromPath(p);
      });
      const cleanBody = parsed.body.trim();
      const displayPrompt = cleanBody
        ? (attNames.length ? `${cleanBody} · ${tx("wb.capAttachedCount", "含 {n} 个附件", { n: attNames.length })}` : cleanBody)
        : (attNames.length ? attNames.join("、") : String(rootEntry.text || ""));
      const timeStr = fmtTime(rootEntry.at || activeTurn.at, tz);

      let bodyInner = `<div class="wb-cap-prompt-line">
        <span class="wb-cap-prompt-txt">${esc(displayPrompt)}</span>
        ${timeStr ? `<time class="wb-cap-time">${esc(timeStr)}</time>` : ""}
      </div>`;

      if (replies.length) {
        bodyInner += replies.map((r, idx) => {
          const isLatest = idx === replies.length - 1;
          return `<div class="wb-cap-reply-item${isLatest ? " is-latest" : ""}" data-wb-cap-reply-block="${esc(r.id || String(idx))}">
            <div class="wb-cap-reply-body" data-wb-cap-reply-body>${renderReplyContentHTML(r.text)}</div>
            <button type="button" class="wb-cap-expand-btn" data-wb-cap-expand="${esc(r.id || String(idx))}" aria-expanded="false" hidden>${esc(tx("wb.capExpand", "展开全文"))}</button>
            ${replyOptionsHTML(r, settledMap, pendingSet)}
          </div>`;
        }).join("");
      } else if (rState === "failed" || rState === "unknown") {
        const pillLabel = rState === "failed" ? tx("wb.capFailed", "发送失败") : tx("wb.capUnknown", "未确认送达");
        const reason = rootEntry.receipt?.reason || "";
        // Only explicit `failed` rejections may edit & re-send with a new client_id;
        // `unknown` (lost response) must only retry with the original client_id to prevent duplicates.
        const canEdit = rState === "failed" && !rootEntry.id;
        bodyInner += `<div class="wb-cap-status-row">
          <span class="pill bad">${esc(pillLabel)}</span>
          ${reason ? `<span>${esc(reason)}</span>` : ""}
        </div>
        <div class="wb-cap-err-acts">
          <button type="button" class="btn small" data-wb-cap-retry>${esc(tx("wb.capRetry", "重试"))}</button>
          ${canEdit ? `<button type="button" class="btn small ghost" data-wb-cap-edit>${esc(tx("wb.capEdit", "改字"))}</button>` : ""}
        </div>`;
      } else if (rState !== "sending" && hasNewerUnattributedReply) {
        bodyInner += `<div class="wb-cap-status-row" data-wb-cap-legacy-hint>
          <span class="wb-cap-legacy-hint">${esc(tx("wb.capLegacyHint", "主对话已有新回复"))}</span>
        </div>`;
      } else {
        const statusLabel = rState === "sending"
          ? tx("wb.capSending", "发送中")
          : tx("wb.capProcessing", "处理中");
        bodyInner += `<div class="wb-cap-status-row">
          <span class="pill info busy">${esc(statusLabel)}</span>
        </div>`;
      }

      const openHref = rootEntry.id
        ? `#/collie?entry=${encodeURIComponent(rootEntry.id)}`
        : "#/collie";

      region.innerHTML = `<div class="wb-cap-body" data-wb-cap-body>${bodyInner}</div>
        <div class="wb-cap-foot">
          <a class="wb-cap-link" href="${esc(openHref)}" data-wb-cap-open-chat>${esc(tx("wb.capOpenChat", "在对话里看"))}${ico("arrow-up-right")}</a>
          <button type="button" class="wb-cap-quiet-btn" data-wb-cap-collapse>${esc(tx("wb.capCollapse", "收起"))}</button>
        </div>`;

      applyLongReplyClamps();
      if (prevScrollTop > 0) {
        const nextBody = region.querySelector("[data-wb-cap-body]");
        if (nextBody) nextBody.scrollTop = prevScrollTop;
      }
      if (writingOptEntryId) {
        const cta = region.querySelector("[data-wb-cap-custom-input]");
        if (cta) {
          autoSizeTextarea(cta);
          cta.focus({ preventScroll: true });
        }
      }
    }

    function editorHTML(placeholder) {
      return `<form class="wb-cap-bar" data-wb-cap-form>
        <div class="wb-cap-files" data-wb-cap-files hidden></div>
        <div class="wb-cap-bar-row">
          <button type="button" class="wb-cap-plus" data-wb-cap-attach aria-label="${esc(tx("wb.capAttachAria", "添加附件"))}" title="${esc(tx("wb.capAttachAria", "添加附件"))}">${ico("plus")}</button>
          <textarea class="wb-cap-input" data-wb-cap-input rows="1" placeholder="${esc(placeholder)}" aria-label="${esc(tx("wb.captureText", "记一笔、加个待办，或者问 Duomu"))}"></textarea>
          <button type="submit" class="send has-circle" data-wb-cap-send${canSend() ? "" : " disabled"} aria-label="${esc(tx("wb.capSendAria", "发送"))}"><span class="send-circle">${ico("arrow-up")}</span></button>
        </div>
      </form>`;
    }

    function renderShell(focusInput = false) {
      if (!root) return;
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      const prevTa = root.querySelector("[data-wb-cap-input]");
      const keepFocus = focusInput || (prevTa && document.activeElement === prevTa);
      const selStart = prevTa ? prevTa.selectionStart : null;
      const selEnd = prevTa ? prevTa.selectionEnd : null;

      // Replacing DOM nodes drops any active browser composition without firing compositionend.
      if (composing) queueMicrotask(endComposing);
      composing = false;
      deferredReplyRender = false;
      lastShellMode = mode;
      lastLang = lang;
      lastReplySig = "";

      if (mode === "idle") {
        root.className = "wb-cap-wrap";
        root.dataset.capMode = "idle";
        root.innerHTML = `<button type="button" class="wb-agenda-capture" data-wb-cap-open aria-label="${esc(tx("wb.captureAria", "打开 Duomu 对话"))}">${ico("plus")}<span>${esc(tx("wb.captureText", "记一笔、加个待办，或者问 Duomu"))}</span></button>`;
        return;
      }

      if (mode === "editing") {
        root.className = "wb-cap-wrap";
        root.dataset.capMode = "editing";
        root.innerHTML = editorHTML(tx("wb.captureText", "记一笔、加个待办，或者问 Duomu"));
      } else {
        root.className = "wb-cap-wrap";
        root.dataset.capMode = "expanded";
        root.innerHTML = `<div class="wb-cap-expanded">
          ${editorHTML(tx("wb.capFollowPlaceholder", "继续补充，或再问一句"))}
          <div class="wb-cap-reply-region" data-wb-cap-reply-region></div>
        </div>`;
      }

      const ta = root.querySelector("[data-wb-cap-input]");
      if (ta) {
        ta.value = draft;
        autoSizeTextarea(ta);
        if (keepFocus) {
          ta.focus({ preventScroll: true });
          if (selStart !== null && selEnd !== null && !focusInput) {
            try { ta.setSelectionRange(selStart, selEnd); } catch {}
          }
          ensureVisibleAboveKeyboard();
        }
      }
      renderFilesList();
      if (mode === "expanded") {
        renderReplyRegion(latestState, latestTz);
      }
    }

    const showsReplies = () => mode === "expanded" && lastShellMode === "expanded" && !!root?.querySelector("[data-wb-cap-reply-region]");

    function refreshTurn() {
      syncSendButton();
      lastReplySig = "";
      renderReplyRegion(latestState, latestTz);
    }

    const attachmentOf = (f) => ({
      id: f.id, name: f.name, size: f.size, path: f.path || "", machine: f.machine || "",
      uploadedAt: Number(f.uploadedAt) || 0, file: f.file || null,
    });

    async function filesReady(files, text) {
      for (const f of files) {
        // Duomu moved to another computer since: the file has to be there.
        const moved = (f.machine || "") !== fileDraft.machine;
        if (f.file && moved) {
          Object.assign(f, { machine: fileDraft.machine, hub: fileDraft.hub, path: "", err: "", verifyErr: false, done: null });
        }
        if (!f.file && (moved || !(Date.now() - f.uploadedAt < UPLOAD_TRUST_MS))) f.err = tx("pane.verifyAttachFailed", "校验附件失败");
      }
      const fb = ensureFileBox();
      if (files.some((f) => !f.file && f.err) || !fb || typeof withFiles !== "function") {
        throw new Error(tx("pane.filesFailed", "有文件没传上去，点 ↻ 重传或移除后再发"));
      }
      return withFiles(fb, files, text, fileDraft);
    }

    async function doSend() {
      if (submitting || !hasContent()) return;
      const era = epoch;
      submitting = true;
      syncSendButton();
      if (!filesLoaded || filesUnread) {
        const text = draft, files = fileDraft.files.map((f) => f.id).join();
        const settled = (job) => Promise.race([job.then(() => true), pause(DRAFT_RESTORE_WAIT_MS)]);
        if (await settled(filesQueue) && filesUnread) {
          await pause(REREAD_PAUSE_MS);
          if (era !== epoch) return;
          await settled(loadFiles(true));
        }
        if (era !== epoch) return;
        filesLoaded = true; // storage that does not answer is waited for once
        const stop = () => { submitting = false; syncSendButton(); syncLater(); };
        if (filesUnread) {
          filesUnread = false; // the next press sends the text alone
          stop();
          const getText = () => tx("wb.capFilesUnread", "附件没读出来，再点发送就只发文字");
          toast?.(getText(), "attn", { getText });
          return;
        }
        if (text !== draft || files !== fileDraft.files.map((f) => f.id).join()) {
          stop();
          toast?.(tx("pane.draftUpdated", "草稿已更新，请确认后再发"));
          return;
        }
      }
      syncUploadTarget();

      const taken = { text: draft, files: fileDraft.files };
      const cleanText = taken.text.trim();
      const shown = attachmentText(cleanText, taken.files.map((f) => f.path || f.name));
      const turn = {
        clientId: newClientId(), entryId: "", text: shown, at: new Date().toISOString(),
        attachments: taken.files.map(attachmentOf), committed: false, previous: activeTurn,
      };
      turns.set(turn.clientId, turn);
      held = taken;
      draft = "";
      fileDraft.files = [];
      expandedReplies.clear();
      writingOptEntryId = "";
      const wasExpanded = showsReplies();
      mode = "expanded";
      activeTurn = turn;
      if (wasExpanded) {
        const ta = root.querySelector("[data-wb-cap-input]");
        if (ta) { ta.value = ""; autoSizeTextarea(ta); }
        renderFilesList();
        refreshTurn();
      } else {
        renderShell(false);
      }

      // From the draft into the turn, in one step: the message goes out next.
      const commit = (text) => {
        if (era !== epoch) throw new Error("signed out");
        for (const f of taken.files) {
          fileBox?.release(f);
          f.thumb = "";
          sentFiles.add(f.id);
        }
        turn.text = text;
        turn.attachments = taken.files.map(attachmentOf);
        turn.committed = true;
        turn.previous = null;
        persistTurn();
        held = null;
        persistDraft();
        return text;
      };
      const ready = taken.files.length ? filesReady(taken.files, cleanText).then(commit) : commit(cleanText);
      if (taken.files.length) ready.catch(() => {}); // reported below, through sendSuper
      let mine = null, restoreCaret = null;
      try {
        const queued = new Set(currentPendingSays());
        const sending = sendSuper(shown, null, ready, null, { mentions: false });
        // The optimistic entry is there already, its client_id only just before the request.
        mine = currentPendingSays().find((p) => !queued.has(p)) || null;
        if (mine) {
          mine.client_id = turn.clientId;
          turn.at = mine.at || turn.at;
        }
        persistTurn();
        refreshTurn();
        const sent = await sending;
        if (sent) {
          turn.clientId = sent.client_id || turn.clientId;
          turn.entryId = sent.id || "";
          turn.text = sent.text || turn.text;
        }
      } catch (err) {
        if (era !== epoch) return;
        if (turn.committed && resolveRootEntry(turn, currentEntries(latestState), currentPendingSays())) {
          // It is with the hub, or may be: only the same client_id may go out again.
          console.warn("sending from Today:", err);
          if (mine && !mine.id && mine.receipt?.state === "sending") {
            mine.pending = false;
            mine.receipt = { state: "unknown", retry: true, reason: tx("chat.errNoAck", "没有收到 Hub 的确认"), finished: new Date().toISOString() };
          }
        } else {
          turns.delete(turn.clientId);
          for (const f of taken.files) sentFiles.delete(f.id);
          held = taken;
          restoreCaret = await putBack(taken.text, taken.files);
          if (era !== epoch) return;
          if (activeTurn === turn) {
            activeTurn = turn.previous;
            mode = activeTurn ? "expanded" : "editing";
          } else if (mode === "idle") mode = "editing";
          toast?.(err?.message || tx("wb.capFailed", "发送失败"), "attn");
        }
      } finally {
        if (era === epoch) {
          submitting = false;
          persistTurn();
          if (restoreCaret) {
            renderShell(false);
            restoreCaret();
          } else {
            // Never rebuild the input DOM here: the user may be mid-IME composition on the next message!
            refreshTurn();
          }
          syncLater();
          onUpdate?.();
        }
      }
    }

    async function handleOptionClick(entryId, optText, isAnswer) {
      if (!entryId || !optText || optBusy?.has?.(entryId)) return;
      const era = epoch, turn = activeTurn;
      optBusy?.add?.(entryId);
      if (isAnswer) customDrafts.delete(entryId);
      if (writingOptEntryId === entryId) writingOptEntryId = "";
      lastReplySig = "";
      renderReplyRegion(latestState, latestTz);
      const entries = currentEntries(latestState);
      const target = entries.find((x) => x?.id === entryId);
      markJustSettled?.(entryId);
      let mine = null, refused = false;
      try {
        const queued = new Set(currentPendingSays());
        const sending = sendSuper(
          optText,
          { entry: entryId, who: "Duomu", text: target?.text || "", ...(target?.topic ? { topic: target.topic } : {}) },
          optText,
          null,
          { answer: !!isAnswer, pick: !isAnswer }
        );
        mine = currentPendingSays().find((p) => !queued.has(p)) || null;
        if (mine) {
          mine.client_id = newClientId();
          turns.set(mine.client_id, { clientId: mine.client_id, option: true, committed: true, attachments: [] });
          persistTurn();
        }
        const sent = await sending;
        refused = sent?.receipt?.state === "failed";
        if (sent?.receipt?.state === "queued" || sent?.id) {
          optSettledLocal?.set?.(entryId, { id: entryId, status: "done", choice: optText });
        }
      } catch (err) {
        refused = !mine || !currentPendingSays().includes(mine);
        toast?.(err?.message || tx("wb.capFailed", "发送失败"), "attn");
      } finally {
        optBusy?.delete?.(entryId);
        if (era === epoch) {
          if (refused && isAnswer) {
            // Not accepted: the words go back to where they were written.
            const list = currentPendingSays(), at = list.indexOf(mine);
            if (at >= 0) list.splice(at, 1);
            customDrafts.set(entryId, { text: joinText(optText, customDrafts.get(entryId)?.text || ""), turn });
            if (!writingOptEntryId) writingOptEntryId = entryId;
          }
          persistTurn();
          lastReplySig = "";
          renderReplyRegion(latestState, latestTz);
          onUpdate?.();
        }
      }
    }

    async function handleRetry() {
      if (submitting || !activeTurn || typeof submitSuperSay !== "function") return;
      const turn = activeTurn, era = epoch;
      const resolved = resolveRootEntry(turn, currentEntries(latestState), currentPendingSays());
      let target = resolved?.pending || null;
      if (!target && !resolved?.entry?.id && turn.clientId) target = queueUnconfirmed(turn);
      if (!target) return;
      submitting = true;
      const sending = submitSuperSay(target);
      refreshTurn();
      try {
        const refusal = await sending;
        if (refusal) toast?.(refusal.message, "attn");
        if (target.id) turn.entryId = target.id;
      } finally {
        if (era === epoch) {
          submitting = false;
          persistTurn();
          refreshTurn();
          syncLater();
          onUpdate?.();
        }
      }
    }

    async function handleEditFailed() {
      if (submitting || held || !activeTurn) return;
      const turn = activeTurn;
      const list = currentPendingSays();
      const resolved = resolveRootEntry(turn, currentEntries(latestState), list);
      if (resolved?.entry?.receipt?.state !== "failed" || resolved?.entry?.id) return;
      const rawText = resolved.entry.text || turn.text || "";
      const attachments = turn.attachments || [];
      const text = attachments.length ? splitAttachmentText(rawText).body : rawText;
      const files = attachments.map((att) => ({
        id: makeId(), stamp: makeId(), file: att.file || null, name: att.name || fileNameFromPath(att.path),
        size: Number(att.size) || 0, path: att.path || "", uploadedAt: Number(att.uploadedAt) || 0,
        restored: true, err: "", thumb: "", machine: att.machine || "", hub: null,
      }));
      held = { text, files };
      saveText();
      list.splice(list.indexOf(resolved.entry), 1);
      turns.delete(turn.clientId);
      activeTurn = null;
      mode = "editing";
      persistTurn();
      await putBack(text, files);
      renderShell(true);
      onUpdate?.();
    }

    function createRoot() {
      if (root) return root;
      root = document.createElement("div");
      root.className = "wb-cap-wrap";

      fileInput = document.createElement("input");
      fileInput.type = "file";
      fileInput.multiple = true;
      fileInput.hidden = true;
      fileInput.addEventListener("change", () => {
        if (fileInput.files?.length) addSelectedFiles(fileInput.files);
        fileInput.value = "";
      });

      root.addEventListener("compositionstart", (e) => {
        if (e.target?.matches?.("textarea")) composing = true;
      });
      root.addEventListener("compositionend", (e) => {
        if (e.target?.matches?.("textarea")) {
          lastCompEnd = Date.now();
          endComposing();
          if (deferredReplyRender) {
            deferredReplyRender = false;
            renderReplyRegion(latestState, latestTz);
          }
          onCompositionEnd?.();
        }
      });

      root.addEventListener("focusout", (e) => {
        if (e.target?.matches?.("textarea") && composing) {
          endComposing();
          if (deferredReplyRender) {
            deferredReplyRender = false;
            renderReplyRegion(latestState, latestTz);
          }
          onCompositionEnd?.();
        }
      });

      root.addEventListener("focusin", (e) => {
        if (e.target?.matches?.("textarea")) {
          ensureVisibleAboveKeyboard();
        }
      });

      root.addEventListener("input", (e) => {
        const ta = e.target;
        if (ta?.matches?.("[data-wb-cap-input]")) {
          draft = ta.value;
          saveText();
          autoSizeTextarea(ta);
          syncSendButton();
        } else if (ta?.matches?.("[data-wb-cap-custom-input]")) {
          customDrafts.set(ta.closest("form")?.dataset.wbCapCustomForm || "", { text: ta.value, turn: activeTurn });
          persistTurn();
          autoSizeTextarea(ta);
          const btn = ta.closest("form")?.querySelector("[data-wb-cap-custom-send]");
          if (btn) btn.disabled = !ta.value.trim();
        }
      });

      root.addEventListener("keydown", (e) => {
        const ta = e.target;
        if (!ta?.matches?.("textarea")) return;
        if (e.key === "Escape" && mode === "editing" && !hasContent()) {
          e.preventDefault();
          mode = "idle";
          renderShell(false);
          return;
        }
        if (e.key === "Enter" && !e.shiftKey) {
          if (e.isComposing || e.keyCode === 229 || composing || (Date.now() - lastCompEnd) < IME_POST_GUARD_MS) {
            return;
          }
          e.preventDefault();
          ta.closest("form")?.requestSubmit?.();
        }
      });

      root.addEventListener("submit", (e) => {
        const form = e.target;
        if (form?.matches?.("[data-wb-cap-form]")) {
          e.preventDefault();
          void doSend();
        } else if (form?.matches?.("[data-wb-cap-custom-form]")) {
          e.preventDefault();
          const entryId = form.dataset.wbCapCustomForm;
          const val = (customDrafts.get(entryId)?.text || "").trim();
          if (entryId && val) void handleOptionClick(entryId, val, true);
        }
      });

      root.addEventListener("click", (e) => {
        if (e.target.closest("[data-wb-cap-open]")) {
          e.stopPropagation();
          // A message or an own answer that did not get through is still here: show it again.
          const open = currentPendingSays().filter((p) => p && !p.id && turns.has(p.client_id) && !turns.get(p.client_id).option).at(-1);
          const [replyId, answer] = open ? [] : [...customDrafts].filter(([id, d]) => {
            if (!d.text) return false;
            const { replies, settledMap } = matchExchangeReplies(currentEntries(latestState), d.turn.entryId, currentPendingSays(), optSettledLocal);
            return replies.some((r) => r.id === id) && !settledMap.has(id);
          }).at(-1) || [];
          activeTurn = open ? turns.get(open.client_id) : answer ? { ...answer.turn, committed: true } : null;
          writingOptEntryId = replyId || "";
          mode = activeTurn ? "expanded" : "editing";
          persistTurn();
          renderShell(true);
          return;
        }
        if (e.target.closest("[data-wb-cap-attach]")) {
          fileInput.click();
          return;
        }
        const rmBtn = e.target.closest("[data-wb-cap-file-rm]");
        if (rmBtn) {
          const id = String(rmBtn.dataset.wbCapFileRm || "");
          const idx = fileDraft.files.findIndex((f) => String(f.id) === id);
          if (idx >= 0) {
            const [f] = fileDraft.files.splice(idx, 1);
            const fb = ensureFileBox();
            if (fb) {
              fb.release(f);
            } else {
              f.abort?.abort();
              if (f.thumb && typeof URL?.revokeObjectURL === "function") {
                try { URL.revokeObjectURL(f.thumb); } catch {}
              }
            }
            renderFilesList();
            persistDraft();
          }
          return;
        }
        const retryFileBtn = e.target.closest("[data-wb-cap-file-retry]");
        if (retryFileBtn) {
          const id = String(retryFileBtn.dataset.wbCapFileRetry || "");
          const f = fileDraft.files.find((x) => String(x.id) === id);
          const fb = ensureFileBox();
          if (f?.file && fb) void fb.ready([f], fileDraft);
          else if (f) toast?.(tx("pane.filesFailed", "有文件没传上去，点 ↻ 重传或移除后再发"), "attn");
          return;
        }
        if (e.target.closest("[data-wb-cap-collapse]")) {
          // Collapse back to pure idle bar (or editing if user has unsent draft).
          // Later replies will NOT auto-expand or steal focus.
          activeTurn = null;
          writingOptEntryId = "";
          expandedReplies.clear();
          mode = hasContent() ? "editing" : "idle";
          persistTurn();
          renderShell(false);
          return;
        }
        const expandBtn = e.target.closest("[data-wb-cap-expand]");
        if (expandBtn) {
          const id = expandBtn.dataset.wbCapExpand;
          if (!expandedReplies.delete(id)) expandedReplies.add(id);
          applyLongReplyClamps();
          return;
        }
        const optBtn = e.target.closest("[data-wb-cap-opt]");
        if (optBtn) {
          void handleOptionClick(optBtn.dataset.entry, optBtn.dataset.wbCapOpt, false);
          return;
        }
        const writeBtn = e.target.closest("[data-wb-cap-write]");
        if (writeBtn) {
          const id = writeBtn.dataset.wbCapWrite;
          if (!id || optBusy?.has?.(id)) return;
          if (writingOptEntryId === id) {
            writingOptEntryId = "";
            lastReplySig = "";
            renderReplyRegion(latestState, latestTz);
            return;
          }
          Promise.resolve(cancelAutoPickOnDraft ? cancelAutoPickOnDraft(id) : true).then((ok) => {
            if (!ok) return;
            writingOptEntryId = id;
            lastReplySig = "";
            renderReplyRegion(latestState, latestTz);
          });
          return;
        }
        const ackBtn = e.target.closest("[data-wb-cap-ack]");
        if (ackBtn) {
          const id = ackBtn.dataset.wbCapAck;
          if (id) {
            dismissPending?.(id);
            optSettledLocal?.set?.(id, { id, status: "done", choice: tx("chat.ack", "已看") });
            lastReplySig = "";
            renderReplyRegion(latestState, latestTz);
          }
          return;
        }
        if (e.target.closest("[data-wb-cap-retry]")) {
          void handleRetry();
          return;
        }
        if (e.target.closest("[data-wb-cap-edit]")) {
          e.stopPropagation();
          void handleEditFailed();
          return;
        }
      });

      // Collapse an empty editing bar when tapping outside it.
      document.addEventListener("click", (e) => {
        if (mode !== "editing" || !root?.isConnected) return;
        if (hasContent() || composing) return;
        if (root.contains(e.target) || e.composedPath?.().includes(root) || e.target === fileInput) return;
        mode = "idle";
        renderShell(false);
      });

      globalThis.addEventListener?.("storage", (e) => {
        if (e.key !== DRAFT_KEY && e.key !== null) return;
        needsSync = true;
        syncLater();
      });
      // Retried or removed from the main chat meanwhile.
      globalThis.addEventListener?.("pagehide", () => {
        if (!document.querySelector("#app")?.hidden) persistTurn(); // hidden: this page is over for its account
      });

      bindViewportListener();
      renderShell(false);
      return root;
    }

    function beforeRepaint() {
      if (!root) { savedFocus = null; savedBodyScrollTop = 0; return; }
      const bodyEl = root.querySelector("[data-wb-cap-body]");
      savedBodyScrollTop = bodyEl ? bodyEl.scrollTop : 0;
      const active = document.activeElement;
      if (active && root.contains(active)) {
        const isMain = active.matches?.("[data-wb-cap-input]");
        const isCustom = active.matches?.("[data-wb-cap-custom-input]");
        savedFocus = {
          selector: isMain ? "[data-wb-cap-input]" : isCustom ? "[data-wb-cap-custom-input]" : null,
          start: active.selectionStart ?? null,
          end: active.selectionEnd ?? null,
        };
      } else {
        savedFocus = null;
      }
    }

    function attach(slot, state, tz) {
      latestState = state;
      latestTz = tz || latestTz;
      if (!slot) return;
      hydrate();
      const el = createRoot();
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      if (lastShellMode !== mode || lastLang !== lang) {
        renderShell(false);
      }
      slot.replaceWith(el);
      if (mode === "expanded") {
        renderReplyRegion(state, tz);
        if (savedBodyScrollTop > 0) {
          const bodyEl = el.querySelector("[data-wb-cap-body]");
          if (bodyEl) bodyEl.scrollTop = savedBodyScrollTop;
        }
      }
      savedBodyScrollTop = 0;
      if (savedFocus?.selector) {
        const ta = el.querySelector(savedFocus.selector);
        if (ta) {
          ta.focus({ preventScroll: true });
          if (savedFocus.start !== null && savedFocus.end !== null) {
            try { ta.setSelectionRange(savedFocus.start, savedFocus.end); } catch {}
          }
        }
      }
      savedFocus = null;
    }

    function sync(state, tz) {
      latestState = state;
      latestTz = tz || latestTz;
      if (!root || !root.isConnected) return;
      const lang = globalThis.DuomuI18n?.getLang?.() || "zh";
      if (lastLang !== lang) {
        renderShell(false);
        return;
      }
      // Never auto-expand when collapsed/idle! Only update when currently expanded.
      if (mode === "expanded") {
        renderReplyRegion(state, tz);
      }
    }

    function detach() {
      savedFocus = null;
    }

    function reset() {
      // The stored draft stays for this account's next sign-in, as in the main chat.
      epoch++;
      clearFiles();
      hydrated = filesLoaded = filesUnread = submitting = needsSync = false;
      held = null;
      draft = textBaseline = filesRev = "";
      filesBaseline = [];
      turns.clear();
      sentFiles.clear();
      customDrafts.clear();
      activeTurn = null;
      mode = "idle";
      expandedReplies.clear();
      writingOptEntryId = "";
      composing = false;
      onComposed = [];
      lastReplySig = "";
      persistTurn();
      if (root) renderShell(false);
    }

    restoreTurns();

    return {
      beforeRepaint,
      attach,
      sync,
      detach,
      reset,
      isComposing: () => Boolean(composing && root?.isConnected && document.activeElement && root.contains(document.activeElement)),
      isExpanded: () => mode === "expanded",
      hasDraft: hasContent,
    };
  }

  window.duomuWorkbenchTodayCapture = {
    mount,
    matchExchangeReplies,
    resolveRootEntry,
    isSettledOption,
  };
})();
